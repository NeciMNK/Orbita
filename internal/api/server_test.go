package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NeciMNK/orbita/internal/ports"
	"github.com/NeciMNK/orbita/internal/protocol"
)

const unknownID = "00000000-0000-4000-8000-000000000000"

var testNow = time.Date(2030, 1, 15, 12, 0, 0, 0, time.UTC)

type fakeDNS struct {
	mu      sync.Mutex
	records []ports.ARecord
	err     error
}

func (f *fakeDNS) UpsertARecord(_ context.Context, record ports.ARecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.records = append(f.records, record)
	return nil
}

type testAPI struct {
	t       *testing.T
	handler http.Handler
	store   *MemoryStore
	dns     *fakeDNS
}

// newTestAPI serves the API without authentication, which auth_test.go covers.
func newTestAPI(t *testing.T) *testAPI {
	t.Helper()
	registry, err := protocol.NewBuiltinRegistry()
	if err != nil {
		t.Fatal(err)
	}
	store := NewMemoryStore()
	store.now = func() time.Time { return testNow }
	dns := &fakeDNS{}
	handler := NewHandler(Options{
		Registry: registry, Store: store, DNS: dns, Version: "test", disableAuth: true,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	return &testAPI{t: t, handler: handler, store: store, dns: dns}
}

func (a *testAPI) do(method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	a.handler.ServeHTTP(rec, req)
	return rec
}

// call performs a request, checks the status, and decodes the response.
func call[T any](a *testAPI, method, path, body string, wantStatus int) T {
	a.t.Helper()
	rec := a.do(method, path, body)
	if rec.Code != wantStatus {
		a.t.Fatalf("%s %s %s: got status %d, want %d: %s", method, path, body, rec.Code, wantStatus, rec.Body)
	}
	var out T
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		a.t.Fatalf("%s %s: %v: %s", method, path, err, rec.Body)
	}
	return out
}

type errorBody struct {
	Error string `json:"error"`
}

func (a *testAPI) wantError(method, path, body string, wantStatus int) {
	a.t.Helper()
	if e := call[errorBody](a, method, path, body, wantStatus); e.Error == "" {
		a.t.Errorf("%s %s: error message is empty", method, path)
	}
}

// addUser creates a user and forces the given state.
func (a *testAPI) addUser(name string, status UserStatus, expireAt *time.Time) string {
	a.t.Helper()
	u, err := a.store.CreateUser(NewUser{Username: name}, Actor{})
	if err != nil {
		a.t.Fatal(err)
	}
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	stored := a.store.find(u.ID)
	stored.Status, stored.ExpireAt = status, expireAt
	return u.ID
}

func inDays(days int) *time.Time {
	t := testNow.AddDate(0, 0, days)
	return &t
}

func TestHealth(t *testing.T) {
	got := call[map[string]string](newTestAPI(t), "GET", "/health", "", http.StatusOK)
	if got["status"] != "ok" || got["service"] != "orbita" || got["version"] != "test" {
		t.Errorf("unexpected response: %v", got)
	}
}

func TestProtocols(t *testing.T) {
	got := call[[]struct {
		ID             string         `json:"id"`
		DisplayName    string         `json:"display_name"`
		RuntimeKind    string         `json:"runtime_kind"`
		SettingsSchema map[string]any `json:"settings_schema"`
	}](newTestAPI(t), "GET", "/protocols", "", http.StatusOK)
	if len(got) != 13 {
		t.Fatalf("got %d protocols, want 13: %+v", len(got), got)
	}
	sidecars := map[string]bool{"amneziawg": true, "hysteria2": true, "mtproto": true, "tuic": true}
	for _, p := range got {
		kind := "xray_native"
		if sidecars[p.ID] {
			kind = "sidecar_process"
		}
		if p.DisplayName == "" || p.RuntimeKind != kind || p.SettingsSchema["$schema"] == nil {
			t.Errorf("incomplete protocol: %+v", p)
		}
	}
}

func TestCreateAndListUsers(t *testing.T) {
	a := newTestAPI(t)
	if body := strings.TrimSpace(a.do("GET", "/users", "").Body.String()); body != "[]" {
		t.Errorf("empty list rendered as %s", body)
	}

	alice := call[User](a, "POST", "/users",
		`{"username":"alice","expire_days":30,"traffic_limit_bytes":1024,"is_free_plan":true}`, http.StatusCreated)
	if alice.Status != StatusActive || alice.TrafficLimitBytes != 1024 || !alice.IsFreePlan ||
		alice.ExpireAt == nil || !alice.ExpireAt.Equal(*inDays(30)) {
		t.Errorf("unexpected user: %+v", alice)
	}
	if !uuidPattern.MatchString(alice.ID) || !uuidPattern.MatchString(alice.VLESSUUID) || alice.ID == alice.VLESSUUID {
		t.Errorf("bad identifiers: %+v", alice)
	}
	if token, err := base64.RawURLEncoding.DecodeString(alice.SubToken); err != nil || len(token) < 16 {
		t.Errorf("subscription token has %d bytes, want at least 16 (%v)", len(token), err)
	}

	bob := call[User](a, "POST", "/users", `{"username":"bob"}`, http.StatusCreated)
	if bob.ExpireAt != nil {
		t.Errorf("user without expire_days expires at %v", bob.ExpireAt)
	}
	list := call[[]User](a, "GET", "/users", "", http.StatusOK)
	if len(list) != 2 || list[0].Username != "bob" || list[1].Username != "alice" {
		t.Errorf("want newest first, got %+v", list)
	}
	a.wantError("POST", "/users", `{"username":"alice"}`, http.StatusConflict)
}

func TestCreateUserRejects(t *testing.T) {
	a := newTestAPI(t)
	for _, body := range []string{
		`{}`, `{"username":""}`, `{"username":" a"}`, `{"username":"a\nb"}`,
		`{"username":"` + strings.Repeat("a", maxUsernameLength+1) + `"}`,
		`{"username":"a","expire_days":-1}`, `{"username":"a","expire_days":999999}`,
		`{"username":"a","traffic_limit_bytes":-1}`, `{"username":1}`, `{"username":"a"}{}`, `{`, `[]`,
	} {
		a.wantError("POST", "/users", body, http.StatusBadRequest)
	}
	a.wantError("POST", "/users", `{"username":"`+strings.Repeat("a", maxBodyBytes)+`"}`, http.StatusRequestEntityTooLarge)

	req := httptest.NewRequest("POST", "/api/v1/users", strings.NewReader(`{"username":"a"}`))
	req.Header.Set("Content-Type", "text/plain")
	rec := httptest.NewRecorder()
	a.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Errorf("text/plain body: got status %d", rec.Code)
	}
	if n := len(a.store.ListUsers()); n != 0 {
		t.Errorf("%d users were created by rejected requests", n)
	}
}

