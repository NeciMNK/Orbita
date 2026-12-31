package netproxy

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func newManager(t *testing.T, cfg Config) *Manager {
	t.Helper()
	m, err := NewManager(cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// fetch returns the response body of a GET request.
func fetch(t *testing.T, m *Manager, url string) string {
	t.Helper()
	resp, err := m.Client(5 * time.Second).Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func newServer(t *testing.T, answer string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(server.Close)
	return server
}

// fakeSOCKS is a SOCKS5 server that connects every request to target.
type fakeSOCKS struct {
	addr, target       string
	username, password string // require authentication if set
	reply              byte   // sent instead of success if not 0

	mu           sync.Mutex
	destinations []string // "type host:port" of each CONNECT request
}

func newFakeSOCKS(t *testing.T, target string) *fakeSOCKS {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	s := &fakeSOCKS{addr: listener.Addr().String(), target: target}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
				_ = s.serve(conn)
			}()
		}
	}()
	return s
}

func (s *fakeSOCKS) serve(conn net.Conn) error {
	in := bufio.NewReader(conn)
	read := func(n int) []byte {
		b := make([]byte, n)
		if _, err := io.ReadFull(in, b); err != nil {
			return make([]byte, n)
		}
		return b
	}
	methods := read(int(read(2)[1]))
	if s.username == "" {
		_, _ = conn.Write([]byte{5, 0})
	} else {
		if !slices.Contains(methods, 2) {
			_, err := conn.Write([]byte{5, 0xff})
			return err
		}
		_, _ = conn.Write([]byte{5, 2})
		name := string(read(int(read(2)[1])))
		password := string(read(int(read(1)[0])))
		if name != s.username || password != s.password {
			_, err := conn.Write([]byte{1, 1})
			return err
		}
		_, _ = conn.Write([]byte{1, 0})
	}
	var host string
	kind := read(4)[3]
	switch kind {
	case 1:
		host = net.IP(read(4)).String()
	case 3:
		host = string(read(int(read(1)[0])))
	case 4:
		host = net.IP(read(16)).String()
	}
	port := read(2)
	s.mu.Lock()
	s.destinations = append(s.destinations, fmt.Sprintf("%d %s", kind, net.JoinHostPort(host, strconv.Itoa(int(port[0])<<8|int(port[1])))))
	s.mu.Unlock()
	if s.reply != 0 {
		_, err := conn.Write([]byte{5, s.reply, 0, 1, 0, 0, 0, 0, 0, 0})
		return err
	}
	upstream, err := net.Dial("tcp", s.target)
	if err != nil {
		return err
	}
	defer upstream.Close()
	// A domain as bound address is unusual but allowed.
	_, _ = conn.Write([]byte{5, 0, 0, 3, 2, 'o', 'k', 0, 0})
	go func() { _, _ = io.Copy(upstream, in) }()
	_, err = io.Copy(conn, upstream)
	return err
}

func (s *fakeSOCKS) seen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.destinations)
}

func TestHTTPProxy(t *testing.T) {
	var gotURL, gotAuth string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotURL, gotAuth = r.URL.String(), r.Header.Get("Proxy-Authorization")
		_, _ = io.WriteString(w, "proxied")
	}))
	defer proxy.Close()
	m := newManager(t, Config{Enabled: true, URL: strings.Replace(proxy.URL, "://", "://user:p%40ss@", 1)})
	// The name cannot be resolved, so only the proxy can answer.
	if got := fetch(t, m, "http://target.invalid/x"); got != "proxied" || gotURL != "http://target.invalid/x" {
		t.Errorf("got %q for %q", got, gotURL)
	}
	if want := "Basic " + base64.StdEncoding.EncodeToString([]byte("user:p@ss")); gotAuth != want {
		t.Errorf("got credentials %q", gotAuth)
	}
}

