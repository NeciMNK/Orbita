package api

// This file connects the store and the node hub to internal/subserver.

import (
	"crypto/sha256"

	"github.com/NeciMNK/orbita/internal/nodecontrol"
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
	user := s.store.snapshot(stored)
	if user.Status == StatusActive && user.TrafficLimitBytes > 0 && user.TrafficUsedBytes >= user.TrafficLimitBytes {
		// Like a lapsed expiry, a used-up quota takes effect at once and does not wait
		// for a job to update the stored status.
		user.Status = StatusLimited
	}
	settings := s.store.settings
	return subserver.Account{
			ID: user.ID, VLESSUUID: user.VLESSUUID, Status: string(user.Status), ExpireAt: user.ExpireAt,
			TrafficLimitBytes: user.TrafficLimitBytes, TrafficUsedBytes: user.TrafficUsedBytes,
		}, subserver.Settings{
			ProfileTitle: settings.ProfileTitle, AnnounceText: settings.AnnounceText,
			SupportURL: settings.SupportURL, WebPageURL: settings.WebPageURL,
			UpdateIntervalHours: settings.UpdateIntervalHours, ShuffleEnabled: settings.ShuffleEnabled,
			DataVersion: settings.DataVersion,
		}, true
}

// Catalog implements subserver.Source.
func (s *SubscriptionSource) Catalog(userID string) subserver.Catalog {
	// Ask the hub before locking the store: the hub calls the store with its own lock
	// held (see TrafficSink), so the opposite order could deadlock.
	load := s.nodeLoad()

	s.store.mu.RLock()
	defer s.store.mu.RUnlock()
	catalog := subserver.Catalog{Preset: s.store.presetFor(userID)}
	for _, h := range s.store.hosts {
		// InService takes the lock of the monitor. That cannot deadlock, because the
		// monitor never calls the store while holding it.
		if h.Enabled && (s.health == nil || s.health.InService(h.ID)) {
			catalog.Hosts = append(catalog.Hosts, subserver.Host{
				Host: h.protocolHost(), Weight: h.Weight, DecoyHostID: h.DecoyHostID, LoadScore: load[h.Inbound.NodeID],
			})
		}
	}
	// A profile that is no longer configured adds no domains, so its traffic goes
	// through the tunnel. That is the safe direction.
	catalog.Preset.RegionalDomains, _ = s.profiles.Resolve(catalog.Preset.RegionalProfile)
	return catalog
}

// nodeLoad returns the load score of each known node.
func (s *SubscriptionSource) nodeLoad() map[string]float64 {
	load := make(map[string]float64)
	if s.nodes == nil {
		return load
	}
	for _, n := range s.nodes.Nodes() {
		load[n.ID] = n.LoadScore
		if n.Status == nodecontrol.StatusOffline {
			// An offline node reports no load. Without this it would look idle and
			// attract the most users.
			load[n.ID] = 1
		}
	}
	return load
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
