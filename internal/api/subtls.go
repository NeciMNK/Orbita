package api

// This file connects issued certificates to the TLS settings of the subscription server.
//
// Data flow: internal/acme reports every success of a certificate with apply_to_sub. The
// paths of its files go into the subscription settings, and SubTLS serves the files to the
// HTTPS listener. Renewals replace the files in place, which SubTLS notices by itself.

import (
	"crypto/tls"
	"errors"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/NeciMNK/orbita/internal/acme"
)

// ApplySubTLS makes the subscription server use an issued certificate. Applying the same
// certificate again, as every renewal does, changes nothing.
func (s *MemoryStore) ApplySubTLS(c acme.Certificate) {
	s.mu.Lock()
	defer s.unlock()
	if s.settings.TLSCertPath == c.CertPath && s.settings.TLSKeyPath == c.KeyPath {
		return
	}
	s.settings.TLSCertPath, s.settings.TLSKeyPath = c.CertPath, c.KeyPath
	// The data version stays, because the content of the subscriptions does not change.
	s.record("sub_settings.tls", "sub_settings", "", Actor{Username: "acme"},
		map[string]any{"certificate_id": c.ID, "domains": c.Domains})
}

// ClearSubTLS removes a certificate from the subscription settings, if they refer to it.
func (s *MemoryStore) ClearSubTLS(c acme.Certificate, actor Actor) {
	s.mu.Lock()
	defer s.unlock()
	if c.CertPath == "" || s.settings.TLSCertPath != c.CertPath {
		return
	}
	s.settings.TLSCertPath, s.settings.TLSKeyPath = "", ""
	s.record("sub_settings.tls", "sub_settings", "", actor, map[string]any{"certificate_id": ""})
}

// SubTLS provides the certificate in the subscription settings to a TLS listener. It is safe
// for concurrent use.
type SubTLS struct {
	store  *MemoryStore
	logger *slog.Logger

	mu       sync.Mutex // guards the fields below
	cached   *tls.Certificate
	certPath string    // of cached
	modTime  time.Time // of certPath when cached was read
	failing  bool      // whether the latest attempt to read the files has failed
}

// NewSubTLS returns a provider for the settings in store. The logger may be nil.
func NewSubTLS(store *MemoryStore, logger *slog.Logger) *SubTLS {
	if logger == nil {
		logger = slog.Default()
	}
	return &SubTLS{store: store, logger: logger}
}

var errNoSubCertificate = errors.New("no usable certificate is assigned to the subscription server")

// GetCertificate implements the callback of tls.Config. It reads the files again when they
// have changed. If that fails, for example because key and chain are being replaced right
// now, it continues with the previous pair.
func (t *SubTLS) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	settings := t.store.SubSettings()
	if settings.TLSCertPath == "" {
		return nil, errNoSubCertificate
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.certPath != settings.TLSCertPath {
		t.cached, t.certPath, t.modTime = nil, settings.TLSCertPath, time.Time{}
	}
	// The chain is written last, so its time tells that the pair is complete.
	info, err := os.Stat(settings.TLSCertPath)
	if err == nil && (t.cached == nil || !info.ModTime().Equal(t.modTime)) {
		var pair tls.Certificate
		if pair, err = tls.LoadX509KeyPair(settings.TLSCertPath, settings.TLSKeyPath); err == nil {
			t.cached, t.modTime = &pair, info.ModTime()
		}
	}
	if err != nil && !t.failing { // once, as anybody can start handshakes
		t.logger.Error("cannot load the certificate of the subscription server", "error", err)
	}
	t.failing = err != nil
	if t.cached == nil {
		return nil, errNoSubCertificate
	}
	return t.cached, nil
}
