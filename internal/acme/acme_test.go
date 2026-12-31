package acme

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testZone  = "0123456789abcdef0123456789abcdef"
	testToken = "cf-secret-token"
	day       = 24 * time.Hour
)

// fakeCloudflare is the part of the Cloudflare API that the package uses.
type fakeCloudflare struct {
	*httptest.Server
	mu      sync.Mutex
	next    int
	records map[string][2]string // name and value by ID
	names   []string             // of all records ever created
	reject  bool                 // refuse to create records and quote the token in the message
}

func newFakeCloudflare(t *testing.T) *fakeCloudflare {
	f := &fakeCloudflare{records: make(map[string][2]string)}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /zones/{zone}/dns_records", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var req struct {
			Type, Name, Content string
			TTL                 int
		}
		err := json.NewDecoder(r.Body).Decode(&req)
		if err != nil || req.Type != "TXT" || req.TTL != 60 || r.PathValue("zone") != testZone {
			t.Errorf("unexpected record in zone %s: %+v (%v)", r.PathValue("zone"), req, err)
		}
		auth := r.Header.Get("Authorization")
		if f.reject || auth != "Bearer "+testToken {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprintf(w, `{"success":false,"errors":[{"code":10000,"message":"bad header %s"}]}`, auth)
			return
		}
		f.next++
		id := fmt.Sprintf("%032x", f.next)
		f.records[id] = [2]string{req.Name, req.Content}
		f.names = append(f.names, req.Name)
		fmt.Fprintf(w, `{"success":true,"errors":[],"result":{"id":%q}}`, id)
	})
	mux.HandleFunc("DELETE /zones/{zone}/dns_records/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.records, r.PathValue("id"))
		fmt.Fprint(w, `{"success":true,"errors":[],"result":{"id":"x"}}`)
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

func (f *fakeCloudflare) has(name, value string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.records {
		if r == [2]string{name, value} {
			return true
		}
	}
	return false
}

// state returns the number of remaining records and the names of all created ones.
func (f *fakeCloudflare) state() (int, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.records), slices.Clone(f.names)
}

// fakeCA is an ACME server for one order at a time. It verifies signatures, nonces and TXT
// records like a real one.
type fakeCA struct {
	*httptest.Server
	t       *testing.T
	dns     *fakeCloudflare
	issuer  *x509.Certificate
	signKey *ecdsa.PrivateKey

	mu          sync.Mutex
	validity    time.Duration // of issued certificates
	failCheck   bool          // reject all challenges
	hang        bool          // leave all challenges pending
	badNonces   int           // number of requests to refuse with badNonce
	wrongKey    bool          // certify another key than requested
	orders      int
	accounts    int // number of newAccount requests
	nonce       int
	nonces      map[string]bool
	accountKey  *ecdsa.PublicKey
	domains     []string
	auth        []string // status per domain
	orderStatus string
	chain       []byte
}

func newFakeCA(t *testing.T, dns *fakeCloudflare) *fakeCA {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test CA"}, IsCA: true, BasicConstraintsValid: true,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(1000 * day), KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	ca := &fakeCA{t: t, dns: dns, issuer: issuer, signKey: key, validity: 90 * day, nonces: make(map[string]bool)}
	ca.Server = httptest.NewServer(ca)
	t.Cleanup(ca.Close)
	return ca
}

// set changes the behaviour while no request is running.
func (ca *fakeCA) set(change func()) {
	ca.mu.Lock()
	defer ca.mu.Unlock()
	change()
}

func (ca *fakeCA) counts() (orders, accounts int) {
	ca.mu.Lock()
	defer ca.mu.Unlock()
	return ca.orders, ca.accounts
}

