package billing

// This file keeps the connections to hosting providers and turns what they report into bookings.
//
// Credentials: HosterConfig contains the API token and headers that may be secret too. Everything that
// leaves the panel must go through HosterConnector.Redacted; only the state file has the originals.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Values of HosterConfig.AuthType.
const (
	AuthBearer = "bearer"
	AuthHeader = "header"
	AuthQuery  = "query"
	AuthBasic  = "basic" // the token is "user:password"
	AuthNone   = "none"
)

// Values of HosterConfig.AmountUnit.
const (
	AmountUnitMajor = "major" // 12.50
	AmountUnitMinor = "minor" // 1250
)

// Values of HosterConnector.LastStatus. It is empty before the first sync.
const (
	HosterStatusOK    = "ok"
	HosterStatusError = "error"
)

const (
	// RedactedValue replaces the values of extra headers. Sending it back keeps the stored value.
	RedactedValue = "***"

	maxHosters           = 50
	maxSyncIntervalHours = 720
	maxHosterToken       = 4096
	maxExtraHeaders      = 20
	maxHosterError       = 300
)

// ErrHosterNotFound means that there is no connector with the ID.
var ErrHosterNotFound = errors.New("hoster connector not found")

// HosterConfig is the HosterConfig schema of api/openapi.yaml. Except for the token and the default
// currency, the fields only matter for the driver custom_http. Paths are dot-separated, and a number
// selects an item of a list.
type HosterConfig struct {
	APIToken        string            `json:"api_token,omitempty"` // a credential, never log it
	EndpointURL     string            `json:"endpoint_url"`
	HTTPMethod      string            `json:"http_method"`
	AuthType        string            `json:"auth_type"`
	AuthHeaderName  string            `json:"auth_header_name"`
	AuthQueryParam  string            `json:"auth_query_param"`
	ExtraHeaders    map[string]string `json:"extra_headers"`
	BalancePath     string            `json:"balance_path"`
	CurrencyPath    string            `json:"currency_path"`
	DefaultCurrency string            `json:"default_currency"`
	AmountPath      string            `json:"amount_path"`
	NextDuePath     string            `json:"next_due_path"`
	InvoiceIDPath   string            `json:"invoice_id_path"`
	AmountUnit      string            `json:"amount_unit"`
}

// HosterConnector is a configured account at a hosting provider. It is the HosterConnector schema of
// api/openapi.yaml.
type HosterConnector struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Driver  string `json:"driver"`
	Enabled bool   `json:"enabled"` // whether it is synced in the background
	// LinkedServerID is a ServerCost whose next payment follows the provider; may be empty.
	LinkedServerID string `json:"linked_server_id"`
	// SyncIntervalHours is the pause between background syncs; 0 means only on request.
	SyncIntervalHours int          `json:"sync_interval_hours"`
	Config            HosterConfig `json:"config"`
	HasToken          bool         `json:"has_token"` // set by Redacted

	LastSyncAt       *time.Time `json:"last_sync_at"` // the pointees are never changed
	LastStatus       string     `json:"last_status"`
	LastError        string     `json:"last_error"`
	LastBalanceCents *int64     `json:"last_balance_cents"`
	Currency         string     `json:"currency"` // of the balance
}

// Redacted returns a copy for API responses, without the token and the values of extra headers.
func (c HosterConnector) Redacted() HosterConnector {
	c.HasToken, c.Config.APIToken = c.Config.APIToken != "", ""
	headers := make(map[string]string, len(c.Config.ExtraHeaders))
	for name := range c.Config.ExtraHeaders {
		headers[name] = RedactedValue
	}
	c.Config.ExtraHeaders = headers
	return c
}

var (
	headerPattern = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]{1,64}$")
	paramPattern  = regexp.MustCompile(`^[A-Za-z0-9_.\[\]-]{1,64}$`)
	pathPattern   = regexp.MustCompile(`^[^.\s]+(\.[^.\s]+)*$`)
	// reservedHeaders belong to the HTTP client; changing them could smuggle a second request.
	reservedHeaders = []string{"Host", "Content-Length", "Transfer-Encoding", "Connection", "Upgrade", "Te", "Trailer"}
)

