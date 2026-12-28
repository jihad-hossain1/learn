# **Phase 5 — HTTP / REST API**

## **Lesson 35: `net/http` Server**

Phase 5

Lesson 35 of 40 (Phase 5: 2 of 7)

Intermediate

In Lesson 34 you called an API. Now you write one. Go's standard library contains a real, production-quality web server: no Express, no Nginx in front needed to get started. Since Go 1.22 its router also understands methods and path parameters, so most APIs need no framework at all.

The whole server side rests on **one small interface**, `http.Handler`. Once you understand it, middleware, routers and frameworks are all variations of the same idea.

Node.js comparison:

| Express                                    | Go `net/http`                                      |
| ------------------------------------------ | -------------------------------------------------- |
| `const app = express()`                    | `mux := http.NewServeMux()`                        |
| `app.get("/products/:id", fn)`             | `mux.HandleFunc("GET /products/{id}", fn)`         |
| `(req, res) => {}`                         | `func(w http.ResponseWriter, r *http.Request)`     |
| `req.params.id`                            | `r.PathValue("id")`                                |
| `req.query.sort`                           | `r.URL.Query().Get("sort")`                        |
| `req.get("Authorization")`                 | `r.Header.Get("Authorization")`                    |
| `res.status(201).json(p)`                  | `w.WriteHeader(201)`, then `json.NewEncoder(w).Encode(p)` |
| `express.Router()` + `app.use("/api", r)`  | Another mux + `http.StripPrefix`                   |
| One thread, an event loop                  | **One goroutine per request**                      |

The last row matters most. In Express, two handlers never run at the same instant. In Go they do, so everything from Phase 4 applies.

### **What you'll learn**

- The smallest server, and `http.Handler`
- Writing responses in the right order
- Reading the path, query, headers and body
- Routing with `ServeMux`: methods, `{id}`, `{path...}`, `{$}` and which route wins
- Giving handlers what they need, without global variables
- What "one goroutine per request" means for your data
- **Project:** a complete product API that Lesson 34's client can use

## **1. The smallest server**

```go
package main

import (
	"fmt"
	"log"
	"net/http"
)

func main() {
	http.HandleFunc("GET /hello", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, "hello")
	})
	log.Fatal(http.ListenAndServe("localhost:8080", nil))
}
```

Run it, then open http://localhost:8080/hello or use `curl`. Stop it with Ctrl+C.

- `ListenAndServe` **blocks** until the server stops, and always returns a non-nil error, for example when the port is already in use. That's why it's wrapped in `log.Fatal`
- `localhost:8080` accepts connections from your computer only. `:8080` accepts them from the whole network, which you need inside a container

This version is fine for trying things out. It has two weaknesses: it uses a **global** router that any imported package can add routes to, and it has no timeouts. The project avoids both.

## **2. `http.Handler`**

Everything that can answer a request implements this:

```go
type Handler interface {
	ServeHTTP(w http.ResponseWriter, r *http.Request)
}
```

Any type can do it:

```go
type greeter struct{ greeting string }

func (g greeter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	fmt.Fprintln(w, g.greeting)
}
```

Most handlers are plain functions. `http.HandlerFunc` is a function **type** that has a `ServeHTTP` method, so it turns a function into a `Handler` (Lesson 17):

```go
hello := func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, "hello") }
var h http.Handler = http.HandlerFunc(hello) // a conversion, not a call
```

`mux.Handle` takes a `Handler`. `mux.HandleFunc` takes a function and does the conversion for you.

### **A helper for this lesson**

Because a handler is just a value, you can call it **without a server**. This helper uses `net/http/httptest`, and the next sections use it to show results:

```go
// try sends one request straight to a handler, without a network.
func try(h http.Handler, method, target, body string) {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	rec := httptest.NewRecorder() // a ResponseWriter that remembers everything
	h.ServeHTTP(rec, req)
	fmt.Printf("%s %s → %d %s\n", method, target, rec.Code, strings.TrimSpace(rec.Body.String()))
}

try(greeter{"Assalamu alaikum"}, "GET", "/", "")
try(http.HandlerFunc(hello), "GET", "/", "")
```

```
GET / → 200 Assalamu alaikum
GET / → 200 hello
```

It's also how you'll test handlers in Lesson 49.

## **3. Writing a response**

`http.ResponseWriter` has three methods, and the **order** matters: headers, then status, then body.

```go
func created(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json") // 1. headers
	w.WriteHeader(http.StatusCreated)                  // 2. status
	fmt.Fprintln(w, `{"id":"LAP-1"}`)                  // 3. body
}
```

`w` is also an `io.Writer` (Lesson 22), so `fmt.Fprintln`, `json.NewEncoder(w)` and `io.Copy(w, file)` all work with it.

The order matters because the first write to the body **sends** the status and headers. After that, it's too late to change them:

```go
func wrongOrder(w http.ResponseWriter, r *http.Request) {
	fmt.Fprintln(w, `{"id":"LAP-1"}`) // sends status 200 now
	w.Header().Set("Content-Type", "application/json") // ignored
	w.WriteHeader(http.StatusCreated)                  // ignored, with a warning
}
```

What a client receives from each one:

```
created:     201 application/json
wrongOrder:  200 text/plain; charset=utf-8
```

The server's log shows a warning that you should learn to recognise:

```
http: superfluous response.WriteHeader call from main.wrongOrder (main.go:43)
```

If you never call `WriteHeader`, the status is `200`. If you don't set `Content-Type`, Go guesses it from the first bytes. It never guesses JSON, so always set that one yourself.

### **`http.Error` doesn't stop your function**

```go
func report(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") == "" {
		http.Error(w, "please log in", http.StatusUnauthorized)
		// BUG: no return
	}
	fmt.Fprintln(w, "secret report")
}
```

```
GET / → 401 please log in
secret report
```

The status is 401, and the secret was sent anyway. **Every error response needs a `return` after it.** This is one of the most common bugs in Go web code, and the compiler can't see it.

## **4. Reading a request**

```go
func inspect(w http.ResponseWriter, r *http.Request) {
	fmt.Fprintln(w, "method:", r.Method)
	fmt.Fprintln(w, "path:  ", r.URL.Path)
	fmt.Fprintln(w, "sort:  ", r.URL.Query().Get("sort")) // the first value
	fmt.Fprintln(w, "tags:  ", r.URL.Query()["tag"])      // all values
	fmt.Fprintf(w, "page:   %q\n", r.URL.Query().Get("page"))
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "cannot read body", http.StatusBadRequest)
		return
	}
	fmt.Fprintf(w, "body:   %s\n", body)
}

try(http.HandlerFunc(inspect), "POST", "/products?sort=price&tag=new&tag=sale", "hello")
```

```
POST /products?sort=price&tag=new&tag=sale → 200 method: POST
path:   /products
sort:   price
tags:   [new sale]
page:   ""
body:   hello
```

- **A missing value is `""`**, not an error
- **Everything is a string**, so convert and check it yourself:

```go
func page(w http.ResponseWriter, r *http.Request) {
	n := 1 // the default
	if s := r.URL.Query().Get("page"); s != "" {
		var err error
		if n, err = strconv.Atoi(s); err != nil || n < 1 {
			http.Error(w, "page must be a number above 0", http.StatusBadRequest)
			return
		}
	}
	fmt.Fprintln(w, "page", n)
}
```

```
GET / → 200 page 1
GET /?page=3 → 200 page 3
GET /?page=abc → 400 page must be a number above 0
```

- **`r.Context()`** ends when the client disconnects or the handler returns. Pass it to everything slow (Lesson 31)
- The server closes `r.Body` for you. Only **clients** have to close bodies
- `io.ReadAll(r.Body)` with no limit lets anyone fill your memory. Lesson 36 fixes that

