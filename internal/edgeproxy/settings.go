package edgeproxy

// This file holds the settings that an owner chooses for the whole cluster.

import (
	"slices"
	"strings"
)

const (
	// DefaultCertFile and DefaultKeyFile are where the installer puts a certificate on every
	// server. They exist on the server that runs Nginx, not on the master.
	DefaultCertFile = "/etc/orbita/tls/fullchain.pem"
	DefaultKeyFile  = "/etc/orbita/tls/privkey.pem"

	maxPort80Paths = 100
)

// Settings is the EdgeProxySettings schema of api/openapi.yaml. Copies share the map and the
// slice, which must therefore be replaced and never changed.
type Settings struct {
	// Enabled is the default for all nodes, including those that join later.
	Enabled bool `json:"enabled"`
	// NodeOverrides switches single nodes on or off, whatever the default is. By node ID.
	NodeOverrides map[string]bool `json:"node_overrides"`

	// PanelDomain and SubDomain publish the panel and the subscription server; empty means not.
	PanelDomain string `json:"panel_domain"`
	SubDomain   string `json:"sub_domain"`
	// PanelNodeID names the node on the same machine as the panel, whose Nginx then serves both
	// domains. If it is empty, the panel manages the Nginx of its machine itself.
	PanelNodeID string `json:"panel_node_id"`

	// CertFile and KeyFile are used for all names without a certificate of their own.
	CertFile string `json:"cert_file"`
	KeyFile  string `json:"key_file"`

	DecoyDomain string `json:"decoy_domain"`
	DecoyHTML   string `json:"decoy_html"` // empty selects a neutral page

	// Port80Paths lists WebSocket and XHTTP paths that clients reach on port 80 without TLS.
	Port80Paths []string `json:"port80_paths"`

	// EnableIPv6 also opens the public ports on IPv6. It is off by default, because Nginx refuses
	// the whole configuration if the kernel of a server has no IPv6.
	EnableIPv6 bool `json:"enable_ipv6"`
}

// DefaultSettings returns the settings of a new cluster.
func DefaultSettings() Settings {
	return Settings{
		Enabled: true, NodeOverrides: map[string]bool{},
		CertFile: DefaultCertFile, KeyFile: DefaultKeyFile, Port80Paths: []string{},
	}
}

// EnabledFor reports whether the node should run behind Nginx. An override wins over the default.
func (s Settings) EnabledFor(nodeID string) bool {
	if enabled, ok := s.NodeOverrides[nodeID]; ok {
		return enabled
	}
	return s.Enabled
}

// Normalize validates the settings and fills in defaults. The result shares no memory with s.
// Errors wrap ErrInvalid.
func (s Settings) Normalize() (Settings, error) {
	overrides := make(map[string]bool, len(s.NodeOverrides)) // never null in JSON
	for id, enabled := range s.NodeOverrides {
		overrides[strings.ToLower(id)] = enabled
	}
	s.NodeOverrides = overrides
	s.PanelNodeID = strings.ToLower(s.PanelNodeID)
	for _, domain := range []*string{&s.PanelDomain, &s.SubDomain, &s.DecoyDomain} {
		*domain = strings.ToLower(strings.TrimSpace(*domain))
		if *domain == "" {
			continue
		}
		if err := checkDomain(*domain); err != nil {
			return Settings{}, err
		}
	}
	if s.PanelDomain != "" && s.PanelDomain == s.SubDomain {
		return Settings{}, invalid("panel_domain and sub_domain must differ")
	}
	if s.CertFile == "" && s.KeyFile == "" {
		s.CertFile, s.KeyFile = DefaultCertFile, DefaultKeyFile
	}
	if err := checkFiles(s.CertFile, s.KeyFile); err != nil {
		return Settings{}, err
	}
	if _, err := quoteHTML(s.DecoyHTML); err != nil {
		return Settings{}, err
	}
	if len(s.Port80Paths) > maxPort80Paths {
		return Settings{}, invalid("port80_paths may contain at most %d paths", maxPort80Paths)
	}
	s.Port80Paths = append([]string{}, s.Port80Paths...)
	for _, path := range s.Port80Paths {
		// "/" would replace the redirect to HTTPS for the whole domain.
		if !pathPattern.MatchString(path) || path == "/" {
			return Settings{}, invalid("port80_paths: %q must be a path with only letters, digits and . _ ~ / -", path)
		}
	}
	slices.Sort(s.Port80Paths)
	s.Port80Paths = slices.Compact(s.Port80Paths)
	return s, nil
}
