package protocol

import (
	"bytes"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/NeciMNK/orbita/internal/pqcrypto"
)

// This file holds the transport and security handling shared by all Xray-native
// drivers: parsing, validation, and server/client stream settings.

const (
	networkTCP         = "tcp"
	networkRaw         = "raw" // newer upstream name for tcp
	networkWS          = "ws"
	networkXHTTP       = "xhttp"
	networkGRPC        = "grpc"
	networkHTTPUpgrade = "httpupgrade"
	networkKCP         = "kcp" // mKCP, the only one that runs over UDP

	securityTLS     = "tls"
	securityReality = "reality"

	xhttpModeStreamOne = "stream-one"
	defaultFingerprint = "firefox"
)

var fingerprints = []string{
	"chrome", "firefox", "safari", "ios", "android", "edge", "360", "qq", "random", "randomized",
}

// sniffers are the values that Xray accepts in sniffing.destOverride.
var sniffers = []string{"http", "tls", "quic", "fakedns", "fakedns+others"}

// kcpHeaders are the packet types that mKCP can imitate. "none" is the default.
var kcpHeaders = []string{kcpHeaderNone, "srtp", "utp", "wechat-video", "dtls", "wireguard", "dns"}

const kcpHeaderNone = "none"

// serviceNamePattern allows only characters that no client escapes. Otherwise the names that
// client and server put into the request path could differ.
var serviceNamePattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,128}$`)

// defaultXPadding is the range an Xray XHTTP server accepts when unset.
var defaultXPadding = intRange{From: 100, To: 1000}

// intRange is Xray's integer range: a number, or a string "from-to".
type intRange struct {
	From, To uint64
}

func (r *intRange) UnmarshalJSON(b []byte) error {
	text := string(b)
	if strings.HasPrefix(text, `"`) {
		if err := json.Unmarshal(b, &text); err != nil {
			return err
		}
	}
	lo, hi, isRange := strings.Cut(text, "-")
	if !isRange {
		hi = lo
	}
	from, errFrom := strconv.ParseUint(lo, 10, 31)
	to, errTo := strconv.ParseUint(hi, 10, 31)
	if errFrom != nil || errTo != nil || to < from {
		return fmt.Errorf("invalid range %s: want a non-negative integer or \"from-to\"", b)
	}
	r.From, r.To = from, to
	return nil
}

func (r intRange) MarshalJSON() ([]byte, error) {
	if r.From == r.To {
		return strconv.AppendUint(nil, r.From, 10), nil
	}
	return json.Marshal(fmt.Sprintf("%d-%d", r.From, r.To))
}

// transportParams keeps server and client parameters strictly apart: there is
// deliberately no field through which xmux could reach a server config.
type transportParams struct {
	Server serverTransport `json:"server"`
	Client clientTransport `json:"client"`
}

type serverTransport struct {
	Host               string    `json:"host"`
	Path               string    `json:"path"`
	Mode               string    `json:"mode"`
	XPaddingBytes      *intRange `json:"xPaddingBytes"`
	NoSSEHeader        bool      `json:"noSSEHeader"`
	SCMaxEachPostBytes *intRange `json:"scMaxEachPostBytes"`

	// gRPC
	ServiceName string `json:"service_name"`
	MultiMode   bool   `json:"multi_mode"`
	Authority   string `json:"authority"`

	// mKCP. Pointers tell an explicit 0 from a missing value, which selects the default.
	MTU              *int   `json:"mtu"`
	TTI              *int   `json:"tti"`
	UplinkCapacity   *int   `json:"uplink_capacity"`
	DownlinkCapacity *int   `json:"downlink_capacity"`
	Congestion       bool   `json:"congestion"`
	HeaderType       string `json:"header_type"`
	Seed             string `json:"seed"`
}

type clientTransport struct {
	XPaddingBytes *intRange `json:"xPaddingBytes"`
	// The spec names both client.xmux and client.extra.xmux; either is accepted.
	XMux  *xmuxParams  `json:"xmux"`
	Extra *clientExtra `json:"extra"`
}

type clientExtra struct {
	XMux *xmuxParams `json:"xmux"`
}

