// Package nodecontrol connects masters and nodes (spec/node-protocol.md).
//
// Data flow: Hub is the master side. It hands out join tokens, signs node
// certificates, computes the desired Xray config of every node and collects
// heartbeats and traffic. Agent is the node side. It polls a master over mTLS,
// applies the desired state through xrayproc.Manager and reports back. Nodes
// only make outbound connections, so they need no open control port.
//
// Boundaries: Hub keeps its state in memory and does no disk access; internal/api
// stores it through Export and Restore. The hub neither authenticates admins nor
// knows users; internal/api does the former and receives traffic through
// TrafficSink. Certificates come from internal/pki.
package nodecontrol

import (
	"encoding/json"
	"time"

	"github.com/NeciMNK/orbita/internal/access"
	"github.com/NeciMNK/orbita/internal/cluster"
	"github.com/NeciMNK/orbita/internal/edgeproxy"
	"github.com/NeciMNK/orbita/internal/shaper"
)

const (
	// PathSync is the mTLS endpoint that takes a HeartbeatReport and answers with
	// the DesiredState.
	PathSync = "/node/v1/sync"
	// PathTraffic is the mTLS endpoint that takes a TrafficReport and answers with
	// a TrafficAck.
	PathTraffic = "/node/v1/traffic"
	// PathJoin is the enrollment endpoint on the public panel URL. It uses normal
	// HTTPS, because a joining node has no certificate yet.
	PathJoin = "/api/v1/nodes/join"

	// SyncInterval is the time between two heartbeats of a healthy agent.
	SyncInterval = 10 * time.Second
	// offlineAfter tolerates two lost heartbeats, so that a single dropped packet
	// does not flip the node status.
	offlineAfter = 3*SyncInterval + 5*time.Second

	// maxMessageBytes limits every message in both directions. A config with some
	// ten thousand users stays well below it.
	maxMessageBytes = 16 << 20
	// maxUsersPerReport keeps a TrafficReport far below maxMessageBytes.
	maxUsersPerReport = 10_000
)

// NodeRole is the purpose of a node; the values follow the nodes table.
type NodeRole string

// Node roles.
const (
	RoleDirect  NodeRole = "direct"
	RoleWLRelay NodeRole = "wl_relay"
	RoleGaming  NodeRole = "gaming"
)

// NodeStatus is the health of a node as seen by the master.
type NodeStatus string

// Node states. A node is degraded when its agent reports in but Xray is down or
// refused the desired config, or when only other nodes can still reach it. An unreachable
// node keeps its last state during the hold time; see reach.go.
const (
	StatusOnline   NodeStatus = "online"
	StatusOffline  NodeStatus = "offline"
	StatusDegraded NodeStatus = "degraded"
)

// NodeSpec holds the properties of a node that an admin chooses.
type NodeSpec struct {
	Name    string `json:"name"`
	Address string `json:"address"` // host name or IP address, may be empty
	// Domain is the public host name of the node, typed or assigned by internal/dns. It may be
	// empty. Other nodes keep using Address, so that a missing DNS record cannot cut a cascade. It
	// is not part of the node certificate.
	Domain      string   `json:"domain"`
	CountryCode string   `json:"country_code"` // ISO 3166-1 alpha-2, may be empty
	Role        NodeRole `json:"role"`         // empty means RoleDirect
	// DailyEgressAlertGB is the daily outgoing traffic of a relay node above which the
	// operator is alerted; 0 means never. Like the address, it is not part of the node
	// certificate, so a master that adopts an unknown node does not learn it.
	DailyEgressAlertGB int `json:"daily_egress_alert_gb"`
	// AccessPolicy limits which users may use the node. The hub only stores it. It is not part of
	// the certificate either: after a loss of the state it has to be set again.
	AccessPolicy access.Policy `json:"access_policy"`
}

// Node is the state of a node shown to admins.
type Node struct {
	ID string `json:"id"`
	NodeSpec
	Status NodeStatus `json:"status"`
	// Enrolled is false until the node has received a certificate.
	Enrolled             bool       `json:"enrolled"`
	CPUPercent           float64    `json:"cpu_percent"`
	RAMPercent           float64    `json:"ram_percent"`
	LoadScore            float64    `json:"load_score"`
	OnlineUsers          int        `json:"online_users"`
	DesiredConfigVersion int64      `json:"desired_config_version"`
	AppliedConfigVersion int64      `json:"applied_config_version"`
	ConfigError          string     `json:"config_error"`
	AgentVersion         string     `json:"agent_version"`
	UplinkBytes          int64      `json:"uplink_bytes"`
	DownlinkBytes        int64      `json:"downlink_bytes"`
	LastSeenAt           *time.Time `json:"last_seen_at"` // nil means never
	CreatedAt            time.Time  `json:"created_at"`
	// RemoteIP is the address from which the agent connects, as seen by this master. Unlike
	// Address nobody typed it, so it shows where the server really is. Empty until it joined.
	RemoteIP string `json:"remote_ip"`
	// UnreachableSince is set while heartbeats are missing, also during the hold time.
	UnreachableSince *time.Time `json:"unreachable_since"`
	// PeerProbes are the latest results of other nodes that tried to reach this one.
	PeerProbes []PeerProbe `json:"peer_probes"`
	// EdgeProxyPort and EdgeProxyActive are explained in HeartbeatReport.
	EdgeProxyPort   int  `json:"edge_proxy_port"`
	EdgeProxyActive bool `json:"edge_proxy_active"`
}

