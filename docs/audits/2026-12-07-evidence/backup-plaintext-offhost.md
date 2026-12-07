# Red proof: encryption failure pushes the PLAIN dump off-host (S2)

Finding: `deploy/pg-backup/backup.sh`, on an `encrypt()` failure, sets
`final="${out}"` (the plain dump, shipped line 73) and the off-host push then
ships that plain file, while the alert text claims "plain dump retained
on-host" - contradicting the script's own contract (lines 19-20) and
`deploy/README.md:153-154`.

Reproduction: a DOCUMENTED COPY of the loop. `alert()` and `encrypt()` are
copied VERBATIM from the shipped script (`sed -n '25,56p'`); the
encrypt-failure branch is byte-identical; exactly two infrastructure
modifications, both outside the defect path: the hour-guard/sleep wrapper
removed, `pg_dump` stubbed to write a marker. See `backup-red-run.sh` in
this directory.

```bash
# svr1, image built from the shipped Dockerfile (postgres:17-alpine + age rclone curl)
docker build -q -t malxchange-pg-backup-red /srv/buildwork/malxchange-red/deploy/pg-backup/
docker run --rm \
  -v /srv/buildwork/malxchange-red/deploy/pg-backup/backup.sh:/app/backup.sh:ro \
  -v /srv/buildwork/malxchange-red/docs/audits/2026-12-07-evidence/backup-red-run.sh:/red/backup-red.sh:ro \
  -e MAL_BACKUP_AGE_RECIPIENT=age1notavalidrecipient \
  -e 'MAL_BACKUP_OFFHOST_CMD=cp "$1" /capture/' \
  malxchange-pg-backup-red sh /red/backup-red.sh
```

Verbatim output:

```
synced
sha256:79a7fd0eaa4cda70ae0579c062d73a834c015892138121526b9651dd09c7b7ae
image-built
pg-backup: dumping to /backups/malxchange-20261207T005051Z.dump
pg-backup: wrote /backups/malxchange-20261207T005051Z.dump
age: error: malformed recipient "age1notavalidrecipient": invalid character data part: s[1]=111
age: report unexpected or unhelpful errors at https://filippo.io/age/report
pg-backup: FAILED: encryption failed for /backups/malxchange-20261207T005051Z.dump — plain dump retained on-host, fix the encryption config
=== RED ASSERTIONS ===
--- /backups (expect the plain .dump; no .age) ---
total 12
drwxr-xr-x    2 root     root          4096 Dec  7 00:50 .
drwxr-xr-x    1 root     root          4096 Dec  7 00:50 ..
-rw-r--r--    1 root     root          63 Dec  7 00:50 malxchange-20261207T005051Z.dump
--- /capture (the off-host destination: the PLAIN dump landing here is the defect) ---
total 12
drwxr-xr-x    2 root     root          4096 Dec  7 00:50 .
drwxr-xr-x    1 root     root          4096 Dec  7 00:50 ..
-rw-r--r--    1 root     root          63 Dec  7 00:50 malxchange-20261207T005051Z.dump
--- head of the captured file ---
MALXCHANGE-PLAIN-DUMP-MARKER kyc-images-totp-secrets-plaintext
```

Verdict: **RED-PROVEN** - the off-host destination contains the PLAIN dump
(readable marker) after the encryption failure. The fail-closed fix: skip
the off-host push (or fail the run) when encryption was requested and
failed; the one line to change is shipped `backup.sh` line 73
(`final="${out}"`).
