package api

// Tests of the free plan and of the grace period: what users get, when they lose it, and what a
// payment restores.

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/NeciMNK/orbita/internal/billing"
)

// addTier creates a speed tier with a surcharge equal to the price of addPlans, and returns its ID.
func (a *testAPI) addTier(name string) string {
	a.t.Helper()
	return call[map[string]any](a, "POST", "/speed-tiers",
		fmt.Sprintf(`{"name":%q,"max_mbps":10,"monthly_surcharge_cents":500}`, name), http.StatusCreated)["id"].(string)
}

// addPlans creates a perpetual free plan with a speed tier and a paid plan of 30 days.
func (a *testAPI) addPlans(freeTier string) (free, paid billing.Plan) {
	a.t.Helper()
	free = call[billing.Plan](a, "POST", "/plans", fmt.Sprintf(
		`{"name":"Free","currency":"EUR","duration_days":0,"traffic_limit_bytes":9,"speed_tier_id":%q,"is_free_plan":true}`, freeTier), http.StatusCreated)
	paid = call[billing.Plan](a, "POST", "/plans", `{"name":"Paid","price_cents":500,"currency":"EUR","duration_days":30}`, http.StatusCreated)
	return free, paid
}

// user returns the visible state of a user.
func (a *testAPI) user(id string) UserInfo {
	a.t.Helper()
	users := a.store.UserInfos()
	i := slices.IndexFunc(users, func(u UserInfo) bool { return u.ID == id })
	if i < 0 {
		a.t.Fatalf("no user %s", id)
	}
	return users[i]
}

// pay books a payment for a plan and returns the bought days.
func (a *testAPI) pay(ref, userID, planID string, cents int64) int {
	a.t.Helper()
	result, err := a.store.CreatePayment(Payment{ExternalRef: ref, UserID: userID, PlanID: planID, AmountCents: cents, Currency: "EUR"}, Actor{})
	if err != nil {
		a.t.Fatal(err)
	}
	return result.Entry.TermDays
}

func TestPlanDuration(t *testing.T) {
	a := newTestAPI(t)
	// Forgetting the duration must not create a perpetual plan, and a paid plan cannot be one.
	a.wantError("POST", "/plans", `{"name":"F","currency":"EUR","is_free_plan":true}`, http.StatusBadRequest)
	a.wantError("POST", "/plans", `{"name":"P","currency":"EUR","price_cents":5,"duration_days":0}`, http.StatusBadRequest)
	a.addPlans("")
	log := a.store.AuditLog()
	if p := log[0].Payload; log[0].Action != "plan.create" || p["duration_days"] != 0 || p["traffic_limit_bytes"] != int64(9) {
		t.Errorf("unexpected audit entry: %+v", log[0])
	}
}

func TestPerpetualFreePlanViaTelegram(t *testing.T) {
	a := newTestAPI(t)
	now := testNow
	a.store.now = func() time.Time { return now }
	slow := a.addTier("slow")
	free, paid := a.addPlans(slow)
	ctx, b := context.Background(), NewTelegramBackend(a.store, "")

	account, created, err := b.Start(ctx, 42, "", "")
	if err != nil || !created || account.ExpireAt != nil || account.TrafficLimitBytes != 9 {
		t.Fatalf("got %+v, %t, %v", account, created, err)
	}
	id := a.store.ListUsers()[0].ID
	if u := a.user(id); !u.IsFreePlan || u.PlanID != free.ID || u.SpeedTierID != slow {
		t.Errorf("unexpected user: %+v", u)
	}
	now = testNow.AddDate(20, 0, 0)
	if got, err := b.Status(ctx, 42); err != nil || got.Status != string(StatusActive) {
		t.Errorf("after 20 years: %+v, %v", got, err)
	}
	if got, err := b.Extend(ctx, 1, account.Username, -7); err != nil || got.ExpireAt != nil {
		t.Errorf("a negative extension gave the plan an end: %+v, %v", got, err)
	}
	// Saving the free plan card replaces the plan, which must not turn its tier into a paid one.
	if err := a.store.DeletePlan(free.ID, Actor{}); err != nil {
		t.Fatal(err)
	}
	if days := a.pay("r1", id, paid.ID, 500); days != 30 {
		t.Errorf("the full price bought %d days: the free tier cost a surcharge", days)
	}
	if u := a.user(id); u.IsFreePlan || u.SpeedTierID != "" || u.ExpireAt == nil || !u.ExpireAt.Equal(now.AddDate(0, 0, 30)) {
		t.Errorf("unexpected user after the payment: %+v", u)
	}
}

