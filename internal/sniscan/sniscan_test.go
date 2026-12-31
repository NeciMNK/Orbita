package sniscan

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// site is a local TLS server that a test scanner reaches under a public address.
func site(t *testing.T, change func(c *tls.Config), names ...string) (address string, cert *x509.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test CA", Organization: []string{"Test"}}, DNSNames: names,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	if cert, err = x509.ParseCertificate(der); err != nil {
		t.Fatal(err)
	}
	config := &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, NextProtos: []string{"h2", "http/1.1"}}
	if change != nil {
		change(config)
	}
	listener, err := tls.Listen("tcp", "127.0.0.1:0", config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				_ = conn.(*tls.Conn).Handshake()
				_, _ = conn.Read(make([]byte, 1)) // until the client leaves
				_ = conn.Close()
			}()
		}
	}()
	return listener.Addr().String(), cert
}

// newScanner resolves every name to a public address, but connects to the given server.
func newScanner(address string, trusted *x509.Certificate) *Scanner {
	s := &Scanner{
		roots: x509.NewCertPool(),
		lookup: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("1.1.1.1")}, nil
		},
		dial: func(ctx context.Context, target string) (net.Conn, error) {
			if target != "1.1.1.1:443" {
				return nil, fmt.Errorf("connection to %s instead of the checked address", target)
			}
			return new(net.Dialer).DialContext(ctx, "tcp", address)
		},
	}
	if trusted != nil {
		s.roots.AddCert(trusted)
	}
	return s
}

func TestScan(t *testing.T) {
	good := Result{
		Target: "good.example.com:443", TLS13: true, H2: true, X25519: true, CertValid: true, Issuer: "Test Test CA",
		SANDomains: []string{"good.example.com"}, RealitySuitable: true,
	}
	tests := map[string]struct {
		change   func(c *tls.Config)
		names    []string
		distrust bool
		want     func(r *Result)
	}{
		"suitable": {want: func(*Result) {}},
		"no h2":    {change: func(c *tls.Config) { c.NextProtos = []string{"http/1.1"} }, want: func(r *Result) { r.H2, r.RealitySuitable = false, false }},
		"no X25519": {
			change: func(c *tls.Config) { c.CurvePreferences = []tls.CurveID{tls.CurveP256} },
			want:   func(r *Result) { r.X25519 = false },
		},
		"no TLS 1.3": {
			change: func(c *tls.Config) { c.MaxVersion = tls.VersionTLS12 },
			want: func(r *Result) {
				*r = Result{Target: r.Target, SANDomains: []string{}, Error: "the TLS 1.3 handshake failed"}
			},
		},
		"other name": {
			names: []string{"other.example.com"},
			want: func(r *Result) {
				r.SANDomains, r.CertValid, r.RealitySuitable, r.Error = []string{"other.example.com"}, false, false, "the certificate is not valid for this name"
			},
		},
		"unknown authority": {
			distrust: true,
			want: func(r *Result) {
				r.CertValid, r.RealitySuitable, r.Error = false, false, "the certificate is not valid for this name"
			},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			if tt.names == nil {
				tt.names = []string{"good.example.com"}
			}
			address, cert := site(t, tt.change, tt.names...)
			if tt.distrust {
				cert = nil
			}
			got, err := newScanner(address, cert).Scan(context.Background(), "Good.example.com")
			if err != nil {
				t.Fatal(err)
			}
			want := good
			want.SANDomains = slices.Clone(good.SANDomains)
			tt.want(&want)
			if (got.LatencyMS > 0) != want.TLS13 {
				t.Errorf("unexpected latency %d", got.LatencyMS)
			}
			got.LatencyMS = 0
			if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
				t.Errorf("got  %+v\nwant %+v", got, want)
			}
		})
	}
}

