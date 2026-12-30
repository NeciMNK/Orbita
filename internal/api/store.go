package api

// This file holds the in-memory state behind the handlers. Every change is
// written to the audit log under the same lock, so neither can exist alone.

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NeciMNK/orbita/internal/ports"
	"github.com/NeciMNK/orbita/internal/protocol"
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
}

// Host holds the host fields needed for relay management.
type Host struct {
	ID               string
	Domain           string
	IsWhitelistRelay bool
	DNSProvider      string
	DNSZoneID        string
	DNSRecordID      string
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

// MemoryStore keeps all state in memory and is safe for concurrent use. Its
// contents are lost on restart; PostgreSQL replaces it in a later phase.
type MemoryStore struct {
	now func() time.Time

	mu       sync.RWMutex // guards all fields below
	admins   []*admin
	users    []*User // in creation order; ExpireAt pointees are never mutated
	squads   map[string]map[string]bool
	hosts    map[string]Host
	presets  []RoutingPreset
	settings SubSettings
	audit    []AuditEntry // oldest first
	auditID  int64        // ID of the newest entry
}

var _ ports.CacheInvalidator = (*MemoryStore)(nil)

// NewMemoryStore returns an empty store with the default subscription settings
// from migrations/00001_init.sql.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		now:    time.Now,
		squads: make(map[string]map[string]bool),
		hosts:  make(map[string]Host),
		settings: SubSettings{
			ProfileTitle:        "Orbita VPN",
			UpdateIntervalHours: 1,
			ShuffleEnabled:      true,
			DataVersion:         1,
		},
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

// snapshot returns a copy of u in which a lapsed expiry is visible as status
// "expired", even when no background job has updated the stored status yet.
func (s *MemoryStore) snapshot(u *User) User {
	out := *u
	if out.Status == StatusActive && out.ExpireAt != nil && !out.ExpireAt.After(s.now()) {
		out.Status = StatusExpired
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
	defer s.mu.Unlock()
	if slices.ContainsFunc(s.users, func(other *User) bool { return other.Username == in.Username }) {
		return User{}, fmt.Errorf("username %w", errConflict)
	}
	if in.ExpireDays > 0 {
		expireAt := addDays(s.now(), in.ExpireDays)
		u.ExpireAt = &expireAt
	}
	s.users = append(s.users, u)
	s.record("user.create", "user", u.ID, actor, map[string]any{"username": u.Username})
	return s.snapshot(u), nil
}

// extend requires s.mu to be held for writing. As in the ExtendUserExpiry
// query, days count from the current expiry when it lies in the future and from
// now otherwise. The status then follows the new expiry; disabled and limited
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
		if expireAt.After(now) {
			u.Status = StatusActive
		} else {
			u.Status = StatusExpired
		}
	}
}

// ExtendUser shifts the expiry of one user by a number of days.
func (s *MemoryStore) ExtendUser(id string, days int, actor Actor) (User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.find(id)
	if u == nil {
		return User{}, fmt.Errorf("user %w", errNotFound)
	}
	s.extend(u, days)
	s.record("user.extend", "user", id, actor, map[string]any{"days": days})
	return s.snapshot(u), nil
}

// BulkExtend shifts the expiry of all users in a squad and returns their number.
func (s *MemoryStore) BulkExtend(squadID string, days int, actor Actor) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	members, ok := s.squads[squadID]
	if !ok {
		return 0, fmt.Errorf("squad %w", errNotFound)
	}
	updated := 0
	for _, u := range s.users {
		if members[u.ID] {
			s.extend(u, days)
			updated++
		}
	}
	s.record("user.bulk_extend", "squad", squadID, actor, map[string]any{"days": days, "updated": updated})
	return updated, nil
}

// AddSquad creates a squad with the given existing users and returns its ID.
func (s *MemoryStore) AddSquad(userIDs ...string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	members := make(map[string]bool, len(userIDs))
	for _, id := range userIDs {
		if s.find(id) == nil {
			return "", fmt.Errorf("user %w", errNotFound)
		}
		members[id] = true
	}
	id := newUUID()
	s.squads[id] = members
	return id, nil
}

// AddHost stores a host under a new ID, which it returns.
func (s *MemoryStore) AddHost(h Host) (string, error) {
	if h.IsWhitelistRelay && !protocol.IsFQDN(h.Domain) {
		return "", errors.New("allowlist relay domain must be an FQDN")
	}
	h.ID = newUUID()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hosts[h.ID] = h
	return h.ID, nil
}

// Host returns a host by ID.
func (s *MemoryStore) Host(id string) (Host, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	h, ok := s.hosts[id]
	if !ok {
		return Host{}, fmt.Errorf("host %w", errNotFound)
	}
	return h, nil
}

// RecordRelaySwap writes the audit entry for a completed DNS change and bumps
// the data version in one step.
func (s *MemoryStore) RecordRelaySwap(hostID string, newIP netip.Addr, actor Actor) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.record("host.swap_relay_ip", "host", hostID, actor, map[string]any{"new_ip": newIP.String()})
	s.settings.DataVersion++
}

// BumpDataVersion implements ports.CacheInvalidator.
func (s *MemoryStore) BumpDataVersion(context.Context) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settings.DataVersion++
	return s.settings.DataVersion, nil
}

// SubSettings returns the global subscription settings.
func (s *MemoryStore) SubSettings() SubSettings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.settings
}

// AddRoutingPreset stores a preset under a new ID, which it returns.
func (s *MemoryStore) AddRoutingPreset(p RoutingPreset) string {
	p.ID = newUUID()
	p.CustomDirectDomains = append([]string{}, p.CustomDirectDomains...) // never null in JSON
	s.mu.Lock()
	defer s.mu.Unlock()
	s.presets = append(s.presets, p)
	return p.ID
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
