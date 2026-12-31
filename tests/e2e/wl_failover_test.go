//go:build e2e

// Package e2e verifies the allowlist failover with real processes in Docker.
//
// Data flow: the test creates a CA, starts the panel, and configures a direct host, a
// relay host and a user through the REST API. It renders the exit node configs with the
// production protocol driver and downloads the subscription like a client app. The
// client container runs the WL_Balancer profile from it without changes. The three
// scenarios then break the network step by step and check through which exit node the
// client's requests arrive.
//
// Boundaries: nothing leaves the testbed, see docker-compose.wl.yml and stub/main.go. The
// panel has no part in the failover itself, which happens in the client. Node agents
// are not covered.
//
//	go test -tags e2e -count=1 -timeout 30m -v ./tests/e2e
//
// ORBITA_E2E_KEEP=1 keeps the containers and the .runtime directory for debugging.
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NeciMNK/orbita/internal/auth"
	"github.com/NeciMNK/orbita/internal/pki"
	"github.com/NeciMNK/orbita/internal/protocol"
)

// These values must match docker-compose.wl.yml and zone.example.test.
const (
	adminPassword = "e2e-only-password"
	dnsZoneID     = "0123456789abcdef0123456789abcdef"
	accessNetwork = "orbita-e2e-access"

	directDomain = "direct.example.test"
	relayDomain  = "wl.example.test"
	relay2IP     = "192.175.48.22"

	// Source addresses that the whoami service sees.
	directExitIP = "198.51.100.11"
	relayExitIP  = "198.51.100.12"
)

const (
	composeTimeout = 15 * time.Minute // includes building the panel image
	settleTimeout  = 90 * time.Second
	// failoverTarget is the goal of the blueprint. Exceeding it is reported, but does not
	// fail the test, because shared CI machines are slow.
	failoverTarget = 60 * time.Second
	// failoverTimeout covers two full probe cycles of the balancer (20s x 2 samples)
	// plus their timeouts.
	failoverTimeout = 150 * time.Second
	swapTimeout     = 60 * time.Second
)

// TestAllowlistFailover runs the scenarios in order: each starts from the network state
// that the previous one left behind.
func TestAllowlistFailover(t *testing.T) {
	requireDocker(t)
	tb := newTestbed(t)

	tb.scenario("direct traffic bypasses the relay", func(t *testing.T) {
		// Until the first probes are done, the balancer uses its fallback, the relay.
		tb.waitForExit(t, directExitIP, settleTimeout)
		for i := range 10 {
			exit, err := tb.exitIP()
			if err != nil {
				t.Fatal(err)
			}
			if exit != directExitIP {
				t.Fatalf("request %d left through %s, want the direct exit %s", i, exit, directExitIP)
			}
		}
	})

	tb.scenario("an allowlist block triggers WL_Balancer failover", func(t *testing.T) {
		// Disconnecting drops packets silently, like a filter. Stopping the container
		// would refuse connections, which clients notice much faster.
		tb.run(t, "network", "disconnect", accessNetwork, tb.containerID(t, "exit-direct"))
		took := tb.waitForExit(t, relayExitIP, failoverTimeout)
		t.Logf("failover took %v, the target is %v", took.Round(time.Second), failoverTarget)
	})

	tb.scenario("SwapRelayIP recovers from a relay outage without a re-import", func(t *testing.T) {
		clientStart := tb.clientStartTime(t)
		tb.compose(t, "stop", "--timeout", "2", "wl-relay-1")
		// Without this check the test would also pass if relay 1 were not in use at all.
		if exit, err := tb.exitIP(); err == nil {
			t.Fatalf("a request succeeded through %s although every path is down", exit)
		}

		tb.api.call(t, http.MethodPost, "/hosts/"+tb.relayHostID+"/swap-relay-ip", map[string]string{"new_ip": relay2IP}, nil)
		took := tb.waitForExit(t, relayExitIP, swapTimeout)
		t.Logf("recovery after the swap took %v", took.Round(time.Second))

		// The client recovered by itself: same process, same config, and a new download
		// would not have given it anything else.
		if now := tb.clientStartTime(t); now != clientStart {
			t.Errorf("the client was restarted at %s", now)
		}
		if profile := tb.downloadProfile(t); !bytes.Equal(profile, tb.profile) {
			t.Errorf("the swap changed the subscription:\nbefore: %s\nafter:  %s", tb.profile, profile)
		}
	})
}

