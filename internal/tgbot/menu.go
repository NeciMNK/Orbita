package tgbot

// This file draws the menu of /start and /menu. Every screen is the same message, edited in place,
// so that a chat does not fill up with old keyboards.
//
// Buttons are only a convenience: what a user may do is decided by the Backend, and admin actions
// check the sender again, because a keyboard outlives the rights with which it was sent.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// maxExitButtons stays below the 100 buttons that Telegram accepts per keyboard.
	maxExitButtons = 90
	// maxNodeLines keeps the list of nodes within the 4096 characters of a message.
	maxNodeLines = 40
	// extendTTL ends a forgotten extension, see broadcastTTL.
	extendTTL = 10 * time.Minute
)

// AIExit is a server that a user can choose for AI services.
type AIExit struct {
	Ref         string // stable reference of at most 32 characters, not the internal ID
	Name        string
	CountryCode string // ISO 3166-1 alpha-2, may be empty
	Online      bool
	Selected    bool // the current choice of the user
}

// NodeStatus is the state of a node for admins.
type NodeStatus struct {
	Name        string
	CountryCode string
	Status      string // "online", "degraded" or "offline"
	OnlineUsers int
	CPUPercent  float64
	RAMPercent  float64
}

// remindChoices are the days before the end of the term that the menu offers; /remind takes any.
var remindChoices = []int{1, 3, 7}

// backKeys leads from every screen to the menu.
func backKeys() [][]button { return [][]button{{{"⬅️ Меню", "m:menu"}}} }

func (b *Bot) isAdmin(sender int64) bool { return slices.Contains(b.opts.AdminIDs, sender) }

// menuKeys returns the keyboard of the menu. account is nil for an admin without a subscription.
func menuKeys(account *Account, admin bool) [][]button {
	var keys [][]button
	if account != nil {
		keys = append(keys, []button{{"📱 Моя подписка", "m:sub"}}, []button{{"🤖 Выбор сервера ИИ", "m:ai"}})
		if !account.HideBilling {
			keys = append(keys, []button{{"💳 В кредит", "m:credit"}}, []button{{"🔔 Напоминания об оплате", "m:remind"}})
		}
		keys = append(keys, []button{{"🎁 Пригласить друга", "m:invite"}, {"❓ Помощь", "m:help"}})
	}
	if admin {
		keys = append(keys, []button{{"📢 Рассылка по группам", "m:broadcast"}},
			[]button{{"⏳ Продлить клиента", "m:extend"}, {"🖥 Статус нод", "m:nodes"}})
	}
	return keys
}

// menu implements "/menu".
func (b *Bot) menu(ctx context.Context, sender int64) (answer, error) {
	account, err := b.opts.Backend.Status(ctx, sender)
	var refusal UserError
	switch {
	case err == nil:
		return answer{text: "Меню. Выберите действие:", keys: menuKeys(&account, b.isAdmin(sender))}, nil
	case errors.As(err, &refusal) && b.isAdmin(sender):
		return answer{text: "Меню администратора:", keys: menuKeys(nil, true)}, nil
	}
	return answer{}, err
}

// pressMenu handles the buttons "m:<screen>[:<argument>]".
func (b *Bot) pressMenu(ctx context.Context, sender int64, data string) (answer, error) {
	screen, arg, _ := strings.Cut(data, ":")
	switch screen {
	case "menu":
		delete(b.extending, sender)
		return b.menu(ctx, sender)
	case "ai":
		return b.exitScreen(ctx, sender)
	case "invite":
		text, err := b.invite(ctx, sender)
		return answer{text: text, keys: backKeys()}, err
	case "broadcast":
		return b.startBroadcast(ctx, sender)
	case "extend":
		return b.startExtend(sender)
	case "nodes":
		return b.nodeScreen(ctx, sender)
	}
	account, err := b.opts.Backend.Status(ctx, sender)
	if err != nil {
		return answer{}, err
	}
	switch screen {
	case "sub":
		return answer{text: describeSubscription(account), keys: backKeys()}, nil
	case "help":
		return answer{text: helpText(account.HideBilling), keys: backKeys()}, nil
	case "credit":
		return b.creditScreen(ctx, sender, account, arg == "yes")
	case "remind":
		return b.remindScreen(ctx, sender, account, arg)
	}
	return answer{}, errors.New("unexpected menu button")
}

