# **Phase 6 — Database + SQL**

## **Lesson 42: Connection Pool, Context & Safety**

Phase 6

Lesson 42 of 47 (Phase 6: 2 of 7)

Intermediate → Advanced

In Lesson 41 you learned to talk to the database. It worked, because you were alone. This lesson is about three things that go wrong when you aren't:

1. **Too many visitors:** the connections run out
2. **Slow queries:** one bad query blocks everybody else
3. **Hostile visitors:** somebody types SQL into your search box

Node.js comparison:

| Node.js (`pg`)                               | Go                                             |
| -------------------------------------------- | ---------------------------------------------- |
| `new Pool({ max: 10 })` (10 is the default)  | `db.SetMaxOpenConns(10)` (default: **no limit**) |
| `idleTimeoutMillis`                          | `db.SetConnMaxIdleTime(d)`                     |
| `connectionTimeoutMillis`                    | The context's deadline                         |
| `pool.totalCount`, `pool.waitingCount`       | `db.Stats()`                                   |
| `statement_timeout: 5000`                    | The same setting, sent when connecting         |
| `pool.query("... $1", [name])`               | `db.QueryContext(ctx, "... $1", name)`         |

### **What you'll learn**

- What the pool does, and what it does without settings
- The four settings, and one bad default
- How many connections you need
- How a program can block itself
- Stopping slow queries, really, including in the database
- SQL injection: how it works, and how to make it impossible
- What placeholders can't do, and what to use instead
- **Project:** a search API, attacked by a program

### **Before you start**

Start Lesson 41's container, and create a **separate database**, so that your catalogue stays as it is:

```
podman start learn-go-db
podman exec learn-go-db createdb -U learn lesson42
export DATABASE_URL='postgres://learn:learn@localhost:5434/lesson42'
go get github.com/jackc/pgx/v5@v5.8.0
```

The examples use this helper, which runs a function many times at once and counts the results:

```go
func atOnce(n int, fn func() error) map[string]int {
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { errs[i] = fn() })
	}
	wg.Wait()
	counts := map[string]int{}
	for _, err := range errs {
		var pgErr *pgconn.PgError
		switch {
		case err == nil:
			counts["ok"]++
		case errors.As(err, &pgErr):
			counts[pgErr.Code+" "+pgErr.Message]++
		default:
			counts[err.Error()]++
		}
	}
	return counts
}
```

## **1. Why a pool?**

Opening a connection is slow: network, login, and PostgreSQL starts a whole **process** for each one. Measured on one computer, without any real network in between:

| `SELECT 1` or ping                 | Time |
| ---------------------------------- | --- |
| With a new connection every time   | 4.3 ms |
| With an open connection            | 0.05 ms |

So `*sql.DB` keeps connections open and lends them out:

```
goroutine ─► asks for a connection ─┬─ one is idle      → takes it
                                    ├─ below the limit  → opens a new one
                                    └─ limit reached    → WAITS
goroutine ◄─ finished: the connection goes back into the pool
```

When is a connection "finished"?

| Call       | The connection is returned |
| ---------- | --- |
| `Exec`     | When it's done |
| `QueryRow` | At `Scan` |
| `Query`    | At `rows.Close()`, or after the last row. **That's why forgetting it is so expensive** |
| A transaction | At `Commit` or `Rollback` (Lesson 43) |

## **2. Without a limit**

**By default, the number of connections is unlimited.** PostgreSQL isn't: it accepts 100. Here, 200 goroutines each run a query that takes 100ms:

```go
func limit(ctx context.Context, db *sql.DB, max int) {
	db.SetMaxOpenConns(max) // 0 = no limit
	begin := time.Now()
	counts := atOnce(200, func() error {
		_, err := db.ExecContext(ctx, `SELECT pg_sleep(0.1)`)
		return err
	})
	fmt.Println(counts, time.Since(begin).Round(100*time.Millisecond))
	fmt.Println("had to wait:", db.Stats().WaitCount)
}
```

With `max = 0`:

```
map[53300 sorry, too many clients already:95 ok:105] 300ms
had to wait: 0
```

With `max = 10`:

```
map[ok:200] 2s
had to wait: 190
```

Without a limit, about half of the requests fail. And it isn't only this program that suffers: while it holds all 100 connections, **no other program** can connect, and that includes you, trying to find out what's wrong.

