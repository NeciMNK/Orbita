package api

// This file implements the internal API behind the Telegram bot. Each operation holds
// the store lock from the first check to the audit entry, so that sending a command
// twice at once cannot bypass a limit.

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/NeciMNK/orbita/internal/billing"
	"github.com/NeciMNK/orbita/internal/tgbot"
)

const (
	inviteTTL = 7 * 24 * time.Hour
	// maxOpenInvites bounds the memory that a single user can fill.
	maxOpenInvites = 5
)

// invite is an unused invite code.
type invite struct {
	inviterID string // user ID
	expiresAt time.Time
}

// TelegramBackend implements tgbot.Backend on top of the store.
type TelegramBackend struct {
	store     *MemoryStore
	publicURL string          // of the subscription server; may be empty
	routing   *RoutingService // may be nil; see WithRouting
}

var _ tgbot.Backend = (*TelegramBackend)(nil)

// NewTelegramBackend returns the backend of the bot. subPublicURL is the external base
// URL of the subscription server; without it, accounts have no link.
func NewTelegramBackend(store *MemoryStore, subPublicURL string) *TelegramBackend {
	return &TelegramBackend{store: store, publicURL: subPublicURL}
}

// telegramActor names the sender in the audit log, where admins appear by username.
func telegramActor(telegramID int64) Actor {
	return Actor{Username: "telegram:" + strconv.FormatInt(telegramID, 10)}
}

// account requires the store lock to be held.
func (b *TelegramBackend) account(u *User) tgbot.Account {
	v := b.store.effective(u)
	account := tgbot.Account{
		Username: v.Username, Status: string(v.Status), ExpireAt: v.ExpireAt,
		TrafficLimitBytes: v.TrafficLimitBytes, TrafficUsedBytes: v.TrafficUsedBytes,
		HideBilling: b.store.policyFor(u.ID).HideBilling, FreePlan: v.IsFreePlan,
	}
	if b.publicURL != "" {
		account.SubscriptionURL = b.publicURL + b.store.paths.Sub + "/" + v.SubToken
	}
	return account
}

// sender returns the user linked to a Telegram ID. It requires the store lock to be held.
func (b *TelegramBackend) sender(telegramID int64) (*User, error) {
	if u := b.store.userByTelegram(telegramID); u != nil {
		return u, nil
	}
	return nil, tgbot.UserError("You have no subscription yet. Send /start to get one.")
}

// Start implements tgbot.Backend.
func (b *TelegramBackend) Start(_ context.Context, telegramID int64, name, code string) (tgbot.Account, bool, error) {
	s := b.store
	s.mu.Lock()
	defer s.unlock()
	if u, err := b.sender(telegramID); err == nil {
		return b.account(u), false, nil // the code stays valid for somebody else
	}
	details := map[string]any{}
	if code != "" {
		inv, ok := s.invites[code]
		if !ok || !s.now().Before(inv.expiresAt) {
			return tgbot.Account{}, false, tgbot.UserError("This invite code is not valid. Check it, or send /start without a code.")
		}
		details["invited_by"] = inv.inviterID
	}
	// Before the gate: nobody should wait or pay for a plan that they cannot get.
	if _, _, err := s.checkFreePlan(telegramID); err != nil {
		return tgbot.Account{}, false, freePlanRefusal(err)
	}
	if s.billingSettings.FreePlanGate != GateNone {
		return tgbot.Account{}, false, s.gateFreePlan(telegramID, name, code)
	}
	u, err := s.issueFreePlan(telegramID, telegramActor(telegramID), details)
	if err != nil {
		return tgbot.Account{}, false, freePlanRefusal(err)
	}
	delete(s.invites, code)
	return b.account(u), true, nil
}

// freePlanRefusal explains to a user why there is no free plan for them. Other errors stay as they
// are, so that the bot logs them.
func freePlanRefusal(err error) error {
	switch {
	case errors.Is(err, errNoFreePlan):
		return tgbot.UserError("There is no free plan at the moment. Please contact the administrator.")
	case errors.Is(err, errConflict):
		return tgbot.UserError("Your account name is taken. Please contact the administrator.")
	case errors.Is(err, billing.ErrFreePlanUsed):
		return tgbot.UserError("You have already used the free plan. Please contact the administrator.")
	}
	return err
}

