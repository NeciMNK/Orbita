package nodecontrol

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/NeciMNK/orbita/internal/access"
	"github.com/NeciMNK/orbita/internal/cluster"
	"github.com/NeciMNK/orbita/internal/edgeproxy"
	"github.com/NeciMNK/orbita/internal/pki"
	"github.com/NeciMNK/orbita/internal/protocol"
	"github.com/NeciMNK/orbita/internal/shaper"
)

// Errors returned by Hub, to be tested with errors.Is.
var (
	// ErrInvalid means that the input is malformed; the message says how.
	ErrInvalid = errors.New("invalid request")
	// ErrNotFound means that the node does not exist.
	ErrNotFound = errors.New("node not found")
	// ErrNameTaken means that another node already has the name.
	ErrNameTaken = errors.New("a node with this name already exists")
	// ErrTokenRejected covers unknown, used and expired tokens alike, so that the
	// answer does not reveal whether a guessed token ever existed.
	ErrTokenRejected = errors.New("join token is invalid, expired or already used")
	// ErrTooManyTokens means that the limit of open join tokens is reached.
	ErrTooManyTokens = errors.New("too many open join tokens")
	// ErrNoEndpoints means that nodes could not reach this master after joining.
	ErrNoEndpoints = errors.New("MASTER_ENDPOINTS is not configured on this panel")
	// ErrIdentityRejected means that a verified certificate may not be used, for
	// example because the node has joined again since.
	ErrIdentityRejected = errors.New("node certificate is not accepted")
)

const (
	// DefaultTokenTTL applies when a token is requested without a lifetime.
	DefaultTokenTTL = time.Hour
	// MaxTokenTTL limits how long a leaked install command stays dangerous.
	MaxTokenTTL = 24 * time.Hour

	maxOpenTokens    = 1000
	maxNameLength    = 64
	maxErrorLength   = 500
	maxVersionLength = 64
	maxUserLength    = 256
	maxEgressAlertGB = 1_000_000
	maxBootsPerNode  = 16
	// maxConfigVersion is the largest integer that JavaScript represents exactly.
	maxConfigVersion = 1<<53 - 1
)

// TrafficSink receives the traffic of accepted reports, each exactly once. The
// hub calls it with its lock held, so it must be fast and must not call the hub.
type TrafficSink func(users []UserTraffic)

// HubOptions configures a Hub.
type HubOptions struct {
	CA      *pki.CA            // required
	Drivers *protocol.Registry // required; renders inbounds
	// MasterEndpoints are the host:port addresses of the node listeners of all
	// masters, in failover order. Without any, no join tokens are issued.
	MasterEndpoints []string
	MasterName      string
	// MasterID is the ID of this master in the cluster. If empty, a random one is used.
	MasterID string
	Version  string
	Traffic  TrafficSink // optional
	// DownHold is how long a node may miss its heartbeats, beyond the usual tolerance, before
	// it counts as offline. 0 selects DefaultDownHold, a negative value turns the wait off.
	DownHold time.Duration
	// Ports returns the TCP ports on which clients reach a node, for probes by its peers. Like
	// Traffic, it is called with the lock of the hub held. Optional.
	Ports func(nodeID string) []int
	// Changed is called after every change that should survive a restart, with the lock of
	// the hub held. Like Traffic, it must be fast and must not call the hub. Optional.
	Changed func()
}

// nodeState is the hub's record of one node, guarded by Hub.mu.
//
// State transitions: registered -> enrolled (Enroll) -> online/degraded
// (heartbeats) -> offline (no heartbeat for offlineAfter) and back. The status
// itself is derived when read, so no background job is needed.
type nodeState struct {
	id        string
	spec      NodeSpec
	createdAt time.Time

	// certIssued is the NotBefore time of the newest certificate; zero until the
	// node is enrolled. Older certificates are refused, so joining again revokes
	// the certificate of a lost or reinstalled server.
	certIssued time.Time

	version int64            // desired config version
	config  json.RawMessage  // desired config; nil if this master has none
	edge    *edgeproxy.Files // Nginx files that belong to config; may be nil
	// inbounds and overlay are the two sources of config. They are kept because each is
	// set on its own, while the config is always rendered from both.
	inbounds []NodeInbound
	overlay  Overlay
	limits   []shaper.UserLimit // part of the desired state; replaced as a whole
	// restored is set until the first SetOverlay after Restore. The config may still contain
	// an overlay that is not in the field above.
	restored bool

	lastSeen  time.Time // zero means never
	heartbeat HeartbeatReport

	boots            []bootState // oldest first
	uplink, downlink int64

	remoteIP string // of the latest connection
	// declared is the reachability that TakeTransitions has reported last.
	declared declaredState
	// probes holds the requests to peers to reach this node, by the ID of the peer.
	probes      map[string]*peerRequest
	probeUntil  time.Time // end of a check requested by an admin
	speedWanted bool      // ask the agent for a speed test with the next answer
}

