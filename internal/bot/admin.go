package bot

import (
	"context"
	"strings"
	"time"

	tg "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

// In groups only admins may change settings (PLAN.md §4.7). Telegram has no "is admin" flag on a
// message, so the bot asks getChatMember, and remembers the answer for a while: a busy group
// would otherwise cost one Telegram call per button press. Only "yes" is remembered: somebody who was
// just made an admin must not be refused for ten more minutes because of an earlier "no".
const (
	adminCacheTTL = 10 * time.Minute
	// adminCacheMax keeps the memory bounded: when it is reached the cache is simply emptied.
	adminCacheMax = 10000
)

type adminKey struct{ chat, user int64 }

type adminEntry struct{ until time.Time }

// isAdmin reports whether the user is an admin or the owner of the chat. A failed lookup counts
// as "not an admin", and neither it nor a "no" is remembered, so the next press asks again.
func (b *Bot) isAdmin(ctx context.Context, chatID, userID int64) bool {
	key := adminKey{chatID, userID}
	now := b.now()
	b.mu.Lock()
	e, ok := b.admins[key]
	b.mu.Unlock()
	if ok && now.Before(e.until) {
		return true
	}
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cm, err := b.api.GetChatMember(callCtx, &tg.GetChatMemberParams{ChatID: chatID, UserID: userID})
	if err != nil || cm == nil {
		b.log.Warn("cannot check admin rights", "err", err)
		return false
	}
	admin := cm.Type == models.ChatMemberTypeOwner || cm.Type == models.ChatMemberTypeAdministrator
	if !admin {
		return false
	}
	b.mu.Lock()
	if len(b.admins) >= adminCacheMax {
		b.admins = map[adminKey]adminEntry{}
	}
	b.admins[key] = adminEntry{until: now.Add(adminCacheTTL)}
	b.mu.Unlock()
	return admin
}

// isAdminMsg is isAdmin for the sender of a message. Private chats have no admins: the person is
// always in charge. An admin who writes anonymously ("as the group") has the group itself as sender.
func (b *Bot) isAdminMsg(ctx context.Context, m *models.Message) bool {
	if m.Chat.Type == models.ChatTypePrivate {
		return true
	}
	if m.SenderChat != nil && m.SenderChat.ID == m.Chat.ID {
		return true
	}
	return m.From != nil && b.isAdmin(ctx, m.Chat.ID, m.From.ID)
}

// adminButtons are the button prefixes that change something for the whole group. Everything else
// (dates, help, the rotation panel, join/leave, "Rausgestellt", "nochmal") is open to every member.
var adminButtons = []string{
	"wiz:", "rem:", "pause:", "s:",
	"m:bins", "m:bin:", "m:addr", "m:rem", "m:pause", "m:settings", "m:lang", "m:delete",
	"rot:skip", "rot:ord", "rot:sel:", "rot:up:", "rot:dn:",
}

// needsAdmin says whether a button changes group settings.
func needsAdmin(data string) bool {
	for _, p := range adminButtons {
		if strings.HasPrefix(data, p) {
			return true
		}
	}
	return false
}

// adminCommands are the commands that change group settings.
var adminCommands = map[string]bool{"reminders": true, "bins": true, "pause": true, "resume": true, "settings": true, "delete": true}
