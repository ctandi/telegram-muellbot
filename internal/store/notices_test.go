package store

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestNoticeLifecycle(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	newChat(t, s, 1)
	day := "2030-01-15"
	now := time.Date(2030, 1, 14, 18, 30, 0, 0, time.UTC)

	if _, ok, _ := s.GetNotice(ctx, 1, day); ok {
		t.Fatal("a notice exists before any reminder was sent")
	}
	// First reminder: becomes the active message, a follow-up is planned.
	prev, err := s.NoticeSent(ctx, 1, day, 100, now.Add(time.Hour), false)
	if err != nil || prev != 0 {
		t.Fatalf("first NoticeSent: prev %d err %v", prev, err)
	}
	n, ok, _ := s.GetNotice(ctx, 1, day)
	if !ok || n.ActiveMsgID != 100 || n.NextNagAt != now.Add(time.Hour).Unix() || n.NagCount != 0 {
		t.Fatalf("notice = %+v", n)
	}
	// Follow-up: the old message must lose its buttons, the count goes up.
	prev, err = s.NoticeSent(ctx, 1, day, 101, now.Add(2*time.Hour), true)
	if err != nil || prev != 100 {
		t.Fatalf("follow-up: prev %d err %v, want 100", prev, err)
	}
	if n, _, _ = s.GetNotice(ctx, 1, day); n.ActiveMsgID != 101 || n.NagCount != 1 {
		t.Fatalf("notice = %+v", n)
	}
	// The same message again (a retry) does not ask to strip it.
	if prev, _ = s.NoticeSent(ctx, 1, day, 101, time.Time{}, false); prev != 0 {
		t.Errorf("prev = %d for the same message", prev)
	}
	if n, _, _ = s.GetNotice(ctx, 1, day); n.NextNagAt != 0 {
		t.Errorf("a zero time must clear the follow-up: %+v", n)
	}
}

func TestDoneStopsFollowUpsAndIsIdempotent(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	newChat(t, s, 1)
	day := "2030-01-15"
	now := time.Date(2030, 1, 14, 19, 42, 0, 0, time.UTC)
	s.NoticeSent(ctx, 1, day, 100, now.Add(time.Hour), false)

	already, active, err := s.MarkDone(ctx, 1, day, 7, "Anna", now)
	if err != nil || already || active != 100 {
		t.Fatalf("MarkDone: already %v active %d err %v", already, active, err)
	}
	n, _, _ := s.GetNotice(ctx, 1, day)
	if !n.Done() || n.DoneByName != "Anna" || n.NextNagAt != 0 {
		t.Fatalf("notice = %+v", n)
	}
	// Second press: nothing changes.
	already, _, _ = s.MarkDone(ctx, 1, day, 8, "Ben", now.Add(time.Minute))
	if !already {
		t.Error("the second press must say 'already done'")
	}
	if n, _, _ = s.GetNotice(ctx, 1, day); n.DoneByName != "Anna" {
		t.Errorf("the first person must stay: %+v", n)
	}
	// A message sent after Done (a race) must not plan a follow-up again.
	s.NoticeSent(ctx, 1, day, 102, now.Add(time.Hour), true)
	if n, _, _ = s.GetNotice(ctx, 1, day); n.NextNagAt != 0 {
		t.Errorf("done must win over a late follow-up: %+v", n)
	}
	// Done works even if no reminder was sent yet (the row is created).
	if already, _, err := s.MarkDone(ctx, 1, "2030-02-01", 7, "", now); err != nil || already {
		t.Errorf("done without notice: %v %v", already, err)
	}
}

func TestSnoozeOnlyForTheActiveMessage(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	newChat(t, s, 1)
	day := "2030-01-15"
	now := time.Date(2030, 1, 14, 19, 42, 0, 0, time.UTC)
	s.NoticeSent(ctx, 1, day, 100, time.Time{}, false)
	s.NoticeSent(ctx, 1, day, 101, time.Time{}, true)

	if ok, _ := s.Snooze(ctx, 1, day, 100, now.Add(time.Hour)); ok {
		t.Error("an older message must not be snoozable")
	}
	if ok, err := s.Snooze(ctx, 1, day, 101, now.Add(time.Hour)); !ok || err != nil {
		t.Fatalf("snooze of the active message: %v %v", ok, err)
	}
	n, _, _ := s.GetNotice(ctx, 1, day)
	if n.NextNagAt != now.Add(time.Hour).Unix() || n.SnoozeCount != 1 {
		t.Errorf("notice = %+v", n)
	}
	s.MarkDone(ctx, 1, day, 7, "", now)
	if ok, _ := s.Snooze(ctx, 1, day, 101, now.Add(time.Hour)); ok {
		t.Error("nothing to snooze after done")
	}
}

