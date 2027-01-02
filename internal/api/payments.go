package api

// This file connects money with the terms of users: payments of clients, the plan and speed
// tier of a user, the move to the free plan after an unpaid term, and the traffic of past
// months.

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/NeciMNK/orbita/internal/billing"
	"github.com/NeciMNK/orbita/internal/shaper"
	"github.com/NeciMNK/orbita/internal/webhooks"
)

// maxRemindDays bounds how early a payment reminder can be sent.
const maxRemindDays = 30

// systemActor names the panel itself in the audit log.
var systemActor = Actor{Username: "system"}

// BillingSettings is the BillingSettings schema of api/openapi.yaml.
type BillingSettings struct {
	// AutoDowngradeFree moves users to the free plan once their paid term and grace days are
	// over. If it is off, they are locked out until they pay.
	AutoDowngradeFree bool `json:"auto_downgrade_free"`
	// RemindDaysBefore applies to users without a setting of their own; 0 means never.
	RemindDaysBefore int `json:"remind_days_before"`
	// FreePlanGate is what a new Telegram user must do for the free plan; see free_gate.go.
	FreePlanGate string `json:"free_plan_gate"`
	// FreePlanDepositCents and FreePlanDepositCurrency are the verification deposit. The gates that
	// take one require both.
	FreePlanDepositCents    int64  `json:"free_plan_deposit_cents"`
	FreePlanDepositCurrency string `json:"free_plan_deposit_currency"`
}

// downgradedUser is what a user had before the move to the free plan, so that the next
// payment restores it.
type downgradedUser struct {
	PlanID      string   `json:"plan_id"`
	SpeedTierID string   `json:"speed_tier_id"`
	SquadIDs    []string `json:"squad_ids"`
}

// setSquads makes the user a member of exactly the squads for which member is true. It
// requires s.mu to be held for writing.
func (s *MemoryStore) setSquads(userID string, member func(*Squad) bool) {
	for _, squad := range s.squads {
		if want := member(squad); want != squad.members[userID] {
			// Copy on write: copies of the squad may share the old map; see insertSquad.
			members := maps.Clone(squad.members)
			if want {
				members[userID] = true
			} else {
				delete(members, userID)
			}
			squad.members = members
			s.touch()
		}
	}
}

// ----- Traffic periods -----

// archiveTraffic moves the counters of a user into the history. It requires s.mu to be held
// for writing.
func (s *MemoryStore) archiveTraffic(u *User, period string) {
	// Traffic without a known direction, as of imported users, counts as download, which is
	// also how subscriptions report it.
	download := max(u.TrafficUsedBytes-u.TrafficUploadBytes, 0)
	s.traffic.Archive(u.ID, period, min(u.TrafficUploadBytes, u.TrafficUsedBytes), download, s.now())
	u.TrafficUsedBytes, u.TrafficUploadBytes, u.TrafficDownloadBytes = 0, 0, 0
	if u.Status == StatusLimited { // stored by an import; otherwise derived, see effective
		u.Status = StatusActive
	}
}

// period returns the month of the current counters. It requires s.mu to be held.
func (s *MemoryStore) period() string {
	if s.trafficPeriod == "" {
		return billing.PeriodOf(s.now())
	}
	return s.trafficPeriod
}

// resetTraffic ends the current period for all users. It requires s.mu to be held for writing.
func (s *MemoryStore) resetTraffic(actor Actor) (period string, users int) {
	period = s.period()
	for _, u := range s.users {
		s.archiveTraffic(u, period)
	}
	s.trafficPeriod = billing.PeriodOf(s.now())
	s.record("traffic.reset_monthly", "traffic", period, actor, map[string]any{"period_ym": period, "users": len(s.users)})
	return period, len(s.users)
}

// ResetMonthlyTraffic archives and zeroes the traffic of all users now. A second reset in the
// same month adds to the same period.
func (s *MemoryStore) ResetMonthlyTraffic(actor Actor) (period string, users int) {
	s.mu.Lock()
	defer s.unlock()
	return s.resetTraffic(actor)
}

