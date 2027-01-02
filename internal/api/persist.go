package api

// This file keeps the state of the panel in <data dir>/state.json.
//
// Data flow: OpenState loads the file into the store, the node hub and the webhook
// dispatcher. After that, every critical section of the store that ends with unlock writes a
// new file before the request is answered. Changes that nobody waits for, such as traffic
// reports and failed logins, only raise the revision; RunPersistence writes them shortly
// after.
//
// Writers are ordered by persistence.mu: whoever gets it writes the newest state, and the
// others then find their change already stored. Many simultaneous changes thus share few
// writes, and an older state can never replace a newer one.
//
// Admin accounts from the environment are not part of the file, since they are created at each
// start; those created in the panel are, and so are all second factors, by username.
// The archive of the decoy site is a file of its own, which the document only describes; see
// decoy_site.go. Certificates and the proxy setting have files of their own, which are authoritative; their
// public parts are only copied into the document, so that a backup is complete.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NeciMNK/orbita/internal/access"
	"github.com/NeciMNK/orbita/internal/acme"
	"github.com/NeciMNK/orbita/internal/alerts"
	"github.com/NeciMNK/orbita/internal/atomicfile"
	"github.com/NeciMNK/orbita/internal/auth"
	"github.com/NeciMNK/orbita/internal/backup"
	"github.com/NeciMNK/orbita/internal/billing"
	"github.com/NeciMNK/orbita/internal/dns"
	"github.com/NeciMNK/orbita/internal/edgeproxy"
	"github.com/NeciMNK/orbita/internal/homenet"
	"github.com/NeciMNK/orbita/internal/netproxy"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/protocol"
	"github.com/NeciMNK/orbita/internal/routing"
	"github.com/NeciMNK/orbita/internal/shaper"
	"github.com/NeciMNK/orbita/internal/webhooks"
)

const (
	stateFile = "state.json"
	// maxStoredAudit bounds the file, which is written as a whole after every change.
	maxStoredAudit = 1000
	// flushInterval is the longest time that a deferred change exists in memory only.
	flushInterval = 2 * time.Second
)

// StateOptions configures the persistence of a store. Everything except Dir is optional.
type StateOptions struct {
	// Dir is the data directory. If it is empty, the state stays in memory.
	Dir string
	// Nodes and Webhooks are loaded and stored together with the store. The hub must report
	// its changes to MemoryStore.MarkDirty, see nodecontrol.HubOptions.Changed.
	Nodes    *nodecontrol.Hub
	Webhooks *webhooks.Dispatcher
	// Certificates and Proxy are only described in the file.
	Certificates *acme.Manager
	Proxy        *netproxy.Manager
	Logger       *slog.Logger // defaults to slog.Default()
}

// persistence is the connection of a store to its file.
type persistence struct {
	opts StateOptions
	path string // empty means memory only

	// mu is held while the state is collected and written. Lock order: mu, then the hub, then
	// MemoryStore.mu. The locks of the hub and the store are free during disk access.
	mu      sync.Mutex
	saved   uint64 // revision in the file
	failing bool   // whether the latest write has failed
}

