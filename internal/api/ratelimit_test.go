package api

import (
	"net/http"
	"testing"
	"time"
)

// The fixed-window anchoring (audit issue #104): sub-day windows ride
// the epoch grid, the daily cap anchors at UTC midnight.
func TestRateWindowStart(t *testing.T) {
	now := time.Date(2026, 10, 13, 9, 30, 15, 0, time.UTC)

	if got := rateWindowStart(now, time.Hour); !got.Equal(time.Date(2026, 10, 13, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("hourly window start = %v", got)
	}
	if got := rateWindowStart(now, 24*time.Hour); !got.Equal(time.Date(2026, 10, 13, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("daily window start = %v", got)
	}
	// A non-UTC clock still anchors the day at UTC midnight.
	zoned := now.In(time.FixedZone("UTC+2", 2*3600))
	if got := rateWindowStart(zoned, 24*time.Hour); got.Location() != time.UTC || got.Hour() != 0 {
		t.Errorf("zoned daily window start = %v", got)
	}
}

func TestClientIP(t *testing.T) {
	req := &http.Request{RemoteAddr: "10.0.0.9:5432", Header: http.Header{}}
	if got := clientIP(req); got != "10.0.0.9" {
		t.Errorf("remote addr ip = %q", got)
	}
	req.Header.Set("X-Forwarded-For", "203.0.113.7, 10.0.0.1")
	if got := clientIP(req); got != "203.0.113.7" {
		t.Errorf("forwarded ip = %q", got)
	}
}
