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
func backKeys(t *Texts) [][]button { return [][]button{{{t.BtnMenu, "m:menu"}}} }

func (b *Bot) isAdmin(sender int64) bool { return slices.Contains(b.opts.AdminIDs, sender) }

// menuKeys returns the keyboard of the home screen. account is nil for an admin without a
// subscription. Keyboards of older versions are still in chats, so "m:sub" keeps its name, and
// pressMenu also accepts their button "m:qr".
func (b *Bot) menuKeys(t *Texts, account *Account, admin bool) [][]button {
	var keys [][]button
	if account != nil {
		keys = append(keys, []button{{t.BtnSub, "m:sub"}},
			[]button{{t.BtnGuide, "m:guide"}},
			[]button{{t.BtnAI, "m:ai"}, {t.BtnInvite, "m:invite"}})
		if !account.HideBilling {
			keys = append(keys, []button{{t.BtnCredit, "m:credit"}, {t.BtnRemind, "m:remind"}})
		}
		// Drawing the home screen again reads the account again, so refreshing needs no screen of its own.
		keys = append(keys, []button{{t.BtnRefresh, "m:menu"}, {t.BtnHelp, "m:help"}})
	}
	if b.multilingual() {
		keys = append(keys, []button{{t.BtnLang, "m:lang"}})
	}
	if admin {
		if _, ok := b.opts.Backend.(PaymentApprovalBackend); ok {
			keys = append(keys, []button{{t.BtnPending, "m:pending"}})
		}
		keys = append(keys, []button{{t.BtnBroadcast, "m:broadcast"}, {t.BtnTraffic, "m:traffic"}},
			[]button{{t.BtnExtend, "m:extend"}, {t.BtnNodes, "m:nodes"}})
	}
	return keys
}

// home returns the home screen of an account.
func (b *Bot) home(t *Texts, account Account, sender int64) answer {
	return answer{text: homeCard(t, account, b.now()), keys: b.menuKeys(t, &account, b.isAdmin(sender))}
}

// menu implements "/menu".
func (b *Bot) menu(ctx context.Context, sender int64) (answer, error) {
	t := b.texts(ctx, sender)
	account, err := b.opts.Backend.Status(ctx, sender)
	var refusal UserError
	switch {
	case err == nil:
		return b.home(t, account, sender), nil
	case errors.As(err, &refusal) && b.isAdmin(sender):
		return answer{text: t.AdminMenu, keys: b.menuKeys(t, nil, true)}, nil
	}
	return answer{}, err
}

// pressMenu handles the buttons "m:<screen>[:<argument>]".
func (b *Bot) pressMenu(ctx context.Context, sender int64, data string) (answer, error) {
	screen, arg, _ := strings.Cut(data, ":")
	t := b.texts(ctx, sender)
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
		return answer{text: text, keys: backKeys(t)}, err
	case "broadcast":
		return b.startBroadcast(ctx, sender)
	case "traffic":
		return b.trafficScreen(ctx, sender)
	case "extend":
		return b.startExtend(ctx, sender)
	case "nodes":
		return b.nodeScreen(ctx, sender)
	case "pending":
		return b.pendingScreen(ctx, sender)
	case "lang":
		return b.langCommand(t), nil
	}
	account, err := b.opts.Backend.Status(ctx, sender)
	if err != nil {
		return answer{}, err
	}
	switch screen {
	case "sub", "qr":
		return b.linkScreen(t, account)
	case "guide":
		return guideScreen(t), nil
	case "help":
		return b.helpScreen(t, account.HideBilling), nil
	case "credit":
		return b.creditScreen(ctx, sender, account, arg == "yes")
	case "remind":
		return b.remindScreen(ctx, sender, account, arg)
	}
	return answer{}, errors.New("unexpected menu button")
}

// guideScreen explains the first connection, with the button that its second step needs. It contains
// no link of the user, so that it can be forwarded safely.
func guideScreen(t *Texts) answer {
	return answer{text: t.Guide, keys: append([][]button{{{t.BtnSub, "m:sub"}}}, backKeys(t)...)}
}

