//go:build integration

package wallet

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/syaikhipin/malxchange/internal/money"
	"github.com/syaikhipin/malxchange/internal/wallet/chain/btc"
	"github.com/syaikhipin/malxchange/internal/wallet/keys"
)

// Sweep lifecycle pins (issue #158, cross-ref #120 item 4): a UTXO
// sweep is created at the deposit address's FULL balance, so the
// consolidation must pay its fee out of the swept amount — the
// native families carve out NativeSweepFeeAllowance, and driveSweep
// now reserves the built fee the same way. Before the fix every
// BTC/LTC sweep failed at build time ("outputs >= inputs") unless a
// new deposit happened to land between creation and drive. These
// tests run the executor against a scripted btcd JSON-RPC fake and
// the standard "abandon … about" simnet account, the same vector the
// btc package tests use. Helper names carry the swp prefix so this
// file coexists with executor_recovery_it_test.go's harness.

// swpFakeBTCNode is a minimal btcd JSON-RPC double: it estimates
// fees, accepts raw transactions (recording them, issuing sequential
// txids), and reports a scripted confirmation count for any txid.
type swpFakeBTCNode struct {
	mu   sync.Mutex
	conf int64
	sent []string
	seq  int
}

func (f *swpFakeBTCNode) setConf(c int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.conf = c
}

func (f *swpFakeBTCNode) sentCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sent)
}

