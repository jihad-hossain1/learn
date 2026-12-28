# **Phase 5 — HTTP / REST API**

## **Lesson 36: JSON APIs Done Right**

Phase 5

Lesson 36 of 40 (Phase 5: 3 of 7)

Intermediate → Advanced

Lesson 35's API works as long as everybody uses it correctly. Nobody does. Clients misspell fields, send text instead of numbers, forget values, and sometimes attack you on purpose.

A good API does two things with bad input: it **refuses** it, and it **says exactly what's wrong**. The first protects your data. The second saves hours for everyone who has to use your API, including you.

Node.js comparison:

| Node.js / Express                               | Go                                              |
| ----------------------------------------------- | ----------------------------------------------- |
| `express.json({ limit: "64kb" })`               | `http.MaxBytesReader(w, r.Body, 64<<10)`        |
| Zod `z.object({...}).strict()`                  | A request struct + `dec.DisallowUnknownFields()` |
| Zod / Joi rules                                 | A `validate()` method in plain Go               |
| `field === undefined`                           | A pointer field that is `nil`                   |
| `next(err)` + error middleware                  | Handlers that **return** an error, and one `writeError` |
| `res.json(x)` fails halfway                     | Encode first, then send                         |

### **What you'll learn**

- What `json.Decode` silently accepts
- One error format for the whole API
- Reading JSON strictly, with helpful messages
- Why request types and stored types should be different
- Telling "missing" from "zero", and doing `PATCH` correctly
- Validation that reports every problem at once
- Handlers that return errors
- **Project:** Lesson 35's API, made strict

## **1. What `Decode` silently accepts**

```go
type Product struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Price int    `json:"price"`
}

func naive(body string) {
	var p Product
	err := json.NewDecoder(strings.NewReader(body)).Decode(&p)
	fmt.Printf("%-42s → %+v, err: %v\n", body, p, err)
}

naive(`{"id":"LAP-1","name":"Laptop","prise":500}`)
naive(`{"id":"LAP-1"} {"id":"LAP-2"}`)
naive(`{"id":"LAP-1","price":"500"}`)
naive(`{"ID":"LAP-1","PRICE":500}`)
naive(`null`)
```

```
{"id":"LAP-1","name":"Laptop","prise":500} → {ID:LAP-1 Name:Laptop Price:0}, err: <nil>
{"id":"LAP-1"} {"id":"LAP-2"}              → {ID:LAP-1 Name: Price:0}, err: <nil>
{"id":"LAP-1","price":"500"}               → {ID:LAP-1 Name: Price:0}, err: json: cannot unmarshal string into Go struct field Product.price of type int
{"ID":"LAP-1","PRICE":500}                 → {ID:LAP-1 Name: Price:500}, err: <nil>
null                                       → {ID: Name: Price:0}, err: <nil>
```

Only one of the five gives an error, and that message shows Go types to your client. The dangerous one is the first: a typo in `price` creates a **free laptop**.

(The fourth is just good to know: field names match in upper or lower case.)

And without a limit, the decoder keeps reading as long as the client keeps sending.

## **2. One error format**

Decide this first, because everything else uses it. Every error from this API looks like this:

```json
{
  "error": "some fields are not valid",
  "code": "invalid_fields",
  "fields": {"price": "must be above 0", "name": "is required"}
}
```

| Field    | For whom | Rule |
| -------- | -------- | --- |
| `error`  | People   | You may reword it at any time |
| `code`   | Programs | **Never changes**. Clients write `if code === "already_exists"` |
| `fields` | Forms    | Only there when specific fields are wrong |

`error` is still a string, as in Lesson 35, and the rest is **added**. So old clients keep working, including the one from Lesson 34. Adding fields is safe, while renaming or removing them breaks people.

(There's also a standard format, RFC 9457 "Problem Details". It's a good choice for a public API. What matters most is that you pick **one**.)

As a Go type, it's simply an error:

```go
type APIError struct {
	Status  int               `json:"-"` // sent as the HTTP status, not in the body
	Message string            `json:"error"`
	Code    string            `json:"code"`
	Fields  map[string]string `json:"fields,omitempty"`
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%d %s: %s", e.Status, e.Code, e.Message)
}
```

## **3. Reading JSON strictly**

