# **Phase 5 — HTTP / REST API**

## **Lesson 40: Routers & Frameworks + Phase 5 Capstone**

Phase 5

Lesson 40 of 40 (Phase 5: 7 of 7)

Intermediate → Advanced

Sooner or later someone will ask: "Which Go framework do you use?" This lesson gives you an honest answer in a few minutes. You've already built everything a framework offers, so you can now judge what it's worth.

Then comes the main part: the **Phase 5 capstone**, a shop API where customers place orders, and where 50 people try to buy the last 10 laptops at the same moment.

### **What you'll learn**

- What chi, gin and echo add to the standard library
- What you give up in return
- How to choose
- **Capstone:** a product and order API, tested by a checker that also works with your own solution

## **1. The same route, four times**

**Standard library**

```go
mux := http.NewServeMux()
mux.HandleFunc("GET /products/{id}", func(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"id": r.PathValue("id")})
})
http.ListenAndServe("localhost:8080", mux)
```

**chi**

```go
r := chi.NewRouter()
r.Use(middleware.RequestID, middleware.Recoverer)
r.Route("/products", func(r chi.Router) {
	r.Get("/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"id": chi.URLParam(r, "id")})
	})
})
http.ListenAndServe("localhost:8080", r)
```

**gin**

```go
r := gin.New()
r.Use(gin.Recovery())
r.GET("/products/:id", func(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"id": c.Param("id")})
})
r.Run("localhost:8080")
```

**echo**

```go
e := echo.New()
e.Use(middleware.Recover())
e.GET("/products/:id", func(c echo.Context) error {
	return c.JSON(http.StatusOK, map[string]string{"id": c.Param("id")})
})
e.Start("localhost:8080")
```

All four answer `{"id":"LAP-1"}`. The important difference is the **type of the handler**. The standard library and chi use `http.HandlerFunc`. Gin and echo have their own.

## **2. The comparison**

|                          | Standard library | chi v5.2.3 | gin v1.11.0 | echo v4.13.4 |
| ------------------------ | ---------------- | ---------- | ----------- | ------------ |
| Handler type             | `http.Handler`   | `http.Handler` | `func(*gin.Context)` | `func(echo.Context) error` |
| Other modules in the program | 0            | 1          | 18          | 11 |
| Size of the example      | 9.3 MB           | 10.7 MB    | 20.3 MB     | 10.4 MB |
| Groups with middleware   | By hand          | ✅ Its main strength | ✅ | ✅ |
| Middleware included      | No               | ✅ Many    | Some        | ✅ Many |
| JSON reading, validation | By hand (Lesson 36) | By hand | ✅ With struct tags | ✅ Reading; validation with an add-on |
| Handlers return errors   | By hand (Lesson 36) | By hand | By hand     | ✅ Built in |
| Works with any `net/http` middleware | ✅   | ✅         | With an adapter | With an adapter |

(Modules and sizes were measured with exactly the examples above.)

**Speed is not a reason.** Routing takes far less than a thousandth of the time of a typical database query. Benchmarks that compare routers measure something your users never notice.

**Every module is a responsibility.** You need its security updates, and code from it runs inside your server.

### **How to choose**

| Situation | Choose |
| --------- | --- |
| A new project, an API of normal size | **The standard library** |
| Many route groups, each with its own middleware | **chi**. Your handlers stay the same, so you can switch in either direction in an hour |
| The team or the company already uses gin or echo | **That one**. Being consistent is worth more than being right |
| You want validation with struct tags at any price | gin, or the validator package `go-playground/validator` on its own |

Learn to **read** gin, because it's very common in job descriptions and existing code. With what you know now, that takes an afternoon: `c.Param` is `r.PathValue`, `c.Next()` is `next.ServeHTTP`, `c.AbortWithStatusJSON` is an error answer plus `return`.

Two gin traps:

- **`*gin.Context` is reused** for the next request. If you use it in a goroutine, make a copy with `c.Copy()` first
- **`c.JSON(...)` doesn't end the function**, so you still need `return`. It's Lesson 35's bug again

## **3. Phase 5 Capstone — Shop API**

Extend Lesson 39's product API with **orders**. Authentication, error format, middleware and shutdown stay as they are.

### **Requirements**

