package screens

import (
	"strings"
	"time"
)

// ReminderMessage is the text a chat receives when its reminder fires (PLAN.md §4.6).
// today is the local date at sending time: a reminder that arrives late, after midnight,
// must say "Heute" instead of "Morgen". The buttons (Done, snooze) come with milestone M3.
func ReminderMessage(lang, pickupDay, today string, items []Item) Screen {
	short := ShortDate(lang, pickupDay)
	var head string
	d, err1 := time.Parse("2006-01-02", pickupDay)
	n, err2 := time.Parse("2006-01-02", today)
	switch diff := int(d.Sub(n).Hours() / 24); {
	case err1 != nil || err2 != nil || diff < 0 || diff > 1:
		head = t(lang, "reminder_on", "date", short)
	case diff == 0:
		head = t(lang, "reminder_today", "date", short)
	default:
		head = t(lang, "reminder_tomorrow", "date", short)
	}
	lines := make([]string, 0, len(items))
	for _, it := range items {
		lines = append(lines, ItemText(lang, it))
	}
	return Screen{Text: head + "\n" + strings.Join(lines, "\n")}
}
