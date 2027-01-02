package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NeciMNK/orbita/internal/tgbot"
)

// collectNotices replaces the bot and returns what the admins would be told.
func collectNotices(s *MemoryStore) *[]tgbot.PendingApproval {
	var out []tgbot.PendingApproval
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onPending = func(item tgbot.PendingApproval) { out = append(out, item) }
	return &out
}

func wantRefusal(t *testing.T, what string, err error) {
	t.Helper()
	var refusal tgbot.UserError
	if !errors.As(err, &refusal) {
		t.Errorf("%s: got %v", what, err)
	}
}

func TestPendingPayments(t *testing.T) {
	p := newPanel(t)
	_, paid := p.addPlans("")
	user := p.addInviter("alice", 42)
	notices, b, ctx := collectNotices(p.store), NewTelegramBackend(p.store, ""), context.Background()
	announce := func(ref string) PendingPayment {
		t.Helper()
		return call[PendingPayment](p.testAPI, "POST", "/billing/pending-payments", fmt.Sprintf(
			`{"user_id":%q,"plan_id":%q,"amount_cents":500,"currency":"EUR","note":"bank transfer","external_ref":%q}`, user, paid.ID, ref), http.StatusCreated)
	}
	first := announce("inv-1")
	if got := *notices; len(got) != 1 || got[0].Kind != tgbot.KindPayment || got[0].ID != first.ID || got[0].Username != "alice" || got[0].TelegramID != 42 || got[0].AmountText != "5.00 EUR" {
		t.Errorf("unexpected notices: %+v", got)
	}
	if _, totals := p.store.LedgerSummary(1); len(totals) != 0 {
		t.Errorf("booked without a confirmation: %+v", totals)
	}
	for body, status := range map[string]int{
		fmt.Sprintf(`{"user_id":%q,"amount_cents":500,"currency":"EUR","external_ref":"inv-1"}`, user): http.StatusConflict,
		`{"user_id":"x","amount_cents":500,"currency":"EUR"}`:                                          http.StatusBadRequest,
		fmt.Sprintf(`{"user_id":%q,"amount_cents":0,"currency":"EUR"}`, user):                          http.StatusBadRequest,
		fmt.Sprintf(`{"user_id":%q,"plan_id":%q,"amount_cents":5,"currency":"EUR"}`, user, unknownID):  http.StatusBadRequest,
	} {
		p.wantError("POST", "/billing/pending-payments", body, status)
	}

	// Waiting payments survive a restart.
	if got := p.restart().store.PendingPayments(); len(got) != 1 || got[0] != first {
		t.Errorf("after the restart: %+v", got)
	}

	if list, err := b.PendingApprovals(ctx, 1); err != nil || len(list) != 1 || list[0].ID != first.ID {
		t.Errorf("unexpected list: %+v, %v", list, err)
	}
	got, err := b.ApprovePending(ctx, 1, tgbot.KindPayment, first.ID)
	if err != nil || got.TelegramID != 42 || got.Username != "alice" || !strings.Contains(got.Message, "5.00 EUR подтверждена") {
		t.Errorf("unexpected approval: %+v, %v", got, err)
	}
	if u := p.user(user); u.ExpireAt == nil || u.PlanID != paid.ID {
		t.Errorf("the term did not start: %+v", u)
	}
	p.lastAudit("pending_payment.approve")
	_, err = b.ApprovePending(ctx, 1, tgbot.KindPayment, first.ID)
	wantRefusal(t, "second approval", err)
	_, err = b.RejectPending(ctx, 1, tgbot.KindPayment, first.ID)
	wantRefusal(t, "rejection after the approval", err)
	p.wantError("POST", "/billing/pending-payments", fmt.Sprintf(`{"user_id":%q,"amount_cents":500,"currency":"EUR","external_ref":"inv-1"}`, user), http.StatusConflict)

	second := announce("")
	if got, err := b.RejectPending(ctx, 1, tgbot.KindPayment, second.ID); err != nil || !strings.Contains(got.Message, "не подтвердил оплату") {
		t.Errorf("unexpected rejection: %+v, %v", got, err)
	}
	third := announce("")
	if got := call[PendingResult](p.testAPI, "POST", "/billing/pending-payments/"+third.ID+"/approve", "", http.StatusOK); got.Entry.AmountCents != 500 {
		t.Errorf("unexpected result: %+v", got)
	}
	call[any](p.testAPI, "POST", "/billing/pending-payments/"+announce("").ID+"/reject", "", http.StatusOK)
	if _, totals := p.store.LedgerSummary(1); totals[0].IncomeCents != 1000 {
		t.Errorf("unexpected income: %+v", totals)
	}

	// What cannot be booked stays, so that the admin can correct the cause.
	fourth := announce("")
	call[any](p.testAPI, "DELETE", "/plans/"+paid.ID, "", http.StatusOK)
	_, err = b.ApprovePending(ctx, 1, tgbot.KindPayment, fourth.ID)
	wantRefusal(t, "approval without the plan", err)
	if len(p.store.PendingPayments()) != 1 {
		t.Error("a payment that could not be booked is gone")
	}
	if err := p.store.DeleteUser(user, Actor{}); err != nil || len(p.store.PendingPayments()) != 0 {
		t.Errorf("a payment of a deleted user waits: %v", err)
	}
}

