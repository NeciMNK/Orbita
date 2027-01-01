package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/NeciMNK/orbita/internal/alerts"
	"github.com/NeciMNK/orbita/internal/netproxy"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/protocol"
	"github.com/NeciMNK/orbita/internal/routing"
	"github.com/NeciMNK/orbita/internal/subserver"
)

// domains returns the domains in the catalog of a user.
func (a *routingAPI) domains(userID string) []string {
	out := []string{}
	for _, h := range NewSubscriptionSource(a.store, a.hub, nil).Catalog(userID).Hosts {
		out = append(out, h.Domain)
	}
	return out
}

func (a *routingAPI) wantDomains(what, userID string, want ...string) {
	a.t.Helper()
	if got := a.domains(userID); !slices.Equal(got, append([]string{}, want...)) {
		a.t.Errorf("%s: got %v, want %v", what, got, want)
	}
}

// newHost creates a host with the domain <name>.example.com.
func (a *routingAPI) newHost(node, name string, port int) string {
	a.t.Helper()
	body := strings.Replace(hostOn(a.t, node, name, "www.sni.example", port), "nl.example.net", name+".example.com", 1)
	return call[hostInfo](a.testAPI, "POST", "/hosts", body, http.StatusCreated).ID
}

func (a *routingAPI) addSquad(name string, fields string, members ...string) string {
	a.t.Helper()
	users, _ := json.Marshal(append([]string{}, members...))
	return call[squadInfo](a.testAPI, "POST", "/squads", fmt.Sprintf(`{"name":%q,"user_ids":%s%s}`, name, users, fields), http.StatusCreated).ID
}

func TestAccessPolicyLimitsSubscriptionsAndNodes(t *testing.T) {
	a := newRoutingAPI(t)
	n1, n2 := a.addNode("n1", "NL"), a.addNode("n2", "DE")
	alice, bob, carol := a.addUser("alice", StatusActive, nil), a.addUser("bob", StatusActive, nil), a.addUser("carol", StatusActive, nil)
	squad := a.addSquad("vip", "", bob)
	h1 := a.newHost(n1, "one", 9441)
	a.newHost(n2, "two", 9442)
	set := func(path, mode string, users, squads []string) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"mode": mode, "allowed_user_ids": users, "allowed_squad_ids": squads})
		call[any](a.testAPI, "PUT", path+"/access-policy", string(body), http.StatusOK)
	}
	a.wantDomains("open", carol, "one.example.com", "two.example.com")

	// Users and squads in one policy: either is enough.
	set("/hosts/"+h1, "allowlist", []string{alice}, []string{squad})
	a.wantDomains("user", alice, "one.example.com", "two.example.com")
	a.wantDomains("squad", bob, "one.example.com", "two.example.com")
	a.wantDomains("neither", carol, "two.example.com")
	// Somebody who remembers the address of the server must not get in either.
	if config := a.config(n1); !strings.Contains(config, alice) || !strings.Contains(config, bob) || strings.Contains(config, carol) {
		t.Errorf("the node accepts the wrong users: %s", config)
	}
	if config := a.config(n2); !strings.Contains(config, carol) {
		t.Error("another node lost a user")
	}

	// The node and the host must both agree.
	set("/nodes/"+n1, "allowlist", []string{bob, carol}, []string{})
	a.wantDomains("only the host", alice, "two.example.com")
	a.wantDomains("both", bob, "one.example.com", "two.example.com")
	a.wantDomains("only the node", carol, "two.example.com")
	set("/hosts/"+h1, "allowlist", []string{}, []string{})
	a.wantDomains("an empty list admits nobody", bob, "two.example.com")
	set("/hosts/"+h1, "all", []string{alice}, []string{})
	a.wantDomains("open again", carol, "one.example.com", "two.example.com")
	if before := a.version(n1); true {
		if a.service.Reconcile(); a.version(n1) != before {
			t.Error("a tick without a change restarts Xray")
		}
	}
}

