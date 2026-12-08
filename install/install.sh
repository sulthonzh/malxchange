#!/usr/bin/env bash
# malxchange single-host installer (spec #20, ADR-0007).
#
#   install/install.sh --domain exchange.example.com [--admin-domain ...]
#                      [--repo-root /path/to/checkout] [--with-chains]
#                      [--backup-encrypt] [--backup-offhost s3:bucket/path]
#                      [--backup-alert-webhook https://hooks.example/…]
#
# Chain nodes (btcd/ltcd) are OFF by default (issue #89): they sync
# simnet unless MAL_CHAIN_NET=mainnet, and a mainnet sync wants 100GB+
# of disk — far beyond the recommended 40 GB host. --with-chains opts
# in; --without-chains is accepted for compatibility and is the default.
#
# Backup hardening (issue #147): the #91 hooks used to be manual .env
# surgery after install, so a default install silently produced
# same-host, unencrypted, unalerted dumps. --backup-encrypt mints an
# age keypair (recipient into .env; the identity is printed once and
# stored root-only with the credentials), --backup-offhost provisions
# the rclone config + off-host command, and --backup-alert-webhook
# wires failure alerting. With any backup flag set, a weekly cron.d
# entry schedules the restore rehearsal.
#
# Idempotent: re-running preserves every existing secret in deploy/.env
# and converges the stack (`docker compose up -d --wait`). The first-run
# bootstrap of business data (first Employee, seed Coins BTC/ETH/USDT and
# Markets BTC/USDT + ETH/USDT) lands with the slices that own those
# tables (#22 wallet, #21 exchange, #25 admin) — each adds its seed step
# to the bootstrap phase at the bottom of this script.
set -euo pipefail

DOMAIN=""
ADMIN_DOMAIN=""
REPO_ROOT=""
WITH_CHAINS=0
BACKUP_ENCRYPT=0
BACKUP_OFFHOST=""
BACKUP_ALERT_WEBHOOK=""

say()  { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33mWARNING:\033[0m %s\n' "$*" >&2; }
die()  { printf '\033[1;31mERROR:\033[0m %s\n' "$*" >&2; exit 1; }

while [ $# -gt 0 ]; do
    case "$1" in
        --domain)       DOMAIN="${2:?}"; shift 2 ;;
        --admin-domain) ADMIN_DOMAIN="${2:?}"; shift 2 ;;
        --repo-root)    REPO_ROOT="${2:?}"; shift 2 ;;
        --with-chains)    WITH_CHAINS=1; shift ;;
        --without-chains) WITH_CHAINS=0; shift ;;
        --backup-encrypt)      BACKUP_ENCRYPT=1; shift ;;
        --backup-offhost)      BACKUP_OFFHOST="${2:?}"; shift 2 ;;
        --backup-alert-webhook) BACKUP_ALERT_WEBHOOK="${2:?}"; shift 2 ;;
        -h|--help)      sed -n '2,28p' "$0"; exit 0 ;;
        *) die "unknown option: $1" ;;
    esac
done

[ -n "$DOMAIN" ] || die "--domain is required (e.g. install/install.sh --domain exchange.example.com)"
ADMIN_DOMAIN="${ADMIN_DOMAIN:-admin.${DOMAIN}}"
[ -n "$REPO_ROOT" ] || REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DEPLOY_DIR="${REPO_ROOT}/deploy"
ENV_FILE="${DEPLOY_DIR}/.env"
CRED_DIR="${MAL_CRED_DIR:-/root/malxchange}"
CRED_FILE="${CRED_DIR}/credentials.txt"
COMPOSE="docker compose -f ${DEPLOY_DIR}/docker-compose.yaml"

command -v openssl >/dev/null || die "openssl is required"
gen() { openssl rand -hex 24; }

# ---------------------------------------------------------------- preflight
say "preflight"
[ -S /var/run/docker.sock ] || docker info >/dev/null 2>&1 || die "docker is not reachable (is the daemon running? is your user in the docker group?)"
docker compose version >/dev/null 2>&1 || die "the docker compose plugin is required"

docker_major() { docker version --format '{{.Server.Version}}' | cut -d. -f1; }
[ "$(docker_major)" -ge 24 ] || warn "docker server $(docker version --format '{{.Server.Version}}') < 24 is untested"

