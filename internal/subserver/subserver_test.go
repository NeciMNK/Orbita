package subserver

import (
	"bytes"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/NeciMNK/orbita/internal/auth"
	"github.com/NeciMNK/orbita/internal/protocol"
	"github.com/NeciMNK/orbita/internal/routingpreset"
)

const (
	testUUID  = "11111111-2222-4333-8444-555555555555"
	testDBID  = "deadbeef-dead-4eef-8ead-beefdeadbeef"
	testToken = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
)

type object = map[string]any

var testNow = time.Date(2030, 1, 15, 12, 0, 0, 0, time.UTC)

// realityInbound returns an inbound that passes the driver's key validation.
func realityInbound(t *testing.T, proto, network string) protocol.Inbound {
	t.Helper()
	key, err := ecdh.X25519().NewPrivateKey(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding
	return protocol.Inbound{
		Tag: "in", Protocol: proto, ListenPort: 443, Network: network, Security: "reality",
		RealityTarget: "www.example.com:443", RealityShortIDs: []string{"0123abcd"},
		RealityPrivateKey: enc.EncodeToString(key.Bytes()), RealityPublicKey: enc.EncodeToString(key.PublicKey().Bytes()),
		SNIPool: []string{"www.example.com", "cdn.example.com"},
	}
}

func wsInbound() protocol.Inbound {
	return protocol.Inbound{
		Tag: "ws", Protocol: "vless", ListenPort: 8443, Network: "ws", Security: "tls",
		Settings:        json.RawMessage(`{"certificates":[{"certificate_file":"/c.pem","key_file":"/k.pem"}]}`),
		TransportParams: json.RawMessage(`{"server":{"path":"/ws"}}`),
	}
}

func newHost(id, name, domain string, relay bool, in protocol.Inbound) Host {
	in.NodeID = "node-of-" + id
	return Host{Weight: 100, Host: protocol.Host{
		ID: id, Name: name, Domain: domain, Port: 443, IsWhitelistRelay: relay, Inbound: in,
	}}
}

// testHosts has a direct and a relay host for each interesting transport.
func testHosts(t *testing.T) []Host {
	vision := realityInbound(t, "vless", "tcp")
	vision.Flow = "xtls-rprx-vision"
	return []Host{
		newHost("d1", "NL 1", "nl.example.net", false, vision),
		newHost("d2", "DE 1", "de.example.net", false, realityInbound(t, "trojan", "tcp")),
		newHost("d3", "XH 1", "xh.example.net", false, realityInbound(t, "vless", "xhttp")),
		newHost("r1", "Relay 1", "relay1.example.net", true, wsInbound()),
		newHost("r2", "Relay 2", "relay2.example.net", true, realityInbound(t, "vless", "xhttp")),
	}
}

type fakeSource struct {
	account  Account
	settings Settings
	catalog  Catalog
	loads    int    // number of Catalog calls
	token    string // replaces testToken if set
}

func (s *fakeSource) Subscription(token string) (Account, Settings, bool) {
	want := testToken
	if s.token != "" {
		want = s.token
	}
	return s.account, s.settings, token == want
}

func (s *fakeSource) Catalog(string) Catalog {
	s.loads++
	return s.catalog
}

type testServer struct {
	t *testing.T
	*handler
	source *fakeSource
	http   http.Handler
}

func newTestServer(t *testing.T) *testServer {
	t.Helper()
	registry, err := protocol.NewBuiltinRegistry()
	if err != nil {
		t.Fatal(err)
	}
	expireAt := testNow.AddDate(0, 0, 10)
	source := &fakeSource{
		account: Account{
			ID: testDBID, VLESSUUID: testUUID, Status: StatusActive, ExpireAt: &expireAt,
			TrafficLimitBytes: 10 << 30, TrafficUsedBytes: 4 << 30,
		},
		settings: Settings{ProfileTitle: "Orbita ☄", UpdateIntervalHours: 2, DataVersion: 1},
		catalog:  Catalog{Hosts: testHosts(t), Preset: routingpreset.Default()},
	}
	h := newHandler(Options{
		Source: source, Registry: registry, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	h.now = func() time.Time { return testNow }
	return &testServer{t: t, handler: h, source: source, http: h.routes()}
}

// get requests a path on sub.example.com with "Name: value" headers.
func (s *testServer) get(path string, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", path, nil)
	req.Host = "sub.example.com"
	for _, line := range headers {
		name, value, _ := strings.Cut(line, ": ")
		req.Header.Set(name, value)
	}
	rec := httptest.NewRecorder()
	s.http.ServeHTTP(rec, req)
	return rec
}

// fetch returns the body in a format and fails on any status but 200.
func (s *testServer) fetch(format string) []byte {
	s.t.Helper()
	rec := s.get("/sub/" + testToken + "?format=" + format)
	if rec.Code != http.StatusOK {
		s.t.Fatalf("format %s: got status %d: %s", format, rec.Code, rec.Body)
	}
	return rec.Body.Bytes()
}

func decode[T any](t *testing.T, data []byte) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("%v: %s", err, data)
	}
	return out
}

// byField returns the element of a JSON array whose field has the value.
func byField(t *testing.T, list any, field string, value any) object {
	t.Helper()
	for _, item := range list.([]any) {
		if item.(object)[field] == value {
			return item.(object)
		}
	}
	t.Fatalf("no element with %s=%v in %v", field, value, list)
	return nil
}

func wantJSON(t *testing.T, name string, got any, want string) {
	t.Helper()
	gotJSON, _ := json.Marshal(got)
	wantNormalized, _ := json.Marshal(decode[any](t, []byte(want)))
	if !bytes.Equal(gotJSON, wantNormalized) {
		t.Errorf("%s:\n got %s\nwant %s", name, gotJSON, wantNormalized)
	}
}

func TestDetectFormat(t *testing.T) {
	for _, tt := range []struct{ userAgent, override, want string }{
		{"v2rayN/7.10", "", "xray"},
		{"v2rayNG/1.10.2", "", "xray"},
		{"Happ/3.1.0/Android", "", "xray"},
		{"Happ", "", "xray"},
		{"v2RayTun/ios", "", "xray"},
		{"SFA/1.12.0 (Build 500; sing-box 1.12.0)", "", "singbox"},
		{"SFI/1.12.0", "", "singbox"},
		{"sing-box 1.12.0", "", "singbox"},
		{"HiddifyNext/2.5.7 (android) like ClashMeta v2ray sing-box", "", "singbox"},
		{"clash-verge/v2.0", "", "clash"},
		{"ClashMetaForAndroid/2.11", "", "clash"},
		{"mihomo/1.19", "", "clash"},
		{"FlClash/v0.8 Platform/android", "", "clash"},
		{"Shadowrocket/2070 CFNetwork/1.0", "", "uri"},
		{"Streisand/1.6", "", "uri"},
		{"curl/8", "", "uri"},
		{"", "", "uri"},
		{"happy-browser/1.0", "", "uri"},
		{"v2rayNG/1.10.2", "clash", "clash"},
		{"clash", "URI", "uri"},
		{"clash", "bogus", "clash"},
	} {
		if got := DetectFormat(tt.userAgent, tt.override); string(got) != tt.want {
			t.Errorf("DetectFormat(%q, %q) = %s, want %s", tt.userAgent, tt.override, got, tt.want)
		}
	}
}

func TestEffectiveWeight(t *testing.T) {
	for _, tt := range []struct {
		weight int
		load   float64
		want   float64
	}{
		{100, 0, 100}, {100, 0.5, 50}, {100, 0.99, 5}, {100, 1, 5}, {100, 7, 5}, {100, -3, 100},
		{100, math.NaN(), 100}, {100, math.Inf(1), 5}, {100, math.Inf(-1), 100}, {0, 0, 1}, {-5, 1, 0.05},
	} {
		if got := effectiveWeight(tt.weight, tt.load); math.Abs(got-tt.want) > 1e-9 {
			t.Errorf("effectiveWeight(%d, %v) = %v, want %v", tt.weight, tt.load, got, tt.want)
		}
	}
}

func TestWeightedShuffle(t *testing.T) {
	const rounds = 20_000
	rnd := rand.New(rand.NewPCG(1, 2)) // fixed seed: the test must not be flaky
	items := []string{"busy", "idle"}
	weights := map[string]float64{"idle": effectiveWeight(100, 0), "busy": effectiveWeight(100, 0.75)}
	first := 0
	for range rounds {
		out := weightedShuffle(items, func(s string) float64 { return weights[s] }, rnd.Float64)
		if len(out) != 2 || out[0] == out[1] {
			t.Fatalf("not a permutation: %v", out)
		}
		if out[0] == "idle" {
			first++
		}
	}
	if share := float64(first) / rounds; math.Abs(share-0.8) > 0.02 {
		t.Errorf("the idle host came first in %.3f of all cases, want 0.8", share)
	}
	if items[0] != "busy" {
		t.Error("the input was modified")
	}
	// The extremes of the random source must not produce NaN or lose items.
	for _, r := range []float64{0, math.Nextafter(1, 0)} {
		if out := weightedShuffle(items, func(string) float64 { return 1 }, func() float64 { return r }); len(out) != 2 {
			t.Errorf("rnd %v: %v", r, out)
		}
	}
}

func TestSelectSNI(t *testing.T) {
	pool := []string{"*.example.com", "a.example.com", "bad name", "b.example.com"}
	seen := map[string]bool{}
	for i := range 100 {
		seed := strconv.Itoa(i)
		sni := selectSNI(pool, seed)
		seen[sni] = true
		if sni != selectSNI(pool, seed) {
			t.Fatal("the choice is not stable")
		}
	}
	if len(seen) != 2 || !seen["a.example.com"] || !seen["b.example.com"] {
		t.Errorf("got %v", seen)
	}
	if got := selectSNI([]string{"*.example.com"}, "x"); got != "" {
		t.Errorf("a wildcard was selected: %q", got)
	}
}

func TestUniqueSlug(t *testing.T) {
	used := map[string]bool{}
	var got []string
	for _, name := range []string{"NL 1", "nl-1", "nl-1-2", "NL_1", "DB " + testDBID} {
		got = append(got, uniqueSlug(name, used))
	}
	if want := []string{"nl-1", "nl-1-2", "nl-1-2-2", "nl-1-3", "db"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestXray(t *testing.T) {
	profiles := decode[[]any](t, newTestServer(t).fetch("xray"))
	if len(profiles) != 7 { // auto, smart, three direct, two relays
		t.Fatalf("got %d profiles", len(profiles))
	}

	auto := profiles[0].(object)
	if auto["remarks"] != "Auto_Balancer" {
		t.Errorf("first profile is %v", auto["remarks"])
	}
	wantJSON(t, "auto observatory", auto["burstObservatory"], `{"subjectSelector":["proxy-direct-"],"pingConfig":{
		"destination":"https://www.gstatic.com/generate_204","interval":"3m","sampling":1,"timeout":"5s"}}`)
	for _, outbound := range auto["outbounds"].([]any) {
		if strings.HasPrefix(outbound.(object)["tag"].(string), "proxy-wl-") {
			t.Error("Auto_Balancer contains a relay")
		}
	}
	rules := auto["routing"].(object)["rules"].([]any)
	wantJSON(t, "last auto rule", rules[len(rules)-1], `{"type":"field","network":"tcp,udp","balancerTag":"Auto_Balancer"}`)

	direct := byField(t, profiles, "remarks", "NL 1")
	if direct["burstObservatory"] != nil || direct["routing"].(object)["balancers"] != nil {
		t.Error("a direct profile has a balancer")
	}
	rules = direct["routing"].(object)["rules"].([]any)
	wantJSON(t, "last direct rule", rules[len(rules)-1], `{"type":"field","network":"tcp,udp","outboundTag":"proxy-direct-nl-1"}`)
	inbounds := direct["inbounds"].([]any)
	for _, in := range inbounds {
		if in.(object)["listen"] != "127.0.0.1" {
			t.Errorf("local proxy is reachable from outside: %v", in)
		}
	}
}

func TestXrayWLBalancer(t *testing.T) {
	profiles := decode[[]any](t, newTestServer(t).fetch("xray"))
	for slug, domain := range map[string]string{"relay-1": "relay1.example.net", "relay-2": "relay2.example.net"} {
		profile := byField(t, profiles, "remarks", "WL_Balancer Relay "+slug[len("relay-"):])
		wantJSON(t, "balancers", profile["routing"].(object)["balancers"], fmt.Sprintf(`[{
			"tag":"WL_Balancer","selector":["proxy-decoy-%[1]s","proxy-wl-%[1]s"],"fallbackTag":"proxy-wl-%[1]s",
			"strategy":{"type":"leastLoad","settings":{"expected":1,"maxRTT":"3s","tolerance":0.2,
				"costs":[{"regexp":true,"match":"^proxy-wl-","value":100}]}}}]`, slug))
		wantJSON(t, "observatory", profile["burstObservatory"], fmt.Sprintf(`{
			"subjectSelector":["proxy-decoy-%[1]s","proxy-wl-%[1]s"],"pingConfig":{
			"destination":"https://www.gstatic.com/generate_204","interval":"20s","sampling":2,"timeout":"4s"}}`, slug))

		address := func(tag string) any {
			settings := byField(t, profile["outbounds"], "tag", tag)["settings"].(object)
			return settings["vnext"].([]any)[0].(object)["address"]
		}
		if got := address("proxy-wl-" + slug); got != domain {
			t.Errorf("relay address: got %v, want %s", got, domain)
		}
		if got := address("proxy-decoy-" + slug); got != "nl.example.net" {
			t.Errorf("decoy address: got %v", got)
		}
		byField(t, profile["outbounds"], "tag", "direct")
		byField(t, profile["outbounds"], "tag", "block")
	}
}

func TestDecoySelection(t *testing.T) {
	a := &node{id: "a", exitNode: "n1"}
	b := &node{id: "b", exitNode: "n2"}
	p := plan{directs: []*node{a, b}}
	for name, tt := range map[string]struct {
		relay node
		want  *node
	}{
		"configured":        {node{decoyID: "a", exitNode: "n1"}, a},
		"other exit node":   {node{exitNode: "n1"}, b},
		"configured is off": {node{decoyID: "gone", exitNode: "n2"}, a},
	} {
		if got := p.decoy(&tt.relay); got != tt.want {
			t.Errorf("%s: got %s", name, got.id)
		}
	}
	if got := (plan{directs: []*node{a}}).decoy(&node{exitNode: "n1"}); got != a {
		t.Error("the only direct host was not used")
	}
}

func TestRelayWithoutDirectHosts(t *testing.T) {
	s := newTestServer(t)
	s.source.catalog.Hosts = s.source.catalog.Hosts[3:4]
	profiles := decode[[]any](t, s.fetch("xray"))
	if len(profiles) != 1 || profiles[0].(object)["burstObservatory"] != nil {
		t.Errorf("want one plain profile, got %v", profiles)
	}
	if text := string(s.fetch("clash")); strings.Contains(text, "fallback") || !strings.Contains(text, "proxy-wl-relay-1") {
		t.Errorf("unexpected Clash config:\n%s", text)
	}
	outbounds := decode[object](t, s.fetch("singbox"))["outbounds"]
	wantJSON(t, "selector", byField(t, outbounds, "type", "selector")["outbounds"], `["wl-auto","proxy-wl-relay-1"]`)
}

func TestSingbox(t *testing.T) {
	body := newTestServer(t).fetch("singbox")
	if bytes.Contains(body, []byte("xhttp")) || bytes.Contains(body, []byte("xh.example.net")) ||
		bytes.Contains(body, []byte("relay2.example.net")) {
		t.Errorf("XHTTP hosts were not filtered: %s", body)
	}
	config := decode[object](t, body)
	outbounds := config["outbounds"]
	wantJSON(t, "selector", byField(t, outbounds, "type", "selector"), `{"type":"selector","tag":"select","default":"auto",
		"outbounds":["auto","wl-auto","proxy-direct-nl-1","proxy-direct-de-1","proxy-wl-relay-1"]}`)
	// No relay in the general urltest group: it would win by latency alone.
	wantJSON(t, "urltest", byField(t, outbounds, "tag", "auto")["outbounds"], `["proxy-direct-nl-1","proxy-direct-de-1"]`)

	vless := byField(t, outbounds, "tag", "proxy-direct-nl-1")
	tls := vless["tls"].(object)
	if vless["uuid"] != testUUID || vless["flow"] != "xtls-rprx-vision" || vless["server_port"] != 443.0 ||
		tls["reality"].(object)["short_id"] != "0123abcd" || tls["utls"].(object)["fingerprint"] != "firefox" {
		t.Errorf("unexpected VLESS outbound: %v", vless)
	}
	trojan := byField(t, outbounds, "tag", "proxy-direct-de-1")
	if trojan["type"] != "trojan" || trojan["password"] != testUUID || trojan["uuid"] != nil {
		t.Errorf("unexpected Trojan outbound: %v", trojan)
	}
	ws := byField(t, outbounds, "tag", "proxy-wl-relay-1")
	wantJSON(t, "transport", ws["transport"], `{"type":"ws","path":"/ws","headers":{"Host":"relay1.example.net"}}`)
	wantJSON(t, "alpn", ws["tls"].(object)["alpn"], `["http/1.1"]`)

	route := config["route"].(object)
	wantJSON(t, "first rules", route["rules"].([]any)[:2], `[{"action":"sniff"},{"protocol":["dns"],"action":"hijack-dns"}]`)
	if route["final"] != "select" {
		t.Errorf("final is %v", route["final"])
	}
}

func TestClash(t *testing.T) {
	text := string(newTestServer(t).fetch("clash"))
	for _, forbidden := range []string{"xhttp", "xh.example.net", "relay2.example.net"} {
		if strings.Contains(text, forbidden) {
			t.Errorf("XHTTP hosts were not filtered: found %q", forbidden)
		}
	}
	for _, want := range []string{
		`  - name: "Fallback-relay-1"
    type: "fallback"
    proxies:
      - "proxy-direct-nl-1"
      - "proxy-wl-relay-1"
    url: "https://www.gstatic.com/generate_204"
    interval: 20
`,
		`  - name: "PROXY"
    type: "select"
    proxies:
      - "Smart-Fallback"
      - "Auto"
      - "Fallback-relay-1"
      - "proxy-direct-nl-1"
      - "proxy-direct-de-1"
      - "proxy-wl-relay-1"
`,
		`    ws-opts:
      path: "/ws"
      headers:
        Host: "relay1.example.net"
`,
		"    flow: \"xtls-rprx-vision\"\n",
		"      short-id: \"0123abcd\"\n",
		"  - \"MATCH,PROXY\"\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing:\n%s", want)
		}
	}
	if !strings.HasPrefix(text, "mixed-port: 7890\n") || !strings.HasSuffix(text, "\n") {
		t.Errorf("unexpected layout:\n%s", text)
	}
	// Every line must be a constant key, or a list dash, followed by a safe scalar.
	line := regexp.MustCompile(`^ *(- )?([A-Za-z-]+:( |$))?("([^"\\]|\\.)*"|[0-9]+|true|false)?$`)
	for _, l := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		if !line.MatchString(l) {
			t.Errorf("unsafe line %q", l)
		}
	}
}

