package api

// This file protects the free plan against bots. Depending on BillingSettings.FreePlanGate, a new
// Telegram user gets the plan at once, after an admin has approved a request, or after paying a small
// verification deposit, which the first paid purchase then takes into account.
//
// Data flow: TelegramBackend.Start asks gateFreePlan, which creates the request or explains the
// deposit. Admins and payment providers finish the process through the endpoints below. Every way
// ends in issueFreePlan, so the plan is issued at most once per Telegram ID whatever the gate is.

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/NeciMNK/orbita/internal/billing"
	"github.com/NeciMNK/orbita/internal/tgbot"
	"github.com/NeciMNK/orbita/internal/webhooks"
)

// Values of BillingSettings.FreePlanGate.
const (
	GateNone          = "none"
	GateAdminApproval = "admin_approval"
	GateDeposit       = "deposit"
	GateEither        = "either" // approval or deposit, whichever comes first
)

// States of a FreePlanRequest.
const (
	RequestPending  = "pending"
	RequestApproved = "approved"
	RequestRejected = "rejected"
)

const (
	// maxPendingRequests bounds the state file, which is written as a whole after each change: the
	// gate exists because of bots, and each of their accounts can leave a request.
	maxPendingRequests = 1000
	// maxRequestNote bounds the Telegram name in a request, in characters.
	maxRequestNote = 128
)

var (
	errNoFreePlan     = fmt.Errorf("%w: there is no free plan", errInvalidReference)
	errTelegramLinked = fmt.Errorf("an account for this telegram_id %w", errConflict)
)

// FreePlanRequest is the FreePlanRequest schema of api/openapi.yaml. There is at most one per
// Telegram ID.
type FreePlanRequest struct {
	ID         string `json:"id"`
	TelegramID int64  `json:"telegram_id"`
	// Note is the Telegram name, as a hint for the admin. Its owner can choose it freely.
	Note      string     `json:"note"`
	Status    string     `json:"status"`
	CreatedAt time.Time  `json:"created_at"`
	DecidedAt *time.Time `json:"decided_at"` // nil while pending; the pointee is never changed
	DecidedBy string     `json:"decided_by"` // username as in the audit log
	UserID    string     `json:"user_id"`    // empty unless approved
	// InvitedBy is the user whose invite code came with the request.
	InvitedBy string `json:"invited_by,omitempty"`
}

// normalize fills in the default gate, which older state files and clients do not name, and checks
// the settings of the gate.
func (b BillingSettings) normalize() (BillingSettings, error) {
	if b.FreePlanGate == "" {
		b.FreePlanGate = GateNone
	}
	switch {
	case !slices.Contains([]string{GateNone, GateAdminApproval, GateDeposit, GateEither}, b.FreePlanGate):
		return b, fmt.Errorf("%w: free_plan_gate must be none, admin_approval, deposit or either", billing.ErrInvalid)
	case b.FreePlanDepositCents < 0 || b.FreePlanDepositCents > billing.MaxAmountCents:
		return b, fmt.Errorf("%w: free_plan_deposit_cents must be between 0 and %d", billing.ErrInvalid, int64(billing.MaxAmountCents))
	case b.FreePlanDepositCurrency != "" && !billing.ValidCurrency(b.FreePlanDepositCurrency):
		return b, fmt.Errorf("%w: free_plan_deposit_currency must be a three-letter upper-case code", billing.ErrInvalid)
	case b.takesDeposit() && (b.FreePlanDepositCents == 0 || b.FreePlanDepositCurrency == ""):
		return b, fmt.Errorf("%w: this gate needs free_plan_deposit_cents above 0 and free_plan_deposit_currency", billing.ErrInvalid)
	}
	return b, nil
}

// takesDeposit reports whether users are offered to pay a deposit.
func (b BillingSettings) takesDeposit() bool {
	return b.FreePlanGate == GateDeposit || b.FreePlanGate == GateEither
}

// ----- Issuing the free plan -----

// userByTelegram returns the user linked to a Telegram ID, or nil. It requires s.mu to be held.
func (s *MemoryStore) userByTelegram(telegramID int64) *User {
	i := slices.IndexFunc(s.users, func(u *User) bool { return u.TelegramID == telegramID })
	if telegramID == 0 || i < 0 { // 0 means not linked
		return nil
	}
	return s.users[i]
}

// request returns the request of a Telegram ID, or nil. It requires s.mu to be held.
func (s *MemoryStore) request(telegramID int64) *FreePlanRequest {
	i := slices.IndexFunc(s.freeRequests, func(r FreePlanRequest) bool { return r.TelegramID == telegramID })
	if i < 0 {
		return nil
	}
	return &s.freeRequests[i]
}

