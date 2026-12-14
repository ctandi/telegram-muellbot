package store

import (
	"context"
	"time"
)

// MaxCityRequestsPerDay limits how many cities one chat can request per day (PLAN.md §4.8).
const MaxCityRequestsPerDay = 3

// AddCityRequest records that a chat wishes for a city. One request per chat and city:
// asking again changes nothing. It returns:
//   - limited: the chat has used up its requests for today (nothing was stored)
//   - total: how many chats want this city now (including this one)
func (s *Store) AddCityRequest(ctx context.Context, chatID int64, cityNorm, cityDisplay, zip string) (total int, limited bool, err error) {
	now := time.Now()
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).Unix()
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()

	var exists int
	if err := tx.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM city_requests WHERE chat_id = ? AND city_norm = ?", chatID, cityNorm).Scan(&exists); err != nil {
		return 0, false, err
	}
	if exists == 0 {
		var today int
		if err := tx.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM city_requests WHERE chat_id = ? AND created_at >= ?", chatID, dayStart).Scan(&today); err != nil {
			return 0, false, err
		}
		if today >= MaxCityRequestsPerDay {
			return 0, true, nil
		}
		var zipVal any
		if zip != "" {
			zipVal = zip
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO city_requests (city_norm, city_display, postal_code, chat_id, created_at)
			VALUES (?, ?, ?, ?, ?)`, cityNorm, cityDisplay, zipVal, chatID, now.Unix()); err != nil {
			return 0, false, err
		}
	}
	if err := tx.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM city_requests WHERE city_norm = ?", cityNorm).Scan(&total); err != nil {
		return 0, false, err
	}
	return total, false, tx.Commit()
}

// CityRequestSummary is one line of the list on the status page. Totals only:
// who asked is never shown there (PLAN.md §8.1).
type CityRequestSummary struct {
	CityNorm string
	City     string // display name of the most recent request
	ZIP      string // most recent postal code given, may be empty
	Count    int
	Last     int64
	Status   string // open | planned | done | declined
}

// CityRequestSummaries lists the requested cities, most wished first.
func (s *Store) CityRequestSummaries(ctx context.Context) ([]CityRequestSummary, error) {
	rows, err := s.R.QueryContext(ctx, `
		SELECT r.city_norm,
		       (SELECT city_display FROM city_requests x WHERE x.city_norm = r.city_norm ORDER BY created_at DESC LIMIT 1),
		       COALESCE((SELECT postal_code FROM city_requests x WHERE x.city_norm = r.city_norm AND postal_code IS NOT NULL
		                 ORDER BY created_at DESC LIMIT 1), ''),
		       COUNT(*), MAX(r.created_at), COALESCE(st.status, 'open')
		FROM city_requests r
		LEFT JOIN city_request_status st ON st.city_norm = r.city_norm
		GROUP BY r.city_norm
		ORDER BY COUNT(*) DESC, MAX(r.created_at) DESC
		LIMIT 500`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CityRequestSummary
	for rows.Next() {
		var c CityRequestSummary
		if err := rows.Scan(&c.CityNorm, &c.City, &c.ZIP, &c.Count, &c.Last, &c.Status); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
