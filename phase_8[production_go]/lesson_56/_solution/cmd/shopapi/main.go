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

	"example.com/shop/internal/auth"
	"example.com/shop/internal/httpapi"
	"example.com/shop/internal/logging"
	"example.com/shop/internal/postgres"
)

func main() {
	cfg, err := loadConfig(os.Args[1:], os.Environ())
	if errors.Is(err, flag.ErrHelp) {
		return // the flag package has already printed the help
	}
	if cfg.command == "config" { // also shows a broken configuration
		err = errors.Join(err, cfg.print(os.Stdout))
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "bad configuration:\n%v\n", err) // there's no logger yet
		os.Exit(2)
	}
	if cfg.command == "config" {
		return
	}
	logger := logging.New(os.Stderr, cfg.logFormat, cfg.logLevel)
	slog.SetDefault(logger) // for other people's packages. Ours get it as a parameter

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop) // from now on, a second Ctrl+C kills the program

	if err := run(ctx, cfg, logger); err != nil {
		logger.Error("stopped with an error", "error", err)
		os.Exit(1)
	}
}

// run builds everything and connects it. This is the only function that
// knows all packages.
func run(ctx context.Context, cfg config, logger *slog.Logger) error {
	logger.InfoContext(ctx, "starting", "config", cfg)
	for _, warning := range cfg.warnings {
		logger.WarnContext(ctx, "configuration", "problem", warning)
	}
	pool, err := postgres.Open(ctx, cfg.databaseURL.reveal(), cfg.dbConns)
	if err != nil {
		return err
	}
	defer pool.Close() // runs last, after the last request

	migrator, err := postgres.NewMigrator(pool)
	if err != nil {
		return err
	}
	if cfg.command == "migrate" {
		results, err := migrator.Up(ctx)
		logger.InfoContext(ctx, "migrated", "applied", len(results))
		return err
	}
	if pending, err := migrator.HasPending(ctx); err != nil {
		return err
	} else if pending {
		return errors.New("the database is out of date: run 'shopapi migrate' first")
	}

	store := postgres.NewStore(pool)
	users, err := auth.New(store, time.Now)
	if err != nil {
		return fmt.Errorf("prepare authentication: %w", err)
	}
	if cfg.adminEmail != "" {
		_, err := users.Register(ctx, cfg.adminEmail, cfg.adminPassword.reveal(), auth.RoleAdmin)
		if err != nil && !errors.Is(err, auth.ErrEmailTaken) { // exists since the first start
			return fmt.Errorf("create administrator: %w", err)
		}
	}

	api := httpapi.New(httpapi.Deps{
		Products: store,
		Orders:   store,
		Auth:     users,
		Ping:     store.Ping,
		Now:      time.Now,
		Logger:   logger,
	})
	return api.Run(ctx, cfg.http)
}
