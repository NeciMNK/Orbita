package netproxy

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NeciMNK/orbita/internal/xrayproc"
)

// fakeXray replaces the process: it reads the config and serves its SOCKS5 inbound in the test.
// The tag of the outbound decides where the traffic ends up.
type fakeXray struct {
	t       *testing.T
	targets map[string]string // address by tag; an unknown tag ends the process at once

	mu      sync.Mutex
	started []string // tags
	running *fakeProcess
}

type fakeProcess struct {
	listener net.Listener
	done     chan struct{}
	once     sync.Once
}

func (p *fakeProcess) Done() <-chan struct{} { return p.done }
func (p *fakeProcess) Err() error            { return nil }
func (p *fakeProcess) Stop(context.Context) error {
	p.once.Do(func() {
		if p.listener != nil {
			_ = p.listener.Close()
		}
		close(p.done)
	})
	return nil
}

func (f *fakeXray) Run(context.Context, string, ...string) ([]byte, error) { return nil, nil }

func (f *fakeXray) Start(_ string, args ...string) (xrayproc.Process, error) {
	data, err := os.ReadFile(args[len(args)-1])
	if err != nil {
		return nil, err
	}
	var config struct {
		Inbounds []struct {
			Listen   string
			Port     int
			Settings struct {
				Auth     string
				Accounts []struct{ User, Pass string }
			}
		}
		Outbounds []struct{ Tag string }
	}
	if err := json.Unmarshal(data, &config); err != nil {
		return nil, err
	}
	in := config.Inbounds[0]
	if in.Listen != "127.0.0.1" || in.Settings.Auth != "password" || in.Settings.Accounts[0].Pass == "" {
		f.t.Errorf("the listener is open to others: %s", data)
	}
	tag := config.Outbounds[0].Tag
	p := &fakeProcess{done: make(chan struct{})}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started = append(f.started, tag)
	f.running = p
	target, ok := f.targets[tag]
	if !ok {
		close(p.done)
		p.once.Do(func() {})
		return p, nil
	}
	if p.listener, err = net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: in.Port}); err != nil {
		return nil, err
	}
	socks := &fakeSOCKS{target: target, username: in.Settings.Accounts[0].User, password: in.Settings.Accounts[0].Pass}
	go func() {
		for {
			conn, err := p.listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
				_ = socks.serve(conn)
			}()
		}
	}()
	return p, nil
}

type fakeBridgeSource struct {
	mu       sync.Mutex
	targets  []BridgeTarget
	enabled  bool
	disabled int
}

func (s *fakeBridgeSource) Enable() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.enabled = true
}

func (s *fakeBridgeSource) Disable() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.enabled = false
	s.disabled++
}

func (s *fakeBridgeSource) Targets() []BridgeTarget {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]BridgeTarget{}, s.targets...)
}

func bridgeTarget(name string) BridgeTarget {
	return BridgeTarget{NodeID: "id-" + name, NodeName: name, Outbound: json.RawMessage(`{"tag":"` + name + `","protocol":"vless"}`)}
}

// newTestBridge uses the test binary as an executable that exists.
func newTestBridge(t *testing.T, xray *fakeXray, source *fakeBridgeSource) (*Bridge, *Manager) {
	t.Helper()
	m := newManager(t, Config{AutoEgressBridge: true})
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	b := NewBridge(BridgeOptions{
		Manager: m, Source: source, Binary: binary, Dir: t.TempDir(), Runner: xray,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), probeURL: "http://telegram.invalid/", interval: time.Hour,
	})
	t.Cleanup(b.stop)
	return b, m
}

// fetchBridged requests a name that only a bridge can resolve.
func fetchBridged(t *testing.T, m *Manager) (string, error) {
	t.Helper()
	client := m.Client(5 * time.Second)
	client.Transport = m.BridgedTransport()
	resp, err := client.Get("http://telegram.invalid/")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return string(body), err
}

