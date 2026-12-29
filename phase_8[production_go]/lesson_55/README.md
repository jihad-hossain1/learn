# **Phase 8 — Production Go**

## **Lesson 55: Structured Logging**

Phase 8

Lesson 55 of 61 (Phase 8: 1 of 7)

Intermediate

Welcome to Phase 8. The shop works, it's tested, and `make check` watches over it. Now it's going to run on a server where you can't watch it.

A customer writes: **"My order failed at half past three."** You have no debugger there, and you can't repeat it. You only have what the program wrote down. In this lesson, we make sure that it's enough to answer, in one command, and that nothing is in there that shouldn't be.

| Node.js                            | Go |
| ---------------------------------- | --- |
| `console.log`                      | `fmt.Println`, only for small tools |
| `pino`, `winston`                  | `log/slog`, in the standard library |
| `pino-pretty`                      | `slog.NewTextHandler` |
| `logger.child({ requestId })`      | `logger.With("request_id", id)` |
| `AsyncLocalStorage`                | `context.Context`, passed on openly |

### **What you'll learn**

- Attributes instead of sentences, and JSON instead of text
- Levels: who should see what?
- Attributes that belong to a request, and appear in all of its lines
- One good line per request instead of five bad ones
- Keeping passwords and tokens out of the log
- **Project:** a log that answers the customer's question

## **1. Attributes, not sentences**

```go
log.Printf("user %s ordered %s for %d", user, order, total) // before
logger.Info("order placed", "user", user, "order", order, "total", total) // after
```

The first one is easy to read, and almost impossible to search. "All orders above 5000 taka" would need a regular expression. The second one has a **message that never changes**, and the details as **attributes**.

**`first/main.go`**

```go
package main

import (
	"errors"
	"log/slog"
	"os"
	"time"
)

type Credentials struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

func main() {
	text := slog.New(slog.NewTextHandler(os.Stdout, nil))
	json := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	for _, logger := range []*slog.Logger{text, json} {
		logger.Info("order placed", "order", "O-17", "user", "U-2", "total", 1700)
		logger.Error("payment failed", "order", "O-17", "error", errors.New("card expired"), "took", 1500*time.Millisecond)
		logger.Debug("nobody sees this")
		logger.Info("login", "request", Credentials{"karim@example.com", "karim's password"})
	}

	// A logger that adds the same attributes to every line.
	jobs := json.With("job", "invoices")
	jobs.Info("started")
	jobs.Warn("no email address", "user", "U-3")
}
```

```
time=2026-12-29T21:30:16.777+06:00 level=INFO msg="order placed" order=O-17 user=U-2 total=1700
time=2026-12-29T21:30:16.777+06:00 level=ERROR msg="payment failed" order=O-17 error="card expired" took=1.5s
time=2026-12-29T21:30:16.777+06:00 level=INFO msg=login request="{Email:karim@example.com Password:karim's password}"
{"time":"2026-12-29T21:30:16.777658367+06:00","level":"INFO","msg":"order placed","order":"O-17","user":"U-2","total":1700}
{"time":"2026-12-29T21:30:16.777662541+06:00","level":"ERROR","msg":"payment failed","order":"O-17","error":"card expired","took":1500000000}
{"time":"2026-12-29T21:30:16.77766613+06:00","level":"INFO","msg":"login","request":{"email":"karim@example.com","password":"karim's password"}}
{"time":"2026-12-29T21:30:16.777708736+06:00","level":"INFO","msg":"started","job":"invoices"}
{"time":"2026-12-29T21:30:16.777711292+06:00","level":"WARN","msg":"no email address","job":"invoices","user":"U-3"}
```

- **A logger** is what you call. **A handler** decides what becomes of it: text for people, JSON for machines
- **`With`** returns a new logger that adds the same attributes to every line

And there are two traps in these lines. Did you see them?

1. **`"took":1500000000`:** in JSON, a `time.Duration` is written in nanoseconds. Put the unit into the name: `took_ms`
2. **The password is in the log.** We come back to that

There's a third one. What if you forget a value?

```go
slog.Info("order placed", "order", "O-17", "user")
```

```
INFO order placed order=O-17 !BADKEY=user
```

