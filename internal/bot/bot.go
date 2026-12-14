// Package bot connects the program to Telegram: it receives messages and
// button presses, and answers them with the screens from the screens package.
//
// Since milestone M1 the bot has the setup wizard (wizard.go), the menu and the date
// screens (menu.go) and the "request a city" flow (cityreq.go). Since M2 it also has the reminders, pause and settings screens (remind.go).
package bot

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	tg "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/ctandi/telegram-muellbot/internal/bot/screens"
	"github.com/ctandi/telegram-muellbot/internal/coverage"
	"github.com/ctandi/telegram-muellbot/internal/health"
	"github.com/ctandi/telegram-muellbot/internal/i18n"
	"github.com/ctandi/telegram-muellbot/internal/provider"
	"github.com/ctandi/telegram-muellbot/internal/sender"
	"github.com/ctandi/telegram-muellbot/internal/store"
	"github.com/ctandi/telegram-muellbot/internal/streets"
)

// Coverage is the registry of supported areas (internal/coverage).
type Coverage interface {
	ByZIP(zip string) []coverage.Area
	ByID(id string) (coverage.Area, bool)
}

// StreetMatcher checks typed text against the street index (internal/streets).
type StreetMatcher interface {
	Match(zip string, regionalKeys []string, input string) streets.Result
}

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
	snd       *sender.Sender // nil = send directly (tests); set once before Run
	store     *store.Store
	health    *health.Health
	log       *slog.Logger
	defaultTZ string

	cov           Coverage
	streets       StreetMatcher
	providers     map[string]provider.Provider
	clock         func() time.Time // nil = real time; tests set it
	onNewSchedule func(ctx context.Context, addressKey string)
	limits        Limits   // per-chat limits against misuse (PLAN.md §8.3)
	limiter       *counter // their counters

	mu            sync.Mutex
	lastPollLog   time.Time
	commandsReady bool // the command menu was registered successfully
	lastCheckOK   bool
	checkedOnce   bool
	username      string                  // the bot's own @name, from getMe
	admins        map[adminKey]adminEntry // who is an admin where (admin.go)
}

// Options are the optional settings of New.
type Options struct {
	// ServerURL replaces https://api.telegram.org. Only tests set it (to a fake server).
	ServerURL string
	// Synchronous makes handlers finish before ProcessUpdate returns. Only tests set it:
	// normally handlers run in parallel, so one slow chat can't hold up the others.
	Synchronous bool

	// What the setup wizard needs. All three are required for the wizard to work.
	Coverage  Coverage
	Streets   StreetMatcher
	Providers map[string]provider.Provider // by provider ID, e.g. "aha"
	// Clock replaces time.Now. Only tests set it.
	Clock func() time.Time
	// OnNewSchedule is called after the wizard stored a freshly fetched schedule, so the refresh
	// planner can plan its next fetch (the wizard itself only knows "28–42 days"). May be nil.
	OnNewSchedule func(ctx context.Context, addressKey string)
	// Limits are the per-chat limits against misuse; zero values mean the defaults of PLAN.md §8.3.
	Limits Limits
}

