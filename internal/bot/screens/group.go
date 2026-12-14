package screens

import (
	"html"
	"strconv"
	"strings"

	"github.com/go-telegram/bot/models"
)

// Member is one person in a group's duty rotation.
type Member struct {
	UserID int64
	Name   string
}

// Rotation is the panel of /rotation: the people in order, a marker on who is next, and the
// buttons. nextIdx is the index of the person who is up at the next pickup (-1 = nobody),
// nextDate is that pickup day as "YYYY-MM-DD" ("" = no pickup known).
func Rotation(lang string, members []Member, nextIdx int, nextDate string) Screen {
	text := t(lang, "rotation_title") + "\n\n"
	if len(members) == 0 {
		text += t(lang, "rotation_empty")
	} else {
		lines := make([]string, 0, len(members))
		for i, m := range members {
			line := itoa(i+1) + ". " + m.Name
			if i == nextIdx && nextDate != "" {
				line += " " + t(lang, "rotation_next_mark", "date", ShortDate(lang, nextDate))
			}
			lines = append(lines, line)
		}
		text += strings.Join(lines, "\n") + "\n\n" + t(lang, "rotation_hint")
	}
	rows := [][]models.InlineKeyboardButton{
		row(btn(t(lang, "btn_join"), CbRotJoin), btn(t(lang, "btn_leave"), CbRotLeave)),
	}
	if len(members) > 1 {
		rows = append(rows, row(btn(t(lang, "btn_rot_skip"), CbRotSkip), btn(t(lang, "btn_order"), CbRotOrder)))
	}
	rows = append(rows, row(btn(t(lang, "btn_back"), CbHome)))
	return Screen{Text: text, Keyboard: kb(rows...)}
}

// RotationOrder is the screen for changing the order: one button per person, and once one is
// selected, the buttons to move that person up or down.
func RotationOrder(lang string, members []Member, selected int64) Screen {
	rows := make([][]models.InlineKeyboardButton, 0, len(members)+2)
	for i, m := range members {
		label := itoa(i+1) + ". " + m.Name
		if m.UserID == selected {
			label = "👉 " + label
		}
		rows = append(rows, row(btn(label, CbRotSelPfx+i64(m.UserID))))
	}
	if selected != 0 {
		id := i64(selected)
		rows = append(rows, row(btn(t(lang, "btn_up"), CbRotUpPfx+id), btn(t(lang, "btn_down"), CbRotDnPfx+id)))
	}
	rows = append(rows, row(btn(t(lang, "btn_ready"), CbRotation)))
	return Screen{Text: t(lang, "rotation_order_title"), Keyboard: kb(rows...)}
}

// CopyToGroup is the screen behind "Auch in einer Gruppe nutzen": the URL button opens Telegram's
// group picker for this bot, with the one-time token in the start parameter (PLAN.md §4.7).
func CopyToGroup(lang, url string) Screen {
	return Screen{Text: t(lang, "copy_title"), Keyboard: kb(
		row(models.InlineKeyboardButton{Text: t(lang, "btn_open_group"), URL: url}),
		row(btn(t(lang, "btn_menu"), CbHome)),
	)}
}

// CopyDone is the group's message after its settings were copied from a private chat.
func CopyDone(lang, address string) Screen {
	return Screen{Text: t(lang, "group_copy_done", "address", address), Keyboard: kb(
		row(btn(t(lang, "btn_join"), CbRotJoin)),
		row(btn(t(lang, "btn_menu"), CbHome)),
	)}
}

// HelpGroup is /help inside a group: requesting a city is a private-chat flow, so there is no such button.
func HelpGroup(lang string, withMenu bool) Screen {
	rows := [][]models.InlineKeyboardButton{row(btn(t(lang, "btn_privacy"), CbPrivacy))}
	if withMenu {
		rows = append(rows, row(btn(t(lang, "btn_menu"), CbHome)))
	}
	return Screen{Text: t(lang, "help_text"), Keyboard: kb(rows...)}
}

// Text screens without buttons.
func AdminOnly(lang string) Screen       { return Screen{Text: t(lang, "admin_only_text")} }
func RotationPrivate(lang string) Screen { return Screen{Text: t(lang, "rotation_private_only")} }
func CopyNotSetUp(lang string) Screen    { return Screen{Text: t(lang, "copy_not_set_up")} }
func CopyInvalid(lang string) Screen     { return Screen{Text: t(lang, "copy_invalid")} }
func CopyFailed(lang string) Screen      { return Screen{Text: t(lang, "copy_failed")} }

// Duty is the person who has to take the bins out at a pickup.
type Duty struct {
	UserID int64
	Name   string
}

// WithDuty adds the line "👤 Dran ist: <name>" to a reminder. The name becomes a mention
// (tg://user?id=…) so Telegram notifies that person. A mention needs HTML, so the whole text is
// escaped here: a name like "<b>" must never turn into markup (PLAN.md §4.7).
func WithDuty(lang string, s Screen, d Duty) Screen {
	mention := `<a href="tg://user?id=` + i64(d.UserID) + `">` + html.EscapeString(d.Name) + `</a>`
	return Screen{
		Text:     html.EscapeString(s.Text) + "\n\n" + t(lang, "duty_line", "mention", mention),
		Keyboard: s.Keyboard,
		HTML:     true,
	}
}

// PromptFor makes the "reply here" text of a group prompt: the hint, plus a mention of the person
// who has to answer. The mention is what makes the ForceReply selective, so only that person
// is asked to reply (PLAN.md §4.1). name may be empty.
func PromptFor(hint string, userID int64, name string) string {
	if name == "" {
		name = "👉"
	}
	return html.EscapeString(hint) + `
<a href="tg://user?id=` + i64(userID) + `">` + html.EscapeString(name) + `</a>`
}

func i64(n int64) string { return strconv.FormatInt(n, 10) }
