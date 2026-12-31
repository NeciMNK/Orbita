// Package config loads process configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// Defaults bind to loopback: both listeners speak plain HTTP and are meant to
// sit behind a reverse proxy that terminates TLS.
const (
	defaultPanelListenAddr = "127.0.0.1:8080"
	defaultSubListenAddr   = "127.0.0.1:8081"
	// The node listener is the exception: it speaks mTLS itself, and nodes must
	// reach it from outside without a proxy that would terminate their TLS.
	defaultNodeListenAddr = ":8443"

	defaultDataDir = "data"
	defaultXrayBin = "xray"

	defaultPluginsDir = "plugins.d"

	defaultMasterPriority = "100" // leaves room on both sides
	maxMasterPriority     = 10_000
)

// Config is the configuration shared by the panel and agent binaries.
type Config struct {
	PanelListenAddr string // PANEL_LISTEN_ADDR
	SubListenAddr   string // SUB_LISTEN_ADDR
	DatabaseURL     string // DATABASE_URL; contains credentials, never log it
	// MasterEndpoints (MASTER_ENDPOINTS) is a comma-separated host:port list of the
	// node listeners of all masters, in failover order. The panel hands it to
	// joining nodes; on an agent it overrides the list received that way.
	MasterEndpoints []string
	NodeName        string // NODE_NAME, defaults to the OS host name
	// DataDir (ORBITA_DATA_DIR) holds private keys: the cluster CA of a panel, the
	// identity of an agent.
	DataDir string

	// XrayBin (XRAY_BIN) is the xray executable, used by the agent only.
	XrayBin string

	// The fields below are used by the panel only. AdminPass and AdminTOTPSecret
	// are credentials, never log them.

	NodeListenAddr string // NODE_LISTEN_ADDR, mTLS listener for agents
	// PublicURL (ORBITA_PUBLIC_URL) is the panel URL written into install commands.
	// If empty, the address the admin uses is taken.
	PublicURL string
	// SubPublicURL (ORBITA_SUB_PUBLIC_URL) is the external base URL of the
	// subscription server. If empty, the Host header of each request is used.
	SubPublicURL string
	// RegionalProfiles (ORBITA_REGIONAL_PROFILES) is the path of a JSON file with
	// regional direct-routing domain lists. If empty, there are none.
	RegionalProfiles string
	// PluginsDir (ORBITA_PLUGINS_DIR) holds the manifests of external protocol plugins.
	PluginsDir string
	// MasterPriority (ORBITA_MASTER_PRIORITY) ranks this master in the leader election; the
	// lowest number is preferred.
	MasterPriority int
	// CloudflareAPIToken (ORBITA_CLOUDFLARE_API_TOKEN) enables relay IP swaps through
	// Cloudflare DNS. It is a credential, never log it.
	CloudflareAPIToken string

	AdminUser      string // ORBITA_ADMIN_USER, name of the initial owner
	AdminPass       string // ORBITA_ADMIN_PASS; empty means generate one
	AdminTOTPSecret string // ORBITA_ADMIN_TOTP_SECRET, Base32; empty disables 2FA
	// TrustedProxies (ORBITA_TRUSTED_PROXIES, comma-separated IPs or CIDRs) are
	// the peers whose X-Forwarded-For header is believed.
	TrustedProxies []netip.Prefix
	// InsecureCookies (ORBITA_INSECURE_COOKIES) allows login over plain HTTP. For
	// development only.
	InsecureCookies bool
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
		DataDir:         get("ORBITA_DATA_DIR", defaultDataDir),
		XrayBin:         get("XRAY_BIN", defaultXrayBin),
		NodeListenAddr:  get("NODE_LISTEN_ADDR", defaultNodeListenAddr),
		PublicURL:       strings.TrimRight(get("ORBITA_PUBLIC_URL", ""), "/"),
		SubPublicURL:    strings.TrimRight(get("ORBITA_SUB_PUBLIC_URL", ""), "/"),
		RegionalProfiles: get("ORBITA_REGIONAL_PROFILES", ""),
		AdminUser:       get("ORBITA_ADMIN_USER", ""),
		AdminPass:       getenv("ORBITA_ADMIN_PASS"), // spaces may be part of a password
		AdminTOTPSecret: get("ORBITA_ADMIN_TOTP_SECRET", ""),

		PluginsDir:         get("ORBITA_PLUGINS_DIR", defaultPluginsDir),
		CloudflareAPIToken: get("ORBITA_CLOUDFLARE_API_TOKEN", ""),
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
	if err := checkAddr(cfg.NodeListenAddr, false); err != nil {
		return Config{}, fmt.Errorf("NODE_LISTEN_ADDR: %w", err)
	}
	if cfg.NodeListenAddr == cfg.PanelListenAddr || cfg.NodeListenAddr == cfg.SubListenAddr {
		return Config{}, errors.New("NODE_LISTEN_ADDR: must differ from the other listeners")
	}
	if cfg.PublicURL != "" && !publicURLPattern.MatchString(cfg.PublicURL) {
		return Config{}, errors.New("ORBITA_PUBLIC_URL: must look like https://panel.example.com")
	}
	if cfg.SubPublicURL != "" && !publicURLPattern.MatchString(cfg.SubPublicURL) {
		return Config{}, errors.New("ORBITA_SUB_PUBLIC_URL: must look like https://sub.example.com")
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
	for _, text := range strings.Split(getenv("ORBITA_TRUSTED_PROXIES"), ",") {
		text = strings.TrimSpace(text)
		if text == "" {
			continue
		}
		prefix, err := parsePrefix(text)
		if err != nil {
			return Config{}, fmt.Errorf("ORBITA_TRUSTED_PROXIES: %q is not an IP address or CIDR", text)
		}
		cfg.TrustedProxies = append(cfg.TrustedProxies, prefix)
	}
	insecure, err := strconv.ParseBool(get("ORBITA_INSECURE_COOKIES", "false"))
	if err != nil {
		return Config{}, errors.New("ORBITA_INSECURE_COOKIES: must be true or false")
	}
	cfg.InsecureCookies = insecure
	cfg.MasterPriority, err = strconv.Atoi(get("ORBITA_MASTER_PRIORITY", defaultMasterPriority))
	if err != nil || cfg.MasterPriority < 0 || cfg.MasterPriority > maxMasterPriority {
		return Config{}, fmt.Errorf("ORBITA_MASTER_PRIORITY: must be a number from 0 to %d", maxMasterPriority)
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

// publicURLPattern allows HTTPS only, because nodes send their join token to this
// URL. A path is refused, as the API is always served from the root. The host
// characters are limited because the URL becomes part of a shell command.
var publicURLPattern = regexp.MustCompile(`^https://([A-Za-z0-9.-]+|\[[0-9A-Fa-f:.]+\])(:[0-9]{1,5})?$`)

// parsePrefix accepts a CIDR or a single address.
func parsePrefix(text string) (netip.Prefix, error) {
	if strings.Contains(text, "/") {
		return netip.ParsePrefix(text)
	}
	addr, err := netip.ParseAddr(text)
	if err != nil {
		return netip.Prefix{}, err
	}
	return netip.PrefixFrom(addr, addr.BitLen()), nil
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
