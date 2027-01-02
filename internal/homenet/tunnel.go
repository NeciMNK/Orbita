package homenet

// This file holds the tunnel parameters and their rendering: WireGuard as an Xray
// outbound, OpenVPN and L2TP/IPsec as configuration files for the node.

import (
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/NeciMNK/orbita/internal/protocol"
)

const (
	defaultMTU = 1420
	minMTU     = 1280
	maxMTU     = 1500
	// keepAliveSeconds keeps the NAT mapping of either side open.
	keepAliveSeconds = 25
	maxSecretLength  = 128
	maxPEMLength     = 32 << 10
)

// TunnelConfig holds the parameters of a tunnel. Only the fields of the chosen
// TunnelType may be set.
type TunnelConfig struct {
	// Endpoint is the home side: host:port, or only a host for L2TP/IPsec, whose ports are
	// fixed.
	Endpoint string `json:"endpoint"`

	// WireGuard. PrivateKey and PresharedKey are credentials.
	PrivateKey    string   `json:"private_key,omitempty"`
	PublicKey     string   `json:"public_key,omitempty"` // derived from PrivateKey, for the home router
	PeerPublicKey string   `json:"peer_public_key,omitempty"`
	PresharedKey  string   `json:"preshared_key,omitempty"`
	Addresses     []string `json:"addresses,omitempty"` // of the node inside the tunnel, in CIDR notation
	MTU           int      `json:"mtu,omitempty"`

	// OpenVPN. ClientKeyPEM is a credential.
	Transport     string `json:"transport,omitempty"` // "udp" or "tcp"
	CAPEM         string `json:"ca_pem,omitempty"`
	ClientCertPEM string `json:"client_cert_pem,omitempty"`
	ClientKeyPEM  string `json:"client_key_pem,omitempty"`

	// L2TP/IPsec and IKEv2/IPsec. Password and IPsecPSK are credentials.
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	IPsecPSK string `json:"ipsec_psk,omitempty"`
	LocalID  string `json:"local_id,omitempty"`  // optional IKEv2 leftid
	RemoteID string `json:"remote_id,omitempty"` // optional IKEv2 rightid
}

// redacted returns a copy without credentials.
func (c TunnelConfig) redacted() TunnelConfig {
	c.PrivateKey, c.PresharedKey, c.ClientKeyPEM, c.Password, c.IPsecPSK = "", "", "", "", ""
	return c
}

// normalize validates the parameters for a tunnel type and fills in defaults. Error
// messages name the field but never quote a credential.
func (c TunnelConfig) normalize(kind TunnelType) (TunnelConfig, error) {
	wireGuard := c.PrivateKey != "" || c.PeerPublicKey != "" || c.PresharedKey != "" || len(c.Addresses) > 0 || c.MTU != 0
	openVPN := c.Transport != "" || c.CAPEM != "" || c.ClientCertPEM != "" || c.ClientKeyPEM != ""
	l2tpCreds := c.Username != "" || c.Password != ""
	ipsecPSK := c.IPsecPSK != ""
	ikev2IDs := c.LocalID != "" || c.RemoteID != ""
	c.PublicKey = "" // read-only

	// Refuse foreign fields instead of ignoring them, or a credential would be stored
	// that nobody expects there.
	var foreign bool
	var err error
	switch kind {
	case TunnelWireGuard:
		foreign = openVPN || l2tpCreds || ipsecPSK || ikev2IDs
		c, err = c.normalizeWireGuard()
	case TunnelOpenVPN:
		foreign = wireGuard || l2tpCreds || ipsecPSK || ikev2IDs
		c, err = c.normalizeOpenVPN()
	case TunnelL2TPIPsec:
		foreign = wireGuard || openVPN || ikev2IDs
		err = c.checkL2TP()
	case TunnelIKEv2IPsec:
		foreign = wireGuard || openVPN || l2tpCreds
		err = c.checkIKEv2()
	default:
		return TunnelConfig{}, errors.New("tunnel_type must be wireguard, openvpn, l2tp_ipsec or ikev2_ipsec")
	}
	if foreign {
		return TunnelConfig{}, fmt.Errorf("config contains fields that do not belong to %s", kind)
	}
	if err != nil {
		return TunnelConfig{}, fmt.Errorf("config: %w", err)
	}
	return c, nil
}

