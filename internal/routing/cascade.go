package routing

// This file holds cascades, fixed exits, the service links between nodes, and the
// compilation of all routing resources into Xray config parts.

import (
	"cmp"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/NeciMNK/orbita/internal/protocol"
)

const (
	// DefaultServicePort is the first port tried for the service inbound of an exit.
	DefaultServicePort = 42443
	// ServiceInboundTag is the tag of the service inbound, and also the label under
	// which its traffic is counted. It is no user ID, so the traffic of a cascaded user
	// is not billed a second time at the exit.
	ServiceInboundTag = "orbita-service"

	maxCascadeExits = 16

	// serviceServerName is the TLS site that service links present to observers. Exits
	// must be able to reach it on port 443.
	serviceServerName  = "www.example.com"
	serviceFingerprint = "firefox"

	// Outbounds that nodecontrol puts into every node config.
	tagDirect = "direct"
	tagBlock  = "block"

	tagWarp            = "warp"
	tagCascadeBalancer = "cascade"

	observatoryURL      = "https://www.gstatic.com/generate_204"
	observatoryInterval = "30s"
)

// Node is what routing needs to know about a cluster node.
type Node struct {
	ID          string
	Name        string
	Address     string // host name or IP address; empty means it cannot be an exit
	CountryCode string // upper case, may be empty
	Healthy     bool   // online with a working Xray
	Load        float64
}

// findNode returns the node with the ID, or nil.
func findNode(nodes []Node, id string) *Node {
	i := slices.IndexFunc(nodes, func(n Node) bool { return n.ID == id })
	if i < 0 {
		return nil
	}
	return &nodes[i]
}

// checkExit reports why a node cannot serve as an exit for other nodes.
func checkExit(nodes []Node, id, field string) error {
	n := findNode(nodes, id)
	if n == nil {
		return fmt.Errorf("%s is not a known node", field)
	}
	if n.Address == "" {
		return fmt.Errorf("%s: node %q has no address, so other nodes cannot reach it", field, n.Name)
	}
	return nil
}

// ServiceLink describes the internal VLESS+Reality inbound of an exit node. All nodes
// that send traffic to the exit share it.
type ServiceLink struct {
	ExitNodeID string `json:"exit_node_id"`
	Port       int    `json:"port"`
	ServerName string `json:"server_name"`
	PublicKey  string `json:"public_key"`
	ShortID    string `json:"short_id"`
	// PrivateKey and UUID are credentials: whoever has the UUID can use the exit. They
	// are only written to node configs, never to API responses.
	PrivateKey string `json:"-"`
	UUID       string `json:"-"`
}

// NewServiceLink generates the credentials of an exit. It uses the first port from
// DefaultServicePort on that is not in usedPorts.
func NewServiceLink(exitNodeID string, usedPorts []int) (ServiceLink, error) {
	port := DefaultServicePort
	for slices.Contains(usedPorts, port) {
		port++
	}
	if port > 65535 {
		return ServiceLink{}, errors.New("no free port for the service inbound")
	}
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return ServiceLink{}, fmt.Errorf("generate service key: %w", err)
	}
	var shortID [8]byte
	_, _ = rand.Read(shortID[:]) // never fails since Go 1.24
	return ServiceLink{
		ExitNodeID: exitNodeID, Port: port, ServerName: serviceServerName,
		PublicKey:  base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()),
		PrivateKey: base64.RawURLEncoding.EncodeToString(key.Bytes()),
		ShortID:    hex.EncodeToString(shortID[:]),
		UUID:       newUUID(),
	}, nil
}

// newUUID returns a random (version 4) UUID.
func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails since Go 1.24
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// inbound returns the listener of the link for the exit node.
func (l ServiceLink) inbound() ServiceInbound {
	return ServiceInbound{
		Inbound: protocol.Inbound{
			Tag: ServiceInboundTag, Protocol: "vless", ListenPort: l.Port, Network: "tcp", Security: "reality",
			Flow: "xtls-rprx-vision", RealityTarget: l.ServerName + ":443",
			RealityPrivateKey: l.PrivateKey, RealityPublicKey: l.PublicKey, RealityShortIDs: []string{l.ShortID},
			RealityFingerprint: serviceFingerprint, SNIPool: []string{l.ServerName}, Enabled: true,
		},
		Users: []protocol.UserCredential{{Email: ServiceInboundTag, UUID: l.UUID}},
	}
}

