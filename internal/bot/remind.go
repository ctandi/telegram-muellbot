package bot

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/bot/screens"
	"github.com/ctandi/telegram-muellbot/internal/i18n"
	"github.com/ctandi/telegram-muellbot/internal/store"
	"github.com/ctandi/telegram-muellbot/internal/waste"
)

const flowRem = "rem"

// Steps of the "add or edit a reminder" flow (PLAN.md §4.5).
const (
	stepRemDay  = "day"
	stepRemWin  = "win"
	stepRemBins = "bins"
)

// pausedForever is the stored value for "pause until further notice" (the year 2100).
const pausedForever int64 = 4102444800

// remState is what the reminder flow remembers between taps.
type remState struct {
	Offset int   `json:"o"`
	Hour   int   `json:"h"`
	Mask   int   `json:"m"` // bins chosen; areaMask = all
	EditID int64 `json:"e,omitempty"`
}

// remindersScreen builds the list of the chat's reminders.
func (b *Bot) remindersScreen(ctx context.Context, chat store.Chat) screens.Screen {
	list, err := b.store.ListReminders(ctx, chat.ID)
	if err != nil {
		b.log.Error("cannot read reminders", "err", err)
	}
	views := make([]screens.ReminderView, 0, len(list))
	for _, r := range list {
		views = append(views, screens.ReminderView{
			ID: r.ID, DayOffset: r.DayOffset, StartHour: r.WindowStartMin / 60, Bins: waste.Types(r.TypesMask),
		})
	}
	return screens.Reminders(chat.Lang, views, len(list) < store.MaxRemindersPerChat, b.pausedUntilText(chat))
}

// onReminderCallback handles the "rem:" buttons.
func (b *Bot) onReminderCallback(ctx context.Context, s src, data string) (toast string) {
	chat, ok, err := b.store.GetChat(ctx, s.chatID)
	if err != nil || !ok || !chat.SetupDone {
		return ""
	}
	area, aok := b.cov.ByID(chat.AreaID)
	if !aok {
		return ""
	}
	all := areaMask(area)
	edit := func(sc screens.Screen) { b.edit(ctx, s.chatID, s.msgID, sc) }
	lang := chat.Lang

	// The state of a running add/edit flow, if any.
	var st remState
	haveState := false
	if ss, found, err := b.store.SessionByMessage(ctx, s.chatID, int64(s.msgID), b.now()); err == nil && found && ss.Flow == flowRem {
		if loadState(ss, &st) == nil {
			haveState = true
		}
	}
	save := func(step string) {
		if err := b.putSession(ctx, s, s.msgID, flowRem, step, &st); err != nil {
			b.log.Error("cannot save reminder session", "err", err)
		}
	}
	backToList := func() {
		_ = b.store.DeleteSession(ctx, s.chatID, int64(s.msgID))
		edit(b.remindersScreen(ctx, chat))
	}

	switch {
	case data == screens.CbRemNew:
		st = remState{Mask: all}
		save(stepRemDay)
		edit(screens.ReminderDay(lang))
	case strings.HasPrefix(data, screens.CbRemEditPfx):
		id, _ := strconv.ParseInt(strings.TrimPrefix(data, screens.CbRemEditPfx), 10, 64)
		list, _ := b.store.ListReminders(ctx, chat.ID)
		for _, r := range list {
			if r.ID == id {
				st = remState{Offset: r.DayOffset, Hour: r.WindowStartMin / 60, Mask: r.TypesMask, EditID: id}
				if st.Mask == 0 {
					st.Mask = all
				}
				save(stepRemDay)
				edit(screens.ReminderDay(lang))
				return ""
			}
		}
	case strings.HasPrefix(data, screens.CbRemDelPfx):
		id, _ := strconv.ParseInt(strings.TrimPrefix(data, screens.CbRemDelPfx), 10, 64)
		if _, err := b.store.DeleteReminder(ctx, chat.ID, id); err != nil {
			b.log.Error("cannot delete reminder", "err", err)
			return ""
		}
		backToList()
		return i18n.T(lang, "toast_reminder_deleted")
	case !haveState:
		// The flow expired (or the message belongs to an older one): show the list again.
		backToList()
		return i18n.T(lang, "toast_expired")
	case strings.HasPrefix(data, screens.CbRemOffPfx):
		st.Offset = 0
		if strings.TrimPrefix(data, screens.CbRemOffPfx) == "m1" {
			st.Offset = -1
		}
		save(stepRemWin)
		edit(screens.ReminderWindow(lang, st.Offset))
	case strings.HasPrefix(data, screens.CbRemWinPfx):
		h, err := strconv.Atoi(strings.TrimPrefix(data, screens.CbRemWinPfx))
		if err != nil || h < 0 || h > 22 || (st.Offset == 0 && h > 8) {
			return ""
		}
		st.Hour = h
		save(stepRemBins)
		edit(screens.ReminderBins(lang, st.Offset, st.Hour, binChoices(area, st.Mask, 0)))
	case strings.HasPrefix(data, screens.CbRemBinPfx):
		ty, tok := waste.FromKey(strings.TrimPrefix(data, screens.CbRemBinPfx))
		if !tok || all&ty.Bit() == 0 {
			return ""
		}
		if next := st.Mask ^ ty.Bit(); next&all == 0 {
			return i18n.T(lang, "toast_one_bin")
		} else {
			st.Mask = next
		}
		save(stepRemBins)
		edit(screens.ReminderBins(lang, st.Offset, st.Hour, binChoices(area, st.Mask, 0)))
	case data == screens.CbRemAll:
		st.Mask = all
		save(stepRemBins)
		edit(screens.ReminderBins(lang, st.Offset, st.Hour, binChoices(area, st.Mask, 0)))
	case data == screens.CbRemSave:
		mask := st.Mask & all
		if mask == all {
			mask = 0 // 0 means "all bins the chat has switched on", also for bins added later
		}
		r := store.Reminder{ChatID: chat.ID, DayOffset: st.Offset, WindowStartMin: st.Hour * 60, TypesMask: mask}
		var err error
		if st.EditID != 0 {
			err = b.store.ReplaceReminder(ctx, chat.ID, st.EditID, r)
		} else {
			_, err = b.store.AddReminder(ctx, r)
		}
		if err == store.ErrTooManyReminders {
			return i18n.T(lang, "toast_too_many")
		}
		if err != nil {
			b.log.Error("cannot save reminder", "err", err)
			return ""
		}
		backToList()
		return screens.SavedToast(lang, st.Offset, st.Hour)
	}
	return ""
}

