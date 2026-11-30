package core

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Points (couples/models.py, couples/points.py): each memory and each answered quiz question earns the
// couple points, at most DailyPointsLimit a day (memories + answers together, reset at local midnight),
// tracked per day in couples_dailypoints (a row is made the first time points are earned that day).
const (
	MemoryPoints     = 10
	QuizPoints       = 2
	DailyPointsLimit = 100
)

// TodayPoints is (earned today, today's limit); no row yet = (0, the current limit).
func TodayPoints(ctx context.Context, db Querier, cfg Config, coupleID int64) (int64, int64, error) {
	var earned, limit int64
	err := db.QueryRow(ctx, `SELECT earned, "limit" FROM couples_dailypoints WHERE couple_id = $1 AND day = $2`, coupleID, cfg.Today().Time).Scan(&earned, &limit)
	if NoRows(err) {
		return 0, DailyPointsLimit, nil
	}
	return earned, limit, err
}

// Award gives the couple up to `points`, as much as today's limit still allows; returns what was given.
// Runs in tx with the couple row locked (one award at a time per couple), like couples.points.award.
func Award(ctx context.Context, tx pgx.Tx, cfg Config, coupleID int64, points int64) (int64, error) {
	var locked int64
	if err := tx.QueryRow(ctx, `SELECT id FROM couples_couple WHERE id = $1 FOR UPDATE`, coupleID).Scan(&locked); err != nil {
		if NoRows(err) {
			return 0, nil
		}
		return 0, err
	}
	today := cfg.Today().Time
	var earned, limit int64
	err := tx.QueryRow(ctx, `INSERT INTO couples_dailypoints (couple_id, day, "limit", earned) VALUES ($1, $2, $3, 0)
		ON CONFLICT (couple_id, day) DO UPDATE SET earned = couples_dailypoints.earned RETURNING earned, "limit"`, coupleID, today, DailyPointsLimit).Scan(&earned, &limit)
	if err != nil {
		return 0, err
	}
	given := limit - earned
	if points < given {
		given = points
	}
	if given < 0 {
		given = 0
	}
	if given > 0 {
		if _, err := tx.Exec(ctx, `UPDATE couples_dailypoints SET earned = earned + $3 WHERE couple_id = $1 AND day = $2`, coupleID, today, given); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, `UPDATE couples_couple SET points_earned = points_earned + $2 WHERE id = $1`, coupleID, given); err != nil {
			return 0, err
		}
	}
	return given, nil
}

// TakeBack removes points a deleted memory earned on `earnedOn`, from the total and from that day's row
// (so deleting a memory made today gives today's allowance back).
func TakeBack(ctx context.Context, tx pgx.Tx, coupleID int64, points int64, earnedOn Date) error {
	if points == 0 {
		return nil
	}
	var locked int64
	if err := tx.QueryRow(ctx, `SELECT id FROM couples_couple WHERE id = $1 FOR UPDATE`, coupleID).Scan(&locked); err != nil {
		if NoRows(err) {
			return nil
		}
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE couples_couple SET points_earned = points_earned - $2 WHERE id = $1`, coupleID, points); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE couples_dailypoints SET earned = GREATEST(0, earned - $3) WHERE couple_id = $1 AND day = $2`, coupleID, earnedOn.Time, points)
	return err
}

// OwnedThemes is shop.services.owned_themes: the theme names ("pink") the user's couple bought.
func OwnedThemes(ctx context.Context, db Querier, userID int64) (map[string]bool, error) {
	rows, err := db.Query(ctx, `SELECT p.item FROM shop_purchase p JOIN shop_shopitem s ON s.key = p.item
		JOIN couples_membership m ON m.couple_id = p.couple_id WHERE m.user_id = $1 AND s.kind = 'theme'`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	owned := map[string]bool{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		if len(key) > 6 && key[:6] == "theme_" {
			owned[key[6:]] = true
		} else {
			owned[key] = true
		}
	}
	return owned, rows.Err()
}
