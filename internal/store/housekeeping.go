package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// How long things are kept (PLAN.md §5.6).
const (
	keepPickupsDays  = 30  // past pickup days are of no use to anybody
	keepLogDays      = 180 // reminder_log and pickup_notices; the totals live on in stats_daily
	keepInactiveDays = 180 // chats that blocked the bot: long enough for somebody to come back
	keepUnusedDays   = 30  // addresses nobody follows (anymore)
)

// batchSize is how many rows one DELETE removes. The database has ONE writer connection,
// so a huge DELETE would freeze every button press until it is done. Many small deletes
// let the other writers slip in between. (A variable, so that tests can make it tiny.)
var batchSize = 1000

// chatBatchSize is smaller because deleting a chat cascades into many tables.
var chatBatchSize = 100

// HousekeepCounts says how many rows each cleanup step removed (for one INFO log line).
type HousekeepCounts struct {
	Pickups       int64
	ReminderLog   int64
	PickupNotices int64
	Sessions      int64
	CopyTokens    int64
	Addresses     int64
	Chats         int64
}

// Housekeep is the nightly cleanup (PLAN.md §5.6). Every step runs in its own short
// transactions, so a failure in one step leaves the earlier ones done. It stops at the
// first error and returns what it managed so far.
func (s *Store) Housekeep(ctx context.Context, now time.Time) (HousekeepCounts, error) {
	var c HousekeepCounts
	var err error

	// "day" columns are plain 'YYYY-MM-DD' text, so a text comparison with the cutoff day works.
	pickupCutoff := now.AddDate(0, 0, -keepPickupsDays).Format("2006-01-02")
	logCutoff := now.AddDate(0, 0, -keepLogDays)

	// Pickups: the sub-select finds a batch through the pickups_day index; deleting by the
	// full primary key afterwards is then a direct lookup per row.
	if c.Pickups, err = s.deleteBatched(ctx, `
		DELETE FROM pickups WHERE (address_key, day, type_bit) IN
			(SELECT address_key, day, type_bit FROM pickups WHERE day < ? LIMIT ?)`,
		pickupCutoff); err != nil {
		return c, fmt.Errorf("delete old pickups: %w", err)
	}
	if c.ReminderLog, err = s.deleteBatched(ctx, `
		DELETE FROM reminder_log WHERE (reminder_id, pickup_day) IN
			(SELECT reminder_id, pickup_day FROM reminder_log WHERE sent_at < ? LIMIT ?)`,
		logCutoff.Unix()); err != nil {
		return c, fmt.Errorf("delete old reminder_log: %w", err)
	}
	if c.PickupNotices, err = s.deleteBatched(ctx, `
		DELETE FROM pickup_notices WHERE (chat_id, pickup_day) IN
			(SELECT chat_id, pickup_day FROM pickup_notices WHERE pickup_day < ? LIMIT ?)`,
		logCutoff.Format("2006-01-02")); err != nil {
		return c, fmt.Errorf("delete old pickup_notices: %w", err)
	}
	if c.Sessions, c.CopyTokens, err = s.CleanupEphemeral(ctx, now); err != nil {
		return c, err
	}
	// Chats BEFORE addresses: deleting a chat can make its address unused, and this order
	// marks it (unused_since = now). It is then removed 30 days later, not today.
	if c.Chats, err = s.deleteInactiveChats(ctx, now); err != nil {
		return c, fmt.Errorf("delete inactive chats: %w", err)
	}
	// Only addresses without ANY chat_sources row: that table's foreign key has no
	// ON DELETE rule, so the database would refuse to delete a used address anyway, and the
	// NOT EXISTS makes sure we never even try.
	if c.Addresses, err = s.deleteBatched(ctx, `
		DELETE FROM addresses WHERE address_key IN
			(SELECT a.address_key FROM addresses a
			 WHERE a.unused_since IS NOT NULL AND a.unused_since < ?
			   AND NOT EXISTS (SELECT 1 FROM chat_sources cs WHERE cs.address_key = a.address_key)
			 LIMIT ?)`,
		now.AddDate(0, 0, -keepUnusedDays).Unix()); err != nil {
		return c, fmt.Errorf("delete unused addresses: %w", err)
	}
	return c, nil
}