// rollTraffic starts a new period if the month (UTC) has changed since the last one began.
// The first call only notes the month: the counters may be older, but nobody asked to reset
// them when the panel was updated.
func (s *MemoryStore) rollTraffic() {
	s.mu.Lock()
	defer s.unlock()
	switch now := billing.PeriodOf(s.now()); {
	case s.trafficPeriod == "":
		s.trafficPeriod = now
		s.touch()
	case s.trafficPeriod < now: // a clock that went back must not cause a reset
		s.resetTraffic(systemActor)
	}
}

// TrafficHistory returns the past periods of a user, newest first.
func (s *MemoryStore) TrafficHistory(userID string) ([]billing.TrafficPeriod, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.find(userID) == nil {
		return nil, fmt.Errorf("user %w", errNotFound)
	}
	return s.traffic.List(userID), nil
}

func (s *server) getTrafficHistory(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	history, err := s.Store.TrafficHistory(id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, history)
}

func (s *server) resetMonthlyTraffic(w http.ResponseWriter, r *http.Request) {
	period, users := s.Store.ResetMonthlyTraffic(s.actor(r))
	s.writeJSON(w, http.StatusOK, map[string]any{"period_ym": period, "users": users})
}

// ----- Free plan after the paid term -----

// downgradeDue reports whether the paid term of a user including the grace days is over.
// Disabled users stay as they are: an admin locked them out on purpose. So do users who never
// pay, as their expiry does not mean a missing payment, and members of a group that suspends the
// expiry or frees them from paying: the move would also take them out of that group.
func (s *MemoryStore) downgradeDue(u *User) bool {
	if u.IsFreePlan || u.IsNonPaying || u.Status == StatusDisabled || u.ExpireAt == nil {
		return false
	}
	policy := s.policyFor(u.ID)
	if policy.UnlimitedWhileMember || policy.BillingExempt {
		return false
	}
	return s.termOver(u)
}

// downgradeAll moves all users whose time is over to the free plan. It requires s.mu to be
// held for writing.
func (s *MemoryStore) downgradeAll(plan billing.Plan, actor Actor) int {
	moved := 0
	for _, u := range s.users {
		if s.downgradeDue(u) {
			s.downgrade(u, plan, actor)
			moved++
		}
	}
	if moved > 0 {
		s.settings.DataVersion++ // other squads mean other presets and pins
	}
	return moved
}

// downgrade moves one user. The free plan has no end here, whatever its duration: ending it
// would be the very lockout that the move avoids. Its traffic limit applies to each month.
// It requires s.mu to be held for writing.
func (s *MemoryStore) downgrade(u *User, plan billing.Plan, actor Actor) {
	before := downgradedUser{PlanID: u.PlanID, SpeedTierID: u.SpeedTierID, SquadIDs: []string{}}
	for _, squad := range s.squads {
		if squad.members[u.ID] {
			before.SquadIDs = append(before.SquadIDs, squad.ID)
		}
	}
	s.downgraded[u.ID] = before
	// The traffic of the paid term must not use up the quota of the free plan.
	s.archiveTraffic(u, s.period())
	u.IsFreePlan, u.PlanID, u.SpeedTierID, u.ExpireAt = true, plan.ID, plan.SpeedTierID, nil
	u.SpeedTierFromFreePlan = true // also without a tier, so that a payment restores the old one
	u.TrafficLimitBytes, u.Status = plan.TrafficLimitBytes, StatusActive
	s.setSquads(u.ID, func(squad *Squad) bool { return squad.IsDefaultFree })
	s.record("user.downgrade", "user", u.ID, actor, map[string]any{
		"plan_id": plan.ID, "previous_plan_id": before.PlanID, "speed_tier_id": plan.SpeedTierID, "previous_speed_tier_id": before.SpeedTierID})
	s.publishUser(webhooks.EventUserDowngraded, u, nil)
}

