package core

import (
	"strings"
	"time"
)

// User is a users_user row (the fields the API uses).
type User struct {
	ID          int64
	Username    string
	Tag         string
	DisplayName string
	BirthDate   *time.Time
	Bio         string
	Gender      string
	GoogleSub   *string
	AvatarKey   string
	Theme       string
	IsActive    bool
	Password    string
}

// UserColumns / ScanUser read a user consistently everywhere.
const UserColumns = `u.id, u.username, u.tag, u.display_name, u.birth_date, u.bio, u.gender, u.google_sub, u.avatar_key, u.theme, u.is_active, u.password`

type scanner interface{ Scan(dest ...any) error }

func ScanUser(row scanner) (*User, error) {
	u := &User{}
	err := row.Scan(&u.ID, &u.Username, &u.Tag, &u.DisplayName, &u.BirthDate, &u.Bio, &u.Gender, &u.GoogleSub, &u.AvatarKey, &u.Theme, &u.IsActive, &u.Password)
	if err != nil {
		return nil, err
	}
	return u, nil
}

// authenticate is DRF's TokenAuthentication: "Authorization: Token <key>". No header (or another scheme) =
// anonymous; a bad header or unknown key is a 401 even on AllowAny views.
func (a *App) authenticate(c *Ctx) error {
	parts := strings.Fields(c.R.Header.Get("Authorization"))
	if len(parts) == 0 || !strings.EqualFold(parts[0], "token") {
		return nil
	}
	if len(parts) == 1 {
		return AuthFailed("Invalid token header. No credentials provided.")
	}
	if len(parts) > 2 {
		return AuthFailed("Invalid token header. Token string should not contain spaces.")
	}
	row := a.DB.QueryRow(c.Context(), `SELECT `+UserColumns+` FROM authtoken_token t JOIN users_user u ON u.id = t.user_id WHERE t.key = $1`, parts[1])
	user, err := ScanUser(row)
	if NoRows(err) {
		return AuthFailed("Invalid token.")
	}
	if err != nil {
		return err
	}
	if !user.IsActive {
		return AuthFailed("User inactive or deleted.")
	}
	c.User, c.Token = user, parts[1]
	return nil
}

// AvatarURL is users/avatars.avatar_url: the key's random name doubles as a version (or nil).
func AvatarURL(u *User) any {
	if u.AvatarKey == "" {
		return nil
	}
	name := u.AvatarKey[strings.LastIndex(u.AvatarKey, "/")+1:]
	if i := strings.Index(name, "."); i >= 0 {
		name = name[:i]
	}
	return "/api/users/" + itoa(u.ID) + "/avatar/?v=" + name
}

// UserJSON is UserSerializer: id, username, tag, display_name, birth_date, bio, gender, avatar_url, theme.
func UserJSON(u *User) map[string]any {
	return map[string]any{
		"id": u.ID, "username": u.Username, "tag": u.Tag, "display_name": u.DisplayName,
		"birth_date": DateOrNil(u.BirthDate), "bio": u.Bio, "gender": u.Gender,
		"avatar_url": AvatarURL(u), "theme": u.Theme,
	}
}
