package store

import (
	"context"
	"strings"
	"testing"
	"time"
)

func newChat(t *testing.T, s *Store, id int64) {
	t.Helper()
	if _, err := s.UpsertChat(context.Background(), id, "private", "de", "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
}

func TestSetupAndChatPickups(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	newChat(t, s, 1)
	newChat(t, s, 2)

	addr := AddressRow{Key: "aha:hannover:1", Provider: "aha", ParamsJSON: `{"x":"1"}`, City: "Hannover"}
	err := s.SavePickups(ctx, addr, []PickupRow{
		{Day: "2030-01-10", TypeBit: 1, RawLabel: "Restabfall"},
		{Day: "2030-01-10", TypeBit: 8, RawLabel: "Leichtverpackungen", Shifted: true},
		{Day: "2030-01-17", TypeBit: 4, RawLabel: "Papier"},
		{Day: "2030-02-01", TypeBit: 1, RawLabel: "Restabfall"},
	}, 30*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	// Before anybody follows the address it is "unused" (the cleanup would remove it).
	var unused *int64
	if err := s.R.QueryRow("SELECT unused_since FROM addresses WHERE address_key = ?", addr.Key).Scan(&unused); err != nil || unused == nil {
		t.Fatalf("new address must have unused_since set (err %v)", err)
	}

	// Chat 1 wants residual (1) + paper (4) only, even though the schedule has packaging (8) too.
	err = s.SaveSetup(ctx, SetupResult{ChatID: 1, ZIP: "30159", AreaID: "hannover", AddressLabel: "Trammplatz 2, Hannover",
		TypesMask: 1 | 4, Sources: []SourceRow{{AddressKey: addr.Key, TypesMask: 255}}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.ChatPickups(ctx, 1, "2030-01-01", "2030-01-31")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].TypeBit != 1 || got[1].TypeBit != 4 || got[1].Day != "2030-01-17" {
		t.Fatalf("pickups = %+v", got)
	}
	c, ok, err := s.GetChat(ctx, 1)
	if err != nil || !ok || !c.SetupDone || c.AddressLabel != "Trammplatz 2, Hannover" || c.AreaID != "hannover" {
		t.Fatalf("chat = %+v ok=%v err=%v", c, ok, err)
	}
	if err := s.R.QueryRow("SELECT unused_since FROM addresses WHERE address_key = ?", addr.Key).Scan(&unused); err != nil || unused != nil {
		t.Fatalf("a followed address must have unused_since NULL (err %v)", err)
	}

	// The schedule is shared: a second chat follows it without a second copy of the dates.
	if err := s.SaveSetup(ctx, SetupResult{ChatID: 2, TypesMask: 255, Sources: []SourceRow{{AddressKey: addr.Key, TypesMask: 255}}}); err != nil {
		t.Fatal(err)
	}
	var n int
	s.R.QueryRow("SELECT COUNT(*) FROM pickups").Scan(&n)
	if n != 4 {
		t.Fatalf("pickups rows = %d, want 4 (shared)", n)
	}

	// When chat 1 leaves, the address is still used by chat 2; when chat 2 leaves too, it becomes unused.
	other := AddressRow{Key: "aha:hannover:2", Provider: "aha", ParamsJSON: `{}`, City: "Hannover"}
	if err := s.SavePickups(ctx, other, []PickupRow{{Day: "2030-01-10", TypeBit: 1, RawLabel: "x"}}, time.Hour); err != nil {
		t.Fatal(err)
	}
	for _, chat := range []int64{1, 2} {
		if err := s.SaveSetup(ctx, SetupResult{ChatID: chat, TypesMask: 255, Sources: []SourceRow{{AddressKey: other.Key, TypesMask: 255}}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.R.QueryRow("SELECT unused_since FROM addresses WHERE address_key = ?", addr.Key).Scan(&unused); err != nil || unused == nil {
		t.Fatalf("an address nobody follows must be marked unused (err %v)", err)
	}

	// Re-saving the pickups replaces them.
	if err := s.SavePickups(ctx, addr, []PickupRow{{Day: "2030-03-01", TypeBit: 2, RawLabel: "Bio"}}, time.Hour); err != nil {
		t.Fatal(err)
	}
	s.R.QueryRow("SELECT COUNT(*) FROM pickups WHERE address_key = ?", addr.Key).Scan(&n)
	if n != 1 {
		t.Fatalf("after refresh %d rows, want 1", n)
	}
	prev, err := s.PreviewPickups(ctx, addr.Key, "2030-01-01", 5)
	if err != nil || len(prev) != 1 || prev[0].RawLabel != "Bio" {
		t.Fatalf("preview = %+v err %v", prev, err)
	}
}

func TestSessions(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	newChat(t, s, 5)
	future := time.Now().Add(30 * time.Minute).Unix()

	if err := s.PutSession(ctx, Session{ChatID: 5, MessageID: 100, UserID: 7, Flow: "setup", Step: "zip", StateJSON: "{}", ExpiresAt: future}); err != nil {
		t.Fatal(err)
	}
	// Same user starts again with another message: the old session is replaced (one per user and chat).
	if err := s.PutSession(ctx, Session{ChatID: 5, MessageID: 101, UserID: 7, Flow: "setup", Step: "addr", StateJSON: `{"a":1}`, ExpiresAt: future}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.SessionByMessage(ctx, 5, 100, time.Now()); ok {
		t.Error("old session should be gone")
	}
	ss, ok, err := s.SessionByUser(ctx, 5, 7, time.Now())
	if err != nil || !ok || ss.Step != "addr" || ss.MessageID != 101 {
		t.Fatalf("by user = %+v ok=%v err=%v", ss, ok, err)
	}
	// Expired sessions are invisible, and cleanup removes them.
	if err := s.PutSession(ctx, Session{ChatID: 5, MessageID: 102, UserID: 8, Flow: "setup", Step: "zip", StateJSON: "{}", ExpiresAt: time.Now().Add(-time.Minute).Unix()}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.SessionByUser(ctx, 5, 8, time.Now()); ok {
		t.Error("expired session must not be returned")
	}
	if n, err := s.DeleteExpiredSessions(ctx, time.Now()); err != nil || n != 1 {
		t.Errorf("DeleteExpiredSessions = %d, %v; want 1", n, err)
	}
}

func TestCityRequests(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	for _, id := range []int64{1, 2} {
		newChat(t, s, id)
	}
	if total, lim, err := s.AddCityRequest(ctx, 1, "musterstadt", "Musterstadt", "12345"); err != nil || lim || total != 1 {
		t.Fatalf("first request: %d %v %v", total, lim, err)
	}
	// Asking again changes nothing.
	if total, _, _ := s.AddCityRequest(ctx, 1, "musterstadt", "Musterstadt", ""); total != 1 {
		t.Errorf("duplicate counted: %d", total)
	}
	if total, _, _ := s.AddCityRequest(ctx, 2, "musterstadt", "Musterstadt ", ""); total != 2 {
		t.Errorf("second chat: total = %d, want 2", total)
	}
	// Daily limit: chat 1 already has 1 request today, so 2 more are fine and the 4th is refused.
	s.AddCityRequest(ctx, 1, "a", "A", "")
	s.AddCityRequest(ctx, 1, "b", "B", "")
	if _, lim, err := s.AddCityRequest(ctx, 1, "c", "C", ""); err != nil || !lim {
		t.Errorf("4th request today must be limited (limited=%v err=%v)", lim, err)
	}
	sums, err := s.CityRequestSummaries(ctx)
	if err != nil || len(sums) != 3 || sums[0].CityNorm != "musterstadt" || sums[0].Count != 2 || sums[0].Status != "open" || sums[0].ZIP != "12345" {
		t.Fatalf("summaries = %+v err %v", sums, err)
	}
}

// Every hot query must use an index (PLAN.md §5.5): a full table scan of a big table
// would be fine with 10 users and a problem with 10,000.
func TestHotQueriesUseIndexes(t *testing.T) {
	s := openTemp(t)
	cases := map[string]struct {
		sql  string
		args []any
	}{
		"chat pickups":      {chatPickupsSQL, []any{1, "2030-01-01", "2030-01-31"}},
		"due reminders":     {dueRemindersSQL, []any{"2030-01-14", 900, 960, 1}},
		"reminders of chat": {"SELECT id FROM reminders WHERE chat_id = ? ORDER BY day_offset, window_start_min, id", []any{1}},
		"session by user":   {"SELECT 1 FROM wizard_sessions WHERE chat_id = ? AND user_id = ? AND expires_at > ?", []any{1, 2, 3}},
		"session by msg":    {"SELECT 1 FROM wizard_sessions WHERE chat_id = ? AND message_id = ? AND expires_at > ?", []any{1, 2, 3}},
		"city request cnt":  {"SELECT COUNT(*) FROM city_requests WHERE city_norm = ?", []any{"x"}},
		"street cache":      {"SELECT data_json FROM street_cache WHERE provider = ? AND scope = ?", []any{"a", "b"}},
		"due follow-ups":    {dueNagsSQL, []any{1, 100}},
		"rotation members":  {"SELECT user_id, display_name, position FROM rotation_members WHERE chat_id = ? ORDER BY position, user_id", []any{1}},
		"duty of a day":     {"SELECT n.duty_user_id, m.display_name FROM pickup_notices n LEFT JOIN rotation_members m ON m.chat_id = n.chat_id AND m.user_id = n.duty_user_id WHERE n.chat_id = ? AND n.pickup_day = ?", []any{1, "2030-01-01"}},
	}
	for name, c := range cases {
		rows, err := s.R.Query("EXPLAIN QUERY PLAN "+c.sql, c.args...)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			// "SCAN <table>" without "USING ... INDEX" is a full scan. (Temp b-trees for GROUP BY are fine.)
			if strings.HasPrefix(detail, "SCAN ") && !strings.Contains(detail, "INDEX") && !strings.Contains(detail, "TEMP B-TREE") {
				t.Errorf("%s: full table scan: %s", name, detail)
			}
		}
		rows.Close()
	}
}
