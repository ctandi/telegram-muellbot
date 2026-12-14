package store

import (
	"context"
	"testing"
	"time"
)

// A chat with two services for the paper bin (PLAN.md §3.6): ALBA delivers the residual bin and
// paper, Cederbaum paper only. The same paper day comes from both.
func twoServiceChat(t *testing.T, s *Store, mode func(*SourceRow)) {
	t.Helper()
	ctx := context.Background()
	newChat(t, s, 1)
	if err := s.SavePickups(ctx, AddressRow{Key: "alba_bs:altstadtmarkt|7", Provider: "alba_bs", ParamsJSON: "{}", City: "Braunschweig"},
		[]PickupRow{{Day: "2030-01-15", TypeBit: 1, RawLabel: "Restmüll Abholung"}, {Day: "2030-01-16", TypeBit: 4, RawLabel: "Altpapier Abholung"}, {Day: "2030-01-23", TypeBit: 4, RawLabel: "Altpapier Abholung"}},
		time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := s.SavePickups(ctx, AddressRow{Key: "cederbaum_bs:Altstadtmarkt", Provider: "cederbaum_bs", ParamsJSON: "{}", City: "Braunschweig"},
		[]PickupRow{{Day: "2030-01-16", TypeBit: 4, RawLabel: "Blaue Tonne"}, {Day: "2030-01-18", TypeBit: 4, RawLabel: "Blaue Tonne"}}, time.Hour); err != nil {
		t.Fatal(err)
	}
	alba := SourceRow{AddressKey: "alba_bs:altstadtmarkt|7", TypesMask: 1 | 4}
	ced := SourceRow{AddressKey: "cederbaum_bs:Altstadtmarkt", TypesMask: 4}
	mode(&alba)
	mode(&ced)
	if err := s.SaveSetup(ctx, SetupResult{ChatID: 1, ZIP: "38100", AreaID: "braunschweig", AddressLabel: "x", TypesMask: 5,
		Sources: []SourceRow{alba, ced}}); err != nil {
		t.Fatal(err)
	}
}

func TestSourceModesAreStoredAndCopied(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		set          func(*SourceRow)
		unsure, both bool
	}{
		"single": {func(*SourceRow) {}, false, false},
		"unsure": {func(r *SourceRow) { r.Unsure = true }, true, false},
		"both":   {func(r *SourceRow) { r.Both = true }, false, true},
	} {
		s := openTemp(t)
		twoServiceChat(t, s, tc.set)
		got, err := s.ChatSources(ctx, 1)
		if err != nil || len(got) != 2 {
			t.Fatalf("%s: %v %v", name, got, err)
		}
		for _, r := range got {
			if r.Unsure != tc.unsure || r.Both != tc.both {
				t.Errorf("%s: row %+v", name, r)
			}
		}
		// Copying into a group keeps the mode.
		if _, err := s.UpsertChat(ctx, -9, "supergroup", "de", "Europe/Berlin"); err != nil {
			t.Fatal(err)
		}
		if err := s.CopySettings(ctx, 1, -9); err != nil {
			t.Fatal(err)
		}
		cp, _ := s.ChatSources(ctx, -9)
		if len(cp) != 2 || cp[0].Unsure != tc.unsure || cp[1].Both != tc.both {
			t.Errorf("%s: copy %+v", name, cp)
		}
	}
}

// One line per (day, bin) even with two services, and the line says which services delivered it.
func TestChatPickupsMergesServicesAndReportsThem(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	twoServiceChat(t, s, func(r *SourceRow) { r.Both = true })
	rows, err := s.ChatPickups(ctx, 1, "2030-01-14", "2030-01-31")
	if err != nil {
		t.Fatal(err)
	}
	type line struct {
		day   string
		bit   int
		provs string
		mode  int
	}
	var got []line
	for _, r := range rows {
		p := ""
		for _, x := range r.Providers {
			p += x + ","
		}
		got = append(got, line{r.Day, r.TypeBit, p, r.Mode})
	}
	want := []line{
		{"2030-01-15", 1, "alba_bs,", 2},
		{"2030-01-16", 4, "alba_bs,cederbaum_bs,", 2}, // both services on the same day: ONE line
		{"2030-01-18", 4, "cederbaum_bs,", 2},
		{"2030-01-23", 4, "alba_bs,", 2},
	}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("line %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestDueRemindersNameTheirService(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	twoServiceChat(t, s, func(r *SourceRow) { r.Unsure = true })
	if _, err := s.AddReminder(ctx, Reminder{ChatID: 1, DayOffset: -1, WindowStartMin: 18 * 60}); err != nil {
		t.Fatal(err)
	}
	due, err := s.DueReminders(ctx, "2030-01-15", 0, 24*60-1, time.Unix(1, 0)) // reminders for pickups on the 16th
	if err != nil {
		t.Fatal(err)
	}
	provs := map[string]bool{}
	for _, d := range due {
		if d.PickupDay != "2030-01-16" || d.TypeBit != 4 || d.Mode != 1 || d.AreaID != "braunschweig" {
			t.Errorf("row %+v", d)
		}
		provs[d.Provider] = true
	}
	if !provs["alba_bs"] || !provs["cederbaum_bs"] || len(due) != 2 {
		t.Errorf("rows = %+v", due)
	}
}

func TestProviderOf(t *testing.T) {
	for in, want := range map[string]string{"alba_bs:altstadtmarkt|7": "alba_bs", "aha:hannover:02105-0001": "aha", "plain": "plain"} {
		if got := ProviderOf(in); got != want {
			t.Errorf("ProviderOf(%q) = %q", in, got)
		}
	}
}
