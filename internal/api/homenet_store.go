package api

// This file holds the store operations for home networks and their access rules. Audit
// entries name what was changed but never contain tunnel parameters, which include
// credentials.

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/NeciMNK/orbita/internal/homenet"
)

// HomeNetworks returns all home networks sorted by name, including their credentials.
// Networks are never changed after creation, so copies may share their slices.
func (s *MemoryStore) HomeNetworks() []homenet.HomeNetwork {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := append([]homenet.HomeNetwork{}, s.homeNetworks...) // never null in JSON
	slices.SortFunc(out, func(a, b homenet.HomeNetwork) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// homeNetworkIndex requires s.mu to be held. It returns -1 for an unknown ID.
func (s *MemoryStore) homeNetworkIndex(id string) int {
	return slices.IndexFunc(s.homeNetworks, func(n homenet.HomeNetwork) bool { return n.ID == id })
}

// HomeNetwork returns a home network by ID, including its credentials.
func (s *MemoryStore) HomeNetwork(id string) (homenet.HomeNetwork, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	i := s.homeNetworkIndex(id)
	if i < 0 {
		return homenet.HomeNetwork{}, fmt.Errorf("home network %w", errNotFound)
	}
	return s.homeNetworks[i], nil
}

// CreateHomeNetwork adds a normalized network with a unique name. Networks on the same
// node must not overlap, or the traffic for one could end up in the other.
func (s *MemoryStore) CreateHomeNetwork(n homenet.HomeNetwork, actor Actor) (homenet.HomeNetwork, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, other := range s.homeNetworks {
		if other.Name == n.Name {
			return homenet.HomeNetwork{}, fmt.Errorf("home network name %w", errConflict)
		}
		if other.NodeID == n.NodeID && other.Overlaps(n) {
			return homenet.HomeNetwork{}, fmt.Errorf("a home network with overlapping subnets on this node %w", errConflict)
		}
	}
	n.ID = newUUID()
	n.Interface = n.InterfaceName()
	s.homeNetworks = append(s.homeNetworks, n)
	s.record("home_network.create", "home_network", n.ID, actor, map[string]any{
		"name": n.Name, "node_id": n.NodeID, "tunnel_type": string(n.TunnelType), "subnets": n.Subnets,
	})
	return n, nil
}

// DeleteHomeNetwork removes a network together with its access rules, like ON DELETE
// CASCADE would.
func (s *MemoryStore) DeleteHomeNetwork(id string, actor Actor) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.homeNetworkIndex(id)
	if i < 0 {
		return fmt.Errorf("home network %w", errNotFound)
	}
	name := s.homeNetworks[i].Name
	s.homeNetworks = slices.Delete(s.homeNetworks, i, i+1)
	s.accessRules = slices.DeleteFunc(s.accessRules, func(r homenet.AccessRule) bool { return r.HomeNetworkID == id })
	s.record("home_network.delete", "home_network", id, actor, map[string]any{"name": name})
	return nil
}

// AccessRules returns the rules of a home network in creation order.
func (s *MemoryStore) AccessRules(networkID string) ([]homenet.AccessRule, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.homeNetworkIndex(networkID) < 0 {
		return nil, fmt.Errorf("home network %w", errNotFound)
	}
	out := []homenet.AccessRule{} // never null in JSON
	for _, r := range s.accessRules {
		if r.HomeNetworkID == networkID {
			out = append(out, r)
		}
	}
	return out, nil
}

// CreateAccessRule adds a normalized rule. The network and the user or squad must exist,
// and the latter must not have a rule for the network yet.
func (s *MemoryStore) CreateAccessRule(r homenet.AccessRule, actor Actor) (homenet.AccessRule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.homeNetworkIndex(r.HomeNetworkID) < 0 {
		return homenet.AccessRule{}, fmt.Errorf("home network %w", errNotFound)
	}
	var exists bool
	switch r.PrincipalType {
	case homenet.PrincipalUser:
		exists = s.find(r.PrincipalID) != nil
	case homenet.PrincipalSquad:
		exists = slices.ContainsFunc(s.squads, func(squad *Squad) bool { return squad.ID == r.PrincipalID })
	}
	if !exists {
		return homenet.AccessRule{}, fmt.Errorf("%w: principal_id does not exist", errInvalidReference)
	}
	if slices.ContainsFunc(s.accessRules, func(other homenet.AccessRule) bool {
		return other.HomeNetworkID == r.HomeNetworkID && other.PrincipalType == r.PrincipalType && other.PrincipalID == r.PrincipalID
	}) {
		return homenet.AccessRule{}, fmt.Errorf("a rule for this user or squad %w", errConflict)
	}
	r.ID = newUUID()
	s.accessRules = append(s.accessRules, r)
	s.record("home_network.allow", "home_network", r.HomeNetworkID, actor, map[string]any{
		"rule_id": r.ID, "principal_type": string(r.PrincipalType), "principal_id": r.PrincipalID, "allowed_cidrs": r.AllowedCIDRs,
	})
	return r, nil
}

// DeleteAccessRule removes a rule of the given network.
func (s *MemoryStore) DeleteAccessRule(networkID, ruleID string, actor Actor) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.accessRules, func(r homenet.AccessRule) bool {
		return r.ID == ruleID && r.HomeNetworkID == networkID
	})
	if i < 0 {
		return fmt.Errorf("access rule %w", errNotFound)
	}
	r := s.accessRules[i]
	s.accessRules = slices.Delete(s.accessRules, i, i+1)
	s.record("home_network.revoke", "home_network", networkID, actor, map[string]any{
		"rule_id": ruleID, "principal_type": string(r.PrincipalType), "principal_id": r.PrincipalID,
	})
	return nil
}

// homeState returns the input for homenet.CompileAccessRules. Networks, rules and squad
// members are read under one lock, so that a rule never appears without its network.
func (s *MemoryStore) homeState() homenet.State {
	s.mu.RLock()
	defer s.mu.RUnlock()
	state := homenet.State{
		Networks: slices.Clone(s.homeNetworks), Rules: slices.Clone(s.accessRules), SquadMembers: make(map[string][]string),
	}
	for _, squad := range s.squads {
		if slices.ContainsFunc(s.accessRules, func(r homenet.AccessRule) bool {
			return r.PrincipalType == homenet.PrincipalSquad && r.PrincipalID == squad.ID
		}) {
			state.SquadMembers[squad.ID] = slices.Collect(maps.Keys(squad.members))
		}
	}
	return state
}
