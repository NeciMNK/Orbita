// Command agent is the thin Orbita node agent.
//
// "agent join --master URL" exchanges the one-time token in ORBITA_JOIN_TOKEN for
// an mTLS certificate and stores it in ORBITA_DATA_DIR. Without arguments the
// agent connects outbound to the masters, runs Xray with the config they send,
// and reports health and traffic (spec/node-protocol.md). With ORBITA_NGINX_ENABLED it also
// manages Nginx as the public front end of the node (see internal/edgeproxy) and keeps the decoy
// site up to date (decoy.go). Where it is allowed to, it enforces the speed limits of users
// (limits.go).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/NeciMNK/orbita/internal/config"
	"github.com/NeciMNK/orbita/internal/edgeproxy"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/protocol"
	"github.com/NeciMNK/orbita/internal/shaper"
	"github.com/NeciMNK/orbita/internal/xrayproc"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "0.1.0-dev"

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := dispatch(ctx, logger, os.Args[1:]); err != nil {
		logger.Error("agent stopped", "error", err)
		stop()
		os.Exit(1)
	}
}

func dispatch(ctx context.Context, logger *slog.Logger, args []string) error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	switch {
	case len(args) == 0:
		return run(ctx, logger, cfg)
	case args[0] == "join":
		return join(ctx, logger, cfg, args[1:])
	default:
		return fmt.Errorf("unknown command %q, expected none or join", args[0])
	}
}

func join(ctx context.Context, logger *slog.Logger, cfg config.Config, args []string) error {
	flags := flag.NewFlagSet("join", flag.ContinueOnError)
	master := flags.String("master", "", "public URL of the panel, https://...")
	if err := flags.Parse(args); err != nil {
		return err
	}
	// Not a flag, because command lines are visible to all users of the machine.
	token := os.Getenv("ORBITA_JOIN_TOKEN")
	if *master == "" || token == "" {
		return errors.New("join needs --master and the environment variable ORBITA_JOIN_TOKEN")
	}
	identity, err := nodecontrol.Join(ctx, nil, *master, token, version)
	if err != nil {
		return err
	}
	if err := nodecontrol.SaveIdentity(cfg.DataDir, identity); err != nil {
		return fmt.Errorf("save identity: %w", err)
	}
	logger.Info("node joined", "node_id", identity.NodeID, "name", identity.NodeName, "masters", identity.MasterEndpoints)
	return nil
}

func run(ctx context.Context, logger *slog.Logger, cfg config.Config) error {
	identity, err := nodecontrol.LoadIdentity(cfg.DataDir)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("this node has not joined a cluster yet, run \"agent join\" first (data directory %s)", cfg.DataDir)
	}
	if err != nil {
		return fmt.Errorf("load identity: %w", err)
	}
	// The master renders all configs, so for now the agent only reports which drivers
	// this build knows; it does not start sidecar processes yet.
	registry, err := protocol.NewBuiltinRegistry()
	if err != nil {
		return err
	}
	logger.Info("protocol drivers registered", "count", len(registry.List()))
	manager, err := xrayproc.New(xrayproc.Options{
		Binary:     cfg.XrayBin,
		ConfigPath: filepath.Join(cfg.DataDir, "xray.json"),
		Logger:     logger,
	})
	if err != nil {
		return err
	}
	stats := nodecontrol.XrayStats{Binary: cfg.XrayBin}
	limits := &shaper.UserLimits{}
	options := nodecontrol.AgentOptions{
		Identity:  identity,
		Endpoints: cfg.MasterEndpoints,
		DataDir:   cfg.DataDir,
		Applier:   manager,
		Traffic:   stats,
		Limits:    limits,
		Version:   version,
		Logger:    logger,
	}
	// Assigned only if allowed, so that the interface stays nil otherwise. The agent then tells
	// the masters that this node cannot run behind Nginx.
	if cfg.NginxEnabled {
		options.EdgeProxy, err = edgeproxy.NewApplier(edgeproxy.ApplierOptions{
			Binary: cfg.NginxBin, StreamPath: cfg.NginxStreamConf, HTTPPath: cfg.NginxHTTPConf, Logger: logger,
		})
		if err != nil {
			return err
		}
		options.EdgeProxyPort = cfg.NginxHTTPSPort
	}
	agent, err := nodecontrol.NewAgent(options)
	if err != nil {
		return err
	}
	// Without Nginx, nobody would serve the decoy site, and the service may not write its directory.
	if cfg.NginxEnabled {
		stopDecoy, err := startDecoy(ctx, logger, cfg, identity)
		if err != nil {
			return err
		}
		defer stopDecoy()
	}
	logger.Info("agent started", "version", version, "node_id", identity.NodeID, "name", identity.NodeName)
	stopLimits := startLimits(ctx, logger, cfg, limits, stats.Online)
	defer stopLimits() // after Xray has stopped, so that nobody is served without a limit
	agent.Run(ctx)

	// Xray is a child process. Left behind, it would keep the ports and block the
	// Xray of the next agent.
	logger.Info("shutting down")
	if err := manager.Stop(); err != nil {
		return fmt.Errorf("stop xray: %w", err)
	}
	return nil
}
