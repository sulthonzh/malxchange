# Red proof: a CONFIRMED withdrawal breaks reconciliation forever (S2, money path)

Finding: the withdrawal fee is never journaled. RequestWithdrawal debits
the FULL amount (internal/wallet/withdrawals.go:101-107); KindFee is
posted only for fills (internal/wallet/settlement.go:88-99);
MarkWithdrawalConfirmed journals nothing (withdrawals.go:227-229);
ReconcileCoin counts InFlight from state 'broadcast' and Pending from
audit/approved/signed/broadcast/failed - 'confirmed' is in NEITHER
component (internal/wallet/reconcile.go:91-96). After the first
confirmed withdrawal the ledger is short exactly the fee against the
chain: delta = -fee, OK = false, forever.

Test: internal/wallet/reconcile_confirm_it_test.go
(TestReconcileOKAfterConfirmedWithdrawal, branch test/evidence-round2-red):
funds 10 ETH, requests a 2 ETH withdrawal (fee 0.004, net 1.996), drives
the real state machine to confirmed, sets the fake hot balance to
baseline-minus-net exactly as the chain would leave it, and expects
OK=true with delta 0.

```bash
# container harness (wallet IT: kfake broker + throwaway Postgres), main @ a03a343
go test -count=1 -timeout 300s -tags integration -p 1 \
  ./internal/wallet/ -run 'TestReconcileOKAfterConfirmedWithdrawal' -v
```

Verbatim output (main @ a03a343):

```
=== RUN   TestReconcileOKAfterConfirmedWithdrawal
    reconcile_confirm_it_test.go:92: round-2 S2 probe: expectedHot=8 chainHot=8.004 feesCollected=0 pending=0 inFlight=0 delta=-0.004 ok=false
    reconcile_confirm_it_test.go:97: confirmed withdrawal delta = -0.004, want 0
    reconcile_confirm_it_test.go:99: confirmed withdrawal must reconcile OK, delta = -0.004 (expected 8, chain 8.004)
--- FAIL: TestReconcileOKAfterConfirmedWithdrawal (20.39s)
FAIL
FAIL	github.com/syaikhipin/malxchange/internal/wallet	20.411s
FAIL
```

Verdict: **RED-PROVEN** - delta = -0.004 (the fee) and OK=false on a
faithful terminal-state reconciliation. Fix direction (two credible
designs, either satisfies the acceptance): journal an explicit KindFee
entry at MarkWithdrawalConfirmed, or add a confirmed-fees component
(SUM(fee) FROM withdrawals WHERE state='confirmed') to the
FeesCollected term of the reconciliation formula. Sequencing note: the
fee journaling lands in withdrawals.go/settlement.go territory that
open PR #139 (perf statement batching) also rewrites - land the fix
after #139 or coordinate.