// sweepExpired is the background form of DowngradeExpired. It does nothing unless enabled.
func (s *MemoryStore) sweepExpired() {
	s.mu.Lock()
	defer s.unlock()
	if plan, ok := s.ledger.FreePlan(); ok && s.billingSettings.AutoDowngradeFree {
		s.downgradeAll(plan, systemActor)
	}
}

// DowngradeExpired moves all users whose paid term and grace days are over to the free plan,
// also if the background sweep is off, and returns their number.
func (s *MemoryStore) DowngradeExpired(actor Actor) (int, error) {
	s.mu.Lock()
	defer s.unlock()
	plan, ok := s.ledger.FreePlan()
	if !ok {
		return 0, fmt.Errorf("%w: there is no free plan", errInvalidReference)
	}
	return s.downgradeAll(plan, actor), nil
}

func (s *server) downgradeExpired(w http.ResponseWriter, r *http.Request) {
	n, err := s.Store.DowngradeExpired(s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]int{"downgraded": n})
}

// BillingSettings returns the billing settings.
func (s *MemoryStore) BillingSettings() BillingSettings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.billingSettings
}

// UpdateBillingSettings applies a change to the billing settings and returns the new ones. Taking a
// function keeps reading and writing in one step, so that two admins cannot undo each other's gate.
func (s *MemoryStore) UpdateBillingSettings(change func(*BillingSettings), actor Actor) (BillingSettings, error) {
	s.mu.Lock()
	defer s.unlock()
	settings := s.billingSettings
	change(&settings)
	settings, err := settings.normalize()
	if err != nil {
		return BillingSettings{}, err
	}
	s.billingSettings = settings
	s.record("billing_settings.update", "billing_settings", "", actor, map[string]any{
		"auto_downgrade_free": settings.AutoDowngradeFree, "remind_days_before": settings.RemindDaysBefore,
		"free_plan_gate": settings.FreePlanGate, "free_plan_deposit_cents": settings.FreePlanDepositCents,
		"free_plan_deposit_currency": settings.FreePlanDepositCurrency})
	return settings, nil
}

func (s *server) getBillingSettings(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.Store.BillingSettings())
}

