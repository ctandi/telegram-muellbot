package bot

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/bot/screens"
	"github.com/ctandi/telegram-muellbot/internal/store"
)

// limitKey makes the counter key of one chat and one kind of action.
func limitKey(kind string, chatID int64) string { return kind + ":" + strconv.FormatInt(chatID, 10) }

// allowLookup counts one request to a city website for this chat. False = limit reached.
func (b *Bot) allowLookup(chatID int64) bool {
	return b.limiter.take(limitKey("lookup", chatID), b.limits.LookupsPerHour, time.Hour, b.now())
}

// allowAddress counts one typed address (street search). False = limit reached.
func (b *Bot) allowAddress(chatID int64) bool {
	return b.limiter.take(limitKey("addr", chatID), b.limits.AddressesPerHour, time.Hour, b.now())
}

// setupsLeft says whether the chat may finish another setup today.
func (b *Bot) setupAllowed(chatID int64) bool {
	return b.limiter.used(limitKey("setup", chatID), 24*time.Hour, b.now()) < b.limits.SetupsPerDay
}

func (b *Bot) noteSetupDone(chatID int64) {
	b.limiter.record(limitKey("setup", chatID), 24*time.Hour, b.now())
}

// onPrivacyCallback handles "m:privacy", "m:delete" and "m:delete:yes". They work for chats that are
// not set up as well: anybody may read what is stored and erase it.
func (b *Bot) onPrivacyCallback(ctx context.Context, s src, chat store.Chat, data string) {
	edit := func(sc screens.Screen) { b.edit(ctx, s.chatID, s.msgID, sc) }
	switch data {
	case screens.CbPrivacy:
		edit(screens.Privacy(chat.Lang, chat.SetupDone))
	case screens.CbDelete:
		edit(screens.DeleteConfirm(chat.Lang, !s.private))
	case screens.CbDeleteYes:
		b.deleteEverything(ctx, s.chatID, chat.Lang, func(sc screens.Screen) { edit(sc) })
	}
}

// deleteEverything erases the chat (PLAN.md §8.2) and says so with show.
func (b *Bot) deleteEverything(ctx context.Context, chatID int64, lang string, show func(screens.Screen)) {
	if err := b.store.DeleteChat(ctx, chatID, b.now()); err != nil {
		b.log.Error("cannot delete a chat", "err", "database")
		show(screens.SetupError(lang))
		return
	}
	show(screens.Deleted(lang))
}

// rotationFull is shown when the rotation has reached its limit; it reports whether err was that.
func (b *Bot) rotationFull(ctx context.Context, chatID int64, lang string, err error) bool {
	if !errors.Is(err, store.ErrRotationFull) {
		return false
	}
	b.sendScreen(ctx, chatID, screens.RotationFull(lang, store.MaxRotationMembers))
	return true
}