// outbound returns the Xray outbound with which other nodes connect to the link.
func (l ServiceLink) outbound(address string) map[string]any {
	return map[string]any{
		"tag": exitTag(l.ExitNodeID), "protocol": "vless",
		"settings": map[string]any{"vnext": []any{map[string]any{
			"address": address, "port": l.Port,
			"users": []any{map[string]any{
				"id": l.UUID, "encryption": "none",
				// The plain Vision flow refuses UDP port 443 at the client side. Whether QUIC
				// is allowed is a decision of the routing preset, not of this link.
				"flow": "xtls-rprx-vision-udp443",
			}},
		}}},
		"streamSettings": map[string]any{
			"network": "tcp", "security": "reality",
			"realitySettings": map[string]any{
				"serverName": l.ServerName, "fingerprint": serviceFingerprint, "publicKey": l.PublicKey, "shortId": l.ShortID,
			},
		},
	}
}

// exitTag returns the outbound tag for an exit. It is a hash, because tags appear in
// logs on other nodes, where internal IDs do not belong. The fixed length matters:
// Xray balancers select tags by prefix, and no tag may be a prefix of another.
func exitTag(nodeID string) string { return "exit-" + ExitRef(nodeID) }

// ExitRef returns a short stable reference to a node for places outside of the cluster, from
// which its ID cannot be derived.
func ExitRef(nodeID string) string {
	sum := sha256.Sum256([]byte(nodeID))
	return hex.EncodeToString(sum[:6])
}

// Cascade sends all traffic that enters at one node out through other nodes.
type Cascade struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	EntryNodeID string   `json:"entry_node_id"`
	ExitNodeIDs []string `json:"exit_node_ids"`
	// Links is the generated metadata of the service link of each exit, in the order of
	// ExitNodeIDs. It is filled when the cascade is read; Compile uses State.Links.
	Links []ServiceLink `json:"links"`
}

// Validate checks the nodes of the cascade. The name is checked by the caller.
func (c Cascade) Validate(nodes []Node) error {
	if findNode(nodes, c.EntryNodeID) == nil {
		return errors.New("entry_node_id is not a known node")
	}
	if len(c.ExitNodeIDs) == 0 || len(c.ExitNodeIDs) > maxCascadeExits {
		return fmt.Errorf("exit_node_ids must contain 1-%d nodes", maxCascadeExits)
	}
	for i, id := range c.ExitNodeIDs {
		if id == c.EntryNodeID {
			return errors.New("exit_node_ids must not contain the entry node")
		}
		if slices.Contains(c.ExitNodeIDs[:i], id) {
			return errors.New("exit_node_ids must not contain a node twice")
		}
		if err := checkExit(nodes, id, "exit_node_ids"); err != nil {
			return err
		}
	}
	return nil
}

// FixedExit pins a user or a squad to one exit, on whatever node they enter. Exactly
// one of UserID and SquadID is set.
type FixedExit struct {
	ID         string `json:"id"`
	UserID     string `json:"user_id,omitempty"`
	SquadID    string `json:"squad_id,omitempty"`
	ExitNodeID string `json:"exit_node_id"`
	// AIOnly limits the pin to the AI domains. All other traffic of the user is routed as
	// if there was no pin.
	AIOnly bool `json:"ai_only,omitempty"`
}

// sortPins returns the pins in the order in which they apply: users before squads, so that
// a personal pin overrides the group, and pins for AI domains before those for everything,
// which would otherwise leave them nothing to match.
func sortPins(pins []FixedExit) []FixedExit {
	rank := func(f FixedExit) int {
		r := 0
		if f.UserID == "" {
			r += 2
		}
		if !f.AIOnly {
			r++
		}
		return r
	}
	pins = slices.Clone(pins)
	slices.SortFunc(pins, func(a, b FixedExit) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), strings.Compare(a.UserID+a.SquadID, b.UserID+b.SquadID))
	})
	return pins
}

// PinsFor returns the exits to which a user is pinned: one for all traffic and one for the
// AI domains only. Either is empty if there is none. It follows the same precedence as
// Compile, so that subscriptions and nodes always agree.
func PinsFor(pins []FixedExit, userID string, inSquad func(squadID string) bool) (all, ai string) {
	for _, pin := range sortPins(pins) {
		if pin.UserID != userID && (pin.SquadID == "" || !inSquad(pin.SquadID)) {
			continue
		}
		if !pin.AIOnly {
			return pin.ExitNodeID, ai // catches everything that later pins could match
		}
		if ai == "" {
			ai = pin.ExitNodeID
		}
	}
	return "", ai
}

// Validate checks the shape and the exit. Whether the user or squad exists is checked
// by the store.
func (f FixedExit) Validate(nodes []Node) error {
	if (f.UserID == "") == (f.SquadID == "") {
		return errors.New("exactly one of user_id and squad_id is required")
	}
	return checkExit(nodes, f.ExitNodeID, "exit_node_id")
}