free_gb() { df -k "$1" 2>/dev/null | tail -1 | awk '{print int($4/1048576)}' || true; }
DATA_ROOT="$(docker info --format '{{.DockerRootDir}}' 2>/dev/null || echo /var/lib/docker)"
AVAIL="$(free_gb "${DATA_ROOT}")"; [ -n "${AVAIL:-}" ] || AVAIL="$(free_gb /)"
if [ "${WITH_CHAINS}" = 1 ]; then
    [ "${AVAIL:-999}" -ge 120 ] || die "only ${AVAIL}GB free under ${DATA_ROOT} — chain nodes with --txindex want 100GB+ (mainnet) on top of the stack; free space, drop --with-chains, or keep chains on simnet data volumes you can prune"
else
    [ "${AVAIL:-999}" -ge 20 ] || die "only ${AVAIL}GB free under ${DATA_ROOT} — the stack alone wants ~20GB"
fi

port_free() { ! (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null; }
if ! ${COMPOSE} ps -q caddy >/dev/null 2>&1 || [ -z "$(${COMPOSE} ps -q caddy)" ]; then
    port_free 80  || die "port 80 is already in use"
    port_free 443 || die "port 443 is already in use"
fi
say "preflight ok (docker $(docker version --format '{{.Server.Version}}'), ${AVAIL}GB free)"

# ------------------------------------------------------------ .env (merge)
say "generating ${ENV_FILE} (existing secrets preserved)"
touch "${ENV_FILE}"; chmod 600 "${ENV_FILE}"
env_set() { grep -qE "^$1=" "${ENV_FILE}"; }
env_add() { # key, value — never overwrites an existing line (idempotency)
    env_set "$1" && return
    printf '%s=%s\n' "$1" "$2" >>"${ENV_FILE}"
}
env_add MAL_DOMAIN                  "${DOMAIN}"
env_add MAL_ACME_EMAIL              "admin@${DOMAIN}"
env_add MAL_ADMIN_DOMAIN            "${ADMIN_DOMAIN}"
# The first super-admin's login (one-time password generated at the
# bootstrap phase below; the password itself never lives in .env).
env_add MAL_ADMIN_BOOTSTRAP_EMAIL    "admin@${DOMAIN}"
env_add MAL_PG_SUPERUSER            malxchange
env_add MAL_PG_SUPERUSER_PASSWORD   "$(gen)"
env_add MAL_PG_DATABASE             malxchange
env_add MAL_PG_PASSWORD_API         "$(gen)"
env_add MAL_PG_PASSWORD_EXCHANGE    "$(gen)"
env_add MAL_PG_PASSWORD_MARKET      "$(gen)"
env_add MAL_PG_PASSWORD_WALLET      "$(gen)"
env_add MAL_PG_PASSWORD_ADMIN       "$(gen)"
env_add MAL_KAFKA_USER              malxchange
env_add MAL_KAFKA_PASSWORD          "$(gen)"
env_add MAL_BTCD_RPCUSER            malxchange
env_add MAL_BTCD_RPCPASSWORD        "$(gen)"
env_add MAL_LTCD_RPCUSER            malxchange
env_add MAL_LTCD_RPCPASSWORD        "$(gen)"
env_add MAL_HOT_KEYSTORE_PASSPHRASE "$(gen)"
env_add MAL_BACKUP_DIR              "${DEPLOY_DIR}/backups"
env_add MAL_BACKUP_KEEP             14

mkdir -p "${CRED_DIR}"; chmod 700 "${CRED_DIR}"
if [ ! -f "${CRED_FILE}" ]; then
    say "recording generated credentials in ${CRED_FILE} (root-only)"
    {
        echo "# malxchange credentials — generated $(date -u +%FT%TZ) by install.sh"
        echo "# Keep this file secret. Re-running the installer does NOT rotate these."
        grep -E '^(MAL_PG_SUPERUSER|MAL_PG_SUPERUSER_PASSWORD|MAL_PG_PASSWORD_|MAL_KAFKA_USER|MAL_KAFKA_PASSWORD|MAL_BTCD_RPC|MAL_LTCD_RPC|MAL_HOT_KEYSTORE_PASSPHRASE)' "${ENV_FILE}"
    } >"${CRED_FILE}"
    chmod 600 "${CRED_FILE}"
fi
mkdir -p "${DEPLOY_DIR}/backups"

# ------------------------------------------------------- backup hooks
# Issue #147 provisioning: with the --backup-* flags, a fresh install
# produces encrypted, off-host-pushed, alerting backups with no manual
# .env surgery. All steps are idempotent like the rest of the
# installer (env_add never overwrites; the keypair is minted once).
AGE_IDENTITY_FILE="${CRED_DIR}/age-identity.txt"
AGE_MINTED=0
if [ "${BACKUP_ENCRYPT}" = 1 ]; then
    if env_set MAL_BACKUP_AGE_RECIPIENT; then
        say "backup encryption already provisioned (MAL_BACKUP_AGE_RECIPIENT is set)"
        [ -f "${AGE_IDENTITY_FILE}" ] || warn "the age identity ${AGE_IDENTITY_FILE} is missing — restores need the identity matching MAL_BACKUP_AGE_RECIPIENT; keep it with your restore procedure"
    else
        command -v age-keygen >/dev/null || die "--backup-encrypt needs age-keygen on the host — install the 'age' package, then re-run"
        age-keygen -o "${AGE_IDENTITY_FILE}" 2>/dev/null
        chmod 600 "${AGE_IDENTITY_FILE}"
        AGE_RECIPIENT="$(grep -E '^# public key:' "${AGE_IDENTITY_FILE}" | awk '{print $NF}')"
        [ -n "${AGE_RECIPIENT}" ] || die "age-keygen produced no public key in ${AGE_IDENTITY_FILE}"
        env_add MAL_BACKUP_AGE_RECIPIENT "${AGE_RECIPIENT}"
        AGE_MINTED=1
        {
            echo ""
            echo "# Backup age identity (issue #147): the private key matching MAL_BACKUP_AGE_RECIPIENT"
            echo "# lives at ${AGE_IDENTITY_FILE}. Restores use it via:"
            echo "#   MAL_BACKUP_AGE_IDENTITY=${AGE_IDENTITY_FILE} make restore-check"
        } >>"${CRED_FILE}"
        chmod 600 "${CRED_FILE}"
        say "backup encryption provisioned (age recipient ${AGE_RECIPIENT})"
    fi
fi
if [ -n "${BACKUP_OFFHOST}" ]; then
    env_add MAL_BACKUP_OFFHOST_CMD "rclone copy \"\$1\" ${BACKUP_OFFHOST}"
    env_add MAL_BACKUP_RCLONE_DIR "${DEPLOY_DIR}/rclone"
    RCLONE_CONF="${DEPLOY_DIR}/rclone/rclone.conf"
    mkdir -p "${DEPLOY_DIR}/rclone"
    if [ ! -f "${RCLONE_CONF}" ]; then
        REMOTE_NAME="${BACKUP_OFFHOST%%:*}"
        cat >"${RCLONE_CONF}" <<RCLONE_EOF
# rclone remotes for the pg-backup off-host copy (issue #147). The
# sidecar mounts this file read-only (RCLONE_CONFIG points at it), so
# remote credentials live here — never in MAL_BACKUP_OFFHOST_CMD,
# where docker compose config / docker inspect output would show
# them. Fill in the credentials for the remote below; until then the
# off-host copy fails and alerts, it does not silently skip.
[${REMOTE_NAME}]
type = s3
provider = Other
access_key_id = REPLACE-ME
secret_access_key = REPLACE-ME
endpoint =
RCLONE_EOF
        chmod 600 "${RCLONE_CONF}"
        warn "wrote ${RCLONE_CONF} from a template — fill in the '${REMOTE_NAME}' remote's credentials before the first nightly run"
    fi
    say "backup off-host copy provisioned (${BACKUP_OFFHOST})"
fi
if [ -n "${BACKUP_ALERT_WEBHOOK}" ]; then
    env_add MAL_BACKUP_ALERT_WEBHOOK "${BACKUP_ALERT_WEBHOOK}"
    say "backup failure alerting provisioned (webhook)"
fi
if [ "${BACKUP_ENCRYPT}" = 1 ] || [ -n "${BACKUP_OFFHOST}" ]; then
    # Restore rehearsal on a schedule (issue #147): a weekly cron.d
    # entry restores the newest dump into a throwaway Postgres and
    # runs the Ledger fold check, unattended.
    CRON_FILE=/etc/cron.d/malxchange-restore-check
    if [ -w /etc/cron.d ]; then
        {
            echo "# malxchange restore rehearsal (issue #147) — weekly; installed by install.sh."
            echo "MAL_BACKUP_DIR=${DEPLOY_DIR}/backups"
            [ -f "${AGE_IDENTITY_FILE}" ] && echo "MAL_BACKUP_AGE_IDENTITY=${AGE_IDENTITY_FILE}"
            echo "30 4 * * 0 root cd ${REPO_ROOT} && make restore-check >>/var/log/malxchange-restore-check.log 2>&1"
        } >"${CRON_FILE}"
        chmod 644 "${CRON_FILE}"
        say "restore rehearsal scheduled weekly (Sun 04:30 UTC, ${CRON_FILE})"
    else
        warn "cannot write /etc/cron.d — schedule the restore rehearsal manually: MAL_BACKUP_DIR=${DEPLOY_DIR}/backups make -C ${REPO_ROOT} restore-check"
    fi
fi

# ------------------------------------------------------------------- boot
say "building images"
(cd "${DEPLOY_DIR}" && docker compose -f docker-compose.yaml build)

PROFILE_ARGS=()
[ "${WITH_CHAINS}" = 1 ] && PROFILE_ARGS=(--profile chains)

say "starting the stack (healthcheck-gated)"
(cd "${DEPLOY_DIR}" && docker compose -f docker-compose.yaml ${PROFILE_ARGS[@]+"${PROFILE_ARGS[@]}"} up -d --wait)

# ---------------------------------------------------------------- bootstrap
# Phase: post-boot verification + business bootstrap. The first
# Employee (spec #25, ADR-0007/ADR-0012) is created here; Coins and
# Markets seeding is appended by slices #21/#22 as their tables land.

# The first super-admin comes from one-time credentials generated here:
# handed to the admin-api internal RPC over the compose network
# (refused forever once any Employee exists), printed once below, and
# appended to the root-only credentials file. First login forces a
# password change + TOTP enrollment, so the printed password is
# single-use. Env-file standing passwords and manual seed SQL are
# rejected by ADR-0012.
say "bootstrapping the first Employee"
BOOT_EMAIL="$(grep -E '^MAL_ADMIN_BOOTSTRAP_EMAIL=' "${ENV_FILE}" | head -1 | cut -d= -f2-)"
BOOT_EMAIL="${BOOT_EMAIL:-admin@${DOMAIN}}"
BOOT_PASS="$(gen)"
BOOT_RC=0
BOOT_OUT="$(printf '{"email":"%s","password":"%s"}\n' "${BOOT_EMAIL}" "${BOOT_PASS}" |
    (cd "${DEPLOY_DIR}" && docker compose -f docker-compose.yaml exec -T admin-api /app -bootstrap-first-employee))" || BOOT_RC=$?