type xmuxParams struct {
	MaxConcurrency   *intRange `json:"maxConcurrency,omitempty"`
	MaxConnections   *intRange `json:"maxConnections,omitempty"`
	CMaxReuseTimes   *intRange `json:"cMaxReuseTimes,omitempty"`
	HMaxRequestTimes *intRange `json:"hMaxRequestTimes,omitempty"`
	HMaxReusableSecs *intRange `json:"hMaxReusableSecs,omitempty"`
	HKeepAlivePeriod *int64    `json:"hKeepAlivePeriod,omitempty"`
}

// xmux returns the configured xmux block, if any.
func (c clientTransport) xmux() *xmuxParams {
	if c.XMux == nil && c.Extra != nil {
		return c.Extra.XMux
	}
	return c.XMux
}

type xraySettings struct {
	Certificates []certificate `json:"certificates"`
	// Cipher is for VMess only. Security is an alias, because Xray calls the same value so.
	Cipher   string `json:"cipher"`
	Security string `json:"security"`
}

// certificate refers to PEM files on the node.
type certificate struct {
	CertificateFile string `json:"certificate_file"`
	KeyFile         string `json:"key_file"`
}

// xrayInbound is an Inbound that passed validation, with its JSON parts parsed
// and defaults applied.
type xrayInbound struct {
	Inbound
	transport    transportParams
	certificates []certificate
	cipher       string // VMess only, as configured; see checkVMess
}

// decodeStrict decodes exactly one JSON value and rejects unknown fields.
func decodeStrict(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after JSON value")
	}
	return nil
}

func decodeOptional(data json.RawMessage, v any) error {
	if len(data) == 0 {
		return nil
	}
	return decodeStrict(data, v)
}

func decodeInbound(cfg json.RawMessage) (Inbound, error) {
	var in Inbound
	if err := decodeStrict(cfg, &in); err != nil {
		return Inbound{}, fmt.Errorf("invalid inbound config: %w", err)
	}
	return in, nil
}

// checkXrayInbound validates everything that is not protocol specific.
func checkXrayInbound(in Inbound, protocolID string) (*xrayInbound, error) {
	if in.Protocol != "" && in.Protocol != protocolID {
		return nil, fmt.Errorf("protocol: got %q, want %q", in.Protocol, protocolID)
	}
	if strings.TrimSpace(in.Tag) == "" {
		return nil, errors.New("tag: must not be empty")
	}
	if !validPort(in.ListenPort) {
		return nil, fmt.Errorf("listen_port: %d is not in 1-65535", in.ListenPort)
	}

	// Ignoring these would make an admin believe in a protection that does not exist.
	if protocolID != vlessID && (in.VLESSDecryption != "" || in.VLESSEncryption != "") {
		return nil, errors.New("vless_decryption and vless_encryption: only supported by vless")
	}
	if in.Security != securityReality && (in.RealityMLDSA65Seed != "" || in.RealityMLDSA65Verify != "") {
		return nil, errors.New("reality_mldsa65_seed and reality_mldsa65_verify: only allowed with reality")
	}

	x := &xrayInbound{Inbound: in}
	if x.Network == networkRaw {
		x.Network = networkTCP
	}
	if x.RealityFingerprint == "" {
		x.RealityFingerprint = defaultFingerprint
	}
	if !slices.Contains(fingerprints, x.RealityFingerprint) {
		return nil, fmt.Errorf("reality_fingerprint: unknown fingerprint %q", x.RealityFingerprint)
	}
	if err := in.Sniffing.check(); err != nil {
		return nil, err
	}
	if err := decodeOptional(in.TransportParams, &x.transport); err != nil {
		return nil, fmt.Errorf("transport_params: %w", err)
	}
	var settings xraySettings
	if err := decodeOptional(in.Settings, &settings); err != nil {
		return nil, fmt.Errorf("settings: %w", err)
	}
	x.certificates = settings.Certificates
	if x.cipher = settings.Cipher; x.cipher == "" {
		x.cipher = settings.Security
	} else if settings.Security != "" && settings.Security != settings.Cipher {
		return nil, errors.New("settings: cipher and security are the same setting, set only one")
	}
	if protocolID != vmessID && x.cipher != "" {
		return nil, errors.New("settings.cipher: only supported by vmess")
	}

	if err := x.checkTransport(); err != nil {
		return nil, err
	}
	if err := x.checkSecurity(); err != nil {
		return nil, err
	}
	return x, nil
}

