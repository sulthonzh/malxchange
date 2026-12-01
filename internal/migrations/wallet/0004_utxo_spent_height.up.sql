-- Audit #82: the UTXO spend index was write-once — a spend marked in
-- a block a reorg later evicted could never be un-marked, because the
-- index did not record WHERE the spend happened. spent_height makes
-- rewind repair possible: on reorg, outputs spent inside the evicted
-- segment are restored and outputs created inside it are dropped.
-- NULL for rows spent before this migration: treated as spent below
-- any rewind window (never un-marked) — the safe direction.
ALTER TABLE utxos ADD COLUMN spent_height BIGINT;
