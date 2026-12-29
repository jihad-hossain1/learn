# **Phase 7 — Testing + Project Structure**

## **Lesson 50: Fakes & Mocks via Interfaces**

Phase 7

Lesson 50 of 54 (Phase 7: 3 of 7)

Intermediate

How do you test "Karim can't see Rahim's order"? Or "the database is down"? With a real database, the first needs a lot of preparation, and the second is hard to cause at all.

A **fake** solves both. It's a small type that you write yourself, and it stands in for the real thing. Go needs no library for this: if your code asks for an **interface**, a test can pass in anything with the right methods.

| Node.js / Jest                         | Go |
| -------------------------------------- | --- |
| `jest.fn()`                            | A small type or a function |
| `jest.mock("./db")` replaces a module  | Doesn't exist. Pass the dependency in |
| `expect(send).toHaveBeenCalledWith(x)` | The fake remembers its calls in a slice |
| `mockRejectedValue(err)`               | A field `err` in the fake |

### **What you'll learn**

- Writing your own fakes
- Stubs, spies, fakes and mocks: what's the difference?
- Making things fail on command
- Where fakes lie, and what to do about it
- **Project:** who may do what in the shop, tested without a database

## **1. A first fake**

This package reminds customers of their cart. A test must not send real mails.

**`remind/remind.go`**

```go
// Package remind sends reminders to customers.
package remind

import (
	"context"
	"errors"
	"fmt"
)

type Customer struct {
	Email    string
	NoEmails bool
}

// Mailer is all that this package needs from a mail service.
type Mailer interface {
	Send(ctx context.Context, to, subject string) error
}

// All sends a reminder to every customer who allows it. One bad address
// doesn't stop the others.
func All(ctx context.Context, m Mailer, customers []Customer) (sent int, err error) {
	var errs []error
	for _, c := range customers {
		if c.NoEmails {
			continue
		}
		if err := m.Send(ctx, c.Email, "Your cart is waiting"); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", c.Email, err))
			continue
		}
		sent++
	}
	return sent, errors.Join(errs...)
}
```

`Mailer` has **one** method, because this package needs only one. The real mail service may have thirty. The interface belongs to the package that **uses** it (Lesson 26). The smaller it is, the easier it is to fake.

**`remind/remind_test.go`**

```go
package remind

import (
	"context"
	"errors"
	"slices"
	"testing"
)

// fakeMailer remembers what was sent, and fails for chosen addresses.
type fakeMailer struct {
	sent    []string
	failFor map[string]error
}

func (f *fakeMailer) Send(_ context.Context, to, _ string) error {
	if err := f.failFor[to]; err != nil {
		return err
	}
	f.sent = append(f.sent, to)
	return nil
}

func TestAll(t *testing.T) {
	errFull := errors.New("mailbox full")
	mailer := &fakeMailer{failFor: map[string]error{"karim@example.com": errFull}}

	n, err := All(t.Context(), mailer, []Customer{
		{Email: "rahim@example.com"},
		{Email: "karim@example.com"},                 // fails
		{Email: "anika@example.com", NoEmails: true}, // doesn't want any
		{Email: "babul@example.com"},                 // must still get one
	})

	if !errors.Is(err, errFull) {
		t.Errorf("error = %v, want %v", err, errFull)
	}
	want := []string{"rahim@example.com", "babul@example.com"}
	if n != 2 || !slices.Equal(mailer.sent, want) {
		t.Errorf("sent %d %q, want 2 %q", n, mailer.sent, want)
	}
}
```

The fake is about ten lines of ordinary Go. It does two jobs:

- **It remembers** what was sent, so the test can look at it afterwards
- **It fails when told to.** Here, only for Karim. So we can test the interesting rule: one bad address must not stop the others

## **2. Four words**

People use these words loosely, but the ideas are useful:

| Name     | What it does | Example |
| -------- | --- | --- |
| **Stub** | Returns prepared answers | "The rate is always 122.5" |
| **Spy**  | Remembers how it was called | `sent []string` |
| **Fake** | Really works, but simply | A store in a map instead of PostgreSQL |
| **Mock** | Knows in advance which calls must come, and fails the test otherwise | `EXPECT().Send("rahim@…").Times(1)` |

One type can be several of these. Our `fakeMailer` is a spy and a stub. In Go, people usually just say "fake".

## **3. Two shortcuts**

### **A function as an interface**

For an interface with one method, a function type is enough. It's the trick of `http.HandlerFunc`:

**`remind/func_test.go`**

```go
package remind

import (
	"context"
	"testing"
)

// mailerFunc turns a function into a Mailer, like http.HandlerFunc.
type mailerFunc func(ctx context.Context, to, subject string) error

func (f mailerFunc) Send(ctx context.Context, to, subject string) error { return f(ctx, to, subject) }

func TestAllSubject(t *testing.T) {
	m := mailerFunc(func(_ context.Context, _, subject string) error {
		if subject == "" {
			t.Error("a mail without a subject")
		}
		return nil
	})
	if _, err := All(t.Context(), m, []Customer{{Email: "rahim@example.com"}}); err != nil {
		t.Error(err)
	}
}
```

You often don't even need an interface. In our `Server`, `now` and `ping` are simply **fields with a function**. A test puts in its own.

### **Write only the methods you need**

What if the interface has four methods, and your test needs one? **Embed the interface** (Lesson 21):

```go
type fakeAuth struct {
	AuthService // nil: a method that we didn't write panics
	users       map[string]User
}

func (f *fakeAuth) UserByToken(_ context.Context, token string) (User, error) { ... }
```

`fakeAuth` now has all four methods, so it compiles. But only `UserByToken` works. If the code calls another one, for example `Logout`:

```
panic: runtime error: invalid memory address or nil pointer dereference
...
example.com/shop/shopapi.(*fakeAuth).Logout(...)
```

That's good. The test fails loudly, and the stack trace names the method that's missing.

## **4. Check results, not calls**

A mock can check every call, in exact order. That's tempting:

```
Get("MOU-1") was called once, then Update("MOU-1") once, then nothing else
```

But now the test repeats **how** the code works. Change `Get` + `Update` into one `Update`, and the test fails, although the shop still works perfectly. After ten such false alarms, nobody takes the tests seriously.

- **Better:** after the request, the price in the store is 900
- **Check a call only if the call itself is the result:** an email was sent, a payment was made, or **nothing** was cancelled

## **5. What about testify and mock generators?**

You'll meet them in many projects. The most common one is **testify**:

```go
require.NoError(t, err)                          // like t.Fatal
assert.Equal(t, []string{"rahim", "babul"}, got) // like t.Error
```

```
Error:      	Not equal: 
            	expected: []string{"rahim", "babul"}
            	actual  : []string{"rahim", "karim"}
```

It's shorter, and it shows a diff for large values. It's a matter of taste. This course stays with the standard library, so that you learn only one way. Two warnings: the **expected** value comes first, and `require` must not be used in other goroutines (just like `t.Fatal`).

`testify/mock`, `mockery` and `gomock` build mocks for you. That can help with large interfaces that you don't control. First ask whether the interface could be smaller.

## **6. Fakes lie**

A fake does what **you** think the database does. If you're wrong, the fake is wrong in the same way, and the test passes.

Here's an order with a strange product ID, a zero character in the middle: `{"items":[{"productId":"a\u0000b","quantity":1}]}`

```
with our fake:         201 Created
with real PostgreSQL:  500 internal error
                       invalid byte sequence for encoding "UTF8": 0x00
```

This is a real bug in our shop. No test with a fake will ever find it. So:

| Test with a fake | Test with the real database |
| --- | --- |
| Who may do what | SQL, sorting, searching |
| Status codes, headers, JSON | Transactions and locks |
| "The database is down" | Unique keys and other constraints |
| Was an email sent, and only once? | Strange characters, very large numbers |