// check validates the sniffing options; nil means off.
func (s *Sniffing) check() error {
	if s == nil {
		return nil
	}
	for i, name := range s.DestOverride {
		if !slices.Contains(sniffers, name) {
			return fmt.Errorf("sniffing.dest_override[%d]: unknown protocol %q", i, name)
		}
	}
	for i, domain := range s.DomainsExcluded {
		// A pattern that does not compile would make Xray refuse the config of the whole node.
		if pattern, ok := strings.CutPrefix(domain, "regexp:"); ok {
			if _, err := regexp.Compile(pattern); err != nil || pattern == "" {
				return fmt.Errorf("sniffing.domains_excluded[%d]: %q is not a valid pattern", i, domain)
			}
		} else if !IsFQDN(domain) {
			return fmt.Errorf("sniffing.domains_excluded[%d]: %q is not a valid FQDN", i, domain)
		}
	}
	return nil
}

// render returns the sniffing object of an Xray inbound, or nil if sniffing is off.
func (s *Sniffing) render() map[string]any {
	if s == nil || !s.Enabled {
		return nil
	}
	out := map[string]any{"enabled": true, "destOverride": append([]string{}, s.DestOverride...)}
	if s.MetadataOnly {
		out["metadataOnly"] = true
	}
	if s.RouteOnly {
		out["routeOnly"] = true
	}
	if len(s.DomainsExcluded) > 0 {
		out["domainsExcluded"] = s.DomainsExcluded
	}
	return out
}

func (x *xrayInbound) checkTransport() error {
	server, client := x.transport.Server, x.transport.Client

	if client.XMux != nil && client.Extra != nil && client.Extra.XMux != nil {
		return errors.New("transport_params.client: set either xmux or extra.xmux, not both")
	}
	if m := client.xmux(); m != nil && m.MaxConcurrency != nil && m.MaxConnections != nil {
		return errors.New("transport_params.client.xmux: maxConcurrency and maxConnections are mutually exclusive")
	}

	switch x.Network {
	case networkTCP:
		if server != (serverTransport{}) || client != (clientTransport{}) {
			return errors.New("transport_params: tcp takes no transport parameters")
		}
		return nil
	case networkWS:
		if server != (serverTransport{Host: server.Host, Path: server.Path}) || client != (clientTransport{}) {
			return errors.New("transport_params: ws only supports server.host and server.path")
		}
	case networkHTTPUpgrade:
		if server != (serverTransport{Host: server.Host, Path: server.Path}) || client != (clientTransport{}) {
			return errors.New("transport_params: httpupgrade only supports server.host and server.path")
		}
	case networkXHTTP:
		if server.hasGRPC() || server.hasKCP() {
			return errors.New("transport_params.server: options of grpc and kcp are not supported on xhttp")
		}
		if err := checkXHTTP(server, client); err != nil {
			return err
		}
	case networkGRPC:
		return checkGRPC(server, client)
	case networkKCP:
		return checkKCP(server, client)
	default:
		return fmt.Errorf("network: unsupported value %q", x.Network)
	}

	if server.Host != "" && !IsFQDN(server.Host) {
		return fmt.Errorf("transport_params.server.host: %q is not a valid FQDN", server.Host)
	}
	if server.Path != "" && !validHTTPPath(server.Path) {
		return fmt.Errorf("transport_params.server.path: %q is not a valid absolute path", server.Path)
	}
	return nil
}

func (s serverTransport) hasGRPC() bool {
	return s.ServiceName != "" || s.MultiMode || s.Authority != ""
}

func (s serverTransport) hasKCP() bool {
	return s.MTU != nil || s.TTI != nil || s.UplinkCapacity != nil || s.DownlinkCapacity != nil ||
		s.Congestion || s.HeaderType != "" || s.Seed != ""
}

func checkGRPC(server serverTransport, client clientTransport) error {
	allowed := serverTransport{ServiceName: server.ServiceName, MultiMode: server.MultiMode, Authority: server.Authority}
	if server != allowed || client != (clientTransport{}) {
		return errors.New("transport_params: grpc only supports server.service_name, server.multi_mode and server.authority")
	}
	// Clients replace an empty name by different defaults, so it must be explicit.
	if !serviceNamePattern.MatchString(server.ServiceName) {
		return errors.New("transport_params.server.service_name: must be 1-128 letters, digits, '.', '_', '~' or '-'")
	}
	if server.Authority != "" && !IsFQDN(server.Authority) {
		return fmt.Errorf("transport_params.server.authority: %q is not a valid FQDN", server.Authority)
	}
	return nil
}

