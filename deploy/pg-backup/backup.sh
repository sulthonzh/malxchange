#!/bin/sh
# Nightly pg_dump loop: full -Fc dump at 03:00 UTC, keep MAL_BACKUP_KEEP
# (default 14) most recent dumps. Busybox-safe (no GNU date parsing).
#
# Issue #91 hardening — dumps carry KYC images and TOTP secrets, so the
# pipeline treats a plain same-host copy as the floor, not the goal:
#   MAL_BACKUP_AGE_RECIPIENT      age public key: dumps are encrypted
#                                 to it (file gets a .age suffix)
#   MAL_BACKUP_ENCRYPT_PASSPHRASE fallback symmetric encryption via
#                                 openssl (.enc suffix) when no age
#                                 recipient is set
#   MAL_BACKUP_OFFHOST_CMD        command run with the finished dump
#                                 path as $1, e.g.
#                                 'rclone copy "$1" s3:mybucket/malxchange-backups'
#   MAL_BACKUP_ALERT_WEBHOOK      URL POSTed a JSON {"text": …} alert
#                                 on ANY failure (dump, encryption,
#                                 off-host copy) — a failed backup must
#                                 never be a log line nobody reads.
# Encryption requested but unavailable is a failure (alerted), never a
# silent plain dump: the plain dump is retained on-host only and the
# off-host copy is skipped for that dump (#146). Restore rehearsal:
# `make restore-check`.
set -eu

KEEP="${MAL_BACKUP_KEEP:-14}"
echo "pg-backup: starting (keep=${KEEP}, schedule=03:00 UTC)"

alert() {
    msg="$1"
    echo "pg-backup: FAILED: ${msg}" >&2
    if [ -n "${MAL_BACKUP_ALERT_WEBHOOK:-}" ] && command -v curl >/dev/null 2>&1; then
        payload=$(printf '{"text":"malxchange pg-backup FAILED on %s: %s"}' "$(hostname)" "$(printf '%s' "${msg}" | sed 's/"/\\"/g')")
        curl -fsS -X POST -H 'Content-Type: application/json' -d "${payload}" \
            "${MAL_BACKUP_ALERT_WEBHOOK}" >/dev/null 2>&1 \
            || echo "pg-backup: alert webhook itself failed" >&2
    fi
}

# encrypt <plain> — replaces the plain dump with its encrypted form and
# echoes the new path; fails (non-zero) when encryption was requested
# but cannot be performed.
encrypt() {
    plain="$1"
    if [ -n "${MAL_BACKUP_AGE_RECIPIENT:-}" ]; then
        command -v age >/dev/null 2>&1 || { echo "age not installed but MAL_BACKUP_AGE_RECIPIENT is set"; return 1; }
        age -r "${MAL_BACKUP_AGE_RECIPIENT}" -o "${plain}.age" "${plain}" || return 1
        rm -f "${plain}"
        echo "${plain}.age"
    elif [ -n "${MAL_BACKUP_ENCRYPT_PASSPHRASE:-}" ]; then
        command -v openssl >/dev/null 2>&1 || { echo "openssl not installed but MAL_BACKUP_ENCRYPT_PASSPHRASE is set"; return 1; }
        openssl enc -aes-256-cbc -salt -pbkdf2 -in "${plain}" -out "${plain}.enc" \
            -pass env:MAL_BACKUP_ENCRYPT_PASSPHRASE || return 1
        rm -f "${plain}"
        echo "${plain}.enc"
    else
        echo "${plain}"
    fi
}

while true; do
    sleep 3600
    [ "$(date -u +%H)" != "03" ] && continue
    stamp=$(date -u +%Y%m%dT%H%M%SZ)
    out="/backups/malxchange-${stamp}.dump"
    echo "pg-backup: dumping to ${out}"
    if ! pg_dump --format=custom --file "${out}"; then
        rm -f "${out}"
        alert "pg_dump failed ($(date -u +%FT%TZ)) — previous dumps retained"
        continue
    fi
    # Fail closed (#146): when encryption was requested but failed, the
    # plain dump stays on this host only — it is never copied off-host.
    offhost_ok=1
    if ! final=$(encrypt "${out}"); then
        alert "encryption failed for ${out} — plain dump retained on-host ONLY, off-host copy SKIPPED; fix the encryption config"
        final="${out}"
        offhost_ok=0
    fi
    echo "pg-backup: wrote ${final} ($(du -h "${final}" | cut -f1))"
    if [ "${offhost_ok}" -eq 1 ] && [ -n "${MAL_BACKUP_OFFHOST_CMD:-}" ]; then
        if ! sh -c "${MAL_BACKUP_OFFHOST_CMD}" sh "${final}"; then
            alert "off-host copy failed for ${final} — the dump exists only on this host"
        fi
    fi
    ls -1t /backups/malxchange-*.dump* 2>/dev/null | tail -n +"$((KEEP + 1))" | while IFS= read -r old; do
        echo "pg-backup: pruning ${old}"
        rm -f "$old"
    done
    # skip past the rest of hour 03 so we dump once, not hourly
    sleep 3600
done
