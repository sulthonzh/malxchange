//go:build integration

// Rate-limit counter retention (audit issue #149 item 1): one prune —
// a sweeper tick — deletes the counters whose windows have fully
// expired and leaves every live window's row untouched. There is no
// endpoint exposing counter rows, so the assertions read the table
// directly; the prune's effect is table state by definition.
package api

import (
	"context"
	"testing"
	"time"
)

func TestPruneRateLimitCounters(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	now := time.Now().UTC()

	rows := []struct {
		bucket, subject string
		start           time.Time
		survives        bool
	}{
		// Hourly windows from 26 hours ago: long past, pruned.
		{"login", "203.0.113.1", rateWindowStart(now.Add(-26*time.Hour), time.Hour), false},
		// A daily window from two days ago: fully passed, pruned.
		{"code-daily", "acct-1", rateWindowStart(now.Add(-48*time.Hour), 24*time.Hour), false},
		// Just past the 25-hour retention horizon: pruned.
		{"code-daily", "acct-1", now.Add(-rateLimitRetention - time.Minute), false},
		// Inside the horizon (a daily window that ended 30 minutes
		// ago): the slack keeps it for this tick.
		{"code-daily", "acct-1", now.Add(-24*time.Hour - 30*time.Minute), true},
		// Today's daily window and the current hour window: live.
		{"code-daily", "acct-1", rateWindowStart(now, 24*time.Hour), true},
		{"login", "203.0.113.1", rateWindowStart(now, time.Hour), true},
	}
	for _, r := range rows {
		if _, err := s.pool.Exec(ctx, `
			INSERT INTO rate_limit_counters (bucket, subject, window_start, hits)
			VALUES ($1, $2, $3, 3)`, r.bucket, r.subject, r.start); err != nil {
			t.Fatalf("seed counter %v: %v", r, err)
		}
	}

	n, err := pruneRateLimitCounters(ctx, s.pool)
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	wantPruned := 0
	for _, r := range rows {
		if !r.survives {
			wantPruned++
		}
	}
	if n != int64(wantPruned) {
		t.Errorf("pruned %d rows, want %d", n, wantPruned)
	}

	for _, r := range rows {
		var hits int
		err := s.pool.QueryRow(ctx, `
			SELECT hits FROM rate_limit_counters
			WHERE bucket = $1 AND subject = $2 AND window_start = $3`,
			r.bucket, r.subject, r.start).Scan(&hits)
		if r.survives && (err != nil || hits != 3) {
			t.Errorf("counter (%s, %s, %v) = hits %d, err %v; want the live row untouched",
				r.bucket, r.subject, r.start, hits, err)
		}
		if !r.survives && err == nil {
			t.Errorf("counter (%s, %s, %v) survived the prune; want it deleted",
				r.bucket, r.subject, r.start)
		}
	}
}
