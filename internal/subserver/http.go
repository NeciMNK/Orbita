package subserver

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NeciMNK/orbita/internal/auth"
	"github.com/NeciMNK/orbita/internal/protocol"
	"github.com/NeciMNK/orbita/internal/routingpreset"
)

const (
	// Per IP: generous, because carriers put many users behind one address. It still
	// makes guessing 256-bit tokens hopeless and floods cheap.
	defaultIPBurst  = 60
	defaultIPRefill = time.Second
	// Per token: clients update hourly, so this only stops runaway clients and links
	// that were published.
	defaultTokenBurst  = 20
	defaultTokenRefill = 5 * time.Second

	// cacheTTL limits how long the host order ignores a change of node load, which
	// does not raise the data version.
	cacheTTL = 5 * time.Minute
	// maxCacheBytes bounds the memory used by cached subscriptions.
	maxCacheBytes = 64 << 20
)

// StatusActive is the Account.Status of users who may connect.
const StatusActive = "active"

// Account is the subscription state of one user.
type Account struct {
	ID        string // database ID; used as cache key only
	VLESSUUID string
	// Status is StatusActive or the reason why the user may not connect.
	Status            string
	ExpireAt          *time.Time // nil means never
	TrafficLimitBytes int64      // 0 means unlimited
	TrafficUsedBytes  int64
}

// Active reports whether the user may connect.
func (a Account) Active() bool { return a.Status == StatusActive }

// Settings are the global subscription settings.
type Settings struct {
	ProfileTitle        string
	AnnounceText        string
	SupportURL          string
	WebPageURL          string // empty means the page served by this package
	UpdateIntervalHours int    // below 1 means hourly
	// PerAppMode and PerAppPackages choose which Android apps use the tunnel; see perapp.go.
	PerAppMode     PerAppMode
	PerAppPackages []string
	ShuffleEnabled bool
	// DisableURI, DisableJSON (Xray and Sing-box), DisableClash and DisableHTML switch formats off.
	// The names are negative, so that the zero value serves everything.
	DisableURI, DisableJSON, DisableClash, DisableHTML bool
	// DataVersion must increase with every change of hosts, presets, squads or
	// settings. It is part of the cache key.
	DataVersion int64
}

// offers reports whether a format is switched on.
func (s Settings) offers(format protocol.SubFormat) bool {
	switch format {
	case protocol.SubFormatURI:
		return !s.DisableURI
	case protocol.SubFormatXray, protocol.SubFormatSingBox:
		return !s.DisableJSON
	case protocol.SubFormatClash:
		return !s.DisableClash
	}
	return false
}

// detected returns the format for a client that did not ask for one: the preferred format, or
// else the first that is switched on, in the order of how many clients can import it.
func (s Settings) detected(preferred protocol.SubFormat) (protocol.SubFormat, bool) {
	for _, format := range []protocol.SubFormat{
		preferred, protocol.SubFormatURI, protocol.SubFormatXray, protocol.SubFormatClash,
	} {
		if s.offers(format) {
			return format, true
		}
	}
	return "", false
}

// Catalog is what a user can connect to.
type Catalog struct {
	// Hosts are the enabled hosts that the user may use, in a stable order. The source applies the
	// access policies and bound hosts; a repeated ID is dropped here.
	Hosts []Host
	// ExternalLinks are proxy URIs of other servers that belong to the user. Only the URI format
	// contains them, as the panel does not translate foreign links.
	ExternalLinks []string
	Preset        routingpreset.Preset
	Pins          ExitPins
}

// ExitPins are the exit nodes to which a user is pinned. The nodes enforce them on their own;
// subscriptions only choose the shortest way. The IDs never appear in the output.
type ExitPins struct {
	NodeID    string   // for all traffic; empty means none
	AINodeID  string   // for AIDomains only; empty means none
	AIDomains []string // each includes its subdomains
}