You need both: many fast tests with fakes, and some with the real thing. The second kind is Lesson 51, and that's where we'll fix this bug.

### **One test for both**

You can at least check that the fake keeps the same **promises** as the real store. Write the test for the interface, not for one type:

```go
func testStore(t *testing.T, store Store) { ... }

func TestFakeProducts(t *testing.T) { testStore(t, &fakeProducts{...}) }
```

In Lesson 51, `PGStore` goes through the same `testStore`. This is called a **contract test**.

## **7. Practical project — Everything behind the login**

Continue with your `shopapi` from Lesson 49, or take the finished one. You still don't need a database.

```
cp -r _start/shopapi .
go get golang.org/x/crypto@v0.47.0 github.com/jackc/pgx/v5@v5.8.0 github.com/pressly/goose/v3@v3.26.0
go mod tidy
```

### **Step 1 — One more interface**

`store` and `orders` have been interfaces since Phase 5. But `auth` is a `*Auth`, and that type always wants a database. Change it in **`shopapi/server.go`**:

```go
// AuthService is what the handlers need from Auth.
type AuthService interface {
	Register(ctx context.Context, email, password, role string) (User, error)
	Login(ctx context.Context, email, password string) (token string, expires time.Time, err error)
	UserByToken(ctx context.Context, token string) (User, error)
	Logout(ctx context.Context, token string) error
}

type Server struct {
	store  Store
	orders OrderStore
	auth   AuthService // was: *Auth
	now    func() time.Time
	bg     *Background
	ready  atomic.Bool
	ping   func(context.Context) error // is the database there?
}
```

That's the only change outside the tests. `main.go` stays as it is, because `*Auth` already has these four methods.

### **Step 2 — The fakes**

**`shopapi/fakes_test.go`** — the name ends in `_test.go`, so none of this gets into the real program

