package api

// This file holds the in-memory state behind the handlers. Every change is
// written to the audit log under the same lock, so neither can exist alone.
// Methods that change something release the lock with unlock, which also stores
// the change; see persist.go.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/NeciMNK/orbita/internal/access"
	"github.com/NeciMNK/orbita/internal/alerts"
	"github.com/NeciMNK/orbita/internal/billing"
	"github.com/NeciMNK/orbita/internal/dns"
	"github.com/NeciMNK/orbita/internal/edgeproxy"
	"github.com/NeciMNK/orbita/internal/homenet"
	"github.com/NeciMNK/orbita/internal/ports"
	"github.com/NeciMNK/orbita/internal/protocol"
	"github.com/NeciMNK/orbita/internal/routing"
	"github.com/NeciMNK/orbita/internal/shaper"
	"github.com/NeciMNK/orbita/internal/subserver"
	"github.com/NeciMNK/orbita/internal/tgbot"
	"github.com/NeciMNK/orbita/internal/webhooks"
)

var (
	errNotFound = errors.New("not found")
	errConflict = errors.New("already exists")
)

// UserStatus is the lifecycle state of a VPN user.
type UserStatus string

// User states.
const (
	StatusActive   UserStatus = "active"
	StatusDisabled UserStatus = "disabled"
	StatusExpired  UserStatus = "expired"
	StatusLimited  UserStatus = "limited"
)

// User is the User schema of api/openapi.yaml.
type User struct {
	ID                string     `json:"id"`
	Username          string     `json:"username"`
	VLESSUUID         string     `json:"vless_uuid"`
	SubToken          string     `json:"sub_token"`
	Status            UserStatus `json:"status"`
	ExpireAt          *time.Time `json:"expire_at"` // nil means never
	TrafficLimitBytes int64      `json:"traffic_limit_bytes"`
	TrafficUsedBytes  int64      `json:"traffic_used_bytes"`
	IsFreePlan        bool       `json:"is_free_plan"`
	IsTrusted         bool       `json:"is_trusted"`
	IsFriend          bool       `json:"is_friend"`
	IsNonPaying       bool       `json:"is_non_paying"`
	GraceDays         int        `json:"grace_days"`
	TelegramID        int64      `json:"telegram_id,omitempty"` // 0 means not linked

	// TrafficUploadBytes and TrafficDownloadBytes split TrafficUsedBytes. Their sum is lower
	// for imported users, of whom only the total is known.
	TrafficUploadBytes   int64  `json:"traffic_upload_bytes"`
	TrafficDownloadBytes int64  `json:"traffic_download_bytes"`
	PlanID               string `json:"plan_id"`       // empty means none; see payments.go
	SpeedTierID          string `json:"speed_tier_id"` // in addition to the plan, for a surcharge
	// SpeedTierFromFreePlan is true while SpeedTierID belongs to the free plan. The tier then ends
	// with that plan, see paidTier; one that an admin has chosen stays.
	SpeedTierFromFreePlan bool `json:"speed_tier_from_free_plan,omitempty"`
	// RemindDaysBefore is how early the Telegram bot reminds of a payment: 0 means never, nil
	// means the default of BillingSettings.
	RemindDaysBefore *int `json:"remind_days_before"`
	// CreditCents is a paid verification deposit or a referral reward that the next paid purchase
	// uses up; see CreatePayment and award. It has nothing to do with the "pay later" credit of the Telegram bot.
	CreditCents    int64  `json:"credit_cents"`
	CreditCurrency string `json:"credit_currency,omitempty"` // empty if there is no credit

	// ReferredByUserID is the user whose invite code created this account; see referrals.go.
	ReferredByUserID string `json:"referred_by_user_id,omitempty"`
	// ReferralEarnedCents is the sum of all rewards ever granted, also those used up since. Its
	// currency is that of the referral settings.
	ReferralEarnedCents int64 `json:"referral_earned_cents,omitempty"`

	Comment string `json:"comment"` // of the admins; the user never sees it
	// IPLimit and HWIDLimit are how many addresses and devices may use the account at once; 0 means
	// any number. They are only stored so far, as nodes do not report addresses or devices.
	IPLimit   int `json:"ip_limit"`
	HWIDLimit int `json:"hwid_limit"`
	// The lists below are never nil. They are replaced as a whole and never changed.

	// BoundHostIDs adds to the bound hosts of the groups; see boundHosts.
	BoundHostIDs []string `json:"bound_host_ids"`
	// ExternalLinks are proxy URIs that are appended to the URI subscription of the user.
	ExternalLinks []string `json:"external_links"`
	// ExternalSubURLs are subscriptions at other providers. They are only noted for admins: the
	// panel does not fetch them.
	ExternalSubURLs []string `json:"external_sub_urls"`
}

