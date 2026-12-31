package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
)

const amneziawgID = "amneziawg"

// AmneziaWG is the driver for AmneziaWG, a WireGuard variant that hides the fixed
// packet sizes and message types of the handshake. It runs as a sidecar configured by
// a wg-quick style file. Keys and addresses work as in the WireGuard driver.
type AmneziaWG struct{ detachedRuntime }

var _ ProtocolDriver = AmneziaWG{}

// NewAmneziaWG returns the AmneziaWG driver.
func NewAmneziaWG() AmneziaWG { return AmneziaWG{} }

// ID implements ProtocolDriver.
func (AmneziaWG) ID() string { return amneziawgID }

// DisplayName implements ProtocolDriver.
func (AmneziaWG) DisplayName() string { return "AmneziaWG" }

// RuntimeKind implements ProtocolDriver.
func (AmneziaWG) RuntimeKind() RuntimeKind { return RuntimeSidecarProcess }

// SettingsJSONSchema implements ProtocolDriver. S1-S2 and H1-H4 have no defaults on
// purpose: values shared by all installations would be a fingerprint themselves.
func (AmneziaWG) SettingsJSONSchema() []byte {
	return plainInboundSchema("AmneziaWG inbound",
		"Choose random values for S1, S2 and H1 to H4. H1 to H4 must differ, and S1 + 56 must not equal S2.",
		securityNone, udpOnly, "{"+wgSettingsProperties+`,
        "Jc": {"type": "integer", "title": "Junk packet count (Jc)", "minimum": 0, "maximum": 128, "default": 4},
        "Jmin": {"type": "integer", "title": "Minimum junk size (Jmin)", "minimum": 0, "maximum": 1279, "default": 40},
        "Jmax": {"type": "integer", "title": "Maximum junk size (Jmax)", "minimum": 1, "maximum": 1280, "default": 70},
        "S1": {"type": "integer", "title": "Handshake init padding (S1)", "minimum": 0, "maximum": 1132, "description": "Choose a random value"},
        "S2": {"type": "integer", "title": "Handshake response padding (S2)", "minimum": 0, "maximum": 1188, "description": "Random, but not S1 + 56"},
        "H1": {"type": "integer", "title": "Init message type (H1)", "minimum": 5, "maximum": 2147483647, "description": "Random, different from the other H values"},
        "H2": {"type": "integer", "title": "Response message type (H2)", "minimum": 5, "maximum": 2147483647},
        "H3": {"type": "integer", "title": "Cookie message type (H3)", "minimum": 5, "maximum": 2147483647},
        "H4": {"type": "integer", "title": "Data message type (H4)", "minimum": 5, "maximum": 2147483647}
      }`, "private_key", "Jc", "Jmin", "Jmax", "S1", "S2", "H1", "H2", "H3", "H4")
}

// awgParams are the obfuscation parameters. Pointers tell a missing value from zero.
type awgParams struct {
	Jc   *int64 `json:"Jc"`
	Jmin *int64 `json:"Jmin"`
	Jmax *int64 `json:"Jmax"`
	S1   *int64 `json:"S1"`
	S2   *int64 `json:"S2"`
	H1   *int64 `json:"H1"`
	H2   *int64 `json:"H2"`
	H3   *int64 `json:"H3"`
	H4   *int64 `json:"H4"`
}

