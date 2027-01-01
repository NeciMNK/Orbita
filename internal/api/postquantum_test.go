package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/NeciMNK/orbita/internal/protocol"
)

// TestPostQuantumHost goes the way of the connection wizard: generate keys, create a host, list it.
func TestPostQuantumHost(t *testing.T) {
	a := newTestAPI(t)
	vless := call[generatedPQKeys](a, "POST", "/tools/generate-keys", `{"type":"vless_pq","rtt":"1rtt"}`, http.StatusOK)
	if !strings.Contains(vless.VLESSDecryption, ".600s.") || !strings.Contains(vless.VLESSEncryption, ".1rtt.") {
		t.Errorf("unexpected VLESS strings: %+v", vless)
	}
	for _, body := range []string{`{"type":"vless_pq"}`, `{"type":"vless_pq","rtt":"0rtt"}`, `{"type":"vless_pq","rtt":"600s"}`} {
		if k := call[generatedPQKeys](a, "POST", "/tools/generate-keys", body, http.StatusOK); !strings.Contains(k.VLESSEncryption, ".0rtt.") {
			t.Errorf("%s: unexpected client string", body)
		}
	}
	reality := call[generatedPQKeys](a, "POST", "/tools/generate-keys", `{"type":"mldsa65"}`, http.StatusOK)
	for _, body := range []string{
		`{}`, `{"type":"rsa"}`, `{"type":"vless_pq","rtt":"2rtt"}`, `{"type":"mldsa65","rtt":"0rtt"}`, `{"type":"mldsa65","protocol":"vless"}`,
	} {
		a.wantError("POST", "/tools/generate-keys", body, http.StatusBadRequest)
	}

	document, _ := testInbound(t)
	inbound := map[string]any{}
	if err := json.Unmarshal([]byte(document), &inbound); err != nil {
		t.Fatal(err)
	}
	inbound["vless_decryption"], inbound["vless_encryption"] = vless.VLESSDecryption, vless.VLESSEncryption
	inbound["reality_mldsa65_seed"], inbound["reality_mldsa65_verify"] = reality.RealityMLDSA65Seed, reality.RealityMLDSA65Verify
	created := call[hostInfo](a, "POST", "/hosts", hostBody(t, map[string]any{"inbound": inbound}), http.StatusCreated)
	if !created.Inbound.PQEncryption || !created.Inbound.PQSignature {
		t.Errorf("the protections are not reported: %+v", created.Inbound)
	}
	list := a.do("GET", "/hosts", "").Body.String()
	for _, secret := range []string{vless.VLESSDecryption, reality.RealityMLDSA65Seed} {
		if strings.Contains(list, secret) {
			t.Error("the host list contains a secret")
		}
	}

	// state.json stores the inbound in this form.
	stored, err := json.Marshal(a.store.Hosts()[0].Inbound)
	if err != nil {
		t.Fatal(err)
	}
	var restored protocol.Inbound
	if err := json.Unmarshal(stored, &restored); err != nil {
		t.Fatal(err)
	}
	if restored.VLESSDecryption != vless.VLESSDecryption || restored.VLESSEncryption != vless.VLESSEncryption ||
		restored.RealityMLDSA65Seed != reality.RealityMLDSA65Seed || restored.RealityMLDSA65Verify != reality.RealityMLDSA65Verify {
		t.Error("the keys do not survive saving")
	}

	inbound["vless_encryption"] = "none"
	a.wantError("POST", "/hosts", hostBody(t, map[string]any{"name": "NL 2", "inbound": inbound}), http.StatusBadRequest)
}
