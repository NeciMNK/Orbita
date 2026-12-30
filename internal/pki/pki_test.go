package pki

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

var testIdentity = NodeIdentity{
	ID: "3f0c5a52-7c1f-4a52-9d55-0d2f3a1b4c5d", Name: "Нода & NL/1 ?", CountryCode: "NL", Role: "direct",
}

type leaf struct {
	cert         *x509.Certificate
	certPEM, key []byte
}

func issue(t *testing.T, signWith func(*ecdsa.PublicKey) (*x509.Certificate, error)) leaf {
	t.Helper()
	key, keyPEM, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	cert := must(signWith(&key.PublicKey))(t)
	return leaf{cert, EncodeCertificate(cert), keyPEM}
}

func nodeLeaf(t *testing.T, ca *CA) leaf {
	return issue(t, func(pub *ecdsa.PublicKey) (*x509.Certificate, error) { return ca.SignNode(testIdentity, pub) })
}

func serverLeaf(t *testing.T, ca *CA, hosts ...string) leaf {
	return issue(t, func(pub *ecdsa.PublicKey) (*x509.Certificate, error) { return ca.SignServer(hosts, pub) })
}

func TestCARoundTrip(t *testing.T) {
	ca := must(NewCA("test"))(t)
	if !ca.cert.IsCA || ca.key.Curve != elliptic.P256() {
		t.Error("root is not a P-256 CA")
	}
	keyPEM := must(ca.KeyPEM())(t)
	parsed := must(ParseCA(ca.CertPEM(), keyPEM))(t)
	if !parsed.cert.Equal(ca.cert) || !parsed.key.Equal(ca.key) {
		t.Error("the CA changed in the PEM round trip")
	}

	other := must(NewCA("other"))(t)
	node := nodeLeaf(t, ca)
	for name, pair := range map[string][2][]byte{
		"mismatched key": {other.CertPEM(), keyPEM},
		"leaf as CA":     {node.certPEM, node.key},
		"swapped":        {keyPEM, ca.CertPEM()},
		"empty":          {nil, nil},
	} {
		if _, err := ParseCA(pair[0], pair[1]); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestLoadOrCreateCA(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "pki")
	first := must(LoadOrCreateCA(dir, "test"))(t)
	second := must(LoadOrCreateCA(dir, "test"))(t)
	if !first.cert.Equal(second.cert) {
		t.Error("the second start created a new CA")
	}
	if err := os.Remove(filepath.Join(dir, caKeyFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateCA(dir, "test"); err == nil {
		t.Error("a CA without its key was replaced or accepted")
	}
	if got := must(os.ReadFile(filepath.Join(dir, caCertFile)))(t); !bytes.Equal(got, first.CertPEM()) {
		t.Error("the remaining certificate was overwritten")
	}
}

func TestNodeCertificate(t *testing.T) {
	ca := must(NewCA("test"))(t)
	cert := nodeLeaf(t, ca).cert
	if got := must(IdentityFromCertificate(cert))(t); got != testIdentity {
		t.Errorf("identity: got %+v, want %+v", got, testIdentity)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca.cert)
	verify := func(usage x509.ExtKeyUsage) error {
		_, err := cert.Verify(x509.VerifyOptions{Roots: pool, KeyUsages: []x509.ExtKeyUsage{usage}})
		return err
	}
	if err := verify(x509.ExtKeyUsageClientAuth); err != nil {
		t.Errorf("not valid as a client: %v", err)
	}
	if verify(x509.ExtKeyUsageServerAuth) == nil {
		t.Error("a node certificate can impersonate a master")
	}
	if cert.IsCA || time.Until(cert.NotAfter) < 24*time.Hour {
		t.Errorf("unexpected certificate: IsCA=%v NotAfter=%v", cert.IsCA, cert.NotAfter)
	}

	if _, err := IdentityFromCertificate(serverLeaf(t, ca, "127.0.0.1").cert); err == nil {
		t.Error("a server certificate yields a node identity")
	}
	p384 := must(ecdsa.GenerateKey(elliptic.P384(), rand.Reader))(t)
	if _, err := ca.SignNode(testIdentity, &p384.PublicKey); err == nil {
		t.Error("a P-384 key was signed")
	}
	if _, err := ParsePublicKey(must(EncodePublicKey(&p384.PublicKey))(t)); err == nil {
		t.Error("a P-384 public key was parsed")
	}
}

// handshake connects over loopback and exchanges one byte in each direction. The
// exchange matters: in TLS 1.3 a client learns only after its own handshake
// that the server has rejected its certificate.
func handshake(t *testing.T, server, client *tls.Config) (tls.ConnectionState, error) {
	t.Helper()
	listener := must(tls.Listen("tcp", "127.0.0.1:0", server))(t)
	defer listener.Close()
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		_, _ = io.CopyN(conn, conn, 1)
	}()
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	conn, err := tls.DialWithDialer(dialer, "tcp", listener.Addr().String(), client)
	if err != nil {
		return tls.ConnectionState{}, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write([]byte{1}); err != nil {
		return tls.ConnectionState{}, err
	}
	_, err = io.ReadFull(conn, make([]byte, 1))
	return conn.ConnectionState(), err
}

func TestMutualTLS(t *testing.T) {
	ca, rogue := must(NewCA("cluster"))(t), must(NewCA("rogue"))(t)
	master := serverLeaf(t, ca, "127.0.0.1", "master.example.com")
	node := nodeLeaf(t, ca)
	server := must(ServerTLSConfig(ca.CertPEM(), master.certPEM, master.key))(t)
	client := must(ClientTLSConfig(ca.CertPEM(), node.certPEM, node.key))(t)

	state, err := handshake(t, server, client)
	if err != nil {
		t.Fatalf("CA-signed node was rejected: %v", err)
	}
	if state.Version != tls.VersionTLS13 {
		t.Errorf("negotiated version %x, want TLS 1.3", state.Version)
	}

	clientWith := func(caPEM []byte, l leaf) *tls.Config {
		return must(ClientTLSConfig(caPEM, l.certPEM, l.key))(t)
	}
	noCert := client.Clone()
	noCert.Certificates = nil
	oldTLS := client.Clone()
	oldTLS.MinVersion, oldTLS.MaxVersion = tls.VersionTLS12, tls.VersionTLS12
	// A self-signed certificate is its own root.
	selfSigned := leaf{rogue.cert, rogue.CertPEM(), must(rogue.KeyPEM())(t)}
	serverWith := func(l leaf) *tls.Config {
		return must(ServerTLSConfig(ca.CertPEM(), l.certPEM, l.key))(t)
	}

	for _, tt := range []struct {
		name           string
		server, client *tls.Config
	}{
		{"client without certificate", server, noCert},
		{"client with self-signed certificate", server, clientWith(ca.CertPEM(), selfSigned)},
		{"client signed by another CA", server, clientWith(ca.CertPEM(), nodeLeaf(t, rogue))},
		{"client using a server certificate", server, clientWith(ca.CertPEM(), master)},
		{"client limited to TLS 1.2", server, oldTLS},
		{"client trusting another CA", server, clientWith(rogue.CertPEM(), node)},
		{"master signed by another CA", serverWith(serverLeaf(t, rogue, "127.0.0.1")), client},
		{"master with the wrong host name", serverWith(serverLeaf(t, ca, "other.example.com")), client},
		{"node posing as master", serverWith(node), client},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := handshake(t, tt.server, tt.client); err == nil {
				t.Error("the connection was accepted")
			}
		})
	}
}
