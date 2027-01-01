package api

import (
	"bytes"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/pki"
	"github.com/NeciMNK/orbita/internal/protocol"
	"github.com/NeciMNK/orbita/internal/routing"
	"github.com/NeciMNK/orbita/internal/shaper"
)

// routingAPI is testAPI with a hub and enrolled nodes that can report in.
type routingAPI struct {
	*testAPI
	hub     *nodecontrol.Hub
	service *RoutingService
	certs   map[string]*x509.Certificate // by node ID
}

func newRoutingAPI(t *testing.T) *routingAPI {
	t.Helper()
	a := &routingAPI{testAPI: newTestAPI(t), certs: make(map[string]*x509.Certificate)}
	registry, err := protocol.NewBuiltinRegistry()
	if err != nil {
		t.Fatal(err)
	}
	ca, err := pki.NewCA("test")
	if err != nil {
		t.Fatal(err)
	}
	a.hub, err = nodecontrol.NewHub(nodecontrol.HubOptions{CA: ca, Drivers: registry, MasterEndpoints: []string{"m1.example.com:8443"}})
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	a.service = NewRoutingService(a.store, a.hub, nil, logger)
	a.handler = NewHandler(Options{
		Registry: registry, Store: a.store, Nodes: a.hub, Routing: a.service, Logger: logger, disableAuth: true,
	})
	return a
}

// TestTopologyShowsRemoteIP checks the address that the UI shows for nodes without one of their own.
// The event stream encodes the same snapshot.
func TestTopologyShowsRemoteIP(t *testing.T) {
	a := newRoutingAPI(t)
	a.addNode("n", "DE")
	for _, n := range call[struct{ Nodes []map[string]any }](a.testAPI, "GET", "/topology", "", http.StatusOK).Nodes {
		if n["remote_ip"] != "192.0.2.1" { // the sender of httptest requests
			t.Errorf("unexpected node: %v", n)
		}
	}
}

// addNode enrolls a node through the API and lets it report as healthy.
func (a *routingAPI) addNode(name, country string) string {
	a.t.Helper()
	token := call[joinTokenResponse](a.testAPI, "POST", "/nodes/join-tokens",
		fmt.Sprintf(`{"name":%q,"country_code":%q,"address":"%s.example.net"}`, name, country, name), http.StatusCreated)
	key, _, err := pki.GenerateKey()
	if err != nil {
		a.t.Fatal(err)
	}
	pub, err := pki.EncodePublicKey(&key.PublicKey)
	if err != nil {
		a.t.Fatal(err)
	}
	body, err := json.Marshal(nodecontrol.JoinRequest{Token: token.Token, PublicKeyPEM: string(pub)})
	if err != nil {
		a.t.Fatal(err)
	}
	joined := call[nodecontrol.JoinResponse](a.testAPI, "POST", "/nodes/join", string(body), http.StatusOK)
	block, _ := pem.Decode([]byte(joined.CertificatePEM))
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		a.t.Fatal(err)
	}
	a.certs[joined.NodeID] = cert
	a.config(joined.NodeID)
	return joined.NodeID
}

// config reports the node as healthy and returns its desired Xray config.
func (a *routingAPI) config(nodeID string) string {
	a.t.Helper()
	state, err := a.hub.Sync(a.certs[nodeID], nodecontrol.HeartbeatReport{XrayRunning: true})
	if err != nil {
		a.t.Fatal(err)
	}
	return string(state.XrayConfig)
}

func (a *routingAPI) wantConfig(nodeID string, parts ...string) {
	a.t.Helper()
	config := a.config(nodeID)
	for _, part := range parts {
		if !strings.Contains(config, part) {
			a.t.Errorf("the config lacks %q: %s", part, config)
		}
	}
}