With a limit, everybody gets an answer, only later. **A queue is better than a crash.** But nobody should wait forever, and that's what Section 6 is for.

## **3. The four settings**

```go
db.SetMaxOpenConns(10)                  // the limit
db.SetMaxIdleConns(10)                  // how many may stay open while unused
db.SetConnMaxIdleTime(5 * time.Minute)  // close those nobody has needed for a while
db.SetConnMaxLifetime(30 * time.Minute) // replace even busy ones from time to time
```

| Setting           | Default      | Why change it? |
| ----------------- | ------------ | --- |
| `MaxOpenConns`    | No limit     | Section 2 |
| `MaxIdleConns`    | **2**        | Far too low, see below |
| `ConnMaxIdleTime` | Forever      | Gives connections back after a busy hour |
| `ConnMaxLifetime` | Forever      | After a failover or behind a load balancer, old connections may lead to the wrong server |

### **The bad default**

`MaxIdleConns` is 2. Suppose 10 connections are busy and all become free. Two are kept, and **eight are closed**, only to be opened again a moment later:

```go
func idle(ctx context.Context, db *sql.DB, maxIdle int) {
	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(maxIdle)
	begin := time.Now()
	for range 20 { // 20 waves of 10 short queries
		atOnce(10, func() error {
			_, err := db.ExecContext(ctx, `SELECT pg_sleep(0.005)`)
			return err
		})
	}
	fmt.Println("idle", maxIdle, "→ closed:", db.Stats().MaxIdleClosed, time.Since(begin).Round(time.Millisecond))
}
```

```
idle 2 → closed: 160 293ms
idle 10 → closed: 0 115ms
```

The same work takes more than twice as long. **Set `MaxIdleConns` to the same value as `MaxOpenConns`**, and let `ConnMaxIdleTime` do the tidying up.

## **4. How many connections?**

Fewer than most people think. A database with 8 processor cores can really work on only a few queries at a time. With 200 connections, they just fight over the cores, the disk and the locks.

- **Start with 10** per program
- **Add up all programs.** 5 servers × 10 = 50. During a deployment, the old and the new version run together, so it's 100. PostgreSQL's limit is also 100, and 3 of those are reserved for administrators. That's already too many!
- **Then measure.** `db.Stats()` tells you what's going on:

| `Stats()` field             | What it tells you |
| --------------------------- | --- |
| `InUse`, `Idle`             | Right now |
| `WaitCount`, `WaitDuration` | How often and how long goroutines have waited **in total**. If they grow quickly, look closer |
| `MaxIdleClosed`             | Grows quickly? `MaxIdleConns` is too low |

**If many goroutines wait, look for slow queries first.** A query that takes 10ms instead of 100ms has the same effect as ten times as many connections. A bigger pool is the second choice.

(If you have many servers, a separate program such as **PgBouncer** shares a few database connections between all of them.)

## **5. Blocking yourself**

Can you see the problem?

```go
func nested(ctx context.Context, db *sql.DB) error {
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	rows, err := db.QueryContext(ctx, `SELECT n FROM generate_series(1, 3) AS n`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var n, double int
		if err := rows.Scan(&n); err != nil {
			return err
		}
		// a second query while the first one is still open
		if err := db.QueryRowContext(ctx, `SELECT $1::int * 2`, n).Scan(&double); err != nil {
			return fmt.Errorf("row %d: %w", n, err)
		}
	}
	return rows.Err()
}
```

```
row 1: context deadline exceeded
```

The loop holds the only connection and waits for a second one. It's a deadlock (Lesson 33), and Go can't report it, because the program is only "waiting".

"But my pool has 10!" Then it happens when **10 requests** run this function at the same moment: each holds one, and all wait for an eleventh. It works in every test and fails on your best day.

The solutions, best first:

1. **One query with a `JOIN`.** It's also much faster than one extra query per row (the "N+1 problem")
2. **Read all rows into a slice, close them,** then run the next query, ideally **one** with `= ANY($1)`

### **Settings belong to one connection**

`SET` changes only the connection that happens to run it. Five connections are open, one `SET search_path TO lab` is executed, and then all five are asked:

```
map["$user", public:4 lab:1]
```

