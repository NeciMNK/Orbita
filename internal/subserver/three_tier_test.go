package subserver

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// useThreeTiers puts two transit relays in front of useSmartTopology. Only T1 has a target: D2.
func (s *testServer) useThreeTiers() {
	s.useSmartTopology()
	var transits []Host
	for i := 1; i <= 2; i++ {
		h := newHost(fmt.Sprintf("t%d", i), fmt.Sprintf("T%d", i), fmt.Sprintf("t%d.example.net", i), false, realityInbound(s.t, "vless", "tcp"))
		h.IsTransitRelay = true
		transits = append(transits, h)
	}
	transits[0].DecoyHostID = "d2"
	s.source.catalog.Hosts = append(transits, s.source.catalog.Hosts...)
}

// keepTiers removes the hosts of all other tiers: "t", "d" and "r" are the first letters of the IDs.
func (s *testServer) keepTiers(tiers string) {
	s.source.catalog.Hosts = slices.DeleteFunc(s.source.catalog.Hosts, func(h Host) bool {
		return !strings.Contains(tiers, h.ID[:1])
	})
}

const smartTransitTags = `"proxy-transit-t1","proxy-transit-t2"`

func remarks(profiles []any) []string {
	var out []string
	for _, p := range profiles {
		out = append(out, p.(object)["remarks"].(string))
	}
	return out
}

func outboundTags(profile object) []any {
	var tags []any
	for _, out := range profile["outbounds"].([]any) {
		tags = append(tags, out.(object)["tag"])
	}
	return tags
}

func TestThreeTiersXray(t *testing.T) {
	s := newTestServer(t)
	s.useThreeTiers()
	profiles := decode[[]any](t, s.fetch("xray"))
	want := []string{
		"Smart_Auto_WL", "Auto_Balancer", "Transit D2", "T2", "D1", "D2", "D3", "D4", "D5", "D6",
		"WL_Balancer R1", "WL_Balancer R2", "WL_Balancer R3",
	}
	if got := remarks(profiles); !slices.Equal(got, want) {
		t.Errorf("got profiles %q, want %q", got, want)
	}

	smart := byField(t, profiles, "remarks", "Smart_Auto_WL")
	wantJSON(t, "outbounds", outboundTags(smart), `[`+smartTransitTags+`,`+smartDirectTags+`,`+smartRelayTags+`,"direct","block"]`)
	wantJSON(t, "balancers", smart["routing"].(object)["balancers"], `[{
		"tag":"Smart_Auto_WL","selector":["proxy-transit-","proxy-direct-","proxy-wl-"],"fallbackTag":"proxy-wl-r1",
		"strategy":{"type":"leastLoad","settings":{"expected":1,"maxRTT":"3s","tolerance":0.2,"costs":[
			{"regexp":true,"match":"^proxy-transit-","value":0},
			{"regexp":true,"match":"^proxy-direct-","value":100},
			{"regexp":true,"match":"^proxy-wl-","value":10000}]}}}]`)
	wantJSON(t, "observatory", smart["burstObservatory"], `{"subjectSelector":["proxy-transit-","proxy-direct-","proxy-wl-"],
		"pingConfig":{"destination":"https://www.gstatic.com/generate_204","interval":"20s","sampling":2,"timeout":"4s"}}`)

	// Picking the country D2 by hand still prefers the transit relay that leads there.
	pair := byField(t, profiles, "remarks", "Transit D2")
	wantJSON(t, "pair outbounds", outboundTags(pair), `["proxy-transit-t1","proxy-direct-d2","direct","block"]`)
	routing := pair["routing"].(object)
	wantJSON(t, "pair balancers", routing["balancers"], `[{
		"tag":"Transit_Balancer","selector":["proxy-transit-t1","proxy-direct-d2"],"fallbackTag":"proxy-transit-t1",
		"strategy":{"type":"leastLoad","settings":{"expected":1,"maxRTT":"3s","tolerance":0.2,"costs":[
			{"regexp":true,"match":"^proxy-transit-","value":0},
			{"regexp":true,"match":"^proxy-direct-","value":100}]}}}]`)
	wantJSON(t, "pair subjects", pair["burstObservatory"].(object)["subjectSelector"], `["proxy-transit-t1","proxy-direct-d2"]`)
	rules := routing["rules"].([]any)
	wantJSON(t, "last pair rule", rules[len(rules)-1], `{"type":"field","network":"tcp,udp","balancerTag":"Transit_Balancer"}`)

	// The other groups must not pick up a transit relay.
	wantJSON(t, "auto", outboundTags(byField(t, profiles, "remarks", "Auto_Balancer")), `[`+smartDirectTags+`,"direct","block"]`)
	wantJSON(t, "single", outboundTags(byField(t, profiles, "remarks", "D2")), `["proxy-direct-d2","direct","block"]`)
}