// stateDocument is the content of state.json. It contains credentials: the file must have
// mode 0600 and must never be part of an API response.
type stateDocument struct {
	SchemaVersion int       `json:"schema_version"`
	SavedAt       time.Time `json:"saved_at"`

	Users          []User          `json:"users"`
	Squads         []squadRecord   `json:"squads"`
	Hosts          []hostRecord    `json:"hosts"`
	RoutingPresets []RoutingPreset `json:"routing_presets"`
	SubSettings    *SubSettings    `json:"sub_settings"`
	Routing        routingRecord   `json:"routing"`
	Shaper         shaperRecord    `json:"shaper"`

	HomeNetworks    []homenet.HomeNetwork `json:"home_networks"`
	HomeAccessRules []homenet.AccessRule  `json:"home_access_rules"`

	Billing   billingRecord              `json:"billing"`
	Invites   []inviteRecord             `json:"invites"`
	Announced map[string]announcedRecord `json:"announced"` // by user ID
	Webhooks  []webhookRecord            `json:"webhooks"`

	TrafficHistory []billing.UserTrafficPeriod `json:"traffic_history"`
	Alerts         *alerts.Config              `json:"alerts"`
	EdgeProxy      *edgeproxy.Settings         `json:"edge_proxy"`
	// TelegramBot is missing in files of older versions.
	TelegramBot *telegramRecord `json:"telegram_bot,omitempty"`
	// Paths is missing in files of older versions, which then get those of the environment.
	Paths *PathSettings `json:"paths"`
	// DNSProvisioning includes the API token, which API responses leave out.
	DNSProvisioning *dns.Settings `json:"dns_provisioning"`
	// DecoySite describes the archive next to this file, which is no part of backups.
	DecoySite *DecoySite `json:"decoy_site,omitempty"`

	Nodes        []nodecontrol.NodeRecord `json:"nodes"`
	Certificates []acme.Certificate       `json:"certificates"` // for information, see above
	ProxyConfig  *netproxy.Config         `json:"proxy_config"` // likewise, with a masked password
	AuditLogs    []AuditEntry             `json:"audit_logs"`   // oldest first

	AdminTOTP map[string]string `json:"admin_totp"` // secrets by username; missing in older files
	Admins    []adminRecord     `json:"admins,omitempty"`

	// TechAccount is missing while the egress bridge is off.
	TechAccount *internalAccount `json:"tech_account,omitempty"`

	// Masters are the other masters of the cluster. LocalMasterPriority is missing unless the
	// priority of this panel was changed in the web UI.
	Masters             []masterRecord `json:"masters,omitempty"`
	LocalMasterPriority *int           `json:"local_master_priority,omitempty"`
}

// The records below give types without JSON names a stable stored form. Where a type is
// converted as a whole, the conversion compiles only while both have the same fields. A new
// field can therefore not be forgotten here.

type hostRecord struct {
	ID               string           `json:"id"`
	Name             string           `json:"name"`
	Domain           string           `json:"domain"`
	Port             int              `json:"port"`
	Weight           int              `json:"weight"`
	IsWhitelistRelay bool             `json:"is_whitelist_relay"`
	IsTransitRelay   bool             `json:"is_transit_relay"` // missing in older files
	RelayNodeID      string           `json:"relay_node_id"`
	DecoyHostID      string           `json:"decoy_host_id"`
	DNSProvider      string           `json:"dns_provider"`
	DNSZoneID        string           `json:"dns_zone_id"`
	DNSRecordID      string           `json:"dns_record_id"`
	Enabled          bool             `json:"enabled"`
	StandbyDomains   []string         `json:"standby_domains"`
	Inbound          protocol.Inbound `json:"inbound"`
	AccessPolicy     access.Policy    `json:"access_policy"`
}

type squadRecord struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	RoutingPresetID string `json:"routing_preset_id"`
	IsDefaultFree   bool   `json:"is_default_free"`
	GuaranteedMbps  int    `json:"guaranteed_mbps"`
	FloatingCapMbps int    `json:"floating_cap_mbps"`
	IsSystem        bool   `json:"is_system"`
	SquadPolicy
	UserIDs      []string `json:"user_ids"`
	BoundHostIDs []string `json:"bound_host_ids"`
}

type routingRecord struct {
	Cascades     []routing.Cascade             `json:"cascades"`
	FixedExits   []routing.FixedExit           `json:"fixed_exits"`
	ServiceLinks []serviceLinkRecord           `json:"service_links"`
	AIPolicy     *routing.AIDomainConfig       `json:"ai_policy"`
	WarpPolicy   map[string]routing.WarpConfig `json:"warp_policy"` // by node ID
	PinSwitches  map[string]string             `json:"pin_switches"`
}

// serviceLinkRecord includes the credentials, which routing.ServiceLink hides from JSON.
// Without them, each restart of the panel would interrupt all cascades with new keys.
type serviceLinkRecord struct {
	ExitNodeID string `json:"exit_node_id"`
	Port       int    `json:"port"`
	ServerName string `json:"server_name"`
	PublicKey  string `json:"public_key"`
	ShortID    string `json:"short_id"`
	PrivateKey string `json:"private_key"`
	UUID       string `json:"uuid"`
}

type shaperRecord struct {
	SpeedTiers []shaper.SpeedTier `json:"speed_tiers"`
}

