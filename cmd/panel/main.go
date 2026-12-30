// Command panel is the Stratum master control plane.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/NeciMNK/stratum-panel/internal/api"
	"github.com/NeciMNK/stratum-panel/internal/config"
	"github.com/NeciMNK/stratum-panel/internal/protocol"
)

const shutdownTimeout = 20 * time.Second

// version is set at build time with -ldflags "-X main.version=...".
var version = "0.1.0-dev"

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, logger); err != nil {
		logger.Error("panel stopped", "error", err)
		stop()
		os.Exit(1)
	}
}

func run(ctx context.Context, logger *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	registry, err := protocol.NewBuiltinRegistry()
	if err != nil {
		return err
	}

	logger.Warn("using the in-memory store: all data is lost on restart",
		"database_url_ignored", cfg.DatabaseURL != "")

	listener, err := net.Listen("tcp", cfg.PanelListenAddr)
	if err != nil {
		return err
	}
	if addr, ok := listener.Addr().(*net.TCPAddr); ok && !addr.IP.IsLoopback() {
		logger.Warn("the API has no authentication yet and listens on a non-loopback address",
			"addr", addr.String())
	}

	server := &http.Server{
		Handler: api.NewHandler(api.Options{
			Registry: registry,
			Store:    api.NewMemoryStore(),
			Logger:   logger,
			Version:  version,
		}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(listener) }()
	logger.Info("panel started", "version", version, "addr", listener.Addr().String())

	select {
	case err := <-serveErr:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}

	logger.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	if err := <-serveErr; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}
	return nil
}
