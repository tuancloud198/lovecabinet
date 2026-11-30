// The Love Cabinet API in Go: the same endpoints and responses as the Django backend (backend/), against
// the same PostgreSQL database, S3 bucket, CloudFront and Lambda. Django still owns the schema (its
// migrations run on deploy); this server only serves requests.
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata" // Asia/Ho_Chi_Minh without the OS time zone files

	"lovecabinet/api/internal/cabinets"
	"lovecabinet/api/internal/core"
	"lovecabinet/api/internal/couples"
	"lovecabinet/api/internal/events"
	"lovecabinet/api/internal/invitations"
	"lovecabinet/api/internal/jars"
	"lovecabinet/api/internal/memories"
	"lovecabinet/api/internal/photos"
	"lovecabinet/api/internal/quizzes"
	"lovecabinet/api/internal/shop"
	"lovecabinet/api/internal/users"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" { // the container's health check (docker compose)
		os.Exit(healthcheck())
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	ctx := context.Background()
	cfg := core.LoadConfig()
	db, err := core.OpenDB(ctx, cfg)
	if err != nil {
		slog.Error("database", "err", err)
		os.Exit(1)
	}
	storage, err := core.NewStorage(ctx, cfg)
	if err != nil {
		slog.Error("storage", "err", err)
		os.Exit(1)
	}
	app := &core.App{Cfg: cfg, DB: db, S3: storage, Throttle: core.NewThrottle(cfg)}
	mux := http.NewServeMux()
	// Probes (plain views: no auth, no rate limit), like common/health.py
	app.Route(mux, "/api/healthz/", core.Plain, map[string]core.Handler{"GET": func(c *core.Ctx) error {
		return c.JSON(200, map[string]string{"status": "ok"})
	}})
	app.Route(mux, "/api/readyz/", core.Plain, map[string]core.Handler{"GET": func(c *core.Ctx) error {
		if err := db.Ping(c.Context()); err != nil {
			return c.JSON(503, map[string]string{"status": "database unavailable"})
		}
		return c.JSON(200, map[string]string{"status": "ok"})
	}})
	for _, register := range []func(*core.App, *http.ServeMux){users.Register, invitations.Register, couples.Register, cabinets.Register,
		jars.Register, events.Register, shop.Register, memories.Register, photos.Register, quizzes.Register} {
		register(app, mux)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { // unknown URL: Django's page (DEBUG off)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(404)
		_, _ = w.Write([]byte(notFoundPage))
	})
	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" {
		addr = ":8000" // the port gunicorn used: nginx and compose stay the same
	}
	server := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 90 * time.Second, WriteTimeout: 90 * time.Second, IdleTimeout: 120 * time.Second}
	go func() {
		slog.Info("listening", "addr", addr, "version", cfg.Version)
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("server", "err", err)
			os.Exit(1)
		}
	}()
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	shutdown, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_ = server.Shutdown(shutdown)
	db.Close()
}

const notFoundPage = "\n<!doctype html>\n<html lang=\"en\">\n<head>\n  <title>Not Found</title>\n</head>\n<body>\n  <h1>Not Found</h1><p>The requested resource was not found on this server.</p>\n</body>\n</html>\n"

// healthcheck asks the running server for /api/healthz/: exit 0 when it answers 200.
func healthcheck() int {
	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" || addr[0] == ':' {
		addr = "127.0.0.1" + addr
		if addr == "127.0.0.1" {
			addr += ":8000"
		}
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://" + addr + "/api/healthz/")
	if err != nil {
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}
