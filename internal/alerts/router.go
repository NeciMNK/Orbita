package alerts

import (
	"context"
	"log/slog"
	"slices"

	"github.com/NeciMNK/orbita/internal/ports"
)

// Messenger sends a text to Telegram users. *tgbot.Bot implements it.
type Messenger interface {
	SendText(ctx context.Context, telegramID int64, text string) error
}

// Directory finds the Telegram accounts of clients. Clients without one are left out.
type Directory interface {
	TelegramIDs(squadIDs, userIDs []string) []int64
}

// Router delivers alerts. Admins receive every alert through Webhooks and Telegram, clients
// only those of a route that names them. All fields except Directory are optional.
type Router struct {
	Webhooks  ports.Notifier
	Messenger Messenger
	AdminIDs  []int64 // Telegram IDs
	Directory Directory
	Logger    *slog.Logger // defaults to slog.Default()
}

// Deliver sends an alert to everybody concerned, each account once. A failed delivery is
// logged and does not stop the others. It may take long and must not be called with a lock.
func (r Router) Deliver(ctx context.Context, config Config, a Alert) {
	logger := r.Logger
	if logger == nil {
		logger = slog.Default()
	}
	level := slog.LevelInfo
	switch a.Severity {
	case ports.SeverityWarning:
		level = slog.LevelWarn
	case ports.SeverityCritical:
		level = slog.LevelError
	}
	logger.Log(ctx, level, a.Message, "event", a.Event, "node_id", a.NodeID)

	if r.Webhooks != nil {
		n := ports.Notification{Event: string(a.Event), Severity: a.Severity, Message: a.Message, At: a.At}
		if err := r.Webhooks.Notify(ctx, n); err != nil {
			logger.Error("deliver alert to webhooks", "event", a.Event, "error", err)
		}
	}
	if r.Messenger == nil {
		return
	}
	targets := slices.Clone(r.AdminIDs)
	for _, route := range config.Routes {
		if slices.Contains(route.Events, a.Event) {
			targets = append(targets, r.Directory.TelegramIDs(route.SquadIDs, route.UserIDs)...)
		}
	}
	slices.Sort(targets)
	for _, id := range slices.Compact(targets) {
		if err := r.Messenger.SendText(ctx, id, a.Message); err != nil {
			logger.Error("deliver alert to Telegram", "event", a.Event, "telegram_id", id, "error", err)
		}
	}
}
