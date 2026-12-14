package store

import (
	"context"
	"strings"
	"testing"
	"time"
)

// A small, recognisable world: the numbers are easy to check by hand.
func TestDashboardCountsEverything(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	loc, _ := time.LoadLocation("Europe/Berlin")
	now := time.Date(2030, 1, 14, 12, 0, 0, 0, loc)

	for _, id := range []int64{1, 2, 3} {
		newChat(t, s, id)
	}
	if _, err := s.UpsertChat(ctx, -100, "group", "de", "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
	// Chats were all created "now" by UpsertChat; move two into the past.
	must := func(q string, args ...any) {
		t.Helper()
		if _, err := s.W.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	must("UPDATE chats SET created_at = ? WHERE chat_id = 2", now.AddDate(0, 0, -3).Unix())
	must("UPDATE chats SET created_at = ? WHERE chat_id = 3", now.AddDate(0, 0, -20).Unix())
	must("UPDATE chats SET created_at = ? WHERE chat_id = 1", now.AddDate(0, 0, -40).Unix())
	must("UPDATE chats SET created_at = ? WHERE chat_id = -100", now.Unix())

	pickup := func(key, provider string, days ...string) {
		t.Helper()
		var rows []PickupRow
		for _, d := range days {
			rows = append(rows, PickupRow{Day: d, TypeBit: 1, RawLabel: "Restmüll"})
		}
		if err := s.SavePickups(ctx, AddressRow{Key: key, Provider: provider, ParamsJSON: "{}", City: "X"}, rows, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	pickup("aha:a", "aha", "2030-01-15")
	pickup("aha:b", "aha", "2030-01-16")
	pickup("alba_bs:a", "alba_bs", "2030-01-15")
	pickup("cederbaum_bs:a", "cederbaum_bs", "2030-03-01") // nothing in the next 14 days
	// An unclassified label from a city website.
	if err := s.SavePickups(ctx, AddressRow{Key: "aha:c", Provider: "aha", ParamsJSON: "{}", City: "X"},
		[]PickupRow{{Day: "2030-01-20", TypeBit: 128, RawLabel: "Grünschnitt"}}, time.Hour); err != nil {
		t.Fatal(err)
	}

	setup := func(chat int64, area string, mask int, src ...SourceRow) {
		t.Helper()
		if err := s.SaveSetup(ctx, SetupResult{ChatID: chat, ZIP: "30159", AreaID: area, AddressLabel: "SECRET STREET 1", TypesMask: mask, Sources: src}); err != nil {
			t.Fatal(err)
		}
	}
	setup(1, "hannover", 15, SourceRow{AddressKey: "aha:a", TypesMask: 15})
	setup(2, "hannover", 7, SourceRow{AddressKey: "aha:b", TypesMask: 7})
	setup(3, "braunschweig", 5,
		SourceRow{AddressKey: "alba_bs:a", TypesMask: 5, Unsure: true},
		SourceRow{AddressKey: "cederbaum_bs:a", TypesMask: 4, Unsure: true})
	setup(-100, "hannover", 1, SourceRow{AddressKey: "aha:a", TypesMask: 1})

	must("UPDATE chats SET paused_until = ? WHERE chat_id = 2", now.Add(48*time.Hour).Unix())
	must("UPDATE chats SET active = 0 WHERE chat_id = 1")
	if _, err := s.AddReminder(ctx, Reminder{ChatID: 2, DayOffset: -1, WindowStartMin: 18 * 60}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddReminder(ctx, Reminder{ChatID: 3, DayOffset: -1, WindowStartMin: 18 * 60}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddReminder(ctx, Reminder{ChatID: 3, DayOffset: 0, WindowStartMin: 7 * 60}); err != nil {
		t.Fatal(err)
	}
	// Two pickup days last week: one marked done.
	must("INSERT INTO pickup_notices (chat_id, pickup_day, done_at) VALUES (2, '2030-01-10', 5), (2, '2030-01-11', NULL)")
	must("INSERT INTO rotation_members (chat_id, user_id, display_name, position) VALUES (-100, 7, 'X', 0), (-100, 8, 'Y', 1)")
	// A failing schedule, a waiting one, and planned fetches spread over days.
	must("UPDATE addresses SET fail_count = 2, last_fetch_err = 'timeout' WHERE address_key = 'aha:b'")
	must("UPDATE addresses SET next_refresh_at = ?, refresh_reason = 'horizon' WHERE address_key = 'aha:a'", now.AddDate(0, 0, 3).Unix())
	must("UPDATE addresses SET next_refresh_at = NULL, refresh_reason = 'wait' WHERE address_key = 'alba_bs:a'")

	d, err := s.Dashboard(ctx, now, loc, 128)
	if err != nil {
		t.Fatal(err)
	}
	u := d.Users
	if u.Total != 4 || u.Active != 3 || u.Private != 2 || u.Groups != 1 || u.Deactivated != 1 || u.Paused != 1 || u.New7 != 2 || u.New30 != 3 {
		t.Errorf("users = %+v", u)
	}
	// Chat 1 is deactivated, so by area: hannover 2 (chat 2 and the group), braunschweig 1.
	if len(d.ByArea) != 2 || d.ByArea[0] != (NameCount{"hannover", 2}) || d.ByArea[1] != (NameCount{"braunschweig", 1}) {
		t.Errorf("by area = %+v", d.ByArea)
	}
	srcs := map[string]int{}
	for _, c := range d.BySource {
		srcs[c.Name] = c.Count
	}
	if srcs["aha"] != 2 || srcs["alba_bs"] != 1 || srcs["cederbaum_bs"] != 1 {
		t.Errorf("by source = %+v", d.BySource)
	}
	if d.UnsureChats != 1 {
		t.Errorf("unsure chats = %d, want 1 (counted once although it has two services)", d.UnsureChats)
	}
	if len(d.NewPerDay) != 30 || d.NewPerDay[29].Day != "2030-01-14" || d.NewPerDay[29].Count != 1 || d.NewPerDay[26].Count != 1 {
		t.Errorf("new per day = %+v", d.NewPerDay)
	}
	if d.WindowLoad[18] != 2 || d.WindowLoad[7] != 1 {
		t.Errorf("window load = %v", d.WindowLoad)
	}
	if d.DoneRate != (DoneRate{Days: 2, Done: 1}) || d.Rotation != (RotationStats{Groups: 1, Members: 2}) {
		t.Errorf("done %+v rotation %+v", d.DoneRate, d.Rotation)
	}
	if d.NoDates14 != 1 {
		t.Errorf("addresses without dates in 14 days = %d, want 1 (the Cederbaum one)", d.NoDates14)
	}
	if len(d.UnknownLabel) != 1 || d.UnknownLabel[0] != "Grünschnitt" {
		t.Errorf("unknown labels = %v", d.UnknownLabel)
	}
	byProv := map[string]ProviderRow{}
	for _, p := range d.Providers {
		byProv[p.Provider] = p
	}
	aha := byProv["aha"]
	if aha.Addresses != 2 || aha.Failing != 1 || aha.MaxFails != 2 || aha.LastError != "timeout" {
		t.Errorf("aha row = %+v", aha)
	}
	if byProv["alba_bs"].Waiting != 1 {
		t.Errorf("alba row = %+v", byProv["alba_bs"])
	}
	if len(aha.Planned) != 14 || aha.Planned[3].Count != 1 {
		t.Errorf("planned = %+v, want one fetch on day 3", aha.Planned)
	}
	if d.Tables.Chats != 4 || d.Tables.Reminders != 3 {
		t.Errorf("tables = %+v", d.Tables)
	}
}

func TestDashboardOnAnEmptyDatabase(t *testing.T) {
	s := openTemp(t)
	d, err := s.Dashboard(context.Background(), time.Now(), time.UTC, 128)
	if err != nil {
		t.Fatal(err)
	}
	if d.Users.Total != 0 || len(d.NewPerDay) != 30 || len(d.Providers) != 0 {
		t.Errorf("empty dashboard = %+v", d.Users)
	}
}

func TestStatSeriesAndRemondisCount(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	loc := time.UTC
	now := time.Date(2030, 1, 14, 12, 0, 0, 0, loc)
	for day, n := range map[string]int{"2030-01-14": 5, "2030-01-12": 3, "2029-12-01": 99} {
		if err := s.AddStat(ctx, day, "reminders_sent", n); err != nil {
			t.Fatal(err)
		}
	}
	series, err := s.StatSeries(ctx, now, loc, 7, "reminders_sent")
	if err != nil || len(series) != 7 || series[6].Count != 5 || series[4].Count != 3 || SumDays(series, 7) != 8 || SumDays(series, 1) != 5 {
		t.Fatalf("series = %+v err %v", series, err)
	}
	newChat(t, s, 1)
	if err := s.SaveSetup(ctx, SetupResult{ChatID: 1, AreaID: "garbsen", TypesMask: 8, AddressLabel: "x"}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.CountChatsWithBinInAreas(ctx, []string{"garbsen", "seelze"}, 8); err != nil || n != 1 {
		t.Errorf("count = %d err %v", n, err)
	}
	if n, _ := s.CountChatsWithBinInAreas(ctx, []string{"garbsen"}, 1); n != 0 {
		t.Errorf("a chat without that bin was counted")
	}
	if n, _ := s.CountChatsWithBinInAreas(ctx, nil, 8); n != 0 {
		t.Error("no areas must count nothing")
	}

	if err := s.SetCityRequestStatus(ctx, "musterstadt", "planned", now); err != nil {
		t.Fatal(err)
	}
	if err := s.SetCityRequestStatus(ctx, "musterstadt", "done", now); err != nil {
		t.Fatal(err)
	}
	var st string
	if err := s.R.QueryRowContext(ctx, "SELECT status FROM city_request_status WHERE city_norm = 'musterstadt'").Scan(&st); err != nil || st != "done" {
		t.Errorf("status = %q err %v", st, err)
	}
	if err := s.SetCityRequestStatus(ctx, "x", "bogus", now); err == nil || !strings.Contains(err.Error(), "CHECK") {
		t.Errorf("an invalid status must be refused by the database, got %v", err)
	}
}

func TestMissingBinDatesFindsSchedulesWithoutTheBin(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	for _, id := range []int64{1, 2} {
		newChat(t, s, id)
	}
	save := func(key string, bit int) {
		t.Helper()
		if err := s.SavePickups(ctx, AddressRow{Key: key, Provider: "aha", ParamsJSON: "{}", City: "X"},
			[]PickupRow{{Day: "2030-02-01", TypeBit: bit, RawLabel: "x"}}, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	save("aha:has", 8)   // has yellow-bin dates
	save("aha:lacks", 1) // only residual waste
	for chat, key := range map[int64]string{1: "aha:has", 2: "aha:lacks"} {
		if err := s.SaveSetup(ctx, SetupResult{ChatID: chat, AreaID: "garbsen", TypesMask: 9, AddressLabel: "x",
			Sources: []SourceRow{{AddressKey: key, TypesMask: 9}}}); err != nil {
			t.Fatal(err)
		}
	}
	n, err := s.CountMissingBinDates(ctx, []string{"garbsen", "seelze"}, 8, "2030-01-01")
	if err != nil || n != 1 {
		t.Fatalf("missing = %d err %v, want the one schedule without yellow-bin dates", n, err)
	}
}
