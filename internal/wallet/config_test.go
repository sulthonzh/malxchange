package wallet

import (
	"sync"
	"testing"
)

// Chain TLS verification must fail closed (audit issue #85): only the
// explicit "true" opts out — for the in-compose nodes' self-signed
// certificates — and every other value, including unset, verifies. On
// main the flag failed open: anything except the literal "false"
// skipped verification on the RPC that drives deposit crediting.
func TestChainTLSSkipVerifyFailsClosed(t *testing.T) {
	cases := map[string]bool{
		"":      false, // unset — verify (the fix; main skipped here)
		"true":  true,  // explicit opt-out: in-compose self-signed certs
		"false": false,
		"yes":   false, // unrecognized — verify, never skip
		"TRUE":  false, // exact match only
	}
	for val, want := range cases {
		t.Setenv("MAL_CHAIN_TLS_SKIP_VERIFY", val)
		envOnce = sync.Once{} // reset the cached environment
		envVal = WalletEnv{}
		if got := LoadWalletEnv().ChainTLSSkip; got != want {
			t.Errorf("MAL_CHAIN_TLS_SKIP_VERIFY=%q: ChainTLSSkip = %v, want %v", val, got, want)
		}
	}
}

// The watcher/node network cross-check (audit #149): when compose
// tells the wallet which network its in-compose nodes run
// (MAL_CHAIN_NET), a MAL_WALLET_NET that disagrees must refuse to
// boot — a mainnet node watched with simnet address forms credits
// nothing. Unset chain net (external nodes) skips the check.
func TestCheckNetAgreement(t *testing.T) {
	for _, c := range []struct {
		net, chain string
		wantErr    bool
	}{
		{"mainnet", "mainnet", false},
		{"simnet", "simnet", false},
		{"simnet", "", false}, // external nodes: nothing to agree with
		{"mainnet", "", false},
		{"simnet", "mainnet", true}, // the audited footgun
		{"mainnet", "simnet", true},
	} {
		err := WalletEnv{Net: c.net, ChainNet: c.chain}.CheckNetAgreement()
		if (err != nil) != c.wantErr {
			t.Errorf("Net=%s ChainNet=%q: err = %v, wantErr %v", c.net, c.chain, err, c.wantErr)
		}
	}
}