func TestExtendUser(t *testing.T) {
	tests := []struct {
		name       string
		status     UserStatus
		expireAt   *time.Time
		days       int
		wantExpiry *time.Time
		wantStatus UserStatus
	}{
		{"active counts from expiry", StatusActive, inDays(10), 7, inDays(17), StatusActive},
		{"active shortened", StatusActive, inDays(10), -3, inDays(7), StatusActive},
		{"active shortened into the past", StatusActive, inDays(2), -5, inDays(-3), StatusExpired},
		{"expired reactivates from now", StatusExpired, inDays(-20), 7, inDays(7), StatusActive},
		{"lapsed but still marked active", StatusActive, inDays(-20), 7, inDays(7), StatusActive},
		{"expired stays expired with negative days", StatusExpired, inDays(-20), -1, inDays(-1), StatusExpired},
		{"disabled stays disabled", StatusDisabled, inDays(-1), 7, inDays(7), StatusDisabled},
		{"limited stays limited", StatusLimited, inDays(1), 7, inDays(8), StatusLimited},
		{"expiry is capped", StatusActive, &maxExpiry, 7, &maxExpiry, StatusActive},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := newTestAPI(t)
			id := a.addUser("u", tt.status, tt.expireAt)
			got := call[User](a, "POST", "/users/"+id+"/extend", fmt.Sprintf(`{"days":%d}`, tt.days), http.StatusOK)
			if got.ExpireAt == nil || !got.ExpireAt.Equal(*tt.wantExpiry) {
				t.Errorf("expire_at: got %v, want %v", got.ExpireAt, tt.wantExpiry)
			}
			if got.Status != tt.wantStatus {
				t.Errorf("status: got %s, want %s", got.Status, tt.wantStatus)
			}
		})
	}
}