// TestExtendFreePlanStartsPaidTerm grants paid days to users on the perpetual free plan through both
// admin interfaces.
func TestExtendFreePlanStartsPaidTerm(t *testing.T) {
	ctx := context.Background()
	for name, extend := range map[string]func(a *testAPI, u UserInfo){
		"api": func(a *testAPI, u UserInfo) {
			call[User](a, "POST", "/users/"+u.ID+"/extend", `{"days":30}`, http.StatusOK)
		},
		"telegram": func(a *testAPI, u UserInfo) {
			got, err := NewTelegramBackend(a.store, "").Extend(ctx, 1, u.Username, 30)
			if err != nil || got.ExpireAt == nil || !got.ExpireAt.Equal(*inDays(30)) {
				a.t.Errorf("got %+v, %v", got, err)
			}
		},
	} {
		// check extends a free user and compares everything that the grant decides.
		check := func(t *testing.T, a *testAPI, id, planID, tierID string, limit int64, status UserStatus) {
			t.Helper()
			if u := a.user(id); !u.IsFreePlan || u.ExpireAt != nil {
				t.Fatalf("not on the perpetual free plan: %+v", u)
			}
			extend(a, a.user(id))
			if u := a.user(id); u.IsFreePlan || u.ExpireAt == nil || !u.ExpireAt.Equal(*inDays(30)) || u.Status != status ||
				u.PlanID != planID || u.SpeedTierID != tierID || u.TrafficLimitBytes != limit {
				t.Errorf("unexpected user after the grant: %+v", u)
			}
			log := a.store.AuditLog()
			if last := log[len(log)-1]; last.Action != "user.extend" || last.Payload["days"] != 30 {
				t.Errorf("unexpected audit entry: %+v", last)
			}
		}
		// start issues the free plan to a new user.
		start := func(t *testing.T) (a *testAPI, id, freeID string) {
			t.Helper()
			a = newTestAPI(t)
			free, _ := a.addPlans(a.addTier("slow"))
			if _, _, err := NewTelegramBackend(a.store, "").Start(ctx, 42, "", ""); err != nil {
				t.Fatal(err)
			}
			return a, a.store.ListUsers()[0].ID, free.ID
		}
		t.Run(name+"/new user", func(t *testing.T) {
			a, id, _ := start(t)
			check(t, a, id, "", "", 0, StatusActive)
		})
		t.Run(name+"/free plan deleted", func(t *testing.T) {
			a, id, freeID := start(t)
			if err := a.store.DeletePlan(freeID, Actor{}); err != nil {
				t.Fatal(err)
			}
			check(t, a, id, "", "", 0, StatusActive)
		})
		t.Run(name+"/own limit stays", func(t *testing.T) {
			a, id, _ := start(t)
			limit := int64(500)
			if _, err := a.store.UpdateUser(id, UserEdit{TrafficLimitBytes: &limit}, Actor{}); err != nil {
				t.Fatal(err)
			}
			check(t, a, id, "", "", limit, StatusActive)
		})
		t.Run(name+"/disabled stays disabled", func(t *testing.T) {
			a, id, _ := start(t)
			status := StatusDisabled
			if _, err := a.store.UpdateUser(id, UserEdit{Status: &status}, Actor{}); err != nil {
				t.Fatal(err)
			}
			check(t, a, id, "", "", 0, StatusDisabled)
		})
		t.Run(name+"/downgraded user", func(t *testing.T) {
			a := newTestAPI(t)
			fast := a.addTier("fast")
			_, paid := a.addPlans(a.addTier("slow"))
			id := a.addUser("alice", StatusActive, inDays(-1))
			if _, _, err := a.store.UpdateUserBilling(id, UserBilling{PlanID: &paid.ID, SpeedTierID: &fast}, Actor{}); err != nil {
				t.Fatal(err)
			}
			if n, err := a.store.DowngradeExpired(Actor{}); err != nil || n != 1 {
				t.Fatalf("got %d, %v", n, err)
			}
			check(t, a, id, paid.ID, fast, paid.TrafficLimitBytes, StatusActive)
		})
	}
}

