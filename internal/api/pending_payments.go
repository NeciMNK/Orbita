package api

// This file keeps payments that an admin still has to confirm, and lets the admins of the Telegram bot
// decide about them and about requests for the free plan.
//
// Data flow: a payment page or an admin announces a payment with POST /billing/pending-payments. With
// the deposit gate, /start announces the deposit that the user was asked for. The bot then tells its
// admins. Confirming books the money like POST /billing/payments or /billing/free-deposit; rejecting
// changes nothing else. Either way the item is gone, and the ledger and the audit log keep the result.
//
// Both steps happen under one lock. Two admins who decide at the same moment therefore cannot book a
// payment twice, or book one that was rejected.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/NeciMNK/orbita/internal/billing"
	"github.com/NeciMNK/orbita/internal/tgbot"
)

const (
	// maxPendingPayments bounds payments and deposits separately, so that bots at the deposit gate
	// cannot keep real payments out.
	maxPendingPayments = 1000
	// pendingNoticeQueue is how many notices wait while Telegram is slow.
	pendingNoticeQueue = 100
)

// PendingPayment is the PendingPayment schema of api/openapi.yaml. Exactly one of UserID and
// TelegramID is set: a deposit comes from somebody who has no account yet.
type PendingPayment struct {
	ID          string    `json:"id"`
	UserID      string    `json:"user_id"`
	TelegramID  int64     `json:"telegram_id"` // of a verification deposit; 0 for a payment
	PlanID      string    `json:"plan_id"`     // empty means the plan of the user
	AmountCents int64     `json:"amount_cents"`
	Currency    string    `json:"currency"`
	Days        int       `json:"days"` // 0 means as many as the amount buys
	Note        string    `json:"note"`
	ExternalRef string    `json:"external_ref"` // of the later booking, never empty
	CreatedAt   time.Time `json:"created_at"`
}

// isDeposit tells a verification deposit from a payment for a term.
func (p PendingPayment) isDeposit() bool { return p.TelegramID != 0 }

// approval describes a request for the bot.
func (r FreePlanRequest) approval() tgbot.PendingApproval {
	return tgbot.PendingApproval{Kind: tgbot.KindFreeRequest, ID: r.ID, Username: r.Note, TelegramID: r.TelegramID, CreatedAt: r.CreatedAt}
}

// approval describes a pending payment for the bot. It requires s.mu to be held.
func (s *MemoryStore) approval(p PendingPayment) tgbot.PendingApproval {
	out := tgbot.PendingApproval{
		Kind: tgbot.KindPayment, ID: p.ID, AmountText: formatCents(p.AmountCents, p.Currency), Note: p.Note, CreatedAt: p.CreatedAt,
	}
	if p.isDeposit() {
		out.Kind, out.Username, out.TelegramID, out.Note = tgbot.KindFreeRequest, p.Note, p.TelegramID, ""
	} else if u := s.find(p.UserID); u != nil {
		out.Username, out.TelegramID = u.Username, u.TelegramID
	}
	return out
}

// noticePending tells the admins of the bot about something new. It requires s.mu to be held.
func (s *MemoryStore) noticePending(item tgbot.PendingApproval) {
	if s.onPending != nil {
		s.onPending(item)
	}
}

// PendingNotifier asks admins for a decision. *tgbot.Bot implements it.
type PendingNotifier interface {
	NotifyAdminsPending(ctx context.Context, item tgbot.PendingApproval)
}

// RunPendingNotices passes everything new that waits for a decision to the notifier until ctx ends.
// The queue keeps slow network access out of the store lock. What does not fit into it is still in the
// list of the bot.
func (s *MemoryStore) RunPendingNotices(ctx context.Context, notifier PendingNotifier, logger *slog.Logger) {
	queue := make(chan tgbot.PendingApproval, pendingNoticeQueue)
	s.mu.Lock()
	s.onPending = func(item tgbot.PendingApproval) {
		select {
		case queue <- item:
		default:
			logger.Warn("too many pending approvals, the admins get no message about one", "kind", item.Kind, "id", item.ID)
		}
	}
	s.mu.Unlock()
	for {
		select {
		case item := <-queue:
			notifier.NotifyAdminsPending(ctx, item)
		case <-ctx.Done():
			return
		}
	}
}

