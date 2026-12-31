package nodecontrol

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NeciMNK/orbita/internal/pki"
	"github.com/NeciMNK/orbita/internal/protocol"
	"github.com/NeciMNK/orbita/internal/xrayproc"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

// clock is a settable time source.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

type testHub struct {
	*Hub
	t       *testing.T
	ca      *pki.CA
	clock   *clock
	traffic map[string]int64 // user -> bytes received by the sink
}

func newTestHub(t *testing.T, ca *pki.CA) *testHub {
	t.Helper()
	if ca == nil {
		var err error
		if ca, err = pki.NewCA("test"); err != nil {
			t.Fatal(err)
		}
	}
	drivers, err := protocol.NewBuiltinRegistry()
	if err != nil {
		t.Fatal(err)
	}
	h := &testHub{t: t, ca: ca, clock: &clock{time.Now()}, traffic: make(map[string]int64)}
	h.Hub, err = NewHub(HubOptions{
		CA: ca, Drivers: drivers, MasterEndpoints: []string{"127.0.0.1:1"}, MasterName: "m1",
		Traffic: func(users []UserTraffic) {
			for _, u := range users {
				h.traffic[u.User] += u.UplinkBytes + u.DownlinkBytes
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.now = h.clock.now
	return h
}

func (h *testHub) token(nodeID, name string) string {
	h.t.Helper()
	token, err := h.CreateJoinToken(nodeID, NodeSpec{Name: name, CountryCode: "nl"}, 0)
	if err != nil {
		h.t.Fatal(err)
	}
	return token.Token
}

func joinRequest(t *testing.T, token string) (JoinRequest, []byte) {
	t.Helper()
	key, keyPEM, err := pki.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	pub, err := pki.EncodePublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return JoinRequest{Token: token, PublicKeyPEM: string(pub), AgentVersion: "1"}, keyPEM
}

// join enrolls a node and returns its identity and parsed certificate.
func (h *testHub) join(token string) (Identity, *x509.Certificate) {
	h.t.Helper()
	req, keyPEM := joinRequest(h.t, token)
	resp, err := h.Enroll(req)
	if err != nil {
		h.t.Fatal(err)
	}
	cert, err := pki.ParseCertificate([]byte(resp.CertificatePEM))
	if err != nil {
		h.t.Fatal(err)
	}
	return Identity{JoinResponse: resp, PrivateKeyPEM: string(keyPEM)}, cert
}

func (h *testHub) sync(cert *x509.Certificate, report HeartbeatReport) DesiredState {
	h.t.Helper()
	state, err := h.Sync(cert, report)
	if err != nil {
		h.t.Fatal(err)
	}
	return state
}

func trojanInbound(tag string, port int, users ...string) NodeInbound {
	in := NodeInbound{Inbound: protocol.Inbound{
		Tag: tag, Protocol: "trojan", ListenPort: port, Network: "tcp", Security: "tls",
		SNIPool:  []string{"example.com"},
		Settings: json.RawMessage(`{"certificates":[{"certificate_file":"/etc/c.pem","key_file":"/etc/k.pem"}]}`),
	}}
	for _, u := range users {
		in.Users = append(in.Users, protocol.UserCredential{Email: u, Password: "password-" + u})
	}
	return in
}

func TestJoinTokenIsSingleUse(t *testing.T) {
	h := newTestHub(t, nil)
	token := h.token("", "nl-1")

	// A malformed request must not burn the token.
	if _, err := h.Enroll(JoinRequest{Token: token, PublicKeyPEM: "x"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad key: got %v", err)
	}

	const attempts = 8
	req, _ := joinRequest(t, token)
	var wg sync.WaitGroup
	results := make(chan error, attempts)
	for range attempts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := h.Enroll(req)
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	accepted := 0
	for err := range results {
		if err == nil {
			accepted++
		} else if !errors.Is(err, ErrTokenRejected) {
			t.Errorf("unexpected error: %v", err)
		}
	}
	if accepted != 1 {
		t.Errorf("the token was accepted %d times", accepted)
	}
	nodes := h.Nodes()
	if len(nodes) != 1 || !nodes[0].Enrolled || nodes[0].Name != "nl-1" || nodes[0].CountryCode != "NL" ||
		nodes[0].Role != RoleDirect || nodes[0].Status != StatusOffline {
		t.Errorf("unexpected nodes: %+v", nodes)
	}
}

func TestJoinTokenExpires(t *testing.T) {
	h := newTestHub(t, nil)
	req, _ := joinRequest(t, h.token("", "nl-1"))
	h.clock.t = h.clock.t.Add(DefaultTokenTTL)
	if _, err := h.Enroll(req); !errors.Is(err, ErrTokenRejected) {
		t.Errorf("expired token: got %v", err)
	}
	if len(h.Nodes()) != 0 {
		t.Error("an expired token created a node")
	}
	h.token("", "nl-1")
	if len(h.tokens) != 1 {
		t.Errorf("expired tokens are kept: %d", len(h.tokens))
	}
}

func TestCreateJoinTokenRejects(t *testing.T) {
	h := newTestHub(t, nil)
	if _, err := h.RegisterNode(NodeSpec{Name: "taken"}); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, nodeID string
		spec         NodeSpec
		ttl          time.Duration
		want         error
	}{
		{"name taken", "", NodeSpec{Name: "taken"}, 0, ErrNameTaken},
		{"unknown node", "nope", NodeSpec{}, 0, ErrNotFound},
		{"no name", "", NodeSpec{}, 0, ErrInvalid},
		{"control character", "", NodeSpec{Name: "a\nb"}, 0, ErrInvalid},
		{"bad country", "", NodeSpec{Name: "a", CountryCode: "NLD"}, 0, ErrInvalid},
		{"bad role", "", NodeSpec{Name: "a", Role: "root"}, 0, ErrInvalid},
		{"bad egress alert", "", NodeSpec{Name: "a", DailyEgressAlertGB: -1}, 0, ErrInvalid},
		{"bad address", "", NodeSpec{Name: "a", Address: "a b"}, 0, ErrInvalid},
		{"too long", "", NodeSpec{Name: "a"}, MaxTokenTTL + 1, ErrInvalid},
		{"negative", "", NodeSpec{Name: "a"}, -time.Hour, ErrInvalid},
	} {
		if _, err := h.CreateJoinToken(tt.nodeID, tt.spec, tt.ttl); !errors.Is(err, tt.want) {
			t.Errorf("%s: got %v, want %v", tt.name, err, tt.want)
		}
	}
	h.opts.MasterEndpoints = nil
	if _, err := h.CreateJoinToken("", NodeSpec{Name: "a"}, 0); !errors.Is(err, ErrNoEndpoints) {
		t.Errorf("no endpoints: got %v", err)
	}
}

func TestRejoinRevokesOldCertificate(t *testing.T) {
	h := newTestHub(t, nil)
	node, err := h.RegisterNode(NodeSpec{Name: "nl-1"})
	if err != nil {
		t.Fatal(err)
	}
	first, oldCert := h.join(h.token(node.ID, ""))
	if first.NodeID != node.ID {
		t.Errorf("joined as %s, want the registered node %s", first.NodeID, node.ID)
	}
	h.sync(oldCert, HeartbeatReport{})

	_, newCert := h.join(h.token(node.ID, ""))
	// Certificate times have a resolution of one second, so force the difference.
	newCert.NotBefore = oldCert.NotBefore.Add(time.Second)
	h.sync(newCert, HeartbeatReport{})
	if _, err := h.Sync(oldCert, HeartbeatReport{}); !errors.Is(err, ErrIdentityRejected) {
		t.Errorf("old certificate: got %v", err)
	}
	if n := len(h.Nodes()); n != 1 {
		t.Errorf("got %d nodes, want 1", n)
	}
}

func TestTrafficDeduplication(t *testing.T) {
	h := newTestHub(t, nil)
	id, cert := h.join(h.token("", "nl-1"))
	report := func(boot string, seq, bytes int64) TrafficReport {
		return TrafficReport{NodeID: id.NodeID, BootID: boot, ReportSeq: seq,
			Users: []UserTraffic{{User: "alice", UplinkBytes: bytes}, {User: "bob", DownlinkBytes: 1}}}
	}
	for _, tt := range []struct {
		report    TrafficReport
		duplicate bool
		alice     int64
	}{
		{report("boot-1", 1, 100), false, 100},
		{report("boot-1", 1, 100), true, 100}, // retry after a lost answer
		{report("boot-1", 2, 10), false, 110},
		{report("boot-1", 1, 100), true, 110},  // delayed packet
		{report("boot-1", 5, 10), false, 120},  // 3 and 4 went to another master
		{report("boot-2", 1, 100), false, 220}, // the agent was restarted
		{report("boot-2", 1, 100), true, 220},
		{report("boot-1", 5, 10), true, 220},
	} {
		ack, err := h.RecordTraffic(cert, tt.report)
		if err != nil {
			t.Fatal(err)
		}
		if ack.Duplicate != tt.duplicate || h.traffic["alice"] != tt.alice {
			t.Errorf("%s/%d: duplicate=%v alice=%d, want %v and %d", tt.report.BootID, tt.report.ReportSeq,
				ack.Duplicate, h.traffic["alice"], tt.duplicate, tt.alice)
		}
	}
	if n := h.Nodes()[0]; n.UplinkBytes != 220 || n.DownlinkBytes != 4 || h.traffic["bob"] != 4 {
		t.Errorf("node totals: %d up, %d down, bob %d", n.UplinkBytes, n.DownlinkBytes, h.traffic["bob"])
	}

	foreign := report("boot-1", 6, 1)
	foreign.NodeID = newUUID()
	if _, err := h.RecordTraffic(cert, foreign); !errors.Is(err, ErrIdentityRejected) {
		t.Errorf("foreign node ID: got %v", err)
	}
	for _, bad := range []TrafficReport{report("", 1, 1), report("boot-1", 0, 1), report("boot-1", 6, -1)} {
		if _, err := h.RecordTraffic(cert, bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: got %v", bad, err)
		}
	}
	if got := AddBytes(math.MaxInt64-1, 5); got != math.MaxInt64 {
		t.Errorf("AddBytes overflowed to %d", got)
	}
}

func TestTrafficDeduplicationConcurrent(t *testing.T) {
	h := newTestHub(t, nil)
	id, cert := h.join(h.token("", "nl-1"))
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := h.RecordTraffic(cert, TrafficReport{NodeID: id.NodeID, BootID: "b", ReportSeq: 1,
				Users: []UserTraffic{{User: "alice", UplinkBytes: 7}}})
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if h.traffic["alice"] != 7 {
		t.Errorf("counted %d bytes, want 7", h.traffic["alice"])
	}
}

func TestDesiredState(t *testing.T) {
	h := newTestHub(t, nil)
	id, cert := h.join(h.token("", "nl-1"))
	first := h.sync(cert, HeartbeatReport{})
	if first.ConfigVersion != 1 || !json.Valid(first.XrayConfig) {
		t.Fatalf("unexpected first state: %+v", first)
	}
	if state := h.sync(cert, HeartbeatReport{AppliedConfigVersion: 1}); state.XrayConfig != nil {
		t.Error("an up-to-date node receives the config again")
	}

	a, b := trojanInbound("a", 443, "u1", "u2"), trojanInbound("b", 8443, "u1")
	if err := h.SetInbounds(id.NodeID, []NodeInbound{a, b}); err != nil {
		t.Fatal(err)
	}
	second := h.sync(cert, HeartbeatReport{AppliedConfigVersion: 1})
	if second.ConfigVersion != 2 || !bytes.Contains(second.XrayConfig, []byte("password-u2")) {
		t.Fatalf("unexpected second state: %+v", second)
	}
	// The same content in another order is the same desired state.
	a.Users = []protocol.UserCredential{a.Users[1], a.Users[0]}
	if err := h.SetInbounds(id.NodeID, []NodeInbound{b, a}); err != nil {
		t.Fatal(err)
	}
	if state := h.sync(cert, HeartbeatReport{AppliedConfigVersion: 1}); state.ConfigVersion != 2 ||
		!bytes.Equal(state.XrayConfig, second.XrayConfig) {
		t.Errorf("reordering changed the state to version %d", state.ConfigVersion)
	}

	if err := h.SetInbounds(id.NodeID, []NodeInbound{a, a}); !errors.Is(err, ErrInvalid) {
		t.Errorf("duplicate tag: got %v", err)
	}
	if err := h.SetInbounds("nope", nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown node: got %v", err)
	}
}

func TestConfigProtectsLocalNetworks(t *testing.T) {
	h := newTestHub(t, nil)
	config, err := renderXrayConfig(h.opts.Drivers, nil, Overlay{})
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		API     struct{ Listen string }
		Routing struct {
			Rules []struct {
				IP          []string
				OutboundTag string
			}
		}
		Inbounds []any
	}
	if err := json.Unmarshal(config, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Inbounds == nil || !strings.HasPrefix(doc.API.Listen, "127.0.0.1:") {
		t.Errorf("unexpected config: %s", config)
	}
	if len(doc.Routing.Rules) != 1 || doc.Routing.Rules[0].OutboundTag != "block" ||
		!slices.Contains(doc.Routing.Rules[0].IP, "127.0.0.0/8") || !slices.Contains(doc.Routing.Rules[0].IP, "169.254.0.0/16") {
		t.Errorf("local networks are reachable: %+v", doc.Routing.Rules)
	}
}

func TestOverlay(t *testing.T) {
	h := newTestHub(t, nil)
	id, cert := h.join(h.token("", "nl-1"))
	overlay := Overlay{
		Inbounds:    []NodeInbound{trojanInbound("service", 9443, "svc")},
		Outbounds:   []json.RawMessage{json.RawMessage(`{"tag":"out"}`)},
		Rules:       []json.RawMessage{json.RawMessage(`{"outboundTag":"out"}`)},
		Balancers:   []json.RawMessage{json.RawMessage(`{"tag":"b"}`)},
		Observatory: json.RawMessage(`{}`),
	}
	if err := h.SetInbounds(id.NodeID, []NodeInbound{trojanInbound("a", 443, "u1")}); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the repetition must not raise the version
		if err := h.SetOverlay(id.NodeID, overlay); err != nil {
			t.Fatal(err)
		}
	}
	state := h.sync(cert, HeartbeatReport{AppliedConfigVersion: 1})
	var doc struct {
		Inbounds    []struct{ Tag string }
		Outbounds   []struct{ Tag string }
		Observatory json.RawMessage
		Routing     struct {
			DomainStrategy string
			Balancers      []any
			Rules          []struct{ OutboundTag string }
		}
	}
	if err := json.Unmarshal(state.XrayConfig, &doc); err != nil {
		t.Fatal(err)
	}
	// The block rule must come first and see resolved addresses.
	if state.ConfigVersion != 3 || len(doc.Inbounds) != 2 || len(doc.Outbounds) != 3 || doc.Outbounds[0].Tag != "direct" ||
		doc.Observatory == nil || len(doc.Routing.Balancers) != 1 || doc.Routing.DomainStrategy != "IPOnDemand" ||
		len(doc.Routing.Rules) != 2 || doc.Routing.Rules[0].OutboundTag != "block" {
		t.Errorf("unexpected version %d: %s", state.ConfigVersion, state.XrayConfig)
	}

	bad := Overlay{Inbounds: []NodeInbound{trojanInbound("a", 9443, "svc")}}
	if err := h.SetOverlay(id.NodeID, bad); !errors.Is(err, ErrInvalid) {
		t.Errorf("duplicate tag: got %v", err)
	}
	if err := h.SetOverlay("nope", Overlay{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown node: got %v", err)
	}

	// An adopted node keeps running what this master does not know.
	second := newTestHub(t, h.ca)
	second.sync(cert, HeartbeatReport{AppliedConfigVersion: 3})
	if err := second.SetOverlay(id.NodeID, overlay); err != nil {
		t.Fatal(err)
	}
	if state := second.sync(cert, HeartbeatReport{AppliedConfigVersion: 3}); state.ConfigVersion != 3 || state.XrayConfig != nil {
		t.Errorf("the overlay replaced an unknown config: %+v", state)
	}
	if err := second.SetInbounds(id.NodeID, nil); err != nil {
		t.Fatal(err)
	}
	if state := second.sync(cert, HeartbeatReport{AppliedConfigVersion: 3}); !bytes.Contains(state.XrayConfig, []byte(`"service"`)) {
		t.Errorf("the overlay is lost: %+v", state)
	}
}

func TestMasterAdoptsUnknownNode(t *testing.T) {
	first := newTestHub(t, nil)
	id, cert := first.join(first.token("", "nl-1"))

	second := newTestHub(t, first.ca) // another master, or the same one restarted
	state := second.sync(cert, HeartbeatReport{AppliedConfigVersion: 7, XrayRunning: true})
	if state.XrayConfig != nil || state.ConfigVersion != 7 {
		t.Errorf("adoption replaces the running config: %+v", state)
	}
	node := second.Nodes()[0]
	if node.ID != id.NodeID || node.Name != "nl-1" || node.CountryCode != "NL" || node.Status != StatusOnline {
		t.Errorf("unexpected node: %+v", node)
	}
	if err := second.SetInbounds(node.ID, nil); err != nil {
		t.Fatal(err)
	}
	if state := second.sync(cert, HeartbeatReport{AppliedConfigVersion: 7}); state.ConfigVersion != 8 || state.XrayConfig == nil {
		t.Errorf("the version did not continue: %+v", state)
	}
}

func TestNodeStatusAndTopology(t *testing.T) {
	h := newTestHub(t, nil)
	_, cert := h.join(h.token("", "nl-1"))
	status := func() NodeStatus { return h.Nodes()[0].Status }

	h.sync(cert, HeartbeatReport{XrayRunning: true, CPUPercent: 250, RAMPercent: math.Inf(1), LoadScore: math.NaN(), OnlineUsers: -1})
	if n := h.Nodes()[0]; n.Status != StatusOnline || n.CPUPercent != 100 || n.RAMPercent != 100 || n.LoadScore != 0 || n.OnlineUsers != 0 {
		t.Errorf("unexpected node: %+v", n)
	}
	topology := h.Topology()
	if len(topology.Masters) != 1 || len(topology.Links) != 1 || topology.Links[0].Source != topology.Masters[0].ID ||
		topology.Links[0].Target != topology.Nodes[0].ID {
		t.Errorf("unexpected topology: %+v", topology)
	}
	h.clock.t = h.clock.t.Add(offlineAfter + time.Second)
	if status() != StatusOnline || h.Nodes()[0].UnreachableSince == nil {
		t.Errorf("node within the hold time is %s", status())
	}
	h.clock.t = h.clock.t.Add(DefaultDownHold)
	if status() != StatusOffline {
		t.Errorf("silent node is %s", status())
	}
	h.sync(cert, HeartbeatReport{XrayRunning: true, ConfigError: "bad"})
	if status() != StatusDegraded {
		t.Errorf("node with a config error is %s", status())
	}
	if _, err := h.Sync(cert, HeartbeatReport{AppliedConfigVersion: math.MaxInt64}); !errors.Is(err, ErrInvalid) {
		t.Errorf("absurd version: got %v", err)
	}
}

// fakeXray implements ConfigApplier and TrafficSource.
type fakeXray struct {
	running  bool
	err      error
	configs  []string // of all attempts
	counters map[string]UserTraffic
}

func (f *fakeXray) Apply(_ context.Context, config []byte) error {
	f.configs = append(f.configs, string(config))
	if f.err == nil {
		f.running = true
	}
	return f.err
}

func (f *fakeXray) Running() bool { return f.running }

func (f *fakeXray) Counters(context.Context) (map[string]UserTraffic, error) { return f.counters, nil }

func (f *fakeXray) setBytes(n int64) {
	f.counters = map[string]UserTraffic{"alice": {User: "alice", DownlinkBytes: n}}
}

// startMaster serves the hub over real mTLS and returns its endpoint. wrap may
// be nil.
func (h *testHub) startMaster(wrap func(http.Handler) http.Handler) (string, *httptest.Server) {
	h.t.Helper()
	key, keyPEM, err := pki.GenerateKey()
	if err != nil {
		h.t.Fatal(err)
	}
	cert, err := h.ca.SignServer([]string{"127.0.0.1"}, &key.PublicKey)
	if err != nil {
		h.t.Fatal(err)
	}
	handler := h.Handler(discard)
	if wrap != nil {
		handler = wrap(handler)
	}
	server := httptest.NewUnstartedServer(handler)
	server.Config.ErrorLog = slog.NewLogLogger(discard.Handler(), slog.LevelDebug)
	if server.TLS, err = pki.ServerTLSConfig(h.ca.CertPEM(), pki.EncodeCertificate(cert), keyPEM); err != nil {
		h.t.Fatal(err)
	}
	server.StartTLS()
	h.t.Cleanup(server.Close)
	return server.Listener.Addr().String(), server
}

func newTestAgent(t *testing.T, id Identity, dir string, xray *fakeXray, endpoints ...string) *Agent {
	t.Helper()
	agent, err := NewAgent(AgentOptions{
		Identity: id, Endpoints: endpoints, DataDir: dir, Applier: xray, Traffic: xray, Version: "test", Logger: discard,
		Interval: time.Millisecond, MinBackoff: time.Millisecond, MaxBackoff: 2 * time.Millisecond, RequestTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.client.CloseIdleConnections)
	return agent
}

func mustSync(t *testing.T, a *Agent) {
	t.Helper()
	if err := a.syncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestAgentAppliesDesiredState(t *testing.T) {
	h := newTestHub(t, nil)
	id, _ := h.join(h.token("", "nl-1"))
	endpoint, _ := h.startMaster(nil)
	xray, dir := &fakeXray{}, t.TempDir()
	agent := newTestAgent(t, id, dir, xray, endpoint)

	mustSync(t, agent)
	mustSync(t, agent)
	if len(xray.configs) != 1 {
		t.Fatalf("xray was configured %d times, want once", len(xray.configs))
	}
	if n := h.Nodes()[0]; n.Status != StatusOnline || n.AppliedConfigVersion != 1 || n.AgentVersion != "test" {
		t.Errorf("unexpected node: %+v", n)
	}

	// A refused config is reported, but not tried over and over.
	xray.err = fmt.Errorf("%w: nope", xrayproc.ErrInvalidConfig)
	if err := h.SetInbounds(id.NodeID, []NodeInbound{trojanInbound("a", 443, "u")}); err != nil {
		t.Fatal(err)
	}
	mustSync(t, agent)
	mustSync(t, agent)
	if n := h.Nodes()[0]; len(xray.configs) != 2 || n.Status != StatusDegraded || n.AppliedConfigVersion != 1 ||
		!strings.Contains(n.ConfigError, "nope") {
		t.Errorf("after %d attempts: %+v", len(xray.configs), n)
	}
	// A corrected one is.
	xray.err = nil
	if err := h.SetInbounds(id.NodeID, []NodeInbound{trojanInbound("a", 8443, "u")}); err != nil {
		t.Fatal(err)
	}
	mustSync(t, agent)
	if n := h.Nodes()[0]; n.Status != StatusOnline || n.AppliedConfigVersion != 3 {
		t.Errorf("unexpected node: %+v", n)
	}

	// After a reboot without a master, the saved config is used.
	rebooted := &fakeXray{}
	offline := newTestAgent(t, id, dir, rebooted, closedPort(t))
	offline.restore()
	if err := offline.syncOnce(context.Background()); err == nil {
		t.Error("sync without a master succeeded")
	}
	if !rebooted.running || rebooted.configs[0] != xray.configs[2] {
		t.Error("the saved config was not restored")
	}
}

// closedPort returns an address where nothing listens.
func closedPort(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().String()
}

func TestAgentFailover(t *testing.T) {
	first := newTestHub(t, nil)
	second := newTestHub(t, first.ca)
	id, _ := first.join(first.token("", "nl-1"))
	endpoint1, server1 := first.startMaster(nil)
	endpoint2, server2 := second.startMaster(nil)
	xray := &fakeXray{}
	agent := newTestAgent(t, id, t.TempDir(), xray, endpoint1, endpoint2)

	mustSync(t, agent)
	if len(second.Nodes()) != 0 {
		t.Error("the second master was used although the first one works")
	}
	server1.Close()
	xray.setBytes(50)
	mustSync(t, agent)
	if nodes := second.Nodes(); len(nodes) != 1 || nodes[0].Status != StatusOnline {
		t.Errorf("no failover: %+v", nodes)
	}
	if first.traffic["alice"] != 0 || second.traffic["alice"] != 50 {
		t.Errorf("traffic: %d and %d", first.traffic["alice"], second.traffic["alice"])
	}

	// Without any master Xray stays untouched and the loop keeps trying.
	server2.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	agent.Run(ctx)
	if !xray.running || len(xray.configs) != 1 {
		t.Errorf("running=%v after %d configs", xray.running, len(xray.configs))
	}
}

func TestAgentRetriesTrafficWithoutDoubleCounting(t *testing.T) {
	h := newTestHub(t, nil)
	id, _ := h.join(h.token("", "nl-1"))
	loseAnswers := true
	endpoint, _ := h.startMaster(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == PathTraffic && loseAnswers {
				// The master counts the report, but the agent never learns about it.
				next.ServeHTTP(httptest.NewRecorder(), r)
				http.Error(w, "lost", http.StatusBadGateway)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	xray := &fakeXray{}
	agent := newTestAgent(t, id, t.TempDir(), xray, endpoint)

	mustSync(t, agent) // starts xray
	xray.setBytes(100)
	if err := agent.syncOnce(context.Background()); err == nil {
		t.Fatal("the lost answer was not noticed")
	}
	xray.setBytes(130) // arrives while the first report is still open
	loseAnswers = false
	mustSync(t, agent)
	if got := h.traffic["alice"]; got != 130 {
		t.Errorf("counted %d bytes, want 130", got)
	}
	xray.setBytes(20) // xray was restarted
	mustSync(t, agent)
	if got := h.traffic["alice"]; got != 150 {
		t.Errorf("counted %d bytes, want 150", got)
	}
	if n := h.Nodes()[0]; n.DownlinkBytes != 150 {
		t.Errorf("node total is %d", n.DownlinkBytes)
	}
}

func TestListenerRequiresCertificate(t *testing.T) {
	h := newTestHub(t, nil)
	rec := httptest.NewRecorder()
	h.Handler(discard).ServeHTTP(rec, httptest.NewRequest("POST", PathSync, strings.NewReader("{}")))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("got status %d without TLS", rec.Code)
	}
}

func TestJoinOverHTTP(t *testing.T) {
	h := newTestHub(t, nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req JoinRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || r.URL.Path != PathJoin {
			t.Errorf("unexpected request to %s: %v", r.URL.Path, err)
		}
		resp, err := h.Enroll(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()
	token, dir := h.token("", "nl-1"), filepath.Join(t.TempDir(), "agent")

	if _, err := LoadIdentity(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("identity before joining: %v", err)
	}
	id, err := Join(context.Background(), nil, server.URL+"/", token, "1")
	if err != nil {
		t.Fatal(err)
	}
	if err := SaveIdentity(dir, id); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.NodeID != id.NodeID || loaded.PrivateKeyPEM != id.PrivateKeyPEM || len(loaded.MasterEndpoints) != 1 {
		t.Error("the identity changed in the round trip")
	}
	if _, err := Join(context.Background(), nil, server.URL, token, "1"); err == nil {
		t.Error("the token worked twice")
	}
	for _, url := range []string{"http://panel.example.com", "panel.example.com", "https://", "ftp://localhost", ""} {
		if _, err := parseMasterURL(url); err == nil {
			t.Errorf("master URL %q was accepted", url)
		}
	}
}

func TestParseStats(t *testing.T) {
	got, err := parseStats([]byte(`{"stat":[
		{"name":"user>>>u1>>>traffic>>>uplink","value":"12"},
		{"name":"user>>>u1>>>traffic>>>downlink","value":34},
		{"name":"user>>>u2>>>traffic>>>uplink"},
		{"name":"inbound>>>a>>>traffic>>>uplink","value":5}]}`))
	if err != nil || len(got) != 1 || got["u1"] != (UserTraffic{"u1", 12, 34}) {
		t.Errorf("got %+v (%v)", got, err)
	}
	if got, err := parseStats([]byte(`{}`)); err != nil || len(got) != 0 {
		t.Errorf("empty document: %+v (%v)", got, err)
	}
	if _, err := parseStats([]byte(`nope`)); err == nil {
		t.Error("garbage was accepted")
	}
}

func TestParseLoad(t *testing.T) {
	busy, full, ok := parseCPU("cpu  10 20 30 400 50 1 2 3 99 99\ncpu0 1 1 1 1 1\n")
	if !ok || busy != 66 || full != 516 {
		t.Errorf("got busy=%d full=%d ok=%v", busy, full, ok)
	}
	if got := parseMemory("MemTotal: 1000 kB\nMemFree: 1 kB\nMemAvailable: 250 kB\n"); got != 75 {
		t.Errorf("memory: got %v", got)
	}
	if got := (Load{CPUPercent: 100}).Score(); got != 1 {
		t.Errorf("a saturated CPU scores %v", got)
	}
}
