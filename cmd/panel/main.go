// Command panel is the Orbita master control plane.
//
// It loads the configuration from the environment, creates the initial owner
// admin, and serves the REST API until it receives SIGINT or SIGTERM.
package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/NeciMNK/orbita/internal/api"
	"github.com/NeciMNK/orbita/internal/auth"
	"github.com/NeciMNK/orbita/internal/config"
	"github.com/NeciMNK/orbita/internal/protocol"
)

const (
	shutdownTimeout  = 20 * time.Second
	defaultAdminUser = "admin"
)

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

// bootstrapOwner creates the first admin from the environment. Without a
// configured password it generates one and logs it once. A fixed default would
// leave forgotten installations open to everyone.
func bootstrapOwner(store *api.MemoryStore, cfg config.Config, logger *slog.Logger) error {
	username, password := cfg.AdminUser, cfg.AdminPass
	if username == "" {
		username = defaultAdminUser
	}
	if password == "" {
		var b [18]byte
		_, _ = rand.Read(b[:]) // never fails since Go 1.24
		password = base64.RawURLEncoding.EncodeToString(b[:])
	}
	if _, err := store.AddAdmin(username, password, auth.RoleOwner, cfg.AdminTOTPSecret); err != nil {
		return err
	}
	if cfg.AdminPass == "" {
		// The only place that ever logs a credential: the operator has no other way
		// to learn it. It is valid until the next restart.
		logger.Warn("ORBITA_ADMIN_PASS is not set, generated an initial admin password",
			"username", username, "password", password)
	}
	logger.Info("initial owner created", "username", username, "totp_enabled", cfg.AdminTOTPSecret != "")
	return nil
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
	store := api.NewMemoryStore()
	// Create the owner before listening, so the panel is never up without one.
	if err := bootstrapOwner(store, cfg, logger); err != nil {
		return fmt.Errorf("create initial admin: %w", err)
	}
	if cfg.InsecureCookies {
		logger.Warn("ORBITA_INSECURE_COOKIES is set: sessions can be stolen on the network, use it for development only")
	}

	listener, err := net.Listen("tcp", cfg.PanelListenAddr)
	if err != nil {
		return err
	}
	if addr, ok := listener.Addr().(*net.TCPAddr); ok && !addr.IP.IsLoopback() {
		logger.Warn("listening for plain HTTP on a non-loopback address, put a TLS reverse proxy in front",
			"addr", addr.String())
	}

	server := &http.Server{
		Handler: api.NewHandler(api.Options{
			Registry:        registry,
			Store:           store,
			Logger:          logger,
			Version:         version,
			TrustedProxies:  cfg.TrustedProxies,
			InsecureCookies: cfg.InsecureCookies,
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
