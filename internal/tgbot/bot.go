package tgbot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"
)

const (
	defaultBaseURL = "https://api.telegram.org"
	// pollTimeout is how long Telegram holds a request open while there are no messages.
	pollTimeout = 50 * time.Second
	sendTimeout = 15 * time.Second
	minBackoff  = time.Second
	maxBackoff  = time.Minute
	maxResponse = 4 << 20

	maxExtendDays = 3650 // like the REST API
	timeFormat    = "2006-01-02 15:04 UTC"
)

// tokenPattern describes bot tokens. The token becomes part of the URL path, so nothing
// else may pass.
var tokenPattern = regexp.MustCompile(`^[0-9]+:[A-Za-z0-9_-]+$`)

// UserError is a refusal whose text may be shown to the Telegram user. The bot logs all
// other errors and answers with a general message, because they may reveal internals.
type UserError string

// Error implements error.
func (e UserError) Error() string { return string(e) }

// Account is what a user may see about their subscription.
type Account struct {
	Username          string
	Status            string
	ExpireAt          *time.Time // nil means never
	TrafficLimitBytes int64      // 0 means unlimited
	TrafficUsedBytes  int64
	SubscriptionURL   string // a credential; empty if the panel does not know its public URL
	FreePlan          bool
	// HideBilling means that the user must see nothing about payments.
	HideBilling bool
}

// Backend is the part of the panel that the bot needs. It enforces the business rules,
// writes the audit log and must be safe for concurrent use. The Telegram ID is always
// that of the authenticated sender.
type Backend interface {
	// Start returns the account of the sender. If there is none, it issues the free
	// plan, at most once per Telegram ID, and created is true. If the panel protects the
	// free plan, a UserError says what the sender has to do first; name then tells the
	// admins who asks. A non-empty invite code must be valid and is used up by a new
	// account or a new request for one.
	Start(ctx context.Context, telegramID int64, name, inviteCode string) (account Account, created bool, err error)
	// Status returns the account of the sender.
	Status(ctx context.Context, telegramID int64) (Account, error)
	// Credit extends the sender now for a later payment, at most once per 30 days.
	Credit(ctx context.Context, telegramID int64) (Account, error)
	// Extend shifts the expiry of any user. Positive days move a user from the free plan to a paid
	// term that starts now. The bot has checked that adminID is an admin.
	Extend(ctx context.Context, adminID int64, username string, days int) (Account, error)
	// Invite creates a single-use invite code.
	Invite(ctx context.Context, telegramID int64) (code string, expiresAt time.Time, err error)

	// BroadcastGroups returns the client groups that can receive a broadcast.
	BroadcastGroups(ctx context.Context) ([]Group, error)
	// StartBroadcast records a broadcast and returns the Telegram IDs of all members of the
	// groups, each once. The bot has checked that adminID is an admin.
	StartBroadcast(ctx context.Context, adminID int64, groupIDs []string) ([]int64, error)

	// SetReminder sets how many days before the end of the term the sender is reminded; 0
	// turns reminders off.
	SetReminder(ctx context.Context, telegramID int64, days int) error
	// DueReminders returns the users to remind now. Each stays due until ReminderSent.
	DueReminders(ctx context.Context) ([]Reminder, error)
	ReminderSent(ctx context.Context, r Reminder) error

	// AIExits returns the servers that the sender can choose for AI services.
	AIExits(ctx context.Context, telegramID int64) ([]AIExit, error)
	// SetAIExit sends the AI services of the sender through the server with the reference; an empty
	// one returns to the automatic choice.
	SetAIExit(ctx context.Context, telegramID int64, ref string) error
	// NodeStatuses returns the state of all nodes. The bot has checked that an admin asks.
	NodeStatuses(ctx context.Context) ([]NodeStatus, error)

	// AnswerPinOutage stores whether the sender switches to another AI exit until the pinned
	// one with this reference is back, or waits for it.
	AnswerPinOutage(ctx context.Context, telegramID int64, ref string, switchNow bool) error
}

// RecipientUser is a single client with a linked Telegram account that an admin can message directly.
type RecipientUser struct {
	ID         string
	Username   string
	TelegramID int64
}