func (c TunnelConfig) normalizeWireGuard() (TunnelConfig, error) {
	if _, _, err := splitEndpoint(c.Endpoint); err != nil {
		return c, err
	}
	if _, err := decodeKey(c.PeerPublicKey); err != nil {
		return c, errors.New("peer_public_key must be a base64 WireGuard key")
	}
	if c.PresharedKey != "" {
		if _, err := decodeKey(c.PresharedKey); err != nil {
			return c, errors.New("preshared_key must be a base64 WireGuard key")
		}
	}
	if c.PrivateKey == "" {
		// Generating it here means that the key never has to be typed or sent.
		key, err := ecdh.X25519().GenerateKey(rand.Reader)
		if err != nil {
			return c, fmt.Errorf("generate key: %w", err)
		}
		c.PrivateKey = base64.StdEncoding.EncodeToString(key.Bytes())
	}
	raw, err := decodeKey(c.PrivateKey)
	if err != nil {
		return c, errors.New("private_key must be a base64 WireGuard key")
	}
	key, err := ecdh.X25519().NewPrivateKey(raw)
	if err != nil {
		return c, errors.New("private_key must be a base64 WireGuard key")
	}
	c.PublicKey = base64.StdEncoding.EncodeToString(key.PublicKey().Bytes())

	if len(c.Addresses) == 0 || len(c.Addresses) > 2 {
		return c, errors.New("addresses must contain one or two tunnel addresses")
	}
	c.Addresses = slices.Clone(c.Addresses) // the caller keeps its slice
	for i, text := range c.Addresses {
		prefix, err := netip.ParsePrefix(text)
		if err != nil {
			return c, errors.New("addresses must be in CIDR notation such as 10.9.0.2/32")
		}
		c.Addresses[i] = prefix.String()
	}
	if c.MTU == 0 {
		c.MTU = defaultMTU
	}
	if c.MTU < minMTU || c.MTU > maxMTU {
		return c, fmt.Errorf("mtu must be between %d and %d", minMTU, maxMTU)
	}
	return c, nil
}

func (c TunnelConfig) normalizeOpenVPN() (TunnelConfig, error) {
	if _, _, err := splitEndpoint(c.Endpoint); err != nil {
		return c, err
	}
	if c.Transport == "" {
		c.Transport = "udp"
	}
	if c.Transport != "udp" && c.Transport != "tcp" {
		return c, errors.New("transport must be udp or tcp")
	}
	for _, field := range []struct {
		name  string
		value *string
		kinds []string
	}{
		{"ca_pem", &c.CAPEM, []string{"CERTIFICATE"}},
		{"client_cert_pem", &c.ClientCertPEM, []string{"CERTIFICATE"}},
		{"client_key_pem", &c.ClientKeyPEM, []string{"PRIVATE KEY", "EC PRIVATE KEY", "RSA PRIVATE KEY"}},
	} {
		clean, err := cleanPEM(*field.value, field.kinds)
		if err != nil {
			return c, fmt.Errorf("%s must contain PEM blocks of type %s", field.name, field.kinds[0])
		}
		*field.value = clean
	}
	return c, nil
}

func (c TunnelConfig) checkL2TP() error {
	if !validHost(c.Endpoint) {
		return errors.New("endpoint must be a host name or IP address without a port")
	}
	for _, field := range []struct{ name, value string }{
		{"username", c.Username}, {"password", c.Password}, {"ipsec_psk", c.IPsecPSK},
	} {
		if !validSecret(field.value) {
			return fmt.Errorf("%s must be 1-%d printable ASCII characters without spaces, quotes, backslashes or #", field.name, maxSecretLength)
		}
	}
	return nil
}

