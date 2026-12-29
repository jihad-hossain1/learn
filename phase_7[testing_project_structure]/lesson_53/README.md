# **Phase 7 — Testing + Project Structure**

## **Lesson 53: Project Layout & Dependency Injection**

Phase 7

Lesson 53 of 54 (Phase 7: 6 of 7)

Intermediate

`shopapi` has more than 30 files in one folder, all `package main`. It works. But every function can call every other one, and nobody can see which parts really need each other.

In this lesson, we split it into packages. We don't add a single feature. The result must do **exactly** the same as before, and the tests from the last five lessons will prove it.

| Node.js                              | Go |
| ------------------------------------ | --- |
| `src/`, `lib/`, `routes/`, `models/` | `cmd/` and `internal/` |
| `"exports"` in `package.json`        | `internal/`, checked by the compiler |
| Circular `require` gives you `{}`    | Doesn't compile |
| NestJS `@Injectable()`, InversifyJS  | A function with parameters |

### **What you'll learn**

- `cmd/` and `internal/`, and which layouts you don't need
- How to find out what depends on what
- Import cycles, and three ways out
- Dependency injection without a framework
- One struct for the whole configuration
- **Project:** `shopapi` becomes four packages, in four steps that all pass the tests

## **1. Which layout?**

Start small. Go has no official project layout, but there are sizes:

| Size | Layout |
| --- | --- |
| A small tool | `main.go` and a few files next to it |
| A library | The package in the main folder of the module |
| A server, or several programs | `cmd/<program>/` and `internal/` |

This is where we're going:

```
lesson_53/
├── go.mod
├── cmd/
│   └── shopapi/      package main: reads the config, connects everything
└── internal/
    ├── shop/         products, orders and their rules
    ├── auth/         users, passwords, sessions
    ├── postgres/     SQL, migrations, sqlc
    ├── httpapi/      handlers, middleware, JSON
    └── pgtest/       databases for tests
```

- **`cmd/shopapi`:** the folder name becomes the name of the program. A second program would be `cmd/something-else`
- **`internal/`** is more than a name. The compiler enforces it: only code inside the folder that contains `internal/` may import it. Another module that tries gets this:

```
main.go:2:8: use of internal package example.com/shop/internal/shop not allowed
```

So you can rename and delete everything in there, because nobody outside can depend on it.

You'll find projects on GitHub with `pkg/`, `api/`, `build/`, `configs/` and ten more folders. Some call that "the standard layout". It isn't one. Create a folder when you have something to put in it.

### **Packages by topic, not by kind**

Coming from Express, you might want `models/`, `controllers/`, `services/` and `utils/`. In Go, that hurts: every change touches all of them, and they all need each other.

The name of a package is also a part of every name in it. **Read it aloud together:**

| Bad | Good | Why |
| --- | --- | --- |
| `models.Product` | `shop.Product` | "models" says nothing |
| `auth.AuthService` | `auth.Service` | Don't say it twice |
| `postgres.PGStore` | `postgres.Store` | The same |
| `utils.Clean` | A small function where it's needed | `utils` attracts everything |

## **2. Who needs whom?**

Imports in Go have a direction, and **circles are forbidden**. If `shop` imports `httpapi`, and `httpapi` imports `shop`:

```
package example.com/shop/cmd/shopapi
	imports example.com/shop/internal/auth from main.go
	imports example.com/shop/internal/shop from auth.go
	imports example.com/shop/internal/httpapi from product.go
	imports example.com/shop/internal/shop from errors.go: import cycle not allowed
```

Read it from top to bottom, like a path. That's annoying the first time, but it's a gift: a circle means that the two parts were never really separate.

Three ways out:

1. **Move** the thing that both need into the lower package
2. **Define an interface** where it's used. The other side fulfils it without importing you (Lesson 26)
3. **Join them.** Perhaps they are one package

Our goal: all arrows point to `shop`, and `shop` points nowhere.

```
             cmd/shopapi  (knows everybody)
            /      |      \
     httpapi    postgres   |
        |  \     /  |      |
        |   auth <──┼──────┘
        \    |     /
         ↘   ↓   ↙
           shop
```

Notice what's missing: a line between `httpapi` and `postgres`.

## **3. Dependency injection**

A big name for a small idea: **what a piece of code needs is given to it. It doesn't fetch it itself.**

**`offer/offer.go`**

