package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStaticUI(t *testing.T) {
	// Expected wherever index.html is the answer, so that an update shows up at once.
	const noStore = "no-cache, no-store, must-revalidate"
	parent := t.TempDir()
	dir := filepath.Join(parent, "dist")
	for name, content := range map[string]string{
		"dist/index.html": "<html>ui</html>", "dist/assets/app-1a2b.js": "run()",
		"dist/favicon.svg": "<svg/>", "secret.key": "secret",
	} {
		file := filepath.Join(parent, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ui, err := newStaticHandler(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ui.close() // Windows cannot delete an open directory
	handler := withUI(ui, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "from the API", http.StatusNotFound)
	}))
	for _, tt := range []struct {
		method, path string
		status       int
		body, cache  string
	}{
		{"GET", "/", 200, "ui", noStore},
		{"GET", "/index.html", 200, "ui", noStore},
		{"GET", "/users/42", 200, "ui", noStore},
		{"GET", "/assets", 200, "ui", noStore}, // no directory listing
		{"GET", "/apiary", 200, "ui", noStore},
		{"GET", "/assets/app-1a2b.js", 200, "run()", "public, max-age=31536000, immutable"},
		{"GET", "/assets/app-old.js", 200, "ui", noStore}, // an asset of the previous version
		{"GET", "/favicon.svg", 200, "<svg/>", "no-cache"},
		{"GET", "/../secret.key", 200, "ui", noStore},
		{"GET", "/..%5Csecret.key", 200, "ui", noStore},
		{"GET", "/api", 404, "from the API", ""},
		{"GET", "/api/v1/unknown", 404, "from the API", ""},
		{"POST", "/", 405, "not allowed", ""},
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(tt.method, tt.path, nil))
		if rec.Code != tt.status || !strings.Contains(rec.Body.String(), tt.body) || rec.Header().Get("Cache-Control") != tt.cache {
			t.Errorf("%s %s: got %d %q %v", tt.method, tt.path, rec.Code, rec.Body, rec.Header())
		}
		if tt.body == "run()" && !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") {
			t.Errorf("%s has type %s", tt.path, rec.Header().Get("Content-Type"))
		}
	}
}

func TestStaticUIRequiresIndex(t *testing.T) {
	for _, dir := range []string{t.TempDir(), filepath.Join(t.TempDir(), "missing")} {
		if _, err := newStaticHandler(dir); err == nil {
			t.Errorf("%s was accepted", dir)
		}
	}
}
