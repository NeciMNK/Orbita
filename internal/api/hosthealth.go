package api

// This file connects the store and the node hub to internal/wlrelay.

import (
	"net/http"
	"slices"

	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/wlrelay"
)

// HostHealthSource provides the results of the relay probes. wlrelay.Monitor implements
// it. Implementations must be safe for concurrent use and must not call the store while
// holding a lock that these methods need.
type HostHealthSource interface {
	// Snapshot returns the health per host and vantage, never nil.
	Snapshot() []wlrelay.HostHealth
	// InService reports whether subscriptions should contain the host.
	InService(hostID string) bool
}

var _ HostHealthSource = (*wlrelay.Monitor)(nil)

func (s *server) listHostHealth(w http.ResponseWriter, r *http.Request) {
	health := []wlrelay.HostHealth{} // never null in JSON
	if s.Health != nil {
		health = s.Health.Snapshot()
	}
	if session := scope(r); session.Scoped() {
		health = slices.DeleteFunc(slices.Clone(health), func(h wlrelay.HostHealth) bool {
			host, err := s.Store.Host(h.HostID)
			return err != nil || !hostInScope(session, host)
		})
	}
	s.writeJSON(w, http.StatusOK, health)
}

// relayPool is the only pool: every subscription contains all relays, so each of them
// can replace any other.
const relayPool = "default"

// RelaySource lists the allowlist relays of the store for wlrelay.Monitor. It only reads
// nodes, so probe results cannot affect the status of an exit node.
type RelaySource struct {
	store *MemoryStore
	nodes *nodecontrol.Hub
}

var _ wlrelay.Source = (*RelaySource)(nil)

// NewRelaySource returns a source backed by the store. nodes may be nil; there are no
// egress alerts then.
func NewRelaySource(store *MemoryStore, nodes *nodecontrol.Hub) *RelaySource {
	return &RelaySource{store: store, nodes: nodes}
}

// Relays implements wlrelay.Source. Disabled hosts are left out: no subscription contains
// them, so they must not count as a replacement either.
func (s *RelaySource) Relays() []wlrelay.Relay {
	alertGB := make(map[string]int)
	if s.nodes != nil {
		for _, n := range s.nodes.Nodes() {
			alertGB[n.ID] = n.DailyEgressAlertGB
		}
	}
	var relays []wlrelay.Relay
	for _, h := range s.store.Hosts() {
		if h.Enabled && h.IsWhitelistRelay {
			relays = append(relays, wlrelay.Relay{
				Host: s.store.publicHost(h), Pool: relayPool, NodeID: h.RelayNodeID, DailyEgressAlertGB: alertGB[h.RelayNodeID],
			})
		}
	}
	return relays
}
