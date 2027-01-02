package api

// This file gives new nodes a host name of their own and publishes it.
//
// Data flow: an owner stores the settings of internal/dns. registerNode then picks the next free
// name, writes the DNS records through Options.NodeDNS and only then adds the node to the hub, so
// that a request that fails leaves no half-finished node behind.
//
// The API token of the provider stays on the server: responses and audit entries only tell
// whether one is set.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"strings"

	"github.com/NeciMNK/orbita/internal/dns"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/protocol"
	"github.com/NeciMNK/orbita/internal/wlrelay"
)

// errDNSRejected means that the provider did not store the records of an explicitly requested
// name. Details are only logged, because they may concern the account at the provider.
var errDNSRejected = errors.New("the DNS provider did not accept the records, see the log of the panel; no node was created")

// DNSProvisioning returns the settings including the API token.
func (s *MemoryStore) DNSProvisioning() dns.Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.dnsSettings
}

// UpdateDNSProvisioning replaces the settings by normalized ones. With keepToken, the stored API
// token stays, whatever the argument contains.
func (s *MemoryStore) UpdateDNSProvisioning(settings dns.Settings, keepToken bool, actor Actor) dns.Settings {
	s.mu.Lock()
	defer s.unlock()
	if keepToken {
		settings.APIToken = s.dnsSettings.APIToken
	}
	s.dnsSettings = settings
	s.record("settings.dns_provisioning.update", "settings", "dns_provisioning", actor, map[string]any{
		"enabled": settings.Enabled, "provider": settings.Provider, "base_domain": settings.BaseDomain, "zone_id": settings.ZoneID,
		"api_token_set": settings.APIToken != "", "subdomain_template": settings.SubdomainTemplate, "proxied": settings.Proxied,
	})
	return settings
}

// hostNames returns all names of the hosts, including those held in reserve.
func (s *MemoryStore) hostNames() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var names []string
	for _, h := range s.hosts {
		names = append(append(names, h.Domain), h.StandbyDomains...)
	}
	return names
}

// dnsProvisioningInfo is the DNSProvisioning schema of api/openapi.yaml. The fields are listed
// instead of embedding dns.Settings, so that the token cannot slip into a response.
type dnsProvisioningInfo struct {
	Enabled           bool   `json:"enabled"`
	Provider          string `json:"provider"`
	BaseDomain        string `json:"base_domain"`
	ZoneID            string `json:"zone_id"`
	APITokenSet       bool   `json:"api_token_set"`
	SubdomainTemplate string `json:"subdomain_template"`
	Proxied           bool   `json:"proxied"`
}

func newDNSProvisioningInfo(s dns.Settings) dnsProvisioningInfo {
	return dnsProvisioningInfo{
		Enabled: s.Enabled, Provider: s.Provider, BaseDomain: s.BaseDomain, ZoneID: s.ZoneID,
		APITokenSet: s.APIToken != "", SubdomainTemplate: s.SubdomainTemplate, Proxied: s.Proxied,
	}
}

func (s *server) getDNSProvisioning(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, newDNSProvisioningInfo(s.Store.DNSProvisioning()))
}

