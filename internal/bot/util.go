package bot

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	tg "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/ctandi/telegram-muellbot/internal/bot/screens"
	"github.com/ctandi/telegram-muellbot/internal/sender"
	"github.com/ctandi/telegram-muellbot/internal/store"
)

// sessionTTL is how long a wizard waits for the next tap or answer (PLAN.md §4.1).
const sessionTTL = 30 * time.Minute

// Flow names stored in wizard_sessions.flow.
const (
	flowSetup = "setup"
	flowCity  = "city"
)

// where a button press or typed answer came from
type src struct {
	chatID  int64
	userID  int64
	name    string // first name of the person who pressed (shown in groups, never logged)
	display string // first + last name, at most 40 characters (the rotation list; never logged)
	msgID   int    // the message whose buttons were pressed (0 for typed text)
	lang    string
	private bool
}

func (b *Bot) now() time.Time {
	if b.clock != nil {
		return b.clock()
	}
	return time.Now()
}

// today returns the current local date "YYYY-MM-DD" in the chat's time zone.
func (b *Bot) today(tz string) string { return b.now().In(b.location(tz)).Format("2006-01-02") }

func (b *Bot) location(tz string) *time.Location {
	if loc, err := time.LoadLocation(tz); err == nil {
		return loc
	}
	if loc, err := time.LoadLocation(b.defaultTZ); err == nil {
		return loc
	}
	return time.UTC
}

// plusDays adds days to a "YYYY-MM-DD" date.
func plusDays(day string, n int) string {
	d, err := time.Parse("2006-01-02", day)
	if err != nil {
		return day
	}
	return d.AddDate(0, 0, n).Format("2006-01-02")
}

// edit replaces the text and buttons of a message. "message is not modified" (the
// same content again, e.g. a double tap) is not an error.
func (b *Bot) edit(ctx context.Context, chatID int64, msgID int, s screens.Screen) {
	_, err := b.api.EditMessageText(ctx, &tg.EditMessageTextParams{
		ChatID: chatID, MessageID: msgID, Text: s.Text, ReplyMarkup: keyboardOrEmpty(s),
	})
	if err != nil && !strings.Contains(err.Error(), "message is not modified") {
		b.log.Warn("cannot edit message", "err", err)
	}
}

// keyboardOrEmpty makes sure old buttons disappear when a screen has none:
// editMessageText keeps the old keyboard if no reply_markup is sent.
func keyboardOrEmpty(s screens.Screen) *models.InlineKeyboardMarkup {
	if s.Keyboard != nil {
		return s.Keyboard
	}
	return &models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{}}
}

// sendScreen posts a screen as a new message and returns its ID (0 on failure).
func (b *Bot) sendScreen(ctx context.Context, chatID int64, s screens.Screen) int {
	p := &tg.SendMessageParams{ChatID: chatID, Text: s.Text}
	if s.HTML {
		p.ParseMode = models.ParseModeHTML
	}
	if s.Keyboard != nil {
		p.ReplyMarkup = s.Keyboard
	}
	return b.sendParams(ctx, chatID, p)
}

func (b *Bot) sendParams(ctx context.Context, chatID int64, p *tg.SendMessageParams) int {
	var id int
	var err error
	if b.snd != nil {
		// The queue marks chats that blocked the bot as inactive by itself (OnForbidden).
		res := b.snd.Send(ctx, sender.Message{Params: p, Prio: sender.Interactive})
		id, err = res.MessageID, res.Err
	} else {
		var m *models.Message
		if m, err = b.api.SendMessage(ctx, p); err == nil {
			id = m.ID
		}
	}
	if err != nil {
		if errors.Is(err, tg.ErrorForbidden) {
			b.log.Debug("chat cannot be reached", "chat", chatID)
			return 0
		}
		b.log.Warn("cannot send message", "err", err)
		return 0
	}
	return id
}

// sendPrompt posts the short "reply here" message with a ForceReply field (PLAN.md §4.1:
// Telegram can't add a ForceReply by editing a message, so a text step gets a new message).
//
// In a group the ForceReply is selective: it only opens the reply field for the person who is
// being set up, who is named by a mention in the text (a ForceReply for everybody would put a
// reply field on every member's screen).
func (b *Bot) sendPrompt(ctx context.Context, s src, kind string) int {
	reply := &models.ForceReply{ForceReply: true, InputFieldPlaceholder: screens.ReplyPlaceholder(s.lang, kind)}
	p := &tg.SendMessageParams{ChatID: s.chatID, Text: screens.ReplyPrompt(s.lang, kind), ReplyMarkup: reply}
	if !s.private {
		p.Text = screens.PromptFor(p.Text, s.userID, s.name)
		p.ParseMode = models.ParseModeHTML
		reply.Selective = true
	}
	return b.sendParams(ctx, s.chatID, p)
}

// displayName is how a person appears in the rotation list: first and last name, cut to 40
// characters. It is stored in rotation_members and never logged.
func displayName(u *models.User) string {
	n := strings.TrimSpace(u.FirstName + " " + u.LastName)
	if r := []rune(n); len(r) > 40 {
		n = string(r[:40])
	}
	return n
}

// deleteMsg tidies the chat. Failures (message too old, no right to delete) don't matter.
func (b *Bot) deleteMsg(ctx context.Context, chatID int64, msgID int) {
	if msgID == 0 {
		return
	}
	if _, err := b.api.DeleteMessage(ctx, &tg.DeleteMessageParams{ChatID: chatID, MessageID: msgID}); err != nil {
		b.log.Debug("cannot delete message", "err", err)
	}
}

// answer ends the spinner on a pressed button, optionally with a short toast.
func (b *Bot) answer(ctx context.Context, cqID, toast string) {
	if _, err := b.api.AnswerCallbackQuery(ctx, &tg.AnswerCallbackQueryParams{CallbackQueryID: cqID, Text: toast}); err != nil {
		b.log.Debug("cannot answer button press", "err", err)
	}
}

// ---- sessions ------------------------------------------------------------

func (b *Bot) putSession(ctx context.Context, s src, msgID int, flow, step string, state any) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return b.store.PutSession(ctx, store.Session{
		ChatID: s.chatID, MessageID: int64(msgID), UserID: s.userID, Flow: flow, Step: step,
		StateJSON: string(data), ExpiresAt: b.now().Add(sessionTTL).Unix(),
	})
}

func loadState(ss store.Session, into any) error { return json.Unmarshal([]byte(ss.StateJSON), into) }
