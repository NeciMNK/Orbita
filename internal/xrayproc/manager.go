// Package xrayproc supervises a local Xray-core process.
//
// Data flow: Manager.Apply receives a complete Xray JSON config, checks it with
// "xray run -test", swaps it into place atomically and restarts Xray. If the new
// config does not start, the last known-good config is restored
// (spec/node-protocol.md, section 2). Crashed processes are restarted.
//
// Boundaries: the package does not render configs, sync users or read traffic
// counters. It runs the unmodified Xray binary and never links to it. All
// process handling goes through Runner, so tests need no Xray binary.
package xrayproc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// Errors returned by Manager.Apply, to be tested with errors.Is.
var (
	// ErrInvalidConfig means that the preflight check failed. The running process
	// was not touched.
	ErrInvalidConfig = errors.New("xray rejected the config")
	// ErrStartFailed means that the config passed the check but Xray did not keep
	// running with it. The previous config was restored if there was one.
	ErrStartFailed = errors.New("xray did not start with the new config")
	// ErrRollbackFailed accompanies ErrStartFailed when the last known-good config
	// could not be started either. Xray is down, and the manager keeps retrying.
	ErrRollbackFailed = errors.New("rollback to the last known-good config failed")
)

const maxRestartDelay = 30 * time.Second

// Options configures a Manager. Zero durations select the defaults.
type Options struct {
	Binary     string // path of the xray executable
	ConfigPath string // live config file; its directory must exist and be private
	Runner     Runner // defaults to ExecRunner
	Logger     *slog.Logger

	TestTimeout  time.Duration // limit for the preflight check; default 15s
	StartupGrace time.Duration // how long a new process must survive; default 2s
	StopTimeout  time.Duration // graceful stop before the process is killed; default 10s
	RestartDelay time.Duration // first delay after a crash, then doubling; default 1s
}

// instance gives every started process an identity that can be compared.
type instance struct{ Process }

// Manager owns one Xray process and its config file. It is safe for concurrent
// use.
//
// State transitions: stopped -> running (Apply), running -> running (Apply,
// rollback, crash restart), running -> stopped (Stop).
type Manager struct {
	opts Options

	// mu serializes all lifecycle operations and guards good. It is held while
	// waiting for processes, so that two configs are never applied at once.
	mu   sync.Mutex
	good []byte // config of the last successful start; nil before the first one

	// current is the instance that should be running, or nil when stopped. It is
	// written only with mu held, but is atomic so that Running never has to wait
	// for a slow Apply.
	current atomic.Pointer[instance]
}

