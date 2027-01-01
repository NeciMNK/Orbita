package pqcrypto

import (
	"bytes"
	"crypto/ecdh"
	"crypto/mlkem"
	"strings"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
)

func generate(t *testing.T, rtt string) VLESSPair {
	t.Helper()
	pair, err := GenerateVLESS(rtt)
	if err != nil {
		t.Fatal(err)
	}
	return pair
}

func keyOf(t *testing.T, s string) []byte {
	t.Helper()
	key, err := encoding.DecodeString(s[strings.LastIndexByte(s, '.')+1:])
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestGenerateVLESS(t *testing.T) {
	for _, rtt := range []string{RTT0, RTT1} {
		pair := generate(t, rtt)
		if !strings.HasPrefix(pair.Decryption, "mlkem768x25519plus.native.600s.") ||
			!strings.HasPrefix(pair.Encryption, "mlkem768x25519plus.native."+rtt+".") {
			t.Errorf("%s: unexpected format", rtt)
		}
		if err := CheckVLESS(pair.Decryption, pair.Encryption); err != nil {
			t.Errorf("%s: %v", rtt, err)
		}
		// The keys must really work together, not only have the right length.
		private, err := mlkem.NewDecapsulationKey768(keyOf(t, pair.Decryption))
		if err != nil {
			t.Fatal(err)
		}
		public, err := mlkem.NewEncapsulationKey768(keyOf(t, pair.Encryption))
		if err != nil {
			t.Fatal(err)
		}
		shared, ciphertext := public.Encapsulate()
		if got, err := private.Decapsulate(ciphertext); err != nil || !bytes.Equal(got, shared) {
			t.Errorf("%s: the keys do not match: %v", rtt, err)
		}
	}
	if generate(t, RTT0) == generate(t, RTT0) {
		t.Error("the same pair came twice")
	}
	if _, err := GenerateVLESS("600s"); err == nil {
		t.Error("the ticket lifetime was accepted as RTT mode of the client")
	}
}

func TestCheckVLESS(t *testing.T) {
	pair, other := generate(t, RTT0), generate(t, RTT0)
	replace := strings.Replace
	x, err := ecdh.X25519().NewPrivateKey(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	const padding = ".100-111-1111.75-0-111.50-0-3333."
	for name, tt := range map[string]struct{ decryption, encryption, want string }{
		"empty":   {"", "", ""},
		"none":    {None, "", ""},
		"padding": {replace(pair.Decryption, ".600s.", ".300-600s"+padding, 1), pair.Encryption, ""},
		"x25519": {"mlkem768x25519plus.random.600s." + encoding.EncodeToString(x.Bytes()),
			"mlkem768x25519plus.random.1rtt." + encoding.EncodeToString(x.PublicKey().Bytes()), ""},

		"server only":       {pair.Decryption, None, "set both or none"},
		"client only":       {"", pair.Encryption, "set both or none"},
		"swapped":           {pair.Encryption, pair.Decryption, "vless_decryption: the third part"},
		"0rtt on server":    {replace(pair.Decryption, "600s", "0rtt", 1), pair.Encryption, "vless_decryption: the third part"},
		"600s on client":    {pair.Decryption, replace(pair.Encryption, "0rtt", "600s", 1), "vless_encryption: the third part"},
		"foreign key":       {pair.Decryption, other.Encryption, "does not belong"},
		"different modes":   {pair.Decryption, replace(pair.Encryption, "native", "random", 1), "mode differs"},
		"unknown mode":      {replace(pair.Decryption, "native", "other", 1), pair.Encryption, "the mode must be"},
		"unknown method":    {"rsa.native.600s.AAAA", pair.Encryption, "want mlkem768x25519plus"},
		"truncated":         {"mlkem768x25519plus.native.600s", pair.Encryption, "want mlkem768x25519plus"},
		"malformed key":     {"mlkem768x25519plus.native.600s.!!", pair.Encryption, "base64url"},
		"short key":         {"mlkem768x25519plus.native.600s.AAAA", pair.Encryption, "ML-KEM-768 seed"},
		"malformed padding": {replace(pair.Decryption, ".600s.", ".600s.x.", 1), pair.Encryption, "padding"},
	} {
		t.Run(name, func(t *testing.T) {
			wantError(t, CheckVLESS(tt.decryption, tt.encryption), tt.want, keyText(pair.Decryption))
		})
	}
}

func TestMLDSA65(t *testing.T) {
	seed, verify := GenerateMLDSA65()
	_, otherVerify := GenerateMLDSA65()
	raw := keyOf(t, "."+seed)
	_, private := mldsa65.NewKeyFromSeed((*[mldsa65.SeedSize]byte)(raw))
	var public mldsa65.PublicKey
	if err := public.UnmarshalBinary(keyOf(t, "."+verify)); err != nil {
		t.Fatal(err)
	}
	signature := make([]byte, mldsa65.SignatureSize)
	if err := mldsa65.SignTo(private, []byte("message"), nil, false, signature); err != nil {
		t.Fatal(err)
	}
	if !mldsa65.Verify(&public, []byte("message"), nil, signature) {
		t.Error("the generated keys do not belong together")
	}

	for name, tt := range map[string]struct{ seed, verify, want string }{
		"empty":          {"", "", ""},
		"pair":           {seed, verify, ""},
		"seed only":      {seed, "", ""},
		"verify only":    {"", verify, "requires reality_mldsa65_seed"},
		"short seed":     {"AAAA", verify, "reality_mldsa65_seed: must be 32 bytes"},
		"malformed seed": {"!!", "", "reality_mldsa65_seed: must be 32 bytes"},
		"short verify":   {seed, "AAAA", "reality_mldsa65_verify: must be 1952 bytes"},
		"foreign verify": {seed, otherVerify, "does not belong"},
	} {
		t.Run(name, func(t *testing.T) {
			wantError(t, CheckMLDSA65(tt.seed, tt.verify), tt.want, seed)
		})
	}
}

func keyText(s string) string { return s[strings.LastIndexByte(s, '.')+1:] }

// wantError also makes sure that the error does not reveal the secret.
func wantError(t *testing.T, err error, want, secret string) {
	t.Helper()
	switch {
	case want == "" && err != nil:
		t.Errorf("rejected: %v", err)
	case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
		t.Errorf("got %v, want an error with %q", err, want)
	case err != nil && strings.Contains(err.Error(), secret):
		t.Error("the error contains key material")
	}
}