```go
// Package offer knows our discounts.
package offer

import "time"

// Discount gives 10 percent on Fridays.
func Discount() int {
	if time.Now().Weekday() == time.Friday {
		return 10
	}
	return 0
}

// Offers does the same, but somebody else decides what time it is.
type Offers struct{ now func() time.Time }

func New(now func() time.Time) *Offers { return &Offers{now: now} }

func (o *Offers) Discount() int {
	if o.now().Weekday() == time.Friday {
		return 10
	}
	return 0
}
```

`Discount` has a **hidden** dependency: the clock. You see nothing of it in its signature, and its test would only pass on Fridays. `Offers` says openly what it needs:

**`offer/offer_test.go`**

```go
package offer

import (
	"testing"
	"time"
)

func TestDiscount(t *testing.T) {
	friday := time.Date(2027, 1, 15, 10, 0, 0, 0, time.UTC)
	for day, want := range map[time.Time]int{friday: 10, friday.AddDate(0, 0, 1): 0} {
		offers := New(func() time.Time { return day })
		if got := offers.Discount(); got != want {
			t.Errorf("%s: %d%%, want %d%%", day.Weekday(), got, want)
		}
	}
}
```

You've been doing this since Lesson 26. `NewServer(store)` is dependency injection. In Go, you need no decorators, no container and no framework, just these four rules:

1. **Constructors take what they need** as parameters, and return a finished value
2. **Interfaces belong to the consumer.** `httpapi` says what it needs. `postgres` simply has these methods
3. **Only `main` connects things.** All other packages receive
4. **No global variables** for databases, clocks or configuration, and no `init()` that opens connections

### **Many parameters?**

`New(store, store, users, store.Ping, time.Now, logger)` is hard to read, and the compiler doesn't notice if you swap two values of the same type. From about four on, use a struct:

```go
api := httpapi.New(httpapi.Deps{
	Products: store,
	Orders:   store,
	...
```

The price: if you forget a field, it's `nil`, and the compiler says nothing. The tests must notice it.

## **4. The configuration**

`os.Getenv` in the middle of a handler is a hidden dependency, too. So:

- **One struct** with everything that can be set
- **One function** that fills it, called by `main`
- **Check everything at once,** at the start. Not one error per attempt, and not at 3 in the morning
- Each package gets only **its** part. `httpapi` never sees the address of the database

## **5. Practical project — Moving house**

Continue with your `shopapi` from Lesson 52, or take the finished one. `_solution/` has the result, so you can compare after every step.

```
cp -r _start/shopapi .
go get golang.org/x/crypto@v0.47.0 github.com/jackc/pgx/v5@v5.8.0 github.com/pressly/goose/v3@v3.26.0
go mod tidy
go install golang.org/x/tools/cmd/goimports@v0.38.0
```

`goimports` adds missing imports and removes unused ones. (VS Code does the same when you save.) If your shell doesn't find it, use `~/go/bin/goimports`.

You also need the test database from Lesson 51, and `TEST_DATABASE_URL`. After **every** step:

```
go vet -tags integration ./... && go test -tags integration ./...
```

And then `git commit`. **Move first, improve later, and never both in one commit.** If something breaks, you want to look through a small change.

### **Step 1 — `internal/shop`: the rules**

We begin with the package that needs nobody. Or does it?

```
mkdir -p internal/shop
mv shopapi/product.go shopapi/product_test.go shopapi/order.go shopapi/order_test.go shopapi/helpers_test.go internal/shop/
sed -i 's/^package main/package shop/' internal/shop/*.go
go build ./internal/shop
```

```
internal/shop/product.go:64:41: undefined: APIError
internal/shop/product.go:65:7: undefined: newError
```

This is why the move is worth it. The compiler tells us something that we didn't see in five lessons: **our rules for products know about HTTP status codes.** "A price must be above 0" has nothing to do with 422. So the rules get an error of their own:

**`internal/shop/problems.go`**

```go
package shop

import (
	"errors"
	"fmt"
)

// ErrInvalidText means text that can't be stored, such as a zero character.
var ErrInvalidText = errors.New("text contains characters that are not allowed")

// Problems collects one message per field.
type Problems map[string]string

func (p Problems) Check(ok bool, field, message string) {
	if _, exists := p[field]; !ok && !exists { // keep the first message
		p[field] = message
	}
}

func (p Problems) Err() error {
	if len(p) == 0 {
		return nil // a real nil, not an empty map
	}
	return &InvalidError{Fields: p}
}

// InvalidError says which fields break our rules, and why.
type InvalidError struct{ Fields map[string]string }

func (e *InvalidError) Error() string { return fmt.Sprintf("invalid fields: %v", e.Fields) }
```