```go
package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeAuth knows its users by their tokens.
type fakeAuth struct {
	AuthService // nil: a method that we didn't write panics
	users       map[string]User
	err         error // if set, every call fails with it
}

func (f *fakeAuth) UserByToken(_ context.Context, token string) (User, error) {
	if f.err != nil {
		return User{}, f.err
	}
	u, ok := f.users[token]
	if !ok {
		return User{}, ErrNoSession
	}
	return u, nil
}

// fakeProducts is a Store in a map.
type fakeProducts struct {
	products map[string]Product
	err      error
	filter   ProductFilter // what List was last asked for
}

// List remembers the filter, but doesn't apply it: that's PostgreSQL's job.
func (f *fakeProducts) List(_ context.Context, filter ProductFilter) ([]Product, int, error) {
	f.filter = filter
	if f.err != nil {
		return nil, 0, f.err
	}
	all := []Product{}
	for _, p := range f.products {
		all = append(all, p)
	}
	slices.SortFunc(all, func(a, b Product) int { return strings.Compare(a.ID, b.ID) })
	return all, len(all), nil
}

func (f *fakeProducts) Get(_ context.Context, id string) (Product, error) {
	if f.err != nil {
		return Product{}, f.err
	}
	p, ok := f.products[id]
	if !ok {
		return Product{}, ErrNotFound
	}
	return p, nil
}

func (f *fakeProducts) Create(_ context.Context, p Product) error {
	if f.err != nil {
		return f.err
	}
	if _, ok := f.products[p.ID]; ok {
		return ErrExists
	}
	f.products[p.ID] = p
	return nil
}

func (f *fakeProducts) Update(ctx context.Context, id string, change func(*Product) error) (Product, error) {
	p, err := f.Get(ctx, id) // a copy
	if err != nil {
		return Product{}, err
	}
	if err := change(&p); err != nil {
		return Product{}, err // nothing was saved
	}
	f.products[id] = p
	return p, nil
}

func (f *fakeProducts) Delete(ctx context.Context, id string) error {
	if _, err := f.Get(ctx, id); err != nil {
		return err
	}
	delete(f.products, id)
	return nil
}

// fakeOrders is an OrderStore in a map. It doesn't check stock or prices.
type fakeOrders struct {
	orders    map[string]Order
	keys      map[string]string // user and idempotency key → order ID
	err       error
	owner     string   // what Orders was last asked for
	cancelled []string // the IDs that CancelOrder got
}

func (f *fakeOrders) PlaceOrder(_ context.Context, userID, key string, lines []OrderLine, now time.Time) (Order, bool, error) {
	if f.err != nil {
		return Order{}, false, f.err
	}
	if id, ok := f.keys[userID+"/"+key]; ok && key != "" {
		return f.orders[id], false, nil
	}
	o := Order{ID: fmt.Sprintf("O-%d", len(f.orders)+1), UserID: userID, Status: StatusNew, CreatedAt: now}
	for _, line := range lines {
		o.Items = append(o.Items, OrderItem{ProductID: line.ProductID, Quantity: line.Quantity})
	}
	f.orders[o.ID] = o
	f.keys[userID+"/"+key] = o.ID
	return o, true, nil
}

func (f *fakeOrders) Order(_ context.Context, id string) (Order, error) {
	if f.err != nil {
		return Order{}, f.err
	}
	o, ok := f.orders[id]
	if !ok {
		return Order{}, ErrOrderNotFound
	}
	return o, nil
}

func (f *fakeOrders) Orders(_ context.Context, userID string, _, _ int) ([]Order, int, error) {
	f.owner = userID
	return []Order{}, 0, f.err
}

func (f *fakeOrders) CancelOrder(ctx context.Context, id string) (Order, error) {
	f.cancelled = append(f.cancelled, id)
	return f.setStatus(ctx, id, StatusCancelled)
}

func (f *fakeOrders) ShipOrder(ctx context.Context, id string) (Order, error) {
	return f.setStatus(ctx, id, StatusShipped)
}

func (f *fakeOrders) setStatus(ctx context.Context, id string, status OrderStatus) (Order, error) {
	o, err := f.Order(ctx, id)
	if err != nil {
		return Order{}, err
	}
	o.Status = status
	f.orders[id] = o
	return o, nil
}

// testShop is a whole shop without a database.
type testShop struct {
	*Server
	routes   http.Handler
	auth     *fakeAuth
	products *fakeProducts
	orders   *fakeOrders
	log      *bytes.Buffer // written by background jobs
}

var testTime = time.Date(2027, 1, 15, 10, 0, 0, 0, time.UTC)

// newShop has three users, the product MOU-1, and Rahim's order O-1.
// Each user's token is simply their name.
func newShop() *testShop {
	bg, log := newBackground()
	shop := &testShop{
		log: log,
		auth: &fakeAuth{users: map[string]User{
			"rahim": {ID: "U-1", Email: "rahim@example.com", Role: RoleUser},
			"karim": {ID: "U-2", Email: "karim@example.com", Role: RoleUser},
			"admin": {ID: "U-3", Email: "admin@example.com", Role: RoleAdmin},
		}},
		products: &fakeProducts{products: map[string]Product{
			"MOU-1": {ID: "MOU-1", Name: "Mouse", Category: "accessories", Price: 850, Stock: 10},
		}},
		orders: &fakeOrders{
			orders: map[string]Order{"O-1": {ID: "O-1", UserID: "U-1", Status: StatusNew}},
			keys:   map[string]string{},
		},
	}
	shop.Server = &Server{
		store: shop.products, orders: shop.orders, auth: shop.auth, bg: bg,
		now:  func() time.Time { return testTime },
		ping: func(context.Context) error { return nil },
	}
	shop.routes = shop.Routes()
	return shop
}

// as sends a request with the token of this user ("" means: not logged in).
func (shop *testShop) as(t *testing.T, user, method, url, body string, headers ...string) *http.Response {
	t.Helper()
	if user != "" {
		headers = append(headers, "Authorization", "Bearer "+user)
	}
	return request(t, shop.routes, method, url, body, headers...)
}
```

