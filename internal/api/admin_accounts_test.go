package api

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NeciMNK/orbita/internal/access"
	"github.com/NeciMNK/orbita/internal/auth"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/protocol"
)

const otherPassword = "another long password"

// loginWith logs in with a password other than testPassword and expects a status.
func (a *authAPI) loginWith(username, password string, status int) *client {
	a.t.Helper()
	c := &client{authAPI: a, ip: "192.0.2.77"}
	c.cookies = c.want("POST", "/auth/login", credentials(username, password, ""), status).Result().Cookies()
	return c
}

func TestAdminCRUD(t *testing.T) {
	a := newAuthAPI(t)
	owner := a.login("owner")
	for _, role := range []string{"operator", "viewer"} {
		c := a.login(role)
		c.want("GET", "/admins", "", http.StatusForbidden)
		c.want("POST", "/admins", `{"username":"x","password":"long enough pw","role":"owner"}`, http.StatusForbidden)
		c.want("PUT", "/admins/"+unknownID, `{}`, http.StatusForbidden)
		c.want("DELETE", "/admins/"+unknownID, "", http.StatusForbidden)
	}

	body := `{"username":"friend","password":"` + testPassword + `","role":"operator"}`
	rec := owner.want("POST", "/admins", body, http.StatusCreated)
	friend := decode[AdminInfo](t, rec)
	if friend.Role != auth.RoleOperator || friend.Source != "store" || friend.AllowedNodeIDs == nil || friend.Disabled {
		t.Errorf("unexpected account: %+v", friend)
	}
	if text := rec.Body.String() + fmt.Sprint(a.store.AuditLog()); strings.Contains(text, "pbkdf2") || strings.Contains(text, testPassword) {
		t.Error("the password leaks")
	}
	owner.want("POST", "/admins", body, http.StatusConflict)
	owner.want("POST", "/admins", strings.Replace(body, "friend", "viewer", 1), http.StatusConflict) // from the environment
	for name, bad := range map[string]string{
		"short password": `{"username":"b","password":"short","role":"viewer"}`,
		"unknown role":   `{"username":"b","password":"long enough pw","role":"root"}`,
		"no role":        `{"username":"b","password":"long enough pw"}`,
		"no name":        `{"password":"long enough pw","role":"viewer"}`,
		"no nodes":       `{"username":"b","password":"long enough pw","role":"node_admin"}`,
		"limited owner":  `{"username":"b","password":"long enough pw","role":"owner","allowed_node_ids":["` + unknownID + `"]}`,
		"no UUID":        `{"username":"b","password":"long enough pw","role":"viewer","allowed_node_ids":["x"]}`,
	} {
		if rec := owner.do("POST", "/admins", bad); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d", name, rec.Code)
		}
	}
	if list := decode[[]AdminInfo](t, owner.want("GET", "/admins", "", http.StatusOK)); len(list) != 5 {
		t.Errorf("unexpected list: %+v", list)
	}

	// Every change takes effect in open sessions.
	path := "/admins/" + friend.ID
	session := a.login("friend")
	session.want("GET", "/audit-logs", "", http.StatusOK)
	owner.want("PUT", path, `{"role":"viewer"}`, http.StatusOK)
	session.want("GET", "/auth/me", "", http.StatusUnauthorized)
	a.login("friend").want("GET", "/audit-logs", "", http.StatusForbidden)
	owner.want("PUT", path, `{"password":"`+otherPassword+`"}`, http.StatusOK)
	a.loginWith("friend", testPassword, http.StatusUnauthorized)
	session = a.loginWith("friend", otherPassword, http.StatusOK)
	if got := decode[AdminInfo](t, owner.want("PUT", path, `{"disabled":true,"password":""}`, http.StatusOK)); !got.Disabled || got.Role != auth.RoleViewer {
		t.Errorf("unexpected account: %+v", got)
	}
	session.want("GET", "/auth/me", "", http.StatusUnauthorized)
	a.loginWith("friend", otherPassword, http.StatusUnauthorized)
	owner.want("PUT", path, `{"disabled":false}`, http.StatusOK)
	session = a.loginWith("friend", otherPassword, http.StatusOK)
	owner.want("DELETE", path, "", http.StatusOK)
	session.want("GET", "/auth/me", "", http.StatusUnauthorized)
	owner.want("DELETE", path, "", http.StatusNotFound)
	owner.want("PUT", path, `{}`, http.StatusNotFound)
}

