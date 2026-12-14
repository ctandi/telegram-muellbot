package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// exec runs a statement on the writer and fails the test on error (test helper).
func exec(t *testing.T, s *Store, q string, args ...any) {
	t.Helper()
	if _, err := s.W.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func count(t *testing.T, s *Store, q string, args ...any) int {
	t.Helper()
	var n int
	if err := s.R.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

func addAddress(t *testing.T, s *Store, key string, unusedSince any) {
	t.Helper()
	exec(t, s, `INSERT INTO addresses (address_key, provider, params_json, city, unused_since)
		VALUES (?, 'aha', '{}', 'Hannover', ?)`, key, unusedSince)
}

func TestHousekeepRemovesOldAndKeepsRecent(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	now := time.Date(2031, 6, 15, 3, 30, 0, 0, time.UTC)
	day := func(daysAgo int) string { return now.AddDate(0, 0, -daysAgo).Format("2006-01-02") }
	ago := func(days int) int64 { return now.AddDate(0, 0, -days).Unix() }

	// Chats: 1 active, 2 inactive for a long time, 3 inactive only recently.
	for _, id := range []int64{1, 2, 3} {
		newChat(t, s, id)
	}
	exec(t, s, "UPDATE chats SET active = 0, deactivated_at = ? WHERE chat_id = 2", ago(200))
	exec(t, s, "UPDATE chats SET active = 0, deactivated_at = ? WHERE chat_id = 3", ago(10))

	// Addresses: A is followed by the active chat; B only by the old inactive chat;
	// C unused for long; D unused only briefly; E has no mark and no follower.
	addAddress(t, s, "aha:A", nil)
	addAddress(t, s, "aha:B", nil)
	addAddress(t, s, "aha:C", ago(40))
	addAddress(t, s, "aha:D", ago(5))
	addAddress(t, s, "aha:E", nil)
	exec(t, s, "INSERT INTO chat_sources (chat_id, address_key, types_mask) VALUES (1, 'aha:A', 255), (2, 'aha:B', 255), (3, 'aha:A', 255)")

	// An address that is long "unused" but still has a follower (inconsistent data) must survive.
	addAddress(t, s, "aha:F", ago(100))
	exec(t, s, "INSERT INTO chat_sources (chat_id, address_key, types_mask) VALUES (1, 'aha:F', 255)")

	// Pickups: one old, one just inside the limit, one in the future.
	for i, d := range []string{day(31), day(29), day(-3)} {
		exec(t, s, "INSERT INTO pickups (address_key, day, type_bit, raw_label) VALUES ('aha:A', ?, ?, 'x')", d, 1<<i)
	}

	// Reminders and their log / notices.
	exec(t, s, "INSERT INTO reminders (id, chat_id, day_offset, window_start_min, send_min) VALUES (10, 1, -1, 900, 905), (20, 2, -1, 900, 905)")
	exec(t, s, "INSERT INTO reminder_log (reminder_id, pickup_day, sent_at) VALUES (10, ?, ?), (10, ?, ?)", day(200), ago(200), day(100), ago(100))
	exec(t, s, "INSERT INTO pickup_notices (chat_id, pickup_day) VALUES (1, ?), (1, ?)", day(200), day(100))

	// Sessions and tokens.
	exec(t, s, "INSERT INTO wizard_sessions (chat_id, message_id, user_id, flow, step, state_json, expires_at) VALUES (1, 1, 1, 'setup', 'x', '{}', ?), (1, 2, 2, 'setup', 'x', '{}', ?)", now.Unix()-1, now.Unix()+600)
	exec(t, s, "INSERT INTO copy_tokens (token, source_chat_id, expires_at) VALUES ('old', 1, ?), ('new', 1, ?)", now.Unix()-1, now.Unix()+600)
	exec(t, s, "INSERT INTO wizard_sessions (chat_id, message_id, user_id, flow, step, state_json, expires_at) VALUES (2, 5, 9, 'setup', 'x', '{}', ?)", now.Unix()+600)

	c, err := s.Housekeep(ctx, now)
	if err != nil {
		t.Fatalf("Housekeep: %v", err)
	}
	want := HousekeepCounts{Pickups: 1, ReminderLog: 1, PickupNotices: 1, Sessions: 1, CopyTokens: 1, Addresses: 1, Chats: 1}
	if c != want {
		t.Errorf("counts = %+v, want %+v", c, want)
	}

	if n := count(t, s, "SELECT COUNT(*) FROM pickups"); n != 2 {
		t.Errorf("pickups left = %d, want 2", n)
	}
	if n := count(t, s, "SELECT COUNT(*) FROM reminder_log"); n != 1 {
		t.Errorf("reminder_log left = %d, want 1", n)
	}
	if n := count(t, s, "SELECT COUNT(*) FROM pickup_notices"); n != 1 {
		t.Errorf("pickup_notices left = %d, want 1", n)
	}
	// Chat 2 is gone with everything: its source, reminder and session. Chats 1 and 3 stay.
	if n := count(t, s, "SELECT COUNT(*) FROM chats"); n != 2 || count(t, s, "SELECT COUNT(*) FROM chats WHERE chat_id = 2") != 0 {
		t.Errorf("chats: wrong ones left (%d)", n)
	}
	if n := count(t, s, "SELECT COUNT(*) FROM reminders WHERE chat_id = 2"); n != 0 {
		t.Errorf("reminders of the deleted chat remain")
	}
	if n := count(t, s, "SELECT COUNT(*) FROM wizard_sessions"); n != 1 {
		t.Errorf("sessions left = %d, want 1 (the unexpired one of chat 1)", n)
	}
	if n := count(t, s, "SELECT COUNT(*) FROM copy_tokens"); n != 1 {
		t.Errorf("copy_tokens left = %d, want 1", n)
	}

	// Addresses: only C goes today. B lost its last follower just now, so it is marked
	// and goes in 30 days. A, F (followed) and D (recent) and E (no mark) stay.
	for _, k := range []string{"aha:A", "aha:B", "aha:D", "aha:E", "aha:F"} {
		if count(t, s, "SELECT COUNT(*) FROM addresses WHERE address_key = ?", k) != 1 {
			t.Errorf("address %s was deleted but must stay", k)
		}
	}
	if count(t, s, "SELECT COUNT(*) FROM addresses WHERE address_key = 'aha:C'") != 0 {
		t.Error("long-unused address C must be gone")
	}
	var unused sql.NullInt64
	if err := s.R.QueryRow("SELECT unused_since FROM addresses WHERE address_key = 'aha:B'").Scan(&unused); err != nil || !unused.Valid || unused.Int64 != now.Unix() {
		t.Errorf("B must be marked unused as of now: %+v %v", unused, err)
	}
	if err := s.R.QueryRow("SELECT unused_since FROM addresses WHERE address_key = 'aha:A'").Scan(&unused); err != nil || unused.Valid {
		t.Errorf("A is still followed and must stay unmarked: %+v %v", unused, err)
	}

	// A month later B is really removed; A (followed by chats 1 and 3) never.
	if _, err := s.Housekeep(ctx, now.AddDate(0, 0, 31)); err != nil {
		t.Fatal(err)
	}
	if count(t, s, "SELECT COUNT(*) FROM addresses WHERE address_key = 'aha:B'") != 0 {
		t.Error("B should be gone a month later")
	}
	if count(t, s, "SELECT COUNT(*) FROM addresses WHERE address_key IN ('aha:A', 'aha:F')") != 2 {
		t.Error("followed addresses must never be removed")
	}
}

func TestHousekeepNeverTouchesActiveChats(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	now := time.Date(2031, 6, 15, 3, 30, 0, 0, time.UTC)
	newChat(t, s, 1)
	// Active, although created long ago and with a (stale) deactivated_at.
	exec(t, s, "UPDATE chats SET created_at = ?, deactivated_at = ? WHERE chat_id = 1", now.AddDate(-2, 0, 0).Unix(), now.AddDate(-2, 0, 0).Unix())
	if _, err := s.Housekeep(ctx, now); err != nil {
		t.Fatal(err)
	}
	if count(t, s, "SELECT COUNT(*) FROM chats") != 1 {
		t.Fatal("an active chat was deleted")
	}
}

func TestHousekeepInBatches(t *testing.T) {
	oldBatch, oldChats := batchSize, chatBatchSize
	batchSize, chatBatchSize = 3, 2
	t.Cleanup(func() { batchSize, chatBatchSize = oldBatch, oldChats })

	ctx := context.Background()
	s := openTemp(t)
	now := time.Date(2031, 6, 15, 3, 30, 0, 0, time.UTC)
	addAddress(t, s, "aha:A", nil)
	for i := 1; i <= 10; i++ {
		exec(t, s, "INSERT INTO pickups (address_key, day, type_bit, raw_label) VALUES ('aha:A', ?, 1, 'x')",
			now.AddDate(0, 0, -100-i).Format("2006-01-02"))
		newChat(t, s, int64(i))
		exec(t, s, "UPDATE chats SET active = 0, deactivated_at = ? WHERE chat_id = ?", now.AddDate(-1, 0, 0).Unix(), i)
		exec(t, s, "INSERT INTO chat_sources (chat_id, address_key, types_mask) VALUES (?, 'aha:A', 255)", i)
	}
	c, err := s.Housekeep(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if c.Pickups != 10 || c.Chats != 10 {
		t.Fatalf("counts = %+v, want 10 pickups and 10 chats (several batches)", c)
	}
	if count(t, s, "SELECT COUNT(*) FROM chat_sources") != 0 {
		t.Fatal("cascade did not remove the sources")
	}
	// All followers went in one run, so the address is marked unused now.
	if count(t, s, "SELECT COUNT(*) FROM addresses WHERE unused_since IS NOT NULL") != 1 {
		t.Fatal("address that lost all followers was not marked")
	}
}

func TestHousekeepStopsOnCancelledContext(t *testing.T) {
	s := openTemp(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Housekeep(ctx, time.Now()); err == nil {
		t.Fatal("expected an error with a cancelled context")
	}
}

// openBackup opens a backup file read-only-ish with the normal opener (the schema is current,
// so nothing is changed).
func openBackup(t *testing.T, path string) *Store {
	t.Helper()
	b, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("open backup: %v", err)
	}
	t.Cleanup(func() { b.Close() })
	return b
}

func TestBackupContainsDataAndReplacesSameDay(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	newChat(t, s, 42)
	dir := filepath.Join(t.TempDir(), "sub", "backups") // does not exist yet
	now := time.Date(2031, 6, 15, 3, 30, 0, 0, time.UTC)

	p, err := s.Backup(ctx, dir, now, 7)
	if err != nil {
		t.Fatalf("Backup: %v", err)
	}
	if filepath.Base(p) != "muellbot-2031-06-15.db" {
		t.Fatalf("file name = %s", p)
	}
	// The read-only pool must still be read-only after it lent a connection to the backup.
	for i := 0; i < 8; i++ {
		if _, err := s.R.Exec("INSERT INTO meta (key, value) VALUES ('x', 'y')"); err == nil {
			t.Fatal("a reader became writable after the backup")
		}
	}
	b := openBackup(t, p)
	if n := count(t, b, "SELECT COUNT(*) FROM chats WHERE chat_id = 42"); n != 1 {
		t.Fatalf("backup lacks the chat (%d)", n)
	}
	b.Close()

	// Same day again, with more data: replaced, and no temporary file left.
	newChat(t, s, 43)
	p2, err := s.Backup(ctx, dir, now.Add(time.Hour), 7)
	if err != nil || p2 != p {
		t.Fatalf("second Backup: %v %s", err, p2)
	}
	b2 := openBackup(t, p2)
	if n := count(t, b2, "SELECT COUNT(*) FROM chats"); n != 2 {
		t.Fatalf("replaced backup has %d chats, want 2", n)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.Name() != "muellbot-2031-06-15.db" && e.Name() != "muellbot-2031-06-15.db-wal" && e.Name() != "muellbot-2031-06-15.db-shm" {
			t.Errorf("unexpected file %s", e.Name())
		}
	}
}

// A path with a quote in it must not break (or inject into) the VACUUM statement.
func TestBackupOddPath(t *testing.T) {
	s := openTemp(t)
	dir := filepath.Join(t.TempDir(), "it's; DROP TABLE chats; --")
	p, err := s.Backup(context.Background(), dir, time.Now(), 3)
	if err != nil {
		t.Fatalf("Backup: %v", err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal(err)
	}
}

func TestBackupRotationKeepsSevenAndNeverTouchesOtherFiles(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	dir := t.TempDir()
	others := []string{"notes.txt", "muellbot.db", "muellbot-2020-01-01.db.bak", "muellbot-2020-1-1.db", "other-2020-01-01.db"}
	for _, n := range others {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("keep me"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// A folder with a matching name is left alone as well.
	if err := os.Mkdir(filepath.Join(dir, "muellbot-2020-02-02.db"), 0o755); err != nil {
		t.Fatal(err)
	}
	// An old backup and a crash leftover.
	os.WriteFile(filepath.Join(dir, "muellbot-2020-03-03.db"), []byte("old"), 0o644)
	os.WriteFile(filepath.Join(dir, "muellbot-2020-03-03.db.tmp"), []byte("half"), 0o644)

	start := time.Date(2031, 6, 1, 3, 30, 0, 0, time.UTC)
	for i := 0; i < 10; i++ {
		if _, err := s.Backup(ctx, dir, start.AddDate(0, 0, i), 7); err != nil {
			t.Fatalf("Backup day %d: %v", i, err)
		}
	}
	var got []string
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		got = append(got, e.Name())
	}
	has := func(n string) bool {
		for _, g := range got {
			if g == n {
				return true
			}
		}
		return false
	}
	for _, n := range others {
		if !has(n) {
			t.Errorf("%s was deleted but is not ours", n)
		}
	}
	if !has("muellbot-2020-02-02.db") {
		t.Error("folder was removed")
	}
	if has("muellbot-2020-03-03.db.tmp") {
		t.Error("crash leftover not cleaned")
	}
	ours := 0
	for _, g := range got {
		if backupFile.MatchString(g) {
			if fi, err := os.Stat(filepath.Join(dir, g)); err == nil && fi.IsDir() {
				continue
			}
			ours++
		}
	}
	if ours != 7 {
		t.Fatalf("%d backups left (%v), want 7", ours, got)
	}
	for i := 3; i < 10; i++ { // days 3..9 are the newest seven
		if n := "muellbot-" + start.AddDate(0, 0, i).Format("2006-01-02") + ".db"; !has(n) {
			t.Errorf("newest backup %s missing", n)
		}
	}
	if has("muellbot-2031-06-01.db") || has("muellbot-2020-03-03.db") {
		t.Error("old backups were not rotated out")
	}
}

func TestOptimizeCheckpointAndWALSize(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "w.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	newChat(t, s, 1)
	if n, err := WALSize(path); err != nil || n <= 0 {
		t.Fatalf("WALSize = %d, %v; want > 0 after a write", n, err)
	}
	if err := s.Optimize(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.WALCheckpoint(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := WALSize(path); err != nil || n != 0 {
		t.Fatalf("WALSize after TRUNCATE checkpoint = %d, %v; want 0", n, err)
	}
	if n, err := WALSize(filepath.Join(t.TempDir(), "none.db")); err != nil || n != 0 {
		t.Fatalf("WALSize of a missing file = %d, %v; want 0", n, err)
	}
}
