package api

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NeciMNK/orbita/internal/nodecontrol"
	"github.com/NeciMNK/orbita/internal/pki"
	"github.com/NeciMNK/orbita/internal/protocol"
	"github.com/NeciMNK/orbita/internal/webhooks"
)

// panel is routingAPI with webhooks and a state file.
type panel struct {
	*routingAPI
	dir   string
	ca    *pki.CA
	hooks *webhooks.Dispatcher
}

// openPanel starts a panel on a data directory, like cmd/panel does.
func openPanel(t *testing.T, dir string, ca *pki.CA) (*panel, error) {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	p := &panel{routingAPI: &routingAPI{testAPI: newTestAPI(t)}, dir: dir, ca: ca}
	registry, err := protocol.NewBuiltinRegistry()
	if err != nil {
		t.Fatal(err)
	}
	p.hub, err = nodecontrol.NewHub(nodecontrol.HubOptions{
		CA: ca, Drivers: registry, MasterEndpoints: []string{"m1.example.com:8443"},
		Traffic: p.store.AddTraffic, Changed: p.store.MarkDirty,
	})
	if err != nil {
		t.Fatal(err)
	}
	p.hooks = webhooks.NewDispatcher(webhooks.Options{Logger: logger})
	t.Cleanup(p.hooks.Close)
	if err := p.store.OpenState(StateOptions{Dir: dir, Nodes: p.hub, Webhooks: p.hooks, Logger: logger}); err != nil {
		return nil, err
	}
	p.service = NewRoutingService(p.store, p.hub, nil, logger)
	p.handler = NewHandler(Options{
		Registry: registry, Store: p.store, Nodes: p.hub, Routing: p.service, Webhooks: p.hooks, Logger: logger, disableAuth: true,
	})
	return p, nil
}

func newPanel(t *testing.T) *panel {
	t.Helper()
	ca, err := pki.NewCA("test")
	if err != nil {
		t.Fatal(err)
	}
	p, err := openPanel(t, filepath.Join(t.TempDir(), "data"), ca)
	if err != nil {
		t.Fatal(err)
	}
	p.certs = make(map[string]*x509.Certificate)
	return p
}

// restart opens a second panel on the same directory without any orderly shutdown.
func (p *panel) restart() *panel {
	p.t.Helper()
	next, err := openPanel(p.t, p.dir, p.ca)
	if err != nil {
		p.t.Fatal(err)
	}
	next.certs = p.certs
	return next
}

// comparable decodes a state document without the values that change by themselves.
func comparable(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	delete(doc, "saved_at")
	for _, node := range doc["nodes"].([]any) {
		delete(node.(map[string]any), "last_seen_at")
		delete(node.(map[string]any), "heartbeat")
	}
	return doc
}

func (p *panel) live() map[string]any {
	p.t.Helper()
	data, err := p.store.MarshalState()
	if err != nil {
		p.t.Fatal(err)
	}
	return comparable(p.t, data)
}

func (p *panel) stored() map[string]any {
	p.t.Helper()
	data, err := os.ReadFile(filepath.Join(p.dir, stateFile))
	if err != nil {
		p.t.Fatal(err)
	}
	return comparable(p.t, data)
}

// wantSame reports the sections in which two documents differ.
func wantSame(t *testing.T, when string, got, want map[string]any) {
	t.Helper()
	for key := range want {
		if !reflect.DeepEqual(got[key], want[key]) {
			t.Errorf("%s: %s differs:\n got %v\nwant %v", when, key, got[key], want[key])
		}
	}
}

