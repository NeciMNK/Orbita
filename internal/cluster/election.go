package cluster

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
)

const (
	// DefaultLeaseTTL is how long a master counts as healthy after a heartbeat, and thus
	// roughly the duration of a failover.
	DefaultLeaseTTL = 20 * time.Second
	// DefaultFailbackDelay is how long a preferred master must be healthy without
	// interruption before it leads again. Each change interrupts the users of the panel, so
	// a master that comes and goes must not cause one every time.
	DefaultFailbackDelay = 30 * time.Second

	// evaluationsPerLease lets several heartbeats fail before the lease ends.
	evaluationsPerLease = 5
)

// Events sent through ports.Notifier.
const (
	// EventFailover means that another master took over from one that failed.
	EventFailover = "master.failover"
	// EventFailback means that a preferred master has taken over again.
	EventFailback = "master.failback"
	// EventTransfer means that an admin has chosen another leader.
	EventTransfer = "master.transfer"
	// EventNoLeader means that no master is able to lead.
	EventNoLeader = "master.no_leader"
)

// Errors returned by Coordinator, to be tested with errors.Is.
var (
	// ErrInvalid means that a master cannot be registered; the message says why.
	ErrInvalid = errors.New("invalid master")
	// ErrNotFound means that the master is not registered.
	ErrNotFound = errors.New("master not found")
	// ErrNotEligible means that the master cannot lead now; the message says why.
	ErrNotEligible = errors.New("master cannot lead")
	// ErrOffline means that a change needs all masters online; the message names the others.
	ErrOffline = errors.New("all master panels must be online")
	// ErrNameTaken means that another master has the name.
	ErrNameTaken = errors.New("another master has this name")
	// ErrIsLeader means that the leader cannot be removed.
	ErrIsLeader = errors.New("the leader cannot be removed; transfer the leadership first")
)

// Role is the part that a master plays in the cluster.
type Role string

// Master roles. Leader and standby are assigned by the election. A witness only gives
// etcd its third vote, has no database, and stays a witness.
const (
	RoleLeader  Role = "leader"
	RoleStandby Role = "standby"
	RoleWitness Role = "witness"
)

// MasterNode is a member of the cluster.
type MasterNode struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Address  string `json:"address"`  // for display, may be empty
	Priority int    `json:"priority"` // the lowest number is preferred
	Role     Role   `json:"role"`
	// ReplicationLagMs is how far the database is behind the primary, as last reported.
	ReplicationLagMs int64      `json:"replication_lag_ms"`
	LastHeartbeatAt  *time.Time `json:"last_heartbeat_at"` // nil means never
	Healthy          bool       `json:"healthy"`
}

// member is the coordinator's record of a master.
type member struct {
	id, name, address string
	priority          int
	witness           bool
	lagMs             int64
	lastSeen          time.Time // zero means never
	// healthySince is the first heartbeat after the last interruption.
	healthySince time.Time
}

// Options configures a Coordinator. The zero value is usable.
type Options struct {
	LeaseTTL      time.Duration  // default DefaultLeaseTTL
	FailbackDelay time.Duration  // default DefaultFailbackDelay
	Notifier      ports.Notifier // may be nil; events are always logged
	Logger        *slog.Logger   // defaults to slog.Default()
}

// Coordinator elects the leader among the registered masters. It is safe for concurrent
// use.
//
// State transitions of the leadership:
//   - none -> master: the best healthy master, at once.
//   - master -> other master: failover once its lease has expired; failback once a
//     preferred master has been healthy for FailbackDelay; or TransferLeadership.
//   - master -> none: its lease has expired and no other master is healthy.
type Coordinator struct {
	opts Options
	now  func() time.Time

	// mu guards everything below. It is never held while calling the notifier, which may
	// be slow.
	mu      sync.Mutex
	members map[string]*member
	leader  string // member ID; empty means none
	// pinned is set while the leader was chosen by an admin. It suppresses failback, which
	// would otherwise undo the transfer 30 seconds later. The pin ends when the leader
	// fails.
	pinned bool
	// unsent is the latest announcement until it is delivered. A newer one replaces it:
	// the operator needs the present state, not the history.
	unsent *ports.Notification
}