// TestHTTPSThroughHTTPProxy checks that TLS goes through a CONNECT tunnel and stays end to end.
func TestHTTPSThroughHTTPProxy(t *testing.T) {
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "secure")
	}))
	defer target.Close()
	tunnels := make(chan string, 1)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tunnels <- r.Method + " " + r.Host
		upstream, err := net.Dial("tcp", target.Listener.Addr().String())
		if err != nil {
			t.Error(err)
			return
		}
		defer upstream.Close()
		w.WriteHeader(http.StatusOK)
		conn, buffered, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		go func() { _, _ = io.Copy(upstream, buffered) }()
		_, _ = io.Copy(conn, upstream)
	}))
	defer proxy.Close()
	m := newManager(t, Config{Enabled: true, URL: proxy.URL})
	// example.com is a name in the certificate of httptest.
	m.transport.TLSClientConfig = target.Client().Transport.(*http.Transport).TLSClientConfig
	if got := fetch(t, m, "https://example.com/"); got != "secure" {
		t.Errorf("got %q", got)
	}
	if got := <-tunnels; got != "CONNECT example.com:443" {
		t.Errorf("got %q", got)
	}
}

func TestSOCKS5(t *testing.T) {
	target := newServer(t, "through socks")
	for _, auth := range []bool{false, true} {
		proxy := newFakeSOCKS(t, target.Listener.Addr().String())
		userinfo := ""
		if auth {
			proxy.username, proxy.password = "user", "p@ss"
			userinfo = "user:p%40ss@"
		}
		m := newManager(t, Config{Enabled: true, URL: "socks5h://" + userinfo + proxy.addr})
		if got := fetch(t, m, "http://target.invalid/"); got != "through socks" {
			t.Errorf("got %q", got)
		}
		fetch(t, m, "http://203.0.113.7:81/")
		fetch(t, m, "http://[2001:db8::1]/")
		// socks5h leaves the resolution of names to the proxy.
		if got := proxy.seen(); !slices.Equal(got, []string{"3 target.invalid:80", "1 203.0.113.7:81", "4 [2001:db8::1]:80"}) {
			t.Errorf("got destinations %q", got)
		}
	}
}

// TestSOCKS5ResolvesLocally uses "localhost", the only name that resolves everywhere. The
// dialer is called directly, because the manager would bypass the proxy for it.
func TestSOCKS5ResolvesLocally(t *testing.T) {
	proxy := newFakeSOCKS(t, newServer(t, "").Listener.Addr().String())
	u, err := parseURL("socks5://" + proxy.addr)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := dialSOCKS(context.Background(), &net.Dialer{}, u, "localhost:80")
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if got := proxy.seen(); len(got) != 1 || strings.HasPrefix(got[0], "3 ") {
		t.Errorf("the name was sent to the proxy: %q", got)
	}
}

func TestSOCKS5Failures(t *testing.T) {
	const password = "hunter2"
	tests := []struct {
		name, userinfo string
		setup          func(*fakeSOCKS)
		want           string
	}{
		{"wrong password", "user:" + password + "@", func(s *fakeSOCKS) { s.username, s.password = "user", "other" }, "refused the user name"},
		{"no credentials", "", func(s *fakeSOCKS) { s.username = "user" }, "none of the authentication methods"},
		{"refused", "user:" + password + "@", func(s *fakeSOCKS) { s.reply = 5 }, "connection refused (code 5)"},
	}
	for _, tt := range tests {
		proxy := newFakeSOCKS(t, "")
		tt.setup(proxy)
		m := newManager(t, Config{Enabled: true, URL: "socks5h://" + tt.userinfo + proxy.addr})
		_, err := m.Client(5 * time.Second).Get("http://target.invalid/")
		if err == nil || !strings.Contains(err.Error(), tt.want) || strings.Contains(err.Error(), password) {
			t.Errorf("%s: got %v", tt.name, err)
		}
	}

	// A server that accepts connections but stays silent must not outlive the request.
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	m := newManager(t, Config{Enabled: true, URL: "socks5h://" + silent.Addr().String()})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := m.dial(ctx, "tcp", "target.invalid:80"); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
		t.Errorf("got %v after %s", err, time.Since(start))
	}
}

