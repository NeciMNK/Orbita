package subserver

import (
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NeciMNK/orbita/internal/protocol"
)

// named sets the exit countries of the first hosts of the test catalog.
func (s *testServer) named(countries ...string) {
	for i, country := range countries {
		s.source.catalog.Hosts[i].CountryCode = country
	}
}

func TestSmartNames(t *testing.T) {
	used := map[string]int{}
	var got []string
	for _, h := range []Host{
		{CountryCode: "DE"}, {CountryCode: "DE"}, {CountryCode: "NL", Role: "gaming"}, {CountryCode: "de"}, {},
		{CountryCode: "DE", Host: protocol.Host{IsWhitelistRelay: true}},
	} {
		got = append(got, smartName(h, used))
	}
	want := []string{"🇩🇪 DE · Direct", "🇩🇪 DE · Direct 2", "🇳🇱 NL · Gaming", "", "", "🛡 Relay"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func uriNames(t *testing.T, body []byte) []string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(string(body))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, link := range strings.Split(string(raw), "\n") {
		u, err := url.Parse(link)
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, u.Hostname()+" "+u.Fragment)
	}
	return names
}

func TestNamesInAllFormats(t *testing.T) {
	s := newTestServer(t)
	s.named("NL", "DE", "DE", "DE", "DE")
	if got := uriNames(t, s.fetch("uri")); got[0] != "nl.example.net 🌐 Auto" || got[1] != "nl.example.net 🇳🇱 NL · Direct" ||
		got[4] != "relay1.example.net 🛡 Relay" {
		t.Errorf("URI: got %q", got)
	}
	profiles := decode[[]any](t, s.fetch("xray"))
	for _, name := range []string{"🌐 Auto", "🇳🇱 NL · Direct", "🇩🇪 DE · Direct 2", "🛡 Relay", "🛡 Relay 2"} {
		byField(t, profiles, "remarks", name)
	}
	outbounds := decode[object](t, s.fetch("singbox"))["outbounds"]
	wantJSON(t, "urltest", byField(t, outbounds, "tag", "auto")["outbounds"], `["🇳🇱 NL · Direct","🇩🇪 DE · Direct"]`)
	if text := string(s.fetch("clash")); !strings.Contains(text, `name: "🇳🇱 NL · Direct"`) {
		t.Errorf("Clash lacks the name:\n%s", text)
	}
}

// TestFullPin expects the auto-selector to contain only hosts of the pinned exit.
func TestFullPin(t *testing.T) {
	s := newTestServer(t)
	s.named("NL", "DE", "DE")
	s.source.catalog.Pins = ExitPins{NodeID: "node-of-d2"}
	auto := decode[[]any](t, s.fetch("xray"))[0].(object)
	if auto["remarks"] != "🇩🇪 DE · Auto" || len(auto["outbounds"].([]any)) != 3 {
		t.Errorf("unexpected profile: %v", auto)
	}
	byField(t, auto["outbounds"], "tag", "proxy-direct-de-1")
	outbounds := decode[object](t, s.fetch("singbox"))["outbounds"]
	wantJSON(t, "urltest", byField(t, outbounds, "tag", "auto")["outbounds"], `["🇩🇪 DE · Direct"]`)
	if got := uriNames(t, s.fetch("uri"))[0]; got != "de.example.net 🇩🇪 DE · Auto" {
		t.Errorf("URI: got %q", got)
	}
	if text := string(s.fetch("clash")); !strings.Contains(text, "type: \"url-test\"\n    proxies:\n      - \"🇩🇪 DE · Direct\"\n    url") {
		t.Errorf("unexpected Clash config:\n%s", text)
	}

	// A pin to an exit that clients cannot reach directly is left to the nodes.
	s = newTestServer(t)
	s.source.catalog.Pins = ExitPins{NodeID: "elsewhere"}
	if auto := decode[[]any](t, s.fetch("xray"))[0].(object); len(auto["outbounds"].([]any)) != 5 {
		t.Error("the auto-selector lost hosts")
	}
}

