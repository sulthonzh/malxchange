// Rate limiting (audit issue #104): before this file the only brakes
// were per-email (login lockout) and per purpose+target (code
// cooldown), so a distributed password spray stayed under every
// threshold and register/phone code endpoints could pump unlimited
// distinct targets — email bombing today, SMS toll fraud the day a
// phone channel activates. The budgets here are Postgres fixed-window
// counters (migration 0010): ADR-0007's no-Redis stance leaves
// Postgres as the only shared store, so the api middleware counts
// there — per client IP on the public auth/code endpoints, plus an
// aggregate per-account daily cap on code issuance.
package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// rateLimiter is a stateless handle on the counters table; building
// one per call is free, which keeps the hand-built IT harnesses (they
// construct the API structs literally) on the real limiting path.
type rateLimiter struct {
	pool *pgxpool.Pool
	log  *slog.Logger
}

// rateWindowStart anchors a fixed window: sub-day windows truncate to
// the epoch grid, a day-or-longer window anchors at UTC midnight so
// the daily cap reads as "per calendar day" to operators.
func rateWindowStart(now time.Time, window time.Duration) time.Time {
	now = now.UTC()
	if window >= 24*time.Hour {
		return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	}
	return now.Truncate(window)
}

// hit records one attempt in (bucket, subject)'s current window and
// reports whether it lands within budget. The upsert is atomic, so
// concurrent requests cannot race past the cap.
func (l *rateLimiter) hit(ctx context.Context, bucket, subject string, limit int, window time.Duration) (bool, error) {
	if l == nil || l.pool == nil || limit <= 0 {
		return true, nil
	}
	now := time.Now()
	var hits int
	err := l.pool.QueryRow(ctx, `
		INSERT INTO rate_limit_counters (bucket, subject, window_start, hits)
		VALUES ($1, $2, $3, 1)
		ON CONFLICT (bucket, subject, window_start)
		DO UPDATE SET hits = rate_limit_counters.hits + 1
		RETURNING hits`, bucket, subject, rateWindowStart(now, window)).Scan(&hits)
	if err != nil {
		return false, fmt.Errorf("api: rate limit counter: %w", err)
	}
	return hits <= limit, nil
}

// rateLimitRetention bounds counter history. hit only ever touches
// the row for the window containing now, so a row is dead once its
// window has fully passed; the longest window is the 24-hour daily
// cap, and 25 hours keeps every live window plus an hour of slack.
// Before this prune (audit issue #149) nothing ever deleted a row:
// one row per (bucket, subject, window) accumulated forever.
const rateLimitRetention = 25 * time.Hour

// pruneRateLimitCounters deletes the counters whose windows have
// fully expired — window_start older than the retention horizon can
// never be consulted again.
func pruneRateLimitCounters(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	tag, err := pool.Exec(ctx, `
		DELETE FROM rate_limit_counters
		WHERE window_start < now() - $1::interval`, rateLimitRetention)
	if err != nil {
		return 0, fmt.Errorf("api: prune rate limit counters: %w", err)
	}
	return tag.RowsAffected(), nil
}

// sweepRateLimitCounters prunes expired counters hourly for the life
// of the service — the outbox relay's prune tick is the cadence
// precedent. A failed prune logs and waits for the next tick: the
// table stays correct, only its history lingers.
func sweepRateLimitCounters(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if _, err := pruneRateLimitCounters(ctx, pool); err != nil {
				log.Warn("api: rate limit counter prune", "err", err)
			}
		}
	}
}

// clientIP is the request's source for limiting: the first
// X-Forwarded-For hop when the edge (Caddy) supplied one, else the
// socket peer — the same origin rule the admin audit log uses. The
// first hop is trustworthy only because the edge PINS the header to
// the real remote host (deploy/Caddyfile, audit #149): Caddy's
// default append behaviour would let a client spoof it, so the
// services must never be exposed except through that edge.
func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		return strings.TrimSpace(strings.Split(xff, ",")[0])
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// limitIP wraps a public handler with bucket's per-IP hourly budget.
// Over budget answers 429 with the window as Retry-After; a counter
// failure answers 503 rather than silently disabling the brake (the
// counted handlers need the same database anyway).
func (l *rateLimiter) limitIP(bucket string, limit int, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ok, err := l.hit(r.Context(), bucket, clientIP(r), limit, time.Hour)
		if err != nil {
			l.log.Error("api: rate limiter unavailable", "bucket", bucket, "err", err)
			WriteError(w, http.StatusServiceUnavailable, "The service is unavailable. Try again shortly.")
			return
		}
		if !ok {
			w.Header().Set("Retry-After", fmt.Sprint(int(time.Hour.Seconds())))
			WriteError(w, http.StatusTooManyRequests, "Too many requests from this connection. Slow down and try again later.")
			return
		}
		next(w, r)
	}
}

// consumeCodeBudget counts one Verification code issuance against the
// aggregate daily cap for key — the target email for anonymous flows,
// the Member id for session-gated ones — across every purpose, so
// rotating purposes or targets under one account cannot multiply the
// allowance. capped reports the cap was already reached (this issuance
// must not happen).
func consumeCodeBudget(ctx context.Context, l *rateLimiter, cap int, key string) (capped bool, err error) {
	ok, err := l.hit(ctx, "code-daily", key, cap, 24*time.Hour)
	if err != nil {
		return false, err
	}
	return !ok, nil
}

// errCodeDailyCap is a code request refused by the aggregate daily
// cap; handlers map it to the same 429 family as the cooldown.
var errCodeDailyCap = errors.New("api: daily verification code cap reached")

// memberAPI bindings: the limiter is built from the API's own pool on
// demand (it is stateless), so production and the hand-built IT
// harnesses share the limiting path.
func (a *memberAPI) limiter() *rateLimiter { return &rateLimiter{pool: a.pool, log: a.log} }

func (a *memberAPI) limitIP(bucket string, limit int, next http.HandlerFunc) http.HandlerFunc {
	return a.limiter().limitIP(bucket, limit, next)
}

func (a *memberAPI) consumeCodeBudget(ctx context.Context, key string) (bool, error) {
	return consumeCodeBudget(ctx, a.limiter(), a.env.codeDailyCap(), key)
}

// channelAPI bindings (the phone/Telegram code endpoints).
func (a *channelAPI) limiter() *rateLimiter { return &rateLimiter{pool: a.pool, log: a.log} }

func (a *channelAPI) limitIP(bucket string, limit int, next http.HandlerFunc) http.HandlerFunc {
	return a.limiter().limitIP(bucket, limit, next)
}

func (a *channelAPI) consumeCodeBudget(ctx context.Context, key string) (bool, error) {
	return consumeCodeBudget(ctx, a.limiter(), a.env.codeDailyCap(), key)
}
