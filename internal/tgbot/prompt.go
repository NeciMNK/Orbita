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
	return b.send(ctx, telegramID, pinQuestion(nodeName, ref))
}

func pinQuestion(nodeName, ref string) answer {
	return answer{
		text: fmt.Sprintf("Your server for AI services, %s, is not available at the moment.\n\n"+
			"You can wait until it is back, or use another server until then. With another server, AI services will "+
			"see a different address and may ask you to log in again. All other traffic is not affected.", nodeName),
		keys: [][]button{{{"Wait", "pin:wait:" + ref}, {"Switch for now", "pin:switch:" + ref}}},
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
	if choice == "wait" {
		return answer{
			text: "OK, your AI traffic waits for your server.",
			keys: [][]button{{{"Switch for now after all", "pin:switch:" + ref}}},
		}, nil
	}
	return answer{
		text: "Done. Your AI traffic uses another server within a minute and returns to yours as soon as it is back.",
		keys: [][]button{{{"Go back to waiting", "pin:wait:" + ref}}},
	}, nil
}
