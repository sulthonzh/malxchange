ALTER TABLE incidents DROP CONSTRAINT incidents_kind_check;
ALTER TABLE incidents ADD CONSTRAINT incidents_kind_check
    CHECK (kind IN ('reorg_invalidated_deposit','scale_mismatch','chain_error','poison_event'));