// TestStateSurvivesRestart changes every kind of resource, checks that each change is in the
// file as soon as the API has answered, and then compares the panel with its successor.
func TestStateSurvivesRestart(t *testing.T) {
	p := newPanel(t)
	saved := func(what string) {
		t.Helper()
		wantSame(t, "after "+what, p.stored(), p.live())
	}
	saved("the first start")
	post := func(path, body string) map[string]any {
		t.Helper()
		out := call[map[string]any](p.testAPI, "POST", path, body, http.StatusCreated)
		saved("POST " + path)
		return out
	}
	put := func(path, body string) {
		t.Helper()
		call[any](p.testAPI, "PUT", path, body, http.StatusOK)
		saved("PUT " + path)
	}

	entry, exit := p.addNode("entry", "EE"), p.addNode("exit", "AA")
	saved("joining")
	alice := post("/users", `{"username":"alice","expire_days":30,"traffic_limit_bytes":1000}`)
	bob := post("/users", `{"username":"bob"}`)
	preset := post("/routing-presets", `{"name":"P","custom_direct_domains":["example.com"]}`)
	squad := post("/squads", fmt.Sprintf(`{"name":"S","routing_preset_id":%q,"user_ids":[%q]}`, preset["id"], alice["id"]))
	direct := post("/hosts", hostBody(t, nil))
	post("/hosts", hostBody(t, map[string]any{
		"name": "Relay", "domain": "relay.example.net", "is_whitelist_relay": true, "relay_node_id": entry,
		"decoy_host_id": direct["id"], "dns_zone_id": "zone", "standby_domains": []string{"b.example.net"},
	}))
	post("/hosts", hostBody(t, map[string]any{
		"name": "Transit", "domain": "192.0.2.10", "is_transit_relay": true, "decoy_host_id": direct["id"],
	}))
	put("/sub-settings", validSettings)
	post("/cascades", fmt.Sprintf(`{"name":"C","entry_node_id":%q,"exit_node_ids":[%q]}`, entry, exit))
	post("/fixed-exits", fmt.Sprintf(`{"user_id":%q,"exit_node_id":%q}`, bob["id"], exit))
	put("/ai-domains", fmt.Sprintf(`{"enabled":true,"domains":["ai.example.com"],"primary_node_id":%q}`, exit))
	put("/nodes/"+exit+"/warp", fmt.Sprintf(`{"enabled":false,"private_key":%q}`, base64.StdEncoding.EncodeToString(make([]byte, 32))))
	tier := post("/speed-tiers", `{"name":"T","min_mbps":1,"max_mbps":50}`)
	network := post("/home-networks", homeBody("Home", exit, "192.168.1.0/24"))
	post("/home-networks/"+network["id"].(string)+"/rules",
		fmt.Sprintf(`{"principal_type":"squad","principal_id":%q,"allowed_cidrs":["192.168.1.0/24"]}`, squad["id"]))
	free := post("/plans", `{"name":"Free","currency":"EUR","duration_days":0,"is_free_plan":true}`)
	post("/plans", fmt.Sprintf(`{"name":"Paid","price_cents":500,"currency":"EUR","duration_days":30,"speed_tier_id":%q}`, tier["id"]))
	post("/ledger", fmt.Sprintf(`{"kind":"income","amount_cents":500,"currency":"EUR","user_id":%q,"plan_id":%q,"note":"n"}`, alice["id"], free["id"]))
	server := post("/ledger/servers", `{"name":"Node","monthly_cost_cents":900,"currency":"EUR","billing_day":31,"term_discounts":[{"min_months":3,"discount_pct":5}]}`)
	post("/ledger/servers/"+server["id"].(string)+"/pay", `{"months":3}`)
	hook := post("/webhooks", `{"url":"https://hooks.example.com/x","events":["user.created"]}`)
	bot := NewTelegramBackend(p.store, "")
	if _, _, err := bot.Start(context.Background(), 42, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := bot.Invite(context.Background(), 42); err != nil {
		t.Fatal(err)
	}
	saved("the Telegram bot")

	// Exercise monthly traffic reset so traffic_history is also persisted and checked across restart.
	if _, err := p.hub.RecordTraffic(p.certs[exit], nodecontrol.TrafficReport{
		NodeID: exit, BootID: "b", ReportSeq: 1, Users: []nodecontrol.UserTraffic{{User: bob["id"].(string), UplinkBytes: 250}},
	}); err != nil {
		t.Fatal(err)
	}
	call[map[string]any](p.testAPI, "POST", "/traffic/reset-monthly", `{}`, http.StatusOK)

	// Changes that no request waits for are stored by the background loop.
	if _, err := p.hub.RecordTraffic(p.certs[exit], nodecontrol.TrafficReport{
		NodeID: exit, BootID: "b", ReportSeq: 2, Users: []nodecontrol.UserTraffic{{User: alice["id"].(string), UplinkBytes: 1000}},
	}); err != nil {
		t.Fatal(err)
	}
	p.store.announceLifecycle()
	if err := p.store.Flush(); err != nil {
		t.Fatal(err)
	}
	saved("a traffic report")

	want := p.live()
	for key, value := range want {
		// Certificates and the proxy are described only if their managers exist.
		if list, ok := value.([]any); ok && len(list) == 0 && key != "certificates" {
			t.Errorf("the test does not cover %s", key)
		}
	}
	next := p.restart()
	wantSame(t, "after the restart", next.live(), want)

	// The new panel must also behave the same, not only contain the same data.
	account, settings, ok := NewSubscriptionSource(next.store, next.hub, nil).Subscription(alice["sub_token"].(string))
	if !ok || account.ID != alice["id"] || account.Status != string(StatusLimited) || settings.ProfileTitle != "My VPN" {
		t.Errorf("unexpected subscription: %+v %+v %t", account, settings, ok)
	}
	if e := next.hooks.Export(); len(e) != 1 || e[0].Secret != hook["secret"] {
		t.Errorf("unexpected webhooks: %+v", e)
	}
	_, private := testInbound(t)
	if h := next.store.Hosts(); len(h) != 3 || h[0].Inbound.RealityPrivateKey == "" || private == "" ||
		h[0].IsTransitRelay || h[1].IsTransitRelay || !h[2].IsTransitRelay || h[2].DecoyHostID != direct["id"] {
		t.Errorf("unexpected hosts: %+v", h)
	}
	if _, totals := next.store.LedgerSummary(1); len(totals) != 1 || totals[0].NetCents != 500-2565 { // three months of the server with 5% off
		t.Errorf("unexpected totals: %+v", totals)
	}
	if _, created, err := NewTelegramBackend(next.store, "").Start(context.Background(), 42, "", ""); err != nil || created {
		t.Errorf("the linked account is unknown: %t, %v", created, err)
	}
	if nodes := next.hub.Nodes(); len(nodes) != 2 || !nodes[0].Enrolled || nodes[0].Address != "entry.example.net" {
		t.Errorf("unexpected nodes: %+v", nodes)
	}
	// Reconciling the restored state must not restart Xray anywhere.
	before := next.hub.Nodes()
	next.service.Reconcile()
	for i, n := range next.hub.Nodes() {
		if n.DesiredConfigVersion != before[i].DesiredConfigVersion {
			t.Errorf("the restart raised the config version of %s from %d to %d", n.Name, before[i].DesiredConfigVersion, n.DesiredConfigVersion)
		}
	}
	events := 0
	next.store.OnEvent(func(webhooks.Event, any) { events++ })
	if next.store.announceLifecycle(); events != 0 {
		t.Errorf("%d events were sent again", events)
	}
	last := next.store.RecentAudit(1)[0].ID
	call[any](next.testAPI, "DELETE", "/hosts/"+direct["id"].(string), "", http.StatusOK)
	if got := next.store.RecentAudit(1)[0].ID; got != last+1 {
		t.Errorf("audit IDs do not continue: %d after %d", got, last)
	}
	if hosts := next.restart().store.Hosts(); len(hosts) != 2 || hosts[0].DecoyHostID != "" || hosts[1].DecoyHostID != "" {
		t.Errorf("a deletion was not stored: %+v", hosts)
	}
}

func TestFirstStart(t *testing.T) {
	p := newPanel(t)
	info, err := os.Stat(filepath.Join(p.dir, stateFile))
	if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("unexpected state file: %v (%v)", info, err)
	}
	if got := p.restart().store.SubSettings(); !reflect.DeepEqual(got, NewMemoryStore().SubSettings()) {
		t.Errorf("the defaults changed: %+v", got)
	}
}

