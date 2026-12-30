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
	"testing"
	"time"

	"github.com/NeciMNK/orbita/internal/auth"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
)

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

// TestNodeJoinsRunningPanel covers the whole path through both real listeners:
// log in, create a token, join, sync over mTLS, appear online, shut down.
func TestNodeJoinsRunningPanel(t *testing.T) {
	const password = "correct horse battery"
	panelAddr, nodeAddr := freeAddr(t), freeAddr(t)
	for key, value := range map[string]string{
		"PANEL_LISTEN_ADDR": panelAddr, "NODE_LISTEN_ADDR": nodeAddr, "MASTER_ENDPOINTS": nodeAddr,
		"SUB_LISTEN_ADDR": "", "DATABASE_URL": "", "NODE_NAME": "m1", "ORBITA_PUBLIC_URL": "",
		"ORBITA_DATA_DIR": filepath.Join(t.TempDir(), "panel"), "ORBITA_ADMIN_USER": "", "ORBITA_ADMIN_PASS": password,
		"ORBITA_ADMIN_TOTP_SECRET": "", "ORBITA_TRUSTED_PROXIES": "", "ORBITA_INSECURE_COOKIES": "true",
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
	for {
		resp, err := browser.Get(base.String() + "/api/v1/health")
		if err == nil {
			resp.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the panel did not start: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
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

	stopAgent()
	<-agentDone
	stop()
	select {
	case err := <-stopped:
		if err != nil {
			t.Errorf("shutdown: %v", err)
		}
	case <-time.After(shutdownTimeout + 5*time.Second):
		t.Error("the panel did not stop")
	}
}
