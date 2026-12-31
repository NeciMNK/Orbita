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

	Obfuscation map[string]int64 `json:"obfuscation,omitempty"` // AmneziaWG
}

// newGeneratedKeys returns fresh values for a protocol; ok is false if it is unknown. method
// selects the key length of Shadowsocks.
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
		length := map[string]int{
			"2022-blake3-aes-128-gcm": 16, "2022-blake3-aes-256-gcm": 32, "2022-blake3-chacha20-poly1305": 32,
		}
		if method == "" {
			method = "2022-blake3-aes-256-gcm"
		}
		if length[method] == 0 {
			return generatedKeys{}, false
		}
		keys.Method, keys.Password = method, base64.StdEncoding.EncodeToString(randomBytes(length[method]))
	case "wireguard", "amneziawg":
		keys.PrivateKey, keys.PublicKey = x25519Pair(base64.StdEncoding)
		keys.PresharedKey = base64.StdEncoding.EncodeToString(randomBytes(32))
		if protocolID == "amneziawg" {
			keys.Obfuscation = newObfuscation()
		}
	case "mtproto":
		keys.Secret = hex.EncodeToString(randomBytes(16))
	case "http", "socks":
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

func (s *server) generateKeys(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Protocol string `json:"protocol"`
		Method   string `json:"method"` // Shadowsocks only
	}
	if !s.readJSON(w, r, &req) {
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