case "${BOOT_RC}" in
    0)
        case "${BOOT_OUT}" in
            bootstrapped*)
                say "first Employee created: ${BOOT_EMAIL}"
                {
                    echo ""
                    echo "# First Employee (one-time password — setup is forced on first login)"
                    echo "# generated $(date -u +%FT%TZ); the printed password is single-use"
                    echo "MAL_ADMIN_BOOTSTRAP_EMAIL=${BOOT_EMAIL}"
                    echo "MAL_ADMIN_BOOTSTRAP_PASSWORD=${BOOT_PASS}"
                } >>"${CRED_FILE}"
                chmod 600 "${CRED_FILE}"
                ;;
            exists*)
                say "first Employee already exists — bootstrap skipped (recover a lost one via install/break-glass.md, ADR-0012)"
                ;;
            *)
                die "unexpected bootstrap answer: ${BOOT_OUT}"
                ;;
        esac
        ;;
    *)
        die "bootstrap RPC failed (rc=${BOOT_RC}): ${BOOT_OUT}"
        ;;
esac

say "verifying services"
FAILED=0
for svc in postgres redpanda redpanda-console api exchange market wallet admin-api admin caddy pg-backup pg-backup-watchdog; do
    STATE="$(cd "${DEPLOY_DIR}" && docker compose -f docker-compose.yaml ps "$svc" --format '{{.State}} {{.Health}}' 2>/dev/null | head -1)"
    case "${STATE}" in
        running*|exited*) printf '  %-16s %s\n' "$svc" "${STATE}";;
        *) printf '  %-16s %s\n' "$svc" "${STATE:-missing}"; FAILED=1 ;;
    esac
