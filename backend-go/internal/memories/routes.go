// Package memories ports backend/memories: the memory list (with per-screen filters), a memory with its photos,
// comments and likes, saving one (points + uploaded photos in one transaction), comments, likes, and
// GET /api/bootstrap/ (bootstrap.go).
package memories

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"lovecabinet/api/internal/core"
	"lovecabinet/api/internal/couples"
	"lovecabinet/api/internal/media"
	"lovecabinet/api/internal/photos"
)

// extra registers routes defined in other files of this package (bootstrap.go).
var extra []func(*core.App, *http.ServeMux)

func Register(app *core.App, mux *http.ServeMux) {
	app.Route(mux, "/api/memories/", core.Authenticated, map[string]core.Handler{"GET": list, "POST": create})
	app.Route(mux, "/api/memories/{id}/", core.Authenticated, map[string]core.Handler{
		"GET": retrieve, "PUT": func(c *core.Ctx) error { return update(c, false) },
		"PATCH": func(c *core.Ctx) error { return update(c, true) }, "DELETE": destroy,
	})
	app.Route(mux, "/api/memories/{id}/comment/", core.Authenticated, map[string]core.Handler{"POST": comment})
	app.Route(mux, "/api/memories/{id}/react/", core.Authenticated, map[string]core.Handler{"POST": react})
	for _, register := range extra {
		register(app, mux)
	}
}

// ---- reading memories (MemorySerializer / MemoryListSerializer)

type memory struct {
	ID         int64
	CreatedAt  time.Time
	JarID      int64
	AuthorID   int64
	AuthorName string
	Title      string
	Story      string
	Date       time.Time
	Emoji      string
	Latitude   *float64
	Longitude  *float64
	Place      string
}

const columns = `m.id, m.created_at, m.jar_id, m.author_id, u.display_name, m.title, m.story, m.date, m.emoji, m.latitude, m.longitude, m.place`

// inCouple limits memories (alias m) to a couple's cabinets ($1 = couple id): the viewset's scope.
const inCouple = `m.jar_id IN (SELECT j.id FROM jars_jar j JOIN cabinets_cabinet cb ON cb.id = j.cabinet_id WHERE cb.couple_id = $1)`

// query picks memories: WHERE / ORDER BY / LIMIT on alias m.
type query struct {
	where []string
	args  []any
	order string
	limit int
}

func (q *query) add(cond string, arg any) {
	q.args = append(q.args, arg)
	q.where = append(q.where, strings.ReplaceAll(cond, "$?", "$"+strconv.Itoa(len(q.args))))
}

func coupleQuery(coupleID int64) *query {
	return &query{where: []string{inCouple}, args: []any{coupleID}, order: "m.created_at DESC, m.id DESC"}
}

