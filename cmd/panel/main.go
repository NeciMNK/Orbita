// Command panel is the Orbita master control plane.
//
// It loads the configuration from the environment, creates the initial owner
// admin and the cluster CA, and serves two listeners until it receives SIGINT or
// SIGTERM: the REST API (plain HTTP behind a TLS proxy) and, if MASTER_ENDPOINTS
// is set, the mTLS listener to which node agents connect.
package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/NeciMNK/orbita/internal/api"
	"github.com/NeciMNK/orbita/internal/auth"
	"github.com/NeciMNK/orbita/internal/config"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/pki"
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

	ca, err := pki.LoadOrCreateCA(filepath.Join(cfg.DataDir, "pki"), "Orbita Cluster CA")
	if err != nil {
		return err
	}
	hub, err := nodecontrol.NewHub(nodecontrol.HubOptions{
		CA:              ca,
		Drivers:         registry,
		MasterEndpoints: cfg.MasterEndpoints,
		MasterName:      cfg.NodeName,
		Version:         version,
		Traffic:         store.AddTraffic,
	})
	if err != nil {
		return err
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
			Nodes:           hub,
			PublicURL:       cfg.PublicURL,
			Shutdown:        ctx.Done(),
		}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	// Buffered for both servers, so that neither goroutine blocks after run returns.
	serveErr := make(chan error, 2)
	servers := []*http.Server{server}
	if len(cfg.MasterEndpoints) == 0 {
		// Without endpoints no node could ever join, so do not open the port.
		logger.Warn("MASTER_ENDPOINTS is not set: the node listener is off and nodes cannot join")
	} else {
		nodeServer, nodeListener, err := listenNodes(cfg, ca, hub, logger)
		if err != nil {
			_ = listener.Close()
			return fmt.Errorf("node listener: %w", err)
		}
		servers = append(servers, nodeServer)
		go func() { serveErr <- nodeServer.Serve(nodeListener) }()
		logger.Info("node listener started", "addr", nodeListener.Addr().String(), "endpoints", cfg.MasterEndpoints)
	}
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
	for _, srv := range servers {
		if err := srv.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("shutdown: %w", err)
		}
	}
	for range servers {
		if err := <-serveErr; !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve: %w", err)
		}
	}
	return nil
}

// listenNodes opens the mTLS listener for agents. The server key exists only in
// memory: each start issues a new certificate, which nodes accept because they
// trust the CA and not a particular certificate.
func listenNodes(cfg config.Config, ca *pki.CA, hub *nodecontrol.Hub, logger *slog.Logger) (*http.Server, net.Listener, error) {
	// Certify the names of all masters: this panel cannot tell which of the
	// endpoints is its own.
	hosts := make([]string, 0, len(cfg.MasterEndpoints))
	for _, endpoint := range cfg.MasterEndpoints {
		host, _, err := net.SplitHostPort(endpoint)
		if err != nil {
			return nil, nil, err
		}
		hosts = append(hosts, host)
	}
	key, keyPEM, err := pki.GenerateKey()
	if err != nil {
		return nil, nil, err
	}
	cert, err := ca.SignServer(hosts, &key.PublicKey)
	if err != nil {
		return nil, nil, err
	}
	tlsConfig, err := pki.ServerTLSConfig(ca.CertPEM(), pki.EncodeCertificate(cert), keyPEM)
	if err != nil {
		return nil, nil, err
	}
	listener, err := tls.Listen("tcp", cfg.NodeListenAddr, tlsConfig)
	if err != nil {
		return nil, nil, err
	}
	return &http.Server{
		Handler:           hub.Handler(logger),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		// Longer than the sync interval, so that agents reuse their connection.
		IdleTimeout: 2 * time.Minute,
		// The port is public and scanners cause handshake errors all the time.
		ErrorLog: slog.NewLogLogger(logger.Handler(), slog.LevelDebug),
	}, listener, nil
}
