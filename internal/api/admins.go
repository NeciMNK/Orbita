package api

// This file stores admin accounts. Password hashes and TOTP secrets stay inside
// the package: no exported type or JSON response contains them.

import (
	"errors"
	"fmt"
	"slices"

	"github.com/NeciMNK/orbita/internal/auth"
)

// admin is a row of the admins table (spec/data-model.md). It is immutable
// after creation except for lastTOTPStep.
type admin struct {
	id           string
	username     string
	passwordHash string
	role         auth.Role
	totpSecret   string // from the environment; empty means none, see MemoryStore.totpFor

	// lastTOTPStep is the time step of the last accepted code, guarded by
	// MemoryStore.mu. See consumeTOTPStep.
	lastTOTPStep int64
}

// AddAdmin creates an admin account and returns its ID. An empty totpSecret
// disables the second factor.
func (s *MemoryStore) AddAdmin(username, password string, role auth.Role, totpSecret string) (string, error) {
	if !validName(username, maxUsernameLength) {
		return "", errors.New("invalid admin username")
	}
	if !role.Valid() {
		return "", fmt.Errorf("unknown role %q", role)
	}
	if totpSecret != "" {
		// Fail now: with an unusable secret nobody could ever log in.
		if err := auth.ValidateTOTPSecret(totpSecret); err != nil {
			return "", err
		}
	}
	// Hashing is slow on purpose, so do it before taking the lock.
	hash, err := auth.HashPassword(password)
	if err != nil {
		return "", err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if slices.ContainsFunc(s.admins, func(a *admin) bool { return a.username == username }) {
		return "", fmt.Errorf("admin %w", errConflict)
	}
	a := &admin{id: newUUID(), username: username, passwordHash: hash, role: role, totpSecret: totpSecret}
	s.admins = append(s.admins, a)
	return a.id, nil
}

// adminByUsername returns a copy of the account. Its totpSecret is the one that a login needs,
// whether it comes from the panel or from the environment.
func (s *MemoryStore) adminByUsername(username string) (admin, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	a, err := s.findAdmin(username)
	if err != nil {
		return admin{}, false
	}
	account := *a
	account.totpSecret, _ = s.totpFor(a)
	return account, true
}

// consumeTOTPStep marks a time step as used and reports whether it was newer
// than all steps used before. Check and update share one lock, so of two
// simultaneous logins with the same intercepted code only one succeeds.
func (s *MemoryStore) consumeTOTPStep(adminID string, step int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.admins {
		if a.id == adminID {
			return a.consumeStep(step)
		}
	}
	return false
}

// consumeStep requires MemoryStore.mu to be held for writing.
func (a *admin) consumeStep(step int64) bool {
	if step <= a.lastTOTPStep {
		return false
	}
	a.lastTOTPStep = step
	return true
}

// recordAuth writes an audit entry for a login or logout of an admin account. It is stored
// a moment later, because failed logins need no account.
func (s *MemoryStore) recordAuth(action, adminID string, actor Actor) {
	s.mu.Lock()
	defer s.unlockDeferred()
	s.record(action, "admin", adminID, actor, nil)
}
