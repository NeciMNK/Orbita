package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/NeciMNK/orbita/internal/acme"
	"github.com/NeciMNK/orbita/internal/edgeproxy"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/protocol"
	"github.com/NeciMNK/orbita/internal/subserver"
)

type edgePreview struct {
	NodeID   string `json:"node_id"`
	Stream   string `json:"stream_conf"`
	HTTP     string `json:"http_conf"`
	Problems []struct {
		HostID, Message string
	}
}

// report lets a node report its Nginx and returns the desired state.
func (a *routingAPI) report(nodeID string, port int, active bool) nodecontrol.DesiredState {
	a.t.Helper()
	state, err := a.hub.Sync(a.certs[nodeID], nodecontrol.HeartbeatReport{XrayRunning: true, EdgeProxyPort: port, EdgeProxyActive: active})
	if err != nil {
		a.t.Fatal(err)
	}
	a.service.Reconcile()
	return state
}

func (a *routingAPI) edgeNode(nodeID string) edgeProxyNode {
	a.t.Helper()
	for _, n := range call[edgeProxyInfo](a.testAPI, "GET", "/settings/edge-proxy", "", http.StatusOK).Nodes {
		if n.NodeID == nodeID {
			return n
		}
	}
	a.t.Fatal("the node is missing")
	return edgeProxyNode{}
}

// hostOn returns the request for a host on a node, with the given port and server name.
func hostOn(t *testing.T, nodeID, tag, sni string, port int) string {
	t.Helper()
	inbound, _ := testInbound(t)
	inbound = strings.NewReplacer(`"tag":"in"`, fmt.Sprintf(`"tag":%q,"node_id":%q`, tag, nodeID),
		`"listen_port":443`, fmt.Sprintf(`"listen_port":%d`, port), `["www.example.com"]`, fmt.Sprintf(`[%q]`, sni)).Replace(inbound)
	return hostBody(t, map[string]any{"name": tag, "port": port, "inbound": json.RawMessage(inbound)})
}

func TestEdgeProxyIsForOwnersAndAudited(t *testing.T) {
	a := newAuthAPI(t)
	const path, body = "/settings/edge-proxy", `{"enabled":false,"panel_domain":"Panel.example.com"}`
	anonymous := &client{authAPI: a, ip: "192.0.2.9"}
	viewer := a.login("viewer")
	for _, p := range []string{path, path + "/preview"} {
		anonymous.want("GET", p, "", http.StatusUnauthorized)
		viewer.want("GET", p, "", http.StatusOK)
	}
	for _, c := range []*client{viewer, a.login("operator")} {
		c.want("PUT", path, body, http.StatusForbidden)
	}
	if !a.store.EdgeProxy().Enabled {
		t.Error("multiplexing is not on by default, or a refused request changed it")
	}
	owner := a.login("owner")
	for _, bad := range []string{
		`{}`, `{"enabled":true,"panel_domain":"a.example.com;"}`, `{"enabled":true,"cert_file":"/a\n","key_file":"/b"}`,
		`{"enabled":true,"port80_paths":["/a}"]}`, `{"enabled":true,"panel_node_id":"` + unknownID + `"}`,
		`{"enabled":true,"node_overrides":{"` + unknownID + `":true}}`,
	} {
		owner.want("PUT", path, bad, http.StatusBadRequest)
	}
	got := decode[edgeProxyInfo](t, owner.want("PUT", path, body, http.StatusOK))
	if got.Enabled || got.PanelDomain != "panel.example.com" || got.Nodes == nil || got.NodeOverrides == nil {
		t.Errorf("unexpected settings: %+v", got)
	}
	log := a.store.AuditLog()
	if e := log[len(log)-1]; e.Action != "settings.edge_proxy.update" || e.AdminUsername != "owner" || e.Payload["enabled"] != false {
		t.Errorf("unexpected audit entry: %+v", e)
	}
	if got.EnableIPv6 {
		t.Error("IPv6 is on without being asked for")
	}
	// The preview works while multiplexing is off.
	preview := decode[edgePreview](t, viewer.want("GET", path+"/preview", "", http.StatusOK))
	if !strings.Contains(preview.Stream, "panel.example.com 127.0.0.1:4443;") || !strings.Contains(preview.HTTP, "proxy_pass http://127.0.0.1:8080;") {
		t.Errorf("unexpected preview: %+v", preview)
	}
}

