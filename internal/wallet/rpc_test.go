package wallet

import (
	"net/url"
	"testing"
	"time"
)

// The Journal keyset cursor (audit issue #102) round-trips its
// (created_at, id) position and rejects anything that is not one —
// the pagination order is a determinism promise, so it ships pinned.
func TestJournalCursorRoundTrip(t *testing.T) {
	want := journalCursor{
		At: time.Date(2026, 10, 13, 9, 30, 15, 123456000, time.UTC),
		ID: "0f8fad5b-d9cb-469f-a165-70867728950e",
	}
	got, err := decodeJournalCursor(encodeJournalCursor(want))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !got.At.Equal(want.At) || got.ID != want.ID {
		t.Fatalf("cursor = %+v, want %+v", got, want)
	}
}

func TestJournalCursorRejectsGarbage(t *testing.T) {
	for _, s := range []string{"", "!!!", "aGVsbG8", // valid base64, no separator
		"bm90LWEtdGltZXx4"} { // "not-a-time|x"
		if _, err := decodeJournalCursor(s); err == nil {
			t.Errorf("decodeJournalCursor(%q) succeeded, want error", s)
		}
	}
}

func TestJournalPageParams(t *testing.T) {
	limit, cursor, err := journalPageParams(url.Values{})
	if err != nil || limit != journalDefaultPageSize || cursor != nil {
		t.Fatalf("defaults = %d, %v, %v", limit, cursor, err)
	}

	limit, _, err = journalPageParams(url.Values{"limit": {"50"}})
	if err != nil || limit != 50 {
		t.Fatalf("limit=50 = %d, %v", limit, err)
	}

	limit, _, err = journalPageParams(url.Values{"limit": {"99999"}})
	if err != nil || limit != journalMaxPageSize {
		t.Fatalf("limit clamp = %d, %v; want %d", limit, err, journalMaxPageSize)
	}

	for _, bad := range []url.Values{
		{"limit": {"0"}},
		{"limit": {"-3"}},
		{"limit": {"many"}},
		{"cursor": {"!!!"}},
	} {
		if _, _, err := journalPageParams(bad); err == nil {
			t.Errorf("params %v accepted, want error", bad)
		}
	}

	at := time.Date(2026, 10, 13, 9, 0, 0, 0, time.UTC)
	_, cursor, err = journalPageParams(url.Values{
		"cursor": {encodeJournalCursor(journalCursor{At: at, ID: "abc"})},
	})
	if err != nil || cursor == nil || cursor.ID != "abc" || !cursor.At.Equal(at) {
		t.Fatalf("cursor param = %+v, %v", cursor, err)
	}
}
