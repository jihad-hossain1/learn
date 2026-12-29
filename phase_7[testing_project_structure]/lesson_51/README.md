# **Phase 7 — Testing + Project Structure**

## **Lesson 51: Integration Tests**

Phase 7

Lesson 51 of 54 (Phase 7: 4 of 7)

Intermediate

Your tests with fakes are fast. But they say nothing about your SQL, your transactions or your locks, because none of that is used. An **integration test** runs your code together with the real thing. Here, that's PostgreSQL.

We'll make mistakes on purpose again at the end: 12 of them. The tests from Lessons 48 to 50 find **none**. The new ones find all 12.

| Node.js / Jest                         | Go |
| -------------------------------------- | --- |
| `*.integration.test.js` + a second config | A **build tag**: `//go:build integration` |
| `globalSetup` / `globalTeardown`       | `TestMain` (per package) |
| `beforeEach`: empty all tables         | A fresh database for every test |
| `testcontainers` (npm)                 | `testcontainers-go` |

### **What you'll learn**

- Build tags: keeping slow tests apart from fast ones
- A PostgreSQL only for tests, in Podman
- A separate database for every test, in a few milliseconds
- Testing with many customers at once, and how such a test can fool you
- **Project:** the real store, the real login, and the bug from Lesson 50

## **1. A PostgreSQL only for tests**

Don't use `learn-go-db`. Tests create and delete things, and your own data doesn't belong there.

```
podman run -d --rm --name shop-test-db \
  -e POSTGRES_USER=learn -e POSTGRES_PASSWORD=learn \
  -p 127.0.0.1:5435:5432 --tmpfs /var/lib/postgresql \
  docker.io/library/postgres:18 -c fsync=off -c deadlock_timeout=50ms

export TEST_DATABASE_URL=postgres://learn:learn@localhost:5435/learn
```

- **`--tmpfs`** keeps all data in memory. When the container stops, everything is gone
- **`fsync=off`** means: don't wait for the disk. In real life, a power cut would destroy your data. Here, there's nothing to lose
- **`deadlock_timeout=50ms`:** normally, PostgreSQL waits a whole second before it looks for a deadlock. A test that fails should do so quickly
- **`TEST_DATABASE_URL`, not `DATABASE_URL`.** One day, your shell will have the address of the real shop in `DATABASE_URL`, and you'll type `go test`. With two names, nothing happens

On my computer, this container was ready after 1.2 seconds, instead of 13 with normal settings. The database tests of this lesson took 0.3 seconds instead of 3 to 15.

When you've finished for today: `podman stop shop-test-db`.

## **2. Build tags**

Get the packages first:

```
cp -r _start/shopapi .
go get golang.org/x/crypto@v0.47.0 github.com/jackc/pgx/v5@v5.8.0 github.com/pressly/goose/v3@v3.26.0
go mod tidy
```

**`first/first_test.go`**

```go
//go:build integration

package first

import (
	"database/sql"
	"os"
	"slices"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// Do Go and PostgreSQL sort names in the same way?
func TestSorting(t *testing.T) {
	db, err := sql.Open("pgx", os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	rows, err := db.QueryContext(t.Context(),
		`SELECT name FROM (VALUES ('mouse'), ('Laptop'), ('Phone')) AS v (name) ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		got = append(got, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	want := slices.Sorted(slices.Values(got)) // what a fake would do
	if !slices.Equal(got, want) {
		t.Errorf("PostgreSQL: %q, Go: %q", got, want)
	}
}
```

The first line is the **build tag**. Without the tag, the compiler doesn't even look at this file. It must be at the very top, with an **empty line** after it.

```
$ go test ./...                             # only the fast tests
$ go test -tags integration ./...           # all of them
```

```
--- FAIL: TestSorting (0.01s)
    first_test.go:42: PostgreSQL: ["Laptop" "mouse" "Phone"], Go: ["Laptop" "Phone" "mouse"]
