package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NeciMNK/orbita/internal/atomicfile"
)

const (
	// StateSchemaVersion is the schema_version of the state documents that this version of
	// the panel writes and accepts.
	StateSchemaVersion = 1

	// DefaultKeep is the number of snapshots kept by default.
	DefaultKeep = 14
	// DefaultInterval is the default time between two scheduled snapshots.
	DefaultInterval = 24 * time.Hour

	// retryInterval applies after a failed scheduled snapshot, for example on a full disk.
	retryInterval = time.Hour

	timeLayout     = "20060102-150405"
	checksumSuffix = ".sha256"
)

// Errors that callers can tell apart with errors.Is. Their texts may be shown to admins.
var (
	ErrNotFound = errors.New("backup not found")
	// ErrCorrupt means that a snapshot must not be restored; the message says why.
	ErrCorrupt = errors.New("backup is damaged")
)

// idPattern is the only accepted form of an ID. As an ID is also a file name, this keeps
// requests from reaching files outside of the backup directory.
var idPattern = regexp.MustCompile(`^orbita-backup-([0-9]{8}-[0-9]{6})\.json$`)

// OffsiteStatus tells what became of the off-site copy of a snapshot. It carries no error
// text and no target, because every viewer can see it.
type OffsiteStatus string

// Off-site states. They are kept in memory only, so after a restart older snapshots return
// to OffsiteUnknown.
const (
	OffsiteDisabled OffsiteStatus = "disabled" // no uploader is configured
	OffsiteUnknown  OffsiteStatus = "unknown"
	OffsitePending  OffsiteStatus = "pending"
	OffsiteUploaded OffsiteStatus = "uploaded"
	OffsiteFailed   OffsiteStatus = "failed" // the reason is in the log
)

// Info is the Backup schema of api/openapi.yaml.
type Info struct {
	ID        string    `json:"id"` // also the file name
	CreatedAt time.Time `json:"created_at"`
	SizeBytes int64     `json:"size_bytes"`
	SHA256    string    `json:"sha256"` // as recorded at creation; empty if the record is missing
	// Verified is true if the latest verification since the start of the panel succeeded.
	Verified bool          `json:"verified"`
	Offsite  OffsiteStatus `json:"offsite"`
}

// Report is the result of a successful verification, the BackupReport schema of
// api/openapi.yaml.
type Report struct {
	ID            string `json:"id"`
	SchemaVersion int    `json:"schema_version"`
	SHA256        string `json:"sha256"`
	Users         int    `json:"users"`
	Hosts         int    `json:"hosts"`
	Nodes         int    `json:"nodes"`
	Certificates  int    `json:"certificates"`
}

// Options configures a Manager.
type Options struct {
	Dir string // required; created if it does not exist
	// Source returns the current state document. Required.
	Source func() ([]byte, error)
	// Check reports whether the panel could load a document. It is optional and catches what
	// the checks of this package cannot, such as duplicate users.
	Check    func(data []byte) error
	Keep     int             // 0 means DefaultKeep
	Interval time.Duration   // 0 means DefaultInterval
	Uploader OffsiteUploader // optional
	Logger   *slog.Logger    // defaults to slog.Default()
}

// status is what the manager knows about a snapshot besides its files.
type status struct {
	verified bool
	offsite  OffsiteStatus
}

// Manager owns the backup directory. It is safe for concurrent use.
type Manager struct {
	opts Options
	now  func() time.Time

	ctx    context.Context // ends uploads
	cancel context.CancelFunc
	wg     sync.WaitGroup // running uploads
	upload sync.Mutex     // admits one upload at a time, as they compete for the same link

	// create serializes Create including the removal of old files. It is taken before mu,
	// which is never held during file access.
	create sync.Mutex

	mu     sync.Mutex // guards the fields below
	status map[string]status
	closed bool
}

// New returns a manager for the given directory. The caller must call Close.
func New(opts Options) (*Manager, error) {
	if opts.Dir == "" || opts.Source == nil {
		return nil, errors.New("backup: Dir and Source are required")
	}
	if opts.Keep < 0 || opts.Interval < 0 {
		return nil, errors.New("backup: Keep and Interval must not be negative")
	}
	if opts.Keep == 0 {
		opts.Keep = DefaultKeep
	}
	if opts.Interval == 0 {
		opts.Interval = DefaultInterval
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if err := os.MkdirAll(opts.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("backup: %w", err)
	}
	m := &Manager{opts: opts, now: time.Now, status: make(map[string]status)}
	m.ctx, m.cancel = context.WithCancel(context.Background())
	return m, nil
}

// Close cancels running uploads and waits for them.
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true // no upload can start after this
	m.mu.Unlock()
	m.cancel()
	m.wg.Wait()
}

