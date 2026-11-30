package core

import (
	"context"
	"time"
)

// Couple is a couples_couple row.
type Couple struct {
	ID             int64
	CreatedAt      time.Time
	Name           string
	MetOn          *time.Time
	DatingSince    *time.Time
	PetName        string
	PetType        string
	PetMood        string
	PointsEarned   int64
	PointsSpent    int64
	QuizStreakDay  *time.Time
	QuizStreakRun  int64
	QuizStreakBest int64
}

const CoupleColumns = `c.id, c.created_at, c.name, c.met_on, c.dating_since, c.pet_name, c.pet_type, c.pet_mood, c.points_earned, c.points_spent, c.quiz_streak_day, c.quiz_streak_run, c.quiz_streak_best`

func ScanCouple(row scanner) (*Couple, error) {
	c := &Couple{}
	err := row.Scan(&c.ID, &c.CreatedAt, &c.Name, &c.MetOn, &c.DatingSince, &c.PetName, &c.PetType, &c.PetMood, &c.PointsEarned, &c.PointsSpent, &c.QuizStreakDay, &c.QuizStreakRun, &c.QuizStreakBest)
	return c, err
}

// Balance is points_balance: earned - spent, never below 0.
func (c *Couple) Balance() int64 {
	if c.PointsEarned < c.PointsSpent {
		return 0
	}
	return c.PointsEarned - c.PointsSpent
}

// CurrentStreak is couples.models.current_streak: (current, longest); the stored run is still alive
// through today if the last answer was yesterday.
func (c *Couple) CurrentStreak(today Date) (int64, int64) {
	if c.QuizStreakDay != nil && today.Sub(DateOf(*c.QuizStreakDay).Time) <= 24*time.Hour {
		return c.QuizStreakRun, c.QuizStreakBest
	}
	return 0, c.QuizStreakBest
}

// CoupleFor is common.services.couple_for: the user's couple, looked up once per request;
// "Bạn cần ghép đôi trước." (400) when not paired.
func (c *Ctx) CoupleFor() (*Couple, error) {
	v, err := c.Cached("couple", func() (any, error) {
		couple, err := FindCouple(c.Context(), c.DB, c.User.ID)
		if NoRows(err) {
			return nil, Invalid("Bạn cần ghép đôi trước.")
		}
		return couple, err
	})
	if err != nil {
		return nil, err
	}
	return v.(*Couple), nil
}

// FindCouple is the couple a user belongs to (pgx.ErrNoRows if none).
func FindCouple(ctx context.Context, db Querier, userID int64) (*Couple, error) {
	return ScanCouple(db.QueryRow(ctx, `SELECT `+CoupleColumns+` FROM couples_membership m JOIN couples_couple c ON c.id = m.couple_id WHERE m.user_id = $1 LIMIT 1`, userID))
}

// ForgetCouple drops the cached couple (after changing it in this request).
func (c *Ctx) ForgetCouple() {
	if c.cache != nil {
		delete(c.cache, "couple")
	}
}
