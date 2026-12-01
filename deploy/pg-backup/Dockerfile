# pg-backup sidecar (issue #91): the stock Postgres client image plus
# the backup pipeline's helpers — age for encryption at rest, rclone
# for off-host copies, curl for the failure-alert webhook. backup.sh
# fails loudly (alert) when a configured tool is missing, so a silent
# downgrade to plain same-host dumps cannot happen.
FROM docker.io/library/postgres:17-alpine
RUN apk add --no-cache age rclone curl