// New returns a manager without starting Xray. The last known-good config is
// kept in memory only, so the first Apply has nothing to roll back to.
func New(opts Options) (*Manager, error) {
	if opts.Binary == "" || opts.ConfigPath == "" {
		return nil, errors.New("xrayproc: Binary and ConfigPath are required")
	}
	if opts.Runner == nil {
		opts.Runner = ExecRunner{}
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	setDefault(&opts.TestTimeout, 15*time.Second)
	setDefault(&opts.StartupGrace, 2*time.Second)
	setDefault(&opts.StopTimeout, 10*time.Second)
	setDefault(&opts.RestartDelay, time.Second)
	return &Manager{opts: opts}, nil
}

func setDefault(d *time.Duration, value time.Duration) {
	if *d <= 0 {
		*d = value
	}
}

// Running reports whether the Xray process is alive.
func (m *Manager) Running() bool {
	inst := m.current.Load()
	return inst != nil && !exited(inst)
}

func exited(p Process) bool {
	select {
	case <-p.Done():
		return true
	default:
		return false
	}
}

// Apply makes config the live config. A config that fails the preflight check is
// rejected without touching the running process. If Xray does not start with
// the new config, the last known-good one is restored and started again; the
// error is then non-nil even though Xray is running.
//
// Applying the config that is already running does nothing, so callers can
// safely repeat a request without dropping connections.
//
// ctx can abort only the preflight check: the swap itself always completes or
// rolls back, because stopping halfway would leave no proxy running.
func (m *Manager) Apply(ctx context.Context, config []byte) error {
	if !json.Valid(config) {
		return fmt.Errorf("%w: not valid JSON", ErrInvalidConfig)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Running() && bytes.Equal(config, m.good) {
		return nil
	}

	candidate, err := m.writeTemp(config)
	if err != nil {
		return fmt.Errorf("write candidate config: %w", err)
	}
	// After a successful swap the file is gone and this has no effect.
	defer func() { _ = os.Remove(candidate) }()
	if err := m.preflight(ctx, candidate); err != nil {
		return err
	}

	if err := os.Rename(candidate, m.opts.ConfigPath); err != nil {
		return fmt.Errorf("swap config: %w", err)
	}
	// The old process must exit first, because both would bind the same ports.
	if err := m.stopCurrent(); err != nil {
		// The old process may still run, so its config stays the live one.
		return errors.Join(fmt.Errorf("stop previous xray: %w", err), m.restoreFile())
	}
	inst, err := m.launch()
	if err == nil {
		m.good = bytes.Clone(config)
		m.adopt(inst)
		m.opts.Logger.Info("xray config applied")
		return nil
	}
	return m.rollback(fmt.Errorf("%w: %w", ErrStartFailed, err))
}

// Stop ends Xray gracefully and kills it after StopTimeout. A later Apply starts
// it again.
func (m *Manager) Stop() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stopCurrent()
}

// writeTemp stores a config next to the live file, because a rename is atomic
// only within one file system. The mode is 0600 (from os.CreateTemp), since
// configs contain private keys and user credentials. Xray derives the format
// from the .json suffix.
func (m *Manager) writeTemp(config []byte) (path string, err error) {
	f, err := os.CreateTemp(filepath.Dir(m.opts.ConfigPath), ".xray-candidate-*.json")
	if err != nil {
		return "", err
	}
	_, err = f.Write(config)
	if err == nil {
		// Flush before the rename, or a power loss could leave an empty live file.
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

func (m *Manager) preflight(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, m.opts.TestTimeout)
	defer cancel()
	output, err := m.opts.Runner.Run(ctx, m.opts.Binary, "run", "-test", "-config", path)
	if ctx.Err() != nil {
		// A timeout or cancellation says nothing about the config itself.
		return fmt.Errorf("xray config check: %w", ctx.Err())
	}
	if err != nil {
		return fmt.Errorf("%w: %w: %s", ErrInvalidConfig, err, bytes.TrimSpace(output))
	}
	return nil
}

// launch starts Xray with the live config file and waits for StartupGrace,
// because problems such as an occupied port only show up at run time. It
// requires m.mu to be held and does not change the state of m.
func (m *Manager) launch() (*instance, error) {
	p, err := m.opts.Runner.Start(m.opts.Binary, "run", "-config", m.opts.ConfigPath)
	if err != nil {
		return nil, err
	}
	grace := time.NewTimer(m.opts.StartupGrace)
	defer grace.Stop()
	select {
	case <-p.Done():
		return nil, fmt.Errorf("process exited during startup: %w", exitError(p))
	case <-grace.C:
		return &instance{p}, nil
	}
}

func exitError(p Process) error {
	if err := p.Err(); err != nil {
		return err
	}
	return errors.New("exit status 0")
}

// adopt makes inst the current process and watches it for crashes. It requires
// m.mu to be held.
func (m *Manager) adopt(inst *instance) {
	m.current.Store(inst)
	go m.watch(inst)
}

// stopCurrent stops the process and marks the manager as stopped, which also
// tells watch not to restart it. It requires m.mu to be held.
func (m *Manager) stopCurrent() error {
	inst := m.current.Load()
	if inst == nil {
		return nil
	}
	if !exited(inst) {
		ctx, cancel := context.WithTimeout(context.Background(), m.opts.StopTimeout)
		defer cancel()
		if err := inst.Stop(ctx); err != nil {
			return err
		}
	}
	m.current.Store(nil)
	return nil
}

// restoreFile puts the last known-good config back in place, or removes the live
// file if there is none, so that a bad config is never left behind. It requires
// m.mu to be held.
func (m *Manager) restoreFile() error {
	if m.good == nil {
		if err := os.Remove(m.opts.ConfigPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove bad config: %w", err)
		}
		return nil
	}
	path, err := m.writeTemp(m.good)
	if err == nil {
		err = os.Rename(path, m.opts.ConfigPath)
	}
	if err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("restore config: %w", err)
	}
	return nil
}

// rollback returns to the last known-good config after a failed start and
// reports cause together with any rollback error. It requires m.mu to be held
// and the previous process to be stopped.
func (m *Manager) rollback(cause error) error {
	if err := m.restoreFile(); err != nil {
		return errors.Join(cause, ErrRollbackFailed, err)
	}
	if m.good == nil {
		return cause
	}
	inst, err := m.launch()
	if err != nil {
		// The config worked before, so the reason may be temporary, such as a port
		// that is still in use. Adopting a dead process makes watch retry.
		m.adopt(&instance{deadProcess{err}})
		return errors.Join(cause, ErrRollbackFailed, err)
	}
	m.adopt(inst)
	m.opts.Logger.Warn("xray config rolled back", "error", cause)
	return cause
}

// watch restarts Xray after inst exits unexpectedly. It gives up as soon as
// Apply or Stop has replaced inst.
func (m *Manager) watch(inst *instance) {
	<-inst.Done()
	// Wait before the first attempt too, so a crash loop cannot use up the CPU.
	for delay := m.opts.RestartDelay; ; delay = min(2*delay, maxRestartDelay) {
		if m.current.Load() != inst {
			return
		}
		time.Sleep(delay)
		if m.restart(inst) {
			return
		}
	}
}

// restart replaces the dead process inst and reports whether watching inst is
// finished.
func (m *Manager) restart(inst *instance) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	// Check again under the lock: Apply or Stop may have run during the delay.
	if m.current.Load() != inst {
		return true
	}
	m.opts.Logger.Error("xray exited unexpectedly, restarting", "error", exitError(inst))
	next, err := m.launch()
	if err != nil {
		m.opts.Logger.Error("xray restart failed", "error", err)
		return false
	}
	m.adopt(next)
	return true
}

// deadProcess stands for a process that could not be started.
type deadProcess struct{ err error }

var closedChan = func() chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}()

func (d deadProcess) Done() <-chan struct{}      { return closedChan }
func (d deadProcess) Err() error                 { return d.err }
func (d deadProcess) Stop(context.Context) error { return nil }
