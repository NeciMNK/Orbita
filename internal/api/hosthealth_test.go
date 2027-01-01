package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/protocol"
	"github.com/NeciMNK/orbita/internal/wlrelay"
)

// domainProber fails for one domain.
type domainProber string

func (p domainProber) Probe(_ context.Context, host protocol.Host) (time.Duration, error) {
	if host.Domain == string(p) {
		return 0, errors.New("tunnel timed out")
	}
	return time.Millisecond, nil
}

// TestHostHealth covers the path from a failed probe to the API and the subscriptions.
func TestHostHealth(t *testing.T) {
	a := newTestAPI(t)
	if body := strings.TrimSpace(a.do("GET", "/hosts/health", "").Body.String()); body != "[]" {
		t.Errorf("empty list rendered as %s", body)
	}
	registry, err := protocol.NewBuiltinRegistry()
	if err != nil {
		t.Fatal(err)
	}
	hub := newTestHub(t, registry)
	node, err := hub.RegisterNode(nodecontrol.NodeSpec{Name: "relay", Role: nodecontrol.RoleWLRelay, DailyEgressAlertGB: 7})
	if err != nil {
		t.Fatal(err)
	}
	relays := NewRelaySource(a.store, hub)
	monitor, err := wlrelay.NewMonitor(wlrelay.Options{
		Source: relays, Cache: a.store, Master: domainProber("bad.example.net"),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	a.handler = NewHandler(Options{Registry: registry, Store: a.store, Nodes: hub, Health: monitor, disableAuth: true})
	create := func(fields map[string]any) hostInfo {
		return call[hostInfo](a, "POST", "/hosts", hostBody(t, fields), http.StatusCreated)
	}
	relay := func(domain string, enabled bool) hostInfo {
		return create(map[string]any{
			"name": domain, "domain": domain, "is_whitelist_relay": true, "relay_node_id": node.ID, "enabled": enabled,
		})
	}
	create(nil) // a direct host, which is not probed
	good, bad := relay("good.example.net", true), relay("bad.example.net", true)
	relay("disabled.example.net", false)
	if list := relays.Relays(); len(list) != 2 || list[0].NodeID != node.ID || list[0].DailyEgressAlertGB != 7 {
		t.Fatalf("unexpected relays: %+v", list)
	}

	version := a.version()
	for range wlrelay.FailureThreshold {
		monitor.RunOnce(context.Background())
	}
	if a.version() != version+1 {
		t.Errorf("data_version rose by %d, want 1", a.version()-version)
	}
	health := call[[]wlrelay.HostHealth](a, "GET", "/hosts/health", "", http.StatusOK)
	if len(health) != 2 {
		t.Fatalf("unexpected health: %+v", health)
	}
	for _, h := range health {
		healthy := h.HostID == good.ID
		if h.ProbeVantage != wlrelay.VantageMaster || h.IsHealthy != healthy || h.InService != healthy ||
			(!healthy && (h.HostID != bad.ID || h.LastError == "" || h.LastRTTMs != nil)) {
			t.Errorf("unexpected health: %+v", h)
		}
	}

	var domains []string
	user := a.addUser("alice", StatusActive, nil)
	for _, h := range NewSubscriptionSource(a.store, hub, nil).WithHealth(monitor).Catalog(user).Hosts {
		domains = append(domains, h.Domain)
	}
	if !slices.Equal(domains, []string{"nl.example.net", "good.example.net"}) {
		t.Errorf("unexpected hosts in the catalog: %v", domains)
	}
	if n := hub.Nodes()[0]; n.Status != node.Status {
		t.Errorf("the node status changed to %s", n.Status)
	}
}

func TestHostHealthIsGuarded(t *testing.T) {
	a := newAuthAPI(t)
	(&client{authAPI: a, ip: "192.0.2.9"}).want("GET", "/hosts/health", "", http.StatusUnauthorized)
	a.login("viewer").want("GET", "/hosts/health", "", http.StatusOK)
}

func TestStandbyDomains(t *testing.T) {
	a := newTestAPI(t)
	body := func(relay bool, domains ...string) string {
		fields := map[string]any{"domain": "relay.example.net", "standby_domains": domains}
		if relay {
			fields["is_whitelist_relay"], fields["relay_node_id"] = true, unknownID
		}
		return hostBody(t, fields)
	}
	tooMany := make([]string, maxStandbyDomains+1)
	for i := range tooMany {
		tooMany[i] = strings.Repeat("a", i+1) + ".example.net"
	}
	for _, bad := range []string{
		body(false, "b.example.net"), body(true, "8.8.8.8"), body(true, "*.example.net"), body(true, ""),
		body(true, "Relay.example.net"), body(true, "b.example.net", "B.example.net"), body(true, tooMany...),
	} {
		a.wantError("POST", "/hosts", bad, http.StatusBadRequest)
	}
	call[hostInfo](a, "POST", "/hosts", body(true, "B.example.net", "c.example.org"), http.StatusCreated)
	call[hostInfo](a, "POST", "/hosts", body(false), http.StatusCreated)
	hosts := call[[]hostInfo](a, "GET", "/hosts", "", http.StatusOK)
	if !slices.Equal(hosts[0].StandbyDomains, []string{"b.example.net", "c.example.org"}) || hosts[1].StandbyDomains == nil {
		t.Errorf("unexpected standby domains: %+v", hosts)
	}
}
