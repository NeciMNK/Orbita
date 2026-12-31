package edgeproxy

// This file installs rendered files on the server.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/NeciMNK/orbita/internal/atomicfile"
	"github.com/NeciMNK/orbita/internal/xrayproc"
)

// commandTimeout covers one call of Nginx. The configuration test only takes long if it has to
// resolve names, which rendered files never contain.
const commandTimeout = 30 * time.Second

// ErrRejected means that Nginx refused the new files. The previous ones are in place again.
var ErrRejected = errors.New("nginx rejected the configuration")

// Runner executes a short command and returns the end of its output. xrayproc.ExecRunner
// implements it and withholds the environment, which contains secrets, from the command.
type Runner interface {
	Run(ctx context.Context, binary string, args ...string) (output []byte, err error)
}

// ApplierOptions configures an Applier.
type ApplierOptions struct {
	Binary     string // Nginx executable; required
	StreamPath string // file included in the stream context; required
	HTTPPath   string // file included in the http context; required
	Runner     Runner // defaults to xrayproc.ExecRunner
	Logger     *slog.Logger
}

// Applier replaces the configuration of a running Nginx. It is safe for concurrent use within
// one process. Nothing else may write the two files.
type Applier struct {
	opts ApplierOptions

	mu     sync.Mutex
	loaded *Files // of the last successful reload; nil if unknown
}

// NewApplier returns an applier. It does not touch the server.
func NewApplier(opts ApplierOptions) (*Applier, error) {
	if opts.Binary == "" || opts.StreamPath == "" || opts.HTTPPath == "" || opts.StreamPath == opts.HTTPPath {
		return nil, errors.New("edgeproxy: the Nginx binary and two different file paths are required")
	}
	if opts.Runner == nil {
		opts.Runner = xrayproc.ExecRunner{}
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &Applier{opts: opts}, nil
}

// Apply installs the files: write, "nginx -t", "nginx -s reload". Open connections survive the
// reload. If a step fails, the previous files are restored and the error is returned; the running
// Nginx keeps its configuration then.
//
// switchover, which may be nil, runs between the test and the reload. The agent moves Xray to its
// loopback ports there: only after the test, so that a bad file does not interrupt anybody, and
// before the reload, since Nginx needs the public ports that Xray may still occupy. If it fails,
// Apply restores the files too and returns its error.
//
// Applying the files that are already loaded only runs switchover.
func (a *Applier) Apply(ctx context.Context, files Files, switchover func() error) error {
	if switchover == nil {
		switchover = func() error { return nil }
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	previous, err := a.read()
	if err != nil {
		return fmt.Errorf("read the nginx configuration: %w", err)
	}
	if a.loaded != nil && *a.loaded == files && previous.equal(files) {
		return switchover()
	}

	if err := a.write(files); err != nil {
		return a.rollback(previous, fmt.Errorf("write the nginx configuration: %w", err))
	}
	if output, err := a.run(ctx, "-t"); err != nil {
		if ctx.Err() != nil { // says nothing about the files
			return a.rollback(previous, fmt.Errorf("nginx -t: %w", ctx.Err()))
		}
		return a.rollback(previous, fmt.Errorf("%w: %w: %s", ErrRejected, err, output))
	}
	if err := switchover(); err != nil {
		return a.rollback(previous, err)
	}
	if output, err := a.run(ctx, "-s", "reload"); err != nil {
		return a.rollback(previous, fmt.Errorf("nginx -s reload: %w: %s", err, output))
	}
	a.loaded = &files
	a.opts.Logger.Info("nginx configuration applied")
	return nil
}

func (a *Applier) run(ctx context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	output, err := a.opts.Runner.Run(ctx, a.opts.Binary, args...)
	return strings.TrimSpace(string(output)), err
}

// snapshot is the content of both files; nil means that a file does not exist.
type snapshot struct{ stream, http []byte }

func (s snapshot) equal(f Files) bool {
	return s.stream != nil && s.http != nil && string(s.stream) == f.Stream && string(s.http) == f.HTTP
}

func (a *Applier) read() (snapshot, error) {
	var s snapshot
	for path, into := range map[string]*[]byte{a.opts.StreamPath: &s.stream, a.opts.HTTPPath: &s.http} {
		data, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return s, err
		}
		*into = append([]byte{}, data...) // not nil, even if the file is empty
	}
	return s, nil
}

// write replaces both files. The mode keeps the secret paths of inbounds from local users; the
// master process of Nginx reads the files as root.
func (a *Applier) write(files Files) error {
	if err := atomicfile.Write(a.opts.StreamPath, []byte(files.Stream), 0o600); err != nil {
		return err
	}
	return atomicfile.Write(a.opts.HTTPPath, []byte(files.HTTP), 0o600)
}

// rollback puts the previous files back and returns cause, together with any further error. It
// does not depend on a context: a file that fails the test must never stay behind, because the
// next start of Nginx would fail with it.
func (a *Applier) rollback(previous snapshot, cause error) error {
	restore := func(path string, data []byte) error {
		if data != nil {
			return atomicfile.Write(path, data, 0o600)
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	err := errors.Join(restore(a.opts.StreamPath, previous.stream), restore(a.opts.HTTPPath, previous.http))
	if err != nil {
		return errors.Join(cause, fmt.Errorf("restore the nginx configuration: %w", err))
	}
	return cause
}
