package subserver

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/NeciMNK/orbita/internal/protocol"
)

// streamInbound returns an inbound with the given server parameters, as JSON.
func streamInbound(proto, network, security, params string) protocol.Inbound {
	in := protocol.Inbound{Tag: "in", Protocol: proto, ListenPort: 8080, Network: network, Security: security}
	if params != "" {
		in.TransportParams = json.RawMessage(`{"server":` + params + `}`)
	}
	if security == "tls" {
		in.Settings = json.RawMessage(`{"certificates":[{"certificate_file":"/c.pem","key_file":"/k.pem"}]}`)
	}
	return in
}

// clashProxy returns the block of one proxy in a Clash config, or "" if it is missing.
func clashProxy(config, name string) string {
	_, rest, ok := strings.Cut(config, fmt.Sprintf("  - name: %q\n", "proxy-direct-"+name))
	if !ok {
		return ""
	}
	block, _, _ := strings.Cut(rest, "\n  - name: ")
	block, _, _ = strings.Cut(block, "\nproxy-groups:")
	return block + "\n"
}

// TestTransportsInAllFormats checks the new transports, plain security and VMess.
func TestTransportsInAllFormats(t *testing.T) {
	s := newTestServer(t)
	vmess := streamInbound("vmess", "ws", "none", `{"path":"/w"}`)
	vmess.Settings = json.RawMessage(`{"cipher":"chacha20-poly1305"}`)
	s.source.catalog.Hosts = []Host{
		newHost("1", "grpc", "grpc.example.net", false, streamInbound("vless", "grpc", "tls", `{"service_name":"svc"}`)),
		newHost("2", "upgrade", "up.example.net", false, streamInbound("trojan", "httpupgrade", "tls", `{"path":"/up"}`)),
		newHost("3", "vmess", "203.0.113.7", false, vmess),
		newHost("4", "kcp", "kcp.example.net", false, streamInbound("vless", "kcp", "none", `{"seed":"abc"}`)),
		newHost("5", "trojan", "trojan.example.net", false, streamInbound("trojan", "tcp", "none", "")),
		newHost("6", "h2c", "h2c.example.net", false, streamInbound("vless", "grpc", "none", `{"service_name":"svc"}`)),
	}

	clash := string(s.fetch("clash"))
	for name, want := range map[string][]string{
		"grpc":    {`network: "grpc"`, "tls: true", "grpc-opts:\n      grpc-service-name: \"svc\"\n"},
		"upgrade": {`type: "trojan"`, `network: "ws"`, "path: \"/up\"\n      headers:\n        Host: \"up.example.net\"\n      v2ray-http-upgrade: true\n"},
		"vmess":   {`type: "vmess"`, "alterId: 0", `cipher: "chacha20-poly1305"`, "tls: false", "ws-opts:\n      path: \"/w\"\n"},
	} {
		block := clashProxy(clash, name)
		for _, part := range want {
			if !strings.Contains(block, part) {
				t.Errorf("clash %s: missing %q in\n%s", name, part, block)
			}
		}
	}
	for _, name := range []string{"kcp", "trojan", "h2c"} {
		if strings.Contains(clash, "proxy-direct-"+name) {
			t.Errorf("clash contains the unusable host %s", name)
		}
	}

	singbox := s.fetch("singbox")
	outbounds := decode[object](t, singbox)["outbounds"]
	wantJSON(t, "grpc", byField(t, outbounds, "tag", "proxy-direct-grpc")["transport"], `{"type":"grpc","service_name":"svc"}`)
	wantJSON(t, "upgrade", byField(t, outbounds, "tag", "proxy-direct-upgrade")["transport"],
		`{"type":"httpupgrade","path":"/up","host":"up.example.net"}`)
	wantJSON(t, "vmess", byField(t, outbounds, "tag", "proxy-direct-vmess"), fmt.Sprintf(`{"type":"vmess","tag":"proxy-direct-vmess",
		"server":"203.0.113.7","server_port":443,"uuid":%q,"security":"chacha20-poly1305","transport":{"type":"ws","path":"/w"}}`, testUUID))
	wantJSON(t, "trojan", byField(t, outbounds, "tag", "proxy-direct-trojan"), fmt.Sprintf(`{"type":"trojan","tag":"proxy-direct-trojan",
		"server":"trojan.example.net","server_port":443,"password":%q}`, testUUID))
	if strings.Contains(string(singbox), "kcp") {
		t.Error("sing-box has no mKCP")
	}

	links, err := base64.StdEncoding.DecodeString(string(s.fetch("uri")))
	if err != nil || strings.Count(strings.TrimSpace(string(links)), "\n") != 6 || !strings.Contains(string(links), "seed=abc") {
		t.Errorf("unexpected links: %v\n%s", err, links)
	}
	if xray := string(s.fetch("xray")); !strings.Contains(xray, "kcpSettings") || !strings.Contains(xray, "grpcSettings") {
		t.Error("the Xray config lacks a transport")
	}
}

func TestShadowsocksInAllFormats(t *testing.T) {
	key := base64.StdEncoding.EncodeToString(make([]byte, 16))
	inbound := func(method, password, network string) protocol.Inbound {
		return protocol.Inbound{
			Tag: "ss", Protocol: "shadowsocks-2022", ListenPort: 9000, Network: network, Security: "none",
			Settings: json.RawMessage(fmt.Sprintf(`{"method":%q,"password":%q}`, method, password)),
		}
	}
	s := newTestServer(t)
	s.source.catalog.Hosts = []Host{
		newHost("1", "classic", "a.example.net", false, inbound("aes-256-gcm", "secret", "tcp")),
		newHost("2", "modern", "b.example.net", false, inbound("2022-blake3-aes-128-gcm", key, "")),
		newHost("3", "udponly", "c.example.net", false, inbound("aes-256-gcm", "secret", "udp")),
	}
	clash, singbox := string(s.fetch("clash")), s.fetch("singbox")
	outbounds := decode[object](t, singbox)["outbounds"]
	classic := byField(t, outbounds, "tag", "proxy-direct-classic")
	if classic["type"] != "shadowsocks" || classic["method"] != "aes-256-gcm" || classic["network"] != "tcp" ||
		classic["tls"] != nil || classic["password"] == "secret" {
		t.Errorf("unexpected outbound: %v", classic)
	}
	modern := byField(t, outbounds, "tag", "proxy-direct-modern")
	if password, _ := modern["password"].(string); !strings.HasPrefix(password, key+":") || modern["network"] != nil {
		t.Errorf("unexpected outbound: %v", modern)
	}
	want := fmt.Sprintf("    type: \"ss\"\n    server: \"a.example.net\"\n    port: 443\n    udp: false\n    cipher: \"aes-256-gcm\"\n    password: %q\n", classic["password"])
	if got := clashProxy(clash, "classic"); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if strings.Contains(clash, "udponly") || strings.Contains(string(singbox), "udponly") {
		t.Error("a host with UDP alone cannot pass health checks")
	}
}

func TestRenameLink(t *testing.T) {
	encode := func(name string) string {
		return "vmess://" + base64.StdEncoding.EncodeToString([]byte(`{"id":"x","ps":"`+name+`"}`))
	}
	for link, want := range map[string]string{
		encode("old"):           encode("Auto 1"),
		"vless://x@h:1?a=b#old": "vless://x@h:1?a=b#Auto%201",
		"vmess://x@h:1?a=b#old": "vmess://x@h:1?a=b#Auto%201",
	} {
		if got := renameLink(link, "Auto 1"); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}
