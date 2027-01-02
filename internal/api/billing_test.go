package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/NeciMNK/orbita/internal/billing"
	"github.com/NeciMNK/orbita/internal/importer"
	"github.com/NeciMNK/orbita/internal/protocol"
	"github.com/NeciMNK/orbita/internal/tgbot"
	"github.com/NeciMNK/orbita/internal/webhooks"
)

// recordEvents collects the published events as "event {json}".
func recordEvents(store *MemoryStore) *[]string {
	events := &[]string{}
	store.OnEvent(func(event webhooks.Event, data any) {
		body, _ := json.Marshal(data)
		*events = append(*events, string(event)+" "+string(body))
	})
	return events
}

// wantEvents compares the names of the collected events and clears them.
func wantEvents(t *testing.T, events *[]string, want ...string) {
	t.Helper()
	var got []string
	for _, e := range *events {
		name, _, _ := strings.Cut(e, " ")
		got = append(got, name)
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("events: got %v, want %v", got, want)
	}
	*events = nil
}

func TestPlansAndLedger(t *testing.T) {
	a := newTestAPI(t)
	events := recordEvents(a.store)
	user := a.addUser("alice", StatusActive, inDays(1))
	wantEvents(t, events, "user.created")

	if body := a.do("GET", "/ledger", "").Body.String(); body != `{"entries":[],"totals":[],"monthly_server_costs":[]}` {
		t.Errorf("empty ledger rendered as %s", body)
	}
	tier := call[map[string]any](a, "POST", "/speed-tiers", `{"name":"fast","max_mbps":100}`, http.StatusCreated)["id"].(string)
	plan := call[billing.Plan](a, "POST", "/plans", fmt.Sprintf(
		`{"id":"chosen","name":"Monthly","price_cents":500,"currency":"EUR","duration_days":30,"speed_tier_id":%q}`, tier), http.StatusCreated)
	if !uuidPattern.MatchString(plan.ID) || plan.SpeedTierID != tier {
		t.Errorf("unexpected plan: %+v", plan)
	}
	a.wantError("POST", "/plans", `{"name":"Monthly","currency":"EUR","duration_days":30}`, http.StatusConflict)
	a.wantError("POST", "/plans", `{"name":"Other","currency":"EUR"}`, http.StatusBadRequest)
	a.wantError("POST", "/plans", fmt.Sprintf(`{"name":"Other","currency":"EUR","duration_days":30,"speed_tier_id":%q}`, unknownID), http.StatusBadRequest)
	call[map[string]string](a, "DELETE", "/speed-tiers/"+tier, "", http.StatusOK)
	if plans := call[[]billing.Plan](a, "GET", "/plans", "", http.StatusOK); len(plans) != 1 || plans[0].SpeedTierID != "" {
		t.Errorf("unexpected plans: %+v", plans)
	}

	entry := call[billing.LedgerEntry](a, "POST", "/ledger", fmt.Sprintf(
		`{"kind":"income","amount_cents":500,"currency":"EUR","user_id":%q,"plan_id":%q}`, user, plan.ID), http.StatusCreated)
	if entry.ID == "" || !entry.CreatedAt.Equal(testNow) {
		t.Errorf("unexpected entry: %+v", entry)
	}
	if len(*events) != 1 || !strings.Contains((*events)[0], `"amount_cents":500`) {
		t.Errorf("unexpected event: %v", *events)
	}
	wantEvents(t, events, "payment.succeeded")
	call[billing.LedgerEntry](a, "POST", "/ledger", `{"kind":"income","amount_cents":1,"currency":"EUR"}`, http.StatusCreated)
	call[billing.LedgerEntry](a, "POST", "/ledger", `{"kind":"expense","amount_cents":200,"currency":"EUR"}`, http.StatusCreated)
	wantEvents(t, events) // neither was paid by a user

	got := call[ledgerSummary](a, "GET", "/ledger?limit=1", "", http.StatusOK)
	if len(got.Entries) != 1 || got.Entries[0].Kind != billing.KindExpense || len(got.Totals) != 1 || got.Totals[0].NetCents != 301 {
		t.Errorf("unexpected ledger: %+v", got)
	}
	for _, body := range []string{
		`{}`, `{"kind":"income","amount_cents":-5,"currency":"EUR"}`,
		`{"kind":"income","amount_cents":5,"currency":"EUR","user_id":"` + unknownID + `"}`,
		`{"kind":"income","amount_cents":5,"currency":"EUR","plan_id":"` + unknownID + `"}`,
	} {
		a.wantError("POST", "/ledger", body, http.StatusBadRequest)
	}
	a.wantError("GET", "/ledger?limit=0", "", http.StatusBadRequest)
	call[map[string]string](a, "DELETE", "/plans/"+plan.ID, "", http.StatusOK)
	a.wantError("DELETE", "/plans/"+plan.ID, "", http.StatusNotFound)
}

