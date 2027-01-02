package api

// This file stores admin accounts and implements the endpoints to manage them. Password hashes and
// TOTP secrets stay inside the package: no exported type or JSON response contains them.
//
// There are two kinds of accounts. Those from the environment are created at each start and are not
// part of the state file; they are the way back in if every other owner is lost, so the API cannot
// change them. Those created by an owner are stored in state.json.

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/NeciMNK/orbita/internal/auth"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
)

// maxAdmins bounds the number of stored accounts, and maxAdminNodes the nodes of each.
const (
	maxAdmins     = 1000
	maxAdminNodes = 1000
)

var (
	errInvalidAdmin = errors.New("invalid admin account")
	errEnvAdmin     = errors.New("this account is set by the environment of the panel and can only be changed on the server")
	errOwnAdmin     = errors.New("you cannot delete, disable or limit your own account or change its role")
)

// admin is a row of the admins table (spec/data-model.md). Its fields are guarded by
// MemoryStore.mu; the slice is replaced as a whole.
type admin struct {
	id             string
	username       string // never changes, as the stored TOTP secrets go by it
	passwordHash   string
	role           auth.Role
	allowedNodeIDs []string // see auth.Session.Scoped
	disabled       bool
	createdAt      time.Time
	fromEnv        bool
	totpSecret     string // from the environment; empty means none, see MemoryStore.totpFor

	// lastTOTPStep is the time step of the last accepted code. See consumeTOTPStep.
	lastTOTPStep int64
}

// adminRecord is the stored form of an account that was created in the panel.
type adminRecord struct {
	ID             string    `json:"id"`
	Username       string    `json:"username"`
	PasswordHash   string    `json:"password_hash"` // PBKDF2-HMAC-SHA256, see auth.HashPassword
	Role           auth.Role `json:"role"`
	AllowedNodeIDs []string  `json:"allowed_node_ids"`
	Disabled       bool      `json:"disabled"`
	CreatedAt      time.Time `json:"created_at"`
}

// AdminInfo is the Admin schema of api/openapi.yaml.
type AdminInfo struct {
	ID             string    `json:"id"`
	Username       string    `json:"username"`
	Role           auth.Role `json:"role"`
	AllowedNodeIDs []string  `json:"allowed_node_ids"` // empty means all, but none for a node_admin
	Disabled       bool      `json:"disabled"`
	TOTPEnabled    bool      `json:"totp_enabled"`
	Source         string    `json:"source"` // "env" or "store"
	CreatedAt      time.Time `json:"created_at"`
}

// NewAdmin holds the parameters for creating an account.
type NewAdmin struct {
	Username       string
	Password       string
	Role           auth.Role
	AllowedNodeIDs []string // lower case
}

// AdminChange is a change of an account. Nil fields stay as they are.
type AdminChange struct {
	Password       *string
	Role           *auth.Role
	AllowedNodeIDs *[]string // lower case
	Disabled       *bool
}

// checkAdminScope reports whether a role and a list of nodes fit together. The list of a node_admin
// may be empty: auth.Session.Scoped then allows no node until they add their first own one.
func checkAdminScope(role auth.Role, nodeIDs []string) error {
	switch {
	case !role.Valid():
		return fmt.Errorf("%w: role must be owner, operator, node_admin or viewer", errInvalidAdmin)
	case role == auth.RoleOwner && len(nodeIDs) > 0:
		// An owner can create other owners, so a limit would only look like one.
		return fmt.Errorf("%w: an owner cannot be limited to nodes", errInvalidAdmin)
	case len(nodeIDs) > maxAdminNodes || slices.ContainsFunc(nodeIDs, func(id string) bool { return !uuidPattern.MatchString(id) }):
		return fmt.Errorf("%w: allowed_node_ids must contain at most %d UUIDs", errInvalidAdmin, maxAdminNodes)
	}
	return nil
}

