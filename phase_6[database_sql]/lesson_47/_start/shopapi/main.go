package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	slog.SetDefault(logger)

	// Ctrl+C sends SIGINT. Podman, Kubernetes and systemd send SIGTERM.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop) // from now on, a second Ctrl+C kills the program

	if err := run(ctx, logger); err != nil {
		logger.Error("stopped with an error", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, logger *slog.Logger) error {
	var cfg Config
	flag.StringVar(&cfg.Addr, "addr", "localhost:8080", "address to listen on")
	flag.DurationVar(&cfg.RequestTimeout, "request-timeout", 10*time.Second, "time limit per request")
	flag.DurationVar(&cfg.DrainDelay, "drain-delay", 0, "wait before closing the port")
	flag.DurationVar(&cfg.Grace, "grace", 20*time.Second, "time to finish running work")
	origin := flag.String("origin", "http://localhost:5173", "web page allowed to call this API")
	flag.Parse()

	auth, err := NewAuth(time.Now)
	if err != nil {
		return fmt.Errorf("prepare authentication: %w", err)
	}
	if email := os.Getenv("ADMIN_EMAIL"); email != "" {
		if _, err := auth.Register(email, os.Getenv("ADMIN_PASSWORD"), RoleAdmin); err != nil {
			return fmt.Errorf("create administrator: %w", err)
		}
	}

	bg := &Background{logger: logger}
	store := NewMemoryStore()
	api := &Server{store: store, orders: store, auth: auth, now: time.Now, bg: bg}
	handler := chain(api.Routes(),
		withRequestID,
		withTimeout(cfg.RequestTimeout), // outside the logger, or r.Pattern is lost (Lesson 37)
		logRequests(logger),
		recoverPanics(logger),
		cors(*origin),
	)
	return serve(ctx, cfg, newHTTPServer(cfg, handler, logger), &api.ready, bg, logger)
}
