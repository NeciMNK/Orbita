package api

// This file implements the endpoints for the election state. The election itself lives in
// internal/cluster; masters.go adds and removes masters.

import (
	"errors"
	"net/http"

	"github.com/NeciMNK/orbita/internal/cluster"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
)

func (s *server) listMasters(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.Cluster.Masters())
}

// transferLeadership is reserved for owners by the route table in NewHandler.
func (s *server) transferLeadership(w http.ResponseWriter, r *http.Request) {
	var req struct {
		// TargetID is a pointer to tell a deliberate step-down ("") from a forgotten field.
		TargetID *string `json:"target_id"`
	}
	if !s.managesMasters(w) || !s.readJSON(w, r, &req) {
		return
	}
	if req.TargetID == nil {
		s.writeError(w, http.StatusBadRequest, "target_id is required; an empty one selects the best standby")
		return
	}
	leader, err := s.Cluster.TransferLeadership(*req.TargetID)
	switch {
	case errors.Is(err, cluster.ErrNotFound):
		s.writeError(w, http.StatusNotFound, err.Error())
		return
	case err != nil:
		s.writeError(w, http.StatusConflict, err.Error())
		return
	}
	s.Store.recordTransfer(leader, *req.TargetID == "", s.actor(r))
	s.writeJSON(w, http.StatusOK, leader)
}

// recordTransfer writes the audit entry for a completed transfer of the leadership.
func (s *MemoryStore) recordTransfer(leader cluster.MasterNode, stepDown bool, actor Actor) {
	s.mu.Lock()
	defer s.unlock()
	s.record("cluster.transfer", "master", leader.ID, actor, map[string]any{"name": leader.Name, "step_down": stepDown})
}

// topology returns the snapshot of the routing service with the election state added.
func (s *server) topology() nodecontrol.TopologySnapshot {
	snapshot := s.Routing.Topology()
	if s.Cluster != nil {
		snapshot.ClusterMasters = s.Cluster.Masters()
	}
	return snapshot
}
