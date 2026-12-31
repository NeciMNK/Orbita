package webhooks

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/NeciMNK/orbita/internal/ports"
)

const testSecret = "0123456789abcdef"

// request is what the fake receiver saw.
type request struct {
	header http.Header
	body   []byte
}

// receiver answers with the given statuses in turn, then with 200.
func receiver(t *testing.T, statuses ...int) (*httptest.Server, <-chan request) {
	t.Helper()
	requests := make(chan request, 100)
	replies := make(chan int, len(statuses))
	for _, status := range statuses {
		replies <- status
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		status := http.StatusOK
		select {
		case status = <-replies:
		default:
		}
		w.WriteHeader(status)
		requests <- request{r.Header.Clone(), body}
	}))
	t.Cleanup(server.Close)
	return server, requests
}

func newTestDispatcher(t *testing.T, allowPrivate bool) *Dispatcher {
	t.Helper()
	d := NewDispatcher(Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), AllowPrivateTargets: allowPrivate,
		MaxAttempts: 3, InitialDelay: time.Millisecond,
	})
	t.Cleanup(d.Close)
	return d
}

func add(t *testing.T, d *Dispatcher, url string, events ...Event) WebhookEndpoint {
	t.Helper()
	e, err := d.Add(WebhookEndpoint{URL: url, Secret: testSecret, Events: events})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func receive(t *testing.T, requests <-chan request) request {
	t.Helper()
	select {
	case r := <-requests:
		return r
	case <-time.After(10 * time.Second):
		t.Fatal("no request arrived")
		return request{}
	}
}

func TestSignature(t *testing.T) {
	server, requests := receiver(t)
	d := newTestDispatcher(t, true)
	add(t, d, server.URL, EventUserCreated)
	d.Publish(EventUserExpired, nil) // not subscribed
	d.Publish(EventUserCreated, map[string]string{"username": "alice"})

	r := receive(t, requests)
	// Computed independently of Sign, like a receiver would.
	mac := hmac.New(sha256.New, []byte(testSecret))
	mac.Write([]byte(r.header.Get("X-Orbita-Timestamp") + "." + string(r.body)))
	if got, want := r.header.Get("X-Orbita-Signature"), "sha256="+hex.EncodeToString(mac.Sum(nil)); got != want {
		t.Errorf("signature: got %s, want %s", got, want)
	}
	if r.header.Get("X-Orbita-Event") != "user.created" || r.header.Get("X-Orbita-Timestamp") == "" {
		t.Errorf("unexpected headers: %v", r.header)
	}
	var body struct {
		ID, Event string
		Data      map[string]string
	}
	if err := json.Unmarshal(r.body, &body); err != nil || body.ID == "" || body.Event != "user.created" || body.Data["username"] != "alice" {
		t.Errorf("unexpected body (%v): %s", err, r.body)
	}
}

func TestRetryKeepsOrder(t *testing.T) {
	server, requests := receiver(t, http.StatusInternalServerError)
	d := newTestDispatcher(t, true)
	add(t, d, server.URL, EventUserCreated, EventUserExtended)
	d.Publish(EventUserCreated, nil)
	d.Publish(EventUserExtended, nil)
	first, second, third := receive(t, requests), receive(t, requests), receive(t, requests)
	if string(first.body) != string(second.body) {
		t.Errorf("the retry has another body: %s, %s", first.body, second.body)
	}
	if third.header.Get(HeaderEvent) != "user.extended" {
		t.Errorf("the next event was sent before the retry: %s", third.body)
	}
}

func TestGivesUp(t *testing.T) {
	for name, tt := range map[string]struct {
		statuses []int
		attempts int
	}{
		"after the last attempt": {[]int{500, 503, 429}, 3},
		"on a permanent error":   {[]int{http.StatusBadRequest}, 1},
		"on a redirect":          {[]int{http.StatusFound}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			server, requests := receiver(t, tt.statuses...)
			d := newTestDispatcher(t, true)
			add(t, d, server.URL, EventUserCreated, EventUserExpired)
			d.Publish(EventUserCreated, nil)
			d.Publish(EventUserExpired, nil) // marks the end of the first delivery
			attempts := 0
			for receive(t, requests).header.Get(HeaderEvent) == string(EventUserCreated) {
				attempts++
			}
			if attempts != tt.attempts {
				t.Errorf("got %d attempts, want %d", attempts, tt.attempts)
			}
		})
	}
}