func TestYAMLStringsCannotBreakOut(t *testing.T) {
	for _, s := range []string{
		"", "yes", "null", "0123", "1e3", "a: b", "a #b", "- x", "*a", "&a", "!!int 1", "'", `"`, `\`, `\"`,
		"a\nproxies: []", "a\r\nb", "\x00", "\x7f\u0085\u2028\u2029\ufeff", "☄ 日本", "\xff",
	} {
		var b bytes.Buffer
		writeYAML(&b, yamlMap{{"k", s}}, 0)
		scalar, ok := strings.CutPrefix(b.String(), "k: ")
		if !ok || strings.ContainsAny(scalar, "\n\r\x00\x7f\u0085\u2028\u2029\ufeff") {
			t.Errorf("%q rendered as %q", s, b.String())
		}
		// The escapes used are common to YAML and JSON, so a JSON parser verifies them.
		if got := decode[string](t, []byte(scalar)); got != strings.ToValidUTF8(s, "\ufffd") {
			t.Errorf("%q was read back as %q", s, got)
		}
	}
}

func TestURI(t *testing.T) {
	raw, err := base64.StdEncoding.DecodeString(string(newTestServer(t).fetch("uri")))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, link := range strings.Split(string(raw), "\n") {
		u, err := url.Parse(link)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, u.Scheme+" "+u.Host+" "+u.Fragment)
	}
	want := []string{
		"vless nl.example.net:443 Auto_Balancer", // the choice of the server comes first
		"vless nl.example.net:443 NL 1", "trojan de.example.net:443 DE 1", "vless xh.example.net:443 XH 1",
		"vless relay1.example.net:443 Relay 1", "vless relay2.example.net:443 Relay 2",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestFormatsAgreeOnSNI(t *testing.T) {
	s := newTestServer(t)
	profiles := decode[[]any](t, s.fetch("xray"))
	outbound := byField(t, byField(t, profiles, "remarks", "NL 1")["outbounds"], "tag", "proxy-direct-nl-1")
	sni := outbound["streamSettings"].(object)["realitySettings"].(object)["serverName"].(string)
	if sni != "www.example.com" && sni != "cdn.example.com" {
		t.Fatalf("SNI %q is not from the pool", sni)
	}
	singbox := byField(t, decode[object](t, s.fetch("singbox"))["outbounds"], "tag", "proxy-direct-nl-1")
	if got := singbox["tls"].(object)["server_name"]; got != sni {
		t.Errorf("Sing-box uses %v, Xray %s", got, sni)
	}
	if !strings.Contains(string(s.fetch("clash")), fmt.Sprintf("servername: %q", sni)) {
		t.Errorf("Clash does not use %s", sni)
	}
}

func TestNothingInternalLeaks(t *testing.T) {
	s := newTestServer(t)
	for i := range s.source.catalog.Hosts {
		h := &s.source.catalog.Hosts[i]
		h.ID, h.Name, h.Inbound.NodeID = testDBID, h.Name+" "+testDBID, testDBID
	}
	for _, format := range []string{"xray", "singbox", "clash", "uri"} {
		body := s.fetch(format)
		if format == "uri" {
			body, _ = base64.StdEncoding.DecodeString(string(body))
		}
		for name, secret := range map[string]string{
			"database ID": testDBID, "Reality private key": s.source.catalog.Hosts[0].Inbound.RealityPrivateKey,
		} {
			if bytes.Contains(body, []byte(secret)) {
				t.Errorf("%s contains the %s", format, name)
			}
		}
	}
}

func TestBrokenHostIsSkipped(t *testing.T) {
	s := newTestServer(t)
	s.source.catalog.Hosts[0].Inbound.RealityPublicKey = "broken"
	s.source.catalog.Hosts[1].Inbound.Protocol = "unknown"
	body, _ := base64.StdEncoding.DecodeString(string(s.fetch("uri")))
	if n := strings.Count(string(body), "://"); n != 3 {
		t.Errorf("got %d links, want 3", n)
	}
}

func TestNoUsableHost(t *testing.T) {
	s := newTestServer(t)
	s.source.catalog.Hosts = s.source.catalog.Hosts[2:3] // XHTTP only
	for format, want := range map[string]int{"xray": 200, "uri": 200, "singbox": 503, "clash": 503} {
		if got := s.get("/sub/" + testToken + "?format=" + format).Code; got != want {
			t.Errorf("%s: got status %d, want %d", format, got, want)
		}
	}
}

// TestTokenLength lets the source accept every token, so that only the length check of the
// handler can refuse one.
func TestTokenLength(t *testing.T) {
	for length, want := range map[int]int{
		15: http.StatusNotFound, 16: http.StatusOK, 128: http.StatusOK, 129: http.StatusNotFound,
	} {
		s := newTestServer(t)
		s.source.token = strings.Repeat("a", length)
		if got := s.get("/sub/" + s.source.token + "?format=uri").Code; got != want {
			t.Errorf("%d characters: got status %d, want %d", length, got, want)
		}
	}
}

func TestOnlySubscriptionRouteExists(t *testing.T) {
	s := newTestServer(t)
	for _, path := range []string{
		"/", "/api", "/api/v1/health", "/api/v1/users", "/sub", "/sub/", "/sub/unknown", "/sub/" + testToken + "/x",
		"/sub/" + strings.Repeat("B", 43), "/sub/" + strings.Repeat("A", 500), "/favicon.ico", "/robots.txt",
	} {
		rec := s.get(path, "Accept: text/html")
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s: got status %d", path, rec.Code)
		}
		if rec.Header().Get("Cache-Control") != "private, no-store" || rec.Header().Get("X-Robots-Tag") == "" {
			t.Errorf("GET %s: headers are missing", path)
		}
	}
	req := httptest.NewRequest("POST", "/sub/"+testToken, nil)
	rec := httptest.NewRecorder()
	s.http.ServeHTTP(rec, req)
	if rec.Code < 400 {
		t.Errorf("POST: got status %d", rec.Code)
	}
}

