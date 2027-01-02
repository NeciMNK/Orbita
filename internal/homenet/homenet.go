package homenet

// This file holds the resources, their validation and the access rule compiler. The
// tunnels themselves are in tunnel.go.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

const (
	maxSubnets      = 32
	maxAllowedCIDRs = 64

	// tagBlock is the outbound that nodecontrol puts into every node config.
	tagBlock = "block"
)

// TunnelType is the protocol that connects a node to a home network.
type TunnelType string

// Tunnel types.
const (
	TunnelWireGuard  TunnelType = "wireguard"
	TunnelOpenVPN    TunnelType = "openvpn"
	TunnelL2TPIPsec  TunnelType = "l2tp_ipsec"
	TunnelIKEv2IPsec TunnelType = "ikev2_ipsec"
)

// Status is the state of the gateway node of a home network. Nodes do not report on
// tunnels, so StatusOnline does not prove that the tunnel is up.
type Status string

// Home network states. Transitions: pending -> online/degraded when the node reports in,
// and from there with every change of the node status.
const (
	StatusPending  Status = "pending" // the node has not joined yet
	StatusOnline   Status = "online"
	StatusDegraded Status = "degraded"
	StatusOffline  Status = "offline"
)

// HomeNetwork is a private network that is reachable through one node.
type HomeNetwork struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	NodeID     string     `json:"node_id"`
	TunnelType TunnelType `json:"tunnel_type"`
	Subnets    []string   `json:"subnets"` // canonical CIDRs
	// Config contains credentials. Use Redacted before showing a network to anybody.
	Config TunnelConfig `json:"config"`
	// Interface is the device that an OpenVPN or L2TP tunnel must have on the node. It is
	// derived from the ID and empty for WireGuard, which runs inside Xray.
	Interface string `json:"interface"`
	Status    Status `json:"status"` // derived when read
}

// PrincipalType tells what an AccessRule applies to.
type PrincipalType string

// Principal types.
const (
	PrincipalUser  PrincipalType = "user"
	PrincipalSquad PrincipalType = "squad"
)

// AccessRule allows a user or all members of a squad to reach parts of a home network.
// Rules can only grant access; whatever no rule mentions stays blocked.
type AccessRule struct {
	ID            string        `json:"id"`
	HomeNetworkID string        `json:"home_network_id"`
	PrincipalType PrincipalType `json:"principal_type"`
	PrincipalID   string        `json:"principal_id"`
	AllowedCIDRs  []string      `json:"allowed_cidrs"` // canonical, within the subnets of the network
}

// privateRanges are the only places for home networks. A public prefix, or worse a
// default route, would let an operator divert the internet traffic of all users into a
// tunnel. Loopback and link-local are missing on purpose: they contain the unprotected
// Xray API of the node and the metadata service of its cloud provider.
var privateRanges = []netip.Prefix{
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("fc00::/7"),
}

// within reports whether inner is completely inside outer.
func within(inner, outer netip.Prefix) bool {
	return inner.Bits() >= outer.Bits() && outer.Contains(inner.Addr())
}

// parseCIDR parses a CIDR without host bits. "192.168.1.5/24" is refused instead of
// rounded: the author probably meant one host, and rounding would open 256.
func parseCIDR(text string) (netip.Prefix, error) {
	prefix, err := netip.ParsePrefix(strings.TrimSpace(text))
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("%q is not in CIDR notation such as 192.168.1.0/24", text)
	}
	if prefix != prefix.Masked() {
		return netip.Prefix{}, fmt.Errorf("%q has host bits set; use %s or a single address", text, prefix.Masked())
	}
	return prefix, nil
}

// comparePrefixes sorts by address, then the wider prefix first.
func comparePrefixes(a, b netip.Prefix) int {
	if c := a.Addr().Compare(b.Addr()); c != 0 {
		return c
	}
	return a.Bits() - b.Bits()
}

// texts returns the canonical, sorted form, which keeps compiled configs deterministic.
func texts(prefixes []netip.Prefix) []string {
	slices.SortFunc(prefixes, comparePrefixes)
	out := make([]string, 0, len(prefixes)) // never null in JSON
	for _, p := range prefixes {
		out = append(out, p.String())
	}
	return out
}

