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
// State transitions: picking (choose groups with buttons) -> composing ("Next") -> confirming
// (the admin has sent the text) -> gone ("Publish"). The groups come first on purpose: whoever
// writes the text before the audience easily sends it to the wrong one. /cancel, the button
// "Cancel", a new /broadcast and broadcastTTL end it in any state.
type broadcast struct {
	seq       int // part of the button data, so that buttons of an older broadcast do nothing
	groups    []Group
	selected  map[int]bool // by index in groups
	composing bool
	text      string // set while confirming
	startedAt time.Time
}

func (d *broadcast) button(text, action string) button {
	return button{Text: text, Data: fmt.Sprintf("bc:%d:%s", d.seq, action)}
}

// names returns the names of the selected groups.
func (d *broadcast) names() string {
	var out []string
	for i, g := range d.groups {
		if d.selected[i] {
			out = append(out, g.Name)
		}
	}
	return strings.Join(out, ", ")
}

// menu shows the groups with their selection.
func (d *broadcast) menu() answer {
	out := answer{text: "Who should receive the message? Select one or more groups, then press Next."}
	for i, g := range d.groups {
		mark := "☐"
		if d.selected[i] {
			mark = "☑"
		}
		out.keys = append(out.keys, []button{d.button(fmt.Sprintf("%s %s (%d)", mark, g.Name, g.Members), "t"+strconv.Itoa(i))})
	}
	out.keys = append(out.keys, []button{d.button("Next", "next"), d.button("Cancel", "cancel")})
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
		return answer{}, UserError("This command is for administrators only.")
	}
	groups, err := b.opts.Backend.BroadcastGroups(ctx)
	if err != nil {
		return answer{}, err
	}
	if len(groups) == 0 {
		return answer{}, UserError("There are no client groups yet.")
	}
	delete(b.extending, sender) // see startExtend
	b.lastSeq++
	d := &broadcast{seq: b.lastSeq, groups: groups[:min(len(groups), maxGroupButtons)], selected: make(map[int]bool), startedAt: b.now()}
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
		return answer{text: "Only text can be sent. Write the message, or send /cancel."}, true
	}
	d.composing, d.text = false, text
	const maxPreview = 3500 // leaves room for the rest within the 4096 characters of a message
	preview := text
	if utf8.RuneCountInString(preview) > maxPreview {
		preview = string([]rune(preview)[:maxPreview]) + "…"
	}
	return answer{
		text: "To: " + d.names() + "\n\n" + preview,
		keys: [][]button{{d.button("Publish", "publish"), d.button("Edit", "edit"), d.button("Cancel", "cancel")}},
	}, true
}

// pressBroadcast handles the buttons. data is "<seq>:<action>".
func (b *Bot) pressBroadcast(ctx context.Context, sender int64, data string) (answer, error) {
	// Checked again: the person may have lost the role since the menu was sent.
	if !slices.Contains(b.opts.AdminIDs, sender) {
		return answer{}, UserError("This command is for administrators only.")
	}
	seq, action, _ := strings.Cut(data, ":")
	d := b.activeBroadcast(sender)
	if d == nil || strconv.Itoa(d.seq) != seq {
		return answer{}, UserError("This broadcast is over. Send /broadcast to start a new one.")
	}
	if text, ok := strings.CutPrefix(action, "t"); ok {
		i, err := strconv.Atoi(text)
		if err != nil || i < 0 || i >= len(d.groups) || d.composing || d.text != "" {
			return answer{}, errors.New("unexpected group button")
		}
		d.selected[i] = !d.selected[i]
		return d.menu(), nil
	}
	switch {
	case action == "cancel":
		delete(b.broadcasts, sender)
		return answer{text: "Canceled."}, nil
	case action == "next" || action == "edit":
		if d.names() == "" {
			menu := d.menu()
			menu.text = "Select at least one group first."
			return menu, nil
		}
		d.composing, d.text = true, ""
		return answer{text: "To: " + d.names() + "\n\nNow send me the message, or /cancel."}, nil
	case action == "publish" && d.text != "":
		// Cleared before anything is sent. Otherwise pressing twice would publish twice, and
		// the next text of the admin could end up in a broadcast.
		delete(b.broadcasts, sender)
		var ids []string
		for i, g := range d.groups {
			if d.selected[i] {
				ids = append(ids, g.ID)
			}
		}
		recipients, err := b.opts.Backend.StartBroadcast(ctx, sender, ids)
		if err != nil {
			return answer{}, err
		}
		b.sending.Add(1)
		go func() {
			defer b.sending.Done()
			b.publish(ctx, sender, recipients, d.text)
		}()
		return answer{text: fmt.Sprintf("Sending to %d recipients (%s).", len(recipients), d.names())}, nil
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
	if err := b.SendText(ctx, admin, fmt.Sprintf("Broadcast finished: %d sent, %d failed.", len(recipients)-failed, failed)); err != nil {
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