// CleanupEphemeral removes expired wizard sessions and copy tokens. It is cheap (both
// tables have an expiry index or are tiny), so the housekeeping loop runs it hourly.
func (s *Store) CleanupEphemeral(ctx context.Context, now time.Time) (sessions, tokens int64, err error) {
	if sessions, err = s.DeleteExpiredSessions(ctx, now); err != nil {
		return 0, 0, fmt.Errorf("delete expired sessions: %w", err)
	}
	if tokens, err = s.DeleteExpiredCopyTokens(ctx, now); err != nil {
		return sessions, 0, fmt.Errorf("delete expired copy tokens: %w", err)
	}
	return sessions, tokens, nil
}

// DeleteExpiredCopyTokens removes "copy my settings" tokens that ran out.
func (s *Store) DeleteExpiredCopyTokens(ctx context.Context, now time.Time) (int64, error) {
	res, err := s.W.ExecContext(ctx, "DELETE FROM copy_tokens WHERE expires_at <= ?", now.Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// deleteBatched runs a DELETE of the form "... LIMIT ?" again and again until a run removes
// fewer rows than the limit. cutoff is the first argument; the limit is added as the second.
// Between the runs the writer connection is free for others, and a cancelled context stops it.
func (s *Store) deleteBatched(ctx context.Context, query string, cutoff any) (int64, error) {
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		res, err := s.W.ExecContext(ctx, query, cutoff, batchSize)
		if err != nil {
			return total, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, err
		}
		total += n
		if n < int64(batchSize) {
			return total, nil
		}
	}
}

// deleteInactiveChats removes chats that have been unreachable (active = 0) for more than
// keepInactiveDays, together with everything that belongs to them: foreign keys with
// ON DELETE CASCADE take care of sources, reminders, notices, sessions and so on.
func (s *Store) deleteInactiveChats(ctx context.Context, now time.Time) (int64, error) {
	cutoff := now.AddDate(0, 0, -keepInactiveDays).Unix()
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		n, err := s.deleteChatBatch(ctx, cutoff, now)
		total += n
		if err != nil {
			return total, err
		}
		if n < int64(chatBatchSize) {
			return total, nil
		}
	}
}

