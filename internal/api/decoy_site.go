package api

// This file stores the decoy site that an owner uploads and hands it to the nodes.
//
// Data flow: uploadDecoySite checks the archive completely with internal/edgeproxy and writes it to
// <data dir>/decoy-site.archive; the state only describes it. Agents poll NewAgentHandler on the
// mTLS listener, compare the SHA-256 and unpack the archive on their node.
//
// Boundary: the panel never unpacks the archive to its disk. Backups and the state for a new master
// contain only the description; checkDecoySite drops it where the archive is missing.

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/NeciMNK/orbita/internal/atomicfile"
	"github.com/NeciMNK/orbita/internal/edgeproxy"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
)

const (
	decoyArchiveFile = "decoy-site.archive"
	// maxDecoyForm leaves room for the boundaries and headers around the archive.
	maxDecoyForm       = edgeproxy.MaxDecoyArchive + 64<<10
	maxDecoyNameLength = 255
	// decoyTransferTimeout replaces the much shorter timeouts of the servers, which are meant for
	// small messages, for an archive on a slow connection.
	decoyTransferTimeout = 5 * time.Minute
)

var (
	errNoDataDir = errors.New("the panel has no data directory to keep the archive")

	sha256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// DecoySite describes the uploaded archive.
type DecoySite struct {
	Filename   string    `json:"filename"` // as uploaded, only for display
	SizeBytes  int64     `json:"size_bytes"`
	SHA256     string    `json:"sha256"` // lower-case hexadecimal
	UploadedAt time.Time `json:"uploaded_at"`
}

func (d DecoySite) valid() bool {
	return printableName(d.Filename, maxDecoyNameLength) && d.SizeBytes > 0 && sha256Pattern.MatchString(d.SHA256)
}

// decoyPath returns the path of the archive, or "" if the state is only kept in memory.
func (s *MemoryStore) decoyPath() string {
	if s.persist == nil || s.persist.path == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(s.persist.path), decoyArchiveFile)
}

// DecoySite returns the description of the archive. ok is false if there is none.
func (s *MemoryStore) DecoySite() (site DecoySite, ok bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.decoySite == nil {
		return DecoySite{}, false
	}
	return *s.decoySite, true
}

// SaveDecoySite replaces the archive. The caller must have checked it.
func (s *MemoryStore) SaveDecoySite(filename string, data []byte, actor Actor) (DecoySite, error) {
	path := s.decoyPath()
	if path == "" {
		return DecoySite{}, errNoDataDir
	}
	sum := sha256.Sum256(data)
	site := DecoySite{Filename: filename, SizeBytes: int64(len(data)), SHA256: hex.EncodeToString(sum[:]), UploadedAt: s.now().UTC()}
	s.decoyMu.Lock()
	defer s.decoyMu.Unlock()
	if err := atomicfile.Write(path, data, 0o600); err != nil {
		return DecoySite{}, fmt.Errorf("store the decoy site: %w", err)
	}
	s.mu.Lock()
	defer s.unlock()
	s.decoySite = &site
	s.record("settings.decoy_site.upload", "settings", "decoy_site", actor, map[string]any{
		"filename": site.Filename, "size_bytes": site.SizeBytes, "sha256": site.SHA256,
	})
	return site, nil
}

// DeleteDecoySite removes the archive. Nodes keep what they have deployed.
func (s *MemoryStore) DeleteDecoySite(actor Actor) error {
	s.decoyMu.Lock()
	defer s.decoyMu.Unlock()
	site, ok := s.DecoySite()
	if !ok {
		return fmt.Errorf("decoy site %w", errNotFound)
	}
	// The file first: if that fails, the description stays and the admin can try again.
	if err := os.Remove(s.decoyPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("delete the decoy site: %w", err)
	}
	s.mu.Lock()
	defer s.unlock()
	s.decoySite = nil
	s.record("settings.decoy_site.delete", "settings", "decoy_site", actor, map[string]any{"filename": site.Filename, "sha256": site.SHA256})
	return nil
}

// openDecoySite opens the archive together with its description. The file is nil if there is none.
// An upload in the meantime replaces the file and does not change the open one.
func (s *MemoryStore) openDecoySite() (*os.File, DecoySite, error) {
	s.decoyMu.RLock()
	defer s.decoyMu.RUnlock()
	site, ok := s.DecoySite()
	if !ok {
		return nil, DecoySite{}, nil
	}
	f, err := os.Open(s.decoyPath())
	return f, site, err
}

// checkDecoySite drops the description if the archive is missing or another one. That happens
// after restoring a backup, on a new master, and after a crash between the two writes of an upload.
// Nodes would otherwise ask for an archive that does not exist.
func (s *MemoryStore) checkDecoySite() error {
	site, ok := s.DecoySite()
	if !ok {
		return nil
	}
	data, err := os.ReadFile(s.decoyPath())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read the decoy site: %w", err)
	}
	if sum := sha256.Sum256(data); err == nil && hex.EncodeToString(sum[:]) == site.SHA256 {
		return nil
	}
	s.persist.opts.Logger.Warn("the archive of the decoy site is missing or does not match the state, upload it again",
		"filename", site.Filename, "path", s.decoyPath())
	s.mu.Lock()
	defer s.unlock()
	s.decoySite = nil
	s.touch()
	return nil
}

