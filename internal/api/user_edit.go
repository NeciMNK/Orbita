package api

// This file implements editing and deleting users.
//
// A change applies as a whole: everything is checked under the lock of the store before the first
// field is written. The handlers then reconcile the nodes, so that a disabled or deleted user and
// a replaced UUID do not work until the next tick.

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/NeciMNK/orbita/internal/alerts"
	"github.com/NeciMNK/orbita/internal/homenet"
	"github.com/NeciMNK/orbita/internal/routing"
)

const (
	maxCommentLength      = 500
	maxConnectionLimit    = 10_000
	maxExternalLinks      = 50
	maxExternalLinkLength = 4096
	maxExternalSubURLs    = 10
)

// errInvalidUser is wrapped by errors about the content of a change.
var errInvalidUser = errors.New("invalid user")

// externalLinkPattern lists the schemes of proxy links that clients import. Others, such as web
// links, would make some clients refuse the whole list.
var externalLinkPattern = regexp.MustCompile(`^(vless|vmess|trojan|ss|ssr|socks|hysteria|hysteria2|hy2|tuic|wireguard|anytls)://[!-~]+$`)

// UserEdit is a change of a user. Nil fields stay as they are.
type UserEdit struct {
	Username          *string
	Status            *UserStatus // StatusActive or StatusDisabled
	SetExpireAt       bool
	ExpireAt          *time.Time // used if SetExpireAt; nil means never
	TrafficLimitBytes *int64
	ResetTraffic      bool
	Comment           *string
	IPLimit           *int
	HWIDLimit         *int
	IsFreePlan        *bool
	IsTrusted         *bool
	IsFriend          *bool
	IsNonPaying       *bool
	GraceDays         *int
	TelegramID        *int64 // 0 removes the link
	SquadIDs          *[]string
	BoundHostIDs      *[]string
	ExternalLinks     *[]string
	ExternalSubURLs   *[]string

	RegenerateSubToken bool
	RegenerateUUID     bool
}

// check validates everything that does not depend on other resources.
func (e UserEdit) check() error {
	between := func(v *int, limit int) bool { return v == nil || *v >= 0 && *v <= limit }
	problem := ""
	switch {
	case e.Username != nil && !validName(*e.Username, maxUsernameLength):
		problem = fmt.Sprintf("username must be 1-%d printable characters without surrounding spaces, < or >", maxUsernameLength)
	case e.Status != nil && *e.Status != StatusActive && *e.Status != StatusDisabled:
		problem = "status must be active or disabled"
	case e.SetExpireAt && e.ExpireAt != nil && (e.ExpireAt.Before(time.Unix(0, 0)) || e.ExpireAt.After(maxExpiry)):
		// Beyond year 9999, the time could not be written to the state file any more.
		problem = "expire_at must be between 1970 and 9999"
	case e.TrafficLimitBytes != nil && *e.TrafficLimitBytes < 0:
		problem = "traffic_limit_bytes must not be negative"
	case e.Comment != nil && (!utf8.ValidString(*e.Comment) || utf8.RuneCountInString(*e.Comment) > maxCommentLength ||
		strings.ContainsFunc(*e.Comment, func(r rune) bool { return r != '\n' && !unicode.IsPrint(r) })):
		problem = fmt.Sprintf("comment must be at most %d printable characters", maxCommentLength)
	case !between(e.IPLimit, maxConnectionLimit) || !between(e.HWIDLimit, maxConnectionLimit):
		problem = fmt.Sprintf("ip_limit and hwid_limit must be between 0 and %d", maxConnectionLimit)
	case !between(e.GraceDays, maxDays):
		problem = fmt.Sprintf("grace_days must be between 0 and %d", maxDays)
	case e.TelegramID != nil && *e.TelegramID < 0:
		problem = "telegram_id must not be negative"
	case e.ExternalLinks != nil && (len(*e.ExternalLinks) > maxExternalLinks || slices.ContainsFunc(*e.ExternalLinks, func(link string) bool {
		return len(link) > maxExternalLinkLength || !externalLinkPattern.MatchString(link)
	})):
		problem = fmt.Sprintf("external_links may contain at most %d proxy links such as vless://", maxExternalLinks)
	case e.ExternalSubURLs != nil && (len(*e.ExternalSubURLs) > maxExternalSubURLs ||
		slices.ContainsFunc(*e.ExternalSubURLs, func(link string) bool { return link == "" || !validLink(link) })):
		problem = fmt.Sprintf("external_sub_urls may contain at most %d https:// URLs", maxExternalSubURLs)
	}
	if problem != "" {
		return fmt.Errorf("%w: %s", errInvalidUser, problem)
	}
	return nil
}

// set writes an optional value and notes the name of the field for the audit log.
func set[T any](field *T, value *T, name string, changed *[]string) {
	if value != nil {
		*field = *value
		*changed = append(*changed, name)
	}
}