func TestResponseHeaders(t *testing.T) {
	s := newTestServer(t)
	path := "/sub/" + testToken
	header := s.get(path, "User-Agent: Happ/1.0").Header()
	for name, want := range map[string]string{
		"profile-title":           "base64:" + base64.StdEncoding.EncodeToString([]byte("Orbita ☄")),
		"subscription-userinfo":   fmt.Sprintf("upload=0; download=%d; total=%d; expire=%d", 4<<30, 10<<30, testNow.AddDate(0, 0, 10).Unix()),
		"profile-update-interval": "2",
		"profile-web-page-url":    "https://sub.example.com" + path,
		"vary":                    "User-Agent",
		"cache-control":           "private, no-store",
		"x-robots-tag":            "noindex, nofollow",
		"referrer-policy":         "no-referrer",
		"content-type":            "application/json; charset=utf-8",
	} {
		if got := header.Get(name); got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
	if header.Values("Announce") != nil || header.Values("Support-Url") != nil {
		t.Error("empty settings were sent as headers")
	}

	s.source.settings.AnnounceText = "Hi\r\nSet-Cookie: x=1"
	s.source.settings.SupportURL = "https://support.example.com"
	s.source.settings.WebPageURL = "https://page.example.com"
	s.source.account.ExpireAt = nil
	header = s.get(path).Header()
	if got := header.Get("Announce"); got != "base64:"+base64.StdEncoding.EncodeToString([]byte(s.source.settings.AnnounceText)) {
		t.Errorf("announce: %q", got)
	}
	if header.Get("Support-Url") != "https://support.example.com" || header.Get("Profile-Web-Page-Url") != "https://page.example.com" ||
		strings.Contains(header.Get("Subscription-Userinfo"), "expire") {
		t.Errorf("unexpected headers: %v", header)
	}
}

// TestGracePeriodPage covers a user who keeps access although the term has ended.
func TestGracePeriodPage(t *testing.T) {
	s := newTestServer(t)
	expireAt := testNow.AddDate(0, 0, -1)
	s.source.account.ExpireAt = &expireAt
	path := "/sub/" + testToken
	if code := s.get(path).Code; code != http.StatusOK {
		t.Errorf("got status %d", code)
	}
	if body := s.get(path, "Accept: text/html").Body.String(); !strings.Contains(body, "(grace period)") || strings.Contains(body, "(expired)") {
		t.Errorf("unexpected page: %s", body)
	}
}

func TestInactiveUser(t *testing.T) {
	s := newTestServer(t)
	path := "/sub/" + testToken
	if code := s.get(path).Code; code != http.StatusOK { // fills the cache
		t.Fatalf("got status %d", code)
	}
	s.source.account.Status = "expired"
	rec := s.get(path)
	if rec.Code != http.StatusForbidden || rec.Header().Get("Subscription-Userinfo") == "" {
		t.Errorf("got status %d, headers %v", rec.Code, rec.Header())
	}
	page := s.get(path, "Accept: text/html")
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "<dd>expired</dd>") ||
		strings.Contains(page.Body.String(), "happ://") {
		t.Errorf("unexpected page: %d %s", page.Code, page.Body)
	}
}