func headerValue(text string) bool {
	return !strings.ContainsFunc(text, func(r rune) bool { return r < ' ' || r > '~' })
}

func checkHeaderName(name string) bool {
	return headerPattern.MatchString(name) && !slices.Contains(reservedHeaders, http.CanonicalHeaderKey(name))
}

// normalizeCustom fills in the defaults of the driver custom_http and validates its fields.
func (c HosterConfig) normalizeCustom() (HosterConfig, error) {
	c.HTTPMethod = cmp.Or(strings.ToUpper(c.HTTPMethod), http.MethodGet)
	c.AuthType = cmp.Or(c.AuthType, AuthBearer)
	c.AmountUnit = cmp.Or(c.AmountUnit, AmountUnitMajor)
	c.AuthHeaderName = cmp.Or(c.AuthHeaderName, "X-API-Key")
	c.AuthQueryParam = cmp.Or(c.AuthQueryParam, "api_key")
	if _, err := checkHosterURL(c.EndpointURL); err != nil {
		return c, err
	}
	switch {
	case c.HTTPMethod != http.MethodGet && c.HTTPMethod != http.MethodPost:
		return c, fmt.Errorf("%w: http_method must be GET or POST", ErrInvalid)
	case !slices.Contains([]string{AuthBearer, AuthHeader, AuthQuery, AuthBasic, AuthNone}, c.AuthType):
		return c, fmt.Errorf("%w: auth_type must be bearer, header, query, basic or none", ErrInvalid)
	case !checkHeaderName(c.AuthHeaderName):
		return c, fmt.Errorf("%w: auth_header_name is not allowed", ErrInvalid)
	case !paramPattern.MatchString(c.AuthQueryParam):
		return c, fmt.Errorf("%w: auth_query_param is not allowed", ErrInvalid)
	case c.AmountUnit != AmountUnitMajor && c.AmountUnit != AmountUnitMinor:
		return c, fmt.Errorf("%w: amount_unit must be major or minor", ErrInvalid)
	case c.CurrencyPath == "" && c.DefaultCurrency == "":
		return c, fmt.Errorf("%w: currency_path or default_currency is required", ErrInvalid)
	case c.BalancePath == "" && c.AmountPath == "" && c.NextDuePath == "":
		return c, fmt.Errorf("%w: balance_path, amount_path or next_due_path is required", ErrInvalid)
	case c.AmountPath != "" && c.InvoiceIDPath == "" && c.NextDuePath == "":
		// Nothing else could tell a new cost from one that is booked already.
		return c, fmt.Errorf("%w: amount_path needs invoice_id_path or next_due_path", ErrInvalid)
	case len(c.ExtraHeaders) > maxExtraHeaders:
		return c, fmt.Errorf("%w: at most %d extra_headers are allowed", ErrInvalid, maxExtraHeaders)
	}
	for _, path := range []string{c.BalancePath, c.CurrencyPath, c.AmountPath, c.NextDuePath, c.InvoiceIDPath} {
		if path != "" && (len(path) > 200 || !pathPattern.MatchString(path)) {
			return c, fmt.Errorf("%w: a path must look like data.balance", ErrInvalid)
		}
	}
	for name, value := range c.ExtraHeaders {
		if !checkHeaderName(name) || len(value) > maxHosterToken || !headerValue(value) {
			return c, fmt.Errorf("%w: extra_headers contains a header that is not allowed", ErrInvalid) // without quoting it
		}
	}
	return c, nil
}

