# **Phase 5 — HTTP / REST API**

## **Lesson 39: Server Hardening**

Phase 5

Lesson 39 of 40 (Phase 5: 6 of 7)

Advanced

Your API does the right thing for well-behaved clients. This lesson is about the bad days: clients that are slow or hostile, a database that hangs, and the moment you deploy a new version while customers are ordering.

Two questions run through it:

1. **Does everything have a time limit?** Whatever can wait forever, one day will
2. **What happens to running work when the server stops?** By default, it's simply cut off

Node.js comparison:

| Node.js                                       | Go                                             |
| --------------------------------------------- | ---------------------------------------------- |
| `server.headersTimeout`                       | `http.Server{ReadHeaderTimeout: ...}`          |
| `server.requestTimeout`                       | `ReadTimeout`                                  |
| `server.keepAliveTimeout`                     | `IdleTimeout`                                  |
| `process.on("SIGTERM", ...)`                  | `signal.NotifyContext(ctx, syscall.SIGTERM)`   |
| `server.close(callback)`                      | `server.Shutdown(ctx)`                         |
| `connect-timeout`                             | `context.WithTimeout` on the request's context |

One important difference: Node.js sets some of these limits for you. **In Go, they are all off by default.**

### **What you'll learn**

- How one slow client can bring down a server
- The five settings of `http.Server`
- What `WriteTimeout` does **not** do
- A time limit for every request, using its context
- Graceful shutdown, step by step
- Work that outlives a request
- Health and readiness
- **Project:** the product API, ready for real traffic

## **1. Slow clients**

A client can connect, send **half** a request, and then nothing more. The server waits for the rest:

```go
// start runs a server on a free port and returns its address.
func start(server *http.Server) string {
	ln, err := net.Listen("tcp", "localhost:0") // port 0: any free port
	if err != nil {
		panic(err)
	}
	go server.Serve(ln)
	return ln.Addr().String()
}

// slowClient opens a connection, sends half a request, and then nothing.
// It returns how long the server put up with that.
func slowClient(addr string, patience time.Duration) string {
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		return err.Error()
	}
	defer conn.Close()
	fmt.Fprint(conn, "GET / HTTP/1.1\r\nHost: x\r\n") // no empty line: not finished
	begin := time.Now()
	conn.SetReadDeadline(begin.Add(patience))
	_, err = io.ReadAll(conn)
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return fmt.Sprintf("still open after %v", patience)
	}
	return fmt.Sprintf("closed by the server after %v", time.Since(begin).Round(50*time.Millisecond))
}

hello := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, "hello") })
open := &http.Server{Handler: hello}
safe := &http.Server{Handler: hello, ReadHeaderTimeout: 200 * time.Millisecond}
fmt.Println("no timeout:  ", slowClient(start(open), time.Second))
fmt.Println("with timeout:", slowClient(start(safe), time.Second))
```

```
no timeout:   still open after 1s
with timeout: closed by the server after 200ms
```

Without a limit, it would stay open for hours. Each connection costs a goroutine, some memory and a **file descriptor**, and the operating system limits those, often to 1024 per process. So one laptop with a few thousand half-finished requests can make your server refuse everybody. The attack is old and has a name: **Slowloris**.

It isn't always an attack, either. Phones that lose their connection in a tunnel do the same thing.

## **2. The `http.Server` settings**

```go
server := &http.Server{
	ReadHeaderTimeout: 5 * time.Second,
	ReadTimeout:       10 * time.Second,
	WriteTimeout:      15 * time.Second,
	IdleTimeout:       60 * time.Second,
	MaxHeaderBytes:    16 << 10,
}
```

```
connect ─► headers ─► body ─► handler works, writes ─► idle ─► next request
           └ ReadHeader ┘                              └ Idle ┘
           └──────── Read ───┘
                      └────────── Write ─────────────┘
```

