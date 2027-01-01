package auth

import (
	"bytes"
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

const testPassword = "correct horse battery"

func TestPasswordHashing(t *testing.T) {
	hash, err := HashPassword(testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hash, "pbkdf2-sha256$210000$") {
		t.Errorf("unexpected hash format: %s", hash)
	}
	if !VerifyPassword(hash, testPassword) {
		t.Error("correct password was rejected")
	}
	for _, wrong := range []string{"", testPassword + " ", strings.ToUpper(testPassword)} {
		if VerifyPassword(hash, wrong) {
			t.Errorf("wrong password %q was accepted", wrong)
		}
	}

	again, err := HashPassword(testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if again == hash {
		t.Error("two hashes of one password are equal: the salt is not random")
	}
	if _, err := HashPassword("short"); err != ErrPasswordTooShort {
		t.Errorf("short password: got error %v", err)
	}
}

// The standard library implementation serves as an independent oracle.
func TestPBKDF2MatchesStandardLibrary(t *testing.T) {
	for _, iterations := range []int{1, 2, 1000} {
		for _, password := range []string{"", "password", strings.Repeat("long", 50)} {
			salt := []byte("0123456789abcdef")
			want, err := pbkdf2.Key(sha256.New, password, salt, iterations, sha256.Size)
			if err != nil {
				t.Fatal(err)
			}
			if got := pbkdf2SHA256([]byte(password), salt, iterations); !bytes.Equal(got, want) {
				t.Errorf("%d iterations of %q: got %x, want %x", iterations, password, got, want)
			}
		}
	}
}

func TestVerifyPasswordRejectsMalformedHashes(t *testing.T) {
	salt := base64.RawStdEncoding.EncodeToString(make([]byte, 16))
	key := base64.RawStdEncoding.EncodeToString(make([]byte, 32))
	for _, hash := range []string{
		"", "plain", "md5$1$" + salt + "$" + key,
		"pbkdf2-sha256$0$" + salt + "$" + key,
		"pbkdf2-sha256$-1$" + salt + "$" + key,
		"pbkdf2-sha256$99999999999$" + salt + "$" + key,
		"pbkdf2-sha256$1$$" + key,
		"pbkdf2-sha256$1$" + salt + "$", // an empty key must not match anything
		"pbkdf2-sha256$1$" + salt + "$" + key + "$x",
	} {
		if VerifyPassword(hash, "") {
			t.Errorf("malformed hash %q was accepted", hash)
		}
	}
}

// rfcSecret is the SHA-1 test key of RFC 6238, appendix B.
var rfcSecret = totpEncoding.EncodeToString([]byte("12345678901234567890"))

func TestTOTPVectors(t *testing.T) {
	// RFC 6238, appendix B lists 8-digit codes; 6-digit codes are their suffixes.
	for unix, code := range map[int64]string{
		59: "94287082", 1111111109: "07081804", 1111111111: "14050471",
		1234567890: "89005924", 2000000000: "69279037", 20000000000: "65353130",
	} {
		got, err := TOTPCode(rfcSecret, time.Unix(unix, 0))
		if err != nil || got != code[2:] {
			t.Errorf("t=%d: got %s (%v), want %s", unix, got, err, code[2:])
		}
	}
}

func TestVerifyTOTPWindow(t *testing.T) {
	now := time.Unix(1111111109, 0)
	step := now.Unix() / totpPeriod
	for offset := int64(-3); offset <= 3; offset++ {
		code, err := TOTPCode(rfcSecret, now.Add(time.Duration(offset)*totpPeriod*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		gotStep, ok := VerifyTOTP(rfcSecret, code, now)
		if want := offset >= -1 && offset <= 1; ok != want {
			t.Errorf("offset %d: got %v, want %v", offset, ok, want)
		}
		if ok && gotStep != step+offset {
			t.Errorf("offset %d: got step %d, want %d", offset, gotStep, step+offset)
		}
	}
	for _, code := range []string{"", "81804", "0081804", "abcdef"} {
		if _, ok := VerifyTOTP(rfcSecret, code, now); ok {
			t.Errorf("code %q was accepted", code)
		}
	}
	if _, ok := VerifyTOTP("", "000000", now); ok {
		t.Error("an empty secret was accepted")
	}
}

func TestTOTPSecretAndURI(t *testing.T) {
	secret := GenerateTOTPSecret()
	if key, err := decodeTOTPSecret(secret); err != nil || len(key) != 20 {
		t.Errorf("generated secret %q: %d bytes, %v", secret, len(key), err)
	}
	if secret == GenerateTOTPSecret() {
		t.Error("two generated secrets are equal")
	}
	if err := ValidateTOTPSecret(strings.ToLower(secret[:4]) + " " + secret[4:] + "===="); err != nil {
		t.Errorf("a formatted secret was rejected: %v", err)
	}
	for _, bad := range []string{"", "MFRGG", "not base32!"} {
		if ValidateTOTPSecret(bad) == nil {
			t.Errorf("secret %q was accepted", bad)
		}
	}

	raw := TOTPURI("Orbita VPN", "alice@example.com", secret)
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Scheme != "otpauth" || u.Host != "totp" || u.Path != "/Orbita VPN:alice@example.com" ||
		q.Get("secret") != secret || q.Get("issuer") != "Orbita VPN" || q.Get("algorithm") != "SHA1" ||
		q.Get("digits") != "6" || q.Get("period") != "30" || strings.Contains(raw, "+") {
		t.Errorf("unexpected URI: %s", raw)
	}
}

func TestSessionLifecycle(t *testing.T) {
	now := time.Unix(1_900_000_000, 0)
	store := NewSessionStore(time.Hour)
	store.now = func() time.Time { return now }

	token, created := store.Create("id", "alice", RoleOwner)
	if raw, err := base64.RawURLEncoding.DecodeString(token); err != nil || len(raw) != 32 {
		t.Errorf("token has %d bytes, want 32 (%v)", len(raw), err)
	}
	if created.CSRFToken == "" || created.CSRFToken == token {
		t.Error("the CSRF token must be set and differ from the session token")
	}
	if got, ok := store.Get(token); !ok || !reflect.DeepEqual(got, created) {
		t.Errorf("got %+v, %v", got, ok)
	}
	for _, unknown := range []string{"", token + "x"} {
		if _, ok := store.Get(unknown); ok {
			t.Errorf("token %q was accepted", unknown)
		}
	}

	now = now.Add(time.Hour)
	if _, ok := store.Get(token); ok {
		t.Error("an expired session was accepted")
	}
	second, _ := store.Create("id", "alice", RoleOwner)
	if len(store.sessions) != 1 {
		t.Errorf("expired session was not removed: %d stored", len(store.sessions))
	}
	store.Delete(second)
	if _, ok := store.Get(second); ok {
		t.Error("a deleted session was accepted")
	}
}

func TestCookiesAreHostOnly(t *testing.T) {
	session := Session{CSRFToken: "csrf", ExpiresAt: time.Now().Add(time.Hour)}
	for _, insecure := range []bool{false, true} {
		cookies := Cookies{Insecure: insecure}
		for action, write := range map[string]func(http.ResponseWriter){
			"set":   func(w http.ResponseWriter) { cookies.Set(w, "token", session) },
			"clear": cookies.Clear,
		} {
			t.Run(fmt.Sprintf("%s/insecure=%v", action, insecure), func(t *testing.T) {
				rec := httptest.NewRecorder()
				write(rec)
				// Check the raw header too: a parser could hide a Domain attribute.
				for _, header := range rec.Header().Values("Set-Cookie") {
					if strings.Contains(strings.ToLower(header), "domain") {
						t.Errorf("cookie is not Host-only: %s", header)
					}
				}
				got := rec.Result().Cookies()
				if len(got) != 2 {
					t.Fatalf("got %d cookies, want 2", len(got))
				}
				for _, c := range got {
					if c.Path != "/" || c.SameSite != http.SameSiteLaxMode || c.Secure == insecure {
						t.Errorf("unexpected attributes: %s", c.Raw)
					}
					if strings.HasPrefix(c.Name, "__Host-") == insecure {
						t.Errorf("unexpected name %s", c.Name)
					}
					if c.HttpOnly != (c.Name == cookies.SessionName()) {
						t.Errorf("%s: HttpOnly is %v", c.Name, c.HttpOnly)
					}
					if (c.MaxAge < 0) != (action == "clear") {
						t.Errorf("%s: Max-Age is %d", c.Name, c.MaxAge)
					}
				}
			})
		}
	}
}

// guardTest sends requests through Guard.Require.
type guardTest struct {
	guard Guard
}

func newGuardTest() guardTest {
	return guardTest{Guard{
		Sessions: NewSessionStore(time.Hour),
		Deny:     func(w http.ResponseWriter, status int, message string) { http.Error(w, message, status) },
	}}
}

func (g guardTest) status(p Permission, method, token, csrfCookie, csrfHeader string) int {
	req := httptest.NewRequest(method, "/", nil)
	if token != "" {
		req.AddCookie(&http.Cookie{Name: g.guard.Cookies.SessionName(), Value: token})
	}
	if csrfCookie != "" {
		req.AddCookie(&http.Cookie{Name: g.guard.Cookies.CSRFName(), Value: csrfCookie})
	}
	if csrfHeader != "" {
		req.Header.Set(CSRFHeader, csrfHeader)
	}
	rec := httptest.NewRecorder()
	g.guard.Require(p, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := SessionFromContext(r.Context()); !ok {
			w.WriteHeader(http.StatusInternalServerError)
		}
	})).ServeHTTP(rec, req)
	return rec.Code
}

func TestCSRF(t *testing.T) {
	g := newGuardTest()
	token, session := g.guard.Sessions.Create("id", "alice", RoleOwner)
	_, other := g.guard.Sessions.Create("id2", "bob", RoleOwner)
	valid := session.CSRFToken

	tests := []struct {
		name, method, token, cookie, header string
		want                                int
	}{
		{"valid", "POST", token, valid, valid, http.StatusOK},
		{"no session", "POST", "", valid, valid, http.StatusUnauthorized},
		{"unknown session", "GET", "bogus", valid, valid, http.StatusUnauthorized},
		{"no token", "POST", token, "", "", http.StatusForbidden},
		{"cookie only, as in a forged request", "POST", token, valid, "", http.StatusForbidden},
		{"header only", "POST", token, "", valid, http.StatusForbidden},
		{"mismatch", "POST", token, valid, "x", http.StatusForbidden},
		{"matching pair of another session", "POST", token, other.CSRFToken, other.CSRFToken, http.StatusForbidden},
		{"matching planted pair", "POST", token, "x", "x", http.StatusForbidden},
		{"DELETE is unsafe", "DELETE", token, valid, "", http.StatusForbidden},
		{"unknown methods are unsafe", "CUSTOM", token, valid, "", http.StatusForbidden},
		{"GET needs no token", "GET", token, "", "", http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := g.status(PermRead, tt.method, tt.token, tt.cookie, tt.header); got != tt.want {
				t.Errorf("got %d, want %d", got, tt.want)
			}
		})
	}
}

func TestRBACMatrix(t *testing.T) {
	const ok, no = http.StatusOK, http.StatusForbidden
	tests := []struct {
		role                        Role
		read, write, audit, cluster int
	}{
		{RoleOwner, ok, ok, ok, ok},
		{RoleOperator, ok, ok, ok, no},
		{RoleViewer, ok, no, no, no},
		{"", no, no, no, no},
		{"root", no, no, no, no},
	}
	g := newGuardTest()
	for _, tt := range tests {
		token, session := g.guard.Sessions.Create("id", "admin", tt.role)
		csrf := session.CSRFToken
		for _, check := range []struct {
			perm   Permission
			method string
			want   int
		}{
			{PermRead, "GET", tt.read}, {PermWrite, "POST", tt.write},
			{PermAudit, "GET", tt.audit}, {PermCluster, "POST", tt.cluster},
			{PermSettings, "PUT", tt.cluster}, {PermDeleteCertificate, "DELETE", tt.cluster}, {PermUpdatePanel, "POST", tt.cluster}, {PermAlerts, "PUT", tt.cluster}, {Permission(0), "GET", no},
		} {
			if got := g.status(check.perm, check.method, token, csrf, csrf); got != check.want {
				t.Errorf("role %q, permission %d: got %d, want %d", tt.role, check.perm, got, check.want)
			}
		}
		if tt.role.Valid() != (tt.read == ok) {
			t.Errorf("role %q: Valid() is %v", tt.role, tt.role.Valid())
		}
	}
}

func TestRateLimiter(t *testing.T) {
	now := time.Unix(1_900_000_000, 0)
	l := NewRateLimiter(3, 10*time.Second)
	l.now = func() time.Time { return now }

	for i := range 3 {
		if ok, _ := l.Allow("192.0.2.1"); !ok {
			t.Fatalf("attempt %d of the burst was rejected", i+1)
		}
	}
	if ok, retry := l.Allow("192.0.2.1"); ok || retry != 10*time.Second {
		t.Errorf("after the burst: got %v, retry after %v", ok, retry)
	}
	if ok, _ := l.Allow("192.0.2.2"); !ok {
		t.Error("another client was limited")
	}

	now = now.Add(10 * time.Second)
	if ok, _ := l.Allow("192.0.2.1"); !ok {
		t.Error("no token was refilled")
	}
	if ok, _ := l.Allow("192.0.2.1"); ok {
		t.Error("more than one token was refilled")
	}

	now = now.Add(time.Hour)
	for i := range 4 {
		if ok, _ := l.Allow("192.0.2.1"); ok != (i < 3) {
			t.Errorf("after a long pause, attempt %d: got %v", i+1, ok)
		}
	}
}

func TestRateLimiterGroupsIPv6Subnets(t *testing.T) {
	l := NewRateLimiter(1, time.Hour)
	for _, tt := range []struct {
		ip   string
		want bool
	}{
		{"2001:db8::1", true}, {"2001:db8::2", false}, {"2001:db8:0:1::1", true},
		{"192.0.2.1", true}, {"::ffff:192.0.2.1", false},
	} {
		if ok, _ := l.Allow(tt.ip); ok != tt.want {
			t.Errorf("%s: got %v, want %v", tt.ip, ok, tt.want)
		}
	}
}

func TestRateLimiterBoundsMemory(t *testing.T) {
	now := time.Unix(1_900_000_000, 0)
	l := NewRateLimiter(1, time.Minute)
	l.now = func() time.Time { return now }
	for i := range maxRateLimitKeys + 100 {
		l.Allow(fmt.Sprintf("10.%d.%d.%d", i>>16, i>>8&0xff, i&0xff))
	}
	if n := len(l.buckets); n > maxRateLimitKeys+1 {
		t.Errorf("%d buckets are stored", n)
	}
	if ok, _ := l.Allow("10.0.0.0"); ok {
		t.Error("the flood reset the limit of a tracked client")
	}
	now = now.Add(time.Minute)
	if ok, _ := l.Allow("192.0.2.1"); !ok || len(l.buckets) != 1 {
		t.Errorf("idle buckets were not evicted: %d stored", len(l.buckets))
	}
}

// TestNodeScope covers admins who are limited to some nodes: only routes that opted in are open.
func TestNodeScope(t *testing.T) {
	g := newGuardTest()
	request := func(h http.Handler, token string, session Session) int {
		req := httptest.NewRequest("POST", "/", nil)
		req.AddCookie(&http.Cookie{Name: g.guard.Cookies.SessionName(), Value: token})
		req.AddCookie(&http.Cookie{Name: g.guard.Cookies.CSRFName(), Value: session.CSRFToken})
		req.Header.Set(CSRFHeader, session.CSRFToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	const ok, no = http.StatusOK, http.StatusForbidden
	for _, tt := range []struct {
		name          string
		role          Role
		nodes         []string
		plain, scoped int
		a, b          bool
	}{
		{"free operator", RoleOperator, nil, ok, ok, true, true},
		{"limited operator", RoleOperator, []string{"a"}, no, ok, true, false},
		{"node admin", RoleNodeAdmin, []string{"a"}, no, ok, true, false},
		{"node admin without nodes", RoleNodeAdmin, nil, no, ok, false, false},
		{"limited viewer", RoleViewer, []string{"a"}, no, no, true, false},
	} {
		token, session := g.guard.Sessions.Create("id", "admin", tt.role, tt.nodes...)
		plain := request(g.guard.Require(PermWrite, next), token, session)
		scoped := request(g.guard.RequireScoped(PermWrite, next), token, session)
		if plain != tt.plain || scoped != tt.scoped {
			t.Errorf("%s: got %d and %d, want %d and %d", tt.name, plain, scoped, tt.plain, tt.scoped)
		}
		if session.AllowsNode("a") != tt.a || session.AllowsNode("b") != tt.b {
			t.Errorf("%s: wrong nodes", tt.name)
		}
	}
}

func TestDeleteAdminSessions(t *testing.T) {
	store := NewSessionStore(time.Hour)
	own, _ := store.Create("a", "alice", RoleOwner)
	stolen, _ := store.Create("a", "alice", RoleOwner)
	other, _ := store.Create("b", "bob", RoleOwner)
	store.DeleteAdmin("a", own)
	for token, want := range map[string]bool{own: true, stolen: false, other: true} {
		if _, ok := store.Get(token); ok != want {
			t.Errorf("got %t, want %t", ok, want)
		}
	}
	if store.DeleteAdmin("a", ""); len(store.sessions) != 1 {
		t.Errorf("%d sessions are left", len(store.sessions))
	}
}
