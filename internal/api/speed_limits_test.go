package api

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/shaper"
)

// TestNodesGetEffectiveSpeedLimits follows the limit of a user from every possible source down to
// the desired state of a node.
func TestNodesGetEffectiveSpeedLimits(t *testing.T) {
	a := newRoutingAPI(t)
	node, other := a.addNode("n1", "NL"), a.addNode("n2", "DE")
	call[hostInfo](a.testAPI, "POST", "/hosts", hostOn(t, node, "one", "one.example.com", 9443), http.StatusCreated)
	tier := func(name string, mbps int) string {
		return call[shaper.SpeedTier](a.testAPI, "POST", "/speed-tiers", fmt.Sprintf(`{"name":%q,"max_mbps":%d}`, name, mbps), http.StatusCreated).ID
	}
	slow, fast, unlimited := tier("slow", 10), tier("fast", 100), tier("unlimited", 0)
	_, paid := a.addPlans(slow)
	included := call[map[string]any](a.testAPI, "POST", "/plans",
		fmt.Sprintf(`{"name":"Included","price_cents":900,"currency":"EUR","duration_days":30,"speed_tier_id":%q}`, fast), http.StatusCreated)["id"].(string)
	user := a.addUser("alice", StatusActive, inDays(5))
	squad := call[squadInfo](a.testAPI, "POST", "/squads", `{"name":"S"}`, http.StatusCreated)

	limits := func(nodeID string) []shaper.UserLimit {
		t.Helper()
		a.service.Reconcile()
		state, err := a.hub.Sync(a.certs[nodeID], nodecontrol.HeartbeatReport{XrayRunning: true})
		if err != nil {
			t.Fatal(err)
		}
		return state.UserLimits
	}
	want := func(what string, mbps int) {
		t.Helper()
		got := limits(node)
		bps := int64(mbps) * 1_000_000
		if mbps == 0 && len(got) != 0 ||
			mbps > 0 && (len(got) != 1 || got[0] != shaper.UserLimit{UserID: user, UploadBps: bps, DownloadBps: bps}) {
			t.Errorf("%s: got %+v, want %d Mbit/s", what, got, mbps)
		}
	}
	assign := func(plan, tier string) {
		t.Helper()
		if _, _, err := a.store.UpdateUserBilling(user, UserBilling{PlanID: &plan, SpeedTierID: &tier}, Actor{}); err != nil {
			t.Fatal(err)
		}
	}
	squadCap := func(mbps int) {
		t.Helper()
		call[any](a.testAPI, "PUT", "/squads/"+squad.ID+"/speed-limit", fmt.Sprintf(`{"guaranteed_mbps":0,"floating_cap_mbps":%d}`, mbps), http.StatusOK)
	}

	want("no tier", 0)
	assign(paid.ID, "")
	want("plan without a tier", 0)
	assign(included, "")
	want("tier of the plan", 100)
	assign(included, slow)
	want("tier of the user", 10)
	assign(included, unlimited)
	want("unlimited tier of the user", 0)
	squadCap(40)
	want("squad of others", 0)
	a.assign(user, squad.ID)
	want("squad", 40)
	assign(included, slow)
	want("slower than the squad", 10)
	if got := limits(other); len(got) != 0 {
		t.Errorf("a node without the user got %+v", got)
	}

	assign(paid.ID, "")
	squadCap(0)
	a.store.mu.Lock()
	a.store.find(user).ExpireAt = inDays(-1)
	a.store.mu.Unlock()
	if n, err := a.store.DowngradeExpired(Actor{}); err != nil || n != 1 {
		t.Fatalf("got %d, %v", n, err)
	}
	want("free plan", 10)
}
