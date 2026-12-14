package screens

import (
	"strconv"
	"strings"

	"github.com/go-telegram/bot/models"

	"github.com/ctandi/telegram-muellbot/internal/waste"
)

// ReminderView is one reminder as the list shows it.
type ReminderView struct {
	ID        int64
	DayOffset int // -1 = day before, 0 = pickup day
	StartHour int // 15 = the window 15–16 Uhr
	Bins      []waste.Type
}

func dayWord(lang string, offset int) string {
	if offset == 0 {
		return t(lang, "day_of")
	}
	return t(lang, "day_before")
}

func hours(h int) (string, string) { return itoa(h), itoa(h + 1) }

// Reminders is the list of a chat's reminders. Windows are always shown as hours,
// never as an exact minute (PLAN.md §4.5).
func Reminders(lang string, list []ReminderView, canAdd bool, pausedUntil string) Screen {
	text := t(lang, "reminders_title") + "\n\n"
	var rows [][]models.InlineKeyboardButton
	if len(list) == 0 {
		text += t(lang, "reminders_empty")
	}
	for i, r := range list {
		bins := t(lang, "bins_all")
		if len(r.Bins) > 0 {
			parts := make([]string, len(r.Bins))
			for j, b := range r.Bins {
				parts[j] = b.Emoji()
			}
			bins = strings.Join(parts, " ")
		}
		from, to := hours(r.StartHour)
		text += t(lang, "reminder_line", "n", itoa(i+1), "when", dayWord(lang, r.DayOffset), "from", from, "to", to, "bins", bins) + "\n"
		rows = append(rows, row(
			btn("✏️ "+itoa(i+1), CbRemEditPfx+strconv.FormatInt(r.ID, 10)),
			btn("🗑️ "+itoa(i+1), CbRemDelPfx+strconv.FormatInt(r.ID, 10)),
		))
	}
	if len(list) > 0 {
		text += "\n" + t(lang, "reminders_hint")
	}
	// Pausing all reminders belongs here too, not only in the main menu (/pause and /resume).
	pauseBtn := btn(t(lang, "btn_pause"), CbPause)
	switch pausedUntil {
	case "":
	case "forever":
		text += "\n\n" + t(lang, "pause_forever")
		pauseBtn = btn(t(lang, "btn_resume"), CbPausePfx+"resume")
	default:
		text += "\n\n" + t(lang, "home_paused", "date", pausedUntil)
		pauseBtn = btn(t(lang, "btn_resume"), CbPausePfx+"resume")
	}
	head := [][]models.InlineKeyboardButton{}
	if canAdd {
		head = append(head, row(btn(t(lang, "btn_new_reminder"), CbRemNew)))
	}
	rows = append(head, rows...)
	rows = append(rows, row(pauseBtn), row(btn(t(lang, "btn_back"), CbHome)))
	return Screen{Text: strings.TrimRight(text, "\n"), Keyboard: kb(rows...)}
}

// ReminderDay is step 1 of adding a reminder: the day before or the pickup day.
func ReminderDay(lang string) Screen {
	return Screen{Text: t(lang, "rem_pick_day"), Keyboard: kb(
		row(btn(t(lang, "day_before"), CbRemOffPfx+"m1"), btn(t(lang, "day_of"), CbRemOffPfx+"0")),
		row(btn(t(lang, "btn_back"), CbReminders)),
	)}
}

// Window grid: 3 per row. Pickup-day windows end at 9 Uhr (PLAN.md §4.5).
const (
	firstHour      = 5
	lastHourBefore = 22 // the window 22–23 is the latest
	lastHourOfDay  = 8  // the window 8–9 is the latest on the pickup day
)

// ReminderWindow is step 2: the grid of one-hour windows.
func ReminderWindow(lang string, offset int) Screen {
	last := lastHourBefore
	if offset == 0 {
		last = lastHourOfDay
	}
	var rows [][]models.InlineKeyboardButton
	var cur []models.InlineKeyboardButton
	for h := firstHour; h <= last; h++ {
		from, to := hours(h)
		cur = append(cur, btn(from+"–"+to, CbRemWinPfx+itoa(h)))
		if len(cur) == 3 {
			rows = append(rows, cur)
			cur = nil
		}
	}
	if len(cur) > 0 {
		rows = append(rows, cur)
	}
	text := t(lang, "rem_pick_window", "when", dayWord(lang, offset))
	if offset == 0 {
		text += "\n\n" + t(lang, "rem_window_note")
	}
	rows = append(rows, row(btn(t(lang, "btn_back"), CbRemNew)))
	return Screen{Text: text, Keyboard: kb(rows...)}
}

// ReminderBins is step 3: all bins or a selection.
func ReminderBins(lang string, offset, startHour int, bins []BinChoice) Screen {
	from, to := hours(startHour)
	rows := binToggleRows(lang, CbRemBinPfx, bins)
	rows = append(rows,
		row(btn(t(lang, "btn_all_bins"), CbRemAll), btn(t(lang, "btn_save"), CbRemSave)),
		row(btn(t(lang, "btn_back"), CbRemOffPfx+offsetArg(offset))),
	)
	return Screen{Text: t(lang, "rem_pick_bins", "when", dayWord(lang, offset), "from", from, "to", to), Keyboard: kb(rows...)}
}

