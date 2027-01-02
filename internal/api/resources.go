package api

// This file implements the endpoints for subscription settings, routing presets,
// squads and hosts. Values are validated strictly here because internal/subserver
// writes them into the configuration of every client.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/NeciMNK/orbita/internal/access"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/protocol"
	"github.com/NeciMNK/orbita/internal/routingpreset"
	"github.com/NeciMNK/orbita/internal/shaper"
	"github.com/NeciMNK/orbita/internal/subserver"
)

const (
	maxTitleLength         = 64
	maxAnnounceLength      = 200
	maxURLLength           = 2048
	maxUpdateIntervalHours = 168 // one week
	// Hourly, so that a replaced server reaches all clients soon.
	defaultUpdateIntervalHours = 1
	maxPerAppPackages          = 500
	maxPackageLength           = 255
	defaultHostWeight          = 100
	maxHostWeight              = 10_000
	maxStandbyDomains          = 10

	// placeholderUUID stands in for a user when a new host is test-rendered.
	placeholderUUID = "00000000-0000-4000-8000-000000000000"
)

// subSettingsInfo is the SubSettings schema of api/openapi.yaml: the stored settings and where
// users reach the subscription server.
type subSettingsInfo struct {
	SubSettings
	PublicURL string `json:"public_url"`
	// SubBasePath stands between PublicURL and the token. It is repeated here, because all admins
	// who see users need it, while GET /settings/paths is for owners only.
	SubBasePath string `json:"sub_base_path"`
}

// subPublicURL returns the external base URL of the subscription server, or an empty string if
// the panel does not know it. The address of the admin is no substitute: subscriptions have a port
// of their own, and links to the admin panel must not be handed to users.
func (s *server) subPublicURL() string {
	if s.SubPublicURL != "" {
		return s.SubPublicURL
	}
	if edge := s.Store.EdgeProxy(); edge.SubDomain != "" && edge.EnabledFor(edge.PanelNodeID) {
		return "https://" + edge.SubDomain
	}
	return ""
}

func (s *server) getSubSettings(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, subSettingsInfo{s.Store.SubSettings(), s.subPublicURL(), s.Store.Paths().Sub})
}

// validLink accepts an empty value or an https:// URL. Other schemes are refused
// because the links are shown to users, where "javascript:" would run a script. Only
// printable ASCII is allowed, as the value is also sent in a response header.
func validLink(link string) bool {
	if link == "" {
		return true
	}
	if len(link) > maxURLLength || strings.ContainsFunc(link, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return false
	}
	u, err := url.Parse(link)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil
}

