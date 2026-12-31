package webhooks

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/NeciMNK/orbita/internal/ports"
)

// Event names a kind of occurrence that endpoints can subscribe to.
type Event string

// Events.
const (
	EventUserCreated         Event = "user.created"
	EventUserExtended        Event = "user.extended"
	EventUserExpired         Event = "user.expired"
	EventUserTrafficExceeded Event = "user.traffic_exceeded"
	EventPaymentSucceeded    Event = "payment.succeeded"
	EventRelayDown           Event = "relay.down"
	// EventUserDowngraded means that an expired user was moved to the free plan.
	EventUserDowngraded Event = "user.downgraded"

	// The events below come from internal/alerts through Notify and use its names.
	EventNodeDown     Event = "node.down"
	EventNodeUp       Event = "node.up"
	EventNodeIsolated Event = "node.isolated"
	EventNodeCPUHigh  Event = "node.cpu_high"
	EventNodeRAMHigh  Event = "node.ram_high"
	EventSpeedDrop    Event = "speed_drop"
)

// notifications are the events that arrive through Notify.
var notifications = []Event{
	EventRelayDown, EventNodeDown, EventNodeUp, EventNodeIsolated, EventNodeCPUHigh, EventNodeRAMHigh, EventSpeedDrop,
}

// Events returns all events that can be subscribed to.
func Events() []Event {
	return append([]Event{EventUserCreated, EventUserExtended, EventUserExpired,
		EventUserTrafficExceeded, EventUserDowngraded, EventPaymentSucceeded}, notifications...)
}

// Request headers of a delivery.
const (
	HeaderSignature = "X-Orbita-Signature"
	HeaderTimestamp = "X-Orbita-Timestamp"
	HeaderEvent     = "X-Orbita-Event"
)

const (
	// MaxEndpoints bounds the goroutines and connections that admins can cause.
	MaxEndpoints = 20

	minSecretLength = 16
	maxSecretLength = 256
	maxURLLength    = 2048

	defaultMaxAttempts  = 5
	defaultInitialDelay = time.Second
	maxDelay            = time.Minute
	requestTimeout      = 10 * time.Second
	// queueSize is large enough for a bulk extension of thousands of users.
	queueSize = 10_000
)

// Errors returned by Dispatcher. Check them with errors.Is.
var (
	ErrInvalid  = errors.New("invalid webhook")
	ErrNotFound = errors.New("webhook not found")
	ErrTooMany  = fmt.Errorf("at most %d webhooks are allowed", MaxEndpoints)
)

// errBlockedAddress is returned for connections into internal networks.
var errBlockedAddress = errors.New("the address is not public")

// WebhookEndpoint is a receiver of events.
type WebhookEndpoint struct {
	ID     string
	URL    string
	Events []Event
	// Secret is the HMAC key. It is a credential: never log it, and return it to the
	// admin only once.
	Secret string
}

// payload is the JSON body of a delivery.
type payload struct {
	ID        string    `json:"id"` // equal for all attempts, so receivers can drop duplicates
	Event     Event     `json:"event"`
	CreatedAt time.Time `json:"created_at"`
	Data      any       `json:"data"`
}

// delivery is an encoded event in the queue of an endpoint.
type delivery struct {
	event Event
	id    string
	body  []byte // shared between endpoints, never modified
}

// Options configures a Dispatcher.
type Options struct {
	Logger *slog.Logger // defaults to slog.Default()
	// AllowPrivateTargets permits http:// URLs and internal addresses. It switches off
	// the SSRF protection and exists for tests only.
	AllowPrivateTargets bool
	MaxAttempts         int           // defaults to 5
	InitialDelay        time.Duration // pause after the first failure, defaults to 1s
}

// worker sends the events of one endpoint.
type worker struct {
	endpoint WebhookEndpoint
	queue    chan delivery
	stop     context.CancelFunc
}

// Dispatcher keeps the endpoints and delivers events to them. It is safe for concurrent
// use.
type Dispatcher struct {
	opts   Options
	client *http.Client
	ctx    context.Context // ends all workers
	cancel context.CancelFunc
	wg     sync.WaitGroup // counts workers; Add only while holding mu and before closed

	// mu guards the fields below. It is a leaf lock, never held during network access:
	// Publish is called while the store is locked.
	mu      sync.Mutex
	workers []*worker // in creation order
	closed  bool
}

var _ ports.Notifier = (*Dispatcher)(nil)

