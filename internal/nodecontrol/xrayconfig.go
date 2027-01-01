package nodecontrol

// This file renders the complete Xray config of a node from its inbounds.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/NeciMNK/orbita/internal/edgeproxy"
	"github.com/NeciMNK/orbita/internal/protocol"
)

// StatsAPIAddr is where Xray serves its statistics on every node. It has no
// authentication, hence loopback only; see also blockedNetworks.
const StatsAPIAddr = "127.0.0.1:10085"

// blockedNetworks are unreachable through the proxy. Otherwise every VPN user
// could reach the stats API above, other services on the node, its private
// network and the metadata service of its cloud provider. The list is spelled
// out because geodata files are not shipped with Orbita.
var blockedNetworks = []string{
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
	"172.16.0.0/12", "192.168.0.0/16", "::/128", "::1/128", "fc00::/7", "fe80::/10",
}

// NodeInbound is an inbound together with the users allowed on it. The Email of
// each credential must be the user ID, under which traffic is then reported.
type NodeInbound struct {
	Inbound protocol.Inbound
	Users   []protocol.UserCredential
}

// Overlay is the server-side routing of a node, which is merged into its config. The
// zero value lets all traffic leave the node directly. internal/routing computes it.
type Overlay struct {
	Inbounds  []NodeInbound // service inbounds for other nodes
	Outbounds []json.RawMessage
	// HomeRules come before the rule that blocks private networks and are the only way
	// around it. They must be limited to certain users and addresses and end with a block of
	// their own; only homenet.CompileAccessRules may produce them.
	HomeRules []json.RawMessage
	Rules     []json.RawMessage // in order of precedence, after the block
	Balancers []json.RawMessage
	// Observatory measures the outbounds of the balancers; nil if not needed.
	Observatory json.RawMessage
	// Edge puts Nginx in front of the inbounds; nil if they listen on the public ports.
	Edge *Edge
}

// Edge is the Nginx front end of a node.
type Edge struct {
	Files edgeproxy.Files
	// Bindings replaces the listeners of inbounds, by tag. Tags without an inbound are ignored.
	Bindings map[string]edgeproxy.Binding
}

// edgeFiles returns the Nginx files for the agent, or nil.
func (o Overlay) edgeFiles() *edgeproxy.Files {
	if o.Edge == nil {
		return nil
	}
	files := o.Edge.Files
	return &files
}

// bindToLoopback moves a rendered inbound behind Nginx. It works on the output of the driver, so
// that drivers need not know about Nginx and keep refusing unencrypted public inbounds.
func bindToLoopback(doc []byte, b edgeproxy.Binding) ([]byte, error) {
	var inbound map[string]any
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.UseNumber() // large integers would lose digits as float64
	if err := dec.Decode(&inbound); err != nil {
		return nil, err
	}
	stream, ok := inbound["streamSettings"].(map[string]any)
	if !ok {
		return nil, errors.New("an inbound without stream settings cannot run behind Nginx")
	}
	inbound["listen"], inbound["port"] = "127.0.0.1", b.Port
	if b.PlainHTTP {
		stream["security"] = "none"
		delete(stream, "tlsSettings")
	}
	if b.AcceptProxyProtocol {
		stream["sockopt"] = map[string]any{"acceptProxyProtocol": true}
	}
	return json.Marshal(inbound)
}

// renderXrayConfig is deterministic: equal inbounds in any order give equal bytes.
// The hub relies on this to raise the config version only for real changes, as
// each new version restarts Xray and drops connections.
func renderXrayConfig(drivers *protocol.Registry, inbounds []NodeInbound, overlay Overlay) (json.RawMessage, error) {
	sorted := slices.Concat(inbounds, overlay.Inbounds)
	slices.SortFunc(sorted, func(a, b NodeInbound) int { return strings.Compare(a.Inbound.Tag, b.Inbound.Tag) })

	rendered := make([]json.RawMessage, 0, len(sorted)) // never null in JSON
	for i, in := range sorted {
		if i > 0 && sorted[i-1].Inbound.Tag == in.Inbound.Tag {
			return nil, fmt.Errorf("duplicate inbound tag %q", in.Inbound.Tag)
		}
		driver, ok := drivers.Get(in.Inbound.Protocol)
		if !ok || driver.RuntimeKind() != protocol.RuntimeXrayNative {
			return nil, fmt.Errorf("inbound %q: protocol %q is not served by Xray", in.Inbound.Tag, in.Inbound.Protocol)
		}
		doc, err := driver.RenderServerConfig(in.Inbound, in.Users)
		if err != nil {
			return nil, fmt.Errorf("inbound %q: %w", in.Inbound.Tag, err)
		}
		if overlay.Edge != nil {
			if binding, ok := overlay.Edge.Bindings[in.Inbound.Tag]; ok {
				if doc, err = bindToLoopback(doc, binding); err != nil {
					return nil, fmt.Errorf("inbound %q: %w", in.Inbound.Tag, err)
				}
			}
		}
		rendered = append(rendered, doc)
	}

	outbounds := []any{
		map[string]any{"tag": "direct", "protocol": "freedom"}, // the first one is Xray's default
		map[string]any{"tag": "block", "protocol": "blackhole"},
	}
	for _, o := range overlay.Outbounds {
		outbounds = append(outbounds, o)
	}
	// Blocking comes before the ordinary rules, so that none of them can open the local
	// networks. Only the access rules for home networks precede it.
	rules := make([]any, 0, len(overlay.HomeRules)+1+len(overlay.Rules))
	for _, r := range overlay.HomeRules {
		rules = append(rules, r)
	}
	rules = append(rules, map[string]any{"type": "field", "ip": blockedNetworks, "outboundTag": "block"})
	for _, r := range overlay.Rules {
		rules = append(rules, r)
	}
	routing := map[string]any{
		// Resolve domains as well, or a public name pointing to a private address
		// would bypass the rule.
		"domainStrategy": "IPIfNonMatch",
		"rules":          rules,
	}
	if len(overlay.Rules) > 0 {
		// IPIfNonMatch resolves a domain only after no rule has matched. The rules of the
		// overlay match users, domains or everything, so the block rule would never see
		// the address. IPOnDemand resolves the domain when it reaches the block rule.
		routing["domainStrategy"] = "IPOnDemand"
	}
	if len(overlay.Balancers) > 0 {
		routing["balancers"] = overlay.Balancers
	}

	// encoding/json sorts map keys, which completes the determinism.
	config := map[string]any{
		// The access log would record which sites users visit.
		"log":   map[string]any{"access": "none", "loglevel": "warning"},
		"api":   map[string]any{"tag": "api", "listen": StatsAPIAddr, "services": []string{"StatsService"}},
		"stats": map[string]any{},
		"policy": map[string]any{"levels": map[string]any{
			// The online statistics tell the agent to which addresses a speed limit applies. They
			// stay in the memory of Xray and are never reported to a master.
			"0": map[string]any{"statsUserUplink": true, "statsUserDownlink": true, "statsUserOnline": true},
		}},
		"inbounds":  rendered,
		"outbounds": outbounds,
		"routing":   routing,
	}
	if overlay.Observatory != nil {
		config["observatory"] = overlay.Observatory
	}
	return json.Marshal(config)
}
