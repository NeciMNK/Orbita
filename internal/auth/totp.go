package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // see hotp for why SHA-1 is used
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	totpDigits  = 6
	totpModulus = 1_000_000 // 10^totpDigits
	totpPeriod  = 30        // seconds

	// totpSkew is the number of periods accepted before and after the current
	// one. It tolerates clock drift and typing time; more would help guessing.
	totpSkew = 1

	totpSecretBytes    = 20 // recommended by RFC 4226, section 4 (R6)
	minTOTPSecretBytes = 16 // required by RFC 4226, section 4 (R6)
)

var totpEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// GenerateTOTPSecret returns a random 160-bit secret in unpadded Base32, the
// form authenticator apps expect.
func GenerateTOTPSecret() string {
	var b [totpSecretBytes]byte
	_, _ = rand.Read(b[:]) // never fails since Go 1.24
	return totpEncoding.EncodeToString(b[:])
}

// ValidateTOTPSecret checks that a secret is Base32 and has at least 128 bits.
func ValidateTOTPSecret(secret string) error {
	_, err := decodeTOTPSecret(secret)
	return err
}

// decodeTOTPSecret tolerates the lower case, spaces and padding that people and
// other tools add to Base32 secrets. Its errors never quote the secret.
func decodeTOTPSecret(secret string) ([]byte, error) {
	secret = strings.ToUpper(strings.ReplaceAll(secret, " ", ""))
	key, err := totpEncoding.DecodeString(strings.TrimRight(secret, "="))
	if err != nil {
		return nil, errors.New("TOTP secret is not valid Base32")
	}
	if len(key) < minTOTPSecretBytes {
		return nil, fmt.Errorf("TOTP secret must have at least %d bytes", minTOTPSecretBytes)
	}
	return key, nil
}

// TOTPURI returns the otpauth:// URI that authenticator apps read from a QR
// code. It contains the secret and must not be logged.
func TOTPURI(issuer, account, secret string) string {
	query := url.Values{
		"secret":    {secret},
		"issuer":    {issuer},
		"algorithm": {"SHA1"},
		"digits":    {fmt.Sprint(totpDigits)},
		"period":    {fmt.Sprint(totpPeriod)},
	}
	return "otpauth://totp/" + url.PathEscape(issuer) + ":" + url.PathEscape(account) +
		// Some apps show "+" literally, so encode spaces as %20.
		"?" + strings.ReplaceAll(query.Encode(), "+", "%20")
}

// TOTPCode returns the six-digit code (RFC 6238) for a secret at time t.
func TOTPCode(secret string, t time.Time) (string, error) {
	key, err := decodeTOTPSecret(secret)
	if err != nil {
		return "", err
	}
	return hotp(key, t.Unix()/totpPeriod), nil
}

// VerifyTOTP reports whether code is valid at time t, allowing one period of
// clock skew. It also returns the matched time step: callers must reject steps
// that are not newer than the last one used by the same account, because a code
// must work only once (RFC 6238, section 5.2).
func VerifyTOTP(secret, code string, t time.Time) (step int64, ok bool) {
	key, err := decodeTOTPSecret(secret)
	if err != nil {
		return 0, false
	}
	current := t.Unix() / totpPeriod
	// Check every candidate without an early exit, so timing does not reveal
	// which period matched.
	for candidate := current - totpSkew; candidate <= current+totpSkew; candidate++ {
		if subtle.ConstantTimeCompare([]byte(hotp(key, candidate)), []byte(code)) == 1 {
			step, ok = candidate, true
		}
	}
	return step, ok
}

// hotp computes an HOTP value (RFC 4226, section 5.3). SHA-1 is the only
// algorithm all authenticator apps support, and its collision weakness does not
// affect HMAC.
func hotp(key []byte, counter int64) string {
	mac := hmac.New(sha1.New, key)
	mac.Write(binary.BigEndian.AppendUint64(nil, uint64(counter)))
	sum := mac.Sum(nil)

	// Dynamic truncation: the low nibble of the last byte selects four bytes, and
	// the top bit is cleared to avoid signed/unsigned ambiguity.
	offset := sum[len(sum)-1] & 0x0f
	value := binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff
	return fmt.Sprintf("%0*d", totpDigits, value%totpModulus)
}