done
if [ "${WITH_CHAINS}" = 1 ]; then
    for svc in btcd ltcd; do
        STATE="$(cd "${DEPLOY_DIR}" && docker compose -f docker-compose.yaml --profile chains ps "$svc" --format '{{.State}}' 2>/dev/null | head -1)"
        printf '  %-16s %s\n' "$svc" "${STATE:-missing}"
    done
fi
[ "${FAILED}" = 0 ] || die "one or more services are unhealthy — inspect with: ${COMPOSE} ps"

# ----------------------------------------------------------------- summary
say "install complete"
cat <<SUMMARY

  member surface    https://${DOMAIN}            (web app lands with issue #24)
  admin surface     https://${ADMIN_DOMAIN}
  broker console    ssh -L 8090:localhost:8090 <this-host>  → http://localhost:8090
  credentials       ${CRED_FILE} (root-only)
  environment       ${ENV_FILE}
  backups           ${DEPLOY_DIR}/backups (nightly 03:00 UTC, keep 14)
$(if [ "${BACKUP_ENCRYPT}" = 1 ]; then echo "  backup encryption age — recipient in ${ENV_FILE}, identity at ${AGE_IDENTITY_FILE}"; else echo "  backup encryption OFF — re-run with --backup-encrypt (dumps hold KYC images + TOTP secrets)"; fi)
$(if [ -n "${BACKUP_OFFHOST}" ]; then echo "  backup off-host   ${BACKUP_OFFHOST} (rclone config: ${DEPLOY_DIR}/rclone/rclone.conf)"; else echo "  backup off-host   OFF — re-run with --backup-offhost s3:bucket/path (backups share this host's fate)"; fi)
$(if [ -n "${BACKUP_ALERT_WEBHOOK}" ]; then echo "  backup alerting   webhook (run failures + stale-backup watchdog)"; fi)