Now sort the rest:

| What | Change |
| --- | --- |
| `problems`, `invalid` in `product.go` | Delete them, they are now in `problems.go` |
| `ProductFilter`, `ErrNotFound`, `ErrExists` | From `repository.go` to `product.go` |
| `ProductRequest`, `PatchRequest`, `OrderRequest` | Into a new `shopapi/requests.go`. They describe JSON, not the shop |
| `OrderRequest.validate()` | Becomes `CheckLines(lines []OrderLine) error` |
| `BenchmarkOrderValidate` | Into `order_test.go`, as `BenchmarkCheckLines` |
| `checkFields` in `helpers_test.go` | Looks for an `*InvalidError` instead of an `*APIError` |
| `validate`, `maxNumber`, `problems{}`, `bad.check`, `bad.err` | `Validate`, `MaxNumber`, `Problems{}`, `bad.Check`, `bad.Err`: others need them now |

`shopapi/errors.go` does the translation. That's the only place where a broken rule becomes a 422:

```go
func invalid(fields map[string]string) *APIError {
	e := newError(http.StatusUnprocessableEntity, "invalid_fields", "some fields are not valid")
	e.Fields = fields
	return e
}
```

```go
	// in writeError: declare invalidErr *shop.InvalidError, and after the first case:
	case errors.As(err, &invalidErr):
		apiErr = invalid(invalidErr.Fields)
```

Now `Product` must become `shop.Product` in about 20 files. Don't do that by hand, and don't use "find and replace": it would also change `db.Product`. **`gofmt -r`** understands Go:

```bash
# Our test variable "shop" would hide the package "shop"
perl -pi -e 's/(?<![\/"\w])shop(?=\.|,| :=|\)| \*testShop)/ts/g unless m{^\s*//}; s/return shop$/return ts/' \
  shopapi/{bench,fakes,fuzz,handlers,shop}_test.go

for n in Product ProductFilter Order OrderItem OrderLine OrderStatus StatusNew StatusShipped StatusCancelled \
  ErrNotFound ErrExists ErrOrderNotFound ErrOrderStatus ErrKeyReused UnknownProductError StockError; do
  gofmt -w -r "$n -> shop.$n" shopapi/*.go
done
gofmt -w -r 'problems -> shop.Problems' shopapi/*.go
gofmt -w -r 'maxNumber -> shop.MaxNumber' shopapi/*.go
sed -i 's/\bbad\.check(/bad.Check(/; s/\bbad\.err()/bad.Err()/; s/req\.validate()/shop.CheckLines(req.Items)/; s/\.validate()/.Validate()/' shopapi/*.go
goimports -w shopapi/*.go
```

- **The first command is a real nuisance of Go:** a package name occupies a good variable name. That's why packages are often called `postgres` and not `store`
- `gofmt -r` doesn't touch comments, and it doesn't touch `db.Product`

Then `go vet` complains:

```
shopapi/pgstore_test.go:130:74: example.com/shop/internal/shop.OrderLine struct literal uses unkeyed fields
```

`OrderLine{"MOU-1", 2}` is fine within a package. From outside, write the names: `{ProductID: "MOU-1", Quantity: 2}`. Otherwise, a new field in `shop` would break other packages. `go vet` shows you all 13 lines.

### **Step 2 — `internal/auth`: no more SQL**

`auth.go` says "it knows nothing about HTTP". But it knows `db.Queries`, `sql.ErrNoRows` and PostgreSQL's error codes. If we moved it like this, `auth` would need the database, and the database would need `auth.User`: a circle. So we take way number 2, an interface. **It belongs to `auth`, because `auth` uses it:**

```go
// Store is what this package needs from a database. The comments name the
// errors that every Store must use.
type Store interface {
	CreateUser(ctx context.Context, u User, passwordHash []byte) error                      // ErrEmailTaken
	UserByEmail(ctx context.Context, email string) (u User, passwordHash []byte, err error) // ErrNoUser
	CreateSession(ctx context.Context, tokenHash []byte, userID string, expires time.Time) error
	UserBySession(ctx context.Context, tokenHash []byte, now time.Time) (User, error) // ErrNoSession
	DeleteSession(ctx context.Context, tokenHash []byte) error
	DeleteOldSessions(ctx context.Context, now time.Time) error
}

type Service struct {
	store     Store
	now       func() time.Time
	dummyHash []byte // compared when the email is unknown
}
```

