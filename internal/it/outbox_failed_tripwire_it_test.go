//go:build integration

// Red-first acceptance test for the 2026-12-07 round-2 audit finding
// S2: an outbox row that exhausts its attempts parks at status='failed'
// (the park transition in internal/outbox publish(); the package doc
// calls it the DLQ surface) and files NO tripwire anywhere - no
// incident row, no metric, no ops surface - while the per-key claim
// rule (audit #80) silently defers every later row of the same key
// forever. The freeze itself is by design; the gap under test is the
// missing tripwire and adjudication surface. The wallet's own
// dead-letter path files a poison_event Incident at its park
// transition (internal/wallet recordSettleFailure), so the
// incident-based tripwire precedent exists in-repo. This test asserts
// what the recommended fix must provide: an incidents row referencing
// the failed head's id or key. RED on main by construction (nothing
// files it yet); green only once a tripwire exists.
//
// Park strategy: the organic failure path (a head-only scripted broker
// failure at MaxAttempts=2 with a 5ms retry base) reaches the attempts
// cap in milliseconds through the real publish() park transition, so
// no direct-row INSERT/UPDATE shortcut is needed.
package it

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/syaikhipin/malxchange/internal/events"
	"github.com/syaikhipin/malxchange/internal/migrations"
	"github.com/syaikhipin/malxchange/internal/outbox"
	"github.com/syaikhipin/malxchange/internal/pgmig"
)

// deadHeadPublisher always fails one chosen envelope (a scripted dead
// broker for that id) and would succeed for anything else, recording
// every attempt in order.
type deadHeadPublisher struct {
	mu       sync.Mutex
	failID   string
	attempts []string
	success  []string
}

func (p *deadHeadPublisher) Publish(_ context.Context, _, _ string, payload []byte) error {
	e, err := events.Decode(payload)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.attempts = append(p.attempts, e.ID)
	if e.ID == p.failID {
		return errors.New("scripted dead broker for the head envelope")
	}
	p.success = append(p.success, e.ID)
	return nil
}

func (p *deadHeadPublisher) snapshot() (attempts, success []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.attempts...), append([]string(nil), p.success...)
}

// TestOutboxFailedHeadFilesTripwire is the round-2 audit S2
// regression. Same-key rows ride the wallet schema (the one service
// schema with the incidents table). A head row is parked at
// status='failed' through the real relay park transition, a later row
// of the same key is enqueued behind it, and the test then asserts:
// (a) the by-design freeze: the later row stays deferred (pending,
// never attempted) for the whole observation window, and (b) THE RED:
// some ops surface must file a tripwire for the parked head: an
// incidents row whose detail references the failed head's id or key,
// exactly as the wallet DLQ's poison_event path does for parked
// envelopes. On main nothing files anything: a failed outbox head is
// silent forever while it blocks its whole key.
func TestOutboxFailedHeadFilesTripwire(t *testing.T) {
	freshDB(t)
	svc := "wallet"
	pgCfg := setupServiceSchema(t, svc)
	if err := pgmig.Run(pgCfg.URL(), migrations.FS, svc); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, pgCfg.URL())
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	const (
		topic          = "it.tripwire"
		key            = "BTC/USDT"
		parkWait       = 20 * time.Second
		tripwireWindow = 5 * time.Second
	)

	// Two same-key rows in one transaction: the head that will park,
	// and the later row the per-key claim rule must defer behind it.
	enqueue := func(tx pgx.Tx, n int) (string, error) {
		id := uuid.NewString()
		_, body, err := events.New(id, key, events.TopicTradeFill, time.Now().UTC(),
			map[string]int{"n": n})
		if err != nil {
			return "", err
		}
		if err := outbox.New(pool).Enqueue(ctx, tx, topic, key, body); err != nil {
			return "", err
		}
		return id, nil
	}
	var headID, laterID string
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var e error
		if headID, e = enqueue(tx, 0); e != nil {
			return e
		}
		laterID, e = enqueue(tx, 1)
		return e
	})
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	// Organic park: the head's publish always fails; MaxAttempts=2 and
	// a 5ms retry base park it through the real publish() transition
	// well inside the deadline.
	pub := &deadHeadPublisher{failID: headID}
	relay := outbox.NewRelay(pool, pub)
	relay.MaxAttempts = 2
	relay.RetryBase = 5 * time.Millisecond
	relay.PollInterval = 20 * time.Millisecond
	relayCtx, relayCancel := context.WithCancel(ctx)
	defer relayCancel()
	go func() { _ = relay.Run(relayCtx) }()

	parked := false
	deadline := time.Now().Add(parkWait)
	for time.Now().Before(deadline) {
		var status string
		if err := pool.QueryRow(ctx, `SELECT status FROM outbox WHERE id=$1`, headID).Scan(&status); err == nil && status == "failed" {
			parked = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !parked {
		t.Fatal("outbox head never parked at status=failed; failure injection did not reach the attempts cap")
	}

	// (b) THE TRIPWIRE: within the window, an incidents row must
	// reference the failed head (id or key in the detail), the same
	// filing the wallet DLQ does at its park transition. RED on main:
	// the loop runs out with zero matching rows.
	tripwire := false
	deadline = time.Now().Add(tripwireWindow)
	for time.Now().Before(deadline) {
		var n int
		if err := pool.QueryRow(ctx,
			`SELECT count(*) FROM incidents
			 WHERE detail ILIKE '%' || $1 || '%' OR detail ILIKE '%' || $2 || '%'`,
			headID, key).Scan(&n); err != nil {
			t.Fatalf("query incidents for the failed head: %v", err)
		}
		if n > 0 {
			tripwire = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	// (a) The by-design freeze held across the whole window: the later
	// same-key row was never claimed (status pending, zero attempts
	// counted) and never even offered to the publisher.
	var status string
	var attempts int
	if err := pool.QueryRow(ctx,
		`SELECT status, attempts FROM outbox WHERE id=$1`, laterID).Scan(&status, &attempts); err != nil {
		t.Fatal(err)
	}
	if status != "pending" || attempts != 0 {
		t.Fatalf("later same-key row moved while head parked: status=%s attempts=%d, want pending/0", status, attempts)
	}
	pubAttempts, _ := pub.snapshot()
	if len(pubAttempts) != 2 {
		t.Fatalf("head attempted %d times, want exactly MaxAttempts=2: %v", len(pubAttempts), pubAttempts)
	}
	for _, id := range pubAttempts {
		if id != headID {
			t.Fatalf("sibling %s was offered to the publisher while the head was parked; attempts=%v", id, pubAttempts)
		}
	}

	// The RED assertion (round-2 audit S2): a parked outbox head must
	// raise a tripwire. Today it files nothing anywhere.
	if !tripwire {
		t.Fatalf("no tripwire filed for outbox head %s (key %s) parked at status='failed': 0 incident rows reference it; the row silently defers every later row of its key forever with no incident, no metric, no ops surface (round-2 audit S2)", headID, key)
	}
}
