package nodecontrol

// This file renders the complete Xray config of a node from its inbounds.

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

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

// renderXrayConfig is deterministic: equal inputs in any order give equal bytes.
// The hub relies on this to raise the config version only for real changes, as
// each new version restarts Xray and drops connections.
func renderXrayConfig(drivers *protocol.Registry, inbounds []NodeInbound) (json.RawMessage, error) {
	sorted := slices.Clone(inbounds)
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
		rendered = append(rendered, doc)
	}

	// encoding/json sorts map keys, which completes the determinism.
	return json.Marshal(map[string]any{
		// The access log would record which sites users visit.
		"log":   map[string]any{"access": "none", "loglevel": "warning"},
		"api":   map[string]any{"tag": "api", "listen": StatsAPIAddr, "services": []string{"StatsService"}},
		"stats": map[string]any{},
		"policy": map[string]any{"levels": map[string]any{
			"0": map[string]any{"statsUserUplink": true, "statsUserDownlink": true},
		}},
		"inbounds": rendered,
		"outbounds": []any{
			map[string]any{"tag": "direct", "protocol": "freedom"},
			map[string]any{"tag": "block", "protocol": "blackhole"},
		},
		"routing": map[string]any{
			// Resolve domains as well, or a public name pointing to a private address
			// would bypass the rule.
			"domainStrategy": "IPIfNonMatch",
			"rules":          []any{map[string]any{"type": "field", "ip": blockedNetworks, "outboundTag": "block"}},
		},
	})
}