func TestDueNagsClaimRestoreAndClear(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	newChat(t, s, 1)
	newChat(t, s, 2)
	now := time.Date(2030, 1, 14, 20, 0, 0, 0, time.UTC)
	s.NoticeSent(ctx, 1, "2030-01-15", 100, now.Add(-time.Minute), false) // due
	s.NoticeSent(ctx, 2, "2030-01-15", 200, now.Add(time.Hour), false)    // not yet

	due, err := s.DueNags(ctx, now, 10)
	if err != nil || len(due) != 1 || due[0].ChatID != 1 || due[0].Lang != "de" {
		t.Fatalf("due = %+v err %v", due, err)
	}
	d := due[0]
	// Claim: only once, and only with the expected time.
	if ok, _ := s.ClaimNag(ctx, d.ChatID, d.PickupDay, d.NextNagAt+1); ok {
		t.Error("claimed with the wrong time")
	}
	if ok, err := s.ClaimNag(ctx, d.ChatID, d.PickupDay, d.NextNagAt); !ok || err != nil {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if ok, _ := s.ClaimNag(ctx, d.ChatID, d.PickupDay, d.NextNagAt); ok {
		t.Error("the same follow-up was claimed twice")
	}
	if due, _ = s.DueNags(ctx, now, 10); len(due) != 0 {
		t.Errorf("a claimed follow-up is still due: %+v", due)
	}
	// The queue was stopped: put it back.
	if err := s.RestoreNag(ctx, d.ChatID, d.PickupDay, d.NextNagAt); err != nil {
		t.Fatal(err)
	}
	if due, _ = s.DueNags(ctx, now, 10); len(due) != 1 {
		t.Errorf("a restored follow-up must be due again: %+v", due)
	}
	// Done between due and claim: the claim fails.
	s.MarkDone(ctx, 1, "2030-01-15", 7, "", now)
	if ok, _ := s.ClaimNag(ctx, 1, "2030-01-15", d.NextNagAt); ok {
		t.Error("claimed a follow-up of a done pickup")
	}
	s.ClearNag(ctx, 2, "2030-01-15")
	if n, _, _ := s.GetNotice(ctx, 2, "2030-01-15"); n.NextNagAt != 0 {
		t.Error("ClearNag did not clear")
	}
}

func TestDueRemindersSkipDonePickupsWhenSettingIsOn(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	e := seedOneChat(t, s)
	due := func() int {
		d, err := s.DueReminders(ctx, e.today, 0, 24*60-1, time.Unix(1, 0))
		if err != nil {
			t.Fatal(err)
		}
		return len(d)
	}
	if due() == 0 {
		t.Fatal("setup: the reminder should be due")
	}
	s.MarkDone(ctx, 1, e.pickupDay, 7, "", time.Now())
	if n := due(); n != 0 {
		t.Errorf("%d reminders due although the pickup is done and skip_after_done is on", n)
	}
	if err := s.SetNagSettings(ctx, 1, 60, 1320, false); err != nil { // skip_after_done off
		t.Fatal(err)
	}
	if n := due(); n == 0 {
		t.Error("with skip_after_done off the reminder must still be due")
	}
	if !strings.Contains(dueRemindersSQL, "pickup_notices") {
		t.Error("the due query lost its done filter")
	}
}

type oneChat struct{ today, pickupDay string }

// seedOneChat: chat 1 with a reminder on the day before the pickup of 2030-01-15 (day offset -1).
func seedOneChat(t *testing.T, s *Store) oneChat {
	t.Helper()
	ctx := context.Background()
	newChat(t, s, 1)
	if err := s.SavePickups(ctx, AddressRow{Key: "aha:x:1", Provider: "aha", ParamsJSON: "{}", City: "Hannover"},
		[]PickupRow{{Day: "2030-01-15", TypeBit: 1, RawLabel: "Restmüll"}}, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSetup(ctx, SetupResult{ChatID: 1, ZIP: "30159", AreaID: "hannover", AddressLabel: "x", TypesMask: 1,
		Sources: []SourceRow{{AddressKey: "aha:x:1", TypesMask: 1}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddReminder(ctx, Reminder{ChatID: 1, DayOffset: -1, WindowStartMin: 18 * 60}); err != nil {
		t.Fatal(err)
	}
	return oneChat{today: "2030-01-14", pickupDay: "2030-01-15"}
}
