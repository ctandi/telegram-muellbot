package screens

import (
	"strings"

	"github.com/go-telegram/bot/models"

	"github.com/ctandi/telegram-muellbot/internal/waste"
)

// Home is the main menu. next is the nearest upcoming pickup day (nil if unknown).
// pausedUntil is "" when reminders are on, "forever", or the date they resume.
func Home(lang, address, today string, next *Day, pausedUntil string, group bool) Screen {
	text := t(lang, "home_title", "address", address) + "\n"
	if next == nil {
		text += t(lang, "home_nothing")
	} else {
		parts := make([]string, 0, len(next.Items))
		for _, it := range next.Items {
			parts = append(parts, ItemText(lang, it))
		}
		text += t(lang, "home_next", "when", FriendlyDate(lang, next.Date, today)+" "+strings.Join(parts, " · "))
	}
	if pausedUntil == "forever" {
		text += "\n" + t(lang, "pause_forever")
	} else if pausedUntil != "" {
		text += "\n" + t(lang, "home_paused", "date", pausedUntil)
	}
	// While paused, the button resumes with one tap (/resume); otherwise it opens the pause choices (/pause).
	pauseBtn := btn(t(lang, "btn_pause"), CbPause)
	if pausedUntil != "" {
		pauseBtn = btn(t(lang, "btn_resume"), CbPausePfx+"resume")
	}
	rows := [][]models.InlineKeyboardButton{
		row(btn(t(lang, "btn_dates"), CbDatesDate), btn(t(lang, "btn_reminders"), CbReminders)),
		row(btn(t(lang, "btn_bins"), CbBins), btn(t(lang, "btn_address"), CbAddress)),
		row(pauseBtn, btn(t(lang, "btn_settings"), CbSettings)),
	}
	// The duty rotation only exists in groups (PLAN.md §4.7).
	if group {
		rows = append(rows, row(btn(t(lang, "btn_rotation"), CbRotation), btn(t(lang, "btn_help"), CbHelp)))
	} else {
		rows = append(rows, row(btn(t(lang, "btn_help"), CbHelp)))
	}
	return Screen{Text: text, Keyboard: kb(rows...)}
}

// Dates shows the next 14 days (byBin=false) or the next dates per bin (byBin=true).
func Dates(lang, today string, byBin bool, days []Day, perBin map[waste.Type][]string) Screen {
	var text string
	if byBin {
		text = t(lang, "dates_by_bin_title") + "\n"
		empty := true
		for _, ty := range waste.All {
			dates := perBin[ty]
			if len(dates) == 0 {
				continue
			}
			empty = false
			parts := make([]string, 0, len(dates))
			for _, d := range dates {
				parts = append(parts, FriendlyDate(lang, d, today))
			}
			text += "\n" + ty.Emoji() + " " + ty.Name(lang) + "\n" + strings.Join(parts, "\n")
			text += "\n"
		}
		if empty {
			text += "\n" + t(lang, "nothing_known")
		}
	} else {
		text = t(lang, "dates_title") + "\n\n"
		if len(days) == 0 {
			text += t(lang, "dates_empty")
		} else {
			text += DayList(lang, days, today)
		}
	}
	toggle := row(btn(t(lang, "btn_by_bin"), CbDatesBin))
	if byBin {
		toggle = row(btn(t(lang, "btn_by_date"), CbDatesDate))
	}
	return Screen{Text: strings.TrimRight(text, "\n"), Keyboard: kb(
		toggle,
		row(btn(t(lang, "btn_next"), CbNext), btn(t(lang, "btn_week"), CbWeek)),
		row(btn(t(lang, "btn_back"), CbHome)),
	)}
}

// Next is /next: the next pickup days (the caller passes the first few).
func Next(lang, today string, days []Day) Screen {
	if len(days) == 0 {
		return Screen{Text: t(lang, "nothing_known"), Keyboard: datesAndMenu(lang)}
	}
	return Screen{Text: t(lang, "next_title") + "\n\n" + DayList(lang, days, today), Keyboard: datesAndMenu(lang)}
}

// Week is /week: the next 7 days.
func Week(lang, today string, days []Day) Screen {
	text := t(lang, "week_title") + "\n\n"
	if len(days) == 0 {
		text += t(lang, "week_empty")
	} else {
		text += DayList(lang, days, today)
	}
	return Screen{Text: text, Keyboard: datesAndMenu(lang)}
}

// datesAndMenu is the keyboard under /next and /week: back to the dates, or to the menu.
func datesAndMenu(lang string) *models.InlineKeyboardMarkup {
	return kb(row(btn(t(lang, "btn_dates"), CbDatesDate), btn(t(lang, "btn_menu"), CbHome)))
}

// Bins is the menu version of the bin toggles (changes are saved immediately).
func Bins(lang string, bins []BinChoice) Screen {
	rows := binToggleRows(lang, CbBinPfx, bins)
	rows = append(rows, row(btn(t(lang, "btn_back"), CbHome)))
	return Screen{Text: t(lang, "bins_title") + operatorLines(lang, bins), Keyboard: kb(rows...)}
}

// NeedsSetup is shown when a command needs an address first.
func NeedsSetup(lang string) Screen {
	return Screen{Text: t(lang, "needs_setup"), Keyboard: kb(row(btn(t(lang, "btn_setup"), CbWizStart)))}
}
