package api

// This file adds masters to the cluster, removes them and changes their priorities.
//
// Data flow: an owner registers a master and gets an install command with a one-time token.
// The new server exchanges the token for the state of this panel, the cluster CA and a
// credential (joinMaster), and proves with the credential every few seconds that it is alive
// (masterHeartbeat). internal/cluster checks the health and elects the leader; the store keeps
// the registrations, so that they survive a restart.
//
// Boundaries: a cluster is managed by the panel that the others joined (Options.JoinedTo is
// empty there). The state is copied once, when a master joins; later changes do not follow.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/NeciMNK/orbita/internal/cluster"
	"github.com/NeciMNK/orbita/internal/pki"
)

const (
	// masterTokenTTL limits how long a leaked install command stays dangerous.
	masterTokenTTL    = time.Hour
	maxMasterPriority = 10_000 // the same limit as for ORBITA_MASTER_PRIORITY

	masterInstallerURL = "https://raw.githubusercontent.com/NeciMNK/Orbita/main/deploy/install.sh"
)

// errMasterToken covers unknown, used and expired tokens and revoked credentials alike, so that
// the answer does not reveal whether a guessed one ever existed.
var errMasterToken = errors.New("the token is invalid, expired or already used")

// Names and addresses become part of a command that runs as root, so neither pattern allows a
// character with a meaning in a shell.
var (
	masterNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)
	masterHostPattern = regexp.MustCompile(`^([A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.)*[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
)

// masterRecord is the stored registration of another master. Tokens are kept as SHA-256
// hashes; they have 256 random bits, which makes a slow hash unnecessary.
type masterRecord struct {
	ID       string       `json:"id"`
	Name     string       `json:"name"`
	Address  string       `json:"address"`
	Priority int          `json:"priority"`
	Role     cluster.Role `json:"role"` // standby or witness
	// TokenHash belongs to the join token. It is empty once the master has joined.
	TokenHash      string    `json:"token_hash,omitempty"`
	TokenExpiresAt time.Time `json:"token_expires_at"`
	// CredentialHash belongs to the secret for heartbeats. It is empty until the master joins.
	CredentialHash string `json:"credential_hash,omitempty"`
}

func (r masterRecord) node() cluster.MasterNode {
	return cluster.MasterNode{ID: r.ID, Name: r.Name, Address: r.Address, Priority: r.Priority, Role: r.Role}
}

// MasterJoinRequest is the schema of the same name in api/openapi.yaml.
type MasterJoinRequest struct {
	Token string `json:"token"`
	// PublicKey is an X25519 key, for which the key of the cluster CA is encrypted.
	PublicKey []byte `json:"public_key"`
}

// MasterJoinResponse is the schema of the same name in api/openapi.yaml. It contains
// credentials. A witness gets neither the state nor the CA, as it needs none of them.
type MasterJoinResponse struct {
	Master          cluster.MasterNode `json:"master"`
	Credential      string             `json:"credential"`
	MasterEndpoints []string           `json:"master_endpoints"`
	State           json.RawMessage    `json:"state,omitempty"`
	CACertPEM       string             `json:"ca_cert_pem,omitempty"`
	CAKeySealed     []byte             `json:"ca_key_sealed,omitempty"` // see pki.Seal
}

// MasterHeartbeatRequest is the schema of the same name in api/openapi.yaml.
type MasterHeartbeatRequest struct {
	MasterID   string `json:"master_id"`
	Credential string `json:"credential"`
}

// createMasterResponse is the CreatedMaster schema of api/openapi.yaml.
type createMasterResponse struct {
	Master         cluster.MasterNode `json:"master"`
	JoinToken      string             `json:"join_token"`
	ExpiresAt      time.Time          `json:"expires_at"`
	InstallCommand string             `json:"install_command"`
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// managesMasters writes an error and returns false on a panel that joined another one. Changes
// made there would be overwritten by the next heartbeat.
func (s *server) managesMasters(w http.ResponseWriter) bool {
	if s.JoinedTo == "" {
		return true
	}
	s.writeError(w, http.StatusConflict, "this panel has joined a cluster; manage the masters at "+s.JoinedTo)
	return false
}

// The routes for changes are reserved for owners by the route table in NewHandler.

func (s *server) createMaster(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name     string       `json:"name"`
		Address  string       `json:"address"`
		Role     cluster.Role `json:"role"`
		Priority *int         `json:"priority"`
	}
	if !s.managesMasters(w) || !s.readJSON(w, r, &req) {
		return
	}
	switch {
	case !masterNamePattern.MatchString(req.Name):
		s.writeError(w, http.StatusBadRequest, "name must be 1-63 letters, digits, dots, dashes or underscores")
		return
	case req.Address != "" && !validMasterAddress(req.Address):
		s.writeError(w, http.StatusBadRequest, "address must be a domain or an IP address, optionally with a port")
		return
	case req.Role != cluster.RoleStandby && req.Role != cluster.RoleWitness:
		s.writeError(w, http.StatusBadRequest, "role must be standby or witness")
		return
	case !s.checkPriority(w, req.Priority):
		return
	case s.CA == nil:
		s.writeError(w, http.StatusServiceUnavailable, "this panel has no cluster CA")
		return
	}
	panelURL, err := s.panelURL(r)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.mastersMu.Lock()
	defer s.mastersMu.Unlock()
	token := newSubToken()
	record := masterRecord{
		ID: newUUID(), Name: req.Name, Address: req.Address, Priority: *req.Priority, Role: req.Role,
		TokenHash: hashToken(token), TokenExpiresAt: s.Store.now().UTC().Add(masterTokenTTL),
	}
	if err := s.Cluster.Add(record.node()); err != nil {
		s.writeMasterError(w, err)
		return
	}
	s.Store.addMaster(record, s.actor(r))
	s.writeJSON(w, http.StatusCreated, createMasterResponse{
		Master: record.node(), JoinToken: token, ExpiresAt: record.TokenExpiresAt,
		InstallCommand: masterInstallCommand(panelURL, token, record),
	})
}

// masterInstallCommand returns the shell command that installs a master. Its arguments are free
// of quotes: see panelURL, masterNamePattern and validMasterAddress.
func masterInstallCommand(panelURL, token string, m masterRecord) string {
	command := fmt.Sprintf("curl -fsSL '%s' | sudo bash -s -- --join-master '%s' --token '%s' --name '%s' --priority %d --role %s",
		masterInstallerURL, panelURL, token, m.Name, m.Priority, m.Role)
	if m.Address != "" && m.Role != cluster.RoleWitness { // nodes never connect to a witness
		command += fmt.Sprintf(" --master-address '%s'", m.Address)
	}
	return command
}

// validMasterAddress accepts a domain or an IP address, each with an optional port.
func validMasterAddress(address string) bool {
	if addr, err := netip.ParseAddr(address); err == nil {
		return addr.Zone() == "" // a zone may contain any character
	}
	if addr, err := netip.ParseAddrPort(address); err == nil {
		return addr.Addr().Zone() == "" && addr.Port() != 0
	}
	host, port, found := strings.Cut(address, ":")
	if found {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return false
		}
	}
	return len(host) <= 253 && masterHostPattern.MatchString(host)
}

// checkPriority also catches a missing field, which must not silently mean the highest rank.
func (s *server) checkPriority(w http.ResponseWriter, priority *int) bool {
	if priority == nil || *priority < 0 || *priority > maxMasterPriority {
		s.writeError(w, http.StatusBadRequest, fmt.Sprintf("priority is required and must be between 0 and %d", maxMasterPriority))
		return false
	}
	return true
}

func (s *server) updateMasterPriority(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Priority *int `json:"priority"`
	}
	if !s.managesMasters(w) || !s.readJSON(w, r, &req) || !s.checkPriority(w, req.Priority) {
		return
	}
	s.mastersMu.Lock() // keeps the stored priority and the one of the election equal
	defer s.mastersMu.Unlock()
	master, err := s.Cluster.SetPriority(r.PathValue("id"), *req.Priority)
	if err != nil {
		s.writeMasterError(w, err)
		return
	}
	s.Store.setMasterPriority(master, s.actor(r))
	s.writeJSON(w, http.StatusOK, master)
}

func (s *server) deleteMaster(w http.ResponseWriter, r *http.Request) {
	if !s.managesMasters(w) {
		return
	}
	id := r.PathValue("id")
	s.mastersMu.Lock()
	defer s.mastersMu.Unlock()
	if !s.Store.hasMaster(id) {
		if slices.ContainsFunc(s.Cluster.Masters(), func(m cluster.MasterNode) bool { return m.ID == id }) {
			// This panel itself: the others send their heartbeats here.
			s.writeError(w, http.StatusConflict, "the panel that manages the cluster cannot be removed")
			return
		}
		s.writeMasterError(w, cluster.ErrNotFound)
		return
	}
	master, err := s.Cluster.Remove(id)
	if err != nil {
		s.writeMasterError(w, err)
		return
	}
	s.Store.deleteMaster(master, s.actor(r)) // also revokes its token and credential
	s.writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// joinMaster is reachable without a session: the join token authenticates the request. It has
// 256 random bits, so guessing needs no rate limit.
func (s *server) joinMaster(w http.ResponseWriter, r *http.Request) {
	var req MasterJoinRequest
	if !s.managesMasters(w) || !s.readJSON(w, r, &req) {
		return
	}
	s.mastersMu.Lock()
	defer s.mastersMu.Unlock()
	record, ok := s.Store.masterByToken(req.Token)
	if !ok {
		s.writeMasterError(w, errMasterToken)
		return
	}
	resp := MasterJoinResponse{Credential: newSubToken(), MasterEndpoints: append([]string{}, s.MasterEndpoints...)}
	if record.Role != cluster.RoleWitness {
		// Everything that can fail comes before the token is used up.
		if len(req.PublicKey) != 32 {
			s.writeError(w, http.StatusBadRequest, "public_key must be an X25519 key")
			return
		}
		if err := s.fillMasterSnapshot(&resp, req.PublicKey); err != nil {
			s.writeMasterError(w, err)
			return
		}
	}
	if err := s.Cluster.Heartbeat(record.ID, 0); err != nil {
		s.writeMasterError(w, err)
		return
	}
	s.Store.completeMasterJoin(record.ID, hashToken(resp.Credential), Actor{IP: s.clientIP(r)})
	resp.Master = record.node()
	for _, m := range s.Cluster.Masters() {
		if m.ID == record.ID {
			resp.Master = m
		}
	}
	s.writeJSON(w, http.StatusOK, resp)
}

// fillMasterSnapshot adds the state and the cluster CA to the answer. Nodes accept a second
// master only if it has the same CA.
func (s *server) fillMasterSnapshot(resp *MasterJoinResponse, publicKey []byte) error {
	if s.CA == nil {
		return errors.New("no cluster CA")
	}
	key, err := s.CA.KeyPEM()
	if err != nil {
		return err
	}
	if resp.CAKeySealed, err = pki.Seal(publicKey, key); err != nil {
		return err
	}
	resp.CACertPEM = string(s.CA.CertPEM())
	resp.State, err = s.Store.marshalForMaster()
	return err
}

// masterHeartbeat renews the lease of a master that has joined, and returns the state of the
// cluster, so that all panels show the same.
func (s *server) masterHeartbeat(w http.ResponseWriter, r *http.Request) {
	var req MasterHeartbeatRequest
	if !s.managesMasters(w) || !s.readJSON(w, r, &req) {
		return
	}
	err := errMasterToken
	if s.Store.checkMasterCredential(req.MasterID, req.Credential) {
		err = s.Cluster.Heartbeat(req.MasterID, 0) // the state has no replication whose lag could be measured
	}
	if err != nil {
		s.writeMasterError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, s.Cluster.Masters())
}

func (s *server) writeMasterError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, errMasterToken):
		status = http.StatusUnauthorized
	case errors.Is(err, cluster.ErrInvalid):
		status = http.StatusBadRequest
	case errors.Is(err, cluster.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, cluster.ErrOffline), errors.Is(err, cluster.ErrNameTaken),
		errors.Is(err, cluster.ErrIsLeader), errors.Is(err, cluster.ErrNotEligible):
		status = http.StatusConflict
	default:
		s.Logger.Error("master operation failed", "error", err)
		s.writeError(w, status, "internal error")
		return
	}
	s.writeError(w, status, err.Error())
}

// RestoreMasters registers the stored masters with the coordinator after a start, and applies a
// priority of this panel that was set in the web UI. They count as offline until their next
// heartbeat.
func (s *MemoryStore) RestoreMasters(c *cluster.Coordinator, local cluster.MasterNode) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.localPriority != nil {
		local.Priority = *s.localPriority
	}
	nodes := []cluster.MasterNode{local}
	for _, r := range s.masters {
		nodes = append(nodes, r.node())
	}
	for _, m := range nodes {
		if err := c.Register(m); err != nil {
			return fmt.Errorf("master %q: %w", m.Name, err)
		}
	}
	return nil
}

// masterIndex returns the position of a master, or -1. It requires s.mu to be held.
func (s *MemoryStore) masterIndex(id string) int {
	return slices.IndexFunc(s.masters, func(r masterRecord) bool { return r.ID == id })
}

func (s *MemoryStore) hasMaster(id string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.masterIndex(id) >= 0
}

func (s *MemoryStore) addMaster(r masterRecord, actor Actor) {
	s.mu.Lock()
	defer s.unlock()
	s.masters = append(s.masters, r)
	// The token is a credential and must not appear in the audit log.
	s.record("master.create", "master", r.ID, actor,
		map[string]any{"name": r.Name, "role": r.Role, "priority": r.Priority, "expires_at": r.TokenExpiresAt})
}

// masterByToken returns the master that a valid join token belongs to.
func (s *MemoryStore) masterByToken(token string) (masterRecord, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	hash := hashToken(token)
	for _, r := range s.masters {
		if r.TokenHash == hash && s.now().Before(r.TokenExpiresAt) {
			return r, true
		}
	}
	return masterRecord{}, false
}

// completeMasterJoin uses up the token and stores the credential that replaces it.
func (s *MemoryStore) completeMasterJoin(id, credentialHash string, actor Actor) {
	s.mu.Lock()
	defer s.unlock()
	r := &s.masters[s.masterIndex(id)] // present: the caller holds mastersMu since masterByToken
	r.TokenHash, r.CredentialHash = "", credentialHash
	s.record("master.join", "master", id, actor, map[string]any{"name": r.Name})
}

func (s *MemoryStore) checkMasterCredential(id, credential string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	i := s.masterIndex(id)
	// Comparing hashes of random secrets reveals nothing useful through its timing.
	return i >= 0 && s.masters[i].CredentialHash == hashToken(credential)
}

func (s *MemoryStore) setMasterPriority(m cluster.MasterNode, actor Actor) {
	s.mu.Lock()
	defer s.unlock()
	if i := s.masterIndex(m.ID); i >= 0 {
		s.masters[i].Priority = m.Priority
	} else {
		s.localPriority = &m.Priority // this panel, whose ID changes with every start
	}
	s.record("master.priority", "master", m.ID, actor, map[string]any{"name": m.Name, "priority": m.Priority})
}

func (s *MemoryStore) deleteMaster(m cluster.MasterNode, actor Actor) {
	s.mu.Lock()
	defer s.unlock()
	s.masters = slices.DeleteFunc(s.masters, func(r masterRecord) bool { return r.ID == m.ID })
	s.record("master.delete", "master", m.ID, actor, map[string]any{"name": m.Name, "healthy": m.Healthy})
}

// marshalForMaster returns the state for a new master. The registrations stay here, since only
// this panel manages the cluster.
func (s *MemoryStore) marshalForMaster() ([]byte, error) {
	doc := s.stateDocument()
	doc.Masters, doc.LocalMasterPriority = nil, nil
	return json.Marshal(doc)
}
