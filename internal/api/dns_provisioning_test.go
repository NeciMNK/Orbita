package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/NeciMNK/orbita/internal/dns"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/pki"
	"github.com/NeciMNK/orbita/internal/protocol"
)

const (
	dnsZone     = "0123456789abcdef0123456789abcdef"
	dnsToken    = "hunter2-dns-token"
	dnsPath     = "/settings/dns-provisioning"
	dnsSettings = `{"enabled":true,"provider":"cloudflare","base_domain":"Example.com","zone_id":"` + dnsZone + `","api_token":"` + dnsToken + `"}`
)

// fakeNodeDNS records what is published and fails for the addresses in reject.
type fakeNodeDNS struct {
	mu      sync.Mutex
	tokens  []string
	records []dns.AddressRecord
	reject  map[string]bool
}

func (f *fakeNodeDNS) UpsertAddress(_ context.Context, record dns.AddressRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.reject[record.IP.String()] {
		return errors.New("secret provider detail")
	}
	f.records = append(f.records, record)
	return nil
}

type dnsAPI struct {
	*testAPI
	hub      *nodecontrol.Hub
	provider *fakeNodeDNS
	log      *bytes.Buffer
}

func newDNSAPI(t *testing.T) *dnsAPI {
	t.Helper()
	registry, err := protocol.NewBuiltinRegistry()
	if err != nil {
		t.Fatal(err)
	}
	ca, err := pki.NewCA("test")
	if err != nil {
		t.Fatal(err)
	}
	// With an endpoint, unlike newTestHub, so that the hub issues join tokens.
	hub, err := nodecontrol.NewHub(nodecontrol.HubOptions{CA: ca, Drivers: registry, MasterEndpoints: []string{"m1.example.com:8443"}})
	if err != nil {
		t.Fatal(err)
	}
	a := &dnsAPI{testAPI: newTestAPI(t), hub: hub, provider: &fakeNodeDNS{}, log: &bytes.Buffer{}}
	a.handler = NewHandler(Options{
		Registry: registry, Store: a.store, Nodes: a.hub, disableAuth: true, Logger: slog.New(slog.NewTextHandler(a.log, nil)),
		NodeDNS: func(token string) (dns.Provider, error) {
			a.provider.mu.Lock()
			defer a.provider.mu.Unlock()
			a.provider.tokens = append(a.provider.tokens, token)
			return a.provider, nil
		},
	})
	return a
}

func (a *dnsAPI) configure(body string) dnsProvisioningInfo {
	a.t.Helper()
	return call[dnsProvisioningInfo](a.testAPI, "PUT", dnsPath, body, http.StatusOK)
}

func (a *dnsAPI) create(body string) createdNode {
	a.t.Helper()
	return call[createdNode](a.testAPI, "POST", "/nodes", body, http.StatusCreated)
}

func TestDNSProvisioningSettings(t *testing.T) {
	a := newDNSAPI(t)
	if got := call[dnsProvisioningInfo](a.testAPI, "GET", dnsPath, "", http.StatusOK); got != (dnsProvisioningInfo{SubdomainTemplate: dns.DefaultTemplate}) {
		t.Errorf("unexpected defaults: %+v", got)
	}
	want := dnsProvisioningInfo{
		Enabled: true, Provider: "cloudflare", BaseDomain: "example.com", ZoneID: dnsZone, APITokenSet: true, SubdomainTemplate: dns.DefaultTemplate,
	}
	if got := a.configure(dnsSettings); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	// No way out for the token: neither field nor value.
	for _, rec := range []string{a.do("GET", dnsPath, "").Body.String(), a.do("PUT", dnsPath, dnsSettings).Body.String()} {
		if strings.Contains(rec, dnsToken) || strings.Contains(rec, `"api_token"`) {
			t.Errorf("the response contains the token: %s", rec)
		}
	}

	// A missing token is kept, an empty one removed.
	if got := a.configure(`{"base_domain":"example.org","subdomain_template":"n{n}.{cc}"}`); !got.APITokenSet || got.Enabled || got.SubdomainTemplate != "n{n}.{cc}" {
		t.Errorf("unexpected settings: %+v", got)
	}
	if a.store.DNSProvisioning().APIToken != dnsToken {
		t.Error("the token was lost")
	}
	if got := a.configure(`{"base_domain":"example.org","api_token":""}`); got.APITokenSet || a.store.DNSProvisioning().APIToken != "" {
		t.Errorf("the token was not removed: %+v", got)
	}

	before := a.store.DNSProvisioning()
	for _, body := range []string{
		`{"enabled":true}`, `{"provider":"x"}`, `{"base_domain":"x"}`, `{"zone_id":"x"}`, `{"api_token":"a b"}`, `{"subdomain_template":"{cc}"}`, `{"enabled":"yes"}`,
	} {
		a.wantError("PUT", dnsPath, body, http.StatusBadRequest)
	}
	if a.store.DNSProvisioning() != before {
		t.Error("a refused request changed the settings")
	}
	if audit, _ := json.Marshal(a.store.AuditLog()); !bytes.Contains(audit, []byte("settings.dns_provisioning.update")) || bytes.Contains(audit, []byte(dnsToken)) {
		t.Errorf("unexpected audit log: %s", audit)
	}
}

