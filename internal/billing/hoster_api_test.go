package billing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fakeAPI answers requests without a network, by "METHOD host/path".
type fakeAPI struct {
	answers  map[string]string
	status   int // 0 means 200
	requests []*http.Request
}

func (f *fakeAPI) RoundTrip(r *http.Request) (*http.Response, error) {
	f.requests = append(f.requests, r)
	rec := httptest.NewRecorder()
	body, ok := f.answers[r.Method+" "+r.URL.Host+r.URL.Path]
	switch {
	case !ok:
		rec.WriteHeader(http.StatusNotFound)
	case f.status != 0:
		rec.Header().Set("Location", "https://other.example.net/")
		rec.WriteHeader(f.status)
	}
	_, _ = io.WriteString(rec, body)
	return rec.Result(), nil
}

func (f *fakeAPI) client() *http.Client { return &http.Client{Transport: f} }

var hosterNow = time.Date(2030, 1, 15, 12, 0, 0, 0, time.UTC)

func fixedNow() time.Time { return hosterNow }

func TestCloudProviders(t *testing.T) {
	balance := func(cents int64) *int64 { return &cents }
	for _, tt := range []struct {
		provider HosterProvider
		answers  map[string]string
		want     HosterSyncResult
	}{
		{hetznerProvider{fixedNow}, map[string]string{"GET api.hetzner.cloud/v1/servers": `{"servers":[
			{"id":1,"name":"a","location":{"name":"fsn1"},"server_type":{"prices":[
				{"location":"ash","price_monthly":{"gross":"9.0000"}},{"location":"fsn1","price_monthly":{"gross":"4.5150000000"}}]}},
			{"id":2,"name":"b","datacenter":{"location":{"name":"fsn1"}},"server_type":{"prices":[{"location":"fsn1","price_monthly":{"gross":"1"}}]}}],
			"meta":{"pagination":{"next_page":null}}}`},
			HosterSyncResult{Currency: "EUR", Invoices: []HosterInvoice{
				{"hetzner:1:2030-01", "a", 452, "2030-02-01"}, {"hetzner:2:2030-01", "b", 100, "2030-02-01"}}}},
		{digitalOceanProvider{fixedNow}, map[string]string{
			"GET api.digitalocean.com/v2/customers/my/balance": `{"month_to_date_balance":"-23.44"}`,
			"GET api.digitalocean.com/v2/droplets":             `{"droplets":[{"id":7,"name":"web","size":{"price_monthly":24.0}}],"links":{}}`},
			HosterSyncResult{balance(2344), "USD", []HosterInvoice{{"digitalocean:7:2030-01", "web", 2400, "2030-02-01"}}}},
		{vultrProvider{fixedNow}, map[string]string{
			"GET api.vultr.com/v2/account":   `{"account":{"balance":-50.5,"pending_charges":0.5}}`,
			"GET api.vultr.com/v2/instances": `{"instances":[{"id":"x","label":"vpn","plan":"p1"},{"id":"y","plan":"old"}],"meta":{"links":{"next":""}}}`,
			"GET api.vultr.com/v2/plans":     `{"plans":[{"id":"p1","monthly_cost":5}],"meta":{"links":{"next":""}}}`},
			HosterSyncResult{balance(5000), "USD", []HosterInvoice{{"vultr:x:2030-01", "vpn", 500, "2030-02-01"}, {"vultr:y:2030-01", "y", 0, "2030-02-01"}}}},
	} {
		t.Run(tt.provider.ID(), func(t *testing.T) {
			api := &fakeAPI{answers: tt.answers}
			got, err := tt.provider.FetchBilling(context.Background(), HosterConfig{APIToken: "secret"}, api.client())
			gotJSON, _ := json.Marshal(got)
			wantJSON, _ := json.Marshal(tt.want)
			if err != nil || string(gotJSON) != string(wantJSON) {
				t.Errorf("got %s, %v, want %s", gotJSON, err, wantJSON)
			}
			for _, r := range api.requests {
				if r.Header.Get("Authorization") != "Bearer secret" {
					t.Errorf("%s has no token", r.URL)
				}
			}
			api.status = http.StatusUnauthorized
			if _, err := tt.provider.FetchBilling(context.Background(), HosterConfig{}, api.client()); err == nil || !strings.Contains(err.Error(), "401") {
				t.Errorf("a refused token: %v", err)
			}
			if p, ok := HosterProviderByID(tt.provider.ID()); !ok || p.Name() == "" || p.Description() == "" {
				t.Error("the driver is not registered")
			}
		})
	}
}