// bootState is the traffic watermark of one agent start.
type bootState struct {
	id      string
	lastSeq int64
}

// pendingToken is an open join token. Exactly one of nodeID and spec is used.
type pendingToken struct {
	expiresAt time.Time
	nodeID    string   // enroll this existing node again, or
	spec      NodeSpec // create a new one
}

// Hub is the master-side registry of nodes. It is safe for concurrent use. It keeps its
// state in memory; the caller stores it with Export and Restore. Without that, nodes
// reappear after a restart as soon as they report in, but their configs must be set again.
// Open join tokens always become invalid.
type Hub struct {
	opts     HubOptions
	masterID string
	caPEM    string
	load     LoadSampler
	now      func() time.Time

	// mu guards everything below. It is held only for in-memory work and one
	// signature, never for network or disk access.
	mu    sync.Mutex
	nodes map[string]*nodeState
	// tokens is keyed by SHA-256, so a memory dump reveals no usable token. The
	// tokens have 256 random bits, which makes a slow hash unnecessary.
	tokens map[[sha256.Size]byte]pendingToken
	// startedAt is the time of Restore. Agents need a moment to find a restarted master.
	startedAt time.Time
	speed     []NodeSpeed // not yet fetched by TakeSpeedSamples, oldest first
}

// NewHub returns a hub without nodes.
func NewHub(opts HubOptions) (*Hub, error) {
	if opts.CA == nil || opts.Drivers == nil {
		return nil, errors.New("nodecontrol: CA and Drivers are required")
	}
	if opts.DownHold == 0 {
		opts.DownHold = DefaultDownHold
	}
	masterID := opts.MasterID
	if masterID == "" {
		masterID = newUUID()
	}
	return &Hub{
		opts:     opts,
		masterID: masterID,
		caPEM:    string(opts.CA.CertPEM()),
		now:      time.Now,
		nodes:    make(map[string]*nodeState),
		tokens:   make(map[[sha256.Size]byte]pendingToken),
	}, nil
}

var countryPattern = regexp.MustCompile(`^[A-Z]{2}$`)

