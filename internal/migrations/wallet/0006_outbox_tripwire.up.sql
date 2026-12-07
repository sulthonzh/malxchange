-- Audit #145: a parked outbox head silently froze its whole key —
-- the relay parked exhausted rows at status='failed' with no
-- tripwire, while the wallet dead-letter path files a poison_event
-- Incident at its park transition. The relay now files an
-- 'outbox_failed' Incident at the pending→failed transition (in the
-- schemas that carry the incidents table — wallet is the one with
-- the Incident surface), so the kind CHECK widens to admit it.
ALTER TABLE incidents DROP CONSTRAINT incidents_kind_check;
ALTER TABLE incidents ADD CONSTRAINT incidents_kind_check
    CHECK (kind IN ('reorg_invalidated_deposit','scale_mismatch','chain_error','poison_event','outbox_failed'));
