package store

import (
	"context"
	"database/sql"
)

// Member is one person in a group's duty rotation (PLAN.md §4.7). The name is only kept so the
// reminder can mention the person; it is never logged.
type Member struct {
	UserID   int64
	Name     string
	Position int // order in the rotation; gaps are fine
}

// pickNext chooses who is next: the smallest position at or after `next`, wrapping around to the
// first person. members must be sorted by position.
func pickNext(members []Member, next int) (Member, bool) {
	if len(members) == 0 {
		return Member{}, false
	}
	for _, m := range members {
		if m.Position >= next {
			return m, true
		}
	}
	return members[0], true
}

// querier is what *sql.DB and *sql.Tx have in common.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func listMembers(ctx context.Context, q querier, chatID int64) ([]Member, error) {
	rows, err := q.QueryContext(ctx, "SELECT user_id, display_name, position FROM rotation_members WHERE chat_id = ? ORDER BY position, user_id", chatID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Member
	for rows.Next() {
		var m Member
		if err := rows.Scan(&m.UserID, &m.Name, &m.Position); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func rotationNext(ctx context.Context, q querier, chatID int64) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, "SELECT rotation_next FROM chats WHERE chat_id = ?", chatID).Scan(&n)
	if isNoRows(err) {
		return 0, nil
	}
	return n, err
}

// RotationList returns the members in rotation order.
func (s *Store) RotationList(ctx context.Context, chatID int64) ([]Member, error) {
	return listMembers(ctx, s.R, chatID)
}

// RotationJoin adds a person at the end. added is false if they were already in (their name is
// refreshed, their place stays).
func (s *Store) RotationJoin(ctx context.Context, chatID, userID int64, name string) (added bool, err error) {
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	// A person who is in already only gets a new name; the limit is for new people.
	var already, count int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(user_id = ?2), 0), COUNT(*) FROM rotation_members WHERE chat_id = ?1`, chatID, userID).Scan(&already, &count); err != nil {
		return false, err
	}
	if already == 0 && count >= MaxRotationMembers {
		return false, ErrRotationFull
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO rotation_members (chat_id, user_id, display_name, position)
		VALUES (?1, ?2, ?3, (SELECT COALESCE(MAX(position), 0) + 1 FROM rotation_members WHERE chat_id = ?1))
		ON CONFLICT (chat_id, user_id) DO NOTHING`, chatID, userID, name)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		if _, err := tx.ExecContext(ctx, "UPDATE rotation_members SET display_name = ? WHERE chat_id = ? AND user_id = ?", name, chatID, userID); err != nil {
			return false, err
		}
	}
	return n == 1, tx.Commit()
}

