package protocol

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"strconv"
)

const (
	shadowsocks2022ID = "shadowsocks-2022"

	ssAES128 = "2022-blake3-aes-128-gcm"
	ssAES256 = "2022-blake3-aes-256-gcm"
	ssChaCha = "2022-blake3-chacha20-poly1305"
)

// ssKeyLength maps each method to the exact length of its pre-shared key (PSK).
var ssKeyLength = map[string]int{ssAES128: 16, ssAES256: 32, ssChaCha: 32}

var ssNetworks = []string{networkTCPUDP, networkTCP, networkUDP}

// Shadowsocks2022 is the driver for Shadowsocks 2022 (SIP022) on Xray-core.
//
// With the AES methods each user has an own key below the server key. The ChaCha20
// method has no multi-user mode: all users share the server key, so removing a user
// takes effect only after the key is changed, and traffic is not counted per user.
type Shadowsocks2022 struct{ detachedRuntime }

var _ ProtocolDriver = Shadowsocks2022{}

// NewShadowsocks2022 returns the Shadowsocks 2022 driver.
func NewShadowsocks2022() Shadowsocks2022 { return Shadowsocks2022{} }

// ID implements ProtocolDriver.
func (Shadowsocks2022) ID() string { return shadowsocks2022ID }

// DisplayName implements ProtocolDriver.
func (Shadowsocks2022) DisplayName() string { return "Shadowsocks 2022" }

// RuntimeKind implements ProtocolDriver.
func (Shadowsocks2022) RuntimeKind() RuntimeKind { return RuntimeXrayNative }

// SettingsJSONSchema implements ProtocolDriver.
func (Shadowsocks2022) SettingsJSONSchema() []byte {
	return plainInboundSchema("Shadowsocks 2022 inbound",
		"With the ChaCha20 method all users share one key and cannot be removed individually.",
		securityNone, ssNetworks, `{
        "method": {
          "type": "string", "title": "Method",
          "description": "ChaCha20 has no individual user keys: all users share the server key",
          "enum": ["2022-blake3-aes-128-gcm", "2022-blake3-aes-256-gcm", "2022-blake3-chacha20-poly1305"],
          "default": "2022-blake3-aes-256-gcm"
        },
        "password": {
          "type": "string", "title": "Server key", "writeOnly": true,
          "description": "Base64 of 16 random bytes for aes-128-gcm, of 32 for the other methods",
          "pattern": "^([A-Za-z0-9+/]{22}==|[A-Za-z0-9+/]{43}=)$"
        }
      }`, "method", "password")
}

// ssInbound is a validated inbound with defaults applied.
type ssInbound struct {
	Inbound
	method   string
	password string // the server PSK in base64
	key      []byte // the decoded password
}

// ValidateInbound implements ProtocolDriver.
func (Shadowsocks2022) ValidateInbound(cfg json.RawMessage) error {
	in, err := decodeInbound(cfg)
	if err != nil {
		return fmt.Errorf("shadowsocks-2022: %w", err)
	}
	_, err = checkShadowsocks2022(in)
	return err
}

func checkShadowsocks2022(in Inbound) (*ssInbound, error) {
	var settings struct {
		Method   string `json:"method"`
		Password string `json:"password"`
	}
	if err := checkPlainInbound(in, shadowsocks2022ID, securityNone, ssNetworks, &settings); err != nil {
		return nil, fmt.Errorf("shadowsocks-2022: %w", err)
	}
	length, ok := ssKeyLength[settings.Method]
	if !ok {
		return nil, fmt.Errorf("shadowsocks-2022: settings.method: unsupported value %q", settings.Method)
	}
	key, ok := decodeKey(settings.Password, length)
	if !ok {
		// The value itself is secret and must not appear in the message.
		return nil, fmt.Errorf("shadowsocks-2022: settings.password: %s needs the base64 of exactly %d bytes",
			settings.Method, length)
	}
	if in.Network == "" {
		in.Network = ssNetworks[0]
	}
	return &ssInbound{Inbound: in, method: settings.Method, password: settings.Password, key: key}, nil
}

