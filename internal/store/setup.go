package store

import (
	"context"
	"database/sql"
	"sort"
	"strings"
	"time"
)

// Chat is one chat's settings as far as the setup wizard and the menu need them.
type Chat struct {
	ID           int64
	Type         string // private | group | supergroup
	Lang         string
	TZ           string
	ZIP          string
	AreaID       string
	AddressLabel string // shown only to this chat
	TypesMask    int    // bins the chat wants to hear about
	SetupDone    bool
	PausedUntil  int64 // 0 = not paused

	NagIntervalMin int  // follow-up interval in minutes, 0 = no follow-ups (used from M3)
	NagUntilMin    int  // no follow-ups after this time of day (minutes since midnight)
	SkipAfterDone  bool // no more reminders for a pickup after somebody pressed Done
}

// GetChat loads a chat. ok is false if the chat is unknown.
func (s *Store) GetChat(ctx context.Context, chatID int64) (c Chat, ok bool, err error) {
	var zip, area, label sql.NullString
	var paused sql.NullInt64
	var done, skip int
	err = s.R.QueryRowContext(ctx, `
		SELECT chat_id, type, lang, tz, zip, area_id, address_label, types_mask, setup_done, paused_until,
		       nag_interval_min, nag_until_min, skip_after_done
		FROM chats WHERE chat_id = ?`, chatID).
		Scan(&c.ID, &c.Type, &c.Lang, &c.TZ, &zip, &area, &label, &c.TypesMask, &done, &paused,
			&c.NagIntervalMin, &c.NagUntilMin, &skip)
	if err != nil {
		if isNoRows(err) {
			return Chat{}, false, nil
		}
		return Chat{}, false, err
	}
	c.ZIP, c.AreaID, c.AddressLabel = zip.String, area.String, label.String
	c.SetupDone = done == 1
	c.PausedUntil = paused.Int64
	c.SkipAfterDone = skip == 1
	return c, true, nil
}

// AddressRow is a schedule that one or more chats follow (PLAN.md §5.2): neighbours
// who share a schedule share one row and one set of pickups.
type AddressRow struct {
	Key        string // "<provider>:<schedule id>"
	Provider   string
	ParamsJSON string // what the provider needs to fetch the dates again
	City       string // for the statistics only
}

// PickupRow is one collection of one bin.
type PickupRow struct {
	Day      string // "YYYY-MM-DD"
	TypeBit  int
	RawLabel string
	Shifted  bool
}

