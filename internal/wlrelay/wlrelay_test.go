package wlrelay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/pki"
	"github.com/NeciMNK/orbita/internal/ports"
	"github.com/NeciMNK/orbita/internal/protocol"
)

var errProbe = errors.New("tunnel timed out")

// fakeProber fails for the hosts in down. The other fakes are used by one goroutine only.
type fakeProber struct {
	mu   sync.Mutex
	down map[string]error
}

func (p *fakeProber) set(hostID string, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.down == nil {
		p.down = make(map[string]error)
	}
	p.down[hostID] = err
}

func (p *fakeProber) Probe(_ context.Context, host protocol.Host) (time.Duration, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return 42 * time.Millisecond, p.down[host.ID]
}

type fakePorts struct {
	relays    []Relay
	version   int64
	bumpErr   error
	sent      []ports.Notification
	notifyErr error
	egress    map[string]int64
}

func (f *fakePorts) Relays() []Relay { return f.relays }

func (f *fakePorts) BumpDataVersion(context.Context) (int64, error) {
	if f.bumpErr != nil {
		return 0, f.bumpErr
	}
	f.version++
	return f.version, nil
}

func (f *fakePorts) Notify(_ context.Context, n ports.Notification) error {
	if f.notifyErr != nil {
		return f.notifyErr
	}
	f.sent = append(f.sent, n)
	return nil
}

func (f *fakePorts) LoadScore(context.Context, string) (float64, error) { return 0, nil }

func (f *fakePorts) DailyEgressBytes(_ context.Context, nodeID string) (int64, error) {
	return f.egress[nodeID], nil
}

// harness runs a monitor with fakes and a manual clock.
type harness struct {
	*Monitor
	t        *testing.T
	fakes    *fakePorts
	master   *fakeProber
	regional *fakeProber
	clock    time.Time
}

func relay(id, pool string) Relay {
	return Relay{Host: protocol.Host{ID: id, Name: id, Domain: id + ".example.net"}, Pool: pool, NodeID: "node-" + id}
}

