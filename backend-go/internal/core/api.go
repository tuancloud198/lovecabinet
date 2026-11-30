package core

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

// App is what handlers need: settings, database, S3.
type App struct {
	Cfg      Config
	DB       *pgxpool.Pool
	S3       *Storage
	Throttle *Throttle
}

// Ctx is one request: the authenticated user (nil for AllowAny views without a token), the parsed body and
// a per-request cache (Django's request cache: the user's couple is looked up once).
type Ctx struct {
	*App
	W     http.ResponseWriter
	R     *http.Request
	User  *User
	Token string
	body  map[string]any
	files map[string][]byte
	ready bool
	cache map[string]any
}

func (c *Ctx) Context() context.Context { return c.R.Context() }

// PathInt is a numeric path value ({id}); a non-number is a 404 like Django's <int:pk> converter.
func (c *Ctx) PathInt(name string) (int64, error) {
	n, err := strconv.ParseInt(c.R.PathValue(name), 10, 64)
	if err != nil {
		return 0, NotFoundDefault()
	}
	return n, nil
}

// Query is a query string parameter ("" if absent).
func (c *Ctx) Query(name string) string { return c.R.URL.Query().Get(name) }

// Data is the request body as DRF parses it: JSON, or a form (urlencoded / multipart; values are strings,
// files are in Files). Empty or missing body = {}.
func (c *Ctx) Data() (map[string]any, error) {
	if c.ready {
		return c.body, nil
	}
	c.ready = true
	c.body = map[string]any{}
	ctype, _, _ := mime.ParseMediaType(c.R.Header.Get("Content-Type"))
	switch ctype {
	case "multipart/form-data":
		if err := c.R.ParseMultipartForm(32 << 20); err != nil {
			return nil, Detail(400, "Multipart form parse error - Invalid boundary in multipart: None")
		}
		for k, v := range c.R.MultipartForm.Value {
			if len(v) == 1 {
				c.body[k] = v[0]
			} else {
				list := make([]any, len(v))
				for i := range v {
					list[i] = v[i]
				}
				c.body[k] = list
			}
		}
		c.files = map[string][]byte{}
		for k, fhs := range c.R.MultipartForm.File {
			if len(fhs) == 0 {
				continue
			}
			f, err := fhs[0].Open()
			if err != nil {
				continue
			}
			data, _ := io.ReadAll(f)
			f.Close()
			c.files[k] = data
		}
	case "application/x-www-form-urlencoded":
		if err := c.R.ParseForm(); err != nil {
			return nil, Detail(400, "Malformed request.")
		}
		for k, v := range c.R.PostForm {
			c.body[k] = v[0]
		}
	default:
		raw, err := io.ReadAll(io.LimitReader(c.R.Body, 12<<20))
		if err != nil {
			return nil, Detail(400, "Malformed request.")
		}
		if len(strings.TrimSpace(string(raw))) == 0 {
			return c.body, nil
		}
		var v any
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		dec.UseNumber()
		if err := dec.Decode(&v); err != nil {
			return nil, Detail(400, "JSON parse error - "+err.Error())
		}
		m, ok := v.(map[string]any)
		if !ok {
			// DRF serializers given a non-object: {"non_field_errors": ["Invalid data. Expected a dictionary, but got list."]}
			return nil, NonField("Invalid data. Expected a dictionary, but got " + jsonTypeName(v) + ".")
		}
		c.body = m
	}
	return c.body, nil
}

// File is an uploaded file's bytes (multipart), or nil.
func (c *Ctx) File(name string) []byte {
	if _, err := c.Data(); err != nil {
		return nil
	}
	return c.files[name]
}

func jsonTypeName(v any) string {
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

// Cached runs fn once per request for a key.
func (c *Ctx) Cached(key string, fn func() (any, error)) (any, error) {
	if c.cache == nil {
		c.cache = map[string]any{}
	}
	if v, ok := c.cache[key]; ok {
		return v, nil
	}
	v, err := fn()
	if err != nil {
		return nil, err
	}
	c.cache[key] = v
	return v, nil
}

// JSON writes a response (DRF renders with orjson; key order doesn't matter to clients).
func (c *Ctx) JSON(status int, v any) error {
	c.W.Header().Set("Content-Type", "application/json")
	c.W.WriteHeader(status)
	if v == nil {
		return nil
	}
	enc := json.NewEncoder(c.W)
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

// NoContent is a 204 with no body.
func (c *Ctx) NoContent() error {
	c.W.WriteHeader(http.StatusNoContent)
	return nil
}

// Handler is an endpoint: return an *APIError for a DRF-style error response.
type Handler func(c *Ctx) error

// Access says who may call an endpoint.
type Access int

const (
	Authenticated Access = iota // DRF IsAuthenticated (default)
	AllowAny                    // DRF AllowAny: anonymous allowed, the anonymous rate limit applies
	Plain                       // a plain Django view: no DRF auth or rate limit (health, webhook, stream)
)

// Route registers path -> {method: handler}; other methods get DRF's 405.
// A path ending in "/" is matched exactly (a Go pattern ending in "/" would also match everything below it).
func (a *App) Route(mux *http.ServeMux, path string, access Access, methods map[string]Handler) {
	if strings.HasSuffix(path, "/") {
		path += "{$}"
	}
	mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		c := &Ctx{App: a, W: w, R: r}
		err := a.serve(c, access, methods)
		if err != nil {
			a.writeError(c, err)
		}
	})
}

func (a *App) serve(c *Ctx, access Access, methods map[string]Handler) error {
	if access != Plain {
		if err := a.authenticate(c); err != nil {
			return err
		}
	}
	h, ok := methods[c.R.Method]
	if !ok && c.R.Method == http.MethodHead {
		h, ok = methods[http.MethodGet]
	}
	if c.R.Method == http.MethodOptions && !ok {
		return c.JSON(200, map[string]any{"name": "", "description": ""})
	}
	if access == Authenticated && c.User == nil {
		return NotAuthenticated()
	}
	if access == AllowAny && c.User == nil {
		if err := a.Throttle.Check(c); err != nil {
			return err
		}
	}
	if !ok {
		return MethodNotAllowed(c.R.Method)
	}
	return h(c)
}

func (a *App) writeError(c *Ctx, err error) {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		for k, v := range apiErr.Header {
			c.W.Header()[k] = v
		}
		_ = c.JSON(apiErr.Status, apiErr.Body)
		return
	}
	slog.Error("request failed", "method", c.R.Method, "path", c.R.URL.Path, "err", err)
	c.W.Header().Set("Content-Type", "text/html")
	c.W.WriteHeader(500)
	_, _ = c.W.Write([]byte("<h1>Server Error (500)</h1>"))
}
