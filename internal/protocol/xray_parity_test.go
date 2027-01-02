package protocol

import (
	"encoding/base64"
	"strings"
	"testing"
)

// plainStream returns an inbound without TLS or Reality.
func plainStream(network string, server object) object {
	cfg := object{"tag": "in-3", "listen_port": 8080, "network": network, "security": "none"}
	if server != nil {
		cfg["transport_params"] = object{"server": server}
	}
	return cfg
}

func withServer(cfg object, server object) object {
	return with(cfg, "transport_params", object{"server": server})
}

// vmessLinkOf decodes the base64 form of a VMess link.
func vmessLinkOf(t *testing.T, uri string) object {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(uri, "vmess://"))
	if err != nil {
		t.Fatalf("%s: %v", uri, err)
	}
	return parseObject(t, raw)
}

var streamDrivers = []ProtocolDriver{NewVLESS(), NewVMess(), NewTrojan()}

func TestMixedProxy(t *testing.T) {
	user := UserCredential{Email: "a", UUID: testUUID}
	d := NewMixedProxy()
	wantEqual(t, "name", d.DisplayName(), "Mixed (HTTP + SOCKS5)")
	cfg := plainConfig(object{"udp": true, "allow_transparent": true})
	server := parseObject(t, mustServer(t, d, cfg, []UserCredential{user}))
	wantEqual(t, "protocol", server["protocol"], "mixed")
	settings := server["settings"].(object)
	wantEqual(t, "options", []any{settings["auth"], settings["udp"], settings["allowTransparent"]}, []any{"password", true, true})

	// Xray has no outbound of this name.
	client := parseObject(t, mustClient(t, d, directHost(t, cfg), user, SubFormatXray).JSON)
	wantEqual(t, "client protocol", client["protocol"], "socks")

	plain := parseObject(t, mustServer(t, d, plainConfig(object{}), []UserCredential{user}))["settings"].(object)
	if _, ok := plain["allowTransparent"]; ok || plain["udp"] != false {
		t.Errorf("unexpected defaults: %v", plain)
	}
}

func TestShadowsocksClassic(t *testing.T) {
	d, user := NewShadowsocks2022(), UserCredential{UUID: testUUID}
	wantEqual(t, "name", d.DisplayName(), "Shadowsocks / SS-2022")
	for _, method := range ssClassicMethods {
		t.Run(method, func(t *testing.T) {
			const master = "any pass:word/é"
			cfg := plainConfig(object{"method": method, "password": master})
			if err := d.ValidateInbound(rawJSON(t, cfg)); err != nil {
				t.Fatal(err)
			}
			raw := mustServer(t, d, cfg, testUsers())
			server := parseObject(t, raw)
			want := master
			if method == ssNone {
				wantEqual(t, "password", dig(t, server, "settings", "password"), master)
				if server["settings"].(object)["clients"] != nil {
					t.Error("none has no multi-user mode")
				}
			} else {
				clients := dig(t, server, "settings", "clients").([]any)
				wantEqual(t, "method", dig(t, clients, 0, "method"), method)
				want = dig(t, clients, 0, "password").(string)
				if len(clients) != 2 || want == dig(t, clients, 1, "password") || strings.Contains(string(raw), master) {
					t.Errorf("users have no password of their own: %s", raw)
				}
			}
			host := directHost(t, cfg)
			client := parseObject(t, mustClient(t, d, host, user, SubFormatXray).JSON)
			wantEqual(t, "server", dig(t, client, "settings", "servers", 0), object{
				"address": "nl.example.net", "port": float64(443), "method": method, "password": want,
			})
			// SIP002: base64url without padding.
			u := mustURL(t, mustClient(t, d, host, user, SubFormatURI).URI)
			info, err := base64.RawURLEncoding.DecodeString(u.User.Username())
			if err != nil {
				t.Fatal(err)
			}
			wantEqual(t, "user info", string(info), method+":"+want)
			wantEqual(t, "listen", parseObject(t, mustServer(t, d, cfg, nil))["listen"], "127.0.0.1")
		})
	}
	for _, password := range []string{"", "a\nb"} {
		if d.ValidateInbound(rawJSON(t, plainConfig(object{"method": "aes-256-gcm", "password": password}))) == nil {
			t.Errorf("password %q was accepted", password)
		}
	}
	imported := UserCredential{Email: "a", Password: "hunter2"}
	server := parseObject(t, mustServer(t, d, plainConfig(object{"method": "aes-128-gcm", "password": "x"}), []UserCredential{imported}))
	wantEqual(t, "imported password", dig(t, server, "settings", "clients", 0, "password"), "hunter2")
}

