package store

import (
	"context"
	"testing"
	"time"
)

func TestCopyTokenIsSingleUseOwnerOnlyAndExpires(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	newChat(t, s, 5)
	now := time.Date(2030, 1, 14, 10, 0, 0, 0, time.UTC)

	tok, err := s.CreateCopyToken(ctx, 5, now)
	if err != nil || len(tok) != 22 {
		t.Fatalf("token %q err %v (want 22 characters)", tok, err)
	}
	if len("copy_"+tok) > 64 {
		t.Error("the start parameter would be too long for Telegram")
	}
	// Somebody else can't use it, and trying doesn't burn it.
	if _, ok, _ := s.ConsumeCopyToken(ctx, tok, 6, now); ok {
		t.Error("a different person used the token")
	}
	if src, ok, err := s.ConsumeCopyToken(ctx, tok, 5, now.Add(59*time.Minute)); !ok || err != nil || src != 5 {
		t.Fatalf("owner within an hour: %d %v %v", src, ok, err)
	}
	if _, ok, _ := s.ConsumeCopyToken(ctx, tok, 5, now); ok {
		t.Error("token used twice")
	}
	// Expired.
	tok2, _ := s.CreateCopyToken(ctx, 5, now)
	if _, ok, _ := s.ConsumeCopyToken(ctx, tok2, 5, now.Add(61*time.Minute)); ok {
		t.Error("an expired token worked")
	}
	if _, ok, _ := s.ConsumeCopyToken(ctx, "nonsense", 5, now); ok {
		t.Error("an unknown token worked")
	}
}

func TestCopySettingsGivesTheGroupTheSameSetup(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	e := seedOneChat(t, s) // chat 1: address, bins, a reminder
	if err := s.SetNagSettings(ctx, 1, 30, 1380, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertChat(ctx, -200, "supergroup", "en", "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
	// The group had a different setup before: it must be replaced.
	if err := s.SavePickups(ctx, AddressRow{Key: "aha:old", Provider: "aha", ParamsJSON: "{}", City: "X"}, nil, time.Hour); err != nil {
		t.Fatal(err)
	}
	s.SaveSetup(ctx, SetupResult{ChatID: -200, ZIP: "99999", AreaID: "x", AddressLabel: "old", TypesMask: 2,
		Sources: []SourceRow{{AddressKey: "aha:old", TypesMask: 2}}})
	s.AddReminder(ctx, Reminder{ChatID: -200, DayOffset: 0, WindowStartMin: 300})

	if err := s.CopySettings(ctx, 1, -200); err != nil {
		t.Fatal(err)
	}
	g, _, _ := s.GetChat(ctx, -200)
	if !g.SetupDone || g.ZIP != "30159" || g.AreaID != "hannover" || g.AddressLabel != "x" || g.TypesMask != 1 ||
		g.Lang != "de" || g.NagIntervalMin != 30 || g.NagUntilMin != 1380 || g.SkipAfterDone {
		t.Errorf("group = %+v", g)
	}
	rems, _ := s.ListReminders(ctx, -200)
	if len(rems) != 1 || rems[0].DayOffset != -1 || rems[0].WindowStartMin != 18*60 || rems[0].SendMin != Slot(-200, -1, 18*60) {
		t.Errorf("reminders = %+v (the old one must be gone, the slot is the group's own)", rems)
	}
	due, err := s.DueReminders(ctx, e.today, 0, 24*60-1, time.Unix(1, 0))
	if err != nil {
		t.Fatal(err)
	}
	groupDue := 0
	for _, d := range due {
		if d.ChatID == -200 {
			groupDue++
		}
	}
	if groupDue == 0 {
		t.Error("the group should get the reminder for the copied address")
	}
	// The source is untouched.
	if src, _, _ := s.GetChat(ctx, 1); src.NagIntervalMin != 30 || !src.SetupDone {
		t.Errorf("source = %+v", src)
	}
	// Copying from a chat that is not set up fails clearly.
	newChat(t, s, 77)
	if err := s.CopySettings(ctx, 77, -200); err != ErrNotSetUp {
		t.Errorf("err = %v, want ErrNotSetUp", err)
	}
}
