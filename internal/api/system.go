package api

// This file implements the endpoints about the panel itself: telemetry of its process and
// machine, and updates from GitHub releases. The machine is observed by internal/sysmetrics, and
// the update logic lives in internal/updater.

import (
	"context"
	"errors"
	"math"
	"net/http"
	"runtime"
	"time"

	"github.com/NeciMNK/orbita/internal/sysmetrics"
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

// systemMetrics is the SystemMetrics schema of api/openapi.yaml. The values of the machine come
// from the background collector, those of the panel process are read for each request.
type systemMetrics struct {
	Version       string  `json:"version"`
	GoVersion     string  `json:"go_version"`
	UptimeSeconds int64   `json:"uptime_seconds"`
	Goroutines    int     `json:"goroutines"`
	MemAllocMB    float64 `json:"mem_alloc_mb"`
	sysmetrics.Snapshot
}

func (s *server) getSystemMetrics(w http.ResponseWriter, _ *http.Request) {
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	s.writeJSON(w, http.StatusOK, systemMetrics{
		Version: s.Version, GoVersion: runtime.Version(), UptimeSeconds: int64(time.Since(s.started).Seconds()),
		Goroutines: runtime.NumGoroutine(), MemAllocMB: math.Round(float64(mem.Alloc)/(1<<20)*10) / 10,
		Snapshot: s.Metrics.Snapshot(),
	})
}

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
