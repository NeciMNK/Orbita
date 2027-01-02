package wlrelay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/NeciMNK/orbita/internal/dns"
	"github.com/NeciMNK/orbita/internal/ports"
	"github.com/NeciMNK/orbita/internal/protocol"
)

const (
	// ProviderCloudflare is the ARecord.Provider value served by Cloudflare.
	ProviderCloudflare = "cloudflare"

	cloudflareAPI        = "https://api.cloudflare.com/client/v4"
	cloudflareTimeout    = 10 * time.Second
	maxCloudflareMessage = 1 << 20
	// automaticTTL is the only TTL that Cloudflare stores for proxied records.
	automaticTTL = 1
)

// cloudflareIDPattern describes zone and record IDs. IDs become part of the URL path, so
// this check also keeps a crafted ID from reaching another endpoint.
var cloudflareIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// nonPublicIPv4 lists special-purpose ranges (IANA registry, RFC 6890) that
// netip's own predicates do not cover.
var nonPublicIPv4 = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
}

// ParsePublicIPv4 accepts public unicast IPv4 addresses only, because the address ends
// up in a DNS A record. The error texts are written to follow a field name.
func ParsePublicIPv4(text string) (netip.Addr, error) {
	ip, err := netip.ParseAddr(text)
	if err != nil {
		return netip.Addr{}, errors.New("is not a valid IP address")
	}
	return ip, checkPublicIPv4(ip)
}

// checkPublicIPv4 refuses private, loopback, link-local (including the cloud metadata
// address 169.254.169.254), multicast and reserved addresses. Publishing one would send
// all clients to a machine in their own network.
func checkPublicIPv4(ip netip.Addr) error {
	if !ip.Is4() {
		return errors.New("must be an IPv4 address")
	}
	// IsGlobalUnicast already excludes loopback, link-local and multicast addresses.
	public := ip.IsGlobalUnicast() && !ip.IsPrivate()
	for _, prefix := range nonPublicIPv4 {
		public = public && !prefix.Contains(ip)
	}
	if !public {
		return errors.New("must be a public unicast address")
	}
	return nil
}

// nonPublicIPv6 lists the special-purpose ranges inside of 2000::/3, the only block from which
// public addresses are assigned.
var nonPublicIPv6 = []netip.Prefix{
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}

var publicIPv6 = netip.MustParsePrefix("2000::/3")

// CheckPublicIP refuses every address that must not be published in an A or AAAA record. The
// error texts are written to follow a field name.
func CheckPublicIP(ip netip.Addr) error {
	if !ip.Is6() || ip.Is4In6() {
		return checkPublicIPv4(ip)
	}
	public := publicIPv6.Contains(ip) && ip.Zone() == ""
	for _, prefix := range nonPublicIPv6 {
		public = public && !prefix.Contains(ip)
	}
	if !public {
		return errors.New("must be a public unicast address")
	}
	return nil
}

// Cloudflare manages address records through the Cloudflare API v4. It is safe for concurrent
// use.
type Cloudflare struct {
	token   string // credential, must not appear in errors
	baseURL string // constant except in tests
	client  *http.Client
}

var (
	_ ports.DNSProvider = (*Cloudflare)(nil)
	_ dns.Provider      = (*Cloudflare)(nil)
)

// NewCloudflare returns a provider for an API token, which should be limited to editing
// the DNS records of the relay zones. The base client supplies the transport, normally that
// of the outbound proxy; nil means the default transport. It is copied, not changed.
func NewCloudflare(apiToken string, base *http.Client) (*Cloudflare, error) {
	if apiToken == "" || strings.ContainsFunc(apiToken, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return nil, errors.New("the Cloudflare API token must be non-empty printable ASCII without spaces")
	}
	var client http.Client
	if base != nil {
		client = *base
	}
	client.Timeout = cloudflareTimeout
	// The API does not redirect. Following one could carry the token elsewhere.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Cloudflare{token: apiToken, baseURL: cloudflareAPI, client: &client}, nil
}

