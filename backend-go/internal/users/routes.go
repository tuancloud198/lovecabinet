// Package users ports backend/users (see backend-go/PORTING.md): sign-up, password and Google sign-in,
// logout, the auth config, your profile and profile pictures.
package users

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"lovecabinet/api/internal/core"
	"lovecabinet/api/internal/media"
)

// Register adds this module's endpoints.
func Register(app *core.App, mux *http.ServeMux) {
	app.Route(mux, "/api/auth/register/{$}", core.AllowAny, map[string]core.Handler{"POST": register})
	app.Route(mux, "/api/auth/login/{$}", core.AllowAny, map[string]core.Handler{"POST": login})
	app.Route(mux, "/api/auth/logout/{$}", core.Authenticated, map[string]core.Handler{"POST": logout})
	app.Route(mux, "/api/auth/google/{$}", core.AllowAny, map[string]core.Handler{"POST": google})
	app.Route(mux, "/api/auth/config/{$}", core.AllowAny, map[string]core.Handler{"GET": authConfig})
	app.Route(mux, "/api/users/me/{$}", core.Authenticated, map[string]core.Handler{"GET": me, "PATCH": updateMe})
	app.Route(mux, "/api/users/me/avatar/{$}", core.Authenticated, map[string]core.Handler{"POST": setAvatar, "DELETE": removeAvatar})
	app.Route(mux, "/api/users/{id}/avatar/{$}", core.Authenticated, map[string]core.Handler{"GET": avatar})
}

func authResponse(c *core.Ctx, status int, token string, user *core.User, extra map[string]any) error {
	body := map[string]any{"token": token, "user": core.UserJSON(user)}
	for k, v := range extra {
		body[k] = v
	}
	return c.JSON(status, body)
}

// register is RegisterSerializer + services.register_user: the user and their token in one transaction.
func register(c *core.Ctx) error {
	data, err := c.Data()
	if err != nil {
		return err
	}
	ctx := c.Context()
	f := core.NewForm(data, false)
	var dbErr error
	username, _ := CharField(f, "username", true, false, 150, UsernameValid, func(s string) string {
		taken, err := usernameTaken(ctx, c.DB, s)
		if err != nil {
			dbErr = err
		}
		if taken {
			return "A user with that username already exists."
		}
		return ""
	})
	password, passwordOK := CharField(f, "password", true, false, 0)
	if passwordOK {
		for _, msg := range ValidatePassword(password) {
			f.Errs.Add("password", msg)
		}
	}
	displayName, _ := CharField(f, "display_name", true, false, 100)
	birthDate, _ := DateField(f, "birth_date", IsForm(c))
	bio, _ := CharField(f, "bio", false, true, 120)
	gender, _ := CharField(f, "gender", false, true, 30)
	if dbErr != nil {
		return dbErr
	}
	if err := f.Err(); err != nil {
		return err
	}
	// UserManager.create_user: NFKC username, hashed password, email ''.
	nu := NewUser{Username: NormalizeUsername(username), Password: MakePassword(password), DisplayName: displayName,
		BirthDate: birthDate, Bio: bio, Gender: gender}
	var user *core.User
	var token string
	err = core.InTx(ctx, c.DB, func(tx pgx.Tx) error {
		var err error
		if user, err = CreateUser(ctx, tx, nu); err != nil {
			return err
		}
		token, err = CreateToken(ctx, tx, user.ID)
		return err
	})
	if err != nil {
		return err
	}
	return authResponse(c, 201, token, user, nil)
}

const msgBadLogin = "Tên đăng nhập hoặc mật khẩu không đúng."

// login is LoginSerializer + services.login_user (Django's authenticate with ModelBackend): an old hash
// (another iteration count or hasher) is re-hashed on a correct password, like check_password's setter.
func login(c *core.Ctx) error {
	data, err := c.Data()
	if err != nil {
		return err
	}
	f := core.NewForm(data, false)
	username, _ := CharField(f, "username", true, false, 150)
	password, _ := CharField(f, "password", true, false, 0)
	if err := f.Err(); err != nil {
		return err
	}
	ctx := c.Context()
	user, err := core.ScanUser(c.DB.QueryRow(ctx, `SELECT `+core.UserColumns+` FROM users_user u WHERE u.username = $1`, username))
	if core.NoRows(err) {
		MakePassword(password) // same cost as a real check: don't reveal which usernames exist
		return core.Invalid(msgBadLogin)
	}
	if err != nil {
		return err
	}
	correct, mustUpdate, err := CheckPassword(password, user.Password)
	if err != nil {
		return err
	}
	if correct && mustUpdate {
		user.Password = MakePassword(password)
		if _, err := c.DB.Exec(ctx, `UPDATE users_user SET password = $2 WHERE id = $1`, user.ID, user.Password); err != nil {
			return err
		}
	}
	if !correct || !user.IsActive {
		return core.Invalid(msgBadLogin)
	}
	token, err := TokenFor(ctx, c.DB, user.ID)
	if err != nil {
		return err
	}
	return authResponse(c, 200, token, user, nil)
}

