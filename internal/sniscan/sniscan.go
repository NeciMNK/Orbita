// Package sniscan tests whether public web sites are suitable as Reality targets.
//
// Data flow: ParseTarget validates the input of an admin. Scanner resolves the name, refuses
// addresses that are not public, performs a real TLS handshake and describes the result. Find
// does that for several candidates at once and ranks them.
//
// Boundaries: the target comes from an API request, so without the address checks an operator
// could use the panel to explore its private network (SSRF). Connections always go to an address
// that was checked, never to a name that could resolve differently a moment later. No HTTP request
// is sent and no data besides the certificate is read. The scan does not use the outbound proxy
// of the panel, because latency and reachability of the server itself are what matters.
package sniscan

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NeciMNK/orbita/internal/protocol"
)

const (
	// ScanTimeout limits a single scan, and findTimeout each candidate of Find.
	ScanTimeout = 5 * time.Second
	findTimeout = 4 * time.Second
	findWorkers = 6
	// MaxCandidates keeps Find below the write timeout of the API server: 30 candidates need at
	// most 5 rounds of 4 seconds.
	MaxCandidates = 30

	defaultPort = "443"
	maxSANs     = 100
)

var (
	// ErrInvalidTarget means that a target is not host or host:port with a public host name.
	ErrInvalidTarget = errors.New("target must be a fully qualified domain name with an optional port")
	// ErrForbiddenTarget means that the name leads to an address that must not be probed.
	ErrForbiddenTarget = errors.New("target resolves to a private, local or reserved address")
)

// defaultCandidates are neutral, highly available sites that offer TLS 1.3 and HTTP/2.
var defaultCandidates = []string{
	"www.microsoft.com", "www.apple.com", "www.cloudflare.com", "aws.amazon.com", "dl.google.com",
	"cdn.jsdelivr.net", "www.oracle.com", "www.nvidia.com", "www.amd.com", "www.cisco.com",
}

// DefaultCandidates returns the list that Find is meant for if the admin has no own one.
func DefaultCandidates() []string { return slices.Clone(defaultCandidates) }

// Result is the SNIScanResult schema of api/openapi.yaml.
type Result struct {
	Target string `json:"target"` // host:port
	TLS13  bool   `json:"tls13"`
	H2     bool   `json:"h2"`
	// X25519 includes the hybrid X25519MLKEM768.
	X25519     bool     `json:"x25519"`
	CertValid  bool     `json:"cert_valid"`
	Issuer     string   `json:"issuer"`
	SANDomains []string `json:"san_domains"` // never null in JSON
	LatencyMS  int64    `json:"latency_ms"`  // of connection and handshake, without DNS
	// RealitySuitable means TLS 1.3, HTTP/2 and a valid certificate.
	RealitySuitable bool   `json:"reality_suitable"`
	Error           string `json:"error"` // why there is no complete result, else empty
}

// ParseTarget returns the normalized host:port. The port defaults to 443. IP addresses are
// refused, because Reality needs a server name.
func ParseTarget(text string) (string, error) {
	host, port := strings.ToLower(strings.TrimSpace(text)), defaultPort
	if strings.Contains(host, ":") {
		var err error
		if host, port, err = net.SplitHostPort(host); err != nil {
			return "", ErrInvalidTarget
		}
	}
	number, err := strconv.ParseUint(port, 10, 16)
	if err != nil || number == 0 || !protocol.IsFQDN(host) {
		return "", ErrInvalidTarget
	}
	return net.JoinHostPort(host, strconv.FormatUint(number, 10)), nil
}

// forbidden lists what netip does not classify as private or local.
var forbidden = func() []netip.Prefix {
	var out []netip.Prefix
	for _, text := range []string{
		"0.0.0.0/8",
		"100.64.0.0/10",    // carrier NAT; also the metadata service of some clouds
		"168.63.129.16/32", // virtual host address of Azure, reachable only from inside
		"192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24",
		"240.0.0.0/4",
		"::/96",                          // obsolete form of embedded IPv4 addresses
		"64:ff9b::/96", "64:ff9b:1::/48", // NAT64: could lead to a private IPv4 address
		"100::/64", "2001::/23", "2001:db8::/32",
		"2002::/16", // 6to4, embeds IPv4 addresses as well
		"3fff::/20", "5f00::/16", "fec0::/10",
	} {
		out = append(out, netip.MustParsePrefix(text))
	}
	return out
}()