func TestParseTarget(t *testing.T) {
	for in, want := range map[string]string{"example.com": "example.com:443", " Example.com:8443 ": "example.com:8443"} {
		if got, err := ParseTarget(in); err != nil || got != want {
			t.Errorf("%q: got %q, %v", in, got, err)
		}
	}
	for _, in := range []string{
		"", "localhost", "localhost:443", "127.0.0.1", "127.0.0.1:443", "[::1]:443", "::1", "169.254.169.254", "2130706433", "0x7f.1",
		"example.com:0", "example.com:65536", "example.com:https", "https://example.com", "example.com/x", "a@example.com", "*.example.com", "exa mple.com",
	} {
		if _, err := ParseTarget(in); !errors.Is(err, ErrInvalidTarget) {
			t.Errorf("%q: got %v", in, err)
		}
	}
}

func TestScanRefusesInternalAddresses(t *testing.T) {
	for _, text := range []string{
		"127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254", "100.100.100.200", "168.63.129.16", "0.0.0.0", "255.255.255.255",
		"224.0.0.1", "192.0.2.1", "198.18.0.1", "::", "::1", "fe80::1", "fc00::1", "fd00:ec2::254", "ff02::1", "::ffff:10.0.0.1", "::7f00:1",
		"64:ff9b::a00:1", "2002:a00:1::", "2001:db8::1",
	} {
		// The second address is public: a single bad one must be enough.
		s := &Scanner{
			lookup: func(context.Context, string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr(text)}, nil
			},
			dial: func(context.Context, string) (net.Conn, error) {
				t.Errorf("%s: a connection was opened", text)
				return nil, errors.New("refused")
			},
		}
		if _, err := s.Scan(context.Background(), "evil.example.com"); !errors.Is(err, ErrForbiddenTarget) {
			t.Errorf("%s: got %v", text, err)
		}
	}
	for _, text := range []string{"1.1.1.1", "8.8.8.8", "2606:4700::1111"} {
		if !isPublic(netip.MustParseAddr(text)) {
			t.Errorf("%s counts as internal", text)
		}
	}
}

func TestFind(t *testing.T) {
	address, cert := site(t, nil, "fast.example.com", "slow.example.com")
	s := newScanner(address, cert)
	lookup, dial := s.lookup, s.dial
	var active, peak atomic.Int32
	s.lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
		n := active.Add(1)
		defer active.Add(-1)
		for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
		}
		time.Sleep(5 * time.Millisecond)
		switch {
		case strings.HasPrefix(host, "down"):
			return nil, errors.New("no such host")
		case strings.HasPrefix(host, "internal"):
			return []netip.Addr{netip.MustParseAddr("10.0.0.1")}, nil
		case strings.HasPrefix(host, "slow"):
			return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
		}
		return lookup(ctx, host)
	}
	s.dial = func(ctx context.Context, target string) (net.Conn, error) {
		if target == "8.8.8.8:443" {
			time.Sleep(150 * time.Millisecond)
			target = "1.1.1.1:443"
		}
		return dial(ctx, target)
	}
	candidates := []string{"internal.example.com", "wrong.example.com", "slow.example.com", "fast.example.com", "fast.example.com:443"}
	for i := range 20 {
		candidates = append(candidates, fmt.Sprintf("down%d.example.com", i))
	}
	results, err := s.Find(context.Background(), candidates)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != len(candidates)-1 { // one is a repetition
		t.Fatalf("got %d results", len(results))
	}
	for i, want := range []string{"fast", "slow", "wrong"} {
		if !strings.HasPrefix(results[i].Target, want) || results[i].RealitySuitable != (i < 2) {
			t.Errorf("place %d: got %+v, want %s", i, results[i], want)
		}
	}
	for _, r := range results[3:] {
		if r.Error == "" || r.SANDomains == nil {
			t.Errorf("unexpected result: %+v", r)
		}
	}
	if n := peak.Load(); n > findWorkers {
		t.Errorf("%d scans ran at the same time", n)
	}

	for name, bad := range map[string][]string{"invalid": {"fast.example.com", "127.0.0.1"}, "too many": make([]string, MaxCandidates+1)} {
		if _, err := s.Find(context.Background(), bad); !errors.Is(err, ErrInvalidTarget) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	for _, c := range DefaultCandidates() {
		if _, err := ParseTarget(c); err != nil {
			t.Errorf("default candidate %q: %v", c, err)
		}
	}
}
