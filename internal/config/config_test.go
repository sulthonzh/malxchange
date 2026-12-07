package config

import (
	"strings"
	"testing"
)

func TestLoadDefaults(t *testing.T) {
	t.Setenv("MAL_PG_PASSWORD", "pg-secret")
	t.Setenv("MAL_KAFKA_USER", "kafka-user")
	t.Setenv("MAL_KAFKA_PASSWORD", "kafka-secret")
	for _, k := range []string{
		"MAL_HTTP_ADDR", "MAL_PG_HOST", "MAL_PG_PORT", "MAL_PG_DATABASE",
		"MAL_PG_USER", "MAL_PG_SCHEMA", "MAL_KAFKA_SEEDS",
	} {
		t.Setenv(k, "")
	}

	cfg, err := Load("api")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.HTTPAddr != ":8080" {
		t.Errorf("HTTPAddr = %q, want :8080", cfg.HTTPAddr)
	}
	if cfg.PG.Host != "postgres" || cfg.PG.Port != "5432" || cfg.PG.Database != "malxchange" {
		t.Errorf("PG defaults wrong: %+v", cfg.PG)
	}
	if cfg.PG.User != "api" || cfg.PG.Schema != "api" {
		t.Errorf("PG user/schema should default to service name: %+v", cfg.PG)
	}
	if len(cfg.Kafka.Seeds) != 1 || cfg.Kafka.Seeds[0] != "redpanda:9092" {
		t.Errorf("Kafka seeds = %v", cfg.Kafka.Seeds)
	}
}

func TestLoadRejectsUnknownService(t *testing.T) {
	if _, err := Load("otc"); err == nil {
		t.Fatal("Load(otc) should fail: not a v1 service")
	}
}

func TestLoadRequiresSecrets(t *testing.T) {
	t.Setenv("MAL_PG_PASSWORD", "")
	t.Setenv("MAL_KAFKA_USER", "")
	t.Setenv("MAL_KAFKA_PASSWORD", "")
	if _, err := Load("wallet"); err == nil {
		t.Fatal("Load should fail without PG/Kafka credentials")
	}
}

func TestLoadRejectsUnsafeSchema(t *testing.T) {
	t.Setenv("MAL_PG_PASSWORD", "x")
	t.Setenv("MAL_KAFKA_USER", "x")
	t.Setenv("MAL_KAFKA_PASSWORD", "x")
	t.Setenv("MAL_PG_SCHEMA", `api"; DROP SCHEMA x`)
	if _, err := Load("api"); err == nil {
		t.Fatal("Load should reject a schema name that is not a plain identifier")
	}
}

func TestPGURLCarriesSearchPath(t *testing.T) {
	u := PG{Host: "db", Port: "5432", Database: "malxchange", User: "wallet", Password: "p/w", Schema: "wallet"}.URL()
	if want := "postgres://wallet:p%2Fw@db:5432/malxchange?search_path=wallet&sslmode=disable"; u != want {
		t.Errorf("URL = %q, want %q", u, want)
	}
}

// Issue #113: a split deployment pointing at a managed Postgres must be
// able to demand TLS — MAL_PG_SSLMODE is honored, not hardcoded off.
func TestLoadHonorsSSLMode(t *testing.T) {
	t.Setenv("MAL_PG_PASSWORD", "pg-secret")
	t.Setenv("MAL_KAFKA_USER", "kafka-user")
	t.Setenv("MAL_KAFKA_PASSWORD", "kafka-secret")
	t.Setenv("MAL_PG_SSLMODE", "require")

	cfg, err := Load("api")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.PG.SSLMode != "require" {
		t.Fatalf("SSLMode = %q, want require", cfg.PG.SSLMode)
	}
	u := cfg.PG.URL()
	if want := "sslmode=require"; !strings.Contains(u, want) {
		t.Errorf("URL = %q, want it to contain %q", u, want)
	}
}

func TestLoadRejectsBogusSSLMode(t *testing.T) {
	t.Setenv("MAL_PG_PASSWORD", "pg-secret")
	t.Setenv("MAL_KAFKA_USER", "kafka-user")
	t.Setenv("MAL_KAFKA_PASSWORD", "kafka-secret")
	t.Setenv("MAL_PG_SSLMODE", "sometimes")
	if _, err := Load("api"); err == nil {
		t.Fatal("Load should reject an unknown MAL_PG_SSLMODE")
	}
}