func (s *Store) deleteChatBatch(ctx context.Context, cutoff int64, now time.Time) (int64, error) {
	// One transaction: the chat list, the "address is now unused" marks and the delete must
	// agree with each other. The writer connection takes the write lock when the
	// transaction starts (see dsn), so nobody can reactivate a chat between select and delete.
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
		SELECT chat_id FROM chats
		WHERE active = 0 AND COALESCE(deactivated_at, created_at) < ?
		LIMIT ?`, cutoff, chatBatchSize)
	if err != nil {
		return 0, err
	}
	var ids []any
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	in := "(" + strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",") + ")"

	// Cascading deletes cannot set unused_since, so do it here for every address that
	// loses its last follower with this batch.
	args := append([]any{now.Unix()}, ids...)
	args = append(args, ids...)
	if _, err := tx.ExecContext(ctx, `
		UPDATE addresses SET unused_since = ?
		WHERE unused_since IS NULL
		  AND address_key IN (SELECT address_key FROM chat_sources WHERE chat_id IN `+in+`)
		  AND NOT EXISTS (SELECT 1 FROM chat_sources o
		                  WHERE o.address_key = addresses.address_key AND o.chat_id NOT IN `+in+`)`,
		args...); err != nil {
		return 0, err
	}
	// active = 0 again in the delete itself, as a second safety net: an active chat is never removed.
	res, err := tx.ExecContext(ctx, "DELETE FROM chats WHERE active = 0 AND chat_id IN "+in, ids...)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// backupFile matches exactly the names Backup creates. Rotation only ever deletes files that
// match, so a wrongly configured backup folder (say, the data folder itself) cannot lose
// anything else.
var (
	backupFile    = regexp.MustCompile(`^muellbot-\d{4}-\d{2}-\d{2}\.db$`)
	backupTmpFile = regexp.MustCompile(`^muellbot-\d{4}-\d{2}-\d{2}\.db\.tmp$`)
)

// Backup writes a consistent copy of the live database to dir/muellbot-YYYY-MM-DD.db and
// deletes all but the newest `keep` backups (PLAN.md §5.6). The bot keeps running meanwhile.
//
// It uses a read-only-pool connection: VACUUM INTO only reads the source, so the single writer
// connection stays free and buttons keep working while a big database is copied.
// A second call on the same day replaces that day's file.
//
// If the copy was made but cleaning up old files failed, it returns the path AND the error.
func (s *Store) Backup(ctx context.Context, dir string, now time.Time, keep int) (string, error) {
	if keep < 1 {
		keep = 1
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create backup directory: %w", err)
	}
	final := filepath.Join(dir, "muellbot-"+now.Format("2006-01-02")+".db")
	// VACUUM INTO refuses to write into an existing file. So write to a temporary name
	// and rename it afterwards: the rename replaces a same-day file in one step, and a
	// crash in between never leaves a half-written file under the real name.
	tmp := final + ".tmp"
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("remove old temporary backup: %w", err)
	}
	// The file name goes in as a bound parameter, so no quoting problems with odd paths.
	if err := s.vacuumInto(ctx, tmp); err != nil {
		os.Remove(tmp)
		return "", fmt.Errorf("vacuum into backup file: %w", err)
	}
	if err := os.Rename(tmp, final); err != nil {
		os.Remove(tmp)
		return "", fmt.Errorf("move backup into place: %w", err)
	}
	return final, rotateBackups(dir, keep)
}

// vacuumInto copies the database into a new file using one connection of the read-only pool.
// Those connections have PRAGMA query_only on, which also forbids VACUUM INTO even though it
// only writes to the OTHER file. So this one connection is switched to writable for the copy
// and switched back afterwards. If switching back fails, the connection is thrown away
// instead of going back into the pool, so a reader can never stay writable.
func (s *Store) vacuumInto(ctx context.Context, target string) (err error) {
	conn, err := s.R.Conn(ctx)
	if err != nil {
		return err
	}
	restored := false
	defer func() {
		if !restored {
			// Hand the connection back as "bad": database/sql then closes it.
			conn.Raw(func(any) error { return driver.ErrBadConn })
		}
		conn.Close()
	}()
	if _, err := conn.ExecContext(ctx, "PRAGMA query_only = 0"); err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx, "VACUUM INTO ?", target)
	if _, e2 := conn.ExecContext(context.WithoutCancel(ctx), "PRAGMA query_only = 1"); e2 == nil {
		restored = true
	}
	return err
}

// rotateBackups keeps the newest `keep` files that match our name pattern. The date is in
// the file name in a sortable format, so sorting names sorts by age.
func rotateBackups(dir string, keep int) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("list backups: %w", err)
	}
	var names []string
	var errs []error
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue // never touch folders or links
		}
		switch {
		case backupFile.MatchString(e.Name()):
			names = append(names, e.Name())
		case backupTmpFile.MatchString(e.Name()):
			// Left over from a crash during an earlier backup.
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
				errs = append(errs, err)
			}
		}
	}
	sort.Strings(names)
	for len(names) > keep {
		if err := os.Remove(filepath.Join(dir, names[0])); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
		names = names[1:]
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("remove old backups: %w", err)
	}
	return nil
}

// Optimize lets SQLite refresh its query statistics (PLAN.md §5.4). Cheap; run it daily.
func (s *Store) Optimize(ctx context.Context) error {
	_, err := s.W.ExecContext(ctx, "PRAGMA optimize")
	return err
}

// WALCheckpoint copies the write-ahead log back into the main file and shrinks it.
// SQLite does this by itself, but the log file only shrinks again when there is a moment
// without readers; doing it nightly keeps the WAL size on the status page small.
func (s *Store) WALCheckpoint(ctx context.Context) error {
	// The pragma returns one row (busy, log frames, checkpointed frames); we don't need it.
	var busy, logFrames, done int
	err := s.W.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logFrames, &done)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return nil
}

// WALSize returns the size in bytes of the write-ahead log next to the database file
// (0 if there is none). The status page shows it: a log that keeps growing means that
// checkpoints are not getting through.
func WALSize(dbPath string) (int64, error) {
	fi, err := os.Stat(dbPath + "-wal")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	return fi.Size(), nil
}
