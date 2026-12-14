package store

import (
	"context"
	"errors"
	"time"
)

// MaxRotationMembers is the most people one group's duty rotation holds (PLAN.md §11.16).
// A group chat can have thousands of members; nobody needs a rotation that long, and the
// list is shown in one message.
const MaxRotationMembers = 50

// ErrRotationFull is returned by RotationJoin when the list already has MaxRotationMembers.
var ErrRotationFull = errors.New("rotation is full")

// DeleteChat erases a chat and everything that belongs to it, at the owner's request
// (/delete, PLAN.md §8.2). Foreign keys with ON DELETE CASCADE remove sources, reminders,
// notices, rotation, sessions, copy links and the chat's city requests. Cascades cannot mark
// schedules as unused, so that is done here for every address that loses its last follower;
// the nightly cleanup then deletes it after the grace period.
func (s *Store) DeleteChat(ctx context.Context, chatID int64, now time.Time) error {
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		UPDATE addresses SET unused_since = ?1
		WHERE unused_since IS NULL
		  AND address_key IN (SELECT address_key FROM chat_sources WHERE chat_id = ?2)
		  AND NOT EXISTS (SELECT 1 FROM chat_sources o WHERE o.address_key = addresses.address_key AND o.chat_id != ?2)`,
		now.Unix(), chatID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM chats WHERE chat_id = ?", chatID); err != nil {
		return err
	}
	return tx.Commit()
}

// ErrChatConfigured is returned by MigrateChat when the new chat ID already has a setup.
var ErrChatConfigured = errors.New("the new chat is already set up")

// MigrateChat moves everything of a group to its new chat ID. Telegram gives a group a new ID
// when it becomes a supergroup (message "migrate_to_chat_id"). Without this the group would
// lose its address, reminders and rotation.
//
// An empty placeholder row for the new ID (created when the bot first saw a message there) is
// replaced; a chat that is already set up is never overwritten.
func (s *Store) MigrateChat(ctx context.Context, oldID, newID int64) error {
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var known int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM chats WHERE chat_id = ?", oldID).Scan(&known); err != nil {
		return err
	}
	if known == 0 {
		return nil // the bot never knew this group: nothing to move
	}
	var done int
	switch err := tx.QueryRowContext(ctx, "SELECT setup_done FROM chats WHERE chat_id = ?", newID).Scan(&done); {
	case err == nil:
		if done != 0 {
			return ErrChatConfigured
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM chats WHERE chat_id = ?", newID); err != nil {
			return err
		}
	case !isNoRows(err):
		return err
	}
	// The parent row and its children change IDs one after the other; the foreign-key check
	// waits until the commit, when everything points to the new ID again.
	if _, err := tx.ExecContext(ctx, "PRAGMA defer_foreign_keys = ON"); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE chats SET chat_id = ?, type = 'supergroup' WHERE chat_id = ?", newID, oldID); err != nil {
		return err
	}
	for _, q := range []string{
		"UPDATE chat_sources SET chat_id = ?1 WHERE chat_id = ?2",
		"UPDATE reminders SET chat_id = ?1 WHERE chat_id = ?2",
		"UPDATE pickup_notices SET chat_id = ?1 WHERE chat_id = ?2",
		"UPDATE rotation_members SET chat_id = ?1 WHERE chat_id = ?2",
		"UPDATE wizard_sessions SET chat_id = ?1 WHERE chat_id = ?2",
		"UPDATE copy_tokens SET source_chat_id = ?1 WHERE source_chat_id = ?2",
		"UPDATE city_requests SET chat_id = ?1 WHERE chat_id = ?2",
	} {
		if _, err := tx.ExecContext(ctx, q, newID, oldID); err != nil {
			return err
		}
	}
	return tx.Commit()
}
