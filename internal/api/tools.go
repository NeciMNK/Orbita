package api

// This file implements the tools of the connection wizard: random defaults for new inbounds and
// the search for Reality targets. They change nothing, so they leave no audit entry. Generated
// secrets exist only in the response until the admin saves the host.

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"math/big"
	"net/http"

	"github.com/NeciMNK/orbita/internal/pqcrypto"
	"github.com/NeciMNK/orbita/internal/protocol"
	"github.com/NeciMNK/orbita/internal/sniscan"
)

const (
	minRandomPort   = 10000
	maxRandomPort   = 60000
	shortIDCount    = 8
	randomPathChars = 12
	passwordChars   = 24

	alphanumeric = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
)

// randomInt returns a uniformly distributed number from low to high, both included.
func randomInt(low, high int64) int64 {
	n, err := rand.Int(rand.Reader, big.NewInt(high-low+1))
	if err != nil {
		panic(err) // cannot happen: the reader never fails since Go 1.24, and the range is positive
	}
	return low + n.Int64()
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b) // never fails since Go 1.24
	return b
}

func randomText(alphabet string, length int) string {
	out := make([]byte, length)
	for i := range out {
		out[i] = alphabet[randomInt(0, int64(len(alphabet)-1))]
	}
	return string(out)
}

// x25519Pair returns a new key pair in the given encoding.
func x25519Pair(enc *base64.Encoding) (private, public string) {
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		panic(err) // cannot happen, see randomInt
	}
	return enc.EncodeToString(key.Bytes()), enc.EncodeToString(key.PublicKey().Bytes())
}

