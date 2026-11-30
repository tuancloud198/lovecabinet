# Porting the Django API to Go

The Go server replaces `backend/` (Django + DRF) **behind the same URLs, with identical requests and
responses**, against the **same PostgreSQL schema** (Django keeps owning migrations), the same S3 bucket,
CloudFront and Lambda. The frontend and the Lambda must not notice the switch.

## Fidelity rules
- Same paths (trailing slash), methods, status codes, JSON keys and value types, list ordering, and messages
  (Vietnamese ones verbatim; DRF's English defaults via `core.Form` / `core` error helpers).
- Error shapes (DRF):
  - `raise ValidationError('msg')` in a view/service → `core.Invalid(msg)` → `400 ["msg"]`
  - serializer field errors → `core.Form` / `core.FieldError(field, msg)` → `400 {"field": ["msg"]}`
  - serializer `validate()` → `core.NonField(msg)` → `400 {"non_field_errors": ["msg"]}`
  - `get_object_or_404` / viewset `get_object()` miss → `core.NoMatch("Memory")` → `404 {"detail": "No Memory matches the given query."}`
  - `NotFound('msg')` → `core.NotFound(msg)`; `PermissionDenied('msg')` → `core.Forbidden(msg)`
  - DRF validates the serializer **before** `perform_create` runs: field errors first, then service errors.
- Dates `"YYYY-MM-DD"` (`core.DateOrNil`), datetimes with `app.Cfg.DateTime(t)` (DRF isoformat in
  Asia/Ho_Chi_Minh, e.g. `2026-11-30T22:15:03.120000+07:00`).
- Ordering: models inheriting `common.models.Timestamped` default to `ORDER BY created_at DESC` (add `id DESC`
  as tiebreak). Models with their own `Meta` without ordering (Reaction, Purchase, Membership, DailyPoints has
  `-day`, ShopItem `position, key`) have no default order.
- Nested lists (prefetch) use the related model's default ordering too.
- Django deletes related rows in Python: there is **no ON DELETE CASCADE in the database**. Delete children
  explicitly, in a transaction. Cabinet / Jar / Memory: `media.DeleteTree` (also removes S3 files and takes
  back points). Question: delete its answer first.
- `PATCH` = partial (`core.NewForm(data, true)`), `PUT` = full; DRF ModelViewSet supports both for update.

## Code conventions
- One package per Django app in `internal/<app>`, with `Register(app *core.App, mux *http.ServeMux)` (already
  wired in `cmd/api/main.go`). Use `app.Route(mux, "/api/x/", core.Authenticated, map[string]core.Handler{...})`;
  Go 1.22 patterns for ids: `"/api/jars/{id}/"`, `c.PathInt("id")`.
- Handlers: `func(c *core.Ctx) error`. Body: `c.Data()`; validate with `core.NewForm`; respond with `c.JSON`.
- Current user: `c.User` (`*core.User`); their couple: `c.CoupleFor()` (400 "Bạn cần ghép đôi trước." if none).
- SQL with pgx on `c.DB` (or a `pgx.Tx` from `core.InTx`); no ORM. Reuse `core.UserColumns/ScanUser`,
  `core.CoupleColumns/ScanCouple`, `media.Columns/Scan`.
- Points: `core.Award` / `core.TakeBack` / `core.TodayPoints` (inside the caller's transaction).
- Exported list functions used by `GET /api/bootstrap/` (memories package), each returning exactly what the
  module's list endpoint returns:
  - `couples.ListJSON(c) ([]map[string]any, error)`, `cabinets.ListJSON(c)`, `jars.ListJSON(c)`,
    `events.ListJSON(c)`, `quizzes.ListJSON(c)` (all questions), `shop.StateJSON(c, couple)` (the shop/ body),
    `invitations.ListJSON(c)` (`{"received": [...], "sent": [...]}`)
- Comments explain *why*, briefly, like the Django code. Keep behaviour notes from the Python docstrings.

## Not ported (old clients only)
- `POST /api/photos/` and `POST /api/photos/stage/` (file uploads through the backend) and `staged_photos` on
  memories: every client now uploads straight to S3 (`/api/uploads/...`).
- `MEDIA_PROCESSING=inline` (local dev without the Lambda): photos are marked ready without WebP copies; the
  original is served for every size.