type billingRecord struct {
	Plans         []billing.Plan        `json:"plans"`
	LedgerEntries []billing.LedgerEntry `json:"ledger_entries"` // oldest first
	ServerCosts   []billing.ServerCost  `json:"server_costs"`   // missing in files of older versions, as is the kind of each
	// Credits and FreePlanClaims keep a restart from granting either a second time.
	Credits        map[string]time.Time `json:"credits"` // by user ID
	FreePlanClaims []int64              `json:"free_plan_claims"`
	FreeRequests   []FreePlanRequest    `json:"free_requests"` // oldest first; missing in older files
	// PendingPayments and Hosters are missing in older files. Hosters contains credentials.
	PendingPayments []PendingPayment          `json:"pending_payments,omitempty"`
	Hosters         []billing.HosterConnector `json:"hosters,omitempty"`
	Settings        BillingSettings           `json:"settings"`
	// TrafficPeriod is the month of the current counters. Without it, a panel that was off at
	// the end of a month would miss the reset.
	TrafficPeriod string                    `json:"traffic_period"`
	Downgraded    map[string]downgradedUser `json:"downgraded"`
	// ReferralSettings is missing in files of older versions, which then get the defaults.
	ReferralSettings *billing.ReferralSettings `json:"referral_settings"`
	ReferralEvents   []billing.ReferralEvent   `json:"referral_events"` // oldest first, bounded
}

type inviteRecord struct {
	Code      string    `json:"code"`
	InviterID string    `json:"inviter_id"`
	ExpiresAt time.Time `json:"expires_at"`
	ClaimedBy int64     `json:"claimed_by,omitempty"` // see claimInvite
}

type announcedRecord struct {
	Expired     bool  `json:"expired"`
	Limited     bool  `json:"limited"`
	RemindedFor int64 `json:"reminded_for,omitempty"`
}

type webhookRecord struct {
	ID     string           `json:"id"`
	URL    string           `json:"url"`
	Events []webhooks.Event `json:"events"`
	Secret string           `json:"secret"`
}

// OpenState loads the state file and stores all later changes. It must be called on a new
// store, before anything else uses the store, the hub or the dispatcher.
//
// A missing file means a first start: the defaults are kept and written at once, so that an
// unusable directory is noticed now. A damaged file is an error. Starting empty instead
// would replace all data with the first change.
//
// A state without squads gets the default ones, also if it is from an older version.
func (s *MemoryStore) OpenState(opts StateOptions) error {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	p := &persistence{opts: opts}
	if opts.Dir == "" {
		s.persist = p // describes the other components for MarshalState, but never writes
		s.seedDefaultSquads()
		return nil
	}
	if err := os.MkdirAll(opts.Dir, 0o700); err != nil {
		return fmt.Errorf("data directory: %w", err)
	}
	p.path = filepath.Join(opts.Dir, stateFile)
	data, err := os.ReadFile(p.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		s.seedDefaultSquads() // before the file exists, so that the first write contains them
		s.persist = p
		s.MarkDirty()
		return s.Flush()
	case err != nil:
		return fmt.Errorf("read the state: %w", err)
	}
	doc, err := decodeState(data)
	if err == nil {
		err = s.restore(doc)
	}
	if err == nil && opts.Nodes != nil {
		err = opts.Nodes.Restore(doc.Nodes)
	}
	if err == nil && opts.Webhooks != nil {
		endpoints := make([]webhooks.WebhookEndpoint, 0, len(doc.Webhooks))
		for _, w := range doc.Webhooks {
			endpoints = append(endpoints, webhooks.WebhookEndpoint(w))
		}
		err = opts.Webhooks.Restore(endpoints)
	}
	if err != nil {
		return fmt.Errorf("the state file %s cannot be used: %w. It was not changed; replace it with a verified "+
			"file from the backups directory, or move it away to start empty", p.path, err)
	}
	// Loading counts as changes too, but the file already contains them.
	s.persist, p.saved, s.touched = p, s.revision.Load(), false
	if doc.Paths == nil {
		s.MarkDirty() // stores the paths of the environment, so that they stay when it changes
	}
	s.seedDefaultSquads()
	return s.checkDecoySite()
}

// CheckState reports whether OpenState could load a document. It is a check for backups.
func CheckState(data []byte) error {
	doc, err := decodeState(data)
	if err != nil {
		return err
	}
	return NewMemoryStore().restore(doc)
}