func (f *swpFakeBTCNode) handler(t *testing.T) http.HandlerFunc {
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

// swpFixture wires a stack to the fake node with a real signing
// account, returning everything the sweep tests drive.
type swpFixture struct {
	node    *swpFakeBTCNode
	acct    *keys.Account
	senders *Senders
}

func newSwpFixture(t *testing.T, s *itStack) *swpFixture {
	t.Helper()
	node := &swpFakeBTCNode{}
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
	return &swpFixture{
		node: node,
		acct: acct,
		senders: &Senders{
			UTXO: map[string]*btc.RPC{"btc": rpc},
			Acct: map[string]*keys.Account{"btc": acct},
		},
	}
}

func (f *swpFixture) watch(t *testing.T) *keys.Watch {
	t.Helper()
	xpub, err := f.acct.XPub()
	if err != nil {
		t.Fatal(err)
	}
	w, err := keys.ImportXPub("btc", "simnet", xpub)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func seedSwpUtxo(t *testing.T, s *itStack, txid, address, amount string, height int64) {
	t.Helper()
	if _, err := s.pool.Exec(context.Background(), `
		INSERT INTO utxos (coin, txid, vout, address, amount, height)
		VALUES ('BTC', $1, 0, $2, $3, $4)`, txid, address, amount, height); err != nil {
		t.Fatal(err)
	}
}

func loadSwpSweep(t *testing.T, s *itStack, id string) Sweep {
	t.Helper()
	var sw Sweep
	var amount, fee string
	err := s.pool.QueryRow(context.Background(), `
		SELECT id, coin, address, amount::text, fee::text, COALESCE(txid,''),
		       state, COALESCE(error,'')
		FROM sweeps WHERE id = $1`, id).
		Scan(&sw.ID, &sw.Coin, &sw.Address, &amount, &fee, &sw.TxID, &sw.State, &sw.Error)
	if err != nil {
		t.Fatal(err)
	}
	sw.Amount = money.MustParse(amount)
	sw.Fee = money.MustParse(fee)
	return sw
}

// TestSweepLifecycleAndSignedResume drives the sweep machine the
// executor owns (ADR-0008): an over-threshold deposit address is
// swept to the hot wallet by one pass (pending -> signed ->
// broadcast) and confirmed by a later one at depth; and a sweep a
// crash left in signed is re-driven — re-signed and broadcast
// fresh, its stale txid replaced — rather than stranded. The
// created sweep amount is the address's full balance, so the pass
// only succeeds if the fee is carved out of the swept amount
// (issue #158).
func TestSweepLifecycleAndSignedResume(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	fx := newSwpFixture(t, s)
	watch := fx.watch(t)

	addr0, err := AddressFor(ctx, s.pool, watch, "BTC", "sweep-one")
	if err != nil {
		t.Fatal(err)
	}
	seedSwpUtxo(t, s, "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc", addr0, "0.05", 100)

	// Pass 1: creation over the 0.01 threshold, drive to broadcast.
	if err := execSweeps(ctx, s.pool, fx.senders, s.log); err != nil {
		t.Fatal(err)
	}
	var id0 string
	if err := s.pool.QueryRow(ctx,
		`SELECT id FROM sweeps WHERE address = $1`, addr0).Scan(&id0); err != nil {
		t.Fatal(err)
	}
	sw := loadSwpSweep(t, s, id0)
	if sw.State != SBroadcast {
		t.Fatalf("sweep state = %s (err %q), want broadcast after one pass", sw.State, sw.Error)
	}
	if sw.TxID == "" {
		t.Fatal("broadcast sweep carries no txid")
	}
	if !sw.Fee.IsPositive() {
		t.Fatalf("broadcast sweep fee = %s, want the built transaction's fee", sw.Fee)
	}
	// The sweep row keeps the full balance as its amount; the fee is
	// carved out of it, so the fee must be smaller than the amount.
	s.mustEqual(t, "sweep amount stays the full balance", sw.Amount.String(), "0.05")
	if !sw.Fee.LessThan(sw.Amount) {
		t.Fatalf("sweep fee = %s, want less than the swept amount %s", sw.Fee, sw.Amount)
	}
	if n := fx.node.sentCount(); n != 1 {
		t.Fatalf("node received %d raw transactions, want 1 (the consolidation)", n)
	}
	firstTxid := sw.TxID

	// Pass 2 at depth: confirmed. The spent output leaves the index
	// the way the watcher would retire it once the consolidation is
	// seen on chain, so later passes open no new sweep for it.
	fx.node.setConf(3)
	if err := execSweeps(ctx, s.pool, fx.senders, s.log); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx,
		`UPDATE utxos SET spent = true WHERE address = $1`, addr0); err != nil {
		t.Fatal(err)
	}
	sw = loadSwpSweep(t, s, id0)
	if sw.State != SConfirmed {
		t.Fatalf("sweep state = %s, want confirmed at depth 3", sw.State)
	}
	if sw.TxID != firstTxid {
		t.Fatalf("confirmed sweep txid = %s, want the broadcast txid %s", sw.TxID, firstTxid)
	}

	// Crash leg: a second address's sweep signed, then the process
	// died before broadcast. The resume must re-drive it.
	addr1, err := AddressFor(ctx, s.pool, watch, "BTC", "sweep-two")
	if err != nil {
		t.Fatal(err)
	}
	seedSwpUtxo(t, s, "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd", addr1, "0.03", 101)
	sw2, err := CreateSweep(ctx, s.pool, "BTC", addr1, money.MustParse("0.03"))
	if err != nil {
		t.Fatal(err)
	}
	const staleTxid = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	if err := MarkSweepSigned(ctx, s.pool, sw2.ID, SPending, staleTxid, money.MustParse("0.0001")); err != nil {
		t.Fatal(err)
	}
	if err := execSweeps(ctx, s.pool, fx.senders, s.log); err != nil {
		t.Fatal(err)
	}
	sw = loadSwpSweep(t, s, sw2.ID)
	if sw.State != SConfirmed && sw.State != SBroadcast {
		t.Fatalf("resumed sweep state = %s (err %q), want broadcast or confirmed", sw.State, sw.Error)
	}
	if sw.TxID == staleTxid || sw.TxID == "" {
		t.Fatalf("resumed sweep txid = %q, want a fresh broadcast txid", sw.TxID)
	}
	if n := fx.node.sentCount(); n != 2 {
		t.Fatalf("node received %d raw transactions, want 2 (consolidation + resume)", n)
	}
}

// TestSweepDustBalanceFailsOnceWithClearReason pins the dust leg of
// issue #158: a balance that cannot cover the fee reserve must not
// produce a build attempt with a zero or negative output, and must
// not spin — the sweep fails once with the same clear reason the
// native path uses, broadcasts nothing, and stays failed (terminal)
// on later passes.
func TestSweepDustBalanceFailsOnceWithClearReason(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	fx := newSwpFixture(t, s)
	watch := fx.watch(t)

	addr, err := AddressFor(ctx, s.pool, watch, "BTC", "sweep-dust")
	if err != nil {
		t.Fatal(err)
	}
	// 200 satoshis: below the fee reserve for even a one-input
	// consolidation at the fake's 1 sat/vB.
	seedSwpUtxo(t, s, "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff", addr, "0.000002", 100)
	sw, err := CreateSweep(ctx, s.pool, "BTC", addr, money.MustParse("0.000002"))
	if err != nil {
		t.Fatal(err)
	}
	if err := execSweeps(ctx, s.pool, fx.senders, s.log); err != nil {
		t.Fatal(err)
	}
	got := loadSwpSweep(t, s, sw.ID)
	if got.State != SFailed {
		t.Fatalf("dust sweep state = %s, want failed", got.State)
	}
	if !strings.Contains(got.Error, "too small to sweep after fee") {
		t.Fatalf("dust sweep error = %q, want the clear fee-reserve reason", got.Error)
	}
	if n := fx.node.sentCount(); n != 0 {
		t.Fatalf("node received %d raw transactions, want 0 (no build was broadcastable)", n)
	}
	// A later pass leaves the failed sweep alone: failed is terminal
	// (RetrySweep is a manual Employee action), and the dust balance
	// is under the sweep threshold so no replacement is created.
	if err := execSweeps(ctx, s.pool, fx.senders, s.log); err != nil {
		t.Fatal(err)
	}
	got = loadSwpSweep(t, s, sw.ID)
	if got.State != SFailed {
		t.Fatalf("dust sweep state after another pass = %s, want failed (terminal)", got.State)
	}
	var count int
	if err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM sweeps WHERE address = $1`, addr).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("sweeps for dust address = %d, want exactly 1 (no create-fail loop)", count)
	}
}