func TestCache(t *testing.T) {
	s := newTestServer(t)
	s.fetch("uri")
	s.fetch("uri")
	if s.source.loads != 1 {
		t.Errorf("rendered %d times, want 1", s.source.loads)
	}
	s.source.settings.DataVersion++
	s.source.catalog.Hosts = s.source.catalog.Hosts[:1]
	if body, _ := base64.StdEncoding.DecodeString(string(s.fetch("uri"))); strings.Count(string(body), "://") != 1 {
		t.Errorf("stale content after a version change: %s", body)
	}
	s.now = func() time.Time { return testNow.Add(cacheTTL) }
	s.fetch("uri")
	if s.source.loads != 3 {
		t.Errorf("rendered %d times, want 3", s.source.loads)
	}
}

func TestCacheIsBounded(t *testing.T) {
	c := newBodyCache(10)
	put := func(user string, version int64, size int) {
		c.put(cacheKey{user, version}, protocol.SubFormatURI, make([]byte, size), testNow)
	}
	has := func(user string, version int64) bool {
		_, ok := c.get(cacheKey{user, version}, protocol.SubFormatURI, testNow)
		return ok
	}
	put("a", 1, 6)
	put("a", 1, 6) // replaces, does not add up
	if !has("a", 1) || c.size != 6 {
		t.Errorf("size is %d, want 6", c.size)
	}
	put("b", 1, 6)
	if has("a", 1) || !has("b", 1) || c.size != 6 {
		t.Errorf("the limit is not enforced, size %d", c.size)
	}
	put("c", 1, 11)
	if has("c", 1) || !has("b", 1) {
		t.Error("an oversized body was stored")
	}
	put("b", 2, 1)
	put("a", 1, 1) // late result of an old version
	if has("b", 1) || has("a", 1) || !has("b", 2) || c.size != 1 {
		t.Errorf("old versions remain, size %d", c.size)
	}
}

