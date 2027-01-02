package api

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NeciMNK/orbita/internal/auth"
	"github.com/NeciMNK/orbita/internal/edgeproxy"
)

const decoySitePath = "/settings/decoy-site"

// siteZip returns a .zip archive with one page per name.
func siteZip(t *testing.T, content string, names ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, name := range names {
		part, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(part, content); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// siteTar returns a .tar.gz archive with a page and a symbolic link if link is not empty.
func siteTar(t *testing.T, link string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	w := tar.NewWriter(gz)
	err := w.WriteHeader(&tar.Header{Name: "index.html", Typeflag: tar.TypeReg, Mode: 0o644, Size: 2})
	if err == nil {
		_, err = io.WriteString(w, "hi")
	}
	if err == nil && link != "" {
		err = w.WriteHeader(&tar.Header{Name: "link", Linkname: link, Typeflag: tar.TypeSymlink})
	}
	if err = errors.Join(err, w.Close(), gz.Close()); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// uploadRequest builds the request of a browser. cookies may be nil.
func uploadRequest(t *testing.T, field, filename string, data []byte, cookies []*http.Cookie) *http.Request {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	_ = form.WriteField("comment", "ignored")
	part, err := form.CreateFormFile(field, filename)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(data)
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/api/v1"+decoySitePath, &body)
	r.Header.Set("Content-Type", form.FormDataContentType())
	for _, cookie := range cookies {
		r.AddCookie(cookie)
		if cookie.Name == (auth.Cookies{}).CSRFName() {
			r.Header.Set(auth.CSRFHeader, cookie.Value)
		}
	}
	return r
}

func serve(handler http.Handler, r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, r)
	return rec
}

func TestDecoySiteLifecycle(t *testing.T) {
	p := newPanel(t)
	archive := filepath.Join(p.dir, decoyArchiveFile)
	get := func(p *panel) decoySiteInfo {
		t.Helper()
		return call[decoySiteInfo](p.testAPI, "GET", decoySitePath, "", http.StatusOK)
	}
	if got := get(p); got != (decoySiteInfo{}) {
		t.Errorf("unexpected defaults: %+v", got)
	}
	p.wantError("DELETE", decoySitePath, "", http.StatusNotFound)

	data := siteTar(t, "")
	sum := sha256.Sum256(data)
	rec := serve(p.handler, uploadRequest(t, "file", "Мой сайт.tar.gz", data, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body)
	}
	var info decoySiteInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	if !info.Configured || info.Filename != "Мой сайт.tar.gz" || info.SizeBytes != int64(len(data)) || info.SHA256 != hex.EncodeToString(sum[:]) || info.UploadedAt == nil {
		t.Errorf("unexpected answer: %+v", info)
	}
	if stored, err := os.ReadFile(archive); err != nil || !bytes.Equal(stored, data) {
		t.Errorf("the archive was not stored (%v)", err)
	}

	// A refused upload changes nothing.
	page := siteZip(t, "x", "index.html")
	for name, test := range map[string]struct {
		field, filename string
		data            []byte
		status          int
	}{
		"traversal":    {"file", "a.zip", siteZip(t, "x", "index.html", "../evil"), http.StatusBadRequest},
		"absolute":     {"file", "a.zip", siteZip(t, "x", "/etc/evil"), http.StatusBadRequest},
		"symlink":      {"file", "a.tgz", siteTar(t, "/etc/passwd"), http.StatusBadRequest},
		"no files":     {"file", "a.zip", siteZip(t, "", "empty/"), http.StatusBadRequest},
		"no archive":   {"file", "a.zip", []byte("<html>"), http.StatusBadRequest},
		"extension":    {"file", "a.html", page, http.StatusBadRequest},
		"no name":      {"file", "", page, http.StatusBadRequest},
		"other field":  {"data", "a.zip", page, http.StatusBadRequest},
		"just too big": {"file", "a.zip", make([]byte, edgeproxy.MaxDecoyArchive+1), http.StatusRequestEntityTooLarge},
		"far too big":  {"file", "a.zip", make([]byte, maxDecoyForm+1), http.StatusRequestEntityTooLarge},
	} {
		if rec := serve(p.handler, uploadRequest(t, test.field, test.filename, test.data, nil)); rec.Code != test.status {
			t.Errorf("%s: got %d %s, want %d", name, rec.Code, rec.Body, test.status)
		}
	}
	p.wantError("POST", decoySitePath, `{}`, http.StatusUnsupportedMediaType)
	if got := get(p); got.SHA256 != info.SHA256 {
		t.Errorf("a refused upload changed the site: %+v", got)
	}

	// It survives a restart, and another upload replaces it.
	p = p.restart()
	if got := get(p); got.SHA256 != info.SHA256 || got.Filename != info.Filename || !got.UploadedAt.Equal(*info.UploadedAt) {
		t.Errorf("after a restart: %+v, want %+v", got, info)
	}
	if rec := serve(p.handler, uploadRequest(t, "file", `C:\Users\me\site.ZIP`, page, nil)); rec.Code != http.StatusOK {
		t.Errorf("second upload: %d %s", rec.Code, rec.Body)
	}
	if got := get(p); got.Filename != "site.ZIP" || got.SHA256 == info.SHA256 {
		t.Errorf("unexpected site: %+v", got)
	}

	// An archive that does not fit to the state, as after restoring a backup, is not offered.
	if err := os.WriteFile(archive, data, 0o600); err != nil {
		t.Fatal(err)
	}
	p = p.restart()
	if got := get(p); got.Configured {
		t.Errorf("a wrong archive is offered: %+v", got)
	}
	if rec := serve(p.handler, uploadRequest(t, "file", "site.zip", page, nil)); rec.Code != http.StatusOK {
		t.Fatalf("third upload: %d %s", rec.Code, rec.Body)
	}
	call[map[string]string](p.testAPI, "DELETE", decoySitePath, "", http.StatusOK)
	if _, err := os.Stat(archive); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the archive remains (%v)", err)
	}
	if got := get(p.restart()); got.Configured {
		t.Errorf("the site is back after a restart: %+v", got)
	}

	// Without a data directory there is no place for it.
	memory := newTestAPI(t)
	if rec := serve(memory.handler, uploadRequest(t, "file", "site.zip", page, nil)); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("without a directory: got %d", rec.Code)
	}
}

