//go:build integration

package wallet

import (
	"context"
	"testing"

	"github.com/syaikhipin/malxchange/internal/events"
	"github.com/syaikhipin/malxchange/internal/money"
)

// TestReconcileOKAfterConfirmedWithdrawal is the round-2 audit
// (2026-12-07) S2 regression: a CONFIRMED withdrawal breaks hot-wallet
// reconciliation forever. RequestWithdrawal debits the FULL amount
// (withdrawals.go), the fee is journaled as KindFee only for fills
// (settlement.go), and MarkWithdrawalConfirmed journals nothing.
// ReconcileCoin counts InFlight from state 'broadcast' and Pending
// from audit/approved/signed/broadcast/failed, so 'confirmed' lands in
// NEITHER component: after confirm the ledger is short exactly the fee
// against the chain, and rc.OK is false with no path back to true.
//
// Acceptance: fund a member, request a withdrawal, drive it through
// the real state machine to confirmed, set the fake hot balance to
// baseline-minus-net exactly as the chain would leave it, and expect
// OK=true with delta 0: the fee must be journaled at confirm so it
// reconciles positively through FeesCollected. RED on main: OK=false
// with delta = -fee (-0.004, the seeded ETH withdrawal fee).
func TestReconcileOKAfterConfirmedWithdrawal(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	s.produce(events.TopicMemberRegister, "m-juno", events.MemberRegistered{MemberID: "juno"})
	s.drain(t)
	if err := Credit(ctx, s.pool, "juno", "ETH", KindAdjustment,
		"test faucet", "it-faucet:juno", money.MustParse("10"), "", "test"); err != nil {
		t.Fatal(err)
	}
	coin, err := GetCoin(ctx, s.pool, "ETH")
	if err != nil {
		t.Fatal(err)
	}

	// Fake the chain exactly as TestReconcileCountsPendingWithdrawal
	// does: deposit addresses read 0 and the hot balance is driven
	// through the chainVal closure. Taking the baseline pass first
	// pins ExpectedHot, so nothing else in the throwaway test DB can
	// skew the expectation.
	oldHot, oldAddr := HotBalanceQuery, AddressBalanceQuery
	defer func() { HotBalanceQuery, AddressBalanceQuery = oldHot, oldAddr }()
	AddressBalanceQuery = func(context.Context, Coin, string) (string, bool) { return "0", true }
	chainVal := "0"
	HotBalanceQuery = func(context.Context, Coin) (string, bool) { return chainVal, true }

	base, err := ReconcileCoin(ctx, s.pool, coin)
	if err != nil {
		t.Fatal(err)
	}
	chainVal = base.ExpectedHot // hot wallet holds exactly the baseline

	w, err := RequestWithdrawal(ctx, s.pool, coin, "juno", "0xdEaD", money.MustParse("2"))
	if err != nil {
		t.Fatal(err)
	}
	avail, _ := s.balance(t, "juno", "ETH")
	s.mustEqual(t, "juno ETH after request", avail, "8")

	// Drive the real state machine all the way to confirmed.
	if err := AuditWithdrawal(ctx, s.pool, w.ID, true, "fin@x"); err != nil {
		t.Fatal(err)
	}
	if err := MarkWithdrawalSigned(ctx, s.pool, w.ID, "0xfee-gap"); err != nil {
		t.Fatal(err)
	}
	if err := MarkWithdrawalBroadcast(ctx, s.pool, w.ID, "0xfee-gap"); err != nil {
		t.Fatal(err)
	}
	if err := MarkWithdrawalConfirmed(ctx, s.pool, w.ID); err != nil {
		t.Fatal(err)
	}

	// The chain is now short exactly the NET amount: the fee never
	// left the hot wallet chain-side (internal accounting), so it
	// must be explained ledger-side through the journaled KindFee
	// entry. Main journals nothing at confirm, so the ledger is
	// short the fee and OK reads false forever.
	chainVal = money.MustParse(base.ExpectedHot).Sub(w.Net).String()

	rc, err := ReconcileCoin(ctx, s.pool, coin)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("round-2 S2 probe: expectedHot=%s chainHot=%s feesCollected=%s pending=%s inFlight=%s delta=%s ok=%v",
		rc.ExpectedHot, rc.ChainHot, rc.FeesCollected, rc.Pending, rc.InFlight, rc.Delta, rc.OK)

	// RED on main: delta = -0.004 (the fee, never journaled) and
	// OK=false. The acceptance wants delta 0 and OK=true.
	s.mustEqual(t, "confirmed withdrawal delta", rc.Delta, "0")
	if !rc.OK {
		t.Fatalf("confirmed withdrawal must reconcile OK, delta = %s (expected %s, chain %s)",
			rc.Delta, rc.ExpectedHot, rc.ChainHot)
	}
}
