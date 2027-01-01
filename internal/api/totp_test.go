package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NeciMNK/orbita/internal/auth"
)

// totpClock lets a test move to the next time step, as each code works only once.
type totpClock struct {
	*authAPI
	now time.Time
}

func newTOTPClock(t *testing.T) *totpClock {
	c := &totpClock{authAPI: newAuthAPI(t), now: testNow}
	c.store.now = func() time.Time { return c.now }
	return c
}

func (c *totpClock) code(secret string) string {
	c.t.Helper()
	code, err := auth.TOTPCode(secret, c.now)
	if err != nil {
		c.t.Fatal(err)
	}
	return code
}

func (c *totpClock) nextStep() { c.now = c.now.Add(time.Minute) }

func readStatus(t *testing.T, body []byte) totpStatus {
	t.Helper()
	var status totpStatus
	if err := json.Unmarshal(body, &status); err != nil {
		t.Fatal(err)
	}
	return status
}

func codeBody(code string) string { return fmt.Sprintf(`{"code":%q}`, code) }

func (c *client) setupSecret() (secret, uri string) {
	c.t.Helper()
	var setup struct {
		Secret string `json:"secret"`
		URI    string `json:"otpauth_uri"`
	}
	if err := json.Unmarshal(c.want("POST", "/auth/totp/setup", "", http.StatusOK).Body.Bytes(), &setup); err != nil {
		c.t.Fatal(err)
	}
	return setup.Secret, setup.URI
}

func TestTOTPRoundTrip(t *testing.T) {
	a := newTOTPClock(t)
	c := a.login("owner")
	if got := readStatus(t, c.want("GET", "/auth/totp", "", http.StatusOK).Body.Bytes()); got != (totpStatus{false, totpSourceNone, "Orbita", "owner"}) {
		t.Errorf("unexpected status: %+v", got)
	}
	c.want("POST", "/auth/totp/enable", codeBody("123456"), http.StatusConflict) // no setup yet
	c.want("POST", "/auth/totp/disable", codeBody("123456"), http.StatusConflict)

	first, _ := c.setupSecret()
	secret, uri := c.setupSecret()
	parsed, err := url.Parse(uri)
	if err != nil || first == secret || parsed.Query().Get("secret") != secret || parsed.Query().Get("issuer") != "Orbita" || parsed.Path != "/Orbita:owner" {
		t.Errorf("unexpected setup: %s (%v)", uri, err)
	}
	// Pending means that nothing is enforced yet.
	(&client{authAPI: a.authAPI, ip: "192.0.2.50"}).want("POST", "/auth/login", credentials("owner", testPassword, ""), http.StatusOK)
	c.want("POST", "/auth/totp/enable", codeBody(a.code(first)), http.StatusBadRequest) // replaced by the second setup

	code := a.code(secret)
	rec := c.want("POST", "/auth/totp/enable", codeBody(code), http.StatusOK)
	if got := readStatus(t, rec.Body.Bytes()); !got.Enabled || got.Source != totpSourceStore {
		t.Errorf("unexpected status: %+v", got)
	}
	if body := c.want("GET", "/auth/totp", "", http.StatusOK).Body.String(); strings.Contains(body, secret) || strings.Contains(body, "secret") {
		t.Errorf("the status reveals the secret: %s", body)
	}
	c.want("POST", "/auth/totp/setup", "", http.StatusConflict) // a stolen session must not replace it

	fresh := &client{authAPI: a.authAPI, ip: "192.0.2.51"}
	fresh.want("POST", "/auth/login", credentials("owner", testPassword, ""), http.StatusUnauthorized)
	fresh.want("POST", "/auth/login", credentials("owner", testPassword, code), http.StatusUnauthorized) // used to enable
	a.nextStep()
	fresh.want("POST", "/auth/login", credentials("owner", testPassword, a.code(secret)), http.StatusOK)

	a.nextStep()
	c.want("POST", "/auth/totp/disable", codeBody("x"), http.StatusBadRequest)
	rec = c.want("POST", "/auth/totp/disable", codeBody(a.code(secret)), http.StatusTooManyRequests)
	if rec.Header().Get("Retry-After") == "" {
		t.Error("Retry-After is missing")
	}
}