// PeerProbe is the result of one node trying to connect to another.
type PeerProbe struct {
	PeerID    string    `json:"peer_id"`
	PeerName  string    `json:"peer_name"`
	Reachable bool      `json:"reachable"`
	RTTMs     int64     `json:"rtt_ms"`
	Error     string    `json:"error"` // empty if reachable
	CheckedAt time.Time `json:"checked_at"`
}

// ProbeRequest asks an agent to open a TCP connection to another node.
type ProbeRequest struct {
	NodeID  string `json:"node_id"`
	Address string `json:"address"`
	Port    int    `json:"port"`
}

// ProbeResult answers a ProbeRequest with the next heartbeat.
type ProbeResult struct {
	NodeID    string `json:"node_id"`
	Reachable bool   `json:"reachable"`
	RTTMs     int64  `json:"rtt_ms"`
	Error     string `json:"error"`
}

// SpeedSample is one speed test of an agent.
type SpeedSample struct {
	DownloadMbps float64 `json:"download_mbps"`
	LatencyMs    float64 `json:"latency_ms"` // until the first byte
}

// JoinToken is a new enrollment token. Token is a credential that is returned
// exactly once; the hub keeps only its hash.
type JoinToken struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

// JoinRequest enrolls a node. The node generates its key pair itself and sends
// only the public half, so the private key never leaves it.
type JoinRequest struct {
	Token        string `json:"token"`
	PublicKeyPEM string `json:"public_key_pem"`
	AgentVersion string `json:"agent_version"`
	// RemoteIP is filled in by the server from the connection, never by the client.
	RemoteIP string `json:"-"`
}

// JoinResponse contains everything a node needs to connect over mTLS.
type JoinResponse struct {
	NodeID          string   `json:"node_id"`
	NodeName        string   `json:"node_name"`
	CertificatePEM  string   `json:"certificate_pem"`
	CAPEM           string   `json:"ca_pem"`
	MasterEndpoints []string `json:"master_endpoints"` // host:port, in failover order
}

// DesiredState is the complete configuration a node should run. The version
// increases with every change. XrayConfig is absent if the node already reported
// that version, and also if the master has no config for the node; in both cases
// the agent keeps what it runs.
type DesiredState struct {
	ConfigVersion int64           `json:"config_version"`
	XrayConfig    json.RawMessage `json:"xray_config,omitempty"`
	// EdgeProxy holds the Nginx files that belong to XrayConfig; nil means that Xray listens on
	// the public ports itself. Both share one version, because neither works without the other:
	// Xray must be on loopback exactly when Nginx has the public ports.
	EdgeProxy *edgeproxy.Files `json:"edge_proxy,omitempty"`
	// UserLimits are the speed limits of the users on this node, sorted by user ID. Each is an
	// aggregate over all devices of the user. Users who are not listed have no limit. They share
	// the version as well; a version that only changes limits does not restart Xray.
	UserLimits []shaper.UserLimit `json:"user_limits,omitempty"`
	// Probes and SpeedTest are one-time requests and not part of the state.
	Probes    []ProbeRequest `json:"probes,omitempty"`
	SpeedTest bool           `json:"speed_test,omitempty"`
}

// HeartbeatReport is the periodic health report of a node. It carries no node
// ID, because the client certificate already proves the identity.
type HeartbeatReport struct {
	AgentVersion         string  `json:"agent_version"`
	AppliedConfigVersion int64   `json:"applied_config_version"`
	CPUPercent           float64 `json:"cpu_percent"`
	RAMPercent           float64 `json:"ram_percent"`
	LoadScore            float64 `json:"load_score"` // 0 idle .. 1 saturated
	OnlineUsers          int     `json:"online_users"`
	XrayRunning          bool    `json:"xray_running"`
	// ConfigError tells why the latest desired state could not be applied.
	ConfigError string `json:"config_error"`
	// EdgeProxyPort tells that the agent may manage Nginx, and is the loopback port for its HTTPS
	// server. 0 means that it may not; such a node must never get an EdgeProxy.
	EdgeProxyPort int `json:"edge_proxy_port,omitempty"`
	// EdgeProxyActive tells that clients must use the ports of Nginx now.
	EdgeProxyActive bool `json:"edge_proxy_active,omitempty"`
	// ProbeResults and SpeedTest are sent once, when there are new ones.
	ProbeResults []ProbeResult `json:"probe_results,omitempty"`
	SpeedTest    *SpeedSample  `json:"speed_test,omitempty"`
	// RemoteIP is filled in by the server from the connection, never by the agent.
	RemoteIP string `json:"-"`
}