It compiles. But `go vet` notices it: `call to slog.Info missing a final value`. In code that runs very often, use `logger.LogAttrs(ctx, level, msg, slog.String("user", id))`. It's longer, but it's faster, and the compiler checks the pairs.

## **2. Levels**

| Level | Meaning | Example |
| --- | --- | --- |
| `Debug` | Only interesting while searching for a problem | `/health` was called |
| `Info` | Normal life | An order, a wrong password, a 404 |
| `Warn` | Strange, but we could carry on | A retry was necessary |
| `Error` | **Somebody must do something** | The database doesn't answer |

The last line is the important one. If a customer types a wrong password, that's **not** an error of the server. If you log it as `Error`, there will be hundreds every day, and nobody will look at them any more. Then the database goes down.

The handler gets the lowest level that it should write. If that's a `*slog.LevelVar`, you can change it while the program is running:

```go
level := &slog.LevelVar{} // Info
logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
level.Set(slog.LevelDebug) // from now on, everything
```

## **3. Whose line is it?**

A hundred customers use the shop at the same time, so their lines are mixed. That's why we've had a request ID since Lesson 37. But we have to write `"id", requestID(r.Context())` in every single call, and sooner or later we'll forget it.

`slog` has a method with a context for each level: `logger.InfoContext(ctx, ...)`. The standard handlers ignore this context. But a handler is only an interface with four methods, so we can write one that looks into it:

```go
func (h contextHandler) Handle(ctx context.Context, r slog.Record) error {
	// take the attributes from ctx, add them to r, and pass r on
}
```

### **One line per request**

What did the shop write until now, if the database was gone? One line, "handler failed", with the error. And a second one, "request", with the URL and the status. Neither of them said who the customer was. To understand one request, you had to find both and put them together.

It's better to **collect** while the request is running, and to write **one** line at the end, with everything. Some call this a "canonical log line" or a "wide event".

There's one difficulty. The user is found **deep inside**, in `loggedIn`. The line is written **further outside**, by the middleware. A context only passes values inwards:

```
withRequestID → logRequests → recoverPanics → loggedIn → handler
      │              ↑                           │
      └── puts a pointer                         └── adds "user"
          into the context                           to the same pointer
```

So we put a **pointer** into the context. Everybody further inside can add something to it.

## **4. What must not be in a log**

Logs are copied, sent to other services, kept for months, and read by people who have no access to the database. So never log:

- **Passwords, tokens, cookies, `Authorization` headers,** and the address of the database (it contains a password)
- **Personal data,** such as email addresses. The user's ID is enough. Whoever may know more can look it up
- **Whole requests.** You don't know what's in there. That also goes for the part of a URL after the `?`

There are three lines of defence:

1. **Log only chosen fields,** never "the whole thing"
2. **`LogValue()`:** a type decides for itself what appears in the log. Then an accidental `"user", u` does no harm
3. **`ReplaceAttr`:** a function that sees every attribute and can replace values with certain names. It's a safety net with holes: it does **not** see the fields inside a struct. The `password` in Section 1 would slip through

## **5. Practical project — "My order failed"**

Continue with your shop from Lesson 54, or take the finished one (`_solution/` has the result):

```
cp -r _start/. .
go get github.com/jackc/pgx/v5@v5.9.2 golang.org/x/crypto@v0.47.0 golang.org/x/text@v0.41.0 github.com/pressly/goose/v3@v3.26.0
go get -tool golang.org/x/vuln/cmd/govulncheck@v1.7.0
go mod tidy
```

### **Step 1 — Let the linter find the old habits**

In `.golangci.yml`, enable `sloglint`, and add its settings:

```yaml
    sloglint:
      no-global: all # no slog.Info(...): use the logger that you were given
      context: scope # if there's a ctx, use InfoContext(ctx, ...)
      static-msg: true # the message is always the same, and the details are attributes
```

`make lint` now shows you what has to change. It's a to-do list.

### **Step 2 — Our own handler**

**`internal/logging/logging.go`**

