package updater

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestUpdateVersionCompare(t *testing.T) {
	for _, tt := range []struct {
		latest, current string
		want            bool
	}{
		{"v1.0.0", "dev", true},
		{"v0.0.1", "0.1.0-dev", true},
		{"v0.1.0", "", true},
		{"v1.0.0", "main", true},
		{"v1.0.1", "v1.0.0", true},
		{"v1.10.0", "v1.9.0", true}, // by value, not as text
		{"v2.0.0", "1.99.99", true},
		{"v1.0.0", "v1.0.0-rc.1", true},
		{"v1.0.0-rc.10", "v1.0.0-rc.9", true},
		{"v1.0.0-rc.1", "v1.0.0-beta", true},
		{"v1.0.0-rc.1", "v1.0.0-rc", true},
		{"v1.0.0-x", "v1.0.0-1", true},
		{"v1.0.0", "v1.0.0", false},
		{"v1.0.0+build2", "v1.0.0+build1", false},
		{"v1.0.0", "v1.0.1", false},
		{"v1.0.0-rc.1", "v1.0.0", false},
		{"latest", "v1.0.0", false},
		{"v1.0", "dev", false},
		{"v01.0.0", "dev", false},
	} {
		if got := newer(tt.latest, tt.current); got != tt.want {
			t.Errorf("newer(%q, %q) = %v, want %v", tt.latest, tt.current, got, tt.want)
		}
	}
}

// github is a server with one release. Tests change its fields before the first request.
type github struct {
	*httptest.Server
	tag    string
	notes  string
	status int
	assets map[string][]byte
	hits   atomic.Int32 // downloads of assets
}

type entry struct {
	name, content string
	kind          byte // 0 means a regular file
}

func archive(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	w := tar.NewWriter(gz)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: 0o644, Size: int64(len(e.content)), Typeflag: e.kind}
		switch e.kind {
		case 0:
			h.Typeflag = tar.TypeReg
		case tar.TypeSymlink:
			h.Linkname = "/etc"
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, e.content); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(w.Close(), gz.Close()); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// sign writes the SHA256SUMS that match the current assets.
func (g *github) sign() {
	var b strings.Builder
	for name, data := range g.assets {
		if name != checksumsAsset {
			fmt.Fprintf(&b, "%x  %s\n", sha256.Sum256(data), name)
		}
	}
	g.assets[checksumsAsset] = []byte(b.String())
}

func newGitHub(t *testing.T) *github {
	t.Helper()
	g := &github{tag: "v1.2.3", notes: "notes", status: http.StatusOK, assets: map[string][]byte{
		binaryAsset(): []byte("new binary"),
		// The layout of "tar -C dist -czf ... .".
		frontendAsset: archive(t, entry{name: "./", kind: tar.TypeDir}, entry{name: "./index.html", content: "new ui"},
			entry{name: "./assets/", kind: tar.TypeDir}, entry{name: "./assets/app.js", content: "js"}),
	}}
	g.sign()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/NeciMNK/Orbita/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != "application/vnd.github+json" || r.UserAgent() == "" {
			t.Errorf("unexpected headers: %v", r.Header)
		}
		w.WriteHeader(g.status)
		var assets []string
		for name := range g.assets {
			assets = append(assets, fmt.Sprintf(`{"name":%q,"browser_download_url":"http://%s/dl/%s"}`, name, r.Host, name))
		}
		fmt.Fprintf(w, `{"tag_name":%q,"html_url":"http://%s/release","published_at":"2030-01-02T03:04:05Z","body":%q,"assets":[%s]}`,
			g.tag, r.Host, g.notes, strings.Join(assets, ","))
	})
	mux.HandleFunc("GET /dl/{name}", func(w http.ResponseWriter, r *http.Request) {
		g.hits.Add(1)
		_, _ = w.Write(g.assets[r.PathValue("name")])
	})
	g.Server = httptest.NewServer(mux)
	t.Cleanup(g.Close)
	return g
}

