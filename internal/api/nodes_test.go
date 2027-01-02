package api

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/pki"
	"github.com/NeciMNK/orbita/internal/protocol"
)

// newNodeAPI is newAuthAPI with a hub. Closing the returned channel ends event
// streams.
func newNodeAPI(t *testing.T, endpoints ...string) (*authAPI, chan struct{}) {
	t.Helper()
	ca, err := pki.NewCA("test")
	if err != nil {
		t.Fatal(err)
	}
	a := newAuthAPI(t)
	hub, err := nodecontrol.NewHub(nodecontrol.HubOptions{
		CA: ca, Drivers: protocol.NewRegistry(), MasterEndpoints: endpoints, MasterName: "m1", Traffic: a.store.AddTraffic,
	})
	if err != nil {
		t.Fatal(err)
	}
	shutdown := make(chan struct{})
	a.handler = NewHandler(Options{
		Registry: protocol.NewRegistry(), Store: a.store, Nodes: hub, Shutdown: shutdown,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	return a, shutdown
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%v: %s", err, rec.Body)
	}
	return out
}

func TestNodeRoutesPermissions(t *testing.T) {
	a, _ := newNodeAPI(t, "m1.example.com:8443")
	anonymous := &client{authAPI: a, ip: "192.0.2.1"}
	for _, route := range []string{
		"GET /nodes", "POST /nodes", "POST /nodes/join-tokens", "GET /topology", "GET /topology/stream",
	} {
		method, path, _ := strings.Cut(route, " ")
		anonymous.want(method, path, "", http.StatusUnauthorized)
	}
	if body := anonymous.want("GET", "/nodes/install.sh", "", http.StatusOK).Body.String(); !strings.HasPrefix(body, "#!") ||
		strings.Contains(body, "\r") {
		t.Error("the install script is not a Unix script")
	}

	for _, role := range []string{"owner", "operator", "viewer"} {
		created := http.StatusCreated
		if role == "viewer" {
			created = http.StatusForbidden
		}
		c := a.login(role)
		c.want("GET", "/nodes", "", http.StatusOK)
		c.want("GET", "/topology", "", http.StatusOK)
		c.want("POST", "/nodes", fmt.Sprintf(`{"name":"node-%s"}`, role), created)
		c.want("POST", "/nodes/join-tokens", fmt.Sprintf(`{"name":"join-%s"}`, role), created)
	}
}

func TestNodeJoinFlow(t *testing.T) {
	a, _ := newNodeAPI(t, "m1.example.com:8443")
	owner := a.login("owner")
	token := decode[joinTokenResponse](t, owner.want("POST", "/nodes/join-tokens",
		`{"name":"nl-1","country_code":"nl","role":"gaming","ttl_minutes":10}`, http.StatusCreated))
	want := fmt.Sprintf("curl -fsSL 'https://example.com/api/v1/nodes/install.sh' | sudo bash -s -- --join '%s' --master 'https://example.com'",
		token.Token)
	if token.InstallCommand != want || len(token.Token) < 43 || time.Until(token.ExpiresAt) > 10*time.Minute {
		t.Errorf("unexpected token: %+v", token)
	}

	key, _, err := pki.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	pub, err := pki.EncodePublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(nodecontrol.JoinRequest{Token: token.Token, PublicKeyPEM: string(pub)})
	if err != nil {
		t.Fatal(err)
	}
	server := &client{authAPI: a, ip: "192.0.2.50"} // no session
	joined := decode[nodecontrol.JoinResponse](t, server.want("POST", "/nodes/join", string(body), http.StatusOK))
	if joined.NodeName != "nl-1" || joined.CertificatePEM == "" || joined.CAPEM == "" || len(joined.MasterEndpoints) != 1 {
		t.Errorf("unexpected response: %+v", joined)
	}
	server.want("POST", "/nodes/join", string(body), http.StatusUnauthorized)
	server.want("POST", "/nodes/join", `{"token":"x"}`, http.StatusBadRequest)

	nodes := decode[[]nodecontrol.Node](t, owner.want("GET", "/nodes", "", http.StatusOK))
	if len(nodes) != 1 || nodes[0].ID != joined.NodeID || nodes[0].CountryCode != "NL" || nodes[0].Role != nodecontrol.RoleGaming {
		t.Errorf("unexpected nodes: %+v", nodes)
	}
	owner.want("POST", "/nodes", `{"name":"nl-1"}`, http.StatusConflict)
	owner.want("POST", "/nodes/join-tokens", fmt.Sprintf(`{"node_id":%q}`, joined.NodeID), http.StatusCreated)
	owner.want("POST", "/nodes/join-tokens", fmt.Sprintf(`{"node_id":%q}`, unknownID), http.StatusNotFound)
	owner.want("POST", "/nodes/join-tokens", `{"name":"x","ttl_minutes":100000}`, http.StatusBadRequest)

	log := fmt.Sprintf("%+v", a.store.AuditLog())
	if !strings.Contains(log, "node.join ") || !strings.Contains(log, "node.join_token") || strings.Contains(log, token.Token) {
		t.Errorf("unexpected audit log: %s", log)
	}
}

func TestJoinTokenHostHeader(t *testing.T) {
	s := &server{Options: Options{Store: NewMemoryStore()}}
	for host, ok := range map[string]bool{
		"panel.example.com": true, "192.0.2.1:8443": true, "[2001:db8::1]:443": true,
		"a'; reboot; '": false, "a$(id)": false, "": false,
	} {
		r := httptest.NewRequest("POST", "/", nil)
		r.Host = host
		if _, err := s.panelURL(r); (err == nil) != ok {
			t.Errorf("host %q: %v", host, err)
		}
	}
}

func TestJoinTokenNeedsEndpoints(t *testing.T) {
	a, _ := newNodeAPI(t)
	a.login("owner").want("POST", "/nodes/join-tokens", `{"name":"a"}`, http.StatusServiceUnavailable)
}

// openStream starts an event stream and returns its body after the first event.
func openStream(t *testing.T, server *httptest.Server, c *client) *bufio.Reader {
	t.Helper()
	req, err := http.NewRequest("GET", server.URL+"/api/v1/topology/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, cookie := range c.cookies {
		req.AddCookie(cookie)
	}
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if got := resp.Header.Get("Content-Type"); resp.StatusCode != http.StatusOK || got != "text/event-stream" {
		t.Fatalf("got status %d and type %q", resp.StatusCode, got)
	}
	reader := bufio.NewReader(resp.Body)
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	var snapshot nodecontrol.TopologySnapshot
	if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &snapshot); err != nil || len(snapshot.Masters) != 1 {
		t.Fatalf("unexpected event (%v): %s", err, line)
	}
	return reader
}