func customConfig() HosterConfig {
	return HosterConfig{
		APIToken: "s3cret-token", EndpointURL: "https://billing.example.com/api?v=1", DefaultCurrency: "EUR", CurrencyPath: "data.currency",
		BalancePath: "data.balance", AmountPath: "data.renewal.0.cost", NextDuePath: "data.due", InvoiceIDPath: "data.invoice",
	}
}

const customAnswer = `{"data":{"balance":"100.10","currency":"usd","renewal":[{"cost":12.5}],"due":"2030-02-10T23:00:00-05:00","invoice":4711}}`

func TestCustomHTTP(t *testing.T) {
	for name, tt := range map[string]struct {
		change func(*HosterConfig)
		answer string
		check  func(*http.Request) bool
		cents  int64
	}{
		"bearer": {check: func(r *http.Request) bool { return r.Header.Get("Authorization") == "Bearer s3cret-token" }},
		"header": {change: func(c *HosterConfig) { c.AuthType, c.AuthHeaderName = AuthHeader, "X-Token" },
			check: func(r *http.Request) bool {
				return r.Header.Get("X-Token") == "s3cret-token" && r.Header.Get("Authorization") == ""
			}},
		"query": {change: func(c *HosterConfig) { c.AuthType = AuthQuery },
			check: func(r *http.Request) bool {
				return r.URL.Query().Get("api_key") == "s3cret-token" && r.URL.Query().Get("v") == "1"
			}},
		"basic": {change: func(c *HosterConfig) { c.AuthType, c.APIToken = AuthBasic, "me:pw" },
			check: func(r *http.Request) bool { u, p, ok := r.BasicAuth(); return ok && u == "me" && p == "pw" }},
		"none": {change: func(c *HosterConfig) { c.AuthType = AuthNone },
			check: func(r *http.Request) bool { return r.Header.Get("Authorization") == "" }},
		"post with headers": {change: func(c *HosterConfig) { c.HTTPMethod, c.ExtraHeaders = "post", map[string]string{"X-Account": "7"} },
			check: func(r *http.Request) bool { return r.Method == "POST" && r.Header.Get("X-Account") == "7" }},
		"minor units": {change: func(c *HosterConfig) { c.AmountUnit = AmountUnitMinor }, cents: 1250,
			answer: strings.NewReplacer(`"100.10"`, "10010", "12.5", "1250").Replace(customAnswer)},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := customConfig()
			if tt.change != nil {
				tt.change(&cfg)
			}
			if tt.answer == "" {
				tt.answer = customAnswer
			}
			api := &fakeAPI{answers: map[string]string{"GET billing.example.com/api": tt.answer, "POST billing.example.com/api": tt.answer}}
			got, err := customHTTPProvider{}.FetchBilling(context.Background(), cfg, api.client())
			if err != nil {
				t.Fatal(err)
			}
			// The due date is February 11 in UTC.
			want := HosterInvoice{ExternalRef: "custom:billing.example.com:4711", AmountCents: 1250, NextDueDate: "2030-02-11"}
			if got.Currency != "USD" || *got.BalanceCents != 10010 || len(got.Invoices) != 1 || got.Invoices[0] != want {
				t.Errorf("got %+v", got)
			}
			if tt.check != nil && !tt.check(api.requests[0]) {
				t.Errorf("unexpected request: %s %v", api.requests[0].URL, api.requests[0].Header)
			}
		})
	}
}