func (s *server) updateBillingSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		// Pointers tell a missing value from false and 0, see updateSubSettings.
		AutoDowngradeFree *bool `json:"auto_downgrade_free"`
		RemindDaysBefore  *int  `json:"remind_days_before"`
		// Optional: a client that does not know the gate must not turn it off.
		FreePlanGate            *string `json:"free_plan_gate"`
		FreePlanDepositCents    *int64  `json:"free_plan_deposit_cents"`
		FreePlanDepositCurrency *string `json:"free_plan_deposit_currency"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	if req.AutoDowngradeFree == nil || req.RemindDaysBefore == nil {
		s.writeError(w, http.StatusBadRequest, "auto_downgrade_free and remind_days_before are required")
		return
	}
	if err := checkRemindDays(*req.RemindDaysBefore); err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	settings, err := s.Store.UpdateBillingSettings(func(b *BillingSettings) {
		b.AutoDowngradeFree, b.RemindDaysBefore = *req.AutoDowngradeFree, *req.RemindDaysBefore
		if req.FreePlanGate != nil {
			b.FreePlanGate = *req.FreePlanGate
		}
		if req.FreePlanDepositCents != nil {
			b.FreePlanDepositCents = *req.FreePlanDepositCents
		}
		if req.FreePlanDepositCurrency != nil {
			b.FreePlanDepositCurrency = *req.FreePlanDepositCurrency
		}
	}, s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, settings)
}

func checkRemindDays(days int) error {
	if days < 0 || days > maxRemindDays {
		return fmt.Errorf("remind_days_before must be between 0 and %d", maxRemindDays)
	}
	return nil
}

// ----- Plan and speed tier of a user -----

// UserBilling is a change of the billing properties of a user. Nil fields stay as they are.
type UserBilling struct {
	PlanID           *string // empty removes the plan
	SpeedTierID      *string // empty removes the tier
	GraceDays        *int
	RemindDaysBefore *int
}

// tier returns a speed tier by ID. It requires s.mu to be held.
func (s *MemoryStore) tier(id string) (shaper.SpeedTier, bool) {
	i := slices.IndexFunc(s.speedTiers, func(t shaper.SpeedTier) bool { return t.ID == id })
	if i < 0 {
		return shaper.SpeedTier{}, false
	}
	return s.speedTiers[i], true
}

// paidTier returns the speed tier of a user in a paid term. The tier of the free plan is replaced
// by the one from before the downgrade, if any: nobody has ordered it, so it must neither slow
// down a paying user nor cost a surcharge. It requires s.mu to be held.
func (s *MemoryStore) paidTier(u *User) string {
	if u.SpeedTierFromFreePlan {
		return s.downgraded[u.ID].SpeedTierID
	}
	return u.SpeedTierID
}

// quote returns what the next term of a user costs under a plan. It requires s.mu to be held.
func (s *MemoryStore) quote(u *User, plan billing.Plan) billing.Quote {
	tierID := u.SpeedTierID
	if !plan.IsFreePlan {
		tierID = s.paidTier(u)
	}
	tier, _ := s.tier(tierID) // without a tier there is no surcharge
	return billing.QuoteTerm(plan, tier.ID, tier.MonthlySurchargeCents)
}

// UpdateUserBilling applies a change and returns the user and the price of the next term, or
// nil if the user has no plan. It changes neither term nor traffic limit; those follow with
// the next payment.
func (s *MemoryStore) UpdateUserBilling(id string, change UserBilling, actor Actor) (User, *billing.Quote, error) {
	s.mu.Lock()
	defer s.unlock()
	u := s.find(id)
	if u == nil {
		return User{}, nil, fmt.Errorf("user %w", errNotFound)
	}
	// Check everything before the first change, so that an error leaves the user as it was.
	planID, tierID := u.PlanID, u.SpeedTierID
	if change.PlanID != nil {
		planID = *change.PlanID
	}
	if change.SpeedTierID != nil {
		tierID = *change.SpeedTierID
	}
	plan, hasPlan := s.ledger.Plan(planID)
	if planID != "" && !hasPlan {
		return User{}, nil, fmt.Errorf("%w: plan_id does not exist", errInvalidReference)
	}
	if _, ok := s.tier(tierID); tierID != "" && !ok {
		return User{}, nil, fmt.Errorf("%w: speed_tier_id does not exist", errInvalidReference)
	}
	if tierID != u.SpeedTierID {
		u.SpeedTierFromFreePlan = false // chosen on purpose, so a payment must keep it
	}
	u.PlanID, u.SpeedTierID = planID, tierID
	if change.GraceDays != nil {
		u.GraceDays = *change.GraceDays
	}
	if change.RemindDaysBefore != nil {
		days := *change.RemindDaysBefore
		u.RemindDaysBefore = &days
	}
	s.record("user.billing", "user", u.ID, actor,
		map[string]any{"plan_id": planID, "speed_tier_id": tierID, "grace_days": u.GraceDays})
	if !hasPlan {
		return s.snapshot(u), nil, nil
	}
	quote := s.quote(u, plan)
	return s.snapshot(u), &quote, nil
}

func (s *server) updateUserBilling(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		PlanID           *string `json:"plan_id"`
		SpeedTierID      *string `json:"speed_tier_id"`
		GraceDays        *int    `json:"grace_days"`
		RemindDaysBefore *int    `json:"remind_days_before"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	for _, ref := range []*string{req.PlanID, req.SpeedTierID} {
		if ref != nil {
			*ref = strings.ToLower(*ref)
		}
	}
	if req.GraceDays != nil && (*req.GraceDays < 0 || *req.GraceDays > maxDays) {
		s.writeError(w, http.StatusBadRequest, fmt.Sprintf("grace_days must be between 0 and %d", maxDays))
		return
	}
	if req.RemindDaysBefore != nil {
		if err := checkRemindDays(*req.RemindDaysBefore); err != nil {
			s.writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	user, quote, err := s.Store.UpdateUserBilling(id, UserBilling(req), s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"user": user, "next_term": quote})
}

