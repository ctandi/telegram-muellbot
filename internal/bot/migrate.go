package bot

import (
	"context"
	"errors"

	tg "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/ctandi/telegram-muellbot/internal/store"
)

// onMigrate moves a group's settings to its new chat ID. Telegram sends this message into the OLD
// group when an admin turns it into a supergroup (for example by making the history public or
// raising the member limit). Without it the group would silently stop getting reminders.
func (b *Bot) onMigrate(ctx context.Context, _ *tg.Bot, u *models.Update) {
	m := u.Message
	if m == nil || m.MigrateToChatID == 0 {
		return
	}
	switch err := b.store.MigrateChat(ctx, m.Chat.ID, m.MigrateToChatID); {
	case errors.Is(err, store.ErrChatConfigured):
		b.log.Warn("group moved to a chat that is already set up, settings not moved")
	case err != nil:
		b.log.Error("cannot move a group to its new chat ID", "err", "database")
	default:
		b.log.Info("group moved to a new chat ID (it became a supergroup)")
	}
}
