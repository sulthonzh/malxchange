package wallet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/syaikhipin/malxchange/internal/events"
)

// ConsumerGroup is the wallet's consumer group (one wallet replica:
// the sole Ledger writer).
const ConsumerGroup = "wallet-ledger"

// MaxSettleAttempts bounds how many times one envelope may fail
// settlement (counted across process restarts — attempts persist in
// dead_letters) before it is parked as a dead letter with a
// poison_event Incident and settlement continues past it (audit #86).
// Below the cap a failure is still fatal: restart + idempotent
// redelivery is the recovery for transient faults, and the crash loop
// is the alarm. A package var so tests can lower it.
//
// Connection-class failures (isConnClassError) never increment the
// counter (audit #149): they are infrastructure weather — a Postgres
// restart or a crash-loop deploy — not an envelope fault, and five of
// them in a row used to park a perfectly good fill with its holds
// frozen.
var MaxSettleAttempts = 5

// isConnClassError reports whether err is a connection-class failure:
// the server was unreachable, restarting, or the connection died
// mid-flight. SQLSTATE class 08 is the connection exception family;
// 57P01/57P02/57P03 are the shutdown-in-progress codes a restart
// answers with; a pgconn.ConnectError never got a server response at
// all; and a bare net.Error is the transport dying underneath pgx.
// Everything else — constraint violations, bad data, logic errors —
// is an envelope fault and counts toward the park cap.
func isConnClassError(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch {
		case strings.HasPrefix(pgErr.Code, "08"):
			return true
		case pgErr.Code == "57P01", pgErr.Code == "57P02", pgErr.Code == "57P03":
			return true
		}
		return false
	}
	var connErr *pgconn.ConnectError
	if errors.As(err, &connErr) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}

// ConsumeLedgerTopics is the settlement loop: poll → decode → settle
// each envelope in its own transaction (inbox dedupe + Journal +
// Ledger) → commit offsets. A settle failure below the attempts cap
// is fatal by design (same contract as the exchange engine): the
// process restarts and Redpanda re-delivers. At the cap the envelope
// is parked instead (audit #86) — one poison event must not wedge
// every market's settlement forever.
func ConsumeLedgerTopics(ctx context.Context, db pgxBeginTx, log *slog.Logger, cl *kgo.Client) error {
	for {
		fetches := cl.PollRecords(ctx, 500)
		if fetches.IsClientClosed() || ctx.Err() != nil {
			return nil
		}
		if err := applyLedgerFetches(ctx, db, log, cl, fetches); err != nil {
			return err
		}
	}
}

// pgxBeginTx is the subset needed to open settlement transactions
// (*pgxpool.Pool satisfies it).
type pgxBeginTx interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

func applyLedgerFetches(ctx context.Context, db pgxBeginTx, log *slog.Logger, cl *kgo.Client, fetches kgo.Fetches) (err error) {
	// A panic anywhere in the batch becomes an error return, so the
	// fatal-cause log in run.go sees it (audit #86: panics used to
	// kill the process with no trace of the cause).
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("wallet ledger batch panic: %v", r)
		}
	}()
	var envs []events.Envelope
	var recs []*kgo.Record
	for rec := range fetches.RecordsAll() {
		recs = append(recs, rec)
		env, err := events.Decode(rec.Value)
		if err != nil {
			// An undecodable envelope can never settle, but dropping
			// it outright loses the payload for adjudication (audit
			// #149 item 2): park the raw record in dead_letters
			// first, then let the offset commit as before. A failed
			// park is fatal — the offset must not commit past a
			// record we failed to preserve.
			if perr := parkUndecodable(ctx, db, rec, err); perr != nil {
				return fmt.Errorf("wallet: parking undecodable envelope from %s: %w (decode error: %v)",
					rec.Topic, perr, err)
			}
			log.Error("wallet: undecodable envelope parked in dead_letters",
				"topic", rec.Topic, "partition", rec.Partition, "offset", rec.Offset, "err", err)
			continue
		}
		envs = append(envs, env)
	}
	if len(recs) == 0 {
		return nil
	}

	for _, env := range envs {
		if err := settleOne(ctx, db, env); err != nil {
			if isConnClassError(err) {
				// Infrastructure weather, not an envelope fault:
				// fatal as usual, but the attempts counter is NOT
				// incremented — a database restart must not burn a
				// good envelope's budget toward the park cap
				// (audit #149).
				return fmt.Errorf("settle %s %s: %w (connection-class — fatal, attempt not counted)", env.Type, env.ID, err)
			}
			parked, rerr := recordSettleFailure(ctx, db, env, err)
			if rerr != nil {
				return fmt.Errorf("wallet: recording settle failure for %s %s: %w (original: %v)",
					env.Type, env.ID, rerr, err)
			}
			if parked {
				log.Error("wallet: poison envelope parked as dead letter",
					"topic", env.Type, "id", env.ID, "attempts", MaxSettleAttempts, "err", err)
				continue
			}
			return fmt.Errorf("settle %s %s: %w (fatal — restarting, redelivery is idempotent)", env.Type, env.ID, err)
		}
	}

	cl.MarkCommitRecords(recs...)
	return cl.CommitMarkedOffsets(ctx)
}