// setRemoteIP implements remoteAware.
func (r *HeartbeatReport) setRemoteIP(ip string) { r.RemoteIP = ip }

// UserTraffic holds the bytes of one user. User is the label from the Xray
// config, for which Orbita uses the user ID.
type UserTraffic struct {
	User          string `json:"user"`
	UplinkBytes   int64  `json:"uplink_bytes"`
	DownlinkBytes int64  `json:"downlink_bytes"`
}

// TrafficReport carries the bytes since the previous report. The triple
// (NodeID, BootID, ReportSeq) identifies it, so a retry is never counted twice.
type TrafficReport struct {
	NodeID string `json:"node_id"`
	// BootID is random per agent start and opens a new sequence, because the agent
	// does not remember its last sequence number across restarts.
	BootID    string        `json:"boot_id"`
	ReportSeq int64         `json:"report_seq"` // 1, 2, 3, ... within a boot
	Users     []UserTraffic `json:"users"`
}

// TrafficAck confirms that a report is accounted for, now or by an earlier try.
type TrafficAck struct {
	Duplicate bool `json:"duplicate"`
}

// TopologyMaster is a master in the topology diagram.
type TopologyMaster struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	Status     string  `json:"status"`
	Version    string  `json:"version"`
	CPUPercent float64 `json:"cpu_percent"`
	RAMPercent float64 `json:"ram_percent"`
}

// TopologyLink is a control connection from a master to a node.
type TopologyLink struct {
	Source string     `json:"source"` // TopologyMaster.ID
	Target string     `json:"target"` // Node.ID
	Status NodeStatus `json:"status"`
}

// TopologyRoute is a path of user traffic between two nodes: a cascade from its entry
// to one of its exits, or an allowlist relay to the exit node behind it.
type TopologyRoute struct {
	ID     string `json:"id"`     // of the cascade or the relay host
	Name   string `json:"name"`   // of the cascade or the relay host
	Source string `json:"source"` // Node.ID
	Target string `json:"target"` // Node.ID
	// Status is the worse status of the two ends.
	Status NodeStatus `json:"status"`
}

// TopologyAIExit marks a node that is a possible exit for AI domains.
type TopologyAIExit struct {
	NodeID string `json:"node_id"`
	Active bool   `json:"active"` // whether AI traffic uses it now
}

// TopologyWarp marks a node with WARP enabled.
type TopologyWarp struct {
	NodeID string `json:"node_id"`
	Mode   string `json:"mode"` // "all" or "domains"
}

// TopologyHomeNetwork is a private network behind a node. It carries no tunnel
// parameters, because every viewer can read the topology.
type TopologyHomeNetwork struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	NodeID     string   `json:"node_id"`
	TunnelType string   `json:"tunnel_type"`
	Subnets    []string `json:"subnets"`
	Status     string   `json:"status"` // of the gateway node, see homenet.Status
}

// TopologySnapshot is the state of the whole cluster at one moment. The hub fills in
// the control plane; internal/api adds the routing, the home networks and the election,
// which the hub does not know. The lists are never null in JSON.
type TopologySnapshot struct {
	GeneratedAt  time.Time        `json:"generated_at"`
	Masters      []TopologyMaster `json:"masters"`
	Nodes        []Node           `json:"nodes"`
	Links        []TopologyLink   `json:"links"`
	CascadeLinks []TopologyRoute  `json:"cascade_links"`
	RelayLinks   []TopologyRoute  `json:"relay_links"`
	AIExits      []TopologyAIExit `json:"ai_exits"`
	WarpNodes    []TopologyWarp   `json:"warp_nodes"`

	HomeNetworks []TopologyHomeNetwork `json:"home_networks"`
	// ClusterMasters is the election state. Masters above has the load of this panel; the
	// entries of both lists share their IDs.
	ClusterMasters []cluster.MasterNode `json:"cluster_masters"`
}

// WorseStatus returns the worse of two states, for links that need both ends.
func WorseStatus(a, b NodeStatus) NodeStatus {
	switch {
	case a == StatusOffline || b == StatusOffline:
		return StatusOffline
	case a == StatusDegraded || b == StatusDegraded:
		return StatusDegraded
	}
	return StatusOnline
}