func checkKCP(server serverTransport, client clientTransport) error {
	allowed := serverTransport{
		MTU: server.MTU, TTI: server.TTI, UplinkCapacity: server.UplinkCapacity, DownlinkCapacity: server.DownlinkCapacity,
		Congestion: server.Congestion, HeaderType: server.HeaderType, Seed: server.Seed,
	}
	if server != allowed || client != (clientTransport{}) {
		return errors.New("transport_params: kcp does not support options of other transports")
	}
	for _, field := range []struct {
		name     string
		value    *int
		min, max int
	}{
		{"mtu", server.MTU, 576, 1460},
		{"tti", server.TTI, 10, 100},
		{"uplink_capacity", server.UplinkCapacity, 0, maxKCPCapacity},
		{"downlink_capacity", server.DownlinkCapacity, 0, maxKCPCapacity},
	} {
		if v := field.value; v != nil && (*v < field.min || *v > field.max) {
			return fmt.Errorf("transport_params.server.%s: %d is not in %d-%d", field.name, *v, field.min, field.max)
		}
	}
	if server.HeaderType != "" && !slices.Contains(kcpHeaders, server.HeaderType) {
		return fmt.Errorf("transport_params.server.header_type: unsupported value %q", server.HeaderType)
	}
	if strings.ContainsFunc(server.Seed, unicode.IsControl) {
		return errors.New("transport_params.server.seed: must not contain control characters") // it is a secret
	}
	return nil
}

// maxKCPCapacity is the largest accepted bandwidth in MB/s. It is a sanity limit of Orbita: Xray
// reserves buffers in proportion to it.
const maxKCPCapacity = 1000

// orDefault returns the value, or the default if it is missing.
func orDefault(v *int, def int) int {
	if v == nil {
		return def
	}
	return *v
}

func (s serverTransport) kcpHeader() string {
	if s.HeaderType == "" {
		return kcpHeaderNone
	}
	return s.HeaderType
}

// kcpSettings returns the mKCP settings, which client and server share. Each side takes the
// uplink as its own sending bandwidth.
func (s serverTransport) kcpSettings() map[string]any {
	out := map[string]any{
		"mtu": orDefault(s.MTU, 1350), "tti": orDefault(s.TTI, 50),
		"uplinkCapacity": orDefault(s.UplinkCapacity, 5), "downlinkCapacity": orDefault(s.DownlinkCapacity, 20),
		"congestion": s.Congestion,
	}
	// Recent Xray versions refuse a config in which these two are present at all, and a node then
	// keeps its old config. So leave them out unless they are really in use.
	if header := s.kcpHeader(); header != kcpHeaderNone {
		out["header"] = map[string]any{"type": header}
	}
	if s.Seed != "" {
		out["seed"] = s.Seed
	}
	return out
}

func checkXHTTP(server serverTransport, client clientTransport) error {
	if server.Mode != "" && server.Mode != xhttpModeStreamOne {
		return fmt.Errorf("transport_params.server.mode: got %q, want %q", server.Mode, xhttpModeStreamOne)
	}
	if server.SCMaxEachPostBytes != nil && server.SCMaxEachPostBytes.From == 0 {
		return errors.New("transport_params.server.scMaxEachPostBytes: must be positive")
	}
	accepted := defaultXPadding
	if server.XPaddingBytes != nil {
		accepted = *server.XPaddingBytes
		if accepted.From == 0 {
			return errors.New("transport_params.server.xPaddingBytes: must be positive")
		}
	}
	// The server refuses requests padded outside its own range.
	if p := client.XPaddingBytes; p != nil && (p.From < accepted.From || p.To > accepted.To) {
		return fmt.Errorf("transport_params.client.xPaddingBytes: must lie within the server range %d-%d",
			accepted.From, accepted.To)
	}
	return nil
}