// ----- Payments -----

// Payment is a payment that a client made at an external provider.
type Payment struct {
	ExternalRef string // unique ID at the provider
	UserID      string
	PlanID      string // empty means the plan of the user
	AmountCents int64  // what the client paid; decides about the term
	// NetAmountCents is what arrived after the fees of the provider and is booked as income; nil
	// means all of AmountCents.
	NetAmountCents *int64
	Currency       string
	Days           int // 0 means as many as the amount buys
	Note           string
}

// PaymentResult is the PaymentResult schema of api/openapi.yaml.
type PaymentResult struct {
	Entry billing.LedgerEntry `json:"entry"`
	User  User                `json:"user"`
	// Duplicate is true if the payment was booked before and nothing changed now.
	Duplicate bool `json:"duplicate"`
	// AppliedCreditCents is the credit, from a deposit or referral rewards, that counted towards the term.
	AppliedCreditCents int64 `json:"applied_credit_cents"`
}

// netAmount checks what a client paid and returns what is booked as income: the given net amount, or
// all of it.
func netAmount(paid int64, net *int64) (int64, error) {
	if paid < 1 || paid > billing.MaxAmountCents {
		return 0, fmt.Errorf("%w: amount_cents must be between 1 and %d", billing.ErrInvalid, int64(billing.MaxAmountCents))
	}
	if net == nil {
		return paid, nil
	}
	if *net < 1 || *net > paid {
		return 0, fmt.Errorf("%w: net_amount_cents must be between 1 and amount_cents", billing.ErrInvalid)
	}
	return *net, nil
}

// CreatePayment books a payment and extends the term of the user in one step. Providers repeat
// their notifications, so a second call with the same reference returns the first booking.
//
// The first payment whose term is calculated also uses up the credit of the user, which comes from a
// verification deposit or referral rewards, as if it had been paid now. The credit stays for a later payment where it would have no effect: if the
// caller names the days, the currency differs, or the user never expires.
func (s *MemoryStore) CreatePayment(p Payment, actor Actor) (PaymentResult, error) {
	s.mu.Lock()
	defer s.unlock()
	return s.bookPayment(p, actor)
}

