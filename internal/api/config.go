// Package api is the member surface of the exchange: the public REST
// under /api/* Caddy proxies to, and later the member WebSocket and the
// market-data proxy (issue #24). This file is the operator-tunable
// environment, following the wallet WalletEnv pattern.
package api

import (
	"strconv"
	"sync"
	"time"

	"github.com/syaikhipin/malxchange/internal/auth"
	"github.com/syaikhipin/malxchange/internal/config"
)

// APIEnv carries every operator-tunable knob of the api service. Defaults
// are single-host-install friendly; everything reaches the operator
// through deploy/env.example (make lint fails on drift).
type APIEnv struct {
	SMTPHost                 string // empty = no outbound mail (codes are only observable through the capture mailer in tests)
	SMTPPort                 string
	SMTPUser                 string // optional; enables SMTP AUTH when set with SMTPPass
	SMTPPass                 string
	SMTPFrom                 string
	CodeTTL                  time.Duration // Verification code lifetime (ADR-0006: single-use, purpose-scoped, TTL'd)
	CodeCooldown             time.Duration // minimum spacing between two codes for the same purpose+target
	MaxCodeAttempts          int           // wrong entries tolerated before the code row is dead
	RegisterTicketTTL        time.Duration // registration handoff ticket lifetime after a verified code
	LockoutThreshold         int           // failed logins inside LockoutWindow before the email is locked
	LockoutWindow            time.Duration // failures older than this stop counting; the lock lifts with them
	RateLimitLoginPerHour    int           // requests per client IP per hour to POST /uc/login (audit issue #104)
	RateLimitRegisterPerHour int           // requests per client IP per hour to POST /uc/register
	RateLimitCodePerHour     int           // requests per client IP per hour to the code endpoints (register/forgot/phone)
	CodeDailyCap             int           // aggregate Verification codes one account/target may be issued per day
	SessionTTL               time.Duration // sliding expiry of a Session (ADR-0006: 7 days)
	WsBuffer                 int           // queued outbound WebSocket messages per socket; overflow closes the socket (ADR-0011)
}

// Rate-limit defaults (audit issue #104). The per-IP budgets are
// backstops — the per-email lockout stays the primary password-spray
// defence — sized so a busy shared IP (an office NAT, the e2e suites)
// never trips them in honest use, while a single source pumping login
// attempts or codes at many distinct targets hits the wall in minutes.
const (
	defaultRateLimitLoginPerHour    = 300
	defaultRateLimitRegisterPerHour = 100
	defaultRateLimitCodePerHour     = 30
	defaultCodeDailyCap             = 20
)

// The accessors resolve a hand-built env's zero (the IT harnesses
// construct APIEnv literals) to the documented default, matching
// LoadAPIEnv's fall-back-on-misconfiguration policy.

func (e *APIEnv) rateLimitLoginPerHour() int {
	if e.RateLimitLoginPerHour > 0 {
		return e.RateLimitLoginPerHour
	}
	return defaultRateLimitLoginPerHour
}

func (e *APIEnv) rateLimitRegisterPerHour() int {
	if e.RateLimitRegisterPerHour > 0 {
		return e.RateLimitRegisterPerHour
	}
	return defaultRateLimitRegisterPerHour
}

func (e *APIEnv) rateLimitCodePerHour() int {
	if e.RateLimitCodePerHour > 0 {
		return e.RateLimitCodePerHour
	}
	return defaultRateLimitCodePerHour
}

func (e *APIEnv) codeDailyCap() int {
	if e.CodeDailyCap > 0 {
		return e.CodeDailyCap
	}
	return defaultCodeDailyCap
}

var (
	envOnce sync.Once
	envVal  *APIEnv
)

// slidingSessions is the member session model (ADR-0006): a pure
// sliding window — every authenticated use re-extends expiry from now,
// no absolute cap. Employee sessions (ADR-0012) shape
// auth.SessionPolicy differently; api always slides.
func (e *APIEnv) slidingSessions() auth.SessionPolicy {
	return auth.SessionPolicy{Idle: e.SessionTTL}
}

// LoadAPIEnv reads the MAL_API_* environment once per process.
func LoadAPIEnv() *APIEnv {
	envOnce.Do(func() {
		envVal = &APIEnv{
			SMTPHost:                 config.EnvDefault("MAL_API_SMTP_HOST", ""),
			SMTPPort:                 config.EnvDefault("MAL_API_SMTP_PORT", "25"),
			SMTPUser:                 config.EnvDefault("MAL_API_SMTP_USER", ""),
			SMTPPass:                 config.EnvDefault("MAL_API_SMTP_PASS", ""),
			SMTPFrom:                 config.EnvDefault("MAL_API_SMTP_FROM", "malxchange@localhost"),
			CodeTTL:                  envDuration("MAL_API_CODE_TTL", 5*time.Minute),
			CodeCooldown:             envDuration("MAL_API_CODE_COOLDOWN", 30*time.Second),
			MaxCodeAttempts:          5,
			RegisterTicketTTL:        envDuration("MAL_API_REGISTER_TICKET_TTL", 15*time.Minute),
			LockoutThreshold:         5,
			LockoutWindow:            envDuration("MAL_API_LOCKOUT_WINDOW", 15*time.Minute),
			RateLimitLoginPerHour:    envInt("MAL_API_RL_LOGIN_PER_HOUR", defaultRateLimitLoginPerHour),
			RateLimitRegisterPerHour: envInt("MAL_API_RL_REGISTER_PER_HOUR", defaultRateLimitRegisterPerHour),
			RateLimitCodePerHour:     envInt("MAL_API_RL_CODE_PER_HOUR", defaultRateLimitCodePerHour),
			CodeDailyCap:             envInt("MAL_API_RL_CODE_DAILY_CAP", defaultCodeDailyCap),
			SessionTTL:               envDuration("MAL_API_SESSION_TTL", 7*24*time.Hour),
			WsBuffer:                 envInt("MAL_API_WS_BUFFER", 256),
		}
	})
	return envVal
}

// envDuration parses an env var as a duration, falling back to def on any
// miss or parse error (misconfiguration must not brick the boot; the
// default is the documented value).
func envDuration(key string, def time.Duration) time.Duration {
	v := config.EnvDefault(key, "")
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return def
	}
	return d
}

// envInt parses an env var as a positive integer, falling back to def
// (same misconfiguration policy as envDuration).
func envInt(key string, def int) int {
	v := config.EnvDefault(key, "")
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return def
	}
	return n
}
