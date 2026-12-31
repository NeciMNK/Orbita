package nodecontrol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/NeciMNK/orbita/internal/edgeproxy"
	"github.com/NeciMNK/orbita/internal/xrayproc"
)

func testEdge(stream string) *Edge {
	return &Edge{
		Files: edgeproxy.Files{Stream: stream, HTTP: "h"},
		Bindings: map[string]edgeproxy.Binding{
			"a": {Port: 20001, AcceptProxyProtocol: true}, "b": {Port: 20002, PlainHTTP: true}, "unknown": {Port: 20003},
		},
	}
}

func TestEdgeMovesInboundsToLoopback(t *testing.T) {
	h := newTestHub(t, nil)
	id, cert := h.join(h.token("", "nl-1"))
	ws := trojanInbound("b", 443, "u")
	ws.Inbound.Network, ws.Inbound.SNIPool = "ws", nil
	if err := h.SetInbounds(id.NodeID, []NodeInbound{trojanInbound("a", 443, "u"), ws, trojanInbound("c", 9443, "u")}); err != nil {
		t.Fatal(err)
	}
	if err := h.SetOverlay(id.NodeID, Overlay{Edge: testEdge("s")}); err != nil {
		t.Fatal(err)
	}
	state := h.sync(cert, HeartbeatReport{})
	if state.EdgeProxy == nil || state.EdgeProxy.Stream != "s" {
		t.Fatalf("the node does not get the nginx files: %+v", state.EdgeProxy)
	}
	var config struct {
		Inbounds []struct {
			Tag, Listen string
			Port        int
			Stream      struct {
				Security string
				TLS      any `json:"tlsSettings"`
				Sockopt  struct{ AcceptProxyProtocol bool }
			} `json:"streamSettings"`
		}
	}
	if err := json.Unmarshal(state.XrayConfig, &config); err != nil {
		t.Fatal(err)
	}
	a, b, c := config.Inbounds[0], config.Inbounds[1], config.Inbounds[2]
	if a.Listen != "127.0.0.1" || a.Port != 20001 || a.Stream.Security != "tls" || !a.Stream.Sockopt.AcceptProxyProtocol {
		t.Errorf("unexpected passthrough inbound: %+v", a)
	}
	if b.Listen != "127.0.0.1" || b.Port != 20002 || b.Stream.Security != "none" || b.Stream.TLS != nil || b.Stream.Sockopt.AcceptProxyProtocol {
		t.Errorf("unexpected HTTP inbound: %+v", b)
	}
	if c.Listen != "" || c.Port != 9443 {
		t.Errorf("an inbound without a binding was moved: %+v", c)
	}

	// The files alone are a change, but setting the same again is none, also after a restart.
	version := state.ConfigVersion
	set := func(target *Hub, edge *Edge, want int64) {
		t.Helper()
		if err := target.SetOverlay(id.NodeID, Overlay{Edge: edge}); err != nil {
			t.Fatal(err)
		}
		if got := target.Nodes()[0].DesiredConfigVersion; got != want {
			t.Errorf("got version %d, want %d", got, want)
		}
	}
	set(h.Hub, testEdge("s"), version)
	set(h.Hub, testEdge("s2"), version+1)
	restarted := newTestHub(t, h.ca)
	h.Export(func(nodes []NodeRecord) {
		if err := restarted.Restore(nodes); err != nil {
			t.Fatal(err)
		}
	})
	set(restarted.Hub, testEdge("s2"), version+1)
	set(restarted.Hub, nil, version+2)
	if state := restarted.sync(cert, HeartbeatReport{}); state.EdgeProxy != nil {
		t.Error("the nginx files were not taken back")
	}
}

// fakeEdge is an EdgeApplier that writes to the same log as the Xray of orderedXray.
type fakeEdge struct {
	log                  *[]string
	failTest, failReload bool
}

func (f *fakeEdge) Apply(_ context.Context, files edgeproxy.Files, switchover func() error) error {
	name := files.Stream
	if files == edgeproxy.Disabled() {
		name = "off"
	}
	if f.failTest {
		*f.log = append(*f.log, "refused")
		return edgeproxy.ErrRejected
	}
	if switchover != nil {
		if err := switchover(); err != nil {
			return err
		}
	}
	if f.failReload {
		return errors.New("reload")
	}
	*f.log = append(*f.log, "nginx "+name)
	return nil
}