func offsetArg(offset int) string {
	if offset == 0 {
		return "0"
	}
	return "m1"
}

// WindowText is "zwischen 15 und 16 Uhr" for toasts.
func WindowText(lang string, startHour int) string {
	from, to := hours(startHour)
	return t(lang, "window_text", "from", from, "to", to)
}

// SavedToast is the short confirmation after saving a reminder.
func SavedToast(lang string, offset, startHour int) string {
	from, to := hours(startHour)
	return t(lang, "toast_reminder_saved", "when", dayWord(lang, offset), "from", from, "to", to)
}

// Preset is one of the reminder presets offered during setup (PLAN.md §4.2 step 7).
type Preset struct {
	Key       string // "evening", "day", "morning": the i18n key is "preset_<key>"
	DayOffset int
	StartHour int
}

// Presets are the windows offered during setup.
var Presets = []Preset{
	{Key: "evening", DayOffset: -1, StartHour: 18},
	{Key: "day", DayOffset: -1, StartHour: 15},
	{Key: "morning", DayOffset: 0, StartHour: 6},
}

// SetupReminders is setup step 7: presets as toggles.
func SetupReminders(lang string, on []bool) Screen {
	var rows [][]models.InlineKeyboardButton
	for i, p := range Presets {
		mark := "⬜ "
		if i < len(on) && on[i] {
			mark = "✅ "
		}
		rows = append(rows, row(btn(mark+t(lang, "preset_"+p.Key), CbWizPresetPfx+itoa(i))))
	}
	rows = append(rows,
		row(btn(t(lang, "btn_other_window"), CbWizRemOther)),
		row(btn(t(lang, "btn_continue"), CbWizRemDone)),
		cancelRow(lang),
	)
	return Screen{Text: t(lang, "setup_reminders"), Keyboard: kb(rows...)}
}

// Pause is the pause screen. pausedUntil is "" when not paused, "forever" for indefinitely, or a date to show.
func Pause(lang, pausedUntil string) Screen {
	text := t(lang, "pause_title")
	var rows [][]models.InlineKeyboardButton
	if pausedUntil != "" {
		if pausedUntil == "forever" {
			text = t(lang, "pause_forever")
		} else {
			text = t(lang, "pause_active", "date", pausedUntil)
		}
		rows = append(rows, row(btn(t(lang, "btn_resume"), CbPausePfx+"resume")))
	}
	rows = append(rows,
		row(btn(t(lang, "btn_pause_3d"), CbPausePfx+"3d"), btn(t(lang, "btn_pause_1w"), CbPausePfx+"1w"), btn(t(lang, "btn_pause_2w"), CbPausePfx+"2w")),
		row(btn(t(lang, "btn_pause_inf"), CbPausePfx+"inf")),
		row(btn(t(lang, "btn_back"), CbHome)),
	)
	return Screen{Text: text, Keyboard: kb(rows...)}
}

// SettingsView is what the settings screen shows.
type SettingsView struct {
	NagIntervalMin int // 0 = off
	NagUntilMin    int
	SkipAfterDone  bool
	Private        bool // private chats also get "use in a group too"
}

// Settings is the settings screen (PLAN.md §4.4).
func Settings(lang string, s SettingsView) Screen {
	mark := func(on bool, text string) string {
		if on {
			return "✅ " + text
		}
		return text
	}
	nag := row(
		btn(mark(s.NagIntervalMin == 30, t(lang, "btn_nag_30")), CbSetNagPfx+"30"),
		btn(mark(s.NagIntervalMin == 60, t(lang, "btn_nag_60")), CbSetNagPfx+"60"),
		btn(mark(s.NagIntervalMin == 120, t(lang, "btn_nag_120")), CbSetNagPfx+"120"),
		btn(mark(s.NagIntervalMin == 0, t(lang, "btn_nag_off")), CbSetNagPfx+"0"),
	)
	until := row()
	for _, h := range []int{21, 22, 23} {
		until = append(until, btn(mark(s.NagUntilMin == h*60, itoa(h)+":00"), CbSetUntil+itoa(h*60)))
	}
	skip := t(lang, "settings_skip_off")
	if s.SkipAfterDone {
		skip = t(lang, "settings_skip_on")
	}
	rows := [][]models.InlineKeyboardButton{
		row(btn(t(lang, "btn_language"), CbSetLang)),
		nag, until,
		row(btn(skip, CbSetSkip)),
	}
	if s.Private {
		rows = append(rows, row(btn(t(lang, "btn_copy_group"), CbGroupCopy)))
	}
	rows = append(rows, row(btn(t(lang, "btn_privacy"), CbPrivacy), btn(t(lang, "btn_delete"), CbDelete)))
	rows = append(rows, row(btn(t(lang, "btn_back"), CbHome)))
	return Screen{
		Text: t(lang, "settings_title") + "\n\n" + t(lang, "settings_lang") + "\n\n" + t(lang, "settings_nag") + "\n" +
			t(lang, "settings_until") + "\n" + skip + "\n" + t(lang, "settings_skip_note"),
		Keyboard: kb(rows...),
	}
}
