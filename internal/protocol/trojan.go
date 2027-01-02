package protocol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

const trojanID = "trojan"

// Trojan is the driver for the Trojan protocol on Xray-core.
type Trojan struct{}

var _ ProtocolDriver = Trojan{}

// NewTrojan returns the Trojan driver.
func NewTrojan() Trojan { return Trojan{} }

// ID implements ProtocolDriver.
func (Trojan) ID() string { return trojanID }

// DisplayName implements ProtocolDriver.
func (Trojan) DisplayName() string { return "Trojan" }

// RuntimeKind implements ProtocolDriver.
func (Trojan) RuntimeKind() RuntimeKind { return RuntimeXrayNative }

// SettingsJSONSchema implements ProtocolDriver.
func (Trojan) SettingsJSONSchema() []byte {
	return xrayInboundSchema("Trojan inbound", "", "", "")
}

// ValidateInbound implements ProtocolDriver.
func (Trojan) ValidateInbound(cfg json.RawMessage) error {
	in, err := decodeInbound(cfg)
	if err != nil {
		return fmt.Errorf("trojan: %w", err)
	}
	_, err = checkTrojan(in)
	return err
}

func checkTrojan(in Inbound) (*xrayInbound, error) {
	if in.Flow != "" {
		return nil, fmt.Errorf("trojan: flow: not supported, got %q", in.Flow)
	}
	x, err := checkXrayInbound(in, trojanID)
	if err != nil {
		return nil, fmt.Errorf("trojan: %w", err)
	}
	return x, nil
}

func trojanPassword(u UserCredential) (string, error) {
	if u.Password != "" {
		return u.Password, nil
	}
	if uuidPattern.MatchString(u.UUID) {
		return u.UUID, nil
	}
	return "", errors.New("user has neither a password nor a valid UUID")
}

// RenderServerConfig implements ProtocolDriver. It returns one Xray inbound
// object, to be placed in the "inbounds" array of the node config.
func (Trojan) RenderServerConfig(in Inbound, users []UserCredential) ([]byte, error) {
	x, err := checkTrojan(in)
	if err != nil {
		return nil, err
	}
	sorted, err := sortedUsers(users)
	if err != nil {
		return nil, fmt.Errorf("trojan: %w", err)
	}
	clients := make([]map[string]any, 0, len(sorted))
	for _, u := range sorted {
		password, err := trojanPassword(u)
		if err != nil {
			return nil, fmt.Errorf("trojan: user %q: %w", u.Email, err)
		}
		clients = append(clients, map[string]any{"password": password, "email": u.Email})
	}
	return x.renderServer(trojanID, map[string]any{"clients": clients})
}

// RenderClient implements ProtocolDriver for the xray and uri formats.
func (Trojan) RenderClient(host Host, user UserCredential, format SubFormat) (*ClientOutbound, error) {
	x, err := checkTrojan(host.Inbound)
	if err != nil {
		return nil, err
	}
	password, err := trojanPassword(user)
	if err != nil {
		return nil, fmt.Errorf("trojan: %w", err)
	}
	endpoint, err := newClientEndpoint(x, host, password)
	if err != nil {
		return nil, fmt.Errorf("trojan: %w", err)
	}
	settings := map[string]any{"servers": []any{map[string]any{
		"address":  host.Domain,
		"port":     host.Port,
		"password": password,
	}}}
	return endpoint.render(trojanID, format, password, settings, nil)
}

// HotSyncUsers implements ProtocolDriver. The Xray gRPC client arrives with the
// phase 2 agent; until then no runtime is attached.
func (Trojan) HotSyncUsers(context.Context, UserDiff) error {
	return fmt.Errorf("trojan: hot sync users: %w", ErrRuntimeUnavailable)
}

// CollectTraffic implements ProtocolDriver; see HotSyncUsers.
func (Trojan) CollectTraffic(context.Context) ([]UserTraffic, error) {
	return nil, fmt.Errorf("trojan: collect traffic: %w", ErrRuntimeUnavailable)
}
