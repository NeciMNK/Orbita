package api

// This file holds the store operations for server-side routing and speed tiers. Fixed exits
// and the list of AI domains raise the data version of the subscriptions, because the
// auto-selector follows them. The others do not: clients do not see on which node their
// traffic leaves the cluster.

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/NeciMNK/orbita/internal/routing"
	"github.com/NeciMNK/orbita/internal/shaper"
)

// Cascades returns all cascades sorted by name, with the links generated so far.
func (s *MemoryStore) Cascades() []routing.Cascade {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]routing.Cascade, 0, len(s.cascades))
	for _, c := range s.cascades {
		c.Links = make([]routing.ServiceLink, 0, len(c.ExitNodeIDs))
		for _, id := range c.ExitNodeIDs {
			if link, ok := s.serviceLinks[id]; ok {
				c.Links = append(c.Links, link)
			}
		}
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b routing.Cascade) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// CreateCascade adds a validated cascade with a unique name. An entry node can have
// only one: nothing would tell which traffic belongs to a second. A cascade that closes a
// cycle is refused with errCascadeCycle.
func (s *MemoryStore) CreateCascade(c routing.Cascade, actor Actor) (routing.Cascade, error) {
	s.mu.Lock()
	defer s.unlock()
	for _, other := range s.cascades {
		if other.Name == c.Name {
			return routing.Cascade{}, fmt.Errorf("cascade name %w", errConflict)
		}
		if other.EntryNodeID == c.EntryNodeID {
			return routing.Cascade{}, fmt.Errorf("a cascade for this entry node %w", errConflict)
		}
	}
	// Under the lock, or two simultaneous requests could close a cycle together.
	if closesCycle(s.cascades, c.EntryNodeID, c.ExitNodeIDs) {
		return routing.Cascade{}, errCascadeCycle
	}
	c.ID = newUUID()
	c.ExitNodeIDs = slices.Clone(c.ExitNodeIDs) // never changed afterwards, so copies may share it
	s.cascades = append(s.cascades, c)
	s.record("cascade.create", "cascade", c.ID, actor,
		map[string]any{"name": c.Name, "entry_node_id": c.EntryNodeID, "exit_node_ids": c.ExitNodeIDs})
	return c, nil
}

// DeleteCascade removes a cascade. Traffic of its entry node then leaves directly.
func (s *MemoryStore) DeleteCascade(id string, actor Actor) error {
	s.mu.Lock()
	defer s.unlock()
	i := slices.IndexFunc(s.cascades, func(c routing.Cascade) bool { return c.ID == id })
	if i < 0 {
		return fmt.Errorf("cascade %w", errNotFound)
	}
	name := s.cascades[i].Name
	s.cascades = slices.Delete(s.cascades, i, i+1)
	s.record("cascade.delete", "cascade", id, actor, map[string]any{"name": name})
	return nil
}

// FixedExits returns all fixed exits in creation order.
func (s *MemoryStore) FixedExits() []routing.FixedExit {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]routing.FixedExit{}, s.fixedExits...) // never null in JSON
}

// CreateFixedExit adds a validated fixed exit. The user or squad must exist and must not
// be pinned yet.
func (s *MemoryStore) CreateFixedExit(f routing.FixedExit, actor Actor) (routing.FixedExit, error) {
	s.mu.Lock()
	defer s.unlock()
	if f.UserID != "" && s.find(f.UserID) == nil {
		return routing.FixedExit{}, fmt.Errorf("%w: user_id does not exist", errInvalidReference)
	}
	if f.SquadID != "" && !slices.ContainsFunc(s.squads, func(squad *Squad) bool { return squad.ID == f.SquadID }) {
		return routing.FixedExit{}, fmt.Errorf("%w: squad_id does not exist", errInvalidReference)
	}
	if slices.ContainsFunc(s.fixedExits, func(other routing.FixedExit) bool {
		return other.UserID == f.UserID && other.SquadID == f.SquadID
	}) {
		return routing.FixedExit{}, fmt.Errorf("a fixed exit for this user or squad %w", errConflict)
	}
	f.ID = newUUID()
	s.fixedExits = append(s.fixedExits, f)
	s.changed("fixed_exit.create", "fixed_exit", f.ID, actor,
		map[string]any{"user_id": f.UserID, "squad_id": f.SquadID, "exit_node_id": f.ExitNodeID, "ai_only": f.AIOnly})
	return f, nil
}

// DeleteFixedExit removes a fixed exit.
func (s *MemoryStore) DeleteFixedExit(id string, actor Actor) error {
	s.mu.Lock()
	defer s.unlock()
	i := slices.IndexFunc(s.fixedExits, func(f routing.FixedExit) bool { return f.ID == id })
	if i < 0 {
		return fmt.Errorf("fixed exit %w", errNotFound)
	}
	s.fixedExits = slices.Delete(s.fixedExits, i, i+1)
	s.changed("fixed_exit.delete", "fixed_exit", id, actor, nil)
	return nil
}

// AIDomains returns the configuration of the AI exit.
func (s *MemoryStore) AIDomains() routing.AIDomainConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.aiDomains
}

