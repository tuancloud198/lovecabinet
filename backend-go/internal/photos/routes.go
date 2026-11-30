// Package photos ports backend/photos: direct uploads to S3 (uploads.go), the media Lambda's webhook,
// photo content and video streaming when the CDN is off, deleting a photo and the CDN cookies.
package photos

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"lovecabinet/api/internal/core"
	"lovecabinet/api/internal/media"
)

var errNotNumber = errors.New("not a number")

func Register(app *core.App, mux *http.ServeMux) {
	app.Route(mux, "/api/uploads/", core.Authenticated, map[string]core.Handler{"POST": startOne})
	app.Route(mux, "/api/uploads/batch/", core.Authenticated, map[string]core.Handler{"POST": startBatch})
	app.Route(mux, "/api/uploads/complete/", core.Authenticated, map[string]core.Handler{"POST": completeMany})
	app.Route(mux, "/api/uploads/{id}/", core.Authenticated, map[string]core.Handler{"DELETE": discard})
	app.Route(mux, "/api/uploads/{id}/parts/", core.Authenticated, map[string]core.Handler{"POST": freshParts})
	app.Route(mux, "/api/uploads/{id}/complete/", core.Authenticated, map[string]core.Handler{"POST": completeOne})
	app.Route(mux, "/api/photos/access/", core.Authenticated, map[string]core.Handler{"POST": access})
	app.Route(mux, "/api/photos/{id}/", core.Authenticated, map[string]core.Handler{"DELETE": destroy})
	app.Route(mux, "/api/photos/{id}/content/", core.Authenticated, map[string]core.Handler{"GET": content})
	mux.HandleFunc("/api/photos/{id}/stream/{$}", func(w http.ResponseWriter, r *http.Request) { stream(app, w, r) })
	mux.HandleFunc("/api/internal/media-processed/{$}", func(w http.ResponseWriter, r *http.Request) { processed(app, w, r) })
}

// ---- uploads: request parsing (UploadStartSerializer & co.)

// startForm validates one file of an upload start; errors go to errs (DRF serializer errors of that item).
func startForm(data map[string]any) (File, core.Errors) {
	f := core.NewForm(data, false)
	ctype, _ := f.Str("content_type", true, false, 100)
	size, _ := f.Int("size", true, core.Int64p(1), nil)
	memory, _ := f.Int("memory", false, core.Int64p(1), nil)
	lat, _ := f.Float("latitude", false, true, core.Float64p(-90), core.Float64p(90))
	lon, _ := f.Float("longitude", false, true, core.Float64p(-180), core.Float64p(180))
	place, _ := f.Str("place", false, true, 120)
	out := File{ContentType: ctype, MemoryID: memory}
	if size != nil {
		out.Size = *size
	}
	if len(f.Errs) == 0 {
		if (lat == nil) != (lon == nil) {
			f.Errs.Add("non_field_errors", "Vị trí cần cả vĩ độ và kinh độ.")
		} else if lat != nil { // location(): none unless both are given
			out.Lat, out.Lon, out.Place = lat, lon, place
		}
	}
	return out, f.Errs
}

func uploadJSON(p *media.Photo, parts []PartURL) map[string]any {
	return map[string]any{"id": p.ID, "part_size": PartSize, "parts": parts, "headers": PutHeaders(p)}
}

// memoriesOf checks that the memories exist in the user's couple.
func memoriesOf(c *core.Ctx, ids map[int64]bool) (map[int64]bool, error) {
	couple, err := c.CoupleFor()
	if err != nil {
		return nil, err
	}
	list := make([]int64, 0, len(ids))
	for id := range ids {
		list = append(list, id)
	}
	found := map[int64]bool{}
	rows, err := c.DB.Query(c.Context(), `SELECT m.id FROM memories_memory m JOIN jars_jar j ON j.id = m.jar_id JOIN cabinets_cabinet cb ON cb.id = j.cabinet_id
		WHERE m.id = ANY($1) AND cb.couple_id = $2`, list, couple.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		found[id] = true
	}
	return found, rows.Err()
}

