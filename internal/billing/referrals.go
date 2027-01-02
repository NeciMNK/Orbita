package billing

// This file holds the rules of the referral program: what an owner can configure, which level a
// referrer has reached, and what a payment of a referred user is worth, also for the referrers
// further up the chain.
//
// Data flow: internal/api walks up the chain of referrers, counts the referred users of each, asks
// Level for the current rates, and books the rewards. Nothing here changes an account or knows who
// invited whom.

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
	// MaxReferralDepth bounds how many referrers in a row one payment or signup can reward.
	MaxReferralDepth = 5

	maxMinReferrals = 1_000_000
)

// ReferralTier is a level that a referrer reaches with a number of referred users. Its rates
// replace the base rates of ReferralSettings; they are not added to them.
type ReferralTier struct {
	Name             string `json:"name"`
	MinReferrals     int    `json:"min_referrals"`
	SignupBonusCents int64  `json:"signup_bonus_cents"`
	RevenueSharePct  int    `json:"revenue_share_pct"`
	// SubReferralPct replaces the base rate unless it is nil. It is a pointer because tiers saved
	// before chains existed lack it, and these must follow the base rate instead of turning it off.
	SubReferralPct *int `json:"sub_referral_pct,omitempty"`
}

// ReferralSettings is the ReferralSettings schema of api/openapi.yaml. Use DefaultReferralSettings
// for a new value, since CreditToBalance is on and MaxDepth is 1 by default.
type ReferralSettings struct {
	// Enabled turns rewards on. Who invited whom is recorded either way, so that the levels are
	// right when the program starts later.
	Enabled bool `json:"enabled"`
	// SignupBonusCents is the reward for each new referred user, below the first tier.
	SignupBonusCents int64 `json:"signup_bonus_cents"`
	// RevenueSharePct is the share of each net payment of a referred user, below the first tier.
	RevenueSharePct int `json:"revenue_share_pct"`
	// SubReferralPct is the share of the reward that a referred user earns through their own
	// referrals, unless a tier replaces it. It has no effect while MaxDepth is 1.
	SubReferralPct int `json:"sub_referral_pct"`
	// MaxDepth is how many referrers in a row are rewarded: 1 is the direct referrer alone.
	MaxDepth int `json:"max_depth"`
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
	return ReferralSettings{CreditToBalance: true, MaxDepth: 1, Tiers: []ReferralTier{}}
}

// Normalize checks the settings and returns them with sorted tiers. A MaxDepth of 0 becomes 1, since
// state files from before chains existed lack it. The receiver stays as it is.
func (s ReferralSettings) Normalize() (ReferralSettings, error) {
	if err := checkRates("", s.SignupBonusCents, s.RevenueSharePct, s.SubReferralPct); err != nil {
		return s, err
	}
	if s.MaxDepth == 0 {
		s.MaxDepth = 1
	}
	if s.MaxDepth < 1 || s.MaxDepth > MaxReferralDepth {
		return s, fmt.Errorf("%w: max_depth must be between 1 and %d", ErrInvalid, MaxReferralDepth)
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
		sub := 0
		if t.SubReferralPct != nil {
			sub = *t.SubReferralPct
		}
		if err := checkRates("tier "+t.Name+": ", t.SignupBonusCents, t.RevenueSharePct, sub); err != nil {
			return s, err
		}
	}
	return s, nil
}

func checkRates(where string, bonusCents int64, sharePct, subPct int) error {
	if bonusCents < 0 || bonusCents > MaxAmountCents {
		return fmt.Errorf("%w: %ssignup_bonus_cents must be between 0 and %d", ErrInvalid, where, int64(MaxAmountCents))
	}
	if sharePct < 0 || sharePct > 100 {
		return fmt.Errorf("%w: %srevenue_share_pct must be between 0 and 100", ErrInvalid, where)
	}
	if subPct < 0 || subPct > 100 {
		return fmt.Errorf("%w: %ssub_referral_pct must be between 0 and 100", ErrInvalid, where)
	}
	return nil
}

// ReferralLevel is what applies to a referrer now.
type ReferralLevel struct {
	TierName         string // empty below the first tier
	SignupBonusCents int64
	RevenueSharePct  int
	SubReferralPct   int // 0 while only direct referrers are rewarded
}

// Level returns the highest tier that a number of referred users reaches, or the base rates. It
// requires normalized settings.
func (s ReferralSettings) Level(referrals int) ReferralLevel {
	level := ReferralLevel{"", s.SignupBonusCents, s.RevenueSharePct, s.SubReferralPct}
	for _, t := range slices.Backward(s.Tiers) {
		if referrals >= t.MinReferrals {
			level.TierName, level.SignupBonusCents, level.RevenueSharePct = t.Name, t.SignupBonusCents, t.RevenueSharePct
			if t.SubReferralPct != nil {
				level.SubReferralPct = *t.SubReferralPct
			}
			break
		}
	}
	if s.MaxDepth < 2 {
		level.SubReferralPct = 0 // statistics and the bot must not promise what is never paid
	}
	return level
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

// SubShare returns the reward for a reward that a referred user has just earned, rounded down.
func (l ReferralLevel) SubShare(rewardCents int64) int64 {
	return rewardCents * int64(l.SubReferralPct) / 100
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
	ID         string            `json:"id"`
	Kind       ReferralEventKind `json:"kind"`
	ReferrerID string            `json:"referrer_id"`
	// ReferredUserID is who signed up or paid, at every depth of the chain.
	ReferredUserID string `json:"referred_user_id"`
	// Depth is the distance between the two: 1 for the direct referrer, 2 for the referrer of that
	// one, and so on.
	Depth       int    `json:"depth"`
	AmountCents int64  `json:"amount_cents"`
	Currency    string `json:"currency"`
	TierName    string `json:"tier_name,omitempty"`
	// EntryID is the ledger entry of the payment. At most one event per
	// depth has it.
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
