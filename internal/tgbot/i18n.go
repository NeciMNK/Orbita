package tgbot

// This file holds all texts of the bot and the rules for choosing a language.
//
// Adding a language: fill in another Texts and name it in catalog. TestCatalogIsComplete finds missing
// texts and placeholders that differ from the Russian ones.
//
// The refusals of the Backend are here as well, so that a language is complete in one place. They end
// at a comment in Texts.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// DefaultLanguage applies if nothing is configured.
const DefaultLanguage = "ru"

// LanguageBackend is an optional extension of Backend that remembers the languages of users. Without
// it, the bot speaks its default language only.
type LanguageBackend interface {
	// UserLanguage returns the choice of a Telegram user. chosen is false if there was none yet.
	UserLanguage(ctx context.Context, telegramID int64) (lang string, chosen bool, err error)
	// SetUserLanguage stores a choice, also for users without an account. The bot has checked that the
	// language is enabled.
	SetUserLanguage(ctx context.Context, telegramID int64, lang string) error
}

// Texts are all texts in one language. Comments name the placeholders where they are not obvious.
type Texts struct {
	Name string // of the language, in itself

	// Commands in the side menu of Telegram.
	CmdMenu, CmdStatus, CmdInvite, CmdRemind, CmdHelp, CmdLang, CmdBroadcast, CmdTraffic, CmdExtend, CmdPending, CmdCancel string

	// Buttons.
	BtnMenu, BtnBack, BtnSub, BtnGuide, BtnAI, BtnInvite, BtnCredit, BtnRemind, BtnRefresh, BtnHelp, BtnLang string
	BtnBroadcast, BtnTraffic, BtnExtend, BtnNodes, BtnPending                                                string
	BtnCreditYes, BtnRemindOff, BtnNext, BtnCancel, BtnSend, BtnEdit, BtnPickGroups, BtnApprove, BtnReject   string
	BtnRemindDays                                                                                            string // days
	BtnPickUsers                                                                                             string // number of clients
	BtnPinWait, BtnPinSwitch, BtnPinSwitchAfterAll, BtnPinWaitAgain                                          string

	// General answers.
	Failed, AdminOnly, Canceled, AdminMenu, LangPick string
	LangSingle                                       string // name of the language
	WelcomeNew, WelcomeBack                          string

	// Help. HelpBilling is left out for users who do not pay, HelpLang if there is no choice.
	Help, HelpBilling, HelpLang, Guide string

	// Account.
	StatusActive, StatusDisabled, StatusExpired, StatusLimited, StatusFree, StatusGrace string
	ExpiryNever                                                                         string
	ExpiryUntil                                                                         string // time
	Describe                                                                            string // status, traffic, expiry
	HomeCard                                                                            string // username, status, traffic, expiry
	TrafficUsedNoLimit                                                                  string // used
	TrafficLeft                                                                         string // left, limit
	HomeTrafficNoLimit                                                                  string // used
	HomeTraffic                                                                         string // used, limit
	LinkMissing                                                                         string
	LinkQR, LinkText                                                                    string // link
	CreditAsk, CreditDone, CreditNotNeeded                                              string
	RemindAsk, RemindOff, RemindNotNeeded, RemindFormat                                 string
	RemindSet                                                                           string // days
	ReminderDue                                                                         string // time

	// AI services.
	AIAsk, AINone, AIAuto, AIOffline, AIDone string
	PinQuestion                              string // server
	PinWait, PinSwitch                       string

	// Invites and referrals.
	InviteCode                                                                string // time, code
	RefTitle, RefBaseLevel                                                    string
	RefLevel, RefFriends, RefBonus, RefShare, RefSubShare, RefEarned, RefNext string

	// Administration.
	ExtendAsk, ExtendFormat                                                      string
	ExtendRange                                                                  string // days, days
	Extended                                                                     string // username, days, account
	NodesTitle, NodesNone                                                        string
	NodeLoad                                                                     string // users, CPU, RAM
	More                                                                         string // number of items left out
	TrafficUnavailable, TrafficNone, TrafficUnlimited                            string
	TrafficTitle                                                                 string // total, clients
	BroadcastNone, BroadcastPick, BroadcastPickUsers, BroadcastTextOnly          string
	BroadcastTo                                                                  string // recipients
	BroadcastOver, BroadcastCanceled, BroadcastNothing, BroadcastWrite           string
	BroadcastSending                                                             string // number, recipients
	BroadcastDone                                                                string // sent, failed
	PendingTitle, PendingNone, PendingUnavailable, PendingAlready, PendingFailed string
	PendingNewPayment, PendingNewRequest, PendingNewDeposit                      string
	PendingClient, PendingTelegramID, PendingAmount, PendingNote, PendingCreated string
	PendingApproved, PendingRejected                                             string // client

	// Messages to clients about the decision of an admin.
	PaymentConfirmed                 string // amount, expiry
	PaymentRejected                  string // amount
	DepositConfirmed                 string // amount
	DepositRejected                  string // amount
	FreePlanApproved, FreePlanDenied string

	// Refusals of the Backend.
	NoSubscription, InviteInvalid, NoFreePlan, NameTaken, FreePlanUsed, AccountDisabled string
	CreditFreePlan, CreditPerpetual                                                     string
	CreditCooldown                                                                      string // time
	ClientUnknown, AIFixedByAdmin, AIExitGone, PinOver                                  string
	InviteTooMany                                                                       string // codes
	RemindRange                                                                         string // highest number of days
	GateDeposit, GateOrDeposit                                                          string // amount
	GateTooMany, GateRequested, GateRejected, GateWaiting                               string
}

