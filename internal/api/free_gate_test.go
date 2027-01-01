package api

// Tests of the protection of the free plan: what a new Telegram user is told under each gate, how
// admins decide, and that a deposit counts towards exactly one purchase.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/NeciMNK/orbita/internal/billing"
	"github.com/NeciMNK/orbita/internal/tgbot"
)

// setGate saves a gate with a deposit of 2.00 EUR through the API.
func (a *testAPI) setGate(gate string) {
	a.t.Helper()
	got := call[BillingSettings](a, "PUT", "/billing/settings", fmt.Sprintf(
		`{"auto_downgrade_free":false,"remind_days_before":0,"free_plan_gate":%q,"free_plan_deposit_cents":200,"free_plan_deposit_currency":"EUR"}`, gate), http.StatusOK)
	if got.FreePlanGate != gate || got.FreePlanDepositCents != 200 || got.FreePlanDepositCurrency != "EUR" {
		a.t.Fatalf("unexpected settings: %+v", got)
	}
}

// start sends /start and returns the refusal, or "" if the free plan was issued.
func (a *testAPI) start(telegramID int64, code string) string {
	a.t.Helper()
	_, created, err := NewTelegramBackend(a.store, "").Start(context.Background(), telegramID, "@name", code)
	var refusal tgbot.UserError
	if err != nil && !errors.As(err, &refusal) || created != (err == nil) {
		a.t.Fatalf("got created %t, %v", created, err)
	}
	return string(refusal)
}

func (a *testAPI) requests() []FreePlanRequest {
	a.t.Helper()
	return call[[]FreePlanRequest](a, "GET", "/billing/free-requests", "", http.StatusOK)
}

// deposit confirms a deposit of 2.00 EUR and returns the result.
func (a *testAPI) deposit(telegramID int64, ref string, status int) DepositResult {
	a.t.Helper()
	return call[DepositResult](a, "POST", "/billing/free-deposit", fmt.Sprintf(
		`{"telegram_id":%d,"amount_cents":200,"net_amount_cents":190,"currency":"EUR","external_ref":%q}`, telegramID, ref), status)
}

func (a *testAPI) lastAudit(action string) map[string]any {
	a.t.Helper()
	for _, e := range a.store.RecentAudit(100) {
		if e.Action == action {
			return e.Payload
		}
	}
	a.t.Fatalf("no audit entry %s", action)
	return nil
}

func TestFreeGateModes(t *testing.T) {
	for _, tt := range []struct {
		gate     string
		requests int
		contains []string // of the answer; none means that the plan is issued
		lacks    string
	}{
		{gate: GateNone},
		{GateAdminApproval, 1, []string{"was sent to the administrator"}, "deposit"},
		{GateDeposit, 0, []string{"2.00 EUR", "deducted from your first paid purchase"}, "approv"},
		{GateEither, 1, []string{"was sent to the administrator", "2.00 EUR", "deducted from your first paid purchase"}, "\x00"},
	} {
		t.Run(tt.gate, func(t *testing.T) {
			a := newTestAPI(t)
			a.setGate(tt.gate)
			// Nobody is asked to wait or to pay for a plan that does not exist.
			if text := a.start(42, ""); !strings.Contains(text, "no free plan") || len(a.requests()) != 0 {
				t.Errorf("without a plan: %q", text)
			}
			a.addPlans("")
			text := a.start(42, "")
			if (text == "") != (tt.contains == nil) || len(tt.contains) > 0 && strings.Contains(text, tt.lacks) {
				t.Errorf("unexpected answer %q", text)
			}
			for _, part := range tt.contains {
				if !strings.Contains(text, part) {
					t.Errorf("%q lacks %q", text, part)
				}
			}
			wantUsers := 0
			if tt.contains == nil {
				wantUsers = 1
			}
			a.start2(42)
			if got := a.requests(); len(got) != tt.requests || tt.requests == 1 && (got[0].TelegramID != 42 || got[0].Note != "@name" || got[0].Status != RequestPending) {
				t.Errorf("unexpected requests: %+v", got)
			}
			if n := len(a.store.ListUsers()); n != wantUsers {
				t.Errorf("got %d users", n)
			}
		})
	}
}

// start2 sends /start again, whatever the answer.
func (a *testAPI) start2(telegramID int64) {
	_, _, _ = NewTelegramBackend(a.store, "").Start(context.Background(), telegramID, "other", "")
}

