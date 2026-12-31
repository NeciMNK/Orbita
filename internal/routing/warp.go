package routing

// This file holds the WARP exit of a node: a WireGuard tunnel through which the node
// sends all or selected traffic, so that websites see the address of the WARP network
// instead of that of the server.

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"

	"github.com/NeciMNK/orbita/internal/protocol"
)

// WarpMode selects the traffic that uses WARP.
type WarpMode string

// WARP modes.
const (
	// WarpAll sends everything that leaves the cluster at the node through WARP.
	WarpAll WarpMode = "all"
	// WarpDomains sends only the configured domains through WARP.
	WarpDomains WarpMode = "domains"
)

// Defaults for WARP. They are the same for every account; only the private key and the
// IPv6 address are personal.
const (
	defaultWarpEndpoint  = "engage.cloudflareclient.com:2408"
	defaultWarpPublicKey = "bmXOC+F1FxEMF9dyiK2H5/1SUtzH0JuVo51h2wPfgyo="
	defaultWarpAddress   = "172.16.0.2/32"
	defaultWarpMTU       = 1280
	maxWarpMTU           = 1500
)

// WarpConfig is the WARP setting of one node.
type WarpConfig struct {
	Enabled bool     `json:"enabled"`
	Mode    WarpMode `json:"mode"`
	Domains []string `json:"domains"` // for WarpDomains
	// Endpoint is the host:port of the WireGuard server.
	Endpoint      string `json:"endpoint"`
	PeerPublicKey string `json:"peer_public_key"`
	// PrivateKey is a credential. It goes to the node, but never into API responses or
	// the audit log.
	PrivateKey string `json:"private_key,omitempty"`
	// Addresses are the addresses of the node inside the tunnel, in CIDR notation.
	Addresses []string `json:"addresses"`
	// Reserved is the client ID of the account: empty or three bytes.
	Reserved []int `json:"reserved"`
	MTU      int   `json:"mtu"`
}

// Normalize fills in defaults and validates the configuration. A disabled one may lack
// the private key and the domains, to be finished later.
func (w WarpConfig) Normalize() (WarpConfig, error) {
	if w.Mode == "" {
		w.Mode = WarpAll
	}
	if w.Endpoint == "" {
		w.Endpoint = defaultWarpEndpoint
	}
	if w.PeerPublicKey == "" {
		w.PeerPublicKey = defaultWarpPublicKey
	}
	if len(w.Addresses) == 0 {
		w.Addresses = []string{defaultWarpAddress}
	}
	if w.MTU == 0 {
		w.MTU = defaultWarpMTU
	}
	w.Reserved = append([]int{}, w.Reserved...) // never null in JSON
	domains, err := normalizeDomains(w.Domains)
	if err != nil {
		return WarpConfig{}, err
	}
	w.Domains = domains

	switch {
	case w.Mode != WarpAll && w.Mode != WarpDomains:
		return WarpConfig{}, errors.New("mode must be all or domains")
	case w.Enabled && w.Mode == WarpDomains && len(w.Domains) == 0:
		return WarpConfig{}, errors.New("domains must not be empty in mode domains")
	case !validEndpoint(w.Endpoint):
		return WarpConfig{}, errors.New("endpoint must be a host name or IP address with a port")
	case !validWireGuardKey(w.PeerPublicKey):
		return WarpConfig{}, errors.New("peer_public_key must be a base64 WireGuard key")
	case w.Enabled && w.PrivateKey == "":
		return WarpConfig{}, errors.New("private_key is required to enable WARP")
	case w.PrivateKey != "" && !validWireGuardKey(w.PrivateKey):
		return WarpConfig{}, errors.New("private_key must be a base64 WireGuard key") // never echo the value
	case w.MTU < 1280 || w.MTU > maxWarpMTU:
		return WarpConfig{}, fmt.Errorf("mtu must be between 1280 and %d", maxWarpMTU)
	case len(w.Reserved) != 0 && len(w.Reserved) != 3:
		return WarpConfig{}, errors.New("reserved must be empty or contain three bytes")
	case slices.ContainsFunc(w.Reserved, func(b int) bool { return b < 0 || b > 255 }):
		return WarpConfig{}, errors.New("reserved must contain values from 0 to 255")
	case len(w.Addresses) > 2:
		return WarpConfig{}, errors.New("addresses may contain one IPv4 and one IPv6 address")
	}
	for _, a := range w.Addresses {
		if _, err := netip.ParsePrefix(a); err != nil {
			return WarpConfig{}, errors.New("addresses must be in CIDR notation such as 172.16.0.2/32")
		}
	}
	return w, nil
}

func validWireGuardKey(key string) bool {
	raw, err := base64.StdEncoding.DecodeString(key)
	return err == nil && len(raw) == 32
}

func validEndpoint(endpoint string) bool {
	host, portText, err := net.SplitHostPort(endpoint)
	if err != nil {
		return false
	}
	if port, err := strconv.ParseUint(portText, 10, 16); err != nil || port == 0 {
		return false
	}
	_, err = netip.ParseAddr(host)
	return err == nil || protocol.IsFQDN(host)
}

// outbound returns the Xray WireGuard outbound.
func (w WarpConfig) outbound() map[string]any {
	hasV4, hasV6 := false, false
	for _, a := range w.Addresses {
		if prefix, err := netip.ParsePrefix(a); err == nil {
			hasV4 = hasV4 || prefix.Addr().Is4()
			hasV6 = hasV6 || prefix.Addr().Is6()
		}
	}
	// Resolve only to address families that the tunnel has an address for. Otherwise
	// dual-stack websites would fail at random.
	strategy := "ForceIPv4v6"
	switch {
	case !hasV6:
		strategy = "ForceIPv4"
	case !hasV4:
		strategy = "ForceIPv6"
	}
	settings := map[string]any{
		"secretKey": w.PrivateKey, "address": w.Addresses, "mtu": w.MTU, "domainStrategy": strategy,
		"peers": []any{map[string]any{"publicKey": w.PeerPublicKey, "endpoint": w.Endpoint}},
		// The kernel tunnel needs privileges and changes the routing table of the node.
		"noKernelTun": true,
	}
	if len(w.Reserved) > 0 {
		settings["reserved"] = w.Reserved
	}
	return map[string]any{"tag": tagWarp, "protocol": "wireguard", "settings": settings}
}
