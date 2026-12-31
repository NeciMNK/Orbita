package api

// This file gives the nodes the inbounds of their hosts.
//
// Data flow: RoutingService.Reconcile calls assignInbounds for every node, at the start of the
// panel, after each change of a host and with every tick. The hub renders the result and raises
// the config version only if it differs. New, expired and blocked users therefore follow with the
// next tick, at the latest after nodecontrol.SyncInterval.

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/protocol"
	"github.com/NeciMNK/orbita/internal/routing"
)

// inboundUsers returns the credentials of all users who may connect now. They must match those in
// the subscriptions; see internal/subserver. The user ID is the label for traffic reports.
func (s *MemoryStore) inboundUsers() []protocol.UserCredential {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]protocol.UserCredential, 0, len(s.users))
	for _, u := range s.users {
		// The effective status, so that a lapsed expiry or quota closes the access by itself.
		if s.effective(u).Status == StatusActive {
			out = append(out, protocol.UserCredential{Email: u.ID, UUID: u.VLESSUUID})
		}
	}
	return out
}

// assignInbounds hands the inbounds of the enabled hosts of a node to the hub. It requires r.mu to
// be held. Inbounds that Xray cannot serve are left out and logged, because the hub refuses a
// config as a whole, and one mistake must not take down all other hosts of the node.
func (r *RoutingService) assignInbounds(nodeID string, hosts []Host, users []protocol.UserCredential) error {
	var inbounds []nodecontrol.NodeInbound
	var skipped []string
	tags := make(map[string]protocol.Inbound)
	for _, h := range nodeHosts(hosts, nodeID) {
		in := h.Inbound
		first, used := tags[in.Tag]
		switch {
		case !r.hub.RunsOnXray(in.Protocol):
			skipped = append(skipped, fmt.Sprintf("%s: %s does not run on Xray", in.Tag, in.Protocol))
		case in.Tag == routing.ServiceInboundTag:
			skipped = append(skipped, in.Tag+": the tag is reserved")
		case used:
			// Several hosts may lead to one inbound, such as a direct host and a relay.
			if !reflect.DeepEqual(first, in) {
				skipped = append(skipped, in.Tag+": the tag is used by another inbound")
			}
		default:
			tags[in.Tag] = in
			inbounds = append(inbounds, nodecontrol.NodeInbound{Inbound: in, Users: users})
		}
	}
	// A node that was adopted after a loss of the state keeps what it runs, until this panel
	// knows better. An empty config would disconnect all of its users.
	if len(inbounds) == 0 && !r.hub.HasConfig(nodeID) {
		r.logSkipped(nodeID, skipped)
		return nil
	}
	err := r.hub.SetInbounds(nodeID, inbounds)
	if errors.Is(err, nodecontrol.ErrInvalid) {
		inbounds = slices.DeleteFunc(inbounds, func(in nodecontrol.NodeInbound) bool {
			problem := r.hub.CheckInbound(in)
			if problem != nil {
				skipped = append(skipped, problem.Error())
			}
			return problem != nil
		})
		err = r.hub.SetInbounds(nodeID, inbounds)
	}
	r.logSkipped(nodeID, skipped)
	return err
}

// logSkipped logs the inbounds that a node does not get, but only when they change: Reconcile
// runs every few seconds.
func (r *RoutingService) logSkipped(nodeID string, skipped []string) {
	text := strings.Join(skipped, "; ")
	if text != "" && text != r.skippedInbounds[nodeID] {
		r.logger.Warn("some inbounds are not served by the node", "node_id", nodeID, "inbounds", text)
	}
	r.skippedInbounds[nodeID] = text
}

// checkInboundTag refuses a host whose inbound the node would not get, because its tag is taken.
// Subscriptions would offer the host although nothing listens there.
func (s *server) checkInboundTag(h Host) error {
	if h.Inbound.Tag == routing.ServiceInboundTag {
		return errors.New("inbound.tag is reserved")
	}
	if h.Inbound.NodeID == "" {
		return nil
	}
	for _, other := range s.Store.Hosts() {
		if other.Inbound.NodeID == h.Inbound.NodeID && other.Inbound.Tag == h.Inbound.Tag && !reflect.DeepEqual(other.Inbound, h.Inbound) {
			return errors.New("inbound.tag is already used by a different inbound on this node")
		}
	}
	return nil
}

// reconcileNodes applies a change of the hosts at once instead of with the next tick.
func (s *server) reconcileNodes() {
	if s.Routing != nil {
		s.Routing.Reconcile()
	}
}