// logout deletes the token and the CDN cookies: this browser can't load the couple's photos any more.
func logout(c *core.Ctx) error {
	if _, err := c.DB.Exec(c.Context(), `DELETE FROM authtoken_token WHERE key = $1`, c.Token); err != nil {
		return err
	}
	media.ClearCookies(c.W)
	return c.NoContent()
}

// authConfig: public settings the sign-in screen needs (the Google client ID is public by design).
func authConfig(c *core.Ctx) error {
	return c.JSON(200, map[string]any{"google_client_id": c.Cfg.GoogleClientID, "version": c.Cfg.Version})
}

// certs is where Google's keys come from (replaced in tests).
var certs CertSource = defaultCerts

// verifyGoogleCredential is services.verify_google_credential.
func verifyGoogleCredential(c *core.Ctx, credential string) (map[string]any, error) {
	if c.Cfg.GoogleClientID == "" {
		return nil, core.Invalid("Đăng nhập Google chưa được bật.")
	}
	claims, err := VerifyIDToken(credential, c.Cfg.GoogleClientID, certs, time.Now())
	var transport errTransport
	var bad errRejected
	switch {
	case errors.As(err, &transport):
		// Google's signing keys couldn't be fetched (no internet / proxy not set): fail fast, don't hang.
		slog.Warn("Google certificates unavailable", "err", err)
		return nil, core.Detail(503, "Không kết nối được tới Google, vui lòng thử lại sau.")
	case errors.As(err, &bad):
		slog.Warn("Google ID token rejected", "err", err)
		return nil, core.Invalid("Không xác thực được tài khoản Google.")
	case err != nil:
		return nil, err
	}
	if !truthy(claims["email_verified"]) {
		return nil, core.Invalid("Email Google chưa được xác minh.")
	}
	return claims, nil
}

func claimString(claims map[string]any, name string) (string, error) {
	switch v := claims[name].(type) {
	case string:
		return v, nil
	case json.Number:
		return v.String(), nil
	}
	return "", fmt.Errorf("google claim %q missing or not a string", name) // KeyError / AttributeError: a server error
}

// runes is Python's s[:n].
func runes(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

func uuidHex() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	b[6] = b[6]&0x0f | 0x40 // version 4
	b[8] = b[8]&0x3f | 0x80 // RFC 4122 variant
	return hex.EncodeToString(b)
}

// google is services.google_login: sign in (or sign up) with a Google ID token; 201 when the account was
// just made.
func google(c *core.Ctx) error {
	data, err := c.Data()
	if err != nil {
		return err
	}
	f := core.NewForm(data, false)
	credential, _ := CharField(f, "credential", true, false, 4096)
	if err := f.Err(); err != nil {
		return err
	}
	claims, err := verifyGoogleCredential(c, credential)
	if err != nil {
		return err
	}
	ctx := c.Context()
	var user *core.User
	var token string
	created := false
	err = core.InTx(ctx, c.DB, func(tx pgx.Tx) error {
		sub, err := claimString(claims, "sub")
		if err != nil {
			return err
		}
		user, err = core.ScanUser(tx.QueryRow(ctx, `SELECT `+core.UserColumns+` FROM users_user u WHERE u.google_sub = $1 ORDER BY u.id LIMIT 1`, sub))
		if err != nil && !core.NoRows(err) {
			return err
		}
		if core.NoRows(err) {
			created = true
			email, err := claimString(claims, "email")
			if err != nil {
				return err
			}
			email = strings.ToLower(email)
			username := email
			taken, err := usernameTaken(ctx, tx, email)
			if err != nil {
				return err
			}
			if taken {
				username = runes(email, 100) + "-" + uuidHex()[:8]
			}
			name, _ := claims["name"].(string)
			if name == "" {
				name, _, _ = strings.Cut(email, "@")
			}
			user, err = CreateUser(ctx, tx, NewUser{Username: runes(username, 150), Password: UnusablePassword(), Email: email,
				DisplayName: runes(name, 100), GoogleSub: &sub})
			if err != nil {
				return err
			}
		}
		if !user.IsActive {
			return core.Invalid("Tài khoản đã bị khóa.")
		}
		token, err = TokenFor(ctx, tx, user.ID)
		return err
	})
	if err != nil {
		return err
	}
	status := 200
	if created {
		status = 201
	}
	return authResponse(c, status, token, user, map[string]any{"created": created})
}

func me(c *core.Ctx) error { return c.JSON(200, core.UserJSON(c.User)) }