func TestVMessCipher(t *testing.T) {
	d, user := NewVMess(), UserCredential{UUID: testUUID}
	for _, cipher := range vmessCiphers {
		for _, key := range []string{"cipher", "security"} {
			cfg := tlsConfig("ws")
			cfg["settings"].(object)[key] = cipher
			host := directHost(t, cfg)
			wantEqual(t, "scy", vmessLinkOf(t, mustClient(t, d, host, user, SubFormatURI).URI)["scy"], cipher)
			client := parseObject(t, mustClient(t, d, host, user, SubFormatXray).JSON)
			wantEqual(t, "security", dig(t, client, "settings", "vnext", 0, "users", 0, "security"), cipher)
		}
		reality := with(realityConfig(t, "tcp"), "settings", object{"cipher": cipher})
		u := mustURL(t, mustClient(t, d, directHost(t, reality), user, SubFormatURI).URI)
		wantEqual(t, "encryption", u.Query().Get("encryption"), cipher)
	}
	for name, settings := range map[string]object{
		"unknown": {"cipher": "rc4"}, "conflict": {"cipher": "zero", "security": "none"},
	} {
		if d.ValidateInbound(rawJSON(t, with(realityConfig(t, "tcp"), "settings", settings))) == nil {
			t.Errorf("%s: cipher was accepted", name)
		}
	}
	if NewVLESS().ValidateInbound(rawJSON(t, with(realityConfig(t, "tcp"), "settings", object{"cipher": "auto"}))) == nil {
		t.Error("vless accepted a VMess cipher")
	}
	schema := parseObject(t, d.SettingsJSONSchema())
	wantEqual(t, "schema", len(dig(t, schema, "properties", "settings", "properties", "cipher", "enum").([]any)), len(vmessCiphers))
}

func TestSecurityNone(t *testing.T) {
	user := UserCredential{Email: "a", UUID: testUUID}
	for _, d := range streamDrivers {
		for network, server := range map[string]object{
			"tcp": nil, "ws": {"path": "/p"}, "xhttp": {"path": "/p"}, "httpupgrade": {"path": "/p"},
			"grpc": {"service_name": "svc"}, "kcp": nil,
		} {
			t.Run(d.ID()+"/"+network, func(t *testing.T) {
				cfg := plainStream(network, server)
				stream := dig(t, parseObject(t, mustServer(t, d, cfg, []UserCredential{user})), "streamSettings").(object)
				wantEqual(t, "server security", stream["security"], "none")
				host := directHost(t, cfg)
				client := dig(t, parseObject(t, mustClient(t, d, host, user, SubFormatXray).JSON), "streamSettings").(object)
				wantEqual(t, "client security", client["security"], "none")
				for _, s := range []object{stream, client} {
					if s["tlsSettings"] != nil || s["realitySettings"] != nil {
						t.Errorf("unexpected TLS settings: %v", s)
					}
				}
				uri := mustClient(t, d, host, user, SubFormatURI).URI
				if d.ID() == vmessID && network != networkXHTTP {
					link := vmessLinkOf(t, uri)
					wantEqual(t, "link", []any{link["tls"], link["sni"], link["alpn"], link["fp"]}, []any{"", "", "", ""})
				} else {
					q := mustURL(t, uri).Query()
					wantEqual(t, "security", q.Get("security"), "none")
					if q.Has("sni") || q.Has("fp") || q.Has("alpn") {
						t.Errorf("TLS parameters in %s", uri)
					}
				}
				// Without a certificate, an IP address is good enough.
				host.Domain = "203.0.113.5"
				mustClient(t, d, host, user, SubFormatURI)
			})
		}
		for key, value := range map[string]any{"sni_pool": []string{"a.example.com"}, "reality_target": "a.example.com:443", "reality_short_ids": []string{"ab"}} {
			if err := d.ValidateInbound(rawJSON(t, with(plainStream("tcp", nil), key, value))); err == nil || !strings.Contains(err.Error(), "security none") {
				t.Errorf("%s/%s: got %v", d.ID(), key, err)
			}
		}
	}
}

