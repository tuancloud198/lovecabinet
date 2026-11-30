// Package events ports backend/events (see backend-go/PORTING.md).
//
// EventViewSet (ScopedViewSet, scope couple): CRUD on the couple's events (birthdays, anniversaries...).
package events

import (
	"net/http"
	"time"

	"lovecabinet/api/internal/core"
	"lovecabinet/api/internal/couples"
)

// Register adds this module's endpoints.
func Register(app *core.App, mux *http.ServeMux) {
	app.Route(mux, "/api/events/{$}", core.Authenticated, map[string]core.Handler{"GET": list, "POST": create})
	app.Route(mux, "/api/events/{id}/{$}", core.Authenticated, map[string]core.Handler{
		"GET": retrieve, "PUT": update, "PATCH": update, "DELETE": destroy,
	})
}

const defaultEmoji = "🎂" // events.models.Event.emoji default

type event struct {
	ID, CoupleID int64
	Title        string
	Date         time.Time
	Emoji        string
}

const columns = `e.id, e.couple_id, e.title, e.date, e.emoji`

type scanner interface{ Scan(dest ...any) error }

func scan(row scanner) (*event, error) {
	e := &event{}
	return e, row.Scan(&e.ID, &e.CoupleID, &e.Title, &e.Date, &e.Emoji)
}

// JSON is EventSerializer: id, couple, title, date, emoji.
func (e *event) JSON() map[string]any {
	return map[string]any{"id": e.ID, "couple": e.CoupleID, "title": e.Title, "date": core.DateOf(e.Date).String(), "emoji": e.Emoji}
}

// ListJSON is GET /api/events/: the couple's events, newest first ("pair first" when not paired).
func ListJSON(c *core.Ctx) ([]map[string]any, error) {
	couple, err := c.CoupleFor()
	if err != nil {
		return nil, err
	}
	rows, err := c.DB.Query(c.Context(), `SELECT `+columns+` FROM events_event e WHERE e.couple_id = $1
		ORDER BY e.created_at DESC, e.id DESC`, couple.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		e, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e.JSON())
	}
	return out, rows.Err()
}

func list(c *core.Ctx) error {
	data, err := ListJSON(c)
	if err != nil {
		return err
	}
	return c.JSON(200, data)
}

// find is get_object(): an event of the user's couple, else 404.
func find(c *core.Ctx) (*event, error) {
	couple, err := c.CoupleFor()
	if err != nil {
		return nil, err
	}
	id, err := c.PathInt("id")
	if err != nil {
		return nil, err
	}
	e, err := scan(c.DB.QueryRow(c.Context(), `SELECT `+columns+` FROM events_event e WHERE e.couple_id = $1 AND e.id = $2`, couple.ID, id))
	if core.NoRows(err) {
		return nil, core.NoMatch("Event")
	}
	return e, err
}

type input struct {
	title, emoji *string
	date         *time.Time
}

// fields validates EventSerializer's input: title (required, 150), date (required), emoji (optional, 16).
func fields(c *core.Ctx, partial bool) (*input, error) {
	raw, err := c.Data()
	if err != nil {
		return nil, err
	}
	f := core.NewForm(couples.FormBlanks(c, raw, nil, []string{"emoji"}), partial)
	in := &input{}
	if s, ok := f.Str("title", true, false, 150); ok {
		in.title = &s
	}
	if d, ok := f.Date("date", true, false); ok {
		in.date = d
	}
	if s, ok := f.Str("emoji", false, false, 16); ok {
		in.emoji = &s
	}
	if err := f.Err(); err != nil {
		return nil, err
	}
	return in, nil
}

// create: validation first, then save_scoped (pair first).
func create(c *core.Ctx) error {
	in, err := fields(c, false)
	if err != nil {
		return err
	}
	couple, err := c.CoupleFor()
	if err != nil {
		return err
	}
	emoji := defaultEmoji
	if in.emoji != nil {
		emoji = *in.emoji
	}
	e, err := scan(c.DB.QueryRow(c.Context(), `INSERT INTO events_event AS e (created_at, couple_id, title, date, emoji)
		VALUES ($1, $2, $3, $4, $5) RETURNING `+columns, time.Now(), couple.ID, *in.title, *in.date, emoji))
	if err != nil {
		return err
	}
	return c.JSON(201, e.JSON())
}

func retrieve(c *core.Ctx) error {
	e, err := find(c)
	if err != nil {
		return err
	}
	return c.JSON(200, e.JSON())
}

func update(c *core.Ctx) error {
	e, err := find(c)
	if err != nil {
		return err
	}
	in, err := fields(c, c.R.Method == http.MethodPatch)
	if err != nil {
		return err
	}
	if in.title != nil {
		e.Title = *in.title
	}
	if in.date != nil {
		e.Date = *in.date
	}
	if in.emoji != nil {
		e.Emoji = *in.emoji
	}
	updated, err := scan(c.DB.QueryRow(c.Context(), `UPDATE events_event AS e SET title = $2, date = $3, emoji = $4 WHERE e.id = $1 RETURNING `+columns,
		e.ID, e.Title, e.Date, e.Emoji))
	if err != nil {
		return err
	}
	return c.JSON(200, updated.JSON())
}

// destroy: nothing points at an event, a plain delete.
func destroy(c *core.Ctx) error {
	e, err := find(c)
	if err != nil {
		return err
	}
	if _, err := c.DB.Exec(c.Context(), `DELETE FROM events_event WHERE id = $1`, e.ID); err != nil {
		return err
	}
	return c.NoContent()
}