// normalize validates the spec and fills in defaults.
func (s NodeSpec) normalize() (NodeSpec, error) {
	s.CountryCode, s.Domain = strings.ToUpper(s.CountryCode), strings.ToLower(s.Domain)
	if s.Role == "" {
		s.Role = RoleDirect
	}
	address, addressOK := protocol.NormalizeAddress(s.Address)
	switch {
	case s.Name == "" || !utf8.ValidString(s.Name) || utf8.RuneCountInString(s.Name) > maxNameLength ||
		strings.TrimSpace(s.Name) != s.Name ||
		strings.ContainsFunc(s.Name, func(r rune) bool { return !unicode.IsPrint(r) }):
		return s, fmt.Errorf("%w: name must be 1-%d printable characters without surrounding spaces", ErrInvalid, maxNameLength)
	case s.CountryCode != "" && !countryPattern.MatchString(s.CountryCode):
		return s, fmt.Errorf("%w: country_code must be a two-letter code", ErrInvalid)
	case s.Role != RoleDirect && s.Role != RoleWLRelay && s.Role != RoleGaming:
		return s, fmt.Errorf("%w: role must be direct, wl_relay or gaming", ErrInvalid)
	case s.Address != "" && !addressOK:
		return s, fmt.Errorf("%w: address must be a host name or an IP address", ErrInvalid)
	case s.Domain != "" && !protocol.IsFQDN(s.Domain):
		return s, fmt.Errorf("%w: domain must be a fully qualified domain name", ErrInvalid)
	case s.DailyEgressAlertGB < 0 || s.DailyEgressAlertGB > maxEgressAlertGB:
		return s, fmt.Errorf("%w: daily_egress_alert_gb must be between 0 and %d", ErrInvalid, maxEgressAlertGB)
	}
	policy, err := s.AccessPolicy.Normalize()
	if err != nil {
		return s, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	s.AccessPolicy, s.Address = policy, address
	return s, nil
}

// nameTaken requires h.mu to be held.
func (h *Hub) nameTaken(name string) bool {
	for _, n := range h.nodes {
		if n.spec.Name == name {
			return true
		}
	}
	return false
}

// addNode requires h.mu to be held.
func (h *Hub) addNode(id string, spec NodeSpec) *nodeState {
	n := &nodeState{id: id, spec: spec, createdAt: h.now().UTC()}
	h.nodes[id] = n
	return n
}

// setConfig stores config and the Nginx files under a new version if one of them differs
// from the current one. It requires h.mu to be held.
func (n *nodeState) setConfig(config json.RawMessage, edge *edgeproxy.Files) {
	sameEdge := n.edge == edge || n.edge != nil && edge != nil && *n.edge == *edge
	if n.config != nil && bytes.Equal(n.config, config) && sameEdge {
		return
	}
	n.version++
	n.config, n.edge = config, edge
}

// CheckNode returns the normalized spec, or the error with which RegisterNode would refuse it. It
// lets a caller prepare something outside of the panel, such as DNS records, only for valid nodes.
func (h *Hub) CheckNode(spec NodeSpec) (NodeSpec, error) {
	spec, err := spec.normalize()
	if err != nil {
		return NodeSpec{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.nameTaken(spec.Name) {
		return NodeSpec{}, ErrNameTaken
	}
	return spec, nil
}

// HostNames returns the domains and addresses of all nodes and of those that open join tokens will
// create. It may contain IP addresses, duplicates and empty strings.
func (h *Hub) HostNames() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	names := make([]string, 0, 2*(len(h.nodes)+len(h.tokens)))
	for _, n := range h.nodes {
		names = append(names, n.spec.Domain, n.spec.Address)
	}
	now := h.now()
	for _, t := range h.tokens {
		if now.Before(t.expiresAt) { // the spec is empty if the token is for an existing node
			names = append(names, t.spec.Domain, t.spec.Address)
		}
	}
	return names
}

// RegisterNode adds a node before its server exists. It stays offline until it
// joins with a token created for its ID.
func (h *Hub) RegisterNode(spec NodeSpec) (Node, error) {
	spec, err := spec.normalize()
	if err != nil {
		return Node{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.nameTaken(spec.Name) {
		return Node{}, ErrNameTaken
	}
	n := h.addNode(newUUID(), spec)
	h.changed()
	return h.view(n), nil
}

// SetAccessPolicy replaces the access policy of a node. Whether the users and squads in it exist
// is checked by the caller.
func (h *Hub) SetAccessPolicy(nodeID string, policy access.Policy) (Node, error) {
	policy, err := policy.Normalize()
	if err != nil {
		return Node{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	n := h.nodes[nodeID]
	if n == nil {
		return Node{}, ErrNotFound
	}
	n.spec.AccessPolicy = policy
	h.changed()
	return h.view(n), nil
}

// CreateJoinToken issues a single-use token. With a nodeID it enrolls that
// existing node, for example after a reinstallation, and spec is ignored.
// Otherwise joining creates a new node from spec. A ttl of 0 selects
// DefaultTokenTTL.
func (h *Hub) CreateJoinToken(nodeID string, spec NodeSpec, ttl time.Duration) (JoinToken, error) {
	if len(h.opts.MasterEndpoints) == 0 {
		return JoinToken{}, ErrNoEndpoints
	}
	if ttl == 0 {
		ttl = DefaultTokenTTL
	}
	if ttl < time.Minute || ttl > MaxTokenTTL {
		return JoinToken{}, fmt.Errorf("%w: token lifetime must be between 1 minute and %v", ErrInvalid, MaxTokenTTL)
	}
	if nodeID == "" {
		var err error
		if spec, err = spec.normalize(); err != nil {
			return JoinToken{}, err
		}
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if nodeID != "" {
		if h.nodes[nodeID] == nil {
			return JoinToken{}, ErrNotFound
		}
	} else if h.nameTaken(spec.Name) {
		return JoinToken{}, ErrNameTaken
	}
	now := h.now()
	// Tokens are created rarely, so removing expired ones here bounds memory
	// without a background goroutine.
	for key, t := range h.tokens {
		if !now.Before(t.expiresAt) {
			delete(h.tokens, key)
		}
	}
	if len(h.tokens) >= maxOpenTokens {
		return JoinToken{}, ErrTooManyTokens
	}

	var secret [32]byte
	_, _ = rand.Read(secret[:]) // never fails since Go 1.24
	token := base64.RawURLEncoding.EncodeToString(secret[:])
	expiresAt := now.Add(ttl).UTC()
	h.tokens[sha256.Sum256([]byte(token))] = pendingToken{expiresAt: expiresAt, nodeID: nodeID, spec: spec}
	return JoinToken{Token: token, ExpiresAt: expiresAt}, nil
}

// Enroll exchanges a join token for a node certificate. The token is consumed
// only if enrollment succeeds, so a rejected request can be corrected and sent
// again. Check and consumption share one lock: of two simultaneous requests with
// the same token only one succeeds.
func (h *Hub) Enroll(req JoinRequest) (JoinResponse, error) {
	pub, err := pki.ParsePublicKey([]byte(req.PublicKeyPEM))
	if err != nil {
		return JoinResponse{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	key := sha256.Sum256([]byte(req.Token))

	h.mu.Lock()
	defer h.mu.Unlock()
	token, ok := h.tokens[key]
	if !ok || !h.now().Before(token.expiresAt) {
		return JoinResponse{}, ErrTokenRejected
	}
	id, spec := token.nodeID, token.spec
	if id != "" {
		spec = h.nodes[id].spec // nodes are never removed
	} else {
		// The name may have been taken since the token was created.
		if h.nameTaken(spec.Name) {
			return JoinResponse{}, ErrNameTaken
		}
		id = newUUID()
	}
	cert, err := h.opts.CA.SignNode(pki.NodeIdentity{
		ID: id, Name: spec.Name, CountryCode: spec.CountryCode, Role: string(spec.Role),
	}, pub)
	if err != nil {
		return JoinResponse{}, err
	}
	n := h.nodes[id]
	if n == nil {
		n = h.addNode(id, spec)
	}
	if n.config == nil {
		// Start with a config without inbounds, so that the whole path down to a
		// running Xray is proven before the first inbound is assigned.
		config, err := renderXrayConfig(h.opts.Drivers, n.inbounds, n.overlay)
		if err != nil {
			return JoinResponse{}, err
		}
		n.setConfig(config, n.overlay.edgeFiles())
	}
	delete(h.tokens, key)
	n.certIssued = cert.NotBefore
	n.heartbeat.AgentVersion = truncate(req.AgentVersion, maxVersionLength)
	n.setRemoteIP(req.RemoteIP)
	h.changed()
	return JoinResponse{
		NodeID:          id,
		NodeName:        spec.Name,
		CertificatePEM:  string(pki.EncodeCertificate(cert)),
		CAPEM:           h.caPEM,
		MasterEndpoints: slices.Clone(h.opts.MasterEndpoints),
	}, nil
}

// HasConfig reports whether this master has a desired config for the node. It has none for a
// node that never joined, and for an adopted one, whose inbounds it does not know.
func (h *Hub) HasConfig(nodeID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := h.nodes[nodeID]
	return n != nil && n.config != nil
}

// RunsOnXray reports whether inbounds of the protocol can be passed to SetInbounds. The others
// need a process of their own next to Xray.
func (h *Hub) RunsOnXray(protocolID string) bool {
	driver, ok := h.opts.Drivers.Get(protocolID)
	return ok && driver.RuntimeKind() == protocol.RuntimeXrayNative
}

// CheckInbound returns the error with which SetInbounds would refuse the inbound on its own.
func (h *Hub) CheckInbound(in NodeInbound) error {
	_, err := renderXrayConfig(h.opts.Drivers, []NodeInbound{in}, Overlay{})
	return err
}

// SetInbounds computes the desired Xray config of a node. The version changes
// only if the rendered config does. It is cheap if nothing changed, so it may be called
// periodically.
func (h *Hub) SetInbounds(nodeID string, inbounds []NodeInbound) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := h.nodes[nodeID]
	if n == nil {
		return ErrNotFound
	}
	// Without a config, even equal inbounds have to be rendered for the first time.
	if n.config != nil && reflect.DeepEqual(n.inbounds, inbounds) {
		return nil
	}
	// Rendered under the lock, because the overlay could change in between.
	config, err := renderXrayConfig(h.opts.Drivers, inbounds, n.overlay)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	n.inbounds = slices.Clone(inbounds)
	n.setConfig(config, n.overlay.edgeFiles())
	h.changed()
	return nil
}

// SetUserLimits replaces the speed limits of the users on a node, which must be sorted by user ID.
// It is cheap if nothing changed, so it may be called periodically. A node without a config here
// gets the limits together with its first one.
func (h *Hub) SetUserLimits(nodeID string, limits []shaper.UserLimit) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := h.nodes[nodeID]
	if n == nil {
		return ErrNotFound
	}
	if slices.Equal(n.limits, limits) {
		return nil
	}
	n.limits = slices.Clone(limits)
	if n.config != nil {
		n.version++
	}
	h.changed()
	return nil
}

// SetOverlay replaces the server-side routing of a node. It is cheap if nothing
// changed, so it may be called periodically.
//
// A node without a config here gets the overlay together with its first one: when it
// enrolls, or for an adopted node with the next SetInbounds. Rendering a config for an
// adopted node now would replace the inbounds it runs, which this master does not know.
func (h *Hub) SetOverlay(nodeID string, overlay Overlay) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := h.nodes[nodeID]
	if n == nil {
		return ErrNotFound
	}
	// The shortcut is wrong for a restored node: an empty overlay would equal the unset
	// field, while the restored config still contains the routing from before the restart.
	if !n.restored && reflect.DeepEqual(n.overlay, overlay) {
		return nil
	}
	// Render even if the result is not used yet, so that an invalid overlay is never
	// stored and cannot make a later Enroll fail.
	config, err := renderXrayConfig(h.opts.Drivers, n.inbounds, overlay)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	n.overlay, n.restored = overlay, false
	if n.config != nil {
		n.setConfig(config, overlay.edgeFiles())
	}
	h.changed()
	return nil
}

// authenticate returns the node that a verified client certificate belongs to.
// It requires h.mu to be held.
func (h *Hub) authenticate(cert *x509.Certificate) (*nodeState, error) {
	identity, err := pki.IdentityFromCertificate(cert)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrIdentityRejected, err)
	}
	n := h.nodes[identity.ID]
	if n == nil {
		// Either this master has lost its state or the node joined through another one.
		// The CA signature vouches for the identity, so take the node over. It has
		// no config here and therefore keeps the one it runs.
		spec, err := NodeSpec{
			Name: identity.Name, CountryCode: identity.CountryCode, Role: NodeRole(identity.Role),
		}.normalize()
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrIdentityRejected, err)
		}
		if h.nameTaken(spec.Name) {
			// Names must be unique, so append a part of the ID. Shorten the name first
			// to stay below maxNameLength.
			runes := []rune(spec.Name)
			spec.Name = string(runes[:min(len(runes), 50)]) + "-" + identity.ID[:min(len(identity.ID), 8)]
		}
		n = h.addNode(identity.ID, spec)
		h.changed()
	}
	if cert.NotBefore.Before(n.certIssued) {
		return nil, fmt.Errorf("%w: a newer certificate was issued", ErrIdentityRejected)
	}
	if !cert.NotBefore.Equal(n.certIssued) {
		n.certIssued = cert.NotBefore
		h.changed()
	}
	return n, nil
}

// Sync stores a heartbeat and returns the desired state. cert must have been
// verified against the cluster CA.
func (h *Hub) Sync(cert *x509.Certificate, report HeartbeatReport) (DesiredState, error) {
	if report.AppliedConfigVersion < 0 || report.AppliedConfigVersion >= maxConfigVersion {
		return DesiredState{}, fmt.Errorf("%w: applied_config_version is out of range", ErrInvalid)
	}
	// Sanitize what ends up in the UI: a compromised node must not be able to
	// disturb the display of the others.
	report.CPUPercent = clamp(report.CPUPercent, 100)
	report.RAMPercent = clamp(report.RAMPercent, 100)
	report.LoadScore = clamp(report.LoadScore, 1)
	report.OnlineUsers = max(report.OnlineUsers, 0)
	report.AgentVersion = truncate(report.AgentVersion, maxVersionLength)
	report.ConfigError = truncate(report.ConfigError, maxErrorLength)
	if report.EdgeProxyPort < 1024 || report.EdgeProxyPort > 65535 {
		report.EdgeProxyPort = 0 // the port ends up in the configuration of the node
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	n, err := h.authenticate(cert)
	if err != nil {
		return DesiredState{}, err
	}
	h.takeProbeResults(n, report.ProbeResults)
	h.takeSpeed(n, report.SpeedTest)
	if n.setRemoteIP(report.RemoteIP) {
		h.changed()
	}
	report.ProbeResults, report.SpeedTest, report.RemoteIP = nil, nil, "" // no part of the status
	n.lastSeen, n.heartbeat = h.now().UTC(), report

	if applied := report.AppliedConfigVersion; applied > n.version {
		// This master counts from a lower version than the one that configured the
		// node before. Continue above it, because versions must never go back.
		n.version = applied
		if n.config != nil {
			n.version++
		}
		h.changed()
	}
	state := DesiredState{ConfigVersion: n.version, Probes: h.probesFor(n), SpeedTest: n.speedWanted}
	n.speedWanted = false
	if report.AppliedConfigVersion != n.version {
		state.XrayConfig, state.EdgeProxy, state.UserLimits = n.config, n.edge, n.limits
	}
	return state, nil
}

// RecordTraffic accounts for a report unless it was already counted. cert must
// have been verified against the cluster CA.
//
// An agent sends report n+1 only after report n was acknowledged. A sequence
// number at or below the highest one seen is therefore always a repetition, and
// one number per boot suffices instead of a growing set.
func (h *Hub) RecordTraffic(cert *x509.Certificate, report TrafficReport) (TrafficAck, error) {
	if report.BootID == "" || len(report.BootID) > maxVersionLength || report.ReportSeq < 1 {
		return TrafficAck{}, fmt.Errorf("%w: boot_id and a positive report_seq are required", ErrInvalid)
	}
	if len(report.Users) > maxUsersPerReport {
		return TrafficAck{}, fmt.Errorf("%w: more than %d users in one report", ErrInvalid, maxUsersPerReport)
	}
	for _, u := range report.Users {
		// A negative delta would let a node erase traffic.
		if u.User == "" || len(u.User) > maxUserLength || u.UplinkBytes < 0 || u.DownlinkBytes < 0 {
			return TrafficAck{}, fmt.Errorf("%w: invalid user entry", ErrInvalid)
		}
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	n, err := h.authenticate(cert)
	if err != nil {
		return TrafficAck{}, err
	}
	// Without this check a node could report, and so block, in another's name.
	if report.NodeID != n.id {
		return TrafficAck{}, fmt.Errorf("%w: node_id does not match the certificate", ErrIdentityRejected)
	}

	i := slices.IndexFunc(n.boots, func(b bootState) bool { return b.id == report.BootID })
	if i < 0 {
		// An agent never returns to an earlier boot ID, so old ones can go.
		if len(n.boots) >= maxBootsPerNode {
			n.boots = slices.Delete(n.boots, 0, 1)
		}
		n.boots = append(n.boots, bootState{id: report.BootID})
		i = len(n.boots) - 1
	}
	if report.ReportSeq <= n.boots[i].lastSeq {
		return TrafficAck{Duplicate: true}, nil
	}
	// Marking and counting happen under the same lock, so neither exists alone.
	n.boots[i].lastSeq = report.ReportSeq
	for _, u := range report.Users {
		n.uplink = AddBytes(n.uplink, u.UplinkBytes)
		n.downlink = AddBytes(n.downlink, u.DownlinkBytes)
	}
	if h.opts.Traffic != nil && len(report.Users) > 0 {
		h.opts.Traffic(report.Users)
	}
	h.changed()
	return TrafficAck{}, nil
}

// AddBytes adds two non-negative byte counts and stops at the maximum. A node
// could otherwise turn a counter negative by reporting huge values.
func AddBytes(a, b int64) int64 {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// view returns a copy for admins. It requires h.mu to be held.
func (h *Hub) view(n *nodeState) Node {
	out := Node{
		ID: n.id, NodeSpec: n.spec, Status: StatusOffline, Enrolled: !n.certIssued.IsZero(),
		CPUPercent: n.heartbeat.CPUPercent, RAMPercent: n.heartbeat.RAMPercent,
		LoadScore: n.heartbeat.LoadScore, OnlineUsers: n.heartbeat.OnlineUsers,
		DesiredConfigVersion: n.version, AppliedConfigVersion: n.heartbeat.AppliedConfigVersion,
		ConfigError: n.heartbeat.ConfigError, AgentVersion: n.heartbeat.AgentVersion,
		UplinkBytes: n.uplink, DownlinkBytes: n.downlink, CreatedAt: n.createdAt,
		RemoteIP: n.remoteIP, PeerProbes: h.peerProbes(n),
		EdgeProxyPort: n.heartbeat.EdgeProxyPort, EdgeProxyActive: n.heartbeat.EdgeProxyActive,
	}
	if n.lastSeen.IsZero() {
		return out
	}
	lastSeen := n.lastSeen
	out.LastSeenAt = &lastSeen
	reach, since := h.reachability(n)
	if reach != reachable {
		out.UnreachableSince = &since
	}
	if reach == isolated || reach == dead {
		// The last values say nothing about the present.
		out.CPUPercent, out.RAMPercent, out.LoadScore, out.OnlineUsers = 0, 0, 0, 0
	}
	switch {
	case reach == dead: // offline
	case reach == isolated:
		out.Status = StatusDegraded
	case !n.heartbeat.XrayRunning || n.heartbeat.ConfigError != "":
		out.Status = StatusDegraded
	default:
		out.Status = StatusOnline
	}
	return out
}

// Nodes returns all nodes sorted by name.
func (h *Hub) Nodes() []Node {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]Node, 0, len(h.nodes)) // never null in JSON
	for _, n := range h.nodes {
		out = append(out, h.view(n))
	}
	slices.SortFunc(out, func(a, b Node) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// Topology returns the cluster as seen by this master. Other masters are not
// listed, because masters do not exchange their state yet.
func (h *Hub) Topology() TopologySnapshot {
	load := h.load.Sample() // reads files, so not under h.mu
	nodes := h.Nodes()
	links := make([]TopologyLink, 0, len(nodes))
	for _, n := range nodes {
		links = append(links, TopologyLink{Source: h.masterID, Target: n.ID, Status: n.Status})
	}
	return TopologySnapshot{
		GeneratedAt: h.now().UTC(),
		Masters: []TopologyMaster{{
			ID: h.masterID, Name: h.opts.MasterName, Status: string(StatusOnline), Version: h.opts.Version,
			CPUPercent: load.CPUPercent, RAMPercent: load.RAMPercent,
		}},
		Nodes: nodes,
		Links: links,
		// Empty instead of nil, so that they are never null in JSON.
		CascadeLinks: []TopologyRoute{}, RelayLinks: []TopologyRoute{},
		AIExits: []TopologyAIExit{}, WarpNodes: []TopologyWarp{},
		HomeNetworks: []TopologyHomeNetwork{}, ClusterMasters: []cluster.MasterNode{},
	}
}

// MasterID returns the ID of this master in the topology. Unless HubOptions sets it, it is
// random and changes with every start.
func (h *Hub) MasterID() string { return h.masterID }

// truncate shortens s to at most limit bytes of valid UTF-8.
func truncate(s string, limit int) string {
	if len(s) > limit {
		s = s[:limit]
	}
	return strings.ToValidUTF8(s, "")
}

// newUUID returns a random (version 4) UUID.
func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails since Go 1.24
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
