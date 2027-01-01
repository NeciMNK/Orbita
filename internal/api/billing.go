package api

// This file implements the endpoints for plans, the ledger and webhooks, together with
// the store operations behind them. The rules live in internal/billing and
// internal/webhooks.

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/NeciMNK/orbita/internal/billing"
	"github.com/NeciMNK/orbita/internal/shaper"
	"github.com/NeciMNK/orbita/internal/webhooks"
)

const (
	defaultLedgerLimit = 100
	maxLedgerLimit     = 1000
)

func (s *server) listPlans(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.Store.Plans())
}

func (s *server) createPlan(w http.ResponseWriter, r *http.Request) {
	var req struct {
		billing.Plan
		// A pointer tells a missing value from 0: forgetting it must not create a perpetual plan.
		DurationDays *int `json:"duration_days"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	if req.DurationDays == nil {
		s.writeError(w, http.StatusBadRequest, "duration_days is required; 0 makes a free plan perpetual")
		return
	}
	req.Plan.DurationDays = *req.DurationDays
	created, err := s.Store.CreatePlan(req.Plan, s.actor(r)) // assigns the ID
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, created)
}

func (s *server) deletePlan(w http.ResponseWriter, r *http.Request) {
	s.deleteByID(w, r, s.Store.DeletePlan)
}

// ledgerSummary is the LedgerSummary schema of api/openapi.yaml.
type ledgerSummary struct {
	Entries []billing.LedgerEntry `json:"entries"`
	Totals  []billing.Total       `json:"totals"` // of all entries, not only the listed ones
	// MonthlyServerCosts are the fixed costs of each month. They are not part of Totals, which
	// contain a server only once it was paid.
	MonthlyServerCosts []billing.ServerTotal `json:"monthly_server_costs"`
}

func (s *server) getLedger(w http.ResponseWriter, r *http.Request) {
	limit := defaultLedgerLimit
	if text := r.URL.Query().Get("limit"); text != "" {
		n, err := strconv.Atoi(text)
		if err != nil || n < 1 || n > maxLedgerLimit {
			s.writeError(w, http.StatusBadRequest, fmt.Sprintf("limit must be between 1 and %d", maxLedgerLimit))
			return
		}
		limit = n
	}
	entries, totals := s.Store.LedgerSummary(limit)
	s.writeJSON(w, http.StatusOK, ledgerSummary{entries, totals, s.Store.ServerCosts().MonthlyTotals})
}

func (s *server) createLedgerEntry(w http.ResponseWriter, r *http.Request) {
	// A struct of its own, so that a client cannot choose the ID or the time.
	var req struct {
		Kind        billing.Kind `json:"kind"`
		AmountCents int64        `json:"amount_cents"`
		Currency    string       `json:"currency"`
		UserID      string       `json:"user_id"`
		PlanID      string       `json:"plan_id"`
		Note        string       `json:"note"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	created, err := s.Store.CreateLedgerEntry(billing.LedgerEntry{
		Kind: req.Kind, AmountCents: req.AmountCents, Currency: req.Currency,
		UserID: strings.ToLower(req.UserID), PlanID: strings.ToLower(req.PlanID), Note: req.Note,
	}, s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, created)
}

// webhookInfo is the Webhook schema of api/openapi.yaml.
type webhookInfo struct {
	ID     string           `json:"id"`
	URL    string           `json:"url"`
	Events []webhooks.Event `json:"events"`
	Secret string           `json:"secret,omitempty"` // only in the response to the creation
}

func (s *server) listWebhooks(w http.ResponseWriter, _ *http.Request) {
	endpoints := s.Webhooks.Endpoints() // without secrets
	out := make([]webhookInfo, 0, len(endpoints))
	for _, e := range endpoints {
		out = append(out, webhookInfo(e))
	}
	s.writeJSON(w, http.StatusOK, out)
}

func (s *server) createWebhook(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL    string           `json:"url"`
		Events []webhooks.Event `json:"events"`
		Secret string           `json:"secret"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	created, err := s.Webhooks.Add(webhooks.WebhookEndpoint{URL: req.URL, Events: req.Events, Secret: req.Secret})
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	// The URL may contain a token and is therefore not part of the audit entry.
	s.Store.recordWebhook("webhook.create", created.ID, s.actor(r), map[string]any{"events": created.Events})
	s.writeJSON(w, http.StatusCreated, webhookInfo(created))
}

func (s *server) deleteWebhook(w http.ResponseWriter, r *http.Request) {
	s.deleteByID(w, r, func(id string, actor Actor) error {
		if err := s.Webhooks.Remove(id); err != nil {
			return err
		}
		s.Store.recordWebhook("webhook.delete", id, actor, nil)
		return nil
	})
}

// recordWebhook writes an audit entry for a change of the webhooks.
func (s *MemoryStore) recordWebhook(action, id string, actor Actor, payload map[string]any) {
	s.mu.Lock()
	defer s.unlock()
	s.record(action, "webhook", id, actor, payload)
}

// Plans returns all plans in creation order.
func (s *MemoryStore) Plans() []billing.Plan { return s.ledger.Plans() }

// LedgerSummary returns the newest entries and the totals of all entries.
func (s *MemoryStore) LedgerSummary(limit int) ([]billing.LedgerEntry, []billing.Total) {
	return s.ledger.Summary(limit)
}

// CreatePlan adds a plan with a unique name and an existing speed tier, if any.
func (s *MemoryStore) CreatePlan(p billing.Plan, actor Actor) (billing.Plan, error) {
	p.ID, p.SpeedTierID = newUUID(), strings.ToLower(p.SpeedTierID)
	s.mu.Lock()
	defer s.unlock()
	if p.SpeedTierID != "" &&
		!slices.ContainsFunc(s.speedTiers, func(t shaper.SpeedTier) bool { return t.ID == p.SpeedTierID }) {
		return billing.Plan{}, fmt.Errorf("%w: speed_tier_id does not exist", errInvalidReference)
	}
	if err := s.ledger.AddPlan(p); err != nil {
		return billing.Plan{}, err
	}
	s.record("plan.create", "plan", p.ID, actor, map[string]any{
		"name": p.Name, "price_cents": p.PriceCents, "currency": p.Currency, "is_free_plan": p.IsFreePlan,
		"duration_days": p.DurationDays, "traffic_limit_bytes": p.TrafficLimitBytes, "speed_tier_id": p.SpeedTierID})
	return p, nil
}

// DeletePlan removes a plan. Users who got it keep their term and limits but lose the
// reference, so their next payment must name a plan. Ledger entries stay as they are.
func (s *MemoryStore) DeletePlan(id string, actor Actor) error {
	s.mu.Lock()
	defer s.unlock()
	plan, err := s.ledger.DeletePlan(id)
	if err != nil {
		return err
	}
	for _, u := range s.users {
		if u.PlanID == id {
			u.PlanID = ""
		}
	}
	s.record("plan.delete", "plan", id, actor, map[string]any{"name": plan.Name})
	return nil
}

// CreateLedgerEntry books an entry for an existing user and plan, if any. Income from a
// user is published as payment.succeeded. It does not extend the user: a booking may
// belong to an extension that was made already.
func (s *MemoryStore) CreateLedgerEntry(e billing.LedgerEntry, actor Actor) (billing.LedgerEntry, error) {
	s.mu.Lock()
	defer s.unlock()
	var user *User
	if e.UserID != "" {
		if user = s.find(e.UserID); user == nil {
			return billing.LedgerEntry{}, fmt.Errorf("%w: user_id does not exist", errInvalidReference)
		}
	}
	if e.PlanID != "" {
		if _, ok := s.ledger.Plan(e.PlanID); !ok {
			return billing.LedgerEntry{}, fmt.Errorf("%w: plan_id does not exist", errInvalidReference)
		}
	}
	e.ID, e.CreatedAt = newUUID(), s.now().UTC()
	if err := s.ledger.AddEntry(e); err != nil {
		return billing.LedgerEntry{}, err
	}
	s.record("ledger.create", "ledger_entry", e.ID, actor, map[string]any{
		"kind": e.Kind, "amount_cents": e.AmountCents, "currency": e.Currency, "user_id": e.UserID})
	if user != nil && e.Kind == billing.KindIncome {
		s.publishUser(webhooks.EventPaymentSucceeded, user, map[string]any{
			"entry_id": e.ID, "amount_cents": e.AmountCents, "currency": e.Currency, "plan_id": e.PlanID})
	}
	return e, nil
}