func TestBoundHosts(t *testing.T) {
	a := newRoutingAPI(t)
	node := a.addNode("n1", "NL")
	h1, h2, h3 := a.newHost(node, "one", 9441), a.newHost(node, "two", 9442), a.newHost(node, "three", 9443)
	alice := a.addUser("alice", StatusActive, nil)
	a.addSquad("free", "", alice)
	a.wantDomains("a group without bound hosts", alice, "one.example.com", "two.example.com", "three.example.com")

	first := a.addSquad("first", fmt.Sprintf(`,"bound_host_ids":[%q,%q,%q]`, h2, h1, h2), alice)
	a.addSquad("second", fmt.Sprintf(`,"bound_host_ids":[%q]`, strings.ToUpper(h2)), alice)
	a.wantDomains("the union without repetitions", alice, "one.example.com", "two.example.com")
	info := call[UserInfo](a.testAPI, "PUT", "/users/"+alice, fmt.Sprintf(`{"bound_host_ids":[%q,%q]}`, h3, h1), http.StatusOK)
	if !slices.Equal(info.BoundHostIDs, []string{h3, h1}) {
		t.Errorf("unexpected user: %v", info.BoundHostIDs)
	}
	a.wantDomains("with hosts of the user", alice, "one.example.com", "two.example.com", "three.example.com")
	call[any](a.testAPI, "PUT", "/users/"+alice, `{"bound_host_ids":[]}`, http.StatusOK)

	// The access policy applies on top.
	call[any](a.testAPI, "PUT", "/hosts/"+h2+"/access-policy", `{"mode":"allowlist"}`, http.StatusOK)
	a.wantDomains("bound but not allowed", alice, "one.example.com")
	call[any](a.testAPI, "PUT", "/hosts/"+h2+"/access-policy", `{"mode":"all"}`, http.StatusOK)

	// Every format contains each host once.
	registry, err := protocol.NewBuiltinRegistry()
	if err != nil {
		t.Fatal(err)
	}
	sub := subserver.NewHandler(subserver.Options{Source: NewSubscriptionSource(a.store, a.hub, nil), Registry: registry})
	rec := httptest.NewRecorder()
	sub.ServeHTTP(rec, httptest.NewRequest("GET", "/sub/"+a.store.find(alice).SubToken+"?format=clash", nil))
	if n := strings.Count(rec.Body.String(), "two.example.com"); rec.Code != http.StatusOK || n != 1 || strings.Contains(rec.Body.String(), "three.example.com") {
		t.Errorf("status %d, the host occurs %d times:\n%s", rec.Code, n, rec.Body)
	}

	// Updates keep the list if it is missing, and deleting the last bound host must not open all.
	if got := call[squadInfo](a.testAPI, "PUT", "/squads/"+first, `{"name":"renamed"}`, http.StatusOK); !slices.Equal(got.BoundHostIDs, []string{h2, h1}) {
		t.Errorf("the bound hosts changed: %v", got.BoundHostIDs)
	}
	call[any](a.testAPI, "DELETE", "/hosts/"+h1, "", http.StatusOK)
	call[any](a.testAPI, "DELETE", "/hosts/"+h2, "", http.StatusOK)
	a.wantDomains("all bound hosts deleted", alice)
	call[any](a.testAPI, "PUT", "/squads/"+first, fmt.Sprintf(`{"bound_host_ids":[%q]}`, h1), http.StatusOK)
	a.wantError("PUT", "/squads/"+first, fmt.Sprintf(`{"bound_host_ids":[%q]}`, unknownID), http.StatusBadRequest)
	a.wantError("PUT", "/users/"+alice, fmt.Sprintf(`{"bound_host_ids":[%q]}`, unknownID), http.StatusBadRequest)
}