// addPending stores a validated item and tells the admins. It reports false if there are too many. It
// requires s.mu to be held for writing.
func (s *MemoryStore) addPending(p PendingPayment, actor Actor) bool {
	same := 0
	for _, other := range s.pendingPayments {
		if other.isDeposit() == p.isDeposit() {
			same++
		}
	}
	if same >= maxPendingPayments {
		return false
	}
	s.pendingPayments = append(s.pendingPayments, p)
	s.record("pending_payment.create", "pending_payment", p.ID, actor, map[string]any{
		"user_id": p.UserID, "telegram_id": p.TelegramID, "amount_cents": p.AmountCents, "currency": p.Currency})
	s.noticePending(s.approval(p))
	return true
}

// dropPending removes items without a decision. It requires s.mu to be held for writing.
func (s *MemoryStore) dropPending(match func(PendingPayment) bool) {
	before := len(s.pendingPayments)
	if s.pendingPayments = slices.DeleteFunc(s.pendingPayments, match); len(s.pendingPayments) != before {
		s.touch()
	}
}

// expectDeposit notes the deposit that a Telegram user was asked for, once per user. It requires s.mu
// to be held for writing.
func (s *MemoryStore) expectDeposit(telegramID int64, name string) {
	if slices.ContainsFunc(s.pendingPayments, func(p PendingPayment) bool { return p.TelegramID == telegramID }) {
		return
	}
	id := newUUID()
	// If there are too many, the user can still contact an admin, as the answer says.
	s.addPending(PendingPayment{
		ID: id, TelegramID: telegramID, AmountCents: s.billingSettings.FreePlanDepositCents, Currency: s.billingSettings.FreePlanDepositCurrency,
		Note: cleanNote(name), ExternalRef: "pending:" + id, CreatedAt: s.now().UTC(),
	}, telegramActor(telegramID))
}

// PendingPayments returns everything that waits for a confirmation, oldest first.
func (s *MemoryStore) PendingPayments() []PendingPayment {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]PendingPayment{}, s.pendingPayments...)
}

// CreatePendingPayment announces a payment of a user. It books nothing yet.
func (s *MemoryStore) CreatePendingPayment(p PendingPayment, actor Actor) (PendingPayment, error) {
	s.mu.Lock()
	defer s.unlock()
	p.ID, p.TelegramID, p.CreatedAt = newUUID(), 0, s.now().UTC()
	if p.ExternalRef == "" {
		p.ExternalRef = "pending:" + p.ID
	}
	if s.find(p.UserID) == nil {
		return PendingPayment{}, fmt.Errorf("%w: user_id does not exist", errInvalidReference)
	}
	if plan, ok := s.ledger.Plan(p.PlanID); p.PlanID != "" && !ok {
		return PendingPayment{}, fmt.Errorf("%w: plan_id does not exist", errInvalidReference)
	} else if ok && plan.IsFreePlan {
		return PendingPayment{}, fmt.Errorf("%w: a payment cannot be for a free plan", billing.ErrInvalid)
	}
	// The rules of the later booking, so that a mistake shows now and not when an admin confirms.
	entry := billing.LedgerEntry{
		Kind: billing.KindIncome, AmountCents: p.AmountCents, Currency: p.Currency, Note: p.Note, ExternalRef: p.ExternalRef, TermDays: p.Days,
	}
	if err := entry.Validate(); err != nil {
		return PendingPayment{}, err
	}
	_, booked := s.ledger.EntryByRef(p.ExternalRef)
	if booked || slices.ContainsFunc(s.pendingPayments, func(o PendingPayment) bool { return o.ExternalRef == p.ExternalRef }) {
		return PendingPayment{}, billing.ErrDuplicateRef
	}
	if !s.addPending(p, actor) {
		return PendingPayment{}, errTooManyPending
	}
	return p, nil
}

var errTooManyPending = errors.New("too many payments are pending")

// pendingIndex requires s.mu to be held.
func (s *MemoryStore) pendingIndex(id string) (int, error) {
	i := slices.IndexFunc(s.pendingPayments, func(p PendingPayment) bool { return p.ID == id })
	if i < 0 {
		return 0, fmt.Errorf("pending payment %w", errNotFound)
	}
	return i, nil
}

