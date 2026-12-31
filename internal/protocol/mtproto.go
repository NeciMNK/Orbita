package protocol

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

const (
	mtprotoID = "mtproto"
	// mtprotoFakeTLS marks a FakeTLS secret: "ee", 16 key bytes, then the domain, all in hex.
	mtprotoFakeTLS = "ee"
	mtprotoKeySize = 16
)

// MTProto is the driver for Telegram MTProto proxies, run as an external mtg-multi
// process. Only FakeTLS is supported, because the older modes are easy to detect.
type MTProto struct{ detachedRuntime }

var _ ProtocolDriver = MTProto{}

// NewMTProto returns the MTProto driver.
func NewMTProto() MTProto { return MTProto{} }

// ID implements ProtocolDriver.
func (MTProto) ID() string { return mtprotoID }

// DisplayName implements ProtocolDriver.
func (MTProto) DisplayName() string { return "MTProto (Telegram)" }

// RuntimeKind implements ProtocolDriver.
func (MTProto) RuntimeKind() RuntimeKind { return RuntimeSidecarProcess }

// SettingsJSONSchema implements ProtocolDriver.
func (MTProto) SettingsJSONSchema() []byte {
	return plainInboundSchema("MTProto inbound", "Each user gets an own secret derived from the master secret.",
		securityNone, tcpOnly, `{
        "secret": {
          "type": "string", "title": "Master secret", "writeOnly": true,
          "description": "32 random hex digits, or a complete FakeTLS secret starting with ee",
          "pattern": "^([0-9a-fA-F]{32}|[eE]{2}[0-9a-fA-F]{34,})$"
        },
        "domain": {
          "type": "string", "title": "FakeTLS domain",
          "description": "Real HTTPS site to imitate. Optional if the secret contains it"
        }
      }`, "secret")
}

type mtprotoSettings struct {
	Secret string `json:"secret"`
	Domain string `json:"domain"`
	key    []byte
}

func checkMTProto(in Inbound) (*mtprotoSettings, error) {
	var s mtprotoSettings
	if err := checkPlainInbound(in, mtprotoID, securityNone, tcpOnly, &s); err != nil {
		return nil, fmt.Errorf("mtproto: %w", err)
	}
	if err := s.parse(); err != nil {
		return nil, fmt.Errorf("mtproto: %w", err)
	}
	return &s, nil
}

// parse splits the secret into key and domain. Errors do not quote the secret.
func (s *mtprotoSettings) parse() error {
	raw, err := hex.DecodeString(s.Secret)
	if err != nil {
		return errors.New("settings.secret: must be hexadecimal with an even number of digits")
	}
	switch {
	case len(raw) == mtprotoKeySize:
		s.key = raw
	case len(raw) > 1+mtprotoKeySize && strings.EqualFold(s.Secret[:2], mtprotoFakeTLS):
		s.key = raw[1 : 1+mtprotoKeySize]
		domain := string(raw[1+mtprotoKeySize:])
		if s.Domain != "" && !strings.EqualFold(s.Domain, domain) {
			return errors.New("settings.domain: differs from the domain in the secret")
		}
		s.Domain = domain
	default:
		return errors.New("settings.secret: must have 32 hex digits or be a FakeTLS secret starting with ee")
	}
	if !IsFQDN(s.Domain) {
		return fmt.Errorf("settings.domain: %q is not a valid FQDN", s.Domain)
	}
	s.Domain = strings.ToLower(s.Domain)
	return nil
}

// userSecret returns the FakeTLS secret of a user. Individual secrets allow removing
// one user without changing the links of all others.
func (s *mtprotoSettings) userSecret(u UserCredential) (string, error) {
	credential, err := trojanPassword(u)
	if err != nil {
		return "", err
	}
	key := deriveKey(s.key, mtprotoID, credential)[:mtprotoKeySize]
	return mtprotoFakeTLS + hex.EncodeToString(key) + hex.EncodeToString([]byte(s.Domain)), nil
}

// ValidateInbound implements ProtocolDriver.
func (MTProto) ValidateInbound(cfg json.RawMessage) error {
	in, err := decodeInbound(cfg)
	if err != nil {
		return fmt.Errorf("mtproto: %w", err)
	}
	_, err = checkMTProto(in)
	return err
}

// RenderServerConfig implements ProtocolDriver. It returns the TOML config of
// mtg-multi, with one named secret per user.
func (MTProto) RenderServerConfig(in Inbound, users []UserCredential) ([]byte, error) {
	s, err := checkMTProto(in)
	if err != nil {
		return nil, err
	}
	sorted, err := sortedUsers(users)
	if err != nil {
		return nil, fmt.Errorf("mtproto: %w", err)
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "bind-to = \"0.0.0.0:%d\"\n\n[secrets]\n", in.ListenPort)
	for _, u := range sorted {
		// TOML strings cannot contain raw control characters.
		if strings.ContainsFunc(u.Email, unicode.IsControl) {
			return nil, fmt.Errorf("mtproto: user %q: email contains control characters", u.Email)
		}
		secret, err := s.userSecret(u)
		if err != nil {
			return nil, fmt.Errorf("mtproto: user %q: %w", u.Email, err)
		}
		// Without control characters, a JSON string is also a valid TOML string. The
		// quoting prevents a label from injecting further keys.
		name, err := json.Marshal(u.Email)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(&b, "%s = \"%s\"\n", name, secret)
	}
	return b.Bytes(), nil
}

// RenderClient implements ProtocolDriver for the uri format, a link that Telegram
// opens directly.
func (MTProto) RenderClient(host Host, user UserCredential, format SubFormat) (*ClientOutbound, error) {
	if format != SubFormatURI {
		return nil, unsupportedFormat(mtprotoID, format)
	}
	s, err := checkMTProto(host.Inbound)
	if err != nil {
		return nil, err
	}
	if _, err := checkClientHost(host); err != nil {
		return nil, fmt.Errorf("mtproto: %w", err)
	}
	secret, err := s.userSecret(user)
	if err != nil {
		return nil, fmt.Errorf("mtproto: %w", err)
	}
	return &ClientOutbound{
		Format: format, Protocol: mtprotoID, Tag: clientTag(host),
		URI: "tg://proxy?server=" + escapeComponent(host.Domain) + "&port=" + strconv.Itoa(host.Port) + "&secret=" + secret,
	}, nil
}
