package tgbot

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// remindInterval is the pause between two checks for due reminders.
const remindInterval = 5 * time.Minute

// Reminder is a user whose term ends soon.
type Reminder struct {
	UserID     string // opaque for the bot
	TelegramID int64
	ExpireAt   time.Time
}

// remind implements "/remind <days>".
func (b *Bot) remind(ctx context.Context, sender int64, args string) (string, error) {
	days := 0
	if !strings.EqualFold(args, "off") {
		var err error
		if days, err = strconv.Atoi(args); err != nil {
			return "", UserError("Usage: /remind <days>, for example /remind 3. Use /remind 0 to turn reminders off.")
		}
	}
	if err := b.opts.Backend.SetReminder(ctx, sender, days); err != nil {
		return "", err
	}
	if days == 0 {
		return "Payment reminders are off.", nil
	}
	return fmt.Sprintf("I will remind you %d days before your subscription ends.", days), nil
}

// RunReminders sends due payment reminders until ctx ends. It may run next to Run.
func (b *Bot) RunReminders(ctx context.Context) {
	for {
		b.sendReminders(ctx)
		if !sleep(ctx, remindInterval) {
			return
		}
	}
}

// sendReminders sends each due reminder once. After a temporary error it stays due. A user
// who blocked the bot counts as reminded, or the bot would try again every few minutes.
func (b *Bot) sendReminders(ctx context.Context) {
	due, err := b.opts.Backend.DueReminders(ctx)
	if err != nil {
		b.opts.Logger.Error("find due reminders", "error", err)
		return
	}
	for _, r := range due {
		err := b.SendText(ctx, r.TelegramID, fmt.Sprintf(
			"Your subscription ends on %s. Please pay in time to stay connected.\n\n/status shows your subscription, /remind changes these reminders.",
			r.ExpireAt.UTC().Format(timeFormat)))
		if err != nil {
			b.opts.Logger.Warn("send payment reminder", "telegram_id", r.TelegramID, "error", err)
			if !permanent(err) {
				continue
			}
		}
		if err := b.opts.Backend.ReminderSent(ctx, r); err != nil {
			b.opts.Logger.Error("note payment reminder", "error", err)
		}
		if !sleep(ctx, broadcastPause) {
			return
		}
	}
}