### **Step 3 — The tests**

**`shopapi/handlers_test.go`**

```go
package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
)

// decode reads the JSON body of an answer.
func decode[T any](t *testing.T, resp *http.Response) T {
	t.Helper()
	var v T
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

const (
	laptopJSON = `{"id":"LAP-1","name":"Laptop","category":"computers","price":74500,"stock":3}`
	mouseJSON  = `{"name":"Mouse","category":"accessories","price":900,"stock":10}`
	orderJSON  = `{"items":[{"productId":"MOU-1","quantity":2}]}`
)

// TestAccess is the shop's list of who may do what. O-1 is Rahim's order.
func TestAccess(t *testing.T) {
	tests := []struct {
		route, body                 string
		nobody, rahim, karim, admin int
	}{
		{"GET /products", "", 200, 200, 200, 200},
		{"GET /products/MOU-1", "", 200, 200, 200, 200},
		{"POST /products", laptopJSON, 401, 403, 403, 201},
		{"PUT /products/MOU-1", mouseJSON, 401, 403, 403, 200},
		{"PATCH /products/MOU-1", `{"price":900}`, 401, 403, 403, 200},
		{"DELETE /products/MOU-1", "", 401, 403, 403, 204},
		{"GET /me", "", 401, 200, 200, 200},
		{"GET /orders", "", 401, 200, 200, 200},
		{"GET /orders/O-1", "", 401, 200, 404, 200},
		{"POST /orders/O-1/cancel", "", 401, 200, 404, 200},
		{"POST /orders/O-1/ship", "", 401, 403, 403, 200},
	}
	for _, tt := range tests {
		method, url, _ := strings.Cut(tt.route, " ")
		for user, want := range map[string]int{
			"": tt.nobody, "rahim": tt.rahim, "karim": tt.karim, "admin": tt.admin,
		} {
			t.Run(tt.route+" as "+user, func(t *testing.T) {
				resp := newShop().as(t, user, method, url, tt.body) // a new shop every time
				if resp.StatusCode != want {
					t.Errorf("status = %d, want %d", resp.StatusCode, want)
				}
			})
		}
	}
}

func TestOtherPeoplesOrders(t *testing.T) {
	shop := newShop()
	read := func(url string) string {
		body, err := io.ReadAll(shop.as(t, "karim", "GET", url, "").Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	// Karim must not even learn that O-1 exists.
	if rahims, missing := read("/orders/O-1"), read("/orders/O-999"); rahims != missing {
		t.Errorf("Karim can see a difference:\n%s%s", rahims, missing)
	}

	shop.as(t, "karim", "POST", "/orders/O-1/cancel", "")
	if len(shop.orders.cancelled) != 0 {
		t.Errorf("Karim cancelled %q", shop.orders.cancelled)
	}
}

func TestListOrdersOwner(t *testing.T) {
	for user, want := range map[string]string{"rahim": "U-1", "karim": "U-2", "admin": ""} {
		shop := newShop()
		shop.orders.owner = "nobody asked"
		shop.as(t, user, "GET", "/orders", "")
		if got := shop.orders.owner; got != want {
			t.Errorf("%s gets the orders of %q, want %q", user, got, want)
		}
	}
}

func TestCreateProduct(t *testing.T) {
	shop := newShop()
	resp := shop.as(t, "admin", "POST", "/products", laptopJSON)
	if got := resp.Header.Get("Location"); resp.StatusCode != 201 || got != "/products/LAP-1" {
		t.Errorf("got %d, Location %q", resp.StatusCode, got)
	}
	want := Product{"LAP-1", "Laptop", "computers", 74500, 3, testTime}
	if got := decode[Product](t, resp); got != want {
		t.Errorf("answer = %+v, want %+v", got, want)
	}
	if got := shop.products.products["LAP-1"]; got != want {
		t.Errorf("saved = %+v, want %+v", got, want)
	}

	checkError(t, shop.as(t, "admin", "POST", "/products", laptopJSON), 409, "already_exists")
}

func TestInvalidPatchSavesNothing(t *testing.T) {
	shop := newShop()
	before := shop.products.products["MOU-1"]
	checkError(t, shop.as(t, "admin", "PATCH", "/products/MOU-1", `{"stock":5,"price":-1}`), 422, "invalid_fields")
	if got := shop.products.products["MOU-1"]; got != before {
		t.Errorf("saved = %+v, want %+v", got, before)
	}
}

func TestListProductsFilter(t *testing.T) {
	tests := []struct {
		url  string
		want ProductFilter
	}{
		{"/products", ProductFilter{Limit: 20}},
		{"/products?page=3&limit=5", ProductFilter{Offset: 10, Limit: 5}},
		{"/products?category=phones&search=pro&max_price=50000&sort=price_desc",
			ProductFilter{Category: "phones", Search: "pro", MaxPrice: 50000, Sort: "price_desc", Limit: 20}},
	}
	for _, tt := range tests {
		t.Run(tt.url, func(t *testing.T) {
			shop := newShop()
			shop.as(t, "", "GET", tt.url, "")
			if got := shop.products.filter; got != tt.want {
				t.Errorf("filter = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestOrderConfirmation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // the "email" takes a second
		shop := newShop()
		place := func(wantStatus int) Order {
			resp := shop.as(t, "karim", "POST", "/orders", orderJSON, "Idempotency-Key", "k-1")
			if resp.StatusCode != wantStatus {
				t.Errorf("status = %d, want %d", resp.StatusCode, wantStatus)
			}
			return decode[Order](t, resp)
		}
		first := place(201)
		again := place(200) // the same request once more
		if first.UserID != "U-2" || again.ID != first.ID {
			t.Errorf("got %+v and then %+v", first, again)
		}
		if err := shop.bg.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(shop.log.String(), "order confirmation"); n != 1 {
			t.Errorf("%d confirmations, want 1", n)
		}
	})
}

func TestDatabaseDown(t *testing.T) {
	errDown := errors.New("connection refused")
	for _, route := range []string{
		"GET /products", "GET /products/MOU-1", "DELETE /products/MOU-1",
		"GET /orders", "GET /orders/O-1", "POST /orders/O-1/ship",
	} {
		t.Run(route, func(t *testing.T) {
			shop := newShop()
			shop.products.err, shop.orders.err = errDown, errDown
			method, url, _ := strings.Cut(route, " ")
			checkError(t, shop.as(t, "admin", method, url, ""), 500, "internal")
		})
	}
	t.Run("no order, no email", func(t *testing.T) {
		shop := newShop()
		shop.orders.err = errDown
		checkError(t, shop.as(t, "karim", "POST", "/orders", orderJSON), 500, "internal")
		if err := shop.bg.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		if shop.log.Len() != 0 {
			t.Errorf("there was a job: %s", shop.log)
		}
	})
}

func TestSessions(t *testing.T) {
	shop := newShop()
	checkError(t, shop.as(t, "stranger", "GET", "/me", ""), 401, "invalid_token")

	// If we can't look, that's our problem. Don't log everybody out!
	shop.auth.err = errors.New("connection refused")
	checkError(t, shop.as(t, "rahim", "GET", "/me", ""), 500, "internal")
}

func TestReady(t *testing.T) {
	shop := newShop()
	checkError(t, shop.as(t, "", "GET", "/ready", ""), 503, "not_ready") // still starting

	shop.ready.Store(true)
	if resp := shop.as(t, "", "GET", "/ready", ""); resp.StatusCode != 200 {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}

	shop.ping = func(context.Context) error { return errors.New("connection refused") }
	checkError(t, shop.as(t, "", "GET", "/ready", ""), 503, "not_ready")
}
```

