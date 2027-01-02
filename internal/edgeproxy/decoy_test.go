package edgeproxy

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// decoyFile is an entry of a test archive. A name with a slash at the end is a directory.
type decoyFile struct {
	name, content string
	typeflag      byte // tar only; 0 means by name
	link          bool // zip only
}

func tarGzip(t *testing.T, files ...decoyFile) []byte {
	t.Helper()
	var buf bytes.Buffer
	zipped := gzip.NewWriter(&buf)
	w := tar.NewWriter(zipped)
	for _, f := range files {
		h := &tar.Header{Name: f.name, Typeflag: f.typeflag, Mode: 0o600, Size: int64(len(f.content))}
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
			if strings.HasSuffix(f.name, "/") {
				h.Typeflag = tar.TypeDir
			}
		}
		if h.Typeflag == tar.TypeSymlink || h.Typeflag == tar.TypeLink {
			h.Linkname = "/etc/passwd"
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, f.content); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(w.Close(), zipped.Close()); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func zipped(t *testing.T, files ...decoyFile) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, f := range files {
		h := &zip.FileHeader{Name: f.name, Method: zip.Deflate}
		if f.link {
			h.SetMode(fs.ModeSymlink | 0o777)
		}
		part, err := w.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(part, f.content); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCheckDecoyArchive(t *testing.T) {
	index := decoyFile{name: "index.html", content: "<h1>hi</h1>"}
	for name, files := range map[string][]decoyFile{
		"plain":            {index},
		"own directory":    {{name: "./"}, {name: "./index.html", content: "x"}, {name: "./css/"}, {name: "./css/a.css", content: "y"}},
		"no directories":   {{name: "a/b/c.txt", content: "x"}, {name: "a/b/d.txt"}},
		"late directory":   {{name: "a/b.txt", content: "x"}, {name: "a/"}},
		"dots in the name": {{name: "a..b/..c.txt", content: "x"}},
		"other alphabets":  {{name: "картинки/фото 1.jpg", content: "x"}},
	} {
		for format, data := range map[string][]byte{"tar.gz": tarGzip(t, files...), "zip": zipped(t, files...)} {
			if err := CheckDecoyArchive(data); err != nil {
				t.Errorf("%s, %s: %v", name, format, err)
			}
		}
	}

	deep := strings.Repeat("a/", maxDecoyDepth) + "b"
	for name, files := range map[string][]decoyFile{
		"no files":          {{name: "empty/"}},
		"nothing":           {},
		"parent":            {index, {name: "../evil", content: "x"}},
		"hidden parent":     {index, {name: "a/../../evil", content: "x"}},
		"harmless parent":   {index, {name: "a/../b", content: "x"}},
		"parent directory":  {index, {name: "../"}},
		"absolute":          {index, {name: "/etc/passwd", content: "x"}},
		"drive":             {index, {name: "C:/evil", content: "x"}},
		"backslash":         {index, {name: `..\evil`, content: "x"}},
		"control character": {index, {name: "a\nb", content: "x"}},
		"too deep":          {index, {name: deep, content: "x"}},
		"too long":          {index, {name: strings.Repeat("a", maxDecoyPath+1), content: "x"}},
		"twice":             {index, index},
		"file as directory": {{name: "a", content: "x"}, {name: "a/b", content: "x"}},
		"directory as file": {{name: "a/b", content: "x"}, {name: "a", content: "x"}},
		"marker":            {index, {name: "./.Orbita-decoy.sha256", content: "x"}},
	} {
		for format, data := range map[string][]byte{"tar.gz": tarGzip(t, files...), "zip": zipped(t, files...)} {
			if err := CheckDecoyArchive(data); !errors.Is(err, ErrDecoyArchive) {
				t.Errorf("%s, %s: got %v", name, format, err)
			}
		}
	}

	valid := tarGzip(t, index)
	damaged := bytes.Clone(valid)
	damaged[len(damaged)-6] ^= 1 // the checksum of gzip, after the end of the tar archive
	for name, data := range map[string][]byte{
		"empty": nil, "HTML": []byte("<html>"), "truncated": valid[:len(valid)/2], "checksum": damaged,
		"truncated zip": zipped(t, index)[:40], "too large": make([]byte, MaxDecoyArchive+1),
		"symlink":     tarGzip(t, index, decoyFile{name: "a", typeflag: tar.TypeSymlink}),
		"hard link":   tarGzip(t, index, decoyFile{name: "a", typeflag: tar.TypeLink}),
		"device":      tarGzip(t, index, decoyFile{name: "a", typeflag: tar.TypeChar}),
		"zip symlink": zipped(t, index, decoyFile{name: "a", content: "/etc/passwd", link: true}),
	} {
		if err := CheckDecoyArchive(data); !errors.Is(err, ErrDecoyArchive) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

// zeros is an endless source for archives that unpack to more than they seem to.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func TestDecoyBomb(t *testing.T) {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	part, err := w.Create("index.html")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.CopyN(part, zeros{}, maxDecoyContent+1); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := CheckDecoyArchive(buf.Bytes()); !errors.Is(err, ErrDecoyArchive) || !strings.Contains(err.Error(), "unpacks to more than") {
		t.Errorf("%d bytes: got %v", buf.Len(), err)
	}
	many := make([]decoyFile, maxDecoyEntries+1)
	for i := range many {
		many[i].name = fmt.Sprint(i)
	}
	if err := CheckDecoyArchive(tarGzip(t, many...)); !errors.Is(err, ErrDecoyArchive) {
		t.Errorf("too many entries: got %v", err)
	}
}

// decoyMaster is a master that offers an archive, or answers with status if that is not 0.
type decoyMaster struct {
	*httptest.Server
	archive   []byte
	sum       string // replaces the right one if not empty
	status    int
	downloads int
}

func newDecoyMaster(t *testing.T) *decoyMaster {
	t.Helper()
	m := &decoyMaster{}
	m.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sum := m.sum
		if sum == "" {
			hash := sha256.Sum256(m.archive)
			sum = hex.EncodeToString(hash[:])
		}
		switch {
		case r.URL.Path != DecoyPath || r.Method != http.MethodGet:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		case m.status != 0:
			w.WriteHeader(m.status)
		case r.Header.Get("If-None-Match") == `"`+sum+`"`:
			w.WriteHeader(http.StatusNotModified)
		default:
			m.downloads++
			w.Header().Set(DecoySHA256Header, sum)
			_, _ = w.Write(m.archive)
		}
	}))
	t.Cleanup(m.Close)
	return m
}

