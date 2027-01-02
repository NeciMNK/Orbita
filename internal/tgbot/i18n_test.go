package tgbot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// languageBackend remembers languages and has something to approve.
type languageBackend struct {
	groupBackend
	langs    map[int64]string
	pending  []PendingApproval
	decided  []string
	decision error
}

func (b *languageBackend) UserLanguage(_ context.Context, id int64) (string, bool, error) {
	lang, ok := b.langs[id]
	return lang, ok, nil
}

func (b *languageBackend) SetUserLanguage(_ context.Context, id int64, lang string) error {
	b.langs[id] = lang
	return nil
}

func (b *languageBackend) PendingApprovals(context.Context, int64) ([]PendingApproval, error) {
	return b.pending, nil
}

func (b *languageBackend) decide(verdict string, admin int64, kind, id string) (ApprovalResult, error) {
	if b.decision != nil {
		return ApprovalResult{}, b.decision
	}
	b.decided = append(b.decided, fmt.Sprint(verdict, " ", admin, " ", kind, " ", id))
	return ApprovalResult{Username: "alice", AmountText: "5.00 EUR", TelegramID: userID, Message: "for the client"}, nil
}

func (b *languageBackend) ApprovePending(_ context.Context, admin int64, kind, id string) (ApprovalResult, error) {
	return b.decide("ok", admin, kind, id)
}

func (b *languageBackend) RejectPending(_ context.Context, admin int64, kind, id string) (ApprovalResult, error) {
	return b.decide("no", admin, kind, id)
}

func newLanguageBackend() *languageBackend {
	return &languageBackend{groupBackend: groupBackend{&fakeBackend{accounts: map[int64]Account{}}}, langs: map[int64]string{}}
}

// recorder accepts all Bot API calls and keeps them as "method chat text".
type recorder struct {
	mu    sync.Mutex
	calls []string
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	var body struct {
		ChatID int64  `json:"chat_id"`
		Text   string `json:"text"`
	}
	_ = json.NewDecoder(req.Body).Decode(&body)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, fmt.Sprintf("%s %d %s", req.URL.Path[strings.LastIndex(req.URL.Path, "/")+1:], body.ChatID, body.Text))
	fmt.Fprint(w, `{"ok":true,"result":true}`)
}

