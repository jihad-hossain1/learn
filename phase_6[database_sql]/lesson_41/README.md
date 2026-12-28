# **Phase 6 — Database + SQL**

## **Lesson 41: `database/sql` + PostgreSQL**

Phase 6

Lesson 41 of 47 (Phase 6: 1 of 7)

Intermediate

Your shop from Phase 5 forgets everything when it restarts. This phase gives it a real database: **PostgreSQL**, the default choice for most new projects.

In Go you write **SQL**, not a chain of method calls. That surprises people coming from Prisma or Mongoose, but it has a big advantage: what you learn here works in every language, and you always know exactly what the database is asked to do.

Two parts work together:

- **`database/sql`**, in the standard library: the same functions for every SQL database
- **A driver**, which speaks the language of one particular database. For PostgreSQL that's **pgx**

Node.js comparison:

| Node.js (`pg`)                               | Go                                                |
| -------------------------------------------- | ------------------------------------------------- |
| `new Pool({ connectionString })`             | `sql.Open("pgx", url)`                            |
| `await pool.query(sql, [a, b])`              | `db.QueryContext(ctx, query, a, b)`               |
| `result.rows` (all rows, as objects)         | A loop with `rows.Next()` and `rows.Scan(&a, &b)` |
| `result.rows[0]`                             | `db.QueryRowContext(ctx, query, ...).Scan(&a)`    |
| `result.rows[0] === undefined`               | `sql.ErrNoRows`                                   |
| `result.rowCount`                            | `res.RowsAffected()`                              |
| `null`                                       | A pointer, or `sql.Null[T]`                       |
| `err.code === "23505"`                       | `errors.As(err, &pgErr)`, then `pgErr.Code`       |

### **What you'll learn**

- Running PostgreSQL in Podman
- Connecting, and why `sql.Open` always "works"
- `Exec`, `QueryRow` and `Query`, and when to use which
- The error check that many people forget
- NULL, in SQL and in Go
- Turning database errors into your own
- Letting the database do the locking
- **Project:** a product catalogue in PostgreSQL

## **1. PostgreSQL in Podman**

```
podman run -d --name learn-go-db \
  -e POSTGRES_USER=learn \
  -e POSTGRES_PASSWORD=learn \
  -e POSTGRES_DB=shop \
  -p 127.0.0.1:5434:5432 \
  -v learn-go-db:/var/lib/postgresql \
  docker.io/library/postgres:18
```

| Part                                  | Meaning |
| ------------------------------------- | --- |
| `-d`                                  | Run in the background |
| `-e POSTGRES_...`                     | User, password and database, created on the **first** start |
| `-p 127.0.0.1:5434:5432`              | Port 5434 on your computer leads to 5432 in the container. Only your own computer can connect |
| `-v learn-go-db:/var/lib/postgresql`  | A **volume**: the data survives even if you delete the container |

We use port **5434**, because 5432 is often taken by another PostgreSQL.

**Careful with older instructions.** Up to version 17, the volume belonged at `/var/lib/postgresql/data`. Since version 18 it's `/var/lib/postgresql`.

Useful commands:

```
podman stop learn-go-db           # stop it: the data stays
podman start learn-go-db          # start it again, for example tomorrow
podman logs learn-go-db           # what went wrong?
podman exec -it learn-go-db psql -U learn -d shop     # a SQL prompt
```

In `psql`, `\dt` lists the tables, `\d products` describes one, and `\q` leaves.

The program finds the database through an environment variable. Set it once per terminal:

```
export DATABASE_URL='postgres://learn:learn@localhost:5434/shop'
```

And get the driver, in this lesson's folder:

```
go get github.com/jackc/pgx/v5@v5.8.0
```

(This version works with Go 1.25. It downloads about 10 MB the first time.)

## **2. Connecting**

```go
import (
	"database/sql"

	_ "github.com/jackc/pgx/v5/stdlib" // registers the driver under the name "pgx"
)
```

The `_` means: we don't call anything from this package, but its `init` function must run (Lesson 12).

```go
bad, err := sql.Open("pgx", "postgres://learn:learn@localhost:1/shop") // nothing listens there
fmt.Println("Open:", err)
fmt.Println("Ping failed:", bad.PingContext(ctx) != nil)
```

```
Open: <nil>
Ping failed: true
```

