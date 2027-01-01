package shaper

// This file turns the speed limits of users into a Plan for the network interface of a node.
//
// Data flow: the proxy core encrypts and decrypts the traffic in a process of its own and has no
// speed limit per user. It does know from which addresses a user is connected. UserPlanner joins
// that with the limits, a Pusher applies the result, and the kernel then enforces one limit for
// all addresses, and thus all devices, of a user.

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"net/netip"
	"slices"
)

// OnlineSource returns the current addresses of all connected users, with and without limits.
type OnlineSource func(ctx context.Context) (map[string][]netip.Addr, error)

// UserPlanner computes the shaping of an interface. Its method Plan is a PlanSource.
type UserPlanner struct {
	Limits    *UserLimits
	Online    OnlineSource
	Interface string
	LinkMbps  int // capacity of the interface; 0 means unknown, which selects MaxMbps
}

// Plan implements PlanSource. Without a connected user who has a limit, the plan has no clients.
func (p *UserPlanner) Plan(ctx context.Context) (Plan, error) {
	if p.Limits == nil || p.Online == nil {
		return Plan{}, errors.New("shaper: a planner needs limits and an online source")
	}
	plan := Plan{Interface: p.Interface, LinkMbps: cmp.Or(p.LinkMbps, MaxMbps)}
	limits := p.Limits.snapshot()
	if len(limits) == 0 {
		return plan, nil // the common case; no need to ask who is online
	}
	online, err := p.Online(ctx)
	if err != nil {
		return Plan{}, err
	}
	plan.Clients = limitedClients(limits, online)
	return plan, nil
}

// limitedClients returns one client per limited user who is online, in a stable order.
//
// The kernel cannot tell users behind one address apart, as with NAT or a relay. Such users share
// a client with the sum of their limits: together they never exceed it, and nobody is slowed down
// to the limit of somebody else. An address that is also used by somebody without a limit stays
// unlimited for the same reason.
func limitedClients(limits map[string]UserLimit, online map[string][]netip.Addr) []Client {
	type group struct {
		users     []string
		addresses []netip.Addr
	}
	unlimited := make(map[netip.Addr]bool)
	for user, addresses := range online {
		if _, limited := limits[user]; !limited {
			for _, a := range addresses {
				unlimited[a.Unmap()] = true
			}
		}
	}
	owner := make(map[netip.Addr]*group)
	var groups []*group
	for _, user := range slices.Sorted(maps.Keys(online)) {
		if _, limited := limits[user]; !limited {
			continue
		}
		own := &group{users: []string{user}}
		for _, a := range online[user] {
			a = a.Unmap()
			other := owner[a]
			switch {
			// Loopback is a local proxy in front of the core and not the user.
			case !a.IsValid() || a.Zone() != "" || a.IsLoopback() || a.IsUnspecified() || unlimited[a] || other == own:
			case other == nil:
				own.addresses, owner[a] = append(own.addresses, a), own
			default:
				other.users, other.addresses = append(other.users, own.users...), append(other.addresses, own.addresses...)
				for _, moved := range own.addresses {
					owner[moved] = other
				}
				groups = slices.DeleteFunc(groups, func(g *group) bool { return g == own })
				own = other
			}
		}
		if len(own.addresses) > 0 && !slices.Contains(groups, own) {
			groups = append(groups, own)
		}
	}
	// Sorted, because a different order would look like a change and rebuild the shaping.
	clients := make([]Client, 0, len(groups))
	for _, g := range groups {
		slices.SortFunc(g.addresses, netip.Addr.Compare)
		var up, down []int64
		for _, user := range g.users {
			up, down = append(up, limits[user].UploadBps), append(down, limits[user].DownloadBps)
		}
		clients = append(clients, Client{
			Addresses: g.addresses, Tier: SpeedTier{Name: "user", MaxMbps: sumMbps(down)}, UploadMbps: sumMbps(up),
		})
	}
	slices.SortFunc(clients, func(a, b Client) int { return a.Addresses[0].Compare(b.Addresses[0]) })
	return clients
}

// sumMbps adds up limits in Mbit/s, where 0 means unlimited. Fractions are rounded up, as a limit
// below 1 Mbit/s would otherwise become none.
func sumMbps(bps []int64) int {
	total := int64(0)
	for _, v := range bps {
		if v <= 0 {
			return 0
		}
		total = min(total+v, MaxMbps*bitsPerMbit)
	}
	return int((total + bitsPerMbit - 1) / bitsPerMbit)
}