| Route                      | Who                       | Does |
| -------------------------- | ------------------------- | --- |
| `POST /orders`             | Logged in                 | Places an order |
| `GET /orders?page=&limit=` | Logged in                 | My orders, newest first. Administrators see all |
| `GET /orders/{id}`         | Owner or administrator    | One order |
| `POST /orders/{id}/cancel` | Owner or administrator    | `new` → `cancelled`, and the items go back into stock |
| `POST /orders/{id}/ship`   | Administrator             | `new` → `shipped` |

A request looks like this:

```json
{"items": [{"productId": "LAP-1", "quantity": 2}, {"productId": "MOU-1", "quantity": 1}]}
```

1. **The server decides the price.** A request that contains a `price` is refused
2. **An order keeps its own copy** of names and prices. Later changes to the product don't affect it
3. **All or nothing:** if one product doesn't have enough stock, nothing is taken, and the answer is a 409 that names the line (`items[1].quantity`)
4. **Never sell more than there is**, however many requests arrive at once
5. **1 to 20 items**, quantities from 1 to 100, and no product twice
6. **Somebody else's order is a 404**, for reading and for cancelling
7. **Cancelling twice** returns the stock only once
8. **`Idempotency-Key`:** when a client repeats a request with the same header, it gets the **same order** back (200 instead of 201). With the same key but different items: 422
9. **Lists** answer with `items`, `page`, `limit` and `total`. The limit is at most 100
10. **After an order**, a confirmation is "sent" in the background (Lesson 39)

**Why requirement 8?** A phone sends an order, and the connection breaks before the answer arrives. Was the order placed? The app can't know, so it tries again. Without a key, the customer might get two laptops. That's the problem from Lesson 34, seen from the server's side.

### **Where each lesson is used**

| Lesson | In the capstone |
| ------ | --------------- |
| 34 Client            | The checker, and the idea of idempotency |
| 35 Server            | Routes, `r.PathValue`, handlers as methods |
| 36 JSON              | `readJSON`, validation with field names, one error format |
| 37 Middleware        | The whole chain, unchanged |
| 38 Authentication    | `loggedIn`, `admin`, and "whose order is it?" |
| 39 Hardening         | Time limits, background confirmation, shutdown |
| 33 Concurrency bugs  | Check and act under **one** lock |
| 25 Generics          | `Page[T]` |
| 23, 26 Phase 3       | Error types with `errors.As`, small interfaces |

### **Try it yourself first**

```
cp -r ../lesson_39/productapi shopapi
go get golang.org/x/crypto@v0.47.0
```

This folder contains a finished program, `check/`, that tests a running API from the outside. It knows nothing about your code, only the requirements. Start your server in one terminal:

```
ADMIN_EMAIL=admin@example.com ADMIN_PASSWORD='admin long password' go run ./shopapi
```

and run the checks in another:

```
go run ./check
```

Every line says `PASS` or `FAIL`. The checks create their own customers and products, so you can run them as often as you like.

Suggested order:

1. The types: `Order`, `OrderItem` (stored) and `OrderLine` (from the client). Why are the last two different?
2. `PlaceOrder` in the store. First check **every** line, and only then change anything
3. The route, and one order with `curl`
4. `GET /orders/{id}` with the owner check, then the list
5. Cancel and ship. Which check has to happen **under the lock**?
6. `Idempotency-Key` last

If "50 parallel orders" fails, read Lesson 33, Section 4 again before you look at the solution.

### **Reference solution**

Three new files and small edits in five others.

**`shopapi/order.go`** — types, rules and errors

