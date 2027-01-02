package api

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/NeciMNK/orbita/internal/routing"
)

func TestCascadeCyclesAreRejected(t *testing.T) {
	a := newRoutingAPI(t)
	n := make(map[string]string)
	for _, name := range []string{"a", "b", "c", "d"} {
		n[name] = fmt.Sprintf("%q", a.addNode(name, "AA"))
	}
	body := func(name, entry, exits string) string {
		return fmt.Sprintf(`{"name":%q,"entry_node_id":%s,"exit_node_ids":[%s]}`, name, entry, exits)
	}
	create := func(name, entry, exits string) routing.Cascade {
		t.Helper()
		return call[routing.Cascade](a.testAPI, "POST", "/cascades", body(name, entry, exits), http.StatusCreated)
	}
	refuse := func(name, entry, exits string) {
		t.Helper()
		rec := a.do("POST", "/cascades", body(name, entry, exits))
		if got := decode[map[string]string](t, rec)["error"]; rec.Code != http.StatusBadRequest || got != "cascade would create a routing cycle" {
			t.Errorf("%s: got %d %q", name, rec.Code, got)
		}
	}
	first := create("a-b", n["a"], n["b"])
	refuse("two nodes", n["b"], n["a"])
	create("b-c", n["b"], n["c"])
	refuse("three nodes", n["c"], n["a"])
	refuse("one exit of several", n["c"], n["d"]+","+n["a"])
	if got := len(a.store.Cascades()); got != 2 {
		t.Errorf("a refused cascade was stored: %d cascades", got)
	}
	create("d-b-c", n["d"], n["b"]+","+n["c"]) // two ways to the same exit are no cycle
	// Without the first link, the refused cascade is fine.
	call[any](a.testAPI, "DELETE", "/cascades/"+first.ID, "", http.StatusOK)
	create("c-a", n["c"], n["a"])
}

// TestOldCyclesDoNotBlock covers a cycle that an older version has stored: the search must end
// and must not blame it on an unrelated cascade.
func TestOldCyclesDoNotBlock(t *testing.T) {
	old := []routing.Cascade{{EntryNodeID: "a", ExitNodeIDs: []string{"b"}}, {EntryNodeID: "b", ExitNodeIDs: []string{"a"}}}
	if closesCycle(old, "c", []string{"a"}) {
		t.Error("an unrelated cascade was refused")
	}
}
