package api

// This file implements the endpoints for backups and for rebuilding a lost node. The logic
// lives in internal/backup. No response contains the content of a snapshot or the off-site
// target, because both include credentials.

import (
	"net/http"

	"github.com/NeciMNK/orbita/internal/backup"
)

func (s *server) listBackups(w http.ResponseWriter, _ *http.Request) {
	backups, err := s.Backups.List()
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, backups)
}

func (s *server) createBackup(w http.ResponseWriter, r *http.Request) {
	created, err := s.Backups.Create()
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.Store.recordBackup(created, s.actor(r))
	s.writeJSON(w, http.StatusCreated, created)
}

// verifyBackup answers 422 for a damaged snapshot. It changes nothing, so viewers may use it.
func (s *server) verifyBackup(w http.ResponseWriter, r *http.Request) {
	report, err := s.Backups.Verify(r.PathValue("id"))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, report)
}

// createRestoreBundle is reserved for owners by the route table in NewHandler: whoever runs
// the command takes over the identity of the node and receives its config with all keys.
func (s *server) createRestoreBundle(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	panelURL, err := s.panelURL(r)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	bundle, err := backup.BuildNodeBundle(s.Nodes, id, func(token string) string { return installCommand(panelURL, token) })
	if err != nil {
		s.writeNodeError(w, err)
		return
	}
	// Without the command, which contains the token.
	s.Store.recordNode("node.restore_bundle", id, s.actor(r),
		map[string]any{"name": bundle.Node.Name, "expires_at": bundle.ExpiresAt})
	s.writeJSON(w, http.StatusCreated, bundle)
}

// recordBackup writes the audit entry for a snapshot that an admin has requested.
func (s *MemoryStore) recordBackup(b backup.Info, actor Actor) {
	s.mu.Lock()
	defer s.unlock()
	s.record("backup.create", "backup", b.ID, actor, map[string]any{"size_bytes": b.SizeBytes, "sha256": b.SHA256})
}
