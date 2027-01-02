package importer

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Version is the bundle format that this package reads.
const Version = 1

const (
	maxUsernameLength = 64
	maxGraceDays      = 3650
)

// ErrInvalidBundle is returned for a document that is not a bundle at all. Problems of
// single users are reported in the Report instead.
var ErrInvalidBundle = errors.New("invalid import bundle")

var (
	uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
	// tokenPattern equals the check of the subscription server. A token that it refuses
	// would be imported and then answer 404. The minimum of 16 characters admits the links
	// of older installations, so that their users need no new subscription. Tokens that the
	// panel creates itself are longer and always hold at least 128 bits.
	tokenPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)
)

// Bundle is the import document.
type Bundle struct {
	Version int    `json:"version"`
	Users   []User `json:"users"`
}

// User is an account in a bundle. VLESSUUID and SubToken are credentials, never log
// them.
type User struct {
	Username          string     `json:"username"`
	VLESSUUID         string     `json:"vless_uuid"`
	SubToken          string     `json:"sub_token"`
	Status            string     `json:"status"`    // empty means active
	ExpireAt          *time.Time `json:"expire_at"` // nil means never
	TrafficLimitBytes int64      `json:"traffic_limit_bytes"`
	TrafficUsedBytes  int64      `json:"traffic_used_bytes"`
	FreePlan          bool       `json:"is_free_plan"`
	Trusted           bool       `json:"is_trusted"`
	Friend            bool       `json:"is_friend"`
	NonPaying         bool       `json:"is_non_paying"`
	GraceDays         int        `json:"grace_days"`
	TelegramID        int64      `json:"telegram_id"` // 0 means unknown
}