// settleOne settles a single envelope in its own transaction. A panic
// from an applier (e.g. a MustParse on producer-controlled data) is
// recovered into an error so it flows through the attempts/park path
// — logged with its cause — instead of dying silently.
func settleOne(ctx context.Context, db pgxBeginTx, env events.Envelope) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic settling %s %s: %v", env.Type, env.ID, r)
		}
	}()
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		return SettleEnvelope(ctx, tx, env)
	})
}

// parkUndecodable preserves a record whose envelope cannot even be
// decoded (audit #149 item 2): there is no envelope id to key on, so
// the row takes a synthetic id from its broker coordinates and
// topic='undecodable', born parked — it can never settle, and the
// raw payload stays available for adjudication instead of vanishing
// with a log line. The payload column is JSONB: a syntactically
// valid JSON record is stored verbatim; anything else is stored as
// a JSON string of the raw bytes, which is lossless for the text
// envelopes are made of.
func parkUndecodable(ctx context.Context, db pgxBeginTx, rec *kgo.Record, cause error) error {
	payload := rec.Value
	if !json.Valid(payload) {
		payload, _ = json.Marshal(string(rec.Value))
	}
	id := fmt.Sprintf("undecodable:%s:%d:%d", rec.Topic, rec.Partition, rec.Offset)
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO dead_letters (envelope_id, topic, key, payload, attempts, last_error, parked_at)
			VALUES ($1, 'undecodable', $2, $3, 0, $4, now())
			ON CONFLICT (envelope_id) DO NOTHING`,
			id, string(rec.Key), payload,
			truncErr(fmt.Errorf("undecodable envelope from topic %s partition %d offset %d: %w",
				rec.Topic, rec.Partition, rec.Offset, cause)))
		return err
	})
}

// recordSettleFailure persists one failed settle attempt in its own
// transaction (the settle transaction itself rolled back). At the
// attempts cap it parks the envelope and files the poison_event
// Incident exactly once; it reports whether the envelope is parked.
func recordSettleFailure(ctx context.Context, db pgxBeginTx, env events.Envelope, cause error) (bool, error) {
	parked := false
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		var attempts int
		if err := tx.QueryRow(ctx, `
			INSERT INTO dead_letters (envelope_id, topic, key, payload, attempts, last_error)
			VALUES ($1, $2, $3, $4, 1, $5)
			ON CONFLICT (envelope_id) DO UPDATE
			SET attempts = dead_letters.attempts + 1, last_error = EXCLUDED.last_error, updated_at = now()
			RETURNING attempts`,
			env.ID, env.Type, env.Key, []byte(env.Data), truncErr(cause)).Scan(&attempts); err != nil {
			return err
		}
		if attempts < MaxSettleAttempts {
			return nil
		}
		tag, err := tx.Exec(ctx, `
			UPDATE dead_letters SET parked_at = now(), updated_at = now()
			WHERE envelope_id = $1 AND parked_at IS NULL`, env.ID)
		if err != nil {
			return err
		}
		parked = true
		if tag.RowsAffected() == 0 {
			return nil // already parked (and incidented) by an earlier pass
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO incidents (id, coin, kind, detail)
			VALUES ($1, $2, 'poison_event', $3)`,
			uuid.NewString(), poisonCoin(env),
			fmt.Sprintf("envelope %s (%s) failed settlement %d times and was parked as a dead letter — last error: %s; payload is in dead_letters for adjudication",
				env.ID, env.Type, attempts, truncErr(cause)))
		return err
	})
	return parked, err
}

// poisonCoin attributes a poison envelope to a Coin for the Incident
// where one is derivable (a fill's market base); "" when it is not.
func poisonCoin(env events.Envelope) string {
	if env.Type != events.TopicTradeFill {
		return ""
	}
	var f events.TradeFill
	if err := json.Unmarshal(env.Data, &f); err != nil {
		return ""
	}
	base, _, err := marketCoins(f.Market)
	if err != nil {
		return ""
	}
	return base
}