// Normalize validates everything except the ID and whether the linked server exists.
func (c HosterConnector) Normalize() (HosterConnector, error) {
	c.HasToken = false // derived, see Redacted
	if _, ok := HosterProviderByID(c.Driver); !ok {
		return c, fmt.Errorf("%w: unknown driver", ErrInvalid)
	}
	switch {
	case !printable(c.Name) || c.Name == "" || strings.TrimSpace(c.Name) != c.Name || utf8.RuneCountInString(c.Name) > maxNameLength:
		return c, fmt.Errorf("%w: name must be 1-%d printable characters without surrounding spaces", ErrInvalid, maxNameLength)
	case c.SyncIntervalHours < 0 || c.SyncIntervalHours > maxSyncIntervalHours:
		return c, fmt.Errorf("%w: sync_interval_hours must be between 0 and %d", ErrInvalid, maxSyncIntervalHours)
	case c.Config.DefaultCurrency != "" && !ValidCurrency(c.Config.DefaultCurrency):
		return c, fmt.Errorf("%w: default_currency must be a three-letter upper-case code", ErrInvalid)
	case len(c.Config.APIToken) > maxHosterToken || !headerValue(c.Config.APIToken):
		return c, fmt.Errorf("%w: api_token must be at most %d printable ASCII characters", ErrInvalid, maxHosterToken)
	}
	if c.Driver == HosterCustomHTTP {
		var err error
		if c.Config, err = c.Config.normalizeCustom(); err != nil {
			return c, err
		}
	} else { // the addresses of the other drivers are fixed
		c.Config = HosterConfig{APIToken: c.Config.APIToken, DefaultCurrency: c.Config.DefaultCurrency}
	}
	if c.Config.APIToken == "" && c.Config.AuthType != AuthNone {
		return c, fmt.Errorf("%w: api_token is required", ErrInvalid)
	}
	c.Config.ExtraHeaders = maps.Clone(c.Config.ExtraHeaders)
	if c.Config.ExtraHeaders == nil {
		c.Config.ExtraHeaders = map[string]string{} // never null in JSON
	}
	return c, nil
}

// target is where the credentials of a connector are sent.
func (c HosterConnector) target() string {
	if c.Driver != HosterCustomHTTP {
		return c.Driver
	}
	u, err := checkHosterURL(c.Config.EndpointURL)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Host)
}

// keepSecrets fills in the credentials that a client has left out, because it cannot read them. They
// stay with their host: otherwise somebody who may only change connectors could have a stored token
// sent to a server of their own.
func (c HosterConnector) keepSecrets(stored HosterConnector) (HosterConnector, error) {
	same := c.target() == stored.target()
	refused := fmt.Errorf("%w: enter api_token and the extra_headers again, as the provider or host has changed", ErrInvalid)
	if c.Config.APIToken == "" && stored.Config.APIToken != "" && c.Config.AuthType != AuthNone {
		if !same {
			return c, refused
		}
		c.Config.APIToken = stored.Config.APIToken
	}
	c.Config.ExtraHeaders = maps.Clone(c.Config.ExtraHeaders)
	for name, value := range c.Config.ExtraHeaders {
		if value != RedactedValue {
			continue
		}
		original, ok := stored.Config.ExtraHeaders[name]
		if !ok || !same {
			return c, refused
		}
		c.Config.ExtraHeaders[name] = original
	}
	return c, nil
}

// Fetch asks the provider. The error is safe to show to admins. A nil client selects NewHosterClient.
func (c HosterConnector) Fetch(ctx context.Context, client *http.Client) (HosterSyncResult, error) {
	provider, ok := HosterProviderByID(c.Driver)
	if !ok {
		return HosterSyncResult{}, errors.New("unknown driver")
	}
	if client == nil {
		client = NewHosterClient()
	}
	ctx, cancel := context.WithTimeout(ctx, hosterTimeout)
	defer cancel()
	result, err := provider.FetchBilling(ctx, c.Config, client)
	if err != nil {
		text := err.Error()
		if c.Config.APIToken != "" { // no error should contain it; this is the last line of defense
			text = strings.ReplaceAll(text, c.Config.APIToken, RedactedValue)
		}
		return HosterSyncResult{}, errors.New(clip(text, maxHosterError))
	}
	return result, nil
}

// clip makes a text from outside printable and bounds its length in characters.
func clip(text string, limit int) string {
	text = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(text, ""))
	if runes := []rune(text); len(runes) > limit {
		text = string(runes[:limit])
	}
	return strings.TrimSpace(text)
}

// SyncDue reports whether the background sync should run now.
func (c HosterConnector) SyncDue(now time.Time) bool {
	return c.Enabled && c.SyncIntervalHours > 0 &&
		(c.LastSyncAt == nil || !now.Before(c.LastSyncAt.Add(time.Duration(c.SyncIntervalHours)*time.Hour)))
}