One in five queries now behaves differently, depending on luck. Settings for all connections belong into the configuration, as in the project. If you really need the **same** connection for several steps, get it with `db.Conn(ctx)` and return it with `conn.Close()`.

## **6. Stopping slow queries**

```go
func slow(ctx context.Context, db *sql.DB) {
	ctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	begin := time.Now()
	_, err := db.ExecContext(ctx, `SELECT pg_sleep(5)`)
	fmt.Println(time.Since(begin).Round(10*time.Millisecond), err)
	fmt.Println(errors.Is(err, context.DeadlineExceeded))
}
```

```
200ms timeout: context deadline exceeded
true
```

Is the query really **stopped**, or did we only stop waiting? PostgreSQL's list of running queries, 100ms later, has the answer:

```sql
SELECT count(*) FROM pg_stat_activity WHERE state = 'active' AND query LIKE '%pg_sleep(5)%' ...
```

```
0
```

It's really gone: pgx tells the server to cancel it. That's a big advantage of using contexts everywhere. When a visitor closes the browser, `r.Context()` ends, and the database stops working for nobody.

Three details:

- **The deadline includes waiting for the pool.** With a full pool, you get `context deadline exceeded` although your query never even started. Before you blame the query, look at `WaitCount`
- **pgx closes the connection** after a cancelled query, and the pool opens a new one when needed. That's fine now and then, but a limit so tight that it hits constantly makes everything slower
- **Always call `cancel`,** with `defer`. For `Query`, only after you've read the rows: when the context ends, so do the rows

### **The second safety net**

What if somebody forgets the context? PostgreSQL has its own limit, set for the whole connection:

```go
db, err := sql.Open("pgx", os.Getenv("DATABASE_URL")+"?statement_timeout=300") // milliseconds
// ...
_, err = db.ExecContext(context.Background(), `SELECT pg_sleep(5)`)
```

```
ERROR: canceling statement due to statement timeout (SQLSTATE 57014)
```

Make it a little **longer** than your context deadline, so that it only acts when the first net has a hole. Migrations (Lesson 44) and reports may need more.

## **7. SQL injection**

A small shop: two visible products, one that nobody should know about yet, and a customer.

```go
func prepare(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, `
		DROP TABLE IF EXISTS products, customers;
		CREATE TABLE products (
			id     text PRIMARY KEY,
			name   text NOT NULL,
			price  integer NOT NULL,
			hidden boolean NOT NULL DEFAULT false
		);
		CREATE TABLE customers (email text PRIMARY KEY, password_hash text NOT NULL);
		INSERT INTO products VALUES
			('LAP-1', 'Laptop', 74500, false),
			('MOU-1', 'Mouse', 850, false),
			('PRO-1', 'Secret prototype', 1, true);
		INSERT INTO customers VALUES ('rahim@example.com', '$2a$12$abc');`)
	return err
}
```

And a search that builds its SQL from text:

```go
// WRONG: never do this
query := fmt.Sprintf(`SELECT name, price FROM products WHERE NOT hidden AND name = '%s'`, input)
```

| The visitor types                                  | And gets |
| -------------------------------------------------- | --- |
| `Laptop`                                           | `Laptop 74500` |
| `O'Brien`                                          | `syntax error at or near "Brien"` |
| `x' OR true --`                                    | All products, **including `Secret prototype`** |
| `x' UNION SELECT email \|\| ' ' \|\| password_hash, 0 FROM customers --` | **`rahim@example.com $2a$12$abc`** |

Look at the third one after it's been put together:

```sql
SELECT name, price FROM products WHERE NOT hidden AND name = 'x' OR true --'
```

The visitor's `'` ends the text. Everything after it is **your program's SQL**, written by a stranger. `--` turns the rest into a comment.

`O'Brien` is the innocent version of the same bug. A customer whose name causes an error 500 is often the first sign of it.

### **It gets worse**

Here, a customer changes the **name** of a product:

```go
// WRONG
input := `x'; DROP TABLE customers --`
_, err := db.ExecContext(ctx, fmt.Sprintf(`UPDATE products SET name = '%s' WHERE id = 'LAP-1'`, input))
fmt.Println("error:", err)
```

```
error: <nil>
```

No error, and two disasters. The table `customers` is **gone**. And because the comment also swallowed the `WHERE`, **every** product is now called `x`.

(In this setup, `ExecContext` without arguments accepts several statements at once, which is handy for creating tables. `QueryContext` refuses with "cannot insert multiple commands". Don't count on that: the `UNION` attack needs only one.)

### **The solution**

```go
rows, err := db.QueryContext(ctx,
	`SELECT name, price FROM products WHERE NOT hidden AND name = $1`, input)