// checkFreePlan returns the plan and the username for a new free user, or says why there can be
// none. It changes nothing and requires s.mu to be held.
func (s *MemoryStore) checkFreePlan(telegramID int64) (plan billing.Plan, username string, err error) {
	if s.userByTelegram(telegramID) != nil {
		return plan, "", errTelegramLinked
	}
	plan, ok := s.ledger.FreePlan()
	if !ok {
		return plan, "", errNoFreePlan
	}
	// Named after the ID, not after the Telegram username, which can change and could
	// imitate another user.
	username = "tg_" + strconv.FormatInt(telegramID, 10)
	if slices.ContainsFunc(s.users, func(u *User) bool { return u.Username == username }) {
		return plan, "", fmt.Errorf("username %w", errConflict)
	}
	if s.freePlans.Used(telegramID) {
		return plan, "", billing.ErrFreePlanUsed
	}
	return plan, username, nil
}

// issueFreePlan creates the free account of a Telegram user and settles their request, if any.
// details become part of the audit entry. After an error nothing has changed. It requires s.mu to be
// held for writing.
func (s *MemoryStore) issueFreePlan(telegramID int64, actor Actor, details map[string]any) (*User, error) {
	plan, username, err := s.checkFreePlan(telegramID)
	if err != nil {
		return nil, err
	}
	// The last check, because a claim cannot be undone.
	if err := s.freePlans.Claim(telegramID); err != nil {
		return nil, err
	}
	var expireAt *time.Time // stays nil for a perpetual plan, which has no duration
	if plan.DurationDays > 0 {
		t := addDays(s.now(), plan.DurationDays)
		expireAt = &t
	}
	u := &User{
		ID: newUUID(), Username: username, VLESSUUID: newUUID(), SubToken: newSubToken(), Status: StatusActive,
		ExpireAt: expireAt, TrafficLimitBytes: plan.TrafficLimitBytes, SpeedTierID: plan.SpeedTierID,
		IsFreePlan: true, TelegramID: telegramID, PlanID: plan.ID, SpeedTierFromFreePlan: true,
	}
	s.insertUser(u)
	s.setSquads(u.ID, func(squad *Squad) bool { return squad.IsDefaultFree })
	if r := s.request(telegramID); r != nil && r.InvitedBy != "" {
		details["invited_by"] = r.InvitedBy
	}
	if claimed := s.takeClaimedInvite(telegramID); claimed != "" && details["invited_by"] == nil {
		details["invited_by"] = claimed
	}
	details["username"], details["plan_id"] = username, plan.ID
	s.record("user.create", "user", u.ID, actor, details)
	if inviterID, ok := details["invited_by"].(string); ok {
		s.referSignup(u, inviterID, actor)
	}
	s.publishUser(webhooks.EventUserCreated, u, nil)
	s.settleRequest(u, actor)
	s.dropPending(func(p PendingPayment) bool { return p.TelegramID == telegramID })
	return u, nil
}

// settleRequest approves the open or rejected request of a user who has an account now. It requires
// s.mu to be held for writing.
func (s *MemoryStore) settleRequest(u *User, actor Actor) {
	r := s.request(u.TelegramID)
	if r == nil || r.Status == RequestApproved {
		return
	}
	s.decide(r, RequestApproved, actor)
	r.UserID = u.ID
	s.record("free_request.approve", "free_request", r.ID, actor, map[string]any{"telegram_id": r.TelegramID, "user_id": u.ID})
}

// decide requires s.mu to be held for writing.
func (s *MemoryStore) decide(r *FreePlanRequest, status string, actor Actor) {
	now := s.now().UTC()
	r.Status, r.DecidedAt, r.DecidedBy = status, &now, actor.Username
}

// ----- Telegram -----

// gateFreePlan handles a new Telegram user while a gate is on. The result is always an error, which
// tells the user how to get the plan. inviteCode is valid or empty. It requires s.mu to be held for
// writing.
func (s *MemoryStore) gateFreePlan(telegramID int64, name, inviteCode string) error {
	settings, t := s.billingSettings, s.texts(telegramID)
	deposit := formatCents(settings.FreePlanDepositCents, settings.FreePlanDepositCurrency)
	if settings.FreePlanGate == GateDeposit {
		s.claimInvite(inviteCode, telegramID) // the deposit arrives without the code
		s.expectDeposit(telegramID, name)
		return tgbot.UserError(fmt.Sprintf(t.GateDeposit, deposit))
	}
	orDeposit := ""
	if settings.takesDeposit() {
		orDeposit = fmt.Sprintf(t.GateOrDeposit, deposit)
	}
	r := s.request(telegramID)
	switch {
	case r == nil:
		pending := 0
		for _, other := range s.freeRequests {
			if other.Status == RequestPending {
				pending++
			}
		}
		if pending >= maxPendingRequests {
			return tgbot.UserError(t.GateTooMany + orDeposit)
		}
		request := FreePlanRequest{
			ID: newUUID(), TelegramID: telegramID, Note: cleanNote(name), Status: RequestPending, CreatedAt: s.now().UTC(),
			InvitedBy: s.invites[inviteCode].inviterID,
		}
		delete(s.invites, inviteCode) // the request has used it up, as an account would
		s.freeRequests = append(s.freeRequests, request)
		s.record("free_request.create", "free_request", request.ID, telegramActor(telegramID), map[string]any{"telegram_id": telegramID})
		s.noticePending(request.approval())
		return tgbot.UserError(t.GateRequested + orDeposit)
	case r.Status == RequestRejected:
		// Final for the user, or a bot could ask for ever. An admin can still approve it.
		return tgbot.UserError(t.GateRejected + orDeposit)
	}
	return tgbot.UserError(t.GateWaiting + orDeposit)
}

