package api

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NeciMNK/orbita/internal/billing"
	"github.com/NeciMNK/orbita/internal/protocol"
)

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

const hosterBody = `{"name":"Small host","driver":"custom_http","enabled":true,"sync_interval_hours":6,"linked_server_id":%q,"config":{
	"endpoint_url":"https://billing.example.com/v1/account","auth_type":"header","api_token":%q,"extra_headers":{"X-Account":"hidden-7"},
	"default_currency":"EUR","balance_path":"data.balance","amount_path":"data.cost","next_due_path":"data.due","invoice_id_path":"data.invoice"}}`

func TestHosterConnectors(t *testing.T) {
	p := newPanel(t)
	answer, requests := `{"data":{"balance":"40.00","cost":12.5,"due":"2031-05-10","invoice":"A-1"}}`, 0
	client := &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		requests++
		if r.Header.Get("X-API-Key") != "s3cret" || r.Header.Get("X-Account") != "hidden-7" {
			t.Errorf("the credentials are missing: %v", r.Header)
		}
		rec := httptest.NewRecorder()
		_, _ = io.WriteString(rec, answer)
		return rec.Result(), nil
	})}
	p.handler = NewHandler(Options{
		Registry: protocol.NewRegistry(), Store: p.store, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), disableAuth: true, HosterClient: client,
	})
	if drivers := call[[]hosterDriver](p.testAPI, "GET", "/billing/hoster-drivers", "", http.StatusOK); len(drivers) != 4 || drivers[3].ID != "custom_http" {
		t.Errorf("unexpected drivers: %+v", drivers)
	}
	server := call[billing.ServerCost](p.testAPI, "POST", "/ledger/servers",
		`{"name":"web","monthly_cost_cents":1250,"currency":"EUR","billing_day":10,"next_payment_date":"2031-04-10"}`, http.StatusCreated)
	created := call[billing.HosterConnector](p.testAPI, "POST", "/billing/hosters", fmt.Sprintf(hosterBody, server.ID, "s3cret"), http.StatusCreated)
	if !created.HasToken || created.LastSyncAt != nil || created.LinkedServerID != server.ID {
		t.Errorf("unexpected connector: %+v", created)
	}
	path := "/billing/hosters/" + created.ID

	first := call[billing.HosterSyncReport](p.testAPI, "POST", path+"/sync", "", http.StatusOK)
	if len(first.Recorded) != 1 || first.Recorded[0].AmountCents != 1250 || first.Connector.LastStatus != billing.HosterStatusOK || *first.Connector.LastBalanceCents != 4000 {
		t.Errorf("unexpected sync: %+v", first)
	}
	if again := call[billing.HosterSyncReport](p.testAPI, "POST", path+"/sync", "", http.StatusOK); len(again.Recorded) != 0 {
		t.Errorf("booked twice: %+v", again)
	}
	if s := p.store.ServerCosts().Servers[0]; s.NextPaymentDate != "2031-05-10" {
		t.Errorf("the linked server did not move: %+v", s)
	}

	// Leaving the token out keeps it, and no answer shows a credential.
	updated := p.do("PUT", path, strings.Replace(fmt.Sprintf(hosterBody, "", ""), "hidden-7", "***", 1))
	list := p.do("GET", "/billing/hosters", "")
	for _, rec := range []*httptest.ResponseRecorder{updated, list} {
		if text := rec.Body.String(); rec.Code != http.StatusOK || strings.Contains(text, "s3cret") || strings.Contains(text, "hidden-7") || !strings.Contains(text, `"has_token":true`) {
			t.Errorf("unexpected answer %d: %s", rec.Code, text)
		}
	}
	for _, e := range p.store.RecentAudit(100) {
		if text := fmt.Sprint(e.Payload); strings.Contains(text, "s3cret") || strings.Contains(text, "billing.example.com") {
			t.Errorf("the audit log reveals too much: %s", text)
		}
	}

	// The credentials, the state and the references survive a restart.
	next := p.restart()
	if got := next.store.Hosters(); !reflect.DeepEqual(got, p.store.Hosters()) {
		t.Errorf("after the restart: %+v", got)
	}
	if report, err := next.store.SyncHoster(t.Context(), created.ID, client, Actor{}); err != nil || len(report.Recorded) != 0 || report.Connector.LastStatus != billing.HosterStatusOK {
		t.Errorf("sync after the restart: %+v, %v", report, err)
	}

	// The background job only asks when it is time.
	now := testNow
	p.store.now = func() time.Time { return now }
	call[billing.HosterSyncReport](p.testAPI, "POST", path+"/sync", "", http.StatusOK)
	logger, before := slog.New(slog.NewTextHandler(io.Discard, nil)), requests
	p.store.syncDueHosters(t.Context(), client, logger)
	if requests != before {
		t.Error("synced too early")
	}
	now, answer = now.Add(6*time.Hour), `{}`
	p.store.syncDueHosters(t.Context(), client, logger)
	if got := p.store.Hosters()[0]; requests != before+1 || got.LastStatus != billing.HosterStatusError || got.LastError == "" || *got.LastBalanceCents != 4000 {
		t.Errorf("unexpected background sync: %+v", got)
	}

	call[any](p.testAPI, "DELETE", path, "", http.StatusOK)
	for _, route := range []string{"PUT " + path, "DELETE " + path, "POST " + path + "/sync"} {
		method, target, _ := strings.Cut(route, " ")
		p.wantError(method, target, `{}`, http.StatusNotFound)
	}
	p.wantError("POST", "/billing/hosters", fmt.Sprintf(hosterBody, unknownID, "x"), http.StatusBadRequest)
	p.wantError("POST", "/billing/hosters", strings.Replace(fmt.Sprintf(hosterBody, "", "x"), "billing.example.com", "127.0.0.1", 1), http.StatusBadRequest)
}

func TestHosterAndTelegramPermissions(t *testing.T) {
	a := newAuthAPI(t)
	const ok, denied, invalid, missing = http.StatusOK, http.StatusForbidden, http.StatusBadRequest, http.StatusNotFound
	for role, want := range map[string]struct{ write, item, settings int }{
		"owner": {invalid, missing, invalid}, "operator": {invalid, missing, denied}, "viewer": {denied, denied, denied},
	} {
		c := a.login(role)
		for _, path := range []string{"/billing/hosters", "/billing/hoster-drivers", "/billing/pending-payments", "/settings/telegram"} {
			c.want("GET", path, "", ok)
		}
		c.want("POST", "/billing/hosters", `{}`, want.write)
		c.want("POST", "/billing/pending-payments", `{}`, want.write)
		c.want("POST", "/billing/hosters/"+unknownID+"/sync", `{}`, want.item)
		c.want("POST", "/billing/pending-payments/"+unknownID+"/approve", `{}`, want.item)
		c.want("POST", "/billing/pending-payments/"+unknownID+"/reject", `{}`, want.item)
		c.want("PUT", "/settings/telegram", `{"enabled_languages":["xx"]}`, want.settings)
	}
}
