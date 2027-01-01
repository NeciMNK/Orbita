package api

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/NeciMNK/orbita/internal/cluster"
	"github.com/NeciMNK/orbita/internal/pki"
)

const newMaster = `{"name":"m3","address":"m3.example.com","role":"standby","priority":30}`

// joinBody returns a join request and the key that decrypts the cluster CA in the answer.
func joinBody(t *testing.T, token string) (string, *ecdh.PrivateKey) {
	t.Helper()
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(MasterJoinRequest{Token: token, PublicKey: key.PublicKey().Bytes()})
	if err != nil {
		t.Fatal(err)
	}
	return string(body), key
}

func TestMasterChangesNeedAllMastersOnline(t *testing.T) {
	a := newClusterAPI(t)
	if err := a.masters.Register(cluster.MasterNode{ID: "lost", Name: "lost", Priority: 50}); err != nil {
		t.Fatal(err)
	}
	owner := a.login("owner")
	for _, rec := range []string{
		owner.want("POST", "/masters", newMaster, http.StatusConflict).Body.String(),
		owner.want("PUT", "/masters/m2/priority", `{"priority":5}`, http.StatusConflict).Body.String(),
	} {
		if !strings.Contains(rec, "must be online") || !strings.Contains(rec, "lost") {
			t.Errorf("unclear error: %s", rec)
		}
	}
	if masters := a.masters.Masters(); len(masters) != 4 || masters[1].Priority != 20 {
		t.Errorf("a refused change was applied: %+v", masters)
	}
	if log := a.store.AuditLog(); len(log) != 1 { // the login
		t.Errorf("a refused change was audited: %+v", log)
	}
}

func TestMasterChangesAreForOwners(t *testing.T) {
	a := newClusterAPI(t)
	for _, role := range []string{"viewer", "operator"} {
		c := a.login(role)
		c.want("POST", "/masters", newMaster, http.StatusForbidden)
		c.want("PUT", "/masters/m2/priority", `{"priority":5}`, http.StatusForbidden)
		c.want("DELETE", "/masters/m2", "", http.StatusForbidden)
	}
}