// NewDispatcher returns a dispatcher without endpoints. Close must be called to end it.
func NewDispatcher(opts Options) *Dispatcher {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.MaxAttempts <= 0 {
		opts.MaxAttempts = defaultMaxAttempts
	}
	if opts.InitialDelay <= 0 {
		opts.InitialDelay = defaultInitialDelay
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Dispatcher{opts: opts, client: newClient(opts.AllowPrivateTargets), ctx: ctx, cancel: cancel}
}

// newClient returns the HTTP client that enforces the SSRF rules.
func newClient(allowPrivate bool) *http.Client {
	dialer := &net.Dialer{Timeout: requestTimeout}
	if !allowPrivate {
		// Control sees the address after name resolution, right before connecting. A
		// check of the host name alone could be bypassed by a DNS answer that changes
		// between check and use (DNS rebinding).
		dialer.Control = func(_, address string, _ syscall.RawConn) error {
			addr, err := netip.ParseAddrPort(address)
			if err != nil || !isPublic(addr.Addr()) {
				return errBlockedAddress
			}
			return nil
		}
	}
	return &http.Client{
		Timeout: requestTimeout,
		// Proxy stays nil: with a proxy from the environment, the proxy would connect to
		// the target and Control would only see the proxy.
		Transport: &http.Transport{
			DialContext: dialer.DialContext, TLSHandshakeTimeout: requestTimeout,
			MaxIdleConnsPerHost: 1, IdleConnTimeout: 30 * time.Second,
		},
		// A redirect would carry the signed event to a URL that no admin approved.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// blockedPrefixes lists special-purpose ranges (IANA registries) that the predicates of
// netip do not cover. The IPv6 translation ranges can lead to internal IPv4 addresses.
var blockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("fec0::/10"),
}

// isPublic reports whether an address is reachable on the Internet. It refuses, among
// others, loopback, private and link-local addresses, the latter including the cloud
// metadata service 169.254.169.254.
func isPublic(addr netip.Addr) bool {
	addr = addr.Unmap().WithZone("") // ::ffff:127.0.0.1 is 127.0.0.1
	if !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return false
	}
	return !slices.ContainsFunc(blockedPrefixes, func(p netip.Prefix) bool { return p.Contains(addr) })
}

// checkURL validates a target. Names are not resolved here, because the answer may
// change; see newClient for the check that counts.
func checkURL(text string, allowPrivate bool) error {
	u, err := url.Parse(text)
	if err != nil || len(text) > maxURLLength || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return fmt.Errorf("%w: url must be an https:// URL without credentials", ErrInvalid)
	}
	if allowPrivate && u.Scheme == "http" {
		return nil
	}
	if u.Scheme != "https" {
		return fmt.Errorf("%w: url must be an https:// URL without credentials", ErrInvalid)
	}
	if allowPrivate {
		return nil
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	addr, err := netip.ParseAddr(host)
	if (err == nil && !isPublic(addr)) || host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return fmt.Errorf("%w: url must not point to a private, loopback or link-local address", ErrInvalid)
	}
	return nil
}

// Add validates an endpoint, assigns its ID and starts its delivery. If the secret is
// empty, one is generated. The result contains the secret.
func (d *Dispatcher) Add(e WebhookEndpoint) (WebhookEndpoint, error) {
	if err := checkURL(e.URL, d.opts.AllowPrivateTargets); err != nil {
		return WebhookEndpoint{}, err
	}
	if len(e.Events) == 0 {
		return WebhookEndpoint{}, fmt.Errorf("%w: events must not be empty", ErrInvalid)
	}
	events := slices.Clone(e.Events)
	slices.Sort(events)
	e.Events = slices.Compact(events)
	for _, event := range e.Events {
		if !slices.Contains(Events(), event) {
			return WebhookEndpoint{}, fmt.Errorf("%w: unknown event %q", ErrInvalid, event)
		}
	}
	if e.Secret == "" {
		e.Secret = randomText(32)
	}
	if len(e.Secret) < minSecretLength || len(e.Secret) > maxSecretLength {
		return WebhookEndpoint{}, fmt.Errorf("%w: secret must have %d-%d characters", ErrInvalid, minSecretLength, maxSecretLength)
	}
	e.ID = newID()
	if err := d.start(e); err != nil {
		return WebhookEndpoint{}, err
	}
	return e, nil
}

// start begins the delivery to a validated endpoint.
func (d *Dispatcher) start(e WebhookEndpoint) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return errors.New("the webhook dispatcher is closed")
	}
	if len(d.workers) >= MaxEndpoints {
		return ErrTooMany
	}
	ctx, stop := context.WithCancel(d.ctx)
	w := &worker{endpoint: e, queue: make(chan delivery, queueSize), stop: stop}
	d.workers = append(d.workers, w)
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		d.run(ctx, w)
	}()
	return nil
}

// Export returns all endpoints in creation order including their secrets. The result is
// meant for the state file only; use Endpoints for everything that an admin sees.
func (d *Dispatcher) Export() []WebhookEndpoint {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]WebhookEndpoint, 0, len(d.workers))
	for _, w := range d.workers {
		out = append(out, w.endpoint)
	}
	return out
}

// Restore adds exported endpoints under their old IDs. The addresses are checked again, so
// that an edited state file cannot get around the SSRF rules. Errors contain no URL, as it
// may include a token.
func (d *Dispatcher) Restore(endpoints []WebhookEndpoint) error {
	for _, e := range endpoints {
		if e.ID == "" || len(e.Events) == 0 || len(e.Secret) < minSecretLength {
			return fmt.Errorf("%w: endpoint %q is incomplete", ErrInvalid, e.ID)
		}
		if err := checkURL(e.URL, d.opts.AllowPrivateTargets); err != nil {
			return fmt.Errorf("endpoint %q: %w", e.ID, err)
		}
		if err := d.start(e); err != nil {
			return err
		}
	}
	return nil
}