func TestGRPC(t *testing.T) {
	user := UserCredential{Email: "a", UUID: testUUID}
	params := object{"service_name": "svc-1", "multi_mode": true, "authority": "cdn.example.com"}
	for _, d := range streamDrivers {
		for name, cfg := range map[string]object{"tls": tlsConfig("grpc"), "reality": realityConfig(t, "grpc")} {
			t.Run(d.ID()+"/"+name, func(t *testing.T) {
				cfg := withServer(cfg, params)
				stream := dig(t, parseObject(t, mustServer(t, d, cfg, []UserCredential{user})), "streamSettings").(object)
				wantEqual(t, "server", stream["grpcSettings"], object{"serviceName": "svc-1", "multiMode": true})
				host := directHost(t, cfg)
				client := dig(t, parseObject(t, mustClient(t, d, host, user, SubFormatXray).JSON), "streamSettings").(object)
				wantEqual(t, "client", client["grpcSettings"], object{"serviceName": "svc-1", "multiMode": true, "authority": "cdn.example.com"})
				uri := mustClient(t, d, host, user, SubFormatURI).URI
				if d.ID() == vmessID && name == "tls" {
					link := vmessLinkOf(t, uri)
					wantEqual(t, "link", []any{link["net"], link["path"], link["type"], link["host"], link["alpn"]},
						[]any{"grpc", "svc-1", "multi", "cdn.example.com", "h2"})
					return
				}
				q := mustURL(t, uri).Query()
				wantEqual(t, "query", []string{q.Get("type"), q.Get("serviceName"), q.Get("mode"), q.Get("authority"), q.Get("path")},
					[]string{"grpc", "svc-1", "multi", "cdn.example.com", ""})
			})
		}
	}
	uri := mustClient(t, NewVLESS(), directHost(t, withServer(tlsConfig("grpc"), object{"service_name": "s"})), user, SubFormatURI).URI
	if q := mustURL(t, uri).Query(); q.Get("mode") != "gun" || q.Has("authority") {
		t.Errorf("unexpected defaults in %s", uri)
	}
}

func TestHTTPUpgrade(t *testing.T) {
	user := UserCredential{Email: "a", UUID: testUUID}
	for _, d := range streamDrivers {
		t.Run(d.ID(), func(t *testing.T) {
			cfg := withServer(tlsConfig("httpupgrade"), object{"path": "/up", "host": "cdn.example.com"})
			stream := dig(t, parseObject(t, mustServer(t, d, cfg, []UserCredential{user})), "streamSettings").(object)
			want := object{"path": "/up", "host": "cdn.example.com"}
			wantEqual(t, "server", stream["httpupgradeSettings"], want)
			wantEqual(t, "alpn", dig(t, stream, "tlsSettings", "alpn"), []any{"http/1.1"})
			host := directHost(t, cfg)
			client := parseObject(t, mustClient(t, d, host, user, SubFormatXray).JSON)
			wantEqual(t, "client", dig(t, client, "streamSettings", "httpupgradeSettings"), want)
			uri := mustClient(t, d, host, user, SubFormatURI).URI
			if d.ID() == vmessID {
				link := vmessLinkOf(t, uri)
				wantEqual(t, "link", []any{link["net"], link["path"], link["host"]}, []any{"httpupgrade", "/up", "cdn.example.com"})
				return
			}
			q := mustURL(t, uri).Query()
			wantEqual(t, "query", []string{q.Get("type"), q.Get("path"), q.Get("host")}, []string{"httpupgrade", "/up", "cdn.example.com"})
		})
	}
	// The path defaults to "/", and clients fall back to the address as Host.
	client := parseObject(t, mustClient(t, NewVLESS(), directHost(t, tlsConfig("httpupgrade")), user, SubFormatXray).JSON)
	wantEqual(t, "defaults", dig(t, client, "streamSettings", "httpupgradeSettings"), object{"path": "/", "host": "nl.example.net"})
}

func TestKCP(t *testing.T) {
	user := UserCredential{Email: "a", UUID: testUUID}
	defaults := object{"mtu": 1350.0, "tti": 50.0, "uplinkCapacity": 5.0, "downlinkCapacity": 20.0, "congestion": false}
	full := object{"mtu": 1200, "tti": 20, "uplink_capacity": 0, "downlink_capacity": 100, "congestion": true,
		"header_type": "wechat-video", "seed": "s3cret &"}
	fullWant := object{"mtu": 1200.0, "tti": 20.0, "uplinkCapacity": 0.0, "downlinkCapacity": 100.0, "congestion": true,
		"header": object{"type": "wechat-video"}, "seed": "s3cret &"}
	for _, d := range streamDrivers {
		t.Run(d.ID(), func(t *testing.T) {
			// Recent Xray versions refuse "header" and "seed", so the defaults must not contain them.
			for _, tt := range []struct{ params, want object }{{object{}, defaults}, {object{"header_type": "none"}, defaults}, {full, fullWant}} {
				cfg := plainStream("kcp", tt.params)
				server := parseObject(t, mustServer(t, d, cfg, []UserCredential{user}))
				wantEqual(t, "server", dig(t, server, "streamSettings", "kcpSettings"), tt.want)
				client := parseObject(t, mustClient(t, d, directHost(t, cfg), user, SubFormatXray).JSON)
				wantEqual(t, "client", dig(t, client, "streamSettings", "kcpSettings"), tt.want)
			}
			host := directHost(t, plainStream("kcp", full))
			uri := mustClient(t, d, host, user, SubFormatURI).URI
			if d.ID() == vmessID {
				link := vmessLinkOf(t, uri)
				wantEqual(t, "link", []any{link["net"], link["type"], link["path"]}, []any{"kcp", "wechat-video", "s3cret &"})
			} else {
				q := mustURL(t, uri).Query()
				wantEqual(t, "query", []string{q.Get("type"), q.Get("headerType"), q.Get("seed")}, []string{"kcp", "wechat-video", "s3cret &"})
			}
			host.IsWhitelistRelay = true // forwards TCP only
			if _, err := d.RenderClient(host, user, SubFormatURI); err == nil {
				t.Error("a relay was accepted for a UDP transport")
			}
		})
	}
}

