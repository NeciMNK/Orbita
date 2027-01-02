package api

// This file implements the endpoints for server-side routing (cascades, fixed exits, AI
// domains, WARP) and speed tiers. The rules live in internal/routing and
// internal/shaper. Every change of routing is followed by a Reconcile, so that nodes
// receive it with their next heartbeat.

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/NeciMNK/orbita/internal/routing"
	"github.com/NeciMNK/orbita/internal/shaper"
)

func (s *server) listCascades(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.Store.Cascades())
}

func (s *server) createCascade(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name        string   `json:"name"`
		EntryNodeID string   `json:"entry_node_id"`
		ExitNodeIDs []string `json:"exit_node_ids"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	cascade := routing.Cascade{Name: req.Name, EntryNodeID: strings.ToLower(req.EntryNodeID), ExitNodeIDs: lowerAll(req.ExitNodeIDs)}
	if !validName(cascade.Name, maxUsernameLength) {
		s.writeError(w, http.StatusBadRequest,
			fmt.Sprintf("name must be 1-%d printable characters without surrounding spaces, < or >", maxUsernameLength))
		return
	}
	if err := cascade.Validate(s.Routing.nodes()); err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	created, err := s.Store.CreateCascade(cascade, s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.Routing.Reconcile()
	// Read it again, because only now the service links exist.
	for _, c := range s.Store.Cascades() {
		if c.ID == created.ID {
			created = c
		}
	}
	if created.Links == nil { // deleted by somebody else in the meantime
		created.Links = []routing.ServiceLink{}
	}
	s.writeJSON(w, http.StatusCreated, created)
}

func (s *server) deleteCascade(w http.ResponseWriter, r *http.Request) {
	s.deleteByID(w, r, s.thenReconcile(s.Store.DeleteCascade))
}

// thenReconcile applies the routing after a successful deletion.
func (s *server) thenReconcile(remove func(string, Actor) error) func(string, Actor) error {
	return func(id string, actor Actor) error {
		if err := remove(id, actor); err != nil {
			return err
		}
		s.Routing.Reconcile()
		return nil
	}
}

func (s *server) listFixedExits(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.Store.FixedExits())
}

func (s *server) createFixedExit(w http.ResponseWriter, r *http.Request) {
	var fixed routing.FixedExit
	if !s.readJSON(w, r, &fixed) {
		return
	}
	fixed.UserID, fixed.SquadID = strings.ToLower(fixed.UserID), strings.ToLower(fixed.SquadID)
	fixed.ExitNodeID = strings.ToLower(fixed.ExitNodeID)
	if err := fixed.Validate(s.Routing.nodes()); err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	created, err := s.Store.CreateFixedExit(fixed, s.actor(r)) // assigns the ID
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.Routing.Reconcile()
	s.writeJSON(w, http.StatusCreated, created)
}

func (s *server) deleteFixedExit(w http.ResponseWriter, r *http.Request) {
	s.deleteByID(w, r, s.thenReconcile(s.Store.DeleteFixedExit))
}

// aiDomainInfo is the AIDomainConfig schema of api/openapi.yaml.
type aiDomainInfo struct {
	routing.AIDomainConfig
	ActiveNodeID *string `json:"active_node_id"` // null while the feature is off
}

func (s *server) getAIDomains(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, aiDomainInfo{s.Store.AIDomains(), nullable(s.Routing.failover.Active())})
}

func (s *server) updateAIDomains(w http.ResponseWriter, r *http.Request) {
	var req struct {
		routing.AIDomainConfig
		// Shadows the embedded field to tell a missing value from false: a PUT replaces
		// everything, and forgetting the field must not switch the feature off.
		Enabled *bool `json:"enabled"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	if req.Enabled == nil {
		s.writeError(w, http.StatusBadRequest, "enabled is required")
		return
	}
	config := req.AIDomainConfig
	config.Enabled = *req.Enabled
	config.PrimaryNodeID, config.FallbackNodeIDs = strings.ToLower(config.PrimaryNodeID), lowerAll(config.FallbackNodeIDs)
	config, err := config.Normalize(s.Routing.nodes())
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.Store.UpdateAIDomains(config, s.actor(r))
	s.Routing.Reconcile() // before reading the active exit
	s.writeJSON(w, http.StatusOK, aiDomainInfo{config, nullable(s.Routing.failover.Active())})
}

// warpInfo is the WarpConfig schema of api/openapi.yaml.
type warpInfo struct {
	NodeID string `json:"node_id"`
	routing.WarpConfig
	HasPrivateKey bool `json:"has_private_key"`
}

// newWarpInfo replaces the private key by the information whether there is one.
func newWarpInfo(nodeID string, config routing.WarpConfig) warpInfo {
	info := warpInfo{NodeID: nodeID, WarpConfig: config, HasPrivateKey: config.PrivateKey != ""}
	info.PrivateKey = ""
	return info
}

// warpNode returns the known node in the path, or writes an error.
func (s *server) warpNode(w http.ResponseWriter, r *http.Request) (string, bool) {
	id, ok := s.pathID(w, r)
	if ok && !s.Routing.hasNode(id) {
		s.writeError(w, http.StatusNotFound, "node not found")
		return "", false
	}
	return id, ok
}

func (s *server) getWarp(w http.ResponseWriter, r *http.Request) {
	id, ok := s.warpNode(w, r)
	if !ok {
		return
	}
	config, ok := s.Store.Warp(id)
	if !ok {
		var err error
		if config, err = (routing.WarpConfig{}).Normalize(); err != nil { // the defaults
			s.writeStoreError(w, err)
			return
		}
	}
	s.writeJSON(w, http.StatusOK, newWarpInfo(id, config))
}

func (s *server) updateWarp(w http.ResponseWriter, r *http.Request) {
	id, ok := s.warpNode(w, r)
	if !ok {
		return
	}
	var req struct {
		routing.WarpConfig
		Enabled *bool `json:"enabled"` // shadows the embedded field, see updateAIDomains
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	if req.Enabled == nil {
		s.writeError(w, http.StatusBadRequest, "enabled is required")
		return
	}
	config, err := s.Store.UpdateWarp(id, s.actor(r), func(current routing.WarpConfig) (routing.WarpConfig, error) {
		next := req.WarpConfig
		next.Enabled = *req.Enabled
		if next.PrivateKey == "" {
			// The API never returns the key, so clients cannot send it back.
			next.PrivateKey = current.PrivateKey
		}
		return next.Normalize()
	})
	if err != nil { // always from Normalize, whose messages contain no key
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.Routing.Reconcile()
	s.writeJSON(w, http.StatusOK, newWarpInfo(id, config))
}

func (s *server) listSpeedTiers(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.Store.SpeedTiers())
}

func (s *server) createSpeedTier(w http.ResponseWriter, r *http.Request) {
	var tier shaper.SpeedTier
	if !s.readJSON(w, r, &tier) {
		return
	}
	if err := tier.Validate(); err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	created, err := s.Store.CreateSpeedTier(tier, s.actor(r)) // assigns the ID
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, created)
}

func (s *server) deleteSpeedTier(w http.ResponseWriter, r *http.Request) {
	s.deleteByID(w, r, s.Store.DeleteSpeedTier)
}

// lowerAll returns the IDs in lower case, the form in which they are stored.
func lowerAll(ids []string) []string {
	out := slices.Clone(ids)
	for i := range out {
		out[i] = strings.ToLower(out[i])
	}
	return out
}