// isPublic reports whether an address belongs to the public internet. Metadata services of
// clouds use link-local (169.254.169.254) or unique local (fd00::/8) addresses.
func isPublic(addr netip.Addr) bool {
	addr = addr.Unmap() // ::ffff:127.0.0.1 is 127.0.0.1
	return addr.IsValid() && addr.Zone() == "" && addr.IsGlobalUnicast() && !addr.IsPrivate() &&
		!slices.ContainsFunc(forbidden, func(p netip.Prefix) bool { return p.Contains(addr) })
}

// Scanner performs the scans. The zero value is ready to use, and it is safe for concurrent use.
type Scanner struct {
	// The fields below replace the network in tests.
	lookup func(ctx context.Context, host string) ([]netip.Addr, error)
	dial   func(ctx context.Context, address string) (net.Conn, error)
	roots  *x509.CertPool // nil means those of the system
}

// Scan tests one target. Errors wrap ErrInvalidTarget or ErrForbiddenTarget; a site that cannot
// be reached is no error but a Result with a message.
func (s *Scanner) Scan(ctx context.Context, target string) (Result, error) {
	return s.scan(ctx, target, ScanTimeout)
}

func (s *Scanner) scan(ctx context.Context, target string, timeout time.Duration) (Result, error) {
	target, err := ParseTarget(target)
	if err != nil {
		return Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result := Result{Target: target, SANDomains: []string{}}
	host, port, _ := net.SplitHostPort(target)

	addrs, err := s.resolve(ctx, host)
	if err != nil {
		result.Error = "the name cannot be resolved"
		return result, nil
	}
	for _, addr := range addrs {
		// All must be public, not only the one in use: a mixture is a typical trick to get past
		// such checks, and no serious site has one.
		if !isPublic(addr) {
			return Result{}, ErrForbiddenTarget
		}
	}

	// A server that accepts these key exchanges only proves that it supports X25519. The Go
	// version in use does not report the chosen one, so a refusal is followed by a second try.
	state, latency, err := s.handshake(ctx, addrs, host, port, []tls.CurveID{tls.X25519MLKEM768, tls.X25519})
	result.X25519 = err == nil
	var alert *net.OpError
	if err != nil && errors.As(err, &alert) && alert.Op == "remote error" {
		state, latency, err = s.handshake(ctx, addrs, host, port, []tls.CurveID{tls.CurveP256, tls.CurveP384, tls.CurveP521})
	}
	if err != nil {
		result.Error = describe(err)
		return result, nil
	}
	result.TLS13 = state.Version == tls.VersionTLS13
	result.H2 = state.NegotiatedProtocol == "h2"
	result.LatencyMS = max(latency.Milliseconds(), 1) // 0 would look like "not measured"
	s.describeCertificate(&result, state.PeerCertificates, host)
	result.RealitySuitable = result.TLS13 && result.H2 && result.CertValid
	return result, nil
}

func (s *Scanner) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	lookup := s.lookup
	if lookup == nil {
		lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
			// The final dot keeps the resolver from trying the search domains of the server.
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host+".")
		}
	}
	addrs, err := lookup(ctx, host)
	if err == nil && len(addrs) == 0 {
		err = errors.New("no addresses")
	}
	return addrs, err
}

