package protocol

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/netip"
)

// This file holds the drivers for the simple Xray inbounds: HTTP, SOCKS and mixed proxies
// and the tunnel, which forwards a port to a fixed target.
//
// None of them encrypts. They are meant for trusted networks and devices without a VPN
// client, and have no share link, which also keeps them out of the subscription
// balancers: those could otherwise move user traffic onto an unencrypted path.

const (
	httpProxyID  = "http"
	socksProxyID = "socks"
	mixedProxyID = "mixed"
	tunnelID     = "tunnel"
)

var tunnelNetworks = []string{networkTCP, networkUDP, networkTCPUDP}

// proxyAccount returns user name and password for the unencrypted proxies. Both are
// derived, because anyone on the path can read them: the credential itself would give
// access to all other protocols of the user, and the email is an internal ID. As a
// consequence, Xray reports the traffic under the derived name and not per user.
func proxyAccount(protocolID string, u UserCredential) (name, password string, err error) {
	secret, err := trojanPassword(u)
	if err != nil {
		return "", "", err
	}
	name = "u" + hex.EncodeToString(deriveKey(nil, protocolID+"-name", secret)[:8])
	return name, hex.EncodeToString(deriveKey(nil, protocolID+"-password", secret)[:16]), nil
}

// renderProxyServer renders an HTTP, SOCKS or mixed inbound.
func renderProxyServer(in Inbound, protocolID string, settings map[string]any, users []UserCredential) ([]byte, error) {
	sorted, err := sortedUsers(users)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", protocolID, err)
	}
	accounts := make([]map[string]any, 0, len(sorted))
	for _, u := range sorted {
		name, password, err := proxyAccount(protocolID, u)
		if err != nil {
			return nil, fmt.Errorf("%s: user %q: %w", protocolID, u.Email, err)
		}
		accounts = append(accounts, map[string]any{"user": name, "pass": password})
	}
	settings["accounts"] = accounts
	inbound := map[string]any{
		"tag": in.Tag, "port": in.ListenPort, "protocol": protocolID, "settings": settings,
	}
	if len(accounts) == 0 {
		// Xray takes an empty account list as "no authentication", which would turn the
		// node into an open proxy.
		inbound["listen"] = listenLoopback
	}
	return json.Marshal(inbound)
}

// renderProxyClient renders the Xray outbound for an HTTP, SOCKS or mixed inbound.
func renderProxyClient(host Host, protocolID string, user UserCredential, format SubFormat) (*ClientOutbound, error) {
	if format != SubFormatXray {
		return nil, unsupportedFormat(protocolID, format)
	}
	if _, err := checkClientHost(host); err != nil {
		return nil, fmt.Errorf("%s: %w", protocolID, err)
	}
	name, password, err := proxyAccount(protocolID, user)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", protocolID, err)
	}
	outbound := protocolID
	if protocolID == mixedProxyID {
		outbound = socksProxyID // Xray has no mixed outbound, and only SOCKS carries UDP
	}
	return jsonOutbound(protocolID, clientTag(host), map[string]any{
		"protocol": outbound,
		"settings": map[string]any{"servers": []any{map[string]any{
			"address": host.Domain, "port": host.Port,
			"users": []any{map[string]any{"user": name, "pass": password}},
		}}},
	})
}

// HTTPProxy is the driver for a plain HTTP proxy on Xray-core.
type HTTPProxy struct{ detachedRuntime }

var _ ProtocolDriver = HTTPProxy{}

// NewHTTPProxy returns the HTTP proxy driver.
func NewHTTPProxy() HTTPProxy { return HTTPProxy{} }

// ID implements ProtocolDriver.
func (HTTPProxy) ID() string { return httpProxyID }

// DisplayName implements ProtocolDriver.
func (HTTPProxy) DisplayName() string { return "HTTP proxy" }

// RuntimeKind implements ProtocolDriver.
func (HTTPProxy) RuntimeKind() RuntimeKind { return RuntimeXrayNative }

// SettingsJSONSchema implements ProtocolDriver.
func (HTTPProxy) SettingsJSONSchema() []byte {
	return plainInboundSchema("HTTP proxy inbound (unencrypted)", "Not encrypted. Use it only in trusted networks.",
		securityNone, tcpOnly, `{}`)
}

func checkHTTPProxy(in Inbound) error {
	if err := checkPlainInbound(in, httpProxyID, securityNone, tcpOnly, &struct{}{}); err != nil {
		return fmt.Errorf("http: %w", err)
	}
	return nil
}

// ValidateInbound implements ProtocolDriver.
func (HTTPProxy) ValidateInbound(cfg json.RawMessage) error {
	in, err := decodeInbound(cfg)
	if err != nil {
		return fmt.Errorf("http: %w", err)
	}
	return checkHTTPProxy(in)
}