func TestBypass(t *testing.T) {
	_, r, err := parse(Config{NoProxy: []string{"*.corp.example", ".lan.example", "one.example", "198.51.100.0/24", "2001:db8::5", " ", "ONE.example"}})
	if err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]bool{
		"localhost": true, "LOCALHOST.": true, "db.localhost": true, "127.0.0.1": true, "127.9.9.9": true, "::1": true,
		"10.1.2.3": true, "172.16.0.1": true, "172.31.255.255": true, "192.168.1.1": true, "169.254.1.1": true,
		"fd00::1": true, "fe80::1": true, "::ffff:10.0.0.1": true,
		"172.32.0.1": false, "11.0.0.1": false, "8.8.8.8": false, "2001:db8::1": false, "notlocalhost": false,
		"api.telegram.org": false, "localhost.example.com": false,
		"a.corp.example": true, "corp.example": true, "xcorp.example": false, "a.b.lan.example": true,
		"one.example": true, "198.51.100.9": true, "198.51.101.9": false, "2001:db8::5": true,
	} {
		if got := r.direct(host); got != want {
			t.Errorf("%s: got direct=%t, want %t", host, got, want)
		}
	}
}

// TestLocalTargetsBypassProxy uses a proxy that refuses connections, so that any use of it
// is noticed.
func TestLocalTargetsBypassProxy(t *testing.T) {
	target := newServer(t, "direct")
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	for _, scheme := range []string{"http", "socks5", "socks5h"} {
		m := newManager(t, Config{Enabled: true, URL: scheme + "://" + closed.Listener.Addr().String()})
		if got := fetch(t, m, target.URL); got != "direct" {
			t.Errorf("%s: got %q", scheme, got)
		}
	}
}

// TestUpdateAppliesToExistingClients also covers the change between HTTP and SOCKS5.
func TestUpdateAppliesToExistingClients(t *testing.T) {
	first, second := newServer(t, "first"), newServer(t, "second")
	socks := newFakeSOCKS(t, newServer(t, "socks").Listener.Addr().String())
	m := newManager(t, Config{Enabled: true, URL: first.URL})
	client := m.Client(5 * time.Second)
	for _, step := range []struct{ url, want string }{
		{first.URL, "first"}, {"socks5h://" + socks.addr, "socks"}, {second.URL, "second"},
	} {
		if _, err := m.Update(Config{Enabled: true, URL: step.url}); err != nil {
			t.Fatal(err)
		}
		resp, err := client.Get("http://target.invalid/")
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(body) != step.want {
			t.Errorf("got %q, want %q", body, step.want)
		}
	}
	if _, err := m.Update(Config{URL: second.URL}); err != nil {
		t.Fatal(err)
	}
	if resp, err := client.Get("http://target.invalid/"); err == nil {
		resp.Body.Close()
		t.Error("the disabled proxy is still in use")
	}
}