func TestCascadesReachNodes(t *testing.T) {
	a := newRoutingAPI(t)
	if body := strings.TrimSpace(a.do("GET", "/cascades", "").Body.String()); body != "[]" {
		t.Errorf("empty list rendered as %s", body)
	}
	entry, exit := a.addNode("entry", "EE"), a.addNode("exit", "AA")
	plain := a.config(entry)
	body := fmt.Sprintf(`{"name":"C","entry_node_id":%q,"exit_node_ids":[%q]}`, entry, strings.ToUpper(exit))
	cascade := call[routing.Cascade](a.testAPI, "POST", "/cascades", body, http.StatusCreated)
	if len(cascade.Links) != 1 || cascade.Links[0].ExitNodeID != exit || cascade.Links[0].PublicKey == "" {
		t.Fatalf("unexpected cascade: %+v", cascade)
	}
	a.wantConfig(entry, `"exit.example.net"`, cascade.Links[0].PublicKey)
	a.wantConfig(exit, routing.ServiceInboundTag, `"privateKey"`)

	link := a.store.serviceLinks[exit]
	list := a.do("GET", "/cascades", "").Body.String()
	audit := fmt.Sprintf("%+v", a.store.AuditLog())
	for _, secret := range []string{link.PrivateKey, link.UUID} {
		if strings.Contains(list, secret) || strings.Contains(audit, secret) {
			t.Error("the API or the audit log reveals the credentials of a service link")
		}
	}

	a.wantError("POST", "/cascades", body, http.StatusConflict)
	a.wantError("POST", "/cascades", strings.Replace(body, `"C"`, `"D"`, 1), http.StatusConflict) // same entry
	a.wantError("POST", "/cascades", fmt.Sprintf(`{"name":"D","entry_node_id":%q,"exit_node_ids":[]}`, exit), http.StatusBadRequest)
	a.wantError("POST", "/cascades", strings.Replace(body, `"C"`, `""`, 1), http.StatusBadRequest)

	call[any](a.testAPI, "DELETE", "/cascades/"+cascade.ID, "", http.StatusOK)
	a.wantError("DELETE", "/cascades/"+cascade.ID, "", http.StatusNotFound)
	if got := a.config(entry); got != plain {
		t.Errorf("the cascade remains on the entry: %s", got)
	}
}

func TestFixedExits(t *testing.T) {
	a := newRoutingAPI(t)
	entry, exit := a.addNode("entry", "EE"), a.addNode("exit", "AA")
	alice, bob := a.addUser("alice", StatusActive, nil), a.addUser("bob", StatusActive, nil)
	squad, err := a.store.AddSquad(bob)
	if err != nil {
		t.Fatal(err)
	}
	user := call[routing.FixedExit](a.testAPI, "POST", "/fixed-exits",
		fmt.Sprintf(`{"user_id":%q,"exit_node_id":%q}`, alice, exit), http.StatusCreated)
	call[routing.FixedExit](a.testAPI, "POST", "/fixed-exits",
		fmt.Sprintf(`{"squad_id":%q,"exit_node_id":%q}`, squad, exit), http.StatusCreated)
	a.wantConfig(entry, fmt.Sprintf(`"user":[%q]`, alice), fmt.Sprintf(`"user":[%q]`, bob))

	a.wantError("POST", "/fixed-exits", fmt.Sprintf(`{"user_id":%q,"exit_node_id":%q}`, alice, entry), http.StatusConflict)
	for _, body := range []string{
		fmt.Sprintf(`{"exit_node_id":%q}`, exit), fmt.Sprintf(`{"user_id":%q,"exit_node_id":%q}`, unknownID, exit),
		fmt.Sprintf(`{"squad_id":%q,"exit_node_id":%q}`, unknownID, exit), fmt.Sprintf(`{"user_id":%q,"exit_node_id":%q}`, bob, unknownID),
	} {
		a.wantError("POST", "/fixed-exits", body, http.StatusBadRequest)
	}
	call[any](a.testAPI, "DELETE", "/fixed-exits/"+user.ID, "", http.StatusOK)
	if strings.Contains(a.config(entry), alice) || len(call[[]routing.FixedExit](a.testAPI, "GET", "/fixed-exits", "", http.StatusOK)) != 1 {
		t.Error("the deleted fixed exit remains")
	}
}

