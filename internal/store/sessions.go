package store

import (
	"context"
	"time"
)

// Session is one running wizard or menu flow (table wizard_sessions). Long values
// (option lists, typed answers) live in StateJSON, so Telegram's 64-byte callback
// data only has to carry an index (PLAN.md §4.1).
type Session struct {
	ChatID    int64
	MessageID int64 // the one message the flow edits
	UserID    int64
	Flow      string // e.g. "setup", "cityreq"
	Step      string
	StateJSON string
	ExpiresAt int64
}

// PutSession stores a session. A user has at most one session per chat, so an older
// one of the same user is replaced.
func (s *Store) PutSession(ctx context.Context, ss Session) error {
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		"DELETE FROM wizard_sessions WHERE chat_id = ? AND (user_id = ? OR message_id = ?)",
		ss.ChatID, ss.UserID, ss.MessageID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO wizard_sessions (chat_id, message_id, user_id, flow, step, state_json, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		ss.ChatID, ss.MessageID, ss.UserID, ss.Flow, ss.Step, ss.StateJSON, ss.ExpiresAt); err != nil {
		return err
	}
	return tx.Commit()
}

// SessionByMessage finds the session belonging to a message (a button press).
// Expired sessions are treated as missing. now is passed in (not read here) so that the
// caller's clock decides, which tests can move.
func (s *Store) SessionByMessage(ctx context.Context, chatID, messageID int64, now time.Time) (Session, bool, error) {
	return s.oneSession(ctx, `
		SELECT chat_id, message_id, user_id, flow, step, state_json, expires_at FROM wizard_sessions
		WHERE chat_id = ? AND message_id = ? AND expires_at > ?`, chatID, messageID, now.Unix())
}

// SessionByUser finds a user's session in a chat (a typed answer).
func (s *Store) SessionByUser(ctx context.Context, chatID, userID int64, now time.Time) (Session, bool, error) {
	return s.oneSession(ctx, `
		SELECT chat_id, message_id, user_id, flow, step, state_json, expires_at FROM wizard_sessions
		WHERE chat_id = ? AND user_id = ? AND expires_at > ?`, chatID, userID, now.Unix())
}

func (s *Store) oneSession(ctx context.Context, q string, args ...any) (Session, bool, error) {
	var ss Session
	err := s.R.QueryRowContext(ctx, q, args...).
		Scan(&ss.ChatID, &ss.MessageID, &ss.UserID, &ss.Flow, &ss.Step, &ss.StateJSON, &ss.ExpiresAt)
	if err != nil {
		if isNoRows(err) {
			return Session{}, false, nil
		}
		return Session{}, false, err
	}
	return ss, true, nil
}

// DeleteSession ends a flow.
func (s *Store) DeleteSession(ctx context.Context, chatID, messageID int64) error {
	_, err := s.W.ExecContext(ctx, "DELETE FROM wizard_sessions WHERE chat_id = ? AND message_id = ?", chatID, messageID)
	return err
}

// DeleteExpiredSessions removes sessions that ran out. Returns how many.
func (s *Store) DeleteExpiredSessions(ctx context.Context, now time.Time) (int64, error) {
	res, err := s.W.ExecContext(ctx, "DELETE FROM wizard_sessions WHERE expires_at <= ?", now.Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