func TestPasswordIsMasked(t *testing.T) {
	m := newManager(t, Config{Enabled: true, URL: "socks5://us%40er:hunter2@proxy.example:1080", NoProxy: []string{"a.example"}})
	const masked = "socks5://us%40er:***@proxy.example:1080"
	got := m.GetRedacted()
	if got.URL != masked || !got.Enabled || !slices.Equal(got.NoProxy, []string{"a.example"}) {
		t.Errorf("got %+v", got)
	}
	if text := m.cfg.String(); strings.Contains(text, "hunter2") {
		t.Errorf("the log text contains the password: %s", text)
	}
	got.NoProxy[0] = "changed"
	if m.GetRedacted().NoProxy[0] != "a.example" {
		t.Error("the result shares memory with the manager")
	}

	// The masked URL keeps the password as long as nothing else in it changes.
	if got, err := m.Update(Config{Enabled: false, URL: masked}); err != nil || got.URL != masked || m.cfg.URL != "socks5://us%40er:hunter2@proxy.example:1080" {
		t.Errorf("got %+v, %v", got, err)
	}
	for _, url := range []string{
		"socks5://us%40er:***@evil.example:1080", "http://us%40er:***@proxy.example:1080",
		"socks5://other:***@proxy.example:1080", "socks5://us%40er:***@proxy.example:1081",
	} {
		if _, err := m.Update(Config{Enabled: true, URL: url}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: got %v", url, err)
		}
	}
	if got, err := m.Update(Config{URL: "http://user:new@proxy.example"}); err != nil || got.URL != "http://user:***@proxy.example" {
		t.Errorf("got %+v, %v", got, err)
	}
	if got, err := m.Update(Config{URL: "http://proxy.example:3128"}); err != nil || got.URL != "http://proxy.example:3128" {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestRejectsInvalidSettings(t *testing.T) {
	m := newManager(t, Config{})
	for _, cfg := range []Config{
		{Enabled: true},
		{URL: "ftp://u:hunter2@proxy"},
		{URL: "proxy.example:1080"},
		{URL: "http://"},
		{URL: "http://u:hunter2@bad host"},
		{URL: "http://u:hunter2@proxy:0"},
		{URL: "http://u:hunter2@proxy:99999"},
		{URL: "http://u:hunter2@proxy/path"},
		{URL: "http://u:hunter2@proxy?x=1"},
		{URL: "http://:hunter2@proxy"},
		{URL: "socks5://u:hunter2" + strings.Repeat("x", 255) + "@proxy"},
		{NoProxy: []string{"*"}},
		{NoProxy: []string{"10.0.0.0/99"}},
		{NoProxy: []string{"a b"}},
		{NoProxy: make([]string, maxNoProxyEntries+1)},
	} {
		if _, err := m.Update(cfg); !errors.Is(err, ErrInvalid) || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%+v: got %v", cfg, err)
		}
		if _, err := NewManager(cfg, ""); !errors.Is(err, ErrInvalid) || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%+v: got %v", cfg, err)
		}
	}
	if got := m.GetRedacted(); got.Enabled || got.URL != "" || got.NoProxy == nil {
		t.Errorf("a refused setting was applied: %+v", got)
	}
}

func TestStateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", "proxy.json")
	env := Config{Enabled: true, URL: "http://env.example"}
	m, err := NewManager(env, path)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.GetRedacted(); got.URL != env.URL {
		t.Errorf("the environment was ignored: %+v", got)
	}
	if _, err := m.Update(Config{Enabled: true, URL: "http://u:hunter2@saved.example"}); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Errorf("unexpected mode: %v, %v", info, err)
	}
	if m, err = NewManager(env, path); err != nil || m.cfg.URL != "http://u:hunter2@saved.example" {
		t.Errorf("the saved setting was not loaded: %v", err)
	}
	if err := os.WriteFile(path, []byte(`{"url":"hunter2`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewManager(env, path); err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("a damaged file: got %v", err)
	}

	// If saving fails, the old setting must stay in force.
	broken := newManager(t, env)
	broken.statePath = filepath.Join(path, "below-a-file")
	if _, err := broken.Update(Config{}); err == nil || !broken.GetRedacted().Enabled {
		t.Errorf("got %v, %+v", err, broken.GetRedacted())
	}
}

func TestConcurrentUse(t *testing.T) {
	server := newServer(t, "ok")
	m := newManager(t, Config{Enabled: true, URL: server.URL})
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if resp, err := m.Client(5 * time.Second).Get("http://target.invalid/"); err != nil {
				t.Error(err)
			} else {
				resp.Body.Close()
			}
		}()
		go func() {
			defer wg.Done()
			if _, err := m.Update(Config{Enabled: true, URL: server.URL, NoProxy: []string{"a.example"}}); err != nil {
				t.Error(err)
			}
			m.GetRedacted()
		}()
	}
	wg.Wait()
}