Every handler needs the same steps, so write them **once**, as a generic function (Lesson 25): `readJSON[T]`. The full version is in the project. The core of it:

```go
dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)) // 1. a size limit
dec.DisallowUnknownFields()                                     // 2. no typos
if err := dec.Decode(&v); err != nil {
	return v, decodeError(err) // 3. a message the client can use
}
if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) { // 4. nothing may follow
	return v, newError(http.StatusBadRequest, "invalid_json", "the body must contain one JSON object")
}
```

- **`http.MaxBytesReader`** is better here than `io.LimitReader`. It gives a clear error (`*http.MaxBytesError`) instead of quietly cutting the body off, and it closes the connection so that the client stops sending
- **`DisallowUnknownFields`** turns `"prise"` into an error
- **The second `Decode`** must find the end of the body

`decodeError` then uses `errors.As` to translate each kind of error:

| Problem                    | Go error                        | Answer |
| -------------------------- | ------------------------------- | --- |
| Empty body                 | `io.EOF`                        | 400 `the body is empty` |
| Cut off                    | `io.ErrUnexpectedEOF`           | 400 `the JSON ends too early` |
| Broken syntax              | `*json.SyntaxError`             | 400 `invalid JSON at character 15` |
| Text instead of a number   | `*json.UnmarshalTypeError`      | 422 `price: must be a whole number` |
| Unknown field              | Only a text, no type            | 422 `prise: unknown field` |
| Too large                  | `*http.MaxBytesError`           | 413 |
| Wrong `Content-Type`       | (checked by us)                 | 415 |

**400 or 422?** Here `400` means "I can't read this", and `422` means "I can read it, but the values are wrong". Many good APIs use 400 for both. Choose one way and stick to it.

> **Strict as a server, relaxed as a client.** When you **receive** requests, reject unknown fields. When you read someone else's **responses**, ignore them, or your program breaks on the day they add a field.

## **4. Separate request types from stored types**

It's tempting to decode straight into the type you store. Look at what that allows:

```go
type User struct {
	Name    string `json:"name"`
	IsAdmin bool   `json:"isAdmin"`
}

u := User{Name: "Rahim"}
json.Unmarshal([]byte(`{"name":"Rahim","isAdmin":true}`), &u) // sent by the user
fmt.Printf("%+v\n", u)
```

```
{Name:Rahim IsAdmin:true}
```

The user made themselves an admin. This attack is called **mass assignment**, and it has hit big companies. The fix is a type that contains **only what a client may send**:

```go
type UpdateProfileRequest struct {
	Name string `json:"name"`
}
```

With `DisallowUnknownFields`, sending `isAdmin` is now an error. In the project, `ProductRequest` has no `createdAt`, because the server sets it.

The same goes for **responses**. Never send a stored `User` with a `PasswordHash` field and hope the `json:"-"` tag is there.

## **5. "Missing" is not "zero"**

Did the client send `"stock": 0`, or no stock at all? With an `int`, both give `0`. With a **pointer**, you can tell:

```go
type PatchRequest struct {
	Name  *string `json:"name"`
	Stock *int    `json:"stock"`
}

for _, body := range []string{`{}`, `{"stock":0}`, `{"stock":null}`} {
	var req PatchRequest
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		fmt.Println(err)
		return
	}
	if req.Stock == nil {
		fmt.Println(body, "→ leave the stock alone")
	} else {
		fmt.Println(body, "→ set the stock to", *req.Stock)
	}
}
```

```
{} → leave the stock alone
{"stock":0} → set the stock to 0
{"stock":null} → leave the stock alone
```

