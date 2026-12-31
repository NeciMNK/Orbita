package nodecontrol

// This file decides whether a silent node is really down. A missing heartbeat may just as
// well mean that the path between master and node is broken, and a false alarm moves users
// and restarts Xray on other nodes.
//
// A node passes through these stages, which are derived from the time of the last heartbeat:
//
//	reachable -> suspect   heartbeats are missing for offlineAfter; the status stays
//	suspect   -> isolated  after the hold time, if a peer can still connect: degraded
//	suspect   -> dead      after the hold time otherwise: offline
//
// Any heartbeat makes the node reachable again. Nodes accept no connections from the master,
// so it hands the probes to the peers in the answers to their heartbeats, and the results
// come with the next ones.

import (
	"errors"
	"slices"
	"strings"
	"time"
)

const (
	// DefaultDownHold is long enough for several rounds of peer probes and for a reboot of a
	// router on the way.
	DefaultDownHold = time.Minute

	// probeInterval is the pause before the same peer is asked again.
	probeInterval = 15 * time.Second
	// probeValid is how long a successful probe proves that a node is alive.
	probeValid = time.Minute
	// probeShown is how long results stay visible to admins.
	probeShown = 10 * time.Minute
	// probeFor is how long after the last heartbeat peers keep trying.
	probeFor = time.Hour
	// manualProbeFor is the time in which peers pick up a check requested by an admin.
	manualProbeFor = 30 * time.Second

	maxPeersPerNode   = 3 // probing one node in the same interval
	maxProbesPerSync  = 8 // for one peer
	maxPendingSpeeds  = 1000
	maxReportedSpeed  = 1_000_000 // Mbit/s
	maxReportedMillis = 60_000
)

// ErrCannotProbe means that no peer can check the node.
var ErrCannotProbe = errors.New("the node has no known address and TCP port, or no other node is reachable")

// reach is a stage of the diagram above.
type reach int

const (
	reachable reach = iota
	suspect
	isolated
	dead
)

// declaredState is what has been announced about a node.
type declaredState int

const (
	declaredUp declaredState = iota
	declaredIsolated
	declaredDown
)

// peerRequest is a probe handed to a peer.
type peerRequest struct {
	askedAt time.Time
	result  *PeerProbe // of the latest answer; nil if there was none
}

// setRemoteIP stores a known address and reports whether it is a new one.
func (n *nodeState) setRemoteIP(ip string) bool {
	if ip == "" || ip == n.remoteIP {
		return false
	}
	n.remoteIP = ip
	return true
}

// reachability returns the stage of a node that has reported at least once, and since when
// heartbeats are missing. It requires h.mu to be held.
func (h *Hub) reachability(n *nodeState) (reach, time.Time) {
	from := n.lastSeen
	if n.declared != declaredDown && h.startedAt.After(from) {
		from = h.startedAt // the time in which this master was off is no silence of the node
	}
	now := h.now()
	silent := now.Sub(from) - offlineAfter
	switch {
	case silent <= 0:
		return reachable, time.Time{}
	case silent <= h.opts.DownHold && n.declared != declaredDown:
		return suspect, n.lastSeen
	}
	for _, p := range n.probes {
		if p.result != nil && p.result.Reachable && now.Sub(p.result.CheckedAt) <= probeValid {
			return isolated, n.lastSeen
		}
	}
	return dead, n.lastSeen
}

// probeTarget returns where peers can reach the node. It requires h.mu to be held.
func (h *Hub) probeTarget(n *nodeState) (ProbeRequest, bool) {
	address := n.spec.Address
	if address == "" {
		address = n.remoteIP
	}
	var ports []int
	if h.opts.Ports != nil {
		ports = h.opts.Ports(n.id)
	}
	// Service inbounds of the routing are always plain TCP.
	for _, in := range slices.Concat(n.inbounds, n.overlay.Inbounds) {
		if in.Inbound.Network == "tcp" {
			ports = append(ports, in.Inbound.ListenPort)
		}
	}
	if address == "" || len(ports) == 0 {
		return ProbeRequest{}, false
	}
	return ProbeRequest{NodeID: n.id, Address: address, Port: slices.Min(ports)}, true
}

// probesFor returns the nodes that the peer should check now and notes that it was asked. It
// requires h.mu to be held.
func (h *Hub) probesFor(peer *nodeState) []ProbeRequest {
	var out []ProbeRequest
	now := h.now()
	for _, n := range h.nodes {
		if n == peer || n.lastSeen.IsZero() || len(out) >= maxProbesPerSync {
			continue
		}
		stage, _ := h.reachability(n)
		if !(stage != reachable && now.Sub(n.lastSeen) < probeFor) && !now.Before(n.probeUntil) {
			continue
		}
		busy := 0
		for _, p := range n.probes {
			if now.Sub(p.askedAt) < probeInterval {
				busy++
			}
		}
		own := n.probes[peer.id]
		if busy >= maxPeersPerNode || own != nil && now.Sub(own.askedAt) < probeInterval {
			continue
		}
		target, ok := h.probeTarget(n)
		if !ok {
			continue
		}
		if own == nil {
			own = &peerRequest{}
			if n.probes == nil {
				n.probes = make(map[string]*peerRequest)
			}
			n.probes[peer.id] = own
		}
		own.askedAt = now
		out = append(out, target)
	}
	return out
}

