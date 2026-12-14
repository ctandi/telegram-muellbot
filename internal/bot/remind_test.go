package bot

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/go-telegram/bot/models"
)

const group = models.ChatTypeSupergroup

func itoa64(n int64) string { return strconv.FormatInt(n, 10) }

// runSetupFrom continues the wizard from the "postcode" question (after "m:addr").
func runSetupFrom(t *testing.T, r *rig) {
	t.Helper()
	r.expectEdit(t, "ask zip", "Postleitzahl")
	r.say(t, 1, priv, "de", "30159")
	r.press(t, 1, priv, "wiz:binsdone")
	r.say(t, 1, priv, "de", "Trammplatz 2")
	r.press(t, 1, priv, "wiz:opt:1")
}

// setUpChat runs the whole setup (with the default evening-before reminder) for chat 1.
func setUpChat(t *testing.T) *rig {
	t.Helper()
	r, _ := newWizardRig(t)
	runSetup(t, r)
	r.press(t, 1, priv, "wiz:ok")
	r.press(t, 1, priv, "wiz:remdone")
	return r
}

func TestSetupStoresTheChosenReminderPresets(t *testing.T) {
	r, _ := newWizardRig(t)
	runSetup(t, r)
	r.press(t, 1, priv, "wiz:ok")
	r.press(t, 1, priv, "wiz:preset:0") // evening off
	// Nothing chosen: "Weiter" must refuse and stay on the screen.
	before := len(r.tg.callsOf("editMessageText"))
	r.press(t, 1, priv, "wiz:remdone")
	if len(r.tg.callsOf("editMessageText")) != before {
		t.Error("setup must not finish without a reminder")
	}
	r.press(t, 1, priv, "wiz:preset:1") // day before 15-16
	r.press(t, 1, priv, "wiz:preset:2") // morning 6-7
	r.press(t, 1, priv, "wiz:remdone")
	r.expectEdit(t, "done", "Fertig")

	list, err := r.st.ListReminders(context.Background(), 1)
	if err != nil || len(list) != 2 {
		t.Fatalf("reminders = %+v err %v", list, err)
	}
	got := map[[2]int]bool{}
	for _, x := range list {
		got[[2]int{x.DayOffset, x.WindowStartMin}] = true
		if x.SendMin < x.WindowStartMin || x.SendMin >= x.WindowStartMin+60 {
			t.Errorf("send minute %d outside its window %d", x.SendMin, x.WindowStartMin)
		}
	}
	if !got[[2]int{-1, 15 * 60}] || !got[[2]int{0, 6 * 60}] {
		t.Errorf("wrong reminders: %+v", list)
	}
}

func TestOtherWindowOpensTheRemindersScreen(t *testing.T) {
	r, _ := newWizardRig(t)
	runSetup(t, r)
	r.press(t, 1, priv, "wiz:ok")
	r.press(t, 1, priv, "wiz:remother")
	r.expectEdit(t, "reminders", "Deine Erinnerungen", "rem:new")
}

func TestChangingTheAddressKeepsTheReminders(t *testing.T) {
	r := setUpChat(t)
	r.press(t, 1, priv, "m:addr")
	runSetupFrom(t, r)
	r.press(t, 1, priv, "wiz:ok")
	r.expectEdit(t, "done directly", "Fertig") // no step 7 a second time
	list, _ := r.st.ListReminders(context.Background(), 1)
	if len(list) != 1 {
		t.Errorf("reminders = %+v", list)
	}
}

func TestAddEditAndDeleteAReminder(t *testing.T) {
	r := setUpChat(t)
	ctx := context.Background()
	r.press(t, 1, priv, "m:rem")
	r.expectEdit(t, "list", "Deine Erinnerungen", "Am Vortag, 18–19 Uhr", "rem:new")

	// add: day of pickup, 6–7, only some bins
	r.press(t, 1, priv, "rem:new")
	r.expectEdit(t, "day", "rem:off:m1", "rem:off:0")
	r.press(t, 1, priv, "rem:off:0")
	r.expectEdit(t, "window", "rem:win:6")
	r.press(t, 1, priv, "rem:win:6")
	r.expectEdit(t, "bins", "rem:bin:residual", "rem:save")
	r.press(t, 1, priv, "rem:bin:paper") // switch paper off
	r.press(t, 1, priv, "rem:save")
	r.expectEdit(t, "list again", "Am Abholtag, 6–7 Uhr", "Am Vortag, 18–19 Uhr")

	list, _ := r.st.ListReminders(ctx, 1)
	if len(list) != 2 {
		t.Fatalf("reminders = %+v", list)
	}
	var added, first int64
	for _, x := range list {
		if x.DayOffset == 0 {
			added = x.ID
			if x.TypesMask == 0 {
				t.Errorf("a reminder without paper must store a real mask, got 0")
			}
		} else {
			first = x.ID
		}
	}

	// edit the first one to 16–17 and "all bins"
	r.press(t, 1, priv, "rem:edit:"+itoa64(first))
	r.press(t, 1, priv, "rem:off:m1")
	r.press(t, 1, priv, "rem:win:16")
	r.press(t, 1, priv, "rem:save")
	r.expectEdit(t, "edited", "Am Vortag, 16–17 Uhr")

	// delete the added one
	r.press(t, 1, priv, "rem:del:"+itoa64(added))
	list, _ = r.st.ListReminders(ctx, 1)
	if len(list) != 1 || list[0].WindowStartMin != 16*60 {
		t.Errorf("after delete: %+v", list)
	}
}