// Issue #148: verify-full against a private-CA managed Postgres needs
// a CA bundle — MAL_PG_SSLROOTCERT must reach the connection string,
// and must stay absent (system roots) when unset.
func TestLoadHonorsSSLRootCert(t *testing.T) {
	t.Setenv("MAL_PG_PASSWORD", "pg-secret")
	t.Setenv("MAL_KAFKA_USER", "kafka-user")
	t.Setenv("MAL_KAFKA_PASSWORD", "kafka-secret")
	t.Setenv("MAL_PG_SSLMODE", "verify-full")
	t.Setenv("MAL_PG_SSLROOTCERT", "/etc/ssl/managed-ca.pem")

	cfg, err := Load("api")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.PG.SSLRootCert != "/etc/ssl/managed-ca.pem" {
		t.Fatalf("SSLRootCert = %q, want the env value", cfg.PG.SSLRootCert)
	}
	u := cfg.PG.URL()
	if want := "sslrootcert=%2Fetc%2Fssl%2Fmanaged-ca.pem"; !strings.Contains(u, want) {
		t.Errorf("URL = %q, want it to contain %q", u, want)
	}

	u = PG{Host: "db", Port: "5432", Database: "malxchange", User: "api", Password: "x", Schema: "api", SSLMode: "verify-full"}.URL()
	if strings.Contains(u, "sslrootcert") {
		t.Errorf("URL = %q, want no sslrootcert when unset", u)
	}
}

// Issue #113: managed-Kafka knobs parse from the environment.
func TestLoadKafkaTLSFlags(t *testing.T) {
	t.Setenv("MAL_PG_PASSWORD", "pg-secret")
	t.Setenv("MAL_KAFKA_USER", "kafka-user")
	t.Setenv("MAL_KAFKA_PASSWORD", "kafka-secret")
	t.Setenv("MAL_KAFKA_SEEDS", "broker1.example.com:9093, broker2.example.com:9093")
	t.Setenv("MAL_KAFKA_TLS", "true")

	cfg, err := Load("api")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.Kafka.TLS || cfg.Kafka.TLSSkipVerify {
		t.Errorf("Kafka TLS flags = %+v, want TLS on, skip-verify off", cfg.Kafka)
	}
	if len(cfg.Kafka.Seeds) != 2 || cfg.Kafka.Seeds[1] != "broker2.example.com:9093" {
		t.Errorf("Kafka seeds = %v", cfg.Kafka.Seeds)
	}
}

// Issue #114: the pool cap is wired from the environment and defaulted
// so the fleet stays under Postgres' max_connections.
func TestLoadPoolMaxConns(t *testing.T) {
	t.Setenv("MAL_PG_PASSWORD", "pg-secret")
	t.Setenv("MAL_KAFKA_USER", "kafka-user")
	t.Setenv("MAL_KAFKA_PASSWORD", "kafka-secret")
	t.Setenv("MAL_PG_MAX_CONNS", "")

	cfg, err := Load("api")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.PG.MaxConns != 8 {
		t.Errorf("default MaxConns = %d, want 8", cfg.PG.MaxConns)
	}

	t.Setenv("MAL_PG_MAX_CONNS", "3")
	cfg, err = Load("api")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.PG.MaxConns != 3 {
		t.Errorf("MaxConns = %d, want 3", cfg.PG.MaxConns)
	}

	t.Setenv("MAL_PG_MAX_CONNS", "lots")
	if _, err := Load("api"); err == nil {
		t.Fatal("Load should reject a non-numeric MAL_PG_MAX_CONNS")
	}
}

// Issue #87: the shipped placeholder must never boot as a real secret.
func TestLoadRefusesPlaceholderSecrets(t *testing.T) {
	t.Setenv("MAL_KAFKA_USER", "kafka-user")
	t.Setenv("MAL_KAFKA_PASSWORD", "kafka-secret")
	t.Setenv("MAL_PG_PASSWORD", "replace-me")
	if _, err := Load("api"); err == nil {
		t.Fatal("Load should refuse the replace-me placeholder as PG password")
	}

	t.Setenv("MAL_PG_PASSWORD", "pg-secret")
	t.Setenv("MAL_KAFKA_PASSWORD", "replace-me")
	if _, err := Load("api"); err == nil {
		t.Fatal("Load should refuse the replace-me placeholder as Kafka password")
	}
}
