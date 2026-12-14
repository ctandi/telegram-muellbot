package store

import (
	"context"
	"testing"
	"time"
)

func TestSlotIsStableAndInsideTheWindow(t *testing.T) {
	for chat := int64(-5); chat < 500; chat++ {
		for _, w := range []int{300, 900, 1080, 1320} {
			s := Slot(chat, -1, w)
			if s < w || s >= w+60 {
				t.Fatalf("Slot(%d, -1, %d) = %d outside the window", chat, w, s)
			}
			if s != Slot(chat, -1, w) {
				t.Fatal("the slot must be the same every time")
			}
		}
	}
}

// 10,000 chats in the same window must not pile up in a few minutes (PLAN.md §5.7: no minute above 3 %).
func TestSlotsSpreadEvenly(t *testing.T) {
	counts := make([]int, 60)
	const n = 10000
	for chat := int64(1); chat <= n; chat++ {
		counts[Slot(100000000+chat*7, -1, 900)-900]++
	}
	for m, c := range counts {
		if float64(c) > 0.03*n {
			t.Errorf("minute %d has %d of %d reminders (%.1f%%), want at most 3%%", m, c, n, 100*float64(c)/n)
		}
	}
}

func TestReminderLifecycle(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	newChat(t, s, 1)
	id, err := s.AddReminder(ctx, Reminder{ChatID: 1, DayOffset: -1, WindowStartMin: 900})
	if err != nil {
		t.Fatal(err)
	}
	// Same day and window again: no duplicate, the bins are replaced.
	id2, err := s.AddReminder(ctx, Reminder{ChatID: 1, DayOffset: -1, WindowStartMin: 900, TypesMask: 3})
	if err != nil || id2 != id {
		t.Fatalf("duplicate window created a second reminder: %d vs %d (%v)", id2, id, err)
	}
	list, _ := s.ListReminders(ctx, 1)
	if len(list) != 1 || list[0].TypesMask != 3 || list[0].SendMin != Slot(1, -1, 900) {
		t.Fatalf("list = %+v", list)
	}
	for i := 0; i < MaxRemindersPerChat-1; i++ {
		if _, err := s.AddReminder(ctx, Reminder{ChatID: 1, DayOffset: 0, WindowStartMin: 300 + 60*i}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.AddReminder(ctx, Reminder{ChatID: 1, DayOffset: 0, WindowStartMin: 780}); err != ErrTooManyReminders {
		t.Fatalf("6th reminder: %v, want ErrTooManyReminders", err)
	}
	// Edit: move the first one to a window that exists already: merged, count drops.
	if err := s.ReplaceReminder(ctx, 1, id, Reminder{DayOffset: 0, WindowStartMin: 300, TypesMask: 1}); err != nil {
		t.Fatal(err)
	}
	list, _ = s.ListReminders(ctx, 1)
	if len(list) != MaxRemindersPerChat-1 {
		t.Fatalf("after merge %d reminders, want %d", len(list), MaxRemindersPerChat-1)
	}
	// Another chat's reminders can't be deleted.
	newChat(t, s, 2)
	if ok, _ := s.DeleteReminder(ctx, 2, list[0].ID); ok {
		t.Error("deleted a reminder of another chat")
	}
	if ok, _ := s.DeleteReminder(ctx, 1, list[0].ID); !ok {
		t.Error("could not delete own reminder")
	}
}

func TestDueRemindersAndLog(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	newChat(t, s, 1)
	addr := AddressRow{Key: "aha:x", Provider: "aha", ParamsJSON: "{}", City: "Hannover"}
	// Pickup on Tuesday 2030-01-15: residual (1) and paper (4).
	if err := s.SavePickups(ctx, addr, []PickupRow{
		{Day: "2030-01-15", TypeBit: 1, RawLabel: "Restabfall"}, {Day: "2030-01-15", TypeBit: 4, RawLabel: "Papier"},
	}, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSetup(ctx, SetupResult{ChatID: 1, TypesMask: 255, Sources: []SourceRow{{AddressKey: addr.Key, TypesMask: 255}}}); err != nil {
		t.Fatal(err)
	}
	id, _ := s.AddReminder(ctx, Reminder{ChatID: 1, DayOffset: -1, WindowStartMin: 900})
	slot := Slot(1, -1, 900)
	now := time.Date(2030, 1, 14, 15, 30, 0, 0, time.UTC)

	// Monday's reminder fires Monday at its slot and announces Tuesday's pickup.
	due, err := s.DueReminders(ctx, "2030-01-14", slot, slot, now)
	if err != nil || len(due) != 2 || due[0].PickupDay != "2030-01-15" || due[0].ReminderID != id {
		t.Fatalf("due = %+v err %v", due, err)
	}
	// Not due outside its minute range, and not on a day without pickup.
	if d, _ := s.DueReminders(ctx, "2030-01-14", slot+1, slot+5, now); len(d) != 0 {
		t.Error("due outside its minute")
	}
	if d, _ := s.DueReminders(ctx, "2030-01-16", slot, slot, now); len(d) != 0 {
		t.Error("due on a day without pickup")
	}
	// Once logged, never again.
	if err := s.LogReminders(ctx, []LogEntry{{ReminderID: id, PickupDay: "2030-01-15"}}, now); err != nil {
		t.Fatal(err)
	}
	if d, _ := s.DueReminders(ctx, "2030-01-14", slot, slot, now); len(d) != 0 {
		t.Error("a logged reminder is due again")
	}
	// Logging twice is harmless.
	if err := s.LogReminders(ctx, []LogEntry{{ReminderID: id, PickupDay: "2030-01-15"}}, now); err != nil {
		t.Fatal(err)
	}
}

func TestDueRemindersRespectMasksPauseAndActive(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	newChat(t, s, 1)
	addr := AddressRow{Key: "aha:x", Provider: "aha", ParamsJSON: "{}", City: "H"}
	s.SavePickups(ctx, addr, []PickupRow{{Day: "2030-01-15", TypeBit: 1, RawLabel: "R"}, {Day: "2030-01-15", TypeBit: 4, RawLabel: "P"}}, time.Hour)
	s.SaveSetup(ctx, SetupResult{ChatID: 1, TypesMask: 1 | 4, Sources: []SourceRow{{AddressKey: addr.Key, TypesMask: 255}}})
	s.AddReminder(ctx, Reminder{ChatID: 1, DayOffset: -1, WindowStartMin: 900, TypesMask: 4}) // paper only
	slot := Slot(1, -1, 900)
	now := time.Date(2030, 1, 14, 15, 30, 0, 0, time.UTC)

	due, _ := s.DueReminders(ctx, "2030-01-14", slot, slot, now)
	if len(due) != 1 || due[0].TypeBit != 4 {
		t.Fatalf("reminder bin filter: %+v", due)
	}
	// The chat switched paper off: nothing left to announce.
	s.SetTypesMask(ctx, 1, 1)
	if d, _ := s.DueReminders(ctx, "2030-01-14", slot, slot, now); len(d) != 0 {
		t.Errorf("chat mask ignored: %+v", d)
	}
	s.SetTypesMask(ctx, 1, 1|4)
	// Paused until after now: nothing; after the pause: again.
	s.SetPause(ctx, 1, now.Add(time.Hour).Unix())
	if d, _ := s.DueReminders(ctx, "2030-01-14", slot, slot, now); len(d) != 0 {
		t.Error("paused chat got a reminder")
	}
	if d, _ := s.DueReminders(ctx, "2030-01-14", slot, slot, now.Add(2*time.Hour)); len(d) != 1 {
		t.Error("the pause should be over")
	}
	s.SetPause(ctx, 1, 0)
	// Deactivated chats get nothing, and writing to the bot reactivates them.
	s.DeactivateChat(ctx, 1)
	if d, _ := s.DueReminders(ctx, "2030-01-14", slot, slot, now); len(d) != 0 {
		t.Error("inactive chat got a reminder")
	}
	s.UpsertChat(ctx, 1, "private", "de", "Europe/Berlin")
	if d, _ := s.DueReminders(ctx, "2030-01-14", slot, slot, now); len(d) != 1 {
		t.Error("a chat that writes again should be active again")
	}
}
