//go:build integration

package wallet

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/syaikhipin/malxchange/internal/events"
	"github.com/syaikhipin/malxchange/internal/money"
	"github.com/syaikhipin/malxchange/internal/wallet/chain/btc"
	"github.com/syaikhipin/malxchange/internal/wallet/keys"
)

// Executor crash-recovery pins (audit #120): the executor's
// state machines are idempotent across a process death because a
// fresh pass re-drives whatever a crash left mid-flight. The failure
// legs were covered (signed withdrawal whose re-broadcast fails,
// eviction of a broadcast withdrawal); the SUCCESS leg below was
// not — no test ever ran the executor with working senders. It runs
// against a scripted btcd JSON-RPC fake and the standard
// "abandon … about" simnet account, the same vector the btc package
// tests use.
//
// The sweep machine's equivalent legs are NOT pinned here: driving
// one exposed a genuine production bug (a UTXO sweep is created at
// the address's full balance and BuildSign then refuses
// outputs >= inputs, so every BTC/LTC sweep fails) — reported
// separately; the sweep tests land with that fix, not with #120.

// fakeBTCNode is a minimal btcd JSON-RPC double: it estimates fees,
// accepts raw transactions (recording them, issuing sequential
// txids), and reports a scripted confirmation count for any txid.
type fakeBTCNode struct {
	mu   sync.Mutex
	conf int64
	sent []string
	seq  int
}

func (f *fakeBTCNode) setConf(c int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.conf = c
}

func (f *fakeBTCNode) sentCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sent)
}

func (f *fakeBTCNode) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		var req struct {
			Method string            `json:"method"`
			Params []json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			t.Errorf("fake node: bad request: %v", err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		reply := func(result any) {
			b, _ := json.Marshal(map[string]any{"result": result, "error": nil})
			_, _ = w.Write(b)
		}
		replyErr := func(code int, msg string) {
			b, _ := json.Marshal(map[string]any{
				"result": nil,
				"error":  map[string]any{"code": code, "message": msg},
			})
			_, _ = w.Write(b)
		}
		switch req.Method {
		case "getblockchaininfo":
			reply(map[string]any{"chain": "simnet"})
		case "estimatesmartfee":
			reply(map[string]any{"feerate": 0.00001}) // 1 sat/vB
		case "sendrawtransaction":
			var rawHex string
			if err := json.Unmarshal(req.Params[0], &rawHex); err != nil {
				t.Errorf("fake node: bad rawtx param: %v", err)
				replyErr(-8, "bad param")
				return
			}
			f.mu.Lock()
			f.sent = append(f.sent, rawHex)
			f.seq++
			txid := fmt.Sprintf("%064x", f.seq)
			f.mu.Unlock()
			reply(txid)
		case "getrawtransaction":
			f.mu.Lock()
			c := f.conf
			f.mu.Unlock()
			reply(map[string]any{"confirmations": c})
		default:
			replyErr(-32601, "method not found")
		}
	}
}

// execFixture wires a stack to the fake node with a real signing
// account, returning everything the recovery tests drive.
type execFixture struct {
	node    *fakeBTCNode
	acct    *keys.Account
	senders *Senders
}

func newExecFixture(t *testing.T, s *itStack) *execFixture {
	t.Helper()
	node := &fakeBTCNode{}
	srv := httptest.NewServer(node.handler(t))
	t.Cleanup(srv.Close)
	rpc, err := btc.NewRPC("btc", srv.URL, "u", "p", false, "simnet")
	if err != nil {
		t.Fatal(err)
	}
	seed, err := keys.Seed("abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about", "")
	if err != nil {
		t.Fatal(err)
	}
	acct, err := keys.DeriveAccount(seed, "btc", "simnet")
	if err != nil {
		t.Fatal(err)
	}
	return &execFixture{
		node: node,
		acct: acct,
		senders: &Senders{
			UTXO: map[string]*btc.RPC{"btc": rpc},
			Acct: map[string]*keys.Account{"btc": acct},
		},
	}
}

func seedUtxo(t *testing.T, s *itStack, txid, address, amount string, height int64) {
	t.Helper()
	if _, err := s.pool.Exec(context.Background(), `
		INSERT INTO utxos (coin, txid, vout, address, amount, height)
		VALUES ('BTC', $1, 0, $2, $3, $4)`, txid, address, amount, height); err != nil {
		t.Fatal(err)
	}
}

// TestSignedWithdrawalRecoveryRebroadcasts is the success leg of the
// audit #83 crash window: a withdrawal left in signed by a crash
// (broadcast may or may not have happened — the recorded txid is
// untrusted) must be re-signed and re-broadcast by the next executor
// pass, then confirmed in the same pass once the fresh tx reaches
// the Coin's confirmation count. The stale txid is replaced, never
// confirmed against.
func TestSignedWithdrawalRecoveryRebroadcasts(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	fx := newExecFixture(t, s)
	s.produce(events.TopicMemberRegister, "m-nina", events.MemberRegistered{MemberID: "nina"})
	s.drain(t)
	if err := Credit(ctx, s.pool, "nina", "BTC", KindAdjustment,
		"test faucet", "it-faucet:nina", money.MustParse("10"), "", "test"); err != nil {
		t.Fatal(err)
	}
	coin, err := GetCoin(ctx, s.pool, "BTC")
	if err != nil {
		t.Fatal(err)
	}
	// The hot wallet holds one 5 BTC output at its own address.
	hot, err := fx.acct.HotAddress()
	if err != nil {
		t.Fatal(err)
	}
	seedUtxo(t, s, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", hot, "5", 100)

	dest, err := fx.acct.AddressAt(7)
	if err != nil {
		t.Fatal(err)
	}
	w, err := RequestWithdrawal(ctx, s.pool, coin, "nina", dest, money.MustParse("2"))
	if err != nil {
		t.Fatal(err)
	}
	if err := AuditWithdrawal(ctx, s.pool, w.ID, true, "fin@x"); err != nil {
		t.Fatal(err)
	}
	// The crash window: signed was marked, the process died before
	// (or during) broadcast. The recorded txid is a ghost.
	const staleTxid = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	if err := MarkWithdrawalSigned(ctx, s.pool, w.ID, staleTxid); err != nil {
		t.Fatal(err)
	}

	fx.node.setConf(3) // BTC confirmations
	if err := execWithdrawals(ctx, s.pool, fx.senders, s.log); err != nil {
		t.Fatal(err)
	}
	got, err := LoadWithdrawal(ctx, s.pool, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != WConfirmed {
		t.Fatalf("state = %s, want confirmed (recovery re-broadcast + confirm in one pass)", got.State)
	}
	if got.TxID == staleTxid || got.TxID == "" {
		t.Fatalf("txid = %q, want the fresh broadcast txid, not the stale one", got.TxID)
	}
	if n := fx.node.sentCount(); n != 1 {
		t.Fatalf("node received %d raw transactions, want exactly 1 (the re-broadcast)", n)
	}
	avail, _ := s.balance(t, "nina", "BTC")
	s.mustEqual(t, "nina BTC after confirmed withdrawal", avail, "8")
}
