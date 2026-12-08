# malxchange Deployment Options

Two supported deployment architectures for the malxchange crypto exchange.

---

## Option A: All-in-One VPS (~€4/month)

Everything runs on a single Hetzner VPS (CX22: 2 vCPU, 4GB RAM, 40GB disk).

### Architecture

```
┌─────────────────────────────────────────┐
│              Hetzner VPS (~€4/mo)        │
│                                         │
│  ┌──────────┐  ┌──────────────────────┐ │
│  │  Caddy   │  │   5 Go microservices │ │
│  │ (TLS +   │  │   api, exchange,     │ │
│  │  proxy)  │  │   market, wallet,    │ │
│  └──────────┘  │   admin-api          │ │
│                 └──────────────────────┘ │
│  ┌──────────┐  ┌──────────┐ ┌────────┐  │
│  │ Postgres │  │ Redpanda │ │ Nuxt   │  │
│  │   17     │  │ (Kafka)  │ │ web +  │  │
│  └──────────┘  └──────────┘ │ admin  │  │
│                             └────────┘  │
│  ┌──────────┐  ┌──────────┐             │
│  │  ltcd    │  │  btcd    │             │
│  │ (simnet) │  │ (simnet) │             │
│  └──────────┘  └──────────┘             │
└─────────────────────────────────────────┘
```

### Resource usage (measured)

| Component            | RAM    |
|--------------------|--------|
| 5 Go microservices | ~80 MB |
| Postgres 17        | ~250 MB|
| Redpanda           | ~400 MB typical (capped at 1 GB)|
| ltcd + btcd        | ~170 MB|
| Nuxt web + admin   | ~150 MB|
| Caddy + misc       | ~50 MB |
| **Total**          | **~1.1 GB** |

Comfortably fits in 4GB with headroom for spikes.

### Pros
- **Cheapest**: ~€4/month total
- **Simplest**: one box, one docker-compose, no cross-service networking
- **Lowest latency**: everything on localhost
- **Full control**: no vendor lock-in

### Cons
- **You manage everything**: Postgres backups, Kafka ops, TLS certs
- **Single point of failure**: VPS goes down = everything goes down
- **Manual frontend deploys**: rebuild Docker images for every frontend change
- **No preview deployments** for frontend changes

### Setup
```bash
# On the VPS
cd /root/malxchange/deploy
docker compose -f docker-compose.yaml up -d        # add --profile chains for in-compose nodes
```

---

## Option B: Split Services (~€11/month)

Current production setup: frontend on Vercel, data on Aiven, backend on VPS.

### Backend wiring (managed Postgres / Kafka)

The five Go services take every data-plane endpoint from the
environment — nothing is hardcoded to the in-compose service names
(issue #113). Against managed providers, `deploy/.env` carries:

```bash
MAL_PG_HOST=<managed-pg-host>        # port via MAL_PG_PORT
MAL_PG_SSLMODE=require               # or verify-full with a CA bundle
MAL_PG_SSLROOTCERT=/path/ca.pem      # CA bundle for verify-ca/verify-full
                                     # against a private CA (issue #148);
                                     # empty keeps the system roots
MAL_PG_MAX_CONNS=8                   # per service; mind the plan's cap
MAL_KAFKA_SEEDS=<broker1>:<port>,<broker2>:<port>
MAL_KAFKA_TLS=true                   # managed Kafka is TLS + SASL
# MAL_KAFKA_TLS_SKIP_VERIFY=true     # only for private-CA brokers
```

The same variables work on the single-host stack (their defaults are
the in-compose endpoints), so Option A and Option B differ only in
`.env` values and the split overlay you add: `compose.split.yaml`
moves the in-compose Postgres/Redpanda behind a profile the split
deploy never activates and drops the services' data-plane
`depends_on`, so starting the stack no longer boots a local data
plane (issue #148). pg-backup moves behind the `backup` profile
under the overlay — managed Postgres usually ships its own backups;
enable it (`--profile backup`) and it dumps the managed database,
because its `PGHOST`/`PGPORT` come from the same `.env` knobs.

### Architecture

```
┌──────────────────┐     ┌──────────────────┐
│  Vercel (free)   │     │  Aiven (~€7/mo)  │
│                  │     │                  │
│  malxchange-web  │     │  Postgres        │
│  (Nuxt member)   │     │  (managed)       │
│                  │     │                  │
│  malxchange-     │     │  Kafka           │
│  admin           │     │  (managed)       │
│  (Nuxt admin)    │     │                  │
└────────┬─────────┘     └────────┬─────────┘
         │ HTTPS/WSS              │ TLS
         ▼                        ▼
┌─────────────────────────────────────────┐
│           Hetzner VPS (~€4/mo)          │
│                                         │
│  ┌──────────┐  ┌──────────────────────┐ │
│  │  Caddy   │  │   5 Go microservices │ │
│  │ (TLS +   │  │   api, exchange,     │ │
│  │  proxy)  │  │   market, wallet,    │ │
│  └──────────┘  │   admin-api          │ │
│                └──────────────────────┘ │
│  ┌──────────┐  ┌──────────┐             │
│  │  ltcd    │  │  btcd    │             │
│  │ (simnet) │  │ (simnet) │             │
│  └──────────┘  └──────────┘             │
└─────────────────────────────────────────┘
```

### Cost breakdown

| Service              | Cost       |
|----------------------|------------|
| Vercel (2 projects)  | €0 (free tier) |
| Aiven Postgres       | ~€3.50/mo  |
| Aiven Kafka          | ~€3.50/mo  |
| Hetzner VPS (CX22)   | ~€4/mo     |
| **Total**            | **~€11/mo**|

### Pros
- **Managed data layer**: automated Postgres backups, Kafka ops handled by Aiven
- **Instant frontend deploys**: push to `main` → Vercel builds in ~2 min
- **Preview deployments**: every PR gets its own URL
- **Better separation**: frontend/backend/data scale independently

### Cons
- **More expensive**: ~€11/month vs ~€4/month
- **More moving parts**: Vercel + Aiven + VPS = 3 vendors
- **Slightly higher latency**: VPS ↔ Aiven network hop for DB/Kafka
- **More config**: CORS, env vars, TLS certs across services

### Setup
```bash
# 1. Vercel: connect syaikhipin/malxchange repo
#    - malxchange-web → root: apps/web
#    - malxchange-admin → root: apps/admin
#    Env vars (already set):
#    - NUXT_PUBLIC_API_BASE_URL=https://exchange.arifin.uk/api
#    - NUXT_PUBLIC_WS_URL=wss://exchange.arifin.uk/ws
#    - NUXT_PUBLIC_ADMIN_API_BASE_URL=https://admin.exchange.arifin.uk/api

# 2. Aiven: create Postgres + Kafka services, note connection strings

# 3. On the VPS: put the Aiven credentials in deploy/.env (step 2's
#    endpoints + the per-service passwords), then start ONLY the app
#    services via the split overlay — no local Postgres/Redpanda is
#    booted (issue #148):
cd /root/malxchange/deploy
docker compose -f docker-compose.yaml -f compose.split.yaml up -d
```

---

## Recommendation

| Scenario | Pick |
|----------|------|
| Grading/demo, minimize cost | **Option A** (~€4/mo) |
| Active development, frequent frontend changes | **Option B** (~€11/mo) |
| Production with real users | **Option B** (managed backups worth it) |

For the current grading/demo phase, **Option A** is sufficient and saves ~€7/month.
