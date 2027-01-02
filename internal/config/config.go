// Package config loads process configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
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

	defaultBackupKeep = "14"
	maxBackupKeep     = 1000

	defaultNginxBin        = "nginx"
	defaultNginxStreamConf = "/etc/nginx/streams-enabled/orbita-stream.conf"
	defaultNginxHTTPConf   = "/etc/nginx/conf.d/orbita-http.conf"
	defaultNginxHTTPSPort  = "4443"

	maxLinkMbps = 100_000 // shaper.MaxMbps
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
	// DataDir (ORBITA_DATA_DIR) holds the state and private keys: users, hosts, backups and
	// the cluster CA of a panel, the identity of an agent.
	DataDir string

	// XrayBin (XRAY_BIN) is the xray executable. The panel needs it only for the egress bridge.
	XrayBin string

	// NginxEnabled (ORBITA_NGINX_ENABLED) lets this process manage the Nginx of its server: an
	// agent for its node, the panel for its own domains. It only allows it; whether a node uses
	// Nginx is a setting of the cluster. The process needs the permissions that the installer
	// grants, so it is off by default.
	NginxEnabled bool
	// NginxBin (ORBITA_NGINX_BIN) is the Nginx executable.
	NginxBin string
	// NginxStreamConf and NginxHTTPConf (ORBITA_NGINX_STREAM_CONF, ORBITA_NGINX_HTTP_CONF) are
	// the generated files. nginx.conf must include them in its stream and http context.
	NginxStreamConf string
	NginxHTTPConf   string
	// NginxHTTPSPort (ORBITA_NGINX_HTTPS_INTERNAL_PORT) is the loopback port on which Nginx ends TLS.
	NginxHTTPSPort int

	// ShapingInterface (ORBITA_SHAPING_INTERFACE) is the network interface on which an agent
	// enforces the speed limits of users. If empty, it is that of the default route.
	ShapingInterface string
	// LinkMbps (ORBITA_LINK_MBPS) is the capacity of that interface. 0 means unknown; the limits
	// of users then still apply, but nothing is shared fairly when the link itself is full.
	LinkMbps int

	// The fields below are used by the panel only. AdminPass and AdminTOTPSecret
	// are credentials, never log them.

	NodeListenAddr string // NODE_LISTEN_ADDR, mTLS listener for agents
	// PublicURL (ORBITA_PUBLIC_URL) is the panel URL written into install commands.
	// If empty, the address the admin uses is taken.
	PublicURL string
	// SubPublicURL (ORBITA_SUB_PUBLIC_URL) is the external base URL of the
	// subscription server. If empty, the Host header of each request is used.
	SubPublicURL string
	// PanelPath (ORBITA_PANEL_PATH) and SubPath (ORBITA_SUB_PATH) are the initial base paths of the
	// panel and of subscription links. They are validated by internal/api and ignored once the
	// state contains paths.
	PanelPath, SubPath string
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
	// ACMECloudflareToken (ORBITA_CF_API_TOKEN) creates the DNS records that prove domain
	// ownership to the certificate authority, unless a request brings its own token. It is
	// separate from CloudflareAPIToken, so that each can be limited to its own zones. It is a
	// credential, never log it.
	ACMECloudflareToken string
	// OutboundProxy (ORBITA_OUTBOUND_PROXY) is the proxy URL for requests of the panel itself.
	// It is validated by internal/netproxy. It may contain credentials, never log it.
	OutboundProxy string
	// OutboundNoProxy (ORBITA_OUTBOUND_NO_PROXY, comma-separated) lists CIDRs and host
	// suffixes that are reached directly.
	OutboundNoProxy []string

	// SubTLSListenAddr (ORBITA_SUB_TLS_LISTEN_ADDR) is an additional HTTPS listener for
	// subscriptions. It uses the certificate that was issued with apply_to_sub. If empty,
	// there is none, and a reverse proxy must terminate TLS.
	SubTLSListenAddr string

	// BackupKeep (ORBITA_BACKUP_KEEP) is the number of snapshots kept.
	BackupKeep int
	// BackupCommand (ORBITA_BACKUP_COMMAND) and BackupSFTP* (ORBITA_BACKUP_SFTP_URL, _KEY and
	// _KNOWN_HOSTS) copy every snapshot to another place. They are validated by
	// internal/backup. The command may contain credentials, never log it.
	BackupCommand        string
	BackupSFTPURL        string
	BackupSFTPKey        string
	BackupSFTPKnownHosts string

	AdminUser       string // ORBITA_ADMIN_USER, name of the initial owner
	AdminPass       string // ORBITA_ADMIN_PASS; empty means generate one
	AdminTOTPSecret string // ORBITA_ADMIN_TOTP_SECRET, Base32; empty disables 2FA
	// TrustedProxies (ORBITA_TRUSTED_PROXIES, comma-separated IPs or CIDRs) are
	// the peers whose X-Forwarded-For header is believed.
	TrustedProxies []netip.Prefix
	// InsecureCookies (ORBITA_INSECURE_COOKIES) allows login over plain HTTP. For
	// development only.
	InsecureCookies bool

	// StaticDir (ORBITA_STATIC_DIR) is the directory of the built web UI, which the panel
	// then serves on its base path. If empty, a separate web server must do so.
	StaticDir string
	// TGBotToken (ORBITA_TG_BOT_TOKEN) enables the Telegram bot. It is a credential, never
	// log it.
	TGBotToken string
	// TGAdminIDs (ORBITA_TG_ADMIN_IDS, comma-separated) are the Telegram users who may
	// extend others through the bot.
	TGAdminIDs []int64
	// TGProxy (ORBITA_TG_PROXY) carries the requests of the bot if Telegram cannot be
	// reached directly. It may contain credentials, never log it. It may be nil.
	TGProxy *url.URL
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
		PanelListenAddr:  get("PANEL_LISTEN_ADDR", defaultPanelListenAddr),
		SubListenAddr:    get("SUB_LISTEN_ADDR", defaultSubListenAddr),
		DatabaseURL:      get("DATABASE_URL", ""),
		NodeName:         get("NODE_NAME", ""),
		DataDir:          get("ORBITA_DATA_DIR", defaultDataDir),
		XrayBin:          get("XRAY_BIN", defaultXrayBin),
		NodeListenAddr:   get("NODE_LISTEN_ADDR", defaultNodeListenAddr),
		PublicURL:        strings.TrimRight(get("ORBITA_PUBLIC_URL", ""), "/"),
		SubPublicURL:     strings.TrimRight(get("ORBITA_SUB_PUBLIC_URL", ""), "/"),
		PanelPath:        get("ORBITA_PANEL_PATH", ""),
		SubPath:          get("ORBITA_SUB_PATH", ""),
		RegionalProfiles: get("ORBITA_REGIONAL_PROFILES", ""),
		AdminUser:        get("ORBITA_ADMIN_USER", ""),
		AdminPass:        getenv("ORBITA_ADMIN_PASS"), // spaces may be part of a password
		AdminTOTPSecret:  get("ORBITA_ADMIN_TOTP_SECRET", ""),

		NginxBin:        get("ORBITA_NGINX_BIN", defaultNginxBin),
		NginxStreamConf: get("ORBITA_NGINX_STREAM_CONF", defaultNginxStreamConf),
		NginxHTTPConf:   get("ORBITA_NGINX_HTTP_CONF", defaultNginxHTTPConf),

		PluginsDir:          get("ORBITA_PLUGINS_DIR", defaultPluginsDir),
		CloudflareAPIToken:  get("ORBITA_CLOUDFLARE_API_TOKEN", ""),
		ACMECloudflareToken: get("ORBITA_CF_API_TOKEN", ""),
		OutboundProxy:       get("ORBITA_OUTBOUND_PROXY", ""),
		StaticDir:           get("ORBITA_STATIC_DIR", ""),
		TGBotToken:          get("ORBITA_TG_BOT_TOKEN", ""),

		SubTLSListenAddr:     get("ORBITA_SUB_TLS_LISTEN_ADDR", ""),
		BackupCommand:        get("ORBITA_BACKUP_COMMAND", ""),
		BackupSFTPURL:        get("ORBITA_BACKUP_SFTP_URL", ""),
		BackupSFTPKey:        get("ORBITA_BACKUP_SFTP_KEY", ""),
		BackupSFTPKnownHosts: get("ORBITA_BACKUP_SFTP_KNOWN_HOSTS", ""),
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
	if cfg.SubTLSListenAddr != "" {
		if err := checkAddr(cfg.SubTLSListenAddr, false); err != nil {
			return Config{}, fmt.Errorf("ORBITA_SUB_TLS_LISTEN_ADDR: %w", err)
		}
		if slices.Contains([]string{cfg.PanelListenAddr, cfg.SubListenAddr, cfg.NodeListenAddr}, cfg.SubTLSListenAddr) {
			return Config{}, errors.New("ORBITA_SUB_TLS_LISTEN_ADDR: must differ from the other listeners")
		}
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
	for _, text := range strings.Split(getenv("ORBITA_OUTBOUND_NO_PROXY"), ",") {
		if text = strings.TrimSpace(text); text != "" {
			cfg.OutboundNoProxy = append(cfg.OutboundNoProxy, text)
		}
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
	for _, text := range strings.Split(getenv("ORBITA_TG_ADMIN_IDS"), ",") {
		text = strings.TrimSpace(text)
		if text == "" {
			continue
		}
		// Negative IDs belong to groups, never to a person who sends commands.
		id, err := strconv.ParseInt(text, 10, 64)
		if err != nil || id <= 0 {
			return Config{}, fmt.Errorf("ORBITA_TG_ADMIN_IDS: %q is not the numeric ID of a person", text)
		}
		cfg.TGAdminIDs = append(cfg.TGAdminIDs, id)
	}
	if text := get("ORBITA_TG_PROXY", ""); text != "" {
		// Like DATABASE_URL, the value may contain a password and is not quoted.
		u, err := url.Parse(text)
		if err != nil || u.Host == "" || !slices.Contains([]string{"http", "https", "socks5", "socks5h"}, u.Scheme) {
			return Config{}, errors.New("ORBITA_TG_PROXY: must be an http, https, socks5 or socks5h URL")
		}
		cfg.TGProxy = u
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
	cfg.BackupKeep, err = strconv.Atoi(get("ORBITA_BACKUP_KEEP", defaultBackupKeep))
	if err != nil || cfg.BackupKeep < 1 || cfg.BackupKeep > maxBackupKeep {
		return Config{}, fmt.Errorf("ORBITA_BACKUP_KEEP: must be a number from 1 to %d", maxBackupKeep)
	}
	if cfg.NginxEnabled, err = strconv.ParseBool(get("ORBITA_NGINX_ENABLED", "false")); err != nil {
		return Config{}, errors.New("ORBITA_NGINX_ENABLED: must be true or false")
	}
	// Nginx resolves relative paths against its own prefix, so both programs could mean
	// different files.
	if !path.IsAbs(cfg.NginxStreamConf) || !path.IsAbs(cfg.NginxHTTPConf) || cfg.NginxStreamConf == cfg.NginxHTTPConf {
		return Config{}, errors.New("ORBITA_NGINX_STREAM_CONF, ORBITA_NGINX_HTTP_CONF: must be two different absolute paths")
	}
	cfg.NginxHTTPSPort, err = strconv.Atoi(get("ORBITA_NGINX_HTTPS_INTERNAL_PORT", defaultNginxHTTPSPort))
	if err != nil || cfg.NginxHTTPSPort < 1024 || cfg.NginxHTTPSPort > 65535 {
		return Config{}, errors.New("ORBITA_NGINX_HTTPS_INTERNAL_PORT: must be a port from 1024 to 65535")
	}
	cfg.ShapingInterface = get("ORBITA_SHAPING_INTERFACE", "")
	if cfg.ShapingInterface != "" && !interfacePattern.MatchString(cfg.ShapingInterface) {
		return Config{}, errors.New("ORBITA_SHAPING_INTERFACE: must be the name of a network interface")
	}
	cfg.LinkMbps, err = strconv.Atoi(get("ORBITA_LINK_MBPS", "0"))
	if err != nil || cfg.LinkMbps < 0 || cfg.LinkMbps > maxLinkMbps {
		return Config{}, fmt.Errorf("ORBITA_LINK_MBPS: must be a number from 0 to %d", maxLinkMbps)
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

// interfacePattern follows the limits of Linux, like the check in internal/shaper.
var interfacePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,14}$`)

// publicURLPattern allows HTTPS only, because nodes send their join token to this
// URL. A path is refused, as the base path is a setting of its own. The host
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