```go
// Package logging builds our logger, and collects what belongs to a request.
package logging

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
)

// New returns a logger that writes "json" (for machines) or text (for people).
// It adds everything that Add has put into the context.
func New(w io.Writer, format string, level slog.Leveler) *slog.Logger {
	opts := &slog.HandlerOptions{Level: level, ReplaceAttr: redact}
	if format == "json" {
		return slog.New(contextHandler{slog.NewJSONHandler(w, opts)})
	}
	return slog.New(contextHandler{slog.NewTextHandler(w, opts)})
}

// redact is only a safety net: it sees the names of attributes, but not the
// fields inside a struct.
func redact(_ []string, a slog.Attr) slog.Attr {
	switch strings.ToLower(a.Key) {
	case "password", "token", "authorization", "cookie":
		return slog.String(a.Key, "[redacted]")
	}
	return a
}

// --- attributes in the context ---

type scopeKey struct{}

// scope is a pointer in the context. So a handler deep inside can add
// something that a middleware further outside will see.
type scope struct {
	mu    sync.Mutex
	attrs []slog.Attr
}

func scopeOf(ctx context.Context) *scope {
	s, _ := ctx.Value(scopeKey{}).(*scope)
	return s
}

func (s *scope) all() []slog.Attr {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.attrs)
}

// NewScope returns a context for one piece of work, such as a request or a
// job. It starts with the attributes that ctx already has.
func NewScope(ctx context.Context) context.Context {
	return context.WithValue(ctx, scopeKey{}, &scope{attrs: scopeOf(ctx).all()})
}

// Add adds attributes to all later lines of this scope. Without a scope,
// it does nothing.
func Add(ctx context.Context, attrs ...slog.Attr) {
	if s := scopeOf(ctx); s != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.attrs = append(s.attrs, attrs...)
	}
}

// contextHandler adds the attributes of the scope to every line.
type contextHandler struct{ slog.Handler }

func (h contextHandler) Handle(ctx context.Context, r slog.Record) error {
	if attrs := scopeOf(ctx).all(); len(attrs) > 0 {
		r = r.Clone() // slog asks for this before changing a record
		r.AddAttrs(attrs...)
	}
	return h.Handler.Handle(ctx, r)
}

// Without these two, logger.With(...) would return a handler that has
// forgotten the context.

func (h contextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return contextHandler{h.Handler.WithAttrs(attrs)}
}

func (h contextHandler) WithGroup(name string) slog.Handler {
	return contextHandler{h.Handler.WithGroup(name)}
}
```

**`WithAttrs` and `WithGroup` look superfluous.** `contextHandler` already has all four methods, because it embeds a `slog.Handler`. But the inherited `WithAttrs` returns the **inner** handler, without our wrapper. Then everything works, until somebody writes `logger.With("version", "1.2")`, and all request IDs silently disappear. This is the most common mistake in handlers.

**`internal/logging/logging_test.go`**

```go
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
```

**`testing/slogtest`** is a present from the standard library. It checks a handler against all rules in the documentation.

### **Step 3 — One line per request**

In **`internal/httpapi/middleware.go`**, `requestIDKey` and `requestID()` can go. `withRequestID` now begins the scope:

```go
		ctx := logging.NewScope(r.Context())
		logging.Add(ctx, slog.String("request_id", id))
		next.ServeHTTP(w, r.WithContext(ctx))
```

```go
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
```

The `recorder` gets a field `err`, and `Write` saves its error there. So we also see when a customer has hung up.

In **`errors.go`**, nothing is logged any more. `writeError` only adds what it knows. The end of the function:

```go
	default:
		apiErr = newError(http.StatusInternalServerError, "internal", "internal error")
	}
	// The client gets apiErr, and we get the details, in the line of this request.
	logging.Add(r.Context(), slog.String("code", apiErr.Code))
	if apiErr.Status >= 500 {
		logging.Add(r.Context(), slog.Any("error", err))
	}
	if err := writeJSON(w, apiErr.Status, apiErr); err != nil {
		logging.Add(r.Context(), slog.Any("send_error", err))
	}
}
```

So two global loggers have disappeared, the hidden dependency from Exercise 3 of Lesson 53. The third one was `log.Println` in `writeJSON`. Now it's simply `_, _ = w.Write(...)`, because the recorder keeps the error.

