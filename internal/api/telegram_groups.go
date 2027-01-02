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
func (b *TelegramBackend) StartBroadcast(ctx context.Context, adminID int64, groupIDs []string) ([]int64, error) {
	return b.StartDirectBroadcast(ctx, adminID, groupIDs, nil)
}

// BroadcastUsers implements tgbot.AdminExtras, returning all clients with a linked Telegram account.
func (b *TelegramBackend) BroadcastUsers(context.Context) ([]tgbot.RecipientUser, error) {
	s := b.store
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]tgbot.RecipientUser, 0, len(s.users))
	for _, u := range s.users {
		if u.TelegramID != 0 {
			out = append(out, tgbot.RecipientUser{ID: u.ID, Username: u.Username, TelegramID: u.TelegramID})
		}
	}
	slices.SortFunc(out, func(a, b tgbot.RecipientUser) int { return strings.Compare(a.Username, b.Username) })
	return out, nil
}

// StartDirectBroadcast implements tgbot.AdminExtras for broadcasts targeting groups, specific users, or both.
func (b *TelegramBackend) StartDirectBroadcast(_ context.Context, adminID int64, groupIDs, userIDs []string) ([]int64, error) {
	recipients := b.store.TelegramIDs(groupIDs, userIDs)
	slices.Sort(recipients)
	recipients = slices.Compact(recipients)
	b.store.mu.Lock()
	defer b.store.unlock()
	// Without the text, which may be personal and is in the chat of the admin anyway.
	b.store.record("telegram.broadcast", "squad", "", telegramActor(adminID),
		map[string]any{"squad_ids": groupIDs, "user_ids": userIDs, "recipients": len(recipients)})
	return recipients, nil
}

// ClientTraffic implements tgbot.AdminExtras, returning clients sorted by highest traffic consumption first.
func (b *TelegramBackend) ClientTraffic(context.Context) ([]tgbot.ClientTrafficRow, error) {
	s := b.store
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]tgbot.ClientTrafficRow, 0, len(s.users))
	for _, u := range s.users {
		out = append(out, tgbot.ClientTrafficRow{
			Username:          u.Username,
			Status:            string(u.Status),
			TrafficUsedBytes:  u.TrafficUsedBytes,
			TrafficLimitBytes: u.TrafficLimitBytes,
		})
	}
	slices.SortFunc(out, func(a, b tgbot.ClientTrafficRow) int {
		if a.TrafficUsedBytes != b.TrafficUsedBytes {
			if a.TrafficUsedBytes > b.TrafficUsedBytes {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Username, b.Username)
	})
	return out, nil
}

// SetReminder implements tgbot.Backend.
func (b *TelegramBackend) SetReminder(_ context.Context, telegramID int64, days int) error {
	if err := checkRemindDays(days); err != nil {
		return tgbot.UserError(fmt.Sprintf("Укажите число дней от 0 до %d.", maxRemindDays))
	}
	s := b.store
	s.mu.Lock()
	defer s.unlock()
	u, err := b.sender(telegramID)
	if err != nil {
		return err
	}
	if policy := s.policyFor(u.ID); days > 0 && (policy.HideBilling || policy.UnlimitedWhileMember) {
		return tgbot.UserError("Вам не нужно платить, поэтому напоминать не о чем.")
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
		return tgbot.UserError("Ваш сервер снова доступен, ничего менять не нужно.")
	} else if err != nil {
		return err
	}
	return nil
}