(Add `ErrNoUser` to the other errors.) `NewAuth` becomes `New(store Store, now func() time.Time)`, and the methods become shorter:

```go
// UserByToken finds the user of a valid session, or returns ErrNoSession.
func (s *Service) UserByToken(ctx context.Context, token string) (User, error) {
	return s.store.UserBySession(ctx, tokenHash(token), s.now())
}

func (s *Service) Logout(ctx context.Context, token string) error {
	return s.store.DeleteSession(ctx, tokenHash(token))
}
```

```go
	// in Register
	if err := s.store.CreateUser(ctx, u, hash); err != nil {
		return User{}, err
	}
```

```go
	// in Login
	u, hash, err := s.store.UserByEmail(ctx, normalizeEmail(email))
	known := err == nil
	if err != nil && !errors.Is(err, ErrNoUser) {
		return "", time.Time{}, err // the database has a problem, not the user
	}
	if !known {
		hash = s.dummyHash
	}
```

The SQL goes to the other SQL, as methods of `PGStore` in **`shopapi/pgusers.go`**. Two of the six:

```go
func (s *PGStore) CreateUser(ctx context.Context, u auth.User, passwordHash []byte) error {
	err := s.q.CreateUser(ctx, db.CreateUserParams{ID: u.ID, Email: u.Email, Role: u.Role, PasswordHash: passwordHash})
	if isUniqueViolation(err) { // don't ask first: just try (Lesson 41)
		return auth.ErrEmailTaken
	}
	return err
}

func (s *PGStore) UserByEmail(ctx context.Context, email string) (auth.User, []byte, error) {
	u, err := s.q.UserByEmail(ctx, email)
	if errors.Is(err, sql.ErrNoRows) {
		return auth.User{}, nil, auth.ErrNoUser
	}
	return toUser(u), u.PasswordHash, err
}
```

Write the other four yourself. They look the same. Then move and rename:

```bash
mkdir -p internal/auth && mv shopapi/auth.go internal/auth/ && sed -i 's/^package main/package auth/' internal/auth/auth.go
for n in User RoleUser RoleAdmin ErrEmailTaken ErrBadLogin ErrNoSession; do
  gofmt -w -r "$n -> auth.$n" $(ls shopapi/*.go | grep -v pgusers)
done
gofmt -w -r 'NewAuth -> auth.New' shopapi/*.go
gofmt -w -r 'Auth -> auth.Service' shopapi/*.go
goimports -w internal/auth shopapi/*.go
```

In `main.go` and `shop_test.go`, call the variable `users` instead of `auth`, and pass `store` instead of `db.New(...)`.

One test doesn't compile any more, and that's good. `TestSessionExpires` changed `auth.now`, a private field. Now the clock comes in through the front door:

```go
func newRealShop(t *testing.T, now func() time.Time) (*PGStore, *auth.Service, http.Handler)
```

```go
	now := time.Now()
	_, users, routes := newRealShop(t, func() time.Time { return now })
	...
	now = now.Add(24*time.Hour + time.Second) // a day later
	checkError(t, me(), 401, "invalid_token")
```

All other tests pass `time.Now`.

### **Step 3 — `internal/postgres`: SQL in one place**

```bash
mkdir -p internal/postgres internal/pgtest
mv shopapi/{db,migrations,queries,database.go} internal/postgres/
for n in products orders users; do mv shopapi/pg$n.go internal/postgres/$n.go; done
mv shopapi/pgstore_test.go internal/postgres/store_test.go
mv shopapi/testdb_test.go internal/pgtest/pgtest.go
sed -i 's/^package main/package postgres/
  s#shop/shopapi/db#shop/internal/postgres/db#
  s/\bNewPGStore\b/NewStore/g; s/\bPGStore\b/Store/g
  s/\bopenDB\b/Open/g; s/\bnewMigrator\b/NewMigrator/g' internal/postgres/*.go
sed -i 's/\bNewPGStore\b/postgres.NewStore/g; s/\bPGStore\b/postgres.Store/g
  s/\bopenDB\b/postgres.Open/g; s/\bnewMigrator\b/postgres.NewMigrator/g' shopapi/*.go
```

