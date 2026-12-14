// Package bot connects the program to Telegram: it receives messages and
// button presses, and answers them with the screens from the screens package.
//
// In milestone M0 the bot only knows /start, /help and the language button.
// The real setup wizard, menus and reminders come with later milestones.
package bot

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	tg "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/ctandi/telegram-muellbot/internal/bot/screens"
	"github.com/ctandi/telegram-muellbot/internal/health"
	"github.com/ctandi/telegram-muellbot/internal/i18n"
	"github.com/ctandi/telegram-muellbot/internal/store"
)

const (
	// How often the bot asks Telegram "getMe", to prove the connection works
	// even when nobody is writing to it (see the health package).
	connectionCheckEvery = 60 * time.Second
	// Polling errors repeat quickly while the network is down. Log them at most this often,
	// so they don't push every other problem out of the status page's list.
	pollErrorLogEvery = 30 * time.Second
)

// Bot is the Telegram side of the program.
type Bot struct {
	api       *tg.Bot
	store     *store.Store
	health    *health.Health
	log       *slog.Logger
	defaultTZ string

	mu            sync.Mutex
	lastPollLog   time.Time
	commandsReady bool // the command menu was registered successfully
	lastCheckOK   bool
	checkedOnce   bool
}

// Options are the optional settings of New.
type Options struct {
	// ServerURL replaces https://api.telegram.org. Only tests set it (to a fake server).
	ServerURL string
	// Synchronous makes handlers finish before ProcessUpdate returns. Only tests set it:
	// normally handlers run in parallel, so one slow chat can't hold up the others.
	Synchronous bool
}

// New creates the bot. It does not contact Telegram yet: if Telegram is
// unreachable at startup, the bot should keep retrying rather than crash.
func New(token string, st *store.Store, hl *health.Health, log *slog.Logger, defaultTZ string, opts Options) (*Bot, error) {
	b := &Bot{store: st, health: hl, log: log, defaultTZ: defaultTZ}

	tgOpts := []tg.Option{
		// Without this, New() would call getMe itself and fail when Telegram is down.
		// Run() calls getMe in a retry loop instead.
		tg.WithSkipGetMe(),
		tg.WithErrorsHandler(b.onPollError),
		// The library's default handler PRINTS every update it doesn't know, including
		// message text and user names. That would break our privacy rules, so ignore them.
		tg.WithDefaultHandler(func(context.Context, *tg.Bot, *models.Update) {}),
		tg.WithAllowedUpdates(tg.AllowedUpdates{"message", "callback_query"}),
	}
	if opts.ServerURL != "" {
		tgOpts = append(tgOpts, tg.WithServerURL(opts.ServerURL))
	}
	if opts.Synchronous {
		tgOpts = append(tgOpts, tg.WithNotAsyncHandlers())
	}
	api, err := tg.New(token, tgOpts...)
	if err != nil {
		return nil, err
	}
	b.api = api

	// MatchTypeCommandStartOnly accepts "/start" and "/start@TonnenTickerBot" (as sent in groups),
	// but not "/startfoo". The @name part works once getMe has succeeded.
	api.RegisterHandler(tg.HandlerTypeMessageText, "start", tg.MatchTypeCommandStartOnly, b.onStart)
	api.RegisterHandler(tg.HandlerTypeMessageText, "help", tg.MatchTypeCommandStartOnly, b.onHelp)
	api.RegisterHandler(tg.HandlerTypeCallbackQueryData, screens.CallbackLangPrefix, tg.MatchTypePrefix, b.onLangButton)
	return b, nil
}

// Run receives messages until ctx is cancelled.
func (b *Bot) Run(ctx context.Context) {
	go b.connectionLoop(ctx)
	b.api.Start(ctx) // blocks until ctx is done
}

// connectionLoop asks Telegram "getMe" now and then every minute. Besides
// feeding the health check, it registers the command menu as soon as that works.
func (b *Bot) connectionLoop(ctx context.Context) {
	b.checkConnection(ctx)
	t := time.NewTicker(connectionCheckEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			b.checkConnection(ctx)
		}
	}
}

func (b *Bot) checkConnection(ctx context.Context) {
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err := b.api.GetMe(callCtx)
	b.health.TelegramCheck(err)

	// Log only when the state changes (first result, or ok <-> failing), not every minute.
	b.mu.Lock()
	changed := !b.checkedOnce || b.lastCheckOK != (err == nil)
	b.checkedOnce = true
	b.lastCheckOK = err == nil
	needCommands := err == nil && !b.commandsReady
	b.mu.Unlock()

	switch {
	case err != nil && ctx.Err() == nil && changed:
		b.log.Warn("cannot reach Telegram", "err", err)
	case err == nil && changed:
		b.log.Info("connected to Telegram")
	}
	if needCommands {
		b.registerCommands(ctx)
	}
}