// Status implements tgbot.Backend.
func (b *TelegramBackend) Status(_ context.Context, telegramID int64) (tgbot.Account, error) {
	b.store.mu.RLock()
	defer b.store.mu.RUnlock()
	u, err := b.sender(telegramID)
	if err != nil {
		return tgbot.Account{}, err
	}
	return b.account(u), nil
}

// Credit implements tgbot.Backend.
func (b *TelegramBackend) Credit(_ context.Context, telegramID int64) (tgbot.Account, error) {
	s := b.store
	s.mu.Lock()
	defer s.unlock()
	u, err := b.sender(telegramID)
	if err != nil {
		return tgbot.Account{}, err
	}
	// Refused before asking the policy, so that a useless request costs no credit.
	policy := s.policyFor(u.ID)
	switch {
	case policy.HideBilling:
		return tgbot.Account{}, tgbot.UserError("You do not have to pay, so you need no credit.")
	case u.IsFreePlan:
		// Otherwise credit would prolong the free plan every month.
		return tgbot.Account{}, tgbot.UserError("Credit is not available on the free plan.")
	case u.Status == StatusDisabled:
		return tgbot.Account{}, tgbot.UserError("Your account is disabled. Please contact the administrator.")
	case u.ExpireAt == nil || policy.UnlimitedWhileMember:
		return tgbot.Account{}, tgbot.UserError("Your subscription does not expire, so you need no credit.")
	}
	next, err := s.credit.Grant(u.ID, s.now())
	if errors.Is(err, billing.ErrCreditCooldown) {
		return tgbot.Account{}, tgbot.UserError(fmt.Sprintf(
			"You can use credit once per 30 days. The next time is %s.", next.UTC().Format("2006-01-02 15:04 UTC")))
	} else if err != nil {
		return tgbot.Account{}, err
	}
	s.extendAs("user.credit", u, billing.CreditDays, telegramActor(telegramID))
	return b.account(u), nil
}

// Extend implements tgbot.Backend.
func (b *TelegramBackend) Extend(_ context.Context, adminID int64, username string, days int) (tgbot.Account, error) {
	s := b.store
	s.mu.Lock()
	defer s.unlock()
	i := slices.IndexFunc(s.users, func(u *User) bool { return u.Username == username })
	if i < 0 {
		return tgbot.Account{}, tgbot.UserError("There is no user with this name.")
	}
	s.grantDays(s.users[i], days, telegramActor(adminID)) // ends a free plan, like the REST API
	return b.account(s.users[i]), nil
}

// Invite implements tgbot.Backend.
func (b *TelegramBackend) Invite(_ context.Context, telegramID int64) (string, time.Time, error) {
	s := b.store
	s.mu.Lock()
	defer s.unlock()
	u, err := b.sender(telegramID)
	if err != nil {
		return "", time.Time{}, err
	}
	now, open := s.now(), 0
	for code, inv := range s.invites {
		if !now.Before(inv.expiresAt) {
			delete(s.invites, code) // cleaning up here needs no background job
		} else if inv.inviterID == u.ID {
			open++
		}
	}
	if open >= maxOpenInvites {
		return "", time.Time{}, tgbot.UserError(fmt.Sprintf(
			"You have %d unused invite codes. Wait until one is used or expires.", maxOpenInvites))
	}
	var random [16]byte // 128 bits, so codes cannot be guessed
	_, _ = rand.Read(random[:])
	code := base64.RawURLEncoding.EncodeToString(random[:])
	inv := invite{inviterID: u.ID, expiresAt: now.Add(inviteTTL)}
	s.invites[code] = inv
	s.record("invite.create", "user", u.ID, telegramActor(telegramID), nil) // without the code
	return code, inv.expiresAt, nil
}
