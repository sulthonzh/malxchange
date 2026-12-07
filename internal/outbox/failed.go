package outbox

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The failed-row ops surface (audit #145): a row parked at
// status='failed' defers every later row of its (topic, key), so an
// operator needs to see the parked heads and adjudicate them —
// requeue the head (the broker fault is fixed; deliver it and
// everything queued behind it) or delete it (the payload is poison;
// the key's later rows may pass). The wallet service serves these
// over its internal RPC next to the Incidents they file.

// FailedRow is one parked outbox row.
type FailedRow struct {
	ID        string
	Topic     string
	Key       string
	Attempts  int
	LastError string
	CreatedAt time.Time
}

// ListFailed returns every row parked at status='failed', oldest
// first — the adjudication queue.
func ListFailed(ctx context.Context, db *pgxpool.Pool) ([]FailedRow, error) {
	rows, err := db.Query(ctx, `
		SELECT id, topic, key, attempts, COALESCE(last_error, ''), created_at
		FROM outbox WHERE status = 'failed' ORDER BY created_at, seq`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FailedRow
	for rows.Next() {
		var f FailedRow
		if err := rows.Scan(&f.ID, &f.Topic, &f.Key, &f.Attempts, &f.LastError, &f.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// RequeueFailed returns a parked row to pending with its attempt
// count reset, so the relay offers it to the broker again (and, once
// it publishes, every row deferred behind it). It reports whether a
// failed row was actually requeued.
func RequeueFailed(ctx context.Context, db *pgxpool.Pool, id string) (bool, error) {
	tag, err := db.Exec(ctx, `
		UPDATE outbox
		SET status = 'pending', attempts = 0, next_attempt_at = now(),
		    claimed_at = NULL, last_error = NULL
		WHERE id = $1 AND status = 'failed'`, id)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// DeleteFailed removes a parked row outright — the poison-payload
// adjudication: the event is dropped for good and the key's later
// rows are free to flow. It reports whether a failed row was
// actually deleted.
func DeleteFailed(ctx context.Context, db *pgxpool.Pool, id string) (bool, error) {
	tag, err := db.Exec(ctx, `
		DELETE FROM outbox WHERE id = $1 AND status = 'failed'`, id)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}
