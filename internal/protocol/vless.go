package protocol

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/NeciMNK/orbita/internal/pqcrypto"
)

const (
	vlessID    = "vless"
	flowVision = "xtls-rprx-vision"
)

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// VLESS is the driver for the VLESS protocol on Xray-core.
type VLESS struct{}

var _ ProtocolDriver = VLESS{}

// NewVLESS returns the VLESS driver.
func NewVLESS() VLESS { return VLESS{} }

// ID implements ProtocolDriver.
func (VLESS) ID() string { return vlessID }

// DisplayName implements ProtocolDriver.
func (VLESS) DisplayName() string { return "VLESS" }

// RuntimeKind implements ProtocolDriver.
func (VLESS) RuntimeKind() RuntimeKind { return RuntimeXrayNative }

// SettingsJSONSchema implements ProtocolDriver.
func (VLESS) SettingsJSONSchema() []byte {
	return xrayInboundSchema("VLESS inbound", `,
    "flow": {"type": "string", "title": "Flow", "enum": ["", "xtls-rprx-vision"], "default": ""},
    "vless_decryption": {
      "type": "string",
      "title": "VLESS decryption (server)",
      "description": "Contains the private key. Empty or none switches the encryption off",
      "writeOnly": true,
      "pattern": "^(none|mlkem768x25519plus\\.(native|xorpub|random)\\.[0-9]+(-[0-9]+)?s(\\.[0-9]+-[0-9]+-[0-9]+)*\\.[A-Za-z0-9_-]+)?$"
    },
    "vless_encryption": {
      "type": "string",
      "title": "VLESS encryption (client)",
      "description": "Counterpart of the decryption; subscriptions contain it",
      "pattern": "^(none|mlkem768x25519plus\\.(native|xorpub|random)\\.[01]rtt(\\.[0-9]+-[0-9]+-[0-9]+)*\\.[A-Za-z0-9_-]+)?$"
    }`, `,
    {
      "if": {"required": ["flow"], "properties": {"flow": {"const": "xtls-rprx-vision"}}},
      "then": {"properties": {"network": {"enum": ["tcp", "raw"]}, "security": {"enum": ["tls", "reality"]}}}
    }`, "")
}

// ValidateInbound implements ProtocolDriver.
func (VLESS) ValidateInbound(cfg json.RawMessage) error {
	in, err := decodeInbound(cfg)
	if err != nil {
		return fmt.Errorf("vless: %w", err)
	}
	_, err = checkVLESS(in)
	return err
}

func checkVLESS(in Inbound) (*xrayInbound, error) {
	switch in.Flow {
	case "":
	case flowVision:
		if in.Network != networkTCP && in.Network != networkRaw {
			return nil, fmt.Errorf("vless: flow: %s requires network tcp or raw, got %q", flowVision, in.Network)
		}
		if in.Security != securityTLS && in.Security != securityReality {
			return nil, fmt.Errorf("vless: flow: %s requires security tls or reality, got %q", flowVision, in.Security)
		}
	default:
		return nil, fmt.Errorf("vless: flow: unsupported value %q", in.Flow)
	}
	if err := pqcrypto.CheckVLESS(in.VLESSDecryption, in.VLESSEncryption); err != nil {
		return nil, fmt.Errorf("vless: %w", err)
	}
	x, err := checkXrayInbound(in, vlessID)
	if err != nil {
		return nil, fmt.Errorf("vless: %w", err)
	}
	return x, nil
}

// orNone spells out that VLESS encryption is off, because Xray refuses an empty value.
func orNone(s string) string {
	if s == "" {
		return pqcrypto.None
	}
	return s
}

// RenderServerConfig implements ProtocolDriver. It returns one Xray inbound
// object, to be placed in the "inbounds" array of the node config.
func (VLESS) RenderServerConfig(in Inbound, users []UserCredential) ([]byte, error) {
	x, err := checkVLESS(in)
	if err != nil {
		return nil, err
	}
	sorted, err := sortedUsers(users)
	if err != nil {
		return nil, fmt.Errorf("vless: %w", err)
	}
	clients := make([]map[string]any, 0, len(sorted))
	for _, u := range sorted {
		if !uuidPattern.MatchString(u.UUID) {
			return nil, fmt.Errorf("vless: user %q has an invalid UUID", u.Email)
		}
		client := map[string]any{"id": u.UUID, "email": u.Email}
		if x.Flow != "" {
			client["flow"] = x.Flow
		}
		clients = append(clients, client)
	}
	return x.renderServer(vlessID, map[string]any{"clients": clients, "decryption": orNone(x.VLESSDecryption)})
}

// RenderClient implements ProtocolDriver for the xray and uri formats.
func (VLESS) RenderClient(host Host, user UserCredential, format SubFormat) (*ClientOutbound, error) {
	x, err := checkVLESS(host.Inbound)
	if err != nil {
		return nil, err
	}
	if !uuidPattern.MatchString(user.UUID) {
		return nil, fmt.Errorf("vless: user has an invalid UUID")
	}
	endpoint, err := newClientEndpoint(x, host, user.UUID)
	if err != nil {
		return nil, fmt.Errorf("vless: %w", err)
	}

	encryption := orNone(x.VLESSEncryption)
	account := map[string]any{"id": user.UUID, "encryption": encryption}
	query := map[string]string{"encryption": encryption}
	if x.Flow != "" {
		account["flow"] = x.Flow
		query["flow"] = x.Flow
	}
	settings := map[string]any{"vnext": []any{map[string]any{
		"address": host.Domain,
		"port":    host.Port,
		"users":   []any{account},
	}}}
	return endpoint.render(vlessID, format, user.UUID, settings, query)
}

// HotSyncUsers implements ProtocolDriver. The Xray gRPC client arrives with the
// phase 2 agent; until then no runtime is attached.
func (VLESS) HotSyncUsers(context.Context, UserDiff) error {
	return fmt.Errorf("vless: hot sync users: %w", ErrRuntimeUnavailable)
}

// CollectTraffic implements ProtocolDriver; see HotSyncUsers.
func (VLESS) CollectTraffic(context.Context) ([]UserTraffic, error) {
	return nil, fmt.Errorf("vless: collect traffic: %w", ErrRuntimeUnavailable)
}
