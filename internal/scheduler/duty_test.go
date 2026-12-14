package scheduler

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/store"
	"github.com/ctandi/telegram-muellbot/internal/waste"
)

// groupEnv is a group with pickups on Tue 15.01., Fri 18.01. and Tue 22.01., a reminder the evening
// before each, and three people in the rotation.
func groupEnv(t *testing.T, names ...string) (*env, time.Duration) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "g.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	const g = int64(-200)
	if _, err := st.UpsertChat(ctx, g, "supergroup", "de", "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
	var rows []store.PickupRow
	for _, d := range []string{"2030-01-15", "2030-01-18", "2030-01-22"} {
		rows = append(rows, store.PickupRow{Day: d, TypeBit: waste.Residual.Bit(), RawLabel: "Restmüll"})
	}
	if err := st.SavePickups(ctx, store.AddressRow{Key: "aha:g:1", Provider: "aha", ParamsJSON: "{}", City: "Hannover"}, rows, 30*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSetup(ctx, store.SetupResult{ChatID: g, ZIP: "30159", AreaID: "hannover", AddressLabel: "x", TypesMask: waste.Residual.Bit(),
		Sources: []store.SourceRow{{AddressKey: "aha:g:1", TypesMask: waste.Residual.Bit()}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddReminder(ctx, store.Reminder{ChatID: g, DayOffset: -1, WindowStartMin: 18 * 60}); err != nil {
		t.Fatal(err)
	}
	for i, n := range names {
		if _, err := st.RotationJoin(ctx, g, int64(i+1)*11, n); err != nil {
			t.Fatal(err)
		}
	}
	e := &env{st: st, out: &outbox{auto: true}}
	e.out.now = &e.now
	slot := store.Slot(g, -1, 18*60)
	return e, time.Duration(slot) * time.Minute
}

func TestEachPickupNamesTheNextPersonInTheRotation(t *testing.T) {
	e, slot := groupEnv(t, "Anna", "Ben <b>&", "Carla")
	s := e.scheduler()
	e.step(t, s, at(13, 12, 0))
	for _, day := range []int{14, 17, 21} { // the evening before each pickup
		e.step(t, s, at(day, 0, 0).Add(slot))
	}
	sent := e.out.sent
	if len(sent) != 3 {
		t.Fatalf("%d reminders, want 3", len(sent))
	}
	wants := []string{`tg://user?id=11">Anna</a>`, `tg://user?id=22">Ben &lt;b&gt;&amp;</a>`, `tg://user?id=33">Carla</a>`}
	for i, m := range sent {
		if string(m.Params.ParseMode) != "HTML" {
			t.Errorf("reminder %d is not sent as HTML", i)
		}
		if !strings.Contains(m.Params.Text, wants[i]) || !strings.Contains(m.Params.Text, "Dran ist") {
			t.Errorf("reminder %d = %q, want it to name %s", i, m.Params.Text, wants[i])
		}
		if strings.Contains(m.Params.Text, "<b>") {
			t.Errorf("reminder %d: the name became markup: %q", i, m.Params.Text)
		}
		if m.Params.ReplyMarkup == nil {
			t.Errorf("reminder %d lost its buttons", i)
		}
	}
}

// The follow-up names the same person as the first reminder, even though the rotation has moved on.
func TestFollowUpNamesThePersonOfTheFirstReminder(t *testing.T) {
	e, slot := groupEnv(t, "Anna", "Ben")
	s := e.scheduler()
	e.step(t, s, at(13, 12, 0))
	first := at(14, 0, 0).Add(slot)
	e.step(t, s, first)
	e.step(t, s, first.Add(time.Hour))
	if len(e.out.sent) != 2 {
		t.Fatalf("%d messages, want reminder and follow-up", len(e.out.sent))
	}
	if !strings.Contains(e.out.sent[1].Params.Text, "Nochmal") || !strings.Contains(e.out.sent[1].Params.Text, `user?id=11">Anna`) {
		t.Errorf("follow-up = %q", e.out.sent[1].Params.Text)
	}
}

// Somebody who left the rotation is not named any more, and a chat without people has no duty line.
func TestNoDutyLineWithoutPeople(t *testing.T) {
	e, slot := groupEnv(t) // nobody joined
	s := e.scheduler()
	e.step(t, s, at(13, 12, 0))
	e.step(t, s, at(14, 0, 0).Add(slot))
	if len(e.out.sent) != 1 {
		t.Fatalf("%d messages", len(e.out.sent))
	}
	m := e.out.sent[0].Params
	if strings.Contains(m.Text, "Dran ist") || string(m.ParseMode) != "" {
		t.Errorf("a group without a rotation got %q (parse mode %q)", m.Text, m.ParseMode)
	}
}

// Private chats never get a duty line, even if somebody put rows in the rotation table.
func TestPrivateChatsNeverGetADutyLine(t *testing.T) {
	e, slot := newEnv(t, -1, 18*60)
	e.out.auto = true
	if _, err := e.st.RotationJoin(context.Background(), 1, 5, "Anna"); err != nil {
		t.Fatal(err)
	}
	s := e.scheduler()
	e.step(t, s, at(14, 12, 0))
	e.step(t, s, at(14, slot/60, slot%60))
	if len(e.out.sent) != 1 || strings.Contains(e.out.sent[0].Params.Text, "Dran ist") {
		t.Errorf("sent = %v", e.out.texts())
	}
}
