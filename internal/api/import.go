package api

// This file implements the user import endpoints and connects the store to
// internal/importer.

import (
	"crypto/sha256"
	"errors"
	"net/http"
	"strings"

	"github.com/NeciMNK/orbita/internal/importer"
)

// maxImportBytes is enough for about 50,000 users. Only owners can send that much.
const maxImportBytes = 32 << 20

// importUsers returns the handler for one mode. Both answer 200 with a report, even if
// some users could not be imported.
func (s *server) importUsers(mode importer.Mode) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.requireJSON(w, r) {
			return
		}
		bundle, err := importer.Decode(http.MaxBytesReader(w, r.Body, maxImportBytes))
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			s.writeError(w, http.StatusRequestEntityTooLarge, "request body is too large")
			return
		}
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		report, err := s.Store.ImportUsers(bundle, mode, s.actor(r))
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		s.writeJSON(w, http.StatusOK, report)
	}
}

// ImportUsers runs an import or a dry run. The store stays locked throughout, so nobody
// can take an identifier between the check and the insertion.
func (s *MemoryStore) ImportUsers(b importer.Bundle, mode importer.Mode, actor Actor) (importer.Report, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	report, err := importer.Run(newImportTarget(s), b, mode)
	if err == nil && mode == importer.ModeApply {
		s.changed("user.import", "user", "", actor, map[string]any{
			"total": report.Total, "created": report.Created, "existing": report.Existing,
			"conflicts": report.Conflicts, "invalid": report.Invalid, "parity_ok": report.ParityOK})
	}
	return report, err
}

// importTarget is the view of the locked store for one import. It indexes the users,
// because searching the list for every imported user would be quadratic.
type importTarget struct {
	s          *MemoryStore
	byName     map[string]*User
	byUUID     map[string]*User // keys in lower case
	byTelegram map[int64]*User
}

var _ importer.Target = (*importTarget)(nil)

// newImportTarget requires s.mu to be held for writing as long as the target is used.
func newImportTarget(s *MemoryStore) *importTarget {
	t := &importTarget{s: s, byName: map[string]*User{}, byUUID: map[string]*User{}, byTelegram: map[int64]*User{}}
	for _, u := range s.users {
		t.index(u)
	}
	return t
}

func (t *importTarget) index(u *User) {
	t.byName[u.Username] = u
	t.byUUID[strings.ToLower(u.VLESSUUID)] = u
	if u.TelegramID != 0 {
		t.byTelegram[u.TelegramID] = u
	}
}

// Find implements importer.Target.
func (t *importTarget) Find(u importer.User) []importer.User {
	var out []importer.User
	for _, match := range []*User{
		t.byName[u.Username], t.byUUID[strings.ToLower(u.VLESSUUID)],
		t.s.byToken[sha256.Sum256([]byte(u.SubToken))], t.byTelegram[u.TelegramID],
	} {
		if match != nil {
			out = append(out, exported(match))
		}
	}
	return out
}

// Preview implements importer.Target.
func (t *importTarget) Preview(u importer.User) importer.User { return exported(imported(u)) }

// Insert implements importer.Target.
func (t *importTarget) Insert(in importer.User) {
	u := imported(in)
	t.s.insertUser(u)
	t.index(u)
	// These states are old news. Without this, importing thousands of expired users
	// would send as many webhooks.
	t.s.announced[u.ID] = t.s.lifecycle(u)
	if u.IsFreePlan && u.TelegramID != 0 {
		_ = t.s.freePlans.Claim(u.TelegramID) // fails only if it was used here already
	}
}

// Lookup implements importer.Target with the index of the subscription server; see
// SubscriptionSource.Subscription.
func (t *importTarget) Lookup(subToken string) (importer.User, bool) {
	u := t.s.byToken[sha256.Sum256([]byte(subToken))]
	if u == nil {
		return importer.User{}, false
	}
	return exported(u), true
}

// imported builds the stored form of a user. UUID and token are taken over verbatim;
// only the internal ID is new.
func imported(in importer.User) *User {
	u := &User{
		ID: newUUID(), Username: in.Username, VLESSUUID: in.VLESSUUID, SubToken: in.SubToken,
		Status: UserStatus(in.Status), TrafficLimitBytes: in.TrafficLimitBytes, TrafficUsedBytes: in.TrafficUsedBytes,
		IsFreePlan: in.FreePlan, IsTrusted: in.Trusted, IsFriend: in.Friend, IsNonPaying: in.NonPaying,
		GraceDays: in.GraceDays, TelegramID: in.TelegramID,
	}
	if in.ExpireAt != nil {
		expireAt := in.ExpireAt.UTC()
		u.ExpireAt = &expireAt
	}
	return u
}

// exported is the inverse of imported.
func exported(u *User) importer.User {
	return importer.User{
		Username: u.Username, VLESSUUID: u.VLESSUUID, SubToken: u.SubToken, Status: string(u.Status), ExpireAt: u.ExpireAt,
		TrafficLimitBytes: u.TrafficLimitBytes, TrafficUsedBytes: u.TrafficUsedBytes,
		FreePlan: u.IsFreePlan, Trusted: u.IsTrusted, Friend: u.IsFriend, NonPaying: u.IsNonPaying,
		GraceDays: u.GraceDays, TelegramID: u.TelegramID,
	}
}
