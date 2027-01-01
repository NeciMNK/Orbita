package api

// This file decides which hosts a user gets: the access policies of nodes and hosts, and the hosts
// that are bound to groups and users.
//
// Data flow: usableHosts is used by SubscriptionSource.Catalog, so that no subscription format can
// contain a host that the user must not use. The access policies also decide which credentials a
// node accepts (see assignInbounds), because a user could keep the address of a server from before.
//
// Boundary: bound hosts only select what subscriptions contain. They are a matter of order and not
// of security, hence nodes do not enforce them.

import (
	"fmt"
	"net/http"
	"slices"

	"github.com/NeciMNK/orbita/internal/access"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/protocol"
	"github.com/NeciMNK/orbita/internal/shaper"
)

// maxBoundHosts bounds the list of a group or user.
const maxBoundHosts = 1000

// squadIDs returns the groups of a user in creation order, never nil. It requires s.mu to be held.
func (s *MemoryStore) squadIDs(userID string) []string {
	ids := []string{}
	for _, squad := range s.squads {
		if squad.members[userID] {
			ids = append(ids, squad.ID)
		}
	}
	return ids
}

// boundHosts returns the union of the hosts that are bound to the user and their groups. It is nil
// if nothing is bound anywhere, which means that there is no limit: a group without bound hosts
// neither limits the others nor lifts their limit. It requires s.mu to be held.
func (s *MemoryStore) boundHosts(u *User) map[string]bool {
	var out map[string]bool
	add := func(ids []string) {
		for _, id := range ids {
			if out == nil {
				out = make(map[string]bool)
			}
			out[id] = true
		}
	}
	add(u.BoundHostIDs)
	for _, squad := range s.squads {
		if squad.members[u.ID] {
			add(squad.BoundHostIDs)
		}
	}
	return out
}

// hostAdmits reports whether the policies of a host and of the nodes behind it admit a user. nodes
// holds the policies by node ID; a node without one is open.
func hostAdmits(h Host, nodes map[string]access.Policy, userID string, squadIDs []string) bool {
	return h.AccessPolicy.Allows(userID, squadIDs) && nodes[h.Inbound.NodeID].Allows(userID, squadIDs) &&
		(h.RelayNodeID == "" || nodes[h.RelayNodeID].Allows(userID, squadIDs))
}

// hostOpen reports whether everyone may use a host.
func hostOpen(h Host, nodes map[string]access.Policy) bool {
	return h.AccessPolicy.Open() && nodes[h.Inbound.NodeID].Open() && (h.RelayNodeID == "" || nodes[h.RelayNodeID].Open())
}

// usableHosts returns the enabled hosts for a user, each once and in creation order. It requires
// s.mu to be held.
func (s *MemoryStore) usableHosts(u *User, nodes map[string]access.Policy) []Host {
	bound, squads := s.boundHosts(u), s.squadIDs(u.ID)
	var out []Host
	for _, h := range s.hosts { // IDs are unique here, so a host in several groups occurs once
		if h.Enabled && (bound == nil || bound[h.ID]) && hostAdmits(h, nodes, u.ID, squads) {
			out = append(out, h)
		}
	}
	return out
}

// inboundAccess knows the credentials that each inbound accepts at one moment.
type inboundAccess struct {
	users  []protocol.UserCredential // who may connect at all
	squads [][]string                // groups of the user with the same index
	// internal are technical accounts of the panel, which no policy locks out.
	internal []protocol.UserCredential
	open     []protocol.UserCredential // users and internal
	nodes    map[string]access.Policy
	limits   map[string]shaper.UserLimit // by user ID; see speedLimit
}

// inboundAccess returns the credentials of all users who may connect now. They must match those in
// the subscriptions; see internal/subserver. The user ID is the label for traffic reports.
func (s *MemoryStore) inboundAccess(nodes map[string]access.Policy) inboundAccess {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := inboundAccess{
		nodes: nodes, users: make([]protocol.UserCredential, 0, len(s.users)), limits: make(map[string]shaper.UserLimit),
	}
	for _, u := range s.users {
		// The effective status, so that a lapsed expiry or quota closes the access by itself.
		if s.effective(u).Status == StatusActive {
			out.users = append(out.users, protocol.UserCredential{Email: u.ID, UUID: u.VLESSUUID})
			out.squads = append(out.squads, s.squadIDs(u.ID))
			if mbps := s.speedLimit(u); mbps > 0 {
				out.limits[u.ID] = shaper.LimitFromMbps(u.ID, mbps)
			}
		}
	}
	if t := s.techAccount; t != nil {
		out.internal = []protocol.UserCredential{{Email: t.ID, UUID: t.VLESSUUID}}
	}
	out.open = slices.Concat(out.users, out.internal)
	return out
}

// credentials returns who may use an inbound that is shared by the given hosts: everyone who is
// admitted by at least one of them.
func (a inboundAccess) credentials(hosts []Host) []protocol.UserCredential {
	if slices.ContainsFunc(hosts, func(h Host) bool { return hostOpen(h, a.nodes) }) {
		return a.open
	}
	out := []protocol.UserCredential{}
	for i, u := range a.users {
		if slices.ContainsFunc(hosts, func(h Host) bool { return hostAdmits(h, a.nodes, u.Email, a.squads[i]) }) {
			out = append(out, u)
		}
	}
	return append(out, a.internal...)
}