func TestLifecycleEvents(t *testing.T) {
	a := newTestAPI(t)
	events := recordEvents(a.store)
	expired := a.addUser("expired", StatusActive, inDays(-1))
	limited := a.addUser("limited", StatusActive, inDays(5))
	a.addUser("fine", StatusActive, nil)
	a.store.mu.Lock()
	u := a.store.find(limited)
	u.TrafficLimitBytes, u.TrafficUsedBytes = 10, 10
	a.store.mu.Unlock()
	*events = nil

	a.store.announceLifecycle()
	for _, e := range *events {
		if strings.Contains(e, "token") || strings.Contains(e, "uuid") {
			t.Errorf("the event contains credentials: %s", e)
		}
	}
	wantEvents(t, events, "user.expired", "user.traffic_exceeded")
	a.store.announceLifecycle()
	wantEvents(t, events) // only once

	for _, days := range []int{3, -3} { // reactivate, then let it expire again
		call[User](a, "POST", "/users/"+expired+"/extend", fmt.Sprintf(`{"days":%d}`, days), http.StatusOK)
		a.store.announceLifecycle()
	}
	wantEvents(t, events, "user.extended", "user.extended", "user.expired")
}

func TestWebhookRoutes(t *testing.T) {
	a := newTestAPI(t)
	if code := a.do("GET", "/webhooks", "").Code; code != http.StatusNotFound {
		t.Errorf("without a dispatcher: got %d", code)
	}
	hooks := webhooks.NewDispatcher(webhooks.Options{})
	defer hooks.Close()
	a.handler = NewHandler(Options{Registry: protocol.NewRegistry(), Store: a.store, Webhooks: hooks, disableAuth: true})

	const target = "https://hooks.example.com/token-in-url"
	created := call[webhookInfo](a, "POST", "/webhooks", `{"url":"`+target+`","events":["user.created"]}`, http.StatusCreated)
	if created.Secret == "" {
		t.Error("the generated secret is not returned")
	}
	if body := a.do("GET", "/webhooks", "").Body.String(); !strings.Contains(body, target) || strings.Contains(body, "secret") {
		t.Errorf("unexpected list: %s", body)
	}
	if text := fmt.Sprintf("%+v", a.store.AuditLog()); !strings.Contains(text, "webhook.create") ||
		strings.Contains(text, "token-in-url") || strings.Contains(text, created.Secret) {
		t.Errorf("unexpected audit log: %s", text)
	}
	a.wantError("POST", "/webhooks", `{"url":"https://169.254.169.254/","events":["user.created"]}`, http.StatusBadRequest)
	a.wantError("POST", "/webhooks", `{"url":"`+target+`","events":[]}`, http.StatusBadRequest)
	call[map[string]string](a, "DELETE", "/webhooks/"+created.ID, "", http.StatusOK)
	a.wantError("DELETE", "/webhooks/"+created.ID, "", http.StatusNotFound)
}

