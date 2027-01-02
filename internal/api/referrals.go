package api

// This file implements the referral program: who invited whom, the rewards for it, and the
// endpoints for settings and statistics. The rules about levels and rates live in
// internal/billing/referrals.go.
//
// Data flow: issueFreePlan reports each account that came with an invite code to referSignup, and
// CreatePayment reports each new booking to rewardPayment. Both end in award, which adds the reward
// to the referrer, writes the event log and the audit log under the lock of the caller. A reward is
// therefore stored together with its cause, or not at all.

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/NeciMNK/orbita/internal/billing"
	"github.com/NeciMNK/orbita/internal/tgbot"
)

var _ tgbot.ReferralBackend = (*TelegramBackend)(nil)

// referralCount returns how many accounts a user has referred. It is counted instead of stored, so
// it cannot disagree with the users. It requires s.mu to be held.
func (s *MemoryStore) referralCount(userID string) int {
	n := 0
	for _, u := range s.users {
		if u.ReferredByUserID == userID {
			n++
		}
	}
	return n
}

// referralCurrency returns the currency of the rewards. Until the settings name one, it is that of
// the oldest paid plan, where a credit can be used up. It requires s.mu to be held.
func (s *MemoryStore) referralCurrency() string {
	if s.referrals.Currency != "" {
		return s.referrals.Currency
	}
	plans := s.ledger.Plans()
	if i := slices.IndexFunc(plans, func(p billing.Plan) bool { return !p.IsFreePlan }); i >= 0 {
		return plans[i].Currency
	}
	if len(plans) > 0 {
		return plans[0].Currency
	}
	return ""
}

// claimInvite notes that a Telegram user came with an invite code but has to pay a deposit first.
// The code stays valid, as the user may never pay. It requires s.mu to be held for writing.
func (s *MemoryStore) claimInvite(code string, telegramID int64) {
	claimed, ok := s.invites[code]
	if !ok || claimed.claimedBy == telegramID {
		return
	}
	for other, inv := range s.invites { // only the latest code counts
		if inv.claimedBy == telegramID {
			inv.claimedBy = 0
			s.invites[other] = inv
		}
	}
	claimed.claimedBy = telegramID
	s.invites[code] = claimed
	s.touch()
}

// takeClaimedInvite uses up the code from claimInvite and returns the inviter, or "". It requires
// s.mu to be held for writing.
func (s *MemoryStore) takeClaimedInvite(telegramID int64) string {
	for code, inv := range s.invites {
		if inv.claimedBy == telegramID {
			delete(s.invites, code)
			return inv.inviterID
		}
	}
	return ""
}

// referSignup records who invited a new user and rewards the inviter. u must be in the store, so
// that it counts towards the level. It requires s.mu to be held for writing.
func (s *MemoryStore) referSignup(u *User, inviterID string, actor Actor) {
	inviter := s.find(inviterID)
	if inviter == nil || inviter == u { // deleted while a request was waiting
		return
	}
	u.ReferredByUserID = inviter.ID
	s.touch()
	if !s.referrals.Enabled {
		return
	}
	level := s.referrals.Level(s.referralCount(inviter.ID))
	s.award(inviter, billing.ReferralEvent{
		Kind: billing.ReferralSignup, ReferredUserID: u.ID, AmountCents: level.SignupBonusCents,
		Currency: s.referralCurrency(), TierName: level.TierName,
	}, actor)
}

// rewardPayment gives the referrer of a paying user their share. CreatePayment calls it only for
// new bookings, which makes it idempotent: a repeated external_ref never gets here, even after its
// event has left the bounded log. It requires s.mu to be held for writing.
func (s *MemoryStore) rewardPayment(u *User, entry billing.LedgerEntry, actor Actor) {
	if !s.referrals.Enabled || u.ReferredByUserID == "" {
		return
	}
	referrer := s.find(u.ReferredByUserID)
	if referrer == nil {
		return
	}
	level := s.referrals.Level(s.referralCount(referrer.ID))
	reward := level.Share(entry.AmountCents)
	if c := s.referrals.Currency; c != "" && c != entry.Currency && reward > 0 {
		// There are no exchange rates, so the sum would mix currencies. The audit entry lets an
		// admin settle it by hand.
		s.record("referral.skip", "user", referrer.ID, actor, map[string]any{
			"reason": "currency", "entry_id": entry.ID, "amount_cents": reward, "currency": entry.Currency})
		return
	}
	s.award(referrer, billing.ReferralEvent{
		Kind: billing.ReferralPayment, ReferredUserID: u.ID, AmountCents: reward, Currency: entry.Currency,
		TierName: level.TierName, EntryID: entry.ID,
	}, actor)
}