(`null` looks the same as missing. That's fine for most APIs.)

This is what separates the two update methods:

| Method  | Meaning                            | A missing field |
| ------- | ---------------------------------- | --- |
| `PUT`   | Replace the whole product          | Is an error |
| `PATCH` | Change only what I'm sending       | Stays as it is |

Without the check, a `PUT` that forgets `stock` would quietly set it to 0. Use pointers only in **request** types. In the rest of your program they just add nil checks.

## **6. Validation**

Decoding checks the **shape**, and validation checks the **meaning**. You don't need a library. A small helper that collects problems is enough:

```go
type problems map[string]string

func (p problems) check(ok bool, field, message string) {
	if _, exists := p[field]; !ok && !exists { // keep the first message
		p[field] = message
	}
}
```

The rules then read almost like a specification:

```go
bad := problems{}
bad.check(p.Name != "", "name", "is required")
bad.check(utf8.RuneCountInString(p.Name) <= 100, "name", "must be at most 100 characters")
bad.check(p.Price > 0, "price", "must be above 0")
bad.check(p.Stock >= 0, "stock", "must not be negative")
```

- **Report everything at once.** Nobody likes fixing one field, only to learn about the next
- **Count characters, not bytes** (Lesson 11). `len("ল্যাপটপ")` is much more than the number of letters
- **Clean first, then check.** Use `strings.TrimSpace` before testing for empty, or `"   "` is a valid name
- **Always set a maximum**, for text, for lists and for numbers

**Watch out for the nil trap** (Lesson 21). A function that returns `error` must return a plain `nil` when all is well. If it returned an empty `*APIError` variable instead, `err != nil` would be **true**. That's why `problems.err()` has an explicit `return nil`.

Some rules can't be checked here. "The ID isn't taken" is something only the store knows, at the moment it saves. That's why it's a 409 from `store.Create`.

## **7. Handlers that return errors**

In Lesson 35, every error needed two lines, and forgetting `return` was a serious bug. Let handlers **return** the error instead:

```go
type handler func(w http.ResponseWriter, r *http.Request) error

func (h handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := h(w, r); err != nil {
		writeError(w, r, err)
	}
}
```

`handler` has a `ServeHTTP` method, so it **is** an `http.Handler`, by the same trick as `http.HandlerFunc`. Handlers now look like ordinary Go:

```go
func (s *Server) handleGet(w http.ResponseWriter, r *http.Request) error {
	p, err := s.store.Get(r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, p)
}

mux.Handle("GET /products/{id}", handler(s.handleGet)) // Handle, not HandleFunc
```

`writeError` is the **only** place that turns errors into responses. An error it doesn't know becomes a logged 500 with a general message, so a new kind of error can never leak details by accident.

One rule: writing the response is the **last** thing a handler does. If it returned an error after that, a second response would be added to the first.

## **8. Details in responses**

```go
type Order struct {
	Note      string    `json:"note,omitempty"`
	PaidAt    time.Time `json:"paidAt,omitzero"`
	CreatedAt time.Time `json:"createdAt"`
	Items     []string  `json:"items"`
}

o := Order{CreatedAt: time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)}
```

```
{"createdAt":"2026-12-28T10:00:00Z","items":null}
```

- **`omitempty`** doesn't work for `time.Time`, because a struct is never "empty". Use **`omitzero`** (Go 1.24), or you'll send the year 0001
- **`"items": null`** comes from the nil slice. Start with `[]string{}` to get `[]`
- **Times:** send UTC. `time.Time` uses the standard RFC 3339 format by itself
- **Money:** whole numbers of the smallest unit you use, never `float64`
- **Big IDs:** JavaScript loses precision above 2^53, so send large `int64` IDs as strings
- **Encode before you send.** `json.NewEncoder(w).Encode(v)` after `WriteHeader(200)` can't report a problem any more. `json.Marshal` first, then write, still can

## **9. Practical project — Product API, strict version**

The same API, with everything from this lesson plus `PATCH`, a `stock` and a `createdAt`.

```
mkdir productapi
```

| File         | Contains |
| ------------ | --- |
| `errors.go`  | `APIError`, the `handler` type and `writeError` |
| `json.go`    | `readJSON` and `writeJSON` |
| `product.go` | The three types, and the validation rules |
| `store.go`   | The memory store, now with a safe `Update` |
| `server.go`  | Routes and handlers |
| `router.go`  | JSON answers for the router's own 404 and 405 |
| `main.go`    | Starts everything |

**`productapi/errors.go`**

```go
package main

import (
	"errors"
	"fmt"
	"log"
	"net/http"
)

// APIError is the one format for every error this API sends.
type APIError struct {
	Status  int               `json:"-"`
	Message string            `json:"error"`            // for people
	Code    string            `json:"code"`             // for programs: never changes
	Fields  map[string]string `json:"fields,omitempty"` // field name → problem
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%d %s: %s", e.Status, e.Code, e.Message)
}

func newError(status int, code, message string) *APIError {
	return &APIError{Status: status, Code: code, Message: message}
}

// handler is a handler function that can return an error.
type handler func(w http.ResponseWriter, r *http.Request) error

func (h handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := h(w, r); err != nil {
		writeError(w, r, err)
	}
}

// writeError is the only place where errors become responses.
func writeError(w http.ResponseWriter, r *http.Request, err error) {
	var apiErr *APIError
	switch {
	case errors.As(err, &apiErr): // already in the right form
	case errors.Is(err, ErrNotFound):
		apiErr = newError(http.StatusNotFound, "not_found", "no such product")
	case errors.Is(err, ErrExists):
		apiErr = newError(http.StatusConflict, "already_exists", "a product with this id already exists")
	default:
		log.Printf("ERROR %s %s: %v", r.Method, r.URL.Path, err) // details for us
		apiErr = newError(http.StatusInternalServerError, "internal", "internal error")
	}
	if err := writeJSON(w, apiErr.Status, apiErr); err != nil {
		log.Println("write error response:", err)
	}
}
```

**`productapi/json.go`**

```go
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"reflect"
	"strings"
)

const maxBody = 64 << 10 // 64 KiB is plenty for a product

// readJSON decodes the request body into a T, strictly. Every error it
// returns is an *APIError that tells the client what to fix.
func readJSON[T any](w http.ResponseWriter, r *http.Request) (T, error) {
	var v T
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaType != "application/json" {
		return v, newError(http.StatusUnsupportedMediaType, "unsupported_media_type",
			"Content-Type must be application/json")
	}

	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return v, decodeError(err)
	}
	// There must be nothing after the first value.
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return v, decodeError(err)
		}
		return v, newError(http.StatusBadRequest, "invalid_json", "the body must contain one JSON object")
	}
	return v, nil
}

// decodeError translates the decoder's errors for the client.
func decodeError(err error) error {
	var (
		syntaxErr *json.SyntaxError
		typeErr   *json.UnmarshalTypeError
		tooLarge  *http.MaxBytesError
	)
	switch {
	case errors.Is(err, io.EOF):
		return newError(http.StatusBadRequest, "invalid_json", "the body is empty")
	case errors.Is(err, io.ErrUnexpectedEOF):
		return newError(http.StatusBadRequest, "invalid_json", "the JSON ends too early")
	case errors.As(err, &syntaxErr):
		return newError(http.StatusBadRequest, "invalid_json",
			fmt.Sprintf("invalid JSON at character %d", syntaxErr.Offset))
	case errors.As(err, &tooLarge):
		return newError(http.StatusRequestEntityTooLarge, "too_large",
			fmt.Sprintf("the body must not be larger than %d bytes", tooLarge.Limit))
	case errors.As(err, &typeErr) && typeErr.Field != "":
		return invalid(map[string]string{typeErr.Field: "must be " + typeName(typeErr.Type)})
	}
	// encoding/json has no error type for unknown fields, only this text.
	if name, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
		return invalid(map[string]string{strings.Trim(name, `"`): "unknown field"})
	}
	return newError(http.StatusBadRequest, "invalid_json", "the body must contain one JSON object")
}

