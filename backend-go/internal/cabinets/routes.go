// Package cabinets ports backend/cabinets (see backend-go/PORTING.md).
//
// CabinetViewSet (ScopedViewSet, scope couple): CRUD on the couple's cabinets, one per year.
package cabinets

import (
	"net/http"
	"time"

	"lovecabinet/api/internal/core"
	"lovecabinet/api/internal/couples"
	"lovecabinet/api/internal/media"
)

// Register adds this module's endpoints.
func Register(app *core.App, mux *http.ServeMux) {
	app.Route(mux, "/api/cabinets/{$}", core.Authenticated, map[string]core.Handler{"GET": list, "POST": create})
	app.Route(mux, "/api/cabinets/{id}/{$}", core.Authenticated, map[string]core.Handler{
		"GET": retrieve, "PUT": update, "PATCH": update, "DELETE": destroy,
	})
}

// DefaultYear is Cabinet.year's model default (also the serializer field's default: a create or PUT without
// a year means this year, as Django's IntegerField(default=2026) does).
const DefaultYear = 2026

// maxYear is a PositiveIntegerField's upper bound on PostgreSQL (DRF's max_value for it).
const maxYear = 2147483647

type cabinet struct {
	ID, CoupleID int64
	Name         string
	Year         int64
}

const columns = `cb.id, cb.couple_id, cb.name, cb.year`

type scanner interface{ Scan(dest ...any) error }

func scan(row scanner) (*cabinet, error) {
	cb := &cabinet{}
	return cb, row.Scan(&cb.ID, &cb.CoupleID, &cb.Name, &cb.Year)
}

// JSON is CabinetSerializer: id, couple, name, year.
func (cb *cabinet) JSON() map[string]any {
	return map[string]any{"id": cb.ID, "couple": cb.CoupleID, "name": cb.Name, "year": cb.Year}
}

// ListJSON is GET /api/cabinets/: the couple's cabinets, newest first ("pair first" when not paired).
func ListJSON(c *core.Ctx) ([]map[string]any, error) {
	couple, err := c.CoupleFor()
	if err != nil {
		return nil, err
	}
	rows, err := c.DB.Query(c.Context(), `SELECT `+columns+` FROM cabinets_cabinet cb WHERE cb.couple_id = $1
		ORDER BY cb.created_at DESC, cb.id DESC`, couple.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		cb, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, cb.JSON())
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

// find is get_object(): a cabinet of the user's couple, else 404.
func find(c *core.Ctx) (*cabinet, error) {
	couple, err := c.CoupleFor()
	if err != nil {
		return nil, err
	}
	id, err := c.PathInt("id")
	if err != nil {
		return nil, err
	}
	cb, err := scan(c.DB.QueryRow(c.Context(), `SELECT `+columns+` FROM cabinets_cabinet cb WHERE cb.couple_id = $1 AND cb.id = $2`, couple.ID, id))
	if core.NoRows(err) {
		return nil, core.NoMatch("Cabinet")
	}
	return cb, err
}

// sameYear is the couple's other cabinet for that year (Cabinet.objects.filter(...).exclude(pk).first()).
func sameYear(c *core.Ctx, coupleID, year, exclude int64) (*cabinet, error) {
	cb, err := scan(c.DB.QueryRow(c.Context(), `SELECT `+columns+` FROM cabinets_cabinet cb WHERE cb.couple_id = $1 AND cb.year = $2
		AND cb.id <> $3 ORDER BY cb.created_at DESC, cb.id DESC LIMIT 1`, coupleID, year, exclude))
	if core.NoRows(err) {
		return nil, nil
	}
	return cb, err
}

// fields validates CabinetSerializer's input: name (required), year (default 2026, skipped when PATCHed
// without it). Returns the name (if given) and the year to use (nil = keep the current one).
func fields(c *core.Ctx, partial bool) (name string, hasName bool, year *int64, err error) {
	raw, err := c.Data()
	if err != nil {
		return "", false, nil, err
	}
	f := core.NewForm(couples.FormBlanks(c, raw, nil, []string{"year"}), partial)
	name, hasName = f.Str("name", true, false, 100)
	year, hasYear := f.Int("year", false, core.Int64p(0), core.Int64p(maxYear))
	if err := f.Err(); err != nil {
		return "", false, nil, err
	}
	return name, hasName, resolveYear(year, hasYear, partial), nil
}

// resolveYear: a given year, else the field default unless partial (DRF skips defaults on PATCH).
func resolveYear(year *int64, given, partial bool) *int64 {
	if given {
		return year
	}
	if partial {
		return nil
	}
	return core.Int64p(DefaultYear)
}

// create is cabinets.services.save for a new cabinet: a couple has one cabinet per year, and creating a year
// that already exists returns that cabinet (201). The partner's app may not have seen a cabinet the other
// one just created, so asking for it again is normal and must not make a second cabinet.
func create(c *core.Ctx) error {
	name, _, year, err := fields(c, false)
	if err != nil {
		return err
	}
	couple, err := c.CoupleFor()
	if err != nil {
		return err
	}
	existing, err := sameYear(c, couple.ID, *year, 0)
	if err != nil {
		return err
	}
	if existing != nil {
		return c.JSON(201, existing.JSON())
	}
	cb, err := scan(c.DB.QueryRow(c.Context(), `INSERT INTO cabinets_cabinet AS cb (created_at, couple_id, name, year)
		VALUES ($1, $2, $3, $4) RETURNING `+columns, time.Now(), couple.ID, name, *year))
	if core.IsUniqueViolation(err, "") {
		// Both partners created the same year at the same moment: use the one that won.
		existing, ferr := sameYear(c, couple.ID, *year, 0)
		if ferr != nil {
			return ferr
		}
		if existing == nil {
			return err
		}
		return c.JSON(201, existing.JSON())
	}
	if err != nil {
		return err
	}
	return c.JSON(201, cb.JSON())
}

func retrieve(c *core.Ctx) error {
	cb, err := find(c)
	if err != nil {
		return err
	}
	return c.JSON(200, cb.JSON())
}

// update (PUT/PATCH): moving a cabinet to a year the couple already has is refused.
func update(c *core.Ctx) error {
	cb, err := find(c)
	if err != nil {
		return err
	}
	name, hasName, year, err := fields(c, c.R.Method == http.MethodPatch)
	if err != nil {
		return err
	}
	if hasName {
		cb.Name = name
	}
	if year != nil {
		cb.Year = *year
	}
	existing, err := sameYear(c, cb.CoupleID, cb.Year, cb.ID)
	if err != nil {
		return err
	}
	if existing != nil {
		return core.Invalid("Tủ của năm này đã tồn tại.")
	}
	updated, err := scan(c.DB.QueryRow(c.Context(), `UPDATE cabinets_cabinet AS cb SET name = $2, year = $3 WHERE cb.id = $1 RETURNING `+columns,
		cb.ID, cb.Name, cb.Year))
	if err != nil {
		return err // a same-year race on update is a 500 in Django too (the IntegrityError is re-raised)
	}
	return c.JSON(200, updated.JSON())
}

// destroy deletes the cabinet with its jars, memories, photos (and their S3 files), taking the points back.
func destroy(c *core.Ctx) error {
	cb, err := find(c)
	if err != nil {
		return err
	}
	if err := media.DeleteTree(c.Context(), c.App, media.Cabinet, cb.ID); err != nil {
		return err
	}
	return c.NoContent()
}