// withDefaults replaces nil lists, which are missing in older state files.
func (u User) withDefaults() User {
	for _, list := range []*[]string{&u.BoundHostIDs, &u.ExternalLinks, &u.ExternalSubURLs} {
		if *list == nil {
			*list = []string{}
		}
	}
	return u
}

// NewUser holds the parameters for creating a user.
type NewUser struct {
	Username          string
	ExpireDays        int // 0 means never
	TrafficLimitBytes int64
	IsFreePlan        bool
}

// RoutingPreset is the RoutingPreset schema of api/openapi.yaml.
type RoutingPreset struct {
	ID                  string   `json:"id"`
	Name                string   `json:"name"`
	BlockQUICUDP443     bool     `json:"block_quic_udp443"`
	DirectLocalDefault  bool     `json:"direct_local_default"`
	RegionalProfile     string   `json:"regional_profile"`
	CustomDirectDomains []string `json:"custom_direct_domains"`
	BittorrentDirect    bool     `json:"bittorrent_direct"`
}

// SubSettings is the SubSettings schema of api/openapi.yaml.
type SubSettings struct {
	ProfileTitle        string `json:"profile_title"`
	AnnounceText        string `json:"announce_text"`
	SupportURL          string `json:"support_url"`
	WebPageURL          string `json:"web_page_url"`
	UpdateIntervalHours int    `json:"update_interval_hours"`
	ShuffleEnabled      bool   `json:"shuffle_enabled"`
	DataVersion         int64  `json:"data_version"`
	// TLSCertPath and TLSKeyPath are the files that the subscription server uses for HTTPS.
	// They are empty until a certificate is issued with apply_to_sub; see subtls.go.
	TLSCertPath string `json:"tls_cert_path"`
	TLSKeyPath  string `json:"tls_key_path"`
	// PerAppMode ("off", "exclude" or "include") and PerAppPackages choose which Android apps
	// use the tunnel. The slice is replaced as a whole and never changed.
	PerAppMode     string   `json:"per_app_mode"`
	PerAppPackages []string `json:"per_app_packages"`
	// The formats that the subscription server offers. EnableJSON covers Xray and Sing-box.
	EnableURI   bool `json:"enable_uri"`
	EnableJSON  bool `json:"enable_json"`
	EnableClash bool `json:"enable_clash"`
	EnableHTML  bool `json:"enable_html"`
}

// withAllFormats switches all formats on. It is the base for decoding a state file, so that one of
// an older version, which lacks the switches, does not turn everything off.
func (s SubSettings) withAllFormats() SubSettings {
	s.EnableURI, s.EnableJSON, s.EnableClash, s.EnableHTML = true, true, true, true
	return s
}

// withDefaults fills in what older state files do not contain.
func (s SubSettings) withDefaults() SubSettings {
	if s.UpdateIntervalHours < 1 {
		s.UpdateIntervalHours = defaultUpdateIntervalHours
	}
	if s.PerAppMode == "" {
		s.PerAppMode = string(subserver.PerAppOff)
	}
	if s.PerAppPackages == nil {
		s.PerAppPackages = []string{} // never null in JSON
	}
	return s
}

// Host is a client-facing endpoint. It is never encoded directly, because Inbound
// contains the Reality private key; see newHostInfo for the public form.
type Host struct {
	ID               string
	Name             string
	Domain           string
	Port             int
	Weight           int
	IsWhitelistRelay bool
	// IsTransitRelay marks a permanent transit relay, which clients prefer to direct hosts.
	// It excludes IsWhitelistRelay.
	IsTransitRelay bool
	RelayNodeID    string // node that runs the relay; relays only, optional for transit
	// DecoyHostID is a direct host; relays only, may be empty. An allowlist relay is used after
	// it, a transit relay before it.
	DecoyHostID string
	DNSProvider string
	DNSZoneID   string
	DNSRecordID string
	Enabled     bool
	// StandbyDomains are replacements in case Domain itself gets blocked; relays only.
	// The slice is never changed after creation, so copies of the host may share it.
	StandbyDomains []string
	// Inbound terminates the connection. For a relay it is the exit inbound. It is
	// stored with the host until inbounds become a resource of their own.
	Inbound protocol.Inbound
	// AccessPolicy limits who may use the host, in addition to the policies of its nodes.
	AccessPolicy access.Policy
}