func decodeState(data []byte) (*stateDocument, error) {
	// The version comes first: a later format may not fit into the types of this one.
	var header struct {
		SchemaVersion int             `json:"schema_version"`
		SubSettings   json.RawMessage `json:"sub_settings"`
	}
	if err := json.Unmarshal(data, &header); err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}
	if header.SchemaVersion != backup.StateSchemaVersion {
		return nil, fmt.Errorf("schema_version is %d, but this panel needs %d", header.SchemaVersion, backup.StateSchemaVersion)
	}
	doc := &stateDocument{}
	if header.SubSettings != nil { // or the check below could not see that they are missing
		defaults := SubSettings{}.withAllFormats()
		doc.SubSettings = &defaults
	}
	if err := json.Unmarshal(data, doc); err != nil {
		return nil, fmt.Errorf("invalid content: %w", err)
	}
	if doc.SubSettings == nil || doc.Routing.AIPolicy == nil || doc.Users == nil || doc.Hosts == nil || doc.Nodes == nil {
		return nil, errors.New("the content is incomplete")
	}
	return doc, nil
}

// restore fills a new store from a document.
func (s *MemoryStore) restore(doc *stateDocument) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.users)+len(s.hosts)+len(s.squads)+len(s.audit) > 0 {
		return errors.New("the store is already in use")
	}
	seen := make(map[string]bool, len(doc.Users))
	for _, u := range doc.Users {
		// Tokens and IDs select an account, so a duplicate could show one user the
		// subscription of another.
		if u.ID == "" || u.SubToken == "" || seen["id:"+u.ID] || seen["token:"+u.SubToken] {
			return fmt.Errorf("user %q has an empty or duplicate id or sub_token", u.ID)
		}
		seen["id:"+u.ID], seen["token:"+u.SubToken] = true, true
		s.insertUser(&u)
	}
	for _, r := range doc.Squads {
		s.squads = append(s.squads, restoredSquad(r))
	}
	for _, h := range doc.Hosts {
		// The same rule as in insertHost: it must hold for every host, no matter its origin.
		if h.ID == "" || h.IsWhitelistRelay && !protocol.IsFQDN(h.Domain) {
			return fmt.Errorf("host %q has no id, or is an allowlist relay without an FQDN", h.ID)
		}
		if h.IsWhitelistRelay && h.IsTransitRelay {
			return fmt.Errorf("host %q: %w", h.ID, errTwoRelayKinds)
		}
		policy, err := h.AccessPolicy.Normalize() // missing in older files
		if err != nil {
			return fmt.Errorf("host %q: %w", h.ID, err)
		}
		h.AccessPolicy = policy
		s.hosts = append(s.hosts, Host(h))
	}
	if err := s.restoreAdmins(doc.Admins); err != nil {
		return err
	}
	if t := doc.TechAccount; t != nil {
		if t.ID == "" || !uuidPattern.MatchString(t.VLESSUUID) {
			return errors.New("tech_account is invalid")
		}
		s.techAccount = t
	}
	for _, m := range doc.Masters {
		if m.ID == "" || m.Name == "" {
			return errors.New("a master has no id or name")
		}
	}
	s.masters, s.localPriority = doc.Masters, doc.LocalMasterPriority
	s.presets, s.settings = doc.RoutingPresets, doc.SubSettings.withDefaults()

	s.cascades, s.fixedExits, s.aiDomains = doc.Routing.Cascades, doc.Routing.FixedExits, *doc.Routing.AIPolicy
	for i := range s.cascades {
		s.cascades[i].Links = nil // see MemoryStore.cascades
	}
	for _, link := range doc.Routing.ServiceLinks {
		s.serviceLinks[link.ExitNodeID] = routing.ServiceLink(link)
	}
	maps.Copy(s.warp, doc.Routing.WarpPolicy)
	maps.Copy(s.pinSwitches, doc.Routing.PinSwitches)
	s.speedTiers = doc.Shaper.SpeedTiers
	s.homeNetworks, s.accessRules = doc.HomeNetworks, doc.HomeAccessRules

	if err := s.ledger.Restore(doc.Billing.Plans, doc.Billing.LedgerEntries); err != nil {
		return err
	}
	if err := s.ledger.RestoreServers(doc.Billing.ServerCosts); err != nil {
		return err
	}
	if err := s.ledger.RestoreHosters(doc.Billing.Hosters); err != nil {
		return err
	}
	s.credit.Restore(doc.Billing.Credits)
	s.freePlans.Restore(doc.Billing.FreePlanClaims)
	if err := s.traffic.Restore(doc.TrafficHistory); err != nil {
		return err
	}
	settings, err := doc.Billing.Settings.normalize()
	if err != nil { // guessing could open the free plan to everybody
		return fmt.Errorf("billing settings: %w", err)
	}
	s.billingSettings, s.trafficPeriod = settings, doc.Billing.TrafficPeriod
	for _, r := range doc.Billing.FreeRequests {
		if r.ID == "" || r.TelegramID <= 0 || !slices.Contains([]string{RequestPending, RequestApproved, RequestRejected}, r.Status) {
			return fmt.Errorf("free plan request %q is invalid", r.ID)
		}
	}
	s.freeRequests = doc.Billing.FreeRequests
	for _, p := range doc.Billing.PendingPayments {
		if p.ID == "" || (p.UserID == "") == (p.TelegramID == 0) {
			return fmt.Errorf("pending payment %q is invalid", p.ID)
		}
	}
	s.pendingPayments = doc.Billing.PendingPayments
	if doc.TelegramBot != nil {
		settings, err := doc.TelegramBot.Settings.normalize()
		if err != nil {
			return fmt.Errorf("telegram_bot: %w", err)
		}
		s.telegram = settings
		maps.Copy(s.telegramLangs, doc.TelegramBot.UserLanguages)
	}
	maps.Copy(s.downgraded, doc.Billing.Downgraded)
	if doc.Billing.ReferralSettings != nil {
		referrals, err := doc.Billing.ReferralSettings.Normalize()
		if err != nil {
			return fmt.Errorf("referral settings: %w", err)
		}
		s.referrals = referrals
	}
	s.referralEvents = doc.Billing.ReferralEvents
	for i := range s.referralEvents {
		if s.referralEvents[i].Depth == 0 { // from a version that rewarded direct referrers only
			s.referralEvents[i].Depth = 1
		}
	}
	if doc.Alerts != nil { // missing in files of older versions
		config, err := doc.Alerts.Normalize()
		if err != nil {
			return fmt.Errorf("alerts: %w", err)
		}
		s.alertConfig = config
	}
	if doc.EdgeProxy != nil {
		settings, err := doc.EdgeProxy.Normalize()
		if err != nil {
			return fmt.Errorf("edge_proxy: %w", err)
		}
		s.edgeProxy = settings
	} else {
		// The file is from an older version. The default is meant for new nodes: existing ones
		// have clients with their current ports, so an update must not move them.
		for _, n := range doc.Nodes {
			s.edgeProxy.NodeOverrides[n.ID] = false
		}
	}
	if doc.Paths != nil {
		paths, err := doc.Paths.normalize()
		if err != nil { // the default could publish a panel that is meant to be hidden
			return fmt.Errorf("paths: %w", err)
		}
		s.paths = paths
	}
	if doc.DNSProvisioning != nil { // missing in files of older versions
		settings, err := doc.DNSProvisioning.Normalize()
		if err != nil {
			return fmt.Errorf("dns_provisioning: %w", err)
		}
		s.dnsSettings = settings
	}
	if doc.DecoySite != nil {
		if !doc.DecoySite.valid() {
			return errors.New("decoy_site is invalid")
		}
		s.decoySite = doc.DecoySite
	}
	for _, inv := range doc.Invites {
		s.invites[inv.Code] = invite{inviterID: inv.InviterID, expiresAt: inv.ExpiresAt, claimedBy: inv.ClaimedBy}
	}
	for id, state := range doc.Announced {
		s.announced[id] = announced{expired: state.Expired, limited: state.Limited, remindedFor: state.RemindedFor}
	}
	for username, secret := range doc.AdminTOTP {
		// Ignoring a damaged secret would silently turn the second factor off.
		if err := auth.ValidateTOTPSecret(secret); err != nil {
			return fmt.Errorf("admin_totp of %q: %w", username, err)
		}
		s.totpSecrets[username] = secret
	}
	s.audit = doc.AuditLogs
	if n := len(s.audit); n > 0 {
		s.auditID = s.audit[n-1].ID // IDs continue, as clients sort by them
	}
	return nil
}

