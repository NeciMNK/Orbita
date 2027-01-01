package api

// This file lets a logged-in admin turn the second factor of their own account on and off.
//
// Data flow: setup creates a secret that is only pending, enable proves with a code that the
// authenticator app has it and stores it in state.json, and disable removes it again. The
// secret leaves the panel once, in the answer to setup.
//
// Boundary: a secret from ORBITA_ADMIN_TOTP_SECRET belongs to the server. The panel enforces it
// but cannot remove it. Accounts from the environment get new IDs at each start, so stored secrets
// go by username.

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/NeciMNK/orbita/internal/auth"
)

const (
	totpIssuer = "Orbita"
	// totpSetupTTL limits how long an unconfirmed secret can be enabled.
	totpSetupTTL = 10 * time.Minute
)

// totpSource tells where the active second factor of an account comes from.
type totpSource string

const (
	totpSourceStore totpSource = "store" // enabled in the panel
	totpSourceEnv   totpSource = "env"   // ORBITA_ADMIN_TOTP_SECRET
	totpSourceNone  totpSource = "none"  // 2FA is off
)

var (
	errTOTPEnabled  = errors.New("two-factor authentication is already enabled")
	errTOTPDisabled = errors.New("two-factor authentication is not enabled")
	errTOTPFromEnv  = errors.New("two-factor authentication is set by ORBITA_ADMIN_TOTP_SECRET and can only be disabled on the server")
	errTOTPNoSetup  = errors.New("there is no pending setup or it has expired, start again")
	errTOTPCode     = errors.New("the code is wrong or was already used")
)

// pendingTOTP is a secret that its admin has not confirmed yet. It is never stored.
type pendingTOTP struct {
	secret    string
	expiresAt time.Time
}

// totpStatus is the TOTPStatus schema of api/openapi.yaml. It must never contain the secret:
// every admin session can read it.
type totpStatus struct {
	Enabled bool       `json:"enabled"`
	Source  totpSource `json:"source"`
	Issuer  string     `json:"issuer"`
	Account string     `json:"account"`
}

// ----- Store operations -----

// totpFor returns the secret that a login needs. The stored one wins, because the admin
// confirmed it later than the environment was written. It requires s.mu to be held.
func (s *MemoryStore) totpFor(a *admin) (string, totpSource) {
	if secret := s.totpSecrets[a.username]; secret != "" {
		return secret, totpSourceStore
	}
	if a.totpSecret != "" {
		return a.totpSecret, totpSourceEnv
	}
	return "", totpSourceNone
}

// findAdmin requires s.mu to be held.
func (s *MemoryStore) findAdmin(username string) (*admin, error) {
	for _, a := range s.admins {
		if a.username == username {
			return a, nil
		}
	}
	return nil, fmt.Errorf("admin %w", errNotFound)
}

// TOTPStatus describes the second factor of an admin without revealing it.
func (s *MemoryStore) TOTPStatus(username string) (totpStatus, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	a, err := s.findAdmin(username)
	if err != nil {
		return totpStatus{}, err
	}
	_, source := s.totpFor(a)
	return totpStatus{Enabled: source != totpSourceNone, Source: source, Issuer: totpIssuer, Account: username}, nil
}

// setupTOTP returns a new pending secret, which replaces an earlier one. It refuses while 2FA
// is on: otherwise a stolen session could swap the second factor without knowing it.
func (s *MemoryStore) setupTOTP(username string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.findAdmin(username)
	if err != nil {
		return "", err
	}
	if _, source := s.totpFor(a); source != totpSourceNone {
		return "", errTOTPEnabled
	}
	secret := auth.GenerateTOTPSecret()
	s.totpPending[username] = pendingTOTP{secret: secret, expiresAt: s.now().Add(totpSetupTTL)}
	return secret, nil
}

// enableTOTP turns the pending secret into the active one if the code matches it.
func (s *MemoryStore) enableTOTP(username, code string, actor Actor) error {
	s.mu.Lock()
	defer s.unlock()
	a, err := s.findAdmin(username)
	if err != nil {
		return err
	}
	if _, source := s.totpFor(a); source != totpSourceNone {
		return errTOTPEnabled
	}
	pending, ok := s.totpPending[username]
	if !ok || !s.now().Before(pending.expiresAt) {
		delete(s.totpPending, username)
		return errTOTPNoSetup
	}
	step, ok := auth.VerifyTOTP(pending.secret, code, s.now())
	// The code counts as used, so nobody who saw it can log in with it.
	if !ok || !a.consumeStep(step) {
		return errTOTPCode
	}
	delete(s.totpPending, username)
	s.totpSecrets[username] = pending.secret
	s.record("auth.totp.enable", "admin", a.id, actor, nil) // without the secret
	return nil
}