// ----- Endpoints -----

// decoySiteInfo is the DecoySite schema of api/openapi.yaml.
type decoySiteInfo struct {
	Configured bool       `json:"configured"`
	Filename   string     `json:"filename"`
	SizeBytes  int64      `json:"size_bytes"`
	SHA256     string     `json:"sha256"`
	UploadedAt *time.Time `json:"uploaded_at"` // null if not configured
}

func newDecoySiteInfo(site DecoySite) decoySiteInfo {
	return decoySiteInfo{
		Configured: true, Filename: site.Filename, SizeBytes: site.SizeBytes, SHA256: site.SHA256, UploadedAt: &site.UploadedAt,
	}
}

func (s *server) getDecoySite(w http.ResponseWriter, _ *http.Request) {
	info := decoySiteInfo{}
	if site, ok := s.Store.DecoySite(); ok {
		info = newDecoySiteInfo(site)
	}
	s.writeJSON(w, http.StatusOK, info)
}

// uploadDecoySite takes the archive from the field "file" of a form. Unlike JSON, other sites can
// send forms without a CORS preflight; the CSRF token that the guard demands stops them.
func (s *server) uploadDecoySite(w http.ResponseWriter, r *http.Request) {
	if s.Store.decoyPath() == "" {
		s.writeError(w, http.StatusServiceUnavailable, errNoDataDir.Error())
		return
	}
	control := http.NewResponseController(w)
	// Response recorders in tests do not support deadlines, hence the ignored errors.
	_ = control.SetReadDeadline(time.Now().Add(decoyTransferTimeout))
	_ = control.SetWriteDeadline(time.Now().Add(decoyTransferTimeout))
	r.Body = http.MaxBytesReader(w, r.Body, maxDecoyForm)
	form, err := r.MultipartReader()
	if err != nil {
		s.writeError(w, http.StatusUnsupportedMediaType, "Content-Type must be multipart/form-data")
		return
	}
	filename, data, err := readDecoyForm(form)
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge) || len(data) > edgeproxy.MaxDecoyArchive:
		s.writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("the archive may have at most %d MiB", edgeproxy.MaxDecoyArchive>>20))
		return
	case err != nil:
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := edgeproxy.CheckDecoyArchive(data); err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	site, err := s.Store.SaveDecoySite(filename, data, s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, newDecoySiteInfo(site))
}

// readDecoyForm returns the file of the form. It is held in memory, because it has to be checked as
// a whole before anything is stored, and only owners can send one.
func readDecoyForm(form *multipart.Reader) (filename string, data []byte, err error) {
	for {
		part, err := form.NextPart()
		if errors.Is(err, io.EOF) {
			return "", nil, errors.New(`the form has no field "file"`)
		}
		if err != nil {
			return "", nil, fmt.Errorf("the form cannot be read: %w", err)
		}
		if part.FormName() != "file" {
			continue
		}
		// Some browsers of the past sent whole paths. FileName only removes those of this system.
		filename = part.FileName()
		filename = filename[strings.LastIndexAny(filename, `/\`)+1:]
		if !printableName(filename, maxDecoyNameLength) {
			return "", nil, fmt.Errorf("the file name must have 1-%d printable characters", maxDecoyNameLength)
		}
		lower := strings.ToLower(filename)
		if !slices.ContainsFunc([]string{".tar.gz", ".tgz", ".zip"}, func(ext string) bool { return strings.HasSuffix(lower, ext) }) {
			return "", nil, errors.New("the file must be a .tar.gz, .tgz or .zip archive")
		}
		data, err = io.ReadAll(io.LimitReader(part, edgeproxy.MaxDecoyArchive+1))
		if err != nil {
			return "", nil, fmt.Errorf("the form cannot be read: %w", err)
		}
		return filename, data, nil
	}
}

func (s *server) deleteDecoySite(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.DeleteDecoySite(s.actor(r)); err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// NewAgentHandler returns the handler of the mTLS node listener: the hub and, next to it, the
// download of the decoy site. The download is no part of NewHandler, because agents have no session
// there, and a public one would let anybody compare the site of a server with that of a panel.
func NewAgentHandler(store *MemoryStore, hub *nodecontrol.Hub, logger *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/", hub.Handler(logger))
	mux.Handle("GET "+edgeproxy.DecoyPath, hub.RequireNode(logger, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		file, site, err := store.openDecoySite()
		if err != nil {
			logger.Error("the archive of the decoy site cannot be read", "error", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if file == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		defer file.Close()
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(decoyTransferTimeout))
		header := w.Header()
		header.Set("Content-Type", "application/octet-stream")
		header.Set(edgeproxy.DecoySHA256Header, site.SHA256)
		// Header values are ASCII, but names need not be.
		header.Set(edgeproxy.DecoyFilenameHeader, url.PathEscape(site.Filename))
		// With it, ServeContent answers 304 to nodes that have the archive already.
		header.Set("ETag", `"`+site.SHA256+`"`)
		http.ServeContent(w, r, "", site.UploadedAt, file)
	})))
	return mux
}
