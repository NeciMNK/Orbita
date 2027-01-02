package api

// This file implements the endpoints and the background job for the connections to hosting providers.
// The drivers and the rules for bookings live in internal/billing.
//
// A sync has two steps: the request to the provider, without any lock, and storing its result under
// the store lock. Connectors leave this file only in their redacted form.

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/NeciMNK/orbita/internal/billing"
)

// hosterSyncCheck is the pause between two looks for connectors that are due.
const hosterSyncCheck = 5 * time.Minute

// hosterRequest is the HosterConnectorRequest schema of api/openapi.yaml.
type hosterRequest struct {
	Name              string               `json:"name"`
	Driver            string               `json:"driver"`
	Enabled           bool                 `json:"enabled"`
	LinkedServerID    string               `json:"linked_server_id"`
	SyncIntervalHours int                  `json:"sync_interval_hours"`
	Config            billing.HosterConfig `json:"config"`
}

func (r hosterRequest) connector() billing.HosterConnector {
	return billing.HosterConnector{
		Name: r.Name, Driver: r.Driver, Enabled: r.Enabled, LinkedServerID: strings.ToLower(r.LinkedServerID),
		SyncIntervalHours: r.SyncIntervalHours, Config: r.Config,
	}
}

// hosterDriver is the HosterDriver schema of api/openapi.yaml.
type hosterDriver struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

func (s *server) listHosterDrivers(w http.ResponseWriter, _ *http.Request) {
	out := []hosterDriver{}
	for _, p := range billing.HosterProviders() {
		out = append(out, hosterDriver{p.ID(), p.Name(), p.Description()})
	}
	s.writeJSON(w, http.StatusOK, out)
}

func (s *server) listHosters(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.Store.Hosters())
}

func (s *server) createHoster(w http.ResponseWriter, r *http.Request) {
	var req hosterRequest
	if !s.readJSON(w, r, &req) {
		return
	}
	created, err := s.Store.CreateHoster(req.connector(), s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, created)
}

func (s *server) updateHoster(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	var req hosterRequest
	if !s.readJSON(w, r, &req) {
		return
	}
	updated, err := s.Store.UpdateHoster(id, req.connector(), s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, updated)
}

func (s *server) deleteHoster(w http.ResponseWriter, r *http.Request) {
	s.deleteByID(w, r, s.Store.DeleteHoster)
}

// syncHoster answers 200 also if the provider fails: the request worked, and last_status and
// last_error of the connector tell the result.
func (s *server) syncHoster(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	report, err := s.Store.SyncHoster(r.Context(), id, s.HosterClient, s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, report)
}

// Hosters returns all connectors without their credentials.
func (s *MemoryStore) Hosters() []billing.HosterConnector {
	out := s.ledger.Hosters()
	for i := range out {
		out[i] = out[i].Redacted()
	}
	return out
}

// hosterAudit describes a connector without its address, which may contain a credential.
func hosterAudit(c billing.HosterConnector) map[string]any {
	return map[string]any{
		"name": c.Name, "driver": c.Driver, "enabled": c.Enabled, "linked_server_id": c.LinkedServerID, "sync_interval_hours": c.SyncIntervalHours,
	}
}

// CreateHoster adds a connector and returns it without its credentials.
func (s *MemoryStore) CreateHoster(c billing.HosterConnector, actor Actor) (billing.HosterConnector, error) {
	s.mu.Lock()
	defer s.unlock()
	c.ID = newUUID()
	created, err := s.ledger.AddHoster(c)
	if err != nil {
		return billing.HosterConnector{}, err
	}
	s.record("hoster.create", "hoster", created.ID, actor, hosterAudit(created))
	return created.Redacted(), nil
}

// UpdateHoster replaces the settings of a connector; see billing.Ledger.UpdateHoster.
func (s *MemoryStore) UpdateHoster(id string, c billing.HosterConnector, actor Actor) (billing.HosterConnector, error) {
	s.mu.Lock()
	defer s.unlock()
	updated, err := s.ledger.UpdateHoster(id, c)
	if err != nil {
		return billing.HosterConnector{}, err
	}
	s.record("hoster.update", "hoster", id, actor, hosterAudit(updated))
	return updated.Redacted(), nil
}

// DeleteHoster removes a connector. The expenses it has booked stay in the ledger.
func (s *MemoryStore) DeleteHoster(id string, actor Actor) error {
	s.mu.Lock()
	defer s.unlock()
	removed, err := s.ledger.DeleteHoster(id)
	if err != nil {
		return err
	}
	s.record("hoster.delete", "hoster", id, actor, map[string]any{"name": removed.Name})
	return nil
}

// SyncHoster asks a provider now and stores the result. Repeating it books nothing twice. The error
// is only set if the connector does not exist. A nil client selects the one that refuses internal
// addresses.
func (s *MemoryStore) SyncHoster(ctx context.Context, id string, client *http.Client, actor Actor) (billing.HosterSyncReport, error) {
	connector, err := s.ledger.Hoster(id)
	if err != nil {
		return billing.HosterSyncReport{}, err
	}
	result, fetchErr := connector.Fetch(ctx, client)
	s.mu.Lock()
	defer s.unlock()
	report, err := s.ledger.ApplyHosterSync(id, result, fetchErr, s.now(), newUUID)
	if err != nil {
		return billing.HosterSyncReport{}, err
	}
	if len(report.Recorded) > 0 || actor != systemActor {
		s.record("hoster.sync", "hoster", id, actor, map[string]any{"status": report.Connector.LastStatus, "recorded": len(report.Recorded)})
	} else {
		s.touch() // routine checks would push everything else out of the bounded audit log
	}
	report.Connector = report.Connector.Redacted()
	return report, nil
}

// RunHosterSync syncs the enabled connectors at their intervals until ctx ends.
func (s *MemoryStore) RunHosterSync(ctx context.Context, client *http.Client, logger *slog.Logger) {
	ticker := time.NewTicker(hosterSyncCheck)
	defer ticker.Stop()
	for {
		s.syncDueHosters(ctx, client, logger)
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}

func (s *MemoryStore) syncDueHosters(ctx context.Context, client *http.Client, logger *slog.Logger) {
	for _, c := range s.ledger.Hosters() {
		if ctx.Err() != nil {
			return
		}
		if !c.SyncDue(s.now()) {
			continue
		}
		report, err := s.SyncHoster(ctx, c.ID, client, systemActor)
		if err != nil {
			continue // deleted meanwhile
		}
		if report.Connector.LastStatus == billing.HosterStatusError {
			logger.Warn("hoster sync failed", "hoster_id", c.ID, "error", report.Connector.LastError)
		}
	}
}