// MarshalState returns the current state as a document for state.json, which is also the
// content of a backup. The result contains credentials.
func (s *MemoryStore) MarshalState() ([]byte, error) {
	return json.Marshal(s.stateDocument()) // slow, therefore without any lock
}

// stateDocument collects the current state of the store and the components next to it.
func (s *MemoryStore) stateDocument() stateDocument {
	opts := StateOptions{}
	if s.persist != nil {
		opts = s.persist.opts
	}
	doc := stateDocument{
		SchemaVersion: backup.StateSchemaVersion, Nodes: []nodecontrol.NodeRecord{},
		Webhooks: []webhookRecord{}, Certificates: []acme.Certificate{},
	}
	if opts.Certificates != nil {
		doc.Certificates = opts.Certificates.List()
	}
	if opts.Proxy != nil {
		config := opts.Proxy.GetRedacted()
		doc.ProxyConfig = &config
	}
	if opts.Webhooks != nil {
		for _, e := range opts.Webhooks.Export() {
			doc.Webhooks = append(doc.Webhooks, webhookRecord(e))
		}
	}
	if opts.Nodes != nil {
		// Under both locks: the traffic of the users and the watermarks of the nodes must
		// match, or reports would be lost or counted twice after a restart.
		opts.Nodes.Export(func(nodes []nodecontrol.NodeRecord) {
			doc.Nodes = nodes
			s.collect(&doc)
		})
	} else {
		s.collect(&doc)
	}
	return doc
}

