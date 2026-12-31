package nodecontrol

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

// probeCluster is a hub with a suspect node "a" and two peers. All nodes have an address.
type probeCluster struct {
	*testHub
	certs map[string]*x509.Certificate
	ids   map[string]string
}

func newProbeCluster(t *testing.T) *probeCluster {
	c := &probeCluster{testHub: newTestHub(t, nil), certs: map[string]*x509.Certificate{}, ids: map[string]string{}}
	c.opts.Ports = func(string) []int { return []int{8443, 443} }
	for _, name := range []string{"a", "b", "c"} {
		token, err := c.CreateJoinToken("", NodeSpec{Name: name, Address: name + ".example.com"}, 0)
		if err != nil {
			t.Fatal(err)
		}
		id, cert := c.join(token.Token)
		c.certs[name], c.ids[name] = cert, id.NodeID
		c.beat(name)
	}
	c.wantTransitions()
	return c
}

func (c *probeCluster) beat(name string, results ...ProbeResult) []ProbeRequest {
	c.t.Helper()
	return c.sync(c.certs[name], HeartbeatReport{XrayRunning: true, ProbeResults: results}).Probes
}

func (c *probeCluster) node(name string) Node {
	for _, n := range c.Nodes() {
		if n.Name == name {
			return n
		}
	}
	return Node{}
}

func (c *probeCluster) wantTransitions(want ...string) {
	c.t.Helper()
	got := c.TakeTransitions()
	ok := len(got) == len(want)
	for i := 0; ok && i < len(want); i++ {
		ok = got[i].Node.Name+" "+string(got[i].Kind) == want[i]
	}
	if !ok {
		c.t.Errorf("got transitions %+v, want %v", got, want)
	}
}

// pass lets time go by while only the peers report, and returns what b was asked.
func (c *probeCluster) pass(d time.Duration, answer *ProbeResult) (asked []ProbeRequest) {
	for end := c.clock.t.Add(d); c.clock.t.Before(end); {
		c.clock.t = c.clock.t.Add(SyncInterval)
		var results []ProbeResult
		if len(asked) > 0 && answer != nil {
			results = []ProbeResult{*answer}
		}
		asked = append(asked, c.beat("b", results...)...)
		c.beat("c")
	}
	return asked
}

func TestShortSilenceIsNoOutage(t *testing.T) {
	c := newProbeCluster(t)
	c.pass(offlineAfter+30*time.Second, nil)
	if n := c.node("a"); n.Status != StatusOnline || n.UnreachableSince == nil {
		t.Errorf("unexpected node: %+v", n)
	}
	c.wantTransitions()
	c.beat("a")
	c.wantTransitions()
	if n := c.node("a"); n.UnreachableSince != nil {
		t.Error("the node still counts as unreachable")
	}
}

func TestNodeDownAfterHoldAndFailedProbes(t *testing.T) {
	c := newProbeCluster(t)
	asked := c.pass(offlineAfter+DefaultDownHold+SyncInterval, &ProbeResult{NodeID: c.ids["a"], Error: "timeout"})
	if len(asked) < 2 || asked[0].Address != "a.example.com" || asked[0].Port != 443 {
		t.Errorf("unexpected probes: %+v", asked)
	}
	if n := c.node("a"); n.Status != StatusOffline || len(n.PeerProbes) != 1 || n.PeerProbes[0].Error != "timeout" {
		t.Errorf("unexpected node: %+v", n)
	}
	c.wantTransitions("a down")
	c.wantTransitions() // once

	// The announcement survives a restart of the panel.
	var records []NodeRecord
	c.Export(func(nodes []NodeRecord) { records = nodes })
	second := newTestHub(t, c.ca)
	second.now = c.clock.now
	if err := second.Restore(records); err != nil {
		t.Fatal(err)
	}
	if got := second.TakeTransitions(); len(got) != 0 {
		t.Errorf("announced again: %+v", got)
	}
	c.beat("a")
	c.wantTransitions("a up")
}

func TestPeersPreventFalseAlarm(t *testing.T) {
	c := newProbeCluster(t)
	c.pass(offlineAfter+DefaultDownHold+SyncInterval, &ProbeResult{NodeID: c.ids["a"], Reachable: true, RTTMs: 7})
	if n := c.node("a"); n.Status != StatusDegraded {
		t.Errorf("node reached by a peer is %s", n.Status)
	}
	c.wantTransitions("a isolated")
	c.pass(probeValid+SyncInterval, nil) // the proof becomes too old
	c.wantTransitions("a down")
}