func TestExtendKeepsUnlimitedUsers(t *testing.T) {
	tests := []struct {
		name       string
		status     UserStatus
		days       int
		wantStatus UserStatus
	}{
		{"active extended", StatusActive, 7, StatusActive},
		{"active shortened", StatusActive, -7, StatusActive},
		{"expired reactivates", StatusExpired, 7, StatusActive},
		{"expired stays expired with negative days", StatusExpired, -7, StatusExpired},
		{"disabled stays disabled", StatusDisabled, 7, StatusDisabled},
		{"limited stays limited", StatusLimited, 7, StatusLimited},
	}
	check := func(t *testing.T, got User, wantStatus UserStatus) {
		t.Helper()
		if got.ExpireAt != nil {
			t.Errorf("expire_at: got %v, want nil", got.ExpireAt)
		}
		if got.Status != wantStatus {
			t.Errorf("status: got %s, want %s", got.Status, wantStatus)
		}
	}
	for _, tt := range tests {
		t.Run("single/"+tt.name, func(t *testing.T) {
			a := newTestAPI(t)
			id := a.addUser("u", tt.status, nil)
			check(t, call[User](a, "POST", "/users/"+id+"/extend",
				fmt.Sprintf(`{"days":%d}`, tt.days), http.StatusOK), tt.wantStatus)
		})
		t.Run("bulk/"+tt.name, func(t *testing.T) {
			a := newTestAPI(t)
			squad, err := a.store.AddSquad(a.addUser("u", tt.status, nil))
			if err != nil {
				t.Fatal(err)
			}
			got := call[map[string]int](a, "POST", "/users/bulk-extend",
				fmt.Sprintf(`{"squad_id":%q,"days":%d}`, squad, tt.days), http.StatusOK)
			if got["updated"] != 1 {
				t.Errorf("updated: got %d, want 1", got["updated"])
			}
			check(t, a.store.ListUsers()[0], tt.wantStatus)
		})
	}
}

func TestExtendUserRejects(t *testing.T) {
	a := newTestAPI(t)
	path := "/users/" + a.addUser("u", StatusActive, nil) + "/extend"
	for _, body := range []string{`{}`, `{"days":0}`, `{"days":1.5}`, `{"days":"7"}`, `{"days":3651}`, `{"days":-3651}`} {
		a.wantError("POST", path, body, http.StatusBadRequest)
	}
	a.wantError("POST", "/users/not-a-uuid/extend", `{"days":1}`, http.StatusBadRequest)
	a.wantError("POST", "/users/"+unknownID+"/extend", `{"days":1}`, http.StatusNotFound)
}

func TestListShowsLapsedUserAsExpired(t *testing.T) {
	a := newTestAPI(t)
	a.addUser("u", StatusActive, inDays(-1))
	if got := call[[]User](a, "GET", "/users", "", http.StatusOK); got[0].Status != StatusExpired {
		t.Errorf("got status %s, want expired", got[0].Status)
	}
}

func TestBulkExtend(t *testing.T) {
	a := newTestAPI(t)
	active := a.addUser("active", StatusActive, inDays(5))
	expired := a.addUser("expired", StatusExpired, inDays(-5))
	a.addUser("outsider", StatusActive, inDays(5))
	squad, err := a.store.AddSquad(active, expired)
	if err != nil {
		t.Fatal(err)
	}

	got := call[map[string]int](a, "POST", "/users/bulk-extend",
		fmt.Sprintf(`{"squad_id":%q,"days":3}`, squad), http.StatusOK)
	if got["updated"] != 2 {
		t.Errorf("updated: got %d, want 2", got["updated"])
	}
	want := map[string]*time.Time{"active": inDays(8), "expired": inDays(3), "outsider": inDays(5)}
	for _, u := range a.store.ListUsers() {
		if !u.ExpireAt.Equal(*want[u.Username]) || u.Status != StatusActive {
			t.Errorf("%s: got %s until %v, want active until %v", u.Username, u.Status, u.ExpireAt, want[u.Username])
		}
	}
	log := a.store.AuditLog()
	if last := log[len(log)-1]; last.Action != "user.bulk_extend" || last.ResourceID != squad {
		t.Errorf("unexpected audit entry: %+v", last)
	}

	a.wantError("POST", "/users/bulk-extend", `{"days":3}`, http.StatusBadRequest)
	a.wantError("POST", "/users/bulk-extend", fmt.Sprintf(`{"squad_id":%q}`, squad), http.StatusBadRequest)
	a.wantError("POST", "/users/bulk-extend", fmt.Sprintf(`{"squad_id":%q,"days":3}`, unknownID), http.StatusNotFound)
}

