package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"math"
	"net/http"
	"net/netip"
	"slices"
	"sync"
	"time"
)

// CSRFHeader is the request header that must repeat the CSRF cookie.
const CSRFHeader = "X-CSRF-Token"

// Role is the access level of an admin.
type Role string

// Admin roles, from most to least privileged.
const (
	RoleOwner    Role = "owner"
	RoleOperator Role = "operator"
	// RoleNodeAdmin manages single nodes and the hosts on them. It is always limited to the nodes
	// of the account; see Session.Scoped.
	RoleNodeAdmin Role = "node_admin"
	RoleViewer    Role = "viewer"
)

// Permission is a capability that a route requires.
type Permission int

// Permissions checked by Guard.Require. The zero value is granted to nobody, so
// a forgotten permission locks a route instead of opening it.
const (
	PermRead              Permission = iota + 1 // view resources and manage the own session
	PermWrite                                   // change resources
	PermAudit                                   // read the audit log
	PermCluster                                 // change the masters and which of them leads
	PermImport                                  // import users together with their credentials
	PermSettings                                // change how the panel itself reaches the internet
	PermDeleteCertificate                       // delete a TLS certificate with its private key
	PermRestoreNode                             // hand the identity of a lost node to a new server
	PermResetTraffic                            // zero the traffic counters of all users
	PermUpdatePanel                             // replace the program of the panel by a new release
	PermAlerts                                  // change alert thresholds and who gets alerts
	PermAdmins                                  // manage the accounts of other admins
	PermDeleteUser                              // delete a user for good
)

// Can reports whether the role grants a permission. Unknown roles and
// permissions are denied.
//
// Operators manage everything that users see. Moving the leadership can interrupt the
// panel for all admins, and an import sets the credentials of any number of users, so
// both are reserved for owners. So are the outbound proxy, through which all credentials for
// external APIs travel, deleting a certificate, which can take down HTTPS endpoints, and
// the bundle for restoring a node, whose holder can take the place of an existing node, and
// updating the panel, which replaces the code that holds all keys. Alerts are reserved, too: a
// wrong threshold or route can keep an outage from the owner. Whoever manages accounts could make
// themselves an owner, and deleting a user cannot be undone.
//
// A node admin may write like an operator, but never reaches a route outside of their nodes; see
// Guard.Require.
func (r Role) Can(p Permission) bool {
	switch p {
	case PermCluster, PermImport, PermSettings, PermDeleteCertificate, PermRestoreNode, PermResetTraffic, PermUpdatePanel, PermAlerts,
		PermAdmins, PermDeleteUser:
		return r == RoleOwner
	case PermRead:
		return r == RoleOwner || r == RoleOperator || r == RoleNodeAdmin || r == RoleViewer
	case PermWrite:
		return r == RoleOwner || r == RoleOperator || r == RoleNodeAdmin
	case PermAudit:
		return r == RoleOwner || r == RoleOperator
	default:
		return false
	}
}

// Valid reports whether r is a known role.
func (r Role) Valid() bool { return r.Can(PermRead) }

// Session is the server-side state of a logged-in admin.
type Session struct {
	AdminID   string
	Username  string
	Role      Role
	CSRFToken string
	ExpiresAt time.Time
	// AllowedNodeIDs limits the admin to these nodes. The slice must not be modified.
	AllowedNodeIDs []string
}

// Scoped reports whether the admin is limited to AllowedNodeIDs. A node admin always is: an empty
// list then means no node at all and not all of them.
func (s Session) Scoped() bool { return s.Role == RoleNodeAdmin || len(s.AllowedNodeIDs) > 0 }

// AllowsNode reports whether the admin may see and manage the node.
func (s Session) AllowsNode(nodeID string) bool {
	return !s.Scoped() || slices.Contains(s.AllowedNodeIDs, nodeID)
}

// SessionStore keeps sessions in memory and is safe for concurrent use.
type SessionStore struct {
	now func() time.Time
	ttl time.Duration

	mu sync.Mutex // guards sessions
	// Keys are SHA-256 hashes of the tokens, so that a leaked copy of the store
	// (memory dump, later a database backup) contains no usable credentials.
	// Tokens have 256 random bits, which makes a slow or salted hash unnecessary.
	sessions map[[sha256.Size]byte]Session
}

// NewSessionStore returns an empty store whose sessions end ttl after login.
// The lifetime is absolute: activity does not extend it, which limits how long
// a stolen cookie works.
func NewSessionStore(ttl time.Duration) *SessionStore {
	return &SessionStore{now: time.Now, ttl: ttl, sessions: make(map[[sha256.Size]byte]Session)}
}

