package billing

// This file keeps the recurring costs of servers and domains. Paying for one books an expense in
// the same step, so the schedule and the ledger cannot disagree. A domain is a ServerCost of
// another kind, because its schedule, discounts and payments follow the same rules.

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// MaxTermMonths bounds a single payment to ten years, the longest registration of a domain.
	MaxTermMonths = 120

	// CostKindServer and CostKindDomain are the values of ServerCost.Kind.
	CostKindServer = "server"
	CostKindDomain = "domain"

	maxTermDiscounts = 12
	maxDiscountPct   = 99 // a payment of nothing cannot be booked
)

// ErrServerNotFound means that there is no server cost with the ID.
var ErrServerNotFound = errors.New("server not found")

// TermDiscount is the discount of a provider for paying several months at once.
type TermDiscount struct {
	MinMonths   int `json:"min_months"`
	DiscountPct int `json:"discount_pct"`
}

// ServerCost is a server or a domain that is paid regularly. It is the ServerCost schema of api/openapi.yaml.
// Dates have the form YYYY-MM-DD and no time zone.
type ServerCost struct {
	ID               string `json:"id"`
	Kind             string `json:"kind"` // CostKindServer or CostKindDomain; Normalize turns empty into server
	Name             string `json:"name"`
	NodeID           string `json:"node_id"`            // node that runs on the server; may be empty, always is for a domain
	MonthlyCostCents int64  `json:"monthly_cost_cents"` // without any discount
	Currency         string `json:"currency"`
	BillingDay       int    `json:"billing_day"` // 1-31; shorter months use their last day
	// NextPaymentDate is the first day that is not paid yet.
	NextPaymentDate string `json:"next_payment_date"`
	// PaidThrough is the last paid day; empty before the first payment.
	PaidThrough    string `json:"paid_through"`
	LastTermMonths int    `json:"last_term_months"` // 0 before the first payment
	// TermDiscounts are sorted by MinMonths, and a longer term never has a smaller discount.
	TermDiscounts []TermDiscount `json:"term_discounts"`
}

// ServerQuote is the price of one term of a server.
type ServerQuote struct {
	GrossCents  int64 `json:"gross_cents"` // without the discount
	DiscountPct int   `json:"discount_pct"`
	FinalCents  int64 `json:"final_cents"`
}

// ServerTotal is the sum of the monthly costs of all servers in one currency, without discounts.
type ServerTotal struct {
	Currency     string `json:"currency"`
	MonthlyCents int64  `json:"monthly_cents"`
}

// Normalize validates everything except the ID and whether the node exists. It sorts the
// discounts and fills in the next payment: the first billing day that is not before today.
func (c ServerCost) Normalize(now time.Time) (ServerCost, error) {
	// Clients and state files from before the kinds existed do not send one.
	c.Kind = cmp.Or(c.Kind, CostKindServer)
	if c.Kind == CostKindDomain {
		c.NodeID = "" // no node runs on a domain; also drops the link of a server that becomes one
	}
	switch {
	case c.Kind != CostKindServer && c.Kind != CostKindDomain:
		return c, fmt.Errorf("%w: kind must be server or domain", ErrInvalid)
	case !printable(c.Name) || c.Name == "" || strings.TrimSpace(c.Name) != c.Name || utf8.RuneCountInString(c.Name) > maxNameLength:
		return c, fmt.Errorf("%w: name must be 1-%d printable characters without surrounding spaces", ErrInvalid, maxNameLength)
	case c.MonthlyCostCents < 1 || c.MonthlyCostCents > MaxAmountCents:
		return c, fmt.Errorf("%w: monthly_cost_cents must be between 1 and %d", ErrInvalid, int64(MaxAmountCents))
	case !currencyPattern.MatchString(c.Currency):
		return c, fmt.Errorf("%w: currency must be a three-letter upper-case code", ErrInvalid)
	case c.BillingDay < 1 || c.BillingDay > 31:
		return c, fmt.Errorf("%w: billing_day must be between 1 and 31", ErrInvalid)
	case c.LastTermMonths < 0 || c.LastTermMonths > MaxTermMonths:
		return c, fmt.Errorf("%w: last_term_months must be between 0 and %d", ErrInvalid, MaxTermMonths)
	case len(c.TermDiscounts) > maxTermDiscounts:
		return c, fmt.Errorf("%w: at most %d term_discounts are allowed", ErrInvalid, maxTermDiscounts)
	}
	if c.PaidThrough != "" {
		if _, err := parseDate("paid_through", c.PaidThrough); err != nil {
			return c, err
		}
	}
	if c.NextPaymentDate == "" {
		today := dateOf(now)
		next := billingDate(today, 0, c.BillingDay)
		if next.Before(today) {
			next = billingDate(today, 1, c.BillingDay)
		}
		c.NextPaymentDate = next.Format(time.DateOnly)
	} else if _, err := parseDate("next_payment_date", c.NextPaymentDate); err != nil {
		return c, err
	}
	c.TermDiscounts = append([]TermDiscount{}, c.TermDiscounts...) // never null in JSON
	slices.SortFunc(c.TermDiscounts, func(a, b TermDiscount) int { return cmp.Compare(a.MinMonths, b.MinMonths) })
	for i, d := range c.TermDiscounts {
		switch {
		case d.MinMonths < 1 || d.MinMonths > MaxTermMonths:
			return c, fmt.Errorf("%w: min_months must be between 1 and %d", ErrInvalid, MaxTermMonths)
		case d.DiscountPct < 1 || d.DiscountPct > maxDiscountPct:
			return c, fmt.Errorf("%w: discount_pct must be between 1 and %d", ErrInvalid, maxDiscountPct)
		case i > 0 && (c.TermDiscounts[i-1].MinMonths == d.MinMonths || c.TermDiscounts[i-1].DiscountPct >= d.DiscountPct):
			return c, fmt.Errorf("%w: each longer term in term_discounts needs a higher discount", ErrInvalid)
		}
	}
	return c, nil
}

