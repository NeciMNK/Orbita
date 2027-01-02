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
		`{"enabled":false,"signup_bonus_cents":0,"revenue_share_pct":0,"sub_referral_pct":0,"max_depth":1,"tiers":[],"credit_to_balance":true,"currency":""}` {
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
	for _, body := range []string{`{"revenue_share_pct":101}`, `{"signup_bonus_cents":-1}`, `{"currency":"rub"}`, `{"tiers":[{"name":"","min_referrals":1}]}`,
		`{"max_depth":0}`, `{"max_depth":6}`, `{"sub_referral_pct":101}`, `{"tiers":[{"name":"A","min_referrals":1,"sub_referral_pct":-1}]}`} {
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
	if want := (ReferrerStats{alice, "alice", 3, "Silver", 250, 10, 0, 440}); got.Referrers[0] != want {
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
		Enabled: true, Referrals: 1, SignupBonusCents: 100, RevenueSharePct: 5, MaxDepth: 1, EarnedCents: 100, Currency: "EUR", NextLevelName: "Silver", NextLevelIn: 2,
	}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	a.setReferrals(`{"max_depth":3,"sub_referral_pct":7}`)
	if got := summary(); got.MaxDepth != 3 || got.EffectiveSubReferralPct != 7 {
		t.Errorf("with a chain: %+v", got)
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

// addChain creates users who have invited one another, from the top down, and returns their IDs.
func (a *testAPI) addChain(names ...string) []string {
	a.t.Helper()
	ids := make([]string, len(names))
	for i, name := range names {
		ids[i] = a.addUser(name, StatusActive, inDays(30))
		if i > 0 {
			a.setReferrer(ids[i], ids[i-1])
		}
	}
	return ids
}

func (a *testAPI) setReferrer(id, referrerID string) {
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	a.store.find(id).ReferredByUserID = referrerID
}

// wantEarned compares the earnings of several users.
func (a *testAPI) wantEarned(step string, ids []string, want ...int64) {
	a.t.Helper()
	for i, id := range ids {
		if got := a.user(id).ReferralEarnedCents; got != want[i] {
			a.t.Errorf("%s: user %d earned %d, want %d", step, i, got, want[i])
		}
	}
}

func TestReferralChainPayment(t *testing.T) {
	a := newTestAPI(t)
	_, paid := a.addPlans("")
	ids := a.addChain("a", "b", "c")
	a.setReferrals(`{"enabled":true,"revenue_share_pct":5,"sub_referral_pct":5,"max_depth":2}`)
	for range 2 { // the repetition must not reward any depth again
		a.pay("p1", ids[2], paid.ID, 10000)
		a.wantEarned("chain", ids, 25, 500, 0)
	}
	if got := a.user(ids[0]); got.CreditCents != 25 || got.CreditCurrency != "EUR" {
		t.Errorf("the sub-referral reward was not credited: %+v", got.User)
	}
	events := a.store.referralEvents
	if len(events) != 2 {
		t.Fatalf("got %d events", len(events))
	}
	for i, e := range events {
		if e.Depth != i+1 || e.ReferrerID != ids[1-i] || e.ReferredUserID != ids[2] || e.EntryID == "" || e.EntryID != events[0].EntryID {
			t.Errorf("unexpected event at depth %d: %+v", i+1, e)
		}
	}
	if got := a.lastAudit("referral.reward")["depth"]; got != 2 {
		t.Errorf("unexpected depth in the audit log: %v", got)
	}
	for _, r := range a.stats().Referrers {
		if r.EffectiveSubReferralPct != 5 {
			t.Errorf("unexpected stats: %+v", r)
		}
	}
	// Each referrer who misses a reward because of its currency is listed.
	if _, err := a.store.CreatePayment(Payment{ExternalRef: "p2", UserID: ids[2], AmountCents: 10000, Currency: "USD", Days: 1}, Actor{}); err != nil {
		t.Fatal(err)
	}
	a.wantEarned("other currency", ids, 25, 500, 0)
	if p := a.lastAudit("referral.skip"); p["depth"] != 2 || p["amount_cents"] != int64(25) {
		t.Errorf("unexpected audit entry: %v", p)
	}
}

// TestReferralChainLimits covers everything that ends a chain except a cycle.
func TestReferralChainLimits(t *testing.T) {
	for _, tt := range []struct {
		name, settings string
		want           []int64 // from the top of the chain to the paying user
	}{
		{"default depth", `"sub_referral_pct":50`, []int64{0, 0, 0, 0, 0, 1000, 0}},
		{"depth 1", `"sub_referral_pct":50,"max_depth":1`, []int64{0, 0, 0, 0, 0, 1000, 0}},
		{"depth 3", `"sub_referral_pct":50,"max_depth":3`, []int64{0, 0, 0, 250, 500, 1000, 0}},
		{"depth 5", `"sub_referral_pct":50,"max_depth":5`, []int64{0, 62, 125, 250, 500, 1000, 0}},
		{"rounded to 0", `"sub_referral_pct":3,"max_depth":5`, []int64{0, 0, 0, 0, 30, 1000, 0}},
		{"no rate", `"max_depth":5`, []int64{0, 0, 0, 0, 0, 1000, 0}},
		{"rate of a tier", `"sub_referral_pct":50,"max_depth":3,"tiers":[{"name":"T","min_referrals":1,"signup_bonus_cents":0,"revenue_share_pct":10,"sub_referral_pct":20}]`,
			[]int64{0, 0, 0, 40, 200, 1000, 0}},
		{"tier without a rate", `"sub_referral_pct":50,"max_depth":2,"tiers":[{"name":"T","min_referrals":1,"signup_bonus_cents":0,"revenue_share_pct":10}]`,
			[]int64{0, 0, 0, 0, 500, 1000, 0}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := newTestAPI(t)
			_, paid := a.addPlans("")
			ids := a.addChain("u0", "u1", "u2", "u3", "u4", "u5", "u6")
			a.setReferrals(`{"enabled":true,"revenue_share_pct":10,` + tt.settings + `}`)
			a.pay("p1", ids[6], paid.ID, 10000)
			a.wantEarned("payment", ids, tt.want...)
		})
	}
}

// TestReferralChainCycle uses relations that only a damaged state file can contain.
func TestReferralChainCycle(t *testing.T) {
	a := newTestAPI(t)
	_, paid := a.addPlans("")
	ids := a.addChain("a", "b", "c")
	a.setReferrer(ids[0], ids[1]) // a <-> b
	a.setReferrals(`{"enabled":true,"revenue_share_pct":50,"sub_referral_pct":100,"max_depth":5}`)
	a.pay("p1", ids[2], paid.ID, 1000) // enters the cycle from outside
	a.wantEarned("payment of c", ids, 500, 500, 0)
	a.pay("p2", ids[1], paid.ID, 1000) // b must not earn from their own payment
	a.wantEarned("payment of b", ids, 1000, 500, 0)
	a.setReferrer(ids[2], ids[2])
	a.pay("p3", ids[2], paid.ID, 1000)
	a.wantEarned("own referrer", ids, 1000, 500, 0)
}

func TestReferralChainSignup(t *testing.T) {
	a := newTestAPI(t)
	a.addPlans("")
	top := a.addUser("top", StatusActive, inDays(30))
	alice := a.addInviter("alice", 7)
	a.setReferrer(alice, top)
	a.setReferrals(`{"enabled":true,"signup_bonus_cents":1000,"sub_referral_pct":5}`)
	a.join(7, 101)
	a.wantEarned("direct only", []string{top, alice}, 0, 1000)
	a.setReferrals(`{"max_depth":2}`)
	friend := a.join(7, 102)
	a.wantEarned("chain", []string{top, alice}, 50, 2000)
	last := a.store.referralEvents[len(a.store.referralEvents)-1]
	if last.Kind != billing.ReferralSignup || last.Depth != 2 || last.ReferrerID != top || last.ReferredUserID != friend {
		t.Errorf("unexpected event: %+v", last)
	}
}

// TestReferralsOfStateWithoutChains loads a file in which the program runs without the fields for
// chains.
func TestReferralsOfStateWithoutChains(t *testing.T) {
	old := newTestAPI(t)
	_, paid := old.addPlans("")
	ids := old.addChain("a", "b", "c")
	old.setReferrals(`{"enabled":true,"revenue_share_pct":5,"tiers":[{"name":"T","min_referrals":1,"signup_bonus_cents":0,"revenue_share_pct":10}]}`)
	old.pay("p1", ids[2], paid.ID, 1000)
	data, err := old.store.MarshalState()
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	record := doc["billing"].(map[string]any)
	settings := record["referral_settings"].(map[string]any)
	delete(settings, "max_depth")
	delete(settings, "sub_referral_pct")
	delete(record["referral_events"].([]any)[0].(map[string]any), "depth")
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
	if got, want := store.ReferralSettings(), old.store.ReferralSettings(); !reflect.DeepEqual(got, want) || got.MaxDepth != 1 {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if got := store.referralEvents; len(got) != 1 || got[0].Depth != 1 {
		t.Errorf("unexpected events: %+v", got)
	}
}
