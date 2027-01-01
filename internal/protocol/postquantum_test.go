package protocol

import (
	"net/url"
	"strings"
	"testing"

	"github.com/NeciMNK/orbita/internal/pqcrypto"
)

// pqConfig returns a VLESS Reality inbound with both post-quantum protections.
func pqConfig(t *testing.T) object {
	t.Helper()
	pair, err := pqcrypto.GenerateVLESS(pqcrypto.RTT0)
	if err != nil {
		t.Fatal(err)
	}
	seed, verify := pqcrypto.GenerateMLDSA65()
	cfg := with(realityConfig(t, "tcp"), "flow", flowVision)
	cfg["vless_decryption"], cfg["vless_encryption"] = pair.Decryption, pair.Encryption
	cfg["reality_mldsa65_seed"], cfg["reality_mldsa65_verify"] = seed, verify
	return cfg
}

func TestPostQuantumRender(t *testing.T) {
	cfg := pqConfig(t)
	if err := NewVLESS().ValidateInbound(rawJSON(t, cfg)); err != nil {
		t.Fatal(err)
	}
	in := toInbound(t, cfg)
	user := UserCredential{Email: "a", UUID: testUUID}
	raw, err := NewVLESS().RenderServerConfig(in, []UserCredential{user})
	if err != nil {
		t.Fatal(err)
	}
	server := parseObject(t, raw)
	wantEqual(t, "decryption", dig(t, server, "settings", "decryption"), in.VLESSDecryption)
	wantEqual(t, "mldsa65Seed", dig(t, server, "streamSettings", "realitySettings", "mldsa65Seed"), in.RealityMLDSA65Seed)

	host := Host{Name: "pq", Domain: "pq.example.net", Port: 443, Inbound: in}
	out, err := NewVLESS().RenderClient(host, user, SubFormatXray)
	if err != nil {
		t.Fatal(err)
	}
	client := parseObject(t, out.JSON)
	wantEqual(t, "encryption", dig(t, client, "settings", "vnext", 0, "users", 0, "encryption"), in.VLESSEncryption)
	wantEqual(t, "mldsa65Verify", dig(t, client, "streamSettings", "realitySettings", "mldsa65Verify"), in.RealityMLDSA65Verify)

	link, err := NewVLESS().RenderClient(host, user, SubFormatURI)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(link.URI)
	if err != nil {
		t.Fatal(err)
	}
	wantEqual(t, "encryption in link", u.Query().Get("encryption"), in.VLESSEncryption)
	wantEqual(t, "pqv", u.Query().Get("pqv"), in.RealityMLDSA65Verify)

	// Neither side may see the key material of the other one.
	for _, secret := range []string{in.VLESSDecryption, in.RealityMLDSA65Seed} {
		if strings.Contains(string(out.JSON), secret) || strings.Contains(link.URI, secret) {
			t.Error("a client config contains a secret of the server")
		}
	}
}

func TestPostQuantumOffByDefault(t *testing.T) {
	in := toInbound(t, realityConfig(t, "tcp"))
	raw, err := NewVLESS().RenderServerConfig(in, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantEqual(t, "decryption", dig(t, parseObject(t, raw), "settings", "decryption"), "none")
	link, err := NewVLESS().RenderClient(Host{Name: "h", Domain: "h.example.net", Port: 443, Inbound: in}, UserCredential{UUID: testUUID}, SubFormatURI)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(link.URI, "encryption=none") || strings.Contains(link.URI, "pqv=") || strings.Contains(string(raw), "mldsa65") {
		t.Errorf("unexpected post-quantum settings: %s %s", link.URI, raw)
	}
}

// TestPostQuantumOtherProtocols: the Reality signature belongs to the transport, which Trojan and
// VMess share, while VLESS encryption must not be ignored silently.
func TestPostQuantumOtherProtocols(t *testing.T) {
	for _, d := range []ProtocolDriver{NewTrojan(), NewVMess()} {
		cfg := pqConfig(t)
		delete(cfg, "flow")
		if err := d.ValidateInbound(rawJSON(t, cfg)); err == nil || !strings.Contains(err.Error(), "only supported by vless") {
			t.Errorf("%s: got %v", d.ID(), err)
		}
		delete(cfg, "vless_decryption")
		delete(cfg, "vless_encryption")
		if err := d.ValidateInbound(rawJSON(t, cfg)); err != nil {
			t.Errorf("%s: %v", d.ID(), err)
		}
	}
	for _, field := range []string{"vless_decryption", "reality_mldsa65_seed"} {
		cfg := object{"tag": "s", "listen_port": 1080, field: "x"}
		if err := NewSOCKSProxy().ValidateInbound(rawJSON(t, cfg)); err == nil || !strings.Contains(err.Error(), "supported") {
			t.Errorf("socks with %s: got %v", field, err)
		}
	}
}
