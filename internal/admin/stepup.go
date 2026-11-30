// Step-up (ADR-0012): the fresh-TOTP-at-action-time challenge for
// fund- and credential-moving actions. Password re-auth is NEVER
// Step-up — a session thief already has the password — so this helper
// reads only the request's code field and never any password field.
// It is the seam every later surface calls: manual balance adjust,
// member TOTP reset, withdrawal approval, hot→cold transfer,
// broadcast/sweep retry, and Code channel credential saves (#58-#63);
// employee create and employee password/TOTP resets (#54) are the
// first callers.
package admin

import (
	"context"
	"net/http"
	"time"

	"github.com/syaikhipin/malxchange/internal/auth"
)

const (
	errStepUpRequired = "A fresh authenticator code is required for this action."
	errStepUpInvalid  = "That code is not valid. Check your authenticator app and try again."
)

// consumeTOTPStep advances the consumption marker strictly: false
// means a step that is not newer than any already used — the same step
// replayed inside its window, an older step after the window moved on,
// or the storage failed; all refuse the action (fail closed). This is
// the strict one-time consumption audit issue #103 specifies: reject
// steps <= stored. A second action inside the same 30-second step must
// wait for the next step's code.
func (s *Server) consumeTOTPStep(ctx context.Context, employeeID string, step uint64) bool {
	if s.pool == nil { // no storage to record the claim in: refuse (fail closed)
		return false
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE employees SET last_used_step = $2 WHERE id = $1 AND last_used_step < $2`,
		employeeID, int64(step))
	if err != nil {
		s.log.Error("admin: consume authenticator step", "err", err)
		return false
	}
	return tag.RowsAffected() == 1
}

// requireStepUp verifies a fresh authenticator code against the
// CALLER's bound TOTP secret at action time and answers the refusal
// itself. Callers hand it the code field of their own request body.
func (s *Server) requireStepUp(w http.ResponseWriter, r *http.Request, code string) bool {
	emp, _ := employeeFrom(r.Context())
	if code == "" {
		WriteError(w, http.StatusUnauthorized, errStepUpRequired)
		return false
	}
	if emp.TOTPSecret == "" {
		WriteError(w, http.StatusUnauthorized, errStepUpInvalid)
		return false
	}
	step, ok := auth.VerifyTOTPStep(emp.TOTPSecret, code, time.Now())
	if !ok || !s.consumeTOTPStep(r.Context(), emp.ID, step) {
		WriteError(w, http.StatusUnauthorized, errStepUpInvalid)
		return false
	}
	return true
}
