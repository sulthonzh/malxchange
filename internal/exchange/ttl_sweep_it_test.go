//go:build integration

package exchange

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/syaikhipin/malxchange/internal/events"
	"github.com/syaikhipin/malxchange/internal/kafka"
)

// TestSweepTTLExpiresOnlyDueOrders is the audit #120 TTL-sweeper pin:
// SweepTTL had zero coverage anywhere. The sweeper must cancel
// exactly the resting Orders past their Market's TTL — as ordinary
// ttl-cancel commands on order.command (ADR-0010), under the
// deterministic envelope id "ttl:<order id>" — and must never touch
// an Order inside its TTL, an Order on a Market with no TTL, or an
// Order that already left the book. The sweep runs on a 10s tick, so
// the test drives the consumer until the cancel lands, with a
// deadline.
func TestSweepTTLExpiresOnlyDueOrders(t *testing.T) {
	s := newStack(t)
	s.newConsumer("ttl-1")
	ctx := context.Background()

	// BTC/USDT gets a 60-second resting-order TTL; ETH/USDT keeps its
	// seeded NULL (no TTL). The sweeper reads the markets table on
	// every tick, so the edit needs no engine restart.
	if _, err := s.pool.Exec(ctx,
		`UPDATE markets SET ttl_seconds = 60 WHERE symbol = 'BTC/USDT'`); err != nil {
		t.Fatal(err)
	}

	s.produce(
		placeCmd("o-old", "alice", "sell", "limit", "50000", "0.0005"),
		placeCmd("o-young", "bob", "buy", "limit", "49000", "0.0005"),
		events.OrderCommand{Op: "place", OrderID: "o-nottl", Member: "carol",
			Market: "ETH/USDT", Side: "sell", Kind: "limit", Price: "3000", Amount: "0.01"},
	)
	s.drain(t)

	// Age the rows (fixture write; the assertions below read the
	// served state back): o-old is 120s into a 60s TTL (due), o-young
	// is 10s in (not due, with ~50s of headroom over the test's own
	// runtime), o-nottl is 120s old but its Market has no TTL.
	for id, age := range map[string]string{
		"o-old": "120 seconds", "o-young": "10 seconds", "o-nottl": "120 seconds",
	} {
		if _, err := s.pool.Exec(ctx,
			`UPDATE orders SET created_at = now() - $2::interval WHERE id = $1`, id, age); err != nil {
			t.Fatal(err)
		}
	}

	sweepCtx, stopSweep := context.WithCancel(context.Background())
	defer stopSweep()
	go func() { _ = SweepTTL(sweepCtx, s.engine, s.producer) }()

	statusOf := func(id string) string {
		var st string
		if err := s.pool.QueryRow(ctx,
			`SELECT status FROM orders WHERE id = $1`, id).Scan(&st); err != nil {
			t.Fatal(err)
		}
		return st
	}

	// The first tick fires 10s in; poll the consumer until the
	// ttl-cancel has been applied, bounded so a broken sweeper fails
	// here instead of hanging the package.
	deadline := time.Now().Add(45 * time.Second)
	for statusOf("o-old") != "canceled" {
		if time.Now().After(deadline) {
			t.Fatalf("o-old still %s after 45s: the TTL sweeper never cancelled it", statusOf("o-old"))
		}
		s.drain(t)
	}

	if got := statusOf("o-young"); got != "open" {
		t.Errorf("o-young status = %s, want open (inside its TTL)", got)
	}
	if got := statusOf("o-nottl"); got != "open" {
		t.Errorf("o-nottl status = %s, want open (its Market has no TTL)", got)
	}
	// The book agrees: BTC/USDT holds exactly the surviving order.
	for _, snap := range s.engine.Status() {
		if snap.Market == "BTC/USDT" && snap.OpenOrders != 1 {
			t.Errorf("BTC/USDT open orders = %d, want 1 (only o-young)", snap.OpenOrders)
		}
	}

	// Wire pin: across every sweep tick that elapsed, exactly one
	// ttl-cancel was produced — for o-old, under the deterministic
	// envelope id. Once cancelled the Order leaves the open set, so
	// later ticks must not re-produce (and a redelivery would dedupe
	// on the id anyway).
	raw, err := kafka.NewConsumer(s.cfg, "ttl-raw", []string{events.TopicOrderCommand},
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var cancels []events.Envelope
	quiet := 0
	for quiet < 2 {
		pollCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		fetches := raw.PollRecords(pollCtx, 100)
		cancel()
		n := 0
		for _, f := range fetches {
			for _, tp := range f.Topics {
				for _, rec := range tp.Partitions[0].Records {
					n++
					env, err := events.Decode(rec.Value)
					if err != nil {
						t.Fatalf("decode record: %v", err)
					}
					var cmd events.OrderCommand
					if err := json.Unmarshal(env.Data, &cmd); err != nil {
						t.Fatalf("decode command: %v", err)
					}
					if cmd.Op == "ttl-cancel" {
						cancels = append(cancels, env)
					}
				}
			}
		}
		if n == 0 {
			quiet++
		} else {
			quiet = 0
		}
	}
	if len(cancels) != 1 {
		t.Fatalf("ttl-cancel records on order.command = %d, want exactly 1", len(cancels))
	}
	if cancels[0].ID != "ttl:o-old" {
		t.Errorf("ttl-cancel envelope id = %q, want %q (deterministic per Order)", cancels[0].ID, "ttl:o-old")
	}
	var cmd events.OrderCommand
	if err := json.Unmarshal(cancels[0].Data, &cmd); err != nil {
		t.Fatal(err)
	}
	if cmd.OrderID != "o-old" || cmd.Market != "BTC/USDT" || cmd.Member != "alice" {
		t.Errorf("ttl-cancel command = %+v, want o-old on BTC/USDT for alice", cmd)
	}
}
