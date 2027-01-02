package subserver

// This file serves subscriptions on an edge node, which has no data of its own.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NeciMNK/orbita/internal/auth"
)

const (
	// HeaderEdgeCache is "hit" on responses that come from the cache of an edge node.
	HeaderEdgeCache = "X-Orbita-Edge-Cache"

	// edgeTimeout is the time for one master. Clients give up after 10 to 30 seconds, and
	// several masters may have to be tried within that.
	edgeTimeout = 4 * time.Second
	// edgeRetryAfter is how long all masters count as unreachable after none has answered.
	// Without it, each request during an outage would wait for the timeouts again.
	edgeRetryAfter  = 10 * time.Second
	maxEdgeResponse = 8 << 20
)

// edgeStored are the response headers kept in the cache. The per-app headers are missing,
// because their values differ between apps; without them, apps keep their setting.
var edgeStored = []string{
	"Content-Type", "Profile-Title", "Announce", "Subscription-Userinfo", "Profile-Update-Interval",
	"Support-Url", "Profile-Web-Page-Url", "Vary",
}

// edgeForwarded are further headers that only a live response carries.
var edgeForwarded = []string{
	"Content-Security-Policy", "Retry-After", headerPerAppEnable, headerPerAppMode, headerPerAppList, headerPerAppStatus,
}

// EdgeOptions configures the handler of an edge node.
type EdgeOptions struct {
	// Masters are the base URLs of the subscription servers in order of preference, such as
	// "https://sub-origin.example.com". They must not resolve through the subscription domain
	// itself, or a failover would make the edge node ask itself.
	Masters []string
	Cache   *EdgeCache   // nil selects one with the defaults
	Client  *http.Client // supplies the transport; nil means the default one
	Logger  *slog.Logger // defaults to slog.Default()
	// BasePath is that of the masters; see Options.BasePath.
	BasePath func() string
	// TrustedProxies are the peers whose X-Forwarded-For header is believed.
	TrustedProxies []netip.Prefix
}

type edgeHandler struct {
	EdgeOptions
	client *http.Client
	ips    *auth.RateLimiter
	now    func() time.Time

	mu        sync.Mutex // guards downUntil
	downUntil time.Time
}

// NewEdgeHandler returns a handler for GET <base path>/{token} that passes requests to the first
// master that answers and falls back to the last valid response while none does.
func NewEdgeHandler(opts EdgeOptions) (http.Handler, error) {
	h, err := newEdgeHandler(opts)
	if err != nil {
		return nil, err
	}
	return h.routes(), nil
}

func newEdgeHandler(opts EdgeOptions) (*edgeHandler, error) {
	if len(opts.Masters) == 0 {
		return nil, errors.New("subserver: an edge node needs at least one master")
	}
	for _, master := range opts.Masters {
		u, err := url.Parse(master)
		if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.HasSuffix(master, "/") {
			return nil, errors.New("subserver: a master must be a base URL such as https://sub-origin.example.com")
		}
		// The path contains the token, so plain HTTP is for the same machine only.
		ip := net.ParseIP(u.Hostname())
		if u.Scheme != "https" && !(u.Scheme == "http" && ip != nil && ip.IsLoopback()) {
			return nil, errors.New("subserver: the URL of a master must use https")
		}
	}
	if opts.Cache == nil {
		opts.Cache = NewEdgeCache(0, 0, 0)
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	opts.BasePath = basePathOr(opts.BasePath)
	var client http.Client
	if opts.Client != nil {
		client = *opts.Client
	}
	client.Timeout = edgeTimeout
	// A redirect could carry the token to another host.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &edgeHandler{
		EdgeOptions: opts, client: &client, now: time.Now, ips: auth.NewRateLimiter(defaultIPBurst, defaultIPRefill),
	}, nil
}

func (h *edgeHandler) routes() http.Handler {
	return subscriptionRoutes(h.BasePath, h.serve)
}

