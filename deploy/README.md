# malxchange platform (issue #20)

The ground every other slice builds on: the compose stack, the installer,
and the shared Go infrastructure — money (ADR-0005), transactional outbox
and idempotent inbox (ADR-0002), the franz-go client wiring (ADR-0004),
embedded migrations, and the per-service Postgres schema/role isolation
(ADR-0001). No Redis anywhere.

## Everyday commands (from the repo root)

    make dev-up             # postgres + redpanda on loopback, with .env seeded
    make test               # unit tests (hermetic)
    make test-integration   # migrations/isolation/outbox-roundtrip/inbox vs dev infra
    make lint               # go vet + gofmt
    make build-images       # build the five service images
    make test-profile-up    # simnet btcd/ltcd + anvil (the E2E seam substrate)
    make test-profile-probe # health-check the chain nodes (run before chain debugging)

Services run against dev infra with `go run ./cmd/api` (and friends),
passing the same `MAL_*` env the containers get — read them from
`deploy/.env`:

    set -a; . deploy/.env; set +a
    MAL_PG_HOST=127.0.0.1 MAL_KAFKA_SEEDS=127.0.0.1:9092 MAL_PG_PASSWORD=$MAL_PG_PASSWORD_API go run ./cmd/api

### Chain test-profile gotchas

Each of these cost real debugging time; check them before theorising:

- **Recreate, then probe.** A panicked ltcd (e.g. the v0.23.6 versionbits
  crash on `generate`) latches: every later RPC returns garbage like
  "Server is already CPU mining" even though nothing is mining. Only a
  container recreate clears it — `make test-profile-probe` against a
  freshly recreated node is the only trustworthy reading.
- **Trust `docker compose ps`, not host listeners.** On macOS/colima the
  loopback ports (5432, 9092, …) are held by the colima `ssh` mux, so
  `lsof` shows an `ssh` listener even when the container is down or
  replaced — a stale forward serves connection resets that look like a
  dead Postgres.
- **Pinned node misbehaves → check upstream tags first.** Before local
  theories about a chain-node bug, list the upstream releases
  (`api.github.com/repos/<owner>/<repo>/tags`) and diff the pinned source
  in the Go module cache — the ltcd panic was upstream, and no newer tag
  existed to bump to.
