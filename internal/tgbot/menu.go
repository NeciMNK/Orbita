package tgbot

// This file draws the menu of /start and /menu: a home screen with a summary of the account, and
// the screens behind its buttons, among them a guide for people who connect for the first time. Every screen is the same message, edited in place, so that a chat
// does not fill up with old keyboards. Only the subscription, a QR code with the link below it, is a
// message of its own, as a text message cannot become a photo.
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

// menuKeys returns the keyboard of the home screen. account is nil for an admin without a
// subscription. Keyboards of older versions are still in chats, so "m:sub" keeps its name, and
// pressMenu also accepts their button "m:qr".
func menuKeys(account *Account, admin bool) [][]button {
	var keys [][]button
	if account != nil {
		keys = append(keys, []button{{"🔗 Подписка", "m:sub"}},
			[]button{{"📱 Как подключить", "m:guide"}},
			[]button{{"🤖 Выбор сервера ИИ", "m:ai"}, {"🎁 Пригласить друга", "m:invite"}})
		if !account.HideBilling {
			keys = append(keys, []button{{"💳 В кредит", "m:credit"}, {"🔔 Напоминания", "m:remind"}})
		}
		// Drawing the home screen again reads the account again, so refreshing needs no screen of its own.
		keys = append(keys, []button{{"🔄 Обновить", "m:menu"}, {"❓ Помощь", "m:help"}})
	}
	if admin {
		keys = append(keys, []button{{"📢 Рассылка", "m:broadcast"}, {"📊 Трафик клиентов", "m:traffic"}},
			[]button{{"⏳ Продлить клиента", "m:extend"}, {"🖥 Статус нод", "m:nodes"}})
	}
	return keys
}

// home returns the home screen of an account.
func (b *Bot) home(account Account, sender int64) answer {
	return answer{text: homeCard(account, b.now()), keys: menuKeys(&account, b.isAdmin(sender))}
}

// menu implements "/menu".
func (b *Bot) menu(ctx context.Context, sender int64) (answer, error) {
	account, err := b.opts.Backend.Status(ctx, sender)
	var refusal UserError
	switch {
	case err == nil:
		return b.home(account, sender), nil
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
	case "close_qr":
		return answer{deleteMsg: true}, nil
	case "ai":
		return b.exitScreen(ctx, sender)
	case "invite":
		text, err := b.invite(ctx, sender)
		return answer{text: text, keys: backKeys()}, err
	case "broadcast":
		return b.startBroadcast(ctx, sender)
	case "traffic":
		return b.trafficScreen(ctx, sender)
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
	case "sub", "qr":
		return b.linkScreen(account)
	case "guide":
		return guideScreen(), nil
	case "help":
		return answer{text: helpText(account.HideBilling), keys: backKeys()}, nil
	case "credit":
		return b.creditScreen(ctx, sender, account, arg == "yes")
	case "remind":
		return b.remindScreen(ctx, sender, account, arg)
	}
	return answer{}, errors.New("unexpected menu button")
}

// guideText explains the first connection. Apps without a link are named by the store only: a
// wrong address would send beginners to an impostor.
const guideText = `📱 Как подключить

1. Установите приложение:
• iPhone и iPad – Happ или v2rayTUN (App Store)
• Android – Happ, v2rayTUN или Hiddify (Google Play)
• Windows – Happ, Hiddify или Clash Verge
• macOS – Happ, Hiddify или Clash Verge

2. Скопируйте ссылку подписки и добавьте её в приложение из буфера обмена. Или отсканируйте QR-код в приложении.

3. Нажмите «Подключить» и разрешите создать VPN-подключение, если телефон или компьютер об этом спросит.

Где скачать:
Happ: https://www.happ.su/main
Hiddify: https://github.com/hiddify/hiddify-app/releases
Clash Verge: https://github.com/clash-verge-rev/clash-verge-rev/releases`

// guideScreen is the guide with the button that its second step needs. It contains no link of
// the user, so that it can be forwarded safely.
func guideScreen() answer {
	return answer{text: guideText, keys: append([][]button{{{"🔗 Подписка", "m:sub"}}}, backKeys()...)}
}

// guideHint leads from the link to the guide.
const guideHint = "\n\nНет приложения? Откройте «Как подключить» в меню."

