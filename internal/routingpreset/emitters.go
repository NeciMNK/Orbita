package routingpreset

// This file translates a Preset into the rule syntax of each client family. All
// emitters use the same order, because clients apply the first match: direct
// traffic first, then the QUIC block. A direct QUIC connection is thus left
// alone; only QUIC that would enter the tunnel is refused.

import "strings"

// Outbound tags which every generated config must define.
const (
	TagDirect = "direct"
	TagBlock  = "block"

	clashDirect = "DIRECT" // built into Clash
	clashReject = "REJECT" // built into Clash
)

// localNetworks and localSuffixes are what DirectLocalDefault covers. The networks
// are spelled out instead of using "geoip:private", because Orbita must not
// depend on geodata files being present on the client.
var (
	localNetworks = []string{
		"10.0.0.0/8", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16",
		"224.0.0.0/4", "255.255.255.255/32",
	}
	localNetworks6 = []string{"::1/128", "fc00::/7", "fe80::/10", "ff00::/8"}
	localSuffixes  = []string{"localhost", "local", "lan", "internal", "home.arpa"}
)

// XrayRule is an entry of "routing.rules" in an Xray config. Exactly one of
// OutboundTag and BalancerTag is set.
type XrayRule struct {
	Type        string   `json:"type"`
	Domain      []string `json:"domain,omitempty"`
	IP          []string `json:"ip,omitempty"`
	Port        string   `json:"port,omitempty"`
	Network     string   `json:"network,omitempty"`
	Protocol    []string `json:"protocol,omitempty"`
	OutboundTag string   `json:"outboundTag,omitempty"`
	BalancerTag string   `json:"balancerTag,omitempty"`
}

// ToXrayRules returns the complete rule list of an Xray config. The last rule
// sends all remaining traffic to targetTag, which names a balancer if isBalancer
// is set and an outbound otherwise.
func ToXrayRules(preset Preset, targetTag string, isBalancer bool) []XrayRule {
	var rules []XrayRule
	if preset.DirectLocalDefault {
		networks := append(append([]string{}, localNetworks...), localNetworks6...)
		rules = append(rules, XrayRule{Type: "field", IP: networks, OutboundTag: TagDirect})
	}
	if domains := preset.directDomains(); len(domains) > 0 {
		for i, domain := range domains {
			// "domain:" matches the name and its subdomains. Without it Xray would
			// match any name that merely contains the text.
			domains[i] = "domain:" + domain
		}
		rules = append(rules, XrayRule{Type: "field", Domain: domains, OutboundTag: TagDirect})
	}
	if preset.BittorrentDirect {
		rules = append(rules, XrayRule{Type: "field", Protocol: []string{"bittorrent"}, OutboundTag: TagDirect})
	}
	if preset.BlockQUICUDP443 {
		rules = append(rules, XrayRule{Type: "field", Network: "udp", Port: "443", OutboundTag: TagBlock})
	}

	// Explicit instead of relying on the first outbound, which is the implicit
	// default but cannot be a balancer.
	rest := XrayRule{Type: "field", Network: "tcp,udp"}
	if isBalancer {
		rest.BalancerTag = targetTag
	} else {
		rest.OutboundTag = targetTag
	}
	return append(rules, rest)
}

// SingboxRule is an entry of "route.rules" in a Sing-box config (rule actions,
// Sing-box 1.11 and later).
type SingboxRule struct {
	Protocol     []string `json:"protocol,omitempty"`
	Network      string   `json:"network,omitempty"`
	Port         int      `json:"port,omitempty"`
	DomainSuffix []string `json:"domain_suffix,omitempty"`
	IPIsPrivate  bool     `json:"ip_is_private,omitempty"`
	Action       string   `json:"action"`
	Outbound     string   `json:"outbound,omitempty"`
}

