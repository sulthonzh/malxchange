// Package config loads service configuration from the environment.
//
// Every service binary shares the same MAL_* environment contract:
//
//	MAL_HTTP_ADDR            listen address for health/readyz (default ":8080")
//	MAL_PG_HOST              Postgres host (default "postgres")
//	MAL_PG_PORT              Postgres port (default "5432")
//	MAL_PG_DATABASE          database name (default "malxchange")
//	MAL_PG_USER              role name (default: the service name)
//	MAL_PG_PASSWORD          required
//	MAL_PG_SCHEMA            owning schema (default: the service name)
//	MAL_PG_SSLMODE           libpq sslmode (default "disable" — the compose
//	                         network is private; split deployments pointing
//	                         at a managed Postgres set "require" or stricter,
//	                         audit issue #113)
//	MAL_PG_SSLROOTCERT       CA bundle path for sslmode=verify-ca /
//	                         verify-full against a private-CA managed
//	                         Postgres (empty = system roots, audit
//	                         issue #148)
//	MAL_PG_MAX_CONNS         pool size cap per service (default 8, audit
//	                         issue #114)
//	MAL_KAFKA_SEEDS          comma-separated brokers (default "redpanda:9092")
//	MAL_KAFKA_USER           required
//	MAL_KAFKA_PASSWORD       required
//	MAL_KAFKA_TLS            "true" dials brokers over TLS (managed Kafka,
//	                         audit issue #113; default off)
//	MAL_KAFKA_TLS_SKIP_VERIFY  "true" skips broker certificate verification
//	                         (private-CA managed brokers only; default off)
//
// The installer (install/install.sh) generates .env values for all of these.
package config