## **5. Routing with `ServeMux`**

A `ServeMux` ("multiplexer") is a `Handler` that picks another handler. A pattern has a method, a space, and a path:

```go
// say returns a handler that always answers with the same text.
func say(text string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, text) }
}

mux := http.NewServeMux()
mux.HandleFunc("GET /{$}", say("home"))
mux.HandleFunc("GET /products", say("list"))
mux.HandleFunc("POST /products", say("create"))
mux.HandleFunc("GET /products/{id}", func(w http.ResponseWriter, r *http.Request) {
	fmt.Fprintln(w, "one product:", r.PathValue("id"))
})
mux.HandleFunc("GET /products/new", say("the form for a new product"))
mux.HandleFunc("GET /files/{path...}", func(w http.ResponseWriter, r *http.Request) {
	fmt.Fprintln(w, "file:", r.PathValue("path"))
})
```

```
GET / → 200 home
GET /products → 200 list
POST /products → 200 create
GET /products/LAP-1 → 200 one product: LAP-1
GET /products/new → 200 the form for a new product
GET /files/img/2026/a.png → 200 file: img/2026/a.png
GET /nope → 404 404 page not found
GET /products/ → 404 404 page not found
DELETE /products → 405 Method Not Allowed
```

| Pattern           | Matches |
| ----------------- | --- |
| `GET /products`   | Exactly that path. `GET` also answers `HEAD` |
| `/products`       | That path with **any** method |
| `{id}`            | One path segment, never empty |
| `{path...}`       | The whole rest of the path. Only allowed at the end |
| `/static/`        | Everything **below** `/static/`, because of the final slash |
| `/`               | **Everything** that no other pattern matches |
| `/{$}`            | Only `/` itself |

The last two surprise people. `GET /` is a catch-all, so a typo like `/prodcts` would show your home page with status 200. Use `/{$}` for the home page.

You get the `405` for free, with an `Allow: GET, HEAD, POST` header that tells the client what does work.

### **Which pattern wins?**

**The more specific one**, whatever the order you wrote them in. `/products/new` beats `/products/{id}`. (In Express, the first match wins, so order matters there.)

If neither is more specific, the program **panics at startup**:

```go
mux.HandleFunc("GET /{kind}/new", say("x"))
mux.HandleFunc("GET /products/{id}", say("x"))
```

```
panic: pattern "GET /products/{id}" (registered at .../main.go:142) conflicts with pattern "GET /{kind}/new" (registered at .../main.go:141):
GET /products/{id} and GET /{kind}/new both match some paths, like "/products/new".
But neither is more specific than the other.
```

That's a good thing: you find out when you start the program, not when a customer opens the wrong page.

**Watch the format.** It's one space after the method, and none inside the path.

### **Grouping routes**

A mux is a `Handler`, so you can put one inside another:

```go
api := http.NewServeMux()
api.HandleFunc("GET /products", say("v1 list"))

root := http.NewServeMux()
root.Handle("/api/v1/", http.StripPrefix("/api/v1", api)) // removes the prefix, then asks api
```

```
GET /api/v1/products → 200 v1 list
```

## **6. Giving handlers what they need**

A handler's signature is fixed, so where does the database come from? Not from a global variable. Put it in a struct, and make the handlers **methods**:

```go
type Server struct {
	store Store // an interface (Lesson 26)
}

func (s *Server) handleGet(w http.ResponseWriter, r *http.Request) {
	p, err := s.store.Get(r.PathValue("id"))
	// ...
}

mux.HandleFunc("GET /products/{id}", s.handleGet)
```

`s.handleGet` is a **method value**: a function that remembers its `s`. Tests can create a `Server` with a fake store, and two servers can run side by side.

