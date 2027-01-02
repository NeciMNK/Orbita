package edgeproxy

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/NeciMNK/orbita/internal/protocol"
)

// nginxDump makes TestRenderMixed write its files there, to check them with a real "nginx -t".
var nginxDump = flag.String("nginx-dump", "", "directory for rendered example files")

const certs = `{"certificates":[{"certificate_file":"/etc/ssl/a.pem","key_file":"/etc/ssl/a.key"}]}`

func reality(tag string, port, xver int, names ...string) protocol.Inbound {
	return protocol.Inbound{Tag: tag, Protocol: "vless", ListenPort: port, Network: "tcp", Security: "reality", RealityXver: xver, SNIPool: names}
}

func httpInbound(tag, network string, port int, path string) protocol.Inbound {
	return protocol.Inbound{
		Tag: tag, Protocol: "vless", ListenPort: port, Network: network, Security: "tls", Settings: json.RawMessage(certs),
		TransportParams: json.RawMessage(fmt.Sprintf(`{"server":{"path":%q}}`, path)),
	}
}

func host(id, domain string, in protocol.Inbound) protocol.Host {
	return protocol.Host{ID: id, Name: id, Domain: domain, Port: in.ListenPort, Inbound: in}
}

func mixedInput() Input {
	s := DefaultSettings()
	s.PanelDomain, s.SubDomain, s.DecoyDomain = "panel.example.com", "sub.example.com", "www.example.com"
	s.Port80Paths = []string{"/plain"}
	return Input{
		Settings: s, Panel: "127.0.0.1:8080", Subscription: "127.0.0.1:8081",
		Hosts: []protocol.Host{
			host("r1", "nl.example.net", reality("r1", 443, 0, "a.example.org", "b.example.org")),
			host("r2", "nl.example.net", reality("r2", 443, 1, "c.example.org")),
			host("ws", "ws.example.net", httpInbound("ws", "ws", 21000, "/secret?ed=2048")),
			host("xh", "ws.example.net", httpInbound("xh", "xhttp", 21001, "/stream")),
			host("plain", "ws.example.net", httpInbound("plain", "ws", 21002, "/plain")),
			host("udp", "nl.example.net", protocol.Inbound{Tag: "udp", Protocol: "hysteria2", ListenPort: 443, Network: "udp", Security: "tls"}),
		},
	}
}

func wantParts(t *testing.T, name, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Errorf("%s lacks %q:\n%s", name, part, text)
		}
	}
}