// collect copies the store into the document. Everything that is ever modified in place is
// cloned, because the document is encoded after the lock is released.
func (s *MemoryStore) collect(doc *stateDocument) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	doc.SavedAt = s.now().UTC()
	doc.Users = make([]User, 0, len(s.users)) // the lists are never null in JSON
	for _, u := range s.users {
		doc.Users = append(doc.Users, *u) // the stored status, not the effective one
	}
	doc.Squads = make([]squadRecord, 0, len(s.squads))
	for _, squad := range s.squads {
		doc.Squads = append(doc.Squads, newSquadRecord(squad))
	}
	doc.Hosts = make([]hostRecord, 0, len(s.hosts))
	for _, h := range s.hosts {
		doc.Hosts = append(doc.Hosts, hostRecord(h))
	}
	settings, ai := s.settings, s.aiDomains
	doc.RoutingPresets, doc.SubSettings = append([]RoutingPreset{}, s.presets...), &settings
	doc.Routing = routingRecord{
		Cascades: append([]routing.Cascade{}, s.cascades...), FixedExits: append([]routing.FixedExit{}, s.fixedExits...),
		ServiceLinks: make([]serviceLinkRecord, 0, len(s.serviceLinks)), AIPolicy: &ai, WarpPolicy: maps.Clone(s.warp),
		PinSwitches: maps.Clone(s.pinSwitches),
	}
	for _, link := range s.serviceLinks {
		doc.Routing.ServiceLinks = append(doc.Routing.ServiceLinks, serviceLinkRecord(link))
	}
	slices.SortFunc(doc.Routing.ServiceLinks, func(a, b serviceLinkRecord) int { return strings.Compare(a.ExitNodeID, b.ExitNodeID) })
	doc.Shaper.SpeedTiers = append([]shaper.SpeedTier{}, s.speedTiers...)
	doc.HomeNetworks = append([]homenet.HomeNetwork{}, s.homeNetworks...)
	doc.HomeAccessRules = append([]homenet.AccessRule{}, s.accessRules...)

	doc.Billing.Plans, doc.Billing.LedgerEntries = s.ledger.Export()
	doc.Billing.ServerCosts = s.ledger.Servers()
	doc.Billing.Credits, doc.Billing.FreePlanClaims = s.credit.Export(), s.freePlans.Export()
	doc.Billing.Settings, doc.Billing.TrafficPeriod = s.billingSettings, s.trafficPeriod
	doc.Billing.FreeRequests = append([]FreePlanRequest{}, s.freeRequests...)
	doc.Billing.PendingPayments, doc.Billing.Hosters = append([]PendingPayment{}, s.pendingPayments...), s.ledger.Hosters()
	doc.TelegramBot = &telegramRecord{Settings: s.telegram, UserLanguages: maps.Clone(s.telegramLangs)}
	doc.Billing.Downgraded = maps.Clone(s.downgraded)
	referrals := s.referrals
	doc.Billing.ReferralSettings, doc.Billing.ReferralEvents = &referrals, append([]billing.ReferralEvent{}, s.referralEvents...)
	config, edge, names, paths := s.alertConfig, s.edgeProxy, s.dnsSettings, s.paths
	doc.Paths = &paths
	doc.EdgeProxy, doc.DNSProvisioning = &edge, &names
	doc.DecoySite = s.decoySite // never changed, only replaced
	doc.TrafficHistory, doc.Alerts = s.traffic.Export(), &config
	doc.Invites = make([]inviteRecord, 0, len(s.invites))
	for code, inv := range s.invites {
		doc.Invites = append(doc.Invites, inviteRecord{Code: code, InviterID: inv.inviterID, ExpiresAt: inv.expiresAt, ClaimedBy: inv.claimedBy})
	}
	doc.Announced = make(map[string]announcedRecord)
	for id, state := range s.announced {
		if state != (announced{}) {
			doc.Announced[id] = announcedRecord{Expired: state.expired, Limited: state.limited, RemindedFor: state.remindedFor}
		}
	}
	doc.AdminTOTP, doc.Admins = maps.Clone(s.totpSecrets), s.adminRecords()
	doc.TechAccount = s.techAccount // never changed, only replaced
	doc.Masters, doc.LocalMasterPriority = slices.Clone(s.masters), s.localPriority
	doc.AuditLogs = append([]AuditEntry{}, s.audit[max(0, len(s.audit)-maxStoredAudit):]...)
}

