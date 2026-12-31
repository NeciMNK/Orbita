package acme

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/NeciMNK/orbita/internal/protocol"
)

const (
	maxDomains     = 20
	maxEmailLength = 254
	maxTokenLength = 256
	// challengePrefix is the label under which the authority looks for the proof (RFC 8555,
	// section 8.4).
	challengePrefix = "_acme-challenge."
	maxNameLength   = 253
)

// Errors that callers can tell apart. Their texts may be shown to admins.
var (
	ErrInvalid  = errors.New("invalid certificate request")
	ErrNotFound = errors.New("certificate not found")
	ErrBusy     = errors.New("the certificate is being issued right now")
	ErrTooMany  = errors.New("too many certificates")
)

var (
	zoneIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
	// localPartPattern leaves out characters with a meaning in mailto URLs, such as "?" and
	// ",": RFC 8555 allows neither header fields nor several addresses in a contact.
	localPartPattern = regexp.MustCompile(`^[A-Za-z0-9._+-]+$`)
)

// Request describes a certificate to be issued.
type Request struct {
	Domains   []string
	DNSZoneID string
	// DNSAPIToken is a credential, never log it. If empty, the default token is used.
	DNSAPIToken string
	Email       string // optional
	Staging     bool
	AutoRenew   bool
	// ApplyToSub makes the subscription server use the certificate once it is issued.
	ApplyToSub bool
}

// normalize validates a request. Errors wrap ErrInvalid and never quote the token.
func (r Request) normalize() (Request, error) {
	domains, err := normalizeDomains(r.Domains)
	if err != nil {
		return Request{}, err
	}
	r.Domains = domains
	if !zoneIDPattern.MatchString(r.DNSZoneID) {
		return Request{}, fmt.Errorf("%w: dns_zone_id must be 32 lower-case hexadecimal digits", ErrInvalid)
	}
	if r.Email != "" {
		local, domain, _ := strings.Cut(r.Email, "@")
		if len(r.Email) > maxEmailLength || !localPartPattern.MatchString(local) || !protocol.IsFQDN(domain) {
			return Request{}, fmt.Errorf("%w: email is not a valid address", ErrInvalid)
		}
	}
	if r.DNSAPIToken != "" && !validToken(r.DNSAPIToken) {
		return Request{}, fmt.Errorf("%w: the DNS API token must be printable ASCII without spaces", ErrInvalid)
	}
	return r, checkApplyToSub(r.ApplyToSub, r.Staging)
}

// checkApplyToSub refuses test certificates for the subscription server: no client trusts
// them, so all subscriptions would stop updating.
func checkApplyToSub(apply, staging bool) error {
	if apply && staging {
		return fmt.Errorf("%w: apply_to_sub is not possible with a staging certificate", ErrInvalid)
	}
	return nil
}

// normalizeDomains lower-cases the names and drops duplicates, which an authority would refuse.
func normalizeDomains(names []string) ([]string, error) {
	out := make([]string, 0, len(names))
	for _, name := range names {
		domain := strings.ToLower(name)
		base := baseDomain(domain)
		// IsFQDN also refuses IP addresses and, as "*" is no valid character, nested wildcards.
		if !protocol.IsFQDN(base) || len(challengePrefix+base) > maxNameLength {
			return nil, fmt.Errorf("%w: %q is not a domain name such as example.com or *.example.com", ErrInvalid, name)
		}
		if !slices.Contains(out, domain) {
			out = append(out, domain)
		}
	}
	if len(out) == 0 || len(out) > maxDomains {
		return nil, fmt.Errorf("%w: domains must contain 1 to %d names", ErrInvalid, maxDomains)
	}
	return out, nil
}

// baseDomain returns the name whose control has to be proven. For a wildcard, this is its parent.
func baseDomain(domain string) string { return strings.TrimPrefix(domain, "*.") }

// validToken keeps characters out that could break the Authorization header.
func validToken(token string) bool {
	return token != "" && len(token) <= maxTokenLength &&
		!strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r > '~' })
}