func TestDNSProvisioningPermissions(t *testing.T) {
	a := newScopedAPI(t)
	a.owner.want("PUT", dnsPath, `{"base_domain":"example.com"}`, http.StatusOK)
	const next = `{"country_code":"DE"}`
	a.owner.want("POST", "/dns/next-subdomain", next, http.StatusOK)
	operator, viewer := a.login("operator"), a.login("viewer")
	operator.want("GET", dnsPath, "", http.StatusOK)
	operator.want("PUT", dnsPath, `{}`, http.StatusForbidden)
	operator.want("POST", "/dns/next-subdomain", next, http.StatusOK)
	viewer.want("GET", dnsPath, "", http.StatusOK)
	viewer.want("POST", "/dns/next-subdomain", next, http.StatusForbidden)
	limited := a.limited("node_admin")
	limited.want("GET", dnsPath, "", http.StatusForbidden)
	limited.want("PUT", dnsPath, `{}`, http.StatusForbidden)
	limited.want("POST", "/dns/next-subdomain", next, http.StatusOK)
	(&client{authAPI: a.authAPI, ip: "192.0.2.1"}).want("POST", "/dns/next-subdomain", next, http.StatusUnauthorized)
}

func TestNextSubdomain(t *testing.T) {
	a := newDNSAPI(t)
	const path = "/dns/next-subdomain"
	a.wantError("POST", path, `{"country_code":"DE"}`, http.StatusConflict) // no base domain
	a.configure(`{"base_domain":"example.com"}`)
	next := func(country string) dns.Name {
		t.Helper()
		return call[dns.Name](a.testAPI, "POST", path, fmt.Sprintf(`{"country_code":%q}`, country), http.StatusOK)
	}
	want := func(number int) {
		t.Helper()
		label := fmt.Sprintf("de-node-%d", number)
		if got := next("DE"); got != (dns.Name{FQDN: label + ".example.com", Label: label, Number: number}) {
			t.Errorf("got %+v, want number %d", got, number)
		}
	}
	want(1)
	want(1) // a preview reserves nothing
	a.create(`{"name":"a","domain":"DE-node-1.example.com"}`)
	want(2)
	a.create(`{"name":"b","address":"de-node-2.example.com"}`)
	want(3)
	a.addHost(Host{Name: "h", Domain: "de-node-3.example.com", StandbyDomains: []string{"de-node-4.example.com"}})
	want(5)
	// The node of an open join token does not exist yet, but will.
	if _, err := a.hub.CreateJoinToken("", nodecontrol.NodeSpec{Name: "c", Domain: "de-node-5.example.com"}, 0); err != nil {
		t.Fatal(err)
	}
	want(6)
	if got := next("nl"); got.Number != 1 {
		t.Errorf("another country continues the numbers: %+v", got)
	}
	for _, body := range []string{`{}`, `{"country_code":"DEU"}`, `{"country_code":"."}`} {
		a.wantError("POST", path, body, http.StatusBadRequest)
	}
}