func startOne(c *core.Ctx) error {
	data, err := c.Data()
	if err != nil {
		return err
	}
	file, errs := startForm(data)
	if err := errs.Err(); err != nil {
		return err
	}
	if file.MemoryID != nil {
		found, err := memoriesOf(c, map[int64]bool{*file.MemoryID: true})
		if err != nil {
			return err
		}
		if !found[*file.MemoryID] {
			return core.NoMatch("Memory")
		}
	}
	photos, urls, err := StartUploads(c, []File{file})
	if err != nil {
		return err
	}
	return c.JSON(201, uploadJSON(photos[0], urls[0]))
}

func startBatch(c *core.Ctx) error {
	data, err := c.Data()
	if err != nil {
		return err
	}
	raw, present := data["files"]
	if !present {
		return core.FieldError("files", "This field is required.")
	}
	items, isList := raw.([]any)
	switch {
	case !isList:
		return nestedNonField("files", "Expected a list of items but got type \""+typeName(raw)+"\".")
	case len(items) == 0:
		return nestedNonField("files", "This list may not be empty.")
	case len(items) > MaxBatch:
		return nestedNonField("files", "Ensure this field has no more than 30 elements.")
	}
	files := make([]File, len(items))
	perItem := make([]map[string][]string, len(items))
	bad := false
	for i, item := range items {
		obj, ok := item.(map[string]any)
		if !ok {
			perItem[i] = map[string][]string{"non_field_errors": {"Invalid data. Expected a dictionary, but got " + typeName(item) + "."}}
			bad = true
			continue
		}
		file, errs := startForm(obj)
		files[i] = file
		perItem[i] = map[string][]string(errs)
		if len(errs) > 0 {
			bad = true
		}
	}
	if bad {
		for i := range perItem {
			if perItem[i] == nil {
				perItem[i] = map[string][]string{}
			}
		}
		return &core.APIError{Status: 400, Body: map[string]any{"files": perItem}}
	}
	wanted := map[int64]bool{}
	for _, f := range files {
		if f.MemoryID != nil {
			wanted[*f.MemoryID] = true
		}
	}
	if len(wanted) > 0 {
		found, err := memoriesOf(c, wanted)
		if err != nil {
			return err
		}
		if len(found) != len(wanted) {
			return core.Invalid("Không tìm thấy kỷ niệm.")
		}
	}
	photos, urls, err := StartUploads(c, files)
	if err != nil {
		return err
	}
	out := make([]map[string]any, len(photos))
	for i, p := range photos {
		out[i] = uploadJSON(p, urls[i])
	}
	return c.JSON(201, map[string]any{"uploads": out})
}

func nestedNonField(field, msg string) *core.APIError {
	return &core.APIError{Status: 400, Body: map[string]any{field: map[string][]string{"non_field_errors": {msg}}}}
}

func typeName(v any) string {
	switch v.(type) {
	case []any:
		return "list"
	case string:
		return "str"
	case json.Number:
		return "int"
	case bool:
		return "bool"
	case nil:
		return "NoneType"
	}
	return "dict"
}

// parts parses UploadCompleteSerializer's `parts`; on error returns the field's error value.
func parseParts(raw any, present bool) ([]core.Part, any) {
	if !present {
		return nil, []string{"This field is required."}
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, map[string][]string{"non_field_errors": {"Expected a list of items but got type \"" + typeName(raw) + "\"."}}
	}
	if len(items) == 0 {
		return nil, map[string][]string{"non_field_errors": {"This list may not be empty."}}
	}
	if len(items) > 10000 {
		return nil, map[string][]string{"non_field_errors": {"Ensure this field has no more than 10000 elements."}}
	}
	parts := make([]core.Part, len(items))
	perItem := make([]map[string][]string, len(items))
	bad := false
	for i, item := range items {
		obj, ok := item.(map[string]any)
		if !ok {
			perItem[i] = map[string][]string{"non_field_errors": {"Invalid data. Expected a dictionary, but got " + typeName(item) + "."}}
			bad = true
			continue
		}
		f := core.NewForm(obj, false)
		n, _ := f.Int("number", true, core.Int64p(1), core.Int64p(10000))
		etag, _ := f.Str("etag", true, false, 200)
		perItem[i] = map[string][]string(f.Errs)
		if len(f.Errs) > 0 {
			bad = true
			continue
		}
		parts[i] = core.Part{Number: int32(*n), ETag: etag}
	}
	if bad {
		for i := range perItem {
			if perItem[i] == nil {
				perItem[i] = map[string][]string{}
			}
		}
		return nil, perItem
	}
	return parts, nil
}