```

This test **fails**, and that's the lesson: PostgreSQL sorts like a dictionary here, and Go compares bytes, so all capital letters come first. A fake that sorts names with `slices.Sort` would show your customers a different order from the real shop. (Delete the folder `first/` afterwards, or `go test -tags integration ./...` stays red.)

### **Other ways**

| | Without a database | Danger |
| --- | --- | --- |
| **Build tag** | Not compiled | Your editor and `go vet` skip the file, too |
| `t.Skip` if the variable is missing | Skipped | In CI, a typing mistake in the variable skips everything, and all is green |
| `testing.Short()` | Runs, unless you use `-short` | Everybody has to know about `-short` |

We use the tag. And if somebody sets the tag but forgets the database, the tests must **fail**, not skip.

In VS Code, add this to `.vscode/settings.json`, so that the editor sees the files: `"go.buildTags": "integration"`. In the terminal: `go vet -tags integration ./...`.

## **3. Every test needs a clean database**

If two tests share a database, one sees the other's mouse. Then the result depends on the order.

| | Idea | Problem |
| --- | --- | --- |
| Transaction | Start one, test, roll back | `PlaceOrder` starts its **own** transactions, and 50 customers need several connections |
| `TRUNCATE` | Empty all tables before each test | Only one test at a time |
| **Own database** | Each test creates one | Running all migrations every time is slow |

PostgreSQL has a trick for the last one. It can **copy** a database:

```sql
CREATE DATABASE test_abc TEMPLATE test_template;
```

So we run the migrations **once**, into a template, and every test gets its own copy. Then tests can also run side by side, with `t.Parallel()`.

Two rules: nobody may be connected to the template while it's copied, and `DROP DATABASE ... WITH (FORCE)` throws out anybody who is still connected.

## **4. `TestMain`**

Where does "once" go? If a package has a function `TestMain`, Go calls **it** instead of the tests:

```go
func TestMain(m *testing.M) {
	// before
	code := m.Run() // all tests of this package
	// after
	os.Exit(code)
}
```

- **`os.Exit` skips every `defer`.** So put the real work into a second function, and call only that one here
- There's one `TestMain` per **package**, not per file
- **You rarely need it.** For one test, `t.Cleanup` is better

## **5. Many customers at once**

A lock is only tested if somebody really has to wait. Here are three ways in which such a test can fool you. All of them happened while this lesson was being written.

### **It passes, although the lock is missing**

50 goroutines want the last laptop. I removed `FOR UPDATE`, and the test **still passed**. Why?

At the beginning, the pool has **one** open connection. While the others are still connecting, this one quietly serves customer after customer. Nothing ever happens at the same time. The solution is to open all connections first (`warmUp` below). Then, without the lock:

```
pgstore_test.go:137: ERROR: new row for relation "products" violates check constraint "products_stock_check" (SQLSTATE 23514)
pgstore_test.go:141: sold 1, too late 40, want 1 and 49
```

You can also see why the `CHECK` in the table is worth having. It saved the shop from selling 10 laptops.

**Remember:** a test for a lock is only worth something if you've seen it fail **without** the lock.

### **It only fails sometimes**

Next, I removed `ORDER BY id` from the query that locks the products. Then two orders can lock the mouse and the cable in different order, and block each other (Lesson 43). With 100 orders, the test noticed that in only 7 of 12 runs. With 500 orders, in 12 of 12.

So don't try it only once. And if a test fails "only sometimes", don't just run it again until it's green. It may be the only one that tells you the truth.

### **It never ends**

Another mistake on purpose: `PlaceOrder` uses `s.q` instead of `q`, and so needs a **second** connection inside its transaction. Ten customers hold ten connections, and each waits for an eleventh (Lesson 43). The test doesn't fail. It hangs, for **10 minutes**. That's Go's normal time limit. So:

```
go test -tags integration -timeout 60s ./shopapi
```

After 60 seconds, Go stops and shows where every goroutine is waiting. (The cleanups don't run then, so some `test_...` databases are left over. They disappear with the container.)

## **6. testcontainers-go**

With this package, the test starts its own container. Nobody has to remember `podman run`:

```go
//go:build integration

package containers