func TestSSRFRejectsURLs(t *testing.T) {
	d := newTestDispatcher(t, false)
	for _, target := range []string{
		"https://169.254.169.254/latest/meta-data", "https://127.0.0.1/", "https://127.8.8.8:8443/", "https://[::1]/",
		"https://[::ffff:127.0.0.1]/", "https://[::ffff:169.254.169.254]/", "https://[64:ff9b::7f00:1]/", "https://[fe80::1]/",
		"https://[fd00::1]/", "https://10.0.0.1/", "https://172.16.0.1/", "https://192.168.1.1/", "https://100.64.0.1/",
		"https://0.0.0.0/", "https://localhost/", "https://LOCALHOST./", "https://a.localhost/",
		"http://hooks.example.com/", "ftp://hooks.example.com/", "https://user:pw@hooks.example.com/", "https://", "", "/path",
	} {
		if _, err := d.Add(WebhookEndpoint{URL: target, Events: []Event{EventUserCreated}}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: got %v", target, err)
		}
	}
	if n := len(d.Endpoints()); n != 0 {
		t.Errorf("%d rejected endpoints were stored", n)
	}
}

// TestSSRFBlocksResolvedAddress covers names that lead to an internal address, which a
// check of the URL cannot see.
func TestSSRFBlocksResolvedAddress(t *testing.T) {
	server, requests := receiver(t)
	d := newTestDispatcher(t, false)
	target := strings.Replace(server.URL, "127.0.0.1", "localhost", 1)
	retry, err := d.send(context.Background(), WebhookEndpoint{URL: target, Secret: testSecret}, delivery{event: EventUserCreated})
	if !errors.Is(err, errBlockedAddress) || retry {
		t.Errorf("got retry=%t, %v", retry, err)
	}
	if len(requests) != 0 {
		t.Error("the request reached the internal server")
	}
}

func TestIsPublic(t *testing.T) {
	for text, want := range map[string]bool{
		"8.8.8.8": true, "2606:4700:4700::1111": true, "::ffff:8.8.8.8": true,
		"169.254.169.254": false, "224.0.0.1": false, "2002:7f00:1::": false, "::": false, "255.255.255.255": false,
	} {
		if got := isPublic(netip.MustParseAddr(text)); got != want {
			t.Errorf("%s: got %t", text, got)
		}
	}
}

func TestEndpoints(t *testing.T) {
	d := newTestDispatcher(t, false)
	const target = "https://hooks.example.com/orbita"
	created, err := d.Add(WebhookEndpoint{URL: target, Events: []Event{EventRelayDown, EventRelayDown}})
	if err != nil || len(created.Secret) < 32 || created.ID == "" || len(created.Events) != 1 {
		t.Fatalf("got %+v, %v", created, err)
	}
	if list := d.Endpoints(); len(list) != 1 || list[0].Secret != "" || list[0].URL != target {
		t.Errorf("unexpected list: %+v", list)
	}
	for name, e := range map[string]WebhookEndpoint{
		"no events": {URL: target}, "unknown event": {URL: target, Events: []Event{"user.deleted"}},
		"short secret": {URL: target, Events: []Event{EventRelayDown}, Secret: "short"},
	} {
		if _, err := d.Add(e); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	for range MaxEndpoints - 1 {
		add(t, d, target, EventRelayDown)
	}
	if _, err := d.Add(WebhookEndpoint{URL: target, Events: []Event{EventRelayDown}}); !errors.Is(err, ErrTooMany) {
		t.Errorf("over the limit: got %v", err)
	}
	if err := d.Remove(created.ID); err != nil {
		t.Error(err)
	}
	if err := d.Remove(created.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("second removal: got %v", err)
	}
}

func TestNotifyForwardsRelayDown(t *testing.T) {
	server, requests := receiver(t)
	d := newTestDispatcher(t, true)
	add(t, d, server.URL, Events()...)
	for _, event := range []string{"ai_outage", "relay.down"} {
		if err := d.Notify(context.Background(), ports.Notification{Event: event, Message: "m"}); err != nil {
			t.Fatal(err)
		}
	}
	if r := receive(t, requests); r.header.Get(HeaderEvent) != "relay.down" {
		t.Errorf("unexpected event: %s", r.body)
	}
}

// TestCloseInterruptsRetry makes sure that a long pause does not hold up the shutdown.
func TestCloseInterruptsRetry(t *testing.T) {
	server, requests := receiver(t, 500)
	d := NewDispatcher(Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), AllowPrivateTargets: true, InitialDelay: time.Hour,
	})
	add(t, d, server.URL, EventUserCreated)
	d.Publish(EventUserCreated, nil)
	receive(t, requests)
	done := make(chan struct{})
	go func() { d.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not return")
	}
	if _, err := d.Add(WebhookEndpoint{URL: server.URL, Events: Events()}); err == nil {
		t.Error("a closed dispatcher accepts endpoints")
	}
}