// requireDocker skips the test on developer machines without Docker. In CI a skipped
// test would look like a passed one, so it fails there.
func requireDocker(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var err error
	for _, args := range [][]string{{"compose", "version"}, {"info"}} {
		var out []byte
		if out, err = exec.CommandContext(ctx, "docker", args...).CombinedOutput(); err != nil {
			err = fmt.Errorf("docker %s: %w: %s", strings.Join(args, " "), err, bytes.TrimSpace(out))
			break
		}
	}
	switch {
	case err == nil:
	case os.Getenv("CI") == "true":
		t.Fatalf("the E2E test needs Docker with the compose plugin: %v", err)
	default:
		t.Skipf("the E2E test needs Docker with the compose plugin: %v", err)
	}
}

// testbed is a running compose project with its configured panel.
type testbed struct {
	t           *testing.T
	runtime     string // directory of the generated files, absolute
	api         *panelAPI
	subToken    string
	relayHostID string
	profile     []byte // the profile that the client runs
}

// scenario runs a subtest and stops at the first failure, because the later scenarios
// depend on the state it leaves.
func (tb *testbed) scenario(name string, run func(t *testing.T)) {
	tb.t.Helper()
	if !tb.t.Run(name, run) {
		tb.t.FailNow()
	}
}

func newTestbed(t *testing.T) *testbed {
	t.Helper()
	runtime, err := filepath.Abs(".runtime")
	if err != nil {
		t.Fatal(err)
	}
	tb := &testbed{t: t, runtime: runtime}
	keep := os.Getenv("ORBITA_E2E_KEEP") == "1"

	// Remove what an interrupted or kept run left behind.
	tb.compose(t, "down", "--volumes", "--remove-orphans")
	if err := os.RemoveAll(runtime); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			if logs, err := tb.docker("compose", "-f", composeFile, "logs", "--no-color", "--tail", "60"); err == nil {
				t.Logf("container logs:\n%s", logs)
			}
		}
		if keep {
			return
		}
		if _, err := tb.docker("compose", "-f", composeFile, "down", "--volumes", "--remove-orphans"); err != nil {
			t.Errorf("remove the testbed: %v", err)
		}
		if err := os.RemoveAll(runtime); err != nil {
			t.Errorf("remove the generated files: %v", err)
		}
	})

	tb.writeCertificates()
	zone, err := os.ReadFile("zone.example.test")
	if err != nil {
		t.Fatal(err)
	}
	tb.write("zones/zone.example.test", zone)

	// The exit nodes need the user's UUID, which only a running panel can issue.
	tb.compose(t, "up", "--detach", "--build", "--wait", "stub", "panel")
	tb.configure()
	tb.profile = tb.downloadProfile(t)
	tb.write("client/config.json", tb.profile)
	tb.write("client/resolv.conf", []byte("nameserver 192.175.48.53\n"))
	tb.compose(t, "up", "--detach", "--wait")
	return tb
}

// write stores a generated file. Everything is world-readable, because some images run
// as an unprivileged user. The keys are worthless outside the testbed.
func (tb *testbed) write(name string, data []byte) {
	tb.t.Helper()
	path := filepath.Join(tb.runtime, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		tb.t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		tb.t.Fatal(err)
	}
	// Unlike the calls above, Chmod is not limited by a strict umask.
	if err := errors.Join(os.Chmod(filepath.Dir(path), 0o755), os.Chmod(path, 0o644)); err != nil {
		tb.t.Fatal(err)
	}
}

