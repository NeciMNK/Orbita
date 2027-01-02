package api

// This file connects the hosts of the store and the node hub to internal/edgeproxy, which puts
// Nginx in front of the inbounds of a node.
//
// Data flow: the settings are part of the state. RoutingService.Reconcile plans the front end of
// every node that is switched on and whose agent may manage Nginx, and hands it to the hub with
// the routing. The agent reports when Nginx serves the public ports; only then do subscriptions
// advertise 443 and 80 (see SetEdgeNodes), so that clients never get a port that nobody serves.

import (
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/NeciMNK/orbita/internal/acme"
	"github.com/NeciMNK/orbita/internal/edgeproxy"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/protocol"
)

// edgeUpstreams describes the listeners of this panel: their loopback addresses, and the domains
// of the public URLs in the environment, which are used until an owner chooses others.
type edgeUpstreams struct{ panel, subscription, panelDomain, subDomain string }

// SetEdgeUpstreams tells the store where the panel and the subscription server listen, for the
// Nginx on the same machine. The public URLs may be empty. Without them, a new panel could only
// be reached after its domain was set in the panel. It must be called before the store is used.
func (s *MemoryStore) SetEdgeUpstreams(panelAddr, subAddr, panelURL, subURL string) {
	local := func(addr string) string {
		_, port, _ := net.SplitHostPort(addr)
		return net.JoinHostPort("127.0.0.1", port)
	}
	domain := func(text string) string {
		u, err := url.Parse(text)
		// A URL with another port belongs to another reverse proxy.
		if err != nil || !protocol.IsFQDN(u.Hostname()) || u.Port() != "" && u.Port() != "443" {
			return ""
		}
		return strings.ToLower(u.Hostname())
	}
	s.edgeUpstreams = edgeUpstreams{
		panel: local(panelAddr), subscription: local(subAddr), panelDomain: domain(panelURL), subDomain: domain(subURL),
	}
}

// EdgeProxy returns the settings.
func (s *MemoryStore) EdgeProxy() edgeproxy.Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.edgeProxy
}

// UpdateEdgeProxy replaces the settings by normalized ones.
func (s *MemoryStore) UpdateEdgeProxy(settings edgeproxy.Settings, actor Actor) {
	s.mu.Lock()
	defer s.unlock()
	s.edgeProxy = settings
	// Raises the data version: the paths on port 80 are part of the subscriptions.
	s.changed("settings.edge_proxy.update", "settings", "edge_proxy", actor, map[string]any{
		"enabled": settings.Enabled, "node_overrides": settings.NodeOverrides, "panel_domain": settings.PanelDomain,
		"sub_domain": settings.SubDomain, "panel_node_id": settings.PanelNodeID, "port80_paths": len(settings.Port80Paths),
		"enable_ipv6": settings.EnableIPv6,
	})
}

// SetEdgeNodes tells the store on which nodes Nginx serves the public ports now.
func (s *MemoryStore) SetEdgeNodes(active map[string]bool) {
	s.mu.Lock()
	defer s.unlock()
	if maps.Equal(s.edgeNodes, active) {
		return
	}
	s.edgeNodes = maps.Clone(active)
	s.touch()
	s.settings.DataVersion++ // hosts have other ports now
}

// edgeEndpoint returns the public port of a host behind Nginx and whether it is used without
// TLS. The port is 0 if clients connect to the port of the host. It requires s.mu to be held.
func (s *MemoryStore) edgeEndpoint(h Host) (port int, plainHTTP bool) {
	if !s.edgeNodes[h.Inbound.NodeID] {
		return 0, false
	}
	port, plainHTTP, _ = s.edgeProxy.PublicEndpoint(h.Inbound)
	return port, plainHTTP
}

// publicHost returns the host with the port on which clients reach it.
func (s *MemoryStore) publicHost(h Host) protocol.Host {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := h.protocolHost()
	if port, plain := s.edgeEndpoint(h); port != 0 {
		out.Port, out.PlainHTTP = port, plain
	}
	return out
}

// nodeHosts returns the enabled hosts whose inbound runs on the node.
func nodeHosts(hosts []Host, nodeID string) []protocol.Host {
	var out []protocol.Host
	for _, h := range hosts {
		if h.Enabled && nodeID != "" && h.Inbound.NodeID == nodeID {
			out = append(out, h.protocolHost())
		}
	}
	return out
}