Then add what's worth knowing, at the place where it's known:

```go
// auth.go, in loggedIn, before calling next
logging.Add(r.Context(), slog.String("user", u.ID))

// orders.go, in handlePlaceOrder, after PlaceOrder
logging.Add(r.Context(), slog.String("order", o.ID), slog.Bool("created", created))
```

`recoverPanics` still writes its own line, because a stack is very long. But it uses `logger.ErrorContext(r.Context(), "panic", ...)`, and so it has the request ID, too.

### **Step 4 — Jobs that run later**

The order confirmation is sent when the request is already over. In **`lifecycle.go`**:

```go
// Go starts a job. It keeps the log attributes of ctx, such as the request ID,
// but it goes on when ctx ends.
func (b *Background) Go(ctx context.Context, name string, limit time.Duration, fn func(context.Context) error) {
	ctx = logging.NewScope(context.WithoutCancel(ctx))
	logging.Add(ctx, slog.String("job", name))
	b.wg.Go(func() {
		defer func() { // a panic here would kill the whole server
			if v := recover(); v != nil {
				b.logger.ErrorContext(ctx, "background panic", "value", v, "stack", string(debug.Stack()))
			}
		}()
		ctx, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		if err := fn(ctx); err != nil {
			b.logger.ErrorContext(ctx, "background job failed", "error", err)
			return
		}
		b.logger.InfoContext(ctx, "background job done")
	})
}
```

**`context.WithoutCancel`** (since Go 1.21) keeps the values of a context, but not its end. That's exactly what we need. With `r.Context()` itself, the job would be cancelled as soon as the customer has the answer. With `context.Background()`, we wouldn't know whose job it is.

Pass `r.Context()` in both calls of `s.bg.Go`.

### **Step 5 — Secrets**

```go
// internal/auth/auth.go

// LogValue keeps the email address out of the logs.
func (u User) LogValue() slog.Value {
	return slog.GroupValue(slog.String("id", u.ID), slog.String("role", u.Role))
}
```

```go
// internal/httpapi/auth.go

// LogValue is what slog prints instead of the struct.
func (c CredentialsRequest) LogValue() slog.Value { return slog.StringValue("[credentials]") }
```

### **Step 6 — Flags**

In **`cmd/shopapi/config.go`**, the fields `logFormat string` and `logLevel slog.Level`, and:

```go
	flags.StringVar(&cfg.logFormat, "log-format", "text", "text (for people) or json (for machines)")
	flags.TextVar(&cfg.logLevel, "log-level", slog.LevelInfo, "debug, info, warn or error")
```

**`TextVar`** works with every type that can read itself from text, and `slog.Level` can. Also check that the format is `text` or `json`. In **`main.go`**, the logger is now created after reading the configuration:

```go
	cfg, err := loadConfig(os.Args[1:], os.Getenv)
	if errors.Is(err, flag.ErrHelp) {
		return // the flag package has already printed the help
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "bad configuration:", err) // there's no logger yet
		os.Exit(2)
	}
	logger := logging.New(os.Stderr, cfg.logFormat, cfg.logLevel)
	slog.SetDefault(logger) // for other people's packages. Ours get it as a parameter
```

### **Step 7 — Tests**

A log that you need in an emergency should be tested **before** the emergency. To get the whole middleware in a test, move the `chain(...)` from `Run` into a method:

```go
// handler is everything that a request goes through.
func (s *Server) handler(cfg Config) http.Handler {
	return chain(s.Routes(),
		withRequestID,
		withTimeout(cfg.RequestTimeout), // outside the logger, or r.Pattern is lost (Lesson 37)
		logRequests(s.logger),
		recoverPanics(s.logger),
		cors(cfg.Origin),
	)
}
```

**`internal/httpapi/log_test.go`**

```go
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
```

And in **`shop_test.go`**, with the real login:

```go
// Logs are read by many people, and kept for a long time.
func TestLogKeepsSecrets(t *testing.T) {
	t.Parallel()
	store, users, _ := newRealShop(t, time.Now)
	log := &bytes.Buffer{}
	server := New(Deps{
		Products: store, Orders: store, Auth: users, Ping: store.Ping, Now: time.Now,
		Logger: logging.New(log, "json", slog.LevelDebug), // everything we have
	})
	h := server.handler(Config{RequestTimeout: 10 * time.Second})

	request(t, h, "POST", "/register", karimJSON)
	request(t, h, "POST", "/login", strings.Replace(karimJSON, "karim's", "wrong", 1))
	token := decode[LoginResponse](t, request(t, h, "POST", "/login", karimJSON)).Token
	request(t, h, "GET", "/me", "", "Authorization", "Bearer "+token)
	if err := server.bg.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{token, "karim's password", "wrong password", "karim@example.com"} {
		if token == "" || strings.Contains(log.String(), secret) {
			t.Errorf("%q is in the log", secret)
		}
	}
	if n := strings.Count(log.String(), `"msg":"request"`); n != 4 {
		t.Errorf("%d requests in the log, want 4", n)
	}
}
```

This test doesn't ask **how** we protect the password. It simply looks for it. So it also finds the mistake that somebody will make next year.

In `http_test.go` and `lifecycle_test.go`, create the loggers with `logging.New(log, "text", slog.LevelInfo)`. `TestRequestID` now looks for the ID in the log. In the `Makefile`, add `./internal/logging` to `SERVICES`. Then: `make check`.

### **Half past three**

```
go build -o bin/shopapi ./cmd/shopapi
bin/shopapi -log-format json 2> shop.log
```

Karim orders two mice, and then two more, but there's only one left. The customer sees this:

```
HTTP/1.1 409 Conflict
X-Request-Id: 7OZVLH6MXQNHSVU2MXLHJIWHUC

{"error":"not enough in stock","code":"not_enough_stock","fields":{"items[0].quantity":"only 1 in stock"}}
```

