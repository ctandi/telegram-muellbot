package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"time"
)

// CopyTokenTTL is how long a "use my settings in a group" link works.
const CopyTokenTTL = time.Hour

// ErrNotSetUp is returned when the chat to copy from has not finished its setup.
var ErrNotSetUp = errors.New("the source chat has not finished the setup")

// CreateCopyToken makes a single-use token for "use my settings in a group" (PLAN.md §4.3).
// It is 22 characters (16 random bytes), which fits Telegram's start parameter after "copy_".
func (s *Store) CreateCopyToken(ctx context.Context, sourceChatID int64, now time.Time) (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(b[:])
	_, err := s.W.ExecContext(ctx, "INSERT INTO copy_tokens (token, source_chat_id, expires_at) VALUES (?, ?, ?)",
		token, sourceChatID, now.Add(CopyTokenTTL).Unix())
	return token, err
}

// ConsumeCopyToken uses a token up. It only works once, before it expires, and only for the person
// who made it: a private chat's ID is its user's ID, so userID must equal the source chat. It returns
// the chat the settings are copied from.
func (s *Store) ConsumeCopyToken(ctx context.Context, token string, userID int64, now time.Time) (sourceChatID int64, ok bool, err error) {
	err = s.W.QueryRowContext(ctx, `
		DELETE FROM copy_tokens WHERE token = ? AND source_chat_id = ? AND expires_at > ?
		RETURNING source_chat_id`, token, userID, now.Unix()).Scan(&sourceChatID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, false, nil
		}
		return 0, false, err
	}
	return sourceChatID, true, nil
}

// CopySettings gives chat `to` the same address, bins, reminders and follow-up settings as chat
// `from`, in one transaction. The target chat must already exist (it was saved when the bot was
// added). Reminders get their own fixed minute for the new chat.
func (s *Store) CopySettings(ctx context.Context, from, to int64) error {
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var src struct {
		zip, area, label, lang string
		mask, nagInt, nagUntil int
		skip, setup            int
	}
	err = tx.QueryRowContext(ctx, `
		SELECT COALESCE(zip, ''), COALESCE(area_id, ''), COALESCE(address_label, ''), lang, types_mask,
		       nag_interval_min, nag_until_min, skip_after_done, setup_done
		FROM chats WHERE chat_id = ?`, from).
		Scan(&src.zip, &src.area, &src.label, &src.lang, &src.mask, &src.nagInt, &src.nagUntil, &src.skip, &src.setup)
	if err != nil {
		return err
	}
	if src.setup != 1 {
		return ErrNotSetUp
	}

	var sources []SourceRow
	rows, err := tx.QueryContext(ctx, "SELECT address_key, types_mask, unsure FROM chat_sources WHERE chat_id = ?", from)
	if err != nil {
		return err
	}
	for rows.Next() {
		var r SourceRow
		var unsure int
		if err := rows.Scan(&r.AddressKey, &r.TypesMask, &unsure); err != nil {
			rows.Close()
			return err
		}
		r.Unsure, r.Both = unsure == 1, unsure == 2
		sources = append(sources, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	var rems []Reminder
	rrows, err := tx.QueryContext(ctx, "SELECT day_offset, window_start_min, types_mask FROM reminders WHERE chat_id = ? AND enabled = 1 ORDER BY id", from)
	if err != nil {
		return err
	}
	for rrows.Next() {
		var r Reminder
		if err := rrows.Scan(&r.DayOffset, &r.WindowStartMin, &r.TypesMask); err != nil {
			rrows.Close()
			return err
		}
		rems = append(rems, r)
	}
	rrows.Close()
	if err := rrows.Err(); err != nil {
		return err
	}

	// The same bookkeeping as a normal setup: replaces the old sources and marks unused schedules.
	if err := saveSetupTx(ctx, tx, SetupResult{ChatID: to, ZIP: src.zip, AreaID: src.area, AddressLabel: src.label,
		TypesMask: src.mask, Sources: sources}); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE chats SET lang = ?, nag_interval_min = ?, nag_until_min = ?, skip_after_done = ?, paused_until = NULL
		WHERE chat_id = ?`, src.lang, src.nagInt, src.nagUntil, src.skip, to); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM reminders WHERE chat_id = ?", to); err != nil {
		return err
	}
	for _, r := range rems {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO reminders (chat_id, day_offset, window_start_min, send_min, types_mask)
			VALUES (?, ?, ?, ?, ?)`, to, r.DayOffset, r.WindowStartMin, Slot(to, r.DayOffset, r.WindowStartMin), r.TypesMask); err != nil {
			return err
		}
	}
	return tx.Commit()
}
