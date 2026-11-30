package photos

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"lovecabinet/api/internal/core"
	"lovecabinet/api/internal/media"
)

// Uploads go from the browser straight to the bucket; the backend never handles the bytes
// (backend/photos/uploads.py):
//  1. start: check type and size, pick the key, return presigned URL(s). A file of at most PartSize gets one
//     presigned PUT signed for its exact size and type (S3 refuses anything else); a bigger one starts an S3
//     multipart upload with a URL per part.
//  2. the browser PUTs to S3 and keeps the ETags.
//  3. complete: finish the multipart upload (if any) and read the first 32 bytes: the file is there, its real
//     size and what it starts like. Images then get WebP copies from the Lambda (media_processed webhook).
//
// Keys: media/c<couple>/p/<random>.<ext>: inside the couple's CDN cookie folder, never moved.
const (
	PartSize   = 8 * 1024 * 1024
	URLExpiry  = time.Hour
	MaxBatch   = 30
	s3Threads  = 8
	badFile    = "Tệp không đúng định dạng hoặc quá lớn."
	notDoneYet = "Tải lên chưa xong, thử lại nhé."
)

var Types = map[string]string{"image/jpeg": "jpg", "image/png": "png", "image/webp": "webp", "image/heic": "heic", "image/heif": "heif",
	"video/mp4": "mp4", "video/quicktime": "mov", "video/webm": "webm"}

var maxMB = map[string]int64{"image": 80, "video": 200}

func kindOf(contentType string) string { return strings.SplitN(contentType, "/", 2)[0] }

func check(contentType string, size int64) error {
	if _, ok := Types[contentType]; !ok {
		return core.Invalid("Chỉ hỗ trợ ảnh JPEG, PNG, WebP, HEIC/HEIF và video MP4, MOV, WebM.")
	}
	kind := kindOf(contentType)
	if size <= 0 || size > maxMB[kind]*1024*1024 {
		noun := "ảnh"
		if kind == "video" {
			noun = "video"
		}
		return core.Invalid("Chọn " + noun + " tối đa " + core.Itoa(maxMB[kind]) + " MB.")
	}
	return nil
}

func randomHex() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// parallel runs fn over n items, s3Threads at a time (S3 calls only).
func parallel(n int, fn func(i int)) {
	sem := make(chan struct{}, s3Threads)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer func() { <-sem; wg.Done() }()
			fn(i)
		}(i)
	}
	wg.Wait()
}

// File is one upload to start.
type File struct {
	ContentType string
	Size        int64
	MemoryID    *int64
	Lat, Lon    *float64
	Place       string
}

type PartURL struct {
	Number int32  `json:"number"`
	URL    string `json:"url"`
}

// PartURLs are the presigned URL(s) of an upload: its single PUT, or the given multipart parts.
func PartURLs(ctx context.Context, app *core.App, p *media.Photo, numbers []int32) ([]PartURL, error) {
	if p.UploadID == "" {
		size := int64(0)
		if p.Size != nil {
			size = *p.Size
		}
		u, err := app.S3.PresignPut(ctx, p.ObjectKey, p.ContentType, size, URLExpiry)
		if err != nil {
			return nil, err
		}
		return []PartURL{{Number: 1, URL: u}}, nil
	}
	out := make([]PartURL, len(numbers))
	for i, n := range numbers {
		u, err := app.S3.PresignPart(ctx, p.ObjectKey, p.UploadID, n, URLExpiry)
		if err != nil {
			return nil, err
		}
		out[i] = PartURL{Number: n, URL: u}
	}
	return out, nil
}

// PutHeaders are what the browser must send with its PUT(s): the signed type for a single PUT.
func PutHeaders(p *media.Photo) map[string]string {
	if p.UploadID != "" {
		return map[string]string{}
	}
	return map[string]string{"Content-Type": p.ContentType}
}