// checkTOTPDisable reports why the panel cannot turn off the second factor of an account.
func (s *MemoryStore) checkTOTPDisable(username string) error {
	status, err := s.TOTPStatus(username)
	switch {
	case err != nil:
		return err
	case status.Source == totpSourceEnv:
		return errTOTPFromEnv
	case status.Source == totpSourceNone:
		return errTOTPDisabled
	}
	return nil
}

// disableTOTP removes the stored secret. The caller has verified the admin.
func (s *MemoryStore) disableTOTP(username string, actor Actor) error {
	s.mu.Lock()
	defer s.unlock()
	a, err := s.findAdmin(username)
	if err != nil {
		return err
	}
	if s.totpSecrets[username] == "" {
		return errTOTPDisabled // a second request was faster
	}
	delete(s.totpSecrets, username)
	s.record("auth.totp.disable", "admin", a.id, actor, nil)
	return nil
}

// StoredTOTPSecret reads the secret that an admin enabled in the panel from the state file, or
// returns an empty string. It is meant for commands on the server that log in to the running
// panel; whoever can read the file has full access anyway.
func StoredTOTPSecret(dir, username string) string {
	data, err := os.ReadFile(filepath.Join(dir, stateFile))
	if err != nil {
		return ""
	}
	var doc struct {
		AdminTOTP map[string]string `json:"admin_totp"`
	}
	if json.Unmarshal(data, &doc) != nil {
		return ""
	}
	return doc.AdminTOTP[username]
}

// ----- Endpoints -----

// Each endpoint works on the account of the session only, so no role can change the second
// factor of somebody else.
func sessionUsername(r *http.Request) string {
	session, _ := auth.SessionFromContext(r.Context())
	return session.Username
}

// allowTOTPAttempt limits guesses per account, or writes an error and returns false. A stolen
// session could otherwise try all codes.
func (s *server) allowTOTPAttempt(w http.ResponseWriter, username string) bool {
	ok, retryAfter := s.totpAttempts.Allow("admin:" + username)
	if !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(retryAfter.Seconds()))))
		s.writeError(w, http.StatusTooManyRequests, "too many attempts, try again later")
	}
	return ok
}

// writeTOTPError never answers 401 for a wrong code: to clients that means a lost session.
func (s *server) writeTOTPError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errTOTPCode):
		s.writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, errTOTPEnabled), errors.Is(err, errTOTPDisabled), errors.Is(err, errTOTPFromEnv), errors.Is(err, errTOTPNoSetup):
		s.writeError(w, http.StatusConflict, err.Error())
	default:
		s.writeStoreError(w, err)
	}
}

func (s *server) writeTOTPStatus(w http.ResponseWriter, username string) {
	status, err := s.Store.TOTPStatus(username)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, status)
}

func (s *server) getTOTP(w http.ResponseWriter, r *http.Request) {
	s.writeTOTPStatus(w, sessionUsername(r))
}

func (s *server) setupTOTP(w http.ResponseWriter, r *http.Request) {
	username := sessionUsername(r)
	secret, err := s.Store.setupTOTP(username)
	if err != nil {
		s.writeTOTPError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]string{
		"secret": secret, "otpauth_uri": auth.TOTPURI(totpIssuer, username, secret),
	})
}

func (s *server) enableTOTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code string `json:"code"`
	}
	username := sessionUsername(r)
	if !s.readJSON(w, r, &req) || !s.allowTOTPAttempt(w, username) {
		return
	}
	if err := s.Store.enableTOTP(username, req.Code, s.actor(r)); err != nil {
		s.writeTOTPError(w, err)
		return
	}
	s.writeTOTPStatus(w, username)
}

// disableTOTP asks for a code or the password, so that an unattended browser is not enough.
func (s *server) disableTOTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code     string `json:"code"`
		Password string `json:"password"`
	}
	username := sessionUsername(r)
	if !s.readJSON(w, r, &req) || !s.allowTOTPAttempt(w, username) {
		return
	}
	if err := s.Store.checkTOTPDisable(username); err != nil {
		s.writeTOTPError(w, err)
		return
	}
	account, _ := s.Store.adminByUsername(username)
	if req.Code != "" {
		step, ok := auth.VerifyTOTP(account.totpSecret, req.Code, s.Store.now())
		if !ok || !s.Store.consumeTOTPStep(account.id, step) {
			s.writeTOTPError(w, errTOTPCode)
			return
		}
	} else if !auth.VerifyPassword(account.passwordHash, req.Password) {
		s.writeError(w, http.StatusBadRequest, "a valid code or the current password is required")
		return
	}
	if err := s.Store.disableTOTP(username, s.actor(r)); err != nil {
		s.writeTOTPError(w, err)
		return
	}
	// Answers with the real state: ORBITA_ADMIN_TOTP_SECRET may apply again now.
	s.writeTOTPStatus(w, username)
}