func TestDamagedStateIsAnError(t *testing.T) {
	p := newPanel(t)
	if _, err := p.store.CreateUser(NewUser{Username: "alice"}, Actor{}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(p.dir, stateFile)
	valid, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	duplicate := func() string {
		var doc map[string]any
		if err := json.Unmarshal(valid, &doc); err != nil {
			t.Fatal(err)
		}
		doc["users"] = append(doc["users"].([]any), doc["users"].([]any)...)
		out, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	for name, content := range map[string]string{
		"empty": "", "truncated": string(valid[:len(valid)/2]), "null": "null", "no version": "{}",
		"only a version": `{"schema_version":1}`, "newer": strings.Replace(string(valid), `"schema_version":1`, `"schema_version":2`, 1),
		"duplicate user": duplicate(),
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openPanel(t, p.dir, p.ca); err == nil || !strings.Contains(err.Error(), "state.json") {
			t.Errorf("%s: got %v", name, err)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != content {
			t.Errorf("%s: the file was changed: %v", name, err)
		}
		if CheckState([]byte(content)) == nil {
			t.Errorf("%s: CheckState accepts it", name)
		}
	}
	if err := CheckState(valid); err != nil {
		t.Errorf("CheckState refuses a valid state: %v", err)
	}
}

func TestConcurrentChanges(t *testing.T) {
	p := newPanel(t)
	const workers, each = 8, 10
	stop := make(chan struct{})
	var readers, writers sync.WaitGroup
	readers.Add(1)
	go func() { // every version of the file must be complete
		defer readers.Done()
		for {
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
			}
			// Windows refuses to open a file at the moment of its replacement.
			if data, err := os.ReadFile(filepath.Join(p.dir, stateFile)); err == nil && CheckState(data) != nil {
				t.Error("the file is damaged")
				return
			}
		}
	}()
	for w := range workers {
		writers.Add(1)
		go func() {
			defer writers.Done()
			for i := range each {
				if _, err := p.store.CreateUser(NewUser{Username: fmt.Sprintf("u-%d-%d", w, i)}, Actor{}); err != nil {
					t.Error(err)
				}
				if _, err := p.hub.RegisterNode(nodecontrol.NodeSpec{Name: fmt.Sprintf("n-%d-%d", w, i)}); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	writers.Wait()
	close(stop)
	readers.Wait()
	if err := p.store.Flush(); err != nil {
		t.Fatal(err)
	}
	next := p.restart()
	if users, nodes := len(next.store.ListUsers()), len(next.hub.Nodes()); users != workers*each || nodes != workers*each {
		t.Errorf("got %d users and %d nodes, want %d of both", users, nodes, workers*each)
	}
}

func TestStoredAuditLogIsBounded(t *testing.T) {
	p := newPanel(t)
	for range maxStoredAudit + 5 {
		p.store.recordAuth("auth.login_failed", "", Actor{})
	}
	if n := len(p.stored()["audit_logs"].([]any)); n != 0 {
		t.Errorf("failed logins caused writes: %d entries", n)
	}
	if err := p.store.Flush(); err != nil {
		t.Fatal(err)
	}
	log := p.restart().store.AuditLog()
	if len(log) != maxStoredAudit || log[len(log)-1].ID != maxStoredAudit+5 {
		t.Errorf("got %d entries, the last with ID %d", len(log), log[len(log)-1].ID)
	}
}

// TestFailedWriteIsRepeated replaces the file by a directory, which cannot be overwritten.
func TestFailedWriteIsRepeated(t *testing.T) {
	p := newPanel(t)
	path := filepath.Join(p.dir, stateFile)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := p.store.CreateUser(NewUser{Username: "alice"}, Actor{}); err != nil {
		t.Fatal(err)
	}
	if p.store.Flush() == nil {
		t.Fatal("the failure is hidden")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go p.store.RunPersistence(ctx)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the write was not repeated")
		}
	}
	if users := p.restart().store.ListUsers(); len(users) != 1 {
		t.Errorf("unexpected users: %+v", users)
	}
}

func TestMemoryOnlyWithoutDirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	store := NewMemoryStore()
	if err := store.OpenState(StateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateUser(NewUser{Username: "alice"}, Actor{}); err != nil {
		t.Fatal(err)
	}
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir("."); err != nil || len(entries) != 0 {
		t.Errorf("files were written: %v (%v)", entries, err)
	}
}
