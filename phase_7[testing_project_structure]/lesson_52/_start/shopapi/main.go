package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"example.com/shop/shopapi/db"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop) // from now on, a second Ctrl+C kills the program

	if err := run(ctx, logger); err != nil {
		logger.Error("stopped with an error", "error", err)
		os.Exit(1)
	}
}

// Usage: shopapi [flags]          runs the API
//
//	shopapi [flags] migrate  changes the tables, then stops
func run(ctx context.Context, logger *slog.Logger) error {
	var cfg Config
	flag.StringVar(&cfg.Addr, "addr", "localhost:8080", "address to listen on")
	flag.DurationVar(&cfg.RequestTimeout, "request-timeout", 10*time.Second, "time limit per request")
	flag.DurationVar(&cfg.DrainDelay, "drain-delay", 0, "wait before closing the port")
	flag.DurationVar(&cfg.Grace, "grace", 20*time.Second, "time to finish running work")
	origin := flag.String("origin", "http://localhost:5173", "web page allowed to call this API")
	conns := flag.Int("db-conns", 10, "size of the connection pool")
	flag.Parse()

	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return errors.New("DATABASE_URL is not set")
	}
	pool, err := openDB(ctx, url, max(*conns, 2)) // migrating needs two
	if err != nil {
		return err
	}
	defer pool.Close() // runs last, after the last request

	migrator, err := newMigrator(pool)
	if err != nil {
		return err
	}
	if flag.Arg(0) == "migrate" {
		results, err := migrator.Up(ctx)
		logger.Info("migrated", "applied", len(results))
		return err
	}
	if pending, err := migrator.HasPending(ctx); err != nil {
		return err
	} else if pending {
		return errors.New("the database is out of date: run 'shopapi migrate' first")
	}

	store := NewPGStore(pool)
	auth, err := NewAuth(db.New(pool), time.Now)
	if err != nil {
		return fmt.Errorf("prepare authentication: %w", err)
	}
	if email := os.Getenv("ADMIN_EMAIL"); email != "" {
		_, err := auth.Register(ctx, email, os.Getenv("ADMIN_PASSWORD"), RoleAdmin)
		if err != nil && !errors.Is(err, ErrEmailTaken) { // exists since the first start
			return fmt.Errorf("create administrator: %w", err)
		}
	}

	bg := &Background{logger: logger}
	api := &Server{store: store, orders: store, auth: auth, now: time.Now, bg: bg, ping: pool.PingContext}
	handler := chain(api.Routes(),
		withRequestID,
		withTimeout(cfg.RequestTimeout), // outside the logger, or r.Pattern is lost (Lesson 37)
		logRequests(logger),
		recoverPanics(logger),
		cors(*origin),
	)
	return serve(ctx, cfg, newHTTPServer(cfg, handler, logger), &api.ready, bg, logger)
}
