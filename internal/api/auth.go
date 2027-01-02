package api

// This file implements login, logout, the current session and the audit log.
// The security primitives live in internal/auth.

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NeciMNK/orbita/internal/auth"
)

const (
	sessionTTL = 12 * time.Hour

	// Five attempts at once, then five per minute, per client IP. Enough for
	// typing mistakes, far too few to guess a password or TOTP code.
	loginBurst  = 5
	loginRefill = 12 * time.Second

	defaultAuditLimit = 100
	maxAuditLimit     = 500
)

// dummyHash is verified when the username is unknown, see login.
var dummyHash = sync.OnceValue(func() string {
	hash, err := auth.HashPassword("no account has this password")
	if err != nil {
		panic(err) // impossible: the password is a long enough constant
	}
	return hash
})

// sessionInfo is the Session schema of api/openapi.yaml.
type sessionInfo struct {
	ID        string    `json:"id"`
	Username  string    `json:"username"`
	Role      auth.Role `json:"role"`
	ExpiresAt time.Time `json:"expires_at"`
	// AllowedNodeIDs limits the admin to these nodes; empty means no limit.
	AllowedNodeIDs []string `json:"allowed_node_ids"`
}

func newSessionInfo(session auth.Session) sessionInfo {
	return sessionInfo{
		session.AdminID, session.Username, session.Role, session.ExpiresAt.UTC(), append([]string{}, session.AllowedNodeIDs...),
	}
}

// actor describes the caller for the audit log.
func (s *server) actor(r *http.Request) Actor {
	session, _ := auth.SessionFromContext(r.Context())
	return Actor{AdminID: session.AdminID, Username: session.Username, IP: s.clientIP(r)}
}

// login needs no CSRF token because there is no session yet. readJSON requires a
// JSON content type, which other sites cannot send without a CORS preflight.
func (s *server) login(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		TOTPCode string `json:"totp_code"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	ip := s.clientIP(r)
	// Limit before hashing: PBKDF2 is expensive and would otherwise let a single
	// client exhaust the CPU.
	if ok, retryAfter := s.logins.Allow(ip); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(retryAfter.Seconds()))))
		s.writeError(w, http.StatusTooManyRequests, "too many login attempts, try again later")
		return
	}

	account, known := s.Store.adminByUsername(req.Username)
	ok, totpRequired := s.checkCredentials(account, known, req.Password, req.TOTPCode)
	if !ok {
		// The submitted name is logged only if it exists, because people sometimes
		// type their password into the username field.
		s.Store.recordAuth("auth.login_failed", account.id, Actor{Username: account.username, IP: ip})
		if totpRequired {
			// Only reached after password verification succeeds, so unknown usernames
			// and wrong passwords still receive the same generic response below.
			s.writeJSON(w, http.StatusUnauthorized, map[string]any{
				"error":         "two-factor code required",
				"totp_required": true,
			})
			return
		}
		// One message for all causes, so that a guesser learns neither valid names
		// nor why the login failed.
		s.writeError(w, http.StatusUnauthorized, "invalid username, password or two-factor code")
		return
	}

	// Drop the session this browser may still have; its cookie is overwritten.
	s.sessions.Delete(s.cookies.Token(r))
	token, session := s.sessions.Create(account.id, account.username, account.role, account.allowedNodeIDs...)
	// The password check takes a while. If an owner changed or removed the account meanwhile, the
	// sessions were ended before this one existed, so it has to go as well.
	if !s.Store.sameLogin(account) {
		s.sessions.Delete(token)
		s.writeError(w, http.StatusUnauthorized, "invalid username, password or two-factor code")
		return
	}
	s.Store.recordAuth("auth.login", account.id, Actor{AdminID: account.id, Username: account.username, IP: ip})
	s.cookies.Set(w, token, session)
	s.writeJSON(w, http.StatusOK, newSessionInfo(session))
}

// checkCredentials verifies the password and, if enabled, the second factor.
// It reports totpRequired=true only after the password has passed and code is empty.
func (s *server) checkCredentials(account admin, known bool, password, code string) (ok bool, totpRequired bool) {
	hash := account.passwordHash
	if !known {
		// Do the same work for unknown names, or the response time would reveal
		// which accounts exist.
		hash = dummyHash()
	}
	// A disabled account is refused only here, for the same reason.
	if !auth.VerifyPassword(hash, password) || !known || account.disabled {
		return false, false
	}
	if account.totpSecret == "" {
		return true, false
	}
	if strings.TrimSpace(code) == "" {
		return false, true
	}
	step, valid := auth.VerifyTOTP(account.totpSecret, code, s.Store.now())
	// Consume the step last, so that a wrong password cannot burn a valid code.
	return valid && s.Store.consumeTOTPStep(account.id, step), false
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	// End the session on the server too: clearing the cookie alone would leave a
	// stolen copy usable.
	s.sessions.Delete(s.cookies.Token(r))
	s.cookies.Clear(w)
	actor := s.actor(r)
	s.Store.recordAuth("auth.logout", actor.AdminID, actor)
	s.writeJSON(w, http.StatusOK, map[string]string{"status": "logged_out"})
}

func (s *server) getMe(w http.ResponseWriter, r *http.Request) {
	session, _ := auth.SessionFromContext(r.Context())
	s.writeJSON(w, http.StatusOK, newSessionInfo(session))
}

func (s *server) listAuditLogs(w http.ResponseWriter, r *http.Request) {
	limit := defaultAuditLimit
	if text := r.URL.Query().Get("limit"); text != "" {
		n, err := strconv.Atoi(text)
		if err != nil || n < 1 || n > maxAuditLimit {
			s.writeError(w, http.StatusBadRequest, fmt.Sprintf("limit must be between 1 and %d", maxAuditLimit))
			return
		}
		limit = n
	}
	s.writeJSON(w, http.StatusOK, s.Store.RecentAudit(limit))
}
