package api

// This file implements node management, enrollment and the topology. The logic
// lives in internal/nodecontrol; agents talk to its mTLS listener and use this
// API only once, to join.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	nodedeploy "github.com/NeciMNK/orbita/deploy/node"
	"github.com/NeciMNK/orbita/internal/access"
	"github.com/NeciMNK/orbita/internal/auth"
	"github.com/NeciMNK/orbita/internal/dns"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
)

const (
	topologyInterval = 2 * time.Second
	// streamWriteTimeout ends streams to clients that stopped reading.
	streamWriteTimeout = 10 * time.Second

	installScriptPath = "/api/v1/nodes/install.sh"
)

func (s *server) listNodes(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, http.StatusOK, scopedNodes(scope(r), s.Nodes.Nodes()))
}

// createNode adds a node. A node admin may do so as well and then owns the node. Other admins who
// are limited to some nodes may not: their list was chosen by an owner and does not grow.
func (s *server) createNode(w http.ResponseWriter, r *http.Request) {
	session := scope(r)
	if session.Scoped() && session.Role != auth.RoleNodeAdmin {
		s.denyScope(w)
		return
	}
	var req createNodeRequest
	if !s.readJSON(w, r, &req) {
		return
	}
	if !s.checkNodeName(w, req.Name) {
		return
	}
	if session.Scoped() {
		// Before the node exists, because nobody but an owner could see a node without a grant.
		if err := s.Store.CheckNodeOwner(session.AdminID); err != nil {
			s.writeStoreError(w, err)
			return
		}
	}
	if err := s.Store.CheckAccessPolicy(req.AccessPolicy, access.Policy{}); err != nil {
		s.writeStoreError(w, err)
		return
	}
	node, assigned, err := s.registerNode(r.Context(), req)
	if err != nil {
		s.writeNodeError(w, err)
		return
	}
	if session.Scoped() {
		// The account first and then the sessions, like in updateAdmin: a login in between is
		// refused by sameLogin and cannot keep the old list.
		if err := s.Store.GrantNode(session.AdminID, node.ID, s.actor(r)); err != nil {
			// Only possible if an owner changed the account just now. The node stays for the owner.
			s.Logger.Error("a new node could not be given to its creator", "node_id", node.ID, "error", err)
			s.writeStoreError(w, err)
			return
		}
		s.sessions.AllowNode(session.AdminID, node.ID)
	}
	s.Store.recordNode("node.create", node.ID, s.actor(r), map[string]any{"name": node.Name, "domain": node.Domain})
	// The first config of the node should already contain its routing.
	s.Routing.Reconcile()
	s.writeJSON(w, http.StatusCreated, createdNode{Node: node, DNS: assigned})
}

// checkNodeName refuses a name with markup, see validName, and reports whether it is fine. The
// hub checks everything else. This check is not part of the hub, because the hub also restores
// saved nodes and accepts certificates, whose names older versions may have allowed.
func (s *server) checkNodeName(w http.ResponseWriter, name string) bool {
	if hasMarkup(name) {
		s.writeError(w, http.StatusBadRequest, "name must not contain < or >")
		return false
	}
	return true
}

// joinTokenResponse is the JoinToken schema of api/openapi.yaml.
type joinTokenResponse struct {
	nodecontrol.JoinToken
	InstallCommand string `json:"install_command"`
}

