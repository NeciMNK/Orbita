// Package pqcrypto generates and checks the post-quantum key material of Xray-core: the
// encryption strings of VLESS (ML-KEM-768 + X25519) and the ML-DSA-65 keys of Reality.
//
// Data flow: internal/api generates fresh values for the connection wizard, and
// internal/protocol checks the values of an inbound before it renders them. The formats are
// described in spec/features/post-quantum-encryption.md.
//
// Boundaries: the package only handles strings and keys. It performs no handshake, stores
// nothing, and its errors never contain key material, since the API shows them to admins.
package pqcrypto

import (
	"bytes"
	"crypto/ecdh"
	"crypto/mlkem"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
)

const (
	// None switches VLESS encryption off. Xray requires it to be spelled out.
	None = "none"

	// RTT0 lets clients resume a session without a round trip, RTT1 forces a full handshake
	// for every connection.
	RTT0 = "0rtt"
	RTT1 = "1rtt"

	method     = "mlkem768x25519plus"
	modeNative = "native"
	// ticketLifetime is what the server has in the place of the RTT mode of the client: for how
	// long it accepts the ticket of an earlier handshake.
	ticketLifetime = "600s"

	x25519KeySize = 32
)

var (
	// encoding is the one that Xray uses for all keys.
	encoding = base64.RawURLEncoding

	modes           = []string{modeNative, "xorpub", "random"}
	lifetimePattern = regexp.MustCompile(`^[0-9]{1,6}(-[0-9]{1,6})?s$`)
	// paddingPattern is probability-min-max. Padding blocks stand between RTT and key.
	paddingPattern = regexp.MustCompile(`^(100|[0-9]{1,2})-[0-9]{1,5}-[0-9]{1,5}$`)
)

// VLESSPair is a matching pair of VLESS encryption strings.
type VLESSPair struct {
	// Decryption belongs to the server. It contains the private key.
	Decryption string
	// Encryption belongs to the clients and is public.
	Encryption string
}

// GenerateVLESS returns a new ML-KEM-768 pair. rtt is RTT0 or RTT1 and only affects the client
// string: the server always names a ticket lifetime in that place and would refuse "0rtt".
func GenerateVLESS(rtt string) (VLESSPair, error) {
	if rtt != RTT0 && rtt != RTT1 {
		return VLESSPair{}, fmt.Errorf("rtt: want %s or %s", RTT0, RTT1)
	}
	key, err := mlkem.GenerateKey768()
	if err != nil {
		return VLESSPair{}, fmt.Errorf("generate ML-KEM-768 key: %w", err)
	}
	join := func(rtt string, key []byte) string {
		return strings.Join([]string{method, modeNative, rtt, encoding.EncodeToString(key)}, ".")
	}
	return VLESSPair{
		Decryption: join(ticketLifetime, key.Bytes()),
		Encryption: join(rtt, key.EncapsulationKey().Bytes()),
	}, nil
}

// CheckVLESS validates the strings of an inbound. Both must be off (empty or None) or both set
// and made for each other: with only one of them, or with a foreign key, no client could connect.
func CheckVLESS(decryption, encryption string) error {
	serverOn, clientOn := Enabled(decryption), Enabled(encryption)
	if !serverOn && !clientOn {
		return nil
	}
	if serverOn != clientOn {
		return errors.New("vless_decryption and vless_encryption: set both or none")
	}
	serverMode, private, err := parseVLESS(decryption, lifetimePattern.MatchString)
	if err != nil {
		return fmt.Errorf("vless_decryption: %w", err)
	}
	clientMode, public, err := parseVLESS(encryption, func(s string) bool { return s == RTT0 || s == RTT1 })
	if err != nil {
		return fmt.Errorf("vless_encryption: %w", err)
	}
	if serverMode != clientMode {
		return errors.New("vless_encryption: the mode differs from vless_decryption")
	}
	want, err := publicKey(private)
	if err != nil {
		return fmt.Errorf("vless_decryption: %w", err)
	}
	if !bytes.Equal(want, public) {
		return errors.New("vless_encryption: does not belong to vless_decryption")
	}
	return nil
}

