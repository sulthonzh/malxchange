# Red proof: Option B still boots the local data plane (S2)

Finding: the `x-service` anchor pins `depends_on: postgres (healthy),
redpanda (healthy), redpanda-setup (completed)` (deploy/docker-compose.yaml:24-33),
so starting any Go service necessarily pulls the in-compose data plane.
`DEPLOYMENT_OPTIONS.md:89-91` claims Option A/B "differ only in `.env`
values and which compose services you start" - not honored.

```bash
# svr1, tree at /srv/buildwork/malxchange-red
cd /srv/buildwork/malxchange-red/deploy && docker compose -f docker-compose.yaml -f compose.override.yaml up --dry-run api 2>&1 | head -22
```

Verbatim output:

```
time="2026-12-07T07:51:17+07:00" level=warning msg="The \"MAL_API_SMTP_HOST\" variable is not set. Defaulting to a blank string."
time="2026-12-07T07:51:17+07:00" level=warning msg="The \"MAL_API_SMTP_USER\" variable is not set. Defaulting to a blank string."
time="2026-12-07T07:51:17+07:00" level=warning msg="The \"MAL_API_SMTP_PASS\" variable is not set. Defaulting to a blank string."
 Image malxchange/api:latest Building
 api ==> ==> writing image dryRun-a033a528b603fed46f861d4b3542c417b99d41c8
 api ==> ==> naming to malxchange/api:latest
 Image api Built
 Container malxchange-redpanda-1 Running
 Container malxchange-redpanda-setup-1 Creating
 Container malxchange-postgres-1 Recreate
 Container malxchange-redpanda-setup-1 Created
 Container malxchange-postgres-1 Recreated
 Container malxchange-api-1 Creating
 Container malxchange-api-1 Created
end of 'compose up' output, interactive run is not supported in dry-run mode
```

Verdict: **RED-PROVEN** - starting only `api` recreates postgres and
redpanda-setup. An Option B VPS idles ~2.3 GB of data-plane containers
(postgres 640m + redpanda 1400m mem_limits) and pg-backup keeps dumping
the idle local DB (PGHOST: postgres hardcoded, docker-compose.yaml:368).
Completion: ship a split overlay (services without the data-plane
depends_on) or correct the Option A/B claim; give pg-backup a profile or
external-PG wiring.