func TestReminderFlowRejectsBadInput(t *testing.T) {
	r := setUpChat(t)
	r.press(t, 1, priv, "m:rem")
	r.press(t, 1, priv, "rem:new")
	r.press(t, 1, priv, "rem:off:0")
	before := len(r.tg.callsOf("editMessageText"))
	r.press(t, 1, priv, "rem:win:15") // too late for "morning of pickup day"
	r.press(t, 1, priv, "rem:win:abc")
	r.press(t, 1, priv, "rem:win:99")
	if len(r.tg.callsOf("editMessageText")) != before {
		t.Error("bad windows must be ignored")
	}
	// A button of a flow that has expired shows the list again.
	r.press(t, 1, priv, "rem:win:6")
	r.press(t, 1, priv, "rem:save")
	r.press(t, 1, priv, "rem:save") // the flow is gone by now
	r.expectEdit(t, "expired", "Deine Erinnerungen")
}

func TestAtMostFiveReminders(t *testing.T) {
	r := setUpChat(t)
	for _, h := range []string{"15", "16", "17", "19"} {
		r.press(t, 1, priv, "m:rem")
		r.press(t, 1, priv, "rem:new")
		r.press(t, 1, priv, "rem:off:m1")
		r.press(t, 1, priv, "rem:win:"+h)
		r.press(t, 1, priv, "rem:save")
	}
	list, _ := r.st.ListReminders(context.Background(), 1)
	if len(list) != 5 {
		t.Fatalf("reminders = %d", len(list))
	}
	r.press(t, 1, priv, "m:rem")
	if strings.Contains(r.lastEdit(t).form["reply_markup"], "rem:new") {
		t.Error("no 'new reminder' button at the limit")
	}
}

func TestPauseAndResume(t *testing.T) {
	r := setUpChat(t)
	ctx := context.Background()
	r.press(t, 1, priv, "m:pause")
	r.expectEdit(t, "pause", "pause:3d", "pause:1w", "pause:2w", "pause:inf")
	r.press(t, 1, priv, "pause:1w")
	r.expectEdit(t, "home paused", "Pausiert bis 21.01.")
	chat, _, _ := r.st.GetChat(ctx, 1)
	if chat.PausedUntil == 0 {
		t.Fatal("pause not stored")
	}
	r.press(t, 1, priv, "pause:resume")
	chat, _, _ = r.st.GetChat(ctx, 1)
	if chat.PausedUntil != 0 {
		t.Errorf("paused_until = %d", chat.PausedUntil)
	}
	r.press(t, 1, priv, "pause:inf")
	r.expectEdit(t, "forever", "Pausiert")
	r.say(t, 1, priv, "de", "/resume")
	chat, _, _ = r.st.GetChat(ctx, 1)
	if chat.PausedUntil != 0 {
		t.Errorf("/resume did not resume: %d", chat.PausedUntil)
	}
	r.press(t, 1, priv, "pause:bogus") // ignored, must not crash
}

func TestSettings(t *testing.T) {
	r := setUpChat(t)
	ctx := context.Background()
	r.press(t, 1, priv, "m:settings")
	r.expectEdit(t, "settings", "Einstellungen", "s:lang", "s:nag:30")
	r.press(t, 1, priv, "s:nag:30")
	r.press(t, 1, priv, "s:until:1380")
	r.press(t, 1, priv, "s:skip")
	chat, _, _ := r.st.GetChat(ctx, 1)
	if chat.NagIntervalMin != 30 || chat.NagUntilMin != 1380 || chat.SkipAfterDone {
		t.Errorf("settings = %+v", chat)
	}
	r.press(t, 1, priv, "s:nag:45") // not offered: ignored
	r.press(t, 1, priv, "s:until:5")
	chat, _, _ = r.st.GetChat(ctx, 1)
	if chat.NagIntervalMin != 30 || chat.NagUntilMin != 1380 {
		t.Errorf("bad values were stored: %+v", chat)
	}
	r.press(t, 1, priv, "s:lang")
	r.expectEdit(t, "english", "Settings")
	chat, _, _ = r.st.GetChat(ctx, 1)
	if chat.Lang != "en" {
		t.Errorf("lang = %q", chat.Lang)
	}
}

