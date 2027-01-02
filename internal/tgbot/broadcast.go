package tgbot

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
	// broadcastTTL ends forgotten broadcasts, so that a message typed hours later is not taken
	// for their text.
	broadcastTTL = 30 * time.Minute
	// broadcastPause stays below the limit of Telegram of about 30 messages per second.
	broadcastPause = 40 * time.Millisecond
	// maxRetryAfter limits how long Telegram can pause a broadcast.
	maxRetryAfter = time.Minute
	// maxGroupButtons is the size of a keyboard that Telegram accepts, less the other buttons.
	maxGroupButtons = 90
)

// Group is a client group that can receive a broadcast.
type Group struct {
	ID      string
	Name    string
	Members int // with a Telegram account
}

// broadcast is a message in the making.
//
// State transitions: picking (choose groups with buttons) -> composing ("Далее") -> confirming
// (the admin has sent the text) -> gone ("Отправить"). The groups come first on purpose: whoever
// writes the text before the audience easily sends it to the wrong one. /cancel, the button
// "Отмена", a new /broadcast and broadcastTTL end it in any state.
type broadcast struct {
	seq           int // part of the button data, so that buttons of an older broadcast do nothing
	groups        []Group
	selected      map[int]bool // by index in groups
	users         []RecipientUser
	selectedUsers map[int]bool // by index in users
	pickingUsers  bool         // toggles between group list and individual client list
	composing     bool
	text          string // set while confirming
	startedAt     time.Time
}

func (d *broadcast) button(text, action string) button {
	return button{Text: text, Data: fmt.Sprintf("bc:%d:%s", d.seq, action)}
}

// names returns the names of the selected groups and individual clients.
func (d *broadcast) names() string {
	var out []string
	for i, g := range d.groups {
		if d.selected[i] {
			out = append(out, g.Name)
		}
	}
	for i, u := range d.users {
		if d.selectedUsers[i] {
			out = append(out, "@"+u.Username)
		}
	}
	return strings.Join(out, ", ")
}

// menu shows the groups or individual clients with their selection.
func (d *broadcast) menu() answer {
	if d.pickingUsers {
		out := answer{text: "Выберите одного или нескольких клиентов и нажмите «Далее»:"}
		for i, u := range d.users {
			mark := "☐"
			if d.selectedUsers[i] {
				mark = "☑"
			}
			out.keys = append(out.keys, []button{d.button(fmt.Sprintf("%s %s", mark, u.Username), "u"+strconv.Itoa(i))})
		}
		if len(d.groups) > 0 {
			out.keys = append(out.keys, []button{d.button("👥 К выбору групп", "groups")})
		}
		out.keys = append(out.keys, []button{d.button("Далее", "next"), d.button("Отмена", "cancel")})
		return out
	}
	out := answer{text: "Кому отправить сообщение? Выберите группы или конкретных клиентов и нажмите «Далее»."}
	for i, g := range d.groups {
		mark := "☐"
		if d.selected[i] {
			mark = "☑"
		}
		out.keys = append(out.keys, []button{d.button(fmt.Sprintf("%s %s (%d)", mark, g.Name, g.Members), "t"+strconv.Itoa(i))})
	}
	if len(d.users) > 0 {
		out.keys = append(out.keys, []button{d.button(fmt.Sprintf("👤 Выбрать клиента (%d)", len(d.users)), "users")})
	}
	out.keys = append(out.keys, []button{d.button("Далее", "next"), d.button("Отмена", "cancel")})
	return out
}

// activeBroadcast returns the unfinished broadcast of an admin, or nil.
func (b *Bot) activeBroadcast(admin int64) *broadcast {
	d := b.broadcasts[admin]
	if d != nil && b.now().Sub(d.startedAt) > broadcastTTL {
		delete(b.broadcasts, admin)
		return nil
	}
	return d
}

// startBroadcast implements the admin command "/broadcast".
func (b *Bot) startBroadcast(ctx context.Context, sender int64) (answer, error) {
	if !slices.Contains(b.opts.AdminIDs, sender) {
		return answer{}, errAdminOnly
	}
	groups, err := b.opts.Backend.BroadcastGroups(ctx)
	if err != nil {
		return answer{}, err
	}
	var users []RecipientUser
	if extras, ok := b.opts.Backend.(AdminExtras); ok {
		if u, uerr := extras.BroadcastUsers(ctx); uerr == nil {
			users = u[:min(len(u), maxGroupButtons)]
		}
	}
	if len(groups) == 0 && len(users) == 0 {
		return answer{}, UserError("Групп клиентов пока нет.")
	}
	delete(b.extending, sender) // see startExtend
	b.lastSeq++
	d := &broadcast{
		seq:           b.lastSeq,
		groups:        groups[:min(len(groups), maxGroupButtons)],
		selected:      make(map[int]bool),
		users:         users,
		selectedUsers: make(map[int]bool),
		pickingUsers:  len(groups) == 0 && len(users) > 0,
		startedAt:     b.now(),
	}
	b.broadcasts[sender] = d
	return d.menu(), nil
}

