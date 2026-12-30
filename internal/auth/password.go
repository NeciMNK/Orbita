package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const (
	passwordScheme     = "pbkdf2-sha256"
	passwordIterations = 210_000
	passwordSaltBytes  = 16

	// maxPasswordIterations bounds the work a corrupted or hostile stored hash
	// can cause during verification.
	maxPasswordIterations = 10_000_000

	// MinPasswordLength is the shortest password HashPassword accepts, in bytes.
	MinPasswordLength = 12
)

// ErrPasswordTooShort is returned by HashPassword for weak passwords.
var ErrPasswordTooShort = fmt.Errorf("password must have at least %d characters", MinPasswordLength)

var errMalformedHash = errors.New("malformed password hash")

// HashPassword derives a salted hash in the self-describing form
// "pbkdf2-sha256$<iterations>$<salt>$<key>". Storing the iteration count allows
// raising it later without invalidating existing hashes.
func HashPassword(password string) (string, error) {
	if len(password) < MinPasswordLength {
		return "", ErrPasswordTooShort
	}
	// A unique salt per hash defeats precomputed tables and hides equal passwords.
	var salt [passwordSaltBytes]byte
	_, _ = rand.Read(salt[:]) // never fails since Go 1.24
	key := pbkdf2SHA256([]byte(password), salt[:], passwordIterations)

	enc := base64.RawStdEncoding
	return fmt.Sprintf("%s$%d$%s$%s", passwordScheme, passwordIterations,
		enc.EncodeToString(salt[:]), enc.EncodeToString(key)), nil
}

// VerifyPassword reports whether password matches a hash from HashPassword.
// Malformed hashes never match.
func VerifyPassword(encodedHash, password string) bool {
	iterations, salt, want, err := parsePasswordHash(encodedHash)
	if err != nil {
		return false
	}
	got := pbkdf2SHA256([]byte(password), salt, iterations)
	// Constant time, so response timing does not reveal how many bytes match.
	return subtle.ConstantTimeCompare(got, want) == 1
}

func parsePasswordHash(encoded string) (iterations int, salt, key []byte, err error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != passwordScheme {
		return 0, nil, nil, errMalformedHash
	}
	iterations, err = strconv.Atoi(parts[1])
	if err != nil || iterations < 1 || iterations > maxPasswordIterations {
		return 0, nil, nil, errMalformedHash
	}
	salt, err = base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil || len(salt) < passwordSaltBytes {
		return 0, nil, nil, errMalformedHash
	}
	key, err = base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil || len(key) != sha256.Size {
		return 0, nil, nil, errMalformedHash
	}
	return iterations, salt, key, nil
}

// pbkdf2SHA256 implements PBKDF2 (RFC 8018, section 5.2) with HMAC-SHA256 for a
// 32-byte key. The key is exactly one HMAC output long, so only the first block
// is needed. A longer key would slow down the server but not an attacker, who
// can check a guess against one block.
func pbkdf2SHA256(password, salt []byte, iterations int) []byte {
	mac := hmac.New(sha256.New, password)
	mac.Write(salt)
	mac.Write(binary.BigEndian.AppendUint32(nil, 1)) // block index
	u := mac.Sum(nil)

	key := append([]byte(nil), u...)
	for range iterations - 1 {
		mac.Reset()
		mac.Write(u)
		u = mac.Sum(u[:0])
		subtle.XORBytes(key, key, u)
	}
	return key
}