// writeCertificates creates a CA and one certificate for all TLS servers. It is trusted
// only inside the panel and client containers.
func (tb *testbed) writeCertificates() {
	tb.t.Helper()
	ca, err := pki.NewCA("Orbita E2E")
	if err != nil {
		tb.t.Fatal(err)
	}
	key, keyPEM, err := pki.GenerateKey()
	if err != nil {
		tb.t.Fatal(err)
	}
	// The exit node needs the relay's name too: relays forward TLS without ending it.
	cert, err := ca.SignServer(
		[]string{directDomain, relayDomain, "api.cloudflare.com", "www.gstatic.com"}, &key.PublicKey)
	if err != nil {
		tb.t.Fatal(err)
	}
	tb.write("ca/ca.crt", ca.CertPEM())
	tb.write("tls/server.crt", pki.EncodeCertificate(cert))
	tb.write("tls/server.key", keyPEM)
}

// configure creates the user, both hosts and the exit node configs.
func (tb *testbed) configure() {
	t := tb.t
	t.Helper()
	tb.api = newPanelAPI(t)
	tb.api.call(t, http.MethodPost, "/auth/login", map[string]string{"username": "admin", "password": adminPassword}, nil)

	var user struct {
		VLESSUUID string `json:"vless_uuid"`
		SubToken  string `json:"sub_token"`
	}
	tb.api.call(t, http.MethodPost, "/users", map[string]any{"username": "e2e", "expire_days": 1}, &user)
	tb.subToken = user.SubToken

	var relayNode, direct, relay struct {
		ID string `json:"id"`
	}
	tb.api.call(t, http.MethodPost, "/nodes", map[string]string{"name": "wl-relay", "role": "wl_relay"}, &relayNode)

	directInbound, relayInbound := inbound("direct"), inbound("wl")
	tb.api.call(t, http.MethodPost, "/hosts", map[string]any{
		"name": "Direct", "domain": directDomain, "port": 443, "inbound": directInbound,
	}, &direct)
	tb.api.call(t, http.MethodPost, "/hosts", map[string]any{
		"name": "Relay", "domain": relayDomain, "port": 443, "inbound": relayInbound,
		"is_whitelist_relay": true, "relay_node_id": relayNode.ID, "decoy_host_id": direct.ID,
		"dns_provider": "cloudflare", "dns_zone_id": dnsZoneID,
	}, &relay)
	tb.relayHostID = relay.ID

	users := []protocol.UserCredential{{Email: "e2e", UUID: user.VLESSUUID}}
	tb.writeExitConfig("exit-direct", directInbound, users)
	tb.writeExitConfig("exit-wl", relayInbound, users)
}

// inbound returns a VLESS + WS + TLS inbound. This transport needs no third-party site,
// unlike Reality, whose target would have to be part of the testbed.
func inbound(tag string) protocol.Inbound {
	return protocol.Inbound{
		Tag: tag, Protocol: "vless", ListenPort: 443, Network: "ws", Security: "tls", Enabled: true,
		TransportParams: json.RawMessage(`{"server":{"path":"/e2e"}}`),
		Settings: json.RawMessage(
			`{"certificates":[{"certificate_file":"/e2e/tls/server.crt","key_file":"/e2e/tls/server.key"}]}`),
	}
}

// writeExitConfig renders the server side with the same driver that the panel uses for
// real nodes, so client and server settings are tested against each other.
func (tb *testbed) writeExitConfig(service string, in protocol.Inbound, users []protocol.UserCredential) {
	tb.t.Helper()
	rendered, err := protocol.NewVLESS().RenderServerConfig(in, users)
	if err != nil {
		tb.t.Fatal(err)
	}
	config, err := json.Marshal(map[string]any{
		"log":       map[string]string{"loglevel": "warning"},
		"inbounds":  []json.RawMessage{rendered},
		"outbounds": []any{map[string]string{"protocol": "freedom"}},
	})
	if err != nil {
		tb.t.Fatal(err)
	}
	tb.write(service+"/config.json", config)
}

// downloadProfile fetches the subscription like a client app and returns its
// WL_Balancer profile.
func (tb *testbed) downloadProfile(t *testing.T) []byte {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:"+port("ORBITA_E2E_SUB_PORT", "18081")+"/sub/"+tb.subToken, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("User-Agent", "Happ/1.0")
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("download the subscription: %s (%v): %s", resp.Status, err, body)
	}
	var profiles []json.RawMessage
	if err := json.Unmarshal(body, &profiles); err != nil {
		t.Fatalf("the subscription is not a JSON array: %v", err)
	}
	for _, profile := range profiles {
		var header struct {
			Remarks string `json:"remarks"`
		}
		if err := json.Unmarshal(profile, &header); err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(header.Remarks, "WL_Balancer") {
			return profile
		}
	}
	t.Fatalf("the subscription has no WL_Balancer profile: %s", body)
	return nil
}

