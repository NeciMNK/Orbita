package subserver

import (
	"strings"
	"testing"

	"github.com/NeciMNK/orbita/internal/pqcrypto"
)

// TestVLESSEncryptionFormats: Clash gets the encryption, while Sing-box, which cannot use the host,
// gets a config without it instead of a server that never answers.
func TestVLESSEncryptionFormats(t *testing.T) {
	pair, err := pqcrypto.GenerateVLESS(pqcrypto.RTT1)
	if err != nil {
		t.Fatal(err)
	}
	in := realityInbound(t, "vless", "tcp")
	in.VLESSDecryption, in.VLESSEncryption = pair.Decryption, pair.Encryption
	s := newTestServer(t)
	s.source.catalog.Hosts = []Host{
		newHost("p1", "PQ 1", "pq.example.net", false, in),
		newHost("d1", "NL 1", "nl.example.net", false, realityInbound(t, "vless", "tcp")),
	}

	clash := string(s.fetch("clash"))
	if strings.Count(clash, `encryption: "`+pair.Encryption+`"`) != 1 || strings.Count(clash, "encryption:") != 1 {
		t.Errorf("unexpected encryption in the Clash config: %s", clash)
	}
	singbox := string(s.fetch("singbox"))
	if strings.Contains(singbox, "pq.example.net") || !strings.Contains(singbox, "nl.example.net") {
		t.Errorf("unexpected hosts in the Sing-box config: %s", singbox)
	}
	if xray := string(s.fetch("xray")); !strings.Contains(xray, pair.Encryption) || strings.Contains(xray, pair.Decryption) {
		t.Error("the Xray config must contain the client string only")
	}
}