func TestUnrequestedProbeResultIsIgnored(t *testing.T) {
	c := newProbeCluster(t)
	c.beat("b", ProbeResult{NodeID: c.ids["a"], Reachable: true})
	if n := c.node("a"); len(n.PeerProbes) != 0 {
		t.Errorf("the result was stored: %+v", n.PeerProbes)
	}
}

func TestProbePeer(t *testing.T) {
	c := newProbeCluster(t)
	peers, err := c.ProbePeer(c.ids["a"])
	if err != nil || len(peers) != 2 {
		t.Fatalf("got %v (%v)", peers, err)
	}
	if asked := c.beat("b"); len(asked) != 1 || asked[0].NodeID != c.ids["a"] {
		t.Errorf("a healthy node was not probed: %+v", asked)
	}
	if asked := c.beat("a"); len(asked) != 0 {
		t.Error("the node was asked to probe itself")
	}
	if _, err := c.ProbePeer("nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("got %v", err)
	}
	c.opts.Ports = nil
	if _, err := c.ProbePeer(c.ids["a"]); !errors.Is(err, ErrCannotProbe) {
		t.Errorf("without a port: got %v", err)
	}
}

// TestRestartIsNoOutage covers a master that was off for longer than the hold time.
func TestRestartIsNoOutage(t *testing.T) {
	c := newProbeCluster(t)
	var records []NodeRecord
	c.Export(func(nodes []NodeRecord) { records = nodes })
	second := newTestHub(t, c.ca)
	second.clock.t = c.clock.t.Add(24 * time.Hour)
	if err := second.Restore(records); err != nil {
		t.Fatal(err)
	}
	if got := second.TakeTransitions(); len(got) != 0 {
		t.Errorf("got %+v", got)
	}
	second.clock.t = second.clock.t.Add(offlineAfter + DefaultDownHold + time.Second)
	if got := second.TakeTransitions(); len(got) != 3 {
		t.Errorf("silent nodes are not reported: %+v", got)
	}
}

func TestRemoteIP(t *testing.T) {
	h := newTestHub(t, nil)
	req, _ := joinRequest(t, h.token("", "n"))
	req.RemoteIP = "198.51.100.7"
	if _, err := h.Enroll(req); err != nil {
		t.Fatal(err)
	}
	if got := h.Nodes()[0].RemoteIP; got != "198.51.100.7" {
		t.Errorf("after joining: %q", got)
	}
	// The heartbeat of a real connection corrects it.
	id, _ := h.join(h.token(h.Nodes()[0].ID, ""))
	endpoint, _ := h.startMaster(nil)
	mustSync(t, newTestAgent(t, id, t.TempDir(), &fakeXray{}, endpoint))
	if got := h.Nodes()[0].RemoteIP; got != "127.0.0.1" {
		t.Errorf("after a heartbeat: %q", got)
	}
}

func TestProbePeersConnects(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	closed, _ := strconv.Atoi(closedPort(t)[len("127.0.0.1:"):])
	got := probePeers(context.Background(), []ProbeRequest{
		{NodeID: "up", Address: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port},
		{NodeID: "down", Address: "127.0.0.1", Port: closed},
	})
	if len(got) != 2 || !got[0].Reachable || got[1].Reachable || got[1].Error == "" {
		t.Errorf("got %+v", got)
	}
}

func TestSpeedTestOnRequest(t *testing.T) {
	h := newTestHub(t, nil)
	id, _ := h.join(h.token("", "n"))
	endpoint, _ := h.startMaster(nil)
	file := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, 1<<20))
	}))
	defer file.Close()
	a := newTestAgent(t, id, t.TempDir(), &fakeXray{}, endpoint)
	a.opts.SpeedTestURL, a.nextSpeed = file.URL, time.Now().Add(time.Hour)
	h.RequestSpeedTest(id.NodeID)
	mustSync(t, a) // receives the request
	deadline := time.Now().Add(10 * time.Second)
	for len(a.speedResults) == 0 && a.speed == nil { // apply may have fetched it already
		if time.Now().After(deadline) {
			t.Fatal("the test did not run")
		}
		time.Sleep(time.Millisecond)
	}
	mustSync(t, a)
	mustSync(t, a)
	got := h.TakeSpeedSamples()
	if len(got) != 1 || got[0].NodeID != id.NodeID || got[0].DownloadMbps <= 0 {
		t.Errorf("got %+v", got)
	}
}
