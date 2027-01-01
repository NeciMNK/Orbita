package pki

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"testing"
)

func TestSeal(t *testing.T) {
	key, _ := ecdh.X25519().GenerateKey(rand.Reader)
	other, _ := ecdh.X25519().GenerateKey(rand.Reader)
	secret := []byte("private key")
	sealed, err := Seal(key.PublicKey().Bytes(), secret)
	if err != nil || bytes.Contains(sealed, secret) {
		t.Fatalf("got %q, %v", sealed, err)
	}
	if got, err := Open(key, sealed); err != nil || !bytes.Equal(got, secret) {
		t.Errorf("got %q, %v", got, err)
	}
	if _, err := Open(other, sealed); err == nil {
		t.Error("another key can open it")
	}
	sealed[len(sealed)-1] ^= 1
	for _, damaged := range [][]byte{sealed, sealed[:10], nil} {
		if _, err := Open(key, damaged); err == nil {
			t.Errorf("damaged data of %d bytes was accepted", len(damaged))
		}
	}
	if _, err := Seal([]byte("short"), secret); err == nil {
		t.Error("an invalid recipient was accepted")
	}
}
