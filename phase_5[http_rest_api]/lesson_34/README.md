# **Phase 5 — HTTP / REST API**

## **Lesson 34: HTTP Fundamentals & `http.Client`**

Phase 5

Lesson 34 of 40 (Phase 5: 1 of 7)

Intermediate

HTTP is how most programs talk to each other: browsers to servers, your backend to a payment provider, one microservice to another. This phase covers both sides. We start as the **client**, because calling an API teaches you what a good one should look like. From Lesson 35 on, you build the server.

Go's HTTP client is in the standard library and is good enough for production. It has a few traps, though, and the biggest one is that **by default it waits forever**.

Node.js comparison:

| Node.js                                       | Go                                               |
| --------------------------------------------- | ------------------------------------------------ |
| `await fetch(url)`                            | `client.Get(url)`                                |
| `fetch(url, { method, headers, body })`       | `http.NewRequestWithContext(...)`, then `client.Do(req)` |
| `signal: AbortSignal.timeout(2000)`           | `http.Client{Timeout: 2 * time.Second}`, or a `ctx` |
| `res.ok`                                      | Check `resp.StatusCode` yourself                 |
| `await res.json()`                            | `json.NewDecoder(resp.Body).Decode(&v)`          |
| (nothing to close)                            | `defer resp.Body.Close()`, **always**            |
| `new URLSearchParams({ q })`                  | `url.Values`                                     |
| axios interceptors                            | A custom `http.RoundTripper`                     |

### **What you'll learn**

- What an HTTP request and response really look like
- Methods, status codes and headers that matter
- Making requests safely: timeouts, closing the body, checking the status
- Building URLs without bugs
- Sending JSON and headers
- Why you reuse one client
- Adding behaviour to every request with a `RoundTripper`
- **Project:** a client package for a product API, with typed errors and retries

### **The practice API**

This folder has a ready-made file, `api.go`. It contains the `Product` type and a function, `startAPI()`, that runs a small product API on your own computer, so everything works offline:

```go
api := startAPI()
defer api.Close()
fmt.Println(api.URL) // http://127.0.0.1:44313 (the port changes every time)
```

You don't need to understand it yet. Lessons 35 and 36 explain every line.

## **1. What HTTP looks like**

HTTP/1.1 is plain text. `net/http/httputil` can show it:

```go
req, _ := http.NewRequest(http.MethodGet, api.URL+"/products/LAP-1", nil)
out, _ := httputil.DumpRequestOut(req, true)
fmt.Print(string(out))
```

```
GET /products/LAP-1 HTTP/1.1          ← method, path, version
Host: 127.0.0.1:44313                 ← headers
User-Agent: Go-http-client/1.1
Accept-Encoding: gzip
                                      ← empty line: end of the headers
```

After sending it, `httputil.DumpResponse(resp, true)` shows the answer:

```
HTTP/1.1 200 OK                       ← status
Content-Length: 68                    ← headers
Content-Type: application/json
Date: Mon, 28 Dec 2026 09:49:17 GMT
                                      ← empty line
{"id":"LAP-1","name":"Laptop","category":"computers","price":74500}   ← body
```

(The arrows are notes, not part of the output.)

That's all HTTP is: **one request, one response**. The server remembers nothing between them, which is why each request must carry everything needed, such as a login token. HTTP/2 and HTTP/3 send the same things in a faster binary form, and your Go code stays the same.

## **2. Methods, status codes and headers**

### **Methods**

| Method   | Meaning                     | Has a body | Idempotent? |
| -------- | --------------------------- | ---------- | ----------- |
| `GET`    | Read                        | No         | Yes |
| `POST`   | Create, or start an action  | Yes        | **No** |
| `PUT`    | Replace completely          | Yes        | Yes |
| `PATCH`  | Change some fields          | Yes        | Not guaranteed |
| `DELETE` | Remove                      | Usually no | Yes |

**Idempotent** means that sending it twice has the same effect as sending it once. It decides whether you may **retry**. If a `GET` times out, just send it again. If "create order" times out, the order may already exist, and a retry could create a second one.

