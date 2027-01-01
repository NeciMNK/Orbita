// Package pki is the certificate authority of an Orbita cluster.
//
// Data flow: the panel loads or creates one ECDSA P-256 root CA and signs two
// kinds of leaf certificates with it: client certificates for nodes, issued when
// a node joins, and a server certificate for each master. Both sides then talk
// over TLS 1.3 and verify each other against the root (see mtls.go).
//
// Boundaries: the package knows nothing about join tokens or node state. It never
// sees a node's private key, because nodes submit only their public key. All
// masters of a cluster must use the same CA files; a node can then fail over to
// any of them without enrolling again.
package pki

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

const (
	// CAValidity is the lifetime of a cluster root certificate.
	CAValidity = 20 * 365 * 24 * time.Hour
	// LeafValidity is the lifetime of node and master certificates. It is long
	// because there is no automatic renewal yet: an expired node certificate cuts
	// the node off until it joins again.
	LeafValidity = 5 * 365 * 24 * time.Hour

	// clockSkew backdates certificates, so that a peer whose clock is slightly
	// behind does not reject a new certificate as not yet valid.
	clockSkew = 5 * time.Minute

	pemCertificate = "CERTIFICATE"
	pemPrivateKey  = "PRIVATE KEY"
	pemPublicKey   = "PUBLIC KEY"

	caCertFile = "ca.crt"
	caKeyFile  = "ca.key"

	identityScheme = "orbita"
	identityHost   = "node"
)

// NodeIdentity is what the CA vouches for in a node certificate. Because it is
// signed, a master that has never seen the node can still trust all fields.
type NodeIdentity struct {
	ID          string // UUID
	Name        string
	CountryCode string // ISO 3166-1 alpha-2, may be empty
	Role        string
}

// uri encodes the identity as orbita://node/<id>?... for a URI SAN.
func (n NodeIdentity) uri() *url.URL {
	query := url.Values{"name": {n.Name}, "country": {n.CountryCode}, "role": {n.Role}}
	return &url.URL{Scheme: identityScheme, Host: identityHost, Path: "/" + n.ID, RawQuery: query.Encode()}
}

// IdentityFromCertificate returns the identity in a node certificate. It does
// not verify the signature: call it only for certificates that the TLS stack has
// already verified against the cluster CA.
func IdentityFromCertificate(cert *x509.Certificate) (NodeIdentity, error) {
	for _, uri := range cert.URIs {
		if uri.Scheme != identityScheme || uri.Host != identityHost || len(uri.Path) < 2 {
			continue
		}
		query := uri.Query()
		return NodeIdentity{
			ID: uri.Path[1:], Name: query.Get("name"),
			CountryCode: query.Get("country"), Role: query.Get("role"),
		}, nil
	}
	return NodeIdentity{}, errors.New("certificate contains no node identity")
}

// CA is a cluster root certificate with its private key. It is immutable and
// safe for concurrent use.
type CA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

// NewCA generates a new root. Certificates of an earlier root are not trusted by
// the new one, so call it only once per cluster.
func NewCA(commonName string) (*CA, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate CA key: %w", err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber:          newSerial(),
		Subject:               pkix.Name{CommonName: commonName, Organization: []string{"Orbita"}},
		NotBefore:             now.Add(-clockSkew),
		NotAfter:              now.Add(CAValidity),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		// No intermediates: a leaked leaf key can never be used to sign others.
		MaxPathLenZero: true,
	}
	cert, err := sign(template, template, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("sign CA certificate: %w", err)
	}
	return &CA{cert: cert, key: key}, nil
}

// ParseCA decodes a root from PEM and checks that certificate and key belong
// together.
func ParseCA(certPEM, keyPEM []byte) (*CA, error) {
	cert, err := ParseCertificate(certPEM)
	if err != nil {
		return nil, fmt.Errorf("CA certificate: %w", err)
	}
	if !cert.IsCA {
		return nil, errors.New("CA certificate: not a certificate authority")
	}
	der, err := decodePEM(keyPEM, pemPrivateKey)
	if err != nil {
		return nil, fmt.Errorf("CA key: %w", err)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, fmt.Errorf("CA key: %w", err)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errors.New("CA key: not an ECDSA key")
	}
	// A mismatch would only show up later, when no node can connect.
	if !key.PublicKey.Equal(cert.PublicKey) {
		return nil, errors.New("CA certificate and key do not belong together")
	}
	return &CA{cert: cert, key: key}, nil
}

// LoadOrCreateCA reads ca.crt and ca.key from dir and creates both if neither
// exists. To add a master, copy the two files to it before its first start.
func LoadOrCreateCA(dir, commonName string) (*CA, error) {
	certPath, keyPath := filepath.Join(dir, caCertFile), filepath.Join(dir, caKeyFile)
	certPEM, certErr := os.ReadFile(certPath)
	keyPEM, keyErr := os.ReadFile(keyPath)
	if certErr == nil && keyErr == nil {
		return ParseCA(certPEM, keyPEM)
	}
	// Create a CA only if both files are absent. Replacing a half-present or
	// unreadable one would silently lock out every enrolled node.
	if !errors.Is(certErr, fs.ErrNotExist) || !errors.Is(keyErr, fs.ErrNotExist) {
		return nil, fmt.Errorf("load cluster CA from %s: %w", dir, errors.Join(certErr, keyErr))
	}

	ca, err := NewCA(commonName)
	if err != nil {
		return nil, err
	}
	keyPEM, err = ca.KeyPEM()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create CA directory: %w", err)
	}
	if err := writeNew(keyPath, keyPEM, 0o600); err != nil {
		return nil, fmt.Errorf("store CA key: %w", err)
	}
	if err := writeNew(certPath, ca.CertPEM(), 0o644); err != nil {
		return nil, fmt.Errorf("store CA certificate: %w", err)
	}
	return ca, nil
}

