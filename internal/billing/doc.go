// Package billing contains the money-related rules of Orbita: plans, the income and
// expense ledger, "pay later" credit and the one-time free plan.
//
// Data flow: internal/api validates requests with the Validate methods and stores the
// results in a Ledger. Before it extends a user on credit or issues a free plan, it asks
// CreditPolicy or FreePlanGuard, which decide and record in one atomic step.
//
// quote.go computes what a term costs including the surcharge of a speed tier,
// referrals.go holds the levels and rates of the referral program,
// servers.go keeps the recurring costs of servers, and traffic.go the traffic of past months.
// hoster_api.go reads balances and costs from hosting providers, and hosters.go books them.
//
// Boundaries: the package knows users only by their ID, never changes an account and does not talk
// to payment providers. Its only network access is reading from hosting providers. It keeps its state
// in memory; internal/api stores it through the Export and Restore methods. See
// spec/features/billing-and-integrations.md.
package billing
