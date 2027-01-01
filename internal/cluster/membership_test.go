package cluster

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestChangesNeedAllMastersOnline(t *testing.T) {
	h := newHarness(t)
	h.beat("m1", "m1", "m2", "w") // m3 never reports
	if err := h.Add(MasterNode{ID: "m4", Name: "m4"}); !errors.Is(err, ErrOffline) || !strings.Contains(err.Error(), "m3") {
		t.Errorf("add: got %v", err)
	}
	if _, err := h.SetPriority("m2", 5); !errors.Is(err, ErrOffline) {
		t.Errorf("priority: got %v", err)
	}

	h.beat("m1", "m3")
	if m, err := h.SetPriority("m2", 5); err != nil || m.Priority != 5 {
		t.Errorf("priority: got %+v, %v", m, err)
	}
	if _, err := h.SetPriority("w", 5); !errors.Is(err, ErrNotEligible) {
		t.Errorf("priority of a witness: got %v", err)
	}
	if _, err := h.SetPriority("nope", 5); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown master: got %v", err)
	}
	if err := h.Add(MasterNode{ID: "m4", Name: "M3"}); !errors.Is(err, ErrNameTaken) {
		t.Errorf("used name: got %v", err)
	}
	if err := h.Add(MasterNode{ID: "m4", Name: "m4", Priority: 40}); err != nil {
		t.Fatal(err)
	}
	// The new master has not reported yet, so the next change must wait for it.
	if err := h.Add(MasterNode{ID: "m5", Name: "m5"}); !errors.Is(err, ErrOffline) {
		t.Errorf("second add: got %v", err)
	}
	h.beat("m1", "m4")
	if _, err := h.SetPriority("m4", 50); err != nil {
		t.Error(err)
	}
	// The new priority of m2 takes effect after the usual delay.
	h.run(DefaultFailbackDelay-time.Second, "m1", "m1", "m2", "m3", "m4", "w")
	h.clock = h.clock.Add(time.Second)
	h.beat("m2", "m1", "m2", "m3", "m4", "w")
}

func TestRemove(t *testing.T) {
	h := newHarness(t)
	h.beat("m1", "m1", "m2")
	if _, err := h.Remove("m1"); !errors.Is(err, ErrIsLeader) {
		t.Errorf("leader: got %v", err)
	}
	if _, err := h.Remove("m2"); !errors.Is(err, ErrOffline) {
		t.Errorf("healthy master in a degraded cluster: got %v", err)
	}
	// Two lost masters must not keep each other in the cluster.
	for _, id := range []string{"m3", "w", "m2"} {
		if m, err := h.Remove(id); err != nil || m.ID != id {
			t.Errorf("%s: got %+v, %v", id, m, err)
		}
	}
	if _, err := h.Remove("m2"); !errors.Is(err, ErrNotFound) {
		t.Errorf("removed master: got %v", err)
	}
}

func TestMirror(t *testing.T) {
	h := newHarness(t)
	h.beat("m1", "m1")
	// The other panel has chosen m2, knows x and has removed the witness and m3.
	view := []MasterNode{
		{ID: "m1", Name: "renamed", Priority: 1, Role: RoleStandby, Healthy: true},
		{ID: "m2", Name: "m2", Priority: 20, Role: RoleLeader, Healthy: true},
		{ID: "x", Name: "x", Priority: 30, Role: RoleStandby},
	}
	h.Mirror("m1", view)
	h.beat("m2", "m1")
	got := h.Masters()
	if len(got) != 3 || got[0].Name != "renamed" || got[1].Role != RoleLeader || got[2].Healthy || got[2].LastHeartbeatAt != nil {
		t.Errorf("unexpected masters: %+v", got)
	}
	// Once the other panel is silent, this one takes over.
	h.clock = h.clock.Add(DefaultLeaseTTL)
	h.beat("m1", "m1")
}
