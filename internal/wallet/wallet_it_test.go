//go:build integration

// Wallet integration tests (spec #22): real Postgres + the in-process
// Kafka broker (kfake). Covers the Ledger discipline end to end —
// member.register account opening, freeze/settle/release through the
// idempotent inbox, deposit credit exactly once at the confirmation
// count, and the withdrawal state machine with its fee semantics.
package wallet

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/shopspring/decimal"

	"github.com/syaikhipin/malxchange/internal/config"
	"github.com/syaikhipin/malxchange/internal/events"
	"github.com/syaikhipin/malxchange/internal/kafka"
	"github.com/syaikhipin/malxchange/internal/migrations"
	"github.com/syaikhipin/malxchange/internal/money"
	"github.com/syaikhipin/malxchange/internal/pgmig"
	"github.com/syaikhipin/malxchange/internal/wallet/chain"
	"github.com/syaikhipin/malxchange/internal/wallet/chain/btc"
	"github.com/syaikhipin/malxchange/internal/wallet/keys"
)

var (
	itPGHost = os.Getenv("MAL_TEST_PG_HOST")
	itPGPW   = os.Getenv("MAL_TEST_PG_SUPERUSER_PASSWORD")
)

func TestMain(m *testing.M) {
	if itPGHost == "" || itPGPW == "" {
		fmt.Println("skipping wallet integration tests: set MAL_TEST_PG_* (make test-integration)")
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type itStack struct {
	pool     *pgxpool.Pool
	cfg      config.Kafka
	producer *kgo.Client
	consumer *kgo.Client
	log      *slog.Logger
	t        *testing.T
}

func newStack(t *testing.T) *itStack {
	t.Helper()
	ctx := context.Background()

	// Unique throwaway DB per test binary: sibling tickets' IT suites run
	// against the same dev Postgres, and a fixed name would let one
	// worktree's DROP/recreate pull the floor out from under another's
	// mid-test run.
	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		t.Fatal(err)
	}
	dbName := "malxchange_itw_" + hex.EncodeToString(suffix)

	admin, err := pgxpool.New(ctx, fmt.Sprintf("postgres://%s:%s@%s:5432/postgres",
		os.Getenv("MAL_TEST_PG_SUPERUSER"), itPGPW, itPGHost))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx,
		fmt.Sprintf(`DROP DATABASE IF EXISTS %s WITH (FORCE)`, dbName)); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, fmt.Sprintf(`CREATE DATABASE %s`, dbName)); err != nil {
		t.Fatal(err)
	}
	admin.Close()
	t.Cleanup(func() {
		admin, err := pgxpool.New(ctx, fmt.Sprintf("postgres://%s:%s@%s:5432/postgres",
			os.Getenv("MAL_TEST_PG_SUPERUSER"), itPGPW, itPGHost))
		if err != nil {
			return
		}
		defer admin.Close()
		_, _ = admin.Exec(ctx, fmt.Sprintf(`DROP DATABASE IF EXISTS %s WITH (FORCE)`, dbName))
	})

	pool, err := pgxpool.New(ctx, fmt.Sprintf("postgres://%s:%s@%s:5432/%s?sslmode=disable&search_path=wallet",
		os.Getenv("MAL_TEST_PG_SUPERUSER"), itPGPW, itPGHost, dbName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	_, _ = pool.Exec(ctx, `CREATE SCHEMA IF NOT EXISTS wallet`)
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(os.Getenv("MAL_TEST_PG_SUPERUSER"), itPGPW),
		Host:     itPGHost + ":5432",
		Path:     "/" + dbName,
		RawQuery: "sslmode=disable&search_path=wallet",
	}
	if err := pgmig.Run(u.String(), migrations.FS, "wallet"); err != nil {
		t.Fatalf("migrations: %v", err)
	}

	broker, err := kfake.NewCluster(kfake.NumBrokers(1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(broker.Close)
	addrs := broker.ListenAddrs()
	cfg := config.Kafka{Seeds: []string{addrs[0]}}
	producer, err := kafka.NewProducer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(producer.Close)
	for _, topic := range []string{events.TopicTradeFill, events.TopicOrderCompleted, events.TopicMemberRegister} {
		if err := broker.CreateTopic(topic, 1, nil); err != nil {
			t.Fatal(err)
		}
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	c, err := kafka.NewConsumer(cfg, "wallet-it", []string{
		events.TopicTradeFill, events.TopicOrderCompleted, events.TopicMemberRegister,
	}, kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return &itStack{pool: pool, cfg: cfg, producer: producer, consumer: c, log: log, t: t}
}

func (s *itStack) produce(topic, key string, data any) string {
	s.t.Helper()
	envID := uuid.NewString()
	_, body, err := events.New(envID, key, topic, time.Now().UTC(), data)
	if err != nil {
		s.t.Fatal(err)
	}
	if err := s.producer.ProduceSync(context.Background(), &kgo.Record{
		Topic: topic, Key: []byte(key), Value: body,
	}).FirstErr(); err != nil {
		s.t.Fatal(err)
	}
	return envID
}

// drain applies polled batches until quiet. Each poll gets its own
// short deadline: an idle PollRecords blocks until its context
// expires, so one shared 20s context made every drain cost ~20s and
// the package blew the 240s timeout (PR #138) — the same shape the
// market package's drain already uses.
func (s *itStack) drain(t *testing.T) {
	t.Helper()
	quiet := 0
	for quiet < 3 {
		pollCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		fetches := s.consumer.PollRecords(pollCtx, 100)
		cancel()
		n := 0
		for _, f := range fetches {
			for _, tp := range f.Topics {
				n += len(tp.Partitions[0].Records)
			}
		}
		if n == 0 {
			quiet++
			continue
		}
		quiet = 0
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := applyLedgerFetches(ctx, s.pool, s.log, s.consumer, fetches); err != nil {
			cancel()
			t.Fatalf("apply: %v", err)
		}
		cancel()
	}
}

// crashAfter applies one poll batch but skips the offset commit — the
// crash window between the Postgres commit and the offset commit;
// Redpanda re-delivers on restart.
func (s *itStack) crashAfter(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for {
		fetches := s.consumer.PollRecords(ctx, 100)
		n := 0
		for _, f := range fetches {
			for _, tp := range f.Topics {
				n += len(tp.Partitions[0].Records)
			}
		}
		if n == 0 {
			return
		}
		if err := applyLedgerFetches(ctx, s.pool, s.log, s.consumer, fetches); err != nil {
			t.Fatalf("apply: %v", err)
		}
		// offsets NOT committed
	}
}

func (s *itStack) balance(t *testing.T, member, coin string) (avail, frozen string) {
	t.Helper()
	err := s.pool.QueryRow(context.Background(),
		`SELECT available::text, frozen::text FROM ledger_accounts WHERE member_id=$1 AND coin=$2`,
		member, coin).Scan(&avail, &frozen)
	if err != nil {
		t.Fatal(err)
	}
	return
}

func (s *itStack) mustEqual(t *testing.T, what, got, want string) {
	t.Helper()
	if !money.MustParse(got).Equal(money.MustParse(want)) {
		t.Errorf("%s = %s, want %s", what, got, want)
	}
}

// TestSettlementFoldsExactlyOnce is the spec #22 settlement seam:
// register members, freeze both sides, settle a fill through the
// inbox, kill the wallet mid-settlement (offsets not committed), and
// assert redelivery never double-credits and the fold holds.
func TestSettlementFoldsExactlyOnce(t *testing.T) {
	s := newStack(t)

	// member.register opens accounts for every Coin
	s.produce(events.TopicMemberRegister, "m-alice", events.MemberRegistered{MemberID: "alice"})
	s.produce(events.TopicMemberRegister, "m-bob", events.MemberRegistered{MemberID: "bob"})
	s.drain(t)
	for _, coin := range []string{"BTC", "ETH", "LTC", "TRX", "USDT", "USDT-TRC"} {
		var n int
		if err := s.pool.QueryRow(context.Background(),
			`SELECT count(*) FROM ledger_accounts WHERE coin=$1`, coin).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 2 {
			t.Fatalf("coin %s has %d accounts, want 2", coin, n)
		}
	}

	// fund both members via adjustments (the Ledger-only test faucet)
	for _, f := range []struct{ m, c, amt string }{
		{"alice", "USDT", "1000"}, {"bob", "BTC", "1"},
	} {
		if err := Credit(context.Background(), s.pool, f.m, f.c, KindAdjustment,
			"test faucet", "it-faucet:"+f.m, money.MustParse(f.amt), "", "test"); err != nil {
			t.Fatal(err)
		}
	}

	// order placement freezes: buy freezes quote, sell freezes base
	if err := Freeze(context.Background(), s.pool, "ob1", "alice", "BTC/USDT", "buy", "USDT", money.MustParse("10.00002")); err != nil {
		t.Fatal(err)
	}
	if err := Freeze(context.Background(), s.pool, "os1", "bob", "BTC/USDT", "sell", "BTC", money.MustParse("0.0002")); err != nil {
		t.Fatal(err)
	}
	// freeze is idempotent per order
	if err := Freeze(context.Background(), s.pool, "ob1", "alice", "BTC/USDT", "buy", "USDT", money.MustParse("10.00002")); err != nil {
		t.Fatal(err)
	}
	// insufficient funds rejected
	err := Freeze(context.Background(), s.pool, "ob2", "alice", "BTC/USDT", "buy", "USDT", money.MustParse("9999"))
	if err == nil || !errors.Is(err, ErrInsufficientFunds) {
		t.Fatalf("over-freeze err = %v, want ErrInsufficientFunds", err)
	}

	fill := events.TradeFill{
		Market: "BTC/USDT", Seq: 7,
		BuyOrderID: "ob1", SellOrderID: "os1",
		BuyMemberID: "alice", SellMemberID: "bob", TakerSide: "buy",
		Price: "50000.10", Amount: "0.0002", Turnover: "10.00002", BuyTurnover: "10.00002",
		BuyFee: "0.0000002", SellFee: "0.01",
	}
	s.produce(events.TopicTradeFill, "BTC/USDT", fill)
	s.crashAfter(t) // commit + "death"; offsets not committed
	s.drain(t)      // restart: redelivery applies against the inbox

	// buyer: USDT frozen consumed exactly, base credited gross minus fee
	aUSDTagail, aUSDTfrozen := s.balance(t, "alice", "USDT")
	s.mustEqual(t, "alice USDT avail", aUSDTagail, "989.99998")
	s.mustEqual(t, "alice USDT frozen", aUSDTfrozen, "0")
	aAvail, aFrozen := s.balance(t, "alice", "BTC")
	s.mustEqual(t, "alice BTC avail", aAvail, "0.0001998")
	s.mustEqual(t, "alice BTC frozen", aFrozen, "0")

	// seller: base hold consumed, quote credited gross minus fee
	bAvail, bFrozen := s.balance(t, "bob", "BTC")
	s.mustEqual(t, "bob BTC avail", bAvail, "0.9998")
	s.mustEqual(t, "bob BTC frozen", bFrozen, "0")
	bUSDT, _ := s.balance(t, "bob", "USDT")
	s.mustEqual(t, "bob USDT avail", bUSDT, "9.99002")

	// the Journal carries gross credit + explicit fee per side, and
	// exactly six fill entries — redelivery did not duplicate
	var n int
	if err := s.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM journal WHERE idem_key LIKE 'fill:BTC/USDT:7:%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 6 {
		t.Fatalf("fill journal entries = %d, want 6 (hold, credit, fee × 2 sides)", n)
	}
	for _, row := range []struct{ kind, avail, coin string }{
		{"fill", "0.0002", "BTC"}, {"fee", "-0.0000002", "BTC"},
		{"fill", "10.00002", "USDT"}, {"fee", "-0.01", "USDT"},
	} {
		var v string
		if err := s.pool.QueryRow(context.Background(),
			`SELECT avail_delta::text FROM journal WHERE idem_key = $1`,
			fmt.Sprintf("fill:BTC/USDT:7:%s:%s", map[bool]string{true: "buy", false: "sell"}[row.coin == "BTC"], map[string]string{"fill": "credit", "fee": "fee"}[row.kind])).Scan(&v); err != nil {
			t.Fatalf("journal %s: %v", row.kind, err)
		}
		s.mustEqual(t, "journal "+row.kind+" "+row.coin, v, row.avail)
	}

	// audit invariant: Ledger == Journal fold for every Coin
	folds, err := VerifyFold(context.Background(), s.pool, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range folds {
		if !f.OK {
			t.Errorf("fold broken for %s: ledger %s/%s journal %s/%s", f.Coin, f.LedgerAvail, f.LedgerFrozen, f.JournalAvail, f.JournalFrozen)
		}
	}
}

// TestSelfFillSettlesBothSides pins the settlement leg of the
// self-trade policy (ADR-0014, audit issue #106): a Fill whose buyer
// and seller are the SAME Member settles as two ordinary half-fills —
// both holds consumed, both sides credited gross minus their own Fee —
// exactly once under redelivery, and the fold holds.
func TestSelfFillSettlesBothSides(t *testing.T) {
	s := newStack(t)

	s.produce(events.TopicMemberRegister, "m-alice", events.MemberRegistered{MemberID: "alice"})
	s.drain(t)

	// Fund BOTH sides (per the review checklist: fill-producing tests
	// fund and freeze both sides first — here both sides are alice).
	for _, f := range []struct{ c, amt string }{{"USDT", "1000"}, {"BTC", "1"}} {
		if err := Credit(context.Background(), s.pool, "alice", f.c, KindAdjustment,
			"test faucet", "it-faucet:alice:"+f.c, money.MustParse(f.amt), "", "test"); err != nil {
			t.Fatal(err)
		}
	}
	if err := Freeze(context.Background(), s.pool, "ob1", "alice", "BTC/USDT", "buy", "USDT", money.MustParse("10.00002")); err != nil {
		t.Fatal(err)
	}
	if err := Freeze(context.Background(), s.pool, "os1", "alice", "BTC/USDT", "sell", "BTC", money.MustParse("0.0002")); err != nil {
		t.Fatal(err)
	}

	fill := events.TradeFill{
		Market: "BTC/USDT", Seq: 8,
		BuyOrderID: "ob1", SellOrderID: "os1",
		BuyMemberID: "alice", SellMemberID: "alice", TakerSide: "buy",
		Price: "50000.10", Amount: "0.0002", Turnover: "10.00002", BuyTurnover: "10.00002",
		BuyFee: "0.0000002", SellFee: "0.01",
	}
	s.produce(events.TopicTradeFill, "BTC/USDT", fill)
	s.crashAfter(t) // commit + "death"; offsets not committed
	s.drain(t)      // redelivery must not double-settle either side

	// USDT: the buy hold (10.00002) is consumed; the sell side credits
	// gross minus its fee (10.00002 − 0.01) → 1000 − 10.00002 + 9.99002.
	avail, frozen := s.balance(t, "alice", "USDT")
	s.mustEqual(t, "alice USDT avail", avail, "999.99")
	s.mustEqual(t, "alice USDT frozen", frozen, "0")
	// BTC: the sell hold (0.0002) is consumed; the buy side credits
	// gross minus its fee (0.0002 − 0.0000002) → 0.9998 + 0.0001998.
	avail, frozen = s.balance(t, "alice", "BTC")
	s.mustEqual(t, "alice BTC avail", avail, "0.9999998")
	s.mustEqual(t, "alice BTC frozen", frozen, "0")

	// Exactly six fill entries for the self-fill — redelivery did not
	// duplicate either side.
	var n int
	if err := s.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM journal WHERE idem_key LIKE 'fill:BTC/USDT:8:%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 6 {
		t.Fatalf("self-fill journal entries = %d, want 6 (hold, credit, fee × 2 sides)", n)
	}

	folds, err := VerifyFold(context.Background(), s.pool, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range folds {
		if !f.OK {
			t.Errorf("fold broken for %s: ledger %s/%s journal %s/%s", f.Coin, f.LedgerAvail, f.LedgerFrozen, f.JournalAvail, f.JournalFrozen)
		}
	}
}

// TestFillAgainstUnheldOrderFailsLoudly is the audit #112 regression:
// a Fill whose sell Order has no open hold must fail the settlement
// batch even when the seller has OTHER funds frozen (the aggregate
// frozen debit used to pass the CHECK against the unrelated hold and
// the fill settled silently). Both sides are funded and the buy side
// is properly held, per the review checklist's fixture rule.
func TestFillAgainstUnheldOrderFailsLoudly(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	s.produce(events.TopicMemberRegister, "m-alice", events.MemberRegistered{MemberID: "alice"})
	s.produce(events.TopicMemberRegister, "m-bob", events.MemberRegistered{MemberID: "bob"})
	s.drain(t)
	for _, f := range []struct{ m, c, amt string }{
		{"alice", "USDT", "1000"}, {"bob", "BTC", "1"},
	} {
		if err := Credit(ctx, s.pool, f.m, f.c, KindAdjustment,
			"test faucet", "it-faucet-unheld:"+f.m, money.MustParse(f.amt), "", "test"); err != nil {
			t.Fatal(err)
		}
	}
	// The buy side is held; the seller's only hold is an UNRELATED
	// order — the fill's sell order was never frozen.
	if err := Freeze(ctx, s.pool, "ob1", "alice", "BTC/USDT", "buy", "USDT", money.MustParse("10.00002")); err != nil {
		t.Fatal(err)
	}
	if err := Freeze(ctx, s.pool, "os-other", "bob", "BTC/USDT", "sell", "BTC", money.MustParse("0.5")); err != nil {
		t.Fatal(err)
	}

	fill := events.TradeFill{
		Market: "BTC/USDT", Seq: 9,
		BuyOrderID: "ob1", SellOrderID: "os-missing",
		BuyMemberID: "alice", SellMemberID: "bob", TakerSide: "buy",
		Price: "50000.10", Amount: "0.0002", Turnover: "10.00002", BuyTurnover: "10.00002",
		BuyFee: "0.0000002", SellFee: "0.01",
	}
	env, _, err := events.New(uuid.NewString(), "BTC/USDT", events.TopicTradeFill, time.Now().UTC(), fill)
	if err != nil {
		t.Fatal(err)
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return SettleEnvelope(ctx, tx, env)
	})
	if !errors.Is(err, ErrHoldNotFound) {
		t.Fatalf("settle fill against unheld order: err = %v, want ErrHoldNotFound", err)
	}

	// The batch rolled back: neither side moved, the unrelated hold is
	// untouched, and the fold still holds.
	_, aFrozen := s.balance(t, "alice", "USDT")
	s.mustEqual(t, "alice USDT frozen after rollback", aFrozen, "10.00002")
	bAvail, bFrozen := s.balance(t, "bob", "BTC")
	s.mustEqual(t, "bob BTC avail after rollback", bAvail, "0.5")
	s.mustEqual(t, "bob BTC frozen after rollback", bFrozen, "0.5")
	folds, err := VerifyFold(ctx, s.pool, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range folds {
		if !f.OK {
			t.Errorf("fold broken for %s", f.Coin)
		}
	}
}

// TestCompletionReleasesRemainder: a partially-filled buy order that
// gets canceled releases the un-settled frozen remainder (spec #22
// story 6), idempotently under redelivery.
func TestCompletionReleasesRemainder(t *testing.T) {
	s := newStack(t)
	s.produce(events.TopicMemberRegister, "m-cara", events.MemberRegistered{MemberID: "cara"})
	s.drain(t)
	if err := Credit(context.Background(), s.pool, "cara", "USDT", KindAdjustment,
		"test faucet", "it-faucet:cara", money.MustParse("100"), "", "test"); err != nil {
		t.Fatal(err)
	}
	if err := Credit(context.Background(), s.pool, "dan", "BTC", KindAdjustment,
		"test faucet", "it-faucet:dan", money.MustParse("1"), "", "test"); err != nil {
		t.Fatal(err)
	}
	if err := Freeze(context.Background(), s.pool, "xx", "dan", "BTC/USDT", "sell", "BTC", money.MustParse("0.001")); err != nil {
		t.Fatal(err)
	}
	if err := Freeze(context.Background(), s.pool, "oc1", "cara", "BTC/USDT", "buy", "USDT", money.MustParse("50")); err != nil {
		t.Fatal(err)
	}
	// one partial fill spends 18.5 of the 50 hold
	s.produce(events.TopicTradeFill, "BTC/USDT", events.TradeFill{
		Market: "BTC/USDT", Seq: 1, BuyOrderID: "oc1", SellOrderID: "xx",
		BuyMemberID: "cara", SellMemberID: "dan", TakerSide: "sell",
		Price: "50000", Amount: "0.00037", Turnover: "18.5", BuyTurnover: "18.5",
		BuyFee: "0", SellFee: "0",
	})
	s.drain(t)
	// canceled: the 31.5 remainder releases
	s.produce(events.TopicOrderCompleted, "BTC/USDT", events.OrderCompleted{
		Market: "BTC/USDT", OrderID: "oc1", MemberID: "cara", Side: "buy", Kind: "limit",
		Status: "canceled", FilledAmount: "0.00037", Turnover: "18.5",
	})
	s.drain(t)
	// redelivery of the completion is a no-op
	s.produce(events.TopicOrderCompleted, "BTC/USDT", events.OrderCompleted{
		Market: "BTC/USDT", OrderID: "oc1", MemberID: "cara", Side: "buy", Kind: "limit",
		Status: "canceled", FilledAmount: "0.00037", Turnover: "18.5",
	})
	s.drain(t)

	avail, frozen := s.balance(t, "cara", "USDT")
	s.mustEqual(t, "cara USDT avail", avail, "81.5") // 100 − 18.5
	s.mustEqual(t, "cara USDT frozen", frozen, "0")
	folds, err := VerifyFold(context.Background(), s.pool, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range folds {
		if !f.OK {
			t.Errorf("fold broken for %s", f.Coin)
		}
	}
}

// TestDepositCreditExactlyOnce drives the confirmation counter and the
// credit threshold: detected → counter → credit at exactly N, exactly
// once (spec #22 stories 2/3).
func TestDepositCreditExactlyOnce(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	s.produce(events.TopicMemberRegister, "m-dora", events.MemberRegistered{MemberID: "dora"})
	s.drain(t)

	for h := int64(1); h <= 3; h++ {
		_, err := RecordDetected(ctx, s.pool, Deposit{
			Coin: "BTC", Member: "dora", Address: "sb1qtest", TxID: fmt.Sprintf("tx%d", h),
			Amount: "0.5", Confs: 1,
		}, h)
		if err != nil {
			t.Fatal(err)
		}
	}
	// duplicate detection of the same chain output is a no-op
	if isNew, err := RecordDetected(ctx, s.pool, Deposit{
		Coin: "BTC", Member: "dora", Address: "sb1qtest", TxID: "tx1",
		Amount: "0.5", Confs: 1,
	}, 1); err != nil || isNew {
		t.Fatalf("re-detect = %v/%v, want false/nil", isNew, err)
	}

	// tip 2: tx1 has 2 confs (< 3) — detected but not credited
	if err := UpdateConfirmations(ctx, s.pool, "BTC", 2); err != nil {
		t.Fatal(err)
	}
	if n, err := CreditDue(ctx, s.pool, "BTC", 3); err != nil || n != 0 {
		t.Fatalf("credit at tip 2 = %d/%v, want 0", n, err)
	}
	var status string
	_ = s.pool.QueryRow(ctx, `SELECT status FROM deposits WHERE txid='tx1'`).Scan(&status)
	if status != "detected" {
		t.Fatalf("tx1 status = %s, want detected", status)
	}

	// tip 3: tx1 credits (3 confs), tx2 stays at 2
	if err := UpdateConfirmations(ctx, s.pool, "BTC", 3); err != nil {
		t.Fatal(err)
	}
	if n, err := CreditDue(ctx, s.pool, "BTC", 3); err != nil || n != 1 {
		t.Fatalf("credit at tip 3 = %d/%v, want 1", n, err)
	}
	// repeated credit passes change nothing
	for range 3 {
		if n, err := CreditDue(ctx, s.pool, "BTC", 3); err != nil || n != 0 {
			t.Fatalf("re-credit = %d/%v, want 0", n, err)
		}
	}
	avail, _ := s.balance(t, "dora", "BTC")
	s.mustEqual(t, "dora BTC avail", avail, "0.5")

	// tip 4 credits tx2 (3 confs) and tx3 (2 confs stays detected)
	if err := UpdateConfirmations(ctx, s.pool, "BTC", 4); err != nil {
		t.Fatal(err)
	}
	if n, err := CreditDue(ctx, s.pool, "BTC", 3); err != nil || n != 1 {
		t.Fatalf("credit at tip 4 = %d/%v, want 1", n, err)
	}
	avail, _ = s.balance(t, "dora", "BTC")
	s.mustEqual(t, "dora BTC avail", avail, "1")

	folds, err := VerifyFold(ctx, s.pool, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range folds {
		if !f.OK {
			t.Errorf("fold broken for %s", f.Coin)
		}
	}
}

// TestWithdrawalLifecycle covers the fee semantics (fee deducted from
// the requested amount — spec #22 story 4), the debit at request, the
// reject refund, and the legal/illegal state machine transitions.
func TestWithdrawalLifecycle(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	s.produce(events.TopicMemberRegister, "m-eva", events.MemberRegistered{MemberID: "eva"})
	s.drain(t)
	if err := Credit(ctx, s.pool, "eva", "ETH", KindAdjustment,
		"test faucet", "it-faucet:eva", money.MustParse("10"), "", "test"); err != nil {
		t.Fatal(err)
	}
	coin, err := GetCoin(ctx, s.pool, "ETH")
	if err != nil {
		t.Fatal(err)
	}

	// under-minimum and bad-scale requests reject
	if _, err := RequestWithdrawal(ctx, s.pool, coin, "eva", "0xabc", money.MustParse("0.0000001")); err == nil {
		t.Fatal("under-minimum accepted")
	}
	if _, err := RequestWithdrawal(ctx, s.pool, coin, "eva", "0xabc", money.MustParse("0.1234567890123456789")); err == nil {
		t.Fatal("over-scale accepted")
	}
	// insufficient
	if _, err := RequestWithdrawal(ctx, s.pool, coin, "eva", "0xabc", money.MustParse("10.5")); err == nil || !errors.Is(err, ErrInsufficientFunds) {
		t.Fatalf("overdraw err = %v, want ErrInsufficientFunds", err)
	}

	w, err := RequestWithdrawal(ctx, s.pool, coin, "eva", "0xdEaD", money.MustParse("2"))
	if err != nil {
		t.Fatal(err)
	}
	s.mustEqual(t, "fee", w.Fee.String(), "0.004") // seeded ETH fee
	s.mustEqual(t, "net", w.Net.String(), "1.996")
	avail, _ := s.balance(t, "eva", "ETH")
	s.mustEqual(t, "eva ETH after request", avail, "8")

	// reject refunds
	if err := AuditWithdrawal(ctx, s.pool, w.ID, false, "fin@x"); err != nil {
		t.Fatal(err)
	}
	avail, _ = s.balance(t, "eva", "ETH")
	s.mustEqual(t, "eva ETH after reject", avail, "10")

	// second request walks the machine to confirmed
	w2, err := RequestWithdrawal(ctx, s.pool, coin, "eva", "0xdEaD", money.MustParse("2"))
	if err != nil {
		t.Fatal(err)
	}
	if err := AuditWithdrawal(ctx, s.pool, w2.ID, true, "fin@x"); err != nil {
		t.Fatal(err)
	}
	// illegal: confirm directly from approved
	if err := MarkWithdrawalConfirmed(ctx, s.pool, w2.ID); err == nil || !errors.Is(err, ErrInvalidState) {
		t.Fatalf("skip-state err = %v, want ErrInvalidState", err)
	}
	for _, step := range []struct {
		fn   func() error
		want string
	}{
		{func() error { return MarkWithdrawalSigned(ctx, s.pool, w2.ID, "0xtx") }, WSigned},
		{func() error { return MarkWithdrawalBroadcast(ctx, s.pool, w2.ID, "0xtx") }, WBroadcast},
		{func() error { return MarkWithdrawalConfirmed(ctx, s.pool, w2.ID) }, WConfirmed},
	} {
		if err := step.fn(); err != nil {
			t.Fatal(err)
		}
		var st string
		if err := s.pool.QueryRow(ctx, `SELECT state FROM withdrawals WHERE id=$1`, w2.ID).Scan(&st); err != nil {
			t.Fatal(err)
		}
		if st != step.want {
			t.Fatalf("state = %s, want %s", st, step.want)
		}
	}
	avail, _ = s.balance(t, "eva", "ETH")
	s.mustEqual(t, "eva ETH confirmed", avail, "8")

	// state machine table sanity (unit-grade, no DB)
	for _, bad := range []struct{ from, to string }{
		{WConfirmed, WApproved}, {WRejected, WApproved}, {WAudit, WSigned},
		{WRefunded, WApproved}, {WBroadcast, WAudit},
	} {
		if WithdrawalTransition(bad.from, bad.to) {
			t.Errorf("transition %s→%s must be illegal", bad.from, bad.to)
		}
	}
	if !WithdrawalTransition(WFailed, WApproved) || !WithdrawalTransition(WFailed, WRefunded) {
		t.Error("failed must admit retry and refund")
	}
	for _, bad := range []struct{ from, to string }{
		{SConfirmed, SPending}, {SFunding, SConfirmed}, {SPending, SConfirmed},
	} {
		if SweepTransition(bad.from, bad.to) {
			t.Errorf("sweep transition %s→%s must be illegal", bad.from, bad.to)
		}
	}
	if !SweepTransition(SFailed, SPending) {
		t.Error("failed sweep must admit retry")
	}
	for _, bad := range []struct{ from, to string }{
		{HConfirmed, HPending}, {HPending, HConfirmed},
	} {
		if HotTransferTransition(bad.from, bad.to) {
			t.Errorf("hot transfer %s→%s must be illegal", bad.from, bad.to)
		}
	}

	folds, err := VerifyFold(ctx, s.pool, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range folds {
		if !f.OK {
			t.Errorf("fold broken for %s", f.Coin)
		}
	}
}

// TestSignedRecoveryFailurePreservesTxid is the audit #83 regression:
// a signed withdrawal whose crash-recovery re-broadcast fails must
// reach failed FROM signed with its recorded txid intact. The old
// path forced a signed→broadcast mark with an empty txid (wiping the
// record) and then no-opped the fail, stranding the row in broadcast.
// The empty Senders make signing fail deterministically (no EVM
// client configured), which is exactly the recovery failure mode.
func TestSignedRecoveryFailurePreservesTxid(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	s.produce(events.TopicMemberRegister, "m-gina", events.MemberRegistered{MemberID: "gina"})
	s.drain(t)
	if err := Credit(ctx, s.pool, "gina", "ETH", KindAdjustment,
		"test faucet", "it-faucet:gina", money.MustParse("10"), "", "test"); err != nil {
		t.Fatal(err)
	}
	coin, err := GetCoin(ctx, s.pool, "ETH")
	if err != nil {
		t.Fatal(err)
	}
	w, err := RequestWithdrawal(ctx, s.pool, coin, "gina", "0xdEaD", money.MustParse("2"))
	if err != nil {
		t.Fatal(err)
	}
	if err := AuditWithdrawal(ctx, s.pool, w.ID, true, "fin@x"); err != nil {
		t.Fatal(err)
	}
	if err := MarkWithdrawalSigned(ctx, s.pool, w.ID, "0xrecorded"); err != nil {
		t.Fatal(err)
	}
	if err := execWithdrawals(ctx, s.pool, &Senders{}, s.log); err != nil {
		t.Fatal(err)
	}
	got, err := LoadWithdrawal(ctx, s.pool, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != WFailed {
		t.Fatalf("state = %s, want failed (resolvable)", got.State)
	}
	if got.TxID != "0xrecorded" {
		t.Fatalf("txid = %q, want the recorded txid preserved", got.TxID)
	}
	if got.Error == "" {
		t.Fatal("failed withdrawal carries no error detail")
	}
}

// TestEvictedBroadcastWithdrawalRetryAndRefund is the audit #84
// regression: once confirmTx's eviction path fails a broadcast
// withdrawal (MarkWithdrawalFailedFrom), the ordinary Employee
// resolutions — retry and refund — must be reachable.
func TestEvictedBroadcastWithdrawalRetryAndRefund(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	s.produce(events.TopicMemberRegister, "m-hank", events.MemberRegistered{MemberID: "hank"})
	s.drain(t)
	if err := Credit(ctx, s.pool, "hank", "ETH", KindAdjustment,
		"test faucet", "it-faucet:hank", money.MustParse("10"), "", "test"); err != nil {
		t.Fatal(err)
	}
	coin, err := GetCoin(ctx, s.pool, "ETH")
	if err != nil {
		t.Fatal(err)
	}
	broadcast := func() Withdrawal {
		w, err := RequestWithdrawal(ctx, s.pool, coin, "hank", "0xdEaD", money.MustParse("2"))
		if err != nil {
			t.Fatal(err)
		}
		if err := AuditWithdrawal(ctx, s.pool, w.ID, true, "fin@x"); err != nil {
			t.Fatal(err)
		}
		if err := MarkWithdrawalSigned(ctx, s.pool, w.ID, "0xevict"); err != nil {
			t.Fatal(err)
		}
		if err := MarkWithdrawalBroadcast(ctx, s.pool, w.ID, "0xevict"); err != nil {
			t.Fatal(err)
		}
		return w
	}
	evict := func(w Withdrawal) {
		if err := MarkWithdrawalFailedFrom(ctx, s.pool, w.ID, WBroadcast,
			"broadcast tx 0xevict evicted by reorg after broadcast"); err != nil {
			t.Fatal(err)
		}
	}
	// Retry path.
	w1 := broadcast()
	evict(w1)
	if err := RetryWithdrawal(ctx, s.pool, w1.ID); err != nil {
		t.Fatalf("retry after eviction: %v", err)
	}
	got, err := LoadWithdrawal(ctx, s.pool, w1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != WApproved {
		t.Fatalf("after retry state = %s, want approved", got.State)
	}
	// Refund path.
	w2 := broadcast()
	evict(w2)
	if err := RefundWithdrawal(ctx, s.pool, w2.ID, "fin@x"); err != nil {
		t.Fatalf("refund after eviction: %v", err)
	}
	got, err = LoadWithdrawal(ctx, s.pool, w2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != WRefunded {
		t.Fatalf("after refund state = %s, want refunded", got.State)
	}
	avail, _ := s.balance(t, "hank", "ETH")
	s.mustEqual(t, "hank ETH (w1 out, w2 refunded)", avail, "8")
}

// TestEvictedBroadcastFailsThroughExecutor is the audit #149
// eviction IT — the gap behind audit #84's verification: the #84
// test above hand-marks the failure, so confirmTx's depth<0 wiring
// (failEvicted + MarkWithdrawalFailedFrom) was code-verified only.
// Here a btcd fake that knows no transaction (every
// getrawtransaction answers RPC -5, so the real client's Depth is
// definitively -1) drives a broadcast withdrawal through
// execWithdrawals: the executor itself must file the chain_error
// Incident and fail the record, and the retry/refund resolutions
// must attach to the executor-produced failure.
func TestEvictedBroadcastFailsThroughExecutor(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	s.produce(events.TopicMemberRegister, "m-erin", events.MemberRegistered{MemberID: "erin"})
	s.drain(t)
	if err := Credit(ctx, s.pool, "erin", "BTC", KindAdjustment,
		"test faucet", "it-faucet:erin", money.MustParse("10"), "", "test"); err != nil {
		t.Fatal(err)
	}
	coin, err := GetCoin(ctx, s.pool, "BTC")
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"result":null,"error":{"code":-5,"message":"No such mempool or blockchain transaction"}}`)
	}))
	defer srv.Close()
	rpc, err := btc.NewRPC("btc", srv.URL, "u", "p", false, "simnet")
	if err != nil {
		t.Fatal(err)
	}
	senders := &Senders{UTXO: map[string]*btc.RPC{"btc": rpc}}

	broadcast := func() Withdrawal {
		w, err := RequestWithdrawal(ctx, s.pool, coin, "erin", "mvPkf2g9pLRf8bQrGSQSQtwvK8xDmTYVCr", money.MustParse("2"))
		if err != nil {
			t.Fatal(err)
		}
		if err := AuditWithdrawal(ctx, s.pool, w.ID, true, "fin@x"); err != nil {
			t.Fatal(err)
		}
		if err := MarkWithdrawalSigned(ctx, s.pool, w.ID, "txevict"); err != nil {
			t.Fatal(err)
		}
		if err := MarkWithdrawalBroadcast(ctx, s.pool, w.ID, "txevict"); err != nil {
			t.Fatal(err)
		}
		return w
	}

	// First eviction: the executor fails the record and files the
	// incident; retry re-arms it.
	w1 := broadcast()
	if err := execWithdrawals(ctx, s.pool, senders, s.log); err != nil {
		t.Fatal(err)
	}
	got, err := LoadWithdrawal(ctx, s.pool, w1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != WFailed {
		t.Fatalf("state = %s, want failed (executor eviction path)", got.State)
	}
	if !strings.Contains(got.Error, "evicted") {
		t.Fatalf("error = %q, want the eviction detail", got.Error)
	}
	var incidents int
	if err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM incidents WHERE coin = 'BTC' AND kind = 'chain_error'`).Scan(&incidents); err != nil {
		t.Fatal(err)
	}
	if incidents != 1 {
		t.Fatalf("chain_error incidents = %d, want 1 (failEvicted)", incidents)
	}
	if err := RetryWithdrawal(ctx, s.pool, w1.ID); err != nil {
		t.Fatalf("retry after executor eviction: %v", err)
	}
	got, err = LoadWithdrawal(ctx, s.pool, w1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != WApproved {
		t.Fatalf("after retry state = %s, want approved", got.State)
	}

	// Second eviction (a fresh withdrawal — w1 sits approved again
	// and is out of this pass's way once failed by the missing
	// signer, which does not touch the refund assertions): refund
	// restores the member's balance.
	w2 := broadcast()
	if err := execWithdrawals(ctx, s.pool, senders, s.log); err != nil {
		t.Fatal(err)
	}
	got, err = LoadWithdrawal(ctx, s.pool, w2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != WFailed {
		t.Fatalf("second withdrawal state = %s, want failed (executor eviction path)", got.State)
	}
	if err := RefundWithdrawal(ctx, s.pool, w2.ID, "fin@x"); err != nil {
		t.Fatalf("refund after executor eviction: %v", err)
	}
	got, err = LoadWithdrawal(ctx, s.pool, w2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != WRefunded {
		t.Fatalf("after refund state = %s, want refunded", got.State)
	}
	avail, _ := s.balance(t, "erin", "BTC")
	s.mustEqual(t, "erin BTC (w1 out, w2 refunded)", avail, "8")
}

// TestReconcileCountsPendingWithdrawal is the audit #111 regression:
// a withdrawal that is merely approved (debited in the Ledger, funds
// still in the hot wallet) must reconcile OK via the explicit pending
// component, not read as a shortfall. Expectations are measured from
// the baseline pass so the shared test DB's other rows cannot skew
// them.
func TestReconcileCountsPendingWithdrawal(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	s.produce(events.TopicMemberRegister, "m-ivan", events.MemberRegistered{MemberID: "ivan"})
	s.drain(t)
	if err := Credit(ctx, s.pool, "ivan", "ETH", KindAdjustment,
		"test faucet", "it-faucet:ivan", money.MustParse("10"), "", "test"); err != nil {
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

	w, err := RequestWithdrawal(ctx, s.pool, coin, "ivan", "0xdEaD", money.MustParse("2"))
	if err != nil {
		t.Fatal(err)
	}
	if err := AuditWithdrawal(ctx, s.pool, w.ID, true, "fin@x"); err != nil {
		t.Fatal(err)
	}
	rc, err := ReconcileCoin(ctx, s.pool, coin)
	if err != nil {
		t.Fatal(err)
	}
	s.mustEqual(t, "pending component", rc.Pending, "2")
	if !rc.OK {
		t.Fatalf("approved withdrawal must reconcile OK, delta = %s (expected %s, chain %s)",
			rc.Delta, rc.ExpectedHot, rc.ChainHot)
	}
}

// fakeChain is a scripted chain.Watcher for reorg scenarios: blocks
// are replaced wholesale to simulate a reorg, and TxExists answers
// from the CURRENT script — exactly what a node would report after
// the replacement chain wins.
type fakeBlock struct {
	deposits []chain.Deposit
	spends   []chain.Spend
}

type fakeChain struct {
	tip    int64
	blocks map[int64]fakeBlock
	// depth is the scripted Depth answer (audit #149): 0 by default —
	// the pre-#149 fake could answer nothing else — and a scenario
	// scripts -1 to drive the eviction paths with a chain that
	// definitively no longer knows the tx.
	depth int64
}

func (f *fakeChain) Height(context.Context) (int64, error) { return f.tip, nil }

func (f *fakeChain) ScanBlock(_ context.Context, h int64, watch map[string]string) ([]chain.Deposit, []chain.Spend, error) {
	b := f.blocks[h]
	var deps []chain.Deposit
	for _, d := range b.deposits {
		if _, ok := watch[d.Address]; ok {
			deps = append(deps, d)
		}
	}
	return deps, b.spends, nil
}

func (f *fakeChain) TxExists(_ context.Context, txid string, height int64) (bool, error) {
	for _, d := range f.blocks[height].deposits {
		if d.TxID == txid {
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeChain) Depth(context.Context, string) (int64, error) { return f.depth, nil }
func (f *fakeChain) Decimals(context.Context, string) (int32, error) {
	return 8, nil
}

// setupBTCWatcher arms a BTC CoinWatcher over a fakeChain: the seeded
// coin gets the standard test xpub and a 1-confirmation threshold so
// scenarios stay short.
func setupBTCWatcher(t *testing.T, s *itStack, member string) (Coin, *CoinWatcher, *fakeChain, string, string) {
	t.Helper()
	ctx := context.Background()
	seed, err := keys.Seed("abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about", "")
	if err != nil {
		t.Fatal(err)
	}
	acct, err := keys.DeriveAccount(seed, "btc", keys.MainNet)
	if err != nil {
		t.Fatal(err)
	}
	xpub, err := acct.XPub()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE coins SET xpub = $1, confirmations = 1 WHERE name = 'BTC'`, xpub); err != nil {
		t.Fatal(err)
	}
	coin, err := GetCoin(ctx, s.pool, "BTC")
	if err != nil {
		t.Fatal(err)
	}
	watch, err := keys.ImportXPub("btc", WatchNet(coin), xpub)
	if err != nil {
		t.Fatal(err)
	}
	s.produce(events.TopicMemberRegister, "m-"+member, events.MemberRegistered{MemberID: member})
	s.drain(t)
	depAddr, err := AddressFor(ctx, s.pool, watch, "BTC", member)
	if err != nil {
		t.Fatal(err)
	}
	hotAddr, err := watch.HotAddress()
	if err != nil {
		t.Fatal(err)
	}
	fc := &fakeChain{blocks: map[int64]fakeBlock{}}
	cw, err := NewCoinWatcher(ctx, s.pool, coin, fc, s.log)
	if err != nil {
		t.Fatal(err)
	}
	return coin, cw, fc, hotAddr, depAddr
}

func tick(t *testing.T, cw *CoinWatcher) {
	t.Helper()
	if err := cw.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// TestReorgRepairsUtxoIndex is the audit #82 regression: a reorg that
// evicts a spending transaction must return the spend index to its
// pre-spend state (the spent output spendable again, the ghost output
// the spending tx created gone), and reconciliation — its chain side
// taken from the node, not the index — stays OK.
func TestReorgRepairsUtxoIndex(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	coin, cw, fc, hotAddr, depAddr := setupBTCWatcher(t, s, "judy")

	// Block 1: a 5 BTC deposit lands and credits (conf = 1).
	fc.blocks[1] = fakeBlock{deposits: []chain.Deposit{
		{TxID: "txdep", Vout: 0, Address: depAddr, Amount: decimal.NewFromInt(5), Height: 1},
	}}
	fc.tip = 1
	tick(t, cw)
	avail, _ := s.balance(t, "judy", "BTC")
	s.mustEqual(t, "judy BTC after credit", avail, "5")

	// Blocks 2-4 empty; block 5 sweeps the deposit output to the hot
	// address.
	for h := int64(2); h <= 4; h++ {
		fc.blocks[h] = fakeBlock{}
	}
	fc.blocks[5] = fakeBlock{
		spends:   []chain.Spend{{TxID: "txdep", Vout: 0, SpentBy: "txsweep"}},
		deposits: []chain.Deposit{{TxID: "txsweep", Vout: 0, Address: hotAddr, Amount: decimal.NewFromInt(5), Height: 5}},
	}
	fc.tip = 5
	tick(t, cw)
	if rows, err := AddressUtxos(ctx, s.pool, "BTC", depAddr); err != nil || len(rows) != 0 {
		t.Fatalf("after sweep: deposit utxos = %v, %v; want none (spent)", rows, err)
	}

	// Reorg: block 5 is replaced by an empty block; the tip regresses.
	fc.blocks[5] = fakeBlock{}
	fc.tip = 4
	tick(t, cw)

	// The index is back to the pre-spend state.
	rows, err := AddressUtxos(ctx, s.pool, "BTC", depAddr)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].TxID != "txdep" {
		t.Fatalf("after reorg: deposit utxos = %+v; want the pre-spend output back", rows)
	}
	var ghosts int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM utxos WHERE coin='BTC' AND txid='txsweep'`).Scan(&ghosts); err != nil {
		t.Fatal(err)
	}
	if ghosts != 0 {
		t.Fatalf("ghost utxo from the evicted sweep survived (%d rows)", ghosts)
	}

	// Reconciliation stays OK with the chain side read from the node
	// (the surviving chain holds nothing at the hot address).
	oldHot := HotBalanceQuery
	defer func() { HotBalanceQuery = oldHot }()
	HotBalanceQuery = func(context.Context, Coin) (string, bool) { return "0", true }
	rc, err := ReconcileCoin(ctx, s.pool, coin)
	if err != nil {
		t.Fatal(err)
	}
	if !rc.OK {
		t.Fatalf("reconciliation after reorg repair not OK: delta %s (expected %s, chain %s, unswept %s)",
			rc.Delta, rc.ExpectedHot, rc.ChainHot, rc.Unswept)
	}

	// Phase 2 (un-spend branch): the same output is spent again high
	// above the rewind floor — the repair must un-mark it, not delete
	// and re-derive it.
	for h := int64(5); h <= 120; h++ {
		fc.blocks[h] = fakeBlock{}
	}
	fc.blocks[121] = fakeBlock{spends: []chain.Spend{{TxID: "txdep", Vout: 0, SpentBy: "txsweep2"}}}
	fc.tip = 121
	tick(t, cw)
	if rows, err := AddressUtxos(ctx, s.pool, "BTC", depAddr); err != nil || len(rows) != 0 {
		t.Fatalf("after second spend: deposit utxos = %v, %v; want none", rows, err)
	}
	fc.blocks[121] = fakeBlock{}
	fc.tip = 120
	tick(t, cw)
	rows, err = AddressUtxos(ctx, s.pool, "BTC", depAddr)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].TxID != "txdep" {
		t.Fatalf("after deep reorg: deposit utxos = %+v; want the spent output un-marked", rows)
	}
}

// TestDeepReorgBelowOldWindowFilesIncident is the audit #110
// regression: a credited deposit evicted by a reorg whose depth
// exceeds the old 2×confirmations verification window must still be
// re-verified and file its ADR-0008 incident (never a clawback).
func TestDeepReorgBelowOldWindowFilesIncident(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	_, cw, fc, _, depAddr := setupBTCWatcher(t, s, "kyle")

	fc.blocks[1] = fakeBlock{}
	fc.blocks[2] = fakeBlock{}
	fc.blocks[3] = fakeBlock{deposits: []chain.Deposit{
		{TxID: "txdeep", Vout: 0, Address: depAddr, Amount: decimal.NewFromInt(5), Height: 3},
	}}
	for h := int64(4); h <= 8; h++ {
		fc.blocks[h] = fakeBlock{}
	}
	fc.tip = 8
	tick(t, cw)
	avail, _ := s.balance(t, "kyle", "BTC")
	s.mustEqual(t, "kyle BTC after credit", avail, "5")

	// Reorg: the deposit's block is replaced and the tip regresses by
	// one — the eviction sits far below the old 2×1-block window.
	fc.blocks[3] = fakeBlock{}
	fc.tip = 7
	tick(t, cw)

	var status string
	if err := s.pool.QueryRow(ctx, `SELECT status FROM deposits WHERE coin='BTC' AND txid='txdeep'`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "invalidated" {
		t.Fatalf("deposit status = %s, want invalidated", status)
	}
	var incidents int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM incidents WHERE coin='BTC' AND kind='reorg_invalidated_deposit'`).Scan(&incidents); err != nil {
		t.Fatal(err)
	}
	if incidents != 1 {
		t.Fatalf("incidents = %d, want 1 (ADR-0008 adjudication)", incidents)
	}
	// No automatic clawback: the credited balance is untouched.
	avail, _ = s.balance(t, "kyle", "BTC")
	s.mustEqual(t, "kyle BTC after invalidation (no clawback)", avail, "5")
}

// TestPoisonFillParkedAndSettlementContinues is the audit #86
// regression: a malformed trade.fill (well-formed JSON, non-decimal
// amount) must not wedge settlement. Below the attempts cap its
// failure is still fatal (restart + redelivery); at the cap it is
// parked as a dead letter with a poison_event Incident, and the
// well-formed fill behind it in the same topic settles. On main the
// panic aborts the whole batch transaction and every retry dies the
// same way.
func TestPoisonFillParkedAndSettlementContinues(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()

	oldCap := MaxSettleAttempts
	MaxSettleAttempts = 2
	defer func() { MaxSettleAttempts = oldCap }()

	s.produce(events.TopicMemberRegister, "m-carol", events.MemberRegistered{MemberID: "carol"})
	s.produce(events.TopicMemberRegister, "m-dave", events.MemberRegistered{MemberID: "dave"})
	s.drain(t)
	for _, f := range []struct{ m, c, amt string }{
		{"carol", "USDT", "1000"}, {"dave", "BTC", "1"},
	} {
		if err := Credit(ctx, s.pool, f.m, f.c, KindAdjustment,
			"test faucet", "it-faucet:"+f.m, money.MustParse(f.amt), "", "test"); err != nil {
			t.Fatal(err)
		}
	}
	if err := Freeze(ctx, s.pool, "ob1", "carol", "BTC/USDT", "buy", "USDT", money.MustParse("10.00002")); err != nil {
		t.Fatal(err)
	}
	if err := Freeze(ctx, s.pool, "os1", "dave", "BTC/USDT", "sell", "BTC", money.MustParse("0.0002")); err != nil {
		t.Fatal(err)
	}

	poison := events.TradeFill{
		Market: "BTC/USDT", Seq: 99,
		BuyOrderID: "ob1", SellOrderID: "os1",
		BuyMemberID: "carol", SellMemberID: "dave", TakerSide: "buy",
		Price: "50000.10", Amount: "not-a-decimal", Turnover: "10.00002", BuyTurnover: "10.00002",
		BuyFee: "0.0000002", SellFee: "0.01",
	}
	poisonID := s.produce(events.TopicTradeFill, "BTC/USDT", poison)
	good := poison
	good.Seq = 7
	good.Amount = "0.0002"
	s.produce(events.TopicTradeFill, "BTC/USDT", good)

	// applyOnce polls one batch from cl and applies it — one
	// "process lifetime" of the settlement loop.
	applyOnce := func(cl *kgo.Client) error {
		pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		for {
			fetches := cl.PollRecords(pctx, 100)
			n := 0
			for _, f := range fetches {
				for _, tp := range f.Topics {
					n += len(tp.Partitions[0].Records)
				}
			}
			if n == 0 {
				if pctx.Err() != nil {
					t.Fatal("no records delivered to settlement consumer")
				}
				continue
			}
			return applyLedgerFetches(pctx, s.pool, s.log, cl, fetches)
		}
	}

	// Lifetime 1: the poison fails (attempt 1 < cap) — fatal, nothing
	// commits, the good fill behind it does NOT settle yet.
	if err := applyOnce(s.consumer); err == nil {
		t.Fatal("first poison attempt must be fatal below the cap")
	}
	var attempts int
	var parkedAt *time.Time
	if err := s.pool.QueryRow(ctx, `SELECT attempts, parked_at FROM dead_letters WHERE envelope_id = $1`,
		poisonID).Scan(&attempts, &parkedAt); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 || parkedAt != nil {
		t.Fatalf("after attempt 1: attempts = %d, parked = %v; want 1, unparked", attempts, parkedAt)
	}
	cAvail, _ := s.balance(t, "carol", "BTC")
	s.mustEqual(t, "carol BTC before park (good fill blocked)", cAvail, "0")

	// Lifetime 2: a fresh consumer in the same group is redelivered
	// the uncommitted batch; the poison hits the cap, parks, and the
	// good fill settles.
	s.consumer.Close()
	cl2, err := kafka.NewConsumer(s.cfg, "wallet-it", []string{
		events.TopicTradeFill, events.TopicOrderCompleted, events.TopicMemberRegister,
	}, kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		t.Fatal(err)
	}
	defer cl2.Close()
	if err := applyOnce(cl2); err != nil {
		t.Fatalf("second lifetime must park the poison and settle the rest: %v", err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT attempts, parked_at FROM dead_letters WHERE envelope_id = $1`,
		poisonID).Scan(&attempts, &parkedAt); err != nil {
		t.Fatal(err)
	}
	if attempts != 2 || parkedAt == nil {
		t.Fatalf("after attempt 2: attempts = %d, parked = %v; want 2, parked", attempts, parkedAt)
	}
	var incidents int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM incidents WHERE kind = 'poison_event' AND coin = 'BTC'`).Scan(&incidents); err != nil {
		t.Fatal(err)
	}
	if incidents != 1 {
		t.Fatalf("poison_event incidents = %d, want 1", incidents)
	}
	cAvail, cFrozen := s.balance(t, "carol", "BTC")
	s.mustEqual(t, "carol BTC after park", cAvail, "0.0001998")
	s.mustEqual(t, "carol BTC frozen", cFrozen, "0")
	dAvail, _ := s.balance(t, "dave", "USDT")
	s.mustEqual(t, "dave USDT after park", dAvail, "9.99002")
	folds, err := VerifyFold(ctx, s.pool, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range folds {
		if !f.OK {
			t.Errorf("fold broken for %s", f.Coin)
		}
	}
}
