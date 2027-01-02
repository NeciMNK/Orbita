package api

// This file holds the store operations for everything that shapes a subscription:
// settings, routing presets, squads and hosts. Each of them raises the data version
// under the same lock as the change, so the subscription cache can never keep serving
// the previous state under the current version.

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/NeciMNK/orbita/internal/access"
	"github.com/NeciMNK/orbita/internal/protocol"
	"github.com/NeciMNK/orbita/internal/routingpreset"
	"github.com/NeciMNK/orbita/internal/shaper"
)

// errInvalidReference means that a request refers to an object that does not exist
// or is of the wrong kind. The message says which.
var errInvalidReference = errors.New("invalid reference")

// changed audits a change of subscription data and raises the data version. It
// requires s.mu to be held for writing.
func (s *MemoryStore) changed(action, resourceType, resourceID string, actor Actor, payload map[string]any) {
	s.record(action, resourceType, resourceID, actor, payload)
	s.settings.DataVersion++
}

// UpdateSubSettings replaces the settings. The data version in the argument is
// ignored: it only ever counts up. So are the TLS files, which only follow
// certificates: a free choice would let operators probe files of the server.
func (s *MemoryStore) UpdateSubSettings(settings SubSettings, actor Actor) SubSettings {
	s.mu.Lock()
	defer s.unlock()
	settings.DataVersion = s.settings.DataVersion
	settings.TLSCertPath, settings.TLSKeyPath = s.settings.TLSCertPath, s.settings.TLSKeyPath
	s.settings = settings
	s.changed("sub_settings.update", "sub_settings", "", actor, map[string]any{"profile_title": settings.ProfileTitle})
	return s.settings
}

// rules returns the policy part of the preset.
func (p RoutingPreset) rules() routingpreset.Preset {
	return routingpreset.Preset{
		BlockQUICUDP443: p.BlockQUICUDP443, DirectLocalDefault: p.DirectLocalDefault,
		RegionalProfile: p.RegionalProfile, CustomDirectDomains: p.CustomDirectDomains,
		BittorrentDirect: p.BittorrentDirect,
	}
}

// presetIndex requires s.mu to be held. It returns -1 for an unknown ID.
func (s *MemoryStore) presetIndex(id string) int {
	return slices.IndexFunc(s.presets, func(p RoutingPreset) bool { return p.ID == id })
}

// presetNameTaken requires s.mu to be held. The preset exceptID may keep its name.
func (s *MemoryStore) presetNameTaken(name, exceptID string) bool {
	return slices.ContainsFunc(s.presets, func(p RoutingPreset) bool { return p.Name == name && p.ID != exceptID })
}

// AddRoutingPreset stores a preset under a new ID, which it returns. It neither
// validates nor audits; requests go through CreateRoutingPreset.
func (s *MemoryStore) AddRoutingPreset(p RoutingPreset) string {
	s.mu.Lock()
	defer s.unlock()
	return s.insertPreset(p).ID
}

// insertPreset requires s.mu to be held for writing.
func (s *MemoryStore) insertPreset(p RoutingPreset) RoutingPreset {
	p.ID = newUUID()
	p.CustomDirectDomains = append([]string{}, p.CustomDirectDomains...) // never null in JSON
	s.touch()
	s.presets = append(s.presets, p)
	return p
}

// CreateRoutingPreset adds a normalized preset with a unique name.
func (s *MemoryStore) CreateRoutingPreset(p RoutingPreset, actor Actor) (RoutingPreset, error) {
	s.mu.Lock()
	defer s.unlock()
	if s.presetNameTaken(p.Name, "") {
		return RoutingPreset{}, fmt.Errorf("routing preset name %w", errConflict)
	}
	p = s.insertPreset(p)
	s.changed("routing_preset.create", "routing_preset", p.ID, actor, map[string]any{"name": p.Name})
	return p, nil
}

