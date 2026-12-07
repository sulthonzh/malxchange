#!/bin/sh
# malxchange round-2 red proof: backup.sh pushes the PLAIN dump off-host
# after an encryption failure, contradicting its own contract.
#
# This is a DOCUMENTED COPY of deploy/pg-backup/backup.sh's backup loop:
# alert() and encrypt() are copied VERBATIM from the shipped script
# (sed lines 25-56 below). The loop body keeps the encrypt-failure branch
# (shipped lines 71-74) byte-identical. Exactly two modifications, both
# to infrastructure around the defect, never to the defect path itself:
#   (a) the while/sleep wrapper and hour-guard (scheduling, not backup
#       logic) are removed so the loop body runs once, now;
#   (b) pg_dump is stubbed to write a marker file (no database is
#       attached to this reproduction container).
# Encryption failure lever: MAL_BACKUP_AGE_RECIPIENT holds a malformed
# recipient, so the shipped `age -r` call fails and encrypt() returns 1,
# exactly the branch the shipped script's own comment promises is "a
# failure (alerted), never a silent plain dump".
set -eu

mkdir -p /backups /capture

# alert() + encrypt(), verbatim from the shipped script.
sed -n '25,56p' /app/backup.sh > /tmp/helpers.sh
. /tmp/helpers.sh

stamp=$(date -u +%Y%m%dT%H%M%SZ)
out="/backups/malxchange-${stamp}.dump"
echo "pg-backup: dumping to ${out}"
printf 'MALXCHANGE-PLAIN-DUMP-MARKER kyc-images-totp-secrets-plaintext\n' > "${out}"

if ! final=$(encrypt "${out}"); then
    alert "encryption failed for ${out} — plain dump retained on-host, fix the encryption config"
    final="${out}"
fi
echo "pg-backup: wrote ${final}"
if [ -n "${MAL_BACKUP_OFFHOST_CMD:-}" ]; then
    if ! sh -c "${MAL_BACKUP_OFFHOST_CMD}" sh "${final}"; then
        alert "off-host copy failed for ${final} — the dump exists only on this host"
    fi
fi

echo "=== RED ASSERTIONS ==="
echo "--- /backups (expect the plain .dump; no .age) ---"
ls -la /backups
echo "--- /capture (the off-host destination: the PLAIN dump landing here is the defect) ---"
ls -la /capture
echo "--- head of the captured file ---"
head -c 90 /capture/malxchange-*.dump; echo
