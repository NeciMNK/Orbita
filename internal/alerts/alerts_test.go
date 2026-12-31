package alerts

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/NeciMNK/orbita/internal/ports"
	"github.com/NeciMNK/orbita/internal/shaper"
)

var start = time.Date(2030, 1, 15, 12, 0, 0, 0, time.UTC)

func TestLoadHold(t *testing.T) {
	config := DefaultConfig()
	config.Nodes["b"] = Thresholds{CPUPercent: 0, RAMPercent: 50, HoldSeconds: 10}
	e := NewEngine()
	now := start
	observe := func(seconds int, id string, cpu, ram float64, want ...Event) {
		t.Helper()
		now = now.Add(time.Duration(seconds) * time.Second)
		var got []Event
		for _, a := range e.ObserveLoad(config, []NodeSample{{ID: id, Name: id, Reporting: true, CPUPercent: cpu, RAMPercent: ram}}, now) {
			got = append(got, a.Event)
		}
		if !slices.Equal(got, want) {
			t.Errorf("at %v: got %v, want %v", now.Sub(start), got, want)
		}
	}
	observe(0, "a", 95, 10)
	observe(100, "a", 95, 10)
	observe(10, "a", 50, 10) // a dip restarts the time
	observe(10, "a", 95, 10)
	observe(119, "a", 95, 10)
	observe(1, "a", 95, 10, EventCPUHigh)
	observe(500, "a", 95, 10) // once
	observe(1, "a", 50, 10)
	observe(1, "a", 95, 10) // too short to count as recovered
	observe(200, "a", 95, 10)
	observe(1, "a", 50, 10)
	observe(120, "a", 50, 10)
	observe(1, "a", 95, 10)
	e.ObserveLoad(config, []NodeSample{{ID: "a"}}, now.Add(time.Minute)) // silence interrupts
	observe(120, "a", 95, 10)
	observe(120, "a", 95, 10, EventCPUHigh)

	observe(0, "b", 100, 60) // CPU alert is off, other limits
	observe(10, "b", 100, 60, EventRAMHigh)
}

func TestSpeedDropNeedsRecheck(t *testing.T) {
	config := DefaultConfig()
	e := NewEngine()
	now := start
	test := func(mbps float64) int {
		now = now.Add(time.Minute)
		return len(e.ObserveSpeed(config, "nl-1", shaper.SpeedTestResult{NodeID: "n", DownloadMbps: mbps, MeasuredAt: now}))
	}
	for range 5 {
		test(100)
	}
	if test(20) != 0 || len(e.DueRechecks(now)) != 0 {
		t.Error("alerted or rechecked at once")
	}
	if got := e.DueRechecks(now.Add(DefaultRecheckSeconds * time.Second)); !slices.Equal(got, []string{"n"}) {
		t.Errorf("got rechecks %v", got)
	}
	if got := e.DueRechecks(now.Add(2 * time.Minute)); len(got) != 0 {
		t.Error("asked twice")
	}
	if test(95) != 0 { // a false alarm
		t.Error("alerted after a normal recheck")
	}
	test(20)
	e.DueRechecks(now.Add(time.Minute))
	if test(25) != 1 {
		t.Error("the confirmed drop was not reported")
	}
	if test(20) != 0 {
		t.Error("reported twice")
	}
	test(100)
	test(20)
	e.DueRechecks(now.Add(time.Minute))
	e.DueRechecks(now.Add(time.Hour)) // the recheck never arrived
	if test(20) != 0 {
		t.Error("an outdated suspicion was confirmed")
	}
}

type fakeTargets struct {
	sent   []int64
	hooks  []string
	failed int64
}

func (f *fakeTargets) SendText(_ context.Context, id int64, _ string) error {
	if id == f.failed {
		return errors.New("blocked")
	}
	f.sent = append(f.sent, id)
	return nil
}

func (f *fakeTargets) Notify(_ context.Context, n ports.Notification) error {
	f.hooks = append(f.hooks, n.Event)
	return nil
}

func (f *fakeTargets) TelegramIDs(squads, users []string) []int64 {
	ids := map[string][]int64{"family": {10, 11}, "bob": {11}, "eve": {12}}
	var out []int64
	for _, id := range slices.Concat(squads, users) {
		out = append(out, ids[id]...)
	}
	return out
}

func TestRouting(t *testing.T) {
	f := &fakeTargets{failed: 1}
	r := Router{Webhooks: f, Messenger: f, Directory: f, AdminIDs: []int64{1, 2}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	config := DefaultConfig()
	config.Routes = []Route{
		{Events: []Event{EventNodeDown}, SquadIDs: []string{"family"}, UserIDs: []string{"bob"}},
		{Events: []Event{EventSpeedDrop}, UserIDs: []string{"eve"}},
	}
	r.Deliver(context.Background(), config, Reachability(EventNodeDown, "n", "nl-1", start))
	if !slices.Equal(f.sent, []int64{2, 10, 11}) || !slices.Equal(f.hooks, []string{"node.down"}) {
		t.Errorf("node.down: sent to %v, webhooks %v", f.sent, f.hooks)
	}
	f.sent = nil
	r.Deliver(context.Background(), config, Alert{Event: EventCPUHigh})
	if !slices.Equal(f.sent, []int64{2}) {
		t.Errorf("without a route only admins may get it, got %v", f.sent)
	}
}

func TestConfigNormalize(t *testing.T) {
	if _, err := DefaultConfig().Normalize(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Config){
		"CPU":       func(c *Config) { c.Default.CPUPercent = 101 },
		"NaN":       func(c *Config) { c.Default.RAMPercent = math.NaN() },
		"hold":      func(c *Config) { c.Nodes = map[string]Thresholds{"n": {HoldSeconds: -1}} },
		"drop":      func(c *Config) { c.SpeedDropPercent = 0 },
		"recheck":   func(c *Config) { c.SpeedRecheckSeconds = 0 },
		"event":     func(c *Config) { c.Routes = []Route{{Events: []Event{"x"}, UserIDs: []string{"u"}}} },
		"no target": func(c *Config) { c.Routes = []Route{{Events: []Event{EventNodeDown}}} },
		"no event":  func(c *Config) { c.Routes = []Route{{UserIDs: []string{"u"}}} },
	} {
		c := DefaultConfig()
		change(&c)
		if _, err := c.Normalize(); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