// AddAdmin creates an account from the environment and returns its ID. An empty totpSecret
// disables the second factor. The account is not stored; see CreateAdmin for those that are.
func (s *MemoryStore) AddAdmin(username, password string, role auth.Role, totpSecret string) (string, error) {
	// Not validName: a name that older versions accepted must not keep the panel from starting.
	if !printableName(username, maxUsernameLength) {
		return "", errors.New("invalid admin username")
	}
	if !role.Valid() {
		return "", fmt.Errorf("unknown role %q", role)
	}
	if totpSecret != "" {
		// Fail now: with an unusable secret nobody could ever log in.
		if err := auth.ValidateTOTPSecret(totpSecret); err != nil {
			return "", err
		}
	}
	// Hashing is slow on purpose, so do it before taking the lock.
	hash, err := auth.HashPassword(password)
	if err != nil {
		return "", err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.findAdmin(username); err == nil {
		return "", fmt.Errorf("admin %w", errConflict)
	}
	a := &admin{
		id: newUUID(), username: username, passwordHash: hash, role: role, totpSecret: totpSecret,
		fromEnv: true, createdAt: s.now().UTC(),
	}
	s.admins = append(s.admins, a)
	return a.id, nil
}

// adminInfo requires s.mu to be held.
func (s *MemoryStore) adminInfo(a *admin) AdminInfo {
	source := "store"
	if a.fromEnv {
		source = "env"
	}
	_, totp := s.totpFor(a)
	return AdminInfo{
		ID: a.id, Username: a.username, Role: a.role, AllowedNodeIDs: append([]string{}, a.allowedNodeIDs...),
		Disabled: a.disabled, TOTPEnabled: totp != totpSourceNone, Source: source, CreatedAt: a.createdAt,
	}
}

// Admins returns all accounts, those from the environment first.
func (s *MemoryStore) Admins() []AdminInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]AdminInfo, 0, len(s.admins))
	for _, a := range s.admins {
		out = append(out, s.adminInfo(a))
	}
	return out
}

// CreateAdmin adds a stored account with a unique name.
func (s *MemoryStore) CreateAdmin(in NewAdmin, actor Actor) (AdminInfo, error) {
	in.AllowedNodeIDs = sortedSet(in.AllowedNodeIDs)
	if !validName(in.Username, maxUsernameLength) {
		return AdminInfo{}, fmt.Errorf("%w: username must be 1-%d printable characters without surrounding spaces, < or >", errInvalidAdmin, maxUsernameLength)
	}
	if err := checkAdminScope(in.Role, in.AllowedNodeIDs); err != nil {
		return AdminInfo{}, err
	}
	hash, err := auth.HashPassword(in.Password) // slow, hence without the lock
	if err != nil {
		return AdminInfo{}, err
	}
	s.mu.Lock()
	defer s.unlock()
	if _, err := s.findAdmin(in.Username); err == nil {
		return AdminInfo{}, fmt.Errorf("admin %w", errConflict)
	}
	if len(s.admins) >= maxAdmins {
		return AdminInfo{}, fmt.Errorf("%w: there are already %d accounts", errInvalidAdmin, maxAdmins)
	}
	a := &admin{
		id: newUUID(), username: in.Username, passwordHash: hash, role: in.Role, allowedNodeIDs: in.AllowedNodeIDs, createdAt: s.now().UTC(),
	}
	s.forgetTOTP(a.username) // left behind by an account of the environment with this name
	s.admins = append(s.admins, a)
	s.record("admin.create", "admin", a.id, actor, map[string]any{
		"username": a.username, "role": string(a.role), "allowed_node_ids": a.allowedNodeIDs,
	})
	return s.adminInfo(a), nil
}

// storedAdmin returns the index of an account that the API may change. It requires s.mu to be held.
func (s *MemoryStore) storedAdmin(id string) (int, error) {
	i := slices.IndexFunc(s.admins, func(a *admin) bool { return a.id == id })
	switch {
	case i < 0:
		return -1, fmt.Errorf("admin %w", errNotFound)
	case s.admins[i].fromEnv:
		return -1, errEnvAdmin
	}
	return i, nil
}

