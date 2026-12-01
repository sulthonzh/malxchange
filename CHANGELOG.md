# Changelog

All notable changes to malxchange are recorded here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project
versions follow [Semantic Versioning](https://semver.org/): tags are
`vMAJOR.MINOR.PATCH`, and pushing one builds and publishes the service
images to GHCR and cuts the GitHub Release (`.github/workflows/release.yml`,
audit issue #119).

## [Unreleased]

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