func TestUserEdit(t *testing.T) {
	a := newTestAPI(t)
	id := a.addUser("alice", StatusActive, inDays(5))
	a.addUser("bob", StatusActive, nil)
	squad, err := a.store.AddSquad()
	if err != nil {
		t.Fatal(err)
	}
	a.store.AddTraffic([]nodecontrol.UserTraffic{{User: id, UplinkBytes: 10, DownlinkBytes: 20}})
	old, version := *a.store.find(id), a.version()

	// An empty change keeps everything.
	if got := call[UserInfo](a, "PUT", "/users/"+id, `{}`, http.StatusOK); !reflect.DeepEqual(got.User, a.store.snapshot(&old)) {
		t.Errorf("an empty change had an effect:\n got %+v\nwant %+v", got.User, old)
	}
	got := call[UserInfo](a, "PUT", "/users/"+id, fmt.Sprintf(`{"username":"alice2","status":"disabled","expire_at":null,
		"traffic_limit_bytes":500,"reset_traffic":true,"comment":"pays in cash\nmostly","ip_limit":2,"hwid_limit":3,"is_free_plan":true,
		"is_trusted":true,"is_friend":true,"is_non_paying":true,"grace_days":4,"telegram_id":77,"squad_ids":[%q],
		"external_links":["vless://x@y.example:443#Z"],"external_sub_urls":["https://other.example/sub"],
		"regenerate_sub_token":true,"regenerate_uuid":true}`, strings.ToUpper(squad)), http.StatusOK)
	want := User{
		ID: id, Username: "alice2", Status: StatusDisabled, TrafficLimitBytes: 500, Comment: "pays in cash\nmostly", IPLimit: 2, HWIDLimit: 3,
		IsFreePlan: true, IsTrusted: true, IsFriend: true, IsNonPaying: true, GraceDays: 4, TelegramID: 77, BoundHostIDs: []string{},
		ExternalLinks: []string{"vless://x@y.example:443#Z"}, ExternalSubURLs: []string{"https://other.example/sub"},
		SubToken: got.SubToken, VLESSUUID: got.VLESSUUID,
	}
	if !reflect.DeepEqual(got.User, want) || !slices.Equal(got.SquadIDs, []string{squad}) || !got.EffectiveIsTrusted {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
	if len(got.SubToken) != 43 || got.SubToken == old.SubToken || got.VLESSUUID == old.VLESSUUID || !uuidPattern.MatchString(got.VLESSUUID) {
		t.Error("the credentials were not replaced")
	}
	source := NewSubscriptionSource(a.store, nil, nil)
	if _, _, ok := source.Subscription(old.SubToken); ok {
		t.Error("the old link still works")
	}
	if account, _, ok := source.Subscription(got.SubToken); !ok || account.ID != id {
		t.Error("the new link does not work")
	}
	if history, err := a.store.TrafficHistory(id); err != nil || len(history) != 1 || history[0].TotalBytes != 30 {
		t.Errorf("the reset lost the traffic: %+v (%v)", history, err)
	}
	if a.version() <= version {
		t.Error("cached subscriptions keep the old UUID")
	}
	log := a.store.AuditLog()
	if last := log[len(log)-1]; last.Action != "user.update" || last.ResourceID != id {
		t.Errorf("unexpected audit entry: %+v", last)
	}
	if text := fmt.Sprint(log); strings.Contains(text, got.SubToken) || strings.Contains(text, got.VLESSUUID) || strings.Contains(text, "y.example") {
		t.Error("the audit log contains credentials")
	}

	expiry := `{"status":"active","expire_at":"2030-02-01T00:00:00+02:00"}`
	if got := call[UserInfo](a, "PUT", "/users/"+id, expiry, http.StatusOK); got.Status != StatusActive || got.ExpireAt.Format("2006-01-02T15Z07:00") != "2030-01-31T22Z" {
		t.Errorf("unexpected term: %+v", got.User)
	}
	if got := call[UserInfo](a, "PUT", "/users/"+id, `{"expire_at":"2029-01-01T00:00:00Z"}`, http.StatusOK); got.Status != StatusExpired {
		t.Errorf("a term in the past: %s", got.Status)
	}
	if got := call[UserInfo](a, "PUT", "/users/"+id, `{"expire_at":null}`, http.StatusOK); got.Status != StatusActive || got.ExpireAt != nil {
		t.Errorf("a removed term: %+v", got.User)
	}
}

func TestUserEditRejects(t *testing.T) {
	a := newTestAPI(t)
	id, bob := a.addUser("alice", StatusActive, nil), a.addUser("bob", StatusActive, nil)
	call[any](a, "PUT", "/users/"+bob, `{"telegram_id":5}`, http.StatusOK)
	before := len(a.store.AuditLog())
	for body, status := range map[string]int{
		`{"username":"bob"}`: http.StatusConflict, `{"telegram_id":5}`: http.StatusConflict, `{"username":""}`: http.StatusBadRequest,
		`{"status":"expired"}`: http.StatusBadRequest, `{"status":""}`: http.StatusBadRequest, `{"expire_at":"soon"}`: http.StatusBadRequest,
		`{"expire_at":"9999-12-31T23:59:59-12:00"}`: http.StatusBadRequest, `{"expire_at":"0000-01-01T00:00:00+12:00"}`: http.StatusBadRequest,
		`{"traffic_limit_bytes":-1}`: http.StatusBadRequest, `{"grace_days":-1}`: http.StatusBadRequest, `{"ip_limit":-1}`: http.StatusBadRequest,
		`{"hwid_limit":99999}`: http.StatusBadRequest, `{"telegram_id":-1}`: http.StatusBadRequest, `{"comment":"a\u0000"}`: http.StatusBadRequest,
		`{"squad_ids":["` + unknownID + `"]}`: http.StatusBadRequest, `{"external_links":["javascript:alert(1)"]}`: http.StatusBadRequest,
		`{"external_links":["vless://a\nss://b"]}`: http.StatusBadRequest, `{"external_sub_urls":["http://x.example"]}`: http.StatusBadRequest,
		`{"external_sub_urls":[""]}`: http.StatusBadRequest,
		// One bad field must keep the good ones from being stored.
		`{"comment":"x","username":"new","squad_ids":["` + unknownID + `"]}`: http.StatusBadRequest,
	} {
		a.wantError("PUT", "/users/"+id, body, status)
	}
	if u := a.store.find(id); u.Username != "alice" || u.Comment != "" || len(a.store.AuditLog()) != before {
		t.Errorf("a refused change had an effect: %+v", u)
	}
	a.wantError("PUT", "/users/"+unknownID, `{}`, http.StatusNotFound)
	a.wantError("DELETE", "/users/"+unknownID, "", http.StatusNotFound)
}

func TestUserEditPermissions(t *testing.T) {
	a := newAuthAPI(t)
	for role, want := range map[string][2]int{
		"viewer": {http.StatusForbidden, http.StatusForbidden}, "operator": {http.StatusNotFound, http.StatusForbidden},
		"owner": {http.StatusNotFound, http.StatusNotFound},
	} {
		c := a.login(role)
		c.want("PUT", "/users/"+unknownID, `{}`, want[0])
		c.want("DELETE", "/users/"+unknownID, "", want[1])
	}
}

// TestUserEditDelete checks that nothing refers to a deleted user, and that the panel still accepts
// its own state file.
func TestUserEditDelete(t *testing.T) {
	p := newPanel(t)
	node := p.addNode("n1", "NL")
	p.newHost(node, "one", 9441)
	alice := call[User](p.testAPI, "POST", "/users", `{"username":"alice"}`, http.StatusCreated)
	squad := p.addSquad("S", "", alice.ID)
	call[any](p.testAPI, "POST", "/fixed-exits", fmt.Sprintf(`{"user_id":%q,"exit_node_id":%q}`, alice.ID, node), http.StatusCreated)
	config := alerts.DefaultConfig()
	config.Routes = []alerts.Route{
		{Events: []alerts.Event{alerts.EventNodeDown}, UserIDs: []string{alice.ID}},
		{Events: []alerts.Event{alerts.EventNodeDown}, UserIDs: []string{alice.ID}, SquadIDs: []string{squad}},
	}
	if err := p.store.UpdateAlertConfig(config, Actor{}); err != nil {
		t.Fatal(err)
	}
	p.wantConfig(node, alice.VLESSUUID)
	p.store.AddTraffic([]nodecontrol.UserTraffic{{User: alice.ID, UplinkBytes: 1}})
	p.store.ResetMonthlyTraffic(Actor{})

	call[any](p.testAPI, "DELETE", "/users/"+alice.ID, "", http.StatusOK)
	if strings.Contains(p.config(node), alice.VLESSUUID) {
		t.Error("the node still accepts the user")
	}
	if _, _, ok := NewSubscriptionSource(p.store, p.hub, nil).Subscription(alice.SubToken); ok {
		t.Error("the link still works")
	}
	data, err := os.ReadFile(filepath.Join(p.dir, stateFile))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	delete(doc, "audit_logs")
	if rest, _ := json.Marshal(doc); strings.Contains(string(rest), alice.ID) {
		t.Errorf("the state still refers to the user: %s", rest)
	}
	next := p.restart()
	if routes := next.store.AlertConfig().Routes; len(routes) != 1 || len(next.store.ListUsers()) != 0 {
		t.Errorf("unexpected state after the restart: %+v", routes)
	}
	log := next.store.AuditLog()
	if last := log[len(log)-1]; last.Action != "user.delete" {
		t.Errorf("unexpected audit entry: %+v", last)
	}
}

func TestUserEditTrustedGroup(t *testing.T) {
	a, ids := seededAPI(t)
	if ids["trusted"] == "" {
		t.Fatalf("there is no trusted group: %v", ids)
	}
	id := a.addUser("alice", StatusActive, nil)
	got := call[UserInfo](a, "PUT", "/users/"+id, fmt.Sprintf(`{"squad_ids":[%q]}`, ids["trusted"]), http.StatusOK)
	if got.IsTrusted || !got.EffectiveIsTrusted {
		t.Errorf("unexpected trust through the group: %t, %t", got.IsTrusted, got.EffectiveIsTrusted)
	}
	if got = call[UserInfo](a, "PUT", "/users/"+id, `{"squad_ids":[]}`, http.StatusOK); got.EffectiveIsTrusted {
		t.Error("the trust outlives the membership")
	}
	if got = call[UserInfo](a, "PUT", "/users/"+id, `{"is_trusted":true}`, http.StatusOK); !got.EffectiveIsTrusted {
		t.Error("the flag of the user has no effect")
	}
}

func TestSubFormatSwitches(t *testing.T) {
	a := newTestAPI(t)
	id := a.addUser("alice", StatusActive, nil)
	if s := call[SubSettings](a, "GET", "/sub-settings", "", http.StatusOK); !s.EnableURI || !s.EnableJSON || !s.EnableClash || !s.EnableHTML {
		t.Errorf("unexpected defaults: %+v", s)
	}
	put := func(fields string, status int) SubSettings {
		t.Helper()
		return call[SubSettings](a, "PUT", "/sub-settings", strings.Replace(validSettings, "{", "{"+fields, 1), status)
	}
	if s := put(`"enable_json":false,"enable_html":false,`, http.StatusOK); s.EnableJSON || s.EnableHTML || !s.EnableURI || !s.EnableClash {
		t.Errorf("unexpected settings: %+v", s)
	}
	if s := put("", http.StatusOK); s.EnableJSON || !s.EnableURI { // from a client that does not know the fields
		t.Errorf("missing fields changed the settings: %+v", s)
	}
	put(`"enable_uri":false,"enable_clash":false,`, http.StatusBadRequest)
	token := a.store.find(id).SubToken
	_, settings, _ := NewSubscriptionSource(a.store, nil, nil).Subscription(token)
	if !settings.DisableJSON || !settings.DisableHTML || settings.DisableURI || settings.DisableClash {
		t.Errorf("the subscription server got %+v", settings)
	}
	sub := subserver.NewHandler(subserver.Options{Source: NewSubscriptionSource(a.store, nil, nil), Registry: protocol.NewRegistry()})
	rec := httptest.NewRecorder()
	if sub.ServeHTTP(rec, httptest.NewRequest("GET", "/sub/"+token+"?format=xray", nil)); rec.Code != http.StatusNotFound {
		t.Errorf("a disabled format: got %d", rec.Code)
	}
}

// TestPersistNewFields restarts a panel, and then removes the fields from the file to get one of
// an older version.
func TestPersistNewFields(t *testing.T) {
	p := newPanel(t)
	node := p.addNode("n1", "NL")
	host := p.newHost(node, "one", 9441)
	alice := p.addUser("alice", StatusActive, nil)
	squad := p.addSquad("S", fmt.Sprintf(`,"grants_trusted":true,"bound_host_ids":[%q]`, host), alice)
	policy := fmt.Sprintf(`{"mode":"allowlist","allowed_squad_ids":[%q]}`, squad)
	call[any](p.testAPI, "PUT", "/hosts/"+host+"/access-policy", policy, http.StatusOK)
	call[any](p.testAPI, "PUT", "/nodes/"+node+"/access-policy", policy, http.StatusOK)
	call[any](p.testAPI, "PUT", "/users/"+alice, fmt.Sprintf(`{"comment":"c","ip_limit":1,"external_links":["ss://x"],"bound_host_ids":[%q]}`, host), http.StatusOK)
	call[any](p.testAPI, "PUT", "/sub-settings", strings.Replace(validSettings, "{", `{"enable_clash":false,`, 1), http.StatusOK)
	p.store.ensureTechAccount()
	if err := p.store.Flush(); err != nil {
		t.Fatal(err)
	}
	want := p.live()
	next := p.restart()
	wantSame(t, "after the restart", next.live(), want)
	if next.store.SubSettings().EnableClash || next.store.Hosts()[0].AccessPolicy.Open() || next.hub.Nodes()[0].AccessPolicy.Open() {
		t.Error("a limit was lost")
	}

	path := filepath.Join(p.dir, stateFile)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	var strip func(v any)
	strip = func(v any) {
		switch v := v.(type) {
		case []any:
			for _, item := range v {
				strip(item)
			}
		case map[string]any:
			for _, key := range []string{
				"access_policy", "bound_host_ids", "grants_trusted", "comment", "ip_limit", "hwid_limit", "external_links",
				"external_sub_urls", "enable_uri", "enable_json", "enable_clash", "enable_html", "admins", "tech_account",
			} {
				delete(v, key)
			}
			for _, item := range v {
				strip(item)
			}
		}
	}
	strip(doc)
	if data, err = json.Marshal(doc); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	old := p.restart()
	if s := old.store.SubSettings(); !s.EnableURI || !s.EnableJSON || !s.EnableClash || !s.EnableHTML {
		t.Errorf("the update switched formats off: %+v", s)
	}
	old.wantDomains("an older file", alice, "one.example.com")
	if body := old.do("GET", "/users", "").Body.String(); strings.Contains(body, `"bound_host_ids":null`) || strings.Contains(body, `"external_links":null`) {
		t.Errorf("null lists: %s", body)
	}
}

func TestExternalLinksReachSubscription(t *testing.T) {
	a := newRoutingAPI(t)
	a.newHost(a.addNode("n1", "NL"), "one", 9441)
	id := a.addUser("alice", StatusActive, nil)
	call[any](a.testAPI, "PUT", "/users/"+id, `{"external_links":["ss://abc@other.example:1#O"]}`, http.StatusOK)
	registry, err := protocol.NewBuiltinRegistry()
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	subserver.NewHandler(subserver.Options{Source: NewSubscriptionSource(a.store, a.hub, nil), Registry: registry}).
		ServeHTTP(rec, httptest.NewRequest("GET", "/sub/"+a.store.find(id).SubToken+"?format=uri", nil))
	list, err := base64.StdEncoding.DecodeString(rec.Body.String())
	if err != nil || !strings.Contains(string(list), "one.example.com") || !strings.HasSuffix(string(list), "\nss://abc@other.example:1#O") {
		t.Errorf("unexpected list: %s (%v)", list, err)
	}
}

func TestEgressBridgeAccount(t *testing.T) {
	a := newRoutingAPI(t)
	n1, n2 := a.addNode("n1", "NL"), a.addNode("n2", "DE")
	h1 := a.newHost(n1, "one", 9441)
	a.newHost(n2, "two", 9442)
	call[any](a.testAPI, "PUT", "/hosts/"+h1+"/access-policy", `{"mode":"allowlist"}`, http.StatusOK)
	registry, err := protocol.NewBuiltinRegistry()
	if err != nil {
		t.Fatal(err)
	}
	source := NewEgressBridgeSource(a.store, a.hub, a.service, registry)
	if targets := source.Targets(); len(targets) != 0 {
		t.Errorf("targets without an account: %+v", targets)
	}
	source.Enable()
	source.Enable()
	account := a.store.techAccount
	// No policy locks the panel out, and no list shows the account.
	a.wantConfig(n1, account.VLESSUUID)
	a.wantConfig(n2, account.VLESSUUID)
	if users := a.do("GET", "/users", "").Body.String(); strings.TrimSpace(users) != "[]" {
		t.Errorf("the account is visible: %s", users)
	}
	a.store.AddTraffic([]nodecontrol.UserTraffic{{User: account.ID, UplinkBytes: 5}})
	if _, n := a.store.ResetMonthlyTraffic(Actor{}); n != 0 {
		t.Errorf("the account is billed: %d users", n)
	}
	if text := fmt.Sprint(a.store.AuditLog()); strings.Contains(text, account.VLESSUUID) {
		t.Error("the audit log contains the credential")
	}

	targets := source.Targets()
	if len(targets) != 2 || !strings.Contains(string(targets[0].Outbound), account.VLESSUUID) {
		t.Fatalf("unexpected targets: %+v", targets)
	}
	// A node on the server of the panel is no way out.
	settings := a.store.EdgeProxy()
	settings.PanelNodeID = n1
	a.store.UpdateEdgeProxy(settings, Actor{})
	if targets = source.Targets(); len(targets) != 1 || targets[0].NodeName != "n2" {
		t.Errorf("unexpected targets: %+v", targets)
	}
	source.Disable()
	if strings.Contains(a.config(n1), account.VLESSUUID) || a.store.techAccount != nil {
		t.Error("the account was not revoked")
	}
}

func TestProxyBridgeSetting(t *testing.T) {
	a := newTestAPI(t)
	manager, err := netproxy.NewManager(netproxy.Config{}, "")
	if err != nil {
		t.Fatal(err)
	}
	a.handler = NewHandler(Options{Registry: protocol.NewRegistry(), Store: a.store, Proxy: manager, disableAuth: true})
	type body struct {
		AutoEgressBridge bool                   `json:"auto_egress_bridge"`
		BridgeStatus     *netproxy.BridgeStatus `json:"bridge_status"`
	}
	if got := call[body](a, "PUT", "/settings/proxy", `{"enabled":false,"auto_egress_bridge":true}`, http.StatusOK); !got.AutoEgressBridge || got.BridgeStatus == nil {
		t.Errorf("unexpected response: %+v", got)
	}
	call[body](a, "PUT", "/settings/proxy", `{"enabled":false}`, http.StatusOK)
	if got := call[body](a, "GET", "/settings/proxy", "", http.StatusOK); !got.AutoEgressBridge || got.BridgeStatus.Active {
		t.Errorf("a missing field changed the setting: %+v", got)
	}
}

func TestTelegramAIExit(t *testing.T) {
	a, ctx := newRoutingAPI(t), context.Background()
	n1, n2, hidden := a.addNode("n1", "NL"), a.addNode("n2", "DE"), a.addNode("n3", "FI")
	call[any](a.testAPI, "PUT", "/nodes/"+hidden+"/access-policy", `{"mode":"allowlist"}`, http.StatusOK)
	id := a.addUser("alice", StatusActive, nil)
	call[any](a.testAPI, "PUT", "/users/"+id, `{"telegram_id":42}`, http.StatusOK)
	b := NewTelegramBackend(a.store, "").WithRouting(a.service)
	selected := func() string {
		t.Helper()
		exits, err := b.AIExits(ctx, 42)
		if err != nil || len(exits) != 2 {
			t.Fatalf("unexpected exits: %+v (%v)", exits, err)
		}
		for _, e := range exits {
			if strings.Contains(e.Ref, "-") || len(e.Ref) > 32 {
				t.Errorf("the reference reveals the ID: %s", e.Ref)
			}
			if e.Selected {
				return e.Name
			}
		}
		return ""
	}
	if got := selected(); got != "" {
		t.Errorf("selected at first: %s", got)
	}
	for _, step := range []struct{ node, name string }{{n1, "n1"}, {n2, "n2"}} {
		if err := b.SetAIExit(ctx, 42, pinRef(step.node)); err != nil {
			t.Fatal(err)
		}
		pins := call[[]routing.FixedExit](a.testAPI, "GET", "/fixed-exits", "", http.StatusOK)
		if len(pins) != 1 || pins[0].UserID != id || pins[0].ExitNodeID != step.node || !pins[0].AIOnly || selected() != step.name {
			t.Errorf("%s: unexpected pins %+v", step.name, pins)
		}
	}
	for _, ref := range []string{pinRef(hidden), "unknown"} {
		if b.SetAIExit(ctx, 42, ref) == nil {
			t.Errorf("%s was accepted", ref)
		}
	}
	// Admins see the same pin, so deleting it there is visible in the bot.
	call[any](a.testAPI, "DELETE", "/fixed-exits/"+a.store.FixedExits()[0].ID, "", http.StatusOK)
	if got := selected(); got != "" {
		t.Errorf("selected after the deletion: %s", got)
	}
	if err := b.SetAIExit(ctx, 42, pinRef(n1)); err != nil {
		t.Fatal(err)
	}
	if err := b.SetAIExit(ctx, 42, ""); err != nil || len(a.store.FixedExits()) != 0 {
		t.Errorf("the pin was not removed: %v", err)
	}
	// A pin for all traffic belongs to the admin.
	call[any](a.testAPI, "POST", "/fixed-exits", fmt.Sprintf(`{"user_id":%q,"exit_node_id":%q}`, id, n1), http.StatusCreated)
	if b.SetAIExit(ctx, 42, pinRef(n2)) == nil || b.SetAIExit(ctx, 42, "") == nil || a.store.FixedExits()[0].ExitNodeID != n1 {
		t.Error("the user changed the pin of the admin")
	}
	if _, err := b.AIExits(ctx, 43); err == nil {
		t.Error("a stranger sees the servers")
	}
	if nodes, err := b.NodeStatuses(ctx); err != nil || len(nodes) != 3 || nodes[0].Status != "online" {
		t.Errorf("unexpected nodes: %+v (%v)", nodes, err)
	}
}