// typeName avoids showing Go type names to clients.
func typeName(t reflect.Type) string {
	switch t.Kind() {
	case reflect.Int, reflect.Int64:
		return "a whole number"
	case reflect.Float64:
		return "a number"
	case reflect.String:
		return "text"
	case reflect.Bool:
		return "true or false"
	}
	return "a different type"
}

// writeJSON encodes v BEFORE sending anything, so that an encoding error can
// still become a 500.
func writeJSON(w http.ResponseWriter, status int, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encode response: %w", err)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, err := w.Write(append(data, '\n')); err != nil {
		log.Println("send response:", err) // the client has probably gone
	}
	return nil
}
```

**`productapi/product.go`**

```go
package main

import (
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Product is what we store and send.
type Product struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Category  string    `json:"category"`
	Price     int       `json:"price"` // whole taka
	Stock     int       `json:"stock"`
	CreatedAt time.Time `json:"createdAt"` // set by the server, never by a client
}

// ProductRequest is what a client may send for POST and PUT.
type ProductRequest struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Category string `json:"category"`
	Price    int    `json:"price"`
	Stock    *int   `json:"stock"` // a pointer, to tell "missing" from 0
}

// PatchRequest changes only the fields that are present.
type PatchRequest struct {
	Name     *string `json:"name"`
	Category *string `json:"category"`
	Price    *int    `json:"price"`
	Stock    *int    `json:"stock"`
}