func (m *decoyMaster) endpoint() string { return strings.TrimPrefix(m.URL, "https://") }

func newTestSync(t *testing.T, dir string, masters ...*decoyMaster) *DecoySync {
	t.Helper()
	var endpoints []string
	for _, m := range masters {
		endpoints = append(endpoints, m.endpoint())
	}
	// All test servers share one certificate, so the client of the first trusts the others.
	d, err := NewDecoySync(DecoyOptions{
		Client: masters[0].Client(), Endpoints: endpoints, Dir: dir, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// wantTree compares the files below dir, without the marker.
func wantTree(t *testing.T, dir string, want map[string]string) {
	t.Helper()
	got := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || e.Name() == decoyMarker {
			return err
		}
		data, err := os.ReadFile(path)
		name, _ := filepath.Rel(dir, path)
		got[filepath.ToSlash(name)] = string(data)
		return err
	})
	if err != nil || fmt.Sprint(got) != fmt.Sprint(want) { // maps are printed in order
		t.Errorf("got files %v (%v), want %v", got, err, want)
	}
}

func TestDecoySync(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "www", "decoy") // the parent is created as well
	m := newDecoyMaster(t)
	d := newTestSync(t, dir, m)
	sync := func(want bool) {
		t.Helper()
		if changed, err := d.Sync(context.Background()); err != nil || changed != want {
			t.Errorf("got %v, %v; want %v", changed, err, want)
		}
	}

	for _, status := range []int{http.StatusNoContent, http.StatusNotFound} {
		m.status = status
		sync(false)
		if _, err := os.Stat(filepath.Dir(dir)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("status %d: something was created (%v)", status, err)
		}
	}

	m.status, m.archive = 0, tarGzip(t, decoyFile{name: "index.html", content: "one"}, decoyFile{name: "old/a.css", content: "css"})
	sync(true)
	wantTree(t, dir, map[string]string{"index.html": "one", "old/a.css": "css"})
	if runtime.GOOS != "windows" { // Nginx runs as another user
		for name, want := range map[string]fs.FileMode{".": 0o755, "old": 0o755, "index.html": 0o644} {
			if info, err := os.Stat(filepath.Join(dir, name)); err != nil || info.Mode().Perm() != want {
				t.Errorf("%s: unexpected mode %v (%v)", name, info, err)
			}
		}
	}
	sync(false)
	if m.downloads != 1 {
		t.Errorf("the same archive was downloaded %d times", m.downloads)
	}

	// Another archive replaces the site completely.
	m.archive = zipped(t, decoyFile{name: "index.html", content: "two"})
	sync(true)
	wantTree(t, dir, map[string]string{"index.html": "two"})

	// Deleting the archive on the panel leaves the site alone.
	m.status = http.StatusNoContent
	sync(false)
	wantTree(t, dir, map[string]string{"index.html": "two"})

	// A damaged marker is no reason to give up.
	m.status = 0
	if err := os.WriteFile(filepath.Join(dir, decoyMarker), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	sync(true)
	if entries, err := os.ReadDir(filepath.Dir(dir)); err != nil || len(entries) != 1 {
		t.Errorf("temporary directories remain: %v, %v", entries, err)
	}
}

func TestDecoySyncFailures(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "decoy")
	m := newDecoyMaster(t)
	d := newTestSync(t, dir, m)
	m.archive = tarGzip(t, decoyFile{name: "index.html", content: "good"})
	if _, err := d.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The node does not rely on the checks of the panel.
	evil := tarGzip(t, decoyFile{name: "index.html", content: "bad"}, decoyFile{name: "../evil", content: "x"})
	link := tarGzip(t, decoyFile{name: "index.html", content: "bad"}, decoyFile{name: "a", typeflag: tar.TypeSymlink})
	for name, change := range map[string]func(){
		"status":       func() { m.status = http.StatusInternalServerError },
		"wrong sum":    func() { m.sum = strings.Repeat("a", 64) },
		"invalid sum":  func() { m.sum = "x" },
		"traversal":    func() { m.archive = evil },
		"symlink":      func() { m.archive = link },
		"no archive":   func() { m.archive = []byte("<html>") },
		"large answer": func() { m.archive = make([]byte, MaxDecoyArchive+1) },
	} {
		m.status, m.sum, m.archive = 0, "", nil
		change()
		if changed, err := d.Sync(context.Background()); err == nil || changed {
			t.Errorf("%s: got %v, %v", name, changed, err)
		}
		wantTree(t, dir, map[string]string{"index.html": "good"})
		if entries, err := os.ReadDir(parent); err != nil || len(entries) != 1 {
			t.Errorf("%s: unexpected files: %v, %v", name, entries, err)
		}
	}

	// The next master helps out.
	second := newDecoyMaster(t)
	second.archive = tarGzip(t, decoyFile{name: "index.html", content: "second"})
	m.status = http.StatusInternalServerError
	if changed, err := newTestSync(t, dir, m, second).Sync(context.Background()); err != nil || !changed {
		t.Errorf("got %v, %v", changed, err)
	}
	wantTree(t, dir, map[string]string{"index.html": "second"})

	if _, err := NewDecoySync(DecoyOptions{}); err == nil {
		t.Error("a sync without a client was created")
	}
}

// TestRenderDecoy checks that Nginx serves the site on all names without a route for "/" and never
// in front of the panel.
func TestRenderDecoy(t *testing.T) {
	files, err := Render(Build(mixedInput()).Config)
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, server := range strings.Split(files.HTTP, "\nserver {\n") {
		served := strings.Contains(server, "root "+DefaultDecoyDir+";")
		want := strings.Contains(server, "listen 127.0.0.1:4443") && !strings.Contains(server, "server_name panel.example.com;")
		if served != want {
			t.Errorf("decoy site: got %v, want %v:\n%s", served, want, server)
		}
		if served {
			checked++
			wantParts(t, "http", server, "try_files /index.html @orbita_page;", "location @orbita_page {", `location ~ /\. {`,
				"try_files $uri $uri/index.html =404;")
		}
	}
	if checked < 3 { // the default server, the subscriptions and the host
		t.Errorf("only %d servers show the decoy site", checked)
	}
}