func TestRateLimits(t *testing.T) {
	statuses := func(s *testServer, n int, path string) (last *httptest.ResponseRecorder) {
		for range n {
			last = s.get(path)
		}
		return last
	}
	t.Run("per IP", func(t *testing.T) {
		s := newTestServer(t)
		s.ips = auth.NewRateLimiter(2, time.Hour)
		unknown := "/sub/" + strings.Repeat("B", 43)
		if rec := statuses(s, 2, unknown); rec.Code != http.StatusNotFound {
			t.Fatalf("got status %d", rec.Code)
		}
		if rec := s.get(unknown); rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
			t.Errorf("got status %d, headers %v", rec.Code, rec.Header())
		}
	})
	t.Run("per token", func(t *testing.T) {
		s := newTestServer(t)
		s.tokens = auth.NewRateLimiter(2, time.Hour)
		if rec := statuses(s, 2, "/sub/"+testToken); rec.Code != http.StatusOK {
			t.Fatalf("got status %d", rec.Code)
		}
		// Another address does not help, since the limit belongs to the token.
		req := httptest.NewRequest("GET", "/sub/"+testToken, nil)
		req.RemoteAddr = "198.51.100.9:1"
		rec := httptest.NewRecorder()
		s.http.ServeHTTP(rec, req)
		if rec.Code != http.StatusTooManyRequests {
			t.Errorf("got status %d", rec.Code)
		}
	})
}

