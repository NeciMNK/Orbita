package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/NeciMNK/orbita/internal/acme"
	"github.com/NeciMNK/orbita/internal/auth"
	"github.com/NeciMNK/orbita/internal/backup"
	"github.com/NeciMNK/orbita/internal/cluster"
	"github.com/NeciMNK/orbita/internal/netproxy"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
)

// TestClusterStatusWithoutPanel covers the fallback to the local configuration.
func TestClusterStatusWithoutPanel(t *testing.T) {
	t.Setenv("PANEL_LISTEN_ADDR", freeAddr(t)) // nobody listens there
	t.Setenv("NODE_NAME", "m2")
	t.Setenv("ORBITA_MASTER_PRIORITY", "20")
	for _, password := range []string{"", "correct horse battery"} {
		t.Setenv("ORBITA_ADMIN_PASS", password)
		var out bytes.Buffer
		if err := clusterStatus(context.Background(), &out); err != nil {
			t.Fatal(err)
		}
		if text := out.String(); !strings.Contains(text, "m2, priority 20") || !strings.Contains(text, "unavailable") ||
			password != "" && strings.Contains(text, password) {
			t.Errorf("unexpected output: %s", text)
		}
	}
}

func TestLocalPanelURL(t *testing.T) {
	for addr, want := range map[string]string{
		":8080": "http://127.0.0.1:8080/api/v1", "0.0.0.0:80": "http://127.0.0.1:80/api/v1", "[::]:80": "http://127.0.0.1:80/api/v1",
		"[::1]:80": "http://[::1]:80/api/v1", "192.0.2.1:80": "http://192.0.2.1:80/api/v1",
	} {
		if got, err := localPanelURL(addr, ""); err != nil || got != want {
			t.Errorf("%s: got %s (%v), want %s", addr, got, err, want)
		}
	}
	if got, err := localPanelURL(":8080", "/secret"); err != nil || got != "http://127.0.0.1:8080/secret/api/v1" {
		t.Errorf("with a base path: got %s (%v)", got, err)
	}
}

func TestUnknownCommand(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, args := range [][]string{{"cluster"}, {"cluster", "stats"}, {"status"}} {
		if err := dispatch(context.Background(), args, logger); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Errorf("%v: got %v", args, err)
		}
	}
}

// idleXray accepts every config without starting a process.
type idleXray struct{ running bool }

func (x *idleXray) Apply(context.Context, []byte) error { x.running = true; return nil }
func (x *idleXray) Running() bool                       { return x.running }

func freeAddr(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().String()
}

// checkSubscriptionListener verifies that the subscription port serves the page of a
// new user but no part of the admin API.
func checkSubscriptionListener(t *testing.T, addr string, createUser func(body, out any)) {
	t.Helper()
	var user struct {
		SubToken string `json:"sub_token"`
	}
	createUser(map[string]string{"username": "alice"}, &user)
	client := &http.Client{Timeout: 10 * time.Second}
	for path, want := range map[string]int{
		"/sub/" + user.SubToken: http.StatusOK, "/": http.StatusNotFound, "/api/v1/health": http.StatusNotFound,
	} {
		req, err := http.NewRequest("GET", "http://"+addr+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Accept", "text/html")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("GET %s on the subscription port: got %s, want %d", path, resp.Status, want)
		}
	}
}

