# Red proofs: the S3 absence set (one grouped transcript)

```bash
# repo root, main @ a03a343
grep -rn 'DELETE FROM rate_limit_counters' internal/
grep -rn "status = 'failed'" internal/outbox/*.go
grep -rn 'incident' internal/outbox/
sed -n '1,2p' internal/migrations/api/0010_rate_limits.up.sql
sed -n '31,33p' deploy/Caddyfile
grep -n 'happy-dom' apps/web/package-lock.json | head -2
grep -rn 'sslrootcert' . --include='*.go' --include='*.yaml' --include='*.example'
```

Verbatim output:

```
--- rate_limit_counters prune ---
(zero: never pruned)
--- outbox failed-row ops surface ---
(zero: no reader/requeue for failed heads)
(zero: no tripwire)
--- 0010 migration header ---
-- 0009_rate_limits: fixed-window rate-limit counters (audit issue
-- #104). ADR-0007's no-Redis stance leaves Postgres as the only shared
--- Caddyfile:31-33 ---

	# member web app, SSR (container lands with issue #24)
	reverse_proxy web:3000
--- happy-dom lockfile residue ---
7323:    "node_modules/happy-dom": {
7325:      "resolved": "https://registry.npmjs.org/happy-dom/-/happy-dom-21.0.1.tgz",
--- sslrootcert ---
(zero matches repo-wide: verify-full is unwireable)
```

Verdicts (all RED-PROVEN as absences):

1. `rate_limit_counters` is written by the rate limiter upsert
   (internal/api/ratelimit.go:54-59) but never pruned - unbounded growth,
   the same class as the original audit's unpruned inbox tables.
2. No code reads, requeues, or alerts on outbox rows at `status='failed'`
   - the failed-head freeze has no ops surface (see the S2 issue).
3. `internal/migrations/api/0010_rate_limits.up.sql:1` header still says
   `0009_rate_limits` (stale renumber residue; also
   internal/api/ratelimit.go:7).
4. `deploy/Caddyfile:32` comment "container lands with issue #24" sits
   above the live `reverse_proxy web:3000` (stale narrative).
5. `apps/web/package-lock.json:7323-7325` still carries happy-dom 21.0.1
   as a peer+optional entry after the jsdom swap - inert, lockfile regen
   drops it.
6. `sslrootcert` appears nowhere: `sslmode=verify-full` (documented in
   DEPLOYMENT_OPTIONS.md:82) cannot be wired against a private CA.