// load reads memories with what they show: photos, likes, and comments (full) or how many (compact).
func load(ctx context.Context, c *core.Ctx, q *query, compact bool) ([]map[string]any, error) {
	sql := `SELECT ` + columns + ` FROM memories_memory m JOIN users_user u ON u.id = m.author_id WHERE ` + strings.Join(q.where, " AND ") + ` ORDER BY ` + q.order
	if q.limit > 0 {
		sql += ` LIMIT ` + strconv.Itoa(q.limit)
	}
	rows, err := c.DB.Query(ctx, sql, q.args...)
	if err != nil {
		return nil, err
	}
	var list []*memory
	for rows.Next() {
		m := &memory{}
		if err := rows.Scan(&m.ID, &m.CreatedAt, &m.JarID, &m.AuthorID, &m.AuthorName, &m.Title, &m.Story, &m.Date, &m.Emoji, &m.Latitude, &m.Longitude, &m.Place); err != nil {
			rows.Close()
			return nil, err
		}
		list = append(list, m)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(list))
	if len(list) == 0 {
		return out, nil
	}
	ids := make([]int64, len(list))
	for i, m := range list {
		ids[i] = m.ID
	}
	// photos (newest first, the model's ordering)
	photoList, err := media.Load(ctx, c.DB, `p.memory_id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	photosOf := map[int64][]map[string]any{}
	for _, p := range photoList {
		photosOf[*p.MemoryID] = append(photosOf[*p.MemoryID], media.JSON(c.Cfg, p, compact))
	}
	// likes
	likes, liked := map[int64]int{}, map[int64]bool{}
	rrows, err := c.DB.Query(ctx, `SELECT memory_id, author_id FROM memories_reaction WHERE memory_id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	for rrows.Next() {
		var mid, author int64
		if err := rrows.Scan(&mid, &author); err != nil {
			rrows.Close()
			return nil, err
		}
		likes[mid]++
		liked[mid] = liked[mid] || author == c.User.ID
	}
	rrows.Close()
	if err := rrows.Err(); err != nil {
		return nil, err
	}
	// comments, or just how many
	commentsOf := map[int64][]map[string]any{}
	counts := map[int64]int{}
	if compact {
		crows, err := c.DB.Query(ctx, `SELECT memory_id, count(*) FROM memories_comment WHERE memory_id = ANY($1) GROUP BY memory_id`, ids)
		if err != nil {
			return nil, err
		}
		for crows.Next() {
			var mid int64
			var n int
			if err := crows.Scan(&mid, &n); err != nil {
				crows.Close()
				return nil, err
			}
			counts[mid] = n
		}
		crows.Close()
		if err := crows.Err(); err != nil {
			return nil, err
		}
	} else {
		all, err := comments(ctx, c, `cm.memory_id = ANY($1)`, `cm.created_at DESC, cm.id DESC`, 0, ids)
		if err != nil {
			return nil, err
		}
		for _, cm := range all {
			mid := cm["memory"].(int64)
			delete(cm, "memory")
			commentsOf[mid] = append(commentsOf[mid], cm)
			counts[mid]++
		}
	}
	for _, m := range list {
		item := map[string]any{
			"id": m.ID, "jar": m.JarID, "title": m.Title, "story": m.Story, "date": core.DateOf(m.Date).String(), "emoji": m.Emoji,
			"latitude": m.Latitude, "longitude": m.Longitude, "place": m.Place, "author": m.AuthorID, "author_name": m.AuthorName,
			"created_at": c.Cfg.DateTime(m.CreatedAt), "photos": orEmpty(photosOf[m.ID]), "comment_count": counts[m.ID],
			"likes": likes[m.ID], "liked": liked[m.ID],
		}
		if !compact {
			item["comments"] = orEmpty(commentsOf[m.ID])
		}
		out = append(out, item)
	}
	return out, nil
}

func orEmpty(list []map[string]any) []map[string]any {
	if list == nil {
		return []map[string]any{}
	}
	return list
}

// comments reads comments (alias cm) as CommentSerializer, each with its "memory" (RecentCommentSerializer).
func comments(ctx context.Context, c *core.Ctx, where, order string, limit int, args ...any) ([]map[string]any, error) {
	sql := `SELECT cm.id, cm.memory_id, cm.text, cm.author_id, u.display_name, cm.created_at FROM memories_comment cm JOIN users_user u ON u.id = cm.author_id
		WHERE ` + where + ` ORDER BY ` + order
	if limit > 0 {
		sql += ` LIMIT ` + strconv.Itoa(limit)
	}
	rows, err := c.DB.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, memoryID, author int64
		var text, name string
		var created time.Time
		if err := rows.Scan(&id, &memoryID, &text, &author, &name, &created); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"id": id, "text": text, "author": author, "author_name": name, "created_at": c.Cfg.DateTime(created), "memory": memoryID})
	}
	return out, rows.Err()
}

// one is a memory of the user's couple as MemorySerializer (get_object: 404 when not theirs).
func one(c *core.Ctx, id int64) (map[string]any, error) {
	couple, err := c.CoupleFor()
	if err != nil {
		return nil, err
	}
	q := coupleQuery(couple.ID)
	q.add(`m.id = $?`, id)
	list, err := load(c.Context(), c, q, false)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, core.NoMatch("Memory")
	}
	return list[0], nil
}

