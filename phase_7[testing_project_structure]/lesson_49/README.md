# **Phase 7 — Testing + Project Structure**

## **Lesson 49: Testing HTTP**

Phase 7

Lesson 49 of 54 (Phase 7: 2 of 7)

Intermediate

A Go handler is a function with two parameters: a `ResponseWriter` and a `*Request`. So you can simply **call** it. No port, no browser, no waiting for a server to start. The package `net/http/httptest` gives you both parameters.

For everything that really is about connections, such as a shutdown or your own HTTP client, the same package starts a real server in one line.

| Node.js                              | Go |
| ------------------------------------ | --- |
| `supertest(app).get("/hello")`       | `httptest.NewRequest` + `httptest.NewRecorder` |
| `nock`, `msw` (a fake remote service) | `httptest.NewServer` with your own handler |
| `app.listen(0)` in a test            | `httptest.NewServer(app)` |

### **What you'll learn**

- Testing handlers without a network
- Three traps of the recorder
- Testing your own client against a fake service
- When you need a real server
- **Project:** routes, JSON, errors, middleware and the shutdown of the shop, and one more real bug

## **1. A handler is a function**

**`hello/hello.go`**

```go
package hello

import (
	"fmt"
	"net/http"
)

// Greet answers GET /hello?name=Rahim.
func Greet(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if name == "" {
		http.Error(w, "name is missing", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprintf(w, "Hello, %s!", name)
}
```

**`hello/hello_test.go`**

```go
package hello

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGreet(t *testing.T) {
	req := httptest.NewRequest("GET", "/hello?name=Rahim", nil)
	rec := httptest.NewRecorder()

	Greet(rec, req) // an ordinary function call

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
	if got, want := rec.Body.String(), "Hello, Rahim!"; got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
}
```

- **`httptest.NewRequest`** builds a request as a **server** receives it. (`http.NewRequest` builds one for a **client** to send.) It returns no error: if the address is wrong, it panics, which is fine in a test
- **`httptest.NewRecorder`** is a `ResponseWriter` that remembers everything: `Code`, `Body` and the headers

It takes a few microseconds. You can afford hundreds of such tests.

## **2. Three traps**

### **Trap 1: `rec.Header()` isn't what the client gets**

This handler sets a header **after** the status, which is too late (Lesson 35):

```go
w.WriteHeader(http.StatusCreated)
w.Header().Set("Location", "/products/LAP-1") // too late!
```

```
rec.Header():          "/products/LAP-1"
rec.Result().Header:   ""
```

A test with `rec.Header()` would pass, and in real life the header would be missing. **`rec.Result()`** returns an `*http.Response` with exactly what a client would see. Always use that one.

### **Trap 2: without the router, there's no `{id}`**

```go
get := func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "id="+r.PathValue("id")) }
```

```
called directly:   id=
through the mux:   id=LAP-1
```

`r.PathValue` is filled in by the `ServeMux`. So test **through the router**. Then you also test that the route exists and has the right method. (If you really need to call the handler alone: `req.SetPathValue("id", "LAP-1")`.)

### **Trap 3: doing nothing looks like success**

If a handler writes nothing at all, `rec.Code` is **200**. That's correct, because a real server would also send 200. But it means that a test which only checks the status can't tell "worked" from "forgot everything". Check the body, too.

## **3. Testing a client**

Now the other side: your program asks somebody else's service. You don't want to call the real one in a test. It costs money, is sometimes down, and never returns an error when you need one.

**`rates/rates.go`**