func (s *server) updateSubSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SubSettings
		// Shadows the embedded field to tell a missing value from false: a PUT replaces
		// everything, and forgetting the field must not turn shuffling off.
		ShuffleEnabled *bool `json:"shuffle_enabled"`
		// Shadow the embedded fields, too. A missing interval means the default. Missing
		// per-app fields keep their value, since older versions of the web UI do not send them.
		UpdateIntervalHours *int      `json:"update_interval_hours"`
		PerAppMode          *string   `json:"per_app_mode"`
		PerAppPackages      *[]string `json:"per_app_packages"`
		// The same applies to the formats.
		EnableURI   *bool `json:"enable_uri"`
		EnableJSON  *bool `json:"enable_json"`
		EnableClash *bool `json:"enable_clash"`
		EnableHTML  *bool `json:"enable_html"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	settings := req.SubSettings
	settings.UpdateIntervalHours = defaultUpdateIntervalHours
	if req.UpdateIntervalHours != nil {
		settings.UpdateIntervalHours = *req.UpdateIntervalHours
	}
	current := s.Store.SubSettings()
	settings.PerAppMode, settings.PerAppPackages = current.PerAppMode, current.PerAppPackages
	if req.PerAppMode != nil {
		settings.PerAppMode = *req.PerAppMode
	}
	if req.PerAppPackages != nil {
		settings.PerAppPackages = uniqueStrings(*req.PerAppPackages)
	}
	settings.EnableURI, settings.EnableJSON = valueOr(req.EnableURI, current.EnableURI), valueOr(req.EnableJSON, current.EnableJSON)
	settings.EnableClash, settings.EnableHTML = valueOr(req.EnableClash, current.EnableClash), valueOr(req.EnableHTML, current.EnableHTML)
	announceOK := utf8.ValidString(settings.AnnounceText) &&
		utf8.RuneCountInString(settings.AnnounceText) <= maxAnnounceLength &&
		!strings.ContainsFunc(settings.AnnounceText, func(r rune) bool { return r != '\n' && !unicode.IsPrint(r) })
	problem := ""
	switch {
	case !printableName(settings.ProfileTitle, maxTitleLength):
		problem = fmt.Sprintf("profile_title must be 1-%d printable characters without surrounding spaces", maxTitleLength)
	case !announceOK:
		problem = fmt.Sprintf("announce_text must be at most %d printable characters", maxAnnounceLength)
	case !validLink(settings.SupportURL):
		problem = "support_url must be empty or an https:// URL"
	case !validLink(settings.WebPageURL):
		problem = "web_page_url must be empty or an https:// URL"
	case settings.UpdateIntervalHours < 1 || settings.UpdateIntervalHours > maxUpdateIntervalHours:
		problem = fmt.Sprintf("update_interval_hours must be between 1 and %d", maxUpdateIntervalHours)
	case req.ShuffleEnabled == nil:
		problem = "shuffle_enabled is required"
	case !settings.EnableURI && !settings.EnableJSON && !settings.EnableClash:
		// The page alone configures no client, and nobody could update a subscription any more.
		problem = "at least one of enable_uri, enable_json and enable_clash must be true"
	case !slices.Contains([]string{string(subserver.PerAppOff), string(subserver.PerAppExclude), string(subserver.PerAppInclude)}, settings.PerAppMode):
		problem = "per_app_mode must be off, exclude or include"
	case len(settings.PerAppPackages) > maxPerAppPackages ||
		slices.ContainsFunc(settings.PerAppPackages, func(p string) bool { return len(p) > maxPackageLength || !packagePattern.MatchString(p) }):
		problem = fmt.Sprintf("per_app_packages must contain at most %d Android package names such as com.example.app", maxPerAppPackages)
	}
	if problem != "" {
		s.writeError(w, http.StatusBadRequest, problem)
		return
	}
	settings.ShuffleEnabled = *req.ShuffleEnabled
	s.writeJSON(w, http.StatusOK, subSettingsInfo{s.Store.UpdateSubSettings(settings, s.actor(r)), s.subPublicURL(), s.Store.Paths().Sub})
}

// packagePattern describes Android package names. The list is sent in a header, separated by
// commas, so nothing else may pass.
var packagePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*(\.[A-Za-z][A-Za-z0-9_]*)+$`)

// valueOr returns the value of an optional field or its default.
func valueOr[T any](value *T, otherwise T) T {
	if value == nil {
		return otherwise
	}
	return *value
}

// uniqueStrings returns a copy without repetitions in the original order, never nil.
func uniqueStrings(items []string) []string {
	out := make([]string, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if !seen[item] {
			seen[item] = true
			out = append(out, item)
		}
	}
	return out
}

func (s *server) listRoutingPresets(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.Store.RoutingPresets())
}

// readPreset decodes and normalizes a preset, or writes an error and returns false.
// Missing fields get the defaults of the database schema.
func (s *server) readPreset(w http.ResponseWriter, r *http.Request) (RoutingPreset, bool) {
	defaults := routingpreset.Default()
	preset := RoutingPreset{
		BlockQUICUDP443: defaults.BlockQUICUDP443, DirectLocalDefault: defaults.DirectLocalDefault,
		RegionalProfile: defaults.RegionalProfile, BittorrentDirect: defaults.BittorrentDirect,
	}
	if !s.readJSON(w, r, &preset) {
		return RoutingPreset{}, false
	}
	if !validName(preset.Name, maxUsernameLength) {
		s.writeError(w, http.StatusBadRequest,
			fmt.Sprintf("name must be 1-%d printable characters without surrounding spaces, < or >", maxUsernameLength))
		return RoutingPreset{}, false
	}
	rules, err := preset.rules().Normalize()
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return RoutingPreset{}, false
	}
	if _, ok := s.Profiles.Resolve(rules.RegionalProfile); !ok {
		s.writeError(w, http.StatusBadRequest,
			fmt.Sprintf("regional_profile %q is not configured on this panel", rules.RegionalProfile))
		return RoutingPreset{}, false
	}
	preset.RegionalProfile, preset.CustomDirectDomains = rules.RegionalProfile, rules.CustomDirectDomains
	return preset, true
}