// ---- list filters (filter_memories)

func pyInt(value, name string, low, high int64) (int64, error) {
	n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
	if err != nil {
		return 0, &core.APIError{Status: 400, Body: map[string]string{name: "Không hợp lệ."}}
	}
	if n < low || n > high {
		return 0, &core.APIError{Status: 400, Body: map[string]string{name: "Từ " + strconv.FormatInt(low, 10) + " đến " + strconv.FormatInt(high, 10) + "."}}
	}
	return n, nil
}

func pyDate(value, name string) (string, error) {
	d, ok := core.ParseDate(value)
	if !ok {
		return "", &core.APIError{Status: 400, Body: map[string]string{name: "Ngày không hợp lệ (YYYY-MM-DD)."}}
	}
	return d.String(), nil
}

func split(s string, max int) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if part != "" {
			out = append(out, part)
		}
	}
	if len(out) > max {
		out = out[:max]
	}
	return out
}

// filtered is the list's query: jar=<id> · from=/to=<date> · dates=<date,…> · ids=<id,…> · located=1 ·
// recent=<n> (latest added first) · otherwise newest date first. withLimit: limit=/recent= (the list view).
func filtered(c *core.Ctx, withLimit bool) (*query, error) {
	couple, err := c.CoupleFor()
	if err != nil {
		return nil, err
	}
	params := c.R.URL.Query()
	q := coupleQuery(couple.ID)
	const maxID = 1 << 31
	if v := params.Get("jar"); v != "" {
		n, err := pyInt(v, "jar", 1, maxID)
		if err != nil {
			return nil, err
		}
		q.add(`m.jar_id = $?`, n)
	}
	if v := params.Get("from"); v != "" {
		d, err := pyDate(v, "from")
		if err != nil {
			return nil, err
		}
		q.add(`m.date >= $?::date`, d)
	}
	if v := params.Get("to"); v != "" {
		d, err := pyDate(v, "to")
		if err != nil {
			return nil, err
		}
		q.add(`m.date <= $?::date`, d)
	}
	if v := params.Get("dates"); v != "" {
		var days []string
		for _, s := range split(v, 60) {
			d, err := pyDate(s, "dates")
			if err != nil {
				return nil, err
			}
			days = append(days, d)
		}
		q.add(`m.date = ANY($?::date[])`, days)
	}
	if v := params.Get("ids"); v != "" {
		var ids []int64
		for _, s := range split(v, 200) {
			n, err := pyInt(s, "ids", 1, maxID)
			if err != nil {
				return nil, err
			}
			ids = append(ids, n)
		}
		q.add(`m.id = ANY($?)`, ids)
	}
	if params.Get("located") == "1" { // has a place, or one of its photos has
		q.where = append(q.where, `(m.latitude IS NOT NULL OR EXISTS (SELECT 1 FROM photos_photo p WHERE p.memory_id = m.id AND p.latitude IS NOT NULL))`)
	}
	if params.Get("recent") != "" {
		q.order = "m.created_at DESC, m.id DESC"
	} else {
		q.order = "m.date DESC, m.id DESC"
	}
	if withLimit {
		limit := params.Get("limit")
		if limit == "" {
			limit = params.Get("recent")
		}
		if limit != "" {
			n, err := pyInt(limit, "limit", 1, 200)
			if err != nil {
				return nil, err
			}
			q.limit = int(n)
		}
	}
	return q, nil
}

// ListJSON is GET /api/memories/ without limit= (what bootstrap gives older apps as `memories`).
func ListJSON(c *core.Ctx) ([]map[string]any, error) {
	q, err := filtered(c, false)
	if err != nil {
		return nil, err
	}
	return load(c.Context(), c, q, c.Query("compact") == "1")
}

func list(c *core.Ctx) error {
	q, err := filtered(c, true)
	if err != nil {
		return err
	}
	out, err := load(c.Context(), c, q, c.Query("compact") == "1")
	if err != nil {
		return err
	}
	return c.JSON(200, out)
}

