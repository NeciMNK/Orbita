package importer

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

// memory is a Target backed by a slice.
type memory struct {
	users   []User
	corrupt bool // lowers the token on insertion, like a faulty store
}

func (m *memory) Find(u User) []User {
	var out []User
	for _, other := range m.users {
		if other.Username == u.Username || strings.EqualFold(other.VLESSUUID, u.VLESSUUID) || other.SubToken == u.SubToken ||
			(u.TelegramID != 0 && other.TelegramID == u.TelegramID) {
			out = append(out, other)
		}
	}
	return out
}

func (m *memory) Preview(u User) User { return u }

func (m *memory) Insert(u User) {
	if m.corrupt {
		u.SubToken = strings.ToLower(u.SubToken)
	}
	m.users = append(m.users, u)
}

func (m *memory) Lookup(token string) (User, bool) {
	for _, u := range m.users {
		if u.SubToken == token {
			return u, true
		}
	}
	return User{}, false
}

var expiry = time.Date(2030, 5, 1, 12, 30, 0, 0, time.UTC)

// alice uses upper-case letters, which a careless import would normalize.
var alice = User{
	Username: "alice", VLESSUUID: "AAAAAAAA-0000-4000-8000-00000000000A", SubToken: "Token_Of-Alice_0123456789",
	Status: "active", ExpireAt: &expiry, TrafficLimitBytes: 1 << 40, TrafficUsedBytes: 5,
	FreePlan: true, Trusted: true, Friend: true, NonPaying: true, GraceDays: 7, TelegramID: 42,
}

var bob = User{Username: "bob", VLESSUUID: "bbbbbbbb-0000-4000-8000-00000000000b", SubToken: "token-of-bob-0123456789", Status: "expired"}

