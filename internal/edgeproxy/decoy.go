package edgeproxy

// This file deploys the decoy site on a node.
//
// Data flow: an owner uploads an archive to the panel. DecoySync on each node asks the masters for
// it, compares its SHA-256 with that of the deployed one and, if they differ, unpacks the archive
// next to the target and swaps the directories. The files of Render refer to DefaultDecoyDir and
// show the built-in page as long as it is missing, so neither side has to wait for the other and
// Nginx needs no reload.
//
// Boundary: without an archive on the panel, nothing on the node is touched. A site that was
// deployed earlier, or put there by hand, therefore stays.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	// DefaultDecoyDir is where nodes keep the decoy site and where Nginx looks for it. Masters
	// render the path into the configuration of all nodes, so it is the same everywhere.
	DefaultDecoyDir = "/var/www/orbita-decoy"

	// DecoyPath is the download endpoint on the mTLS listener of a master. It answers 204 if there
	// is no archive, and 304 if the ETag in If-None-Match is the quoted SHA-256 of the archive.
	DecoyPath = "/api/v1/agent/decoy-site"
	// DecoySHA256Header carries the lower-case hexadecimal SHA-256 of the archive, and
	// DecoyFilenameHeader its percent-encoded original name.
	DecoySHA256Header   = "X-Orbita-Decoy-SHA256"
	DecoyFilenameHeader = "X-Orbita-Decoy-Filename"

	// decoyInterval is the time between two checks, which are cheap while nothing changes.
	decoyInterval = time.Minute
	// decoyStaging is the prefix of temporary directories next to the target.
	decoyStaging = ".orbita-decoy-staging-"
)

var sha256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// DecoyOptions configures a DecoySync.
type DecoyOptions struct {
	// Client authenticates the node and the masters with mTLS. It must have a timeout; required.
	Client *http.Client
	// Endpoints are the node listeners of the masters as host:port, in the order of preference;
	// required.
	Endpoints []string
	Dir       string       // defaults to DefaultDecoyDir
	Logger    *slog.Logger // defaults to slog.Default()
}

// DecoySync keeps the decoy site of a node equal to the archive on the panel. Nothing else may
// write its directory. It is not safe for concurrent use.
type DecoySync struct{ opts DecoyOptions }

// NewDecoySync returns a DecoySync. It does not touch the server.
func NewDecoySync(opts DecoyOptions) (*DecoySync, error) {
	if opts.Client == nil || len(opts.Endpoints) == 0 {
		return nil, errors.New("edgeproxy: the decoy sync needs a client and the endpoints of the masters")
	}
	if opts.Dir == "" {
		opts.Dir = DefaultDecoyDir
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &DecoySync{opts: opts}, nil
}

// Run syncs until ctx ends. Failures are logged and repeated.
func (d *DecoySync) Run(ctx context.Context) {
	ticker := time.NewTicker(decoyInterval)
	defer ticker.Stop()
	previous := ""
	for {
		changed, err := d.Sync(ctx)
		message := ""
		if err != nil && ctx.Err() == nil {
			message = err.Error()
		}
		if message != "" && message != previous { // once, and not again with every attempt
			d.opts.Logger.Error("the decoy site cannot be updated", "dir", d.opts.Dir, "error", message)
		}
		previous = message
		if changed {
			d.opts.Logger.Info("decoy site deployed", "dir", d.opts.Dir)
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}

// Sync asks the masters once and deploys the archive if it is not the deployed one. changed tells
// whether it did. After an error, the previous site is still in place.
func (d *DecoySync) Sync(ctx context.Context) (changed bool, err error) {
	deployed, err := d.deployed()
	if err != nil {
		return false, fmt.Errorf("read the deployed decoy site: %w", err)
	}
	var errs []error
	for _, endpoint := range d.opts.Endpoints {
		data, sum, err := d.fetch(ctx, endpoint, deployed)
		if err != nil {
			errs = append(errs, fmt.Errorf("master %s: %w", endpoint, err))
			if ctx.Err() != nil {
				break
			}
			continue
		}
		if data == nil {
			return false, nil
		}
		if err := d.deploy(data, sum); err != nil {
			return false, fmt.Errorf("deploy the decoy site: %w", err)
		}
		return true, nil
	}
	return false, errors.Join(errs...)
}

// deployed returns the SHA-256 of the archive behind the current directory, or "" if unknown.
func (d *DecoySync) deployed() (string, error) {
	data, err := os.ReadFile(filepath.Join(d.opts.Dir, decoyMarker))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	sum := strings.TrimSpace(string(data))
	if !sha256Pattern.MatchString(sum) {
		return "", nil // damaged; deploying again repairs it
	}
	return sum, nil
}

// fetch returns the archive of a master with its verified SHA-256, or nil if there is nothing to
// do: no archive, or the deployed one.
func (d *DecoySync) fetch(ctx context.Context, endpoint, deployed string) (data []byte, sum string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+endpoint+DecoyPath, nil)
	if err != nil {
		return nil, "", err
	}
	if deployed != "" {
		req.Header.Set("If-None-Match", `"`+deployed+`"`)
	}
	resp, err := d.opts.Client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNoContent, http.StatusNotModified:
		return nil, "", nil
	case http.StatusNotFound: // a master of an older version
		return nil, "", nil
	default:
		return nil, "", fmt.Errorf("unexpected status %s", resp.Status)
	}
	sum = resp.Header.Get(DecoySHA256Header)
	if !sha256Pattern.MatchString(sum) {
		return nil, "", fmt.Errorf("the header %s is missing or invalid", DecoySHA256Header)
	}
	if sum == deployed {
		return nil, "", nil
	}
	data, err = io.ReadAll(io.LimitReader(resp.Body, MaxDecoyArchive+1))
	if err != nil {
		return nil, "", err
	}
	// TLS protects the transport. This finds an archive that was damaged on the master, or replaced
	// while it was sent.
	if got := sha256.Sum256(data); hex.EncodeToString(got[:]) != sum {
		return nil, "", errors.New("the archive does not match its SHA-256")
	}
	return data, sum, nil
}

// deploy replaces the directory by the content of an archive. Nginx sees either the old or the new
// site; between the two renames it shows the built-in page for an instant.
func (d *DecoySync) deploy(data []byte, sum string) error {
	// The same parent, because a rename works only within one file system.
	parent := filepath.Dir(d.opts.Dir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	if leftovers, err := filepath.Glob(filepath.Join(parent, decoyStaging+"*")); err == nil {
		for _, dir := range leftovers { // of an agent that was killed
			_ = os.RemoveAll(dir)
		}
	}
	staging, err := os.MkdirTemp(parent, decoyStaging)
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging) // does nothing after the swap
	if err := extractDecoy(data, staging); err != nil {
		return err
	}
	// Part of the directory, so that the marker and the site can never disagree.
	if err := os.WriteFile(filepath.Join(staging, decoyMarker), []byte(sum+"\n"), 0o600); err != nil {
		return err
	}
	if err := os.Chmod(staging, 0o755); err != nil { // MkdirTemp keeps everybody else out
		return err
	}

	old := staging + "-old"
	err = os.Rename(d.opts.Dir, old)
	hadOld := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Rename(staging, d.opts.Dir); err != nil {
		if hadOld {
			err = errors.Join(err, os.Rename(old, d.opts.Dir))
		}
		return err
	}
	// Only now: if the previous site could not be moved back above, this is its only copy.
	_ = os.RemoveAll(old)
	return nil
}
