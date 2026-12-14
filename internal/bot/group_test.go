package bot

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/go-telegram/bot/models"
)

// sayAs simulates a message from a given person. replyTo is the ID of the message it answers (0 = none).
func (r *rig) sayAs(t *testing.T, chatID int64, chatType models.ChatType, userID int64, name, text string, replyTo int) {
	t.Helper()
	entities := []models.MessageEntity{}
	if strings.HasPrefix(text, "/") {
		cmd := text
		if i := strings.IndexByte(cmd, ' '); i >= 0 {
			cmd = cmd[:i]
		}
		entities = append(entities, models.MessageEntity{Type: models.MessageEntityTypeBotCommand, Offset: 0, Length: len(cmd)})
	}
	m := &models.Message{ID: 5, Text: text, Entities: entities, Chat: models.Chat{ID: chatID, Type: chatType},
		From: &models.User{ID: userID, FirstName: name, LanguageCode: "de"}}
	if replyTo != 0 {
		m.ReplyToMessage = &models.Message{ID: replyTo}
	}
	r.bot.api.ProcessUpdate(context.Background(), &models.Update{ID: 1, Message: m})
}

// pressAs presses a button of the message with buttons, as a given person.
func (r *rig) pressAs(t *testing.T, chatID int64, chatType models.ChatType, userID int64, name, data string) {
	t.Helper()
	r.pressOn(t, chatID, chatType, r.tg.keyboardMsg(), userID, name, data)
}