func TestRenderMixed(t *testing.T) {
	plan := Build(mixedInput())
	if len(plan.Problems) != 0 {
		t.Fatalf("unexpected problems: %v", plan.Problems)
	}
	files, err := Render(plan.Config)
	if err != nil {
		t.Fatal(err)
	}
	r1, r2 := plan.Bindings["r1"], plan.Bindings["r2"]
	for tag, b := range map[string]Binding{"r1": r1, "r2": r2} {
		if b.Port < firstInternalPort || b.Port >= firstInternalPort+internalPorts || b.PlainHTTP {
			t.Errorf("%s: port 443 was not replaced by an internal one: %+v", tag, b)
		}
	}
	if r1.Port == r2.Port || r1.AcceptProxyProtocol || !r2.AcceptProxyProtocol {
		t.Errorf("unexpected bindings: %+v", plan.Bindings)
	}
	if b := plan.Bindings["ws"]; b != (Binding{Port: 21000, PlainHTTP: true}) {
		t.Errorf("a usable port was not kept: %+v", b)
	}
	if _, ok := plan.Bindings["udp"]; ok {
		t.Error("a UDP inbound was moved behind Nginx")
	}

	wantParts(t, "stream", files.Stream,
		"listen 0.0.0.0:443;", "ssl_preread on;", "proxy_protocol on;", "default 127.0.0.1:4443;",
		"a.example.org 127.0.0.1:30000;", "b.example.org 127.0.0.1:30000;", // one bridge per upstream
		"listen 127.0.0.1:30000 proxy_protocol;", "proxy_pass "+r1.Address()+";",
		"c.example.org "+r2.Address()+";", "ws.example.net 127.0.0.1:4443;", "panel.example.com 127.0.0.1:4443;")
	if strings.Count(files.Stream, "listen 127.0.0.1:") != 1 {
		t.Errorf("an inbound that expects the PROXY header got a bridge:\n%s", files.Stream)
	}
	wantParts(t, "http", files.HTTP,
		"listen 0.0.0.0:80 default_server;", "return 301 https://$host$request_uri;",
		"listen 127.0.0.1:4443 ssl http2 proxy_protocol default_server;", "real_ip_header proxy_protocol;", "set_real_ip_from 127.0.0.1;",
		"ssl_protocols TLSv1.2 TLSv1.3;", "ssl_certificate /etc/ssl/a.pem;", "ssl_certificate "+DefaultCertFile+";",
		"location = /secret {", `if ($http_upgrade !~* "^websocket$") {`, "proxy_pass http://127.0.0.1:21000;",
		"location ^~ /stream {", "proxy_request_buffering off;", "client_max_body_size 0;",
		"location ^~ /sub/ {", "location ^~ /api/ {", "proxy_pass http://127.0.0.1:8081;", "proxy_pass http://127.0.0.1:8080;",
		"This site is under construction", "access_log off;")
	if strings.Contains(strings.ToLower(strings.TrimPrefix(files.HTTP, fileHeader)), "server_name orbita") {
		t.Error("the configuration reveals the product")
	}
	// Only the explicitly listed path may be reachable without TLS.
	port80 := ""
	for _, server := range strings.Split(files.HTTP, "\nserver {\n") {
		if strings.Contains(server, "listen 0.0.0.0:80") {
			port80 += server
		}
	}
	if !strings.Contains(port80, "location = /plain {") || strings.Contains(port80, "/secret") || strings.Contains(port80, "/sub/") {
		t.Errorf("unexpected port 80 servers:\n%s", port80)
	}

	// The order of the hosts must not matter, or nodes would be reconfigured for nothing.
	in := mixedInput()
	slices.Reverse(in.Hosts)
	if again, err := Render(Build(in).Config); err != nil || again != files {
		t.Errorf("another order gives another result (%v)", err)
	}
	if *nginxDump != "" {
		for name, text := range map[string]string{"stream.conf": files.Stream, "http.conf": files.HTTP} {
			if err := os.WriteFile(filepath.Join(*nginxDump, name), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// TestIPv6Listeners checks that dual stack is opt-in and adds nothing but the public listeners.
func TestIPv6Listeners(t *testing.T) {
	in := mixedInput()
	plain, err := Render(Build(in).Config)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plain.Stream+plain.HTTP, "[::]") {
		t.Error("IPv6 is on by default")
	}
	in.Settings.EnableIPv6 = true
	dual, err := Render(Build(in).Config)
	if err != nil {
		t.Fatal(err)
	}
	wantParts(t, "stream", dual.Stream, "    listen 0.0.0.0:443;\n    listen [::]:443;\n")
	wantParts(t, "http", dual.HTTP, "    listen 0.0.0.0:80 default_server;\n    listen [::]:80 default_server;\n",
		"    listen 0.0.0.0:80;\n    listen [::]:80;\n    server_name ws.example.net;\n")
	without := strings.NewReplacer("    listen [::]:443;\n", "", "    listen [::]:80 default_server;\n", "", "    listen [::]:80;\n", "")
	if without.Replace(dual.Stream) != plain.Stream || without.Replace(dual.HTTP) != plain.HTTP {
		t.Error("IPv6 changes more than the public listeners")
	}
}

func validConfig() Config {
	return Config{
		CertFile: DefaultCertFile, KeyFile: DefaultKeyFile,
		Passthrough: []Passthrough{{SNI: "a.example.org", Upstream: "127.0.0.1:20001"}},
		HTTP:        []HTTPRoute{{Domain: "ws.example.net", Path: "/ws", Kind: KindWebSocket, Upstream: "[::1]:20002"}},
	}
}

func TestRenderRejects(t *testing.T) {
	if _, err := Render(validConfig()); err != nil {
		t.Fatal(err)
	}
	tests := map[string]func(c *Config){
		"SNI with two upstreams": func(c *Config) {
			c.Passthrough = append(c.Passthrough, Passthrough{SNI: "a.example.org", Upstream: "127.0.0.1:20009"})
		},
		"SNI that is also a domain": func(c *Config) { c.HTTP[0].Domain = "a.example.org" },
		"SNI that is the decoy":     func(c *Config) { c.DecoyDomain = "a.example.org" },
		"duplicate path":            func(c *Config) { c.HTTP = append(c.HTTP, c.HTTP[0]) },
		"path differing in the slash": func(c *Config) {
			c.HTTP = append(c.HTTP, HTTPRoute{Domain: "ws.example.net", Path: "/ws/", Kind: KindXHTTP, Upstream: "127.0.0.1:20003"})
		},
		"loop to Nginx":            func(c *Config) { c.HTTP[0].Upstream = "127.0.0.1:4443" },
		"panel on port 80":         func(c *Config) { c.HTTP[0].Kind, c.HTTP[0].Path, c.HTTP[0].Port80 = KindPanel, "/", true },
		"subscription elsewhere":   func(c *Config) { c.HTTP[0].Kind = KindSubscription },
		"unknown kind":             func(c *Config) { c.HTTP[0].Kind = "x" },
		"HTTPS port out of range":  func(c *Config) { c.HTTPSPort = 443 },
		"relative certificate":     func(c *Config) { c.CertFile = "cert.pem" },
		"certificate with parents": func(c *Config) { c.CertFile = "/etc/../x" },
		"huge decoy":               func(c *Config) { c.DecoyHTML = strings.Repeat("x", maxDecoyLength) },
		"decoy with NUL":           func(c *Config) { c.DecoyHTML = "a\x00b" },
	}
	for _, upstream := range []string{"10.0.0.1:80", "0.0.0.0:80", "127.0.0.2:80", "localhost:80", "example.com:443", "127.0.0.1", "127.0.0.1:0", "unix:/x", "[::ffff:127.0.0.1]:80", ""} {
		tests["passthrough upstream "+upstream] = func(c *Config) { c.Passthrough[0].Upstream = upstream }
		tests["HTTP upstream "+upstream] = func(c *Config) { c.HTTP[0].Upstream = upstream }
	}
	for _, payload := range []string{";", "{", "}", "\n", "\r", " ", "$host", `"`, "'", `\`, "#", "%0a"} {
		name := fmt.Sprintf("%q in ", payload)
		tests[name+"SNI"] = func(c *Config) { c.Passthrough[0].SNI = "a" + payload + ".example.org" }
		tests[name+"domain"] = func(c *Config) { c.HTTP[0].Domain = "ws.example.net" + payload }
		tests[name+"path"] = func(c *Config) { c.HTTP[0].Path = "/ws" + payload }
		tests[name+"upstream"] = func(c *Config) { c.HTTP[0].Upstream = "127.0.0.1:1234" + payload }
		tests[name+"decoy domain"] = func(c *Config) { c.DecoyDomain = "x.example.org" + payload }
		tests[name+"certificate"] = func(c *Config) { c.CertFile = "/etc/a" + payload }
		tests[name+"route key"] = func(c *Config) { c.HTTP[0].CertFile, c.HTTP[0].KeyFile = "/etc/a", "/etc/b"+payload }
	}
	for name, change := range tests {
		c := validConfig()
		change(&c)
		if files, err := Render(c); !errors.Is(err, ErrInvalid) || files != (Files{}) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestDecoyPageCannotBreakOut(t *testing.T) {
	c := validConfig()
	c.DecoyHTML = "<p style=\"a:b;\">\\\";}\r\nevil $host</p>"
	files, err := Render(c)
	if err != nil {
		t.Fatal(err)
	}
	wantParts(t, "http", files.HTTP, `return 200 "<p style=\"a:b;\">\\\";} evil &#36;host</p>";`)
}

func TestBuildReportsConflicts(t *testing.T) {
	in := mixedInput()
	good := len(in.Hosts)
	relay := in.Hosts[0]
	relay.ID, relay.Domain = "relay", "relay.example.net" // shares the inbound, which is no conflict
	noName := httpInbound("ip", "ws", 21005, "/ip")
	in.Hosts = append(in.Hosts, relay,
		host("sni", "x.example.net", reality("sni", 21003, 0, "new.example.org", "a.example.org")),
		host("path", "ws.example.net", httpInbound("path", "ws", 21004, "/secret")),
		host("panel", "x.example.net", reality("panel", 21006, 0, "panel.example.com")),
		host("tag", "x.example.net", reality("r1", 21007, 0, "tag.example.org")),
		host("ip", "192.0.2.1", noName),
		host("inject", "y.example.net", httpInbound("inject", "ws", 21008, "/a;b")),
		host("proxy", "x.example.net", protocol.Inbound{Tag: "proxy", Protocol: "http", ListenPort: 443, Network: "tcp"}),
		host("decoy", "x.example.net", reality("decoy", 21009, 0, "www.example.com")),
	)
	plan := Build(in)
	var failed []string
	for _, p := range plan.Problems {
		failed = append(failed, p.HostID)
	}
	if want := []string{"sni", "path", "panel", "tag", "ip", "inject", "proxy", ""}; !slices.Equal(failed, want) {
		t.Errorf("got problems %v, want %v", plan.Problems, want)
	}
	if plan.ProblemFor("sni") == "" || plan.ProblemFor("relay") != "" {
		t.Errorf("unexpected problems: %v", plan.Problems)
	}
	files, err := Render(plan.Config)
	if err != nil {
		t.Fatalf("the remaining %d hosts cannot be rendered: %v", good, err)
	}
	if strings.Contains(files.Stream, "new.example.org") {
		t.Error("a refused host was added in part")
	}
}

func TestPublicEndpoint(t *testing.T) {
	s := DefaultSettings()
	s.Port80Paths = []string{"/plain"}
	trojan := httpInbound("t", "ws", 1, "/plain")
	trojan.Protocol = "trojan"
	for name, tt := range map[string]struct {
		in    protocol.Inbound
		port  int
		plain bool
	}{
		"reality":           {reality("r", 20001, 0, "a.example.org"), 443, false},
		"ws":                {httpInbound("w", "ws", 20002, "/x"), 443, false},
		"ws on 80":          {httpInbound("w", "ws", 20002, "/plain"), 80, true},
		"trojan needs TLS":  {trojan, 443, false},
		"wireguard is UDP":  {protocol.Inbound{Protocol: "wireguard", ListenPort: 51820}, 0, false},
		"kcp":               {protocol.Inbound{Protocol: "vless", Network: "kcp", Security: "none", ListenPort: 9000}, 0, false},
		"plain shadowsocks": {protocol.Inbound{Protocol: "shadowsocks-2022", ListenPort: 9000}, 0, false},
	} {
		if port, plain, ok := s.PublicEndpoint(tt.in); port != tt.port || plain != tt.plain || ok != (tt.port != 0) {
			t.Errorf("%s: got %d %v %v", name, port, plain, ok)
		}
	}
}

func TestSettings(t *testing.T) {
	s := DefaultSettings()
	if !s.EnabledFor("new") {
		t.Error("new nodes are not enabled by default")
	}
	s.NodeOverrides = map[string]bool{"off": false}
	if s.EnabledFor("off") || !s.EnabledFor("other") {
		t.Error("the override does not switch off one node only")
	}
	s.Enabled, s.NodeOverrides = false, map[string]bool{"on": true}
	if !s.EnabledFor("on") || s.EnabledFor("other") {
		t.Error("the override does not switch on one node only")
	}
	for name, change := range map[string]func(s *Settings){
		"injection in a domain": func(s *Settings) { s.PanelDomain = "a.example.com;" },
		"same domains":          func(s *Settings) { s.PanelDomain, s.SubDomain = "a.example.com", "A.example.com" },
		"path":                  func(s *Settings) { s.Port80Paths = []string{"/a b"} },
		"root path":             func(s *Settings) { s.Port80Paths = []string{"/"} },
		"key without cert":      func(s *Settings) { s.CertFile, s.KeyFile = "", "/k" },
		"decoy":                 func(s *Settings) { s.DecoyHTML = "\x01" },
	} {
		s := DefaultSettings()
		change(&s)
		if _, err := s.Normalize(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

// fakeNginx records its calls and fails those with the given last argument.
type fakeNginx struct {
	calls  []string
	fail   string
	onTest func()
}

func (f *fakeNginx) Run(_ context.Context, _ string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, strings.Join(args, " "))
	last := args[len(args)-1]
	if last == "-t" && f.onTest != nil {
		f.onTest()
	}
	if last == f.fail {
		return []byte("unexpected thing in line 3"), errors.New("exit status 1")
	}
	return nil, nil
}

func TestApplier(t *testing.T) {
	dir := t.TempDir()
	stream, httpConf := filepath.Join(dir, "stream.conf"), filepath.Join(dir, "http.conf")
	nginx := &fakeNginx{}
	a, err := NewApplier(ApplierOptions{
		Binary: "nginx", StreamPath: stream, HTTPPath: httpConf, Runner: nginx, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	onDisk := func() Files {
		s, err1 := os.ReadFile(stream)
		h, err2 := os.ReadFile(httpConf)
		if errors.Join(err1, err2) != nil {
			return Files{}
		}
		return Files{Stream: string(s), HTTP: string(h)}
	}
	step := func(name string, files Files, switchover func() error, wantCalls string, wantDisk Files) error {
		t.Helper()
		nginx.calls = nil
		err := a.Apply(context.Background(), files, switchover)
		if got := strings.Join(nginx.calls, ","); got != wantCalls {
			t.Errorf("%s: got calls %q, want %q", name, got, wantCalls)
		}
		if got := onDisk(); got != wantDisk {
			t.Errorf("%s: got files %+v, want %+v", name, got, wantDisk)
		}
		return err
	}

	bad, one, two := Files{"bad", "bad"}, Files{"s1", "h1"}, Files{"s2", "h2"}
	nginx.fail = "-t"
	nginx.onTest = func() {
		if onDisk() != bad {
			t.Error("the test ran before the files were written")
		}
	}
	untouched := func() error { t.Error("the switchover ran after a failed test"); return nil }
	if err := step("first install fails", bad, untouched, "-t", Files{}); !errors.Is(err, ErrRejected) || !strings.Contains(err.Error(), "line 3") {
		t.Errorf("got %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("a refused first configuration left files behind: %v", entries)
	}

	nginx.fail, nginx.onTest = "", nil
	switched := func() error {
		if strings.Join(nginx.calls, ",") != "-t" {
			t.Errorf("the switchover ran after %v", nginx.calls)
		}
		return nil
	}
	if err := step("install", one, switched, "-t,-s reload", one); err != nil {
		t.Fatal(err)
	}
	if err := step("same again", one, nil, "", one); err != nil {
		t.Error(err)
	}
	nginx.fail = "-t"
	if err := step("bad update", bad, untouched, "-t", one); !errors.Is(err, ErrRejected) {
		t.Errorf("got %v", err)
	}
	nginx.fail = "reload"
	if err := step("reload fails", two, nil, "-t,-s reload", one); err == nil || errors.Is(err, ErrRejected) {
		t.Errorf("got %v", err)
	}
	nginx.fail = ""
	broken := errors.New("xray")
	if err := step("switchover fails", two, func() error { return broken }, "-t", one); !errors.Is(err, broken) {
		t.Errorf("got %v", err)
	}
	if err := os.WriteFile(stream, []byte("edited"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := step("repair", one, nil, "-t,-s reload", one); err != nil {
		t.Error(err)
	}
}