func (s *server) updateDNSProvisioning(w http.ResponseWriter, r *http.Request) {
	var req struct {
		dns.Settings
		// APIToken hides the field of the same name above, to tell a missing token, which the UI
		// sends because it never sees the stored one, from an empty one, which removes it.
		APIToken *string `json:"api_token"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	if req.APIToken != nil {
		req.Settings.APIToken = *req.APIToken
	}
	settings, err := req.Settings.Normalize()
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	saved := s.Store.UpdateDNSProvisioning(settings, req.APIToken == nil, s.actor(r))
	s.writeJSON(w, http.StatusOK, newDNSProvisioningInfo(saved))
}

// nextSubdomainInfo is the NextSubdomain schema of api/openapi.yaml.
type nextSubdomainInfo struct {
	dns.Name
	// Enabled tells node admins, who cannot read the settings, whether names are the default.
	Enabled bool `json:"enabled"`
}

// nextSubdomain previews a name. It reserves nothing: the number may be gone when the node is added.
func (s *server) nextSubdomain(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CountryCode string `json:"country_code"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	settings := s.Store.DNSProvisioning()
	name, err := s.nextName(settings, req.CountryCode)
	switch {
	case errors.Is(err, dns.ErrNoBaseDomain):
		s.writeError(w, http.StatusConflict, err.Error())
	case err != nil:
		s.writeError(w, http.StatusBadRequest, err.Error())
	default:
		s.writeJSON(w, http.StatusOK, nextSubdomainInfo{Name: name, Enabled: settings.Enabled})
	}
}

func (s *server) nextName(settings dns.Settings, country string) (dns.Name, error) {
	used := s.Store.hostNames()
	if s.Nodes != nil {
		used = append(used, s.Nodes.HostNames()...)
	}
	return settings.NextName(country, used)
}

// createNodeRequest is the CreateNodeRequest schema of api/openapi.yaml.
type createNodeRequest struct {
	nodecontrol.NodeSpec
	// AutoDNS asks for a name, or refuses one. If it is missing, the settings decide.
	AutoDNS *bool  `json:"auto_dns"`
	IP      string `json:"ip"`
	IPv6    string `json:"ipv6"`
}

// createdNode is the CreatedNode schema of api/openapi.yaml.
type createdNode struct {
	nodecontrol.Node
	DNS *assignedName `json:"dns,omitempty"` // nil if no name was assigned
}

// assignedName tells what became of the name of a new node.
type assignedName struct {
	FQDN    string   `json:"fqdn"`
	Records []string `json:"records"` // types of the written records, never nil
	Warning string   `json:"warning"` // why records are missing, else empty
}

// addresses returns the valid IP addresses of the request, IPv4 first, and fills in an empty Address.
func (req *createNodeRequest) addresses() ([]netip.Addr, error) {
	// An Address that is an IP stands in for the field of its family.
	if text, ok := protocol.NormalizeAddress(req.Address); ok {
		if ip, err := netip.ParseAddr(text); err == nil {
			if ip.Is4() && req.IP == "" {
				req.IP = text
			} else if ip.Is6() && req.IPv6 == "" {
				req.IPv6 = text
			}
		}
	}
	var ips []netip.Addr
	if req.IP != "" {
		ip, err := netip.ParseAddr(req.IP)
		if err != nil || !ip.Is4() {
			return nil, fmt.Errorf("%w: ip must be an IPv4 address", nodecontrol.ErrInvalid)
		}
		ips = append(ips, ip)
	}
	if req.IPv6 != "" {
		ip, err := netip.ParseAddr(req.IPv6)
		if err != nil || !ip.Is6() || ip.Is4In6() || ip.Zone() != "" {
			return nil, fmt.Errorf("%w: ipv6 must be an IPv6 address", nodecontrol.ErrInvalid)
		}
		ips = append(ips, ip)
	}
	if req.Address == "" && len(ips) > 0 {
		req.Address = ips[0].String()
	}
	return ips, nil
}

// wantsName reports whether the node gets a name, and whether the request insists on it.
func (req *createNodeRequest) wantsName(settings dns.Settings) (wanted, explicit bool) {
	if req.AutoDNS != nil {
		return *req.AutoDNS, *req.AutoDNS
	}
	// A node that was added with a host name already has what the setting is for.
	_, notIP := netip.ParseAddr(strings.Trim(req.Address, "[]"))
	named := req.Domain != "" || req.Address != "" && notIP != nil
	return settings.Enabled && req.CountryCode != "" && !named, false
}

// registerNode adds a node to the hub, if wanted with a name of its own.
func (s *server) registerNode(ctx context.Context, req createNodeRequest) (nodecontrol.Node, *assignedName, error) {
	none := nodecontrol.Node{}
	ips, err := req.addresses()
	if err != nil {
		return none, nil, err
	}
	settings := s.Store.DNSProvisioning()
	wanted, explicit := req.wantsName(settings)
	if !wanted {
		node, err := s.Nodes.RegisterNode(req.NodeSpec)
		return node, nil, err
	}
	switch {
	case req.Domain != "":
		return none, nil, fmt.Errorf("%w: domain and auto_dns exclude each other", nodecontrol.ErrInvalid)
	case req.CountryCode == "":
		return none, nil, fmt.Errorf("%w: auto_dns needs a country_code", nodecontrol.ErrInvalid)
	}

	// Without the lock, two simultaneous requests would get the same number. It is held during the
	// requests to the provider, which is fine for something that admins do by hand.
	s.nodeDNSMu.Lock()
	defer s.nodeDNSMu.Unlock()
	// Before the records are written, so that an invalid node cannot leave any behind.
	spec, err := s.Nodes.CheckNode(req.NodeSpec)
	if err != nil {
		return none, nil, err
	}
	name, err := s.nextName(settings, spec.CountryCode)
	if err != nil {
		return none, nil, err
	}
	spec.Domain = name.FQDN
	assigned, err := s.publishName(ctx, settings, name.FQDN, ips, explicit)
	if err != nil {
		return none, nil, err
	}
	node, err := s.Nodes.RegisterNode(spec)
	if err != nil {
		// Only possible if a join took the name of the node just now. The records may stay: the next
		// attempt gets the same number and overwrites them.
		return none, nil, err
	}
	return node, assigned, nil
}

// publishName writes the records of a new name as far as settings and addresses allow. Problems
// are an error if the admin has asked for the name explicitly, else only a warning: the node is
// useful without records, which can be created later.
func (s *server) publishName(ctx context.Context, settings dns.Settings, fqdn string, ips []netip.Addr, explicit bool) (*assignedName, error) {
	out := &assignedName{FQDN: fqdn, Records: []string{}}
	switch {
	case settings.Provider == dns.ProviderNone:
		out.Warning = "no DNS provider is configured: create the records of this name by hand"
		return out, nil
	case !settings.CanPublish():
		out.Warning = "the DNS settings lack the API token or the zone ID: create the records of this name by hand"
		return out, nil
	case len(ips) == 0:
		out.Warning = "the IP address of the node is unknown: create the records of this name by hand"
		return out, nil
	}
	for _, ip := range ips {
		if err := wlrelay.CheckPublicIP(ip); err != nil {
			if explicit {
				return nil, fmt.Errorf("%w: the IP address %s %w", nodecontrol.ErrInvalid, ip, err)
			}
			out.Warning = fmt.Sprintf("no DNS records were created: the IP address %s %v", ip, err)
			return out, nil
		}
	}

	ctx, cancel := context.WithTimeout(ctx, dnsTimeout)
	defer cancel()
	err := s.writeRecords(ctx, settings, out, ips)
	if err == nil {
		return out, nil
	}
	s.Logger.Error("DNS records of a new node failed", "domain", fqdn, "error", err)
	if explicit {
		return nil, errDNSRejected
	}
	out.Warning = "the DNS provider did not accept all records: see the log of the panel and create them by hand"
	return out, nil
}

// writeRecords writes one record per address and notes each success in out.
func (s *server) writeRecords(ctx context.Context, settings dns.Settings, out *assignedName, ips []netip.Addr) error {
	if s.NodeDNS == nil {
		return errors.New("this panel has no client for the DNS provider")
	}
	provider, err := s.NodeDNS(settings.APIToken)
	if err != nil {
		return err
	}
	for _, ip := range ips {
		if err := provider.UpsertAddress(ctx, dns.AddressRecord{
			ZoneID: settings.ZoneID, Name: out.FQDN, IP: ip, Proxied: settings.Proxied,
		}); err != nil {
			return err
		}
		recordType := "A"
		if ip.Is6() {
			recordType = "AAAA"
		}
		out.Records = append(out.Records, recordType)
	}
	return nil
}
