// Package jars ports backend/jars (see backend-go/PORTING.md).
//
// JarViewSet (ScopedViewSet, scope cabinet__couple): CRUD on the jars in the couple's cabinets.
package jars

import (
	"fmt"
	"net/http"
	"time"

	"lovecabinet/api/internal/core"
	"lovecabinet/api/internal/couples"
	"lovecabinet/api/internal/media"
)

// Register adds this module's endpoints.
func Register(app *core.App, mux *http.ServeMux) {
	app.Route(mux, "/api/jars/{$}", core.Authenticated, map[string]core.Handler{"GET": list, "POST": create})
	app.Route(mux, "/api/jars/{id}/{$}", core.Authenticated, map[string]core.Handler{
		"GET": retrieve, "PUT": update, "PATCH": update, "DELETE": destroy,
	})
}

// Model defaults (jars.models.Jar).
const (
	defaultEmoji = "❤️"
	defaultColor = "#FBE5DD"
)

type jar struct {
	ID, CabinetID int64
	Name          string
	Emoji         string
	Color         string
	MemoryCount   int64
}

// columns: the jar and its memory count (the viewset's annotate(memory_count=Count('memories'))).
const columns = `j.id, j.cabinet_id, j.name, j.emoji, j.color, (SELECT COUNT(*) FROM memories_memory m WHERE m.jar_id = j.id)`

type scanner interface{ Scan(dest ...any) error }

func scan(row scanner) (*jar, error) {
	j := &jar{}
	return j, row.Scan(&j.ID, &j.CabinetID, &j.Name, &j.Emoji, &j.Color, &j.MemoryCount)
}

// JSON is JarSerializer: for the cabinet, how many memories and the latest 6 memories' emojis (drawn inside
// the jar).
func (j *jar) JSON(emojis []string) map[string]any {
	if emojis == nil {
		emojis = []string{}
	}
	return map[string]any{"id": j.ID, "cabinet": j.CabinetID, "name": j.Name, "emoji": j.Emoji, "color": j.Color,
		"memory_count": j.MemoryCount, "emojis": emojis}
}

// emojisSQL ranks memories per jar by date desc, id desc and keeps the first 6 (JarSerializer.get_emojis).
const emojisSQL = `SELECT t.jar_id, t.emoji FROM (
	SELECT m.jar_id, m.emoji, ROW_NUMBER() OVER (PARTITION BY m.jar_id ORDER BY m.date DESC, m.id DESC) AS rank
	FROM memories_memory m INNER JOIN jars_jar j ON j.id = m.jar_id INNER JOIN cabinets_cabinet cb ON cb.id = j.cabinet_id
	WHERE %s) t WHERE t.rank <= 6 ORDER BY t.jar_id, t.rank`