// QuoteTerm returns the price of a number of months with the discount of the longest term that
// they reach. Half cents are rounded up.
func (c ServerCost) QuoteTerm(months int) ServerQuote {
	q := ServerQuote{GrossCents: c.MonthlyCostCents * int64(months)}
	for _, d := range c.TermDiscounts {
		if months >= d.MinMonths {
			q.DiscountPct = max(q.DiscountPct, d.DiscountPct)
		}
	}
	q.FinalCents = (q.GrossCents*int64(100-q.DiscountPct) + 50) / 100
	return q
}

// paidOn returns the server after a payment for some months. The new term follows the paid one
// without a gap, also if the payment is early or a little late. Whole months that passed without a
// payment are skipped: the server was evidently not paid for, and a payment now is for now.
func (c ServerCost) paidOn(date time.Time, months int) (ServerCost, error) {
	start, err := parseDate("next_payment_date", c.NextPaymentDate)
	if err != nil {
		return c, err
	}
	for next := billingDate(start, 1, c.BillingDay); !next.After(date); next = billingDate(start, 1, c.BillingDay) {
		start = next
	}
	next := billingDate(start, months, c.BillingDay)
	c.NextPaymentDate = next.Format(time.DateOnly)
	c.PaidThrough = next.AddDate(0, 0, -1).Format(time.DateOnly)
	c.LastTermMonths = months
	return c, nil
}

// billingDate returns the billing day some months after the month of a date. time.AddDate would
// turn January 31 plus one month into March.
func billingDate(from time.Time, months, day int) time.Time {
	first := time.Date(from.Year(), from.Month()+time.Month(months), 1, 0, 0, 0, 0, time.UTC)
	last := first.AddDate(0, 1, -1).Day()
	return first.AddDate(0, 0, min(day, last)-1)
}

