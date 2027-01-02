package api

// This file connects the store, internal/routing, internal/homenet and the node hub.

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/NeciMNK/orbita/internal/access"
	"github.com/NeciMNK/orbita/internal/acme"
	"github.com/NeciMNK/orbita/internal/edgeproxy"
	"github.com/NeciMNK/orbita/internal/homenet"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/ports"
	"github.com/NeciMNK/orbita/internal/routing"
)

// RoutingService keeps the server-side routing of all nodes up to date.
//
// Data flow: Reconcile reads the resources from the store and the node health from the
// hub, lets routing.AIFailover choose the AI exit, compiles the config of every node
// and hands it to the hub. It always computes everything, so a missed event cannot
// leave a node with outdated routing for longer than one interval.
type RoutingService struct {
	store    *MemoryStore
	hub      *nodecontrol.Hub
	failover *routing.AIFailover
	logger   *slog.Logger

	// mu is held for a whole Reconcile, so that an older state cannot overwrite a newer
	// one. Lock order: mu, then the locks inside the store, the failover and the hub,
	// which are never held together by this type.
	mu sync.Mutex
	// edgeProblems is the result of the latest Reconcile by node ID; see edgeproxy.go.
	edgeProblems map[string][]edgeproxy.Problem
	// skippedInbounds is what was logged last by node ID; see node_inbounds.go.
	skippedInbounds map[string]string
	certificates    *acme.Manager // may be nil
}

// NewRoutingService returns a service for the given store and hub. The notifier may be
// nil; events are then only logged.
func NewRoutingService(store *MemoryStore, hub *nodecontrol.Hub, notifier ports.Notifier, logger *slog.Logger) *RoutingService {
	if logger == nil {
		logger = slog.Default()
	}
	return &RoutingService{
		store: store, hub: hub, failover: routing.NewAIFailover(notifier, logger), logger: logger,
		edgeProblems: make(map[string][]edgeproxy.Problem), skippedInbounds: make(map[string]string),
	}
}

// Run reconciles at the pace of the heartbeats, from which node health is derived, until
// ctx ends.
func (r *RoutingService) Run(ctx context.Context) {
	ticker := time.NewTicker(nodecontrol.SyncInterval)
	defer ticker.Stop()
	for {
		r.Reconcile()
		r.failover.Deliver(ctx) // not under r.mu, because a notifier may be slow
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}

// Reconcile computes and assigns the routing and the inbounds of all nodes. Errors are logged and do not
// stop the other nodes; the next call tries again.
func (r *RoutingService) Reconcile() {
	r.mu.Lock()
	defer r.mu.Unlock()
	hubNodes := r.hub.Nodes()
	nodes := routingNodes(hubNodes)
	state, err := r.store.routingState(nodes)
	if err != nil {
		r.logger.Error("collect routing state", "error", err)
		return
	}
	state.ActiveAIExit = r.failover.Evaluate(state.AI, nodes)
	home := r.store.homeState()
	policies, edgeNodes := make(map[string]access.Policy, len(hubNodes)), make(map[string]bool)
	for _, n := range hubNodes {
		policies[n.ID] = n.AccessPolicy
	}
	hosts, users := r.store.Hosts(), r.store.inboundAccess(policies)
	for _, n := range hubNodes {
		if n.EdgeProxyActive {
			edgeNodes[n.ID] = true
		}
		homeAccess, err := homenet.CompileAccessRules(home, n.ID)
		if err != nil {
			// Fail closed: homeAccess is empty now, so the node blocks all home networks. Keeping
			// the previous rules could preserve access that was just revoked.
			r.logger.Error("compile home network access, denying all", "node_id", n.ID, "error", err)
		}
		config, err := routing.Compile(state, n.ID)
		if err == nil {
			overlay := newOverlay(config, homeAccess)
			if overlay.Edge, err = r.edge(n, hosts, overlay); err == nil {
				err = r.hub.SetOverlay(n.ID, overlay)
			}
		}
		// Only after the overlay: it moves inbounds behind Nginx, so a new one must never appear
		// on a public port first. After a restart, the hub also needs the overlay again before it
		// renders anything, or the node would lose its routing for a moment.
		if err == nil {
			err = r.assignInbounds(n.ID, hosts, users)
		}
		if err != nil {
			r.logger.Error("assign config to node", "node_id", n.ID, "error", err)
		}
	}
	r.store.SetEdgeNodes(edgeNodes)
	// Soon, and not with the next tick: if a crash took the config version back, a node could
	// get a different config under a version that it already runs, and would ignore it.
	_ = r.store.Flush() // logged there
}

// nodes returns the nodes in the form that internal/routing uses.
func (r *RoutingService) nodes() []routing.Node { return routingNodes(r.hub.Nodes()) }

func routingNodes(nodes []nodecontrol.Node) []routing.Node {
	out := make([]routing.Node, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, routing.Node{
			ID: n.ID, Name: n.Name, Address: n.Address, CountryCode: n.CountryCode, Load: n.LoadScore,
			// A degraded node has no working Xray and thus cannot be an exit.
			Healthy: n.Status == nodecontrol.StatusOnline,
		})
	}
	return out
}

