# **Phase 5 — HTTP / REST API**

## **Lesson 37: Middleware**

Phase 5

Lesson 37 of 40 (Phase 5: 4 of 7)

Intermediate → Advanced

Some things have to happen for **every** request: log it, give it an ID, survive a panic, check who's calling. You could copy that code into each handler and forget it in the tenth one. Or you write it once, **around** all of them.

That's middleware. In Go it needs no framework and no special API, only two things you already know: the `http.Handler` interface and closures. You've written one already: `jsonErrors` in Lesson 36.

Node.js comparison:

| Express                                        | Go                                                 |
| ---------------------------------------------- | -------------------------------------------------- |
| `(req, res, next) => { ...; next() }`          | A function that takes a `Handler` and returns a `Handler` |
| `next()`                                       | `next.ServeHTTP(w, r)`                             |
| Not calling `next()`                           | `return` without calling `next.ServeHTTP`          |
| `app.use(a, b, c)`                             | `chain(h, a, b, c)`                                |
| `app.delete("/x", requireAdmin, fn)`           | `mux.Handle("DELETE /x", requireAdmin(fn))`        |
| `req.user = user`                              | A value in the request's `context`                 |
| `res.on("finish", ...)`                        | Code **after** `next.ServeHTTP` returns            |
| `morgan`, `cors`, `express-request-id`         | About 20 lines each, written below                 |

### **What you'll learn**

- The middleware pattern, and code before and after the handler
- Chaining, and why the order matters
- Middleware for all routes, or for some
- Remembering the status code by wrapping `ResponseWriter`
- Request IDs, logging, panic recovery and CORS
- What CORS does, and what it doesn't
- **Project:** all four around Lesson 36's API

## **1. The pattern**

A middleware takes a handler and returns a **new** handler that wraps it:

```go
type Middleware func(http.Handler) http.Handler

// trace shows when a middleware runs.
func trace(name string) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Println("→", name) // before the handler
			next.ServeHTTP(w, r)
			fmt.Println("←", name) // after it
		})
	}
}
```

Three functions inside each other look strange at first. Read them from the outside in:

1. `trace(name)` receives the **settings** once
2. `func(next)` receives the **handler to wrap**, once, at startup
3. `func(w, r)` runs for **every request**

This `try` helper is Lesson 35's, with headers instead of a body:

```go
func try(h http.Handler, method, target string, headers ...string) {
	req := httptest.NewRequest(method, target, nil)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	fmt.Printf("%s %s → %d %s\n", method, target, rec.Code, strings.TrimSpace(rec.Body.String()))
}

hello := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	fmt.Println("  handler")
	fmt.Fprintln(w, "hello")
})
try(trace("logging")(hello), "GET", "/")
```

```
→ logging
  handler
← logging
GET / → 200 hello
```

## **2. Chaining**

`trace("A")(trace("B")(trace("C")(hello)))` works but is hard to read. A small helper fixes that:

```go
// chain wraps h. The FIRST middleware is the outermost: it sees the request
// first and the response last.
func chain(h http.Handler, middlewares ...Middleware) http.Handler {
	for _, m := range slices.Backward(middlewares) {
		h = m(h)
	}
	return h
}

try(chain(hello, trace("A"), trace("B"), trace("C")), "GET", "/")
```

```
→ A
→ B
→ C
  handler
← C
← B
← A
GET / → 200 hello
```

Think of an onion: the request goes in through every layer, and the response comes out through the same layers in reverse. The loop runs backwards because the **last** one has to be wrapped around the handler first.

## **3. Stopping a request**

A middleware that doesn't call `next` ends the request there:

```go
func requireKey(key string) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-API-Key") != key {
				http.Error(w, "wrong key", http.StatusUnauthorized)
				return // next is never called
			}
			next.ServeHTTP(w, r)
		})
	}
}

h := chain(hello, requireKey("k1"))
try(h, "GET", "/")
try(h, "GET", "/", "X-API-Key", "k1")
```

```
GET / → 401 wrong key
  handler
GET / → 200 hello
```

The first request never reached the handler. (Real authentication is Lesson 38, including a safer way to compare secrets.)

### **Only for some routes**