// edgePlan plans the front end of a node, whether or not it is switched on. An empty nodeID means
// the machine of the panel itself. reserved are ports of other listeners of the node.
func (s *MemoryStore) edgePlan(nodeID string, httpsPort int, hosts []Host, reserved []int, certificates []acme.Certificate) edgeproxy.Plan {
	settings := s.EdgeProxy()
	if settings.PanelDomain == "" {
		settings.PanelDomain = s.edgeUpstreams.panelDomain
	}
	if settings.SubDomain == "" {
		settings.SubDomain = s.edgeUpstreams.subDomain
	}
	in := edgeproxy.Input{
		Settings: settings, HTTPSPort: httpsPort, Hosts: nodeHosts(hosts, nodeID),
		ReservedPorts: append([]int{statsPort}, reserved...),
	}
	if settings.PanelNodeID == nodeID {
		in.Panel, in.Subscription = s.edgeUpstreams.panel, s.edgeUpstreams.subscription
		in.SubscriptionPath = s.Paths().Sub + "/"
		// Issued certificates exist only on the machine of the panel.
		in.Certificate = func(domain string) (string, string) { return certificateFor(certificates, domain) }
	}
	return edgeproxy.Build(in)
}

// statsPort is the port of nodecontrol.StatsAPIAddr, which Xray occupies on every node.
const statsPort = 10085

// certificateFor returns the files of an issued certificate that covers the domain, or empty
// strings.
func certificateFor(certificates []acme.Certificate, domain string) (cert, key string) {
	_, parent, _ := strings.Cut(domain, ".")
	for _, c := range certificates {
		// Browsers do not trust staging certificates.
		if c.NotAfter != nil && !c.Staging && (slices.Contains(c.Domains, domain) || slices.Contains(c.Domains, "*."+parent)) {
			return c.CertPath, c.KeyPath
		}
	}
	return "", ""
}

// PanelEdgeFiles returns the Nginx files for the machine of the panel. They are empty of
// directives if multiplexing is off, or if the agent of a node on this machine is responsible.
func (s *MemoryStore) PanelEdgeFiles(httpsPort int, certificates []acme.Certificate) (edgeproxy.Files, error) {
	if settings := s.EdgeProxy(); !settings.Enabled || settings.PanelNodeID != "" {
		return edgeproxy.Disabled(), nil
	}
	return edgeproxy.Render(s.edgePlan("", httpsPort, nil, nil, certificates).Config)
}

// edge returns the front end of a node for the hub, or nil if the node has none. Problems are
// kept for the API.
func (r *RoutingService) edge(n nodecontrol.Node, hosts []Host, overlay nodecontrol.Overlay) (*nodecontrol.Edge, error) {
	delete(r.edgeProblems, n.ID)
	// The agent must have said that it may manage Nginx. Otherwise the inbounds would move to
	// loopback with nothing in front of them.
	if n.EdgeProxyPort == 0 || !r.store.EdgeProxy().EnabledFor(n.ID) {
		return nil, nil
	}
	var reserved []int
	for _, in := range overlay.Inbounds {
		reserved = append(reserved, in.Inbound.ListenPort)
	}
	plan := r.store.edgePlan(n.ID, n.EdgeProxyPort, hosts, reserved, r.issued())
	if len(plan.Problems) > 0 {
		r.edgeProblems[n.ID] = plan.Problems
	}
	files, err := edgeproxy.Render(plan.Config)
	if err != nil {
		r.edgeProblems[n.ID] = append(r.edgeProblems[n.ID], edgeproxy.Problem{Name: "nginx", Message: err.Error()})
		return nil, err
	}
	return &nodecontrol.Edge{Files: files, Bindings: plan.Bindings}, nil
}

// WithCertificates lets the domains of the panel use issued certificates. It must be called
// before the service is used, and returns the service.
func (r *RoutingService) WithCertificates(certificates *acme.Manager) *RoutingService {
	r.certificates = certificates
	return r
}

func (r *RoutingService) issued() []acme.Certificate {
	if r.certificates == nil {
		return nil
	}
	return r.certificates.List()
}

// edgeProblemsOf returns the problems found by the latest Reconcile, never nil.
func (r *RoutingService) edgeProblemsOf(nodeID string) []edgeproxy.Problem {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]edgeproxy.Problem{}, r.edgeProblems[nodeID]...)
}

// ----- Endpoints -----

// edgeProxyInfo is the EdgeProxyStatus schema of api/openapi.yaml.
type edgeProxyInfo struct {
	edgeproxy.Settings
	Nodes []edgeProxyNode `json:"nodes"`
}

type edgeProxyNode struct {
	NodeID  string `json:"node_id"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"` // by the settings
	// NginxReady tells that the agent may manage Nginx, and Active that Nginx serves the node.
	NginxReady bool                `json:"nginx_ready"`
	Active     bool                `json:"active"`
	Problems   []edgeproxy.Problem `json:"problems"`
}