// Enabled reports whether a VLESS encryption string switches encryption on.
func Enabled(s string) bool { return s != "" && s != None }

// parseVLESS splits method.mode.rtt[.padding...].key. Only one key is supported, which is what
// the official documentation describes.
func parseVLESS(s string, validRTT func(string) bool) (mode string, key []byte, err error) {
	parts := strings.Split(s, ".")
	if len(parts) < 4 || parts[0] != method {
		return "", nil, fmt.Errorf("want %s.<mode>.<rtt>.<key>", method)
	}
	if !slices.Contains(modes, parts[1]) {
		return "", nil, errors.New("the mode must be native, xorpub or random")
	}
	if !validRTT(parts[2]) {
		return "", nil, errors.New("the third part must be a ticket lifetime such as 600s on the server, 0rtt or 1rtt on the client")
	}
	last := len(parts) - 1
	for _, padding := range parts[3:last] {
		if !paddingPattern.MatchString(padding) {
			return "", nil, errors.New("padding must have the form probability-min-max")
		}
	}
	if key, err = encoding.DecodeString(parts[last]); err != nil {
		return "", nil, errors.New("the key must be unpadded base64url")
	}
	return parts[1], key, nil
}

// publicKey derives the client key. The length tells the two kinds of keys apart: Xray also
// accepts a plain X25519 key, which authenticates the server classically, while the session
// key stays hybrid.
func publicKey(private []byte) ([]byte, error) {
	switch len(private) {
	case mlkem.SeedSize:
		key, err := mlkem.NewDecapsulationKey768(private)
		if err != nil {
			return nil, errors.New("invalid ML-KEM-768 seed")
		}
		return key.EncapsulationKey().Bytes(), nil
	case x25519KeySize:
		key, err := ecdh.X25519().NewPrivateKey(private)
		if err != nil {
			return nil, errors.New("invalid X25519 key")
		}
		return key.PublicKey().Bytes(), nil
	}
	return nil, fmt.Errorf("the key must be an ML-KEM-768 seed of %d bytes or an X25519 key of %d bytes",
		mlkem.SeedSize, x25519KeySize)
}

// GenerateMLDSA65 returns a new key pair for the additional Reality signature: the secret seed
// of the server and the public key with which clients verify.
func GenerateMLDSA65() (seed, verify string) {
	var raw [mldsa65.SeedSize]byte
	_, _ = rand.Read(raw[:]) // never fails since Go 1.24
	return encoding.EncodeToString(raw[:]), encoding.EncodeToString(verifyKey(&raw))
}

func verifyKey(seed *[mldsa65.SeedSize]byte) []byte {
	public, _ := mldsa65.NewKeyFromSeed(seed)
	return public.Bytes()
}

// CheckMLDSA65 validates the ML-DSA-65 keys of a Reality inbound. Both may be empty. The seed
// alone is valid, because clients without the verify key ignore the signature; the verify key
// alone is not, because clients would then refuse the server.
func CheckMLDSA65(seed, verify string) error {
	if seed == "" {
		if verify != "" {
			return errors.New("reality_mldsa65_verify: requires reality_mldsa65_seed")
		}
		return nil
	}
	raw, err := encoding.DecodeString(seed)
	if err != nil || len(raw) != mldsa65.SeedSize {
		return fmt.Errorf("reality_mldsa65_seed: must be %d bytes in unpadded base64url", mldsa65.SeedSize)
	}
	if verify == "" {
		return nil
	}
	public, err := encoding.DecodeString(verify)
	if err != nil || len(public) != mldsa65.PublicKeySize {
		return fmt.Errorf("reality_mldsa65_verify: must be %d bytes in unpadded base64url", mldsa65.PublicKeySize)
	}
	if !bytes.Equal(verifyKey((*[mldsa65.SeedSize]byte)(raw)), public) {
		return errors.New("reality_mldsa65_verify: does not belong to reality_mldsa65_seed")
	}
	return nil
}
