package nodecontrol

import (
	"errors"
	"slices"
	"testing"
	"time"
)

func TestNodeDomain(t *testing.T) {
	h := newTestHub(t, nil)
	node, err := h.RegisterNode(NodeSpec{Name: "a", Domain: "DE-1.Example.com", Address: "192.0.2.1"})
	if err != nil || node.Domain != "de-1.example.com" {
		t.Fatalf("unexpected node: %+v, %v", node, err)
	}
	for _, domain := range []string{"192.0.2.1", "localhost", "*.example.com", "a b.example.com"} {
		if _, err := h.RegisterNode(NodeSpec{Name: "b", Domain: domain}); !errors.Is(err, ErrInvalid) {
			t.Errorf("domain %q: %v", domain, err)
		}
	}
}

func TestCheckNode(t *testing.T) {
	h := newTestHub(t, nil)
	if spec, err := h.CheckNode(NodeSpec{Name: "a", CountryCode: "de"}); err != nil || spec.CountryCode != "DE" || spec.Role != RoleDirect {
		t.Errorf("unexpected spec: %+v, %v", spec, err)
	}
	if len(h.Nodes()) != 0 {
		t.Error("the check added a node")
	}
	if _, err := h.RegisterNode(NodeSpec{Name: "a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.CheckNode(NodeSpec{Name: "a"}); !errors.Is(err, ErrNameTaken) {
		t.Errorf("taken name: %v", err)
	}
	if _, err := h.CheckNode(NodeSpec{}); !errors.Is(err, ErrInvalid) {
		t.Errorf("missing name: %v", err)
	}
}

func TestHostNames(t *testing.T) {
	h := newTestHub(t, nil)
	if _, err := h.RegisterNode(NodeSpec{Name: "a", Domain: "a.example.com", Address: "a.example.net"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.CreateJoinToken("", NodeSpec{Name: "b", Domain: "b.example.com"}, time.Hour); err != nil {
		t.Fatal(err)
	}
	names := h.HostNames()
	for _, want := range []string{"a.example.com", "a.example.net", "b.example.com"} {
		if !slices.Contains(names, want) {
			t.Errorf("%s is missing in %v", want, names)
		}
	}
	h.clock.t = h.clock.t.Add(2 * time.Hour)
	if slices.Contains(h.HostNames(), "b.example.com") {
		t.Error("an expired token still holds its name")
	}
}