func retrieve(c *core.Ctx) error {
	id, err := c.PathInt("id")
	if err != nil {
		return err
	}
	m, err := one(c, id)
	if err != nil {
		return err
	}
	return c.JSON(200, m)
}

// ---- saving (MemorySerializer validation + save_memory)

type fields struct {
	set     map[string]any // column -> value, only what was sent (and defaults on create)
	jarID   *int64
	uploads []int64
}

// current is what an update starts from (nil on create).
type current struct {
	id        int64
	jarID     int64
	latitude  *float64
	longitude *float64
}

func validate(c *core.Ctx, data map[string]any, partial bool, cur *current) (*fields, error) {
	f := core.NewForm(couples.FormBlanks(c, data, []string{"latitude", "longitude"}, []string{"emoji"}), partial)
	out := &fields{set: map[string]any{}}
	if id, ok := f.Pk("jar", true); ok {
		var exists bool
		if err := c.DB.QueryRow(c.Context(), `SELECT EXISTS (SELECT 1 FROM jars_jar WHERE id = $1)`, *id).Scan(&exists); err != nil {
			return nil, err
		}
		if exists {
			out.jarID = id
			out.set["jar_id"] = *id
		} else {
			f.MissingPk("jar", *id)
		}
	}
	if v, ok := f.Str("title", true, false, 150); ok {
		out.set["title"] = v
	}
	if v, ok := f.Str("story", false, true, 5000); ok && f.Has("story") {
		out.set["story"] = v
	}
	if v, ok := f.Date("date", true, false); ok {
		out.set["date"] = core.DateOf(*v).String()
	}
	if v, ok := f.Str("emoji", false, false, 16); ok && f.Has("emoji") {
		out.set["emoji"] = v
	}
	lat, latOK := f.Float("latitude", false, true, core.Float64p(-90), core.Float64p(90))
	if latOK && f.Has("latitude") {
		out.set["latitude"] = lat
	}
	lon, lonOK := f.Float("longitude", false, true, core.Float64p(-180), core.Float64p(180))
	if lonOK && f.Has("longitude") {
		out.set["longitude"] = lon
	}
	if v, ok := f.Str("place", false, true, 120); ok && f.Has("place") {
		out.set["place"] = v
	}
	var uploadErrs map[string][]string // ListField child errors, by index
	if items, ok := f.List("uploads", false, 30); ok {
		for i, item := range items {
			child := core.NewForm(map[string]any{"v": item}, false)
			if n, ok := child.Int("v", true, core.Int64p(1), nil); ok {
				out.uploads = append(out.uploads, *n)
			} else {
				if uploadErrs == nil {
					uploadErrs = map[string][]string{}
				}
				uploadErrs[strconv.Itoa(i)] = child.Errs["v"]
			}
		}
	}
	if len(f.Errs) > 0 || uploadErrs != nil {
		body := map[string]any{}
		for k, v := range f.Errs {
			body[k] = v
		}
		if uploadErrs != nil {
			body["uploads"] = uploadErrs
		}
		return nil, &core.APIError{Status: 400, Body: body}
	}
	// validate(): a location is a latitude/longitude pair; clearing it also clears the place name
	coords := [2]*float64{}
	if cur != nil {
		coords = [2]*float64{cur.latitude, cur.longitude}
	}
	if f.Has("latitude") {
		coords[0] = lat
	}
	if f.Has("longitude") {
		coords[1] = lon
	}
	if (coords[0] == nil) != (coords[1] == nil) {
		return nil, core.NonField("Vị trí cần cả vĩ độ và kinh độ.")
	}
	if coords[0] == nil && (f.Has("latitude") || f.Has("longitude")) {
		out.set["place"] = ""
	}
	return out, nil
}

// checkJar is save_scoped: the memory's jar must be in the user's couple.
func checkJar(c *core.Ctx, jarID int64) (int64, error) {
	couple, err := c.CoupleFor()
	if err != nil {
		return 0, err
	}
	var owner int64
	if err := c.DB.QueryRow(c.Context(), `SELECT cb.couple_id FROM jars_jar j JOIN cabinets_cabinet cb ON cb.id = j.cabinet_id WHERE j.id = $1`, jarID).Scan(&owner); err != nil {
		return 0, err
	}
	if owner != couple.ID {
		return 0, core.Invalid("Không có quyền truy cập.")
	}
	return couple.ID, nil
}

