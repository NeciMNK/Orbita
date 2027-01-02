// Package protocol contains the ProtocolDriver SDK and the built-in drivers.
// The contract is specified in spec/protocol-driver.md.
package protocol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/NeciMNK/orbita/internal/pqcrypto"
)

var (
	// ErrUnsupportedFormat is returned by RenderClient for a subscription
	// format the driver cannot produce.
	ErrUnsupportedFormat = errors.New("unsupported subscription format")

	// ErrRuntimeUnavailable is returned by HotSyncUsers and CollectTraffic when
	// the driver is not attached to a running proxy process.
	ErrRuntimeUnavailable = errors.New("proxy runtime is not available")
)

// RuntimeKind describes how a protocol is executed on a node.
type RuntimeKind string

// Supported runtime kinds.
const (
	RuntimeXrayNative     RuntimeKind = "xray_native"
	RuntimeSidecarProcess RuntimeKind = "sidecar_process"
	RuntimeExternalPlugin RuntimeKind = "external_plugin"
)

// SubFormat is a client subscription format.
type SubFormat string

// Known subscription formats.
const (
	SubFormatXray    SubFormat = "xray"
	SubFormatSingBox SubFormat = "singbox"
	SubFormatClash   SubFormat = "clash"
	SubFormatURI     SubFormat = "uri"
	// SubFormatWGConf is a wg-quick file, imported by WireGuard and AmneziaWG apps.
	SubFormatWGConf SubFormat = "wgconf"
)

// Inbound is a server-side listener. Its JSON form is the document accepted by
// ProtocolDriver.ValidateInbound; names follow the inbounds table.
type Inbound struct {
	ID                string          `json:"id,omitempty"`
	NodeID            string          `json:"node_id,omitempty"`
	Tag               string          `json:"tag"`
	Protocol          string          `json:"protocol,omitempty"`
	ListenPort        int             `json:"listen_port"`
	Network           string          `json:"network"`
	Security          string          `json:"security"`
	Flow              string          `json:"flow,omitempty"`
	TransportParams   json.RawMessage `json:"transport_params,omitempty"`
	RealityTarget     string          `json:"reality_target,omitempty"`
	RealityXver       int             `json:"reality_xver,omitempty"`
	RealityPrivateKey string          `json:"reality_private_key,omitempty"`
	RealityPublicKey  string          `json:"reality_public_key,omitempty"`
	RealityShortIDs   []string        `json:"reality_short_ids,omitempty"`
	// RealityFingerprint is the client TLS fingerprint; empty means "firefox".
	RealityFingerprint string `json:"reality_fingerprint,omitempty"`
	// RealitySpiderX is the path that Reality clients request first when they meet the real
	// target instead of the proxy. Only clients use it; empty leaves the choice to them.
	RealitySpiderX string `json:"reality_spider_x,omitempty"`
	// RealityMLDSA65Seed makes Reality sign its certificate with ML-DSA-65 as well. It is a secret
	// of the server; empty means off.
	RealityMLDSA65Seed string `json:"reality_mldsa65_seed,omitempty"`
	// RealityMLDSA65Verify is the public key for that signature. Clients that receive it refuse a
	// server without a valid signature. It needs the seed.
	RealityMLDSA65Verify string `json:"reality_mldsa65_verify,omitempty"`
	// VLESSDecryption (server, secret) and VLESSEncryption (clients) switch on the post-quantum
	// encryption of VLESS. They are only valid as a pair; empty or "none" means off.
	VLESSDecryption string `json:"vless_decryption,omitempty"`
	VLESSEncryption string `json:"vless_encryption,omitempty"`
	// Sniffing lets Xray recover domain names from the traffic of users; nil means off.
	Sniffing *Sniffing       `json:"sniffing,omitempty"`
	SNIPool  []string        `json:"sni_pool,omitempty"`
	Settings json.RawMessage `json:"settings,omitempty"`
	Enabled  bool            `json:"enabled,omitempty"`
}

// PostQuantum reports whether the inbound uses VLESS encryption or the ML-DSA-65 signature of
// Reality.
func (in Inbound) PostQuantum() (vlessEncryption, realitySignature bool) {
	return pqcrypto.Enabled(in.VLESSEncryption), in.Security == securityReality && in.RealityMLDSA65Seed != ""
}

// Sniffing selects how Xray looks for the destination domain of a connection. The other fields
// have no effect unless Enabled is set.
type Sniffing struct {
	Enabled bool `json:"enabled"`
	// DestOverride holds any of http, tls, quic, fakedns and fakedns+others.
	DestOverride []string `json:"dest_override,omitempty"`
	// MetadataOnly looks at the connection metadata alone and never waits for payload. Only
	// FakeDNS can find a domain that way.
	MetadataOnly bool `json:"metadata_only,omitempty"`
	// RouteOnly uses the domain for routing, but still connects to the original address.
	RouteOnly bool `json:"route_only,omitempty"`
	// DomainsExcluded are domains, or patterns with the prefix "regexp:", whose connections keep
	// their original address.
	DomainsExcluded []string `json:"domains_excluded,omitempty"`
}

// Host is a client-facing endpoint for an inbound.
type Host struct {
	ID               string // internal; never rendered into client output
	Name             string
	Domain           string
	Port             int
	IsWhitelistRelay bool
	// PlainHTTP renders clients of a WebSocket or XHTTP inbound without TLS. It is only meant for
	// paths that Nginx serves on port 80; the inbound itself still has to be a valid TLS one.
	PlainHTTP bool
	// Inbound is the inbound that terminates the connection. For an allowlist
	// relay this is the exit inbound, because relays only forward TCP.
	Inbound Inbound
}