func TestNewCommandsNeedASetUpChat(t *testing.T) {
	r, _ := newWizardRig(t)
	r.say(t, 5, priv, "de", "/reminders")
	if !strings.Contains(r.lastSent(t).form["text"], "Richte zuerst deine Adresse ein") {
		t.Errorf("got %q", r.lastSent(t).form["text"])
	}
	r2 := setUpChat(t)
	for cmd, want := range map[string]string{
		"/reminders": "Deine Erinnerungen", "/settings": "Einstellungen", "/pause": "pausieren",
	} {
		r2.say(t, 1, priv, "de", cmd)
		if !strings.Contains(r2.lastSent(t).form["text"], want) {
			t.Errorf("%s: got %q", cmd, r2.lastSent(t).form["text"])
		}
	}
}

func TestGroupsIgnoreReminderCommandsUntilM4(t *testing.T) {
	r, _ := newWizardRig(t)
	before := len(r.tg.callsOf("sendMessage"))
	r.say(t, -100, group, "de", "/reminders")
	if len(r.tg.callsOf("sendMessage")) != before {
		t.Error("group settings come with M4")
	}
}

func TestNewScheduleIsReportedToThePlanner(t *testing.T) {
	var keys []string
	r, _ := newWizardRigOpts(t, func(o *Options) {
		o.OnNewSchedule = func(_ context.Context, key string) { keys = append(keys, key) }
	})
	runSetup(t, r)
	if len(keys) != 1 || !strings.HasPrefix(keys[0], "aha:") {
		t.Errorf("planner calls = %v", keys)
	}
}

// German command names work like the English ones (the German menu shows them).
func TestGermanCommandNamesWork(t *testing.T) {
	r := setUpChat(t)
	for cmd, want := range map[string]string{
		"/erinnerungen": "Deine Erinnerungen", "/einstellungen": "Einstellungen", "/pause": "pausieren",
		"/menue": "Tonnen-Ticker · Trammplatz 2", "/naechste": "nächsten Abholungen", "/woche": "7 Tage",
		"/tonnen": "Tonnen", "/hilfe": "Befehle", "/adresse": "Postleitzahl",
		// the English names still work in a German chat
		"/reminders": "Deine Erinnerungen", "/help": "Befehle",
	} {
		r.say(t, 1, priv, "de", cmd)
		if got := r.lastSent(t).form["text"]; !strings.Contains(got, want) {
			t.Errorf("%s: got %q, want it to contain %q", cmd, got, want)
		}
	}
	r.press(t, 1, priv, "pause:inf")
	r.say(t, 1, priv, "de", "/fortsetzen")
	if chat, _, _ := r.st.GetChat(context.Background(), 1); chat.PausedUntil != 0 {
		t.Errorf("/fortsetzen did not resume: %d", chat.PausedUntil)
	}
	// With the bot's name, as in groups (the library learns it from getMe).
	r.bot.checkConnection(context.Background())
	r.say(t, -100, group, "de", "/hilfe@TonnenTickerBot")
	if got := r.lastSent(t).form["text"]; !strings.Contains(got, "Befehle") {
		t.Errorf("/hilfe@bot: %q", got)
	}
}

// PLAN.md §4.1: every command must also be reachable with buttons, starting at the home menu.
func TestEveryCommandIsReachableFromTheMenu(t *testing.T) {
	r := setUpChat(t)
	has := func(where string, buttons ...string) {
		t.Helper()
		kb := r.lastEdit(t).form["reply_markup"]
		for _, b := range buttons {
			if !strings.Contains(kb, `"`+b+`"`) {
				t.Errorf("%s lacks the button %s:\n%s", where, b, kb)
			}
		}
	}
	r.say(t, 1, priv, "de", "/menue")
	home := r.lastSent(t).form["reply_markup"]
	// /next and /week are one step further, on the dates screen; /resume shows up while paused.
	for _, b := range []string{"m:dates:date", "m:rem", "m:bins", "m:addr", "m:pause", "m:settings", "m:help"} {
		if !strings.Contains(home, `"`+b+`"`) {
			t.Errorf("the home menu lacks %s:\n%s", b, home)
		}
	}
	r.press(t, 1, priv, "m:dates:date")
	has("the dates screen", "m:next", "m:week", "m:dates:bin")
	r.press(t, 1, priv, "m:next")
	r.expectEdit(t, "next", "nächsten Abholungen")
	has("/next", "m:dates:date", "m:home")
	r.press(t, 1, priv, "m:week")
	r.expectEdit(t, "week", "7 Tage")
	r.press(t, 1, priv, "m:help")
	r.expectEdit(t, "help", "Befehle")
	has("help", "m:home")

	// Pause and resume: in the reminders list and in the home menu.
	r.press(t, 1, priv, "m:rem")
	has("the reminders list", "m:pause")
	r.press(t, 1, priv, "m:pause")
	r.press(t, 1, priv, "pause:1w")
	has("the paused home menu", "pause:resume")
	r.press(t, 1, priv, "m:rem")
	r.expectEdit(t, "paused reminders", "Pausiert bis")
	has("the paused reminders list", "pause:resume")
	r.press(t, 1, priv, "pause:resume")
	if chat, _, _ := r.st.GetChat(context.Background(), 1); chat.PausedUntil != 0 {
		t.Error("the resume button did not resume")
	}
}
