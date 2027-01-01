package api

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/NeciMNK/orbita/internal/billing"
	"github.com/NeciMNK/orbita/internal/tgbot"
)

// seededAPI is a testAPI with the default groups, whose IDs it returns by slug.
func seededAPI(t *testing.T) (*testAPI, map[string]string) {
	t.Helper()
	a := newTestAPI(t)
	if err := a.store.OpenState(StateOptions{}); err != nil {
		t.Fatal(err)
	}
	ids := make(map[string]string)
	for _, squad := range call[[]squadInfo](a, "GET", "/squads", "", http.StatusOK) {
		ids[squad.Slug] = squad.ID
	}
	return a, ids
}

// assign puts a user into exactly the given groups.
func (a *testAPI) assign(userID string, squadIDs ...string) UserInfo {
	a.t.Helper()
	quoted := make([]string, len(squadIDs))
	for i, id := range squadIDs {
		quoted[i] = fmt.Sprintf("%q", id)
	}
	return call[UserInfo](a, "PUT", "/users/"+userID+"/squads", `{"squad_ids":[`+strings.Join(quoted, ",")+`]}`, http.StatusOK)
}

func TestDefaultSquads(t *testing.T) {
	a, _ := seededAPI(t)
	got := make(map[string]squadInfo)
	for _, squad := range call[[]squadInfo](a, "GET", "/squads", "", http.StatusOK) {
		got[squad.Name] = squad
	}
	if len(got) != 5 {
		t.Fatalf("got %d squads: %+v", len(got), got)
	}
	for name, slug := range map[string]string{"Админы": "admins", "Для сервера": "server"} {
		if s := got[name]; s.Slug != slug || !s.IsSystem || !s.BillingExempt || !s.HideBillingUI || !s.UnlimitedWhileMember || s.IsDefaultFree {
			t.Errorf("%s: unexpected %+v", name, s)
		}
	}
	if s := got["Обычные пользователи"]; s.Slug != "regular" || !s.IsSystem || !s.IsDefaultFree || s.BillingExempt || s.UnlimitedWhileMember || s.MonthlyPriceCents != 0 || s.Features == nil {
		t.Errorf("unexpected regular squad: %+v", s)
	}
	if s := got["Платные"]; s.Slug != "paid" || s.MonthlyPriceCents != 50000 || s.Currency != "RUB" || s.BillingExempt ||
		!slices.Equal(s.Features, []string{"ai_pin", "all_nodes", "speed_boost"}) {
		t.Errorf("unexpected paid squad: %+v", s)
	}
}

func TestDefaultSquadsArePersistedOnce(t *testing.T) {
	dir := t.TempDir()
	open := func() *MemoryStore {
		t.Helper()
		store := NewMemoryStore()
		if err := store.OpenState(StateOptions{Dir: dir}); err != nil {
			t.Fatal(err)
		}
		return store
	}
	store := open()
	paid := store.Squads()[4]
	paid.Name, paid.DiscountPct = "VIP", 10
	if _, err := store.UpdateSquad(paid, nil, Actor{}); err != nil {
		t.Fatal(err)
	}
	squads := open().Squads()
	if len(squads) != 5 || !slices.ContainsFunc(squads, func(s Squad) bool {
		return s.ID == paid.ID && s.Name == "VIP" && s.DiscountPct == 10 && s.IsSystem && s.MonthlyPriceCents == 50000
	}) {
		t.Errorf("unexpected squads after a restart: %+v", squads)
	}

	// A file of an older version without squads gets the default ones as well.
	old := NewMemoryStore()
	data, err := old.MarshalState()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, stateFile)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	first := open().Squads()
	if again := open().Squads(); len(first) != 5 || len(again) != 5 || first[0].ID != again[0].ID {
		t.Errorf("the squads were not stored: %+v, %+v", first, again)
	}
}