```

All four attacks and `O'Brien` now simply find nothing. Why is that **completely** safe, and not just "better"?

The SQL and the values travel to PostgreSQL **separately**. The database first reads and understands the statement, with a gap at `$1`. Only then does it get the value. At that point, there's nothing left to misunderstand: `x' OR true --` is a strange product name, and nothing else.

That's also why you should **never escape quotes yourself**, or search the input for words like `DROP`. You'd forget a case, and Mr O'Brien and the "Drop Table" furniture shop want to be customers too.

**Where does dangerous input come from?** Not only from forms. URLs, headers, cookies, uploaded files, other companies' APIs, and even **your own database**, where somebody saved a strange name last year. The simple rule: **values always go through placeholders**, no matter where they come from.

## **8. What placeholders can't do**

A placeholder stands for a **value**, not for a piece of SQL.

**Table and column names.** `SELECT * FROM $1` is a syntax error. This one is worse, because it "works":

```go
db.QueryContext(ctx, `SELECT name, price FROM products ORDER BY $1`, "price")
```

It sorts by the constant **text** `'price'`, which is the same for all rows. So it doesn't sort at all, and there's no error. Use a **list of allowed values** instead:

```go
var sortOrders = map[string]string{
	"":           "id",
	"price":      "price, id",
	"price_desc": "price DESC, id",
}

order, ok := sortOrders[r.URL.Query().Get("sort")]
if !ok {
	// 400: unknown sort order
}
query := `SELECT ... ORDER BY ` + order
```

This is string concatenation, and it's safe, because every possible text is in **your** source code. The visitor only chooses one.

**Lists.** `IN ($1)` with a slice doesn't work. In PostgreSQL, use `= ANY`:

```go
db.QueryContext(ctx, `SELECT name, price FROM products WHERE id = ANY($1)`, []string{"MOU-1", "PRO-1"})
```

**`LIKE` patterns.** `%` and `_` have a special meaning **inside** the value. It isn't an injection, but someone who searches for `100%` gets everything that contains `100`. Put a `\` in front:

```go
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

db.QueryContext(ctx, `SELECT name, price FROM products WHERE name ILIKE $1`,
	"%"+likeEscaper.Replace(input)+"%")
```

(That's the answer to Lesson 41, Exercise 3.)

### **Limit the damage**

What if there's still a hole somewhere? The user `learn` may do **everything**, because it's the administrator of this database. Your program doesn't need that. Give it its own user with only the necessary rights:

```sql
CREATE ROLE shop_app LOGIN PASSWORD 'app';
GRANT SELECT ON products TO shop_app;
```

You'll see in the project what that's worth.

## **9. Practical project — A search API under attack**

A search with filters and sorting, in a safe version and in a version that's wrong on purpose. The program `check/` is **already finished** in this folder. It attacks the API from the outside, and it can also create load.

**Only attack your own programs on your own computer.** Trying this on somebody else's website is a crime in most countries, even "just to see".

```
mkdir searchapi
```

**`searchapi/schema.sql`** — 20,000 products and a customer. **It deletes the tables first**, which is one more reason for the separate database

```sql
DROP TABLE IF EXISTS products, customers;

CREATE TABLE products (
    id       bigint  GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name     text    NOT NULL,
    category text    NOT NULL,
    price    integer NOT NULL CHECK (price > 0),
    hidden   boolean NOT NULL DEFAULT false      -- not announced yet
);

INSERT INTO products (name, category, price)
SELECT 'Product ' || n,
       (ARRAY['computers', 'accessories', 'phones'])[n % 3 + 1],
       100 + n * 37 % 90000
FROM generate_series(1, 20000) AS n;

INSERT INTO products (name, category, price, hidden) VALUES
    ('O''Brien keyboard',     'accessories', 4500, false),
    ('100% cotton mouse pad', 'accessories', 350,  false),
    ('Secret prototype',      'phones',      99,   true);

CREATE TABLE customers (
    email         text PRIMARY KEY,
    password_hash text NOT NULL
);

