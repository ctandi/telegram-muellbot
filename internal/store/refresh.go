package store

import (
	"context"
	"database/sql"
	"time"
)

// This file holds everything the refresh code (internal/refresher) needs from the
// database (PLAN.md §3.5, §5.5). The refresher decides WHEN and WHAT; this file only
// reads and writes. No transaction is ever open while a provider is being called.

// DueAddress is one schedule in the refresh queue.
type DueAddress struct {
	Key           string
	Provider      string
	ParamsJSON    string
	City          string
	DataUntil     string // "YYYY-MM-DD", "" if unknown
	Reason        string // new | horizon | verify | retry | wait | bulk
	FailCount     int
	NextRefreshAt int64 // unix seconds, 0 = none (waiting)
}

const dueSQL = `
	SELECT address_key, provider, params_json, city, COALESCE(data_until, ''), refresh_reason, fail_count, next_refresh_at
	FROM addresses
	WHERE provider = ?1 AND next_refresh_at <= ?2 AND unused_since IS NULL
	ORDER BY next_refresh_at
	LIMIT ?3`

// DueAddresses returns the schedules of one provider whose next_refresh_at has passed,
// oldest first. Schedules nobody follows (unused_since set) are skipped: fetching them
// would only waste the provider's goodwill. Index: addresses_refresh.
func (s *Store) DueAddresses(ctx context.Context, provider string, now time.Time, limit int) ([]DueAddress, error) {
	rows, err := s.R.QueryContext(ctx, dueSQL, provider, now.Unix(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DueAddress
	for rows.Next() {
		var d DueAddress
		if err := rows.Scan(&d.Key, &d.Provider, &d.ParamsJSON, &d.City, &d.DataUntil, &d.Reason, &d.FailCount, &d.NextRefreshAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

const addressInfoSQL = `
	SELECT address_key, provider, params_json, city, COALESCE(data_until, ''), refresh_reason, fail_count, COALESCE(next_refresh_at, 0)
	FROM addresses WHERE address_key = ?`

// GetAddressInfo loads one schedule by key. ok is false if it does not exist.
func (s *Store) GetAddressInfo(ctx context.Context, key string) (d DueAddress, ok bool, err error) {
	err = s.R.QueryRowContext(ctx, addressInfoSQL, key).
		Scan(&d.Key, &d.Provider, &d.ParamsJSON, &d.City, &d.DataUntil, &d.Reason, &d.FailCount, &d.NextRefreshAt)
	if err != nil {
		if isNoRows(err) {
			return DueAddress{}, false, nil
		}
		return DueAddress{}, false, err
	}
	return d, true, nil
}

// FetchPlan is what the planner decided for the next fetch of one schedule.
type FetchPlan struct {
	Reason string    // horizon | verify | wait
	At     time.Time // zero = no fetch planned (stored as NULL, used for "wait")
}

func (p FetchPlan) unix() any {
	if p.At.IsZero() {
		return nil
	}
	return p.At.Unix()
}

// SetNextRefresh overwrites a schedule's plan, e.g. right after the bot stored a new
// schedule (the 28–42 day default of SavePickups may be later than the dates last).
func (s *Store) SetNextRefresh(ctx context.Context, key string, plan FetchPlan) error {
	_, err := s.W.ExecContext(ctx,
		"UPDATE addresses SET next_refresh_at = ?, refresh_reason = ? WHERE address_key = ?", plan.unix(), plan.Reason, key)
	return err
}

// FetchOK describes one successful fetch to be stored.
type FetchOK struct {
	Key      string
	Provider string
	Pickups  []PickupRow
	Now      time.Time
	Today    string // local date "YYYY-MM-DD": days from here on count as "the future"
	Plan     FetchPlan
}

// FetchOKResult reports what the write changed.
type FetchOKResult struct {
	DataUntil       string
	Changed         bool   // dates we already knew for the future are different now
	PublishedBefore string // provider_state.published_until before and after
	PublishedAfter  string
}

// ApplyFetchOK stores a successful fetch in ONE short transaction: it replaces the
// schedule's future dates, notes when the dates end, resets the failure counters, plans
// the next fetch, and remembers how far the provider has published.
//
// Only days from Today on are replaced. Older rows stay, because a reminder that is
// sent late (catch-up) may still need yesterday's pickup.
//
// Change detection (PLAN.md §3.5): for the days both the old and the new list cover,
// a different set of bins on any day counts as "changed". Days beyond the shorter of
// the two lists are ignored, so a provider that simply publishes further ahead does not
// look like a change.
func (s *Store) ApplyFetchOK(ctx context.Context, in FetchOK) (FetchOKResult, error) {
	var res FetchOKResult
	for _, p := range in.Pickups {
		if p.Day > res.DataUntil {
			res.DataUntil = p.Day
		}
	}
	now := in.Now.Unix()

	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	defer tx.Rollback()

	// Old future dates, for change detection.
	old := map[string]int{} // day -> OR of bits
	oldMax := ""
	rows, err := tx.QueryContext(ctx,
		"SELECT day, type_bit FROM pickups WHERE address_key = ? AND day >= ?", in.Key, in.Today)
	if err != nil {
		return res, err
	}
	for rows.Next() {
		var day string
		var bit int
		if err := rows.Scan(&day, &bit); err != nil {
			rows.Close()
			return res, err
		}
		old[day] |= bit
		if day > oldMax {
			oldMax = day
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, err
	}
	fresh := map[string]int{}
	for _, p := range in.Pickups {
		if p.Day >= in.Today {
			fresh[p.Day] |= p.TypeBit
		}
	}
	if len(old) > 0 {
		cmpTo := oldMax
		if res.DataUntil < cmpTo {
			cmpTo = res.DataUntil
		}
		for day, bits := range old {
			if day <= cmpTo && fresh[day] != bits {
				res.Changed = true
			}
		}
		for day, bits := range fresh {
			if day <= cmpTo && old[day] != bits {
				res.Changed = true
			}
		}
	}

	var changedAt any
	if res.Changed {
		changedAt = now
	}
	r, err := tx.ExecContext(ctx, `
		UPDATE addresses SET
			data_until       = NULLIF(?, ''),
			last_fetch_ok_at = ?,
			last_fetch_err   = NULL,
			fail_count       = 0,
			next_refresh_at  = ?,
			refresh_reason   = ?,
			last_changed_at  = COALESCE(?, last_changed_at)
		WHERE address_key = ?`,
		res.DataUntil, now, in.Plan.unix(), in.Plan.Reason, changedAt, in.Key)
	if err != nil {
		return res, err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		// The schedule was deleted while we were fetching (nightly cleanup). Nothing to store.
		return res, nil
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM pickups WHERE address_key = ? AND day >= ?", in.Key, in.Today); err != nil {
		return res, err
	}
	stmt, err := tx.PrepareContext(ctx,
		"INSERT OR REPLACE INTO pickups (address_key, day, type_bit, raw_label, shifted) VALUES (?, ?, ?, ?, ?)")
	if err != nil {
		return res, err
	}
	defer stmt.Close()
	for _, p := range in.Pickups {
		shifted := 0
		if p.Shifted {
			shifted = 1
		}
		if _, err := stmt.ExecContext(ctx, in.Key, p.Day, p.TypeBit, p.RawLabel, shifted); err != nil {
			return res, err
		}
	}

	// Provider state: how far has this provider published, and a success ends a failure streak.
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(published_until, '') FROM provider_state WHERE provider = ?", in.Provider).
		Scan(&res.PublishedBefore); err != nil && !isNoRows(err) {
		return res, err
	}
	res.PublishedAfter = res.PublishedBefore
	if res.DataUntil > res.PublishedAfter {
		res.PublishedAfter = res.DataUntil
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO provider_state (provider, published_until, consecutive_fails) VALUES (?, NULLIF(?, ''), 0)
		ON CONFLICT (provider) DO UPDATE SET
			published_until   = NULLIF(?, ''),
			consecutive_fails = 0`,
		in.Provider, res.PublishedAfter, res.PublishedAfter); err != nil {
		return res, err
	}
	return res, tx.Commit()
}

// RecordFetchFail notes a failed fetch: fail_count + 1, a SHORT error class (never the
// error text, which could contain an address), and the retry time chosen by the caller.
// The old dates stay untouched. It returns the new fail count.
func (s *Store) RecordFetchFail(ctx context.Context, key, errClass string, retryAt time.Time) (int, error) {
	var n int
	err := s.W.QueryRowContext(ctx, `
		UPDATE addresses SET
			fail_count      = fail_count + 1,
			last_fetch_err  = ?,
			next_refresh_at = ?,
			refresh_reason  = 'retry'
		WHERE address_key = ?
		RETURNING fail_count`, errClass, retryAt.Unix(), key).Scan(&n)
	if err != nil && isNoRows(err) {
		return 0, nil
	}
	return n, err
}

// ProviderState is the per-provider row: publication detection and circuit breaker.
type ProviderState struct {
	Provider        string
	ProbeAddressKey string
	PublishedUntil  string // furthest pickup day seen in any fetch, "" = unknown
	LastProbeAt     int64
	PausedUntil     int64 // circuit breaker, 0 = not paused
	ConsecutiveFail int
	NextRefreshAt   int64 // bulk providers only: when the one fetch for all addresses is due (0 = not planned yet)
}

// GetProviderState returns the provider's row (the zero value with only Provider set if
// there is none yet).
func (s *Store) GetProviderState(ctx context.Context, provider string) (ProviderState, error) {
	st := ProviderState{Provider: provider}
	var probe, pub sql.NullString
	var last, paused, next sql.NullInt64
	err := s.R.QueryRowContext(ctx, `
		SELECT probe_address_key, published_until, last_probe_at, paused_until, consecutive_fails, next_refresh_at
		FROM provider_state WHERE provider = ?`, provider).
		Scan(&probe, &pub, &last, &paused, &st.ConsecutiveFail, &next)
	if err != nil {
		if isNoRows(err) {
			return st, nil
		}
		return st, err
	}
	st.ProbeAddressKey, st.PublishedUntil = probe.String, pub.String
	st.LastProbeAt, st.PausedUntil, st.NextRefreshAt = last.Int64, paused.Int64, next.Int64
	return st, nil
}

// SetProviderBreaker stores the circuit breaker: how many different schedules failed in
// a row, and until when the provider is paused (zero time = not paused).
func (s *Store) SetProviderBreaker(ctx context.Context, provider string, fails int, pausedUntil time.Time) error {
	var p any
	if !pausedUntil.IsZero() {
		p = pausedUntil.Unix()
	}
	_, err := s.W.ExecContext(ctx, `
		INSERT INTO provider_state (provider, consecutive_fails, paused_until) VALUES (?, ?, ?)
		ON CONFLICT (provider) DO UPDATE SET consecutive_fails = excluded.consecutive_fails, paused_until = excluded.paused_until`,
		provider, fails, p)
	return err
}

// SetProbe remembers which schedule is the probe and when it was last asked.
func (s *Store) SetProbe(ctx context.Context, provider, addressKey string, at time.Time) error {
	_, err := s.W.ExecContext(ctx, `
		INSERT INTO provider_state (provider, probe_address_key, last_probe_at) VALUES (?, ?, ?)
		ON CONFLICT (provider) DO UPDATE SET probe_address_key = excluded.probe_address_key, last_probe_at = excluded.last_probe_at`,
		provider, addressKey, at.Unix())
	return err
}

const probeSQL = `
	SELECT a.address_key, a.provider, a.params_json, a.city, COALESCE(a.data_until, ''), a.refresh_reason, a.fail_count, COALESCE(a.next_refresh_at, 0)
	FROM addresses a
	JOIN chat_sources cs ON cs.address_key = a.address_key
	WHERE a.address_key >= ?1 AND a.address_key < ?2 AND a.provider = ?3 AND a.unused_since IS NULL
	GROUP BY a.address_key
	ORDER BY COUNT(*) DESC, a.address_key
	LIMIT 1`

// ProbeCandidate returns the best schedule to ask "has the provider published new dates?":
// the one that most chats follow (so the question is never wasted on a dead schedule).
// ok is false when the provider has no followed schedule. The address_key range uses
// the primary key: every key starts with "<provider>:" (PLAN.md §5.2).
func (s *Store) ProbeCandidate(ctx context.Context, provider string) (d DueAddress, ok bool, err error) {
	err = s.R.QueryRowContext(ctx, probeSQL, provider+":", provider+";", provider).
		Scan(&d.Key, &d.Provider, &d.ParamsJSON, &d.City, &d.DataUntil, &d.Reason, &d.FailCount, &d.NextRefreshAt)
	if err != nil {
		if isNoRows(err) {
			return DueAddress{}, false, nil
		}
		return DueAddress{}, false, err
	}
	return d, true, nil
}

// WaitingAddress is a schedule that waits for the provider to publish (refresh_reason 'wait').
type WaitingAddress struct {
	Key       string
	DataUntil string
}

const waitingSQL = `
	SELECT address_key, COALESCE(data_until, '')
	FROM addresses
	WHERE provider = ?1 AND next_refresh_at IS NULL AND refresh_reason = 'wait'
	ORDER BY data_until`

// WaitingAddresses lists the waiting schedules, most urgent (earliest end of data) first.
// Index: addresses_waiting. Unused schedules are included on purpose: if somebody follows
// one again later, it must not still be stuck in "wait".
func (s *Store) WaitingAddresses(ctx context.Context, provider string) ([]WaitingAddress, error) {
	rows, err := s.R.QueryContext(ctx, waitingSQL, provider)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WaitingAddress
	for rows.Next() {
		var w WaitingAddress
		if err := rows.Scan(&w.Key, &w.DataUntil); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// Release is one waiting schedule and the moment it may be fetched.
type Release struct {
	Key string
	At  time.Time
}

// ReleaseWaiting gives all the given waiting schedules their fetch time in ONE transaction.
// Only rows still in 'wait' are touched, so a schedule that was fetched in the meantime
// is not overwritten. It returns how many rows were released.
func (s *Store) ReleaseWaiting(ctx context.Context, rel []Release) (int, error) {
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `
		UPDATE addresses SET next_refresh_at = ?, refresh_reason = 'horizon'
		WHERE address_key = ? AND next_refresh_at IS NULL AND refresh_reason = 'wait'`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	n := 0
	for _, r := range rel {
		res, err := stmt.ExecContext(ctx, r.At.Unix(), r.Key)
		if err != nil {
			return 0, err
		}
		if c, _ := res.RowsAffected(); c > 0 {
			n++
		}
	}
	return n, tx.Commit()
}

// SetProviderNextRefresh stores when a bulk provider (one page for all addresses, e.g.
// Cederbaum) is fetched next. Zero time clears it.
func (s *Store) SetProviderNextRefresh(ctx context.Context, provider string, at time.Time) error {
	var v any
	if !at.IsZero() {
		v = at.Unix()
	}
	_, err := s.W.ExecContext(ctx, `
		INSERT INTO provider_state (provider, next_refresh_at) VALUES (?, ?)
		ON CONFLICT (provider) DO UPDATE SET next_refresh_at = excluded.next_refresh_at`, provider, v)
	return err
}

// FollowedAddresses returns the keys of one provider's schedules that somebody still
// follows. A bulk fetch brings dates for all of them in one request.
func (s *Store) FollowedAddresses(ctx context.Context, provider string) ([]DueAddress, error) {
	rows, err := s.R.QueryContext(ctx, `
		SELECT address_key, provider, params_json, city, COALESCE(data_until, ''), refresh_reason, fail_count, COALESCE(next_refresh_at, 0)
		FROM addresses WHERE provider = ? AND unused_since IS NULL`, provider)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DueAddress
	for rows.Next() {
		var d DueAddress
		if err := rows.Scan(&d.Key, &d.Provider, &d.ParamsJSON, &d.City, &d.DataUntil, &d.Reason, &d.FailCount, &d.NextRefreshAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
