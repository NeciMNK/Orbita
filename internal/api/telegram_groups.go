package api

// This file implements the parts of tgbot.Backend for broadcasts, payment reminders and
// outages of pinned exits.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/NeciMNK/orbita/internal/tgbot"
)

// BroadcastGroups implements tgbot.Backend. Only members with a Telegram account count,
// because nobody else can receive a message.
func (b *TelegramBackend) BroadcastGroups(context.Context) ([]tgbot.Group, error) {
	s := b.store
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]tgbot.Group, 0, len(s.squads))
	for _, squad := range s.squads {
		g := tgbot.Group{ID: squad.ID, Name: squad.Name}
		for _, u := range s.users {
			if u.TelegramID != 0 && squad.members[u.ID] {
				g.Members++
			}
		}
		out = append(out, g)
	}
	slices.SortFunc(out, func(a, b tgbot.Group) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// StartBroadcast implements tgbot.Backend.
func (b *TelegramBackend) StartBroadcast(_ context.Context, adminID int64, groupIDs []string) ([]int64, error) {
	recipients := b.store.TelegramIDs(groupIDs, nil)
	slices.Sort(recipients)
	recipients = slices.Compact(recipients)
	b.store.mu.Lock()
	defer b.store.unlock()
	// Without the text, which may be personal and is in the chat of the admin anyway.
	b.store.record("telegram.broadcast", "squad", "", telegramActor(adminID),
		map[string]any{"squad_ids": groupIDs, "recipients": len(recipients)})
	return recipients, nil
}

// SetReminder implements tgbot.Backend.
func (b *TelegramBackend) SetReminder(_ context.Context, telegramID int64, days int) error {
	if err := checkRemindDays(days); err != nil {
		return tgbot.UserError(fmt.Sprintf("Choose a number of days between 0 and %d.", maxRemindDays))
	}
	s := b.store
	s.mu.Lock()
	defer s.unlock()
	u, err := b.sender(telegramID)
	if err != nil {
		return err
	}
	if policy := s.policyFor(u.ID); days > 0 && (policy.HideBilling || policy.UnlimitedWhileMember) {
		return tgbot.UserError("You do not have to pay, so there is nothing to remind you of.")
	}
	u.RemindDaysBefore = &days
	s.record("user.remind_days", "user", u.ID, telegramActor(telegramID), map[string]any{"days": days})
	return nil
}

// DueReminders implements tgbot.Backend.
func (b *TelegramBackend) DueReminders(context.Context) ([]tgbot.Reminder, error) {
	due := b.store.dueReminders()
	out := make([]tgbot.Reminder, len(due))
	for i, r := range due {
		out[i] = tgbot.Reminder{UserID: r.userID, TelegramID: r.telegramID, ExpireAt: r.expireAt}
	}
	return out, nil
}

// ReminderSent implements tgbot.Backend.
func (b *TelegramBackend) ReminderSent(_ context.Context, r tgbot.Reminder) error {
	return b.store.markReminded(r.UserID, r.ExpireAt)
}

// AnswerPinOutage implements tgbot.Backend.
func (b *TelegramBackend) AnswerPinOutage(_ context.Context, telegramID int64, ref string, switchNow bool) error {
	s := b.store
	s.mu.Lock()
	defer s.unlock()
	u, err := b.sender(telegramID)
	if err != nil {
		return err
	}
	if err := s.answerPinOutage(u, ref, switchNow, telegramActor(telegramID)); errors.Is(err, errPinOver) {
		return tgbot.UserError("Your server is available again, so nothing needs to be changed.")
	} else if err != nil {
		return err
	}
	return nil
}
