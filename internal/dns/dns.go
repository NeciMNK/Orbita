// Package dns chooses host names for new nodes and describes how they are published
// (spec/features/dns-auto-provisioning.md).
//
// Data flow: internal/api stores the Settings, collects the names that are in use and asks
// Settings.NextName for a free one. It then hands the addresses of the node to a Provider, which
// writes the records.
//
// Boundaries: the package is pure logic. It performs no requests and knows neither nodes nor
// hosts; the Cloudflare client that implements Provider lives in internal/wlrelay.
package dns

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	"github.com/NeciMNK/orbita/internal/protocol"
)

const (
	// ProviderNone only assigns names; the admin creates the records.
	ProviderNone = ""
	// ProviderCloudflare publishes records through the Cloudflare API.
	ProviderCloudflare = "cloudflare"

	// DefaultTemplate yields names such as de-node-1.
	DefaultTemplate = "{cc}-node-{n}"

	countryPlaceholder = "{cc}"
	numberPlaceholder  = "{n}"

	maxTokenLength = 512
	// longestNumber stands for any number when a template is checked, so that a name cannot become
	// too long only after many nodes were added.
	longestNumber = 999_999
)

// Errors of this package, to be tested with errors.Is. The message says what is wrong.
var (
	// ErrInvalid means that the settings or the country are malformed.
	ErrInvalid = errors.New("invalid value")
	// ErrNoBaseDomain means that there is no domain below which names could be assigned.
	ErrNoBaseDomain = errors.New("base_domain is not configured in the DNS settings")
)

var (
	zonePattern    = regexp.MustCompile(`^[0-9a-f]{32}$`)
	countryPattern = regexp.MustCompile(`^[a-z]{2}$`)
)

// Settings configures the automatic names. It contains a credential: it belongs into the state
// file, but never into a response, a log or the audit log.
type Settings struct {
	// Enabled assigns names also to nodes whose creator did not ask for one.
	Enabled           bool   `json:"enabled"`
	Provider          string `json:"provider"`
	BaseDomain        string `json:"base_domain"`
	ZoneID            string `json:"zone_id"`
	APIToken          string `json:"api_token"`
	SubdomainTemplate string `json:"subdomain_template"`
	// Proxied routes the names through the HTTP proxy of the provider, which breaks most VPN
	// protocols.
	Proxied bool `json:"proxied"`
}

// DefaultSettings returns the settings of a new panel: switched off.
func DefaultSettings() Settings { return Settings{SubdomainTemplate: DefaultTemplate} }

// Normalize validates the settings and returns their stored form. Errors wrap ErrInvalid and
// never contain the token.
func (s Settings) Normalize() (Settings, error) {
	s.BaseDomain = strings.ToLower(strings.TrimSpace(s.BaseDomain))
	s.SubdomainTemplate = strings.ToLower(strings.TrimSpace(s.SubdomainTemplate))
	if s.SubdomainTemplate == "" {
		s.SubdomainTemplate = DefaultTemplate
	}
	invalid := func(message string) (Settings, error) {
		return Settings{}, fmt.Errorf("%w: %s", ErrInvalid, message)
	}
	switch {
	case s.Provider != ProviderNone && s.Provider != ProviderCloudflare:
		return invalid("provider must be empty or cloudflare")
	case s.BaseDomain != "" && !protocol.IsFQDN(s.BaseDomain):
		return invalid("base_domain must be a domain such as example.com")
	case s.BaseDomain == "" && s.Enabled:
		return invalid("base_domain is required")
	case s.ZoneID != "" && !zonePattern.MatchString(s.ZoneID):
		return invalid("zone_id must be 32 lower-case hexadecimal digits")
	case len(s.APIToken) > maxTokenLength || strings.ContainsFunc(s.APIToken, func(r rune) bool { return r <= ' ' || r > '~' }):
		// A line break would otherwise end up in an HTTP header.
		return invalid("api_token must be printable ASCII without spaces")
	case strings.Count(s.SubdomainTemplate, numberPlaceholder) != 1:
		// Without a number, the second node of a country could not get a name.
		return invalid("subdomain_template must contain {n} exactly once")
	}
	base := s.BaseDomain
	if base == "" {
		base = "example.com" // the template has to be valid on its own, too
	}
	// Unknown placeholders fail here as well, since braces are not allowed in names.
	if !protocol.IsFQDN(s.label("zz", longestNumber) + "." + base) {
		return invalid("subdomain_template may contain only letters, digits, hyphens, dots, {cc} and {n}, and must give a valid host name")
	}
	return s, nil
}

// CanPublish reports whether records can be written, and not only names be assigned.
func (s Settings) CanPublish() bool {
	return s.Provider != ProviderNone && s.APIToken != "" && s.ZoneID != ""
}

func (s Settings) label(country string, number int) string {
	return strings.NewReplacer(countryPlaceholder, country, numberPlaceholder, strconv.Itoa(number)).Replace(s.SubdomainTemplate)
}

// Name is a host name chosen for a node.
type Name struct {
	FQDN   string `json:"fqdn"`
	Label  string `json:"label"` // FQDN without the base domain
	Number int    `json:"number"`
}

// NextName returns the name with the smallest positive number that is not in used. The names in
// used may have any case. The settings must be normalized.
func (s Settings) NextName(countryCode string, used []string) (Name, error) {
	if s.BaseDomain == "" {
		return Name{}, ErrNoBaseDomain
	}
	country := strings.ToLower(countryCode)
	if !countryPattern.MatchString(country) {
		return Name{}, fmt.Errorf("%w: country_code must be a two-letter code", ErrInvalid)
	}
	taken := make(map[string]bool, len(used))
	for _, name := range used {
		taken[strings.ToLower(name)] = true
	}
	// Complete names are compared instead of parsing numbers out of them: that stays correct for
	// every template. The loop ends, since each step needs another entry of taken.
	for number := 1; ; number++ {
		label := s.label(country, number)
		if fqdn := label + "." + s.BaseDomain; !taken[fqdn] {
			return Name{FQDN: fqdn, Label: label, Number: number}, nil
		}
	}
}

// AddressRecord is the desired A or AAAA record of a name; the family of IP decides which.
type AddressRecord struct {
	ZoneID  string
	Name    string
	IP      netip.Addr
	Proxied bool
}

// Provider publishes addresses.
type Provider interface {
	// UpsertAddress creates the record or changes the existing one. It returns only once the
	// provider has accepted it. Errors must not contain the credential.
	UpsertAddress(ctx context.Context, record AddressRecord) error
}

// ProviderFactory returns a provider for an API token. The token can change at any time in the
// panel, so a provider is created for each use.
type ProviderFactory func(apiToken string) (Provider, error)
