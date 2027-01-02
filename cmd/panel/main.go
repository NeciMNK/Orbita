// Command panel is the Orbita master control plane.
//
// It loads the configuration from the environment and the state from the data directory,
// creates the initial owner admin and the cluster CA, and serves up to four listeners until
// it receives SIGINT or SIGTERM: the REST API and the user subscriptions (each plain HTTP
// behind a TLS proxy), if MASTER_ENDPOINTS is set, the mTLS listener to which node agents
// connect, and if ORBITA_SUB_TLS_LISTEN_ADDR is set, subscriptions over HTTPS with an issued
// certificate. Subscriptions have their own port, so that it can be published
// through a CDN without exposing the admin API. Optionally, the API listener also serves
// the web UI (see static.go), and a Telegram bot runs in the background.
//
// "panel cluster status" prints the masters of the cluster instead (see cluster.go), and
// "panel cluster join" and "panel cluster heartbeat" connect this server to the cluster of
// another panel (see member.go).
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
	"slices"
	"strconv"
	"syscall"
	"time"

	"github.com/NeciMNK/orbita/internal/acme"
	"github.com/NeciMNK/orbita/internal/api"
	"github.com/NeciMNK/orbita/internal/auth"
	"github.com/NeciMNK/orbita/internal/backup"
	"github.com/NeciMNK/orbita/internal/billing"
	"github.com/NeciMNK/orbita/internal/cluster"
	"github.com/NeciMNK/orbita/internal/config"
	"github.com/NeciMNK/orbita/internal/dns"
	"github.com/NeciMNK/orbita/internal/edgeproxy"
	"github.com/NeciMNK/orbita/internal/netproxy"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/pki"
	"github.com/NeciMNK/orbita/internal/ports"
	"github.com/NeciMNK/orbita/internal/protocol"
	"github.com/NeciMNK/orbita/internal/routingpreset"
	"github.com/NeciMNK/orbita/internal/subserver"
	"github.com/NeciMNK/orbita/internal/sysmetrics"
	"github.com/NeciMNK/orbita/internal/tgbot"
	"github.com/NeciMNK/orbita/internal/updater"
	"github.com/NeciMNK/orbita/internal/webhooks"
	"github.com/NeciMNK/orbita/internal/wlrelay"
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
	if err := dispatch(ctx, os.Args[1:], logger); err != nil {
		logger.Error("panel stopped", "error", err)
		stop()
		os.Exit(1)
	}
}

