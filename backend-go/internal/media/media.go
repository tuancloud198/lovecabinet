// Package media is what several modules share about photos and videos: their S3 keys and smaller copies,
// CloudFront URLs and signed cookies (backend/photos/cdn.py), the photo JSON (PhotoSerializer), signed
// stream links (when the CDN is off) and deleting memories/jars/cabinets together with their files.
package media

import (
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"lovecabinet/api/internal/core"
)

// Photo is a photos_photo row.
type Photo struct {
	ID          int64
	CreatedAt   time.Time
	MemoryID    *int64
	UploadedBy  *int64
	Status      string
	UploadID    string
	Size        *int64
	ObjectKey   string
	ContentType string
	Latitude    *float64
	Longitude   *float64
	Place       string
	Variants    bool
	VariantExt  string
	Width       *int64
	Height      *int64
}

const Columns = `p.id, p.created_at, p.memory_id, p.uploaded_by_id, p.status, p.upload_id, p.size, p.object_key, p.content_type, p.latitude, p.longitude, p.place, p.variants, p.variant_ext, p.width, p.height`

type scanner interface{ Scan(dest ...any) error }

func Scan(row scanner) (*Photo, error) {
	p := &Photo{}
	err := row.Scan(&p.ID, &p.CreatedAt, &p.MemoryID, &p.UploadedBy, &p.Status, &p.UploadID, &p.Size, &p.ObjectKey, &p.ContentType, &p.Latitude, &p.Longitude, &p.Place, &p.Variants, &p.VariantExt, &p.Width, &p.Height)
	return p, err
}

func (p *Photo) IsVideo() bool { return strings.HasPrefix(p.ContentType, "video/") }

// ---- Sizes: the original plus smaller copies next to it: {name}.thumb.jpg / .display.jpg (older photos,
// made by the backend) or {name}.thumb.webp / .display.webp / .full.webp (made by the Lambda).
var (
	JPEGVariants = []string{"thumb", "display"}
	WebPVariants = []string{"thumb", "display", "full"}
)

func VariantKey(key, name, ext string) string {
	if i := strings.LastIndex(key, "."); i >= 0 {
		key = key[:i]
	}
	return key + "." + name + "." + ext
}

func (p *Photo) VariantNames() []string {
	if p.VariantExt == "webp" {
		return WebPVariants
	}
	return JPEGVariants
}

func (p *Photo) HasVariant(name string) bool {
	for _, n := range p.VariantNames() {
		if n == name {
			return true
		}
	}
	return false
}

// ObjectKeys is every S3 object of a photo: the original and its copies (WebP ones are listed even before
// they exist; deleting a missing key is fine).
func ObjectKeys(p *Photo) []string {
	keys := []string{p.ObjectKey}
	if p.VariantExt == "webp" && strings.HasPrefix(p.ContentType, "image/") {
		for _, n := range WebPVariants {
			keys = append(keys, VariantKey(p.ObjectKey, n, "webp"))
		}
	} else if p.Variants {
		for _, n := range JPEGVariants {
			keys = append(keys, VariantKey(p.ObjectKey, n, "jpg"))
		}
	}
	return keys
}

// ---- CloudFront (photos/cdn.py)
const (
	Prefix     = "media/"
	CookiePath = "/media/"
)

var CookieNames = []string{"CloudFront-Policy", "CloudFront-Signature", "CloudFront-Key-Pair-Id"}

func CDNEnabled(cfg core.Config) bool { return cfg.MediaCDNKeyID != "" && cfg.MediaCDNPrivateKey != "" }

// CDNURL is "/<key>" when served by CloudFront, else "" (go through the API).
func CDNURL(cfg core.Config, key string) string {
	if CDNEnabled(cfg) && strings.HasPrefix(key, Prefix) {
		return "/" + key
	}
	return ""
}

func cfB64(data []byte) string {
	return strings.NewReplacer("+", "-", "=", "_", "/", "~").Replace(base64.StdEncoding.EncodeToString(data))
}

var (
	keyOnce sync.Once
	keyVal  *rsa.PrivateKey
	keyErr  error
)

func privateKey(encoded string) (*rsa.PrivateKey, error) {
	keyOnce.Do(func() {
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			keyErr = err
			return
		}
		block, _ := pem.Decode(raw)
		if block == nil {
			keyErr = errors.New("no PEM block")
			return
		}
		if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
			keyVal = k
			return
		}
		k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			keyErr = err
			return
		}
		rk, ok := k.(*rsa.PrivateKey)
		if !ok {
			keyErr = errors.New("not an RSA key")
			return
		}
		keyVal = rk
	})
	return keyVal, keyErr
}

// Cookies are the signed cookies allowing media/c<couple>/* for MediaCookieMaxAge (policy JSON is
// byte-identical to Python's json.dumps(..., separators=(',', ':'))).
func Cookies(cfg core.Config, coupleID int64, now time.Time) (map[string]string, error) {
	expires := now.Unix() + int64(cfg.MediaCookieMaxAge)
	policy := fmt.Sprintf(`{"Statement":[{"Resource":"https://*/%sc%d/*","Condition":{"DateLessThan":{"AWS:EpochTime":%d}}}]}`, Prefix, coupleID, expires)
	key, err := privateKey(cfg.MediaCDNPrivateKey)
	if err != nil {
		return nil, err
	}
	digest := sha1.Sum([]byte(policy))
	sig, err := rsa.SignPKCS1v15(nil, key, crypto.SHA1, digest[:]) // what CloudFront verifies
	if err != nil {
		return nil, err
	}
	return map[string]string{"CloudFront-Policy": cfB64([]byte(policy)), "CloudFront-Signature": cfB64(sig), "CloudFront-Key-Pair-Id": cfg.MediaCDNKeyID}, nil
}

