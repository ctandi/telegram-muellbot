package bot

import (
	"context"
	"errors"
	"strings"

	tg "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/ctandi/telegram-muellbot/internal/bot/screens"
	"github.com/ctandi/telegram-muellbot/internal/store"
)

// copyPayloadPrefix starts the /start parameter that carries a copy token into a group.
const copyPayloadPrefix = "copy_"

// onMyChatMember runs when the bot's own status in a chat changes: it was added to a group,
// removed from it, or a user blocked or unblocked it. Without this, a group that removed the bot
// would stay "active" and every reminder to it would fail.
func (b *Bot) onMyChatMember(ctx context.Context, _ *tg.Bot, u *models.Update) {
	mc := u.MyChatMember
	if mc == nil || !supportedChat(mc.Chat.Type) {
		return
	}
	switch mc.NewChatMember.Type {
	case models.ChatMemberTypeLeft, models.ChatMemberTypeBanned:
		if err := b.store.DeactivateChat(ctx, mc.Chat.ID); err != nil {
			b.log.Error("cannot deactivate chat", "err", err)
		}
		return
	}
	// Greet only when the bot was just added. Being promoted to admin is also an update.
	wasOut := mc.OldChatMember.Type == models.ChatMemberTypeLeft || mc.OldChatMember.Type == models.ChatMemberTypeBanned
	if mc.Chat.Type == models.ChatTypePrivate || !wasOut {
		return
	}
	lang, ok := b.knownChat(ctx, mc.Chat, &mc.From)
	if !ok {
		return
	}
	// A group that had the bot before still has its settings: show the menu instead of the welcome.
	if chat, found, err := b.store.GetChat(ctx, mc.Chat.ID); err == nil && found && chat.SetupDone {
		b.sendScreen(ctx, mc.Chat.ID, b.homeScreen(ctx, chat))
		return
	}
	b.sendScreen(ctx, mc.Chat.ID, screens.Welcome(lang, false))
}

// onGroupCopyCallback is the button "Auch in einer Gruppe nutzen" in a private chat. It creates a
// one-time token and shows a button that opens Telegram's group picker with that token.
func (b *Bot) onGroupCopyCallback(ctx context.Context, s src, chat store.Chat) (toast string) {
	if !s.private {
		return b.t("toast_private_only", s.lang)
	}
	if !chat.SetupDone {
		return b.t("copy_not_set_up", s.lang)
	}
	name := b.botName()
	if name == "" {
		return b.t("copy_failed", s.lang) // Telegram was not reachable yet
	}
	token, err := b.store.CreateCopyToken(ctx, chat.ID, b.now())
	if err != nil {
		b.log.Error("cannot create a copy token", "err", err)
		return b.t("copy_failed", s.lang)
	}
	b.edit(ctx, s.chatID, s.msgID, screens.CopyToGroup(s.lang, "https://t.me/"+name+"?startgroup="+copyPayloadPrefix+token))
	return ""
}

// copyFromPayload handles "/start copy_<token>" inside a group. Only the person whose private chat
// created the token can use it, and only when they are an admin of the group.
func (b *Bot) copyFromPayload(ctx context.Context, m *models.Message, lang, token string) {
	reply := func(s screens.Screen) { b.sendScreen(ctx, m.Chat.ID, s) }
	// Check the admin right first, so a refused attempt does not use up the token.
	if !b.isAdminMsg(ctx, m) {
		reply(screens.AdminOnly(lang))
		return
	}
	from, ok, err := b.store.ConsumeCopyToken(ctx, token, m.From.ID, b.now())
	if err != nil {
		b.log.Error("cannot check a copy token", "err", err)
		reply(screens.CopyFailed(lang))
		return
	}
	if !ok {
		reply(screens.CopyInvalid(lang))
		return
	}
	if err := b.store.CopySettings(ctx, from, m.Chat.ID); err != nil {
		if errors.Is(err, store.ErrNotSetUp) {
			reply(screens.CopyNotSetUp(lang))
			return
		}
		b.log.Error("cannot copy settings", "err", err)
		reply(screens.CopyFailed(lang))
		return
	}
	chat, _, _ := b.store.GetChat(ctx, m.Chat.ID)
	reply(screens.CopyDone(chat.Lang, chat.AddressLabel))
}

// startPayload returns the parameter of "/start <parameter>" or "/start@Bot <parameter>".
func startPayload(text string) string {
	f := strings.Fields(text)
	if len(f) < 2 {
		return ""
	}
	return f[1]
}

// botName is the bot's @username without the @ (known after the first successful getMe).
func (b *Bot) botName() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.username
}