// ClientTrafficRow summarizes one client's traffic usage for the admin traffic screen.
type ClientTrafficRow struct {
	Username          string
	Status            string
	TrafficUsedBytes  int64
	TrafficLimitBytes int64
}

// AdminExtras is an optional extension of Backend for direct-user broadcasts and traffic reports.
// Keeping it separate preserves compatibility with minimal Backend implementations in tests.
type AdminExtras interface {
	BroadcastUsers(ctx context.Context) ([]RecipientUser, error)
	StartDirectBroadcast(ctx context.Context, adminID int64, groupIDs, userIDs []string) ([]int64, error)
	ClientTraffic(ctx context.Context) ([]ClientTrafficRow, error)
}

// ReferralSummary is what a user may see about their rewards. If Enabled is false, the bot mentions
// no rewards at all, and the other fields are not used.
type ReferralSummary struct {
	Enabled          bool
	LevelName        string // empty on the base level
	Referrals        int
	SignupBonusCents int64 // for each new friend
	RevenueSharePct  int   // of each payment of a friend
	// EffectiveSubReferralPct is the share of what friends earn through their own referrals, and
	// MaxDepth how many levels of referrals count. Below 2 levels, the bot does not mention it.
	EffectiveSubReferralPct int
	MaxDepth                int
	EarnedCents             int64
	Currency                string // of all amounts; may be empty
	NextLevelName           string // empty on the highest level
	NextLevelIn             int    // friends that are missing for the next level
}

// ReferralBackend is an optional extension of Backend for the referral program. Like AdminExtras, it
// is separate so that minimal Backend implementations stay valid.
type ReferralBackend interface {
	// ReferralSummary returns the state of the sender. Enabled is false while the program is off,
	// and for users who must see nothing about payments.
	ReferralSummary(ctx context.Context, telegramID int64) (ReferralSummary, error)
}

// Options configures a Bot.
type Options struct {
	Token    string  // required; a credential, never log it
	Backend  Backend // required
	AdminIDs []int64 // Telegram IDs that may extend users, send broadcasts, decide about payments and see the nodes
	// EnabledLanguages are the languages that users can choose from, and DefaultLanguage is that of
	// everybody else; see NormalizeLanguages. They can be changed later with SetLanguages.
	EnabledLanguages []string
	DefaultLanguage  string
	// Proxy carries all requests to Telegram, for servers from which the Bot API is not
	// reachable. The schemes http, https, socks5 and socks5h are supported. It may
	// contain credentials, never log it.
	Proxy *url.URL
	// Transport carries the requests if Proxy is nil, normally the outbound proxy of the
	// panel. If both are nil, the proxy variables of the process environment apply.
	Transport http.RoundTripper
	Logger    *slog.Logger // defaults to slog.Default()

	// baseURL replaces the Telegram server in tests.
	baseURL string
}

// Bot answers Telegram messages. Run it once per token: Telegram gives each message to
// one poller only.
type Bot struct {
	opts   Options
	client *http.Client
	now    func() time.Time

	// broadcasts holds the unfinished broadcasts by admin. Only the goroutine of Run uses it.
	broadcasts map[int64]*broadcast
	// extending holds the admins who were asked for an extension, with the time of the question.
	// Like broadcasts, it belongs to the goroutine of Run.
	extending map[int64]time.Time
	lastSeq   int
	sending   sync.WaitGroup // broadcasts being sent

	langs atomic.Pointer[languages] // never nil after New
	// commandsStale asks Run to register the commands again, as their texts or their number changed.
	commandsStale atomic.Bool
}