// Squad is a group of users who share a routing preset.
type Squad struct {
	ID              string
	Name            string
	RoutingPresetID string // empty means the default policy
	IsDefaultFree   bool   // marks the squad meant for free-plan users
	IsSystem        bool   // created by the panel itself; informative
	SquadPolicy
	// GuaranteedMbps and FloatingCapMbps limit all members together; a cap of 0 means no
	// limit. See shaper.GroupSpeedLimit.
	GuaranteedMbps  int
	FloatingCapMbps int
	// BoundHostIDs are the hosts that members get, never nil; see boundHosts. The slice is replaced
	// as a whole and never changed.
	BoundHostIDs []string

	members map[string]bool // user IDs
}

// Actor identifies who performed an operation, for the audit log.
type Actor struct {
	AdminID  string // empty for anonymous requests, such as failed logins
	Username string
	IP       string
}

// AuditEntry is the AuditEntry schema of api/openapi.yaml. Payloads must never
// contain credentials, because operators can read them.
type AuditEntry struct {
	ID            int64          `json:"id"`
	AdminID       string         `json:"admin_id"`
	AdminUsername string         `json:"admin_username"`
	Action        string         `json:"action"`
	ResourceType  string         `json:"resource_type"`
	ResourceID    string         `json:"resource_id"`
	Payload       map[string]any `json:"payload"`
	IPAddress     string         `json:"ip_address"`
	CreatedAt     time.Time      `json:"created_at"`
}

// maxAuditEntries bounds the memory used by the log, since failed logins let
// anonymous clients add entries. The oldest entries are dropped first.
const maxAuditEntries = 10_000

// MemoryStore keeps all state in memory and is safe for concurrent use. With
// OpenState it also survives restarts; PostgreSQL replaces it in a later phase.
type MemoryStore struct {
	now func() time.Time

	persist  *persistence  // nil without OpenState; never changed afterwards
	revision atomic.Uint64 // counts the changes of everything in the state file

	// decoyMu keeps the archive of the decoy site and its description equal. It is taken before mu.
	decoyMu sync.RWMutex

	mu      sync.RWMutex // guards all fields below
	touched bool         // whether the current holder of mu has changed something; see touch
	admins  []*admin
	// totpSecrets holds the second factors enabled in the panel, totpPending those that wait for
	// their first code. Both are by username and contain credentials; see totp.go.
	totpSecrets map[string]string
	totpPending map[string]pendingTOTP

	// techAccount is the account of the egress bridge, or nil while the bridge is off. It is kept
	// apart from users, so that no list, limit, bill or report can contain it by mistake.
	techAccount *internalAccount

	users    []*User                     // in creation order; ExpireAt pointees are never mutated
	byToken  map[[sha256.Size]byte]*User // the same users by hashed SubToken
	squads   []*Squad                    // in creation order
	hosts    []Host                      // in creation order
	presets  []RoutingPreset
	settings SubSettings
	audit    []AuditEntry // oldest first
	auditID  int64        // ID of the newest entry

	cascades     []routing.Cascade              // Links is unset; see serviceLinks
	fixedExits   []routing.FixedExit            // in creation order
	downNodes    map[string]bool                // nodes that are offline; see SetDownNodes
	pinSwitches  map[string]string              // user ID -> node whose AI pin the user left for now
	serviceLinks map[string]routing.ServiceLink // by exit node ID; contains private keys
	aiDomains    routing.AIDomainConfig
	warp         map[string]routing.WarpConfig // by node ID; contains private keys
	speedTiers   []shaper.SpeedTier

	paths PathSettings // base paths of the panel and the subscriptions; see paths.go

	edgeProxy     edgeproxy.Settings // replaced as a whole, so copies may share it
	edgeNodes     map[string]bool    // nodes that are served by Nginx; see SetEdgeNodes
	edgeUpstreams edgeUpstreams      // never changed after SetEdgeUpstreams

	dnsSettings dns.Settings // contains the API token; see dns_provisioning.go
	decoySite   *DecoySite   // describes the uploaded archive, or nil; replaced as a whole

	masters       []masterRecord // without this panel, in creation order; see masters.go
	localPriority *int           // priority of this panel set in the UI; nil means as configured

	homeNetworks []homenet.HomeNetwork // in creation order; contains credentials
	accessRules  []homenet.AccessRule  // in creation order

	// The billing types have leaf locks of their own. Changing them with mu held keeps a
	// booking and its audit entry together.
	ledger    billing.Ledger
	credit    billing.CreditPolicy
	freePlans billing.FreePlanGuard
	traffic   billing.TrafficHistory
	// trafficPeriod is the month in which the current counters began. It is empty until
	// rollTraffic runs for the first time.
	trafficPeriod   string
	billingSettings BillingSettings
	freeRequests    []FreePlanRequest           // in creation order; see free_gate.go
	pendingPayments []PendingPayment            // in creation order; see pending_payments.go
	onPending       func(tgbot.PendingApproval) // nil until RunPendingNotices; called with mu held, must not block
	telegram        TelegramSettings            // replaced as a whole, so copies may share it; see telegram_settings.go
	onTelegram      func(TelegramSettings)      // nil until OnTelegramSettings; called with mu held, must not use the store
	telegramLangs   map[int64]string            // chosen language by Telegram ID
	referrals       billing.ReferralSettings    // replaced as a whole, so copies may share it
	referralEvents  []billing.ReferralEvent     // oldest first, bounded; entries never change
	downgraded      map[string]downgradedUser   // by user ID; see downgrade
	alertConfig     alerts.Config               // replaced as a whole, so copies may share it
	invites         map[string]invite           // by code

	publish   EventSink            // nil until OnEvent is called
	announced map[string]announced // by user ID; see WatchLifecycle
}

