package protocol

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"path"
	"slices"
	"strings"
)

// This file holds what the drivers without Xray stream settings share: checks of the
// common inbound fields, their JSON Schema, key derivation and client host checks.

const (
	securityNone = "none"

	networkUDP    = "udp"
	networkTCPUDP = "tcp,udp"

	// listenLoopback replaces the public address of an inbound without users.
	listenLoopback = "127.0.0.1"
)

var (
	tcpOnly = []string{networkTCP}
	udpOnly = []string{networkUDP}
)

// detachedRuntime implements the runtime half of ProtocolDriver for drivers that only
// render configs. Process supervision belongs to the agent, which does not attach
// to these drivers yet.
type detachedRuntime struct{}

// HotSyncUsers implements ProtocolDriver. It always fails with ErrRuntimeUnavailable.
func (detachedRuntime) HotSyncUsers(context.Context, UserDiff) error {
	return fmt.Errorf("hot sync users: %w", ErrRuntimeUnavailable)
}

// CollectTraffic implements ProtocolDriver. It always fails with ErrRuntimeUnavailable.
func (detachedRuntime) CollectTraffic(context.Context) ([]UserTraffic, error) {
	return nil, fmt.Errorf("collect traffic: %w", ErrRuntimeUnavailable)
}

// checkPlainInbound validates the common fields and decodes the settings into the
// given struct. security is the only accepted value, and networks are the accepted
// ones; leaving either field empty selects the default.
func checkPlainInbound(in Inbound, protocolID, security string, networks []string, settings any) error {
	switch {
	case in.Protocol != "" && in.Protocol != protocolID:
		return fmt.Errorf("protocol: got %q, want %q", in.Protocol, protocolID)
	case strings.TrimSpace(in.Tag) == "":
		return errors.New("tag: must not be empty")
	case !validPort(in.ListenPort):
		return fmt.Errorf("listen_port: %d is not in 1-65535", in.ListenPort)
	case in.Network != "" && !slices.Contains(networks, in.Network):
		return fmt.Errorf("network: unsupported value %q", in.Network)
	case in.Security != "" && in.Security != security:
		return fmt.Errorf("security: got %q, want %q", in.Security, security)
	case in.Flow != "":
		return errors.New("flow: not supported")
	}
	// Silently ignoring these would make an admin believe that the inbound is
	// camouflaged although it is not.
	params := bytes.TrimSpace(in.TransportParams)
	if len(params) > 0 && !bytes.Equal(params, []byte("{}")) && !bytes.Equal(params, []byte("null")) {
		return errors.New("transport_params: not supported")
	}
	if in.RealityTarget != "" || in.RealityXver != 0 || in.RealityPrivateKey != "" || in.RealityPublicKey != "" ||
		len(in.RealityShortIDs) > 0 || in.RealityFingerprint != "" || in.RealitySpiderX != "" || len(in.SNIPool) > 0 ||
		in.RealityMLDSA65Seed != "" || in.RealityMLDSA65Verify != "" {
		return errors.New("reality settings and sni_pool are not supported")
	}
	if in.VLESSDecryption != "" || in.VLESSEncryption != "" {
		return errors.New("vless_decryption and vless_encryption: only supported by vless")
	}
	if in.Sniffing != nil {
		return errors.New("sniffing: not supported")
	}
	if err := decodeOptional(in.Settings, settings); err != nil {
		return fmt.Errorf("settings: %w", err)
	}
	return nil
}

// plainInboundSchema is the JSON Schema counterpart of checkPlainInbound. The first
// network is the default. properties is the JSON object with the settings, and
// required lists those that must be present.
func plainInboundSchema(title, description, security string, networks []string, properties string, required ...string) []byte {
	return plainInboundSchemaWithRules(title, description, security, networks, properties, "", required...)
}

// plainInboundSchemaWithRules is plainInboundSchema with conditional rules for the settings.
// rules is a JSON array for "allOf", or empty.
func plainInboundSchemaWithRules(
	title, description, security string, networks []string, properties, rules string, required ...string,
) []byte {
	if rules != "" {
		rules = ",\n      \"allOf\": " + rules
	}
	quote := func(v any) string {
		b, _ := json.Marshal(v) // strings and string slices always encode
		return string(b)
	}
	outer := []string{"tag", "listen_port"}
	if len(required) > 0 {
		outer = append(outer, "settings")
	}
	return []byte(`{
  "$schema": "` + jsonSchemaDraft + `",
  "title": ` + quote(title) + `,
  "description": ` + quote(description) + `,
  "type": "object",
  "required": ` + quote(outer) + `,
  "properties": {
    "tag": {"type": "string", "title": "Tag", "minLength": 1},
    "listen_port": {"type": "integer", "title": "Listen port", "minimum": 1, "maximum": 65535},
    "network": {"type": "string", "title": "Transport", "enum": ` + quote(networks) + `, "default": ` + quote(networks[0]) + `},
    "security": {"type": "string", "title": "Security", "enum": [` + quote(security) + `], "default": ` + quote(security) + `},
    "settings": {
      "type": "object",
      "title": "Protocol settings",
      "additionalProperties": false,
      "required": ` + quote(append([]string{}, required...)) + `,
      "properties": ` + properties + rules + `
    }
  }
}`)
}