// TestAIPin expects only the AI domains at the pinned exit and the rest at the auto-selector.
func TestAIPin(t *testing.T) {
	s := newTestServer(t)
	s.source.catalog.Pins = ExitPins{AINodeID: "node-of-d2", AIDomains: []string{"ai.example.com", "bad,domain"}}

	auto := decode[[]any](t, s.fetch("xray"))[0].(object)
	routing := auto["routing"].(object)
	rules := routing["rules"].([]any)
	wantJSON(t, "last rules", rules[len(rules)-2:], `[
		{"type":"field","domain":["domain:ai.example.com"],"balancerTag":"AI_Balancer"},
		{"type":"field","network":"tcp,udp","balancerTag":"Auto_Balancer"}]`)
	wantJSON(t, "AI balancer", byField(t, routing["balancers"], "tag", "AI_Balancer"), `{
		"tag":"AI_Balancer","selector":["proxy-ai-"],"fallbackTag":"proxy-direct-nl-1","strategy":{"type":"leastPing"}}`)
	wantJSON(t, "general balancer", byField(t, routing["balancers"], "tag", "Auto_Balancer")["selector"], `["proxy-direct-"]`)
	wantJSON(t, "probes", auto["burstObservatory"].(object)["subjectSelector"], `["proxy-direct-","proxy-ai-"]`)
	byField(t, auto["outbounds"], "tag", "proxy-ai-de-1")

	config := decode[object](t, s.fetch("singbox"))
	wantJSON(t, "AI selector", byField(t, config["outbounds"], "tag", "ai")["outbounds"], `["proxy-direct-de-1","select"]`)
	wantJSON(t, "auto", byField(t, config["outbounds"], "tag", "auto")["outbounds"], `["proxy-direct-nl-1","proxy-direct-de-1"]`)
	singRules := config["route"].(object)["rules"].([]any)
	wantJSON(t, "AI rule", singRules[len(singRules)-1], `{"domain_suffix":["ai.example.com"],"action":"route","outbound":"ai"}`)

	text := string(s.fetch("clash"))
	for _, want := range []string{
		"name: \"AI\"\n    type: \"fallback\"\n    proxies:\n      - \"proxy-direct-de-1\"\n      - \"PROXY\"\n",
		"  - \"DOMAIN-SUFFIX,ai.example.com,AI\"\n  - \"MATCH,PROXY\"\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("Clash lacks:\n%s\nin\n%s", want, text)
		}
	}
	for _, format := range []string{"xray", "singbox", "clash"} {
		if strings.Contains(string(s.fetch(format)), "node-of-") {
			t.Errorf("%s contains a node ID", format)
		}
	}
}

func TestAutoAvoidsOfflineExits(t *testing.T) {
	s := newTestServer(t)
	s.source.catalog.Hosts[0].Offline = true
	if auto := decode[[]any](t, s.fetch("xray"))[0].(object); len(auto["outbounds"].([]any)) != 4 {
		t.Errorf("unexpected outbounds: %v", auto["outbounds"])
	}
	s = newTestServer(t)
	for i := range s.source.catalog.Hosts {
		s.source.catalog.Hosts[i].Offline = true
	}
	if auto := decode[[]any](t, s.fetch("xray"))[0].(object); len(auto["outbounds"].([]any)) != 5 {
		t.Error("without any online exit all must stay")
	}
}

func TestPerAppHeaders(t *testing.T) {
	many := make([]string, 1000)
	for i := range many {
		many[i] = fmt.Sprintf("com.example.app%d", i)
	}
	path := "/sub/" + testToken
	for _, format := range []string{"xray", "uri"} { // JSON and links
		get := func(mode PerAppMode, packages []string, agent string) http.Header {
			s := newTestServer(t)
			s.source.settings.PerAppMode, s.source.settings.PerAppPackages = mode, packages
			rec := s.get(path+"?format="+format, "User-Agent: "+agent)
			if rec.Code != http.StatusOK {
				t.Fatalf("got status %d", rec.Code)
			}
			if size := headerSize(rec.Header()); size > headerBudget {
				t.Errorf("%s: headers have %d bytes", format, size)
			}
			return rec.Header()
		}
		h := get(PerAppExclude, []string{"a.b", "c.d"}, "Happ/1")
		if h.Get(headerPerAppMode) != "bypass" || h.Get(headerPerAppList) != "a.b,c.d" || h.Get(headerPerAppStatus) != "" {
			t.Errorf("exclude: %v", h)
		}
		if h = get(PerAppInclude, []string{"a.b"}, "INCY/2.0/android"); h.Get(headerPerAppMode) != "proxy" {
			t.Errorf("INCY: %v", h)
		}
		if h = get(PerAppInclude, []string{"a.b"}, "Happ/1"); h.Get(headerPerAppMode) != "on" {
			t.Errorf("Happ: %v", h)
		}
		h = get(PerAppExclude, many, "Happ/1")
		sent := strings.Split(h.Get(headerPerAppList), ",")
		if h.Get(headerPerAppStatus) != "truncated" || len(sent) < 10 || !slices.Equal(sent, many[:len(sent)]) {
			t.Errorf("a cut list must end with a whole entry, got %d entries", len(sent))
		}
		// A partial include list would silently take apps out of the tunnel.
		if h = get(PerAppInclude, many, "Happ/1"); h.Get(headerPerAppStatus) != "omitted" || h.Values(headerPerAppMode) != nil {
			t.Errorf("oversized include list: %v", h)
		}
		if h = get(PerAppOff, many, "Happ/1"); h.Values(headerPerAppMode) != nil {
			t.Error("sent although switched off")
		}
	}
}

