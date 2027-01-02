package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/NeciMNK/orbita/internal/api"
	"github.com/NeciMNK/orbita/internal/auth"
	"github.com/NeciMNK/orbita/internal/cluster"
	"github.com/NeciMNK/orbita/internal/pki"
	"github.com/NeciMNK/orbita/internal/protocol"
)

// TestMasterJoinsCluster covers the whole path over HTTP: an owner adds a master, the new
// server joins with the token, opens the received data and reports to the first panel.
func TestMasterJoinsCluster(t *testing.T) {
	const password = "correct horse battery"
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	store := api.NewMemoryStore()
	if _, err := store.AddAdmin("owner", password, auth.RoleOwner, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateUser(api.NewUser{Username: "alice"}, api.Actor{}); err != nil {
		t.Fatal(err)
	}
	ca, err := pki.NewCA("test")
	if err != nil {
		t.Fatal(err)
	}
	masters := cluster.NewCoordinator(cluster.Options{Logger: logger})
	if err := store.RestoreMasters(masters, cluster.MasterNode{ID: "m1", Name: "m1", Priority: 1}); err != nil {
		t.Fatal(err)
	}
	if err := masters.Heartbeat("m1", 0); err != nil {
		t.Fatal(err)
	}
	masters.Evaluate()
	leader := httptest.NewServer(api.NewHandler(api.Options{
		Registry: protocol.NewRegistry(), Store: store, Cluster: masters, CA: ca, Logger: logger,
		InsecureCookies: true, MasterEndpoints: []string{"m1.example.com:8443"},
	}))
	defer leader.Close()

	base, _ := url.Parse(leader.URL)
	jar, _ := cookiejar.New(nil)
	browser := &http.Client{Jar: jar}
	post := func(path string, body, out any) {
		t.Helper()
		data, _ := json.Marshal(body)
		req, _ := http.NewRequest(http.MethodPost, leader.URL+"/api/v1"+path, bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		for _, c := range jar.Cookies(base) {
			if c.Name == (auth.Cookies{Insecure: true}).CSRFName() {
				req.Header.Set(auth.CSRFHeader, c.Value)
			}
		}
		resp, err := browser.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			t.Fatalf("%s: %s", path, resp.Status)
		}
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
	post("/auth/login", map[string]string{"username": "owner", "password": password}, new(any))
	var created struct {
		JoinToken string `json:"join_token"`
	}
	post("/masters", map[string]any{"name": "m2", "role": "standby", "priority": 2}, &created)

	dir := filepath.Join(t.TempDir(), "panel")
	endpoints, err := join(ctx, leader.URL, created.JoinToken, dir)
	if err != nil || len(endpoints) != 1 || endpoints[0] != "m1.example.com:8443" {
		t.Fatalf("got %v, %v", endpoints, err)
	}
	// The data belongs to a panel now, so a second attempt must not touch it.
	if _, err := join(ctx, leader.URL, created.JoinToken, dir); err == nil {
		t.Error("joined twice in the same directory")
	}
	copied := api.NewMemoryStore()
	if err := copied.OpenState(api.StateOptions{Dir: dir, Logger: logger}); err != nil {
		t.Fatal(err)
	}
	if users := copied.ListUsers(); len(users) != 1 || users[0].Username != "alice" {
		t.Errorf("unexpected users: %+v", users)
	}
	sameCA, err := pki.LoadOrCreateCA(filepath.Join(dir, "pki"), "other")
	if err != nil || !bytes.Equal(sameCA.CertPEM(), ca.CertPEM()) {
		t.Errorf("the cluster CA differs (%v)", err)
	}

	joined, err := loadMembership(dir)
	if err != nil || joined == nil {
		t.Fatalf("got %+v, %v", joined, err)
	}
	local := cluster.NewCoordinator(cluster.Options{Logger: logger})
	running, stop := context.WithCancel(ctx)
	newMember(*joined, logger).run(running, func(view []cluster.MasterNode) {
		local.Mirror(joined.MasterID, view)
		stop()
	})
	if got := local.Masters(); len(got) != 2 || got[0].Role != cluster.RoleLeader || got[1].ID != joined.MasterID {
		t.Errorf("unexpected view: %+v", got)
	}
}

func TestCheckLeaderURL(t *testing.T) {
	for address, want := range map[string]bool{
		"https://panel.example.com": true, "https://panel.example.com:8443": true, "http://127.0.0.1:8080": true,
		"http://panel.example.com": false, "https://user:pass@panel.example.com": false, "https://panel.example.com/x": true, "https://panel.example.com/x/y": false, "https://panel.example.com/a'b": false, "": false,
	} {
		if err := checkLeaderURL(address); (err == nil) != want {
			t.Errorf("%q: got %v", address, err)
		}
	}
}

func TestLoadMembership(t *testing.T) {
	dir := t.TempDir()
	if m, err := loadMembership(dir); m != nil || err != nil {
		t.Errorf("got %+v, %v", m, err)
	}
	// Ignoring a damaged file would silently turn the member into a cluster of its own.
	if err := os.WriteFile(filepath.Join(dir, membershipFile), []byte(`{"leader_url":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadMembership(dir); err == nil {
		t.Error("an incomplete file was accepted")
	}
}
