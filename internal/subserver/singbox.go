package subserver

import (
	"encoding/json"
	"slices"

	"github.com/NeciMNK/orbita/internal/routingpreset"
)

// Tags of the groups in Sing-box configs. Host tags start with "proxy-" and cannot
// collide with them.
const (
	singboxSelector    = "select"
	singboxTransitAuto = "transit-auto"
	singboxAuto        = "auto"
	singboxRelayAuto   = "wl-auto"
	singboxAI          = "ai"
)

// singboxOutbound covers the outbound types vless, vmess, trojan, shadowsocks, selector,
// urltest and direct.
type singboxOutbound struct {
	Type       string            `json:"type"`
	Tag        string            `json:"tag"`
	Server     string            `json:"server,omitempty"`
	ServerPort int               `json:"server_port,omitempty"`
	UUID       string            `json:"uuid,omitempty"`
	Password   string            `json:"password,omitempty"`
	Flow       string            `json:"flow,omitempty"`
	Security   string            `json:"security,omitempty"` // VMess cipher
	Method     string            `json:"method,omitempty"`   // Shadowsocks cipher
	Network    string            `json:"network,omitempty"`  // empty means TCP and UDP
	TLS        *singboxTLS       `json:"tls,omitempty"`
	Transport  *singboxTransport `json:"transport,omitempty"`

	Outbounds []string `json:"outbounds,omitempty"`
	Default   string   `json:"default,omitempty"`
	URL       string   `json:"url,omitempty"`
	Interval  string   `json:"interval,omitempty"`
}

type singboxTLS struct {
	Enabled    bool            `json:"enabled"`
	ServerName string          `json:"server_name"`
	ALPN       []string        `json:"alpn,omitempty"`
	UTLS       singboxUTLS     `json:"utls"`
	Reality    *singboxReality `json:"reality,omitempty"`
}

type singboxUTLS struct {
	Enabled     bool   `json:"enabled"`
	Fingerprint string `json:"fingerprint"`
}

type singboxReality struct {
	Enabled   bool   `json:"enabled"`
	PublicKey string `json:"public_key"`
	ShortID   string `json:"short_id"`
}

type singboxTransport struct {
	Type        string            `json:"type"`
	Path        string            `json:"path,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`      // ws
	Host        string            `json:"host,omitempty"`         // httpupgrade
	ServiceName string            `json:"service_name,omitempty"` // grpc
}

func newSingboxOutbound(n *node) singboxOutbound {
	if n.protocol == "shadowsocks" {
		out := singboxOutbound{
			Type: n.protocol, Tag: n.label(), Server: n.address, ServerPort: n.port, Method: n.cipher, Password: n.credential,
		}
		if n.tcpOnly {
			out.Network = "tcp"
		}
		return out
	}
	out := singboxOutbound{
		Type: n.protocol, Tag: n.label(), Server: n.address, ServerPort: n.port, Flow: n.flow,
		TLS: &singboxTLS{
			Enabled: true, ServerName: n.sni, ALPN: n.alpn,
			UTLS: singboxUTLS{Enabled: true, Fingerprint: n.fingerprint},
		},
	}
	if n.protocol == "trojan" {
		out.Password = n.credential
	} else {
		out.UUID = n.credential
	}
	if n.protocol == "vmess" {
		out.Security = n.cipher
	}
	if n.security == "reality" {
		out.TLS.Reality = &singboxReality{Enabled: true, PublicKey: n.publicKey, ShortID: n.shortID}
	}
	if n.security == "none" {
		out.TLS = nil
	}
	switch n.network {
	case "ws":
		out.Transport = &singboxTransport{Type: "ws", Path: n.wsPath}
		if n.wsHost != "" {
			out.Transport.Headers = map[string]string{"Host": n.wsHost}
		}
	case "httpupgrade":
		out.Transport = &singboxTransport{Type: "httpupgrade", Path: n.wsPath, Host: n.wsHost}
	case "grpc":
		out.Transport = &singboxTransport{Type: "grpc", ServiceName: n.serviceName}
	}
	return out
}