// linkScreen shows the subscription as a QR code with the link below it, which a tap copies. The link
// is a credential, so account must be that of the person who asks.
func (b *Bot) linkScreen(t *Texts, account Account) (answer, error) {
	link := account.SubscriptionURL
	if link == "" {
		return answer{}, UserError(t.LinkMissing)
	}
	out := answer{text: fmt.Sprintf(t.LinkQR, link), code: link}
	image, err := qrPNG(link)
	if err != nil {
		// Long addresses do not fit into the code. The link alone is enough to connect.
		b.opts.Logger.Warn("draw the QR code of a subscription link", "error", err)
		out.text, out.keys = fmt.Sprintf(t.LinkText, link), backKeys(t)
		return out, nil
	}
	out.photo, out.keys = image, [][]button{{{t.BtnBack, "m:close_qr"}}}
	return out, nil
}

// creditScreen asks before it takes the credit, as there is only one per 30 days.
func (b *Bot) creditScreen(ctx context.Context, sender int64, account Account, confirmed bool) (answer, error) {
	t := b.texts(ctx, sender)
	if account.HideBilling {
		return answer{}, UserError(t.CreditNotNeeded)
	}
	if !confirmed {
		return answer{
			text: t.CreditAsk,
			keys: append([][]button{{{t.BtnCreditYes, "m:credit:yes"}}}, backKeys(t)...),
		}, nil
	}
	account, err := b.opts.Backend.Credit(ctx, sender)
	if err != nil {
		return answer{}, err
	}
	return answer{text: t.CreditDone + "\n\n" + homeCard(t, account, b.now()), keys: backKeys(t)}, nil
}

func (b *Bot) remindScreen(ctx context.Context, sender int64, account Account, arg string) (answer, error) {
	t := b.texts(ctx, sender)
	if account.HideBilling {
		return answer{}, UserError(t.RemindNotNeeded)
	}
	if arg == "" {
		row := make([]button, 0, len(remindChoices))
		for _, days := range remindChoices {
			row = append(row, button{fmt.Sprintf(t.BtnRemindDays, days), fmt.Sprintf("m:remind:%d", days)})
		}
		return answer{
			text: t.RemindAsk,
			keys: append([][]button{row, {{t.BtnRemindOff, "m:remind:0"}}}, backKeys(t)...),
		}, nil
	}
	days, err := strconv.Atoi(arg)
	if err != nil {
		return answer{}, errors.New("unexpected reminder button")
	}
	if err := b.opts.Backend.SetReminder(ctx, sender, days); err != nil {
		return answer{}, err
	}
	text := t.RemindOff
	if days > 0 {
		text = fmt.Sprintf(t.RemindSet, days)
	}
	return answer{text: text, keys: backKeys(t)}, nil
}

// exitScreen lists the servers for AI services.
func (b *Bot) exitScreen(ctx context.Context, sender int64) (answer, error) {
	exits, err := b.opts.Backend.AIExits(ctx, sender)
	if err != nil {
		return answer{}, err
	}
	t := b.texts(ctx, sender)
	out := answer{text: t.AIAsk}
	pinned := false
	for _, e := range exits[:min(len(exits), maxExitButtons)] {
		text := strings.TrimSpace(flag(e.CountryCode) + " " + e.Name)
		if !e.Online {
			text += " " + t.AIOffline
		}
		if e.Selected {
			text, pinned = "✅ "+text, true
		}
		out.keys = append(out.keys, []button{{text, "ai:" + e.Ref}})
	}
	if len(exits) == 0 {
		out.text = t.AINone
	} else {
		text := t.AIAuto
		if !pinned {
			text = "✅ " + text
		}
		out.keys = append(out.keys, []button{{text, "ai:"}})
	}
	out.keys = append(out.keys, backKeys(t)...)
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
		out.text = b.texts(ctx, sender).AIDone + "\n\n" + out.text
	}
	return out, nil
}

// startExtend asks an admin for the name and the days of an extension, which the next message
// contains; see takeExtend.
func (b *Bot) startExtend(ctx context.Context, sender int64) (answer, error) {
	t := b.texts(ctx, sender)
	if !b.isAdmin(sender) {
		return answer{}, UserError(t.AdminOnly)
	}
	delete(b.broadcasts, sender) // two questions at once would make the next message ambiguous
	b.extending[sender] = b.now()
	return answer{text: t.ExtendAsk, keys: backKeys(t)}, nil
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
	t := b.texts(ctx, sender)
	out, err := b.extend(ctx, sender, strings.TrimSpace(text))
	if err != nil {
		return answer{text: b.explain(ctx, "extend", sender, err), keys: backKeys(t)}, true
	}
	delete(b.extending, sender)
	return answer{text: out, keys: backKeys(t)}, true
}

