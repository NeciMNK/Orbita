package billing

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestQuote(t *testing.T) {
	plan := Plan{PriceCents: 500, Currency: "EUR", DurationDays: 90, SpeedTierID: "included"}
	for _, tt := range []struct {
		tier      string
		surcharge int64
		total     int64
	}{{"", 100, 500}, {"included", 100, 500}, {"fast", 100, 800}, {"fast", 0, 500}} {
		if got := QuoteTerm(plan, tt.tier, tt.surcharge); got.TotalCents != tt.total {
			t.Errorf("%q with %d: got %+v, want %d", tt.tier, tt.surcharge, got, tt.total)
		}
	}
	plan.DurationDays = 1
	if got := QuoteTerm(plan, "fast", 100); got.SurchargeCents != 4 {
		t.Errorf("a fraction must be rounded up, got %d", got.SurchargeCents)
	}
	free := Plan{Currency: "EUR", IsFreePlan: true} // perpetual
	if got := QuoteTerm(free, "fast", 100); got.TotalCents != 0 || got.DurationDays != 0 {
		t.Errorf("perpetual plan: got %+v", got)
	} else if _, err := got.DaysFor(5); !errors.Is(err, ErrInvalid) {
		t.Errorf("perpetual plan: a payment buys days: %v", err)
	}
	q := Quote{DurationDays: 30, TotalCents: 500}
	for amount, want := range map[int64]int{500: 30, 1000: 60, 250: 15, 499: 29, 1: 0, MaxAmountCents: maxDurationDays} {
		if got, err := q.DaysFor(amount); err != nil || got != want {
			t.Errorf("DaysFor(%d) = %d (%v), want %d", amount, got, err, want)
		}
	}
	if _, err := (Quote{DurationDays: 30}).DaysFor(5); !errors.Is(err, ErrInvalid) {
		t.Errorf("free plan: got %v", err)
	}
}

func TestExternalRefIsUnique(t *testing.T) {
	var l Ledger
	e := LedgerEntry{ID: "1", Kind: KindIncome, AmountCents: 5, Currency: "EUR", ExternalRef: "pay_1"}
	if err := l.AddEntry(e); err != nil {
		t.Fatal(err)
	}
	if err := l.AddEntry(e); !errors.Is(err, ErrDuplicateRef) {
		t.Errorf("got %v", err)
	}
	if _, totals := l.Summary(10); totals[0].IncomeCents != 5 {
		t.Errorf("counted twice: %+v", totals)
	}
	var restored Ledger
	if err := restored.Restore(l.Export()); err != nil {
		t.Fatal(err)
	}
	if got, ok := restored.EntryByRef("pay_1"); !ok || got.ID != "1" {
		t.Errorf("after a restart: got %+v, %v", got, ok)
	}
	e.ExternalRef = "a b"
	if err := l.AddEntry(e); !errors.Is(err, ErrInvalid) {
		t.Errorf("got %v", err)
	}
}

func TestTrafficHistory(t *testing.T) {
	var h TrafficHistory
	now := time.Date(2030, 1, 15, 0, 0, 0, 0, time.UTC)
	h.Archive("u", "2030-01", 1, 2, now)
	h.Archive("u", "2029-12", 5, 5, now)
	h.Archive("u", "2030-01", 10, 20, now)
	want := []TrafficPeriod{
		{PeriodYM: "2030-01", UploadBytes: 11, DownloadBytes: 22, TotalBytes: 33, ArchivedAt: now},
		{PeriodYM: "2029-12", UploadBytes: 5, DownloadBytes: 5, TotalBytes: 10, ArchivedAt: now},
	}
	if got := h.List("u"); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
	if got := h.List("x"); got == nil || len(got) != 0 {
		t.Errorf("unknown user: got %v", got)
	}
	var restored TrafficHistory
	if err := restored.Restore(h.Export()); err != nil || !reflect.DeepEqual(restored.List("u"), want) {
		t.Errorf("after a restart: %+v (%v)", restored.List("u"), err)
	}
	for i := range 50 {
		h.Archive("u", PeriodOf(now.AddDate(0, i, 0)), 1, 1, now)
	}
	if got := h.List("u"); len(got) != maxPeriods || got[0].PeriodYM != "2034-02" {
		t.Errorf("got %d periods, newest %s", len(got), got[0].PeriodYM)
	}
	for _, bad := range [][]UserTrafficPeriod{
		{{UserID: "u", TrafficPeriod: TrafficPeriod{PeriodYM: "2030-13"}}},
		{{UserID: "", TrafficPeriod: TrafficPeriod{PeriodYM: "2030-01"}}},
		{{UserID: "u", TrafficPeriod: TrafficPeriod{PeriodYM: "2030-01"}}, {UserID: "u", TrafficPeriod: TrafficPeriod{PeriodYM: "2030-01"}}},
	} {
		if err := restored.Restore(bad); err == nil {
			t.Errorf("%+v was accepted", bad)
		}
	}
}
