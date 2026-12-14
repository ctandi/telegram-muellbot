package store

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"time"
)

// This file holds the queries behind the status page (PLAN.md §8.1). Everything here returns
// TOTALS only: counts per town, per service, per day. Never an address, a name or a chat ID,
// because the page has no login. The page asks for them at most once a minute (it caches the
// result), so none of these is a "hot" query.

// NameCount is one row of a "how many per X" table.
type NameCount struct {
	Name  string
	Count int
}

// DayCount is one bar of a chart.
type DayCount struct {
	Day   string // "YYYY-MM-DD"
	Count int
}

// UserStats are the numbers under "Nutzer".
type UserStats struct {
	Active      int
	Private     int
	Groups      int
	Deactivated int
	Total       int
	Paused      int // active chats whose reminders are paused right now
	New7        int // chats created in the last 7 days
	New30       int
}

// ProviderRow is the health of one data source, computed from the schedules we follow.
type ProviderRow struct {
	Provider     string
	Addresses    int    // schedules somebody follows
	LastOKAt     int64  // newest successful fetch, 0 = never
	Failing      int    // schedules whose last fetch failed
	MaxFails     int    // the longest run of failures in a row
	LastError    string // an error class ("timeout", "not_found", ...), never an address
	DataUntilMin string // the earliest end of any schedule's dates
	DataUntilMax string
	Waiting      int        // schedules waiting for the provider to publish (reason 'wait')
	Planned      []DayCount // fetches planned for the next 14 days
	State        ProviderState
}

// TableSizes are the row counts of the main tables.
type TableSizes struct {
	Chats, Addresses, Pickups, Reminders, ReminderLog, Notices int
}

// Dashboard is everything the status page shows that comes from the database.
type Dashboard struct {
	Users        UserStats
	ByArea       []NameCount // active, set-up chats per area_id
	BySource     []NameCount // chats per provider (a chat with two services counts for both)
	UnsureChats  int         // chats with a service choice that is still unsettled
	NewPerDay    []DayCount  // new chats, last 30 days (every day present)
	WindowLoad   [24]int     // enabled reminders per one-hour window
	DoneRate     DoneRate
	Rotation     RotationStats
	NoDates14    int      // followed schedules with no pickup in the next 14 days
	UnknownLabel []string // raw labels the bot could not classify (from the cities' own sites)
	Providers    []ProviderRow
	Tables       TableSizes
}

// DoneRate is the share of pickup days (last 7 days) that someone marked as done.
type DoneRate struct{ Days, Done int }

// RotationStats describes the groups that use the duty rotation.
type RotationStats struct{ Groups, Members int }