func TestAdminProtectedAccounts(t *testing.T) {
	a := newAuthAPI(t)
	env := a.login("owner")
	boss := decode[AdminInfo](t, env.want("POST", "/admins", `{"username":"boss","password":"`+testPassword+`","role":"owner"}`, http.StatusCreated))
	c := a.login("boss")
	c.want("DELETE", "/admins/"+boss.ID, "", http.StatusConflict)
	c.want("PUT", "/admins/"+boss.ID, `{"role":"viewer"}`, http.StatusConflict)
	c.want("PUT", "/admins/"+boss.ID, `{"disabled":true}`, http.StatusConflict)
	// An own new password ends the other sessions but not this one.
	second := a.login("boss")
	c.want("PUT", "/admins/"+boss.ID, `{"password":"`+otherPassword+`"}`, http.StatusOK)
	c.want("GET", "/auth/me", "", http.StatusOK)
	second.want("GET", "/auth/me", "", http.StatusUnauthorized)

	for _, admin := range a.store.Admins() {
		if admin.Source == "env" {
			c.want("PUT", "/admins/"+admin.ID, `{"disabled":true}`, http.StatusConflict)
			if admin.Username != "owner" {
				c.want("DELETE", "/admins/"+admin.ID, "", http.StatusConflict)
			}
		}
	}
	env.want("DELETE", "/admins/"+boss.ID, "", http.StatusOK)
}

// TestAdminDeletionForgetsTOTP checks that a new account does not inherit the second factor of an
// old one with the same name, with which nobody could log in.
func TestAdminDeletionForgetsTOTP(t *testing.T) {
	store := NewMemoryStore()
	in := NewAdmin{Username: "a", Password: testPassword, Role: auth.RoleViewer}
	first, err := store.CreateAdmin(in, Actor{})
	if err != nil {
		t.Fatal(err)
	}
	store.totpSecrets["a"] = testSecret
	if err := store.DeleteAdmin(first.ID, Actor{}); err != nil {
		t.Fatal(err)
	}
	if second, err := store.CreateAdmin(in, Actor{}); err != nil || second.TOTPEnabled {
		t.Errorf("got %+v, %v", second, err)
	}
}

func TestPersistAdmins(t *testing.T) {
	dir, node := t.TempDir(), strings.Replace(unknownID, "0", "a", 1)
	open := func(envName string) *MemoryStore {
		t.Helper()
		store := NewMemoryStore()
		if _, err := store.AddAdmin(envName, testPassword, auth.RoleOwner, ""); err != nil {
			t.Fatal(err)
		}
		if err := store.OpenState(StateOptions{Dir: dir}); err != nil {
			t.Fatal(err)
		}
		return store
	}
	store := open("root")
	created, err := store.CreateAdmin(NewAdmin{Username: "friend", Password: otherPassword, Role: auth.RoleNodeAdmin, AllowedNodeIDs: []string{node}}, Actor{})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, stateFile))
	if err != nil || !strings.Contains(string(data), `"password_hash":"pbkdf2-sha256$`) || strings.Contains(string(data), otherPassword) ||
		strings.Contains(string(data), `"username":"root"`) {
		t.Errorf("unexpected state file (%v)", err)
	}
	next := open("root")
	got, ok := next.adminByUsername("friend")
	if !ok || got.id != created.ID || got.role != auth.RoleNodeAdmin || len(got.allowedNodeIDs) != 1 || !auth.VerifyPassword(got.passwordHash, otherPassword) {
		t.Errorf("unexpected account: %+v", got)
	}
	// The environment wins over a stored account of the same name, so the server owner gets in.
	if got, _ := open("friend").adminByUsername("friend"); got.role != auth.RoleOwner {
		t.Errorf("the fallback owner is hidden: %+v", got)
	}
	// A limited account without its list must not become an unlimited one.
	if CheckState([]byte(strings.Replace(string(data), `"allowed_node_ids":["`+node+`"]`, `"allowed_node_ids":[]`, -1))) == nil {
		t.Error("a node admin without nodes was accepted")
	}
}