func (m *Manager) path(id string) string { return filepath.Join(m.opts.Dir, id) }

// ids returns the IDs of all snapshots, newest first. The names sort by time.
func (m *Manager) ids() ([]string, error) {
	entries, err := os.ReadDir(m.opts.Dir)
	if err != nil {
		return nil, fmt.Errorf("backup: %w", err)
	}
	var out []string
	for _, e := range entries {
		if e.Type().IsRegular() && createdAt(e.Name()) != (time.Time{}) {
			out = append(out, e.Name())
		}
	}
	slices.Sort(out)
	slices.Reverse(out)
	return out, nil
}

// createdAt returns the time in an ID, or the zero time if it is none.
func createdAt(id string) time.Time {
	match := idPattern.FindStringSubmatch(id)
	if match == nil {
		return time.Time{}
	}
	t, err := time.Parse(timeLayout, match[1])
	if err != nil {
		return time.Time{} // such as month 13
	}
	return t
}

// List returns all snapshots, newest first. The result is never nil.
func (m *Manager) List() ([]Info, error) {
	ids, err := m.ids()
	if err != nil {
		return nil, err
	}
	out := make([]Info, 0, len(ids))
	for _, id := range ids {
		info, err := m.info(id)
		if errors.Is(err, fs.ErrNotExist) {
			continue // removed in the meantime
		}
		if err != nil {
			return nil, fmt.Errorf("backup: %w", err)
		}
		out = append(out, info)
	}
	return out, nil
}

func (m *Manager) info(id string) (Info, error) {
	file, err := os.Stat(m.path(id))
	if err != nil {
		return Info{}, err
	}
	// A missing or malformed record shows up as an empty hash, and Verify then fails.
	sum, _ := m.recordedChecksum(id)
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.status[id]
	switch {
	case m.opts.Uploader == nil:
		st.offsite = OffsiteDisabled
	case st.offsite == "":
		st.offsite = OffsiteUnknown
	}
	return Info{
		ID: id, CreatedAt: createdAt(id), SizeBytes: file.Size(), SHA256: sum, Verified: st.verified, Offsite: st.offsite,
	}, nil
}

// recordedChecksum reads the checksum file, which has the format of the sha256sum command, so
// that operators can check a copy without the panel.
func (m *Manager) recordedChecksum(id string) (string, error) {
	data, err := os.ReadFile(m.path(id) + checksumSuffix)
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(data))
	if len(fields) != 2 || fields[1] != id {
		return "", errors.New("the checksum file has an unexpected format")
	}
	if raw, err := hex.DecodeString(fields[0]); err != nil || len(raw) != sha256.Size {
		return "", errors.New("the checksum file has an unexpected format")
	}
	return fields[0], nil
}

// Create stores a snapshot of the current state, verifies it and removes the oldest ones
// beyond the limit. An off-site copy continues in the background, because it can take longer
// than an HTTP request may.
func (m *Manager) Create() (Info, error) {
	m.create.Lock()
	defer m.create.Unlock()
	data, err := m.opts.Source()
	if err != nil {
		return Info{}, fmt.Errorf("backup: read the state: %w", err)
	}
	id, err := m.freeID()
	if err != nil {
		return Info{}, fmt.Errorf("backup: %w", err)
	}
	sum := sha256.Sum256(data)
	record := fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), id)
	// The checksum comes first: a crash in between leaves a file that nobody lists, and never
	// a snapshot that looks damaged.
	if err := atomicfile.Write(m.path(id)+checksumSuffix, []byte(record), 0o600); err != nil {
		return Info{}, fmt.Errorf("backup: %w", err)
	}
	if err := atomicfile.Write(m.path(id), data, 0o600); err != nil {
		_ = os.Remove(m.path(id) + checksumSuffix)
		return Info{}, fmt.Errorf("backup: %w", err)
	}
	// Before old snapshots go: they may be the only good ones left.
	if _, err := m.Verify(id); err != nil {
		return Info{}, err
	}
	m.prune(id)
	m.startUpload(id)
	info, err := m.info(id)
	if err != nil {
		return Info{}, fmt.Errorf("backup: %w", err)
	}
	return info, nil
}

// freeID returns the ID for the current second. If it is taken, it uses the next free one
// instead of failing or overwriting.
func (m *Manager) freeID() (string, error) {
	for t := m.now().UTC(); ; t = t.Add(time.Second) {
		id := "orbita-backup-" + t.Format(timeLayout) + ".json"
		_, err := os.Lstat(m.path(id))
		if errors.Is(err, fs.ErrNotExist) {
			return id, nil
		}
		if err != nil {
			return "", err
		}
	}
}

