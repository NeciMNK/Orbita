package billing

// This file holds the rules of the referral program: what an owner can configure, which level a
// referrer has reached, and what a payment of a referred user is worth.
//
// Data flow: internal/api counts the referred users, asks Level for the current rates, and books
// the reward on the referrer. Nothing here changes an account or knows who invited whom.

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// MaxReferralTiers bounds the levels of the program.
	MaxReferralTiers = 20
	// MaxReferralEvents bounds the log of rewards in the state file, which is written as a whole
	// after every change. The totals of the referrers do not depend on it.
	MaxReferralEvents = 1000

	maxMinReferrals = 1_000_000
)

// ReferralTier is a level that a referrer reaches with a number of referred users. Its rates
// replace the base rates of ReferralSettings; they are not added to them.
type ReferralTier struct {
	Name             string `json:"name"`
	MinReferrals     int    `json:"min_referrals"`
	SignupBonusCents int64  `json:"signup_bonus_cents"`
	RevenueSharePct  int    `json:"revenue_share_pct"`
}

// ReferralSettings is the ReferralSettings schema of api/openapi.yaml. Use DefaultReferralSettings
// for a new value, since CreditToBalance is on by default.
type ReferralSettings struct {
	// Enabled turns rewards on. Who invited whom is recorded either way, so that the levels are
	// right when the program starts later.
	Enabled bool `json:"enabled"`
	// SignupBonusCents is the reward for each new referred user, below the first tier.
	SignupBonusCents int64 `json:"signup_bonus_cents"`
	// RevenueSharePct is the share of each net payment of a referred user, below the first tier.
	RevenueSharePct int `json:"revenue_share_pct"`
	// Tiers are sorted by MinReferrals and never nil. The slice is replaced as a whole and never
	// changed, so copies of the settings may share it.
	Tiers []ReferralTier `json:"tiers"`
	// CreditToBalance adds rewards to the credit that the next paid purchase uses up.
	CreditToBalance bool `json:"credit_to_balance"`
	// Currency is that of all rewards, because amounts are never converted. Empty means that the
	// first reward decides.
	Currency string `json:"currency"`
}

// DefaultReferralSettings returns the settings of a panel that has never configured the program.
func DefaultReferralSettings() ReferralSettings {
	return ReferralSettings{CreditToBalance: true, Tiers: []ReferralTier{}}
}

// Normalize checks the settings and returns them with sorted tiers. The receiver stays as it is.
func (s ReferralSettings) Normalize() (ReferralSettings, error) {
	if err := checkRates("", s.SignupBonusCents, s.RevenueSharePct); err != nil {
		return s, err
	}
	if s.Currency != "" && !ValidCurrency(s.Currency) {
		return s, fmt.Errorf("%w: currency must be a three-letter upper-case code", ErrInvalid)
	}
	if len(s.Tiers) > MaxReferralTiers {
		return s, fmt.Errorf("%w: there can be at most %d tiers", ErrInvalid, MaxReferralTiers)
	}
	s.Tiers = append([]ReferralTier{}, s.Tiers...) // never null in JSON, and not shared with the caller
	slices.SortStableFunc(s.Tiers, func(a, b ReferralTier) int { return cmp.Compare(a.MinReferrals, b.MinReferrals) })
	for i, t := range s.Tiers {
		switch {
		case t.Name == "" || !printable(t.Name) || strings.TrimSpace(t.Name) != t.Name || utf8.RuneCountInString(t.Name) > maxNameLength:
			return s, fmt.Errorf("%w: the name of a tier must be 1-%d printable characters without surrounding spaces", ErrInvalid, maxNameLength)
		case t.MinReferrals < 1 || t.MinReferrals > maxMinReferrals:
			return s, fmt.Errorf("%w: min_referrals must be between 1 and %d", ErrInvalid, maxMinReferrals)
		case i > 0 && s.Tiers[i-1].MinReferrals == t.MinReferrals:
			// Only one of the two could ever apply, and which one would be an accident.
			return s, fmt.Errorf("%w: two tiers start at %d referrals", ErrInvalid, t.MinReferrals)
		}
		if err := checkRates("tier "+t.Name+": ", t.SignupBonusCents, t.RevenueSharePct); err != nil {
			return s, err
		}
	}
	return s, nil
}

func checkRates(where string, bonusCents int64, sharePct int) error {
	if bonusCents < 0 || bonusCents > MaxAmountCents {
		return fmt.Errorf("%w: %ssignup_bonus_cents must be between 0 and %d", ErrInvalid, where, int64(MaxAmountCents))
	}
	if sharePct < 0 || sharePct > 100 {
		return fmt.Errorf("%w: %srevenue_share_pct must be between 0 and 100", ErrInvalid, where)
	}
	return nil
}

// ReferralLevel is what applies to a referrer now.
type ReferralLevel struct {
	TierName         string // empty below the first tier
	SignupBonusCents int64
	RevenueSharePct  int
}

// Level returns the highest tier that a number of referred users reaches, or the base rates. It
// requires normalized settings.
func (s ReferralSettings) Level(referrals int) ReferralLevel {
	for _, t := range slices.Backward(s.Tiers) {
		if referrals >= t.MinReferrals {
			return ReferralLevel{t.Name, t.SignupBonusCents, t.RevenueSharePct}
		}
	}
	return ReferralLevel{"", s.SignupBonusCents, s.RevenueSharePct}
}

// NextTier returns the tier after the current level, if there is one. It requires normalized
// settings.
func (s ReferralSettings) NextTier(referrals int) (ReferralTier, bool) {
	i := slices.IndexFunc(s.Tiers, func(t ReferralTier) bool { return t.MinReferrals > referrals })
	if i < 0 {
		return ReferralTier{}, false
	}
	return s.Tiers[i], true
}

// Share returns the reward for a payment, rounded down. A valid net amount cannot overflow.
func (l ReferralLevel) Share(netCents int64) int64 {
	return netCents * int64(l.RevenueSharePct) / 100
}

// ReferralEventKind tells what a reward was for.
type ReferralEventKind string

// Kinds of referral events.
const (
	ReferralSignup  ReferralEventKind = "signup"
	ReferralPayment ReferralEventKind = "payment"
)

// ReferralEvent is one reward. It is history: accounts named in it may have been deleted since.
type ReferralEvent struct {
	ID             string            `json:"id"`
	Kind           ReferralEventKind `json:"kind"`
	ReferrerID     string            `json:"referrer_id"`
	ReferredUserID string            `json:"referred_user_id"`
	AmountCents    int64             `json:"amount_cents"`
	Currency       string            `json:"currency"`
	TierName       string            `json:"tier_name,omitempty"`
	// EntryID is the ledger entry of the payment. At most one event has it.
	EntryID string `json:"entry_id,omitempty"`
	// Credited is whether the reward was added to the credit of the referrer.
	Credited  bool      `json:"credited"`
	CreatedAt time.Time `json:"created_at"`
}

// AppendReferralEvent returns the log with one more event and without the oldest ones beyond
// MaxReferralEvents.
func AppendReferralEvent(events []ReferralEvent, e ReferralEvent) []ReferralEvent {
	events = append(events, e)
	return events[max(0, len(events)-MaxReferralEvents):]
}