func TestCustomHTTPErrors(t *testing.T) {
	for name, tt := range map[string]struct {
		answer string
		status int
	}{
		"missing field": {answer: `{"data":{"balance":1}}`},
		"null":          {answer: strings.Replace(customAnswer, "4711", "null", 1)},
		"no number":     {answer: strings.Replace(customAnswer, "12.5", `"free"`, 1)},
		"huge exponent": {answer: strings.Replace(customAnswer, "12.5", "1e999999999", 1)},
		"no date":       {answer: strings.Replace(customAnswer, "2030-02-10T23:00:00-05:00", "soon", 1)},
		"bad currency":  {answer: strings.Replace(customAnswer, "usd", "dollar", 1)},
		"no JSON":       {answer: `<html>s3cret-token</html>`},
		"redirect":      {answer: customAnswer, status: http.StatusFound},
		"server error":  {answer: customAnswer, status: http.StatusInternalServerError},
	} {
		t.Run(name, func(t *testing.T) {
			api := &fakeAPI{answers: map[string]string{"GET billing.example.com/api": tt.answer}, status: tt.status}
			_, err := HosterConnector{Driver: HosterCustomHTTP, Config: customConfig()}.Fetch(context.Background(), api.client())
			if err == nil || strings.Contains(err.Error(), "s3cret-token") || len(api.requests) != 1 {
				t.Errorf("got %v after %d requests", err, len(api.requests))
			}
		})
	}
	// Network errors quote the URL, which contains the token here.
	failing := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) { return nil, fmt.Errorf("dial %s", r.URL) })}
	cfg := customConfig()
	cfg.AuthType = AuthQuery
	if _, err := (HosterConnector{Driver: HosterCustomHTTP, Config: cfg}).Fetch(context.Background(), failing); err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("got %v", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestHosterClientRefusesInternalAddresses covers names that resolve to internal addresses, which
// only the check at connect time can see.
func TestHosterClientRefusesInternalAddresses(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	resp, err := NewHosterClient().Get(server.URL)
	if err == nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(err, errHosterAddress) {
		t.Errorf("got %v", err)
	}
}

func TestHosterValidation(t *testing.T) {
	valid := HosterConnector{Name: "Small host", Driver: HosterCustomHTTP, Config: customConfig()}
	if c, err := valid.Normalize(); err != nil || c.Config.HTTPMethod != "GET" || c.Config.AuthType != AuthBearer || c.Config.AmountUnit != AmountUnitMajor {
		t.Fatalf("got %+v, %v", c, err)
	}
	for name, change := range map[string]func(*HosterConnector){
		"driver":          func(c *HosterConnector) { c.Driver = "other" },
		"name":            func(c *HosterConnector) { c.Name = " " },
		"interval":        func(c *HosterConnector) { c.SyncIntervalHours = -1 },
		"no token":        func(c *HosterConnector) { c.Config.APIToken = "" },
		"token newline":   func(c *HosterConnector) { c.Config.APIToken = "a\r\nb" },
		"http":            func(c *HosterConnector) { c.Config.EndpointURL = "http://billing.example.com" },
		"loopback":        func(c *HosterConnector) { c.Config.EndpointURL = "https://127.0.0.1/" },
		"localhost":       func(c *HosterConnector) { c.Config.EndpointURL = "https://localhost./" },
		"mapped loopback": func(c *HosterConnector) { c.Config.EndpointURL = "https://[::ffff:127.0.0.1]/" },
		"private":         func(c *HosterConnector) { c.Config.EndpointURL = "https://10.0.0.1/" },
		"metadata":        func(c *HosterConnector) { c.Config.EndpointURL = "https://169.254.169.254/" },
		"credentials":     func(c *HosterConnector) { c.Config.EndpointURL = "https://a:b@billing.example.com/" },
		"method":          func(c *HosterConnector) { c.Config.HTTPMethod = "DELETE" },
		"auth type":       func(c *HosterConnector) { c.Config.AuthType = "magic" },
		"auth header":     func(c *HosterConnector) { c.Config.AuthHeaderName = "host" },
		"extra header":    func(c *HosterConnector) { c.Config.ExtraHeaders = map[string]string{"X-A": "b\nc"} },
		"path":            func(c *HosterConnector) { c.Config.BalancePath = "data..x" },
		"no reference":    func(c *HosterConnector) { c.Config.InvoiceIDPath, c.Config.NextDuePath = "", "" },
		"no currency":     func(c *HosterConnector) { c.Config.CurrencyPath, c.Config.DefaultCurrency = "", "" },
		"unit":            func(c *HosterConnector) { c.Config.AmountUnit = "cents" },
	} {
		c := valid
		change(&c)
		if _, err := c.Normalize(); !errors.Is(err, ErrInvalid) || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestHosterSecrets(t *testing.T) {
	var l Ledger
	c := HosterConnector{ID: "h", Name: "H", Driver: HosterCustomHTTP, Config: customConfig()}
	c.Config.ExtraHeaders = map[string]string{"X-Secret": "hidden"}
	stored, err := l.AddHoster(c)
	if err != nil {
		t.Fatal(err)
	}
	shown := stored.Redacted()
	if text, _ := json.Marshal(shown); !shown.HasToken || strings.Contains(string(text), "s3cret") || strings.Contains(string(text), "hidden") {
		t.Errorf("a credential is visible: %s", text)
	}
	if stored.Config.ExtraHeaders["X-Secret"] != "hidden" {
		t.Error("redacting changed the original")
	}

	shown.Name = "Renamed"
	kept, err := l.UpdateHoster("h", shown)
	if err != nil || kept.Name != "Renamed" || kept.Config.APIToken != "s3cret-token" || kept.Config.ExtraHeaders["X-Secret"] != "hidden" {
		t.Errorf("got %+v, %v", kept, err)
	}
	// Whoever cannot read the credentials must not be able to have them sent elsewhere.
	shown.Config.EndpointURL = "https://other.example.net/"
	if _, err := l.UpdateHoster("h", shown); !errors.Is(err, ErrInvalid) {
		t.Errorf("the token moved to another host: %v", err)
	}
	shown.Config.APIToken = "new"
	if _, err := l.UpdateHoster("h", shown); !errors.Is(err, ErrInvalid) {
		t.Errorf("a header moved to another host: %v", err)
	}
	shown.Config.ExtraHeaders = nil
	if got, err := l.UpdateHoster("h", shown); err != nil || got.Config.APIToken != "new" {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestApplyHosterSync(t *testing.T) {
	var l Ledger
	server, err := l.AddServer(ServerCost{ID: "s", Name: "web", MonthlyCostCents: 1250, Currency: "EUR", BillingDay: 10, NextPaymentDate: "2030-01-10"}, hosterNow)
	if err != nil {
		t.Fatal(err)
	}
	c := HosterConnector{ID: "h", Name: "H", Driver: HosterHetzner, LinkedServerID: server.ID, Config: HosterConfig{APIToken: "t"}}
	if _, err := l.AddHoster(c); err != nil {
		t.Fatal(err)
	}
	n := 0
	sync := func(err error, invoices ...HosterInvoice) HosterSyncReport {
		t.Helper()
		balance := int64(500)
		report, applyErr := l.ApplyHosterSync("h", HosterSyncResult{&balance, "EUR", invoices}, err, hosterNow, func() string { n++; return fmt.Sprint("e", n) })
		if applyErr != nil {
			t.Fatal(applyErr)
		}
		return report
	}
	invoice := HosterInvoice{"inv-1", "web", 1250, "2030-02-10"}
	if got := sync(nil, invoice); len(got.Recorded) != 1 || got.Recorded[0].Kind != KindExpense || got.Recorded[0].AmountCents != 1250 ||
		got.Connector.LastStatus != HosterStatusOK || *got.Connector.LastBalanceCents != 500 {
		t.Errorf("unexpected first sync: %+v", got)
	}
	if s := l.Servers()[0]; s.NextPaymentDate != "2030-02-10" || s.PaidThrough != "2030-02-09" {
		t.Errorf("the linked server did not move: %+v", s)
	}
	if got := sync(nil, invoice); len(got.Recorded) != 0 || len(got.Invoices) != 1 {
		t.Errorf("an invoice was booked twice: %+v", got)
	}

	// Without an invoice ID, the due date identifies the term, but only while it lies ahead.
	dated := HosterInvoice{ServerName: "web", AmountCents: 700, NextDueDate: "2030-03-10"}
	if got := sync(nil, dated); len(got.Recorded) != 1 {
		t.Errorf("a term was not booked: %+v", got)
	}
	overdue := dated
	overdue.NextDueDate = "2030-01-15"
	if got := sync(nil, dated, overdue, HosterInvoice{ExternalRef: "free"}, HosterInvoice{AmountCents: 5}); len(got.Recorded) != 0 {
		t.Errorf("unexpected bookings: %+v", got.Recorded)
	}
	if got := sync(nil, HosterInvoice{ExternalRef: strings.Repeat("ü ", 200), AmountCents: 1}); len(got.Recorded) != 1 || !ValidRef(got.Recorded[0].ExternalRef) {
		t.Errorf("an unusual reference: %+v", got)
	}

	failed := sync(errors.New("offline"), invoice)
	if failed.Connector.LastStatus != HosterStatusError || failed.Connector.LastError != "offline" || *failed.Connector.LastBalanceCents != 500 {
		t.Errorf("unexpected failure: %+v", failed.Connector)
	}
	if _, totals := l.Summary(10); totals[0].ExpenseCents != 1250+700+1 {
		t.Errorf("unexpected expenses: %+v", totals)
	}
	if _, err := l.DeleteServer("s"); err != nil || l.Hosters()[0].LinkedServerID != "" {
		t.Errorf("the link survived the server: %v", err)
	}
	if _, err := l.ApplyHosterSync("gone", HosterSyncResult{}, nil, hosterNow, nil); !errors.Is(err, ErrHosterNotFound) {
		t.Errorf("got %v", err)
	}
}

func TestHosterSyncDue(t *testing.T) {
	last := hosterNow.Add(-2 * time.Hour)
	for _, tt := range []struct {
		c    HosterConnector
		want bool
	}{
		{HosterConnector{Enabled: true, SyncIntervalHours: 2}, true},
		{HosterConnector{Enabled: true, SyncIntervalHours: 2, LastSyncAt: &last}, true},
		{HosterConnector{Enabled: true, SyncIntervalHours: 3, LastSyncAt: &last}, false},
		{HosterConnector{Enabled: true}, false},
		{HosterConnector{SyncIntervalHours: 2}, false},
	} {
		if got := tt.c.SyncDue(hosterNow); got != tt.want {
			t.Errorf("%+v: got %t", tt.c, got)
		}
	}
}