func TestAddAndJoinMaster(t *testing.T) {
	a := newClusterAPI(t)
	if _, err := a.store.CreateUser(NewUser{Username: "alice"}, Actor{}); err != nil {
		t.Fatal(err)
	}
	owner := a.login("owner")
	created := decode[createMasterResponse](t, owner.want("POST", "/masters", newMaster, http.StatusCreated))
	if created.Master.Healthy || created.Master.Role != cluster.RoleStandby || time.Until(created.ExpiresAt) > masterTokenTTL {
		t.Errorf("unexpected master: %+v", created)
	}
	want := fmt.Sprintf("--join-master 'https://example.com' --token '%s' --name 'm3' --priority 30 --role standby --master-address 'm3.example.com'",
		created.JoinToken)
	if !strings.Contains(created.InstallCommand, "deploy/install.sh' | sudo bash") || !strings.HasSuffix(created.InstallCommand, want) {
		t.Errorf("unexpected command: %s", created.InstallCommand)
	}
	// Until it has joined, it counts as offline.
	owner.want("POST", "/masters", strings.ReplaceAll(newMaster, "m3", "m4"), http.StatusConflict)

	server := &client{authAPI: a.authAPI, ip: "192.0.2.50"}
	wrong, _ := joinBody(t, "wrong")
	server.want("POST", "/masters/join", wrong, http.StatusUnauthorized)
	server.want("POST", "/masters/join", fmt.Sprintf(`{"token":%q}`, created.JoinToken), http.StatusBadRequest) // no key
	body, key := joinBody(t, created.JoinToken)
	joined := decode[MasterJoinResponse](t, server.want("POST", "/masters/join", body, http.StatusOK))
	server.want("POST", "/masters/join", body, http.StatusUnauthorized) // only once
	if joined.Master.ID != created.Master.ID || !joined.Master.Healthy {
		t.Errorf("the master is not healthy: %+v", joined.Master)
	}
	caKey, err := pki.Open(key, joined.CAKeySealed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pki.ParseCA([]byte(joined.CACertPEM), caKey); err != nil {
		t.Error(err)
	}
	doc, err := decodeState(joined.State)
	if err != nil || len(doc.Users) != 1 || doc.Users[0].Username != "alice" || doc.Masters != nil {
		t.Errorf("unexpected snapshot (%v): %s", err, joined.State)
	}

	beat := fmt.Sprintf(`{"master_id":%q,"credential":%q}`, created.Master.ID, joined.Credential)
	if masters := decode[[]cluster.MasterNode](t, server.want("POST", "/masters/heartbeat", beat, http.StatusOK)); len(masters) != 4 {
		t.Errorf("unexpected masters: %+v", masters)
	}
	server.want("POST", "/masters/heartbeat", `{"master_id":"m2","credential":""}`, http.StatusUnauthorized)

	state, err := a.store.MarshalState()
	if err != nil {
		t.Fatal(err)
	}
	log, _ := json.Marshal(a.store.AuditLog())
	for _, secret := range []string{created.JoinToken, joined.Credential} {
		if strings.Contains(string(state)+string(log), secret) {
			t.Error("a token is stored in clear text")
		}
	}

	// Removing the master revokes its credential.
	owner.want("DELETE", "/masters/"+created.Master.ID, "", http.StatusOK)
	server.want("POST", "/masters/heartbeat", beat, http.StatusUnauthorized)
	owner.want("DELETE", "/masters/"+created.Master.ID, "", http.StatusNotFound)
	owner.want("DELETE", "/masters/m1", "", http.StatusConflict)
}

func TestWitnessGetsNoSecrets(t *testing.T) {
	a := newClusterAPI(t)
	created := decode[createMasterResponse](t, a.login("owner").want("POST", "/masters",
		`{"name":"w2","role":"witness","priority":0}`, http.StatusCreated))
	body := fmt.Sprintf(`{"token":%q}`, created.JoinToken)
	joined := decode[MasterJoinResponse](t, (&client{authAPI: a.authAPI, ip: "192.0.2.50"}).want("POST", "/masters/join", body, http.StatusOK))
	if joined.State != nil || joined.CACertPEM != "" || joined.CAKeySealed != nil || joined.Credential == "" {
		t.Errorf("unexpected answer: %+v", joined)
	}
}

func TestMasterTokenExpires(t *testing.T) {
	a := newClusterAPI(t)
	owner := a.login("owner")
	created := decode[createMasterResponse](t, owner.want("POST", "/masters", newMaster, http.StatusCreated))
	a.store.now = func() time.Time { return time.Now().Add(masterTokenTTL + time.Minute) }
	body, _ := joinBody(t, created.JoinToken)
	(&client{authAPI: a.authAPI, ip: "192.0.2.50"}).want("POST", "/masters/join", body, http.StatusUnauthorized)
	// It never joined and can be removed, which unblocks the cluster.
	owner.want("DELETE", "/masters/"+created.Master.ID, "", http.StatusOK)
	owner.want("POST", "/masters", newMaster, http.StatusCreated)
}

func TestCreateMasterValidation(t *testing.T) {
	owner := newClusterAPI(t).login("owner")
	for _, body := range []string{
		`{"name":"","role":"standby","priority":1}`,
		`{"name":"a'; reboot; '","role":"standby","priority":1}`,
		`{"name":"a","address":"a b","role":"standby","priority":1}`,
		`{"name":"a","address":"fe80::1%'x","role":"standby","priority":1}`,
		`{"name":"a","address":"a.example.com:0","role":"standby","priority":1}`,
		`{"name":"a","role":"leader","priority":1}`,
		`{"name":"a","role":"standby"}`,
		`{"name":"a","role":"standby","priority":-1}`,
		`{"name":"a","role":"standby","priority":10001}`,
	} {
		owner.want("POST", "/masters", body, http.StatusBadRequest)
	}
	owner.want("POST", "/masters", `{"name":"M2","role":"standby","priority":1}`, http.StatusConflict)
	for address, want := range map[string]bool{
		"192.0.2.1": true, "192.0.2.1:8443": true, "2001:db8::1": true, "[2001:db8::1]:8443": true,
		"m3.example.com:8443": true, "-a.example.com": false, "a:b": false, "https://a.example.com": false,
	} {
		if got := validMasterAddress(address); got != want {
			t.Errorf("%s: got %t", address, got)
		}
	}
}

func TestUpdateMasterPriority(t *testing.T) {
	a := newClusterAPI(t)
	owner := a.login("owner")
	master := decode[cluster.MasterNode](t, owner.want("PUT", "/masters/m1/priority", `{"priority":25}`, http.StatusOK))
	if master.ID != "m1" || master.Priority != 25 {
		t.Errorf("unexpected master: %+v", master)
	}
	log := a.store.AuditLog()
	if e := log[len(log)-1]; e.Action != "master.priority" || e.ResourceID != "m1" || e.AdminUsername != "owner" || e.Payload["priority"] != 25 {
		t.Errorf("unexpected audit entry: %+v", e)
	}
	owner.want("PUT", "/masters/w/priority", `{"priority":5}`, http.StatusConflict)
	owner.want("PUT", "/masters/nope/priority", `{"priority":5}`, http.StatusNotFound)
	owner.want("PUT", "/masters/m1/priority", `{}`, http.StatusBadRequest)
}

func TestMastersSurviveRestart(t *testing.T) {
	a := newClusterAPI(t)
	owner := a.login("owner")
	owner.want("PUT", "/masters/m1/priority", `{"priority":25}`, http.StatusOK) // m1 plays this panel
	owner.want("POST", "/masters", newMaster, http.StatusCreated)
	data, err := a.store.MarshalState()
	if err != nil {
		t.Fatal(err)
	}
	doc, err := decodeState(data)
	if err != nil {
		t.Fatal(err)
	}
	store, masters := NewMemoryStore(), cluster.NewCoordinator(cluster.Options{})
	if err := store.restore(doc); err != nil {
		t.Fatal(err)
	}
	if err := store.RestoreMasters(masters, cluster.MasterNode{ID: "new", Name: "m1", Priority: 10}); err != nil {
		t.Fatal(err)
	}
	if got := masters.Masters(); len(got) != 2 || got[0].ID != "new" || got[0].Priority != 25 || got[1].Name != "m3" {
		t.Errorf("unexpected masters: %+v", got)
	}
}

func TestMemberRefusesChanges(t *testing.T) {
	a := newClusterAPI(t)
	a.handler = NewHandler(Options{Store: a.store, Cluster: a.masters, JoinedTo: "https://m0.example.com"})
	owner := a.login("owner")
	for _, rec := range []string{
		owner.want("POST", "/masters", newMaster, http.StatusConflict).Body.String(),
		owner.want("PUT", "/masters/m2/priority", `{"priority":5}`, http.StatusConflict).Body.String(),
		owner.want("DELETE", "/masters/m2", "", http.StatusConflict).Body.String(),
		owner.want("POST", "/cluster/transfer", `{"target_id":"m2"}`, http.StatusConflict).Body.String(),
	} {
		if !strings.Contains(rec, "https://m0.example.com") {
			t.Errorf("the error does not name the managing panel: %s", rec)
		}
	}
}
