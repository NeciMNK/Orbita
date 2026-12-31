package protocol

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const vmessID = "vmess"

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
func (VMess) SettingsJSONSchema() []byte { return xrayInboundSchema("VMess inbound", "", "") }

// ValidateInbound implements ProtocolDriver. TLS or Reality is mandatory, because bare
// VMess is easy to recognize for traffic filters.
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
	if format == SubFormatURI && x.Security == securityTLS && x.Network != networkXHTTP {
		return endpoint.vmessLink(user.UUID)
	}
	settings := map[string]any{"vnext": []any{map[string]any{
		"address": host.Domain,
		"port":    host.Port,
		"users":   []any{map[string]any{"id": user.UUID, "security": "auto"}},
	}}}
	return endpoint.render(vmessID, format, user.UUID, settings, map[string]string{"encryption": "auto"})
}

// vmessLink renders "vmess://" followed by a base64-encoded JSON object. All values
// are strings, because some clients reject numbers for port and aid.
func (c *clientEndpoint) vmessLink(uuid string) (*ClientOutbound, error) {
	x := c.inbound
	link := map[string]string{
		"v": "2", "ps": c.remark, "add": c.address, "port": strconv.Itoa(c.port),
		"id": uuid, "aid": "0", "scy": "auto",
		"net": x.Network, "type": "none", "host": c.httpHost, "path": "",
		"tls": securityTLS, "sni": c.sni, "alpn": strings.Join(x.alpn(), ","), "fp": x.RealityFingerprint,
	}
	if x.Network == networkWS {
		link["path"] = x.path()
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
