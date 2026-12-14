package bot

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-telegram/bot/models"

	"github.com/ctandi/telegram-muellbot/internal/health"
	"github.com/ctandi/telegram-muellbot/internal/store"
)

// The token's number part must match the id that the fake getMe returns,
// otherwise the library does not remember the bot's username.
const testToken = "424242:AAH-fake-token-for-tests-only-0123456789"

// call is one request the bot sent to the (fake) Telegram.
type call struct {
	method string
	form   map[string]string
}

// fakeTelegram pretends to be api.telegram.org, so tests need no network and no real bot.
type fakeTelegram struct {
	srv *httptest.Server

	mu    sync.Mutex
	calls []call
	fail  map[string]bool // methods that should answer with an error
}

func newFakeTelegram(t *testing.T) *fakeTelegram {
	t.Helper()
	f := &fakeTelegram{fail: map[string]bool{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeTelegram) serve(w http.ResponseWriter, r *http.Request) {
	method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	c := call{method: method, form: map[string]string{}}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		r.ParseMultipartForm(1 << 20)
		if r.MultipartForm != nil {
			for k, v := range r.MultipartForm.Value {
				c.form[k] = v[0]
			}
		}
	}
	f.mu.Lock()
	f.calls = append(f.calls, c)
	failing := f.fail[method]
	f.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	if failing {
		w.WriteHeader(http.StatusInternalServerError)
		io.WriteString(w, `{"ok":false,"error_code":500,"description":"Internal Server Error"}`)
		return
	}
	switch method {
	case "getMe":
		io.WriteString(w, `{"ok":true,"result":{"id":424242,"is_bot":true,"first_name":"Tonnen-Ticker","username":"TonnenTickerBot"}}`)
	case "sendMessage", "editMessageText":
		io.WriteString(w, `{"ok":true,"result":{"message_id":7,"date":1,"chat":{"id":1,"type":"private"}}}`)
	default: // answerCallbackQuery, setMyCommands, ...
		io.WriteString(w, `{"ok":true,"result":true}`)
	}
}

func (f *fakeTelegram) callsOf(method string) []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []call
	for _, c := range f.calls {
		if c.method == method {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeTelegram) setFail(method string, fail bool) {
	f.mu.Lock()
	f.fail[method] = fail
	f.mu.Unlock()
}

// rig is a bot wired to a fake Telegram, a real temporary database and a log buffer.
type rig struct {
	bot  *Bot
	tg   *fakeTelegram
	st   *store.Store
	hl   *health.Health
	logs *bytes.Buffer
}

func newRig(t *testing.T) *rig {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	logs := &bytes.Buffer{}
	log := health.NewLogger(logs, slog.LevelDebug, health.NewRing(10), testToken)
	hl := health.New(time.Now)
	ft := newFakeTelegram(t)
	b, err := New(testToken, st, hl, log, "Europe/Berlin", Options{ServerURL: ft.srv.URL, Synchronous: true})
	if err != nil {
		t.Fatal(err)
	}
	return &rig{bot: b, tg: ft, st: st, hl: hl, logs: logs}
}

// say simulates a user message arriving at the bot.
func (r *rig) say(t *testing.T, chatID int64, chatType models.ChatType, langCode, text string) {
	t.Helper()
	entities := []models.MessageEntity{}
	if strings.HasPrefix(text, "/") {
		cmd := text
		if i := strings.IndexByte(cmd, ' '); i >= 0 {
			cmd = cmd[:i]
		}
		entities = append(entities, models.MessageEntity{Type: models.MessageEntityTypeBotCommand, Offset: 0, Length: len(cmd)})
	}
	r.bot.api.ProcessUpdate(context.Background(), &models.Update{ID: 1, Message: &models.Message{
		ID: 5, Text: text, Entities: entities,
		Chat: models.Chat{ID: chatID, Type: chatType},
		From: &models.User{ID: 99, LanguageCode: langCode},
	}})
}

// press simulates a button press on a bot message.
func (r *rig) press(t *testing.T, chatID int64, chatType models.ChatType, data string) {
	t.Helper()
	r.bot.api.ProcessUpdate(context.Background(), &models.Update{ID: 2, CallbackQuery: &models.CallbackQuery{
		ID: "cb1", Data: data, From: models.User{ID: 99},
		Message: models.MaybeInaccessibleMessage{
			Type:    models.MaybeInaccessibleMessageTypeMessage,
			Message: &models.Message{ID: 7, Chat: models.Chat{ID: chatID, Type: chatType}},
		},
	}})
}

func (r *rig) lastSent(t *testing.T) call {
	t.Helper()
	sent := r.tg.callsOf("sendMessage")
	if len(sent) == 0 {
		t.Fatal("the bot sent no message")
	}
	return sent[len(sent)-1]
}

func TestStartGreetsInTheUsersLanguage(t *testing.T) {
	for _, tc := range []struct{ telegramLang, want, otherButton string }{
		{"de", "Hallo", "set:lang:en"},
		{"de-AT", "Hallo", "set:lang:en"},
		{"en", "Hello", "set:lang:de"},
		{"fr", "Hello", "set:lang:de"}, // everybody else gets English
		{"", "Hello", "set:lang:de"},
	} {
		r := newRig(t)
		r.say(t, 1, models.ChatTypePrivate, tc.telegramLang, "/start")
		m := r.lastSent(t)
		if !strings.Contains(m.form["text"], tc.want) {
			t.Errorf("language %q: text %q should contain %q", tc.telegramLang, m.form["text"], tc.want)
		}
		if !strings.Contains(m.form["reply_markup"], tc.otherButton) {
			t.Errorf("language %q: keyboard %q should offer %s", tc.telegramLang, m.form["reply_markup"], tc.otherButton)
		}
		if m.form["chat_id"] != "1" {
			t.Errorf("sent to chat %q, want 1", m.form["chat_id"])
		}
	}
}

func TestStartSavesTheChat(t *testing.T) {
	r := newRig(t)
	r.say(t, 1, models.ChatTypePrivate, "de", "/start")
	r.say(t, -100, models.ChatTypeSupergroup, "en", "/start")
	c, err := r.st.CountChats(context.Background())
	if err != nil || c.Private != 1 || c.Groups != 1 {
		t.Errorf("counts = %+v (err %v), want 1 private and 1 group", c, err)
	}
}

func TestStartInGroupHasNoLanguageButton(t *testing.T) {
	r := newRig(t)
	r.say(t, -100, models.ChatTypeGroup, "de", "/start")
	if m := r.lastSent(t); m.form["reply_markup"] != "" {
		t.Errorf("a group must not get the language button, got %q", m.form["reply_markup"])
	}
}

// A chat that switched language on purpose keeps it, even if Telegram says otherwise.
func TestStoredLanguageBeatsTelegramLanguage(t *testing.T) {
	r := newRig(t)
	r.say(t, 1, models.ChatTypePrivate, "en", "/start")
	r.press(t, 1, models.ChatTypePrivate, "set:lang:de")
	r.say(t, 1, models.ChatTypePrivate, "en", "/start")
	if m := r.lastSent(t); !strings.Contains(m.form["text"], "Hallo") {
		t.Errorf("expected German after switching, got %q", m.form["text"])
	}
}

func TestHelp(t *testing.T) {
	r := newRig(t)
	r.say(t, 1, models.ChatTypePrivate, "de", "/help")
	m := r.lastSent(t)
	if !strings.Contains(m.form["text"], "/start") || !strings.Contains(m.form["text"], "/help") {
		t.Errorf("help should list the commands, got %q", m.form["text"])
	}
}

func TestLanguageButtonEditsTheMessage(t *testing.T) {
	r := newRig(t)
	r.say(t, 1, models.ChatTypePrivate, "en", "/start")
	r.press(t, 1, models.ChatTypePrivate, "set:lang:de")

	edits := r.tg.callsOf("editMessageText")
	if len(edits) != 1 {
		t.Fatalf("expected one message edit, got %d", len(edits))
	}
	if !strings.Contains(edits[0].form["text"], "Hallo") || edits[0].form["message_id"] != "7" || edits[0].form["chat_id"] != "1" {
		t.Errorf("edit = %+v", edits[0].form)
	}
	// The keyboard now offers the way back to English.
	if !strings.Contains(edits[0].form["reply_markup"], "set:lang:en") {
		t.Errorf("keyboard after switching: %q", edits[0].form["reply_markup"])
	}
	answers := r.tg.callsOf("answerCallbackQuery")
	if len(answers) != 1 || !strings.Contains(answers[0].form["text"], "Deutsch") || answers[0].form["callback_query_id"] != "cb1" {
		t.Errorf("the button press must be answered with a toast: %+v", answers)
	}
	if lang, _ := r.st.ChatLang(context.Background(), 1); lang != "de" {
		t.Errorf("stored language = %q, want de", lang)
	}
}

func TestLanguageButtonIgnoresBadInput(t *testing.T) {
	r := newRig(t)
	r.say(t, 1, models.ChatTypePrivate, "en", "/start")

	r.press(t, 1, models.ChatTypePrivate, "set:lang:fr")       // unknown language
	r.press(t, 1, models.ChatTypePrivate, "set:lang:")         // empty
	r.press(t, -100, models.ChatTypeSupergroup, "set:lang:de") // not allowed in groups (yet)
	r.press(t, 555, models.ChatTypePrivate, "set:lang:de")     // chat we have never seen

	if n := len(r.tg.callsOf("editMessageText")); n != 0 {
		t.Errorf("bad button presses changed %d messages", n)
	}
	// Every press must still be answered, or Telegram shows an endless spinner.
	if n := len(r.tg.callsOf("answerCallbackQuery")); n != 4 {
		t.Errorf("answered %d presses, want 4", n)
	}
	if lang, _ := r.st.ChatLang(context.Background(), 1); lang != "en" {
		t.Errorf("language changed to %q by a bad press", lang)
	}
}

// In groups, clients send "/start@BotName". It must work, and "/startfoo" must not.
func TestCommandsWithBotNameInGroups(t *testing.T) {
	r := newRig(t)
	// The library learns the bot's name from getMe.
	r.bot.checkConnection(context.Background())

	r.say(t, -100, models.ChatTypeSupergroup, "de", "/start@TonnenTickerBot")
	if n := len(r.tg.callsOf("sendMessage")); n != 1 {
		t.Errorf("/start@TonnenTickerBot: %d replies, want 1", n)
	}
	r.say(t, -100, models.ChatTypeSupergroup, "de", "/start@SomeOtherBot")
	r.say(t, -100, models.ChatTypeSupergroup, "de", "/startfoo")
	r.say(t, -100, models.ChatTypeSupergroup, "de", "hello everyone")
	if n := len(r.tg.callsOf("sendMessage")); n != 1 {
		t.Errorf("commands for other bots or plain text got an answer: %d replies, want 1", n)
	}
}

func TestChatsOfOtherTypesAreIgnored(t *testing.T) {
	r := newRig(t)
	r.say(t, -1001, models.ChatTypeChannel, "de", "/start")
	if n := len(r.tg.callsOf("sendMessage")); n != 0 {
		t.Errorf("channel got %d replies", n)
	}
}

func TestCommandMenuIsRegisteredOnceAfterTelegramWorks(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()

	// Telegram is down: nothing to register, and the health check reports it.
	r.tg.setFail("getMe", true)
	r.bot.checkConnection(ctx)
	if n := len(r.tg.callsOf("setMyCommands")); n != 0 {
		t.Errorf("registered commands while Telegram was down")
	}
	if health.Healthy(r.hl.Checks(ctx, r.st.Ping)) {
		t.Error("bot should not be healthy while getMe fails")
	}

	// Telegram comes back: the menu is registered for de, en and "everybody else".
	r.tg.setFail("getMe", false)
	r.bot.checkConnection(ctx)
	cmds := r.tg.callsOf("setMyCommands")
	if len(cmds) != 3 {
		t.Fatalf("setMyCommands called %d times, want 3", len(cmds))
	}
	langs := []string{cmds[0].form["language_code"], cmds[1].form["language_code"], cmds[2].form["language_code"]}
	if strings.Join(langs, ",") != "de,en," {
		t.Errorf("languages = %v, want de, en and none", langs)
	}
	if !strings.Contains(cmds[0].form["commands"], "Hilfe anzeigen") || !strings.Contains(cmds[1].form["commands"], "Show help") {
		t.Errorf("menu texts are not translated: %q / %q", cmds[0].form["commands"], cmds[1].form["commands"])
	}
	for _, c := range cmds {
		if !strings.Contains(c.form["commands"], `"command":"start"`) || !strings.Contains(c.form["commands"], `"command":"help"`) {
			t.Errorf("M0 registers /start and /help: %q", c.form["commands"])
		}
	}

	// Registered once is enough.
	r.bot.checkConnection(ctx)
	if n := len(r.tg.callsOf("setMyCommands")); n != 3 {
		t.Errorf("menu registered again: %d calls", n)
	}
}

func TestFailedMenuRegistrationIsRetried(t *testing.T) {
	r := newRig(t)
	r.tg.setFail("setMyCommands", true)
	r.bot.checkConnection(context.Background())
	r.tg.setFail("setMyCommands", false)
	before := len(r.tg.callsOf("setMyCommands"))
	r.bot.checkConnection(context.Background())
	if len(r.tg.callsOf("setMyCommands")) <= before {
		t.Error("registration should be retried on the next check")
	}
}

func TestHealthTurnsGreenAfterConnection(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.bot.checkConnection(ctx)
	r.hl.Tick()
	if !health.Healthy(r.hl.Checks(ctx, r.st.Ping)) {
		t.Errorf("expected healthy: %+v", r.hl.Checks(ctx, r.st.Ping))
	}
}

// Go's network errors contain the request URL, and Telegram URLs contain the token.
func TestTokenNeverReachesTheLogs(t *testing.T) {
	r := newRig(t)
	// An error text like the one Go's HTTP client produces when the network is down.
	r.bot.onPollError(errors.New(`Post "https://api.telegram.org/bot` + testToken + `/getUpdates": dial tcp: lookup api.telegram.org: no such host`))
	if !strings.Contains(r.logs.String(), "no such host") {
		t.Fatalf("the polling error was not logged at all:\n%s", r.logs.String())
	}
	if strings.Contains(r.logs.String(), testToken) || strings.Contains(r.logs.String(), "AAH-fake-token") {
		t.Errorf("the token is in the logs:\n%s", r.logs.String())
	}
	// Proof that the masking is what removed it, not that it never appeared.
	if !strings.Contains(r.logs.String(), "[geheim]") {
		t.Errorf("expected the masked marker in the log:\n%s", r.logs.String())
	}
}

func TestPollErrorsAreThrottledInTheLog(t *testing.T) {
	r := newRig(t)
	for i := 0; i < 20; i++ {
		r.bot.onPollError(io.ErrUnexpectedEOF)
	}
	if n := strings.Count(r.logs.String(), "telegram polling error"); n != 1 {
		t.Errorf("logged %d polling errors, want 1 (throttled)", n)
	}
	// ... but every one of them counts for the health check.
	if health.Healthy(r.hl.Checks(context.Background(), r.st.Ping)) {
		t.Error("polling errors must turn the health check red")
	}
}

// Privacy: what people write to the bot must never be logged.
func TestMessageTextIsNeverLogged(t *testing.T) {
	r := newRig(t)
	r.say(t, 1, models.ChatTypePrivate, "de", "my street is Secret Lane 12")
	r.say(t, 1, models.ChatTypePrivate, "de", "/start")
	if strings.Contains(r.logs.String(), "Secret Lane") {
		t.Errorf("typed text was logged:\n%s", r.logs.String())
	}
}

func TestDetectLang(t *testing.T) {
	for in, want := range map[string]string{"de": "de", "DE": "de", "de-CH": "de", "en": "en", "en-GB": "en", "tr": "en", "": "en", "deu": "de"} {
		if got := detectLang(in); got != want {
			t.Errorf("detectLang(%q) = %q, want %q", in, got, want)
		}
	}
}
