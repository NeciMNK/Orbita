package netproxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NeciMNK/orbita/internal/atomicfile"
)

const (
	dialTimeout         = 15 * time.Second
	tlsHandshakeTimeout = 15 * time.Second
)

// Manager holds the current proxy setting and provides HTTP clients that follow it. It is
// safe for concurrent use.
type Manager struct {
	statePath string // empty means that changes are kept in memory only
	transport *http.Transport
	bridged   *http.Transport // see BridgedTransport
	changed   chan struct{}   // holds one token after an Update; received by Bridge.Run

	// updateMu serializes Update including its file access, so that file and memory end up
	// with the same setting. It is always taken before mu, which is never held during I/O.
	updateMu sync.Mutex

	mu    sync.RWMutex // guards the fields below
	cfg   Config       // normalized; contains the password
	route *route
	// bridge is the loopback SOCKS5 listener of a running Bridge, or nil.
	bridge *url.URL
}

// NewManager returns a manager with the given initial setting, normally that of the
// environment. If the file statePath exists, its content wins: it was saved by an owner
// through the API, and a restart must not undo that. An empty statePath disables saving.
//
// An invalid setting or file is an error. Starting without the proxy instead would send
// requests over a path that the operator wanted to avoid.
func NewManager(initial Config, statePath string) (*Manager, error) {
	if statePath != "" {
		data, err := os.ReadFile(statePath)
		switch {
		case err == nil:
			initial = Config{}
			if err := json.Unmarshal(data, &initial); err != nil {
				return nil, fmt.Errorf("netproxy: %s is damaged", statePath) // without quoting the content
			}
		case !errors.Is(err, fs.ErrNotExist):
			return nil, fmt.Errorf("netproxy: %w", err)
		}
	}
	cfg, r, err := parse(initial)
	if err != nil {
		return nil, fmt.Errorf("netproxy: %w", err)
	}
	m := &Manager{statePath: statePath, cfg: cfg, route: r, changed: make(chan struct{}, 1)}
	m.transport = newTransport(m.proxyFor, m.dial)
	m.bridged = newTransport(m.bridgedProxyFor, m.bridgedDial)
	return m, nil
}

func newTransport(
	proxy func(*http.Request) (*url.URL, error), dial func(context.Context, string, string) (net.Conn, error),
) *http.Transport {
	return &http.Transport{
		Proxy:               proxy,
		DialContext:         dial,
		TLSHandshakeTimeout: tlsHandshakeTimeout,
		// A kept connection would still use the old path after a change, because the
		// transport cannot see that dial now leads elsewhere. The panel sends few requests,
		// so a new connection for each is cheap.
		DisableKeepAlives: true,
	}
}

// bridgeFor returns the bridge if it runs and the destination is not a direct one.
func (m *Manager) bridgeFor(host string) *url.URL {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.bridge == nil || m.route.direct(host) {
		return nil
	}
	return m.bridge
}

// setBridge starts or, with nil, ends the use of a bridge for new connections.
func (m *Manager) setBridge(bridge *url.URL) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.bridge = bridge
}

// bridgedProxyFor is proxyFor for the bridged transport, which needs no HTTP proxy on top.
func (m *Manager) bridgedProxyFor(req *http.Request) (*url.URL, error) {
	if m.bridgeFor(req.URL.Hostname()) != nil {
		return nil, nil
	}
	return m.proxyFor(req)
}

// bridgedDial is dial for the bridged transport.
func (m *Manager) bridgedDial(ctx context.Context, network, addr string) (net.Conn, error) {
	if host, _, err := net.SplitHostPort(addr); err == nil {
		if bridge := m.bridgeFor(host); bridge != nil {
			return dialSOCKS(ctx, &net.Dialer{Timeout: dialTimeout}, bridge, addr)
		}
	}
	return m.dial(ctx, network, addr)
}

// BridgedTransport returns a shared transport that prefers a running Bridge and otherwise equals
// Transport. It is meant for services that the network of the panel blocks, such as Telegram;
// everything else keeps the address of the panel.
func (m *Manager) BridgedTransport() *http.Transport { return m.bridged }

// current returns the route for a new connection.
func (m *Manager) current() *route {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.route
}

// proxyFor implements http.Transport.Proxy. It handles HTTP proxies; SOCKS5 is left to dial.
func (m *Manager) proxyFor(req *http.Request) (*url.URL, error) {
	r := m.current()
	if !r.enabled {
		// Installations that use the standard variables such as HTTPS_PROXY keep working.
		return http.ProxyFromEnvironment(req)
	}
	if isSOCKS(r.proxy) || r.direct(req.URL.Hostname()) {
		return nil, nil
	}
	return r.proxy, nil
}

// dial implements http.Transport.DialContext. For an HTTP proxy, addr is the proxy itself.
func (m *Manager) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: dialTimeout}
	r := m.current()
	if r.enabled && isSOCKS(r.proxy) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		if !r.direct(host) {
			return dialSOCKS(ctx, dialer, r.proxy, addr)
		}
	}
	return dialer.DialContext(ctx, network, addr)
}

func isSOCKS(proxy *url.URL) bool {
	return proxy.Scheme == "socks5" || proxy.Scheme == "socks5h"
}

// Transport returns the shared transport. It follows every later Update; do not modify it.
// While the proxy is disabled, the proxy variables of the process environment apply.
func (m *Manager) Transport() *http.Transport { return m.transport }

// Client returns a new client on the shared transport. The timeout covers a whole request
// including the response body; 0 means none.
func (m *Manager) Client(timeout time.Duration) *http.Client {
	return &http.Client{Transport: m.transport, Timeout: timeout}
}

// GetRedacted returns the current setting with the password masked as "***". There is
// deliberately no way to get the password out of the package.
func (m *Manager) GetRedacted() Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.redacted()
}

// redacted requires mu.
func (m *Manager) redacted() Config {
	return Config{
		Enabled: m.cfg.Enabled, URL: redact(m.cfg.URL), NoProxy: slices.Clone(m.cfg.NoProxy), AutoEgressBridge: m.cfg.AutoEgressBridge,
	}
}

// Update validates, saves and applies a setting, and returns it with the password masked. A
// password of "***" stands for the current one if the rest of the URL is unchanged. After an
// error the old setting stays in force; it wraps ErrInvalid if the input is to blame.
func (m *Manager) Update(cfg Config) (Config, error) {
	m.updateMu.Lock()
	defer m.updateMu.Unlock()

	// Only Update writes cfg and it holds updateMu, so the value stays current.
	m.mu.RLock()
	current := m.cfg.URL
	m.mu.RUnlock()

	text, err := restorePassword(cfg.URL, current)
	if err != nil {
		return Config{}, err
	}
	cfg.URL = text
	next, r, err := parse(cfg)
	if err != nil {
		return Config{}, err
	}
	// Saved first: a setting that is in force but lost on restart would be a surprise.
	if m.statePath != "" {
		if err := save(m.statePath, next); err != nil {
			return Config{}, fmt.Errorf("netproxy: save the setting: %w", err)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cfg, m.route = next, r
	select {
	case m.changed <- struct{}{}:
	default: // the bridge will look at the latest setting anyway
	}
	return m.redacted(), nil
}

// save writes the setting with mode 0600, because it may contain a password.
func save(path string, cfg Config) error {
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return atomicfile.Write(path, data, 0o600)
}

// String describes the setting for logs, without the password.
func (c Config) String() string {
	if !c.Enabled {
		return "disabled"
	}
	return redact(c.URL) + " except " + strings.Join(c.NoProxy, ",")
}