// NewCoordinator returns a coordinator without masters.
func NewCoordinator(opts Options) *Coordinator {
	if opts.LeaseTTL <= 0 {
		opts.LeaseTTL = DefaultLeaseTTL
	}
	if opts.FailbackDelay <= 0 {
		opts.FailbackDelay = DefaultFailbackDelay
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &Coordinator{opts: opts, now: time.Now, members: make(map[string]*member)}
}

// Register adds a master or updates its name, address, priority and witness role. Only
// ID, Name, Address, Priority and Role are used; any role but witness means standby. The
// master takes part in elections after its first Heartbeat.
func (c *Coordinator) Register(m MasterNode) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.register(m)
}

// register requires c.mu to be held.
func (c *Coordinator) register(m MasterNode) error {
	switch {
	case m.ID == "" || m.Name == "":
		return fmt.Errorf("%w: id and name are required", ErrInvalid)
	case m.Priority < 0:
		return fmt.Errorf("%w: priority must not be negative", ErrInvalid)
	case m.Role != "" && m.Role != RoleLeader && m.Role != RoleStandby && m.Role != RoleWitness:
		return fmt.Errorf("%w: unknown role %q", ErrInvalid, m.Role)
	}
	known := c.members[m.ID]
	if known == nil {
		known = &member{id: m.ID}
		c.members[m.ID] = known
	}
	known.name, known.address, known.priority = m.Name, m.Address, m.Priority
	known.witness = m.Role == RoleWitness
	return nil
}

// Heartbeat renews the lease of a master and stores its replication lag.
func (c *Coordinator) Heartbeat(id string, replicationLagMs int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.members[id]
	if m == nil {
		return ErrNotFound
	}
	now := c.now()
	if !c.healthy(m, now) {
		m.healthySince = now // back after an interruption, so the stability window restarts
	}
	m.lastSeen, m.lagMs = now, max(replicationLagMs, 0)
	return nil
}

// healthy requires c.mu to be held.
func (c *Coordinator) healthy(m *member, now time.Time) bool {
	return !m.lastSeen.IsZero() && now.Sub(m.lastSeen) < c.opts.LeaseTTL
}

// compare orders masters by preference. The ID decides between equal priorities, so
// that every evaluation of the same state has the same result.
func compare(a, b *member) int {
	return cmp.Or(cmp.Compare(a.priority, b.priority), strings.Compare(a.id, b.id))
}

// best returns the preferred healthy master that satisfies accept, or nil. This is the
// only place that selects leaders, hence the only one that must exclude witnesses. It
// requires c.mu to be held.
func (c *Coordinator) best(now time.Time, accept func(*member) bool) *member {
	var best *member
	for _, m := range c.members {
		if m.witness || !c.healthy(m, now) || !accept(m) {
			continue
		}
		if best == nil || compare(m, best) < 0 {
			best = m
		}
	}
	return best
}

// Evaluate applies failover and failback and returns the ID of the leader, or "" if
// there is none. Announcements are only queued; call Deliver afterwards.
func (c *Coordinator) Evaluate() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	current := c.members[c.leader] // nil without a leader

	if current != nil && !current.witness && c.healthy(current, now) {
		if c.pinned {
			return c.leader
		}
		// Only a strictly better priority justifies an interruption. The window ends at the
		// last heartbeat instead of now, or a master that has just gone silent would complete
		// it on the rest of its lease and take over while being down.
		preferred := c.best(now, func(m *member) bool {
			return m.priority < current.priority && m.lastSeen.Sub(m.healthySince) >= c.opts.FailbackDelay
		})
		if preferred != nil {
			c.leader = preferred.id
			c.announce(EventFailback, ports.SeverityInfo, now,
				"Master %q is stable again and has taken over from %q.", preferred.name, current.name)
		}
		return c.leader
	}

	next := c.best(now, func(*member) bool { return true })
	c.pinned = false
	switch {
	case next == nil && current != nil:
		c.leader = ""
		c.announce(EventNoLeader, ports.SeverityCritical, now,
			"Master %q has failed and no other master is able to lead.", current.name)
	case next == nil: // still nobody, which was announced before
	case current != nil:
		c.leader = next.id
		c.announce(EventFailover, ports.SeverityCritical, now,
			"Master %q has failed. %q has taken over.", current.name, next.name)
	default:
		// The first election, or the end of a complete outage. After an outage this replaces
		// a no_leader announcement that was not delivered yet, which is outdated by now.
		c.leader = next.id
		c.announce(EventFailover, ports.SeverityInfo, now, "Master %q is now the leader.", next.name)
	}
	return c.leader
}

