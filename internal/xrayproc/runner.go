package xrayproc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

const (
	maxOutputBytes = 4 << 10
	killTimeout    = 5 * time.Second
)

// Runner executes Xray. Tests replace it with a fake.
type Runner interface {
	// Run executes a short command and returns the end of its output. The error
	// is non-nil if the command could not run or exited with a non-zero status.
	Run(ctx context.Context, binary string, args ...string) (output []byte, err error)
	// Start launches a long-running process.
	Start(binary string, args ...string) (Process, error)
}

// Process is a started process. It is safe for concurrent use.
type Process interface {
	// Done is closed when the process has exited.
	Done() <-chan struct{}
	// Err describes the exit; nil means status 0. Call it only after Done is closed.
	Err() error
	// Stop asks the process to exit, kills it when ctx ends, and returns once it
	// is gone. An error means that the process may still be running.
	Stop(ctx context.Context) error
}

// ExecRunner runs real processes. Their output is kept only for error messages:
// Xray's access log shows which sites users visit, so it is not forwarded.
type ExecRunner struct{}

// Run implements Runner.
func (ExecRunner) Run(ctx context.Context, binary string, args ...string) ([]byte, error) {
	var output tailBuffer
	cmd := command(exec.CommandContext(ctx, binary, args...), &output)
	err := cmd.Run()
	return output.data, err
}

// Start implements Runner.
func (ExecRunner) Start(binary string, args ...string) (Process, error) {
	p := &execProcess{done: make(chan struct{})}
	p.cmd = command(exec.Command(binary, args...), &p.output)
	if err := p.cmd.Start(); err != nil {
		return nil, err
	}
	go func() {
		if err := p.cmd.Wait(); err != nil {
			p.err = fmt.Errorf("%w: %s", err, bytes.TrimSpace(p.output.data))
		}
		close(p.done) // publishes p.err to readers
	}()
	return p, nil
}

func command(cmd *exec.Cmd, output *tailBuffer) *exec.Cmd {
	cmd.Env = childEnv(os.Environ())
	// With one writer for both streams, os/exec copies them in one goroutine, so
	// tailBuffer needs no lock.
	cmd.Stdout, cmd.Stderr = output, output
	// Do not wait forever for a grandchild that keeps the output pipe open.
	cmd.WaitDelay = killTimeout
	return cmd
}

// childEnv keeps only the variables Xray needs. The environment of the panel
// contains secrets such as DATABASE_URL and ORBITA_ADMIN_PASS, which another
// program must not inherit.
func childEnv(environ []string) []string {
	allowed := []string{"PATH", "HOME", "TMPDIR", "TMP", "TEMP", "SYSTEMROOT", "SSL_CERT_FILE", "SSL_CERT_DIR"}
	env := []string{} // non-nil, because nil means "inherit everything"
	for _, entry := range environ {
		name, _, _ := strings.Cut(entry, "=")
		name = strings.ToUpper(name) // Windows names are case-insensitive
		if slices.Contains(allowed, name) || strings.HasPrefix(name, "XRAY_") {
			env = append(env, entry)
		}
	}
	return env
}

type execProcess struct {
	cmd    *exec.Cmd
	output tailBuffer
	done   chan struct{}
	err    error // written before done is closed
}

func (p *execProcess) Done() <-chan struct{} { return p.done }

func (p *execProcess) Err() error { return p.err }

func (p *execProcess) Stop(ctx context.Context) error {
	// An interrupt lets Xray close its connections. Windows cannot deliver it to
	// another process, so there Signal fails and the process is killed at once.
	if err := p.cmd.Process.Signal(os.Interrupt); err == nil {
		select {
		case <-p.done:
			return nil
		case <-ctx.Done():
		}
	}
	if err := p.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("kill xray: %w", err)
	}
	// Wait for the exit, which releases the ports. The limit covers a process
	// stuck in the kernel and exceeds the WaitDelay of the command.
	select {
	case <-p.done:
		return nil
	case <-time.After(2 * killTimeout):
		return errors.New("xray did not exit after being killed")
	}
}

// tailBuffer keeps the last maxOutputBytes written to it. Xray may run for
// months, so its output must not accumulate, and the end holds the fatal error.
type tailBuffer struct{ data []byte }

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.data = append(b.data, p...)
	if extra := len(b.data) - maxOutputBytes; extra > 0 {
		b.data = append(b.data[:0], b.data[extra:]...)
	}
	return len(p), nil
}
