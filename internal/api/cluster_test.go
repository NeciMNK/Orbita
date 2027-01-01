package api

import (
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/NeciMNK/orbita/internal/cluster"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/pki"
	"github.com/NeciMNK/orbita/internal/protocol"
)

// clusterAPI is an API whose coordinator can be changed by the test.
type clusterAPI struct {
	*authAPI
	masters *cluster.Coordinator
}

// newClusterAPI is newAuthAPI with a leader m1, a healthy standby m2 and a witness.
func newClusterAPI(t *testing.T) *clusterAPI {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	masters := cluster.NewCoordinator(cluster.Options{Logger: logger})
	for _, m := range []cluster.MasterNode{
		{ID: "m1", Name: "m1", Priority: 10}, {ID: "m2", Name: "m2", Priority: 20}, {ID: "w", Name: "w", Role: cluster.RoleWitness},
	} {
		if err := masters.Register(m); err != nil {
			t.Fatal(err)
		}
		if err := masters.Heartbeat(m.ID, 0); err != nil {
			t.Fatal(err)
		}
	}
	masters.Evaluate()
	ca, err := pki.NewCA("test")
	if err != nil {
		t.Fatal(err)
	}
	hub, err := nodecontrol.NewHub(nodecontrol.HubOptions{CA: ca, Drivers: protocol.NewRegistry()})
	if err != nil {
		t.Fatal(err)
	}
	a := newAuthAPI(t)
	a.handler = NewHandler(Options{Registry: protocol.NewRegistry(), Store: a.store, Nodes: hub, Cluster: masters, CA: ca, Logger: logger})
	return &clusterAPI{authAPI: a, masters: masters}
}

func TestClusterMasters(t *testing.T) {
	a := newClusterAPI(t)
	(&client{authAPI: a.authAPI, ip: "192.0.2.9"}).want("GET", "/cluster/masters", "", http.StatusUnauthorized)
	viewer := a.login("viewer")
	masters := decode[[]cluster.MasterNode](t, viewer.want("GET", "/cluster/masters", "", http.StatusOK))
	if len(masters) != 3 || masters[0].Role != cluster.RoleLeader || masters[1].Role != cluster.RoleStandby || masters[2].Role != cluster.RoleWitness {
		t.Errorf("unexpected masters: %+v", masters)
	}
	if topology := decode[nodecontrol.TopologySnapshot](t, viewer.want("GET", "/topology", "", http.StatusOK)); len(topology.ClusterMasters) != 3 {
		t.Errorf("unexpected topology: %+v", topology.ClusterMasters)
	}
}

func TestTransferIsForOwnersAndAudited(t *testing.T) {
	a := newClusterAPI(t)
	const body = `{"target_id":"m2"}`
	(&client{authAPI: a.authAPI, ip: "192.0.2.9"}).want("POST", "/cluster/transfer", body, http.StatusUnauthorized)
	for _, role := range []string{"viewer", "operator"} {
		a.login(role).want("POST", "/cluster/transfer", body, http.StatusForbidden)
	}
	owner := a.login("owner")
	owner.want("POST", "/cluster/transfer", `{}`, http.StatusBadRequest)
	owner.want("POST", "/cluster/transfer", `{"target_id":"nope"}`, http.StatusNotFound)
	owner.want("POST", "/cluster/transfer", `{"target_id":"w"}`, http.StatusConflict)
	owner.want("POST", "/cluster/transfer", `{"target_id":"m1"}`, http.StatusConflict) // leads already
	for _, e := range a.store.AuditLog() {
		if e.Action == "cluster.transfer" {
			t.Errorf("a refused transfer was audited: %+v", e)
		}
	}

	leader := decode[cluster.MasterNode](t, owner.want("POST", "/cluster/transfer", body, http.StatusOK))
	if leader.ID != "m2" || leader.Role != cluster.RoleLeader {
		t.Errorf("unexpected leader: %+v", leader)
	}
	log := a.store.AuditLog()
	if e := log[len(log)-1]; e.Action != "cluster.transfer" || e.ResourceID != "m2" || e.AdminUsername != "owner" || e.Payload["step_down"] != false {
		t.Errorf("unexpected audit entry: %+v", e)
	}
	if leader := decode[cluster.MasterNode](t, owner.want("POST", "/cluster/transfer", `{"target_id":""}`, http.StatusOK)); leader.ID != "m1" {
		t.Errorf("step-down chose %+v", leader)
	}
}

func TestClusterRoutesAreOptional(t *testing.T) {
	(&client{authAPI: newAuthAPI(t), ip: "192.0.2.1"}).want("GET", "/cluster/masters", "", http.StatusNotFound)
}
