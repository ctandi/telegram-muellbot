package store

import "context"

// AddStat adds n to a day's counter (table stats_daily). Counters are what the status page
// charts read; they stay after the detailed rows are cleaned up (PLAN.md §5.6).
// day is "YYYY-MM-DD" in the bot's time zone.
func (s *Store) AddStat(ctx context.Context, day, key string, n int) error {
	_, err := s.W.ExecContext(ctx, `
		INSERT INTO stats_daily (day, key, count) VALUES (?, ?, ?)
		ON CONFLICT (day, key) DO UPDATE SET count = count + excluded.count`, day, key, n)
	return err
}

// Stat returns a day's counter (0 if there is none).
func (s *Store) Stat(ctx context.Context, day, key string) (int, error) {
	var n int
	err := s.R.QueryRowContext(ctx, "SELECT count FROM stats_daily WHERE day = ? AND key = ?", day, key).Scan(&n)
	if err != nil {
		if isNoRows(err) {
			return 0, nil
		}
		return 0, err
	}
	return n, nil
}

// MetaGet reads a value from the small key/value table (e.g. scheduler_cursor).
func (s *Store) MetaGet(ctx context.Context, key string) (string, bool, error) {
	var v string
	err := s.R.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = ?", key).Scan(&v)
	if err != nil {
		if isNoRows(err) {
			return "", false, nil
		}
		return "", false, err
	}
	return v, true, nil
}

// MetaSet writes a value to the key/value table.
func (s *Store) MetaSet(ctx context.Context, key, value string) error {
	_, err := s.W.ExecContext(ctx, `
		INSERT INTO meta (key, value) VALUES (?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}
