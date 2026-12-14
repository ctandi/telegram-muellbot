package store

import (
	"context"
	"errors"
	"hash/fnv"
	"time"
)

// MaxRemindersPerChat limits how many reminders one chat can have (PLAN.md §4.5).
const MaxRemindersPerChat = 5

// ErrTooManyReminders is returned by AddReminder when the chat already has the maximum.
var ErrTooManyReminders = errors.New("too many reminders")

// Reminder is one rule "tell this chat between X and X+1 o'clock, the day before / on the pickup day".
type Reminder struct {
	ID             int64
	ChatID         int64
	DayOffset      int // -1 = the day before the pickup, 0 = the pickup day itself
	WindowStartMin int // start of the one-hour window in minutes since midnight, e.g. 900 = 15–16 Uhr
	SendMin        int // the fixed moment inside the window for this chat (§4.5)
	TypesMask      int // 0 = all bins the chat has switched on
	Enabled        bool
}

// Slot is the fixed minute inside the window at which a chat gets its reminder (PLAN.md §4.5).
//
// Most people would pick round times, so without this every reminder would go out in the
// same minute. The slot is derived from the chat, so it is stable from week to week, and
// it spreads the chats evenly over the hour.
func Slot(chatID int64, dayOffset, windowStartMin int) int {
	h := fnv.New32a()
	var buf [24]byte
	for i, v := range []int64{chatID, int64(dayOffset), int64(windowStartMin)} {
		for j := 0; j < 8; j++ {
			buf[i*8+j] = byte(v >> (8 * j))
		}
	}
	h.Write(buf[:])
	return windowStartMin + int(h.Sum32()%60)
}