func TestThreeTiersClash(t *testing.T) {
	s := newTestServer(t)
	s.useThreeTiers()
	text := string(s.fetch("clash"))
	group := func(name, kind string, interval int, lazy string, members ...string) string {
		out := fmt.Sprintf("  - name: %q\n    type: %q\n    proxies:\n", name, kind)
		for _, m := range members {
			out += fmt.Sprintf("      - %q\n", m)
		}
		return out + fmt.Sprintf("    url: %q\n    interval: %d\n", probeURL, interval) + lazy
	}
	const eager = "    lazy: false\n"
	directs := []string{"proxy-direct-d1", "proxy-direct-d2", "proxy-direct-d3", "proxy-direct-d4", "proxy-direct-d5", "proxy-direct-d6"}
	relays := []string{"proxy-wl-r1", "proxy-wl-r2", "proxy-wl-r3"}
	transits := []string{"proxy-transit-t1", "proxy-transit-t2"}
	selector := "  - name: \"PROXY\"\n    type: \"select\"\n    proxies:\n"
	for _, name := range slices.Concat(
		[]string{"Smart-Fallback", "Transit-Auto", "Auto", "Fallback-t1", "Fallback-r1", "Fallback-r2", "Fallback-r3"},
		transits, directs, relays,
	) {
		selector += fmt.Sprintf("      - %q\n", name)
	}
	for _, want := range []string{
		selector + "  - name:", // nothing else is in the selector
		group("Transit-Auto", "url-test", 20, eager, transits...),
		group("Auto", "url-test", 180, "", directs...),
		group("WL-Auto", "url-test", 20, eager, relays...),
		group("Smart-Fallback", "fallback", 20, eager, "Transit-Auto", "Auto", "WL-Auto"),
		group("Fallback-t1", "fallback", 20, eager, "proxy-transit-t1", "proxy-direct-d2"),
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing:\n%s\nin\n%s", want, text)
		}
	}
	if strings.Contains(text, "Fallback-t2") {
		t.Error("a transit relay without a target has a fallback group")
	}
}

func TestThreeTiersSingbox(t *testing.T) {
	s := newTestServer(t)
	s.useThreeTiers()
	outbounds := decode[object](t, s.fetch("singbox"))["outbounds"]
	wantJSON(t, "transits", byField(t, outbounds, "tag", "transit-auto"), `{"type":"urltest","tag":"transit-auto",
		"outbounds":[`+smartTransitTags+`],"url":"https://www.gstatic.com/generate_204","interval":"20s"}`)
	wantJSON(t, "directs", byField(t, outbounds, "tag", "auto")["outbounds"], `[`+smartDirectTags+`]`)
	wantJSON(t, "relays", byField(t, outbounds, "tag", "wl-auto")["outbounds"], `[`+smartRelayTags+`]`)
	wantJSON(t, "selector", byField(t, outbounds, "tag", "select"), `{"type":"selector","tag":"select","default":"transit-auto",
		"outbounds":["transit-auto","auto","wl-auto",`+smartTransitTags+`,`+smartDirectTags+`,`+smartRelayTags+`]}`)
	byField(t, outbounds, "tag", "proxy-transit-t2")
}

func TestThreeTiersURI(t *testing.T) {
	s := newTestServer(t)
	s.useThreeTiers()
	names := uriNames(t, s.fetch("uri"))
	if len(names) != 12 || !strings.HasPrefix(names[0], "t1.example.net ") || !strings.HasPrefix(names[11], "r3.example.net ") {
		t.Errorf("unexpected links: %q", names)
	}
}

// TestTierSubsets checks the groups if a tier is empty. Each name must exist if it is used.
func TestTierSubsets(t *testing.T) {
	for tiers, want := range map[string]struct{ smart, fallback, clash string }{
		"td": {"Smart_Auto", "proxy-transit-t1", `["Transit-Auto" "Auto"]`},
		"tr": {"Smart_Auto_WL", "proxy-wl-r1", `["Transit-Auto" "WL-Auto"]`},
		"dr": {"Smart_Auto_WL", "proxy-wl-r1", `["Auto" "WL-Auto"]`},
		"t":  {},
	} {
		s := newTestServer(t)
		s.useThreeTiers()
		s.keepTiers(tiers)
		profiles, clash := decode[[]any](t, s.fetch("xray")), string(s.fetch("clash"))
		if want.smart == "" {
			if got := remarks(profiles); !slices.Equal(got, []string{"T1", "T2"}) { // the target is gone
				t.Errorf("%s: got profiles %q", tiers, got)
			}
			if strings.Contains(clash, "allback") || !strings.Contains(clash, "Transit-Auto") {
				t.Errorf("%s: unexpected Clash config:\n%s", tiers, clash)
			}
			continue
		}
		balancer := byField(t, profiles, "remarks", want.smart)["routing"].(object)["balancers"].([]any)[0].(object)
		if balancer["tag"] != want.smart || balancer["fallbackTag"] != want.fallback || len(balancer["selector"].([]any)) != 2 {
			t.Errorf("%s: unexpected balancer %v", tiers, balancer)
		}
		_, rest, _ := strings.Cut(clash, "  - name: \"Smart-Fallback\"\n    type: \"fallback\"\n    proxies:\n")
		members, _, _ := strings.Cut(rest, "    url:")
		if got := fmt.Sprintf("%q", strings.Fields(strings.NewReplacer("- ", "", `"`, "").Replace(members))); got != want.clash {
			t.Errorf("%s: Smart-Fallback has %s, want %s", tiers, got, want.clash)
		}
	}
}

// TestTransitNames checks relays with the same target, whose profiles need distinct names.
func TestTransitNames(t *testing.T) {
	s := newTestServer(t)
	s.useThreeTiers()
	s.source.catalog.Hosts[1].DecoyHostID = "d2"
	got := remarks(decode[[]any](t, s.fetch("xray")))
	if !slices.Contains(got, "Transit D2") || !slices.Contains(got, "Transit D2 2") {
		t.Errorf("got profiles %q", got)
	}
	if name := smartName(Host{CountryCode: "DE", IsTransitRelay: true}, map[string]int{}); name != "🇩🇪 DE · Transit" {
		t.Errorf("got name %q", name)
	}
}
