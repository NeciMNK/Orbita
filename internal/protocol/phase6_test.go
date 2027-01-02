package protocol

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func key64(fill byte, length int) string {
	return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{fill}, length))
}

func plainConfig(settings object) object {
	return object{"tag": "in", "listen_port": 8443, "settings": settings}
}

func ssConfig(method string, length int) object {
	return plainConfig(object{"method": method, "password": key64(1, length)})
}

func wgConfig() object { return plainConfig(object{"private_key": key64(2, 32)}) }

func awgConfig() object {
	return plainConfig(object{
		"private_key": key64(2, 32), "Jc": 4, "Jmin": 40, "Jmax": 70, "S1": 50, "S2": 100,
		"H1": 1001, "H2": 1002, "H3": 1003, "H4": 1004,
	})
}

func hy2Config() object {
	return plainConfig(object{
		"certificate_file": "/c.pem", "key_file": "/k.pem", "auth_url": "http://127.0.0.1:9000/auth?node=1",
	})
}

func tuicConfig() object {
	return plainConfig(object{"certificate_file": "/c.pem", "key_file": "/k.pem"})
}

func mtprotoConfig() object {
	return plainConfig(object{"secret": strings.Repeat("ab", 16), "domain": "www.example.com"})
}

func tunnelConfig() object {
	return plainConfig(object{"target_address": "db.example.net", "target_port": 5432})
}

// set changes one key of the settings; nil removes it.
func set(cfg object, key string, value any) object {
	settings := cfg["settings"].(object)
	if value == nil {
		delete(settings, key)
	} else {
		settings[key] = value
	}
	return cfg
}

func testUsers() []UserCredential {
	return []UserCredential{{Email: "b", UUID: testUUID2}, {Email: "a", UUID: testUUID}}
}

func directHost(t *testing.T, cfg object) Host {
	t.Helper()
	return Host{ID: testDBID, Name: "NL 1", Domain: "nl.example.net", Port: 443, Inbound: toInbound(t, cfg)}
}