func TestDecoySiteRoles(t *testing.T) {
	a := newScopedAPI(t)
	nodeAdmin := a.limited("node_admin")
	if err := a.store.OpenState(StateOptions{Dir: t.TempDir(), Nodes: a.hub}); err != nil {
		t.Fatal(err)
	}
	page := siteZip(t, "x", "index.html")
	upload := func(c *client) int {
		return serve(a.handler, uploadRequest(t, "file", "site.zip", page, c.cookies)).Code
	}
	for name, c := range map[string]*client{"operator": a.login("operator"), "node_admin": nodeAdmin} {
		c.want("GET", decoySitePath, "", http.StatusOK)
		c.want("DELETE", decoySitePath, "", http.StatusForbidden)
		if code := upload(c); code != http.StatusForbidden {
			t.Errorf("upload by %s: got %d", name, code)
		}
	}
	a.login("viewer").want("GET", decoySitePath, "", http.StatusForbidden)
	(&client{authAPI: a.authAPI, ip: "192.0.2.9"}).want("GET", decoySitePath, "", http.StatusUnauthorized)

	// A form of another site has the cookies, but not the token.
	r := uploadRequest(t, "file", "site.zip", page, a.owner.cookies)
	r.Header.Del(auth.CSRFHeader)
	if rec := serve(a.handler, r); rec.Code != http.StatusForbidden {
		t.Errorf("upload without a CSRF token: got %d", rec.Code)
	}
	if code := upload(a.owner); code != http.StatusOK {
		t.Errorf("upload by the owner: got %d", code)
	}
	if got := decode[decoySiteInfo](t, nodeAdmin.want("GET", decoySitePath, "", http.StatusOK)); !got.Configured {
		t.Errorf("unexpected site: %+v", got)
	}
	// The download for agents is no part of the public API, not even for owners.
	a.owner.want("GET", "/agent/decoy-site", "", http.StatusNotFound)
}