func newHarness(t *testing.T, withRegional bool, relays ...Relay) *harness {
	t.Helper()
	h := &harness{
		t: t, fakes: &fakePorts{relays: relays}, master: &fakeProber{}, regional: &fakeProber{},
		clock: time.Date(2030, 1, 15, 12, 0, 0, 0, time.UTC),
	}
	opts := Options{
		Source: h.fakes, Cache: h.fakes, Notifier: h.fakes, Metrics: h.fakes, Master: h.master,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if withRegional {
		opts.Regional = h.regional
	}
	m, err := NewMonitor(opts)
	if err != nil {
		t.Fatal(err)
	}
	m.now = func() time.Time { return h.clock }
	h.Monitor = m
	return h
}

func (h *harness) rounds(n int) {
	for range n {
		h.clock = h.clock.Add(DefaultInterval)
		h.RunOnce(context.Background())
	}
}

func (h *harness) health(id string, vantage Vantage) HostHealth {
	h.t.Helper()
	for _, s := range h.Snapshot() {
		if s.HostID == id && s.ProbeVantage == vantage {
			return s
		}
	}
	h.t.Fatalf("no health of %s from %s", id, vantage)
	return HostHealth{}
}

// want checks which relays are in service, the data version and the events since the
// last call.
func (h *harness) want(inService string, version int64, events ...string) {
	h.t.Helper()
	var ids, got []string
	for _, r := range h.fakes.relays {
		if h.InService(r.Host.ID) {
			ids = append(ids, r.Host.ID)
		}
	}
	for _, n := range h.fakes.sent {
		got = append(got, n.Event)
	}
	h.fakes.sent = nil
	if strings.Join(ids, " ") != inService || h.fakes.version != version || strings.Join(got, " ") != strings.Join(events, " ") {
		h.t.Fatalf("in service %v, version %d, events %v; want %q, %d, %v", ids, h.fakes.version, got, inService, version, events)
	}
}

func TestNewMonitorRequiresOptions(t *testing.T) {
	if _, err := NewMonitor(Options{}); err == nil {
		t.Error("empty options were accepted")
	}
}

func TestHysteresis(t *testing.T) {
	h := newHarness(t, false, relay("a", "p"), relay("b", "p"))
	h.rounds(1)
	h.want("a b", 0)
	if s := h.health("a", VantageMaster); !s.IsHealthy || s.LastRTTMs == nil || *s.LastRTTMs != 42 || !s.CheckedAt.Equal(h.clock) {
		t.Errorf("unexpected health: %+v", s)
	}

	// Two failures and a success start the count again.
	h.master.set("a", errProbe)
	h.rounds(2)
	h.master.set("a", nil)
	h.rounds(1)
	h.master.set("a", errProbe)
	h.rounds(2)
	h.want("a b", 0)
	h.rounds(1)
	h.want("b", 1, EventRelayDown)
	if s := h.health("a", VantageMaster); s.IsHealthy || s.ConsecutiveFailures != 3 || s.LastError != errProbe.Error() || s.InService || s.KeptByBreaker {
		t.Errorf("unexpected health: %+v", s)
	}
	h.rounds(5) // staying down is no transition
	h.want("b", 1)

	h.master.set("a", nil)
	h.rounds(1)
	h.want("b", 1) // one success is not enough
	h.master.set("a", errProbe)
	h.rounds(1)
	h.master.set("a", nil)
	h.rounds(1)
	h.want("b", 1) // nor are two that are not consecutive
	h.rounds(1)
	h.want("a b", 2, EventRelayRecovered)
	if s := h.health("a", VantageMaster); !s.IsHealthy || s.ConsecutiveSuccesses != 2 || s.LastError != "" {
		t.Errorf("unexpected health: %+v", s)
	}
}

func TestCircuitBreakerKeepsLastRelay(t *testing.T) {
	h := newHarness(t, false, relay("a", "p"), relay("b", "p"), relay("z", "other"))
	h.rounds(1)
	h.master.set("a", errProbe)
	h.rounds(3)
	h.want("b z", 1, EventRelayDown)

	// z is healthy but belongs to another pool, so it does not replace b.
	h.master.set("b", errProbe)
	h.rounds(2)
	h.want("b z", 1)
	h.rounds(1)
	if n := h.fakes.sent; len(n) != 1 || n[0].Severity != ports.SeverityCritical || !strings.Contains(n[0].Message, "b.example.net") {
		t.Errorf("unexpected notifications: %+v", n)
	}
	h.want("b z", 2, EventRelayLast)
	if s := h.health("b", VantageMaster); s.IsHealthy || !s.InService || !s.KeptByBreaker {
		t.Errorf("unexpected health: %+v", s)
	}
	h.rounds(5) // the alert is not repeated
	h.want("b z", 2)

	// Once a works again, b is no longer needed.
	h.master.set("a", nil)
	h.rounds(2)
	h.want("a z", 3, EventRelayRecovered, EventRelayDown)
}

func TestCircuitBreakerWhenAllFailTogether(t *testing.T) {
	h := newHarness(t, false, relay("a", "p"), relay("b", "p"))
	h.master.set("a", errProbe)
	h.master.set("b", errProbe)
	h.rounds(3)
	h.want("a b", 1, EventRelayLast, EventRelayLast)
}

func TestCircuitBreakerSpecialCases(t *testing.T) {
	t.Run("an unproven relay replaces nothing", func(t *testing.T) {
		h := newHarness(t, false, relay("a", "p"))
		h.master.set("a", errProbe)
		h.rounds(3)
		h.want("a", 1, EventRelayLast)
		h.fakes.relays = append(h.fakes.relays, relay("new", "p"))
		h.master.set("new", errProbe)
		h.rounds(1)
		h.want("a new", 1)
		h.master.set("new", nil)
		h.rounds(1)
		h.want("new", 2, EventRelayDown)
	})
	t.Run("deleting the last relay in service brings back the others", func(t *testing.T) {
		h := newHarness(t, false, relay("a", "p"), relay("b", "p"))
		h.master.set("a", errProbe)
		h.rounds(3)
		h.want("b", 1, EventRelayDown)
		h.fakes.relays = h.fakes.relays[:1]
		h.rounds(1)
		h.want("a", 2, EventRelayLast)
		if n := len(h.Snapshot()); n != 1 {
			t.Errorf("%d snapshots, the deleted relay is still known", n)
		}
	})
}

func TestFailedDeliveryIsRetried(t *testing.T) {
	h := newHarness(t, false, relay("a", "p"))
	h.fakes.bumpErr, h.fakes.notifyErr = errors.New("db down"), errors.New("chat down")
	h.master.set("a", errProbe)
	h.rounds(4)
	h.want("a", 0)
	h.fakes.bumpErr, h.fakes.notifyErr = nil, nil
	h.rounds(2)
	h.want("a", 1, EventRelayLast)
}

func TestVantages(t *testing.T) {
	h := newHarness(t, true, relay("a", "p"), relay("b", "p"))
	h.rounds(1)

	// The master cannot reach a, but users can.
	h.master.set("a", errProbe)
	h.rounds(3)
	h.want("a b", 0)
	if h.health("a", VantageMaster).IsHealthy || !h.health("a", VantageRegional).IsHealthy {
		t.Error("the vantages are not kept apart")
	}
	// The other way round, b is blocked for users.
	h.regional.set("b", errProbe)
	h.rounds(3)
	h.want("a", 1, EventRelayDown)
	if !h.health("b", VantageMaster).IsHealthy {
		t.Error("a regional failure changed the health seen by the master")
	}

	// A dead worker is no evidence. Its results expire, and then the master decides.
	h.regional.set("a", fmt.Errorf("dial: %w", ErrVantageUnavailable))
	h.regional.set("b", ErrVantageUnavailable)
	h.rounds(staleRounds)
	h.want("a", 1)
	if s := h.health("a", VantageRegional); s.ConsecutiveFailures != 0 {
		t.Errorf("an unavailable vantage was counted as failure: %+v", s)
	}
	h.rounds(1)
	if h.InService("a") || !h.InService("b") {
		t.Error("the master does not decide after the regional results expired")
	}
}

func TestShutdownIsNoFailure(t *testing.T) {
	h := newHarness(t, false, relay("a", "p"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h.master.set("a", context.Canceled)
	for range 5 {
		h.RunOnce(ctx)
	}
	if len(h.Snapshot()) != 0 {
		t.Error("probes cut off by the shutdown were counted")
	}
	h.Run(ctx) // must return
}

// TestRelayFailureKeepsNodeStatus uses a real hub with an online exit node.
func TestRelayFailureKeepsNodeStatus(t *testing.T) {
	ca, err := pki.LoadOrCreateCA(filepath.Join(t.TempDir(), "pki"), "test")
	if err != nil {
		t.Fatal(err)
	}
	registry, err := protocol.NewBuiltinRegistry()
	if err != nil {
		t.Fatal(err)
	}
	hub, err := nodecontrol.NewHub(nodecontrol.HubOptions{CA: ca, Drivers: registry})
	if err != nil {
		t.Fatal(err)
	}
	exit, err := hub.RegisterNode(nodecontrol.NodeSpec{Name: "exit"})
	if err != nil {
		t.Fatal(err)
	}
	key, _, err := pki.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	cert, err := ca.SignNode(pki.NodeIdentity{ID: exit.ID, Name: "exit", Role: string(nodecontrol.RoleDirect)}, &key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Sync(cert, nodecontrol.HeartbeatReport{XrayRunning: true}); err != nil {
		t.Fatal(err)
	}
	before := hub.Nodes()
	if before[0].Status != nodecontrol.StatusOnline {
		t.Fatalf("the exit node is %s", before[0].Status)
	}

	r := relay("a", "p")
	r.Host.Inbound.NodeID = exit.ID
	h := newHarness(t, true, r)
	h.master.set("a", errProbe)
	h.regional.set("a", errProbe)
	h.rounds(4)
	if h.health("a", VantageMaster).IsHealthy {
		t.Fatal("the relay is still healthy")
	}
	if after := hub.Nodes(); !reflect.DeepEqual(before, after) {
		t.Errorf("the node changed from %+v to %+v", before, after)
	}
}

func TestDailyEgressAlert(t *testing.T) {
	a, b, unlimited := relay("a", "p"), relay("b", "p"), relay("c", "p")
	b.NodeID = a.NodeID // two hosts on one node
	a.DailyEgressAlertGB, b.DailyEgressAlertGB = 100, 100
	h := newHarness(t, false, a, b, unlimited)
	h.fakes.egress = map[string]int64{a.NodeID: 100*bytesPerGB - 1, unlimited.NodeID: 1 << 60}
	h.rounds(1)
	h.want("a b c", 0)

	h.fakes.egress[a.NodeID]++
	h.fakes.notifyErr = errors.New("chat down")
	h.rounds(1)
	h.want("a b c", 0)
	h.fakes.notifyErr = nil
	h.rounds(3)
	h.want("a b c", 0, EventEgressHigh) // once, and without touching subscriptions

	h.clock = h.clock.Add(24 * time.Hour)
	h.rounds(2)
	h.want("a b c", 0, EventEgressHigh)
}

func TestConcurrentReads(t *testing.T) {
	h := newHarness(t, true, relay("a", "p"), relay("b", "p"))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 200 {
			h.InService("a")
			h.Snapshot()
		}
	}()
	h.master.set("a", errProbe)
	h.rounds(50)
	<-done
}

const (
	testZone   = "0123456789abcdef0123456789abcdef"
	testRecord = "fedcba9876543210fedcba9876543210"
	testToken  = "secret-token"
)

func validRecord() ports.ARecord {
	return ports.ARecord{
		Provider: "cloudflare", ZoneID: testZone, Name: "relay.example.net",
		IP: netip.MustParseAddr("8.8.8.8"), TTL: 60,
	}
}

// fakeCloudflare is an API server with the given records. It logs the requests.
type fakeCloudflare struct {
	records  []cloudflareRecord
	override func(*cloudflareRecord) // changes the record in the answer to a write
	requests []string
	written  map[string]any
}

func (f *fakeCloudflare) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	reply := func(status int, success bool, result any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": success, "result": result, "errors": []map[string]any{{"code": 1000, "message": "test"}},
		})
	}
	collection := "/zones/" + testZone + "/dns_records"
	id := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, collection), "/")
	switch {
	case r.Header.Get("Authorization") != "Bearer "+testToken:
		reply(http.StatusForbidden, false, nil)
	case !strings.HasPrefix(r.URL.Path, collection):
		reply(http.StatusNotFound, false, nil)
	case r.Method == http.MethodGet && id == "":
		if q := r.URL.Query(); q.Get("type") != "A" || q.Get("name") != "relay.example.net" {
			reply(http.StatusBadRequest, false, nil)
			return
		}
		reply(http.StatusOK, true, f.records)
	case r.Method == http.MethodGet:
		for _, record := range f.records {
			if record.ID == id {
				reply(http.StatusOK, true, record)
				return
			}
		}
		reply(http.StatusNotFound, false, nil)
	default:
		body, _ := io.ReadAll(r.Body)
		var saved cloudflareRecord
		_ = json.Unmarshal(body, &f.written)
		_ = json.Unmarshal(body, &saved)
		if f.override != nil {
			f.override(&saved)
		}
		reply(http.StatusOK, true, saved)
	}
}