INSERT INTO customers VALUES ('rahim@example.com', '$2a$12$not-a-real-hash');
```

**`searchapi/db.go`** — the pool, with everything from Sections 3 and 6

```go
package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

type DBConfig struct {
	URL              string
	MaxConns         int
	StatementTimeout time.Duration // PostgreSQL stops every statement after this
}

// OpenDB creates the one pool of this program and checks that it works.
func OpenDB(ctx context.Context, cfg DBConfig) (*sql.DB, error) {
	conf, err := pgx.ParseConfig(cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("database address: %w", err)
	}
	// These are sent with every new connection, so all of them are the same.
	conf.RuntimeParams["application_name"] = "searchapi"
	conf.RuntimeParams["statement_timeout"] = strconv.FormatInt(cfg.StatementTimeout.Milliseconds(), 10)

	db := stdlib.OpenDB(*conf)
	db.SetMaxOpenConns(cfg.MaxConns)
	db.SetMaxIdleConns(cfg.MaxConns) // the default of 2 would close most of them again
	db.SetConnMaxIdleTime(5 * time.Minute)
	db.SetConnMaxLifetime(30 * time.Minute)

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		return nil, errors.Join(fmt.Errorf("connect to database: %w", err), db.Close())
	}
	return db, nil
}
```

**`searchapi/search.go`** — a query with optional filters

```go
package main

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

type Product struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Category string `json:"category"`
	Price    int    `json:"price"`
}

// Filter is what a visitor may ask for. Zero values mean "don't care".
type Filter struct {
	Text       string
	Categories []string
	MaxPrice   int
	Sort       string
	Limit      int
}

// sortOrders is the complete list of what may follow ORDER BY. Text from a
// request only chooses an entry. It never becomes part of the SQL.
var sortOrders = map[string]string{
	"":           "id",
	"name":       "name, id",
	"price":      "price, id",
	"price_desc": "price DESC, id",
}

// params collects values and hands out their placeholders.
type params []any