Use the struct for things that live as long as the **program** (store, logger, config). Things that belong to one **request** (the user, the request ID) go in the request's context. Never store a request's data in the struct: other requests are using it at the same moment.

## **7. One goroutine per request**

The server starts a goroutine for every connection, so handlers run **at the same time**. Shared data needs protection:

```go
type counterServer struct{ visits atomic.Int64 }

func (s *counterServer) handleVisit(w http.ResponseWriter, r *http.Request) {
	fmt.Fprintln(w, "visit", s.visits.Add(1))
}
```

After 100 requests from 100 goroutines:

```
visits: 100
```

With a plain `int` and `visits++`, some visits would get lost. With a plain **map**, the server could crash with `fatal error: concurrent map writes` (Lesson 33). In development, run your server with `go run -race .`.

**Panics:** `net/http` recovers a panic in a handler. It logs the stack, drops that connection, and keeps serving everyone else. But that covers only the handler's **own** goroutine. If your handler starts another one with `go` and **that** panics, the whole server dies (Lesson 27).

**Slow handlers don't block others.** You can call a database for 200ms and other requests carry on. You don't need `async`/`await`, and you rarely need `go` inside a handler.

## **8. Practical project — Product API**

The server side of Lesson 34's practice API, extended to full CRUD:

| Route                   | Does              | Success | Errors |
| ----------------------- | ----------------- | ------- | --- |
| `GET /health`           | "I'm alive"       | 200     | |
| `GET /products`         | List; `?category=` and `?sort=price` | 200 | 400 |
| `POST /products`        | Create            | 201 + `Location` | 400, 409, 422 |
| `GET /products/{id}`    | Get one           | 200     | 404 |
| `PUT /products/{id}`    | Replace           | 200     | 400, 404, 422 |
| `DELETE /products/{id}` | Delete            | 204     | 404 |

```
mkdir productapi
```

**`productapi/store.go`** — the data, with no idea that HTTP exists

```go
package main

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
)

type Product struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Category string `json:"category"`
	Price    int    `json:"price"`
}

var (
	ErrNotFound = errors.New("no such product")
	ErrExists   = errors.New("product already exists")
)

// MemoryStore keeps products in a map. Every request runs in its own
// goroutine, so every access needs the lock.
type MemoryStore struct {
	mu       sync.RWMutex
	products map[string]Product
}

func NewMemoryStore(products ...Product) *MemoryStore {
	s := &MemoryStore{products: map[string]Product{}}
	for _, p := range products {
		s.products[p.ID] = p
	}
	return s
}

// List returns products sorted by ID. An empty category means all of them.
func (s *MemoryStore) List(category string) []Product {
	s.mu.RLock()
	all := slices.Collect(maps.Values(s.products))
	s.mu.RUnlock()

	found := []Product{} // not nil, so that JSON shows [] and not null
	for _, p := range all {
		if category == "" || p.Category == category {
			found = append(found, p)
		}
	}
	slices.SortFunc(found, func(a, b Product) int { return strings.Compare(a.ID, b.ID) })
	return found
}

func (s *MemoryStore) Get(id string) (Product, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.products[id]
	if !ok {
		return Product{}, ErrNotFound
	}
	return p, nil
}

// Create checks and adds under ONE lock (Lesson 33: check-then-act).
func (s *MemoryStore) Create(p Product) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.products[p.ID]; ok {
		return ErrExists
	}
	s.products[p.ID] = p
	return nil
}

func (s *MemoryStore) Update(p Product) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.products[p.ID]; !ok {
		return ErrNotFound
	}
	s.products[p.ID] = p
	return nil
}

func (s *MemoryStore) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.products[id]; !ok {
		return ErrNotFound
	}
	delete(s.products, id)
	return nil
}
```

**`productapi/server.go`** — HTTP, with no idea how the data is stored

