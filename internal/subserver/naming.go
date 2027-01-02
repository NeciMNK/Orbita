package subserver

// This file generates the names of subscription entries from what is known about the exit
// node, for example "🇩🇪 DE · Direct". Users choose by country and purpose, and names typed
// by different admins are rarely consistent.

import (
	"strconv"
	"strings"
)

const (
	nameSeparator = " · "
	relayLabel    = "🛡 Relay"
	mixedLabel    = "🌐 Auto"
)

// flag returns the emoji of a two-letter country code: the same letters as regional
// indicator symbols. It returns "" for anything else.
func flag(country string) string {
	if len(country) != 2 {
		return ""
	}
	var out strings.Builder
	for _, c := range []byte(country) {
		if c < 'A' || c > 'Z' {
			return ""
		}
		out.WriteRune('🇦' + rune(c-'A'))
	}
	return out.String()
}

// smartName returns the generated name of a host, or "" if its country is unknown and the
// name chosen by the admin is the best one. used counts the names given so far: clients
// reject duplicate names, so later ones get a number. The order of the source decides, which
// keeps names stable between updates.
func smartName(host Host, used map[string]int) string {
	country := flag(host.CountryCode)
	if country == "" {
		return ""
	}
	name := country + " " + host.CountryCode + nameSeparator
	switch {
	case host.IsWhitelistRelay:
		// Without the country: what matters is that it works during filtering.
		name = relayLabel
	case host.IsTransitRelay:
		name += "Transit"
	case host.Role == "gaming":
		name += "Gaming"
	default:
		name += "Direct"
	}
	used[name]++
	if n := used[name]; n > 1 {
		name += " " + strconv.Itoa(n)
	}
	return name
}

// autoName returns the name of the auto-selector over the given hosts: with the country if
// all are in the same one. Without generated names it keeps the technical name.
func autoName(nodes []*node) string {
	prefix := ""
	for i, n := range nodes {
		country, _, ok := strings.Cut(n.remark, nameSeparator)
		if !n.named || !ok {
			return autoBalancerTag
		}
		if i > 0 && country != prefix {
			prefix = ""
			break
		}
		prefix = country
	}
	if prefix == "" {
		return mixedLabel
	}
	return prefix + nameSeparator + "Auto"
}