`GET` must also be **safe**: it never changes data. Browsers, caches and search engines send GET requests whenever they like.

### **Status codes**

| Range | Meaning                       | The ones to know |
| ----- | ----------------------------- | --- |
| 2xx   | It worked                     | `200 OK`, `201 Created`, `204 No Content` |
| 3xx   | Look elsewhere                | `301` moved permanently, `302` found, `304` not modified |
| 4xx   | **You** made a mistake        | `400` bad request, `401` not logged in, `403` not allowed, `404` not found, `409` conflict, `422` invalid data, `429` too many requests |
| 5xx   | **The server** had a problem  | `500` internal error, `502` bad gateway, `503` unavailable, `504` gateway timeout |

A 4xx will fail again if you send the same thing again, so fix the request. The exception is `429`: wait first. A `502`, `503` or `504` may work a moment later.

In code, use the constants (`http.StatusNotFound`), not the numbers. Go's client follows redirects by itself, up to 10 in a row, so you rarely see a 3xx.

### **Headers**

| Header          | Says                                        | Example |
| --------------- | ------------------------------------------- | --- |
| `Content-Type`  | What format the body I'm **sending** is in  | `application/json` |
| `Accept`        | What format I'd like **back**               | `application/json` |
| `Authorization` | Who I am                                    | `Bearer <token>` |
| `User-Agent`    | Which program this is                       | `shop-backend/1.4` |

Header names aren't case-sensitive. `req.Header.Set` replaces a value, and `Add` appends another one.

## **3. A correct GET request**

Four things have to be right, and each has a comment:

```go
var client = &http.Client{Timeout: 2 * time.Second} // 1. a timeout

func getProduct(base, id string) (Product, error) {
	resp, err := client.Get(base + "/products/" + url.PathEscape(id))
	if err != nil {
		return Product{}, err // no answer at all
	}
	defer resp.Body.Close() // 2. close the body, AFTER checking err

	if resp.StatusCode != http.StatusOK { // 3. check the status
		return Product{}, fmt.Errorf("unexpected status %s", resp.Status)
	}
	var p Product
	if err := json.NewDecoder(resp.Body).Decode(&p); err != nil { // 4. check decoding
		return Product{}, fmt.Errorf("decode product: %w", err)
	}
	return p, nil
}

fmt.Println(getProduct(api.URL, "LAP-1"))
fmt.Println(getProduct(api.URL, "NOPE"))
fmt.Println(getProduct("http://localhost:1", "LAP-1"))
```

```
{LAP-1 Laptop computers 74500} <nil>
{   0} unexpected status 404 Not Found
{   0} Get "http://localhost:1/products/LAP-1": dial tcp [::1]:1: connect: connection refused
```

### **A 404 is not an `err`**

`err` is non-nil only when there was **no usable answer**: no connection, unknown host, timeout. A 404 or 500 **is** an answer. This is what happens if you forget to check the status:

```go
resp, err := client.Get(api.URL + "/products/NOPE")
// ... check err, defer Close ...
fmt.Println("err:", err, "| status:", resp.StatusCode)

var p Product
err = json.NewDecoder(resp.Body).Decode(&p)
fmt.Printf("err: %v | product: %+v\n", err, p)
```

```
err: <nil> | status: 404
err: <nil> | product: {ID: Name: Category: Price:0}
```

