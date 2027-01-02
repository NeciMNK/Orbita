package main

// This file runs the synchronization of the decoy site next to the agent. It uses the identity of
// the node but a connection of its own, so that a large download cannot delay a heartbeat.

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/NeciMNK/orbita/internal/config"
	"github.com/NeciMNK/orbita/internal/edgeproxy"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/pki"
)

// decoyTimeout is enough for the largest archive on a slow connection.
const decoyTimeout = 5 * time.Minute

// startDecoy keeps the decoy site equal to the archive on the panel until ctx ends. The returned
// function waits for the end, so that the process does not exit in the middle of a swap.
func startDecoy(ctx context.Context, logger *slog.Logger, cfg config.Config, id nodecontrol.Identity) (wait func(), err error) {
	tlsConfig, err := pki.ClientTLSConfig([]byte(id.CAPEM), []byte(id.CertificatePEM), []byte(id.PrivateKeyPEM))
	if err != nil {
		return nil, err
	}
	endpoints := cfg.MasterEndpoints
	if len(endpoints) == 0 {
		endpoints = id.MasterEndpoints
	}
	// Like the client of the agent: no proxy from the environment, and masters never redirect.
	client := &http.Client{
		Timeout:       decoyTimeout,
		Transport:     &http.Transport{TLSClientConfig: tlsConfig, IdleConnTimeout: 90 * time.Second},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	decoy, err := edgeproxy.NewDecoySync(edgeproxy.DecoyOptions{Client: client, Endpoints: endpoints, Logger: logger})
	if err != nil {
		return nil, err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer client.CloseIdleConnections()
		decoy.Run(ctx)
	}()
	return func() { <-done }, nil
}