var (
	idPattern  = regexp.MustCompile(`^[A-Z0-9]+(-[A-Z0-9]+)*$`)
	categories = []string{"accessories", "computers", "phones"}
)

// problems collects one message per field.
type problems map[string]string

func (p problems) check(ok bool, field, message string) {
	if _, exists := p[field]; !ok && !exists { // keep the first message
		p[field] = message
	}
}

func (p problems) err() error {
	if len(p) == 0 {
		return nil // a real nil, not an empty map
	}
	return invalid(p)
}

func invalid(fields map[string]string) *APIError {
	e := newError(http.StatusUnprocessableEntity, "invalid_fields", "some fields are not valid")
	e.Fields = fields
	return e
}

// validate holds the business rules. They apply to every product, whether
// it was just created, replaced or patched.
func (p Product) validate() error {
	bad := problems{}
	bad.check(p.ID != "", "id", "is required")
	bad.check(idPattern.MatchString(p.ID), "id", "may only contain A-Z, 0-9 and single dashes")
	bad.check(len(p.ID) <= 20, "id", "must be at most 20 characters")
	bad.check(p.Name != "", "name", "is required")
	bad.check(utf8.RuneCountInString(p.Name) <= 100, "name", "must be at most 100 characters")
	bad.check(slices.Contains(categories, p.Category), "category",
		"must be one of: "+strings.Join(categories, ", "))
	bad.check(p.Price > 0, "price", "must be above 0")
	bad.check(p.Stock >= 0, "stock", "must not be negative")
	return bad.err()
}
```

**`productapi/store.go`**

```go
package main

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
)

var (
	ErrNotFound = errors.New("no such product")
	ErrExists   = errors.New("product already exists")
)

type MemoryStore struct {
	mu       sync.RWMutex
	products map[string]Product
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{products: map[string]Product{}}
}

func (s *MemoryStore) List(category string) ([]Product, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	found := []Product{}
	for p := range maps.Values(s.products) {
		if category == "" || p.Category == category {
			found = append(found, p)
		}
	}
	slices.SortFunc(found, func(a, b Product) int { return strings.Compare(a.ID, b.ID) })
	return found, nil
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

func (s *MemoryStore) Create(p Product) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.products[p.ID]; ok {
		return ErrExists
	}
	s.products[p.ID] = p
	return nil
}