```go
package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"slices"
)

// Store is what the server needs. MemoryStore has it now; a PostgreSQL
// version comes in Phase 6.
type Store interface {
	List(category string) []Product
	Get(id string) (Product, error)
	Create(p Product) error
	Update(p Product) error
	Delete(id string) error
}

type Server struct {
	store Store
}

func NewServer(store Store) *Server {
	return &Server{store: store}
}

// Routes is the table of contents of the API.
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("GET /products", s.handleList)
	mux.HandleFunc("POST /products", s.handleCreate)
	mux.HandleFunc("GET /products/{id}", s.handleGet)
	mux.HandleFunc("PUT /products/{id}", s.handleUpdate)
	mux.HandleFunc("DELETE /products/{id}", s.handleDelete)
	return mux
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// GET /products?category=computers&sort=price
func (s *Server) handleList(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	products := s.store.List(query.Get("category"))

	switch query.Get("sort") {
	case "", "id": // the store already sorts by ID
	case "price":
		slices.SortStableFunc(products, func(a, b Product) int { return cmp.Compare(a.Price, b.Price) })
	default:
		writeError(w, http.StatusBadRequest, "sort must be id or price")
		return
	}
	writeJSON(w, http.StatusOK, products)
}

func (s *Server) handleGet(w http.ResponseWriter, r *http.Request) {
	p, err := s.store.Get(r.PathValue("id"))
	if err != nil {
		writeStoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) handleCreate(w http.ResponseWriter, r *http.Request) {
	var p Product
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if p.ID == "" || p.Name == "" || p.Price <= 0 {
		writeError(w, http.StatusUnprocessableEntity, "id, name and a price above 0 are required")
		return
	}
	if err := s.store.Create(p); err != nil {
		writeStoreError(w, r, err)
		return
	}
	w.Header().Set("Location", "/products/"+url.PathEscape(p.ID))
	writeJSON(w, http.StatusCreated, p)
}

func (s *Server) handleUpdate(w http.ResponseWriter, r *http.Request) {
	var p Product
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	p.ID = r.PathValue("id") // the URL decides which product, not the body
	if p.Name == "" || p.Price <= 0 {
		writeError(w, http.StatusUnprocessableEntity, "name and a price above 0 are required")
		return
	}
	if err := s.store.Update(p); err != nil {
		writeStoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) handleDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.store.Delete(r.PathValue("id")); err != nil {
		writeStoreError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent) // 204: it worked, no body
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Println("write response:", err) // too late to change the status
	}
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

// writeStoreError turns the store's errors into status codes, in one place.
func writeStoreError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, ErrExists):
		writeError(w, http.StatusConflict, err.Error())
	default:
		log.Printf("%s %s: %v", r.Method, r.URL.Path, err) // details for us
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}
```

**`productapi/main.go`** — puts the parts together

```go
package main

import (
	"flag"
	"log"
	"net/http"
	"time"
)

func main() {
	addr := flag.String("addr", "localhost:8080", "address to listen on")
	flag.Parse()

	store := NewMemoryStore(
		Product{"LAP-1", "Laptop", "computers", 74500},
		Product{"MON-1", "Monitor", "computers", 18500},
		Product{"MOU-1", "Mouse", "accessories", 850},
	)

	server := &http.Server{
		Addr:              *addr,
		Handler:           NewServer(store).Routes(),
		ReadHeaderTimeout: 5 * time.Second, // more timeouts in Lesson 39
	}
	log.Println("listening on http://" + *addr)
	log.Fatal(server.ListenAndServe())
}
```

### **Run the project**

```
go run -race ./productapi
```

(If port 8080 is taken: `go run -race ./productapi -addr localhost:8090`.)

Then in another terminal:

```
$ curl -i http://localhost:8080/products/LAP-1
HTTP/1.1 200 OK
Content-Type: application/json
Date: Mon, 28 Dec 2026 10:16:20 GMT
Content-Length: 68

{"id":"LAP-1","name":"Laptop","category":"computers","price":74500}

$ curl "http://localhost:8080/products?category=computers&sort=price"
[{"id":"MON-1","name":"Monitor","category":"computers","price":18500},{"id":"LAP-1","name":"Laptop","category":"computers","price":74500}]

$ curl -i -X POST http://localhost:8080/products -d '{"id":"KEY-1","name":"Keyboard","category":"accessories","price":2100}'
HTTP/1.1 201 Created
Content-Type: application/json
Location: /products/KEY-1
Date: Mon, 28 Dec 2026 10:16:20 GMT
Content-Length: 71

{"id":"KEY-1","name":"Keyboard","category":"accessories","price":2100}

$ curl -X POST http://localhost:8080/products -d '{"id":"KEY-1","name":"Keyboard","price":2100}'
{"error":"product already exists"}

$ curl -X PUT http://localhost:8080/products/KEY-1 -d '{"name":"Keyboard Pro","category":"accessories","price":2900}'
{"id":"KEY-1","name":"Keyboard Pro","category":"accessories","price":2900}

$ curl -i -X DELETE http://localhost:8080/products/KEY-1
HTTP/1.1 204 No Content
Date: Mon, 28 Dec 2026 10:16:20 GMT

$ curl http://localhost:8080/products/KEY-1
{"error":"no such product"}

$ curl -X POST http://localhost:8080/products -d '{oops'
{"error":"invalid JSON"}

$ curl -X POST http://localhost:8080/products -d '{"id":"X"}'
{"error":"id, name and a price above 0 are required"}

$ curl "http://localhost:8080/products?sort=color"
{"error":"sort must be id or price"}

$ curl -i -X PATCH http://localhost:8080/products/LAP-1
HTTP/1.1 405 Method Not Allowed
Allow: DELETE, GET, HEAD, PUT
Content-Type: text/plain; charset=utf-8
X-Content-Type-Options: nosniff
Date: Mon, 28 Dec 2026 10:16:20 GMT
Content-Length: 19

Method Not Allowed

$ curl "http://localhost:8080/products?category=none"
[]
```

### **Use Lesson 34's client**

Both lessons use the same URLs and JSON, so your client works with this server **without any changes**. Copy `client.go` from Lesson 34's project into a new folder, add the `Product` type, and point it here:

```go
c := NewClient("http://localhost:8080", "", &http.Client{Timeout: 2 * time.Second})
fmt.Println(c.List(context.Background(), "computers"))
```

```
[{LAP-1 Laptop computers 74500} {MON-1 Monitor computers 18500}] <nil>
```

This server was also tested with 100 goroutines creating products at once, using 50 different IDs twice each. Exactly 50 were stored, and `-race` reported nothing.

### **What did we practice?**

- **`Routes()` is a table of contents.** Anyone can see the whole API in one place
- **Three layers:** the store knows data, the server knows HTTP, and `main` connects them. In Phase 6 only the store changes
- **`writeStoreError` maps errors to status codes once**, not in every handler. Unknown errors are **logged** in full, but the client only sees `internal error`. A database error message could reveal table names or passwords
- **`Create` checks and adds under one lock.** Checking with `Get` first and then adding would be Lesson 33's check-then-act bug
- **`found := []Product{}`** makes an empty list `[]` in JSON. A nil slice would become `null`, and many clients break on that
- **In `PUT`, the ID comes from the URL**, so a different ID in the body can't change the wrong product
- **An unknown `sort` is a 400**, not silently ignored. That helps whoever is calling your API

### **What's still missing?**

A misspelled field (`"prise": 100`) is ignored without a word, a 10GB body would be read, and "invalid JSON" doesn't say what's wrong. The router's own `405` is plain text while our errors are JSON. That's Lesson 36.

## **9. Common mistakes**

