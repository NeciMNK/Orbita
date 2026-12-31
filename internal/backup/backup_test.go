package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

const validState = `{"schema_version":1,"users":[{},{}],"hosts":[{}],"nodes":[{},{},{}],"certificates":[]}`

var testNow = time.Date(2030, 1, 15, 12, 0, 0, 0, time.UTC)

// testManager is a manager with a settable clock and state.
type testManager struct {
	*Manager
	t     *testing.T
	dir   string
	clock time.Time
	state string
}

func newTestManager(t *testing.T, change func(*Options)) *testManager {
	t.Helper()
	m := &testManager{t: t, dir: filepath.Join(t.TempDir(), "backups"), clock: testNow, state: validState}
	opts := Options{
		Dir: m.dir, Source: func() ([]byte, error) { return []byte(m.state), nil },
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if change != nil {
		change(&opts)
	}
	var err error
	if m.Manager, err = New(opts); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	m.now = func() time.Time { return m.clock }
	return m
}

func (m *testManager) mustCreate() Info {
	m.t.Helper()
	info, err := m.Create()
	if err != nil {
		m.t.Fatal(err)
	}
	return info
}

func (m *testManager) mustList() []Info {
	m.t.Helper()
	list, err := m.List()
	if err != nil {
		m.t.Fatal(err)
	}
	return list
}

func TestCreateListVerify(t *testing.T) {
	m := newTestManager(t, nil)
	if list := m.mustList(); list == nil || len(list) != 0 {
		t.Errorf("want an empty list that is not null, got %#v", list)
	}
	info := m.mustCreate()
	if info.ID != "orbita-backup-20300115-120000.json" || !info.CreatedAt.Equal(testNow) || !info.Verified ||
		info.SizeBytes != int64(len(validState)) || len(info.SHA256) != 64 || info.Offsite != OffsiteDisabled {
		t.Errorf("unexpected backup: %+v", info)
	}
	report, err := m.Verify(info.ID)
	want := Report{ID: info.ID, SchemaVersion: 1, SHA256: info.SHA256, Users: 2, Hosts: 1, Nodes: 3}
	if err != nil || report != want {
		t.Errorf("got %+v (%v), want %+v", report, err, want)
	}
	for _, name := range []string{info.ID, info.ID + checksumSuffix} {
		file, err := os.Stat(filepath.Join(m.dir, name))
		if err != nil || runtime.GOOS != "windows" && file.Mode().Perm() != 0o600 {
			t.Errorf("%s: unexpected mode %v (%v)", name, file, err)
		}
	}
	// A second one in the same second must not replace the first.
	if second := m.mustCreate(); second.ID != "orbita-backup-20300115-120001.json" {
		t.Errorf("unexpected second backup: %+v", second)
	}
	if list := m.mustList(); len(list) != 2 || list[0].ID <= list[1].ID {
		t.Errorf("want newest first, got %+v", list)
	}
}

func TestVerifyDetectsDamage(t *testing.T) {
	for name, damage := range map[string]func(t *testing.T, path string){
		"changed content": func(t *testing.T, path string) {
			write(t, path, strings.Replace(validState, `"users":[{},{}]`, `"users":[{}]`, 1))
		},
		"truncated": func(t *testing.T, path string) { write(t, path, validState[:20]) },
		"changed checksum": func(t *testing.T, path string) {
			write(t, path+checksumSuffix, strings.Repeat("0", 64)+"  "+filepath.Base(path))
		},
		"foreign checksum":    func(t *testing.T, path string) { write(t, path+checksumSuffix, strings.Repeat("0", 64)+"  other.json") },
		"unreadable checksum": func(t *testing.T, path string) { write(t, path+checksumSuffix, "x") },
		"missing checksum": func(t *testing.T, path string) {
			if err := os.Remove(path + checksumSuffix); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := newTestManager(t, nil)
			id := m.mustCreate().ID
			damage(t, filepath.Join(m.dir, id))
			if _, err := m.Verify(id); !errors.Is(err, ErrCorrupt) {
				t.Errorf("got %v", err)
			}
			if list := m.mustList(); len(list) != 1 || list[0].Verified {
				t.Errorf("the damaged backup still counts as verified: %+v", list)
			}
		})
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestInvalidStates uses correct checksums, so that only the content can be the reason.
func TestInvalidStates(t *testing.T) {
	for _, state := range []string{
		``, `null`, `[]`, `{`, validState + `{}`, `{"schema_version":1}`,
		strings.Replace(validState, `"schema_version":1`, `"schema_version":2`, 1),
		strings.Replace(validState, `"nodes":[{},{},{}]`, `"nodes":null`, 1),
		strings.Replace(validState, `"hosts":[{}]`, `"hosts":{}`, 1),
	} {
		m := newTestManager(t, nil)
		m.state = state
		if _, err := m.Create(); !errors.Is(err, ErrCorrupt) {
			t.Errorf("%s: got %v", state, err)
		}
	}
	m := newTestManager(t, func(o *Options) { o.Check = func([]byte) error { return errors.New("duplicate user") } })
	if _, err := m.Create(); !errors.Is(err, ErrCorrupt) || !strings.Contains(err.Error(), "duplicate user") {
		t.Errorf("the result of Check is ignored: %v", err)
	}
}

func TestVerifyRefusesOtherFiles(t *testing.T) {
	m := newTestManager(t, nil)
	write(t, filepath.Join(filepath.Dir(m.dir), "state.json"), validState)
	for _, id := range []string{
		"", ".", "../state.json", `..\state.json`, "orbita-backup-20300115-120000.json", "orbita-backup-20301315-120000.json",
		"orbita-backup-20300115-120000.json.sha256", "x/orbita-backup-20300115-120000.json",
	} {
		if _, err := m.Verify(id); !errors.Is(err, ErrNotFound) {
			t.Errorf("%q: got %v", id, err)
		}
	}
}

func TestRetention(t *testing.T) {
	m := newTestManager(t, func(o *Options) { o.Keep = 3 })
	write(t, filepath.Join(m.dir, "notes.txt"), "not a backup")
	for range 5 {
		m.mustCreate()
		m.clock = m.clock.Add(24 * time.Hour)
	}
	list := m.mustList()
	if len(list) != 3 || list[2].ID != "orbita-backup-20300117-120000.json" {
		t.Errorf("unexpected backups: %+v", list)
	}
	if entries, err := os.ReadDir(m.dir); err != nil || len(entries) != 7 { // 3 pairs and the notes
		t.Errorf("unexpected files: %v (%v)", entries, err)
	}
	// After the clock was set back, the new backup is the oldest one by name.
	m.clock = testNow.AddDate(-1, 0, 0)
	created := m.mustCreate()
	if list = m.mustList(); len(list) != 3 || list[2].ID != created.ID {
		t.Errorf("the new backup was removed: %+v", list)
	}
}

func TestDefaultRetention(t *testing.T) {
	m := newTestManager(t, nil)
	for range DefaultKeep + 2 {
		m.mustCreate()
	}
	if n := len(m.mustList()); n != 14 {
		t.Errorf("got %d backups, want 14", n)
	}
}

func TestFailedCreateKeepsOldBackups(t *testing.T) {
	m := newTestManager(t, func(o *Options) { o.Keep = 1 })
	old := m.mustCreate()
	m.clock, m.state = m.clock.Add(time.Hour), "{"
	if _, err := m.Create(); err == nil {
		t.Fatal("an invalid state was accepted")
	}
	if report, err := m.Verify(old.ID); err != nil || report.Users != 2 {
		t.Errorf("the good backup is gone: %+v (%v)", report, err)
	}
}

func TestUntilDue(t *testing.T) {
	m := newTestManager(t, nil)
	if d := m.untilDue(); d != 0 {
		t.Errorf("the first backup waits %v", d)
	}
	m.mustCreate()
	for age, want := range map[time.Duration]time.Duration{
		0: 24 * time.Hour, 20 * time.Hour: 4 * time.Hour, 48 * time.Hour: 0, -100 * time.Hour: 24 * time.Hour,
	} {
		m.clock = testNow.Add(age)
		if d := m.untilDue(); d != want {
			t.Errorf("age %v: due in %v, want %v", age, d, want)
		}
	}
}

func TestRunStopsWithContext(t *testing.T) {
	created := make(chan struct{}, 100)
	m := newTestManager(t, func(o *Options) {
		o.Interval = time.Millisecond
		o.Source = func() ([]byte, error) { created <- struct{}{}; return []byte(validState), nil }
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); m.Run(ctx) }()
	for range 2 {
		select {
		case <-created:
		case <-time.After(10 * time.Second):
			t.Fatal("no scheduled backup")
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run ignores the context")
	}
}

// fakeUploader records its calls and can block or fail.
type fakeUploader struct {
	mu    sync.Mutex
	files []string
	err   error
	block bool
}

func (u *fakeUploader) Upload(ctx context.Context, files []string) error {
	if u.block {
		<-ctx.Done()
		return ctx.Err()
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.files = append(u.files, files...)
	return u.err
}

func TestOffsiteUpload(t *testing.T) {
	for want, uploader := range map[OffsiteStatus]*fakeUploader{
		OffsiteUploaded: {}, OffsiteFailed: {err: errors.New("target hunter2 is down")}, OffsitePending: {block: true},
	} {
		m := newTestManager(t, func(o *Options) { o.Uploader = uploader })
		id := m.mustCreate().ID
		if want != OffsitePending {
			m.wg.Wait()
			if len(uploader.files) != 2 || filepath.Base(uploader.files[0]) != id || !strings.HasSuffix(uploader.files[1], ".sha256") {
				t.Errorf("unexpected files: %v", uploader.files)
			}
		}
		if info := m.mustList()[0]; info.Offsite != want || strings.Contains(fmt.Sprint(info), "hunter2") {
			t.Errorf("got %+v, want %s", info, want)
		}
		m.Close() // must also end the blocked upload
	}
}

func TestNewUploader(t *testing.T) {
	if u, err := NewUploader(UploaderConfig{}); u != nil || err != nil {
		t.Errorf("got %v, %v", u, err)
	}
	for _, c := range []UploaderConfig{
		{Command: "copy", SFTPURL: "sftp://u@example.com/"},
		{SFTPURL: "ftp://u:hunter2@example.com/"}, {SFTPURL: "sftp://u:hunter2@example.com/"}, {SFTPURL: "sftp://example.com/"},
		{SFTPURL: "sftp://-oProxyCommand=x@example.com/"}, {SFTPURL: "sftp://u@-oProxyCommand=x/"},
		{SFTPURL: `sftp://u@example.com/a"b`}, {SFTPURL: "sftp://u@example.com:99999/"},
		{SFTPURL: "sftp://u@example.com/", SFTPKnownHosts: "a\"b"},
	} {
		if u, err := NewUploader(c); err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%+v: got %v, %v", c, u, err)
		}
	}
	u, err := NewUploader(UploaderConfig{SFTPURL: "sftp://orbita@backup.example.com:2222/srv/orbita/", SFTPKeyFile: "/etc/key"})
	if err != nil {
		t.Fatal(err)
	}
	sftp := u.(*SFTPUploader)
	if args := strings.Join(append(sftp.args, sftp.target), " "); !strings.Contains(args, "StrictHostKeyChecking=yes") ||
		!strings.HasSuffix(args, "-P 2222 -i /etc/key -o IdentitiesOnly=yes orbita@backup.example.com") {
		t.Errorf("unexpected arguments: %s", args)
	}
	batch, err := sftp.batch([]string{"/data/my backups/b.json"})
	want := "put \"/data/my backups/b.json\" \"/srv/orbita/b.json.part\"\nrename \"/srv/orbita/b.json.part\" \"/srv/orbita/b.json\"\n"
	if err != nil || batch != want {
		t.Errorf("got %q (%v), want %q", batch, err, want)
	}
	if _, err := sftp.batch([]string{"a\nrm *"}); err == nil {
		t.Error("a line break in a path was accepted")
	}
}

// TestUploadHelper is no test: TestCommandUploader runs it as the upload program.
func TestUploadHelper(t *testing.T) {
	target := os.Getenv("UPLOAD_HELPER_TARGET")
	if target == "" {
		return
	}
	args := os.Args[len(os.Args)-2:]
	if os.Getenv("ORBITA_ADMIN_PASS") != "" || target == "fail" {
		fmt.Println("hunter2")
		os.Exit(3)
	}
	if err := os.WriteFile(target, []byte(strings.Join(args, "\n")), 0o600); err != nil {
		os.Exit(4)
	}
}

func TestCommandUploader(t *testing.T) {
	target := filepath.Join(t.TempDir(), "out")
	t.Setenv("UPLOAD_HELPER_TARGET", target)
	t.Setenv("ORBITA_ADMIN_PASS", "secret") // must not reach the program
	u := CommandUploader{Args: []string{os.Args[0], "-test.run=^TestUploadHelper$", "--"}}
	if err := u.Upload(context.Background(), []string{"a.json", "a.json.sha256"}); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "a.json\na.json.sha256" {
		t.Errorf("unexpected arguments: %q (%v)", got, err)
	}
	t.Setenv("UPLOAD_HELPER_TARGET", "fail")
	err := u.Upload(context.Background(), []string{"a", "b"})
	if err == nil || !strings.Contains(err.Error(), "status 3") || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("unexpected error: %v", err)
	}
	if err := (CommandUploader{Args: []string{"/no/such/hunter2"}}).Upload(context.Background(), nil); err == nil ||
		strings.Contains(err.Error(), "hunter2") {
		t.Errorf("unexpected error: %v", err)
	}
}