func (p awgParams) check() error {
	const maxHeader = 1<<31 - 1
	for _, f := range []struct {
		name     string
		value    *int64
		min, max int64
	}{
		{"Jc", p.Jc, 0, 128}, {"Jmin", p.Jmin, 0, 1279}, {"Jmax", p.Jmax, 1, 1280},
		// The padded handshake messages of 148 and 92 bytes must fit into 1280 bytes.
		{"S1", p.S1, 0, 1132}, {"S2", p.S2, 0, 1188},
		// 1 to 4 are the message types of plain WireGuard.
		{"H1", p.H1, 5, maxHeader}, {"H2", p.H2, 5, maxHeader}, {"H3", p.H3, 5, maxHeader}, {"H4", p.H4, 5, maxHeader},
	} {
		if f.value == nil {
			return fmt.Errorf("settings.%s: is required", f.name)
		}
		if *f.value < f.min || *f.value > f.max {
			return fmt.Errorf("settings.%s: %d is not in %d-%d", f.name, *f.value, f.min, f.max)
		}
	}
	if *p.Jmin >= *p.Jmax {
		return errors.New("settings.Jmin: must be less than Jmax")
	}
	// Init and response differ by 56 bytes. With this combination both would have the
	// same size on the wire, which is a recognizable pattern again.
	if *p.S1+56 == *p.S2 {
		return errors.New("settings.S2: must not equal S1 + 56")
	}
	if seen := map[int64]bool{*p.H1: true, *p.H2: true, *p.H3: true, *p.H4: true}; len(seen) != 4 {
		return errors.New("settings: H1 to H4 must differ from each other")
	}
	return nil
}

// lines renders the [Interface] options. S and H must be equal on both sides, or the
// handshake fails, so server and client share this function.
func (p awgParams) lines() string {
	return fmt.Sprintf("Jc = %d\nJmin = %d\nJmax = %d\nS1 = %d\nS2 = %d\nH1 = %d\nH2 = %d\nH3 = %d\nH4 = %d\n",
		*p.Jc, *p.Jmin, *p.Jmax, *p.S1, *p.S2, *p.H1, *p.H2, *p.H3, *p.H4)
}

func checkAmneziaWG(in Inbound) (*wgServer, awgParams, error) {
	var settings struct {
		wgSettings
		awgParams
	}
	if err := checkPlainInbound(in, amneziawgID, securityNone, udpOnly, &settings); err != nil {
		return nil, awgParams{}, fmt.Errorf("amneziawg: %w", err)
	}
	s, err := newWGServer(settings.wgSettings, amneziawgID)
	if err != nil {
		return nil, awgParams{}, fmt.Errorf("amneziawg: %w", err)
	}
	if err := settings.awgParams.check(); err != nil {
		return nil, awgParams{}, fmt.Errorf("amneziawg: %w", err)
	}
	return s, settings.awgParams, nil
}

// ValidateInbound implements ProtocolDriver.
func (AmneziaWG) ValidateInbound(cfg json.RawMessage) error {
	in, err := decodeInbound(cfg)
	if err != nil {
		return fmt.Errorf("amneziawg: %w", err)
	}
	_, _, err = checkAmneziaWG(in)
	return err
}

// RenderServerConfig implements ProtocolDriver. It returns an awg-quick file.
func (AmneziaWG) RenderServerConfig(in Inbound, users []UserCredential) ([]byte, error) {
	s, params, err := checkAmneziaWG(in)
	if err != nil {
		return nil, err
	}
	out, err := s.serverConfig(in.ListenPort, users, params.lines())
	if err != nil {
		return nil, fmt.Errorf("amneziawg: %w", err)
	}
	return out, nil
}

// RenderClient implements ProtocolDriver for the wgconf format only: Xray cannot
// connect to AmneziaWG, and there is no common link format.
func (AmneziaWG) RenderClient(host Host, user UserCredential, format SubFormat) (*ClientOutbound, error) {
	if format != SubFormatWGConf {
		return nil, unsupportedFormat(amneziawgID, format)
	}
	s, params, err := checkAmneziaWG(host.Inbound)
	if err != nil {
		return nil, err
	}
	if err := checkUDPClientHost(host); err != nil {
		return nil, fmt.Errorf("amneziawg: %w", err)
	}
	c, err := s.client(user)
	if err != nil {
		return nil, fmt.Errorf("amneziawg: %w", err)
	}
	return &ClientOutbound{
		Format: format, Protocol: amneziawgID, Tag: clientTag(host), Config: s.clientConfig(host, c, params.lines()),
	}, nil
}
