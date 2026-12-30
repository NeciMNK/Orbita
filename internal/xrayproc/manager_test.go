package xrayproc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Configs whose text tells the fakes how to behave.
const (
	configA       = `{"name":"a"}`
	configB       = `{"name":"b"}`
	configInvalid = `{"name":"invalid"}` // fails the preflight check
	configCrash   = `{"name":"crash"}`   // passes the check but exits at startup
)

// TestMain lets the test binary act as Xray, so that ExecRunner can be tested
// with real processes and without an Xray installation.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "run" {
		os.Exit(fakeXray(os.Args[2:]))
	}
	os.Exit(m.Run())
}

func fakeXray(args []string) int {
	config, err := os.ReadFile(args[len(args)-1])
	if err != nil {
		fmt.Println(err)
		return 1
	}
	if os.Getenv("ORBITA_ADMIN_PASS") != "" {
		fmt.Println("secret environment variable was inherited")
		return 1
	}
	if args[0] == "-test" {
		if string(config) == configInvalid {
			fmt.Println("fake xray: bad config")
			return 1
		}
		return 0
	}
	if string(config) == configCrash {
		fmt.Println("fake xray: port in use")
		return 1
	}
	time.Sleep(time.Minute) // the test stops the process long before
	return 0
}

type fakeProcess struct {
	config  string
	done    chan struct{}
	once    sync.Once
	err     error
	stopErr error
}

func (p *fakeProcess) exit(err error) {
	p.once.Do(func() {
		p.err = err
		close(p.done)
	})
}

func (p *fakeProcess) Done() <-chan struct{} { return p.done }
func (p *fakeProcess) Err() error            { return p.err }
func (p *fakeProcess) Stop(context.Context) error {
	if p.stopErr != nil {
		return p.stopErr
	}
	p.exit(nil)
	return nil
}

type fakeRunner struct {
	mu       sync.Mutex
	started  []*fakeProcess
	tests    int
	startErr error // makes every start fail
}

func (r *fakeRunner) Run(ctx context.Context, _ string, args ...string) ([]byte, error) {
	r.mu.Lock()
	r.tests++
	r.mu.Unlock()
	if len(args) != 4 || !slices.Equal(args[:3], []string{"run", "-test", "-config"}) {
		return nil, fmt.Errorf("unexpected arguments %q", args)
	}
	config, err := os.ReadFile(args[3])
	if err != nil {
		return nil, err
	}
	if string(config) == configInvalid {
		return []byte("bad inbound"), errors.New("exit status 23")
	}
	return nil, ctx.Err()
}

func (r *fakeRunner) Start(_ string, args ...string) (Process, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(args) != 3 || !slices.Equal(args[:2], []string{"run", "-config"}) {
		return nil, fmt.Errorf("unexpected arguments %q", args)
	}
	config, err := os.ReadFile(args[2])
	if err != nil {
		return nil, err
	}
	for _, p := range r.started {
		if !exited(p) {
			return nil, errors.New("another process still holds the ports")
		}
	}
	if r.startErr != nil {
		return nil, r.startErr
	}
	p := &fakeProcess{config: string(config), done: make(chan struct{})}
	if p.config == configCrash {
		p.exit(errors.New("port in use"))
	}
	r.started = append(r.started, p)
	return p, nil
}

func (r *fakeRunner) failStarts(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.startErr = err
}

func (r *fakeRunner) processes() []*fakeProcess {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.started)
}

func newManager(t *testing.T, binary string, runner Runner) *Manager {
	t.Helper()
	m, err := New(Options{
		Binary: binary, ConfigPath: filepath.Join(t.TempDir(), "config.json"), Runner: runner,
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		StartupGrace: 5 * time.Millisecond, RestartDelay: time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Stop() })
	return m
}

func mustApply(t *testing.T, m *Manager, config string) {
	t.Helper()
	if err := m.Apply(context.Background(), []byte(config)); err != nil {
		t.Fatalf("apply %s: %v", config, err)
	}
}

