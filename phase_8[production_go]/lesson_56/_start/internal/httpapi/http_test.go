package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"example.com/shop/internal/auth"
	"example.com/shop/internal/logging"
	"example.com/shop/internal/shop"
)

// request calls h like a client would. headers are pairs: name, value, ...
func request(t testing.TB, h http.Handler, method, url, body string, headers ...string) *http.Response {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Result() // what the client really gets
}

// checkError fails unless the answer is an error in our format.
func checkError(t *testing.T, resp *http.Response, status int, code string) {
	t.Helper()
	if got := resp.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	var body APIError
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("status %d, and the body isn't JSON: %v", resp.StatusCode, err)
	}
	if resp.StatusCode != status || body.Code != code {
		t.Errorf("got %d %q, want %d %q", resp.StatusCode, body.Code, status, code)
	}
}

// --- routes ---

func TestProtectedRoutes(t *testing.T) {
	routes := (&Server{}).Routes() // no database: nobody should get that far
	for _, route := range []string{
		"POST /logout", "GET /me",
		"POST /products", "PUT /products/X", "PATCH /products/X", "DELETE /products/X",
		"POST /orders", "GET /orders", "GET /orders/X",
		"POST /orders/X/cancel", "POST /orders/X/ship",
	} {
		t.Run(route, func(t *testing.T) {
			method, url, _ := strings.Cut(route, " ")
			checkError(t, request(t, routes, method, url, ""), 401, "login_required")
			checkError(t, request(t, routes, method, url, "", "Authorization", "Basic abc"), 401, "login_required")
		})
	}
}

func TestUnknownRoutes(t *testing.T) {
	routes := (&Server{}).Routes()
	checkError(t, request(t, routes, "GET", "/nope", ""), 404, "no_such_route")

	resp := request(t, routes, "DELETE", "/products", "")
	checkError(t, resp, 405, "method_not_allowed")
	if got, want := resp.Header.Get("Allow"), "GET, HEAD, POST"; got != want {
		t.Errorf("Allow = %q, want %q", got, want)
	}
}

// --- reading JSON ---

func TestReadJSON(t *testing.T) {
	type input struct {
		Name string `json:"name"`
		Age  int    `json:"age"`
	}
	echo := handler(func(w http.ResponseWriter, r *http.Request) error {
		in, err := readJSON[input](w, r)
		if err != nil {
			return err
		}
		return writeJSON(w, http.StatusOK, in)
	})
	tests := []struct {
		name   string
		body   string
		status int
		code   string
	}{
		{"empty", ` `, 400, "invalid_json"},
		{"broken", `{"name": }`, 400, "invalid_json"},
		{"cut off", `{"name": "Ra`, 400, "invalid_json"},
		{"two objects", `{"name":"a"} {"name":"b"}`, 400, "invalid_json"},
		{"a list", `[1, 2]`, 400, "invalid_json"},
		{"wrong type", `{"age": "old"}`, 422, "invalid_fields"},
		{"unknown field", `{"nmae": "Rahim"}`, 422, "invalid_fields"},
		{"too large", `{"name": "` + strings.Repeat("x", maxBody) + `"}`, 413, "too_large"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checkError(t, request(t, echo, "POST", "/", tt.body), tt.status, tt.code)
		})
	}

	t.Run("valid", func(t *testing.T) {
		resp := request(t, echo, "POST", "/", `{"name":"Rahim","age":30}`)
		var got input
		if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		if want := (input{"Rahim", 30}); resp.StatusCode != 200 || got != want {
			t.Errorf("got %d %+v, want 200 %+v", resp.StatusCode, got, want)
		}
	})
	t.Run("wrong content type", func(t *testing.T) {
		resp := request(t, echo, "POST", "/", `{}`, "Content-Type", "text/plain")
		checkError(t, resp, 415, "unsupported_media_type")
	})
}

// --- errors ---

