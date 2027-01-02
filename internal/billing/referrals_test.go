package billing

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func testTiers() []ReferralTier { // not sorted on purpose
	return []ReferralTier{{"Gold", 10, 300, 20}, {"Bronze", 1, 100, 5}, {"Silver", 5, 0, 10}}
}

func TestReferralSettingsNormalize(t *testing.T) {
	if got, err := (ReferralSettings{}).Normalize(); err != nil || got.Tiers == nil {
		t.Errorf("the zero value: %+v, %v", got, err)
	}
	if d := DefaultReferralSettings(); d.Enabled || !d.CreditToBalance || d.SignupBonusCents != 0 || d.RevenueSharePct != 0 {
		t.Errorf("unexpected defaults: %+v", d)
	}
	in := ReferralSettings{Tiers: testTiers(), Currency: "RUB"}
	got, err := in.Normalize()
	if err != nil || got.Tiers[0].Name != "Bronze" || got.Tiers[1].Name != "Silver" || got.Tiers[2].Name != "Gold" {
		t.Errorf("not sorted: %+v, %v", got, err)
	}
	if !slices.Equal(in.Tiers, testTiers()) {
		t.Errorf("the input was changed: %+v", in.Tiers)
	}

	tier := func(change func(*ReferralTier)) ReferralSettings {
		ok := ReferralTier{Name: "A", MinReferrals: 1}
		change(&ok)
		return ReferralSettings{Tiers: []ReferralTier{ok}}
	}
	many := make([]ReferralTier, MaxReferralTiers+1)
	for i := range many {
		many[i] = ReferralTier{Name: "A", MinReferrals: i + 1}
	}
	if _, err := (ReferralSettings{Tiers: many[:MaxReferralTiers]}).Normalize(); err != nil {
		t.Errorf("the highest number of tiers: %v", err)
	}
	for name, s := range map[string]ReferralSettings{
		"bonus": {SignupBonusCents: -1}, "high bonus": {SignupBonusCents: MaxAmountCents + 1},
		"share": {RevenueSharePct: -1}, "high share": {RevenueSharePct: 101}, "currency": {Currency: "rub"}, "too many": {Tiers: many},
		"same start": {Tiers: []ReferralTier{{Name: "A", MinReferrals: 2}, {Name: "B", MinReferrals: 2}}},
		"no name":    tier(func(t *ReferralTier) { t.Name = "" }),
		"spaces":     tier(func(t *ReferralTier) { t.Name = " A" }),
		"control":    tier(func(t *ReferralTier) { t.Name = "A\n" }),
		"long name":  tier(func(t *ReferralTier) { t.Name = strings.Repeat("я", maxNameLength+1) }),
		"start":      tier(func(t *ReferralTier) { t.MinReferrals = 0 }),
		"tier bonus": tier(func(t *ReferralTier) { t.SignupBonusCents = -1 }),
		"tier share": tier(func(t *ReferralTier) { t.RevenueSharePct = 101 }),
	} {
		if _, err := s.Normalize(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestReferralLevels(t *testing.T) {
	s, err := ReferralSettings{SignupBonusCents: 50, RevenueSharePct: 1, Tiers: testTiers()}.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		referrals int
		want      ReferralLevel
		next      string
	}{
		{0, ReferralLevel{"", 50, 1}, "Bronze"},
		{1, ReferralLevel{"Bronze", 100, 5}, "Silver"},
		{4, ReferralLevel{"Bronze", 100, 5}, "Silver"},
		{5, ReferralLevel{"Silver", 0, 10}, "Gold"}, // a 0 replaces the base rate, too
		{10, ReferralLevel{"Gold", 300, 20}, ""},
		{999, ReferralLevel{"Gold", 300, 20}, ""},
	} {
		if got := s.Level(tt.referrals); got != tt.want {
			t.Errorf("level of %d: got %+v, want %+v", tt.referrals, got, tt.want)
		}
		if next, ok := s.NextTier(tt.referrals); next.Name != tt.next || ok != (tt.next != "") {
			t.Errorf("after %d: got %+v, %t", tt.referrals, next, ok)
		}
	}
}

func TestReferralShare(t *testing.T) {
	for _, tt := range []struct {
		net  int64
		pct  int
		want int64
	}{{1000, 10, 100}, {999, 10, 99}, {9, 10, 0}, {1000, 0, 0}, {MaxAmountCents, 100, MaxAmountCents}} {
		if got := (ReferralLevel{RevenueSharePct: tt.pct}).Share(tt.net); got != tt.want {
			t.Errorf("%d%% of %d: got %d, want %d", tt.pct, tt.net, got, tt.want)
		}
	}
}

func TestReferralEventsAreBounded(t *testing.T) {
	var events []ReferralEvent
	for i := range MaxReferralEvents + 5 {
		events = AppendReferralEvent(events, ReferralEvent{AmountCents: int64(i)})
	}
	if len(events) != MaxReferralEvents || events[0].AmountCents != 5 || events[len(events)-1].AmountCents != MaxReferralEvents+4 {
		t.Errorf("got %d events from %d", len(events), events[0].AmountCents)
	}
}
