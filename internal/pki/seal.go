package pki

// This file encrypts the key of the cluster CA for a master that joins. The HTTPS connection
// between two panels may end at a reverse proxy or a CDN, which must not learn the key.

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
)

const sealInfo = "orbita master join v1"

// Seal encrypts data for the owner of an X25519 public key. The result is the public key of a
// new ephemeral pair followed by the AES-256-GCM ciphertext. It does not prove who sealed it.
func Seal(recipient, data []byte) ([]byte, error) {
	peer, err := ecdh.X25519().NewPublicKey(recipient)
	if err != nil {
		return nil, fmt.Errorf("recipient key: %w", err)
	}
	ephemeral, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	public := ephemeral.PublicKey().Bytes()
	aead, err := sealCipher(ephemeral, peer, public, recipient)
	if err != nil {
		return nil, err
	}
	// Each key encrypts a single message, so a constant nonce never repeats under it.
	return aead.Seal(public, make([]byte, aead.NonceSize()), data, nil), nil
}

// Open decrypts the result of Seal.
func Open(key *ecdh.PrivateKey, sealed []byte) ([]byte, error) {
	recipient := key.PublicKey().Bytes()
	if len(sealed) < len(recipient) {
		return nil, errors.New("sealed data is too short")
	}
	public, ciphertext := sealed[:len(recipient)], sealed[len(recipient):]
	peer, err := ecdh.X25519().NewPublicKey(public)
	if err != nil {
		return nil, fmt.Errorf("ephemeral key: %w", err)
	}
	aead, err := sealCipher(key, peer, public, recipient)
	if err != nil {
		return nil, err
	}
	return aead.Open(nil, make([]byte, aead.NonceSize()), ciphertext, nil)
}

// sealCipher derives the key from the shared secret and both public keys.
func sealCipher(key *ecdh.PrivateKey, peer *ecdh.PublicKey, ephemeral, recipient []byte) (cipher.AEAD, error) {
	shared, err := key.ECDH(peer) // refuses low-order points
	if err != nil {
		return nil, err
	}
	salt := append(append([]byte{}, ephemeral...), recipient...)
	derived, err := hkdf.Key(sha256.New, shared, salt, sealInfo, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(derived)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
