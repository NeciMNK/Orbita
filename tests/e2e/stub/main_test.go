package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NeciMNK/orbita/internal/ports"
	"github.com/NeciMNK/orbita/internal/wlrelay"
)

const (
	testZoneID = "0123456789abcdef0123456789abcdef"
	testToken  = "test-token"
)

// startStub serves a copy of the checked-in zone file and sends all requests of the
// default HTTP transport to it, whatever their host name.
func startStub(t *testing.T) (zoneFile string) {
	t.Helper()
	zone, err := os.ReadFile(filepath.Join("..", "zone.example.test"))
	if err != nil {
		t.Fatal(err)
	}
	zoneFile = filepath.Join(t.TempDir(), "zone.example.test")
	if err := os.WriteFile(zoneFile, zone, 0o600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(newHandler(&dnsAPI{
		zoneFile: zoneFile, origin: "example.test", zoneID: testZoneID, token: testToken,
	}))
	t.Cleanup(server.Close)

	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	transport := &http.Transport{
		// The certificate of httptest is issued for example.com.
		TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: "example.com", MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, network, server.Listener.Addr().String())
		},
	}
	original := http.DefaultTransport
	http.DefaultTransport = transport
	t.Cleanup(func() {
		http.DefaultTransport = original
		transport.CloseIdleConnections()
	})
	return zoneFile
}

// TestPanelProviderUpdatesZone runs the production DNS provider of the panel against the
// stub. It also proves that the addresses of the testbed pass the public address check.
func TestPanelProviderUpdatesZone(t *testing.T) {
	zoneFile := startStub(t)
	before, err := os.ReadFile(zoneFile)
	if err != nil {
		t.Fatal(err)
	}
	if ip, _ := lookupA(string(before), "wl"); ip != "192.175.48.21" {
		t.Fatalf("the relay starts at %q", ip)
	}
	swap := ports.ARecord{
		Provider: wlrelay.ProviderCloudflare, ZoneID: testZoneID, Name: "wl.example.test",
		IP: netip.MustParseAddr("192.175.48.22"), TTL: ports.RelayRecordTTL,
	}

	intruder, err := wlrelay.NewCloudflare("wrong-token", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := intruder.UpsertARecord(context.Background(), swap); err == nil {
		t.Error("a wrong token was accepted")
	}

	provider, err := wlrelay.NewCloudflare(testToken, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.UpsertARecord(context.Background(), swap); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(zoneFile)
	if err != nil {
		t.Fatal(err)
	}
	// Nothing but the serial and the one address may change.
	want := strings.Replace(string(before), "192.175.48.21", "192.175.48.22", 1)
	want = strings.Replace(want, "1 ; serial", "2 ; serial", 1)
	if string(after) != want {
		t.Errorf("unexpected zone:\n%s", after)
	}
}

func TestReplaceARejects(t *testing.T) {
	const zone = "@ IN SOA ns admin (\n 7 ; serial\n)\nwl IN A 192.0.2.1\n"
	for name, args := range map[string][2]string{
		"unknown label":  {zone, "other"},
		"outside zone":   {zone, ""},
		"missing serial": {"wl IN A 192.0.2.1\n", "wl"},
	} {
		if _, err := replaceA(args[0], args[1], "192.0.2.2"); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// TestRoutesByHost checks the two endpoints that the client's traffic reaches.
func TestRoutesByHost(t *testing.T) {
	handler := newHandler(&dnsAPI{})
	for url, want := range map[string]int{
		"http://www.gstatic.com/generate_204":     http.StatusNoContent,
		"http://whoami.example.test/whoami":       http.StatusOK,
		"http://whoami.example.test/generate_204": http.StatusNotFound,
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", url, nil)
		req.RemoteAddr = "198.51.100.12:4000"
		handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%s: got %d, want %d", url, rec.Code, want)
		}
		if want == http.StatusOK && rec.Body.String() != "198.51.100.12" {
			t.Errorf("%s: got %q", url, rec.Body)
		}
	}
}