**`shopapi/contract_test.go`**

```go
package main

import (
	"errors"
	"testing"
)

// testStore checks what every Store promises. store must be empty.
func testStore(t *testing.T, store Store) {
	ctx := t.Context()
	mouse := Product{ID: "MOU-1", Name: "Mouse", Category: "accessories", Price: 850, Stock: 10, CreatedAt: testTime}

	if _, err := store.Get(ctx, "MOU-1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get of a missing product: %v, want ErrNotFound", err)
	}
	if err := store.Delete(ctx, "MOU-1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Delete of a missing product: %v, want ErrNotFound", err)
	}
	if page, _, err := store.List(ctx, ProductFilter{Limit: 20}); err != nil || page == nil {
		t.Errorf("List of an empty store: %#v, %v, want an empty slice that isn't nil", page, err)
	}

	if err := store.Create(ctx, mouse); err != nil {
		t.Fatal(err)
	}
	if err := store.Create(ctx, mouse); !errors.Is(err, ErrExists) {
		t.Errorf("second Create: %v, want ErrExists", err)
	}

	errNo := errors.New("no")
	_, err := store.Update(ctx, "MOU-1", func(p *Product) error {
		p.Price = 1
		return errNo
	})
	if !errors.Is(err, errNo) {
		t.Errorf("Update: %v, want the error of the function", err)
	}
	got, err := store.Get(ctx, "MOU-1")
	if err != nil || got.Price != 850 || !got.CreatedAt.Equal(testTime) {
		t.Errorf("after a failed Update: %+v, %v, want %+v", got, err, mouse)
	}
}

func TestFakeProducts(t *testing.T) {
	testStore(t, &fakeProducts{products: map[string]Product{}})
}
```

