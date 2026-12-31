package main

// This file keeps the Nginx on the machine of the panel up to date, so that the panel and the
// subscriptions are published on port 443 without a reverse proxy configured by hand. Nodes are
// managed by their agents instead; see internal/api/edgeproxy.go for who is responsible when
// both run on one machine.

import (
	"context"
	"log/slog"
	"time"

	"github.com/NeciMNK/orbita/internal/edgeproxy"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
)

// edgeInterval is the time between two checks. It equals the pace at which nodes follow changes.
const edgeInterval = nodecontrol.SyncInterval

// edgeApplier is the part of edgeproxy.Applier that runEdgeProxy needs.
type edgeApplier interface {
	Apply(ctx context.Context, files edgeproxy.Files, switchover func() error) error
}

// runEdgeProxy applies the rendered files whenever they change, until ctx ends. Rendering is
// cheap and applying the same files again does nothing, so it compares nothing itself. Failures
// are repeated, because their reason may lie outside of the files, such as a missing certificate.
func runEdgeProxy(
	ctx context.Context, applier edgeApplier, render func() (edgeproxy.Files, error), interval time.Duration, logger *slog.Logger,
) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	previous := ""
	for {
		files, err := render()
		if err == nil {
			err = applier.Apply(ctx, files, nil)
		}
		message := ""
		if err != nil && ctx.Err() == nil {
			message = err.Error()
		}
		if message != "" && message != previous { // once, and not again with every attempt
			logger.Error("the nginx configuration of this machine cannot be applied", "error", message)
		}
		previous = message
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}
