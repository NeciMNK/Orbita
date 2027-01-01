package api

// This file decides how fast each user may be, and which of these limits a node gets.
//
// Data flow: inboundAccess collects the limits together with the credentials, assignInbounds hands
// those of the users on a node to the hub, and the agent enforces them. A change of a tier, plan
// or squad therefore follows with the next Reconcile.
//
// Boundary: every node enforces the limit on its own. A user who is connected through two nodes at
// the same time has one limit on each of them.

import (
	"maps"
	"slices"

	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/shaper"
)

// speedLimit returns the limit in Mbit/s for all devices of a user together; 0 means none. It
// requires s.mu to be held.
//
// The tier of the user wins over the tier that is included in the plan, also if it is slower or
// unlimited. A user on the free plan whose plan was replaced since gets the tier of the current
// one. The cap of a squad limits all members together, so no single member may exceed it either.
func (s *MemoryStore) speedLimit(u *User) int {
	tierID := u.SpeedTierID
	if tierID == "" {
		plan, ok := s.ledger.Plan(u.PlanID)
		if !ok && u.IsFreePlan {
			plan, _ = s.ledger.FreePlan()
		}
		tierID = plan.SpeedTierID
	}
	tier, _ := s.tier(tierID) // without a tier there is no limit
	limit := tier.MaxMbps
	for _, squad := range s.squads {
		if limited := squad.FloatingCapMbps > 0 && squad.members[u.ID]; limited && (limit == 0 || squad.FloatingCapMbps < limit) {
			limit = squad.FloatingCapMbps
		}
	}
	return limit
}

// limitsOf returns the limits of the users who have access to one of the inbounds, sorted by user
// ID. Other nodes need not know them, and their config version should not change because of them.
func (a inboundAccess) limitsOf(inbounds []nodecontrol.NodeInbound) []shaper.UserLimit {
	found := make(map[string]shaper.UserLimit)
	for _, in := range inbounds {
		for _, u := range in.Users {
			if limit, ok := a.limits[u.Email]; ok {
				found[u.Email] = limit
			}
		}
	}
	out := make([]shaper.UserLimit, 0, len(found))
	for _, id := range slices.Sorted(maps.Keys(found)) {
		out = append(out, found[id])
	}
	return out
}
