//go:build integration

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

// gatePublisher fails every publish of the gated envelope ids until
// healed, and records every attempt in order.
type gatePublisher struct {
	mu       sync.Mutex
	gated    map[string]bool
	attempts []string
}

func (p *gatePublisher) Publish(_ context.Context, _, _ string, payload []byte) error {
	e, err := events.Decode(payload)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.attempts = append(p.attempts, e.ID)
	if p.gated[e.ID] {
		return errors.New("scripted broker failure")
	}
	return nil
}

func (p *gatePublisher) heal() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.gated = map[string]bool{}
}

func (p *gatePublisher) attempted(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, a := range p.attempts {
		if a == id {
			return true
		}
	}
	return false
}

// TestOutboxFailedHeadFilesTripwire is the audit #145 regression: a
// row that exhausts its attempts parks at status='failed' and — by
// design (audit #80) — defers every later row of its key. The park
// used to be silent; it must now file an outbox_failed Incident
// referencing the parked head, and the failed-row ops surface
// (list / requeue / delete) must let an operator unfreeze the key.
func TestOutboxFailedHeadFilesTripwire(t *testing.T) {
	freshDB(t)
	pgCfg := setupServiceSchema(t, "wallet")
	if err := pgmig.Run(pgCfg.URL(), migrations.FS, "wallet"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, pgCfg.URL())
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	enqueue := func(tx pgx.Tx, topic, key string, n int) (string, error) {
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
	var headID, followerID string
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		if headID, err = enqueue(tx, "it.tripwire", "BTC/USDT", 1); err != nil {
			return err
		}
		followerID, err = enqueue(tx, "it.tripwire", "BTC/USDT", 2)
		return err
	})
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	pub := &gatePublisher{gated: map[string]bool{headID: true}}
	relay := outbox.NewRelay(pool, pub)
	relay.MaxAttempts = 2
	relay.RetryBase = 5 * time.Millisecond
	relay.PollInterval = 25 * time.Millisecond
	relayCtx, relayCancel := context.WithCancel(ctx)
	defer relayCancel()
	go func() { _ = relay.Run(relayCtx) }()

	statusOf := func(id string) (string, int) {
		var status string
		var attempts int
		if err := pool.QueryRow(ctx,
			`SELECT status, attempts FROM outbox WHERE id = $1`, id).Scan(&status, &attempts); err != nil {
			t.Fatalf("read outbox row %s: %v", id, err)
		}
		return status, attempts
	}
	waitFor := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			if cond() {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s", what)
	}

	// The head parks at failed through the real relay park transition.
	waitFor("head to park at failed", func() bool {
		status, _ := statusOf(headID)
		return status == "failed"
	})

	// The tripwire: an Incident referencing the parked head.
	var incidents int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM incidents
		WHERE kind = $1 AND detail LIKE '%' || $2 || '%'`,
		outbox.IncidentKindFailed, headID).Scan(&incidents); err != nil {
		t.Fatal(err)
	}
	if incidents != 1 {
		t.Fatalf("parked head filed %d tripwire incidents, want 1", incidents)
	}

	// The freeze itself is by design: the follower was never offered
	// to the publisher and sits untouched in pending.
	if pub.attempted(followerID) {
		t.Fatal("follower was offered to the publisher behind a failed head")
	}
	if status, attempts := statusOf(followerID); status != "pending" || attempts != 0 {
		t.Fatalf("follower = (%s, %d attempts), want (pending, 0)", status, attempts)
	}

	// The ops surface lists the parked head…
	failed, err := outbox.ListFailed(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if len(failed) != 1 || failed[0].ID != headID {
		t.Fatalf("ListFailed = %+v, want exactly the parked head %s", failed, headID)
	}

	// …and requeueing it (broker healed) unfreezes the key in order.
	pub.heal()
	applied, err := outbox.RequeueFailed(ctx, pool, headID)
	if err != nil {
		t.Fatal(err)
	}
	if !applied {
		t.Fatal("RequeueFailed did not apply to the parked head")
	}
	waitFor("head and follower to publish after requeue", func() bool {
		head, _ := statusOf(headID)
		follower, _ := statusOf(followerID)
		return head == "published" && follower == "published"
	})
	if failed, err := outbox.ListFailed(ctx, pool); err != nil || len(failed) != 0 {
		t.Fatalf("ListFailed after requeue = %+v, %v; want empty", failed, err)
	}

	// Delete is the other adjudication: park a second head on a fresh
	// key, delete it, and its follower flows.
	var head2ID, follower2ID string
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		if head2ID, err = enqueue(tx, "it.tripwire", "ETH/USDT", 3); err != nil {
			return err
		}
		follower2ID, err = enqueue(tx, "it.tripwire", "ETH/USDT", 4)
		return err
	})
	if err != nil {
		t.Fatalf("enqueue 2: %v", err)
	}
	pub.mu.Lock()
	pub.gated[head2ID] = true
	pub.mu.Unlock()
	waitFor("second head to park at failed", func() bool {
		status, _ := statusOf(head2ID)
		return status == "failed"
	})
	applied, err = outbox.DeleteFailed(ctx, pool, head2ID)
	if err != nil {
		t.Fatal(err)
	}
	if !applied {
		t.Fatal("DeleteFailed did not apply to the parked head")
	}
	waitFor("second follower to publish after delete", func() bool {
		status, _ := statusOf(follower2ID)
		return status == "published"
	})
}