// Decode reads a bundle. Unknown fields are refused: a misspelled "expire_at" would
// otherwise silently create a user who never expires.
func Decode(r io.Reader) (Bundle, error) {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	var b Bundle
	if err := dec.Decode(&b); err != nil {
		return Bundle{}, fmt.Errorf("%w: %w", ErrInvalidBundle, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Bundle{}, fmt.Errorf("%w: unexpected data after the document", ErrInvalidBundle)
	}
	return b, nil
}

// validate returns the reason why a user cannot be imported, or "".
func (u User) validate() string {
	switch {
	case u.Username == "" || !utf8.ValidString(u.Username) || utf8.RuneCountInString(u.Username) > maxUsernameLength ||
		strings.TrimSpace(u.Username) != u.Username || strings.ContainsAny(u.Username, "<>") ||
		strings.ContainsFunc(u.Username, func(r rune) bool { return !unicode.IsPrint(r) }):
		return fmt.Sprintf("username must be 1-%d printable characters without surrounding spaces, < or >", maxUsernameLength)
	case !uuidPattern.MatchString(u.VLESSUUID):
		return "vless_uuid is not a UUID"
	case !tokenPattern.MatchString(u.SubToken):
		return "sub_token must have 16-128 characters of A-Z, a-z, 0-9, - and _"
	case !slices.Contains([]string{"active", "disabled", "expired", "limited"}, u.Status):
		return "status must be active, disabled, expired or limited"
	case u.ExpireAt != nil && (u.ExpireAt.UTC().Year() < 1970 || u.ExpireAt.UTC().Year() > 9999):
		return "expire_at is out of range" // for example a zero date that means "never" elsewhere
	case u.TrafficLimitBytes < 0 || u.TrafficUsedBytes < 0:
		return "traffic values must not be negative"
	case u.GraceDays < 0 || u.GraceDays > maxGraceDays:
		return fmt.Sprintf("grace_days must be between 0 and %d", maxGraceDays)
	case u.TelegramID < 0:
		return "telegram_id must be the ID of a person"
	}
	return ""
}

// Target is the place that users are imported into. Run calls it from one goroutine; the
// implementation must keep others from changing the users until Run returns.
type Target interface {
	// Find returns every user who shares the username, the VLESS UUID in any letter
	// case, the token or the Telegram ID (unless it is 0) with u.
	Find(u User) []User
	// Preview returns the account that Insert would store, without storing it.
	Preview(u User) User
	// Insert stores a user. Run has made sure that Find returns nothing for it.
	Insert(u User)
	// Lookup returns the account behind a token in the way the subscription server
	// finds it.
	Lookup(subToken string) (User, bool)
}

// Mode selects whether Run changes anything.
type Mode string

// Modes.
const (
	ModeDryRun Mode = "dry_run"
	ModeApply  Mode = "apply"
)

// Outcome is the result for one user.
type Outcome string

// Outcomes. Only OutcomeCreate changes the target.
const (
	OutcomeCreate Outcome = "create"
	// OutcomeExists means that the same user is there already, so an import can be
	// repeated after an interruption. The stored user is newer and is not overwritten.
	OutcomeExists Outcome = "exists"
	// OutcomeConflict means that another user has some of the identifiers. Importing
	// would hand one person the access of another.
	OutcomeConflict Outcome = "conflict"
	OutcomeInvalid  Outcome = "invalid"
)

// Result describes one user of the bundle. It contains no credentials.
type Result struct {
	Index    int     `json:"index"` // position in the bundle, from 0
	Username string  `json:"username"`
	Outcome  Outcome `json:"outcome"`
	Reason   string  `json:"reason"` // for conflict and invalid
	// ParityOK is true if the subscription server sees the same account as in the
	// bundle. It is false for users who are not imported.
	ParityOK bool `json:"parity_ok"`
	// Differences names the fields that differ from the bundle.
	Differences []string `json:"differences"`
}

// Report is the result of Run.
type Report struct {
	Mode      Mode     `json:"mode"`
	Total     int      `json:"total"`
	Created   int      `json:"created"` // in a dry run: would be created
	Existing  int      `json:"existing"`
	Conflicts int      `json:"conflicts"`
	Invalid   int      `json:"invalid"`
	ParityOK  bool     `json:"parity_ok"` // true if it holds for every user of the bundle
	Results   []Result `json:"results"`   // in the order of the bundle
}

// Run imports the bundle into the target, or only predicts the result in ModeDryRun. A
// user who cannot be imported does not stop the others.
func Run(target Target, b Bundle, mode Mode) (Report, error) {
	if mode != ModeDryRun && mode != ModeApply {
		return Report{}, fmt.Errorf("unknown import mode %q", mode)
	}
	if b.Version != Version {
		return Report{}, fmt.Errorf("%w: version must be %d", ErrInvalidBundle, Version)
	}
	if len(b.Users) == 0 {
		return Report{}, fmt.Errorf("%w: users must not be empty", ErrInvalidBundle)
	}
	report := Report{Mode: mode, Total: len(b.Users), ParityOK: true, Results: make([]Result, 0, len(b.Users))}
	planned := newIndex()
	for i, u := range b.Users {
		if u.Status == "" {
			u.Status = "active"
		}
		result := Result{Index: i, Username: u.Username, Differences: []string{}}
		seen, reason := User{}, u.validate()
		if reason != "" {
			result.Outcome = OutcomeInvalid
		} else {
			// Duplicates within the bundle count like those in the target. The index is
			// needed for the dry run, in which earlier users are not in the target.
			seen, result.Outcome, reason = classify(u, append(target.Find(u), planned.find(u)...))
		}
		result.Reason = reason

		switch result.Outcome {
		case OutcomeCreate:
			report.Created++
			seen = target.Preview(u)
			if mode == ModeApply {
				target.Insert(u)
				// Not the inserted value but what a client would get, or the check would
				// prove nothing.
				seen, _ = target.Lookup(u.SubToken)
			}
			planned.add(u)
		case OutcomeExists:
			report.Existing++
		case OutcomeConflict:
			report.Conflicts++
		case OutcomeInvalid:
			report.Invalid++
			result.Username = strings.ToValidUTF8(result.Username, "")
		}
		if result.Outcome == OutcomeCreate || result.Outcome == OutcomeExists {
			result.Differences = differences(u, seen, result.Outcome == OutcomeCreate)
			result.ParityOK = len(result.Differences) == 0
		}
		report.ParityOK = report.ParityOK && result.ParityOK
		report.Results = append(report.Results, result)
	}
	return report, nil
}

// classify compares a valid user with those who share an identifier.
func classify(u User, matches []User) (same User, outcome Outcome, reason string) {
	outcome = OutcomeCreate
	for _, m := range matches {
		if m.Username == u.Username && strings.EqualFold(m.VLESSUUID, u.VLESSUUID) && m.SubToken == u.SubToken {
			if outcome == OutcomeCreate {
				same, outcome = m, OutcomeExists
			}
			continue
		}
		var shared []string
		if m.Username == u.Username {
			shared = append(shared, "username")
		}
		if strings.EqualFold(m.VLESSUUID, u.VLESSUUID) {
			shared = append(shared, "vless_uuid")
		}
		if m.SubToken == u.SubToken {
			shared = append(shared, "sub_token")
		}
		if u.TelegramID != 0 && m.TelegramID == u.TelegramID {
			shared = append(shared, "telegram_id")
		}
		return User{}, OutcomeConflict, "another user has the same " + strings.Join(shared, " and ")
	}
	return same, outcome, ""
}

// differences names the fields in which the account behind the subscription differs from
// the bundle. Status and used traffic are compared for new users only: those of an
// existing user change all the time.
func differences(want, got User, created bool) []string {
	out := []string{}
	check := func(field string, equal bool) {
		if !equal {
			out = append(out, field)
		}
	}
	check("vless_uuid", got.VLESSUUID == want.VLESSUUID) // verbatim, including the letter case
	check("sub_token", got.SubToken == want.SubToken)
	check("expire_at", (got.ExpireAt == nil) == (want.ExpireAt == nil) &&
		(got.ExpireAt == nil || got.ExpireAt.Equal(*want.ExpireAt)))
	check("traffic_limit_bytes", got.TrafficLimitBytes == want.TrafficLimitBytes)
	check("is_free_plan", got.FreePlan == want.FreePlan)
	check("is_trusted", got.Trusted == want.Trusted)
	check("is_friend", got.Friend == want.Friend)
	check("is_non_paying", got.NonPaying == want.NonPaying)
	check("grace_days", got.GraceDays == want.GraceDays)
	if created {
		check("status", got.Status == want.Status)
		check("traffic_used_bytes", got.TrafficUsedBytes == want.TrafficUsedBytes)
		check("telegram_id", got.TelegramID == want.TelegramID)
	}
	return out
}

// index finds the users of the bundle that were accepted so far by any identifier.
type index struct {
	byName, byUUID, byToken map[string]User
	byTelegram              map[int64]User
}

func newIndex() index {
	return index{map[string]User{}, map[string]User{}, map[string]User{}, map[int64]User{}}
}

func (x index) add(u User) {
	x.byName[u.Username] = u
	x.byUUID[strings.ToLower(u.VLESSUUID)] = u
	x.byToken[u.SubToken] = u
	if u.TelegramID != 0 {
		x.byTelegram[u.TelegramID] = u
	}
}

func (x index) find(u User) []User {
	var out []User
	for _, lookup := range []func() (User, bool){
		func() (User, bool) { m, ok := x.byName[u.Username]; return m, ok },
		func() (User, bool) { m, ok := x.byUUID[strings.ToLower(u.VLESSUUID)]; return m, ok },
		func() (User, bool) { m, ok := x.byToken[u.SubToken]; return m, ok },
		func() (User, bool) { m, ok := x.byTelegram[u.TelegramID]; return m, ok },
	} {
		if m, ok := lookup(); ok {
			out = append(out, m)
		}
	}
	return out
}