// renderSingbox returns a config for Sing-box 1.12 and later. XHTTP and mKCP hosts are
// left out, because Sing-box has no such transports, and so are hosts with VLESS encryption, which it
// does not implement: the server would refuse every connection.
//
// Relays are never part of the urltest group "auto": it picks the lowest latency without a
// cost factor, and would therefore send ordinary traffic through a nearby relay. They have
// the group "wl-auto" of their own instead, and transit relays have "transit-auto", which is
// the default if it exists. Sing-box cannot fall back from one group to the other, so users
// switch by hand when a whole tier fails.
func renderSingbox(full plan) ([]byte, error) {
	p := full.portable().only(func(e endpoint) bool { return e.encryption == "" })
	if p.tiers() == 0 {
		return nil, errNoHosts
	}
	var hosts []singboxOutbound
	var directTags, tags []string
	var groups []singboxOutbound
	for _, n := range p.transits {
		hosts = append(hosts, newSingboxOutbound(n))
	}
	if len(p.transits) > 0 {
		tags = append(tags, singboxTransitAuto)
		groups = append(groups, singboxOutbound{
			Type: "urltest", Tag: singboxTransitAuto, Outbounds: labels(p.transits), URL: probeURL, Interval: "20s",
		})
	}
	for _, n := range p.directs {
		hosts = append(hosts, newSingboxOutbound(n))
		directTags = append(directTags, n.label())
	}
	if len(directTags) > 0 {
		tags = append(tags, singboxAuto)
		groups = append(groups, singboxOutbound{
			Type: "urltest", Tag: singboxAuto, Outbounds: labels(p.auto()), URL: probeURL, Interval: "3m",
		})
	}
	if len(p.relays) > 0 {
		tags = append(tags, singboxRelayAuto)
		groups = append(groups, singboxOutbound{
			// Probed more often than "auto", because relays are used while the network is unstable.
			Type: "urltest", Tag: singboxRelayAuto, Outbounds: labels(p.relays), URL: probeURL, Interval: "20s",
		})
	}
	tags = slices.Concat(tags, labels(p.transits), directTags)
	for _, n := range p.relays {
		hosts = append(hosts, newSingboxOutbound(n))
		tags = append(tags, n.label())
	}
	pinned := p.aiPinned()
	if len(pinned) > 0 {
		// Sing-box has no fallback group. The last entry lets the user leave a blocked host by
		// hand; the nodes apply the pin as well, so the exit stays the same.
		choices := append(labels(pinned), singboxSelector)
		groups = append(groups, singboxOutbound{Type: "selector", Tag: singboxAI, Outbounds: choices, Default: choices[0]})
	}
	selector := singboxOutbound{Type: "selector", Tag: singboxSelector, Outbounds: tags, Default: tags[0]}
	outbounds := append([]singboxOutbound{selector}, groups...)
	outbounds = append(outbounds, hosts...)
	outbounds = append(outbounds, singboxOutbound{Type: "direct", Tag: routingpreset.TagDirect})

	// Sniffing must come first, since later rules match its result. DNS must be
	// hijacked before the private-network rule, which would otherwise send queries to
	// the virtual resolver of the tunnel out directly.
	rules := append([]routingpreset.SingboxRule{
		{Action: "sniff"},
		{Protocol: []string{"dns"}, Action: "hijack-dns"},
	}, routingpreset.ToSingboxRules(p.preset)...)
	if len(pinned) > 0 {
		rules = append(rules, routingpreset.SingboxRule{DomainSuffix: p.aiDomains, Action: "route", Outbound: singboxAI})
	}

	return json.Marshal(map[string]any{
		"log": map[string]any{"level": "warn"},
		"dns": map[string]any{
			"servers": []any{
				// Queries travel inside the tunnel. The address is an IP, so finding the
				// resolver needs no DNS itself.
				map[string]any{"type": "https", "tag": "remote", "server": "1.1.1.1", "detour": singboxSelector},
				map[string]any{"type": "local", "tag": "local"},
			},
			"final": "remote",
		},
		"inbounds": []any{map[string]any{
			"type": "tun", "tag": "tun-in", "address": []string{"172.19.0.1/30", "fdfe:dcba:9876::1/126"},
			"auto_route": true, "strict_route": true,
		}},
		"outbounds": outbounds,
		"route": map[string]any{
			"rules": rules, "final": singboxSelector, "auto_detect_interface": true,
			// Names of the servers themselves must resolve outside of the tunnel, which
			// does not exist yet at that point.
			"default_domain_resolver": "local",
		},
	})
}