func TestEffectiveGroupPolicy(t *testing.T) {
	a, ids := seededAPI(t)
	add := func(body string) string {
		t.Helper()
		return call[squadInfo](a, "POST", "/squads", body, http.StatusCreated).ID
	}
	half := add(`{"name":"half","discount_pct":50,"features":["speed_boost","ai_pin","ai_pin"]}`)
	cheap := add(`{"name":"cheap","monthly_price_cents":999,"currency":"EUR","discount_pct":10}`)
	hidden := add(`{"name":"hidden","hide_billing_ui":true}`)
	patient, brief := add(`{"name":"patient","grace_days":7}`), add(`{"name":"brief","grace_days":3}`)
	paidFeatures := "[ai_pin all_nodes speed_boost]"
	for _, tt := range []struct {
		name   string
		squads []string
		want   string
	}{
		{"none", nil, "{false false false 0 0 0  []}"},
		{"paid", []string{ids["paid"]}, "{false false false 0 0 50000 RUB " + paidFeatures + "}"},
		{"highest discount", []string{ids["paid"], half}, "{false false false 50 0 25000 RUB " + paidFeatures + "}"},
		{"lowest price", []string{ids["paid"], cheap}, "{false false false 10 0 899 EUR " + paidFeatures + "}"},
		{"hidden only", []string{ids["paid"], hidden}, "{false true false 0 0 50000 RUB " + paidFeatures + "}"},
		{"longest grace", []string{patient, brief}, "{false false false 0 7 0  []}"},
		// The exempt group wins although the user is also in a paying one.
		{"paid and admin", []string{ids["paid"], ids["admins"]}, "{true true true 100 0 0 RUB [ai_pin all_nodes home_networks priority_routing speed_boost]}"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			user := a.addUser(tt.name, StatusActive, nil)
			info := a.assign(user, tt.squads...)
			if got := fmt.Sprint(info.EffectivePolicy); got != tt.want {
				t.Errorf("got %s, want %s", got, tt.want)
			}
			if got := fmt.Sprint(a.store.EffectiveGroupPolicy(user)); got != tt.want {
				t.Errorf("EffectiveGroupPolicy: got %s, want %s", got, tt.want)
			}
		})
	}
	if got := fmt.Sprint(a.store.EffectiveGroupPolicy(unknownID)); got != "{false false false 0 0 0  []}" {
		t.Errorf("unknown user: %s", got)
	}
}

func TestUserSquads(t *testing.T) {
	a, ids := seededAPI(t)
	user := a.addUser("alice", StatusActive, nil)
	version := a.store.SubSettings().DataVersion
	if got := a.assign(user, strings.ToUpper(ids["paid"]), ids["admins"], ids["paid"]); !slices.Equal(got.SquadIDs, []string{ids["admins"], ids["paid"]}) {
		t.Errorf("unexpected groups: %v", got.SquadIDs)
	}
	if a.store.SubSettings().DataVersion == version {
		t.Error("cached subscriptions keep the old groups")
	}
	users := call[[]UserInfo](a, "GET", "/users", "", http.StatusOK)
	if len(users) != 1 || len(users[0].SquadIDs) != 2 || !users[0].EffectivePolicy.BillingExempt || users[0].Username != "alice" {
		t.Errorf("unexpected users: %+v", users)
	}
	log := a.store.AuditLog()
	if last := log[len(log)-1]; last.Action != "user.squads" || last.ResourceID != user {
		t.Errorf("unexpected audit entry: %+v", last)
	}

	path := "/users/" + user + "/squads"
	a.wantError("PUT", path, `{}`, http.StatusBadRequest)
	a.wantError("PUT", path, fmt.Sprintf(`{"squad_ids":[%q,%q]}`, ids["regular"], unknownID), http.StatusBadRequest)
	a.wantError("PUT", "/users/"+unknownID+"/squads", `{"squad_ids":[]}`, http.StatusNotFound)
	if got := a.store.UserInfos()[0].SquadIDs; len(got) != 2 {
		t.Errorf("a rejected request changed the groups: %v", got)
	}
	if got := a.assign(user); len(got.SquadIDs) != 0 {
		t.Errorf("unexpected groups: %v", got.SquadIDs)
	}
	if body := a.do("GET", "/users", "").Body.String(); !strings.Contains(body, `"squad_ids":[]`) || !strings.Contains(body, `"features":[]`) {
		t.Errorf("empty lists are null: %s", body)
	}
}