```go
package main

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

type OrderStatus string

const (
	StatusNew       OrderStatus = "new"
	StatusShipped   OrderStatus = "shipped"
	StatusCancelled OrderStatus = "cancelled"
)

// Order keeps its own copy of names and prices. Changing or deleting a
// product later must not change an old order.
type Order struct {
	ID        string      `json:"id"`
	UserID    string      `json:"userId"`
	Status    OrderStatus `json:"status"`
	Items     []OrderItem `json:"items"` // never changed after the order is placed
	Total     int         `json:"total"`
	CreatedAt time.Time   `json:"createdAt"`
}

type OrderItem struct {
	ProductID string `json:"productId"`
	Name      string `json:"name"`
	Price     int    `json:"price"`
	Quantity  int    `json:"quantity"`
}

// OrderLine is what a customer wants. There is no price: we decide that.
type OrderLine struct {
	ProductID string `json:"productId"`
	Quantity  int    `json:"quantity"`
}

type OrderRequest struct {
	Items []OrderLine `json:"items"`
}

func (r OrderRequest) validate() error {
	bad := problems{}
	bad.check(len(r.Items) >= 1, "items", "must have at least one item")
	bad.check(len(r.Items) <= 20, "items", "must have at most 20 items")
	for i, line := range r.Items {
		field := fmt.Sprintf("items[%d].", i)
		bad.check(line.ProductID != "", field+"productId", "is required")
		bad.check(line.Quantity >= 1 && line.Quantity <= 100, field+"quantity", "must be from 1 to 100")
		first := slices.IndexFunc(r.Items, func(l OrderLine) bool { return l.ProductID == line.ProductID })
		bad.check(first == i, field+"productId", "appears more than once")
	}
	return bad.err()
}

var (
	ErrOrderNotFound = errors.New("no such order")
	ErrOrderStatus   = errors.New("not possible in the order's current status")
	ErrKeyReused     = errors.New("idempotency key was used for a different order")
)

// UnknownProductError and StockError say which lines of an order are the
// problem: line number → message.
type UnknownProductError struct{ Lines map[int]string }

func (e *UnknownProductError) Error() string { return fmt.Sprintf("unknown products: %v", e.Lines) }

type StockError struct{ Lines map[int]string }

func (e *StockError) Error() string { return fmt.Sprintf("not enough stock: %v", e.Lines) }
```

**`shopapi/orderstore.go`** — everything that needs the lock

```go
package main

import (
	"crypto/rand"
	"fmt"
	"slices"
	"time"
)

// placedOrder remembers which request created an order.
type placedOrder struct {
	orderID string
	lines   []OrderLine
}

// PlaceOrder checks the stock, takes it and saves the order under ONE lock:
// either everything happens, or nothing does. key may be empty. If the same
// user sends the same key again, the first order is returned and created is
// false.
func (s *MemoryStore) PlaceOrder(userID, key string, lines []OrderLine, now time.Time) (o Order, created bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	fullKey := userID + "/" + key // two users may choose the same key
	if key != "" {
		if placed, ok := s.keys[fullKey]; ok {
			if !slices.Equal(placed.lines, lines) {
				return Order{}, false, ErrKeyReused
			}
			return s.orders[placed.orderID], false, nil
		}
	}

	// First check every line, without changing anything.
	unknown, short := map[int]string{}, map[int]string{}
	o = Order{ID: rand.Text(), UserID: userID, Status: StatusNew, CreatedAt: now}
	for i, line := range lines {
		p, ok := s.products[line.ProductID]
		switch {
		case !ok:
			unknown[i] = "no such product"
		case p.Stock < line.Quantity:
			short[i] = fmt.Sprintf("only %d in stock", p.Stock)
		}
		o.Items = append(o.Items, OrderItem{p.ID, p.Name, p.Price, line.Quantity})
		o.Total += p.Price * line.Quantity
	}
	if len(unknown) > 0 {
		return Order{}, false, &UnknownProductError{unknown}
	}
	if len(short) > 0 {
		return Order{}, false, &StockError{short}
	}

	// Now nothing can go wrong any more.
	for _, line := range lines {
		p := s.products[line.ProductID]
		p.Stock -= line.Quantity
		s.products[p.ID] = p
	}
	s.orders[o.ID] = o
	s.orderIDs = append(s.orderIDs, o.ID)
	if key != "" {
		s.keys[fullKey] = placedOrder{o.ID, slices.Clone(lines)}
	}
	return o, true, nil
}

func (s *MemoryStore) Order(id string) (Order, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	o, ok := s.orders[id]
	if !ok {
		return Order{}, ErrOrderNotFound
	}
	return o, nil
}

// Orders returns one page, newest first, and the total number of orders.
// An empty userID means the orders of all users.
func (s *MemoryStore) Orders(userID string, offset, limit int) ([]Order, int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	page := []Order{}
	total := 0
	for _, id := range slices.Backward(s.orderIDs) {
		o := s.orders[id]
		if userID != "" && o.UserID != userID {
			continue
		}
		if total >= offset && len(page) < limit {
			page = append(page, o)
		}
		total++
	}
	return page, total, nil
}

// CancelOrder puts the items back into stock. Only a new order can be cancelled.
func (s *MemoryStore) CancelOrder(id string) (Order, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, err := s.moveOrder(id, StatusCancelled)
	if err != nil {
		return Order{}, err
	}
	for _, item := range o.Items {
		if p, ok := s.products[item.ProductID]; ok { // it may have been deleted
			p.Stock += item.Quantity
			s.products[p.ID] = p
		}
	}
	return o, nil
}

func (s *MemoryStore) ShipOrder(id string) (Order, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.moveOrder(id, StatusShipped)
}

// moveOrder changes the status of a NEW order. The caller must hold the lock.
func (s *MemoryStore) moveOrder(id string, to OrderStatus) (Order, error) {
	o, ok := s.orders[id]
	if !ok {
		return Order{}, ErrOrderNotFound
	}
	if o.Status != StatusNew {
		return Order{}, fmt.Errorf("%w: %s", ErrOrderStatus, o.Status)
	}
	o.Status = to
	s.orders[id] = o
	return o, nil
}
```

