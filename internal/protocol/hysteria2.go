package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
)

const (
	hysteria2ID = "hysteria2"
	// hysteria2MinObfs is the shortest password that Salamander accepts.
	hysteria2MinObfs = 4
)

// Hysteria2 is the driver for Hysteria 2, a QUIC-based protocol run as a sidecar. The
// server asks an HTTP callback about each new connection, so adding, expiring or
// blocking a user needs neither a new config nor a restart.
type Hysteria2 struct{ detachedRuntime }

var _ ProtocolDriver = Hysteria2{}

// NewHysteria2 returns the Hysteria 2 driver.
func NewHysteria2() Hysteria2 { return Hysteria2{} }

// ID implements ProtocolDriver.
func (Hysteria2) ID() string { return hysteria2ID }

// DisplayName implements ProtocolDriver.
func (Hysteria2) DisplayName() string { return "Hysteria 2" }

// RuntimeKind implements ProtocolDriver.
func (Hysteria2) RuntimeKind() RuntimeKind { return RuntimeSidecarProcess }

// SettingsJSONSchema implements ProtocolDriver.
func (Hysteria2) SettingsJSONSchema() []byte {
	return plainInboundSchema("Hysteria 2 inbound", "Users are checked by the HTTP callback.",
		securityTLS, udpOnly, `{`+tlsFileProperties+`,
        "auth_url": {
          "type": "string", "title": "Authentication callback URL", "pattern": "^https?://",
          "description": "https://, or http:// on a loopback address such as 127.0.0.1"
        },
        "obfs_password": {
          "type": "string", "title": "Salamander obfuscation password", "writeOnly": true, "minLength": 4,
          "description": "Optional. Hides QUIC, but the server then no longer looks like an HTTP/3 site"
        }
      }`, "certificate_file", "key_file", "auth_url")
}

type hysteria2Settings struct {
	tlsFiles
	AuthURL      string `json:"auth_url"`
	ObfsPassword string `json:"obfs_password"`
}

func checkHysteria2(in Inbound) (hysteria2Settings, error) {
	var s hysteria2Settings
	if err := checkPlainInbound(in, hysteria2ID, securityTLS, udpOnly, &s); err != nil {
		return s, fmt.Errorf("hysteria2: %w", err)
	}
	if err := s.tlsFiles.check(); err != nil {
		return s, fmt.Errorf("hysteria2: %w", err)
	}
	if err := checkCallbackURL(s.AuthURL); err != nil {
		return s, fmt.Errorf("hysteria2: settings.auth_url: %w", err)
	}
	if s.ObfsPassword != "" && len(s.ObfsPassword) < hysteria2MinObfs {
		return s, fmt.Errorf("hysteria2: settings.obfs_password: must have at least %d characters", hysteria2MinObfs)
	}
	return s, nil
}

// checkCallbackURL requires HTTPS or a loopback address, because each callback request
// carries the credential of a user. The URL is not quoted in errors, as it may itself
// contain a secret.
func checkCallbackURL(text string) error {
	u, err := url.Parse(text)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return errors.New("must be an absolute http or https URL without user info and fragment")
	}
	if u.Scheme == "https" || u.Scheme == "http" && isLoopbackIP(u.Hostname()) {
		return nil
	}
	return errors.New("must use https unless the host is a loopback IP address")
}

// isLoopbackIP accepts only literal addresses. A name, even localhost, could resolve
// to something else.
func isLoopbackIP(host string) bool {
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Zone() == "" && addr.Unmap().IsLoopback()
}

// ValidateInbound implements ProtocolDriver.
func (Hysteria2) ValidateInbound(cfg json.RawMessage) error {
	in, err := decodeInbound(cfg)
	if err != nil {
		return fmt.Errorf("hysteria2: %w", err)
	}
	_, err = checkHysteria2(in)
	return err
}

// RenderServerConfig implements ProtocolDriver. The result is JSON and thereby also
// valid YAML. It does not contain the users, who are known to the callback.
func (Hysteria2) RenderServerConfig(in Inbound, users []UserCredential) ([]byte, error) {
	s, err := checkHysteria2(in)
	if err != nil {
		return nil, err
	}
	if _, err := sortedUsers(users); err != nil {
		return nil, fmt.Errorf("hysteria2: %w", err)
	}
	config := map[string]any{
		"listen": ":" + strconv.Itoa(in.ListenPort),
		"tls":    map[string]any{"cert": s.CertificateFile, "key": s.KeyFile},
		"auth": map[string]any{
			"type": "http",
			"http": map[string]any{"url": s.AuthURL, "insecure": false},
		},
	}
	if s.ObfsPassword != "" {
		config["obfs"] = map[string]any{
			"type": "salamander", "salamander": map[string]any{"password": s.ObfsPassword},
		}
	}
	return json.Marshal(config)
}

// RenderClient implements ProtocolDriver for the uri format.
func (Hysteria2) RenderClient(host Host, user UserCredential, format SubFormat) (*ClientOutbound, error) {
	if format != SubFormatURI {
		return nil, unsupportedFormat(hysteria2ID, format)
	}
	s, err := checkHysteria2(host.Inbound)
	if err != nil {
		return nil, err
	}
	if err := checkUDPClientHost(host); err != nil {
		return nil, fmt.Errorf("hysteria2: %w", err)
	}
	sni, err := s.sni(host)
	if err != nil {
		return nil, fmt.Errorf("hysteria2: %w", err)
	}
	secret, err := trojanPassword(user)
	if err != nil {
		return nil, fmt.Errorf("hysteria2: %w", err)
	}
	query := "sni=" + escapeComponent(sni)
	if s.ObfsPassword != "" {
		query += "&obfs=salamander&obfs-password=" + escapeComponent(s.ObfsPassword)
	}
	return &ClientOutbound{
		Format: format, Protocol: hysteria2ID, Tag: clientTag(host),
		URI: "hysteria2://" + escapeComponent(secret) + "@" + net.JoinHostPort(host.Domain, strconv.Itoa(host.Port)) +
			"/?" + query + "#" + escapeComponent(DisplayName(host.Name)),
	}, nil
}