| Setting             | Limits                                     | Default |
| ------------------- | ------------------------------------------ | --- |
| `ReadHeaderTimeout` | Reading the headers                        | None |
| `ReadTimeout`       | Reading headers **and** body               | None |
| `WriteTimeout`      | From the end of the headers to the end of the response | None |
| `IdleTimeout`       | Waiting for the next request on an open connection | Same as `ReadTimeout` |
| `MaxHeaderBytes`    | The size of the headers                    | 1 MB |

This is why `http.ListenAndServe(":8080", mux)` isn't for production: it gives you no way to set any of them.

**Big uploads and streaming** don't fit into a 15-second limit. Don't raise it for everyone. Change it for that one handler:

```go
rc := http.NewResponseController(w)
rc.SetReadDeadline(time.Now().Add(10 * time.Minute))
rc.SetWriteDeadline(time.Now().Add(10 * time.Minute))
```

(This is one of the things that needs the `Unwrap` method of Lesson 37's `recorder`.)

## **3. What `WriteTimeout` doesn't do**

The name suggests that a slow handler gets stopped. It doesn't:

```go
done := make(chan string, 1)
server := &http.Server{
	WriteTimeout: 100 * time.Millisecond,
	Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		fmt.Fprintln(w, "finished")
		done <- fmt.Sprint("handler ran to the end, ctx: ", r.Context().Err())
	}),
}
_, err := http.Get("http://" + start(server))
fmt.Println("client got EOF:", errors.Is(err, io.EOF))
fmt.Println(<-done)
```

```
client got EOF: true
handler ran to the end, ctx: <nil>
```

Both sides lose. The client gets a dropped connection with no explanation, and the server did **all** the work anyway. `WriteTimeout` only protects against clients that **read** slowly.

### **The right tool: a deadline on the context**

```go
func handler(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 100*time.Millisecond)
	defer cancel()
	if err := work(ctx, 5*time.Second); err != nil { // work watches ctx (Lesson 31)
		http.Error(w, "this took too long, try again later", http.StatusServiceUnavailable)
		return
	}
	fmt.Fprintln(w, "ok")
}
```

```
503 after 100ms: this took too long, try again later
```

The work stops, and the client gets a real answer. In the project, a middleware does this for all routes.

Two rules follow:

- **The context deadline must be shorter than `WriteTimeout`**, or there's no time left to send the error
- **It only works if everything below uses `ctx`.** Database calls: `QueryContext`. HTTP calls: `NewRequestWithContext`. Go can't stop a goroutine from outside

(The standard library also has `http.TimeoutHandler`. It answers in time even if the handler ignores its context, but that handler then keeps running in the background. It also holds the whole response in memory, so it can't stream.)

## **4. Graceful shutdown**

You deploy a new version. The system sends your program **SIGTERM**, and by default the program dies on the spot, in the middle of whatever it was doing. A customer's payment went through, but the order was never saved.

`Shutdown` stops politely:

1. It closes the port, so no new connections come in
2. It closes idle connections
3. It **waits** until the running requests are finished, or until its context ends

```go
served := make(chan error, 1)
go func() { served <- server.Serve(ln) }()
// ... a request that takes 300ms is running ...

ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
defer cancel()
fmt.Println("Shutdown:", server.Shutdown(ctx))
```

```
new request refused: true
Shutdown: <nil>
running request got: order saved
Serve returned: http: Server closed
```

Three traps:

- **`Serve` returns immediately** when `Shutdown` is called, with `http.ErrServerClosed`. If `main` returns at that moment, the program ends and the running requests are cut off after all. `main` must wait for **`Shutdown`**, not for `Serve`
- **Don't use the cancelled context for `Shutdown`.** The one from `signal.NotifyContext` has already ended, so `Shutdown` would give up at once. Create a new one
- **`Shutdown` doesn't cancel the requests' contexts.** Normal requests just finish. But an endless stream, such as server-sent events, never does, so it needs its own signal (Exercise 4)

**How long may it take?** Systems don't wait forever. Kubernetes waits 30 seconds after SIGTERM by default, and Podman 10. Then comes **SIGKILL**, which no program can catch. Your grace period must be **shorter** than that.

## **5. Work that outlives a request**

After a registration we send an email. That takes 2 seconds, and the user shouldn't have to wait. The obvious solution has three bugs:

```go
go sendWelcomeEmail(r.Context(), email) // don't
```

1. **`r.Context()` ends** as soon as the handler returns, so the email is cancelled
2. **A panic** in this goroutine kills the whole server (Lesson 27)
3. **Nobody waits for it.** A deployment at the wrong moment loses it

The project's `Background` type fixes all three: its own context with a time limit, a `recover`, and a WaitGroup that the shutdown waits for.

It still isn't perfect. If the machine loses power, the job is gone. Work that must **never** be lost belongs in a database table or a message queue, from where it can be tried again.

## **6. Health and readiness**

Whatever runs your program wants to ask it two different questions:

| Route         | Question                         | If the answer is no |
| ------------- | -------------------------------- | --- |
| `GET /health` | Is the process alive?            | It gets **restarted** |
| `GET /ready`  | Should it get requests **now**?  | It gets no traffic, but keeps running |

**Don't check the database in `/health`.** If the database is down for a minute, all your servers would be restarted again and again, which helps nobody. That check belongs in `/ready`, if anywhere.

During a shutdown, `/ready` says no **first**. Load balancers check only every few seconds, so a short `drain-delay` gives them time to notice before the port closes.

## **7. What else belongs to it?**

- **HTTPS:** Go can do it itself with `server.ListenAndServeTLS(cert, key)`. More often, a reverse proxy (Caddy, Nginx) or the cloud's load balancer takes care of it
- **Behind a proxy,** `r.RemoteAddr` is the proxy's address. The client's address is in `X-Forwarded-For`, but anyone can **send** that header. Trust it only if your own proxy sets it
- **Limits you already have:** the body size (Lesson 36), panic recovery and safe request IDs (Lesson 37), login (Lesson 38)
- **Still to come:** rate limiting (Lesson 61)

## **8. Practical project — Ready for real traffic**

Start from Lesson 38's project:

```
cp -r ../lesson_38/productapi .
go get golang.org/x/crypto@v0.47.0
```

**1. Add `productapi/lifecycle.go`** — time limits, background jobs and the shutdown

```go
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"
)

// Config holds every time limit in one place.
type Config struct {
	Addr           string
	RequestTimeout time.Duration // how long one request may work
	DrainDelay     time.Duration // between "not ready" and closing the port
	Grace          time.Duration // how long running work may take to finish
}

func newHTTPServer(cfg Config, h http.Handler, logger *slog.Logger) *http.Server {
	return &http.Server{
		Addr:              cfg.Addr,
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,                    // stops clients that send headers slowly
		ReadTimeout:       10 * time.Second,                   // headers and body together
		WriteTimeout:      cfg.RequestTimeout + 5*time.Second, // must be longer than the work
		IdleTimeout:       60 * time.Second,                   // unused keep-alive connections
		MaxHeaderBytes:    16 << 10,                           // 16 KiB
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}
}

// withTimeout puts a deadline on the context of every request.
func withTimeout(d time.Duration) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), d)
			defer cancel()
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// Background runs work that must outlive a request but not the program.
type Background struct {
	logger *slog.Logger
	wg     sync.WaitGroup
}

func (b *Background) Go(name string, limit time.Duration, fn func(context.Context) error) {
	b.wg.Go(func() {
		defer func() { // a panic here would kill the whole server
			if v := recover(); v != nil {
				b.logger.Error("background panic", "job", name, "value", v, "stack", string(debug.Stack()))
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		if err := fn(ctx); err != nil {
			b.logger.Error("background job failed", "job", name, "error", err)
			return
		}
		b.logger.Info("background job done", "job", name)
	})
}

// Wait waits for all jobs, but not longer than ctx allows.
func (b *Background) Wait(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		b.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// serve runs the server until ctx ends, then shuts down in the right order.
func serve(ctx context.Context, cfg Config, server *http.Server, ready *atomic.Bool, bg *Background, logger *slog.Logger) error {
	// Open the port first, so that "port in use" is reported at once.
	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return err
	}
	failed := make(chan error, 1)
	go func() { failed <- server.Serve(ln) }()
	ready.Store(true)
	logger.Info("listening", "url", "http://"+ln.Addr().String())

	select {
	case err := <-failed: // it stopped although nobody asked for it
		return err
	case <-ctx.Done():
	}

	// 1. Tell the load balancer to send new requests somewhere else.
	logger.Info("shutting down", "grace", cfg.Grace)
	ready.Store(false)
	time.Sleep(cfg.DrainDelay)

	// ctx is already cancelled, so the grace period needs a new one.
	grace, cancel := context.WithTimeout(context.Background(), cfg.Grace)
	defer cancel()

	// 2. Close the port and wait for the running requests.
	if err := server.Shutdown(grace); err != nil {
		return errors.Join(fmt.Errorf("requests still running: %w", err), server.Close())
	}
	// 3. Then wait for the work those requests started.
	if err := bg.Wait(grace); err != nil {
		return fmt.Errorf("background jobs still running: %w", err)
	}
	logger.Info("stopped cleanly")
	return nil
}
```

**2. Add `productapi/health.go`** — health, readiness, and a slow route to experiment with

```go
package main

import (
	"context"
	"net/http"
	"time"
)

// GET /health: is the process alive? If not, restart it.
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) error {
	return writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// GET /ready: should it get new requests right now?
func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) error {
	if !s.ready.Load() {
		return newError(http.StatusServiceUnavailable, "not_ready", "shutting down")
	}
	return writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

// GET /slow?d=3s works for a while: only here to try timeouts and shutdown.
func (s *Server) handleSlow(w http.ResponseWriter, r *http.Request) error {
	d, err := time.ParseDuration(r.URL.Query().Get("d"))
	if err != nil {
		return invalid(map[string]string{"d": "must be a duration like 3s"})
	}
	if err := pause(r.Context(), d); err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, map[string]string{"slept": d.String()})
}

// pause is a sleep that stops when ctx ends (Lesson 31).
func pause(ctx context.Context, d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// sendWelcomeEmail pretends to talk to a slow mail server.
func sendWelcomeEmail(ctx context.Context, to string) error {
	return pause(ctx, 2*time.Second)
}
```

**3. Replace `productapi/main.go`**

```go
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	slog.SetDefault(logger)

	// Ctrl+C sends SIGINT. Podman, Kubernetes and systemd send SIGTERM.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop) // from now on, a second Ctrl+C kills the program

	if err := run(ctx, logger); err != nil {
		logger.Error("stopped with an error", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, logger *slog.Logger) error {
	var cfg Config
	flag.StringVar(&cfg.Addr, "addr", "localhost:8080", "address to listen on")
	flag.DurationVar(&cfg.RequestTimeout, "request-timeout", 10*time.Second, "time limit per request")
	flag.DurationVar(&cfg.DrainDelay, "drain-delay", 0, "wait before closing the port")
	flag.DurationVar(&cfg.Grace, "grace", 20*time.Second, "time to finish running work")
	origin := flag.String("origin", "http://localhost:5173", "web page allowed to call this API")
	flag.Parse()

	auth, err := NewAuth(time.Now)
	if err != nil {
		return fmt.Errorf("prepare authentication: %w", err)
	}
	if email := os.Getenv("ADMIN_EMAIL"); email != "" {
		if _, err := auth.Register(email, os.Getenv("ADMIN_PASSWORD"), RoleAdmin); err != nil {
			return fmt.Errorf("create administrator: %w", err)
		}
	}

	bg := &Background{logger: logger}
	api := &Server{store: NewMemoryStore(), auth: auth, now: time.Now, bg: bg}
	handler := chain(api.Routes(),
		withRequestID,
		withTimeout(cfg.RequestTimeout), // outside the logger, or r.Pattern is lost (Lesson 37)
		logRequests(logger),
		recoverPanics(logger),
		cors(*origin),
	)
	return serve(ctx, cfg, newHTTPServer(cfg, handler, logger), &api.ready, bg, logger)
}
```

**4. In `productapi/server.go`**, import `"sync/atomic"`, add two fields to `Server`:

```go
	bg    *Background
	ready atomic.Bool
```

and three routes in `Routes`:

```go
	mux.Handle("GET /health", public(s.handleHealth))
	mux.Handle("GET /ready", public(s.handleReady))
	mux.Handle("GET /slow", public(s.handleSlow)) // remove when you've finished experimenting
```

**5. In `productapi/authhttp.go`**, start the email in `handleRegister`, just before the final `return`:

```go
	s.bg.Go("welcome email", 10*time.Second, func(ctx context.Context) error {
		return sendWelcomeEmail(ctx, u.Email)
	})
```

**6. In `productapi/errors.go`**, import `"context"`, add this near the top:

```go
// statusClientClosed isn't an official status. Nginx made it popular, and it
// only appears in our logs.
const statusClientClosed = 499
```

and two cases in `writeError`, before `default:`

```go
	case errors.Is(err, context.DeadlineExceeded): // our own time limit
		apiErr = newError(http.StatusServiceUnavailable, "timeout", "this took too long, please try again")
	case errors.Is(err, context.Canceled): // the client has gone, so nobody reads this
		apiErr = newError(statusClientClosed, "client_closed", "client closed the request")
```

### **Try 1 — A shutdown with work in progress**

Build it first. `go run` starts your program as a second process, which makes signals confusing:

```
go build -o api ./productapi
./api
```

In a second terminal, register a user and start a slow request. Then press Ctrl+C in the **first** terminal while it's running:

```
curl --json '{"email":"rahim@example.com","password":"a long password"}' http://localhost:8080/register
curl "http://localhost:8080/slow?d=3s"
```

The slow request still gets its answer, a new one is refused at once, and the log tells the story in order (shortened, from a test run with a 1-second request):

```
level=INFO msg=listening url=http://127.0.0.1:8080
level=INFO msg=request id=SZVDKLEZLKI7RPLY7OQTCWTENT method=POST path=/register route="POST /register" status=201 bytes=78 took=10.73ms
level=INFO msg="shutting down" grace=10s
level=INFO msg=request id=7AODCJAWL2UIQROZ2AIHSLOGNQ method=GET path=/slow route="GET /slow" status=200 bytes=15 took=1.000711s
level=INFO msg="background job done" job="welcome email"
level=INFO msg="stopped cleanly"
```

The exit code is 0. No request and no email was lost.

### **Try 2 — Work that doesn't finish in time**

```
./api -grace 500ms
```

With an 8-second request running, Ctrl+C gives:

```
level=INFO msg=listening url=http://127.0.0.1:8080
level=INFO msg="shutting down" grace=500ms
level=ERROR msg="stopped with an error" error="requests still running: context deadline exceeded"
```

The exit code is 1, and the client gets a dropped connection. That's the right decision: better to choose the moment yourself than to be killed.

**Press Ctrl+C twice** if you don't want to wait. After the first signal, the program gives the default behaviour back, so the second one ends it immediately.

### **Try 3 — A request that takes too long**

```
$ ./api -request-timeout 1s
$ curl -w '%{http_code} %{time_total}\n' "http://localhost:8080/slow?d=5s"
{"error":"this took too long, please try again","code":"timeout"}
503 1.000993
```

If the **client** gives up first (`curl -m 0.3 ...`), the work stops too, and the log shows status 499. That isn't an error of yours, so it's logged as info.

### **Try 4 — A bad client**

A connection that sends only half of its headers is closed after 5 seconds. Headers of 40 KB get a `431 Request Header Fields Too Large`.

### **What did we practice?**

- **`main` is tiny, and `run` returns an error.** With only one `os.Exit`, every `defer` in `run` really runs (Lesson 24)
- **`net.Listen` and `Serve` are separate.** "Address already in use" is reported at once, before the program calls itself ready
- **`serve` waits for two events:** the server failed by itself, or somebody asked it to stop
- **The order of the shutdown:** not ready → wait briefly → finish requests → finish background jobs. The jobs come last, because a running request can still start one
- **One grace period covers both steps**, so the total time is limited
- **`WriteTimeout` is calculated** from the request timeout, so nobody can set them the wrong way round
- **`withTimeout` is outside the logger**, for the reason you know from Lesson 37: it passes on a copy of the request
- **bcrypt ignores the context.** Its 200ms can't be interrupted. That's acceptable, but know which parts of your code are like that

## **9. Common mistakes**

| Mistake                                               | Fix |
| ----------------------------------------------------- | --- |
| `http.ListenAndServe` in production                   | An `http.Server` with all timeouts |
| Relying on `WriteTimeout` to stop slow work           | A deadline on the context |
| Request deadline longer than `WriteTimeout`           | The client gets no error message. Keep it shorter |
| `log.Fatal(server.ListenAndServe())` with `Shutdown`  | `ErrServerClosed` ends the program too early |
| Calling `Shutdown` with the cancelled signal context  | A new context with a timeout |
| `Shutdown` without a time limit                       | One stuck request blocks it until SIGKILL |
| Handling only Ctrl+C                                  | Containers send `SIGTERM` |
| `go work(r.Context())` in a handler                   | `Background`, or `context.WithoutCancel` plus a timeout and `recover` |
| Checking the database in `/health`                    | In `/ready` |
| Trusting `X-Forwarded-For` from anyone                | Only from your own proxy |

## **10. Practice exercises**

### **Exercise 1 — Choose the limits**

Which timeouts would you choose for each, and why? (a) An API that answers in 50ms. (b) Photo uploads of up to 20 MB from phones. (c) A report that takes 90 seconds to build. For (c), can you think of a design without a long request?

### **Exercise 2 — Slow body**

`ReadTimeout` also covers the body. Write a client that sends correct headers with `Content-Length: 1000` and then one byte per second to `POST /login`. What does it get, and when?

### **Exercise 3 — A real readiness check**

Give the server a `check func(context.Context) error`, which stands for a database ping. `/ready` calls it with a limit of 500ms. Many load balancers ask at the same time, so remember the answer for 2 seconds. Test it with 50 parallel requests.

### **Exercise 4 — Streams and shutdown**

Add `GET /events`, which sends one line per second forever, and see what it does to the shutdown. Then fix it: all streams must end as soon as the shutdown begins. (Hint: `server.RegisterOnShutdown`, or a `BaseContext` that you cancel.) Don't forget `WriteTimeout`.

### **Exercise 5 — A job queue**

`Background.Go` starts as many goroutines as it's asked to. Turn it into a queue with 3 workers and at most 100 waiting jobs (Lesson 32). What should `Go` do when the queue is full? During the shutdown, finish the waiting jobs and accept no new ones.

### **Exercise 6 — Find the bugs**

```go
func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	server := &http.Server{Addr: ":8080", Handler: routes()}
	go func() {
		<-ctx.Done()
		server.Shutdown(ctx)
		log.Println("shutdown complete")
	}()
	if err := server.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}
```

There are at least five.

### **Bonus — Go further**

1. **Zero-downtime check:** write a small program that sends 50 requests per second while you restart the server. How many fail? What would a load balancer with two servers change?
2. **HTTPS:** create a certificate for `localhost` (`go run $(go env GOROOT)/src/crypto/tls/generate_cert.go --host localhost`), use `ServeTLS`, and check with `curl -k -v` that you get HTTP/2 without any extra code
3. **Overload:** answer 503 at once when more than 200 requests are running (Lesson 37, Exercise 3). Why is a quick "no" better than a slow "yes"?

## **Phase 5 progress**

**HTTP / REST API**

# **6/7**

- 34\. HTTP Fundamentals & `http.Client` ✅
- 35\. `net/http` Server ✅
- 36\. JSON APIs Done Right ✅
- 37\. Middleware ✅
- 38\. Authentication ✅
- 39\. Server Hardening ✅
- 40\. Routers & Frameworks + Phase 5 capstone

Next lesson — **Lesson 40: Routers & Frameworks**: a short, honest comparison of chi, gin and echo with what you've built yourself. Then the **Phase 5 capstone**: a complete product and order API that uses everything from this phase.
