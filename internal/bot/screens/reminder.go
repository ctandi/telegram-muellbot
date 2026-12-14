package screens

import (
	"strings"
	"time"

	"github.com/go-telegram/bot/models"
)

// ReminderMessage is the message a chat receives when its reminder fires (PLAN.md §4.6),
// with the buttons "Rausgestellt" and "In 1 Std. nochmal".
// today is the local date at sending time: a reminder that arrives late, after midnight,
// must say "Heute" instead of "Morgen".
func ReminderMessage(lang, pickupDay, today string, items []Item) Screen {
	return pickupMessage(lang, pickupDay, today, items, "reminder")
}

// FollowUpMessage is the second, third, ... message when nobody pressed "Rausgestellt",
// and the message that arrives after "In 1 Std. nochmal".
func FollowUpMessage(lang, pickupDay, today string, items []Item) Screen {
	return pickupMessage(lang, pickupDay, today, items, "followup")
}

func pickupMessage(lang, pickupDay, today string, items []Item, kind string) Screen {
	short := ShortDate(lang, pickupDay)
	var head string
	d, err1 := time.Parse("2006-01-02", pickupDay)
	n, err2 := time.Parse("2006-01-02", today)
	switch diff := int(d.Sub(n).Hours() / 24); {
	case err1 != nil || err2 != nil || diff < 0 || diff > 1:
		head = t(lang, kind+"_on", "date", short)
	case diff == 0:
		head = t(lang, kind+"_today", "date", short)
	default:
		head = t(lang, kind+"_tomorrow", "date", short)
	}
	lines := make([]string, 0, len(items))
	for _, it := range items {
		lines = append(lines, ItemText(lang, it))
	}
	return Screen{Text: head + "\n" + strings.Join(lines, "\n"), Keyboard: ReminderButtons(lang, pickupDay)}
}

// ReminderButtons are the two buttons under every reminder. The pickup day travels in the
// button data (as YYYYMMDD), so a press finds its record without any session.
func ReminderButtons(lang, pickupDay string) *models.InlineKeyboardMarkup {
	tok := DayToken(pickupDay)
	return kb(row(btn(t(lang, "btn_done"), CbDonePfx+tok), btn(t(lang, "btn_snooze"), CbSnoozePfx+tok)))
}

// DayToken turns "2030-01-15" into "20300115" (and back with ParseDayToken).
func DayToken(day string) string { return strings.ReplaceAll(day, "-", "") }

// ParseDayToken is the reverse of DayToken; ok is false if it isn't a valid date.
func ParseDayToken(tok string) (day string, ok bool) {
	d, err := time.Parse("20060102", tok)
	if err != nil || len(tok) != 8 {
		return "", false
	}
	return d.Format("2006-01-02"), true
}

// Done is what the reminder message turns into after "Rausgestellt". name is empty in
// private chats. There are no buttons any more.
func Done(lang, name, clock string) Screen {
	if name == "" {
		return Screen{Text: t(lang, "done_text", "time", clock)}
	}
	return Screen{Text: t(lang, "done_by_text", "name", name, "time", clock)}
}