func (x *xrayInbound) checkSecurity() error {
	switch x.Security {
	case securityReality:
		if x.Network == networkWS || x.Network == networkHTTPUpgrade || x.Network == networkKCP {
			return fmt.Errorf("security: reality is not supported on %s", x.Network)
		}
		if len(x.certificates) > 0 {
			return errors.New("settings.certificates: only allowed with tls")
		}
		if err := x.checkReality(); err != nil {
			return err
		}
	case securityTLS:
		if (x.Network == networkWS || x.Network == networkHTTPUpgrade) && len(x.SNIPool) > 0 {
			return fmt.Errorf("sni_pool: must be empty for %s with tls", x.Network)
		}
		if len(x.certificates) == 0 {
			return errors.New("settings.certificates: tls requires at least one certificate")
		}
		for i, c := range x.certificates {
			if !path.IsAbs(c.CertificateFile) || !path.IsAbs(c.KeyFile) {
				return fmt.Errorf("settings.certificates[%d]: certificate_file and key_file must be absolute paths", i)
			}
		}
	case securityNone:
		// Ignoring these would make an admin believe that the inbound is protected.
		if len(x.certificates) > 0 {
			return errors.New("settings.certificates: only allowed with tls")
		}
		if x.RealityTarget != "" || x.RealityXver != 0 || x.RealityPrivateKey != "" || x.RealityPublicKey != "" ||
			len(x.RealityShortIDs) > 0 || x.RealitySpiderX != "" || len(x.SNIPool) > 0 {
			return errors.New("reality settings and sni_pool are not allowed with security none")
		}
	default:
		return fmt.Errorf("security: unsupported value %q", x.Security)
	}

	for i, name := range x.SNIPool {
		if strings.Contains(name, "*") {
			return fmt.Errorf("sni_pool[%d]: wildcard %q is not allowed, server names are matched exactly", i, name)
		}
		if !IsFQDN(name) {
			return fmt.Errorf("sni_pool[%d]: %q is not a valid FQDN", i, name)
		}
	}
	return nil
}

func (x *xrayInbound) checkReality() error {
	if x.RealityTarget == "" {
		return errors.New("reality_target: must not be empty")
	}
	if !validTarget(x.RealityTarget) {
		return fmt.Errorf("reality_target: %q is not a valid host:port", x.RealityTarget)
	}
	if x.RealityXver < 0 || x.RealityXver > 2 {
		return fmt.Errorf("reality_xver: %d is not in 0-2", x.RealityXver)
	}
	if x.RealitySpiderX != "" && !validHTTPPath(x.RealitySpiderX) {
		return fmt.Errorf("reality_spider_x: %q is not a valid absolute path", x.RealitySpiderX)
	}

	// Error messages must not contain key material.
	rawPrivate, err := base64.RawURLEncoding.DecodeString(x.RealityPrivateKey)
	if err != nil {
		return errors.New("reality_private_key: must be unpadded base64url")
	}
	private, err := ecdh.X25519().NewPrivateKey(rawPrivate)
	if err != nil {
		return errors.New("reality_private_key: must be a 32-byte X25519 key")
	}
	public, err := base64.RawURLEncoding.DecodeString(x.RealityPublicKey)
	if err != nil || len(public) != 32 {
		return errors.New("reality_public_key: must be a 32-byte X25519 key in unpadded base64url")
	}
	if !bytes.Equal(private.PublicKey().Bytes(), public) {
		return errors.New("reality_public_key: does not belong to reality_private_key")
	}

	if len(x.RealityShortIDs) == 0 {
		return errors.New("reality_short_ids: at least one short id is required")
	}
	for i, id := range x.RealityShortIDs {
		if _, err := hex.DecodeString(id); err != nil || len(id) > 16 {
			return fmt.Errorf("reality_short_ids[%d]: must be at most 16 hex digits of even length", i)
		}
	}
	if len(x.SNIPool) == 0 {
		return errors.New("sni_pool: reality requires at least one server name")
	}
	return pqcrypto.CheckMLDSA65(x.RealityMLDSA65Seed, x.RealityMLDSA65Verify)
}

func (x *xrayInbound) path() string {
	if x.transport.Server.Path == "" {
		return "/"
	}
	return x.transport.Server.Path
}

func (x *xrayInbound) alpn() []string {
	switch x.Network {
	case networkWS, networkHTTPUpgrade:
		// Upgrades need HTTP/1.1.
		return []string{"http/1.1"}
	case networkGRPC:
		return []string{"h2"} // gRPC exists only on HTTP/2
	}
	return []string{"h2", "http/1.1"}
}