// award adds a reward to the referrer. The caller fills in everything about its cause. It requires
// s.mu to be held for writing.
func (s *MemoryStore) award(referrer *User, e billing.ReferralEvent, actor Actor) {
	if e.AmountCents <= 0 {
		return
	}
	if s.referrals.Currency == "" {
		s.referrals.Currency = e.Currency // from now on, the sums below have one currency
	}
	e.ID, e.ReferrerID, e.CreatedAt = newUUID(), referrer.ID, s.now().UTC()
	// A credit has one currency and a limit, see CreateDeposit. A reward that does not fit is still
	// earned, and the event shows that an admin has to pay it out.
	e.Credited = s.referrals.CreditToBalance && e.Currency != "" &&
		(referrer.CreditCents == 0 || referrer.CreditCurrency == e.Currency) &&
		referrer.CreditCents+e.AmountCents <= billing.MaxAmountCents
	if e.Credited {
		referrer.CreditCents += e.AmountCents
		referrer.CreditCurrency = e.Currency
	}
	referrer.ReferralEarnedCents += e.AmountCents
	s.referralEvents = billing.AppendReferralEvent(s.referralEvents, e)
	s.record("referral.reward", "user", referrer.ID, actor, map[string]any{
		"kind": e.Kind, "referred_user_id": e.ReferredUserID, "amount_cents": e.AmountCents, "currency": e.Currency,
		"tier_name": e.TierName, "entry_id": e.EntryID, "credited": e.Credited})
}

// ReferralSettings returns the settings of the referral program.
func (s *MemoryStore) ReferralSettings() billing.ReferralSettings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.referrals
}

// UpdateReferralSettings applies a change and returns the new settings. Like
// UpdateBillingSettings, it takes a function so that reading and writing are one step.
func (s *MemoryStore) UpdateReferralSettings(change func(*billing.ReferralSettings), actor Actor) (billing.ReferralSettings, error) {
	s.mu.Lock()
	defer s.unlock()
	settings := s.referrals
	change(&settings)
	settings, err := settings.Normalize()
	if err != nil {
		return billing.ReferralSettings{}, err
	}
	if settings.Currency != s.referrals.Currency && s.referrals.Currency != "" &&
		slices.ContainsFunc(s.users, func(u *User) bool { return u.ReferralEarnedCents > 0 }) {
		if settings.Currency != "" {
			return billing.ReferralSettings{}, fmt.Errorf("%w: currency must stay %s, as rewards were already granted in it",
				billing.ErrInvalid, s.referrals.Currency)
		}
		settings.Currency = s.referrals.Currency // the client has not seen the first reward yet
	}
	s.referrals = settings
	s.record("referral_settings.update", "referral_settings", "", actor, map[string]any{
		"enabled": settings.Enabled, "signup_bonus_cents": settings.SignupBonusCents, "revenue_share_pct": settings.RevenueSharePct,
		"tiers": settings.Tiers, "credit_to_balance": settings.CreditToBalance, "currency": settings.Currency})
	return settings, nil
}

// ReferrerStats is the ReferrerStats schema of api/openapi.yaml.
type ReferrerStats struct {
	UserID                    string `json:"user_id"`
	Username                  string `json:"username"`
	ReferralCount             int    `json:"referral_count"`
	TierName                  string `json:"tier_name"` // empty below the first tier
	EffectiveSignupBonusCents int64  `json:"effective_signup_bonus_cents"`
	EffectiveRevenueSharePct  int    `json:"effective_revenue_share_pct"`
	EarnedCents               int64  `json:"earned_cents"`
}

