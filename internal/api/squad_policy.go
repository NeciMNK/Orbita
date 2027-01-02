package api

// This file holds the billing policy of squads (client groups): the default groups of a new
// panel, the policy that results from all groups of a user, and the assignment of a user to
// groups.
//
// Boundary: the policy decides who pays, what the bot shows and whether a term can end. Prices
// are informative; plans and payments are in payments.go. Features are labels so far, which no
// other part of the panel enforces.

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

const (
	maxSquadPriceCents = 100_000_000_000 // like plans; keeps the discount within int64
	maxSquadFeatures   = 32
)

var (
	slugPattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	featurePattern  = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	currencyPattern = regexp.MustCompile(`^[A-Z]{3}$`)
)

// SquadPolicy is the part of a squad that decides about payment and the term of its members.
// It is embedded in the stored record and in the API schema, so a new field cannot be forgotten
// in either of them.
type SquadPolicy struct {
	Slug              string `json:"slug"` // optional and unique, for integrations
	MonthlyPriceCents int64  `json:"monthly_price_cents"`
	Currency          string `json:"currency"` // may be empty without a price
	DiscountPct       int    `json:"discount_pct"`
	// BillingExempt frees members from paying, no matter what their other groups cost.
	BillingExempt bool `json:"billing_exempt"`
	HideBillingUI bool `json:"hide_billing_ui"`
	// UnlimitedWhileMember suspends the expiry of members. It applies again once they leave.
	UnlimitedWhileMember bool `json:"unlimited_while_member"`
	// GrantsTrusted makes all members trusted; see UserInfo.EffectiveIsTrusted.
	GrantsTrusted bool `json:"grants_trusted"`
	// GraceDays is how long members keep access after the expiry before they are locked out or
	// moved to the free plan; 0 means none. A longer period of the user wins; see termOver.
	GraceDays int `json:"grace_days"`
	// Features is sorted and never nil. The slice is replaced as a whole and never changed.
	Features []string `json:"features"`
}

// normalize validates the policy and returns it with sorted, unique features.
func (p SquadPolicy) normalize() (SquadPolicy, error) {
	switch {
	case p.Slug != "" && !slugPattern.MatchString(p.Slug):
		return p, errors.New("slug must be 1-32 characters of a-z, 0-9, '_' and '-'")
	case p.MonthlyPriceCents < 0 || p.MonthlyPriceCents > maxSquadPriceCents:
		return p, fmt.Errorf("monthly_price_cents must be between 0 and %d", int64(maxSquadPriceCents))
	case p.Currency == "" && p.MonthlyPriceCents > 0:
		return p, errors.New("currency is required for a price")
	case p.Currency != "" && !currencyPattern.MatchString(p.Currency):
		return p, errors.New("currency must be a three-letter upper-case code")
	case p.DiscountPct < 0 || p.DiscountPct > 100:
		return p, errors.New("discount_pct must be between 0 and 100")
	case p.GraceDays < 0 || p.GraceDays > maxDays:
		return p, fmt.Errorf("grace_days must be between 0 and %d", maxDays)
	case len(p.Features) > maxSquadFeatures ||
		slices.ContainsFunc(p.Features, func(f string) bool { return !featurePattern.MatchString(f) }):
		return p, fmt.Errorf("features may contain at most %d names of 1-32 characters of a-z, 0-9 and '_'", maxSquadFeatures)
	}
	p.Features = sortedSet(p.Features)
	return p, nil
}

// sortedSet returns a sorted copy without repetitions, never nil.
func sortedSet(items []string) []string {
	out := append([]string{}, items...)
	slices.Sort(out)
	return slices.Compact(out)
}

// GroupPolicy is the EffectivePolicy schema of api/openapi.yaml: what all groups of a user
// result in together.
type GroupPolicy struct {
	BillingExempt        bool     `json:"billing_exempt"`
	HideBilling          bool     `json:"hide_billing"`
	UnlimitedWhileMember bool     `json:"unlimited_while_member"`
	DiscountPct          int      `json:"discount_pct"`
	GraceDays            int      `json:"grace_days"`
	EffectivePriceCents  int64    `json:"effective_price_cents"`
	Currency             string   `json:"currency"` // of the price; empty if no group has one
	Features             []string `json:"features"` // sorted, never nil
}

// EffectiveGroupPolicy combines the policies of all groups of a user. An unknown user has none.
func (s *MemoryStore) EffectiveGroupPolicy(userID string) GroupPolicy {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.policyFor(userID)
}