```go
// Package rates asks another service for exchange rates.
package rates

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

type Client struct {
	BaseURL string // a field, so that a test can use its own server
	HTTP    *http.Client
}

// Rate returns how many taka one unit of the currency costs.
func (c *Client) Rate(ctx context.Context, currency string) (float64, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		c.BaseURL+"/rates?currency="+url.QueryEscape(currency), nil)
	if err != nil {
		return 0, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("rates: unexpected status %d", resp.StatusCode)
	}
	var body struct {
		Rate float64 `json:"rate"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return 0, fmt.Errorf("rates: %w", err)
	}
	if body.Rate <= 0 {
		return 0, fmt.Errorf("rates: got impossible rate %v", body.Rate)
	}
	return body.Rate, nil
}
```

**`rates/rates_test.go`** — a real server on your computer that answers whatever you like

```go
package rates

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRate(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		want    float64
		wantErr bool
	}{
		{"ok", 200, `{"rate": 122.5}`, 122.5, false},
		{"server error", 500, `oops`, 0, true},
		{"not JSON", 200, `<html>`, 0, true},
		{"field is missing", 200, `{}`, 0, true},
		{"empty answer", 200, ``, 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.URL.String(); got != "/rates?currency=USD" {
					t.Errorf("the client asked for %s", got)
				}
				w.WriteHeader(tt.status)
				io.WriteString(w, tt.body)
			}))
			defer server.Close()

			client := &Client{BaseURL: server.URL, HTTP: server.Client()}
			got, err := client.Rate(t.Context(), "USD")
			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, want error: %t", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("rate = %v, want %v", got, tt.want)
			}
		})
	}
}
```

- **`httptest.NewServer`** takes a free port. The address is in `server.URL`
- **`BaseURL` is a field.** With the address fixed in the code, you couldn't test it at all
- **The fake server checks the request, too:** did the client ask for the right thing?
- **Look at `{"field is missing", 200, "{}"}`:** no error from HTTP and none from JSON, and yet the rate would be 0. Everything in the shop would be free. Services change, so test the strange answers more than the good ones

(For HTTPS, there's `httptest.NewTLSServer`, and `server.Client()` then trusts its certificate.)

## **4. Which one, when?**

| | `NewRecorder` | `NewServer` |
| --- | --- | --- |
| Speed | Microseconds | About a tenth of a millisecond or more |
| Real connection | No | Yes |
| Good for | Handlers, routes, middleware | Your clients, shutdown, timeouts of the `http.Server`, streaming |
| With `synctest` (Lesson 48) | ✅ | ❌ |

Start with the recorder. You need the server only if the **connection** itself matters.

## **5. What should a handler test check?**

- **The status and the code of the error.** Your clients depend on them
- **The important fields of the answer,** decoded as JSON. Don't compare the whole text: a new field would break every test
- **Headers that matter:** `Location`, `Allow`, `Cache-Control`
- **That nothing secret comes out**
- **Not** the business rules again. "101 is too many" was tested in Lesson 48, in `validate`. Here, one invalid request is enough, to see that `validate` is called at all

And test the **middleware by itself**, with a tiny handler inside. Then a failure tells you immediately which layer is broken.

## **6. Practical project — The shop's HTTP side**

Continue with your `shopapi` from Lesson 48, or take the finished one. You still don't need a database.

```
cp -r _start/shopapi .
go get golang.org/x/crypto@v0.47.0 github.com/jackc/pgx/v5@v5.8.0 github.com/pressly/goose/v3@v3.26.0
go mod tidy
```

**`shopapi/http_test.go`**

```go
package main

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
)

// request calls h like a client would. headers are pairs: name, value, ...
func request(t *testing.T, h http.Handler, method, url, body string, headers ...string) *http.Response {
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
		{ErrNotFound, 404, "not_found"},
		{ErrExists, 409, "already_exists"},
		{ErrBadLogin, 401, "bad_login"},
		{&StockError{map[int]string{0: "only 1 in stock"}}, 409, "not_enough_stock"},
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
	var seen string // what the handler finds in its context
	h := withRequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = requestID(r.Context())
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
			got := request(t, h, "GET", "/", "", "X-Request-ID", tt.sent).Header.Get("X-Request-ID")
			if got == "" || got != seen {
				t.Errorf("header %q and context %q must be the same", got, seen)
			}
			if (got == tt.sent) != tt.keep {
				t.Errorf("sent %q, got %q, want it kept: %t", tt.sent, got, tt.keep)
			}
		})
	}
}