// uploadsQuery: uploads by the requester's couple (UploadViewSet queryset; unpaired -> 400).
func uploadByID(c *core.Ctx, id int64) (*media.Photo, error) {
	couple, err := c.CoupleFor()
	if err != nil {
		return nil, err
	}
	list, err := media.Load(c.Context(), c.DB, `p.id = $1 AND p.uploaded_by_id IN (SELECT user_id FROM couples_membership WHERE couple_id = $2)`, id, couple.ID)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, core.NoMatch("Photo")
	}
	return list[0], nil
}

func completeOne(c *core.Ctx) error {
	id, err := c.PathInt("id")
	if err != nil {
		return err
	}
	data, err := c.Data()
	if err != nil {
		return err
	}
	raw, present := data["parts"]
	parts, perr := parseParts(raw, present)
	if perr != nil {
		return &core.APIError{Status: 400, Body: map[string]any{"parts": perr}}
	}
	p, err := uploadByID(c, id)
	if err != nil {
		return err
	}
	done, errs, err := CompleteUploads(c.Context(), c.App, []Completion{{Photo: p, Parts: parts}})
	if err != nil {
		return err
	}
	if errs[0] != "" {
		return core.Invalid(errs[0])
	}
	return c.JSON(200, media.JSON(c.Cfg, done[0], false))
}

func completeMany(c *core.Ctx) error {
	data, err := c.Data()
	if err != nil {
		return err
	}
	raw, present := data["uploads"]
	if !present {
		return core.FieldError("uploads", "This field is required.")
	}
	items, isList := raw.([]any)
	switch {
	case !isList:
		return nestedNonField("uploads", "Expected a list of items but got type \""+typeName(raw)+"\".")
	case len(items) == 0:
		return nestedNonField("uploads", "This list may not be empty.")
	case len(items) > MaxBatch:
		return nestedNonField("uploads", "Ensure this field has no more than 30 elements.")
	}
	type wanted struct {
		id    int64
		parts []core.Part
	}
	list := make([]wanted, len(items))
	perItem := make([]map[string]any, len(items))
	bad := false
	for i, item := range items {
		obj, ok := item.(map[string]any)
		if !ok {
			perItem[i] = map[string]any{"non_field_errors": []string{"Invalid data. Expected a dictionary, but got " + typeName(item) + "."}}
			bad = true
			continue
		}
		f := core.NewForm(obj, false)
		n, _ := f.Int("id", true, core.Int64p(1), nil)
		errsOut := map[string]any{}
		for k, v := range f.Errs {
			errsOut[k] = v
		}
		praw, ppresent := obj["parts"]
		parts, perr := parseParts(praw, ppresent)
		if perr != nil {
			errsOut["parts"] = perr
		}
		perItem[i] = errsOut
		if len(errsOut) > 0 {
			bad = true
			continue
		}
		list[i] = wanted{id: *n, parts: parts}
	}
	if bad {
		for i := range perItem {
			if perItem[i] == nil {
				perItem[i] = map[string]any{}
			}
		}
		return &core.APIError{Status: 400, Body: map[string]any{"uploads": perItem}}
	}
	couple, err := c.CoupleFor()
	if err != nil {
		return err
	}
	ids := make([]int64, len(list))
	for i, w := range list {
		ids[i] = w.id
	}
	photos, err := media.Load(c.Context(), c.DB, `p.id = ANY($1) AND p.uploaded_by_id IN (SELECT user_id FROM couples_membership WHERE couple_id = $2)`, ids, couple.ID)
	if err != nil {
		return err
	}
	byID := map[int64]*media.Photo{}
	for _, p := range photos {
		byID[p.ID] = p
	}
	var known []Completion
	for _, w := range list {
		if p, ok := byID[w.id]; ok {
			known = append(known, Completion{Photo: p, Parts: w.parts})
		}
	}
	done, errs, err := CompleteUploads(c.Context(), c.App, known)
	if err != nil {
		return err
	}
	results := make([]map[string]any, 0, len(list))
	k := 0
	for _, w := range list {
		if _, ok := byID[w.id]; !ok {
			results = append(results, map[string]any{"id": w.id, "error": "Không tìm thấy tệp tải lên."})
			continue
		}
		if errs[k] != "" {
			results = append(results, map[string]any{"id": w.id, "error": errs[k]})
		} else {
			results = append(results, map[string]any{"id": w.id, "photo": media.JSON(c.Cfg, done[k], false)})
		}
		k++
	}
	return c.JSON(200, map[string]any{"results": results})
}

