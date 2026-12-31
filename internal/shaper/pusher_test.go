package shaper

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestGroupFloatingCap(t *testing.T) {
	p := testPlan()
	p.Groups[0] = GroupSpeedLimit{GroupID: p.Groups[0].GroupID, GuaranteedMbps: 50, FloatingCapMbps: 5000}
	commands, err := Commands(p)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(commands, func(args []string) bool {
		return strings.HasSuffix(strings.Join(args, " "), "classid 1:2 htb rate 50mbit ceil 1000mbit")
	}) {
		t.Errorf("no class with the guaranteed rate and the capped ceiling in %v", commands)
	}
	for _, g := range []GroupSpeedLimit{{FloatingCapMbps: 0}, {GuaranteedMbps: 5, FloatingCapMbps: 4}, {GuaranteedMbps: -1, FloatingCapMbps: 4}, {FloatingCapMbps: MaxMbps + 1}} {
		if g.Validate() == nil {
			t.Errorf("%+v was accepted", g)
		}
	}
}

// countingRunner counts commands and can fail.
type countingRunner struct {
	runs int
	err  error
}

func (r *countingRunner) Run(context.Context, string, ...string) error {
	r.runs++
	return r.err
}

func TestPusherOnlyAppliesChanges(t *testing.T) {
	plan, runner := testPlan(), &countingRunner{}
	p := &Pusher{Runner: runner, Source: func(context.Context) (Plan, error) { return plan, nil }}
	push := func(want bool) {
		t.Helper()
		before := runner.runs
		changed, _ := p.Push(context.Background())
		if changed != want || !want && runner.err == nil && runner.runs != before {
			t.Errorf("changed %v with %d commands, want %v", changed, runner.runs-before, want)
		}
	}
	push(true)
	push(false)
	plan.LinkMbps = 500
	runner.err = errors.New("tc failed")
	push(false)
	runner.err = nil
	push(true) // a failed change is repeated
	push(false)
}

func TestPusherInterval(t *testing.T) {
	if DefaultPushInterval != 5*time.Second {
		t.Errorf("got %v", DefaultPushInterval)
	}
	calls := make(chan struct{}, 100)
	p := &Pusher{Runner: &countingRunner{}, Interval: time.Millisecond, Source: func(context.Context) (Plan, error) {
		calls <- struct{}{}
		return testPlan(), nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); p.Run(ctx) }()
	<-calls
	<-calls
	cancel()
	<-done
}