**`sql.Open` doesn't connect.** It only checks the address and prepares a **pool** of connections, which are opened when they're needed. So ping once at startup, with a time limit:

```go
func connect(ctx context.Context, url string) (*sql.DB, error) {
	db, err := sql.Open("pgx", url)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("connect to database: %w", err)
	}
	return db, nil
}
```

**A `*sql.DB` isn't one connection. It's the pool.** Create **one** for the whole program, share it between all goroutines, and close it when the program ends. Never open one per request. Lesson 42 is about its settings.

## **3. `Exec`: change something**

First, a table:

```go
_, err := db.ExecContext(ctx, `
	DROP TABLE IF EXISTS products;
	CREATE TABLE products (
		id          text PRIMARY KEY,
		name        text NOT NULL,
		price       integer NOT NULL CHECK (price > 0),
		stock       integer NOT NULL DEFAULT 0 CHECK (stock >= 0),
		description text,
		created_at  timestamptz NOT NULL DEFAULT now()
	)`)
```

(`DROP TABLE` deletes the table with everything in it. That's fine for trying things out, and only for that.)

**Which type for what?**

| For                | PostgreSQL       | Go | Avoid |
| ------------------ | ---------------- | --- | --- |
| Text               | `text`           | `string` | `varchar(255)`: no advantage in PostgreSQL |
| Whole numbers      | `integer`, `bigint` | `int`, `int64` | |
| Money              | `integer` or `bigint` | `int`, `int64` | `real`, `double precision`: rounding errors |
| Moments in time    | `timestamptz`    | `time.Time` | `timestamp`: loses the time zone |
| Yes or no          | `boolean`        | `bool` | |
| Automatic IDs      | `bigint GENERATED ALWAYS AS IDENTITY` | `int64` | `serial`: the old way |

**`NOT NULL` and `CHECK` are your last line of defence.** Your Go code validates too (Lesson 36), but the database also protects you from bugs, scripts and a second program.

`Exec` is for statements that return no rows:

```go
res, err := db.ExecContext(ctx,
	`INSERT INTO products (id, name, price, stock) VALUES ($1, $2, $3, $4), ($5, $6, $7, $8)`,
	"LAP-1", "Laptop", 74500, 10, "MOU-1", "Mouse", 850, 100)
// ... check err ...
n, err := res.RowsAffected()
fmt.Println("inserted:", n, err)
```

```
inserted: 2 <nil>
```

`$1`, `$2` … are **placeholders**. Values go in as separate arguments and never into the SQL text itself. Lesson 42 shows what happens if you ignore that.

**Changing nothing is not an error:**

```go
res, err = db.ExecContext(ctx, `UPDATE products SET price = $2 WHERE id = $1`, "NOPE", 1)
```

```
updated:  0 <nil>
```

If "no such product" matters, check `RowsAffected`.

### **`RETURNING`**

PostgreSQL can hand back values it created itself: IDs, defaults, times. Then it's a query with one row:

```go
var stock int
var created time.Time
err := db.QueryRowContext(ctx,
	`INSERT INTO products (id, name, price) VALUES ($1, $2, $3) RETURNING stock, created_at`,
	"MON-1", "Monitor", 18500).Scan(&stock, &created)
```

```
stock: 0 | created just now: true
```

(`res.LastInsertId()` doesn't work with PostgreSQL. `RETURNING` is the better tool.)

## **4. `QueryRow`: one row**

```go
for _, id := range []string{"LAP-1", "NOPE"} {
	var name string
	var price int
	err := db.QueryRowContext(ctx, `SELECT name, price FROM products WHERE id = $1`, id).Scan(&name, &price)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		fmt.Println(id, "→ not found")
	case err != nil:
		return err
	default:
		fmt.Println(id, "→", name, price)
	}
}
```

```
LAP-1 → Laptop 74500
NOPE → not found
```

- `Scan` takes **pointers**, in the same **order** as the columns in the `SELECT`
- All errors, including those from the query, arrive at `Scan`
- **Never `SELECT *`** in a program. When somebody adds a column, `Scan` suddenly gets one value too many

## **5. `Query`: many rows**

```go
rows, err := db.QueryContext(ctx, `SELECT id, price FROM products WHERE price < $1 ORDER BY price`, 50000)
if err != nil {
	return err
}
defer rows.Close() // 1. gives the connection back
for rows.Next() {
	var id string
	var price int
	if err := rows.Scan(&id, &price); err != nil { // 2.
		return err
	}
	fmt.Println(id, price)
}
return rows.Err() // 3. why did the loop end?
```

```
MOU-1 850
MON-1 18500
```

Rows are **streamed** from the database, so you can read a million without holding them all in memory.

### **The forgotten `rows.Err()`**

`rows.Next()` returns `false` in two cases: there are no more rows, or **something went wrong**. This query fails in the middle, with a division by zero at the third row:

```go
rows, err := db.QueryContext(ctx, `SELECT 12 / (3 - n) FROM generate_series(1, 5) AS n`)
// ... the same loop ...
fmt.Println("rows.Err():", rows.Err())
```

```
value: 6
value: 12
rows.Err(): ERROR: division by zero (SQLSTATE 22012)
```

Without the check, you'd have two values out of five and no idea that anything is missing. In real life, the cause is a lost connection or an expired context: a report that's sometimes too short, with no error anywhere.

Without an `ORDER BY`, the order of rows is **not defined**, just like a Go map.

## **6. NULL**

`NULL` means "no value" or "unknown". It isn't `""` and it isn't `0`, and a Go `string` can't hold it:

```go
const q = `SELECT description FROM products WHERE id = $1` // LAP-1 has none

var s string
fmt.Println("string: ", db.QueryRowContext(ctx, q, "LAP-1").Scan(&s))
```

```
string:  sql: Scan error on column index 0, name "description": converting NULL to string is unsupported
```

This bug is nasty, because everything works until the first row with a NULL. There are three solutions:

```go
var p *string // 1. a pointer: nil means NULL
err := db.QueryRowContext(ctx, q, "LAP-1").Scan(&p)

var n sql.Null[string] // 2. n.V and n.Valid
err = db.QueryRowContext(ctx, q, "LAP-1").Scan(&n)

// 3. replace it in SQL
err = db.QueryRowContext(ctx, `SELECT COALESCE(description, '') FROM products WHERE id = $1`, "LAP-1").Scan(&s)
```

```
pointer: <nil>
Null:    "" valid=false
COALESCE: ""
```

Pointers fit well with JSON, where `nil` becomes `null`. `COALESCE` is best when the difference doesn't matter to you. And the best solution of all is **`NOT NULL`**: allow NULL only when "unknown" really is a meaningful answer.

**In SQL, NULL compares with nothing.** All three products have no description, and we ask how many descriptions are different from `'x'`:

```
description <> 'x':                 0
description IS DISTINCT FROM 'x':   3
```

`NULL <> 'x'` isn't true, it's *unknown*, so those rows disappear. Use `IS NULL`, `IS NOT NULL` or `IS DISTINCT FROM`, and never `= NULL`.

## **7. Database errors**

The driver returns a `*pgconn.PgError` with a stable **code**:

```go
var pgErr *pgconn.PgError
if errors.As(err, &pgErr) {
	fmt.Printf("%s %q %s\n", pgErr.Code, pgErr.ConstraintName, pgErr.Message)
}
```

```
23505 "products_pkey" duplicate key value violates unique constraint "products_pkey"
23514 "products_price_check" new row for relation "products" violates check constraint "products_price_check"
23502 "" null value in column "name" of relation "products" violates not-null constraint
42601 "" syntax error at or near "SELEC"
```

| Code    | Meaning                  | Usually becomes |
| ------- | ------------------------ | --- |
| `23505` | Unique violation         | "already exists", 409 |
| `23503` | Foreign key violation    | "no such ..." or "still in use" |
| `23514` | Check violation          | "invalid", or "not enough stock" |
| `23502` | NOT NULL violation       | A bug in your code |
| `42601` | Syntax error             | A bug in your code |

Compare the **code**, never the message: messages can be translated and reworded.

This also changes how you create things. Don't ask first whether an ID is free and then insert it. That's check-then-act (Lesson 33). **Just insert**, and handle `23505`.

## **8. Let the database do the locking**

One laptop fewer. The way people first think of it:

```go
// don't: read, calculate in Go, write
SELECT stock FROM products WHERE id = 'LAP-1'      → 10
UPDATE products SET stock = 9 WHERE id = 'LAP-1'
```

Two requests both read 10, both write 9, and one sale is lost. A mutex in Go no longer helps, because a second server has its own mutex. Put the check and the change into **one statement** instead:

```go
res, err := db.ExecContext(ctx,
	`UPDATE products SET stock = stock - 1 WHERE id = $1 AND stock >= 1`, "LAP-1")
// RowsAffected: 1 = sold, 0 = sold out
```

50 goroutines at once, with 10 laptops in stock:

```
map[sold:10 sold out:40]
```

PostgreSQL locks the row during the `UPDATE`, so the others wait their turn and then see the new value. An order with **several** products needs more than one statement, and for that there are transactions: Lesson 43.

## **9. `database/sql` or pgx directly?**

pgx also has its own interface (`pgxpool`), without `database/sql`. It's a little faster and supports special PostgreSQL features better. We use `database/sql`, because it's the common language: every Go developer knows it, most tools expect it, and it works with other databases. The ideas are the same, so you can switch later without much effort.

## **10. Practical project — Product catalogue**

A command-line program that keeps its products in PostgreSQL.

```
mkdir catalog
```

**`catalog/schema.sql`** — built into the program with `//go:embed`

```sql
CREATE TABLE IF NOT EXISTS products (
    id          text        PRIMARY KEY,
    name        text        NOT NULL CHECK (name <> ''),
    category    text        NOT NULL,
    price       integer     NOT NULL CHECK (price > 0),
    stock       integer     NOT NULL DEFAULT 0 CONSTRAINT stock_not_negative CHECK (stock >= 0),
    description text,                                  -- may be NULL: not written yet
    created_at  timestamptz NOT NULL DEFAULT now()
);
```

**`catalog/store.go`**

```go
package main

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" driver
)

type Product struct {
	ID          string
	Name        string
	Category    string
	Price       int
	Stock       int
	Description *string // nil = NULL
	CreatedAt   time.Time
}

var (
	ErrNotFound = errors.New("no such product")
	ErrExists   = errors.New("product already exists")
	ErrStock    = errors.New("not enough in stock")
	ErrInvalid  = errors.New("invalid product")
)

//go:embed schema.sql
var schema string

// Store keeps products in PostgreSQL. A *sql.DB is safe for many goroutines,
// so there's no mutex here.
type Store struct {
	db *sql.DB
}

// Open connects and makes sure the database really answers.
func Open(ctx context.Context, url string) (*Store, error) {
	db, err := sql.Open("pgx", url)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		return nil, errors.Join(fmt.Errorf("connect to database: %w", err), db.Close())
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Init creates the table if it isn't there yet.
func (s *Store) Init(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, schema)
	return translate(err)
}

// columns and scanProduct belong together: same fields, same order.
const columns = `id, name, category, price, stock, description, created_at`

// scanner is what *sql.Row and *sql.Rows have in common.
type scanner interface {
	Scan(dest ...any) error
}

func scanProduct(row scanner) (Product, error) {
	var p Product
	err := row.Scan(&p.ID, &p.Name, &p.Category, &p.Price, &p.Stock, &p.Description, &p.CreatedAt)
	return p, translate(err)
}

// Create returns the product as it was stored, with created_at filled in.
func (s *Store) Create(ctx context.Context, p Product) (Product, error) {
	return scanProduct(s.db.QueryRowContext(ctx, `
		INSERT INTO products (id, name, category, price, stock, description)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING `+columns,
		p.ID, p.Name, p.Category, p.Price, p.Stock, p.Description))
}

func (s *Store) Get(ctx context.Context, id string) (Product, error) {
	return scanProduct(s.db.QueryRowContext(ctx,
		`SELECT `+columns+` FROM products WHERE id = $1`, id))
}

// List returns products by price. An empty category means all of them.
func (s *Store) List(ctx context.Context, category string) ([]Product, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+columns+`
		FROM products
		WHERE $1 = '' OR category = $1
		ORDER BY price, id`, category)
	if err != nil {
		return nil, translate(err)
	}
	defer rows.Close()

	products := []Product{}
	for rows.Next() {
		p, err := scanProduct(rows)
		if err != nil {
			return nil, err
		}
		products = append(products, p)
	}
	return products, translate(rows.Err()) // did the loop end because of an error?
}

// ChangeStock adds change (which may be negative) and returns the new stock.
// The database calculates, so parallel changes can't overwrite each other.
func (s *Store) ChangeStock(ctx context.Context, id string, change int) (int, error) {
	var stock int
	err := s.db.QueryRowContext(ctx,
		`UPDATE products SET stock = stock + $2 WHERE id = $1 RETURNING stock`, id, change).Scan(&stock)
	return stock, translate(err)
}

func (s *Store) Delete(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM products WHERE id = $1`, id)
	if err != nil {
		return translate(err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 { // deleting nothing isn't an error in SQL
		return ErrNotFound
	}
	return nil
}

// PostgreSQL error codes: https://www.postgresql.org/docs/current/errcodes-appendix.html
const (
	codeUnique = "23505"
	codeCheck  = "23514"
)

// translate turns database errors into our own, so that callers don't need
// to know which database we use.
func translate(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch {
		case pgErr.Code == codeUnique:
			return ErrExists
		case pgErr.Code == codeCheck && pgErr.ConstraintName == "stock_not_negative":
			return ErrStock
		case pgErr.Code == codeCheck:
			return fmt.Errorf("%w: rule %s", ErrInvalid, pgErr.ConstraintName)
		}
	}
	return err // nil stays nil
}
```

**`catalog/main.go`**

```go
// Command catalog manages products in PostgreSQL.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"text/tabwriter"
)

