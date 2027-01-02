package subserver

// This file turns hosts into a plan: the format-independent list of rendered
// endpoints from which all serializers work.

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/NeciMNK/orbita/internal/pqcrypto"
	"github.com/NeciMNK/orbita/internal/protocol"
	"github.com/NeciMNK/orbita/internal/routingpreset"
)

// Shared values of the client-side failover, from spec/features/allowlist-bypass.md.
const (
	// probeURL is requested through each outbound. HTTPS matters: filtering
	// middleboxes can fake a plain HTTP answer, but not one over TLS.
	probeURL = "https://www.gstatic.com/generate_204"

	autoBalancerTag = "Auto_Balancer"
	wlBalancerTag   = "WL_Balancer"
	aiBalancerTag   = "AI_Balancer"
	// The smart tags name the profile over all tiers, too: with and without allowlist relays.
	smartWLBalancerTag = "Smart_Auto_WL"
	smartBalancerTag   = "Smart_Auto"
	// transitBalancerTag belongs to the profile of one transit relay and its target.
	transitBalancerTag = "Transit_Balancer"

	// The tag prefixes keep the traffic classes apart. The balancer cost rules match them,
	// so no prefix may be the beginning of another one.
	transitPrefix = "proxy-transit-"
	directPrefix  = "proxy-direct-"
	relayPrefix   = "proxy-wl-"
	decoyPrefix   = "proxy-decoy-"
	aiPrefix      = "proxy-ai-"
)

// errNoHosts means that no host can be used in the requested format.
var errNoHosts = errors.New("no usable host for this subscription format")

// Host is an enabled client endpoint as delivered by a Source.
type Host struct {
	protocol.Host
	Weight int
	// LoadScore is the load of the exit node from 0 (idle) to 1 (saturated).
	LoadScore float64
	// IsTransitRelay marks a permanent transit relay, which is preferred to direct hosts while
	// it answers, so that their addresses stay out of sight. It excludes IsWhitelistRelay.
	IsTransitRelay bool
	// DecoyHostID names the direct host paired with a relay. If it is empty or unusable, an
	// allowlist relay gets another direct host, and a transit relay gets none.
	DecoyHostID string
	// CountryCode and Role describe the exit node and give the entry its name. Without a
	// country the entry keeps the name of the host.
	CountryCode string // ISO 3166-1 alpha-2, upper case
	Role        string // of the exit node, such as "direct" or "gaming"
	// Offline tells that the exit node is down. The host stays in the list, because the
	// panel may be wrong, but the auto-selector avoids it.
	Offline bool
	// EdgePort is the public port if Nginx fronts the exit node: 443, or 80 for a path that is
	// offered without TLS (EdgePlainHTTP). It replaces Host.Port, because the inbound then listens
	// on loopback only. 0 means that clients connect to Host.Port.
	EdgePort      int
	EdgePlainHTTP bool
}

// node is one host rendered for one user.
type node struct {
	id       string // database ID, only for matching DecoyHostID and logging
	exitNode string // database ID of the exit node, only for choosing a decoy
	decoyID  string
	weight   float64

	offline bool

	slug   string
	remark string // display name
	named  bool   // whether remark was generated from country and role
	xray   map[string]any
	uri    string
	endpoint
}

// tag returns the outbound tag of the node outside of WL_Balancer profiles.
func (n *node) tag() string {
	switch {
	case n.transit:
		return transitPrefix + n.slug
	case n.relay:
		return relayPrefix + n.slug
	}
	return directPrefix + n.slug
}

// label returns the name of the node in formats that show outbound tags to the user.
// Generated names are unique and contain a character that no other tag has.
func (n *node) label() string {
	if n.named {
		return n.remark
	}
	return n.tag()
}

// labels returns the label of each node.
func labels(nodes []*node) []string {
	out := make([]string, len(nodes))
	for i, n := range nodes {
		out[i] = n.label()
	}
	return out
}

// xrayOutbound returns a copy of the Xray outbound under another tag.
func (n *node) xrayOutbound(tag string) map[string]any {
	out := make(map[string]any, len(n.xray))
	for k, v := range n.xray {
		out[k] = v
	}
	out["tag"] = tag
	return out
}

