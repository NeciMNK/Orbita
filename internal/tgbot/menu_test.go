package tgbot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/png"
	"io"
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
	user := []string{"m:sub", "m:guide", "m:ai", "m:invite", "m:credit", "m:remind", "m:menu", "m:help"}
	exempt := []string{"m:sub", "m:guide", "m:ai", "m:invite", "m:menu", "m:help"}
	admin := []string{"m:broadcast", "m:traffic", "m:extend", "m:nodes"}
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

func TestHomeCard(t *testing.T) {
	now := time.Date(2030, 1, 2, 3, 4, 0, 0, time.UTC)
	later, earlier := now.Add(time.Hour), now.Add(-time.Hour)
	for _, tt := range []struct {
		name    string
		account Account
		want    string
	}{
		{"paid", Account{Status: "active", ExpireAt: &later, TrafficUsedBytes: 1 << 30, TrafficLimitBytes: 5 << 30},
			"Статус: 🟢 активна\nТрафик: 1 GiB из 5 GiB\nСрок: до 2030-01-02 04:04 UTC"},
		{"perpetual", Account{Status: "active"}, "Статус: 🟢 активна\nТрафик: 0 B, без ограничений\nСрок: бессрочно"},
		{"grace period", Account{Status: "active", ExpireAt: &earlier}, "Статус: 🟡 льготный период"},
		{"grace period without payments", Account{Status: "active", ExpireAt: &earlier, HideBilling: true}, "Статус: 🟢 активна"},
		{"free plan", Account{Status: "active", FreePlan: true}, "Статус: 🆓 бесплатный тариф"},
		{"expired free plan", Account{Status: "expired", FreePlan: true, ExpireAt: &earlier}, "Статус: 🔴 истекла"},
	} {
		tt.account.Username = "tg"
		if got := homeCard(&russian, tt.account, now); !strings.HasPrefix(got, "👤 tg\n"+tt.want) {
			t.Errorf("%s: got %s", tt.name, got)
		}
	}
}