// PendingResult is the PendingPaymentResult schema of api/openapi.yaml.
type PendingResult struct {
	Entry billing.LedgerEntry `json:"entry"`
	User  User                `json:"user"`
}

// ApprovePendingPayment books an announced payment or deposit. After an error it is still pending.
func (s *MemoryStore) ApprovePendingPayment(id string, actor Actor) (PendingResult, error) {
	s.mu.Lock()
	defer s.unlock()
	_, result, err := s.approvePending(id, actor)
	return result, err
}

// approvePending requires s.mu to be held for writing.
func (s *MemoryStore) approvePending(id string, actor Actor) (PendingPayment, PendingResult, error) {
	i, err := s.pendingIndex(id)
	if err != nil {
		return PendingPayment{}, PendingResult{}, err
	}
	p := s.pendingPayments[i]
	var result PendingResult
	if p.isDeposit() {
		var booked DepositResult
		booked, err = s.bookDeposit(Deposit{
			TelegramID: p.TelegramID, AmountCents: p.AmountCents, Currency: p.Currency, ExternalRef: p.ExternalRef, Note: p.Note,
		}, actor)
		result = PendingResult{booked.Entry, booked.User}
	} else {
		var booked PaymentResult
		booked, err = s.bookPayment(Payment{
			ExternalRef: p.ExternalRef, UserID: p.UserID, PlanID: p.PlanID, AmountCents: p.AmountCents, Currency: p.Currency, Days: p.Days, Note: p.Note,
		}, actor)
		result = PendingResult{booked.Entry, booked.User}
	}
	if err != nil {
		return PendingPayment{}, PendingResult{}, err
	}
	s.dropPending(func(other PendingPayment) bool { return other.ID == id })
	s.record("pending_payment.approve", "pending_payment", id, actor, map[string]any{"entry_id": result.Entry.ID, "user_id": result.User.ID})
	return p, result, nil
}

// RejectPendingPayment removes an announced payment without booking it.
func (s *MemoryStore) RejectPendingPayment(id string, actor Actor) error {
	s.mu.Lock()
	defer s.unlock()
	_, err := s.rejectPending(id, actor)
	return err
}

// rejectPending requires s.mu to be held for writing.
func (s *MemoryStore) rejectPending(id string, actor Actor) (PendingPayment, error) {
	i, err := s.pendingIndex(id)
	if err != nil {
		return PendingPayment{}, err
	}
	p := s.pendingPayments[i]
	s.dropPending(func(other PendingPayment) bool { return other.ID == id })
	s.record("pending_payment.reject", "pending_payment", id, actor, map[string]any{
		"user_id": p.UserID, "telegram_id": p.TelegramID, "amount_cents": p.AmountCents, "currency": p.Currency})
	return p, nil
}

// ----- Telegram -----

var _ tgbot.PaymentApprovalBackend = (*TelegramBackend)(nil)

