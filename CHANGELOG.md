# Changelog

All notable changes to malxchange are recorded here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project
versions follow [Semantic Versioning](https://semver.org/): tags are
`vMAJOR.MINOR.PATCH`, and pushing one builds and publishes the service
images to GHCR and cuts the GitHub Release (`.github/workflows/release.yml`,
audit issue #119).

## [Unreleased]

### Fixed

- BTC/LTC auto-sweeps always failed (#158): a sweep is created at
  the deposit address's full UTXO balance, and the consolidation
  output named that same full amount, so the build had no source
  for its fee and `BuildSign` refused it (`outputs >= inputs`).
  `driveSweep` now reserves the fee out of the swept amount — the
  UTXO mirror of the native fee allowance — via the new
  `btc.SweepFeeReserveSat` (the fee `BuildSign` targets for the
  input count at the live rate, plus the change-dust margin, which
  returns to the hot address as change). A balance that cannot
  cover the reserve fails once with the native path's clear reason
  instead of the misleading build error. Sweep lifecycle and dust
  integration tests land alongside.
- Round-2 S3 remainder (#149, items 3–12): settle-attempts cap no
  longer counts connection-class failures; sweep creation is backed
  by a partial unique index (migration 0006) instead of
  count-then-insert alone; Authenticator bind-confirm and unbind
  consume their TOTP step like the money paths; the edge pins
  X-Forwarded-For so the rate limiter's first hop is trustworthy;
  executor mark errors are logged, not discarded; the wallet refuses
  to boot when MAL_WALLET_NET and MAL_CHAIN_NET disagree;
  redpanda-setup joins the compose resource governance; stale
  comments corrected; happy-dom lockfile residue pruned; an
  integration test now drives the executor's depth<0 eviction path.

## [0.1.0] - 2026-12-01

### Added

- Release plumbing: tag-triggered workflow publishing the production
  images (`api`, `exchange`, `market`, `wallet`, `admin-api`, `admin`,
  `web`) to GHCR and creating a GitHub Release per tag (#119).
- This changelog.

### Removed

- Dead code and debug output (#117): `APPLYDEBUG`/`RECOVER-DEBUG` log
  lines in the exchange service, the callerless `jsonUnmarshal` wrapper
  and `TronFundBuffer` config field in the wallet service, dead
  `_ = built` / `_ = fundingTxid` assignments, the duplicated error check
  in the outbox relay, the dead `placeToWire` nil check in the exchange
  engine, the production-callerless `money.TrimScale`, the unused
  `happy-dom` devDependency and callerless `marketName` export in the
  member web app, the generated-but-unread `MAL_PEPPER` secret, and the
  unreferenced `research/legacy-schema/` snapshot.
