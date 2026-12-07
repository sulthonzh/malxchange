# malxchange Round-2 Re-Audit — 2026-12-07

**Scope:** re-audit of the 2026-10-26 whole-system audit's outcomes (47 issues filed as #76–#122 on this tracker, report in `docs/audits/2026-10-26-system-audit.md`). Every closed issue re-verified against the code, not the tracker; fresh-eyes pass over every subsystem that landed after the original audit; machine-red proof for each new finding that ships in this round. Audited tree: `main @ a03a343`.

**Method:** four parallel domain verifications (wallet/custody, deploy/ops, api/web/auth/docs/CI, new-subsystems fresh-eyes) with every claim traced to `file:line`; orchestrator re-verification of every load-bearing PARTIAL/S2 claim; red-first reproduction of the nine actionable findings in the repo's own harnesses (wallet IT, it IT with real Redpanda, documented-copy container runs of the backup script, compose probes, grep transcripts). No file in the audited tree was modified; red tests and transcripts live on this branch under `docs/audits/2026-12-07-evidence/`.

**Verdict:** the fix wave is real and well-built. 31 of 36 closed issues are VERIFIED-FIXED in code with asserting tests (the wallet-custody batch #136 is 12-for-12; the outbox ordering, reorg repair, TOTP step CAS, and rate limiter are genuinely well-engineered — zero S1 findings in any new code). The remainder: 4 PARTIAL closures that landed the visible fix but skipped their named guard, 1 false closure, 7 new S2 gaps (three now machine-red), and 8 of the 11 open issues blocked behind red in-flight PRs. Details below; actionable findings carry issue bodies filed on this tracker on 2026-12-07.

---

## 1. Closed-issue re-verification (36 of 36 checked)

| Domain | Issues | Verified | Partial | Not fixed |
|---|---|---|---|---|
| Wallet/custody (#80–#86, #103, #107, #110–#112) | 12 | 12 | 0 | 0 |
| Deploy/ops (#87, #89–#91, #113, #114, #122) | 7 | 5 | #87, #91 | 0 |
| API/web/auth/docs/CI (#88, #92–#98, #102, #104–#106, #115–#117, #121) | 16 | 13 | #88, #92 | #95 |
| Engine/eventing (#79) | 1 | 1 | 0 | 0 |

- **#95 (LICENSE) is a false closure:** no LICENSE file exists (404 on remote `main`), `README.md:249` dangles the MIT link, and `.gitignore:13` ignores `/LICENSE` so a plain `git add LICENSE` silently no-ops (the same legacy block ignores `/README.md` at line 11 while it is tracked). PR #130 closed the issue touching only README/compose/docs.
- **The four PARTIALs share one pattern — the guard was skipped:** #87's refusal covers 3 of the secret vars while three docs sites claim compose itself refuses (rc=0 with `replace-me`, zero `:?` guards); #88's docs-path lint never landed; #91's restore-check target exists and works but every hardening hook is opt-in and the installer provisions none; #92's gosec and trivy-image jobs never landed.

## 2. New S2 findings (each machine-red where a red is possible)

1. **A confirmed withdrawal breaks reconciliation forever** — the fee is never journaled; `confirmed` is in neither recon component; delta = −fee, OK=false permanently. RED-PROVEN: `TestReconcileOKAfterConfirmedWithdrawal` (`reconcile-confirmed-fee-red.md`).
2. **A failed outbox head silently freezes its whole key** — no incident, no metric, no requeue surface; the only signal is a WARN log. RED-PROVEN: `TestOutboxFailedHeadFilesTripwire` (`outbox-failed-tripwire-red.md`).
3. **Backup encryption failure pushes the PLAIN dump off-host** — `backup.sh:69-77` repoints `final` at the plain file and the off-host push ships it, while the alert text claims "retained on-host". RED-PROVEN in a documented-copy container run (`backup-plaintext-offhost.md`).
4. **Backup round 2 (hardening the hardening):** `rclone.conf` is never mounted (the off-host hook is unwireable as documented; secrets-in-command env exposure if operators work around it); the passphrase option lands in container env (`docker inspect`); the sidecar healthcheck turns unhealthy without alerting; installer provisions none of the hooks.
5. **Option B (split-deploy) is still not supported at the topology layer** — the `x-service` anchor's `depends_on` forces local postgres+redpanda+setup into every invocation (~2.3 GB idle), pg-backup keeps dumping the idle local DB, and `sslmode=verify-full` is unwireable (`sslrootcert` appears nowhere). RED-PROVEN by dry-run (`optionb-forces-local-dataplane.md`).
6. **#87 completion** (guard scope + three false docs claims). RED-PROVEN (`compose-guard-absent.md`).
7. **#95 LICENSE** (the false closure above). RED-PROVEN (`license-facts.md`).

## 3. Open remainder (11 issues)

- **8 covered but stalled:** the three money-path criticals and three market perf highs are faithfully fixed in open PR #139 (unnest batching, `countingTx` statement-count harness, in-memory MaxOpen), and #108/#109 are fixed with real quality in open PR #141 (`exactQuotient` remainder refusal + ADR-0015). Both PRs have been 7-of-10 red since Dec 1; #139's own `go vet` fails. The stream is choked behind #138's two e2e legs plus a rebase.
- **3 uncovered:** #118 (ci.yml still has zero `permissions`/`concurrency`/`timeout-minutes`/`needs`), #119 (zero tags, images built-and-discarded; only the CHANGELOG/SemVer plumbing landed), #120 (largely satisfied by the IT wave; remainders: no recon-after-confirm test — which is how the fee gap stayed hidden — btc e2e still skipped, no dedicated daily-cap test, down migrations never executed by any test or CI).

## 4. S3 ledger (grouped; transcripts in `s3-absence-proofs.md`)

`rate_limit_counters` never pruned (unbounded growth) · undecodable envelopes bypass `dead_letters` (offset committed, payload lost) · settle-attempts cap counts transient faults (a PG restart can park good fills) · no eviction IT for any record type (`fakeChain.Depth` always 0) · `CreateSweep` count-then-insert · TOTP bind/unbind still non-consuming `VerifyTOTP` · XFF first-hop trust is a deployment assumption · no global login cap · `Plate` has no waiver marker or glossary entry (the one #121 sub-item that did not land) · stale comments (`0010_rate_limits` header says 0009; `Caddyfile:32` "lands with issue #24" above the live proxy; `config.go:146` false guard claim) · `happy-dom` lockfile residue · `redpanda-setup` outside governance · restore rehearsal unscheduled · `MAL_CHAIN_NET`/watcher-net cross-check · `init.sh` heredoc quoting · executor recovery-path mark errors discarded (`executor.go:92,133`).

## 5. What is genuinely good (the fair reading)

No S1 findings in any new code. The outbox ordering guarantee is real and pinned by `TestOutboxPerKeyOrdering`; the reorg repair is idempotent and crash-self-healing; TOTP consumption is a strict atomic CAS at all three gates, fail-closed; ADR-0014 and the code agree with tests at all three layers; the rate limiter is a race-safe atomic upsert wired to all six target routes plus the daily code cap; the test harnesses have no always-green constructs and respect the fixed-name guard; migrations 0001–0010 pair up cleanly.

## Appendix — Evidence index

All reds reproducible from branch `test/evidence-round2-red` (fork `sulthonzh/malxchange`): `internal/wallet/reconcile_confirm_it_test.go`, `internal/it/outbox_failed_tripwire_it_test.go`, `docs/audits/2026-12-07-evidence/` (9 transcripts + the backup documented-copy script). The baseline proving the harnesses: `TestWithdrawalLifecycle` PASS, `TestOutboxPerKeyOrdering` PASS, both in the same container environment.
