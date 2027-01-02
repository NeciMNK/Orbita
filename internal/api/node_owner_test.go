package api

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/NeciMNK/orbita/internal/access"
	"github.com/NeciMNK/orbita/internal/auth"
	"github.com/NeciMNK/orbita/internal/dns"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/pki"
)

// TestNodeAdminCreatesNode covers the way of somebody who adds a server of their own.
func TestNodeAdminCreatesNode(t *testing.T) {
	a := newScopedAPI(t)
	// With an endpoint, so that the hub issues join tokens, and with automatic names.
	ca, err := pki.NewCA("test")
	if err != nil {
		t.Fatal(err)
	}
	a.hub, err = nodecontrol.NewHub(nodecontrol.HubOptions{
		CA: ca, Drivers: a.registry, MasterEndpoints: []string{"m1.example.com:8443"}, Changed: a.store.MarkDirty,
	})
	if err != nil {
		t.Fatal(err)
	}
	provider := &fakeNodeDNS{}
	a.handler = NewHandler(Options{
		Registry: a.registry, Store: a.store, Nodes: a.hub, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		NodeDNS: func(string) (dns.Provider, error) { return provider, nil },
	})
	dir := t.TempDir()
	if err := a.store.OpenState(StateOptions{Dir: dir, Nodes: a.hub}); err != nil {
		t.Fatal(err)
	}
	a.owner = a.login("owner")
	a.owner.want("PUT", dnsPath, dnsSettings, http.StatusOK)
	a.mine = decode[nodecontrol.Node](t, a.owner.want("POST", "/nodes", `{"name":"first"}`, http.StatusCreated)).ID
	a.other = decode[nodecontrol.Node](t, a.owner.want("POST", "/nodes", `{"name":"second"}`, http.StatusCreated)).ID

	c := a.limited("node_admin")
	second := a.login("limited-node_admin") // another browser of the same person
	created := decode[createdNode](t, c.want("POST", "/nodes", `{"name":"own","country_code":"DE","ip":"1.1.1.1"}`, http.StatusCreated))
	if created.DNS == nil || created.DNS.FQDN != "de-node-1.example.com" || created.Domain != created.DNS.FQDN || len(provider.records) != 1 {
		t.Errorf("no name was assigned: %+v, %+v", created, provider.records)
	}

	// Usable at once in every open session and after the next login.
	for name, session := range map[string]*client{"same": c, "other": second, "new": a.login("limited-node_admin")} {
		var ids []string
		for _, n := range decode[[]nodecontrol.Node](t, session.want("GET", "/nodes", "", http.StatusOK)) {
			ids = append(ids, n.ID)
		}
		me := decode[sessionInfo](t, session.want("GET", "/auth/me", "", http.StatusOK))
		want := sortedSet([]string{a.mine, created.ID})
		if !slices.Equal(sortedSet(ids), want) || !slices.Equal(sortedSet(me.AllowedNodeIDs), want) {
			t.Errorf("%s session: sees %v and may use %v, want %v", name, ids, me.AllowedNodeIDs, want)
		}
	}
	c.want("PUT", "/nodes/"+created.ID+"/access-policy", `{"mode":"all"}`, http.StatusOK)
	c.want("POST", "/hosts", hostOn(t, created.ID, "tag", "x.example.com", 9443), http.StatusCreated)
	c.want("POST", "/nodes/join-tokens", fmt.Sprintf(`{"node_id":%q}`, created.ID), http.StatusCreated)

	// Everything else is still closed.
	const no = http.StatusForbidden
	c.want("PUT", "/nodes/"+a.other+"/access-policy", `{"mode":"all"}`, no)
	c.want("GET", "/nodes/"+a.other+"/warp", "", no)
	c.want("POST", "/nodes/join-tokens", fmt.Sprintf(`{"node_id":%q}`, a.other), no)
	c.want("POST", "/nodes/join-tokens", `{"name":"nobody's"}`, no)
	c.want("POST", "/hosts", hostOn(t, a.other, "foreign", "y.example.com", 9444), no)
	for _, path := range []string{dnsPath, "/settings/edge-proxy", "/billing/settings", "/sub-settings", "/alerts/config"} {
		c.want("PUT", path, `{}`, no)
	}
	c.want("GET", dnsPath, "", no)
	for _, n := range a.hub.Nodes() {
		if n.ID == a.other && n.Name != "second" {
			t.Errorf("a foreign node was changed: %+v", n)
		}
	}

	// A failed request grants nothing.
	c.want("POST", "/nodes", `{"name":"own"}`, http.StatusConflict)
	c.want("POST", "/nodes", `{"name":""}`, http.StatusBadRequest)
	// The preview works without access to the settings and tells their default.
	if next := decode[nextSubdomainInfo](t, c.want("POST", "/dns/next-subdomain", `{"country_code":"DE"}`, http.StatusOK)); next.Number != 2 || !next.Enabled {
		t.Errorf("unexpected preview: %+v", next)
	}

	// The grant is part of the state file.
	reopened := NewMemoryStore()
	if err := reopened.OpenState(StateOptions{Dir: dir}); err != nil {
		t.Fatal(err)
	}
	account, _ := reopened.adminByUsername("limited-node_admin")
	if want := sortedSet([]string{a.mine, created.ID}); !slices.Equal(account.allowedNodeIDs, want) {
		t.Errorf("after a restart: %v, want %v", account.allowedNodeIDs, want)
	}
	if !slices.ContainsFunc(a.store.AuditLog(), func(e AuditEntry) bool { return e.Action == "admin.grant_node" }) {
		t.Error("the grant is missing in the audit log")
	}
}

