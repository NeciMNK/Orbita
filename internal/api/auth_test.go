package api

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/NeciMNK/orbita/internal/auth"
	"github.com/NeciMNK/orbita/internal/protocol"
)

const (
	testPassword = "correct horse battery"
	testSecret   = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ" // RFC 6238 test key
)

// authAPI is the API with authentication enabled and one admin per role, named
// like the role. The admin "totp" is an owner with a second factor.
type authAPI struct {
	t       *testing.T
	handler http.Handler
	store   *MemoryStore
}

func newAuthAPI(t *testing.T) *authAPI {
	t.Helper()
	store := NewMemoryStore()
	for name, role := range map[string]auth.Role{
		"owner": auth.RoleOwner, "operator": auth.RoleOperator, "viewer": auth.RoleViewer, "totp": auth.RoleOwner,
	} {
		secret := ""
		if name == "totp" {
			secret = testSecret
		}
		if _, err := store.AddAdmin(name, testPassword, role, secret); err != nil {
			t.Fatal(err)
		}
	}
	return &authAPI{t: t, store: store, handler: NewHandler(Options{
		Registry: protocol.NewRegistry(), Store: store,
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")},
	})}
}

// client is a browser with cookies.
type client struct {
	*authAPI
	ip      string
	cookies []*http.Cookie
}

func (c *client) do(method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
	req.RemoteAddr = c.ip + ":1234"
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, cookie := range c.cookies {
		req.AddCookie(cookie)
		if cookie.Name == (auth.Cookies{}).CSRFName() {
			req.Header.Set(auth.CSRFHeader, cookie.Value)
		}
	}
	rec := httptest.NewRecorder()
	c.handler.ServeHTTP(rec, req)
	return rec
}

func (c *client) want(method, path, body string, status int) *httptest.ResponseRecorder {
	c.t.Helper()
	rec := c.do(method, path, body)
	if rec.Code != status {
		c.t.Errorf("%s %s: got status %d, want %d: %s", method, path, rec.Code, status, rec.Body)
	}
	return rec
}

func credentials(username, password, code string) string {
	return fmt.Sprintf(`{"username":%q,"password":%q,"totp_code":%q}`, username, password, code)
}

// login returns a logged-in client with its own IP address.
func (a *authAPI) login(username string) *client {
	a.t.Helper()
	c := &client{authAPI: a, ip: "192.0.2.1"}
	c.cookies = c.want("POST", "/auth/login", credentials(username, testPassword, ""), http.StatusOK).Result().Cookies()
	return c
}

func TestLoginSession(t *testing.T) {
	a := newAuthAPI(t)
	c := a.login("operator")
	if len(c.cookies) != 2 {
		t.Fatalf("got %d cookies, want 2", len(c.cookies))
	}
	for _, cookie := range c.cookies {
		if cookie.Domain != "" || !cookie.Secure || !strings.HasPrefix(cookie.Name, "__Host-") {
			t.Errorf("cookie is not strictly Host-only: %s", cookie.Raw)
		}
	}

	var me sessionInfo
	if err := json.Unmarshal(c.want("GET", "/auth/me", "", http.StatusOK).Body.Bytes(), &me); err != nil {
		t.Fatal(err)
	}
	if me.Username != "operator" || me.Role != auth.RoleOperator || me.ID == "" || me.ExpiresAt.IsZero() {
		t.Errorf("unexpected session: %+v", me)
	}

	for _, cookie := range c.want("POST", "/auth/logout", "", http.StatusOK).Result().Cookies() {
		if cookie.MaxAge >= 0 {
			t.Errorf("logout does not clear %s", cookie.Name)
		}
	}
	// The client still sends the old cookies, like an attacker with a copy.
	c.want("GET", "/auth/me", "", http.StatusUnauthorized)
}

func TestLoginReplacesOldSession(t *testing.T) {
	c := newAuthAPI(t).login("owner")
	old := *c
	c.cookies = c.want("POST", "/auth/login", credentials("owner", testPassword, ""), http.StatusOK).Result().Cookies()
	c.want("GET", "/auth/me", "", http.StatusOK)
	old.want("GET", "/auth/me", "", http.StatusUnauthorized)
}