// ReferralStats is the ReferralStats schema of api/openapi.yaml.
type ReferralStats struct {
	Enabled           bool            `json:"enabled"`
	Currency          string          `json:"currency"` // empty if there are neither rewards nor plans
	TotalReferrals    int             `json:"total_referrals"`
	TotalAwardedCents int64           `json:"total_awarded_cents"`
	Referrers         []ReferrerStats `json:"referrers"` // highest earnings first, never nil
}

// ReferralStats returns the result of the program for all users who have referred somebody.
func (s *MemoryStore) ReferralStats() ReferralStats {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := ReferralStats{Enabled: s.referrals.Enabled, Currency: s.referralCurrency(), Referrers: []ReferrerStats{}}
	counts := make(map[string]int) // one pass instead of referralCount for each user
	for _, u := range s.users {
		if u.ReferredByUserID != "" {
			counts[u.ReferredByUserID]++
			out.TotalReferrals++
		}
	}
	for _, u := range s.users {
		out.TotalAwardedCents += u.ReferralEarnedCents
		n := counts[u.ID]
		if n == 0 && u.ReferralEarnedCents == 0 {
			continue
		}
		level := s.referrals.Level(n)
		out.Referrers = append(out.Referrers, ReferrerStats{
			UserID: u.ID, Username: u.Username, ReferralCount: n, TierName: level.TierName,
			EffectiveSignupBonusCents: level.SignupBonusCents, EffectiveRevenueSharePct: level.RevenueSharePct,
			EarnedCents: u.ReferralEarnedCents,
		})
	}
	slices.SortFunc(out.Referrers, func(a, b ReferrerStats) int {
		return cmp.Or(cmp.Compare(b.EarnedCents, a.EarnedCents), cmp.Compare(b.ReferralCount, a.ReferralCount), strings.Compare(a.Username, b.Username))
	})
	return out
}

// ----- Telegram -----

// ReferralSummary implements tgbot.ReferralBackend. For users who must see nothing about payments,
// the program looks as if it were off.
func (b *TelegramBackend) ReferralSummary(_ context.Context, telegramID int64) (tgbot.ReferralSummary, error) {
	s := b.store
	s.mu.RLock()
	defer s.mu.RUnlock()
	u, err := b.sender(telegramID)
	if err != nil {
		return tgbot.ReferralSummary{}, err
	}
	if !s.referrals.Enabled || s.policyFor(u.ID).HideBilling {
		return tgbot.ReferralSummary{}, nil
	}
	n := s.referralCount(u.ID)
	level := s.referrals.Level(n)
	out := tgbot.ReferralSummary{
		Enabled: true, LevelName: level.TierName, Referrals: n, SignupBonusCents: level.SignupBonusCents,
		RevenueSharePct: level.RevenueSharePct, EarnedCents: u.ReferralEarnedCents, Currency: s.referralCurrency(),
	}
	if next, ok := s.referrals.NextTier(n); ok {
		out.NextLevelName, out.NextLevelIn = next.Name, next.MinReferrals-n
	}
	return out, nil
}

// ----- Endpoints -----

func (s *server) getReferralSettings(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.Store.ReferralSettings())
}

func (s *server) updateReferralSettings(w http.ResponseWriter, r *http.Request) {
	// Missing fields keep their value: a client that does not know one must not reset it.
	var req struct {
		Enabled          *bool                   `json:"enabled"`
		SignupBonusCents *int64                  `json:"signup_bonus_cents"`
		RevenueSharePct  *int                    `json:"revenue_share_pct"`
		Tiers            *[]billing.ReferralTier `json:"tiers"`
		CreditToBalance  *bool                   `json:"credit_to_balance"`
		Currency         *string                 `json:"currency"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	settings, err := s.Store.UpdateReferralSettings(func(c *billing.ReferralSettings) {
		assign(&c.Enabled, req.Enabled)
		assign(&c.SignupBonusCents, req.SignupBonusCents)
		assign(&c.RevenueSharePct, req.RevenueSharePct)
		assign(&c.Tiers, req.Tiers)
		assign(&c.CreditToBalance, req.CreditToBalance)
		assign(&c.Currency, req.Currency)
	}, s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, settings)
}

func (s *server) getReferralStats(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.Store.ReferralStats())
}