func TestNewTransportsReject(t *testing.T) {
	grpc := object{"service_name": "s"}
	tests := []struct {
		name    string
		cfg     object
		wantErr string
	}{
		{"grpc without name", plainStream("grpc", nil), "service_name"},
		{"grpc name with slash", plainStream("grpc", object{"service_name": "a/b"}), "service_name"},
		{"grpc authority", plainStream("grpc", object{"service_name": "s", "authority": "a b"}), "authority"},
		{"grpc path", plainStream("grpc", object{"service_name": "s", "path": "/x"}), "grpc only supports"},
		{"grpc vision", with(withServer(realityConfig(t, "grpc"), grpc), "flow", flowVision), "requires network"},
		{"httpupgrade reality", realityConfig(t, "httpupgrade"), "reality is not supported on httpupgrade"},
		{"httpupgrade path", plainStream("httpupgrade", object{"path": "x"}), "path"},
		{"httpupgrade host", plainStream("httpupgrade", object{"host": "*"}), "host"},
		{"httpupgrade seed", plainStream("httpupgrade", object{"seed": "x"}), "httpupgrade only supports"},
		{"httpupgrade pool", with(tlsConfig("httpupgrade"), "sni_pool", []string{"a.example.com"}), "sni_pool"},
		{"kcp reality", realityConfig(t, "kcp"), "reality is not supported on kcp"},
		{"kcp mtu", plainStream("kcp", object{"mtu": 100}), "mtu"},
		{"kcp tti", plainStream("kcp", object{"tti": 0}), "tti"},
		{"kcp capacity", plainStream("kcp", object{"uplink_capacity": -1}), "uplink_capacity"},
		{"kcp header", plainStream("kcp", object{"header_type": "http"}), "header_type"},
		{"kcp path", plainStream("kcp", object{"path": "/x"}), "kcp does not support"},
		{"ws service name", plainStream("ws", grpc), "ws only supports"},
		{"xhttp service name", plainStream("xhttp", grpc), "not supported on xhttp"},
		{"xhttp mtu", plainStream("xhttp", object{"mtu": 1350}), "not supported on xhttp"},
		{"tcp congestion", plainStream("tcp", object{"congestion": true}), "tcp takes no"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := NewVLESS().ValidateInbound(rawJSON(t, tt.cfg)); err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("got %v, want an error containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestFullSniffing(t *testing.T) {
	sniffing := object{
		"enabled": true, "dest_override": []string{"http", "tls", "quic", "fakedns", "fakedns+others"},
		"metadata_only": true, "route_only": true, "domains_excluded": []string{"courier.push.apple.com", `regexp:\.lan$`},
	}
	for _, d := range streamDrivers {
		server := parseObject(t, mustServer(t, d, with(plainStream("tcp", nil), "sniffing", sniffing), nil))
		wantEqual(t, d.ID(), server["sniffing"], object{
			"enabled": true, "destOverride": []any{"http", "tls", "quic", "fakedns", "fakedns+others"},
			"metadataOnly": true, "routeOnly": true, "domainsExcluded": []any{"courier.push.apple.com", `regexp:\.lan$`},
		})
	}
	// An old document renders as before.
	old := object{"enabled": true, "dest_override": []string{"http"}}
	server := parseObject(t, mustServer(t, NewVLESS(), with(plainStream("tcp", nil), "sniffing", old), nil))
	wantEqual(t, "old", server["sniffing"], object{"enabled": true, "destOverride": []any{"http"}})

	sniffing["enabled"] = false
	if server := parseObject(t, mustServer(t, NewVLESS(), with(plainStream("tcp", nil), "sniffing", sniffing), nil)); server["sniffing"] != nil {
		t.Errorf("disabled sniffing was rendered: %v", server["sniffing"])
	}
	for _, domain := range []string{"", "a b", "regexp:", "regexp:("} {
		cfg := with(plainStream("tcp", nil), "sniffing", object{"enabled": true, "domains_excluded": []string{domain}})
		if NewVLESS().ValidateInbound(rawJSON(t, cfg)) == nil {
			t.Errorf("excluded domain %q was accepted", domain)
		}
	}
}