// New creates the bot. It does not contact Telegram yet: if Telegram is
// unreachable at startup, the bot should keep retrying rather than crash.
func New(token string, st *store.Store, hl *health.Health, log *slog.Logger, defaultTZ string, opts Options) (*Bot, error) {
	b := &Bot{store: st, health: hl, log: log, defaultTZ: defaultTZ,
		cov: opts.Coverage, streets: opts.Streets, providers: opts.Providers, clock: opts.Clock, onNewSchedule: opts.OnNewSchedule,
		admins: map[adminKey]adminEntry{}, limits: opts.Limits.withDefaults(), limiter: newCounter()}

	tgOpts := []tg.Option{
		// Without this, New() would call getMe itself and fail when Telegram is down.
		// Run() calls getMe in a retry loop instead.
		tg.WithSkipGetMe(),
		tg.WithErrorsHandler(b.onPollError),
		// The library's default handler PRINTS every update it doesn't know, including
		// message text and user names. That would break our privacy rules, so we replace it
		// with our own: it uses typed text only as a wizard answer and never logs it.
		tg.WithDefaultHandler(b.onOther),
		tg.WithAllowedUpdates(tg.AllowedUpdates{"message", "callback_query", "my_chat_member"}),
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
	// Every command works under its English and its German name (/help and /hilfe), in either
	// language: the German menu just shows the German names (see registerCommands).
	handlers := map[string]tg.HandlerFunc{"start": b.onStart, "help": b.onHelp, "address": b.onAddress}
	for _, key := range commandKeys {
		h, ok := handlers[key]
		if !ok {
			h = b.onCommand(key)
		}
		for _, name := range commandNames(key) {
			api.RegisterHandler(tg.HandlerTypeMessageText, name, tg.MatchTypeCommandStartOnly, h)
		}
	}
	// A group became a supergroup: Telegram gives it a new chat ID (PLAN.md §12).
	api.RegisterHandlerMatchFunc(func(u *models.Update) bool { return u.Message != nil && u.Message.MigrateToChatID != 0 }, b.onMigrate)
	// The bot was added to or removed from a chat.
	api.RegisterHandlerMatchFunc(func(u *models.Update) bool { return u.MyChatMember != nil }, b.onMyChatMember)
	// One router for all buttons: the part before the first ":" says which area handles it.
	api.RegisterHandler(tg.HandlerTypeCallbackQueryData, "", tg.MatchTypePrefix, b.onCallback)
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
	me, err := b.api.GetMe(callCtx)
	b.health.TelegramCheck(err)
	if err == nil && me != nil {
		b.mu.Lock()
		b.username = me.Username
		b.mu.Unlock()
	}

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

// commandKeys are all commands, by their English name. The names shown in Telegram's menu come from
// the texts (cmdname_<key>), so the German menu can show /hilfe while /help keeps working.
var commandKeys = []string{"start", "menu", "next", "week", "reminders", "bins", "pause", "resume", "settings", "address", "join", "leave", "rotation", "privacy", "delete", "help"}

// commandNames are the names a command answers to (English and German, without duplicates).
func commandNames(key string) []string {
	en, de := i18n.T("en", "cmdname_"+key), i18n.T("de", "cmdname_"+key)
	if en == de {
		return []string{en}
	}
	return []string{en, de}
}

// registerCommands sets the "/" menu and the bot descriptions in Telegram's apps, per
// language, so the owner doesn't have to type them into BotFather by hand.
// Users whose Telegram is neither German nor English get the English texts.
func (b *Bot) registerCommands(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := func(lang string, names ...string) []models.BotCommand {
		out := make([]models.BotCommand, 0, len(names))
		for _, n := range names {
			out = append(out, models.BotCommand{Command: i18n.T(lang, "cmdname_"+n), Description: i18n.T(lang, "cmd_"+n)})
		}
		return out
	}
	for _, c := range []struct{ telegramLang, textLang string }{
		{"de", "de"}, {"en", "en"}, {"", "en"}, // "" = everybody else
	} {
		// Private chats get everything except the rotation. Group members see what every member
		// may use; group admins see the settings commands on top (PLAN.md §4.1, §4.7).
		calls := []error{
			b.setCommands(ctx, c.telegramLang, &models.BotCommandScopeAllPrivateChats{},
				cmd(c.textLang, "start", "menu", "next", "week", "reminders", "bins", "pause", "resume", "settings", "address", "privacy", "delete", "help")),
			b.setCommands(ctx, c.telegramLang, &models.BotCommandScopeAllGroupChats{},
				cmd(c.textLang, "menu", "next", "week", "join", "leave", "rotation", "privacy", "help")),
			b.setCommands(ctx, c.telegramLang, &models.BotCommandScopeAllChatAdministrators{},
				cmd(c.textLang, "menu", "next", "week", "join", "leave", "rotation", "reminders", "bins", "pause", "resume", "settings", "address", "privacy", "delete", "help")),
		}
		_, e1 := b.api.SetMyDescription(ctx, &tg.SetMyDescriptionParams{
			Description: i18n.T(c.textLang, "bot_description"), LanguageCode: c.telegramLang})
		_, e2 := b.api.SetMyShortDescription(ctx, &tg.SetMyShortDescriptionParams{
			ShortDescription: i18n.T(c.textLang, "bot_short_description"), LanguageCode: c.telegramLang})
		calls = append(calls, e1, e2)
		for _, err := range calls {
			if err != nil {
				b.log.Warn("cannot set the command menu or description, will retry", "language", c.telegramLang, "err", err)
				return // commandsReady stays false: the next connection check tries again
			}
		}
	}
	b.mu.Lock()
	b.commandsReady = true
	b.mu.Unlock()
	// Read the German private-chat menu back, so the log shows what Telegram really stored
	// (if an app doesn't show a command, this tells apart "not stored" from "the app caches").
	attrs := []any{}
	if got, err := b.api.GetMyCommands(ctx, &tg.GetMyCommandsParams{Scope: &models.BotCommandScopeAllPrivateChats{}, LanguageCode: "de"}); err == nil {
		names := make([]string, 0, len(got))
		for _, c := range got {
			names = append(names, c.Command)
		}
		attrs = append(attrs, "private_de", strings.Join(names, ","))
	}
	b.log.Info("command menu registered", attrs...)
}

func (b *Bot) setCommands(ctx context.Context, lang string, scope models.BotCommandScope, cmds []models.BotCommand) error {
	_, err := b.api.SetMyCommands(ctx, &tg.SetMyCommandsParams{Commands: cmds, Scope: scope, LanguageCode: lang})
	return err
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

// knownChat saves the chat (new chats get the language Telegram reports) and returns its language.
func (b *Bot) knownChat(ctx context.Context, chat models.Chat, from *models.User) (string, bool) {
	if from == nil || !supportedChat(chat.Type) {
		return "", false
	}
	lang, err := b.store.UpsertChat(ctx, chat.ID, string(chat.Type), detectLang(from.LanguageCode), b.defaultTZ)
	if err != nil {
		b.log.Error("cannot save chat", "err", err)
		return "", false
	}
	return lang, true
}

func (b *Bot) onStart(ctx context.Context, _ *tg.Bot, u *models.Update) {
	m := u.Message
	if m == nil {
		return
	}
	lang, ok := b.knownChat(ctx, m.Chat, m.From)
	if !ok {
		return
	}
	private := m.Chat.Type == models.ChatTypePrivate
	// "Use in a group too": Telegram opens the group with "/start copy_<token>" (PLAN.md §4.7).
	if tok, ok := strings.CutPrefix(startPayload(m.Text), copyPayloadPrefix); ok && !private {
		b.copyFromPayload(ctx, m, lang, tok)
		return
	}
	if chat, found, err := b.store.GetChat(ctx, m.Chat.ID); err == nil && found && chat.SetupDone {
		b.sendScreen(ctx, m.Chat.ID, b.homeScreen(ctx, chat))
		return
	}
	b.sendScreen(ctx, m.Chat.ID, screens.Welcome(lang, private))
}

func (b *Bot) onHelp(ctx context.Context, _ *tg.Bot, u *models.Update) {
	m := u.Message
	if m == nil {
		return
	}
	// /help works without /start: the chat is remembered the same way, so its language sticks.
	lang, ok := b.knownChat(ctx, m.Chat, m.From)
	if !ok {
		return
	}
	private := m.Chat.Type == models.ChatTypePrivate
	chat, found, _ := b.store.GetChat(ctx, m.Chat.ID)
	if !private {
		b.sendScreen(ctx, m.Chat.ID, screens.HelpGroup(lang, found && chat.SetupDone)) // requesting a city is a private-chat flow
		return
	}
	b.sendScreen(ctx, m.Chat.ID, screens.Help(lang, found && chat.SetupDone))
}

// onCommand makes the handler for /menu, /next, /week and /bins.
func (b *Bot) onCommand(which string) tg.HandlerFunc {
	return func(ctx context.Context, _ *tg.Bot, u *models.Update) {
		m := u.Message
		if m == nil {
			return
		}
		lang, ok := b.knownChat(ctx, m.Chat, m.From)
		if !ok {
			return
		}
		private := m.Chat.Type == models.ChatTypePrivate
		switch which {
		case "join", "leave", "rotation":
			if private {
				b.sendScreen(ctx, m.Chat.ID, screens.RotationPrivate(lang))
				return
			}
			chat, ok := b.chatOrSetup(ctx, m.Chat.ID, false, func(sc screens.Screen) { b.sendScreen(ctx, m.Chat.ID, sc) })
			if !ok || m.From.IsBot { // an anonymous admin has no person to put on the list
				return
			}
			b.onRotationCommand(ctx, which, chat, m.From.ID, displayName(m.From))
			return
		}
		if !private && adminCommands[which] && !b.isAdminMsg(ctx, m) {
			b.sendScreen(ctx, m.Chat.ID, screens.AdminOnly(lang))
			return
		}
		// Privacy and delete work in every chat, also one that is not set up (yet).
		switch which {
		case "privacy":
			chat, found, _ := b.store.GetChat(ctx, m.Chat.ID)
			b.sendScreen(ctx, m.Chat.ID, screens.Privacy(lang, found && chat.SetupDone))
			return
		case "delete":
			b.sendScreen(ctx, m.Chat.ID, screens.DeleteConfirm(lang, !private))
			return
		}
		b.onMenuCommand(ctx, m.Chat.ID, private, which)
	}
}

// onAddress answers /address: the wizard again, for a new address.
func (b *Bot) onAddress(ctx context.Context, _ *tg.Bot, u *models.Update) {
	m := u.Message
	if m == nil {
		return
	}
	lang, ok := b.knownChat(ctx, m.Chat, m.From)
	if !ok {
		return
	}
	private := m.Chat.Type == models.ChatTypePrivate
	if !b.isAdminMsg(ctx, m) {
		b.sendScreen(ctx, m.Chat.ID, screens.AdminOnly(lang))
		return
	}
	b.startSetup(ctx, src{chatID: m.Chat.ID, userID: m.From.ID, name: m.From.FirstName, lang: lang, private: private}, 0)
}

// onOther receives everything no command or button handler wants. Typed text is used as an
// answer to the wizard if the user has a session waiting for text. It is never logged.
func (b *Bot) onOther(ctx context.Context, _ *tg.Bot, u *models.Update) {
	m := u.Message
	if m == nil || m.From == nil || m.Text == "" || strings.HasPrefix(m.Text, "/") || !supportedChat(m.Chat.Type) {
		return
	}
	private := m.Chat.Type == models.ChatTypePrivate
	// Group chatter must never reach the database: only a reply to one of our prompts can be an answer.
	if !private && m.ReplyToMessage == nil {
		return
	}
	ss, ok, err := b.store.SessionByUser(ctx, m.Chat.ID, m.From.ID, b.now())
	if err != nil {
		b.log.Error("cannot read session", "err", err)
		return
	}
	if !ok {
		return
	}
	if !private {
		var st wizState
		if ss.Flow != flowSetup || loadState(ss, &st) != nil || st.PromptMsg == 0 || m.ReplyToMessage.ID != st.PromptMsg {
			return // a reply to something else
		}
	}
	lang, _ := b.store.ChatLang(ctx, m.Chat.ID)
	if lang == "" {
		lang = detectLang(m.From.LanguageCode)
	}
	s := src{chatID: m.Chat.ID, userID: m.From.ID, name: m.From.FirstName, msgID: m.ID, lang: lang, private: private}
	switch ss.Flow {
	case flowSetup:
		b.onSetupText(ctx, s, ss, m.Text)
	case flowCity:
		b.onCityText(ctx, s, ss, m.Text)
	}
}

// onCallback is the router for every button press.
func (b *Bot) onCallback(ctx context.Context, _ *tg.Bot, u *models.Update) {
	cq := u.CallbackQuery
	if cq == nil {
		return
	}
	toast := ""
	// Telegram shows a spinner on the button until the press is answered, so always answer.
	defer func() { b.answer(ctx, cq.ID, toast) }()

	msg := cq.Message.Message // nil if the message is too old for Telegram to show it to us
	if msg == nil || !supportedChat(msg.Chat.Type) {
		return
	}
	// A press from a chat we don't know (e.g. its data was deleted) changes nothing.
	chat, found, err := b.store.GetChat(ctx, msg.Chat.ID)
	if err != nil || !found {
		return
	}
	lang := chat.Lang
	s := src{chatID: msg.Chat.ID, userID: cq.From.ID, name: cq.From.FirstName, display: displayName(&cq.From), msgID: msg.ID, lang: lang, private: msg.Chat.Type == models.ChatTypePrivate}
	data := cq.Data
	// In a group, buttons that change settings are for admins only. Everybody sees the buttons.
	if !s.private && needsAdmin(data) && !b.isAdmin(ctx, s.chatID, s.userID) {
		toast = b.t("toast_admin_only", lang)
		return
	}
	switch {
	case strings.HasPrefix(data, screens.CbLangPrefix):
		toast = b.onLangButton(ctx, s, strings.TrimPrefix(data, screens.CbLangPrefix))
	case strings.HasPrefix(data, "d:"): // Rausgestellt / nochmal: also in groups, anybody may press
		toast = b.onDoneCallback(ctx, s, chat, data)
	case strings.HasPrefix(data, "wiz:"):
		toast = b.onWizardCallback(ctx, s, data)
	case strings.HasPrefix(data, "cr:"):
		if !s.private {
			toast = b.t("toast_private_only", lang) // city requests are a private-chat flow
			return
		}
		b.onCityCallback(ctx, s, data)
	case strings.HasPrefix(data, "rem:"):
		toast = b.onReminderCallback(ctx, s, data)
	case strings.HasPrefix(data, "pause:"):
		toast = b.onPauseCallback(ctx, s, data)
	case strings.HasPrefix(data, "s:"):
		toast = b.onSettingsCallback(ctx, s, data)
	case data == screens.CbPrivacy || data == screens.CbDelete || data == screens.CbDeleteYes:
		b.onPrivacyCallback(ctx, s, chat, data)
	case data == screens.CbGroupCopy:
		toast = b.onGroupCopyCallback(ctx, s, chat)
	case data == screens.CbRotation || strings.HasPrefix(data, "rot:"):
		toast = b.onRotationCallback(ctx, s, chat, data)
	case strings.HasPrefix(data, "m:"):
		toast = b.onMenuCallback(ctx, s, data)
	}
}

// onLangButton handles the "switch language" button of the welcome screen.
func (b *Bot) onLangButton(ctx context.Context, s src, lang string) string {
	if !i18n.Valid(lang) || !s.private {
		return ""
	}
	ok, err := b.store.SetLang(ctx, s.chatID, lang)
	if err != nil {
		b.log.Error("cannot change language", "err", err)
		return ""
	}
	if !ok {
		return "" // unknown chat, e.g. the data was deleted: nothing to change
	}
	b.edit(ctx, s.chatID, s.msgID, screens.Welcome(lang, true))
	return i18n.T(lang, "toast_lang_changed")
}

// send posts a screen into a chat (kept for the tests of M0).
func (b *Bot) send(ctx context.Context, chatID int64, s screens.Screen) { b.sendScreen(ctx, chatID, s) }

// API is the Telegram client; the send queue needs it to send.
func (b *Bot) API() *tg.Bot { return b.api }

// UseSender makes every new message (menus, wizard steps) go through the send queue, where
// people who are waiting for an answer are served before mass reminders. Call it before Run.
func (b *Bot) UseSender(s *sender.Sender) { b.snd = s }
