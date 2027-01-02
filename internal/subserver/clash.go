package subserver

import (
	"bytes"
	"fmt"
	"slices"
	"strconv"

	"github.com/NeciMNK/orbita/internal/routingpreset"
)

// Names of the groups in Clash configs. Host names start with "proxy-" and cannot
// collide with them.
const (
	clashSelector       = "PROXY"
	clashAuto           = "Auto"
	clashTransitAuto    = "Transit-Auto"
	clashRelayAuto      = "WL-Auto"
	clashSmart          = "Smart-Fallback"
	clashAI             = "AI"
	clashFallbackPrefix = "Fallback-"
)

// yamlField is one entry of a yamlMap. Keys are always constants of this file.
type yamlField struct {
	key   string
	value any
}

// yamlMap is a mapping with a fixed key order, which makes the output deterministic.
type yamlMap []yamlField

// writeYAML writes a value in block style. It supports exactly the types used below
// and panics on others, which would be a programming error.
//
// The writer exists because Orbita uses no YAML dependency here. It is safe because
// it is minimal: every string is written as a quoted scalar, so no value can
// introduce a key, a comment, an anchor or a tag, or change its type.
func writeYAML(b *bytes.Buffer, value any, indent int) {
	pad := func() {
		b.WriteByte('\n')
		for range indent {
			b.WriteString("  ")
		}
	}
	switch v := value.(type) {
	case string:
		writeYAMLString(b, v)
	case int:
		b.WriteString(strconv.Itoa(v))
	case bool:
		b.WriteString(strconv.FormatBool(v))
	case yamlMap:
		for i, field := range v {
			// The first key of a list item continues the line of its dash.
			if i > 0 || !bytes.HasSuffix(b.Bytes(), []byte("- ")) && b.Len() > 0 {
				pad()
			}
			b.WriteString(field.key + ":")
			switch field.value.(type) {
			case yamlMap, []any:
				writeYAML(b, field.value, indent+1)
			default:
				b.WriteByte(' ')
				writeYAML(b, field.value, indent+1)
			}
		}
	case []any:
		if len(v) == 0 {
			b.WriteString(" []") // nothing at all would mean null
			return
		}
		for _, item := range v {
			pad()
			b.WriteString("- ")
			writeYAML(b, item, indent+1)
		}
	default:
		panic(fmt.Sprintf("subserver: YAML type %T is not supported", value))
	}
}

