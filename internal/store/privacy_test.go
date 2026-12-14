package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

// fullChat gives a chat a row in every table that belongs to a chat.
func fullChat(t *testing.T, s *Store, id int64, key string) {
	t.Helper()
	ctx := context.Background()
	newChat(t, s, id)
	if err := s.SavePickups(ctx, AddressRow{Key: key, Provider: "aha", ParamsJSON: "{}", City: "X"},
		[]PickupRow{{Day: "2030-01-15", TypeBit: 1, RawLabel: "Restmüll"}}, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSetup(ctx, SetupResult{ChatID: id, ZIP: "30159", AreaID: "hannover", AddressLabel: "Musterweg 1", TypesMask: 1,
		Sources: []SourceRow{{AddressKey: key, TypesMask: 1}}}); err != nil {
		t.Fatal(err)
	}
	rid, err := s.AddReminder(ctx, Reminder{ChatID: id, DayOffset: -1, WindowStartMin: 18 * 60})
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{"INSERT INTO reminder_log (reminder_id, pickup_day, sent_at) VALUES (?, '2030-01-15', 1)", []any{rid}},
		{"INSERT INTO pickup_notices (chat_id, pickup_day) VALUES (?, '2030-01-15')", []any{id}},
		{"INSERT INTO rotation_members (chat_id, user_id, display_name, position) VALUES (?, 7, 'Anna', 1)", []any{id}},
		{"INSERT INTO wizard_sessions (chat_id, message_id, user_id, flow, step, state_json, expires_at) VALUES (?, 5, 7, 'setup', 'zip', '{}', 99999999999)", []any{id}},
		{"INSERT INTO copy_tokens (token, source_chat_id, expires_at) VALUES ('tok' || ?, ?, 99999999999)", []any{id, id}},
		{"INSERT INTO city_requests (city_norm, city_display, chat_id, created_at) VALUES ('musterstadt', 'Musterstadt', ?, 1)", []any{id}},
	} {
		if _, err := s.W.ExecContext(ctx, q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
}

// chatRows counts every row that belongs to the chat, in every table.
func chatRows(t *testing.T, s *Store, id int64) int {
	t.Helper()
	total := 0
	for _, q := range []string{
		"SELECT COUNT(*) FROM chats WHERE chat_id = ?1",
		"SELECT COUNT(*) FROM chat_sources WHERE chat_id = ?1",
		"SELECT COUNT(*) FROM reminders WHERE chat_id = ?1",
		"SELECT COUNT(*) FROM reminder_log WHERE reminder_id IN (SELECT id FROM reminders WHERE chat_id = ?1)",
		"SELECT COUNT(*) FROM pickup_notices WHERE chat_id = ?1",
		"SELECT COUNT(*) FROM rotation_members WHERE chat_id = ?1",
		"SELECT COUNT(*) FROM wizard_sessions WHERE chat_id = ?1",
		"SELECT COUNT(*) FROM copy_tokens WHERE source_chat_id = ?1",
		"SELECT COUNT(*) FROM city_requests WHERE chat_id = ?1",
	} {
		var n int
		if err := s.R.QueryRow(q, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		total += n
	}
	return total
}

func TestDeleteChatRemovesEverythingOfThatChatOnly(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	fullChat(t, s, 1, "aha:own")
	fullChat(t, s, 2, "aha:other")
	// Both follow a shared schedule too: it must stay in use after chat 1 is gone.
	if err := s.SavePickups(ctx, AddressRow{Key: "aha:shared", Provider: "aha", ParamsJSON: "{}", City: "X"},
		[]PickupRow{{Day: "2030-01-15", TypeBit: 1, RawLabel: "x"}}, time.Hour); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{1, 2} {
		if _, err := s.W.Exec("INSERT INTO chat_sources (chat_id, address_key, types_mask) VALUES (?, 'aha:shared', 1)", id); err != nil {
			t.Fatal(err)
		}
	}
	// SavePickups leaves a new schedule "unused" until a chat follows it; the raw inserts above bypass SaveSetup.
	if _, err := s.W.Exec("UPDATE addresses SET unused_since = NULL WHERE address_key = 'aha:shared'"); err != nil {
		t.Fatal(err)
	}
	if chatRows(t, s, 1) < 9 {
		t.Fatalf("test setup: chat 1 has only %d rows", chatRows(t, s, 1))
	}
	before2 := chatRows(t, s, 2)

	now := time.Now()
	if err := s.DeleteChat(ctx, 1, now); err != nil {
		t.Fatal(err)
	}
	if n := chatRows(t, s, 1); n != 0 {
		t.Errorf("%d rows of the deleted chat are left", n)
	}
	if n := chatRows(t, s, 2); n != before2 {
		t.Errorf("another chat lost data: %d rows, was %d", n, before2)
	}
	unused := func(key string) bool {
		var u *int64
		if err := s.R.QueryRow("SELECT unused_since FROM addresses WHERE address_key = ?", key).Scan(&u); err != nil {
			t.Fatal(err)
		}
		return u != nil
	}
	if !unused("aha:own") {
		t.Error("the deleted chat's own schedule should be marked unused")
	}
	if unused("aha:shared") || unused("aha:other") {
		t.Error("a schedule someone still follows must stay in use")
	}
	// Deleting a chat that does not exist is not an error.
	if err := s.DeleteChat(ctx, 99, now); err != nil {
		t.Error(err)
	}
}

func TestMigrateChatMovesEverythingAndKeepsKeysValid(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	fullChat(t, s, -100, "aha:group")
	// The bot already saw a message in the new supergroup: an empty placeholder exists.
	if _, err := s.UpsertChat(ctx, -1009999, "supergroup", "de", "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
	if err := s.MigrateChat(ctx, -100, -1009999); err != nil {
		t.Fatal(err)
	}
	if n := chatRows(t, s, -100); n != 0 {
		t.Errorf("%d rows still use the old chat ID", n)
	}
	if n := chatRows(t, s, -1009999); n < 9 {
		t.Errorf("only %d rows moved to the new chat ID", n)
	}
	c, ok, _ := s.GetChat(ctx, -1009999)
	if !ok || !c.SetupDone || c.AreaID != "hannover" || c.Type != "supergroup" {
		t.Errorf("chat after migration = %+v", c)
	}
	// SQLite itself says every foreign key is fine.
	rows, err := s.R.Query("PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() {
		t.Error("foreign_key_check found a dangling reference after the migration")
	}
}

func TestMigrateChatWorksWithoutAPlaceholderAndNeverOverwritesASetUpChat(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	fullChat(t, s, -1, "aha:a")
	if err := s.MigrateChat(ctx, -1, -2); err != nil {
		t.Fatalf("no placeholder: %v", err)
	}
	fullChat(t, s, -3, "aha:b")
	err := s.MigrateChat(ctx, -3, -2) // -2 is set up already
	if !errors.Is(err, ErrChatConfigured) {
		t.Fatalf("err = %v, want ErrChatConfigured", err)
	}
	if n := chatRows(t, s, -3); n < 9 {
		t.Errorf("the refused migration changed the old chat (%d rows)", n)
	}
}

func TestRotationIsCappedButExistingMembersCanRejoin(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	newChat(t, s, -5)
	for i := 1; i <= MaxRotationMembers; i++ {
		if _, err := s.RotationJoin(ctx, -5, int64(i), "P"); err != nil {
			t.Fatalf("member %d: %v", i, err)
		}
	}
	if _, err := s.RotationJoin(ctx, -5, 9999, "One too many"); !errors.Is(err, ErrRotationFull) {
		t.Fatalf("err = %v, want ErrRotationFull", err)
	}
	// Someone already on the list is only renamed, not refused.
	if added, err := s.RotationJoin(ctx, -5, 3, "Renamed"); err != nil || added {
		t.Errorf("existing member: added=%v err=%v", added, err)
	}
}
