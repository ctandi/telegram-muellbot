package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// openTemp opens a fresh database in a temporary folder that the test framework deletes afterwards.
func openTemp(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func pragma(t *testing.T, s *Store, name string) string {
	t.Helper()
	var v string
	if err := s.R.QueryRow("PRAGMA " + name).Scan(&v); err != nil {
		t.Fatalf("PRAGMA %s: %v", name, err)
	}
	return v
}

// The settings from PLAN.md §5.4 must be active on EVERY connection of both pools.
func TestPragmasAreSet(t *testing.T) {
	s := openTemp(t)
	for name, want := range map[string]string{
		"journal_mode": "wal",
		"foreign_keys": "1",
		"busy_timeout": "5000",
		"query_only":   "1",
	} {
		if got := pragma(t, s, name); strings.ToLower(got) != want {
			t.Errorf("reader: PRAGMA %s = %q, want %q", name, got, want)
		}
	}
	var fk, busy string
	if err := s.W.QueryRow("PRAGMA foreign_keys").Scan(&fk); err != nil || fk != "1" {
		t.Errorf("writer: foreign_keys = %q (err %v), want 1", fk, err)
	}
	if err := s.W.QueryRow("PRAGMA busy_timeout").Scan(&busy); err != nil || busy != "5000" {
		t.Errorf("writer: busy_timeout = %q (err %v), want 5000", busy, err)
	}
}

func TestReadersCannotWrite(t *testing.T) {
	s := openTemp(t)
	if _, err := s.R.Exec("INSERT INTO meta (key, value) VALUES ('x', 'y')"); err == nil {
		t.Fatal("the read-only pool accepted a write")
	}
}

func TestMigrationsAreAppliedOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	ctx := context.Background()
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	v, err := s.SchemaVersion(ctx)
	if err != nil || v != 1 {
		t.Fatalf("schema version = %d (err %v), want 1", v, err)
	}
	s.Close()

	// Opening again must not run 0001_init.sql a second time (it would fail: tables exist).
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatalf("second Open: %v", err)
	}
	defer s.Close()
	var n int
	if err := s.R.QueryRow("SELECT COUNT(*) FROM schema_migrations").Scan(&n); err != nil || n != 1 {
		t.Errorf("schema_migrations rows = %d (err %v), want 1", n, err)
	}
}

// Every table that PLAN.md §5.3 defines must exist.
func TestSchemaHasAllTables(t *testing.T) {
	s := openTemp(t)
	want := []string{
		"addresses", "provider_state", "chats", "chat_sources", "pickups", "reminders",
		"reminder_log", "pickup_notices", "rotation_members", "wizard_sessions", "meta",
		"copy_tokens", "street_cache", "city_requests", "city_request_status", "stats_daily",
	}
	for _, name := range want {
		var n int
		if err := s.R.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?", name).Scan(&n); err != nil || n != 1 {
			t.Errorf("table %s is missing", name)
		}
	}
	if rows, err := s.R.Query("PRAGMA foreign_key_check"); err != nil {
		t.Error(err)
	} else {
		defer rows.Close()
		if rows.Next() {
			t.Error("foreign_key_check reported a problem in an empty database")
		}
	}
}

// /delete relies on this: removing a chat removes everything that belongs to it.
func TestDeletingAChatCascades(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	if _, err := s.UpsertChat(ctx, 1, "private", "de", "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"INSERT INTO addresses (address_key, provider, params_json, city, next_refresh_at) VALUES ('aha:x', 'aha', '{}', 'Hannover', 0)",
		"INSERT INTO chat_sources (chat_id, address_key, types_mask) VALUES (1, 'aha:x', 255)",
		"INSERT INTO reminders (chat_id, day_offset, window_start_min, send_min) VALUES (1, -1, 900, 923)",
	} {
		if _, err := s.W.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	// An address that a chat still uses must be protected from deletion (PLAN.md §5.2).
	if _, err := s.W.Exec("DELETE FROM addresses"); err == nil {
		t.Error("an address in use could be deleted")
	}
	if _, err := s.W.Exec("DELETE FROM chats WHERE chat_id = 1"); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"chat_sources", "reminders"} {
		var n int
		s.R.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n)
		if n != 0 {
			t.Errorf("%s still has %d rows after the chat was deleted", table, n)
		}
	}
}

func TestReminderCheckConstraints(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	s.UpsertChat(ctx, 1, "private", "de", "Europe/Berlin")
	// The slot (send_min) must lie inside its one-hour window.
	if _, err := s.W.Exec("INSERT INTO reminders (chat_id, day_offset, window_start_min, send_min) VALUES (1, -1, 900, 990)"); err == nil {
		t.Error("send_min outside of the window was accepted")
	}
	if _, err := s.W.Exec("INSERT INTO reminders (chat_id, day_offset, window_start_min, send_min) VALUES (1, -1, 905, 910)"); err == nil {
		t.Error("a window that does not start on a full hour was accepted")
	}
}

func TestChatsLifecycle(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()

	lang, err := s.UpsertChat(ctx, 10, "private", "en", "Europe/Berlin")
	if err != nil || lang != "en" {
		t.Fatalf("new chat: lang = %q, err = %v", lang, err)
	}
	// Known chat: the stored language wins over the detected default.
	if ok, err := s.SetLang(ctx, 10, "de"); err != nil || !ok {
		t.Fatalf("SetLang: ok=%v err=%v", ok, err)
	}
	lang, err = s.UpsertChat(ctx, 10, "private", "en", "Europe/Berlin")
	if err != nil || lang != "de" {
		t.Errorf("known chat: lang = %q (err %v), want the stored 'de'", lang, err)
	}
	if ok, _ := s.SetLang(ctx, 999, "de"); ok {
		t.Error("SetLang claimed to change an unknown chat")
	}
	if l, _ := s.ChatLang(ctx, 999); l != "" {
		t.Errorf("ChatLang of an unknown chat = %q, want empty", l)
	}

	s.UpsertChat(ctx, -100, "supergroup", "de", "Europe/Berlin")
	s.UpsertChat(ctx, 11, "private", "de", "Europe/Berlin")
	// A chat that blocked the bot counts as deactivated, and comes back when it writes again.
	s.W.Exec("UPDATE chats SET active = 0, deactivated_at = 1 WHERE chat_id = 11")

	c, err := s.CountChats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := (ChatCounts{Total: 3, Active: 2, Private: 1, Groups: 1, Deactivated: 1}); c != want {
		t.Errorf("counts = %+v, want %+v", c, want)
	}
	s.UpsertChat(ctx, 11, "private", "de", "Europe/Berlin")
	if c, _ := s.CountChats(ctx); c.Deactivated != 0 || c.Private != 2 {
		t.Errorf("a returning chat should be active again: %+v", c)
	}
}

func TestCountChatsOnEmptyDatabase(t *testing.T) {
	s := openTemp(t)
	c, err := s.CountChats(context.Background())
	if err != nil || c != (ChatCounts{}) {
		t.Errorf("counts = %+v (err %v), want all zero", c, err)
	}
}

func TestCheckFile(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "test.db")
	if err := CheckFile(ctx, path); err == nil {
		t.Error("CheckFile must fail for a missing file (and must not create it)")
	}
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := CheckFile(ctx, path); err != nil {
		t.Errorf("CheckFile on a healthy database: %v", err)
	}
}