import (
	"database/sql"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

func TestWithContainer(t *testing.T) {
	ctx := t.Context()
	server, err := postgres.Run(ctx, "docker.io/library/postgres:18", postgres.BasicWaitStrategies())
	testcontainers.CleanupContainer(t, server) // also after an error
	if err != nil {
		t.Fatal(err)
	}
	url, err := server.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("pgx", url)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version string
	if err := db.QueryRowContext(ctx, "SHOW server_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	t.Log("PostgreSQL", version)
}
```

With Podman, it needs two variables:

```
systemctl --user start podman.socket
export DOCKER_HOST=unix:///run/user/$(id -u)/podman/podman.sock
export TESTCONTAINERS_RYUK_DISABLED=true

go get github.com/testcontainers/testcontainers-go/modules/postgres@v0.44.0
go test -tags integration -v ./containers
```

```
    containers_test.go:34: PostgreSQL 18.7 (Debian 18.7-1.pgdg13+5)
--- PASS: TestWithContainer (8.69s)
```

- **Ryuk** is a helper container that cleans up after a crash. It often makes trouble with Podman, so we switch it off. After a crash, look at `podman ps -a` yourself
- **v0.44.0,** because newer versions need Go 1.26. It also wants a newer `pgx` than our shop. So try it in a **separate folder with its own `go.mod`**, not here
- **Start one container for all tests,** in `TestMain`. Not one per test

| | Your own container | testcontainers |
| --- | --- | --- |
| Before the first test | One command | Nothing |
| Each `go test` | Starts at once | Waits for PostgreSQL every time |
| New packages in `go.mod` | None | More than 20 |

For this course, we stay with our own container. In a team, testcontainers is a good choice: `git clone`, `go test`, done.

## **7. Practical project — The real shop**

You've already copied `shopapi`, or you continue with your own from Lesson 50.

**`shopapi/testdb_test.go`** — a database for every test

```go
//go:build integration

package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
)

var (
	testServer *sql.DB // for creating and dropping databases
	template   string  // an empty shop that every test gets a copy of
)

// TestMain runs once, around all tests of this package.
func TestMain(m *testing.M) {
	code, err := runTests(m)
	if err != nil {
		fmt.Fprintln(os.Stderr, "integration tests:", err)
		code = 1
	}
	os.Exit(code) // skips defers, so they are in runTests
}

func runTests(m *testing.M) (code int, err error) {
	ctx := context.Background()
	if os.Getenv("TEST_DATABASE_URL") == "" {
		return 1, errors.New("TEST_DATABASE_URL is not set")
	}
	if testServer, err = openDB(ctx, os.Getenv("TEST_DATABASE_URL"), 5); err != nil {
		return 1, err
	}
	defer testServer.Close()

	template = randomName()
	if _, err := testServer.ExecContext(ctx, "CREATE DATABASE "+template); err != nil {
		return 1, err
	}
	defer func() { err = errors.Join(err, dropDB(template)) }()
	if err := migrateTemplate(ctx); err != nil {
		return 1, err
	}
	return m.Run(), nil
}

// migrateTemplate uses our real migrations, so they are tested, too.
func migrateTemplate(ctx context.Context) error {
	pool, err := openDB(ctx, databaseURL(template), 2)
	if err != nil {
		return err
	}
	defer pool.Close() // nobody may be connected to it while it's copied
	migrator, err := newMigrator(pool)
	if err != nil {
		return err
	}
	_, err = migrator.Up(ctx)
	return err
}

// newDB gives a test its own empty shop database.
func newDB(t *testing.T) *sql.DB {
	t.Helper()
	name := randomName()
	if _, err := testServer.ExecContext(t.Context(), "CREATE DATABASE "+name+" TEMPLATE "+template); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := dropDB(name); err != nil {
			t.Error(err)
		}
	})
	pool, err := openDB(t.Context(), databaseURL(name), 10)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() }) // runs before dropDB
	return pool
}

// dropDB doesn't use t.Context(): that one has ended when a cleanup runs.
func dropDB(name string) error {
	_, err := testServer.ExecContext(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)")
	return err
}

func randomName() string { return "test_" + strings.ToLower(rand.Text()) }

// databaseURL is TEST_DATABASE_URL with another database name.
func databaseURL(name string) string {
	u, err := url.Parse(os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		panic(err) // openDB has already accepted it
	}
	u.Path = "/" + name
	return u.String()
}
```

**`shopapi/pgstore_test.go`** — SQL, transactions and locks

```go
//go:build integration

package main

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"example.com/shop/shopapi/db"
)