// creditScreen asks before it takes the credit, as there is only one per 30 days.
func (b *Bot) creditScreen(ctx context.Context, sender int64, account Account, confirmed bool) (answer, error) {
	if account.HideBilling {
		return answer{}, UserError("Вам не нужно платить, поэтому кредит не нужен.")
	}
	if !confirmed {
		return answer{
			text: "Продлить подписку сейчас и оплатить позже? Это можно сделать один раз в 30 дней.",
			keys: append([][]button{{{"✅ Продлить в кредит", "m:credit:yes"}}}, backKeys()...),
		}, nil
	}
	account, err := b.opts.Backend.Credit(ctx, sender)
	if err != nil {
		return answer{}, err
	}
	return answer{text: "Подписка продлена. Пожалуйста, оплатите её позже.\n\n" + describeSubscription(account), keys: backKeys()}, nil
}

func (b *Bot) remindScreen(ctx context.Context, sender int64, account Account, arg string) (answer, error) {
	if account.HideBilling {
		return answer{}, UserError("Вам не нужно платить, поэтому напоминать не о чем.")
	}
	if arg == "" {
		row := make([]button, 0, len(remindChoices))
		for _, days := range remindChoices {
			row = append(row, button{fmt.Sprintf("За %d дн.", days), fmt.Sprintf("m:remind:%d", days)})
		}
		return answer{
			text: "За сколько дней до окончания подписки напомнить об оплате?",
			keys: append([][]button{row, {{"🔕 Не напоминать", "m:remind:0"}}}, backKeys()...),
		}, nil
	}
	days, err := strconv.Atoi(arg)
	if err != nil {
		return answer{}, errors.New("unexpected reminder button")
	}
	if err := b.opts.Backend.SetReminder(ctx, sender, days); err != nil {
		return answer{}, err
	}
	text := "Напоминания об оплате выключены."
	if days > 0 {
		text = fmt.Sprintf("Напомню об оплате за %d дн. до окончания подписки.", days)
	}
	return answer{text: text, keys: backKeys()}, nil
}

// exitScreen lists the servers for AI services.
func (b *Bot) exitScreen(ctx context.Context, sender int64) (answer, error) {
	exits, err := b.opts.Backend.AIExits(ctx, sender)
	if err != nil {
		return answer{}, err
	}
	out := answer{text: "Через какой сервер открывать сайты ИИ (ChatGPT, Claude, Gemini и другие)?\n\n" +
		"Постоянный сервер даёт постоянный адрес, поэтому такие сайты реже просят войти снова. На остальной трафик выбор не влияет."}
	pinned := false
	for _, e := range exits[:min(len(exits), maxExitButtons)] {
		text := strings.TrimSpace(flag(e.CountryCode) + " " + e.Name)
		if !e.Online {
			text += " (недоступен)"
		}
		if e.Selected {
			text, pinned = "✅ "+text, true
		}
		out.keys = append(out.keys, []button{{text, "ai:" + e.Ref}})
	}
	if len(exits) == 0 {
		out.text = "Сейчас нет серверов, которые можно выбрать для сайтов ИИ."
	} else {
		text := "Автоматически"
		if !pinned {
			text = "✅ " + text
		}
		out.keys = append(out.keys, []button{{text, "ai:"}})
	}
	out.keys = append(out.keys, backKeys()...)
	return out, nil
}

// pressExit handles the buttons "ai:<ref>"; an empty reference removes the choice.
func (b *Bot) pressExit(ctx context.Context, sender int64, ref string) (answer, error) {
	if err := b.opts.Backend.SetAIExit(ctx, sender, ref); err != nil {
		return answer{}, err
	}
	out, err := b.exitScreen(ctx, sender) // shows the new state
	if err == nil {
		out.text = "Готово, изменение подействует в течение минуты.\n\n" + out.text
	}
	return out, err
}