// cleanNote makes a Telegram name safe to store and show.
func cleanNote(name string) string {
	name = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) { // also direction marks, which could disguise a name
			return -1
		}
		return r
	}, strings.ToValidUTF8(name, ""))
	runes := []rune(strings.TrimSpace(name))
	return string(runes[:min(len(runes), maxRequestNote)])
}

// formatCents formats an amount like the web UI, for example "5.00 EUR".
func formatCents(cents int64, currency string) string {
	return fmt.Sprintf("%d.%02d %s", cents/100, cents%100, currency)
}

// ----- Decisions of admins -----

// FreePlanRequests returns all requests, newest first.
func (s *MemoryStore) FreePlanRequests() []FreePlanRequest {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := append([]FreePlanRequest{}, s.freeRequests...)
	slices.Reverse(out)
	return out
}

// requestByID requires s.mu to be held.
func (s *MemoryStore) requestByID(id string) (*FreePlanRequest, error) {
	i := slices.IndexFunc(s.freeRequests, func(r FreePlanRequest) bool { return r.ID == id })
	if i < 0 {
		return nil, fmt.Errorf("free plan request %w", errNotFound)
	}
	return &s.freeRequests[i], nil
}

// ApproveFreeRequest issues the free plan for a request. Approving twice returns the same account. A
// rejected request can be approved as well, so that a mistake can be corrected.
func (s *MemoryStore) ApproveFreeRequest(id string, actor Actor) (User, FreePlanRequest, error) {
	s.mu.Lock()
	defer s.unlock()
	return s.approveRequest(id, actor)
}

// approveRequest requires s.mu to be held for writing.
func (s *MemoryStore) approveRequest(id string, actor Actor) (User, FreePlanRequest, error) {
	r, err := s.requestByID(id)
	if err != nil {
		return User{}, FreePlanRequest{}, err
	}
	if r.Status == RequestApproved {
		u := s.find(r.UserID)
		if u == nil { // deleted since; the plan is not issued again
			return User{}, FreePlanRequest{}, billing.ErrFreePlanUsed
		}
		return s.snapshot(u), *r, nil
	}
	u, err := s.issueFreePlan(r.TelegramID, actor, map[string]any{"free_request_id": r.ID})
	if err != nil {
		return User{}, FreePlanRequest{}, err
	}
	return s.snapshot(u), *r, nil // r was settled by issueFreePlan
}

// RejectFreeRequest declines a request. Rejecting twice changes nothing.
func (s *MemoryStore) RejectFreeRequest(id string, actor Actor) (FreePlanRequest, error) {
	s.mu.Lock()
	defer s.unlock()
	return s.rejectRequest(id, actor)
}

// rejectRequest requires s.mu to be held for writing.
func (s *MemoryStore) rejectRequest(id string, actor Actor) (FreePlanRequest, error) {
	r, err := s.requestByID(id)
	switch {
	case err != nil:
		return FreePlanRequest{}, err
	case r.Status == RequestApproved:
		return FreePlanRequest{}, fmt.Errorf("%w: the request was approved before", errDecided)
	case r.Status == RequestPending:
		s.decide(r, RequestRejected, actor)
		s.record("free_request.reject", "free_request", r.ID, actor, map[string]any{"telegram_id": r.TelegramID})
	}
	return *r, nil
}

// errDecided means that a request can no longer be changed.
var errDecided = errors.New("already decided")

// ----- Deposits -----

// Deposit is a verification deposit that a Telegram user has paid.
type Deposit struct {
	TelegramID  int64
	AmountCents int64 // what the user paid, and gets deducted later
	// NetAmountCents is what arrived after fees and is booked as income; nil means AmountCents.
	NetAmountCents *int64
	Currency       string
	ExternalRef    string // optional ID at the provider; a repetition books nothing twice
	Note           string
}