// policyFor requires s.mu to be held.
//
// One exempt group is enough to pay nothing: staff must not get a bill because they are also in
// a paying group. Of several prices the lowest number wins, whatever its currency, since the
// panel knows no exchange rates; groups that users combine should share a currency.
func (s *MemoryStore) policyFor(userID string) GroupPolicy {
	var out GroupPolicy
	var price int64
	var features []string
	for _, squad := range s.squads {
		if !squad.members[userID] {
			continue
		}
		out.BillingExempt = out.BillingExempt || squad.BillingExempt
		out.HideBilling = out.HideBilling || squad.HideBillingUI
		out.UnlimitedWhileMember = out.UnlimitedWhileMember || squad.UnlimitedWhileMember
		out.DiscountPct = max(out.DiscountPct, squad.DiscountPct)
		out.GraceDays = max(out.GraceDays, squad.GraceDays)
		if p := squad.MonthlyPriceCents; p > 0 && (price == 0 || p < price) {
			price, out.Currency = p, squad.Currency
		}
		features = append(features, squad.Features...)
	}
	if out.BillingExempt {
		out.HideBilling, out.DiscountPct = true, 100
	}
	out.EffectivePriceCents = price * int64(100-out.DiscountPct) / 100
	out.Features = sortedSet(features)
	return out
}

// neverExpires reports whether a group suspends the expiry of the user. It requires s.mu to be
// held.
func (s *MemoryStore) neverExpires(userID string) bool {
	return slices.ContainsFunc(s.squads, func(squad *Squad) bool { return squad.UnlimitedWhileMember && squad.members[userID] })
}

// defaultSquads returns the groups of a new panel. Owners can change all of them.
func defaultSquads() []Squad {
	return []Squad{
		{Name: "Админы", IsSystem: true, SquadPolicy: SquadPolicy{
			Slug: "admins", BillingExempt: true, HideBillingUI: true, UnlimitedWhileMember: true,
			Features: []string{"ai_pin", "all_nodes", "home_networks", "priority_routing"},
		}},
		{Name: "Для сервера", IsSystem: true, SquadPolicy: SquadPolicy{
			Slug: "server", BillingExempt: true, HideBillingUI: true, UnlimitedWhileMember: true,
			Features: []string{"all_nodes", "server_infra"},
		}},
		{Name: "Обычные пользователи", IsSystem: true, IsDefaultFree: true, SquadPolicy: SquadPolicy{Slug: "regular"}},
		{Name: "Платные", IsSystem: true, SquadPolicy: SquadPolicy{
			Slug: "paid", MonthlyPriceCents: 50000, Currency: "RUB",
			Features: []string{"ai_pin", "all_nodes", "speed_boost"},
		}},
		{Name: "Доверенные", IsSystem: true, SquadPolicy: SquadPolicy{Slug: "trusted", GrantsTrusted: true}},
	}
}

// seedDefaultSquads adds the default groups to a store without any. OpenState calls it, and not
// NewMemoryStore, because CheckState and restore need a store that is really empty.
func (s *MemoryStore) seedDefaultSquads() {
	s.mu.Lock()
	defer s.unlock()
	if len(s.squads) > 0 {
		return
	}
	for _, squad := range defaultSquads() {
		_, _ = s.insertSquad(squad, nil) // fails only for unknown members
	}
}

// checkSquad reports whether the name, slug, preset and bound hosts of a squad are usable. Its own
// ID is empty for a new squad. It requires s.mu to be held.
func (s *MemoryStore) checkSquad(squad Squad) error {
	var bound []string
	for _, other := range s.squads {
		switch {
		case other.ID == squad.ID:
			bound = other.BoundHostIDs
		case other.Name == squad.Name:
			return fmt.Errorf("squad name %w", errConflict)
		case squad.Slug != "" && other.Slug == squad.Slug:
			return fmt.Errorf("squad slug %w", errConflict)
		}
	}
	if squad.RoutingPresetID != "" && s.presetIndex(squad.RoutingPresetID) < 0 {
		return fmt.Errorf("%w: routing_preset_id does not exist", errInvalidReference)
	}
	return s.checkBoundHosts(squad.BoundHostIDs, bound)
}

// Squad returns a copy of a squad by ID.
func (s *MemoryStore) Squad(id string) (Squad, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, squad := range s.squads {
		if squad.ID == id {
			return *squad, nil
		}
	}
	return Squad{}, fmt.Errorf("squad %w", errNotFound)
}