// Create starts a session and returns its secret token, which is not stored.
// Every login gets a new token, so a token planted before login (session
// fixation) is never upgraded. allowedNodeIDs limits the session, see Session.Scoped.
func (s *SessionStore) Create(adminID, username string, role Role, allowedNodeIDs ...string) (string, Session) {
	token := randomToken()
	now := s.now()
	session := Session{
		AdminID: adminID, Username: username, Role: role,
		CSRFToken: randomToken(), ExpiresAt: now.Add(s.ttl), AllowedNodeIDs: slices.Clone(allowedNodeIDs),
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Logins are rare, so removing expired sessions here bounds memory without a
	// background goroutine.
	for key, old := range s.sessions {
		if !now.Before(old.ExpiresAt) {
			delete(s.sessions, key)
		}
	}
	s.sessions[sha256.Sum256([]byte(token))] = session
	return token, session
}

// Get returns the unexpired session for a token.
func (s *SessionStore) Get(token string) (Session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.sessions[sha256.Sum256([]byte(token))]
	if !ok || !s.now().Before(session.ExpiresAt) {
		return Session{}, false
	}
	return session, true
}

// Delete ends a session. Unknown tokens are ignored.
func (s *SessionStore) Delete(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, sha256.Sum256([]byte(token)))
}

// DeleteAdmin ends all sessions of an admin except the one with the token exceptToken. Sessions
// carry the role, so this is how a change or removal of an account takes effect at once.
func (s *SessionStore) DeleteAdmin(adminID, exceptToken string) {
	except := sha256.Sum256([]byte(exceptToken))
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, session := range s.sessions {
		if session.AdminID == adminID && key != except {
			delete(s.sessions, key)
		}
	}
}

// AllowNode adds a node to all sessions of an admin who is limited to nodes, so that a node that
// they have just created is usable without a new login. Sessions without a limit stay as they are:
// adding a node would limit them to it.
func (s *SessionStore) AllowNode(adminID, nodeID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, session := range s.sessions {
		if session.AdminID == adminID && session.Scoped() && !session.AllowsNode(nodeID) {
			// A new slice, because requests in progress read the old one without the lock.
			session.AllowedNodeIDs = append(slices.Clone(session.AllowedNodeIDs), nodeID)
			s.sessions[key] = session
		}
	}
}

// randomToken returns 256 random bits in URL- and cookie-safe form.
func randomToken() string {
	var b [32]byte
	_, _ = rand.Read(b[:]) // never fails since Go 1.24
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// Cookies writes and reads the session and CSRF cookies.
type Cookies struct {
	// Insecure drops the Secure attribute for development over plain HTTP. The
	// session can then be stolen by anyone who sees the network traffic.
	Insecure bool
}

// name adds the "__Host-" prefix, with which browsers themselves enforce Secure,
// Path=/ and the absence of Domain. A sibling subdomain therefore cannot plant
// its own session or CSRF cookie. Browsers reject the prefix without Secure.
func (c Cookies) name(base string) string {
	if c.Insecure {
		return base
	}
	return "__Host-" + base
}

// SessionName returns the name of the HttpOnly session cookie.
func (c Cookies) SessionName() string { return c.name("orbita_session") }

// CSRFName returns the name of the CSRF cookie, which the web UI reads.
func (c Cookies) CSRFName() string { return c.name("orbita_csrf") }

// cookie builds a strictly Host-only cookie. Domain must stay empty: with
// Domain=.example.com the browser would also send the admin session to every
// subdomain, including the public subscription host and CDN-fronted relays,
// where it could be logged or stolen.
func (c Cookies) cookie(name, value string, httpOnly bool) *http.Cookie {
	return &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		Secure:   !c.Insecure,
		HttpOnly: httpOnly,
		// Lax keeps the cookie off cross-site POSTs, while links to the panel
		// still open logged in.
		SameSite: http.SameSiteLaxMode,
	}
}

// Set sends the cookies for a new session.
func (c Cookies) Set(w http.ResponseWriter, token string, session Session) {
	// HttpOnly keeps the session token out of reach of injected scripts. The CSRF
	// token must be readable, because the UI has to copy it into a header.
	for _, cookie := range []*http.Cookie{
		c.cookie(c.SessionName(), token, true),
		c.cookie(c.CSRFName(), session.CSRFToken, false),
	} {
		cookie.Expires = session.ExpiresAt
		http.SetCookie(w, cookie)
	}
}

// Clear tells the browser to delete both cookies.
func (c Cookies) Clear(w http.ResponseWriter) {
	for _, cookie := range []*http.Cookie{
		c.cookie(c.SessionName(), "", true),
		c.cookie(c.CSRFName(), "", false),
	} {
		cookie.MaxAge = -1
		http.SetCookie(w, cookie)
	}
}

// Token returns the session token of a request, or "" if there is none.
func (c Cookies) Token(r *http.Request) string {
	cookie, err := r.Cookie(c.SessionName())
	if err != nil {
		return ""
	}
	return cookie.Value
}

