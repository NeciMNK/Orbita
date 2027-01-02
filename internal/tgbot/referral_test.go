package tgbot

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// referralBackend adds the referral program to the backend with working invite codes.
type referralBackend struct {
	groupBackend
	summary   ReferralSummary
	err       error
	inviteErr error
}

func (b referralBackend) ReferralSummary(context.Context, int64) (ReferralSummary, error) {
	return b.summary, b.err
}

func (b referralBackend) Invite(ctx context.Context, id int64) (string, time.Time, error) {
	if b.inviteErr != nil {
		return "", time.Time{}, b.inviteErr
	}
	return b.groupBackend.Invite(ctx, id)
}

func TestInviteShowsReferralProgram(t *testing.T) {
	gold := ReferralSummary{
		Enabled: true, LevelName: "Silver", Referrals: 7, SignupBonusCents: 5000, RevenueSharePct: 10,
		EarnedCents: 35005, Currency: "RUB", NextLevelName: "Gold", NextLevelIn: 3,
	}
	top, base, off := gold, gold, gold
	top.NextLevelName, top.NextLevelIn = "", 0
	base.LevelName = ""
	off.Enabled = false
	chain, direct, noRate := gold, gold, gold
	chain.MaxDepth, chain.EffectiveSubReferralPct = 3, 5
	direct.MaxDepth, direct.EffectiveSubReferralPct = 1, 5
	noRate.MaxDepth = 3
	const code = "/start CODE"
	money := []string{"Реферальная", "RUB", "Бонус", "заработано", "уровень", "%"}
	for _, tt := range []struct {
		name      string
		summary   ReferralSummary
		err       error
		inviteErr error
		hidden    bool
		want      []string
		lacks     []string
	}{
		{name: "on", summary: gold, want: []string{
			"Ваш уровень: Silver", "Приглашено друзей: 7", "Бонус за друга: 50.00 RUB", "Процент от оплат друзей: 10%",
			"Всего заработано: 350.05 RUB", "До уровня «Gold» осталось пригласить: 3", code}},
		{name: "highest level", summary: top, want: []string{"Silver", code}, lacks: []string{"До уровня"}},
		{name: "chain", summary: chain, want: []string{"Процент от оплат друзей: 10%\n+ 5% от дохода их рефералов (до 3 ур.)\nВсего заработано", code}},
		{name: "direct referrals only", summary: direct, want: []string{code}, lacks: []string{"от дохода"}},
		{name: "chain without a rate", summary: noRate, want: []string{code}, lacks: []string{"от дохода"}},
		{name: "base level", summary: base, want: []string{"Ваш уровень: базовый", code}},
		{name: "off", summary: off, want: []string{code}, lacks: money},
		{name: "hidden billing", summary: gold, hidden: true, want: []string{code}, lacks: money},
		{name: "failure", summary: gold, err: errors.New("internal detail"), want: []string{code}, lacks: append(money, "internal")},
		// Too many open codes must not hide the earnings.
		{name: "no code", summary: gold, inviteErr: UserError("слишком много кодов"), want: []string{"350.05 RUB", "слишком много кодов"}, lacks: []string{code}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			backend := referralBackend{
				groupBackend{&fakeBackend{accounts: map[int64]Account{userID: {Status: "active", HideBilling: tt.hidden}}}}, tt.summary, tt.err, tt.inviteErr,
			}
			b, err := New(Options{Token: testToken, Backend: backend})
			if err != nil {
				t.Fatal(err)
			}
			pressed, err := b.pressMenu(context.Background(), userID, "invite")
			if err != nil {
				t.Fatal(err)
			}
			for source, text := range map[string]string{"button": pressed.text, "command": b.reply(context.Background(), userID, "", "/invite").text} {
				for _, part := range tt.want {
					if !strings.Contains(text, part) {
						t.Errorf("%s: %q lacks %q", source, text, part)
					}
				}
				for _, part := range tt.lacks {
					if strings.Contains(text, part) {
						t.Errorf("%s: %q contains %q", source, text, part)
					}
				}
			}
		})
	}
}