// New returns a bot. It does not contact Telegram yet.
func New(opts Options) (*Bot, error) {
	if !tokenPattern.MatchString(opts.Token) {
		return nil, errors.New("tgbot: the token is malformed") // without quoting it
	}
	if opts.Backend == nil {
		return nil, errors.New("tgbot: a backend is required")
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.baseURL == "" {
		opts.baseURL = defaultBaseURL
	}
	transport := opts.Transport
	if transport == nil {
		transport = &http.Transport{
			Proxy: http.ProxyFromEnvironment, TLSHandshakeTimeout: sendTimeout, IdleConnTimeout: 90 * time.Second,
		}
	}
	// The proxy of the bot is the more specific setting and wins over the one of the panel.
	if opts.Proxy != nil {
		if !slices.Contains([]string{"http", "https", "socks5", "socks5h"}, opts.Proxy.Scheme) || opts.Proxy.Host == "" {
			return nil, errors.New("tgbot: the proxy must be an http, https, socks5 or socks5h URL")
		}
		transport = &http.Transport{
			Proxy: http.ProxyURL(opts.Proxy), TLSHandshakeTimeout: sendTimeout, IdleConnTimeout: 90 * time.Second,
		}
	}
	b := &Bot{opts: opts, now: time.Now, broadcasts: make(map[int64]*broadcast), extending: make(map[int64]time.Time), client: &http.Client{
		Transport: transport,
		// The API does not redirect, and the URL contains the token.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	return b, b.SetLanguages(opts.EnabledLanguages, opts.DefaultLanguage)
}

// person is a Telegram account. All names are chosen by its owner.
type person struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	Username  string `json:"username"` // may be empty
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
}

// name returns the handle, or else the full name.
func (p person) name() string {
	if p.Username != "" {
		return "@" + p.Username
	}
	return strings.TrimSpace(p.FirstName + " " + p.LastName)
}

// message is the part of a Telegram message that the bot uses.
type message struct {
	From *person `json:"from"`
	Chat struct {
		ID   int64  `json:"id"`
		Type string `json:"type"`
	} `json:"chat"`
	Text string `json:"text"`
}

// senderName returns how the sender calls themselves.
func (m *message) senderName() string { return m.From.name() }

// callbackMessage is the message of a pressed button.
type callbackMessage struct {
	ID   int64 `json:"message_id"`
	Chat struct {
		ID   int64  `json:"id"`
		Type string `json:"type"`
	} `json:"chat"`
}

// callback is a pressed button.
type callback struct {
	ID      string           `json:"id"`
	From    person           `json:"from"`
	Message *callbackMessage `json:"message"`
	Data    string           `json:"data"`
}

type update struct {
	ID       int64     `json:"update_id"`
	Message  *message  `json:"message"`
	Callback *callback `json:"callback_query"`
}

// button is one key under a message. Telegram limits Data to 64 bytes.
type button struct {
	Text string `json:"text"`
	Data string `json:"callback_data"`
}

// answer is a message of the bot with optional rows of buttons.
type answer struct {
	text      string
	keys      [][]button
	code      string // part of text that a tap copies; may be empty
	photo     []byte // PNG that is sent as a new message with text as its caption; only for buttons
	deleteMsg bool   // delete the callback's message instead of editing it (e.g. closing a QR photo)
}

// codeEntities marks the first occurrence of code in a text, so that a tap copies it. It returns nil
// if there is nothing to mark.
func codeEntities(text, code string) []map[string]any {
	before, _, ok := strings.Cut(text, code)
	if !ok || code == "" {
		return nil
	}
	// An entity marks the text without a parse_mode. Telegram counts in UTF-16 units.
	units := func(s string) int { return len(utf16.Encode([]rune(s))) }
	return []map[string]any{{"type": "code", "offset": units(before), "length": units(code)}}
}

// params returns the fields that sendMessage and editMessageText have in common.
func (a answer) params(chatID int64) map[string]any {
	out := map[string]any{
		// No parse_mode: names are chosen by people and must not be read as markup.
		"chat_id": chatID, "text": a.text, "link_preview_options": map[string]bool{"is_disabled": true},
	}
	if entities := codeEntities(a.text, a.code); entities != nil {
		out["entities"] = entities
	}
	if len(a.keys) > 0 {
		out["reply_markup"] = map[string]any{"inline_keyboard": a.keys}
	}
	return out
}

// send delivers a message to a chat.
func (b *Bot) send(ctx context.Context, chatID int64, a answer) error {
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	return b.call(ctx, "sendMessage", a.params(chatID), nil)
}

// sendPhoto uploads a PNG with a caption and optional inline keyboard. A tap on code, which is a
// part of the caption or empty, copies it.
func (b *Bot) sendPhoto(ctx context.Context, chatID int64, image []byte, caption, code string, keys [][]button) error {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	// Writing to a buffer cannot fail.
	_ = form.WriteField("chat_id", strconv.FormatInt(chatID, 10))
	_ = form.WriteField("caption", caption)
	if entities := codeEntities(caption, code); entities != nil {
		// Form fields are strings, so Telegram expects structured values as JSON.
		if encoded, err := json.Marshal(entities); err == nil {
			_ = form.WriteField("caption_entities", string(encoded))
		}
	}
	if len(keys) > 0 {
		if markup, err := json.Marshal(map[string]any{"inline_keyboard": keys}); err == nil {
			_ = form.WriteField("reply_markup", string(markup))
		}
	}
	file, _ := form.CreateFormFile("photo", "qr.png")
	_, _ = file.Write(image)
	_ = form.Close()
	return b.post(ctx, "sendPhoto", form.FormDataContentType(), &body, nil)
}

// deleteMessage removes a message from a chat (used to dismiss sensitive QR photos cleanly).
func (b *Bot) deleteMessage(ctx context.Context, chatID, messageID int64) error {
	return b.call(ctx, "deleteMessage", map[string]any{"chat_id": chatID, "message_id": messageID}, nil)
}

// command is an entry of the side menu of Telegram.
type command struct {
	Command     string `json:"command"`
	Description string `json:"description"`
}

// commands returns the side menu for a person, or the one of everybody else for the ID 0.
func (b *Bot) commands(t *Texts, telegramID int64) []command {
	out := []command{{"menu", t.CmdMenu}, {"status", t.CmdStatus}, {"invite", t.CmdInvite}, {"remind", t.CmdRemind}, {"help", t.CmdHelp}}
	if b.multilingual() {
		out = append(out, command{"lang", t.CmdLang})
	}
	if b.isAdmin(telegramID) {
		out = append(out, command{"broadcast", t.CmdBroadcast}, command{"traffic", t.CmdTraffic}, command{"extend", t.CmdExtend})
		if _, ok := b.opts.Backend.(PaymentApprovalBackend); ok {
			out = append(out, command{"pending", t.CmdPending})
		}
		out = append(out, command{"cancel", t.CmdCancel})
	}
	return out
}

// registerCommands sets the side menu for everybody and for each admin.
func (b *Bot) registerCommands(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	t := TextsFor(b.langs.Load().def)
	if err := b.call(ctx, "setMyCommands", map[string]any{"commands": b.commands(t, 0)}, nil); err != nil {
		b.opts.Logger.Warn("register Telegram user commands", "error", err)
	}
	for _, adminID := range b.opts.AdminIDs {
		b.registerChatCommands(ctx, adminID)
	}
}

// registerChatCommands sets the side menu of one person in their language.
func (b *Bot) registerChatCommands(ctx context.Context, telegramID int64) {
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	if err := b.call(ctx, "setMyCommands", map[string]any{
		"commands": b.commands(b.texts(ctx, telegramID), telegramID),
		"scope":    map[string]any{"type": "chat", "chat_id": telegramID},
	}, nil); err != nil {
		b.opts.Logger.Warn("register Telegram commands of a chat", "telegram_id", telegramID, "error", err)
	}
}

// SendText sends a plain text to a user who has started the bot before. It is safe for
// concurrent use.
func (b *Bot) SendText(ctx context.Context, telegramID int64, text string) error {
	return b.send(ctx, telegramID, answer{text: text})
}

// Run answers messages until ctx ends. Errors are logged and retried with growing
// pauses, so a temporary outage of Telegram or the proxy needs no restart.
func (b *Bot) Run(ctx context.Context) {
	defer b.sending.Wait() // ends soon, as ctx has ended as well
	var offset int64
	backoff := minBackoff
	for ctx.Err() == nil {
		if b.commandsStale.Swap(false) { // also at the start
			b.registerCommands(ctx)
		}
		updates, err := b.poll(ctx, offset)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			b.opts.Logger.Error("poll Telegram, will retry", "error", err, "retry_in", backoff.String())
			select {
			case <-time.After(backoff):
			case <-ctx.Done():
				return
			}
			backoff = min(2*backoff, maxBackoff)
			continue
		}
		backoff = minBackoff
		for _, u := range updates {
			if ctx.Err() != nil {
				return // not confirmed, so Telegram delivers it again after the restart
			}
			// Advance first: the next poll confirms the message even if the answer
			// failed. Repeating it could extend a user twice.
			offset = max(offset, u.ID+1)
			b.handle(ctx, u)
		}
	}
}

// poll waits for messages and confirms all with an ID below offset.
func (b *Bot) poll(ctx context.Context, offset int64) ([]update, error) {
	ctx, cancel := context.WithTimeout(ctx, pollTimeout+sendTimeout)
	defer cancel()
	var updates []update
	err := b.call(ctx, "getUpdates", map[string]any{
		"offset": offset, "timeout": int(pollTimeout.Seconds()), "allowed_updates": []string{"message", "callback_query"},
	}, &updates)
	return updates, err
}

// handle answers one message or button. Anything other than a command in a private chat with
// a person is ignored, apart from a text that the bot has asked an admin for.
func (b *Bot) handle(ctx context.Context, u update) {
	if u.Callback != nil {
		b.press(ctx, u.Callback)
		return
	}
	m := u.Message
	// In a group, the answer would show the subscription link to all members.
	if m == nil || m.From == nil || m.From.IsBot || m.Chat.Type != "private" {
		return
	}
	var out answer
	if strings.HasPrefix(m.Text, "/") {
		out = b.reply(ctx, m.From.ID, m.senderName(), m.Text)
	} else if composed, ok := b.compose(m.From.ID, m.Text); ok {
		out = composed
	} else if extended, ok := b.takeExtend(ctx, m.From.ID, m.Text); ok {
		out = extended
	} else {
		return
	}
	if err := b.send(ctx, m.Chat.ID, out); err != nil {
		b.opts.Logger.Error("send Telegram message", "telegram_id", m.From.ID, "error", err)
	}
}

// press handles a button: it replaces the message, so that no button can be used twice, and
// tells Telegram that the query was handled, or the app would show a waiting symbol. A photo is
// sent below the message instead, which stays as it is.
func (b *Bot) press(ctx context.Context, c *callback) {
	if c.Message == nil || c.Message.Chat.Type != "private" {
		return
	}
	var out answer
	var err error
	var back [][]button // for an error, so that it does not end the menu
	t := b.texts(ctx, c.From.ID)
	switch kind, rest, _ := strings.Cut(c.Data, ":"); kind {
	case "bc":
		out, err = b.pressBroadcast(ctx, c.From.ID, rest)
		back = backKeys(t)
	case "pin":
		out, err = b.pressPin(ctx, c.From.ID, rest)
	case "m":
		out, err = b.pressMenu(ctx, c.From.ID, rest)
		back = backKeys(t)
	case "ai":
		out, err = b.pressExit(ctx, c.From.ID, rest)
		back = backKeys(t)
	case "lang":
		out, err = b.pressLanguage(ctx, c.From.ID, c.From.name(), rest)
	case "pay":
		out, err = b.pressApproval(ctx, c.From.ID, rest)
		if b.isAdmin(c.From.ID) {
			back = afterDecision(t)
		}
	default:
		return
	}
	if err != nil {
		out = answer{text: b.explain(ctx, "button", c.From.ID, err), keys: back}
	}
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	if err := b.call(ctx, "answerCallbackQuery", map[string]any{"callback_query_id": c.ID}, nil); err != nil {
		b.opts.Logger.Warn("confirm Telegram button", "telegram_id", c.From.ID, "error", err)
	}
	if out.deleteMsg {
		if err := b.deleteMessage(ctx, c.Message.Chat.ID, c.Message.ID); err != nil {
			b.opts.Logger.Warn("delete Telegram message", "telegram_id", c.From.ID, "error", err)
		}
		return
	}
	if out.photo != nil {
		err := b.sendPhoto(ctx, c.Message.Chat.ID, out.photo, out.text, out.code, out.keys)
		if err == nil {
			return
		}
		// Without the photo, the text with the link is still useful; explain logs the reason.
		out = answer{text: b.explain(ctx, "photo", c.From.ID, err) + "\n\n" + out.text, code: out.code, keys: back}
	}
	params := out.params(c.Message.Chat.ID)
	params["message_id"] = c.Message.ID
	if err := b.call(ctx, "editMessageText", params, nil); err != nil && !unchanged(err) {
		b.opts.Logger.Error("edit Telegram message", "telegram_id", c.From.ID, "error", err)
	}
}

// helpText explains how to use the subscription and contact support, with a brief command summary.
// Users who do not pay do not see anything about payments; the backend refuses those commands too.
func (b *Bot) helpText(t *Texts, hideBilling bool) string {
	out := t.Help
	if !hideBilling {
		out += "\n" + t.HelpBilling
	}
	if b.multilingual() {
		out += "\n" + t.HelpLang
	}
	return out
}

func (b *Bot) helpScreen(t *Texts, hideBilling bool) answer {
	return answer{
		text: b.helpText(t, hideBilling),
		keys: append([][]button{{{t.BtnGuide, "m:guide"}, {t.BtnSub, "m:sub"}}}, backKeys(t)...),
	}
}

// reply runs a command and returns the answer. name is how the sender calls themselves.
func (b *Bot) reply(ctx context.Context, sender int64, name, text string) answer {
	command, args, _ := strings.Cut(strings.TrimSpace(text), " ")
	command, _, _ = strings.Cut(command, "@") // "/start@SomeBot" is the long form
	args = strings.TrimSpace(args)
	var out string
	var err error
	t := b.texts(ctx, sender)
	switch strings.ToLower(command) {
	case "/broadcast":
		var menu answer
		if menu, err = b.startBroadcast(ctx, sender); err == nil {
			return menu
		}
	case "/traffic":
		var scr answer
		if scr, err = b.trafficScreen(ctx, sender); err == nil {
			return scr
		}
	case "/cancel":
		delete(b.broadcasts, sender)
		delete(b.extending, sender)
		if menu, merr := b.menu(ctx, sender); merr == nil {
			menu.text = t.Canceled + "\n\n" + menu.text
			return menu
		}
		return answer{text: t.Canceled, keys: backKeys(t)}
	case "/remind":
		if args == "" {
			var account Account
			if account, err = b.opts.Backend.Status(ctx, sender); err == nil {
				var scr answer
				if scr, err = b.remindScreen(ctx, sender, account, ""); err == nil {
					return scr
				}
			}
		} else {
			out, err = b.remind(ctx, sender, args)
		}
	case "/pending":
		var scr answer
		if scr, err = b.pendingScreen(ctx, sender); err == nil {
			return scr
		}
	case "/lang":
		return b.langCommand(t)
	case "/start":
		if _, settled := b.language(ctx, sender); !settled {
			return b.languageScreen(t, true, args)
		}
		var welcome answer
		if welcome, err = b.start(ctx, sender, name, args); err == nil {
			return welcome
		}
	case "/menu":
		var menu answer
		if menu, err = b.menu(ctx, sender); err == nil {
			return menu
		}
	case "/status":
		var account Account
		if account, err = b.opts.Backend.Status(ctx, sender); err == nil {
			out = describe(t, account)
		}
	case "/credit":
		var account Account
		if account, err = b.opts.Backend.Credit(ctx, sender); err == nil {
			out = t.CreditDone + "\n\n" + describe(t, account)
		}
	case "/invite":
		out, err = b.invite(ctx, sender)
	case "/extend":
		out, err = b.extend(ctx, sender, args)
	default:
		// Without an account, or if it cannot be read, the full list does no harm.
		account, _ := b.opts.Backend.Status(ctx, sender)
		return b.helpScreen(t, account.HideBilling)
	}
	if err != nil {
		out = b.explain(ctx, command, sender, err)
	}
	return answer{text: out}
}

// explain returns the text for a failed action. Only refusals are shown as they are.
func (b *Bot) explain(ctx context.Context, action string, sender int64, err error) string {
	var refusal UserError
	if errors.As(err, &refusal) {
		return refusal.Error()
	}
	b.opts.Logger.Error("Telegram command failed", "command", action, "telegram_id", sender, "error", err)
	return b.texts(ctx, sender).Failed
}

// invite creates an invite code and returns the message to pass on, below the state of the referral
// program if that is on.
func (b *Bot) invite(ctx context.Context, sender int64) (string, error) {
	summary := b.referralText(ctx, sender)
	code, expiresAt, err := b.opts.Backend.Invite(ctx, sender)
	var refusal UserError
	switch {
	case err == nil:
	case summary != "" && errors.As(err, &refusal):
		// Too many open codes, for example. The earnings must stay visible nevertheless.
		return summary + "\n\n" + refusal.Error(), nil
	default:
		return "", err
	}
	if summary != "" {
		summary += "\n\n"
	}
	return summary + fmt.Sprintf(b.texts(ctx, sender).InviteCode,
		expiresAt.UTC().Format(timeFormat), code), nil
}

// referralText describes the rewards of the sender. It is empty if the program is off or the sender
// must see nothing about payments.
func (b *Bot) referralText(ctx context.Context, sender int64) string {
	backend, ok := b.opts.Backend.(ReferralBackend)
	if !ok {
		return ""
	}
	s, err := backend.ReferralSummary(ctx, sender)
	if err != nil {
		// The invite code works without it; an unknown sender is refused there.
		var refusal UserError
		if !errors.As(err, &refusal) {
			b.opts.Logger.Error("read the referral summary", "telegram_id", sender, "error", err)
		}
		return ""
	}
	if !s.Enabled {
		return ""
	}
	// Asked again, so that a backend that forgets the flag cannot show money to these users.
	if account, err := b.opts.Backend.Status(ctx, sender); err != nil || account.HideBilling {
		return ""
	}
	t := b.texts(ctx, sender)
	level := s.LevelName
	if level == "" {
		level = t.RefBaseLevel
	}
	lines := []string{
		t.RefTitle, "", fmt.Sprintf(t.RefLevel, level), fmt.Sprintf(t.RefFriends, s.Referrals),
		fmt.Sprintf(t.RefBonus, formatMoney(s.SignupBonusCents, s.Currency)), fmt.Sprintf(t.RefShare, s.RevenueSharePct),
	}
	if s.MaxDepth > 1 && s.EffectiveSubReferralPct > 0 {
		lines = append(lines, fmt.Sprintf(t.RefSubShare, s.EffectiveSubReferralPct, s.MaxDepth))
	}
	lines = append(lines, fmt.Sprintf(t.RefEarned, formatMoney(s.EarnedCents, s.Currency)))
	if s.NextLevelName != "" {
		lines = append(lines, fmt.Sprintf(t.RefNext, s.NextLevelName, s.NextLevelIn))
	}
	return strings.Join(lines, "\n")
}

// formatMoney formats an amount like the web UI, for example "5.00 EUR".
func formatMoney(cents int64, currency string) string {
	return strings.TrimSpace(fmt.Sprintf("%d.%02d %s", cents/100, cents%100, currency))
}

func (b *Bot) start(ctx context.Context, sender int64, name, code string) (answer, error) {
	account, created, err := b.opts.Backend.Start(ctx, sender, name, code)
	if err != nil {
		return answer{}, err
	}
	t := b.texts(ctx, sender)
	out, greeting := b.home(t, account, sender), t.WelcomeBack
	if created {
		greeting = t.WelcomeNew
	}
	out.text = greeting + "\n\n" + out.text
	return out, nil
}

// extend implements the admin command "/extend <user> <days>".
func (b *Bot) extend(ctx context.Context, sender int64, args string) (string, error) {
	// Checked before the arguments, so that others learn nothing about users.
	t := b.texts(ctx, sender)
	if !b.isAdmin(sender) {
		return "", UserError(t.AdminOnly)
	}
	// The number is the last word, because names may contain spaces.
	i := strings.LastIndexByte(args, ' ')
	if i < 0 {
		return "", UserError(t.ExtendFormat)
	}
	username := strings.TrimSpace(args[:i])
	days, err := strconv.Atoi(args[i+1:])
	if err != nil || days == 0 || days < -maxExtendDays || days > maxExtendDays {
		return "", UserError(fmt.Sprintf(t.ExtendRange, maxExtendDays, maxExtendDays))
	}
	account, err := b.opts.Backend.Extend(ctx, sender, username, days)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(t.Extended, account.Username, days, describe(t, account)), nil
}

// describe formats status, traffic and expiry. It never contains the link, so it is safe
// to show an admin the account of somebody else.
func describe(t *Texts, a Account) string {
	traffic := fmt.Sprintf(t.TrafficUsedNoLimit, formatBytes(a.TrafficUsedBytes))
	if a.TrafficLimitBytes > 0 {
		traffic = fmt.Sprintf(t.TrafficLeft, formatBytes(max(0, a.TrafficLimitBytes-a.TrafficUsedBytes)), formatBytes(a.TrafficLimitBytes))
	}
	return fmt.Sprintf(t.Describe, statusText(t, a.Status), traffic, t.Expiry(a.ExpireAt))
}

// formatBytes uses binary units, like the web UI.
func formatBytes(n int64) string {
	value, unit := float64(n), 0
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}
	for value >= 1024 && unit < len(units)-1 {
		value /= 1024
		unit++
	}
	return strconv.FormatFloat(float64(int64(value*100))/100, 'f', -1, 64) + " " + units[unit]
}