func TestCreateNodeAssignsName(t *testing.T) {
	a := newDNSAPI(t)
	a.configure(dnsSettings)

	first := a.create(`{"name":"a","country_code":"DE","auto_dns":true,"ip":"8.8.8.8","ipv6":"2606:4700:4700:0::1111"}`)
	if first.Domain != "de-node-1.example.com" || first.Address != "8.8.8.8" || first.DNS == nil ||
		!slices.Equal(first.DNS.Records, []string{"A", "AAAA"}) || first.DNS.Warning != "" || first.DNS.FQDN != first.Domain {
		t.Errorf("unexpected node: %+v %+v", first.Node, first.DNS)
	}
	if len(a.provider.records) != 2 || a.provider.records[1].Name != first.Domain || a.provider.records[1].ZoneID != dnsZone ||
		a.provider.records[1].IP.String() != "2606:4700:4700::1111" || a.provider.records[0].Proxied || a.provider.tokens[0] != dnsToken {
		t.Errorf("unexpected records: %+v with %v", a.provider.records, a.provider.tokens)
	}
	// Without auto_dns the settings decide, and an IP in address is enough.
	second := a.create(`{"name":"b","country_code":"de","address":"[2606:4700:4700::1001]"}`)
	if second.Domain != "de-node-2.example.com" || second.Address != "2606:4700:4700::1001" || !slices.Equal(second.DNS.Records, []string{"AAAA"}) {
		t.Errorf("unexpected node: %+v %+v", second.Node, second.DNS)
	}
	if nodes := a.hub.Nodes(); len(nodes) != 2 || nodes[0].Domain != first.Domain {
		t.Errorf("the domain was not stored: %+v", nodes)
	}

	for name, body := range map[string]string{
		"refused":     `{"name":"c","country_code":"DE","auto_dns":false}`,
		"no country":  `{"name":"d"}`,
		"own domain":  `{"name":"e","country_code":"DE","domain":"own.example.net"}`,
		"own address": `{"name":"f","country_code":"DE","address":"own.example.net"}`,
	} {
		if got := a.create(body); got.DNS != nil || strings.Contains(got.Domain, "node") {
			t.Errorf("%s: a name was assigned: %+v", name, got)
		}
	}
	a.configure(`{"base_domain":"example.com"}`) // switched off
	if got := a.create(`{"name":"g","country_code":"DE"}`); got.DNS != nil {
		t.Errorf("a name was assigned while the setting is off: %+v", got.DNS)
	}
	if got := a.create(`{"name":"h","country_code":"DE","auto_dns":true}`); got.Domain != "de-node-3.example.com" || got.DNS.Warning == "" || got.DNS.Records == nil {
		t.Errorf("an explicit request was not followed: %+v", got)
	}
}

func TestCreateNodeWithoutRecords(t *testing.T) {
	for name, tt := range map[string]struct{ settings, node string }{
		"no provider": {`{"enabled":true,"base_domain":"example.com"}`, `"ip":"8.8.8.8"`},
		"no token":    {`{"enabled":true,"base_domain":"example.com","provider":"cloudflare","zone_id":"` + dnsZone + `"}`, `"ip":"8.8.8.8"`},
		"no zone":     {`{"enabled":true,"base_domain":"example.com","provider":"cloudflare","api_token":"x"}`, `"ip":"8.8.8.8"`},
		"no IP":       {dnsSettings, `"role":"direct"`},
		"private IP":  {dnsSettings, `"ip":"10.0.0.1"`},
	} {
		t.Run(name, func(t *testing.T) {
			a := newDNSAPI(t)
			a.configure(tt.settings)
			got := a.create(`{"name":"a","country_code":"DE",` + tt.node + `}`)
			if got.Domain != "de-node-1.example.com" || got.DNS.Warning == "" || len(got.DNS.Records) != 0 || len(a.provider.records) != 0 {
				t.Errorf("unexpected result: %+v %+v", got.Node, got.DNS)
			}
		})
	}
}

func TestCreateNodeDNSFailure(t *testing.T) {
	a := newDNSAPI(t)
	a.configure(dnsSettings)
	a.provider.reject = map[string]bool{"2606:4700:4700::1111": true}
	const body = `{"name":"a","country_code":"DE","ip":"8.8.8.8","ipv6":"2606:4700:4700::1111"%s}`

	// Asked for explicitly: a clean error and no node.
	rec := a.do("POST", "/nodes", fmt.Sprintf(body, `,"auto_dns":true`))
	if rec.Code != http.StatusBadGateway || len(a.hub.Nodes()) != 0 {
		t.Fatalf("status %d with %d nodes: %s", rec.Code, len(a.hub.Nodes()), rec.Body)
	}
	// By the setting: the node exists and the answer says what is missing. It gets the same number.
	warned := a.do("POST", "/nodes", fmt.Sprintf(body, ""))
	got := decode[createdNode](t, warned)
	if warned.Code != http.StatusCreated || got.Domain != "de-node-1.example.com" || got.DNS.Warning == "" || !slices.Equal(got.DNS.Records, []string{"A"}) {
		t.Errorf("unexpected result: %d %s", warned.Code, warned.Body)
	}
	for _, answer := range []string{rec.Body.String(), warned.Body.String()} {
		if strings.Contains(answer, "secret provider detail") {
			t.Errorf("the answer contains the error of the provider: %s", answer)
		}
	}
	if log := a.log.String(); !strings.Contains(log, "secret provider detail") || strings.Contains(log, dnsToken) {
		t.Errorf("unexpected log: %s", log)
	}
}

