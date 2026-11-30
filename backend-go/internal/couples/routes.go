// Package couples ports backend/couples (see backend-go/PORTING.md).
//
// CoupleViewSet (UpdateModelMixin + ReadOnlyModelViewSet): members can read their couple and update its name,
// our dates (met / dating since) and pet. No create or delete (405).
package couples

import (
	"net/http"
	"time"

	"lovecabinet/api/internal/core"
)

// Register adds this module's endpoints.
func Register(app *core.App, mux *http.ServeMux) {
	app.Route(mux, "/api/couples/{$}", core.Authenticated, map[string]core.Handler{"GET": list})
	app.Route(mux, "/api/couples/{id}/{$}", core.Authenticated, map[string]core.Handler{
		"GET": retrieve, "PUT": update, "PATCH": update,
	})
}

var (
	petTypes = []string{"dog", "cat", "capybara", "honey_badger", "hamster", "ragdog"}
	// '' = the automatic mood (from the latest memory)
	petMoods = []string{"", "neutral", "happy", "shy", "excited"}
)

// ListJSON is GET /api/couples/: the user's couple in a list ([] while not paired; couples.services.for_user
// doesn't ask couple_for, so no "pair first" error here).
func ListJSON(c *core.Ctx) ([]map[string]any, error) {
	rows, err := c.DB.Query(c.Context(), `SELECT `+core.CoupleColumns+` FROM couples_couple c
		JOIN couples_membership m ON m.couple_id = c.id WHERE m.user_id = $1 ORDER BY c.created_at DESC, c.id DESC`, c.User.ID)
	if err != nil {
		return nil, err
	}
	var couples []*core.Couple
	for rows.Next() {
		couple, err := core.ScanCouple(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		couples = append(couples, couple)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(couples))
	for _, couple := range couples {
		data, err := JSON(c, couple)
		if err != nil {
			return nil, err
		}
		out = append(out, data)
	}
	return out, nil
}

// JSON is CoupleSerializer.
func JSON(c *core.Ctx, couple *core.Couple) (map[string]any, error) {
	ctx := c.Context()
	members, err := membersJSON(c, couple.ID)
	if err != nil {
		return nil, err
	}
	// Count, first/last day and the latest addition, in one query (the app no longer loads every memory).
	var count int64
	var first, last, lastAdded *time.Time
	err = c.DB.QueryRow(ctx, `SELECT COUNT(m.id), MIN(m.date), MAX(m.date), MAX(m.created_at) FROM memories_memory m
		JOIN jars_jar j ON j.id = m.jar_id JOIN cabinets_cabinet cb ON cb.id = j.cabinet_id WHERE cb.couple_id = $1`, couple.ID).
		Scan(&count, &first, &last, &lastAdded)
	if err != nil {
		return nil, err
	}
	earnedToday, limit, err := core.TodayPoints(ctx, c.DB, c.Cfg, couple.ID)
	if err != nil {
		return nil, err
	}
	streak, best := couple.CurrentStreak(c.Cfg.Today())
	var lastAt any
	if lastAdded != nil {
		lastAt = UTCISO(*lastAdded) // the pet's mood
	}
	return map[string]any{
		"id": couple.ID, "name": couple.Name, "met_on": core.DateOrNil(couple.MetOn), "dating_since": core.DateOrNil(couple.DatingSince),
		"pet_name": couple.PetName, "pet_type": couple.PetType, "pet_mood": couple.PetMood,
		"points_earned": couple.PointsEarned, "points_spent": couple.PointsSpent,
		"points_today": earnedToday, "daily_points_limit": limit, // earned today, towards daily_points_limit
		"quiz_streak": streak, "quiz_max_streak": best,
		"members":      members,
		"memory_count": count, "first_memory_date": core.DateOrNil(first), "last_memory_date": core.DateOrNil(last),
		"last_memory_at": lastAt,
	}, nil
}

// membersJSON is obj.memberships.select_related('user'): Membership has no ordering, so neither does this
// query (same shape as Django's, so PostgreSQL returns the same order).
func membersJSON(c *core.Ctx, coupleID int64) ([]map[string]any, error) {
	rows, err := c.DB.Query(c.Context(), `SELECT `+core.UserColumns+` FROM couples_membership m
		INNER JOIN users_user u ON u.id = m.user_id WHERE m.couple_id = $1`, coupleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	members := []map[string]any{}
	for rows.Next() {
		u, err := core.ScanUser(rows)
		if err != nil {
			return nil, err
		}
		members = append(members, core.UserJSON(u))
	}
	return members, rows.Err()
}

func list(c *core.Ctx) error {
	data, err := ListJSON(c)
	if err != nil {
		return err
	}
	return c.JSON(200, data)
}

// find is the viewset's get_object(): only the user's own couple, else 404.
func find(c *core.Ctx) (*core.Couple, error) {
	id, err := c.PathInt("id")
	if err != nil {
		return nil, err
	}
	couple, err := core.ScanCouple(c.DB.QueryRow(c.Context(), `SELECT `+core.CoupleColumns+` FROM couples_couple c
		JOIN couples_membership m ON m.couple_id = c.id WHERE m.user_id = $1 AND c.id = $2 LIMIT 1`, c.User.ID, id))
	if core.NoRows(err) {
		return nil, core.NoMatch("Couple")
	}
	return couple, err
}

func retrieve(c *core.Ctx) error {
	couple, err := find(c)
	if err != nil {
		return err
	}
	data, err := JSON(c, couple)
	if err != nil {
		return err
	}
	return c.JSON(200, data)
}

// update is PUT/PATCH (every field is optional, so both validate the same way). points_earned /
// points_spent are read-only: ignored if sent.
func update(c *core.Ctx) error {
	couple, err := find(c)
	if err != nil {
		return err
	}
	raw, err := c.Data()
	if err != nil {
		return err
	}
	data := FormBlanks(c, raw, []string{"met_on", "dating_since"}, []string{"name", "pet_name", "pet_type"})
	f := core.NewForm(data, c.R.Method == http.MethodPatch)
	name, hasName := f.Str("name", false, false, 100)
	metOn, hasMet := f.Date("met_on", false, true)
	since, hasSince := f.Date("dating_since", false, true)
	petName, hasPetName := f.Str("pet_name", false, false, 50)
	petType, hasPetType := f.Choice("pet_type", false, petTypes)
	if hasPetType && petType != "dog" {
		// The dog is everyone's; other pets are bought in the shop (item 'pet_<type>'). Growth is shared.
		var owned bool
		if err := c.DB.QueryRow(c.Context(), `SELECT EXISTS(SELECT 1 FROM shop_purchase WHERE couple_id = $1 AND item = $2)`,
			couple.ID, "pet_"+petType).Scan(&owned); err != nil {
			return err
		}
		if !owned {
			f.Errs.Add("pet_type", "Hai bạn chưa có bạn nhỏ này, hãy ghé cửa hàng nhé.")
			hasPetType = false
		}
	}
	petMood, hasPetMood := f.Choice("pet_mood", false, petMoods)
	if err := f.Err(); err != nil {
		return err
	}
	if hasName {
		couple.Name = name
	}
	if hasMet {
		couple.MetOn = metOn
	}
	if hasSince {
		couple.DatingSince = since
	}
	if hasPetName {
		couple.PetName = petName
	}
	if hasPetType {
		couple.PetType = petType
	}
	if hasPetMood {
		couple.PetMood = petMood
	}
	if msg := validateDates(couple.MetOn, couple.DatingSince, c.Cfg.Today()); msg != "" {
		return core.NonField(msg)
	}
	// update_couple: serializer.save(). Only the editable columns are written (Django's save() writes every
	// column back from the instance; the points columns are read-only here anyway).
	updated, err := core.ScanCouple(c.DB.QueryRow(c.Context(), `UPDATE couples_couple AS c SET name = $2, met_on = $3,
		dating_since = $4, pet_name = $5, pet_type = $6, pet_mood = $7 WHERE c.id = $1 RETURNING `+core.CoupleColumns,
		couple.ID, couple.Name, couple.MetOn, couple.DatingSince, couple.PetName, couple.PetType, couple.PetMood))
	if err != nil {
		return err
	}
	c.ForgetCouple()
	out, err := JSON(c, updated)
	if err != nil {
		return err
	}
	return c.JSON(200, out)
}

// validateDates is CoupleSerializer.validate (on the dates after the update): "" when fine.
func validateDates(met, since *time.Time, today core.Date) string {
	for _, d := range []*time.Time{met, since} {
		if d != nil && core.DateOf(*d).After(today.Time) {
			return "Ngày không được ở tương lai."
		}
	}
	if met != nil && since != nil && core.DateOf(*since).Before(core.DateOf(*met).Time) {
		return "Ngày yêu nhau phải sau ngày gặp nhau."
	}
	return ""
}