func TestUpdateSquad(t *testing.T) {
	a, ids := seededAPI(t)
	alice, bob := a.addUser("alice", StatusActive, nil), a.addUser("bob", StatusActive, nil)
	a.assign(alice, ids["admins"])
	path := "/squads/" + ids["admins"]

	// Fields that are left out keep their value, including the members.
	got := call[squadInfo](a, "PUT", path, `{"name":"Staff","is_system":false}`, http.StatusOK)
	if got.Name != "Staff" || !got.BillingExempt || !got.UnlimitedWhileMember || !got.IsSystem || got.MemberCount != 1 || len(got.Features) != 4 {
		t.Errorf("unexpected squad: %+v", got)
	}
	// A refused request must not write into the stored list of features.
	a.wantError("PUT", path, `{"features":["zzz","BAD"]}`, http.StatusBadRequest)
	if squad, err := a.store.Squad(ids["admins"]); err != nil || !slices.Equal(squad.Features, got.Features) {
		t.Errorf("the features changed: %v (%v)", squad.Features, err)
	}
	got = call[squadInfo](a, "PUT", path, fmt.Sprintf(`{"billing_exempt":false,"features":[],"user_ids":[%q,%q]}`, alice, bob), http.StatusOK)
	if got.BillingExempt || got.MemberCount != 2 || len(got.Features) != 0 {
		t.Errorf("unexpected squad: %+v", got)
	}
	call[squadInfo](a, "PUT", path+"/speed-limit", `{"guaranteed_mbps":1,"floating_cap_mbps":5}`, http.StatusOK)
	if got = call[squadInfo](a, "PUT", path, `{"user_ids":[]}`, http.StatusOK); got.MemberCount != 0 || got.FloatingCapMbps != 5 {
		t.Errorf("unexpected squad: %+v", got)
	}

	for body, status := range map[string]int{
		`{"name":"Платные"}`: http.StatusConflict, `{"slug":"paid"}`: http.StatusConflict, `{"name":""}`: http.StatusBadRequest,
		`{"slug":"A b"}`: http.StatusBadRequest, `{"monthly_price_cents":-1}`: http.StatusBadRequest,
		`{"monthly_price_cents":5,"currency":""}`: http.StatusBadRequest, `{"currency":"rub"}`: http.StatusBadRequest,
		`{"discount_pct":101}`: http.StatusBadRequest,
		`{"grace_days":-1}`:    http.StatusBadRequest, `{"grace_days":3651}`: http.StatusBadRequest, `{"routing_preset_id":"` + unknownID + `"}`: http.StatusBadRequest,
		`{"user_ids":["` + unknownID + `"]}`: http.StatusBadRequest,
	} {
		a.wantError("PUT", path, body, status)
	}
	a.wantError("PUT", "/squads/"+unknownID, `{"name":"x"}`, http.StatusNotFound)
}

func TestUnlimitedWhileMember(t *testing.T) {
	a, ids := seededAPI(t)
	if _, err := a.store.CreatePlan(billing.Plan{Name: "Free", Currency: "RUB", DurationDays: 30, IsFreePlan: true}, Actor{}); err != nil {
		t.Fatal(err)
	}
	events := recordEvents(a.store)
	lapsed, stored := a.addUser("lapsed", StatusActive, inDays(-5)), a.addUser("stored", StatusExpired, inDays(-5))
	disabled, payer := a.addUser("disabled", StatusDisabled, inDays(-5)), a.addUser("payer", StatusActive, inDays(-5))
	exempt := a.addUser("exempt", StatusActive, inDays(-5))
	*events = nil
	custom := call[squadInfo](a, "POST", "/squads", `{"name":"exempt","billing_exempt":true}`, http.StatusCreated).ID
	a.assign(lapsed, ids["admins"], ids["paid"])
	a.assign(stored, ids["server"])
	a.assign(disabled, ids["admins"])
	a.assign(payer, ids["paid"])
	a.assign(exempt, custom)

	status := func(id string) UserStatus {
		t.Helper()
		for _, u := range a.store.UserInfos() {
			if u.ID == id {
				return u.Status
			}
		}
		t.Fatal("unknown user")
		return ""
	}
	if status(lapsed) != StatusActive || status(stored) != StatusActive || status(disabled) != StatusDisabled || status(payer) != StatusExpired {
		t.Errorf("got %s, %s, %s, %s", status(lapsed), status(stored), status(disabled), status(payer))
	}
	a.store.announceLifecycle()
	wantEvents(t, events, "user.expired", "user.expired") // payer and exempt

	if n, err := a.store.DowngradeExpired(Actor{}); err != nil || n != 1 {
		t.Fatalf("%d users were downgraded, want 1 (%v)", n, err)
	}
	for _, u := range a.store.UserInfos() {
		if u.IsFreePlan != (u.ID == payer) {
			t.Errorf("%s: free plan is %t", u.Username, u.IsFreePlan)
		}
		if u.ID == lapsed {
			account, _, ok := NewSubscriptionSource(a.store, nil, nil).Subscription(u.SubToken)
			if !ok || !account.Active() || account.ExpireAt != nil {
				t.Errorf("unexpected subscription: %+v", account)
			}
		}
	}
	// The old expiry applies again without the group.
	a.assign(lapsed, ids["paid"])
	if status(lapsed) != StatusExpired {
		t.Errorf("got %s after leaving the group", status(lapsed))
	}
}