func (ca *fakeCA) refuse(w http.ResponseWriter, status int, kind, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"type":"urn:ietf:params:acme:error:%s","detail":%q}`, kind, detail)
}

// verify checks the JWS and returns its payload.
func (ca *fakeCA) verify(r *http.Request) (payload []byte, kind string, err error) {
	var jws struct{ Protected, Payload, Signature string }
	if err := json.NewDecoder(r.Body).Decode(&jws); err != nil {
		return nil, "malformed", err
	}
	decode := func(text string) []byte {
		data, decodeErr := base64.RawURLEncoding.DecodeString(text)
		err = errors.Join(err, decodeErr)
		return data
	}
	var header protectedHeader
	err = errors.Join(err, json.Unmarshal(decode(jws.Protected), &header))
	payload = decode(jws.Payload)
	signature := decode(jws.Signature)
	if err != nil {
		return nil, "malformed", err
	}
	if !ca.nonces[header.Nonce] || ca.badNonces > 0 {
		ca.badNonces = max(0, ca.badNonces-1)
		return nil, "badNonce", errors.New("stale nonce")
	}
	delete(ca.nonces, header.Nonce)
	key := ca.accountKey
	if r.URL.Path == "/account" {
		if header.JWK == nil || header.Kid != "" {
			return nil, "malformed", errors.New("newAccount needs a jwk only")
		}
		key = &ecdsa.PublicKey{
			Curve: elliptic.P256(), X: new(big.Int).SetBytes(decode(header.JWK.X)), Y: new(big.Int).SetBytes(decode(header.JWK.Y)),
		}
		ca.accountKey = key
	} else if header.JWK != nil || header.Kid != ca.URL+"/account/1" {
		return nil, "malformed", errors.New("a kid only is needed")
	}
	digest := sha256.Sum256([]byte(jws.Protected + "." + jws.Payload))
	if header.Alg != "ES256" || header.URL != ca.URL+r.URL.Path || len(signature) != 64 || key == nil ||
		!ecdsa.Verify(key, digest[:], new(big.Int).SetBytes(signature[:32]), new(big.Int).SetBytes(signature[32:])) {
		return nil, "unauthorized", errors.New("bad signature")
	}
	return payload, "", nil
}

func (ca *fakeCA) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ca.mu.Lock()
	defer ca.mu.Unlock()
	ca.nonce++
	nonce := fmt.Sprintf("nonce-%d", ca.nonce)
	ca.nonces[nonce] = true
	w.Header().Set("Replay-Nonce", nonce)

	if r.URL.Path == "/directory" {
		fmt.Fprintf(w, `{"newNonce":"%[1]s/nonce","newAccount":"%[1]s/account","newOrder":"%[1]s/order"}`, ca.URL)
		return
	}
	if r.URL.Path == "/nonce" {
		return
	}
	payload, kind, err := ca.verify(r)
	if err != nil {
		if kind != "badNonce" {
			ca.t.Errorf("%s: %v", r.URL.Path, err)
		}
		ca.refuse(w, http.StatusBadRequest, kind, err.Error())
		return
	}

	var index int
	switch path := r.URL.Path; {
	case path == "/account":
		ca.accounts++
		w.Header().Set("Location", ca.URL+"/account/1")
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{"status":"valid"}`)
	case path == "/order":
		var req struct{ Identifiers []identifier }
		if err := json.Unmarshal(payload, &req); err != nil {
			ca.t.Error(err)
		}
		ca.orders++
		ca.domains, ca.auth, ca.orderStatus = nil, nil, "pending"
		for _, id := range req.Identifiers {
			ca.domains, ca.auth = append(ca.domains, id.Value), append(ca.auth, "pending")
		}
		w.Header().Set("Location", ca.URL+"/order/1")
		w.WriteHeader(http.StatusCreated)
		ca.writeOrder(w)
	case path == "/order/1":
		ca.writeOrder(w)
	case path == "/finalize":
		ca.finalize(w, payload)
	case path == "/cert":
		_, _ = w.Write(ca.chain)
	case scan(path, "/auth/%d", &index):
		problem := ""
		if ca.auth[index] == "invalid" {
			problem = `,"error":{"type":"urn:ietf:params:acme:error:dns","detail":"wrong TXT\u0007 record"}`
		}
		fmt.Fprintf(w, `{"status":%q,"identifier":{"type":"dns","value":%q},"challenges":[
			{"type":"http-01","url":"%[3]s/none","token":"x"},{"type":"dns-01","url":"%[3]s/challenge/%[4]d","token":"token-%[4]d"%[5]s}]}`,
			ca.auth[index], strings.TrimPrefix(ca.domains[index], "*."), ca.URL, index, problem)
	case scan(path, "/challenge/%d", &index):
		ca.check(index, payload)
		fmt.Fprint(w, `{"type":"dns-01","status":"processing"}`)
	default:
		ca.t.Errorf("unexpected request for %s", path)
	}
}

