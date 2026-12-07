//go:build integration

package wallet

import (
	"context"
	"testing"

	"github.com/syaikhipin/malxchange/internal/events"
	"github.com/syaikhipin/malxchange/internal/money"
)

// TestReconcileOKAfterConfirmedWithdrawal is the audit #144
// regression: the withdrawal fee was never journaled, so once a
// withdrawal reached confirmed — leaving both the Pending and
// InFlight reconciliation terms — expected-hot read short exactly
// the fee, forever. MarkWithdrawalConfirmed now unbundles the fee
// into an explicit KindFee entry at the transition; a withdrawal
// driven to confirmed through the real state machine must reconcile
// OK with delta 0, the Member's balance untouched, and the Journal
// fold intact.
func TestReconcileOKAfterConfirmedWithdrawal(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	s.produce(events.TopicMemberRegister, "m-judy", events.MemberRegistered{MemberID: "judy"})
	s.drain(t)
	if err := Credit(ctx, s.pool, "judy", "ETH", KindAdjustment,
		"test faucet", "it-faucet:judy", money.MustParse("10"), "", "test"); err != nil {
		t.Fatal(err)
	}
	coin, err := GetCoin(ctx, s.pool, "ETH")
	if err != nil {
		t.Fatal(err)
	}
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

	w, err := RequestWithdrawal(ctx, s.pool, coin, "judy", "0xdEaD", money.MustParse("2"))
	if err != nil {
		t.Fatal(err)
	}
	s.mustEqual(t, "withdrawal fee", w.Fee.String(), "0.004")
	s.mustEqual(t, "withdrawal net", w.Net.String(), "1.996")
	if err := AuditWithdrawal(ctx, s.pool, w.ID, true, "fin@x"); err != nil {
		t.Fatal(err)
	}
	if err := MarkWithdrawalSigned(ctx, s.pool, w.ID, "0xconfirm"); err != nil {
		t.Fatal(err)
	}
	if err := MarkWithdrawalBroadcast(ctx, s.pool, w.ID, "0xconfirm"); err != nil {
		t.Fatal(err)
	}
	// The chain has now sent the net amount out; the fee never left.
	chainVal = money.MustParse(base.ExpectedHot).Sub(w.Net).String()
	rc, err := ReconcileCoin(ctx, s.pool, coin)
	if err != nil {
		t.Fatal(err)
	}
	if !rc.OK {
		t.Fatalf("broadcast withdrawal must reconcile OK, delta = %s (expected %s, chain %s)",
			rc.Delta, rc.ExpectedHot, rc.ChainHot)
	}

	if err := MarkWithdrawalConfirmed(ctx, s.pool, w.ID); err != nil {
		t.Fatal(err)
	}
	rc, err = ReconcileCoin(ctx, s.pool, coin)
	if err != nil {
		t.Fatal(err)
	}
	s.mustEqual(t, "fees collected after confirm", rc.FeesCollected, "0.004")
	s.mustEqual(t, "delta after confirm", rc.Delta, "0")
	if !rc.OK {
		t.Fatalf("confirmed withdrawal must reconcile OK, delta = %s (expected %s, chain %s)",
			rc.Delta, rc.ExpectedHot, rc.ChainHot)
	}

	// The fee unbundling must not move the Member's money: judy was
	// debited the full 2 at request time and nothing more.
	avail, _ := s.balance(t, "judy", "ETH")
	s.mustEqual(t, "judy ETH after confirm", avail, "8")

	// And the Journal still folds exactly into the Ledger.
	fold, err := VerifyFold(ctx, s.pool, "ETH")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fold {
		if !f.OK {
			t.Fatalf("fold broken for %s: ledger %s/%s vs journal %s/%s",
				f.Coin, f.LedgerAvail, f.LedgerFrozen, f.JournalAvail, f.JournalFrozen)
		}
	}

	// A second confirmation is an illegal transition, not a second fee.
	if err := MarkWithdrawalConfirmed(ctx, s.pool, w.ID); err == nil {
		t.Fatal("re-confirming a confirmed withdrawal must fail")
	}
	rc, err = ReconcileCoin(ctx, s.pool, coin)
	if err != nil {
		t.Fatal(err)
	}
	s.mustEqual(t, "fees collected after re-confirm attempt", rc.FeesCollected, "0.004")
}