// A group that has the bot's settings already (copied from the private chat 1), with admin 1.
func groupWithSetup(t *testing.T, groupID int64) *rig {
	t.Helper()
	r := setUpChat(t)
	r.tg.makeAdmin(1)
	ctx := context.Background()
	if _, err := r.st.UpsertChat(ctx, groupID, "supergroup", "de", "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
	if err := r.st.CopySettings(ctx, 1, groupID); err != nil {
		t.Fatal(err)
	}
	return r
}

func active(t *testing.T, r *rig, chatID int64) bool {
	t.Helper()
	var a int
	if err := r.st.R.QueryRow("SELECT active FROM chats WHERE chat_id = ?", chatID).Scan(&a); err != nil {
		t.Fatal(err)
	}
	return a == 1
}

func memberUpdate(chatID int64, from, to models.ChatMemberType) *models.Update {
	return &models.Update{ID: 9, MyChatMember: &models.ChatMemberUpdated{
		Chat: models.Chat{ID: chatID, Type: group}, From: models.User{ID: 1, LanguageCode: "de"},
		OldChatMember: models.ChatMember{Type: from}, NewChatMember: models.ChatMember{Type: to},
	}}
}

func TestBotAddedToAGroupGreetsOnceAndRemovalDeactivates(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.bot.api.ProcessUpdate(ctx, memberUpdate(-100, models.ChatMemberTypeLeft, models.ChatMemberTypeMember))
	m := r.lastSent(t)
	if !strings.Contains(m.form["text"], "Hallo") || !strings.Contains(m.form["reply_markup"], "wiz:start") {
		t.Errorf("greeting = %q %q", m.form["text"], m.form["reply_markup"])
	}
	// Being made an admin is also an update, but not a reason to greet again.
	r.bot.api.ProcessUpdate(ctx, memberUpdate(-100, models.ChatMemberTypeMember, models.ChatMemberTypeAdministrator))
	if n := len(r.tg.callsOf("sendMessage")); n != 1 {
		t.Errorf("the group was greeted %d times", n)
	}
	r.bot.api.ProcessUpdate(ctx, memberUpdate(-100, models.ChatMemberTypeAdministrator, models.ChatMemberTypeBanned))
	if active(t, r, -100) {
		t.Error("a group that removed the bot must be deactivated")
	}
	// Added again: active again, and greeted again.
	r.bot.api.ProcessUpdate(ctx, memberUpdate(-100, models.ChatMemberTypeLeft, models.ChatMemberTypeMember))
	if !active(t, r, -100) || len(r.tg.callsOf("sendMessage")) != 2 {
		t.Error("re-added group should be active and greeted again")
	}
}

func TestGroupSetupBelongsToTheAdminWhoStartedIt(t *testing.T) {
	r, _ := newWizardRig(t)
	r.tg.makeAdmin(7)
	r.tg.makeAdmin(9)
	const g = int64(-100)
	r.sayAs(t, g, group, 7, "Anna", "/start", 0)
	if !strings.Contains(r.lastSent(t).form["reply_markup"], "wiz:start") {
		t.Fatal("no setup button")
	}
	// Somebody who is not an admin gets a short answer and nothing starts.
	r.pressAs(t, g, group, 8, "Ben", "wiz:start")
	if got := r.lastToast(t); got != "Nur Admins können das ändern" {
		t.Errorf("toast = %q", got)
	}
	if len(r.tg.callsOf("editMessageText")) != 0 {
		t.Error("a non-admin changed the message")
	}

	r.pressAs(t, g, group, 7, "Anna", "wiz:start")
	r.expectEdit(t, "ask zip", "Postleitzahl")
	// The prompt only opens the reply field for Anna: a selective ForceReply naming her.
	p := r.lastSent(t)
	if !strings.Contains(p.form["reply_markup"], `"selective":true`) || !strings.Contains(p.form["text"], `tg://user?id=7`) || p.form["parse_mode"] != "HTML" {
		t.Errorf("prompt = %v", p.form)
	}
	prompt := r.tg.lastID()

	// Another admin can't press the wizard's buttons, and chatter is ignored.
	r.pressAs(t, g, group, 9, "Carla", "wiz:cancel")
	if got := r.lastToast(t); got != "Das ist nicht deine Einrichtung" {
		t.Errorf("toast = %q", got)
	}
	r.sayAs(t, g, group, 7, "Anna", "30159", 0)        // not a reply: normal talk
	r.sayAs(t, g, group, 7, "Anna", "30159", prompt+5) // a reply to something else
	r.sayAs(t, g, group, 9, "Carla", "30159", prompt)  // a reply, but not from the person being set up
	before := len(r.tg.callsOf("editMessageText"))
	if before != 1 {
		t.Errorf("only the wizard start edited a message, got %d edits", before)
	}

	// The real answer goes on, to the end.
	r.sayAs(t, g, group, 7, "Anna", "30159", prompt)
	r.expectEdit(t, "bins", "Welche Tonnen hast du?")
	r.pressAs(t, g, group, 7, "Anna", "wiz:binsdone")
	r.sayAs(t, g, group, 7, "Anna", "Trammplatz 2", r.tg.lastID())
	r.pressAs(t, g, group, 7, "Anna", "wiz:opt:1")
	r.pressAs(t, g, group, 7, "Anna", "wiz:ok")
	r.pressAs(t, g, group, 7, "Anna", "wiz:remdone")
	r.expectEdit(t, "done", "Fertig", "rot:join") // the group is offered the rotation
	chat, _, _ := r.st.GetChat(context.Background(), g)
	if !chat.SetupDone || chat.Type != "supergroup" {
		t.Errorf("chat = %+v", chat)
	}
}

func TestGroupSettingsAreForAdmins(t *testing.T) {
	r := groupWithSetup(t, -200)
	const g = int64(-200)
	// Commands: a member gets a refusal, an admin the screen.
	r.sayAs(t, g, group, 8, "Ben", "/reminders", 0)
	if !strings.Contains(r.lastSent(t).form["text"], "nur Admins") {
		t.Errorf("got %q", r.lastSent(t).form["text"])
	}
	r.sayAs(t, g, group, 1, "Anna", "/erinnerungen", 0)
	if !strings.Contains(r.lastSent(t).form["text"], "Deine Erinnerungen") {
		t.Errorf("admin got %q", r.lastSent(t).form["text"])
	}
	// Members may look at dates and the menu.
	r.sayAs(t, g, group, 8, "Ben", "/woche", 0)
	if !strings.Contains(r.lastSent(t).form["text"], "7 Tage") {
		t.Errorf("a member got %q", r.lastSent(t).form["text"])
	}
	// Buttons: the same split.
	for _, data := range []string{"m:pause", "m:settings", "m:bins", "m:addr", "m:rem", "pause:1w", "s:lang", "rem:new", "wiz:start", "rot:skip", "rot:ord"} {
		r.pressAs(t, g, group, 8, "Ben", data)
		if got := r.lastToast(t); got != "Nur Admins können das ändern" {
			t.Errorf("%s: a member got the toast %q", data, got)
		}
	}
	edits := len(r.tg.callsOf("editMessageText"))
	r.pressAs(t, g, group, 8, "Ben", "m:dates:date")
	r.pressAs(t, g, group, 8, "Ben", "m:help")
	if len(r.tg.callsOf("editMessageText")) != edits+2 {
		t.Error("members must be able to use the dates and help buttons")
	}
	if strings.Contains(r.lastEdit(t).form["reply_markup"], "cr:begin") {
		t.Error("the group help has no city request button")
	}
	r.pressAs(t, g, group, 1, "Anna", "pause:1w")
	if chat, _, _ := r.st.GetChat(context.Background(), g); chat.PausedUntil == 0 {
		t.Error("an admin could not pause")
	}
	// City requests are a private-chat flow, "copy to group" too.
	r.pressAs(t, g, group, 1, "Anna", "cr:begin")
	if got := r.lastToast(t); got != "Das geht nur im privaten Chat mit mir" {
		t.Errorf("toast = %q", got)
	}
	// "Rausgestellt" is for everybody.
	if _, err := r.st.NoticeSent(context.Background(), g, "2030-01-15", r.tg.keyboardMsg(), time.Time{}, false); err != nil {
		t.Fatal(err)
	}
	r.pressAs(t, g, group, 8, "Ben", "d:ok:20300115")
	if !strings.Contains(r.lastEdit(t).form["text"], "Erledigt von Ben") {
		t.Errorf("got %q", r.lastEdit(t).form["text"])
	}
}

func TestAdminAnswersAreRememberedForTenMinutes(t *testing.T) {
	now := time.Date(2030, 1, 14, 10, 0, 0, 0, time.UTC)
	r, _ := newWizardRigOpts(t, func(o *Options) { o.Clock = func() time.Time { return now } })
	r.tg.makeAdmin(1)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if !r.bot.isAdmin(ctx, -5, 1) {
			t.Fatal("admin not recognized")
		}
	}
	if n := len(r.tg.callsOf("getChatMember")); n != 1 {
		t.Errorf("asked Telegram %d times, want 1", n)
	}
	now = now.Add(11 * time.Minute)
	r.bot.isAdmin(ctx, -5, 1)
	if n := len(r.tg.callsOf("getChatMember")); n != 2 {
		t.Errorf("asked Telegram %d times after the cache expired, want 2", n)
	}
	// "No" is not remembered either: somebody who was just made an admin works at once.
	if r.bot.isAdmin(ctx, -7, 2) {
		t.Fatal("not an admin yet")
	}
	r.tg.makeAdmin(2)
	if !r.bot.isAdmin(ctx, -7, 2) {
		t.Error("a new admin was refused because of an earlier answer")
	}
	// A failed lookup means "no", and is not remembered.
	r.tg.setFail("getChatMember", true)
	if r.bot.isAdmin(ctx, -6, 1) {
		t.Error("a failed lookup must not make somebody an admin")
	}
	r.tg.setFail("getChatMember", false)
	if !r.bot.isAdmin(ctx, -6, 1) {
		t.Error("the next press must ask again")
	}
}

