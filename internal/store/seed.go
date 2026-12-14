package store

import (
	"context"
	"fmt"
	"time"
)

// SeedFirstChatID is where the fake chats start. It lies above the largest ID Telegram hands
// out today, so a fake chat can never be a real person (and the bot never sends anything to it).
const SeedFirstChatID int64 = 4_000_000_000_000_000

// Seed fills the database with n fake, fully set-up chats (for load tests and for looking at the
// status page with realistic numbers, PLAN.md §5.7). Two chats share each address, as neighbours
// do. Every chat gets one or two reminders spread over the usual windows. Everything is written
// in one transaction, so it is fast even for 100,000 chats.
func (s *Store) Seed(ctx context.Context, n int, today time.Time) error {
	now := time.Now().Unix()
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	addrStmt, err := tx.PrepareContext(ctx, `
		INSERT OR IGNORE INTO addresses (address_key, provider, params_json, city, data_until, last_fetch_ok_at,
		                                 next_refresh_at, refresh_reason)
		VALUES (?, 'aha', '{}', ?, ?, ?, ?, 'verify')`)
	if err != nil {
		return err
	}
	pickStmt, err := tx.PrepareContext(ctx,
		"INSERT OR IGNORE INTO pickups (address_key, day, type_bit, raw_label, shifted) VALUES (?, ?, ?, 'seed', 0)")
	if err != nil {
		return err
	}
	chatStmt, err := tx.PrepareContext(ctx, `
		INSERT OR IGNORE INTO chats (chat_id, type, lang, zip, area_id, address_label, types_mask, setup_done, created_at)
		VALUES (?, 'private', ?, '30159', 'hannover', 'Seed', 15, 1, ?)`)
	if err != nil {
		return err
	}
	srcStmt, err := tx.PrepareContext(ctx,
		"INSERT OR IGNORE INTO chat_sources (chat_id, address_key, types_mask) VALUES (?, ?, 15)")
	if err != nil {
		return err
	}
	remStmt, err := tx.PrepareContext(ctx,
		"INSERT INTO reminders (chat_id, day_offset, window_start_min, send_min, types_mask) VALUES (?, ?, ?, ?, 0)")
	if err != nil {
		return err
	}

	const horizonDays = 120
	until := today.AddDate(0, 0, horizonDays).Format("2006-01-02")
	windows := [][2]int{{-1, 18 * 60}, {-1, 15 * 60}, {-1, 17 * 60}, {0, 6 * 60}}
	seenAddr := map[int]bool{}
	for i := 0; i < n; i++ {
		id := SeedFirstChatID + int64(i)
		addr := i / 2
		key := fmt.Sprintf("aha:seed:%d", addr)
		if !seenAddr[addr] {
			seenAddr[addr] = true
			if _, err := addrStmt.ExecContext(ctx, key, "Seedstadt", until, now, now+int64(30*24*3600)); err != nil {
				return err
			}
			// Four bins on different rhythms, shifted per address so pickups don't all fall on one day.
			for d := 0; d < horizonDays; d++ {
				day := today.AddDate(0, 0, d)
				off := (d + addr) % 28
				var bits []int
				if off%14 == 0 {
					bits = append(bits, 1<<0) // residual
				}
				if off%14 == 3 {
					bits = append(bits, 1<<1) // organic
				}
				if off%28 == 7 {
					bits = append(bits, 1<<2) // paper
				}
				if off%14 == 10 {
					bits = append(bits, 1<<3) // packaging
				}
				for _, b := range bits {
					if _, err := pickStmt.ExecContext(ctx, key, day.Format("2006-01-02"), b); err != nil {
						return err
					}
				}
			}
		}
		lang := "de"
		if i%5 == 0 {
			lang = "en"
		}
		if _, err := chatStmt.ExecContext(ctx, id, lang, now); err != nil {
			return err
		}
		if _, err := srcStmt.ExecContext(ctx, id, key); err != nil {
			return err
		}
		w := windows[i%len(windows)]
		if _, err := remStmt.ExecContext(ctx, id, w[0], w[1], Slot(id, w[0], w[1])); err != nil {
			return err
		}
		if i%3 == 0 { // every third chat has a second reminder
			w2 := windows[(i+1)%len(windows)]
			if w2 != w {
				if _, err := remStmt.ExecContext(ctx, id, w2[0], w2[1], Slot(id, w2[0], w2[1])); err != nil {
					return err
				}
			}
		}
	}
	return tx.Commit()
}

// Unseed removes everything Seed created (the chats cascade to their reminders and sources;
// the fake addresses go with their pickups).
func (s *Store) Unseed(ctx context.Context) error {
	for _, q := range []string{
		"DELETE FROM chats WHERE chat_id >= " + fmt.Sprint(SeedFirstChatID),
		"DELETE FROM addresses WHERE address_key LIKE 'aha:seed:%'",
	} {
		if _, err := s.W.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}
