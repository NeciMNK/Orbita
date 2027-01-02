package api

import (
	"bytes"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/pki"
	"github.com/NeciMNK/orbita/internal/protocol"
	"github.com/NeciMNK/orbita/internal/routingpreset"
	"github.com/NeciMNK/orbita/internal/subserver"
)

const validSettings = `{"profile_title":"My VPN","announce_text":"Hi\nthere","support_url":"https://help.example.com",
	"web_page_url":"","update_interval_hours":6,"shuffle_enabled":false,"data_version":999}`

func (a *testAPI) version() int64 { return a.store.SubSettings().DataVersion }

func TestUpdateSubSettings(t *testing.T) {
	a := newTestAPI(t)
	got := call[SubSettings](a, "PUT", "/sub-settings", validSettings, http.StatusOK)
	want := SubSettings{
		ProfileTitle: "My VPN", AnnounceText: "Hi\nthere", SupportURL: "https://help.example.com",
		UpdateIntervalHours: 6, DataVersion: 2, PerAppMode: "off", PerAppPackages: []string{}, // counted up, not taken from the request
	}.withAllFormats()
	if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(a.store.SubSettings(), want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if log := a.store.AuditLog(); len(log) != 1 || log[0].Action != "sub_settings.update" {
		t.Errorf("unexpected audit log: %+v", log)
	}

	for old, bad := range map[string]string{
		`"My VPN"`: `""`, `"Hi\nthere"`: `"a\u0000b"`, `"update_interval_hours":6`: `"update_interval_hours":0`,
		`,"shuffle_enabled":false`: ``, `"web_page_url":""`: `"web_page_url":"javascript:alert(1)"`,
		`https://help.example.com`: `http://help.example.com`, `"https://help.example.com"`: `"https://a.example/\r\nX: y"`,
		`https://help`: `https://user:pass@help`,
	} {
		body := strings.Replace(validSettings, old, bad, 1)
		if body == validSettings {
			t.Fatalf("%s does not occur", old)
		}
		a.wantError("PUT", "/sub-settings", body, http.StatusBadRequest)
	}
	if a.version() != 2 {
		t.Error("a rejected update changed the version")
	}
}

func TestRoutingPresetCRUD(t *testing.T) {
	a := newTestAPI(t)
	created := call[RoutingPreset](a, "POST", "/routing-presets",
		`{"name":"Main","custom_direct_domains":["Example.com",".example.com"],"bittorrent_direct":false}`, http.StatusCreated)
	if !uuidPattern.MatchString(created.ID) || !created.BlockQUICUDP443 || !created.DirectLocalDefault ||
		created.BittorrentDirect || created.RegionalProfile != "none" || !slices.Equal(created.CustomDirectDomains, []string{"example.com"}) {
		t.Errorf("unexpected preset: %+v", created)
	}
	a.wantError("POST", "/routing-presets", `{"name":"Main"}`, http.StatusConflict)
	other := call[RoutingPreset](a, "POST", "/routing-presets", `{"name":"Other"}`, http.StatusCreated)

	path := "/routing-presets/" + created.ID
	updated := call[RoutingPreset](a, "PUT", path, `{"id":"ignored","name":"Main","block_quic_udp443":false}`, http.StatusOK)
	if updated.ID != created.ID || updated.BlockQUICUDP443 || updated.CustomDirectDomains == nil {
		t.Errorf("unexpected preset: %+v", updated)
	}
	a.wantError("PUT", path, `{"name":"Other"}`, http.StatusConflict)
	a.wantError("PUT", "/routing-presets/"+unknownID, `{"name":"X"}`, http.StatusNotFound)

	squad := call[squadInfo](a, "POST", "/squads", fmt.Sprintf(`{"name":"s","routing_preset_id":%q}`, created.ID), http.StatusCreated)
	if squad.RoutingPresetID == nil || *squad.RoutingPresetID != created.ID {
		t.Errorf("unexpected squad: %+v", squad)
	}
	call[any](a, "DELETE", path, "", http.StatusOK)
	a.wantError("DELETE", path, "", http.StatusNotFound)
	if squads := call[[]squadInfo](a, "GET", "/squads", "", http.StatusOK); squads[0].RoutingPresetID != nil {
		t.Error("the squad still refers to the deleted preset")
	}
	if list := a.store.RoutingPresets(); len(list) != 1 || list[0].ID != other.ID {
		t.Errorf("unexpected presets: %+v", list)
	}
	if a.version() != 6 { // two creations, update, squad, deletion
		t.Errorf("data_version is %d, want 6", a.version())
	}
}

func TestRoutingPresetRejects(t *testing.T) {
	a := newTestAPI(t)
	for _, body := range []string{
		`{}`, `{"name":" x"}`, `{"name":"x","regional_profile":"Bad Name"}`, `{"name":"x","regional_profile":"unknown"}`,
		`{"name":"x","custom_direct_domains":["regexp:.*"]}`, `{"name":"x","custom_direct_domains":["ext:file:tag"]}`,
		`{"name":"x","custom_direct_domains":["a.com\nrules:"]}`, `{"name":"x","custom_direct_domains":["a\".com"]}`,
		`{"name":"x","custom_direct_domains":["1.2.3.4"]}`,
	} {
		a.wantError("POST", "/routing-presets", body, http.StatusBadRequest)
	}
	if a.version() != 1 || len(a.store.RoutingPresets()) != 0 {
		t.Error("a rejected preset changed state")
	}
}

func TestSquads(t *testing.T) {
	a := newTestAPI(t)
	if body := strings.TrimSpace(a.do("GET", "/squads", "").Body.String()); body != "[]" {
		t.Errorf("empty list rendered as %s", body)
	}
	user := a.addUser("u", StatusActive, inDays(1))
	squad := call[squadInfo](a, "POST", "/squads",
		fmt.Sprintf(`{"name":"Team","is_default_free":true,"user_ids":[%q]}`, user), http.StatusCreated)
	if squad.MemberCount != 1 || !squad.IsDefaultFree || squad.RoutingPresetID != nil {
		t.Errorf("unexpected squad: %+v", squad)
	}
	got := call[map[string]int](a, "POST", "/users/bulk-extend", fmt.Sprintf(`{"squad_id":%q,"days":3}`, squad.ID), http.StatusOK)
	if got["updated"] != 1 {
		t.Errorf("the squad has no members: %v", got)
	}
	a.wantError("POST", "/squads", `{"name":"Team"}`, http.StatusConflict)
	for _, body := range []string{
		`{}`, `{"name":"x","routing_preset_id":"nope"}`, fmt.Sprintf(`{"name":"x","routing_preset_id":%q}`, unknownID),
		fmt.Sprintf(`{"name":"x","user_ids":[%q]}`, unknownID),
	} {
		a.wantError("POST", "/squads", body, http.StatusBadRequest)
	}
}

// testInbound returns a valid VLESS inbound document and its private key.
func testInbound(t *testing.T) (document, privateKey string) {
	t.Helper()
	key, err := ecdh.X25519().NewPrivateKey(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding
	privateKey = enc.EncodeToString(key.Bytes())
	return fmt.Sprintf(`{"tag":"in","protocol":"vless","listen_port":443,"network":"tcp","security":"reality",
		"reality_target":"www.example.com:443","reality_private_key":%q,"reality_public_key":%q,
		"reality_short_ids":["0123abcd"],"sni_pool":["www.example.com"]}`,
		privateKey, enc.EncodeToString(key.PublicKey().Bytes())), privateKey
}

// hostBody builds a request; fields override the defaults, and nil removes one.
func hostBody(t *testing.T, fields map[string]any) string {
	t.Helper()
	inbound, _ := testInbound(t)
	body := map[string]any{"name": "NL 1", "domain": "nl.example.net", "port": 443, "inbound": json.RawMessage(inbound)}
	for k, v := range fields {
		body[k] = v
		if v == nil {
			delete(body, k)
		}
	}
	out, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestHostCRUD(t *testing.T) {
	a := newTestAPI(t)
	if body := strings.TrimSpace(a.do("GET", "/hosts", "").Body.String()); body != "[]" {
		t.Errorf("empty list rendered as %s", body)
	}
	direct := call[hostInfo](a, "POST", "/hosts", hostBody(t, nil), http.StatusCreated)
	if direct.Weight != 100 || !direct.Enabled || direct.DecoyHostID != nil || direct.Inbound.Protocol != "vless" {
		t.Errorf("unexpected host: %+v", direct)
	}
	relay := call[hostInfo](a, "POST", "/hosts", hostBody(t, map[string]any{
		"name": "Relay", "domain": "Relay.example.net", "weight": 5, "is_whitelist_relay": true,
		"relay_node_id": unknownID, "decoy_host_id": direct.ID, "dns_zone_id": "zone",
	}), http.StatusCreated)
	if !relay.IsWhitelistRelay || relay.Domain != "relay.example.net" || relay.Weight != 5 || *relay.DecoyHostID != direct.ID {
		t.Errorf("unexpected relay: %+v", relay)
	}
	if a.version() != 3 {
		t.Errorf("data_version is %d, want 3", a.version())
	}

	_, private := testInbound(t)
	if body := a.do("GET", "/hosts", "").Body.String(); strings.Contains(body, private) || strings.Contains(body, "private") {
		t.Errorf("the host list contains the private key: %s", body)
	}
	if text := fmt.Sprintf("%+v", a.store.AuditLog()); strings.Contains(text, private) {
		t.Error("the audit log contains the private key")
	}

	call[any](a, "DELETE", "/hosts/"+direct.ID, "", http.StatusOK)
	a.wantError("DELETE", "/hosts/"+direct.ID, "", http.StatusNotFound)
	hosts := call[[]hostInfo](a, "GET", "/hosts", "", http.StatusOK)
	if len(hosts) != 1 || hosts[0].ID != relay.ID || hosts[0].DecoyHostID != nil {
		t.Errorf("unexpected hosts: %+v", hosts)
	}
}

// TestCreateIPv6Host checks that both notations of an address are stored in the same bare form.
func TestCreateIPv6Host(t *testing.T) {
	a := newTestAPI(t)
	for _, domain := range []string{"2001:db8::1", "[2001:DB8:0::1]"} {
		host := call[hostInfo](a, "POST", "/hosts", hostBody(t, map[string]any{"domain": domain}), http.StatusCreated)
		if host.Domain != "2001:db8::1" {
			t.Errorf("%s was stored as %s", domain, host.Domain)
		}
	}
	for _, domain := range []string{"[2001:db8::1", "2001:db8::1]", "[2001:db8::1]:443", "[192.0.2.1]", "[nl.example.net]", "fe80::1%eth0"} {
		a.wantError("POST", "/hosts", hostBody(t, map[string]any{"domain": domain}), http.StatusBadRequest)
	}
}

func TestCreateHostRejects(t *testing.T) {
	a := newTestAPI(t)
	relayFields := func(domain string) map[string]any {
		return map[string]any{"domain": domain, "is_whitelist_relay": true, "relay_node_id": unknownID}
	}
	cases := []map[string]any{
		{"name": ""}, {"domain": ""}, {"domain": "bad domain"}, {"domain": "a.com\nx"}, {"port": 0}, {"port": 65536},
		{"weight": 0}, {"weight": -1}, {"inbound": nil}, {"inbound": map[string]any{}},
		{"inbound": map[string]any{"protocol": "vless"}}, {"inbound": map[string]any{"protocol": "nope"}},
		{"dns_zone_id": "a/b"}, {"decoy_host_id": unknownID}, {"relay_node_id": unknownID},
		{"domain": "relay.example.net", "is_whitelist_relay": true}, // no relay node
		{"domain": "relay.example.net", "is_whitelist_relay": true, "relay_node_id": unknownID, "decoy_host_id": unknownID},
	}
	for _, domain := range []string{
		"8.8.8.8", "2001:4860:4860::8888", "[::1]", "localhost", "*.example.net", "-a.example.net", "relay.example.net.",
		"relay.example.net:443", strings.Repeat("a", 64) + ".net",
	} {
		cases = append(cases, relayFields(domain))
	}
	for _, fields := range cases {
		a.wantError("POST", "/hosts", hostBody(t, fields), http.StatusBadRequest)
	}
	if len(a.store.Hosts()) != 0 || a.version() != 1 {
		t.Error("a rejected host changed state")
	}
	call[hostInfo](a, "POST", "/hosts", hostBody(t, map[string]any{"domain": "8.8.8.8"}), http.StatusCreated)
}

func TestNewRoutesAreGuarded(t *testing.T) {
	routes := []string{
		"PUT /sub-settings", "POST /routing-presets", "PUT /routing-presets/" + unknownID, "DELETE /routing-presets/" + unknownID,
		"POST /squads", "POST /hosts", "DELETE /hosts/" + unknownID,
	}
	a := newAuthAPI(t)
	anonymous, viewer := &client{authAPI: a, ip: "192.0.2.9"}, a.login("viewer")
	for _, route := range routes {
		method, path, _ := strings.Cut(route, " ")
		anonymous.want(method, path, `{}`, http.StatusUnauthorized)
		viewer.want(method, path, `{}`, http.StatusForbidden)
	}
	for _, path := range []string{"/squads", "/hosts"} {
		anonymous.want("GET", path, "", http.StatusUnauthorized)
		viewer.want("GET", path, "", http.StatusOK)
	}
}

func newTestHub(t *testing.T, registry *protocol.Registry) *nodecontrol.Hub {
	t.Helper()
	ca, err := pki.LoadOrCreateCA(filepath.Join(t.TempDir(), "pki"), "test")
	if err != nil {
		t.Fatal(err)
	}
	hub, err := nodecontrol.NewHub(nodecontrol.HubOptions{CA: ca, Drivers: registry})
	if err != nil {
		t.Fatal(err)
	}
	return hub
}

// TestSubscriptionFollowsAPI covers the path from an admin request to the config of a
// user, including the invalidation of the cache.
func TestSubscriptionFollowsAPI(t *testing.T) {
	a := newTestAPI(t)
	registry, err := protocol.NewBuiltinRegistry()
	if err != nil {
		t.Fatal(err)
	}
	hub := newTestHub(t, registry)
	node, err := hub.RegisterNode(nodecontrol.NodeSpec{Name: "n1"})
	if err != nil {
		t.Fatal(err)
	}
	profiles := routingpreset.Profiles{"region-a": {"region.example"}}
	a.handler = NewHandler(Options{Registry: registry, Store: a.store, Nodes: hub, Profiles: profiles, disableAuth: true})
	source := NewSubscriptionSource(a.store, hub, profiles)
	sub := subserver.NewHandler(subserver.Options{Source: source, Registry: registry})

	user := call[User](a, "POST", "/users", `{"username":"alice","traffic_limit_bytes":100}`, http.StatusCreated)
	fetch := func(want int) string {
		t.Helper()
		rec := httptest.NewRecorder()
		sub.ServeHTTP(rec, httptest.NewRequest("GET", "/sub/"+user.SubToken+"?format=clash", nil))
		if rec.Code != want {
			t.Fatalf("got status %d, want %d: %s", rec.Code, want, rec.Body)
		}
		return rec.Body.String()
	}
	fetch(http.StatusServiceUnavailable) // no hosts yet

	inbound, _ := testInbound(t)
	onNode := func(id string) map[string]any {
		return map[string]any{"inbound": json.RawMessage(strings.Replace(inbound, "{", fmt.Sprintf(`{"node_id":%q,`, id), 1))}
	}
	a.wantError("POST", "/hosts", hostBody(t, onNode(unknownID)), http.StatusBadRequest)
	host := call[hostInfo](a, "POST", "/hosts", hostBody(t, onNode(node.ID)), http.StatusCreated)
	if text := fetch(http.StatusOK); !strings.Contains(text, "nl.example.net") || strings.Contains(text, "region.example") {
		t.Errorf("unexpected config:\n%s", text)
	}
	// The node never reported, so it is offline and must count as saturated.
	if load := source.Catalog(user.ID).Hosts[0].LoadScore; load != 1 {
		t.Errorf("an offline node has load %v", load)
	}

	preset := call[RoutingPreset](a, "POST", "/routing-presets",
		`{"name":"p","regional_profile":"region-a","custom_direct_domains":["custom.example"]}`, http.StatusCreated)
	call[squadInfo](a, "POST", "/squads",
		fmt.Sprintf(`{"name":"s","routing_preset_id":%q,"user_ids":[%q]}`, preset.ID, user.ID), http.StatusCreated)
	if text := fetch(http.StatusOK); !strings.Contains(text, "region.example") || !strings.Contains(text, "custom.example") {
		t.Errorf("the preset is not applied:\n%s", text)
	}

	call[any](a, "DELETE", "/hosts/"+host.ID, "", http.StatusOK)
	fetch(http.StatusServiceUnavailable)

	a.store.AddTraffic([]nodecontrol.UserTraffic{{User: user.ID, DownlinkBytes: 100}})
	fetch(http.StatusForbidden) // quota used up
	if _, _, ok := source.Subscription(user.SubToken + "x"); ok {
		t.Error("a wrong token was accepted")
	}
}