func TestApprovalsOfFreePlan(t *testing.T) {
	a := newTestAPI(t)
	a.addPlans("")
	notices, b, ctx := collectNotices(a.store), NewTelegramBackend(a.store, ""), context.Background()
	a.setGate(GateAdminApproval)
	a.start(42, "")
	a.start(42, "")
	a.start(43, "")
	if got := *notices; len(got) != 2 || got[0].Kind != tgbot.KindFreeRequest || got[0].TelegramID != 42 || got[0].Username != "@name" || got[0].AmountText != "" {
		t.Fatalf("unexpected notices: %+v", got)
	}
	first, second := (*notices)[0].ID, (*notices)[1].ID
	if got, err := b.ApprovePending(ctx, 1, tgbot.KindFreeRequest, first); err != nil || got.TelegramID != 42 || got.Username != "tg_42" || got.Message == "" {
		t.Errorf("unexpected approval: %+v, %v", got, err)
	}
	if got, err := b.RejectPending(ctx, 1, tgbot.KindFreeRequest, second); err != nil || got.TelegramID != 43 || got.Message == "" {
		t.Errorf("unexpected rejection: %+v, %v", got, err)
	}
	for _, id := range []string{first, second} { // the REST API would accept some of these
		_, err := b.ApprovePending(ctx, 1, tgbot.KindFreeRequest, id)
		wantRefusal(t, "a decided request", err)
	}

	a.setGate(GateDeposit)
	a.start(44, "")
	a.start(44, "")
	a.start(45, "")
	deposits := (*notices)[2:]
	if len(deposits) != 2 || deposits[0].Kind != tgbot.KindFreeRequest || deposits[0].AmountText != "2.00 EUR" || deposits[0].TelegramID != 44 {
		t.Fatalf("unexpected notices: %+v", deposits)
	}
	_, err := b.ApprovePending(ctx, 1, tgbot.KindPayment, deposits[0].ID)
	wantRefusal(t, "a deposit as a payment", err)
	if got, err := b.ApprovePending(ctx, 1, tgbot.KindFreeRequest, deposits[0].ID); err != nil || got.TelegramID != 44 || !strings.Contains(got.Message, "2.00 EUR") {
		t.Errorf("unexpected deposit: %+v, %v", got, err)
	}
	if u := a.byTelegram(44); !u.IsFreePlan || u.CreditCents != 200 {
		t.Errorf("unexpected user: %+v", u)
	}
	// A deposit that was confirmed in the panel no longer waits in the chat.
	a.deposit(45, "d1", http.StatusCreated)
	if list, _ := b.PendingApprovals(ctx, 1); len(list) != 0 {
		t.Errorf("still waiting: %+v", list)
	}
}

type notifierFunc func(tgbot.PendingApproval)

func (f notifierFunc) NotifyAdminsPending(_ context.Context, item tgbot.PendingApproval) { f(item) }

func TestRunPendingNotices(t *testing.T) {
	a := newTestAPI(t)
	a.addPlans("")
	a.setGate(GateAdminApproval)
	ctx, cancel := context.WithCancel(context.Background())
	got, done := make(chan tgbot.PendingApproval, 1), make(chan struct{})
	go func() {
		defer close(done)
		a.store.RunPendingNotices(ctx, notifierFunc(func(item tgbot.PendingApproval) {
			_ = a.store.TelegramSettings() // the notifier may use the store, as the bot does
			got <- item
		}), slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()
	for ready := false; !ready; time.Sleep(time.Millisecond) {
		a.store.mu.RLock()
		ready = a.store.onPending != nil
		a.store.mu.RUnlock()
	}
	a.start(42, "")
	select {
	case item := <-got:
		if item.TelegramID != 42 {
			t.Errorf("got %+v", item)
		}
	case <-time.After(10 * time.Second):
		t.Error("the admins were not told")
	}
	cancel()
	<-done
}

func TestTelegramSettings(t *testing.T) {
	p := newPanel(t)
	var applied []TelegramSettings
	p.store.OnTelegramSettings(func(s TelegramSettings) { applied = append(applied, s) })
	if got := call[TelegramSettings](p.testAPI, "GET", "/settings/telegram", "", http.StatusOK); !slices.Equal(got.EnabledLanguages, []string{"ru"}) || got.DefaultLanguage != "ru" {
		t.Errorf("unexpected default: %+v", got)
	}
	for _, body := range []string{`{"enabled_languages":[]}`, `{"enabled_languages":["xx"]}`, `{"default_language":"en"}`} {
		p.wantError("PUT", "/settings/telegram", body, http.StatusBadRequest)
	}
	b, ctx := NewTelegramBackend(p.store, ""), context.Background()
	if err := b.SetUserLanguage(ctx, 42, "en"); err != nil {
		t.Fatal(err)
	}
	status := func(id int64) string {
		_, err := NewTelegramBackend(p.store, "").Status(ctx, id)
		return fmt.Sprint(err)
	}
	if got := status(42); !strings.Contains(got, "подписки") {
		t.Errorf("a language that is off is in use: %s", got)
	}
	call[TelegramSettings](p.testAPI, "PUT", "/settings/telegram", `{"enabled_languages":["en","ru"]}`, http.StatusOK)
	if got := status(42); !strings.Contains(got, "no subscription") {
		t.Errorf("not in the chosen language: %s", got)
	}
	if got := status(43); !strings.Contains(got, "подписки") {
		t.Errorf("not in the default language: %s", got)
	}
	if len(applied) != 2 || len(applied[1].EnabledLanguages) != 2 {
		t.Errorf("the bot was not told: %+v", applied)
	}
	if err := p.store.Flush(); err != nil {
		t.Fatal(err)
	}
	next := p.restart()
	if lang, chosen, _ := NewTelegramBackend(next.store, "").UserLanguage(ctx, 42); lang != "en" || !chosen || len(next.store.TelegramSettings().EnabledLanguages) != 2 {
		t.Errorf("after the restart: %q, %t", lang, chosen)
	}
}