// prune removes the oldest snapshots beyond the limit. created is never removed, although it
// can look old after the clock was set back. A failure is logged only, as the new snapshot is
// good.
func (m *Manager) prune(created string) {
	ids, err := m.ids()
	if err != nil {
		m.opts.Logger.Error("could not remove old backups", "error", err)
		return
	}
	ids = slices.DeleteFunc(ids, func(id string) bool { return id == created })
	for _, id := range ids[min(len(ids), m.opts.Keep-1):] {
		err := os.Remove(m.path(id))
		if err == nil {
			err = os.Remove(m.path(id) + checksumSuffix)
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			m.opts.Logger.Error("could not remove an old backup", "id", id, "error", err)
			continue
		}
		m.mu.Lock()
		delete(m.status, id)
		m.mu.Unlock()
	}
}

// Verify checks the checksum, the structure and the schema version of a snapshot and returns
// what it contains. It returns ErrNotFound for an unknown ID, and an error that wraps
// ErrCorrupt if the snapshot must not be used.
func (m *Manager) Verify(id string) (Report, error) {
	if createdAt(id).IsZero() {
		return Report{}, ErrNotFound
	}
	if file, err := os.Lstat(m.path(id)); errors.Is(err, fs.ErrNotExist) || err == nil && !file.Mode().IsRegular() {
		return Report{}, ErrNotFound // a link could lead to any file
	}
	report, err := m.verify(id)
	if errors.Is(err, fs.ErrNotExist) {
		return Report{}, ErrNotFound // removed in the meantime
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.status[id]
	st.verified = err == nil
	m.status[id] = st
	return report, err
}

func (m *Manager) verify(id string) (Report, error) {
	data, err := os.ReadFile(m.path(id))
	if err != nil {
		return Report{}, fmt.Errorf("backup: %w", err)
	}
	recorded, err := m.recordedChecksum(id)
	if err != nil {
		// Not %w: a missing checksum file must not look like a missing snapshot.
		return Report{}, fmt.Errorf("%w: its checksum is missing or unreadable", ErrCorrupt)
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != strings.ToLower(recorded) {
		return Report{}, fmt.Errorf("%w: the SHA-256 checksum does not match", ErrCorrupt)
	}
	report, err := inspect(data)
	if err != nil {
		return Report{}, err
	}
	if m.opts.Check != nil {
		if err := m.opts.Check(data); err != nil {
			return Report{}, fmt.Errorf("%w: %w", ErrCorrupt, err)
		}
	}
	report.ID, report.SHA256 = id, recorded
	return report, nil
}

// inspect checks the structure of a state document and counts its main resources.
func inspect(data []byte) (Report, error) {
	// Pointers tell a missing list, a sign of a truncated or foreign file, from an empty one.
	var doc struct {
		SchemaVersion int                `json:"schema_version"`
		Users         *[]json.RawMessage `json:"users"`
		Hosts         *[]json.RawMessage `json:"hosts"`
		Nodes         *[]json.RawMessage `json:"nodes"`
		Certificates  *[]json.RawMessage `json:"certificates"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return Report{}, fmt.Errorf("%w: it is not a valid state document", ErrCorrupt) // without quoting it
	}
	if doc.SchemaVersion != StateSchemaVersion {
		return Report{}, fmt.Errorf("%w: schema_version is %d, but this panel needs %d", ErrCorrupt, doc.SchemaVersion, StateSchemaVersion)
	}
	if doc.Users == nil || doc.Hosts == nil || doc.Nodes == nil || doc.Certificates == nil {
		return Report{}, fmt.Errorf("%w: it is incomplete", ErrCorrupt)
	}
	return Report{
		SchemaVersion: doc.SchemaVersion, Users: len(*doc.Users), Hosts: len(*doc.Hosts),
		Nodes: len(*doc.Nodes), Certificates: len(*doc.Certificates),
	}, nil
}

// Run creates a snapshot whenever the newest one is older than the interval, until ctx ends.
func (m *Manager) Run(ctx context.Context) {
	wait := m.untilDue()
	for {
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return
		}
		info, err := m.Create()
		if err != nil {
			m.opts.Logger.Error("scheduled backup failed", "error", err)
			wait = min(retryInterval, m.opts.Interval)
			continue
		}
		m.opts.Logger.Info("scheduled backup created", "id", info.ID, "size_bytes", info.SizeBytes)
		wait = m.opts.Interval
	}
}

// untilDue returns the time until the first scheduled snapshot. It looks at the files instead
// of waiting a whole interval: a panel that restarts every day would never get a backup.
func (m *Manager) untilDue() time.Duration {
	ids, err := m.ids()
	if err != nil || len(ids) == 0 {
		return 0
	}
	// Limited, because a clock that ran ahead can leave a snapshot from the future.
	return min(max(createdAt(ids[0]).Add(m.opts.Interval).Sub(m.now()), 0), m.opts.Interval)
}
