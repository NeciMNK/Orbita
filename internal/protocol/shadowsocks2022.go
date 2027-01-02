package protocol

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

const (
	shadowsocks2022ID = "shadowsocks-2022"

	ssAES128 = "2022-blake3-aes-128-gcm"
	ssAES256 = "2022-blake3-aes-256-gcm"
	ssChaCha = "2022-blake3-chacha20-poly1305"

	ssNone = "none"
)

// ssClassicMethods are the methods from before SIP022. They take any password.
var ssClassicMethods = []string{
	"aes-256-gcm", "aes-128-gcm", "chacha20-ietf-poly1305", "xchacha20-ietf-poly1305", ssNone,
}

// ssKeyLength maps each 2022 method to the exact length of its pre-shared key (PSK).
var ssKeyLength = map[string]int{ssAES128: 16, ssAES256: 32, ssChaCha: 32}

var ssNetworks = []string{networkTCPUDP, networkTCP, networkUDP}

// ShadowsocksKeyLength returns the number of key bytes that the password of a method encodes, or 0
// if the method takes any password. ok is false for an unknown method.
func ShadowsocksKeyLength(method string) (length int, ok bool) {
	if slices.Contains(ssClassicMethods, method) {
		return 0, true
	}
	length, ok = ssKeyLength[method]
	return length, ok
}

// Shadowsocks2022 is the driver for Shadowsocks on Xray-core, both the 2022 edition (SIP022) and
// the classic methods. The name and ID are from when only the former existed.
//
// With the 2022 AES methods each user has an own key below the server key, and with the classic
// ones an own password. The 2022 ChaCha20 method and "none" have no multi-user mode: all users
// share the server key, so removing a user takes effect only after the key is changed, and traffic
// is not counted per user. Moreover, "none" neither encrypts nor checks the password.
type Shadowsocks2022 struct{ detachedRuntime }

var _ ProtocolDriver = Shadowsocks2022{}

// NewShadowsocks2022 returns the Shadowsocks 2022 driver.
func NewShadowsocks2022() Shadowsocks2022 { return Shadowsocks2022{} }

// ID implements ProtocolDriver.
func (Shadowsocks2022) ID() string { return shadowsocks2022ID }

// DisplayName implements ProtocolDriver.
func (Shadowsocks2022) DisplayName() string { return "Shadowsocks / SS-2022" }

// RuntimeKind implements ProtocolDriver.
func (Shadowsocks2022) RuntimeKind() RuntimeKind { return RuntimeXrayNative }

// SettingsJSONSchema implements ProtocolDriver.
func (Shadowsocks2022) SettingsJSONSchema() []byte {
	return plainInboundSchemaWithRules("Shadowsocks inbound",
		"With 2022-blake3-chacha20-poly1305 and none all users share one key and cannot be removed individually.",
		securityNone, ssNetworks, `{
        "method": {
          "type": "string", "title": "Method",
          "description": "Prefer the 2022 methods. none has neither encryption nor authentication: everybody who finds the port can use it",
          "enum": ["2022-blake3-aes-128-gcm", "2022-blake3-aes-256-gcm", "2022-blake3-chacha20-poly1305",
            "aes-256-gcm", "aes-128-gcm", "chacha20-ietf-poly1305", "xchacha20-ietf-poly1305", "none"],
          "default": "2022-blake3-aes-256-gcm"
        },
        "password": {
          "type": "string", "title": "Server key", "writeOnly": true,
          "description": "2022 methods: base64 of 16 random bytes for aes-128-gcm, of 32 for the others. Other methods: any password",
          "minLength": 1
        }
      }`, `[
        {
          "if": {"required": ["method"], "properties": {"method": {"const": "2022-blake3-aes-128-gcm"}}},
          "then": {"properties": {"password": {"pattern": "^[A-Za-z0-9+/]{22}==$"}}}
        },
        {
          "if": {"required": ["method"], "properties": {"method": {"enum": ["2022-blake3-aes-256-gcm", "2022-blake3-chacha20-poly1305"]}}},
          "then": {"properties": {"password": {"pattern": "^[A-Za-z0-9+/]{43}=$"}}}
        }
      ]`, "method", "password")
}

// ssInbound is a validated inbound with defaults applied.
type ssInbound struct {
	Inbound
	method   string
	password string // for the 2022 methods the server PSK in base64
	key      []byte // the decoded PSK; nil for the classic methods
}

// classic reports whether the method is older than SIP022.
func (s *ssInbound) classic() bool { return s.key == nil }

// shared reports whether all users have the same key.
func (s *ssInbound) shared() bool { return s.method == ssChaCha || s.method == ssNone }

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
	length, ok := ShadowsocksKeyLength(settings.Method)
	if !ok {
		return nil, fmt.Errorf("shadowsocks-2022: settings.method: unsupported value %q", settings.Method)
	}
	var key []byte
	if length == 0 {
		if settings.Password == "" || strings.ContainsFunc(settings.Password, unicode.IsControl) {
			return nil, errors.New("shadowsocks-2022: settings.password: must not be empty or contain control characters")
		}
	} else if key, ok = decodeKey(settings.Password, length); !ok {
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

// userKey returns the key of a user: the password if the method can use it as it is, such as one
// imported from another installation, and a derived one otherwise.
func (s *ssInbound) userKey(u UserCredential) (string, error) {
	if s.classic() {
		if u.Password != "" {
			return u.Password, nil
		}
		secret, err := trojanPassword(u)
		if err != nil {
			return "", err
		}
		// Derived, so that the UUID, which opens the other protocols, does not depend on the
		// weaker ciphers.
		return hex.EncodeToString(deriveKey([]byte(s.password), shadowsocks2022ID, secret)[:16]), nil
	}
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
	if !s.shared() && len(sorted) > 0 {
		clients := make([]map[string]any, 0, len(sorted))
		for _, u := range sorted {
			key, err := s.userKey(u)
			if err != nil {
				return nil, fmt.Errorf("shadowsocks-2022: user %q: %w", u.Email, err)
			}
			client := map[string]any{"password": key, "email": u.Email}
			if s.classic() {
				client["method"] = s.method // Xray reads it per user here
			}
			clients = append(clients, client)
		}
		if s.classic() {
			delete(settings, "password") // there is no server key above those of the users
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
	if !s.shared() {
		key, err := s.userKey(user)
		if err != nil {
			return nil, fmt.Errorf("shadowsocks-2022: %w", err)
		}
		if password = key; !s.classic() {
			password = s.password + ":" + key
		}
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
		// SIP002 forbids base64 user info for the 2022 methods; it is percent-encoded. For the
		// classic ones base64 is the form that every client reads.
		userInfo := s.method + ":" + escapeComponent(password)
		if s.classic() {
			userInfo = base64.RawURLEncoding.EncodeToString([]byte(s.method + ":" + password))
		}
		return &ClientOutbound{
			Format: format, Protocol: shadowsocks2022ID, Tag: tag,
			URI: "ss://" + userInfo +
				"@" + net.JoinHostPort(host.Domain, strconv.Itoa(host.Port)) +
				"#" + escapeComponent(DisplayName(host.Name)),
		}, nil
	}
	return nil, unsupportedFormat(shadowsocks2022ID, format)
}