func TestPage(t *testing.T) {
	const accept = "Accept: text/html,application/xhtml+xml"
	s := newTestServer(t)
	s.source.settings.ProfileTitle = "<script>alert(1)</script>"
	s.source.settings.SupportURL = "https://support.example.com"
	path := "/sub/" + testToken
	rec := s.get(path, accept, "User-Agent: Mozilla/5.0")
	body := rec.Body.String()
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatalf("got status %d, type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	subURL := "https://sub.example.com" + path
	escaped := url.QueryEscape(subURL)
	for _, want := range []string{
		"4.0 GiB of 10.0 GiB", "<dd>6.0 GiB</dd>", "25 Jan 2030 12:00 UTC (10 days left)", "Copy link",
		`href="happ://add/` + subURL, `href="v2rayng://install-sub?url=` + escaped, `href="v2raytun://import/` + subURL,
		`href="hiddify://import/` + subURL, `href="clash://install-config?url=` + escaped,
		`href="https://support.example.com"`, "&lt;script&gt;alert(1)&lt;/script&gt;",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if strings.Contains(body, "<script>alert") || strings.Contains(body, "ZgotmplZ") || strings.Contains(body, testDBID) {
		t.Errorf("unsafe page: %s", body)
	}

	csp := rec.Header().Get("Content-Security-Policy")
	match := regexp.MustCompile(`script-src 'nonce-([A-Z2-7]+)'`).FindStringSubmatch(csp)
	if match == nil || !strings.HasPrefix(csp, "default-src 'none';") || strings.Contains(csp, "unsafe") {
		t.Fatalf("weak policy %q", csp)
	}
	if strings.Count(body, `nonce="`+match[1]+`"`) != 2 {
		t.Error("the nonce does not match the page")
	}
	if again := s.get(path, accept).Header().Get("Content-Security-Policy"); again == csp {
		t.Error("the nonce is reused")
	}

	for name, rec := range map[string]*httptest.ResponseRecorder{
		"format override": s.get(path+"?format=uri", accept),
		"VPN client":      s.get(path, accept, "User-Agent: Happ/1.0"),
		"no HTML":         s.get(path, "Accept: */*", "User-Agent: Mozilla/5.0"),
	} {
		if strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
			t.Errorf("%s got the page", name)
		}
	}
}

// TestPageWithoutExpiry covers users whose group suspends the expiry. The page must not mention
// payments to anybody, as it cannot tell who pays.
func TestPageWithoutExpiry(t *testing.T) {
	s := newTestServer(t)
	s.source.account.ExpireAt = nil
	rec := s.get("/sub/"+testToken, "Accept: text/html", "User-Agent: Mozilla/5.0")
	body := rec.Body.String()
	if !strings.Contains(body, "<dt>Expires</dt><dd>Never</dd>") || strings.Contains(rec.Header().Get("Subscription-Userinfo"), "expire") {
		t.Errorf("the page shows an expiry: %s", body)
	}
	if regexp.MustCompile(`(?i)\b(pay|payment|billing|price|credit)\b`).MatchString(body) {
		t.Error("the page mentions payments")
	}
}

func TestRejectsBadInput(t *testing.T) {
	s := newTestServer(t)
	if code := s.get("/sub/" + testToken + "?format=exe").Code; code != http.StatusBadRequest {
		t.Errorf("unknown format: got status %d", code)
	}
	req := httptest.NewRequest("GET", "/sub/"+testToken, nil)
	req.Host = `x"><script>`
	rec := httptest.NewRecorder()
	s.http.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("bad Host header: got status %d", rec.Code)
	}
	s.PublicURL = "https://public.example.com"
	if got := s.get("/sub/" + testToken).Header().Get("Profile-Web-Page-Url"); got != "https://public.example.com/sub/"+testToken {
		t.Errorf("public URL is ignored: %q", got)
	}
}

