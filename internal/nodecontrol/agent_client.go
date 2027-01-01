package nodecontrol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/NeciMNK/orbita/internal/edgeproxy"
	"github.com/NeciMNK/orbita/internal/pki"
	"github.com/NeciMNK/orbita/internal/shaper"
	"github.com/NeciMNK/orbita/internal/xrayproc"
)

// ConfigApplier runs Xray with a config. *xrayproc.Manager implements it.
type ConfigApplier interface {
	Apply(ctx context.Context, config []byte) error
	Running() bool
}

var _ ConfigApplier = (*xrayproc.Manager)(nil)

// EdgeApplier installs Nginx files. *edgeproxy.Applier implements it and describes the contract,
// in particular when switchover runs.
type EdgeApplier interface {
	Apply(ctx context.Context, files edgeproxy.Files, switchover func() error) error
}

var _ EdgeApplier = (*edgeproxy.Applier)(nil)

// edgeSettleTime is how long Nginx gets after a reload to close its public ports, before Xray
// binds them. The reload command returns earlier.
const edgeSettleTime = time.Second

// TrafficSource returns per-user byte counters, keyed by user, which only grow
// while Xray runs and restart from zero with it.
type TrafficSource interface {
	Counters(ctx context.Context) (map[string]UserTraffic, error)
}

// AgentOptions configures an Agent. Zero durations select the defaults.
type AgentOptions struct {
	Identity Identity
	// Endpoints overrides the master list received when joining.
	Endpoints []string
	// DataDir keeps the last applied state across restarts.
	DataDir string
	Applier ConfigApplier
	Traffic TrafficSource // optional
	// Limits receives the speed limits of the applied state. Who enforces them is up to the
	// caller. Optional.
	Limits *shaper.UserLimits
	// EdgeProxy manages Nginx on this server. If it is nil, the node reports that it cannot run
	// behind Nginx. EdgeProxyPort is the loopback port for the HTTPS server of Nginx.
	EdgeProxy     EdgeApplier
	EdgeProxyPort int
	Version       string
	Logger        *slog.Logger // defaults to slog.Default()

	Interval       time.Duration // between syncs; default SyncInterval
	MinBackoff     time.Duration // first delay when no master answers; default 1s
	MaxBackoff     time.Duration // limit of the doubling delay; default 60s
	RequestTimeout time.Duration // per master; default 15s

	// SpeedTestURL is a large file for measuring the download speed; empty means never. The
	// test runs every SpeedTestInterval (default 1h) and when a master asks for it.
	SpeedTestURL      string
	SpeedTestInterval time.Duration
}

// Agent keeps one node in sync with the masters. All state belongs to the
// goroutine that calls Run, so it needs no lock.
//
// The agent never stops Xray. While no master is reachable, Xray keeps running
// with the last config and traffic is collected for a later report.
type Agent struct {
	opts   AgentOptions
	client *http.Client
	load   LoadSampler
	bootID string

	current int          // index of the master in use
	applied DesiredState // last state that Xray accepted
	// rejected is the version that Xray refused, and configError the reason.
	rejected    int64
	configError string
	// edgeLoaded tells whether Nginx was configured since the start of the agent, and edgeError
	// why the latest attempt to load the saved files has failed.
	edgeLoaded bool
	edgeError  string

	counters map[string]UserTraffic // previous reading of the traffic source
	unsent   map[string]UserTraffic // bytes not yet part of a report
	pending  *TrafficReport         // sent but not acknowledged
	lastSeq  int64
	online   int

	probeResults []ProbeResult    // not reported yet
	speedResults chan SpeedSample // capacity 1; filled by the goroutine of a running test
	speed        *SpeedSample     // not reported yet
	speedBusy    bool
	nextSpeed    time.Time
}