// SavePickups stores a successful fetch: it creates the address if it is new, replaces
// its dates, and notes when the dates end. No transaction is open while the network
// is used: the caller fetches first and calls this afterwards (PLAN.md §5.2).
//
// The next routine check is planned 28–42 days ahead (verifyDelay); the refresh planner
// in M2 takes over from there. A brand-new address that nobody has linked yet keeps
// unused_since set, so the nightly cleanup removes it if the wizard is abandoned.
func (s *Store) SavePickups(ctx context.Context, a AddressRow, pickups []PickupRow, verifyDelay time.Duration) error {
	now := time.Now().Unix()
	dataUntil := ""
	for _, p := range pickups {
		if p.Day > dataUntil {
			dataUntil = p.Day
		}
	}
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO addresses (address_key, provider, params_json, city, data_until, last_fetch_ok_at,
		                       fail_count, next_refresh_at, refresh_reason, unused_since)
		VALUES (?, ?, ?, ?, NULLIF(?, ''), ?, 0, ?, 'verify', ?)
		ON CONFLICT (address_key) DO UPDATE SET
			params_json      = excluded.params_json,
			data_until       = excluded.data_until,
			last_fetch_ok_at = excluded.last_fetch_ok_at,
			last_fetch_err   = NULL,
			fail_count       = 0,
			next_refresh_at  = excluded.next_refresh_at,
			refresh_reason   = 'verify'`,
		a.Key, a.Provider, a.ParamsJSON, a.City, dataUntil, now, now+int64(verifyDelay.Seconds()), now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM pickups WHERE address_key = ?", a.Key); err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx,
		"INSERT OR IGNORE INTO pickups (address_key, day, type_bit, raw_label, shifted) VALUES (?, ?, ?, ?, ?)")
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, p := range pickups {
		shifted := 0
		if p.Shifted {
			shifted = 1
		}
		if _, err := stmt.ExecContext(ctx, a.Key, p.Day, p.TypeBit, p.RawLabel, shifted); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SourceRow links a chat to one schedule and the bins it provides.
//
// The column chat_sources.unsure holds how sure the owner was about the service for the bins that
// have a choice (PLAN.md §3.6): 0 = a single service, 1 = "Weiß nicht" (reminders name the
// operator, the bins screen shows a hint), 2 = "Beide" (the household has both bins, reminders
// name the operator, nothing is unclear). No migration was needed for the third value.
type SourceRow struct {
	AddressKey string
	TypesMask  int
	Unsure     bool // "Weiß nicht"
	Both       bool // "Beide"
}

// operatorMode is the value stored in chat_sources.unsure.
func (r SourceRow) operatorMode() int {
	switch {
	case r.Unsure:
		return 1
	case r.Both:
		return 2
	}
	return 0
}

// SetupResult is everything the wizard decided, saved in one step at the end.
type SetupResult struct {
	ChatID       int64
	ZIP          string
	AreaID       string
	AddressLabel string
	TypesMask    int
	Sources      []SourceRow
}

// SaveSetup stores the finished setup: the chat's address and bins, and the schedules it
// follows. Old links are replaced, and schedules nobody follows any more get unused_since
// so the nightly cleanup (M2) can delete them.
func (s *Store) SaveSetup(ctx context.Context, r SetupResult) error {
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := saveSetupTx(ctx, tx, r); err != nil {
		return err
	}
	return tx.Commit()
}

// saveSetupTx is SaveSetup inside a transaction the caller owns (CopySettings reuses it).
func saveSetupTx(ctx context.Context, tx *sql.Tx, r SetupResult) error {
	now := time.Now().Unix()
	rows, err := tx.QueryContext(ctx, "SELECT address_key FROM chat_sources WHERE chat_id = ?", r.ChatID)
	if err != nil {
		return err
	}
	var old []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			rows.Close()
			return err
		}
		old = append(old, k)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, "DELETE FROM chat_sources WHERE chat_id = ?", r.ChatID); err != nil {
		return err
	}
	for _, src := range r.Sources {
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO chat_sources (chat_id, address_key, types_mask, unsure) VALUES (?, ?, ?, ?)",
			r.ChatID, src.AddressKey, src.TypesMask, src.operatorMode()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE addresses SET unused_since = NULL WHERE address_key = ?", src.AddressKey); err != nil {
			return err
		}
	}
	// Schedules this chat no longer follows: mark them unused if nobody else follows them.
	for _, k := range old {
		if _, err := tx.ExecContext(ctx, `
			UPDATE addresses SET unused_since = ?
			WHERE address_key = ? AND unused_since IS NULL
			  AND NOT EXISTS (SELECT 1 FROM chat_sources WHERE address_key = ?)`, now, k, k); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE chats SET zip = ?, area_id = ?, address_label = ?, types_mask = ?, setup_done = 1
		WHERE chat_id = ?`, r.ZIP, r.AreaID, r.AddressLabel, r.TypesMask, r.ChatID); err != nil {
		return err
	}
	return nil
}

