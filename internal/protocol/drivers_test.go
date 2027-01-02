package protocol

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
)

const (
	testUUID  = "11111111-2222-4333-8444-555555555555"
	testUUID2 = "99999999-8888-4777-8666-555555555555"
	testDBID  = "deadbeef-dead-4eef-8ead-beefdeadbeef"
)

type object = map[string]any

func realityKeys(t *testing.T, fill byte) (private, public string) {
	t.Helper()
	key, err := ecdh.X25519().NewPrivateKey(bytes.Repeat([]byte{fill}, 32))
	if err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding
	return enc.EncodeToString(key.Bytes()), enc.EncodeToString(key.PublicKey().Bytes())
}

func realityConfig(t *testing.T, network string) object {
	t.Helper()
	private, public := realityKeys(t, 7)
	return object{
		"tag":                 "in-1",
		"listen_port":         443,
		"network":             network,
		"security":            "reality",
		"reality_target":      "www.example.com:443",
		"reality_private_key": private,
		"reality_public_key":  public,
		"reality_short_ids":   []string{"0123abcd"},
		"sni_pool":            []string{"www.example.com", "cdn.example.com"},
	}
}

func tlsConfig(network string) object {
	return object{
		"tag":         "in-2",
		"listen_port": 8443,
		"network":     network,
		"security":    "tls",
		"settings": object{"certificates": []object{
			{"certificate_file": "/etc/orbita/a.pem", "key_file": "/etc/orbita/a.key"},
			{"certificate_file": "/etc/orbita/b.pem", "key_file": "/etc/orbita/b.key"},
		}},
	}
}

func with(cfg object, key string, value any) object {
	cfg[key] = value
	return cfg
}

func rawJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func toInbound(t *testing.T, cfg object) Inbound {
	t.Helper()
	in, err := decodeInbound(rawJSON(t, cfg))
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func parseObject(t *testing.T, data []byte) object {
	t.Helper()
	var out object
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, data)
	}
	return out
}

// dig walks nested objects and arrays.
func dig(t *testing.T, v any, keys ...any) any {
	t.Helper()
	for _, key := range keys {
		switch k := key.(type) {
		case string:
			m, ok := v.(object)
			if !ok {
				t.Fatalf("dig %v: not an object at %q", keys, k)
			}
			if v, ok = m[k]; !ok {
				t.Fatalf("dig %v: missing key %q", keys, k)
			}
		case int:
			list, ok := v.([]any)
			if !ok || k >= len(list) {
				t.Fatalf("dig %v: no element %d", keys, k)
			}
			v = list[k]
		}
	}
	return v
}

func wantEqual(t *testing.T, name string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s: got %#v, want %#v", name, got, want)
	}
}

func xmuxParamsServerClient(xmux object) object {
	return object{
		"server": object{
			"path": "/api", "mode": "stream-one", "xPaddingBytes": "200-800",
			"noSSEHeader": true, "scMaxEachPostBytes": 1000000,
		},
		"client": object{"extra": object{"xmux": xmux}, "xPaddingBytes": "300-400"},
	}
}

