package screens

import "github.com/go-telegram/bot/models"

// Privacy is what the bot stores and what it doesn't (PLAN.md §8.2). withMenu: the chat is set up,
// so a button back to the menu makes sense.
func Privacy(lang string, withMenu bool) Screen {
	rows := [][]models.InlineKeyboardButton{row(btn(t(lang, "btn_delete"), CbDelete))}
	if withMenu {
		rows = append(rows, row(btn(t(lang, "btn_menu"), CbHome)))
	}
	return Screen{Text: t(lang, "privacy_text"), Keyboard: kb(rows...)}
}

// DeleteConfirm asks once before everything of a chat is erased.
func DeleteConfirm(lang string, group bool) Screen {
	key := "delete_confirm"
	if group {
		key = "delete_confirm_group"
	}
	return Screen{Text: t(lang, key), Keyboard: kb(
		row(btn(t(lang, "btn_delete_yes"), CbDeleteYes)),
		row(btn(t(lang, "btn_cancel"), CbPrivacy)),
	)}
}

// Deleted is the answer after the data is gone. It has no buttons: nothing is left to open.
func Deleted(lang string) Screen { return Screen{Text: t(lang, "deleted_text")} }

// RateLimited is shown when a chat used a function too often (PLAN.md §8.3).
func RateLimited(lang string) Screen { return Screen{Text: t(lang, "rate_limited_text")} }

// RotationFull is shown when a group's duty rotation has reached its size limit.
func RotationFull(lang string, max int) Screen {
	return Screen{Text: t(lang, "rotation_full_text", "max", itoa(max))}
}

// WithGroupNote adds the warning that everybody in a group can read what is typed there.
func WithGroupNote(lang string, s Screen) Screen {
	s.Text += "\n\n" + t(lang, "group_address_note")
	return s
}