func scan(path, format string, index *int) bool {
	n, _ := fmt.Sscanf(path, format, index)
	return n == 1
}

// check looks up the TXT record as the authority would.
func (ca *fakeCA) check(index int, payload []byte) {
	if string(payload) != "{}" {
		ca.t.Errorf("the challenge was answered with %q", payload)
	}
	if ca.hang {
		return
	}
	jwkJSON := fmt.Sprintf(`{"crv":"P-256","kty":"EC","x":"%s","y":"%s"}`,
		base64URL(ca.accountKey.X.FillBytes(make([]byte, 32))), base64URL(ca.accountKey.Y.FillBytes(make([]byte, 32))))
	print := sha256.Sum256([]byte(jwkJSON))
	digest := sha256.Sum256([]byte(fmt.Sprintf("token-%d.%s", index, base64URL(print[:]))))
	name := "_acme-challenge." + strings.TrimPrefix(ca.domains[index], "*.")
	ca.auth[index] = "valid"
	if ca.failCheck || !ca.dns.has(name, base64URL(digest[:])) {
		ca.auth[index], ca.orderStatus = "invalid", "invalid"
	}
	if !slices.ContainsFunc(ca.auth, func(status string) bool { return status != "valid" }) {
		ca.orderStatus = "ready"
	}
}

func (ca *fakeCA) writeOrder(w io.Writer) {
	urls := make([]string, len(ca.domains))
	for i := range urls {
		urls[i] = fmt.Sprintf("%s/auth/%d", ca.URL, i)
	}
	_ = json.NewEncoder(w).Encode(order{
		Status: ca.orderStatus, Authorizations: urls, Finalize: ca.URL + "/finalize", Certificate: ca.URL + "/cert",
	})
}

func (ca *fakeCA) finalize(w http.ResponseWriter, payload []byte) {
	if ca.orderStatus != "ready" {
		ca.refuse(w, http.StatusForbidden, "orderNotReady", "not ready")
		return
	}
	var req struct{ CSR string }
	_ = json.Unmarshal(payload, &req)
	der, _ := base64.RawURLEncoding.DecodeString(req.CSR)
	csr, err := x509.ParseCertificateRequest(der)
	if err != nil || csr.CheckSignature() != nil || !slices.Equal(csr.DNSNames, ca.domains) {
		ca.t.Errorf("bad CSR: %v", err)
		ca.refuse(w, http.StatusBadRequest, "badCSR", "bad CSR")
		return
	}
	var public any = csr.PublicKey
	if ca.wrongKey {
		public = &ca.signKey.PublicKey
	}
	leaf, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(int64(ca.orders) + 1), DNSNames: csr.DNSNames,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(ca.validity),
	}, ca.issuer, public, ca.signKey)
	if err != nil {
		ca.t.Error(err)
	}
	ca.chain = nil
	for _, der := range [][]byte{leaf, ca.issuer.Raw} {
		ca.chain = append(ca.chain, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	}
	ca.orderStatus = "valid"
	ca.writeOrder(w)
}

// env is a manager with both fake servers.
type env struct {
	*Manager
	t    *testing.T
	ca   *fakeCA
	dns  *fakeCloudflare
	opts Options
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dns := newFakeCloudflare(t)
	ca := newFakeCA(t, dns)
	e := &env{t: t, ca: ca, dns: dns, opts: Options{
		DataDir: t.TempDir(), DNSAPIToken: testToken, DirectoryURL: ca.URL + "/directory", CloudflareURL: dns.URL,
		PollInterval: time.Millisecond, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}}
	e.open()
	return e
}

// open starts a manager on the same data directory, like a restart of the panel.
func (e *env) open() {
	e.t.Helper()
	m, err := New(context.Background(), e.opts)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(m.Close)
	e.Manager = m
}

