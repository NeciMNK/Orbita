package api

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/NeciMNK/orbita/internal/acme"
	"github.com/NeciMNK/orbita/internal/backup"
	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/pki"
	"github.com/NeciMNK/orbita/internal/protocol"
)

func TestBackups(t *testing.T) {
	a := newAuthAPI(t)
	dir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	uploader, err := backup.NewUploader(backup.UploaderConfig{Command: "/no/such/program --password hunter2"})
	if err != nil {
		t.Fatal(err)
	}
	backups, err := backup.New(backup.Options{Dir: dir, Source: a.store.MarshalState, Check: CheckState, Uploader: uploader, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(backups.Close)
	a.handler = NewHandler(Options{Registry: protocol.NewRegistry(), Store: a.store, Backups: backups, Logger: logger})
	viewer, operator := a.login("viewer"), a.login("operator")
	operator.want("POST", "/users", `{"username":"alice"}`, http.StatusCreated)

	(&client{authAPI: a, ip: "192.0.2.9"}).want("GET", "/backups", "", http.StatusUnauthorized)
	if body := strings.TrimSpace(viewer.want("GET", "/backups", "", http.StatusOK).Body.String()); body != "[]" {
		t.Errorf("empty list rendered as %s", body)
	}
	viewer.want("POST", "/backups", "{}", http.StatusForbidden)
	created := decode[backup.Info](t, operator.want("POST", "/backups", "{}", http.StatusCreated))
	list := viewer.want("GET", "/backups", "", http.StatusOK)
	if got := decode[[]backup.Info](t, list); len(got) != 1 || got[0].ID != created.ID || !got[0].Verified {
		t.Errorf("unexpected list: %+v", got)
	}
	if strings.Contains(list.Body.String(), "hunter2") {
		t.Errorf("the list reveals the off-site target: %s", list.Body)
	}
	item := "/backups/" + created.ID + "/verify"
	if report := decode[backup.Report](t, viewer.want("POST", item, "{}", http.StatusOK)); report.Users != 1 || report.SHA256 != created.SHA256 {
		t.Errorf("unexpected report: %+v", report)
	}
	if got := a.auditActions("backup.", "hunter2"); got != "backup.create" {
		t.Errorf("unexpected audit entries: %s", got)
	}

	path := filepath.Join(dir, created.ID)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(data), "alice", "malic", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if body := viewer.want("POST", item, "{}", http.StatusUnprocessableEntity).Body.String(); !strings.Contains(body, "checksum") {
		t.Errorf("unexpected error: %s", body)
	}
	viewer.want("POST", "/backups/..%2Fstate.json/verify", "{}", http.StatusNotFound)
	viewer.want("POST", "/backups/orbita-backup-20000101-000000.json/verify", "{}", http.StatusNotFound)
}

func TestRestoreBundle(t *testing.T) {
	a, _ := newNodeAPI(t, "m1.example.com:8443")
	owner := a.login("owner")
	node := decode[nodecontrol.Node](t, owner.want("POST", "/nodes", `{"name":"nl-1","country_code":"nl","address":"192.0.2.7"}`, http.StatusCreated))
	path := "/nodes/" + node.ID + "/restore-bundle"
	(&client{authAPI: a, ip: "192.0.2.9"}).want("POST", path, "{}", http.StatusUnauthorized)
	for _, role := range []string{"viewer", "operator"} {
		a.login(role).want("POST", path, "{}", http.StatusForbidden)
	}
	owner.want("POST", "/nodes/"+unknownID+"/restore-bundle", "{}", http.StatusNotFound)
	owner.want("POST", "/nodes/x/restore-bundle", "{}", http.StatusBadRequest)

	rec := owner.want("POST", path, "{}", http.StatusCreated)
	bundle := decode[backup.NodeBundle](t, rec)
	if bundle.Node.ID != node.ID || bundle.Node.Address != "192.0.2.7" || bundle.Identity.CommonName != node.ID ||
		len(bundle.Identity.CASHA256) != 64 || bundle.MasterEndpoints[0] != "m1.example.com:8443" || time.Until(bundle.ExpiresAt) <= 0 {
		t.Errorf("unexpected bundle: %+v", bundle)
	}
	if body := rec.Body.String(); strings.Contains(body, "PRIVATE") || strings.Contains(strings.ToLower(body), "private_key") {
		t.Errorf("the bundle contains a private key: %s", body)
	}
	match := regexp.MustCompile(`^curl .* --join '([^']+)' --master 'https://example\.com'$`).FindStringSubmatch(bundle.RejoinCommand)
	if match == nil {
		t.Fatalf("unexpected command: %s", bundle.RejoinCommand)
	}
	if got := a.auditActions("node.restore", match[1]); got != "node.restore_bundle" {
		t.Errorf("unexpected audit entries: %s", got)
	}

	// The command must bring the node back under its old ID.
	key, _, err := pki.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	pub, err := pki.EncodePublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(nodecontrol.JoinRequest{Token: match[1], PublicKeyPEM: string(pub)})
	if err != nil {
		t.Fatal(err)
	}
	server := &client{authAPI: a, ip: "192.0.2.50"}
	if joined := decode[nodecontrol.JoinResponse](t, server.want("POST", "/nodes/join", string(body), http.StatusOK)); joined.NodeID != node.ID {
		t.Errorf("the node got a new ID: %+v", joined)
	}
	if again := decode[backup.NodeBundle](t, owner.want("POST", path, "{}", http.StatusCreated)); again.Identity.CertIssuedAt == nil ||
		again.Config.Version != 1 || len(again.Config.SHA256) != 64 {
		t.Errorf("unexpected bundle of an enrolled node: %+v", again)
	}
}

func TestRestoreBundleNeedsEndpoints(t *testing.T) {
	a, _ := newNodeAPI(t)
	owner := a.login("owner")
	node := decode[nodecontrol.Node](t, owner.want("POST", "/nodes", `{"name":"a"}`, http.StatusCreated))
	owner.want("POST", "/nodes/"+node.ID+"/restore-bundle", "{}", http.StatusServiceUnavailable)
}

// writePair stores a self-signed certificate for a name and returns its description.
func writePair(t *testing.T, dir, name string) acme.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{name}, NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	c := acme.Certificate{ID: "cert-1", Domains: []string{name}, CertPath: filepath.Join(dir, "chain.pem"), KeyPath: filepath.Join(dir, "key.pem")}
	for path, block := range map[string]*pem.Block{
		c.KeyPath: {Type: "PRIVATE KEY", Bytes: keyDER}, c.CertPath: {Type: "CERTIFICATE", Bytes: der},
	} {
		if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func TestSubTLS(t *testing.T) {
	a := newTestAPI(t)
	provider := NewSubTLS(a.store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	want := func(name string) {
		t.Helper()
		pair, err := provider.GetCertificate(&tls.ClientHelloInfo{})
		if name == "" {
			if err == nil {
				t.Error("got a certificate, want none")
			}
			return
		}
		if err != nil || pair.Leaf.DNSNames[0] != name {
			t.Errorf("want the certificate for %s, got %v", name, err)
		}
	}
	want("")
	dir := t.TempDir()
	c := writePair(t, dir, "a.example.com")
	a.store.ApplySubTLS(c)
	a.store.ApplySubTLS(c) // a renewal
	want("a.example.com")
	if log := a.store.AuditLog(); len(log) != 1 || log[0].Action != "sub_settings.tls" {
		t.Errorf("unexpected audit log: %+v", log)
	}

	// A renewal replaces the files in place.
	writePair(t, dir, "b.example.com")
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(c.CertPath, later, later); err != nil {
		t.Fatal(err)
	}
	want("b.example.com")
	if err := os.WriteFile(c.CertPath, []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	want("b.example.com") // continues with the last usable pair

	// Admins see the paths but cannot choose files.
	body := strings.Replace(validSettings, `{`, `{"tls_cert_path":"/etc/passwd","tls_key_path":"",`, 1)
	if got := call[SubSettings](a, "PUT", "/sub-settings", body, http.StatusOK); got.TLSCertPath != c.CertPath || got.TLSKeyPath != c.KeyPath {
		t.Errorf("unexpected settings: %+v", got)
	}
	a.store.ClearSubTLS(acme.Certificate{CertPath: "other"}, Actor{})
	want("b.example.com")
	a.store.ClearSubTLS(c, Actor{})
	want("")
}