**`shopapi/orderhttp.go`** — the HTTP side

```go
package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

type OrderStore interface {
	PlaceOrder(userID, key string, lines []OrderLine, now time.Time) (o Order, created bool, err error)
	Order(id string) (Order, error)
	Orders(userID string, offset, limit int) (page []Order, total int, err error)
	CancelOrder(id string) (Order, error)
	ShipOrder(id string) (Order, error)
}

// Page is one page of a longer list.
type Page[T any] struct {
	Items []T `json:"items"`
	Page  int `json:"page"`
	Limit int `json:"limit"`
	Total int `json:"total"`
}

func (s *Server) handlePlaceOrder(w http.ResponseWriter, r *http.Request) error {
	u, _ := currentUser(r.Context())
	req, err := readJSON[OrderRequest](w, r)
	if err != nil {
		return err
	}
	if err := req.validate(); err != nil {
		return err
	}
	key := r.Header.Get("Idempotency-Key")
	if len(key) > 100 {
		return newError(http.StatusBadRequest, "invalid_key", "Idempotency-Key must be at most 100 characters")
	}

	o, created, err := s.orders.PlaceOrder(u.ID, key, req.Items, s.now().UTC())
	if err != nil {
		return err
	}
	if !created { // a repeated request: same answer, but nothing new happened
		return writeJSON(w, http.StatusOK, o)
	}
	s.bg.Go("order confirmation", 10*time.Second, func(ctx context.Context) error {
		return pause(ctx, time.Second) // pretend to send an email
	})
	w.Header().Set("Location", "/orders/"+url.PathEscape(o.ID))
	return writeJSON(w, http.StatusCreated, o)
}

// ownOrder loads the order from the URL, and hides other people's orders.
func (s *Server) ownOrder(r *http.Request) (Order, error) {
	o, err := s.orders.Order(r.PathValue("id"))
	if err != nil {
		return Order{}, err
	}
	u, ok := currentUser(r.Context())
	if !ok || (o.UserID != u.ID && u.Role != RoleAdmin) {
		return Order{}, ErrOrderNotFound // not 403: don't confirm that it exists
	}
	return o, nil
}

func (s *Server) handleGetOrder(w http.ResponseWriter, r *http.Request) error {
	o, err := s.ownOrder(r)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, o)
}

// GET /orders?page=1&limit=20: customers see their own, administrators all.
func (s *Server) handleListOrders(w http.ResponseWriter, r *http.Request) error {
	bad := problems{}
	page := intParam(r, bad, "page", 1, 1, 1_000_000)
	limit := intParam(r, bad, "limit", 20, 1, 100)
	if err := bad.err(); err != nil {
		return err
	}
	u, _ := currentUser(r.Context())
	owner := u.ID
	if u.Role == RoleAdmin {
		owner = ""
	}
	orders, total, err := s.orders.Orders(owner, (page-1)*limit, limit)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, Page[Order]{orders, page, limit, total})
}

func (s *Server) handleCancelOrder(w http.ResponseWriter, r *http.Request) error {
	o, err := s.ownOrder(r) // may this user see it at all?
	if err != nil {
		return err
	}
	// The status is checked again inside, under the lock.
	if o, err = s.orders.CancelOrder(o.ID); err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, o)
}

func (s *Server) handleShipOrder(w http.ResponseWriter, r *http.Request) error {
	o, err := s.orders.ShipOrder(r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, o)
}

// intParam reads a whole number from the query string, or uses def.
func intParam(r *http.Request, bad problems, name string, def, low, high int) int {
	text := r.URL.Query().Get(name)
	if text == "" {
		return def
	}
	n, err := strconv.Atoi(text)
	bad.check(err == nil && n >= low && n <= high, name, fmt.Sprintf("must be a number from %d to %d", low, high))
	return n
}

// lineFields turns line numbers into field names such as items[2].quantity.
func lineFields(lines map[int]string, field string) map[string]string {
	fields := map[string]string{}
	for i, message := range lines {
		fields[fmt.Sprintf("items[%d].%s", i, field)] = message
	}
	return fields
}
```

