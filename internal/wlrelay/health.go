package wlrelay

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NeciMNK/orbita/internal/ports"
	"github.com/NeciMNK/orbita/internal/protocol"
)

const (
	// FailureThreshold is the number of consecutive failures that make a relay
	// unhealthy.
	FailureThreshold = 3
	// SuccessThreshold is the number of consecutive successes that make an unhealthy
	// relay healthy again.
	SuccessThreshold = 2

	// DefaultInterval is the time between two probe rounds.
	DefaultInterval = 30 * time.Second
	// DefaultProbeTimeout limits a single probe.
	DefaultProbeTimeout = 10 * time.Second

	// maxParallelProbes keeps a large installation from opening all connections at once.
	maxParallelProbes = 8
	// staleRounds is the number of rounds after which the last regional result no
	// longer counts, so that a dead regional worker cannot freeze the decision.
	staleRounds = 5
	// maxErrorLength bounds the error text shown to admins.
	maxErrorLength = 200
	// bytesPerGB is decimal, like the units in which providers bill traffic.
	bytesPerGB = 1_000_000_000
)

// Events of the notifications sent by Monitor.
const (
	EventRelayDown      = "relay.down"         // removed from subscriptions
	EventRelayLast      = "relay.last_in_pool" // failing, but kept by the circuit breaker
	EventRelayRecovered = "relay.recovered"
	EventEgressHigh     = "relay.egress_high"
)

// Vantage names the place from which a relay is probed.
type Vantage string

// Probe vantages.
const (
	// VantageMaster is the panel itself.
	VantageMaster Vantage = "master"
	// VantageRegional is an optional worker inside the restricted network, where the
	// users are.
	VantageRegional Vantage = "regional"
)

// ErrVantageUnavailable is returned by a Prober that could not run the probe, for
// example because its regional worker is unreachable. It says nothing about the relay
// and is not counted as a failure.
var ErrVantageUnavailable = errors.New("probe vantage is unavailable")

// Prober checks a host end to end: it connects like a client, through the relay and the
// VLESS inbound of the exit node, and fetches an HTTPS URL through that tunnel. A mere
// TCP connect is not enough, because a relay accepts connections even if its exit is
// unreachable.
//
// Implementations must be safe for concurrent use, return when ctx ends, and resolve
// the domain anew for each probe, or else they miss a DNS swap. Errors are shown to
// admins and must not contain credentials.
type Prober interface {
	// Probe returns the round-trip time of the HTTPS request.
	Probe(ctx context.Context, host protocol.Host) (time.Duration, error)
}

// Relay is an enabled allowlist relay as delivered by a Source.
type Relay struct {
	// Host contains the private key of the exit inbound. Never log it.
	Host protocol.Host
	// Pool groups the relays that can replace each other for a user. The circuit
	// breaker never empties a pool.
	Pool string
	// NodeID is the node that runs the relay, not the exit node.
	NodeID string
	// DailyEgressAlertGB is the alert threshold of that node; 0 means no alert.
	DailyEgressAlertGB int
}

// Source lists the relays to watch. It is asked before each round, so new and deleted
// relays need no registration. It must be safe for concurrent use.
type Source interface {
	Relays() []Relay
}

// HostHealth is the health of one host seen from one vantage: a row of the host_health
// table plus the resulting decision. It is the HostHealth schema of api/openapi.yaml.
type HostHealth struct {
	HostID               string    `json:"host_id"`
	ProbeVantage         Vantage   `json:"probe_vantage"`
	IsHealthy            bool      `json:"is_healthy"`
	ConsecutiveFailures  int       `json:"consecutive_failures"`
	ConsecutiveSuccesses int       `json:"consecutive_successes"`
	LastRTTMs            *int64    `json:"last_rtt_ms"` // of the last success; nil if there was none
	LastError            string    `json:"last_error"`  // empty after a success
	CheckedAt            time.Time `json:"checked_at"`
	// InService tells whether subscriptions contain the host. It is a property of the
	// host and thus equal for all of its vantages.
	InService bool `json:"in_service"`
	// KeptByBreaker is true if the host is unhealthy but kept in service, because no
	// other relay of its pool is proven to work.
	KeptByBreaker bool `json:"kept_by_breaker"`
}

// record applies one probe result and the hysteresis.
func (h *HostHealth) record(rtt time.Duration, err error, now time.Time) {
	h.CheckedAt = now
	if err != nil {
		h.ConsecutiveFailures++
		h.ConsecutiveSuccesses = 0
		h.LastError = errorText(err)
		if h.ConsecutiveFailures >= FailureThreshold {
			h.IsHealthy = false
		}
		return
	}
	h.ConsecutiveSuccesses++
	h.ConsecutiveFailures = 0
	h.LastError = ""
	ms := rtt.Milliseconds()
	h.LastRTTMs = &ms // a new variable each time, so snapshots may share the pointer
	if h.ConsecutiveSuccesses >= SuccessThreshold {
		h.IsHealthy = true
	}
}