// Remove deletes an endpoint and drops its queued events, including a running attempt.
func (d *Dispatcher) Remove(id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	i := slices.IndexFunc(d.workers, func(w *worker) bool { return w.endpoint.ID == id })
	if i < 0 {
		return ErrNotFound
	}
	d.workers[i].stop()
	d.workers = slices.Delete(d.workers, i, i+1)
	return nil
}

// Endpoints returns all endpoints in creation order, without their secrets.
func (d *Dispatcher) Endpoints() []WebhookEndpoint {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]WebhookEndpoint, 0, len(d.workers))
	for _, w := range d.workers {
		e := w.endpoint
		e.Secret = ""
		out = append(out, e)
	}
	return out
}

// Publish queues an event for all subscribed endpoints and never blocks. The data must
// not contain credentials. If the queue of an endpoint is full, the event is dropped for
// it and logged: waiting would stop the whole panel because of one dead receiver.
func (d *Dispatcher) Publish(event Event, data any) {
	p := payload{ID: newID(), Event: event, CreatedAt: time.Now().UTC(), Data: data}
	body, err := json.Marshal(p)
	if err != nil {
		d.opts.Logger.Error("encode webhook event", "event", event, "error", err)
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, w := range d.workers {
		if !slices.Contains(w.endpoint.Events, event) {
			continue
		}
		select {
		case w.queue <- delivery{event: event, id: p.ID, body: body}:
		default:
			d.opts.Logger.Error("webhook queue is full, event dropped", "webhook_id", w.endpoint.ID, "event", event)
		}
	}
}

// Notify implements ports.Notifier, through which the relay monitor and the node alerts
// report. Operator notifications that are no webhook event are ignored.
func (d *Dispatcher) Notify(_ context.Context, n ports.Notification) error {
	if event := Event(n.Event); slices.Contains(notifications, event) {
		d.Publish(event, map[string]any{"severity": n.Severity, "message": n.Message, "at": n.At.UTC()})
	}
	return nil
}

// Close stops all deliveries and waits for the workers. Queued events are lost.
func (d *Dispatcher) Close() {
	d.mu.Lock()
	d.closed = true
	d.mu.Unlock()
	d.cancel()
	d.wg.Wait()
	d.client.CloseIdleConnections()
}

// run delivers the queue of one endpoint until ctx ends.
func (d *Dispatcher) run(ctx context.Context, w *worker) {
	for {
		select {
		case item := <-w.queue:
			d.deliver(ctx, w.endpoint, item)
		case <-ctx.Done():
			return
		}
	}
}

// deliver sends one event and retries temporary failures with growing pauses, which give
// an overloaded receiver time to recover.
func (d *Dispatcher) deliver(ctx context.Context, e WebhookEndpoint, item delivery) {
	delay := d.opts.InitialDelay
	for attempt := 1; ; attempt++ {
		retry, err := d.send(ctx, e, item)
		if err == nil || ctx.Err() != nil {
			return
		}
		// The URL is not logged, as it may contain a token.
		log := d.opts.Logger.With("webhook_id", e.ID, "event", item.event, "event_id", item.id, "attempt", attempt, "error", err)
		if !retry || attempt >= d.opts.MaxAttempts {
			log.Error("webhook delivery failed, giving up")
			return
		}
		log.Warn("webhook delivery failed, will retry")
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return
		}
		delay = min(2*delay, maxDelay)
	}
}

// send makes one attempt and reports whether another one makes sense after an error.
func (d *Dispatcher) send(ctx context.Context, e WebhookEndpoint, item delivery) (retry bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.URL, bytes.NewReader(item.body))
	if err != nil {
		return false, errors.New("build request")
	}
	// A new timestamp per attempt, or receivers would refuse late retries as replays.
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Orbita-Webhook/1")
	req.Header.Set(HeaderEvent, string(item.event))
	req.Header.Set(HeaderTimestamp, timestamp)
	req.Header.Set(HeaderSignature, Sign(e.Secret, timestamp, item.body))
	resp, err := d.client.Do(req)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err // drops the URL
		}
		return !errors.Is(err, errBlockedAddress), err
	}
	defer func() { _ = resp.Body.Close() }()
	// Reading the rest lets the connection be reused; the limit stops endless bodies.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return false, nil
	}
	retry = resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusRequestTimeout
	return retry, fmt.Errorf("HTTP status %d", resp.StatusCode)
}

// Sign returns the value of the signature header: "sha256=" and the hexadecimal
// HMAC-SHA256 of timestamp, a dot and the body. The timestamp is included so that an
// old request cannot be replayed with a new one.
func Sign(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp + "."))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// randomText returns n random bytes in URL-safe form.
func randomText(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // never fails since Go 1.24
	return base64.RawURLEncoding.EncodeToString(b)
}

// newID returns a random (version 4) UUID.
func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails since Go 1.24
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
