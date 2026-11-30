package users

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/text/unicode/norm"

	"lovecabinet/api/internal/core"
)

// Tags (users/models.py): '#' + 8 uppercase letters/digits with at least one of each, unique per user.
const (
	tagLength       = 8
	tagAlphabet     = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	tagSaveAttempts = 5
)

// GenerateTag returns a tag like '#A7K2M9QX'.
func GenerateTag() string {
	for {
		b := make([]byte, tagLength)
		letter, digit := false, false
		for i := range b {
			b[i] = tagAlphabet[randIndex(len(tagAlphabet))]
			if b[i] >= '0' && b[i] <= '9' {
				digit = true
			} else {
				letter = true
			}
		}
		if letter && digit {
			return "#" + string(b)
		}
	}
}

// NormalizeTag accepts 'a7k2m9qx', '#a7k2m9qx' or ' #A7K2M9QX ' and returns '#A7K2M9QX'.
func NormalizeTag(value string) string {
	return "#" + strings.ToUpper(strings.TrimLeft(pyStrip(value), "#"))
}

// NewUser is the fields of a new users_user row (Django's AbstractUser defaults for the rest).
type NewUser struct {
	Username    string
	Password    string // already hashed (MakePassword / UnusablePassword)
	Email       string
	DisplayName string
	BirthDate   *time.Time
	Bio         string
	Gender      string
	GoogleSub   *string
}

// errTagExhausted is the model's IntegrityError('Could not generate a unique user tag.').
var errTagExhausted = errors.New("could not generate a unique user tag")

// CreateUser is User.save() for a new user: pick a tag nobody has; the unique constraint is the real
// guarantee, so if a concurrent signup takes the same tag between the check and the insert, retry with a new
// one (each try in a savepoint). Any other constraint failure (e.g. username) is returned as is.
func CreateUser(ctx context.Context, tx pgx.Tx, nu NewUser) (*core.User, error) {
	tag := GenerateTag()
	now := time.Now().Truncate(time.Microsecond)
	for attempt := 0; attempt < tagSaveAttempts; attempt++ {
		taken, err := tagTaken(ctx, tx, tag)
		if err != nil {
			return nil, err
		}
		if taken {
			tag = GenerateTag()
			continue
		}
		sp, err := tx.Begin(ctx)
		if err != nil {
			return nil, err
		}
		var id int64
		err = sp.QueryRow(ctx, `INSERT INTO users_user (password, last_login, is_superuser, username, first_name, last_name, email,
			is_staff, is_active, date_joined, display_name, birth_date, bio, gender, tag, google_sub, avatar_key, theme)
			VALUES ($1, NULL, false, $2, '', '', $3, false, true, $4, $5, $6, $7, $8, $9, $10, '', '') RETURNING id`,
			nu.Password, nu.Username, nu.Email, now, nu.DisplayName, nu.BirthDate, nu.Bio, nu.Gender, tag, nu.GoogleSub).Scan(&id)
		if err == nil {
			if err := sp.Commit(ctx); err != nil {
				return nil, err
			}
			return &core.User{ID: id, Username: nu.Username, Tag: tag, DisplayName: nu.DisplayName, BirthDate: nu.BirthDate,
				Bio: nu.Bio, Gender: nu.Gender, GoogleSub: nu.GoogleSub, IsActive: true, Password: nu.Password}, nil
		}
		_ = sp.Rollback(ctx)
		if !core.IsUniqueViolation(err, "") {
			return nil, err
		}
		stillTaken, terr := tagTaken(ctx, tx, tag)
		if terr != nil {
			return nil, terr
		}
		if attempt == tagSaveAttempts-1 || !stillTaken {
			return nil, err // some other constraint (e.g. username) failed
		}
		tag = GenerateTag()
	}
	return nil, errTagExhausted
}

func tagTaken(ctx context.Context, db core.Querier, tag string) (bool, error) {
	var exists bool
	err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users_user WHERE tag = $1)`, tag).Scan(&exists)
	return exists, err
}

// NormalizeUsername is AbstractBaseUser.normalize_username (NFKC), applied by UserManager.create_user.
func NormalizeUsername(s string) string { return norm.NFKC.String(s) }

// usernameTaken is DRF's UniqueValidator on username (exact match). A value PostgreSQL can't hold (a NUL)
// counts as free, like DRF's qs_exists swallowing the DataError.
func usernameTaken(ctx context.Context, db core.Querier, username string) (bool, error) {
	if strings.ContainsRune(username, 0) {
		return false, nil
	}
	var exists bool
	err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users_user WHERE username = $1)`, username).Scan(&exists)
	return exists, err
}

// generateKey is DRF's Token.generate_key: 40 hex characters.
func generateKey() string {
	b := make([]byte, 20)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// CreateToken is Token.objects.create(user=user).
func CreateToken(ctx context.Context, db core.Querier, userID int64) (string, error) {
	key := generateKey()
	_, err := db.Exec(ctx, `INSERT INTO authtoken_token (key, created, user_id) VALUES ($1, $2, $3)`, key, time.Now().Truncate(time.Microsecond), userID)
	return key, err
}

// TokenFor is Token.objects.get_or_create(user=user)[0].key.
func TokenFor(ctx context.Context, db core.Querier, userID int64) (string, error) {
	var key string
	err := db.QueryRow(ctx, `SELECT key FROM authtoken_token WHERE user_id = $1`, userID).Scan(&key)
	if err == nil {
		return key, nil
	}
	if !core.NoRows(err) {
		return "", err
	}
	key = generateKey()
	err = db.QueryRow(ctx, `INSERT INTO authtoken_token (key, created, user_id) VALUES ($1, $2, $3)
		ON CONFLICT (user_id) DO UPDATE SET user_id = EXCLUDED.user_id RETURNING key`, key, time.Now().Truncate(time.Microsecond), userID).Scan(&key)
	return key, err
}
