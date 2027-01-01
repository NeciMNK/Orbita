package api

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/NeciMNK/orbita/internal/billing"
)

func TestServerCosts(t *testing.T) {
	p := newPanel(t)
	node := p.addNode("n1", "NL")
	if body := p.do("GET", "/ledger/servers", "").Body.String(); body != `{"servers":[],"monthly_totals":[]}` {
		t.Errorf("an empty list rendered as %s", body)
	}
	created := call[billing.ServerCost](p.testAPI, "POST", "/ledger/servers", fmt.Sprintf(
		`{"name":"Main","node_id":%q,"monthly_cost_cents":1000,"currency":"EUR","billing_day":1,
		"term_discounts":[{"min_months":3,"discount_pct":5}]}`, strings.ToUpper(node)), http.StatusCreated)
	if !uuidPattern.MatchString(created.ID) || created.NodeID != node || created.NextPaymentDate == "" {
		t.Errorf("unexpected server: %+v", created)
	}
	call[billing.ServerCost](p.testAPI, "POST", "/ledger/servers", `{"name":"Spare","monthly_cost_cents":250,"currency":"EUR","billing_day":31}`, http.StatusCreated)
	path := "/ledger/servers/" + created.ID
	type payment struct {
		Server billing.ServerCost
		Entry  billing.LedgerEntry
	}
	paid := call[payment](p.testAPI, "POST", path+"/pay", `{"months":3}`, http.StatusCreated)
	if paid.Entry.AmountCents != 2850 || paid.Entry.Kind != billing.KindExpense || paid.Server.LastTermMonths != 3 || paid.Server.PaidThrough == "" {
		t.Errorf("unexpected payment: %+v", paid)
	}
	call[payment](p.testAPI, "POST", path+"/pay", `{"months":1,"paid_amount_cents":900,"note":"n"}`, http.StatusCreated)

	// What an update leaves out stays, in particular the schedule.
	updated := call[billing.ServerCost](p.testAPI, "PUT", path, `{"monthly_cost_cents":1200}`, http.StatusOK)
	if updated.MonthlyCostCents != 1200 || updated.Name != "Main" || updated.PaidThrough == "" || len(updated.TermDiscounts) != 1 {
		t.Errorf("unexpected server: %+v", updated)
	}
	ledger := call[ledgerSummary](p.testAPI, "GET", "/ledger", "", http.StatusOK)
	if len(ledger.Entries) != 2 || ledger.Totals[0].ExpenseCents != 3750 ||
		!reflect.DeepEqual(ledger.MonthlyServerCosts, []billing.ServerTotal{{Currency: "EUR", MonthlyCents: 1450}}) {
		t.Errorf("unexpected ledger: %+v", ledger)
	}

	list := call[serverCostList](p.testAPI, "GET", "/ledger/servers", "", http.StatusOK)
	if got := call[serverCostList](p.restart().testAPI, "GET", "/ledger/servers", "", http.StatusOK); !reflect.DeepEqual(got, list) {
		t.Errorf("after a restart: got %+v, want %+v", got, list)
	}

	p.wantError("POST", "/ledger/servers", `{"name":"X"}`, http.StatusBadRequest)
	p.wantError("PUT", path, fmt.Sprintf(`{"node_id":%q}`, unknownID), http.StatusBadRequest)
	p.wantError("PUT", "/ledger/servers/"+unknownID, `{}`, http.StatusNotFound)
	p.wantError("POST", path+"/pay", `{"months":0}`, http.StatusBadRequest)
	p.wantError("POST", path+"/pay", `{"months":1,"paid_amount_cents":0}`, http.StatusBadRequest)
	call[map[string]string](p.testAPI, "DELETE", path, "", http.StatusOK)
	p.wantError("POST", path+"/pay", `{"months":1}`, http.StatusNotFound)
}