// ---- copy settings into a group ---------------------------------------------------------

var tokenRe = regexp.MustCompile(`startgroup=copy_([A-Za-z0-9_-]{22})`)

func TestCopySettingsIntoAGroup(t *testing.T) {
	r := setUpChat(t)
	ctx := context.Background()
	r.bot.checkConnection(ctx) // learns the bot's name, which the link needs
	// The private chat of a person has the same ID as the person (Telegram's rule), so chat 1 = user 1.
	newLink := func() string {
		r.pressAs(t, 1, priv, 1, "Anna", "grp:copy")
		m := tokenRe.FindStringSubmatch(r.lastEdit(t).form["reply_markup"])
		if m == nil {
			t.Fatalf("no link in %q", r.lastEdit(t).form["reply_markup"])
		}
		return m[1]
	}
	tok := newLink()
	if !strings.Contains(r.lastEdit(t).form["reply_markup"], "https://t.me/TonnenTickerBot?startgroup=copy_") {
		t.Error("the link must open the group picker for this bot")
	}

	// Somebody who is not an admin of the group can't use it, and trying does not burn the token.
	r.sayAs(t, -300, group, 1, "Anna", "/start@TonnenTickerBot copy_"+tok, 0)
	if !strings.Contains(r.lastSent(t).form["text"], "nur Admins") {
		t.Errorf("got %q", r.lastSent(t).form["text"])
	}
	r.tg.makeAdmin(1)
	// Another admin, who didn't create the token, can't use it either.
	r.tg.makeAdmin(2)
	r.sayAs(t, -300, group, 2, "Ben", "/start@TonnenTickerBot copy_"+tok, 0)
	if !strings.Contains(r.lastSent(t).form["text"], "abgelaufen oder wurde schon benutzt") {
		t.Errorf("got %q", r.lastSent(t).form["text"])
	}
	// The creator, as an admin, can.
	r.sayAs(t, -300, group, 1, "Anna", "/start@TonnenTickerBot copy_"+tok, 0)
	got := r.lastSent(t)
	if !strings.Contains(got.form["text"], "Trammplatz 2, 30159 Hannover") || !strings.Contains(got.form["reply_markup"], "rot:join") {
		t.Fatalf("copy answer = %q %q", got.form["text"], got.form["reply_markup"])
	}
	chat, _, _ := r.st.GetChat(ctx, -300)
	if !chat.SetupDone || chat.ZIP != "30159" {
		t.Errorf("group = %+v", chat)
	}
	if rems, _ := r.st.ListReminders(ctx, -300); len(rems) != 1 {
		t.Errorf("the group has %d reminders, want the copied one", len(rems))
	}
	// Used once.
	r.sayAs(t, -300, group, 1, "Anna", "/start@TonnenTickerBot copy_"+tok, 0)
	if !strings.Contains(r.lastSent(t).form["text"], "abgelaufen oder wurde schon benutzt") {
		t.Errorf("a token worked twice: %q", r.lastSent(t).form["text"])
	}
	// The settings screen of a private chat offers the copy button, the group's does not.
	r.press(t, 1, priv, "m:settings")
	if !strings.Contains(r.lastEdit(t).form["reply_markup"], "grp:copy") {
		t.Error("private settings lack the copy button")
	}
	r.pressAs(t, -300, group, 1, "Anna", "m:settings")
	if strings.Contains(r.lastEdit(t).form["reply_markup"], "grp:copy") {
		t.Error("a group must not offer to copy into a group")
	}
	// The private chat's setup-done screen offers it as well.
	r.pressAs(t, -300, group, 1, "Anna", "grp:copy")
	if got := r.lastToast(t); got != "Das geht nur im privaten Chat mit mir" {
		t.Errorf("toast = %q", got)
	}
}