type orderedXray struct {
	fakeXray
	log *[]string
}

func (x *orderedXray) Apply(ctx context.Context, config []byte) error {
	*x.log = append(*x.log, "xray "+string(config))
	return x.fakeXray.Apply(ctx, config)
}

func TestAgentOrdersNginxAndXray(t *testing.T) {
	h := newTestHub(t, nil)
	id, _ := h.join(h.token("", "nl-1"))
	var log []string
	xray, edge := &orderedXray{log: &log}, &fakeEdge{log: &log}
	agent := newTestAgent(t, id, t.TempDir(), &xray.fakeXray, "127.0.0.1:1")
	agent.opts.Applier, agent.opts.EdgeProxy, agent.opts.EdgeProxyPort = xray, edge, 4443
	ctx := context.Background()
	state := func(version int64, config, stream string) DesiredState {
		s := DesiredState{ConfigVersion: version, XrayConfig: json.RawMessage(config)}
		if stream != "" {
			s.EdgeProxy = &edgeproxy.Files{Stream: stream}
		}
		return s
	}
	step := func(desired DesiredState, wantApplied int64, wantLog ...string) {
		t.Helper()
		log = nil
		agent.apply(ctx, desired)
		if got, want := strings.Join(log, ","), strings.Join(wantLog, ","); got != want {
			t.Errorf("version %d: got %q, want %q", desired.ConfigVersion, got, want)
		}
		if agent.applied.ConfigVersion != wantApplied {
			t.Errorf("version %d: applied is %d, want %d (%s)", desired.ConfigVersion, agent.applied.ConfigVersion, wantApplied, agent.configError)
		}
	}

	if r := agent.heartbeat(); r.EdgeProxyPort != 4443 || r.EdgeProxyActive {
		t.Errorf("unexpected heartbeat: %+v", r)
	}
	step(state(1, "1", ""), 1, "xray 1")

	// Files that Nginx refuses must not interrupt Xray, and are tried again, since the reason
	// may be a missing certificate file.
	edge.failTest = true
	for range 2 {
		step(state(2, "2", "s2"), 1, "refused", "xray 1")
	}
	edge.failTest = false
	edge.failReload = true
	step(state(2, "2", "s2"), 1, "xray 2", "xray 1")
	edge.failReload = false
	step(state(2, "2", "s2"), 2, "xray 2", "nginx s2")
	if r := agent.heartbeat(); !r.EdgeProxyActive || r.ConfigError != "" {
		t.Errorf("unexpected heartbeat: %+v", r)
	}

	// Turning it off: Nginx releases the ports first, and gets them back if Xray fails.
	xray.err = fmt.Errorf("%w: port", xrayproc.ErrStartFailed)
	step(state(3, "3", ""), 2, "nginx off", "xray 3", "nginx s2")
	xray.err = nil
	step(state(4, "4", ""), 4, "nginx off", "xray 4")
	if agent.heartbeat().EdgeProxyActive {
		t.Error("nginx still counts as active")
	}

	// Without permission to manage Nginx, the node must keep its public listeners.
	agent.opts.EdgeProxy = nil
	step(state(5, "5", "s5"), 4)
	if r := agent.heartbeat(); r.EdgeProxyPort != 0 || !strings.Contains(r.ConfigError, "ORBITA_NGINX_ENABLED") {
		t.Errorf("unexpected heartbeat: %+v", r)
	}
}

func TestAgentReloadsNginxAfterStart(t *testing.T) {
	h := newTestHub(t, nil)
	id, _ := h.join(h.token("", "nl-1"))
	var log []string
	agent := newTestAgent(t, id, t.TempDir(), &fakeXray{running: true}, "127.0.0.1:1")
	edge := &fakeEdge{log: &log, failTest: true}
	agent.opts.EdgeProxy = edge
	agent.applied = DesiredState{ConfigVersion: 1, XrayConfig: json.RawMessage("1"), EdgeProxy: &edgeproxy.Files{Stream: "s"}}
	agent.reviveEdge(context.Background())
	if agent.heartbeat().ConfigError == "" {
		t.Error("the failure is not reported")
	}
	edge.failTest = false
	for range 2 {
		agent.reviveEdge(context.Background())
	}
	if got := strings.Join(log, ","); got != "refused,nginx s" || agent.heartbeat().ConfigError != "" {
		t.Errorf("got %q, error %q", got, agent.heartbeat().ConfigError)
	}
}