func (s *server) createRoutingPreset(w http.ResponseWriter, r *http.Request) {
	preset, ok := s.readPreset(w, r)
	if !ok {
		return
	}
	created, err := s.Store.CreateRoutingPreset(preset, s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, created)
}

func (s *server) updateRoutingPreset(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	preset, ok := s.readPreset(w, r)
	if !ok {
		return
	}
	preset.ID = id // the path wins over the body
	updated, err := s.Store.UpdateRoutingPreset(preset, s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, updated)
}

func (s *server) deleteRoutingPreset(w http.ResponseWriter, r *http.Request) {
	s.deleteByID(w, r, s.Store.DeleteRoutingPreset)
}

// deleteByID runs a store deletion for the ID in the path.
func (s *server) deleteByID(w http.ResponseWriter, r *http.Request, remove func(id string, actor Actor) error) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	if err := remove(id, s.actor(r)); err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// squadInfo is the Squad schema of api/openapi.yaml.
type squadInfo struct {
	ID              string  `json:"id"`
	Name            string  `json:"name"`
	RoutingPresetID *string `json:"routing_preset_id"` // null means the default policy
	IsDefaultFree   bool    `json:"is_default_free"`
	MemberCount     int     `json:"member_count"`
	GuaranteedMbps  int     `json:"guaranteed_mbps"`
	FloatingCapMbps int     `json:"floating_cap_mbps"` // 0 means no limit
	IsSystem        bool    `json:"is_system"`
	// BoundHostIDs are the hosts that members get; empty means no limit by this squad.
	BoundHostIDs []string `json:"bound_host_ids"`
	SquadPolicy
}

func newSquadInfo(squad Squad) squadInfo {
	return squadInfo{
		ID: squad.ID, Name: squad.Name, RoutingPresetID: nullable(squad.RoutingPresetID),
		IsDefaultFree: squad.IsDefaultFree, MemberCount: squad.MemberCount(),
		GuaranteedMbps: squad.GuaranteedMbps, FloatingCapMbps: squad.FloatingCapMbps,
		IsSystem: squad.IsSystem, SquadPolicy: squad.SquadPolicy, BoundHostIDs: append([]string{}, squad.BoundHostIDs...),
	}
}

// nullable turns an empty ID into null.
func nullable(id string) *string {
	if id == "" {
		return nil
	}
	return &id
}

// optionalID checks an optional UUID in a request body and returns it in lower case.
func optionalID(id *string) (string, bool) {
	if id == nil || *id == "" {
		return "", true
	}
	return strings.ToLower(*id), uuidPattern.MatchString(*id)
}

func (s *server) listSquads(w http.ResponseWriter, _ *http.Request) {
	squads := s.Store.Squads()
	out := make([]squadInfo, 0, len(squads))
	for _, squad := range squads {
		out = append(out, newSquadInfo(squad))
	}
	s.writeJSON(w, http.StatusOK, out)
}

func (s *server) createSquad(w http.ResponseWriter, r *http.Request) {
	squad, userIDs, ok := s.readSquad(w, r, Squad{})
	if !ok {
		return
	}
	squad, err := s.Store.CreateSquad(squad, userIDs, s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, newSquadInfo(squad))
}

