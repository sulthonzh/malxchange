#!/bin/sh
# Restore rehearsal (issue #91): restore the newest backup into a
# throwaway Postgres container and assert the Ledger fold check — the
# same invariant internal/wallet.VerifyFold enforces in production
# (per Coin, Ledger balances == Journal fold). A backup that has never
# been restored is a hope, not a backup; run this after any backup
# config change and on a schedule (see deploy/README.md "Backups").
#
# Usage: deploy/pg-backup/restore-check.sh [backup-dir]
#   Encrypted dumps decrypt with MAL_BACKUP_AGE_IDENTITY (age key file)
#   or MAL_BACKUP_ENCRYPT_PASSPHRASE (openssl), matching backup.sh.
set -eu

BACKUP_DIR="${1:-${MAL_BACKUP_DIR:-deploy/backups}}"
NAME="malx-restore-check"
WORK="$(mktemp -d)"
cleanup() {
    docker rm -f "${NAME}" >/dev/null 2>&1 || true
    rm -rf "${WORK}"
}
trap cleanup EXIT

newest="$(ls -1t "${BACKUP_DIR}"/malxchange-*.dump* 2>/dev/null | head -1 || true)"
[ -n "${newest}" ] || { echo "restore-check: no dumps found in ${BACKUP_DIR}" >&2; exit 1; }
echo "restore-check: newest backup is ${newest}"

plain="${WORK}/restore.dump"
case "${newest}" in
    *.age)
        : "${MAL_BACKUP_AGE_IDENTITY:?set MAL_BACKUP_AGE_IDENTITY to the age identity file for this backup}"
        age -d -i "${MAL_BACKUP_AGE_IDENTITY}" -o "${plain}" "${newest}"
        ;;
    *.enc)
        : "${MAL_BACKUP_ENCRYPT_PASSPHRASE:?set MAL_BACKUP_ENCRYPT_PASSPHRASE to decrypt this backup}"
        openssl enc -d -aes-256-cbc -pbkdf2 -in "${newest}" -out "${plain}" \
            -pass env:MAL_BACKUP_ENCRYPT_PASSPHRASE
        ;;
    *)
        cp "${newest}" "${plain}"
        ;;
esac

docker rm -f "${NAME}" >/dev/null 2>&1 || true
docker run -d --name "${NAME}" \
    -e POSTGRES_USER=postgres -e POSTGRES_PASSWORD=restore-check \
    -e POSTGRES_DB=malxchange \
    docker.io/library/postgres:17-alpine >/dev/null
for i in $(seq 1 30); do
    if docker exec "${NAME}" pg_isready -U postgres >/dev/null 2>&1; then break; fi
    [ "${i}" = 30 ] && { echo "restore-check: throwaway Postgres never became ready" >&2; exit 1; }
    sleep 1
done

docker exec -i "${NAME}" pg_restore -U postgres -d malxchange --no-owner < "${plain}"
echo "restore-check: pg_restore completed"

psql_check() {
    docker exec "${NAME}" psql -U postgres -d malxchange -v ON_ERROR_STOP=1 -Atc "$1"
}

schemas="$(psql_check "SELECT count(*) FROM pg_namespace WHERE nspname IN ('api','exchange','market','wallet','admin')")"
[ "${schemas}" = "5" ] || { echo "restore-check: expected 5 service schemas, found ${schemas}" >&2; exit 1; }

# The fold check (wallet.VerifyFold as SQL, schema-qualified): any
# Coin whose Ledger totals disagree with its Journal fold fails the
# rehearsal.
bad="$(docker exec "${NAME}" psql -U postgres -d malxchange -v ON_ERROR_STOP=1 -Atc "
    SELECT count(*) FROM wallet.coins c
    LEFT JOIN (SELECT coin, SUM(avail_delta) AS a, SUM(frozen_delta) AS f
               FROM wallet.journal GROUP BY coin) j ON j.coin = c.name
    LEFT JOIN (SELECT coin, SUM(available) AS a, SUM(frozen) AS f
               FROM wallet.ledger_accounts GROUP BY coin) l ON l.coin = c.name
    WHERE COALESCE(l.a, 0) <> COALESCE(j.a, 0)
       OR COALESCE(l.f, 0) <> COALESCE(j.f, 0)")"
[ "${bad}" = "0" ] || { echo "restore-check: Ledger fold check FAILED (${bad} coin(s) disagree with the Journal)" >&2; exit 1; }

echo "restore-check: OK — ${newest} restores and the Ledger fold check passes"