// startExtend asks an admin for the name and the days of an extension, which the next message
// contains; see takeExtend.
func (b *Bot) startExtend(sender int64) (answer, error) {
	if !b.isAdmin(sender) {
		return answer{}, UserError("This command is for administrators only.")
	}
	delete(b.broadcasts, sender) // two questions at once would make the next message ambiguous
	b.extending[sender] = b.now()
	return answer{text: "Отправьте имя клиента и число дней, например: ivan 30\n\n/cancel отменяет.", keys: backKeys()}, nil
}

// takeExtend takes the message after startExtend. It reports false if none is expected. After a
// mistake the admin can simply try again.
func (b *Bot) takeExtend(ctx context.Context, sender int64, text string) (answer, bool) {
	since, ok := b.extending[sender]
	if !ok {
		return answer{}, false
	}
	if b.now().Sub(since) > extendTTL {
		delete(b.extending, sender)
		return answer{}, false
	}
	out, err := b.extend(ctx, sender, strings.TrimSpace(text))
	if err != nil {
		return answer{text: b.explain("extend", sender, err), keys: backKeys()}, true
	}
	delete(b.extending, sender)
	return answer{text: out, keys: backKeys()}, true
}

func (b *Bot) nodeScreen(ctx context.Context, sender int64) (answer, error) {
	if !b.isAdmin(sender) {
		return answer{}, UserError("This command is for administrators only.")
	}
	nodes, err := b.opts.Backend.NodeStatuses(ctx)
	if err != nil {
		return answer{}, err
	}
	lines := []string{"Статус нод:"}
	for _, n := range nodes[:min(len(nodes), maxNodeLines)] {
		mark := map[string]string{"online": "🟢", "degraded": "🟡"}[n.Status]
		if mark == "" {
			mark = "🔴"
		}
		line := strings.TrimSpace(mark+" "+flag(n.CountryCode)) + " " + n.Name
		if n.Status != "offline" {
			line += fmt.Sprintf(" – %d онлайн, CPU %.0f%%, RAM %.0f%%", n.OnlineUsers, n.CPUPercent, n.RAMPercent)
		}
		lines = append(lines, line)
	}
	if rest := len(nodes) - maxNodeLines; rest > 0 {
		lines = append(lines, fmt.Sprintf("… и ещё %d", rest))
	}
	if len(nodes) == 0 {
		lines = append(lines, "нод пока нет")
	}
	return answer{
		text: strings.Join(lines, "\n"), keys: append([][]button{{{"🔄 Обновить", "m:nodes"}}}, backKeys()...),
	}, nil
}

// describeSubscription is the private view of an account including its link. It must only be shown
// to the owner of the account; see describe for everybody else.
func describeSubscription(a Account) string {
	status := map[string]string{
		"active": "активна", "disabled": "отключена", "expired": "истекла", "limited": "трафик исчерпан",
	}[a.Status]
	if status == "" {
		status = a.Status
	}
	traffic := formatBytes(a.TrafficUsedBytes) + ", без ограничений"
	if a.TrafficLimitBytes > 0 {
		traffic = formatBytes(a.TrafficUsedBytes) + " из " + formatBytes(a.TrafficLimitBytes)
	}
	expiry := "бессрочно"
	if a.ExpireAt != nil {
		expiry = "до " + a.ExpireAt.UTC().Format(timeFormat)
	}
	link := "Ссылку на подписку можно получить у администратора."
	if a.SubscriptionURL != "" {
		link = "Ваша личная ссылка, не передавайте её никому:\n" + a.SubscriptionURL
	}
	return fmt.Sprintf("Подписка: %s\nСтатус: %s\nТрафик: %s\nСрок: %s\n\n%s", a.Username, status, traffic, expiry, link)
}

// flag returns the emoji of a country, which consists of two regional indicator symbols, or an
// empty string.
func flag(countryCode string) string {
	if len(countryCode) != 2 || !utf8.ValidString(countryCode) {
		return ""
	}
	out := ""
	for _, r := range strings.ToUpper(countryCode) {
		if r < 'A' || r > 'Z' {
			return ""
		}
		out += string(0x1F1E6 + r - 'A')
	}
	return out
}