// renderServer renders the complete Xray inbound object. It leaves out "listen": the default of
// Xray accepts IPv4 and IPv6 on one socket, and unlike "::" it also works if the kernel has no IPv6.
func (x *xrayInbound) renderServer(protocolID string, settings map[string]any) ([]byte, error) {
	inbound := map[string]any{
		"tag":            x.Tag,
		"port":           x.ListenPort,
		"protocol":       protocolID,
		"settings":       settings,
		"streamSettings": x.serverStream(),
	}
	if sniffing := x.Sniffing.render(); sniffing != nil {
		inbound["sniffing"] = sniffing
	}
	return json.Marshal(inbound)
}

func (x *xrayInbound) serverStream() map[string]any {
	stream := map[string]any{"network": x.Network, "security": x.Security}
	server := x.transport.Server

	switch x.Network {
	case networkWS:
		ws := map[string]any{"path": x.path()}
		if server.Host != "" {
			ws["host"] = server.Host
		}
		stream["wsSettings"] = ws
	case networkHTTPUpgrade:
		upgrade := map[string]any{"path": x.path()}
		if server.Host != "" {
			upgrade["host"] = server.Host
		}
		stream["httpupgradeSettings"] = upgrade
	case networkGRPC:
		// The server takes any authority, so only clients get it.
		stream["grpcSettings"] = map[string]any{"serviceName": server.ServiceName, "multiMode": server.MultiMode}
	case networkKCP:
		stream["kcpSettings"] = server.kcpSettings()
	case networkXHTTP:
		xhttp := map[string]any{"path": x.path(), "mode": xhttpModeStreamOne}
		if server.Host != "" {
			xhttp["host"] = server.Host
		}
		if server.XPaddingBytes != nil {
			xhttp["xPaddingBytes"] = server.XPaddingBytes
		}
		if server.NoSSEHeader {
			xhttp["noSSEHeader"] = true
		}
		if server.SCMaxEachPostBytes != nil {
			xhttp["scMaxEachPostBytes"] = server.SCMaxEachPostBytes
		}
		stream["xhttpSettings"] = xhttp
	}

	switch x.Security {
	case securityReality:
		reality := map[string]any{
			"show":        false,
			"target":      x.RealityTarget,
			"xver":        x.RealityXver,
			"serverNames": x.SNIPool,
			"privateKey":  x.RealityPrivateKey,
			"shortIds":    x.RealityShortIDs,
		}
		if x.RealityMLDSA65Seed != "" {
			reality["mldsa65Seed"] = x.RealityMLDSA65Seed
		}
		stream["realitySettings"] = reality
	case securityTLS:
		certs := make([]map[string]any, 0, len(x.certificates))
		for _, c := range x.certificates {
			certs = append(certs, map[string]any{
				"certificateFile": c.CertificateFile,
				"keyFile":         c.KeyFile,
			})
		}
		stream["tlsSettings"] = map[string]any{"alpn": x.alpn(), "certificates": certs}
	}
	return stream
}

// clientEndpoint contains every value a client needs, independent of format.
type clientEndpoint struct {
	inbound  *xrayInbound
	tag      string
	remark   string
	address  string
	port     int
	sni      string
	shortID  string
	httpHost string
	extra    map[string]any
}