func newCloudflareTest(t *testing.T, handler http.Handler) *Cloudflare {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	c, err := NewCloudflare(testToken, nil)
	if err != nil {
		t.Fatal(err)
	}
	c.baseURL = server.URL
	return c
}

func TestCloudflareUpsert(t *testing.T) {
	existing := cloudflareRecord{ID: testRecord, Type: "A", Name: "relay.example.net", Content: "9.9.9.9", TTL: 1, Proxied: true}
	path := "/zones/" + testZone + "/dns_records"
	tests := []struct {
		name     string
		records  []cloudflareRecord
		recordID string
		want     string
	}{
		{"create", nil, "", "GET " + path + ", POST " + path},
		{"update by name", []cloudflareRecord{existing}, "", "GET " + path + ", PATCH " + path + "/" + testRecord},
		{"update by ID", []cloudflareRecord{existing}, testRecord, "GET " + path + "/" + testRecord + ", PATCH " + path + "/" + testRecord},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := &fakeCloudflare{records: tt.records}
			record := validRecord()
			record.RecordID = tt.recordID
			if err := newCloudflareTest(t, api).UpsertARecord(context.Background(), record); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(api.requests, ", "); got != tt.want {
				t.Errorf("requests: got %s, want %s", got, tt.want)
			}
			want := map[string]any{"type": "A", "name": "relay.example.net", "content": "8.8.8.8", "ttl": 60.0, "proxied": false}
			if !reflect.DeepEqual(api.written, want) {
				t.Errorf("body: got %v, want %v", api.written, want)
			}
		})
	}
}

