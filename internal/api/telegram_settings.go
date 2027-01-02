package api

// This file keeps the settings of the Telegram bot that admins change in the panel, and the languages
// that Telegram users have chosen. The token and the admins of the bot stay in the environment.
//
// The refusals in the other telegram files are texts of the same catalog as those of the bot, in the
// language of the person who gets them; see MemoryStore.texts.

import (
	"context"
	"fmt"
	"net/http"

	"github.com/NeciMNK/orbita/internal/billing"
	"github.com/NeciMNK/orbita/internal/tgbot"
)

// maxTelegramLanguages bounds the state file: everybody who finds the bot can choose a language.
const maxTelegramLanguages = 50_000

// TelegramSettings is the TelegramSettings schema of api/openapi.yaml.
type TelegramSettings struct {
	// EnabledLanguages are offered to users. With a single one, nobody is asked.
	EnabledLanguages []string `json:"enabled_languages"`
	DefaultLanguage  string   `json:"default_language"` // of users without a choice
}

// telegramRecord is the stored form of everything in this file.
type telegramRecord struct {
	Settings      TelegramSettings `json:"settings"`
	UserLanguages map[int64]string `json:"user_languages"` // by Telegram ID
}

func defaultTelegramSettings() TelegramSettings {
	return TelegramSettings{EnabledLanguages: []string{tgbot.DefaultLanguage}, DefaultLanguage: tgbot.DefaultLanguage}
}

func (t TelegramSettings) normalize() (TelegramSettings, error) {
	enabled, def, err := tgbot.NormalizeLanguages(t.EnabledLanguages, t.DefaultLanguage)
	if err != nil {
		return t, fmt.Errorf("%w: %w", billing.ErrInvalid, err)
	}
	return TelegramSettings{enabled, def}, nil
}

// OnTelegramSettings calls a function with the current settings and again after each change. It must
// return quickly and must not use the store.
func (s *MemoryStore) OnTelegramSettings(apply func(TelegramSettings)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onTelegram = apply
	apply(s.telegram)
}

// TelegramSettings returns the settings of the bot.
func (s *MemoryStore) TelegramSettings() TelegramSettings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.telegram
}

// UpdateTelegramSettings applies a change to the settings of the bot and returns the new ones. A
// running bot follows at once.
func (s *MemoryStore) UpdateTelegramSettings(change func(*TelegramSettings), actor Actor) (TelegramSettings, error) {
	s.mu.Lock()
	defer s.unlock()
	settings := s.telegram
	change(&settings)
	settings, err := settings.normalize()
	if err != nil {
		return TelegramSettings{}, err
	}
	s.telegram = settings
	s.record("telegram_settings.update", "telegram_settings", "", actor, map[string]any{
		"enabled_languages": settings.EnabledLanguages, "default_language": settings.DefaultLanguage})
	if s.onTelegram != nil {
		s.onTelegram(settings)
	}
	return settings, nil
}

func (s *server) getTelegramSettings(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.Store.TelegramSettings())
}

func (s *server) updateTelegramSettings(w http.ResponseWriter, r *http.Request) {
	// Missing fields keep their value: a client that does not know one must not reset it.
	var req struct {
		EnabledLanguages *[]string `json:"enabled_languages"`
		DefaultLanguage  *string   `json:"default_language"`
	}
	if !s.readJSON(w, r, &req) {
		return
	}
	if req.EnabledLanguages != nil && len(*req.EnabledLanguages) == 0 {
		s.writeError(w, http.StatusBadRequest, "enabled_languages must not be empty")
		return
	}
	settings, err := s.Store.UpdateTelegramSettings(func(t *TelegramSettings) {
		assign(&t.EnabledLanguages, req.EnabledLanguages)
		assign(&t.DefaultLanguage, req.DefaultLanguage)
	}, s.actor(r))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, settings)
}

// texts returns the texts for a Telegram user. It requires s.mu to be held.
func (s *MemoryStore) texts(telegramID int64) *tgbot.Texts {
	return tgbot.TextsFor(tgbot.ResolveLanguage(s.telegram.EnabledLanguages, s.telegram.DefaultLanguage, s.telegramLangs[telegramID]))
}

var _ tgbot.LanguageBackend = (*TelegramBackend)(nil)

// UserLanguage implements tgbot.LanguageBackend.
func (b *TelegramBackend) UserLanguage(_ context.Context, telegramID int64) (string, bool, error) {
	b.store.mu.RLock()
	defer b.store.mu.RUnlock()
	lang, chosen := b.store.telegramLangs[telegramID]
	return lang, chosen, nil
}

// SetUserLanguage implements tgbot.LanguageBackend.
func (b *TelegramBackend) SetUserLanguage(_ context.Context, telegramID int64, lang string) error {
	s := b.store
	s.mu.Lock()
	defer s.unlockDeferred() // strangers can cause this, so it must not cost a disk write each time
	_, known := s.telegramLangs[telegramID]
	if !known && len(s.telegramLangs) >= maxTelegramLanguages && s.userByTelegram(telegramID) == nil {
		return nil // strangers then get the default language; clients can always choose
	}
	s.telegramLangs[telegramID] = lang
	s.MarkDirty()
	return nil
}
