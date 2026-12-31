package protocol

import (
	"strings"
	"testing"
)

func TestSniffingAndSpiderX(t *testing.T) {
	cfg := with(with(realityConfig(t, "tcp"), "sniffing", object{"enabled": true, "dest_override": []any{"http", "tls"}}),
		"reality_spider_x", "/abc")
	if err := NewVLESS().ValidateInbound(rawJSON(t, cfg)); err != nil {
		t.Fatal(err)
	}
	in := toInbound(t, cfg)
	server, err := NewVLESS().RenderServerConfig(in, nil)
	if err != nil {
		t.Fatal(err)
	}
	doc := parseObject(t, server)
	wantEqual(t, "sniffing", dig(t, doc, "sniffing", "destOverride"), []any{"http", "tls"})
	if strings.Contains(string(server), "/abc") {
		t.Error("the server config contains a setting for clients")
	}

	host := Host{Name: "h", Domain: "h.example.com", Port: 443, Inbound: in}
	user := UserCredential{UUID: "00000000-0000-4000-8000-000000000000"}
	uri, err := NewVLESS().RenderClient(host, user, SubFormatURI)
	if err != nil || !strings.Contains(uri.URI, "spx=%2Fabc") {
		t.Errorf("unexpected link: %+v, %v", uri, err)
	}
	client, err := NewVLESS().RenderClient(host, user, SubFormatXray)
	if err != nil {
		t.Fatal(err)
	}
	wantEqual(t, "spiderX", dig(t, parseObject(t, client.JSON), "streamSettings", "realitySettings", "spiderX"), "/abc")

	for key, value := range map[string]any{"sniffing": object{"enabled": true, "dest_override": []any{"dns"}}, "reality_spider_x": "abc"} {
		if NewVLESS().ValidateInbound(rawJSON(t, with(realityConfig(t, "tcp"), key, value))) == nil {
			t.Errorf("%s: %v was accepted", key, value)
		}
	}
	off, err := NewVLESS().RenderServerConfig(toInbound(t, with(realityConfig(t, "tcp"), "sniffing", object{"enabled": false})), nil)
	if err != nil || strings.Contains(string(off), "sniffing") {
		t.Errorf("disabled sniffing was rendered: %s, %v", off, err)
	}
}