func TestTOTPDisable(t *testing.T) {
	for name, body := range map[string]func(code string) string{
		"code":     codeBody,
		"password": func(string) string { return fmt.Sprintf(`{"password":%q}`, testPassword) },
	} {
		t.Run(name, func(t *testing.T) {
			a := newTOTPClock(t)
			c := a.login("viewer") // every role manages its own account
			secret, _ := c.setupSecret()
			c.want("POST", "/auth/totp/enable", codeBody(a.code(secret)), http.StatusOK)
			a.nextStep()
			c.want("POST", "/auth/totp/disable", `{}`, http.StatusBadRequest)
			c.want("POST", "/auth/totp/disable", `{"password":"wrong password"}`, http.StatusBadRequest)
			rec := c.want("POST", "/auth/totp/disable", body(a.code(secret)), http.StatusOK)
			if got := readStatus(t, rec.Body.Bytes()); got.Enabled || got.Source != totpSourceNone {
				t.Errorf("unexpected status: %+v", got)
			}
			a.login("viewer") // without a code
			var actions []string
			for _, e := range a.store.AuditLog() {
				if strings.Contains(fmt.Sprint(e), secret) {
					t.Errorf("the audit log contains the secret: %+v", e)
				}
				if strings.HasPrefix(e.Action, "auth.totp.") {
					actions = append(actions, e.Action+" "+e.AdminUsername)
				}
			}
			if fmt.Sprint(actions) != "[auth.totp.enable viewer auth.totp.disable viewer]" {
				t.Errorf("unexpected audit log: %v", actions)
			}
		})
	}
}

func TestTOTPSetupExpires(t *testing.T) {
	a := newTOTPClock(t)
	c := a.login("owner")
	secret, _ := c.setupSecret()
	a.now = a.now.Add(totpSetupTTL)
	c.want("POST", "/auth/totp/enable", codeBody(a.code(secret)), http.StatusConflict)
}

func TestTOTPFromEnvironment(t *testing.T) {
	a := newTOTPClock(t)
	c := &client{authAPI: a.authAPI, ip: "192.0.2.1"}
	c.cookies = c.want("POST", "/auth/login", credentials("totp", testPassword, a.code(testSecret)), http.StatusOK).Result().Cookies()
	if got := readStatus(t, c.want("GET", "/auth/totp", "", http.StatusOK).Body.Bytes()); !got.Enabled || got.Source != totpSourceEnv {
		t.Errorf("unexpected status: %+v", got)
	}
	a.nextStep()
	c.want("POST", "/auth/totp/setup", "", http.StatusConflict)
	c.want("POST", "/auth/totp/disable", codeBody(a.code(testSecret)), http.StatusConflict)
}

func TestTOTPRequiresSessionAndCSRF(t *testing.T) {
	a := newAuthAPI(t)
	anonymous := &client{authAPI: a, ip: "192.0.2.9"}
	anonymous.want("GET", "/auth/totp", "", http.StatusUnauthorized)
	c := a.login("owner")
	c.cookies = c.cookies[:1] // the session cookie only
	for _, path := range []string{"setup", "enable", "disable"} {
		anonymous.want("POST", "/auth/totp/"+path, `{}`, http.StatusUnauthorized)
		c.want("POST", "/auth/totp/"+path, `{}`, http.StatusForbidden)
	}
}

// TestTOTPSurvivesRestart also covers that accounts get new IDs at each start.
func TestTOTPSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	open := func() *MemoryStore {
		t.Helper()
		store := NewMemoryStore()
		store.now = func() time.Time { return testNow }
		if _, err := store.AddAdmin("owner", testPassword, auth.RoleOwner, testSecret); err != nil {
			t.Fatal(err)
		}
		if err := store.OpenState(StateOptions{Dir: dir}); err != nil {
			t.Fatal(err)
		}
		return store
	}
	store := open()
	store.admins[0].totpSecret = "" // as without ORBITA_ADMIN_TOTP_SECRET
	secret, err := store.setupTOTP("owner")
	if err != nil {
		t.Fatal(err)
	}
	code, err := auth.TOTPCode(secret, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.enableTOTP("owner", code, Actor{}); err != nil {
		t.Fatal(err)
	}
	if got := StoredTOTPSecret(dir, "owner"); got != secret {
		t.Errorf("stored secret: got %q", got)
	}
	if got := StoredTOTPSecret(t.TempDir(), "owner"); got != "" {
		t.Errorf("without a file: got %q", got)
	}
	// The stored secret wins over the one of the environment.
	if account, ok := open().adminByUsername("owner"); !ok || account.totpSecret != secret {
		t.Error("the login does not need the stored secret after a restart")
	}

	path := filepath.Join(dir, stateFile)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckState([]byte(strings.Replace(string(data), secret, "x", 1))); err == nil || strings.Contains(err.Error(), secret) {
		t.Errorf("a damaged secret: got %v", err)
	}
}