func freshParts(c *core.Ctx) error {
	id, err := c.PathInt("id")
	if err != nil {
		return err
	}
	p, err := uploadByID(c, id)
	if err != nil {
		return err
	}
	data, err := c.Data()
	if err != nil {
		return err
	}
	raw, _ := data["numbers"].([]any)
	invalid := p.Status != "uploading" || len(raw) == 0 || len(raw) > 10000
	numbers := make([]int32, 0, len(raw))
	for _, v := range raw {
		num, ok := v.(json.Number)
		n, err := strconv.ParseInt(string(num), 10, 64)
		if !ok || err != nil || n < 1 || n > 10000 {
			invalid = true
			break
		}
		numbers = append(numbers, int32(n))
	}
	if invalid {
		return core.Invalid("Yêu cầu không hợp lệ.")
	}
	urls, err := PartURLs(c.Context(), c.App, p, numbers)
	if err != nil {
		return err
	}
	return c.JSON(200, map[string]any{"parts": urls}) // a single PUT: its one URL, re-signed
}

func discard(c *core.Ctx) error {
	id, err := c.PathInt("id")
	if err != nil {
		return err
	}
	p, err := uploadByID(c, id)
	if err != nil {
		return err
	}
	if p.MemoryID != nil {
		return core.Invalid("Ảnh này đã thuộc một kỷ niệm, xóa trong kỷ niệm nhé.")
	}
	if err := AbortUpload(c.Context(), c.App, p); err != nil {
		return err
	}
	return c.NoContent()
}

// ---- photos

// access (re)sets the CDN cookies that let this browser load its couple's photos/videos.
func access(c *core.Ctx) error {
	var coupleID int64
	err := c.DB.QueryRow(c.Context(), `SELECT couple_id FROM couples_membership WHERE user_id = $1 LIMIT 1`, c.User.ID).Scan(&coupleID)
	member := err == nil
	if err != nil && !core.NoRows(err) {
		return err
	}
	cdn := media.CDNEnabled(c.Cfg) && member
	if cdn {
		if err := media.SetCookies(c.W, c.Cfg, coupleID); err != nil {
			return err
		}
	} else {
		media.ClearCookies(c.W)
	}
	return c.JSON(200, map[string]any{"cdn": cdn})
}

// photoInCouple is PhotoViewSet's queryset: photos of the couple's memories.
func photoInCouple(c *core.Ctx, id int64) (*media.Photo, error) {
	couple, err := c.CoupleFor()
	if err != nil {
		return nil, err
	}
	list, err := media.Load(c.Context(), c.DB, `p.id = $1 AND p.memory_id IN (SELECT m.id FROM memories_memory m JOIN jars_jar j ON j.id = m.jar_id
		JOIN cabinets_cabinet cb ON cb.id = j.cabinet_id WHERE cb.couple_id = $2)`, id, couple.ID)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, core.NoMatch("Photo")
	}
	return list[0], nil
}

func destroy(c *core.Ctx) error {
	id, err := c.PathInt("id")
	if err != nil {
		return err
	}
	p, err := photoInCouple(c, id)
	if err != nil {
		return err
	}
	if err := media.DeleteObjects(c.Context(), c.App, p); err != nil {
		return err
	}
	if _, err := c.DB.Exec(c.Context(), `DELETE FROM photos_photo WHERE id = $1`, p.ID); err != nil {
		return err
	}
	return c.NoContent()
}