func TestPageGuide(t *testing.T) {
	s := newTestServer(t)
	s.source.settings.PerAppMode, s.source.settings.PerAppPackages = PerAppExclude, []string{"com.bank.app"}
	rec := s.get("/sub/" + testToken + "?format=html")
	body := rec.Body.String()
	for _, want := range []string{
		"How to connect", "Android", `href="happ://routing/onadd/`, `href="incy://routing/onadd/`,
		testToken + `?format=clash"`, "bypass the VPN", "<code>com.bank.app</code>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if rec.Code != http.StatusOK || strings.Contains(body, "ZgotmplZ") {
		t.Errorf("got status %d", rec.Code)
	}
}

func TestEdgeCache(t *testing.T) {
	now := testNow
	c := NewEdgeCache(2, 100, time.Hour)
	c.now = func() time.Time { return now }
	put := func(token string, size int) {
		c.Put(token, protocol.SubFormatURI, EdgeResponse{Body: make([]byte, size)})
	}
	has := func(token string) bool { _, ok := c.Get(token, protocol.SubFormatURI); return ok }
	put("a", 10)
	put("b", 10)
	has("a") // makes b the oldest
	put("c", 10)
	if !has("a") || has("b") || !has("c") || c.bytes != 20 {
		t.Errorf("wrong eviction, %d bytes", c.bytes)
	}
	put("d", 95)
	if !has("d") || has("a") || c.bytes != 95 {
		t.Errorf("the size limit is not enforced: %d bytes", c.bytes)
	}
	put("e", 101)
	if has("e") || !has("d") {
		t.Error("an oversized response was stored")
	}
	if _, ok := c.Get("d", protocol.SubFormatXray); ok {
		t.Error("formats are mixed up")
	}
	now = now.Add(time.Hour)
	if has("d") || c.bytes != 0 || c.order.Len() != 0 {
		t.Error("an expired response was returned or kept")
	}
	put("f", 1)
	c.Forget("f")
	if has("f") {
		t.Error("a forgotten token is still there")
	}
}

func TestEdgeHandler(t *testing.T) {
	master := newTestServer(t)
	broken := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if broken {
			http.Error(w, "bad gateway", http.StatusBadGateway)
			return
		}
		r.Host = "sub.example.com"
		w.Header().Set("Set-Cookie", "proxy=1")
		master.http.ServeHTTP(w, r)
	}))
	defer server.Close()
	edge, err := newEdgeHandler(EdgeOptions{
		Masters: []string{"http://127.0.0.1:1", server.URL}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	now := testNow
	edge.now = func() time.Time { return now }
	handler := edge.routes()
	get := func(query, agent string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/sub/"+testToken+query, nil)
		req.Header.Set("User-Agent", agent)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	live := get("", "Happ/1")
	if live.Code != http.StatusOK || live.Header().Get(HeaderEdgeCache) != "" || live.Header().Get("Set-Cookie") != "" {
		t.Fatalf("live: %d %v", live.Code, live.Header())
	}
	broken = true
	hit := get("", "Happ/2")
	if hit.Code != http.StatusOK || hit.Header().Get(HeaderEdgeCache) != "hit" || hit.Body.String() != live.Body.String() ||
		hit.Header().Get("Profile-Title") == "" || hit.Header().Get("Cache-Control") != "private, no-store" {
		t.Errorf("cached: %d %v", hit.Code, hit.Header())
	}
	if rec := get("?format=clash", ""); rec.Code != http.StatusBadGateway {
		t.Errorf("a format that was never fetched: got %d", rec.Code)
	}
	now = testNow.AddDate(0, 0, 10) // the user expires during the outage
	if rec := get("", "Happ/1"); rec.Code != http.StatusBadGateway {
		t.Errorf("expired user: got %d", rec.Code)
	}

	// A master that refuses the user ends the use of the cache, too.
	now, broken = testNow, false
	edge.downUntil = time.Time{} // the clock was turned back
	master.source.account.Status = "disabled"
	if rec := get("", "Happ/1"); rec.Code != http.StatusForbidden {
		t.Errorf("disabled user: got %d", rec.Code)
	}
	broken = true
	if rec := get("", "Happ/1"); rec.Code != http.StatusBadGateway {
		t.Errorf("disabled user during an outage: got %d", rec.Code)
	}
}

func TestEdgeHandlerRejectsMasters(t *testing.T) {
	for _, masters := range [][]string{nil, {"http://sub.example.com"}, {"https://u:p@x.example.com"}, {"https://x.example.com/"}, {"x"}} {
		if _, err := NewEdgeHandler(EdgeOptions{Masters: masters}); err == nil {
			t.Errorf("%v was accepted", masters)
		}
	}
}
