package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
)

const (
	tuicID = "tuic"
	// tuicALPN makes the handshake look like ordinary HTTP/3.
	tuicALPN              = "h3"
	tuicDefaultCongestion = "bbr"
)

var tuicCongestion = []string{"bbr", "cubic", "new_reno"}

// TUIC is the driver for TUIC v5, a QUIC-based protocol run as a sidecar.
type TUIC struct{ detachedRuntime }

var _ ProtocolDriver = TUIC{}

// NewTUIC returns the TUIC driver.
func NewTUIC() TUIC { return TUIC{} }

// ID implements ProtocolDriver.
func (TUIC) ID() string { return tuicID }

// DisplayName implements ProtocolDriver.
func (TUIC) DisplayName() string { return "TUIC v5" }

// RuntimeKind implements ProtocolDriver.
func (TUIC) RuntimeKind() RuntimeKind { return RuntimeSidecarProcess }

// SettingsJSONSchema implements ProtocolDriver.
func (TUIC) SettingsJSONSchema() []byte {
	return plainInboundSchema("TUIC v5 inbound", "TUIC v5 over QUIC.", securityTLS, udpOnly, `{`+tlsFileProperties+`,
        "congestion_control": {
          "type": "string", "title": "Congestion control", "enum": ["bbr", "cubic", "new_reno"], "default": "bbr"
        },
        "alpn": {
          "type": "array", "title": "ALPN", "description": "Default: h3", "maxItems": 1,
          "items": {"type": "string", "enum": ["h3"]}
        }
      }`, "certificate_file", "key_file")
}

type tuicSettings struct {
	tlsFiles
	CongestionControl string   `json:"congestion_control"`
	ALPN              []string `json:"alpn"`
}

func checkTUIC(in Inbound) (tuicSettings, error) {
	var s tuicSettings
	if err := checkPlainInbound(in, tuicID, securityTLS, udpOnly, &s); err != nil {
		return s, fmt.Errorf("tuic: %w", err)
	}
	if err := s.tlsFiles.check(); err != nil {
		return s, fmt.Errorf("tuic: %w", err)
	}
	if s.CongestionControl == "" {
		s.CongestionControl = tuicDefaultCongestion
	}
	if !slices.Contains(tuicCongestion, s.CongestionControl) {
		return s, fmt.Errorf("tuic: settings.congestion_control: unsupported value %q", s.CongestionControl)
	}
	if len(s.ALPN) == 0 {
		s.ALPN = []string{tuicALPN}
	}
	if !slices.Equal(s.ALPN, []string{tuicALPN}) {
		return s, fmt.Errorf("tuic: settings.alpn: only %q is supported", tuicALPN)
	}
	return s, nil
}

// ValidateInbound implements ProtocolDriver.
func (TUIC) ValidateInbound(cfg json.RawMessage) error {
	in, err := decodeInbound(cfg)
	if err != nil {
		return fmt.Errorf("tuic: %w", err)
	}
	_, err = checkTUIC(in)
	return err
}

// tuicAccount returns UUID and password. The UUID identifies the user and the password
// proves it; without a separate password both are the same secret, which TLS protects.
// The UUID is lower case, because the server compares it as a map key.
func tuicAccount(u UserCredential) (uuid, password string, err error) {
	if !uuidPattern.MatchString(u.UUID) {
		return "", "", errors.New("user has an invalid UUID")
	}
	password, err = trojanPassword(u)
	return strings.ToLower(u.UUID), password, err
}

// RenderServerConfig implements ProtocolDriver. It returns the JSON config of
// tuic-server.
func (TUIC) RenderServerConfig(in Inbound, users []UserCredential) ([]byte, error) {
	s, err := checkTUIC(in)
	if err != nil {
		return nil, err
	}
	sorted, err := sortedUsers(users)
	if err != nil {
		return nil, fmt.Errorf("tuic: %w", err)
	}
	accounts := make(map[string]string, len(sorted))
	for _, u := range sorted {
		uuid, password, err := tuicAccount(u)
		if err != nil {
			return nil, fmt.Errorf("tuic: user %q: %w", u.Email, err)
		}
		if _, taken := accounts[uuid]; taken {
			return nil, fmt.Errorf("tuic: user %q has the same UUID as another user", u.Email)
		}
		accounts[uuid] = password
	}
	return json.Marshal(map[string]any{
		"server":             "[::]:" + strconv.Itoa(in.ListenPort),
		"dual_stack":         true,
		"users":              accounts,
		"certificate":        s.CertificateFile,
		"private_key":        s.KeyFile,
		"congestion_control": s.CongestionControl,
		"alpn":               s.ALPN,
		// 0-RTT data can be replayed by an observer.
		"zero_rtt_handshake": false,
		"log_level":          "warn",
	})
}

// RenderClient implements ProtocolDriver for the uri format.
func (TUIC) RenderClient(host Host, user UserCredential, format SubFormat) (*ClientOutbound, error) {
	if format != SubFormatURI {
		return nil, unsupportedFormat(tuicID, format)
	}
	s, err := checkTUIC(host.Inbound)
	if err != nil {
		return nil, err
	}
	if err := checkUDPClientHost(host); err != nil {
		return nil, fmt.Errorf("tuic: %w", err)
	}
	sni, err := s.sni(host)
	if err != nil {
		return nil, fmt.Errorf("tuic: %w", err)
	}
	uuid, password, err := tuicAccount(user)
	if err != nil {
		return nil, fmt.Errorf("tuic: %w", err)
	}
	return &ClientOutbound{
		Format: format, Protocol: tuicID, Tag: clientTag(host),
		URI: "tuic://" + uuid + ":" + escapeComponent(password) +
			"@" + net.JoinHostPort(host.Domain, strconv.Itoa(host.Port)) +
			"?congestion_control=" + s.CongestionControl + "&alpn=" + tuicALPN +
			"&udp_relay_mode=native&sni=" + escapeComponent(sni) +
			"#" + escapeComponent(DisplayName(host.Name)),
	}, nil
}