// bookPayment requires s.mu to be held for writing.
func (s *MemoryStore) bookPayment(p Payment, actor Actor) (PaymentResult, error) {
	if !billing.ValidRef(p.ExternalRef) {
		return PaymentResult{}, fmt.Errorf("%w: external_ref must be 1-128 printable ASCII characters without spaces", billing.ErrInvalid)
	}
	net, err := netAmount(p.AmountCents, p.NetAmountCents)
	if err != nil {
		return PaymentResult{}, err
	}
	u := s.find(p.UserID)
	if u == nil {
		return PaymentResult{}, fmt.Errorf("%w: user_id does not exist", errInvalidReference)
	}
	if entry, ok := s.ledger.EntryByRef(p.ExternalRef); ok {
		// A repetition may leave out the net amount, for example if an admin has added it. One that
		// names another is no repetition.
		if entry.UserID != p.UserID || entry.PaidCents() != p.AmountCents || entry.Currency != p.Currency || entry.IsDeposit ||
			p.NetAmountCents != nil && entry.AmountCents != net {
			// Two different payments under one reference: confirming the second would lose it.
			return PaymentResult{}, fmt.Errorf("%w with another user, amount or currency", billing.ErrDuplicateRef)
		}
		return PaymentResult{Entry: entry, User: s.snapshot(u), Duplicate: true, AppliedCreditCents: entry.AppliedCreditCents}, nil
	}

	planID := p.PlanID
	if planID == "" && u.IsFreePlan {
		planID = s.downgraded[u.ID].PlanID // renews what the user had before
	} else if planID == "" {
		planID = u.PlanID
	}
	plan, hasPlan := s.ledger.Plan(planID)
	switch {
	case p.PlanID != "" && !hasPlan:
		return PaymentResult{}, fmt.Errorf("%w: plan_id does not exist", errInvalidReference)
	case hasPlan && plan.IsFreePlan:
		return PaymentResult{}, fmt.Errorf("%w: a payment cannot be for a free plan", billing.ErrInvalid)
	}
	unlimited := !u.IsFreePlan && u.ExpireAt == nil
	days, credit := p.Days, int64(0)
	if days == 0 {
		if !hasPlan {
			return PaymentResult{}, fmt.Errorf("%w: the user has no paid plan, so plan_id or days is required", billing.ErrInvalid)
		}
		quote := s.quote(u, plan)
		if quote.Currency != p.Currency {
			return PaymentResult{}, fmt.Errorf("%w: the plan is priced in %s, so days is required", billing.ErrInvalid, quote.Currency)
		}
		if u.CreditCurrency == quote.Currency && !unlimited {
			credit = u.CreditCents
		}
		if days, err = quote.DaysFor(p.AmountCents + credit); err != nil {
			return PaymentResult{}, err
		}
		if days == 0 {
			credit = 0 // both together buy nothing yet, so the deposit must not be lost
		}
	}
	if unlimited {
		days = 0 // already unlimited, so there is nothing to extend
	}
	entry := billing.LedgerEntry{
		ID: newUUID(), Kind: billing.KindIncome, AmountCents: net, GrossAmountCents: p.AmountCents, Currency: p.Currency, UserID: u.ID,
		PlanID: plan.ID, Note: p.Note, CreatedAt: s.now().UTC(), ExternalRef: p.ExternalRef, TermDays: days,
		AppliedCreditCents: credit,
	}
	// The first change, and the last step that can fail.
	if err := s.ledger.AddEntry(entry); err != nil {
		return PaymentResult{}, err
	}
	if credit > 0 { // under the same lock as the booking, so it counts only once
		u.CreditCents, u.CreditCurrency = 0, ""
	}
	s.record("payment.create", "ledger_entry", entry.ID, actor, map[string]any{
		"amount_cents": p.AmountCents, "net_amount_cents": net, "currency": p.Currency, "user_id": u.ID, "days": days, "external_ref": p.ExternalRef,
		"credit_applied_cents": credit})
	if days > 0 {
		s.startPaidTerm(u, plan, days, actor)
	}
	s.publishUser(webhooks.EventPaymentSucceeded, u, map[string]any{
		"entry_id": entry.ID, "amount_cents": p.AmountCents, "net_amount_cents": net, "currency": p.Currency, "plan_id": plan.ID})
	s.rewardPayment(u, entry, actor)
	return PaymentResult{Entry: entry, User: s.snapshot(u), AppliedCreditCents: credit}, nil
}

// startPaidTerm extends a user after a payment or a grant by an admin. plan is the zero value if
// only days are known. It requires s.mu to be held for writing.
func (s *MemoryStore) startPaidTerm(u *User, plan billing.Plan, days int, actor Actor) {
	if u.IsFreePlan {
		// Days of the free plan are not worth money, so the paid term starts now.
		now := s.now()
		u.IsFreePlan, u.ExpireAt, u.PlanID = false, &now, ""
		u.SpeedTierID, u.SpeedTierFromFreePlan = s.paidTier(u), false // before the record is deleted
		if before, ok := s.downgraded[u.ID]; ok {
			// Groups that an admin assigned after the downgrade stay; only the free one ends.
			s.setSquads(u.ID, func(squad *Squad) bool {
				return slices.Contains(before.SquadIDs, squad.ID) || squad.members[u.ID] && !squad.IsDefaultFree
			})
			delete(s.downgraded, u.ID)
			s.settings.DataVersion++
		}
	}
	// A renewal keeps a limit that an admin set for this user; a new plan brings its own.
	if plan.ID != "" && plan.ID != u.PlanID {
		u.PlanID, u.TrafficLimitBytes = plan.ID, plan.TrafficLimitBytes
	}
	s.extendAs("user.extend", u, days, actor)
}

