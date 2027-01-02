package tgbot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testToken = "123:secret-token"
	adminID   = 1
	userID    = 42
)

// fakeTelegram is a Bot API server that hands out one message per poll.
type fakeTelegram struct {
	t       *testing.T
	pending chan string // raw updates
	sent    chan string // texts of sendMessage

	mu      sync.Mutex
	offsets []int64
}

func newFakeTelegram(t *testing.T) *fakeTelegram {
	return &fakeTelegram{t: t, pending: make(chan string, 100), sent: make(chan string, 100)}
}

func (f *fakeTelegram) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Offset int64  `json:"offset"`
		ChatID int64  `json:"chat_id"`
		Text   string `json:"text"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		f.t.Errorf("bad request body: %v", err)
	}
	switch r.URL.Path {
	case "/bot" + testToken + "/getUpdates":
		f.mu.Lock()
		f.offsets = append(f.offsets, req.Offset)
		f.mu.Unlock()
		select {
		case u := <-f.pending:
			fmt.Fprintf(w, `{"ok":true,"result":[%s]}`, u)
		case <-r.Context().Done():
		}
	case "/bot" + testToken + "/sendMessage":
		f.sent <- fmt.Sprintf("%d: %s", req.ChatID, req.Text)
		fmt.Fprint(w, `{"ok":true,"result":{}}`)
	case "/bot" + testToken + "/setMyCommands", "/bot" + testToken + "/deleteMessage":
		fmt.Fprint(w, `{"ok":true,"result":true}`)
	default:
		f.t.Errorf("unexpected path %s", r.URL.Path)
		http.NotFound(w, r)
	}
}

func messageUpdate(id int, chatType string, sender int, text string) string {
	return fmt.Sprintf(`{"update_id":%d,"message":{"from":{"id":%d,"username":"name"},"chat":{"id":%d,"type":%q},"text":%q}}`,
		id, sender, sender, chatType, text)
}

func (f *fakeTelegram) wantAnswer(parts ...string) {
	f.t.Helper()
	select {
	case got := <-f.sent:
		for _, part := range parts {
			if !strings.Contains(got, part) {
				f.t.Errorf("answer %q lacks %q", got, part)
			}
		}
	case <-time.After(10 * time.Second):
		f.t.Fatal("the bot did not answer")
	}
}

// fakeBackend knows no accounts at first and applies the rules in the simplest form.
type fakeBackend struct {
	accounts map[int64]Account
	credited bool
	extended string
	name     string
	code     string
	exits    []AIExit
	exit     string // reference of the chosen one
	remind   int
}

func (b *fakeBackend) Start(_ context.Context, id int64, name, code string) (Account, bool, error) {
	b.name, b.code = name, code
	if a, ok := b.accounts[id]; ok {
		return a, false, nil
	}
	b.accounts[id] = Account{
		Username: "tg", Status: "active", TrafficLimitBytes: 5 << 30, TrafficUsedBytes: 1 << 30,
		SubscriptionURL: "https://sub.example.com/sub/token",
	}
	return b.accounts[id], true, nil
}

func (b *fakeBackend) Status(_ context.Context, id int64) (Account, error) {
	if a, ok := b.accounts[id]; ok {
		return a, nil
	}
	return Account{}, UserError("no account")
}

func (b *fakeBackend) Credit(_ context.Context, id int64) (Account, error) {
	if b.credited {
		return Account{}, fmt.Errorf("wrapped: %w", UserError("next credit in 30 days"))
	}
	b.credited = true
	return b.accounts[id], nil
}

func (b *fakeBackend) Extend(_ context.Context, admin int64, username string, days int) (Account, error) {
	b.extended = fmt.Sprintf("%d %s %d", admin, username, days)
	for id, a := range b.accounts { // a known account is on the perpetual free plan, see Start
		if a.Username == username && days > 0 {
			expireAt := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, days)
			a.ExpireAt, a.TrafficLimitBytes = &expireAt, 0
			b.accounts[id] = a
			return a, nil
		}
	}
	return Account{Username: username, SubscriptionURL: "https://sub.example.com/sub/foreign"}, nil
}

func (b *fakeBackend) Invite(context.Context, int64) (string, time.Time, error) {
	return "", time.Time{}, errors.New("internal detail")
}

func (b *fakeBackend) BroadcastGroups(context.Context) ([]Group, error) {
	return nil, nil
}

func (b *fakeBackend) StartBroadcast(context.Context, int64, []string) ([]int64, error) {
	return nil, nil
}

func (b *fakeBackend) SetReminder(_ context.Context, _ int64, days int) error {
	b.remind = days
	return nil
}

func (b *fakeBackend) DueReminders(context.Context) ([]Reminder, error) {
	return nil, nil
}

func (b *fakeBackend) ReminderSent(context.Context, Reminder) error {
	return nil
}

func (b *fakeBackend) AIExits(context.Context, int64) ([]AIExit, error) {
	out := slices.Clone(b.exits)
	for i := range out {
		out[i].Selected = out[i].Ref == b.exit
	}
	return out, nil
}

func (b *fakeBackend) SetAIExit(_ context.Context, _ int64, ref string) error {
	if ref == "gone" {
		return UserError("not available")
	}
	if ref == "broken" {
		return errors.New("internal detail")
	}
	b.exit = ref
	return nil
}

func (b *fakeBackend) NodeStatuses(context.Context) ([]NodeStatus, error) {
	return []NodeStatus{
		{Name: "n1", CountryCode: "NL", Status: "online", OnlineUsers: 7, CPUPercent: 12}, {Name: "n2", Status: "offline"},
	}, nil
}

func (b *fakeBackend) AnswerPinOutage(context.Context, int64, string, bool) error {
	return nil
}

// startBot runs a bot until the end of the test and returns its log.
func startBot(t *testing.T, opts Options) *bytes.Buffer {
	t.Helper()
	log := &bytes.Buffer{}
	opts.Token, opts.AdminIDs = testToken, []int64{adminID}
	opts.Logger = slog.New(slog.NewTextHandler(log, nil))
	bot, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); bot.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("the bot did not stop")
		}
		if strings.Contains(log.String(), "secret-token") {
			t.Errorf("the log contains the bot token: %s", log)
		}
	})
	return log
}

func TestCommands(t *testing.T) {
	telegram := newFakeTelegram(t)
	server := httptest.NewServer(telegram)
	defer server.Close()
	backend := &fakeBackend{accounts: map[int64]Account{}}
	startBot(t, Options{Backend: backend, baseURL: server.URL})

	next := 100
	say := func(sender int, text string) {
		telegram.pending <- messageUpdate(next, "private", sender, text)
		next++
	}
	say(userID, "/status")
	telegram.wantAnswer("42: no account")
	say(userID, "/start CODE")
	telegram.wantAnswer("бесплатный тариф активен", "1 GiB из 5 GiB", "бессрочно")
	if backend.code != "CODE" || backend.name != "@name" {
		t.Errorf("got invite code %q of %q", backend.code, backend.name)
	}
	say(userID, "/start@OrbitaBot")
	telegram.wantAnswer("42: 👋 С возвращением!", "👤 tg")
	say(userID, "/status")
	telegram.wantAnswer("Статус: 🟢 активна", "осталось 4 GiB из 5 GiB", "Срок: бессрочно")
	say(userID, "/credit")
	telegram.wantAnswer("Подписка продлена")
	say(userID, "/credit")
	telegram.wantAnswer("42: next credit in 30 days")
	say(userID, "/unknown")
	telegram.wantAnswer("Команды:")

	say(userID, "/extend bob 7")
	telegram.wantAnswer("только администраторам")
	if backend.extended != "" {
		t.Fatal("a user without admin rights extended somebody")
	}
	for _, args := range []string{"", " bob", " bob x", " bob 0", " bob 99999"} {
		say(adminID, "/extend"+args)
		telegram.wantAnswer("1: ")
		if backend.extended != "" {
			t.Errorf("%q was accepted", args)
		}
	}
	say(adminID, "/extend Bob Smith -7")
	telegram.wantAnswer("Bob Smith: -7 дн.")
	if backend.extended != "1 Bob Smith -7" {
		t.Errorf("got %q", backend.extended)
	}
	// The user from /start above is on the perpetual free plan; the admin and the user see the paid term.
	say(adminID, "/extend tg 30")
	telegram.wantAnswer("1: tg: +30 дн.", "использовано 1 GiB, без ограничений", "Срок: до 2030-01-31")
	say(userID, "/status")
	telegram.wantAnswer("42: ", "Срок: до 2030-01-31")

	telegram.mu.Lock()
	defer telegram.mu.Unlock()
	if telegram.offsets[0] != 0 || telegram.offsets[1] != 101 {
		t.Errorf("messages are not confirmed: offsets %v", telegram.offsets)
	}
}

// TestHiddenBilling checks that users who do not pay see no command about payments. TestMenuKeys
// does the same for the buttons.
func TestHiddenBilling(t *testing.T) {
	telegram := newFakeTelegram(t)
	server := httptest.NewServer(telegram)
	defer server.Close()
	startBot(t, Options{Backend: &fakeBackend{accounts: map[int64]Account{
		userID: {Username: "staff", Status: "active", HideBilling: true}, adminID: {Username: "payer", Status: "active"},
	}}, baseURL: server.URL})
	for i, text := range []string{"/help", "/unknown"} {
		telegram.pending <- messageUpdate(2*i+1, "private", userID, text)
		if got := <-telegram.sent; !strings.Contains(got, "/invite") || strings.Contains(got, "/credit") || strings.Contains(got, "/remind") || strings.Contains(strings.ToLower(got), "оплат") {
			t.Errorf("%s of a user who does not pay: %q", text, got)
		}
		telegram.pending <- messageUpdate(2*i+2, "private", adminID, text)
		telegram.wantAnswer("/credit", "/remind")
	}
}

func TestInternalErrorsAreHidden(t *testing.T) {
	telegram := newFakeTelegram(t)
	server := httptest.NewServer(telegram)
	defer server.Close()
	startBot(t, Options{Backend: &fakeBackend{}, baseURL: server.URL})
	telegram.pending <- messageUpdate(1, "private", userID, "/invite")
	telegram.wantAnswer("Что-то пошло не так")
}

func TestIgnoresGroupsAndPlainText(t *testing.T) {
	telegram := newFakeTelegram(t)
	server := httptest.NewServer(telegram)
	defer server.Close()
	startBot(t, Options{Backend: &fakeBackend{accounts: map[int64]Account{}}, baseURL: server.URL})
	telegram.pending <- messageUpdate(1, "group", userID, "/start")
	telegram.pending <- messageUpdate(2, "private", userID, "hello")
	telegram.pending <- `{"update_id":3}`
	telegram.pending <- messageUpdate(4, "private", userID, "/status")
	telegram.wantAnswer("no account") // the answer to the last message is the first one
}

// TestProxy uses a server name that cannot be resolved, so only the proxy can answer.
func TestProxy(t *testing.T) {
	telegram := newFakeTelegram(t)
	proxy := httptest.NewServer(telegram) // sees the plain HTTP request in absolute form
	defer proxy.Close()
	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	startBot(t, Options{Backend: &fakeBackend{}, Proxy: proxyURL, baseURL: "http://telegram.invalid"})
	telegram.pending <- messageUpdate(1, "private", userID, "/status")
	telegram.wantAnswer("no account")
}

// TestErrorsDoNotContainToken covers network errors, which quote the URL by default.
func TestErrorsDoNotContainToken(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close() // refuses connections from now on
	bot, err := New(Options{Token: testToken, Backend: &fakeBackend{}, baseURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bot.poll(context.Background(), 0); err == nil || strings.Contains(err.Error(), "secret-token") {
		t.Errorf("got %v", err)
	}
}

func TestNewRejects(t *testing.T) {
	for name, opts := range map[string]Options{
		"no token":   {Backend: &fakeBackend{}},
		"path token": {Token: "1:a/../b", Backend: &fakeBackend{}},
		"no backend": {Token: testToken},
		"proxy":      {Token: testToken, Backend: &fakeBackend{}, Proxy: &url.URL{Scheme: "ftp", Host: "x"}},
	} {
		if _, err := New(opts); err == nil || strings.Contains(err.Error(), "../") {
			t.Errorf("%s: got %v", name, err)
		}
	}
}