// takeProbeResults stores the answers of a peer. Only requested ones count, so that a
// compromised node cannot vouch for others at will. It requires h.mu to be held.
func (h *Hub) takeProbeResults(peer *nodeState, results []ProbeResult) {
	now := h.now().UTC()
	for _, r := range results[:min(len(results), maxProbesPerSync)] {
		n := h.nodes[r.NodeID]
		if n == nil || n.probes[peer.id] == nil || now.Sub(n.probes[peer.id].askedAt) > probeValid {
			continue
		}
		result := &PeerProbe{
			PeerID: peer.id, PeerName: peer.spec.Name, Reachable: r.Reachable, CheckedAt: now,
			RTTMs: min(max(r.RTTMs, 0), maxReportedMillis),
		}
		if !r.Reachable {
			result.Error = truncate(r.Error, maxErrorLength)
		}
		n.probes[peer.id].result = result
	}
}

// peerProbes returns the recent results, newest first. It requires h.mu to be held.
func (h *Hub) peerProbes(n *nodeState) []PeerProbe {
	out := []PeerProbe{} // never null in JSON
	for _, p := range n.probes {
		if p.result != nil && h.now().Sub(p.result.CheckedAt) <= probeShown {
			out = append(out, *p.result)
		}
	}
	slices.SortFunc(out, func(a, b PeerProbe) int {
		if c := b.CheckedAt.Compare(a.CheckedAt); c != 0 {
			return c
		}
		return strings.Compare(a.PeerID, b.PeerID)
	})
	return out
}

// ProbePeer asks other nodes to check the node now, whatever its state is. It returns the IDs
// of the nodes that can answer. The results appear in Node.PeerProbes after the next two
// heartbeats of a peer.
func (h *Hub) ProbePeer(nodeID string) ([]string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := h.nodes[nodeID]
	if n == nil {
		return nil, ErrNotFound
	}
	if n.lastSeen.IsZero() {
		return nil, ErrCannotProbe
	}
	var peers []string
	for _, peer := range h.nodes {
		if peer == n || peer.lastSeen.IsZero() {
			continue
		}
		if stage, _ := h.reachability(peer); stage == reachable {
			peers = append(peers, peer.id)
		}
	}
	if _, ok := h.probeTarget(n); !ok || len(peers) == 0 {
		return nil, ErrCannotProbe
	}
	slices.Sort(peers)
	n.probeUntil = h.now().Add(manualProbeFor)
	for _, p := range n.probes {
		p.askedAt = time.Time{} // do not wait for the end of the interval
	}
	return peers, nil
}

// TransitionKind tells what happened to a node.
type TransitionKind string

// Transitions. TransitionIsolated means that the node is silent but its peers reach it.
const (
	TransitionUp       TransitionKind = "up"
	TransitionIsolated TransitionKind = "isolated"
	TransitionDown     TransitionKind = "down"
)

// NodeTransition is a change that is worth an alert.
type NodeTransition struct {
	Node Node
	Kind TransitionKind
}

// TakeTransitions returns the changes since the last call, sorted by node name. It has to be
// called regularly by a single caller, as nothing else notices that a node stays silent.
func (h *Hub) TakeTransitions() []NodeTransition {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []NodeTransition
	for _, n := range h.nodes {
		if n.lastSeen.IsZero() {
			continue // never joined, so it cannot fail
		}
		stage, _ := h.reachability(n)
		next, kind := n.declared, TransitionUp
		switch {
		case stage == reachable:
			next = declaredUp
		case stage == dead:
			next, kind = declaredDown, TransitionDown
		case stage == isolated && n.declared == declaredUp:
			// A node that was declared down stays so until its agent reports.
			next, kind = declaredIsolated, TransitionIsolated
		}
		if next == n.declared {
			continue
		}
		n.declared = next
		h.changed()
		out = append(out, NodeTransition{Node: h.view(n), Kind: kind})
	}
	slices.SortFunc(out, func(a, b NodeTransition) int { return strings.Compare(a.Node.Name, b.Node.Name) })
	return out
}

// NodeSpeed is a speed test of a node.
type NodeSpeed struct {
	NodeID string
	SpeedSample
	At time.Time
}

// takeSpeed queues the speed test of a heartbeat. It requires h.mu to be held.
func (h *Hub) takeSpeed(n *nodeState, s *SpeedSample) {
	if s == nil {
		return
	}
	if len(h.speed) >= maxPendingSpeeds { // nobody fetches them
		h.speed = h.speed[1:]
	}
	h.speed = append(h.speed, NodeSpeed{NodeID: n.id, At: h.now().UTC(), SpeedSample: SpeedSample{
		DownloadMbps: clamp(s.DownloadMbps, maxReportedSpeed), LatencyMs: clamp(s.LatencyMs, maxReportedMillis),
	}})
}

// TakeSpeedSamples returns the speed tests received since the last call, oldest first.
func (h *Hub) TakeSpeedSamples() []NodeSpeed {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.speed
	h.speed = nil
	return out
}

// RequestSpeedTest asks the agent of a node for a speed test. Unknown nodes are ignored.
func (h *Hub) RequestSpeedTest(nodeID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if n := h.nodes[nodeID]; n != nil {
		n.speedWanted = true
	}
}