func TestWriteError(t *testing.T) {
	tests := []struct {
		err    error
		status int
		code   string
	}{
		{shop.ErrNotFound, 404, "not_found"},
		{shop.ErrExists, 409, "already_exists"},
		{auth.ErrBadLogin, 401, "bad_login"},
		{&shop.StockError{Lines: map[int]string{0: "only 1 in stock"}}, 409, "not_enough_stock"},
		{context.DeadlineExceeded, 503, "timeout"},
		{errors.New("password of the database is 1234"), 500, "internal"},
	}
	for _, tt := range tests {
		t.Run(tt.code, func(t *testing.T) {
			h := handler(func(http.ResponseWriter, *http.Request) error { return tt.err })
			resp := request(t, h, "GET", "/", "")
			checkError(t, resp, tt.status, tt.code)
		})
	}
}

func TestInternalErrorsStayInternal(t *testing.T) {
	h := handler(func(http.ResponseWriter, *http.Request) error { return errors.New("secret detail") })
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if strings.Contains(rec.Body.String(), "secret") {
		t.Errorf("the client can read: %s", rec.Body)
	}
}

// --- middleware ---

func TestRequestID(t *testing.T) {
	log := &bytes.Buffer{}
	logger := logging.New(log, "text", slog.LevelInfo)
	h := withRequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		logger.InfoContext(r.Context(), "hello")
	}))
	tests := []struct {
		name, sent string
		keep       bool
	}{
		{"good", "abc-123", true},
		{"missing", "", false},
		{"with a line break", "abc\nlevel=ERROR", false},
		{"too long", strings.Repeat("a", 65), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			log.Reset()
			got := request(t, h, "GET", "/", "", "X-Request-ID", tt.sent).Header.Get("X-Request-ID")
			if got == "" || !strings.Contains(log.String(), "request_id="+got+"\n") {
				t.Errorf("header %q isn't in the log: %s", got, log)
			}
			if (got == tt.sent) != tt.keep {
				t.Errorf("sent %q, got %q, want it kept: %t", tt.sent, got, tt.keep)
			}
		})
	}
}

func TestPanicBecomes500(t *testing.T) {
	log := &bytes.Buffer{}
	logger := logging.New(log, "text", slog.LevelInfo)
	h := chain(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("oh no") }),
		withRequestID, logRequests(logger), recoverPanics(logger))

	checkError(t, request(t, h, "GET", "/", "", "X-Request-ID", "req-1"), 500, "internal")
	for _, want := range []string{"oh no", "request_id=req-1", "status=500"} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("%q isn't in the log: %s", want, log)
		}
	}
}

func TestCORS(t *testing.T) {
	const shop = "https://shop.example"
	h := cors(shop)((&Server{}).Routes())

	t.Run("unknown origin", func(t *testing.T) {
		resp := request(t, h, "GET", "/health", "", "Origin", "https://evil.example")
		if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "" {
			t.Errorf("Allow-Origin = %q, want nothing", got)
		}
	})
	t.Run("the browser asks before an order", func(t *testing.T) {
		resp := request(t, h, "OPTIONS", "/orders", "",
			"Origin", shop, "Access-Control-Request-Method", "POST")
		if resp.StatusCode != http.StatusNoContent {
			t.Errorf("status = %d, want 204", resp.StatusCode)
		}
		if got := resp.Header.Get("Access-Control-Allow-Origin"); got != shop {
			t.Errorf("Allow-Origin = %q, want %q", got, shop)
		}
		allowed := resp.Header.Get("Access-Control-Allow-Headers")
		for _, name := range []string{"Authorization", "Content-Type", "Idempotency-Key"} {
			if !strings.Contains(allowed, name) {
				t.Errorf("header %s isn't allowed, only: %s", name, allowed)
			}
		}
	})
}

func TestTimeoutReachesHandler(t *testing.T) {
	h := withTimeout(20 * time.Millisecond)(handler(func(w http.ResponseWriter, r *http.Request) error {
		return pause(r.Context(), time.Minute)
	}))
	checkError(t, request(t, h, "GET", "/", ""), 503, "timeout")
}