func TestFreeGateSettings(t *testing.T) {
	a := newTestAPI(t)
	if got := call[BillingSettings](a, "GET", "/billing/settings", "", http.StatusOK); got.FreePlanGate != GateNone {
		t.Errorf("unexpected default: %+v", got)
	}
	for _, fields := range []string{
		`"free_plan_gate":"captcha"`, `"free_plan_gate":"deposit"`, `"free_plan_gate":"either","free_plan_deposit_cents":5`,
		`"free_plan_gate":"deposit","free_plan_deposit_currency":"EUR"`, `"free_plan_deposit_cents":-1`, `"free_plan_deposit_currency":"eur"`,
	} {
		a.wantError("PUT", "/billing/settings", `{"auto_downgrade_free":false,"remind_days_before":0,`+fields+`}`, http.StatusBadRequest)
	}
	// A client that does not know the gate must not open it.
	a.setGate(GateEither)
	got := call[BillingSettings](a, "PUT", "/billing/settings", `{"auto_downgrade_free":true,"remind_days_before":3}`, http.StatusOK)
	if want := (BillingSettings{true, 3, GateEither, 200, "EUR"}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestFreeRequestDecisions(t *testing.T) {
	a := newTestAPI(t)
	free, _ := a.addPlans("")
	inviter := a.addUser("alice", StatusActive, nil)
	a.store.mu.Lock()
	a.store.find(inviter).TelegramID = 7
	a.store.mu.Unlock()
	code, _, err := NewTelegramBackend(a.store, "").Invite(context.Background(), 7)
	if err != nil {
		t.Fatal(err)
	}
	a.setGate(GateAdminApproval)
	a.start(42, code)
	a.start(43, "")
	if text := a.start(44, code); !strings.Contains(text, "not valid") {
		t.Errorf("an invite code was used twice: %q", text)
	}
	list := a.requests()
	if len(list) != 2 || list[0].TelegramID != 43 || list[1].TelegramID != 42 {
		t.Fatalf("not newest first: %+v", list)
	}

	type approval struct {
		User    User            `json:"user"`
		Request FreePlanRequest `json:"request"`
	}
	approve := "/billing/free-requests/" + list[1].ID + "/approve"
	got := call[approval](a, "POST", approve, "", http.StatusOK)
	if u := got.User; !u.IsFreePlan || u.TelegramID != 42 || u.PlanID != free.ID || u.ExpireAt != nil || u.CreditCents != 0 {
		t.Errorf("unexpected user: %+v", u)
	}
	if r := got.Request; r.Status != RequestApproved || r.UserID != got.User.ID || r.DecidedAt == nil {
		t.Errorf("unexpected request: %+v", r)
	}
	if p := a.lastAudit("user.create"); p["invited_by"] != inviter {
		t.Errorf("the inviter is missing: %v", p)
	}
	a.lastAudit("free_request.approve")
	if again := call[approval](a, "POST", approve, "", http.StatusOK); again.User.ID != got.User.ID {
		t.Errorf("a second approval created another user: %+v", again.User)
	}
	a.wantError("POST", "/billing/free-requests/"+list[1].ID+"/reject", "", http.StatusConflict)
	if _, created, err := NewTelegramBackend(a.store, "").Start(context.Background(), 42, "", ""); err != nil || created {
		t.Errorf("the approved user has no account: %t, %v", created, err)
	}

	reject := "/billing/free-requests/" + list[0].ID + "/reject"
	for range 2 {
		if r := call[FreePlanRequest](a, "POST", reject, "", http.StatusOK); r.Status != RequestRejected || r.UserID != "" || r.DecidedAt == nil {
			t.Errorf("unexpected request: %+v", r)
		}
	}
	a.lastAudit("free_request.reject")
	if text := a.start(43, ""); !strings.Contains(text, "declined") || len(a.requests()) != 2 {
		t.Errorf("a rejected user can ask again: %q", text)
	}
	if got := call[approval](a, "POST", "/billing/free-requests/"+list[0].ID+"/approve", "", http.StatusOK); got.User.TelegramID != 43 {
		t.Errorf("a rejection cannot be corrected: %+v", got)
	}
	a.wantError("POST", "/billing/free-requests/"+unknownID+"/approve", "", http.StatusNotFound)
	a.wantError("POST", "/billing/free-requests/"+unknownID+"/reject", "", http.StatusNotFound)

	// Deleting the account does not make the request a source of new ones.
	if err := a.store.DeleteUser(got.User.ID, Actor{}); err != nil {
		t.Fatal(err)
	}
	a.wantError("POST", approve, "", http.StatusConflict)
	if text := a.start(42, ""); !strings.Contains(text, "already used") {
		t.Errorf("after the deletion: %q", text)
	}
}

func TestPendingRequestsAreBounded(t *testing.T) {
	a := newTestAPI(t)
	a.addPlans("")
	a.setGate(GateAdminApproval)
	a.store.mu.Lock()
	for i := range maxPendingRequests {
		a.store.freeRequests = append(a.store.freeRequests, FreePlanRequest{ID: newUUID(), TelegramID: int64(1000 + i), Status: RequestPending})
	}
	a.store.mu.Unlock()
	if text := a.start(42, ""); !strings.Contains(text, "too many") || len(a.store.FreePlanRequests()) != maxPendingRequests {
		t.Errorf("unexpected answer: %q", text)
	}
}

func TestDepositCountsOnce(t *testing.T) {
	a := newTestAPI(t)
	_, paid := a.addPlans("")
	a.setGate(GateEither)
	a.start(42, "")
	events := recordEvents(a.store)

	got := a.deposit(42, "d1", http.StatusCreated)
	wantEvents(t, events, "user.created", "payment.succeeded")
	if u := got.User; !u.IsFreePlan || u.TelegramID != 42 || u.CreditCents != 200 || u.CreditCurrency != "EUR" {
		t.Errorf("unexpected user: %+v", u)
	}
	if e := got.Entry; e.Kind != billing.KindIncome || e.AmountCents != 190 || e.GrossAmountCents != 200 || !e.IsDeposit || e.UserID != got.User.ID {
		t.Errorf("unexpected entry: %+v", e)
	}
	if r := a.requests()[0]; r.Status != RequestApproved || r.UserID != got.User.ID {
		t.Errorf("the request is still open: %+v", r)
	}
	if again := a.deposit(42, "d1", http.StatusOK); !again.Duplicate || again.User.CreditCents != 200 {
		t.Errorf("a repetition was credited: %+v", again)
	}
	a.deposit(43, "d1", http.StatusConflict)

	pay := func(ref string, cents, status int) PaymentResult {
		t.Helper()
		return call[PaymentResult](a, "POST", "/billing/payments", fmt.Sprintf(
			`{"external_ref":%q,"user_id":%q,"plan_id":%q,"amount_cents":%d,"currency":"EUR"}`, ref, got.User.ID, paid.ID, cents), status)
	}
	pay("d1", 200, http.StatusConflict) // a deposit is no payment for a plan

	// The price of 5.00 minus the deposit of 2.00 buys the full term.
	first := pay("p1", 300, http.StatusCreated)
	if first.AppliedCreditCents != 200 || first.Entry.TermDays != 30 || first.Entry.AmountCents != 300 {
		t.Errorf("unexpected first payment: %+v", first)
	}
	if u := first.User; u.CreditCents != 0 || u.CreditCurrency != "" || u.IsFreePlan || !u.ExpireAt.Equal(*inDays(30)) {
		t.Errorf("unexpected user: %+v", u)
	}
	if p := a.lastAudit("payment.create"); p["credit_applied_cents"] != int64(200) {
		t.Errorf("unexpected audit entry: %v", p)
	}
	if again := pay("p1", 300, http.StatusOK); !again.Duplicate || again.AppliedCreditCents != 200 {
		t.Errorf("unexpected repetition: %+v", again)
	}
	if second := pay("p2", 300, http.StatusCreated); second.AppliedCreditCents != 0 || second.Entry.TermDays != 18 {
		t.Errorf("the deposit counted twice: %+v", second)
	}
	if _, totals := a.store.LedgerSummary(1); len(totals) != 1 || totals[0].IncomeCents != 190+300+300 {
		t.Errorf("unexpected income: %+v", totals)
	}
}

// TestDepositIsKeptWithoutEffect covers payments for which the deposit could not buy anything.
func TestDepositIsKeptWithoutEffect(t *testing.T) {
	a := newTestAPI(t)
	_, paid := a.addPlans("")
	rub := call[billing.Plan](a, "POST", "/plans", `{"name":"RUB","price_cents":500,"currency":"RUB","duration_days":30}`, http.StatusCreated)
	id := a.deposit(42, "", http.StatusCreated).User.ID
	for i, p := range []Payment{
		{PlanID: paid.ID, AmountCents: 300, Currency: "EUR", Days: 10},
		{PlanID: rub.ID, AmountCents: 500, Currency: "RUB"},
	} {
		p.ExternalRef, p.UserID = fmt.Sprint("r", i), id
		got, err := a.store.CreatePayment(p, Actor{})
		if err != nil || got.AppliedCreditCents != 0 || got.User.CreditCents != 200 {
			t.Errorf("payment %d: %+v, %v", i, got, err)
		}
	}
	a.store.mu.Lock()
	a.store.find(id).ExpireAt = nil
	a.store.mu.Unlock()
	if got := a.pay("unlimited", id, paid.ID, 500); got != 0 || a.user(id).CreditCents != 200 {
		t.Errorf("an unlimited user lost the deposit: %d days, %+v", got, a.user(id))
	}
}

func TestDepositOfExistingUser(t *testing.T) {
	a := newTestAPI(t)
	a.wantError("POST", "/billing/free-deposit", `{"telegram_id":42,"amount_cents":200,"currency":"EUR"}`, http.StatusBadRequest) // no free plan
	a.addPlans("")
	for _, body := range []string{
		`{"amount_cents":200,"currency":"EUR"}`, `{"telegram_id":-5,"amount_cents":200,"currency":"EUR"}`,
		`{"telegram_id":42,"amount_cents":0,"currency":"EUR"}`, `{"telegram_id":42,"amount_cents":200,"currency":"eur"}`,
		`{"telegram_id":42,"amount_cents":200,"net_amount_cents":201,"currency":"EUR"}`,
		`{"telegram_id":42,"amount_cents":200,"currency":"EUR","external_ref":"a b"}`,
	} {
		a.wantError("POST", "/billing/free-deposit", body, http.StatusBadRequest)
	}
	// The refusals above must not have used up the free plan.
	if text := a.start(42, ""); text != "" {
		t.Fatalf("got %q", text)
	}
	if got := a.deposit(42, "d1", http.StatusCreated); got.User.CreditCents != 200 || len(a.store.ListUsers()) != 1 {
		t.Errorf("unexpected result: %+v", got)
	}
	if got := a.deposit(42, "d2", http.StatusCreated); got.User.CreditCents != 400 {
		t.Errorf("unexpected credit: %+v", got.User)
	}
	a.wantError("POST", "/billing/free-deposit", `{"telegram_id":42,"amount_cents":200,"currency":"RUB"}`, http.StatusBadRequest)
}

func TestFreeGateSurvivesRestart(t *testing.T) {
	p := newPanel(t)
	_, paid := p.addPlans("")
	p.setGate(GateEither)
	p.start(42, "")
	p.start(43, "")
	p.start(44, "")
	call[any](p.testAPI, "POST", "/billing/free-requests/"+p.requests()[1].ID+"/reject", "", http.StatusOK)
	id := p.deposit(42, "d1", http.StatusCreated).User.ID
	want := p.requests()

	next := p.restart()
	wantSame(t, "after the restart", next.live(), p.live())
	if got := next.requests(); !slices.EqualFunc(got, want, func(a, b FreePlanRequest) bool {
		return a.ID == b.ID && a.Status == b.Status && a.UserID == b.UserID && a.Note == b.Note
	}) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if got := next.store.BillingSettings(); got.FreePlanGate != GateEither || got.FreePlanDepositCents != 200 {
		t.Errorf("unexpected settings: %+v", got)
	}
	if u := next.user(id); u.CreditCents != 200 || u.CreditCurrency != "EUR" {
		t.Errorf("the credit is lost: %+v", u)
	}
	if again := next.deposit(42, "d1", http.StatusOK); !again.Duplicate {
		t.Errorf("the deposit was booked again: %+v", again)
	}
	if days := next.pay("p1", id, paid.ID, 300); days != 30 {
		t.Errorf("got %d days", days)
	}
	last := next.restart()
	if days := last.pay("p2", id, paid.ID, 300); days != 18 || last.user(id).CreditCents != 0 {
		t.Errorf("the credit came back: %d days, %+v", days, last.user(id))
	}
}

// TestUnknownGateIsRefused makes sure that a damaged file does not open the free plan, while one
// of an older version, which has no gate, still loads.
func TestUnknownGateIsRefused(t *testing.T) {
	for gate, ok := range map[string]bool{"": true, GateNone: true, "typo": false} {
		doc := NewMemoryStore().stateDocument()
		doc.Billing.Settings.FreePlanGate = gate
		if err := NewMemoryStore().restore(&doc); (err == nil) != ok {
			t.Errorf("gate %q: %v", gate, err)
		}
	}
}

func TestCleanNote(t *testing.T) {
	if got := cleanNote(" @a\u202e\nb\xff "); got != "@ab" {
		t.Errorf("got %q", got)
	}
	if got := cleanNote(strings.Repeat("я", 500)); got != strings.Repeat("я", maxRequestNote) {
		t.Errorf("got %d bytes", len(got))
	}
}
