package api

// This file connects the store and the node hub to internal/subserver.

import (
	"crypto/sha256"
	"slices"

	"github.com/NeciMNK/orbita/internal/access"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/routing"
	"github.com/NeciMNK/orbita/internal/routingpreset"
	"github.com/NeciMNK/orbita/internal/subserver"
)

// SubscriptionSource is the read-only view of the panel state used by the
// subscription server. It has no access to admins, sessions or the audit log.
type SubscriptionSource struct {
	store    *MemoryStore
	nodes    *nodecontrol.Hub
	profiles routingpreset.Profiles
	health   HostHealthSource // may be nil
}

var _ subserver.Source = (*SubscriptionSource)(nil)

// NewSubscriptionSource returns a source backed by the store. nodes may be nil; all
// hosts then count as idle.
func NewSubscriptionSource(store *MemoryStore, nodes *nodecontrol.Hub, profiles routingpreset.Profiles) *SubscriptionSource {
	return &SubscriptionSource{store: store, nodes: nodes, profiles: profiles}
}

// WithHealth leaves out the hosts that health reports as out of service. It must be
// called before the source is used, and returns the source.
func (s *SubscriptionSource) WithHealth(health HostHealthSource) *SubscriptionSource {
	s.health = health
	return s
}

// BasePath returns the current prefix of subscription links, for subserver.Options.BasePath.
func (s *SubscriptionSource) BasePath() string { return s.store.Paths().Sub }

// Subscription implements subserver.Source.
func (s *SubscriptionSource) Subscription(token string) (subserver.Account, subserver.Settings, bool) {
	// Looking up a hash instead of comparing tokens leaves no timing difference from
	// which a token could be guessed piece by piece.
	key := sha256.Sum256([]byte(token))
	s.store.mu.RLock()
	defer s.store.mu.RUnlock()
	stored := s.store.byToken[key]
	if stored == nil {
		return subserver.Account{}, subserver.Settings{}, false
	}
	user := s.store.effective(stored)
	settings := s.store.settings
	return subserver.Account{
			ID: user.ID, VLESSUUID: user.VLESSUUID, Status: string(user.Status), ExpireAt: user.ExpireAt,
			TrafficLimitBytes: user.TrafficLimitBytes, TrafficUsedBytes: user.TrafficUsedBytes,
		}, subserver.Settings{
			ProfileTitle: settings.ProfileTitle, AnnounceText: settings.AnnounceText,
			SupportURL: settings.SupportURL, WebPageURL: settings.WebPageURL,
			UpdateIntervalHours: settings.UpdateIntervalHours, ShuffleEnabled: settings.ShuffleEnabled,
			DataVersion: settings.DataVersion,
			PerAppMode:  subserver.PerAppMode(settings.PerAppMode), PerAppPackages: settings.PerAppPackages,
			DisableURI: !settings.EnableURI, DisableJSON: !settings.EnableJSON,
			DisableClash: !settings.EnableClash, DisableHTML: !settings.EnableHTML,
		}, true
}

// Catalog implements subserver.Source.
func (s *SubscriptionSource) Catalog(userID string) subserver.Catalog {
	// Ask the hub before locking the store: the hub calls the store with its own lock
	// held (see TrafficSink), so the opposite order could deadlock.
	nodes, policies := s.nodeStates()

	s.store.mu.RLock()
	defer s.store.mu.RUnlock()
	catalog := subserver.Catalog{Preset: s.store.presetFor(userID), Pins: s.store.pinsFor(userID)}
	var hosts []Host // none if the user was deleted since the call of Subscription
	if u := s.store.find(userID); u != nil {
		hosts, catalog.ExternalLinks = s.store.usableHosts(u, policies), u.ExternalLinks
	}
	for _, h := range hosts {
		// InService takes the lock of the monitor. That cannot deadlock, because the
		// monitor never calls the store while holding it.
		if s.health == nil || s.health.InService(h.ID) {
			exit := nodes[h.Inbound.NodeID] // the zero value if the host has no known node
			port, plain := s.store.edgeEndpoint(h)
			catalog.Hosts = append(catalog.Hosts, subserver.Host{
				Host: h.protocolHost(), Weight: h.Weight, LoadScore: exit.load,
				IsTransitRelay: h.IsTransitRelay, DecoyHostID: h.DecoyHostID,
				CountryCode: exit.country, Role: exit.role, Offline: exit.offline,
				EdgePort: port, EdgePlainHTTP: plain,
			})
		}
	}
	// A profile that is no longer configured adds no domains, so its traffic goes
	// through the tunnel. That is the safe direction.
	catalog.Preset.RegionalDomains, _ = s.profiles.Resolve(catalog.Preset.RegionalProfile)
	return catalog
}

// exitState is what subscriptions need to know about an exit node.
type exitState struct {
	load          float64
	country, role string
	offline       bool
}

// nodeStates returns the state and the access policy of each known node.
func (s *SubscriptionSource) nodeStates() (map[string]exitState, map[string]access.Policy) {
	out, policies := make(map[string]exitState), make(map[string]access.Policy)
	if s.nodes == nil {
		return out, policies
	}
	for _, n := range s.nodes.Nodes() {
		policies[n.ID] = n.AccessPolicy
		state := exitState{load: n.LoadScore, country: n.CountryCode, role: string(n.Role)}
		if n.Status == nodecontrol.StatusOffline {
			// An offline node reports no load. Without this it would look idle and
			// attract the most users.
			state.load = 1
			// A node that never joined may run without an agent, so nothing is known about it.
			state.offline = n.LastSeenAt != nil
		}
		out[n.ID] = state
	}
	return out, policies
}

// pinsFor returns the exits to which a user is pinned. It requires s.mu to be held.
func (s *MemoryStore) pinsFor(userID string) subserver.ExitPins {
	all, ai := routing.PinsFor(s.fixedExits, userID, func(squadID string) bool {
		return slices.ContainsFunc(s.squads, func(squad *Squad) bool { return squad.ID == squadID && squad.members[userID] })
	})
	if _, switched := s.pinSwitches[userID]; switched {
		ai = ""
	}
	return subserver.ExitPins{NodeID: all, AINodeID: ai, AIDomains: s.aiDomains.PinDomains()}
}

// presetFor returns the routing policy of a user: the preset of the first of their
// squads that has one, in creation order, or else the default. It requires s.mu to be
// held.
func (s *MemoryStore) presetFor(userID string) routingpreset.Preset {
	for _, squad := range s.squads {
		if !squad.members[userID] || squad.RoutingPresetID == "" {
			continue
		}
		if i := s.presetIndex(squad.RoutingPresetID); i >= 0 {
			return s.presets[i].rules()
		}
	}
	return routingpreset.Default()
}
