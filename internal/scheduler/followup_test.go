package scheduler

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/store"
)

// newAutoEnv is newEnv with an outbox that "sends" at once, like the real sender does.
func newAutoEnv(t *testing.T) (*env, time.Time) {
	t.Helper()
	e, slot := newEnv(t, -1, 18*60)
	e.out.auto = true
	return e, at(14, slot/60, slot%60)
}

func (e *env) notice(t *testing.T) store.Notice {
	t.Helper()
	n, _, err := e.st.GetNotice(context.Background(), 1, "2030-01-15")
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestReminderHasButtonsAndPlansAFollowUp(t *testing.T) {
	e, slotAt := newAutoEnv(t)
	s := e.scheduler()
	e.step(t, s, at(14, 12, 0))
	e.step(t, s, slotAt)
	if len(e.out.sent) != 1 {
		t.Fatalf("%d messages", len(e.out.sent))
	}
	m := e.out.sent[0].Params.ReplyMarkup
	if m == nil || !strings.Contains(strings.ReplaceAll(toJSON(m), " ", ""), "d:ok:20300115") {
		t.Errorf("the reminder has no Rausgestellt button: %s", toJSON(m))
	}
	n := e.notice(t)
	if n.ActiveMsgID != 1 || n.NextNagAt != slotAt.Add(time.Hour).Unix() {
		t.Errorf("notice = %+v, want active message 1 and a follow-up one hour after %v", n, slotAt)
	}
}

// Default settings: every 60 minutes until 22:00. The reminder goes out at the slot (e.g. 18:52),
// so there are follow-ups at +1h, +2h, +3h, and the one at +4h would be after 22:00.
func TestFollowUpsEveryIntervalUntilTheCutOffAndOnlyTheNewestHasButtons(t *testing.T) {
	e, slotAt := newAutoEnv(t)
	s := e.scheduler()
	e.step(t, s, at(14, 12, 0))
	e.step(t, s, slotAt)

	for i := 1; i <= 5; i++ {
		e.step(t, s, slotAt.Add(time.Duration(i)*time.Hour))
	}
	texts := e.out.texts()
	followUps := 0
	for _, x := range texts {
		if strings.Contains(x, "Nochmal zur Erinnerung") {
			followUps++
		}
	}
	want := 0
	for h := 1; h <= 4; h++ {
		next := slotAt.Add(time.Duration(h) * time.Hour)
		if next.Hour()*60+next.Minute() <= 22*60 && next.Day() == slotAt.Day() {
			want++
		}
	}
	if followUps != want || want == 0 {
		t.Fatalf("%d follow-ups, want %d (messages: %q)", followUps, want, texts)
	}
	// Every older message lost its buttons; the newest keeps them.
	if len(e.stripped) != followUps {
		t.Errorf("stripped %v, want %d older messages", e.stripped, followUps)
	}
	if n := e.notice(t); n.ActiveMsgID != followUps+1 || n.NextNagAt != 0 || n.NagCount != followUps {
		t.Errorf("notice = %+v", n)
	}
}

func TestDoneStopsFollowUps(t *testing.T) {
	e, slotAt := newAutoEnv(t)
	s := e.scheduler()
	e.step(t, s, at(14, 12, 0))
	e.step(t, s, slotAt)
	if _, _, err := e.st.MarkDone(context.Background(), 1, "2030-01-15", 7, "", slotAt.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	e.step(t, s, slotAt.Add(time.Hour))
	e.step(t, s, slotAt.Add(2*time.Hour))
	if n := len(e.out.texts()); n != 1 {
		t.Fatalf("%d messages after Done, want only the first reminder", n)
	}
}

func TestSnoozeSendsExactlyOneHourLaterAndKeepsGoing(t *testing.T) {
	e, slotAt := newAutoEnv(t)
	s := e.scheduler()
	e.step(t, s, at(14, 12, 0))
	e.step(t, s, slotAt)
	// Pressed 5 minutes after the reminder: snooze for one hour. That replaces the regular follow-up.
	pressed := slotAt.Add(5 * time.Minute)
	if ok, err := e.st.Snooze(context.Background(), 1, "2030-01-15", 1, pressed.Add(time.Hour)); !ok || err != nil {
		t.Fatalf("snooze: %v %v", ok, err)
	}
	e.step(t, s, pressed.Add(59*time.Minute))
	if n := len(e.out.texts()); n != 1 {
		t.Fatalf("a snoozed reminder came %d messages in, too early", n)
	}
	e.step(t, s, pressed.Add(time.Hour))
	if n := len(e.out.texts()); n != 2 || !strings.Contains(e.out.texts()[1], "Nochmal zur Erinnerung") {
		t.Fatalf("messages = %q", e.out.texts())
	}
	// And the regular follow-ups continue one interval after the snoozed message.
	if n := e.notice(t); n.NextNagAt != pressed.Add(2*time.Hour).Unix() {
		t.Errorf("next follow-up = %v, want %v", time.Unix(n.NextNagAt, 0), pressed.Add(2*time.Hour))
	}
}

func TestFollowUpsCanBeSwitchedOffAndRespectTheCutOff(t *testing.T) {
	// Switched off: only the reminder, no follow-up planned.
	e, slotAt := newAutoEnv(t)
	if err := e.st.SetNagSettings(context.Background(), 1, 0, 22*60, true); err != nil {
		t.Fatal(err)
	}
	s := e.scheduler()
	e.step(t, s, at(14, 12, 0))
	e.step(t, s, slotAt)
	if n := e.notice(t); n.NextNagAt != 0 {
		t.Errorf("interval 0 must plan no follow-up: %+v", n)
	}
	// Cut-off right after the reminder: no follow-up either.
	e2, slot2 := newAutoEnv(t)
	cut := slot2.Hour()*60 + slot2.Minute() + 30
	if err := e2.st.SetNagSettings(context.Background(), 1, 60, cut, true); err != nil {
		t.Fatal(err)
	}
	s2 := e2.scheduler()
	e2.step(t, s2, at(14, 12, 0))
	e2.step(t, s2, slot2)
	if n := e2.notice(t); n.NextNagAt != 0 {
		t.Errorf("a follow-up after the cut-off was planned: %+v", n)
	}
}

func TestMorningReminderGetsNoRegularFollowUps(t *testing.T) {
	e, slot := newEnv(t, 0, 6*60)
	e.out.auto = true
	s := e.scheduler()
	e.step(t, s, at(15, 5, 0))
	e.step(t, s, at(15, slot/60, slot%60))
	n, _, _ := e.st.GetNotice(context.Background(), 1, "2030-01-15")
	if n.ActiveMsgID == 0 || n.NextNagAt != 0 {
		t.Errorf("a pickup-day reminder has buttons but no regular follow-ups: %+v", n)
	}
}

func TestPausedOrLateFollowUpsAreDropped(t *testing.T) {
	// Paused chat: the pending follow-up is cleared, nothing is sent.
	e, slotAt := newAutoEnv(t)
	s := e.scheduler()
	e.step(t, s, at(14, 12, 0))
	e.step(t, s, slotAt)
	if err := e.st.SetPause(context.Background(), 1, at(20, 0, 0).Unix()); err != nil {
		t.Fatal(err)
	}
	e.step(t, s, slotAt.Add(time.Hour))
	if n := len(e.out.texts()); n != 1 || e.notice(t).NextNagAt != 0 {
		t.Errorf("paused: %d messages, notice %+v", n, e.notice(t))
	}
	// Overdue after 09:00 on the pickup day (the bot was down all night).
	e2, slot2 := newAutoEnv(t)
	s2 := e2.scheduler()
	e2.step(t, s2, at(14, 12, 0))
	e2.step(t, s2, slot2)
	e2.step(t, e2.scheduler(), at(15, 10, 0))
	if n := len(e2.out.texts()); n != 1 || e2.notice(t).NextNagAt != 0 {
		t.Errorf("late: %d messages, notice %+v", n, e2.notice(t))
	}
}

func TestFollowUpCancelledAtShutdownComesBackAfterRestart(t *testing.T) {
	e, slotAt := newAutoEnv(t)
	s := e.scheduler()
	e.step(t, s, at(14, 12, 0))
	e.step(t, s, slotAt)
	e.out.auto = false // from now on messages stay in the queue
	due := slotAt.Add(time.Hour)
	e.step(t, s, due)
	if len(e.out.sent) != 2 {
		t.Fatalf("%d messages queued", len(e.out.sent))
	}
	// Claimed: a second step must not queue it again.
	e.step(t, s, due.Add(time.Minute))
	if len(e.out.sent) != 2 {
		t.Fatalf("the follow-up was queued twice")
	}
	// The queue is stopped before it went out.
	e.out.sent[1].OnDone(sender_stopped())
	e.out.auto = true
	e.step(t, e.scheduler(), due.Add(5*time.Minute))
	if n := len(e.out.sent); n != 3 || !strings.Contains(e.out.texts()[2], "Nochmal zur Erinnerung") {
		t.Fatalf("after restart %d messages: %q", n, e.out.texts())
	}
}

func TestSkipAfterDoneSuppressesTheMorningReminder(t *testing.T) {
	e, slotAt := newAutoEnv(t)
	// A second reminder on the pickup morning.
	if _, err := e.st.AddReminder(context.Background(), store.Reminder{ChatID: 1, DayOffset: 0, WindowStartMin: 6 * 60}); err != nil {
		t.Fatal(err)
	}
	s := e.scheduler()
	e.step(t, s, at(14, 12, 0))
	e.step(t, s, slotAt)
	e.st.MarkDone(context.Background(), 1, "2030-01-15", 7, "", slotAt.Add(time.Minute))
	e.step(t, s, at(15, 7, 30))
	if n := len(e.out.texts()); n != 1 {
		t.Errorf("%d messages: the morning reminder must be skipped after Done", n)
	}
}
