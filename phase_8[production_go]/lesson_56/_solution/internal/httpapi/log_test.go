package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"example.com/shop/internal/logging"
	"example.com/shop/internal/shop"
)

// withLog puts the whole middleware around the shop, and returns its log.
func withLog(ts *testShop, level slog.Level) *bytes.Buffer {
	log := &bytes.Buffer{}
	ts.logger = logging.New(log, "json", level)
	ts.bg = &Background{logger: ts.logger}
	ts.routes = ts.handler(Config{RequestTimeout: 10 * time.Second})
	return log
}

// logLines decodes the log.
func logLines(t *testing.T, log *bytes.Buffer) []map[string]any {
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

// checkLine fails unless the line has at least these attributes.
func checkLine(t *testing.T, line, want map[string]any) {
	t.Helper()
	for key, value := range want {
		if line[key] != value {
			t.Errorf("%s = %v, want %v, in %v", key, line[key], value, line)
		}
	}
}

// "My order failed at half past three."
func TestLogOfFailedOrder(t *testing.T) {
	ts := newShop()
	ts.orders.err = &shop.StockError{Lines: map[int]string{0: "only 1 in stock"}}
	log := withLog(ts, slog.LevelInfo)
	ts.as(t, "karim", "POST", "/orders", orderJSON, "X-Request-ID", "req-1")

	all := logLines(t, log)
	if len(all) != 1 {
		t.Fatalf("%d lines, want one per request: %v", len(all), all)
	}
	checkLine(t, all[0], map[string]any{
		"level": "INFO", "request_id": "req-1", "user": "U-2",
		"route": "POST /orders", "status": 409.0, "code": "not_enough_stock",
	})
}

func TestLogOfOurFault(t *testing.T) {
	ts := newShop()
	ts.products.err = errors.New("connection refused")
	log := withLog(ts, slog.LevelInfo)
	ts.as(t, "", "GET", "/products", "")

	all := logLines(t, log)
	if len(all) != 1 {
		t.Fatalf("%d lines, want one per request: %v", len(all), all)
	}
	checkLine(t, all[0], map[string]any{
		"level": "ERROR", "status": 500.0, "code": "internal", "error": "connection refused",
	})
}

// The job runs later, but we can still see which request it belongs to.
func TestLogOfJob(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ts := newShop()
		log := withLog(ts, slog.LevelInfo)
		ts.as(t, "karim", "POST", "/orders", orderJSON, "X-Request-ID", "req-1")
		if err := ts.bg.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		all := logLines(t, log)
		if len(all) != 2 {
			t.Fatalf("log = %v, want the request and the job", all)
		}
		checkLine(t, all[0], map[string]any{"msg": "request", "order": "O-2", "created": true, "job": nil})
		checkLine(t, all[1], map[string]any{
			"msg": "background job done", "job": "order confirmation",
			"request_id": "req-1", "user": "U-2", "order": "O-2",
		})
	})
}

func TestLogLevelOfHealth(t *testing.T) {
	for level, want := range map[slog.Level]int{slog.LevelInfo: 1, slog.LevelDebug: 2} {
		ts := newShop() // not ready yet
		log := withLog(ts, level)
		ts.as(t, "", "GET", "/health", "") // boring
		ts.as(t, "", "GET", "/ready", "")  // 503: not boring
		if got := len(logLines(t, log)); got != want {
			t.Errorf("%v: %d lines, want %d", level, got, want)
		}
	}
}

// brokenWriter is a client that has hung up.
type brokenWriter struct{ http.ResponseWriter }

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

func TestLogOfLostClient(t *testing.T) {
	ts := newShop()
	log := withLog(ts, slog.LevelInfo)
	hangUp := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ts.routes.ServeHTTP(brokenWriter{w}, r)
	})
	request(t, hangUp, "GET", "/products", "")
	checkLine(t, logLines(t, log)[0], map[string]any{"status": 200.0, "send_error": "broken pipe"})
}