// UpdateUser applies a change to a user.
func (s *MemoryStore) UpdateUser(id string, e UserEdit, actor Actor) (UserInfo, error) {
	if err := e.check(); err != nil {
		return UserInfo{}, err
	}
	s.mu.Lock()
	defer s.unlock()
	u := s.find(id)
	if u == nil {
		return UserInfo{}, fmt.Errorf("user %w", errNotFound)
	}
	for _, other := range s.users {
		switch {
		case other == u:
		case e.Username != nil && other.Username == *e.Username:
			return UserInfo{}, fmt.Errorf("username %w", errConflict)
		case e.TelegramID != nil && *e.TelegramID != 0 && other.TelegramID == *e.TelegramID:
			// The bot finds accounts by this ID, so two would show one person the link of another.
			return UserInfo{}, fmt.Errorf("a user with this telegram_id %w", errConflict)
		}
	}
	if e.SquadIDs != nil {
		for _, squadID := range *e.SquadIDs {
			if s.squadIndex(squadID) < 0 {
				return UserInfo{}, fmt.Errorf("%w: squad_ids contains an unknown squad", errInvalidReference)
			}
		}
	}
	if e.BoundHostIDs != nil {
		if err := s.checkBoundHosts(*e.BoundHostIDs, u.BoundHostIDs); err != nil {
			return UserInfo{}, err
		}
	}

	// From here on, nothing can fail.
	changed := []string{} // never null in JSON
	set(&u.Username, e.Username, "username", &changed)
	set(&u.Status, e.Status, "status", &changed)
	set(&u.TrafficLimitBytes, e.TrafficLimitBytes, "traffic_limit_bytes", &changed)
	set(&u.Comment, e.Comment, "comment", &changed)
	set(&u.IPLimit, e.IPLimit, "ip_limit", &changed)
	set(&u.HWIDLimit, e.HWIDLimit, "hwid_limit", &changed)
	set(&u.IsFreePlan, e.IsFreePlan, "is_free_plan", &changed)
	set(&u.IsTrusted, e.IsTrusted, "is_trusted", &changed)
	set(&u.IsFriend, e.IsFriend, "is_friend", &changed)
	set(&u.IsNonPaying, e.IsNonPaying, "is_non_paying", &changed)
	set(&u.GraceDays, e.GraceDays, "grace_days", &changed)
	set(&u.TelegramID, e.TelegramID, "telegram_id", &changed)
	for _, list := range []struct {
		field *[]string
		value *[]string
		name  string
	}{
		{&u.BoundHostIDs, e.BoundHostIDs, "bound_host_ids"}, {&u.ExternalLinks, e.ExternalLinks, "external_links"},
		{&u.ExternalSubURLs, e.ExternalSubURLs, "external_sub_urls"},
	} {
		if list.value != nil {
			*list.field = uniqueStrings(*list.value)
			changed = append(changed, list.name)
		}
	}
	if e.SetExpireAt {
		u.ExpireAt = nil
		if e.ExpireAt != nil {
			expireAt := e.ExpireAt.UTC()
			u.ExpireAt = &expireAt
		}
		// An import may have stored the state "expired". It must follow the new term like in extend;
		// the opposite direction is derived, see snapshot.
		if u.Status == StatusExpired && !s.termOver(u) {
			u.Status = StatusActive
		}
		changed = append(changed, "expire_at")
	}
	if !u.IsFreePlan {
		u.SpeedTierID, u.SpeedTierFromFreePlan = s.paidTier(u), false
		delete(s.downgraded, u.ID) // an admin ended the free plan, so there is nothing to restore
	}
	if e.ResetTraffic {
		s.archiveTraffic(u, s.period()) // the history keeps what was used
		changed = append(changed, "traffic_used_bytes")
	}
	if e.SquadIDs != nil {
		s.setSquads(u.ID, func(squad *Squad) bool { return slices.Contains(*e.SquadIDs, squad.ID) })
		changed = append(changed, "squad_ids")
	}
	if e.RegenerateSubToken {
		delete(s.byToken, sha256.Sum256([]byte(u.SubToken))) // the old link ends at once
		u.SubToken = newSubToken()
		s.byToken[sha256.Sum256([]byte(u.SubToken))] = u
		changed = append(changed, "sub_token")
	}
	if e.RegenerateUUID {
		u.VLESSUUID = newUUID()
		changed = append(changed, "vless_uuid")
	}
	// Names of fields only: token, UUID and external links are credentials. It raises the data
	// version, because the subscription cache knows neither UUIDs nor hosts of a user.
	s.changed("user.update", "user", u.ID, actor, map[string]any{"username": u.Username, "fields": changed})
	return s.userInfo(s.snapshot(u)), nil
}