// ListReminders returns a chat's reminders in a stable order (earliest first by day offset, then time).
func (s *Store) ListReminders(ctx context.Context, chatID int64) ([]Reminder, error) {
	rows, err := s.R.QueryContext(ctx, `
		SELECT id, chat_id, day_offset, window_start_min, send_min, types_mask, enabled
		FROM reminders WHERE chat_id = ?
		ORDER BY day_offset, window_start_min, id`, chatID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Reminder
	for rows.Next() {
		var r Reminder
		var en int
		if err := rows.Scan(&r.ID, &r.ChatID, &r.DayOffset, &r.WindowStartMin, &r.SendMin, &r.TypesMask, &en); err != nil {
			return nil, err
		}
		r.Enabled = en == 1
		out = append(out, r)
	}
	return out, rows.Err()
}

// AddReminder creates a reminder and returns its ID. The slot is calculated here, so every
// caller gets the same distribution. Adding a second reminder with the same day offset and
// window replaces the bin selection of the existing one instead of creating a duplicate.
func (s *Store) AddReminder(ctx context.Context, r Reminder) (int64, error) {
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var id int64
	err = tx.QueryRowContext(ctx,
		"SELECT id FROM reminders WHERE chat_id = ? AND day_offset = ? AND window_start_min = ?",
		r.ChatID, r.DayOffset, r.WindowStartMin).Scan(&id)
	switch {
	case err == nil:
		if _, err := tx.ExecContext(ctx, "UPDATE reminders SET types_mask = ?, enabled = 1 WHERE id = ?", r.TypesMask, id); err != nil {
			return 0, err
		}
		return id, tx.Commit()
	case !isNoRows(err):
		return 0, err
	}
	var n int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM reminders WHERE chat_id = ?", r.ChatID).Scan(&n); err != nil {
		return 0, err
	}
	if n >= MaxRemindersPerChat {
		return 0, ErrTooManyReminders
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO reminders (chat_id, day_offset, window_start_min, send_min, types_mask, enabled)
		VALUES (?, ?, ?, ?, ?, 1)`,
		r.ChatID, r.DayOffset, r.WindowStartMin, Slot(r.ChatID, r.DayOffset, r.WindowStartMin), r.TypesMask)
	if err != nil {
		return 0, err
	}
	id, err = res.LastInsertId()
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// ReplaceReminder changes an existing reminder's day, window and bins (the "edit" button).
// If the new day and window already exist as another reminder, the two are merged.
func (s *Store) ReplaceReminder(ctx context.Context, chatID, id int64, r Reminder) error {
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM reminders WHERE id = ? AND chat_id = ?", id, chatID); err != nil {
		return err
	}
	var other int64
	err = tx.QueryRowContext(ctx,
		"SELECT id FROM reminders WHERE chat_id = ? AND day_offset = ? AND window_start_min = ?",
		chatID, r.DayOffset, r.WindowStartMin).Scan(&other)
	if err == nil {
		if _, err := tx.ExecContext(ctx, "UPDATE reminders SET types_mask = ? WHERE id = ?", r.TypesMask, other); err != nil {
			return err
		}
		return tx.Commit()
	}
	if !isNoRows(err) {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO reminders (chat_id, day_offset, window_start_min, send_min, types_mask, enabled)
		VALUES (?, ?, ?, ?, ?, 1)`,
		chatID, r.DayOffset, r.WindowStartMin, Slot(chatID, r.DayOffset, r.WindowStartMin), r.TypesMask); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteReminder removes one reminder of a chat. It reports false if there was none.
func (s *Store) DeleteReminder(ctx context.Context, chatID, id int64) (bool, error) {
	res, err := s.W.ExecContext(ctx, "DELETE FROM reminders WHERE id = ? AND chat_id = ?", id, chatID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// SetPause pauses a chat until the given time (Unix seconds). 0 resumes.
func (s *Store) SetPause(ctx context.Context, chatID int64, until int64) error {
	var v any
	if until > 0 {
		v = until
	}
	_, err := s.W.ExecContext(ctx, "UPDATE chats SET paused_until = ? WHERE chat_id = ?", v, chatID)
	return err
}

// SetNagSettings stores the follow-up settings (used from milestone M3 on).
func (s *Store) SetNagSettings(ctx context.Context, chatID int64, intervalMin, untilMin int, skipAfterDone bool) error {
	skip := 0
	if skipAfterDone {
		skip = 1
	}
	_, err := s.W.ExecContext(ctx,
		"UPDATE chats SET nag_interval_min = ?, nag_until_min = ?, skip_after_done = ? WHERE chat_id = ?",
		intervalMin, untilMin, skip, chatID)
	return err
}

// DeactivateChat marks a chat as unreachable (the user blocked the bot or it was removed from the group).
// Reminders stop; the chat becomes active again as soon as it writes to the bot (UpsertChat).
func (s *Store) DeactivateChat(ctx context.Context, chatID int64) error {
	_, err := s.W.ExecContext(ctx,
		"UPDATE chats SET active = 0, deactivated_at = ? WHERE chat_id = ? AND active = 1", time.Now().Unix(), chatID)
	return err
}

// DueReminder is one pickup item of one reminder that should be sent now.
type DueReminder struct {
	ReminderID int64
	ChatID     int64
	Lang       string
	DayOffset  int
	SendMin    int
	PickupDay  string
	TypeBit    int
	RawLabel   string
	Shifted    bool
	// Where the line comes from: the provider ID, the operator mode of the chat_sources row
	// (SourceRow) and the chat's area, which tells the scheduler which bins have a service choice.
	Provider string
	Mode     int
	AreaID   string
}

// DueReminders finds the reminders whose fixed minute lies between fromMin and toMin
// (minutes since midnight, both included) on the local calendar day `day`, that have
// something to announce, and that were not sent yet.
//
// The pickup day of a reminder is `day − day_offset`: a reminder for "the day before" that
// fires on Monday announces the pickup of Tuesday.
// Bin filter: the schedule must provide the bin for this chat (chat_sources.types_mask),
// the chat must want it (chats.types_mask), and so must the reminder (types_mask, 0 = all).
// A chat that is paused at `now` or deactivated gets nothing. Index use: reminders_due for the
// minute range, chat_sources and pickups by primary key, reminder_log by primary key.
func (s *Store) DueReminders(ctx context.Context, day string, fromMin, toMin int, now time.Time) ([]DueReminder, error) {
	rows, err := s.R.QueryContext(ctx, dueRemindersSQL, day, fromMin, toMin, now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DueReminder
	for rows.Next() {
		var d DueReminder
		var shifted int
		if err := rows.Scan(&d.ReminderID, &d.ChatID, &d.Lang, &d.DayOffset, &d.SendMin, &d.PickupDay, &d.TypeBit, &d.RawLabel, &shifted, &d.Provider, &d.Mode, &d.AreaID); err != nil {
			return nil, err
		}
		d.Shifted = shifted == 1
		out = append(out, d)
	}
	return out, rows.Err()
}

// CROSS JOIN is deliberate: it tells SQLite to keep this order (reminder → chat → its address →
// that address's pickups). Without it the planner starts from the pickups_day index and looks at
// every address's pickups of the day for every reminder: harmless with 10 chats, minutes of CPU
// with 10,000 (found by the load test in seed_test.go).
const dueRemindersSQL = `
	SELECT r.id, r.chat_id, c.lang, r.day_offset, r.send_min, p.day, p.type_bit, p.raw_label, p.shifted,
	       substr(cs.address_key, 1, instr(cs.address_key, ':') - 1), cs.unsure, COALESCE(c.area_id, '')
	FROM reminders r
	CROSS JOIN chats c         ON c.chat_id = r.chat_id
	CROSS JOIN chat_sources cs ON cs.chat_id = r.chat_id
	CROSS JOIN pickups p       ON p.address_key = cs.address_key
	                          AND p.day = date(?1, printf('%+d days', -r.day_offset))
	WHERE r.send_min BETWEEN ?2 AND ?3 AND r.enabled = 1
	  AND c.active = 1 AND c.setup_done = 1
	  AND (c.paused_until IS NULL OR c.paused_until <= ?4)
	  AND (p.type_bit & cs.types_mask & c.types_mask) != 0
	  AND (r.types_mask = 0 OR (p.type_bit & r.types_mask) != 0)
	  AND NOT EXISTS (SELECT 1 FROM reminder_log l WHERE l.reminder_id = r.id AND l.pickup_day = p.day)
	  -- somebody already took the bins out: later reminders for that day are not needed (a setting)
	  AND NOT (c.skip_after_done = 1 AND EXISTS (
	        SELECT 1 FROM pickup_notices n WHERE n.chat_id = r.chat_id AND n.pickup_day = p.day AND n.done_at IS NOT NULL))
	ORDER BY r.id, p.day, p.type_bit`

// LogEntry says "this reminder was handled for this pickup day".
type LogEntry struct {
	ReminderID int64
	PickupDay  string
}

// LogReminders records handled reminders BEFORE they are sent, so that a restart in the
// middle can never send the same reminder twice (PLAN.md §4.5). Existing entries are kept.
func (s *Store) LogReminders(ctx context.Context, entries []LogEntry, sentAt time.Time) error {
	if len(entries) == 0 {
		return nil
	}
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx,
		"INSERT OR IGNORE INTO reminder_log (reminder_id, pickup_day, sent_at) VALUES (?, ?, ?)")
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, e := range entries {
		if _, err := stmt.ExecContext(ctx, e.ReminderID, e.PickupDay, sentAt.Unix()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// UnlogReminder takes a reminder out of the log again. The scheduler logs BEFORE it sends; if the
// bot shuts down while the message still waits in the queue, this puts the reminder back so the
// next start sends it (late, but not lost).
func (s *Store) UnlogReminder(ctx context.Context, reminderID int64, pickupDay string) error {
	_, err := s.W.ExecContext(ctx, "DELETE FROM reminder_log WHERE reminder_id = ? AND pickup_day = ?", reminderID, pickupDay)
	return err
}
