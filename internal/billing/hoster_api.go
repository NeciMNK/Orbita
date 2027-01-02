package billing

// This file reads balances and costs from the APIs of hosting providers. Each provider is a small
// driver behind HosterProvider; adding one means writing its FetchBilling and naming it in
// hosterProviders. Providers without a driver are covered by custom_http, whose field mapping the
// admin enters.
//
// Data flow: internal/api calls HosterConnector.Fetch without holding any lock and hands the result to
// Ledger.ApplyHosterSync; see hosters.go. Drivers only read. They never pay or change anything.
//
// The cloud drivers follow the public API references of Hetzner Cloud, DigitalOcean and Vultr.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/NeciMNK/orbita/internal/netguard"
)

// IDs of the drivers.
const (
	HosterHetzner      = "hetzner"
	HosterDigitalOcean = "digitalocean"
	HosterVultr        = "vultr"
	HosterCustomHTTP   = "custom_http"
)

const (
	hosterTimeout     = 20 * time.Second // of a whole sync, below the write timeout of the panel
	maxHosterResponse = 4 << 20
	maxHosterPages    = 20
)

// HosterInvoice is the cost of one server for one term.
type HosterInvoice struct {
	// ExternalRef identifies the cost at the provider, so that it is booked once. If it is empty, the
	// due date takes its place; see Ledger.ApplyHosterSync.
	ExternalRef string `json:"external_ref"`
	ServerName  string `json:"server_name"`
	AmountCents int64  `json:"amount_cents"`  // 0 means unknown
	NextDueDate string `json:"next_due_date"` // YYYY-MM-DD or empty
}

// HosterSyncResult is what a provider reports about an account.
type HosterSyncResult struct {
	// BalanceCents is the money left at the provider; negative if the account owes something, and nil
	// if the provider does not tell.
	BalanceCents *int64          `json:"balance_cents"`
	Currency     string          `json:"currency"` // of all amounts
	Invoices     []HosterInvoice `json:"invoices"`
}

// HosterProvider is a driver for the API of one hosting provider. Errors become visible to admins, so
// they must contain neither credentials nor parts of a response.
type HosterProvider interface {
	ID() string
	Name() string
	Description() string
	FetchBilling(ctx context.Context, cfg HosterConfig, httpClient *http.Client) (HosterSyncResult, error)
}

// hosterProviders is the registry of all drivers in the order of the web UI.
var hosterProviders = []HosterProvider{
	hetznerProvider{time.Now}, digitalOceanProvider{time.Now}, vultrProvider{time.Now}, customHTTPProvider{},
}

// HosterProviders returns all drivers.
func HosterProviders() []HosterProvider { return slices.Clone(hosterProviders) }

// HosterProviderByID returns a driver.
func HosterProviderByID(id string) (HosterProvider, bool) {
	i := slices.IndexFunc(hosterProviders, func(p HosterProvider) bool { return p.ID() == id })
	if i < 0 {
		return nil, false
	}
	return hosterProviders[i], true
}

// ----- HTTP -----

var errHosterAddress = errors.New("the address of the provider is not public")

// NewHosterClient returns the HTTP client for provider APIs. It connects to public addresses only.
func NewHosterClient() *http.Client {
	dialer := &net.Dialer{Timeout: hosterTimeout, Control: func(_, address string, _ syscall.RawConn) error {
		// Checked after name resolution, or a DNS answer that changes could lead to internal services.
		addr, err := netip.ParseAddrPort(address)
		if err != nil || !netguard.IsPublic(addr.Addr()) {
			return errHosterAddress
		}
		return nil
	}}
	// Proxy stays nil: a proxy would connect to the target itself, unseen by Control.
	return &http.Client{Timeout: hosterTimeout, Transport: &http.Transport{
		DialContext: dialer.DialContext, TLSHandshakeTimeout: hosterTimeout, IdleConnTimeout: 30 * time.Second,
	}}
}

