package httpapi

import (
	"crypto/rand"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"runtime/debug"
	"slices"
	"time"

	"example.com/shop/internal/logging"
)

// Middleware takes a handler and returns a new one that does something extra.
type Middleware func(http.Handler) http.Handler

// chain wraps h. The FIRST middleware is the outermost: it sees the request
// first and the response last.
func chain(h http.Handler, middlewares ...Middleware) http.Handler {
	for _, m := range slices.Backward(middlewares) {
		h = m(h)
	}
	return h
}

// --- request ID ---

var validRequestID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// withRequestID gives every request an ID, and sends it back in a header.
// From here on, the ID is in every line that's logged with this context.
func withRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-ID")
		if !validRequestID.MatchString(id) { // missing, or not safe to log
			id = rand.Text()
		}
		w.Header().Set("X-Request-ID", id)
		ctx := logging.NewScope(r.Context())
		logging.Add(ctx, slog.String("request_id", id))
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// --- logging ---

// recorder is a ResponseWriter that remembers what was sent.
type recorder struct {
	http.ResponseWriter
	status int // 0 = nothing sent yet
	bytes  int
	err    error // from sending the answer
}

// record reuses an existing recorder instead of wrapping it again.
func record(w http.ResponseWriter) *recorder {
	if rec, ok := w.(*recorder); ok {
		return rec
	}
	return &recorder{ResponseWriter: w}
}

func (rec *recorder) WriteHeader(status int) {
	if rec.status == 0 {
		rec.status = status
	}
	rec.ResponseWriter.WriteHeader(status)
}

func (rec *recorder) Write(b []byte) (int, error) {
	if rec.status == 0 {
		rec.status = http.StatusOK // the same rule as net/http
	}
	n, err := rec.ResponseWriter.Write(b)
	rec.bytes += n
	if err != nil {
		rec.err = err
	}
	return n, err
}

// Unwrap lets http.ResponseController reach the original writer (Flush, ...).
func (rec *recorder) Unwrap() http.ResponseWriter { return rec.ResponseWriter }

// logRequests writes ONE line per request, after it's finished. Everything
// that the handlers have put into the scope is in it.
func logRequests(logger *slog.Logger) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			rec := record(w)
			defer func() { // deferred, so that it also runs after a panic
				if rec.err != nil {
					logging.Add(r.Context(), slog.Any("send_error", rec.err)) // the client has probably gone
				}
				logger.LogAttrs(r.Context(), requestLevel(r.Pattern, rec.status), "request",
					slog.String("method", r.Method),
					slog.String("path", r.URL.Path), // without the query: it may contain anything
					slog.String("route", r.Pattern), // filled in by the ServeMux
					slog.Int("status", rec.status),
					slog.Int("bytes", rec.bytes),
					slog.Float64("took_ms", float64(time.Since(start).Microseconds())/1000),
				)
			}()
			next.ServeHTTP(rec, r)
		})
	}
}

// requestLevel decides who should see this request.
func requestLevel(route string, status int) slog.Level {
	switch {
	case status >= 500:
		return slog.LevelError // our fault: somebody must look at it
	case status < 400 && (route == "GET /health" || route == "GET /ready"):
		return slog.LevelDebug // every few seconds, and always the same
	}
	return slog.LevelInfo // a 404 or a wrong password is everyday life
}

// --- panic recovery ---

// recoverPanics turns a panic into a logged 500 in our JSON format.
func recoverPanics(logger *slog.Logger) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rec := record(w)
			defer func() {
				v := recover()
				if v == nil {
					return
				}
				if err, ok := v.(error); ok && errors.Is(err, http.ErrAbortHandler) {
					panic(v) // a handler's way of saying "drop this connection"
				}
				logger.ErrorContext(r.Context(), "panic", "value", v, "stack", string(debug.Stack()))
				if rec.status != 0 {
					panic(http.ErrAbortHandler) // half a response was sent: too late for a 500
				}
				writeError(rec, r, newError(http.StatusInternalServerError, "internal", "internal error"))
			}()
			next.ServeHTTP(rec, r)
		})
	}
}

// --- CORS ---

// cors lets web pages from the allowed origins call this API.
func cors(allowed ...string) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Add("Vary", "Origin") // the answer depends on this header
			origin := r.Header.Get("Origin")
			if !slices.Contains(allowed, origin) {
				next.ServeHTTP(w, r) // no CORS headers: the browser blocks the page
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Expose-Headers", "Location, X-Request-ID")

			if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
				// A preflight: the browser asks for permission first.
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE")
				w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Idempotency-Key")
				w.Header().Set("Access-Control-Max-Age", "600") // ask again after 10 minutes
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
