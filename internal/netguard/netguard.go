// Package netguard holds the address rules against server-side request forgery (SSRF).
//
// The panel connects to addresses that admins enter: webhook targets and APIs of hosting providers.
// Without a check, they could make it talk to services that only trust the local network.
//
// Boundary: the package only decides about addresses. Callers must ask it at connect time, for the
// address that a name resolved to, because a DNS answer can change after any earlier check.
package netguard

import (
	"net/netip"
	"slices"
)

// blockedPrefixes lists special-purpose ranges (IANA registries) that the predicates of
// netip do not cover. The IPv6 translation ranges can lead to internal IPv4 addresses.
var blockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("fec0::/10"),
}

// IsPublic reports whether an address is reachable on the Internet. It refuses, among
// others, loopback, private and link-local addresses, the latter including the cloud
// metadata service 169.254.169.254.
func IsPublic(addr netip.Addr) bool {
	addr = addr.Unmap().WithZone("") // ::ffff:127.0.0.1 is 127.0.0.1
	if !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return false
	}
	return !slices.ContainsFunc(blockedPrefixes, func(p netip.Prefix) bool { return p.Contains(addr) })
}
