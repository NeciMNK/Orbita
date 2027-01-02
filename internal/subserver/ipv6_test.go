package subserver

import (
	"encoding/base64"
	"strings"
	"testing"
)

// TestIPv6Host checks an IPv6 literal in every format: bare in address fields, bracketed in links.
func TestIPv6Host(t *testing.T) {
	s := newTestServer(t)
	s.source.catalog.Hosts = []Host{newHost("v6", "V6", "2001:db8::1", false, realityInbound(t, "vless", "tcp"))}
	links, err := base64.StdEncoding.DecodeString(string(s.fetch("uri")))
	if err != nil {
		t.Fatal(err)
	}
	for format, tt := range map[string]struct{ body, want string }{
		"uri":     {string(links), "@[2001:db8::1]:443?"},
		"xray":    {string(s.fetch("xray")), `"address":"2001:db8::1"`},
		"singbox": {string(s.fetch("singbox")), `"server":"2001:db8::1"`},
		"clash":   {string(s.fetch("clash")), `server: "2001:db8::1"`},
	} {
		body := tt.body
		if format == "xray" || format == "singbox" {
			body = strings.ReplaceAll(body, `": "`, `":"`) // independent of the indentation
		}
		if !strings.Contains(body, tt.want) {
			t.Errorf("%s lacks %s:\n%s", format, tt.want, body)
		}
		if format != "uri" && strings.Contains(body, "[2001:") {
			t.Errorf("%s has brackets in an address field", format)
		}
	}
}