func run(t *testing.T, target Target, mode Mode, users ...User) Report {
	t.Helper()
	report, err := Run(target, Bundle{Version: Version, Users: users}, mode)
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func TestImportPreservesUsersVerbatim(t *testing.T) {
	data, err := json.Marshal(Bundle{Version: Version, Users: []User{alice, bob}})
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := Decode(strings.NewReader(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	target := &memory{}
	dry, err := Run(target, bundle, ModeDryRun)
	if err != nil {
		t.Fatal(err)
	}
	if len(target.users) != 0 {
		t.Fatal("the dry run stored users")
	}
	applied, err := Run(target, bundle, ModeApply)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(target.users, []User{alice, bob}) {
		t.Errorf("got %+v", target.users)
	}
	if dry.Mode != ModeDryRun || applied.Mode != ModeApply || applied.Created != 2 || !applied.ParityOK {
		t.Errorf("unexpected reports: %+v, %+v", dry, applied)
	}
	dry.Mode = ModeApply
	if !reflect.DeepEqual(dry, applied) {
		t.Errorf("the dry run predicted %+v, got %+v", dry, applied)
	}

	again := run(t, target, ModeApply, alice, bob)
	if again.Existing != 2 || again.Created != 0 || !again.ParityOK || len(target.users) != 2 {
		t.Errorf("a repeated import is not harmless: %+v", again)
	}
}

func TestDuplicates(t *testing.T) {
	change := func(f func(*User)) User {
		u := User{
			Username: "carol", VLESSUUID: "cccccccc-0000-4000-8000-00000000000c",
			SubToken: "token-of-carol-0123456789", Status: "active", TelegramID: 7,
		}
		f(&u)
		return u
	}
	tests := []struct {
		name   string
		user   User
		want   Outcome
		reason string
	}{
		{"same user", alice, OutcomeExists, ""},
		{"username", change(func(u *User) { u.Username = alice.Username }), OutcomeConflict, "username"},
		{"UUID in other case", change(func(u *User) { u.VLESSUUID = strings.ToLower(alice.VLESSUUID) }), OutcomeConflict, "vless_uuid"},
		{"token", change(func(u *User) { u.SubToken = alice.SubToken }), OutcomeConflict, "sub_token"},
		{"Telegram ID", change(func(u *User) { u.TelegramID = alice.TelegramID }), OutcomeConflict, "telegram_id"},
		{"unrelated", change(func(*User) {}), OutcomeCreate, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, mode := range []Mode{ModeDryRun, ModeApply} {
				// Once against a stored user and once within the bundle.
				stored := run(t, &memory{users: []User{alice}}, mode, tt.user).Results[0]
				bundled := run(t, &memory{}, mode, alice, tt.user).Results[1]
				for _, got := range []Result{stored, bundled} {
					if got.Outcome != tt.want || !strings.Contains(got.Reason, tt.reason) || got.ParityOK == (tt.want == OutcomeConflict) {
						t.Errorf("%s: got %+v", mode, got)
					}
				}
			}
		})
	}
}

func TestExistingUserIsNotOverwritten(t *testing.T) {
	extended := alice
	later := expiry.AddDate(0, 1, 0)
	extended.ExpireAt = &later
	target := &memory{users: []User{extended}}
	report := run(t, target, ModeApply, alice)
	if got := report.Results[0]; got.Outcome != OutcomeExists || got.ParityOK || !reflect.DeepEqual(got.Differences, []string{"expire_at"}) {
		t.Errorf("got %+v", got)
	}
	if !target.users[0].ExpireAt.Equal(later) {
		t.Error("the import overwrote a newer expiry")
	}
}

func TestParityDetectsFaultyStore(t *testing.T) {
	report := run(t, &memory{corrupt: true}, ModeApply, alice)
	if report.ParityOK || report.Results[0].ParityOK {
		t.Errorf("a changed token was not noticed: %+v", report)
	}
}

func TestInvalidUsersDoNotStopOthers(t *testing.T) {
	users := []User{bob}
	for _, change := range []func(*User){
		func(u *User) { u.Username = " a" },
		func(u *User) { u.VLESSUUID = "x" },
		func(u *User) { u.SubToken = "short" },
		func(u *User) { u.SubToken = "with/slash/0123456789012345" },
		func(u *User) { u.Status = "gone" },
		func(u *User) { u.ExpireAt = &time.Time{} },
		func(u *User) { u.TrafficLimitBytes = -1 },
		func(u *User) { u.GraceDays = -1 },
		func(u *User) { u.TelegramID = -5 },
	} {
		u := alice
		change(&u)
		users = append(users, u)
	}
	target := &memory{}
	report := run(t, target, ModeApply, users...)
	if report.Created != 1 || report.Invalid != len(users)-1 || report.ParityOK || len(target.users) != 1 {
		t.Errorf("got %+v", report)
	}
}

// TestTokenLength covers both ends of the accepted range. Tokens of 16 characters come from
// older installations.
func TestTokenLength(t *testing.T) {
	for length, want := range map[int]int{15: 0, 16: 1, 22: 1, 128: 1, 129: 0} {
		u := alice
		u.SubToken = strings.Repeat("a", length)
		target := &memory{}
		if report := run(t, target, ModeApply, u); report.Created != want || report.Invalid != 1-want {
			t.Errorf("%d characters: got %+v", length, report)
		} else if want == 1 && target.users[0].SubToken != u.SubToken {
			t.Errorf("%d characters: the token was changed", length)
		}
	}
}

func TestRejectsBadBundles(t *testing.T) {
	for _, text := range []string{"", "[]", "{", `{"version":1,"users":[{"expires_at":null}]}`, `{"version":1}{}`} {
		if _, err := Decode(strings.NewReader(text)); !errors.Is(err, ErrInvalidBundle) {
			t.Errorf("%q: got %v", text, err)
		}
	}
	for _, b := range []Bundle{{Version: 2, Users: []User{alice}}, {Version: Version}} {
		if _, err := Run(&memory{}, b, ModeDryRun); !errors.Is(err, ErrInvalidBundle) {
			t.Errorf("%+v: got %v", b, err)
		}
	}
}