// UpdateAdmin changes a stored account. Admins can change only the password of their own account
// here, so that no owner locks themselves out by mistake. The caller must end the sessions.
func (s *MemoryStore) UpdateAdmin(id string, change AdminChange, actor Actor) (AdminInfo, error) {
	hash := ""
	if change.Password != nil {
		var err error
		if hash, err = auth.HashPassword(*change.Password); err != nil { // slow, hence without the lock
			return AdminInfo{}, err
		}
	}
	s.mu.Lock()
	defer s.unlock()
	i, err := s.storedAdmin(id)
	if err != nil {
		return AdminInfo{}, err
	}
	a := s.admins[i]
	role, nodes, disabled := a.role, a.allowedNodeIDs, a.disabled
	if change.Role != nil {
		role = *change.Role
	}
	if change.AllowedNodeIDs != nil {
		nodes = sortedSet(*change.AllowedNodeIDs)
	}
	if change.Disabled != nil {
		disabled = *change.Disabled
	}
	if err := checkAdminScope(role, nodes); err != nil {
		return AdminInfo{}, err
	}
	if id == actor.AdminID && (role != a.role || disabled || !slices.Equal(nodes, a.allowedNodeIDs)) {
		return AdminInfo{}, errOwnAdmin
	}
	a.role, a.allowedNodeIDs, a.disabled = role, nodes, disabled
	if hash != "" {
		a.passwordHash = hash
	}
	s.record("admin.update", "admin", a.id, actor, map[string]any{
		"username": a.username, "role": string(role), "allowed_node_ids": nodes, "disabled": disabled, "password_changed": hash != "",
	})
	return s.adminInfo(a), nil
}

// nodeOwner returns the account of a node admin who may get another node. It requires s.mu to be held.
func (s *MemoryStore) nodeOwner(adminID string) (*admin, error) {
	i := slices.IndexFunc(s.admins, func(a *admin) bool { return a.id == adminID })
	switch {
	case i < 0:
		return nil, fmt.Errorf("admin %w", errNotFound)
	case s.admins[i].role != auth.RoleNodeAdmin || s.admins[i].disabled:
		return nil, fmt.Errorf("%w: only an active node_admin can get nodes of their own", errInvalidAdmin)
	case len(s.admins[i].allowedNodeIDs) >= maxAdminNodes:
		return nil, fmt.Errorf("%w: the account already has %d nodes", errInvalidAdmin, maxAdminNodes)
	}
	return s.admins[i], nil
}

// CheckNodeOwner reports whether GrantNode would succeed, to be asked before the node is created.
func (s *MemoryStore) CheckNodeOwner(adminID string) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, err := s.nodeOwner(adminID)
	return err
}

// GrantNode adds a node to those of a node admin. The caller must update the sessions.
func (s *MemoryStore) GrantNode(adminID, nodeID string, actor Actor) error {
	s.mu.Lock()
	defer s.unlock()
	a, err := s.nodeOwner(adminID)
	if err != nil {
		return err
	}
	a.allowedNodeIDs = sortedSet(append(slices.Clone(a.allowedNodeIDs), nodeID))
	s.record("admin.grant_node", "admin", a.id, actor, map[string]any{"username": a.username, "node_id": nodeID})
	return nil
}

// DeleteAdmin removes a stored account together with its second factor. The caller must end the
// sessions.
func (s *MemoryStore) DeleteAdmin(id string, actor Actor) error {
	if id == actor.AdminID {
		return errOwnAdmin
	}
	s.mu.Lock()
	defer s.unlock()
	i, err := s.storedAdmin(id)
	if err != nil {
		return err
	}
	username := s.admins[i].username
	s.admins = slices.Delete(s.admins, i, i+1)
	if _, err := s.findAdmin(username); err != nil { // else the environment has an account with this name
		s.forgetTOTP(username)
	}
	s.record("admin.delete", "admin", id, actor, map[string]any{"username": username})
	return nil
}

// forgetTOTP requires s.mu to be held for writing.
func (s *MemoryStore) forgetTOTP(username string) {
	delete(s.totpSecrets, username)
	delete(s.totpPending, username)
}