$(if [ "${WITH_CHAINS}" = 1 ]; then echo "  chain nodes     ENABLED (simnet by default; set MAL_CHAIN_NET=mainnet + MAL_WALLET_NET=mainnet in ${ENV_FILE} for mainnet)"; else echo "  chain nodes     disabled — re-run with --with-chains to enable btcd/ltcd (simnet by default; mainnet wants 100GB+ disk)"; fi)

  Next steps:
    1. Point DNS A records for ${DOMAIN} and ${ADMIN_DOMAIN} at this host
       and keep ports 80/443 reachable — Caddy obtains real ACME
       certificates for both domains automatically on first request
       (account: MAL_ACME_EMAIL in ${ENV_FILE}).
    2. Sign in to the admin surface with the first Employee's one-time
       password (in ${CRED_FILE}) — you will be forced to set a new
       password and enroll two-factor authentication.
    3. Key ceremony before accepting real deposits (issue #22 runbook).

SUMMARY

if [ "${AGE_MINTED}" = 1 ]; then
    # Issue #147: the age identity is printed exactly once, here —
    # it is also stored root-only at ${AGE_IDENTITY_FILE}, and a copy
    # must live off this host with the restore procedure. Without it,
    # encrypted dumps cannot be restored.
    say "backup age identity — printed ONCE; keep a copy off this host"
    cat "${AGE_IDENTITY_FILE}"
    echo "  (stored root-only at ${AGE_IDENTITY_FILE}; restores use it via"
    echo "   MAL_BACKUP_AGE_IDENTITY=${AGE_IDENTITY_FILE} make restore-check)"
fi
