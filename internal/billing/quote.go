package billing

import "fmt"

// daysPerMonth is the month of a surcharge. Terms are counted in days, so a calendar month
// would make the same plan cost different amounts.
const daysPerMonth = 30

// Quote is the price of one term of a plan.
type Quote struct {
	Currency       string `json:"currency"`
	DurationDays   int    `json:"duration_days"`
	PlanCents      int64  `json:"plan_cents"`
	SurchargeCents int64  `json:"surcharge_cents"` // for the speed tier, for the whole term
	TotalCents     int64  `json:"total_cents"`
}

// QuoteTerm returns the price of a term with a speed tier that costs monthlySurchargeCents.
// A tier that the plan already contains costs nothing extra. Fractions are rounded up.
func QuoteTerm(p Plan, speedTierID string, monthlySurchargeCents int64) Quote {
	q := Quote{Currency: p.Currency, DurationDays: p.DurationDays, PlanCents: p.PriceCents}
	if speedTierID != "" && speedTierID != p.SpeedTierID {
		q.SurchargeCents = (monthlySurchargeCents*int64(p.DurationDays) + daysPerMonth - 1) / daysPerMonth
	}
	q.TotalCents = q.PlanCents + q.SurchargeCents
	return q
}

// DaysFor returns the days that an amount buys: a full term for the full price and a
// proportional part for any other amount, rounded down. Money that has already arrived is thus
// never refused because of a changed price. The result can be 0.
func (q Quote) DaysFor(amountCents int64) (int, error) {
	if q.TotalCents <= 0 {
		return 0, fmt.Errorf("%w: the plan has no price, so days is required", ErrInvalid)
	}
	return int(min(amountCents*int64(q.DurationDays)/q.TotalCents, maxDurationDays)), nil
}
