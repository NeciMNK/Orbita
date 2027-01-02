package billing

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// CreditDays is the length of a "pay later" extension.
	CreditDays = 3
	// CreditCooldown is the time a user must wait between two credits.
	CreditCooldown = 30 * 24 * time.Hour

	// MaxAmountCents bounds prices and entries. It keeps sums far away from an int64
	// overflow and is an exact number in JavaScript.
	MaxAmountCents = 100_000_000_000

	maxDurationDays = 3650
	maxNameLength   = 64
	maxNoteLength   = 500
)

// Errors returned by this package. Check them with errors.Is.
var (
	ErrInvalid        = errors.New("invalid")
	ErrNameTaken      = errors.New("plan name already exists")
	ErrPlanNotFound   = errors.New("plan not found")
	ErrCreditCooldown = errors.New("credit was already used within the last 30 days")
	ErrFreePlanUsed   = errors.New("the free plan was already issued to this Telegram account")
	// ErrDuplicateRef means that a payment with this external reference is already booked.
	ErrDuplicateRef = errors.New("a payment with this external_ref already exists")
)

// currencyPattern is the form of ISO 4217 codes. The list itself is not checked, so no
// currency or region is preferred.
var currencyPattern = regexp.MustCompile(`^[A-Z]{3}$`)

// Plan is a tariff that users can be given. It is the Plan schema of api/openapi.yaml.
type Plan struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	PriceCents        int64  `json:"price_cents"`
	Currency          string `json:"currency"`
	DurationDays      int    `json:"duration_days"`       // 0 means perpetual, for free plans only
	TrafficLimitBytes int64  `json:"traffic_limit_bytes"` // 0 means unlimited
	SpeedTierID       string `json:"speed_tier_id"`       // empty means no speed limit
	IsFreePlan        bool   `json:"is_free_plan"`
}

// Validate checks everything except the ID and whether the speed tier exists.
func (p Plan) Validate() error {
	switch {
	case !printable(p.Name) || p.Name == "" || strings.TrimSpace(p.Name) != p.Name || utf8.RuneCountInString(p.Name) > maxNameLength:
		return fmt.Errorf("%w: name must be 1-%d printable characters without surrounding spaces", ErrInvalid, maxNameLength)
	case p.PriceCents < 0 || p.PriceCents > MaxAmountCents:
		return fmt.Errorf("%w: price_cents must be between 0 and %d", ErrInvalid, int64(MaxAmountCents))
	case p.IsFreePlan && p.PriceCents != 0:
		return fmt.Errorf("%w: a free plan must have price_cents 0", ErrInvalid)
	case !currencyPattern.MatchString(p.Currency):
		return fmt.Errorf("%w: currency must be a three-letter upper-case code", ErrInvalid)
	case !p.IsFreePlan && (p.DurationDays < 1 || p.DurationDays > maxDurationDays):
		return fmt.Errorf("%w: duration_days must be between 1 and %d", ErrInvalid, maxDurationDays)
	case p.IsFreePlan && (p.DurationDays < 0 || p.DurationDays > maxDurationDays):
		return fmt.Errorf("%w: duration_days must be between 0 and %d", ErrInvalid, maxDurationDays)
	case p.TrafficLimitBytes < 0:
		return fmt.Errorf("%w: traffic_limit_bytes must not be negative", ErrInvalid)
	}
	return nil
}

// Kind tells whether money came in or went out.
type Kind string

// Ledger entry kinds.
const (
	KindIncome  Kind = "income"
	KindExpense Kind = "expense"
)

// LedgerEntry is one booking. It is the LedgerEntry schema of api/openapi.yaml.
type LedgerEntry struct {
	ID          string    `json:"id"`
	Kind        Kind      `json:"kind"`
	AmountCents int64     `json:"amount_cents"` // always positive, Kind gives the direction
	Currency    string    `json:"currency"`
	UserID      string    `json:"user_id"` // empty if no user is involved
	PlanID      string    `json:"plan_id"` // empty if no plan is involved
	Note        string    `json:"note"`
	CreatedAt   time.Time `json:"created_at"`
	// ExternalRef is the ID of a payment at its provider. At most one entry has it, so that a
	// provider can repeat a notification without crediting it twice.
	ExternalRef string `json:"external_ref,omitempty"`
	// TermDays is the extension that came with the payment.
	TermDays int `json:"term_days,omitempty"`
	// GrossAmountCents is what the user paid if the entry is a payment of a user. AmountCents is
	// then what arrived after the fees of the payment provider. 0 means that it is not known.
	GrossAmountCents int64 `json:"gross_amount_cents,omitempty"`
	// IsDeposit marks a verification deposit for the free plan, which buys no term by itself.
	IsDeposit bool `json:"is_deposit,omitempty"`
	// AppliedCreditCents is the credit that was added to this payment when its term was calculated.
	// It is no income: a deposit has an entry of its own, and a referral reward is a discount.
	AppliedCreditCents int64 `json:"applied_credit_cents,omitempty"`
}