A middleware returns a normal `Handler`, so you can wrap a single route:

```go
ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, "ok") })
admin := func(h http.Handler) http.Handler { return chain(h, requireKey("k1")) }

mux := http.NewServeMux()
mux.Handle("GET /products", ok)
mux.Handle("DELETE /products/{id}", admin(ok))
```

```
GET /products → 200 ok
DELETE /products/1 → 401 wrong key
```

For a whole group, wrap a second mux and mount it with a prefix (Lesson 35, Section 5).

## **4. Request IDs**

When a customer says "I got an error", how do you find their request among a million log lines? Give every request an ID, send it back in a header, and put it in **every** log line.

- Create one with **`rand.Text()`** from `crypto/rand` (Go 1.24): 26 random characters that can't be guessed
- Store it in the **context**, with a private key type and a small `requestID(ctx)` function (Lesson 31, Section 9)
- If the caller already sent an `X-Request-ID`, **keep it**, so that one ID follows a request through several services
- But **check it first**. Whatever a client sends could contain line breaks or fake log entries. The project only accepts letters, digits, `-` and `_`, up to 64 characters

`r.WithContext(ctx)` returns a **copy** of the request. You have to pass that copy to `next`. That's easy to forget, and then the value simply isn't there.

## **5. Logging, and remembering the status**

A log line needs the status code, but `http.ResponseWriter` has no way to **read** it. So we wrap the writer and remember it as it goes by:

```go
type recorder struct {
	http.ResponseWriter // embedded: we get Header, Write and WriteHeader (Lesson 26)
	status int          // 0 = nothing sent yet
	bytes  int
}

func (rec *recorder) WriteHeader(status int) {
	if rec.status == 0 {
		rec.status = status
	}
	rec.ResponseWriter.WriteHeader(status)
}
```

Embedding gives us all three methods, and we replace only what we need. `Write` needs replacing too, because a handler that never calls `WriteHeader` still sends a 200.

**`Unwrap`** is the third method you should add:

```go
func (rec *recorder) Unwrap() http.ResponseWriter { return rec.ResponseWriter }
```

The real writer can do more than the interface shows, such as `Flush` for streaming. A wrapper hides that. `http.NewResponseController(w)` uses `Unwrap` to find it again.

### **Log the route, not only the path**

`/products/LAP-1` and `/products/MOU-1` are different paths but the same **route**. After the mux has run, `r.Pattern` contains the route, `GET /products/{id}`, which is what you want for counting and for finding slow endpoints.

There's a trap. The mux writes it into the request that **it** receives. If a middleware in between passed on a copy with `r.WithContext`, the outer one never sees it:

```
inside sees route "GET /products/{id}"
outside sees route ""
```

That's why the project runs `withRequestID` **outside** the logger.

We use `log/slog`, Go's structured logger, which writes `key=value` pairs. Lesson 55 covers it properly.

**Never log** the `Authorization` header, cookies, passwords or whole request bodies.

## **6. Panic recovery**

`net/http` already keeps the server alive when a handler panics (Lesson 35). But the client gets a dropped connection and no explanation. A middleware with `recover` (Lesson 24) can send a proper 500 and log the stack trace with the request ID.

Two details matter:

- **Has something already been sent?** Then a 500 is no longer possible. The project drops the connection instead, by panicking with `http.ErrAbortHandler`, so that the client can see that the answer is incomplete
- **`http.ErrAbortHandler` itself** isn't a bug. It's the official way to say "drop this connection quietly", so pass it on

A recovered panic is still a **bug to fix**. And it only covers the handler's own goroutine, not ones you start with `go`.

## **7. CORS**

Your page runs on `http://localhost:5173` and calls the API on `http://localhost:8080`. The browser refuses: *"blocked by CORS policy"*. A different scheme, host **or port** makes it a different **origin**, and by default a page may not read answers from another origin.

The **server** gives permission with headers:

```
Access-Control-Allow-Origin: http://localhost:5173
```

For anything beyond a simple request (JSON, `PUT`, `DELETE`, an `Authorization` header), the browser first asks with a **preflight**: an `OPTIONS` request without your data or login. Answer it with what you allow, and the real request follows.

