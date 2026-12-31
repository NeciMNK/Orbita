package api

// This file implements the endpoints about the panel itself: telemetry of its process and
// machine, and updates from GitHub releases. The update logic lives in internal/updater.

import (
	"context"
	"errors"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NeciMNK/orbita/internal/updater"
)

// updateTimeout bounds an installation including its downloads.
const updateTimeout = 10 * time.Minute

// SystemUpdater finds and installs releases of the panel. *updater.Manager implements it.
type SystemUpdater interface {
	// Status returns the result of the latest check without network access.
	Status() updater.Status
	Check(ctx context.Context) (updater.Status, error)
	// Apply installs the latest release, which then waits for a restart.
	Apply(ctx context.Context) (updater.Result, error)
}

// ----- Telemetry -----

// systemMetrics is the SystemMetrics schema of api/openapi.yaml. The host values are nil where
// they cannot be read, e.g. on Windows: a zero would look like an idle machine.
type systemMetrics struct {
	Version        string   `json:"version"`
	GoVersion      string   `json:"go_version"`
	UptimeSeconds  int64    `json:"uptime_seconds"`
	Goroutines     int      `json:"goroutines"`
	MemAllocMB     float64  `json:"mem_alloc_mb"`
	HostMemUsedPct *float64 `json:"host_mem_used_pct"`
	HostCPUPct     *float64 `json:"host_cpu_pct"`
	HostLoad1      *float64 `json:"host_load1"`
}

func (s *server) getSystemMetrics(w http.ResponseWriter, _ *http.Request) {
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	out := systemMetrics{
		Version: s.Version, GoVersion: runtime.Version(), UptimeSeconds: int64(time.Since(s.started).Seconds()),
		Goroutines: runtime.NumGoroutine(), MemAllocMB: round1(float64(mem.Alloc) / (1 << 20)),
	}
	s.host.read(&out)
	s.writeJSON(w, http.StatusOK, out)
}

// minCPUInterval is the shortest period over which the CPU load is measured. Several open
// dashboards would otherwise shorten it for each other until the value is only noise.
const minCPUInterval = 2 * time.Second

// hostStats reads the state of the machine from procfs. The format of the files is described in
// proc(5). It is safe for concurrent use.
type hostStats struct {
	dir string // "/proc", except in tests

	mu       sync.Mutex // guards the fields below
	last     cpuTimes   // counters at the start of the current period
	lastAt   time.Time
	lastLoad *float64 // result of the previous period; nil until there are two samples
}

// read fills in the values of the host and leaves those nil that are not available.
func (h *hostStats) read(out *systemMetrics) {
	text := func(name string) string {
		data, _ := os.ReadFile(filepath.Join(h.dir, name)) // missing on other systems than Linux
		return string(data)
	}
	out.HostMemUsedPct = parseMemUsed(text("meminfo"))
	out.HostLoad1 = parseLoad1(text("loadavg"))
	out.HostCPUPct = h.cpu(text("stat"), time.Now())
}