// checkFile verifies the live config and that no temporary files are left.
func checkFile(t *testing.T, m *Manager, want string) {
	t.Helper()
	got, err := os.ReadFile(m.opts.ConfigPath)
	if want == "" {
		if !errors.Is(err, os.ErrNotExist) {
			t.Errorf("live config exists: %s (%v)", got, err)
		}
	} else if string(got) != want {
		t.Errorf("live config: got %s (%v), want %s", got, err, want)
	}
	leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(m.opts.ConfigPath), ".xray-candidate-*"))
	if len(leftovers) != 0 {
		t.Errorf("temporary files were left behind: %v", leftovers)
	}
}

func waitFor(t *testing.T, what string, condition func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !condition(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s", what)
		}
	}
}

func TestApply(t *testing.T) {
	r := &fakeRunner{}
	m := newManager(t, "xray", r)
	if m.Running() {
		t.Error("running before the first apply")
	}

	mustApply(t, m, configA)
	mustApply(t, m, configA) // unchanged: must not restart
	if n := len(r.processes()); n != 1 || !m.Running() {
		t.Fatalf("%d starts, running %v; want one running process", n, m.Running())
	}

	mustApply(t, m, configB)
	p := r.processes()
	if len(p) != 2 || !exited(p[0]) || p[1].config != configB || !m.Running() {
		t.Error("the process was not replaced")
	}
	checkFile(t, m, configB)
}

func TestApplyRejectsBadConfigWithoutDroppingProcess(t *testing.T) {
	r := &fakeRunner{}
	m := newManager(t, "xray", r)
	mustApply(t, m, configA)

	err := m.Apply(context.Background(), []byte(configInvalid))
	if !errors.Is(err, ErrInvalidConfig) || !strings.Contains(err.Error(), "bad inbound") {
		t.Errorf("got error %v, want ErrInvalidConfig with the xray output", err)
	}
	if err := m.Apply(context.Background(), []byte("{")); !errors.Is(err, ErrInvalidConfig) {
		t.Errorf("malformed JSON: got error %v", err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := m.Apply(canceled, []byte(configB)); !errors.Is(err, context.Canceled) || errors.Is(err, ErrInvalidConfig) {
		t.Errorf("canceled: got error %v", err)
	}

	if p := r.processes(); len(p) != 1 || exited(p[0]) || !m.Running() {
		t.Error("the running process was dropped")
	}
	checkFile(t, m, configA)
}

func TestApplyRollsBack(t *testing.T) {
	r := &fakeRunner{}
	m := newManager(t, "xray", r)
	mustApply(t, m, configA)

	err := m.Apply(context.Background(), []byte(configCrash))
	if !errors.Is(err, ErrStartFailed) || errors.Is(err, ErrRollbackFailed) || !strings.Contains(err.Error(), "port in use") {
		t.Errorf("got error %v, want only ErrStartFailed with its reason", err)
	}
	p := r.processes()
	if len(p) != 3 || p[2].config != configA || !m.Running() {
		t.Error("the last known-good config is not running")
	}
	checkFile(t, m, configA)

	mustApply(t, m, configB) // the manager still works after a rollback
	checkFile(t, m, configB)
}

func TestFirstApplyFailureLeavesNothingBehind(t *testing.T) {
	m := newManager(t, "xray", &fakeRunner{})
	if err := m.Apply(context.Background(), []byte(configCrash)); !errors.Is(err, ErrStartFailed) {
		t.Errorf("got error %v, want ErrStartFailed", err)
	}
	if m.Running() {
		t.Error("running after a failed first start")
	}
	checkFile(t, m, "")
}

func TestFailedRollbackIsRetried(t *testing.T) {
	r := &fakeRunner{}
	m := newManager(t, "xray", r)
	mustApply(t, m, configA)

	r.failStarts(errors.New("out of memory"))
	err := m.Apply(context.Background(), []byte(configB))
	if !errors.Is(err, ErrStartFailed) || !errors.Is(err, ErrRollbackFailed) {
		t.Errorf("got error %v, want ErrStartFailed and ErrRollbackFailed", err)
	}
	if m.Running() {
		t.Error("running although no process could start")
	}
	checkFile(t, m, configA)

	r.failStarts(nil)
	waitFor(t, "the retry", m.Running)
	if p := r.processes(); p[len(p)-1].config != configA {
		t.Errorf("retried with %s", p[len(p)-1].config)
	}
}

func TestStopFailureKeepsOldConfig(t *testing.T) {
	r := &fakeRunner{}
	m := newManager(t, "xray", r)
	mustApply(t, m, configA)
	old := r.processes()[0]

	old.stopErr = errors.New("stuck")
	if err := m.Apply(context.Background(), []byte(configB)); !errors.Is(err, old.stopErr) {
		t.Errorf("got error %v, want %v", err, old.stopErr)
	}
	if len(r.processes()) != 1 || !m.Running() {
		t.Error("the old process is no longer managed")
	}
	checkFile(t, m, configA)
	old.stopErr = nil
}

func TestCrashIsRestarted(t *testing.T) {
	r := &fakeRunner{}
	m := newManager(t, "xray", r)
	mustApply(t, m, configA)
	r.processes()[0].exit(errors.New("segfault"))
	waitFor(t, "the restart", func() bool { return len(r.processes()) == 2 && m.Running() })
}

func TestStop(t *testing.T) {
	r := &fakeRunner{}
	m := newManager(t, "xray", r)
	if err := m.Stop(); err != nil {
		t.Errorf("stop before start: %v", err)
	}
	mustApply(t, m, configA)
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond) // many restart delays
	if len(r.processes()) != 1 || m.Running() {
		t.Error("a stopped process was restarted")
	}
	mustApply(t, m, configA) // the same config must start again after Stop
	if !m.Running() {
		t.Error("not running after stop and apply")
	}
}

func TestConcurrentApply(t *testing.T) {
	r := &fakeRunner{} // fails if two processes overlap
	m := newManager(t, "xray", r)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := m.Apply(context.Background(), fmt.Appendf(nil, `{"n":%d}`, i)); err != nil {
				t.Error(err)
			}
			m.Running()
		}()
	}
	wg.Wait()
	if !m.Running() {
		t.Error("not running")
	}
}