// scopedAPI has a real hub with two nodes and a host on each.
type scopedAPI struct {
	*authAPI
	hub                 *nodecontrol.Hub
	mine, other         string // node IDs
	mineHost, otherHost string
	registry            *protocol.Registry
	owner               *client
}

func newScopedAPI(t *testing.T) *scopedAPI {
	t.Helper()
	registry, err := protocol.NewBuiltinRegistry()
	if err != nil {
		t.Fatal(err)
	}
	a := &scopedAPI{authAPI: newAuthAPI(t), registry: registry, hub: newTestHub(t, registry)}
	a.handler = NewHandler(Options{
		Registry: registry, Store: a.store, Nodes: a.hub, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	a.owner = a.login("owner")
	add := func(name string) (node, host string) {
		node = decode[nodecontrol.Node](t, a.owner.want("POST", "/nodes", fmt.Sprintf(`{"name":%q,"address":"%s.example.net"}`, name, name), http.StatusCreated)).ID
		host = decode[hostInfo](t, a.owner.want("POST", "/hosts", hostOn(t, node, name, name+".example.com", 9443), http.StatusCreated)).ID
		return node, host
	}
	a.mine, a.mineHost = add("mine")
	a.other, a.otherHost = add("other")
	return a
}

// limited creates an account for the node "mine" and logs it in.
func (a *scopedAPI) limited(role string) *client {
	a.t.Helper()
	a.owner.want("POST", "/admins", fmt.Sprintf(`{"username":"limited-%s","password":%q,"role":%q,"allowed_node_ids":[%q]}`,
		role, testPassword, role, strings.ToUpper(a.mine)), http.StatusCreated)
	return a.login("limited-" + role)
}

func TestAdminNodeScope(t *testing.T) {
	a := newScopedAPI(t)
	a.owner.want("POST", "/admins", fmt.Sprintf(`{"username":"x","password":%q,"role":"node_admin","allowed_node_ids":[%q]}`, testPassword, unknownID), http.StatusBadRequest)
	const ok, no = http.StatusOK, http.StatusForbidden
	for _, role := range []string{"node_admin", "operator"} {
		c := a.limited(role)
		if me := decode[sessionInfo](t, c.want("GET", "/auth/me", "", ok)); len(me.AllowedNodeIDs) != 1 || me.AllowedNodeIDs[0] != a.mine {
			t.Errorf("unexpected session: %+v", me)
		}
		nodes := decode[[]nodecontrol.Node](t, c.want("GET", "/nodes", "", ok))
		hosts := decode[[]hostInfo](t, c.want("GET", "/hosts", "", ok))
		if len(nodes) != 1 || nodes[0].ID != a.mine || len(hosts) != 1 || hosts[0].ID != a.mineHost {
			t.Errorf("%s sees nodes %+v and hosts %+v", role, nodes, hosts)
		}

		const open = `{"mode":"all"}`
		c.want("PUT", "/nodes/"+a.mine+"/access-policy", open, ok)
		c.want("PUT", "/nodes/"+strings.ToUpper(a.mine)+"/access-policy", open, ok)
		c.want("PUT", "/nodes/"+a.other+"/access-policy", open, no)
		c.want("PUT", "/hosts/"+a.mineHost+"/access-policy", open, ok)
		c.want("PUT", "/hosts/"+a.otherHost+"/access-policy", open, no)
		c.want("PUT", "/hosts/"+strings.ToUpper(a.otherHost)+"/access-policy", open, no)
		c.want("GET", "/nodes/"+a.mine+"/warp", "", ok)
		c.want("GET", "/nodes/"+a.other+"/warp", "", no)
		c.want("PUT", "/nodes/"+a.other+"/warp", `{"enabled":false}`, no)
		c.want("POST", "/nodes/"+a.other+"/probe-peer", `{}`, no)
		if role != "node_admin" { // who may do so, see TestNodeAdminCreatesNode
			c.want("POST", "/nodes", `{"name":"new"}`, no)
		}
		c.want("POST", "/nodes/join-tokens", fmt.Sprintf(`{"node_id":%q}`, a.other), no)
		c.want("POST", "/nodes/join-tokens", `{"name":"new"}`, no)

		own := decode[hostInfo](t, c.want("POST", "/hosts", hostOn(t, a.mine, "tag-"+role, "x.example.com", 9500), http.StatusCreated))
		c.want("POST", "/hosts", hostOn(t, a.other, "foreign", "x.example.com", 9501), no)
		c.want("POST", "/hosts", hostBody(t, nil), no) // without a node
		c.want("DELETE", "/hosts/"+a.otherHost, "", no)
		c.want("DELETE", "/hosts/"+own.ID, "", ok)
		// A relay on the own node that leads to a foreign one.
		relay := strings.Replace(hostOn(t, a.other, "r", "r.example.com", 9502), "{", fmt.Sprintf(`{"is_whitelist_relay":true,"relay_node_id":%q,`, a.mine), 1)
		c.want("POST", "/hosts", relay, no)
		c.want("POST", "/hosts/"+a.mineHost+"/swap-relay-ip", `{"new_ip":"203.0.113.9"}`, no)

		for _, route := range []string{
			"GET /users", "POST /users", "PUT /users/" + unknownID, "DELETE /users/" + unknownID, "GET /squads", "POST /squads",
			"GET /sub-settings", "PUT /sub-settings", "GET /admins", "POST /admins", "GET /audit-logs", "GET /settings/edge-proxy",
			"PUT /settings/edge-proxy", "POST /settings/decoy-site", "DELETE /settings/decoy-site", "PUT /billing/settings", "GET /ledger", "GET /cascades", "POST /fixed-exits", "PUT /ai-domains",
			"PUT /alerts/config", "GET /topology", "GET /home-networks", "GET /system/metrics", "POST /traffic/reset-monthly",
			"POST /nodes/" + a.mine + "/restore-bundle",
		} {
			method, path, _ := strings.Cut(route, " ")
			c.want(method, path, "", no)
		}
	}
	viewer := a.limited("viewer")
	viewer.want("GET", "/nodes", "", ok)
	viewer.want("PUT", "/nodes/"+a.mine+"/access-policy", `{"mode":"all"}`, no)
}

func TestAccessPolicyEndpoints(t *testing.T) {
	a := newScopedAPI(t)
	user, err := a.store.CreateUser(NewUser{Username: "alice"}, Actor{})
	if err != nil {
		t.Fatal(err)
	}
	policy := fmt.Sprintf(`{"mode":"allowlist","allowed_user_ids":[%q],"allowed_squad_ids":[]}`, strings.ToUpper(user.ID))
	before := a.store.SubSettings().DataVersion
	for _, path := range []string{"/nodes/" + a.mine, "/hosts/" + a.mineHost} {
		got := decode[struct {
			AccessPolicy access.Policy `json:"access_policy"`
		}](t, a.owner.want("PUT", path+"/access-policy", policy, http.StatusOK)).AccessPolicy
		if got.Mode != access.ModeAllowlist || len(got.AllowedUserIDs) != 1 || got.AllowedUserIDs[0] != user.ID || got.AllowedSquadIDs == nil {
			t.Errorf("%s: unexpected policy %+v", path, got)
		}
		for _, bad := range []string{
			`{}`, `{"mode":"deny"}`, `{"mode":"all","allowed_user_ids":["x"]}`,
			`{"mode":"allowlist","allowed_user_ids":["` + unknownID + `"]}`, `{"mode":"allowlist","allowed_squad_ids":["` + unknownID + `"]}`,
		} {
			a.owner.want("PUT", path+"/access-policy", bad, http.StatusBadRequest)
		}
		a.login("viewer").want("PUT", path+"/access-policy", policy, http.StatusForbidden)
	}
	if got := a.store.SubSettings().DataVersion; got != before+2 {
		t.Errorf("data_version rose by %d, want 2", got-before)
	}
	a.owner.want("PUT", "/nodes/"+unknownID+"/access-policy", `{"mode":"all"}`, http.StatusNotFound)
	a.owner.want("PUT", "/hosts/"+unknownID+"/access-policy", `{"mode":"all"}`, http.StatusNotFound)

	// A deleted user must not block later changes of the same list.
	a.owner.want("DELETE", "/users/"+user.ID, "", http.StatusOK)
	a.owner.want("PUT", "/nodes/"+a.mine+"/access-policy", policy, http.StatusOK)
	a.owner.want("PUT", "/hosts/"+a.mineHost+"/access-policy", policy, http.StatusOK)
	a.owner.want("PUT", "/hosts/"+a.otherHost+"/access-policy", policy, http.StatusBadRequest)
}