// newClientEndpoint resolves a host. The seed selects the SNI and short ID, so
// a given user always receives the same configuration.
func newClientEndpoint(x *xrayInbound, host Host, seed string) (*clientEndpoint, error) {
	isFQDN, err := checkClientHost(host)
	if err != nil {
		return nil, err
	}
	if x.Network == networkKCP {
		if err := checkUDPClientHost(host); err != nil {
			return nil, err
		}
	}
	c := &clientEndpoint{
		inbound: x,
		tag:     clientTag(host),
		remark:  DisplayName(host.Name),
		address: host.Domain,
		port:    host.Port,
	}

	if host.PlainHTTP {
		if x.Network != networkWS && x.Network != networkXHTTP || x.Security != securityTLS {
			return nil, errors.New("host: only ws and xhttp inbounds with tls can be offered over plain HTTP")
		}
		plain := *x // the inbound of the caller stays unchanged
		plain.Security = securityNone
		c.inbound, x = &plain, &plain
	}

	seed += "|" + host.Domain
	switch {
	case len(x.SNIPool) > 0:
		c.sni = pick(x.SNIPool, seed)
	case isFQDN:
		c.sni = host.Domain
	case x.Security == securityNone && !host.PlainHTTP:
		// No TLS, hence no name to check. The HTTP transports then send the address as Host.
	default:
		return nil, errors.New("host domain: tls without sni_pool requires an FQDN")
	}
	if x.Security == securityReality {
		c.shortID = pick(x.RealityShortIDs, seed)
	}

	c.httpHost = x.transport.Server.Host
	if (x.Network == networkWS || x.Network == networkHTTPUpgrade) && c.httpHost == "" {
		c.httpHost = c.sni
	}
	if x.Network == networkXHTTP {
		c.extra = map[string]any{}
		if p := x.transport.Client.XPaddingBytes; p != nil {
			c.extra["xPaddingBytes"] = p
		} else if p := x.transport.Server.XPaddingBytes; p != nil {
			// Without this the client default could fall outside the server range.
			c.extra["xPaddingBytes"] = p
		}
		if m := x.transport.Client.xmux(); m != nil {
			c.extra["xmux"] = m
		}
	}
	return c, nil
}

// pathAndHost returns the client settings of WebSocket and HTTPUpgrade. The host is missing only
// for an IP address without TLS.
func (c *clientEndpoint) pathAndHost() map[string]any {
	out := map[string]any{"path": c.inbound.path()}
	if c.httpHost != "" {
		out["host"] = c.httpHost
	}
	return out
}

// grpcMode returns the name of the gRPC mode in share links.
func (s serverTransport) grpcMode() string {
	if s.MultiMode {
		return "multi"
	}
	return "gun"
}

func (c *clientEndpoint) stream() map[string]any {
	x := c.inbound
	stream := map[string]any{"network": x.Network, "security": x.Security}

	switch x.Network {
	case networkWS:
		stream["wsSettings"] = c.pathAndHost()
	case networkHTTPUpgrade:
		stream["httpupgradeSettings"] = c.pathAndHost()
	case networkGRPC:
		server := x.transport.Server
		grpc := map[string]any{"serviceName": server.ServiceName, "multiMode": server.MultiMode}
		if server.Authority != "" {
			grpc["authority"] = server.Authority
		}
		stream["grpcSettings"] = grpc
	case networkKCP:
		stream["kcpSettings"] = x.transport.Server.kcpSettings()
	case networkXHTTP:
		xhttp := map[string]any{"path": x.path(), "mode": xhttpModeStreamOne}
		if c.httpHost != "" {
			xhttp["host"] = c.httpHost
		}
		if len(c.extra) > 0 {
			xhttp["extra"] = c.extra
		}
		stream["xhttpSettings"] = xhttp
	}

	switch x.Security {
	case securityReality:
		reality := map[string]any{
			"serverName":  c.sni,
			"fingerprint": x.RealityFingerprint,
			"publicKey":   x.RealityPublicKey,
			"shortId":     c.shortID,
		}
		if x.RealitySpiderX != "" {
			reality["spiderX"] = x.RealitySpiderX
		}
		if x.RealityMLDSA65Verify != "" {
			reality["mldsa65Verify"] = x.RealityMLDSA65Verify
		}
		stream["realitySettings"] = reality
	case securityTLS:
		stream["tlsSettings"] = map[string]any{
			"serverName":  c.sni,
			"fingerprint": x.RealityFingerprint,
			"alpn":        x.alpn(),
		}
	}
	return stream
}