const usage = `usage: catalog <command>

  init                                      create the table
  add [-desc text] [-stock n] ID NAME CATEGORY PRICE
  list [CATEGORY]
  show ID
  stock ID CHANGE                           for example: stock LAP-1 -3
  rush ID N                                 N customers buy one each, at once
  remove ID`

var errUsage = errors.New(usage)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx, os.Args[1:], os.Stdout)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(exitCode(err))
	}
}

func exitCode(err error) int {
	switch {
	case errors.Is(err, errUsage):
		return 2
	case errors.Is(err, ErrNotFound):
		return 3
	case errors.Is(err, ErrStock):
		return 4
	case errors.Is(err, ErrExists), errors.Is(err, ErrInvalid):
		return 5
	}
	return 1
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errUsage
	}
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return errors.New("DATABASE_URL is not set")
	}
	store, err := Open(ctx, url)
	if err != nil {
		return err
	}
	defer store.Close()

	cmd, args := args[0], args[1:]
	switch {
	case cmd == "init":
		return store.Init(ctx)
	case cmd == "add":
		return add(ctx, store, args, out)
	case cmd == "list" && len(args) <= 1:
		category := ""
		if len(args) == 1 {
			category = args[0]
		}
		return list(ctx, store, category, out)
	case cmd == "show" && len(args) == 1:
		return show(ctx, store, args[0], out)
	case cmd == "stock" && len(args) == 2:
		change, err := strconv.Atoi(args[1])
		if err != nil {
			return errUsage
		}
		stock, err := store.ChangeStock(ctx, args[0], change)
		if err != nil {
			return err
		}
		fmt.Fprintln(out, "stock is now", stock)
		return nil
	case cmd == "rush" && len(args) == 2:
		n, err := strconv.Atoi(args[1])
		if err != nil || n < 1 || n > 1000 {
			return errUsage
		}
		return rush(ctx, store, args[0], n, out)
	case cmd == "remove" && len(args) == 1:
		return store.Delete(ctx, args[0])
	}
	return errUsage
}