If you have a `sqlc.yaml`, change its three paths to `internal/postgres/...`.

In `database.go`, delete the `var` block with `_ Store = (*Store)(nil)` and `_ OrderStore = (*Store)(nil)`. These interfaces belong to `httpapi`, and `postgres` must not know it. `main.go` passes the store to both, so the compiler still checks it.

And there was one more secret connection: `writeError` called `isInvalidText`, so our HTTP code depended on the PostgreSQL driver. Now the error is translated where it appears:

```go
// clean replaces PostgreSQL's error for text that it can't store (a zero
// character, or bytes that aren't UTF-8). Nobody outside should need pgconn.
func clean(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "22021" {
		return shop.ErrInvalidText
	}
	return err
}
```

Use `clean` in `inTx` and wherever a method of `Store` returns an error from a query. `writeError` then asks for `errors.Is(err, shop.ErrInvalidText)`. Did you forget one? `TestStrangeText` and `FuzzSearch` will tell you.

Also add a small method, so that nobody outside needs the pool:

```go
func (s *Store) Ping(ctx context.Context) error { return s.pool.PingContext(ctx) }
```

In `main.go` and `shop_test.go`, use `ping: store.Ping`. Then let `goimports -w internal shopapi` repair the imports.

### **Test helpers for two packages**

`newDB` is now needed in two packages. But **nobody can import a `_test.go` file**. So the helpers become a normal package, `internal/pgtest`. Only tests import it, so it never gets into your program. In `pgtest.go`, remove the build tag, and rename:

| Before | After |
| --- | --- |
| `TestMain` | `pgtest.Main` |
| `newDB` | `pgtest.DB` |
| `newStore`, `product`, `checkStock` (from `store_test.go`) | `pgtest.Store`, `pgtest.Product`, `pgtest.CheckStock` |
| `testTime` (for the database tests) | `pgtest.Time` |

`pgtest.Store` can't reach the private `store.q` any more. It uses `store.CreateUser`, like everyone else:

```go
// Store returns a store with the user U-1 and these products.
func Store(t testing.TB, products ...shop.Product) *postgres.Store {
	t.Helper()
	store := postgres.NewStore(DB(t))
	rahim := auth.User{ID: "U-1", Email: "rahim@example.com", Role: auth.RoleUser}
	if err := store.CreateUser(t.Context(), rahim, []byte("x")); err != nil {
		t.Fatal(err)
	}
	for _, p := range products {
		if err := store.Create(t.Context(), p); err != nil {
			t.Fatal(err)
		}
	}
	return store
}
```

Every package with database tests needs this line:

```go
func TestMain(m *testing.M) { pgtest.Main(m) }
```

And then:

```
package example.com/shop/internal/postgres
	imports example.com/shop/internal/postgres from store_test.go: import cycle not allowed in test
```

The tests of `postgres` import `pgtest`, and `pgtest` imports `postgres`. Go has a solution for exactly this: a test file may belong to the package **`postgres_test`**. It's in the same folder, but it's a different package, and sees `postgres` from outside.

```go
package postgres_test // from outside: pgtest imports postgres
```

Only `warmUp` really needs something private, the pool. For that, there's a well-known trick, **`internal/postgres/export_test.go`**:

```go
package postgres

import "database/sql"

// Pool exists only while this package is being tested.
func (s *Store) Pool() *sql.DB { return s.pool }
```

The name ends in `_test.go`, so this method isn't in your real program.

Last, sort the tests by what they test:

- `TestCancelledRequestLeavesNothing` moves from `shop_test.go` to `store_test.go`. It's about transactions
- `testStore`, the contract, stays next to the interface. So replace `TestPGStore` by this test in `shop_test.go`:

```go
func TestRealStore(t *testing.T) {
	t.Parallel()
	testStore(t, pgtest.Store(t))
}
```

- `TestMigrationsDownAndUp` can't use `testStore` any more. At its end, creating one product is enough

### **Step 4 — `internal/httpapi` and `cmd/shopapi`**

What's left is HTTP, and `main.go`.

```bash
mkdir -p cmd/shopapi internal/httpapi
mv shopapi/main.go cmd/shopapi/
mv shopapi/orderhttp.go internal/httpapi/orders.go
mv shopapi/authhttp.go internal/httpapi/auth.go
mv shopapi/repository.go internal/httpapi/stores.go
mv shopapi/*.go internal/httpapi/
rmdir shopapi
sed -i 's/^package main/package httpapi/' internal/httpapi/*.go
```