func TestDowngradeToFreePlanWithSpeedTier(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(a *testAPI, userID, fast string)
		tier   string // expected after the payment: "fast", "other" or none
		days   int    // bought by the price of plan and surcharge
	}{
		{"restored", func(*testAPI, string, string) {}, "fast", 30},
		{"chosen meanwhile", func(a *testAPI, userID, _ string) {
			other := a.addTier("other")
			if _, _, err := a.store.UpdateUserBilling(userID, UserBilling{SpeedTierID: &other}, Actor{}); err != nil {
				a.t.Fatal(err)
			}
		}, "other", 30},
		{"deleted meanwhile", func(a *testAPI, _, fast string) {
			if err := a.store.DeleteSpeedTier(fast, Actor{}); err != nil {
				a.t.Fatal(err)
			}
		}, "", 60},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := newTestAPI(t)
			slow, fast := a.addTier("slow"), a.addTier("fast")
			free, paid := a.addPlans(slow)
			id := a.addUser("alice", StatusActive, inDays(-1))
			if _, _, err := a.store.UpdateUserBilling(id, UserBilling{PlanID: &paid.ID, SpeedTierID: &fast}, Actor{}); err != nil {
				t.Fatal(err)
			}
			if n, err := a.store.DowngradeExpired(Actor{}); err != nil || n != 1 {
				t.Fatalf("got %d, %v", n, err)
			}
			if u := a.user(id); !u.IsFreePlan || u.ExpireAt != nil || u.PlanID != free.ID || u.SpeedTierID != slow ||
				u.TrafficLimitBytes != 9 || u.Status != StatusActive {
				t.Errorf("unexpected user after the downgrade: %+v", u)
			}
			tt.change(a, id, fast)
			if days := a.pay("r1", id, "", 1000); days != tt.days {
				t.Errorf("got %d days, want %d", days, tt.days)
			}
			name := ""
			a.store.mu.RLock()
			if tier, ok := a.store.tier(a.store.find(id).SpeedTierID); ok {
				name = tier.Name
			}
			a.store.mu.RUnlock()
			if u := a.user(id); name != tt.tier || u.IsFreePlan || u.PlanID != paid.ID {
				t.Errorf("got tier %q, want %q: %+v", name, tt.tier, u)
			}
		})
	}
}

// TestGracePeriod checks that the longer of both periods counts, for the lockout as well as for the
// downgrade.
func TestGracePeriod(t *testing.T) {
	for _, tt := range []struct {
		name                 string
		user, squad, lasting int // days
		free                 bool
	}{
		{name: "none"},
		{name: "user only", user: 3, lasting: 3},
		{name: "squad only", squad: 5, lasting: 5},
		{name: "longer squad", user: 3, squad: 5, lasting: 5},
		{name: "longer user", user: 7, squad: 5, lasting: 7},
		{name: "free plan", user: 7, squad: 5, free: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := newTestAPI(t)
			now := testNow
			a.store.now = func() time.Time { return now }
			a.addPlans("")
			id := a.addUser("alice", StatusActive, inDays(0))
			a.store.mu.Lock()
			a.store.find(id).GraceDays, a.store.find(id).IsFreePlan = tt.user, tt.free
			a.store.mu.Unlock()
			squad := call[squadInfo](a, "POST", "/squads", fmt.Sprintf(`{"name":"S","grace_days":%d}`, tt.squad), http.StatusCreated)
			a.assign(id, squad.ID)
			events := recordEvents(a.store)
			source := NewSubscriptionSource(a.store, nil, nil)

			if end := testNow.AddDate(0, 0, tt.lasting); tt.lasting > 0 {
				now = end.Add(-time.Second)
				a.store.announceLifecycle()
				account, _, _ := source.Subscription(a.user(id).SubToken)
				if n, err := a.store.DowngradeExpired(Actor{}); err != nil || n != 0 || !account.Active() || a.user(id).Status != StatusActive {
					t.Errorf("during the grace period: %d downgrades (%v), %+v", n, err, account)
				}
				wantEvents(t, events)
				now = end
			}
			a.store.announceLifecycle()
			wantEvents(t, events, "user.expired")
			if got := a.user(id).Status; got != StatusExpired {
				t.Errorf("after the grace period: got %s", got)
			}
			want := 1
			if tt.free {
				want = 0 // already there
			}
			if n, err := a.store.DowngradeExpired(Actor{}); err != nil || n != want {
				t.Errorf("after the grace period: %d downgrades (%v), want %d", n, err, want)
			}
		})
	}
}