// Normalize validates the network and returns it in canonical form. It generates a
// missing WireGuard key. Name and node are checked by the caller. Errors never contain
// credentials.
func (n HomeNetwork) Normalize() (HomeNetwork, error) {
	if len(n.Subnets) == 0 || len(n.Subnets) > maxSubnets {
		return HomeNetwork{}, fmt.Errorf("subnets must contain 1-%d entries", maxSubnets)
	}
	prefixes := make([]netip.Prefix, 0, len(n.Subnets))
	for _, text := range n.Subnets {
		prefix, err := parseCIDR(text)
		if err != nil {
			return HomeNetwork{}, fmt.Errorf("subnets: %w", err)
		}
		if !slices.ContainsFunc(privateRanges, func(r netip.Prefix) bool { return within(prefix, r) }) {
			return HomeNetwork{}, fmt.Errorf("subnets: %s is not a private network", prefix)
		}
		if slices.ContainsFunc(prefixes, prefix.Overlaps) {
			return HomeNetwork{}, fmt.Errorf("subnets: %s overlaps another entry", prefix)
		}
		prefixes = append(prefixes, prefix)
	}
	n.Subnets = texts(prefixes)
	config, err := n.Config.normalize(n.TunnelType)
	if err != nil {
		return HomeNetwork{}, err
	}
	n.Config = config
	return n, nil
}

// Overlaps reports whether an address could belong to both networks. Two such networks
// must not share a node, because only the destination address selects the tunnel.
func (n HomeNetwork) Overlaps(other HomeNetwork) bool {
	for _, a := range n.prefixes() {
		if slices.ContainsFunc(other.prefixes(), a.Overlaps) {
			return true
		}
	}
	return false
}