// exitIP sends one request through the client and returns the address of the exit node
// that it came from.
func (tb *testbed) exitIP() (string, error) {
	out, err := tb.docker("compose", "-f", composeFile, "exec", "-T", "client-shell",
		"env", "http_proxy=http://127.0.0.1:10809",
		"wget", "-q", "-T", "5", "-O", "-", "http://whoami.example.test/whoami")
	return strings.TrimSpace(out), err
}

// waitForExit polls until requests leave through the wanted exit node, and returns how
// long that took. Failed requests are expected while the balancer has not reacted yet.
func (tb *testbed) waitForExit(t *testing.T, want string, limit time.Duration) time.Duration {
	t.Helper()
	start := time.Now()
	for {
		exit, err := tb.exitIP()
		if err == nil && exit == want {
			return time.Since(start)
		}
		if time.Since(start) > limit {
			t.Fatalf("no traffic through %s within %v, last answer: %q (%v)", want, limit, exit, err)
		}
		time.Sleep(time.Second)
	}
}

func (tb *testbed) containerID(t *testing.T, service string) string {
	t.Helper()
	id := strings.TrimSpace(tb.compose(t, "ps", "--quiet", service))
	if id == "" {
		t.Fatalf("%s is not running", service)
	}
	return id
}

// clientStartTime identifies the running client process.
func (tb *testbed) clientStartTime(t *testing.T) string {
	t.Helper()
	return strings.TrimSpace(tb.run(t, "inspect", "--format", "{{.State.StartedAt}}", tb.containerID(t, "client")))
}

const composeFile = "docker-compose.wl.yml"

// compose runs docker compose for the testbed and returns its standard output.
func (tb *testbed) compose(t *testing.T, args ...string) string {
	t.Helper()
	return tb.run(t, append([]string{"compose", "-f", composeFile}, args...)...)
}

// run executes docker and fails the test if that fails.
func (tb *testbed) run(t *testing.T, args ...string) string {
	t.Helper()
	out, err := tb.docker(args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// docker executes docker and returns its standard output.
func (tb *testbed) docker(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), composeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = append(os.Environ(), "ORBITA_E2E_RUNTIME="+filepath.ToSlash(tb.runtime))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("docker %s: %w: %s", strings.Join(args, " "), err, bytes.TrimSpace(stderr.Bytes()))
	}
	return stdout.String(), nil
}

// port returns a published port, which can be changed if the default is in use.
func port(variable, fallback string) string {
	if value := os.Getenv(variable); value != "" {
		return value
	}
	return fallback
}

// panelAPI is a REST client with an admin session.
type panelAPI struct {
	base *url.URL
	http *http.Client
}

func newPanelAPI(t *testing.T) *panelAPI {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &panelAPI{
		base: &url.URL{Scheme: "http", Host: "127.0.0.1:" + port("ORBITA_E2E_PANEL_PORT", "18080")},
		http: &http.Client{Jar: jar, Timeout: 30 * time.Second},
	}
}

// call sends a request and decodes the answer into out unless it is nil.
func (p *panelAPI) call(t *testing.T, method, path string, body, out any) {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(method, p.base.String()+"/api/v1"+path, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for _, cookie := range p.http.Jar.Cookies(p.base) {
		// Repeat the CSRF cookie in a header, as the web UI does.
		if cookie.Name == (auth.Cookies{Insecure: true}).CSRFName() {
			req.Header.Set(auth.CSRFHeader, cookie.Value)
		}
	}
	resp, err := p.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode >= 300 {
		t.Fatalf("%s %s: %s: %s", method, path, resp.Status, answer)
	}
	if out == nil {
		return
	}
	if err := json.Unmarshal(answer, out); err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
}
