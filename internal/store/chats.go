package store

import (
	"context"
	"time"
)

// UpsertChat records that a chat talked to the bot and returns the language
// stored for it.
//
// A new chat gets defaultLang. For a known chat the stored language is kept
// (the user may have switched it on purpose), but the chat becomes active again:
// if somebody who blocked the bot writes to it, they obviously want it back.
func (s *Store) UpsertChat(ctx context.Context, chatID int64, chatType, defaultLang, defaultTZ string) (lang string, err error) {
	err = s.W.QueryRowContext(ctx, `
		INSERT INTO chats (chat_id, type, lang, tz, created_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (chat_id) DO UPDATE SET
			type           = excluded.type,
			active         = 1,
			deactivated_at = NULL
		RETURNING lang`,
		chatID, chatType, defaultLang, defaultTZ, time.Now().Unix()).Scan(&lang)
	return lang, err
}

// SetLang changes a chat's language. It reports false if the chat is unknown.
func (s *Store) SetLang(ctx context.Context, chatID int64, lang string) (bool, error) {
	res, err := s.W.ExecContext(ctx, "UPDATE chats SET lang = ? WHERE chat_id = ?", lang, chatID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ChatLang returns a chat's language, or "" if the chat is unknown.
func (s *Store) ChatLang(ctx context.Context, chatID int64) (string, error) {
	var lang string
	err := s.R.QueryRowContext(ctx, "SELECT lang FROM chats WHERE chat_id = ?", chatID).Scan(&lang)
	if err != nil {
		if isNoRows(err) {
			return "", nil
		}
		return "", err
	}
	return lang, nil
}

// ChatCounts are the numbers shown on the status page. Totals only, never
// anything that identifies a chat (the page has no login, PLAN.md §8.1).
type ChatCounts struct {
	Total       int
	Active      int // chats that can still be reached
	Private     int // among the active ones
	Groups      int // among the active ones (groups and supergroups)
	Deactivated int // blocked the bot or removed it from the group
}

// CountChats counts chats by kind.
func (s *Store) CountChats(ctx context.Context) (ChatCounts, error) {
	var c ChatCounts
	err := s.R.QueryRowContext(ctx, `
		SELECT
			COUNT(*),
			COALESCE(SUM(active = 1), 0),
			COALESCE(SUM(active = 1 AND type = 'private'), 0),
			COALESCE(SUM(active = 1 AND type IN ('group', 'supergroup')), 0),
			COALESCE(SUM(active = 0), 0)
		FROM chats`).Scan(&c.Total, &c.Active, &c.Private, &c.Groups, &c.Deactivated)
	return c, err
}
