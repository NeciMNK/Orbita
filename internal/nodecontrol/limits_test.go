package nodecontrol

import (
	"bytes"
	"errors"
	"net/netip"
	"reflect"
	"testing"

	"github.com/NeciMNK/orbita/internal/shaper"
)

func TestDesiredStateCarriesUserLimits(t *testing.T) {
	h := newTestHub(t, nil)
	id, cert := h.join(h.token("", "nl-1"))
	if err := h.SetInbounds(id.NodeID, []NodeInbound{trojanInbound("a", 443, "u1")}); err != nil {
		t.Fatal(err)
	}
	before := h.sync(cert, HeartbeatReport{})
	limits := []shaper.UserLimit{{UserID: "u1", UploadBps: 50_000_000, DownloadBps: 50_000_000}}
	for range 2 { // the second time nothing changes
		if err := h.SetUserLimits(id.NodeID, limits); err != nil {
			t.Fatal(err)
		}
	}
	state := h.sync(cert, HeartbeatReport{AppliedConfigVersion: before.ConfigVersion})
	if state.ConfigVersion != before.ConfigVersion+1 || !reflect.DeepEqual(state.UserLimits, limits) {
		t.Errorf("unexpected state: %+v", state)
	}
	// Equal bytes: the agent then leaves Xray, and all connections, alone.
	if !bytes.Equal(state.XrayConfig, before.XrayConfig) {
		t.Error("a limit changed the Xray config")
	}

	next := h.restart()
	if err := next.SetUserLimits(id.NodeID, limits); err != nil {
		t.Fatal(err)
	}
	if got := next.sync(cert, HeartbeatReport{}); got.ConfigVersion != state.ConfigVersion || !reflect.DeepEqual(got.UserLimits, limits) {
		t.Errorf("unexpected state after a restart: %+v", got)
	}
	if err := h.SetUserLimits("x", nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("got %v", err)
	}
}

func TestParseOnline(t *testing.T) {
	got, err := parseOnline([]byte(`{"users":[
		{"email":"u1","ips":[{"ip":"192.0.2.1","last_seen":"1"},{"ip":"[2001:db8::1]"},{"ip":"@socket"}]},
		{"email":"u2","ips":[]}]}`))
	want := map[string][]netip.Addr{"u1": {netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("2001:db8::1")}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, %v", got, err)
	}
	if got, err := parseOnline([]byte(`{}`)); err != nil || len(got) != 0 {
		t.Errorf("nobody online: %v, %v", got, err)
	}
	if _, err := parseOnline([]byte(`failed`)); err == nil {
		t.Error("accepted text")
	}
}