// MarkDirty notes a change that RunPersistence will store. It takes no lock, so the hub may
// call it while it holds its own.
func (s *MemoryStore) MarkDirty() { s.revision.Add(1) }

// touch notes a change that the next unlock must store. It requires s.mu to be held for
// writing.
func (s *MemoryStore) touch() {
	s.revision.Add(1)
	s.touched = true
}

// unlock releases s.mu and stores the changes made under it. Operations return only after
// that, so whatever the API has confirmed survives a crash. It must not be used while the
// caller holds the lock of the hub.
func (s *MemoryStore) unlock() {
	touched, revision := s.touched, s.revision.Load()
	s.touched = false
	s.mu.Unlock()
	if touched {
		_ = s.flush(revision) // logged there and repeated by RunPersistence
	}
}

// unlockDeferred releases s.mu and leaves storing to RunPersistence. It is meant for changes
// that anonymous clients can cause: each of them must not cost a disk write.
func (s *MemoryStore) unlockDeferred() {
	s.touched = false
	s.mu.Unlock()
}

// Flush stores all changes that are not in the file yet.
func (s *MemoryStore) Flush() error { return s.flush(s.revision.Load()) }

// flush makes sure that the file contains at least the given revision.
func (s *MemoryStore) flush(revision uint64) error {
	p := s.persist
	if p == nil || p.path == "" {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.saved >= revision {
		return nil // included in the write of somebody else
	}
	// Read before collecting: a change in between is then stored twice instead of missed.
	current := s.revision.Load()
	data, err := s.MarshalState()
	if err == nil {
		err = atomicfile.Write(p.path, data, 0o600)
	}
	if err != nil {
		if !p.failing { // once, and not again with every attempt
			p.opts.Logger.Error("the state cannot be stored, recent changes will be lost on a restart", "error", err)
		}
		p.failing = true
		return fmt.Errorf("store the state: %w", err)
	}
	if p.failing {
		p.opts.Logger.Info("the state is stored again")
	}
	p.saved, p.failing = current, false
	return nil
}

// RunPersistence stores deferred changes and repeats failed writes until ctx ends. The
// caller must call Flush once more after the last request.
func (s *MemoryStore) RunPersistence(ctx context.Context) {
	ticker := time.NewTicker(flushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			_ = s.Flush() // logged there
		case <-ctx.Done():
			return
		}
	}
}