// errorText returns a short error text of valid UTF-8.
func errorText(err error) string {
	text := err.Error()
	if len(text) > maxErrorLength {
		text = text[:maxErrorLength]
	}
	return strings.ToValidUTF8(text, "")
}

// phase is the service state of a relay.
//
// Transitions: active -> disabled if it is unhealthy and another relay is proven to
// work, active -> held if there is none, held -> disabled as soon as there is one,
// disabled -> held if the pool would otherwise be empty, and any state -> active when
// the relay is healthy.
type phase int

const (
	phaseActive   phase = iota // healthy or not probed yet
	phaseHeld                  // unhealthy, kept by the circuit breaker
	phaseDisabled              // unhealthy, left out of subscriptions
)

// relayState is the monitor's record of one relay, guarded by Monitor.mu.
type relayState struct {
	vantages map[Vantage]*HostHealth // only those that delivered a result
	phase    phase
	// unsent is the notification of the last transition until it is delivered. A newer
	// transition replaces it: the operator needs the present state, not the history.
	unsent *ports.Notification
}

// Options configures a Monitor.
type Options struct {
	Source Source                 // required
	Cache  ports.CacheInvalidator // required
	Master Prober                 // required
	// Regional is optional. Its results take precedence over those of the master,
	// because only they show what users in the restricted network experience.
	Regional Prober
	// Notifier is optional. All events are logged as well.
	Notifier ports.Notifier
	// Metrics is optional. Without it there are no egress alerts.
	Metrics      ports.NodeMetrics
	Logger       *slog.Logger  // defaults to slog.Default()
	Interval     time.Duration // defaults to DefaultInterval
	ProbeTimeout time.Duration // defaults to DefaultProbeTimeout
}

// Monitor probes relays and decides which of them subscriptions contain. It is safe for
// concurrent use.
type Monitor struct {
	opts    Options
	now     func() time.Time
	probers map[Vantage]Prober

	// round is held for a whole probe round including network access, so rounds never
	// overlap. Lock order: round before mu.
	round       sync.Mutex
	bumpPending bool              // guarded by round; the last bump failed
	egressDay   map[string]string // guarded by round; node ID -> UTC day of its last alert

	// mu guards the states. It is held for in-memory work only and never while calling
	// a Source, Prober or port: subscription requests wait for it, and the store behind
	// those interfaces has a lock of its own.
	mu     sync.Mutex
	states map[string]*relayState // by host ID
}