// DepositResult is the FreeDepositResult schema of api/openapi.yaml.
type DepositResult struct {
	Entry billing.LedgerEntry `json:"entry"`
	User  User                `json:"user"`
	// Duplicate is true if the deposit was booked before and nothing changed now.
	Duplicate bool `json:"duplicate"`
}

// CreateDeposit books a deposit, credits it and issues the free plan, in one step. A user who has an
// account by now, for example because an admin was faster, only gets the credit: the money has
// arrived and must not be lost. The amount is not compared with the settings, which may have
// changed since the user paid.
func (s *MemoryStore) CreateDeposit(d Deposit, actor Actor) (DepositResult, error) {
	s.mu.Lock()
	defer s.unlock()
	return s.bookDeposit(d, actor)
}

// bookDeposit requires s.mu to be held for writing.
func (s *MemoryStore) bookDeposit(d Deposit, actor Actor) (DepositResult, error) {
	if d.TelegramID <= 0 {
		return DepositResult{}, fmt.Errorf("%w: telegram_id must be the positive ID of a person", billing.ErrInvalid)
	}
	net, err := netAmount(d.AmountCents, d.NetAmountCents)
	if err != nil {
		return DepositResult{}, err
	}
	entry := billing.LedgerEntry{
		ID: newUUID(), Kind: billing.KindIncome, AmountCents: net, GrossAmountCents: d.AmountCents, Currency: d.Currency,
		Note: d.Note, CreatedAt: s.now().UTC(), ExternalRef: d.ExternalRef, IsDeposit: true,
	}
	// Everything that can fail comes before the free plan is claimed, which cannot be undone.
	if err := entry.Validate(); err != nil {
		return DepositResult{}, err
	}
	u := s.userByTelegram(d.TelegramID)
	if booked, ok := s.ledger.EntryByRef(d.ExternalRef); ok {
		if u == nil || !booked.IsDeposit || booked.UserID != u.ID || booked.PaidCents() != d.AmountCents ||
			booked.Currency != d.Currency || d.NetAmountCents != nil && booked.AmountCents != net {
			return DepositResult{}, fmt.Errorf("%w with another user, amount or currency", billing.ErrDuplicateRef)
		}
		return DepositResult{Entry: booked, User: s.snapshot(u), Duplicate: true}, nil
	}
	switch {
	case u == nil:
		if u, err = s.issueFreePlan(d.TelegramID, actor, map[string]any{}); err != nil {
			return DepositResult{}, err
		}
	case u.CreditCents > 0 && u.CreditCurrency != d.Currency:
		return DepositResult{}, fmt.Errorf("%w: the user has a credit in %s", billing.ErrInvalid, u.CreditCurrency)
	case u.CreditCents+d.AmountCents > billing.MaxAmountCents:
		return DepositResult{}, fmt.Errorf("%w: the credit must not exceed %d", billing.ErrInvalid, int64(billing.MaxAmountCents))
	default:
		s.settleRequest(u, actor)
	}
	entry.UserID = u.ID
	if err := s.ledger.AddEntry(entry); err != nil {
		return DepositResult{}, err // impossible: validated above, and s.mu keeps the reference free
	}
	u.CreditCents += d.AmountCents
	u.CreditCurrency = d.Currency
	s.record("free_deposit.create", "ledger_entry", entry.ID, actor, map[string]any{
		"telegram_id": d.TelegramID, "user_id": u.ID, "amount_cents": d.AmountCents, "net_amount_cents": net,
		"currency": d.Currency, "external_ref": d.ExternalRef, "credit_cents": u.CreditCents})
	s.publishUser(webhooks.EventPaymentSucceeded, u, map[string]any{
		"entry_id": entry.ID, "amount_cents": d.AmountCents, "net_amount_cents": net, "currency": d.Currency, "plan_id": "", "is_deposit": true})
	return DepositResult{Entry: entry, User: s.snapshot(u)}, nil
}

// ----- Endpoints -----

func (s *server) listFreeRequests(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.Store.FreePlanRequests())
}

func (s *server) approveFreeRequest(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	user, request, err := s.Store.ApproveFreeRequest(id, s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"user": user, "request": request})
}

func (s *server) rejectFreeRequest(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	request, err := s.Store.RejectFreeRequest(id, s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, request)
}

func (s *server) createFreeDeposit(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TelegramID     int64  `json:"telegram_id"`
		AmountCents    int64  `json:"amount_cents"`
		NetAmountCents *int64 `json:"net_amount_cents"`
		Currency       string `json:"currency"`
		ExternalRef    string `json:"external_ref"`
		Note           string `json:"note"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	result, err := s.Store.CreateDeposit(Deposit(req), s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	status := http.StatusCreated
	if result.Duplicate {
		status = http.StatusOK
	}
	s.writeJSON(w, status, result)
}