// settle waits for all attempts and returns the certificate with the given ID.
func (e *env) settle(id string) Certificate {
	e.t.Helper()
	e.wg.Wait()
	for _, c := range e.List() {
		if c.ID == id {
			return c
		}
	}
	e.t.Fatalf("no certificate %s", id)
	return Certificate{}
}

func (e *env) create(domains ...string) Certificate {
	e.t.Helper()
	c, err := e.Create(Request{Domains: domains, DNSZoneID: testZone, AutoRenew: true})
	if err != nil {
		e.t.Fatal(err)
	}
	if c.Status != StatusPending || c.NotAfter != nil {
		e.t.Errorf("unexpected new certificate: %+v", c)
	}
	return e.settle(c.ID)
}

func (e *env) wantNoRecords() {
	e.t.Helper()
	if n, _ := e.dns.state(); n != 0 {
		e.t.Errorf("%d TXT records were left behind", n)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestIssueSANAndWildcard(t *testing.T) {
	e := newEnv(t)
	e.ca.set(func() { e.ca.badNonces = 1 }) // must be retried
	c := e.create("Example.com", "*.example.com", "vpn.example.org", "example.com")
	if c.Status != StatusActive || c.LastError != "" || c.NotAfter == nil || time.Until(*c.NotAfter) < 89*day {
		t.Fatalf("unexpected certificate: %+v", c)
	}
	want := []string{"_acme-challenge.example.com", "_acme-challenge.example.com", "_acme-challenge.vpn.example.org"}
	if _, names := e.dns.state(); !slices.Equal(names, want) {
		t.Errorf("got TXT records %v, want %v", names, want)
	}
	e.wantNoRecords()

	pair, err := tls.LoadX509KeyPair(c.CertPath, c.KeyPath)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(pair.Leaf.DNSNames, []string{"example.com", "*.example.com", "vpn.example.org"}) || len(pair.Certificate) != 2 {
		t.Errorf("unexpected chain of %d for %v", len(pair.Certificate), pair.Leaf.DNSNames)
	}
	if runtime.GOOS != "windows" { // which has no such modes
		for path, mode := range map[string]os.FileMode{
			c.CertPath: 0o644, c.KeyPath: 0o600, e.path(c.ID, recordFile): 0o600, filepath.Join(e.dir, "account-prod.key"): 0o600,
		} {
			if info, err := os.Stat(path); err != nil || info.Mode().Perm() != mode {
				t.Errorf("%s: got %v (%v), want %v", path, info.Mode(), err, mode)
			}
		}
	}
}

func TestFailedCheckCleansUp(t *testing.T) {
	e := newEnv(t)
	e.ca.set(func() { e.ca.failCheck = true })
	c := e.create("example.com", "*.example.com")
	if c.Status != StatusError || !strings.Contains(c.LastError, "wrong TXT  record") || c.NotAfter != nil {
		t.Errorf("unexpected certificate: %+v", c)
	}
	if _, names := e.dns.state(); len(names) != 2 {
		t.Errorf("unexpected TXT records: %v", names)
	}
	e.wantNoRecords()

	// The admin repeats it after fixing the cause.
	e.ca.set(func() { e.ca.failCheck = false })
	if _, err := e.Renew(c.ID); err != nil {
		t.Fatal(err)
	}
	if c = e.settle(c.ID); c.Status != StatusActive || c.LastError != "" {
		t.Errorf("unexpected certificate: %+v", c)
	}
}

func TestShutdownCleansUp(t *testing.T) {
	e := newEnv(t)
	e.ca.set(func() { e.ca.hang = true })
	c, err := e.Create(Request{Domains: []string{"example.com"}, DNSZoneID: testZone})
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		if n, _ := e.dns.state(); n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no TXT record was created")
		}
	}
	if _, err := e.Renew(c.ID); !errors.Is(err, ErrBusy) {
		t.Errorf("renew: got %v", err)
	}
	if err := e.Delete(c.ID); !errors.Is(err, ErrBusy) {
		t.Errorf("delete: got %v", err)
	}
	e.Close()
	e.wantNoRecords()
	if _, err := e.Renew(c.ID); err == nil {
		t.Error("a closed manager started an attempt")
	}
	e.open()
	if c = e.settle(c.ID); c.Status != StatusError || !strings.Contains(c.LastError, "interrupted") {
		t.Errorf("unexpected certificate: %+v", c)
	}
}