### **What CORS does not do**

- **It doesn't protect your API.** Only browsers check it. `curl`, Postman and other servers ignore it completely. You still need authentication
- **It loosens a rule.** Every origin you add gets **more** access. So use a fixed list, and never simply send back whatever `Origin` you received
- **`*`** allows every website. That's fine for public data without a login, and wrong for the rest
- **`Vary: Origin`** tells caches that the answer depends on who asked. Without it, a cache could give one site the headers meant for another

If the page and the API share one origin (for example, both behind one proxy), you need no CORS at all. That's the simplest solution.

(The opposite danger, where another website sends requests using your user's **cookies**, is called CSRF. Go 1.25 has `http.CrossOriginProtection` for that: Lesson 38.)

## **8. The right order**

```go
chain(api.Routes(),
	withRequestID,         // 1
	logRequests(logger),   // 2
	recoverPanics(logger), // 3
	cors(origin),          // 4
	                       // 5. authentication goes here (Lesson 38)
)
```

| Position | Why there |
| -------- | --- |
| 1. Request ID       | Everything below needs it |
| 2. Logging          | Outside recovery, so that a panic is logged as **500** |
| 3. Recovery         | Around everything that could panic |
| 4. CORS             | **Before** authentication: a preflight carries no login, and a 401 would block every request from the page |
| 5. Authentication   | After it, only allowed requests reach the handlers |

If you put recovery outside logging, the logger is interrupted by the panic before the status exists.

## **9. Practical project — Middleware for the product API**

Start from Lesson 36's project:

```
cp -r ../lesson_36/productapi .
```

(If you didn't build it, create its seven files from Lesson 36's README.)

**1. Add `productapi/middleware.go`**

```go
package main

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"runtime/debug"
	"slices"
	"time"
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

type requestIDKey struct{}

var validRequestID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// withRequestID gives every request an ID, and sends it back in a header.
func withRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-ID")
		if !validRequestID.MatchString(id) { // missing, or not safe to log
			id = rand.Text()
		}
		w.Header().Set("X-Request-ID", id)
		ctx := context.WithValue(r.Context(), requestIDKey{}, id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func requestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

// --- logging ---

// recorder is a ResponseWriter that remembers what was sent.
type recorder struct {
	http.ResponseWriter
	status int // 0 = nothing sent yet
	bytes  int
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
	return n, err
}

// Unwrap lets http.ResponseController reach the original writer (Flush, ...).
func (rec *recorder) Unwrap() http.ResponseWriter { return rec.ResponseWriter }

// logRequests writes one line per request, after it's finished.
func logRequests(logger *slog.Logger) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			rec := record(w)
			defer func() { // deferred, so that it also runs after a panic
				level := slog.LevelInfo
				if rec.status >= 500 {
					level = slog.LevelError
				}
				logger.Log(r.Context(), level, "request",
					"id", requestID(r.Context()),
					"method", r.Method,
					"path", r.URL.Path,
					"route", r.Pattern, // filled in by the ServeMux
					"status", rec.status,
					"bytes", rec.bytes,
					"took", time.Since(start).Round(time.Microsecond),
				)
			}()
			next.ServeHTTP(rec, r)
		})
	}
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
				logger.Error("panic",
					"id", requestID(r.Context()), "value", v, "stack", string(debug.Stack()))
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
				w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
				w.Header().Set("Access-Control-Max-Age", "600") // ask again after 10 minutes
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
```

**2. Replace `productapi/main.go`**

```go
package main

import (
	"flag"
	"log/slog"
	"net/http"
	"os"
	"time"
)

func main() {
	addr := flag.String("addr", "localhost:8080", "address to listen on")
	origin := flag.String("origin", "http://localhost:5173", "web page allowed to call this API")
	flag.Parse()

	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	slog.SetDefault(logger)

	api := &Server{store: NewMemoryStore(), now: time.Now}
	server := &http.Server{
		Addr: *addr,
		Handler: chain(api.Routes(),
			withRequestID,         // 1. first, so that everything below can use the ID
			logRequests(logger),   // 2. outside recoverPanics, so that it sees the 500
			recoverPanics(logger), // 3. around everything that could panic
			cors(*origin),         // 4. before authentication (Lesson 38)
		),
		ReadHeaderTimeout: 5 * time.Second,
	}
	logger.Info("listening", "url", "http://"+*addr)
	if err := server.ListenAndServe(); err != nil {
		logger.Error("server stopped", "error", err)
		os.Exit(1)
	}
}
```

**3. In `productapi/errors.go`**, use the structured logger with the request ID. Change the import `"log"` to `"log/slog"`, and these two lines:

```go
// in the default case, instead of log.Printf(...):
slog.Error("handler failed", "id", requestID(r.Context()), "error", err) // details for us

// at the end of writeError, instead of log.Println(...):
slog.Error("write error response", "id", requestID(r.Context()), "error", err)
```

**4. In `productapi/server.go`**, add a route that panics, just before `return jsonErrors(mux)`. Remove it when you've finished experimenting:

```go
mux.HandleFunc("GET /panic", func(w http.ResponseWriter, r *http.Request) {
	var p *Product
	w.Write([]byte(p.Name)) // nil pointer: only here to try recoverPanics
})
```

The handlers, the store and the validation don't change at all.

### **Run the project**

```
go run -race ./productapi
```

```
$ curl -i -H 'X-Request-ID: order-page-7' http://localhost:8080/products/NOPE
HTTP/1.1 404 Not Found
Content-Type: application/json
Vary: Origin
X-Request-Id: order-page-7
Date: Mon, 28 Dec 2026 10:29:51 GMT
Content-Length: 47

{"error":"no such product","code":"not_found"}

$ curl -i http://localhost:8080/panic
HTTP/1.1 500 Internal Server Error
Content-Type: application/json
Vary: Origin
X-Request-Id: IZVNYH2XRXYYQ5ZC7SKBYBWV3J
Date: Mon, 28 Dec 2026 10:29:51 GMT
Content-Length: 45

{"error":"internal error","code":"internal"}

$ curl -i -X OPTIONS -H 'Origin: http://localhost:5173' -H 'Access-Control-Request-Method: POST' http://localhost:8080/products
HTTP/1.1 204 No Content
Access-Control-Allow-Headers: Authorization, Content-Type
Access-Control-Allow-Methods: GET, POST, PUT, PATCH, DELETE
Access-Control-Allow-Origin: http://localhost:5173
Access-Control-Expose-Headers: Location, X-Request-ID
Access-Control-Max-Age: 600
Vary: Origin
X-Request-Id: WEPB4OGKYAZ3YCZXAJC5COGV6U
Date: Mon, 28 Dec 2026 10:29:51 GMT

$ curl -i -H 'Origin: https://evil.example' http://localhost:8080/products
HTTP/1.1 200 OK
Content-Type: application/json
Vary: Origin
X-Request-Id: 5TTJRB63RANNPXKPJOIISEV4Z3
Date: Mon, 28 Dec 2026 10:29:51 GMT
Content-Length: 3

[]
```

And in the server's terminal (times shortened, and the stack trace cut):

```
time=16:29:51 level=INFO msg=request id=order-page-7 method=GET path=/products/NOPE route="GET /products/{id}" status=404 bytes=47 took=109µs
time=16:29:51 level=ERROR msg=panic id=IZVNYH2XRXYYQ5ZC7SKBYBWV3J value="runtime error: invalid memory address or nil pointer dereference" stack="goroutine 18 [running]: ... main.(*Server).Routes.func1 ... server.go:33 ..."
time=16:29:51 level=ERROR msg=request id=IZVNYH2XRXYYQ5ZC7SKBYBWV3J method=GET path=/panic route="GET /panic" status=500 bytes=45 took=289µs
```

One panic gives **two** lines: the details, and the normal request line with status 500. Both have the same ID as the client's `X-Request-Id` header, so you can go from a customer's screenshot to the exact line of code.

(Go writes the header as `X-Request-Id`. Header names aren't case-sensitive.)

### **What did we practice?**

- **Four features and no change to any handler**
- **`logRequests` and `recoverPanics` share one `recorder`.** `record(w)` reuses the existing one, so recovery can see whether something was already sent
- **The log line is written in a `defer`**, so it's there even when the connection is dropped after a panic
- **5xx is logged as an error, 4xx as info.** A 404 is the client's mistake, and nobody should be woken up for it
- **The evil origin got a 200.** The API answered, but without `Access-Control-Allow-Origin`, so the **browser** hides the answer from that page. This shows clearly that CORS isn't access control
- **A dangerous `X-Request-ID` is replaced.** Try it: `curl -i -H 'X-Request-ID: bad id" status=200' http://localhost:8080/products` tries to fake part of a log line, and gets a new random ID instead

## **10. Common mistakes**

| Mistake                                              | Fix |
| ---------------------------------------------------- | --- |
| Forgetting `next.ServeHTTP(w, r)`                    | An empty 200 for every request |
| No `return` after an error response                  | The handler runs anyway |
| Passing `r` instead of `r.WithContext(ctx)`          | The value never arrives |
| Wrong order in the chain                             | See Section 8 |
| A recorder without `Unwrap`                          | Streaming stops working |
| Per-request data in the outer function               | It's shared by **all** requests: a data race. Keep it in the innermost function |
| Expensive setup in the innermost function            | Compile a regexp once, not for every request |
| Reading `r.Body` in a middleware                     | The handler then finds it empty |
| `Access-Control-Allow-Origin: *` to "fix" CORS       | A list of allowed origins |
| Believing CORS protects the API                      | It doesn't: use authentication |
| Business logic in middleware                         | Handlers or services. Middleware is for things all routes share |

## **11. Practice exercises**

### **Exercise 1 — Security headers**

Write `securityHeaders`, which sets `X-Content-Type-Options: nosniff` and `Referrer-Policy: no-referrer` on every response. Where in the chain does it belong, so that error responses have them too?

### **Exercise 2 — Predict the output**

What does this print? What is the status?

```go
stop := func(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "closed", http.StatusServiceUnavailable)
	})
}
try(chain(hello, trace("A"), stop, trace("B")), "GET", "/")
```

### **Exercise 3 — Limit the concurrency**

Write `maxConcurrent(n int) Middleware` using a semaphore (Lesson 32). When all slots are taken, answer `503` with `Retry-After: 1` at once, instead of waiting. Test it with a slow handler and 20 parallel requests.

### **Exercise 4 — Metrics**

Write a middleware that counts requests and adds up their time **per route** (`r.Pattern`), and a `GET /stats` route that shows count and average as JSON. Many requests write at once, so check it with `-race`. Why would `r.URL.Path` be a bad key?

### **Exercise 5 — Maintenance mode**

`PUT /admin/maintenance` switches a mode on and off, protected by `requireKey`. While it's on, everything except `/admin/` and `GET /health` answers 503. Which type from Lesson 28 fits the switch?

### **Exercise 6 — Find the bugs**

```go
func logging(next http.Handler) http.Handler {
	start := time.Now()
	rec := &recorder{}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.ResponseWriter = w
		body, _ := io.ReadAll(r.Body)
		next.ServeHTTP(w, r)
		log.Println(r.Method, r.URL, rec.status, time.Since(start), string(body), r.Header)
	})
}
```

There are at least six problems.

### **Bonus — Extend the project**

1. **Gzip:** compress responses when the client sends `Accept-Encoding: gzip`. Which responses shouldn't be compressed? Remember `Vary`
2. **See CORS yourself:** write a small HTML page with a `fetch` to the API, serve it with `python3 -m http.server 5173`, and open it at `http://localhost:5173`. Then use port 5174 and read the browser's console
3. Pass the request ID on: make Lesson 34's client send the `X-Request-ID` it finds in the `ctx`

## **Phase 5 progress**

**HTTP / REST API**

# **4/7**

- 34\. HTTP Fundamentals & `http.Client` ✅
- 35\. `net/http` Server ✅
- 36\. JSON APIs Done Right ✅
- 37\. Middleware ✅
- 38\. Authentication
- 39\. Server Hardening
- 40\. Routers & Frameworks + Phase 5 capstone

Next lesson — **Lesson 38: Authentication**: who is calling, and what may they do? Storing passwords with bcrypt, sessions compared with JWTs, and a middleware that puts the logged-in user into the context.
