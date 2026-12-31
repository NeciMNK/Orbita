package tgbot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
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
}

// Backend is the part of the panel that the bot needs. It enforces the business rules,
// writes the audit log and must be safe for concurrent use. The Telegram ID is always
// that of the authenticated sender.
type Backend interface {
	// Start returns the account of the sender. If there is none, it issues the free
	// plan, at most once per Telegram ID, and created is true. A non-empty invite code
	// must be valid and is used up by a new account.
	Start(ctx context.Context, telegramID int64, inviteCode string) (account Account, created bool, err error)
	// Status returns the account of the sender.
	Status(ctx context.Context, telegramID int64) (Account, error)
	// Credit extends the sender now for a later payment, at most once per 30 days.
	Credit(ctx context.Context, telegramID int64) (Account, error)
	// Extend shifts the expiry of any user. The bot has checked that adminID is an admin.
	Extend(ctx context.Context, adminID int64, username string, days int) (Account, error)
	// Invite creates a single-use invite code.
	Invite(ctx context.Context, telegramID int64) (code string, expiresAt time.Time, err error)
}

// Options configures a Bot.
type Options struct {
	Token    string  // required; a credential, never log it
	Backend  Backend // required
	AdminIDs []int64 // Telegram IDs that may use /extend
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
	return &Bot{opts: opts, client: &http.Client{
		Transport: transport,
		// The API does not redirect, and the URL contains the token.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// message is the part of a Telegram message that the bot uses.
type message struct {
	From *struct {
		ID    int64 `json:"id"`
		IsBot bool  `json:"is_bot"`
	} `json:"from"`
	Chat struct {
		ID   int64  `json:"id"`
		Type string `json:"type"`
	} `json:"chat"`
	Text string `json:"text"`
}

type update struct {
	ID      int64    `json:"update_id"`
	Message *message `json:"message"`
}

// Run answers messages until ctx ends. Errors are logged and retried with growing
// pauses, so a temporary outage of Telegram or the proxy needs no restart.
func (b *Bot) Run(ctx context.Context) {
	var offset int64
	backoff := minBackoff
	for ctx.Err() == nil {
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
		"offset": offset, "timeout": int(pollTimeout.Seconds()), "allowed_updates": []string{"message"},
	}, &updates)
	return updates, err
}

// handle answers one message. Anything other than a command in a private chat with a
// person is ignored.
func (b *Bot) handle(ctx context.Context, u update) {
	m := u.Message
	// In a group, the answer would show the subscription link to all members.
	if m == nil || m.From == nil || m.From.IsBot || m.Chat.Type != "private" || !strings.HasPrefix(m.Text, "/") {
		return
	}
	text := b.reply(ctx, m.From.ID, m.Text)
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	err := b.call(ctx, "sendMessage", map[string]any{
		// No parse_mode: names are chosen by people and must not be read as markup.
		"chat_id": m.Chat.ID, "text": text, "link_preview_options": map[string]bool{"is_disabled": true},
	}, nil)
	if err != nil {
		b.opts.Logger.Error("send Telegram message", "telegram_id", m.From.ID, "error", err)
	}
}

const helpText = `Commands:
/start – get your subscription
/status – remaining traffic and expiry
/credit – extend now, pay later (once per 30 days)
/invite – create an invite code`

// reply runs a command and returns the answer.
func (b *Bot) reply(ctx context.Context, sender int64, text string) string {
	command, args, _ := strings.Cut(strings.TrimSpace(text), " ")
	command, _, _ = strings.Cut(command, "@") // "/start@SomeBot" is the long form
	args = strings.TrimSpace(args)
	var answer string
	var err error
	switch strings.ToLower(command) {
	case "/start":
		answer, err = b.start(ctx, sender, args)
	case "/status":
		var account Account
		if account, err = b.opts.Backend.Status(ctx, sender); err == nil {
			answer = describe(account)
		}
	case "/credit":
		var account Account
		if account, err = b.opts.Backend.Credit(ctx, sender); err == nil {
			answer = "Your subscription was extended. Please pay later.\n\n" + describe(account)
		}
	case "/invite":
		var code string
		var expiresAt time.Time
		if code, expiresAt, err = b.opts.Backend.Invite(ctx, sender); err == nil {
			answer = fmt.Sprintf("Invite code for one person, valid until %s. They send me:\n\n/start %s",
				expiresAt.UTC().Format(timeFormat), code)
		}
	case "/extend":
		answer, err = b.extend(ctx, sender, args)
	default:
		return helpText
	}
	var refusal UserError
	switch {
	case err == nil:
		return answer
	case errors.As(err, &refusal):
		return refusal.Error()
	default:
		b.opts.Logger.Error("Telegram command failed", "command", command, "telegram_id", sender, "error", err)
		return "Something went wrong. Please try again later."
	}
}

func (b *Bot) start(ctx context.Context, sender int64, code string) (string, error) {
	account, created, err := b.opts.Backend.Start(ctx, sender, code)
	if err != nil {
		return "", err
	}
	greeting := "Welcome back!"
	if created {
		greeting = "Welcome! Your free plan is active."
	}
	link := "Ask your administrator for the subscription link."
	if account.SubscriptionURL != "" {
		link = "Your personal subscription link, do not share it:\n" + account.SubscriptionURL
	}
	return greeting + "\n\n" + describe(account) + "\n\n" + link + "\n\n" + helpText, nil
}

// extend implements the admin command "/extend <user> <days>".
func (b *Bot) extend(ctx context.Context, sender int64, args string) (string, error) {
	// Checked before the arguments, so that others learn nothing about users.
	if !slices.Contains(b.opts.AdminIDs, sender) {
		return "", UserError("This command is for administrators only.")
	}
	// The number is the last word, because names may contain spaces.
	i := strings.LastIndexByte(args, ' ')
	if i < 0 {
		return "", UserError("Usage: /extend <user> <days>")
	}
	username := strings.TrimSpace(args[:i])
	days, err := strconv.Atoi(args[i+1:])
	if err != nil || days == 0 || days < -maxExtendDays || days > maxExtendDays {
		return "", UserError(fmt.Sprintf("Days must be a non-zero number between -%d and %d.", maxExtendDays, maxExtendDays))
	}
	account, err := b.opts.Backend.Extend(ctx, sender, username, days)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s: %+d days\n\n%s", account.Username, days, describe(account)), nil
}

// describe formats status, traffic and expiry. It never contains the link, so it is safe
// to show an admin the account of somebody else.
func describe(a Account) string {
	traffic := formatBytes(a.TrafficUsedBytes) + " used, unlimited"
	if a.TrafficLimitBytes > 0 {
		traffic = fmt.Sprintf("%s of %s left", formatBytes(max(0, a.TrafficLimitBytes-a.TrafficUsedBytes)), formatBytes(a.TrafficLimitBytes))
	}
	expiry := "never"
	if a.ExpireAt != nil {
		expiry = a.ExpireAt.UTC().Format(timeFormat)
	}
	return fmt.Sprintf("Status: %s\nTraffic: %s\nExpires: %s", a.Status, traffic, expiry)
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

// call performs one Bot API method and decodes its result, unless result is nil.
func (b *Bot) call(ctx context.Context, method string, params, result any) error {
	body, err := json.Marshal(params)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		b.opts.baseURL+"/bot"+b.opts.Token+"/"+method, bytes.NewReader(body))
	if err != nil {
		return errors.New("build request") // the original error quotes the URL with the token
	}
	req.Header.Set("Content-Type", "application/json")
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
	}
	decodeErr := json.NewDecoder(io.LimitReader(resp.Body, maxResponse)).Decode(&envelope)
	if resp.StatusCode != http.StatusOK || decodeErr != nil || !envelope.OK {
		return fmt.Errorf("%s: HTTP status %d: %s", method, resp.StatusCode, envelope.Description)
	}
	if result == nil {
		return nil
	}
	if err := json.Unmarshal(envelope.Result, result); err != nil {
		return fmt.Errorf("%s: unexpected result: %w", method, err)
	}
	return nil
}