No error anywhere, and a product with no name and a price of 0. The body was `{"error":"no such product"}`: valid JSON with no matching fields, so decoding "worked". (`fetch` in Node.js behaves the same way: it doesn't reject on a 404.)

### **Why close the body?**

The body is a **stream** straight from the network connection, not a string in memory. Until you close it, the connection stays in use. Forget it in a busy server and you run out of connections or file descriptors.

If `err != nil`, `resp` is `nil`, so `defer resp.Body.Close()` **before** the check would panic.

## **4. Always set a timeout**

`http.Get(url)` uses `http.DefaultClient`, which has **no timeout**. If the other server accepts the connection and never answers, your goroutine waits forever. In a web server, those stuck requests pile up until everything stops.

```go
impatient := &http.Client{Timeout: 100 * time.Millisecond}
_, err := impatient.Get(api.URL + "/products/SLOW") // answers after 3 seconds
fmt.Println("timeout:", errors.Is(err, context.DeadlineExceeded))
```

```
timeout: true
```

There are two tools, and good code uses **both**:

| Tool             | Applies to                   | Use it for |
| ---------------- | ---------------------------- | --- |
| `Client.Timeout` | Every request of this client | A safety net that nobody can forget |
| `ctx`            | This one request             | "The user has gone", or a shorter deadline (Lesson 31) |

Whichever ends first wins. Both include the time for **reading the body**. For a big download, a total timeout doesn't fit well, so leave `Timeout` at 0 for that client and always pass a `ctx`.

## **5. Building URLs**

Never put user input into a URL by joining strings. An `&` or `/` inside a value would change what the URL means.

```go
query := url.Values{}
query.Set("q", "mouse & keyboard")
query.Set("page", "2")
fmt.Println("/search?" + query.Encode())

fmt.Println("/products/" + url.PathEscape("A/B 1"))
```

```
/search?page=2&q=mouse+%26+keyboard
/products/A%2FB%201
```

- **After the `?`:** `url.Values` with `Encode()`, which also sorts the keys
- **Inside the path:** `url.PathEscape`

This is a security matter too. Without escaping, an "ID" like `../admin/users` could point your request at a different endpoint.

## **6. Sending JSON and headers**

`client.Get` can't set headers. For everything else, build a request and call `client.Do`:

```go
func post(base, token string) {
	data, err := json.Marshal(Product{"KEY-1", "Keyboard", "accessories", 2100})
	if err != nil {
		fmt.Println(err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/products", bytes.NewReader(data))
	if err != nil {
		fmt.Println(err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := client.Do(req)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer resp.Body.Close()
	fmt.Println(resp.Status)
	io.Copy(os.Stdout, resp.Body)
}

post(api.URL, "secret-token")
post(api.URL, "wrong")
```

```
201 Created
{"id":"KEY-1","name":"Keyboard","category":"accessories","price":2100}
401 Unauthorized
{"error":"missing or wrong token"}
```

The body is an `io.Reader` (Lesson 22), so it can be bytes, a string, or an open file that's sent without loading it all into memory.

Make `NewRequestWithContext` your habit. `http.NewRequest` works, but that request can't be cancelled.

(The token is written in the code only because this is a practice API. Real secrets come from the environment: Lesson 56.)

## **7. Reuse one client**

Opening a connection is slow, and with HTTPS even slower: several round trips before the first byte of data. The client's `Transport` therefore keeps finished connections open and **reuses** them. `httptrace` can show it:

```go
// reused sends a GET and reports whether it used an existing connection.
func reused(c *http.Client, url string) bool {
	var reused bool
	trace := &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) { reused = info.Reused },
	}
	ctx := httptrace.WithClientTrace(context.Background(), trace)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	resp, err := c.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body) // read to the end, so the connection can be reused
	return reused
}

shared := &http.Client{Transport: &http.Transport{}}
for range 3 {
	fmt.Print(reused(shared, api.URL+"/products"), " ")
}
fmt.Println()

for range 3 {
	fresh := &http.Client{Transport: &http.Transport{}} // wrong: a new pool every time
	fmt.Print(reused(fresh, api.URL+"/products"), " ")
	fresh.CloseIdleConnections()
}
```

```
false true true
false false false
```

- **Create the client once** and share it. It's safe to use from many goroutines
- The pool belongs to the **`Transport`**. Clients that don't set one all share `http.DefaultTransport`
- A connection can be reused once the body has been **read and closed**
- `DefaultTransport` keeps only **2 idle connections per host**. If you send many requests to one API at once, raise it:

```go
transport := http.DefaultTransport.(*http.Transport).Clone() // keeps the good defaults
transport.MaxIdleConnsPerHost = 20
client := &http.Client{Timeout: 5 * time.Second, Transport: transport}
```

## **8. Behaviour for every request: `RoundTripper`**

`Transport` is an interface with one method:

```go
type RoundTripper interface {
	RoundTrip(*http.Request) (*http.Response, error)
}
```

Wrap the real one, and you can add logging, metrics or tracing to every request in one place:

```go
type logTransport struct {
	next http.RoundTripper
}

func (t logTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req) // the real request
	if err != nil {
		return nil, err
	}
	fmt.Println(req.Method, req.URL.Path, resp.StatusCode)
	return resp, nil
}

client := &http.Client{Transport: logTransport{next: http.DefaultTransport}}
```

This "wrap the next one" idea is **middleware**, and Lesson 37 uses it on the server side. One rule: a RoundTripper must not change the request it receives. If you want to add a header here, change a copy made with `req.Clone(req.Context())`.

## **9. Practical project — A product API client**

Callers shouldn't deal with URLs, headers and status codes. They should write `client.Get(ctx, "LAP-1")` and get a `Product` or a useful error.

- **One `do` method** holds all the HTTP details
- **`*APIError`** carries the status and the API's own message, and `errors.Is(err, ErrNotFound)` works
- **Temporary failures are retried**, but only for `GET`
- **A log transport** shows what really goes over the network

Put it in its own folder, next to a copy of the practice API:

```
mkdir productclient
cp api.go productclient/
```

**`productclient/client.go`**

```go
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

const maxBody = 1 << 20 // never read more than 1 MiB of an answer

var ErrNotFound = errors.New("not found")

// APIError means the server answered with a 4xx or 5xx status.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("api: %d %s: %s", e.Status, http.StatusText(e.Status), e.Message)
}

// Is makes errors.Is(err, ErrNotFound) work for a 404.
func (e *APIError) Is(target error) bool {
	return target == ErrNotFound && e.Status == http.StatusNotFound
}

// Client talks to the product API. It's safe to use from many goroutines.
type Client struct {
	baseURL string
	token   string
	http    *http.Client
	retries int
}

func NewClient(baseURL, token string, httpClient *http.Client) *Client {
	return &Client{baseURL: baseURL, token: token, http: httpClient, retries: 3}
}

func (c *Client) List(ctx context.Context, category string) ([]Product, error) {
	query := url.Values{}
	if category != "" {
		query.Set("category", category)
	}
	var products []Product
	if err := c.get(ctx, "/products?"+query.Encode(), &products); err != nil {
		return nil, fmt.Errorf("list products: %w", err)
	}
	return products, nil
}

func (c *Client) Get(ctx context.Context, id string) (Product, error) {
	var p Product
	if err := c.get(ctx, "/products/"+url.PathEscape(id), &p); err != nil {
		return Product{}, fmt.Errorf("get product %s: %w", id, err)
	}
	return p, nil
}

// Create is NOT retried: a retry could create the product twice.
func (c *Client) Create(ctx context.Context, p Product) (Product, error) {
	var created Product
	if err := c.do(ctx, http.MethodPost, "/products", p, &created); err != nil {
		return Product{}, fmt.Errorf("create product %s: %w", p.ID, err)
	}
	return created, nil
}

// get sends a GET and tries again after temporary failures.
func (c *Client) get(ctx context.Context, path string, out any) error {
	wait := 50 * time.Millisecond
	for attempt := 0; ; attempt++ {
		err := c.do(ctx, http.MethodGet, path, nil, out)
		if err == nil || attempt == c.retries || ctx.Err() != nil || !temporary(err) {
			return err
		}
		select {
		case <-time.After(wait):
			wait *= 2 // 50ms, 100ms, 200ms
		case <-ctx.Done():
			return errors.Join(err, ctx.Err())
		}
	}
}

// temporary reports whether the same request might work a moment later.
func temporary(err error) bool {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Status {
		case http.StatusTooManyRequests, http.StatusBadGateway,
			http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true
		}
		return false
	}
	var urlErr *url.Error // no answer at all: connection refused, timeout, ...
	return errors.As(err, &urlErr)
}

// do sends one request. in is sent as JSON unless it's nil; a successful
// answer is decoded into out.
func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("encode request: %w", err)
		}
		body = bytes.NewReader(data)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	limited := io.LimitReader(resp.Body, maxBody)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return readError(resp.StatusCode, limited)
	}
	if err := json.NewDecoder(limited).Decode(out); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}

// readError uses the API's own message if there is one. A proxy in front of
// the API may answer with HTML, so failing to decode is not a problem here.
func readError(status int, body io.Reader) error {
	var payload struct {
		Error string `json:"error"`
	}
	if err := json.NewDecoder(body).Decode(&payload); err != nil || payload.Error == "" {
		payload.Error = "no details"
	}
	return &APIError{Status: status, Message: payload.Error}
}
```

**`productclient/main.go`**

```go
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// logTransport prints every request that really goes out.
type logTransport struct {
	next http.RoundTripper
}

func (t logTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		fmt.Printf("   > %s %s: failed\n", req.Method, req.URL.RequestURI())
		return nil, err
	}
	fmt.Printf("   > %s %s: %d\n", req.Method, req.URL.RequestURI(), resp.StatusCode)
	return resp, nil
}

func main() {
	api := startAPI()
	defer api.Close()

	client := NewClient(api.URL, "secret-token", &http.Client{
		Timeout:   2 * time.Second,
		Transport: logTransport{next: http.DefaultTransport},
	})
	ctx := context.Background()

	fmt.Println("1. list computers")
	products, err := client.List(ctx, "computers")
	fmt.Println(products, err)

	fmt.Println("2. an ID with special characters")
	p, err := client.Get(ctx, "A/B 1")
	fmt.Println(p, err)

	fmt.Println("3. a product that doesn't exist")
	_, err = client.Get(ctx, "NOPE")
	fmt.Println(err)
	fmt.Println("not found:", errors.Is(err, ErrNotFound))

	fmt.Println("4. create")
	p, err = client.Create(ctx, Product{"KEY-1", "Keyboard", "accessories", 2100})
	fmt.Println(p, err)

	fmt.Println("5. create with a bad price")
	_, err = client.Create(ctx, Product{ID: "BAD-1", Name: "Bad"})
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		fmt.Println("status:", apiErr.Status, "| message:", apiErr.Message)
	}

	fmt.Println("6. a server that is restarting")
	p, err = client.Get(ctx, "FLAKY")
	fmt.Println(p, err)

	fmt.Println("7. too slow for this caller")
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	_, err = client.Get(short, "SLOW")
	fmt.Println("deadline exceeded:", errors.Is(err, context.DeadlineExceeded))
}
```

### **Run the project**

```
go run ./productclient
go run -race ./productclient
```

Output:

```
1. list computers
   > GET /products?category=computers: 200
[{LAP-1 Laptop computers 74500} {MON-1 Monitor computers 18500}] <nil>
2. an ID with special characters
   > GET /products/A%2FB%201: 200
{A/B 1 Odd ID accessories 10} <nil>
3. a product that doesn't exist
   > GET /products/NOPE: 404
get product NOPE: api: 404 Not Found: no such product
not found: true
4. create
   > POST /products: 201
{KEY-1 Keyboard accessories 2100} <nil>
5. create with a bad price
   > POST /products: 422
status: 422 | message: price must be above 0
6. a server that is restarting
   > GET /products/FLAKY: 503
   > GET /products/FLAKY: 503
   > GET /products/FLAKY: 200
{FLAKY Finally test 1} <nil>
7. too slow for this caller
   > GET /products/SLOW: failed
deadline exceeded: true
```

`go run -race` reports no races.

### **What did we practice?**

- **`do` is the only place** that knows about JSON, headers and status codes. Adding `Delete` takes three lines
- **Request 6 was sent three times**, and the caller noticed nothing. The waits get longer (50ms, 100ms, 200ms), so that a struggling server gets time to recover
- **`Create` isn't retried.** A `POST` that timed out may have succeeded. Real payment APIs solve this with an `Idempotency-Key` header, which lets the server recognise a repeat
- **Retrying stops when `ctx` ends.** In case 7 the request timed out, but it wasn't sent again, because the caller's time was up
- **`errors.Is` with a custom `Is` method:** one error type covers all statuses, and the most common check still reads well
- **`io.LimitReader`** protects your memory if the other side sends something huge
- **`readError` expects surprises.** During an outage you often get an HTML page from a proxy instead of the API's JSON
- **The `*http.Client` is passed in** (Lesson 26), so timeouts and logging are the caller's choice, and tests can replace it

## **10. Common mistakes**

| Mistake                                              | Fix |
| ---------------------------------------------------- | --- |
| `http.Get`, or `http.Client{}` without a timeout     | Set `Timeout`, and pass a `ctx` |
| Treating `err == nil` as success                     | Check `resp.StatusCode` too |
| Forgetting `resp.Body.Close()`                       | `defer` it right after the `err` check |
| `defer resp.Body.Close()` **before** the `err` check | `resp` may be `nil`: panic |
| `defer resp.Body.Close()` inside a loop              | Move the request into its own function |
| A new `Transport` for each request                   | One shared client |
| Joining user input into a URL                        | `url.Values` and `url.PathEscape` |
| Retrying a `POST` automatically                      | Retry only idempotent requests, or use an idempotency key |
| Retrying at once, forever                            | A maximum number of tries, with growing waits |
| `io.ReadAll(resp.Body)` from a server you don't control | `io.LimitReader` |
| Logging the `Authorization` header                   | Never log tokens or passwords |

## **11. Practice exercises**

### **Exercise 1 — Status codes**

Which status code fits each case? (a) A product was created. (b) The JSON can't be parsed. (c) The user isn't logged in. (d) The user is logged in, but isn't an admin. (e) The SKU already exists. (f) A delete worked and there's nothing to return. (g) The database is down for a minute. Which of these would a client retry?

### **Exercise 2 — See it with curl**

Add `select {}` at the end of `main` to keep the practice API running, then use `curl -v` on the printed URL: list the products, get one, and create one. Find the method, status and headers in the output.

### **Exercise 3 — Download a file**

Write `download(ctx context.Context, url, path string) error`. It copies the body into a file **without** loading it into memory, checks the status first, and leaves no half-written file behind when it fails (temp file and rename, Lesson 15). Print the progress every 100KB. (Hint: a small `io.Writer` that counts, and `io.MultiWriter`.)

### **Exercise 4 — Many products at once**

Write `GetMany(ctx, ids []string) ([]Product, error)` for the client. It loads at most 4 products at a time, keeps the input order, and stops at the first error (Lesson 32). Then make a second version that skips products that aren't found.

### **Exercise 5 — Auth transport**

Move the `Authorization` header out of `do` and into an `authTransport`. Use `req.Clone`. Then explain what would go wrong if the client followed a redirect to a **different** website.

### **Exercise 6 — Find the bugs**

This function has at least five problems. Find and fix them:

```go
func search(term string) []Product {
	resp, err := http.Get("https://api.example.com/search?q=" + term)
	defer resp.Body.Close()
	if err != nil {
		log.Fatal(err)
	}
	data, _ := io.ReadAll(resp.Body)
	var products []Product
	json.Unmarshal(data, &products)
	return products
}
```

### **Bonus — Extend the client**

1. Respect the `Retry-After` header on a `429` or `503`
2. Add **jitter**: make each wait randomly longer or shorter. Why does this help when 1,000 clients retry at the same moment?
3. Turn the project into a small command: `products list -category computers`, `products get LAP-1`, `products create ...` (Lesson 19), with exit code 3 for "not found"

## **Phase 5 progress**

**HTTP / REST API**

# **1/7**

- 34\. HTTP Fundamentals & `http.Client` ✅
- 35\. `net/http` Server
- 36\. JSON APIs Done Right
- 37\. Middleware
- 38\. Authentication
- 39\. Server Hardening
- 40\. Routers & Frameworks + Phase 5 capstone

Next lesson — **Lesson 35: `net/http` Server**: the other side of the connection. Handlers, `http.ResponseWriter` and `*http.Request`, routing with Go 1.22's `ServeMux` (`GET /products/{id}`), and `r.PathValue`. You'll understand every line of `api.go`.