// RenderServerConfig implements ProtocolDriver. It returns one Xray inbound object,
// which listens on loopback only while there are no users.
func (HTTPProxy) RenderServerConfig(in Inbound, users []UserCredential) ([]byte, error) {
	if err := checkHTTPProxy(in); err != nil {
		return nil, err
	}
	return renderProxyServer(in, httpProxyID, map[string]any{}, users)
}

// RenderClient implements ProtocolDriver for the xray format.
func (HTTPProxy) RenderClient(host Host, user UserCredential, format SubFormat) (*ClientOutbound, error) {
	if err := checkHTTPProxy(host.Inbound); err != nil {
		return nil, err
	}
	return renderProxyClient(host, httpProxyID, user, format)
}

// SOCKSProxy is the driver for a SOCKS5 proxy on Xray-core.
type SOCKSProxy struct{ detachedRuntime }

var _ ProtocolDriver = SOCKSProxy{}

// NewSOCKSProxy returns the SOCKS proxy driver.
func NewSOCKSProxy() SOCKSProxy { return SOCKSProxy{} }

// ID implements ProtocolDriver.
func (SOCKSProxy) ID() string { return socksProxyID }

// DisplayName implements ProtocolDriver.
func (SOCKSProxy) DisplayName() string { return "SOCKS5 proxy" }

// RuntimeKind implements ProtocolDriver.
func (SOCKSProxy) RuntimeKind() RuntimeKind { return RuntimeXrayNative }

// SettingsJSONSchema implements ProtocolDriver.
func (SOCKSProxy) SettingsJSONSchema() []byte {
	return plainInboundSchema("SOCKS5 proxy inbound (unencrypted)", "Not encrypted. Use it only in trusted networks.",
		securityNone, tcpOnly, `{
        "udp": {"type": "boolean", "title": "Relay UDP", "default": false}
      }`)
}

// checkSOCKSProxy returns whether UDP is relayed.
func checkSOCKSProxy(in Inbound) (udp bool, err error) {
	var settings struct {
		UDP bool `json:"udp"`
	}
	if err := checkPlainInbound(in, socksProxyID, securityNone, tcpOnly, &settings); err != nil {
		return false, fmt.Errorf("socks: %w", err)
	}
	return settings.UDP, nil
}

// ValidateInbound implements ProtocolDriver.
func (SOCKSProxy) ValidateInbound(cfg json.RawMessage) error {
	in, err := decodeInbound(cfg)
	if err != nil {
		return fmt.Errorf("socks: %w", err)
	}
	_, err = checkSOCKSProxy(in)
	return err
}

// RenderServerConfig implements ProtocolDriver. It returns one Xray inbound object,
// which listens on loopback only while there are no users.
func (SOCKSProxy) RenderServerConfig(in Inbound, users []UserCredential) ([]byte, error) {
	udp, err := checkSOCKSProxy(in)
	if err != nil {
		return nil, err
	}
	return renderProxyServer(in, socksProxyID, map[string]any{"auth": "password", "udp": udp}, users)
}

// RenderClient implements ProtocolDriver for the xray format.
func (SOCKSProxy) RenderClient(host Host, user UserCredential, format SubFormat) (*ClientOutbound, error) {
	if _, err := checkSOCKSProxy(host.Inbound); err != nil {
		return nil, err
	}
	return renderProxyClient(host, socksProxyID, user, format)
}

// MixedProxy is the driver for an Xray inbound that accepts HTTP and SOCKS5 proxy clients on
// one port. Like both of them it does not encrypt, and always asks for a password.
type MixedProxy struct{ detachedRuntime }

var _ ProtocolDriver = MixedProxy{}

// NewMixedProxy returns the mixed proxy driver.
func NewMixedProxy() MixedProxy { return MixedProxy{} }

// ID implements ProtocolDriver.
func (MixedProxy) ID() string { return mixedProxyID }

// DisplayName implements ProtocolDriver.
func (MixedProxy) DisplayName() string { return "Mixed (HTTP + SOCKS5)" }

// RuntimeKind implements ProtocolDriver.
func (MixedProxy) RuntimeKind() RuntimeKind { return RuntimeXrayNative }

// SettingsJSONSchema implements ProtocolDriver.
func (MixedProxy) SettingsJSONSchema() []byte {
	return plainInboundSchema("Mixed HTTP and SOCKS5 proxy inbound (unencrypted)", "Not encrypted. Use it only in trusted networks.",
		securityNone, tcpOnly, `{
        "udp": {"type": "boolean", "title": "Relay UDP", "default": false},
        "allow_transparent": {
          "type": "boolean", "title": "Transparent HTTP proxy", "default": false,
          "description": "Forwards all HTTP requests, not only proxy requests. Xray versions without this option ignore it"
        }
      }`)
}

type mixedSettings struct {
	UDP              bool `json:"udp"`
	AllowTransparent bool `json:"allow_transparent"`
}