import (
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// Services is the fixed list of v1 services (context map, wayfinder #4).
var Services = []string{"api", "exchange", "market", "wallet", "admin"}

// Config is the resolved configuration for one service instance.
type Config struct {
	Service  string
	HTTPAddr string
	PG       PG
	Kafka    Kafka
}

// PG is the per-service Postgres connection: one role, one schema (ADR-0001).
type PG struct {
	Host     string
	Port     string
	Database string
	User     string
	Password string
	Schema   string
	SSLMode  string
	// SSLRootCert is the CA bundle path libpq verifies the server
	// against under verify-ca/verify-full; empty keeps the system
	// roots (public-CA managed Postgres). Inexpressible before issue
	// #148 — verify-full against a private CA could not be wired.
	SSLRootCert string
	MaxConns    int32
}

// pgSSLModes is the libpq sslmode vocabulary; anything else is a typo
// that must fail at boot, not silently fall back to plaintext.
var pgSSLModes = map[string]bool{
	"disable": true, "allow": true, "prefer": true,
	"require": true, "verify-ca": true, "verify-full": true,
}

// URL returns the Postgres connection string: no TLS inside the compose
// network (MAL_PG_SSLMODE=disable default), TLS when a split deployment
// points at a managed Postgres (issue #113); search_path is pinned to
// the owning schema so that migrations and queries land in the service's
// schema without cross-service access.
func (p PG) URL() string {
	sslMode := p.SSLMode
	if sslMode == "" {
		sslMode = "disable"
	}
	u := url.URL{
		Scheme: "postgres",
		User:   url.UserPassword(p.User, p.Password),
		Host:   p.Host + ":" + p.Port,
		Path:   "/" + p.Database,
	}
	// search_path is passed as a startup parameter; schemas are [a-z_]+ so
	// QueryEscape is stable.
	q := u.Query()
	q.Set("sslmode", sslMode)
	if p.SSLRootCert != "" {
		q.Set("sslrootcert", p.SSLRootCert)
	}
	q.Set("search_path", p.Schema)
	u.RawQuery = q.Encode()
	return u.String()
}

// Kafka is the Redpanda (Kafka API) client configuration (ADR-0002/0004).
// TLS is off for the in-compose broker and on for managed Kafka in a
// split deployment (issue #113).
type Kafka struct {
	Seeds         []string
	User          string
	Password      string
	TLS           bool
	TLSSkipVerify bool
}

// Load reads the environment for the named service and validates it.
func Load(service string) (Config, error) {
	if !isValidService(service) {
		return Config{}, fmt.Errorf("config: unknown service %q", service)
	}
	cfg := Config{
		Service:  service,
		HTTPAddr: envDefault("MAL_HTTP_ADDR", ":8080"),
		PG: PG{
			Host:        envDefault("MAL_PG_HOST", "postgres"),
			Port:        envDefault("MAL_PG_PORT", "5432"),
			Database:    envDefault("MAL_PG_DATABASE", "malxchange"),
			User:        envDefault("MAL_PG_USER", service),
			Password:    os.Getenv("MAL_PG_PASSWORD"),
			Schema:      envDefault("MAL_PG_SCHEMA", service),
			SSLMode:     envDefault("MAL_PG_SSLMODE", "disable"),
			SSLRootCert: envDefault("MAL_PG_SSLROOTCERT", ""),
		},
		Kafka: Kafka{
			Seeds:         splitSeeds(envDefault("MAL_KAFKA_SEEDS", "redpanda:9092")),
			TLS:           envBool("MAL_KAFKA_TLS"),
			TLSSkipVerify: envBool("MAL_KAFKA_TLS_SKIP_VERIFY"),
			User:          os.Getenv("MAL_KAFKA_USER"),
			Password:      os.Getenv("MAL_KAFKA_PASSWORD"),
		},
	}
	maxConns, err := envInt32("MAL_PG_MAX_CONNS", 8)
	if err != nil {
		return cfg, err
	}
	cfg.PG.MaxConns = maxConns
	if !pgSSLModes[cfg.PG.SSLMode] {
		return cfg, fmt.Errorf("config: MAL_PG_SSLMODE %q is not a libpq sslmode (disable|allow|prefer|require|verify-ca|verify-full)", cfg.PG.SSLMode)
	}
	if cfg.PG.Password == "" {
		return cfg, fmt.Errorf("config: MAL_PG_PASSWORD is required")
	}
	if cfg.Kafka.User == "" || cfg.Kafka.Password == "" {
		return cfg, fmt.Errorf("config: MAL_KAFKA_USER and MAL_KAFKA_PASSWORD are required")
	}
	// Placeholder refusal (audit issue #87): deploy/env.example ships the
	// literal "replace-me" for every secret, and the README manual path
	// copies it verbatim — a stack booted on those values runs production
	// on publicly known credentials. Refuse to boot on them anywhere a
	// real secret is expected. (Compose defaults each secret to the
	// sentinel when deploy/.env is absent — PR #142 replaced the
	// ${VAR:?…} hard guards — so this refusal is also the fail-fast
	// for go run / split deployments that bypass compose.)
	for key, val := range map[string]string{
		"MAL_PG_PASSWORD":    cfg.PG.Password,
		"MAL_KAFKA_USER":     cfg.Kafka.User,
		"MAL_KAFKA_PASSWORD": cfg.Kafka.Password,
	} {
		if isPlaceholder(val) {
			return cfg, fmt.Errorf("config: %s still holds the placeholder %q from deploy/env.example — generate a real secret (install/install.sh does this for you)", key, placeholderSecret)
		}
	}
	// Schema is interpolated into DDL; keep it to a safe identifier shape.
	if !isIdentifier(cfg.PG.Schema) {
		return cfg, fmt.Errorf("config: MAL_PG_SCHEMA %q is not a valid schema name", cfg.PG.Schema)
	}
	if !isIdentifier(cfg.PG.User) {
		return cfg, fmt.Errorf("config: MAL_PG_USER %q is not a valid role name", cfg.PG.User)
	}
	return cfg, nil
}

func envDefault(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// EnvDefault returns the env var's value, or def when unset/empty.
// Exported so service packages with their own MAL_* sections reuse one
// helper instead of re-declaring it.
func EnvDefault(key, def string) string { return envDefault(key, def) }

// envBool reads a boolean env var: "true"/"1" are true, anything else
// (including unset) is false.
func envBool(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "true", "1":
		return true
	}
	return false
}

// envInt32 reads a positive int32 env var, or def when unset/empty.
func envInt32(key string, def int32) (int32, error) {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def, nil
	}
	n, err := strconv.ParseInt(v, 10, 32)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("config: %s %q is not a positive integer", key, v)
	}
	return int32(n), nil
}

func splitSeeds(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

func isValidService(s string) bool {
	for _, svc := range Services {
		if svc == s {
			return true
		}
	}
	return false
}

// placeholderSecret is the literal deploy/env.example ships for every
// secret value; see the refusal in Load (issue #87).
const placeholderSecret = "replace-me"

// isPlaceholder reports whether v is a known placeholder secret.
func isPlaceholder(v string) bool {
	return strings.EqualFold(strings.TrimSpace(v), placeholderSecret)
}

// isIdentifier accepts [a-z_][a-z0-9_]* — the shape of our schema/role names.
func isIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r == '_':
		case r >= '0' && r <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}