// updateSquadSpeed sets the common speed limit of a squad. A cap of 0 removes it.
func (s *server) updateSquadSpeed(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		GuaranteedMbps  int `json:"guaranteed_mbps"`
		FloatingCapMbps int `json:"floating_cap_mbps"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	limit := shaper.GroupSpeedLimit{GroupID: id, GuaranteedMbps: req.GuaranteedMbps, FloatingCapMbps: req.FloatingCapMbps}
	if limit != (shaper.GroupSpeedLimit{GroupID: id}) {
		if err := limit.Validate(); err != nil {
			s.writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	squad, err := s.Store.UpdateSquadSpeed(limit, s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, newSquadInfo(squad))
}

// hostInfo is the Host schema of api/openapi.yaml.
type hostInfo struct {
	ID               string      `json:"id"`
	Name             string      `json:"name"`
	Domain           string      `json:"domain"`
	Port             int         `json:"port"`
	Weight           int         `json:"weight"`
	IsWhitelistRelay bool        `json:"is_whitelist_relay"`
	IsTransitRelay   bool        `json:"is_transit_relay"`
	RelayNodeID      *string     `json:"relay_node_id"`
	DecoyHostID      *string     `json:"decoy_host_id"`
	DNSProvider      string      `json:"dns_provider"`
	DNSZoneID        string      `json:"dns_zone_id"`
	DNSRecordID      string      `json:"dns_record_id"`
	StandbyDomains   []string    `json:"standby_domains"`
	Enabled          bool        `json:"enabled"`
	Inbound          inboundInfo `json:"inbound"`

	AccessPolicy access.Policy `json:"access_policy"`
}

// inboundInfo summarizes an inbound. It names its fields one by one instead of
// reusing protocol.Inbound, so that the Reality private key, and any secret added
// later, stays out of the response by default.
type inboundInfo struct {
	NodeID     *string `json:"node_id"`
	Tag        string  `json:"tag"`
	Protocol   string  `json:"protocol"`
	ListenPort int     `json:"listen_port"`
	Network    string  `json:"network"`
	Security   string  `json:"security"`

	// Only whether post-quantum protection is on, never the keys.
	PQEncryption bool `json:"pq_encryption"` // VLESS with ML-KEM-768
	PQSignature  bool `json:"pq_signature"`  // Reality with ML-DSA-65
}

func newHostInfo(h Host) hostInfo {
	pqEncryption, pqSignature := h.Inbound.PostQuantum()
	return hostInfo{
		ID: h.ID, Name: h.Name, Domain: h.Domain, Port: h.Port, Weight: h.Weight,
		IsWhitelistRelay: h.IsWhitelistRelay, IsTransitRelay: h.IsTransitRelay, RelayNodeID: nullable(h.RelayNodeID), DecoyHostID: nullable(h.DecoyHostID),
		DNSProvider: h.DNSProvider, DNSZoneID: h.DNSZoneID, DNSRecordID: h.DNSRecordID, Enabled: h.Enabled,
		AccessPolicy:   h.AccessPolicy.Canonical(),
		StandbyDomains: append([]string{}, h.StandbyDomains...), // never null in JSON
		Inbound: inboundInfo{
			NodeID: nullable(h.Inbound.NodeID), Tag: h.Inbound.Tag, Protocol: h.Inbound.Protocol,
			ListenPort: h.Inbound.ListenPort, Network: h.Inbound.Network, Security: h.Inbound.Security,
			PQEncryption: pqEncryption, PQSignature: pqSignature,
		},
	}
}

func (s *server) listHosts(w http.ResponseWriter, r *http.Request) {
	hosts, session := s.Store.Hosts(), scope(r)
	out := make([]hostInfo, 0, len(hosts))
	for _, h := range hosts {
		if hostInScope(session, h) {
			out = append(out, newHostInfo(h))
		}
	}
	s.writeJSON(w, http.StatusOK, out)
}

// createHostRequest is the CreateHostRequest schema of api/openapi.yaml.
type createHostRequest struct {
	Name             string          `json:"name"`
	Domain           string          `json:"domain"`
	Port             int             `json:"port"`
	Weight           *int            `json:"weight"`
	IsWhitelistRelay bool            `json:"is_whitelist_relay"`
	IsTransitRelay   bool            `json:"is_transit_relay"`
	RelayNodeID      *string         `json:"relay_node_id"`
	DecoyHostID      *string         `json:"decoy_host_id"`
	DNSProvider      string          `json:"dns_provider"`
	DNSZoneID        string          `json:"dns_zone_id"`
	DNSRecordID      string          `json:"dns_record_id"`
	StandbyDomains   []string        `json:"standby_domains"`
	Enabled          *bool           `json:"enabled"`
	Inbound          json.RawMessage `json:"inbound"`
	AccessPolicy     access.Policy   `json:"access_policy"` // may be missing
}

// dnsRefPattern covers provider names and the opaque IDs of DNS providers.
var dnsRefPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{0,128}$`)