// TestDecoySiteDownload connects the panel to the sync of a node.
func TestDecoySiteDownload(t *testing.T) {
	p := newPanel(t)
	node := p.addNode("n1", "DE")
	handler := NewAgentHandler(p.store, p.hub, slog.New(slog.NewTextHandler(io.Discard, nil)))
	request := func(cert *x509.Certificate) *http.Request {
		r := httptest.NewRequest("GET", edgeproxy.DecoyPath, nil)
		r.TLS = nil
		if cert != nil {
			r.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{cert}}}
		}
		return r
	}
	if rec := serve(handler, request(nil)); rec.Code != http.StatusUnauthorized {
		t.Errorf("without a certificate: got %d", rec.Code)
	}
	if rec := serve(handler, request(&x509.Certificate{})); rec.Code != http.StatusForbidden {
		t.Errorf("with a foreign certificate: got %d", rec.Code)
	}
	if rec := serve(handler, request(p.certs[node])); rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Errorf("without a site: got %d %q", rec.Code, rec.Body)
	}
	// The endpoints of the hub are still there.
	sync := httptest.NewRequest("POST", "/node/v1/sync", strings.NewReader("{}"))
	sync.TLS = request(p.certs[node]).TLS
	if rec := serve(handler, sync); rec.Code != http.StatusOK {
		t.Errorf("sync: got %d %s", rec.Code, rec.Body)
	}

	// A server that takes the client certificate for granted stands in for the mTLS listener.
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.TLS.VerifiedChains = request(p.certs[node]).TLS.VerifiedChains
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	dir := filepath.Join(t.TempDir(), "decoy")
	decoy, err := edgeproxy.NewDecoySync(edgeproxy.DecoyOptions{
		Client: server.Client(), Endpoints: []string{strings.TrimPrefix(server.URL, "https://")}, Dir: dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	deploy := func(want bool) {
		t.Helper()
		if changed, err := decoy.Sync(context.Background()); err != nil || changed != want {
			t.Errorf("got %v, %v; want %v", changed, err, want)
		}
	}
	deploy(false)
	for _, content := range []string{"one", "two"} {
		data := siteZip(t, content, "index.html")
		if rec := serve(p.handler, uploadRequest(t, "file", "Сайт.zip", data, nil)); rec.Code != http.StatusOK {
			t.Fatalf("upload: %d %s", rec.Code, rec.Body)
		}
		rec := serve(handler, request(p.certs[node]))
		sum := fmt.Sprintf("%x", sha256.Sum256(data))
		if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), data) || rec.Header().Get(edgeproxy.DecoySHA256Header) != sum ||
			rec.Header().Get(edgeproxy.DecoyFilenameHeader) != "%D0%A1%D0%B0%D0%B9%D1%82.zip" {
			t.Errorf("unexpected download: %d %v", rec.Code, rec.Header())
		}
		deploy(true)
		deploy(false)
		if got, err := os.ReadFile(filepath.Join(dir, "index.html")); err != nil || string(got) != content {
			t.Errorf("got %q, %v; want %q", got, err, content)
		}
	}
	call[map[string]string](p.testAPI, "DELETE", decoySitePath, "", http.StatusOK)
	deploy(false)
	if _, err := os.Stat(filepath.Join(dir, "index.html")); err != nil {
		t.Errorf("deleting the archive removed the deployed site: %v", err)
	}
}