// plan holds the hosts of one subscription in three tiers. Transit relays come first, because
// they hide the addresses of the direct hosts. Allowlist relays come last, because their
// traffic is expensive and must only be used when the other paths fail.
type plan struct {
	transits []*node
	directs  []*node
	relays   []*node // allowlist relays
	preset   routingpreset.Preset

	pins      ExitPins
	aiDomains []string // of pins, canonical
	external  []string // see Catalog.ExternalLinks
}

// tiers returns the number of tiers that have a host. Failover needs at least two.
func (p plan) tiers() int {
	count := 0
	for _, tier := range [][]*node{p.transits, p.directs, p.relays} {
		if len(tier) > 0 {
			count++
		}
	}
	return count
}

// auto returns the direct hosts for automatic selection. A user pinned to an exit gets only
// the hosts of that exit, if there are any: every other one would be a detour, because the
// nodes send the traffic there anyway. Otherwise hosts with a dead exit are left out unless
// all are dead, in which case the panel is probably mistaken. The result is empty only if
// there is no direct host.
func (p plan) auto() []*node {
	if pinned := p.withExit(p.pins.NodeID); len(pinned) > 0 {
		return pinned
	}
	var online []*node
	for _, n := range p.directs {
		if !n.offline {
			online = append(online, n)
		}
	}
	if len(online) > 0 {
		return online
	}
	return p.directs
}

// aiPinned returns the direct hosts to which the AI domains are pinned.
func (p plan) aiPinned() []*node {
	if len(p.aiDomains) == 0 {
		return nil
	}
	return p.withExit(p.pins.AINodeID)
}

// withExit returns the direct hosts of an exit node.
func (p plan) withExit(nodeID string) []*node {
	var out []*node
	for _, n := range p.directs {
		if nodeID != "" && n.exitNode == nodeID {
			out = append(out, n)
		}
	}
	return out
}

// endpoint holds the connection parameters in a neutral form for formats that the
// protocol drivers do not render themselves.
type endpoint struct {
	relay       bool   // allowlist relay
	transit     bool   // permanent transit relay
	protocol    string // "vless", "vmess", "trojan" or "shadowsocks"
	address     string
	port        int
	credential  string // UUID of VLESS and VMess, else the password
	flow        string
	encryption  string // VLESS encryption; empty if off
	cipher      string // of VMess and Shadowsocks
	tcpOnly     bool   // Shadowsocks without UDP
	network     string // "tcp", "ws", "xhttp", "grpc", "httpupgrade" or "kcp"
	security    string // "tls", "reality" or "none"
	sni         string
	fingerprint string
	alpn        []string
	publicKey   string
	shortID     string
	wsPath      string // of WebSocket and HTTPUpgrade
	wsHost      string // likewise; empty means the address
	serviceName string // of gRPC
}

