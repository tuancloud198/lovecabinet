// Package core holds what every part of the API shares: settings, the database, HTTP plumbing that
// reproduces Django REST framework's responses, token auth, the anonymous rate limit, S3 and a few domain
// helpers (the user's couple, user JSON, points).
//
// The Go API replaces the Django one behind the same URLs and talks to the same PostgreSQL database
// (Django still owns the schema: its migrations run on every deploy), the same S3 bucket, CloudFront and
// Lambda. Settings come from the same environment variables as backend/config/settings.py.
package core

import (
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Version          string
	SecretKey        string
	AllowedHosts     []string
	PostgresHost     string
	PostgresPort     string
	PostgresDB       string
	PostgresUser     string
	PostgresPassword string
	PostgresSSLMode  string
	GoogleClientID   string
	TrustedProxies   int // -1 = unset (DRF NUM_PROXIES None)

	// S3 (MinIO locally): empty endpoint/keys = Amazon S3 with the instance's IAM role.
	S3Endpoint       string
	S3AccessKey      string
	S3SecretKey      string
	S3Bucket         string
	S3Region         string
	S3PublicEndpoint string // where browsers reach a local MinIO for presigned uploads
	S3Accelerate     bool

	MediaCDNKeyID      string
	MediaCDNPrivateKey string // base64 of the PEM
	MediaCookieMaxAge  int
	MediaProcessing    string // "lambda" or "inline"
	MediaWebhookSecret string

	Location *time.Location // Asia/Ho_Chi_Minh: local dates (points days, streaks, "on this day")
}

func env(name, fallback string) string {
	if v, ok := os.LookupEnv(name); ok {
		return v
	}
	return fallback
}

// orNone mirrors Django's `os.environ.get(NAME, default) or None`: an empty value means "not set".
func orNone(name, fallback string) string {
	return env(name, fallback)
}

func LoadConfig() Config {
	loc, err := time.LoadLocation("Asia/Ho_Chi_Minh")
	if err != nil {
		loc = time.FixedZone("ICT", 7*3600)
	}
	proxies := -1
	if v := os.Getenv("TRUSTED_PROXY_COUNT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			proxies = n
		}
	}
	accel := strings.ToLower(os.Getenv("S3_ACCELERATE"))
	return Config{
		Version:            env("APP_VERSION", "dev"),
		SecretKey:          env("SECRET_KEY", "development-only-change-before-deploy"),
		AllowedHosts:       strings.Split(env("ALLOWED_HOSTS", "localhost,127.0.0.1,backend,testserver"), ","),
		PostgresHost:       os.Getenv("POSTGRES_HOST"),
		PostgresPort:       env("POSTGRES_PORT", "5432"),
		PostgresDB:         env("POSTGRES_DB", "lovecabinet"),
		PostgresUser:       env("POSTGRES_USER", "lovecabinet"),
		PostgresPassword:   os.Getenv("POSTGRES_PASSWORD"),
		PostgresSSLMode:    os.Getenv("POSTGRES_SSLMODE"),
		GoogleClientID:     strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_ID")),
		TrustedProxies:     proxies,
		S3Endpoint:         orNone("MINIO_ENDPOINT", "http://localhost:9000"),
		S3AccessKey:        orNone("MINIO_ACCESS_KEY", "lovecabinet"),
		S3SecretKey:        orNone("MINIO_SECRET_KEY", "local-minio-password"),
		S3Bucket:           env("MINIO_BUCKET", "memories"),
		S3Region:           env("MINIO_REGION", "us-east-1"),
		S3PublicEndpoint:   os.Getenv("MINIO_PUBLIC_ENDPOINT"),
		S3Accelerate:       accel == "1" || accel == "true" || accel == "yes",
		MediaCDNKeyID:      os.Getenv("MEDIA_CDN_KEY_ID"),
		MediaCDNPrivateKey: os.Getenv("MEDIA_CDN_PRIVATE_KEY"),
		MediaCookieMaxAge:  7 * 24 * 3600,
		MediaProcessing:    env("MEDIA_PROCESSING", "inline"),
		MediaWebhookSecret: os.Getenv("MEDIA_WEBHOOK_SECRET"),
		Location:           loc,
	}
}

// Today is the local date (TIME_ZONE = Asia/Ho_Chi_Minh), like Django's timezone.localdate().
func (c Config) Today() Date {
	return DateOf(time.Now().In(c.Location))
}