// newStore returns a store with the user U-1 and these products.
func newStore(t *testing.T, products ...Product) *PGStore {
	t.Helper()
	store := NewPGStore(newDB(t))
	err := store.q.CreateUser(t.Context(), db.CreateUserParams{
		ID: "U-1", Email: "rahim@example.com", Role: RoleUser, PasswordHash: []byte("x"),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range products {
		if err := store.Create(t.Context(), p); err != nil {
			t.Fatal(err)
		}
	}
	return store
}

func product(id, name, category string, price, stock int) Product {
	return Product{ID: id, Name: name, Category: category, Price: price, Stock: stock, CreatedAt: testTime}
}

func checkStock(t *testing.T, store Store, id string, want int) {
	t.Helper()
	p, err := store.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if p.Stock != want {
		t.Errorf("stock of %s = %d, want %d", id, p.Stock, want)
	}
}

// warmUp opens all ten connections. Without it, one connection would do most
// of the work while the others are still connecting, and nothing would collide.
func warmUp(t *testing.T, store *PGStore) {
	t.Helper()
	for range 10 {
		conn, err := store.pool.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close() // at the end of warmUp: back into the pool
	}
}

// atOnce runs fn n times at the same moment and waits for all of them.
func atOnce(n int, fn func(i int)) {
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		wg.Go(func() {
			<-start
			fn(i)
		})
	}
	close(start)
	wg.Wait()
}

func TestPGStore(t *testing.T) {
	t.Parallel()
	testStore(t, NewPGStore(newDB(t))) // the same promises as the fake
}

func TestListSQL(t *testing.T) {
	t.Parallel()
	store := newStore(t,
		product("LAP-1", "Laptop", "computers", 74500, 3),
		product("MOU-1", "Mouse", "accessories", 850, 10),
		product("MOU-2", "Gaming Mouse", "accessories", 2500, 5),
		product("CAB-1", "Cable 100% copper", "accessories", 850, 7),
	)
	tests := []struct {
		name   string
		filter ProductFilter
		want   []string
		total  int
	}{
		{"all, by id", ProductFilter{Limit: 20}, []string{"CAB-1", "LAP-1", "MOU-1", "MOU-2"}, 4},
		{"category", ProductFilter{Category: "computers", Limit: 20}, []string{"LAP-1"}, 1},
		{"search ignores case", ProductFilter{Search: "MOUSE", Limit: 20}, []string{"MOU-1", "MOU-2"}, 2},
		{"% is an ordinary character", ProductFilter{Search: "%", Limit: 20}, []string{"CAB-1"}, 1},
		{"the maximum is included", ProductFilter{MaxPrice: 850, Limit: 20}, []string{"CAB-1", "MOU-1"}, 2},
		{"cheap first, then by id", ProductFilter{Sort: "price", Limit: 20}, []string{"CAB-1", "MOU-1", "MOU-2", "LAP-1"}, 4},
		{"expensive first", ProductFilter{Sort: "price_desc", Limit: 20}, []string{"LAP-1", "MOU-2", "CAB-1", "MOU-1"}, 4},
		{"second page", ProductFilter{Offset: 3, Limit: 3}, []string{"MOU-2"}, 4},
		{"after the last page", ProductFilter{Offset: 30, Limit: 3}, nil, 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			page, total, err := store.List(t.Context(), tt.filter)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, p := range page {
				got = append(got, p.ID)
			}
			if !slices.Equal(got, tt.want) || total != tt.total {
				t.Errorf("got %q of %d, want %q of %d", got, total, tt.want, tt.total)
			}
		})
	}
}

// 50 customers want the last laptop.
func TestLastLaptop(t *testing.T) {
	t.Parallel()
	store := newStore(t, product("LAP-1", "Laptop", "computers", 74500, 1))
	warmUp(t, store)
	var sold, tooLate atomic.Int64
	atOnce(50, func(int) {
		_, _, err := store.PlaceOrder(t.Context(), "U-1", "", []OrderLine{{"LAP-1", 1}}, testTime)
		var stockErr *StockError
		switch {
		case err == nil:
			sold.Add(1)
		case errors.As(err, &stockErr):
			tooLate.Add(1)
		default:
			t.Error(err)
		}
	})
	if sold.Load() != 1 || tooLate.Load() != 49 {
		t.Errorf("sold %d, too late %d, want 1 and 49", sold.Load(), tooLate.Load())
	}
	checkStock(t, store, "LAP-1", 0)
}

// A nervous customer clicks 20 times. The key is the same every time.
func TestSameKeyAtOnce(t *testing.T) {
	t.Parallel()
	store := newStore(t, product("MOU-1", "Mouse", "accessories", 850, 100))
	warmUp(t, store)
	var created atomic.Int64
	ids := make([]string, 20)
	atOnce(len(ids), func(i int) {
		o, isNew, err := store.PlaceOrder(t.Context(), "U-1", "k-1", []OrderLine{{"MOU-1", 2}}, testTime)
		if err != nil {
			t.Error(err)
		}
		if isNew {
			created.Add(1)
		}
		ids[i] = o.ID
	})
	if created.Load() != 1 || len(slices.Compact(ids)) != 1 {
		t.Errorf("%d orders created, IDs: %q, want one", created.Load(), ids)
	}
	checkStock(t, store, "MOU-1", 98)

	_, _, err := store.PlaceOrder(t.Context(), "U-1", "k-1", []OrderLine{{"MOU-1", 3}}, testTime)
	if !errors.Is(err, ErrKeyReused) {
		t.Errorf("another order with the same key: %v, want ErrKeyReused", err)
	}
}