func TestTopologyStream(t *testing.T) {
	a, shutdown := newNodeAPI(t, "m1.example.com:8443")
	server := httptest.NewUnstartedServer(a.handler)
	// Shorter than the stream lives, to prove that it survives the timeouts.
	server.Config.ReadTimeout, server.Config.WriteTimeout = time.Second, time.Second
	server.Start()
	defer server.Close()

	c := a.login("viewer")
	stream := openStream(t, server, c)
	for range 2 { // the empty line and the second event
		if _, err := stream.ReadString('\n'); err != nil {
			t.Fatalf("the stream ended early: %v", err)
		}
	}
	c.want("POST", "/auth/logout", "", http.StatusOK)
	if _, err := io.Copy(io.Discard, stream); err != nil {
		t.Errorf("stream after logout: %v", err)
	}

	stream = openStream(t, server, a.login("owner"))
	close(shutdown)
	if _, err := io.Copy(io.Discard, stream); err != nil {
		t.Errorf("stream after shutdown: %v", err)
	}
}

func TestAddTraffic(t *testing.T) {
	store := NewMemoryStore()
	user, err := store.CreateUser(NewUser{Username: "alice"}, Actor{})
	if err != nil {
		t.Fatal(err)
	}
	store.AddTraffic([]nodecontrol.UserTraffic{
		{User: user.ID, UplinkBytes: 1, DownlinkBytes: 2}, {User: unknownID, UplinkBytes: 5},
	})
	store.AddTraffic([]nodecontrol.UserTraffic{{User: user.ID, UplinkBytes: 4}})
	if got := store.ListUsers()[0].TrafficUsedBytes; got != 7 {
		t.Errorf("got %d bytes, want 7", got)
	}
}

func TestNodeRoutesAreOptional(t *testing.T) {
	a := newAuthAPI(t)
	c := &client{authAPI: a, ip: "192.0.2.1"}
	c.want("GET", "/nodes", "", http.StatusNotFound)
}