// TestNodeAdminWithoutNodes covers a server owner who starts with no node at all. The empty list must
// mean "none" everywhere and never "all".
func TestNodeAdminWithoutNodes(t *testing.T) {
	const ok, no = http.StatusOK, http.StatusForbidden
	for name, list := range map[string]string{"empty": `,"allowed_node_ids":[]`, "omitted": ""} {
		t.Run(name, func(t *testing.T) {
			// A panel of its own per case, as the number of logins per address is limited.
			a := newScopedAPI(t)
			dir := t.TempDir()
			if err := a.store.OpenState(StateOptions{Dir: dir, Nodes: a.hub}); err != nil {
				t.Fatal(err)
			}
			a.owner = a.login("owner")
			body := fmt.Sprintf(`{"username":%q,"password":%q,"role":"node_admin"%s}`, name, testPassword, list)
			account := decode[AdminInfo](t, a.owner.want("POST", "/admins", body, http.StatusCreated))
			if account.AllowedNodeIDs == nil || len(account.AllowedNodeIDs) != 0 {
				t.Errorf("%s: unexpected nodes %v", name, account.AllowedNodeIDs)
			}

			// An update may take away the last node.
			path := "/admins/" + account.ID
			a.owner.want("PUT", path, fmt.Sprintf(`{"allowed_node_ids":[%q]}`, a.mine), ok)
			if got := decode[AdminInfo](t, a.owner.want("PUT", path, `{"allowed_node_ids":[]}`, ok)); len(got.AllowedNodeIDs) != 0 {
				t.Errorf("%s: nodes are left after the update: %v", name, got.AllowedNodeIDs)
			}

			c := a.login(name)
			for _, list := range []string{"/nodes", "/hosts"} {
				if got := strings.TrimSpace(c.want("GET", list, "", ok).Body.String()); got != "[]" {
					t.Errorf("%s: GET %s returned %s, want []", name, list, got)
				}
			}
			c.want("GET", "/nodes/"+a.other+"/warp", "", no)
			c.want("PUT", "/nodes/"+a.other+"/access-policy", `{"mode":"all"}`, no)
			c.want("PUT", "/hosts/"+a.otherHost+"/access-policy", `{"mode":"all"}`, no)
			c.want("POST", "/nodes/join-tokens", fmt.Sprintf(`{"node_id":%q}`, a.other), no)
			c.want("POST", "/nodes/join-tokens", `{"name":"nobody's"}`, no)
			c.want("GET", "/users", "", no)

			own := decode[nodecontrol.Node](t, c.want("POST", "/nodes", fmt.Sprintf(`{"name":"own-%s"}`, name), http.StatusCreated))
			for session, c := range map[string]*client{"open": c, "new": a.login(name)} {
				nodes := decode[[]nodecontrol.Node](t, c.want("GET", "/nodes", "", ok))
				me := decode[sessionInfo](t, c.want("GET", "/auth/me", "", ok))
				if len(nodes) != 1 || nodes[0].ID != own.ID || !slices.Equal(me.AllowedNodeIDs, []string{own.ID}) {
					t.Errorf("%s, %s session: sees %+v and may use %v, want only %s", name, session, nodes, me.AllowedNodeIDs, own.ID)
				}
				c.want("GET", "/nodes/"+own.ID+"/warp", "", ok)
				c.want("GET", "/nodes/"+a.other+"/warp", "", no)
			}

			reopened := NewMemoryStore()
			if err := reopened.OpenState(StateOptions{Dir: dir}); err != nil {
				t.Fatal(err)
			}
			if stored, _ := reopened.adminByUsername(name); !slices.Equal(stored.allowedNodeIDs, []string{own.ID}) {
				t.Errorf("%s: after a restart: %v, want %s", name, stored.allowedNodeIDs, own.ID)
			}
		})
	}
}

