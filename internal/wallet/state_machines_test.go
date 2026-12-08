package wallet

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/syaikhipin/malxchange/internal/money"
)

// Untagged pins for the executor state machines and the pure helpers
// around them (audit #120): the transition tables are the money-path
// safety contract — the SQL marks enforce them via moveState's
// compare-and-swap, and these tables are what the marks are written
// against. Until now they were exercised only inside the DB-backed
// integration suite; they are pure, so they belong in the fast suite
// too — a stray edit that legalises a bad transition (confirmed →
// approved, say) must fail in the unit job, not wait for Postgres.

func assertTransitions(t *testing.T, name string, fn func(from, to string) bool,
	states []string, legal map[string][]string) {
	t.Helper()
	for _, from := range states {
		for _, to := range states {
			want := false
			for _, l := range legal[from] {
				if l == to {
					want = true
				}
			}
			if got := fn(from, to); got != want {
				t.Errorf("%s transition %s -> %s = %v, want %v", name, from, to, got, want)
			}
		}
	}
	// Unknown states admit nothing, in either direction.
	if fn("bogus", states[0]) || fn(states[0], "bogus") {
		t.Errorf("%s transition table admits an unknown state", name)
	}
}

func TestWithdrawalTransitionTable(t *testing.T) {
	states := []string{WAudit, WApproved, WRejected, WSigned, WBroadcast, WConfirmed, WFailed, WRefunded}
	assertTransitions(t, "withdrawal", WithdrawalTransition, states, map[string][]string{
		WAudit:     {WApproved, WRejected},
		WApproved:  {WSigned, WFailed},
		WSigned:    {WBroadcast, WFailed},
		WBroadcast: {WConfirmed, WFailed},
		WFailed:    {WApproved, WRefunded}, // retry | refund
	})
}

func TestSweepTransitionTable(t *testing.T) {
	states := []string{SPending, SFunding, SSigned, SBroadcast, SConfirmed, SFailed}
	assertTransitions(t, "sweep", SweepTransition, states, map[string][]string{
		SPending:   {SSigned, SFunding, SFailed},
		SFunding:   {SSigned, SFailed},
		SSigned:    {SBroadcast, SFailed},
		SBroadcast: {SConfirmed, SFailed},
		SFailed:    {SPending}, // retry
	})
}

func TestHotTransferTransitionTable(t *testing.T) {
	states := []string{HPending, HSigned, HBroadcast, HConfirmed, HFailed}
	assertTransitions(t, "hot transfer", HotTransferTransition, states, map[string][]string{
		HPending:   {HSigned, HFailed},
		HSigned:    {HBroadcast, HFailed},
		HBroadcast: {HConfirmed, HFailed},
		HFailed:    {HPending}, // retry
	})
}

// TestNativeSweepFeeAllowance pins the per-family fee reserve a
// native sweep subtracts before sending: EVM and TRON burn real fees,
// UTXO families compute the exact fee from the signed transaction and
// reserve nothing here.
func TestNativeSweepFeeAllowance(t *testing.T) {
	for coin, want := range map[string]string{
		"ETH": "0.001",
		"TRX": "1",
		"BTC": "0",
		"LTC": "0",
	} {
		c, err := coinByName(coin)
		if err != nil {
			t.Fatal(err)
		}
		if got := c.NativeSweepFeeAllowance(); !got.Equal(money.MustParse(want)) {
			t.Errorf("%s NativeSweepFeeAllowance = %s, want %s", coin, got, want)
		}
	}
}

// coinByName resolves a Coin's family the way the seed defines it,
// without a database: NativeSweepFeeAllowance reads only Family.
func coinByName(name string) (Coin, error) {
	family := map[string]string{"BTC": "btc", "LTC": "ltc", "ETH": "evm", "TRX": "tron"}[name]
	if family == "" {
		return Coin{}, errors.New("unknown test coin " + name)
	}
	return Coin{Name: name, Family: family}, nil
}

// TestTruncErr pins the error-detail cap the executor marks record:
// short errors pass through untouched, long ones are cut at 500
// bytes so a pathological chain error cannot bloat the row.
func TestTruncErr(t *testing.T) {
	if got := truncErr(errors.New("chain down")); got != "chain down" {
		t.Errorf("short error = %q, want unchanged", got)
	}
	long := errors.New(strings.Repeat("x", 600))
	if got := truncErr(long); len(got) != 500 {
		t.Errorf("long error truncated to %d bytes, want 500", len(got))
	}
}

// TestClassifyPost pins the SQLSTATE mapping the Ledger post path
// relies on: a check violation on a balance column is insufficient
// funds, the journal idempotency unique violation is
// already-applied, and everything else passes through untouched so
// real storage errors stay visible.
func TestClassifyPost(t *testing.T) {
	if err := classifyPost(&pgconn.PgError{Code: "23514", ConstraintName: "ledger_accounts_available_check"}); !errors.Is(err, ErrInsufficientFunds) {
		t.Errorf("23514 classified as %v, want ErrInsufficientFunds", err)
	}
	if err := classifyPost(&pgconn.PgError{Code: "23505", ConstraintName: "journal_idem_key"}); !errors.Is(err, ErrAlreadyApplied) {
		t.Errorf("23505 on journal idem key classified as %v, want ErrAlreadyApplied", err)
	}
	other := &pgconn.PgError{Code: "23505", ConstraintName: "utxos_pkey"}
	if err := classifyPost(other); !errors.Is(err, other) {
		t.Errorf("23505 elsewhere classified as %v, want the original error", err)
	}
	plain := errors.New("connection reset")
	if err := classifyPost(plain); !errors.Is(err, plain) {
		t.Errorf("non-pg error classified as %v, want the original error", err)
	}
}
