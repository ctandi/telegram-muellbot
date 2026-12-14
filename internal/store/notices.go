package store

import (
	"context"
	"time"
)

// Notice is what the bot remembers about one chat and one pickup day: which message has the
// live buttons, whether somebody already took the bins out, and when the next follow-up is due
// (table pickup_notices, PLAN.md §4.6).
type Notice struct {
	ChatID      int64
	PickupDay   string
	ActiveMsgID int // 0 = none
	DoneAt      int64
	DoneByName  string
	NextNagAt   int64 // 0 = no follow-up or snooze pending
	NagCount    int
	SnoozeCount int
}

// Done reports whether somebody already pressed "Rausgestellt".
func (n Notice) Done() bool { return n.DoneAt != 0 }

// GetNotice returns the notice of one chat and pickup day (ok=false if there is none yet).
func (s *Store) GetNotice(ctx context.Context, chatID int64, day string) (n Notice, ok bool, err error) {
	var msg, doneAt, nag *int64
	var name *string
	err = s.R.QueryRowContext(ctx, `
		SELECT active_msg_id, done_at, done_by_name, next_nag_at, nag_count, snooze_count
		FROM pickup_notices WHERE chat_id = ? AND pickup_day = ?`, chatID, day).
		Scan(&msg, &doneAt, &name, &nag, &n.NagCount, &n.SnoozeCount)
	if err != nil {
		if isNoRows(err) {
			return Notice{}, false, nil
		}
		return Notice{}, false, err
	}
	n.ChatID, n.PickupDay = chatID, day
	if msg != nil {
		n.ActiveMsgID = int(*msg)
	}
	if doneAt != nil {
		n.DoneAt = *doneAt
	}
	if name != nil {
		n.DoneByName = *name
	}
	if nag != nil {
		n.NextNagAt = *nag
	}
	return n, true, nil
}

// NoticeSent records that a reminder or follow-up message was sent: it becomes the one message
// with live buttons, and the next follow-up is planned (nextNag zero = none). It returns the
// message that had the buttons before, so the caller can remove them. A follow-up that was
// planned after somebody pressed "Rausgestellt" in the meantime is not planned (done wins).
func (s *Store) NoticeSent(ctx context.Context, chatID int64, day string, msgID int, nextNag time.Time, followUp bool) (prevMsgID int, err error) {
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var prev *int64
	var doneAt *int64
	err = tx.QueryRowContext(ctx, "SELECT active_msg_id, done_at FROM pickup_notices WHERE chat_id = ? AND pickup_day = ?", chatID, day).Scan(&prev, &doneAt)
	if err != nil && !isNoRows(err) {
		return 0, err
	}
	var nag any
	if !nextNag.IsZero() && doneAt == nil {
		nag = nextNag.Unix()
	}
	inc := 0
	if followUp {
		inc = 1
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO pickup_notices (chat_id, pickup_day, active_msg_id, next_nag_at, nag_count)
		VALUES (?1, ?2, NULLIF(?3, 0), ?4, ?5)
		ON CONFLICT (chat_id, pickup_day) DO UPDATE SET
			active_msg_id = excluded.active_msg_id,
			next_nag_at   = excluded.next_nag_at,
			nag_count     = pickup_notices.nag_count + ?5`, chatID, day, msgID, nag, inc); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	if prev != nil && int(*prev) != msgID {
		return int(*prev), nil
	}
	return 0, nil
}

// MarkDone records "Rausgestellt". name is empty in private chats. already reports that somebody
// had pressed it before (then nothing changes). active is the message with the live buttons, so
// the caller can remove them.
func (s *Store) MarkDone(ctx context.Context, chatID int64, day string, userID int64, name string, now time.Time) (already bool, active int, err error) {
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return false, 0, err
	}
	defer tx.Rollback()
	var msg, doneAt *int64
	err = tx.QueryRowContext(ctx, "SELECT active_msg_id, done_at FROM pickup_notices WHERE chat_id = ? AND pickup_day = ?", chatID, day).Scan(&msg, &doneAt)
	if err != nil && !isNoRows(err) {
		return false, 0, err
	}
	if msg != nil {
		active = int(*msg)
	}
	if doneAt != nil {
		return true, active, nil
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO pickup_notices (chat_id, pickup_day, done_by_user, done_by_name, done_at)
		VALUES (?1, ?2, ?3, NULLIF(?4, ''), ?5)
		ON CONFLICT (chat_id, pickup_day) DO UPDATE SET
			done_by_user = excluded.done_by_user, done_by_name = excluded.done_by_name,
			done_at = excluded.done_at, next_nag_at = NULL`, chatID, day, userID, name, now.Unix()); err != nil {
		return false, 0, err
	}
	return false, active, tx.Commit()
}

