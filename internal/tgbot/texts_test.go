package tgbot

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"
)

// groupBackend has one client group; the fakeBackend alone has none.
type groupBackend struct{ *fakeBackend }

func (groupBackend) BroadcastGroups(context.Context) ([]Group, error) {
	return []Group{{ID: "g", Name: "VIP", Members: 2}}, nil
}

func (groupBackend) Invite(context.Context, int64) (string, time.Time, error) {
	return "CODE", time.Date(2030, 1, 2, 3, 4, 0, 0, time.UTC), nil
}

// TestTextsAreRussian walks through the screens and fails on a leftover English sentence, which
// shows as two lower-case Latin words in a row. Examples of commands, which start with a slash,
// are fine.
func TestTextsAreRussian(t *testing.T) {
	english, russian := regexp.MustCompile(`(^|[^/a-z])[a-z]{2,} [a-z]{2,}`), regexp.MustCompile(`\p{Cyrillic}`)
	check := func(name string, a answer) {
		t.Helper()
		texts := []string{a.text}
		for _, row := range a.keys {
			for _, key := range row {
				texts = append(texts, key.Text)
			}
		}
		for _, text := range texts {
			if english.MatchString(text) || !russian.MatchString(text) && !strings.Contains(text, "VIP") {
				t.Errorf("%s is not Russian: %q", name, text)
			}
		}
	}
	backend := groupBackend{&fakeBackend{accounts: map[int64]Account{userID: {Username: "tg", Status: "active"}}}}
	b, err := New(Options{Token: testToken, AdminIDs: []int64{adminID}, Backend: backend})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, command := range []string{"/help", "/status", "/credit", "/invite", "/remind", "/remind 3", "/remind 0", "/cancel", "/extend a 1", "/broadcast"} {
		check(command, b.reply(ctx, userID, "", command))
	}
	for _, command := range []string{"/extend", "/extend bob x", "/broadcast"} {
		check(command+" of an admin", b.reply(ctx, adminID, "", command))
	}
	for _, action := range []string{"next", "t0", "next"} {
		a, err := b.pressBroadcast(ctx, adminID, "1:"+action)
		if err != nil {
			t.Fatal(err)
		}
		check("broadcast "+action, a)
	}
	for _, text := range []string{"", "Привет"} {
		a, ok := b.compose(adminID, text)
		if !ok {
			t.Fatal("the text was not taken")
		}
		check("composed", a)
	}
	check("outage", pinQuestion(TextsFor("ru"), "n1", "ref"))
	for _, choice := range []string{"wait", "switch"} {
		a, err := b.pressPin(ctx, userID, choice+":ref")
		if err != nil {
			t.Fatal(err)
		}
		check(choice, a)
	}
}
