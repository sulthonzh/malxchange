#!/bin/sh
# Backup watchdog (issue #147): the pg-backup sidecar's healthcheck
# turns it unhealthy when no dump newer than 26h exists, but the
# webhook in backup.sh fires only for failures inside a backup run —
# a wedged or crash-looped sidecar alerted nobody. This companion
# re-checks the healthcheck's own predicate from outside the backup
# loop (shared /backups mount, read-only) and POSTs the same
# {"text": …} alert shape to MAL_BACKUP_ALERT_WEBHOOK when the
# newest dump goes stale: once per episode, re-alerting daily while
# it stays stale. Episode state is a timestamp file in the
# container's writable layer, so a watchdog recreate can re-alert
# once — noisy beats silent for a dead backup pipeline.
#
# Without MAL_BACKUP_ALERT_WEBHOOK the watchdog still logs staleness
# hourly, so `docker logs` shows it even on unalerted installs.
set -u

STALE_MIN=1560          # 26h — the pg-backup healthcheck's window
REALERT_AFTER=86400     # seconds between repeat alerts while stale
STATE="/tmp/pg-backup-health-alert.state"

alert() {
    msg="$1"
    echo "pg-backup-watchdog: STALE: ${msg}" >&2
    if [ -n "${MAL_BACKUP_ALERT_WEBHOOK:-}" ] && command -v curl >/dev/null 2>&1; then
        payload=$(printf '{"text":"malxchange pg-backup STALE on %s: %s"}' "$(hostname)" "$(printf '%s' "${msg}" | sed 's/"/\\"/g')")
        curl -fsS -X POST -H 'Content-Type: application/json' -d "${payload}" \
            "${MAL_BACKUP_ALERT_WEBHOOK}" >/dev/null 2>&1 \
            || echo "pg-backup-watchdog: alert webhook itself failed" >&2
    fi
}

echo "pg-backup-watchdog: starting (stale after ${STALE_MIN}min without a dump)"
BOOT=$(date -u +%s)
while true; do
    if find /backups -name 'malxchange-*.dump*' -mmin -"${STALE_MIN}" 2>/dev/null | grep -q .; then
        # A fresh dump exists: the episode, if any, is over.
        rm -f "${STATE}"
    else
        now=$(date -u +%s)
        # First-dump grace, mirroring the healthcheck's 24h
        # start_period: a fresh install has no dump until the first
        # nightly run, which is not an episode.
        if [ $((now - BOOT)) -ge 86400 ]; then
            last=0
            [ -f "${STATE}" ] && last=$(cat "${STATE}" 2>/dev/null || echo 0)
            case "${last}" in ''|*[!0-9]*) last=0 ;; esac
            if [ $((now - last)) -ge "${REALERT_AFTER}" ]; then
                alert "no dump newer than 26h in /backups — the pg-backup sidecar is wedged, crash-looping, or down"
                echo "${now}" >"${STATE}"
            fi
        fi
    fi
    sleep 3600
done