func TestBridgeFailsOver(t *testing.T) {
	one, two := newServer(t, "one"), newServer(t, "two")
	xray := &fakeXray{t: t, targets: map[string]string{"one": one.Listener.Addr().String(), "two": two.Listener.Addr().String()}}
	source := &fakeBridgeSource{targets: []BridgeTarget{bridgeTarget("broken"), bridgeTarget("one"), bridgeTarget("two")}}
	b, m := newTestBridge(t, xray, source)
	ctx := context.Background()

	b.check(ctx)
	if s := b.Status(); !s.Active || s.NodeName != "one" || s.LastCheck == nil || s.LastError != "" || !source.enabled {
		t.Fatalf("unexpected status: %+v", s)
	}
	if got, err := fetchBridged(t, m); got != "one" {
		t.Errorf("got %q, %v", got, err)
	}
	if files, err := filepath.Glob(filepath.Join(b.opts.Dir, "*")); err != nil || len(files) != 0 {
		t.Errorf("credentials stay on disk: %v (%v)", files, err)
	}
	starts := len(xray.started)
	if b.check(ctx); len(xray.started) != starts {
		t.Error("a working bridge was restarted")
	}

	one.Close()
	b.check(ctx)
	if s := b.Status(); !s.Active || s.NodeName != "two" {
		t.Fatalf("no failover: %+v", s)
	}
	if got, err := fetchBridged(t, m); got != "two" {
		t.Errorf("got %q, %v", got, err)
	}

	two.Close()
	b.check(ctx)
	if s := b.Status(); s.Active || s.NodeName != "" || s.LastError == "" {
		t.Errorf("unexpected status without a working node: %+v", s)
	}
	if m.bridgeFor("telegram.invalid") != nil {
		t.Error("a dead bridge is still in use")
	}
}

func TestBridgeFallsBack(t *testing.T) {
	server := newServer(t, "direct")
	source := &fakeBridgeSource{}
	b, m := newTestBridge(t, &fakeXray{t: t}, source)
	wantError := func(part string) {
		t.Helper()
		b.check(context.Background())
		if s := b.Status(); s.Active || !strings.Contains(s.LastError, part) {
			t.Errorf("unexpected status: %+v", s)
		}
	}
	wantError("no healthy external node")
	b.opts.Binary = filepath.Join(t.TempDir(), "missing")
	wantError("xray binary was not found")
	if !source.enabled {
		t.Error("the technical account was not created")
	}
	// Without a bridge, its transport is an ordinary one.
	client := m.Client(5 * time.Second)
	client.Transport = m.BridgedTransport()
	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
}

// TestBridgeFollowsSetting drives the loop through Manager.Update.
func TestBridgeFollowsSetting(t *testing.T) {
	server := newServer(t, "one")
	xray := &fakeXray{t: t, targets: map[string]string{"one": server.Listener.Addr().String()}}
	source := &fakeBridgeSource{targets: []BridgeTarget{bridgeTarget("one")}}
	b, m := newTestBridge(t, xray, source)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); b.Run(ctx) }()
	wait := func(active bool) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); b.Status().Active != active; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("the bridge did not become active=%t: %+v", active, b.Status())
			}
		}
	}
	wait(true)
	if _, err := m.Update(Config{}); err != nil {
		t.Fatal(err)
	}
	wait(false)
	if s := b.Status(); s != (BridgeStatus{}) || source.enabled {
		t.Errorf("the bridge is not off: %+v", s)
	}
	if _, err := m.Update(Config{AutoEgressBridge: true}); err != nil {
		t.Fatal(err)
	}
	wait(true)
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not end")
	}
	select {
	case <-xray.running.done:
	default:
		t.Error("the process outlives the bridge")
	}
	if _, err := fetchBridged(t, m); err == nil {
		t.Error("the bridge is used after its end")
	}
}

func TestBridgeDisableRevokesOnce(t *testing.T) {
	source := &fakeBridgeSource{}
	b, m := newTestBridge(t, &fakeXray{t: t}, source)
	if _, err := m.Update(Config{}); err != nil {
		t.Fatal(err)
	}
	b.check(context.Background())
	b.check(context.Background())
	if source.disabled != 1 {
		t.Errorf("revoked %d times, want once", source.disabled)
	}
	if b.Status() != (BridgeStatus{}) {
		t.Errorf("unexpected status: %+v", b.Status())
	}
}

func TestBridgeSettingIsSaved(t *testing.T) {
	path := filepath.Join(t.TempDir(), "proxy.json")
	m, err := NewManager(Config{}, path)
	if err != nil {
		t.Fatal(err)
	}
	if saved, err := m.Update(Config{AutoEgressBridge: true}); err != nil || !saved.AutoEgressBridge {
		t.Fatalf("got %+v, %v", saved, err)
	}
	if next, err := NewManager(Config{}, path); err != nil || !next.GetRedacted().AutoEgressBridge {
		t.Errorf("the setting was lost: %v", err)
	}
}
