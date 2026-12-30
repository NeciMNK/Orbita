// Package routingpreset decides which client traffic bypasses the tunnel.
//
// Data flow: an admin edits a Preset through internal/api, which normalizes it
// before storing. internal/subserver then turns it into client rules with the
// emitters in emitters.go, one per client family.
//
// Boundaries: the package knows no country, provider or service. Regional domain
// lists are supplied by the operator as Profiles. All emitted values are typed;
// serializing them safely is the job of the caller.
package routingpreset

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/NeciMNK/orbita/internal/protocol"
)

const (
	// NoProfile is the regional profile that adds no domains.
	NoProfile = "none"
	// MaxCustomDomains bounds the size of every generated subscription.
	MaxCustomDomains = 1000
	// maxProfileDomains bounds an operator-supplied regional list.
	maxProfileDomains = 10_000
)

// Preset is a client routing policy. The zero value sends everything through the
// tunnel; Default returns the recommended policy.
type Preset struct {
	// BlockQUICUDP443 rejects UDP port 443, so that browsers fall back to TCP,
	// which performs far better inside a TCP-based tunnel.
	BlockQUICUDP443 bool `json:"block_quic_udp443"`
	// DirectLocalDefault keeps private networks and local names off the tunnel.
	DirectLocalDefault bool `json:"direct_local_default"`
	// RegionalProfile names an operator-supplied domain list, or is NoProfile.
	RegionalProfile string `json:"regional_profile"`
	// CustomDirectDomains are domain suffixes: "example.com" also covers all of
	// its subdomains.
	CustomDirectDomains []string `json:"custom_direct_domains"`
	// BittorrentDirect sends BitTorrent outside the tunnel. When false the traffic
	// gets no special treatment and is tunneled like any other.
	BittorrentDirect bool `json:"bittorrent_direct"`

	// RegionalDomains is the resolved content of RegionalProfile, see
	// Profiles.Resolve. It is never read from or written to API documents.
	RegionalDomains []string `json:"-"`
}

// Default returns the policy for users without a preset. It equals the column
// defaults of the routing_presets table.
func Default() Preset {
	return Preset{
		BlockQUICUDP443: true, DirectLocalDefault: true, BittorrentDirect: true, RegionalProfile: NoProfile,
	}
}

var (
	profileNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	// labelPattern matches a single-label suffix. It must start with a letter, so
	// that no number or part of an IP address passes as a domain.
	labelPattern = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

// NormalizeDomain returns the canonical (lower-case, no leading dot) form of a
// domain suffix, or an error.
//
// This is a security boundary: the value ends up in Xray, Sing-box and Clash
// configs. Clients give prefixes such as "regexp:" and "ext:" a meaning, up to
// loading files, and Clash rules are comma-separated text. Accepting only the
// characters of host names excludes all of that along with quotes, line breaks
// and other YAML or JSON syntax.
func NormalizeDomain(domain string) (string, error) {
	if strings.Contains(domain, ":") {
		return "", fmt.Errorf("%q: matcher prefixes such as regexp: or ext: are not allowed", domain)
	}
	suffix := strings.ToLower(strings.TrimPrefix(domain, "."))
	if !protocol.IsFQDN(suffix) && !labelPattern.MatchString(suffix) {
		return "", fmt.Errorf("%q is not a valid domain or domain suffix", domain)
	}
	return suffix, nil
}

// normalizeDomains normalizes a list and drops duplicates, keeping the order. The
// result is never nil, so that it is encoded as [] in JSON.
func normalizeDomains(domains []string, limit int) ([]string, error) {
	if len(domains) > limit {
		return nil, fmt.Errorf("more than %d domains", limit)
	}
	out := make([]string, 0, len(domains))
	seen := make(map[string]bool, len(domains))
	for _, domain := range domains {
		suffix, err := NormalizeDomain(domain)
		if err != nil {
			return nil, err
		}
		if !seen[suffix] {
			seen[suffix] = true
			out = append(out, suffix)
		}
	}
	return out, nil
}

// Normalize validates the preset and returns its canonical form. An empty
// regional profile becomes NoProfile. Whether a named profile exists is checked
// by Profiles.Resolve.
func (p Preset) Normalize() (Preset, error) {
	if p.RegionalProfile == "" {
		p.RegionalProfile = NoProfile
	}
	if !profileNamePattern.MatchString(p.RegionalProfile) {
		return Preset{}, errors.New("regional_profile: must be 1-32 characters of a-z, 0-9, _ and -")
	}
	domains, err := normalizeDomains(p.CustomDirectDomains, MaxCustomDomains)
	if err != nil {
		return Preset{}, fmt.Errorf("custom_direct_domains: %w", err)
	}
	p.CustomDirectDomains = domains
	return p, nil
}

// Profiles maps the name of a regional profile to its domain suffixes. The nil
// value knows only NoProfile.
type Profiles map[string][]string

// LoadProfiles reads profiles from a JSON file of the form
// {"profile-name": ["example.com", ...]}. Keeping the lists out of the binary
// leaves the choice of regions and domains entirely to the operator.
func LoadProfiles(path string) (Profiles, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var raw map[string][]string
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("regional profiles: %w", err)
	}
	profiles := make(Profiles, len(raw))
	for name, domains := range raw {
		if name == NoProfile || !profileNamePattern.MatchString(name) {
			return nil, fmt.Errorf("regional profiles: invalid name %q", name)
		}
		if profiles[name], err = normalizeDomains(domains, maxProfileDomains); err != nil {
			return nil, fmt.Errorf("regional profile %q: %w", name, err)
		}
	}
	return profiles, nil
}

// Resolve returns the domains of a profile and whether the profile exists. The
// caller must not modify the result.
func (p Profiles) Resolve(name string) ([]string, bool) {
	if name == NoProfile || name == "" {
		return nil, true
	}
	domains, ok := p[name]
	return domains, ok
}

// directDomains returns every domain suffix that bypasses the tunnel. Values that
// are not valid are dropped even though stored presets are already normalized: a
// caller that forgot Normalize must not open the injection hole again.
func (p Preset) directDomains() []string {
	var candidates []string
	if p.DirectLocalDefault {
		candidates = slices.Clone(localSuffixes)
	}
	candidates = append(candidates, p.RegionalDomains...)
	candidates = append(candidates, p.CustomDirectDomains...)

	out := make([]string, 0, len(candidates))
	seen := make(map[string]bool, len(candidates))
	for _, candidate := range candidates {
		if suffix, err := NormalizeDomain(candidate); err == nil && !seen[suffix] {
			seen[suffix] = true
			out = append(out, suffix)
		}
	}
	return out
}