func TestAutoRenewal(t *testing.T) {
	for _, tt := range []struct {
		name     string
		validity time.Duration
		auto     bool
		want     int // orders in total
	}{
		{"29 days left", 29 * day, true, 2},
		{"31 days left", 31 * day, true, 1},
		{"switched off", 29 * day, false, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			e.ca.set(func() { e.ca.validity = tt.validity })
			c, err := e.Create(Request{Domains: []string{"example.com"}, DNSZoneID: testZone, AutoRenew: tt.auto})
			if err != nil {
				t.Fatal(err)
			}
			old := *e.settle(c.ID).NotAfter
			e.ca.set(func() { e.ca.validity = 90 * day })
			e.renewDue()
			c = e.settle(c.ID)
			if orders, _ := e.ca.counts(); orders != tt.want {
				t.Errorf("got %d orders, want %d", orders, tt.want)
			}
			if renewed := c.NotAfter.After(old); renewed != (tt.want == 2) || c.Status != StatusActive {
				t.Errorf("unexpected certificate: %+v", c)
			}
		})
	}

	due := Certificate{AutoRenew: true, Status: StatusActive}
	now := time.Now()
	if due.due(now) {
		t.Error("a certificate that was never issued is due")
	}
	limit := now.Add(renewBefore)
	if due.NotAfter = &limit; due.due(now) {
		t.Error("exactly 30 days are due")
	}
	if !due.due(now.Add(time.Second)) {
		t.Error("less than 30 days are not due")
	}
}

func TestFailedRenewalKeepsCertificate(t *testing.T) {
	e := newEnv(t)
	e.ca.set(func() { e.ca.validity = 5 * day })
	c := e.create("example.com")
	cert, key := readFile(t, c.CertPath), readFile(t, c.KeyPath)
	for name, fail := range map[string]func(){
		"check": func() { e.ca.failCheck = true },
		// The authority succeeds, but its certificate is unusable.
		"wrong key": func() { e.ca.failCheck, e.ca.wrongKey = false, true },
	} {
		e.ca.set(fail)
		e.renewDue()
		after := e.settle(c.ID)
		if after.Status != StatusError || after.LastError == "" || !after.NotAfter.Equal(*c.NotAfter) {
			t.Errorf("%s: unexpected certificate: %+v", name, after)
		}
		if readFile(t, c.CertPath) != cert || readFile(t, c.KeyPath) != key {
			t.Errorf("%s: the files were changed", name)
		}
		e.wantNoRecords()
	}
	// The failure does not end the automatic renewal.
	e.ca.set(func() { e.ca.failCheck, e.ca.wrongKey, e.ca.validity = false, false, 90*day })
	e.renewDue()
	if after := e.settle(c.ID); after.Status != StatusActive || readFile(t, c.KeyPath) == key {
		t.Errorf("not renewed: %+v", after)
	}
}

func TestInstallRestoresKey(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, keyFile)
	if err := os.WriteFile(keyPath, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := install(filepath.Join(dir, "missing", chainFile), keyPath, issued{keyPEM: []byte("new")}); err == nil {
		t.Error("expected an error")
	}
	if got := readFile(t, keyPath); got != "old" {
		t.Errorf("the key is now %q", got)
	}
}

