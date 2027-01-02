package subserver

import (
	"fmt"
	"strings"
	"testing"
)

// useSmartTopology replaces the catalog by six direct hosts and three relays.
func (s *testServer) useSmartTopology() {
	s.source.catalog.Hosts = nil
	for i := 1; i <= 6; i++ {
		s.source.catalog.Hosts = append(s.source.catalog.Hosts,
			newHost(fmt.Sprintf("d%d", i), fmt.Sprintf("D%d", i), fmt.Sprintf("d%d.example.net", i), false, realityInbound(s.t, "vless", "tcp")))
	}
	for i := 1; i <= 3; i++ {
		s.source.catalog.Hosts = append(s.source.catalog.Hosts,
			newHost(fmt.Sprintf("r%d", i), fmt.Sprintf("R%d", i), fmt.Sprintf("r%d.example.net", i), true, wsInbound()))
	}
}

const (
	smartDirectTags = `"proxy-direct-d1","proxy-direct-d2","proxy-direct-d3","proxy-direct-d4","proxy-direct-d5","proxy-direct-d6"`
	smartRelayTags  = `"proxy-wl-r1","proxy-wl-r2","proxy-wl-r3"`
)

func TestSmartFailoverXray(t *testing.T) {
	s := newTestServer(t)
	s.useSmartTopology()
	profiles := decode[[]any](t, s.fetch("xray"))
	if len(profiles) != 11 { // auto, smart, six direct, three relays
		t.Errorf("got %d profiles", len(profiles))
	}
	smart := byField(t, profiles, "remarks", "Smart_Auto_WL")
	var tags []any
	for _, out := range smart["outbounds"].([]any) {
		tags = append(tags, out.(object)["tag"])
	}
	wantJSON(t, "outbounds", tags, `[`+smartDirectTags+`,`+smartRelayTags+`,"direct","block"]`)
	routing := smart["routing"].(object)
	wantJSON(t, "balancers", routing["balancers"], `[{
		"tag":"Smart_Auto_WL","selector":["proxy-direct-","proxy-wl-"],"fallbackTag":"proxy-wl-r1",
		"strategy":{"type":"leastLoad","settings":{"expected":1,"maxRTT":"3s","tolerance":0.2,
			"costs":[{"regexp":true,"match":"^proxy-wl-","value":100}]}}}]`)
	wantJSON(t, "observatory", smart["burstObservatory"], `{"subjectSelector":["proxy-direct-","proxy-wl-"],"pingConfig":{
		"destination":"https://www.gstatic.com/generate_204","interval":"20s","sampling":2,"timeout":"4s"}}`)
	rules := routing["rules"].([]any)
	wantJSON(t, "last rule", rules[len(rules)-1], `{"type":"field","network":"tcp,udp","balancerTag":"Smart_Auto_WL"}`)

	// Users can still pick a server by hand.
	for _, name := range []string{"Auto_Balancer", "D1", "D6", "WL_Balancer R1", "WL_Balancer R3"} {
		byField(t, profiles, "remarks", name)
	}
}

func TestSmartFailoverClash(t *testing.T) {
	s := newTestServer(t)
	s.useSmartTopology()
	text := string(s.fetch("clash"))
	for _, want := range []string{
		`  - name: "WL-Auto"
    type: "url-test"
    proxies:
      - "proxy-wl-r1"
      - "proxy-wl-r2"
      - "proxy-wl-r3"
    url: "https://www.gstatic.com/generate_204"
    interval: 20
`,
		`  - name: "Smart-Fallback"
    type: "fallback"
    proxies:
      - "Auto"
      - "WL-Auto"
    url: "https://www.gstatic.com/generate_204"
    interval: 20
    lazy: false
`,
		`  - name: "PROXY"
    type: "select"
    proxies:
      - "Smart-Fallback"
      - "Auto"
      - "Fallback-r1"
      - "Fallback-r2"
      - "Fallback-r3"
      - "proxy-direct-d1"
`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing:\n%s\nin\n%s", want, text)
		}
	}
}

func TestSmartFailoverSingbox(t *testing.T) {
	s := newTestServer(t)
	s.useSmartTopology()
	outbounds := decode[object](t, s.fetch("singbox"))["outbounds"]
	wantJSON(t, "relays", byField(t, outbounds, "tag", "wl-auto"), `{"type":"urltest","tag":"wl-auto","outbounds":[`+smartRelayTags+`],
		"url":"https://www.gstatic.com/generate_204","interval":"20s"}`)
	wantJSON(t, "directs", byField(t, outbounds, "tag", "auto")["outbounds"], `[`+smartDirectTags+`]`)
	wantJSON(t, "selector", byField(t, outbounds, "tag", "select"), `{"type":"selector","tag":"select","default":"auto",
		"outbounds":["auto","wl-auto",`+smartDirectTags+`,`+smartRelayTags+`]}`)
}

// TestNoSmartFailover checks that nothing refers to a missing group if one kind of host is absent.
func TestNoSmartFailover(t *testing.T) {
	for name, keep := range map[string][2]int{"only direct": {0, 6}, "only relays": {6, 9}} {
		s := newTestServer(t)
		s.useSmartTopology()
		s.source.catalog.Hosts = s.source.catalog.Hosts[keep[0]:keep[1]]
		if text := string(s.fetch("xray")); strings.Contains(text, "Smart_Auto_WL") {
			t.Errorf("%s: Xray has the smart profile", name)
		}
		if text := string(s.fetch("clash")); strings.Contains(text, "Smart-Fallback") || strings.Contains(text, "WL-Auto") {
			t.Errorf("%s: Clash has the smart groups", name)
		}
		if got, want := strings.Contains(string(s.fetch("singbox")), "wl-auto"), name == "only relays"; got != want {
			t.Errorf("%s: wl-auto is %t", name, got)
		}
	}
}