func TestCreateNodeDNSRejects(t *testing.T) {
	a := newDNSAPI(t)
	a.wantError("POST", "/nodes", `{"name":"a","country_code":"DE","auto_dns":true}`, http.StatusConflict) // no base domain
	a.configure(dnsSettings)
	for _, fields := range []string{
		`"auto_dns":true`, `"auto_dns":true,"country_code":"DEU"`, `"auto_dns":true,"country_code":"DE","domain":"a.example.com"`,
		`"auto_dns":true,"country_code":"DE","ip":"192.168.1.1"`, `"auto_dns":true,"country_code":"DE","ipv6":"fd00::1"`,
		`"ip":"x"`, `"ip":"2606:4700:4700::1111"`, `"ipv6":"8.8.8.8"`, `"ipv6":"::ffff:8.8.8.8"`, `"ipv6":"fe80::1%eth0"`, `"domain":"8.8.8.8"`, `"domain":"a"`,
	} {
		a.wantError("POST", "/nodes", `{"name":"a",`+fields+`}`, http.StatusBadRequest)
	}
	// Whatever refuses the node must do so before anything is published.
	a.create(`{"name":"taken"}`)
	a.wantError("POST", "/nodes", `{"name":"taken","country_code":"DE","auto_dns":true,"ip":"8.8.8.8"}`, http.StatusConflict)
	a.wantError("POST", "/nodes", `{"name":" x","country_code":"DE","auto_dns":true,"ip":"8.8.8.8"}`, http.StatusBadRequest)
	if len(a.provider.records) != 0 || len(a.hub.Nodes()) != 1 {
		t.Errorf("records %+v and nodes %+v were left behind", a.provider.records, a.hub.Nodes())
	}
}

func TestConcurrentNodesGetDifferentNames(t *testing.T) {
	a := newDNSAPI(t)
	a.configure(dnsSettings)
	const count = 20
	var group sync.WaitGroup
	for i := range count {
		group.Add(1)
		go func() {
			defer group.Done()
			if rec := a.do("POST", "/nodes", fmt.Sprintf(`{"name":"n%d","country_code":"DE","ip":"8.8.8.8"}`, i)); rec.Code != http.StatusCreated {
				t.Errorf("status %d: %s", rec.Code, rec.Body)
			}
		}()
	}
	group.Wait()
	domains := make(map[string]bool)
	for _, n := range a.hub.Nodes() {
		domains[n.Domain] = true
	}
	if len(domains) != count || !domains[fmt.Sprintf("de-node-%d.example.com", count)] {
		t.Errorf("unexpected names: %v", domains)
	}
}

func TestPersistDNSProvisioning(t *testing.T) {
	p := newPanel(t)
	call[any](p.testAPI, "PUT", dnsPath, dnsSettings, http.StatusOK)
	node := call[createdNode](p.testAPI, "POST", "/nodes", `{"name":"a","country_code":"DE"}`, http.StatusCreated)
	next := p.restart()
	if got := next.store.DNSProvisioning(); got != p.store.DNSProvisioning() || got.APIToken != dnsToken {
		t.Error("the settings did not survive the restart")
	}
	if nodes := next.hub.Nodes(); len(nodes) != 1 || nodes[0].Domain != node.Domain || node.Domain == "" {
		t.Errorf("unexpected nodes: %+v", nodes)
	}

	// Files of older versions lack the section; damaged settings must not be guessed.
	path := filepath.Join(p.dir, stateFile)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		section any
		ok      bool
	}{{nil, true}, {map[string]any{"provider": "x"}, false}} {
		var doc map[string]any
		if err := json.Unmarshal(data, &doc); err != nil {
			t.Fatal(err)
		}
		if delete(doc, "dns_provisioning"); tt.section != nil {
			doc["dns_provisioning"] = tt.section
		}
		changed, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, changed, 0o600); err != nil {
			t.Fatal(err)
		}
		old, err := openPanel(t, p.dir, p.ca)
		if (err == nil) != tt.ok {
			t.Fatalf("section %v: %v", tt.section, err)
		}
		if tt.ok && old.store.DNSProvisioning() != dns.DefaultSettings() {
			t.Errorf("unexpected defaults: %+v", old.store.DNSProvisioning())
		}
	}
}