// Snooze plans a message at `at`. It only works for the message with the live buttons and while
// nobody pressed "Rausgestellt": ok=false otherwise.
func (s *Store) Snooze(ctx context.Context, chatID int64, day string, msgID int, at time.Time) (ok bool, err error) {
	res, err := s.W.ExecContext(ctx, `
		UPDATE pickup_notices SET next_nag_at = ?, snooze_count = snooze_count + 1
		WHERE chat_id = ? AND pickup_day = ? AND done_at IS NULL AND active_msg_id = ?`, at.Unix(), chatID, day, msgID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// DueNag is a follow-up or snooze that is due.
type DueNag struct {
	ChatID      int64
	PickupDay   string
	NextNagAt   int64
	Lang        string
	TZ          string
	Active      bool // the chat can be reached and is set up
	PausedUntil int64
	AreaID      string // tells the scheduler which bins have a service choice
}

// DueNags lists follow-ups and snoozes due at `now`. It only looks at pending rows
// (partial index notices_nag). The caller decides what to do with each (send, or clear it
// because the chat is paused or the deadline has passed).
func (s *Store) DueNags(ctx context.Context, now time.Time, limit int) ([]DueNag, error) {
	rows, err := s.R.QueryContext(ctx, dueNagsSQL, now.Unix(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DueNag
	for rows.Next() {
		var d DueNag
		var active, setup int
		var paused *int64
		if err := rows.Scan(&d.ChatID, &d.PickupDay, &d.NextNagAt, &d.Lang, &d.TZ, &active, &setup, &paused, &d.AreaID); err != nil {
			return nil, err
		}
		d.Active = active == 1 && setup == 1
		if paused != nil {
			d.PausedUntil = *paused
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

const dueNagsSQL = `
	SELECT n.chat_id, n.pickup_day, n.next_nag_at, c.lang, c.tz, c.active, c.setup_done, c.paused_until, COALESCE(c.area_id, '')
	FROM pickup_notices n
	JOIN chats c ON c.chat_id = n.chat_id
	WHERE n.next_nag_at IS NOT NULL AND n.next_nag_at <= ?1 AND n.done_at IS NULL
	ORDER BY n.next_nag_at
	LIMIT ?2`

// ClaimNag takes a due follow-up for sending: it only succeeds if the row still has the
// expected time and nobody pressed "Rausgestellt" meanwhile. Like the reminder log, this
// happens BEFORE sending, so a crash can lose one follow-up but never send two.
func (s *Store) ClaimNag(ctx context.Context, chatID int64, day string, expected int64) (bool, error) {
	res, err := s.W.ExecContext(ctx, `
		UPDATE pickup_notices SET next_nag_at = NULL
		WHERE chat_id = ? AND pickup_day = ? AND next_nag_at = ? AND done_at IS NULL`, chatID, day, expected)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// RestoreNag undoes a claim when the message never left (the send queue was stopped).
func (s *Store) RestoreNag(ctx context.Context, chatID int64, day string, at int64) error {
	_, err := s.W.ExecContext(ctx, `
		UPDATE pickup_notices SET next_nag_at = ?
		WHERE chat_id = ? AND pickup_day = ? AND next_nag_at IS NULL AND done_at IS NULL`, at, chatID, day)
	return err
}

// ClearNag drops a pending follow-up (the chat is paused, was removed, or the pickup is over).
func (s *Store) ClearNag(ctx context.Context, chatID int64, day string) error {
	_, err := s.W.ExecContext(ctx, "UPDATE pickup_notices SET next_nag_at = NULL WHERE chat_id = ? AND pickup_day = ?", chatID, day)
	return err
}