// ToSingboxRules returns the rules of the preset. Unmatched traffic is left to
// "route.final". The protocol match needs a preceding "sniff" action.
func ToSingboxRules(preset Preset) []SingboxRule {
	rules := []SingboxRule{} // never null in JSON
	if preset.DirectLocalDefault {
		rules = append(rules, SingboxRule{IPIsPrivate: true, Action: "route", Outbound: TagDirect})
	}
	if domains := preset.directDomains(); len(domains) > 0 {
		rules = append(rules, SingboxRule{DomainSuffix: domains, Action: "route", Outbound: TagDirect})
	}
	if preset.BittorrentDirect {
		rules = append(rules, SingboxRule{Protocol: []string{"bittorrent"}, Action: "route", Outbound: TagDirect})
	}
	if preset.BlockQUICUDP443 {
		rules = append(rules, SingboxRule{Network: "udp", Port: 443, Action: "reject"})
	}
	return rules
}

// AppRouting is a routing profile that Happ and INCY import through a deep link. The field
// names, and booleans as text, are part of their documented format.
type AppRouting struct {
	Name           string   `json:"Name"`
	GlobalProxy    string   `json:"GlobalProxy"`
	DomainStrategy string   `json:"DomainStrategy"`
	DirectSites    []string `json:"DirectSites"`
	DirectIP       []string `json:"DirectIp"`
}

// ToAppRouting returns the direct routes of the preset under a profile name. The format has
// no rule for protocols and ports, so BitTorrent and QUIC follow the rest of the traffic.
func ToAppRouting(preset Preset, name string) AppRouting {
	out := AppRouting{Name: name, GlobalProxy: "true", DomainStrategy: "AsIs", DirectSites: []string{}, DirectIP: []string{}}
	for _, domain := range preset.directDomains() {
		out.DirectSites = append(out.DirectSites, "domain:"+domain)
	}
	if preset.DirectLocalDefault {
		out.DirectIP = append(append(out.DirectIP, localNetworks...), localNetworks6...)
	}
	return out
}

// ClashRule is one line of "rules" in a Clash/Mihomo config.
type ClashRule struct {
	Type    string // for example DOMAIN-SUFFIX
	Payload string // empty for MATCH
	Target  string // proxy, group or built-in policy
	// NoResolve keeps an IP rule from triggering a DNS lookup, which would reveal
	// every visited name to the local resolver.
	NoResolve bool
}

// String returns the comma-separated form that Clash parses.
func (r ClashRule) String() string {
	parts := []string{r.Type}
	if r.Payload != "" {
		parts = append(parts, r.Payload)
	}
	parts = append(parts, r.Target)
	if r.NoResolve {
		parts = append(parts, "no-resolve")
	}
	return strings.Join(parts, ",")
}

// ToClashRules returns the rules of the preset. The caller must append a MATCH
// rule for the remaining traffic.
func ToClashRules(preset Preset) []ClashRule {
	var rules []ClashRule
	if preset.DirectLocalDefault {
		for _, network := range localNetworks {
			rules = append(rules, ClashRule{Type: "IP-CIDR", Payload: network, Target: clashDirect, NoResolve: true})
		}
		for _, network := range localNetworks6 {
			rules = append(rules, ClashRule{Type: "IP-CIDR6", Payload: network, Target: clashDirect, NoResolve: true})
		}
	}
	for _, domain := range preset.directDomains() {
		rules = append(rules, ClashRule{Type: "DOMAIN-SUFFIX", Payload: domain, Target: clashDirect})
	}
	if preset.BittorrentDirect {
		// Clash cannot detect the protocol. The conventional ports are the best
		// approximation and miss clients that use random ones.
		rules = append(rules, ClashRule{Type: "DST-PORT", Payload: "6881-6889", Target: clashDirect})
	}
	if preset.BlockQUICUDP443 {
		rules = append(rules, ClashRule{Type: "AND", Payload: "((NETWORK,UDP),(DST-PORT,443))", Target: clashReject})
	}
	return rules
}