// Source provides the state behind the subscriptions. Implementations must be safe
// for concurrent use.
//
// The handler calls Subscription before Catalog. A change in between can therefore
// only store new content under an old version, which is never read again, but not old
// content under the new version.
type Source interface {
	// Subscription returns the user who owns the token, and the settings.
	Subscription(token string) (Account, Settings, bool)
	// Catalog returns the hosts and routing preset of a user.
	Catalog(userID string) Catalog
}

// DefaultBasePath is the prefix of subscription links unless an owner changes it.
const DefaultBasePath = "/sub"

// Options configures the subscription handler.
type Options struct {
	Source   Source             // required
	Registry *protocol.Registry // required
	Logger   *slog.Logger       // defaults to slog.Default()
	// TrustedProxies are the peers whose X-Forwarded-For header is believed.
	TrustedProxies []netip.Prefix
	// BasePath returns the current prefix of the links, such as "/sub". It is called for each
	// request, so that a change applies at once. If nil, it is DefaultBasePath.
	BasePath func() string
	// PublicURL is the external base URL, such as "https://sub.example.com". If
	// empty, the Host header of the request is used.
	PublicURL string
}

type handler struct {
	Options
	now    func() time.Time
	rnd    func() float64
	ips    *auth.RateLimiter
	tokens *auth.RateLimiter
	cache  *bodyCache
}

// NewHandler returns the handler for the isolated subscription listener. It serves
// GET <base path>/{token} and nothing else: there is no index page and no admin API, so
// exposing the listener through a CDN exposes no other part of the panel.
func NewHandler(opts Options) http.Handler {
	return newHandler(opts).routes()
}

func newHandler(opts Options) *handler {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	opts.BasePath = basePathOr(opts.BasePath)
	return &handler{
		Options: opts, now: time.Now, rnd: rand.Float64,
		ips:    auth.NewRateLimiter(defaultIPBurst, defaultIPRefill),
		tokens: auth.NewRateLimiter(defaultTokenBurst, defaultTokenRefill),
		cache:  newBodyCache(maxCacheBytes),
	}
}

func (h *handler) routes() http.Handler {
	return subscriptionRoutes(h.BasePath, h.serveSubscription)
}

// basePathOr returns base, or a function for the default if it is nil.
func basePathOr(base func() string) func() string {
	if base == nil {
		return func() string { return DefaultBasePath }
	}
	return base
}

// subscriptionRoutes serves GET <base path>/{token}. The mux accepts any first segment, as its
// patterns cannot change later. All wrong ones thus get the same answer, whatever the method, and
// reveal nothing about the right one.
func subscriptionRoutes(base func() string, serve http.HandlerFunc) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{base}/{token}", func(w http.ResponseWriter, r *http.Request) {
		if "/"+r.PathValue("base") != base() {
			http.NotFound(w, r)
			return
		}
		serve(w, r)
	})
	return privateHeaders(mux)
}

// privateHeaders protects every answer of a subscription listener.
func privateHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Set on every answer, including 404: the URL contains a credential, which must
		// not end up in caches, search engines or Referer headers.
		header := w.Header()
		header.Set("Cache-Control", "private, no-store")
		header.Set("X-Robots-Tag", "noindex, nofollow")
		header.Set("Referrer-Policy", "no-referrer")
		header.Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}

var (
	// tokenPattern only filters out what can never be a token, before the lookup. Its minimum
	// of 16 characters equals that of the importer, which keeps the links of migrated users.
	// The rate limit per IP address protects these shorter tokens against guessing.
	tokenPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)
	hostPattern  = regexp.MustCompile(`^([A-Za-z0-9.-]+|\[[0-9A-Fa-f:.]+\])(:[0-9]{1,5})?$`)
)