// PaidCents returns what the payer paid, including fees.
func (e LedgerEntry) PaidCents() int64 {
	if e.GrossAmountCents > 0 {
		return e.GrossAmountCents
	}
	return e.AmountCents
}

// ValidCurrency reports whether a text has the form of a currency code.
func ValidCurrency(code string) bool { return currencyPattern.MatchString(code) }

// refPattern allows the IDs of all common providers, but no spaces or control characters.
var refPattern = regexp.MustCompile(`^[!-~]{1,128}$`)

// ValidRef reports whether a text can be an ExternalRef.
func ValidRef(ref string) bool { return refPattern.MatchString(ref) }

// Validate checks everything except the ID, the time and whether user and plan exist.
func (e LedgerEntry) Validate() error {
	switch {
	case e.Kind != KindIncome && e.Kind != KindExpense:
		return fmt.Errorf("%w: kind must be income or expense", ErrInvalid)
	case e.AmountCents < 1 || e.AmountCents > MaxAmountCents:
		return fmt.Errorf("%w: amount_cents must be between 1 and %d", ErrInvalid, int64(MaxAmountCents))
	case e.GrossAmountCents != 0 && (e.GrossAmountCents < e.AmountCents || e.GrossAmountCents > MaxAmountCents):
		return fmt.Errorf("%w: gross_amount_cents must be between amount_cents and %d", ErrInvalid, int64(MaxAmountCents))
	case !currencyPattern.MatchString(e.Currency):
		return fmt.Errorf("%w: currency must be a three-letter upper-case code", ErrInvalid)
	case !printable(e.Note) || utf8.RuneCountInString(e.Note) > maxNoteLength:
		return fmt.Errorf("%w: note must be at most %d printable characters", ErrInvalid, maxNoteLength)
	case e.ExternalRef != "" && !ValidRef(e.ExternalRef):
		return fmt.Errorf("%w: external_ref must be 1-128 printable ASCII characters without spaces", ErrInvalid)
	case e.AppliedCreditCents < 0 || e.AppliedCreditCents > MaxAmountCents:
		return fmt.Errorf("%w: applied_credit_cents must be between 0 and %d", ErrInvalid, int64(MaxAmountCents))
	case e.TermDays < 0 || e.TermDays > maxDurationDays:
		return fmt.Errorf("%w: term_days must be between 0 and %d", ErrInvalid, maxDurationDays)
	}
	return nil
}

func printable(text string) bool {
	return utf8.ValidString(text) && !strings.ContainsFunc(text, func(r rune) bool { return !unicode.IsPrint(r) })
}

// Total is the sum of all entries in one currency. Currencies are never added up,
// because that would need exchange rates.
type Total struct {
	Currency     string `json:"currency"`
	IncomeCents  int64  `json:"income_cents"`
	ExpenseCents int64  `json:"expense_cents"`
	NetCents     int64  `json:"net_cents"` // income minus expense
}

// Ledger holds plans, entries and server costs in memory. The zero value is ready to use. It
// is safe for concurrent use.
//
// Entries can only be added: accounts that can be rewritten prove nothing.
type Ledger struct {
	// mu guards the fields below. It is a leaf lock: no method calls other code while
	// holding it, so callers may hold their own lock.
	mu      sync.RWMutex
	plans   []Plan            // in creation order
	entries []LedgerEntry     // in the order of booking
	totals  map[string]Total  // by currency
	refs    map[string]int    // index in entries by ExternalRef
	servers []ServerCost      // in creation order; see servers.go
	hosters []HosterConnector // in creation order, with credentials; see hosters.go
}

// AddPlan stores a valid plan with a unique name. The caller assigns the ID.
func (l *Ledger) AddPlan(p Plan) error {
	if err := p.Validate(); err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if slices.ContainsFunc(l.plans, func(other Plan) bool { return other.Name == p.Name }) {
		return ErrNameTaken
	}
	l.plans = append(l.plans, p)
	return nil
}

// DeletePlan removes a plan and returns it. Entries keep its ID as history.
func (l *Ledger) DeletePlan(id string) (Plan, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	i := slices.IndexFunc(l.plans, func(p Plan) bool { return p.ID == id })
	if i < 0 {
		return Plan{}, ErrPlanNotFound
	}
	plan := l.plans[i]
	l.plans = slices.Delete(l.plans, i, i+1)
	return plan, nil
}

// ClearSpeedTier removes a deleted speed tier from all plans.
func (l *Ledger) ClearSpeedTier(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range l.plans {
		if l.plans[i].SpeedTierID == id {
			l.plans[i].SpeedTierID = ""
		}
	}
}

