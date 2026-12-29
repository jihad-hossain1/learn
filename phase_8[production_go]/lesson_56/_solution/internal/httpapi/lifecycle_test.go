package httpapi

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"example.com/shop/internal/logging"
)

// newBackground returns a Background and the log it writes.
func newBackground() (*Background, *bytes.Buffer) {
	log := &bytes.Buffer{}
	return &Background{logger: logging.New(log, "text", slog.LevelInfo)}, log
}

func TestBackgroundStopsSlowJobs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bg, log := newBackground()
		start := time.Now()
		bg.Go(t.Context(), "email", 10*time.Second, func(ctx context.Context) error {
			return pause(ctx, time.Hour)
		})
		if err := bg.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(start); took != 10*time.Second {
			t.Errorf("the job was stopped after %v, want 10s", took)
		}
		if !strings.Contains(log.String(), "background job failed") {
			t.Errorf("the failure isn't in the log: %s", log)
		}
	})
}

func TestBackgroundSurvivesPanic(t *testing.T) {
	bg, log := newBackground()
	bg.Go(t.Context(), "bad job", time.Second, func(context.Context) error { panic("oh no") })
	if err := bg.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "oh no") {
		t.Errorf("the panic isn't in the log: %s", log)
	}
}

func TestBackgroundWaitGivesUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bg, _ := newBackground()
		bg.Go(t.Context(), "long job", time.Minute, func(ctx context.Context) error {
			return pause(ctx, 30*time.Second)
		})
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := bg.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Wait() = %v, want DeadlineExceeded", err)
		}
		// synctest wants every goroutine to end, so let the job finish.
		if err := bg.Wait(t.Context()); err != nil {
			t.Error(err)
		}
	})
}
