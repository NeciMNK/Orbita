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
		text: fmt.Sprintf("Ваш сервер для сайтов ИИ, %s, сейчас недоступен.\n\n"+
			"Можно подождать, пока он снова заработает, или временно перейти на другой сервер. С другим сервером сайты ИИ "+
			"увидят другой адрес и могут попросить войти снова. На остальной трафик это не влияет.", nodeName),
		keys: [][]button{{{"Подождать", "pin:wait:" + ref}, {"Переключить пока", "pin:switch:" + ref}}},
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
			text: "Хорошо, сайты ИИ подождут, пока ваш сервер снова заработает.",
			keys: [][]button{{{"Всё-таки переключить пока", "pin:switch:" + ref}}},
		}, nil
	}
	return answer{
		text: "Готово. В течение минуты сайты ИИ начнут открываться через другой сервер, а когда ваш заработает, вернутся на него.",
		keys: [][]button{{{"Вернуться к ожиданию", "pin:wait:" + ref}}},
	}, nil
}
