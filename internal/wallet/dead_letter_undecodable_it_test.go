//go:build integration

package wallet

import (
	"context"
	"strings"
	"testing"

	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/syaikhipin/malxchange/internal/events"
)

// TestUndecodableEnvelopeParksInDeadLetters is the audit #149
// item-2 regression: a record whose envelope cannot be decoded used
// to be dropped with only a log line — the payload was
// unrecoverable for adjudication. It must now land in dead_letters
// under a synthetic id with topic='undecodable', born parked, with
// the raw payload preserved: verbatim for a syntactically valid JSON
// record, as a JSON string for bytes that are not JSON at all.
func TestUndecodableEnvelopeParksInDeadLetters(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()

	produceRaw := func(value []byte) {
		t.Helper()
		if err := s.producer.ProduceSync(ctx, &kgo.Record{
			Topic: events.TopicTradeFill, Key: []byte("BTC/USDT"), Value: value,
		}).FirstErr(); err != nil {
			t.Fatal(err)
		}
	}
	produceRaw([]byte("this is not an envelope"))
	produceRaw([]byte(`{"hello":"world"}`)) // valid JSON, not an envelope
	s.drain(t)

	rows, err := s.pool.Query(ctx, `
		SELECT envelope_id, payload::text, last_error, parked_at IS NOT NULL
		FROM dead_letters WHERE topic = 'undecodable' ORDER BY envelope_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var sawGarbage, sawJSON bool
	n := 0
	for rows.Next() {
		var id, payload, lastErr string
		var parked bool
		if err := rows.Scan(&id, &payload, &lastErr, &parked); err != nil {
			t.Fatal(err)
		}
		n++
		if !strings.HasPrefix(id, "undecodable:"+events.TopicTradeFill+":") {
			t.Errorf("envelope_id = %q, want undecodable:<topic>:<partition>:<offset>", id)
		}
		if !parked {
			t.Errorf("row %s is not born parked", id)
		}
		if !strings.Contains(lastErr, "undecodable envelope from topic "+events.TopicTradeFill) {
			t.Errorf("row %s last_error = %q, want the origin and decode error", id, lastErr)
		}
		switch {
		case strings.Contains(payload, "this is not an envelope"):
			sawGarbage = true
		case strings.Contains(payload, `"hello"`):
			sawJSON = true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("dead_letters holds %d undecodable rows, want 2", n)
	}
	if !sawGarbage {
		t.Error("non-JSON record's raw payload was not preserved")
	}
	if !sawJSON {
		t.Error("valid-JSON record's raw payload was not preserved verbatim")
	}
}