// apiError is a refusal by Telegram.
type apiError struct {
	method      string
	status      int
	description string
	retryAfter  time.Duration // set if there were too many requests
}

// Error implements error.
func (e *apiError) Error() string {
	return fmt.Sprintf("%s: HTTP status %d: %s", e.method, e.status, e.description)
}

// permanent reports whether repeating the request is useless, for example because the user
// has blocked the bot.
func permanent(err error) bool {
	var refusal *apiError
	return errors.As(err, &refusal) && refusal.status >= 400 && refusal.status < 500 && refusal.status != http.StatusTooManyRequests
}

// unchanged reports whether Telegram refused an edit because the message already looks like that,
// for example after the refresh button.
func unchanged(err error) bool {
	var refusal *apiError
	return errors.As(err, &refusal) && strings.Contains(refusal.description, "message is not modified")
}

// call performs one Bot API method with JSON parameters; see post.
func (b *Bot) call(ctx context.Context, method string, params, result any) error {
	body, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return b.post(ctx, method, "application/json", bytes.NewReader(body), result)
}

// post performs one Bot API method and decodes its result, unless result is nil.
func (b *Bot) post(ctx context.Context, method, contentType string, body io.Reader, result any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.opts.baseURL+"/bot"+b.opts.Token+"/"+method, body)
	if err != nil {
		return errors.New("build request") // the original error quotes the URL with the token
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := b.client.Do(req)
	if err != nil {
		// url.Error contains the URL and thus the token, so keep only its cause.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return fmt.Errorf("%s: %w", method, err)
	}
	defer func() { _ = resp.Body.Close() }()
	var envelope struct {
		OK          bool            `json:"ok"`
		Description string          `json:"description"`
		Result      json.RawMessage `json:"result"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"` // seconds
		} `json:"parameters"`
	}
	decodeErr := json.NewDecoder(io.LimitReader(resp.Body, maxResponse)).Decode(&envelope)
	if resp.StatusCode != http.StatusOK || decodeErr != nil || !envelope.OK {
		return &apiError{
			method: method, status: resp.StatusCode, description: envelope.Description,
			retryAfter: time.Duration(envelope.Parameters.RetryAfter) * time.Second,
		}
	}
	if result == nil {
		return nil
	}
	if err := json.Unmarshal(envelope.Result, result); err != nil {
		return fmt.Errorf("%s: unexpected result: %w", method, err)
	}
	return nil
}
