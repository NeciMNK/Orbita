package api

// This file implements the endpoints for home networks and their access rules. The rules
// live in internal/homenet. Every change is followed by a Reconcile, so that the gateway
// node receives it, above all a revocation, with its next heartbeat.

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/NeciMNK/orbita/internal/homenet"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
)

func (s *server) listHomeNetworks(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.Routing.homeNetworks())
}

// createdHomeNetwork is the CreatedHomeNetwork schema of api/openapi.yaml.
type createdHomeNetwork struct {
	homenet.HomeNetwork
	// Files contain the credentials of the tunnel and are therefore returned only once, to
	// the admin who has just entered them.
	Files []homenet.File `json:"files"`
}

func (s *server) createHomeNetwork(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name       string               `json:"name"`
		NodeID     string               `json:"node_id"`
		TunnelType homenet.TunnelType   `json:"tunnel_type"`
		Subnets    []string             `json:"subnets"`
		Config     homenet.TunnelConfig `json:"config"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	if !validName(req.Name, maxUsernameLength) {
		s.writeError(w, http.StatusBadRequest,
			fmt.Sprintf("name must be 1-%d printable characters without surrounding spaces, < or >", maxUsernameLength))
		return
	}
	nodeID := strings.ToLower(req.NodeID)
	if !s.Routing.hasNode(nodeID) {
		s.writeError(w, http.StatusBadRequest, "node_id is not a known node")
		return
	}
	network, err := homenet.HomeNetwork{
		Name: req.Name, NodeID: nodeID, TunnelType: req.TunnelType, Subnets: req.Subnets, Config: req.Config,
	}.Normalize()
	if err != nil { // the messages contain no credentials
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	created, err := s.Store.CreateHomeNetwork(network, s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.Routing.Reconcile()
	files, err := created.RenderFiles()
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	out := createdHomeNetwork{HomeNetwork: created.Redacted(), Files: append([]homenet.File{}, files...)}
	out.Status = s.Routing.homeStatus()[nodeID]
	s.writeJSON(w, http.StatusCreated, out)
}

func (s *server) deleteHomeNetwork(w http.ResponseWriter, r *http.Request) {
	s.deleteByID(w, r, s.thenReconcile(s.Store.DeleteHomeNetwork))
}

func (s *server) listAccessRules(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	rules, err := s.Store.AccessRules(id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, rules)
}

func (s *server) createAccessRule(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		PrincipalType homenet.PrincipalType `json:"principal_type"`
		PrincipalID   string                `json:"principal_id"`
		AllowedCIDRs  []string              `json:"allowed_cidrs"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	network, err := s.Store.HomeNetwork(id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	// Networks never change, so the result stays valid until the rule is stored. If the
	// network is deleted in between, the store refuses the rule.
	rule, err := homenet.AccessRule{
		HomeNetworkID: id, PrincipalType: req.PrincipalType, PrincipalID: strings.ToLower(req.PrincipalID), AllowedCIDRs: req.AllowedCIDRs,
	}.Normalize(network)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	created, err := s.Store.CreateAccessRule(rule, s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.Routing.Reconcile()
	s.writeJSON(w, http.StatusCreated, created)
}

func (s *server) deleteAccessRule(w http.ResponseWriter, r *http.Request) {
	ruleID := r.PathValue("rule_id")
	if !uuidPattern.MatchString(ruleID) {
		s.writeError(w, http.StatusBadRequest, "rule_id must be a UUID")
		return
	}
	s.deleteByID(w, r, s.thenReconcile(func(id string, actor Actor) error {
		return s.Store.DeleteAccessRule(id, strings.ToLower(ruleID), actor)
	}))
}

// homeStatus returns the status that home networks get from their gateway, by node ID.
func (r *RoutingService) homeStatus() map[string]homenet.Status {
	out := make(map[string]homenet.Status)
	for _, n := range r.hub.Nodes() {
		switch {
		case !n.Enrolled:
			out[n.ID] = homenet.StatusPending
		case n.Status == nodecontrol.StatusOnline:
			out[n.ID] = homenet.StatusOnline
		case n.Status == nodecontrol.StatusDegraded:
			out[n.ID] = homenet.StatusDegraded
		default:
			out[n.ID] = homenet.StatusOffline
		}
	}
	return out
}

// homeNetworks returns all home networks with their status and without credentials.
func (r *RoutingService) homeNetworks() []homenet.HomeNetwork {
	networks, status := r.store.HomeNetworks(), r.homeStatus()
	for i, n := range networks {
		networks[i] = n.Redacted()
		networks[i].Status = status[n.NodeID] // nodes are never removed
	}
	return networks
}
