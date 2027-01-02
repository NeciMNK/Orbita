package config

import (
	"net/netip"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func loadFrom(env map[string]string) (Config, error) {
	return load(
		func(key string) string { return env[key] },
		func() (string, error) { return "os-host", nil },
	)
}

func TestLoadDefaults(t *testing.T) {
	got, err := loadFrom(nil)
	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		PanelListenAddr: "127.0.0.1:8080", SubListenAddr: "127.0.0.1:8081", NodeListenAddr: ":8443",
		NodeName: "os-host", DataDir: "data", XrayBin: "xray", PluginsDir: "plugins.d",
		MasterPriority: 100, BackupKeep: 14,
		NginxBin: "nginx", NginxStreamConf: "/etc/nginx/streams-enabled/orbita-stream.conf",
		NginxHTTPConf: "/etc/nginx/conf.d/orbita-http.conf", NginxHTTPSPort: 4443,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestLoadValues(t *testing.T) {
	got, err := loadFrom(map[string]string{
		"PANEL_LISTEN_ADDR": ":9000",
		"SUB_LISTEN_ADDR":   "[::1]:9001",
		"DATABASE_URL":      "postgres://u:p@db/orbita",
		"MASTER_ENDPOINTS":  "m1.example.com:8443, m2.example.com:8443,",
		"NODE_NAME":         "nl-1",
		"NODE_LISTEN_ADDR":  ":9443",
		"ORBITA_DATA_DIR":   "/var/lib/orbita",
		"ORBITA_PUBLIC_URL": "https://panel.example.com:444/",
		"XRAY_BIN":          "/opt/xray",

		"ORBITA_SHAPING_INTERFACE": "eth1", "ORBITA_LINK_MBPS": "2500",

		"ORBITA_SUB_PUBLIC_URL":    "https://sub.example.com/",
		"ORBITA_REGIONAL_PROFILES": "/etc/orbita/regions.json",
		"ORBITA_PLUGINS_DIR":       "/etc/orbita/plugins.d",

		"ORBITA_CLOUDFLARE_API_TOKEN": "cf-token",
		"ORBITA_CF_API_TOKEN":         "acme-token",
		"ORBITA_OUTBOUND_PROXY":       "socks5h://127.0.0.1:1080",
		"ORBITA_OUTBOUND_NO_PROXY":    "lan.example.com, 100.64.0.0/10,",
		"ORBITA_MASTER_PRIORITY":      "10",

		"ORBITA_SUB_TLS_LISTEN_ADDR":     ":9444",
		"ORBITA_BACKUP_KEEP":             "3",
		"ORBITA_PANEL_PATH":              "/secret",
		"ORBITA_SUB_PATH":                "/s",
		"ORBITA_BACKUP_COMMAND":          "/usr/local/bin/copy --to x",
		"ORBITA_BACKUP_SFTP_URL":         "sftp://u@backup.example.com/srv",
		"ORBITA_BACKUP_SFTP_KEY":         "/etc/orbita/backup.key",
		"ORBITA_BACKUP_SFTP_KNOWN_HOSTS": "/etc/orbita/known_hosts",

		"ORBITA_ADMIN_USER":        "root",
		"ORBITA_ADMIN_PASS":        " spaces are kept ",
		"ORBITA_ADMIN_TOTP_SECRET": "SECRET",
		"ORBITA_TRUSTED_PROXIES":   "127.0.0.1, 10.0.0.0/8,",
		"ORBITA_INSECURE_COOKIES":  "true",

		"ORBITA_NGINX_ENABLED":             "true",
		"ORBITA_NGINX_BIN":                 "/opt/nginx",
		"ORBITA_NGINX_STREAM_CONF":         "/opt/s.conf",
		"ORBITA_NGINX_HTTP_CONF":           "/opt/h.conf",
		"ORBITA_NGINX_HTTPS_INTERNAL_PORT": "5443",

		"ORBITA_STATIC_DIR":   "/srv/ui",
		"ORBITA_TG_BOT_TOKEN": "1:token",
		"ORBITA_TG_ADMIN_IDS": "42, 43,",
		"ORBITA_TG_PROXY":     "socks5://127.0.0.1:1080",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		PanelListenAddr: ":9000",
		SubListenAddr:   "[::1]:9001",
		DatabaseURL:     "postgres://u:p@db/orbita",
		MasterEndpoints: []string{"m1.example.com:8443", "m2.example.com:8443"},
		NodeName:        "nl-1",
		NodeListenAddr:  ":9443",
		DataDir:         "/var/lib/orbita",
		PublicURL:       "https://panel.example.com:444",
		XrayBin:         "/opt/xray",
		SubPublicURL:    "https://sub.example.com",
		PanelPath:       "/secret",
		SubPath:         "/s",

		RegionalProfiles: "/etc/orbita/regions.json",
		PluginsDir:       "/etc/orbita/plugins.d",

		CloudflareAPIToken:  "cf-token",
		ACMECloudflareToken: "acme-token",
		OutboundProxy:       "socks5h://127.0.0.1:1080",
		OutboundNoProxy:     []string{"lan.example.com", "100.64.0.0/10"},
		MasterPriority:      10,

		SubTLSListenAddr: ":9444", BackupKeep: 3, BackupCommand: "/usr/local/bin/copy --to x",
		BackupSFTPURL: "sftp://u@backup.example.com/srv", BackupSFTPKey: "/etc/orbita/backup.key",
		BackupSFTPKnownHosts: "/etc/orbita/known_hosts",

		AdminUser:       "root",
		AdminPass:       " spaces are kept ",
		AdminTOTPSecret: "SECRET",
		TrustedProxies:  []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32"), netip.MustParsePrefix("10.0.0.0/8")},
		InsecureCookies: true,

		ShapingInterface: "eth1", LinkMbps: 2500,
		NginxEnabled: true, NginxBin: "/opt/nginx", NginxStreamConf: "/opt/s.conf", NginxHTTPConf: "/opt/h.conf", NginxHTTPSPort: 5443,

		StaticDir: "/srv/ui", TGBotToken: "1:token", TGAdminIDs: []int64{42, 43},
		TGProxy: &url.URL{Scheme: "socks5", Host: "127.0.0.1:1080"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestLoadRejects(t *testing.T) {
	tests := []struct{ key, value string }{
		{"PANEL_LISTEN_ADDR", "8080"},
		{"PANEL_LISTEN_ADDR", "127.0.0.1:99999"},
		{"PANEL_LISTEN_ADDR", "127.0.0.1:8081"}, // same as the subscription default
		{"SUB_LISTEN_ADDR", "nope"},
		{"DATABASE_URL", "mysql://u:hunter2@db/x"},
		{"DATABASE_URL", "postgres://u:hunter2@db:bad port/x"},
		{"MASTER_ENDPOINTS", "m1.example.com"},
		{"MASTER_ENDPOINTS", ":8443"},
		{"NODE_LISTEN_ADDR", "8443"},
		{"NODE_LISTEN_ADDR", "127.0.0.1:8080"}, // same as the panel default
		{"ORBITA_PUBLIC_URL", "http://panel.example.com"},
		{"ORBITA_PUBLIC_URL", "https://panel.example.com/admin"},
		{"ORBITA_PUBLIC_URL", "https://a'b;c"},
		{"ORBITA_SUB_PUBLIC_URL", "http://sub.example.com"},
		{"ORBITA_SUB_PUBLIC_URL", "https://sub.example.com/sub"},
		{"ORBITA_TRUSTED_PROXIES", "proxy.example.com"},
		{"ORBITA_TRUSTED_PROXIES", "10.0.0.0/99"},
		{"ORBITA_INSECURE_COOKIES", "maybe"},
		{"ORBITA_MASTER_PRIORITY", "high"},
		{"ORBITA_MASTER_PRIORITY", "-1"},
		{"ORBITA_SUB_TLS_LISTEN_ADDR", "8444"},
		{"ORBITA_SUB_TLS_LISTEN_ADDR", "127.0.0.1:8081"}, // same as the subscription default
		{"ORBITA_BACKUP_KEEP", "0"},
		{"ORBITA_BACKUP_KEEP", "many"},
		{"ORBITA_NGINX_ENABLED", "maybe"},
		{"ORBITA_NGINX_STREAM_CONF", "stream.conf"},
		{"ORBITA_NGINX_HTTP_CONF", "/etc/nginx/streams-enabled/orbita-stream.conf"}, // same as the stream default
		{"ORBITA_NGINX_HTTPS_INTERNAL_PORT", "443"},
		{"ORBITA_TG_ADMIN_IDS", "alice"},
		{"ORBITA_TG_ADMIN_IDS", "-100123"},
		{"ORBITA_TG_PROXY", "127.0.0.1:1080"},
		{"ORBITA_TG_PROXY", "ftp://u:hunter2@proxy"},
	}
	for _, tt := range tests {
		_, err := loadFrom(map[string]string{tt.key: tt.value})
		if err == nil {
			t.Errorf("%s=%q was accepted", tt.key, tt.value)
		} else if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s error leaks the password: %v", tt.key, err)
		}
	}
}