// checkPolicy reports whether the users and squads in a normalized policy exist. Those that the
// current policy contains already are accepted: a user may have been deleted since, and that must
// not keep an admin from saving the rest of the list. It requires s.mu to be held.
func (s *MemoryStore) checkPolicy(policy, current access.Policy) error {
	for _, id := range policy.AllowedUserIDs {
		if s.find(id) == nil && !slices.Contains(current.AllowedUserIDs, id) {
			return fmt.Errorf("%w: allowed_user_ids contains an unknown user", errInvalidReference)
		}
	}
	for _, id := range policy.AllowedSquadIDs {
		if s.squadIndex(id) < 0 && !slices.Contains(current.AllowedSquadIDs, id) {
			return fmt.Errorf("%w: allowed_squad_ids contains an unknown squad", errInvalidReference)
		}
	}
	return nil
}

// CheckAccessPolicy is checkPolicy for the policy of a node, which the hub stores.
func (s *MemoryStore) CheckAccessPolicy(policy, current access.Policy) error {
	policy, err := policy.Normalize()
	if err != nil {
		return err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.checkPolicy(policy, current)
}

// squadIndex requires s.mu to be held. It returns -1 for an unknown ID.
func (s *MemoryStore) squadIndex(id string) int {
	return slices.IndexFunc(s.squads, func(squad *Squad) bool { return squad.ID == id })
}

// checkBoundHosts reports whether the hosts exist. Hosts that are bound already are accepted even
// if they were deleted since. Deleting a host leaves it in the lists on purpose: a list that
// became empty would suddenly offer all hosts. It requires s.mu to be held.
func (s *MemoryStore) checkBoundHosts(ids, current []string) error {
	if len(ids) > maxBoundHosts {
		return fmt.Errorf("%w: bound_host_ids may contain at most %d hosts", errInvalidReference, maxBoundHosts)
	}
	for _, id := range ids {
		if s.hostIndex(id) < 0 && !slices.Contains(current, id) {
			return fmt.Errorf("%w: bound_host_ids contains an unknown host", errInvalidReference)
		}
	}
	return nil
}

// UpdateHostAccess replaces the access policy of a host.
func (s *MemoryStore) UpdateHostAccess(id string, policy access.Policy, actor Actor) (Host, error) {
	policy, err := policy.Normalize()
	if err != nil {
		return Host{}, err
	}
	s.mu.Lock()
	defer s.unlock()
	i := s.hostIndex(id)
	if i < 0 {
		return Host{}, fmt.Errorf("host %w", errNotFound)
	}
	if err := s.checkPolicy(policy, s.hosts[i].AccessPolicy); err != nil {
		return Host{}, err
	}
	s.hosts[i].AccessPolicy = policy
	s.changed("host.access_policy", "host", id, actor, policyPayload(policy))
	return s.hosts[i], nil
}

func policyPayload(p access.Policy) map[string]any {
	return map[string]any{"mode": string(p.Mode), "allowed_user_ids": p.AllowedUserIDs, "allowed_squad_ids": p.AllowedSquadIDs}
}

// recordNodeAccess audits a new policy of a node and raises the data version, so that no cached
// subscription contains the node any longer than it should.
func (s *MemoryStore) recordNodeAccess(nodeID string, policy access.Policy, actor Actor) {
	s.mu.Lock()
	defer s.unlock()
	s.changed("node.access_policy", "node", nodeID, actor, policyPayload(policy))
}

// ----- Endpoints -----

func (s *server) updateHostAccess(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	var policy access.Policy
	if !s.readPolicy(w, r, &policy) {
		return
	}
	host, err := s.Store.UpdateHostAccess(id, policy, s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.reconcileNodes()
	s.writeJSON(w, http.StatusOK, newHostInfo(host))
}

func (s *server) updateNodeAccess(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	var policy access.Policy
	if !s.readPolicy(w, r, &policy) {
		return
	}
	var current access.Policy
	for _, n := range s.Nodes.Nodes() {
		if n.ID == id {
			current = n.AccessPolicy
		}
	}
	if err := s.Store.CheckAccessPolicy(policy, current); err != nil {
		s.writeStoreError(w, err)
		return
	}
	node, err := s.Nodes.SetAccessPolicy(id, policy)
	if err != nil {
		s.writeNodeError(w, err)
		return
	}
	s.Store.recordNodeAccess(id, node.AccessPolicy, s.actor(r))
	s.reconcileNodes()
	s.writeJSON(w, http.StatusOK, scopedNodes(scope(r), []nodecontrol.Node{node})[0])
}

// readPolicy decodes a policy, or writes an error and returns false. The mode is required, since a
// forgotten one would open the host to everyone.
func (s *server) readPolicy(w http.ResponseWriter, r *http.Request, policy *access.Policy) bool {
	if !s.readJSON(w, r, policy) {
		return false
	}
	if policy.Mode == "" {
		s.writeError(w, http.StatusBadRequest, "mode is required")
		return false
	}
	return true
}