// PendingApprovals implements tgbot.PaymentApprovalBackend.
func (b *TelegramBackend) PendingApprovals(context.Context, int64) ([]tgbot.PendingApproval, error) {
	s := b.store
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := []tgbot.PendingApproval{}
	for _, p := range s.pendingPayments {
		out = append(out, s.approval(p))
	}
	for _, r := range s.freeRequests {
		if r.Status == RequestPending {
			out = append(out, r.approval())
		}
	}
	slices.SortStableFunc(out, func(a, b tgbot.PendingApproval) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out, nil
}

// findPending says what an item of the bot is. It refuses items that are decided already, also if the
// REST API would accept a second decision: the client would be told twice. It requires s.mu to be held.
func (s *MemoryStore) findPending(t *tgbot.Texts, kind, id string) (isRequest bool, err error) {
	if i, err := s.pendingIndex(id); err == nil && s.approval(s.pendingPayments[i]).Kind == kind {
		return false, nil
	}
	if r, err := s.requestByID(id); err == nil && kind == tgbot.KindFreeRequest && r.Status == RequestPending {
		return true, nil
	}
	return false, tgbot.UserError(t.PendingAlready)
}

// ApprovePending implements tgbot.PaymentApprovalBackend.
func (b *TelegramBackend) ApprovePending(_ context.Context, adminID int64, kind, id string) (tgbot.ApprovalResult, error) {
	s := b.store
	s.mu.Lock()
	defer s.unlock()
	admin, actor := s.texts(adminID), telegramActor(adminID)
	isRequest, err := s.findPending(admin, kind, id)
	if err != nil {
		return tgbot.ApprovalResult{}, err
	}
	if isRequest {
		u, r, err := s.approveRequest(id, actor)
		if err != nil {
			return tgbot.ApprovalResult{}, approvalRefusal(admin, err)
		}
		return tgbot.ApprovalResult{Username: u.Username, TelegramID: r.TelegramID, Message: s.texts(r.TelegramID).FreePlanApproved}, nil
	}
	p, result, err := s.approvePending(id, actor)
	if err != nil {
		return tgbot.ApprovalResult{}, approvalRefusal(admin, err)
	}
	u := result.User
	out := tgbot.ApprovalResult{Username: u.Username, TelegramID: u.TelegramID, AmountText: formatCents(p.AmountCents, p.Currency)}
	t := s.texts(u.TelegramID)
	out.Message = fmt.Sprintf(t.PaymentConfirmed, out.AmountText, t.Expiry(u.ExpireAt))
	if p.isDeposit() {
		out.Message = fmt.Sprintf(t.DepositConfirmed, out.AmountText)
	}
	return out, nil
}

// RejectPending implements tgbot.PaymentApprovalBackend.
func (b *TelegramBackend) RejectPending(_ context.Context, adminID int64, kind, id string) (tgbot.ApprovalResult, error) {
	s := b.store
	s.mu.Lock()
	defer s.unlock()
	admin, actor := s.texts(adminID), telegramActor(adminID)
	isRequest, err := s.findPending(admin, kind, id)
	if err != nil {
		return tgbot.ApprovalResult{}, err
	}
	if isRequest {
		r, err := s.rejectRequest(id, actor)
		if err != nil {
			return tgbot.ApprovalResult{}, err
		}
		return tgbot.ApprovalResult{Username: r.Note, TelegramID: r.TelegramID, Message: s.texts(r.TelegramID).FreePlanDenied}, nil
	}
	p, err := s.rejectPending(id, actor)
	if err != nil {
		return tgbot.ApprovalResult{}, err
	}
	item := s.approval(p)
	t := s.texts(item.TelegramID)
	message := t.PaymentRejected
	if p.isDeposit() {
		message = t.DepositRejected
	}
	return tgbot.ApprovalResult{
		Username: item.Username, TelegramID: item.TelegramID, AmountText: item.AmountText, Message: fmt.Sprintf(message, item.AmountText),
	}, nil
}

// approvalRefusal explains to an admin that an item cannot be confirmed as it is, for example because
// the plan was deleted. Other errors stay as they are, so that the bot logs them.
func approvalRefusal(t *tgbot.Texts, err error) error {
	for _, known := range []error{billing.ErrInvalid, billing.ErrDuplicateRef, billing.ErrFreePlanUsed, errInvalidReference, errConflict} {
		if errors.Is(err, known) {
			return tgbot.UserError(t.PendingFailed)
		}
	}
	return err
}

// ----- Endpoints -----

func (s *server) listPendingPayments(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.Store.PendingPayments())
}

func (s *server) createPendingPayment(w http.ResponseWriter, r *http.Request) {
	var req struct {
		UserID      string `json:"user_id"`
		PlanID      string `json:"plan_id"`
		AmountCents int64  `json:"amount_cents"`
		Currency    string `json:"currency"`
		Days        int    `json:"days"`
		Note        string `json:"note"`
		ExternalRef string `json:"external_ref"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	created, err := s.Store.CreatePendingPayment(PendingPayment{
		UserID: strings.ToLower(req.UserID), PlanID: strings.ToLower(req.PlanID), AmountCents: req.AmountCents, Currency: req.Currency,
		Days: req.Days, Note: req.Note, ExternalRef: req.ExternalRef,
	}, s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, created)
}

func (s *server) approvePendingPayment(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	result, err := s.Store.ApprovePendingPayment(id, s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, result)
}

func (s *server) rejectPendingPayment(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	if err := s.Store.RejectPendingPayment(id, s.actor(r)); err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]string{"status": "rejected"})
}