// compose takes a text for the broadcast that waits for one. It reports false for any other
// text, which the bot ignores.
func (b *Bot) compose(sender int64, text string) (answer, bool) {
	d := b.activeBroadcast(sender)
	if d == nil || !d.composing {
		return answer{}, false
	}
	if strings.TrimSpace(text) == "" { // a photo or sticker
		return answer{text: "Отправить можно только текст. Напишите сообщение или отправьте /cancel."}, true
	}
	d.composing, d.text = false, text
	const maxPreview = 3500 // leaves room for the rest within the 4096 characters of a message
	preview := text
	if utf8.RuneCountInString(preview) > maxPreview {
		preview = string([]rune(preview)[:maxPreview]) + "…"
	}
	return answer{
		text: "Кому: " + d.names() + "\n\n" + preview,
		keys: [][]button{{d.button("Отправить", "publish"), d.button("Изменить", "edit"), d.button("Отмена", "cancel")}},
	}, true
}

// pressBroadcast handles the buttons. data is "<seq>:<action>".
func (b *Bot) pressBroadcast(ctx context.Context, sender int64, data string) (answer, error) {
	// Checked again: the person may have lost the role since the menu was sent.
	if !slices.Contains(b.opts.AdminIDs, sender) {
		return answer{}, errAdminOnly
	}
	seq, action, _ := strings.Cut(data, ":")
	d := b.activeBroadcast(sender)
	if d == nil || strconv.Itoa(d.seq) != seq {
		return answer{}, UserError("Эта рассылка уже завершена. Отправьте /broadcast, чтобы начать новую.")
	}
	if text, ok := strings.CutPrefix(action, "t"); ok {
		i, err := strconv.Atoi(text)
		if err != nil || i < 0 || i >= len(d.groups) || d.composing || d.text != "" {
			return answer{}, errors.New("unexpected group button")
		}
		d.selected[i] = !d.selected[i]
		return d.menu(), nil
	}
	if action != "users" {
		if text, ok := strings.CutPrefix(action, "u"); ok {
			i, err := strconv.Atoi(text)
			if err != nil || i < 0 || i >= len(d.users) || d.composing || d.text != "" {
				return answer{}, errors.New("unexpected user button")
			}
			d.selectedUsers[i] = !d.selectedUsers[i]
			return d.menu(), nil
		}
	}
	switch {
	case action == "users" && !d.composing && d.text == "":
		d.pickingUsers = true
		return d.menu(), nil
	case action == "groups" && !d.composing && d.text == "":
		d.pickingUsers = false
		return d.menu(), nil
	case action == "cancel":
		delete(b.broadcasts, sender)
		if menu, merr := b.menu(ctx, sender); merr == nil {
			menu.text = "Рассылка отменена.\n\n" + menu.text
			return menu, nil
		}
		return answer{text: "Рассылка отменена.", keys: backKeys()}, nil
	case action == "next" || action == "edit":
		if d.names() == "" {
			menu := d.menu()
			menu.text = "Сначала выберите хотя бы одну группу или клиента."
			return menu, nil
		}
		d.composing, d.text = true, ""
		return answer{
			text: "Кому: " + d.names() + "\n\nТеперь отправьте мне текст сообщения или нажмите «Отмена».",
			keys: [][]button{{d.button("Отмена", "cancel")}},
		}, nil
	case action == "publish" && d.text != "":
		// Cleared before anything is sent. Otherwise pressing twice would publish twice, and
		// the next text of the admin could end up in a broadcast.
		delete(b.broadcasts, sender)
		var groupIDs []string
		for i, g := range d.groups {
			if d.selected[i] {
				groupIDs = append(groupIDs, g.ID)
			}
		}
		var userIDs []string
		for i, u := range d.users {
			if d.selectedUsers[i] {
				userIDs = append(userIDs, u.ID)
			}
		}
		var recipients []int64
		var err error
		if extras, ok := b.opts.Backend.(AdminExtras); ok && len(userIDs) > 0 {
			recipients, err = extras.StartDirectBroadcast(ctx, sender, groupIDs, userIDs)
		} else {
			recipients, err = b.opts.Backend.StartBroadcast(ctx, sender, groupIDs)
		}
		if err != nil {
			return answer{}, err
		}
		b.sending.Add(1)
		go func() {
			defer b.sending.Done()
			b.publish(ctx, sender, recipients, d.text)
		}()
		return answer{text: fmt.Sprintf("Отправляю. Получателей: %d (%s).", len(recipients), d.names()), keys: backKeys()}, nil
	}
	return answer{}, errors.New("unexpected broadcast button")
}

// publish sends the text to all recipients and then tells the admin the result.
func (b *Bot) publish(ctx context.Context, admin int64, recipients []int64, text string) {
	failed := 0
	for _, id := range recipients {
		err := b.SendText(ctx, id, text)
		var refusal *apiError
		if errors.As(err, &refusal) && refusal.retryAfter > 0 {
			if !sleep(ctx, min(refusal.retryAfter, maxRetryAfter)) {
				return
			}
			err = b.SendText(ctx, id, text)
		}
		if err != nil {
			failed++
			b.opts.Logger.Warn("broadcast to one recipient failed", "telegram_id", id, "error", err)
		}
		if !sleep(ctx, broadcastPause) {
			return
		}
	}
	if err := b.SendText(ctx, admin, fmt.Sprintf("Рассылка завершена. Отправлено: %d, не доставлено: %d.", len(recipients)-failed, failed)); err != nil {
		b.opts.Logger.Error("report broadcast", "error", err)
	}
}

// sleep waits and reports false if ctx ended before.
func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-time.After(d):
		return true
	case <-ctx.Done():
		return false
	}
}