func add(ctx context.Context, store *Store, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("add", flag.ContinueOnError)
	desc := fs.String("desc", "", "description")
	stock := fs.Int("stock", 0, "how many we have")
	if err := fs.Parse(args); err != nil || fs.NArg() != 4 {
		return errUsage
	}
	price, err := strconv.Atoi(fs.Arg(3))
	if err != nil {
		return errUsage
	}
	p := Product{ID: fs.Arg(0), Name: fs.Arg(1), Category: fs.Arg(2), Price: price, Stock: *stock}
	if *desc != "" {
		p.Description = desc // otherwise nil, which is stored as NULL
	}
	if p, err = store.Create(ctx, p); err != nil {
		return err
	}
	fmt.Fprintln(out, "added", p.ID)
	return nil
}

func list(ctx context.Context, store *Store, category string, out io.Writer) error {
	products, err := store.List(ctx, category)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tCATEGORY\tPRICE\tSTOCK")
	for _, p := range products {
		fmt.Fprintf(tw, "%s\t%s\t%s\t৳%d\t%d\n", p.ID, p.Name, p.Category, p.Price, p.Stock)
	}
	return tw.Flush()
}

func show(ctx context.Context, store *Store, id string, out io.Writer) error {
	p, err := store.Get(ctx, id)
	if err != nil {
		return err
	}
	desc := "(no description)"
	if p.Description != nil {
		desc = *p.Description
	}
	fmt.Fprintf(out, "%s: %s, ৳%d, %d in stock\n%s\nadded %s\n",
		p.ID, p.Name, p.Price, p.Stock, desc, p.CreatedAt.Local().Format("2006-01-02 15:04"))
	return nil
}