// State is everything that Compile depends on. It is only read.
type State struct {
	Nodes      []Node
	Links      map[string]ServiceLink // by exit node ID
	Cascades   []Cascade
	FixedExits []FixedExit
	// SquadMembers holds the user IDs of the squads in FixedExits.
	SquadMembers map[string][]string
	// SwitchedUsers have chosen to leave their AI-only pin while its exit is down. Pins for
	// all traffic are not affected.
	SwitchedUsers map[string]bool
	AI            AIDomainConfig
	// ActiveAIExit is the choice of AIFailover; empty means no AI routing.
	ActiveAIExit string
	Warp         map[string]WarpConfig // by node ID
}

// Exits returns the sorted IDs of all nodes that need a service link: those which any
// resource may use as an exit now or after an AI failover.
func (s State) Exits() []string {
	var ids []string
	for _, c := range s.Cascades {
		ids = append(ids, c.ExitNodeIDs...)
	}
	for _, f := range s.FixedExits {
		ids = append(ids, f.ExitNodeID)
	}
	for _, tier := range s.AI.tiers(s.Nodes) {
		for _, n := range tier {
			ids = append(ids, n.ID)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// ServiceInbound is an inbound for other nodes together with its credentials.
type ServiceInbound struct {
	Inbound protocol.Inbound
	Users   []protocol.UserCredential
}

// NodeConfig is the routing part of the Xray config of one node. The zero value means
// that all traffic leaves the node directly.
type NodeConfig struct {
	Inbounds  []ServiceInbound
	Outbounds []json.RawMessage
	// Rules are in order of precedence and belong after the rule that blocks local
	// networks.
	Rules       []json.RawMessage
	Balancers   []json.RawMessage
	Observatory json.RawMessage // nil if no balancer needs it
}

// compiler collects the config of one node.
type compiler struct {
	state     State
	nodeID    string
	warp      *WarpConfig // nil if off
	outbounds map[string]map[string]any
	rules     []map[string]any
}

// Compile returns the routing config of a node. It is deterministic: the order of
// cascades, fixed exits, nodes and squad members does not matter, so an unchanged
// state never causes a new config version, which would restart Xray.
func Compile(state State, nodeID string) (NodeConfig, error) {
	c := &compiler{state: state, nodeID: nodeID, outbounds: make(map[string]map[string]any)}
	if warp, ok := state.Warp[nodeID]; ok && warp.Enabled {
		c.warp = &warp
		c.outbounds[tagWarp] = warp.outbound()
	}

	var out NodeConfig
	if link, ok := state.Links[nodeID]; ok && slices.Contains(state.Exits(), nodeID) {
		out.Inbounds = []ServiceInbound{link.inbound()}
		// First of all rules: traffic from another node must leave here. Forwarding it
		// again could send it in circles between nodes that are each other's exit.
		c.addEgress("inboundTag", []string{ServiceInboundTag})
	}
	c.addFixedExits()
	c.addDomains()
	balanced := c.addCascade()
	if c.warp != nil && c.warp.Mode == WarpAll {
		c.addRule(tagWarp, nil)
	}

	tags := make([]string, 0, len(c.outbounds))
	for tag := range c.outbounds {
		tags = append(tags, tag)
	}
	slices.Sort(tags)
	for _, tag := range tags {
		if err := appendJSON(&out.Outbounds, c.outbounds[tag]); err != nil {
			return NodeConfig{}, err
		}
	}
	for _, rule := range c.rules {
		if err := appendJSON(&out.Rules, rule); err != nil {
			return NodeConfig{}, err
		}
	}
	if len(balanced) > 0 {
		if err := appendJSON(&out.Balancers, map[string]any{
			"tag": tagCascadeBalancer, "selector": balanced, "strategy": map[string]any{"type": "leastPing"},
			// Blocking beats leaving from the entry, where the user does not expect it.
			"fallbackTag": tagBlock,
		}); err != nil {
			return NodeConfig{}, err
		}
		observatory, err := json.Marshal(map[string]any{
			"subjectSelector": balanced, "probeUrl": observatoryURL, "probeInterval": observatoryInterval,
			// Probing one after another would delay the first usable result per exit.
			"enableConcurrency": true,
		})
		if err != nil {
			return NodeConfig{}, err
		}
		out.Observatory = observatory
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

// addRule appends a rule. Without conditions it matches everything.
func (c *compiler) addRule(outboundTag string, conditions map[string]any) {
	// Xray refuses rules without any condition, hence the one that is always true.
	rule := map[string]any{"type": "field", "network": "tcp,udp", "outboundTag": outboundTag}
	for k, v := range conditions {
		rule[k] = v
	}
	c.rules = append(c.rules, rule)
}

// egressTag is the outbound for traffic that leaves at this node, apart from the
// domains of WarpDomains.
func (c *compiler) egressTag() string {
	if c.warp != nil && c.warp.Mode == WarpAll {
		return tagWarp
	}
	return tagDirect
}

// addAIEgress lets the AI traffic of users leave at this node. With WARP for selected
// domains only the domains on both lists use WARP: a rule without this intersection would
// also catch the ordinary traffic of the users, which the pin must not touch.
func (c *compiler) addAIEgress(users, domains []string) {
	if c.warp != nil && c.warp.Mode == WarpDomains {
		if both := intersectDomains(c.warp.Domains, domains); len(both) > 0 {
			c.addRule(tagWarp, map[string]any{"user": users, "domain": domainMatchers(both)})
		}
	}
	c.addRule(c.egressTag(), map[string]any{"user": users, "domain": domainMatchers(domains)})
}

// addEgress lets the traffic that matches the condition leave at this node.
func (c *compiler) addEgress(key string, value any) {
	if c.warp != nil && c.warp.Mode == WarpDomains {
		c.addRule(tagWarp, map[string]any{key: value, "domain": domainMatchers(c.warp.Domains)})
	}
	c.addRule(c.egressTag(), map[string]any{key: value})
}

// exit returns the outbound tag for an exit on another node and adds the outbound. A
// node without link or address yields the block outbound: traffic must not leave from
// the wrong place just because an exit is not ready.
func (c *compiler) exit(nodeID string) string {
	link, ok := c.state.Links[nodeID]
	node := findNode(c.state.Nodes, nodeID)
	if !ok || node == nil || node.Address == "" {
		return tagBlock
	}
	tag := exitTag(nodeID)
	c.outbounds[tag] = link.outbound(node.Address)
	return tag
}

// addFixedExits adds the rules of all pins in the order of sortPins.
func (c *compiler) addFixedExits() {
	aiDomains := c.state.AI.PinDomains()
	for _, pin := range sortPins(c.state.FixedExits) {
		users := []string{pin.UserID}
		if pin.UserID == "" {
			users = slices.Clone(c.state.SquadMembers[pin.SquadID])
			slices.Sort(users)
		}
		if pin.AIOnly {
			users = slices.DeleteFunc(users, func(id string) bool { return c.state.SwitchedUsers[id] })
		}
		if len(users) == 0 {
			continue // a rule with an empty user list would match everybody
		}
		if pin.AIOnly {
			if pin.ExitNodeID == c.nodeID {
				c.addAIEgress(users, aiDomains)
			} else {
				c.addRule(c.exit(pin.ExitNodeID), map[string]any{"user": users, "domain": domainMatchers(aiDomains)})
			}
			continue
		}
		// Users are matched by the label of their credential, which is the user ID.
		if pin.ExitNodeID == c.nodeID {
			c.addEgress("user", users)
		} else {
			c.addRule(c.exit(pin.ExitNodeID), map[string]any{"user": users})
		}
	}
}

// addDomains adds the rules for AI domains and for WARP with selected domains.
func (c *compiler) addDomains() {
	addWarp := func() {
		if c.warp != nil && c.warp.Mode == WarpDomains {
			c.addRule(tagWarp, map[string]any{"domain": domainMatchers(c.warp.Domains)})
		}
	}
	active := c.state.ActiveAIExit
	if !c.state.AI.Enabled || active == "" {
		addWarp()
		return
	}
	ai := map[string]any{"domain": domainMatchers(c.state.AI.Domains)}
	if active == c.nodeID {
		// AI traffic stays on this node, so its WARP applies here as it does to AI
		// traffic from the other nodes.
		addWarp()
		c.addRule(c.egressTag(), ai)
		return
	}
	c.addRule(c.exit(active), ai)
	addWarp()
}

// addCascade routes the remaining traffic of an entry node to its exits. It returns the
// tags to balance, which are empty if there is only one exit.
func (c *compiler) addCascade() []string {
	i := slices.IndexFunc(c.state.Cascades, func(cascade Cascade) bool { return cascade.EntryNodeID == c.nodeID })
	if i < 0 {
		return nil
	}
	var tags []string
	for _, id := range c.state.Cascades[i].ExitNodeIDs {
		if tag := c.exit(id); tag != tagBlock {
			tags = append(tags, tag)
		}
	}
	slices.Sort(tags)
	switch len(tags) {
	case 0:
		c.addRule(tagBlock, nil)
		return nil
	case 1:
		c.addRule(tags[0], nil)
		return nil
	}
	c.rules = append(c.rules, map[string]any{"type": "field", "network": "tcp,udp", "balancerTag": tagCascadeBalancer})
	return tags
}