// content serves a photo (or a smaller copy) through the API when the CDN is off.
func content(c *core.Ctx) error {
	id, err := c.PathInt("id")
	if err != nil {
		return err
	}
	p, err := photoInCouple(c, id)
	if err != nil {
		return err
	}
	key, ctype := p.ObjectKey, p.ContentType
	if size := c.Query("size"); p.Variants && p.HasVariant(size) {
		key = media.VariantKey(p.ObjectKey, size, p.VariantExt)
		ctype = "image/jpeg"
		if p.VariantExt == "webp" {
			ctype = "image/webp"
		}
	}
	obj, err := c.S3.Get(c.Context(), key, "")
	if err != nil {
		return err
	}
	defer obj.Body.Close()
	h := c.W.Header()
	h.Set("Content-Type", ctype)
	h.Set("Cache-Control", "private, max-age=31536000, immutable") // a photo's bytes never change
	h.Set("X-Content-Type-Options", "nosniff")
	if obj.ContentLength != nil {
		h.Set("Content-Length", strconv.FormatInt(*obj.ContentLength, 10))
	}
	c.W.WriteHeader(200)
	_, _ = io.Copy(c.W, obj.Body)
	return nil
}

var rangeRe = regexp.MustCompile(`^bytes=(\d+-\d*|-\d+)$`)

// stream plays a video from a signed link (a <video> can't send the API token), with Range support.
func stream(app *core.App, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET")
		w.WriteHeader(405)
		return
	}
	pk, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || !media.ValidStreamSignature(app.Cfg, pk, r.URL.Query().Get("sig")) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(403)
		return
	}
	list, err := media.Load(r.Context(), app.DB, `p.id = $1 AND p.content_type LIKE 'video/%'`, pk)
	if err != nil || len(list) == 0 {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(404)
		_, _ = w.Write([]byte("<h1>Not Found</h1><p>The requested resource was not found on this server.</p>"))
		return
	}
	p := list[0]
	byteRange := r.Header.Get("Range")
	if !rangeRe.MatchString(byteRange) {
		byteRange = ""
	}
	obj, err := app.S3.Get(r.Context(), p.ObjectKey, byteRange)
	if err != nil {
		if core.ErrorCode(err) == "InvalidRange" {
			w.WriteHeader(416)
			return
		}
		w.WriteHeader(500)
		return
	}
	defer obj.Body.Close()
	h := w.Header()
	h.Set("Content-Type", p.ContentType)
	if obj.ContentLength != nil {
		h.Set("Content-Length", strconv.FormatInt(*obj.ContentLength, 10))
	}
	status := 200
	if obj.ContentRange != nil && *obj.ContentRange != "" {
		h.Set("Content-Range", *obj.ContentRange)
		status = 206
	}
	h.Set("Accept-Ranges", "bytes")
	h.Set("Cache-Control", "private, max-age=3600")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = io.Copy(w, obj.Body)
	}
}

// processed: the media Lambda reports a photo's WebP copies (signed with MEDIA_WEBHOOK_SECRET).
func processed(app *core.App, w http.ResponseWriter, r *http.Request) {
	reply := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(405)
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if !VerifyWebhook(app.Cfg.MediaWebhookSecret, body, strings.TrimSpace(r.Header.Get("X-Media-Timestamp")), r.Header.Get("X-Media-Signature")) {
		reply(403, map[string]string{"detail": "invalid signature"})
		return
	}
	var data map[string]any
	if err := json.Unmarshal(body, &data); err != nil || data == nil {
		reply(400, map[string]string{"detail": "invalid body"})
		return
	}
	key, _ := data["key"].(string)
	list, err := media.Load(r.Context(), app.DB, `p.object_key = $1`, key)
	if err != nil {
		w.WriteHeader(500)
		return
	}
	if len(list) == 0 {
		reply(200, map[string]bool{"ok": false})
		return
	}
	p := list[0]
	toInt := func(v any) *int64 {
		if f, ok := v.(float64); ok {
			n := int64(f)
			return &n
		}
		return nil
	}
	if data["status"] == "ready" {
		_, err = app.DB.Exec(r.Context(), `UPDATE photos_photo SET variants = true, variant_ext = 'webp', status = 'ready', width = $2, height = $3 WHERE id = $1`,
			p.ID, toInt(data["width"]), toInt(data["height"]))
	} else {
		_, err = app.DB.Exec(r.Context(), `UPDATE photos_photo SET status = 'failed' WHERE id = $1`, p.ID)
	}
	if err != nil {
		w.WriteHeader(500)
		return
	}
	reply(200, map[string]bool{"ok": true})
}
