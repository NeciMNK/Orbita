package main

// This file serves the built web UI, so that a single container is enough. Everything
// below /api/ stays with the API handler. The base path of the panel has been removed from the
// URLs before; see api.MemoryStore.BasePathHandler.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/NeciMNK/orbita/internal/api"
)

const indexFile = "index.html"

// contentTypes fixes the types of the files in a Vite build. The mime package asks the
// operating system, and some Windows registries map .js to text/plain, which browsers
// refuse to run because of the nosniff header.
var contentTypes = map[string]string{
	".css": "text/css; charset=utf-8", ".html": "text/html; charset=utf-8", ".ico": "image/x-icon",
	".js": "text/javascript; charset=utf-8", ".json": "application/json", ".map": "application/json",
	".png": "image/png", ".svg": "image/svg+xml", ".txt": "text/plain; charset=utf-8",
	".webmanifest": "application/manifest+json", ".woff2": "font/woff2",
}

// staticHandler serves files from one directory and index.html for all other paths, so
// that a reload works on every page of the single-page application.
type staticHandler struct {
	root  *os.Root
	files fs.FS // the content of root
}

// newStaticHandler opens the directory and makes sure that it contains a web UI.
func newStaticHandler(dir string) (*staticHandler, error) {
	// os.Root refuses to leave the directory, even through a symbolic link. The data
	// directory with the CA key may be right next to it.
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	h := &staticHandler{root: root, files: root.FS()}
	index, _, err := h.open(indexFile)
	if err != nil {
		h.close()
		return nil, fmt.Errorf("%s contains no usable %s, build the frontend first: %w", dir, indexFile, err)
	}
	_ = index.Close()
	return h, nil
}

// close releases the directory. Requests after it are answered with an error.
func (h *staticHandler) close() { _ = h.root.Close() }

// open returns the content and modification time of a regular file.
func (h *staticHandler) open(name string) (io.ReadSeekCloser, time.Time, error) {
	file, err := h.files.Open(name)
	if err != nil {
		return nil, time.Time{}, err
	}
	info, err := file.Stat()
	content, ok := file.(io.ReadSeekCloser)
	if err != nil || !ok || !info.Mode().IsRegular() {
		// Directories are not listed.
		_ = file.Close()
		return nil, time.Time{}, errors.New("not a regular file")
	}
	return content, info.ModTime(), nil
}

// assetLink matches the links of index.html to files of the build, which Vite writes relative to
// the page ("./assets/x.js") and older builds relative to the root ("/assets/x.js").
var assetLink = regexp.MustCompile(`\b(src|href)="\.?/([^/"])`)

// withBasePath adapts index.html to the base path, so that one build works below any. Links become
// absolute, since the page is also the answer for deeper paths such as /users/42. The script tells
// the UI where the API is; see frontend/src/api/client.ts. base is free of special characters.
func withBasePath(page []byte, base string) []byte {
	page = assetLink.ReplaceAll(page, []byte(`${1}="`+base+`/${2}`))
	if base == "" {
		return page
	}
	script := []byte(`<script>window.__ORBITA_BASE_PATH__="` + base + `";</script>`)
	// Before all other scripts, which read the variable when they start.
	if i := bytes.Index(page, []byte("<head>")); i >= 0 {
		return slices.Insert(page, i+len("<head>"), script...)
	}
	return append(script, page...)
}

// ServeHTTP implements http.Handler.
func (h *staticHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	content, modified, err := h.open(name) // refuses "" and names that are not local
	if err != nil {
		name = indexFile
		if content, modified, err = h.open(name); err != nil {
			http.Error(w, "the web UI is not available", http.StatusInternalServerError)
			return
		}
	}
	defer func() { _ = content.Close() }()
	var body io.ReadSeeker = content
	if name == indexFile {
		page, err := io.ReadAll(content)
		if err != nil {
			http.Error(w, "the web UI is not available", http.StatusInternalServerError)
			return
		}
		// No modification time: the page also changes with the base path, and a 304 would make
		// the browser keep the old one.
		body, modified = bytes.NewReader(withBasePath(page, api.RequestBasePath(r.Context()))), time.Time{}
	}

	header := w.Header()
	if contentType, ok := contentTypes[strings.ToLower(path.Ext(name))]; ok {
		header.Set("Content-Type", contentType)
	}
	// Decided by the served file, not by the URL: a missing asset falls back to index.html,
	// which must not be cached under the name of the asset.
	switch {
	case strings.HasPrefix(name, "assets/"):
		// Vite puts a content hash into these names, so their content never changes.
		header.Set("Cache-Control", "public, max-age=31536000, immutable")
	case name == indexFile:
		// It names the current assets. A stored copy would keep the old UI after an update.
		header.Set("Cache-Control", "no-cache, no-store, must-revalidate")
	default:
		// Files such as the favicon have no hash; they may be stored but must be revalidated.
		header.Set("Cache-Control", "no-cache")
	}
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Referrer-Policy", "same-origin")
	// Other sites must not embed the panel and trick a logged-in admin into clicking.
	header.Set("Content-Security-Policy", "frame-ancestors 'none'")
	http.ServeContent(w, r, name, modified, body)
}

// withUI sends requests below /api/ to the API and all others to the UI. Without a UI,
// the API handler gets everything. Unknown API paths never return index.html, which
// clients would try to parse as JSON.
func withUI(ui, apiHandler http.Handler) http.Handler {
	if ui == nil {
		return apiHandler
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Cleaned like in the UI handler, so that "//api/v1" is not a third case.
		if p := path.Clean("/" + r.URL.Path); p == "/api" || strings.HasPrefix(p, "/api/") {
			apiHandler.ServeHTTP(w, r)
			return
		}
		ui.ServeHTTP(w, r)
	})
}