func (h *handler) serveSubscription(w http.ResponseWriter, r *http.Request) {
	if !h.allow(w, h.ips, auth.ClientIP(r, h.TrustedProxies)) {
		return
	}
	token := r.PathValue("token")
	if !tokenPattern.MatchString(token) {
		http.NotFound(w, r)
		return
	}
	account, settings, ok := h.Source.Subscription(token)
	if !ok {
		// Same answer as for any other path, so a guesser learns nothing.
		http.NotFound(w, r)
		return
	}
	// Only existing tokens reach this limiter, so guesses cannot fill its table. The
	// hash keeps the credentials themselves out of it.
	digest := sha256.Sum256([]byte(token))
	if !h.allow(w, h.tokens, hex.EncodeToString(digest[:])) {
		return
	}
	override := r.URL.Query().Get("format")
	asked, valid := parseFormat(override)
	if override != "" && !valid && !strings.EqualFold(override, formatHTML) {
		http.Error(w, formatError, http.StatusBadRequest)
		return
	}
	page := wantsPage(r)
	// An edge node names the format that it has detected, which is a guess and no request of the
	// client; see autoParam.
	auto := override == "" || r.URL.Query().Get(autoParam) == "1"
	if !auto && (page && settings.DisableHTML || valid && !settings.offers(asked)) {
		http.NotFound(w, r)
		return
	}
	if page && settings.DisableHTML {
		page, override = false, "" // a browser gets the format of its User-Agent instead
	}
	subURL, ok := h.subscriptionURL(r, token)
	if !ok {
		http.Error(w, "invalid Host header", http.StatusBadRequest)
		return
	}

	setProfileHeaders(w.Header(), account, settings, subURL)
	setPerAppHeaders(w.Header(), settings, r.UserAgent())
	if page {
		h.servePage(w, account, settings, subURL)
		return
	}
	if !account.Active() {
		// The headers above still tell the client about expiry and traffic. The status
		// is checked on every request, never cached.
		http.Error(w, "subscription is "+account.Status, http.StatusForbidden)
		return
	}
	format, ok := settings.detected(DetectFormat(r.UserAgent(), override))
	if !ok {
		http.NotFound(w, r)
		return
	}
	body, err := h.body(account, settings, format)
	switch {
	case errors.Is(err, errNoHosts):
		// An empty config would replace the servers the client already has. An error
		// makes it keep them.
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	case err != nil:
		h.Logger.Error("render subscription", "user_id", account.ID, "format", format, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", contentTypes[format])
	h.write(w, body)
}

const (
	// formatHTML is the ?format= value of the page for browsers.
	formatHTML = "html"
	// autoParam=1 tells that ?format= was detected by an edge node. If that format is switched off,
	// the master then chooses another one instead of answering 404.
	autoParam   = "auto"
	formatError = "format must be xray, singbox, clash, uri or html"
)

var contentTypes = map[protocol.SubFormat]string{
	protocol.SubFormatXray:    "application/json; charset=utf-8",
	protocol.SubFormatSingBox: "application/json; charset=utf-8",
	protocol.SubFormatClash:   "text/yaml; charset=utf-8",
	protocol.SubFormatURI:     "text/plain; charset=utf-8",
}

// allow takes a token from the limiter or answers 429.
func (h *handler) allow(w http.ResponseWriter, limiter *auth.RateLimiter, key string) bool {
	ok, retryAfter := limiter.Allow(key)
	if !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(retryAfter.Seconds()))))
		http.Error(w, "too many requests", http.StatusTooManyRequests)
	}
	return ok
}

// subscriptionURL returns the external URL of the subscription. The Host header is
// client input that ends up in links, hence the check.
func (h *handler) subscriptionURL(r *http.Request, token string) (string, bool) {
	if h.PublicURL != "" {
		return h.PublicURL + h.BasePath() + "/" + token, true
	}
	if !hostPattern.MatchString(r.Host) {
		return "", false
	}
	// Always HTTPS: the listener sits behind a TLS proxy.
	return "https://" + r.Host + h.BasePath() + "/" + token, true
}