func checkMixedProxy(in Inbound) (mixedSettings, error) {
	var s mixedSettings
	if err := checkPlainInbound(in, mixedProxyID, securityNone, tcpOnly, &s); err != nil {
		return s, fmt.Errorf("mixed: %w", err)
	}
	return s, nil
}

// ValidateInbound implements ProtocolDriver.
func (MixedProxy) ValidateInbound(cfg json.RawMessage) error {
	in, err := decodeInbound(cfg)
	if err != nil {
		return fmt.Errorf("mixed: %w", err)
	}
	_, err = checkMixedProxy(in)
	return err
}

// RenderServerConfig implements ProtocolDriver. It returns one Xray inbound object,
// which listens on loopback only while there are no users.
func (MixedProxy) RenderServerConfig(in Inbound, users []UserCredential) ([]byte, error) {
	s, err := checkMixedProxy(in)
	if err != nil {
		return nil, err
	}
	settings := map[string]any{"auth": "password", "udp": s.UDP}
	if s.AllowTransparent {
		settings["allowTransparent"] = true
	}
	return renderProxyServer(in, mixedProxyID, settings, users)
}

// RenderClient implements ProtocolDriver for the xray format, as a SOCKS outbound.
func (MixedProxy) RenderClient(host Host, user UserCredential, format SubFormat) (*ClientOutbound, error) {
	if _, err := checkMixedProxy(host.Inbound); err != nil {
		return nil, err
	}
	return renderProxyClient(host, mixedProxyID, user, format)
}

// Tunnel is the driver for Xray's port forwarder ("dokodemo-door"). It has no
// authentication: everybody who reaches the port reaches the target. On a node, the
// routing rules still block targets in private networks.
type Tunnel struct{ detachedRuntime }

var _ ProtocolDriver = Tunnel{}

// NewTunnel returns the tunnel driver.
func NewTunnel() Tunnel { return Tunnel{} }

// ID implements ProtocolDriver.
func (Tunnel) ID() string { return tunnelID }

// DisplayName implements ProtocolDriver.
func (Tunnel) DisplayName() string { return "Tunnel (port forward)" }

// RuntimeKind implements ProtocolDriver.
func (Tunnel) RuntimeKind() RuntimeKind { return RuntimeXrayNative }

// SettingsJSONSchema implements ProtocolDriver.
func (Tunnel) SettingsJSONSchema() []byte {
	return plainInboundSchema("Tunnel inbound (no authentication)",
		"Forwards the port to a fixed target for everybody who can reach it.",
		securityNone, tunnelNetworks, `{
        "target_address": {"type": "string", "title": "Target host", "description": "Domain name or IP address", "minLength": 1},
        "target_port": {"type": "integer", "title": "Target port", "minimum": 1, "maximum": 65535}
      }`, "target_address", "target_port")
}

type tunnelSettings struct {
	TargetAddress string `json:"target_address"`
	TargetPort    int    `json:"target_port"`
}

func checkTunnel(in Inbound) (tunnelSettings, error) {
	var s tunnelSettings
	if err := checkPlainInbound(in, tunnelID, securityNone, tunnelNetworks, &s); err != nil {
		return s, fmt.Errorf("tunnel: %w", err)
	}
	if _, err := netip.ParseAddr(s.TargetAddress); err != nil && !IsFQDN(s.TargetAddress) {
		return s, fmt.Errorf("tunnel: settings.target_address: %q is neither an FQDN nor an IP address", s.TargetAddress)
	}
	if !validPort(s.TargetPort) {
		return s, fmt.Errorf("tunnel: settings.target_port: %d is not in 1-65535", s.TargetPort)
	}
	return s, nil
}

// ValidateInbound implements ProtocolDriver.
func (Tunnel) ValidateInbound(cfg json.RawMessage) error {
	in, err := decodeInbound(cfg)
	if err != nil {
		return fmt.Errorf("tunnel: %w", err)
	}
	_, err = checkTunnel(in)
	return err
}

// RenderServerConfig implements ProtocolDriver. Users have no effect on the output.
func (Tunnel) RenderServerConfig(in Inbound, _ []UserCredential) ([]byte, error) {
	s, err := checkTunnel(in)
	if err != nil {
		return nil, err
	}
	network := in.Network
	if network == "" {
		network = tunnelNetworks[0]
	}
	return json.Marshal(map[string]any{
		"tag": in.Tag, "port": in.ListenPort,
		// The original name of the protocol, which also older Xray versions know.
		"protocol": "dokodemo-door",
		"settings": map[string]any{"address": s.TargetAddress, "port": s.TargetPort, "network": network},
	})
}

// RenderClient implements ProtocolDriver. It always fails, because applications use a
// forwarded port directly and need no client configuration.
func (Tunnel) RenderClient(host Host, _ UserCredential, format SubFormat) (*ClientOutbound, error) {
	if _, err := checkTunnel(host.Inbound); err != nil {
		return nil, err
	}
	return nil, unsupportedFormat(tunnelID, format)
}
