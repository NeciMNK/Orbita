package shaper

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"time"
)

// DefaultPushInterval is the pause between two checks for changed speed caps. It bounds how
// long a user keeps a wrong speed after connecting or after a change of the plan. Checking is
// cheap, because the interface is only touched when something has changed.
const DefaultPushInterval = 5 * time.Second

// PlanSource returns the shaping that an interface should have now.
type PlanSource func(ctx context.Context) (Plan, error)

// Pusher keeps the shaping of one interface equal to the plan of a source. Its methods must
// not be called concurrently.
type Pusher struct {
	Source   PlanSource
	Runner   Runner
	Interval time.Duration // 0 selects DefaultPushInterval
	Logger   *slog.Logger  // defaults to slog.Default()

	applied [][]string // commands of the shaping in effect; nil if unknown
}

// Run pushes at once and then in every interval until ctx ends. The last shaping stays in
// effect, so that a restart of the process does not lift all limits for a moment.
func (p *Pusher) Run(ctx context.Context) {
	interval := p.Interval
	if interval <= 0 {
		interval = DefaultPushInterval
	}
	logger := p.Logger
	if logger == nil {
		logger = slog.Default()
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if _, err := p.Push(ctx); err != nil && ctx.Err() == nil {
			logger.Error("push speed caps, will retry", "error", err)
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}

// Push applies the current plan if it differs from the shaping in effect, and reports whether
// it did. Applying the same plan again would only interrupt the queues of all users.
func (p *Pusher) Push(ctx context.Context) (bool, error) {
	if p.Source == nil || p.Runner == nil {
		return false, errors.New("shaper: a pusher needs a source and a runner")
	}
	plan, err := p.Source(ctx)
	if err != nil {
		return false, err // keep the limits rather than lift them
	}
	commands, err := Commands(plan)
	if err != nil {
		return false, err
	}
	if reflect.DeepEqual(commands, p.applied) {
		return false, nil
	}
	p.applied = nil // after a failure the interface is unshaped, see Apply
	if err := Apply(ctx, p.Runner, plan); err != nil {
		return false, err
	}
	p.applied = commands
	return true, nil
}