The fields of `Server` are private, so `main` can't fill them. In **`internal/httpapi/server.go`**:

```go
// Deps is everything a Server needs from outside. All fields are required.
type Deps struct {
	Products Store
	Orders   OrderStore
	Auth     AuthService
	Ping     func(context.Context) error // is the database there?
	Now      func() time.Time
	Logger   *slog.Logger
}

type Server struct {
	store  Store
	orders OrderStore
	auth   AuthService
	now    func() time.Time
	bg     *Background
	ready  atomic.Bool
	ping   func(context.Context) error
	logger *slog.Logger
}

func New(d Deps) *Server {
	return &Server{
		store: d.Products, orders: d.Orders, auth: d.Auth, ping: d.Ping, now: d.Now,
		logger: d.Logger, bg: &Background{logger: d.Logger},
	}
}

// Run serves requests until ctx ends, then shuts down cleanly.
func (s *Server) Run(ctx context.Context, cfg Config) error {
	handler := chain(s.Routes(),
		withRequestID,
		withTimeout(cfg.RequestTimeout), // outside the logger, or r.Pattern is lost (Lesson 37)
		logRequests(s.logger),
		recoverPanics(s.logger),
		cors(cfg.Origin),
	)
	return serve(ctx, cfg, newHTTPServer(cfg, handler, s.logger), &s.ready, s.bg, s.logger)
}
```

The chain of middleware came from `main.go`. Its order is important, and that's knowledge of `httpapi`. `Config` gets one more field for it, `Origin string`. `newRealShop` now also uses `New(Deps{...})`, so the constructor is tested, too.

**`cmd/shopapi/config.go`**

```go
package main

import (
	"errors"
	"flag"
	"time"

	"example.com/shop/internal/httpapi"
)

type config struct {
	http          httpapi.Config
	databaseURL   string
	dbConns       int
	adminEmail    string // optional
	adminPassword string
	migrate       bool // change the tables, then stop
}

// loadConfig is the only place that reads flags and environment variables.
//
// Usage: shopapi [flags]          runs the API
//
//	shopapi [flags] migrate  changes the tables, then stops
func loadConfig(args []string, getenv func(string) string) (config, error) {
	cfg := config{
		databaseURL:   getenv("DATABASE_URL"),
		adminEmail:    getenv("ADMIN_EMAIL"),
		adminPassword: getenv("ADMIN_PASSWORD"),
	}
	flags := flag.NewFlagSet("shopapi", flag.ContinueOnError)
	flags.StringVar(&cfg.http.Addr, "addr", "localhost:8080", "address to listen on")
	flags.StringVar(&cfg.http.Origin, "origin", "http://localhost:5173", "web page allowed to call this API")
	flags.DurationVar(&cfg.http.RequestTimeout, "request-timeout", 10*time.Second, "time limit per request")
	flags.DurationVar(&cfg.http.DrainDelay, "drain-delay", 0, "wait before closing the port")
	flags.DurationVar(&cfg.http.Grace, "grace", 20*time.Second, "time to finish running work")
	flags.IntVar(&cfg.dbConns, "db-conns", 10, "size of the connection pool")
	if err := flags.Parse(args); err != nil {
		return config{}, err
	}

	var errs []error // all problems at once, not one per start
	if cfg.databaseURL == "" {
		errs = append(errs, errors.New("DATABASE_URL is not set"))
	}
	if cfg.dbConns < 2 {
		errs = append(errs, errors.New("-db-conns must be at least 2")) // migrating needs two
	}
	if cfg.http.RequestTimeout <= 0 {
		errs = append(errs, errors.New("-request-timeout must be above 0"))
	}
	switch flags.Arg(0) {
	case "":
	case "migrate":
		cfg.migrate = true
	default:
		errs = append(errs, errors.New("unknown command: "+flags.Arg(0)))
	}
	return cfg, errors.Join(errs...)
}
```

`args` and `getenv` are parameters, so the test needs neither real flags nor real environment variables:

**`cmd/shopapi/config_test.go`**