// restoreAdmins adds the stored accounts after those of the environment, which thus win if both
// have the same name. It requires s.mu to be held for writing.
func (s *MemoryStore) restoreAdmins(records []adminRecord) error {
	seen := make(map[string]bool, len(records))
	for _, r := range records {
		if r.ID == "" || r.Username == "" || seen["id:"+r.ID] || seen["name:"+r.Username] {
			return fmt.Errorf("admin %q has an empty or duplicate id or username", r.Username)
		}
		// The state file may have been edited by hand, so it has to follow the rules of the API.
		if err := checkAdminScope(r.Role, r.AllowedNodeIDs); err != nil {
			return fmt.Errorf("admin %q: %w", r.Username, err)
		}
		seen["id:"+r.ID], seen["name:"+r.Username] = true, true
		s.admins = append(s.admins, &admin{
			id: r.ID, username: r.Username, passwordHash: r.PasswordHash, role: r.Role, allowedNodeIDs: r.AllowedNodeIDs,
			disabled: r.Disabled, createdAt: r.CreatedAt,
		})
	}
	return nil
}

// adminRecords returns the accounts for the state file. It requires s.mu to be held.
func (s *MemoryStore) adminRecords() []adminRecord {
	var out []adminRecord
	for _, a := range s.admins {
		if !a.fromEnv {
			out = append(out, adminRecord{
				ID: a.id, Username: a.username, PasswordHash: a.passwordHash, Role: a.role,
				AllowedNodeIDs: append([]string{}, a.allowedNodeIDs...), Disabled: a.disabled, CreatedAt: a.createdAt,
			})
		}
	}
	return out
}

// adminByUsername returns a copy of the account. Its totpSecret is the one that a login needs,
// whether it comes from the panel or from the environment.
func (s *MemoryStore) adminByUsername(username string) (admin, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	a, err := s.findAdmin(username)
	if err != nil {
		return admin{}, false
	}
	account := *a
	account.totpSecret, _ = s.totpFor(a)
	return account, true
}

// sameLogin reports whether the account still has the properties on which a login was based.
func (s *MemoryStore) sameLogin(account admin) bool {
	now, ok := s.adminByUsername(account.username)
	return ok && now.id == account.id && now.passwordHash == account.passwordHash && now.role == account.role &&
		now.disabled == account.disabled && slices.Equal(now.allowedNodeIDs, account.allowedNodeIDs)
}

// consumeTOTPStep marks a time step as used and reports whether it was newer
// than all steps used before. Check and update share one lock, so of two
// simultaneous logins with the same intercepted code only one succeeds.
func (s *MemoryStore) consumeTOTPStep(adminID string, step int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.admins {
		if a.id == adminID {
			return a.consumeStep(step)
		}
	}
	return false
}

// consumeStep requires MemoryStore.mu to be held for writing.
func (a *admin) consumeStep(step int64) bool {
	if step <= a.lastTOTPStep {
		return false
	}
	a.lastTOTPStep = step
	return true
}

// recordAuth writes an audit entry for a login or logout of an admin account. It is stored
// a moment later, because failed logins need no account.
func (s *MemoryStore) recordAuth(action, adminID string, actor Actor) {
	s.mu.Lock()
	defer s.unlockDeferred()
	s.record(action, "admin", adminID, actor, nil)
}

// ----- Endpoints, all reserved for owners by the route table in NewHandler -----

func (s *server) listAdmins(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.Store.Admins())
}

// knownNodes checks a list of node IDs, or writes an error and returns false. A mistyped ID would
// otherwise silently give access to nothing.
func (s *server) knownNodes(w http.ResponseWriter, ids []string) bool {
	if s.Nodes == nil || len(ids) == 0 {
		return true
	}
	nodes := s.Nodes.Nodes()
	for _, id := range ids {
		if !slices.ContainsFunc(nodes, func(n nodecontrol.Node) bool { return n.ID == id }) {
			s.writeError(w, http.StatusBadRequest, "allowed_node_ids contains an unknown node")
			return false
		}
	}
	return true
}