// writeNew fails if the file exists, so that of two panels started at once in
// the same directory only one creates the CA.
func writeNew(path string, data []byte, mode fs.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// CertPEM returns the root certificate, which is public.
func (ca *CA) CertPEM() []byte { return EncodeCertificate(ca.cert) }

// KeyPEM returns the root's private key. Whoever has it can impersonate every
// master and node, so never log it, and send it only to a new master, encrypted with Seal.
func (ca *CA) KeyPEM() ([]byte, error) { return encodeKey(ca.key) }

// SignNode issues a client certificate for a node's public key. No proof that
// the caller owns the private key is needed: without that key the certificate is
// useless.
func (ca *CA) SignNode(id NodeIdentity, pub *ecdsa.PublicKey) (*x509.Certificate, error) {
	if id.ID == "" {
		return nil, errors.New("sign node certificate: node ID is empty")
	}
	return ca.signLeaf(&x509.Certificate{
		Subject: pkix.Name{CommonName: id.ID, Organization: []string{"Orbita Node"}},
		URIs:    []*url.URL{id.uri()},
		// Client use only: a stolen node certificate must not pass as a master.
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, pub)
}

// SignServer issues a server certificate for a master that nodes reach under the
// given host names or IP addresses.
func (ca *CA) SignServer(hosts []string, pub *ecdsa.PublicKey) (*x509.Certificate, error) {
	if len(hosts) == 0 {
		return nil, errors.New("sign server certificate: no host names")
	}
	template := &x509.Certificate{
		Subject:     pkix.Name{CommonName: hosts[0], Organization: []string{"Orbita Master"}},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	for _, host := range hosts {
		if ip := net.ParseIP(host); ip != nil {
			template.IPAddresses = append(template.IPAddresses, ip)
		} else {
			template.DNSNames = append(template.DNSNames, host)
		}
	}
	return ca.signLeaf(template, pub)
}

// signLeaf fills in the fields shared by all leaf certificates and signs.
func (ca *CA) signLeaf(template *x509.Certificate, pub *ecdsa.PublicKey) (*x509.Certificate, error) {
	if pub == nil || pub.Curve != elliptic.P256() {
		return nil, errors.New("sign certificate: public key must be ECDSA P-256")
	}
	now := time.Now()
	template.SerialNumber = newSerial()
	template.NotBefore = now.Add(-clockSkew)
	template.NotAfter = now.Add(LeafValidity)
	// A leaf that outlives its root would fail verification anyway.
	if template.NotAfter.After(ca.cert.NotAfter) {
		template.NotAfter = ca.cert.NotAfter
	}
	template.KeyUsage = x509.KeyUsageDigitalSignature
	template.BasicConstraintsValid = true
	cert, err := sign(template, ca.cert, pub, ca.key)
	if err != nil {
		return nil, fmt.Errorf("sign certificate: %w", err)
	}
	return cert, nil
}

func sign(template, parent *x509.Certificate, pub *ecdsa.PublicKey, key *ecdsa.PrivateKey) (*x509.Certificate, error) {
	der, err := x509.CreateCertificate(rand.Reader, template, parent, pub, key)
	if err != nil {
		return nil, err
	}
	return x509.ParseCertificate(der)
}

// newSerial returns a random positive 127-bit serial number.
func newSerial() *big.Int {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails since Go 1.24
	b[0] &= 0x7f
	b[15] |= 1 // never zero, which RFC 5280 forbids
	return new(big.Int).SetBytes(b[:])
}

// GenerateKey creates an ECDSA P-256 key and returns it with its PEM form.
func GenerateKey() (*ecdsa.PrivateKey, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("generate key: %w", err)
	}
	keyPEM, err := encodeKey(key)
	if err != nil {
		return nil, nil, err
	}
	return key, keyPEM, nil
}

func encodeKey(key *ecdsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("encode key: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: pemPrivateKey, Bytes: der}), nil
}

// EncodePublicKey returns the PEM form of a public key.
func EncodePublicKey(pub *ecdsa.PublicKey) ([]byte, error) {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil, fmt.Errorf("encode public key: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: pemPublicKey, Bytes: der}), nil
}

// ParsePublicKey decodes a P-256 public key from PEM and rejects all other keys.
func ParsePublicKey(data []byte) (*ecdsa.PublicKey, error) {
	der, err := decodePEM(data, pemPublicKey)
	if err != nil {
		return nil, fmt.Errorf("public key: %w", err)
	}
	parsed, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil, fmt.Errorf("public key: %w", err)
	}
	pub, ok := parsed.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		return nil, errors.New("public key: must be ECDSA P-256")
	}
	return pub, nil
}

// EncodeCertificate returns the PEM form of a certificate.
func EncodeCertificate(cert *x509.Certificate) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: pemCertificate, Bytes: cert.Raw})
}

// ParseCertificate decodes one certificate from PEM.
func ParseCertificate(data []byte) (*x509.Certificate, error) {
	der, err := decodePEM(data, pemCertificate)
	if err != nil {
		return nil, err
	}
	return x509.ParseCertificate(der)
}

func decodePEM(data []byte, blockType string) ([]byte, error) {
	block, _ := pem.Decode(data)
	if block == nil || block.Type != blockType {
		return nil, fmt.Errorf("no PEM block of type %q", blockType)
	}
	return block.Bytes, nil
}
