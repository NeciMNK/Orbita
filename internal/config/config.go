// Package config loads process configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// Defaults bind to loopback: the admin API has no authentication yet, and both
// listeners are meant to sit behind a reverse proxy.
const (
	defaultPanelListenAddr = "127.0.0.1:8080"
	defaultSubListenAddr   = "127.0.0.1:8081"
)

// Config is the configuration shared by the panel and agent binaries.
type Config struct {
	PanelListenAddr string   // PANEL_LISTEN_ADDR
	SubListenAddr   string   // SUB_LISTEN_ADDR
	DatabaseURL     string   // DATABASE_URL; contains credentials, never log it
	MasterEndpoints []string // MASTER_ENDPOINTS, comma-separated host:port list
	NodeName        string   // NODE_NAME, defaults to the OS host name
}

// Load reads the configuration from the process environment.
func Load() (Config, error) {
	return load(os.Getenv, os.Hostname)
}

func load(getenv func(string) string, hostname func() (string, error)) (Config, error) {
	get := func(key, fallback string) string {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return v
		}
		return fallback
	}
	cfg := Config{
		PanelListenAddr: get("PANEL_LISTEN_ADDR", defaultPanelListenAddr),
		SubListenAddr:   get("SUB_LISTEN_ADDR", defaultSubListenAddr),
		DatabaseURL:     get("DATABASE_URL", ""),
		NodeName:        get("NODE_NAME", ""),
	}

	if err := checkAddr(cfg.PanelListenAddr, false); err != nil {
		return Config{}, fmt.Errorf("PANEL_LISTEN_ADDR: %w", err)
	}
	if err := checkAddr(cfg.SubListenAddr, false); err != nil {
		return Config{}, fmt.Errorf("SUB_LISTEN_ADDR: %w", err)
	}
	if cfg.PanelListenAddr == cfg.SubListenAddr {
		return Config{}, errors.New("SUB_LISTEN_ADDR: must differ from PANEL_LISTEN_ADDR")
	}
	if cfg.DatabaseURL != "" {
		// The parse error is dropped on purpose: it quotes the URL and password.
		u, err := url.Parse(cfg.DatabaseURL)
		if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
			return Config{}, errors.New("DATABASE_URL: must be a postgres:// URL")
		}
	}
	for _, endpoint := range strings.Split(getenv("MASTER_ENDPOINTS"), ",") {
		endpoint = strings.TrimSpace(endpoint)
		if endpoint == "" {
			continue
		}
		if err := checkAddr(endpoint, true); err != nil {
			return Config{}, fmt.Errorf("MASTER_ENDPOINTS: %w", err)
		}
		cfg.MasterEndpoints = append(cfg.MasterEndpoints, endpoint)
	}
	if cfg.NodeName == "" {
		name, err := hostname()
		if err != nil {
			return Config{}, fmt.Errorf("NODE_NAME is not set and the host name is unavailable: %w", err)
		}
		cfg.NodeName = name
	}
	return cfg, nil
}

// checkAddr validates host:port. Remote addresses need a host and real port.
func checkAddr(addr string, remote bool) error {
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%q is not a host:port address", addr)
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil {
		return fmt.Errorf("%q has an invalid port", addr)
	}
	if remote && (host == "" || port == 0) {
		return fmt.Errorf("%q needs both a host and a port", addr)
	}
	return nil
}
