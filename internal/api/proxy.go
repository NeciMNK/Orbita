package api

// This file implements the setting for the outbound proxy and the egress bridge, through which the
// panel itself reaches the internet. The rules live in internal/netproxy.

import (
	"net/http"

	"github.com/NeciMNK/orbita/internal/netproxy"
)

// proxyInfo is the ProxyStatus schema of api/openapi.yaml: the setting and the live state of the
// bridge.
type proxyInfo struct {
	netproxy.Config
	BridgeStatus netproxy.BridgeStatus `json:"bridge_status"`
}

func (s *server) newProxyInfo(redacted netproxy.Config) proxyInfo {
	info := proxyInfo{Config: redacted}
	if s.Bridge != nil {
		info.BridgeStatus = s.Bridge.Status()
	}
	return info
}

func (s *server) getProxy(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.newProxyInfo(s.Proxy.GetRedacted()))
}

// updateProxy is reserved for owners by the route table in NewHandler: the proxy sees where the
// panel connects to.
func (s *server) updateProxy(w http.ResponseWriter, r *http.Request) {
	var req struct {
		// Enabled is a pointer, so that a forgotten field does not switch the proxy off.
		Enabled *bool    `json:"enabled"`
		URL     string   `json:"url"`
		NoProxy []string `json:"no_proxy"`
		// AutoEgressBridge keeps its value if it is missing, as older versions of the web UI do
		// not send it.
		AutoEgressBridge *bool `json:"auto_egress_bridge"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	if req.Enabled == nil {
		s.writeError(w, http.StatusBadRequest, "enabled is required")
		return
	}
	saved, err := s.Proxy.Update(netproxy.Config{
		Enabled: *req.Enabled, URL: req.URL, NoProxy: req.NoProxy,
		AutoEgressBridge: valueOr(req.AutoEgressBridge, s.Proxy.GetRedacted().AutoEgressBridge),
	})
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	// Only the returned form may be logged, as its password is masked.
	s.Store.recordProxy(saved, s.actor(r))
	// The bridge needs some seconds to start, so its status follows with a later GET.
	s.writeJSON(w, http.StatusOK, s.newProxyInfo(saved))
}

// recordProxy writes the audit entry for a change of the outbound proxy.
func (s *MemoryStore) recordProxy(redacted netproxy.Config, actor Actor) {
	s.mu.Lock()
	defer s.unlock()
	s.record("settings.proxy.update", "settings", "proxy", actor, map[string]any{
		"enabled": redacted.Enabled, "url": redacted.URL, "no_proxy": redacted.NoProxy, "auto_egress_bridge": redacted.AutoEgressBridge,
	})
}