func (s *server) createAdmin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username       string    `json:"username"`
		Password       string    `json:"password"`
		Role           auth.Role `json:"role"`
		AllowedNodeIDs []string  `json:"allowed_node_ids"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	req.AllowedNodeIDs = lowerAll(req.AllowedNodeIDs)
	if !s.knownNodes(w, req.AllowedNodeIDs) {
		return
	}
	created, err := s.Store.CreateAdmin(NewAdmin(req), s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, created)
}

func (s *server) updateAdmin(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Password       *string    `json:"password"`
		Role           *auth.Role `json:"role"`
		AllowedNodeIDs *[]string  `json:"allowed_node_ids"`
		Disabled       *bool      `json:"disabled"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	if req.Password != nil && *req.Password == "" {
		req.Password = nil // an empty field of a form, which means "keep"
	}
	if req.AllowedNodeIDs != nil {
		*req.AllowedNodeIDs = lowerAll(*req.AllowedNodeIDs)
		if !s.knownNodes(w, *req.AllowedNodeIDs) {
			return
		}
	}
	updated, err := s.Store.UpdateAdmin(id, AdminChange(req), s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	// Sessions carry role and nodes, and a new password should lock out whoever knew the old one.
	s.sessions.DeleteAdmin(id, s.cookies.Token(r))
	s.writeJSON(w, http.StatusOK, updated)
}

func (s *server) deleteAdmin(w http.ResponseWriter, r *http.Request) {
	s.deleteByID(w, r, func(id string, actor Actor) error {
		if err := s.Store.DeleteAdmin(id, actor); err != nil {
			return err
		}
		s.sessions.DeleteAdmin(id, "")
		return nil
	})
}

// ----- Admins who are limited to some nodes -----

// scope returns the session of the caller, which decides about nodes. Without authentication, as in
// tests, it is the zero value, which is not limited.
func scope(r *http.Request) auth.Session {
	session, _ := auth.SessionFromContext(r.Context())
	return session
}

// hostInScope reports whether an admin may see and manage a host. Every node behind it must be
// allowed: a relay on the own node that leads to a foreign one would be a change of both.
func hostInScope(session auth.Session, h Host) bool {
	if !session.Scoped() {
		return true
	}
	known := false
	for _, id := range []string{h.Inbound.NodeID, h.RelayNodeID} {
		if id == "" {
			continue
		}
		if !session.AllowsNode(id) {
			return false
		}
		known = true
	}
	return known // a host without any node belongs to nobody in particular
}

func (s *server) denyScope(w http.ResponseWriter) {
	s.writeError(w, http.StatusForbidden, "your account is limited to its own nodes")
}

// nodeRoute protects a route with a node ID in the path.
func (s *server) nodeRoute(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !scope(r).AllowsNode(strings.ToLower(r.PathValue("id"))) {
			s.denyScope(w)
			return
		}
		next(w, r)
	}
}

// hostRoute protects a route with a host ID in the path. Unknown hosts are left to next, which
// answers 404.
func (s *server) hostRoute(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h, err := s.Store.Host(strings.ToLower(r.PathValue("id"))); err == nil && !hostInScope(scope(r), h) {
			s.denyScope(w)
			return
		}
		next(w, r)
	}
}

// scopedNodes returns the nodes that the admin may see, without the names of other nodes that
// probed them.
func scopedNodes(session auth.Session, nodes []nodecontrol.Node) []nodecontrol.Node {
	if !session.Scoped() {
		return nodes
	}
	out := []nodecontrol.Node{} // never null in JSON
	for _, n := range nodes {
		if session.AllowsNode(n.ID) {
			probes := []nodecontrol.PeerProbe{}
			for _, p := range n.PeerProbes {
				if session.AllowsNode(p.PeerID) {
					probes = append(probes, p)
				}
			}
			n.PeerProbes = probes
			out = append(out, n)
		}
	}
	return out
}