var _ ports.CacheInvalidator = (*MemoryStore)(nil)

// NewMemoryStore returns an empty store with the default subscription settings
// from migrations/00001_init.sql.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		now:     time.Now,
		byToken: make(map[[sha256.Size]byte]*User),

		totpSecrets: make(map[string]string),
		totpPending: make(map[string]pendingTOTP),

		settings: SubSettings{
			ProfileTitle:        "Orbita VPN",
			UpdateIntervalHours: defaultUpdateIntervalHours,
			ShuffleEnabled:      true,
			DataVersion:         1,
		}.withDefaults().withAllFormats(),
		billingSettings: BillingSettings{FreePlanGate: GateNone},
		referrals:       billing.DefaultReferralSettings(),
		telegram:        defaultTelegramSettings(),
		telegramLangs:   make(map[int64]string),

		pinSwitches:   make(map[string]string),
		downgraded:    make(map[string]downgradedUser),
		alertConfig:   alerts.DefaultConfig(),
		paths:         defaultPaths(),
		edgeProxy:     edgeproxy.DefaultSettings(),
		dnsSettings:   dns.DefaultSettings(),
		edgeUpstreams: edgeUpstreams{panel: "127.0.0.1:8080", subscription: "127.0.0.1:8081"},
		serviceLinks:  make(map[string]routing.ServiceLink),
		warp:          make(map[string]routing.WarpConfig),
		invites:       make(map[string]invite),
		announced:     make(map[string]announced),
		// Off, but with a useful list, so that enabling it only needs an exit.
		aiDomains: routing.AIDomainConfig{Domains: routing.DefaultAIDomains(), FallbackNodeIDs: []string{}},
	}
}

// maxExpiry is the last instant JSON timestamps can represent (year 9999).
var maxExpiry = time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)

func addDays(t time.Time, days int) time.Time {
	t = t.UTC().AddDate(0, 0, days)
	if t.After(maxExpiry) {
		return maxExpiry
	}
	return t
}

// termOver reports whether the term of a user and the grace days after it have passed. The longer
// of the user's own grace period and that of the groups counts. A free plan has none, since no
// payment is late. It requires s.mu to be held.
func (s *MemoryStore) termOver(u *User) bool {
	now := s.now()
	if u.ExpireAt == nil || u.ExpireAt.After(now) {
		return false
	}
	if u.IsFreePlan {
		return true
	}
	return !now.Before(addDays(*u.ExpireAt, max(u.GraceDays, s.policyFor(u.ID).GraceDays)))
}

