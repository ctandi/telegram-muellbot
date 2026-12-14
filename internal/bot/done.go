package bot

import (
	"context"
	"strings"
	"time"

	tg "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/ctandi/telegram-muellbot/internal/bot/screens"
	"github.com/ctandi/telegram-muellbot/internal/i18n"
	"github.com/ctandi/telegram-muellbot/internal/store"
)

// snoozeFor is how long "In 1 Std. nochmal" waits.
const snoozeFor = time.Hour

// lateLimitHour: nothing is sent after this hour on the pickup day (same rule as the scheduler).
const lateLimitHour = 9

// StripKeyboard removes the buttons of a message. The scheduler uses it so that only the newest
// reminder of a pickup day has live buttons (PLAN.md §4.6). Errors don't matter: the message may
// be gone or too old, and a dead button only answers "älter" when pressed.
func (b *Bot) StripKeyboard(ctx context.Context, chatID int64, msgID int) {
	if msgID == 0 {
		return
	}
	_, err := b.api.EditMessageReplyMarkup(ctx, &tg.EditMessageReplyMarkupParams{
		ChatID: chatID, MessageID: msgID,
		ReplyMarkup: &models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{}},
	})
	if err != nil {
		b.log.Debug("cannot remove buttons", "err", err)
	}
}

// onDoneCallback handles "Rausgestellt" (d:ok:<day>) and "In 1 Std. nochmal" (d:snz:<day>).
func (b *Bot) onDoneCallback(ctx context.Context, s src, chat store.Chat, data string) (toast string) {
	if !chat.SetupDone {
		return ""
	}
	var tok string
	snooze := false
	switch {
	case strings.HasPrefix(data, screens.CbDonePfx):
		tok = strings.TrimPrefix(data, screens.CbDonePfx)
	case strings.HasPrefix(data, screens.CbSnoozePfx):
		tok, snooze = strings.TrimPrefix(data, screens.CbSnoozePfx), true
	default:
		return ""
	}
	day, ok := screens.ParseDayToken(tok)
	if !ok {
		return ""
	}
	lang := chat.Lang
	loc := b.location(chat.TZ)
	now := b.now()
	today := now.In(loc).Format("2006-01-02")

	n, found, err := b.store.GetNotice(ctx, s.chatID, day)
	if err != nil {
		b.log.Error("cannot read the reminder record", "err", err)
		return ""
	}

	// A press on a message of an already finished pickup: show the result, drop the buttons.
	if found && n.Done() {
		b.edit(ctx, s.chatID, s.msgID, screens.Done(lang, n.DoneByName, time.Unix(n.DoneAt, 0).In(loc).Format("15:04")))
		return i18n.T(lang, "toast_already_done")
	}

	if snooze {
		// Only the newest message can be snoozed; an older one just loses its buttons.
		if !found || n.ActiveMsgID != s.msgID {
			b.StripKeyboard(ctx, s.chatID, s.msgID)
			return i18n.T(lang, "toast_old_reminder")
		}
		at := now.Add(snoozeFor)
		deadline := dayStart(day, loc).Add(lateLimitHour * time.Hour)
		if at.After(deadline) {
			return i18n.T(lang, "toast_no_snooze")
		}
		ok, err := b.store.Snooze(ctx, s.chatID, day, s.msgID, at)
		if err != nil {
			b.log.Error("cannot snooze", "err", err)
			return ""
		}
		if !ok {
			return i18n.T(lang, "toast_old_reminder")
		}
		b.count(ctx, today, "snoozes")
		return i18n.T(lang, "toast_snoozed", "time", at.In(loc).Format("15:04"))
	}

	// "Rausgestellt": in groups the message says who did it (the name is never logged).
	name := ""
	if !s.private {
		name = s.name
	}
	already, active, err := b.store.MarkDone(ctx, s.chatID, day, s.userID, name, now)
	if err != nil {
		b.log.Error("cannot save 'done'", "err", err)
		return ""
	}
	b.edit(ctx, s.chatID, s.msgID, screens.Done(lang, name, now.In(loc).Format("15:04")))
	if active != 0 && active != s.msgID {
		b.StripKeyboard(ctx, s.chatID, active) // an older or newer message must not keep live buttons
	}
	if !already {
		b.count(ctx, today, "done_pressed")
	}
	return ""
}

// dayStart is midnight of a "YYYY-MM-DD" day in the given zone.
func dayStart(day string, loc *time.Location) time.Time {
	d, _ := time.ParseInLocation("2006-01-02", day, loc)
	return d
}

// countToday is count for "today" in the bot's time zone, for places that have no chat at hand.
func (b *Bot) countToday(ctx context.Context, key string) {
	b.count(ctx, b.today(b.defaultTZ), key)
}

// count adds one to a daily counter; a failure is only logged (counters are not critical).
func (b *Bot) count(ctx context.Context, day, key string) {
	if err := b.store.AddStat(ctx, day, key, 1); err != nil {
		b.log.Warn("cannot count", "key", key, "err", "database")
	}
}
