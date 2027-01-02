package api

// Tests of the referral program: who counts as referred, when a reward is granted and how much it
// is, and that nobody is rewarded twice.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/NeciMNK/orbita/internal/billing"
	"github.com/NeciMNK/orbita/internal/tgbot"
)

const referralPath = "/settings/referrals"

// addInviter creates a user with a Telegram account.
func (a *testAPI) addInviter(name string, telegramID int64) string {
	a.t.Helper()
	id := a.addUser(name, StatusActive, inDays(30))
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	a.store.find(id).TelegramID = telegramID
	return id
}

// inviteCode returns a new code of a Telegram user.
func (a *testAPI) inviteCode(telegramID int64) string {
	a.t.Helper()
	code, _, err := NewTelegramBackend(a.store, "").Invite(context.Background(), telegramID)
	if err != nil {
		a.t.Fatal(err)
	}
	return code
}

// join creates an account with a code of the inviter and returns its ID.
func (a *testAPI) join(inviter, telegramID int64) string {
	a.t.Helper()
	if text := a.start(telegramID, a.inviteCode(inviter)); text != "" {
		a.t.Fatalf("refused: %s", text)
	}
	return a.byTelegram(telegramID).ID
}

func (a *testAPI) byTelegram(telegramID int64) User {
	a.t.Helper()
	a.store.mu.RLock()
	defer a.store.mu.RUnlock()
	u := a.store.userByTelegram(telegramID)
	if u == nil {
		a.t.Fatalf("no user with the Telegram ID %d", telegramID)
	}
	return *u
}

func (a *testAPI) setReferrals(body string) billing.ReferralSettings {
	a.t.Helper()
	return call[billing.ReferralSettings](a, "PUT", referralPath, body, http.StatusOK)
}

func (a *testAPI) stats() ReferralStats {
	a.t.Helper()
	return call[ReferralStats](a, "GET", "/referrals/stats", "", http.StatusOK)
}

func TestReferralSettings(t *testing.T) {
	a := newTestAPI(t)
	if rec := a.do("GET", referralPath, ""); rec.Body.String() !=
		`{"enabled":false,"signup_bonus_cents":0,"revenue_share_pct":0,"tiers":[],"credit_to_balance":true,"currency":""}` {
		t.Errorf("unexpected defaults: %s", rec.Body)
	}
	got := a.setReferrals(`{"enabled":true,"signup_bonus_cents":100,"revenue_share_pct":5,"tiers":[
		{"name":"Gold","min_referrals":10,"signup_bonus_cents":300,"revenue_share_pct":20},
		{"name":"Bronze","min_referrals":2,"signup_bonus_cents":200,"revenue_share_pct":10}]}`)
	if !got.Enabled || !got.CreditToBalance || len(got.Tiers) != 2 || got.Tiers[0].Name != "Bronze" {
		t.Errorf("unexpected settings: %+v", got)
	}
	// Left out fields stay.
	got.Enabled = false
	if again := a.setReferrals(`{"enabled":false}`); !reflect.DeepEqual(again, got) {
		t.Errorf("got %+v, want %+v", again, got)
	}
	for _, body := range []string{`{"revenue_share_pct":101}`, `{"signup_bonus_cents":-1}`, `{"currency":"rub"}`, `{"tiers":[{"name":"","min_referrals":1}]}`} {
		a.wantError("PUT", referralPath, body, http.StatusBadRequest)
	}
	if now := a.store.ReferralSettings(); !reflect.DeepEqual(now, got) {
		t.Errorf("a refused change was applied: %+v", now)
	}
	a.lastAudit("referral_settings.update")
}

func TestReferralPermissions(t *testing.T) {
	a := newAuthAPI(t)
	for name, want := range map[string][3]int{
		"owner": {http.StatusOK, http.StatusOK, http.StatusOK}, "operator": {http.StatusForbidden, http.StatusForbidden, http.StatusOK},
		"viewer": {http.StatusForbidden, http.StatusForbidden, http.StatusForbidden},
	} {
		c := a.login(name)
		c.want("GET", referralPath, "", want[0])
		c.want("PUT", referralPath, `{"enabled":true}`, want[1])
		c.want("GET", "/referrals/stats", "", want[2])
	}
}