// rush shows that the database never sells more than there is.
func rush(ctx context.Context, store *Store, id string, n int, out io.Writer) error {
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { _, errs[i] = store.ChangeStock(ctx, id, -1) })
	}
	wg.Wait()

	sold, soldOut := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			sold++
		case errors.Is(err, ErrStock):
			soldOut++
		default:
			return err
		}
	}
	fmt.Fprintf(out, "%d bought one, %d were too late\n", sold, soldOut)
	return nil
}
```

### **Run the project**

```
go mod tidy
go build -o bin/catalog ./catalog
```

(If you want to commit this folder, add `bin/` to `.gitignore`.)

```
$ ./catalog init

$ ./catalog add -stock 10 -desc "14 inch, 16 GB" LAP-1 Laptop computers 74500
added LAP-1

$ ./catalog add -stock 100 MOU-1 Mouse accessories 850
added MOU-1

$ ./catalog add MON-1 Monitor computers 18500
added MON-1

$ ./catalog add LAP-1 Again computers 1
product already exists
(exit code 5)

$ ./catalog add BAD-1 Free computers 0
invalid product: rule products_price_check
(exit code 5)

$ ./catalog list
ID     NAME     CATEGORY     PRICE   STOCK
MOU-1  Mouse    accessories  ৳850    100
MON-1  Monitor  computers    ৳18500  0
LAP-1  Laptop   computers    ৳74500  10

