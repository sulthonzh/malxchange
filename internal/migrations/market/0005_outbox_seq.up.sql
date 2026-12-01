-- Audit #80: per-key publish ordering needs a monotonic claim key.
-- created_at cannot provide it (rows enqueued in one transaction share
-- the transaction timestamp, and the old relay sorted with an unstable
-- sort). seq is assigned in insert order, so (topic, key, seq) is the
-- enqueue order the relay must publish in. Existing rows are numbered
-- in physical order — they are history; ordering binds from here on.
ALTER TABLE outbox ADD COLUMN seq BIGSERIAL;

-- Backs the claim query earlier-sibling check: an unpublished row
-- (pending, publishing, or parked in failed) defers every later row
-- of its (topic, key).
CREATE INDEX outbox_key_order_idx ON outbox (topic, key, seq)
    WHERE status IN ('pending', 'publishing', 'failed');