func TestReferralRewards(t *testing.T) {
	a := newTestAPI(t)
	_, paid := a.addPlans("")
	alice := a.addInviter("alice", 7)

	// While the program is off, only the relation is recorded.
	first := a.join(7, 101)
	a.pay("p0", first, paid.ID, 1000)
	if u := a.user(alice); a.user(first).ReferredByUserID != alice || u.ReferralEarnedCents != 0 || u.CreditCents != 0 {
		t.Fatalf("unexpected state while off: %+v", u.User)
	}

	a.setReferrals(`{"enabled":true,"signup_bonus_cents":100,"revenue_share_pct":5,
		"tiers":[{"name":"Silver","min_referrals":3,"signup_bonus_cents":250,"revenue_share_pct":10}]}`)
	want := func(step string, earned int64) {
		t.Helper()
		if u := a.user(alice); u.ReferralEarnedCents != earned || u.CreditCents != earned || u.CreditCurrency != "EUR" {
			t.Errorf("%s: earned %d, credit %d %s, want %d", step, u.ReferralEarnedCents, u.CreditCents, u.CreditCurrency, earned)
		}
	}
	a.join(7, 102)
	want("second friend, base bonus", 100)
	if got := a.store.ReferralSettings().Currency; got != "EUR" {
		t.Errorf("the first reward did not fix the currency: %q", got)
	}
	a.join(7, 103) // the new friend counts towards the level
	want("third friend, bonus of the tier", 350)

	// The share is based on the net amount; a repetition earns nothing.
	body := fmt.Sprintf(`{"external_ref":"p1","user_id":%q,"plan_id":%q,"amount_cents":1000,"net_amount_cents":909,"currency":"EUR"}`, first, paid.ID)
	call[PaymentResult](a, "POST", "/billing/payments", body, http.StatusCreated)
	want("payment", 440)
	call[PaymentResult](a, "POST", "/billing/payments", body, http.StatusOK)
	a.pay("p0", first, paid.ID, 1000) // booked before the program started
	want("repeated payments", 440)
	if p := a.lastAudit("referral.reward"); p["amount_cents"] != int64(90) || p["tier_name"] != "Silver" || p["credited"] != true {
		t.Errorf("unexpected audit entry: %v", p)
	}
	if n := len(a.store.referralEvents); n != 3 {
		t.Errorf("got %d events", n)
	}

	// Users without an inviter, and payments of the inviter, earn nobody anything.
	bob := a.addUser("bob", StatusActive, inDays(1))
	a.pay("p2", bob, paid.ID, 500)
	want("foreign payment", 440)

	got := a.stats()
	if !got.Enabled || got.Currency != "EUR" || got.TotalReferrals != 3 || got.TotalAwardedCents != 440 || len(got.Referrers) != 1 {
		t.Fatalf("unexpected stats: %+v", got)
	}
	if want := (ReferrerStats{alice, "alice", 3, "Silver", 250, 10, 440}); got.Referrers[0] != want {
		t.Errorf("got %+v, want %+v", got.Referrers[0], want)
	}

	// The reward is deducted from the next purchase: 60 + 440 buys the full term of 500.
	if days := a.pay("p3", alice, paid.ID, 60); days != 30 || a.user(alice).CreditCents != 0 || a.user(alice).ReferralEarnedCents != 440 {
		t.Errorf("the reward bought %d days: %+v", days, a.user(alice).User)
	}
}

func TestReferralCurrencies(t *testing.T) {
	a := newTestAPI(t)
	_, paid := a.addPlans("")
	alice := a.addInviter("alice", 7)
	friend := a.join(7, 101)
	a.setReferrals(`{"enabled":true,"revenue_share_pct":10,"credit_to_balance":false,"currency":"EUR"}`)
	a.pay("p1", friend, paid.ID, 1000)
	if u := a.user(alice); u.ReferralEarnedCents != 100 || u.CreditCents != 0 || u.CreditCurrency != "" {
		t.Errorf("without crediting: %+v", u.User)
	}
	// Another currency cannot be added to the sum, but leaves a trace.
	if _, err := a.store.CreatePayment(Payment{ExternalRef: "p2", UserID: friend, AmountCents: 1000, Currency: "USD", Days: 1}, Actor{}); err != nil {
		t.Fatal(err)
	}
	if u := a.user(alice); u.ReferralEarnedCents != 100 || a.lastAudit("referral.skip")["currency"] != "USD" {
		t.Errorf("currencies were mixed: %+v", u.User)
	}
	a.wantError("PUT", referralPath, `{"currency":"USD"}`, http.StatusBadRequest)
	if got := a.setReferrals(`{"currency":"","credit_to_balance":true}`); got.Currency != "EUR" {
		t.Errorf("the currency of granted rewards was lost: %+v", got)
	}
	// A deposit in another currency must not be relabelled.
	a.store.mu.Lock()
	u := a.store.find(alice)
	u.CreditCents, u.CreditCurrency = 5, "USD"
	a.store.mu.Unlock()
	a.pay("p3", friend, paid.ID, 1000)
	if u := a.user(alice); u.ReferralEarnedCents != 200 || u.CreditCents != 5 || u.CreditCurrency != "USD" || a.lastAudit("referral.reward")["credited"] != false {
		t.Errorf("unexpected credit: %+v", u.User)
	}
}