// SetCookies / ClearCookies are cdn.set_cookies / clear_cookies (Django's set_cookie / delete_cookie).
func SetCookies(w http.ResponseWriter, cfg core.Config, coupleID int64) error {
	values, err := Cookies(cfg, coupleID, time.Now())
	if err != nil {
		return err
	}
	expires := time.Now().Add(time.Duration(cfg.MediaCookieMaxAge) * time.Second).UTC()
	for _, name := range CookieNames {
		http.SetCookie(w, &http.Cookie{Name: name, Value: values[name], MaxAge: cfg.MediaCookieMaxAge, Expires: expires, Path: CookiePath, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	}
	return nil
}

func ClearCookies(w http.ResponseWriter) {
	for _, name := range CookieNames {
		http.SetCookie(w, &http.Cookie{Name: name, Value: "", MaxAge: -1, Expires: time.Unix(0, 0).UTC(), Path: CookiePath, SameSite: http.SameSiteLaxMode})
	}
}

// ---- Signed stream links (videos when the CDN is off), compatible with Django's Signer(salt='photos.stream')
const streamWindow = 6 * 3600

func streamSignature(cfg core.Config, pk int64, offset int64) string {
	window := time.Now().Unix()/streamWindow - offset
	sum := sha256.Sum256([]byte("photos.streamsigner" + cfg.SecretKey)) // Django salted_hmac key
	mac := hmac.New(sha256.New, sum[:])
	mac.Write([]byte(fmt.Sprintf("%d:%d", pk, window)))
	return strings.TrimRight(base64.URLEncoding.EncodeToString(mac.Sum(nil)), "=")
}

// ValidStreamSignature accepts this 6-hour window's signature and the previous one's.
func ValidStreamSignature(cfg core.Config, pk int64, sig string) bool {
	for _, offset := range []int64{0, 1} {
		if subtle.ConstantTimeCompare([]byte(sig), []byte(streamSignature(cfg, pk, offset))) == 1 {
			return true
		}
	}
	return false
}

// StreamURL is services.stream_url: the CDN URL, or a signed API link.
func StreamURL(cfg core.Config, p *Photo) string {
	if u := CDNURL(cfg, p.ObjectKey); u != "" {
		return u
	}
	return fmt.Sprintf("/api/photos/%d/stream/?sig=%s", p.ID, streamSignature(cfg, p.ID, 0))
}

// ---- PhotoSerializer (compact: the list form, without memory / url / full_url)
func url(cfg core.Config, p *Photo) string {
	if u := CDNURL(cfg, p.ObjectKey); u != "" {
		return u
	}
	return fmt.Sprintf("/api/photos/%d/content/", p.ID)
}

func sized(cfg core.Config, p *Photo, size string) any {
	if p.IsVideo() {
		return nil
	}
	if !p.Variants || !p.HasVariant(size) { // still processing (or failed): the original
		return url(cfg, p)
	}
	if u := CDNURL(cfg, VariantKey(p.ObjectKey, size, p.VariantExt)); u != "" {
		return u
	}
	return fmt.Sprintf("/api/photos/%d/content/?size=%s", p.ID, size)
}

func JSON(cfg core.Config, p *Photo, compact bool) map[string]any {
	kind := "image"
	var stream any
	if p.IsVideo() {
		kind = "video"
		stream = StreamURL(cfg, p)
	}
	out := map[string]any{
		"id": p.ID, "thumb_url": sized(cfg, p, "thumb"), "display_url": sized(cfg, p, "display"),
		"kind": kind, "status": p.Status, "content_type": p.ContentType, "stream_url": stream,
		"latitude": p.Latitude, "longitude": p.Longitude, "place": p.Place,
	}
	if !compact {
		out["memory"] = p.MemoryID
		out["url"] = url(cfg, p)
		out["full_url"] = sized(cfg, p, "full")
	}
	return out
}

// DeleteObjects removes a photo's S3 objects.
func DeleteObjects(ctx context.Context, app *core.App, p *Photo) error {
	for _, key := range ObjectKeys(p) {
		if err := app.S3.Delete(ctx, key); err != nil {
			return err
		}
	}
	return nil
}

// Load reads photos with a WHERE clause on alias p (newest first: the model's default ordering).
func Load(ctx context.Context, db core.Querier, where string, args ...any) ([]*Photo, error) {
	rows, err := db.Query(ctx, `SELECT `+Columns+` FROM photos_photo p WHERE `+where+` ORDER BY p.created_at DESC, p.id DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Photo
	for rows.Next() {
		p, err := Scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// MarshalNull keeps json.Marshal from turning nil maps into "null" where a list is expected.
func MarshalNull(v any) ([]byte, error) { return json.Marshal(v) }
