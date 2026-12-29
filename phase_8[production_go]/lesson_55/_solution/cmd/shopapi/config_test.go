package main

import (
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestLoadConfig(t *testing.T) {
	env := map[string]string{"DATABASE_URL": "postgres://shop"}
	getenv := func(name string) string { return env[name] }

	cfg, err := loadConfig([]string{"-grace", "5s", "-log-level", "debug", "migrate"}, getenv)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.databaseURL != "postgres://shop" || cfg.http.Grace != 5*time.Second || !cfg.migrate {
		t.Errorf("cfg = %+v", cfg)
	}
	if cfg.logLevel != slog.LevelDebug || cfg.logFormat != "text" {
		t.Errorf("log: %v, %s", cfg.logLevel, cfg.logFormat)
	}
	if cfg.http.Addr != "localhost:8080" {
		t.Errorf("default address = %q", cfg.http.Addr)
	}

	env = nil
	_, err = loadConfig([]string{"-db-conns", "1", "-log-format", "xml", "migrat"}, getenv)
	if err == nil {
		t.Fatal("no error for a broken configuration")
	}
	for _, want := range []string{"DATABASE_URL", "-db-conns", "-log-format", "migrat"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q is missing in: %v", want, err)
		}
	}
}