// StartUploads starts several uploads (all checked first): photos in "uploading" with their URLs.
func StartUploads(c *core.Ctx, files []File) ([]*media.Photo, [][]PartURL, error) {
	couple, err := c.CoupleFor()
	if err != nil {
		return nil, nil, err
	}
	if len(files) == 0 || len(files) > MaxBatch {
		return nil, nil, core.Invalid("Tải lên tối đa " + core.Itoa(MaxBatch) + " tệp một lần.")
	}
	for _, f := range files {
		if err := check(f.ContentType, f.Size); err != nil {
			return nil, nil, err
		}
	}
	ctx := c.Context()
	if err := CleanupAbandoned(ctx, c.App, couple.ID); err != nil {
		return nil, nil, err
	}
	keys := make([]string, len(files))
	uploadIDs := make([]string, len(files))
	for i, f := range files {
		keys[i] = "media/c" + core.Itoa(couple.ID) + "/p/" + randomHex() + "." + Types[f.ContentType]
	}
	// Only files bigger than one part need an S3 multipart upload (an S3 call each); small ones are one signed PUT.
	var mu sync.Mutex
	var firstErr error
	parallel(len(files), func(i int) {
		if files[i].Size <= PartSize {
			return
		}
		id, err := c.S3.CreateMultipart(ctx, keys[i], files[i].ContentType)
		mu.Lock()
		defer mu.Unlock()
		if err != nil && firstErr == nil {
			firstErr = err
		}
		uploadIDs[i] = id
	})
	if firstErr != nil {
		return nil, nil, firstErr
	}
	photos := make([]*media.Photo, len(files))
	err = core.InTx(ctx, c.DB, func(tx pgx.Tx) error {
		for i, f := range files {
			p := &media.Photo{MemoryID: f.MemoryID, UploadedBy: &c.User.ID, Status: "uploading", UploadID: uploadIDs[i], Size: core.Ptr(f.Size),
				ObjectKey: keys[i], ContentType: f.ContentType, Latitude: f.Lat, Longitude: f.Lon, Place: f.Place, VariantExt: "webp"}
			err := tx.QueryRow(ctx, `INSERT INTO photos_photo (created_at, memory_id, uploaded_by_id, status, upload_id, size, object_key, content_type,
				latitude, longitude, place, variants, variant_ext) VALUES (now(), $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, false, 'webp') RETURNING id, created_at`,
				p.MemoryID, p.UploadedBy, p.Status, p.UploadID, p.Size, p.ObjectKey, p.ContentType, p.Latitude, p.Longitude, p.Place).Scan(&p.ID, &p.CreatedAt)
			if err != nil {
				return err
			}
			photos[i] = p
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	urls := make([][]PartURL, len(files))
	for i, p := range photos {
		parts := int32(math.Ceil(float64(files[i].Size) / float64(PartSize)))
		numbers := make([]int32, parts)
		for n := range numbers {
			numbers[n] = int32(n + 1)
		}
		if urls[i], err = PartURLs(ctx, c.App, p, numbers); err != nil {
			return nil, nil, err
		}
	}
	return photos, urls, nil
}

// looksLike: does the file start like its type? (the browser's word for it isn't trusted)
func looksLike(contentType string, head []byte) bool {
	at := func(from, to int) []byte {
		if len(head) < to {
			return nil
		}
		return head[from:to]
	}
	if strings.HasPrefix(contentType, "video/") {
		return VideoType(head) != ""
	}
	switch contentType {
	case "image/jpeg":
		return string(at(0, 3)) == "\xff\xd8\xff"
	case "image/png":
		return string(at(0, 8)) == "\x89PNG\r\n\x1a\n"
	case "image/webp":
		return string(at(0, 4)) == "RIFF" && string(at(8, 12)) == "WEBP"
	}
	return string(at(4, 8)) == "ftyp" && imageBrands[string(at(8, 12))] // HEIC/HEIF
}

// ISO-BMFF brands that are still images (HEIF/AVIF); any other `ftyp` file is MP4/MOV video.
var imageBrands = map[string]bool{"heic": true, "heix": true, "heim": true, "heis": true, "hevc": true, "hevx": true, "mif1": true, "msf1": true, "avif": true, "avis": true, "crx ": true}

// VideoType is serializers.video_type: the content type of a video from its first bytes, or "".
func VideoType(h []byte) string {
	at := func(from, to int) string {
		if len(h) < to {
			return ""
		}
		return string(h[from:to])
	}
	if at(4, 8) == "ftyp" {
		brand := at(8, 12)
		if imageBrands[brand] {
			return ""
		}
		if brand == "qt  " {
			return "video/quicktime"
		}
		return "video/mp4"
	}
	switch at(4, 8) {
	case "moov", "mdat", "wide", "free", "skip":
		return "video/quicktime"
	}
	if at(0, 4) == "\x1a\x45\xdf\xa3" {
		return "video/webm"
	}
	return ""
}

// finishOnS3 is the S3 side of completing one upload: "" if fine, else the message to show.
func finishOnS3(ctx context.Context, app *core.App, p *media.Photo, parts []core.Part) string {
	if p.UploadID != "" { // multipart: put the parts together (a single PUT is complete as soon as it's stored)
		if err := app.S3.CompleteMultipart(ctx, p.ObjectKey, p.UploadID, parts); err != nil {
			slog.Warn("complete failed", "key", p.ObjectKey, "err", err)
			return notDoneYet
		}
	}
	head, size, err := app.S3.Head(ctx, p.ObjectKey, 32)
	if err != nil {
		slog.Warn("complete failed", "key", p.ObjectKey, "err", err)
		return notDoneYet
	}
	kind := kindOf(p.ContentType)
	wrongSize := size > maxMB[kind]*1024*1024 || (p.UploadID == "" && p.Size != nil && size != *p.Size)
	if wrongSize || !looksLike(p.ContentType, head) {
		slog.Warn("upload rejected", "key", p.ObjectKey, "type", p.ContentType, "size", size)
		_ = media.DeleteObjects(ctx, app, p)
		return badFile
	}
	return ""
}

// Completion is one upload to finish: the photo and its parts ([{number, etag}]).
type Completion struct {
	Photo *media.Photo
	Parts []core.Part
}

// CompleteUploads finishes several uploads, each on its own: (photo or nil, message or "") in order. Videos are
// ready; images go to "processing" until the Lambda reports their WebP copies.
//
// A single PUT is in S3 as soon as it's sent, so the Lambda can convert it (and report "ready" or "failed")
// before the app finishes the upload: finishing still checks the file, and keeps the Lambda's status. Finishing
// an upload twice (a retried request) gives the photo again.
func CompleteUploads(ctx context.Context, app *core.App, items []Completion) ([]*media.Photo, []string, error) {
	errs := make([]string, len(items))
	for _, it := range items {
		sort.Slice(it.Parts, func(a, b int) bool { return it.Parts[a].Number < it.Parts[b].Number })
	}
	parallel(len(items), func(i int) {
		if errs[i] == "" {
			errs[i] = finishOnS3(ctx, app, items[i].Photo, items[i].Parts)
		}
	})
	done := make([]*media.Photo, len(items))
	err := core.InTx(ctx, app.DB, func(tx pgx.Tx) error {
		for i, it := range items {
			p := it.Photo
			if errs[i] == badFile {
				if _, err := tx.Exec(ctx, `DELETE FROM photos_photo WHERE id = $1`, p.ID); err != nil {
					return err
				}
				continue
			}
			if errs[i] != "" {
				continue
			}
			status := "processing"
			if p.IsVideo() || app.Cfg.MediaProcessing == "inline" { // inline: no Lambda locally, the original serves every size
				status = "ready"
			}
			// Only an upload still "uploading" changes status: the Lambda's result, if it came first, stays.
			err := tx.QueryRow(ctx, `UPDATE photos_photo SET upload_id = '', status = CASE WHEN status = 'uploading' THEN $2 ELSE status END
				WHERE id = $1 RETURNING status, variants, variant_ext, width, height`, p.ID, status).Scan(&p.Status, &p.Variants, &p.VariantExt, &p.Width, &p.Height)
			if err != nil {
				return err
			}
			p.UploadID = ""
			done[i] = p
		}
		return nil
	})
	return done, errs, err
}

// AbortUpload drops an upload (removed before saving, or abandoned): the multipart upload, objects, the row.
func AbortUpload(ctx context.Context, app *core.App, p *media.Photo) error {
	if p.UploadID != "" {
		_ = app.S3.AbortMultipart(ctx, p.ObjectKey, p.UploadID) // already gone: the bucket's lifecycle rule cleans up
	}
	if err := media.DeleteObjects(ctx, app, p); err != nil {
		return err
	}
	_, err := app.DB.Exec(ctx, `DELETE FROM photos_photo WHERE id = $1`, p.ID)
	return err
}

// CleanupAbandoned removes the couple's uploads that never got a memory (older than a day).
func CleanupAbandoned(ctx context.Context, app *core.App, coupleID int64) error {
	old, err := media.Load(ctx, app.DB, `p.memory_id IS NULL AND p.created_at < now() - interval '1 day'
		AND p.uploaded_by_id IN (SELECT user_id FROM couples_membership WHERE couple_id = $1)`, coupleID)
	if err != nil {
		return err
	}
	for _, p := range old {
		if err := AbortUpload(ctx, app, p); err != nil {
			return err
		}
	}
	return nil
}

// AttachUploads gives a newly saved memory its uploaded photos/videos (by either partner, not attached yet),
// inside the memory's transaction.
func AttachUploads(ctx context.Context, tx pgx.Tx, coupleID, memoryID int64, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	unique := map[int64]bool{}
	for _, id := range ids {
		unique[id] = true
	}
	rows, err := tx.Query(ctx, `SELECT p.id, p.status FROM photos_photo p WHERE p.id = ANY($1) AND p.memory_id IS NULL
		AND p.uploaded_by_id IN (SELECT user_id FROM couples_membership WHERE couple_id = $2)`, ids, coupleID)
	if err != nil {
		return err
	}
	var found []int64
	uploading := false
	for rows.Next() {
		var id int64
		var status string
		if err := rows.Scan(&id, &status); err != nil {
			rows.Close()
			return err
		}
		found = append(found, id)
		uploading = uploading || status == "uploading"
	}
	rows.Close()
	if len(found) != len(unique) || uploading {
		return core.Invalid("Ảnh tải lên không hợp lệ hoặc chưa tải xong, vui lòng chọn lại ảnh.")
	}
	_, err = tx.Exec(ctx, `UPDATE photos_photo SET memory_id = $1 WHERE id = ANY($2)`, memoryID, found)
	return err
}

// VerifyWebhook: a fresh request signed by the Lambda? HMAC-SHA256 of "<timestamp>.<body>".
func VerifyWebhook(secret string, body []byte, timestamp, signature string) bool {
	ts, err := parseUnix(timestamp)
	if err != nil || secret == "" {
		return false
	}
	if d := time.Since(time.Unix(ts, 0)); d > 300*time.Second || d < -300*time.Second {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp + "."))
	mac.Write(body)
	return hmac.Equal([]byte(hex.EncodeToString(mac.Sum(nil))), []byte(signature))
}

func parseUnix(s string) (int64, error) {
	var n int64
	if s == "" {
		return 0, errNotNumber
	}
	neg := false
	for i, ch := range s {
		if i == 0 && ch == '-' {
			neg = true
			continue
		}
		if ch < '0' || ch > '9' {
			return 0, errNotNumber
		}
		n = n*10 + int64(ch-'0')
	}
	if neg {
		n = -n
	}
	return n, nil
}
