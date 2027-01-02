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
	networkTCP   = "tcp"
	networkRaw   = "raw" // newer upstream name for tcp
	networkWS    = "ws"
	networkXHTTP = "xhttp"

	securityTLS     = "tls"
	securityReality = "reality"

	xhttpModeStreamOne = "stream-one"
	defaultFingerprint = "firefox"
)

var fingerprints = []string{
	"chrome", "firefox", "safari", "ios", "android", "edge", "360", "qq", "random", "randomized",
}

// sniffers are the values that Xray accepts in sniffing.destOverride.
var sniffers = []string{"http", "tls", "quic", "fakedns"}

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
	if s := in.Sniffing; s != nil {
		for i, name := range s.DestOverride {
			if !slices.Contains(sniffers, name) {
				return nil, fmt.Errorf("sniffing.dest_override[%d]: unknown protocol %q", i, name)
			}
		}
	}
	if err := decodeOptional(in.TransportParams, &x.transport); err != nil {
		return nil, fmt.Errorf("transport_params: %w", err)
	}
	var settings xraySettings
	if err := decodeOptional(in.Settings, &settings); err != nil {
		return nil, fmt.Errorf("settings: %w", err)
	}
	x.certificates = settings.Certificates

	if err := x.checkTransport(); err != nil {
		return nil, err
	}
	if err := x.checkSecurity(); err != nil {
		return nil, err
	}
	return x, nil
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
	case networkXHTTP:
		if err := checkXHTTP(server, client); err != nil {
			return err
		}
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
		if x.Network == networkWS {
			return errors.New("security: reality is not supported on ws")
		}
		if len(x.certificates) > 0 {
			return errors.New("settings.certificates: only allowed with tls")
		}
		if err := x.checkReality(); err != nil {
			return err
		}
	case securityTLS:
		if x.Network == networkWS && len(x.SNIPool) > 0 {
			return errors.New("sni_pool: must be empty for ws with tls")
		}
		if len(x.certificates) == 0 {
			return errors.New("settings.certificates: tls requires at least one certificate")
		}
		for i, c := range x.certificates {
			if !path.IsAbs(c.CertificateFile) || !path.IsAbs(c.KeyFile) {
				return fmt.Errorf("settings.certificates[%d]: certificate_file and key_file must be absolute paths", i)
			}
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
	if x.Network == networkWS {
		// WebSocket upgrades need HTTP/1.1.
		return []string{"http/1.1"}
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
	if s := x.Sniffing; s != nil && s.Enabled {
		inbound["sniffing"] = map[string]any{"enabled": true, "destOverride": append([]string{}, s.DestOverride...)}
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
	default:
		return nil, errors.New("host domain: tls without sni_pool requires an FQDN")
	}
	if x.Security == securityReality {
		c.shortID = pick(x.RealityShortIDs, seed)
	}

	c.httpHost = x.transport.Server.Host
	if x.Network == networkWS && c.httpHost == "" {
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

func (c *clientEndpoint) stream() map[string]any {
	x := c.inbound
	stream := map[string]any{"network": x.Network, "security": x.Security}

	switch x.Network {
	case networkWS:
		stream["wsSettings"] = map[string]any{"path": x.path(), "host": c.httpHost}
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
	if x.Security != securityNone { // see Host.PlainHTTP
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

	if x.Network != networkTCP {
		q.Set("path", x.path())
		if c.httpHost != "" {
			q.Set("host", c.httpHost)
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
