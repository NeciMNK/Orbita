package alerts

import (
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/NeciMNK/orbita/internal/ports"
	"github.com/NeciMNK/orbita/internal/shaper"
)

// Alert is one message about a node.
type Alert struct {
	Event    Event
	Severity ports.Severity
	NodeID   string
	NodeName string
	Message  string
	At       time.Time
}

// NodeSample is the state of a node at one moment.
type NodeSample struct {
	ID, Name               string
	Reporting              bool // false while the values below are unknown
	CPUPercent, RAMPercent float64
}

const (
	// maxSpeedHistory is what shaper.DetectSpeedDrop looks at, and one more for the latest.
	maxSpeedHistory = 11
	// recheckPatience is how long after the request a second speed test is still expected.
	// After that the first one is forgotten: an old measurement proves nothing.
	recheckPatience = 10 * time.Minute
)

// holdState tracks one threshold of one node.
//
// State transitions: quiet -> alerted when the value was at or above the threshold for the
// whole hold time, alerted -> quiet when it was below for as long. Without the second wait, a
// load that swings around the threshold would send an alert every few minutes.
type holdState struct {
	alerted bool
	since   time.Time // when the value crossed towards the other state; zero if it did not
}

// update applies a value and reports whether an alert is due.
func (s *holdState) update(high bool, hold time.Duration, now time.Time) bool {
	if high == s.alerted {
		s.since = time.Time{}
		return false
	}
	if s.since.IsZero() {
		s.since = now
	}
	if now.Sub(s.since) < hold {
		return false
	}
	s.alerted, s.since = high, time.Time{}
	return high
}

// speedState holds the speed tests of one node.
//
// State transitions: idle -> suspicious (slow result, recheck scheduled) -> asked (recheck
// requested) -> alerted if the next result is slow, too, else idle. alerted -> idle with the
// first normal result.
type speedState struct {
	history   []shaper.SpeedTestResult // normal results only, oldest first
	recheckAt time.Time                // zero if no recheck is scheduled
	asked     bool
	alerted   bool
	// slow counts the results in a row since the alert that were slow.
	slow int
}

type nodeState struct {
	cpu, ram holdState
	speed    speedState
}

// Engine applies the rules. It is safe for concurrent use. All methods return the resulting
// alerts instead of sending them, so no lock is held during a delivery.
type Engine struct {
	mu    sync.Mutex // guards nodes
	nodes map[string]*nodeState
}

// NewEngine returns an engine without any history.
func NewEngine() *Engine { return &Engine{nodes: make(map[string]*nodeState)} }

// node requires e.mu to be held.
func (e *Engine) node(id string) *nodeState {
	n := e.nodes[id]
	if n == nil {
		n = &nodeState{}
		e.nodes[id] = n
	}
	return n
}

// ObserveLoad checks the load of the nodes. Nodes that do not report keep their state: missing
// values prove neither a high nor a normal load.
func (e *Engine) ObserveLoad(config Config, samples []NodeSample, now time.Time) []Alert {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []Alert
	for _, s := range samples {
		n := e.node(s.ID)
		if !s.Reporting {
			// The time of the silence must not count as a time of high load.
			n.cpu.since, n.ram.since = time.Time{}, time.Time{}
			continue
		}
		t := config.thresholds(s.ID)
		hold := time.Duration(t.HoldSeconds) * time.Second
		check := func(state *holdState, event Event, what string, value, limit float64) {
			if state.update(limit > 0 && value >= limit, hold, now) {
				out = append(out, Alert{
					Event: event, Severity: ports.SeverityWarning, NodeID: s.ID, NodeName: s.Name, At: now.UTC(),
					Message: fmt.Sprintf("Node %q has a %s load of %.0f%%, the threshold is %.0f%%.", s.Name, what, value, limit),
				})
			}
		}
		check(&n.cpu, EventCPUHigh, "CPU", s.CPUPercent, t.CPUPercent)
		check(&n.ram, EventRAMHigh, "memory", s.RAMPercent, t.RAMPercent)
	}
	return out
}

// ObserveSpeed takes one speed test. A slow one only schedules a recheck, see DueRechecks;
// the alert follows if the next test is slow as well. A single slow test is usually caused by
// the test server or a short peak.
func (e *Engine) ObserveSpeed(config Config, nodeName string, result shaper.SpeedTestResult) []Alert {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := &e.node(result.NodeID).speed
	drop, slow := shaper.DetectSpeedDrop(s.history, result, config.SpeedDropPercent)
	if !slow {
		s.history = append(s.history, result)
		s.history = s.history[max(0, len(s.history)-maxSpeedHistory):]
		s.recheckAt, s.asked, s.alerted, s.slow = time.Time{}, false, false, 0
		return nil
	}
	switch {
	case s.alerted:
		if s.slow++; s.slow >= maxSpeedHistory {
			// The connection was changed for good. Learn its speed from now on, or a later drop
			// from the new level would never be noticed.
			*s = speedState{history: []shaper.SpeedTestResult{result}}
		}
		return nil
	case !s.asked:
		if s.recheckAt.IsZero() {
			s.recheckAt = result.MeasuredAt.Add(time.Duration(config.SpeedRecheckSeconds) * time.Second)
		}
		return nil
	}
	s.recheckAt, s.asked, s.alerted, s.slow = time.Time{}, false, true, 0
	n := drop.Notification(nodeName)
	return []Alert{{
		Event: EventSpeedDrop, Severity: n.Severity, NodeID: result.NodeID, NodeName: nodeName, Message: n.Message, At: n.At,
	}}
}

// DueRechecks returns the IDs of the nodes whose speed must be measured again now, each once.
func (e *Engine) DueRechecks(now time.Time) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for id, n := range e.nodes {
		s := &n.speed
		switch {
		case s.recheckAt.IsZero() || now.Before(s.recheckAt):
		case !s.asked:
			s.asked = true
			out = append(out, id)
		case now.Sub(s.recheckAt) > recheckPatience:
			s.recheckAt, s.asked = time.Time{}, false
		}
	}
	slices.Sort(out)
	return out
}

// Reachability returns the alert for a node that went down, came back or is only reachable by
// its peers. The hold time and the probes are the job of the caller.
func Reachability(event Event, nodeID, nodeName string, now time.Time) Alert {
	a := Alert{Event: event, NodeID: nodeID, NodeName: nodeName, At: now.UTC()}
	switch event {
	case EventNodeDown:
		a.Severity = ports.SeverityCritical
		a.Message = fmt.Sprintf("Node %q is down. It does not report, and no other node reaches it.", nodeName)
	case EventNodeIsolated:
		a.Severity = ports.SeverityWarning
		a.Message = fmt.Sprintf("Node %q does not report, but other nodes still reach it. Check its agent and its connection to the master.", nodeName)
	default:
		a.Severity = ports.SeverityInfo
		a.Message = fmt.Sprintf("Node %q is back.", nodeName)
	}
	return a
}