| Mistake                                             | Fix |
| --------------------------------------------------- | --- |
| No `return` after an error response                 | `writeError(...)` and `return`, always together |
| Setting headers after `WriteHeader` or a write      | Headers → status → body |
| `WriteHeader` called twice                          | Usually a missing `return` |
| `GET /` for the home page                           | `GET /{$}` |
| Go older than 1.22 in `go.mod`                      | `GET /x` and `{id}` don't work as patterns. Use `go 1.22` or newer |
| `r.PathValue("ID")` for `{id}`                      | Names must match exactly. A wrong one returns `""` |
| An unprotected map or counter in the server struct  | Mutex or atomic, and run with `-race` |
| Using `w` or `r` in a goroutine after the handler returns | Copy what you need first |
| Using `r.Context()` for work that must outlive the request | `context.WithoutCancel` plus a timeout (Lesson 31) |
| Sending `err.Error()` for a 500                     | Log it, and send a general message |
| Returning `null` for an empty list                  | Start with `[]Product{}` |

## **10. Practice exercises**

### **Exercise 1 — Temperature**

Write `GET /convert?from=c&value=36.6`, which answers in Fahrenheit, and `from=f` for the other way round. A missing or invalid value gives a 400 with a useful message. Check four cases with `try`.

### **Exercise 2 — Predict the route**

With these patterns, which one answers each request? Write down your answers before running it.

```go
"GET /"   "GET /{$}"   "GET /shop/{category}"   "GET /shop/{category}/{id}"
"GET /shop/sale"   "/shop/sale/{path...}"
```

`GET /`, `GET /about`, `GET /shop/phones`, `GET /shop/sale`, `POST /shop/sale`, `GET /shop/sale/12`, `HEAD /shop/phones/7`

### **Exercise 3 — URL shortener**

`POST /links` with `{"url": "https://go.dev"}` returns a short code. `GET /{code}` redirects there with `http.Redirect`. `GET /links/{code}/stats` returns the number of visits. Allow only `http` and `https` URLs. Test it with 100 parallel requests under `-race`.

### **Exercise 4 — Adjust the stock**

Add a `Stock` field and `POST /products/{id}/stock` with `{"change": -3}`. The stock may never go below 0: answer 409 instead. Do it safely with one store method, then prove it: with a stock of 10, send 50 parallel requests of `-1`. Exactly 10 must succeed.

### **Exercise 5 — Paging**

Add `?page=2&limit=10` to `GET /products` (default limit 20, maximum 100). Put the total number in an `X-Total-Count` header. What should a page past the end return?

### **Exercise 6 — Find the bugs**

There are at least five problems:

```go
var products = map[string]Product{}

func handleCreate(w http.ResponseWriter, r *http.Request) {
	var p Product
	err := json.NewDecoder(r.Body).Decode(&p)
	if err != nil {
		http.Error(w, err.Error(), 500)
	}
	products[p.ID] = p
	json.NewEncoder(w).Encode(p)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
}
```

### **Bonus — Extend the API**

1. Save the products to a JSON file by writing a second `Store` (Phase 3 capstone). `server.go` must not change
2. Add `GET /products/{id}/events`, which sends a line every second until the client disconnects. Use `http.NewResponseController(w).Flush()` and `r.Context()`, then watch it with `curl -N`
3. Serve a small HTML page at `GET /{$}` that lists the products, using `html/template`. Why not `fmt.Fprintf`? (Try a product named `<script>alert(1)</script>`)

## **Phase 5 progress**

**HTTP / REST API**

# **2/7**

- 34\. HTTP Fundamentals & `http.Client` ✅
- 35\. `net/http` Server ✅
- 36\. JSON APIs Done Right
- 37\. Middleware
- 38\. Authentication
- 39\. Server Hardening
- 40\. Routers & Frameworks + Phase 5 capstone

Next lesson — **Lesson 36: JSON APIs Done Right**: limiting the body with `MaxBytesReader`, rejecting unknown fields, telling the client exactly which fields are wrong, and one consistent error format for the whole API.