func TestEdgeProxySurvivesRestart(t *testing.T) {
	p := newPanel(t)
	node := p.addNode("n1", "NL")
	call[edgeProxyInfo](p.testAPI, "PUT", "/settings/edge-proxy",
		fmt.Sprintf(`{"enabled":true,"node_overrides":{%q:false},"sub_domain":"sub.example.com","port80_paths":["/x"],"enable_ipv6":true}`, strings.ToUpper(node)), http.StatusOK)
	got := p.restart().store.EdgeProxy()
	if !got.Enabled || got.EnabledFor(node) || got.SubDomain != "sub.example.com" || len(got.Port80Paths) != 1 || !got.EnableIPv6 {
		t.Errorf("unexpected settings after a restart: %+v", got)
	}

	// A state file from before this feature must not move the ports of its nodes.
	data, err := p.store.MarshalState()
	if err != nil {
		t.Fatal(err)
	}
	doc, err := decodeState(data)
	if err != nil {
		t.Fatal(err)
	}
	doc.EdgeProxy = nil
	old := NewMemoryStore()
	if err := old.restore(doc); err != nil {
		t.Fatal(err)
	}
	if s := old.EdgeProxy(); s.EnabledFor(node) || !s.EnabledFor(unknownID) {
		t.Errorf("unexpected defaults after an update: %+v", s)
	}
}

func TestEdgeProxyReachesNodesAndSubscriptions(t *testing.T) {
	a := newRoutingAPI(t)
	fronted, other := a.addNode("fronted", "NL"), a.addNode("other", "DE")
	hosts := map[string]string{}
	for tag, body := range map[string]string{
		"one": hostOn(t, fronted, "one", "one.example.com", 443),
		"two": hostOn(t, fronted, "two", "two.example.com", 9443),
		"far": hostOn(t, other, "far", "one.example.com", 9444),
	} {
		hosts[tag] = call[hostInfo](a.testAPI, "POST", "/hosts", body, http.StatusCreated).ID
	}
	user := call[User](a.testAPI, "POST", "/users", `{"username":"alice"}`, http.StatusCreated)
	registry, err := protocol.NewBuiltinRegistry()
	if err != nil {
		t.Fatal(err)
	}
	source := NewSubscriptionSource(a.store, a.hub, nil)
	sub := subserver.NewHandler(subserver.Options{Source: source, Registry: registry})
	// wantPorts checks the ports in the subscription, through its cache.
	wantPorts := func(step string, one, two, far int) {
		t.Helper()
		rec := httptest.NewRecorder()
		sub.ServeHTTP(rec, httptest.NewRequest("GET", "/sub/"+user.SubToken+"?format=singbox", nil))
		var config struct {
			Outbounds []struct {
				Port int `json:"server_port"`
				TLS  struct {
					Name string `json:"server_name"`
				}
			}
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &config); err != nil {
			t.Fatalf("%v: %s", err, rec.Body)
		}
		var names []string
		for _, o := range config.Outbounds {
			if o.Port != 0 {
				names = append(names, fmt.Sprintf("%s:%d", o.TLS.Name, o.Port))
			}
		}
		for _, want := range []string{fmt.Sprintf("one.example.com:%d", one), fmt.Sprintf("two.example.com:%d", two), fmt.Sprintf("one.example.com:%d", far)} {
			if !strings.Contains(strings.Join(names, " ")+" ", want+" ") {
				t.Errorf("%s: %s is missing in %v", step, want, names)
			}
		}
	}

	a.service.Reconcile()
	if state := a.report(fronted, 0, false); state.EdgeProxy != nil {
		t.Fatal("a node without permission to manage Nginx got files for it")
	}
	wantPorts("nginx not allowed", 443, 9443, 9444)

	a.report(fronted, 5443, false)
	state := a.report(fronted, 5443, false)
	if state.EdgeProxy == nil || !strings.Contains(state.EdgeProxy.Stream, "two.example.com 127.0.0.1:") ||
		!strings.Contains(state.EdgeProxy.HTTP, "listen 127.0.0.1:5443 ssl") {
		t.Fatalf("unexpected files: %+v", state.EdgeProxy)
	}
	wantPorts("not applied yet", 443, 9443, 9444)

	a.report(fronted, 5443, true)
	wantPorts("active", 443, 443, 9444)
	if n := a.edgeNode(fronted); !n.Enabled || !n.NginxReady || !n.Active || len(n.Problems) != 0 {
		t.Errorf("unexpected status: %+v", n)
	}
	if ports := a.store.NodePorts(fronted); len(ports) != 1 || ports[0] != 443 {
		t.Errorf("peers probe the ports %v", ports)
	}

	// Hosts that Nginx could not tell apart are refused there, but not on other nodes.
	a.wantError("POST", "/hosts", hostOn(t, fronted, "three", "two.example.com", 9555), http.StatusBadRequest)
	call[hostInfo](a.testAPI, "POST", "/hosts", hostOn(t, other, "three", "one.example.com", 9555), http.StatusCreated)

	// A panel domain that an inbound already uses is reported, and the inbound is what loses.
	put := func(body string) edgeProxyInfo {
		t.Helper()
		return call[edgeProxyInfo](a.testAPI, "PUT", "/settings/edge-proxy", body, http.StatusOK)
	}
	put(fmt.Sprintf(`{"enabled":true,"panel_domain":"two.example.com","panel_node_id":%q}`, fronted))
	if n := a.edgeNode(fronted); len(n.Problems) != 1 || n.Problems[0].HostID != hosts["two"] {
		t.Errorf("unexpected problems: %+v", n.Problems)
	}
	preview := call[edgePreview](a.testAPI, "GET", "/settings/edge-proxy/preview?node_id="+fronted, "", http.StatusOK)
	if preview.NodeID != fronted || !strings.Contains(preview.HTTP, "proxy_pass http://127.0.0.1:8080;") || len(preview.Problems) != 1 {
		t.Errorf("unexpected preview: %+v", preview)
	}
	a.wantError("GET", "/settings/edge-proxy/preview?node_id="+unknownID, "", http.StatusNotFound)

	// Switching off a single node takes the files back. The subscriptions follow the node.
	put(fmt.Sprintf(`{"enabled":true,"node_overrides":{%q:false}}`, fronted))
	if state := a.report(fronted, 5443, true); state.EdgeProxy != nil || len(state.XrayConfig) == 0 {
		t.Errorf("unexpected state: %+v", state)
	}
	wantPorts("still active on the node", 443, 443, 9444)
	a.report(fronted, 5443, false)
	wantPorts("off", 443, 9443, 9444)
	if put(`{"enabled":false}`).EnabledFor(fronted) || a.store.EdgeProxy().NodeOverrides[fronted] {
		t.Error("a request without overrides changed them")
	}
}