func TestRestart(t *testing.T) {
	e := newEnv(t)
	c := e.create("example.com")
	account := readFile(t, filepath.Join(e.dir, "account-prod.key"))
	e.Close()
	e.open()
	if got := e.settle(c.ID); got.Status != StatusActive || !got.NotAfter.Equal(*c.NotAfter) || got.CertPath != c.CertPath {
		t.Errorf("unexpected certificate after a restart: %+v", got)
	}
	if _, err := e.Renew(c.ID); err != nil {
		t.Fatal(err)
	}
	e.settle(c.ID)
	if readFile(t, filepath.Join(e.dir, "account-prod.key")) != account {
		t.Error("the account key was replaced")
	}

	// Lost files must be visible, a damaged record must stop the start.
	e.Close()
	if err := os.Remove(c.KeyPath); err != nil {
		t.Fatal(err)
	}
	e.open()
	if got := e.settle(c.ID); got.Status != StatusError {
		t.Errorf("a missing key was not noticed: %+v", got)
	}
	e.Close()
	if err := os.WriteFile(e.path(c.ID, recordFile), []byte(`{"dns_api_token":"hunter2`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(context.Background(), e.opts); err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("damaged record: got %v", err)
	}
}

func TestDelete(t *testing.T) {
	e := newEnv(t)
	c := e.create("example.com")
	if err := e.Delete(c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(c.KeyPath)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the files still exist: %v", err)
	}
	if len(e.List()) != 0 {
		t.Error("the record still exists")
	}
	if err := e.Delete(c.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("got %v", err)
	}
	if _, err := e.Renew(c.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("got %v", err)
	}
}

func TestValidation(t *testing.T) {
	e := newEnv(t)
	many := make([]string, maxDomains+1)
	for i := range many {
		many[i] = fmt.Sprintf("h%d.example.com", i)
	}
	valid := Request{Domains: []string{"example.com"}, DNSZoneID: testZone}
	for name, change := range map[string]func(*Request){
		"no domains":       func(r *Request) { r.Domains = nil },
		"too many":         func(r *Request) { r.Domains = many },
		"IPv4":             func(r *Request) { r.Domains = []string{"192.0.2.1"} },
		"IPv6":             func(r *Request) { r.Domains = []string{"2001:db8::1"} },
		"space":            func(r *Request) { r.Domains = []string{"example.com "} },
		"control char":     func(r *Request) { r.Domains = []string{"example.com\n"} },
		"single label":     func(r *Request) { r.Domains = []string{"localhost"} },
		"nested wildcard":  func(r *Request) { r.Domains = []string{"*.*.example.com"} },
		"inner wildcard":   func(r *Request) { r.Domains = []string{"a.*.example.com"} },
		"partial wildcard": func(r *Request) { r.Domains = []string{"a*.example.com"} },
		"wildcard TLD":     func(r *Request) { r.Domains = []string{"*.com"} },
		"no zone":          func(r *Request) { r.DNSZoneID = "" },
		"zone path":        func(r *Request) { r.DNSZoneID = "../" + testZone[3:] },
		"upper-case zone":  func(r *Request) { r.DNSZoneID = strings.ToUpper(testZone) },
		"email":            func(r *Request) { r.Email = "admin" },
		"email header":     func(r *Request) { r.Email = "a?cc=b@example.com" },
		"token":            func(r *Request) { r.DNSAPIToken = "hunter2\r\nX: y" },
	} {
		req := valid
		change(&req)
		if _, err := e.Create(req); !errors.Is(err, ErrInvalid) || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: got %v", name, err)
		}
	}
	if len(e.List()) != 0 {
		t.Error("a refused request was stored")
	}
	e.opts.DNSAPIToken = ""
	e.open()
	if _, err := e.Create(valid); !errors.Is(err, ErrInvalid) {
		t.Errorf("no token: got %v", err)
	}
}

// TestSecretsStayInside uses a DNS provider that quotes the token in its error message.
func TestSecretsStayInside(t *testing.T) {
	e := newEnv(t)
	e.opts.DNSAPIToken = ""
	e.open()
	request := Request{Domains: []string{"example.com"}, DNSZoneID: testZone, DNSAPIToken: testToken}
	c, err := e.Create(request)
	if err != nil {
		t.Fatal(err)
	}
	e.settle(c.ID)
	e.dns.mu.Lock()
	e.dns.reject = true
	e.dns.mu.Unlock()
	if _, err := e.Renew(c.ID); err != nil {
		t.Fatal(err)
	}
	if got := e.settle(c.ID); got.Status != StatusError || !strings.Contains(got.LastError, "***") {
		t.Errorf("unexpected certificate: %+v", got)
	}
	data, err := json.Marshal(e.List())
	if err != nil {
		t.Fatal(err)
	}
	key := strings.Split(readFile(t, c.KeyPath), "\n")[1]
	for _, secret := range []string{testToken, "PRIVATE KEY", key} {
		if strings.Contains(string(data), secret) {
			t.Errorf("the list contains %q: %s", secret, data)
		}
	}

	// The token must survive a restart, or the certificate could not be renewed.
	e.dns.mu.Lock()
	e.dns.reject = false
	e.dns.mu.Unlock()
	e.Close()
	e.open()
	if _, err := e.Renew(c.ID); err != nil {
		t.Fatal(err)
	}
	if got := e.settle(c.ID); got.Status != StatusActive {
		t.Errorf("unexpected certificate: %+v", got)
	}
}

