package pki

// This file builds the TLS configurations for the master-node connection. Both
// sides trust only the cluster CA and never the system roots, so a certificate
// from a public CA cannot be used to intercept the control channel.

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
)

// ServerTLSConfig returns the configuration of a master's node listener. A
// client without a certificate from the cluster CA fails the handshake, before
// any application code sees its data.
func ServerTLSConfig(caPEM, certPEM, keyPEM []byte) (*tls.Config, error) {
	pool, cert, err := loadPair(caPEM, certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("server TLS config: %w", err)
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{cert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    pool,
	}, nil
}

// ClientTLSConfig returns the configuration of a node. ServerName is left empty:
// http.Transport and tls.Dial set it to the dialled host, so each master must
// have a certificate for the endpoint under which it was contacted.
func ClientTLSConfig(caPEM, certPEM, keyPEM []byte) (*tls.Config, error) {
	pool, cert, err := loadPair(caPEM, certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("client TLS config: %w", err)
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{cert},
		RootCAs:      pool,
	}, nil
}

func loadPair(caPEM, certPEM, keyPEM []byte) (*x509.CertPool, tls.Certificate, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		// An empty pool would reject every peer with a misleading error.
		return nil, tls.Certificate{}, errors.New("no valid CA certificate")
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, tls.Certificate{}, err
	}
	return pool, cert, nil
}
