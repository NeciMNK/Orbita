package api

// This file implements the endpoints for TLS certificates. Issuing and storing them is the job
// of internal/acme, whose Certificate type contains neither private keys nor API tokens.

import (
	"net/http"

	"github.com/NeciMNK/orbita/internal/acme"
)

func (s *server) listCertificates(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.Certificates.List())
}

// createCertificate answers 202, because an order takes longer than the write timeout of the
// server. Clients follow the status in the list.
func (s *server) createCertificate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Domains            []string `json:"domains"`
		DNSZoneID          string   `json:"dns_zone_id"`
		CloudflareAPIToken string   `json:"cloudflare_api_token"`
		Email              string   `json:"email"`
		Staging            bool     `json:"staging"`
		AutoRenew          *bool    `json:"auto_renew"` // nil means true
		ApplyToSub         bool     `json:"apply_to_sub"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	created, err := s.Certificates.Create(acme.Request{
		Domains: req.Domains, DNSZoneID: req.DNSZoneID, DNSAPIToken: req.CloudflareAPIToken,
		Email: req.Email, Staging: req.Staging, AutoRenew: req.AutoRenew == nil || *req.AutoRenew,
		ApplyToSub: req.ApplyToSub,
	})
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.Store.recordCertificate("certificate.create", created.ID, s.actor(r), map[string]any{
		"domains": created.Domains, "staging": created.Staging, "auto_renew": created.AutoRenew,
		"apply_to_sub": created.ApplyToSub,
	})
	s.writeJSON(w, http.StatusAccepted, created)
}

// renewCertificate also answers 202, see createCertificate. IDs need no format check: the
// manager only compares them with those it has. The body is optional.
func (s *server) renewCertificate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ApplyToSub *bool `json:"apply_to_sub"` // nil means unchanged
	}
	if r.ContentLength != 0 && !s.readJSON(w, r, &req) {
		return
	}
	renewing, err := s.Certificates.RenewFor(r.PathValue("id"), req.ApplyToSub)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.Store.recordCertificate("certificate.renew", renewing.ID, s.actor(r),
		map[string]any{"domains": renewing.Domains, "apply_to_sub": renewing.ApplyToSub})
	// Assigning waits for the success of the order, but taking away needs no new certificate.
	if req.ApplyToSub != nil && !*req.ApplyToSub {
		s.Store.ClearSubTLS(renewing, s.actor(r))
	}
	s.writeJSON(w, http.StatusAccepted, renewing)
}

// deleteCertificate is reserved for owners by the route table in NewHandler, because the private
// key cannot be recovered.
func (s *server) deleteCertificate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var deleted acme.Certificate // stays empty for an unknown ID, which Delete refuses
	for _, c := range s.Certificates.List() {
		if c.ID == id {
			deleted = c
		}
	}
	if err := s.Certificates.Delete(id); err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.Store.ClearSubTLS(deleted, s.actor(r)) // the files are gone
	s.Store.recordCertificate("certificate.delete", id, s.actor(r), nil)
	s.writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// recordCertificate writes an audit entry for a change of the certificates.
func (s *MemoryStore) recordCertificate(action, id string, actor Actor, payload map[string]any) {
	s.mu.Lock()
	defer s.unlock()
	s.record(action, "certificate", id, actor, payload)
}