func (c TunnelConfig) checkIKEv2() error {
	if !validHost(c.Endpoint) {
		return errors.New("endpoint must be a host name or IP address without a port")
	}
	if !validSecret(c.IPsecPSK) {
		return fmt.Errorf("ipsec_psk must be 1-%d printable ASCII characters without spaces, quotes, backslashes or #", maxSecretLength)
	}
	for _, field := range []struct{ name, value string }{
		{"local_id", c.LocalID}, {"remote_id", c.RemoteID},
	} {
		if field.value != "" && !validSecret(field.value) {
			return fmt.Errorf("%s must be 1-%d printable ASCII characters without spaces, quotes, backslashes or #", field.name, maxSecretLength)
		}
	}
	return nil
}

// validSecret limits values that are written into quoted strings of configuration files
// read by root. A quote or line break could add options such as a script to run.
func validSecret(s string) bool {
	return s != "" && len(s) <= maxSecretLength && !strings.ContainsFunc(s, func(r rune) bool {
		return r <= ' ' || r > '~' || strings.ContainsRune("\"'\\#`", r)
	})
}

// cleanPEM decodes the blocks and encodes them again, which drops everything around
// them. The result goes into an OpenVPN config, where other text would be options.
func cleanPEM(text string, kinds []string) (string, error) {
	if len(text) > maxPEMLength {
		return "", errors.New("too long")
	}
	var out strings.Builder
	for rest := []byte(text); ; {
		var block *pem.Block
		if block, rest = pem.Decode(rest); block == nil {
			break
		}
		if !slices.Contains(kinds, block.Type) {
			return "", errors.New("unexpected block type")
		}
		block.Headers = nil
		out.Write(pem.EncodeToMemory(block))
	}
	if out.Len() == 0 {
		return "", errors.New("no PEM block")
	}
	return out.String(), nil
}

func decodeKey(text string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(text)
	if err != nil || len(raw) != 32 {
		return nil, errors.New("not a WireGuard key")
	}
	return raw, nil
}

func validHost(host string) bool {
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Zone() == "" || protocol.IsFQDN(host)
}

// splitEndpoint parses host:port. Only plain hosts pass, as the parts are written into
// configuration files.
func splitEndpoint(endpoint string) (host, port string, err error) {
	host, port, err = net.SplitHostPort(endpoint)
	if err == nil {
		number, portErr := strconv.ParseUint(port, 10, 16)
		if portErr == nil && number != 0 && validHost(host) {
			return host, strconv.FormatUint(number, 10), nil
		}
	}
	return "", "", errors.New("endpoint must be a host name or IP address with a port")
}

// shortHash identifies a network in names that leave the panel. Internal IDs must not
// appear in outbound tags.
func shortHash(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:5])
}

// outboundTag has a fixed length, so that no tag is a prefix of another; Xray balancers
// select by prefix.
func (n HomeNetwork) outboundTag() string { return "home-" + shortHash(n.ID) }

// InterfaceName returns the device name of a tunnel that runs outside of Xray, or "" for
// WireGuard. It fits into the 15 characters that Linux allows.
func (n HomeNetwork) InterfaceName() string {
	if n.TunnelType == TunnelWireGuard {
		return ""
	}
	return "ohn-" + shortHash(n.ID)
}

// RoutingTable returns the dedicated Linux routing table number (28000..28999) used to
// isolate OpenVPN and L2TP home-network routes from the gateway host's main routing table.
// Returns 0 for WireGuard, which runs inside Xray without touching kernel routes.
func (n HomeNetwork) RoutingTable() int {
	if n.TunnelType == TunnelWireGuard {
		return 0
	}
	sum := sha256.Sum256([]byte(n.ID))
	slot := (int(sum[0])<<8 | int(sum[1])) % 1000
	return 28000 + slot
}

