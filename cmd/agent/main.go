// Command agent is the thin, stateless Stratum node agent.
//
// This is the phase 1 skeleton: it validates its configuration and registers
// the protocol drivers. The outbound gRPC + mTLS connection to the master
// (spec/node-protocol.md) is not implemented yet.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/NeciMNK/stratum-panel/internal/config"
	"github.com/NeciMNK/stratum-panel/internal/protocol"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "0.1.0-dev"

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, logger); err != nil {
		logger.Error("agent stopped", "error", err)
		stop()
		os.Exit(1)
	}
}

func run(ctx context.Context, logger *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	if len(cfg.MasterEndpoints) == 0 {
		return errors.New("MASTER_ENDPOINTS must list at least one master")
	}
	registry, err := protocol.NewBuiltinRegistry()
	if err != nil {
		return err
	}

	ids := make([]string, 0, 2)
	for _, d := range registry.List() {
		ids = append(ids, d.ID())
	}
	logger.Info("agent started", "version", version, "node", cfg.NodeName,
		"masters", cfg.MasterEndpoints, "protocols", ids)
	logger.Warn("master connection is not implemented yet; the agent is idle")

	<-ctx.Done()
	logger.Info("shutting down")
	return nil
}