// Update reads, changes and saves under ONE lock, so two updates at the same
// time can't overwrite each other. If change returns an error, nothing is saved.
func (s *MemoryStore) Update(id string, change func(*Product) error) (Product, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.products[id]
	if !ok {
		return Product{}, ErrNotFound
	}
	if err := change(&p); err != nil { // p is a copy
		return Product{}, err
	}
	s.products[id] = p
	return p, nil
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

**`productapi/server.go`**

```go
package main

import (
	"net/http"
	"net/url"
	"strings"
	"time"
)

type Store interface {
	List(category string) ([]Product, error)
	Get(id string) (Product, error)
	Create(p Product) error
	Update(id string, change func(*Product) error) (Product, error)
	Delete(id string) error
}

type Server struct {
	store Store
	now   func() time.Time
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /products", handler(s.handleList))
	mux.Handle("POST /products", handler(s.handleCreate))
	mux.Handle("GET /products/{id}", handler(s.handleGet))
	mux.Handle("PUT /products/{id}", handler(s.handleReplace))
	mux.Handle("PATCH /products/{id}", handler(s.handlePatch))
	mux.Handle("DELETE /products/{id}", handler(s.handleDelete))
	return jsonErrors(mux)
}

func (s *Server) handleList(w http.ResponseWriter, r *http.Request) error {
	products, err := s.store.List(r.URL.Query().Get("category"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, products)
}

func (s *Server) handleGet(w http.ResponseWriter, r *http.Request) error {
	p, err := s.store.Get(r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, p)
}

func (s *Server) handleCreate(w http.ResponseWriter, r *http.Request) error {
	req, err := readJSON[ProductRequest](w, r)
	if err != nil {
		return err
	}
	p := Product{
		ID:        req.ID,
		Name:      strings.TrimSpace(req.Name),
		Category:  req.Category,
		Price:     req.Price,
		CreatedAt: s.now().UTC(),
	}
	if req.Stock != nil { // optional here: a new product may start at 0
		p.Stock = *req.Stock
	}
	if err := p.validate(); err != nil {
		return err
	}
	if err := s.store.Create(p); err != nil {
		return err
	}
	w.Header().Set("Location", "/products/"+url.PathEscape(p.ID))
	return writeJSON(w, http.StatusCreated, p)
}

// PUT replaces the whole product, so every field must be there.
func (s *Server) handleReplace(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	req, err := readJSON[ProductRequest](w, r)
	if err != nil {
		return err
	}
	bad := problems{}
	bad.check(req.ID == "" || req.ID == id, "id", "must be the same as in the URL")
	bad.check(req.Stock != nil, "stock", "is required")
	if err := bad.err(); err != nil {
		return err
	}
	p, err := s.store.Update(id, func(p *Product) error {
		p.Name = strings.TrimSpace(req.Name)
		p.Category = req.Category
		p.Price = req.Price
		p.Stock = *req.Stock
		return p.validate()
	})
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, p)
}

func (s *Server) handlePatch(w http.ResponseWriter, r *http.Request) error {
	req, err := readJSON[PatchRequest](w, r)
	if err != nil {
		return err
	}
	p, err := s.store.Update(r.PathValue("id"), func(p *Product) error {
		if req.Name != nil {
			p.Name = strings.TrimSpace(*req.Name)
		}
		if req.Category != nil {
			p.Category = *req.Category
		}
		if req.Price != nil {
			p.Price = *req.Price
		}
		if req.Stock != nil {
			p.Stock = *req.Stock
		}
		return p.validate() // the RESULT must be valid
	})
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, p)
}

func (s *Server) handleDelete(w http.ResponseWriter, r *http.Request) error {
	if err := s.store.Delete(r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
```

**`productapi/router.go`**

```go
package main

import "net/http"

// jsonErrors turns the router's own plain-text 404 and 405 into our format.
func jsonErrors(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h, pattern := mux.Handler(r)
		if pattern != "" { // a route matches: carry on as normal
			mux.ServeHTTP(w, r)
			return
		}
		// No route matches. Ask the router's error handler what it would say.
		probe := &probeWriter{header: http.Header{}}
		h.ServeHTTP(probe, r)
		if probe.status == http.StatusMethodNotAllowed {
			w.Header().Set("Allow", probe.header.Get("Allow"))
			writeError(w, r, newError(http.StatusMethodNotAllowed, "method_not_allowed",
				r.Method+" is not allowed here"))
			return
		}
		writeError(w, r, newError(http.StatusNotFound, "no_such_route", "no such URL"))
	})
}

// probeWriter is a ResponseWriter that only remembers the status and headers.
type probeWriter struct {
	header http.Header
	status int
}

func (p *probeWriter) Header() http.Header         { return p.header }
func (p *probeWriter) Write(b []byte) (int, error) { return len(b), nil }
func (p *probeWriter) WriteHeader(status int)      { p.status = status }
```

**`productapi/main.go`**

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

	api := &Server{store: NewMemoryStore(), now: time.Now}
	server := &http.Server{
		Addr:              *addr,
		Handler:           api.Routes(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Println("listening on http://" + *addr)
	log.Fatal(server.ListenAndServe())
}
```

### **Run the project**

```
go run -race ./productapi
```

`curl --json` sends a body as a `POST` with the right `Content-Type`. It needs curl 7.82 or newer. With an older one, use `-H 'Content-Type: application/json' -d`.

```
$ curl -i --json '{"id":"LAP-1","name":" Laptop ","category":"computers","price":74500}' http://localhost:8080/products
HTTP/1.1 201 Created
Content-Type: application/json
Location: /products/LAP-1
Date: Mon, 28 Dec 2026 10:20:38 GMT
Content-Length: 123

{"id":"LAP-1","name":"Laptop","category":"computers","price":74500,"stock":0,"createdAt":"2026-12-28T10:20:38.656803904Z"}

$ curl --json '{"id":"lap 2","name":"","category":"toys","price":-5}' http://localhost:8080/products
{"error":"some fields are not valid","code":"invalid_fields","fields":{"category":"must be one of: accessories, computers, phones","id":"may only contain A-Z, 0-9 and single dashes","name":"is required","price":"must be above 0"}}

$ curl --json '{"id":"LAP-2","name":"Laptop 2","prise":100}' http://localhost:8080/products
{"error":"some fields are not valid","code":"invalid_fields","fields":{"prise":"unknown field"}}

$ curl --json '{"id":"LAP-2","price":"100"}' http://localhost:8080/products
{"error":"some fields are not valid","code":"invalid_fields","fields":{"price":"must be a whole number"}}

$ curl --json '{"id":"LAP-2",}' http://localhost:8080/products
{"error":"invalid JSON at character 15","code":"invalid_json"}

$ curl --json '{"id":"LAP-2"' http://localhost:8080/products
{"error":"the JSON ends too early","code":"invalid_json"}

$ curl -X POST -H 'Content-Type: application/json' http://localhost:8080/products
{"error":"the body is empty","code":"invalid_json"}

$ curl --json '{} {}' http://localhost:8080/products
{"error":"the body must contain one JSON object","code":"invalid_json"}

$ curl --json '[1,2]' http://localhost:8080/products
{"error":"the body must contain one JSON object","code":"invalid_json"}

$ curl -d '{"id":"LAP-2"}' http://localhost:8080/products
{"error":"Content-Type must be application/json","code":"unsupported_media_type"}

$ curl --json '{"id":"LAP-1","name":"Again","category":"computers","price":1}' http://localhost:8080/products
{"error":"a product with this id already exists","code":"already_exists"}

$ curl -X PATCH --json '{"stock":5}' http://localhost:8080/products/LAP-1
{"id":"LAP-1","name":"Laptop","category":"computers","price":74500,"stock":5,"createdAt":"2026-12-28T10:20:38.656803904Z"}

$ curl -X PATCH --json '{"stock":0,"price":70000}' http://localhost:8080/products/LAP-1
{"id":"LAP-1","name":"Laptop","category":"computers","price":70000,"stock":0,"createdAt":"2026-12-28T10:20:38.656803904Z"}

$ curl -X PATCH --json '{"price":0}' http://localhost:8080/products/LAP-1
{"error":"some fields are not valid","code":"invalid_fields","fields":{"price":"must be above 0"}}

$ curl -X PATCH --json '{"createdAt":"2020-01-01T00:00:00Z"}' http://localhost:8080/products/LAP-1
{"error":"some fields are not valid","code":"invalid_fields","fields":{"createdAt":"unknown field"}}

$ curl -X PUT --json '{"name":"Laptop Pro","category":"computers","price":90000}' http://localhost:8080/products/LAP-1
{"error":"some fields are not valid","code":"invalid_fields","fields":{"stock":"is required"}}

$ curl -X PUT --json '{"name":"Laptop Pro","category":"computers","price":90000,"stock":3}' http://localhost:8080/products/LAP-1
{"id":"LAP-1","name":"Laptop Pro","category":"computers","price":90000,"stock":3,"createdAt":"2026-12-28T10:20:38.656803904Z"}

$ curl http://localhost:8080/products/NOPE
{"error":"no such product","code":"not_found"}

$ curl -i -X DELETE http://localhost:8080/products
HTTP/1.1 405 Method Not Allowed
Allow: GET, HEAD, POST
Content-Type: application/json
Date: Mon, 28 Dec 2026 10:20:38 GMT
Content-Length: 67

{"error":"DELETE is not allowed here","code":"method_not_allowed"}

$ curl http://localhost:8080/prodcts
{"error":"no such URL","code":"no_such_route"}
```

Compare the second request with Lesson 35: four problems, one answer, and each one names its field.

### **What did we practice?**

- **Every error has the same shape**, even the router's own 404 and 405
- **`validate()` is a method of `Product`**, so the same rules apply after creating, replacing and patching. A `PATCH` can't sneak in a price of 0
- **`store.Update` takes a function.** Reading, changing and saving happen under one lock. With separate `Get` and `Save` calls, two patches at the same moment would lose one of the changes (Lesson 33). In Phase 6 this becomes a database transaction
- **If the change fails validation, nothing is saved**, because the function works on a copy
- **The clock is injected** (`now`), so tests can use a fixed time
- **Lesson 34's client still works**, because we only added to the format. Its `Product` type ignores the new `stock` and `createdAt`
- **`List` returns an error now.** The memory store never fails, but a database can, and the interface should be ready for that

### **About the JSON package**

A new version, `encoding/json/v2`, has been in development since Go 1.25. It's stricter by default. The project's answers were checked with both the new and the old engine under the same `encoding/json` package, and they're identical, so your code doesn't need to change.

## **10. Common mistakes**

| Mistake                                             | Fix |
| --------------------------------------------------- | --- |
| Decoding a request into the stored type             | A request type with only the allowed fields |
| No size limit on the body                           | `http.MaxBytesReader` |
| Ignoring unknown fields                             | `DisallowUnknownFields` |
| Sending Go's decode errors to the client            | Translate them |
| Sending database errors to the client               | Log them, and answer `internal error` |
| `int` in a PATCH request                            | `*int` |
| `PUT` that quietly zeroes missing fields            | Require every field |
| Stopping at the first invalid field                 | Collect them all |
| `len(name)` for a length in characters              | `utf8.RuneCountInString(name)` |
| Returning a nil `*APIError` as an `error`           | Return a plain `nil` |
| Clients that compare the message text               | Give them a stable `code` |
| Renaming a JSON field in a live API                 | Add a new field, and remove the old one much later |

## **11. Practice exercises**

### **Exercise 1 — Order request**

Write the request type and the validation for an order: customer name (required), phone (exactly 11 digits, starting with `01`), 1 to 20 items, and for each item a product ID and a quantity from 1 to 100. Name the fields of a wrong item like `items[2].quantity`.

### **Exercise 2 — Which status?**

For each of these, which status and `code` would you send? (a) `{"price": 12.5}` for an `int` price. (b) Deleting a product that's part of an order. (c) A 2MB body. (d) A valid patch that changes nothing. (e) The database doesn't answer.

### **Exercise 3 — List with metadata**

Change `GET /products` to answer `{"items": [...], "page": 1, "limit": 20, "total": 57}`, and validate `page` and `limit` with the `problems` helper. Is this change safe for existing clients? What does Lesson 34's client do with it?

### **Exercise 4 — Lost update**

Give each product a `Version int` that goes up with every update. `PATCH` must send the version it's based on, and gets a 409 `version_conflict` if the product has changed since. Test it with two patches based on the same version.

### **Exercise 5 — Create many**

Add `POST /products/batch` with up to 100 products. If any is invalid, create **none** of them, and report every problem as `[3].price`. (Compare the Phase 3 capstone's `import`.)

### **Exercise 6 — Find the bugs**

```go
type User struct {
	ID       int     `json:"id"`
	Email    string  `json:"email"`
	Password string  `json:"password"`
	Role     string  `json:"role"`
	Balance  float64 `json:"balance"`
}

func (s *Server) handleUpdateUser(w http.ResponseWriter, r *http.Request) error {
	var u User
	if err := json.NewDecoder(r.Body).Decode(&u); err != nil {
		return newError(500, "error", err.Error())
	}
	if len(u.Email) == 0 {
		writeError(w, r, newError(422, "invalid", "email missing"))
	}
	if err := s.users.Save(u); err != nil {
		return err
	}
	return writeJSON(w, 200, u)
}
```

There are at least seven problems, and two of them are serious security holes.

### **Bonus — Extend the API**

1. Give every error response a random `requestId` that's also in the log line, so a customer can send it to support. (Lesson 37 does this for all requests.)
2. Add an `ETag` header to `GET /products/{id}`, and answer `304 Not Modified` when the client sends a matching `If-None-Match`
3. Update Lesson 34's client so that `*APIError` includes `Code` and `Fields`, and it can send a `PATCH`

## **Phase 5 progress**

**HTTP / REST API**

# **3/7**

- 34\. HTTP Fundamentals & `http.Client` ✅
- 35\. `net/http` Server ✅
- 36\. JSON APIs Done Right ✅
- 37\. Middleware
- 38\. Authentication
- 39\. Server Hardening
- 40\. Routers & Frameworks + Phase 5 capstone

Next lesson — **Lesson 37: Middleware**: code that runs around **every** handler. Request logging, panic recovery, request IDs and CORS, and how to chain them in the right order. You've already written one: `jsonErrors` in this project.