func TestAIDomainsAPI(t *testing.T) {
	a := newRoutingAPI(t)
	entry, primary, fallback := a.addNode("entry", "EE"), a.addNode("primary", "AA"), a.addNode("fallback", "BB")
	initial := call[aiDomainInfo](a.testAPI, "GET", "/ai-domains", "", http.StatusOK)
	if initial.Enabled || len(initial.Domains) == 0 || initial.ActiveNodeID != nil {
		t.Errorf("unexpected defaults: %+v", initial)
	}
	got := call[aiDomainInfo](a.testAPI, "PUT", "/ai-domains",
		fmt.Sprintf(`{"enabled":true,"domains":["claude.ai"],"primary_country":"aa","fallback_node_ids":[%q]}`, fallback), http.StatusOK)
	if got.ActiveNodeID == nil || *got.ActiveNodeID != primary {
		t.Fatalf("unexpected active exit: %+v", got)
	}
	a.wantConfig(entry, `"domain:claude.ai"`, `"primary.example.net"`)

	// Xray fails on the primary, which its next heartbeat reports.
	if _, err := a.hub.Sync(a.certs[primary], nodecontrol.HeartbeatReport{XrayRunning: false}); err != nil {
		t.Fatal(err)
	}
	a.service.Reconcile()
	a.wantConfig(entry, `"fallback.example.net"`)
	topology := call[nodecontrol.TopologySnapshot](a.testAPI, "GET", "/topology", "", http.StatusOK)
	want := []nodecontrol.TopologyAIExit{{NodeID: primary}, {NodeID: fallback, Active: true}}
	if fmt.Sprint(topology.AIExits) != fmt.Sprint(want) {
		t.Errorf("got AI exits %+v, want %+v", topology.AIExits, want)
	}

	for _, body := range []string{
		`{"domains":["claude.ai"]}`, `{"enabled":true,"domains":["claude.ai"]}`, `{"enabled":true,"domains":["ext:x:y"],"primary_country":"AA"}`,
	} {
		a.wantError("PUT", "/ai-domains", body, http.StatusBadRequest)
	}
}

func TestWarpAPI(t *testing.T) {
	a := newRoutingAPI(t)
	node := a.addNode("n1", "AA")
	path, key := "/nodes/"+node+"/warp", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32))
	if got := call[warpInfo](a.testAPI, "GET", path, "", http.StatusOK); got.Enabled || got.HasPrivateKey || got.Endpoint == "" {
		t.Errorf("unexpected defaults: %+v", got)
	}
	a.wantError("PUT", path, `{"enabled":true}`, http.StatusBadRequest) // no key yet
	a.wantError("PUT", path, `{"mode":"all"}`, http.StatusBadRequest)   // enabled is missing
	a.wantError("PUT", "/nodes/"+unknownID+"/warp", `{"enabled":false}`, http.StatusNotFound)

	rec := a.do("PUT", path, fmt.Sprintf(`{"enabled":true,"private_key":%q}`, key))
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), key) || !strings.Contains(rec.Body.String(), `"has_private_key":true`) {
		t.Fatalf("got status %d: %s", rec.Code, rec.Body)
	}
	a.wantConfig(node, `"wireguard"`, key)
	topology := call[nodecontrol.TopologySnapshot](a.testAPI, "GET", "/topology", "", http.StatusOK)
	if len(topology.WarpNodes) != 1 || topology.WarpNodes[0] != (nodecontrol.TopologyWarp{NodeID: node, Mode: "all"}) {
		t.Errorf("unexpected WARP nodes: %+v", topology.WarpNodes)
	}

	call[warpInfo](a.testAPI, "PUT", path, `{"enabled":false}`, http.StatusOK)
	if strings.Contains(a.config(node), "wireguard") {
		t.Error("WARP remains after switching it off")
	}
	// The key survives, so switching on again takes one click.
	call[warpInfo](a.testAPI, "PUT", path, `{"enabled":true,"mode":"domains","domains":["example.com"]}`, http.StatusOK)
	a.wantConfig(node, key, `"domain:example.com"`)
	if strings.Contains(a.do("GET", path, "").Body.String(), key) || strings.Contains(fmt.Sprintf("%+v", a.store.AuditLog()), key) {
		t.Error("the API or the audit log reveals the private key")
	}
}