func TestPanicBecomes500(t *testing.T) {
	log := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(log, nil))
	h := chain(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("oh no") }),
		withRequestID, logRequests(logger), recoverPanics(logger))

	checkError(t, request(t, h, "GET", "/", "", "X-Request-ID", "req-1"), 500, "internal")
	for _, want := range []string{"oh no", "id=req-1", "status=500"} {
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
```

**`shopapi/serve_test.go`** — with a real server

```go
package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// TestGracefulShutdown needs a real server: it's about connections.
func TestGracefulShutdown(t *testing.T) {
	started, finish := make(chan struct{}), make(chan struct{})
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-finish
		io.WriteString(w, "order saved")
	})
	logger := slog.New(slog.DiscardHandler)
	cfg := Config{Addr: "localhost:0", RequestTimeout: 10 * time.Second, Grace: 10 * time.Second}
	server := newHTTPServer(cfg, h, logger)
	addr := make(chan string, 1)
	server.BaseContext = func(ln net.Listener) context.Context { // tells us the real port
		addr <- ln.Addr().String()
		return context.Background()
	}

	var ready atomic.Bool
	ctx, stop := context.WithCancel(t.Context())
	stopped := make(chan error, 1)
	go func() { stopped <- serve(ctx, cfg, server, &ready, &Background{logger: logger}, logger) }()
	url := "http://" + <-addr

	// 1. A customer's request is running ...
	type answer struct {
		body string
		err  error
	}
	answers := make(chan answer, 1)
	go func() {
		resp, err := http.Get(url)
		if err != nil {
			answers <- answer{err: err}
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		answers <- answer{string(body), err}
	}()
	<-started

	// 2. ... when the server is told to stop.
	stop()
	select {
	case err := <-stopped:
		t.Fatalf("serve didn't wait for the running request: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if ready.Load() {
		t.Error("the server still says that it's ready")
	}

	// 3. The request may finish, and only then does the server end.
	close(finish)
	if a := <-answers; a.err != nil || a.body != "order saved" {
		t.Errorf("the customer got %q, %v", a.body, a.err)
	}
	if err := <-stopped; err != nil {
		t.Errorf("serve() = %v, want nil", err)
	}
}
```

### **Run them**

```
$ go test ./shopapi
--- FAIL: TestCORS (0.00s)
    --- FAIL: TestCORS/the_browser_asks_before_an_order (0.00s)
        http_test.go:224: header Idempotency-Key isn't allowed, only: Authorization, Content-Type
FAIL
```

(You'll also see two lines `ERROR handler failed`. They come from the tests that cause an error 500 on purpose.)

**Another real bug.** In Lesson 37, we wrote the list of headers that a web page may send. In Lesson 40, `Idempotency-Key` was added, and nobody thought of the list. `curl` and our `check` program don't care about CORS, so they never noticed. But a **browser** asks first, gets the wrong list, and blocks the order. The very customers with a shaky connection, for whom the key was invented, couldn't have ordered at all.

The fix, in `shopapi/middleware.go`:

```go
w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Idempotency-Key")
```

```
$ go test -race -cover ./shopapi
ok  	example.com/shop/shopapi	1.123s	coverage: 32.4% of statements
```

From 7.6% to 32.4%. Middleware, JSON and routing are almost completely covered. What's missing now is everything behind the login.

### **Are the tests any good?**

Break each of these, one at a time:

| Change | What fails |
| ------ | --- |
| `DELETE /products/{id}` without a login (`public`) | `TestProtectedRoutes/DELETE_/products/X`, with a panic |
| Send `err.Error()` to the client on a 500       | `TestInternalErrorsStayInternal` |
| Remove `DisallowUnknownFields`                  | `TestReadJSON/unknown_field` |
| Accept every request ID                         | `TestRequestID/with_a_line_break`, `/too_long` |
| Allow every origin                              | `TestCORS/unknown_origin` |
| `server.Close()` instead of `server.Shutdown(grace)` | `TestGracefulShutdown` |

### **What did we practice?**

- **`request` and `checkError` make the tests short.** The two helpers contain everything that would otherwise be repeated 30 times
- **`TestProtectedRoutes` is a list of all private routes.** Its `Server` is **empty**: no database, no store. If somebody forgets `loggedIn`, the handler reaches a `nil` and the test fails loudly. When you add a private route, add a line here
- **`TestReadJSON` builds its own tiny type and handler.** It tests `readJSON`, not products
- **The log is checked, too.** In `TestPanicBecomes500`, the customer must see nothing of the panic, and **we** must see everything, with the ID of the request
- **`TestInternalErrorsStayInternal` looks like nothing.** But this mistake is easily made and never noticed
- **`TestRequestID` tries a line break in the header.** Without the check in the middleware, a stranger could write invented lines into our log
- **`BaseContext` tells us the port.** `serve` opens the port itself, and with `localhost:0` nobody knows which one. This function is called with the `Listener`, before the first request
- **`TestGracefulShutdown` uses channels, not `Sleep`.** `started` says "the request has arrived", `finish` lets it end. There's one exception, the 50 ms: they can only make the test miss a mistake, never fail without a reason. That's the acceptable direction

## **7. Common mistakes**

| Mistake                                         | Fix |
| ----------------------------------------------- | --- |
| `rec.Header()`                                  | `rec.Result().Header` |
| Calling the handler without the router          | Test through `Routes()`, or `SetPathValue` |
| Only checking the status                        | Also the body or the error code |
| Comparing the whole JSON as text                | Decode it, and compare the fields that matter |
| `http.NewRequest` for a handler                 | `httptest.NewRequest` |
| A fixed port such as `:8080` in tests           | `NewServer`, or port 0 |
| Forgetting `server.Close()`                     | `defer`, or `t.Cleanup` |
| `t.Fatal` inside the fake server's handler      | `t.Error`. It runs in another goroutine |
| Calling real services in tests                  | `NewServer` with prepared answers |
| Testing only the good answer of a service       | 500, HTML, `{}`, nothing at all, too slow |

## **8. Practice exercises**

### **Exercise 1 — Your own first API**

Write tests for a server that you built yourself in Lesson 35 or its exercises, such as the URL shortener. Test through the router.

### **Exercise 2 — A slow service**

Add a case to `TestRate` in which the service doesn't answer. Rate must give up after its time limit. How do you keep the test from taking 2 seconds? What does the fake server have to do so that `server.Close()` doesn't hang?

### **Exercise 3 — Half an answer**

What happens if the connection breaks in the middle of the answer? In the fake server, announce `Content-Length: 100`, send 10 bytes and return. Which error does the client get? And what if the handler calls `panic(http.ErrAbortHandler)`?

### **Exercise 4 — Lists**

`GET /products?limit=999&sort=evil&max_price=-1` must report **all three** fields. Can you test that without a database? And what's needed to test `limit=20`?

### **Exercise 5 — The 499**

When a client gives up, the log should show the status 499. Write the test with a cancelled context, first with a recorder, then with a real server. Which of them is closer to reality?

### **Exercise 6 — Find the problems**

```go
func TestCreate(t *testing.T) {
	go main()
	time.Sleep(time.Second)
	resp, _ := http.Post("http://localhost:8080/products", "application/json",
		strings.NewReader(`{"id":"LAP-1","name":"Laptop","price":74500}`))
	if resp.StatusCode == 200 || resp.StatusCode == 201 {
		t.Log("ok")
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != `{"id":"LAP-1","name":"Laptop","price":74500}` {
		t.Error("wrong body")
	}
}
```

There are at least six. One of them means that this test can hardly ever fail for the right reason.

### **Bonus — Golden files**

For long answers, the expected text can be in a file: `testdata/products.json`. (Go ignores folders named `testdata`.) Write a test that compares with the file, and a flag `-update` that writes the file again. When is that helpful, and when is it dangerous?

## **Phase 7 progress**

**Testing + Project Structure**

# **2/7**

- 48\. `testing` Basics ✅
- 49\. Testing HTTP ✅
- 50\. Fakes & Mocks via Interfaces
- 51\. Integration Tests
- 52\. Benchmarks & Fuzzing
- 53\. Project Layout & Dependency Injection
- 54\. Tooling + Phase 7 capstone

Next lesson — **Lesson 50: Fakes & Mocks via Interfaces**: how do you test "Karim can't see Rahim's order" without a database? You'll put your own small store behind the interfaces of Lesson 47, one that can also do what a real database never does when you need it: fail on command.