// dispatch selects the subcommand; without one the panel starts. Unknown arguments are
// an error, so that a typing mistake does not start a second panel.
func dispatch(ctx context.Context, args []string, logger *slog.Logger) error {
	switch {
	case len(args) == 0:
		return run(ctx, logger)
	case slices.Equal(args, []string{"cluster", "status"}):
		return clusterStatus(ctx, os.Stdout)
	case slices.Equal(args, []string{"cluster", "heartbeat"}):
		return clusterHeartbeat(ctx, logger)
	case len(args) == 3 && args[0] == "cluster" && args[1] == "join":
		return clusterJoin(ctx, args[2], os.Stdout)
	}
	return errors.New("usage: panel [cluster status | cluster join <url> | cluster heartbeat]")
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
	// An installed update ends the panel in the same graceful way as a signal.
	ctx, shutdown := context.WithCancel(ctx)
	defer shutdown()
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	// Before everything else, so that the charts of the dashboard cover the whole run of the panel.
	metrics := sysmetrics.New(sysmetrics.Options{})
	go metrics.Run(ctx)

	registry, err := protocol.NewBuiltinRegistry()
	if err != nil {
		return err
	}
	// A broken plugin is reported but does not stop the panel: all other protocols and
	// the admin UI must stay available.
	plugins, err := protocol.ExternalPluginLoader{Dir: cfg.PluginsDir}.Load(ctx, registry)
	if err != nil {
		logger.Error("some protocol plugins were not loaded", "dir", cfg.PluginsDir, "error", err)
	}
	logger.Info("protocol drivers registered", "count", len(registry.List()), "plugins", plugins)

	var profiles routingpreset.Profiles
	if cfg.RegionalProfiles != "" {
		if profiles, err = routingpreset.LoadProfiles(cfg.RegionalProfiles); err != nil {
			return fmt.Errorf("ORBITA_REGIONAL_PROFILES: %w", err)
		}
	}

	if cfg.DatabaseURL != "" {
		logger.Warn("DATABASE_URL is ignored: this version keeps its state in the data directory")
	}
	store := api.NewMemoryStore()
	store.SetEdgeUpstreams(cfg.PanelListenAddr, cfg.SubListenAddr, cfg.PublicURL, cfg.SubPublicURL)
	if err := store.SeedPaths(cfg.PanelPath, cfg.SubPath); err != nil {
		return fmt.Errorf("ORBITA_PANEL_PATH, ORBITA_SUB_PATH: %w", err)
	}
	// The first defer runs last: requests and certificate orders that end during the shutdown
	// are then part of the file. Errors are logged by the store.
	defer func() { _ = store.Flush() }()
	// Create the owner before listening, so the panel is never up without one.
	if err := bootstrapOwner(store, cfg, logger); err != nil {
		return fmt.Errorf("create initial admin: %w", err)
	}
	if cfg.InsecureCookies {
		logger.Warn("ORBITA_INSECURE_COOKIES is set: sessions can be stolen on the network, use it for development only")
	}

	// Opened before anything starts, so that a wrong path is noticed at once.
	var ui http.Handler
	if cfg.StaticDir != "" {
		static, err := newStaticHandler(cfg.StaticDir)
		if err != nil {
			return fmt.Errorf("ORBITA_STATIC_DIR: %w", err)
		}
		defer static.close()
		ui = static
	}

	// Connected before the listeners open, so that no event is missed.
	hooks := webhooks.NewDispatcher(webhooks.Options{Logger: logger})
	defer hooks.Close()

	// Present only on a panel that joined the cluster of another one.
	joined, err := loadMembership(cfg.DataDir)
	if err != nil {
		return err
	}
	var peer *member
	masterID, joinedTo := "", ""
	if joined != nil {
		peer, masterID, joinedTo = newMember(*joined, logger), joined.MasterID, joined.LeaderURL
	}
	store.OnEvent(func(event webhooks.Event, data any) {
		// Both panels have the same users and webhooks, so the receivers would get everything
		// that happens by itself, such as the end of a term, twice.
		if peer == nil || !peer.inContact() {
			hooks.Publish(event, data)
		}
	})

	ca, err := pki.LoadOrCreateCA(filepath.Join(cfg.DataDir, "pki"), "Orbita Cluster CA")
	if err != nil {
		return err
	}
	hub, err := nodecontrol.NewHub(nodecontrol.HubOptions{
		CA:              ca,
		Drivers:         registry,
		MasterEndpoints: cfg.MasterEndpoints,
		MasterName:      cfg.NodeName,
		MasterID:        masterID,
		Version:         version,
		Traffic:         store.AddTraffic,
		Changed:         store.MarkDirty,
	})
	if err != nil {
		return err
	}

	// Carries the panel's own requests to Cloudflare, the certificate authority and Telegram.
	// It follows later changes of the setting, so everything below may keep its client.
	outbound, err := netproxy.NewManager(netproxy.Config{
		Enabled: cfg.OutboundProxy != "", URL: cfg.OutboundProxy, NoProxy: cfg.OutboundNoProxy,
	}, filepath.Join(cfg.DataDir, "proxy.json"))
	if err != nil {
		return fmt.Errorf("outbound proxy: %w", err)
	}
	logger.Info("outbound proxy", "setting", outbound.GetRedacted().String())

	certificates, err := acme.New(ctx, acme.Options{
		DataDir: cfg.DataDir, Client: outbound.Client(0), DNSAPIToken: cfg.ACMECloudflareToken,
		PropagationDelay: acme.DefaultPropagationDelay, Logger: logger, OnSubCertificate: store.ApplySubTLS,
	})
	if err != nil {
		return err
	}
	// Waits until canceled orders have removed their DNS records.
	defer certificates.Close()

	// Before any loop or listener starts, so that nothing can see or change an empty state.
	if err := store.OpenState(api.StateOptions{
		Dir: cfg.DataDir, Nodes: hub, Webhooks: hooks, Certificates: certificates, Proxy: outbound, Logger: logger,
	}); err != nil {
		return err
	}
	logger.Info("state loaded", "dir", cfg.DataDir, "users", len(store.ListUsers()), "nodes", len(hub.Nodes()))
	for _, c := range certificates.List() {
		// Repeats what a crash may have prevented, and follows a data directory that was moved.
		if c.ApplyToSub && c.NotAfter != nil {
			store.ApplySubTLS(c)
		}
	}
	go store.RunPersistence(ctx)
	go store.WatchLifecycle(ctx)

	// The masters come from the state, or from the panel that this one has joined. No background
	// work depends on the leadership so far.
	masters := cluster.NewCoordinator(cluster.Options{Logger: logger})
	if err := store.RestoreMasters(masters, cluster.MasterNode{
		ID: hub.MasterID(), Name: cfg.NodeName, Address: cfg.PublicURL, Priority: cfg.MasterPriority,
	}); err != nil {
		return err
	}
	go masters.Run(ctx, hub.MasterID())
	if peer != nil {
		logger.Info("member of a cluster", "managed_by", joinedTo)
		go peer.run(ctx, func(view []cluster.MasterNode) { masters.Mirror(hub.MasterID(), view) })
	}

	// There is no notification channel yet, so routing events such as ai_outage are only
	// logged. The loop holds no resources and ends with ctx.
	routes := api.NewRoutingService(store, hub, nil, logger).WithCertificates(certificates)
	go routes.Run(ctx)

	// Off unless an owner enables it. Without an xray binary on this server it only reports that.
	bridge := netproxy.NewBridge(netproxy.BridgeOptions{
		Manager: outbound, Source: api.NewEgressBridgeSource(store, hub, routes, registry),
		Binary: cfg.XrayBin, Dir: cfg.DataDir, Logger: logger,
	})

	var edge *edgeproxy.Applier
	if cfg.NginxEnabled {
		if edge, err = edgeproxy.NewApplier(edgeproxy.ApplierOptions{
			Binary: cfg.NginxBin, StreamPath: cfg.NginxStreamConf, HTTPPath: cfg.NginxHTTPConf, Logger: logger,
		}); err != nil {
			return err
		}
	}

	updates, err := newUpdater(cfg, outbound, logger)
	if err != nil {
		return err
	}
	var restart func()
	if supervised() {
		restart = shutdown
	}

	uploader, err := backup.NewUploader(backup.UploaderConfig{
		Command: cfg.BackupCommand, SFTPURL: cfg.BackupSFTPURL, SFTPKeyFile: cfg.BackupSFTPKey, SFTPKnownHosts: cfg.BackupSFTPKnownHosts,
	})
	if err != nil {
		return err
	}
	backups, err := backup.New(backup.Options{
		Dir: filepath.Join(cfg.DataDir, "backups"), Source: store.MarshalState, Check: api.CheckState,
		Keep: cfg.BackupKeep, Uploader: uploader, Logger: logger,
	})
	if err != nil {
		return err
	}
	defer backups.Close() // cancels an upload

	// Assigned only on success, so that the interface stays nil without a token. The API
	// then answers relay IP swaps with 503.
	var relayDNS ports.DNSProvider
	if cfg.CloudflareAPIToken != "" {
		cloudflare, err := wlrelay.NewCloudflare(cfg.CloudflareAPIToken, outbound.Client(0)) // sets its own timeout
		if err != nil {
			return fmt.Errorf("ORBITA_CLOUDFLARE_API_TOKEN: %w", err)
		}
		relayDNS = cloudflare
	}

	// The token for the names of nodes is set in the panel, so there is a client per use.
	nodeDNS := func(apiToken string) (dns.Provider, error) {
		return wlrelay.NewCloudflare(apiToken, outbound.Client(0))
	}

	// Not through the outbound proxy, which would hide from the client which address it reaches.
	hosterClient := billing.NewHosterClient()

	var bot *tgbot.Bot
	if cfg.TGBotToken != "" {
		if cfg.SubPublicURL == "" {
			logger.Warn("ORBITA_SUB_PUBLIC_URL is not set: the Telegram bot cannot show subscription links")
		}
		if bot, err = tgbot.New(tgbot.Options{
			Token: cfg.TGBotToken, AdminIDs: cfg.TGAdminIDs, Proxy: cfg.TGProxy, Logger: logger,
			Backend:   api.NewTelegramBackend(store, cfg.SubPublicURL).WithRouting(routes),
			Transport: outbound.BridgedTransport(),
		}); err != nil {
			return fmt.Errorf("ORBITA_TG_BOT_TOKEN: %w", err)
		}
		store.OnTelegramSettings(func(t api.TelegramSettings) {
			if err := bot.SetLanguages(t.EnabledLanguages, t.DefaultLanguage); err != nil { // validated by the store
				logger.Error("set the languages of the Telegram bot", "error", err)
			}
		})
	}

	listener, err := listenPlain(cfg.PanelListenAddr, logger)
	if err != nil {
		return err
	}
	subListener, err := listenPlain(cfg.SubListenAddr, logger)
	if err != nil {
		_ = listener.Close()
		return fmt.Errorf("subscription listener: %w", err)
	}

	server := &http.Server{
		Handler: store.BasePathHandler(withUI(ui, api.NewHandler(api.Options{
			Registry:        registry,
			Store:           store,
			DNS:             relayDNS,
			NodeDNS:         nodeDNS,
			Logger:          logger,
			Version:         version,
			TrustedProxies:  cfg.TrustedProxies,
			InsecureCookies: cfg.InsecureCookies,
			Nodes:           hub,
			Routing:         routes,
			Cluster:         masters,
			JoinedTo:        joinedTo,
			CA:              ca,
			MasterEndpoints: cfg.MasterEndpoints,
			Profiles:        profiles,
			PublicURL:       cfg.PublicURL,
			Shutdown:        ctx.Done(),
			Webhooks:        hooks,
			Certificates:    certificates,
			Proxy:           outbound,
			Bridge:          bridge,
			Backups:         backups,
			Updates:         updates,
			Metrics:         metrics,
			Restart:         restart,
			SubPublicURL:    cfg.SubPublicURL,
			HosterClient:    hosterClient,
		}))),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	subscriptions := api.NewSubscriptionSource(store, hub, profiles)
	subServer := &http.Server{
		Handler: subserver.NewHandler(subserver.Options{
			Source:         subscriptions,
			BasePath:       subscriptions.BasePath,
			Registry:       registry,
			Logger:         logger,
			TrustedProxies: cfg.TrustedProxies,
			PublicURL:      cfg.SubPublicURL,
		}),
		// Tighter than for the API: this port is public and only answers small GETs.
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	// Buffered for all servers, so that no goroutine blocks after run returns.
	serveErr := make(chan error, 4)
	servers := []*http.Server{server, subServer}
	if len(cfg.MasterEndpoints) == 0 {
		// Without endpoints no node could ever join, so do not open the port.
		logger.Warn("MASTER_ENDPOINTS is not set: the node listener is off and nodes cannot join")
	} else {
		nodeServer, nodeListener, err := listenNodes(cfg, ca, api.NewAgentHandler(store, hub, logger), logger)
		if err != nil {
			_ = listener.Close()
			_ = subListener.Close()
			return fmt.Errorf("node listener: %w", err)
		}
		servers = append(servers, nodeServer)
		go func() { serveErr <- nodeServer.Serve(nodeListener) }()
		logger.Info("node listener started", "addr", nodeListener.Addr().String(), "endpoints", cfg.MasterEndpoints)
	}
	if cfg.SubTLSListenAddr != "" {
		tlsListener, err := net.Listen("tcp", cfg.SubTLSListenAddr)
		if err != nil {
			_ = listener.Close()
			_ = subListener.Close()
			return fmt.Errorf("subscription TLS listener: %w", err)
		}
		subTLS := newSubTLSServer(subServer, store, logger)
		servers = append(servers, subTLS)
		go func() { serveErr <- subTLS.ServeTLS(tlsListener, "", "") }()
		logger.Info("subscription TLS listener started", "addr", tlsListener.Addr().String(),
			"certificate_assigned", store.SubSettings().TLSCertPath != "")
	}
	bridgeDone := make(chan struct{})
	go func() {
		defer close(bridgeDone)
		bridge.Run(ctx)
	}()
	// Waits for the end of the xray process, which would otherwise outlive the panel.
	defer func() {
		shutdown()
		<-bridgeDone
	}()
	if bot != nil {
		go bot.Run(ctx) // holds no resources and ends with ctx
		// Without this, the reminders that users choose in the menu would never be sent.
		go bot.RunReminders(ctx)
		go store.RunPendingNotices(ctx, bot, logger)
		logger.Info("Telegram bot started", "admins", len(cfg.TGAdminIDs), "proxy", cfg.TGProxy != nil)
	}
	// Started only now, so that a panel which fails to start orders no certificates.
	go certificates.Run(ctx)
	if edge != nil {
		go runEdgeProxy(ctx, edge, func() (edgeproxy.Files, error) {
			return store.PanelEdgeFiles(cfg.NginxHTTPSPort, certificates.List())
		}, edgeInterval, logger)
	}
	go store.RunHosterSync(ctx, hosterClient, logger)
	go backups.Run(ctx)
	go updates.Run(ctx) // only looks for releases; installing one takes an owner
	go func() { serveErr <- subServer.Serve(subListener) }()
	go func() { serveErr <- server.Serve(listener) }()
	logger.Info("panel started", "version", version, "addr", listener.Addr().String(),
		"subscription_addr", subListener.Addr().String())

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

// newUpdater returns the manager for updates from GitHub, which are fetched through the outbound
// proxy of the panel.
func newUpdater(cfg config.Config, outbound *netproxy.Manager, logger *slog.Logger) (*updater.Manager, error) {
	binary, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("find the panel binary: %w", err)
	}
	return updater.New(updater.Options{
		CurrentVersion: version, BinaryPath: binary, StaticDir: cfg.StaticDir, DataDir: cfg.DataDir,
		HTTPClient: outbound.Client(0), Logger: logger, // the updater sets its own timeouts
	})
}

// supervised reports whether systemd started this very process and so starts it again after an
// update (Restart=always in deploy/panel/orbita-panel.service). The variable is inherited by child
// processes, hence the comparison: a panel started from a shell would otherwise just stop.
func supervised() bool {
	return os.Getenv("SYSTEMD_EXEC_PID") == strconv.Itoa(os.Getpid())
}

// newSubTLSServer returns the HTTPS variant of the subscription server with the same handler
// and limits. The certificate is chosen for each connection, so one that is issued later
// needs no restart; until then handshakes fail.
func newSubTLSServer(plain *http.Server, store *api.MemoryStore, logger *slog.Logger) *http.Server {
	return &http.Server{
		Handler:           plain.Handler,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: api.NewSubTLS(store, logger).GetCertificate},
		ReadHeaderTimeout: plain.ReadHeaderTimeout,
		ReadTimeout:       plain.ReadTimeout,
		WriteTimeout:      plain.WriteTimeout,
		IdleTimeout:       plain.IdleTimeout,
		MaxHeaderBytes:    plain.MaxHeaderBytes,
		// The port is public and scanners cause handshake errors all the time.
		ErrorLog: slog.NewLogLogger(logger.Handler(), slog.LevelDebug),
	}
}

// listenPlain opens a plain HTTP listener and warns if it is reachable from outside.
func listenPlain(addr string, logger *slog.Logger) (net.Listener, error) {
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	if tcp, ok := listener.Addr().(*net.TCPAddr); ok && !tcp.IP.IsLoopback() {
		logger.Warn("listening for plain HTTP on a non-loopback address, put a TLS reverse proxy in front",
			"addr", tcp.String())
	}
	return listener, nil
}

// listenNodes opens the mTLS listener for agents. The server key exists only in
// memory: each start issues a new certificate, which nodes accept because they
// trust the CA and not a particular certificate.
func listenNodes(cfg config.Config, ca *pki.CA, handler http.Handler, logger *slog.Logger) (*http.Server, net.Listener, error) {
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
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		// Longer than the sync interval, so that agents reuse their connection.
		IdleTimeout: 2 * time.Minute,
		// The port is public and scanners cause handshake errors all the time.
		ErrorLog: slog.NewLogLogger(logger.Handler(), slog.LevelDebug),
	}, listener, nil
}