// ---- pause ---------------------------------------------------------------

// pausedUntilText is "" (not paused), "forever", or the date the pause ends ("28.12.").
func (b *Bot) pausedUntilText(chat store.Chat) string {
	if chat.PausedUntil <= b.now().Unix() {
		return ""
	}
	if chat.PausedUntil >= pausedForever {
		return "forever"
	}
	return time.Unix(chat.PausedUntil, 0).In(b.location(chat.TZ)).Format("02.01.")
}

// onPauseCallback handles the "pause:" buttons.
func (b *Bot) onPauseCallback(ctx context.Context, s src, data string) (toast string) {
	chat, ok, err := b.store.GetChat(ctx, s.chatID)
	if err != nil || !ok || !chat.SetupDone {
		return ""
	}
	arg := strings.TrimPrefix(data, screens.CbPausePfx)
	var until int64
	switch arg {
	case "resume":
		until = 0
	case "inf":
		until = pausedForever
	case "3d", "1w", "2w":
		days := map[string]int{"3d": 3, "1w": 7, "2w": 14}[arg]
		// Until midnight at the start of that day, so the menu can say "bis 28.12." cleanly.
		loc := b.location(chat.TZ)
		n := b.now().In(loc)
		until = time.Date(n.Year(), n.Month(), n.Day()+days, 0, 0, 0, 0, loc).Unix()
	default:
		return ""
	}
	if err := b.store.SetPause(ctx, chat.ID, until); err != nil {
		b.log.Error("cannot change pause", "err", err)
		return ""
	}
	chat.PausedUntil = until
	b.edit(ctx, s.chatID, s.msgID, b.homeScreen(ctx, chat))
	if until == 0 {
		return i18n.T(chat.Lang, "toast_resumed")
	}
	return i18n.T(chat.Lang, "toast_paused")
}

// ---- settings ---------------------------------------------------------------

func (b *Bot) settingsScreen(chat store.Chat) screens.Screen {
	return screens.Settings(chat.Lang, screens.SettingsView{
		NagIntervalMin: chat.NagIntervalMin, NagUntilMin: chat.NagUntilMin, SkipAfterDone: chat.SkipAfterDone,
		Private: chat.Type == "private",
	})
}

// onSettingsCallback handles the "s:" buttons.
func (b *Bot) onSettingsCallback(ctx context.Context, s src, data string) (toast string) {
	chat, ok, err := b.store.GetChat(ctx, s.chatID)
	if err != nil || !ok || !chat.SetupDone {
		return ""
	}
	switch {
	case data == screens.CbSetLang:
		other := "de"
		if chat.Lang == "de" {
			other = "en"
		}
		if _, err := b.store.SetLang(ctx, chat.ID, other); err != nil {
			b.log.Error("cannot change language", "err", err)
			return ""
		}
		chat.Lang = other
		toast = i18n.T(other, "toast_lang_changed")
	case strings.HasPrefix(data, screens.CbSetNagPfx):
		n, err := strconv.Atoi(strings.TrimPrefix(data, screens.CbSetNagPfx))
		if err != nil || (n != 0 && n != 30 && n != 60 && n != 120) {
			return ""
		}
		chat.NagIntervalMin = n
	case strings.HasPrefix(data, screens.CbSetUntil):
		n, err := strconv.Atoi(strings.TrimPrefix(data, screens.CbSetUntil))
		if err != nil || (n != 21*60 && n != 22*60 && n != 23*60) {
			return ""
		}
		chat.NagUntilMin = n
	case data == screens.CbSetSkip:
		chat.SkipAfterDone = !chat.SkipAfterDone
	default:
		return ""
	}
	if data != screens.CbSetLang {
		if err := b.store.SetNagSettings(ctx, chat.ID, chat.NagIntervalMin, chat.NagUntilMin, chat.SkipAfterDone); err != nil {
			b.log.Error("cannot save settings", "err", err)
			return ""
		}
		toast = i18n.T(chat.Lang, "toast_saved")
	}
	b.edit(ctx, s.chatID, s.msgID, b.settingsScreen(chat))
	return toast
}