// TestNodeJoinsRunningPanel covers the whole path through both real listeners:
// log in, create a token, join, sync over mTLS, appear online, shut down.
func TestNodeJoinsRunningPanel(t *testing.T) {
	const password = "correct horse battery"
	panelAddr, nodeAddr, subAddr := freeAddr(t), freeAddr(t), freeAddr(t)
	for key, value := range map[string]string{
		"PANEL_LISTEN_ADDR": panelAddr, "NODE_LISTEN_ADDR": nodeAddr, "MASTER_ENDPOINTS": nodeAddr,
		"SUB_LISTEN_ADDR": subAddr, "ORBITA_SUB_PUBLIC_URL": "", "ORBITA_REGIONAL_PROFILES": "", "DATABASE_URL": "", "NODE_NAME": "m1", "ORBITA_PUBLIC_URL": "",
		"ORBITA_PANEL_PATH": "", "ORBITA_SUB_PATH": "",
		"ORBITA_DATA_DIR": filepath.Join(t.TempDir(), "panel"), "ORBITA_ADMIN_USER": "", "ORBITA_ADMIN_PASS": password,
		"ORBITA_ADMIN_TOTP_SECRET": "", "ORBITA_TRUSTED_PROXIES": "", "ORBITA_INSECURE_COOKIES": "true",
		"ORBITA_MASTER_PRIORITY": "10", "ORBITA_CF_API_TOKEN": "",
		"ORBITA_SUB_TLS_LISTEN_ADDR": "", "ORBITA_BACKUP_KEEP": "", "ORBITA_BACKUP_COMMAND": "", "ORBITA_BACKUP_SFTP_URL": "",
		"ORBITA_OUTBOUND_PROXY": "socks5://user:hunter2@127.0.0.1:1", "ORBITA_OUTBOUND_NO_PROXY": "",
	} {
		t.Setenv(key, value)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	stopped := make(chan error, 1)
	go func() { stopped <- run(ctx, logger) }()

	base := &url.URL{Scheme: "http", Host: panelAddr}
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	browser := &http.Client{Jar: jar, Timeout: 10 * time.Second}
	deadline := time.Now().Add(20 * time.Second)
	waitForPanel := func() {
		t.Helper()
		for {
			resp, err := browser.Get(base.String() + "/api/v1/health")
			if err == nil {
				resp.Body.Close()
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("the panel did not start: %v", err)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	waitForPanel()
	call := func(method, path string, body, out any) {
		t.Helper()
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(method, base.String()+"/api/v1"+path, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		for _, cookie := range jar.Cookies(base) {
			if cookie.Name == (auth.Cookies{Insecure: true}).CSRFName() {
				req.Header.Set(auth.CSRFHeader, cookie.Value)
			}
		}
		resp, err := browser.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			t.Fatalf("%s %s: %s", method, path, resp.Status)
		}
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
	call("POST", "/auth/login", map[string]string{"username": defaultAdminUser, "password": password}, new(any))
	var proxy netproxy.Config
	if call("GET", "/settings/proxy", nil, &proxy); !proxy.Enabled || proxy.URL != "socks5://user:***@127.0.0.1:1" {
		t.Errorf("unexpected outbound proxy: %+v", proxy)
	}
	var certificates []acme.Certificate
	if call("GET", "/certificates", nil, &certificates); certificates == nil || len(certificates) != 0 {
		t.Errorf("unexpected certificates: %+v", certificates)
	}
	var token nodecontrol.JoinToken
	call("POST", "/nodes/join-tokens", map[string]string{"name": "nl-1"}, &token)

	identity, err := nodecontrol.Join(ctx, nil, base.String(), token.Token, "test")
	if err != nil {
		t.Fatal(err)
	}
	agent, err := nodecontrol.NewAgent(nodecontrol.AgentOptions{
		Identity: identity, DataDir: t.TempDir(), Applier: &idleXray{}, Logger: logger, Interval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	agentCtx, stopAgent := context.WithCancel(ctx)
	agentDone := make(chan struct{})
	go func() { defer close(agentDone); agent.Run(agentCtx) }()

	var topology nodecontrol.TopologySnapshot
	for {
		call("GET", "/topology", nil, &topology)
		if len(topology.Nodes) == 1 && topology.Nodes[0].Status == nodecontrol.StatusOnline {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the node did not come online: %+v", topology)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if topology.Masters[0].Name != "m1" || topology.Nodes[0].AppliedConfigVersion != 1 {
		t.Errorf("unexpected topology: %+v", topology)
	}

	if m := topology.ClusterMasters; len(m) != 1 || m[0].ID != topology.Masters[0].ID || m[0].Role != cluster.RoleLeader || m[0].Priority != 10 {
		t.Errorf("unexpected cluster masters: %+v", m)
	}
	var status bytes.Buffer
	if err := clusterStatus(ctx, &status); err != nil || !regexp.MustCompile(`m1 +leader +10 +true`).MatchString(status.String()) {
		t.Errorf("unexpected cluster status (%v):\n%s", err, status.String())
	}

	checkSubscriptionListener(t, subAddr, func(body, out any) { call("POST", "/users", body, out) })

	stopAgent()
	<-agentDone
	stop()
	waitStopped := func() {
		t.Helper()
		select {
		case err := <-stopped:
			if err != nil {
				t.Errorf("shutdown: %v", err)
			}
		case <-time.After(shutdownTimeout + 5*time.Second):
			t.Fatal("the panel did not stop")
		}
	}
	waitStopped()

	// A second start on the same directory must bring everything back, even though the agent
	// is gone and cannot introduce the node again.
	ctx, stopAgain := context.WithCancel(context.Background())
	defer stopAgain()
	go func() { stopped <- run(ctx, logger) }()
	deadline = time.Now().Add(20 * time.Second)
	waitForPanel()
	call("POST", "/auth/login", map[string]string{"username": defaultAdminUser, "password": password}, new(any))
	var nodes []nodecontrol.Node
	if call("GET", "/nodes", nil, &nodes); len(nodes) != 1 || nodes[0].ID != topology.Nodes[0].ID || !nodes[0].Enrolled {
		t.Errorf("unexpected nodes after the restart: %+v", nodes)
	}
	var users []struct{ Username string }
	if call("GET", "/users", nil, &users); len(users) != 1 || users[0].Username != "alice" {
		t.Errorf("unexpected users after the restart: %+v", users)
	}
	var created backup.Info
	var report backup.Report
	call("POST", "/backups", struct{}{}, &created)
	if call("POST", "/backups/"+created.ID+"/verify", struct{}{}, &report); report.Users != 1 || report.Nodes != 1 {
		t.Errorf("unexpected backup: %+v", report)
	}
	stopAgain()
	waitStopped()
}