// Dashboard collects the database part of the status page. now and loc decide what "today" is.
func (s *Store) Dashboard(ctx context.Context, now time.Time, loc *time.Location, otherBit int) (Dashboard, error) {
	var d Dashboard
	today := now.In(loc).Format("2006-01-02")

	err := s.R.QueryRowContext(ctx, `
		SELECT COUNT(*),
		       COALESCE(SUM(active = 1), 0),
		       COALESCE(SUM(active = 1 AND type = 'private'), 0),
		       COALESCE(SUM(active = 1 AND type IN ('group', 'supergroup')), 0),
		       COALESCE(SUM(active = 0), 0),
		       COALESCE(SUM(active = 1 AND paused_until IS NOT NULL AND paused_until > ?1), 0),
		       COALESCE(SUM(created_at >= ?2), 0),
		       COALESCE(SUM(created_at >= ?3), 0)
		FROM chats`, now.Unix(), now.AddDate(0, 0, -7).Unix(), now.AddDate(0, 0, -30).Unix()).
		Scan(&d.Users.Total, &d.Users.Active, &d.Users.Private, &d.Users.Groups, &d.Users.Deactivated,
			&d.Users.Paused, &d.Users.New7, &d.Users.New30)
	if err != nil {
		return d, err
	}

	if d.ByArea, err = s.nameCounts(ctx, `
		SELECT area_id, COUNT(*) FROM chats
		WHERE active = 1 AND setup_done = 1 AND area_id IS NOT NULL
		GROUP BY area_id ORDER BY COUNT(*) DESC, area_id`); err != nil {
		return d, err
	}
	if d.BySource, err = s.nameCounts(ctx, `
		SELECT substr(cs.address_key, 1, instr(cs.address_key, ':') - 1) AS p, COUNT(DISTINCT cs.chat_id)
		FROM chat_sources cs JOIN chats c ON c.chat_id = cs.chat_id
		WHERE c.active = 1 GROUP BY p ORDER BY COUNT(DISTINCT cs.chat_id) DESC, p`); err != nil {
		return d, err
	}
	if err = s.R.QueryRowContext(ctx, `
		SELECT COUNT(DISTINCT cs.chat_id) FROM chat_sources cs JOIN chats c ON c.chat_id = cs.chat_id
		WHERE c.active = 1 AND cs.unsure = 1`).Scan(&d.UnsureChats); err != nil {
		return d, err
	}

	// New chats per day: every one of the last 30 days gets a bar, also the empty ones.
	created := map[string]int{}
	rows, err := s.R.QueryContext(ctx, "SELECT created_at FROM chats WHERE created_at >= ?", now.AddDate(0, 0, -30).Unix())
	if err != nil {
		return d, err
	}
	for rows.Next() {
		var at int64
		if err := rows.Scan(&at); err != nil {
			rows.Close()
			return d, err
		}
		created[time.Unix(at, 0).In(loc).Format("2006-01-02")]++
	}
	rows.Close()
	d.NewPerDay = Days(now, loc, 30, created)

	// Which one-hour windows are popular.
	wrows, err := s.R.QueryContext(ctx, `
		SELECT r.window_start_min / 60, COUNT(*)
		FROM reminders r JOIN chats c ON c.chat_id = r.chat_id
		WHERE r.enabled = 1 AND c.active = 1 GROUP BY 1`)
	if err != nil {
		return d, err
	}
	for wrows.Next() {
		var h, n int
		if err := wrows.Scan(&h, &n); err != nil {
			wrows.Close()
			return d, err
		}
		if h >= 0 && h < 24 {
			d.WindowLoad[h] = n
		}
	}
	wrows.Close()

	// Done rate: pickup days of the last 7 days that already passed.
	if err = s.R.QueryRowContext(ctx, `
		SELECT COUNT(*), COALESCE(SUM(done_at IS NOT NULL), 0) FROM pickup_notices
		WHERE pickup_day >= ?1 AND pickup_day < ?2`,
		now.AddDate(0, 0, -7).In(loc).Format("2006-01-02"), today).Scan(&d.DoneRate.Days, &d.DoneRate.Done); err != nil {
		return d, err
	}
	if err = s.R.QueryRowContext(ctx, "SELECT COUNT(DISTINCT chat_id), COUNT(*) FROM rotation_members").
		Scan(&d.Rotation.Groups, &d.Rotation.Members); err != nil {
		return d, err
	}

	// Data coverage: schedules that would send no reminder in the next two weeks.
	if err = s.R.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM addresses a
		WHERE a.unused_since IS NULL
		  AND NOT EXISTS (SELECT 1 FROM pickups p WHERE p.address_key = a.address_key AND p.day BETWEEN ?1 AND ?2)`,
		today, now.AddDate(0, 0, 14).In(loc).Format("2006-01-02")).Scan(&d.NoDates14); err != nil {
		return d, err
	}
	lrows, err := s.R.QueryContext(ctx, `
		SELECT DISTINCT raw_label FROM pickups WHERE type_bit = ?1 AND day >= ?2 ORDER BY raw_label LIMIT 20`,
		otherBit, now.AddDate(0, 0, -30).In(loc).Format("2006-01-02"))
	if err != nil {
		return d, err
	}
	for lrows.Next() {
		var l string
		if err := lrows.Scan(&l); err != nil {
			lrows.Close()
			return d, err
		}
		d.UnknownLabel = append(d.UnknownLabel, l)
	}
	lrows.Close()

	if d.Providers, err = s.providerRows(ctx, now, loc); err != nil {
		return d, err
	}
	for _, q := range []struct {
		sql string
		dst *int
	}{
		{"SELECT COUNT(*) FROM chats", &d.Tables.Chats},
		{"SELECT COUNT(*) FROM addresses", &d.Tables.Addresses},
		{"SELECT COUNT(*) FROM pickups", &d.Tables.Pickups},
		{"SELECT COUNT(*) FROM reminders", &d.Tables.Reminders},
		{"SELECT COUNT(*) FROM reminder_log", &d.Tables.ReminderLog},
		{"SELECT COUNT(*) FROM pickup_notices", &d.Tables.Notices},
	} {
		if err = s.R.QueryRowContext(ctx, q.sql).Scan(q.dst); err != nil {
			return d, err
		}
	}
	return d, nil
}

func (s *Store) nameCounts(ctx context.Context, query string) ([]NameCount, error) {
	rows, err := s.R.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NameCount
	for rows.Next() {
		var n NameCount
		if err := rows.Scan(&n.Name, &n.Count); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// Days returns n bars ending today, oldest first, with 0 for days that have no entry.
func Days(now time.Time, loc *time.Location, n int, counts map[string]int) []DayCount {
	out := make([]DayCount, 0, n)
	today := now.In(loc)
	for i := n - 1; i >= 0; i-- {
		day := today.AddDate(0, 0, -i).Format("2006-01-02")
		out = append(out, DayCount{Day: day, Count: counts[day]})
	}
	return out
}

func (s *Store) providerRows(ctx context.Context, now time.Time, loc *time.Location) ([]ProviderRow, error) {
	rows, err := s.R.QueryContext(ctx, `
		SELECT provider, COUNT(*), COALESCE(MAX(last_fetch_ok_at), 0), COALESCE(SUM(fail_count > 0), 0),
		       COALESCE(MAX(fail_count), 0), COALESCE(MIN(data_until), ''), COALESCE(MAX(data_until), ''),
		       COALESCE(SUM(refresh_reason = 'wait'), 0)
		FROM addresses WHERE unused_since IS NULL GROUP BY provider ORDER BY provider`)
	if err != nil {
		return nil, err
	}
	var out []ProviderRow
	for rows.Next() {
		var p ProviderRow
		if err := rows.Scan(&p.Provider, &p.Addresses, &p.LastOKAt, &p.Failing, &p.MaxFails, &p.DataUntilMin, &p.DataUntilMax, &p.Waiting); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		p := &out[i]
		if p.State, err = s.GetProviderState(ctx, p.Provider); err != nil {
			return nil, err
		}
		// The error is an error class word (the refresher stores no URLs or addresses).
		_ = s.R.QueryRowContext(ctx, `
			SELECT COALESCE(last_fetch_err, '') FROM addresses
			WHERE provider = ? AND fail_count > 0 AND unused_since IS NULL ORDER BY fail_count DESC LIMIT 1`, p.Provider).Scan(&p.LastError)

		// Planned fetches: one bar per day for the next 14 days (this shows the spreading, PLAN.md §3.5).
		planned := map[string]int{}
		prow, err := s.R.QueryContext(ctx, `
			SELECT next_refresh_at FROM addresses
			WHERE provider = ?1 AND next_refresh_at IS NOT NULL AND next_refresh_at < ?2 AND unused_since IS NULL`,
			p.Provider, now.AddDate(0, 0, 14).Unix())
		if err != nil {
			return nil, err
		}
		for prow.Next() {
			var at int64
			if err := prow.Scan(&at); err != nil {
				prow.Close()
				return nil, err
			}
			day := time.Unix(at, 0).In(loc)
			if day.Before(now) {
				day = now.In(loc) // overdue: counts as "today"
			}
			planned[day.Format("2006-01-02")]++
		}
		prow.Close()
		today := now.In(loc)
		for k := 0; k < 14; k++ {
			day := today.AddDate(0, 0, k).Format("2006-01-02")
			p.Planned = append(p.Planned, DayCount{Day: day, Count: planned[day]})
		}
	}
	return out, nil
}

// CountChatsWithBinInAreas counts active, set-up chats in the given areas that want a bin (bit).
// It is used for "Remondis empties the yellow bin in these towns: N chats".
func (s *Store) CountChatsWithBinInAreas(ctx context.Context, areaIDs []string, bit int) (int, error) {
	if len(areaIDs) == 0 {
		return 0, nil
	}
	args := []any{bit}
	for _, a := range areaIDs {
		args = append(args, a)
	}
	var n int
	err := s.R.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM chats
		WHERE active = 1 AND setup_done = 1 AND types_mask & ?1 != 0 AND area_id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(areaIDs)), ",")+`)`, args...).Scan(&n)
	return n, err
}

// numbered returns "?3,?4,?5" for numbered(3, 3): placeholders that cannot clash with ?1 and ?2.
func numbered(first, n int) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = "?" + strconv.Itoa(first+i)
	}
	return strings.Join(parts, ",")
}

// CountMissingBinDates counts schedules (followed by active chats in the given areas, wanting
// the bin) that have NO date for that bin from fromDay on. For the Remondis yellow bin this is
// the coverage check of PLAN.md §3.8: aha must keep delivering those dates.
func (s *Store) CountMissingBinDates(ctx context.Context, areaIDs []string, bit int, fromDay string) (int, error) {
	if len(areaIDs) == 0 {
		return 0, nil
	}
	args := []any{bit, fromDay}
	for _, a := range areaIDs {
		args = append(args, a)
	}
	var n int
	err := s.R.QueryRowContext(ctx, `
		SELECT COUNT(DISTINCT cs.address_key) FROM chat_sources cs JOIN chats c ON c.chat_id = cs.chat_id
		WHERE c.active = 1 AND c.setup_done = 1 AND cs.types_mask & ?1 != 0
		  AND c.area_id IN (`+numbered(3, len(areaIDs))+`)
		  AND NOT EXISTS (SELECT 1 FROM pickups p WHERE p.address_key = cs.address_key AND p.type_bit & ?1 != 0 AND p.day >= ?2)`,
		args...).Scan(&n)
	return n, err
}

// StatSeries returns a counter for each of the last n days (oldest first).
func (s *Store) StatSeries(ctx context.Context, now time.Time, loc *time.Location, n int, key string) ([]DayCount, error) {
	from := now.In(loc).AddDate(0, 0, -(n - 1)).Format("2006-01-02")
	rows, err := s.R.QueryContext(ctx, "SELECT day, count FROM stats_daily WHERE key = ? AND day >= ?", key, from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[string]int{}
	for rows.Next() {
		var day string
		var c int
		if err := rows.Scan(&day, &c); err != nil {
			return nil, err
		}
		m[day] = c
	}
	return Days(now, loc, n, m), rows.Err()
}

// SumDays adds up the last n days of a series.
func SumDays(series []DayCount, n int) int {
	if n > len(series) {
		n = len(series)
	}
	total := 0
	for _, d := range series[len(series)-n:] {
		total += d.Count
	}
	return total
}

// SetCityRequestStatus sets the status of a requested city (open | planned | done | declined).
func (s *Store) SetCityRequestStatus(ctx context.Context, cityNorm, status string, now time.Time) error {
	_, err := s.W.ExecContext(ctx, `
		INSERT INTO city_request_status (city_norm, status, updated_at) VALUES (?, ?, ?)
		ON CONFLICT (city_norm) DO UPDATE SET status = excluded.status, updated_at = excluded.updated_at`,
		cityNorm, status, now.Unix())
	return err
}

// SortNameCounts orders by count (high first), then by name; used after names were translated.
func SortNameCounts(l []NameCount) {
	sort.SliceStable(l, func(i, j int) bool {
		if l[i].Count != l[j].Count {
			return l[i].Count > l[j].Count
		}
		return l[i].Name < l[j].Name
	})
}
