package nodecontrol

// This file exports and restores the registry of nodes, so that internal/api can keep it in
// the state file, and describes single nodes for a restore bundle.
//
// Open join tokens are not exported: they are credentials with a short life, and a new one
// is quickly created. Neither is the overlay, which internal/api computes again.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/NeciMNK/orbita/internal/edgeproxy"
	"github.com/NeciMNK/orbita/internal/protocol"
	"github.com/NeciMNK/orbita/internal/shaper"
)

// NodeRecord is the stored form of a node. It contains credentials (see Config and
// Inbounds) and must only be written to files with mode 0600.
type NodeRecord struct {
	ID        string    `json:"id"`
	Spec      NodeSpec  `json:"spec"`
	CreatedAt time.Time `json:"created_at"`
	// CertIssuedAt keeps older certificates of the node revoked after a restart.
	CertIssuedAt  time.Time        `json:"cert_issued_at,omitzero"` // zero means not enrolled
	ConfigVersion int64            `json:"config_version"`
	Config        json.RawMessage  `json:"config,omitempty"`     // desired Xray config
	EdgeProxy     *edgeproxy.Files `json:"edge_proxy,omitempty"` // belongs to Config
	Inbounds      []InboundRecord  `json:"inbounds,omitempty"`
	// UserLimits belong to ConfigVersion, like Config.
	UserLimits    []shaper.UserLimit `json:"user_limits,omitempty"`
	LastSeenAt    time.Time          `json:"last_seen_at,omitzero"`
	Heartbeat     HeartbeatReport    `json:"heartbeat"`
	Boots         []BootRecord       `json:"boots,omitempty"` // oldest first
	UplinkBytes   int64              `json:"uplink_bytes"`
	DownlinkBytes int64              `json:"downlink_bytes"`
	RemoteIP      string             `json:"remote_ip,omitempty"`
	// Down tells that the outage of the node was announced. Without it, a restart of the
	// panel during the outage would announce it again.
	Down bool `json:"down,omitempty"`
}

// InboundRecord is the stored form of a NodeInbound.
type InboundRecord struct {
	Inbound protocol.Inbound `json:"inbound"`
	Users   []UserRecord     `json:"users"`
}

// UserRecord is the stored form of a protocol.UserCredential. The conversions between both
// compile only as long as they have the same fields, so none can be forgotten.
type UserRecord struct {
	Email    string `json:"email"`
	UUID     string `json:"uuid"`
	Password string `json:"password"`
}

// BootRecord is the traffic watermark of one agent start. Without it, a report that is
// repeated across a restart of the panel would be counted twice.
type BootRecord struct {
	ID      string `json:"id"`
	LastSeq int64  `json:"last_seq"`
}

// Export calls visit with the records of all nodes, sorted by ID. The hub stays locked
// meanwhile, so that visit can read the traffic of the users in the same state as the
// watermarks of the nodes. visit must be fast and must not call the hub.
func (h *Hub) Export(visit func(nodes []NodeRecord)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]NodeRecord, 0, len(h.nodes)) // never null in JSON
	for _, n := range h.nodes {
		r := NodeRecord{
			ID: n.id, Spec: n.spec, CreatedAt: n.createdAt, CertIssuedAt: n.certIssued,
			ConfigVersion: n.version, Config: n.config, EdgeProxy: n.edge, // replaced on changes, never modified
			LastSeenAt: n.lastSeen, Heartbeat: n.heartbeat, UplinkBytes: n.uplink, DownlinkBytes: n.downlink,
			RemoteIP: n.remoteIP, Down: n.declared == declaredDown, UserLimits: n.limits,
		}
		for _, in := range n.inbounds {
			users := make([]UserRecord, 0, len(in.Users))
			for _, u := range in.Users {
				users = append(users, UserRecord(u))
			}
			r.Inbounds = append(r.Inbounds, InboundRecord{Inbound: in.Inbound, Users: users})
		}
		for _, b := range n.boots {
			r.Boots = append(r.Boots, BootRecord{ID: b.id, LastSeq: b.lastSeq})
		}
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b NodeRecord) int { return strings.Compare(a.ID, b.ID) })
	visit(out)
}