// validCSRF implements the double-submit check. Another site can make the
// browser send the cookie, but can neither read it nor set the header. The
// token must also belong to the session, so a planted cookie/header pair fails.
func (c Cookies) validCSRF(r *http.Request, session Session) bool {
	cookie, err := r.Cookie(c.CSRFName())
	if err != nil || session.CSRFToken == "" {
		return false
	}
	want := []byte(session.CSRFToken)
	cookieOK := subtle.ConstantTimeCompare([]byte(cookie.Value), want)
	headerOK := subtle.ConstantTimeCompare([]byte(r.Header.Get(CSRFHeader)), want)
	return cookieOK&headerOK == 1
}

type sessionKey struct{}

// SessionFromContext returns the session that Guard.Require attached.
func SessionFromContext(ctx context.Context) (Session, bool) {
	session, ok := ctx.Value(sessionKey{}).(Session)
	return session, ok
}

// Guard is the authentication and RBAC middleware. All fields are required.
type Guard struct {
	Sessions *SessionStore
	Cookies  Cookies
	// Deny writes the error response, so the API keeps a single error format.
	Deny func(w http.ResponseWriter, status int, message string)
}

// Require lets a request reach next only with a valid session (else 401), a
// valid CSRF token for unsafe methods (else 403), and a role that grants p
// (else 403). Admins who are limited to some nodes are refused, so that a new route is closed
// to them until somebody decides otherwise.
func (g Guard) Require(p Permission, next http.Handler) http.Handler {
	return g.require(p, false, next)
}

// RequireScoped is Require for routes that are also open to admins who are limited to some nodes.
// next must check Session.AllowsNode for everything that it shows or changes.
func (g Guard) RequireScoped(p Permission, next http.Handler) http.Handler {
	return g.require(p, true, next)
}

func (g Guard) require(p Permission, scoped bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session, ok := g.Sessions.Get(g.Cookies.Token(r))
		if !ok {
			g.Deny(w, http.StatusUnauthorized, "authentication required")
			return
		}
		// Decide by method instead of permission, so that a state-changing route
		// open to every role, such as logout, is protected as well.
		if !safeMethod(r.Method) && !g.Cookies.validCSRF(r, session) {
			g.Deny(w, http.StatusForbidden, "missing or invalid CSRF token")
			return
		}
		if !session.Role.Can(p) {
			g.Deny(w, http.StatusForbidden, "your role does not permit this action")
			return
		}
		if session.Scoped() && !scoped {
			g.Deny(w, http.StatusForbidden, "your account is limited to its own nodes")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), sessionKey{}, session)))
	})
}

func safeMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
}

const (
	maxRateLimitKeys = 10_000
	overflowKey      = "overflow"
)

type bucket struct {
	tokens  float64
	updated time.Time
}

// RateLimiter is a token bucket per client IP, safe for concurrent use. Each
// client may burst and then continue at the refill rate.
type RateLimiter struct {
	now    func() time.Time
	burst  float64
	refill time.Duration // time to regain one token

	mu      sync.Mutex // guards buckets
	buckets map[string]bucket
}

// NewRateLimiter allows burst attempts at once and one more every refill.
func NewRateLimiter(burst int, refill time.Duration) *RateLimiter {
	return &RateLimiter{now: time.Now, burst: float64(burst), refill: refill, buckets: make(map[string]bucket)}
}

// Allow takes one token for the client. Without a token it returns false and
// the time until the next one.
func (l *RateLimiter) Allow(ip string) (ok bool, retryAfter time.Duration) {
	key := rateLimitKey(ip)
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()

	b, known := l.buckets[key]
	if !known && len(l.buckets) >= maxRateLimitKeys {
		l.evictFull(now)
		if len(l.buckets) >= maxRateLimitKeys {
			// Under a flood of addresses, newcomers share one bucket. This bounds
			// memory without resetting the limit of anyone already tracked.
			key = overflowKey
			b, known = l.buckets[key]
		}
	}
	if known {
		b.tokens = l.tokensAt(b, now)
	} else {
		b.tokens = l.burst
	}
	b.updated = now
	if b.tokens >= 1 {
		b.tokens--
		ok = true
	} else {
		retryAfter = time.Duration(math.Ceil((1 - b.tokens) * float64(l.refill)))
	}
	l.buckets[key] = b
	return ok, retryAfter
}

func (l *RateLimiter) tokensAt(b bucket, now time.Time) float64 {
	return min(l.burst, b.tokens+float64(now.Sub(b.updated))/float64(l.refill))
}

// evictFull requires l.mu to be held. A full bucket equals an absent one, so
// dropping it never gives a client extra attempts.
func (l *RateLimiter) evictFull(now time.Time) {
	for key, b := range l.buckets {
		if l.tokensAt(b, now) >= l.burst {
			delete(l.buckets, key)
		}
	}
}

// rateLimitKey groups IPv6 clients by /64, because a single subscriber usually
// controls a whole /64 and could otherwise use a new address per attempt.
func rateLimitKey(ip string) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	addr = addr.Unmap().WithZone("")
	if addr.Is6() {
		return netip.PrefixFrom(addr, 64).Masked().String()
	}
	return addr.String()
}
