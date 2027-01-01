package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/NeciMNK/orbita/internal/homenet"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
)

func wgKey(b byte) string { return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, 32)) }

// homeBody returns a request for a WireGuard network with the private key wgKey(7).
func homeBody(name, node, subnet string) string {
	return fmt.Sprintf(`{"name":%q,"node_id":%q,"tunnel_type":"wireguard","subnets":[%q],"config":{
		"endpoint":"home.example.com:51820","private_key":%q,"peer_public_key":%q,"addresses":["10.9.0.2/32"]}}`,
		name, node, subnet, wgKey(7), wgKey(8))
}

// ruleTargets returns the outbound tags of the routing rules in order.
func ruleTargets(t *testing.T, config string) []string {
	t.Helper()
	var doc struct {
		Routing struct {
			Rules []struct{ OutboundTag string }
		}
	}
	if err := json.Unmarshal([]byte(config), &doc); err != nil {
		t.Fatal(err)
	}
	var tags []string
	for _, r := range doc.Routing.Rules {
		tags = append(tags, strings.Split(r.OutboundTag, "-")[0])
	}
	return tags
}

func TestHomeNetworks(t *testing.T) {
	a := newRoutingAPI(t)
	if body := strings.TrimSpace(a.do("GET", "/home-networks", "").Body.String()); body != "[]" {
		t.Errorf("empty list rendered as %s", body)
	}
	gateway, other := a.addNode("gateway", "AA"), a.addNode("other", "BB")
	plain, plainOther := a.config(gateway), a.config(other)
	alice, bob := a.addUser("alice", StatusActive, nil), a.addUser("bob", StatusActive, nil)
	squad, err := a.store.AddSquad(bob)
	if err != nil {
		t.Fatal(err)
	}

	network := call[createdHomeNetwork](a.testAPI, "POST", "/home-networks", homeBody("Home", strings.ToUpper(gateway), "192.168.1.0/24"), http.StatusCreated)
	if network.Status != homenet.StatusOnline || network.Config.PublicKey == "" || network.Files == nil || len(network.Files) != 0 {
		t.Errorf("unexpected network: %+v", network)
	}
	// Without rules, the home network is blocked and the node does not get the key.
	if config := a.config(gateway); strings.Contains(config, wgKey(7)) || !slices.Equal(ruleTargets(t, config), []string{"block", "block", "block"}) {
		t.Errorf("the network is not closed by default: %s", config)
	}

	path := "/home-networks/" + network.ID + "/rules"
	rule := call[homenet.AccessRule](a.testAPI, "POST", path,
		fmt.Sprintf(`{"principal_type":"user","principal_id":%q,"allowed_cidrs":["192.168.1.10"]}`, strings.ToUpper(alice)), http.StatusCreated)
	call[homenet.AccessRule](a.testAPI, "POST", path,
		fmt.Sprintf(`{"principal_type":"squad","principal_id":%q,"allowed_cidrs":["192.168.1.0/25"]}`, squad), http.StatusCreated)
	a.wantConfig(gateway, wgKey(7), fmt.Sprintf(`"user":[%q]`, alice), fmt.Sprintf(`"user":[%q]`, bob), `"192.168.1.10/32"`)
	// Order: domains, one rule each, the rest of the home network, private networks.
	if got := ruleTargets(t, a.config(gateway)); !slices.Equal(got, []string{"block", "home", "home", "block", "block"}) {
		t.Errorf("wrong rule order: %v", got)
	}
	if a.config(other) != plainOther {
		t.Error("the network changed the config of another node")
	}
	if strings.Contains(a.config(gateway), network.ID) {
		t.Error("the config contains the internal ID of the network")
	}

	for body, status := range map[string]int{
		fmt.Sprintf(`{"principal_type":"user","principal_id":%q,"allowed_cidrs":["192.168.1.0/24"]}`, alice):       http.StatusConflict,
		fmt.Sprintf(`{"principal_type":"user","principal_id":%q,"allowed_cidrs":["192.168.0.0/16"]}`, bob):         http.StatusBadRequest,
		fmt.Sprintf(`{"principal_type":"user","principal_id":%q,"allowed_cidrs":[]}`, bob):                         http.StatusBadRequest,
		fmt.Sprintf(`{"principal_type":"user","principal_id":%q,"allowed_cidrs":["192.168.1.1"]}`, unknownID):      http.StatusBadRequest,
		fmt.Sprintf(`{"principal_type":"squad","principal_id":%q,"allowed_cidrs":["192.168.1.1"]}`, alice):         http.StatusBadRequest,
		fmt.Sprintf(`{"principal_type":"everybody","principal_id":%q,"allowed_cidrs":["192.168.1.1"]}`, unknownID): http.StatusBadRequest,
	} {
		a.wantError("POST", path, body, status)
	}
	a.wantError("GET", "/home-networks/"+unknownID+"/rules", "", http.StatusNotFound)

	list, audit := a.do("GET", "/home-networks", "").Body.String(), fmt.Sprintf("%+v", a.store.AuditLog())
	if strings.Contains(list, wgKey(7)) || strings.Contains(audit, wgKey(7)) || strings.Contains(a.do("GET", "/topology", "").Body.String(), wgKey(7)) {
		t.Error("the private key is revealed")
	}
	topology := call[nodecontrol.TopologySnapshot](a.testAPI, "GET", "/topology", "", http.StatusOK)
	if len(topology.HomeNetworks) != 1 || topology.HomeNetworks[0].NodeID != gateway || topology.HomeNetworks[0].Status != "online" {
		t.Errorf("unexpected topology: %+v", topology.HomeNetworks)
	}

	// Revoking reaches the node with the next heartbeat.
	call[any](a.testAPI, "DELETE", path+"/"+rule.ID, "", http.StatusOK)
	a.wantError("DELETE", path+"/"+rule.ID, "", http.StatusNotFound)
	a.wantError("DELETE", path+"/nope", "", http.StatusBadRequest)
	if strings.Contains(a.config(gateway), alice) {
		t.Error("the revoked access remains")
	}
	if rules := call[[]homenet.AccessRule](a.testAPI, "GET", path, "", http.StatusOK); len(rules) != 1 || rules[0].PrincipalID != squad {
		t.Errorf("unexpected rules: %+v", rules)
	}
	call[any](a.testAPI, "DELETE", "/home-networks/"+network.ID, "", http.StatusOK)
	a.wantError("DELETE", "/home-networks/"+network.ID, "", http.StatusNotFound)
	if a.config(gateway) != plain || len(a.store.homeState().Rules) != 0 {
		t.Error("the deleted network remains")
	}
}