// host validates the request. Errors are safe to show; the drivers guarantee that
// theirs contain no key material.
func (req createHostRequest) host(registry *protocol.Registry) (Host, error) {
	domain, domainOK := protocol.NormalizeAddress(strings.ToLower(req.Domain))
	h := Host{
		Name: req.Name, Domain: domain, Port: req.Port, Weight: defaultHostWeight,
		IsWhitelistRelay: req.IsWhitelistRelay, IsTransitRelay: req.IsTransitRelay, Enabled: req.Enabled == nil || *req.Enabled,
		DNSProvider: req.DNSProvider, DNSZoneID: req.DNSZoneID, DNSRecordID: req.DNSRecordID,
	}
	if req.Weight != nil {
		h.Weight = *req.Weight
	}
	var relayOK, decoyOK bool
	h.RelayNodeID, relayOK = optionalID(req.RelayNodeID)
	h.DecoyHostID, decoyOK = optionalID(req.DecoyHostID)
	switch {
	case !validName(h.Name, maxUsernameLength):
		return Host{}, fmt.Errorf("name must be 1-%d printable characters without surrounding spaces, < or >", maxUsernameLength)
	case h.IsWhitelistRelay && h.IsTransitRelay:
		return Host{}, errTwoRelayKinds
	case h.IsWhitelistRelay && !protocol.IsFQDN(h.Domain):
		return Host{}, errors.New("domain of an allowlist relay must be a fully qualified domain name, not an IP address")
	case !domainOK:
		return Host{}, errors.New("domain must be a fully qualified domain name or an IP address")
	case h.Port < 1 || h.Port > 65535:
		return Host{}, errors.New("port must be between 1 and 65535")
	case h.Weight < 1 || h.Weight > maxHostWeight:
		return Host{}, fmt.Errorf("weight must be between 1 and %d", maxHostWeight)
	case !relayOK || !decoyOK:
		return Host{}, errors.New("relay_node_id and decoy_host_id must be UUIDs")
	case h.IsWhitelistRelay && h.RelayNodeID == "":
		return Host{}, errors.New("relay_node_id is required for an allowlist relay")
	case !h.IsWhitelistRelay && !h.IsTransitRelay && (h.RelayNodeID != "" || h.DecoyHostID != ""):
		return Host{}, errors.New("relay_node_id and decoy_host_id are only allowed for a relay")
	case !dnsRefPattern.MatchString(h.DNSProvider) || !dnsRefPattern.MatchString(h.DNSZoneID) ||
		!dnsRefPattern.MatchString(h.DNSRecordID):
		return Host{}, errors.New("dns_provider, dns_zone_id and dns_record_id may contain only letters, digits, '.', '_' and '-'")
	}

	var err error
	if h.StandbyDomains, err = req.standbyDomains(h); err != nil {
		return Host{}, err
	}
	if h.AccessPolicy, err = req.AccessPolicy.Normalize(); err != nil {
		return Host{}, err
	}

	var kind struct {
		Protocol string `json:"protocol"`
	}
	if len(req.Inbound) == 0 || json.Unmarshal(req.Inbound, &kind) != nil {
		return Host{}, errors.New("inbound must be an object with a protocol")
	}
	driver, ok := registry.Get(kind.Protocol)
	if !ok {
		return Host{}, errors.New("inbound.protocol is not a registered protocol")
	}
	if err := driver.ValidateInbound(req.Inbound); err != nil {
		return Host{}, fmt.Errorf("inbound: %w", err)
	}
	if err := json.Unmarshal(req.Inbound, &h.Inbound); err != nil {
		return Host{}, fmt.Errorf("inbound: %w", err)
	}
	if h.Inbound.NodeID != "" && !uuidPattern.MatchString(h.Inbound.NodeID) {
		return Host{}, errors.New("inbound.node_id must be a UUID")
	}
	h.Inbound.NodeID = strings.ToLower(h.Inbound.NodeID)
	// Some rules concern host and inbound together, such as TLS without an SNI pool,
	// which needs a domain name. Probe the first subscription format the driver supports
	// so protocols that do not emit Xray JSON (Hysteria2, TUIC, AmneziaWG, MTProto,
	// Tunnel) are validated against their own format rather than rejected as unsupported.
	for _, format := range []protocol.SubFormat{
		protocol.SubFormatXray,
		protocol.SubFormatSingBox,
		protocol.SubFormatClash,
		protocol.SubFormatURI,
		protocol.SubFormatWGConf,
	} {
		_, err := driver.RenderClient(h.protocolHost(), protocol.UserCredential{UUID: placeholderUUID}, format)
		if errors.Is(err, protocol.ErrUnsupportedFormat) {
			continue
		}
		if err != nil {
			return Host{}, err
		}
		break
	}
	return h, nil
}