// NewAgent returns an agent for a joined node.
func NewAgent(opts AgentOptions) (*Agent, error) {
	if len(opts.Endpoints) == 0 {
		opts.Endpoints = opts.Identity.MasterEndpoints
	}
	if len(opts.Endpoints) == 0 {
		return nil, errors.New("nodecontrol: no master endpoints")
	}
	if opts.Applier == nil || opts.DataDir == "" {
		return nil, errors.New("nodecontrol: Applier and DataDir are required")
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	setDefault(&opts.Interval, SyncInterval)
	setDefault(&opts.MinBackoff, time.Second)
	setDefault(&opts.MaxBackoff, time.Minute)
	setDefault(&opts.RequestTimeout, 15*time.Second)
	setDefault(&opts.SpeedTestInterval, time.Hour)

	id := opts.Identity
	tlsConfig, err := pki.ClientTLSConfig([]byte(id.CAPEM), []byte(id.CertificatePEM), []byte(id.PrivateKeyPEM))
	if err != nil {
		return nil, err
	}
	return &Agent{
		opts:   opts,
		bootID: newUUID(),
		unsent: make(map[string]UserTraffic),
		// Random, or all nodes would load the test server at once after an update.
		nextSpeed: time.Now().Add(rand.N(opts.SpeedTestInterval)), speedResults: make(chan SpeedSample, 1),
		client: &http.Client{
			Timeout: opts.RequestTimeout,
			// No proxy from the environment: the control channel must not depend on
			// one, least of all on the proxy that it manages.
			Transport: &http.Transport{TLSClientConfig: tlsConfig, IdleConnTimeout: 90 * time.Second},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse // masters never redirect
			},
		},
	}, nil
}

func setDefault(d *time.Duration, value time.Duration) {
	if *d <= 0 {
		*d = value
	}
}