func TestCreateHomeNetworkRejects(t *testing.T) {
	a := newRoutingAPI(t)
	node, other := a.addNode("n1", "AA"), a.addNode("n2", "AA")
	call[any](a.testAPI, "POST", "/home-networks", homeBody("Home", node, "192.168.0.0/16"), http.StatusCreated)
	a.wantError("POST", "/home-networks", homeBody("Home", other, "10.0.0.0/8"), http.StatusConflict)
	a.wantError("POST", "/home-networks", homeBody("Second", node, "192.168.7.0/24"), http.StatusConflict) // overlap
	call[any](a.testAPI, "POST", "/home-networks", homeBody("Second", other, "192.168.7.0/24"), http.StatusCreated)
	for _, body := range []string{
		`{}`, homeBody("", node, "10.0.0.0/8"), homeBody("X", unknownID, "10.0.0.0/8"),
		homeBody("X", node, "0.0.0.0/0"), homeBody("X", node, "10.0.0.1/8"),
	} {
		a.wantError("POST", "/home-networks", body, http.StatusBadRequest)
	}
}

func TestTunnelFilesAreReturnedOnce(t *testing.T) {
	a := newRoutingAPI(t)
	node := a.addNode("n1", "AA")
	created := call[createdHomeNetwork](a.testAPI, "POST", "/home-networks", fmt.Sprintf(`{"name":"Home","node_id":%q,
		"tunnel_type":"l2tp_ipsec","subnets":["10.7.0.0/24"],"config":{"endpoint":"home.example.com","username":"u","password":"secret-pw","ipsec_psk":"secret-psk"}}`,
		node), http.StatusCreated)
	if text := fmt.Sprint(created.Files); !strings.Contains(text, "secret-pw") || !strings.Contains(text, created.Interface) || created.Interface == "" {
		t.Errorf("unexpected files: %s", text)
	}
	if created.Config.Password != "" || strings.Contains(a.do("GET", "/home-networks", "").Body.String(), "secret-") {
		t.Error("the credentials are revealed")
	}
}

func TestHomeNetworkRoutesAreGuarded(t *testing.T) {
	a, _ := newNodeAPI(t, "m1.example.com:8443")
	anonymous, viewer, operator := &client{authAPI: a, ip: "192.0.2.9"}, a.login("viewer"), a.login("operator")
	anonymous.want("GET", "/home-networks", "", http.StatusUnauthorized)
	viewer.want("GET", "/home-networks", "", http.StatusOK)
	viewer.want("GET", "/home-networks/"+unknownID+"/rules", "", http.StatusNotFound)
	for route, status := range map[string]int{
		"POST /home-networks": http.StatusBadRequest, "DELETE /home-networks/" + unknownID: http.StatusNotFound,
		"POST /home-networks/" + unknownID + "/rules":                http.StatusNotFound,
		"DELETE /home-networks/" + unknownID + "/rules/" + unknownID: http.StatusNotFound,
	} {
		method, path, _ := strings.Cut(route, " ")
		anonymous.want(method, path, `{}`, http.StatusUnauthorized)
		viewer.want(method, path, `{}`, http.StatusForbidden)
		operator.want(method, path, `{}`, status)
	}
}
