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
	"github.com/NeciMNK/orbita/internal/webhooks"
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
		HideBilling: b.store.policyFor(u.ID).HideBilling,
	}
	if b.publicURL != "" {
		account.SubscriptionURL = b.publicURL + "/sub/" + v.SubToken
	}
	return account
}

// sender returns the user linked to a Telegram ID. It requires the store lock to be held.
func (b *TelegramBackend) sender(telegramID int64) (*User, error) {
	if i := slices.IndexFunc(b.store.users, func(u *User) bool { return u.TelegramID == telegramID }); telegramID != 0 && i >= 0 {
		return b.store.users[i], nil
	}
	return nil, tgbot.UserError("You have no subscription yet. Send /start to get one.")
}

// Start implements tgbot.Backend.
func (b *TelegramBackend) Start(_ context.Context, telegramID int64, code string) (tgbot.Account, bool, error) {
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
	plan, ok := s.ledger.FreePlan()
	if !ok {
		return tgbot.Account{}, false, tgbot.UserError("There is no free plan at the moment. Please contact the administrator.")
	}
	// Named after the ID, not after the Telegram username, which can change and could
	// imitate another user.
	username := "tg_" + strconv.FormatInt(telegramID, 10)
	if slices.ContainsFunc(s.users, func(u *User) bool { return u.Username == username }) {
		return tgbot.Account{}, false, tgbot.UserError("Your account name is taken. Please contact the administrator.")
	}
	// The last check, because a claim cannot be undone.
	if err := s.freePlans.Claim(telegramID); errors.Is(err, billing.ErrFreePlanUsed) {
		return tgbot.Account{}, false, tgbot.UserError("You have already used the free plan. Please contact the administrator.")
	} else if err != nil {
		return tgbot.Account{}, false, err
	}
	delete(s.invites, code)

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
	details["username"], details["plan_id"] = username, plan.ID
	s.record("user.create", "user", u.ID, telegramActor(telegramID), details)
	s.publishUser(webhooks.EventUserCreated, u, nil)
	return b.account(u), true, nil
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
	s.extendAs("user.extend", s.users[i], days, telegramActor(adminID))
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
