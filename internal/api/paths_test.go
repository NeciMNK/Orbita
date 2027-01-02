package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NeciMNK/orbita/internal/protocol"
	"github.com/NeciMNK/orbita/internal/subserver"
)

const (
	pathsPath   = "/settings/paths"
	secretPanel = "/k9m2x7p4q1w8"
	secretSub   = "/s4x9k2m7p1q8"
)

// fetch sends a GET request without a session. mutate may be nil.
func fetch(handler http.Handler, target string, mutate func(*http.Request)) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", target, nil)
	if mutate != nil {
		mutate(req)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

// panelOf wraps the API like cmd/panel, with a stand-in for the web UI.
func panelOf(a *testAPI) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/api/", a.handler)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ui "+RequestBasePath(r.Context())+" "+r.URL.Path)
	})
	return a.store.BasePathHandler(mux)
}

func subscriptionsOf(t *testing.T, a *testAPI) http.Handler {
	t.Helper()
	registry, err := protocol.NewBuiltinRegistry()
	if err != nil {
		t.Fatal(err)
	}
	source := NewSubscriptionSource(a.store, nil, nil)
	return subserver.NewHandler(subserver.Options{
		Source: source, BasePath: source.BasePath, Registry: registry, PublicURL: "https://sub.example.com",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
}

func wantStatus(t *testing.T, handler http.Handler, want int, targets ...string) {
	t.Helper()
	for _, target := range targets {
		if rec := fetch(handler, target, nil); rec.Code != want {
			t.Errorf("GET %s: got status %d, want %d", target, rec.Code, want)
		}
	}
}

func TestDefaultPaths(t *testing.T) {
	a := newTestAPI(t)
	if body := a.do("GET", pathsPath, "").Body.String(); body != `{"panel_base_path":"","sub_base_path":"/sub"}` {
		t.Errorf("unexpected defaults: %s", body)
	}
	panel := panelOf(a)
	wantStatus(t, panel, http.StatusOK, "/", "/api/v1/health", "/api/v1/users")
	if body := fetch(panel, "/users/42", nil).Body.String(); body != "ui  /users/42" {
		t.Errorf("the request was changed: %q", body)
	}
	token := a.store.find(a.addUser("alice", StatusActive, inDays(1))).SubToken
	subscriptions := subscriptionsOf(t, a)
	wantStatus(t, subscriptions, http.StatusOK, "/sub/"+token+"?format=html")
	wantStatus(t, subscriptions, http.StatusNotFound, secretSub+"/"+token, "/"+token, "/")
}

func TestPanelBasePath(t *testing.T) {
	a := newTestAPI(t)
	panel := panelOf(a) // created before the change, which must need no restart
	got := call[PathSettings](a, "PUT", pathsPath, `{"panel_base_path":"k9m2x7p4q1w8/"}`, http.StatusOK)
	if got != (PathSettings{Panel: secretPanel, Sub: "/sub"}) {
		t.Errorf("unexpected paths: %+v", got)
	}

	wantStatus(t, panel, http.StatusOK, secretPanel+"/", secretPanel+"/assets/x.js", secretPanel+"/api/v1/health", secretPanel+"/api/v1/users")
	if body := fetch(panel, secretPanel+"/users/42", nil).Body.String(); body != "ui "+secretPanel+" /users/42" {
		t.Errorf("the prefix was not removed: %q", body)
	}
	if rec := fetch(panel, secretPanel+"?a=b", nil); rec.Code != http.StatusFound || rec.Header().Get("Location") != secretPanel+"/?a=b" {
		t.Errorf("got %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	wantStatus(t, panel, http.StatusNotFound, "/", "/index.html", "/assets/x.js", "/api/v1/health", "/api/v1/users", "/api/v1/auth/login",
		"/health", secretPanel+"x/", "/x"+secretPanel+"/", "/"+secretPanel+"/", strings.ToUpper(secretPanel)+"/")
	if body := fetch(panel, "/api/v1/users", nil).Body.String(); strings.Contains(body, "{") || strings.Contains(body, secretPanel) {
		t.Errorf("the answer gives the panel away: %q", body)
	}

	// The root again, and a second change applies as well.
	a.store.UpdatePaths(PathSettings{Panel: "/other", Sub: "/sub"}, Actor{})
	wantStatus(t, panel, http.StatusNotFound, secretPanel+"/")
	wantStatus(t, panel, http.StatusOK, "/other/")
	call[PathSettings](a, "PUT", pathsPath, `{"panel_base_path":"/"}`, http.StatusOK)
	wantStatus(t, panel, http.StatusOK, "/", "/api/v1/health")
}

// TestHiddenHealth covers the only request that works without the path.
func TestHiddenHealth(t *testing.T) {
	a := newTestAPI(t)
	a.store.UpdatePaths(PathSettings{Panel: secretPanel, Sub: "/sub"}, Actor{})
	panel := panelOf(a)
	from := func(remote, host, header string) func(*http.Request) {
		return func(r *http.Request) {
			r.RemoteAddr, r.Host = remote, host
			if header != "" {
				r.Header.Set(header, "203.0.113.5")
			}
		}
	}
	for name, tt := range map[string]struct {
		path   string
		mutate func(*http.Request)
		want   int
	}{
		"local":               {"/health", from("127.0.0.1:5000", "127.0.0.1:8080", ""), 200},
		"local API":           {"/api/v1/health", from("127.0.0.1:5000", "localhost:8080", ""), 200},
		"local IPv6":          {"/health", from("[::1]:5000", "[::1]:8080", ""), 200},
		"local, other path":   {"/api/v1/users", from("127.0.0.1:5000", "127.0.0.1:8080", ""), 404},
		"remote":              {"/health", from("203.0.113.5:5000", "127.0.0.1", ""), 404},
		"proxy":               {"/health", from("127.0.0.1:5000", "127.0.0.1:8080", "X-Forwarded-For"), 404},
		"proxy, public name":  {"/health", from("127.0.0.1:5000", "panel.example.com", ""), 404},
		"proxy, other header": {"/api/v1/health", from("127.0.0.1:5000", "127.0.0.1:8080", "X-Real-IP"), 404},
	} {
		rec := fetch(panel, tt.path, tt.mutate)
		if rec.Code != tt.want || tt.want == 200 && !strings.Contains(rec.Body.String(), `"status":"ok"`) {
			t.Errorf("%s: got %d %s, want %d", name, rec.Code, rec.Body, tt.want)
		}
	}
}

func TestSubscriptionBasePath(t *testing.T) {
	a := newTestAPI(t)
	token := a.store.find(a.addUser("alice", StatusActive, inDays(1))).SubToken
	subscriptions := subscriptionsOf(t, a)
	call[PathSettings](a, "PUT", pathsPath, `{"sub_base_path":"`+secretSub+`"}`, http.StatusOK)

	wantStatus(t, subscriptions, http.StatusOK, secretSub+"/"+token+"?format=html")
	wantStatus(t, subscriptions, http.StatusNotFound, "/sub/"+token, "/sub/"+token+"?format=html", "/"+token, secretSub+"/", secretSub+"/"+token+"/x")
	page := fetch(subscriptions, secretSub+"/"+token+"?format=html", nil)
	link := "https://sub.example.com" + secretSub + "/" + token
	if !strings.Contains(page.Body.String(), link) || page.Header().Get("Profile-Web-Page-Url") != link {
		t.Errorf("the page does not use the new link: %v", page.Header())
	}
	if got := call[subSettingsInfo](a, "GET", "/sub-settings", "", http.StatusOK).SubBasePath; got != secretSub {
		t.Errorf("the web UI would build links with %q", got)
	}

	// The bot, whose button, text and QR code all use the link of the account.
	a.store.mu.RLock()
	account := NewTelegramBackend(a.store, "https://sub.example.com").account(a.store.users[0])
	a.store.mu.RUnlock()
	if account.SubscriptionURL != link {
		t.Errorf("the bot sends %q, want %q", account.SubscriptionURL, link)
	}

	// Nginx forwards the new path and nothing else.
	settings := a.store.EdgeProxy()
	settings.SubDomain, settings.Enabled = "sub.example.com", true
	a.store.UpdateEdgeProxy(settings, Actor{})
	files, err := a.store.PanelEdgeFiles(0, nil)
	if err != nil || !strings.Contains(files.HTTP, "location ^~ "+secretSub+"/ {") || strings.Contains(files.HTTP, "/sub/") {
		t.Errorf("unexpected configuration of Nginx (%v): %s", err, files.HTTP)
	}
}

func TestInvalidPaths(t *testing.T) {
	a := newTestAPI(t)
	for _, path := range []string{
		"..", "/..", "/a/../b", "/a b", " /a", "/a/b", "//a", "/a//", "/a.b", "/ü", "/%61", "/a?b", `/a\"b`, "/a'b", "/a\\n",
		"/api", "api", "/API/", "/assets", "/health", "/" + strings.Repeat("a", 65),
	} {
		a.wantError("PUT", pathsPath, `{"panel_base_path":"`+path+`"}`, http.StatusBadRequest)
		a.wantError("PUT", pathsPath, `{"sub_base_path":"`+path+`"}`, http.StatusBadRequest)
	}
	a.wantError("PUT", pathsPath, `{"sub_base_path":"/"}`, http.StatusBadRequest)
	a.wantError("PUT", pathsPath, `{"panel_base_path":"/sub"}`, http.StatusBadRequest) // that of the subscriptions
	a.wantError("PUT", pathsPath, `{"panel_base_path":"/x","sub_base_path":"x"}`, http.StatusBadRequest)
	if got := a.store.Paths(); got != defaultPaths() {
		t.Errorf("a refused request changed the paths: %+v", got)
	}
	longest := "/" + strings.Repeat("a", 64)
	if got := call[PathSettings](a, "PUT", pathsPath, `{"panel_base_path":"`+longest+`","sub_base_path":"/A_b-1"}`, http.StatusOK); got.Panel != longest || got.Sub != "/A_b-1" {
		t.Errorf("unexpected paths: %+v", got)
	}
}

func TestPathsAreForOwners(t *testing.T) {
	a := newScopedAPI(t)
	a.owner.want("POST", "/admins", `{"username":"reader","password":"`+testPassword+`","role":"viewer"}`, http.StatusCreated)
	for name, c := range map[string]*client{"node_admin": a.limited("node_admin"), "operator": a.limited("operator"), "viewer": a.login("reader")} {
		if c.want("GET", pathsPath, "", http.StatusForbidden); c.do("PUT", pathsPath, `{"panel_base_path":"/x"}`).Code != http.StatusForbidden {
			t.Errorf("%s may change the paths", name)
		}
	}
	a.owner.want("PUT", pathsPath, `{"panel_base_path":"`+secretPanel+`"}`, http.StatusOK)
	a.owner.want("GET", pathsPath, "", http.StatusOK)

	// Other admins can read the audit log, so it must not contain the path.
	if log := a.owner.want("GET", "/audit-logs", "", http.StatusOK).Body.String(); !strings.Contains(log, "settings.paths.update") || strings.Contains(log, secretPanel) {
		t.Errorf("unexpected audit log: %s", log)
	}
}

// TestPathInInstallCommand makes sure that new servers find a hidden panel.
func TestPathInInstallCommand(t *testing.T) {
	a := newTestAPI(t)
	a.store.UpdatePaths(PathSettings{Panel: secretPanel, Sub: "/sub"}, Actor{})
	for publicURL, want := range map[string]string{
		"": "https://example.com" + secretPanel, "https://panel.example.com": "https://panel.example.com" + secretPanel,
	} {
		s := &server{Options: Options{Store: a.store, PublicURL: publicURL}}
		got, err := s.panelURL(httptest.NewRequest("POST", "/", nil))
		if err != nil || got != want {
			t.Errorf("got %q (%v), want %q", got, err, want)
		}
		if command := installCommand(got, "token"); !strings.Contains(command, "'"+want+"/api/v1/nodes/install.sh'") || !strings.HasSuffix(command, "--master '"+want+"'") {
			t.Errorf("unexpected command: %s", command)
		}
	}
}

func TestPathsPersistence(t *testing.T) {
	dir := t.TempDir()
	open := func(panel, sub string) *MemoryStore {
		t.Helper()
		store := NewMemoryStore()
		if err := store.SeedPaths(panel, sub); err != nil {
			t.Fatal(err)
		}
		if err := store.OpenState(StateOptions{Dir: dir}); err != nil {
			t.Fatal(err)
		}
		return store
	}
	seeded := PathSettings{Panel: secretPanel, Sub: secretSub}
	if got := open(secretPanel, secretSub).Paths(); got != seeded {
		t.Errorf("the environment was ignored: %+v", got)
	}
	if got := StoredPanelPath(dir); got != secretPanel {
		t.Errorf("commands on the server would use %q", got)
	}
	store := open("/other", "") // the state wins from now on
	if got := store.Paths(); got != seeded {
		t.Errorf("the environment replaced the state: %+v", got)
	}
	changed := PathSettings{Panel: "", Sub: "/links"}
	store.UpdatePaths(changed, Actor{})
	if got := open(secretPanel, secretSub).Paths(); got != changed {
		t.Errorf("the change was lost: %+v", got)
	}

	// A file of an older version has no paths.
	file := filepath.Join(dir, stateFile)
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	rewrite := func() {
		data, _ := json.Marshal(doc)
		if err := os.WriteFile(file, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	delete(doc, "paths")
	rewrite()
	if got := open("", "").Paths(); got != defaultPaths() {
		t.Errorf("an update moved the panel: %+v", got)
	}
	rewrite()
	if got := open(secretPanel, "").Paths(); got.Panel != secretPanel || got.Sub != "/sub" {
		t.Errorf("the environment was ignored after an update: %+v", got)
	}

	// Falling back to the root would publish a hidden panel.
	doc["paths"] = json.RawMessage(`{"panel_base_path":"/a/b","sub_base_path":"/sub"}`)
	rewrite()
	if err := NewMemoryStore().OpenState(StateOptions{Dir: dir}); err == nil {
		t.Error("a damaged path was accepted")
	}
	if NewMemoryStore().SeedPaths("/api", "") == nil {
		t.Error("a reserved path from the environment was accepted")
	}
}

func TestRequestBasePathWithoutHandler(t *testing.T) {
	if got := RequestBasePath(context.Background()); got != "" {
		t.Errorf("got %q", got)
	}
}