// writeYAMLString writes a double-quoted scalar. Besides the quote and backslash it
// escapes everything outside of YAML's printable set, and the Unicode line
// separators, which YAML 1.1 parsers treat as line breaks.
func writeYAMLString(b *bytes.Buffer, s string) {
	b.WriteByte('"')
	for _, r := range s { // invalid UTF-8 becomes U+FFFD
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20 || r >= 0x7f && r < 0xa0 || r == 0x2028 || r == 0x2029 || r == 0xfeff || r == 0xfffe || r == 0xffff:
			fmt.Fprintf(b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
}

// yamlList converts strings to a YAML sequence.
func yamlList(items []string) []any {
	out := make([]any, len(items))
	for i, item := range items {
		out[i] = item
	}
	return out
}

func newClashProxy(n *node) yamlMap {
	if n.protocol == "shadowsocks" {
		return yamlMap{
			{"name", n.label()}, {"type", "ss"}, {"server", n.address}, {"port", n.port},
			{"udp", !n.tcpOnly}, {"cipher", n.cipher}, {"password", n.credential},
		}
	}
	network := n.network
	if network == "httpupgrade" {
		network = "ws" // for Clash, HTTPUpgrade is an option of WebSocket
	}
	proxy := yamlMap{
		{"name", n.label()}, {"type", n.protocol}, {"server", n.address}, {"port", n.port},
		{"udp", true}, {"network", network},
	}
	if n.security != "none" {
		proxy = append(proxy, yamlField{"client-fingerprint", n.fingerprint})
	}
	if n.protocol == "trojan" {
		// Trojan always uses TLS and names the SNI field differently.
		proxy = append(proxy, yamlField{"password", n.credential}, yamlField{"sni", n.sni})
	} else {
		proxy = append(proxy, yamlField{"uuid", n.credential}, yamlField{"tls", n.security != "none"})
		if n.security != "none" {
			proxy = append(proxy, yamlField{"servername", n.sni})
		}
		if n.protocol == "vmess" {
			proxy = append(proxy, yamlField{"alterId", 0}, yamlField{"cipher", n.cipher})
		}
		if n.flow != "" {
			proxy = append(proxy, yamlField{"flow", n.flow})
		}
		if n.encryption != "" {
			proxy = append(proxy, yamlField{"encryption", n.encryption})
		}
	}
	if len(n.alpn) > 0 {
		proxy = append(proxy, yamlField{"alpn", yamlList(n.alpn)})
	}
	if n.security == "reality" {
		proxy = append(proxy, yamlField{"reality-opts", yamlMap{{"public-key", n.publicKey}, {"short-id", n.shortID}}})
	}
	switch n.network {
	case "ws", "httpupgrade":
		opts := yamlMap{{"path", n.wsPath}}
		if n.wsHost != "" {
			opts = append(opts, yamlField{"headers", yamlMap{{"Host", n.wsHost}}})
		}
		if n.network == "httpupgrade" {
			opts = append(opts, yamlField{"v2ray-http-upgrade", true})
		}
		proxy = append(proxy, yamlField{"ws-opts", opts})
	case "grpc":
		proxy = append(proxy, yamlField{"grpc-opts", yamlMap{{"grpc-service-name", n.serviceName}}})
	}
	return proxy
}

// renderClash returns a config for Mihomo and compatible clients. XHTTP hosts are left
// out for portability across client versions, and mKCP hosts because Clash lacks the transport.
//
// Every relay gets a native fallback group of its decoy and itself. Clash uses the
// first member that passes the health check, which gives the behavior of WL_Balancer:
// direct while possible, relay during filtering, and back afterwards. A transit relay with a
// target gets such a group too, in the opposite order. Smart-Fallback does the same for all
// hosts at once: the fastest transit relay, else the fastest direct host, else the fastest
// allowlist relay. It comes first in the selector and thus is the default of new users.
func renderClash(full plan) ([]byte, error) {
	p := full.portable().only(endpoint.clashUsable)
	if p.tiers() == 0 {
		return nil, errNoHosts
	}
	var proxies, groups []any
	var directNames, relayNames, choices, smart []string
	for _, n := range p.transits {
		proxies = append(proxies, newClashProxy(n))
	}
	if len(p.transits) > 0 {
		choices, smart = append(choices, clashTransitAuto), append(smart, clashTransitAuto)
		groups = append(groups, yamlMap{
			{"name", clashTransitAuto}, {"type", "url-test"}, {"proxies", yamlList(labels(p.transits))},
			{"url", probeURL}, {"interval", 20}, {"lazy", false},
		})
	}
	for _, n := range p.directs {
		proxies = append(proxies, newClashProxy(n))
		directNames = append(directNames, n.label())
	}
	if len(directNames) > 0 {
		choices, smart = append(choices, clashAuto), append(smart, clashAuto)
		groups = append(groups, yamlMap{
			{"name", clashAuto}, {"type", "url-test"}, {"proxies", yamlList(labels(p.auto()))},
			{"url", probeURL}, {"interval", 180},
		})
	}
	// Relays on their own need no group: there is nothing to fall back from.
	if len(p.relays) > 0 && p.tiers() > 1 {
		smart = append(smart, clashRelayAuto)
		groups = append(groups, yamlMap{
			{"name", clashRelayAuto}, {"type", "url-test"}, {"proxies", yamlList(labels(p.relays))},
			{"url", probeURL}, {"interval", 20},
			// A relay must be known to work before it is needed; see the fallback groups below.
			{"lazy", false},
		})
	}
	if p.tiers() > 1 {
		choices = append([]string{clashSmart}, choices...)
		groups = append(groups, yamlMap{
			{"name", clashSmart}, {"type", "fallback"}, {"proxies", yamlList(smart)},
			{"url", probeURL}, {"interval", 20}, {"lazy", false},
		})
	}
	pinned := p.aiPinned()
	if len(pinned) > 0 {
		// If the pinned host cannot be reached, connect through any other. The nodes apply the
		// pin as well, so AI traffic still leaves at the pinned exit.
		groups = append(groups, yamlMap{
			{"name", clashAI}, {"type", "fallback"}, {"proxies", yamlList(append(labels(pinned), clashSelector))},
			{"url", probeURL}, {"interval", 180},
		})
	}
	for _, transit := range p.transits {
		if target := p.target(transit); target != nil {
			name := clashFallbackPrefix + transit.slug
			choices = append(choices, name)
			groups = append(groups, yamlMap{
				{"name", name}, {"type", "fallback"}, {"proxies", yamlList([]string{transit.label(), target.label()})},
				{"url", probeURL}, {"interval", 20}, {"lazy", false},
			})
		}
	}
	for _, relay := range p.relays {
		proxies = append(proxies, newClashProxy(relay))
		relayNames = append(relayNames, relay.label())
		if decoy := p.decoy(relay); decoy != nil {
			name := clashFallbackPrefix + relay.slug
			choices = append(choices, name)
			groups = append(groups, yamlMap{
				{"name", name}, {"type", "fallback"}, {"proxies", yamlList([]string{decoy.label(), relay.label()})},
				{"url", probeURL}, {"interval", 20},
				// By default Clash probes only groups in use. Probing always means that
				// the state is already known when the user switches to the group.
				{"lazy", false},
			})
		}
	}
	choices = slices.Concat(choices, labels(p.transits), directNames, relayNames)
	selector := yamlMap{{"name", clashSelector}, {"type", "select"}, {"proxies", yamlList(choices)}}

	var rules []any
	for _, rule := range routingpreset.ToClashRules(p.preset) {
		rules = append(rules, rule.String())
	}
	if len(pinned) > 0 {
		for _, domain := range p.aiDomains {
			rules = append(rules, routingpreset.ClashRule{Type: "DOMAIN-SUFFIX", Payload: domain, Target: clashAI}.String())
		}
	}
	rules = append(rules, routingpreset.ClashRule{Type: "MATCH", Target: clashSelector}.String())

	var b bytes.Buffer
	writeYAML(&b, yamlMap{
		{"mixed-port", 7890}, {"allow-lan", false}, {"mode", "rule"}, {"log-level", "warning"},
		{"proxies", proxies}, {"proxy-groups", append([]any{selector}, groups...)}, {"rules", rules},
	}, 0)
	b.WriteByte('\n')
	return b.Bytes(), nil
}