func dateOf(t time.Time) time.Time {
	year, month, day := t.UTC().Date()
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

// parseDate accepts the dates of this century. The bound keeps typing mistakes, and with them
// endless loops over months, out.
func parseDate(field, text string) (time.Time, error) {
	date, err := time.Parse(time.DateOnly, text)
	if err != nil || date.Year() < 2000 || date.Year() > 2199 {
		return time.Time{}, fmt.Errorf("%w: %s must be a date such as 2030-01-31", ErrInvalid, field)
	}
	return date, nil
}

// ServerPayment is a payment for some months of a server.
type ServerPayment struct {
	EntryID string // ID of the new ledger entry
	Date    string // YYYY-MM-DD; empty means today
	Months  int
	// PaidAmountCents replaces the calculated price; nil means that the price was paid.
	PaidAmountCents *int64
	Note            string // empty selects a description of the payment
}

// Servers returns the server costs in creation order. The result is never nil.
func (l *Ledger) Servers() []ServerCost {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return append([]ServerCost{}, l.servers...) // discounts are never modified in place
}

// ServerTotals returns the monthly costs of all servers, sorted by currency and never nil.
func (l *Ledger) ServerTotals() []ServerTotal {
	l.mu.RLock()
	defer l.mu.RUnlock()
	out := []ServerTotal{}
	for _, c := range l.servers {
		i, found := slices.BinarySearchFunc(out, c.Currency, func(t ServerTotal, currency string) int { return strings.Compare(t.Currency, currency) })
		if !found {
			out = slices.Insert(out, i, ServerTotal{Currency: c.Currency})
		}
		out[i].MonthlyCents += c.MonthlyCostCents
	}
	return out
}

// AddServer stores a server and returns its normalized form. The caller assigns the ID.
func (l *Ledger) AddServer(c ServerCost, now time.Time) (ServerCost, error) {
	c, err := c.Normalize(now)
	if err != nil {
		return ServerCost{}, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.servers = append(l.servers, c)
	return c, nil
}

// serverIndex requires l.mu to be held.
func (l *Ledger) serverIndex(id string) (int, error) {
	i := slices.IndexFunc(l.servers, func(c ServerCost) bool { return c.ID == id })
	if i < 0 {
		return 0, ErrServerNotFound
	}
	return i, nil
}

// UpdateServer applies a change to a server and returns the result. change gets the current
// state under the lock, so a payment at the same moment is not lost. It must not call the ledger.
func (l *Ledger) UpdateServer(id string, now time.Time, change func(*ServerCost)) (ServerCost, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	i, err := l.serverIndex(id)
	if err != nil {
		return ServerCost{}, err
	}
	c := l.servers[i]
	change(&c)
	c.ID = id
	if c, err = c.Normalize(now); err != nil {
		return ServerCost{}, err
	}
	l.servers[i] = c
	return c, nil
}

// DeleteServer removes a server and returns it. The booked payments stay.
func (l *Ledger) DeleteServer(id string) (ServerCost, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	i, err := l.serverIndex(id)
	if err != nil {
		return ServerCost{}, err
	}
	removed := l.servers[i]
	l.servers = slices.Delete(l.servers, i, i+1)
	for j := range l.hosters {
		if l.hosters[j].LinkedServerID == id {
			l.hosters[j].LinkedServerID = ""
		}
	}
	return removed, nil
}

// PayServer books a payment as an expense and moves the schedule of the server. Either both
// happen or neither.
func (l *Ledger) PayServer(id string, p ServerPayment, now time.Time) (ServerCost, LedgerEntry, error) {
	fail := func(err error) (ServerCost, LedgerEntry, error) { return ServerCost{}, LedgerEntry{}, err }
	if p.Months < 1 || p.Months > MaxTermMonths {
		return fail(fmt.Errorf("%w: months must be between 1 and %d", ErrInvalid, MaxTermMonths))
	}
	today := dateOf(now)
	date, createdAt := today, now.UTC()
	if p.Date != "" {
		var err error
		if date, err = parseDate("payment_date", p.Date); err != nil {
			return fail(err)
		}
		// In time zones ahead of UTC it may be tomorrow already.
		if date.After(today.AddDate(0, 0, 1)) {
			return fail(fmt.Errorf("%w: payment_date must not be in the future", ErrInvalid))
		}
		if !date.Equal(today) {
			createdAt = date.Add(12 * time.Hour) // at noon it is the same day almost everywhere
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	i, err := l.serverIndex(id)
	if err != nil {
		return fail(err)
	}
	server := l.servers[i]
	quote := server.QuoteTerm(p.Months)
	if server, err = server.paidOn(date, p.Months); err != nil {
		return fail(err)
	}
	entry := LedgerEntry{
		ID: p.EntryID, Kind: KindExpense, AmountCents: quote.FinalCents, Currency: server.Currency, Note: p.Note, CreatedAt: createdAt,
	}
	if p.PaidAmountCents != nil {
		entry.AmountCents = *p.PaidAmountCents
	}
	if entry.Note == "" {
		label := "Server"
		if server.Kind == CostKindDomain {
			label = "Domain"
		}
		entry.Note = fmt.Sprintf("%s %s: %d mo., paid through %s", label, server.Name, p.Months, server.PaidThrough)
	}
	if err := l.addEntry(entry); err != nil { // the last step that can fail
		return fail(err)
	}
	l.servers[i] = server
	return server, entry, nil
}

// RestoreServers adds stored servers to an empty ledger.
func (l *Ledger) RestoreServers(servers []ServerCost) error {
	for _, c := range servers {
		// A missing date of the next payment would be filled in; the file always has one.
		if _, err := l.AddServer(c, time.Now()); err != nil || c.ID == "" {
			return fmt.Errorf("server cost %q: %w", c.ID, cmp.Or(err, ErrInvalid))
		}
	}
	return nil
}