// query returns the share-link parameters common to all protocols.
func (c *clientEndpoint) query() (url.Values, error) {
	x := c.inbound
	q := url.Values{}
	q.Set("type", x.Network)
	q.Set("security", x.Security)
	if x.Security != securityNone {
		q.Set("sni", c.sni)
		q.Set("fp", x.RealityFingerprint)
	}

	switch x.Security {
	case securityReality:
		q.Set("pbk", x.RealityPublicKey)
		q.Set("sid", c.shortID)
		if x.RealitySpiderX != "" {
			q.Set("spx", x.RealitySpiderX)
		}
		if x.RealityMLDSA65Verify != "" {
			q.Set("pqv", x.RealityMLDSA65Verify)
		}
	case securityTLS:
		q.Set("alpn", strings.Join(x.alpn(), ","))
	}

	switch server := x.transport.Server; x.Network {
	case networkWS, networkHTTPUpgrade, networkXHTTP:
		q.Set("path", x.path())
		if c.httpHost != "" {
			q.Set("host", c.httpHost)
		}
	case networkGRPC:
		q.Set("serviceName", server.ServiceName)
		q.Set("mode", server.grpcMode())
		if server.Authority != "" {
			q.Set("authority", server.Authority)
		}
	case networkKCP:
		q.Set("headerType", server.kcpHeader())
		if server.Seed != "" {
			q.Set("seed", server.Seed)
		}
	}
	if x.Network == networkXHTTP {
		q.Set("mode", xhttpModeStreamOne)
		if len(c.extra) > 0 {
			extra, err := json.Marshal(c.extra)
			if err != nil {
				return nil, err
			}
			q.Set("extra", string(extra))
		}
	}
	return q, nil
}

// render produces the requested format. credential is the userinfo part of the
// share link, settings the Xray outbound settings.
func (c *clientEndpoint) render(
	protocolID string, format SubFormat, credential string, settings map[string]any, extraQuery map[string]string,
) (*ClientOutbound, error) {
	out := &ClientOutbound{Format: format, Protocol: protocolID, Tag: c.tag}
	switch format {
	case SubFormatXray:
		raw, err := json.Marshal(map[string]any{
			"tag":            c.tag,
			"protocol":       protocolID,
			"settings":       settings,
			"streamSettings": c.stream(),
		})
		if err != nil {
			return nil, err
		}
		out.JSON = raw
	case SubFormatURI:
		q, err := c.query()
		if err != nil {
			return nil, err
		}
		for k, v := range extraQuery {
			q.Set(k, v)
		}
		out.URI = protocolID + "://" + escapeComponent(credential) +
			"@" + net.JoinHostPort(c.address, strconv.Itoa(c.port)) +
			"?" + strings.ReplaceAll(q.Encode(), "+", "%20") +
			"#" + escapeComponent(c.remark)
	default:
		return nil, fmt.Errorf("%s: %w: %q", protocolID, ErrUnsupportedFormat, format)
	}
	return out, nil
}

// sortedUsers returns users ordered by email and rejects unusable labels.
func sortedUsers(users []UserCredential) ([]UserCredential, error) {
	sorted := slices.Clone(users)
	slices.SortFunc(sorted, func(a, b UserCredential) int { return strings.Compare(a.Email, b.Email) })
	for i, u := range sorted {
		if u.Email == "" {
			return nil, errors.New("user email must not be empty")
		}
		if i > 0 && sorted[i-1].Email == u.Email {
			return nil, fmt.Errorf("duplicate user email %q", u.Email)
		}
	}
	return sorted, nil
}

// escapeComponent percent-encodes s for any URI position. Spaces become %20
// because not every client decodes "+".
func escapeComponent(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

func pick(pool []string, seed string) string {
	return pool[int(hash32(seed)%uint32(len(pool)))]
}

func validPort(p int) bool { return p >= 1 && p <= 65535 }

func validHTTPPath(p string) bool {
	return strings.HasPrefix(p, "/") && !strings.ContainsFunc(p, func(r rune) bool {
		return r == '#' || unicode.IsSpace(r) || unicode.IsControl(r)
	})
}

var (
	fqdnPattern = regexp.MustCompile(
		`^([A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.)+[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	numericPattern = regexp.MustCompile(`^[0-9]+$`)
)

// IsFQDN reports whether s is an RFC 1123 host name of at least two labels.
// IP addresses, wildcards, and names with a numeric top-level label are not.
func IsFQDN(s string) bool {
	if len(s) > 253 || !fqdnPattern.MatchString(s) {
		return false
	}
	return !numericPattern.MatchString(s[strings.LastIndexByte(s, '.')+1:])
}

// validTarget accepts host:port where host is an FQDN, an IP, or localhost.
func validTarget(target string) bool {
	host, portText, err := net.SplitHostPort(target)
	if err != nil {
		return false
	}
	port, err := strconv.Atoi(portText)
	if err != nil || !validPort(port) {
		return false
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return true
	}
	return host == "localhost" || IsFQDN(host)
}