var order = []string{"jar_id", "title", "story", "date", "emoji", "latitude", "longitude", "place"}

func create(c *core.Ctx) error {
	data, err := c.Data()
	if err != nil {
		return err
	}
	in, err := validate(c, data, false, nil)
	if err != nil {
		return err
	}
	coupleID, err := checkJar(c, *in.jarID)
	if err != nil {
		return err
	}
	defaults := map[string]any{"story": "", "emoji": "❤️", "latitude": nil, "longitude": nil, "place": ""}
	for k, v := range defaults {
		if _, ok := in.set[k]; !ok {
			in.set[k] = v
		}
	}
	var id int64
	err = core.InTx(c.Context(), c.DB, func(tx pgx.Tx) error { // the memory only exists if all its photos attach
		args := []any{time.Now(), c.User.ID}
		cols := []string{"created_at", "author_id"}
		marks := []string{"$1", "$2"}
		for _, col := range order {
			args = append(args, in.set[col])
			cols = append(cols, col)
			marks = append(marks, "$"+strconv.Itoa(len(args))+cast(col))
		}
		if err := tx.QueryRow(c.Context(), `INSERT INTO memories_memory (`+strings.Join(cols, ", ")+`, points_awarded) VALUES (`+strings.Join(marks, ", ")+`, 0) RETURNING id`, args...).Scan(&id); err != nil {
			return err
		}
		points, err := core.Award(c.Context(), tx, c.Cfg, coupleID, core.MemoryPoints) // post_save: memory_saved
		if err != nil {
			return err
		}
		if points != 0 {
			if _, err := tx.Exec(c.Context(), `UPDATE memories_memory SET points_awarded = $2 WHERE id = $1`, id, points); err != nil {
				return err
			}
		}
		return photos.AttachUploads(c.Context(), tx, coupleID, id, in.uploads)
	})
	if err != nil {
		return err
	}
	m, err := one(c, id)
	if err != nil {
		return err
	}
	return c.JSON(201, m)
}

func cast(col string) string {
	if col == "date" {
		return "::date"
	}
	return ""
}

func update(c *core.Ctx, partial bool) error {
	id, err := c.PathInt("id")
	if err != nil {
		return err
	}
	couple, err := c.CoupleFor()
	if err != nil {
		return err
	}
	cur := &current{}
	err = c.DB.QueryRow(c.Context(), `SELECT m.id, m.jar_id, m.latitude, m.longitude FROM memories_memory m WHERE m.id = $2 AND `+inCouple, couple.ID, id).
		Scan(&cur.id, &cur.jarID, &cur.latitude, &cur.longitude)
	if core.NoRows(err) {
		return core.NoMatch("Memory")
	}
	if err != nil {
		return err
	}
	data, err := c.Data()
	if err != nil {
		return err
	}
	in, err := validate(c, data, partial, cur)
	if err != nil {
		return err
	}
	jarID := cur.jarID
	if in.jarID != nil {
		jarID = *in.jarID
	}
	coupleID, err := checkJar(c, jarID)
	if err != nil {
		return err
	}
	err = core.InTx(c.Context(), c.DB, func(tx pgx.Tx) error {
		args := []any{id}
		var sets []string
		for _, col := range order {
			if v, ok := in.set[col]; ok {
				args = append(args, v)
				sets = append(sets, col+" = $"+strconv.Itoa(len(args))+cast(col))
			}
		}
		if len(sets) > 0 {
			if _, err := tx.Exec(c.Context(), `UPDATE memories_memory SET `+strings.Join(sets, ", ")+` WHERE id = $1`, args...); err != nil {
				return err
			}
		}
		return photos.AttachUploads(c.Context(), tx, coupleID, id, in.uploads)
	})
	if err != nil {
		return err
	}
	if jarID != cur.jarID {
		if err := relocate(c, coupleID, jarID, id); err != nil {
			return err
		}
	}
	m, err := one(c, id)
	if err != nil {
		return err
	}
	return c.JSON(200, m)
}