// installation is a panel on disk with version v1.0.0.
type installation struct {
	t                    *testing.T
	root, binary, static string
	*Manager
}

func install(t *testing.T, g *github) *installation {
	t.Helper()
	// Resolved, because the temporary directory may be a link or a short Windows name.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	i := &installation{t: t, root: root, binary: filepath.Join(root, "bin", "orbita-panel"), static: filepath.Join(root, "srv", "dist")}
	for path, content := range map[string]string{i.binary: "old binary", filepath.Join(i.static, "index.html"): "old ui"} {
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(content), 0o755)); err != nil {
			t.Fatal(err)
		}
	}
	i.Manager, err = New(Options{
		CurrentVersion: "v1.0.0", BinaryPath: i.binary, StaticDir: i.static, DataDir: filepath.Join(root, "data"),
		APIBaseURL: g.URL, HTTPClient: g.Client(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	i.goos = "linux" // the swap itself works everywhere, so test it on every platform
	return i
}

func (i *installation) wantFile(path, content string) {
	i.t.Helper()
	if got, err := os.ReadFile(path); err != nil || string(got) != content {
		i.t.Errorf("%s contains %q (%v), want %q", path, got, err, content)
	}
}

// wantUntouched checks that a failed update changed nothing and left nothing behind.
func (i *installation) wantUntouched() {
	i.t.Helper()
	i.wantFile(i.binary, "old binary")
	i.wantFile(filepath.Join(i.static, "index.html"), "old ui")
	i.wantEntries(filepath.Dir(i.binary), 1)
	i.wantEntries(filepath.Dir(i.static), 1)
	i.wantNoDownloads()
	if i.Status().RestartRequired {
		i.t.Error("a restart is required after a failed update")
	}
}

func (i *installation) wantEntries(dir string, want int) {
	i.t.Helper()
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != want {
		i.t.Errorf("%s: got %v (%v), want %d entries", dir, entries, err, want)
	}
}

func (i *installation) wantNoDownloads() {
	i.t.Helper()
	if entries, _ := os.ReadDir(filepath.Join(i.root, "data", "tmp")); len(entries) != 0 {
		i.t.Errorf("downloads remain: %v", entries)
	}
}

func TestUpdateCheck(t *testing.T) {
	g := newGitHub(t)
	g.notes = strings.Repeat("я", maxNotesBytes)
	m := install(t, g)
	if s := m.Status(); s.CurrentVersion != "v1.0.0" || s.CheckedAt != nil || s.UpdateAvailable {
		t.Errorf("unexpected status before the check: %+v", s)
	}
	s, err := m.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s.LatestVersion != "v1.2.3" || !s.UpdateAvailable || s.ReleaseURL != g.URL+"/release" || s.CheckedAt == nil ||
		s.PublishedAt == nil || s.PublishedAt.Year() != 2030 || s.LastError != "" {
		t.Errorf("unexpected status: %+v", s)
	}
	if len(s.ReleaseNotes) > maxNotesBytes+len("…") || strings.ContainsRune(s.ReleaseNotes, '\uFFFD') {
		t.Errorf("the notes are not cut cleanly: %d bytes", len(s.ReleaseNotes))
	}

	// A failure keeps the known release.
	g.status = http.StatusForbidden
	if s, err = m.Check(context.Background()); err == nil || !strings.Contains(s.LastError, "403") || s.LatestVersion != "v1.2.3" || !s.UpdateAvailable {
		t.Errorf("unexpected status after a failure: %+v, %v", s, err)
	}
	g.status, g.tag = http.StatusOK, "nightly"
	if _, err := m.Check(context.Background()); err == nil {
		t.Error("a tag that is no version was accepted")
	}
	g.tag, g.notes = "v1.2.3", strings.Repeat("x", maxReleaseBytes)
	if _, err := m.Check(context.Background()); err == nil {
		t.Error("an oversized answer was accepted")
	}
}

func TestUpdateApply(t *testing.T) {
	g := newGitHub(t)
	m := install(t, g)
	result, err := m.Apply(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := (Result{Status: StatusApplied, PreviousVersion: "v1.0.0", Version: "v1.2.3"}); result != want {
		t.Errorf("got %+v, want %+v", result, want)
	}
	m.wantFile(m.binary, "new binary")
	m.wantFile(m.binary+backupSuffix, "old binary")
	m.wantFile(filepath.Join(m.static, "index.html"), "new ui")
	m.wantFile(filepath.Join(m.static, "assets", "app.js"), "js")
	m.wantFile(filepath.Join(m.static+backupSuffix, "index.html"), "old ui")
	m.wantEntries(filepath.Dir(m.binary), 2)
	m.wantEntries(filepath.Dir(m.static), 2)
	m.wantNoDownloads()
	if info, err := os.Stat(m.binary); err != nil || os.PathSeparator == '/' && info.Mode().Perm() != 0o755 {
		t.Errorf("unexpected mode: %v, %v", info, err)
	}
	// A second round would overwrite the backup of the version that still runs.
	if _, err := m.Apply(context.Background()); !errors.Is(err, ErrRestartRequired) {
		t.Errorf("a second update returned %v", err)
	}
}

func TestUpdateApplyReplacesOldBackup(t *testing.T) {
	m := install(t, newGitHub(t))
	stale := filepath.Join(m.static+backupSuffix, "stale.js")
	if err := errors.Join(os.MkdirAll(filepath.Dir(stale), 0o755), os.WriteFile(stale, nil, 0o644),
		os.WriteFile(m.binary+backupSuffix, []byte("ancient"), 0o755)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.wantFile(m.binary+backupSuffix, "old binary")
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the old backup was merged: %v", err)
	}
}

func TestUpdateApplyWithoutUI(t *testing.T) {
	g := newGitHub(t)
	m := install(t, g)
	m.opts.StaticDir = ""
	if _, err := m.Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.wantFile(m.binary, "new binary")
	m.wantFile(filepath.Join(m.static, "index.html"), "old ui")
	if n := g.hits.Load(); n != 2 {
		t.Errorf("%d assets were downloaded, want 2", n)
	}
}

func TestUpdateApplyRejectsTampering(t *testing.T) {
	for name, tamper := range map[string]func(g *github){
		"binary":   func(g *github) { g.assets[binaryAsset()] = []byte("evil binary") },
		"frontend": func(g *github) { g.assets[frontendAsset] = archive(t, entry{name: "index.html", content: "evil"}) },
		"missing entry": func(g *github) {
			g.assets[checksumsAsset] = bytes.ReplaceAll(g.assets[checksumsAsset], []byte(frontendAsset), []byte("other"))
		},
		"duplicate entry": func(g *github) {
			g.assets[checksumsAsset] = append(g.assets[checksumsAsset], g.assets[checksumsAsset]...)
		},
		"malformed digest": func(g *github) {
			g.assets[checksumsAsset] = []byte("abc  " + binaryAsset() + "\nabc  " + frontendAsset + "\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGitHub(t)
			tamper(g)
			m := install(t, g)
			if _, err := m.Apply(context.Background()); !errors.Is(err, ErrChecksum) {
				t.Errorf("got %v, want ErrChecksum", err)
			}
			m.wantUntouched()
		})
	}
}

// TestUpdateApplyRejectsArchives covers archives with a valid checksum that must not be unpacked.
func TestUpdateApplyRejectsArchives(t *testing.T) {
	index := entry{name: "index.html", content: "x"}
	for name, data := range map[string][]byte{
		"path traversal": archive(t, index, entry{name: "../evil", content: "x"}),
		"absolute path":  archive(t, index, entry{name: "/evil", content: "x"}),
		"symbolic link":  archive(t, index, entry{name: "link", kind: tar.TypeSymlink}),
		"duplicate file": archive(t, index, index),
		"no index.html":  archive(t, entry{name: "app.js", content: "x"}),
		"no archive":     []byte("x"),
	} {
		t.Run(name, func(t *testing.T) {
			g := newGitHub(t)
			g.assets[frontendAsset] = data
			g.sign()
			m := install(t, g)
			if _, err := m.Apply(context.Background()); err == nil {
				t.Error("the archive was accepted")
			}
			m.wantUntouched()
		})
	}
}

func TestUpdateApplyRefusals(t *testing.T) {
	g := newGitHub(t)
	m := install(t, g)

	m.goos = "windows"
	if _, err := m.Apply(context.Background()); !errors.Is(err, ErrUnsupported) {
		t.Errorf("other platform: got %v", err)
	}
	m.goos = "linux"

	m.applyMu.Lock()
	if _, err := m.Apply(context.Background()); !errors.Is(err, ErrBusy) {
		t.Errorf("concurrent update: got %v", err)
	}
	m.applyMu.Unlock()

	// A missing directory stands for a read-only one, which root could write to anyway.
	m.opts.BinaryPath = filepath.Join(m.root, "missing", "orbita-panel")
	if _, err := m.Apply(context.Background()); !errors.Is(err, ErrNotWritable) {
		t.Errorf("not writable: got %v", err)
	}
	m.opts.BinaryPath = m.binary

	g.tag = "v1.0.0"
	if _, err := m.Apply(context.Background()); !errors.Is(err, ErrNoUpdate) {
		t.Errorf("same version: got %v", err)
	}
	if n := g.hits.Load(); n != 0 {
		t.Errorf("%d assets were downloaded", n)
	}
	m.wantUntouched()
}

// TestUpdateRollsBackUI makes the last step fail and expects the web UI of the old binary back.
func TestUpdateRollsBackUI(t *testing.T) {
	m := install(t, newGitHub(t))
	// A directory with content in the place of the backup cannot be removed like a file.
	if err := os.MkdirAll(filepath.Join(m.binary+backupSuffix, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Apply(context.Background()); err == nil {
		t.Fatal("the update succeeded")
	}
	m.wantFile(m.binary, "old binary")
	m.wantFile(filepath.Join(m.static, "index.html"), "old ui")
	m.wantEntries(filepath.Dir(m.static), 1)
}

// TestUpdateUsesProxyClient checks that every request goes through the given client. The API has a
// name that does not resolve, so only the proxy can reach it.
func TestUpdateUsesProxyClient(t *testing.T) {
	g := newGitHub(t)
	m := install(t, g)
	proxy, err := url.Parse(g.URL)
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{Proxy: http.ProxyURL(proxy)}
	t.Cleanup(transport.CloseIdleConnections)
	m.Manager, err = New(Options{
		CurrentVersion: "dev", BinaryPath: m.binary, StaticDir: m.static, DataDir: m.root,
		APIBaseURL: "http://api.github.invalid", HTTPClient: &http.Client{Transport: transport},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	m.goos = "linux"
	if _, err := m.Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.wantFile(m.binary, "new binary")
}

// TestUpdateRefusesOtherSchemes covers the downgrade from HTTPS, here with the schemes reversed.
func TestUpdateRefusesOtherSchemes(t *testing.T) {
	m := install(t, newGitHub(t))
	redirect := httptest.NewServer(http.RedirectHandler("https://example.invalid/", http.StatusFound))
	defer redirect.Close()
	for _, target := range []string{"https://example.invalid/", redirect.URL} {
		if _, err := m.get(context.Background(), target, "*/*"); err == nil || !strings.Contains(err.Error(), "refusing") {
			t.Errorf("%s: got %v", target, err)
		}
	}
}

func TestUpdateRunStopsWithContext(t *testing.T) {
	m := install(t, newGitHub(t))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m.Run(ctx) // hangs if the context is ignored
}
