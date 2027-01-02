package api

import (
	"net/http"
	"strings"
	"testing"
)

// TestTransitRelay covers the host flag is_transit_relay from the request to the subscription.
func TestTransitRelay(t *testing.T) {
	a := newTestAPI(t)
	create := func(fields map[string]any) hostInfo {
		t.Helper()
		return call[hostInfo](a, "POST", "/hosts", hostBody(t, fields), http.StatusCreated)
	}
	direct := create(nil)
	if direct.IsTransitRelay {
		t.Error("is_transit_relay is not false by default")
	}
	// Both references are optional, and so is a domain name.
	alone := create(map[string]any{"name": "T1", "domain": "192.0.2.10", "is_transit_relay": true})
	if !alone.IsTransitRelay || alone.IsWhitelistRelay || alone.RelayNodeID != nil || alone.DecoyHostID != nil {
		t.Errorf("unexpected host: %+v", alone)
	}
	paired := create(map[string]any{
		"name": "T2", "domain": "t2.example.net", "is_transit_relay": true, "relay_node_id": unknownID, "decoy_host_id": direct.ID,
	})
	if !paired.IsTransitRelay || *paired.RelayNodeID != unknownID || *paired.DecoyHostID != direct.ID {
		t.Errorf("unexpected host: %+v", paired)
	}
	relay := create(map[string]any{
		"name": "W", "domain": "w.example.net", "is_whitelist_relay": true, "relay_node_id": unknownID, "decoy_host_id": direct.ID,
	})

	rec := a.do("POST", "/hosts", hostBody(t, map[string]any{
		"domain": "x.example.net", "is_transit_relay": true, "is_whitelist_relay": true, "relay_node_id": unknownID,
	}))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), errTwoRelayKinds.Error()) {
		t.Errorf("both flags: got %d %s", rec.Code, rec.Body)
	}
	for name, fields := range map[string]map[string]any{
		"transit to transit":           {"is_transit_relay": true, "decoy_host_id": alone.ID},
		"transit to allowlist relay":   {"is_transit_relay": true, "decoy_host_id": relay.ID},
		"transit to unknown host":      {"is_transit_relay": true, "decoy_host_id": unknownID},
		"transit to malformed ID":      {"is_transit_relay": true, "decoy_host_id": "x"},
		"malformed relay node":         {"is_transit_relay": true, "relay_node_id": "x"},
		"allowlist relay to transit":   {"is_whitelist_relay": true, "relay_node_id": unknownID, "decoy_host_id": alone.ID},
		"direct host with a target":    {"decoy_host_id": direct.ID},
		"transit with standby domains": {"is_transit_relay": true, "standby_domains": []string{"b.example.net"}},
	} {
		fields["domain"] = "x.example.net"
		if rec := a.do("POST", "/hosts", hostBody(t, fields)); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d %s", name, rec.Code, rec.Body)
		}
	}

	// No caller of the store and no state file can bypass the rule either.
	both := Host{Domain: "x.example.net", IsTransitRelay: true, IsWhitelistRelay: true}
	if _, err := a.store.AddHost(both); err == nil {
		t.Error("the store accepted both flags")
	}
	both.ID = unknownID
	if err := NewMemoryStore().restore(&stateDocument{Hosts: []hostRecord{hostRecord(both)}}); err == nil ||
		!strings.Contains(err.Error(), errTwoRelayKinds.Error()) {
		t.Errorf("a state file with both flags: %v", err)
	}

	user := call[map[string]any](a, "POST", "/users", `{"username":"alice"}`, http.StatusCreated)
	hosts := NewSubscriptionSource(a.store, nil, nil).Catalog(user["id"].(string)).Hosts
	if len(hosts) != 4 || hosts[0].IsTransitRelay || !hosts[1].IsTransitRelay || !hosts[2].IsTransitRelay ||
		hosts[2].DecoyHostID != direct.ID || hosts[3].IsTransitRelay {
		t.Errorf("unexpected catalog: %+v", hosts)
	}

	call[any](a, "DELETE", "/hosts/"+direct.ID, "", http.StatusOK)
	if h, err := a.store.Host(paired.ID); err != nil || h.DecoyHostID != "" {
		t.Errorf("the target was deleted, but is still referenced: %+v, %v", h, err)
	}
}
