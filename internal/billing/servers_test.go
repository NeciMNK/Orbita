package billing

import (
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"
)

var serverNow = time.Date(2030, 1, 20, 15, 0, 0, 0, time.UTC)

func testServer() ServerCost {
	return ServerCost{
		ID: "s1", Name: "Node 1", MonthlyCostCents: 1000, Currency: "EUR", BillingDay: 15,
		TermDiscounts: []TermDiscount{{12, 20}, {3, 5}, {6, 10}},
	}
}

func TestServerQuoteTerm(t *testing.T) {
	c, err := testServer().Normalize(serverNow)
	if err != nil {
		t.Fatal(err)
	}
	if c.Kind != CostKindServer {
		t.Errorf("a missing kind became %q", c.Kind)
	}
	for months, want := range map[int]ServerQuote{
		1: {1000, 0, 1000}, 2: {2000, 0, 2000}, 3: {3000, 5, 2850}, 5: {5000, 5, 4750},
		6: {6000, 10, 5400}, 12: {12000, 20, 9600}, 24: {24000, 20, 19200},
	} {
		if got := c.QuoteTerm(months); got != want {
			t.Errorf("%d months: got %+v, want %+v", months, got, want)
		}
	}
	c.MonthlyCostCents = 333 // 999 * 0.95 = 949.05 and 1998 * 0.9 = 1798.2
	if a, b := c.QuoteTerm(3).FinalCents, c.QuoteTerm(6).FinalCents; a != 949 || b != 1798 {
		t.Errorf("got %d and %d", a, b)
	}
}