// TestPanelEdgeFiles covers the Nginx on the machine of the panel, which must publish a new panel
// before anybody can log in and choose settings.
func TestPanelEdgeFiles(t *testing.T) {
	s := NewMemoryStore()
	s.SetEdgeUpstreams("127.0.0.1:9000", ":9001", "https://panel.example.com", "https://sub.example.com:443")
	expires := testNow
	files, err := s.PanelEdgeFiles(4443, []acme.Certificate{
		{Domains: []string{"*.example.com"}, Staging: true, NotAfter: &expires, CertPath: "/staging.pem", KeyPath: "/staging.key"},
		{Domains: []string{"*.example.com"}, NotAfter: &expires, CertPath: "/issued.pem", KeyPath: "/issued.key"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"server_name panel.example.com;", "server_name sub.example.com;", "proxy_pass http://127.0.0.1:9000;", "proxy_pass http://127.0.0.1:9001;",
		"ssl_certificate /issued.pem;",
	} {
		if !strings.Contains(files.HTTP, want) {
			t.Errorf("%q is missing in:\n%s", want, files.HTTP)
		}
	}
	if strings.Contains(files.HTTP, "/staging") {
		t.Error("an untrusted certificate is used")
	}

	settings := s.EdgeProxy()
	settings.PanelNodeID = unknownID // the agent on this machine is responsible
	s.UpdateEdgeProxy(settings, Actor{})
	if files, err := s.PanelEdgeFiles(4443, nil); err != nil || files != edgeproxy.Disabled() {
		t.Errorf("the panel competes with the agent: %v", err)
	}
	other := NewMemoryStore()
	other.SetEdgeUpstreams("127.0.0.1:9000", ":9001", "https://panel.example.com:8444", "")
	if files, err := other.PanelEdgeFiles(4443, nil); err != nil || strings.Contains(files.HTTP, "panel.example.com") {
		t.Errorf("a URL with another port was published: %v", err)
	}
}