// TestShortenedTermKeepsGrace covers an admin who moves the expiry into the past: the grace days
// follow the new date.
func TestShortenedTermKeepsGrace(t *testing.T) {
	a := newTestAPI(t)
	id, grace := a.addUser("alice", StatusActive, inDays(1)), 5
	if _, err := a.store.UpdateUser(id, UserEdit{GraceDays: &grace}, Actor{}); err != nil {
		t.Fatal(err)
	}
	if u, err := a.store.ExtendUser(id, -3, Actor{}); err != nil || u.Status != StatusActive {
		t.Errorf("two days after the expiry: %s, %v", u.Status, err)
	}
	if _, err := a.store.ExtendUser(id, -5, Actor{}); err != nil || a.user(id).Status != StatusExpired {
		t.Errorf("after the grace period: %s, %v", a.user(id).Status, err)
	}
}

// TestFreePlanAndGraceSurviveRestart reads everything back through the API of a second panel.
func TestFreePlanAndGraceSurviveRestart(t *testing.T) {
	p := newPanel(t)
	slow, fast := p.addTier("slow"), p.addTier("fast")
	free, paid := p.addPlans(slow)
	user := call[User](p.testAPI, "POST", "/users", `{"username":"alice","expire_days":1}`, http.StatusCreated).ID
	if _, _, err := p.store.UpdateUserBilling(user, UserBilling{PlanID: &paid.ID, SpeedTierID: &fast}, Actor{}); err != nil {
		t.Fatal(err)
	}
	squad := call[squadInfo](p.testAPI, "POST", "/squads", fmt.Sprintf(`{"name":"S","grace_days":4,"user_ids":[%q]}`, user), http.StatusCreated)
	wantAudit := func(action string, days int) {
		t.Helper()
		if last := p.store.RecentAudit(1)[0]; last.Action != action || last.Payload["grace_days"] != days {
			t.Errorf("unexpected audit entry: %+v", last)
		}
	}
	wantAudit("squad.create", 4)
	if got := call[squadInfo](p.testAPI, "PUT", "/squads/"+squad.ID, `{"grace_days":6}`, http.StatusOK); got.GraceDays != 6 {
		t.Errorf("unexpected squad: %+v", got)
	}
	wantAudit("squad.update", 6)
	// Fields that are left out keep their value.
	if got := call[squadInfo](p.testAPI, "PUT", "/squads/"+squad.ID, `{"name":"T"}`, http.StatusOK); got.GraceDays != 6 {
		t.Errorf("unexpected squad: %+v", got)
	}

	next := p.restart()
	squads := call[[]squadInfo](next.testAPI, "GET", "/squads", "", http.StatusOK)
	if !slices.ContainsFunc(squads, func(s squadInfo) bool { return s.ID == squad.ID && s.GraceDays == 6 }) {
		t.Errorf("unexpected squads: %+v", squads)
	}
	if got := call[[]UserInfo](next.testAPI, "GET", "/users", "", http.StatusOK); got[0].EffectivePolicy.GraceDays != 6 {
		t.Errorf("unexpected user: %+v", got[0])
	}
	if plans := call[[]billing.Plan](next.testAPI, "GET", "/plans", "", http.StatusOK); !slices.Contains(plans, free) {
		t.Errorf("the perpetual plan is missing: %+v", plans)
	}

	// The tier from before a downgrade is known after another restart, too.
	next.store.now = func() time.Time { return testNow.AddDate(0, 0, 8) }
	if n, err := next.store.DowngradeExpired(Actor{}); err != nil || n != 1 {
		t.Fatalf("got %d, %v", n, err)
	}
	last := next.restart()
	if u := last.user(user); u.SpeedTierID != slow || u.ExpireAt != nil || !u.IsFreePlan {
		t.Errorf("unexpected user: %+v", u)
	}
	last.pay("r1", user, "", 1000)
	if u := last.user(user); u.SpeedTierID != fast || u.IsFreePlan {
		t.Errorf("unexpected user after the payment: %+v", u)
	}
}