- **A down/up cycle keeps the chain; volumes survive it.** The test
  profile's `volumes: []` does not clear the base file's
  `btcd_data`/`ltcd_data` mounts (compose merges volume lists), so
  `make test-profile-down && make test-profile-up` resumes the old
  simnet chain instead of rebooting one. Symptom: the chain E2E passes
  locally on a tall old chain while CI fails on its fresh per-run
  volume (#36, rpc -26 at height 101). A fresh chain needs
  `docker volume rm malxchange_btcd_data malxchange_ltcd_data` between
  down and up — then probe `getblockcount` to confirm height 0.
- **Isolated anvil for EVM diagnosis.** The service lives in
  `deploy/compose.test.yaml` (`entrypoint: ["anvil"]` — the foundry
  image entrypoint is `/bin/sh -c`, so a bare `docker run
  ghcr.io/foundry-rs/foundry:latest --host ...` fails; pass
  `--entrypoint anvil`). For a throwaway loop that leaves the shared
  `:8545` node alone: `docker run -d --entrypoint anvil -p
  127.0.0.1:8547:8545 ghcr.io/foundry-rs/foundry:latest --host
  0.0.0.0 --port 8545`, then `MAL_TEST_EVM_URL=http://127.0.0.1:8547
  go test -tags chain_e2e -run <Test> ./internal/wallet/chain/evm/`
  (#27).
## Layout

| Path | What |
|---|---|
| `cmd/{api,exchange,market,wallet,admin-api}` | the five service binaries (thin: `service.Main(name, extra)`) |
| `internal/money` | decimal strings, floor rounding, scale/tick/lot conformity, int64 ticks |
| `internal/outbox` | enqueue-in-tx + relay (SKIP LOCKED, LISTEN/NOTIFY, backoff→failed, prune) |
| `internal/inbox` | `UNIQUE(message_key, message_id)` dedupe in the consumer's tx |
| `internal/kafka` | franz-go producer/consumer/admin + topic creation |
| `internal/events` | topic names, ownership map, the JSON envelope |
| `internal/pgmig` + `internal/migrations` | embedded golang-migrate per service schema |
| `deploy/` | compose files (base/dev/test), Caddyfile, postgres init, pg-backup |
| `install/install.sh` | the one-script, idempotent single-host installer |

## The environment contract

Every service reads the same `MAL_*` variables (see `internal/config`).
`deploy/.env` is generated — by the installer on a host, by `make dev-up`
locally — and never committed. Postgres runs one database with a schema +
login role per service; grants never cross schemas, so a cross-service
JOIN fails at the database, not in review.

## Topic ownership

Each service creates the topics it produces at boot (auto-create is off):
api → `order.command`, `member.register`; exchange → `trade.fill`,
`order.completed`, `cancel.rejected`, `market.plate`, `market.updated`;
market → `ticker`.
Money values inside event payloads are decimal strings, always.

## Operating the dev broker

Redpanda runs with SASL (SCRAM-SHA-256); `rpk` inside the container
needs it spelled through `-X` overrides — flags like `--user` or
`-X sasl=` do not exist:

    docker exec malxchange-redpanda-1 rpk \
      -X user="$MAL_KAFKA_USER" -X pass="$MAL_KAFKA_PASSWORD" \
      -X sasl.mechanism=SCRAM-SHA-256 topic list

**Broker state outlives dev database states.** A topic keeps events
produced against a database incarnation that no longer exists, and a
consumer whose fatal settlement contract meets a stale `trade.fill`
goes down at every boot until the backlog is gone. After resetting a
dev database, purge the event topics that reference it (the consuming
service recreates them at boot; offsets live with the topic, so the
group needs no separate reset):

    docker exec malxchange-redpanda-1 rpk \
      -X user="$MAL_KAFKA_USER" -X pass="$MAL_KAFKA_PASSWORD" \
      -X sasl.mechanism=SCRAM-SHA-256 topic delete trade.fill order.completed

Symptom of the unpurged case: a service booting clean ("migrations
applied", "running") whose every RPC answers `closed pool` — its
settlement worker died on the stale event and the boot defers closed
the pool behind it.

## Installer (production, single host)

    sudo install/install.sh --domain exchange.example.com [--with-chains]
                            [--backup-encrypt] [--backup-offhost s3:bucket/path]
                            [--backup-alert-webhook https://hooks.example/…]

With a `--backup-*` flag set, the installer also provisions the
backup hooks (issue #147): `--backup-encrypt` mints an age keypair
(recipient into `.env`, identity printed once and stored root-only),
`--backup-offhost` writes the off-host command plus an rclone config
template under `deploy/rclone/`, `--backup-alert-webhook` sets the
failure webhook, and a weekly `/etc/cron.d/malxchange-restore-check`
entry schedules the restore rehearsal.

Preflight (docker, compose, disk, ports 80/443) → generate/preserve
`.env` secrets (root-only copy under `/root/malxchange/credentials.txt`)
→ `docker compose up -d --wait` → business bootstrap → per-service
verification → summary. The bootstrap phase creates the first Employee:
the installer generates a one-time password, hands it to the admin-api
internal RPC (refused forever once any Employee exists), and records it
in the root-only credentials file — first login forces a password
change and authenticator enrollment (ADR-0012). Coins and Markets are
not seeded by SQL; the bootstrapped Employee creates them through the
admin surface's config editors.

The Redpanda Console is bound to `127.0.0.1:8090` only — reach it over
SSH, never through Caddy. btcd/ltcd are off by default; `--with-chains`
adds them (the `chains` compose profile) syncing simnet, and a mainnet
opt-in (`MAL_CHAIN_NET=mainnet` + `MAL_WALLET_NET=mainnet`) wants
100GB+ of disk, which the preflight then requires.

## Backups

The `pg-backup` sidecar takes a full `pg_dump -Fc` nightly at 03:00
UTC into `MAL_BACKUP_DIR` (default `deploy/backups`), keeping
`MAL_BACKUP_KEEP` (14). Dumps contain KYC document images and
authenticator secrets, so the shipped defaults are the floor, not the
goal (issue #91):

- **Encryption at rest** — set `MAL_BACKUP_AGE_RECIPIENT` (an age
  public key) and dumps are stored as `*.dump.age`. The public key is
  safe in the environment; the matching identity lives with the
  restore procedure (`MAL_BACKUP_AGE_IDENTITY` for `make
  restore-check`). This is the only encryption path wired into the
  sidecar since issue #147: the openssl passphrase fallback put a
  plaintext secret in the container environment, readable by anyone
  with host docker access, so `MAL_BACKUP_ENCRYPT_PASSPHRASE` is no
  longer interpolated there — it survives only host-side, to decrypt
  legacy `*.enc` dumps during a restore. Requested-but-unavailable
  encryption fails the run and alerts; it never silently writes a
  plain dump. `install.sh --backup-encrypt` mints the keypair for
  you (identity printed once, stored root-only).
- **Off-host copy** — `MAL_BACKUP_OFFHOST_CMD` runs after each dump
  with the dump path as `$1`, e.g.
  `rclone copy "$1" s3:mybucket/malxchange-backups`. rclone reads
  its remotes from `MAL_BACKUP_RCLONE_DIR/rclone.conf` (default
  `deploy/rclone/rclone.conf`), mounted read-only into the sidecar
  with `RCLONE_CONFIG` pointing at it (issue #147) — remote
  credentials live in that file, never in the command string, where
  `docker compose config` would show them. Until the off-host copy
  is set, backups share the host's fate. `install.sh
  --backup-offhost s3:bucket/path` provisions the command and a
  config template.
- **Failure alerting** — `MAL_BACKUP_ALERT_WEBHOOK` receives a JSON
  `{"text": …}` POST on any failure (dump, encryption, off-host
  copy). The sidecar's healthcheck also turns unhealthy when no dump
  newer than 26h exists, and the `pg-backup-watchdog` companion
  watches that same freshness from outside the backup loop: when the
  newest dump goes stale it POSTs the same alert shape (once per
  episode, daily while stale), so a wedged or crash-looped sidecar
  is not silent (issue #147). `install.sh --backup-alert-webhook
  <url>` provisions the webhook.
- **Restore rehearsal** — `make restore-check` restores the newest
  dump into a throwaway Postgres, asserts all five service schemas
  exist, and runs the Ledger fold check (Ledger balances == Journal
  fold, the `wallet.VerifyFold` invariant). Run it after changing any
  backup setting and on a schedule; an installer run with any
  `--backup-*` flag writes a weekly cron.d entry
  (`/etc/cron.d/malxchange-restore-check`, Sun 04:30 UTC) so the
  rehearsal runs unattended (issue #147). A manual restore is the
  same shape: decrypt if needed, `pg_restore` into the target
  database, then verify the fold through the admin reconcile
  surface.

### Locked-out super-admin (break-glass)

When the *sole* super-admin cannot sign in — lost password, lost TOTP
device, disabled account — and no second super-admin exists to fix it
from the admin surface, the `breakglass` CLI restores access: it runs
on the host, writes the admin schema directly, touches no HTTP path of
admin-api, and audits every action as `system:breakglass`. It is the
exception path only; if another super-admin can sign in, use Employee
management instead. The full procedure, commands, and preconditions
live in `install/break-glass.md`.

## Exchange engine (issue #21)

`cmd/exchange` now runs the real fold: order.command in; trade.fill /
order.completed / cancel.rejected / market.plate / market.updated out;
per-Market Books recovered from Postgres at boot with the initial Depth
published.
Internal status (admin view lands with #25):

    docker run --rm --network malxchange_default curlimages/curl:latest \
        -s http://exchange:8080/internal/engine/status

## Market data projection (issues #29–#34)

`cmd/market` consumes `trade.fill` / `market.plate` into the derived
market schema: sanitized trades, last-known Depth, and the rolling 24h
Ticker published on the `ticker` topic at most once per Market per
second (zero-Fill Markets included, honestly empty). Internal REST
answers the same values api will proxy — `GET /internal/trades/{market}`,
`GET /internal/depth/{market}`, `GET /internal/ticker/{market}`, and the
all-markets map `GET /internal/tickers`. Market config arrives on
`market.updated` (ticket #33) and everything in the schema is rebuildable
by replay (ticket #34).

A corrupted projection is a routine operation, never surgery:
`POST /internal/rebuild` (from inside the compose network, like every
internal endpoint) wipes the derived tables and the inbox, rewinds the
consumer group to the earliest retained offset, and the ordinary consume
loop replays `trade.fill` / `market.plate` / `market.updated` back to an
identical state — the drill the integration tests run verbatim. The
endpoint is idempotent: a retry after a partial failure is always safe.

Two deliberate edges of the read surface: the trades and Kline listings
accept an explicit `limit` of 1–1000 only (absent = their defaults, 50
trades / 500 bars), and `GET /internal/ticker/{market}` answers an empty
summary — 200, honestly empty last/range, zero turnover — for a Market
nobody knows yet, never a 404.
