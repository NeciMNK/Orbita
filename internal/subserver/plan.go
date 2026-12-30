package subserver

// This file turns hosts into a plan: the format-independent list of rendered
// endpoints from which all serializers work.

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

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

	// The tag prefixes keep the traffic classes apart. "^proxy-wl-" is matched by
	// the balancer cost rule, so no other outbound may start with it.
	directPrefix = "proxy-direct-"
	relayPrefix  = "proxy-wl-"
	decoyPrefix  = "proxy-decoy-"
)

// errNoHosts means that no host can be used in the requested format.
var errNoHosts = errors.New("no usable host for this subscription format")

// Host is an enabled client endpoint as delivered by a Source.
type Host struct {
	protocol.Host
	Weight int
	// LoadScore is the load of the exit node from 0 (idle) to 1 (saturated).
	LoadScore float64
	// DecoyHostID names the direct host paired with an allowlist relay. If empty or
	// unusable, another direct host is chosen.
	DecoyHostID string
}

// node is one host rendered for one user.
type node struct {
	id       string // database ID, only for matching DecoyHostID and logging
	exitNode string // database ID of the exit node, only for choosing a decoy
	decoyID  string
	weight   float64

	slug   string
	remark string // display name
	xray   map[string]any
	uri    string
	endpoint
}

// tag returns the outbound tag of the node outside of WL_Balancer profiles.
func (n *node) tag() string {
	if n.relay {
		return relayPrefix + n.slug
	}
	return directPrefix + n.slug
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

// plan holds the hosts of one subscription. Relays are kept apart from direct hosts
// everywhere, because their traffic is expensive and must only be used when the
// direct path fails.
type plan struct {
	directs []*node
	relays  []*node
	preset  routingpreset.Preset
}

// endpoint holds the connection parameters in a neutral form for formats that the
// protocol drivers do not render themselves.
type endpoint struct {
	relay       bool
	protocol    string // "vless" or "trojan"
	address     string
	port        int
	credential  string // VLESS UUID or Trojan password
	flow        string
	network     string // "tcp", "ws" or "xhttp"
	security    string // "tls" or "reality"
	sni         string
	fingerprint string
	alpn        []string
	publicKey   string
	shortID     string
	wsPath      string
	wsHost      string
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
					ID   string `json:"id"`
					Flow string `json:"flow"`
				} `json:"users"`
			} `json:"vnext"`
			Servers []struct {
				Address  string `json:"address"`
				Port     int    `json:"port"`
				Password string `json:"password"`
			} `json:"servers"`
		} `json:"settings"`
		Stream struct {
			Network  string `json:"network"`
			Security string `json:"security"`
			WS       struct {
				Path string `json:"path"`
				Host string `json:"host"`
			} `json:"wsSettings"`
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
		wsPath: doc.Stream.WS.Path, wsHost: doc.Stream.WS.Host,
	}
	switch vnext, servers := doc.Settings.VNext, doc.Settings.Servers; {
	case len(vnext) == 1 && len(vnext[0].Users) == 1:
		e.address, e.port = vnext[0].Address, vnext[0].Port
		e.credential, e.flow = vnext[0].Users[0].ID, vnext[0].Users[0].Flow
	case len(servers) == 1:
		e.address, e.port, e.credential = servers[0].Address, servers[0].Port, servers[0].Password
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

// portable reports whether Sing-box and Clash can use the endpoint. XHTTP exists
// only in Xray, and an unknown transport would make those clients reject the whole
// config instead of a single server.
func (e endpoint) portable() bool {
	return (e.protocol == "vless" || e.protocol == "trojan") && (e.network == "tcp" || e.network == "ws")
}

// renderNode renders one host with its protocol driver.
func renderNode(registry *protocol.Registry, host Host, vlessUUID, slug string) (*node, error) {
	driver, ok := registry.Get(host.Inbound.Protocol)
	if !ok {
		return nil, fmt.Errorf("unknown protocol %q", host.Inbound.Protocol)
	}
	seed := vlessUUID + "|" + host.Domain
	if sni := selectSNI(host.Inbound.SNIPool, seed); sni != "" {
		// host is a copy, so replacing the slice does not affect the source.
		host.Inbound.SNIPool = []string{sni}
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
		slug:   slug, remark: protocol.DisplayName(host.Name), uri: link.URI,
	}
	if err := json.Unmarshal(xray.JSON, &n.xray); err != nil {
		return nil, err
	}
	if n.endpoint, err = parseEndpoint(xray.JSON); err != nil {
		return nil, err
	}
	n.relay = host.IsWhitelistRelay
	return n, nil
}

// buildPlan renders all hosts for a user. A host that fails is logged and left out,
// so that one bad entry does not take down every subscription.
func buildPlan(
	registry *protocol.Registry, catalog Catalog, vlessUUID string, shuffle bool, rnd func() float64, logger *slog.Logger,
) plan {
	p := plan{preset: catalog.Preset}
	// Assign slugs in the order of the source, before shuffling and including failed
	// hosts, so that tags stay stable between updates.
	used := make(map[string]bool, len(catalog.Hosts))
	for _, host := range catalog.Hosts {
		n, err := renderNode(registry, host, vlessUUID, uniqueSlug(host.Name, used))
		if err != nil {
			logger.Error("host left out of subscription", "host_id", host.ID, "error", err)
			continue
		}
		if n.relay {
			p.relays = append(p.relays, n)
		} else {
			p.directs = append(p.directs, n)
		}
	}
	if shuffle {
		weight := func(n *node) float64 { return n.weight }
		p.directs = weightedShuffle(p.directs, weight, rnd)
		p.relays = weightedShuffle(p.relays, weight, rnd)
	}
	return p
}

// portable returns the part of the plan usable by Sing-box and Clash.
func (p plan) portable() plan {
	filter := func(nodes []*node) []*node {
		var out []*node
		for _, n := range nodes {
			if n.endpoint.portable() {
				out = append(out, n)
			}
		}
		return out
	}
	return plan{directs: filter(p.directs), relays: filter(p.relays), preset: p.preset}
}

// decoy returns the direct host to try before a relay, or nil if there is none. The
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