// snapshot returns a copy of u in which a lapsed expiry is visible as status
// "expired", even when no background job has updated the stored status yet. During the grace
// days the user stays active, or grace would only delay the downgrade but not the lockout. A group that
// suspends the expiry hides it in both forms; ExpireAt stays, as it applies again after the user
// has left the group. It requires s.mu to be held.
func (s *MemoryStore) snapshot(u *User) User {
	out := *u
	if s.neverExpires(u.ID) {
		if out.Status == StatusExpired {
			out.Status = StatusActive
		}
		return out
	}
	if out.Status == StatusActive && s.termOver(u) {
		out.Status = StatusExpired
	}
	return out
}

// effective is like snapshot but also shows a used-up quota as status "limited". Like a
// lapsed expiry, it takes effect at once and does not wait for a job to update the
// stored status. An expiry that a group suspends is left out, since this is the view of
// everybody but the admins.
func (s *MemoryStore) effective(u *User) User {
	out := s.snapshot(u)
	if s.neverExpires(u.ID) {
		out.ExpireAt = nil
	}
	if out.Status == StatusActive && out.TrafficLimitBytes > 0 && out.TrafficUsedBytes >= out.TrafficLimitBytes {
		out.Status = StatusLimited
	}
	return out
}

// find requires s.mu to be held.
func (s *MemoryStore) find(id string) *User {
	i := slices.IndexFunc(s.users, func(u *User) bool { return u.ID == id })
	if i < 0 {
		return nil
	}
	return s.users[i]
}

// record requires s.mu to be held for writing.
func (s *MemoryStore) record(action, resourceType, resourceID string, actor Actor, payload map[string]any) {
	if payload == nil {
		payload = map[string]any{} // never null in JSON
	}
	s.touch()
	s.auditID++
	if len(s.audit) >= maxAuditEntries {
		s.audit = s.audit[1:] // the next reallocation by append frees the entry
	}
	s.audit = append(s.audit, AuditEntry{
		ID: s.auditID, AdminID: actor.AdminID, AdminUsername: actor.Username,
		Action: action, ResourceType: resourceType, ResourceID: resourceID,
		Payload: payload, IPAddress: actor.IP, CreatedAt: s.now().UTC(),
	})
}

// ListUsers returns all users, newest first.
func (s *MemoryStore) ListUsers() []User {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]User, 0, len(s.users))
	for _, u := range slices.Backward(s.users) {
		out = append(out, s.snapshot(u))
	}
	return out
}

// CreateUser adds an active user with fresh credentials.
func (s *MemoryStore) CreateUser(in NewUser, actor Actor) (User, error) {
	u := &User{
		ID:                newUUID(),
		Username:          in.Username,
		VLESSUUID:         newUUID(),
		SubToken:          newSubToken(),
		Status:            StatusActive,
		TrafficLimitBytes: in.TrafficLimitBytes,
		IsFreePlan:        in.IsFreePlan,
	}
	s.mu.Lock()
	defer s.unlock()
	if slices.ContainsFunc(s.users, func(other *User) bool { return other.Username == in.Username }) {
		return User{}, fmt.Errorf("username %w", errConflict)
	}
	if in.ExpireDays > 0 {
		expireAt := addDays(s.now(), in.ExpireDays)
		u.ExpireAt = &expireAt
	}
	s.insertUser(u)
	s.record("user.create", "user", u.ID, actor, map[string]any{"username": u.Username})
	s.publishUser(webhooks.EventUserCreated, u, nil)
	return s.snapshot(u), nil
}

// insertUser adds a user whose identifiers are known to be unique. It requires s.mu to
// be held for writing.
func (s *MemoryStore) insertUser(u *User) {
	s.touch()
	*u = u.withDefaults()
	s.users = append(s.users, u)
	s.byToken[sha256.Sum256([]byte(u.SubToken))] = u
}

