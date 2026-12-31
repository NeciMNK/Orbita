package protocol

import (
	"bytes"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

const (
	wireguardID = "wireguard"

	wgDefaultMTU  = 1420
	wgDefaultPool = "10.0.0.0/8"
	wgDefaultDNS  = "1.1.1.1"
	// wgKeepalive keeps NAT mappings of clients open; 25 seconds suits common routers.
	wgKeepalive = 25
)

// wgAllTraffic routes everything into the tunnel. IPv6 is included although clients
// have only an IPv4 address: otherwise it would bypass the tunnel and leak.
var wgAllTraffic = []string{"0.0.0.0/0", "::/0"}

// WireGuard is the driver for WireGuard on Xray-core. The data model has no WireGuard
// keys, so key and tunnel address of a user are derived from the credential. The
// rendered peers carry no user label, so traffic is not counted per user.
type WireGuard struct{ detachedRuntime }

var _ ProtocolDriver = WireGuard{}

// NewWireGuard returns the WireGuard driver.
func NewWireGuard() WireGuard { return WireGuard{} }

// ID implements ProtocolDriver.
func (WireGuard) ID() string { return wireguardID }

// DisplayName implements ProtocolDriver.
func (WireGuard) DisplayName() string { return "WireGuard" }

// RuntimeKind implements ProtocolDriver.
func (WireGuard) RuntimeKind() RuntimeKind { return RuntimeXrayNative }

// wgSettingsProperties are the settings shared by WireGuard and AmneziaWG, without
// the enclosing braces.
const wgSettingsProperties = `
        "private_key": {
          "type": "string", "title": "Server private key", "writeOnly": true,
          "description": "Base64, as printed by wg genkey", "pattern": "^[A-Za-z0-9+/]{43}=$"
        },
        "mtu": {"type": "integer", "title": "MTU", "minimum": 1280, "maximum": 1500, "default": 1420},
        "address_pool": {
          "type": "string", "title": "User address pool", "default": "10.0.0.0/8",
          "description": "IPv4 network from /8 to /16. Large pools avoid address collisions between users"
        },
        "dns": {
          "type": "array", "title": "Client DNS servers", "description": "Default: 1.1.1.1",
          "items": {"type": "string", "minLength": 2}
        },
        "peers": {
          "type": "array", "title": "Static peers",
          "description": "Devices that are always admitted, in addition to the users",
          "items": {
            "type": "object",
            "additionalProperties": false,
            "required": ["public_key", "allowed_ips"],
            "properties": {
              "public_key": {"type": "string", "title": "Public key", "pattern": "^[A-Za-z0-9+/]{43}=$"},
              "preshared_key": {"type": "string", "title": "Preshared key", "writeOnly": true, "pattern": "^[A-Za-z0-9+/]{43}=$"},
              "allowed_ips": {
                "type": "array", "title": "Allowed networks", "minItems": 1,
                "description": "CIDR notation, outside of the user address pool",
                "items": {"type": "string", "pattern": "/[0-9]{1,3}$"}
              }
            }
          }
        }`

// SettingsJSONSchema implements ProtocolDriver.
func (WireGuard) SettingsJSONSchema() []byte {
	return plainInboundSchema("WireGuard inbound", "Traffic is not counted per user.",
		securityNone, udpOnly, "{"+wgSettingsProperties+"}", "private_key")
}

type wgSettings struct {
	PrivateKey  string         `json:"private_key"`
	MTU         int            `json:"mtu"`
	AddressPool string         `json:"address_pool"`
	DNS         []string       `json:"dns"`
	Peers       []wgStaticPeer `json:"peers"`
}

type wgStaticPeer struct {
	PublicKey    string   `json:"public_key"`
	PresharedKey string   `json:"preshared_key"`
	AllowedIPs   []string `json:"allowed_ips"`
}

// wgServer is a validated tunnel configuration with defaults applied.
type wgServer struct {
	wgSettings
	purpose string // separates the derived keys of WireGuard and AmneziaWG
	key     *ecdh.PrivateKey
	pool    netip.Prefix
}

// newWGServer validates the settings common to WireGuard and AmneziaWG. Error
// messages never contain private keys.
func newWGServer(settings wgSettings, purpose string) (*wgServer, error) {
	s := &wgServer{wgSettings: settings, purpose: purpose}
	raw, ok := decodeKey(settings.PrivateKey, 32)
	if !ok {
		return nil, errors.New("settings.private_key: must be the base64 of a 32-byte key")
	}
	var err error
	if s.key, err = ecdh.X25519().NewPrivateKey(raw); err != nil {
		return nil, errors.New("settings.private_key: must be an X25519 key")
	}
	if s.MTU == 0 {
		s.MTU = wgDefaultMTU
	}
	if s.MTU < 1280 || s.MTU > 1500 {
		return nil, fmt.Errorf("settings.mtu: %d is not in 1280-1500", s.MTU)
	}
	if s.AddressPool == "" {
		s.AddressPool = wgDefaultPool
	}
	s.pool, err = netip.ParsePrefix(s.AddressPool)
	if err != nil || !s.pool.Addr().Is4() || s.pool.Bits() < 8 || s.pool.Bits() > 16 || s.pool != s.pool.Masked() {
		return nil, fmt.Errorf("settings.address_pool: %q is not an IPv4 network from /8 to /16", s.AddressPool)
	}
	if len(s.DNS) == 0 {
		s.DNS = []string{wgDefaultDNS}
	}
	for i, server := range s.DNS {
		if addr, err := netip.ParseAddr(server); err != nil || addr.Zone() != "" {
			return nil, fmt.Errorf("settings.dns[%d]: %q is not an IP address", i, server)
		}
	}
	if err := s.checkPeers(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *wgServer) checkPeers() error {
	keys := map[string]bool{publicKeyText(s.key): true}
	var networks []netip.Prefix
	for i, p := range s.Peers {
		if _, ok := decodeKey(p.PublicKey, 32); !ok {
			return fmt.Errorf("settings.peers[%d].public_key: must be the base64 of a 32-byte key", i)
		}
		if keys[p.PublicKey] {
			return fmt.Errorf("settings.peers[%d].public_key: already used by the server or another peer", i)
		}
		keys[p.PublicKey] = true
		if _, ok := decodeKey(p.PresharedKey, 32); p.PresharedKey != "" && !ok {
			return fmt.Errorf("settings.peers[%d].preshared_key: must be the base64 of a 32-byte key", i)
		}
		if len(p.AllowedIPs) == 0 {
			return fmt.Errorf("settings.peers[%d].allowed_ips: must not be empty", i)
		}
		for _, text := range p.AllowedIPs {
			network, err := netip.ParsePrefix(text)
			if err != nil || network != network.Masked() {
				return fmt.Errorf("settings.peers[%d].allowed_ips: %q is not a network in CIDR notation", i, text)
			}
			// WireGuard hands an address to the last peer that claims it. An overlap would
			// therefore take the traffic away from a user or another peer.
			if network.Overlaps(s.pool) {
				return fmt.Errorf("settings.peers[%d].allowed_ips: %s overlaps the address pool", i, network)
			}
			for _, other := range networks {
				if network.Overlaps(other) {
					return fmt.Errorf("settings.peers[%d].allowed_ips: %s overlaps another entry", i, network)
				}
			}
			networks = append(networks, network)
		}
	}
	return nil
}

func publicKeyText(key *ecdh.PrivateKey) string {
	return base64.StdEncoding.EncodeToString(key.PublicKey().Bytes())
}

// poolAddr returns the address at an offset from the start of the pool. Offset 1 is
// the server.
func (s *wgServer) poolAddr(offset uint32) netip.Addr {
	base := s.pool.Addr().As4()
	var out [4]byte
	binary.BigEndian.PutUint32(out[:], binary.BigEndian.Uint32(base[:])+offset)
	return netip.AddrFrom4(out)
}

// wgClient is the tunnel identity of one user.
type wgClient struct {
	key     *ecdh.PrivateKey
	address netip.Addr
}

func (c wgClient) privateKey() string { return base64.StdEncoding.EncodeToString(c.key.Bytes()) }

// client derives the identity of a user. A password that already is a WireGuard key
// is used as the private key, so that imported users keep theirs.
func (s *wgServer) client(u UserCredential) (wgClient, error) {
	raw, ok := decodeKey(u.Password, 32)
	if !ok {
		secret, err := trojanPassword(u)
		if err != nil {
			return wgClient{}, err
		}
		raw = deriveKey(s.key.Bytes(), s.purpose, secret)
		// Clamp as RFC 7748 requires; some tools refuse unclamped keys.
		raw[0] &= 248
		raw[31] = raw[31]&127 | 64
	}
	key, err := ecdh.X25519().NewPrivateKey(raw)
	if err != nil {
		return wgClient{}, errors.New("user key is not a valid X25519 key")
	}
	// Skip the network address, the server and the broadcast address.
	size := uint64(1) << (32 - s.pool.Bits())
	hash := binary.BigEndian.Uint64(deriveKey(key.PublicKey().Bytes(), "tunnel-address", s.AddressPool))
	return wgClient{key: key, address: s.poolAddr(uint32(2 + hash%(size-3)))}, nil
}

// wgPeer is a peer in the form that both server renderings need.
type wgPeer struct {
	publicKey, presharedKey string
	allowedIPs              []string
}

// peers returns the static peers followed by the users ordered by email.
func (s *wgServer) peers(users []UserCredential) ([]wgPeer, error) {
	sorted, err := sortedUsers(users)
	if err != nil {
		return nil, err
	}
	out := make([]wgPeer, 0, len(s.Peers)+len(sorted))
	keys := map[string]bool{publicKeyText(s.key): true}
	for _, p := range s.Peers {
		keys[p.PublicKey] = true
		out = append(out, wgPeer{p.PublicKey, p.PresharedKey, p.AllowedIPs})
	}
	owners := make(map[netip.Addr]string, len(sorted))
	for _, u := range sorted {
		c, err := s.client(u)
		if err != nil {
			return nil, fmt.Errorf("user %q: %w", u.Email, err)
		}
		public := publicKeyText(c.key)
		if keys[public] {
			return nil, fmt.Errorf("user %q: key is already in use", u.Email)
		}
		keys[public] = true
		// Fail instead of rendering a duplicate, which would silently send the traffic of
		// one user to the other. A different pool gives everybody a new address.
		if other, taken := owners[c.address]; taken {
			return nil, fmt.Errorf("users %q and %q get the same tunnel address, choose a larger or different settings.address_pool",
				other, u.Email)
		}
		owners[c.address] = u.Email
		out = append(out, wgPeer{publicKey: public, allowedIPs: []string{c.address.String() + "/32"}})
	}
	return out, nil
}

// clientConfig renders a wg-quick file for a user. extra holds additional lines of the
// [Interface] section. Names are left out, as a line break in one could inject options.
func (s *wgServer) clientConfig(host Host, c wgClient, extra string) string {
	return "[Interface]\n" +
		"PrivateKey = " + c.privateKey() + "\n" +
		"Address = " + c.address.String() + "/32\n" +
		"DNS = " + strings.Join(s.DNS, ", ") + "\n" +
		"MTU = " + strconv.Itoa(s.MTU) + "\n" + extra +
		"\n[Peer]\n" +
		"PublicKey = " + publicKeyText(s.key) + "\n" +
		"AllowedIPs = " + strings.Join(wgAllTraffic, ", ") + "\n" +
		"Endpoint = " + net.JoinHostPort(host.Domain, strconv.Itoa(host.Port)) + "\n" +
		"PersistentKeepalive = " + strconv.Itoa(wgKeepalive) + "\n"
}

// serverConfig renders a wg-quick file for the server; extra is as in clientConfig.
func (s *wgServer) serverConfig(listenPort int, users []UserCredential, extra string) ([]byte, error) {
	peers, err := s.peers(users)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "[Interface]\nPrivateKey = %s\nAddress = %s/%d\nListenPort = %d\nMTU = %d\n%s",
		s.PrivateKey, s.poolAddr(1), s.pool.Bits(), listenPort, s.MTU, extra)
	for _, p := range peers {
		fmt.Fprintf(&b, "\n[Peer]\nPublicKey = %s\n", p.publicKey)
		if p.presharedKey != "" {
			fmt.Fprintf(&b, "PresharedKey = %s\n", p.presharedKey)
		}
		fmt.Fprintf(&b, "AllowedIPs = %s\n", strings.Join(p.allowedIPs, ", "))
	}
	return b.Bytes(), nil
}

func checkWireGuard(in Inbound) (*wgServer, error) {
	var settings wgSettings
	if err := checkPlainInbound(in, wireguardID, securityNone, udpOnly, &settings); err != nil {
		return nil, fmt.Errorf("wireguard: %w", err)
	}
	s, err := newWGServer(settings, wireguardID)
	if err != nil {
		return nil, fmt.Errorf("wireguard: %w", err)
	}
	return s, nil
}

// ValidateInbound implements ProtocolDriver.
func (WireGuard) ValidateInbound(cfg json.RawMessage) error {
	in, err := decodeInbound(cfg)
	if err != nil {
		return fmt.Errorf("wireguard: %w", err)
	}
	_, err = checkWireGuard(in)
	return err
}

// RenderServerConfig implements ProtocolDriver. It returns one Xray inbound object.
func (WireGuard) RenderServerConfig(in Inbound, users []UserCredential) ([]byte, error) {
	s, err := checkWireGuard(in)
	if err != nil {
		return nil, err
	}
	all, err := s.peers(users)
	if err != nil {
		return nil, fmt.Errorf("wireguard: %w", err)
	}
	peers := make([]map[string]any, 0, len(all))
	for _, p := range all {
		peer := map[string]any{"publicKey": p.publicKey, "allowedIPs": p.allowedIPs}
		if p.presharedKey != "" {
			peer["preSharedKey"] = p.presharedKey
		}
		peers = append(peers, peer)
	}
	return json.Marshal(map[string]any{
		"tag": in.Tag, "port": in.ListenPort, "protocol": wireguardID,
		"settings": map[string]any{
			"secretKey": s.PrivateKey, "address": []string{s.poolAddr(1).String()}, "peers": peers, "mtu": s.MTU,
		},
	})
}

// RenderClient implements ProtocolDriver for the xray, uri and wgconf formats.
func (WireGuard) RenderClient(host Host, user UserCredential, format SubFormat) (*ClientOutbound, error) {
	s, err := checkWireGuard(host.Inbound)
	if err != nil {
		return nil, err
	}
	if err := checkUDPClientHost(host); err != nil {
		return nil, fmt.Errorf("wireguard: %w", err)
	}
	c, err := s.client(user)
	if err != nil {
		return nil, fmt.Errorf("wireguard: %w", err)
	}
	endpoint := net.JoinHostPort(host.Domain, strconv.Itoa(host.Port))
	out := &ClientOutbound{Format: format, Protocol: wireguardID, Tag: clientTag(host)}
	switch format {
	case SubFormatXray:
		return jsonOutbound(wireguardID, out.Tag, map[string]any{
			"protocol": wireguardID,
			"settings": map[string]any{
				"secretKey": c.privateKey(),
				"address":   []string{c.address.String() + "/32"},
				"mtu":       s.MTU,
				"peers": []any{map[string]any{
					"publicKey": publicKeyText(s.key), "endpoint": endpoint,
					"keepAlive": wgKeepalive, "allowedIPs": wgAllTraffic,
				}},
			},
		})
	case SubFormatURI:
		q := url.Values{}
		q.Set("publickey", publicKeyText(s.key))
		q.Set("address", c.address.String()+"/32")
		q.Set("mtu", strconv.Itoa(s.MTU))
		out.URI = "wireguard://" + escapeComponent(c.privateKey()) + "@" + endpoint + "?" + q.Encode() +
			"#" + escapeComponent(DisplayName(host.Name))
	case SubFormatWGConf:
		out.Config = s.clientConfig(host, c, "")
	default:
		return nil, unsupportedFormat(wireguardID, format)
	}
	return out, nil
}