func (b *Bot) nodeScreen(ctx context.Context, sender int64) (answer, error) {
	t := b.texts(ctx, sender)
	if !b.isAdmin(sender) {
		return answer{}, UserError(t.AdminOnly)
	}
	nodes, err := b.opts.Backend.NodeStatuses(ctx)
	if err != nil {
		return answer{}, err
	}
	lines := []string{t.NodesTitle}
	for _, n := range nodes[:min(len(nodes), maxNodeLines)] {
		mark := map[string]string{"online": "🟢", "degraded": "🟡"}[n.Status]
		if mark == "" {
			mark = "🔴"
		}
		line := strings.TrimSpace(mark+" "+flag(n.CountryCode)) + " " + n.Name
		if n.Status != "offline" {
			line += fmt.Sprintf(t.NodeLoad, n.OnlineUsers, n.CPUPercent, n.RAMPercent)
		}
		lines = append(lines, line)
	}
	if rest := len(nodes) - maxNodeLines; rest > 0 {
		lines = append(lines, fmt.Sprintf(t.More, rest))
	}
	if len(nodes) == 0 {
		lines = append(lines, t.NodesNone)
	}
	return answer{
		text: strings.Join(lines, "\n"), keys: append([][]button{{{t.BtnRefresh, "m:nodes"}}}, backKeys(t)...),
	}, nil
}

// trafficScreen shows per-client traffic consumption sorted by highest usage first (admin only).
func (b *Bot) trafficScreen(ctx context.Context, sender int64) (answer, error) {
	t := b.texts(ctx, sender)
	if !b.isAdmin(sender) {
		return answer{}, UserError(t.AdminOnly)
	}
	extras, ok := b.opts.Backend.(AdminExtras)
	if !ok {
		return answer{}, UserError(t.TrafficUnavailable)
	}
	rows, err := extras.ClientTraffic(ctx)
	if err != nil {
		return answer{}, err
	}
	var total int64
	for _, r := range rows {
		total += r.TrafficUsedBytes
	}
	lines := []string{fmt.Sprintf(t.TrafficTitle, formatBytes(total), len(rows))}
	const maxTrafficLines = 30
	for i, r := range rows[:min(len(rows), maxTrafficLines)] {
		limit := t.TrafficUnlimited
		if r.TrafficLimitBytes > 0 {
			limit = formatBytes(r.TrafficLimitBytes)
		}
		lines = append(lines, fmt.Sprintf("%d. %s — %s / %s", i+1, r.Username, formatBytes(r.TrafficUsedBytes), limit))
	}
	if rest := len(rows) - maxTrafficLines; rest > 0 {
		lines = append(lines, fmt.Sprintf(t.More, rest))
	}
	if len(rows) == 0 {
		lines = append(lines, t.TrafficNone)
	}
	return answer{
		text: strings.Join(lines, "\n"),
		keys: append([][]button{{{t.BtnRefresh, "m:traffic"}}}, backKeys(t)...),
	}, nil
}

// statusText returns the name of an account status, or the status itself if it is unknown.
func statusText(t *Texts, status string) string {
	switch status {
	case "active":
		return t.StatusActive
	case "disabled":
		return t.StatusDisabled
	case "expired":
		return t.StatusExpired
	case "limited":
		return t.StatusLimited
	}
	return status
}

// homeCard is the summary on the home screen. It contains neither the link, which would stay
// visible in the chat, nor the connections, which would bury the summary.
func homeCard(t *Texts, a Account, now time.Time) string {
	status := statusText(t, a.Status)
	switch {
	case a.Status != "active" || a.HideBilling: // a grace period or plan is about payments
	case a.FreePlan:
		status = t.StatusFree
	case a.ExpireAt != nil && !a.ExpireAt.After(now):
		// The panel keeps an account active after its expiry only during the grace days.
		status = t.StatusGrace
	}
	traffic := fmt.Sprintf(t.HomeTrafficNoLimit, formatBytes(a.TrafficUsedBytes))
	if a.TrafficLimitBytes > 0 {
		traffic = fmt.Sprintf(t.HomeTraffic, formatBytes(a.TrafficUsedBytes), formatBytes(a.TrafficLimitBytes))
	}
	return fmt.Sprintf(t.HomeCard, a.Username, status, traffic, t.Expiry(a.ExpireAt))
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