func TestValidateInboundAccepts(t *testing.T) {
	for _, network := range []string{"tcp", "raw", "xhttp"} {
		for _, d := range []ProtocolDriver{NewVLESS(), NewTrojan()} {
			t.Run(d.ID()+"/"+network, func(t *testing.T) {
				if err := d.ValidateInbound(rawJSON(t, realityConfig(t, network))); err != nil {
					t.Errorf("reality: %v", err)
				}
				if err := d.ValidateInbound(rawJSON(t, tlsConfig(network))); err != nil {
					t.Errorf("tls: %v", err)
				}
			})
		}
	}

	tests := map[string]object{
		"vision tcp reality": with(realityConfig(t, "tcp"), "flow", flowVision),
		"vision raw reality": with(realityConfig(t, "raw"), "flow", flowVision),
		"vision tcp tls":     with(tlsConfig("tcp"), "flow", flowVision),
		"ws tls":             tlsConfig("ws"),
		"ws tls empty pool":  with(tlsConfig("ws"), "sni_pool", []string{}),
		"xmux concurrency": with(realityConfig(t, "xhttp"), "transport_params",
			xmuxParamsServerClient(object{"maxConcurrency": "16-32", "hKeepAlivePeriod": -1})),
		"xmux connections": with(realityConfig(t, "xhttp"), "transport_params",
			object{"client": object{"xmux": object{"maxConnections": 4}}}),
	}
	for name, cfg := range tests {
		t.Run(name, func(t *testing.T) {
			if err := NewVLESS().ValidateInbound(rawJSON(t, cfg)); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestValidateInboundRejects(t *testing.T) {
	_, otherPublic := realityKeys(t, 9)
	conflict := object{"maxConcurrency": 8, "maxConnections": 2}

	// Every case is a valid config with a single defect; wantErr must match, so
	// a case cannot pass because of some unrelated validation error.
	tests := []struct {
		name    string
		cfg     object
		wantErr string
	}{
		{"vision on xhttp", with(realityConfig(t, "xhttp"), "flow", flowVision), "requires network tcp or raw"},
		{"vision on ws", with(tlsConfig("ws"), "flow", flowVision), "requires network tcp or raw"},
		{"vision without security", with(with(realityConfig(t, "tcp"), "flow", flowVision), "security", "none"), "requires security tls or reality"},
		{"unknown flow", with(realityConfig(t, "tcp"), "flow", "other"), "flow: unsupported"},

		{"reality wildcard", with(realityConfig(t, "tcp"), "sni_pool", []string{"www.example.com", "*.example.com"}), "wildcard"},
		{"reality wildcard xhttp", with(realityConfig(t, "xhttp"), "sni_pool", []string{"*.example.com"}), "wildcard"},
		{"reality ip in pool", with(realityConfig(t, "tcp"), "sni_pool", []string{"8.8.8.8"}), "not a valid FQDN"},
		{"reality single label", with(realityConfig(t, "tcp"), "sni_pool", []string{"localhost"}), "not a valid FQDN"},
		{"reality empty pool", with(realityConfig(t, "tcp"), "sni_pool", []string{}), "at least one server name"},
		{"reality empty target", with(realityConfig(t, "tcp"), "reality_target", ""), "reality_target: must not be empty"},
		{"reality target without port", with(realityConfig(t, "tcp"), "reality_target", "www.example.com"), "reality_target"},
		{"reality empty private key", with(realityConfig(t, "tcp"), "reality_private_key", ""), "reality_private_key"},
		{"reality malformed private key", with(realityConfig(t, "tcp"), "reality_private_key", "!!"), "reality_private_key"},
		{"reality short public key", with(realityConfig(t, "tcp"), "reality_public_key", "AAAA"), "reality_public_key"},
		{"reality foreign public key", with(realityConfig(t, "tcp"), "reality_public_key", otherPublic), "does not belong"},
		{"reality no short ids", with(realityConfig(t, "tcp"), "reality_short_ids", []string{}), "reality_short_ids"},
		{"reality odd short id", with(realityConfig(t, "tcp"), "reality_short_ids", []string{"abc"}), "reality_short_ids"},
		{"reality long short id", with(realityConfig(t, "tcp"), "reality_short_ids", []string{"0123456789abcdef00"}), "reality_short_ids"},
		{"reality on ws", realityConfig(t, "ws"), "reality is not supported on ws"},
		{"bad fingerprint", with(realityConfig(t, "tcp"), "reality_fingerprint", "netscape"), "reality_fingerprint"},

		{"ws tls with pool", with(tlsConfig("ws"), "sni_pool", []string{"www.example.com"}), "sni_pool: must be empty"},
		{"tls without certificate", with(tlsConfig("tcp"), "settings", object{}), "at least one certificate"},
		{"tls relative certificate", with(tlsConfig("tcp"), "settings", object{"certificates": []object{
			{"certificate_file": "a.pem", "key_file": "/a.key"}}}), "absolute paths"},

		{"xmux conflict in extra", with(realityConfig(t, "xhttp"), "transport_params",
			object{"client": object{"extra": object{"xmux": conflict}}}), "mutually exclusive"},
		{"xmux conflict", with(realityConfig(t, "xhttp"), "transport_params",
			object{"client": object{"xmux": conflict}}), "mutually exclusive"},
		{"xmux twice", with(realityConfig(t, "xhttp"), "transport_params",
			object{"client": object{"xmux": object{}, "extra": object{"xmux": object{}}}}), "not both"},
		{"xmux on server", with(realityConfig(t, "xhttp"), "transport_params",
			object{"server": object{"xmux": object{"maxConnections": 1}}}), "unknown field"},
		{"extra on server", with(realityConfig(t, "xhttp"), "transport_params",
			object{"server": object{"extra": object{}}}), "unknown field"},
		{"xhttp wrong mode", with(realityConfig(t, "xhttp"), "transport_params",
			object{"server": object{"mode": "packet-up"}}), "mode"},
		{"client padding outside server range", with(realityConfig(t, "xhttp"), "transport_params",
			object{"client": object{"xPaddingBytes": "1-2000"}}), "within the server range"},
		{"malformed range", with(realityConfig(t, "xhttp"), "transport_params",
			object{"server": object{"xPaddingBytes": "20-10"}}), "invalid range"},
		{"xhttp options on ws", with(tlsConfig("ws"), "transport_params",
			object{"server": object{"mode": "stream-one"}}), "ws only supports"},
		{"options on tcp", with(realityConfig(t, "tcp"), "transport_params",
			object{"server": object{"path": "/x"}}), "tcp takes no"},
		{"relative path", with(tlsConfig("ws"), "transport_params",
			object{"server": object{"path": "x"}}), "path"},

		{"vless encryption alone", with(realityConfig(t, "tcp"), "vless_encryption", "mlkem768x25519plus.native.0rtt.AAAA"), "set both or none"},
		{"mldsa65 verify alone", with(realityConfig(t, "tcp"), "reality_mldsa65_verify", "AAAA"), "requires reality_mldsa65_seed"},
		{"mldsa65 on tls", with(tlsConfig("tcp"), "reality_mldsa65_seed", strings.Repeat("A", 43)), "only allowed with reality"},

		{"unknown network", realityConfig(t, "carrier-pigeon"), "network: unsupported"},
		{"unknown security", with(tlsConfig("tcp"), "security", "ssl"), "security: unsupported"},
		{"certificates without tls", with(tlsConfig("tcp"), "security", "none"), "only allowed with tls"},
		{"unknown field", with(tlsConfig("tcp"), "surprise", 1), "unknown field"},
		{"other protocol", with(tlsConfig("tcp"), "protocol", "trojan"), "protocol"},
		{"empty tag", with(tlsConfig("tcp"), "tag", ""), "tag"},
		{"port too high", with(tlsConfig("tcp"), "listen_port", 65536), "listen_port"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := NewVLESS().ValidateInbound(rawJSON(t, tt.cfg))
			if err == nil {
				t.Fatalf("no error, want one containing %q", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("got %q, want it to contain %q", err, tt.wantErr)
			}
		})
	}

	for _, malformed := range []string{"", "null{}", "[]", `{"tag":`} {
		if err := NewVLESS().ValidateInbound(json.RawMessage(malformed)); err == nil {
			t.Errorf("malformed config %q was accepted", malformed)
		}
	}
}

func TestTrojanRejects(t *testing.T) {
	tests := map[string]object{
		"flow":             with(realityConfig(t, "tcp"), "flow", flowVision),
		"reality wildcard": with(realityConfig(t, "tcp"), "sni_pool", []string{"*.example.com"}),
		"ws tls with pool": with(tlsConfig("ws"), "sni_pool", []string{"www.example.com"}),
		"xmux conflict": with(tlsConfig("xhttp"), "transport_params",
			object{"client": object{"xmux": object{"maxConcurrency": 1, "maxConnections": 1}}}),
		"certificates without tls": with(tlsConfig("tcp"), "security", "none"),
	}
	for name, cfg := range tests {
		t.Run(name, func(t *testing.T) {
			if err := NewTrojan().ValidateInbound(rawJSON(t, cfg)); err == nil {
				t.Error("config was accepted")
			}
		})
	}
}

func TestVLESSServerTCPReality(t *testing.T) {
	in := toInbound(t, with(realityConfig(t, "raw"), "flow", flowVision))
	a := UserCredential{Email: "a", UUID: testUUID}
	b := UserCredential{Email: "b", UUID: testUUID2}

	raw, err := NewVLESS().RenderServerConfig(in, []UserCredential{b, a})
	if err != nil {
		t.Fatal(err)
	}
	reordered, err := NewVLESS().RenderServerConfig(in, []UserCredential{a, b})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, reordered) {
		t.Error("output depends on user order")
	}

	cfg := parseObject(t, raw)
	wantEqual(t, "protocol", cfg["protocol"], "vless")
	wantEqual(t, "decryption", dig(t, cfg, "settings", "decryption"), "none")
	wantEqual(t, "first client", dig(t, cfg, "settings", "clients", 0),
		object{"id": testUUID, "email": "a", "flow": flowVision})
	wantEqual(t, "network", dig(t, cfg, "streamSettings", "network"), "tcp")
	reality := dig(t, cfg, "streamSettings", "realitySettings")
	wantEqual(t, "target", dig(t, reality, "target"), "www.example.com:443")
	wantEqual(t, "serverNames", dig(t, reality, "serverNames"), []any{"www.example.com", "cdn.example.com"})
	wantEqual(t, "shortIds", dig(t, reality, "shortIds"), []any{"0123abcd"})
}

func TestServerXHTTPNeverContainsXmux(t *testing.T) {
	params := xmuxParamsServerClient(object{"maxConcurrency": "16-32"})
	configs := map[string]object{
		"reality": with(realityConfig(t, "xhttp"), "transport_params", params),
		"tls":     with(tlsConfig("xhttp"), "transport_params", params),
	}
	for security, cfg := range configs {
		for _, d := range []ProtocolDriver{NewVLESS(), NewTrojan()} {
			t.Run(d.ID()+"/"+security, func(t *testing.T) {
				raw, err := d.RenderServerConfig(toInbound(t, cfg), []UserCredential{{Email: "a", UUID: testUUID}})
				if err != nil {
					t.Fatal(err)
				}
				for _, forbidden := range []string{"xmux", "extra", "maxConcurrency", "300-400"} {
					if bytes.Contains(raw, []byte(forbidden)) {
						t.Errorf("server config contains client-only %q: %s", forbidden, raw)
					}
				}
				wantEqual(t, "xhttpSettings", dig(t, parseObject(t, raw), "streamSettings", "xhttpSettings"), object{
					"path": "/api", "mode": "stream-one", "xPaddingBytes": "200-800",
					"noSSEHeader": true, "scMaxEachPostBytes": float64(1000000),
				})
			})
		}
	}
}

func TestVLESSServerWSTLS(t *testing.T) {
	cfg := with(tlsConfig("ws"), "transport_params", object{"server": object{"path": "/ws"}})
	raw, err := NewVLESS().RenderServerConfig(toInbound(t, cfg), nil)
	if err != nil {
		t.Fatal(err)
	}
	out := parseObject(t, raw)
	wantEqual(t, "clients", dig(t, out, "settings", "clients"), []any{})
	wantEqual(t, "path", dig(t, out, "streamSettings", "wsSettings", "path"), "/ws")
	wantEqual(t, "alpn", dig(t, out, "streamSettings", "tlsSettings", "alpn"), []any{"http/1.1"})
	wantEqual(t, "certificates", dig(t, out, "streamSettings", "tlsSettings", "certificates"), []any{
		object{"certificateFile": "/etc/orbita/a.pem", "keyFile": "/etc/orbita/a.key"},
		object{"certificateFile": "/etc/orbita/b.pem", "keyFile": "/etc/orbita/b.key"},
	})
}

func TestRenderServerRejectsBadUsers(t *testing.T) {
	in := toInbound(t, realityConfig(t, "tcp"))
	tests := map[string][]UserCredential{
		"bad uuid":        {{Email: "a", UUID: "nope"}},
		"empty email":     {{UUID: testUUID}},
		"duplicate email": {{Email: "a", UUID: testUUID}, {Email: "a", UUID: testUUID2}},
	}
	for name, users := range tests {
		t.Run(name, func(t *testing.T) {
			for _, d := range []ProtocolDriver{NewVLESS(), NewTrojan()} {
				if _, err := d.RenderServerConfig(in, users); err == nil {
					t.Errorf("%s accepted the users", d.ID())
				}
			}
		})
	}
}

func TestVLESSClientXHTTPReality(t *testing.T) {
	cfg := with(realityConfig(t, "xhttp"), "transport_params",
		xmuxParamsServerClient(object{"maxConcurrency": "16-32"}))
	host := Host{
		ID: testDBID, Name: "Relay " + testDBID, Domain: "relay.example.net", Port: 443,
		IsWhitelistRelay: true, Inbound: toInbound(t, cfg),
	}
	user := UserCredential{Email: "a", UUID: testUUID}

	out, err := NewVLESS().RenderClient(host, user, SubFormatXray)
	if err != nil {
		t.Fatal(err)
	}
	wantEqual(t, "tag", out.Tag, "proxy-wl-relay")
	client := parseObject(t, out.JSON)
	wantEqual(t, "address", dig(t, client, "settings", "vnext", 0, "address"), "relay.example.net")
	wantEqual(t, "user", dig(t, client, "settings", "vnext", 0, "users", 0), object{"id": testUUID, "encryption": "none"})
	wantEqual(t, "extra", dig(t, client, "streamSettings", "xhttpSettings", "extra"), object{
		"xPaddingBytes": "300-400", "xmux": object{"maxConcurrency": "16-32"},
	})
	sni := dig(t, client, "streamSettings", "realitySettings", "serverName")
	if sni != "www.example.com" && sni != "cdn.example.com" {
		t.Errorf("serverName %v is not in the pool", sni)
	}
	if bytes.Contains(out.JSON, []byte(host.Inbound.RealityPrivateKey)) {
		t.Error("client config contains the reality private key")
	}

	link, err := NewVLESS().RenderClient(host, user, SubFormatURI)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(link.URI)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	wantEqual(t, "scheme", u.Scheme, "vless")
	wantEqual(t, "user", u.User.Username(), testUUID)
	wantEqual(t, "host", u.Host, "relay.example.net:443")
	wantEqual(t, "type", q.Get("type"), "xhttp")
	wantEqual(t, "mode", q.Get("mode"), "stream-one")
	wantEqual(t, "pbk", q.Get("pbk"), host.Inbound.RealityPublicKey)
	wantEqual(t, "sni", q.Get("sni"), sni)
	wantEqual(t, "extra", parseObject(t, []byte(q.Get("extra"))), object{
		"xPaddingBytes": "300-400", "xmux": object{"maxConcurrency": "16-32"},
	})
	for _, rendered := range []string{out.Tag, string(out.JSON), link.URI} {
		if strings.Contains(rendered, testDBID) {
			t.Errorf("database UUID leaked: %s", rendered)
		}
	}
}

func TestClientInheritsServerPadding(t *testing.T) {
	cfg := with(realityConfig(t, "xhttp"), "transport_params", object{"server": object{"xPaddingBytes": "5-10"}})
	host := Host{Name: "de", Domain: "de.example.net", Port: 443, Inbound: toInbound(t, cfg)}
	out, err := NewVLESS().RenderClient(host, UserCredential{UUID: testUUID}, SubFormatXray)
	if err != nil {
		t.Fatal(err)
	}
	wantEqual(t, "padding",
		dig(t, parseObject(t, out.JSON), "streamSettings", "xhttpSettings", "extra", "xPaddingBytes"), "5-10")
}

func TestVLESSClientVisionAndWS(t *testing.T) {
	user := UserCredential{UUID: testUUID}
	vision := Host{
		Name: "WL look-alike", Domain: "2001:db8::1", Port: 443,
		Inbound: toInbound(t, with(realityConfig(t, "tcp"), "flow", flowVision)),
	}
	out, err := NewVLESS().RenderClient(vision, user, SubFormatURI)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(out.Tag, "proxy-wl-") {
		t.Errorf("direct host got relay tag %q", out.Tag)
	}
	u, err := url.Parse(out.URI)
	if err != nil {
		t.Fatal(err)
	}
	wantEqual(t, "host", u.Host, "[2001:db8::1]:443")
	wantEqual(t, "flow", u.Query().Get("flow"), flowVision)
	wantEqual(t, "remark", u.Fragment, "WL look-alike")

	ws := Host{Name: "ws", Domain: "ws.example.net", Port: 8443, Inbound: toInbound(t, tlsConfig("ws"))}
	out, err = NewVLESS().RenderClient(ws, user, SubFormatXray)
	if err != nil {
		t.Fatal(err)
	}
	stream := dig(t, parseObject(t, out.JSON), "streamSettings")
	wantEqual(t, "wsSettings", dig(t, stream, "wsSettings"), object{"path": "/", "host": "ws.example.net"})
	wantEqual(t, "serverName", dig(t, stream, "tlsSettings", "serverName"), "ws.example.net")
	wantEqual(t, "alpn", dig(t, stream, "tlsSettings", "alpn"), []any{"http/1.1"})
}

func TestRenderClientRejects(t *testing.T) {
	reality := toInbound(t, realityConfig(t, "tcp"))
	user := UserCredential{UUID: testUUID}
	valid := Host{Name: "h", Domain: "h.example.net", Port: 443, Inbound: reality}

	for _, format := range []SubFormat{SubFormatSingBox, SubFormatClash, "other"} {
		if _, err := NewVLESS().RenderClient(valid, user, format); !errors.Is(err, ErrUnsupportedFormat) {
			t.Errorf("format %q: got %v, want ErrUnsupportedFormat", format, err)
		}
	}

	relayIP, badPort, badDomain, wsIP := valid, valid, valid, valid
	relayIP.IsWhitelistRelay, relayIP.Domain = true, "8.8.8.8"
	badPort.Port = 0
	badDomain.Domain = "bad domain"
	wsIP.Domain, wsIP.Inbound = "8.8.8.8", toInbound(t, tlsConfig("ws"))
	for name, host := range map[string]Host{
		"relay with ip": relayIP, "bad port": badPort, "bad domain": badDomain, "tls on ip": wsIP,
	} {
		if _, err := NewVLESS().RenderClient(host, user, SubFormatURI); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := NewVLESS().RenderClient(valid, UserCredential{UUID: "x"}, SubFormatURI); err == nil {
		t.Error("invalid UUID was accepted")
	}
}

func TestTrojanRender(t *testing.T) {
	const password = "p@ss/w:rd +#1"
	in := toInbound(t, tlsConfig("tcp"))
	users := []UserCredential{
		{Email: "a", UUID: testUUID, Password: password},
		{Email: "b", UUID: testUUID2},
	}
	raw, err := NewTrojan().RenderServerConfig(in, users)
	if err != nil {
		t.Fatal(err)
	}
	wantEqual(t, "clients", dig(t, parseObject(t, raw), "settings", "clients"), []any{
		object{"email": "a", "password": password},
		object{"email": "b", "password": testUUID2},
	})

	host := Host{Name: "NL 1", Domain: "nl.example.net", Port: 443, Inbound: in}
	out, err := NewTrojan().RenderClient(host, users[0], SubFormatXray)
	if err != nil {
		t.Fatal(err)
	}
	wantEqual(t, "server", dig(t, parseObject(t, out.JSON), "settings", "servers", 0),
		object{"address": "nl.example.net", "port": float64(443), "password": password})

	out, err = NewTrojan().RenderClient(host, users[0], SubFormatURI)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(out.URI)
	if err != nil {
		t.Fatal(err)
	}
	wantEqual(t, "scheme", u.Scheme, "trojan")
	wantEqual(t, "password", u.User.Username(), password)
	wantEqual(t, "remark", u.Fragment, "NL 1")

	if _, err := NewTrojan().RenderClient(host, UserCredential{}, SubFormatURI); err == nil {
		t.Error("user without credentials was accepted")
	}
}

func TestDriverMetadata(t *testing.T) {
	for _, d := range []ProtocolDriver{NewVLESS(), NewTrojan()} {
		t.Run(d.ID(), func(t *testing.T) {
			schema := parseObject(t, d.SettingsJSONSchema())
			wantEqual(t, "$schema", schema["$schema"], "https://json-schema.org/draft/2020-12/schema")
			defs := dig(t, schema, "$defs").(object)
			// Every $ref must resolve and every pattern must compile.
			var walk func(v any)
			walk = func(v any) {
				switch v := v.(type) {
				case []any:
					for _, item := range v {
						walk(item)
					}
				case object:
					if ref, ok := v["$ref"].(string); ok {
						if _, ok := defs[strings.TrimPrefix(ref, "#/$defs/")]; !ok {
							t.Errorf("unresolved $ref %q", ref)
						}
					}
					if pattern, ok := v["pattern"].(string); ok {
						if _, err := regexp.Compile(pattern); err != nil {
							t.Error(err)
						}
					}
					for _, item := range v {
						walk(item)
					}
				}
			}
			walk(schema)

			wantEqual(t, "runtime kind", d.RuntimeKind(), RuntimeXrayNative)
			if err := d.HotSyncUsers(context.Background(), UserDiff{}); !errors.Is(err, ErrRuntimeUnavailable) {
				t.Errorf("HotSyncUsers: %v", err)
			}
			if _, err := d.CollectTraffic(context.Background()); !errors.Is(err, ErrRuntimeUnavailable) {
				t.Errorf("CollectTraffic: %v", err)
			}
		})
	}
}

// fakeDriver overrides the metadata of a real driver.
type fakeDriver struct {
	VLESS
	id   string
	kind RuntimeKind
}

func (f fakeDriver) ID() string               { return f.id }
func (f fakeDriver) RuntimeKind() RuntimeKind { return f.kind }

func TestRegistry(t *testing.T) {
	r, err := NewBuiltinRegistry()
	if err != nil {
		t.Fatal(err)
	}
	list := r.List()
	var ids []string
	for _, d := range list {
		ids = append(ids, d.ID())
	}
	wantEqual(t, "driver IDs", ids, []string{
		"amneziawg", "http", "hysteria2", "mixed", "mtproto", "shadowsocks-2022", "socks",
		"trojan", "tuic", "tunnel", "vless", "vmess", "wireguard",
	})
	for name, d := range map[string]ProtocolDriver{
		"nil":          nil,
		"duplicate":    NewVLESS(),
		"bad id":       fakeDriver{id: "Bad_ID", kind: RuntimeXrayNative},
		"short id":     fakeDriver{id: "a", kind: RuntimeXrayNative},
		"unknown kind": fakeDriver{id: "ok", kind: "magic"},
	} {
		if err := r.Register(d); err == nil {
			t.Errorf("%s driver was registered", name)
		}
	}
	if _, ok := r.Get("missing"); ok {
		t.Error("found a driver that was never registered")
	}
}

func TestRegistryConcurrent(t *testing.T) {
	r := NewRegistry()
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id := fmt.Sprintf("driver-%d", i)
			if err := r.Register(fakeDriver{id: id, kind: RuntimeExternalPlugin}); err != nil {
				t.Error(err)
			}
			if _, ok := r.Get(id); !ok {
				t.Errorf("%s not found", id)
			}
			r.List()
		}()
	}
	wg.Wait()
	wantEqual(t, "driver count", len(r.List()), 32)
}

func TestSanitizeSlug(t *testing.T) {
	compact := strings.ReplaceAll(testDBID, "-", "")
	tests := map[string]string{
		"NL Amsterdam #1":                      "nl-amsterdam-1",
		"  --DE__Berlin--  ":                   "de-berlin",
		"Zürich":                               "z-rich",
		"node " + testDBID:                     "node",
		"node " + strings.ToUpper(testDBID):    "node",
		"a " + compact + " b":                  "a-b",
		strings.ReplaceAll(testDBID, "-", "_"): "",
		// Removing the inner UUID joins the rest into another UUID.
		"deadbeef-" + testUUID + "-dead-4eef-8ead-beefdeadbeef": "",
		"":          "",
		"Амстердам": "",
	}
	valid := regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	for name, want := range tests {
		got := SanitizeSlug(name)
		if !valid.MatchString(got) || embeddedUUID.MatchString(got) {
			t.Errorf("SanitizeSlug(%q) = %q, which is not a clean slug", name, got)
		}
		if want == "" {
			if !strings.HasPrefix(got, "host-") {
				t.Errorf("SanitizeSlug(%q) = %q, want a fallback slug", name, got)
			}
		} else if got != want {
			t.Errorf("SanitizeSlug(%q) = %q, want %q", name, got, want)
		}
	}
	if SanitizeSlug("Амстердам") == SanitizeSlug("Берлин") {
		t.Error("different non-Latin names share a slug")
	}
	if n := len(SanitizeSlug(strings.Repeat("xy", 200))); n > maxSlugLength {
		t.Errorf("slug length %d exceeds %d", n, maxSlugLength)
	}
}

func TestIsFQDN(t *testing.T) {
	for _, s := range []string{"example.com", "a-b.example.co", "xn--e1afmkfd.xn--p1ai"} {
		if !IsFQDN(s) {
			t.Errorf("%q was rejected", s)
		}
	}
	for _, s := range []string{
		"", "localhost", "1.2.3.4", "::1", "*.example.com", "-a.example.com", "a-.example.com",
		"example.com.", "a..com", "a_b.com", strings.Repeat("a", 64) + ".com", strings.Repeat("a.", 130) + "com",
	} {
		if IsFQDN(s) {
			t.Errorf("%q was accepted", s)
		}
	}
}
