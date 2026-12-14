package bot

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/go-telegram/bot/models"

	"github.com/ctandi/telegram-muellbot/internal/store"
)

// pressOn presses a button of a given message, as a given person.
func (r *rig) pressOn(t *testing.T, chatID int64, chatType models.ChatType, msgID int, userID int64, name, data string) {
	t.Helper()
	r.bot.api.ProcessUpdate(context.Background(), &models.Update{ID: 3, CallbackQuery: &models.CallbackQuery{
		ID: "cb2", Data: data, From: models.User{ID: userID, FirstName: name},
		Message: models.MaybeInaccessibleMessage{
			Type:    models.MaybeInaccessibleMessageTypeMessage,
			Message: &models.Message{ID: msgID, Chat: models.Chat{ID: chatID, Type: chatType}},
		},
	}})
}

func (r *rig) lastToast(t *testing.T) string {
	t.Helper()
	a := r.tg.callsOf("answerCallbackQuery")
	if len(a) == 0 {
		t.Fatal("no callback was answered")
	}
	return a[len(a)-1].form["text"]
}

// A set-up chat that has received a reminder for 15.01. (message 500 has the live buttons).
func chatWithReminder(t *testing.T) *rig {
	t.Helper()
	r := setUpChat(t)
	if _, err := r.st.NoticeSent(context.Background(), 1, "2030-01-15", 500, time.Time{}, false); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestDoneEditsTheMessageAndStopsFollowUps(t *testing.T) {
	r := chatWithReminder(t)
	ctx := context.Background()
	// plan a follow-up so we can see it disappear
	r.st.NoticeSent(ctx, 1, "2030-01-15", 500, time.Date(2030, 1, 14, 11, 0, 0, 0, time.UTC), true)

	r.pressOn(t, 1, priv, 500, 99, "Anna", "d:ok:20300115")
	e := r.lastEdit(t)
	if !strings.Contains(e.form["text"], "Erledigt um 10:00") || strings.Contains(e.form["text"], "Anna") {
		t.Errorf("private chats show no name: %q", e.form["text"])
	}
	if e.form["message_id"] != "500" || strings.Contains(e.form["reply_markup"], "d:ok") {
		t.Errorf("the message must lose its buttons: %v", e.form)
	}
	n, _, _ := r.st.GetNotice(ctx, 1, "2030-01-15")
	if !n.Done() || n.NextNagAt != 0 {
		t.Errorf("notice = %+v", n)
	}
	day := "2030-01-14"
	if v, _ := r.st.Stat(ctx, day, "done_pressed"); v != 1 {
		t.Errorf("done_pressed = %d", v)
	}
	// Pressing again: "already done", no second count.
	r.pressOn(t, 1, priv, 500, 99, "Anna", "d:ok:20300115")
	if got := r.lastToast(t); got != "Schon erledigt ✅" {
		t.Errorf("toast = %q", got)
	}
	if v, _ := r.st.Stat(ctx, day, "done_pressed"); v != 1 {
		t.Errorf("done_pressed counted twice: %d", v)
	}
}

func TestDoneOnAnOldMessageAlsoClosesTheActiveOne(t *testing.T) {
	r := chatWithReminder(t)
	r.pressOn(t, 1, priv, 400, 99, "Anna", "d:ok:20300115") // 400 is older than 500
	var stripped bool
	for _, c := range r.tg.callsOf("editMessageReplyMarkup") {
		if c.form["message_id"] == "500" {
			stripped = true
		}
	}
	if !stripped {
		t.Error("the active message must lose its buttons too")
	}
}

func TestDoneInAGroupNamesThePerson(t *testing.T) {
	r := setUpChat(t)
	ctx := context.Background()
	if _, err := r.st.UpsertChat(ctx, -100, "supergroup", "de", "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
	if err := r.st.SaveSetup(ctx, setupFor(-100)); err != nil {
		t.Fatal(err)
	}
	r.pressOn(t, -100, group, 600, 42, "Anna", "d:ok:20300115")
	if got := r.lastEdit(t).form["text"]; !strings.Contains(got, "Erledigt von Anna um 10:00") {
		t.Errorf("text = %q", got)
	}
	// The name is stored for the message, but never logged.
	if strings.Contains(r.logs.String(), "Anna") {
		t.Errorf("a name reached the logs:\n%s", r.logs.String())
	}
}

func TestSnooze(t *testing.T) {
	r := chatWithReminder(t)
	ctx := context.Background()
	r.pressOn(t, 1, priv, 500, 99, "", "d:snz:20300115")
	if got := r.lastToast(t); got != "Okay, ich melde mich um 11:00" {
		t.Errorf("toast = %q", got)
	}
	n, _, _ := r.st.GetNotice(ctx, 1, "2030-01-15")
	want := time.Date(2030, 1, 14, 11, 0, 0, 0, berlinLoc(t)).Unix()
	if n.NextNagAt != want || n.SnoozeCount != 1 {
		t.Errorf("notice = %+v, want next follow-up at %d", n, want)
	}
	if v, _ := r.st.Stat(ctx, "2030-01-14", "snoozes"); v != 1 {
		t.Errorf("snoozes = %d", v)
	}

	// An older message can't be snoozed: it just loses its buttons.
	r.pressOn(t, 1, priv, 400, 99, "", "d:snz:20300115")
	if got := r.lastToast(t); !strings.Contains(got, "ältere Erinnerung") {
		t.Errorf("toast = %q", got)
	}
	// After Done there is nothing to snooze.
	r.pressOn(t, 1, priv, 500, 99, "", "d:ok:20300115")
	r.pressOn(t, 1, priv, 500, 99, "", "d:snz:20300115")
	if got := r.lastToast(t); got != "Schon erledigt ✅" {
		t.Errorf("toast = %q", got)
	}
}

func TestNoSnoozeIntoThePickupMorning(t *testing.T) {
	r := setUpChat(t)
	// The pickup is today and 09:00 has passed (the rig's clock says 10:00).
	r.st.NoticeSent(context.Background(), 1, "2030-01-14", 500, time.Time{}, false)
	r.pressOn(t, 1, priv, 500, 99, "", "d:snz:20300114")
	if got := r.lastToast(t); !strings.Contains(got, "zu spät") {
		t.Errorf("toast = %q", got)
	}
}

func TestDoneButtonsIgnoreBadInput(t *testing.T) {
	r := chatWithReminder(t)
	for _, data := range []string{"d:ok:", "d:ok:xyz", "d:snz:20301399", "d:zzz:20300115"} {
		r.pressOn(t, 1, priv, 500, 99, "", data) // must not crash or change anything
	}
	// A chat the bot doesn't know changes nothing.
	r.pressOn(t, 777, priv, 500, 99, "", "d:ok:20300115")
	if _, ok, _ := r.st.GetNotice(context.Background(), 777, "2030-01-15"); ok {
		t.Error("an unknown chat got a notice")
	}
	if n, _, _ := r.st.GetNotice(context.Background(), 1, "2030-01-15"); n.Done() {
		t.Error("bad input marked the pickup done")
	}
}

func TestStripKeyboardRemovesTheButtons(t *testing.T) {
	r := setUpChat(t)
	r.bot.StripKeyboard(context.Background(), 1, 321)
	c := r.tg.callsOf("editMessageReplyMarkup")
	if len(c) != 1 || c[0].form["message_id"] != "321" {
		t.Fatalf("calls = %+v", c)
	}
	r.bot.StripKeyboard(context.Background(), 1, 0) // nothing to do
	if len(r.tg.callsOf("editMessageReplyMarkup")) != 1 {
		t.Error("message 0 must be ignored")
	}
}

func berlinLoc(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// setupFor is a finished setup without any schedule (enough for a group that only presses buttons).
func setupFor(chatID int64) store.SetupResult {
	return store.SetupResult{ChatID: chatID, ZIP: "30159", AreaID: "hannover", AddressLabel: "x", TypesMask: 1}
}