// NewMonitor returns a monitor that considers all relays healthy until it has probed
// them.
func NewMonitor(opts Options) (*Monitor, error) {
	if opts.Source == nil || opts.Cache == nil || opts.Master == nil {
		return nil, errors.New("wlrelay: Source, Cache and Master are required")
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Interval <= 0 {
		opts.Interval = DefaultInterval
	}
	if opts.ProbeTimeout <= 0 {
		opts.ProbeTimeout = DefaultProbeTimeout
	}
	probers := map[Vantage]Prober{VantageMaster: opts.Master}
	if opts.Regional != nil {
		probers[VantageRegional] = opts.Regional
	}
	return &Monitor{
		opts: opts, now: time.Now, probers: probers,
		egressDay: make(map[string]string), states: make(map[string]*relayState),
	}, nil
}

// Run performs a round at once and then one per interval until ctx ends.
func (m *Monitor) Run(ctx context.Context) {
	ticker := time.NewTicker(m.opts.Interval)
	defer ticker.Stop()
	for {
		m.RunOnce(ctx)
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}

// RunOnce probes every relay from every vantage and acts on the results.
func (m *Monitor) RunOnce(ctx context.Context) {
	m.round.Lock()
	defer m.round.Unlock()
	relays := m.opts.Source.Relays()
	results := m.probeAll(ctx, relays)
	if ctx.Err() != nil {
		// Probes cut off by the shutdown look like failures but prove nothing.
		return
	}
	// The new state must be visible before the version rises. Otherwise a request in
	// between could cache the old relays under the new version.
	if m.apply(relays, results) {
		m.bumpPending = true
	}
	if m.bumpPending {
		if _, err := m.opts.Cache.BumpDataVersion(ctx); err != nil {
			m.opts.Logger.Error("raise data version after relay change, will retry", "error", err)
		} else {
			m.bumpPending = false
		}
	}
	m.sendTransitions(ctx, relays)
	m.checkEgress(ctx, relays)
}

// probeResult is the outcome of one probe.
type probeResult struct {
	hostID  string
	vantage Vantage
	rtt     time.Duration
	err     error
}

// probeAll runs all probes with limited parallelism and waits for them.
func (m *Monitor) probeAll(ctx context.Context, relays []Relay) []probeResult {
	results := make([]probeResult, len(relays)*len(m.probers))
	slots := make(chan struct{}, maxParallelProbes)
	var wg sync.WaitGroup
	i := 0
	for _, relay := range relays {
		for vantage, prober := range m.probers {
			result := &results[i] // each goroutine writes its own element, so no lock
			i++
			wg.Add(1)
			slots <- struct{}{}
			go func() {
				defer wg.Done()
				defer func() { <-slots }()
				probeCtx, cancel := context.WithTimeout(ctx, m.opts.ProbeTimeout)
				defer cancel()
				rtt, err := prober.Probe(probeCtx, relay.Host)
				*result = probeResult{relay.Host.ID, vantage, rtt, err}
			}()
		}
	}
	wg.Wait()
	return results
}

// apply stores the results, updates the phase of every relay and reports whether any
// phase changed.
func (m *Monitor) apply(relays []Relay, results []probeResult) bool {
	now := m.now().UTC()
	m.mu.Lock()
	defer m.mu.Unlock()

	// Build a new map, which forgets deleted and disabled relays.
	states := make(map[string]*relayState, len(relays))
	pools := make(map[string][]Relay)
	for _, relay := range relays {
		state := m.states[relay.Host.ID]
		if state == nil {
			state = &relayState{vantages: make(map[Vantage]*HostHealth)}
		}
		states[relay.Host.ID] = state
		pools[relay.Pool] = append(pools[relay.Pool], relay)
	}
	m.states = states

	for _, r := range results {
		if errors.Is(r.err, ErrVantageUnavailable) {
			m.opts.Logger.Warn("relay probe could not run", "host_id", r.hostID, "vantage", r.vantage)
			continue
		}
		vantages := states[r.hostID].vantages
		if vantages[r.vantage] == nil {
			vantages[r.vantage] = &HostHealth{HostID: r.hostID, ProbeVantage: r.vantage, IsHealthy: true}
		}
		vantages[r.vantage].record(r.rtt, r.err, now)
	}

	changed := false
	for _, pool := range pools {
		if m.updatePool(pool, now) {
			changed = true
		}
	}
	return changed
}

// decisive returns the health that counts for a relay: the regional one while it is
// recent, else that of the master. It is nil if there is no result yet. It requires
// m.mu to be held.
func (m *Monitor) decisive(state *relayState, now time.Time) *HostHealth {
	regional := state.vantages[VantageRegional]
	if regional != nil && now.Sub(regional.CheckedAt) <= staleRounds*m.opts.Interval {
		return regional
	}
	return state.vantages[VantageMaster]
}

// updatePool moves the relays of one pool to their new phases and reports whether any
// changed. It requires m.mu to be held.
func (m *Monitor) updatePool(pool []Relay, now time.Time) bool {
	unhealthy := make(map[string]bool)
	proven := false // some relay is healthy and has succeeded at least once
	for _, relay := range pool {
		health := m.decisive(m.states[relay.Host.ID], now)
		switch {
		case health == nil: // not probed yet: usable, but no proof
		case !health.IsHealthy:
			unhealthy[relay.Host.ID] = true
		case health.LastRTTMs != nil:
			proven = true
		}
	}

	next := make(map[string]phase, len(pool))
	inService := 0
	for _, relay := range pool {
		id := relay.Host.ID
		switch {
		case !unhealthy[id]:
			next[id] = phaseActive
		case proven || m.states[id].phase == phaseDisabled:
			next[id] = phaseDisabled
		default:
			// Circuit breaker: nothing is proven to work, so keep what is in service.
			next[id] = phaseHeld
		}
		if next[id] != phaseDisabled {
			inService++
		}
	}
	changed := false
	for _, relay := range pool {
		id := relay.Host.ID
		if inService == 0 {
			// The relay that was in service has been deleted. Bring the others back
			// rather than leave users with none.
			next[id] = phaseHeld
		}
		state := m.states[id]
		if state.phase != next[id] {
			state.phase = next[id]
			state.unsent = transition(relay, next[id], now)
			changed = true
		}
	}
	return changed
}

// transition returns the notification for a relay that entered a phase.
func transition(relay Relay, to phase, now time.Time) *ports.Notification {
	n := &ports.Notification{At: now}
	name := fmt.Sprintf("Relay %q (%s)", relay.Host.Name, relay.Host.Domain)
	switch to {
	case phaseActive:
		n.Event, n.Severity = EventRelayRecovered, ports.SeverityInfo
		n.Message = name + " is healthy again."
	case phaseHeld:
		n.Event, n.Severity = EventRelayLast, ports.SeverityCritical
		n.Message = name + " fails its probes, but no other relay in its pool is proven to work. " +
			"It stays in subscriptions. Replace the relay and swap its IP address."
	case phaseDisabled:
		n.Event, n.Severity = EventRelayDown, ports.SeverityWarning
		n.Message = name + " fails its probes and was removed from subscriptions."
	}
	return n
}

// sendTransitions delivers the pending notifications in the order of the source. It
// requires m.round to be held, but not m.mu, because a Notifier may be slow.
func (m *Monitor) sendTransitions(ctx context.Context, relays []Relay) {
	for _, relay := range relays {
		m.mu.Lock()
		// Only rounds write states, and this one holds m.round, so the entry exists and
		// stays the same after unlocking.
		state := m.states[relay.Host.ID]
		unsent := state.unsent
		m.mu.Unlock()
		if unsent == nil || !m.notify(ctx, *unsent) {
			continue // after a failure it stays marked, so the next round tries again
		}
		m.mu.Lock()
		state.unsent = nil
		m.mu.Unlock()
	}
}

// notify logs and delivers a notification and reports whether it was accepted.
func (m *Monitor) notify(ctx context.Context, n ports.Notification) bool {
	level := slog.LevelInfo
	switch n.Severity {
	case ports.SeverityWarning:
		level = slog.LevelWarn
	case ports.SeverityCritical:
		level = slog.LevelError
	}
	m.opts.Logger.Log(ctx, level, n.Message, "event", n.Event)
	if m.opts.Notifier == nil {
		return true
	}
	if err := m.opts.Notifier.Notify(ctx, n); err != nil {
		m.opts.Logger.Error("deliver notification, will retry", "event", n.Event, "error", err)
		return false
	}
	return true
}

// checkEgress sends at most one alert per relay node and UTC day. It requires m.round to
// be held.
func (m *Monitor) checkEgress(ctx context.Context, relays []Relay) {
	if m.opts.Metrics == nil {
		return
	}
	now := m.now().UTC()
	day := now.Format(time.DateOnly)
	checked := make(map[string]bool)
	for _, relay := range relays {
		// Several hosts can share a node, whose traffic counts once.
		if relay.NodeID == "" || relay.DailyEgressAlertGB <= 0 || checked[relay.NodeID] {
			continue
		}
		checked[relay.NodeID] = true
		if m.egressDay[relay.NodeID] == day {
			continue
		}
		sent, err := m.opts.Metrics.DailyEgressBytes(ctx, relay.NodeID)
		if err != nil {
			m.opts.Logger.Warn("read relay egress", "node_id", relay.NodeID, "error", err)
			continue
		}
		// Dividing instead of multiplying the threshold rules out an overflow.
		if sent/bytesPerGB < int64(relay.DailyEgressAlertGB) {
			continue
		}
		if m.notify(ctx, ports.Notification{
			Event: EventEgressHigh, Severity: ports.SeverityWarning, At: now,
			Message: fmt.Sprintf("The node of relay %q has sent %d GB today, the alert threshold is %d GB.",
				relay.Host.Name, sent/bytesPerGB, relay.DailyEgressAlertGB),
		}) {
			m.egressDay[relay.NodeID] = day
		}
	}
	for id := range m.egressDay {
		if !checked[id] {
			delete(m.egressDay, id) // the relay is gone, so do not keep its entry forever
		}
	}
}

// InService reports whether subscriptions should contain the host. Hosts the monitor
// does not know, such as direct hosts, are always in service.
func (m *Monitor) InService(hostID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.states[hostID]
	return state == nil || state.phase != phaseDisabled
}

// Snapshot returns the health of all probed hosts, sorted by host and vantage. The
// result is never nil.
func (m *Monitor) Snapshot() []HostHealth {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]HostHealth, 0, len(m.states)*len(m.probers))
	for _, state := range m.states {
		for _, health := range state.vantages {
			h := *health
			h.InService = state.phase != phaseDisabled
			h.KeptByBreaker = state.phase == phaseHeld
			out = append(out, h)
		}
	}
	slices.SortFunc(out, func(a, b HostHealth) int {
		return cmp.Or(cmp.Compare(a.HostID, b.HostID), cmp.Compare(a.ProbeVantage, b.ProbeVantage))
	})
	return out
}