// grantDays is the extension of one user by an admin. Positive days move a user on the free plan to
// a paid term that starts now, like a payment but without a booking; the perpetual free plan has no
// expiry that could be shifted. All other extensions only shift the expiry. It requires s.mu to be
// held for writing.
func (s *MemoryStore) grantDays(u *User, days int, actor Actor) {
	if !u.IsFreePlan || days <= 0 {
		s.extendAs("user.extend", u, days, actor)
		return
	}
	plan, known := s.ledger.Plan(u.PlanID)
	// A limit that an admin set for this user stays. Once the free plan is deleted, only the origin
	// of the speed tier tells that the user was put on it.
	if known && u.TrafficLimitBytes == plan.TrafficLimitBytes || !known && u.SpeedTierFromFreePlan {
		u.TrafficLimitBytes = 0
	}
	if !known || plan.IsFreePlan {
		plan, _ = s.ledger.Plan(s.downgraded[u.ID].PlanID) // what the user had before, if anything
	}
	if u.Status == StatusLimited {
		u.Status = StatusActive // the used-up quota was that of the free plan
	}
	s.startPaidTerm(u, plan, days, actor)
}

func (s *server) createPayment(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ExternalRef    string `json:"external_ref"`
		UserID         string `json:"user_id"`
		PlanID         string `json:"plan_id"`
		AmountCents    int64  `json:"amount_cents"`
		NetAmountCents *int64 `json:"net_amount_cents"`
		Currency       string `json:"currency"`
		Days           int    `json:"days"`
		Note           string `json:"note"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	if req.Days < 0 || req.Days > maxDays {
		s.writeError(w, http.StatusBadRequest, fmt.Sprintf("days must be between 0 and %d", maxDays))
		return
	}
	req.UserID, req.PlanID = strings.ToLower(req.UserID), strings.ToLower(req.PlanID)
	result, err := s.Store.CreatePayment(Payment(req), s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	status := http.StatusCreated
	if result.Duplicate {
		status = http.StatusOK
	}
	s.writeJSON(w, status, result)
}

// ----- Payment reminders -----

// reminder is a user whose term ends soon.
type reminder struct {
	userID     string
	telegramID int64
	expireAt   time.Time
}

// dueReminders returns the users with a Telegram account who have not been reminded of the end
// of their current term.
func (s *MemoryStore) dueReminders() []reminder {
	s.mu.RLock()
	defer s.mu.RUnlock()
	now := s.now()
	var out []reminder
	for _, u := range s.users {
		days := s.billingSettings.RemindDaysBefore
		if u.RemindDaysBefore != nil {
			days = *u.RemindDaysBefore
		}
		if days <= 0 || u.TelegramID == 0 || u.IsFreePlan || u.IsNonPaying || u.Status == StatusDisabled || u.ExpireAt == nil ||
			!u.ExpireAt.After(now) || now.Before(u.ExpireAt.AddDate(0, 0, -days)) ||
			s.announced[u.ID].remindedFor == u.ExpireAt.Unix() {
			continue
		}
		if policy := s.policyFor(u.ID); policy.HideBilling || policy.UnlimitedWhileMember {
			continue // nothing to pay, or nothing that ends
		}
		out = append(out, reminder{u.ID, u.TelegramID, *u.ExpireAt})
	}
	return out
}

// markReminded notes that a reminder was delivered.
func (s *MemoryStore) markReminded(userID string, expireAt time.Time) error {
	s.mu.Lock()
	defer s.unlock()
	if s.find(userID) == nil {
		return errors.New("the user no longer exists")
	}
	state := s.announced[userID]
	state.remindedFor = expireAt.Unix()
	s.announced[userID] = state
	s.touch()
	return nil
}