func newRecordedBot(t *testing.T, backend Backend, languages ...string) (*Bot, *recorder) {
	t.Helper()
	calls := &recorder{}
	server := httptest.NewServer(calls)
	t.Cleanup(server.Close)
	b, err := New(Options{Token: testToken, AdminIDs: []int64{adminID}, Backend: backend, EnabledLanguages: languages, baseURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	return b, calls
}

// TestCatalogIsComplete compares each language with the Russian texts.
func TestCatalogIsComplete(t *testing.T) {
	verbs := regexp.MustCompile(`%[+.0-9]*[a-z%]`)
	want := reflect.ValueOf(russian)
	for _, code := range Languages() {
		got := reflect.ValueOf(*TextsFor(code))
		for i := range want.NumField() {
			name := want.Type().Field(i).Name
			text := got.Field(i).String()
			if text == "" {
				t.Errorf("%s lacks %s", code, name)
			}
			if a, b := verbs.FindAllString(text, -1), verbs.FindAllString(want.Field(i).String(), -1); !slices.Equal(a, b) {
				t.Errorf("%s: %s has the placeholders %v, want %v", code, name, a, b)
			}
			if code == "en" && regexp.MustCompile(`\p{Cyrillic}`).MatchString(text) {
				t.Errorf("%s is not English: %s", name, text)
			}
		}
	}
}

func TestNormalizeLanguages(t *testing.T) {
	for _, tt := range []struct {
		enabled []string
		def     string
		want    []string
		wantDef string
	}{
		{nil, "", []string{"ru"}, "ru"}, {nil, "en", []string{"en"}, "en"}, {[]string{"en"}, "", []string{"en"}, "en"},
		{[]string{"en", "ru", "en"}, "en", []string{"ru", "en"}, "en"},
		{[]string{"xx"}, "", nil, ""}, {[]string{"ru"}, "en", nil, ""}, {[]string{"ru"}, "xx", nil, ""},
	} {
		got, def, err := NormalizeLanguages(tt.enabled, tt.def)
		if (err != nil) != (tt.want == nil) || !slices.Equal(got, tt.want) || def != tt.wantDef {
			t.Errorf("%v, %q: got %v, %q, %v", tt.enabled, tt.def, got, def, err)
		}
	}
}

func TestSingleLanguage(t *testing.T) {
	backend := newLanguageBackend()
	b, _ := newRecordedBot(t, backend, "en")
	ctx := context.Background()
	start := b.reply(ctx, userID, "", "/start")
	if !strings.Contains(start.text, "Your free plan is active") || slices.Contains(buttons(start), "m:lang") {
		t.Errorf("unexpected start: %+v", start)
	}
	if got := b.reply(ctx, userID, "", "/lang"); !strings.Contains(got.text, "Only one language is active") {
		t.Errorf("/lang: %+v", got)
	}
	// A button from the time with more languages still leads somewhere.
	if got, err := b.pressLanguage(ctx, userID, "", "ru"); err != nil || !strings.Contains(got.text, "Status:") || len(backend.langs) != 0 {
		t.Errorf("an old button: %+v, %v", got, err)
	}
	// Without a place to store choices there is nothing to choose.
	plain, _ := newRecordedBot(t, &fakeBackend{accounts: map[int64]Account{}}, "ru", "en")
	if plain.multilingual() {
		t.Error("a backend without languages offers a choice")
	}
}

func TestLanguagePicker(t *testing.T) {
	backend := newLanguageBackend()
	b, calls := newRecordedBot(t, backend, "ru", "en")
	ctx := context.Background()
	code := strings.Repeat("c", 22) // as long as real ones
	picker := b.reply(ctx, userID, "", "/start "+code)
	if !slices.Equal(buttons(picker), []string{"lang:ru:" + code, "lang:en:" + code}) || len(backend.accounts) != 0 {
		t.Fatalf("no picker: %+v", picker)
	}
	buttons(b.reply(ctx, userID, "", "/start "+strings.Repeat("я", 500))) // panics if the data is too long

	press := func(data string) {
		t.Helper()
		var u update
		if err := json.Unmarshal([]byte(fmt.Sprintf(
			`{"callback_query":{"id":"q","from":{"id":%d,"username":"alice"},"message":{"message_id":9,"chat":{"id":%d,"type":"private"}},"data":%q}}`,
			userID, userID, data)), &u); err != nil {
			t.Fatal(err)
		}
		b.handle(ctx, u)
	}
	last := func() string { return calls.calls[len(calls.calls)-1] }
	press("lang:en:" + code)
	if backend.langs[userID] != "en" || backend.code != code || backend.name != "@alice" || !strings.Contains(last(), "Welcome! Your free plan") {
		t.Errorf("the start did not continue: %+v, %s", backend.fakeBackend, last())
	}
	home := b.reply(ctx, userID, "", "/start")
	if !strings.Contains(home.text, "Welcome back") || !slices.Contains(buttons(home), "m:lang") {
		t.Errorf("asked again, or no button: %+v", home)
	}
	menu, err := b.pressMenu(ctx, userID, "lang")
	if err != nil || !slices.Equal(buttons(menu), []string{"lang:ru", "lang:en", "m:menu"}) {
		t.Errorf("unexpected picker: %+v, %v", menu, err)
	}
	if press("lang:ru"); backend.langs[userID] != "ru" || !strings.Contains(last(), "Статус: 🟢 активна") {
		t.Errorf("the menu was not redrawn: %s", last())
	}

	// A language that is switched off must not stay in use.
	if err := b.SetLanguages([]string{"en"}, ""); err != nil {
		t.Fatal(err)
	}
	if got := b.reply(ctx, userID, "", "/status").text; !strings.Contains(got, "Status:") {
		t.Errorf("a disabled language is in use: %s", got)
	}
	if err := b.SetLanguages([]string{"xx"}, ""); err == nil {
		t.Error("an unknown language was accepted")
	}
}

// TestScreensAreEnglish walks through the screens like TestTextsAreRussian.
func TestScreensAreEnglish(t *testing.T) {
	backend := newLanguageBackend()
	backend.accounts[userID] = Account{Username: "tg", Status: "active", SubscriptionURL: "https://sub.example.com/sub/token"}
	backend.langs[userID], backend.langs[adminID] = "en", "en"
	backend.pending = []PendingApproval{{Kind: KindPayment, ID: "p1", Username: "alice", TelegramID: 7, AmountText: "5.00 EUR", Note: "cash"}}
	b, calls := newRecordedBot(t, backend, "ru", "en")
	ctx := context.Background()
	cyrillic := regexp.MustCompile(`\p{Cyrillic}`)
	check := func(name string, a answer, err error) {
		t.Helper()
		var refusal UserError
		if err != nil && !errors.As(err, &refusal) {
			t.Errorf("%s: %v", name, err)
		}
		text := a.text + refusal.Error()
		for _, row := range a.keys {
			for _, key := range row {
				if !strings.HasPrefix(key.Data, "lang:") { // languages are named in themselves
					text += " " + key.Text
				}
			}
		}
		if text == "" || cyrillic.MatchString(text) {
			t.Errorf("%s is not English: %q", name, text)
		}
	}
	for _, sender := range []int64{userID, adminID} {
		for _, command := range []string{"/start", "/menu", "/help", "/status", "/credit", "/invite", "/remind", "/remind 3", "/remind x", "/lang", "/cancel", "/extend", "/extend a 1", "/broadcast", "/traffic", "/pending"} {
			check(command, b.reply(ctx, sender, "", command), nil)
		}
		for _, screen := range []string{"menu", "sub", "guide", "help", "ai", "invite", "credit", "credit:yes", "remind", "remind:1", "broadcast", "traffic", "extend", "nodes", "pending", "lang"} {
			a, err := b.pressMenu(ctx, sender, screen)
			check(screen, a, err)
		}
	}
	for _, choice := range []string{"wait", "switch"} {
		a, err := b.pressPin(ctx, userID, choice+":ref")
		check(choice, a, err)
	}
	if err := b.PromptPinOutage(ctx, userID, "n1", "ref"); err != nil {
		t.Error(err)
	}
	b.NotifyAdminsPending(ctx, backend.pending[0])
	for _, call := range calls.calls {
		if cyrillic.MatchString(call) {
			t.Errorf("a message is not English: %s", call)
		}
	}
}

func TestApprovals(t *testing.T) {
	backend := newLanguageBackend()
	id := "00000000-0000-4000-8000-000000000001"
	for range 12 {
		backend.pending = append(backend.pending, PendingApproval{
			Kind: KindFreeRequest, ID: id, Username: "@bob", AmountText: "2.00 EUR", Note: strings.Repeat("я", 500), CreatedAt: time.Now()})
	}
	b, calls := newRecordedBot(t, backend)
	ctx := context.Background()
	if got := buttons(b.reply(ctx, adminID, "", "/menu")); !slices.Contains(got, "m:pending") {
		t.Errorf("the admin menu lacks the button: %v", got)
	}
	list := b.reply(ctx, adminID, "", "/pending")
	if got := buttons(list); len(got) != 2*maxPendingItems+2 || got[0] != "pay:ok:free_request:"+id || got[1] != "pay:no:free_request:"+id ||
		len([]rune(list.text)) > 4096 || !strings.Contains(list.text, "ещё 2") {
		t.Errorf("unexpected list: %v\n%s", got, list.text)
	}
	b.NotifyAdminsPending(ctx, backend.pending[0])
	if got := calls.calls; len(got) != 1 || !strings.HasPrefix(got[0], "sendMessage 1 ") || !strings.Contains(got[0], "депозит") || !strings.Contains(got[0], "2.00 EUR") {
		t.Errorf("unexpected notice: %q", got)
	}

	press := func(sender int, data string) []string {
		calls.calls = nil
		b.press(ctx, &callback{ID: "q", From: person{ID: int64(sender)}, Data: data, Message: privateMessage(sender)})
		return calls.calls
	}
	for _, screen := range []string{"pay:ok:payment:1", "m:pending"} {
		if got := press(userID, screen); len(backend.decided) != 0 || !strings.Contains(got[len(got)-1], "только администраторам") {
			t.Errorf("%s is open to everybody: %q", screen, got)
		}
	}
	got := press(adminID, "pay:ok:payment:"+id)
	if !slices.Equal(backend.decided, []string{"ok 1 payment " + id}) || len(got) != 3 || got[0] != "sendMessage 42 for the client" ||
		got[2] != "editMessageText 1 ✅ Подтверждено: alice – 5.00 EUR" {
		t.Errorf("approval: %q, %q", backend.decided, got)
	}
	if got := press(adminID, "pay:no:free_request:"+id); backend.decided[1] != "no 1 free_request "+id || !strings.Contains(got[2], "Отклонено") {
		t.Errorf("rejection: %q", got)
	}
	// The second press, or that of another admin: nobody is told again.
	backend.decision = UserError("already")
	if got := press(adminID, "pay:ok:payment:"+id); len(got) != 2 || got[1] != "editMessageText 1 already" {
		t.Errorf("second press: %q", got)
	}
	for _, data := range []string{"pay:maybe:payment:1", "pay:ok:other:1", "pay:ok:payment:", "pay:"} {
		if press(adminID, data); len(backend.decided) != 2 {
			t.Errorf("%s was accepted", data)
		}
	}
}

func privateMessage(chat int) *callbackMessage {
	m := &callbackMessage{ID: 9}
	m.Chat.ID, m.Chat.Type = int64(chat), "private"
	return m
}
