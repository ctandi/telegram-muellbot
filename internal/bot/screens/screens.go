// Package screens builds what the bot shows: a text plus an optional inline keyboard.
//
// Every screen is a pure function: the same input always gives the same
// output, and nothing here talks to Telegram or the database. That makes
// screens easy to test with "golden files" (PLAN.md §4.1): the test saves the
// output once, and later runs fail if a screen changes by accident.
package screens

import (
	"github.com/go-telegram/bot/models"

	"github.com/ctandi/telegram-muellbot/internal/i18n"
)

// Screen is one message: its text and, if it has buttons, its keyboard.
type Screen struct {
	Text     string
	Keyboard *models.InlineKeyboardMarkup // nil = no buttons
}

// Callback data is limited to 64 bytes by Telegram. The scheme is
// "<area>:<action>[:<argument>]" (PLAN.md §4.1).
const (
	CallbackLangPrefix = "set:lang:" // followed by a language code, e.g. "set:lang:en"
)

// Welcome is the first message after /start.
//
// canSwitchLang is true in private chats only: in a group, changing the
// language affects everybody, so it will become an admin-only setting once
// group administration exists (milestone M4).
func Welcome(lang string, canSwitchLang bool) Screen {
	s := Screen{Text: i18n.T(lang, "welcome_text")}
	if canSwitchLang {
		// The button offers the OTHER language, labelled in that language.
		other := otherLang(lang)
		s.Keyboard = &models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{{
			{Text: i18n.T(lang, "button_switch_lang"), CallbackData: CallbackLangPrefix + other},
		}}}
	}
	return s
}

// Help is the text for /help.
func Help(lang string) Screen {
	return Screen{Text: i18n.T(lang, "help_text")}
}

// otherLang returns the language the switch button leads to.
func otherLang(lang string) string {
	if lang == "de" {
		return "en"
	}
	return "de"
}