// DeleteUser removes a user with everything that refers to them. Bookings in the ledger stay, as
// the income was real, and so does the claim of the free plan: deleting an account must not be a
// way to get another one.
func (s *MemoryStore) DeleteUser(id string, actor Actor) error {
	s.mu.Lock()
	defer s.unlock()
	i := slices.IndexFunc(s.users, func(u *User) bool { return u.ID == id })
	if i < 0 {
		return fmt.Errorf("user %w", errNotFound)
	}
	u := s.users[i]
	s.users = slices.Delete(s.users, i, i+1)
	delete(s.byToken, sha256.Sum256([]byte(u.SubToken)))
	s.setSquads(id, func(*Squad) bool { return false })
	s.fixedExits = slices.DeleteFunc(s.fixedExits, func(f routing.FixedExit) bool { return f.UserID == id })
	s.accessRules = slices.DeleteFunc(s.accessRules, func(r homenet.AccessRule) bool {
		return r.PrincipalType == homenet.PrincipalUser && r.PrincipalID == id
	})
	delete(s.pinSwitches, id)
	delete(s.downgraded, id)
	delete(s.announced, id)
	delete(s.telegramLangs, u.TelegramID)
	s.dropPending(func(p PendingPayment) bool {
		return p.UserID == id || p.TelegramID != 0 && p.TelegramID == u.TelegramID
	})
	for _, other := range s.users {
		if other.ReferredByUserID == id {
			other.ReferredByUserID = "" // nobody is left to reward
		}
	}
	for code, inv := range s.invites {
		if inv.inviterID == id {
			delete(s.invites, code)
		}
	}
	s.alertConfig.Routes = routesWithout(s.alertConfig.Routes, id)
	s.traffic.Forget(id)
	s.credit.Forget(id)
	s.changed("user.delete", "user", id, actor, map[string]any{"username": u.Username})
	return nil
}

// routesWithout returns new alert routes without a user. A route that has no other target goes,
// too: the panel would refuse a state file that contains one.
func routesWithout(routes []alerts.Route, userID string) []alerts.Route {
	out := make([]alerts.Route, 0, len(routes))
	for _, r := range routes {
		users := slices.DeleteFunc(append([]string{}, r.UserIDs...), func(id string) bool { return id == userID })
		if len(users)+len(r.SquadIDs) > 0 {
			r.UserIDs = users
			out = append(out, r)
		}
	}
	return out
}

// ----- Endpoints -----

func (s *server) updateUser(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Username          *string         `json:"username"`
		Status            *UserStatus     `json:"status"`
		ExpireAt          json.RawMessage `json:"expire_at"` // tells null (never) from a missing field
		TrafficLimitBytes *int64          `json:"traffic_limit_bytes"`
		ResetTraffic      bool            `json:"reset_traffic"`
		Comment           *string         `json:"comment"`
		IPLimit           *int            `json:"ip_limit"`
		HWIDLimit         *int            `json:"hwid_limit"`
		IsFreePlan        *bool           `json:"is_free_plan"`
		IsTrusted         *bool           `json:"is_trusted"`
		IsFriend          *bool           `json:"is_friend"`
		IsNonPaying       *bool           `json:"is_non_paying"`
		GraceDays         *int            `json:"grace_days"`
		TelegramID        *int64          `json:"telegram_id"`
		SquadIDs          *[]string       `json:"squad_ids"`
		BoundHostIDs      *[]string       `json:"bound_host_ids"`
		ExternalLinks     *[]string       `json:"external_links"`
		ExternalSubURLs   *[]string       `json:"external_sub_urls"`

		RegenerateSubToken bool `json:"regenerate_sub_token"`
		RegenerateUUID     bool `json:"regenerate_uuid"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	var expireAt *time.Time
	if req.ExpireAt != nil {
		if err := json.Unmarshal(req.ExpireAt, &expireAt); err != nil {
			s.writeError(w, http.StatusBadRequest, "expire_at must be an RFC 3339 time or null")
			return
		}
	}
	for _, list := range []*[]string{req.SquadIDs, req.BoundHostIDs} {
		if list != nil {
			*list = lowerAll(*list)
		}
	}
	info, err := s.Store.UpdateUser(id, UserEdit{
		Username: req.Username, Status: req.Status, SetExpireAt: req.ExpireAt != nil, ExpireAt: expireAt,
		TrafficLimitBytes: req.TrafficLimitBytes, ResetTraffic: req.ResetTraffic, Comment: req.Comment, IPLimit: req.IPLimit,
		HWIDLimit: req.HWIDLimit, IsFreePlan: req.IsFreePlan, IsTrusted: req.IsTrusted, IsFriend: req.IsFriend,
		IsNonPaying: req.IsNonPaying, GraceDays: req.GraceDays, TelegramID: req.TelegramID, SquadIDs: req.SquadIDs,
		BoundHostIDs: req.BoundHostIDs, ExternalLinks: req.ExternalLinks, ExternalSubURLs: req.ExternalSubURLs,
		RegenerateSubToken: req.RegenerateSubToken, RegenerateUUID: req.RegenerateUUID,
	}, s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.reconcileNodes()
	s.writeJSON(w, http.StatusOK, info)
}

// deleteUser is reserved for owners by the route table in NewHandler.
func (s *server) deleteUser(w http.ResponseWriter, r *http.Request) {
	s.deleteByID(w, r, func(id string, actor Actor) error {
		if err := s.Store.DeleteUser(id, actor); err != nil {
			return err
		}
		s.reconcileNodes()
		return nil
	})
}
