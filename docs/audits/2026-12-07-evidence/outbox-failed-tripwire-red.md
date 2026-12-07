# Red proof: a failed outbox head files no tripwire and silently freezes its key (S2)

Finding: the per-key claim rule defers every later same-key row while any
head is at status='failed' (internal/outbox/outbox.go:195-199); publish()
parks exhausted rows at 'failed' (outbox.go:256-264); the prune deletes
only 'published' (outbox.go:273); and NOTHING reads, alerts on, or
requeues failed rows anywhere in the repo - while the wallet's own
dead-letter path files a poison_event Incident at its park transition
(internal/wallet/consumer.go:144-149). The freeze is by-design (per-key
ordering); the gap is the missing tripwire and the missing adjudication
surface. The only signal today is a relay WARN log line.

Test: internal/it/outbox_failed_tripwire_it_test.go
(TestOutboxFailedHeadFilesTripwire, branch test/evidence-round2-red):
enqueues two same-key rows in one transaction, parks the head through
the REAL relay park transition (head-only scripted broker failure,
MaxAttempts=2, 5ms retry base - no direct-row shortcut), then asserts
(a) the by-design freeze held (later row pending, attempts=0, never
offered to the publisher) and (b) an incidents row references the
failed head - the same filing the wallet DLQ does.

Smoke first (harness + real Redpanda proven):
TestOutboxPerKeyOrdering PASS (0.64s).

```bash
go test -count=1 -timeout 300s -tags integration -p 1 \
  ./internal/it/ -run 'TestOutboxFailedHeadFilesTripwire' -v
```

Verbatim output (main @ a03a343):

```
=== RUN   TestOutboxFailedHeadFilesTripwire
2026/12/07 00:57:35 WARN outbox: publish id=8c32bda5-ed11-4911-b006-4f51535a2638 err="scripted dead broker for the head envelope"
2026/12/07 00:57:35 WARN outbox: publish id=8c32bda5-ed11-4911-b006-4f51535a2638 err="scripted dead broker for the head envelope"
    outbox_failed_tripwire_it_test.go:205: no tripwire filed for outbox head 8c32bda5-ed11-4911-b006-4f51535a2638 (key BTC/USDT) parked at status='failed': 0 incident rows reference it; the row silently defers every later row of its key forever with no incident, no metric, no ops surface (round-2 audit S2)
--- FAIL: TestOutboxFailedHeadFilesTripwire (5.43s)
FAIL
FAIL	github.com/syaikhipin/malxchange/internal/it	5.438s
FAIL
```

Verdict: **RED-PROVEN** - the head parked through the real transition
(exactly two scripted attempts visible in the WARN lines), the later
same-key row stayed frozen (pending, attempts=0, never offered), and
zero incident rows reference the parked head. The assertion
deliberately matches on the detail referencing the head's id or key
(not on an incident kind), so any conforming tripwire turns it green;
if the fix files a new incident kind, it needs the CHECK-widening
migration the 0005 pattern uses. Recommended shape: file the incident
at the pending-to-failed transition in publish(), plus an ops surface
(admin RPC or script) to list and requeue/delete failed rows.