func TestCloudflareRejectsInput(t *testing.T) {
	tests := map[string]func(*ports.ARecord){
		"proxied":        func(r *ports.ARecord) { r.Proxied = true },
		"other TTL":      func(r *ports.ARecord) { r.TTL = 300 },
		"no TTL":         func(r *ports.ARecord) { r.TTL = 0 },
		"other provider": func(r *ports.ARecord) { r.Provider = "other" },
		"zone ID":        func(r *ports.ARecord) { r.ZoneID = "../accounts" },
		"record ID":      func(r *ports.ARecord) { r.RecordID = "a/b" },
		"name":           func(r *ports.ARecord) { r.Name = "8.8.8.8" },
		"no IP":          func(r *ports.ARecord) { r.IP = netip.Addr{} },
	}
	for _, ip := range []string{
		"10.0.0.1", "172.16.0.1", "192.168.1.1", "127.0.0.1", "169.254.169.254", "224.0.0.1", "0.0.0.0", "100.64.0.1",
		"192.0.2.1", "255.255.255.255", "::1", "fe80::1", "2606:4700:4700::1111", "::ffff:8.8.8.8",
	} {
		tests[ip] = func(r *ports.ARecord) { r.IP = netip.MustParseAddr(ip) }
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			api := &fakeCloudflare{}
			record := validRecord()
			change(&record)
			if err := newCloudflareTest(t, api).UpsertARecord(context.Background(), record); err == nil {
				t.Error("the record was accepted")
			}
			if len(api.requests) != 0 {
				t.Errorf("requests were sent: %v", api.requests)
			}
		})
	}
}

