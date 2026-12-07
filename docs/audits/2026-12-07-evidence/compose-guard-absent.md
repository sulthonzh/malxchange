# Red proof: compose accepts the placeholder - the #87 guard does not exist (S2)

Finding: issue #87's acceptance - "`MAL_PG_SUPERUSER_PASSWORD=replace-me
docker compose config` fails with the guard message" - is not met. Compose
interpolates the sentinel by design (docker-compose.yaml:52-58), the Go-side
refusal covers only 3 variables (internal/config/config.go:147-156), and
three docs sites claim compose itself refuses, which is false.

```bash
# repo root, main @ a03a343
MAL_PG_SUPERUSER_PASSWORD=replace-me docker compose -f deploy/docker-compose.yaml config > /dev/null 2>&1; echo "rc=$?"
grep -c ':?' deploy/docker-compose.yaml
sed -n '146,147p' internal/config/config.go
sed -n '103,104p' README.md
sed -n '4,5p' deploy/env.example
```

Verbatim output:

```
rc=0 (rc=0 proves compose accepts the placeholder: the guard the acceptance demands does not exist)
grep -c ':?' deploy/docker-compose.yaml = 0
--- config.go:146-147 (the false in-code claim) ---
	// real secret is expected. (Compose also guards with ${VAR:?…}; this
	// is the fail-fast for go run / split deployments that bypass it.)
--- README.md:103-104 ---
# placeholder MUST be replaced: compose refuses to start while a
# secret is unset, and the services refuse to boot on the placeholder
--- deploy/env.example:4-5 ---
# FAIL FAST (issue #87): every `replace-me` below is a placeholder, not a
# default — compose refuses to start while a secret is unset, and the
```

Verdict: **RED-PROVEN** - rc=0 with the placeholder; zero `:?` guards in
compose; the refusal map covers MAL_PG_PASSWORD, MAL_KAFKA_USER,
MAL_KAFKA_PASSWORD only, so `MAL_PG_SUPERUSER_PASSWORD` and the per-role
passwords boot on `replace-me`. Completion: extend the refusal set, and
correct the three false claims (config.go:146, README.md:103-104,
env.example:4-5).
