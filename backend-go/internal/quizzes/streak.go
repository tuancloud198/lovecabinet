package quizzes

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"lovecabinet/api/internal/core"
)

// streak is the couple's stored quiz streak: the day of the last answer, the run as of that day, the best run.
type streak struct {
	Day  *core.Date
	Run  int64
	Best int64
}

// extended is the streak after an answer on `day`: a new consecutive day grows the run, the same day changes
// nothing (changed = false), any other day (after a gap, or earlier) starts over at 1; the best run stays.
func (s streak) extended(day core.Date) (streak, bool) {
	if s.Day != nil && s.Day.Equal(day.Time) {
		return s, false
	}
	consecutive := s.Day != nil && day.Sub(s.Day.Time) == 24*time.Hour
	run := int64(1)
	if consecutive {
		run = s.Run + 1
	}
	return streak{Day: &day, Run: run, Best: max(s.Best, run)}, true
}

// extendStreak is services.extend_streak: an answer on `day`, with the couple row locked.
func extendStreak(ctx context.Context, tx pgx.Tx, coupleID int64, day core.Date) error {
	var stored *time.Time
	var s streak
	err := tx.QueryRow(ctx, `SELECT quiz_streak_day, quiz_streak_run, quiz_streak_best FROM couples_couple WHERE id = $1 FOR UPDATE`, coupleID).
		Scan(&stored, &s.Run, &s.Best)
	if err != nil {
		return err // Couple.DoesNotExist: a server error there too
	}
	if stored != nil {
		d := core.DateOf(*stored)
		s.Day = &d
	}
	next, changed := s.extended(day)
	if !changed {
		return nil
	}
	_, err = tx.Exec(ctx, `UPDATE couples_couple SET quiz_streak_day = $2, quiz_streak_run = $3, quiz_streak_best = $4 WHERE id = $1`,
		coupleID, next.Day.Time, next.Run, next.Best)
	return err
}
