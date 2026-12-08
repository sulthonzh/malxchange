-- 0010_rate_limits: fixed-window rate-limit counters (audit issue
-- #104). ADR-0007's no-Redis stance leaves Postgres as the only shared
-- store, so per-IP request budgets and the aggregate per-account daily
-- code cap count here — one row per (bucket, subject, window), bumped
-- atomically by the api middleware.

CREATE TABLE rate_limit_counters (
    bucket       TEXT        NOT NULL,  -- login | register | code | code-daily
    subject      TEXT        NOT NULL,  -- client IP, or the code cap's account key
    window_start TIMESTAMPTZ NOT NULL,  -- fixed window the hits belong to
    hits         INT         NOT NULL DEFAULT 0,
    PRIMARY KEY (bucket, subject, window_start)
);