// generatedKeys is the GeneratedKeys schema of api/openapi.yaml. Only the fields that the protocol
// uses are present.
type generatedKeys struct {
	Protocol string `json:"protocol"`
	Port     int    `json:"port"`

	UUID     string `json:"uuid,omitempty"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	Method   string `json:"method,omitempty"`
	Secret   string `json:"secret,omitempty"`

	// PrivateKey and PublicKey are Reality keys in base64url, or WireGuard keys in base64.
	PrivateKey   string   `json:"private_key,omitempty"`
	PublicKey    string   `json:"public_key,omitempty"`
	PresharedKey string   `json:"preshared_key,omitempty"`
	ShortIDs     []string `json:"short_ids,omitempty"`
	SpiderX      string   `json:"spider_x,omitempty"`
	Path         string   `json:"path,omitempty"`
	ServiceName  string   `json:"service_name,omitempty"` // gRPC
	Seed         string   `json:"seed,omitempty"`         // mKCP

	Obfuscation map[string]int64 `json:"obfuscation,omitempty"` // AmneziaWG
}

// newGeneratedKeys returns fresh values for a protocol; ok is false if it is unknown. method
// selects between a key of fitting length and a password for Shadowsocks.
func newGeneratedKeys(protocolID, method string) (keys generatedKeys, ok bool) {
	keys.Protocol = protocolID
	switch protocolID {
	case "vless", "vmess":
		keys.UUID = newUUID()
		keys.addStream()
	case "trojan":
		keys.Password = randomText(alphanumeric+"-_", passwordChars)
		keys.addStream()
	case "hysteria2", "tuic":
		keys.Password = randomText(alphanumeric+"-_", passwordChars)
		if protocolID == "tuic" {
			keys.UUID = newUUID() // TUIC identifies users by both
		}
	case "shadowsocks-2022":
		if method == "" {
			method = "2022-blake3-aes-256-gcm"
		}
		length, known := protocol.ShadowsocksKeyLength(method)
		if !known {
			return generatedKeys{}, false
		}
		keys.Method, keys.Password = method, randomText(alphanumeric+"-_", passwordChars)
		if length > 0 { // the 2022 methods take a key instead of a password
			keys.Password = base64.StdEncoding.EncodeToString(randomBytes(length))
		}
	case "wireguard", "amneziawg":
		keys.PrivateKey, keys.PublicKey = x25519Pair(base64.StdEncoding)
		keys.PresharedKey = base64.StdEncoding.EncodeToString(randomBytes(32))
		if protocolID == "amneziawg" {
			keys.Obfuscation = newObfuscation()
		}
	case "mtproto":
		keys.Secret = hex.EncodeToString(randomBytes(16))
	case "http", "socks", "mixed":
		keys.Username = randomText("abcdefghijklmnopqrstuvwxyz", 10)
		keys.Password = randomText(alphanumeric+"-_", passwordChars)
	case "tunnel": // has no credentials
	default:
		return generatedKeys{}, false
	}
	return keys, true
}

// addStream adds what the transports of Xray can use, whichever of them the admin chooses.
func (k *generatedKeys) addStream() {
	k.PrivateKey, k.PublicKey = x25519Pair(base64.RawURLEncoding)
	for range shortIDCount {
		// Different lengths, 4 to 16 digits. Reality requires whole bytes.
		k.ShortIDs = append(k.ShortIDs, hex.EncodeToString(randomBytes(int(randomInt(2, 8)))))
	}
	k.SpiderX = "/" + randomText(alphanumeric, randomPathChars)
	k.Path = "/" + randomText(alphanumeric, randomPathChars)
	k.ServiceName = randomText(alphanumeric, randomPathChars)
	k.Seed = randomText(alphanumeric, passwordChars)
}

// newObfuscation returns random AmneziaWG parameters that follow the rules of the driver. Defaults
// shared by all installations would be a fingerprint themselves.
func newObfuscation() map[string]int64 {
	p := map[string]int64{"Jc": randomInt(3, 10), "Jmin": randomInt(40, 80), "Jmax": randomInt(100, 500), "S1": randomInt(15, 150)}
	for {
		// With S1 + 56 both handshake messages would have the same size.
		if p["S2"] = randomInt(15, 150); p["S2"] != p["S1"]+56 {
			break
		}
	}
	// One value from each quarter of the range, so that they always differ.
	const quarter = 1 << 29
	for i, name := range []string{"H1", "H2", "H3", "H4"} {
		p[name] = randomInt(int64(i)*quarter+5, int64(i+1)*quarter-1)
	}
	return p
}

// unusedPort returns a random port that no host uses. Ports on which other programs of a node
// listen are not known to the panel.
func (s *MemoryStore) unusedPort() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	used := make(map[int64]bool, 2*len(s.hosts))
	for _, h := range s.hosts {
		used[int64(h.Port)], used[int64(h.Inbound.ListenPort)] = true, true
	}
	for _, link := range s.serviceLinks {
		used[int64(link.Port)] = true
	}
	port := randomInt(minRandomPort, maxRandomPort)
	for range maxRandomPort - minRandomPort { // bounded, in case all are used
		if !used[port] {
			break
		}
		if port++; port > maxRandomPort {
			port = minRandomPort
		}
	}
	return int(port)
}

// Values of "type" in a request for post-quantum keys.
const (
	keyTypeVLESS   = "vless_pq"
	keyTypeMLDSA65 = "mldsa65"
)

// generatedPQKeys is the GeneratedPQKeys schema of api/openapi.yaml. The names equal those of the
// inbound document, so that clients can copy the values as they are.
type generatedPQKeys struct {
	Type                 string `json:"type"`
	VLESSDecryption      string `json:"vless_decryption,omitempty"`
	VLESSEncryption      string `json:"vless_encryption,omitempty"`
	RealityMLDSA65Seed   string `json:"reality_mldsa65_seed,omitempty"`
	RealityMLDSA65Verify string `json:"reality_mldsa65_verify,omitempty"`
}

// newGeneratedPQKeys returns a fresh pair of the given type. rtt is for keyTypeVLESS only.
func newGeneratedPQKeys(keyType, rtt string) (generatedPQKeys, error) {
	keys := generatedPQKeys{Type: keyType}
	if keyType != keyTypeVLESS && rtt != "" {
		return generatedPQKeys{}, errors.New("rtt is only allowed for type vless_pq")
	}
	switch keyType {
	case keyTypeVLESS:
		// "600s" names the same setup from the view of the server: it issues tickets for 600
		// seconds, with which clients resume in 0-RTT mode.
		if rtt == "" || rtt == "600s" {
			rtt = pqcrypto.RTT0
		}
		pair, err := pqcrypto.GenerateVLESS(rtt)
		if err != nil {
			return generatedPQKeys{}, errors.New("rtt must be 0rtt, 1rtt or 600s")
		}
		keys.VLESSDecryption, keys.VLESSEncryption = pair.Decryption, pair.Encryption
	case keyTypeMLDSA65:
		keys.RealityMLDSA65Seed, keys.RealityMLDSA65Verify = pqcrypto.GenerateMLDSA65()
	default:
		return generatedPQKeys{}, errors.New("type must be vless_pq or mldsa65")
	}
	return keys, nil
}

// generateKeys returns either the defaults of a protocol or, if the request has a type, one
// post-quantum key pair.
func (s *server) generateKeys(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Protocol string `json:"protocol"`
		Method   string `json:"method"` // Shadowsocks only
		Type     string `json:"type"`
		RTT      string `json:"rtt"` // vless_pq only
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	if req.Type != "" {
		if req.Protocol != "" || req.Method != "" {
			s.writeError(w, http.StatusBadRequest, "type cannot be combined with protocol or method")
			return
		}
		keys, err := newGeneratedPQKeys(req.Type, req.RTT)
		if err != nil {
			s.writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		s.writeJSON(w, http.StatusOK, keys)
		return
	}
	keys, ok := newGeneratedKeys(req.Protocol, req.Method)
	if !ok {
		s.writeError(w, http.StatusBadRequest, "protocol or method is unknown")
		return
	}
	keys.Port = s.Store.unusedPort()
	s.writeJSON(w, http.StatusOK, keys)
}

func (s *server) scanSNI(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Target string `json:"target"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	result, err := s.scanner.Scan(r.Context(), req.Target)
	if err != nil {
		s.writeScanError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, result)
}

// findSNI scans the given candidates, or the built-in list if there are none. The body is optional.
func (s *server) findSNI(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Candidates []string `json:"candidates"`
	}
	if r.ContentLength != 0 && !s.readJSON(w, r, &req) {
		return
	}
	if len(req.Candidates) == 0 {
		req.Candidates = sniscan.DefaultCandidates()
	}
	results, err := s.scanner.Find(r.Context(), req.Candidates)
	if err != nil {
		s.writeScanError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, results)
}

func (s *server) writeScanError(w http.ResponseWriter, err error) {
	if errors.Is(err, sniscan.ErrInvalidTarget) || errors.Is(err, sniscan.ErrForbiddenTarget) {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.Logger.Error("SNI scan failed", "error", err)
	s.writeError(w, http.StatusInternalServerError, "internal error")
}
