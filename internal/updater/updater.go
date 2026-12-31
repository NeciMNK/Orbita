// Package updater finds new releases of the panel on GitHub and installs them on request.
//
// Data flow: Run asks the GitHub API for the latest release every few hours and caches the
// answer, which Status returns without network access. Apply downloads the release assets to the
// data directory, checks them against SHA256SUMS, unpacks them next to their targets and only then
// swaps the binary and the web UI by renaming. The previous versions stay beside them as ".prev".
//
// Boundaries: the package never restarts the process; the caller does that after Apply. It never
// asks for privileges either: where the panel may not write to its own binary, as in the hardened
// systemd unit and the container image, Apply fails with ErrNotWritable before it downloads
// anything. SHA256SUMS comes from the same release as the files, so it proves that they are
// complete and unchanged, not who built them; for that the panel relies on HTTPS and GitHub.
package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultRepo is the GitHub repository that publishes the releases.
	DefaultRepo = "NeciMNK/Orbita"

	defaultAPIBaseURL = "https://api.github.com"

	checkInterval = 6 * time.Hour
	// initialDelay keeps a panel that restarts in a loop from using up the rate limit of GitHub.
	initialDelay = time.Minute
	checkTimeout = 15 * time.Second

	maxReleaseBytes = 1 << 20
	maxNotesBytes   = 16 << 10
)

// Errors that callers can tell apart. Their texts may be shown to admins.
var (
	ErrNoUpdate        = errors.New("no newer release is available")
	ErrBusy            = errors.New("an update is already being installed")
	ErrRestartRequired = errors.New("an update is already installed, restart the panel to use it")
	ErrUnsupported     = errors.New("releases exist for Linux only")
	ErrNotWritable     = errors.New("the panel may not replace its own files, update it on the server with \"orbita update\" or a new container image")
	ErrChecksum        = errors.New("checksum verification failed, nothing was changed")
)

// Options configures a Manager.
type Options struct {
	// Repo is "owner/name" on GitHub and defaults to DefaultRepo.
	Repo string
	// CurrentVersion is the version of the running binary.
	CurrentVersion string
	// HTTPClient carries all requests. Pass the client of netproxy.Manager, so that the outbound
	// proxy of the panel applies. It must not have a short timeout, because it also downloads.
	HTTPClient *http.Client
	// BinaryPath is the file to replace. Resolve it at startup: after an update, the operating
	// system reports the path of the old, replaced file.
	BinaryPath string
	// StaticDir is the directory of the web UI. If empty, the panel serves none and only the
	// binary is updated.
	StaticDir string
	// DataDir receives the downloads, in its subdirectory tmp.
	DataDir string
	Logger  *slog.Logger // defaults to slog.Default()
	// APIBaseURL replaces the address of the GitHub API in tests.
	APIBaseURL string
}

// Status is the SystemUpdate schema of api/openapi.yaml.
type Status struct {
	CurrentVersion  string `json:"current_version"`
	LatestVersion   string `json:"latest_version"` // empty before the first successful check
	UpdateAvailable bool   `json:"update_available"`
	ReleaseURL      string `json:"release_url"`
	// PublishedAt is nil before the first successful check.
	PublishedAt  *time.Time `json:"published_at"`
	ReleaseNotes string     `json:"release_notes"` // Markdown, possibly cut
	// CheckedAt is the time of the latest check, successful or not; nil before the first one.
	CheckedAt *time.Time `json:"checked_at"`
	// LastError says why the latest check failed. The other fields then still describe the
	// release found before.
	LastError string `json:"last_error"`
	// RestartRequired is set once an update is installed but the old version still runs.
	RestartRequired bool `json:"restart_required"`
}

// Manager checks for updates and installs them. It is safe for concurrent use.
type Manager struct {
	opts   Options
	client *http.Client
	goos   string // changed by tests only

	// applyMu is held for a whole installation. It is only ever tried, never waited for.
	applyMu sync.Mutex
	// checkMu lets one check run at a time, so that a slow answer cannot replace a newer one. It
	// is taken after applyMu and before mu.
	checkMu sync.Mutex

	mu     sync.Mutex // guards status; never held during I/O
	status Status
}

var repoPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`)

// New returns a manager that has not checked anything yet.
func New(opts Options) (*Manager, error) {
	if opts.Repo == "" {
		opts.Repo = DefaultRepo
	}
	if !repoPattern.MatchString(opts.Repo) {
		return nil, fmt.Errorf("updater: %q is not a GitHub repository", opts.Repo)
	}
	if opts.BinaryPath == "" || opts.DataDir == "" {
		return nil, errors.New("updater: the binary path and the data directory are required")
	}
	if opts.APIBaseURL == "" {
		opts.APIBaseURL = defaultAPIBaseURL
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = http.DefaultClient
	}
	// Renaming a symbolic link would replace the link and leave the real file as it is.
	var err error
	if opts.BinaryPath, err = resolve(opts.BinaryPath); err != nil {
		return nil, fmt.Errorf("updater: %w", err)
	}
	if opts.StaticDir != "" {
		if opts.StaticDir, err = resolve(opts.StaticDir); err != nil {
			return nil, fmt.Errorf("updater: %w", err)
		}
	}
	m := &Manager{opts: opts, goos: runtime.GOOS, status: Status{CurrentVersion: opts.CurrentVersion}}
	// A copy, because the redirect policy must not change the client of the caller.
	client := *opts.HTTPClient
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many redirects")
		}
		// The checksums travel this way too, so a redirect to plain HTTP would void them.
		return m.checkScheme(req.URL.Scheme)
	}
	m.client = &client
	return m, nil
}

func resolve(path string) (string, error) {
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	return filepath.Abs(path)
}

// checkScheme refuses anything but the scheme of the API, which is HTTPS outside of tests.
func (m *Manager) checkScheme(scheme string) error {
	if want, _, _ := strings.Cut(m.opts.APIBaseURL, ":"); scheme != want {
		return fmt.Errorf("refusing a %s URL", scheme)
	}
	return nil
}

// Status returns the result of the latest check without network access.
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status // the times behind the pointers are never changed
}

// Run checks for updates until ctx ends, first after a short delay and then periodically.
func (m *Manager) Run(ctx context.Context) {
	timer := time.NewTimer(initialDelay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if status, err := m.Check(ctx); err != nil {
			if ctx.Err() == nil {
				m.opts.Logger.Warn("update check failed", "error", err)
			}
		} else if status.UpdateAvailable {
			m.opts.Logger.Info("a new release is available", "current", status.CurrentVersion, "latest", status.LatestVersion)
		}
		timer.Reset(checkInterval)
	}
}

// Check asks GitHub for the latest release and returns the new status. After a failure the
// status keeps what was known before and says why in LastError.
func (m *Manager) Check(ctx context.Context) (Status, error) {
	_, status, err := m.check(ctx)
	return status, err
}

// release is the part of a GitHub release that the panel uses.
type release struct {
	TagName     string     `json:"tag_name"`
	HTMLURL     string     `json:"html_url"`
	PublishedAt *time.Time `json:"published_at"`
	Body        string     `json:"body"`
	Assets      []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
	} `json:"assets"`
}

// assetURL returns the download address of an asset.
func (r release) assetURL(name string) (string, error) {
	for _, asset := range r.Assets {
		if asset.Name == name {
			return asset.URL, nil
		}
	}
	return "", fmt.Errorf("release %s has no asset %s", r.TagName, name)
}

func (m *Manager) check(ctx context.Context) (release, Status, error) {
	m.checkMu.Lock()
	defer m.checkMu.Unlock()
	found, err := m.latest(ctx)

	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	m.status.CheckedAt = &now
	if err != nil {
		m.status.LastError = err.Error()
		return release{}, m.status, err
	}
	m.status.LastError = ""
	m.status.LatestVersion = found.TagName
	m.status.UpdateAvailable = newer(found.TagName, m.opts.CurrentVersion)
	m.status.PublishedAt = found.PublishedAt
	m.status.ReleaseNotes = truncate(found.Body, maxNotesBytes)
	m.status.ReleaseURL = ""
	// The UI shows it as a link, where "javascript:" would run a script.
	if scheme, _, _ := strings.Cut(found.HTMLURL, ":"); m.checkScheme(scheme) == nil {
		m.status.ReleaseURL = found.HTMLURL
	}
	return found, m.status, nil
}

// latest fetches the latest release, which GitHub defines to be neither a draft nor a prerelease.
func (m *Manager) latest(ctx context.Context) (release, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	body, err := m.get(ctx, m.opts.APIBaseURL+"/repos/"+m.opts.Repo+"/releases/latest", "application/vnd.github+json")
	if err != nil {
		return release{}, err
	}
	defer func() { _ = body.Close() }()
	data, err := readLimited(body, maxReleaseBytes)
	if err != nil {
		return release{}, fmt.Errorf("read the latest release: %w", err)
	}
	var out release
	if err := json.Unmarshal(data, &out); err != nil {
		return release{}, fmt.Errorf("decode the latest release: %w", err)
	}
	if _, ok := parseVersion(out.TagName); !ok {
		return release{}, fmt.Errorf("the tag %q of the latest release is not a version", truncate(out.TagName, 64))
	}
	return out, nil
}

// get opens a URL. The caller closes the body.
func (m *Manager) get(ctx context.Context, url, accept string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if err := m.checkScheme(req.URL.Scheme); err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	// GitHub refuses requests without a user agent.
	req.Header.Set("User-Agent", "orbita-panel")
	resp, err := m.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("%s answered %s", req.URL.Host, resp.Status)
	}
	return resp.Body, nil
}

// readLimited reads everything, or fails if there is more than limit bytes. Cutting silently
// would turn a too large document into a confusing syntax error.
func readLimited(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err == nil && int64(len(data)) > limit {
		err = fmt.Errorf("larger than %d bytes", limit)
	}
	return data, err
}

// truncate cuts text to at most limit bytes without splitting a character.
func truncate(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return strings.ToValidUTF8(text[:limit], "") + "…"
}