func TestServerNormalize(t *testing.T) {
	for day, want := range map[int]string{15: "2030-02-15", 20: "2030-01-20", 31: "2030-01-31"} {
		c := testServer()
		c.BillingDay = day
		if got, err := c.Normalize(serverNow); err != nil || got.NextPaymentDate != want {
			t.Errorf("billing day %d: got %s, %v, want %s", day, got.NextPaymentDate, err, want)
		}
	}
	for name, change := range map[string]func(*ServerCost){
		"kind":    func(c *ServerCost) { c.Kind = "vps" },
		"no name": func(c *ServerCost) { c.Name = "" }, "no cost": func(c *ServerCost) { c.MonthlyCostCents = 0 },
		"currency": func(c *ServerCost) { c.Currency = "eur" }, "day 0": func(c *ServerCost) { c.BillingDay = 0 },
		"day 32": func(c *ServerCost) { c.BillingDay = 32 }, "date": func(c *ServerCost) { c.NextPaymentDate = "2030-02-30" },
		"ancient date":          func(c *ServerCost) { c.PaidThrough = "0001-01-01" },
		"same term":             func(c *ServerCost) { c.TermDiscounts = []TermDiscount{{3, 5}, {3, 6}} },
		"longer term with less": func(c *ServerCost) { c.TermDiscounts = []TermDiscount{{3, 10}, {6, 5}} },
		"full discount":         func(c *ServerCost) { c.TermDiscounts = []TermDiscount{{3, 100}} },
	} {
		c := testServer()
		change(&c)
		if _, err := c.Normalize(serverNow); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

// TestServerDomain checks that a domain is paid by the year like a server, but has no node.
func TestServerDomain(t *testing.T) {
	for months, paidThrough := range map[int]string{
		1: "2030-02-19", 12: "2031-01-19", 24: "2032-01-19", 36: "2033-01-19", 48: "2034-01-19", 60: "2035-01-19", MaxTermMonths: "2040-01-19",
	} {
		var l Ledger
		c, err := l.AddServer(ServerCost{
			ID: "d1", Kind: CostKindDomain, Name: "example.com", NodeID: "n1", MonthlyCostCents: 125, Currency: "EUR", BillingDay: 20,
		}, serverNow)
		if err != nil || c.Kind != CostKindDomain || c.NodeID != "" {
			t.Fatalf("unexpected domain: %+v, %v", c, err)
		}
		paid, entry, err := l.PayServer("d1", ServerPayment{EntryID: "e", Months: months}, serverNow)
		if err != nil {
			t.Fatal(err)
		}
		if paid.PaidThrough != paidThrough || paid.LastTermMonths != months || entry.AmountCents != 125*int64(months) {
			t.Errorf("%d months: unexpected payment: %+v, %+v", months, paid, entry)
		}
		if want := fmt.Sprintf("Domain example.com: %d mo., paid through %s", months, paidThrough); entry.Note != want {
			t.Errorf("got note %q, want %q", entry.Note, want)
		}
		// A long term must not change what the domain costs per month.
		if got := l.ServerTotals(); !reflect.DeepEqual(got, []ServerTotal{{"EUR", 125}}) {
			t.Errorf("%d months: unexpected totals: %+v", months, got)
		}
	}
}

func TestPayServer(t *testing.T) {
	for _, tt := range []struct {
		name, next    string
		day           int
		date          string
		months        int
		paid, wantDue string
	}{
		{"early", "2030-02-15", 15, "", 1, "2030-03-14", "2030-03-15"},
		{"on the day", "2030-01-20", 20, "", 3, "2030-04-19", "2030-04-20"},
		{"late keeps the schedule", "2030-01-15", 15, "", 1, "2030-02-14", "2030-02-15"},
		{"late across months", "2029-12-28", 28, "2030-01-02", 1, "2030-01-27", "2030-01-28"},
		{"missed months are skipped", "2029-09-15", 15, "", 1, "2030-02-14", "2030-02-15"},
		{"short month", "2030-01-31", 31, "", 1, "2030-02-27", "2030-02-28"},
		{"back to the long month", "2030-02-28", 31, "", 1, "2030-03-30", "2030-03-31"},
		{"a year", "2030-01-20", 20, "", 12, "2031-01-19", "2031-01-20"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var l Ledger
			c := testServer()
			c.NextPaymentDate, c.BillingDay = tt.next, tt.day
			if _, err := l.AddServer(c, serverNow); err != nil {
				t.Fatal(err)
			}
			got, entry, err := l.PayServer("s1", ServerPayment{EntryID: "e", Date: tt.date, Months: tt.months}, serverNow)
			if err != nil {
				t.Fatal(err)
			}
			if got.PaidThrough != tt.paid || got.NextPaymentDate != tt.wantDue || got.LastTermMonths != tt.months {
				t.Errorf("unexpected server: %+v", got)
			}
			if want := got.QuoteTerm(tt.months).FinalCents; entry.Kind != KindExpense || entry.AmountCents != want || entry.Currency != "EUR" {
				t.Errorf("unexpected entry: %+v", entry)
			}
			if _, totals := l.Summary(1); len(totals) != 1 || totals[0].ExpenseCents != entry.AmountCents {
				t.Errorf("unexpected totals: %+v", totals)
			}
		})
	}
}

func TestPayServerOptions(t *testing.T) {
	var l Ledger
	before, err := l.AddServer(testServer(), serverNow)
	if err != nil {
		t.Fatal(err)
	}
	zero, custom := int64(0), int64(777)
	for name, p := range map[string]ServerPayment{
		"no months": {}, "too many": {Months: MaxTermMonths + 1}, "bad date": {Months: 1, Date: "x"},
		"future": {Months: 1, Date: "2030-01-22"}, "nothing paid": {Months: 1, PaidAmountCents: &zero},
	} {
		if _, _, err := l.PayServer("s1", p, serverNow); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	if entries, _ := l.Summary(1); len(entries) != 0 || !reflect.DeepEqual(l.Servers()[0], before) {
		t.Error("a refused payment changed something")
	}
	if _, _, err := l.PayServer("x", ServerPayment{Months: 1}, serverNow); !errors.Is(err, ErrServerNotFound) {
		t.Errorf("got %v", err)
	}
	_, entry, err := l.PayServer("s1", ServerPayment{Months: 3, Date: "2030-01-05", PaidAmountCents: &custom, Note: "n"}, serverNow)
	if err != nil || entry.AmountCents != 777 || entry.Note != "n" || entry.CreatedAt.Format(time.DateOnly) != "2030-01-05" {
		t.Errorf("unexpected entry: %+v, %v", entry, err)
	}
	if _, err := l.DeleteServer("s1"); err != nil {
		t.Fatal(err)
	}
	if entries, _ := l.Summary(1); len(entries) != 1 || len(l.ServerTotals()) != 0 {
		t.Error("deleting the server must keep its payments and remove its monthly cost")
	}
}

func TestGrossAmount(t *testing.T) {
	e := LedgerEntry{Kind: KindIncome, AmountCents: 90, Currency: "EUR"}
	for gross, ok := range map[int64]bool{0: true, 90: true, 100: true, 89: false, -1: false, MaxAmountCents + 1: false} {
		e.GrossAmountCents = gross
		if err := e.Validate(); (err == nil) != ok {
			t.Errorf("gross %d: got %v", gross, err)
		}
	}
}