// registerCommands sets the "/" menu in Telegram's apps, per language, so the
// owner doesn't have to type the list into BotFather by hand.
// Users whose Telegram is neither German nor English get the English menu.
func (b *Bot) registerCommands(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for _, c := range []struct{ telegramLang, textLang string }{
		{"de", "de"}, {"en", "en"}, {"", "en"}, // "" = everybody else
	} {
		_, err := b.api.SetMyCommands(ctx, &tg.SetMyCommandsParams{
			Commands: []models.BotCommand{
				{Command: "start", Description: i18n.T(c.textLang, "cmd_start")},
				{Command: "help", Description: i18n.T(c.textLang, "cmd_help")},
			},
			LanguageCode: c.telegramLang,
		})
		if err != nil {
			b.log.Warn("cannot set the command menu, will retry", "language", c.telegramLang, "err", err)
			return // commandsReady stays false: the next connection check tries again
		}
	}
	b.mu.Lock()
	b.commandsReady = true
	b.mu.Unlock()
	b.log.Info("command menu registered")
}

// onPollError receives the errors the library hits while polling.
func (b *Bot) onPollError(err error) {
	b.health.TelegramPollError()
	b.mu.Lock()
	quiet := time.Since(b.lastPollLog) < pollErrorLogEvery
	if !quiet {
		b.lastPollLog = time.Now()
	}
	b.mu.Unlock()
	if !quiet {
		b.log.Warn("telegram polling error", "err", err)
	}
}

// ---- handlers ------------------------------------------------------------

// detectLang picks the bot language from Telegram's language_code ("de", "de-AT", "en-GB", ...).
func detectLang(code string) string {
	if strings.HasPrefix(strings.ToLower(code), "de") {
		return "de"
	}
	return "en"
}

func supportedChat(t models.ChatType) bool {
	return t == models.ChatTypePrivate || t == models.ChatTypeGroup || t == models.ChatTypeSupergroup
}

func (b *Bot) onStart(ctx context.Context, _ *tg.Bot, u *models.Update) {
	m := u.Message
	if m == nil || m.From == nil || !supportedChat(m.Chat.Type) {
		return
	}
	lang, err := b.store.UpsertChat(ctx, m.Chat.ID, string(m.Chat.Type), detectLang(m.From.LanguageCode), b.defaultTZ)
	if err != nil {
		b.log.Error("cannot save chat", "err", err)
		return
	}
	b.send(ctx, m.Chat.ID, screens.Welcome(lang, m.Chat.Type == models.ChatTypePrivate))
}

func (b *Bot) onHelp(ctx context.Context, _ *tg.Bot, u *models.Update) {
	m := u.Message
	if m == nil || m.From == nil || !supportedChat(m.Chat.Type) {
		return
	}
	// /help works without /start: remember the chat the same way, so its language sticks.
	lang, err := b.store.UpsertChat(ctx, m.Chat.ID, string(m.Chat.Type), detectLang(m.From.LanguageCode), b.defaultTZ)
	if err != nil {
		b.log.Error("cannot save chat", "err", err)
		return
	}
	b.send(ctx, m.Chat.ID, screens.Help(lang))
}

// onLangButton handles the "switch language" button.
func (b *Bot) onLangButton(ctx context.Context, _ *tg.Bot, u *models.Update) {
	cq := u.CallbackQuery
	if cq == nil {
		return
	}
	toast := "" // shown briefly at the top of the user's screen
	// Telegram shows a spinner on the button until the press is answered, so always answer.
	defer func() {
		_, err := b.api.AnswerCallbackQuery(ctx, &tg.AnswerCallbackQueryParams{CallbackQueryID: cq.ID, Text: toast})
		if err != nil {
			b.log.Debug("cannot answer button press", "err", err)
		}
	}()

	lang := strings.TrimPrefix(cq.Data, screens.CallbackLangPrefix)
	msg := cq.Message.Message // nil if the message is too old for Telegram to show it to us
	if !i18n.Valid(lang) || msg == nil || msg.Chat.Type != models.ChatTypePrivate {
		return
	}
	ok, err := b.store.SetLang(ctx, msg.Chat.ID, lang)
	if err != nil {
		b.log.Error("cannot change language", "err", err)
		return
	}
	if !ok {
		return // unknown chat, e.g. the data was deleted: nothing to change
	}
	scr := screens.Welcome(lang, true)
	_, err = b.api.EditMessageText(ctx, &tg.EditMessageTextParams{
		ChatID:      msg.Chat.ID,
		MessageID:   msg.ID,
		Text:        scr.Text,
		ReplyMarkup: scr.Keyboard,
	})
	if err != nil && !strings.Contains(err.Error(), "message is not modified") {
		b.log.Warn("cannot update message", "err", err)
		return
	}
	toast = i18n.T(lang, "toast_lang_changed")
}

// send posts a screen into a chat.
func (b *Bot) send(ctx context.Context, chatID int64, s screens.Screen) {
	p := &tg.SendMessageParams{ChatID: chatID, Text: s.Text}
	if s.Keyboard != nil {
		p.ReplyMarkup = s.Keyboard
	}
	if _, err := b.api.SendMessage(ctx, p); err != nil {
		// A user who blocked the bot causes "forbidden" errors. Marking such chats
		// inactive belongs to the sender queue of milestone M2.
		if errors.Is(err, tg.ErrorForbidden) {
			b.log.Debug("chat cannot be reached", "chat", chatID)
			return
		}
		b.log.Warn("cannot send message", "err", err)
	}
}