// ---- rotation ---------------------------------------------------------------------------

func TestRotationJoinLeaveSkipAndOrder(t *testing.T) {
	r := groupWithSetup(t, -200)
	const g = int64(-200)
	r.sayAs(t, g, group, 11, "Anna", "/dabei", 0)
	r.sayAs(t, g, group, 22, "Ben", "/join", 0)
	r.sayAs(t, g, group, 33, "Carla", "/dabei", 0)
	panel := r.lastSent(t).form["text"]
	for _, want := range []string{"1. Anna ← dran am Di, 15.01.", "2. Ben", "3. Carla"} {
		if !strings.Contains(panel, want) {
			t.Errorf("panel lacks %q:\n%s", want, panel)
		}
	}
	// Joining by button, twice, leaving, and the toasts that say what happened.
	r.pressAs(t, g, group, 44, "Dora", "rot:join")
	if got := r.lastToast(t); got != "Du bist dabei ✓" {
		t.Errorf("toast = %q", got)
	}
	r.pressAs(t, g, group, 44, "Dora", "rot:join")
	if got := r.lastToast(t); got != "Du bist schon dabei" {
		t.Errorf("toast = %q", got)
	}
	r.pressAs(t, g, group, 44, "Dora", "rot:leave")
	r.pressAs(t, g, group, 44, "Dora", "rot:leave")
	if got := r.lastToast(t); got != "Du warst nicht dabei" {
		t.Errorf("toast = %q", got)
	}
	// Skipping (admin) passes Anna's turn on to Ben.
	r.pressAs(t, g, group, 22, "Ben", "rot:skip")
	if got := r.lastToast(t); got != "Nur Admins können das ändern" {
		t.Errorf("a member skipped: %q", got)
	}
	r.pressAs(t, g, group, 1, "Admin", "rot:skip")
	if !strings.Contains(r.lastEdit(t).form["text"], "2. Ben ← dran am") {
		t.Errorf("after skip:\n%s", r.lastEdit(t).form["text"])
	}
	// Reordering: pick Carla, move her up.
	r.pressAs(t, g, group, 1, "Admin", "rot:ord")
	r.pressAs(t, g, group, 1, "Admin", "rot:sel:33")
	if !strings.Contains(r.lastEdit(t).form["reply_markup"], "rot:up:33") {
		t.Errorf("no move buttons: %s", r.lastEdit(t).form["reply_markup"])
	}
	r.pressAs(t, g, group, 1, "Admin", "rot:up:33")
	ms, _ := r.st.RotationList(context.Background(), g)
	if len(ms) != 3 || ms[1].Name != "Carla" || ms[2].Name != "Ben" {
		t.Errorf("order = %+v", ms)
	}
	// The rotation is a group thing.
	r.say(t, 5, priv, "de", "/rotation")
	if !strings.Contains(r.lastSent(t).form["text"], "nur in Gruppen") {
		t.Errorf("private /rotation: %q", r.lastSent(t).form["text"])
	}
	// A group that is not set up has nothing to rotate yet.
	r.tg.makeAdmin(7)
	r.sayAs(t, -500, group, 7, "Anna", "/dabei", 0)
	if !strings.Contains(r.lastSent(t).form["text"], "noch nicht eingerichtet") {
		t.Errorf("got %q", r.lastSent(t).form["text"])
	}
}

