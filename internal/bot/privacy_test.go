package bot

import (
	"context"
	"strings"
	"testing"

	"github.com/go-telegram/bot/models"

	"github.com/ctandi/telegram-muellbot/internal/store"
)

func chatExists(t *testing.T, r *rig, id int64) bool {
	t.Helper()
	_, found, err := r.st.GetChat(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// /privacy must work for everybody, also for somebody who never finished the setup.
func TestPrivacyIsAvailableBeforeSetupAndInGermanAndEnglish(t *testing.T) {
	r := newRig(t)
	r.say(t, 5, priv, "de", "/datenschutz")
	got := r.lastSent(t)
	if !strings.Contains(got.form["text"], "Was ich speichere") && !strings.Contains(got.form["text"], "Datenschutz") {
		t.Errorf("privacy text missing: %q", got.form["text"])
	}
	if !strings.Contains(got.form["reply_markup"], "m:delete") {
		t.Errorf("privacy screen must offer the delete button: %q", got.form["reply_markup"])
	}
	if strings.Contains(got.form["reply_markup"], "m:home") {
		t.Error("a chat that is not set up has no menu to go back to")
	}
	r.say(t, 6, priv, "en", "/privacy")
	if !strings.Contains(r.lastSent(t).form["reply_markup"], "m:delete") {
		t.Error("the English command must work too")
	}
}

func TestDeleteAsksOnceAndThenForgetsEverything(t *testing.T) {
	r := setUpChat(t)
	// Another chat that must survive.
	if _, err := r.st.UpsertChat(context.Background(), 77, "private", "de", "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}

	r.say(t, 1, priv, "de", "/loeschen")
	if !strings.Contains(r.lastSent(t).form["reply_markup"], "m:delete:yes") {
		t.Fatalf("no confirm button: %q", r.lastSent(t).form["reply_markup"])
	}
	if !chatExists(t, r, 1) {
		t.Fatal("the command alone must not delete anything")
	}
	// Cancel goes back to the privacy screen and keeps the data.
	r.press(t, 1, priv, "m:privacy")
	if !chatExists(t, r, 1) {
		t.Fatal("cancel deleted the chat")
	}
	r.press(t, 1, priv, "m:delete")
	r.press(t, 1, priv, "m:delete:yes")
	r.expectEdit(t, "deleted", "Gelöscht")
	if chatExists(t, r, 1) {
		t.Error("the chat is still stored")
	}
	if !chatExists(t, r, 77) {
		t.Error("another chat was deleted too")
	}
	// A late button press from the deleted chat must not bring anything back.
	r.press(t, 1, priv, "m:rem")
	if chatExists(t, r, 1) {
		t.Error("a button press recreated the chat")
	}
}

func TestDeleteInAGroupIsForAdminsOnly(t *testing.T) {
	r := groupWithSetup(t, -200)
	const g = int64(-200)
	r.sayAs(t, g, group, 8, "Ben", "/loeschen", 0)
	if !strings.Contains(r.lastSent(t).form["text"], "nur Admins") {
		t.Errorf("a member got %q", r.lastSent(t).form["text"])
	}
	r.pressAs(t, g, group, 8, "Ben", "m:delete")
	if got := r.lastToast(t); got != "Nur Admins können das ändern" {
		t.Errorf("toast = %q", got)
	}
	r.pressAs(t, g, group, 8, "Ben", "m:delete:yes")
	if !chatExists(t, r, g) {
		t.Fatal("a member deleted the group's data")
	}
	// Privacy is for everybody in the group.
	r.sayAs(t, g, group, 8, "Ben", "/datenschutz", 0)
	if !strings.Contains(r.lastSent(t).form["reply_markup"], "m:delete") {
		t.Error("members may read the privacy text")
	}
	// An admin can, and is warned that it is the whole group.
	r.sayAs(t, g, group, 1, "Anna", "/loeschen", 0)
	if !strings.Contains(r.lastSent(t).form["text"], "Gruppe") {
		t.Errorf("the group confirmation should say so: %q", r.lastSent(t).form["text"])
	}
	r.pressAs(t, g, group, 1, "Anna", "m:delete:yes")
	if chatExists(t, r, g) {
		t.Error("an admin could not delete the group")
	}
	if !chatExists(t, r, 1) {
		t.Error("the private chat the settings came from was deleted too")
	}
}

func TestPrivacyAndDeleteAreReachableByButtons(t *testing.T) {
	r := setUpChat(t)
	has := func(where string, buttons ...string) {
		t.Helper()
		kb := r.lastEdit(t).form["reply_markup"]
		for _, b := range buttons {
			if !strings.Contains(kb, `"`+b+`"`) {
				t.Errorf("%s lacks %s:\n%s", where, b, kb)
			}
		}
	}
	r.press(t, 1, priv, "m:help")
	has("help", "m:privacy")
	r.press(t, 1, priv, "m:privacy")
	has("privacy", "m:delete", "m:home")
	r.press(t, 1, priv, "m:settings")
	has("settings", "m:privacy", "m:delete")
}

func TestLimitsAgainstMisuse(t *testing.T) {
	t.Run("typed addresses per hour", func(t *testing.T) {
		r, _ := newWizardRigOpts(t, func(o *Options) { o.Limits = Limits{AddressesPerHour: 1} })
		r.say(t, 1, priv, "de", "/start")
		r.press(t, 1, priv, "wiz:start")
		r.say(t, 1, priv, "de", "30159")
		r.press(t, 1, priv, "wiz:binsdone")
		r.say(t, 1, priv, "de", "Trammplatz 2")
		r.press(t, 1, priv, "wiz:cancel")
		// Starting over and typing a second address in the same hour is refused.
		r.press(t, 1, priv, "wiz:start")
		r.say(t, 1, priv, "de", "30159")
		r.press(t, 1, priv, "wiz:binsdone")
		r.say(t, 1, priv, "de", "Trammplatz 3")
		r.expectEdit(t, "limit", "etwas oft")
	})
	t.Run("finished setups per day", func(t *testing.T) {
		r, _ := newWizardRigOpts(t, func(o *Options) { o.Limits = Limits{SetupsPerDay: 1} })
		runSetup(t, r)
		r.press(t, 1, priv, "wiz:ok")
		r.press(t, 1, priv, "wiz:remdone")
		r.press(t, 1, priv, "m:addr") // a second setup the same day
		r.expectEdit(t, "limit", "etwas oft")
	})
	t.Run("lookups at a city website per hour", func(t *testing.T) {
		r, aha := newWizardRigOpts(t, func(o *Options) { o.Limits = Limits{LookupsPerHour: 1} })
		r.say(t, 1, priv, "de", "/start")
		r.press(t, 1, priv, "wiz:start")
		r.say(t, 1, priv, "de", "30159")
		r.press(t, 1, priv, "wiz:binsdone")
		r.say(t, 1, priv, "de", "Trammplatz 2")
		r.press(t, 1, priv, "wiz:opt:1")
		r.press(t, 1, priv, "wiz:ok")
		// A second address in the same hour: the street search still works (limit 30), the lookup is refused.
		r.press(t, 1, priv, "m:addr")
		r.say(t, 1, priv, "de", "30159")
		r.press(t, 1, priv, "wiz:binsdone")
		r.say(t, 1, priv, "de", "Trammplatz 2")
		if !strings.Contains(r.lastEdit(t).form["text"], "etwas oft") {
			t.Errorf("the second lookup should be refused, got %q", r.lastEdit(t).form["text"])
		}
		_ = aha
	})
}

func TestGroupAddressPromptWarnsThatEveryoneReadsIt(t *testing.T) {
	r, _ := newWizardRig(t)
	r.tg.makeAdmin(7)
	const g = int64(-100)
	r.sayAs(t, g, group, 7, "Anna", "/start", 0)
	r.pressAs(t, g, group, 7, "Anna", "wiz:start")
	r.sayAs(t, g, group, 7, "Anna", "30159", r.tg.lastID())
	r.pressAs(t, g, group, 7, "Anna", "wiz:binsdone")
	if !strings.Contains(r.lastEdit(t).form["text"], "alle Mitglieder") {
		t.Errorf("the address screen in a group needs the note: %q", r.lastEdit(t).form["text"])
	}
	// In a private chat there is nobody else to warn about.
	p, _ := newWizardRig(t)
	p.say(t, 1, priv, "de", "/start")
	p.press(t, 1, priv, "wiz:start")
	p.say(t, 1, priv, "de", "30159")
	p.press(t, 1, priv, "wiz:binsdone")
	if strings.Contains(p.lastEdit(t).form["text"], "alle Mitglieder") {
		t.Error("private chats get no group note")
	}
}

func TestRotationIsCappedAtFiftyPeople(t *testing.T) {
	r := groupWithSetup(t, -200)
	const g = int64(-200)
	ctx := context.Background()
	for i := 0; i < store.MaxRotationMembers; i++ {
		if _, err := r.st.RotationJoin(ctx, g, int64(1000+i), "P"); err != nil {
			t.Fatal(err)
		}
	}
	r.sayAs(t, g, group, 5000, "Neu", "/dabei", 0)
	if !strings.Contains(r.lastSent(t).form["text"], "50") {
		t.Errorf("the full-rotation message should name the limit: %q", r.lastSent(t).form["text"])
	}
	r.pressAs(t, g, group, 5000, "Neu", "rot:join")
	if got := r.lastToast(t); got != "Die Rotation ist voll." {
		t.Errorf("toast = %q", got)
	}
	list, _ := r.st.RotationList(ctx, g)
	if len(list) != store.MaxRotationMembers {
		t.Errorf("%d members", len(list))
	}
}

// When a group becomes a supergroup, Telegram sends a service message into the old chat. The settings
// must follow, or reminders silently stop.
func TestGroupMigrationMovesTheSettings(t *testing.T) {
	r := groupWithSetup(t, -200)
	ctx := context.Background()
	if _, err := r.st.RotationJoin(ctx, -200, 11, "Anna"); err != nil {
		t.Fatal(err)
	}
	r.bot.api.ProcessUpdate(ctx, &models.Update{ID: 20, Message: &models.Message{
		ID: 9, Chat: models.Chat{ID: -200, Type: group}, MigrateToChatID: -1000000000200,
	}})
	if chatExists(t, r, -200) {
		t.Error("the old chat ID is still in use")
	}
	chat, found, _ := r.st.GetChat(ctx, -1000000000200)
	if !found || !chat.SetupDone {
		t.Fatalf("the new chat has no settings: %+v found=%v", chat, found)
	}
	list, _ := r.st.RotationList(ctx, -1000000000200)
	if len(list) != 1 {
		t.Errorf("the rotation was lost: %+v", list)
	}
	// A migration message from a chat we don't know is ignored.
	r.bot.api.ProcessUpdate(ctx, &models.Update{ID: 21, Message: &models.Message{
		ID: 10, Chat: models.Chat{ID: -555, Type: group}, MigrateToChatID: -1000000000555,
	}})
	if chatExists(t, r, -1000000000555) {
		t.Error("a chat appeared from nothing")
	}
}
