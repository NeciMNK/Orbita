package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NeciMNK/orbita/internal/acme"
	"github.com/NeciMNK/orbita/internal/netproxy"
	"github.com/NeciMNK/orbita/internal/protocol"
)

const zoneID = "0123456789abcdef0123456789abcdef"

// newOutboundAPI is newAuthAPI with an outbound proxy and a certificate manager, whose
// authority refuses everything. The real flow is tested in internal/acme.
func newOutboundAPI(t *testing.T) *authAPI {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	proxy, err := netproxy.NewManager(netproxy.Config{}, filepath.Join(t.TempDir(), "proxy.json"))
	if err != nil {
		t.Fatal(err)
	}
	authority := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(authority.Close)
	certificates, err := acme.New(context.Background(), acme.Options{
		DataDir: t.TempDir(), DirectoryURL: authority.URL, CloudflareURL: authority.URL, Logger: logger,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(certificates.Close)
	a := newAuthAPI(t)
	a.handler = NewHandler(Options{
		Registry: protocol.NewRegistry(), Store: a.store, Logger: logger, Proxy: proxy, Certificates: certificates,
	})
	return a
}

// auditActions returns the actions with the given prefix, and fails if an entry contains secret.
func (a *authAPI) auditActions(prefix, secret string) string {
	a.t.Helper()
	var actions []string
	for _, e := range a.store.AuditLog() {
		data, err := json.Marshal(e)
		if err != nil {
			a.t.Fatal(err)
		}
		if strings.Contains(string(data), secret) {
			a.t.Errorf("the audit log contains a secret: %s", data)
		}
		if strings.HasPrefix(e.Action, prefix) {
			actions = append(actions, e.Action)
		}
	}
	return strings.Join(actions, " ")
}

func TestProxySettings(t *testing.T) {
	a := newOutboundAPI(t)
	const path = "/settings/proxy"
	const body = `{"enabled":true,"url":"socks5h://user:hunter2@proxy.example.com:1080","no_proxy":["lan.example.com"]}`
	(&client{authAPI: a, ip: "192.0.2.9"}).want("GET", path, "", http.StatusUnauthorized)
	for _, role := range []string{"viewer", "operator"} {
		a.login(role).want("PUT", path, body, http.StatusForbidden)
	}
	owner := a.login("owner")
	for _, invalid := range []string{
		`{}`, `{"url":""}`, `{"enabled":true,"url":""}`, `{"enabled":true,"url":"ftp://user:hunter2@x"}`, `{"enabled":false,"no_proxy":["a b"]}`,
	} {
		if text := owner.want("PUT", path, invalid, http.StatusBadRequest).Body.String(); strings.Contains(text, "hunter2") {
			t.Errorf("the error contains the password: %s", text)
		}
	}
	if got := a.auditActions("settings.", "hunter2"); got != "" {
		t.Errorf("refused changes were audited: %s", got)
	}

	saved := owner.want("PUT", path, body, http.StatusOK).Body.String()
	shown := a.login("viewer").want("GET", path, "", http.StatusOK).Body.String()
	if saved != shown || !strings.Contains(shown, "user:***@proxy.example.com") || strings.Contains(shown, "hunter2") {
		t.Errorf("unexpected setting: saved %s, shown %s", saved, shown)
	}
	// The UI sends the masked URL back when only another field was changed.
	owner.want("PUT", path, strings.Replace(shown, "true", "false", 1), http.StatusOK)
	if got := a.auditActions("settings.", "hunter2"); got != "settings.proxy.update settings.proxy.update" {
		t.Errorf("unexpected audit entries: %s", got)
	}
}

func TestCertificates(t *testing.T) {
	a := newOutboundAPI(t)
	const path = "/certificates"
	const body = `{"domains":["example.com","*.example.com"],"dns_zone_id":"` + zoneID + `","cloudflare_api_token":"hunter2"}`
	(&client{authAPI: a, ip: "192.0.2.9"}).want("GET", path, "", http.StatusUnauthorized)
	viewer, operator, owner := a.login("viewer"), a.login("operator"), a.login("owner")
	viewer.want("POST", path, body, http.StatusForbidden)
	operator.want("POST", path, `{"domains":["192.0.2.1"],"dns_zone_id":"`+zoneID+`","cloudflare_api_token":"hunter2"}`, http.StatusBadRequest)
	operator.want("POST", path, `{"domains":["example.com"],"dns_zone_id":"x","cloudflare_api_token":"hunter2"}`, http.StatusBadRequest)
	operator.want("POST", path, `{"domains":["example.com"],"dns_zone_id":"`+zoneID+`"}`, http.StatusBadRequest) // no token

	operator.want("POST", path, strings.Replace(body, "{", `{"apply_to_sub":true,"staging":true,`, 1), http.StatusBadRequest)

	rec := operator.want("POST", path, body, http.StatusAccepted)
	if strings.Contains(rec.Body.String(), "hunter2") {
		t.Errorf("the response contains the token: %s", rec.Body)
	}
	created := decode[acme.Certificate](t, rec)
	if !created.AutoRenew || created.Status != acme.StatusPending {
		t.Errorf("unexpected certificate: %+v", created)
	}
	// waitFailed waits until the refusal of the authority has arrived.
	waitFailed := func() {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			rec := viewer.want("GET", path, "", http.StatusOK)
			if strings.Contains(rec.Body.String(), "hunter2") {
				t.Fatalf("the list contains the token: %s", rec.Body)
			}
			list := decode[[]acme.Certificate](t, rec)
			if len(list) == 1 && list[0].Status == acme.StatusError && list[0].LastError != "" {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("unexpected certificates: %+v", list)
			}
		}
	}
	waitFailed()

	item := path + "/" + created.ID
	viewer.want("POST", item+"/renew", `{}`, http.StatusForbidden)
	operator.want("POST", item+"/renew", `{"apply_to_sub":true}`, http.StatusAccepted)
	waitFailed()
	if list := decode[[]acme.Certificate](t, viewer.want("GET", path, "", http.StatusOK)); !list[0].ApplyToSub || a.store.SubSettings().TLSCertPath != "" {
		t.Errorf("a failed certificate was applied, or the wish was forgotten: %+v", list)
	}
	// Taking the certificate away works even though the order fails.
	a.store.ApplySubTLS(created)
	operator.want("POST", item+"/renew", `{"apply_to_sub":false}`, http.StatusAccepted)
	if got := a.store.SubSettings().TLSCertPath; got != "" {
		t.Errorf("the certificate is still in use: %s", got)
	}
	waitFailed()
	a.store.ApplySubTLS(created) // to be cleared by the deletion
	operator.want("POST", path+"/cert-unknown/renew", `{}`, http.StatusNotFound)
	operator.want("DELETE", item, "", http.StatusForbidden)
	owner.want("DELETE", item, "", http.StatusOK)
	owner.want("DELETE", item, "", http.StatusNotFound)
	if got := a.store.SubSettings().TLSCertPath; got != "" {
		t.Errorf("a deleted certificate is still in use: %s", got)
	}
	if got := a.auditActions("certificate.", "hunter2"); got != "certificate.create certificate.renew certificate.renew certificate.delete" {
		t.Errorf("unexpected audit entries: %s", got)
	}
}