// ----- Connectors of a ledger -----

// Hosters returns the connectors with their credentials in creation order, never nil.
func (l *Ledger) Hosters() []HosterConnector {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return append([]HosterConnector{}, l.hosters...) // maps and pointees are never modified in place
}

// Hoster returns a connector with its credentials.
func (l *Ledger) Hoster(id string) (HosterConnector, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	i, err := l.hosterIndex(id)
	if err != nil {
		return HosterConnector{}, err
	}
	return l.hosters[i], nil
}

// hosterIndex requires l.mu to be held.
func (l *Ledger) hosterIndex(id string) (int, error) {
	i := slices.IndexFunc(l.hosters, func(c HosterConnector) bool { return c.ID == id })
	if i < 0 {
		return 0, ErrHosterNotFound
	}
	return i, nil
}

// checkLink requires l.mu to be held.
func (l *Ledger) checkLink(c HosterConnector) error {
	if c.LinkedServerID == "" {
		return nil
	}
	if _, err := l.serverIndex(c.LinkedServerID); err != nil {
		return fmt.Errorf("%w: linked_server_id does not exist", ErrInvalid)
	}
	return nil
}

// AddHoster stores a connector and returns its normalized form. The caller assigns the ID.
func (l *Ledger) AddHoster(c HosterConnector) (HosterConnector, error) {
	c, err := c.Normalize()
	if err != nil {
		return HosterConnector{}, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.hosters) >= maxHosters {
		return HosterConnector{}, fmt.Errorf("%w: at most %d hoster connectors are allowed", ErrInvalid, maxHosters)
	}
	if err := l.checkLink(c); err != nil {
		return HosterConnector{}, err
	}
	l.hosters = append(l.hosters, c)
	return c, nil
}

// UpdateHoster replaces the settings of a connector. Its state stays, unless it now belongs to another
// account. Credentials that are left out are kept; see keepSecrets.
func (l *Ledger) UpdateHoster(id string, c HosterConnector) (HosterConnector, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	i, err := l.hosterIndex(id)
	if err != nil {
		return HosterConnector{}, err
	}
	stored := l.hosters[i]
	if c, err = c.keepSecrets(stored); err != nil {
		return HosterConnector{}, err
	}
	if c, err = c.Normalize(); err != nil {
		return HosterConnector{}, err
	}
	if err := l.checkLink(c); err != nil {
		return HosterConnector{}, err
	}
	c.ID = id
	c.LastSyncAt, c.LastStatus, c.LastError, c.LastBalanceCents, c.Currency = nil, "", "", nil, ""
	if c.target() == stored.target() && c.Config.APIToken == stored.Config.APIToken {
		c.LastSyncAt, c.LastStatus, c.LastError = stored.LastSyncAt, stored.LastStatus, stored.LastError
		c.LastBalanceCents, c.Currency = stored.LastBalanceCents, stored.Currency
	}
	l.hosters[i] = c
	return c, nil
}

// DeleteHoster removes a connector and returns it. Its bookings stay.
func (l *Ledger) DeleteHoster(id string) (HosterConnector, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	i, err := l.hosterIndex(id)
	if err != nil {
		return HosterConnector{}, err
	}
	removed := l.hosters[i]
	l.hosters = slices.Delete(l.hosters, i, i+1)
	return removed, nil
}

// HosterSyncReport is the HosterSyncReport schema of api/openapi.yaml.
type HosterSyncReport struct {
	Connector HosterConnector `json:"connector"` // with credentials; the caller redacts it
	Invoices  []HosterInvoice `json:"invoices"`  // as reported, never nil
	// Recorded are the new expenses. Costs that were booked before are not repeated.
	Recorded []LedgerEntry `json:"recorded"`
}