// extend requires s.mu to be held for writing. As in the ExtendUserExpiry
// query, days count from the current expiry when it lies in the future and from
// now otherwise. The visible status then follows the new expiry; disabled and limited
// users keep their status. Users without an expiry stay unlimited.
func (s *MemoryStore) extend(u *User, days int) {
	if u.ExpireAt == nil {
		if u.Status == StatusExpired && days > 0 {
			u.Status = StatusActive
		}
		return
	}
	now := s.now()
	base := now
	if u.ExpireAt.After(now) {
		base = *u.ExpireAt
	}
	expireAt := addDays(base, days)
	u.ExpireAt = &expireAt

	if u.Status == StatusActive || u.Status == StatusExpired {
		// Also if the new expiry has passed: snapshot derives the state "expired", while a stored
		// one would hide the grace days.
		u.Status = StatusActive
	}
}

// ExtendUser shifts the expiry of one user by a number of days. Adding days to a user on the free
// plan starts a paid term; see grantDays.
func (s *MemoryStore) ExtendUser(id string, days int, actor Actor) (User, error) {
	s.mu.Lock()
	defer s.unlock()
	u := s.find(id)
	if u == nil {
		return User{}, fmt.Errorf("user %w", errNotFound)
	}
	s.grantDays(u, days, actor)
	return s.snapshot(u), nil
}

// extendAs extends one user, writes the audit entry under the given action and publishes
// the event. It requires s.mu to be held for writing.
func (s *MemoryStore) extendAs(action string, u *User, days int, actor Actor) {
	s.extend(u, days)
	s.record(action, "user", u.ID, actor, map[string]any{"days": days})
	s.publishUser(webhooks.EventUserExtended, u, map[string]any{"days": days})
}

// BulkExtend shifts the expiry of all users in a squad and returns their number.
func (s *MemoryStore) BulkExtend(squadID string, days int, actor Actor) (int, error) {
	s.mu.Lock()
	defer s.unlock()
	i := slices.IndexFunc(s.squads, func(squad *Squad) bool { return squad.ID == squadID })
	if i < 0 {
		return 0, fmt.Errorf("squad %w", errNotFound)
	}
	updated := 0
	for _, u := range s.users {
		if s.squads[i].members[u.ID] {
			s.extend(u, days)
			s.publishUser(webhooks.EventUserExtended, u, map[string]any{"days": days})
			updated++
		}
	}
	s.record("user.bulk_extend", "squad", squadID, actor, map[string]any{"days": days, "updated": updated})
	return updated, nil
}

// Host returns a host by ID.
func (s *MemoryStore) Host(id string) (Host, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	i := s.hostIndex(id)
	if i < 0 {
		return Host{}, fmt.Errorf("host %w", errNotFound)
	}
	return s.hosts[i], nil
}

// RecordRelaySwap writes the audit entry for a completed DNS change and bumps
// the data version in one step.
func (s *MemoryStore) RecordRelaySwap(hostID string, newIP netip.Addr, actor Actor) {
	s.mu.Lock()
	defer s.unlock()
	s.record("host.swap_relay_ip", "host", hostID, actor, map[string]any{"new_ip": newIP.String()})
	s.settings.DataVersion++
}

// BumpDataVersion implements ports.CacheInvalidator.
func (s *MemoryStore) BumpDataVersion(context.Context) (int64, error) {
	s.mu.Lock()
	defer s.unlock()
	s.touch()
	s.settings.DataVersion++
	return s.settings.DataVersion, nil
}

// SubSettings returns the global subscription settings.
func (s *MemoryStore) SubSettings() SubSettings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.settings
}

// RoutingPresets returns all presets sorted by name.
func (s *MemoryStore) RoutingPresets() []RoutingPreset {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := append([]RoutingPreset{}, s.presets...)
	slices.SortFunc(out, func(a, b RoutingPreset) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// AuditLog returns all audit entries, oldest first.
func (s *MemoryStore) AuditLog() []AuditEntry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Clone(s.audit)
}

// RecentAudit returns up to limit audit entries, newest first.
func (s *MemoryStore) RecentAudit(limit int) []AuditEntry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	// Appending to a non-nil slice keeps an empty log from becoming null in JSON.
	out := append([]AuditEntry{}, s.audit[max(0, len(s.audit)-limit):]...)
	slices.Reverse(out)
	return out
}

// newUUID returns a random (version 4) UUID.
func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails since Go 1.24
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// newSubToken returns a 256-bit URL-safe token.
func newSubToken() string {
	var b [32]byte
	_, _ = rand.Read(b[:]) // never fails since Go 1.24
	return base64.RawURLEncoding.EncodeToString(b[:])
}