$ ./catalog list computers
ID     NAME     CATEGORY   PRICE   STOCK
MON-1  Monitor  computers  ৳18500  0
LAP-1  Laptop   computers  ৳74500  10

$ ./catalog show LAP-1
LAP-1: Laptop, ৳74500, 10 in stock
14 inch, 16 GB
added 2026-12-28 17:11

$ ./catalog show MOU-1
MOU-1: Mouse, ৳850, 100 in stock
(no description)
added 2026-12-28 17:11

$ ./catalog stock MOU-1 -3
stock is now 97

$ ./catalog stock MOU-1 -500
not enough in stock
(exit code 4)

$ ./catalog show NOPE
no such product
(exit code 3)

$ ./catalog rush LAP-1 50
10 bought one, 40 were too late

$ ./catalog show LAP-1
LAP-1: Laptop, ৳74500, 0 in stock
14 inch, 16 GB
added 2026-12-28 17:11

$ ./catalog remove MON-1

$ ./catalog remove MON-1
no such product
(exit code 3)
```

(In the output above, the program is called as `./catalog`. For you, it's `bin/catalog`.)

The program ends after every command, and the data is still there. Now try this: stop the container with `podman stop learn-go-db`, start it again, and run `list`.

### **What did we practice?**

- **`columns` and `scanProduct` belong together.** Three queries use them, so a new column is added in one place
- **`scanner`** is a tiny interface that both `*sql.Row` and `*sql.Rows` satisfy, although neither of them knows about it (Lesson 20)
- **`translate` is the only place that knows PostgreSQL codes.** `main.go` doesn't import the driver at all, and only knows `ErrStock` and `ErrNotFound`
- **`ChangeStock` lets the database calculate.** `stock = stock + $2` and the `CHECK` do together what a mutex did in Phase 4
- **`stock_not_negative` has a name**, so we can recognise exactly this rule. PostgreSQL makes up names for the others
- **`Description` is a pointer**, because "not written yet" is allowed. All other columns are `NOT NULL`
- **The filter `$1 = '' OR category = $1`** makes one query serve both cases
- **The stock is checked where the data is**, so it also holds when 10 copies of this program run at once

**One weakness is left:** `CREATE TABLE IF NOT EXISTS` can't **change** a table that already exists. That's what migrations are for (Lesson 44).

## **11. Common mistakes**

| Mistake                                             | Fix |
| --------------------------------------------------- | --- |
| Believing that `sql.Open` tested the connection     | `PingContext` with a time limit |
| `sql.Open` for every request                        | One `*sql.DB` for the whole program |
| Forgetting `rows.Close()`                           | `defer` it right after the error check. Otherwise the pool runs dry |
| Forgetting `rows.Err()`                             | After every loop |
| `Query` for an `INSERT` without `RETURNING`         | `Exec`. `Query` holds a connection until you close the rows |
| Values put into the SQL with `fmt.Sprintf`          | Placeholders `$1` (Lesson 42) |
| `?` as the placeholder                              | That's MySQL. PostgreSQL uses `$1` |
| `SELECT *`                                          | Name the columns |
| A `string` for a column that can be NULL            | `*string`, `sql.Null[string]` or `COALESCE` |
| `WHERE x = NULL`                                    | `WHERE x IS NULL` |
| Read, calculate in Go, write back                   | One `UPDATE` that calculates in SQL |
| `Query` without `Context`                           | Always the `...Context` versions |
| The password in the source code                     | `DATABASE_URL` from the environment |

## **12. Practice exercises**

### **Exercise 1 — SQL first**

Solve these in `psql`, without Go: (a) the three most expensive products; (b) the number of products and the average price per category; (c) the total value of the stock; (d) products without a description; (e) categories with more than 5 products.

### **Exercise 2 — Update**

Add `catalog update [-name ...] [-price ...] [-desc ...] ID`, which changes only the fields that are given. Use **one** `UPDATE`. (Hint: pointers and `COALESCE($2, price)`. But how do you then set the description back to NULL?)

### **Exercise 3 — Search**

Add `catalog search TEXT`, which finds products whose name or description contains the text, in upper or lower case (`ILIKE`). What happens when someone searches for `%` or `_`? Fix it.

### **Exercise 4 — Add or replace**

Add `catalog import FILE.csv`. Existing products are updated, new ones are inserted, with `INSERT ... ON CONFLICT (id) DO UPDATE`. Report how many of each there were. What happens if line 50 of 100 is wrong? (Lesson 43 will improve that.)

### **Exercise 5 — See the connection leak**

Call `db.SetMaxOpenConns(2)`, then run a query in a loop **without** `rows.Close()`, reading only the first row each time. At which round does it stop, and why? Use a context with a timeout, so that you can see the error.

### **Exercise 6 — Find the bugs**

```go
func (s *Store) Cheap(category string, max int) []Product {
	db, _ := sql.Open("pgx", os.Getenv("DATABASE_URL"))
	rows, err := db.Query(fmt.Sprintf(
		"SELECT * FROM products WHERE category = '%s' AND price < %d", category, max))
	if err != nil {
		log.Fatal(err)
	}
	var list []Product
	for rows.Next() {
		var p Product
		rows.Scan(&p.ID, &p.Name, &p.Price, &p.Stock)
		list = append(list, p)
	}
	return list
}
```

There are at least eight.

### **Bonus — Extend the catalogue**

1. A `price_history` table that remembers every price change with its time. Can you fill it with the **same** statement that changes the price? (Look up "data-modifying CTE")
2. `EXPLAIN ANALYZE` a search in a table with 200,000 generated products (`generate_series`). Add an index on `category`, and compare
3. Use the Phase 5 checker's idea: write a small program that tests your catalogue from the outside, including the rush with 50 customers

## **Phase 6 progress**

**Database + SQL**

# **1/7**

- 41\. `database/sql` + PostgreSQL ✅
- 42\. Connection Pool, Context & Safety
- 43\. Transactions
- 44\. Migrations
- 45\. sqlc
- 46\. GORM
- 47\. Repository Layer + Phase 6 capstone

Next lesson — **Lesson 42: Connection Pool, Context & Safety**: how many connections your program should use and what happens when they run out, stopping slow queries with a context, and SQL injection, shown with a real attack on a small program.