func mustServer(t *testing.T, d ProtocolDriver, cfg object, users []UserCredential) []byte {
	t.Helper()
	raw, err := d.RenderServerConfig(toInbound(t, cfg), users)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func mustClient(t *testing.T, d ProtocolDriver, host Host, user UserCredential, format SubFormat) *ClientOutbound {
	t.Helper()
	out, err := d.RenderClient(host, user, format)
	if err != nil {
		t.Fatal(err)
	}
	wantEqual(t, "tag", out.Tag, clientTag(host))
	if strings.Contains(string(out.JSON)+out.URI+out.Config, testDBID) {
		t.Error("client output contains a database ID")
	}
	return out
}

func mustURL(t *testing.T, text string) *url.URL {
	t.Helper()
	u, err := url.Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestBuiltinSchemas(t *testing.T) {
	registry, err := NewBuiltinRegistry()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range registry.List() {
		t.Run(d.ID(), func(t *testing.T) {
			schema := parseObject(t, d.SettingsJSONSchema())
			wantEqual(t, "$schema", schema["$schema"], jsonSchemaDraft)
			wantEqual(t, "type", schema["type"], "object")
			defs, _ := schema["$defs"].(object)
			var walk func(v any)
			walk = func(v any) {
				switch v := v.(type) {
				case []any:
					for _, item := range v {
						walk(item)
					}
				case object:
					if ref, ok := v["$ref"].(string); ok && defs[strings.TrimPrefix(ref, "#/$defs/")] == nil {
						t.Errorf("unresolved $ref %q", ref)
					}
					if pattern, ok := v["pattern"].(string); ok {
						if _, err := regexp.Compile(pattern); err != nil {
							t.Error(err)
						}
					}
					// A plain object schema must define all properties that it requires.
					required, _ := v["required"].([]any)
					if properties, ok := v["properties"].(object); ok && v["type"] == "object" {
						for _, name := range required {
							if properties[name.(string)] == nil {
								t.Errorf("required property %v is not defined", name)
							}
						}
					}
					for _, item := range v {
						walk(item)
					}
				}
			}
			walk(schema)
			if err := d.HotSyncUsers(context.Background(), UserDiff{}); !errors.Is(err, ErrRuntimeUnavailable) {
				t.Errorf("HotSyncUsers: %v", err)
			}
			if _, err := d.CollectTraffic(context.Background()); !errors.Is(err, ErrRuntimeUnavailable) {
				t.Errorf("CollectTraffic: %v", err)
			}
		})
	}
}

func TestPhase6Accepts(t *testing.T) {
	fakeTLS := "ee" + strings.Repeat("ab", 16) + hex.EncodeToString([]byte("www.example.com"))
	tests := []struct {
		name   string
		driver ProtocolDriver
		cfg    object
	}{
		{"vmess reality", NewVMess(), realityConfig(t, "tcp")},
		{"vmess ws", NewVMess(), tlsConfig("ws")},
		{"ss aes-128", NewShadowsocks2022(), ssConfig(ssAES128, 16)},
		{"ss aes-256", NewShadowsocks2022(), ssConfig(ssAES256, 32)},
		{"ss chacha20", NewShadowsocks2022(), with(ssConfig(ssChaCha, 32), "network", "udp")},
		{"wireguard", NewWireGuard(), wgConfig()},
		{"wireguard peer", NewWireGuard(), set(set(wgConfig(), "mtu", 1280), "peers", []object{
			{"public_key": key64(9, 32), "preshared_key": key64(8, 32), "allowed_ips": []string{"192.168.7.0/24", "fd00::/64"}},
		})},
		{"http", NewHTTPProxy(), object{"tag": "in", "listen_port": 1, "network": "tcp", "security": "none", "transport_params": object{}}},
		{"socks", NewSOCKSProxy(), plainConfig(object{"udp": true})},
		{"tunnel", NewTunnel(), with(tunnelConfig(), "network", "tcp,udp")},
		{"tunnel ip", NewTunnel(), set(tunnelConfig(), "target_address", "2001:db8::1")},
		{"hysteria2", NewHysteria2(), hy2Config()},
		{"hysteria2 https obfs", NewHysteria2(), set(set(hy2Config(), "auth_url", "https://a.example.com/x"), "obfs_password", "12345")},
		{"tuic", NewTUIC(), tuicConfig()},
		{"tuic new_reno", NewTUIC(), set(set(tuicConfig(), "congestion_control", "new_reno"), "alpn", []string{"h3"})},
		{"amneziawg", NewAmneziaWG(), awgConfig()},
		{"mtproto", NewMTProto(), mtprotoConfig()},
		{"mtproto full secret", NewMTProto(), plainConfig(object{"secret": fakeTLS})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.driver.ValidateInbound(rawJSON(t, tt.cfg)); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestPhase6Rejects(t *testing.T) {
	peer := func(key, network string) []object {
		return []object{{"public_key": key, "allowed_ips": []string{network}}}
	}
	server, err := checkWireGuard(toInbound(t, wgConfig()))
	if err != nil {
		t.Fatal(err)
	}
	// Each case has a single defect, and wantErr must name it.
	tests := []struct {
		name    string
		driver  ProtocolDriver
		cfg     object
		wantErr string
	}{
		{"vmess flow", NewVMess(), with(realityConfig(t, "tcp"), "flow", flowVision), "flow"},
		{"vmess certificates without tls", NewVMess(), with(tlsConfig("tcp"), "security", "none"), "only allowed with tls"},

		{"ss method", NewShadowsocks2022(), ssConfig("rc4-md5", 32), "settings.method"},
		{"ss aes-128 long key", NewShadowsocks2022(), ssConfig(ssAES128, 32), "exactly 16 bytes"},
		{"ss aes-256 short key", NewShadowsocks2022(), ssConfig(ssAES256, 16), "exactly 32 bytes"},
		{"ss chacha20 short key", NewShadowsocks2022(), ssConfig(ssChaCha, 31), "exactly 32 bytes"},
		{"ss not base64", NewShadowsocks2022(), set(ssConfig(ssAES128, 16), "password", "hunter2"), "settings.password"},
		{"ss line break", NewShadowsocks2022(), set(ssConfig(ssAES128, 16), "password", key64(1, 16)+"\n"), "settings.password"},
		{"ss network", NewShadowsocks2022(), with(ssConfig(ssAES128, 16), "network", "ws"), "network"},
		{"ss sni pool", NewShadowsocks2022(), with(ssConfig(ssAES128, 16), "sni_pool", []string{"a.example.com"}), "sni_pool"},
		{"ss flow", NewShadowsocks2022(), with(ssConfig(ssAES128, 16), "flow", "x"), "flow"},
		{"ss transport", NewShadowsocks2022(), with(ssConfig(ssAES128, 16), "transport_params", object{"server": object{}}), "transport_params"},
		{"ss protocol", NewShadowsocks2022(), with(ssConfig(ssAES128, 16), "protocol", "vless"), "protocol"},

		{"wg missing key", NewWireGuard(), plainConfig(object{}), "private_key"},
		{"wg short key", NewWireGuard(), set(wgConfig(), "private_key", key64(1, 31)), "private_key"},
		{"wg mtu", NewWireGuard(), set(wgConfig(), "mtu", 9000), "mtu"},
		{"wg small pool", NewWireGuard(), set(wgConfig(), "address_pool", "10.1.1.0/24"), "address_pool"},
		{"wg unmasked pool", NewWireGuard(), set(wgConfig(), "address_pool", "10.1.1.1/16"), "address_pool"},
		{"wg ipv6 pool", NewWireGuard(), set(wgConfig(), "address_pool", "fd00::/16"), "address_pool"},
		{"wg dns injection", NewWireGuard(), set(wgConfig(), "dns", []string{"1.1.1.1\nPostUp = x"}), "dns"},
		{"wg peer key", NewWireGuard(), set(wgConfig(), "peers", peer("x", "192.168.0.0/24")), "public_key"},
		{"wg peer is server", NewWireGuard(), set(wgConfig(), "peers", peer(publicKeyText(server.key), "192.168.0.0/24")), "already used"},
		{"wg peer in pool", NewWireGuard(), set(wgConfig(), "peers", peer(key64(9, 32), "10.2.0.0/16")), "overlaps the address pool"},
		{"wg peer overlap", NewWireGuard(), set(wgConfig(), "peers",
			append(peer(key64(9, 32), "192.168.0.0/16"), peer(key64(8, 32), "192.168.1.0/24")...)), "overlaps another"},
		{"wg tls", NewWireGuard(), with(wgConfig(), "security", "tls"), "security"},
		{"wg tcp", NewWireGuard(), with(wgConfig(), "network", "tcp"), "network"},

		{"http settings", NewHTTPProxy(), plainConfig(object{"accounts": []string{}}), "unknown field"},
		{"socks security", NewSOCKSProxy(), with(plainConfig(object{}), "security", "tls"), "security"},
		{"tunnel address", NewTunnel(), set(tunnelConfig(), "target_address", "a b"), "target_address"},
		{"tunnel port", NewTunnel(), set(tunnelConfig(), "target_port", 0), "target_port"},

		{"hy2 relative cert", NewHysteria2(), set(hy2Config(), "certificate_file", "c.pem"), "absolute"},
		{"hy2 no auth url", NewHysteria2(), set(hy2Config(), "auth_url", nil), "auth_url"},
		{"hy2 remote http", NewHysteria2(), set(hy2Config(), "auth_url", "http://203.0.113.5/auth"), "must use https"},
		{"hy2 localhost name", NewHysteria2(), set(hy2Config(), "auth_url", "http://localhost/auth"), "must use https"},
		{"hy2 short obfs", NewHysteria2(), set(hy2Config(), "obfs_password", "abc"), "obfs_password"},
		{"hy2 server name", NewHysteria2(), set(hy2Config(), "server_name", "*.example.com"), "server_name"},

		{"tuic congestion", NewTUIC(), set(tuicConfig(), "congestion_control", "reno"), "congestion_control"},
		{"tuic alpn", NewTUIC(), set(tuicConfig(), "alpn", []string{"h2"}), "alpn"},
		{"tuic no key", NewTUIC(), set(tuicConfig(), "key_file", nil), "key_file"},

		{"awg missing", NewAmneziaWG(), set(awgConfig(), "S1", nil), "S1: is required"},
		{"awg Jc", NewAmneziaWG(), set(awgConfig(), "Jc", 129), "Jc"},
		{"awg Jmin", NewAmneziaWG(), set(awgConfig(), "Jmin", 70), "less than Jmax"},
		{"awg Jmax", NewAmneziaWG(), set(awgConfig(), "Jmax", 1281), "Jmax"},
		{"awg sizes", NewAmneziaWG(), set(awgConfig(), "S2", 106), "S1 + 56"},
		{"awg plain header", NewAmneziaWG(), set(awgConfig(), "H1", 1), "H1"},
		{"awg same headers", NewAmneziaWG(), set(awgConfig(), "H4", 1001), "differ"},

		{"mtproto not hex", NewMTProto(), set(mtprotoConfig(), "secret", strings.Repeat("zz", 16)), "hexadecimal"},
		{"mtproto short", NewMTProto(), set(mtprotoConfig(), "secret", "abcd"), "32 hex digits"},
		{"mtproto dd secret", NewMTProto(), set(mtprotoConfig(), "secret", "dd"+strings.Repeat("ab", 16)), "32 hex digits"},
		{"mtproto no domain", NewMTProto(), set(mtprotoConfig(), "domain", nil), "domain"},
		{"mtproto ip domain", NewMTProto(), set(mtprotoConfig(), "domain", "1.2.3.4"), "domain"},
		{"mtproto other domain", NewMTProto(), set(mtprotoConfig(), "secret",
			"ee"+strings.Repeat("ab", 16)+hex.EncodeToString([]byte("a.example.com"))), "differs"},
		{"port", NewMTProto(), with(mtprotoConfig(), "listen_port", 0), "listen_port"},
		{"tag", NewMTProto(), with(mtprotoConfig(), "tag", " "), "tag"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.driver.ValidateInbound(rawJSON(t, tt.cfg))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("got %v, want an error containing %q", err, tt.wantErr)
			}
			settings, _ := tt.cfg["settings"].(object)
			for _, name := range []string{"password", "private_key", "secret", "obfs_password"} {
				if value, _ := settings[name].(string); value != "" && strings.Contains(err.Error(), value) {
					t.Errorf("error reveals %s: %v", name, err)
				}
			}
		})
	}
}

// TestPhase6ServerIsDeterministic covers the contract that the node config changes only
// if the users do.
func TestPhase6ServerIsDeterministic(t *testing.T) {
	configs := map[ProtocolDriver]object{
		NewVMess(): tlsConfig("tcp"), NewShadowsocks2022(): ssConfig(ssAES128, 16), NewWireGuard(): wgConfig(),
		NewHTTPProxy(): plainConfig(object{}), NewSOCKSProxy(): plainConfig(object{}), NewMixedProxy(): plainConfig(object{}), NewTunnel(): tunnelConfig(),
		NewHysteria2(): hy2Config(), NewTUIC(): tuicConfig(), NewAmneziaWG(): awgConfig(), NewMTProto(): mtprotoConfig(),
	}
	for d, cfg := range configs {
		t.Run(d.ID(), func(t *testing.T) {
			users := testUsers()
			first := mustServer(t, d, cfg, users)
			second := mustServer(t, d, cfg, []UserCredential{users[1], users[0]})
			if !bytes.Equal(first, second) {
				t.Error("output depends on the order of the users")
			}
			if d.ID() == tunnelID {
				return // has no users
			}
			duplicate := []UserCredential{users[0], users[0]}
			if _, err := d.RenderServerConfig(toInbound(t, cfg), duplicate); err == nil {
				t.Error("duplicate users were accepted")
			}
		})
	}
}

func TestVMessRender(t *testing.T) {
	d, user := NewVMess(), UserCredential{UUID: testUUID}
	server := parseObject(t, mustServer(t, d, tlsConfig("ws"), testUsers()))
	wantEqual(t, "protocol", server["protocol"], "vmess")
	wantEqual(t, "client", dig(t, server, "settings", "clients", 0), object{"id": testUUID, "email": "a"})

	ws := directHost(t, with(tlsConfig("ws"), "transport_params", object{"server": object{"path": "/ws"}}))
	client := parseObject(t, mustClient(t, d, ws, user, SubFormatXray).JSON)
	wantEqual(t, "user", dig(t, client, "settings", "vnext", 0, "users", 0), object{"id": testUUID, "security": "auto"})

	encoded, ok := strings.CutPrefix(mustClient(t, d, ws, user, SubFormatURI).URI, "vmess://")
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if !ok || err != nil {
		t.Fatalf("not a base64 link: %v", err)
	}
	wantEqual(t, "link", parseObject(t, raw), object{
		"v": "2", "ps": "NL 1", "add": "nl.example.net", "port": "443", "id": testUUID, "aid": "0", "scy": "auto",
		"net": "ws", "type": "none", "host": "nl.example.net", "path": "/ws", "tls": "tls",
		"sni": "nl.example.net", "alpn": "http/1.1", "fp": "firefox",
	})

	reality := directHost(t, realityConfig(t, "tcp"))
	u := mustURL(t, mustClient(t, d, reality, user, SubFormatURI).URI)
	wantEqual(t, "user", u.User.Username(), testUUID)
	wantEqual(t, "encryption", u.Query().Get("encryption"), "auto")
	wantEqual(t, "pbk", u.Query().Get("pbk"), reality.Inbound.RealityPublicKey)

	if _, err := d.RenderClient(reality, UserCredential{UUID: "x"}, SubFormatURI); err == nil {
		t.Error("invalid UUID was accepted")
	}
}

func TestShadowsocks2022Render(t *testing.T) {
	d, user := NewShadowsocks2022(), UserCredential{UUID: testUUID}
	for method, length := range ssKeyLength {
		t.Run(method, func(t *testing.T) {
			cfg := ssConfig(method, length)
			server := parseObject(t, mustServer(t, d, cfg, testUsers()))
			wantEqual(t, "protocol", server["protocol"], "shadowsocks")
			wantEqual(t, "network", dig(t, server, "settings", "network"), "tcp,udp")
			if server["listen"] != nil {
				t.Error("an inbound with users does not listen publicly")
			}
			want := key64(1, length)
			if method == ssChaCha {
				if dig(t, server, "settings").(object)["clients"] != nil {
					t.Error("chacha20 has no multi-user mode")
				}
			} else {
				// The key that the server expects must be the one that the client sends.
				userKey := dig(t, server, "settings", "clients", 0, "password").(string)
				if _, ok := decodeKey(userKey, length); !ok {
					t.Errorf("user key %q has a wrong length", userKey)
				}
				want += ":" + userKey
			}
			host := directHost(t, cfg)
			client := parseObject(t, mustClient(t, d, host, user, SubFormatXray).JSON)
			wantEqual(t, "server", dig(t, client, "settings", "servers", 0), object{
				"address": "nl.example.net", "port": float64(443), "method": method, "password": want,
			})
			u := mustURL(t, mustClient(t, d, host, user, SubFormatURI).URI)
			password, _ := u.User.Password()
			wantEqual(t, "link", []string{u.Scheme, u.User.Username(), password, u.Host, u.Fragment},
				[]string{"ss", method, want, "nl.example.net:443", "NL 1"})

			// Without users, the server key alone would still be accepted.
			wantEqual(t, "listen", parseObject(t, mustServer(t, d, cfg, nil))["listen"], "127.0.0.1")
		})
	}

	imported := UserCredential{Email: "a", Password: key64(5, 16)}
	server := parseObject(t, mustServer(t, d, ssConfig(ssAES128, 16), []UserCredential{imported}))
	wantEqual(t, "imported key", dig(t, server, "settings", "clients", 0, "password"), imported.Password)
}

func TestWireGuardRender(t *testing.T) {
	d, user := NewWireGuard(), UserCredential{UUID: testUUID}
	cfg := set(set(wgConfig(), "address_pool", "10.66.0.0/16"), "peers", []object{
		{"public_key": key64(9, 32), "preshared_key": key64(8, 32), "allowed_ips": []string{"192.168.7.0/24"}},
	})
	server := parseObject(t, mustServer(t, d, cfg, testUsers()))
	wantEqual(t, "secretKey", dig(t, server, "settings", "secretKey"), key64(2, 32))
	wantEqual(t, "mtu", dig(t, server, "settings", "mtu"), float64(1420))
	wantEqual(t, "address", dig(t, server, "settings", "address"), []any{"10.66.0.1"})
	wantEqual(t, "static peer", dig(t, server, "settings", "peers", 0), object{
		"publicKey": key64(9, 32), "preSharedKey": key64(8, 32), "allowedIPs": []any{"192.168.7.0/24"},
	})

	host := directHost(t, cfg)
	client := parseObject(t, mustClient(t, d, host, user, SubFormatXray).JSON)
	private := dig(t, client, "settings", "secretKey").(string)
	address := dig(t, client, "settings", "address", 0).(string)
	if !strings.HasPrefix(address, "10.66.") {
		t.Errorf("address %s is outside of the pool", address)
	}
	// Both sides are rendered separately, so check that they belong together.
	s, err := checkWireGuard(host.Inbound)
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.client(UserCredential{Password: private})
	if err != nil {
		t.Fatal(err)
	}
	wantEqual(t, "user peer", dig(t, server, "settings", "peers", 1),
		object{"publicKey": publicKeyText(c.key), "allowedIPs": []any{address}})
	wantEqual(t, "server key", dig(t, client, "settings", "peers", 0, "publicKey"), publicKeyText(s.key))

	u := mustURL(t, mustClient(t, d, host, user, SubFormatURI).URI)
	wantEqual(t, "link", []string{u.Scheme, u.User.Username(), u.Host, u.Query().Get("address"), u.Query().Get("publickey")},
		[]string{"wireguard", private, "nl.example.net:443", address, publicKeyText(s.key)})

	conf := mustClient(t, d, host, user, SubFormatWGConf).Config
	for _, line := range []string{"PrivateKey = " + private, "Address = " + address, "Endpoint = nl.example.net:443",
		"AllowedIPs = 0.0.0.0/0, ::/0", "MTU = 1420", "DNS = 1.1.1.1"} {
		if !strings.Contains(conf, line+"\n") {
			t.Errorf("missing line %q in:\n%s", line, conf)
		}
	}
	if strings.Contains(conf, key64(2, 32)) {
		t.Error("client config contains the server private key")
	}

	// 65533 addresses for 2000 users collide with near certainty.
	many := make([]UserCredential, 2000)
	for i := range many {
		many[i] = UserCredential{Email: hex.EncodeToString([]byte{byte(i >> 8), byte(i)}), Password: "p" + hex.EncodeToString([]byte{byte(i >> 8), byte(i)})}
	}
	if _, err := d.RenderServerConfig(host.Inbound, many); err == nil || !strings.Contains(err.Error(), "same tunnel address") {
		t.Errorf("address collision: got %v", err)
	}
}

func TestAmneziaWGRender(t *testing.T) {
	d, user := NewAmneziaWG(), UserCredential{UUID: testUUID}
	server := string(mustServer(t, d, awgConfig(), testUsers()))
	client := mustClient(t, d, directHost(t, awgConfig()), user, SubFormatWGConf).Config
	params := "Jc = 4\nJmin = 40\nJmax = 70\nS1 = 50\nS2 = 100\nH1 = 1001\nH2 = 1002\nH3 = 1003\nH4 = 1004\n"
	for name, conf := range map[string]string{"server": server, "client": client} {
		if !strings.HasPrefix(conf, "[Interface]\n") || !strings.Contains(conf, params) {
			t.Errorf("%s config lacks the parameters:\n%s", name, conf)
		}
	}
	if !strings.Contains(server, "ListenPort = 8443\n") || !strings.Contains(server, "Address = 10.0.0.1/8\n") ||
		strings.Count(server, "[Peer]") != 2 {
		t.Errorf("unexpected server config:\n%s", server)
	}
	address := regexp.MustCompile(`Address = (\S+)`).FindStringSubmatch(client)
	if address == nil || !strings.Contains(server, "AllowedIPs = "+address[1]+"\n") {
		t.Errorf("the server does not know the client address %v", address)
	}
}

func TestPlainProxiesRender(t *testing.T) {
	user := UserCredential{Email: "a", UUID: testUUID}
	for _, d := range []ProtocolDriver{NewHTTPProxy(), NewSOCKSProxy(), NewMixedProxy()} {
		t.Run(d.ID(), func(t *testing.T) {
			cfg := plainConfig(object{})
			raw := mustServer(t, d, cfg, []UserCredential{user})
			server := parseObject(t, raw)
			out := mustClient(t, d, directHost(t, cfg), user, SubFormatXray)
			wantEqual(t, "account", dig(t, parseObject(t, out.JSON), "settings", "servers", 0, "users", 0),
				dig(t, server, "settings", "accounts", 0))
			// These go over the wire in clear text.
			if bytes.Contains(raw, []byte(testUUID)) || bytes.Contains(out.JSON, []byte(testUUID)) {
				t.Error("the user's UUID is used as a clear text password")
			}
			// No accounts means no authentication.
			wantEqual(t, "listen", parseObject(t, mustServer(t, d, cfg, nil))["listen"], "127.0.0.1")
		})
	}
	socks := parseObject(t, mustServer(t, NewSOCKSProxy(), plainConfig(object{"udp": true}), []UserCredential{user}))
	wantEqual(t, "auth", dig(t, socks, "settings", "auth"), "password")
	wantEqual(t, "udp", dig(t, socks, "settings", "udp"), true)

	tunnel := parseObject(t, mustServer(t, NewTunnel(), tunnelConfig(), nil))
	wantEqual(t, "protocol", tunnel["protocol"], "dokodemo-door")
	wantEqual(t, "settings", tunnel["settings"], object{"address": "db.example.net", "port": float64(5432), "network": "tcp"})
}

func TestHysteria2Render(t *testing.T) {
	d, user := NewHysteria2(), UserCredential{Email: "a", UUID: testUUID, Password: "p@ss:/ 1"}
	cfg := set(hy2Config(), "obfs_password", "s&lt #1")
	raw := mustServer(t, d, cfg, []UserCredential{user})
	wantEqual(t, "server", parseObject(t, raw), object{
		"listen": ":8443",
		"tls":    object{"cert": "/c.pem", "key": "/k.pem"},
		"auth": object{"type": "http", "http": object{
			"url": "http://127.0.0.1:9000/auth?node=1", "insecure": false}},
		"obfs": object{"type": "salamander", "salamander": object{"password": "s&lt #1"}},
	})
	if parseObject(t, mustServer(t, d, hy2Config(), nil))["obfs"] != nil {
		t.Error("obfuscation is on without a password")
	}

	u := mustURL(t, mustClient(t, d, directHost(t, cfg), user, SubFormatURI).URI)
	q := u.Query()
	wantEqual(t, "link", []string{u.Scheme, u.User.Username(), u.Host, q.Get("sni"), q.Get("obfs"), q.Get("obfs-password"), u.Fragment},
		[]string{"hysteria2", user.Password, "nl.example.net:443", "nl.example.net", "salamander", "s&lt #1", "NL 1"})

	ip := directHost(t, hy2Config())
	ip.Domain = "203.0.113.5"
	if _, err := d.RenderClient(ip, user, SubFormatURI); err == nil {
		t.Error("an IP address without a server name was accepted")
	}
	ip.Inbound = toInbound(t, set(hy2Config(), "server_name", "cert.example.com"))
	u = mustURL(t, mustClient(t, d, ip, user, SubFormatURI).URI)
	wantEqual(t, "sni", u.Query().Get("sni"), "cert.example.com")
}

func TestTUICRender(t *testing.T) {
	d := NewTUIC()
	users := []UserCredential{{Email: "a", UUID: testUUID, Password: "p:w@"}, {Email: "b", UUID: testUUID2}}
	server := parseObject(t, mustServer(t, d, set(tuicConfig(), "congestion_control", "cubic"), users))
	wantEqual(t, "users", server["users"], object{testUUID: "p:w@", testUUID2: testUUID2})
	wantEqual(t, "congestion", server["congestion_control"], "cubic")
	wantEqual(t, "alpn", server["alpn"], []any{"h3"})
	wantEqual(t, "0-RTT", server["zero_rtt_handshake"], false)

	u := mustURL(t, mustClient(t, d, directHost(t, tuicConfig()), users[0], SubFormatURI).URI)
	password, _ := u.User.Password()
	q := u.Query()
	wantEqual(t, "link", []string{u.Scheme, u.User.Username(), password, u.Host, q.Get("congestion_control"), q.Get("alpn"), q.Get("sni")},
		[]string{"tuic", testUUID, "p:w@", "nl.example.net:443", "bbr", "h3", "nl.example.net"})

	same := []UserCredential{{Email: "a", UUID: testUUID}, {Email: "b", UUID: testUUID}}
	if _, err := d.RenderServerConfig(toInbound(t, tuicConfig()), same); err == nil {
		t.Error("two users with the same UUID were accepted")
	}
}

func TestMTProtoRender(t *testing.T) {
	d, user := NewMTProto(), UserCredential{Email: `x" = "y`, UUID: testUUID}
	u := mustURL(t, mustClient(t, d, directHost(t, mtprotoConfig()), user, SubFormatURI).URI)
	secret := u.Query().Get("secret")
	wantEqual(t, "link", []string{u.Scheme, u.Host, u.Query().Get("server"), u.Query().Get("port")},
		[]string{"tg", "proxy", "nl.example.net", "443"})
	if len(secret) != 2+32+2*len("www.example.com") || !strings.HasPrefix(secret, "ee") ||
		!strings.HasSuffix(secret, hex.EncodeToString([]byte("www.example.com"))) {
		t.Errorf("unexpected secret %q", secret)
	}
	wantEqual(t, "server", string(mustServer(t, d, mtprotoConfig(), []UserCredential{user})),
		"bind-to = \"0.0.0.0:8443\"\n\n[secrets]\n\"x\\\" = \\\"y\" = \""+secret+"\"\n")

	user.Email = "a\nb"
	if _, err := d.RenderServerConfig(toInbound(t, mtprotoConfig()), []UserCredential{user}); err == nil {
		t.Error("a line break in the label was accepted")
	}
}

func TestPhase6ClientRejects(t *testing.T) {
	user := UserCredential{UUID: testUUID}
	tests := []struct {
		driver ProtocolDriver
		cfg    object
		format SubFormat // a supported one
		udp    bool
	}{
		{NewVMess(), tlsConfig("tcp"), SubFormatURI, false},
		{NewShadowsocks2022(), ssConfig(ssAES128, 16), SubFormatURI, false},
		{NewWireGuard(), wgConfig(), SubFormatURI, true},
		{NewHTTPProxy(), plainConfig(object{}), SubFormatXray, false},
		{NewSOCKSProxy(), plainConfig(object{}), SubFormatXray, false},
		{NewMixedProxy(), plainConfig(object{}), SubFormatXray, false},
		{NewHysteria2(), hy2Config(), SubFormatURI, true},
		{NewTUIC(), tuicConfig(), SubFormatURI, true},
		{NewAmneziaWG(), awgConfig(), SubFormatWGConf, true},
		{NewMTProto(), mtprotoConfig(), SubFormatURI, false},
	}
	for _, tt := range tests {
		t.Run(tt.driver.ID(), func(t *testing.T) {
			host := directHost(t, tt.cfg)
			mustClient(t, tt.driver, host, user, tt.format)
			if _, err := tt.driver.RenderClient(host, user, SubFormatClash); !errors.Is(err, ErrUnsupportedFormat) {
				t.Errorf("clash: got %v, want ErrUnsupportedFormat", err)
			}
			if _, err := tt.driver.RenderClient(host, UserCredential{}, tt.format); err == nil {
				t.Error("a user without credentials was accepted")
			}
			relay := host
			relay.IsWhitelistRelay = true
			if _, err := tt.driver.RenderClient(relay, user, tt.format); (err != nil) != tt.udp {
				t.Errorf("relay: got %v, want an error only for UDP protocols", err)
			}
			relay.Domain = "203.0.113.5"
			if _, err := tt.driver.RenderClient(relay, user, tt.format); err == nil {
				t.Error("a relay with an IP address was accepted")
			}
			host.Port = 0
			if _, err := tt.driver.RenderClient(host, user, tt.format); err == nil {
				t.Error("port 0 was accepted")
			}
		})
	}
	if _, err := NewTunnel().RenderClient(directHost(t, tunnelConfig()), user, SubFormatXray); !errors.Is(err, ErrUnsupportedFormat) {
		t.Errorf("tunnel: got %v, want ErrUnsupportedFormat", err)
	}
}

// fakePlugin is a plugin whose responses can be replaced per route.
type fakePlugin struct {
	replies  map[string]string // by path; status 200
	requests map[string]string // last body by path
	tokens   map[string]bool
}

func newFakePlugin() *fakePlugin {
	return &fakePlugin{
		replies: map[string]string{
			"/schema":        `{"$schema":"` + jsonSchemaDraft + `","type":"object"}`,
			"/validate":      `{"valid":true}`,
			"/render-server": `{"config":{"ok":true}}`,
			"/render-client": `{"uri":"custom://x"}`,
		},
		requests: map[string]string{}, tokens: map[string]bool{},
	}
}

func (f *fakePlugin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.requests[r.URL.Path] = string(body)
	f.tokens[r.Header.Get("Authorization")] = true
	if reply, ok := f.replies[r.URL.Path]; ok {
		_, _ = io.WriteString(w, reply)
		return
	}
	w.WriteHeader(http.StatusUnprocessableEntity)
	_, _ = io.WriteString(w, `{"error":"bad\nformat","code":"unsupported_format"}`)
}

func writeManifest(t *testing.T, dir, file string, m PluginManifest) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, file), rawJSON(t, m), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestExternalPluginLoader(t *testing.T) {
	plugin := newFakePlugin()
	server := httptest.NewServer(plugin)
	defer server.Close()
	// A proxy from the environment must not see the credentials.
	t.Setenv("HTTP_PROXY", "http://203.0.113.5:3128")

	dir := t.TempDir()
	writeManifest(t, dir, "10-good.json", PluginManifest{"custom", "Custom", server.URL, "ORBITA_PLUGIN_TEST"})
	writeManifest(t, dir, "20-builtin.json", PluginManifest{"vless", "Fake VLESS", server.URL, ""})
	writeManifest(t, dir, "30-remote.json", PluginManifest{"remote", "Remote", "http://203.0.113.5:80", ""})
	writeManifest(t, dir, "ignored.txt", PluginManifest{})
	registry, err := NewBuiltinRegistry()
	if err != nil {
		t.Fatal(err)
	}
	loader := ExternalPluginLoader{Dir: dir, Getenv: func(name string) string {
		return map[string]string{"ORBITA_PLUGIN_TEST": "tok"}[name]
	}}
	ids, err := loader.Load(context.Background(), registry)
	wantEqual(t, "ids", ids, []string{"custom"})
	if err == nil || !strings.Contains(err.Error(), "20-builtin.json") || !strings.Contains(err.Error(), "30-remote.json") {
		t.Errorf("failures are not reported: %v", err)
	}
	if d, _ := registry.Get("vless"); d.RuntimeKind() != RuntimeXrayNative {
		t.Error("a plugin replaced a built-in driver")
	}
	d, ok := registry.Get("custom")
	if !ok {
		t.Fatal("plugin is not registered")
	}
	wantEqual(t, "kind", d.RuntimeKind(), RuntimeExternalPlugin)
	wantEqual(t, "name", d.DisplayName(), "Custom")
	wantEqual(t, "schema", string(d.SettingsJSONSchema()), plugin.replies["/schema"])

	cfg := with(with(plainConfig(object{"a": 1}), "id", testDBID), "node_id", testDBID)
	if err := d.ValidateInbound(rawJSON(t, cfg)); err != nil {
		t.Error(err)
	}
	if !plugin.tokens["Bearer tok"] {
		t.Error("the token was not sent")
	}
	if err := d.ValidateInbound(rawJSON(t, with(plainConfig(nil), "listen_port", 0))); err == nil {
		t.Error("port 0 was accepted")
	}

	wantEqual(t, "server config", string(mustServer(t, d, cfg, testUsers())), `{"ok":true}`)
	var request struct{ Users []pluginUser }
	if err := json.Unmarshal([]byte(plugin.requests["/render-server"]), &request); err != nil {
		t.Fatal(err)
	}
	wantEqual(t, "users", request.Users, []pluginUser{{Email: "a", UUID: testUUID}, {Email: "b", UUID: testUUID2}})
	plugin.replies["/render-server"] = `{"config":"key = 1\n"}`
	wantEqual(t, "text config", string(mustServer(t, d, cfg, nil)), "key = 1\n")

	host := directHost(t, cfg)
	user := UserCredential{Email: "internal-label", UUID: testUUID}
	wantEqual(t, "link", mustClient(t, d, host, user, SubFormatURI).URI, "custom://x")
	for path, body := range plugin.requests {
		if strings.Contains(body, testDBID) {
			t.Errorf("%s received a database ID: %s", path, body)
		}
	}
	if strings.Contains(plugin.requests["/render-client"], "internal-label") {
		t.Error("/render-client received the email")
	}
	// A plugin must not be able to choose the tag that marks relays.
	plugin.replies["/render-client"] = `{"json":{"tag":"proxy-wl-evil","protocol":"x"}}`
	out := mustClient(t, d, host, user, SubFormatXray)
	wantEqual(t, "outbound", parseObject(t, out.JSON), object{"tag": "proxy-direct-nl-1", "protocol": "x"})

	for name, reply := range map[string]string{
		"nothing": `{}`, "wrong field": `{"json":{}}`, "two fields": `{"uri":"a://b","config":"c"}`,
		"line break": `{"uri":"a://b\nvless://c"}`, "not JSON": `<html>`,
	} {
		plugin.replies["/render-client"] = reply
		if _, err := d.RenderClient(host, user, SubFormatURI); err == nil {
			t.Errorf("client response with %s was accepted", name)
		}
	}
	delete(plugin.replies, "/render-client")
	if _, err := d.RenderClient(host, user, SubFormatURI); !errors.Is(err, ErrUnsupportedFormat) {
		t.Errorf("got %v, want ErrUnsupportedFormat", err)
	}
	for _, reply := range []string{`{}`, `{"config":null}`, `{"config":""}`, `{"config":1}`} {
		plugin.replies["/render-server"] = reply
		if _, err := d.RenderServerConfig(host.Inbound, nil); err == nil {
			t.Errorf("server response %s was accepted", reply)
		}
	}
	plugin.replies["/validate"] = `{"valid":false,"error":"no\u001b[31m good"}`
	if err := d.ValidateInbound(rawJSON(t, cfg)); err == nil || err.Error() != "custom: no [31m good" {
		t.Errorf("unexpected validation error: %v", err)
	}
}

func TestPluginEndpoints(t *testing.T) {
	for _, endpoint := range []string{
		"http://127.0.0.1:9000", "http://127.0.0.2:9000/base/", "http://[::1]:9000", "unix:///run/plugin.sock",
	} {
		if _, _, err := pluginClient(endpoint); err != nil {
			t.Errorf("%s was rejected: %v", endpoint, err)
		}
	}
	for _, endpoint := range []string{
		"", "127.0.0.1:9000", "http://", "http://127.0.0.1", "http://0.0.0.0:9000", "http://10.0.0.5:9000",
		"http://203.0.113.5:9000", "http://[2001:db8::1]:9000", "http://plugin.example.com:9000",
		// Names can resolve to anything, and such addresses are parsed differently elsewhere.
		"http://localhost:9000", "http://127.0.0.1.example.com:9000", "http://127.1:9000", "http://2130706433:9000",
		"http://127.0.0.1@203.0.113.5:9000", "http://user@127.0.0.1:9000", "http://127.0.0.1:9000?x=1", "http://127.0.0.1:9000#x",
		"https://127.0.0.1:9000", "ftp://127.0.0.1:9000", "file:///etc/passwd",
		"unix://run/plugin.sock", "unix:run/plugin.sock", "unix://",
	} {
		if _, _, err := pluginClient(endpoint); err == nil {
			t.Errorf("%q was accepted", endpoint)
		}
	}
}

func TestPluginManifestRejects(t *testing.T) {
	server := httptest.NewServer(newFakePlugin())
	defer server.Close()
	var redirected bool
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected = true }))
	defer target.Close()
	redirect := httptest.NewServer(http.RedirectHandler(target.URL, http.StatusTemporaryRedirect))
	defer redirect.Close()
	badSchema := newFakePlugin()
	badSchema.replies["/schema"] = `{"type":"object"}`
	noDraft := httptest.NewServer(badSchema)
	defer noDraft.Close()
	huge := newFakePlugin()
	huge.replies["/schema"] = strings.Repeat(" ", maxPluginResponse+1)
	tooLarge := httptest.NewServer(huge)
	defer tooLarge.Close()
	stopped := httptest.NewServer(newFakePlugin())
	stopped.Close()

	manifest := func(id, name, endpoint, env string) string {
		return string(rawJSON(t, PluginManifest{id, name, endpoint, env}))
	}
	for name, tt := range map[string]struct{ content, wantErr string }{
		"malformed":     {`{`, "invalid JSON"},
		"unknown field": {`{"id":"custom","command":"x"}`, "unknown field"},
		"id":            {manifest("Bad_ID", "X", server.URL, ""), "id:"},
		"display name":  {manifest("custom", " ", server.URL, ""), "display_name"},
		"other secret":  {manifest("custom", "X", server.URL, "DATABASE_URL"), "must match"},
		"unset token":   {manifest("custom", "X", server.URL, "ORBITA_PLUGIN_UNSET"), "is not set"},
		"remote":        {manifest("custom", "X", "http://203.0.113.5:80", ""), "not a loopback"},
		"redirect":      {manifest("custom", "X", redirect.URL, ""), "status 307"},
		"no draft":      {manifest("custom", "X", noDraft.URL, ""), "/schema"},
		"too large":     {manifest("custom", "X", tooLarge.URL, ""), "larger than"},
		"stopped":       {manifest("custom", "X", stopped.URL, ""), "plugin request"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "p.json"), []byte(tt.content), 0o600); err != nil {
				t.Fatal(err)
			}
			loader := ExternalPluginLoader{Dir: dir, Getenv: func(string) string { return "" }}
			ids, err := loader.Load(context.Background(), NewRegistry())
			if len(ids) != 0 || err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("got %v, %v, want an error containing %q", ids, err, tt.wantErr)
			}
		})
	}
	if redirected {
		t.Error("a redirect was followed")
	}
	missing := ExternalPluginLoader{Dir: filepath.Join(t.TempDir(), "missing")}
	if ids, err := missing.Load(context.Background(), NewRegistry()); ids != nil || err != nil {
		t.Errorf("missing directory: got %v, %v", ids, err)
	}
}

func TestPluginUnixSocket(t *testing.T) {
	// Not t.TempDir, whose long path can exceed the limit for socket addresses.
	dir, err := os.MkdirTemp("", "orb")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	// On Windows, a path without the drive letter refers to the current drive.
	socket := filepath.Join(dir, "p.sock")
	socket = filepath.ToSlash(strings.TrimPrefix(socket, filepath.VolumeName(socket)))
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Skipf("Unix sockets are not available: %v", err)
	}
	server := httptest.NewUnstartedServer(newFakePlugin())
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	defer server.Close()

	writeManifest(t, dir, "p.json", PluginManifest{"custom", "Custom", "unix://" + socket, ""})
	registry := NewRegistry()
	if _, err := (ExternalPluginLoader{Dir: dir}).Load(context.Background(), registry); err != nil {
		t.Fatal(err)
	}
	d, _ := registry.Get("custom")
	if err := d.ValidateInbound(rawJSON(t, plainConfig(nil))); err != nil {
		t.Error(err)
	}
}
