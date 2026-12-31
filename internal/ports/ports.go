// Package ports declares the interfaces through which Orbita's core talks to
// external systems. Every interface is small enough to fake in tests.
package ports

import (
	"context"
	"net/netip"
	"time"
)

// RelayRecordTTL is the DNS TTL in seconds mandated for allowlist relay records.
const RelayRecordTTL = 60

// CacheInvalidator invalidates cached subscriptions, which are keyed by
// sub_settings.data_version.
type CacheInvalidator interface {
	// BumpDataVersion increments the data version and returns the new value.
	BumpDataVersion(ctx context.Context) (int64, error)
}

// ARecord is the desired state of a single DNS A record.
type ARecord struct {
	Provider string
	ZoneID   string
	RecordID string // empty when the record has not been created yet
	Name     string
	IP       netip.Addr
	TTL      int // seconds
	Proxied  bool
}

// DNSProvider manages DNS records at an external provider.
type DNSProvider interface {
	// UpsertARecord returns only once the provider has accepted the record.
	UpsertARecord(ctx context.Context, record ARecord) error
}

// Severity classifies a Notification.
type Severity string

// Notification severities.
const (
	SeverityInfo     Severity = "info"
	SeverityWarning  Severity = "warning"
	SeverityCritical Severity = "critical"
)

// Notification is an operator-facing event such as "relay.down".
type Notification struct {
	Event    string
	Severity Severity
	Message  string
	At       time.Time
}

// Notifier delivers notifications to operators.
type Notifier interface {
	Notify(ctx context.Context, n Notification) error
}

// TrafficTotals holds accumulated byte counters for one user.
type TrafficTotals struct {
	UplinkBytes   int64
	DownlinkBytes int64
}

// TrafficReader reads deduplicated traffic totals.
type TrafficReader interface {
	UserTraffic(ctx context.Context, userID string) (TrafficTotals, error)
}

// NodeMetrics exposes node load and traffic.
type NodeMetrics interface {
	// LoadScore returns a value in [0.0, 1.0]: 0.0 is idle, 1.0 is saturated.
	LoadScore(ctx context.Context, nodeID string) (float64, error)
	// DailyEgressBytes returns the bytes a node has sent since midnight UTC.
	DailyEgressBytes(ctx context.Context, nodeID string) (int64, error)
}
