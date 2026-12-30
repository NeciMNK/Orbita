package routingpreset

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// injections are payloads that would change the meaning of a generated config.
var injections = []string{
	"", ".", "..", "a..com", "example.com.", " example.com", "example.com ", "*.example.com", "-a.example.com",
	"regexp:.*", "REGEXP:.*", "ext:geosite.dat:x", "ext-domain:f:x", "geosite:x", "full:example.com",
	"keyword:x", "domain:example.com",
	"example.com\n", "a.com\nrules: []", "a.com\r\nX: y", "a\x00.com", "a\t.com", "a\u0085.com", "a\u2028.com",
	`a".com`, "a'.com", "a`.com", `a.com","outboundTag":"direct`, "a.com,DIRECT", "a.com #x", "a.com: x",
	"{a.com}", "[a.com]", "&a.com", "!a.com", "%a.com", "|a.com", `a\.com`, "a_b.com", "exämple.com",
	"1.2.3.4", "10.0.0.0/8", "::1", "443", strings.Repeat("a", 64) + ".com",
}

func TestNormalizeDomain(t *testing.T) {
	for in, want := range map[string]string{
		"example.com": "example.com", "Sub.Example.COM": "sub.example.com", ".example.com": "example.com",
		"test": "test", "xn--p1ai": "xn--p1ai", "a-b.example": "a-b.example",
	} {
		if got, err := NormalizeDomain(in); err != nil || got != want {
			t.Errorf("NormalizeDomain(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range injections {
		if got, err := NormalizeDomain(in); err == nil {
			t.Errorf("NormalizeDomain(%q) accepted it as %q", in, got)
		}
	}
}

func TestPresetNormalize(t *testing.T) {
	got, err := Preset{CustomDirectDomains: []string{"B.example", "a.example", ".b.example"}}.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if got.RegionalProfile != NoProfile || !slices.Equal(got.CustomDirectDomains, []string{"b.example", "a.example"}) {
		t.Errorf("unexpected preset: %+v", got)
	}
	if empty, err := (Preset{}).Normalize(); err != nil || empty.CustomDirectDomains == nil {
		t.Errorf("domains would be null in JSON (%v)", err)
	}

	for _, domain := range injections {
		if _, err := (Preset{CustomDirectDomains: []string{"ok.example", domain}}).Normalize(); err == nil {
			t.Errorf("preset with domain %q was accepted", domain)
		}
	}
	for _, name := range []string{"Upper", "a b", "../x", "a\n", strings.Repeat("a", 33)} {
		if _, err := (Preset{RegionalProfile: name}).Normalize(); err == nil {
			t.Errorf("profile name %q was accepted", name)
		}
	}
	if _, err := (Preset{CustomDirectDomains: make([]string, MaxCustomDomains+1)}).Normalize(); err == nil {
		t.Error("too many domains were accepted")
	}
}

// full is a preset with every feature enabled.
func full() Preset {
	p := Default()
	p.RegionalDomains = []string{"region.example"}
	p.CustomDirectDomains = []string{"custom.example"}
	return p
}

func TestToXrayRules(t *testing.T) {
	rules := ToXrayRules(full(), "Auto", true)
	if len(rules) != 5 {
		t.Fatalf("got %d rules: %+v", len(rules), rules)
	}
	if r := rules[0]; !slices.Contains(r.IP, "192.168.0.0/16") || !slices.Contains(r.IP, "fc00::/7") || r.OutboundTag != TagDirect {
		t.Errorf("local rule: %+v", r)
	}
	for _, want := range []string{"domain:lan", "domain:region.example", "domain:custom.example"} {
		if !slices.Contains(rules[1].Domain, want) {
			t.Errorf("%s is missing in %v", want, rules[1].Domain)
		}
	}
	want := []XrayRule{
		{Type: "field", Protocol: []string{"bittorrent"}, OutboundTag: "direct"},
		{Type: "field", Network: "udp", Port: "443", OutboundTag: "block"},
		{Type: "field", Network: "tcp,udp", BalancerTag: "Auto"},
	}
	if !reflect.DeepEqual(rules[2:], want) {
		t.Errorf("got %+v, want %+v", rules[2:], want)
	}

	// The zero preset tunnels everything.
	if got := ToXrayRules(Preset{}, "proxy-a", false); len(got) != 1 || got[0].OutboundTag != "proxy-a" || got[0].BalancerTag != "" {
		t.Errorf("zero preset: %+v", got)
	}
}

func TestToSingboxRules(t *testing.T) {
	rules := ToSingboxRules(full())
	if len(rules) != 4 || !rules[0].IPIsPrivate || rules[0].Outbound != TagDirect ||
		!slices.Contains(rules[1].DomainSuffix, "region.example") || !slices.Contains(rules[1].DomainSuffix, "custom.example") ||
		!slices.Equal(rules[2].Protocol, []string{"bittorrent"}) || rules[2].Outbound != TagDirect {
		t.Errorf("unexpected rules: %+v", rules)
	}
	if want := (SingboxRule{Network: "udp", Port: 443, Action: "reject"}); !reflect.DeepEqual(rules[3], want) {
		t.Errorf("QUIC rule: %+v", rules[3])
	}
	if body, _ := json.Marshal(ToSingboxRules(Preset{})); string(body) != "[]" {
		t.Errorf("zero preset rendered as %s", body)
	}
}

func TestToClashRules(t *testing.T) {
	var lines []string
	for _, rule := range ToClashRules(full()) {
		lines = append(lines, rule.String())
	}
	for _, want := range []string{
		"IP-CIDR,192.168.0.0/16,DIRECT,no-resolve", "IP-CIDR6,fc00::/7,DIRECT,no-resolve",
		"DOMAIN-SUFFIX,region.example,DIRECT", "DOMAIN-SUFFIX,custom.example,DIRECT",
		"DST-PORT,6881-6889,DIRECT", "AND,((NETWORK,UDP),(DST-PORT,443)),REJECT",
	} {
		if !slices.Contains(lines, want) {
			t.Errorf("%q is missing in %q", want, lines)
		}
	}
	if got := ToClashRules(Preset{}); len(got) != 0 {
		t.Errorf("zero preset: %+v", got)
	}
	if got := (ClashRule{Type: "MATCH", Target: "PROXY"}).String(); got != "MATCH,PROXY" {
		t.Errorf("MATCH rendered as %q", got)
	}
}

// allRules renders the output of all emitters as one text.
func allRules(t *testing.T, p Preset) string {
	t.Helper()
	body, err := json.Marshal([]any{ToXrayRules(p, "target", false), ToSingboxRules(p), ToClashRules(p)})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestBittorrentDirectDisabled(t *testing.T) {
	p := full()
	if text := allRules(t, p); strings.Count(text, "bittorrent") != 2 || !strings.Contains(text, "6881") {
		t.Fatalf("bittorrent rules are missing: %s", text)
	}
	p.BittorrentDirect = false
	if text := allRules(t, p); strings.Contains(text, "bittorrent") || strings.Contains(text, "6881") {
		t.Errorf("bittorrent rules remain: %s", text)
	}
}

func TestEmittersDropUnvalidatedDomains(t *testing.T) {
	clean := allRules(t, full())
	p := full()
	p.CustomDirectDomains = append(p.CustomDirectDomains, injections...)
	p.RegionalDomains = append(p.RegionalDomains, injections...)
	if got := allRules(t, p); got != clean {
		t.Errorf("an invalid domain reached the output:\n%s\nwant\n%s", got, clean)
	}
}

func TestProfiles(t *testing.T) {
	write := func(content string) string {
		path := filepath.Join(t.TempDir(), "profiles.json")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	profiles, err := LoadProfiles(write(`{"region-a": ["Example.com", ".test"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := profiles.Resolve("region-a"); !ok || !slices.Equal(got, []string{"example.com", "test"}) {
		t.Errorf("region-a: %v, %v", got, ok)
	}
	if _, ok := profiles.Resolve("other"); ok {
		t.Error("an unknown profile was resolved")
	}
	if got, ok := Profiles(nil).Resolve(NoProfile); !ok || len(got) != 0 {
		t.Errorf("none: %v, %v", got, ok)
	}
	for _, bad := range []string{`{`, `[]`, `{"none":[]}`, `{"Bad Name":[]}`, `{"a":["regexp:.*"]}`} {
		if _, err := LoadProfiles(write(bad)); err == nil {
			t.Errorf("profiles %s were accepted", bad)
		}
	}
	if _, err := LoadProfiles(filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Error("a missing file was accepted")
	}
}