// cpu returns the CPU load since the previous period. The kernel only counts the time since boot,
// so the first call has no result.
func (h *hostStats) cpu(stat string, now time.Time) *float64 {
	times, ok := parseCPUTimes(stat)
	if !ok {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.lastAt.IsZero() && now.Sub(h.lastAt) < minCPUInterval {
		return h.lastLoad
	}
	// The idle counter may run backwards a little, which must not wrap around.
	if !h.lastAt.IsZero() && times.total > h.last.total && times.idle >= h.last.idle {
		busy := 1 - float64(times.idle-h.last.idle)/float64(times.total-h.last.total)
		h.lastLoad = percent(busy)
	}
	h.last, h.lastAt = times, now
	return h.lastLoad
}

type cpuTimes struct{ total, idle uint64 }

// parseCPUTimes reads the first line of /proc/stat, the sum over all processors.
func parseCPUTimes(stat string) (cpuTimes, bool) {
	line, _, _ := strings.Cut(stat, "\n")
	fields := strings.Fields(line)
	if len(fields) < 6 || fields[0] != "cpu" {
		return cpuTimes{}, false
	}
	var out cpuTimes
	// user, nice, system, idle, iowait, irq, softirq, steal. The guest times that follow are
	// already part of user and nice.
	for i, field := range fields[1:min(len(fields), 9)] {
		n, err := strconv.ParseUint(field, 10, 64)
		if err != nil {
			return cpuTimes{}, false
		}
		out.total += n
		if i == 3 || i == 4 {
			out.idle += n
		}
	}
	return out, true
}

// parseMemUsed returns the used share of the memory. MemAvailable, unlike MemFree, counts the
// caches that the kernel gives up on demand.
func parseMemUsed(meminfo string) *float64 {
	values := make(map[string]float64)
	for line := range strings.Lines(meminfo) {
		name, rest, _ := strings.Cut(line, ":")
		if fields := strings.Fields(rest); len(fields) > 0 && (name == "MemTotal" || name == "MemAvailable") {
			if n, err := strconv.ParseUint(fields[0], 10, 64); err == nil {
				values[name] = float64(n)
			}
		}
	}
	available, ok := values["MemAvailable"]
	if !ok || values["MemTotal"] == 0 {
		return nil
	}
	return percent(1 - available/values["MemTotal"])
}

func parseLoad1(loadavg string) *float64 {
	first, _, _ := strings.Cut(loadavg, " ")
	load, err := strconv.ParseFloat(first, 64)
	// NaN and infinity parse, but JSON cannot express them.
	if err != nil || math.IsNaN(load) || math.IsInf(load, 0) {
		return nil
	}
	return &load
}

func percent(share float64) *float64 {
	p := round1(min(max(share, 0), 1) * 100)
	return &p
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }

// ----- Updates -----

func (s *server) getUpdate(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.Updates.Status())
}

func (s *server) checkUpdate(w http.ResponseWriter, r *http.Request) {
	status, err := s.Updates.Check(r.Context())
	if err != nil {
		s.writeError(w, http.StatusBadGateway, "update check failed: "+err.Error())
		return
	}
	s.writeJSON(w, http.StatusOK, status)
}

// updateResult is the SystemUpdateResult schema of api/openapi.yaml.
type updateResult struct {
	updater.Result
	// Restarting tells whether the panel restarts by itself now. Otherwise an admin has to.
	Restarting bool `json:"restarting"`
}

// applyUpdate is reserved for owners by the route table in NewHandler: it replaces the code that
// holds all keys, and interrupts the panel for everybody.
func (s *server) applyUpdate(w http.ResponseWriter, r *http.Request) {
	// The downloads take longer than the timeouts of the server, which are made for small
	// requests. An expired read deadline would cancel the request, too. Errors only mean that the
	// writer has no deadlines, as in tests.
	control, deadline := http.NewResponseController(w), time.Now().Add(updateTimeout+time.Minute)
	_ = control.SetReadDeadline(deadline)
	_ = control.SetWriteDeadline(deadline)

	// Detached from the request: a closed tab or an impatient proxy must not decide whether the
	// update happens. The shutdown of the panel still stops it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), updateTimeout)
	defer cancel()
	go func() {
		select {
		case <-s.Shutdown: // never, if nil
			cancel()
		case <-ctx.Done():
		}
	}()

	actor, from := s.actor(r), s.Updates.Status().CurrentVersion
	result, err := s.Updates.Apply(ctx)
	if err != nil {
		s.Logger.Error("update failed", "error", err)
		s.Store.recordUpdate("system.update.apply_failed", actor, map[string]any{"from": from, "error": err.Error()})
		status := http.StatusBadGateway
		switch {
		case errors.Is(err, updater.ErrNoUpdate), errors.Is(err, updater.ErrBusy), errors.Is(err, updater.ErrRestartRequired),
			errors.Is(err, updater.ErrUnsupported), errors.Is(err, updater.ErrNotWritable):
			status = http.StatusConflict
		}
		s.writeError(w, status, "update failed: "+err.Error())
		return
	}
	s.Store.recordUpdate("system.update.apply", actor, map[string]any{"from": result.PreviousVersion, "to": result.Version})
	s.writeJSON(w, http.StatusOK, updateResult{Result: result, Restarting: s.Restart != nil})
	if s.Restart != nil {
		// The graceful shutdown waits for this request, so the response still arrives.
		s.Restart()
	}
}

// recordUpdate writes the audit entry for an update of the panel.
func (s *MemoryStore) recordUpdate(action string, actor Actor, payload map[string]any) {
	s.mu.Lock()
	defer s.unlock()
	s.record(action, "system", "panel", actor, payload)
}