**In `shopapi/store.go`**, replace the struct and its constructor:

```go
type MemoryStore struct {
	mu       sync.RWMutex
	products map[string]Product
	orders   map[string]Order
	orderIDs []string               // in the order they were placed
	keys     map[string]placedOrder // idempotency keys
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		products: map[string]Product{},
		orders:   map[string]Order{},
		keys:     map[string]placedOrder{},
	}
}
```

**In `shopapi/server.go`**, add the field `orders OrderStore` to `Server`, remove the `/slow` route, and add before `return jsonErrors(mux)`:

```go
	mux.Handle("POST /orders", s.loggedIn(s.handlePlaceOrder))
	mux.Handle("GET /orders", s.loggedIn(s.handleListOrders))
	mux.Handle("GET /orders/{id}", s.loggedIn(s.handleGetOrder))
	mux.Handle("POST /orders/{id}/cancel", s.loggedIn(s.handleCancelOrder))
	mux.Handle("POST /orders/{id}/ship", s.admin(s.handleShipOrder))
```

**In `shopapi/health.go`**, delete `handleSlow`. Keep `pause`, because the emails use it.

**In `shopapi/errors.go`**, replace `var apiErr *APIError` in `writeError` with:

```go
	var (
		apiErr     *APIError
		unknownErr *UnknownProductError
		stockErr   *StockError
	)
```

and add these cases before `ErrEmailTaken`:

```go
	case errors.Is(err, ErrOrderNotFound):
		apiErr = newError(http.StatusNotFound, "not_found", "no such order")
	case errors.Is(err, ErrOrderStatus):
		apiErr = newError(http.StatusConflict, "wrong_status", err.Error())
	case errors.Is(err, ErrKeyReused):
		apiErr = newError(http.StatusUnprocessableEntity, "key_reused", err.Error())
	case errors.As(err, &unknownErr):
		apiErr = invalid(lineFields(unknownErr.Lines, "productId"))
	case errors.As(err, &stockErr):
		apiErr = newError(http.StatusConflict, "not_enough_stock", "not enough in stock")
		apiErr.Fields = lineFields(stockErr.Lines, "quantity")
```

**In `shopapi/main.go`**, replace the line `api := &Server{...}` with:

```go
	store := NewMemoryStore()
	api := &Server{store: store, orders: store, auth: auth, now: time.Now, bg: bg}
```

### **Run the checks**

```
$ go run ./check
PASS  anonymous can't create products (401)
PASS  customers can't create products (403)
PASS  anonymous can't order (401)
PASS  an order is created (201, status new)
PASS  the server calculates the total
PASS  the stock goes down
PASS  a customer can't choose the price (422)
PASS  not enough stock (409)
PASS  a refused order changes nothing
PASS  an unknown product is named (422, items[1].productId)
PASS  empty, zero, negative and duplicate items (422)
PASS  I can read my own order
PASS  I can't read somebody else's (404)
PASS  I can't cancel somebody else's (404)
PASS  my list has only my orders
PASS  administrators can read every order
PASS  the page size is limited (422)
PASS  a new price doesn't change old orders
PASS  10 parallel cancels: exactly one works
PASS  the stock came back once
PASS  customers can't ship (403)
PASS  administrators can ship
PASS  a shipped order can't be cancelled (409)
PASS  50 parallel orders for 10 items: exactly 10 work
PASS  the stock is exactly 0
PASS  10 requests with one Idempotency-Key: one order
PASS  and the stock went down once
PASS  the same key for a different order (422)
PASS  another customer may use the same key
PASS  unknown URLs answer in JSON (404)
PASS  huge bodies are refused (413)

all checks passed
```

