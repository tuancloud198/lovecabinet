package users

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"lovecabinet/api/internal/core"
)

// TestGoogleLoginDB runs Google sign-in against a database migrated by Django (set POSTGRES_HOST etc. and
// USERS_DB_TEST=1; skipped otherwise). The ID tokens are signed with a local key.
func TestGoogleLoginDB(t *testing.T) {
	if os.Getenv("USERS_DB_TEST") != "1" {
		t.Skip("set USERS_DB_TEST=1 with a Django-migrated PostgreSQL to run")
	}
	ctx := context.Background()
	cfg := core.LoadConfig()
	cfg.GoogleClientID = "test-client.apps.googleusercontent.com"
	db, err := core.OpenDB(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	app := &core.App{Cfg: cfg, DB: db, Throttle: core.NewThrottle(cfg)}
	mux := http.NewServeMux()
	Register(app, mux)
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	saved := certs
	certs = fakeCerts{"k": &key.PublicKey}
	defer func() { certs = saved }()

	sub := "sub-" + generateKey()[:12]
	email := strings.ToUpper(sub[:6]) + generateKey()[:6] + "@Gmail.com"
	now := time.Now().Unix()
	token := signToken(t, key, map[string]any{"alg": "RS256", "kid": "k"}, map[string]any{
		"iss": "accounts.google.com", "aud": cfg.GoogleClientID, "sub": sub, "email": email, "email_verified": true,
		"name": "An Nguyễn", "iat": now, "exp": now + 3600})
	// someone already uses the address as a username: the new account gets a suffix
	if _, err := db.Exec(ctx, `INSERT INTO users_user (password, is_superuser, username, first_name, last_name, email, is_staff, is_active,
		date_joined, display_name, bio, gender, tag, avatar_key, theme) VALUES ('!x', false, $1, '', '', '', false, true, now(), 'X', '', '', $2, '', '')`,
		strings.ToLower(email), GenerateTag()); err != nil {
		t.Fatal(err)
	}
	post := func() (int, map[string]any) {
		body, _ := json.Marshal(map[string]any{"credential": token})
		req := httptest.NewRequest("POST", "/api/auth/google/", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	code, first := post()
	if code != 201 || first["created"] != true {
		t.Fatalf("signup: %d %v", code, first)
	}
	user := first["user"].(map[string]any)
	if user["display_name"] != "An Nguyễn" || !strings.HasPrefix(user["username"].(string), strings.ToLower(email)+"-") {
		t.Fatalf("user %v", user)
	}
	var password, storedEmail string
	if err := db.QueryRow(ctx, `SELECT password, email FROM users_user WHERE google_sub = $1`, sub).Scan(&password, &storedEmail); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(password, "!") || storedEmail != strings.ToLower(email) {
		t.Fatalf("stored %q %q", password, storedEmail)
	}
	code, again := post()
	if code != 200 || again["created"] != false || again["token"] != first["token"] {
		t.Fatalf("again: %d %v", code, again)
	}
}