// setProfileHeaders sets the headers that clients show next to the profile. Free text
// is base64-encoded, which allows non-ASCII characters and rules out injected header
// lines.
func setProfileHeaders(header http.Header, account Account, settings Settings, subURL string) {
	encode := func(s string) string { return "base64:" + base64.StdEncoding.EncodeToString([]byte(s)) }
	header.Set("Profile-Title", encode(settings.ProfileTitle))
	if settings.AnnounceText != "" {
		header.Set("Announce", encode(settings.AnnounceText))
	}
	// Only the sum of both directions is known, so report it as download.
	info := fmt.Sprintf("upload=0; download=%d; total=%d", account.TrafficUsedBytes, account.TrafficLimitBytes)
	if account.ExpireAt != nil {
		info += fmt.Sprintf("; expire=%d", account.ExpireAt.Unix())
	}
	header.Set("Subscription-Userinfo", info)
	header.Set("Profile-Update-Interval", strconv.Itoa(max(settings.UpdateIntervalHours, 1)))
	if settings.SupportURL != "" {
		header.Set("Support-Url", settings.SupportURL)
	}
	if settings.WebPageURL != "" {
		subURL = settings.WebPageURL
	}
	header.Set("Profile-Web-Page-Url", subURL)
	header.Set("Vary", "User-Agent")
	header.Add("Vary", "Accept") // decides between the page and a config
}

// body returns the rendered subscription, from the cache if possible.
func (h *handler) body(account Account, settings Settings, format protocol.SubFormat) ([]byte, error) {
	key := cacheKey{account.ID, settings.DataVersion}
	now := h.now()
	if body, ok := h.cache.get(key, format, now); ok {
		return body, nil
	}
	p := buildPlan(h.Registry, h.Source.Catalog(account.ID), account.VLESSUUID, settings.ShuffleEnabled, h.rnd, h.Logger)
	render := map[protocol.SubFormat]func(plan) ([]byte, error){
		protocol.SubFormatXray: renderXray, protocol.SubFormatSingBox: renderSingbox,
		protocol.SubFormatClash: renderClash, protocol.SubFormatURI: renderURI,
	}[format]
	body, err := render(p)
	if err != nil {
		return nil, err
	}
	h.cache.put(key, format, body, now)
	return body, nil
}

func (h *handler) write(w http.ResponseWriter, body []byte) {
	if _, err := w.Write(body); err != nil {
		h.Logger.Debug("write response", "error", err)
	}
}

// cacheKey identifies the content of a subscription. Any change of shared data raises
// the version, so entries never need to be invalidated one by one.
type cacheKey struct {
	userID      string
	dataVersion int64
}

type cacheEntry struct {
	expires time.Time
	bodies  map[protocol.SubFormat][]byte
}

// bodyCache holds rendered subscriptions in memory. It is safe for concurrent use.
// Cached bodies must not be modified.
type bodyCache struct {
	limit int

	mu      sync.Mutex // guards the fields below
	version int64      // newest version seen
	size    int        // sum of all body lengths
	entries map[cacheKey]cacheEntry
}

func newBodyCache(limit int) *bodyCache {
	return &bodyCache{limit: limit, entries: make(map[cacheKey]cacheEntry)}
}

func (c *bodyCache) get(key cacheKey, format protocol.SubFormat, now time.Time) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok || !now.Before(entry.expires) {
		return nil, false
	}
	body, ok := entry.bodies[format]
	return body, ok
}

// put stores a body. A newer data version makes all entries unreachable, so they are
// dropped together. The same happens when the size limit is reached: everything can be
// rendered again, which makes precise eviction not worth its bookkeeping.
func (c *bodyCache) put(key cacheKey, format protocol.SubFormat, body []byte, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if key.dataVersion < c.version || len(body) > c.limit {
		return
	}
	if key.dataVersion > c.version || c.size+len(body) > c.limit {
		c.entries, c.size, c.version = make(map[cacheKey]cacheEntry), 0, key.dataVersion
	}
	entry, ok := c.entries[key]
	if !ok || !now.Before(entry.expires) {
		for _, old := range entry.bodies {
			c.size -= len(old)
		}
		entry = cacheEntry{expires: now.Add(cacheTTL), bodies: make(map[protocol.SubFormat][]byte)}
	}
	c.size += len(body) - len(entry.bodies[format])
	entry.bodies[format] = body
	c.entries[key] = entry
}