// emojis is jar id -> the latest 6 emojis, for one couple's jars (one query for a whole list) or one jar.
func emojis(c *core.Ctx, where string, arg int64) (map[int64][]string, error) {
	rows, err := c.DB.Query(c.Context(), fmt.Sprintf(emojisSQL, where), arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byJar := map[int64][]string{}
	for rows.Next() {
		var id int64
		var emoji string
		if err := rows.Scan(&id, &emoji); err != nil {
			return nil, err
		}
		byJar[id] = append(byJar[id], emoji)
	}
	return byJar, rows.Err()
}

// listSQL is the viewset's queryset as Django runs it: select_related('cabinet') + annotate(Count('memories')).
// Since Django 3.1 Meta.ordering is not applied to GROUP BY queries, so there is no ORDER BY: the rows come
// in whatever order PostgreSQL's plan gives (usually jar id ascending, from the sorted GroupAggregate). The
// same SELECT list, joins and GROUP BY as Django's keep the plan, and so the order, the same.
const listSQL = `SELECT j.id, j.created_at, j.cabinet_id, j.name, j.emoji, j.color, COUNT(m.id) AS memory_count,
	cb.id, cb.created_at, cb.couple_id, cb.name, cb.year
	FROM jars_jar j LEFT OUTER JOIN memories_memory m ON (j.id = m.jar_id) INNER JOIN cabinets_cabinet cb ON (j.cabinet_id = cb.id)
	WHERE cb.couple_id = $1 GROUP BY j.id, cb.id`

// ListJSON is GET /api/jars/: the jars in the couple's cabinets ("pair first" when not paired).
func ListJSON(c *core.Ctx) ([]map[string]any, error) {
	couple, err := c.CoupleFor()
	if err != nil {
		return nil, err
	}
	rows, err := c.DB.Query(c.Context(), listSQL, couple.ID)
	if err != nil {
		return nil, err
	}
	var jars []*jar
	for rows.Next() {
		j := &jar{}
		var created, cabCreated time.Time
		var cabID, cabCouple, cabYear int64
		var cabName string
		err := rows.Scan(&j.ID, &created, &j.CabinetID, &j.Name, &j.Emoji, &j.Color, &j.MemoryCount, &cabID, &cabCreated, &cabCouple, &cabName, &cabYear)
		if err != nil {
			rows.Close()
			return nil, err
		}
		jars = append(jars, j)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(jars))
	if len(jars) == 0 {
		return out, nil
	}
	byJar, err := emojis(c, "cb.couple_id = $1", couple.ID)
	if err != nil {
		return nil, err
	}
	for _, j := range jars {
		out = append(out, j.JSON(byJar[j.ID]))
	}
	return out, nil
}

// one is a single jar's JSON (re-read after a change).
func one(c *core.Ctx, id int64) (map[string]any, error) {
	j, err := scan(c.DB.QueryRow(c.Context(), `SELECT `+columns+` FROM jars_jar j WHERE j.id = $1`, id))
	if err != nil {
		return nil, err
	}
	byJar, err := emojis(c, "m.jar_id = $1", id)
	if err != nil {
		return nil, err
	}
	return j.JSON(byJar[id]), nil
}

func list(c *core.Ctx) error {
	data, err := ListJSON(c)
	if err != nil {
		return err
	}
	return c.JSON(200, data)
}

// find is get_object(): a jar in one of the couple's cabinets, else 404.
func find(c *core.Ctx) (*jar, error) {
	couple, err := c.CoupleFor()
	if err != nil {
		return nil, err
	}
	id, err := c.PathInt("id")
	if err != nil {
		return nil, err
	}
	j, err := scan(c.DB.QueryRow(c.Context(), `SELECT `+columns+` FROM jars_jar j INNER JOIN cabinets_cabinet cb ON cb.id = j.cabinet_id
		WHERE cb.couple_id = $1 AND j.id = $2`, couple.ID, id))
	if core.NoRows(err) {
		return nil, core.NoMatch("Jar")
	}
	return j, err
}

type input struct {
	cabinet       int64 // the cabinet's id (0 = not given)
	cabinetCouple int64
	name          *string
	emoji         *string
	color         *string
}

// fields validates JarSerializer's input. cabinet is a PrimaryKeyRelatedField over every cabinet (any
// couple's: whose it is gets checked afterwards, by save_scoped).
func fields(c *core.Ctx, partial bool) (*input, error) {
	raw, err := c.Data()
	if err != nil {
		return nil, err
	}
	f := core.NewForm(couples.FormBlanks(c, raw, nil, []string{"emoji", "color"}), partial)
	in := &input{}
	if id, ok := f.Pk("cabinet", true); ok {
		err := c.DB.QueryRow(c.Context(), `SELECT couple_id FROM cabinets_cabinet WHERE id = $1`, *id).Scan(&in.cabinetCouple)
		switch {
		case core.NoRows(err):
			f.MissingPk("cabinet", *id)
		case err != nil:
			return nil, err
		default:
			in.cabinet = *id
		}
	}
	if s, ok := f.Str("name", true, false, 100); ok {
		in.name = &s
	}
	if s, ok := f.Str("emoji", false, false, 16); ok {
		in.emoji = &s
	}
	if s, ok := f.Str("color", false, false, 7); ok {
		in.color = &s
	}
	if err := f.Err(); err != nil {
		return nil, err
	}
	return in, nil
}

// create: validation first, then save_scoped (pair first; the cabinet must be the couple's).
func create(c *core.Ctx) error {
	in, err := fields(c, false)
	if err != nil {
		return err
	}
	couple, err := c.CoupleFor()
	if err != nil {
		return err
	}
	if in.cabinetCouple != couple.ID {
		return core.Invalid("Không có quyền truy cập.")
	}
	emoji, color := defaultEmoji, defaultColor
	if in.emoji != nil {
		emoji = *in.emoji
	}
	if in.color != nil {
		color = *in.color
	}
	var id int64
	if err := c.DB.QueryRow(c.Context(), `INSERT INTO jars_jar (created_at, cabinet_id, name, emoji, color) VALUES ($1, $2, $3, $4, $5) RETURNING id`,
		time.Now(), in.cabinet, *in.name, emoji, color).Scan(&id); err != nil {
		return err
	}
	data, err := one(c, id)
	if err != nil {
		return err
	}
	return c.JSON(201, data)
}

func retrieve(c *core.Ctx) error {
	j, err := find(c)
	if err != nil {
		return err
	}
	data, err := one(c, j.ID)
	if err != nil {
		return err
	}
	return c.JSON(200, data)
}

// update (PUT/PATCH, e.g. renaming a jar from its page): moving it to another couple's cabinet is refused.
func update(c *core.Ctx) error {
	j, err := find(c)
	if err != nil {
		return err
	}
	in, err := fields(c, c.R.Method == http.MethodPatch)
	if err != nil {
		return err
	}
	couple, err := c.CoupleFor()
	if err != nil {
		return err
	}
	if in.cabinet != 0 {
		if in.cabinetCouple != couple.ID {
			return core.Invalid("Không có quyền truy cập.")
		}
		j.CabinetID = in.cabinet
	}
	if in.name != nil {
		j.Name = *in.name
	}
	if in.emoji != nil {
		j.Emoji = *in.emoji
	}
	if in.color != nil {
		j.Color = *in.color
	}
	if _, err := c.DB.Exec(c.Context(), `UPDATE jars_jar SET cabinet_id = $2, name = $3, emoji = $4, color = $5 WHERE id = $1`,
		j.ID, j.CabinetID, j.Name, j.Emoji, j.Color); err != nil {
		return err
	}
	data, err := one(c, j.ID)
	if err != nil {
		return err
	}
	return c.JSON(200, data)
}

// destroy deletes the jar with its memories, photos (and their S3 files), taking the points back.
func destroy(c *core.Ctx) error {
	j, err := find(c)
	if err != nil {
		return err
	}
	if err := media.DeleteTree(c.Context(), c.App, media.Jar, j.ID); err != nil {
		return err
	}
	return c.NoContent()
}
