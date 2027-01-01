package netproxy

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/NeciMNK/orbita/internal/atomicfile"
	"github.com/NeciMNK/orbita/internal/xrayproc"
)

const (
	// bridgeProbeURL is requested through the bridge. Any HTTP answer proves that the node
	// reaches Telegram; the request carries no bot token.
	bridgeProbeURL     = "https://api.telegram.org/"
	bridgeInterval     = 30 * time.Second
	bridgeProbeTimeout = 10 * time.Second
	bridgeStartTimeout = 5 * time.Second
	bridgeStopTimeout  = 5 * time.Second
	// maxBridgeAttempts bounds one round, so that the status is never older than some minutes.
	maxBridgeAttempts = 8
)

// BridgeTarget is a way into the cluster that a bridge can use.
type BridgeTarget struct {
	NodeID   string
	NodeName string
	// Outbound is a complete Xray client outbound. It contains a credential.
	Outbound json.RawMessage
}

// BridgeSource provides the nodes for a Bridge. The methods are called by one goroutine.
type BridgeSource interface {
	// Enable makes sure that the nodes accept the technical account of the bridge.
	Enable()
	// Disable revokes the technical account.
	Disable()
	// Targets returns the usable targets, the best first.
	Targets() []BridgeTarget
}

// BridgeStatus is the BridgeStatus schema of api/openapi.yaml. The texts contain no credentials.
type BridgeStatus struct {
	Active    bool       `json:"active"`
	NodeName  string     `json:"node_name"`  // empty unless active
	LastCheck *time.Time `json:"last_check"` // nil while the bridge is off
	LastError string     `json:"last_error"` // empty if active
}

// BridgeOptions configures a Bridge.
type BridgeOptions struct {
	Manager *Manager     // required; decides whether the bridge is on, and uses it
	Source  BridgeSource // required
	Binary  string       // xray executable; it may be missing, which only shows in the status
	Dir     string       // private directory for the config of the process
	Runner  xrayproc.Runner
	Logger  *slog.Logger // defaults to slog.Default()

	// Replaced in tests.
	probeURL string
	interval time.Duration
}

// Bridge connects the panel to a node with a local Xray process, for panels whose own network
// blocks Telegram.
//
// State transitions: off -> searching (enabled) -> active (a node passed the probe) -> searching
// (two probes failed or the process ended) -> active with the next node. Disabling leads to off
// from every state. Only in the state active does the manager use the bridge, so that without an
// Xray binary or a working node everything keeps its normal route.
type Bridge struct {
	opts BridgeOptions

	mu     sync.Mutex // guards status
	status BridgeStatus

	// The fields below belong to the goroutine of Run.
	proc    xrayproc.Process // nil if none runs
	target  BridgeTarget     // of proc
	address *url.URL         // of proc, with its password
	on      bool             // whether Source.Enable was called last
	started bool             // whether the first round is over
}

// NewBridge returns a bridge that does nothing until Run.
func NewBridge(opts BridgeOptions) *Bridge {
	if opts.Runner == nil {
		opts.Runner = xrayproc.ExecRunner{}
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.probeURL == "" {
		opts.probeURL = bridgeProbeURL
	}
	if opts.interval == 0 {
		opts.interval = bridgeInterval
	}
	return &Bridge{opts: opts}
}

// Status returns the result of the latest check.
func (b *Bridge) Status() BridgeStatus {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.status
}

func (b *Bridge) setStatus(status BridgeStatus) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.status = status
}

// Run keeps the bridge in the configured state until ctx ends, and returns after its process has
// stopped.
func (b *Bridge) Run(ctx context.Context) {
	defer b.stop()
	ticker := time.NewTicker(b.opts.interval)
	defer ticker.Stop()
	for {
		b.check(ctx)
		var exited <-chan struct{} // nil blocks forever
		if b.proc != nil {
			exited = b.proc.Done()
		}
		select {
		case <-ticker.C:
		case <-b.opts.Manager.changed:
		case <-exited:
		case <-ctx.Done():
			return
		}
	}
}

// check runs one round of the state machine.
func (b *Bridge) check(ctx context.Context) {
	enabled := b.opts.Manager.GetRedacted().AutoEgressBridge
	if !enabled {
		b.stop()
		// Also in the first round: the setting may have been changed while the panel was off.
		if b.on || !b.started {
			b.opts.Source.Disable()
		}
		b.on, b.started = false, true
		b.setStatus(BridgeStatus{})
		return
	}
	b.opts.Source.Enable() // cheap if nothing changed
	b.on, b.started = true, true

	failed := ""
	if b.proc != nil {
		// One lost request must not cut the long poll of the bot, hence the second try.
		err := b.probe(ctx)
		if err != nil {
			err = b.probe(ctx)
		}
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			b.report(nil)
			return
		}
		b.opts.Logger.Warn("the egress bridge lost its connection", "node", b.target.NodeName, "error", err)
		failed = b.target.NodeID
		b.stop()
	}
	err := b.connect(ctx, failed)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		if b.Status().LastError != err.Error() { // once, and not again with every round
			b.opts.Logger.Warn("the egress bridge is not available", "error", err)
		}
	} else {
		b.opts.Logger.Info("the egress bridge is active", "node", b.target.NodeName)
	}
	b.report(err)
}

