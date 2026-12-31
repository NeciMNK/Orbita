package acme

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
)

const (
	pemPrivateKey  = "PRIVATE KEY"
	pemCertificate = "CERTIFICATE"
	coordinateSize = 32 // bytes of a P-256 coordinate or signature half
)

// jwk is a public P-256 key (RFC 7517). The fields are in alphabetical order, because the
// thumbprint of RFC 7638 is a hash of exactly that encoding.
type jwk struct {
	Crv string `json:"crv"`
	Kty string `json:"kty"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

// protectedHeader is the signed header of a request. RFC 8555 demands exactly one of JWK and Kid.
type protectedHeader struct {
	Alg   string `json:"alg"`
	Nonce string `json:"nonce"`
	URL   string `json:"url"`
	JWK   *jwk   `json:"jwk,omitempty"`
	Kid   string `json:"kid,omitempty"`
}

func base64URL(data []byte) string { return base64.RawURLEncoding.EncodeToString(data) }

func publicJWK(key *ecdsa.PrivateKey) *jwk {
	// FillBytes keeps leading zeros; without them the key would be invalid now and then.
	return &jwk{
		Crv: "P-256", Kty: "EC",
		X: base64URL(key.X.FillBytes(make([]byte, coordinateSize))),
		Y: base64URL(key.Y.FillBytes(make([]byte, coordinateSize))),
	}
}

// thumbprint identifies the account key within a key authorization (RFC 7638).
func thumbprint(key *ecdsa.PrivateKey) (string, error) {
	data, err := json.Marshal(publicJWK(key))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return base64URL(sum[:]), nil
}

// sign returns a flattened JWS with ES256. An empty payload makes it a POST-as-GET request.
func sign(key *ecdsa.PrivateKey, header protectedHeader, payload []byte) ([]byte, error) {
	header.Alg = "ES256"
	protected, err := json.Marshal(header)
	if err != nil {
		return nil, err
	}
	head, body := base64URL(protected), base64URL(payload)
	digest := sha256.Sum256([]byte(head + "." + body))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		return nil, err
	}
	// JWS uses the two numbers with a fixed length (RFC 7518, section 3.4), not ASN.1.
	signature := make([]byte, 2*coordinateSize)
	r.FillBytes(signature[:coordinateSize])
	s.FillBytes(signature[coordinateSize:])
	return json.Marshal(map[string]string{"protected": head, "payload": body, "signature": base64URL(signature)})
}

// generateKey returns a new P-256 key together with its PEM form.
func generateKey() (*ecdsa.PrivateKey, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return key, pem.EncodeToMemory(&pem.Block{Type: pemPrivateKey, Bytes: der}), nil
}

// parseKey reads a key written by generateKey. Errors never quote the content.
func parseKey(data []byte) (*ecdsa.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil || block.Type != pemPrivateKey {
		return nil, errors.New("not a PEM private key")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("damaged private key: %w", err)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, errors.New("not a P-256 key")
	}
	return key, nil
}