// standbyDomains validates the replacement domains of the relay h and returns them in
// lower case. They must be host names for the same reason as the domain itself: users
// are moved to one when the domain is blocked, and its address must stay changeable.
func (req createHostRequest) standbyDomains(h Host) ([]string, error) {
	if len(req.StandbyDomains) > 0 && !h.IsWhitelistRelay {
		return nil, errors.New("standby_domains are only allowed for an allowlist relay")
	}
	if len(req.StandbyDomains) > maxStandbyDomains {
		return nil, fmt.Errorf("standby_domains may contain at most %d domains", maxStandbyDomains)
	}
	out := make([]string, 0, len(req.StandbyDomains))
	for _, domain := range req.StandbyDomains {
		domain = strings.ToLower(domain)
		if !protocol.IsFQDN(domain) {
			return nil, errors.New("standby_domains must be fully qualified domain names, not IP addresses")
		}
		if domain == h.Domain || slices.Contains(out, domain) {
			return nil, errors.New("standby_domains must differ from the domain and from each other")
		}
		out = append(out, domain)
	}
	return out, nil
}

// protocolHost returns the host in the form that the protocol drivers use.
func (h Host) protocolHost() protocol.Host {
	return protocol.Host{
		ID: h.ID, Name: h.Name, Domain: h.Domain, Port: h.Port, IsWhitelistRelay: h.IsWhitelistRelay, Inbound: h.Inbound,
	}
}

func (s *server) createHost(w http.ResponseWriter, r *http.Request) {
	var req createHostRequest
	if !s.readJSON(w, r, &req) {
		return
	}
	host, err := req.host(s.Registry)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if session := scope(r); session.Scoped() {
		decoy, err := Host{}, error(nil)
		if host.DecoyHostID != "" {
			decoy, err = s.Store.Host(host.DecoyHostID)
		}
		if !hostInScope(session, host) || host.DecoyHostID != "" && (err != nil || !hostInScope(session, decoy)) {
			s.denyScope(w)
			return
		}
	}
	if s.Nodes != nil {
		nodes := s.Nodes.Nodes()
		for _, id := range []string{host.RelayNodeID, host.Inbound.NodeID} {
			if id != "" && !slices.ContainsFunc(nodes, func(n nodecontrol.Node) bool { return n.ID == id }) {
				s.writeError(w, http.StatusBadRequest, "relay_node_id or inbound.node_id is not a known node")
				return
			}
		}
	}
	if err := s.checkEdgeConflict(host); err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.checkInboundTag(host); err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	created, err := s.Store.CreateHost(host, s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.reconcileNodes()
	s.writeJSON(w, http.StatusCreated, newHostInfo(created))
}

func (s *server) deleteHost(w http.ResponseWriter, r *http.Request) {
	s.deleteByID(w, r, func(id string, actor Actor) error {
		if err := s.Store.DeleteHost(id, actor); err != nil {
			return err
		}
		s.reconcileNodes()
		return nil
	})
}