func (h *edgeHandler) serve(w http.ResponseWriter, r *http.Request) {
	clientIP := auth.ClientIP(r, h.TrustedProxies)
	if ok, retryAfter := h.ips.Allow(clientIP); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(retryAfter.Seconds())+1))
		http.Error(w, "too many requests", http.StatusTooManyRequests)
		return
	}
	token, override := r.PathValue("token"), r.URL.Query().Get("format")
	if !tokenPattern.MatchString(token) {
		http.NotFound(w, r)
		return
	}
	if _, valid := parseFormat(override); override != "" && !valid && !strings.EqualFold(override, formatHTML) {
		http.Error(w, formatError, http.StatusBadRequest)
		return
	}
	// The page is not cached: its security policy is only valid for a single response.
	page := wantsPage(r)
	format := DetectFormat(r.UserAgent(), override)
	query := string(format)
	if page {
		query = formatHTML
	}
	if override == "" {
		query += "&" + autoParam + "=1" // only the master knows which formats are switched on
	}

	if resp, body, ok := h.fetch(r, token, query, clientIP); ok {
		switch resp.StatusCode {
		case http.StatusOK:
			if !page && len(body) > 0 {
				h.Cache.Put(token, format, EdgeResponse{Header: pick(resp.Header, edgeStored), Body: body})
			}
		case http.StatusNotFound, http.StatusForbidden:
			// The master knows better: the user was deleted, disabled or has expired.
			h.Cache.Forget(token)
		}
		h.write(w, resp.StatusCode, pick(resp.Header, append(edgeStored[:len(edgeStored):len(edgeStored)], edgeForwarded...)), body)
		return
	}
	cached, ok := h.Cache.Get(token, format)
	if page || !ok || h.expired(cached.Header) {
		http.Error(w, "the subscription server is not reachable, try again later", http.StatusBadGateway)
		return
	}
	header := cached.Header.Clone()
	header.Set(HeaderEdgeCache, "hit")
	h.write(w, http.StatusOK, header, cached.Body)
}

// fetch asks the masters in order. It reports false if none gave a usable answer. Server
// errors count as unreachable, since a proxy in front of a dead master answers that way.
func (h *edgeHandler) fetch(r *http.Request, token, format, clientIP string) (*http.Response, []byte, bool) {
	h.mu.Lock()
	down := h.now().Before(h.downUntil)
	h.mu.Unlock()
	if down {
		return nil, nil, false
	}
	for i, master := range h.Masters {
		resp, body, err := h.ask(r.Context(), master+h.BasePath()+"/"+token+"?format="+format, r.UserAgent(), clientIP)
		if err == nil {
			return resp, body, true
		}
		if r.Context().Err() != nil {
			return nil, nil, false // the client left, which says nothing about the masters
		}
		h.Logger.Warn("master did not serve a subscription", "master", i, "error", err)
	}
	h.mu.Lock()
	h.downUntil = h.now().Add(edgeRetryAfter)
	h.mu.Unlock()
	return nil, nil, false
}

// ask sends one request. Errors never contain the URL, which includes the token.
func (h *edgeHandler) ask(ctx context.Context, target, userAgent, clientIP string) (*http.Response, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, nil, errors.New("build request")
	}
	req.Header.Set("User-Agent", userAgent)
	// The rate limit of the master is per address. It must trust this node as a proxy.
	req.Header.Set("X-Forwarded-For", clientIP)
	resp, err := h.client.Do(req)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return nil, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxEdgeResponse+1))
	switch {
	case err != nil:
		return nil, nil, err
	case len(body) > maxEdgeResponse:
		return nil, nil, errors.New("the response is too large")
	case resp.StatusCode >= 500 || resp.StatusCode >= 300 && resp.StatusCode < 400:
		return nil, nil, fmt.Errorf("HTTP status %d", resp.StatusCode)
	}
	return resp, body, nil
}

// expired reports whether the term of the user has ended since the response was stored. The
// edge node knows it from the header that shows the expiry to clients.
func (h *edgeHandler) expired(header http.Header) bool {
	for _, field := range strings.Split(header.Get("Subscription-Userinfo"), ";") {
		if text, ok := strings.CutPrefix(strings.TrimSpace(field), "expire="); ok {
			at, err := strconv.ParseInt(text, 10, 64)
			return err == nil && h.now().Unix() >= at
		}
	}
	return false
}

func (h *edgeHandler) write(w http.ResponseWriter, status int, header http.Header, body []byte) {
	for name, values := range header {
		w.Header()[name] = values
	}
	w.WriteHeader(status)
	if _, err := w.Write(body); err != nil {
		h.Logger.Debug("write response", "error", err)
	}
}

// pick returns the named headers. A list of allowed names keeps out whatever a proxy in
// between adds, such as cookies.
func pick(header http.Header, names []string) http.Header {
	out := make(http.Header, len(names))
	for _, name := range names {
		if values := header.Values(name); len(values) > 0 {
			out[http.CanonicalHeaderKey(name)] = values
		}
	}
	return out
}