// Run syncs until ctx ends. It leaves Xray running; the caller owns it.
func (a *Agent) Run(ctx context.Context) {
	defer a.client.CloseIdleConnections()
	a.restore()
	backoff := a.opts.MinBackoff
	for {
		wait := a.opts.Interval
		if err := a.syncOnce(ctx); err == nil {
			backoff = a.opts.MinBackoff
		} else if ctx.Err() == nil {
			// Random jitter keeps all nodes from reconnecting at the same moment when
			// a master comes back.
			wait = backoff/2 + rand.N(backoff)
			backoff = min(2*backoff, a.opts.MaxBackoff)
			a.opts.Logger.Warn("no master accepted the sync, xray keeps running",
				"error", err, "retry_in", wait.String())
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// restore loads the state saved by the previous run, so that a rebooted node
// serves users even if no master is reachable.
func (a *Agent) restore() {
	data, err := os.ReadFile(filepath.Join(a.opts.DataDir, stateFile))
	if err == nil {
		err = json.Unmarshal(data, &a.applied)
	}
	if err != nil {
		a.applied = DesiredState{}
		if !errors.Is(err, fs.ErrNotExist) {
			a.opts.Logger.Error("saved state is unusable, waiting for a master", "error", err)
		}
	}
	a.setLimits() // before Xray starts, so that nobody is unlimited until a master answers
}

// setLimits hands the speed limits of the applied state to the enforcement.
func (a *Agent) setLimits() {
	if a.opts.Limits != nil {
		a.opts.Limits.Set(a.applied.UserLimits)
	}
}

// syncOnce performs one cycle: revive Xray if needed, report, apply, account.
func (a *Agent) syncOnce(ctx context.Context) error {
	if !a.opts.Applier.Running() && len(a.applied.XrayConfig) > 0 {
		// First cycle after a start, or an earlier attempt failed. The master is not
		// needed for this.
		if err := a.opts.Applier.Apply(ctx, a.applied.XrayConfig); err != nil {
			a.configError = err.Error()
			a.opts.Logger.Error("could not start xray with the saved config", "error", err)
		} else {
			a.configError = ""
		}
	}
	a.reviveEdge(ctx)
	a.collect(ctx)
	a.pollSpeedTest(ctx, false)

	var desired DesiredState
	if err := a.post(ctx, PathSync, a.heartbeat(), &desired); err != nil {
		return err
	}
	a.probeResults, a.speed = nil, nil // reported now
	a.pollSpeedTest(ctx, desired.SpeedTest)
	a.probeResults = probePeers(ctx, desired.Probes)
	desired.Probes, desired.SpeedTest = nil, false // no part of the state that is saved
	if a.apply(ctx, desired) {
		// Report the outcome at once instead of one interval later. The state in the answer
		// is ignored, the next cycle asks again.
		var again DesiredState
		if err := a.post(ctx, PathSync, a.heartbeat(), &again); err != nil {
			return err
		}
		a.probeResults, a.speed = nil, nil
		a.pollSpeedTest(ctx, again.SpeedTest) // a request is sent only once
	}
	return a.sendTraffic(ctx)
}

func (a *Agent) heartbeat() HeartbeatReport {
	load := a.load.Sample()
	edgePort := 0
	if a.opts.EdgeProxy != nil {
		edgePort = a.opts.EdgeProxyPort
	}
	return HeartbeatReport{
		EdgeProxyPort: edgePort, EdgeProxyActive: a.applied.EdgeProxy != nil && a.opts.EdgeProxy != nil,
		AgentVersion:         a.opts.Version,
		AppliedConfigVersion: a.applied.ConfigVersion,
		CPUPercent:           load.CPUPercent,
		RAMPercent:           load.RAMPercent,
		LoadScore:            load.Score(),
		OnlineUsers:          a.online,
		XrayRunning:          a.opts.Applier.Running(),
		ConfigError:          truncate(strings.Trim(a.configError+"; "+a.edgeError, "; "), maxErrorLength),
		ProbeResults:         a.probeResults,
		SpeedTest:            a.speed,
	}
}

// apply runs a newer desired state and reports whether it tried to. On failure
// Xray and Nginx return to the previous state, which stays the applied one.
func (a *Agent) apply(ctx context.Context, desired DesiredState) bool {
	// Without a config the master has nothing for this node, which must not be
	// mistaken for "stop serving". A lower version comes from an outdated master.
	if len(desired.XrayConfig) == 0 || desired.ConfigVersion <= a.applied.ConfigVersion {
		return false
	}
	// Do not repeat a refused version while Xray serves the previous one: every
	// attempt may restart Xray and drop all connections.
	if desired.ConfigVersion == a.rejected && a.opts.Applier.Running() {
		return false
	}
	if err := a.switchTo(ctx, desired); err != nil {
		a.configError = err.Error()
		// Other errors, such as a timeout, say nothing about the config.
		if errors.Is(err, xrayproc.ErrInvalidConfig) || errors.Is(err, xrayproc.ErrStartFailed) {
			a.rejected = desired.ConfigVersion
		}
		a.opts.Logger.Error("desired config was not applied", "config_version", desired.ConfigVersion, "error", err)
		return true
	}
	a.applied, a.rejected, a.configError = desired, 0, ""
	a.setLimits()
	if err := writeJSONFile(filepath.Join(a.opts.DataDir, stateFile), desired); err != nil {
		// Xray already runs, so this matters only after a reboot without a master.
		a.opts.Logger.Error("could not save the applied state", "error", err)
	}
	a.opts.Logger.Info("desired config applied", "config_version", desired.ConfigVersion)
	return true
}

// reviveEdge loads the saved Nginx files once after a start. Usually they are in place, but the
// server may have been restored or the files edited meanwhile. Failures are repeated.
func (a *Agent) reviveEdge(ctx context.Context) {
	if a.edgeLoaded || a.opts.EdgeProxy == nil || a.applied.EdgeProxy == nil {
		return
	}
	if err := a.opts.EdgeProxy.Apply(ctx, *a.applied.EdgeProxy, nil); err != nil {
		a.edgeError = err.Error()
		a.opts.Logger.Error("could not load the saved nginx configuration", "error", err)
		return
	}
	a.edgeLoaded, a.edgeError = true, ""
}

// switchTo moves Xray and Nginx to the desired state together. The order matters, because both
// bind the same public ports: whoever gives them up goes first. After an error both run the
// previous state again, as far as possible.
func (a *Agent) switchTo(ctx context.Context, desired DesiredState) error {
	xray := func() error { return a.opts.Applier.Apply(ctx, desired.XrayConfig) }
	edge := a.opts.EdgeProxy
	switch {
	case desired.EdgeProxy != nil && edge == nil:
		// Xray would listen on loopback only, and nobody could reach the node.
		return errors.New("the config needs nginx, but ORBITA_NGINX_ENABLED is not set on this node")
	case desired.EdgeProxy != nil:
		err := edge.Apply(ctx, *desired.EdgeProxy, xray)
		if err == nil {
			a.edgeLoaded, a.edgeError = true, ""
			return nil
		}
		// If only the reload failed, Xray has already moved. Applying a config that is running
		// does nothing, so this is harmless in the other cases.
		if len(a.applied.XrayConfig) > 0 && a.opts.Applier.Running() {
			if revert := a.opts.Applier.Apply(ctx, a.applied.XrayConfig); revert != nil {
				a.opts.Logger.Error("could not return to the previous xray config", "error", revert)
			}
		}
		return err
	case a.applied.EdgeProxy != nil && edge != nil:
		if err := edge.Apply(ctx, edgeproxy.Disabled(), nil); err != nil {
			return err
		}
		select {
		case <-time.After(edgeSettleTime):
		case <-ctx.Done():
		}
		if err := xray(); err != nil {
			// Xray is back on loopback and needs Nginx again.
			if revert := edge.Apply(context.WithoutCancel(ctx), *a.applied.EdgeProxy, nil); revert != nil {
				a.edgeLoaded, a.edgeError = false, revert.Error() // reviveEdge tries again
			}
			return err
		}
		return nil
	}
	return xray()
}

// collect adds the traffic since the previous reading to unsent.
func (a *Agent) collect(ctx context.Context) {
	if a.opts.Traffic == nil || !a.opts.Applier.Running() {
		a.online = 0
		return
	}
	counters, err := a.opts.Traffic.Counters(ctx)
	if err != nil {
		// The next successful reading includes the missed interval.
		a.opts.Logger.Warn("could not read traffic counters", "error", err)
		return
	}
	a.online = 0
	for user, now := range counters {
		before := a.counters[user]
		up, down := now.UplinkBytes-before.UplinkBytes, now.DownlinkBytes-before.DownlinkBytes
		if up < 0 || down < 0 {
			// Xray was restarted and counts from zero again.
			up, down = now.UplinkBytes, now.DownlinkBytes
		}
		if up == 0 && down == 0 {
			continue
		}
		a.online++ // a user counts as online if there was traffic
		sum := a.unsent[user]
		a.unsent[user] = UserTraffic{
			User:          user,
			UplinkBytes:   AddBytes(sum.UplinkBytes, up),
			DownlinkBytes: AddBytes(sum.DownlinkBytes, down),
		}
	}
	a.counters = counters
}

// sendTraffic reports all unsent traffic. A report that got no answer may have
// been counted, so it is repeated unchanged, with the same sequence number,
// until a master confirms it. New traffic waits for the next report.
func (a *Agent) sendTraffic(ctx context.Context) error {
	for {
		if a.pending == nil {
			if len(a.unsent) == 0 {
				return nil
			}
			a.pending = a.nextReport()
		}
		err := a.post(ctx, PathTraffic, a.pending, new(TrafficAck))
		var status *statusError
		if errors.As(err, &status) && status.permanent() {
			// Repeating it can never succeed and would block all later reports.
			a.opts.Logger.Error("master refused a traffic report, dropping it",
				"report_seq", a.pending.ReportSeq, "error", err)
		} else if err != nil {
			return err
		}
		a.pending = nil
	}
}

// nextReport moves up to maxUsersPerReport users from unsent into a new report.
func (a *Agent) nextReport() *TrafficReport {
	a.lastSeq++
	report := &TrafficReport{NodeID: a.opts.Identity.NodeID, BootID: a.bootID, ReportSeq: a.lastSeq}
	for user, traffic := range a.unsent {
		if len(report.Users) == maxUsersPerReport {
			break
		}
		report.Users = append(report.Users, traffic)
		delete(a.unsent, user)
	}
	slices.SortFunc(report.Users, func(x, y UserTraffic) int { return strings.Compare(x.User, y.User) })
	return report
}

// statusError is an answer other than 200.
type statusError struct {
	code    int
	message string
}

func (e *statusError) Error() string { return fmt.Sprintf("status %d: %s", e.code, e.message) }

// permanent reports whether the request itself is at fault, so that no other
// master would accept it either.
func (e *statusError) permanent() bool {
	return e.code == http.StatusBadRequest || e.code == http.StatusRequestEntityTooLarge
}

// post sends a request to the current master and, if that fails, once to each
// other one. The master that answers stays the current one.
func (a *Agent) post(ctx context.Context, path string, req, resp any) error {
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	var errs []error
	for range a.opts.Endpoints {
		endpoint := a.opts.Endpoints[a.current]
		err := a.postTo(ctx, endpoint, path, body, resp)
		if err == nil {
			return nil
		}
		err = fmt.Errorf("master %s: %w", endpoint, err)
		var status *statusError
		if ctx.Err() != nil || (errors.As(err, &status) && status.permanent()) {
			return err
		}
		errs = append(errs, err)
		a.current = (a.current + 1) % len(a.opts.Endpoints)
	}
	return errors.Join(errs...)
}

func (a *Agent) postTo(ctx context.Context, endpoint, path string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+endpoint+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxMessageBytes))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return &statusError{resp.StatusCode, truncate(strings.TrimSpace(string(data)), maxErrorLength)}
	}
	return json.Unmarshal(data, out)
}