// decodeKey decodes canonical padded base64 of exactly the given number of bytes.
func decodeKey(text string, length int) ([]byte, bool) {
	key, err := base64.StdEncoding.DecodeString(text)
	// Encoding again rejects what the decoder tolerates: line breaks and stray bits.
	ok := err == nil && len(key) == length && base64.StdEncoding.EncodeToString(key) == text
	return key, ok
}

// userKey returns the PSK of a user: the password if it already is a key of the right
// length, such as one imported from another installation, and a derived one otherwise.
func (s *ssInbound) userKey(u UserCredential) (string, error) {
	if _, ok := decodeKey(u.Password, len(s.key)); ok {
		return u.Password, nil
	}
	secret, err := trojanPassword(u)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(deriveKey(s.key, shadowsocks2022ID, secret)[:len(s.key)]), nil
}

// RenderServerConfig implements ProtocolDriver. It returns one Xray inbound object,
// which listens on loopback only while there are no users.
func (Shadowsocks2022) RenderServerConfig(in Inbound, users []UserCredential) ([]byte, error) {
	s, err := checkShadowsocks2022(in)
	if err != nil {
		return nil, err
	}
	sorted, err := sortedUsers(users)
	if err != nil {
		return nil, fmt.Errorf("shadowsocks-2022: %w", err)
	}
	settings := map[string]any{"method": s.method, "password": s.password, "network": s.Network}
	if s.method != ssChaCha && len(sorted) > 0 {
		clients := make([]map[string]any, 0, len(sorted))
		for _, u := range sorted {
			key, err := s.userKey(u)
			if err != nil {
				return nil, fmt.Errorf("shadowsocks-2022: user %q: %w", u.Email, err)
			}
			clients = append(clients, map[string]any{"password": key, "email": u.Email})
		}
		settings["clients"] = clients
	}
	inbound := map[string]any{
		"tag": s.Tag, "port": s.ListenPort, "protocol": "shadowsocks", "settings": settings,
	}
	if len(sorted) == 0 {
		// Without clients Xray accepts the server key alone, which every former user
		// knows as part of their password. So do not expose the port at all.
		inbound["listen"] = listenLoopback
	}
	return json.Marshal(inbound)
}

// RenderClient implements ProtocolDriver for the xray and uri formats.
func (Shadowsocks2022) RenderClient(host Host, user UserCredential, format SubFormat) (*ClientOutbound, error) {
	s, err := checkShadowsocks2022(host.Inbound)
	if err != nil {
		return nil, err
	}
	if _, err := checkClientHost(host); err != nil {
		return nil, fmt.Errorf("shadowsocks-2022: %w", err)
	}
	password := s.password
	if s.method != ssChaCha {
		key, err := s.userKey(user)
		if err != nil {
			return nil, fmt.Errorf("shadowsocks-2022: %w", err)
		}
		password += ":" + key
	}
	tag := clientTag(host)
	switch format {
	case SubFormatXray:
		return jsonOutbound(shadowsocks2022ID, tag, map[string]any{
			"protocol": "shadowsocks",
			"settings": map[string]any{"servers": []any{map[string]any{
				"address": host.Domain, "port": host.Port, "method": s.method, "password": password,
			}}},
		})
	case SubFormatURI:
		// SIP002 forbids base64 user info for the 2022 methods; it is percent-encoded.
		return &ClientOutbound{
			Format: format, Protocol: shadowsocks2022ID, Tag: tag,
			URI: "ss://" + s.method + ":" + escapeComponent(password) +
				"@" + net.JoinHostPort(host.Domain, strconv.Itoa(host.Port)) +
				"#" + escapeComponent(DisplayName(host.Name)),
		}, nil
	}
	return nil, unsupportedFormat(shadowsocks2022ID, format)
}