// checkHosterURL validates an endpoint that an admin has entered. Names are checked when connecting.
func checkHosterURL(text string) (*url.URL, error) {
	u, err := url.Parse(text)
	if err != nil || len(text) > 2048 || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return nil, fmt.Errorf("%w: endpoint_url must be an https:// URL without credentials", ErrInvalid)
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	addr, err := netip.ParseAddr(host)
	if err == nil && !netguard.IsPublic(addr) || host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return nil, fmt.Errorf("%w: endpoint_url must not point to a private, loopback or link-local address", ErrInvalid)
	}
	return u, nil
}

// hosterJSON sends a request and decodes the answer. Numbers stay exact in json.Number.
func hosterJSON(client *http.Client, req *http.Request, out any) error {
	c := *client
	// A redirect would carry the token to an address that no admin has approved.
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req.Header.Set("Accept", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		// url.Error quotes the URL, which contains the token with auth_type query.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return fmt.Errorf("the provider cannot be reached: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return fmt.Errorf("the provider refused the credentials (HTTP status %d)", resp.StatusCode)
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return fmt.Errorf("the provider answered with HTTP status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHosterResponse+1))
	if err != nil {
		return errors.New("the answer of the provider is incomplete")
	}
	if len(body) > maxHosterResponse {
		return errors.New("the answer of the provider is too large")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if dec.Decode(out) != nil { // the reason could quote the answer
		return errors.New("the answer of the provider is not the expected JSON")
	}
	return nil
}

// bearerGet reads from an API with a bearer token.
func bearerGet(ctx context.Context, client *http.Client, address, token string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return errors.New("build request")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return hosterJSON(client, req, out)
}

// ----- Values -----

// amountPattern has no exponent: "1e999999999" would take all memory when converted exactly.
var amountPattern = regexp.MustCompile(`^[+-]?[0-9]{1,15}(\.[0-9]{1,30})?$`)

// parseAmount converts a decimal amount to cents and rounds halves away from zero. minor means that
// it is in cents already.
func parseAmount(text string, minor bool) (int64, error) {
	text = strings.TrimSpace(text)
	value, ok := new(big.Rat).SetString(text)
	if !amountPattern.MatchString(text) || !ok {
		return 0, errors.New("an amount of the provider is not a decimal number")
	}
	if !minor {
		value.Mul(value, big.NewRat(100, 1))
	}
	cents, err := strconv.ParseInt(value.FloatString(0), 10, 64)
	if err != nil || cents > MaxAmountCents || cents < -MaxAmountCents {
		return 0, errors.New("an amount of the provider is too large")
	}
	return cents, nil
}

// monthlyTerm describes the calendar month that the cloud providers bill: its name for references and
// the day on which the next one begins.
func monthlyTerm(now time.Time) (month, nextDue string) {
	return now.UTC().Format("2006-01"), billingDate(now.UTC(), 1, 1).Format(time.DateOnly)
}

var errTooManyPages = errors.New("the provider lists too many servers")

// ----- Hetzner Cloud -----

type hetznerProvider struct{ now func() time.Time }

func (hetznerProvider) ID() string   { return HosterHetzner }
func (hetznerProvider) Name() string { return "Hetzner Cloud" }
func (hetznerProvider) Description() string {
	return "Monthly price of each cloud server. The API reports no balance."
}

// FetchBilling implements HosterProvider. The prices come without a currency, so the one of the
// account has to be configured unless it is the euro.
func (p hetznerProvider) FetchBilling(ctx context.Context, cfg HosterConfig, client *http.Client) (HosterSyncResult, error) {
	type location struct {
		Name string `json:"name"`
	}
	month, due := monthlyTerm(p.now())
	out := HosterSyncResult{Currency: cmp.Or(cfg.DefaultCurrency, "EUR")}
	for page := 1; page <= maxHosterPages; page++ {
		var answer struct {
			Servers []struct {
				ID         int64    `json:"id"`
				Name       string   `json:"name"`
				Location   location `json:"location"`
				Datacenter struct { // older form of location
					Location location `json:"location"`
				} `json:"datacenter"`
				Type struct {
					Prices []struct {
						Location string `json:"location"`
						Monthly  struct {
							Gross string `json:"gross"`
						} `json:"price_monthly"`
					} `json:"prices"`
				} `json:"server_type"`
			} `json:"servers"`
			Meta struct {
				Pagination struct {
					NextPage *int `json:"next_page"`
				} `json:"pagination"`
			} `json:"meta"`
		}
		address := fmt.Sprintf("https://api.hetzner.cloud/v1/servers?per_page=50&page=%d", page)
		if err := bearerGet(ctx, client, address, cfg.APIToken, &answer); err != nil {
			return HosterSyncResult{}, err
		}
		for _, s := range answer.Servers {
			invoice := HosterInvoice{ExternalRef: fmt.Sprintf("hetzner:%d:%s", s.ID, month), ServerName: s.Name, NextDueDate: due}
			place := cmp.Or(s.Location.Name, s.Datacenter.Location.Name)
			for _, price := range s.Type.Prices { // the same type costs different amounts per location
				if price.Location == place {
					var err error
					if invoice.AmountCents, err = parseAmount(price.Monthly.Gross, false); err != nil {
						return HosterSyncResult{}, err
					}
				}
			}
			out.Invoices = append(out.Invoices, invoice)
		}
		if answer.Meta.Pagination.NextPage == nil {
			return out, nil
		}
	}
	return HosterSyncResult{}, errTooManyPages
}

// ----- DigitalOcean -----

type digitalOceanProvider struct{ now func() time.Time }

func (digitalOceanProvider) ID() string          { return HosterDigitalOcean }
func (digitalOceanProvider) Name() string        { return "DigitalOcean" }
func (digitalOceanProvider) Description() string { return "Balance and monthly price of each droplet" }

// FetchBilling implements HosterProvider.
func (p digitalOceanProvider) FetchBilling(ctx context.Context, cfg HosterConfig, client *http.Client) (HosterSyncResult, error) {
	const base = "https://api.digitalocean.com/v2"
	var balance struct {
		MonthToDate string `json:"month_to_date_balance"`
	}
	if err := bearerGet(ctx, client, base+"/customers/my/balance", cfg.APIToken, &balance); err != nil {
		return HosterSyncResult{}, err
	}
	owed, err := parseAmount(balance.MonthToDate, false)
	if err != nil {
		return HosterSyncResult{}, err
	}
	left := -owed // the provider counts what the customer owes
	month, due := monthlyTerm(p.now())
	out := HosterSyncResult{BalanceCents: &left, Currency: "USD"}
	for page := 1; page <= maxHosterPages; page++ {
		var answer struct {
			Droplets []struct {
				ID   int64  `json:"id"`
				Name string `json:"name"`
				Size struct {
					Monthly json.Number `json:"price_monthly"`
				} `json:"size"`
			} `json:"droplets"`
			Links struct {
				Pages struct {
					Next string `json:"next"`
				} `json:"pages"`
			} `json:"links"`
		}
		if err := bearerGet(ctx, client, fmt.Sprintf("%s/droplets?per_page=200&page=%d", base, page), cfg.APIToken, &answer); err != nil {
			return HosterSyncResult{}, err
		}
		for _, d := range answer.Droplets {
			amount, err := parseAmount(d.Size.Monthly.String(), false)
			if err != nil {
				return HosterSyncResult{}, err
			}
			out.Invoices = append(out.Invoices, HosterInvoice{
				ExternalRef: fmt.Sprintf("digitalocean:%d:%s", d.ID, month), ServerName: d.Name, AmountCents: amount, NextDueDate: due,
			})
		}
		if answer.Links.Pages.Next == "" { // not followed, as the token must only go to known addresses
			return out, nil
		}
	}
	return HosterSyncResult{}, errTooManyPages
}

// ----- Vultr -----

type vultrProvider struct{ now func() time.Time }

func (vultrProvider) ID() string          { return HosterVultr }
func (vultrProvider) Name() string        { return "Vultr" }
func (vultrProvider) Description() string { return "Balance and monthly price of each instance" }

type vultrMeta struct {
	Links struct {
		Next string `json:"next"`
	} `json:"links"`
}

// FetchBilling implements HosterProvider. Instances only name their plan, so the prices come from the
// list of plans.
func (p vultrProvider) FetchBilling(ctx context.Context, cfg HosterConfig, client *http.Client) (HosterSyncResult, error) {
	const base = "https://api.vultr.com/v2"
	var account struct {
		Account struct {
			Balance json.Number `json:"balance"`
			Pending json.Number `json:"pending_charges"`
		} `json:"account"`
	}
	if err := bearerGet(ctx, client, base+"/account", cfg.APIToken, &account); err != nil {
		return HosterSyncResult{}, err
	}
	balance, err := parseAmount(account.Account.Balance.String(), false)
	if err != nil {
		return HosterSyncResult{}, err
	}
	pending, err := parseAmount(cmp.Or(account.Account.Pending.String(), "0"), false)
	if err != nil {
		return HosterSyncResult{}, err
	}
	left := -(balance + pending) // a credit is negative at this provider
	out := HosterSyncResult{BalanceCents: &left, Currency: "USD"}

	type instance struct {
		ID    string `json:"id"`
		Label string `json:"label"`
		Plan  string `json:"plan"`
	}
	var instances []instance
	err = vultrPages(ctx, client, base+"/instances", cfg.APIToken, func() (any, func() vultrMeta) {
		var answer struct {
			Instances []instance `json:"instances"`
			Meta      vultrMeta  `json:"meta"`
		}
		return &answer, func() vultrMeta { instances = append(instances, answer.Instances...); return answer.Meta }
	})
	if err != nil || len(instances) == 0 {
		return out, err
	}
	prices := make(map[string]string)
	err = vultrPages(ctx, client, base+"/plans", cfg.APIToken, func() (any, func() vultrMeta) {
		var answer struct {
			Plans []struct {
				ID      string      `json:"id"`
				Monthly json.Number `json:"monthly_cost"`
			} `json:"plans"`
			Meta vultrMeta `json:"meta"`
		}
		return &answer, func() vultrMeta {
			for _, plan := range answer.Plans {
				prices[plan.ID] = plan.Monthly.String()
			}
			return answer.Meta
		}
	})
	if err != nil {
		return HosterSyncResult{}, err
	}
	month, due := monthlyTerm(p.now())
	for _, i := range instances {
		invoice := HosterInvoice{
			ExternalRef: "vultr:" + i.ID + ":" + month, ServerName: cmp.Or(i.Label, i.ID), NextDueDate: due,
		}
		if price := prices[i.Plan]; price != "" { // plans that are no longer sold are missing
			if invoice.AmountCents, err = parseAmount(price, false); err != nil {
				return HosterSyncResult{}, err
			}
		}
		out.Invoices = append(out.Invoices, invoice)
	}
	return out, nil
}

// vultrPages reads all pages of a list. page returns where to decode one and a function that takes it.
func vultrPages(ctx context.Context, client *http.Client, address, token string, page func() (any, func() vultrMeta)) error {
	cursor := ""
	for range maxHosterPages {
		answer, take := page()
		if err := bearerGet(ctx, client, address+"?per_page=500&cursor="+url.QueryEscape(cursor), token, answer); err != nil {
			return err
		}
		if cursor = take().Links.Next; cursor == "" {
			return nil
		}
	}
	return errTooManyPages
}

// ----- Custom HTTP/JSON API -----

type customHTTPProvider struct{}

func (customHTTPProvider) ID() string   { return HosterCustomHTTP }
func (customHTTPProvider) Name() string { return "Custom HTTP / JSON API" }
func (customHTTPProvider) Description() string {
	return "Any provider with a JSON API. You enter the address and where the values are."
}

// FetchBilling implements HosterProvider. A mapped field that is missing in the answer is an error:
// leaving it out silently would hide that the provider has changed its format.
func (customHTTPProvider) FetchBilling(ctx context.Context, cfg HosterConfig, client *http.Client) (HosterSyncResult, error) {
	fail := func(err error) (HosterSyncResult, error) { return HosterSyncResult{}, err }
	cfg, err := cfg.normalizeCustom()
	if err != nil {
		return fail(err)
	}
	req, err := cfg.request(ctx)
	if err != nil {
		return fail(err)
	}
	var doc any
	if err := hosterJSON(client, req, &doc); err != nil {
		return fail(err)
	}
	field := func(name, path string) (string, error) {
		if path == "" {
			return "", nil
		}
		text, ok := lookupJSON(doc, path)
		if !ok {
			return "", fmt.Errorf("the answer of the provider has no value at %s", name)
		}
		return text, nil
	}
	out := HosterSyncResult{Currency: cfg.DefaultCurrency}
	if cfg.CurrencyPath != "" {
		// The default is the documented fallback for answers without a currency.
		if text, ok := lookupJSON(doc, cfg.CurrencyPath); ok {
			out.Currency = strings.ToUpper(strings.TrimSpace(text))
		}
	}
	if !ValidCurrency(out.Currency) {
		return fail(errors.New("the provider reported no valid currency"))
	}
	minor := cfg.AmountUnit == AmountUnitMinor
	balance, err := field("balance_path", cfg.BalancePath)
	if err != nil {
		return fail(err)
	}
	if cfg.BalancePath != "" {
		cents, err := parseAmount(balance, minor)
		if err != nil {
			return fail(err)
		}
		out.BalanceCents = &cents
	}
	var invoice HosterInvoice
	amount, err := field("amount_path", cfg.AmountPath)
	if err != nil {
		return fail(err)
	}
	if cfg.AmountPath != "" {
		if invoice.AmountCents, err = parseAmount(amount, minor); err != nil {
			return fail(err)
		}
		if invoice.AmountCents < 0 {
			return fail(errors.New("the renewal cost of the provider is negative"))
		}
	}
	due, err := field("next_due_path", cfg.NextDuePath)
	if err != nil {
		return fail(err)
	}
	if invoice.NextDueDate, err = parseDueDate(due); err != nil {
		return fail(err)
	}
	id, err := field("invoice_id_path", cfg.InvoiceIDPath)
	if err != nil {
		return fail(err)
	}
	if id = strings.TrimSpace(id); id != "" {
		// The host keeps equal numbers of different providers apart.
		invoice.ExternalRef = "custom:" + strings.ToLower(req.URL.Hostname()) + ":" + id
	}
	if invoice != (HosterInvoice{}) {
		out.Invoices = []HosterInvoice{invoice}
	}
	return out, nil
}

// request builds the request of a normalized configuration.
func (c HosterConfig) request(ctx context.Context) (*http.Request, error) {
	u, err := checkHosterURL(c.EndpointURL)
	if err != nil {
		return nil, err
	}
	if c.AuthType == AuthQuery {
		query := u.Query()
		query.Set(c.AuthQueryParam, c.APIToken)
		u.RawQuery = query.Encode()
	}
	var body io.Reader
	if c.HTTPMethod == http.MethodPost {
		body = strings.NewReader("{}")
	}
	req, err := http.NewRequestWithContext(ctx, c.HTTPMethod, u.String(), body)
	if err != nil {
		return nil, errors.New("build request") // the original error quotes the URL with the token
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for name, value := range c.ExtraHeaders {
		req.Header.Set(name, value)
	}
	switch c.AuthType { // last, so that no extra header replaces the credentials
	case AuthBearer:
		req.Header.Set("Authorization", "Bearer "+c.APIToken)
	case AuthHeader:
		req.Header.Set(c.AuthHeaderName, c.APIToken)
	case AuthBasic:
		user, password, _ := strings.Cut(c.APIToken, ":")
		req.SetBasicAuth(user, password)
	}
	return req, nil
}

// lookupJSON returns the text or number at a path such as "data.items.0.price". It reports false for
// anything else, including null.
func lookupJSON(doc any, path string) (string, bool) {
	for _, key := range strings.Split(path, ".") {
		switch node := doc.(type) {
		case map[string]any:
			doc = node[key]
		case []any:
			i, err := strconv.Atoi(key)
			if err != nil || i < 0 || i >= len(node) {
				return "", false
			}
			doc = node[i]
		default:
			return "", false
		}
	}
	switch value := doc.(type) {
	case string:
		return value, true
	case json.Number:
		return value.String(), true
	}
	return "", false
}

// parseDueDate accepts YYYY-MM-DD and RFC 3339. An empty text stays empty.
func parseDueDate(text string) (string, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "", nil
	}
	if t, err := time.Parse(time.RFC3339, text); err == nil {
		text = t.UTC().Format(time.DateOnly)
	}
	if _, err := parseDate("next_due_date", text); err != nil {
		return "", errors.New("the due date of the provider is neither YYYY-MM-DD nor RFC 3339")
	}
	return text, nil
}