func TestSubSettingsAndRoutingPresets(t *testing.T) {
	a := newTestAPI(t)
	settings := call[SubSettings](a, "GET", "/sub-settings", "", http.StatusOK)
	want := SubSettings{ProfileTitle: "Orbita VPN", UpdateIntervalHours: 1, ShuffleEnabled: true, DataVersion: 1, PerAppMode: "off", PerAppPackages: []string{}}.withAllFormats()
	if !reflect.DeepEqual(settings, want) {
		t.Errorf("got %+v, want %+v", settings, want)
	}

	if body := strings.TrimSpace(a.do("GET", "/routing-presets", "").Body.String()); body != "[]" {
		t.Errorf("empty list rendered as %s", body)
	}
	id := a.store.AddRoutingPreset(RoutingPreset{Name: "default", RegionalProfile: "none", BlockQUICUDP443: true})
	presets := call[[]RoutingPreset](a, "GET", "/routing-presets", "", http.StatusOK)
	if len(presets) != 1 || presets[0].ID != id || !presets[0].BlockQUICUDP443 || presets[0].CustomDirectDomains == nil {
		t.Errorf("unexpected presets: %+v", presets)
	}
}

func (a *testAPI) addHost(h Host) string {
	a.t.Helper()
	id, err := a.store.AddHost(h)
	if err != nil {
		a.t.Fatal(err)
	}
	return id
}

func TestSwapRelayIP(t *testing.T) {
	a := newTestAPI(t)
	id := a.addHost(Host{
		Domain: "relay.example.net", IsWhitelistRelay: true,
		DNSProvider: "fake", DNSZoneID: "zone", DNSRecordID: "record",
	})
	got := call[map[string]string](a, "POST", "/hosts/"+id+"/swap-relay-ip", `{"new_ip":"8.8.8.8"}`, http.StatusOK)
	if got["status"] != "updated" {
		t.Errorf("unexpected response: %v", got)
	}

	want := ports.ARecord{
		Provider: "fake", ZoneID: "zone", RecordID: "record", Name: "relay.example.net",
		IP: netip.MustParseAddr("8.8.8.8"), TTL: 60, Proxied: false,
	}
	if len(a.dns.records) != 1 || a.dns.records[0] != want {
		t.Errorf("DNS records: got %+v, want %+v", a.dns.records, want)
	}
	if v := a.store.SubSettings().DataVersion; v != 2 {
		t.Errorf("data_version: got %d, want 2", v)
	}
	log := a.store.AuditLog()
	if len(log) != 1 || log[0].Action != "host.swap_relay_ip" || log[0].ResourceID != id ||
		log[0].Payload["new_ip"] != "8.8.8.8" || log[0].IPAddress == "" {
		t.Errorf("unexpected audit log: %+v", log)
	}
}