// UpdateSquad replaces the settings of the squad with the ID in the argument by validated ones.
// userIDs replaces the members; nil keeps them. The speed limit has an operation of its own, and
// IsSystem never changes.
func (s *MemoryStore) UpdateSquad(squad Squad, userIDs []string, actor Actor) (Squad, error) {
	s.mu.Lock()
	defer s.unlock()
	i := slices.IndexFunc(s.squads, func(other *Squad) bool { return other.ID == squad.ID })
	if i < 0 {
		return Squad{}, fmt.Errorf("squad %w", errNotFound)
	}
	if err := s.checkSquad(squad); err != nil {
		return Squad{}, err
	}
	stored := s.squads[i]
	members := stored.members
	if userIDs != nil {
		var err error
		if members, err = s.memberSet(userIDs); err != nil {
			return Squad{}, fmt.Errorf("%w: user_ids contains an unknown user", errInvalidReference)
		}
	}
	stored.Name, stored.RoutingPresetID, stored.IsDefaultFree = squad.Name, squad.RoutingPresetID, squad.IsDefaultFree
	stored.SquadPolicy, stored.members, stored.BoundHostIDs = squad.SquadPolicy, members, uniqueStrings(squad.BoundHostIDs)
	s.changed("squad.update", "squad", squad.ID, actor, squadAudit(stored))
	return *stored, nil
}

// squadAudit returns the payload of an audit entry about the settings of a squad.
func squadAudit(squad *Squad) map[string]any {
	return map[string]any{
		"name": squad.Name, "members": len(squad.members), "monthly_price_cents": squad.MonthlyPriceCents, "currency": squad.Currency,
		"discount_pct": squad.DiscountPct, "grace_days": squad.GraceDays, "billing_exempt": squad.BillingExempt,
		"hide_billing_ui": squad.HideBillingUI, "unlimited_while_member": squad.UnlimitedWhileMember,
		"grants_trusted": squad.GrantsTrusted, "features": squad.Features, "bound_host_ids": squad.BoundHostIDs,
	}
}

// UserInfo is the User schema of api/openapi.yaml with everything that follows from the groups.
// It is separate from User, which is also the stored form.
type UserInfo struct {
	User
	SquadIDs        []string    `json:"squad_ids"` // in creation order of the squads, never nil
	EffectivePolicy GroupPolicy `json:"effective_policy"`
	// EffectiveIsTrusted is true if the user or any of the groups is trusted. IsTrusted stays the
	// flag of the user alone, or saving a form would copy the trust of a group to the user.
	EffectiveIsTrusted bool `json:"effective_is_trusted"`
}

// userInfo requires s.mu to be held.
func (s *MemoryStore) userInfo(u User) UserInfo {
	return UserInfo{
		User: u, SquadIDs: s.squadIDs(u.ID), EffectivePolicy: s.policyFor(u.ID),
		EffectiveIsTrusted: u.IsTrusted || slices.ContainsFunc(s.squads, func(squad *Squad) bool { return squad.GrantsTrusted && squad.members[u.ID] }),
	}
}

// UserInfo adds the groups to a user returned by another operation.
func (s *MemoryStore) UserInfo(u User) UserInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.userInfo(u)
}

// UserInfos returns all users with their groups, newest first.
func (s *MemoryStore) UserInfos() []UserInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]UserInfo, 0, len(s.users))
	for _, u := range slices.Backward(s.users) {
		out = append(out, s.userInfo(s.snapshot(u)))
	}
	return out
}

// SetUserSquads makes a user a member of exactly the given squads.
func (s *MemoryStore) SetUserSquads(userID string, squadIDs []string, actor Actor) (UserInfo, error) {
	s.mu.Lock()
	defer s.unlock()
	u := s.find(userID)
	if u == nil {
		return UserInfo{}, fmt.Errorf("user %w", errNotFound)
	}
	for _, id := range squadIDs {
		if !slices.ContainsFunc(s.squads, func(squad *Squad) bool { return squad.ID == id }) {
			return UserInfo{}, fmt.Errorf("%w: squad_ids contains an unknown squad", errInvalidReference)
		}
	}
	s.setSquads(userID, func(squad *Squad) bool { return slices.Contains(squadIDs, squad.ID) })
	info := s.userInfo(s.snapshot(u))
	// Raises the data version, too: presets and pinned exits depend on the groups.
	s.changed("user.squads", "user", userID, actor, map[string]any{"squad_ids": info.SquadIDs})
	return info, nil
}

