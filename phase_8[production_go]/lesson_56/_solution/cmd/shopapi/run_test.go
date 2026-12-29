//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"example.com/shop/internal/pgtest"
	"example.com/shop/internal/postgres"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

// testConfig is a complete configuration, with a database of its own.
func testConfig(t *testing.T) config {
	t.Helper()
	cfg, err := loadConfig([]string{"-addr", "localhost:0"}, []string{
		"DATABASE_URL=" + pgtest.URL(t), "ADMIN_EMAIL=admin@example.com", "ADMIN_PASSWORD=admin long password",
	})
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// start runs the whole program. stop is what Ctrl+C does. It also checks that
// no secret was logged.
func start(t *testing.T, cfg config) (url string, stop func() error) {
	t.Helper()
	logs, w := io.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	go func() {
		result <- run(ctx, cfg, slog.New(slog.NewJSONHandler(w, nil)))
		_ = w.Close()
	}()
	urls, read := make(chan string, 1), make(chan struct{})
	all := &bytes.Buffer{} // the log once more, as text
	go func() {            // reads until the end, or the program would block when logging
		defer close(read)
		for dec := json.NewDecoder(io.TeeReader(logs, all)); ; {
			var line struct{ Msg, URL string }
			if dec.Decode(&line) != nil {
				return
			}
			if line.Msg == "listening" {
				urls <- line.URL
			}
		}
	}()
	stop = func() error {
		cancel()
		err := <-result
		<-read
		for _, s := range []secret{cfg.databaseURL, cfg.adminPassword} {
			if strings.Contains(all.String(), s.reveal()) {
				t.Errorf("%q is in the log", s.reveal())
			}
		}
		return err
	}
	select {
	case url = <-urls:
		return url, stop
	case err := <-result:
		t.Fatalf("the program stopped: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("the program doesn't start")
	}
	return "", nil
}

func TestProgram(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	for range 2 { // the second start finds the administrator of the first one
		url, stop := start(t, cfg)
		resp, err := http.Get(url + "/ready")
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != 200 || resp.Header.Get("X-Request-ID") == "" {
			t.Errorf("GET /ready = %d, %v", resp.StatusCode, resp.Header)
		}

		login := `{"email":"admin@example.com","password":"admin long password"}`
		resp, err = http.Post(url+"/login", "application/json", strings.NewReader(login))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Errorf("the administrator can't log in: %d", resp.StatusCode)
		}
		if err := stop(); err != nil {
			t.Errorf("run() = %v, want a clean stop", err)
		}
	}
}

func TestProgramMigrates(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	pool, err := postgres.Open(t.Context(), cfg.databaseURL.reveal(), 2)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	migrator, err := postgres.NewMigrator(pool)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.DownTo(t.Context(), 0); err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.DiscardHandler)
	if err := run(t.Context(), cfg, logger); err == nil || !strings.Contains(err.Error(), "out of date") {
		t.Fatalf("run() = %v, want: out of date", err)
	}
	cfg.command = "migrate"
	if err := run(t.Context(), cfg, logger); err != nil {
		t.Fatal(err)
	}
	cfg.command = ""
	_, stop := start(t, cfg)
	if err := stop(); err != nil {
		t.Error(err)
	}
}