The same 31 checks also passed against a build with the race detector, which reported nothing.

**Are the checks any good?** A check that can't fail proves nothing. So they also ran against a version with a planted bug: it released the lock between checking the stock and taking it.

```
FAIL  50 parallel orders for 10 items: exactly 10 work - got: [map[201:50]]
FAIL  the stock is exactly 0 - got: [-40]
FAIL  10 requests with one Idempotency-Key: one order - got: [map[201:10]]
FAIL  and the stock went down once - got: [-11]
FAIL  another customer may use the same key - got: [409]
```

50 laptops sold with only 10 in stock. All the other 26 checks still passed, which is exactly why this kind of bug reaches production.

### **Design notes — read these**

- **`PlaceOrder` is one operation, not three.** `GetProduct`, `ReduceStock` and `SaveOrder` as separate store methods could never be combined safely. In Phase 6, this method becomes **one database transaction**, and nothing else has to change
- **Check everything first, change afterwards.** That makes "all or nothing" simple: there's nothing to undo
- **`ownOrder` is checked before the lock, the status inside it.** That's safe, because the owner of an order never changes, while the status does
- **`moveOrder` expects the lock to be held**, and its comment says so. If it took the lock itself, `CancelOrder` would deadlock (Lesson 33)
- **The idempotency key belongs to a user.** With the bare key, one customer could receive another customer's order
- **`OrderStore` and `Store` are two small interfaces**, implemented by one type. Handlers for products never see the orders
- **The store's errors contain line numbers**, and the HTTP side turns them into `items[1].quantity`. The store doesn't need to know what the JSON looks like
- **An order holds no pointer to a product**, only copies. An invoice from last year must not change
- **What's missing:** everything is lost on a restart. That's Phase 6

## **4. Practice exercises**

### **Exercise 1 — Rewrite in chi**

Replace `ServeMux` with chi, with one group for everybody, one for logged-in users and one for administrators. How many handlers did you have to change? Run the checks again. What happens to `r.Pattern` in the log?

### **Exercise 2 — Read gin code**

Write `POST /products` from Lesson 36 in gin, using `ShouldBindJSON` and `binding:"required,gt=0"` tags. Compare the error messages for a misspelled field and for a missing price with yours. Which would you rather receive?

### **Exercise 3 — Order history**

Give every order a list of events: `placed`, `shipped` and `cancelled`, each with a time and who did it. Careful: the store hands out copies of `Order`, but what about the slice inside (Lesson 18)?

### **Exercise 4 — Keys expire**

Idempotency keys stay in memory forever. Delete them after 24 hours, without a goroutine that nobody stops. Test it by injecting the time.

### **Exercise 5 — Add checks**

Extend `check/` with: cancelling an order whose product was deleted; paging through 25 orders without missing or repeating one; and "ship" and "cancel" at the same moment, 20 times over. Exactly one of the two may win each time.

### **Bonus — Order client**

1. Extend Lesson 34's client with `PlaceOrder`. It creates an `Idempotency-Key` **once** and retries with the same one. Now a `POST` is safe to retry
2. Write a tiny shop command with it: `shop login`, `shop list`, `shop buy LAP-1 2`, `shop orders`
3. Write down the API in an OpenAPI file, and look at it with Swagger UI

## **Phase 5 — Completion**

**HTTP / REST API**

# **7/7 Completed**

- 34\. HTTP Fundamentals & `http.Client` ✅
- 35\. `net/http` Server ✅
- 36\. JSON APIs Done Right ✅
- 37\. Middleware ✅
- 38\. Authentication ✅
- 39\. Server Hardening ✅
- 40\. Routers & Frameworks + Capstone ✅

Next — **Phase 6: Database + SQL**, starting with **Lesson 41: `database/sql` + PostgreSQL**. You'll run PostgreSQL in a Podman container and learn `Query`, `QueryRow`, `Exec`, scanning and NULL. By the end of the phase, this shop runs on a real database, and `go run ./check` will tell you whether it still keeps its promises.