// updateMe is UserSerializer(partial=True): display_name, birth_date, bio, gender, theme (one the couple
// bought in the shop); id, username, tag and avatar_url are read-only and ignored.
func updateMe(c *core.Ctx) error {
	data, err := c.Data()
	if err != nil {
		return err
	}
	f := core.NewForm(data, true)
	u := *c.User
	if v, ok := CharField(f, "display_name", true, false, 100); ok {
		u.DisplayName = v
	}
	if v, ok := DateField(f, "birth_date", IsForm(c)); ok {
		u.BirthDate = v
	}
	if v, ok := CharField(f, "bio", false, true, 120); ok {
		u.Bio = v
	}
	if v, ok := CharField(f, "gender", false, true, 30); ok {
		u.Gender = v
	}
	if v, ok := CharField(f, "theme", false, true, 30); ok {
		if msg, err := themeError(c, v); err != nil {
			return err
		} else if msg != "" {
			f.Errs.Add("theme", msg)
		} else {
			u.Theme = v
		}
	}
	if err := f.Err(); err != nil {
		return err
	}
	_, err = c.DB.Exec(c.Context(), `UPDATE users_user SET display_name = $2, birth_date = $3, bio = $4, gender = $5, theme = $6 WHERE id = $1`,
		u.ID, u.DisplayName, u.BirthDate, u.Bio, u.Gender, u.Theme)
	if err != nil {
		return err
	}
	*c.User = u
	return c.JSON(200, core.UserJSON(c.User))
}

// themeError is validate_theme: ” (the default look) is always fine, otherwise the couple must own it.
// An unpaired user gets couple_for's message on the field.
func themeError(c *core.Ctx, theme string) (string, error) {
	if theme == "" {
		return "", nil
	}
	if _, err := c.CoupleFor(); err != nil {
		var apiErr *core.APIError
		if errors.As(err, &apiErr) && apiErr.Status == 400 {
			return "Bạn cần ghép đôi trước.", nil
		}
		return "", err
	}
	owned, err := core.OwnedThemes(c.Context(), c.DB, c.User.ID)
	if err != nil {
		return "", err
	}
	if !owned[theme] {
		return "Hai bạn chưa mua giao diện này.", nil
	}
	return "", nil
}

// setAvatar: POST a photo (multipart `file`) to use it as your picture; the previous file is deleted.
func setAvatar(c *core.Ctx) error {
	if _, err := c.Data(); err != nil {
		return err
	}
	upload := c.File("file")
	if upload == nil {
		return core.Invalid("Hãy chọn một ảnh.")
	}
	jpg, err := SquareJPEG(upload)
	if err != nil {
		return err
	}
	ctx := c.Context()
	key := fmt.Sprintf("avatars/%d/%s.jpg", c.User.ID, uuidHex())
	if err := c.S3.Put(ctx, key, "image/jpeg", jpg); err != nil {
		return err
	}
	old := c.User.AvatarKey
	if _, err := c.DB.Exec(ctx, `UPDATE users_user SET avatar_key = $2 WHERE id = $1`, c.User.ID, key); err != nil {
		return err
	}
	c.User.AvatarKey = key
	if old != "" {
		if err := c.S3.Delete(ctx, old); err != nil {
			return err
		}
	}
	return c.JSON(200, core.UserJSON(c.User))
}

// removeAvatar: DELETE to go back to the character art.
func removeAvatar(c *core.Ctx) error {
	if c.User.AvatarKey != "" {
		ctx := c.Context()
		if err := c.S3.Delete(ctx, c.User.AvatarKey); err != nil {
			return err
		}
		if _, err := c.DB.Exec(ctx, `UPDATE users_user SET avatar_key = '' WHERE id = $1`, c.User.ID); err != nil {
			return err
		}
		c.User.AvatarKey = ""
	}
	return c.JSON(200, core.UserJSON(c.User))
}

// canSee is avatars.can_see: yourself and your partner.
func canSee(c *core.Ctx, owner *core.User) (bool, error) {
	if c.User.ID == owner.ID {
		return true, nil
	}
	var same bool
	err := c.DB.QueryRow(c.Context(), `SELECT EXISTS (SELECT 1 FROM couples_membership a JOIN couples_membership b ON b.couple_id = a.couple_id
		WHERE a.user_id = $1 AND b.user_id = $2)`, c.User.ID, owner.ID).Scan(&same)
	return same, err
}

// avatar serves a profile picture to its owner and their partner (404 for anyone else).
func avatar(c *core.Ctx) error {
	id, err := c.PathInt("id")
	if err != nil {
		return err
	}
	ctx := c.Context()
	owner, err := core.ScanUser(c.DB.QueryRow(ctx, `SELECT `+core.UserColumns+` FROM users_user u WHERE u.id = $1`, id))
	if core.NoRows(err) {
		return core.NotFoundDefault()
	}
	if err != nil {
		return err
	}
	if owner.AvatarKey == "" {
		return core.NotFoundDefault()
	}
	if ok, err := canSee(c, owner); err != nil {
		return err
	} else if !ok {
		return core.NotFoundDefault()
	}
	obj, err := c.S3.Get(ctx, owner.AvatarKey, "")
	if err != nil {
		return err
	}
	defer obj.Body.Close()
	h := c.W.Header()
	h.Set("Content-Type", "image/jpeg")
	h.Set("Cache-Control", "private, max-age=604800") // the URL changes with each new picture
	h.Set("X-Content-Type-Options", "nosniff")
	c.W.WriteHeader(200)
	if c.R.Method == http.MethodHead {
		return nil
	}
	_, _ = io.Copy(c.W, obj.Body)
	return nil
}
