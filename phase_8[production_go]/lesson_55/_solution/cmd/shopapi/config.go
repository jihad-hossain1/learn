package main

import (
	"errors"
	"flag"
	"log/slog"
	"time"

	"example.com/shop/internal/httpapi"
)

type config struct {
	http          httpapi.Config
	databaseURL   string
	dbConns       int
	adminEmail    string // optional
	adminPassword string
	logFormat     string     // text or json
	logLevel      slog.Level // the least important level that we want to see
	migrate       bool       // change the tables, then stop
}

// loadConfig is the only place that reads flags and environment variables.
//
// Usage: shopapi [flags]          runs the API
//
//	shopapi [flags] migrate  changes the tables, then stops
func loadConfig(args []string, getenv func(string) string) (config, error) {
	cfg := config{
		databaseURL:   getenv("DATABASE_URL"),
		adminEmail:    getenv("ADMIN_EMAIL"),
		adminPassword: getenv("ADMIN_PASSWORD"),
	}
	flags := flag.NewFlagSet("shopapi", flag.ContinueOnError)
	flags.StringVar(&cfg.http.Addr, "addr", "localhost:8080", "address to listen on")
	flags.StringVar(&cfg.http.Origin, "origin", "http://localhost:5173", "web page allowed to call this API")
	flags.DurationVar(&cfg.http.RequestTimeout, "request-timeout", 10*time.Second, "time limit per request")
	flags.DurationVar(&cfg.http.DrainDelay, "drain-delay", 0, "wait before closing the port")
	flags.DurationVar(&cfg.http.Grace, "grace", 20*time.Second, "time to finish running work")
	flags.IntVar(&cfg.dbConns, "db-conns", 10, "size of the connection pool")
	flags.StringVar(&cfg.logFormat, "log-format", "text", "text (for people) or json (for machines)")
	flags.TextVar(&cfg.logLevel, "log-level", slog.LevelInfo, "debug, info, warn or error")
	if err := flags.Parse(args); err != nil {
		return config{}, err
	}

	var errs []error // all problems at once, not one per start
	if cfg.databaseURL == "" {
		errs = append(errs, errors.New("DATABASE_URL is not set"))
	}
	if cfg.dbConns < 2 {
		errs = append(errs, errors.New("-db-conns must be at least 2")) // migrating needs two
	}
	if cfg.http.RequestTimeout <= 0 {
		errs = append(errs, errors.New("-request-timeout must be above 0"))
	}
	if cfg.logFormat != "text" && cfg.logFormat != "json" {
		errs = append(errs, errors.New("-log-format must be text or json"))
	}
	switch flags.Arg(0) {
	case "":
	case "migrate":
		cfg.migrate = true
	default:
		errs = append(errs, errors.New("unknown command: "+flags.Arg(0)))
	}
	return cfg, errors.Join(errs...)
}
