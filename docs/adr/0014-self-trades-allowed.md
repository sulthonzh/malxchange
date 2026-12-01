# ADR-0014: Self-trades are allowed

A Member's buy and sell Orders can meet in the book — the engine has never checked the counterparty, and no layer rejected the cross. Until this ADR the policy was undefined (audit issue #106), and the one place it leaked was the WebSocket hub: the sell-side personal Fill was suppressed when buyer and seller were the same Member, so a self-trading Member's own feed silently missed a Fill their Journal carries.

**Decision: self-trades are allowed.** The engine matches any counterparty, including the taker's own resting Order; settlement settles both sides independently (each side's hold is consumed, each side is credited gross minus its own Fee — a self-fill is two ordinary half-fills that happen to share a Member); the hub delivers **both** personal Fills to the Member, one per side, each naming its own Order and Fee.

## Considered options

- **Prevent self-trades at placement / matching** (reject or skip own Orders, the STP modes of larger venues): rejected for v1 — it changes matching semantics for every Member to solve a harm this venue does not currently face (no public ranking or volume incentive to wash against), and a resting Order becoming unmatchable-by-its-owner is its own surprise. If wash-trading abuse ever matters, prevention belongs in the engine as an explicit STP mode, decided by its own ADR.

## Consequences

- A Member can move funds between their own available and frozen balances and pay both sides' Fees by crossing their own Orders; the Journal and the personal WS feed both show the full picture, so the behaviour is at least transparent to the Member doing it.
- Pinned by tests at each layer: the engine crosses a self-match (engine unit test), settlement folds a self-fill exactly once with both sides' entries (wallet IT), and the hub fans out both personal Fills (hub unit test).