// ChatSources lists the schedules a chat follows, with the bins each provides for it.
// Primary-key lookup on chat_sources.
func (s *Store) ChatSources(ctx context.Context, chatID int64) ([]SourceRow, error) {
	rows, err := s.R.QueryContext(ctx, "SELECT address_key, types_mask, unsure FROM chat_sources WHERE chat_id = ? ORDER BY address_key", chatID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SourceRow
	for rows.Next() {
		var r SourceRow
		var mode int
		if err := rows.Scan(&r.AddressKey, &r.TypesMask, &mode); err != nil {
			return nil, err
		}
		r.Unsure, r.Both = mode == 1, mode == 2
		out = append(out, r)
	}
	return out, rows.Err()
}

// SetTypesMask changes which bins a chat wants to hear about.
func (s *Store) SetTypesMask(ctx context.Context, chatID int64, mask int) error {
	_, err := s.W.ExecContext(ctx, "UPDATE chats SET types_mask = ? WHERE chat_id = ?", mask, chatID)
	return err
}

// ChatPickup is one upcoming collection for a chat.
type ChatPickup struct {
	Day      string
	TypeBit  int
	RawLabel string
	Shifted  bool
	// Which services deliver this line (provider IDs, sorted) and the strongest operator mode of
	// their chat_sources rows (see SourceRow). Together they decide whether reminders name the
	// operator: "🔵 Papier (ALBA + Cederbaum)".
	Providers []string
	Mode      int
}

// ChatPickups returns the collections of a chat from fromDay to toDay (both included),
// limited to the bins the chat wants. The two masks work together: the source says which
// bins a schedule provides for this chat, the chat says which bins it wants at all.
// Index use: chat_sources by its primary key, pickups by its primary key (address_key, day).
func (s *Store) ChatPickups(ctx context.Context, chatID int64, fromDay, toDay string) ([]ChatPickup, error) {
	rows, err := s.R.QueryContext(ctx, chatPickupsSQL, chatID, fromDay, toDay)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatPickup
	for rows.Next() {
		var p ChatPickup
		var shifted int
		var provs string
		if err := rows.Scan(&p.Day, &p.TypeBit, &p.RawLabel, &shifted, &provs, &p.Mode); err != nil {
			return nil, err
		}
		p.Shifted = shifted == 1
		p.Providers = splitProviders(provs)
		out = append(out, p)
	}
	return out, rows.Err()
}

// splitProviders turns "alba_bs,cederbaum_bs" into a sorted list.
func splitProviders(s string) []string {
	if s == "" {
		return nil
	}
	list := strings.Split(s, ",")
	sort.Strings(list)
	return list
}

// ProviderOf is the provider part of an address key ("alba_bs:altstadtmarkt|7" -> "alba_bs").
func ProviderOf(addressKey string) string {
	if i := strings.IndexByte(addressKey, ':'); i >= 0 {
		return addressKey[:i]
	}
	return addressKey
}

const chatPickupsSQL = `
	SELECT p.day, p.type_bit, MIN(p.raw_label), MAX(p.shifted),
	       GROUP_CONCAT(DISTINCT substr(cs.address_key, 1, instr(cs.address_key, ':') - 1)), MAX(cs.unsure)
	FROM chat_sources cs
	JOIN chats c   ON c.chat_id = cs.chat_id
	JOIN pickups p ON p.address_key = cs.address_key
	WHERE cs.chat_id = ?1 AND p.day >= ?2 AND p.day <= ?3
	  AND (p.type_bit & cs.types_mask) != 0
	  AND (p.type_bit & c.types_mask) != 0
	GROUP BY p.day, p.type_bit
	ORDER BY p.day, p.type_bit`

// PreviewPickups returns the first pickups of one schedule from fromDay on, for the
// confirm screen of the wizard (the chat is not linked to the schedule yet).
func (s *Store) PreviewPickups(ctx context.Context, addressKey, fromDay string, limit int) ([]ChatPickup, error) {
	rows, err := s.R.QueryContext(ctx, `
		SELECT day, type_bit, raw_label, shifted FROM pickups
		WHERE address_key = ? AND day >= ?
		ORDER BY day, type_bit LIMIT ?`, addressKey, fromDay, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatPickup
	for rows.Next() {
		var p ChatPickup
		var shifted int
		if err := rows.Scan(&p.Day, &p.TypeBit, &p.RawLabel, &shifted); err != nil {
			return nil, err
		}
		p.Shifted = shifted == 1
		out = append(out, p)
	}
	return out, rows.Err()
}

// StreetCache is the provider.StreetCache implementation (table street_cache).

// GetStreetCache returns a cached street list.
func (s *Store) GetStreetCache(ctx context.Context, provider, scope string) (data string, fetchedAt int64, ok bool, err error) {
	err = s.R.QueryRowContext(ctx,
		"SELECT data_json, fetched_at FROM street_cache WHERE provider = ? AND scope = ?", provider, scope).
		Scan(&data, &fetchedAt)
	if err != nil {
		if isNoRows(err) {
			return "", 0, false, nil
		}
		return "", 0, false, err
	}
	return data, fetchedAt, true, nil
}

// PutStreetCache stores or replaces a street list.
func (s *Store) PutStreetCache(ctx context.Context, provider, scope, data string, fetchedAt int64) error {
	_, err := s.W.ExecContext(ctx, `
		INSERT INTO street_cache (provider, scope, data_json, fetched_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (provider, scope) DO UPDATE SET data_json = excluded.data_json, fetched_at = excluded.fetched_at`,
		provider, scope, data, fetchedAt)
	return err
}
