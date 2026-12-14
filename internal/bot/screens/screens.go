// Package screens builds what the bot shows: a text plus an optional inline keyboard.
//
// Every screen is a pure function: the same input always gives the same
// output, and nothing here talks to Telegram or the database. That makes
// screens easy to test with "golden files" (PLAN.md §4.1): the test saves the
// output once, and later runs fail if a screen changes by accident.
package screens

import (
	"github.com/go-telegram/bot/models"
)

// Screen is one message: its text and, if it has buttons, its keyboard.
type Screen struct {
	Text     string
	Keyboard *models.InlineKeyboardMarkup // nil = no buttons
}

// Welcome is the first message after /start for a chat that is not set up yet.
//
// private is true in private chats: only there the setup and the language button are
// offered. In a group, changing the language affects everybody, so it will become an
// admin-only setting once group administration exists (milestone M4), and the setup
// in groups comes with M4 as well.
func Welcome(lang string, private bool) Screen {
	if !private {
		return Screen{Text: t(lang, "welcome_text") + "\n\n" + t(lang, "welcome_group_note")}
	}
	return Screen{Text: t(lang, "welcome_text"), Keyboard: kb(
		row(btn(t(lang, "btn_setup"), CbWizStart)),
		// The button offers the OTHER language, labelled in that language.
		row(btn(t(lang, "button_switch_lang"), CbLangPrefix+otherLang(lang))),
	)}
}

// Help is the text for /help, with a button to request a missing city.
// withMenu adds a way back to the menu (for chats that finished the setup).
func Help(lang string, withMenu bool) Screen {
	rows := [][]models.InlineKeyboardButton{row(btn(t(lang, "btn_wish_city"), CbCityBegin))}
	if withMenu {
		rows = append(rows, row(btn(t(lang, "btn_menu"), CbHome)))
	}
	return Screen{Text: t(lang, "help_text"), Keyboard: kb(rows...)}
}

// otherLang returns the language the switch button leads to.
func otherLang(lang string) string {
	if lang == "de" {
		return "en"
	}
	return "de"
}
