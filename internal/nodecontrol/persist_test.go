package nodecontrol

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

// restart returns a new hub with the exported nodes of h, after a trip through JSON.
func (h *testHub) restart() *testHub {
	h.t.Helper()
	var data []byte
	h.Export(func(nodes []NodeRecord) {
		var err error
		if data, err = json.MarshalIndent(nodes, "", "  "); err != nil { // formatting must not matter
			h.t.Fatal(err)
		}
	})
	var nodes []NodeRecord
	if err := json.Unmarshal(data, &nodes); err != nil {
		h.t.Fatal(err)
	}
	next := newTestHub(h.t, h.ca)
	next.clock.t = h.clock.t
	if err := next.Restore(nodes); err != nil {
		h.t.Fatal(err)
	}
	return next
}

func TestNodesSurviveRestart(t *testing.T) {
	h := newTestHub(t, nil)
	if _, err := h.RegisterNode(NodeSpec{Name: "planned", Address: "192.0.2.7", DailyEgressAlertGB: 5}); err != nil {
		t.Fatal(err)
	}
	id, cert := h.join(h.token("", "nl-1"))
	if err := h.SetInbounds(id.NodeID, []NodeInbound{trojanInbound("a", 443, "u1")}); err != nil {
		t.Fatal(err)
	}
	overlay := Overlay{Rules: []json.RawMessage{json.RawMessage(`{"type":"field","outboundTag":"direct"}`)}}
	if err := h.SetOverlay(id.NodeID, overlay); err != nil {
		t.Fatal(err)
	}
	version := h.sync(cert, HeartbeatReport{XrayRunning: true}).ConfigVersion
	report := TrafficReport{NodeID: id.NodeID, BootID: "b1", ReportSeq: 4, Users: []UserTraffic{{User: "u1", UplinkBytes: 3, DownlinkBytes: 4}}}
	if _, err := h.RecordTraffic(cert, report); err != nil {
		t.Fatal(err)
	}

	next := h.restart()
	if got, want := next.Nodes(), h.Nodes(); !jsonEqual(t, got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	// The same routing must not raise the version, which would restart Xray.
	if err := next.SetOverlay(id.NodeID, overlay); err != nil {
		t.Fatal(err)
	}
	if state := next.sync(cert, HeartbeatReport{AppliedConfigVersion: version}); state.ConfigVersion != version || state.XrayConfig != nil {
		t.Errorf("the restart changed the config: %+v", state)
	}
	if ack, err := next.RecordTraffic(cert, report); err != nil || !ack.Duplicate || len(next.traffic) != 0 {
		t.Errorf("a repeated report was counted: %+v (%v)", ack, err)
	}

	// Routing that has been removed since must also leave the restored config.
	next = h.restart()
	if err := next.SetOverlay(id.NodeID, Overlay{}); err != nil {
		t.Fatal(err)
	}
	if state := next.sync(cert, HeartbeatReport{AppliedConfigVersion: version}); state.ConfigVersion != version+1 ||
		!strings.Contains(string(state.XrayConfig), "password-u1") {
		t.Errorf("unexpected config: %+v", state)
	}
}

func jsonEqual(t *testing.T, a, b any) bool {
	t.Helper()
	x, errX := json.Marshal(a)
	y, errY := json.Marshal(b)
	if errX != nil || errY != nil {
		t.Fatal(errX, errY)
	}
	return string(x) == string(y)
}

func TestRevokedCertificateStaysRevoked(t *testing.T) {
	h := newTestHub(t, nil)
	id, old := h.join(h.token("", "nl-1"))
	h.nodes[id.NodeID].certIssued = old.NotBefore.Add(time.Hour) // as if it had joined again
	if _, err := h.restart().Sync(old, HeartbeatReport{}); !errors.Is(err, ErrIdentityRejected) {
		t.Errorf("got %v", err)
	}
}

func TestRestoreRejects(t *testing.T) {
	node := func(id, name string) NodeRecord { return NodeRecord{ID: id, Spec: NodeSpec{Name: name}} }
	for name, nodes := range map[string][]NodeRecord{
		"empty ID": {node("", "a")}, "duplicate ID": {node("1", "a"), node("1", "b")},
		"duplicate name": {node("1", "a"), node("2", "a")}, "invalid name": {node("1", " ")},
		"negative version": {{ID: "1", Spec: NodeSpec{Name: "a"}, ConfigVersion: -1}},
	} {
		if err := newTestHub(t, nil).Restore(nodes); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestChangedIsReported(t *testing.T) {
	h := newTestHub(t, nil)
	count := 0
	h.opts.Changed = func() { count++ }
	expect := func(what string, want bool, action func()) {
		t.Helper()
		before := count
		if action(); (count > before) != want {
			t.Errorf("%s: reported %t, want %t", what, count > before, want)
		}
	}
	var id Identity
	expect("join", true, func() { id, _ = h.join(h.token("", "nl-1")) })
	expect("overlay", true, func() {
		_ = h.SetOverlay(id.NodeID, Overlay{Outbounds: []json.RawMessage{json.RawMessage(`{"tag":"x"}`)}})
	})
	expect("same overlay", false, func() {
		_ = h.SetOverlay(id.NodeID, Overlay{Outbounds: []json.RawMessage{json.RawMessage(`{"tag":"x"}`)}})
	})
	expect("register", true, func() { _, _ = h.RegisterNode(NodeSpec{Name: "x"}) })
}

func TestDescribe(t *testing.T) {
	h := newTestHub(t, nil)
	id, cert := h.join(h.token("", "nl-1"))
	got, err := h.Describe(id.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Node.Name != "nl-1" || got.Identity.CommonName != cert.Subject.CommonName || !got.Identity.CertIssuedAt.Equal(cert.NotBefore) ||
		len(got.Identity.CASHA256) != 64 || got.Config.Version != 1 || len(got.Config.SHA256) != 64 ||
		!reflect.DeepEqual(got.MasterEndpoints, []string{"127.0.0.1:1"}) {
		t.Errorf("unexpected description: %+v", got)
	}
	if _, err := h.Describe("x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("got %v", err)
	}
}