func TestSpeedTiers(t *testing.T) {
	a := newTestAPI(t)
	tier := call[shaper.SpeedTier](a, "POST", "/speed-tiers", `{"id":"x","name":"Basic","min_mbps":5,"max_mbps":50}`, http.StatusCreated)
	if !uuidPattern.MatchString(tier.ID) || tier.MaxMbps != 50 {
		t.Errorf("unexpected tier: %+v", tier)
	}
	a.wantError("POST", "/speed-tiers", `{"name":"Basic"}`, http.StatusConflict)
	a.wantError("POST", "/speed-tiers", `{"name":"Bad","min_mbps":9,"max_mbps":5}`, http.StatusBadRequest)
	if list := call[[]shaper.SpeedTier](a, "GET", "/speed-tiers", "", http.StatusOK); len(list) != 1 || list[0] != tier {
		t.Errorf("unexpected tiers: %+v", list)
	}
	call[any](a, "DELETE", "/speed-tiers/"+tier.ID, "", http.StatusOK)
	a.wantError("DELETE", "/speed-tiers/"+tier.ID, "", http.StatusNotFound)
	if body := strings.TrimSpace(a.do("GET", "/speed-tiers", "").Body.String()); body != "[]" {
		t.Errorf("empty list rendered as %s", body)
	}
}

func TestTopologyRoutes(t *testing.T) {
	a := newRoutingAPI(t)
	if body := a.do("GET", "/topology", "").Body.String(); strings.Contains(body, "null") {
		t.Errorf("empty lists rendered as null: %s", body)
	}
	entry, exit := a.addNode("entry", "EE"), a.addNode("exit", "AA")
	offline, err := a.hub.RegisterNode(nodecontrol.NodeSpec{Name: "relay", Role: nodecontrol.RoleWLRelay})
	if err != nil {
		t.Fatal(err)
	}
	cascade := call[routing.Cascade](a.testAPI, "POST", "/cascades",
		fmt.Sprintf(`{"name":"C","entry_node_id":%q,"exit_node_ids":[%q]}`, entry, exit), http.StatusCreated)
	relay := a.addHost(Host{
		Name: "R", Domain: "relay.example.net", IsWhitelistRelay: true, Enabled: true, RelayNodeID: offline.ID,
		Inbound: protocol.Inbound{NodeID: exit},
	})
	a.addHost(Host{ // its relay node does not exist
		Name: "X", Domain: "x.example.net", IsWhitelistRelay: true, Enabled: true, RelayNodeID: unknownID, Inbound: protocol.Inbound{NodeID: exit},
	})

	got := call[nodecontrol.TopologySnapshot](a.testAPI, "GET", "/topology", "", http.StatusOK)
	if want := (nodecontrol.TopologyRoute{ID: cascade.ID, Name: "C", Source: entry, Target: exit, Status: nodecontrol.StatusOnline}); len(got.CascadeLinks) != 1 || got.CascadeLinks[0] != want {
		t.Errorf("got cascade links %+v, want %+v", got.CascadeLinks, want)
	}
	if want := (nodecontrol.TopologyRoute{ID: relay, Name: "R", Source: offline.ID, Target: exit, Status: nodecontrol.StatusOffline}); len(got.RelayLinks) != 1 || got.RelayLinks[0] != want {
		t.Errorf("got relay links %+v, want %+v", got.RelayLinks, want)
	}
}

func TestRoutingRoutesAreGuarded(t *testing.T) {
	a, _ := newNodeAPI(t, "m1.example.com:8443")
	node := decode[nodecontrol.Node](t, a.login("owner").want("POST", "/nodes", `{"name":"n1"}`, http.StatusCreated))
	anonymous, viewer, operator := &client{authAPI: a, ip: "192.0.2.9"}, a.login("viewer"), a.login("operator")
	for _, path := range []string{"/cascades", "/fixed-exits", "/ai-domains", "/speed-tiers", "/nodes/" + node.ID + "/warp"} {
		anonymous.want("GET", path, "", http.StatusUnauthorized)
		viewer.want("GET", path, "", http.StatusOK)
	}
	for route, status := range map[string]int{ // the status proves that the operator got past the guard
		"POST /cascades": http.StatusBadRequest, "DELETE /cascades/" + unknownID: http.StatusNotFound,
		"POST /fixed-exits": http.StatusBadRequest, "DELETE /fixed-exits/" + unknownID: http.StatusNotFound,
		"PUT /ai-domains":   http.StatusBadRequest,
		"POST /speed-tiers": http.StatusBadRequest, "DELETE /speed-tiers/" + unknownID: http.StatusNotFound,
		"PUT /nodes/" + node.ID + "/warp": http.StatusBadRequest,
	} {
		method, path, _ := strings.Cut(route, " ")
		anonymous.want(method, path, `{}`, http.StatusUnauthorized)
		viewer.want(method, path, `{}`, http.StatusForbidden)
		operator.want(method, path, `{}`, status)
	}
}
