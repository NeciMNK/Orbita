package api

// This file implements the endpoints for the recurring costs of servers and domains. The rules for discounts,
// dates and bookings live in internal/billing.

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/NeciMNK/orbita/internal/billing"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
)

// serverCostList is the ServerCostList schema of api/openapi.yaml.
type serverCostList struct {
	Servers       []billing.ServerCost  `json:"servers"`
	MonthlyTotals []billing.ServerTotal `json:"monthly_totals"` // one per currency
}

// serverCostRequest is the ServerCostRequest schema of api/openapi.yaml. Missing fields keep
// their value in an update, so that a client which does not know a field cannot erase it.
type serverCostRequest struct {
	Kind             *string                 `json:"kind"`
	Name             *string                 `json:"name"`
	NodeID           *string                 `json:"node_id"`
	MonthlyCostCents *int64                  `json:"monthly_cost_cents"`
	Currency         *string                 `json:"currency"`
	BillingDay       *int                    `json:"billing_day"`
	NextPaymentDate  *string                 `json:"next_payment_date"`
	PaidThrough      *string                 `json:"paid_through"`
	TermDiscounts    *[]billing.TermDiscount `json:"term_discounts"`
}

func (r serverCostRequest) apply(c *billing.ServerCost) {
	assign(&c.Kind, r.Kind)
	assign(&c.Name, r.Name)
	assign(&c.NodeID, r.NodeID)
	assign(&c.MonthlyCostCents, r.MonthlyCostCents)
	assign(&c.Currency, r.Currency)
	assign(&c.BillingDay, r.BillingDay)
	assign(&c.NextPaymentDate, r.NextPaymentDate)
	assign(&c.PaidThrough, r.PaidThrough)
	assign(&c.TermDiscounts, r.TermDiscounts)
}

func assign[T any](field, value *T) {
	if value != nil {
		*field = *value
	}
}

// readServerCost decodes a request and checks the node. It writes an error and returns false for
// invalid input.
func (s *server) readServerCost(w http.ResponseWriter, r *http.Request) (serverCostRequest, bool) {
	var req serverCostRequest
	if !s.readJSON(w, r, &req) {
		return req, false
	}
	if req.NodeID != nil && *req.NodeID != "" {
		*req.NodeID = strings.ToLower(*req.NodeID)
		known := s.Nodes != nil &&
			slices.ContainsFunc(s.Nodes.Nodes(), func(n nodecontrol.Node) bool { return n.ID == *req.NodeID })
		if !known {
			s.writeError(w, http.StatusBadRequest, "node_id does not exist")
			return req, false
		}
	}
	return req, true
}

func (s *server) listServerCosts(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.Store.ServerCosts())
}

func (s *server) createServerCost(w http.ResponseWriter, r *http.Request) {
	req, ok := s.readServerCost(w, r)
	if !ok {
		return
	}
	var cost billing.ServerCost
	req.apply(&cost)
	created, err := s.Store.CreateServerCost(cost, s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, created)
}

func (s *server) updateServerCost(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	req, ok := s.readServerCost(w, r)
	if !ok {
		return
	}
	updated, err := s.Store.UpdateServerCost(id, req.apply, s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, updated)
}

func (s *server) deleteServerCost(w http.ResponseWriter, r *http.Request) {
	s.deleteByID(w, r, s.Store.DeleteServerCost)
}

func (s *server) payServerCost(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Months          int    `json:"months"`
		PaymentDate     string `json:"payment_date"`
		PaidAmountCents *int64 `json:"paid_amount_cents"`
		Note            string `json:"note"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	cost, entry, err := s.Store.PayServerCost(id, billing.ServerPayment{
		Months: req.Months, Date: req.PaymentDate, PaidAmountCents: req.PaidAmountCents, Note: req.Note,
	}, s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, map[string]any{"server": cost, "entry": entry})
}

// ServerCosts returns all server costs in creation order and their monthly sums.
func (s *MemoryStore) ServerCosts() serverCostList {
	s.mu.RLock() // both parts must come from the same moment
	defer s.mu.RUnlock()
	return serverCostList{Servers: s.ledger.Servers(), MonthlyTotals: s.ledger.ServerTotals()}
}

// CreateServerCost adds a server cost.
func (s *MemoryStore) CreateServerCost(c billing.ServerCost, actor Actor) (billing.ServerCost, error) {
	c.ID = newUUID()
	s.mu.Lock()
	defer s.unlock()
	created, err := s.ledger.AddServer(c, s.now())
	if err != nil {
		return billing.ServerCost{}, err
	}
	s.record("server_cost.create", "server_cost", created.ID, actor, serverCostAudit(created))
	return created, nil
}

// UpdateServerCost changes a server cost; see billing.Ledger.UpdateServer.
func (s *MemoryStore) UpdateServerCost(id string, change func(*billing.ServerCost), actor Actor) (billing.ServerCost, error) {
	s.mu.Lock()
	defer s.unlock()
	updated, err := s.ledger.UpdateServer(id, s.now(), change)
	if err != nil {
		return billing.ServerCost{}, err
	}
	s.record("server_cost.update", "server_cost", id, actor, serverCostAudit(updated))
	return updated, nil
}

// DeleteServerCost removes a server cost. Its payments stay in the ledger.
func (s *MemoryStore) DeleteServerCost(id string, actor Actor) error {
	s.mu.Lock()
	defer s.unlock()
	removed, err := s.ledger.DeleteServer(id)
	if err != nil {
		return err
	}
	s.record("server_cost.delete", "server_cost", id, actor, map[string]any{"name": removed.Name})
	return nil
}

// PayServerCost books a payment as an expense and moves the schedule of the server.
func (s *MemoryStore) PayServerCost(id string, p billing.ServerPayment, actor Actor) (billing.ServerCost, billing.LedgerEntry, error) {
	p.EntryID = newUUID()
	s.mu.Lock()
	defer s.unlock()
	cost, entry, err := s.ledger.PayServer(id, p, s.now())
	if err != nil {
		return billing.ServerCost{}, billing.LedgerEntry{}, fmt.Errorf("pay server: %w", err)
	}
	s.record("server_cost.pay", "server_cost", id, actor, map[string]any{
		"entry_id": entry.ID, "months": p.Months, "amount_cents": entry.AmountCents, "currency": entry.Currency, "paid_through": cost.PaidThrough})
	return cost, entry, nil
}

func serverCostAudit(c billing.ServerCost) map[string]any {
	return map[string]any{
		"kind": c.Kind, "name": c.Name, "node_id": c.NodeID, "monthly_cost_cents": c.MonthlyCostCents, "currency": c.Currency,
		"billing_day": c.BillingDay, "next_payment_date": c.NextPaymentDate, "paid_through": c.PaidThrough,
	}
}
