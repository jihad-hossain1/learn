package logging

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/slogtest"
)

// lines decodes a JSON log.
func lines(t *testing.T, log *bytes.Buffer) []map[string]any {
	t.Helper()
	var all []map[string]any
	for dec := json.NewDecoder(log); dec.More(); {
		var line map[string]any
		if err := dec.Decode(&line); err != nil {
			t.Fatal(err)
		}
		all = append(all, line)
	}
	return all
}

// The standard library knows what every handler must do, and checks it.
func TestHandlerRules(t *testing.T) {
	log := &bytes.Buffer{}
	h := New(log, "json", slog.LevelInfo).Handler()
	if err := slogtest.TestHandler(h, func() []map[string]any { return lines(t, log) }); err != nil {
		t.Error(err)
	}
}

func TestScope(t *testing.T) {
	log := &bytes.Buffer{}
	logger := New(log, "json", slog.LevelInfo).With("version", "1.2") // With must not lose the context

	request := NewScope(t.Context())
	inner, cancel := context.WithCancel(request) // as a middleware would do it
	defer cancel()
	Add(inner, slog.String("user", "U-1")) // deep inside ...
	job := NewScope(request)
	Add(job, slog.String("job", "email"))

	logger.InfoContext(request, "outside") // ... and visible further outside
	logger.InfoContext(job, "job")
	logger.InfoContext(t.Context(), "somebody else")

	got := lines(t, log)
	for i, want := range []struct{ user, job any }{{"U-1", nil}, {"U-1", "email"}, {nil, nil}} {
		if got[i]["user"] != want.user || got[i]["job"] != want.job || got[i]["version"] != "1.2" {
			t.Errorf("line %d = %v, want %v", i, got[i], want)
		}
	}
}

func TestAddWithoutScope(t *testing.T) {
	Add(t.Context(), slog.String("user", "U-1")) // must not panic
}

func TestAddAtOnce(t *testing.T) { // for the race detector
	logger := New(&bytes.Buffer{}, "text", slog.LevelInfo)
	ctx := NewScope(t.Context())
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			Add(ctx, slog.Int("n", 1))
			logger.InfoContext(ctx, "hello")
		})
	}
	wg.Wait()
}

func TestRedact(t *testing.T) {
	for _, format := range []string{"json", "text"} {
		log := &bytes.Buffer{}
		New(log, format, slog.LevelInfo).Info("login", "Password", "s3cret", "token", "s3cret", "user", "U-1")
		if strings.Contains(log.String(), "s3cret") || !strings.Contains(log.String(), "U-1") {
			t.Errorf("%s: %s", format, log)
		}
	}
}

func TestLevel(t *testing.T) {
	log, level := &bytes.Buffer{}, &slog.LevelVar{} // Info is the zero value
	logger := New(log, "text", level)
	logger.Debug("one")
	level.Set(slog.LevelDebug) // while the program is running
	logger.Debug("two")
	if strings.Contains(log.String(), "one") || !strings.Contains(log.String(), "two") {
		t.Errorf("log = %s", log)
	}
}
