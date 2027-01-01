package billing

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var testNow = time.Date(2030, 1, 15, 12, 0, 0, 0, time.UTC)

func TestLedgerTotals(t *testing.T) {
	var l Ledger
	if entries, totals := l.Summary(10); entries == nil || totals == nil || len(entries)+len(totals) != 0 {
		t.Errorf("empty ledger: got %v, %v", entries, totals)
	}
	for i, e := range []LedgerEntry{
		{Kind: KindIncome, AmountCents: 1000, Currency: "USD"},
		{Kind: KindIncome, AmountCents: 250, Currency: "USD"},
		{Kind: KindExpense, AmountCents: 2000, Currency: "USD"},
		{Kind: KindIncome, AmountCents: 500, Currency: "EUR"},
	} {
		e.ID = string(rune('a' + i))
		if err := l.AddEntry(e); err != nil {
			t.Fatal(err)
		}
	}
	entries, totals := l.Summary(2)
	if len(entries) != 2 || entries[0].ID != "d" || entries[1].ID != "c" {
		t.Errorf("want the two newest entries, got %+v", entries)
	}
	// The totals cover all entries, not only the listed ones.
	want := []Total{{"EUR", 500, 0, 500}, {"USD", 1250, 2000, -750}}
	if len(totals) != 2 || totals[0] != want[0] || totals[1] != want[1] {
		t.Errorf("got %+v, want %+v", totals, want)
	}
}

func TestValidation(t *testing.T) {
	plan := Plan{Name: "Monthly", PriceCents: 500, Currency: "EUR", DurationDays: 30}
	if err := plan.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Plan){
		"no name":        func(p *Plan) { p.Name = "" },
		"spaces":         func(p *Plan) { p.Name = " a" },
		"negative price": func(p *Plan) { p.PriceCents = -1 },
		"paid free plan": func(p *Plan) { p.IsFreePlan = true },
		"currency":       func(p *Plan) { p.Currency = "eur" },
		"no duration":    func(p *Plan) { p.DurationDays = 0 },
		"traffic":        func(p *Plan) { p.TrafficLimitBytes = -1 },
	} {
		p := plan
		change(&p)
		if err := new(Ledger).AddPlan(p); !errors.Is(err, ErrInvalid) {
			t.Errorf("plan with %s: got %v", name, err)
		}
	}
	if err := (Plan{Name: "FreeForever", PriceCents: 0, Currency: "EUR", DurationDays: 0, IsFreePlan: true}).Validate(); err != nil {
		t.Fatalf("perpetual free plan should be valid: %v", err)
	}
	if err := (Plan{Name: "BadFree", PriceCents: 0, Currency: "EUR", DurationDays: -1, IsFreePlan: true}).Validate(); !errors.Is(err, ErrInvalid) {
		t.Errorf("free plan with negative duration: got %v", err)
	}
	for name, e := range map[string]LedgerEntry{
		"unknown kind": {Kind: "gift", AmountCents: 1, Currency: "EUR"},
		"zero amount":  {Kind: KindIncome, Currency: "EUR"},
		"negative":     {Kind: KindExpense, AmountCents: -1, Currency: "EUR"},
		"too large":    {Kind: KindIncome, AmountCents: MaxAmountCents + 1, Currency: "EUR"},
		"currency":     {Kind: KindIncome, AmountCents: 1},
		"long note":    {Kind: KindIncome, AmountCents: 1, Currency: "EUR", Note: strings.Repeat("a", maxNoteLength+1)},
	} {
		if err := new(Ledger).AddEntry(e); !errors.Is(err, ErrInvalid) {
			t.Errorf("entry with %s: got %v", name, err)
		}
	}
}

func TestPlans(t *testing.T) {
	var l Ledger
	if _, ok := l.FreePlan(); ok {
		t.Error("an empty ledger has a free plan")
	}
	for _, p := range []Plan{
		{ID: "1", Name: "Paid", PriceCents: 1, Currency: "EUR", DurationDays: 30, SpeedTierID: "t"},
		{ID: "2", Name: "Free", Currency: "EUR", DurationDays: 3, IsFreePlan: true},
	} {
		if err := l.AddPlan(p); err != nil {
			t.Fatal(err)
		}
		if err := l.AddPlan(p); !errors.Is(err, ErrNameTaken) {
			t.Errorf("duplicate name: got %v", err)
		}
	}
	if p, ok := l.FreePlan(); !ok || p.ID != "2" {
		t.Errorf("free plan: got %+v", p)
	}
	l.ClearSpeedTier("t")
	if p, _ := l.Plan("1"); p.SpeedTierID != "" {
		t.Error("the plan keeps a deleted speed tier")
	}
	if _, err := l.DeletePlan("1"); err != nil {
		t.Error(err)
	}
	if _, err := l.DeletePlan("1"); !errors.Is(err, ErrPlanNotFound) {
		t.Errorf("second deletion: got %v", err)
	}
}

func TestCreditCooldown(t *testing.T) {
	var p CreditPolicy
	next, err := p.Grant("alice", testNow)
	if err != nil || !next.Equal(testNow.Add(CreditCooldown)) {
		t.Fatalf("first credit: got %v, %v", next, err)
	}
	for _, wait := range []time.Duration{-time.Hour, 0, CreditCooldown - time.Second} {
		if got, err := p.Grant("alice", testNow.Add(wait)); !errors.Is(err, ErrCreditCooldown) || !got.Equal(next) {
			t.Errorf("after %v: got %v, %v", wait, got, err)
		}
	}
	if _, err := p.Grant("bob", testNow); err != nil {
		t.Errorf("another user is blocked: %v", err)
	}
	if _, err := p.Grant("alice", testNow.Add(CreditCooldown)); err != nil {
		t.Errorf("after 30 days: %v", err)
	}
	if _, err := p.Grant("alice", testNow.Add(CreditCooldown+time.Hour)); !errors.Is(err, ErrCreditCooldown) {
		t.Errorf("the second credit starts no cooldown: %v", err)
	}
}

func TestFreePlanOncePerTelegramID(t *testing.T) {
	var g FreePlanGuard
	var granted atomic.Int32
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if g.Claim(42) == nil {
				granted.Add(1)
			}
		}()
	}
	wg.Wait()
	if n := granted.Load(); n != 1 {
		t.Errorf("%d concurrent claims succeeded, want 1", n)
	}
	if err := g.Claim(42); !errors.Is(err, ErrFreePlanUsed) {
		t.Errorf("repeated claim: got %v", err)
	}
	if err := g.Claim(43); err != nil {
		t.Errorf("another account: %v", err)
	}
	for _, id := range []int64{0, -100} {
		if err := g.Claim(id); !errors.Is(err, ErrInvalid) {
			t.Errorf("Telegram ID %d: got %v", id, err)
		}
	}
}