And we see this (one line, I've only wrapped it):

```
{"time":"2026-12-29T21:32:19.199792574+06:00","level":"INFO","msg":"request","method":"POST","path":"/orders",
 "route":"POST /orders","status":409,"bytes":107,"took_ms":1.076,"request_id":"7OZVLH6MXQNHSVU2MXLHJIWHUC",
 "user":"4AFGC4RMSTLAO2YUFDSPBYM4X4","code":"not_enough_stock"}
```

**`jq`** is a small program that searches in JSON (`sudo dnf install jq`):

```bash
# What happened to this customer?
jq -c 'select(.user == "4AFGC4RMSTLAO2YUFDSPBYM4X4") | {time, route, status, code}' shop.log

# Everything about one request, including its jobs
jq -c 'select(.request_id == "S3EVYMA2IO5KXRVKTAXD42KOWU")' shop.log

# What must we take care of?
jq -c 'select(.level == "ERROR")' shop.log

# Which problems do customers have, and how often?
jq -r 'select(.msg == "request") | .code // "ok"' shop.log | sort | uniq -c

# What's slow?
jq -r 'select(.took_ms > 100) | "\(.took_ms) \(.route)"' shop.log | sort -rn
```

The last one gave me:

```
365.866 POST /login
362.425 POST /register
339.413 POST /login
```

That's `bcrypt`, and it's meant to be slow. Everything else took less than 5 ms.

I also renamed the table `products` while the shop was running. The customer got `"internal error"`, and the log had one line with everything:

```
{"time":"2026-12-29T21:32:19.387300069+06:00","level":"ERROR","msg":"request","method":"GET","path":"/products",
 "route":"GET /products","status":500,"bytes":45,"took_ms":0.382,"request_id":"WE4YPNP4CHB7NVV3QGV66YT7MC",
 "code":"internal","error":"ERROR: relation \"products\" does not exist (SQLSTATE 42P01)"}
```

### **What did we practice?**

- **`code` is worth its weight in gold.** We introduced it in Lesson 36 for the clients. Now it also answers which problems customers have
- **The customer can help.** The ID is in the header `X-Request-ID`. A good web page shows it: "Please tell us this number"
- **The real log had a mistake that I hadn't seen:** `"grace":20000000000`. The trap from Section 1, in our own code. That's why it now says `cfg.Grace.String()`. Look at your log at least once
- **`Add` does nothing without a scope.** So a handler also works in a test without middleware. The price: if you forget `withRequestID`, the error disappears. `TestLogOfOurFault` watches over that

## **6. Where does the log go?**

**To `stderr`, and nowhere else.** No files, no rotation, no log server in your program. Whoever starts the program decides: `podman logs`, systemd, or a cloud service collect the output anyway. That way, the program doesn't need to know where it runs.

**And how much?** Every line costs money and time. Per request, one line is a good amount. If you have thousands of requests per second, keep all errors, and only a part of the successful ones.

**Logs aren't everything.** "What happened to **this** request?" is a question for the log. "How many requests per second, and how many fail?" is a question for metrics (Lesson 57).

## **7. Common mistakes**

| Mistake                                            | Fix |
| -------------------------------------------------- | --- |
| `logger.Info(fmt.Sprintf("user %s ...", id))`      | A fixed message, and attributes |
| `userId`, `user_id` and `uid` in the same log      | One name for one thing |
| `"took": 1500000000`                               | `took_ms` |
| `Error` for wrong passwords                        | `Info`. `Error` means: somebody must act |
| Log the error **and** return it                    | One of the two, or you'll see it five times |
| `slog.Info` deep inside a package                  | Pass the logger in |
| `logger.Info` where there's a `ctx`                | `logger.InfoContext(ctx, ...)` |
| An embedded handler without its own `WithAttrs`    | Wrap the result again, and use `slogtest` |
| `"request", req`                                   | Chosen fields, and `LogValue` |
| `logger.Error("...")` and then the program goes on as if nothing had happened | Handle the error |
| `log.Fatal` in a handler                           | It ends the whole program, without any `defer` |

## **8. Practice exercises**

### **Exercise 1 — Read the log**

Start the shop with `-log-format json`, and use it for a while. Then answer with `jq`: which customer has placed the most orders? How many percent of the requests failed? Which one was the slowest without a login?

### **Exercise 2 — Failed logins**

Somebody tries a thousand passwords for one account. What do you see in the log? What would you need, and what must you **not** log? Think about it: many people accidentally type their password into the email field.

### **Exercise 3 — Debug without a restart**

With the signal `SIGUSR1`, the shop should switch between `info` and `debug` (`slog.LevelVar`, `signal.Notify`). Test it with `kill -USR1`, and look at `/health` in the log.

### **Exercise 4 — Which version?**

Every line should contain the version of the program. `debug.ReadBuildInfo()` knows the Git commit. Where do you add it so that it's really in **every** line, including those of the jobs?

### **Exercise 5 — Slow requests**

Requests that take longer than one second should be a `Warn`. Except `/login`? Decide, and write a test with `synctest`.

### **Exercise 6 — Find the problems**

```go
func (s *Server) handlePay(w http.ResponseWriter, r *http.Request) error {
	req, err := readJSON[PaymentRequest](w, r)
	slog.Info("payment " + r.URL.String(), "headers", r.Header, "request", req)
	if err != nil {
		slog.Error("bad request", err)
		return err
	}
	start := time.Now()
	if err := s.bank.Pay(r.Context(), req.Card, req.Amount); err != nil {
		slog.Error("payment failed", "err", err, "card", req.Card)
		return fmt.Errorf("pay: %w", err)
	}
	slog.Info("paid", "took", time.Since(start), "amount")
	return nil
}
```

There are at least seven. Which one would get you into real trouble?

### **Bonus — Only a sample**

Write a handler that passes on all `Warn` and `Error` lines, but only every tenth `Info` line. What happens to the jobs of a request whose line was dropped? How could you decide **per request** instead? Does it pass `slogtest`? Should it?

## **Phase 8 progress**

**Production Go**

# **1/7**

- 55\. Structured Logging ✅
- 56\. Configuration & Secrets
- 57\. Observability
- 58\. Profiling
- 59\. Containerizing
- 60\. CI/CD
- 61\. Resilience & Security + Phase 8 capstone

Next lesson — **Lesson 56: Configuration & Secrets**: the shop reads its settings partly from flags and partly from the environment, and its passwords are visible to anybody who asks the operating system in the right way. You'll put that in order, so that the same program runs on your laptop, in a test and on a server.