// announce queues a notification. It requires c.mu to be held.
func (c *Coordinator) announce(event string, severity ports.Severity, now time.Time, format string, args ...any) {
	c.unsent = &ports.Notification{Event: event, Severity: severity, Message: fmt.Sprintf(format, args...), At: now.UTC()}
}

// TransferLeadership makes a healthy standby the leader and returns it. An empty targetID
// means that the leader steps down in favor of the best standby. The new leader keeps
// its position regardless of priorities until it fails or leadership is transferred
// again.
func (c *Coordinator) TransferLeadership(targetID string) (MasterNode, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	target := c.members[targetID]
	if targetID == "" {
		target = c.best(now, func(m *member) bool { return m.id != c.leader })
		if target == nil {
			return MasterNode{}, fmt.Errorf("%w: there is no healthy standby", ErrNotEligible)
		}
	}
	switch {
	case target == nil:
		return MasterNode{}, ErrNotFound
	case target.witness:
		return MasterNode{}, fmt.Errorf("%w: it is a witness", ErrNotEligible)
	case target.id == c.leader:
		return MasterNode{}, fmt.Errorf("%w: it is the leader already", ErrNotEligible)
	case !c.healthy(target, now):
		return MasterNode{}, fmt.Errorf("%w: it is not healthy", ErrNotEligible)
	}
	c.leader, c.pinned = target.id, true
	c.announce(EventTransfer, ports.SeverityInfo, now, "Leadership was transferred to master %q.", target.name)
	return c.view(target, now), nil
}

// view returns the public form of a member. It requires c.mu to be held.
func (c *Coordinator) view(m *member, now time.Time) MasterNode {
	out := MasterNode{
		ID: m.id, Name: m.name, Address: m.address, Priority: m.priority, Role: RoleStandby,
		ReplicationLagMs: m.lagMs, Healthy: c.healthy(m, now),
	}
	switch {
	case m.witness:
		out.Role = RoleWitness
	case m.id == c.leader:
		out.Role = RoleLeader
	}
	if !m.lastSeen.IsZero() {
		lastSeen := m.lastSeen.UTC()
		out.LastHeartbeatAt = &lastSeen
	}
	return out
}

// Masters returns all masters in order of preference, witnesses last.
func (c *Coordinator) Masters() []MasterNode {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	out := make([]MasterNode, 0, len(c.members)) // never null in JSON
	for _, m := range c.members {
		out = append(out, c.view(m, now))
	}
	slices.SortFunc(out, func(a, b MasterNode) int {
		if (a.Role == RoleWitness) != (b.Role == RoleWitness) {
			if b.Role == RoleWitness {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(a.Priority, b.Priority), strings.Compare(a.ID, b.ID))
	})
	return out
}

// Deliver sends the pending announcement, if any. After a failure the announcement stays
// pending for the next call.
func (c *Coordinator) Deliver(ctx context.Context) {
	c.mu.Lock()
	// Taking it out under the lock keeps two concurrent calls from sending it twice.
	n := c.unsent
	c.unsent = nil
	c.mu.Unlock()
	if n == nil {
		return
	}
	level := slog.LevelInfo
	if n.Severity == ports.SeverityCritical {
		level = slog.LevelError
	}
	c.opts.Logger.Log(ctx, level, n.Message, "event", n.Event)
	if c.opts.Notifier == nil {
		return
	}
	if err := c.opts.Notifier.Notify(ctx, *n); err != nil {
		c.opts.Logger.Error("deliver notification, will retry", "event", n.Event, "error", err)
		c.mu.Lock()
		if c.unsent == nil { // else a newer one has made this one obsolete
			c.unsent = n
		}
		c.mu.Unlock()
	}
}

// Run sends the heartbeats of the local master and evaluates the election until ctx
// ends. Heartbeats of other masters must arrive through Heartbeat.
func (c *Coordinator) Run(ctx context.Context, localID string) {
	ticker := time.NewTicker(max(c.opts.LeaseTTL/evaluationsPerLease, time.Millisecond))
	defer ticker.Stop()
	for {
		// The panel has no replica of its own to measure, so its lag is 0.
		if err := c.Heartbeat(localID, 0); err != nil {
			c.opts.Logger.Error("local master heartbeat", "error", err)
		}
		c.Evaluate()
		c.Deliver(ctx)
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}