// handshake connects to the first address that answers, IPv4 first, since many servers have no
// IPv6 route. It returns the TLS state and the time it took.
func (s *Scanner) handshake(
	ctx context.Context, addrs []netip.Addr, host, port string, curves []tls.CurveID,
) (tls.ConnectionState, time.Duration, error) {
	dial := s.dial
	if dial == nil {
		dial = func(ctx context.Context, address string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "tcp", address)
		}
	}
	sorted := slices.Clone(addrs)
	slices.SortStableFunc(sorted, func(a, b netip.Addr) int { return cmp.Compare(a.Unmap().BitLen(), b.Unmap().BitLen()) })
	var conn net.Conn
	var err error
	start := time.Now()
	for _, addr := range sorted[:min(len(sorted), 2)] {
		start = time.Now()
		if conn, err = dial(ctx, net.JoinHostPort(addr.Unmap().String(), port)); err == nil {
			break
		}
	}
	if err != nil {
		return tls.ConnectionState{}, 0, err
	}
	defer conn.Close()
	client := tls.Client(conn, &tls.Config{
		ServerName: host, MinVersion: tls.VersionTLS13, NextProtos: []string{"h2", "http/1.1"}, CurvePreferences: curves,
		// The certificate is checked in describeCertificate instead, which can then also tell
		// what is wrong with it. Nothing is sent over the connection.
		InsecureSkipVerify: true, //nolint:gosec // see above
	})
	if err := client.HandshakeContext(ctx); err != nil {
		return tls.ConnectionState{}, 0, err
	}
	return client.ConnectionState(), time.Since(start), nil
}

func (s *Scanner) describeCertificate(result *Result, chain []*x509.Certificate, host string) {
	if len(chain) == 0 {
		result.Error = "the server sent no certificate"
		return
	}
	leaf := chain[0]
	result.Issuer = leaf.Issuer.CommonName
	if len(leaf.Issuer.Organization) > 0 {
		result.Issuer = strings.TrimSpace(leaf.Issuer.Organization[0] + " " + leaf.Issuer.CommonName)
	}
	// Some sites share certificates with hundreds of names.
	result.SANDomains = append(result.SANDomains, leaf.DNSNames[:min(len(leaf.DNSNames), maxSANs)]...)
	intermediates := x509.NewCertPool()
	for _, cert := range chain[1:] {
		intermediates.AddCert(cert)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: host, Roots: s.roots, Intermediates: intermediates}); err != nil {
		result.Error = "the certificate is not valid for this name"
		return
	}
	result.CertValid = true
}

// describe turns a network error into a message without addresses.
func describe(err error) string {
	var timeout net.Error
	var op *net.OpError
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return "the server did not answer in time"
	case errors.As(err, &op) && op.Op == "dial":
		return "the connection failed"
	}
	return "the TLS 1.3 handshake failed"
}

// Find scans the candidates concurrently and returns the best first: suitable ones, then by
// latency. Invalid targets and too many of them are an error. Candidates that lead to forbidden
// addresses are part of the result with a message, so that one of them does not hide the others.
func (s *Scanner) Find(ctx context.Context, candidates []string) ([]Result, error) {
	if len(candidates) > MaxCandidates {
		return nil, fmt.Errorf("%w: at most %d candidates are allowed", ErrInvalidTarget, MaxCandidates)
	}
	var targets []string
	for _, candidate := range candidates {
		target, err := ParseTarget(candidate)
		if err != nil {
			return nil, fmt.Errorf("%w: %q", err, candidate)
		}
		if !slices.Contains(targets, target) {
			targets = append(targets, target)
		}
	}

	results := make([]Result, len(targets)) // each worker writes other elements, so no lock is needed
	next := make(chan int)
	var wg sync.WaitGroup
	for range min(findWorkers, len(targets)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				result, err := s.scan(ctx, targets[i], findTimeout)
				if err != nil {
					result = Result{Target: targets[i], SANDomains: []string{}, Error: err.Error()}
				}
				results[i] = result
			}
		}()
	}
	for i := range targets {
		next <- i // after a cancellation the remaining scans fail at once
	}
	close(next)
	wg.Wait()

	slices.SortStableFunc(results, func(a, b Result) int {
		if a.RealitySuitable != b.RealitySuitable {
			if a.RealitySuitable {
				return -1
			}
			return 1
		}
		if (a.LatencyMS == 0) != (b.LatencyMS == 0) { // 0 means that there was no handshake
			return cmp.Compare(b.LatencyMS, a.LatencyMS)
		}
		return cmp.Compare(a.LatencyMS, b.LatencyMS)
	})
	return results, nil
}