func TestCloudflareRejectsAnswers(t *testing.T) {
	record := cloudflareRecord{ID: testRecord, Type: "A", Name: "relay.example.net"}
	other := record
	other.Name = "panel.example.net"
	second := record
	second.ID = testZone
	byID := validRecord()
	byID.RecordID = testRecord
	status := func(code int, body string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(code)
			_, _ = io.WriteString(w, body)
		})
	}
	tests := []struct {
		name    string
		handler http.Handler
		record  ports.ARecord
	}{
		{"saved as proxied", &fakeCloudflare{override: func(r *cloudflareRecord) { r.Proxied = true }}, validRecord()},
		{"saved with other TTL", &fakeCloudflare{override: func(r *cloudflareRecord) { r.TTL = 1 }}, validRecord()},
		{"ambiguous name", &fakeCloudflare{records: []cloudflareRecord{record, second}}, validRecord()},
		{"ID of another name", &fakeCloudflare{records: []cloudflareRecord{other}}, byID},
		{"unknown ID", &fakeCloudflare{}, byID},
		{"HTML", status(http.StatusBadGateway, "<html>"), validRecord()},
		{"failure with status 200", status(http.StatusOK, `{"success":false,"errors":[]}`), validRecord()},
		{"redirect", status(http.StatusFound, `{"success":true,"result":[]}`), validRecord()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := newCloudflareTest(t, tt.handler).UpsertARecord(context.Background(), tt.record)
			if err == nil {
				t.Fatal("no error")
			}
			if strings.Contains(err.Error(), testToken) {
				t.Errorf("the error contains the token: %v", err)
			}
			if api, ok := tt.handler.(*fakeCloudflare); ok && api.override == nil && api.written != nil {
				t.Error("a record was written")
			}
		})
	}
	if _, err := NewCloudflare("a\nb", nil); err == nil {
		t.Error("a token with a line break was accepted")
	}
}
