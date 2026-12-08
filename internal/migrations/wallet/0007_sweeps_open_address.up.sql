-- Audit #149: CreateSweep counted open sweeps for an address and
-- then inserted — two concurrent creations (the executor loop and a
-- manual admin trigger) could both pass the count and open two
-- in-flight sweeps over the same deposit address. The partial
-- unique index makes one-open-sweep-per-address a database
-- invariant over exactly the open-state set the count used;
-- CreateSweep keeps the count as the friendly error and translates
-- the index violation into the same refusal.
CREATE UNIQUE INDEX sweeps_open_address_idx
    ON sweeps (address)
    WHERE state IN ('pending','funding','signed','broadcast');