### **Run them**

```
$ go test -race -cover ./shopapi
ok  	example.com/shop/shopapi	1.175s	coverage: 51.4% of statements
```

(The lines `ERROR handler failed` come from tests that cause a 500 on purpose.)

From 32.4% to 51.4%. Most of the rest is SQL and `main.go`, and a fake can't help there.

### **Are the tests any good?**

Break each of these, one at a time:

| Change | What fails |
| ------ | --- |
| `ownOrder` doesn't compare the user             | `TestAccess`, `TestOtherPeoplesOrders` |
| `ownOrder` answers 403 instead of 404           | `TestAccess`, `TestOtherPeoplesOrders` |
| Every customer may ship (`loggedIn`)            | `TestAccess/POST_/orders/O-1/ship_as_karim` |
| Cancel first, then check who it is              | `TestOtherPeoplesOrders`, and **only** that one |
| Administrators see only their own orders        | `TestListOrdersOwner` |
| Ignore the error of `p.validate()` in PATCH     | `TestInvalidPatchSavesNothing` |
| `page * limit` instead of `(page - 1) * limit`  | `TestListProductsFilter` |
| `time.Now()` instead of `s.now()`               | `TestCreateProduct` |
| An email for a repeated order, too              | `TestOrderConfirmation` |
| 401 if the session can't be looked up           | `TestSessions` |
| `/ready` ignores the database                   | `TestReady` |

### **What did we practice?**

- **`TestAccess` is a table that you can show to your boss.** 11 routes × 4 visitors = 44 checks. A new route is one new line
- **`newShop()` for every check.** Otherwise the DELETE of one check would remove the mouse from the next one. No shared state, no fixed order
- **The cancel test needs a spy.** In "cancel first, then check", Karim gets a correct 404, and Rahim's order is gone anyway. The status alone can't show that. `cancelled` can
- **The two 404s are compared as text.** Even a small difference would tell Karim that the order exists
- **`filter` is remembered, not applied.** The handler's job is to pass on the right filter. Filtering is SQL's job. If you programmed it again in the fake, you'd only be testing your fake
- **`owner` starts as `"nobody asked"`.** For the administrator, `""` is the right answer, but it's also the zero value. Without this line, the test would pass even if `Orders` was never called
- **`err` makes the database fail on command.** `TestSessions` protects an important detail: during a short outage, customers get a 500 and stay logged in. With a 401, every app would throw them out
- **`now` is a field,** so `createdAt` can be compared exactly
- **`synctest` again (Lesson 48).** The confirmation "email" takes a second, but not in the test
- **The fakes have no mutex.** Here, only one goroutine uses them at a time. If your code calls a fake from several goroutines, it needs one, and `-race` will tell you

