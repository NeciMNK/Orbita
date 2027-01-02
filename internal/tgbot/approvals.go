package tgbot

// This file lets admins decide about pending payments and requests for the free plan in the chat.
//
// Data flow: the panel calls NotifyAdminsPending when something new is waiting, and the button
// "m:pending" lists everything that is. The buttons under both are "pay:<ok|no>:<kind>:<id>". The
// Backend decides each item once; a second press, also by another admin, is only told so.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// Values of PendingApproval.Kind.
const (
	KindPayment     = "payment"
	KindFreeRequest = "free_request" // also a verification deposit, which has an AmountText
)

const (
	// maxPendingItems keeps the list within the 4096 characters of a message.
	maxPendingItems = 10
	maxPendingNote  = 100
)

// PendingApproval is something that waits for the decision of an admin.
type PendingApproval struct {
	Kind       string
	ID         string // at most 40 characters, as it becomes part of a button
	Username   string // of the client; for somebody without an account the Telegram name
	TelegramID int64  // 0 if the client has no Telegram account
	AmountText string // such as "5.00 EUR"; empty for a request without a payment
	Note       string
	CreatedAt  time.Time
}

// ApprovalResult is the outcome of a decision.
type ApprovalResult struct {
	Username   string
	AmountText string
	TelegramID int64  // who gets Message; 0 means nobody
	Message    string // in the language of the client
}

// PaymentApprovalBackend is an optional extension of Backend for decisions in the chat. The bot has
// checked that adminID is an admin. Deciding something that is no longer pending must return a
// UserError and change nothing.
type PaymentApprovalBackend interface {
	// PendingApprovals returns everything that waits, oldest first.
	PendingApprovals(ctx context.Context, adminID int64) ([]PendingApproval, error)
	// ApprovePending confirms the payment or issues the free plan.
	ApprovePending(ctx context.Context, adminID int64, kind, id string) (ApprovalResult, error)
	RejectPending(ctx context.Context, adminID int64, kind, id string) (ApprovalResult, error)
}

func approvalKeys(t *Texts, p PendingApproval) []button {
	ref := p.Kind + ":" + p.ID
	return []button{{t.BtnApprove, "pay:ok:" + ref}, {t.BtnReject, "pay:no:" + ref}}
}

func (p PendingApproval) title(t *Texts) string {
	switch {
	case p.Kind == KindPayment:
		return t.PendingNewPayment
	case p.AmountText != "":
		return t.PendingNewDeposit
	}
	return t.PendingNewRequest
}

func (p PendingApproval) describe(t *Texts) string {
	lines := []string{p.title(t)}
	if p.Username != "" {
		lines = append(lines, fmt.Sprintf(t.PendingClient, p.Username))
	}
	if p.TelegramID != 0 {
		lines = append(lines, fmt.Sprintf(t.PendingTelegramID, p.TelegramID))
	}
	if p.AmountText != "" {
		lines = append(lines, fmt.Sprintf(t.PendingAmount, p.AmountText))
	}
	if p.Note != "" {
		note := p.Note
		if utf8.RuneCountInString(note) > maxPendingNote {
			note = string([]rune(note)[:maxPendingNote]) + "…"
		}
		lines = append(lines, fmt.Sprintf(t.PendingNote, note))
	}
	return strings.Join(append(lines, fmt.Sprintf(t.PendingCreated, p.CreatedAt.UTC().Format(timeFormat))), "\n")
}

// NotifyAdminsPending asks all admins for a decision. Failures are only logged, as the item stays in
// the list of "m:pending". It is safe for concurrent use.
func (b *Bot) NotifyAdminsPending(ctx context.Context, item PendingApproval) {
	for _, admin := range b.opts.AdminIDs {
		t := b.texts(ctx, admin)
		if err := b.send(ctx, admin, answer{text: item.describe(t), keys: [][]button{approvalKeys(t, item)}}); err != nil {
			b.opts.Logger.Warn("tell an admin about a pending item", "telegram_id", admin, "kind", item.Kind, "error", err)
		}
	}
}

// pendingScreen lists what is waiting. The numbers tie the buttons to the items above them.
func (b *Bot) pendingScreen(ctx context.Context, sender int64) (answer, error) {
	t := b.texts(ctx, sender)
	if !b.isAdmin(sender) {
		return answer{}, UserError(t.AdminOnly)
	}
	backend, ok := b.opts.Backend.(PaymentApprovalBackend)
	if !ok {
		return answer{}, UserError(t.PendingUnavailable)
	}
	items, err := backend.PendingApprovals(ctx, sender)
	if err != nil {
		return answer{}, err
	}
	var out answer
	parts := []string{fmt.Sprintf(t.PendingTitle, len(items))}
	if len(items) == 0 {
		parts = []string{t.PendingNone}
	}
	for i, item := range items[:min(len(items), maxPendingItems)] {
		parts = append(parts, fmt.Sprintf("%d. %s", i+1, item.describe(t)))
		row := approvalKeys(t, item)
		for j := range row {
			row[j].Text = fmt.Sprintf("%s %d", row[j].Text, i+1)
		}
		out.keys = append(out.keys, row)
	}
	if rest := len(items) - maxPendingItems; rest > 0 {
		parts = append(parts, fmt.Sprintf(t.More, rest))
	}
	out.text = strings.Join(parts, "\n\n")
	out.keys = append(append(out.keys, []button{{t.BtnRefresh, "m:pending"}}), backKeys(t)...)
	return out, nil
}

// afterDecision leads to the remaining items.
func afterDecision(t *Texts) [][]button {
	return append([][]button{{{t.BtnPending, "m:pending"}}}, backKeys(t)...)
}

// pressApproval handles the buttons "pay:<ok|no>:<kind>:<id>". The returned text replaces the question
// and with it the buttons. The client is told here, as the answer only reaches the admin.
func (b *Bot) pressApproval(ctx context.Context, sender int64, data string) (answer, error) {
	t := b.texts(ctx, sender)
	// Checked again: the keyboard may be older than the loss of the role.
	if !b.isAdmin(sender) {
		return answer{}, UserError(t.AdminOnly)
	}
	backend, ok := b.opts.Backend.(PaymentApprovalBackend)
	if !ok {
		return answer{}, UserError(t.PendingUnavailable)
	}
	choice, ref, _ := strings.Cut(data, ":")
	kind, id, _ := strings.Cut(ref, ":")
	if choice != "ok" && choice != "no" || kind != KindPayment && kind != KindFreeRequest || id == "" {
		return answer{}, errors.New("unexpected approval button")
	}
	decide, text := backend.ApprovePending, t.PendingApproved
	if choice == "no" {
		decide, text = backend.RejectPending, t.PendingRejected
	}
	result, err := decide(ctx, sender, kind, id)
	if err != nil {
		return answer{}, err
	}
	if result.TelegramID != 0 && result.Message != "" {
		if err := b.SendText(ctx, result.TelegramID, result.Message); err != nil {
			b.opts.Logger.Warn("tell a client about a decision", "telegram_id", result.TelegramID, "error", err)
		}
	}
	name := result.Username
	if result.AmountText != "" {
		name = strings.TrimSpace(name + " – " + result.AmountText)
	}
	return answer{text: fmt.Sprintf(text, name), keys: afterDecision(t)}, nil
}