func TestPhase8Permissions(t *testing.T) {
	a := newAuthAPI(t)
	hooks := webhooks.NewDispatcher(webhooks.Options{})
	defer hooks.Close()
	a.handler = NewHandler(Options{
		Registry: protocol.NewRegistry(), Store: a.store, Webhooks: hooks, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	anonymous := &client{authAPI: a, ip: "192.0.2.1"}
	for _, route := range []string{
		"GET /plans", "POST /plans", "DELETE /plans/" + unknownID, "GET /ledger", "POST /ledger",
		"GET /webhooks", "POST /webhooks", "DELETE /webhooks/" + unknownID, "POST /import/dry-run", "POST /import/apply",
	} {
		method, path, _ := strings.Cut(route, " ")
		anonymous.want(method, path, "", http.StatusUnauthorized)
	}
	// An empty object gets past the guard and is then refused as invalid.
	const denied, invalid = http.StatusForbidden, http.StatusBadRequest
	for role, want := range map[string]struct{ write, imports int }{
		"owner": {invalid, invalid}, "operator": {invalid, denied}, "viewer": {denied, denied},
	} {
		c := a.login(role)
		c.want("GET", "/ledger", "", http.StatusOK)
		c.want("GET", "/plans", "", http.StatusOK)
		for _, path := range []string{"/plans", "/ledger", "/webhooks"} {
			c.want("POST", path, `{}`, want.write)
		}
		for _, path := range []string{"/import/dry-run", "/import/apply"} {
			c.want("POST", path, `{}`, want.imports)
		}
		if role == "viewer" {
			c.want("GET", "/webhooks", "", denied)
		}
	}
}

func TestImportKeepsSubscriptions(t *testing.T) {
	a := newTestAPI(t)
	events := recordEvents(a.store)
	const (
		uuid  = "AAAAAAAA-0000-4000-8000-00000000000A" // upper case must survive
		token = "Token_Of-Alice_0123456789"
	)
	bundle := `{"version":1,"users":[
		{"username":"alice","vless_uuid":"` + uuid + `","sub_token":"` + token + `","expire_at":"2030-02-01T00:00:00+02:00",
		 "traffic_limit_bytes":100,"traffic_used_bytes":40,"is_trusted":true,"is_friend":true,"is_non_paying":true,
		 "grace_days":5,"is_free_plan":true,"telegram_id":42},
		{"username":"old","vless_uuid":"bbbbbbbb-0000-4000-8000-00000000000b","sub_token":"token-of-old-0123456789","expire_at":"2020-01-01T00:00:00Z"},
		{"username":"alice","vless_uuid":"cccccccc-0000-4000-8000-00000000000c","sub_token":"token-of-other-0123456789"}]}`

	dry := call[importer.Report](a, "POST", "/import/dry-run", bundle, http.StatusOK)
	if dry.Created != 2 || dry.Conflicts != 1 || !dry.Results[0].ParityOK || len(a.store.ListUsers()) != 0 || len(a.store.AuditLog()) != 0 {
		t.Fatalf("unexpected dry run: %+v", dry)
	}
	applied := call[importer.Report](a, "POST", "/import/apply", bundle, http.StatusOK)
	if applied.Created != 2 || applied.Conflicts != 1 || !applied.Results[0].ParityOK || !applied.Results[1].ParityOK {
		t.Fatalf("unexpected import: %+v", applied)
	}
	account, _, ok := NewSubscriptionSource(a.store, nil, nil).Subscription(token)
	if !ok || account.VLESSUUID != uuid || account.TrafficLimitBytes != 100 || account.TrafficUsedBytes != 40 ||
		!account.ExpireAt.Equal(time.Date(2030, 1, 31, 22, 0, 0, 0, time.UTC)) {
		t.Errorf("the subscription changed: %+v", account)
	}
	users := call[[]User](a, "GET", "/users", "", http.StatusOK)
	if u := users[1]; u.SubToken != token || !u.IsTrusted || !u.IsFriend || !u.IsNonPaying || !u.IsFreePlan || u.GraceDays != 5 || u.TelegramID != 42 {
		t.Errorf("unexpected user: %+v", u)
	}
	a.store.announceLifecycle()
	wantEvents(t, events) // not even for the user who expired long ago
	if err := a.store.freePlans.Claim(42); !errors.Is(err, billing.ErrFreePlanUsed) {
		t.Errorf("an imported free user can get another free plan: %v", err)
	}
	if again := call[importer.Report](a, "POST", "/import/apply", bundle, http.StatusOK); again.Existing != 2 || again.Created != 0 {
		t.Errorf("unexpected repeated import: %+v", again)
	}
	a.wantError("POST", "/import/apply", `{"version":1,"users":[{"expires":1}]}`, http.StatusBadRequest)
}

func TestTelegramBackend(t *testing.T) {
	a := newTestAPI(t)
	now := testNow
	a.store.now = func() time.Time { return now }
	ctx := context.Background()
	b := NewTelegramBackend(a.store, "https://sub.example.com")
	refused := func(what string, err error) {
		t.Helper()
		var refusal tgbot.UserError
		if !errors.As(err, &refusal) {
			t.Errorf("%s: got %v", what, err)
		}
	}
	_, _, err := b.Start(ctx, 42, "", "")
	refused("no free plan", err)
	if _, err := a.store.CreatePlan(billing.Plan{Name: "Free", Currency: "EUR", DurationDays: 3, TrafficLimitBytes: 9, IsFreePlan: true}, Actor{}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.store.CreateSquad(Squad{Name: "free", IsDefaultFree: true}, nil, Actor{}); err != nil {
		t.Fatal(err)
	}
	_, err = b.Status(ctx, 42)
	refused("status without account", err)

	alice, created, err := b.Start(ctx, 42, "", "")
	if err != nil || !created || alice.TrafficLimitBytes != 9 || !alice.ExpireAt.Equal(*inDays(3)) ||
		!strings.HasPrefix(alice.SubscriptionURL, "https://sub.example.com/sub/") {
		t.Fatalf("got %+v, %t, %v", alice, created, err)
	}
	if !alice.FreePlan {
		t.Error("the bot does not learn about the free plan")
	}
	if n := a.store.Squads()[0].MemberCount(); n != 1 {
		t.Errorf("the free squad has %d members", n)
	}
	if again, created, err := b.Start(ctx, 42, "", ""); err != nil || created || again.SubscriptionURL != alice.SubscriptionURL {
		t.Errorf("second start: got %+v, %t, %v", again, created, err)
	}
	_, err = b.Credit(ctx, 42)
	refused("credit on the free plan", err)

	// Without the account, the Telegram ID still counts as served.
	a.store.mu.Lock()
	a.store.find(a.store.users[0].ID).TelegramID = 0
	a.store.users[0].Username = "renamed"
	a.store.mu.Unlock()
	_, _, err = b.Start(ctx, 42, "", "")
	refused("second free plan", err)

	a.store.mu.Lock()
	a.store.users[0].TelegramID, a.store.users[0].IsFreePlan = 42, false // upgraded
	a.store.mu.Unlock()
	if got, err := b.Credit(ctx, 42); err != nil || !got.ExpireAt.Equal(*inDays(3 + billing.CreditDays)) {
		t.Errorf("credit: got %+v, %v", got, err)
	}
	now = testNow.AddDate(0, 0, 29)
	_, err = b.Credit(ctx, 42)
	refused("second credit within 30 days", err)
	now = testNow.AddDate(0, 0, 30)
	if _, err = b.Credit(ctx, 42); err != nil {
		t.Errorf("credit after 30 days: %v", err)
	}

	code, _, err := b.Invite(ctx, 42)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = b.Start(ctx, 43, "", "wrong")
	refused("wrong invite code", err)
	if _, created, err := b.Start(ctx, 43, "", code); err != nil || !created {
		t.Errorf("invited user: got %t, %v", created, err)
	}
	_, _, err = b.Start(ctx, 44, "", code)
	refused("used invite code", err)
	for range maxOpenInvites {
		if code, _, err = b.Invite(ctx, 42); err != nil {
			t.Fatal(err)
		}
	}
	_, _, err = b.Invite(ctx, 42)
	refused("too many invites", err)
	now = now.Add(inviteTTL)
	_, _, err = b.Start(ctx, 44, "", code)
	refused("expired invite code", err)
	if _, _, err = b.Invite(ctx, 42); err != nil {
		t.Errorf("expired codes still count: %v", err)
	}

	if _, err := b.Extend(ctx, 1, "tg_43", 7); err != nil {
		t.Error(err)
	}
	log := a.store.AuditLog()
	if last := log[len(log)-1]; last.Action != "user.extend" || last.AdminUsername != "telegram:1" || last.Payload["days"] != 7 {
		t.Errorf("unexpected audit entry: %+v", last)
	}
	_, err = b.Extend(ctx, 1, "nobody", 7)
	refused("unknown user", err)
}