// parseEndpoint reads the parameters back from a client outbound rendered by the
// driver. The driver thus stays the only place that decides about SNI, short ID,
// ALPN and flow, and all formats agree with each other.
func parseEndpoint(raw json.RawMessage) (endpoint, error) {
	var doc struct {
		Protocol string `json:"protocol"`
		Settings struct {
			VNext []struct {
				Address string `json:"address"`
				Port    int    `json:"port"`
				Users   []struct {
					ID         string `json:"id"`
					Flow       string `json:"flow"`
					Encryption string `json:"encryption"`
					Security   string `json:"security"`
				} `json:"users"`
			} `json:"vnext"`
			Servers []struct {
				Address  string `json:"address"`
				Port     int    `json:"port"`
				Password string `json:"password"`
				Method   string `json:"method"`
			} `json:"servers"`
		} `json:"settings"`
		Stream struct {
			Network  string `json:"network"`
			Security string `json:"security"`
			WS       struct {
				Path string `json:"path"`
				Host string `json:"host"`
			} `json:"wsSettings"`
			HTTPUpgrade struct {
				Path string `json:"path"`
				Host string `json:"host"`
			} `json:"httpupgradeSettings"`
			GRPC struct {
				ServiceName string `json:"serviceName"`
			} `json:"grpcSettings"`
			Reality struct {
				ServerName  string `json:"serverName"`
				Fingerprint string `json:"fingerprint"`
				PublicKey   string `json:"publicKey"`
				ShortID     string `json:"shortId"`
			} `json:"realitySettings"`
			TLS struct {
				ServerName  string   `json:"serverName"`
				Fingerprint string   `json:"fingerprint"`
				ALPN        []string `json:"alpn"`
			} `json:"tlsSettings"`
		} `json:"streamSettings"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return endpoint{}, err
	}
	e := endpoint{
		protocol: doc.Protocol, network: doc.Stream.Network, security: doc.Stream.Security,
		wsPath: doc.Stream.WS.Path, wsHost: doc.Stream.WS.Host, serviceName: doc.Stream.GRPC.ServiceName,
	}
	if e.network == "httpupgrade" {
		e.wsPath, e.wsHost = doc.Stream.HTTPUpgrade.Path, doc.Stream.HTTPUpgrade.Host
	}
	switch vnext, servers := doc.Settings.VNext, doc.Settings.Servers; {
	case len(vnext) == 1 && len(vnext[0].Users) == 1:
		e.address, e.port = vnext[0].Address, vnext[0].Port
		user := vnext[0].Users[0]
		e.credential, e.flow, e.cipher = user.ID, user.Flow, user.Security
		// VMess calls its cipher "encryption", too.
		if e.protocol == "vless" && pqcrypto.Enabled(user.Encryption) {
			e.encryption = user.Encryption
		}
	case len(servers) == 1:
		e.address, e.port, e.credential = servers[0].Address, servers[0].Port, servers[0].Password
		e.cipher = servers[0].Method
	default:
		return endpoint{}, errors.New("outbound has no single server")
	}
	switch reality, tls := doc.Stream.Reality, doc.Stream.TLS; e.security {
	case "reality":
		e.sni, e.fingerprint = reality.ServerName, reality.Fingerprint
		e.publicKey, e.shortID = reality.PublicKey, reality.ShortID
	case "tls":
		e.sni, e.fingerprint, e.alpn = tls.ServerName, tls.Fingerprint, tls.ALPN
	}
	return e, nil
}

// portable reports whether Sing-box and Clash can use the endpoint. XHTTP and mKCP exist
// only in Xray, and an unknown transport would make those clients reject the whole
// config instead of a single server.
func (e endpoint) portable() bool {
	switch e.protocol {
	case "shadowsocks":
		return e.network == "tcp" // see renderNode
	case "vless", "vmess", "trojan":
		return slices.Contains([]string{"tcp", "ws", "grpc", "httpupgrade"}, e.network)
	}
	return false
}

// clashUsable reports whether Clash can use a portable endpoint. Its Trojan always uses TLS, and
// its gRPC does for some protocols, so a server without TLS would never answer.
func (e endpoint) clashUsable() bool {
	return e.security != "none" || e.protocol != "trojan" && e.network != "grpc"
}

// renderNode renders one host with its protocol driver.
func renderNode(registry *protocol.Registry, host Host, vlessUUID, slug, name string) (*node, error) {
	driver, ok := registry.Get(host.Inbound.Protocol)
	if !ok {
		return nil, fmt.Errorf("unknown protocol %q", host.Inbound.Protocol)
	}
	if host.EdgePort != 0 {
		host.Port, host.PlainHTTP = host.EdgePort, host.EdgePlainHTTP
	}
	seed := vlessUUID + "|" + host.Domain
	if sni := selectSNI(host.Inbound.SNIPool, seed); sni != "" {
		// host is a copy, so replacing the slice does not affect the source.
		host.Inbound.SNIPool = []string{sni}
	}
	named := name != ""
	if named {
		host.Name = name // links carry it, too
	}
	user := protocol.UserCredential{UUID: vlessUUID}
	xray, err := driver.RenderClient(host.Host, user, protocol.SubFormatXray)
	if err != nil {
		return nil, err
	}
	link, err := driver.RenderClient(host.Host, user, protocol.SubFormatURI)
	if err != nil {
		return nil, err
	}
	n := &node{
		id: host.ID, exitNode: host.Inbound.NodeID, decoyID: host.DecoyHostID,
		weight: effectiveWeight(host.Weight, host.LoadScore),
		slug:   slug, remark: protocol.DisplayName(host.Name), named: named, uri: link.URI, offline: host.Offline,
	}
	if err := json.Unmarshal(xray.JSON, &n.xray); err != nil {
		return nil, err
	}
	if n.endpoint, err = parseEndpoint(xray.JSON); err != nil {
		return nil, err
	}
	n.relay, n.transit = host.IsWhitelistRelay, host.IsTransitRelay
	if n.protocol == "shadowsocks" {
		// Its outbound has no stream settings, so take the networks from the inbound. Health checks
		// need TCP, hence an inbound with UDP alone does not count as portable.
		n.security, n.network, n.tcpOnly = "none", "tcp", host.Inbound.Network == "tcp"
		if host.Inbound.Network == "udp" {
			n.network = "udp"
		}
	}
	return n, nil
}

// buildPlan renders all hosts for a user. A host that fails is logged and left out,
// so that one bad entry does not take down every subscription.
func buildPlan(
	registry *protocol.Registry, catalog Catalog, vlessUUID string, shuffle bool, rnd func() float64, logger *slog.Logger,
) plan {
	p := plan{preset: catalog.Preset, pins: catalog.Pins, external: catalog.ExternalLinks}
	for _, domain := range catalog.Pins.AIDomains {
		// Checked again, because the result goes into rules in which a comma or a prefix has a
		// meaning; see NormalizeDomain.
		if d, err := routingpreset.NormalizeDomain(domain); err == nil {
			p.aiDomains = append(p.aiDomains, d)
		}
	}
	names := make(map[string]int, len(catalog.Hosts))
	// Assign slugs in the order of the source, before shuffling and including failed
	// hosts, so that tags stay stable between updates.
	used := make(map[string]bool, len(catalog.Hosts))
	seen := make(map[string]bool, len(catalog.Hosts))
	for _, host := range catalog.Hosts {
		// Several groups may bind one host. Clients would show it as two servers, and some refuse
		// a config with a repeated tag.
		if seen[host.ID] {
			continue
		}
		seen[host.ID] = true
		n, err := renderNode(registry, host, vlessUUID, uniqueSlug(host.Name, used), smartName(host, names))
		if err != nil {
			logger.Error("host left out of subscription", "host_id", host.ID, "error", err)
			continue
		}
		switch {
		case n.transit:
			p.transits = append(p.transits, n)
		case n.relay:
			p.relays = append(p.relays, n)
		default:
			p.directs = append(p.directs, n)
		}
	}
	if shuffle {
		weight := func(n *node) float64 { return n.weight }
		p.directs = weightedShuffle(p.directs, weight, rnd)
		p.relays = weightedShuffle(p.relays, weight, rnd)
		p.transits = weightedShuffle(p.transits, weight, rnd)
	}
	return p
}

// portable returns the part of the plan usable by Sing-box and Clash.
func (p plan) portable() plan {
	return p.only(endpoint.portable)
}

// only returns the plan with the hosts whose endpoint is usable.
func (p plan) only(usable func(endpoint) bool) plan {
	filter := func(nodes []*node) []*node {
		var out []*node
		for _, n := range nodes {
			if usable(n.endpoint) {
				out = append(out, n)
			}
		}
		return out
	}
	p.transits, p.directs, p.relays = filter(p.transits), filter(p.directs), filter(p.relays) // p is a copy
	return p
}

// target returns the direct host paired with a transit relay, or nil. Unlike decoy it never
// picks a substitute: the entry is named after the target, so users would get a wrong country.
func (p plan) target(transit *node) *node {
	for _, n := range p.directs {
		if transit.decoyID != "" && n.id == transit.decoyID {
			return n
		}
	}
	return nil
}

// decoy returns the direct host to try before an allowlist relay, or nil if there is none. The
// configured one wins. Otherwise prefer a host with another exit node, so that an
// outage of a single node does not break both paths.
func (p plan) decoy(relay *node) *node {
	var other *node
	for _, n := range p.directs {
		if relay.decoyID != "" && n.id == relay.decoyID {
			return n
		}
		if other == nil && n.exitNode != relay.exitNode {
			other = n
		}
	}
	if other == nil && len(p.directs) > 0 {
		other = p.directs[0]
	}
	return other
}
