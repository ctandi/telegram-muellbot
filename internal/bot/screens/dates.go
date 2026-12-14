package screens

import (
	"strconv"
	"strings"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/i18n"
	"github.com/ctandi/telegram-muellbot/internal/waste"
)

func t(lang, key string, pairs ...string) string { return i18n.T(lang, key, pairs...) }
func itoa(n int) string                          { return strconv.Itoa(n) }

// Item is one bin that is collected on a day.
type Item struct {
	Type    waste.Type
	Label   string // the provider's own label; shown for waste.Other only
	Shifted bool   // moved because of a public holiday
	// Operators are the services that deliver this line, e.g. ["ALBA", "Cederbaum"]. Only set for
	// bins with a service choice when the household has both or does not know which one it has
	// (PLAN.md §3.6); otherwise empty, and the line stays short.
	Operators []string
}

// Day is one pickup day with everything collected on it.
type Day struct {
	Date  string // "YYYY-MM-DD"
	Items []Item
}

// FriendlyDate turns a date into words (PLAN.md §4.1): "Heute (Di, 15.12.)",
// "Morgen (Di, 15.12.)", "In 3 Tagen (Fr, 18.12.)", and "Fr, 25.12." for dates further away.
// today is the current local date, so tests don't depend on the clock.
func FriendlyDate(lang, date, today string) string {
	d, err1 := time.Parse("2006-01-02", date)
	n, err2 := time.Parse("2006-01-02", today)
	if err1 != nil || err2 != nil {
		return date
	}
	short := ShortDate(lang, date)
	switch diff := int(d.Sub(n).Hours() / 24); {
	case diff == 0:
		return t(lang, "date_today") + " (" + short + ")"
	case diff == 1:
		return t(lang, "date_tomorrow") + " (" + short + ")"
	case diff >= 2 && diff <= 7:
		return t(lang, "date_in_days", "n", itoa(diff)) + " (" + short + ")"
	}
	return short
}

// ItemText is "⚫ Restmüll" or "🟡 Gelber Sack (verschoben)".
func ItemText(lang string, it Item) string {
	name := it.Type.Name(lang)
	if it.Type == waste.Other && it.Label != "" {
		name = it.Label
	}
	s := it.Type.Emoji() + " " + name
	if len(it.Operators) > 0 {
		s += " (" + strings.Join(it.Operators, " + ") + ")"
	}
	if it.Shifted {
		s += " (" + t(lang, "date_shifted") + ")"
	}
	return s
}

// DayBlock is two lines: the friendly date, then the bins.
func DayBlock(lang string, d Day, today string) string {
	parts := make([]string, 0, len(d.Items))
	for _, it := range d.Items {
		parts = append(parts, ItemText(lang, it))
	}
	return FriendlyDate(lang, d.Date, today) + "\n" + strings.Join(parts, " · ")
}

// DayList joins several days, separated by a blank line.
func DayList(lang string, days []Day, today string) string {
	blocks := make([]string, 0, len(days))
	for _, d := range days {
		blocks = append(blocks, DayBlock(lang, d, today))
	}
	return strings.Join(blocks, "\n\n")
}

// ShortDate is "Di, 15.12." (weekday and date).
func ShortDate(lang, date string) string {
	d, err := time.Parse("2006-01-02", date)
	if err != nil {
		return date
	}
	return t(lang, "wd_"+itoa(int(d.Weekday()))) + ", " + d.Format("02.01.")
}
