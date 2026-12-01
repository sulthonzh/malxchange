-- Audit #86: one poison envelope wedged all settlement — every apply
-- error was fatal, so a single malformed trade.fill crash-looped the
-- sole Ledger writer forever. Failed envelopes now accrue persisted
-- attempts here; at the attempts cap the envelope is parked
-- (parked_at set) with a poison_event Incident for Wallet Ops, and
-- settlement continues with the rest of the batch.
CREATE TABLE dead_letters (
    envelope_id TEXT PRIMARY KEY,
    topic       TEXT NOT NULL,
    key         TEXT NOT NULL DEFAULT '',
    payload     JSONB NOT NULL,
    attempts    INT NOT NULL DEFAULT 0,
    last_error  TEXT NOT NULL DEFAULT '',
    parked_at   TIMESTAMPTZ,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

ALTER TABLE incidents DROP CONSTRAINT incidents_kind_check;
ALTER TABLE incidents ADD CONSTRAINT incidents_kind_check
    CHECK (kind IN ('reorg_invalidated_deposit','scale_mismatch','chain_error','poison_event'));