// tlsFileProperties are the schema fragments of tlsFiles.
const tlsFileProperties = `
        "certificate_file": {"type": "string", "title": "Certificate file on the node", "pattern": "^/"},
        "key_file": {"type": "string", "title": "Key file on the node", "pattern": "^/"},
        "server_name": {"type": "string", "title": "TLS server name", "description": "Default: the host domain"}`

// tlsFiles are the TLS settings of the QUIC-based sidecars.
type tlsFiles struct {
	certificate
	ServerName string `json:"server_name"`
}

func (t tlsFiles) check() error {
	if !path.IsAbs(t.CertificateFile) || !path.IsAbs(t.KeyFile) {
		return errors.New("settings: certificate_file and key_file must be absolute paths")
	}
	if t.ServerName != "" && !IsFQDN(t.ServerName) {
		return fmt.Errorf("settings.server_name: %q is not a valid FQDN", t.ServerName)
	}
	return nil
}

// sni returns the name clients verify the certificate against. There is no insecure
// mode, so a host with a bare IP address needs an explicit server name.
func (t tlsFiles) sni(host Host) (string, error) {
	switch {
	case t.ServerName != "":
		return t.ServerName, nil
	case IsFQDN(host.Domain):
		return host.Domain, nil
	}
	return "", errors.New("host domain: must be an FQDN unless settings.server_name is set")
}

// deriveKey derives 32 bytes for one purpose from a server key and a user credential.
// Server and client configs are rendered independently, so both sides must compute
// the same value without storing it.
func deriveKey(serverKey []byte, purpose, credential string) []byte {
	mac := hmac.New(sha256.New, serverKey)
	_, _ = mac.Write([]byte("orbita/" + purpose + "|" + credential))
	return mac.Sum(nil)
}

// NormalizeAddress returns the form in which the address of a node or host is stored, and whether
// it is valid: a host name as it is, or an IP address in canonical form. An IPv6 address may come
// in brackets but is stored bare, since "address" fields of client configs need it that way;
// net.JoinHostPort adds the brackets wherever a port follows.
func NormalizeAddress(s string) (string, bool) {
	text, bracketed := strings.CutPrefix(s, "[")
	if bracketed {
		var closed bool
		if text, closed = strings.CutSuffix(text, "]"); !closed {
			return "", false
		}
	}
	addr, err := netip.ParseAddr(text)
	switch {
	case err != nil:
		return s, !bracketed && IsFQDN(s)
	case addr.Zone() != "" || bracketed && !addr.Is6():
		return "", false // a zone names an interface of one machine and means nothing to others
	}
	return addr.Unmap().String(), true
}

// checkClientHost validates the address that clients connect to and reports whether
// it is a host name.
func checkClientHost(host Host) (isFQDN bool, err error) {
	if !validPort(host.Port) {
		return false, fmt.Errorf("host port: %d is not in 1-65535", host.Port)
	}
	if IsFQDN(host.Domain) {
		return true, nil
	}
	// The address of a relay is swapped through DNS when it gets blocked, which an IP
	// address in client configs would prevent.
	if host.IsWhitelistRelay {
		return false, fmt.Errorf("host domain: allowlist relay requires an FQDN, got %q", host.Domain)
	}
	if _, err := netip.ParseAddr(host.Domain); err != nil {
		return false, fmt.Errorf("host domain: %q is neither an FQDN nor an IP address", host.Domain)
	}
	return false, nil
}

// checkUDPClientHost is checkClientHost for protocols that run over UDP. Allowlist
// relays forward only TCP, so such a host could never work.
func checkUDPClientHost(host Host) error {
	if host.IsWhitelistRelay {
		return errors.New("host: allowlist relays forward only TCP, but this protocol uses UDP")
	}
	_, err := checkClientHost(host)
	return err
}

// clientTag returns the outbound tag of a host. The "proxy-wl-" prefix is matched by
// the balancer cost rule, so other hosts get a prefix that can never collide with it.
func clientTag(host Host) string {
	if host.IsWhitelistRelay {
		return "proxy-wl-" + SanitizeSlug(host.Name)
	}
	return "proxy-direct-" + SanitizeSlug(host.Name)
}

// unsupportedFormat returns the error of RenderClient for formats without a rendering.
func unsupportedFormat(protocolID string, format SubFormat) error {
	return fmt.Errorf("%s: %w: %q", protocolID, ErrUnsupportedFormat, format)
}

// jsonOutbound encodes an Xray client outbound under the given tag.
func jsonOutbound(protocolID, tag string, outbound map[string]any) (*ClientOutbound, error) {
	outbound["tag"] = tag
	raw, err := json.Marshal(outbound)
	if err != nil {
		return nil, err
	}
	return &ClientOutbound{Format: SubFormatXray, Protocol: protocolID, Tag: tag, JSON: raw}, nil
}