// cloudflareRecord is a DNS record in requests and responses.
type cloudflareRecord struct {
	ID      string `json:"id,omitempty"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	TTL     int    `json:"ttl"`
	// Proxied has no omitempty: false must be sent, or an existing record would keep
	// its proxy setting.
	Proxied bool `json:"proxied"`
}

// UpsertARecord implements ports.DNSProvider. It changes the record with the given ID,
// else the single A record with that name, or creates one.
//
// Records must have TTL 60, so that clients notice a swap within a minute, and must not
// be proxied: Cloudflare's proxy ends TLS itself and forwards only HTTP, which breaks
// Reality and hides the allowlisted relay address behind Cloudflare's own.
func (c *Cloudflare) UpsertARecord(ctx context.Context, record ports.ARecord) error {
	if err := checkRecord(record); err != nil {
		return fmt.Errorf("cloudflare: %w", err)
	}
	collection := "/zones/" + record.ZoneID + "/dns_records"
	id, err := c.findRecord(ctx, collection, record)
	if err != nil {
		return err
	}
	method, path := http.MethodPost, collection
	if id != "" {
		// PATCH keeps attributes set by others, such as comments and tags.
		method, path = http.MethodPatch, collection+"/"+id
	}
	var saved cloudflareRecord
	if err := c.call(ctx, method, path, cloudflareRecord{
		Type: "A", Name: record.Name, Content: record.IP.String(), TTL: ports.RelayRecordTTL, Proxied: false,
	}, &saved); err != nil {
		return err
	}
	// Trust the answer, not the request: zone settings can override values, and a
	// proxied relay would look fine here while no client can connect.
	if saved.Proxied || saved.TTL != ports.RelayRecordTTL || saved.Content != record.IP.String() {
		return fmt.Errorf("cloudflare: the record was saved with other values (proxied=%t, ttl=%d)", saved.Proxied, saved.TTL)
	}
	return nil
}

// checkRecord validates a record before anything is sent.
func checkRecord(record ports.ARecord) error {
	if record.Provider != "" && !strings.EqualFold(record.Provider, ProviderCloudflare) {
		return fmt.Errorf("DNS provider %q is not supported", record.Provider)
	}
	if record.Proxied {
		return errors.New("a relay record must not be proxied")
	}
	if record.TTL != ports.RelayRecordTTL {
		return fmt.Errorf("a relay record must have TTL %d", ports.RelayRecordTTL)
	}
	if !cloudflareIDPattern.MatchString(record.ZoneID) ||
		(record.RecordID != "" && !cloudflareIDPattern.MatchString(record.RecordID)) {
		return errors.New("zone and record IDs must be 32 lower-case hexadecimal digits")
	}
	if !protocol.IsFQDN(record.Name) {
		return errors.New("the record name must be a fully qualified domain name")
	}
	if err := checkPublicIPv4(record.IP); err != nil {
		return fmt.Errorf("the IP address %w", err)
	}
	return nil
}

// findRecord returns the ID of the record to change, or "" if one must be created.
func (c *Cloudflare) findRecord(ctx context.Context, collection string, record ports.ARecord) (string, error) {
	matches := func(r cloudflareRecord) bool { return r.Type == "A" && strings.EqualFold(r.Name, record.Name) }
	if record.RecordID != "" {
		var existing cloudflareRecord
		if err := c.call(ctx, http.MethodGet, collection+"/"+record.RecordID, nil, &existing); err != nil {
			return "", err
		}
		// A mistyped ID must not turn an unrelated record, such as the one of the panel,
		// into a relay.
		if !matches(existing) {
			return "", errors.New("cloudflare: the record ID belongs to another name or record type")
		}
		return record.RecordID, nil
	}

	return c.findByName(ctx, collection, "A", record.Name)
}

// findByName returns the ID of the single record with the type and name, or "" if there is none.
func (c *Cloudflare) findByName(ctx context.Context, collection, recordType, name string) (string, error) {
	var found []cloudflareRecord
	query := url.Values{"type": {recordType}, "name": {name}}
	if err := c.call(ctx, http.MethodGet, collection+"?"+query.Encode(), nil, &found); err != nil {
		return "", err
	}
	id := ""
	for _, r := range found {
		if r.Type != recordType || !strings.EqualFold(r.Name, name) {
			continue
		}
		if id != "" {
			// Changing one of several would leave the other, outdated address in rotation.
			return "", fmt.Errorf("cloudflare: several %s records have this name, keep only one", recordType)
		}
		if !cloudflareIDPattern.MatchString(r.ID) {
			return "", errors.New("cloudflare: unexpected record ID in the response")
		}
		id = r.ID
	}
	return id, nil
}

// UpsertAddress implements dns.Provider for the names of nodes. Unlike relays, they may have IPv6
// addresses, and an owner may choose to proxy them.
func (c *Cloudflare) UpsertAddress(ctx context.Context, record dns.AddressRecord) error {
	// The zone ID becomes part of the URL path, so a crafted one could reach another endpoint.
	if !cloudflareIDPattern.MatchString(record.ZoneID) {
		return errors.New("cloudflare: the zone ID must be 32 lower-case hexadecimal digits")
	}
	if !protocol.IsFQDN(record.Name) {
		return errors.New("cloudflare: the record name must be a fully qualified domain name")
	}
	if err := CheckPublicIP(record.IP); err != nil {
		return fmt.Errorf("cloudflare: the IP address %w", err)
	}
	wanted := cloudflareRecord{
		Type: "A", Name: record.Name, Content: record.IP.String(), TTL: ports.RelayRecordTTL, Proxied: record.Proxied,
	}
	if record.IP.Is6() {
		wanted.Type = "AAAA"
	}
	if record.Proxied {
		wanted.TTL = automaticTTL
	}
	collection := "/zones/" + record.ZoneID + "/dns_records"
	id, err := c.findByName(ctx, collection, wanted.Type, record.Name)
	if err != nil {
		return err
	}
	method, path := http.MethodPost, collection
	if id != "" {
		method, path = http.MethodPatch, collection+"/"+id // keeps comments and tags
	}
	var saved cloudflareRecord
	if err := c.call(ctx, method, path, wanted, &saved); err != nil {
		return err
	}
	// Compared as addresses, because IPv6 has several spellings. The proxy setting matters most:
	// no VPN client could connect through an unexpected proxy.
	if ip, err := netip.ParseAddr(saved.Content); err != nil || ip != record.IP || saved.Proxied != record.Proxied {
		return fmt.Errorf("cloudflare: the record was saved with other values (proxied=%t)", saved.Proxied)
	}
	return nil
}

// maxListedRecords is the page size of ReplaceARecords. More addresses than this under one
// name do not fit into a DNS answer anyway.
const maxListedRecords = 100

// ReplaceARecords makes the A records of a name equal to the given addresses. It adds before
// it removes, so the name resolves at every moment, and it leaves records that already have
// a wanted address untouched. AAAA records are not managed.
func (c *Cloudflare) ReplaceARecords(ctx context.Context, zoneID, name string, ips []netip.Addr) error {
	if len(ips) == 0 {
		return errors.New("cloudflare: refusing to remove all addresses of a name")
	}
	wanted := make(map[string]bool, len(ips))
	for _, ip := range ips {
		if err := checkRecord(ports.ARecord{ZoneID: zoneID, Name: name, IP: ip, TTL: ports.RelayRecordTTL}); err != nil {
			return fmt.Errorf("cloudflare: %w", err)
		}
		wanted[ip.String()] = true
	}
	collection := "/zones/" + zoneID + "/dns_records"
	query := url.Values{"type": {"A"}, "name": {name}, "per_page": {fmt.Sprint(maxListedRecords)}}
	var found []cloudflareRecord
	if err := c.call(ctx, http.MethodGet, collection+"?"+query.Encode(), nil, &found); err != nil {
		return err
	}
	var obsolete []string
	for _, r := range found {
		if r.Type != "A" || !strings.EqualFold(r.Name, name) {
			continue
		}
		if wanted[r.Content] {
			delete(wanted, r.Content)
			continue
		}
		if !cloudflareIDPattern.MatchString(r.ID) {
			return errors.New("cloudflare: unexpected record ID in the response")
		}
		obsolete = append(obsolete, r.ID)
	}
	for _, ip := range ips { // in the given order, which keeps the calls predictable
		if !wanted[ip.String()] {
			continue
		}
		delete(wanted, ip.String())
		if err := c.call(ctx, http.MethodPost, collection, cloudflareRecord{
			Type: "A", Name: name, Content: ip.String(), TTL: ports.RelayRecordTTL,
		}, new(cloudflareRecord)); err != nil {
			return err
		}
	}
	for _, id := range obsolete {
		if err := c.call(ctx, http.MethodDelete, collection+"/"+id, nil, new(cloudflareRecord)); err != nil {
			return err
		}
	}
	return nil
}

// call sends one API request and decodes the result field of the response into result.
func (c *Cloudflare) call(ctx context.Context, method, path string, body, result any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("cloudflare: %w", err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return fmt.Errorf("cloudflare: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("cloudflare: %w", err) // contains the URL, but no header
	}
	defer func() { _ = resp.Body.Close() }()

	var envelope struct {
		Success bool `json:"success"`
		Errors  []struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
		Result json.RawMessage `json:"result"`
	}
	decodeErr := json.NewDecoder(io.LimitReader(resp.Body, maxCloudflareMessage)).Decode(&envelope)
	// Check all three signs of failure: gateways in between answer with HTML, and the
	// API itself reports errors in the envelope.
	if resp.StatusCode != http.StatusOK || decodeErr != nil || !envelope.Success {
		detail := "no details"
		if len(envelope.Errors) > 0 {
			detail = fmt.Sprintf("code %d: %s", envelope.Errors[0].Code, envelope.Errors[0].Message)
		}
		return fmt.Errorf("cloudflare: %s failed with HTTP status %d (%s)", method, resp.StatusCode, detail)
	}
	if err := json.Unmarshal(envelope.Result, result); err != nil {
		return fmt.Errorf("cloudflare: unexpected result: %w", err)
	}
	return nil
}