// Half of the customers order A and B, the others B and A. Many orders,
// because it takes some luck to see a deadlock.
func TestNoDeadlock(t *testing.T) {
	t.Parallel()
	store := newStore(t,
		product("A", "Mouse", "accessories", 850, 1000),
		product("B", "Cable", "accessories", 200, 1000))
	warmUp(t, store)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	atOnce(500, func(i int) {
		lines := []OrderLine{{"A", 1}, {"B", 1}}
		if i%2 == 0 {
			slices.Reverse(lines)
		}
		_, _, err := store.PlaceOrder(ctx, "U-1", "", lines, testTime)
		if err != nil && ctx.Err() == nil {
			t.Error(err)
			cancel() // one error is enough: stop the others
		}
	})
	if !t.Failed() {
		checkStock(t, store, "A", 500)
		checkStock(t, store, "B", 500)
	}
}

func TestOrderAllOrNothing(t *testing.T) {
	t.Parallel()
	store := newStore(t,
		product("LAP-1", "Laptop", "computers", 74500, 1),
		product("MOU-1", "Mouse", "accessories", 850, 10))
	place := func(laptops int) (Order, error) {
		o, _, err := store.PlaceOrder(t.Context(), "U-1", "k-1", []OrderLine{{"MOU-1", 2}, {"LAP-1", laptops}}, testTime)
		return o, err
	}

	var stockErr *StockError
	if _, err := place(5); !errors.As(err, &stockErr) {
		t.Fatalf("error = %v, want a StockError", err)
	}
	checkStock(t, store, "MOU-1", 10)
	if _, total, err := store.Orders(t.Context(), "U-1", 0, 20); err != nil || total != 0 {
		t.Errorf("%d orders, %v, want none", total, err)
	}

	// The key wasn't used up, either.
	o, err := place(1)
	if err != nil || o.Total != 2*850+74500 {
		t.Errorf("order = %+v, %v", o, err)
	}
	checkStock(t, store, "LAP-1", 0)
}