## **8. Common mistakes**

| Mistake                                      | Fix |
| -------------------------------------------- | --- |
| A huge interface "for mocking"               | Only the methods that the caller needs |
| An interface for every type                  | Only where you really have two: the real one and a fake |
| A test that only tests the fake              | Ask: which line of **real** code would make it fail? |
| Checking every call and its order            | Check the result |
| Business rules inside the fake               | Keep it simple. It has no tests of its own |
| One global fake for all tests                | A new one per test |
| The fake returns its own invented errors     | The same ones as the real store: `ErrNotFound`, `ErrExists` |
| The fake in a normal `.go` file              | `_test.go` |
| Trusting fakes for SQL                       | A real database (Lesson 51) |
| Faking `time.Now` with a global variable     | A field in the struct, or `synctest` |

## **9. Practice exercises**

### **Exercise 1 — Your own code**

Find a function in your older lessons that uses the network, the clock or a file. Give it a small interface or a function field, and write a fake.

### **Exercise 2 — Register, log in, log out**

Give `fakeAuth` the other three methods and test the four routes `/register`, `/login`, `/logout` and `/me` as one story. Also check: `/register` always passes on `RoleUser`, even though the handler could pass anything. And the answer to `/login` has `Cache-Control: no-store`.

### **Exercise 3 — More errors**

Let `PlaceOrder` return a `StockError`, an `UnknownProductError` and `ErrKeyReused`. Check the status, and that the field is called `items[1].quantity` when the second line is the problem.

### **Exercise 4 — A slow database**

Give `fakeProducts` a field `delay`. `List` waits that long, but stops when the context ends. Use it with `withTimeout` and `synctest` to test that the customer gets a 503 after exactly the time limit.

### **Exercise 5 — A contract for orders**

Write `testOrderStore(t, store OrderStore)`. What do both stores have to promise? Our fake breaks at least two promises of the real one. Which ones? Would you fix the fake, or leave it?

### **Exercise 6 — Find the problems**

```go
var store = &fakeProducts{products: map[string]Product{}}

func TestCreate(t *testing.T) {
	store.Create(t.Context(), Product{ID: "LAP-1", Price: 74500})
	p, _ := store.Get(t.Context(), "LAP-1")
	if p.Price != 74500 {
		t.Error("wrong price")
	}
}

func TestList(t *testing.T) {
	products, _, _ := store.List(t.Context(), ProductFilter{Category: "phones"})
	if len(products) != 1 {
		t.Error("want 1 product")
	}
}
```

Both tests pass. How many lines of the shop do they test? What happens with `go test -run TestList`? And with `-count=2`, which mistake stays hidden because an error is ignored?

### **Bonus — Fail at the third call**

Write a `Store` that wraps another `Store` and fails at the n-th call: `&flaky{Store: real, failAt: 3}`. Embedding makes it short. What could you test with it, around a **real** database?

## **Phase 7 progress**

**Testing + Project Structure**

# **3/7**

- 48\. `testing` Basics ✅
- 49\. Testing HTTP ✅
- 50\. Fakes & Mocks via Interfaces ✅
- 51\. Integration Tests
- 52\. Benchmarks & Fuzzing
- 53\. Project Layout & Dependency Injection
- 54\. Tooling + Phase 7 capstone

Next lesson — **Lesson 51: Integration Tests**: the tests with fakes are fast, and blind to everything PostgreSQL does. You'll start a real database for your tests, send `PGStore` through the same `testStore`, let 50 customers fight for the last laptop, and fix the zero character.