// outbound returns the Xray outbound that leads into the network.
func (n HomeNetwork) outbound() map[string]any {
	if n.TunnelType != TunnelWireGuard {
		return map[string]any{
			"tag": n.outboundTag(), "protocol": "freedom",
			// Binding to the device and marking packets with the network's routing table
			// keeps home-network routes out of the gateway's main routing table and ensures
			// traffic fails closed while the tunnel is down instead of leaking to the LAN.
			"streamSettings": map[string]any{"sockopt": map[string]any{
				"interface": n.InterfaceName(),
				"mark":      n.RoutingTable(),
			}},
		}
	}
	peer := map[string]any{
		"publicKey": n.Config.PeerPublicKey, "endpoint": n.Config.Endpoint,
		"allowedIPs": n.Subnets, "keepAlive": keepAliveSeconds,
	}
	if n.Config.PresharedKey != "" {
		peer["preSharedKey"] = n.Config.PresharedKey
	}
	return map[string]any{
		"tag": n.outboundTag(), "protocol": "wireguard",
		"settings": map[string]any{
			"secretKey": n.Config.PrivateKey, "address": n.Config.Addresses, "mtu": n.Config.MTU,
			"peers": []any{peer},
			// The kernel tunnel needs privileges and changes the routing table of the node.
			"noKernelTun": true,
		},
	}
}

// File is a configuration file for a node. It contains credentials and must be readable
// by root only.
type File struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// RenderFiles returns the files that set up a normalized tunnel on the node, for OpenVPN
// or for strongSwan, xl2tpd and pppd. WireGuard needs none, because Xray runs it. No file
// changes the default route: the node must stay reachable whatever the home side sends.
func (n HomeNetwork) RenderFiles() ([]File, error) {
	switch n.TunnelType {
	case TunnelWireGuard:
		return nil, nil
	case TunnelOpenVPN:
		file, err := n.renderOpenVPN()
		return []File{file}, err
	case TunnelL2TPIPsec:
		return n.renderL2TP(), nil
	case TunnelIKEv2IPsec:
		return n.renderIKEv2(), nil
	}
	return nil, fmt.Errorf("unknown tunnel type %q", n.TunnelType)
}

func (n HomeNetwork) renderOpenVPN() (File, error) {
	host, port, err := splitEndpoint(n.Config.Endpoint)
	if err != nil {
		return File{}, err
	}
	dev := n.InterfaceName()
	transport := n.Config.Transport
	if transport == "tcp" {
		transport = "tcp-client"
	}
	lines := []string{
		"client", "dev " + dev, "dev-type tun", "proto " + transport, "remote " + host + " " + port,
		"nobind", "persist-key", "persist-tun", "resolv-retry infinite",
		// Otherwise any client certificate of the same CA could pose as the server.
		"remote-cert-tls server",
		// Ignore routes pushed by the server, which could divert the traffic of the node.
		"route-nopull",
	}
	for _, p := range n.prefixes() {
		if p.Addr().Is4() {
			mask := net.IP(net.CIDRMask(p.Bits(), 32))
			lines = append(lines, fmt.Sprintf("route %s %s", p.Addr(), mask))
		} else {
			lines = append(lines, "route-ipv6 "+p.String())
		}
	}
	lines = append(lines,
		"<ca>", strings.TrimSpace(n.Config.CAPEM), "</ca>",
		"<cert>", strings.TrimSpace(n.Config.ClientCertPEM), "</cert>",
		"<key>", strings.TrimSpace(n.Config.ClientKeyPEM), "</key>")
	return File{Path: "/etc/openvpn/client/" + dev + ".conf", Content: strings.Join(lines, "\n") + "\n"}, nil
}