func TestGrantNodeLimits(t *testing.T) {
	store := NewMemoryStore()
	add := func(name string, role auth.Role, nodes ...string) string {
		t.Helper()
		a, err := store.CreateAdmin(NewAdmin{Username: name, Password: testPassword, Role: role, AllowedNodeIDs: nodes}, Actor{})
		if err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	full := make([]string, maxAdminNodes)
	for i := range full {
		full[i] = fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
	}
	disabled, yes := add("disabled", auth.RoleNodeAdmin, unknownID), true
	if _, err := store.UpdateAdmin(disabled, AdminChange{Disabled: &yes}, Actor{}); err != nil {
		t.Fatal(err)
	}
	for name, id := range map[string]string{
		// A grant would turn an account without a limit into one that is limited to the node.
		"operator": add("operator", auth.RoleOperator), "limited operator": add("limited", auth.RoleOperator, unknownID),
		"disabled": disabled, "full": add("full", auth.RoleNodeAdmin, full...), "unknown": unknownID,
	} {
		if store.CheckNodeOwner(id) == nil || store.GrantNode(id, newUUID(), Actor{}) == nil {
			t.Errorf("%s: a node was granted", name)
		}
	}
}

func TestAccessDirectory(t *testing.T) {
	a := newScopedAPI(t)
	user := decode[UserInfo](t, a.owner.want("POST", "/users", `{"username":"alice","expire_days":30,"traffic_limit_bytes":123456789}`, http.StatusCreated))
	squad, err := a.store.CreateSquad(Squad{Name: "friends"}, nil, Actor{})
	if err != nil {
		t.Fatal(err)
	}
	nodeAdmin := a.limited("node_admin")
	for name, c := range map[string]*client{"owner": a.owner, "operator": a.login("operator"), "node_admin": nodeAdmin} {
		rec := c.want("GET", "/access-directory", "", http.StatusOK)
		// Decoded without types, so that an additional field is noticed.
		var got map[string][]map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || len(got["users"]) != 1 || len(got["squads"]) == 0 {
			t.Errorf("%s: unexpected directory: %v", name, got)
		}
		for list, label := range map[string]string{"users": "username", "squads": "name"} {
			for _, entry := range got[list] {
				if len(entry) != 2 || entry["id"] == nil || entry[label] == nil {
					t.Errorf("%s: unexpected entry in %s: %v", name, list, entry)
				}
			}
		}
		if text := rec.Body.String(); !strings.Contains(text, user.ID) || !strings.Contains(text, squad.ID) ||
			strings.Contains(text, user.SubToken) || strings.Contains(text, user.VLESSUUID) || strings.Contains(text, "123456789") {
			t.Errorf("%s: unexpected content: %s", name, text)
		}
	}
	a.login("viewer").want("GET", "/access-directory", "", http.StatusForbidden)
	(&client{authAPI: a.authAPI, ip: "192.0.2.9"}).want("GET", "/access-directory", "", http.StatusUnauthorized)
	nodeAdmin.want("GET", "/users", "", http.StatusForbidden)
	nodeAdmin.want("GET", "/squads", "", http.StatusForbidden)

	// What the directory lists can be used in a policy.
	policy := fmt.Sprintf(`{"mode":"allowlist","allowed_user_ids":[%q],"allowed_squad_ids":[%q]}`, user.ID, squad.ID)
	got := decode[nodecontrol.Node](t, nodeAdmin.want("PUT", "/nodes/"+a.mine+"/access-policy", policy, http.StatusOK)).AccessPolicy
	if got.Mode != access.ModeAllowlist || len(got.AllowedUserIDs) != 1 || len(got.AllowedSquadIDs) != 1 {
		t.Errorf("unexpected policy: %+v", got)
	}
}