// ApplyHosterSync stores the result of HosterConnector.Fetch: state and balance, one expense for each
// cost that is not booked yet, and the next payment of the linked server. newID returns IDs for
// entries. A failed fetch changes the state only and keeps the last known balance.
func (l *Ledger) ApplyHosterSync(id string, result HosterSyncResult, fetchErr error, now time.Time, newID func() string) (HosterSyncReport, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	i, err := l.hosterIndex(id)
	if err != nil {
		return HosterSyncReport{}, err // deleted during the request
	}
	c := l.hosters[i]
	at := now.UTC()
	report := HosterSyncReport{Invoices: append([]HosterInvoice{}, result.Invoices...), Recorded: []LedgerEntry{}}
	if fetchErr == nil {
		c.LastBalanceCents, c.Currency = result.BalanceCents, result.Currency
		for _, invoice := range result.Invoices {
			entry, ok := hosterEntry(c, invoice, result.Currency, now)
			if !ok {
				continue
			}
			entry.ID = newID()
			if err := l.addEntry(entry); err == nil {
				report.Recorded = append(report.Recorded, entry)
			} else if !errors.Is(err, ErrDuplicateRef) {
				fetchErr = err
			}
		}
		l.moveLinkedServer(c, result.Invoices)
	}
	c.LastSyncAt, c.LastStatus, c.LastError = &at, HosterStatusOK, ""
	if fetchErr != nil {
		c.LastStatus, c.LastError = HosterStatusError, clip(fetchErr.Error(), maxHosterError)
	}
	l.hosters[i] = c
	report.Connector = c
	return report, nil
}

// hosterEntry returns the expense for a reported cost. It reports false if there is nothing to book or
// nothing that identifies the cost, as the next sync would then book it again.
func hosterEntry(c HosterConnector, invoice HosterInvoice, currency string, now time.Time) (LedgerEntry, bool) {
	ref := invoice.ExternalRef
	if ref == "" && invoice.NextDueDate > dateOf(now).Format(time.DateOnly) {
		// A due date in the future means that the term up to it is paid. Once the date is over, the
		// next payment is missing, and the date moves on as soon as it has been made.
		ref = "due:" + c.ID + ":" + invoice.NextDueDate
	}
	if ref == "" || invoice.AmountCents <= 0 {
		return LedgerEntry{}, false
	}
	if ref = "hoster:" + ref; !ValidRef(ref) { // too long, or with characters that a reference cannot have
		sum := sha256.Sum256([]byte(ref))
		ref = "hoster:sha256:" + hex.EncodeToString(sum[:])
	}
	note := "Hoster " + c.Name
	if name := clip(invoice.ServerName, maxNameLength); name != "" {
		note += ": " + name
	}
	if invoice.NextDueDate != "" {
		note += ", next payment " + invoice.NextDueDate
	}
	return LedgerEntry{
		Kind: KindExpense, AmountCents: invoice.AmountCents, Currency: currency, Note: note, CreatedAt: now.UTC(), ExternalRef: ref,
	}, true
}

// moveLinkedServer takes over the due date of the linked server. Of several servers in the account, the
// one with the same name counts. It requires l.mu to be held.
func (l *Ledger) moveLinkedServer(c HosterConnector, invoices []HosterInvoice) {
	i, err := l.serverIndex(c.LinkedServerID)
	if err != nil {
		return
	}
	server := l.servers[i]
	if len(invoices) > 1 {
		invoices = slices.DeleteFunc(slices.Clone(invoices), func(v HosterInvoice) bool { return v.ServerName != server.Name })
	}
	if len(invoices) != 1 {
		return
	}
	due, err := parseDate("next_due_date", invoices[0].NextDueDate)
	if err != nil || invoices[0].NextDueDate == server.NextPaymentDate {
		return
	}
	if invoices[0].NextDueDate > server.NextPaymentDate { // it was renewed at the provider
		server.PaidThrough = due.AddDate(0, 0, -1).Format(time.DateOnly)
	}
	server.NextPaymentDate = invoices[0].NextDueDate
	l.servers[i] = server
}

// RestoreHosters adds stored connectors to a ledger whose servers are restored already.
func (l *Ledger) RestoreHosters(hosters []HosterConnector) error {
	for _, c := range hosters {
		if c.ID == "" {
			return fmt.Errorf("hoster connector without an id: %w", ErrInvalid)
		}
		if _, err := l.AddHoster(c); err != nil {
			return fmt.Errorf("hoster connector %s: %w", c.ID, err)
		}
	}
	return nil
}
