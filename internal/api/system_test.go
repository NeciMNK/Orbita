package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/NeciMNK/orbita/internal/protocol"
	"github.com/NeciMNK/orbita/internal/updater"
)

// fakeUpdater answers without network and disk; internal/updater tests the real one.
type fakeUpdater struct {
	err     error
	applied int
}

func (f *fakeUpdater) Status() updater.Status {
	return updater.Status{CurrentVersion: "v1.0.0", LatestVersion: "v1.1.0", UpdateAvailable: true}
}

func (f *fakeUpdater) Check(context.Context) (updater.Status, error) { return f.Status(), f.err }

func (f *fakeUpdater) Apply(ctx context.Context) (updater.Result, error) {
	if err := errors.Join(f.err, ctx.Err()); err != nil {
		return updater.Result{}, err
	}
	f.applied++
	return updater.Result{Status: updater.StatusApplied, PreviousVersion: "v1.0.0", Version: "v1.1.0"}, nil
}

func TestSystemUpdateRoutes(t *testing.T) {
	a := newAuthAPI(t)
	updates, restarts := &fakeUpdater{}, 0
	a.handler = NewHandler(Options{
		Registry: protocol.NewRegistry(), Store: a.store, Updates: updates, Restart: func() { restarts++ },
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	anonymous, viewer, operator, owner := &client{authAPI: a, ip: "192.0.2.9"}, a.login("viewer"), a.login("operator"), a.login("owner")
	const status, check, apply = "/system/update", "/system/update/check", "/system/update/apply"

	anonymous.want("GET", "/system/metrics", "", http.StatusUnauthorized)
	anonymous.want("GET", status, "", http.StatusUnauthorized)
	viewer.want("GET", "/system/metrics", "", http.StatusOK)
	if got := decode[updater.Status](t, viewer.want("GET", status, "", http.StatusOK)); !got.UpdateAvailable || got.LatestVersion != "v1.1.0" {
		t.Errorf("unexpected status: %+v", got)
	}
	viewer.want("POST", check, "{}", http.StatusForbidden)
	operator.want("POST", check, "{}", http.StatusOK)
	viewer.want("POST", apply, "{}", http.StatusForbidden)
	operator.want("POST", apply, "{}", http.StatusForbidden)
	if updates.applied != 0 || restarts != 0 {
		t.Fatal("an update was installed without permission")
	}

	got := decode[updateResult](t, owner.want("POST", apply, "{}", http.StatusOK))
	if got.Status != "applied_restart_required" || got.Version != "v1.1.0" || !got.Restarting || updates.applied != 1 || restarts != 1 {
		t.Errorf("unexpected result: %+v, %d restarts", got, restarts)
	}
	for err, want := range map[error]int{
		updater.ErrNoUpdate: http.StatusConflict, updater.ErrNotWritable: http.StatusConflict,
		fmt.Errorf("%w: x", updater.ErrChecksum): http.StatusBadGateway,
	} {
		updates.err = err
		owner.want("POST", apply, "{}", want)
	}
	operator.want("POST", check, "{}", http.StatusBadGateway)
	if restarts != 1 {
		t.Error("a failed update restarted the panel")
	}
	const failed = "system.update.apply_failed"
	if got := a.auditActions("system.", testPassword); got != "system.update.apply "+failed+" "+failed+" "+failed {
		t.Errorf("unexpected audit entries: %s", got)
	}
}

func TestSystemMetrics(t *testing.T) {
	got := call[systemMetrics](newTestAPI(t), "GET", "/system/metrics", "", http.StatusOK)
	if got.Version != "test" || got.GoVersion == "" || got.Goroutines < 1 || got.MemAllocMB <= 0 || got.UptimeSeconds < 0 {
		t.Errorf("unexpected metrics: %+v", got)
	}
}

func TestSystemHostStats(t *testing.T) {
	dir := t.TempDir()
	h := &hostStats{dir: dir}
	var out systemMetrics
	if h.read(&out); out.HostMemUsedPct != nil || out.HostLoad1 != nil || out.HostCPUPct != nil {
		t.Errorf("values without procfs: %+v", out)
	}
	for name, content := range map[string]string{
		"meminfo": "MemTotal:        1000 kB\nMemFree:          100 kB\nMemAvailable:     750 kB\n",
		"loadavg": "0.42 0.30 0.20 1/234 5678\n",
		"stat":    "cpu  100 0 100 700 100 0 0 0 50 0\ncpu0 1 2 3 4 5\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h.read(&out)
	if out.HostMemUsedPct == nil || *out.HostMemUsedPct != 25 || out.HostLoad1 == nil || *out.HostLoad1 != 0.42 {
		t.Errorf("unexpected metrics: %+v", out)
	}
	if out.HostCPUPct != nil {
		t.Error("one sample cannot give a CPU load")
	}
	// 200 more ticks, 50 of them idle or waiting.
	const next = "cpu  200 0 150 730 120 0 0 0 90 0\n"
	if got := h.cpu(next, h.lastAt.Add(time.Second)); got != nil {
		t.Errorf("got %v before the interval has passed", *got)
	}
	if got := h.cpu(next, h.lastAt.Add(minCPUInterval)); got == nil || *got != 75 {
		t.Errorf("unexpected CPU load: %v", got)
	}
	for _, broken := range []string{"", "cpu 1 2", "cpu a b c d e f", "intr 1 2 3 4 5 6"} {
		if _, ok := parseCPUTimes(broken); ok {
			t.Errorf("%q was accepted", broken)
		}
	}
	if parseLoad1("NaN 1 1") != nil || parseMemUsed("MemTotal: 0 kB\nMemAvailable: 0 kB\n") != nil {
		t.Error("unusable values were accepted")
	}
}

func TestSystemSubscriptionURL(t *testing.T) {
	a := newTestAPI(t)
	url := func() string {
		return call[subSettingsInfo](a, "GET", "/sub-settings", "", http.StatusOK).PublicURL
	}
	if got := url(); got != "" {
		t.Errorf("got %q without any configuration", got)
	}
	settings := a.store.EdgeProxy()
	settings.SubDomain, settings.Enabled = "sub.example.com", false
	a.store.UpdateEdgeProxy(settings, Actor{})
	if got := url(); got != "" {
		t.Errorf("got %q while the Edge Proxy is off", got)
	}
	settings.Enabled = true
	a.store.UpdateEdgeProxy(settings, Actor{})
	if got := url(); got != "https://sub.example.com" {
		t.Errorf("got %q with the Edge Proxy", got)
	}
	s := &server{Options: Options{Store: a.store, SubPublicURL: "https://links.example.com:8443"}}
	if got := s.subPublicURL(); got != "https://links.example.com:8443" {
		t.Errorf("got %q, want the configured URL", got)
	}
}
