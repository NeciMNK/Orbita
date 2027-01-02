package protocol

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

const (
	vmessID = "vmess"

	defaultVMessCipher = "auto"
)

// vmessCiphers are the payload ciphers that Xray, Sing-box and Mihomo have in common. "none" and
// "zero" do not encrypt and rely on TLS or Reality.
var vmessCiphers = []string{defaultVMessCipher, "aes-128-gcm", "chacha20-poly1305", "none", "zero"}

// VMess is the driver for the VMess protocol (AEAD, no alterId) on Xray-core. It
// shares transports and TLS/Reality handling with VLESS and Trojan.
type VMess struct{ detachedRuntime }

var _ ProtocolDriver = VMess{}

// NewVMess returns the VMess driver.
func NewVMess() VMess { return VMess{} }

// ID implements ProtocolDriver.
func (VMess) ID() string { return vmessID }

// DisplayName implements ProtocolDriver.
func (VMess) DisplayName() string { return "VMess" }

// RuntimeKind implements ProtocolDriver.
func (VMess) RuntimeKind() RuntimeKind { return RuntimeXrayNative }

// SettingsJSONSchema implements ProtocolDriver.
func (VMess) SettingsJSONSchema() []byte {
	// The alias "security" is left out on purpose: forms should offer the setting once.
	return xrayInboundSchema("VMess inbound", "", "", `,
        "cipher": {
          "type": "string",
          "title": "VMess cipher",
          "description": "Used by clients. none and zero do not encrypt, so combine them with TLS or Reality only",
          "enum": ["auto", "aes-128-gcm", "chacha20-poly1305", "none", "zero"],
          "default": "auto"
        }`)
}

// ValidateInbound implements ProtocolDriver. Security "none" is accepted, because VMess encrypts
// by itself, but bare VMess is easy to recognize for traffic filters.
func (VMess) ValidateInbound(cfg json.RawMessage) error {
	in, err := decodeInbound(cfg)
	if err != nil {
		return fmt.Errorf("vmess: %w", err)
	}
	_, err = checkVMess(in)
	return err
}

func checkVMess(in Inbound) (*xrayInbound, error) {
	if in.Flow != "" {
		return nil, fmt.Errorf("vmess: flow: not supported, got %q", in.Flow)
	}
	x, err := checkXrayInbound(in, vmessID)
	if err != nil {
		return nil, fmt.Errorf("vmess: %w", err)
	}
	if x.cipher == "" {
		x.cipher = defaultVMessCipher
	}
	if !slices.Contains(vmessCiphers, x.cipher) {
		return nil, fmt.Errorf("vmess: settings.cipher: unsupported value %q", x.cipher)
	}
	return x, nil
}

// RenderServerConfig implements ProtocolDriver. It returns one Xray inbound object.
func (VMess) RenderServerConfig(in Inbound, users []UserCredential) ([]byte, error) {
	x, err := checkVMess(in)
	if err != nil {
		return nil, err
	}
	sorted, err := sortedUsers(users)
	if err != nil {
		return nil, fmt.Errorf("vmess: %w", err)
	}
	clients := make([]map[string]any, 0, len(sorted))
	for _, u := range sorted {
		if !uuidPattern.MatchString(u.UUID) {
			return nil, fmt.Errorf("vmess: user %q has an invalid UUID", u.Email)
		}
		clients = append(clients, map[string]any{"id": u.UUID, "email": u.Email})
	}
	return x.renderServer(vmessID, map[string]any{"clients": clients})
}

// RenderClient implements ProtocolDriver for the xray and uri formats.
func (VMess) RenderClient(host Host, user UserCredential, format SubFormat) (*ClientOutbound, error) {
	x, err := checkVMess(host.Inbound)
	if err != nil {
		return nil, err
	}
	if !uuidPattern.MatchString(user.UUID) {
		return nil, errors.New("vmess: user has an invalid UUID")
	}
	endpoint, err := newClientEndpoint(x, host, user.UUID)
	if err != nil {
		return nil, fmt.Errorf("vmess: %w", err)
	}
	// The widespread base64 form has no fields for Reality keys and XHTTP options. A
	// link without them would import fine and never connect, so those inbounds use the
	// URL form with query parameters instead.
	if format == SubFormatURI && x.Security != securityReality && x.Network != networkXHTTP {
		return endpoint.vmessLink(user.UUID)
	}
	settings := map[string]any{"vnext": []any{map[string]any{
		"address": host.Domain,
		"port":    host.Port,
		"users":   []any{map[string]any{"id": user.UUID, "security": x.cipher}},
	}}}
	return endpoint.render(vmessID, format, user.UUID, settings, map[string]string{"encryption": x.cipher})
}

// vmessLink renders "vmess://" followed by a base64-encoded JSON object. All values
// are strings, because some clients reject numbers for port and aid.
func (c *clientEndpoint) vmessLink(uuid string) (*ClientOutbound, error) {
	x := c.inbound
	link := map[string]string{
		"v": "2", "ps": c.remark, "add": c.address, "port": strconv.Itoa(c.port),
		"id": uuid, "aid": "0", "scy": x.cipher,
		"net": x.Network, "type": "none", "host": c.httpHost, "path": "",
		"tls": "", "sni": "", "alpn": "", "fp": "",
	}
	if x.Security == securityTLS { // the format spells "no TLS" as an empty string
		link["tls"], link["sni"] = securityTLS, c.sni
		link["alpn"], link["fp"] = strings.Join(x.alpn(), ","), x.RealityFingerprint
	}
	// The format has no fields of its own for gRPC and mKCP and reuses the existing ones.
	switch server := x.transport.Server; x.Network {
	case networkWS, networkHTTPUpgrade:
		link["path"] = x.path()
	case networkGRPC:
		link["path"], link["type"], link["host"] = server.ServiceName, server.grpcMode(), server.Authority
	case networkKCP:
		link["path"], link["type"] = server.Seed, server.kcpHeader()
	}
	raw, err := json.Marshal(link)
	if err != nil {
		return nil, err
	}
	return &ClientOutbound{
		Format: SubFormatURI, Protocol: vmessID, Tag: c.tag,
		URI: "vmess://" + base64.StdEncoding.EncodeToString(raw),
	}, nil
}