func (s *server) createJoinToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		NodeID string `json:"node_id"` // existing node, or
		nodecontrol.NodeSpec
		TTLMinutes int `json:"ttl_minutes"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	if !s.checkNodeName(w, req.Name) {
		return
	}
	nodeID := strings.ToLower(req.NodeID)
	// An empty ID asks for a node that is created by the join. Nobody would own it, so a node admin
	// has to create the node first.
	if !scope(r).AllowsNode(nodeID) {
		s.denyScope(w)
		return
	}
	if err := s.Store.CheckAccessPolicy(req.AccessPolicy, access.Policy{}); err != nil {
		s.writeStoreError(w, err)
		return
	}
	// Check the range before the conversion, which could overflow.
	maxMinutes := int(nodecontrol.MaxTokenTTL / time.Minute)
	if req.TTLMinutes < 0 || req.TTLMinutes > maxMinutes {
		s.writeError(w, http.StatusBadRequest, fmt.Sprintf("ttl_minutes must be between 1 and %d", maxMinutes))
		return
	}
	panelURL, err := s.panelURL(r)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	token, err := s.Nodes.CreateJoinToken(nodeID, req.NodeSpec, time.Duration(req.TTLMinutes)*time.Minute)
	if err != nil {
		s.writeNodeError(w, err)
		return
	}
	// The token itself is a credential and must not appear in the audit log.
	s.Store.recordNode("node.join_token", nodeID, s.actor(r),
		map[string]any{"name": req.Name, "expires_at": token.ExpiresAt})
	s.writeJSON(w, http.StatusCreated, joinTokenResponse{
		JoinToken: token, InstallCommand: installCommand(panelURL, token.Token),
	})
}

// installCommand returns the shell command that joins a server. Both arguments must be free
// of quotes, which panelURL and the encoding of tokens guarantee.
func installCommand(panelURL, token string) string {
	return fmt.Sprintf("curl -fsSL '%s%s' | sudo bash -s -- --join '%s' --master '%s'",
		panelURL, installScriptPath, token, panelURL)
}

// hostPattern contains no character with a meaning in a shell.
var hostPattern = regexp.MustCompile(`^([A-Za-z0-9.-]+|\[[0-9A-Fa-f:.]+\])(:[0-9]{1,5})?$`)

// panelURL returns the URL under which a node can reach this panel: the
// configured one, or else the address in the browser of the admin, followed by the
// base path. That one contains no character with a meaning in a shell either.
func (s *server) panelURL(r *http.Request) (string, error) {
	base := s.Store.Paths().Panel
	if s.PublicURL != "" {
		return s.PublicURL + base, nil
	}
	// The Host header is client input and ends up in a command that runs as root.
	if !hostPattern.MatchString(r.Host) {
		return "", errors.New("the Host header is not a valid host name")
	}
	// Always HTTPS: the panel sits behind a TLS proxy, and the installer refuses
	// plain HTTP.
	return "https://" + r.Host + base, nil
}

// joinNode is reachable without a session: the join token authenticates the
// request. It has 256 random bits, so guessing needs no rate limit.
func (s *server) joinNode(w http.ResponseWriter, r *http.Request) {
	var req nodecontrol.JoinRequest
	if !s.readJSON(w, r, &req) {
		return
	}
	req.RemoteIP = s.clientIP(r)
	resp, err := s.Nodes.Enroll(req)
	if err != nil {
		s.writeNodeError(w, err)
		return
	}
	s.Store.recordNode("node.join", resp.NodeID, Actor{IP: req.RemoteIP}, map[string]any{"name": resp.NodeName})
	// A token can create the node. Assign its routing before the agent fetches a config,
	// which saves a restart of Xray right after the start.
	s.Routing.Reconcile()
	s.writeJSON(w, http.StatusOK, resp)
}

// probePeer asks other nodes to check a node. Nodes only poll the master, so the answer names
// the peers, and the results follow in the node list after some seconds.
func (s *server) probePeer(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	peers, err := s.Nodes.ProbePeer(id)
	if err != nil {
		s.writeNodeError(w, err)
		return
	}
	s.Store.recordNode("node.probe_peer", id, s.actor(r), map[string]any{"peers": len(peers)})
	session, visible := scope(r), []string{}
	for _, peer := range peers {
		if session.AllowsNode(peer) {
			visible = append(visible, peer)
		}
	}
	s.writeJSON(w, http.StatusAccepted, map[string]any{"node_id": id, "peer_ids": visible})
}

func (s *server) getInstallScript(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if _, err := w.Write(nodedeploy.InstallScript); err != nil {
		s.Logger.Debug("write response", "error", err)
	}
}

func (s *server) getTopology(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.topology())
}

// streamTopology sends a snapshot every topologyInterval as server-sent events.
// Complete snapshots instead of changes let a client join or reconnect at any
// time without extra logic.
func (s *server) streamTopology(w http.ResponseWriter, r *http.Request) {
	control := http.NewResponseController(w)
	// The server's read timeout covers the whole request and would cut the stream.
	// Response recorders in tests do not support deadlines, hence the ignored
	// errors.
	_ = control.SetReadDeadline(time.Time{})
	header := w.Header()
	header.Set("Content-Type", "text/event-stream")
	header.Set("Cache-Control", "no-store")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("X-Accel-Buffering", "no") // nginx would hold the events back

	ticker := time.NewTicker(topologyInterval)
	defer ticker.Stop()
	for {
		data, err := json.Marshal(s.topology())
		if err != nil {
			s.Logger.Error("encode topology", "error", err)
			return
		}
		_ = control.SetWriteDeadline(time.Now().Add(streamWriteTimeout))
		if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
			return
		}
		if err := control.Flush(); err != nil {
			return
		}
		select {
		case <-ticker.C:
		case <-r.Context().Done():
			return
		case <-s.Shutdown:
			return
		}
		// The guard checked the session only when the stream began. Without this, a
		// logged-out or expired admin would keep receiving data.
		if !s.disableAuth {
			if _, ok := s.sessions.Get(s.cookies.Token(r)); !ok {
				return
			}
		}
	}
}

func (s *server) writeNodeError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, nodecontrol.ErrInvalid):
		status = http.StatusBadRequest
	case errors.Is(err, nodecontrol.ErrTokenRejected):
		status = http.StatusUnauthorized
	case errors.Is(err, nodecontrol.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, errDNSRejected):
		status = http.StatusBadGateway
	case errors.Is(err, dns.ErrNoBaseDomain), errors.Is(err, nodecontrol.ErrNameTaken), errors.Is(err, nodecontrol.ErrTooManyTokens),
		errors.Is(err, nodecontrol.ErrCannotProbe):
		status = http.StatusConflict
	case errors.Is(err, nodecontrol.ErrNoEndpoints):
		status = http.StatusServiceUnavailable
	default:
		s.Logger.Error("node operation failed", "error", err)
		s.writeError(w, status, "internal error")
		return
	}
	s.writeError(w, status, err.Error())
}

// recordNode writes an audit entry for a node operation.
func (s *MemoryStore) recordNode(action, nodeID string, actor Actor, payload map[string]any) {
	s.mu.Lock()
	defer s.unlock()
	s.record(action, "node", nodeID, actor, payload)
}

// AddTraffic adds the traffic reported by a node to the users, identified by
// their ID. It is a nodecontrol.TrafficSink; the hub has removed duplicates.
// Unknown users are skipped, because a user may be gone before the last report.
// It must not store the change itself: the hub calls it with its lock held, which
// collecting the state needs too.
func (s *MemoryStore) AddTraffic(traffic []nodecontrol.UserTraffic) {
	s.mu.Lock()
	defer s.unlockDeferred()
	s.MarkDirty()
	// Index once: searching for every entry would be quadratic.
	byID := make(map[string]*User, len(s.users))
	for _, u := range s.users {
		byID[u.ID] = u
	}
	for _, t := range traffic {
		if u := byID[t.User]; u != nil {
			u.TrafficUploadBytes = nodecontrol.AddBytes(u.TrafficUploadBytes, t.UplinkBytes)
			u.TrafficDownloadBytes = nodecontrol.AddBytes(u.TrafficDownloadBytes, t.DownlinkBytes)
			u.TrafficUsedBytes = nodecontrol.AddBytes(u.TrafficUsedBytes, nodecontrol.AddBytes(t.UplinkBytes, t.DownlinkBytes))
		}
	}
}
