package api

// This file implements the setting for the outbound proxy, through which the panel itself
// reaches the internet. The rules live in internal/netproxy.

import (
	"net/http"

	"github.com/NeciMNK/orbita/internal/netproxy"
)

func (s *server) getProxy(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.Proxy.GetRedacted())
}

// updateProxy is reserved for owners by the route table in NewHandler: the proxy sees where the
// panel connects to.
func (s *server) updateProxy(w http.ResponseWriter, r *http.Request) {
	var req struct {
		// Enabled is a pointer, so that a forgotten field does not switch the proxy off.
		Enabled *bool    `json:"enabled"`
		URL     string   `json:"url"`
		NoProxy []string `json:"no_proxy"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	if req.Enabled == nil {
		s.writeError(w, http.StatusBadRequest, "enabled is required")
		return
	}
	saved, err := s.Proxy.Update(netproxy.Config{Enabled: *req.Enabled, URL: req.URL, NoProxy: req.NoProxy})
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	// Only the returned form may be logged, as its password is masked.
	s.Store.recordProxy(saved, s.actor(r))
	s.writeJSON(w, http.StatusOK, saved)
}

// recordProxy writes the audit entry for a change of the outbound proxy.
func (s *MemoryStore) recordProxy(redacted netproxy.Config, actor Actor) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.record("settings.proxy.update", "settings", "proxy", actor, map[string]any{
		"enabled": redacted.Enabled, "url": redacted.URL, "no_proxy": redacted.NoProxy,
	})
}
