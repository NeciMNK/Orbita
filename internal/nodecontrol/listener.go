package nodecontrol

// This file serves the hub to agents. The handler belongs behind a TLS listener
// built with pki.ServerTLSConfig and must not be mounted on the admin API.

import (
	"crypto/x509"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
)

// Handler returns the HTTP handler of the mTLS node listener.
func (h *Hub) Handler(logger *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("POST "+PathSync, nodeEndpoint(logger, h.Sync))
	mux.Handle("POST "+PathTraffic, nodeEndpoint(logger, h.RecordTraffic))
	return mux
}

// RequireNode lets a request reach next only with the certificate of a node that Sync would accept
// as well. It protects further handlers on the node listener.
func (h *Hub) RequireNode(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cert := nodeCertificate(w, r)
		if cert == nil {
			return
		}
		h.mu.Lock()
		_, err := h.authenticate(cert)
		h.mu.Unlock()
		if err != nil {
			logger.Warn("node request rejected", "path", r.URL.Path, "node", cert.Subject.CommonName, "error", err)
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// nodeCertificate returns the verified client certificate, or writes an error and returns nil.
func nodeCertificate(w http.ResponseWriter, r *http.Request) *x509.Certificate {
	// The TLS listener already enforces a certificate. Check again, so that a
	// wiring mistake locks nodes out instead of trusting anyone.
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
		http.Error(w, "client certificate required", http.StatusUnauthorized)
		return nil
	}
	return r.TLS.VerifiedChains[0][0]
}

// remoteAware is a request that wants to know the address of the agent. The listener ends TLS
// itself, so there is no proxy in between whose address would appear instead.
type remoteAware interface{ setRemoteIP(ip string) }

// nodeEndpoint adapts a hub method to HTTP: it extracts the client certificate,
// decodes the request and encodes the result.
func nodeEndpoint[Req, Resp any](logger *slog.Logger, call func(*x509.Certificate, Req) (Resp, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cert := nodeCertificate(w, r)
		if cert == nil {
			return
		}
		var req Req
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxMessageBytes)).Decode(&req); err != nil {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
		if aware, ok := any(&req).(remoteAware); ok {
			if addr, err := netip.ParseAddrPort(r.RemoteAddr); err == nil {
				aware.setRemoteIP(addr.Addr().Unmap().WithZone("").String())
			}
		}
		resp, err := call(cert, req)
		if err != nil {
			status := http.StatusInternalServerError
			switch {
			case errors.Is(err, ErrInvalid):
				status = http.StatusBadRequest
			case errors.Is(err, ErrIdentityRejected):
				status = http.StatusForbidden
			}
			logger.Warn("node request rejected", "path", r.URL.Path, "node", cert.Subject.CommonName, "error", err)
			http.Error(w, err.Error(), status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			logger.Debug("write node response", "error", err)
		}
	})
}