// UpdateAIDomains replaces the configuration by a normalized one.
func (s *MemoryStore) UpdateAIDomains(config routing.AIDomainConfig, actor Actor) {
	s.mu.Lock()
	defer s.unlock()
	s.aiDomains = config
	s.changed("ai_domains.update", "ai_domains", "", actor, map[string]any{
		"enabled": config.Enabled, "domains": len(config.Domains), "primary_node_id": config.PrimaryNodeID,
		"primary_country": config.PrimaryCountry, "fallback_node_ids": config.FallbackNodeIDs,
	})
}

// Warp returns the WARP setting of a node including the private key; false means that
// it was never configured.
func (s *MemoryStore) Warp(nodeID string) (routing.WarpConfig, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	config, ok := s.warp[nodeID]
	return config, ok
}

// UpdateWarp replaces the WARP setting of a node by the result of change, which receives
// the current one. Reading and writing happen under one lock, so that a request that
// keeps the stored key cannot bring back a key replaced at the same moment. An error of
// change is returned as it is, and nothing changes.
func (s *MemoryStore) UpdateWarp(
	nodeID string, actor Actor, change func(current routing.WarpConfig) (routing.WarpConfig, error),
) (routing.WarpConfig, error) {
	s.mu.Lock()
	defer s.unlock()
	config, err := change(s.warp[nodeID])
	if err != nil {
		return routing.WarpConfig{}, err
	}
	s.warp[nodeID] = config
	// Without any key: operators can read the audit log.
	s.record("node.warp", "node", nodeID, actor, map[string]any{"enabled": config.Enabled, "mode": string(config.Mode)})
	return config, nil
}

// SpeedTiers returns all speed tiers sorted by name.
func (s *MemoryStore) SpeedTiers() []shaper.SpeedTier {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := append([]shaper.SpeedTier{}, s.speedTiers...) // never null in JSON
	slices.SortFunc(out, func(a, b shaper.SpeedTier) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// CreateSpeedTier adds a validated tier with a unique name.
func (s *MemoryStore) CreateSpeedTier(t shaper.SpeedTier, actor Actor) (shaper.SpeedTier, error) {
	s.mu.Lock()
	defer s.unlock()
	if slices.ContainsFunc(s.speedTiers, func(other shaper.SpeedTier) bool { return other.Name == t.Name }) {
		return shaper.SpeedTier{}, fmt.Errorf("speed tier name %w", errConflict)
	}
	t.ID = newUUID()
	s.speedTiers = append(s.speedTiers, t)
	s.record("speed_tier.create", "speed_tier", t.ID, actor,
		map[string]any{"name": t.Name, "min_mbps": t.MinMbps, "max_mbps": t.MaxMbps, "monthly_surcharge_cents": t.MonthlySurchargeCents})
	return t, nil
}

// DeleteSpeedTier removes a tier.
func (s *MemoryStore) DeleteSpeedTier(id string, actor Actor) error {
	s.mu.Lock()
	defer s.unlock()
	i := slices.IndexFunc(s.speedTiers, func(t shaper.SpeedTier) bool { return t.ID == id })
	if i < 0 {
		return fmt.Errorf("speed tier %w", errNotFound)
	}
	name := s.speedTiers[i].Name
	s.speedTiers = slices.Delete(s.speedTiers, i, i+1)
	s.ledger.ClearSpeedTier(id) // plans and users must not refer to a tier that is gone
	for _, u := range s.users {
		if u.SpeedTierID == id {
			u.SpeedTierID = ""
		}
	}
	for userID, before := range s.downgraded { // or a payment would bring the tier back
		if before.SpeedTierID == id {
			before.SpeedTierID = ""
			s.downgraded[userID] = before
		}
	}
	s.record("speed_tier.delete", "speed_tier", id, actor, map[string]any{"name": name})
	return nil
}

// routingState returns the input for routing.Compile, apart from the active AI exit. It
// generates the service links that are still missing, hence the write lock. Links are
// kept when an exit is no longer used, so using it again does not need new keys.
func (s *MemoryStore) routingState(nodes []routing.Node) (routing.State, error) {
	s.mu.Lock()
	defer s.unlock()
	state := routing.State{
		Nodes: nodes, Cascades: slices.Clone(s.cascades), FixedExits: slices.Clone(s.fixedExits),
		SquadMembers: make(map[string][]string), AI: s.aiDomains, Warp: maps.Clone(s.warp),
		SwitchedUsers: make(map[string]bool, len(s.pinSwitches)),
	}
	for id := range s.pinSwitches {
		state.SwitchedUsers[id] = true
	}
	for _, f := range s.fixedExits {
		for _, squad := range s.squads {
			if squad.ID == f.SquadID {
				state.SquadMembers[squad.ID] = slices.Collect(maps.Keys(squad.members))
			}
		}
	}
	for _, id := range state.Exits() {
		if _, ok := s.serviceLinks[id]; ok {
			continue
		}
		var used []int
		for _, h := range s.hosts {
			if h.Inbound.NodeID == id {
				used = append(used, h.Inbound.ListenPort)
			}
		}
		link, err := routing.NewServiceLink(id, used)
		if err != nil {
			return routing.State{}, err
		}
		s.touch()
		s.serviceLinks[id] = link
	}
	state.Links = maps.Clone(s.serviceLinks)
	return state, nil
}