func TestLoginFailures(t *testing.T) {
	a := newAuthAPI(t)
	c := &client{authAPI: a, ip: "192.0.2.1"}
	wrong := c.want("POST", "/auth/login", credentials("owner", "wrong password", ""), http.StatusUnauthorized)
	unknown := c.want("POST", "/auth/login", credentials("hunter2-typo", testPassword, ""), http.StatusUnauthorized)
	noCode := c.want("POST", "/auth/login", credentials("totp", testPassword, ""), http.StatusUnauthorized)
	if wrong.Body.String() != unknown.Body.String() {
		t.Error("the response reveals whether a username exists")
	}
	if !strings.Contains(noCode.Body.String(), `"totp_required":true`) {
		t.Errorf("valid password with missing 2FA code should ask for TOTP, got %s", noCode.Body.String())
	}
	if len(wrong.Result().Cookies()) != 0 {
		t.Error("a failed login sets cookies")
	}
	c.want("POST", "/auth/login", `{`, http.StatusBadRequest)

	log := a.store.AuditLog()
	if len(log) != 3 || log[0].Action != "auth.login_failed" || log[0].AdminUsername != "owner" || log[0].AdminID != "" {
		t.Errorf("unexpected audit log: %+v", log)
	}
	if text := fmt.Sprintf("%+v", log); strings.Contains(text, "hunter2") {
		t.Errorf("the audit log contains an unknown username: %s", text)
	}
}

func TestLoginTOTP(t *testing.T) {
	a := newAuthAPI(t)
	a.store.now = newTestAPI(t).store.now
	c := &client{authAPI: a, ip: "192.0.2.1"}
	code, err := auth.TOTPCode(testSecret, testNow)
	if err != nil {
		t.Fatal(err)
	}
	c.want("POST", "/auth/login", credentials("totp", "wrong password", code), http.StatusUnauthorized)
	c.want("POST", "/auth/login", credentials("totp", testPassword, "x"+code[1:]), http.StatusUnauthorized)
	c.want("POST", "/auth/login", credentials("totp", testPassword, code), http.StatusOK)
	c.want("POST", "/auth/login", credentials("totp", testPassword, code), http.StatusUnauthorized) // replay
}

func TestLoginRateLimit(t *testing.T) {
	a := newAuthAPI(t)
	c := &client{authAPI: a, ip: "192.0.2.1"}
	for range loginBurst {
		c.want("POST", "/auth/login", credentials("owner", "wrong password", ""), http.StatusUnauthorized)
	}
	rec := c.want("POST", "/auth/login", credentials("owner", testPassword, ""), http.StatusTooManyRequests)
	if rec.Header().Get("Retry-After") == "" {
		t.Error("Retry-After is missing")
	}
	other := &client{authAPI: a, ip: "192.0.2.2"}
	other.want("POST", "/auth/login", credentials("owner", testPassword, ""), http.StatusOK)
}

func TestRoutesRequireSession(t *testing.T) {
	c := &client{authAPI: newAuthAPI(t), ip: "192.0.2.1"}
	c.want("GET", "/health", "", http.StatusOK)
	for _, route := range []string{
		"POST /auth/logout", "GET /auth/me", "GET /audit-logs", "GET /protocols", "GET /users", "POST /users",
		"POST /users/" + unknownID + "/extend", "POST /users/bulk-extend", "GET /sub-settings",
		"GET /routing-presets", "POST /hosts/" + unknownID + "/swap-relay-ip",
	} {
		method, path, _ := strings.Cut(route, " ")
		c.want(method, path, "", http.StatusUnauthorized)
	}
}

func TestRBACOnRoutes(t *testing.T) {
	a := newAuthAPI(t)
	for _, role := range []string{"owner", "operator", "viewer"} {
		t.Run(role, func(t *testing.T) {
			c := a.login(role)
			for _, path := range []string{"/users", "/protocols", "/sub-settings", "/routing-presets"} {
				c.want("GET", path, "", http.StatusOK)
			}
			// Allowed requests get past the guard and then fail on the unknown ID.
			created, missing, audit := http.StatusCreated, http.StatusNotFound, http.StatusOK
			if role == "viewer" {
				created, missing, audit = http.StatusForbidden, http.StatusForbidden, http.StatusForbidden
			}
			c.want("POST", "/users", fmt.Sprintf(`{"username":"by-%s"}`, role), created)
			c.want("POST", "/users/"+unknownID+"/extend", `{"days":1}`, missing)
			c.want("POST", "/users/bulk-extend", fmt.Sprintf(`{"squad_id":%q,"days":1}`, unknownID), missing)
			c.want("POST", "/hosts/"+unknownID+"/swap-relay-ip", `{"new_ip":"8.8.8.8"}`, missing)
			c.want("GET", "/audit-logs", "", audit)
			c.want("POST", "/auth/logout", "", http.StatusOK)
		})
	}
	if n := len(a.store.ListUsers()); n != 2 {
		t.Errorf("%d users were created, want 2", n)
	}
}

