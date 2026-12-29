package main

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"
)

const testDB = "DATABASE_URL=postgres://shop:s3cret@db/shop"

func TestFlagEnvironmentDefault(t *testing.T) {
	cfg, err := loadConfig([]string{"-grace", "5s", "migrate"}, []string{
		testDB, "SHOP_GRACE=7s", "SHOP_LOG_LEVEL=debug", "SHOP_LOG_FORMAT=", // empty is like missing
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.http.Grace != 5*time.Second {
		t.Errorf("grace = %v, want the 5s of the flag", cfg.http.Grace)
	}
	if cfg.logLevel != slog.LevelDebug {
		t.Errorf("log level = %v, want DEBUG from the environment", cfg.logLevel)
	}
	if cfg.logFormat != "text" || cfg.http.Addr != "localhost:8080" {
		t.Errorf("format %q, address %q, want the defaults", cfg.logFormat, cfg.http.Addr)
	}
	if cfg.command != "migrate" || cfg.databaseURL.reveal() != "postgres://shop:s3cret@db/shop" {
		t.Errorf("command %q, database %q", cfg.command, cfg.databaseURL.reveal())
	}
}

func TestBadConfig(t *testing.T) {
	tests := []struct {
		name string
		args []string
		env  []string
		want string
	}{
		{"no database", nil, nil, "DATABASE_URL is not set"},
		{"not a duration", nil, []string{testDB, "SHOP_GRACE=5 minutes"}, `SHOP_GRACE="5 minutes"`},
		{"no time at all", []string{"-request-timeout", "0"}, []string{testDB}, "-request-timeout"},
		{"no port", nil, []string{testDB, "SHOP_ADDR=localhost"}, "SHOP_ADDR"},
		{"slash after the origin", nil, []string{testDB, "SHOP_ORIGIN=https://shop.example/"}, "without a slash"},
		{"too few connections", []string{"-db-conns", "1"}, []string{testDB}, "-db-conns"},
		{"unknown format", []string{"-log-format", "xml"}, []string{testDB}, "-log-format"},
		{"half an administrator", nil, []string{testDB, "ADMIN_EMAIL=a@example.com"}, "belong together"},
		{"unknown command", []string{"migrat"}, []string{testDB}, "migrat"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadConfig(tt.args, tt.env)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want %q", err, tt.want)
			}
		})
	}

	_, err := loadConfig([]string{"-db-conns", "1"}, []string{"SHOP_GRACE=soon"})
	if n := strings.Count(err.Error(), "\n") + 1; n != 3 {
		t.Errorf("%d problems, want all 3 at once: %v", n, err)
	}
}

func TestPrintConfig(t *testing.T) {
	cfg, err := loadConfig([]string{"-grace", "5s"}, []string{testDB, "SHOP_ADRR=:80"})
	if err != nil {
		t.Fatal(err)
	}
	out := &bytes.Buffer{}
	if err := cfg.print(out); err != nil {
		t.Fatal(err)
	}
	table := strings.Join(strings.Fields(out.String()), " ")
	for _, want := range []string{"SHOP_GRACE 5s flag", "SHOP_DB_CONNS 10 default", "DATABASE_URL [set] environment"} {
		if !strings.Contains(table, want) {
			t.Errorf("%q is missing in:\n%s", want, out)
		}
	}
	if len(cfg.warnings) != 1 || !strings.Contains(cfg.warnings[0], "SHOP_ADRR") {
		t.Errorf("warnings = %q, want one about the typo", cfg.warnings)
	}
}
