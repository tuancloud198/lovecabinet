package memories

// GET /api/bootstrap/ (common/bootstrap.py): everything the app loads when it opens, in one request.
// Each part is what that module's list endpoint returns: {me, couple, cabinets, jars, events, shop,
// recent_comments (the latest 20, for notifications)} plus, with ?memories=recent (the current app),
// recent_memories (the latest 20 added, compact), on_this_day and quiz_waiting (a count), and otherwise (apps
// from before) every memory as `memories` and every question as `quiz`; or {me, couple: null, invites} while
// not paired yet.

import (
	"net/http"
	"time"

	"lovecabinet/api/internal/cabinets"
	"lovecabinet/api/internal/core"
	"lovecabinet/api/internal/couples"
	"lovecabinet/api/internal/events"
	"lovecabinet/api/internal/invitations"
	"lovecabinet/api/internal/jars"
	"lovecabinet/api/internal/quizzes"
	"lovecabinet/api/internal/shop"
)

func init() {
	extra = append(extra, func(app *core.App, mux *http.ServeMux) {
		app.Route(mux, "/api/bootstrap/", core.Authenticated, map[string]core.Handler{"GET": bootstrap})
	})
}

type candidate struct {
	kind  string
	years int
	date  core.Date
}

// onThisDayDates: a week ago, a month ago and the same day 1, 2, 3… years ago, back to the couple's first
// memory (dates that don't exist, like 29/02 in other years, are skipped).
func onThisDayDates(today core.Date, firstDay *core.Date) []candidate {
	y, m, d := today.Date()
	monthYear := y
	if m == time.January {
		monthYear--
	}
	out := []candidate{{"week", 0, today.AddDays(-7)}}
	if ago, ok := core.Exact(monthYear, time.Month((int(m)-2+12)%12+1), d); ok {
		out = append(out, candidate{"month", 0, ago})
	}
	oldest := y
	if firstDay != nil && firstDay.Year() < y {
		oldest = firstDay.Year()
	}
	for n := 1; n <= y-oldest; n++ {
		if day, ok := core.Exact(y-n, m, d); ok {
			out = append(out, candidate{"year", n, day})
		}
	}
	return out
}

func bootstrap(c *core.Ctx) error {
	me := core.UserJSON(c.User)
	var paired bool
	if err := c.DB.QueryRow(c.Context(), `SELECT EXISTS (SELECT 1 FROM couples_membership WHERE user_id = $1)`, c.User.ID).Scan(&paired); err != nil {
		return err
	}
	if !paired {
		invites, err := invitations.ListJSON(c)
		if err != nil {
			return err
		}
		return c.JSON(200, map[string]any{"me": me, "couple": nil, "invites": invites})
	}
	coupleList, err := couples.ListJSON(c)
	if err != nil {
		return err
	}
	couple, err := c.CoupleFor()
	if err != nil {
		return err
	}
	recent, err := comments(c.Context(), c, `cm.memory_id IN (SELECT m.id FROM memories_memory m WHERE `+inCouple+`)`, `cm.created_at DESC, cm.id DESC`, 20, couple.ID)
	if err != nil {
		return err
	}
	out := map[string]any{"me": me, "couple": nil, "recent_comments": recent}
	if len(coupleList) > 0 {
		out["couple"] = coupleList[0]
	}
	if c.Query("memories") == "recent" { // the current app: each screen loads its own memories
		latest := coupleQuery(couple.ID)
		latest.limit = 20
		if out["recent_memories"], err = load(c.Context(), c, latest, true); err != nil {
			return err
		}
		var firstDay *core.Date
		if len(coupleList) > 0 {
			if s, ok := coupleList[0]["first_memory_date"].(string); ok {
				if d, ok := core.ParseDate(s); ok {
					firstDay = &d
				}
			}
		}
		candidates := onThisDayDates(c.Cfg.Today(), firstDay)
		days := make([]string, len(candidates))
		for i, cand := range candidates {
			days[i] = cand.date.String()
		}
		q := coupleQuery(couple.ID)
		q.add(`m.date = ANY($?::date[])`, days)
		q.order = "m.id"
		found, err := load(c.Context(), c, q, true)
		if err != nil {
			return err
		}
		byDay := map[string][]map[string]any{}
		for _, m := range found {
			day := m["date"].(string)
			byDay[day] = append(byDay[day], m)
		}
		onThisDay := []map[string]any{} // only the dates with memories
		for _, cand := range candidates {
			day := cand.date.String()
			if list, ok := byDay[day]; ok {
				onThisDay = append(onThisDay, map[string]any{"kind": cand.kind, "years": cand.years, "date": day, "memories": list})
			}
		}
		out["on_this_day"] = onThisDay
		var waiting int64 // the quiz tab loads its questions; the nav only needs to know if one waits for this user
		if err := c.DB.QueryRow(c.Context(), `SELECT count(*) FROM quizzes_question q WHERE q.couple_id = $1 AND q.author_id <> $2
			AND NOT EXISTS (SELECT 1 FROM quizzes_answer a WHERE a.question_id = q.id)`, couple.ID, c.User.ID).Scan(&waiting); err != nil {
			return err
		}
		out["quiz_waiting"] = waiting
	} else { // apps from before: every memory and question
		if out["memories"], err = ListJSON(c); err != nil {
			return err
		}
		if out["quiz"], err = quizzes.ListJSON(c); err != nil {
			return err
		}
	}
	if out["cabinets"], err = cabinets.ListJSON(c); err != nil {
		return err
	}
	if out["jars"], err = jars.ListJSON(c); err != nil {
		return err
	}
	if out["events"], err = events.ListJSON(c); err != nil {
		return err
	}
	if out["shop"], err = shop.StateJSON(c, couple); err != nil {
		return err
	}
	return c.JSON(200, out)
}