// UserCredential holds what a driver needs to authenticate one user.
type UserCredential struct {
	// Email is the unique label under which the server accounts traffic. It is
	// only written to server configs.
	Email string
	// UUID is the user's VLESS UUID.
	UUID string
	// Password is used by password-based protocols. When empty those protocols
	// use UUID, the only shared credential in the data model.
	Password string
}

// ClientOutbound is a rendered client configuration for one host. Exactly one
// of JSON, URI and Config is set, depending on Format.
type ClientOutbound struct {
	Format   SubFormat
	Protocol string
	Tag      string
	JSON     json.RawMessage
	URI      string
	Config   string // text file, for SubFormatWGConf
}

// UserDiff lists credential changes for one inbound.
type UserDiff struct {
	InboundTag    string
	Added         []UserCredential
	RemovedEmails []string
}

// UserTraffic is a per-user byte counter snapshot.
type UserTraffic struct {
	Email         string
	UplinkBytes   int64
	DownlinkBytes int64
}

// ProtocolDriver decouples the control plane from protocol specifics.
type ProtocolDriver interface {
	ID() string
	DisplayName() string
	RuntimeKind() RuntimeKind
	// SettingsJSONSchema returns a JSON Schema Draft 2020-12 document.
	SettingsJSONSchema() []byte
	ValidateInbound(cfg json.RawMessage) error
	// RenderServerConfig renders one server inbound. The output is
	// deterministic regardless of the order of users.
	RenderServerConfig(in Inbound, users []UserCredential) ([]byte, error)
	RenderClient(host Host, user UserCredential, format SubFormat) (*ClientOutbound, error)
	HotSyncUsers(ctx context.Context, diff UserDiff) error
	CollectTraffic(ctx context.Context) ([]UserTraffic, error)
}

var driverIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,31}$`)

// Registry is a set of drivers keyed by ID. It is safe for concurrent use.
type Registry struct {
	mu      sync.RWMutex
	drivers map[string]ProtocolDriver
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{drivers: make(map[string]ProtocolDriver)}
}

// NewBuiltinRegistry returns a registry holding all built-in drivers.
func NewBuiltinRegistry() (*Registry, error) {
	r := NewRegistry()
	for _, d := range []ProtocolDriver{
		// Tier 1: inbounds of the Xray process on the node.
		NewVLESS(), NewVMess(), NewTrojan(), NewShadowsocks2022(), NewWireGuard(),
		NewHTTPProxy(), NewSOCKSProxy(), NewMixedProxy(), NewTunnel(),
		// Tier 2: separate processes next to Xray.
		NewHysteria2(), NewTUIC(), NewAmneziaWG(), NewMTProto(),
	} {
		if err := r.Register(d); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// Register adds a driver. It rejects invalid metadata and duplicate IDs.
func (r *Registry) Register(d ProtocolDriver) error {
	if d == nil {
		return errors.New("register driver: driver is nil")
	}
	id := d.ID()
	if !driverIDPattern.MatchString(id) {
		return fmt.Errorf("register driver: invalid id %q", id)
	}
	switch d.RuntimeKind() {
	case RuntimeXrayNative, RuntimeSidecarProcess, RuntimeExternalPlugin:
	default:
		return fmt.Errorf("register driver %q: unknown runtime kind %q", id, d.RuntimeKind())
	}
	if !json.Valid(d.SettingsJSONSchema()) {
		return fmt.Errorf("register driver %q: settings schema is not valid JSON", id)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.drivers[id]; exists {
		return fmt.Errorf("register driver: id %q is already registered", id)
	}
	r.drivers[id] = d
	return nil
}

// Get returns the driver with the given ID.
func (r *Registry) Get(id string) (ProtocolDriver, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	d, ok := r.drivers[id]
	return d, ok
}

// List returns all drivers sorted by ID.
func (r *Registry) List() []ProtocolDriver {
	r.mu.RLock()
	out := make([]ProtocolDriver, 0, len(r.drivers))
	for _, d := range r.drivers {
		out = append(out, d)
	}
	r.mu.RUnlock()
	slices.SortFunc(out, func(a, b ProtocolDriver) int { return strings.Compare(a.ID(), b.ID()) })
	return out
}

const maxSlugLength = 48

var (
	nonSlugChars = regexp.MustCompile(`[^a-z0-9]+`)
	embeddedUUID = regexp.MustCompile(`[0-9a-f]{8}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{12}`)
)

// SanitizeSlug converts a display name to a slug matching [a-z0-9-]+. UUIDs in
// the name are removed so database identifiers cannot leak to clients. A name
// without usable characters (for example a fully non-Latin one) yields a stable
// hash-based slug, so that such names do not all map to the same value.
//
// Different names can still share a slug; callers that need unique tags must
// disambiguate them.
func SanitizeSlug(name string) string {
	slug := nonSlugChars.ReplaceAllString(strings.ToLower(name), "-")
	// Removing one UUID can join its neighbours into another, hence the loop.
	for embeddedUUID.MatchString(slug) {
		slug = embeddedUUID.ReplaceAllString(slug, "-")
		slug = nonSlugChars.ReplaceAllString(slug, "-")
	}
	slug = strings.Trim(slug, "-")
	if len(slug) > maxSlugLength {
		slug = strings.TrimRight(slug[:maxSlugLength], "-")
	}
	if slug == "" {
		return fmt.Sprintf("host-%08x", hash32(name))
	}
	return slug
}

// DisplayName returns the host name to show to users. It falls back to the slug if
// the name is blank or contains a UUID, which could be a database identifier.
func DisplayName(name string) string {
	if strings.TrimSpace(name) == "" || embeddedUUID.MatchString(strings.ToLower(name)) {
		return SanitizeSlug(name)
	}
	return name
}

func hash32(s string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(s))
	return h.Sum32()
}