// TestPaymentKeepsAssignedSquads covers a group that was assigned during the free plan.
func TestPaymentKeepsAssignedSquads(t *testing.T) {
	a, ids := seededAPI(t)
	if _, err := a.store.CreatePlan(billing.Plan{Name: "Free", Currency: "RUB", DurationDays: 30, IsFreePlan: true}, Actor{}); err != nil {
		t.Fatal(err)
	}
	user := a.addUser("alice", StatusActive, inDays(-5))
	a.assign(user, ids["paid"])
	if n, err := a.store.DowngradeExpired(Actor{}); err != nil || n != 1 {
		t.Fatalf("got %d, %v", n, err)
	}
	a.assign(user, ids["regular"], ids["server"])
	if _, err := a.store.CreatePayment(Payment{ExternalRef: "r1", UserID: user, AmountCents: 5, Currency: "RUB", Days: 30}, Actor{}); err != nil {
		t.Fatal(err)
	}
	if got := a.store.UserInfos()[0].SquadIDs; !slices.Equal(got, []string{ids["server"], ids["paid"]}) {
		t.Errorf("unexpected groups: %v", got)
	}
}

func TestTelegramHidesBilling(t *testing.T) {
	a, ids := seededAPI(t)
	ctx, b := context.Background(), NewTelegramBackend(a.store, "")
	for i, name := range []string{"payer", "admin"} {
		id := a.addUser(name, StatusActive, inDays(2))
		a.store.mu.Lock()
		a.store.find(id).TelegramID = int64(i + 1)
		a.store.mu.Unlock()
		squads := []string{ids["paid"]}
		if name == "admin" {
			squads = append(squads, ids["admins"])
		}
		a.assign(id, squads...)
	}
	if _, err := a.store.UpdateBillingSettings(func(b *BillingSettings) { b.RemindDaysBefore = 3 }, Actor{}); err != nil {
		t.Fatal(err)
	}

	due, err := b.DueReminders(ctx)
	if err != nil || len(due) != 1 || due[0].TelegramID != 1 {
		t.Errorf("unexpected reminders: %+v (%v)", due, err)
	}
	if got, err := b.Status(ctx, 1); err != nil || got.HideBilling || got.ExpireAt == nil {
		t.Errorf("payer: %+v (%v)", got, err)
	}
	if got, err := b.Status(ctx, 2); err != nil || !got.HideBilling || got.ExpireAt != nil {
		t.Errorf("admin: %+v (%v)", got, err)
	}
	if _, err := b.Credit(ctx, 1); err != nil {
		t.Errorf("credit of the payer: %v", err)
	}
	if err := b.SetReminder(ctx, 1, 5); err != nil {
		t.Errorf("reminder of the payer: %v", err)
	}
	_, creditErr := b.Credit(ctx, 2)
	for what, err := range map[string]error{"credit": creditErr, "reminder": b.SetReminder(ctx, 2, 5)} {
		if _, ok := err.(tgbot.UserError); !ok {
			t.Errorf("%s of the admin: got %v", what, err)
		}
	}
}

func TestBatchFRoles(t *testing.T) {
	a := newAuthAPI(t)
	for role, want := range map[string][3]int{ // user squads, squad, alerts
		"owner":    {http.StatusNotFound, http.StatusNotFound, http.StatusOK},
		"operator": {http.StatusNotFound, http.StatusNotFound, http.StatusForbidden},
		"viewer":   {http.StatusForbidden, http.StatusForbidden, http.StatusForbidden},
	} {
		c := a.login(role)
		c.want("PUT", "/users/"+unknownID+"/squads", `{"squad_ids":[]}`, want[0])
		c.want("PUT", "/squads/"+unknownID, `{"name":"x"}`, want[1])
		c.want("PUT", "/alerts/config", `{}`, want[2])
		c.want("GET", "/alerts/config", "", http.StatusOK)
	}
}