// Plans returns all plans in creation order. The result is never nil.
func (l *Ledger) Plans() []Plan {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return append([]Plan{}, l.plans...)
}

// Plan returns a plan by ID.
func (l *Ledger) Plan(id string) (Plan, bool) {
	return l.findPlan(func(p Plan) bool { return p.ID == id })
}

// FreePlan returns the plan for new free users: the oldest one marked as free.
func (l *Ledger) FreePlan() (Plan, bool) {
	return l.findPlan(func(p Plan) bool { return p.IsFreePlan })
}

func (l *Ledger) findPlan(match func(Plan) bool) (Plan, bool) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if i := slices.IndexFunc(l.plans, match); i >= 0 {
		return l.plans[i], true
	}
	return Plan{}, false
}

// EntryByRef returns the entry of an external payment.
func (l *Ledger) EntryByRef(ref string) (LedgerEntry, bool) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	i, ok := l.refs[ref]
	if !ok {
		return LedgerEntry{}, false
	}
	return l.entries[i], true
}

// AddEntry books a valid entry, or returns ErrDuplicateRef. The caller assigns the ID and the
// time.
func (l *Ledger) AddEntry(e LedgerEntry) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.addEntry(e)
}

// addEntry requires l.mu to be held. After an error nothing has changed.
func (l *Ledger) addEntry(e LedgerEntry) error {
	if err := e.Validate(); err != nil {
		return err
	}
	if e.ExternalRef != "" {
		if _, exists := l.refs[e.ExternalRef]; exists {
			return ErrDuplicateRef
		}
		if l.refs == nil {
			l.refs = make(map[string]int)
		}
		l.refs[e.ExternalRef] = len(l.entries)
	}
	if l.totals == nil {
		l.totals = make(map[string]Total)
	}
	total := l.totals[e.Currency]
	total.Currency = e.Currency
	if e.Kind == KindIncome {
		total.IncomeCents += e.AmountCents
	} else {
		total.ExpenseCents += e.AmountCents
	}
	total.NetCents = total.IncomeCents - total.ExpenseCents
	l.totals[e.Currency] = total
	l.entries = append(l.entries, e)
	return nil
}

// Summary returns up to limit entries, latest booking first, and the totals of all entries
// sorted by currency. Both come from the same moment and are never nil.
func (l *Ledger) Summary(limit int) ([]LedgerEntry, []Total) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	entries := append([]LedgerEntry{}, l.entries[max(0, len(l.entries)-limit):]...)
	slices.Reverse(entries)
	totals := make([]Total, 0, len(l.totals))
	for _, total := range l.totals {
		totals = append(totals, total)
	}
	slices.SortFunc(totals, func(a, b Total) int { return strings.Compare(a.Currency, b.Currency) })
	return entries, totals
}

// CreditPolicy allows each user one "pay later" extension per CreditCooldown. The zero
// value is ready to use. It is safe for concurrent use.
type CreditPolicy struct {
	mu   sync.Mutex           // guards last; a leaf lock like Ledger.mu
	last map[string]time.Time // by user ID
}

// Forget removes what is known about a deleted user.
func (p *CreditPolicy) Forget(userID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.last, userID)
}

// Grant records a credit for the user, or returns ErrCreditCooldown and the time at
// which the next one is possible. Checking and recording are one step, so two requests
// at the same moment cannot both succeed.
func (p *CreditPolicy) Grant(userID string, now time.Time) (next time.Time, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if last, ok := p.last[userID]; ok {
		if next = last.Add(CreditCooldown); now.Before(next) {
			return next, ErrCreditCooldown
		}
	}
	if p.last == nil {
		p.last = make(map[string]time.Time)
	}
	p.last[userID] = now
	return now.Add(CreditCooldown), nil
}

// FreePlanGuard remembers which Telegram accounts have received a free plan. The zero
// value is ready to use. It is safe for concurrent use.
//
// It is separate from the users on purpose: deleting or upgrading a user must not make
// the Telegram account eligible again.
type FreePlanGuard struct {
	mu   sync.Mutex // guards used; a leaf lock like Ledger.mu
	used map[int64]bool
}

// Used reports whether the Telegram ID has received a free plan.
func (g *FreePlanGuard) Used(telegramID int64) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.used[telegramID]
}

// Claim marks the Telegram ID as served, or returns ErrFreePlanUsed. There is no way
// back, so call it last, when nothing else can refuse the request.
func (g *FreePlanGuard) Claim(telegramID int64) error {
	if telegramID <= 0 {
		// Groups and channels have negative IDs. Accepting one would open a second way
		// to a free plan for the same person.
		return fmt.Errorf("%w: a free plan needs the Telegram ID of a person", ErrInvalid)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.used[telegramID] {
		return ErrFreePlanUsed
	}
	if g.used == nil {
		g.used = make(map[int64]bool)
	}
	g.used[telegramID] = true
	return nil
}