// The customer cancels while we ship. Only one of them may win.
func TestCancelOrShip(t *testing.T) {
	t.Parallel()
	store := newStore(t, product("MOU-1", "Mouse", "accessories", 850, 10))
	warmUp(t, store)
	for range 20 {
		o, _, err := store.PlaceOrder(t.Context(), "U-1", "", []OrderLine{{"MOU-1", 10}}, testTime)
		if err != nil {
			t.Fatal(err)
		}
		errs := make([]error, 4)
		atOnce(len(errs), func(i int) {
			if i == 0 {
				_, errs[i] = store.ShipOrder(t.Context(), o.ID)
			} else {
				_, errs[i] = store.CancelOrder(t.Context(), o.ID)
			}
		})
		won := 0
		for _, err := range errs {
			if err == nil {
				won++
			} else if !errors.Is(err, ErrOrderStatus) {
				t.Error(err)
			}
		}
		if won != 1 {
			t.Errorf("%d of them succeeded, want 1", won)
		}
		want := 10 // cancelled: everything is back, exactly once
		if errs[0] == nil {
			want = 0 // shipped
		}
		checkStock(t, store, "MOU-1", want)
		if _, err := store.Update(t.Context(), "MOU-1", func(p *Product) error { p.Stock = 10; return nil }); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMigrationsDownAndUp(t *testing.T) {
	t.Parallel()
	pool := newDB(t)
	migrator, err := newMigrator(pool)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.DownTo(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.Up(t.Context()); err != nil {
		t.Fatal(err)
	}
	testStore(t, NewPGStore(pool))
}
```

**`shopapi/shop_test.go`** — everything together

```go
//go:build integration

package main

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"example.com/shop/shopapi/db"
)

// newRealShop is wired like main.go: real store, real login, no fakes.
func newRealShop(t *testing.T) (*PGStore, *Auth, http.Handler) {
	t.Helper()
	store := newStore(t, product("MOU-1", "Mouse", "accessories", 850, 10))
	auth, err := NewAuth(db.New(store.pool), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	bg, _ := newBackground()
	server := &Server{store: store, orders: store, auth: auth, now: time.Now, bg: bg, ping: store.pool.PingContext}
	return store, auth, server.Routes()
}

const karimJSON = `{"email":"karim@example.com","password":"karim's password"}`

// One customer, from the registration to the logout.
func TestCustomerStory(t *testing.T) {
	t.Parallel()
	store, _, routes := newRealShop(t)
	var bearer []string // empty until the login
	send := func(want int, method, url, body string) *http.Response {
		t.Helper()
		resp := request(t, routes, method, url, body, bearer...)
		if resp.StatusCode != want {
			t.Fatalf("%s %s = %d, want %d", method, url, resp.StatusCode, want)
		}
		return resp
	}

	send(201, "POST", "/register", karimJSON)
	send(409, "POST", "/register", strings.Replace(karimJSON, "karim@", "KARIM@", 1)) // the same address
	send(401, "POST", "/login", strings.Replace(karimJSON, "password\"}", "Password\"}", 1))
	login := decode[LoginResponse](t, send(200, "POST", "/login", karimJSON))
	bearer = []string{"Authorization", "Bearer " + login.Token}

	resp := send(201, "POST", "/orders", orderJSON)
	placed := decode[Order](t, resp)
	if placed.Total != 1700 {
		t.Errorf("total = %d, want 1700", placed.Total)
	}
	checkStock(t, store, "MOU-1", 8)
	if list := decode[Page[Order]](t, send(200, "GET", "/orders", "")); list.Total != 1 || list.Items[0].ID != placed.ID {
		t.Errorf("orders = %+v, want only %s", list, placed.ID)
	}
	send(200, "POST", resp.Header.Get("Location")+"/cancel", "")
	send(409, "POST", resp.Header.Get("Location")+"/cancel", "")
	checkStock(t, store, "MOU-1", 10)

	send(204, "POST", "/logout", "")
	send(401, "GET", "/me", "") // the old token is worthless now
}

func TestSessionExpires(t *testing.T) {
	t.Parallel()
	_, auth, routes := newRealShop(t)
	if _, err := auth.Register(t.Context(), "karim@example.com", "karim's password", RoleUser); err != nil {
		t.Fatal(err)
	}
	token, _, err := auth.Login(t.Context(), "karim@example.com", "karim's password")
	if err != nil {
		t.Fatal(err)
	}
	me := func() *http.Response { return request(t, routes, "GET", "/me", "", "Authorization", "Bearer "+token) }
	if resp := me(); resp.StatusCode != 200 {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}
	auth.now = func() time.Time { return time.Now().Add(sessionLifetime + time.Second) }
	checkError(t, me(), 401, "invalid_token")
}

// Whatever a stranger types, it's never OUR error.
func TestStrangeText(t *testing.T) {
	t.Parallel()
	store := newStore(t, product("MOU-1", "Mouse", "accessories", 850, 10))
	shop := newShop()
	shop.Server.store, shop.Server.orders = store, store
	// UserByToken stays fake, and the other methods are the real ones.
	shop.auth.AuthService = &Auth{q: store.q, now: time.Now}
	tests := []struct{ name, method, url, body, key string }{
		{"product URL", "GET", "/products/a%00b", "", ""},
		{"product URL, not UTF-8", "GET", "/products/a%FFb", "", ""},
		{"search", "GET", "/products?search=%00", "", ""},
		{"category", "GET", "/products?category=%FF", "", ""},
		{"order URL", "GET", "/orders/%00", "", ""},
		{"order line", "POST", "/orders", `{"items":[{"productId":"a\u0000b","quantity":1}]}`, ""},
		{"key", "POST", "/orders", orderJSON, "k\xff"},
		{"login", "POST", "/login", `{"email":"a\u0000b","password":"x"}`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := shop.as(t, "rahim", tt.method, tt.url, tt.body, "Idempotency-Key", tt.key)
			checkError(t, resp, 400, "invalid_text")
		})
	}
}

func TestReadyWithDatabase(t *testing.T) {
	t.Parallel()
	pool := newDB(t)
	server := &Server{ping: pool.PingContext}
	server.ready.Store(true)
	if resp := request(t, server.Routes(), "GET", "/ready", ""); resp.StatusCode != 200 {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}
	if err := pool.Close(); err != nil {
		t.Fatal(err)
	}
	checkError(t, request(t, server.Routes(), "GET", "/ready", ""), 503, "not_ready")
}

// A customer who gives up must not keep a lock.
func TestCancelledRequestLeavesNothing(t *testing.T) {
	t.Parallel()
	store := newStore(t, product("MOU-1", "Mouse", "accessories", 850, 10))
	ctx, cancel := context.WithCancel(t.Context())
	_, err := store.Update(ctx, "MOU-1", func(p *Product) error {
		p.Stock = 0
		cancel() // in the middle of the transaction
		return nil
	})
	if err == nil {
		t.Error("Update succeeded although its context was cancelled")
	}
	checkStock(t, store, "MOU-1", 10)
	if _, err := store.Update(t.Context(), "MOU-1", func(p *Product) error { p.Stock = 9; return nil }); err != nil {
		t.Errorf("the row is still locked: %v", err)
	}
}
```

### **Run them**

```
$ go test -tags integration -timeout 60s ./shopapi
...
--- FAIL: TestStrangeText (0.39s)
    --- FAIL: TestStrangeText/product_URL (0.00s)
        shop_test.go:106: got 500 "internal", want 400 "invalid_text"
```

Here's the bug from Lesson 50. But it isn't only in the orders. **All eight** cases fail: URLs, search, category, the idempotency key, and even the login. You don't need an account to cause it.

### **The fix**

We could check the text in eight places. Then somebody adds a ninth. PostgreSQL already checks **every** text, and always gives the same error code, 22021. So we translate that one, in one place.

At the end of **`shopapi/database.go`**:

```go
// isInvalidText reports text that PostgreSQL can't store: a zero character,
// or bytes that aren't UTF-8.
func isInvalidText(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "22021"
}
```

And in **`shopapi/errors.go`**, in the `switch` of `writeError`, before `context.DeadlineExceeded`:

```go
case isInvalidText(err):
	apiErr = newError(http.StatusBadRequest, "invalid_text", "the request contains characters that are not allowed")
```

```
$ go test -tags integration -timeout 60s -cover ./shopapi
ok  	example.com/shop/shopapi	1.928s	coverage: 83.7% of statements
```

If you run it again, you'll see `(cached)`: Go doesn't repeat a test if no file and no variable has changed. It can't see changes inside a database. `-count=1` forces a new run.

From 51.4% to 83.7%. Of what's missing, the largest part is `main.go`.

With `-race`, it takes about 20 seconds. That's `bcrypt`, which is slow on purpose, and the race detector makes it much slower still. Look at Exercise 2.

### **Are the tests any good?**

Break each of these, one at a time. `go test ./shopapi` without the tag stays **green** every time:

| Change | What fails |
| ------ | --- |
| `LockProducts` without `FOR UPDATE`             | `TestLastLaptop`, `TestNoDeadlock` |
| `LockProducts` without `ORDER BY id`            | `TestNoDeadlock` |
| Lock the products one by one, as in the order   | `TestNoDeadlock` |
| `MoveOrder` without `AND status = 'new'`        | `TestCancelOrShip`, `TestCustomerStory` |
| `s.q.ClaimOrder` instead of `q.ClaimOrder`      | `TestOrderAllOrNothing`, and others hang until the time limit |
| Cancelling doesn't return the stock             | `TestCancelOrShip`, `TestCustomerStory` |
| `ILIKE '%' \|\| search \|\| '%'` instead of `strpos` | `TestListSQL/%_is_an_ordinary_character` |
| `price <` instead of `price <=`                 | `TestListSQL/the_maximum_is_included` |
| Sessions never expire                           | `TestSessionExpires` |
| `normalizeEmail` without `ToLower`              | `TestCustomerStory` |
| The "down" migration forgets a table            | `TestMigrationsDownAndUp` |
| Remove the fix from above                       | `TestStrangeText` |

(For the SQL, change the text in `shopapi/db/*.sql.go` directly. Normally you'd never do that, because sqlc writes these files. Undo it afterwards.)

### **What did we practice?**

- **`testStore` from Lesson 50 runs again,** now with `PGStore`. So the fake and the real store keep the same promises
- **The template is built with our real migrations.** A broken migration stops everything at once
- **`dropDB` doesn't use `t.Context()`.** That context ends just **before** the cleanups run. With it, no database would ever be deleted
- **Cleanups run backwards:** first the pool is closed, then the database is dropped
- **`TestListSQL` shares one database,** because its cases only read
- **`atOnce` counts instead of guessing.** We don't know who gets the laptop. We know that it's exactly one
- **`TestSameKeyAtOnce` is the nervous customer.** 20 clicks, one order, and the stock goes down once
- **`TestCancelOrShip` has two correct results.** The test asks who won, and then checks that the stock fits
- **`TestCustomerStory` is one long test, on purpose.** It finds what falls between the parts. One or two of these are enough: when they fail, they don't tell you where
- **In `TestStrangeText`, only one method is fake.** `fakeAuth` embeds the interface. In Lesson 50 it was `nil`. Here, we put the real `Auth` in, so `Login` is real and `UserByToken` is ours

## **8. How many of each?**

- **Many** small tests without a database: rules, routes, permissions. They run every time you save
- **Some** with the database: every query, every lock, every transaction. Before each commit
- **A few** through everything: the most important paths of a customer

If a test **can** work without the database, write it without.

And in CI: start PostgreSQL there too (Lesson 44 had a `services:` block for that), set `TEST_DATABASE_URL`, and use `-tags integration`. A test that never runs in CI will soon be broken.

## **9. Common mistakes**

| Mistake                                         | Fix |
| ----------------------------------------------- | --- |
| Using the real `DATABASE_URL` in tests          | A separate `TEST_DATABASE_URL` |
| No empty line after `//go:build`                | Then it's only a comment, and the file is always compiled |
| Skipping when there's no database               | Fail, if the tag is set |
| SQLite in tests, PostgreSQL in real life        | The same database, and the same version |
| Tests that need each other's data               | A fresh database per test |
| `defer` together with `os.Exit` in `TestMain`   | A second function |
| `t.Context()` in a cleanup                      | `context.Background()` |
| A lock test that never failed                   | Remove the lock, and look |
| `time.Sleep` to "let the others go first"       | A channel, and count the results |
| Waiting 10 minutes for a test that hangs        | `-timeout 60s` |
| Too many parallel tests: `too many clients`     | Smaller pools, or `go test -parallel 4` |

## **10. Practice exercises**

### **Exercise 1 — One more contract**

Write `testOrderStore(t, store OrderStore)` (Exercise 5 of Lesson 50) and run it with `PGStore`. Which promises can the fake not keep? Does the real store know something about users that the fake doesn't?

### **Exercise 2 — Faster logins**

Make the bcrypt cost a field of `Auth`, and use `bcrypt.MinCost` in the tests. How long does `-race` take now? Write a small test which makes sure that `NewAuth` still uses 12.

### **Exercise 3 — A row that's locked**

Open a transaction in the test, lock MOU-1, and don't finish. Now somebody orders a mouse. What does the customer get, and after how long? Look at `lock_timeout` in `openDB`. Is a 500 the right answer?

### **Exercise 4 — Upgrading with data**

`TestMigrationsDownAndUp` uses an empty database. Real ones aren't empty. Add a second migration that gives every product a `NOT NULL` column. Go up to version 1, insert a product, and then go up to version 2.

### **Exercise 5 — Leftovers**

Stop a test run with `kill -9`, and list the databases with `podman exec shop-test-db psql -U learn -l`. Write a cleanup for old `test_...` databases in `runTests`. What happens if two people use the same server at the same time?

### **Exercise 6 — Find the problems**

```go
// +build integration
package main

func TestMain(m *testing.M) {
	pool, _ = openDB(context.Background(), os.Getenv("DATABASE_URL"), 10)
	defer pool.Close()
	pool.Exec("TRUNCATE users, products, orders CASCADE")
	os.Exit(m.Run())
}

func TestStock(t *testing.T) {
	t.Parallel()
	pool.Exec("TRUNCATE products")
	store := NewPGStore(pool)
	store.Create(t.Context(), Product{ID: "MOU-1", Stock: 10})
	go store.PlaceOrder(t.Context(), "U-1", "", []OrderLine{{"MOU-1", 1}}, time.Now())
	go store.PlaceOrder(t.Context(), "U-1", "", []OrderLine{{"MOU-1", 1}}, time.Now())
	time.Sleep(100 * time.Millisecond)
	p, _ := store.Get(t.Context(), "MOU-1")
	t.Log("stock is", p.Stock)
}
```

There are at least eight. One of them could cost you your job.

### **Bonus — The database goes away**

Start the shop with your test container, and run `podman pause shop-test-db` during a request. What does `/ready` say? Could you write that as a test? Should you?

## **Phase 7 progress**

**Testing + Project Structure**

# **4/7**

- 48\. `testing` Basics ✅
- 49\. Testing HTTP ✅
- 50\. Fakes & Mocks via Interfaces ✅
- 51\. Integration Tests ✅
- 52\. Benchmarks & Fuzzing
- 53\. Project Layout & Dependency Injection
- 54\. Tooling + Phase 7 capstone

Next lesson — **Lesson 52: Benchmarks & Fuzzing**: how fast is your code, and how do you know that a change made it faster? And the zero character: you only found it because somebody told you about it. With fuzzing, Go looks for such inputs by itself.