// prefixes returns the parsed subnets. Entries that do not parse are left out, which
// can only reduce access; Normalize has refused them before.
func (n HomeNetwork) prefixes() []netip.Prefix {
	out := make([]netip.Prefix, 0, len(n.Subnets))
	for _, text := range n.Subnets {
		if p, err := parseCIDR(text); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// Redacted returns a copy without credentials, for API responses.
func (n HomeNetwork) Redacted() HomeNetwork {
	n.Config = n.Config.redacted()
	return n
}

// Normalize validates the rule against its network and returns it in canonical form.
// Whether the principal exists is checked by the caller.
func (r AccessRule) Normalize(network HomeNetwork) (AccessRule, error) {
	if r.HomeNetworkID != network.ID {
		return AccessRule{}, errors.New("home_network_id does not match the home network")
	}
	if r.PrincipalType != PrincipalUser && r.PrincipalType != PrincipalSquad {
		return AccessRule{}, errors.New("principal_type must be user or squad")
	}
	if r.PrincipalID == "" {
		return AccessRule{}, errors.New("principal_id is required")
	}
	if len(r.AllowedCIDRs) == 0 || len(r.AllowedCIDRs) > maxAllowedCIDRs {
		return AccessRule{}, fmt.Errorf("allowed_cidrs must contain 1-%d entries", maxAllowedCIDRs)
	}
	subnets := network.prefixes()
	prefixes := make([]netip.Prefix, 0, len(r.AllowedCIDRs))
	for _, text := range r.AllowedCIDRs {
		if addr, err := netip.ParseAddr(strings.TrimSpace(text)); err == nil && addr.Zone() == "" {
			text = netip.PrefixFrom(addr, addr.BitLen()).String() // a single host
		}
		prefix, err := parseCIDR(text)
		if err != nil {
			return AccessRule{}, fmt.Errorf("allowed_cidrs: %w", err)
		}
		// Without this check a rule could reach the private network of the node itself, as
		// allow rules are placed before the general block of private addresses.
		if !slices.ContainsFunc(subnets, func(s netip.Prefix) bool { return within(prefix, s) }) {
			return AccessRule{}, fmt.Errorf("allowed_cidrs: %s is outside of the subnets of the home network", prefix)
		}
		if !slices.Contains(prefixes, prefix) {
			prefixes = append(prefixes, prefix)
		}
	}
	r.AllowedCIDRs = texts(prefixes)
	return r, nil
}

// State is everything that CompileAccessRules depends on. It is only read.
type State struct {
	Networks []HomeNetwork
	Rules    []AccessRule
	// SquadMembers holds the user IDs of the squads in Rules.
	SquadMembers map[string][]string
}

// NodeAccess is the home network part of the Xray config of one node. The zero value
// means that the node is no gateway.
type NodeAccess struct {
	Outbounds []json.RawMessage
	// Rules are in order of precedence and must come before the rule that blocks private
	// networks. The last one blocks all home subnets, so they are complete on their own.
	Rules []json.RawMessage
}

// CompileAccessRules returns the Xray outbounds and routing rules that give users access
// to the home networks of a gateway node. Whoever has no rule is denied.
//
// It is deterministic: the order of networks, rules and members does not matter, so an
// unchanged state never causes a new config version, which would restart Xray.
func CompileAccessRules(state State, nodeID string) (NodeAccess, error) {
	var networks []HomeNetwork
	for _, n := range state.Networks {
		if n.NodeID == nodeID {
			networks = append(networks, n)
		}
	}
	if len(networks) == 0 {
		return NodeAccess{}, nil
	}
	slices.SortFunc(networks, func(a, b HomeNetwork) int { return strings.Compare(a.ID, b.ID) })

	var out NodeAccess
	var subnets []netip.Prefix
	var allow []map[string]any
	for _, n := range networks {
		subnets = append(subnets, n.prefixes()...)
		rules, err := allowRules(state, n)
		if err != nil {
			return NodeAccess{}, err
		}
		if len(rules) == 0 {
			continue // nobody may use the tunnel, so the node does not need its keys
		}
		allow = append(allow, rules...)
		if err := appendJSON(&out.Outbounds, n.outbound()); err != nil {
			return NodeAccess{}, err
		}
	}

	home := texts(subnets)
	// Xray resolves a domain once for routing and once more for connecting. A user in
	// control of a domain could answer with an allowed address first and a forbidden one
	// afterwards. Home hosts are therefore only reachable by address.
	rules := []map[string]any{{"type": "field", "domain": []string{"regexp:.+"}, "ip": home, "outboundTag": tagBlock}}
	rules = append(rules, allow...)
	// Deny by default. nodecontrol blocks private networks as well, but least privilege
	// must not depend on what another package does afterwards.
	rules = append(rules, map[string]any{"type": "field", "ip": home, "outboundTag": tagBlock})
	for _, rule := range rules {
		if err := appendJSON(&out.Rules, rule); err != nil {
			return NodeAccess{}, err
		}
	}
	return out, nil
}

// allowRules returns the Xray rules for the access rules of one network.
func allowRules(state State, n HomeNetwork) ([]map[string]any, error) {
	var own []AccessRule
	for _, r := range state.Rules {
		if r.HomeNetworkID == n.ID {
			own = append(own, r)
		}
	}
	slices.SortFunc(own, func(a, b AccessRule) int {
		return strings.Compare(string(a.PrincipalType)+a.PrincipalID, string(b.PrincipalType)+b.PrincipalID)
	})
	var out []map[string]any
	for _, r := range own {
		// Checked again although stored rules are valid: a wrong rule opens somebody's
		// home, so an inconsistent state must not be compiled.
		r, err := r.Normalize(n)
		if err != nil {
			return nil, fmt.Errorf("access rule %s: %w", r.ID, err)
		}
		users := []string{r.PrincipalID}
		if r.PrincipalType == PrincipalSquad {
			users = slices.Clone(state.SquadMembers[r.PrincipalID])
			slices.Sort(users)
		}
		if len(users) == 0 {
			continue // Xray would apply a rule with an empty user list to everybody
		}
		out = append(out, map[string]any{
			// Users are matched by the label of their credential, which is the user ID.
			"type": "field", "user": users, "ip": r.AllowedCIDRs, "outboundTag": n.outboundTag(),
		})
	}
	return out, nil
}

// appendJSON encodes v, whose map keys encoding/json sorts, and appends it.
func appendJSON(list *[]json.RawMessage, v any) error {
	doc, err := json.Marshal(v)
	if err != nil {
		return err
	}
	*list = append(*list, doc)
	return nil
}