// TestServerCostsDomain checks the kind of a cost from the request to the state file.
func TestServerCostsDomain(t *testing.T) {
	p := newPanel(t)
	domain := call[billing.ServerCost](p.testAPI, "POST", "/ledger/servers",
		`{"kind":"domain","name":"example.com","monthly_cost_cents":125,"currency":"EUR","billing_day":1}`, http.StatusCreated)
	if domain.Kind != billing.CostKindDomain || domain.NodeID != "" {
		t.Errorf("unexpected domain: %+v", domain)
	}
	server := call[billing.ServerCost](p.testAPI, "POST", "/ledger/servers",
		`{"name":"Main","monthly_cost_cents":1000,"currency":"EUR","billing_day":1}`, http.StatusCreated)
	if server.Kind != billing.CostKindServer {
		t.Errorf("a missing kind became %q", server.Kind)
	}
	path := "/ledger/servers/" + domain.ID
	paid := call[struct {
		Server billing.ServerCost
		Entry  billing.LedgerEntry
	}](p.testAPI, "POST", path+"/pay", `{"months":12}`, http.StatusCreated)
	if paid.Entry.AmountCents != 1500 || paid.Entry.Kind != billing.KindExpense || paid.Server.LastTermMonths != 12 {
		t.Errorf("unexpected payment: %+v", paid)
	}
	// Clients that do not know the kind leave it out and must not turn the domain into a server.
	if got := call[billing.ServerCost](p.testAPI, "PUT", path, `{"name":"example.org"}`, http.StatusOK); got.Kind != billing.CostKindDomain {
		t.Errorf("an update changed the kind: %+v", got)
	}
	list := call[serverCostList](p.testAPI, "GET", "/ledger/servers", "", http.StatusOK)
	if !reflect.DeepEqual(list.MonthlyTotals, []billing.ServerTotal{{Currency: "EUR", MonthlyCents: 1125}}) {
		t.Errorf("unexpected totals: %+v", list.MonthlyTotals)
	}
	if got := call[serverCostList](p.restart().testAPI, "GET", "/ledger/servers", "", http.StatusOK); !reflect.DeepEqual(got, list) {
		t.Errorf("after a restart: got %+v, want %+v", got, list)
	}
	p.wantError("PUT", path, `{"kind":"vps"}`, http.StatusBadRequest)
}

// TestNetAmountOfPayment checks that the term follows from what the client paid, while the ledger
// counts what arrived.
func TestNetAmountOfPayment(t *testing.T) {
	a := newTestAPI(t)
	_, paid := a.addPlans("")
	user := a.addUser("alice", StatusActive, inDays(0))
	events := recordEvents(a.store)
	body := func(ref, extra string) string {
		return fmt.Sprintf(`{"external_ref":%q,"user_id":%q,"plan_id":%q,"amount_cents":1000,"currency":"EUR"%s}`, ref, user, paid.ID, extra)
	}
	for _, net := range []string{"0", "-1", "1001"} {
		a.wantError("POST", "/billing/payments", body("r1", `,"net_amount_cents":`+net), http.StatusBadRequest)
	}
	got := call[PaymentResult](a, "POST", "/billing/payments", body("r1", `,"net_amount_cents":960`), http.StatusCreated)
	if e := got.Entry; e.AmountCents != 960 || e.GrossAmountCents != 1000 || e.TermDays != 60 || !got.User.ExpireAt.Equal(testNow.AddDate(0, 0, 60)) {
		t.Errorf("unexpected result: %+v", got)
	}
	if last := (*events)[len(*events)-1]; !strings.Contains(last, `"amount_cents":1000`) || !strings.Contains(last, `"net_amount_cents":960`) {
		t.Errorf("unexpected event: %s", last)
	}
	// A provider repeats its notification, with or without the net amount.
	for _, extra := range []string{"", `,"net_amount_cents":960`} {
		if again := call[PaymentResult](a, "POST", "/billing/payments", body("r1", extra), http.StatusOK); !again.Duplicate || again.Entry.ID != got.Entry.ID {
			t.Errorf("unexpected repetition: %+v", again)
		}
	}
	a.wantError("POST", "/billing/payments", body("r1", `,"net_amount_cents":950`), http.StatusConflict)

	if e := call[PaymentResult](a, "POST", "/billing/payments", body("r2", ""), http.StatusCreated).Entry; e.AmountCents != 1000 || e.GrossAmountCents != 1000 {
		t.Errorf("without a net amount: %+v", e)
	}
	if totals := call[ledgerSummary](a, "GET", "/ledger", "", http.StatusOK).Totals; totals[0].IncomeCents != 1960 {
		t.Errorf("unexpected totals: %+v", totals)
	}
}