// memberSet requires s.mu to be held.
func (s *MemoryStore) memberSet(userIDs []string) (map[string]bool, error) {
	members := make(map[string]bool, len(userIDs))
	for _, id := range userIDs {
		if s.find(id) == nil {
			return nil, fmt.Errorf("user %w", errNotFound)
		}
		members[id] = true
	}
	return members, nil
}

// restoredSquad turns a stored record into a squad.
func restoredSquad(r squadRecord) *Squad {
	squad := &Squad{
		ID: r.ID, Name: r.Name, RoutingPresetID: r.RoutingPresetID, IsDefaultFree: r.IsDefaultFree, IsSystem: r.IsSystem,
		GuaranteedMbps: r.GuaranteedMbps, FloatingCapMbps: r.FloatingCapMbps, SquadPolicy: r.SquadPolicy,
		members: make(map[string]bool, len(r.UserIDs)), BoundHostIDs: uniqueStrings(r.BoundHostIDs),
	}
	squad.Features = sortedSet(r.Features) // missing in files of older versions
	for _, id := range r.UserIDs {
		squad.members[id] = true
	}
	return squad
}

// newSquadRecord returns the stored form of a squad.
func newSquadRecord(squad *Squad) squadRecord {
	return squadRecord{
		ID: squad.ID, Name: squad.Name, RoutingPresetID: squad.RoutingPresetID, IsDefaultFree: squad.IsDefaultFree,
		IsSystem: squad.IsSystem, GuaranteedMbps: squad.GuaranteedMbps, FloatingCapMbps: squad.FloatingCapMbps,
		SquadPolicy: squad.SquadPolicy, BoundHostIDs: squad.BoundHostIDs, UserIDs: append([]string{}, slices.Sorted(maps.Keys(squad.members))...),
	}
}

// ----- Endpoints -----

// readSquad decodes the settings of a squad over base, so that fields left out keep their value:
// forgetting billing_exempt in an update must not start to charge people. userIDs is nil if the
// request does not name members. It writes an error and returns false for invalid input.
func (s *server) readSquad(w http.ResponseWriter, r *http.Request, base Squad) (squad Squad, userIDs []string, ok bool) {
	req := struct {
		Name            string  `json:"name"`
		RoutingPresetID *string `json:"routing_preset_id"`
		IsDefaultFree   bool    `json:"is_default_free"`
		SquadPolicy
		UserIDs      []string  `json:"user_ids"`
		BoundHostIDs *[]string `json:"bound_host_ids"`
	}{
		Name: base.Name, RoutingPresetID: nullable(base.RoutingPresetID), IsDefaultFree: base.IsDefaultFree, SquadPolicy: base.SquadPolicy,
	}
	// The decoder reuses the memory of a slice, which here belongs to the stored squad.
	req.Features = slices.Clone(req.Features)
	if !s.readJSON(w, r, &req) {
		return Squad{}, nil, false
	}
	if !validName(req.Name, maxUsernameLength) {
		s.writeError(w, http.StatusBadRequest,
			fmt.Sprintf("name must be 1-%d printable characters without surrounding spaces, < or >", maxUsernameLength))
		return Squad{}, nil, false
	}
	presetID, valid := optionalID(req.RoutingPresetID)
	if !valid {
		s.writeError(w, http.StatusBadRequest, "routing_preset_id must be a UUID")
		return Squad{}, nil, false
	}
	policy, err := req.SquadPolicy.normalize()
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return Squad{}, nil, false
	}
	if req.UserIDs != nil {
		userIDs = make([]string, len(req.UserIDs))
		for i, id := range req.UserIDs {
			userIDs[i] = strings.ToLower(id)
		}
	}
	if req.BoundHostIDs != nil {
		base.BoundHostIDs = lowerAll(*req.BoundHostIDs)
	}
	base.Name, base.RoutingPresetID, base.IsDefaultFree, base.SquadPolicy = req.Name, presetID, req.IsDefaultFree, policy
	return base, userIDs, true
}

func (s *server) updateSquad(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	current, err := s.Store.Squad(id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	squad, userIDs, ok := s.readSquad(w, r, current)
	if !ok {
		return
	}
	updated, err := s.Store.UpdateSquad(squad, userIDs, s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, newSquadInfo(updated))
}

func (s *server) updateUserSquads(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		SquadIDs []string `json:"squad_ids"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	if req.SquadIDs == nil {
		// An empty list removes all groups, so a missing one must not mean the same.
		s.writeError(w, http.StatusBadRequest, "squad_ids is required")
		return
	}
	info, err := s.Store.SetUserSquads(id, lowerAll(req.SquadIDs), s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, info)
}