// newOverlay converts between the packages, which do not know each other. An empty
// config yields the zero Overlay.
func newOverlay(c routing.NodeConfig, home homenet.NodeAccess) nodecontrol.Overlay {
	overlay := nodecontrol.Overlay{
		Outbounds: append(c.Outbounds, home.Outbounds...), HomeRules: home.Rules,
		Rules: c.Rules, Balancers: c.Balancers, Observatory: c.Observatory,
	}
	for _, in := range c.Inbounds {
		overlay.Inbounds = append(overlay.Inbounds, nodecontrol.NodeInbound{Inbound: in.Inbound, Users: in.Users})
	}
	return overlay
}

// errCascadeCycle refuses a cascade that would lead traffic back to its entry node.
var errCascadeCycle = errors.New("cascade would create a routing cycle")

// closesCycle reports whether a cascade from entry to exits would complete a cycle of any
// length with the existing ones. It is a depth-first search for a way from the exits back to
// the entry. Cycles that do not contain the new cascade, which older versions accepted, are
// not reported, so they cannot block unrelated changes.
func closesCycle(cascades []routing.Cascade, entry string, exits []string) bool {
	next := make(map[string][]string, len(cascades))
	for _, c := range cascades {
		next[c.EntryNodeID] = append(next[c.EntryNodeID], c.ExitNodeIDs...)
	}
	visited := make(map[string]bool) // also ends the search in an old cycle
	var leadsBack func(id string) bool
	leadsBack = func(id string) bool {
		if id == entry {
			return true
		}
		if visited[id] {
			return false
		}
		visited[id] = true
		return slices.ContainsFunc(next[id], leadsBack)
	}
	return slices.ContainsFunc(exits, leadsBack)
}

// Topology returns the snapshot of the hub with the routing added.
func (r *RoutingService) Topology() nodecontrol.TopologySnapshot {
	snapshot := r.hub.Topology()
	status := make(map[string]nodecontrol.NodeStatus, len(snapshot.Nodes))
	for _, n := range snapshot.Nodes {
		status[n.ID] = n.Status
		if warp, ok := r.store.Warp(n.ID); ok && warp.Enabled {
			snapshot.WarpNodes = append(snapshot.WarpNodes, nodecontrol.TopologyWarp{NodeID: n.ID, Mode: string(warp.Mode)})
		}
	}
	route := func(id, name, source, target string) (nodecontrol.TopologyRoute, bool) {
		from, okFrom := status[source]
		to, okTo := status[target]
		return nodecontrol.TopologyRoute{
			ID: id, Name: name, Source: source, Target: target, Status: nodecontrol.WorseStatus(from, to),
		}, okFrom && okTo && source != target // a link needs two known ends
	}
	for _, c := range r.store.Cascades() {
		for _, exit := range c.ExitNodeIDs {
			if link, ok := route(c.ID, c.Name, c.EntryNodeID, exit); ok {
				snapshot.CascadeLinks = append(snapshot.CascadeLinks, link)
			}
		}
	}
	for _, h := range r.store.Hosts() {
		if !h.IsWhitelistRelay || !h.Enabled {
			continue
		}
		if link, ok := route(h.ID, h.Name, h.RelayNodeID, h.Inbound.NodeID); ok {
			snapshot.RelayLinks = append(snapshot.RelayLinks, link)
		}
	}
	active := r.failover.Active()
	for _, id := range r.store.AIDomains().Candidates(r.nodes()) {
		snapshot.AIExits = append(snapshot.AIExits, nodecontrol.TopologyAIExit{NodeID: id, Active: id == active})
	}
	for _, n := range r.homeNetworks() {
		snapshot.HomeNetworks = append(snapshot.HomeNetworks, nodecontrol.TopologyHomeNetwork{
			ID: n.ID, Name: n.Name, NodeID: n.NodeID, TunnelType: string(n.TunnelType), Subnets: n.Subnets, Status: string(n.Status),
		})
	}
	return snapshot
}

// hasNode reports whether the hub knows the node.
func (r *RoutingService) hasNode(id string) bool {
	return slices.ContainsFunc(r.hub.Nodes(), func(n nodecontrol.Node) bool { return n.ID == id })
}