func (s *server) edgeProxyInfo() edgeProxyInfo {
	info := edgeProxyInfo{Settings: s.Store.EdgeProxy(), Nodes: []edgeProxyNode{}}
	if s.Nodes == nil {
		return info
	}
	for _, n := range s.Nodes.Nodes() {
		info.Nodes = append(info.Nodes, edgeProxyNode{
			NodeID: n.ID, Name: n.Name, Enabled: info.EnabledFor(n.ID), NginxReady: n.EdgeProxyPort != 0,
			Active: n.EdgeProxyActive, Problems: s.Routing.edgeProblemsOf(n.ID),
		})
	}
	return info
}

func (s *server) getEdgeProxy(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.edgeProxyInfo())
}

// updateEdgeProxy is reserved for owners by the route table in NewHandler: it changes how the
// whole cluster is reached, including the panel itself.
func (s *server) updateEdgeProxy(w http.ResponseWriter, r *http.Request) {
	var req struct {
		edgeproxy.Settings
		// These shadow the embedded fields to notice when they are missing. Forgetting one must
		// neither turn the front end off nor change single nodes.
		Enabled       *bool            `json:"enabled"`
		NodeOverrides *map[string]bool `json:"node_overrides"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	if req.Enabled == nil {
		s.writeError(w, http.StatusBadRequest, "enabled is required")
		return
	}
	settings := req.Settings
	settings.Enabled, settings.NodeOverrides = *req.Enabled, s.Store.EdgeProxy().NodeOverrides
	if req.NodeOverrides != nil {
		settings.NodeOverrides = *req.NodeOverrides
	}
	settings, err := settings.Normalize()
	if err == nil {
		err = s.checkEdgeNodes(settings, req.NodeOverrides != nil)
	}
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.Store.UpdateEdgeProxy(settings, s.actor(r))
	if s.Routing != nil {
		s.Routing.Reconcile()
	}
	s.writeJSON(w, http.StatusOK, s.edgeProxyInfo())
}

// checkEdgeNodes refuses unknown nodes, which would silently have no effect.
func (s *server) checkEdgeNodes(settings edgeproxy.Settings, overrides bool) error {
	known := func(id string) bool { return s.Nodes != nil && s.Routing.hasNode(id) }
	if settings.PanelNodeID != "" && !known(settings.PanelNodeID) {
		return errors.New("panel_node_id is not a known node")
	}
	if overrides {
		for id := range settings.NodeOverrides {
			if !known(id) {
				return errors.New("node_overrides contains an unknown node")
			}
		}
	}
	return nil
}

// previewEdgeProxy renders the files without applying them, also while multiplexing is off. With
// the query parameter node_id it shows that node, otherwise the machine of the panel.
func (s *server) previewEdgeProxy(w http.ResponseWriter, r *http.Request) {
	nodeID, httpsPort := strings.ToLower(r.URL.Query().Get("node_id")), edgeproxy.DefaultHTTPSPort
	if nodeID == "" {
		nodeID = s.Store.EdgeProxy().PanelNodeID
	}
	var issued []acme.Certificate
	if s.Certificates != nil {
		issued = s.Certificates.List()
	}
	if nodeID != "" {
		if s.Nodes == nil || !s.Routing.hasNode(nodeID) {
			s.writeError(w, http.StatusNotFound, "node not found")
			return
		}
		for _, n := range s.Nodes.Nodes() {
			if n.ID == nodeID && n.EdgeProxyPort != 0 {
				httpsPort = n.EdgeProxyPort
			}
		}
	}
	plan := s.Store.edgePlan(nodeID, httpsPort, s.Store.Hosts(), nil, issued)
	files, err := edgeproxy.Render(plan.Config)
	if err != nil {
		s.writeError(w, http.StatusConflict, err.Error())
		return
	}
	s.writeJSON(w, http.StatusOK, struct {
		NodeID string `json:"node_id"` // empty for the machine of the panel
		edgeproxy.Files
		Problems []edgeproxy.Problem `json:"problems"`
	}{nodeID, files, append([]edgeproxy.Problem{}, plan.Problems...)})
}

// checkEdgeConflict refuses a new host that Nginx could not serve next to the existing ones. It
// only matters for nodes that run behind Nginx: elsewhere, two inbounds may well share a name.
func (s *server) checkEdgeConflict(h Host) error {
	if !h.Enabled || !s.Store.edgeActive(h.Inbound.NodeID) {
		return nil
	}
	h.ID = "new"
	plan := s.Store.edgePlan(h.Inbound.NodeID, 0, append(s.Store.Hosts(), h), nil, nil)
	if message := plan.ProblemFor(h.ID); message != "" {
		return fmt.Errorf("the node runs behind Nginx: %s", message)
	}
	return nil
}

func (s *MemoryStore) edgeActive(nodeID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.edgeNodes[nodeID]
}