func (p *params) add(value any) string {
	*p = append(*p, value)
	return fmt.Sprintf("$%d", len(*p))
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// buildSearch returns the SQL and its values, always separately.
func buildSearch(f Filter) (string, []any, error) {
	order, ok := sortOrders[f.Sort]
	if !ok {
		return "", nil, fmt.Errorf("%w: unknown sort order", ErrBadFilter)
	}
	var p params
	where := []string{"NOT hidden"}
	if f.Text != "" {
		where = append(where, "name ILIKE "+p.add("%"+likeEscaper.Replace(f.Text)+"%"))
	}
	if len(f.Categories) > 0 {
		where = append(where, "category = ANY("+p.add(f.Categories)+")")
	}
	if f.MaxPrice > 0 {
		where = append(where, "price <= "+p.add(f.MaxPrice))
	}
	query := `SELECT id, name, category, price FROM products WHERE ` +
		strings.Join(where, " AND ") +
		` ORDER BY ` + order +
		` LIMIT ` + p.add(f.Limit)
	return query, p, nil
}

func search(ctx context.Context, db *sql.DB, f Filter) ([]Product, error) {
	query, args, err := buildSearch(f)
	if err != nil {
		return nil, err
	}
	return queryProducts(ctx, db, query, args...)
}

// searchUnsafe is WRONG on purpose. It exists only to be attacked.
func searchUnsafe(ctx context.Context, db *sql.DB, f Filter) ([]Product, error) {
	order := f.Sort
	if order == "" {
		order = "id"
	}
	return queryProducts(ctx, db, fmt.Sprintf(
		`SELECT id, name, category, price FROM products WHERE NOT hidden AND name ILIKE '%%%s%%' ORDER BY %s LIMIT %d`,
		f.Text, order, f.Limit))
}

func queryProducts(ctx context.Context, db *sql.DB, query string, args ...any) ([]Product, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	products := []Product{}
	for rows.Next() {
		var p Product
		if err := rows.Scan(&p.ID, &p.Name, &p.Category, &p.Price); err != nil {
			return nil, err
		}
		products = append(products, p)
	}
	return products, rows.Err()
}
```

**`searchapi/main.go`**

```go
// Command searchapi searches products in PostgreSQL.
package main

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

//go:embed schema.sql
var schema string

var ErrBadFilter = errors.New("invalid filter")

type searchFunc func(context.Context, *sql.DB, Filter) ([]Product, error)

type Server struct {
	db      *sql.DB
	search  searchFunc
	timeout time.Duration
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		slog.Error("stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	cfg := DBConfig{URL: os.Getenv("DATABASE_URL")}
	addr := flag.String("addr", "localhost:8080", "address to listen on")
	setup := flag.Bool("setup", false, "create the tables with test data, then stop")
	unsafe := flag.Bool("unsafe", false, "use the search that can be attacked")
	timeout := flag.Duration("timeout", 2*time.Second, "time limit per request")
	flag.IntVar(&cfg.MaxConns, "conns", 10, "size of the connection pool")
	flag.DurationVar(&cfg.StatementTimeout, "statement-timeout", 5*time.Second, "limit per SQL statement")
	flag.Parse()
	if cfg.URL == "" {
		return errors.New("DATABASE_URL is not set")
	}
	if cfg.MaxConns < 1 {
		return errors.New("-conns must be at least 1") // 0 would mean "no limit"
	}

	db, err := OpenDB(ctx, cfg)
	if err != nil {
		return err
	}
	defer db.Close()
	if *setup {
		_, err := db.ExecContext(ctx, schema)
		return err
	}

	s := &Server{db: db, search: search, timeout: *timeout}
	if *unsafe {
		s.search = searchUnsafe
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /products", s.handleSearch)
	mux.HandleFunc("GET /slow", s.handleSlow)
	mux.HandleFunc("GET /stats", s.handleStats)

	server := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	stopped := make(chan error, 1)
	context.AfterFunc(ctx, func() {
		grace, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		stopped <- server.Shutdown(grace)
	})
	slog.Info("listening", "url", "http://"+*addr, "conns", cfg.MaxConns, "unsafe", *unsafe)
	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return <-stopped // the pool is closed only after the last request
}

// GET /products?q=&category=&category=&max_price=&sort=
func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := Filter{Text: q.Get("q"), Categories: q["category"], Sort: q.Get("sort"), Limit: 20}
	if text := q.Get("max_price"); text != "" {
		n, err := strconv.Atoi(text)
		if err != nil || n < 1 {
			writeError(w, ErrBadFilter)
			return
		}
		f.MaxPrice = n
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.timeout)
	defer cancel()
	products, err := s.search(ctx, s.db, f)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, products)
}

// GET /slow keeps one connection busy for 100ms, like a heavier query would.
func (s *Server) handleSlow(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), s.timeout)
	defer cancel()
	if _, err := s.db.ExecContext(ctx, `SELECT pg_sleep(0.1)`); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, "done")
}

// GET /stats shows how the pool is doing. Don't make this public.
func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	st := s.db.Stats()
	writeJSON(w, http.StatusOK, map[string]any{
		"max": st.MaxOpenConnections, "open": st.OpenConnections,
		"inUse": st.InUse, "idle": st.Idle,
		"waitCount": st.WaitCount, "waitTotal": st.WaitDuration.Round(time.Millisecond).String(),
	})
}