// report publishes the result of a round.
func (b *Bridge) report(err error) {
	now := time.Now().UTC()
	status := BridgeStatus{LastCheck: &now}
	if err != nil {
		status.LastError = err.Error()
	} else {
		status.Active, status.NodeName = true, b.target.NodeName
	}
	b.setStatus(status)
}

// connect tries the targets until one works. The node that has just failed comes last, because
// its state in the panel may lag behind.
func (b *Bridge) connect(ctx context.Context, failed string) error {
	binary, err := exec.LookPath(b.opts.Binary)
	if err != nil {
		return errors.New("the xray binary was not found on the panel server, see XRAY_BIN")
	}
	targets := b.opts.Source.Targets()
	if len(targets) == 0 {
		return errors.New("no healthy external node with a usable host")
	}
	rank := func(t BridgeTarget) int {
		if t.NodeID == failed {
			return 1
		}
		return 0
	}
	slices.SortStableFunc(targets, func(x, y BridgeTarget) int { return rank(x) - rank(y) })
	for _, target := range targets[:min(len(targets), maxBridgeAttempts)] {
		if err = b.try(ctx, binary, target); err == nil {
			b.opts.Manager.setBridge(b.address)
			return nil
		}
		b.stop()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		b.opts.Logger.Debug("egress bridge: node failed", "node", target.NodeName, "error", err)
		err = fmt.Errorf("node %s: %w", target.NodeName, err)
	}
	return err
}

// try starts a process for the target and probes it. After an error the caller must call stop.
func (b *Bridge) try(ctx context.Context, binary string, target BridgeTarget) error {
	port, err := freePort()
	if err != nil {
		return err
	}
	// Every program on the server can connect to loopback, so the listener needs a password.
	address := &url.URL{
		Scheme: "socks5h", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), User: url.UserPassword("panel", rand.Text()),
	}
	config, err := bridgeConfig(address, port, target.Outbound)
	if err != nil {
		return err
	}
	path := filepath.Join(b.opts.Dir, "egress-bridge.json")
	if err := atomicfile.Write(path, config, 0o600); err != nil {
		return errors.New("the config of the bridge cannot be written")
	}
	// Xray reads the file only at its start. Nothing needs the credentials on disk after that.
	defer func() { _ = os.Remove(path) }()
	proc, err := b.opts.Runner.Start(binary, "run", "-config", path)
	if err != nil {
		return errors.New("xray cannot be started")
	}
	b.proc, b.target, b.address = proc, target, address
	if err := waitListening(ctx, proc, address.Host); err != nil {
		return err
	}
	return b.probe(ctx)
}

// stop ends the use of the bridge and its process. The order matters: new connections must take
// the normal route before the listener is gone.
func (b *Bridge) stop() {
	b.opts.Manager.setBridge(nil)
	if b.proc == nil {
		return
	}
	// Not derived from the context of Run, which has ended when the panel stops.
	ctx, cancel := context.WithTimeout(context.Background(), bridgeStopTimeout)
	defer cancel()
	if err := b.proc.Stop(ctx); err != nil {
		b.opts.Logger.Error("stop the egress bridge", "error", err)
	}
	b.proc, b.target, b.address = nil, BridgeTarget{}, nil
}

// probe requests Telegram through the running process.
func (b *Bridge) probe(ctx context.Context) error {
	address := b.address
	transport := newTransport(nil, func(ctx context.Context, _, addr string) (net.Conn, error) {
		return dialSOCKS(ctx, &net.Dialer{Timeout: dialTimeout}, address, addr)
	})
	ctx, cancel := context.WithTimeout(ctx, bridgeProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.opts.probeURL, nil)
	if err != nil {
		return err
	}
	// RoundTrip and not a client: a redirect is an answer, too.
	resp, err := transport.RoundTrip(req)
	if err != nil {
		return fmt.Errorf("no answer from Telegram through the node: %w", err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<10))
	return resp.Body.Close()
}

// freePort returns a loopback port that is free now. Another program could take it before Xray
// does; the start then fails and the next round uses another one.
func freePort() (int, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, errors.New("no free loopback port")
	}
	defer func() { _ = listener.Close() }()
	return listener.Addr().(*net.TCPAddr).Port, nil
}

// bridgeConfig returns the Xray config: one SOCKS5 inbound and the way to the node.
func bridgeConfig(address *url.URL, port int, outbound json.RawMessage) ([]byte, error) {
	password, _ := address.User.Password()
	return json.Marshal(map[string]any{
		"log": map[string]string{"loglevel": "warning", "access": "none"},
		"inbounds": []any{map[string]any{
			"tag": "bridge-in", "listen": "127.0.0.1", "port": port, "protocol": "socks",
			"settings": map[string]any{
				"auth": "password", "udp": false,
				"accounts": []any{map[string]string{"user": address.User.Username(), "pass": password}},
			},
		}},
		"outbounds": []json.RawMessage{outbound},
	})
}

// waitListening returns once the process accepts connections.
func waitListening(ctx context.Context, proc xrayproc.Process, address string) error {
	ctx, cancel := context.WithTimeout(ctx, bridgeStartTimeout)
	defer cancel()
	for {
		conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", address)
		if err == nil {
			return conn.Close()
		}
		select {
		case <-proc.Done():
			return errors.New("xray ended right after its start")
		case <-ctx.Done():
			return errors.New("xray did not open its listener in time")
		case <-time.After(50 * time.Millisecond):
		}
	}
}