// UpdateRoutingPreset replaces the preset with the ID in p by the normalized p.
func (s *MemoryStore) UpdateRoutingPreset(p RoutingPreset, actor Actor) (RoutingPreset, error) {
	s.mu.Lock()
	defer s.unlock()
	i := s.presetIndex(p.ID)
	if i < 0 {
		return RoutingPreset{}, fmt.Errorf("routing preset %w", errNotFound)
	}
	if s.presetNameTaken(p.Name, p.ID) {
		return RoutingPreset{}, fmt.Errorf("routing preset name %w", errConflict)
	}
	s.presets[i] = p
	s.changed("routing_preset.update", "routing_preset", p.ID, actor, map[string]any{"name": p.Name})
	return p, nil
}

// DeleteRoutingPreset removes a preset. Squads that used it return to the default
// policy, like ON DELETE SET NULL in the database schema.
func (s *MemoryStore) DeleteRoutingPreset(id string, actor Actor) error {
	s.mu.Lock()
	defer s.unlock()
	i := s.presetIndex(id)
	if i < 0 {
		return fmt.Errorf("routing preset %w", errNotFound)
	}
	name := s.presets[i].Name
	s.presets = slices.Delete(s.presets, i, i+1)
	for _, squad := range s.squads {
		if squad.RoutingPresetID == id {
			squad.RoutingPresetID = ""
		}
	}
	s.changed("routing_preset.delete", "routing_preset", id, actor, map[string]any{"name": name})
	return nil
}

