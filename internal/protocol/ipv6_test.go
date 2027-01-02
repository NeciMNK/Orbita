package protocol

// Tests of hosts whose address is an IPv6 literal: brackets wherever a port follows, and none in
// fields that hold only the address.

import (
	"encoding/base64"
	"strings"
	"testing"
)

const testIPv6 = "2001:db8::1"

func TestNormalizeAddress(t *testing.T) {
	for in, want := range map[string]string{
		"nl.example.net": "nl.example.net", "192.0.2.1": "192.0.2.1", "::ffff:192.0.2.1": "192.0.2.1",
		"2001:db8::1": testIPv6, "[2001:db8::1]": testIPv6, "2001:DB8:0:0::0001": testIPv6,
	} {
		if got, ok := NormalizeAddress(in); !ok || got != want {
			t.Errorf("%q: got %q, %t", in, got, ok)
		}
	}
	for _, in := range []string{"", "[", "[]", "localhost", "[192.0.2.1]", "[nl.example.net]", "[[::1]]", "[::1]:443", "fe80::1%eth0", "[fe80::1%25eth0]"} {
		if got, ok := NormalizeAddress(in); ok {
			t.Errorf("%q was accepted as %q", in, got)
		}
	}
}

func TestIPv6Clients(t *testing.T) {
	// An address has no name for TLS, so these inbounds name one themselves.
	tls := func(cfg object) object { return with(cfg, "sni_pool", []string{"www.example.com"}) }
	named := func(cfg object) object { return set(cfg, "server_name", "www.example.com") }
	user := UserCredential{Email: "a", UUID: testUUID}
	for _, tt := range []struct {
		name   string
		driver ProtocolDriver
		cfg    object
		xray   bool // the driver also renders Xray JSON
	}{
		{"vless", VLESS{}, realityConfig(t, "tcp"), true},
		{"trojan", Trojan{}, realityConfig(t, "tcp"), true},
		{"vmess", VMess{}, realityConfig(t, "tcp"), true},
		{"ss", Shadowsocks2022{}, ssConfig("2022-blake3-aes-256-gcm", 32), true},
		{"wireguard", WireGuard{}, wgConfig(), false},
		{"hysteria2", Hysteria2{}, named(hy2Config()), false},
		{"tuic", TUIC{}, named(tuicConfig()), false},
	} {
		host := directHost(t, tt.cfg)
		host.Domain = testIPv6
		link := mustURL(t, mustClient(t, tt.driver, host, user, SubFormatURI).URI)
		if link.Host != "[2001:db8::1]:443" {
			t.Errorf("%s: the link leads to %q", tt.name, link.Host)
		}
		if !tt.xray {
			continue
		}
		raw := string(mustClient(t, tt.driver, host, user, SubFormatXray).JSON)
		if !strings.Contains(raw, `"address":"2001:db8::1"`) || strings.Contains(raw, "[2001") {
			t.Errorf("%s: unexpected address in %s", tt.name, raw)
		}
	}

	// The base64 form of VMess has separate fields for address and port.
	host := directHost(t, tls(tlsConfig("tcp")))
	host.Domain = testIPv6
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(mustClient(t, VMess{}, host, user, SubFormatURI).URI, "vmess://"))
	if err != nil {
		t.Fatal(err)
	}
	wantEqual(t, "add", parseObject(t, raw)["add"], testIPv6)

	host = directHost(t, wgConfig())
	host.Domain = testIPv6
	if conf := mustClient(t, WireGuard{}, host, user, SubFormatWGConf).Config; !strings.Contains(conf, "Endpoint = [2001:db8::1]:443\n") {
		t.Errorf("unexpected WireGuard endpoint:\n%s", conf)
	}
}

// TestServerListensOnBothFamilies guards the default of Xray, which is dual stack: an explicit
// IPv4 address would shut IPv6 clients out.
func TestServerListensOnBothFamilies(t *testing.T) {
	for name, raw := range map[string][]byte{
		"vless": mustServer(t, VLESS{}, realityConfig(t, "tcp"), testUsers()),
		"ss":    mustServer(t, Shadowsocks2022{}, ssConfig("2022-blake3-aes-256-gcm", 32), testUsers()),
	} {
		if listen, ok := parseObject(t, raw)["listen"]; ok {
			t.Errorf("%s listens only on %v", name, listen)
		}
	}
}
