package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/NeciMNK/orbita/internal/routing"
)

func (a *routingAPI) version(nodeID string) int64 {
	a.t.Helper()
	for _, n := range a.hub.Nodes() {
		if n.ID == nodeID {
			return n.DesiredConfigVersion
		}
	}
	a.t.Fatal("the node is missing")
	return 0
}

func TestHostsReachNodes(t *testing.T) {
	a := newRoutingAPI(t)
	node, other := a.addNode("n1", "NL"), a.addNode("n2", "DE")
	alice := call[User](a.testAPI, "POST", "/users", `{"username":"alice"}`, http.StatusCreated)
	lapsed := inDays(-1)
	expired := a.addUser("expired", StatusActive, lapsed)
	untouched := a.version(other)

	host := call[hostInfo](a.testAPI, "POST", "/hosts", hostOn(t, node, "one", "one.example.com", 9443), http.StatusCreated)
	a.wantConfig(node, `"tag":"one"`, alice.VLESSUUID, alice.ID)
	if strings.Contains(a.config(node), expired) {
		t.Error("an expired user may connect")
	}
	if a.version(other) != untouched {
		t.Error("the host changed the config of another node")
	}

	// Ticks without a change must not restart Xray, while a new user has to arrive.
	before := a.version(node)
	a.service.Reconcile()
	if got := a.version(node); got != before {
		t.Errorf("the version rose from %d to %d without a change", before, got)
	}
	bob := call[User](a.testAPI, "POST", "/users", `{"username":"bob"}`, http.StatusCreated)
	a.service.Reconcile()
	a.wantConfig(node, alice.VLESSUUID, bob.VLESSUUID)

	call[any](a.testAPI, "DELETE", "/hosts/"+host.ID, "", http.StatusOK)
	if config := a.config(node); config == "" || strings.Contains(config, `"tag":"one"`) {
		t.Errorf("the deleted host is still served: %s", config)
	}
}

func TestDisabledAndForeignInboundsAreLeftOut(t *testing.T) {
	a := newRoutingAPI(t)
	node := a.addNode("n1", "NL")
	call[User](a.testAPI, "POST", "/users", `{"username":"alice"}`, http.StatusCreated)
	disabled := strings.Replace(hostOn(t, node, "off", "off.example.com", 9441), `{`, `{"enabled":false,`, 1)
	call[hostInfo](a.testAPI, "POST", "/hosts", disabled, http.StatusCreated)
	// A sidecar protocol is no part of the Xray config, and must not spoil it for the others.
	sidecar := hostBody(t, map[string]any{"name": "tuic", "port": 9442, "inbound": json.RawMessage(fmt.Sprintf(
		`{"tag":"tuic","protocol":"tuic","node_id":%q,"listen_port":9442,"settings":{"certificate_file":"/a.pem","key_file":"/a.key"}}`, node))})
	if rec := a.do("POST", "/hosts", sidecar); rec.Code != http.StatusCreated {
		// Validation renders the Xray form, which some sidecars lack. Store it like an import would.
		h := Host{Name: "tuic", Domain: "nl.example.net", Port: 9442, Weight: 1, Enabled: true}
		h.Inbound.NodeID, h.Inbound.Tag, h.Inbound.Protocol, h.Inbound.ListenPort = node, "tuic", "tuic", 9442
		if _, err := a.store.AddHost(h); err != nil {
			t.Fatal(err)
		}
	}
	// So must an inbound that no longer passes the checks of its driver.
	broken := Host{Name: "broken", Domain: "nl.example.net", Port: 9445, Weight: 1, Enabled: true}
	broken.Inbound.NodeID, broken.Inbound.Tag, broken.Inbound.Protocol = node, "broken", "vless"
	if _, err := a.store.AddHost(broken); err != nil {
		t.Fatal(err)
	}
	call[hostInfo](a.testAPI, "POST", "/hosts", hostOn(t, node, "on", "on.example.com", 9443), http.StatusCreated)
	config := a.config(node)
	if !strings.Contains(config, `"tag":"on"`) {
		t.Errorf("the valid host is missing: %s", config)
	}
	for _, tag := range []string{"off", "tuic", "broken"} {
		if strings.Contains(config, fmt.Sprintf(`"tag":%q`, tag)) {
			t.Errorf("%s is part of the config", tag)
		}
	}
}

func TestInboundTagsAreUniquePerNode(t *testing.T) {
	a := newRoutingAPI(t)
	node, other := a.addNode("n1", "NL"), a.addNode("n2", "DE")
	first := hostOn(t, node, "one", "one.example.com", 9443)
	call[hostInfo](a.testAPI, "POST", "/hosts", first, http.StatusCreated)
	call[hostInfo](a.testAPI, "POST", "/hosts", first, http.StatusCreated) // two hosts, one inbound
	a.wantError("POST", "/hosts", hostOn(t, node, "one", "two.example.com", 9444), http.StatusBadRequest)
	a.wantError("POST", "/hosts", hostOn(t, node, routing.ServiceInboundTag, "two.example.com", 9444), http.StatusBadRequest)
	call[hostInfo](a.testAPI, "POST", "/hosts", hostOn(t, other, "one", "two.example.com", 9444), http.StatusCreated)
	if n := strings.Count(a.config(node), `"tag":"one"`); n != 1 {
		t.Errorf("the inbound occurs %d times", n)
	}
}

// TestStartAssignsInbounds covers a panel that starts with hosts whose nodes never got them.
func TestStartAssignsInbounds(t *testing.T) {
	p := newPanel(t)
	node := p.addNode("n1", "NL")
	inbound, _ := testInbound(t)
	h := Host{Name: "NL", Domain: "nl.example.net", Port: 443, Weight: 1, Enabled: true}
	if err := json.Unmarshal([]byte(inbound), &h.Inbound); err != nil {
		t.Fatal(err)
	}
	h.Inbound.NodeID = node
	if _, err := p.store.AddHost(h); err != nil {
		t.Fatal(err)
	}
	next := p.restart()
	next.service.Reconcile() // the first step of RoutingService.Run
	next.wantConfig(node, `"tag":"in"`)
	version := next.version(node)
	again := next.restart()
	again.service.Reconcile()
	if got := again.version(node); got != version {
		t.Errorf("a restart raised the config version from %d to %d", version, got)
	}
}