func writeError(w http.ResponseWriter, err error) {
	status, message := http.StatusInternalServerError, "internal error"
	var pgErr *pgconn.PgError
	switch {
	case errors.Is(err, ErrBadFilter):
		status, message = http.StatusBadRequest, err.Error()
	case errors.Is(err, context.Canceled): // the client has gone
		status, message = 499, "client closed the request"
	case errors.Is(err, context.DeadlineExceeded),
		errors.As(err, &pgErr) && pgErr.Code == "57014": // statement_timeout
		status, message = http.StatusServiceUnavailable, "this took too long, please try again"
	}
	if status >= 500 {
		slog.Error("request failed", "status", status, "error", err) // details only in the log
	}
	writeJSON(w, status, map[string]string{"error": message})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
```

### **Prepare**

```
go mod tidy
go build -o bin/ ./searchapi ./check
./bin/searchapi -setup
```

### **Try 1 — The attack**

Start the unsafe version, and run the checks in a second terminal:

```
./bin/searchapi -unsafe
```

```
$ ./bin/check
PASS  a normal search works
FAIL  a name with ' in it is found
      got 500 {"error":"internal error"}
FAIL  % is an ordinary character
      got 200 [{"id":100,"name":"Product 100","category":"accessories","price":3800},...
FAIL  hidden products stay hidden
      got 200 [{"id":20003,"name":"Secret prototype","category":"phones","price":99}]
FAIL  customers can't be read
      got 200 [{"id":1,"name":"rahim@example.com","category":"$2a$12$not-a-real-hash","price":1}]
FAIL  sorting works
      got 500 {"error":"internal error"}
FAIL  sort accepts only known values (400)
      got 500 {"error":"internal error"}

6 checks failed
```

The normal search works, so nobody would notice anything. ("Sorting works" fails because this version expects a piece of SQL there, and `price_desc` isn't one.) The customer's password hash is delivered as the "category" of a product.

Now the same without `-unsafe`:

```
PASS  a normal search works
PASS  a name with ' in it is found
PASS  % is an ordinary character
PASS  hidden products stay hidden
PASS  customers can't be read
PASS  sorting works
PASS  sort accepts only known values (400)

all checks passed
```

### **Try 2 — A user with fewer rights**

```
podman exec learn-go-db psql -U learn -d lesson42 \
  -c "CREATE ROLE shop_app LOGIN PASSWORD 'app'" \
  -c "GRANT SELECT ON products TO shop_app"
DATABASE_URL='postgres://shop_app:app@localhost:5434/lesson42' ./bin/searchapi -unsafe
```

The code still has the hole, but one line of the checks has changed:

```
PASS  customers can't be read
```

And the server's log shows why, so you'd also find out about the attack:

```
ERROR request failed status=500 error="ERROR: permission denied for table customers (SQLSTATE 42501)"
```

The hidden product is still visible. Rights limit the damage, but they don't replace placeholders.

(After another `-setup`, repeat the `GRANT`: rights disappear together with the table.)

### **Try 3 — The size of the pool**

`./bin/check -load` sends 200 requests to `/slow`, 50 at a time. Each needs a connection for 100ms, and a request may take 2 seconds in total. Start the server with different values for `-conns`:

| `-conns` | Successful | Error 503 | Median | Total time |
| -------- | ---------- | --------- | ------ | ---------- |
| 2        | 122        | **78**    | 1.6 s  | 6.3 s |
| 10       | 199        | 1         | 0.4 s  | 2.0 s |
| 50       | 200        | 0         | 0.1 s  | 0.5 s |

- **With 2,** the queue is too long, and many give up while waiting. The log says `context deadline exceeded`, although no query was slow
- **With 10,** one request was unlucky. The pool **doesn't serve the queue in order**: when a connection becomes free, it picks a waiting goroutine at random. So the slowest request can be much slower than the median
- **With 50,** everything is fast. So more is better after all? Only here, because `pg_sleep` does nothing while it waits. Real queries need processors and disks, and there the advantage ends much earlier. That's why you measure with **your** queries (Exercise 2)

Your numbers will differ a little from run to run. Watch the pool while it's working:

```
$ curl http://localhost:8080/stats
{"idle":10,"inUse":0,"max":10,"open":10,"waitCount":190,"waitTotal":"1m11.224s"}
```

### **What did we practice?**

- **`params.add` returns the placeholder** for the value it has just stored. The numbers `$1`, `$2` … can't get mixed up, whatever filters are used
- **`buildSearch` doesn't touch the database.** It returns a string and values, so you can test it without PostgreSQL (Lesson 48)
- **`conf.RuntimeParams`** applies to every connection of the pool. That's the right place for settings, not `SET`
- **`application_name`** appears in `pg_stat_activity`. When the connections run out one day, you'll see who has them
- **Three limits, one after the other:** request 2s, statement 5s, shutdown 10s
- **The pool is closed last.** `run` waits until `Shutdown` has finished. Otherwise, running requests would lose their connection
- **`writeError` tells the visitor nothing** about the database. Error messages with table names are a gift for attackers
- **`price, id` and not only `price`:** with equal prices, the order would otherwise be undefined

## **10. Common mistakes**

| Mistake                                              | Fix |
| ---------------------------------------------------- | --- |
| No `SetMaxOpenConns`                                 | Always set it. Start with 10 |
| Leaving `MaxIdleConns` at 2                          | The same value as `MaxOpenConns` |
| "It's slow, so make the pool bigger"                 | Look for slow queries first |
| Counting only one server                             | Servers × pool, and twice that during a deployment |
| A query inside a `rows.Next()` loop                  | `JOIN`, or read everything first |
| Calling another service while `rows` or a transaction is open | Finish with the database first |
| `db.Exec("SET ...")`                                 | `RuntimeParams`, or `db.Conn` |
| `context.Background()` in a handler                  | `r.Context()` with a timeout |
| `fmt.Sprintf` with values in SQL                     | Placeholders, without exception |
| "It's only a number" or "it's from our own database" | Placeholders, without exception |
| `ORDER BY $1`                                        | A map of allowed values |
| Quotes around a placeholder: `'$1'`                  | Just `$1`. With quotes it's ordinary text, and you get "expected 0 arguments, got 1" |
| The program logs in as administrator                 | Its own user with few rights |

## **11. Practice exercises**

### **Exercise 1 — Safe or not?**

Which of these can be attacked, and which are only bugs?

```go
db.QueryContext(ctx, "SELECT name FROM products WHERE id = "+strconv.Itoa(id))
db.QueryContext(ctx, "SELECT name FROM products WHERE id = "+r.PathValue("id"))
db.QueryContext(ctx, "SELECT name FROM products WHERE name = '$1'", name)
db.QueryContext(ctx, "SELECT name FROM products WHERE name LIKE $1", "%"+name+"%")
db.QueryContext(ctx, "SELECT name FROM "+table+" WHERE id = $1", id) // table: from a constant
db.QueryContext(ctx, "SELECT name FROM products ORDER BY "+r.FormValue("sort"))
```

### **Exercise 2 — Measure a real query**

Change `/slow` so that it does real work, for example `SELECT count(*) FROM products a, products b WHERE a.id < 300 AND a.price > b.price`. Try 2, 5, 10, 20 and 50 connections. From which number on does it no longer get faster? How many processor cores do you have?

### **Exercise 3 — Reject quickly**

When the queue is long, it's better to say no at once than after 2 seconds. Allow at most 30 requests to use the database at a time, and answer all others immediately with 503 and `Retry-After` (Lesson 37, Exercise 3). Compare the median under load.

### **Exercise 4 — More filters**

Add `min_price`, and paging with `page`. Then replace the page number by "everything after this ID" (`after=1234`), sorted by ID. Compare `EXPLAIN ANALYZE` for page 900 with both methods.

### **Exercise 5 — Warn about a full pool**

Write a goroutine that looks at `db.Stats()` every 5 seconds and logs a warning when `WaitDuration` has grown by more than one second since the last look. It must end when the program does.

### **Exercise 6 — Find the bugs**

```go
func (s *Server) report(w http.ResponseWriter, r *http.Request) {
	s.db.Exec("SET statement_timeout = 60000")
	rows, err := s.db.Query("SELECT id, name FROM products WHERE category = '" + r.FormValue("category") + "'")
	if err != nil {
		http.Error(w, err.Error(), 500)
	}
	for rows.Next() {
		var id int64
		var name string
		rows.Scan(&id, &name)
		var sold int
		s.db.QueryRow("SELECT count(*) FROM sales WHERE product_id = $1", id).Scan(&sold)
		if sold == 0 {
			return
		}
		fmt.Fprintln(w, name, sold)
	}
}
```

There are at least eight.

### **Bonus — Go further**

1. **Blind injection:** suppose the unsafe API showed only "found" or "not found". Can you still read the password hash, character by character? Write the program, against your own API. How many requests does it need?
2. **See the queue:** while `-load` is running, look at `SELECT application_name, state, query FROM pg_stat_activity` in `psql`
3. **pgxpool:** replace `database/sql` in `db.go` with `pgxpool`. Which settings have other names, and which defaults are better?

## **Phase 6 progress**

**Database + SQL**

# **2/7**

- 41\. `database/sql` + PostgreSQL ✅
- 42\. Connection Pool, Context & Safety ✅
- 43\. Transactions
- 44\. Migrations
- 45\. sqlc
- 46\. GORM
- 47\. Repository Layer + Phase 6 capstone

Next lesson — **Lesson 43: Transactions**: several statements that succeed or fail together. You'll build `PlaceOrder` from the Phase 5 capstone in SQL, see what two transactions can and can't see of each other, and create a deadlock inside the database.
