package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/NeciMNK/orbita/internal/protocol"
	"github.com/NeciMNK/orbita/internal/sysmetrics"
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
	a := newTestAPI(t)
	got := call[systemMetrics](a, "GET", "/system/metrics", "", http.StatusOK)
	if got.Version != "test" || got.GoVersion == "" || got.Goroutines < 1 || got.MemAllocMB <= 0 || got.UptimeSeconds < 0 {
		t.Errorf("unexpected metrics: %+v", got)
	}
	fields := call[map[string]any](a, "GET", "/system/metrics", "", http.StatusOK)
	// Present on every system, if only as null: the web UI and older clients rely on the names.
	for _, name := range []string{
		"version", "go_version", "uptime_seconds", "goroutines", "mem_alloc_mb", "host_mem_used_pct", "host_cpu_pct", "host_load1",
		"vcpu_count", "cpu_avg_pct", "cpu_peak_pct", "host_mem_used_bytes", "host_mem_total_bytes", "mem_avg_pct", "mem_peak_pct",
		"swap_used_pct", "swap_used_bytes", "swap_total_bytes", "swap_avg_pct", "swap_peak_pct",
		"disk_used_pct", "disk_used_bytes", "disk_total_bytes", "disk_free_bytes", "disk_avg_pct",
		"net_tx_bps", "net_rx_bps", "net_total_tx_bytes", "net_total_rx_bytes", "net_avg_tx_bps", "net_avg_rx_bps", "net_peak_bps",
		"tcp_sockets", "udp_sockets", "total_sockets", "host_uptime_seconds", "server_ips", "history",
	} {
		if _, ok := fields[name]; !ok {
			t.Errorf("%s is missing", name)
		}
	}
}

// The history must come from the collector of the panel, and not start with the first request.
func TestSystemMetricsHistory(t *testing.T) {
	collector := sysmetrics.New(sysmetrics.Options{Interval: time.Millisecond, Capacity: 3})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go collector.Run(ctx)
	for deadline := time.Now().Add(10 * time.Second); len(collector.Snapshot().History) < 3; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the collector does not sample")
		}
	}
	a := newTestAPI(t)
	a.handler = NewHandler(Options{
		Registry: protocol.NewRegistry(), Store: a.store, Metrics: collector, disableAuth: true,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	got := call[systemMetrics](a, "GET", "/system/metrics", "", http.StatusOK)
	if len(got.History) != 3 || got.HistoryCapacity != 3 || got.VCPUCount < 1 {
		t.Errorf("unexpected history: %+v", got.Snapshot)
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
