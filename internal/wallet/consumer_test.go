package wallet

import (
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// TestConnClassErrorClassification pins the audit #149 distinction:
// connection-class failures (database restarting, connection dead)
// must NOT burn an envelope's settle-attempts budget, while genuine
// envelope faults (server answers with a data/logic error) must.
func TestConnClassErrorClassification(t *testing.T) {
	connClass := []struct {
		name string
		err  error
	}{
		{"connection exception 08006", &pgconn.PgError{Code: "08006"}},
		{"connection failure 08000", &pgconn.PgError{Code: "08000"}},
		{"admin shutdown 57P01", &pgconn.PgError{Code: "57P01"}},
		{"crash shutdown 57P02", &pgconn.PgError{Code: "57P02"}},
		{"cannot connect now 57P03", &pgconn.PgError{Code: "57P03"}},
		{"wrapped shutdown", fmt.Errorf("settle tx: %w", &pgconn.PgError{Code: "57P01"})},
		{"connect error", &pgconn.ConnectError{}},
		{"net timeout", &net.DNSError{IsTimeout: true}},
		{"wrapped net error", fmt.Errorf("query: %w", &net.OpError{Op: "read", Err: errors.New("connection reset by peer")})},
	}
	for _, c := range connClass {
		if !isConnClassError(c.err) {
			t.Errorf("%s: isConnClassError = false, want true", c.name)
		}
	}
	envelopeFaults := []struct {
		name string
		err  error
	}{
		{"check violation 23514", &pgconn.PgError{Code: "23514"}},
		{"unique violation 23505", &pgconn.PgError{Code: "23505"}},
		{"invalid text 22P02", &pgconn.PgError{Code: "22P02"}},
		{"plain error", errors.New("insufficient funds")},
		{"deadline is not conn class by itself", fmt.Errorf("slow query at %s", time.Now())},
	}
	for _, c := range envelopeFaults {
		if isConnClassError(c.err) {
			t.Errorf("%s: isConnClassError = true, want false", c.name)
		}
	}
}
