package api

// This file lets internal/netproxy reach the internet through the nodes of the panel.
//
// Data flow: while the egress bridge is on, the store holds a technical account. inboundAccess
// hands it to all inbounds, and Targets renders it into client configs for the local Xray process.
//
// Boundary: the account is not a User. It has no subscription, and lists, bills, limits, traffic
// counters and the Telegram bot do not know it.

import (
	"cmp"
	"net/netip"
	"slices"

	"github.com/NeciMNK/orbita/internal/netproxy"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/protocol"
)

// techUsername is the name of the technical account in the state file and the audit log.
const techUsername = "panel-tech"

// internalAccount is an account of the panel itself. It is replaced as a whole and never changed.
type internalAccount struct {
	ID         string `json:"id"`
	Username   string `json:"username"`
	VLESSUUID  string `json:"vless_uuid"`  // a credential
	IsInternal bool   `json:"is_internal"` // always true; tells readers of the file what it is
}

// ensureTechAccount creates the technical account and reports whether it was missing.
func (s *MemoryStore) ensureTechAccount() bool {
	s.mu.Lock()
	defer s.unlock()
	if s.techAccount != nil {
		return false
	}
	s.techAccount = &internalAccount{ID: newUUID(), Username: techUsername, VLESSUUID: newUUID(), IsInternal: true}
	s.record("egress_bridge.account_create", "internal_account", s.techAccount.ID, systemActor, map[string]any{"username": techUsername})
	return true
}

// removeTechAccount deletes the technical account and reports whether there was one.
func (s *MemoryStore) removeTechAccount() bool {
	s.mu.Lock()
	defer s.unlock()
	if s.techAccount == nil {
		return false
	}
	id := s.techAccount.ID
	s.techAccount = nil
	s.record("egress_bridge.account_delete", "internal_account", id, systemActor, map[string]any{"username": techUsername})
	return true
}

// EgressBridgeSource implements netproxy.BridgeSource on top of the store and the hub.
type EgressBridgeSource struct {
	store    *MemoryStore
	hub      *nodecontrol.Hub
	routing  *RoutingService
	registry *protocol.Registry
}

var _ netproxy.BridgeSource = (*EgressBridgeSource)(nil)

// NewEgressBridgeSource returns the source for the egress bridge of the panel.
func NewEgressBridgeSource(store *MemoryStore, hub *nodecontrol.Hub, routing *RoutingService, registry *protocol.Registry) *EgressBridgeSource {
	return &EgressBridgeSource{store: store, hub: hub, routing: routing, registry: registry}
}

// Enable implements netproxy.BridgeSource.
func (e *EgressBridgeSource) Enable() {
	if e.store.ensureTechAccount() {
		e.routing.Reconcile() // the nodes get the account with their next heartbeat
	}
}

// Disable implements netproxy.BridgeSource.
func (e *EgressBridgeSource) Disable() {
	if e.store.removeTechAccount() {
		e.routing.Reconcile()
	}
}

// Targets implements netproxy.BridgeSource. It returns one target per enabled host on a healthy
// node on another server: direct hosts first, as relays are expensive, and idle nodes first.
func (e *EgressBridgeSource) Targets() []netproxy.BridgeTarget {
	e.store.mu.RLock()
	account, panelNode := e.store.techAccount, e.store.edgeProxy.PanelNodeID
	e.store.mu.RUnlock()
	if account == nil {
		return nil
	}
	nodes := make(map[string]nodecontrol.Node)
	for _, n := range e.hub.Nodes() {
		// A node on the server of the panel has the same blocked network.
		ip, err := netip.ParseAddr(n.RemoteIP)
		local := n.ID == panelNode || err == nil && ip.Unmap().IsLoopback()
		if n.Status == nodecontrol.StatusOnline && !local {
			nodes[n.ID] = n
		}
	}
	type candidate struct {
		target netproxy.BridgeTarget
		relay  bool
		load   float64
	}
	var found []candidate
	for _, h := range e.store.Hosts() {
		n, ok := nodes[h.Inbound.NodeID]
		if !ok || !h.Enabled || !e.hub.RunsOnXray(h.Inbound.Protocol) {
			continue
		}
		driver, ok := e.registry.Get(h.Inbound.Protocol)
		if !ok {
			continue
		}
		out, err := driver.RenderClient(e.store.publicHost(h), protocol.UserCredential{UUID: account.VLESSUUID}, protocol.SubFormatXray)
		if err != nil || len(out.JSON) == 0 {
			continue // no subscription contains such a host either
		}
		found = append(found, candidate{
			netproxy.BridgeTarget{NodeID: n.ID, NodeName: n.Name, Outbound: out.JSON}, h.IsWhitelistRelay, n.LoadScore,
		})
	}
	slices.SortStableFunc(found, func(a, b candidate) int {
		if a.relay != b.relay {
			if a.relay {
				return 1
			}
			return -1
		}
		return cmp.Compare(a.load, b.load)
	})
	out := make([]netproxy.BridgeTarget, len(found))
	for i, c := range found {
		out[i] = c.target
	}
	return out
}
