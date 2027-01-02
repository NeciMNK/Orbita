package api

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/NeciMNK/orbita/internal/protocol"
)

func TestToolsAreForOperators(t *testing.T) {
	a := newAuthAPI(t)
	viewer, operator := a.login("viewer"), a.login("operator")
	for path, body := range map[string]string{
		// Refused before any network access.
		"/tools/generate-keys": `{"protocol":"nope"}`, "/tools/scan-sni": `{"target":"127.0.0.1"}`, "/tools/find-sni": `{"candidates":["localhost"]}`,
	} {
		(&client{authAPI: a, ip: "192.0.2.9"}).want("POST", path, body, http.StatusUnauthorized)
		viewer.want("POST", path, body, http.StatusForbidden)
		operator.want("POST", path, body, http.StatusBadRequest)
	}
}

// TestGeneratedKeysAreAccepted puts the generated values into inbounds and lets the drivers judge.
func TestGeneratedKeysAreAccepted(t *testing.T) {
	registry, err := protocol.NewBuiltinRegistry()
	if err != nil {
		t.Fatal(err)
	}
	a := newTestAPI(t)
	const tls = `"certificate_file":"/c","key_file":"/k"`
	path := regexp.MustCompile(`^/[A-Za-z0-9]{12}$`)
	for _, driver := range registry.List() {
		id := driver.ID()
		seen := map[string]bool{}
		for range 20 {
			body := a.do("POST", "/tools/generate-keys", fmt.Sprintf(`{"protocol":%q}`, id)).Body.String()
			var k generatedKeys
			if err := json.Unmarshal([]byte(body), &k); err != nil || k.Protocol != id {
				t.Fatalf("%s: %v: %s", id, err, body)
			}
			if k.Port < minRandomPort || k.Port > maxRandomPort {
				t.Errorf("%s: port %d is out of range", id, k.Port)
			}
			if seen[body] {
				t.Errorf("%s: the same values came twice", id)
			}
			seen[body] = true

			settings, stream := "{}", ""
			switch id {
			case "vless", "vmess", "trojan":
				if len(k.ShortIDs) != 8 || !path.MatchString(k.SpiderX) || !path.MatchString(k.Path) ||
					!path.MatchString("/"+k.ServiceName) || len(k.Seed) != 24 {
					t.Errorf("%s: unexpected stream values: %+v", id, k)
				}
				for _, s := range k.ShortIDs {
					if _, err := hex.DecodeString(s); err != nil || len(s) < 4 || len(s) > 16 {
						t.Errorf("%s: short id %q", id, s)
					}
				}
				if id == "trojan" && len(k.Password) != 24 || id != "trojan" && !uuidPattern.MatchString(k.UUID) {
					t.Errorf("%s: unexpected credential: %+v", id, k)
				}
				ids, _ := json.Marshal(k.ShortIDs)
				stream = fmt.Sprintf(`"network":"tcp","security":"reality","reality_target":"www.example.com:443","sni_pool":["www.example.com"],
					"reality_private_key":%q,"reality_public_key":%q,"reality_short_ids":%s,`, k.PrivateKey, k.PublicKey, ids)
			case "hysteria2", "tuic":
				if len(k.Password) != 24 {
					t.Errorf("%s: unexpected password", id)
				}
				settings = "{" + tls + "}"
				if id == "hysteria2" {
					settings = fmt.Sprintf(`{%s,"auth_url":"http://127.0.0.1:1/","obfs_password":%q}`, tls, k.Password)
				}
			case "shadowsocks-2022":
				settings = fmt.Sprintf(`{"method":%q,"password":%q}`, k.Method, k.Password)
			case "wireguard", "amneziawg":
				_, peer := x25519Pair(base64.StdEncoding) // the key of the server cannot be its peer
				peers := fmt.Sprintf(`"peers":[{"public_key":%q,"preshared_key":%q,"allowed_ips":["192.168.7.0/24"]}]`, peer, k.PresharedKey)
				settings = fmt.Sprintf(`{"private_key":%q,%s`, k.PrivateKey, peers)
				for name, value := range k.Obfuscation {
					settings += fmt.Sprintf(`,%q:%d`, name, value)
				}
				settings += "}"
			case "mtproto":
				settings = fmt.Sprintf(`{"secret":%q,"domain":"www.example.com"}`, k.Secret)
			case "tunnel":
				settings = `{"target_address":"192.0.2.1","target_port":53}`
			case "http", "socks", "mixed":
				if k.Username == "" || len(k.Password) != 24 {
					t.Errorf("%s: unexpected credential: %+v", id, k)
				}
			}
			if id == "vless" || id == "vmess" || id == "trojan" {
				settings = "{}"
			}
			doc := fmt.Sprintf(`{"tag":"t","protocol":%q,"listen_port":%d,%s"settings":%s}`, id, k.Port, stream, settings)
			if err := driver.ValidateInbound(json.RawMessage(doc)); err != nil {
				t.Fatalf("%s: %v", id, err)
			}
		}
	}

	short := call[generatedKeys](a, "POST", "/tools/generate-keys", `{"protocol":"shadowsocks-2022","method":"2022-blake3-aes-128-gcm"}`, http.StatusOK)
	if key, err := base64.StdEncoding.DecodeString(short.Password); err != nil || len(key) != 16 {
		t.Errorf("unexpected key length %d", len(key))
	}
	for _, method := range []string{"aes-256-gcm", "aes-128-gcm", "chacha20-ietf-poly1305", "xchacha20-ietf-poly1305", "none"} {
		classic := call[generatedKeys](a, "POST", "/tools/generate-keys", fmt.Sprintf(`{"protocol":"shadowsocks-2022","method":%q}`, method), http.StatusOK)
		if classic.Method != method || len(classic.Password) != 24 {
			t.Errorf("%s: unexpected values", method)
		}
	}
	a.wantError("POST", "/tools/generate-keys", `{"protocol":"shadowsocks-2022","method":"rc4"}`, http.StatusBadRequest)
	if log := fmt.Sprint(a.store.AuditLog()); strings.Contains(log, short.Password) {
		t.Error("the audit log contains a generated key")
	}
}

func TestUnusedPort(t *testing.T) {
	s := NewMemoryStore()
	for port := minRandomPort; port <= maxRandomPort; port++ {
		if port != 23456 {
			s.hosts = append(s.hosts, Host{Port: port})
		}
	}
	if got := s.unusedPort(); got != 23456 {
		t.Errorf("got %d, want the only free port", got)
	}
}

func TestScanEndpointsRefuseInternalTargets(t *testing.T) {
	a := newTestAPI(t)
	for _, target := range []string{"", "localhost:443", "10.0.0.1:443", "169.254.169.254:80", "[::1]:443", "http://example.com"} {
		a.wantError("POST", "/tools/scan-sni", fmt.Sprintf(`{"target":%q}`, target), http.StatusBadRequest)
		a.wantError("POST", "/tools/find-sni", fmt.Sprintf(`{"candidates":["www.example.com",%q]}`, target), http.StatusBadRequest)
	}
}