// TestReferralGates covers the ways to an account that do not end in Start.
func TestReferralGates(t *testing.T) {
	a := newTestAPI(t)
	a.addPlans("")
	alice := a.addInviter("alice", 7)
	a.addInviter("bob", 8)
	a.setReferrals(`{"enabled":true,"signup_bonus_cents":100}`)

	a.setGate(GateAdminApproval)
	a.start(101, a.inviteCode(7))
	if got := a.user(alice); got.ReferralEarnedCents != 0 {
		t.Error("a request alone was rewarded")
	}
	call[any](a, "POST", "/billing/free-requests/"+a.requests()[0].ID+"/approve", "", http.StatusOK)
	if got := a.user(alice); a.byTelegram(101).ReferredByUserID != alice || got.ReferralEarnedCents != 100 {
		t.Errorf("after the approval: %+v", got.User)
	}

	// The deposit arrives without a code; the latest one that the user sent counts.
	a.setGate(GateDeposit)
	a.start(102, a.inviteCode(8))
	code := a.inviteCode(7)
	a.start(102, code)
	a.deposit(102, "d1", http.StatusCreated)
	if got := a.user(alice); a.byTelegram(102).ReferredByUserID != alice || got.ReferralEarnedCents != 200 {
		t.Errorf("after the deposit: %+v", got.User)
	}
	a.setGate(GateNone)
	if text := a.start(103, code); !strings.Contains(text, "недействителен") {
		t.Errorf("the code was used twice: %q", text)
	}

	if err := a.store.DeleteUser(alice, Actor{}); err != nil {
		t.Fatal(err)
	}
	if got := a.byTelegram(101).ReferredByUserID; got != "" || a.stats().TotalReferrals != 0 {
		t.Errorf("a deleted inviter is still referenced: %q", got)
	}
}

func TestReferralSummary(t *testing.T) {
	a := newTestAPI(t)
	a.addPlans("")
	alice := a.addInviter("alice", 7)
	bot := NewTelegramBackend(a.store, "")
	summary := func() tgbot.ReferralSummary {
		t.Helper()
		got, err := bot.ReferralSummary(context.Background(), 7)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := summary(); got != (tgbot.ReferralSummary{}) {
		t.Errorf("the program is off: %+v", got)
	}
	a.setReferrals(`{"enabled":true,"signup_bonus_cents":100,"revenue_share_pct":5,
		"tiers":[{"name":"Silver","min_referrals":3,"signup_bonus_cents":250,"revenue_share_pct":10}]}`)
	a.join(7, 101)
	if got, want := summary(), (tgbot.ReferralSummary{
		Enabled: true, Referrals: 1, SignupBonusCents: 100, RevenueSharePct: 5, EarnedCents: 100, Currency: "EUR", NextLevelName: "Silver", NextLevelIn: 2,
	}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	call[map[string]any](a, "POST", "/squads", fmt.Sprintf(`{"name":"Staff","hide_billing_ui":true,"user_ids":[%q]}`, alice), http.StatusCreated)
	if got := summary(); got != (tgbot.ReferralSummary{}) {
		t.Errorf("a user who must see no billing got %+v", got)
	}
	if _, err := bot.ReferralSummary(context.Background(), 99); err == nil {
		t.Error("a stranger got a summary")
	}
}

func TestReferralsSurviveRestart(t *testing.T) {
	p := newPanel(t)
	_, paid := p.addPlans("")
	alice := p.addInviter("alice", 7)
	p.setReferrals(`{"enabled":true,"signup_bonus_cents":100,"revenue_share_pct":10,"credit_to_balance":false,
		"tiers":[{"name":"Silver","min_referrals":3,"signup_bonus_cents":250,"revenue_share_pct":10}]}`)
	friend := p.join(7, 101)
	p.pay("p1", friend, paid.ID, 1000)
	p.setGate(GateDeposit)
	p.start(102, p.inviteCode(7))

	next := p.restart()
	wantSame(t, "after the restart", next.live(), p.live())
	if n := len(next.store.referralEvents); n != 2 || next.user(alice).ReferralEarnedCents != 200 {
		t.Errorf("%d events, %+v", n, next.user(alice).User)
	}
	next.deposit(102, "d1", http.StatusCreated) // the claimed code is still known
	if got := next.stats(); got.TotalReferrals != 2 || got.TotalAwardedCents != 300 {
		t.Errorf("unexpected stats: %+v", got)
	}
}

// TestReferralsOfOlderState loads a file from before the program existed.
func TestReferralsOfOlderState(t *testing.T) {
	old := newTestAPI(t)
	old.addUser("alice", StatusActive, nil)
	data, err := old.store.MarshalState()
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	record := doc["billing"].(map[string]any)
	delete(record, "referral_settings")
	delete(record, "referral_events")
	if data, err = json.Marshal(doc); err != nil {
		t.Fatal(err)
	}
	decoded, err := decodeState(data)
	if err != nil {
		t.Fatal(err)
	}
	store := NewMemoryStore()
	if err := store.restore(decoded); err != nil {
		t.Fatal(err)
	}
	if got := store.ReferralSettings(); !reflect.DeepEqual(got, billing.DefaultReferralSettings()) {
		t.Errorf("unexpected settings: %+v", got)
	}
}