```go
package main

import (
	"strings"
	"testing"
	"time"
)

func TestLoadConfig(t *testing.T) {
	env := map[string]string{"DATABASE_URL": "postgres://shop"}
	getenv := func(name string) string { return env[name] }

	cfg, err := loadConfig([]string{"-grace", "5s", "migrate"}, getenv)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.databaseURL != "postgres://shop" || cfg.http.Grace != 5*time.Second || !cfg.migrate {
		t.Errorf("cfg = %+v", cfg)
	}
	if cfg.http.Addr != "localhost:8080" {
		t.Errorf("default address = %q", cfg.http.Addr)
	}

	env = nil
	_, err = loadConfig([]string{"-db-conns", "1", "migrat"}, getenv)
	if err == nil {
		t.Fatal("no error for a broken configuration")
	}
	for _, want := range []string{"DATABASE_URL", "-db-conns", "migrat"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q is missing in: %v", want, err)
		}
	}
}
```

And **`cmd/shopapi/main.go`** is now nothing but connections:

```go
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"example.com/shop/internal/auth"
	"example.com/shop/internal/httpapi"
	"example.com/shop/internal/postgres"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	slog.SetDefault(logger)

	cfg, err := loadConfig(os.Args[1:], os.Getenv)
	if errors.Is(err, flag.ErrHelp) {
		return // the flag package has already printed the help
	}
	if err != nil {
		logger.Error("bad configuration", "error", err)
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop) // from now on, a second Ctrl+C kills the program

	if err := run(ctx, cfg, logger); err != nil {
		logger.Error("stopped with an error", "error", err)
		os.Exit(1)
	}
}

// run builds everything and connects it. This is the only function that
// knows all packages.
func run(ctx context.Context, cfg config, logger *slog.Logger) error {
	pool, err := postgres.Open(ctx, cfg.databaseURL, cfg.dbConns)
	if err != nil {
		return err
	}
	defer pool.Close() // runs last, after the last request

	migrator, err := postgres.NewMigrator(pool)
	if err != nil {
		return err
	}
	if cfg.migrate {
		results, err := migrator.Up(ctx)
		logger.Info("migrated", "applied", len(results))
		return err
	}
	if pending, err := migrator.HasPending(ctx); err != nil {
		return err
	} else if pending {
		return errors.New("the database is out of date: run 'shopapi migrate' first")
	}

	store := postgres.NewStore(pool)
	users, err := auth.New(store, time.Now)
	if err != nil {
		return fmt.Errorf("prepare authentication: %w", err)
	}
	if cfg.adminEmail != "" {
		_, err := users.Register(ctx, cfg.adminEmail, cfg.adminPassword, auth.RoleAdmin)
		if err != nil && !errors.Is(err, auth.ErrEmailTaken) { // exists since the first start
			return fmt.Errorf("create administrator: %w", err)
		}
	}

	api := httpapi.New(httpapi.Deps{
		Products: store,
		Orders:   store,
		Auth:     users,
		Ping:     store.Ping,
		Now:      time.Now,
		Logger:   logger,
	})
	return api.Run(ctx, cfg.http)
}
```

If you want to know how this program is built, read `run`, from top to bottom. It's one page. That's the whole "DI container".

### **Does it still work?**

```
$ go test -tags integration ./...
ok  	example.com/shop/cmd/shopapi	0.003s
?   	example.com/shop/internal/auth	[no test files]
ok  	example.com/shop/internal/httpapi	1.990s
?   	example.com/shop/internal/pgtest	[no test files]
ok  	example.com/shop/internal/postgres	0.738s
?   	example.com/shop/internal/postgres/db	[no test files]
ok  	example.com/shop/internal/shop	0.003s
```

And start it (with a database as in Lesson 47):

```
$ go run ./cmd/shopapi -db-conns 1 migrat
level=ERROR msg="bad configuration" error="DATABASE_URL is not set\n-db-conns must be at least 2\nunknown command: migrat"

$ export DATABASE_URL=postgres://...
$ go run ./cmd/shopapi migrate
$ go run ./cmd/shopapi
```

Three mistakes, one message. The old version ignored `migrat` and simply started the server.

Now ask Go who needs whom:

```
$ go list -f '{{.ImportPath}}: {{join .Imports " "}}' ./internal/shop
$ go list -deps ./internal/httpapi | grep pgx
```

The second command prints **nothing**. Our HTTP code doesn't know the driver any more. In the old version, it was impossible to even ask that question.

### **What did we practice?**

