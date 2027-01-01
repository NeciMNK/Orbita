package tgbot

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func newMenuBot(t *testing.T, backend *fakeBackend, baseURL string) *Bot {
	t.Helper()
	b, err := New(Options{Token: testToken, AdminIDs: []int64{adminID}, Backend: backend, baseURL: baseURL})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// buttons returns the data of all buttons.
func buttons(a answer) []string {
	var out []string
	for _, row := range a.keys {
		for _, key := range row {
			if len(key.Data) > 64 {
				panic("Telegram refuses the button " + key.Data)
			}
			out = append(out, key.Data)
		}
	}
	return out
}

func TestMenuKeys(t *testing.T) {
	backend := &fakeBackend{accounts: map[int64]Account{
		userID: {Status: "active"}, 43: {Status: "active", HideBilling: true}, 44: {Status: "active"},
	}}
	b, ctx := newMenuBot(t, backend, ""), context.Background()
	user := []string{"m:sub", "m:ai", "m:credit", "m:remind", "m:invite", "m:help"}
	exempt := []string{"m:sub", "m:ai", "m:invite", "m:help"}
	admin := []string{"m:broadcast", "m:extend", "m:nodes"}
	for _, tt := range []struct {
		sender int64
		want   []string
	}{{userID, user}, {43, exempt}, {adminID, admin}} {
		if got := buttons(b.reply(ctx, tt.sender, "", "/menu")); !slices.Equal(got, tt.want) {
			t.Errorf("/menu of %d: got %v, want %v", tt.sender, got, tt.want)
		}
	}
	if got := buttons(b.reply(ctx, userID, "", "/start")); !slices.Equal(got, user) {
		t.Errorf("/start: got %v", got)
	}
	if got := b.reply(ctx, 99, "", "/menu"); got.text != "no account" || len(got.keys) != 0 {
		t.Errorf("a stranger: %+v", got)
	}
	backend.accounts[adminID] = Account{Status: "active"}
	if got := buttons(b.reply(ctx, adminID, "", "/menu")); !slices.Equal(got, slices.Concat(user, admin)) {
		t.Errorf("an admin with an account: %v", got)
	}
}

func TestMenuScreens(t *testing.T) {
	expires := time.Date(2030, 1, 2, 3, 4, 0, 0, time.UTC)
	backend := &fakeBackend{
		accounts: map[int64]Account{
			userID: {
				Username: "tg", Status: "active", ExpireAt: &expires, TrafficLimitBytes: 5 << 30, TrafficUsedBytes: 1 << 30,
				SubscriptionURL: "https://sub.example.com/sub/token",
			},
			43: {Status: "active", HideBilling: true},
		},
		exits: []AIExit{{Ref: "aa", Name: "n1", CountryCode: "NL", Online: true}, {Ref: "bb", Name: "n2"}},
	}
	b, ctx := newMenuBot(t, backend, ""), context.Background()
	press := func(sender int64, data string) answer {
		t.Helper()
		out, err := b.pressMenu(ctx, sender, data)
		if err != nil {
			t.Fatalf("%s: %v", data, err)
		}
		return out
	}
	sub := press(userID, "sub")
	for _, part := range []string{"активна", "1 GiB из 5 GiB", "2030-01-02", "https://sub.example.com/sub/token"} {
		if !strings.Contains(sub.text, part) {
			t.Errorf("the subscription lacks %q: %s", part, sub.text)
		}
	}

	if got := press(userID, "ai"); !slices.Equal(buttons(got), []string{"ai:aa", "ai:bb", "ai:", "m:menu"}) ||
		got.keys[0][0].Text != "🇳🇱 n1" || !strings.HasPrefix(got.keys[2][0].Text, "✅") {
		t.Errorf("unexpected servers: %+v", got)
	}
	got, err := b.pressExit(ctx, userID, "aa")
	if err != nil || backend.exit != "aa" || !strings.HasPrefix(got.keys[0][0].Text, "✅") || strings.HasPrefix(got.keys[2][0].Text, "✅") {
		t.Errorf("the choice is not shown: %+v (%v)", got, err)
	}
	if _, err := b.pressExit(ctx, userID, ""); err != nil || backend.exit != "" {
		t.Errorf("the choice was not removed: %v", err)
	}

	// Credit is scarce, so the first press only asks.
	if press(userID, "credit"); backend.credited {
		t.Error("credit was taken without a confirmation")
	}
	if press(userID, "credit:yes"); !backend.credited {
		t.Error("no credit was taken")
	}
	press(userID, "remind")
	if press(userID, "remind:3"); backend.remind != 3 {
		t.Errorf("reminder: got %d", backend.remind)
	}
	for _, data := range []string{"credit", "credit:yes", "remind", "remind:3"} { // buttons from before
		if _, err := b.pressMenu(ctx, 43, data); err == nil {
			t.Errorf("%s is open to a user who does not pay", data)
		}
	}
	if text := press(43, "help").text; strings.Contains(text, "/credit") {
		t.Errorf("the help mentions payments: %s", text)
	}
	if _, err := b.pressMenu(ctx, userID, "nonsense"); err == nil {
		t.Error("an unknown button was accepted")
	}
}

func TestMenuAdminScreens(t *testing.T) {
	backend := &fakeBackend{accounts: map[int64]Account{userID: {Status: "active"}}}
	b, ctx := newMenuBot(t, backend, ""), context.Background()
	for _, data := range []string{"broadcast", "extend", "nodes"} {
		if _, err := b.pressMenu(ctx, userID, data); err == nil {
			t.Errorf("%s is open to everybody", data)
		}
	}
	nodes, err := b.pressMenu(ctx, adminID, "nodes")
	if err != nil || !strings.Contains(nodes.text, "🟢 🇳🇱 n1 – 7 онлайн, CPU 12%") || !strings.Contains(nodes.text, "🔴 n2") {
		t.Errorf("unexpected nodes: %s (%v)", nodes.text, err)
	}

	if _, ok := b.takeExtend(ctx, adminID, "bob 7"); ok {
		t.Error("a text was taken without a question")
	}
	now := time.Now()
	b.now = func() time.Time { return now }
	ask := func() {
		t.Helper()
		if _, err := b.pressMenu(ctx, adminID, "extend"); err != nil {
			t.Fatal(err)
		}
	}
	ask()
	if out, ok := b.takeExtend(ctx, adminID, "bob x"); !ok || backend.extended != "" || !strings.Contains(out.text, "Days") {
		t.Errorf("a mistake: %+v", out)
	}
	if _, ok := b.takeExtend(ctx, adminID, "bob 7"); !ok || backend.extended != "1 bob 7" {
		t.Errorf("got %q", backend.extended)
	}
	if _, ok := b.takeExtend(ctx, adminID, "bob 7"); ok {
		t.Error("the next text extends again")
	}
	for name, end := range map[string]func(){
		"/cancel":  func() { b.reply(ctx, adminID, "", "/cancel") },
		"the menu": func() { _, _ = b.pressMenu(ctx, adminID, "menu") },
		"the time": func() { now = now.Add(extendTTL + time.Second) },
	} {
		ask()
		end()
		if _, ok := b.takeExtend(ctx, adminID, "bob 7"); ok {
			t.Errorf("%s does not end the question", name)
		}
	}
}

// TestMenuButtonsOverTelegram covers the way of a pressed button through the Bot API.
func TestMenuButtonsOverTelegram(t *testing.T) {
	type edit struct {
		Text      string `json:"text"`
		MessageID int64  `json:"message_id"`
		Markup    struct {
			Keys [][]button `json:"inline_keyboard"`
		} `json:"reply_markup"`
	}
	var edits []edit
	confirmed := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/answerCallbackQuery"):
			confirmed++
		case strings.HasSuffix(r.URL.Path, "/editMessageText"):
			var e edit
			if err := json.NewDecoder(r.Body).Decode(&e); err != nil {
				t.Error(err)
			}
			edits = append(edits, e)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		fmt.Fprint(w, `{"ok":true,"result":true}`)
	}))
	defer server.Close()
	b := newMenuBot(t, &fakeBackend{accounts: map[int64]Account{userID: {Status: "active"}}}, server.URL)
	press := func(data string) {
		var u update
		if err := json.Unmarshal([]byte(fmt.Sprintf(
			`{"callback_query":{"id":"q","from":{"id":%d},"message":{"message_id":9,"chat":{"id":%d,"type":"private"}},"data":%q}}`,
			userID, userID, data)), &u); err != nil {
			t.Fatal(err)
		}
		b.handle(context.Background(), u)
	}
	press("m:menu")
	press("ai:gone")
	if confirmed != 2 || len(edits) != 2 || edits[0].MessageID != 9 || len(edits[0].Markup.Keys) == 0 {
		t.Fatalf("%d confirmed, edits %+v", confirmed, edits)
	}
	// A refusal keeps the way back.
	if edits[1].Text != "not available" || len(edits[1].Markup.Keys) != 1 {
		t.Errorf("unexpected refusal: %+v", edits[1])
	}
	if !unchanged(&apiError{status: 400, description: "Bad Request: message is not modified: ..."}) || unchanged(&apiError{status: 400}) {
		t.Error("unchanged messages are not recognized")
	}
}
