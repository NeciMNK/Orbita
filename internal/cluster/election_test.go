package cluster

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NeciMNK/orbita/internal/ports"
)

type fakeNotifier struct {
	mu   sync.Mutex
	sent []ports.Notification
	err  error
}

func (f *fakeNotifier) Notify(_ context.Context, n ports.Notification) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.sent = append(f.sent, n)
	return nil
}

// harness runs a coordinator on a manual clock, so that no test has to wait.
type harness struct {
	t *testing.T
	*Coordinator
	clock    time.Time
	notifier *fakeNotifier
}

// newHarness registers m1 (priority 10), m2 (20), m3 (30) and the witness w, whose
// priority 0 would win every election.
func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{t: t, clock: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC), notifier: &fakeNotifier{}}
	h.Coordinator = NewCoordinator(Options{Notifier: h.notifier, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	h.now = func() time.Time { return h.clock }
	for _, m := range []MasterNode{
		{ID: "m3", Name: "m3", Priority: 30}, {ID: "m1", Name: "m1", Priority: 10},
		{ID: "w", Name: "w", Role: RoleWitness}, {ID: "m2", Name: "m2", Priority: 20},
	} {
		if err := h.Register(m); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

// beat sends heartbeats without passing time and checks the leader.
func (h *harness) beat(want string, alive ...string) {
	h.t.Helper()
	for _, id := range alive {
		if err := h.Heartbeat(id, 0); err != nil {
			h.t.Fatal(err)
		}
	}
	if got := h.Evaluate(); got != want {
		h.t.Fatalf("after %v: got leader %q, want %q", h.clock.Format(time.TimeOnly), got, want)
	}
	h.Deliver(context.Background())
}

// run passes time in steps of a second, with heartbeats of the masters that are alive.
// The leader must be want at every step.
func (h *harness) run(d time.Duration, want string, alive ...string) {
	h.t.Helper()
	for range int(d / time.Second) {
		h.clock = h.clock.Add(time.Second)
		h.beat(want, alive...)
	}
}

func (h *harness) wantEvents(want ...string) {
	h.t.Helper()
	var got []string
	for _, n := range h.notifier.sent {
		got = append(got, n.Event+"/"+string(n.Severity))
	}
	if !slices.Equal(got, want) {
		h.t.Errorf("got events %v, want %v", got, want)
	}
	h.notifier.sent = nil
}

func TestPriorityElection(t *testing.T) {
	h := newHarness(t)
	h.beat("") // nobody has reported yet
	h.wantEvents()
	h.beat("m1", "m3", "m2", "m1", "w")
	h.wantEvents("master.failover/info")

	var got []string
	for _, m := range h.Masters() {
		got = append(got, m.ID+"/"+string(m.Role))
		if !m.Healthy || m.LastHeartbeatAt == nil {
			t.Errorf("unexpected state: %+v", m)
		}
	}
	if want := []string{"m1/leader", "m2/standby", "m3/standby", "w/witness"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestEqualPriorityIsDecidedByID(t *testing.T) {
	for range 20 { // map iteration order is random
		h := newHarness(t)
		for _, id := range []string{"m1", "m2", "m3"} {
			if err := h.Register(MasterNode{ID: id, Name: id, Priority: 5}); err != nil {
				t.Fatal(err)
			}
		}
		h.beat("m1", "m3", "m2", "m1")
	}
	h := newHarness(t)
	if err := h.Register(MasterNode{ID: "m1", Name: "m1", Priority: 20}); err != nil {
		t.Fatal(err)
	}
	h.beat("m2", "m2")
	h.run(5*time.Minute, "m2", "m1", "m2") // equal priority is no reason to change
}

func TestFailoverAndFailback(t *testing.T) {
	h := newHarness(t)
	h.beat("m1", "m1", "m2", "m3", "w")
	h.wantEvents("master.failover/info")

	// m1 stops. Its lease is valid for 20 seconds after the last heartbeat.
	h.run(DefaultLeaseTTL-time.Second, "m1", "m2", "m3", "w")
	h.wantEvents()
	h.run(time.Second, "m2", "m2", "m3", "w")
	if n := h.notifier.sent; len(n) != 1 || !strings.Contains(n[0].Message, `"m1"`) || !strings.Contains(n[0].Message, `"m2"`) {
		t.Errorf("unexpected alert: %+v", n)
	}
	h.wantEvents("master.failover/critical")
	h.run(time.Minute, "m2", "m2", "m3", "w")

	// m1 returns and must be stable for 30 seconds, counted from its first heartbeat.
	h.run(time.Second, "m2", "m1", "m2", "m3")
	h.run(DefaultFailbackDelay-time.Second, "m2", "m1", "m2", "m3")
	h.wantEvents()
	h.run(time.Second, "m1", "m1", "m2", "m3")
	h.wantEvents("master.failback/info")
	h.run(time.Minute, "m1", "m1", "m2", "m3")
	h.wantEvents()
}

func TestFailbackWindowRestarts(t *testing.T) {
	h := newHarness(t)
	h.beat("m2", "m2")
	h.run(25*time.Second, "m2", "m1", "m2")
	h.run(DefaultLeaseTTL, "m2", "m2")           // m1 is gone long enough to lose its lease
	h.run(DefaultFailbackDelay, "m2", "m1", "m2") // the 25 seconds from before do not count
	h.run(time.Second, "m1", "m1", "m2")
}

func TestFailoverDuringFailbackWindow(t *testing.T) {
	h := newHarness(t)
	h.beat("m2", "m2")
	// m2 fails while m1 is still in its window. Any healthy master beats an outage.
	h.run(DefaultLeaseTTL-time.Second, "m2", "m1")
	h.run(time.Second, "m1", "m1")
}

func TestWitnessNeverLeads(t *testing.T) {
	h := newHarness(t)
	h.run(5*time.Minute, "", "w")
	h.beat("m3", "m3", "w")
	h.wantEvents("master.failover/info")
	h.run(DefaultLeaseTTL-time.Second, "m3", "w")
	h.run(time.Minute, "", "w")
	h.wantEvents("master.no_leader/critical") // once, not at every evaluation
	if _, err := h.TransferLeadership("w"); !errors.Is(err, ErrNotEligible) {
		t.Errorf("transfer to the witness: %v", err)
	}
	if _, err := h.TransferLeadership(""); !errors.Is(err, ErrNotEligible) {
		t.Errorf("step-down with only a witness: %v", err)
	}
	h.beat("m2", "m2")

	// A leader that is reconfigured as witness must give up its role.
	if err := h.Register(MasterNode{ID: "m2", Name: "m2", Role: RoleWitness}); err != nil {
		t.Fatal(err)
	}
	h.beat("m3", "m3", "m2")
}

func TestTransferLeadership(t *testing.T) {
	h := newHarness(t)
	h.beat("m1", "m1", "m2")
	h.wantEvents("master.failover/info")
	for id, want := range map[string]error{"nope": ErrNotFound, "m1": ErrNotEligible, "m3": ErrNotEligible, "w": ErrNotEligible} {
		if _, err := h.TransferLeadership(id); !errors.Is(err, want) {
			t.Errorf("transfer to %s: got %v, want %v", id, err, want)
		}
	}
	h.beat("m1")

	got, err := h.TransferLeadership("m2")
	if err != nil || got.ID != "m2" || got.Role != RoleLeader {
		t.Fatalf("got %+v (%v)", got, err)
	}
	// The healthy m1 has the better priority, but the admin's decision stands.
	h.run(5*time.Minute, "m2", "m1", "m2")
	h.wantEvents("master.transfer/info")

	// The decision ends with a failure of m2: failover, and later no return to it.
	h.run(DefaultLeaseTTL-time.Second, "m2", "m1")
	h.run(time.Second, "m1", "m1")
	h.run(5*time.Minute, "m1", "m1", "m2")
	h.wantEvents("master.failover/critical")
}

func TestStepDown(t *testing.T) {
	h := newHarness(t)
	h.beat("m1", "m1", "m2", "m3", "w")
	if got, err := h.TransferLeadership(""); err != nil || got.ID != "m2" {
		t.Fatalf("got %+v (%v)", got, err)
	}
	if got, err := h.TransferLeadership("m1"); err != nil || got.ID != "m1" {
		t.Fatalf("transfer back: got %+v (%v)", got, err)
	}
}

func TestFailedNotificationIsRetried(t *testing.T) {
	h := newHarness(t)
	h.notifier.err = errors.New("offline")
	h.beat("m1", "m1")
	h.wantEvents()
	h.notifier.err = nil
	h.beat("m1", "m1")
	h.beat("m1", "m1")
	h.wantEvents("master.failover/info")
}

func TestRegisterAndHeartbeat(t *testing.T) {
	c := NewCoordinator(Options{})
	if got := c.Masters(); got == nil || len(got) != 0 {
		t.Errorf("got %v, want an empty list that is not nil", got)
	}
	for _, m := range []MasterNode{{Name: "a"}, {ID: "a"}, {ID: "a", Name: "a", Priority: -1}, {ID: "a", Name: "a", Role: "boss"}} {
		if err := c.Register(m); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: got %v", m, err)
		}
	}
	if err := c.Heartbeat("a", 0); !errors.Is(err, ErrNotFound) {
		t.Errorf("heartbeat of an unknown master: %v", err)
	}
	if err := c.Register(MasterNode{ID: "a", Name: "a", Role: RoleLeader, Healthy: true}); err != nil {
		t.Fatal(err)
	}
	if m := c.Masters()[0]; m.Role != RoleStandby || m.Healthy || m.LastHeartbeatAt != nil {
		t.Errorf("a master may not declare itself leader or healthy: %+v", m)
	}
	for lag, want := range map[int64]int64{250: 250, -5: 0} {
		if err := c.Heartbeat("a", lag); err != nil || c.Masters()[0].ReplicationLagMs != want {
			t.Errorf("lag %d: got %+v (%v)", lag, c.Masters()[0], err)
		}
	}
}

// TestRun uses the real clock with short intervals.
func TestRun(t *testing.T) {
	notifier := &fakeNotifier{}
	c := NewCoordinator(Options{
		LeaseTTL: 250 * time.Millisecond, FailbackDelay: 50 * time.Millisecond, Notifier: notifier,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	for i, id := range []string{"primary", "local"} {
		if err := c.Register(MasterNode{ID: id, Name: id, Priority: i}); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Heartbeat("primary", 0); err != nil { // once, then it is gone
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); c.Run(ctx, "local") }()

	deadline := time.Now().Add(10 * time.Second)
	for {
		masters := c.Masters()
		if masters[1].Role == RoleLeader {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no failover: %+v", masters)
		}
		time.Sleep(5 * time.Millisecond)
	}
	stop()
	<-done
	notifier.mu.Lock()
	defer notifier.mu.Unlock()
	if len(notifier.sent) == 0 || notifier.sent[len(notifier.sent)-1].Event != EventFailover {
		t.Errorf("unexpected events: %+v", notifier.sent)
	}
}