- **The compiler found three wrong dependencies:** rules that knew HTTP, a login that knew SQL, and HTTP code that knew PostgreSQL. In one big package, they were invisible
- **The tests made it possible.** Moving 3000 lines without tests is gambling
- **A few tests had to change,** because they used private things. A test that only uses the public side survives a move
- **`httpapi` stayed large.** Orders, products and login could be packages of their own, but they share `Server`, `readJSON` and the middleware. Splitting has a price, too
- **We made one compromise:** `shop.Product` has JSON tags. Strictly, only `httpapi` should know JSON. That would mean a second struct and copying every field. Do it when the two really differ

## **6. When should you split?**

Split if:

- You want to **forbid** something ("no SQL in the handlers")
- Two programs need the same code
- You can describe the package in one sentence, without "and"

Don't split because a file is long, or because a diagram looks better. One package with 30 files is better than 30 packages with one file each. We waited until Lesson 53, and that wasn't too late.

## **7. Common mistakes**

| Mistake                                         | Fix |
| ----------------------------------------------- | --- |
| Ten empty folders on the first day              | Start with `main.go` |
| `utils`, `common`, `helpers`                    | Name it after its topic |
| `models/`, `controllers/`, `services/`          | Packages by topic |
| Everything in `pkg/`                            | `internal/`, until somebody outside needs it |
| The interface next to its implementation        | Next to the code that uses it |
| An interface for everything                     | Only where you have two versions, such as a fake |
| A constructor that calls `sql.Open` or `os.Getenv` | Pass the result in |
| `var DB *sql.DB`                                | A field in a struct |
| Exporting something only for a test             | `export_test.go`, or test from outside |
| Business logic in `cmd/`                        | `main` only connects |
| Moving and improving in one commit              | Two commits |

## **8. Practice exercises**

### **Exercise 1 — Who may import whom?**

Which of these imports are allowed? Which ones does the compiler refuse, and which ones are only a bad idea?

1. `internal/shop` imports `internal/postgres`
2. `cmd/shopapi` imports `internal/auth`
3. `internal/httpapi` imports `internal/postgres`
4. `example.com/another-project` imports `example.com/shop/internal/shop`

### **Exercise 2 — The login without a database**

`auth` has no tests of its own yet. Write a fake `Store` with maps, and test `Register`, `Login`, an expired session, and an unknown email. `bcrypt` is slow. How could you make it faster, only in tests?

### **Exercise 3 — A hidden dependency**

There's still a global variable in `httpapi`. Look at `writeError` and `writeJSON`: where do their log messages go? Pass in a logger. What do you have to change? Is it worth it?

### **Exercise 4 — A second program**

Write `cmd/shopadmin`, which makes a user an administrator: `shopadmin promote rahim@example.com`. Which packages can you use without any change? What's missing in `postgres.Store`?

### **Exercise 5 — A guard**

Write a test that fails if `internal/httpapi` ever depends on `pgx`. Use `go list -deps` with `os/exec` (Lesson 13).

### **Exercise 6 — Find the problems**

```go
package utils

var DB *sql.DB

func init() {
	DB, _ = sql.Open("pgx", os.Getenv("DATABASE_URL"))
}

type ProductServiceInterface interface {
	GetProduct(id string) (*Product, error)
}

type ProductService struct{}

func NewProductService() ProductServiceInterface {
	return &ProductService{}
}

func (s *ProductService) GetProduct(id string) (*Product, error) {
	log.Println("loading at", time.Now())
	row := DB.QueryRow("SELECT id, name FROM products WHERE id = $1", id)
	...
}
```

There are at least six. What happens in a test that only wants to use another function from `utils`?

### **Bonus — Without the database**

Write `internal/memory`, a store that keeps everything in maps, and a flag `-memory` that starts the shop without PostgreSQL. Which packages do you have to change? If the answer is more than `cmd/shopapi`, something is wrong. Does your store pass `testStore`?

## **Phase 7 progress**

**Testing + Project Structure**

# **6/7**

- 48\. `testing` Basics ✅
- 49\. Testing HTTP ✅
- 50\. Fakes & Mocks via Interfaces ✅
- 51\. Integration Tests ✅
- 52\. Benchmarks & Fuzzing ✅
- 53\. Project Layout & Dependency Injection ✅
- 54\. Tooling + Phase 7 capstone

Next lesson — **Lesson 54: Tooling**: `gofmt`, `go vet`, `staticcheck`, `golangci-lint`, a Makefile and `go generate`. You'll put everything that you typed by hand today behind one command. Then comes the Phase 7 capstone.