// Names are shown in the list as typed, but cut to 40 characters.
func TestDisplayNameIsCut(t *testing.T) {
	long := strings.Repeat("ä", 60)
	if got := displayName(&models.User{FirstName: long, LastName: "X"}); len([]rune(got)) != 40 {
		t.Errorf("got %d characters", len([]rune(got)))
	}
	if got := displayName(&models.User{FirstName: "Anna", LastName: "Müller"}); got != "Anna Müller" {
		t.Errorf("got %q", got)
	}
}

// Every group command has a button path (CLAUDE.md): home → rotation → join/leave/skip/order.
func TestEveryGroupCommandIsReachableFromTheMenu(t *testing.T) {
	r := groupWithSetup(t, -200)
	const g = int64(-200)
	has := func(where string, buttons ...string) {
		t.Helper()
		kb := r.lastEdit(t).form["reply_markup"]
		for _, b := range buttons {
			if !strings.Contains(kb, `"`+b+`"`) {
				t.Errorf("%s lacks the button %s:\n%s", where, b, kb)
			}
		}
	}
	r.sayAs(t, g, group, 1, "Anna", "/menue", 0)
	home := r.lastSent(t).form["reply_markup"]
	for _, b := range []string{"m:dates:date", "m:rem", "m:bins", "m:addr", "pause", "m:settings", "m:help", "m:rot"} {
		if !strings.Contains(home, b) {
			t.Errorf("the group menu lacks %s:\n%s", b, home)
		}
	}
	r.pressAs(t, g, group, 1, "Anna", "m:help")
	has("the group help", "m:privacy") // /datenschutz
	r.pressAs(t, g, group, 1, "Anna", "m:privacy")
	has("the privacy screen", "m:delete") // /loeschen, admins only
	r.pressAs(t, g, group, 1, "Anna", "m:rot")
	has("the rotation panel", "rot:join", "rot:leave", "m:home")
	r.sayAs(t, g, group, 11, "Anna", "/dabei", 0)
	r.sayAs(t, g, group, 22, "Ben", "/dabei", 0)
	r.pressAs(t, g, group, 1, "Anna", "m:rot")
	has("the rotation panel with two people", "rot:skip", "rot:ord")
	r.pressAs(t, g, group, 1, "Anna", "rot:ord")
	has("the order screen", "rot:sel:11", "rot:sel:22", "m:rot")
}