// RotationLeave removes a person. removed is false if they were not in the rotation.
func (s *Store) RotationLeave(ctx context.Context, chatID, userID int64) (removed bool, err error) {
	res, err := s.W.ExecContext(ctx, "DELETE FROM rotation_members WHERE chat_id = ? AND user_id = ?", chatID, userID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// RotationMove moves a person one place up (delta -1) or down (+1) by swapping with the neighbour.
func (s *Store) RotationMove(ctx context.Context, chatID, userID int64, delta int) error {
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	members, err := listMembers(ctx, tx, chatID)
	if err != nil {
		return err
	}
	idx := -1
	for i, m := range members {
		if m.UserID == userID {
			idx = i
		}
	}
	other := idx + delta
	if idx < 0 || other < 0 || other >= len(members) {
		return nil // nothing to do at the ends
	}
	a, b := members[idx], members[other]
	for _, u := range []struct {
		id  int64
		pos int
	}{{a.UserID, b.Position}, {b.UserID, a.Position}} {
		if _, err := tx.ExecContext(ctx, "UPDATE rotation_members SET position = ? WHERE chat_id = ? AND user_id = ?", u.pos, chatID, u.id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// RotationSkip passes the turn of the person who is next ("Weiterschieben"). It returns the
// person who is next now (ok=false if there is nobody).
func (s *Store) RotationSkip(ctx context.Context, chatID int64) (Member, bool, error) {
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return Member{}, false, err
	}
	defer tx.Rollback()
	members, err := listMembers(ctx, tx, chatID)
	if err != nil {
		return Member{}, false, err
	}
	next, err := rotationNext(ctx, tx, chatID)
	if err != nil {
		return Member{}, false, err
	}
	cur, ok := pickNext(members, next)
	if !ok {
		return Member{}, false, nil
	}
	if _, err := tx.ExecContext(ctx, "UPDATE chats SET rotation_next = ? WHERE chat_id = ?", cur.Position+1, chatID); err != nil {
		return Member{}, false, err
	}
	nxt, _ := pickNext(members, cur.Position+1)
	return nxt, true, tx.Commit()
}

// AssignDuty says who takes out the bins on a pickup day. The first call for a day picks the next
// person and moves the rotation on; every later call for the same day returns the same person
// (PLAN.md §4.7: the rotation moves on every pickup date, whether or not somebody pressed Done).
// ok is false if the chat has no members. The name is empty if that person has left meanwhile.
func (s *Store) AssignDuty(ctx context.Context, chatID int64, day string) (Member, bool, error) {
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return Member{}, false, err
	}
	defer tx.Rollback()

	var duty sql.NullInt64
	err = tx.QueryRowContext(ctx, "SELECT duty_user_id FROM pickup_notices WHERE chat_id = ? AND pickup_day = ?", chatID, day).Scan(&duty)
	if err != nil && !isNoRows(err) {
		return Member{}, false, err
	}
	members, err := listMembers(ctx, tx, chatID)
	if err != nil {
		return Member{}, false, err
	}
	if duty.Valid {
		m := Member{UserID: duty.Int64}
		for _, x := range members {
			if x.UserID == m.UserID {
				m = x
			}
		}
		return m, true, nil // already assigned (second reminder, follow-up)
	}
	next, err := rotationNext(ctx, tx, chatID)
	if err != nil {
		return Member{}, false, err
	}
	cur, ok := pickNext(members, next)
	if !ok {
		return Member{}, false, nil
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO pickup_notices (chat_id, pickup_day, duty_user_id) VALUES (?, ?, ?)
		ON CONFLICT (chat_id, pickup_day) DO UPDATE SET duty_user_id = excluded.duty_user_id`, chatID, day, cur.UserID); err != nil {
		return Member{}, false, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE chats SET rotation_next = ? WHERE chat_id = ?", cur.Position+1, chatID); err != nil {
		return Member{}, false, err
	}
	return cur, true, tx.Commit()
}

// DutyFor returns the person already assigned to a pickup day (ok=false if none yet). The name is
// empty if they left the rotation since.
func (s *Store) DutyFor(ctx context.Context, chatID int64, day string) (Member, bool, error) {
	var id sql.NullInt64
	var name sql.NullString
	err := s.R.QueryRowContext(ctx, `
		SELECT n.duty_user_id, m.display_name
		FROM pickup_notices n
		LEFT JOIN rotation_members m ON m.chat_id = n.chat_id AND m.user_id = n.duty_user_id
		WHERE n.chat_id = ? AND n.pickup_day = ?`, chatID, day).Scan(&id, &name)
	if err != nil {
		if isNoRows(err) {
			return Member{}, false, nil
		}
		return Member{}, false, err
	}
	if !id.Valid {
		return Member{}, false, nil
	}
	return Member{UserID: id.Int64, Name: name.String}, true, nil
}

// NextDuty is for the rotation panel: who is (or will be) on duty for a pickup day, without
// changing anything.
func (s *Store) NextDuty(ctx context.Context, chatID int64, day string) (Member, bool, error) {
	if m, ok, err := s.DutyFor(ctx, chatID, day); err != nil || (ok && m.Name != "") {
		return m, ok, err
	}
	members, err := s.RotationList(ctx, chatID)
	if err != nil {
		return Member{}, false, err
	}
	next, err := rotationNext(ctx, s.R, chatID)
	if err != nil {
		return Member{}, false, err
	}
	m, ok := pickNext(members, next)
	return m, ok, nil
}