// Restore fills a hub without nodes with exported ones. After an error the hub must not be
// used. Call it before agents can connect: an agent would otherwise be adopted as unknown.
func (h *Hub) Restore(nodes []NodeRecord) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.nodes) > 0 {
		return errors.New("the hub already has nodes")
	}
	h.startedAt = h.now()
	for _, r := range nodes {
		spec, err := r.Spec.normalize()
		switch {
		case err != nil:
			return fmt.Errorf("node %s: %w", r.ID, err)
		case r.ID == "" || h.nodes[r.ID] != nil:
			return fmt.Errorf("node ID %q is empty or not unique", r.ID)
		case h.nameTaken(spec.Name):
			return fmt.Errorf("node %s: %w", r.ID, ErrNameTaken)
		case r.ConfigVersion < 0 || r.ConfigVersion >= maxConfigVersion:
			return fmt.Errorf("node %s: config_version is out of range", r.ID)
		}
		n := &nodeState{
			id: r.ID, spec: spec, createdAt: r.CreatedAt, certIssued: r.CertIssuedAt, version: r.ConfigVersion,
			lastSeen: r.LastSeenAt, heartbeat: r.Heartbeat, uplink: r.UplinkBytes, downlink: r.DownlinkBytes,
			restored: true, remoteIP: r.RemoteIP, limits: r.UserLimits,
		}
		if r.Down {
			n.declared = declaredDown
		}
		if len(r.Config) > 0 {
			// Configs are compared as bytes. Without this, a file that somebody formatted
			// would look like a change and restart Xray on every node.
			var compact bytes.Buffer
			if err := json.Compact(&compact, r.Config); err != nil {
				return fmt.Errorf("node %s: config: %w", r.ID, err)
			}
			n.config, n.edge = compact.Bytes(), r.EdgeProxy
		}
		for _, in := range r.Inbounds {
			users := make([]protocol.UserCredential, 0, len(in.Users))
			for _, u := range in.Users {
				users = append(users, protocol.UserCredential(u))
			}
			n.inbounds = append(n.inbounds, NodeInbound{Inbound: in.Inbound, Users: users})
		}
		for _, b := range r.Boots {
			n.boots = append(n.boots, bootState{id: b.ID, lastSeq: b.LastSeq})
		}
		h.nodes[r.ID] = n
	}
	return nil
}

// changed reports a change that is worth storing. It requires h.mu to be held. Heartbeats
// alone do not count, or the state would be written every few seconds.
func (h *Hub) changed() {
	if h.opts.Changed != nil {
		h.opts.Changed()
	}
}

// NodeDescription is what an owner needs to know to rebuild a lost node. It contains no
// secrets: keys of the node never leave it, the key of the CA never leaves the master, and
// the config, which contains keys and user credentials, is represented by its hash.
type NodeDescription struct {
	Node     NodeSummary  `json:"node"`
	Identity NodeIdentity `json:"identity"`
	Config   ConfigDigest `json:"config"`
	// MasterEndpoints are the host:port addresses the node must be able to reach.
	MasterEndpoints []string `json:"master_endpoints"`
}

// NodeSummary is a node with the properties that an admin chose. They survive the loss of
// the server and need not be entered again.
type NodeSummary struct {
	ID string `json:"id"`
	NodeSpec
}

// NodeIdentity describes the mTLS identity of a node.
type NodeIdentity struct {
	CommonName string `json:"common_name"` // of the client certificate
	// CertIssuedAt is the time of the newest certificate; nil means never enrolled.
	CertIssuedAt *time.Time `json:"cert_issued_at"`
	// CASHA256 is the fingerprint of the CA certificate that the node will trust.
	CASHA256 string `json:"ca_sha256"`
}

// ConfigDigest identifies the config that the master sends to the node after it has joined.
type ConfigDigest struct {
	Version   int64  `json:"version"`
	SHA256    string `json:"sha256"` // empty if this master has no config for the node
	SizeBytes int    `json:"size_bytes"`
}

// Describe returns the description of a node, or ErrNotFound.
func (h *Hub) Describe(nodeID string) (NodeDescription, error) {
	block, _ := pem.Decode(h.opts.CA.CertPEM())
	fingerprint := sha256.Sum256(block.Bytes)
	h.mu.Lock()
	defer h.mu.Unlock()
	n := h.nodes[nodeID]
	if n == nil {
		return NodeDescription{}, ErrNotFound
	}
	out := NodeDescription{
		Node:            NodeSummary{ID: n.id, NodeSpec: n.spec},
		Identity:        NodeIdentity{CommonName: n.id, CASHA256: hex.EncodeToString(fingerprint[:])},
		Config:          ConfigDigest{Version: n.version, SizeBytes: len(n.config)},
		MasterEndpoints: append([]string{}, h.opts.MasterEndpoints...), // never null in JSON
	}
	if !n.certIssued.IsZero() {
		issued := n.certIssued
		out.Identity.CertIssuedAt = &issued
	}
	if n.config != nil {
		sum := sha256.Sum256(n.config)
		out.Config.SHA256 = hex.EncodeToString(sum[:])
	}
	return out, nil
}