// linkScreen shows the subscription as a QR code with the link below it, which a tap copies. The link
// is a credential, so account must be that of the person who asks.
func (b *Bot) linkScreen(account Account) (answer, error) {
	link := account.SubscriptionURL
	if link == "" {
		return answer{}, UserError("Ссылку на подписку можно получить у администратора.")
	}
	out := answer{
		text: "Ваша личная ссылка, не передавайте её никому. Отсканируйте QR-код в приложении или нажмите на ссылку, чтобы скопировать:\n\n" +
			link + guideHint,
		code: link,
	}
	image, err := qrPNG(link)
	if err != nil {
		// Long addresses do not fit into the code. The link alone is enough to connect.
		b.opts.Logger.Warn("draw the QR code of a subscription link", "error", err)
		out.text = "Ваша личная ссылка, не передавайте её никому. Нажмите, чтобы скопировать:\n\n" + link + guideHint
		out.keys = backKeys()
		return out, nil
	}
	out.photo, out.keys = image, [][]button{{{"⬅️ Назад", "m:close_qr"}}}
	return out, nil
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
	return answer{text: "Подписка продлена. Пожалуйста, оплатите её позже.\n\n" + homeCard(account, b.now()), keys: backKeys()}, nil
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
	setErr := b.opts.Backend.SetAIExit(ctx, sender, ref)
	var refusal UserError
	if setErr != nil && !errors.As(setErr, &refusal) {
		return answer{}, setErr
	}
	out, err := b.exitScreen(ctx, sender) // shows the new state
	switch {
	case setErr != nil && err != nil:
		return answer{}, setErr // the refusal says more than the failure to draw the list
	case err != nil:
		return answer{}, err
	case setErr != nil:
		// The server went down since the list was drawn, for example. The fresh list lets the user
		// pick another one at once.
		out.text = refusal.Error() + "\n\n" + out.text
	default:
		out.text = "Готово, изменение подействует в течение минуты.\n\n" + out.text
	}
	return out, nil
}

// startExtend asks an admin for the name and the days of an extension, which the next message
// contains; see takeExtend.
func (b *Bot) startExtend(sender int64) (answer, error) {
	if !b.isAdmin(sender) {
		return answer{}, errAdminOnly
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
		return answer{}, errAdminOnly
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

// trafficScreen shows per-client traffic consumption sorted by highest usage first (admin only).
func (b *Bot) trafficScreen(ctx context.Context, sender int64) (answer, error) {
	if !b.isAdmin(sender) {
		return answer{}, errAdminOnly
	}
	extras, ok := b.opts.Backend.(AdminExtras)
	if !ok {
		return answer{}, UserError("Просмотр трафика клиентов недоступен.")
	}
	rows, err := extras.ClientTraffic(ctx)
	if err != nil {
		return answer{}, err
	}
	var total int64
	for _, r := range rows {
		total += r.TrafficUsedBytes
	}
	lines := []string{fmt.Sprintf("📊 Трафик клиентов (всего: %s, клиентов: %d):", formatBytes(total), len(rows))}
	const maxTrafficLines = 30
	for i, r := range rows[:min(len(rows), maxTrafficLines)] {
		limit := "безлимит"
		if r.TrafficLimitBytes > 0 {
			limit = formatBytes(r.TrafficLimitBytes)
		}
		lines = append(lines, fmt.Sprintf("%d. %s — %s / %s", i+1, r.Username, formatBytes(r.TrafficUsedBytes), limit))
	}
	if rest := len(rows) - maxTrafficLines; rest > 0 {
		lines = append(lines, fmt.Sprintf("… и ещё %d", rest))
	}
	if len(rows) == 0 {
		lines = append(lines, "клиентов пока нет")
	}
	return answer{
		text: strings.Join(lines, "\n"),
		keys: append([][]button{{{"🔄 Обновить", "m:traffic"}}}, backKeys()...),
	}, nil
}

// statusText returns the name of an account status, or the status itself if it is unknown.
func statusText(status string) string {
	switch status {
	case "active":
		return "🟢 активна"
	case "disabled":
		return "⛔ отключена"
	case "expired":
		return "🔴 истекла"
	case "limited":
		return "🟠 трафик исчерпан"
	}
	return status
}

// expiryText returns the end of a term; nil means that there is none.
func expiryText(expireAt *time.Time) string {
	if expireAt == nil {
		return "бессрочно"
	}
	return "до " + expireAt.UTC().Format(timeFormat)
}

// homeCard is the summary on the home screen. It contains neither the link, which would stay
// visible in the chat, nor the connections, which would bury the summary.
func homeCard(a Account, now time.Time) string {
	status := statusText(a.Status)
	switch {
	case a.Status != "active" || a.HideBilling: // a grace period or plan is about payments
	case a.FreePlan:
		status = "🆓 бесплатный тариф"
	case a.ExpireAt != nil && !a.ExpireAt.After(now):
		// The panel keeps an account active after its expiry only during the grace days.
		status = "🟡 льготный период, пора оплатить"
	}
	traffic := formatBytes(a.TrafficUsedBytes) + ", без ограничений"
	if a.TrafficLimitBytes > 0 {
		traffic = formatBytes(a.TrafficUsedBytes) + " из " + formatBytes(a.TrafficLimitBytes)
	}
	return fmt.Sprintf("👤 %s\nСтатус: %s\nТрафик: %s\nСрок: %s", a.Username, status, traffic, expiryText(a.ExpireAt))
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