func TestWritesRequireCSRFToken(t *testing.T) {
	c := newAuthAPI(t).login("owner")
	for _, cookie := range c.cookies {
		if cookie.Name == (auth.Cookies{}).SessionName() {
			c.cookies = []*http.Cookie{cookie}
			break
		}
	}
	c.want("GET", "/users", "", http.StatusOK)
	c.want("POST", "/users", `{"username":"alice"}`, http.StatusForbidden)
	c.want("POST", "/auth/logout", "", http.StatusForbidden)
}

func TestAuditLogs(t *testing.T) {
	c := newAuthAPI(t).login("owner")
	c.want("POST", "/users", `{"username":"alice"}`, http.StatusCreated)

	var log []AuditEntry
	if err := json.Unmarshal(c.want("GET", "/audit-logs", "", http.StatusOK).Body.Bytes(), &log); err != nil {
		t.Fatal(err)
	}
	if len(log) != 2 || log[0].Action != "user.create" || log[1].Action != "auth.login" || log[0].ID <= log[1].ID {
		t.Fatalf("want newest first, got %+v", log)
	}
	if e := log[0]; e.AdminUsername != "owner" || e.AdminID == "" || e.IPAddress != c.ip || e.Payload["username"] != "alice" {
		t.Errorf("unexpected entry: %+v", e)
	}
	if err := json.Unmarshal(c.want("GET", "/audit-logs?limit=1", "", http.StatusOK).Body.Bytes(), &log); err != nil || len(log) != 1 {
		t.Errorf("limit=1 returned %d entries (%v)", len(log), err)
	}
	for _, limit := range []string{"0", "-1", "501", "x"} {
		c.want("GET", "/audit-logs?limit="+limit, "", http.StatusBadRequest)
	}
}

func TestAuditLogIsBounded(t *testing.T) {
	store := NewMemoryStore()
	for range maxAuditEntries + 10 {
		store.recordAuth("auth.login_failed", "", Actor{})
	}
	log := store.AuditLog()
	if len(log) != maxAuditEntries || log[len(log)-1].ID != maxAuditEntries+10 {
		t.Errorf("got %d entries, the last with ID %d", len(log), log[len(log)-1].ID)
	}
}

func TestClientIP(t *testing.T) {
	s := &server{Options: Options{TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}}}
	tests := []struct {
		name, peer string
		forwarded  []string
		want       string
	}{
		{"direct", "192.0.2.1:1", nil, "192.0.2.1"},
		{"forged header from untrusted peer", "192.0.2.1:1", []string{"8.8.8.8"}, "192.0.2.1"},
		{"behind proxy", "10.0.0.1:1", []string{"8.8.8.8"}, "8.8.8.8"},
		{"client-supplied prefix is ignored", "10.0.0.1:1", []string{"1.1.1.1, 8.8.8.8"}, "8.8.8.8"},
		{"two proxies, two headers", "10.0.0.1:1", []string{"1.1.1.1, 8.8.8.8", "10.0.0.2"}, "8.8.8.8"},
		{"proxy without header", "10.0.0.1:1", nil, "10.0.0.1"},
		{"garbage", "10.0.0.1:1", []string{"unknown"}, "10.0.0.1"},
		{"IPv4-mapped peer", "[::ffff:10.0.0.1]:1", []string{"2001:db8::1"}, "2001:db8::1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/", nil)
			r.RemoteAddr = tt.peer
			r.Header["X-Forwarded-For"] = tt.forwarded
			if got := s.clientIP(r); got != tt.want {
				t.Errorf("got %s, want %s", got, tt.want)
			}
		})
	}
}

func TestAddAdminRejects(t *testing.T) {
	store := NewMemoryStore()
	if _, err := store.AddAdmin("root", testPassword, auth.RoleOwner, ""); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, username, password string
		role                     auth.Role
		secret                   string
	}{
		{"duplicate", "root", testPassword, auth.RoleOwner, ""},
		{"empty name", "", testPassword, auth.RoleOwner, ""},
		{"short password", "a", "short", auth.RoleOwner, ""},
		{"unknown role", "b", testPassword, "root", ""},
		{"bad TOTP secret", "c", testPassword, auth.RoleOwner, "x"},
	} {
		if _, err := store.AddAdmin(tt.username, tt.password, tt.role, tt.secret); err == nil {
			t.Errorf("%s was accepted", tt.name)
		}
	}
}