// TestEdgePort checks that all formats advertise the port of Nginx while the inbound keeps
// another one, and that the plain HTTP variant contains no TLS settings.
func TestEdgePort(t *testing.T) {
	s := newTestServer(t)
	reality := newHost("e1", "Edge", "edge.example.net", false, realityInbound(t, "vless", "tcp"))
	reality.Port, reality.Inbound.ListenPort, reality.EdgePort = 20001, 20001, 443
	plain := newHost("e2", "Plain", "plain.example.net", false, wsInbound())
	plain.Port, plain.Inbound.ListenPort, plain.EdgePort, plain.EdgePlainHTTP = 20002, 20002, 80, true
	s.source.catalog.Hosts = []Host{reality, plain}

	for _, format := range []string{"xray", "singbox", "clash", "uri"} {
		text := string(s.fetch(format))
		if format == "uri" {
			raw, err := base64.StdEncoding.DecodeString(text)
			if err != nil {
				t.Fatal(err)
			}
			text = string(raw)
			if !strings.Contains(text, "@edge.example.net:443?") || !strings.Contains(text, "@plain.example.net:80?") ||
				!strings.Contains(text, "security=none") {
				t.Errorf("unexpected links:\n%s", text)
			}
		}
		if strings.Contains(text, "20001") || strings.Contains(text, "20002") {
			t.Errorf("%s reveals an internal port:\n%s", format, text)
		}
	}
	for _, out := range decode[object](t, s.fetch("singbox"))["outbounds"].([]any) {
		o := out.(object)
		switch o["server"] {
		case "edge.example.net":
			if o["server_port"] != 443.0 || o["tls"] == nil {
				t.Errorf("unexpected outbound: %v", o)
			}
		case "plain.example.net":
			if o["server_port"] != 80.0 || o["tls"] != nil {
				t.Errorf("unexpected outbound: %v", o)
			}
		}
	}
	if text := string(s.fetch("clash")); !strings.Contains(text, "tls: false") {
		t.Errorf("clash still uses TLS on port 80:\n%s", text)
	}
}

// TestWebPageLogo checks that the emblem works under the policy of the page, which allows neither
// external images nor style attributes.
func TestWebPageLogo(t *testing.T) {
	body := newTestServer(t).get("/sub/"+testToken, "Accept: text/html", "User-Agent: Mozilla/5.0").Body.String()
	start, end := strings.Index(body, "<svg"), strings.Index(body, "</svg>")
	if start < 0 || end < start || start > strings.Index(body, "<h1>") {
		t.Fatal("the header of the page has no logo")
	}
	if logo := body[start:end]; strings.Contains(logo, "style=") || strings.Contains(logo, "href") {
		t.Errorf("the policy blocks this logo: %s", logo)
	}
}