// Squads returns copies of all squads sorted by name.
func (s *MemoryStore) Squads() []Squad {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Squad, 0, len(s.squads))
	for _, squad := range s.squads {
		out = append(out, *squad)
	}
	slices.SortFunc(out, func(a, b Squad) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// MemberCount returns the number of users in the squad.
func (s Squad) MemberCount() int { return len(s.members) }

// insertSquad requires s.mu to be held for writing. The member set is never changed
// afterwards, so copies of the squad may share it.
func (s *MemoryStore) insertSquad(squad Squad, userIDs []string) (Squad, error) {
	members, err := s.memberSet(userIDs)
	if err != nil {
		return Squad{}, err
	}
	squad.members, squad.Features, squad.BoundHostIDs = members, sortedSet(squad.Features), uniqueStrings(squad.BoundHostIDs)
	squad.ID = newUUID()
	if squad.Name == "" {
		squad.Name = "squad-" + squad.ID
	}
	s.touch()
	s.squads = append(s.squads, &squad)
	return squad, nil
}

// AddSquad creates an unnamed squad with the given existing users and returns its ID.
// It does not audit; requests go through CreateSquad.
func (s *MemoryStore) AddSquad(userIDs ...string) (string, error) {
	s.mu.Lock()
	defer s.unlock()
	squad, err := s.insertSquad(Squad{}, userIDs)
	return squad.ID, err
}

// CreateSquad adds a squad with a unique name and the given existing users.
func (s *MemoryStore) CreateSquad(squad Squad, userIDs []string, actor Actor) (Squad, error) {
	s.mu.Lock()
	defer s.unlock()
	if err := s.checkSquad(squad); err != nil {
		return Squad{}, err
	}
	squad, err := s.insertSquad(squad, userIDs)
	if err != nil {
		return Squad{}, fmt.Errorf("%w: user_ids contains an unknown user", errInvalidReference)
	}
	s.changed("squad.create", "squad", squad.ID, actor, squadAudit(&squad))
	return squad, nil
}

// UpdateSquadSpeed replaces the common speed limit of the squad that the limit names.
func (s *MemoryStore) UpdateSquadSpeed(limit shaper.GroupSpeedLimit, actor Actor) (Squad, error) {
	s.mu.Lock()
	defer s.unlock()
	i := slices.IndexFunc(s.squads, func(squad *Squad) bool { return squad.ID == limit.GroupID })
	if i < 0 {
		return Squad{}, fmt.Errorf("squad %w", errNotFound)
	}
	squad := s.squads[i]
	squad.GuaranteedMbps, squad.FloatingCapMbps = limit.GuaranteedMbps, limit.FloatingCapMbps
	s.record("squad.speed_limit", "squad", squad.ID, actor,
		map[string]any{"guaranteed_mbps": limit.GuaranteedMbps, "floating_cap_mbps": limit.FloatingCapMbps})
	return *squad, nil
}

// hostIndex requires s.mu to be held. It returns -1 for an unknown ID.
func (s *MemoryStore) hostIndex(id string) int {
	return slices.IndexFunc(s.hosts, func(h Host) bool { return h.ID == id })
}

// Hosts returns all hosts in creation order.
func (s *MemoryStore) Hosts() []Host {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Clone(s.hosts)
}

// errTwoRelayKinds refuses a host that would be both the first and the last choice of clients.
var errTwoRelayKinds = errors.New("a host cannot be both a transit relay and an allowlist relay")

// insertHost requires s.mu to be held for writing.
//
// A relay needs a domain name because its IP address is expected to change: when it
// gets blocked, a DNS update moves all clients without a new subscription. The check
// is here, at the lowest level, so that no caller can bypass it.
func (s *MemoryStore) insertHost(h Host) (Host, error) {
	if h.IsWhitelistRelay && !protocol.IsFQDN(h.Domain) {
		return Host{}, errors.New("allowlist relay domain must be an FQDN")
	}
	if h.IsWhitelistRelay && h.IsTransitRelay {
		return Host{}, errTwoRelayKinds
	}
	h.ID = newUUID()
	s.touch()
	s.hosts = append(s.hosts, h)
	return h, nil
}

// AddHost stores a host under a new ID, which it returns. It does not audit; requests
// go through CreateHost.
func (s *MemoryStore) AddHost(h Host) (string, error) {
	s.mu.Lock()
	defer s.unlock()
	h, err := s.insertHost(h)
	return h.ID, err
}

// CreateHost adds a validated host. A decoy must be an existing direct host: a relay
// as decoy would send ordinary traffic through a relay.
func (s *MemoryStore) CreateHost(h Host, actor Actor) (Host, error) {
	s.mu.Lock()
	defer s.unlock()
	if h.DecoyHostID != "" {
		if i := s.hostIndex(h.DecoyHostID); i < 0 || s.hosts[i].IsWhitelistRelay || s.hosts[i].IsTransitRelay {
			return Host{}, fmt.Errorf("%w: decoy_host_id must be an existing direct host", errInvalidReference)
		}
	}
	if err := s.checkPolicy(h.AccessPolicy, access.Policy{}); err != nil {
		return Host{}, err
	}
	h, err := s.insertHost(h)
	if err != nil {
		return Host{}, err
	}
	s.changed("host.create", "host", h.ID, actor,
		map[string]any{"name": h.Name, "domain": h.Domain, "is_whitelist_relay": h.IsWhitelistRelay, "is_transit_relay": h.IsTransitRelay})
	return h, nil
}

// DeleteHost removes a host. Relays that used it as decoy fall back to automatic
// selection, like ON DELETE SET NULL in the database schema.
func (s *MemoryStore) DeleteHost(id string, actor Actor) error {
	s.mu.Lock()
	defer s.unlock()
	i := s.hostIndex(id)
	if i < 0 {
		return fmt.Errorf("host %w", errNotFound)
	}
	deleted := s.hosts[i]
	s.hosts = slices.Delete(s.hosts, i, i+1)
	for i := range s.hosts {
		if s.hosts[i].DecoyHostID == id {
			s.hosts[i].DecoyHostID = ""
		}
	}
	s.changed("host.delete", "host", id, actor, map[string]any{"name": deleted.Name, "domain": deleted.Domain})
	return nil
}