func TestSwapRelayIPRejects(t *testing.T) {
	a := newTestAPI(t)
	relay := a.addHost(Host{Domain: "relay.example.net", IsWhitelistRelay: true, DNSZoneID: "zone"})
	direct := a.addHost(Host{Domain: "direct.example.net", DNSZoneID: "zone"})
	noZone := a.addHost(Host{Domain: "nozone.example.net", IsWhitelistRelay: true})
	path := func(id string) string { return "/hosts/" + id + "/swap-relay-ip" }

	for _, ip := range []string{
		"", "relay.example.net", "8.8.8.8:53", "8.8.8.0/24", "0.0.0.0", "0.1.2.3", "10.0.0.1", "172.16.0.1",
		"192.168.1.1", "100.64.0.1", "127.0.0.1", "169.254.1.1", "192.0.2.1", "198.18.0.1", "198.51.100.1",
		"203.0.113.1", "224.0.0.1", "240.0.0.1", "255.255.255.255",
		"::1", "2606:4700:4700::1111", "::ffff:8.8.8.8", // an A record needs IPv4
	} {
		a.wantError("POST", path(relay), fmt.Sprintf(`{"new_ip":%q}`, ip), http.StatusBadRequest)
	}

	const valid = `{"new_ip":"8.8.8.8"}`
	a.wantError("POST", path("nope"), valid, http.StatusBadRequest)
	a.wantError("POST", path(unknownID), valid, http.StatusNotFound)
	a.wantError("POST", path(direct), valid, http.StatusConflict)
	a.wantError("POST", path(noZone), valid, http.StatusConflict)

	a.dns.err = errors.New("secret provider detail")
	if e := call[errorBody](a, "POST", path(relay), valid, http.StatusBadGateway); strings.Contains(e.Error, "secret") {
		t.Errorf("provider error leaked: %s", e.Error)
	}

	withoutDNS := *a
	withoutDNS.handler = NewHandler(Options{Registry: protocol.NewRegistry(), Store: a.store, disableAuth: true})
	withoutDNS.wantError("POST", path(relay), valid, http.StatusServiceUnavailable)

	if len(a.dns.records) != 0 || len(a.store.AuditLog()) != 0 || a.store.SubSettings().DataVersion != 1 {
		t.Error("a rejected swap changed state")
	}
}

func TestRelayHostRequiresFQDN(t *testing.T) {
	store := NewMemoryStore()
	for _, domain := range []string{"8.8.8.8", "2001:db8::1", "localhost", ""} {
		if _, err := store.AddHost(Host{Domain: domain, IsWhitelistRelay: true}); err == nil {
			t.Errorf("relay domain %q was accepted", domain)
		}
	}
}

func TestMethodAndRouteErrors(t *testing.T) {
	a := newTestAPI(t)
	if code := a.do("DELETE", "/users", "").Code; code != http.StatusMethodNotAllowed {
		t.Errorf("DELETE /users: got %d", code)
	}
	if code := a.do("GET", "/unknown", "").Code; code != http.StatusNotFound {
		t.Errorf("GET /unknown: got %d", code)
	}
}

func TestConcurrentRequests(t *testing.T) {
	a := newTestAPI(t)
	id := a.addUser("shared", StatusActive, inDays(1))
	relay := a.addHost(Host{Domain: "relay.example.net", IsWhitelistRelay: true, DNSZoneID: "zone"})

	const workers = 16
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, r := range []struct {
				method, path, body string
				want               int
			}{
				{"POST", "/users", fmt.Sprintf(`{"username":"user-%d"}`, i), http.StatusCreated},
				{"POST", "/users/" + id + "/extend", `{"days":1}`, http.StatusOK},
				{"POST", "/hosts/" + relay + "/swap-relay-ip", `{"new_ip":"8.8.8.8"}`, http.StatusOK},
				{"GET", "/users", "", http.StatusOK},
				{"GET", "/sub-settings", "", http.StatusOK},
			} {
				if rec := a.do(r.method, r.path, r.body); rec.Code != r.want {
					t.Errorf("%s %s: got %d, want %d", r.method, r.path, rec.Code, r.want)
				}
			}
		}()
	}
	wg.Wait()

	users := a.store.ListUsers()
	if len(users) != workers+1 {
		t.Errorf("got %d users, want %d", len(users), workers+1)
	}
	if shared := users[len(users)-1]; !shared.ExpireAt.Equal(*inDays(1 + workers)) {
		t.Errorf("an extension was lost: expires at %v", shared.ExpireAt)
	}
	if v := a.store.SubSettings().DataVersion; v != 1+workers {
		t.Errorf("data_version: got %d, want %d", v, 1+workers)
	}
}