func TestCleanupOfMissingRecord(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	provider, err := NewCloudflare(testToken, nil)
	if err != nil {
		t.Fatal(err)
	}
	provider.baseURL = server.URL
	if err := provider.CleanupTXT(context.Background(), testZone, testZone); err != nil {
		t.Errorf("got %v", err)
	}
	if err := provider.CleanupTXT(context.Background(), testZone, "../x"); err == nil {
		t.Error("a crafted record ID was accepted")
	}
}

func TestApplyToSub(t *testing.T) {
	e := newEnv(t)
	var mu sync.Mutex
	var applied []string
	e.opts.OnSubCertificate = func(c Certificate) {
		e.List() // must not deadlock
		mu.Lock()
		defer mu.Unlock()
		applied = append(applied, c.Domains[0])
	}
	e.open()
	want := func(names ...string) {
		t.Helper()
		e.wg.Wait()
		mu.Lock()
		defer mu.Unlock()
		if !slices.Equal(applied, names) {
			t.Errorf("applied %v, want %v", applied, names)
		}
	}
	create := func(domain string) Certificate {
		t.Helper()
		c, err := e.Create(Request{Domains: []string{domain}, DNSZoneID: testZone, ApplyToSub: true})
		if err != nil {
			t.Fatal(err)
		}
		return e.settle(c.ID)
	}
	first := create("a.example.com")
	want("a.example.com")
	other := e.create("b.example.com") // without the flag
	want("a.example.com")
	second := create("c.example.com")
	want("a.example.com", "c.example.com")
	if e.settle(first.ID).ApplyToSub || !e.settle(second.ID).ApplyToSub {
		t.Errorf("both certificates claim the subscription server: %+v", e.List())
	}

	// The flag survives a restart, renewals follow it, and a renewal can move it.
	e.open()
	if _, err := e.Renew(second.ID); err != nil {
		t.Fatal(err)
	}
	want("a.example.com", "c.example.com", "c.example.com")
	yes, no := true, false
	if _, err := e.RenewFor(other.ID, &yes); err != nil {
		t.Fatal(err)
	}
	want("a.example.com", "c.example.com", "c.example.com", "b.example.com")
	if _, err := e.RenewFor(other.ID, &no); err != nil {
		t.Fatal(err)
	}
	want("a.example.com", "c.example.com", "c.example.com", "b.example.com")

	if _, err := e.Create(Request{Domains: []string{"d.example.com"}, DNSZoneID: testZone, ApplyToSub: true, Staging: true}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a staging certificate was accepted: %v", err)
	}
}

// TestFailedOrderKeepsSubCertificate makes sure that the working certificate stays in charge.
func TestFailedOrderKeepsSubCertificate(t *testing.T) {
	e := newEnv(t)
	e.opts.OnSubCertificate = func(c Certificate) {
		if c.Domains[0] != "a.example.com" {
			t.Errorf("a failed certificate was applied: %+v", c)
		}
	}
	e.open()
	first, err := e.Create(Request{Domains: []string{"a.example.com"}, DNSZoneID: testZone, ApplyToSub: true})
	if err != nil {
		t.Fatal(err)
	}
	e.settle(first.ID)
	e.dns.mu.Lock()
	e.dns.reject = true
	e.dns.mu.Unlock()
	second, err := e.Create(Request{Domains: []string{"b.example.com"}, DNSZoneID: testZone, ApplyToSub: true})
	if err != nil {
		t.Fatal(err)
	}
	if c := e.settle(second.ID); c.Status != StatusError {
		t.Errorf("unexpected certificate: %+v", c)
	}
	if !e.settle(first.ID).ApplyToSub {
		t.Error("the working certificate was released")
	}
}