// catalog has the texts by language code (ISO 639-1).
var catalog = map[string]*Texts{"ru": &russian, "en": &english}

// Languages returns the codes of all languages, the default one first.
func Languages() []string {
	out := []string{DefaultLanguage}
	for code := range catalog {
		if code != DefaultLanguage {
			out = append(out, code)
		}
	}
	slices.Sort(out[1:])
	return out
}

// TextsFor returns the texts of a language, or those of the default one if it is unknown.
func TextsFor(lang string) *Texts {
	if t, ok := catalog[lang]; ok {
		return t
	}
	return catalog[DefaultLanguage]
}

// NormalizeLanguages validates the languages that a bot offers and the one for users without a choice.
// Without any it selects DefaultLanguage, and without a default the first one.
func NormalizeLanguages(enabled []string, def string) ([]string, string, error) {
	for _, code := range append([]string{def}, enabled...) {
		if _, ok := catalog[code]; !ok && code != "" {
			return nil, "", errors.New("unknown language; supported are " + strings.Join(Languages(), ", "))
		}
	}
	out := slices.DeleteFunc(Languages(), func(code string) bool { return !slices.Contains(enabled, code) })
	if len(out) == 0 {
		if def == "" {
			def = DefaultLanguage
		}
		out = []string{def}
	}
	if def == "" {
		def = out[0]
	}
	if !slices.Contains(out, def) {
		return nil, "", errors.New("the default language must be one of the enabled languages")
	}
	return out, def, nil
}

// ResolveLanguage returns the language for a user. A choice only counts while it is enabled.
func ResolveLanguage(enabled []string, def, chosen string) string {
	if slices.Contains(enabled, chosen) {
		return chosen
	}
	return def
}

// languages is the setting of a bot. It is replaced as a whole.
type languages struct {
	enabled []string // never empty
	def     string
}

// SetLanguages changes the languages that the bot offers. It is safe for concurrent use and takes
// effect with the next answer.
func (b *Bot) SetLanguages(enabled []string, def string) error {
	enabled, def, err := NormalizeLanguages(enabled, def)
	if err != nil {
		return fmt.Errorf("tgbot: %w", err)
	}
	if _, ok := b.opts.Backend.(LanguageBackend); !ok {
		enabled = []string{def} // a choice could not be remembered
	}
	b.langs.Store(&languages{enabled, def})
	b.commandsStale.Store(true)
	return nil
}

// multilingual reports whether users have a choice.
func (b *Bot) multilingual() bool { return len(b.langs.Load().enabled) > 1 }

// language returns the language for a user and whether there is nothing left to ask.
func (b *Bot) language(ctx context.Context, telegramID int64) (code string, settled bool) {
	langs := b.langs.Load()
	backend, ok := b.opts.Backend.(LanguageBackend)
	if len(langs.enabled) < 2 || !ok {
		return langs.def, true
	}
	code, chosen, err := backend.UserLanguage(ctx, telegramID)
	if err != nil {
		b.opts.Logger.Error("read the language of a Telegram user", "telegram_id", telegramID, "error", err)
		return langs.def, true // asking again and again would not help
	}
	if !chosen {
		code = ""
	}
	return ResolveLanguage(langs.enabled, langs.def, code), slices.Contains(langs.enabled, code)
}

// texts returns the texts for a user.
func (b *Bot) texts(ctx context.Context, telegramID int64) *Texts {
	code, _ := b.language(ctx, telegramID)
	return TextsFor(code)
}

// maxInviteData keeps the data of a language button within the 64 bytes of Telegram. Valid invite
// codes are much shorter; a longer one stays invalid when it is cut.
const maxInviteData = 48

// languageScreen asks for the language. With start, the choice continues "/start <invite code>":
// the code travels in the buttons, so the bot has to remember nothing about strangers.
func (b *Bot) languageScreen(t *Texts, start bool, invite string) answer {
	suffix := ""
	if start {
		suffix = ":" + strings.ToValidUTF8(invite[:min(len(invite), maxInviteData)], "")
	}
	out := answer{text: t.LangPick}
	for _, code := range b.langs.Load().enabled {
		out.keys = append(out.keys, []button{{TextsFor(code).Name, "lang:" + code + suffix}})
	}
	return out
}

// langCommand implements "/lang" and the button "m:lang".
func (b *Bot) langCommand(t *Texts) answer {
	if !b.multilingual() {
		return answer{text: fmt.Sprintf(t.LangSingle, t.Name), keys: backKeys(t)}
	}
	out := b.languageScreen(t, false, "")
	out.keys = append(out.keys, backKeys(t)...)
	return out
}

// pressLanguage handles the buttons "lang:<code>" and "lang:<code>:<invite code>"; see languageScreen.
func (b *Bot) pressLanguage(ctx context.Context, sender int64, name, data string) (answer, error) {
	code, invite, start := strings.Cut(data, ":")
	if !b.multilingual() || !slices.Contains(b.langs.Load().enabled, code) {
		// The button is older than the current setting.
		if start {
			return b.start(ctx, sender, name, invite)
		}
		return b.menu(ctx, sender)
	}
	if err := b.opts.Backend.(LanguageBackend).SetUserLanguage(ctx, sender, code); err != nil {
		return answer{}, err
	}
	b.registerChatCommands(ctx, sender)
	if start {
		return b.start(ctx, sender, name, invite)
	}
	return b.menu(ctx, sender)
}

// Expiry returns the end of a term; nil means that there is none.
func (t *Texts) Expiry(expireAt *time.Time) string {
	if expireAt == nil {
		return t.ExpiryNever
	}
	return fmt.Sprintf(t.ExpiryUntil, expireAt.UTC().Format(timeFormat))
}
