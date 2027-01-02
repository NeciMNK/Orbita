package tgbot

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// PromptPinOutage tells a user that the server to which their AI traffic is pinned is down,
// and asks whether to wait or to switch. It is a question and not an automatic change, since
// AI services may lock an account whose address changes. ref identifies the server in the
// answer and has at most 32 characters.
func (b *Bot) PromptPinOutage(ctx context.Context, telegramID int64, nodeName, ref string) error {
	return b.send(ctx, telegramID, pinQuestion(b.texts(ctx, telegramID), nodeName, ref))
}

func pinQuestion(t *Texts, nodeName, ref string) answer {
	return answer{
		text: fmt.Sprintf(t.PinQuestion, nodeName),
		keys: [][]button{{{t.BtnPinWait, "pin:wait:" + ref}, {t.BtnPinSwitch, "pin:switch:" + ref}}},
	}
}

// pressPin handles the answer. data is "<choice>:<ref>".
func (b *Bot) pressPin(ctx context.Context, sender int64, data string) (answer, error) {
	choice, ref, _ := strings.Cut(data, ":")
	if choice != "wait" && choice != "switch" {
		return answer{}, errors.New("unexpected button of an outage")
	}
	if err := b.opts.Backend.AnswerPinOutage(ctx, sender, ref, choice == "switch"); err != nil {
		return answer{}, err
	}
	t := b.texts(ctx, sender)
	if choice == "wait" {
		return answer{
			text: t.PinWait,
			keys: [][]button{{{t.BtnPinSwitchAfterAll, "pin:switch:" + ref}}},
		}, nil
	}
	return answer{
		text: t.PinSwitch,
		keys: [][]button{{{t.BtnPinWaitAgain, "pin:wait:" + ref}}},
	}, nil
}