func (n HomeNetwork) renderL2TP() []File {
	dev, c, table := n.InterfaceName(), n.Config, n.RoutingTable()
	options := "/etc/ppp/options." + dev
	var routes strings.Builder
	hasV4, hasV6 := false, false
	for _, p := range n.prefixes() {
		family := "-4"
		if p.Addr().Is6() {
			family = "-6"
			hasV6 = true
		} else {
			hasV4 = true
		}
		// Place home-network routes in the dedicated routing table so the gateway host
		// keeps its own LAN routes even when CIDRs overlap with the home network.
		fmt.Fprintf(&routes, "ip %s route replace %s dev %s table %d\n", family, p, dev, table)
	}
	if hasV4 {
		fmt.Fprintf(&routes, "ip -4 rule del fwmark %d lookup %d 2>/dev/null || true\n", table, table)
		fmt.Fprintf(&routes, "ip -4 rule add fwmark %d lookup %d\n", table, table)
	}
	if hasV6 {
		fmt.Fprintf(&routes, "ip -6 rule del fwmark %d lookup %d 2>/dev/null || true\n", table, table)
		fmt.Fprintf(&routes, "ip -6 rule add fwmark %d lookup %d\n", table, table)
	}
	return []File{
		{Path: "/etc/ipsec.d/" + dev + ".conf", Content: fmt.Sprintf(`conn %s
    keyexchange=ikev1
    type=transport
    authby=secret
    left=%%defaultroute
    leftprotoport=17/1701
    right=%s
    rightprotoport=17/1701
    auto=start
`, dev, c.Endpoint)},
		{Path: "/etc/ipsec.d/" + dev + ".secrets", Content: fmt.Sprintf("%%any %s : PSK \"%s\"\n", c.Endpoint, c.IPsecPSK)},
		{Path: "/etc/xl2tpd/" + dev + ".conf", Content: fmt.Sprintf(`[lac %s]
lns = %s
pppoptfile = %s
autodial = yes
redial = yes
redial timeout = 15
`, dev, c.Endpoint, options)},
		{Path: options, Content: fmt.Sprintf(`ifname %s
name "%s"
password "%s"
noauth
nodefaultroute
mtu 1400
mru 1400
lcp-echo-interval 20
lcp-echo-failure 3
`, dev, c.Username, c.Password)},
		// pppd runs these scripts for every connection, hence the check of the device.
		{Path: "/etc/ppp/ip-up.d/" + dev, Content: fmt.Sprintf("#!/bin/sh\n[ \"$1\" = \"%s\" ] || exit 0\n%s", dev, routes.String())},
	}
}

func (n HomeNetwork) renderIKEv2() []File {
	dev, c, table := n.InterfaceName(), n.Config, n.RoutingTable()
	leftID := c.LocalID
	if leftID == "" {
		leftID = "%any"
	}
	rightID := c.RemoteID
	if rightID == "" {
		rightID = c.Endpoint
	}
	var routes strings.Builder
	hasV4, hasV6 := false, false
	for _, p := range n.prefixes() {
		family := "-4"
		if p.Addr().Is6() {
			family = "-6"
			hasV6 = true
		} else {
			hasV4 = true
		}
		fmt.Fprintf(&routes, "ip %s route replace %s dev %s table %d\n", family, p, dev, table)
	}
	if hasV4 {
		fmt.Fprintf(&routes, "ip -4 rule del fwmark %d lookup %d 2>/dev/null || true\n", table, table)
		fmt.Fprintf(&routes, "ip -4 rule add fwmark %d lookup %d\n", table, table)
	}
	if hasV6 {
		fmt.Fprintf(&routes, "ip -6 rule del fwmark %d lookup %d 2>/dev/null || true\n", table, table)
		fmt.Fprintf(&routes, "ip -6 rule add fwmark %d lookup %d\n", table, table)
	}
	return []File{
		{Path: "/etc/ipsec.d/" + dev + ".conf", Content: fmt.Sprintf(`conn %s
    keyexchange=ikev2
    type=tunnel
    authby=secret
    left=%%defaultroute
    leftid=%s
    right=%s
    rightid=%s
    rightsubnet=%s
    mark=%d
    dpdaction=restart
    auto=start
`, dev, leftID, c.Endpoint, rightID, strings.Join(n.Subnets, ","), table)},
		{Path: "/etc/ipsec.d/" + dev + ".secrets", Content: fmt.Sprintf("%s %s : PSK \"%s\"\n", leftID, rightID, c.IPsecPSK)},
		{Path: "/etc/ipsec.d/" + dev + "-routes.sh", Content: fmt.Sprintf("#!/bin/sh\nset -e\nip link add %s type xfrm if_id %d 2>/dev/null || true\nip link set %s up\n%s", dev, table, dev, routes.String())},
	}
}