func TestNewRequiresPaths(t *testing.T) {
	for _, opts := range []Options{{}, {Binary: "xray"}, {ConfigPath: "config.json"}} {
		if _, err := New(opts); err == nil {
			t.Errorf("%+v was accepted", opts)
		}
	}
}

// TestExecRunner runs the full cycle with real processes; see TestMain.
func TestExecRunner(t *testing.T) {
	t.Setenv("ORBITA_ADMIN_PASS", "secret") // fakeXray fails if it sees this
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m := newManager(t, binary, nil)
	// Must exceed the time a process needs to start and exit.
	m.opts.StartupGrace = 2 * time.Second

	mustApply(t, m, configA)
	err = m.Apply(context.Background(), []byte(configInvalid))
	if !errors.Is(err, ErrInvalidConfig) || !strings.Contains(err.Error(), "fake xray: bad config") {
		t.Errorf("invalid config: got error %v", err)
	}
	err = m.Apply(context.Background(), []byte(configCrash))
	if !errors.Is(err, ErrStartFailed) || !strings.Contains(err.Error(), "fake xray: port in use") {
		t.Errorf("crashing config: got error %v", err)
	}
	if !m.Running() {
		t.Error("not running after the rollback")
	}
	checkFile(t, m, configA)
	if err := m.Stop(); err != nil {
		t.Error(err)
	}
	if m.Running() {
		t.Error("running after stop")
	}
}

func TestTailBuffer(t *testing.T) {
	var b tailBuffer
	for range 3 {
		if n, err := b.Write([]byte(strings.Repeat("x", maxOutputBytes-1))); n != maxOutputBytes-1 || err != nil {
			t.Fatalf("got %d, %v", n, err)
		}
	}
	_, _ = b.Write([]byte("end"))
	if len(b.data) != maxOutputBytes || !strings.HasSuffix(string(b.data), "xend") {
		t.Errorf("kept %d bytes", len(b.data))
	}
}