// relocate is photos.services.relocate_photos after a memory moves to another jar: keys from the older
// per-memory layout move under media/c<couple>/<jar>/<memory>/ (direct uploads, media/c<couple>/p/…, stay).
func relocate(c *core.Ctx, coupleID, jarID, memoryID int64) error {
	prefix := "media/c" + strconv.FormatInt(coupleID, 10) + "/" + strconv.FormatInt(jarID, 10) + "/" + strconv.FormatInt(memoryID, 10) + "/"
	list, err := media.Load(c.Context(), c.DB, `p.memory_id = $1`, memoryID)
	if err != nil {
		return err
	}
	for _, p := range list {
		parts := strings.Split(p.ObjectKey, "/")
		if strings.HasPrefix(p.ObjectKey, prefix) || (len(parts) == 4 && parts[0] == "media" && parts[2] == "p") {
			continue
		}
		oldKeys := media.ObjectKeys(p)
		moved := *p
		moved.ObjectKey = prefix + parts[len(parts)-1]
		for i, key := range media.ObjectKeys(&moved) {
			if err := c.S3.Copy(c.Context(), oldKeys[i], key); err != nil {
				return err
			}
		}
		if _, err := c.DB.Exec(c.Context(), `UPDATE photos_photo SET object_key = $2 WHERE id = $1`, p.ID, moved.ObjectKey); err != nil {
			return err
		}
		for _, key := range oldKeys {
			if err := c.S3.Delete(c.Context(), key); err != nil {
				return err
			}
		}
	}
	return nil
}

func scoped(c *core.Ctx) (int64, error) {
	id, err := c.PathInt("id")
	if err != nil {
		return 0, err
	}
	couple, err := c.CoupleFor()
	if err != nil {
		return 0, err
	}
	var found int64
	err = c.DB.QueryRow(c.Context(), `SELECT m.id FROM memories_memory m WHERE m.id = $2 AND `+inCouple, couple.ID, id).Scan(&found)
	if core.NoRows(err) {
		return 0, core.NoMatch("Memory")
	}
	return found, err
}

func destroy(c *core.Ctx) error {
	id, err := scoped(c)
	if err != nil {
		return err
	}
	if err := media.DeleteTree(c.Context(), c.App, media.Memory, id); err != nil {
		return err
	}
	return c.NoContent()
}

func comment(c *core.Ctx) error {
	id, err := scoped(c)
	if err != nil {
		return err
	}
	data, err := c.Data()
	if err != nil {
		return err
	}
	f := core.NewForm(data, false)
	text, _ := f.Str("text", true, false, 1000)
	if err := f.Err(); err != nil {
		return err
	}
	var commentID int64
	var created time.Time
	if err := c.DB.QueryRow(c.Context(), `INSERT INTO memories_comment (created_at, memory_id, author_id, text) VALUES ($1, $2, $3, $4) RETURNING id, created_at`,
		time.Now(), id, c.User.ID, text).Scan(&commentID, &created); err != nil {
		return err
	}
	return c.JSON(201, map[string]any{"id": commentID, "text": text, "author": c.User.ID, "author_name": c.User.DisplayName, "created_at": c.Cfg.DateTime(created)})
}

// react likes the memory, or unlikes it when already liked.
func react(c *core.Ctx) error {
	id, err := scoped(c)
	if err != nil {
		return err
	}
	tag, err := c.DB.Exec(c.Context(), `DELETE FROM memories_reaction WHERE memory_id = $1 AND author_id = $2`, id, c.User.ID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() > 0 {
		return c.JSON(200, map[string]bool{"liked": false})
	}
	if _, err := c.DB.Exec(c.Context(), `INSERT INTO memories_reaction (created_at, memory_id, author_id) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, time.Now(), id, c.User.ID); err != nil {
		return err
	}
	return c.JSON(200, map[string]bool{"liked": true})
}