// TestHomeScreen checks that the home screen is a summary: no link and no list of servers.
func TestHomeScreen(t *testing.T) {
	backend := &fakeBackend{
		accounts: map[int64]Account{userID: {Username: "tg", Status: "active", SubscriptionURL: "https://sub.example.com/sub/token"}},
		exits:    []AIExit{{Ref: "aa", Name: "server-one", Online: true}},
	}
	b, ctx := newMenuBot(t, backend, ""), context.Background()
	for _, tt := range []struct {
		command string
		lines   int
	}{{"/start", 5}, {"/menu", 3}} {
		got := b.reply(ctx, userID, "", tt.command).text
		if strings.Count(got, "\n") != tt.lines || strings.Contains(got, "server-one") || strings.Contains(got, "https://") {
			t.Errorf("%s is no compact summary: %s", tt.command, got)
		}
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
	for _, data := range []string{"sub", "qr"} { // "qr" is a button of older versions
		sub := press(userID, data)
		if link := "https://sub.example.com/sub/token"; sub.code != link || !strings.Contains(sub.text, link) || sub.photo == nil {
			t.Errorf("%s: no QR code with a link to copy: %q, %q", data, sub.text, sub.code)
		}
		if !strings.Contains(sub.text, "«Как подключить»") {
			t.Errorf("%s does not lead to the guide: %s", data, sub.text)
		}
		if len(sub.keys) != 1 || !slices.Equal(sub.keys[0], []button{{"⬅️ Назад", "m:close_qr"}}) {
			t.Errorf("%s: unexpected buttons %+v", data, sub.keys)
		}
	}
	if got := press(userID, "close_qr"); !got.deleteMsg {
		t.Errorf("the QR code stays: %+v", got)
	}
	// A link that does not fit into the QR code is still shown.
	long := "https://sub.example.com/sub/" + strings.Repeat("a", 200)
	backend.accounts[44] = Account{Status: "active", SubscriptionURL: long}
	if got := press(44, "sub"); got.photo != nil || got.code != long || !slices.Equal(buttons(got), []string{"m:menu"}) {
		t.Errorf("unexpected answer for a long link: %+v", got)
	}
	guide := press(userID, "guide")
	for _, part := range []string{"iPhone", "Android", "Windows", "macOS", "Happ", "v2rayTUN", "Hiddify", "Clash Verge", "\n1. ", "\n2. ", "\n3. "} {
		if !strings.Contains(guide.text, part) {
			t.Errorf("the guide lacks %q", part)
		}
	}
	if !slices.Equal(buttons(guide), []string{"m:sub", "m:menu"}) || strings.Contains(guide.text, "sub.example.com") {
		t.Errorf("unexpected guide: %+v", guide)
	}
	if _, err := b.pressMenu(ctx, 99, "guide"); err == nil {
		t.Error("a stranger got the guide")
	}
	// Telegram counts UTF-16 units: the emoji has two and the letter one.
	entities, _ := json.Marshal(answer{text: "🔗я link", code: "link"}.params(1)["entities"])
	if string(entities) != `[{"length":4,"offset":4,"type":"code"}]` {
		t.Errorf("unexpected entities: %s", entities)
	}
	for _, screen := range []string{"sub", "qr"} {
		if _, err := b.pressMenu(ctx, 43, screen); err == nil {
			t.Errorf("%s without a link was accepted", screen)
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
	// After a refusal the list stays, so that another server is one tap away.
	got, err = b.pressExit(ctx, userID, "gone")
	if err != nil || !strings.HasPrefix(got.text, "not available\n\n") || !slices.Equal(buttons(got), []string{"ai:aa", "ai:bb", "ai:", "m:menu"}) ||
		backend.exit != "aa" || !strings.HasPrefix(got.keys[0][0].Text, "✅") {
		t.Errorf("unexpected screen after a refusal: %+v (%v)", got, err)
	}
	if _, err := b.pressExit(ctx, userID, "broken"); err == nil || !strings.Contains(err.Error(), "internal detail") {
		t.Errorf("an internal error was turned into a screen: %v", err)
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
	if out, ok := b.takeExtend(ctx, adminID, "bob x"); !ok || backend.extended != "" || !strings.Contains(out.text, "Число дней") {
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
	var photo []byte
	var deleted []int64
	confirmed, photoFails := 0, false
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
		case strings.HasSuffix(r.URL.Path, "/sendPhoto"):
			file, _, err := r.FormFile("photo")
			if err != nil || r.FormValue("chat_id") != fmt.Sprint(userID) || r.FormValue("caption") == "" {
				t.Errorf("unexpected photo: %v, %v", r.Form, err)
				return
			}
			if photo, err = io.ReadAll(file); err != nil {
				t.Error(err)
			}
			// The caption marks the link, so that a tap copies it. All texts here are in the BMP, where
			// one rune is one UTF-16 unit.
			var entities []struct {
				Type           string
				Offset, Length int
			}
			caption := []rune(r.FormValue("caption"))
			if err := json.Unmarshal([]byte(r.FormValue("caption_entities")), &entities); err != nil || len(entities) != 1 || entities[0].Type != "code" ||
				string(caption[entities[0].Offset:][:entities[0].Length]) != "https://sub.example.com/sub/token" {
				t.Errorf("unexpected caption entities: %+v, %v", entities, err)
			}
			if markup := r.FormValue("reply_markup"); !strings.Contains(markup, "⬅️ Назад") || !strings.Contains(markup, "m:close_qr") {
				t.Errorf("unexpected buttons: %s", markup)
			}
			if photoFails {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		case strings.HasSuffix(r.URL.Path, "/deleteMessage"):
			var req struct {
				MessageID int64 `json:"message_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			deleted = append(deleted, req.MessageID)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		fmt.Fprint(w, `{"ok":true,"result":true}`)
	}))
	defer server.Close()
	backend := &fakeBackend{accounts: map[int64]Account{userID: {Status: "active", SubscriptionURL: "https://sub.example.com/sub/token"}}}
	b := newMenuBot(t, backend, server.URL)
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
	// A refusal keeps the screen and the way back.
	if !strings.HasPrefix(edits[1].Text, "not available\n\n") || len(edits[1].Markup.Keys) != 1 {
		t.Errorf("unexpected refusal: %+v", edits[1])
	}

	// Refreshing edits the same message with the current numbers.
	account := backend.accounts[userID]
	account.TrafficUsedBytes = 3 << 30
	backend.accounts[userID] = account
	press("m:menu")
	if last := edits[len(edits)-1]; len(edits) != 3 || last.MessageID != 9 || !strings.Contains(last.Text, "3 GiB") {
		t.Errorf("the home screen was not refreshed: %+v", last)
	}

	// The QR code is a new message; the home screen stays.
	press("m:sub")
	if image, err := png.Decode(bytes.NewReader(photo)); err != nil || image.Bounds().Dx() != image.Bounds().Dy() || len(edits) != 3 || confirmed != 4 {
		t.Errorf("unexpected QR code: %v, %d edits, %d confirmed", err, len(edits), confirmed)
	}
	photoFails = true
	press("m:qr")
	if len(edits) != 4 || !strings.Contains(edits[3].Text, "пошло не так") || len(edits[3].Markup.Keys) != 1 ||
		!strings.Contains(edits[3].Text, "https://sub.example.com/sub/token") {
		t.Errorf("a failed upload is not reported, or hides the link: %+v", edits)
	}
	if press("m:close_qr"); !slices.Equal(deleted, []int64{9}) || len(edits) != 4 {
		t.Errorf("the photo was not deleted: %v", deleted)
	}
	if !unchanged(&apiError{status: 400, description: "Bad Request: message is not modified: ..."}) || unchanged(&apiError{status: 400}) {
		t.Error("unchanged messages are not recognized")
	}
}
