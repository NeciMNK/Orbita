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
	current Plan       // the plan behind applied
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
	problem := ""
	for {
		if _, err := p.Push(ctx); err == nil {
			problem = ""
		} else if ctx.Err() == nil && err.Error() != problem {
			// Once per problem: with an interval of seconds it would flood the log.
			problem = err.Error()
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
// it did. Applying the same plan again would only interrupt the queues of all users. A plan that
// limits nobody removes the shaping, and leaves an interface alone that this pusher never shaped.
func (p *Pusher) Push(ctx context.Context) (bool, error) {
	if p.Source == nil || p.Runner == nil {
		return false, errors.New("shaper: a pusher needs a source and a runner")
	}
	plan, err := p.Source(ctx)
	if err != nil {
		return false, err // keep the limits rather than lift them
	}
	if len(plan.Clients)+len(plan.Groups) == 0 {
		if p.applied == nil {
			return false, nil
		}
		return true, p.Clear(ctx)
	}
	commands, err := Commands(plan)
	if err != nil {
		return false, err
	}
	if reflect.DeepEqual(commands, p.applied) {
		return false, nil
	}
	if p.current.limitsUpload() && !plan.limitsUpload() {
		clearUpload(ctx, p.Runner, p.current.Interface) // Apply does not know the previous plan
	}
	p.applied, p.current = nil, Plan{} // after a failure the interface is unshaped, see Apply
	if err := Apply(ctx, p.Runner, plan); err != nil {
		return false, err
	}
	p.applied, p.current = commands, plan
	return true, nil
}

// Clear removes the shaping that this pusher has applied, if any. It is meant for the time after
// Run, when nobody is served anymore.
func (p *Pusher) Clear(ctx context.Context) error {
	if p.applied == nil {
		return nil
	}
	plan := p.current
	// Forgotten even after an error: tc refuses to delete only what is gone already.
	p.applied, p.current = nil, Plan{}
	if plan.limitsUpload() {
		clearUpload(ctx, p.Runner, plan.Interface)
	}
	return Clear(ctx, p.Runner, plan.Interface)
}
