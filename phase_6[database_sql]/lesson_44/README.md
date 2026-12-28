# **Phase 6 — Database + SQL**

## **Lesson 44: Migrations**

Phase 6

Lesson 44 of 47 (Phase 6: 4 of 7)

Intermediate → Advanced

Your shop is online and has 500,000 orders. Now you need a new column. `setup`, which deletes everything and starts again, is no longer an option.

That raises three questions:

1. **Which changes** has this database already had? Yours, your colleague's, the test server's, the real one?
2. **How** do you change a big table while customers are ordering?
3. **What if it goes wrong?**

A **migration** answers the first one: a small, numbered file with one change. A tool applies the files in order and remembers in the database which ones are done. The other two questions are about how you **write** them, and that's the harder part.

Node.js comparison:

| Node.js                               | Go |
| ------------------------------------- | --- |
| `prisma migrate dev`                  | You write the SQL yourself. No tool guesses it |
| `prisma migrate deploy`, `knex migrate:latest` | `goose up`, or your own program with the goose library |
| `knex migrate:rollback`               | `goose down` |
| Table `_prisma_migrations`            | Table `goose_db_version` |
| A `migrations/` folder next to the program | The same, but **built into** the program with `//go:embed` |

### **What you'll learn**

- Writing migrations with **goose**: up, down, status
- Which changes are harmless, and which stop the whole shop
- Why even a harmless change can block everybody
- Changing a table in several steps, without a pause
- Filling millions of rows with new values
- What "down" can do for you, and what it can't
- Testing migrations, on your computer and in CI
- **Project:** a migration under full traffic

### **Before you start**

```
podman start learn-go-db
podman exec learn-go-db createdb -U learn lesson44
export DATABASE_URL='postgres://learn:learn@localhost:5434/lesson44'
go get github.com/jackc/pgx/v5@v5.8.0 github.com/pressly/goose/v3@v3.26.0
```

(This goose version works with Go 1.25 and brings only a few small modules.)

## **1. A migration file**

`migrations/00003_add_item_count.sql`:

```sql
-- +goose Up
-- NULL means: not counted yet. The next migration fills it in.
ALTER TABLE orders ADD COLUMN item_count integer;

-- +goose Down
ALTER TABLE orders DROP COLUMN item_count;
```

- The **number** decides the order. The rest of the name is for humans
- `-- +goose Up` and `-- +goose Down` look like comments, but goose reads them
- **Each file runs in its own transaction** (Lesson 43). PostgreSQL can even undo `CREATE TABLE` and `ALTER TABLE`, which many other databases can't

What happens if a file is wrong? This one creates a table, and then has a typing error in its second statement:

```
partial migration error (type:sql,version:5): ERROR: relation "ordrs" does not exist (SQLSTATE 42P01)
```

The new table isn't there either, and the status is still `pending`. Correct the file, and run it again. Nothing has to be cleaned up.

**goose or golang-migrate?** Both are popular and good. golang-migrate uses two files per change (`.up.sql` and `.down.sql`) and supports more databases. goose has one file, and migrations can also be written in Go, which we'll need. The ideas are the same.

## **2. Three rules**

**1. Never change a migration that has already been applied somewhere.** goose only remembers the **number**. It doesn't notice that the content is different now. Your colleague's database would stay on the old version, forever and silently. Write a new migration instead.

**2. One change per file.** If number 7 fails, you want to know exactly what's done and what isn't.

**3. Migrations belong to the code.** The same commit contains the new column and the program that uses it.

**Two people both create number 8?** That happens in every team. With `goose create` you get a time stamp as the number (`20261228153000_...`), which makes it unlikely. With simple numbers, whoever merges second has to rename the file.

## **3. What's harmless, what isn't?**

Most `ALTER TABLE` commands need the strongest lock that exists. While it's held, **nobody can even read the table**. So the only question is: **for how long?**

Measured with 500,000 small orders:

| Command                                               | Time   | Why |
| ----------------------------------------------------- | ------ | --- |
| `ADD COLUMN a integer`                                | 14 ms  | Changes only the description of the table |
| `ADD COLUMN b integer NOT NULL DEFAULT 0`             | 7 ms   | The same: the default is remembered in one place |
| `RENAME COLUMN`, `DROP COLUMN`                        | 10 ms  | The same, **but the running program breaks** (Section 6) |
| `ADD COLUMN c uuid DEFAULT gen_random_uuid()`         | **1952 ms** | A different value for each row: the table is written again |
| `ALTER COLUMN a TYPE bigint`                          | **1548 ms** | The table is written again |
| `ADD CHECK (...)`                                     | 63 ms  | Every row has to be read |
| `ADD CONSTRAINT ... CHECK (...) NOT VALID`            | 10 ms  | Checks only new rows |

The bold ones and the `CHECK` **grow with the table**. With 500 million rows, 2 seconds become half an hour, during which your shop is closed.

`CREATE INDEX` is a case of its own. It lets others read, but **nobody can write** until it's finished. `CREATE INDEX CONCURRENTLY` lets everybody continue and takes a little longer itself.

## **4. The order of the steps matters**

You need a new column `item_count` in `orders`, which must never be NULL. The obvious migration:

```sql
ALTER TABLE orders ADD COLUMN item_count integer;
UPDATE orders o SET item_count = (SELECT count(*) FROM order_items i WHERE i.order_id = o.id);
ALTER TABLE orders ALTER COLUMN item_count SET NOT NULL;
CREATE INDEX orders_user_idx ON orders (user_id, id DESC);
```

It's correct, and in a test with 20 rows it takes a few milliseconds. Here it is with 500,000 rows, while four customers are shopping:

```
migration: 5.7 seconds

6782 statements, slowest write: 2.001s, slowest read: 2.001s
8 FAILED: canceling statement due to lock timeout
3210 FAILED: null value in column "item_count" of relation "orders" violates not-null constraint
```

Two separate disasters:

1. **The first line locks the table, and the lock is held until `COMMIT`.** For 5.7 seconds, nobody could even read an order. (The customers here give up after 2 seconds. Real ones close the page)
2. **After that, no order was accepted any more.** The running program doesn't know the new column, so every single `INSERT` fails

The same change in several steps, with the same traffic:

| Step | What | Time | Lock |
| ---- | ---- | ---- | --- |
| 2 | Index, `CONCURRENTLY` | 1.0 s | Others continue |
| 3 | Add the column, NULL allowed | 6 ms | Very short |
| — | **Install the new program**, which fills the column for new orders | | |
| 4 | Fill in the old rows, 10,000 at a time | 8.6 s | Only a few rows at a time |
| 5 | `NOT NULL ... NOT VALID`: for new rows from now on | 14 ms | Very short |
| 6 | `VALIDATE CONSTRAINT`: check the old rows | 303 ms | Others continue |

```
4856 statements, slowest write: 229ms, slowest read: 29ms
```

Not a single error. It took longer in total, but nobody noticed. That's the whole art: **many short locks instead of one long one.**

(`NOT NULL ... NOT VALID` is new in PostgreSQL 18. In older versions, use `CHECK (item_count IS NOT NULL) NOT VALID`.)

## **5. The queue behind the lock**

"Adding a column takes 14 milliseconds, so it can't hurt." Three connections, one after the other:

| | Connection 1 | Connection 2 | Connection 3 |
| --- | --- | --- | --- |
| 0.0 s | A slow report reads `orders`, for 3 s | | |
| 0.5 s | | `ALTER TABLE orders ADD COLUMN ...` | |
| 1.0 s | | *waits for the report* | `SELECT total FROM orders WHERE id = 1` |
| | | took **2510 ms** | took **1996 ms** |

A simple `SELECT` needed 2 seconds! It doesn't disturb the report. But it stands **behind** the `ALTER TABLE` in the queue, and so does everybody else. One forgotten report plus one harmless migration, and the shop stands still.

The protection is a time limit for **waiting**:

```sql
SET lock_timeout = '500ms';
```

```
ERROR:  canceling statement due to lock timeout        (after 500 ms)
SELECT ...                                              (took 300 ms)
```

The migration gives up, and everybody else continues. Then you simply try again a little later. **Always run migrations with a `lock_timeout`.** The project sets it for every connection.

## **6. Old and new at the same time**

During an update, the old and the new version of your program run **at the same time**, for seconds or minutes. And if the new one has a bug, you want to go back. So every migration must work with **both** versions.

That's why you can't simply rename a column. `user_id` → `customer_id` takes 10 ms, and from that moment every query of the old program fails. The safe way is called **expand and contract**:

| Step | Database | Program |
| ---- | -------- | --- |
| 1. Expand   | Add `customer_id` | Still uses `user_id` |
| 2.          |                   | New version: **writes both**, reads `user_id` |
| 3.          | Copy the old values, in small steps | |
| 4.          |                   | Reads `customer_id`, still writes both |
| 5.          |                   | Uses only `customer_id` |
| 6. Contract | Remove `user_id`  | |

That's a lot of work for a nicer name. Often the honest answer is: **leave the old name**, and call the field in Go whatever you like. But for changes you really need, such as splitting a table, it's always this pattern.

In short: **adding is safe. Removing and renaming come last, when nobody uses the old thing any more.**

## **7. What about "down"?**

`down` undoes the last migration. During development, it's wonderful: try, undo, improve, try again.

In production, be careful:

- **`DROP COLUMN` in "down" deletes everything** that customers have entered since then
- **Some things can't be undone.** If "up" deleted a column, "down" can create it again, but it will be empty
- With expand and contract, you rarely need it. The old program still works with the new tables, so you go back to the old **program** and leave the database alone

So with real data, the usual way back is **another migration forwards**. Write "down" anyway, and test it, for development.

And before anything that deletes data: **make a backup**, and check that you can restore it.

## **8. Who runs them?**

| Method | Good for | Problem |
| ------ | -------- | --- |
| The program does it at startup | Small projects with one server | A slow migration delays the start. The program needs the right to change tables |
| **An own command, before the new version is installed** | Everything else | One more step in the deployment |

If several servers start at the same moment, they all want to migrate. goose has a lock for that. Two times `up` at once in the project:

```
first:  up 1, up 2, up 3, up 4, up 5, up 6
second: (nothing to do)
```

In both cases: the separate user from Lesson 42 with few rights is for the **shop**. Migrations need another one, which may change tables.

## **9. Practical project — Migrating a running shop**

One program with two roles: it migrates, and it plays the customers who are shopping meanwhile.

```
mkdir -p shop/migrations
```

**`shop/migrations/00001_create_shop.sql`**

```sql
-- +goose Up
CREATE TABLE orders (
    id         bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id    text        NOT NULL,
    total      bigint      NOT NULL CHECK (total >= 0),
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE order_items (
    order_id   bigint  NOT NULL REFERENCES orders (id) ON DELETE CASCADE,
    product_id text    NOT NULL,
    price      integer NOT NULL CHECK (price > 0),
    quantity   integer NOT NULL CHECK (quantity > 0),
    PRIMARY KEY (order_id, product_id)
);

-- +goose Down
DROP TABLE order_items;
DROP TABLE orders;
```

**`shop/migrations/00002_index_orders_by_user.sql`** — `CONCURRENTLY` isn't allowed in a transaction, so this file switches it off

```sql
-- +goose NO TRANSACTION

-- +goose Up
-- If an earlier attempt failed, it left an invalid index behind.
DROP INDEX CONCURRENTLY IF EXISTS orders_user_idx;
CREATE INDEX CONCURRENTLY orders_user_idx ON orders (user_id, id DESC);

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS orders_user_idx;
```

**`shop/migrations/00003_add_item_count.sql`** is the one from Section 1.

**Number 4** is written in Go, below.

**`shop/migrations/00005_item_count_required.sql`**

```sql
-- +goose Up
-- Checks only new and changed rows, so the lock is short.
ALTER TABLE orders ADD CONSTRAINT orders_item_count_required NOT NULL item_count NOT VALID;

-- +goose Down
ALTER TABLE orders DROP CONSTRAINT orders_item_count_required;
```

**`shop/migrations/00006_validate_item_count.sql`**

```sql
-- +goose Up
-- Checks the old rows, while others go on reading and writing.
ALTER TABLE orders VALIDATE CONSTRAINT orders_item_count_required;

-- +goose Down
-- "Not valid" can't be switched on again, so replace the constraint.
ALTER TABLE orders DROP CONSTRAINT orders_item_count_required;
ALTER TABLE orders ADD CONSTRAINT orders_item_count_required NOT NULL item_count NOT VALID;
```

Why aren't 5 and 6 in the same file? Then they'd be in the same transaction, and the strong lock from 5 would be held during the long check of 6.

**`shop/migrate.go`**

```go
package main

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

//go:embed migrations/*.sql
var files embed.FS

// newMigrator knows all migrations: the SQL files, and number 4 in Go.
func newMigrator(db *sql.DB) (*goose.Provider, error) {
	dir, err := fs.Sub(files, "migrations")
	if err != nil {
		return nil, err
	}
	// If two programs migrate at the same time, one waits for the other.
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return nil, err
	}
	return goose.NewProvider(goose.DialectPostgres, db, dir,
		goose.WithSessionLocker(locker),
		goose.WithGoMigrations(goose.NewGoMigration(4,
			&goose.GoFunc{RunDB: countItems},
			&goose.GoFunc{RunDB: func(context.Context, *sql.DB) error { return nil }}, // nothing to undo
		)),
	)
}

// countItems fills orders.item_count in small steps. Each step is its own
// transaction, so rows are locked only briefly. It can be stopped and started
// again at any time, because it only looks at rows that are still NULL.
func countItems(ctx context.Context, db *sql.DB) error {
	const batch = 10_000
	var last int64
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(max(id), 0) FROM orders`).Scan(&last); err != nil {
		return err
	}
	for from := int64(0); from < last; from += batch {
		_, err := db.ExecContext(ctx, `
			UPDATE orders o
			SET item_count = (SELECT count(*) FROM order_items i WHERE i.order_id = o.id)
			WHERE o.id > $1 AND o.id <= $2 AND o.item_count IS NULL`, from, from+batch)
		if err != nil {
			return fmt.Errorf("orders after %d: %w", from, err)
		}
	}
	return nil
}

func up(ctx context.Context, m *goose.Provider, target int64) error {
	var results []*goose.MigrationResult
	var err error
	if target > 0 {
		results, err = m.UpTo(ctx, target)
	} else {
		results, err = m.Up(ctx)
	}
	var partial *goose.PartialError
	if errors.As(err, &partial) { // some worked, then one failed
		results = partial.Applied
	}
	for _, r := range results {
		fmt.Printf("up   %d  %v\n", r.Source.Version, r.Duration.Round(time.Millisecond))
	}
	return err
}

func down(ctx context.Context, m *goose.Provider) error {
	r, err := m.Down(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("down %d  %v\n", r.Source.Version, r.Duration.Round(time.Millisecond))
	return nil
}

func status(ctx context.Context, m *goose.Provider) error {
	list, err := m.Status(ctx)
	if err != nil {
		return err
	}
	for _, s := range list {
		name := s.Source.Path
		if name == "" {
			name = "(written in Go)"
		}
		fmt.Printf("%d  %-8s %s\n", s.Source.Version, s.State, name)
	}
	return nil
}

// verify tests every migration on an EMPTY database: up, down, up again.
// After "down", the tables must look exactly as they did before "up".
func verify(ctx context.Context, db *sql.DB, m *goose.Provider) error {
	var tables int
	if err := db.QueryRowContext(ctx,
		`SELECT count(*) FROM pg_tables WHERE schemaname = 'public'`).Scan(&tables); err != nil {
		return err
	}
	if tables > 0 {
		return errors.New("verify deletes everything, so it needs an empty database")
	}
	if _, err := m.GetDBVersion(ctx); err != nil { // creates goose's own table
		return err
	}
	for _, source := range m.ListSources() {
		before, err := describe(ctx, db)
		if err != nil {
			return err
		}
		if _, err := m.UpByOne(ctx); err != nil {
			return err
		}
		if _, err := m.Down(ctx); err != nil {
			return err
		}
		after, err := describe(ctx, db)
		if err != nil {
			return err
		}
		if before != after {
			return fmt.Errorf("migration %d: down doesn't undo up\nmissing: %q\nleft over: %q",
				source.Version, minus(before, after), minus(after, before))
		}
		if _, err := m.UpByOne(ctx); err != nil {
			return err
		}
		fmt.Println("ok  ", source.Version)
	}
	return nil
}

// minus returns the lines of a that aren't in b.
func minus(a, b string) []string {
	lines := strings.Split(b, "\n")
	return slices.DeleteFunc(strings.Split(a, "\n"), func(line string) bool {
		return slices.Contains(lines, line)
	})
}

// describe returns all columns, indexes and constraints as text.
func describe(ctx context.Context, db *sql.DB) (string, error) {
	var text string
	err := db.QueryRowContext(ctx, `
		SELECT COALESCE(string_agg(line, E'\n' ORDER BY line), '') FROM (
			SELECT format('%s.%s %s %s', table_name, column_name, data_type, column_default)
			FROM information_schema.columns WHERE table_schema = 'public'
			UNION ALL
			SELECT indexdef FROM pg_indexes WHERE schemaname = 'public'
			UNION ALL
			SELECT conrelid::regclass || ' ' || conname || ' ' || pg_get_constraintdef(oid)
			FROM pg_constraint WHERE connamespace = 'public'::regnamespace
		) AS t(line)`).Scan(&text)
	return text, err
}
```

**`shop/traffic.go`** — test data and customers

```go
package main

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"
)

// seed creates n orders with one to three items each.
func seed(ctx context.Context, db *sql.DB, n int) error {
	_, err := db.ExecContext(ctx, `
		WITH o AS (
			INSERT INTO orders (user_id, total)
			SELECT 'user' || n % 10000, 850 * (n % 3 + 1) FROM generate_series(1, $1::int) AS n
			RETURNING id
		)
		INSERT INTO order_items (order_id, product_id, price, quantity)
		SELECT id, 'P-' || k, 850, 1 FROM o, generate_series(1, id % 3 + 1) AS k`, n)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `ANALYZE`) // fresh statistics for the planner
	return err
}

const (
	oldInsert = `
		WITH o AS (INSERT INTO orders (user_id, total) VALUES ($1, 850) RETURNING id)
		INSERT INTO order_items SELECT id, 'P-1', 850, 1 FROM o`
	newInsert = `
		WITH o AS (INSERT INTO orders (user_id, total, item_count) VALUES ($1, 850, 1) RETURNING id)
		INSERT INTO order_items SELECT id, 'P-1', 850, 1 FROM o`
)

// traffic plays the running shop: 4 customers order and read all the time.
func traffic(ctx context.Context, db *sql.DB, insert string, d time.Duration) {
	var (
		mu      sync.Mutex
		slowest = map[string]time.Duration{}
		count   int
		failed  = map[string]int{}
	)
	measure := func(name string, fn func() error) {
		begin := time.Now()
		err := fn()
		took := time.Since(begin)
		mu.Lock()
		defer mu.Unlock()
		count++
		slowest[name] = max(slowest[name], took)
		if err != nil {
			failed[err.Error()]++
		}
	}
	end := time.Now().Add(d)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for time.Now().Before(end) && ctx.Err() == nil {
				user := fmt.Sprint("user", rand.IntN(10000))
				measure("write", func() error {
					_, err := db.ExecContext(ctx, insert, user)
					return err
				})
				measure("read", func() error {
					var total int
					return db.QueryRowContext(ctx, `SELECT total FROM orders WHERE id = $1`, 1+rand.IntN(1000)).Scan(&total)
				})
				time.Sleep(5 * time.Millisecond)
			}
		})
	}
	wg.Wait()
	fmt.Printf("%d statements, slowest write: %v, slowest read: %v\n", count,
		slowest["write"].Round(time.Millisecond), slowest["read"].Round(time.Millisecond))
	for text, n := range failed {
		fmt.Printf("%d FAILED: %s\n", n, text)
	}
}
```

**`shop/main.go`**

```go
// Command shop changes the database of a running shop, step by step.
package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

var errUsage = errors.New(`usage: shop <command>

  status             which migrations have been applied?
  up [N]             apply all, or only up to number N
  down               undo the last one
  verify             test all of them on an empty database

  seed N             create N orders
  traffic SECONDS    play the running shop, old version
  traffic2 SECONDS   the same, new version: it writes item_count`)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:])
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func openDB(url string) (*sql.DB, error) {
	conf, err := pgx.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	// Give up instead of blocking everybody else (Section 5).
	conf.RuntimeParams["lock_timeout"] = "2000"
	return stdlib.OpenDB(*conf), nil
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 || len(args) > 2 {
		return errUsage
	}
	n := 0
	if len(args) == 2 {
		var err error
		if n, err = strconv.Atoi(args[1]); err != nil || n < 1 {
			return errUsage
		}
	}
	db, err := openDB(os.Getenv("DATABASE_URL"))
	if err != nil {
		return err
	}
	defer db.Close()
	m, err := newMigrator(db)
	if err != nil {
		return err
	}

	cmd, hasNumber := args[0], n > 0
	switch {
	case cmd == "up":
		return up(ctx, m, int64(n))
	case cmd == "status" && !hasNumber:
		return status(ctx, m)
	case cmd == "down" && !hasNumber:
		return down(ctx, m)
	case cmd == "verify" && !hasNumber:
		return verify(ctx, db, m)
	case cmd == "seed" && hasNumber:
		return seed(ctx, db, n)
	case cmd == "traffic" && hasNumber:
		traffic(ctx, db, oldInsert, time.Duration(n)*time.Second)
		return nil
	case cmd == "traffic2" && hasNumber:
		traffic(ctx, db, newInsert, time.Duration(n)*time.Second)
		return nil
	}
	return errUsage
}
```

### **Try 1 — Test the migrations**

`verify` needs an empty database, and refuses anything else:

```
go mod tidy
go build -o bin/ ./shop
podman exec learn-go-db createdb -U learn empty44
DATABASE_URL='postgres://learn:learn@localhost:5434/empty44' ./bin/shop verify
```

```
ok   1
ok   2
ok   3
ok   4
ok   5
ok   6
```

For each migration, it goes up, down and up again. And it compares **all** columns, indexes and constraints before and after.

Is that exaggerated? While this lesson was being written, "down" in number 6 contained only `SELECT 1`, with the comment "nothing to do". It looked right. `verify` disagreed:

```
migration 6: down doesn't undo up
missing: ["orders orders_item_count_required NOT NULL item_count NOT VALID"]
left over: ["orders orders_item_count_required NOT NULL item_count"]
```

### **Try 2 — Under full traffic**

```
$ ./bin/shop up 1
$ ./bin/shop seed 500000
$ ./bin/shop status
1  applied  00001_create_shop.sql
2  pending  00002_index_orders_by_user.sql
3  pending  00003_add_item_count.sql
4  pending  (written in Go)
5  pending  00005_item_count_required.sql
6  pending  00006_validate_item_count.sql
```

(`seed` takes about 10 seconds.)

Use two terminals. In the first, the old program is running. In the second, you migrate:

```
$ ./bin/shop traffic 10              |  $ ./bin/shop up 3
                                     |  up   2  1.015s
                                     |  up   3  6ms
```

Now "install the new version" of the program, which is `traffic2`:

```
$ ./bin/shop traffic2 20             |  $ ./bin/shop up
                                     |  up   4  8.609s
4856 statements, slowest write:      |  up   5  14ms
229ms, slowest read: 29ms            |  up   6  303ms
```

No errors. And what if somebody forgot one server, where the old version is still running?

```
$ ./bin/shop traffic 1
652 statements, slowest write: 43ms, slowest read: 18ms
326 FAILED: ERROR: null value in column "item_count" of relation "orders" violates not-null constraint (SQLSTATE 23502)
```

That's why the new program has to be **everywhere** before number 5 is applied.

### **Try 3 — Stop in the middle**

Create a new database, repeat Try 2, and press Ctrl+C during number 4. Then look at `status`, and run `up` again. It continues, and the rows that were already filled aren't touched again.

### **In CI**

With `verify`, the test in GitHub Actions is short. Save this as `.github/workflows/migrations.yml` in the root of your repository:

```yaml
name: migrations
on: [push, pull_request]
jobs:
  verify:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: postgres:18
        env:
          POSTGRES_USER: learn
          POSTGRES_PASSWORD: learn
          POSTGRES_DB: ci
        ports: ["5432:5432"]
        options: >-
          --health-cmd "pg_isready -U learn -d ci"
          --health-interval 2s
          --health-retries 20
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with:
          go-version: "1.25"
      - run: go run ./shop verify
        env:
          DATABASE_URL: postgres://learn:learn@localhost:5432/ci
```

(If your `go.mod` isn't in the root of the repository, add `working-directory:` to the last step. Lesson 60 is about CI in detail.)

A database with 20 rows finds **wrong** migrations, but not **slow** ones. For those, you need a copy with as much data as the real one.

### **What did we practice?**

- **`//go:embed`** puts the SQL files into the program. The program and its migrations always fit together, and there's only one file to install
- **Number 4 is a Go function,** because it needs a loop with many small transactions. In one SQL file, all 500,000 rows would be locked until the end
- **`AND item_count IS NULL`** makes it repeatable. After an interruption, it just runs again
- **It goes through the IDs and doesn't use `OFFSET`,** so that step 50 is as fast as step 1
- **`max(id)` is read only once.** Later orders come from the new program and already have a value
- **Number 2 begins with `DROP INDEX ... IF EXISTS`.** When `CREATE INDEX CONCURRENTLY` fails, an unusable index stays behind, and there's no transaction to remove it. So this file must clean up after itself
- **`PartialError`** contains what worked before the error. Without it, the user wouldn't know that 2 and 3 are already done
- **`verify` protects itself** and refuses a database that has tables. A command that deletes everything should always ask itself where it is

## **10. Common mistakes**

| Mistake                                              | Fix |
| ---------------------------------------------------- | --- |
| Changing a file that has already been applied        | A new migration |
| Changing the real database by hand, "just this once" | Always through a migration |
| Schema change, filling and `NOT NULL` in one file    | Several files, short locks |
| One `UPDATE` for millions of rows                    | Small steps, each with its own transaction |
| No `lock_timeout`                                    | Always set it, and try again |
| `CREATE INDEX` on a big table                        | `CONCURRENTLY`, with `NO TRANSACTION` |
| Renaming or deleting what the old program still uses | Expand and contract |
| `SET NOT NULL` before the new program is everywhere  | First the program, then the rule |
| Tested only with 20 rows                             | Also with realistic amounts |
| "We can always go down"                              | A backup, and a way forwards |
| The Go code in a migration uses the shop's types     | Only plain SQL. The types will change, the migration must not |

## **11. Practice exercises**

### **Exercise 1 — Harmless or not?**

For a table with 100 million rows and constant traffic: which of these can you run just like that, and what would you do instead for the others? (a) `ADD COLUMN note text`; (b) `ADD COLUMN created timestamptz DEFAULT now()`; (c) `ALTER COLUMN price TYPE numeric`; (d) `ADD UNIQUE (email)`; (e) `ADD FOREIGN KEY (user_id) REFERENCES users`; (f) `DROP TABLE old_logs`.

### **Exercise 2 — The status column**

Orders need a `status` (`new`, `shipped`, `cancelled`), as in Lesson 43. All old orders are `shipped`, and new ones start as `new`. Write the migrations. Can you do it without filling in any rows? (Hint: a default can be **changed** after the column has been added.)

### **Exercise 3 — A table for users**

`orders.user_id` is just a text. Create a table `users`, fill it from the orders, and add the foreign key, without a pause. `verify` must pass.

### **Exercise 4 — See the queue**

Repeat Section 5 with three `psql` windows. While they're waiting, ask in a fourth one: `SELECT pid, pg_blocking_pids(pid), query FROM pg_stat_activity WHERE wait_event_type = 'Lock'`. Who's waiting for whom?

### **Exercise 5 — Stop at startup**

Add a function that the shop calls at startup. If migrations are missing (`HasPending`), it refuses to start with a clear message. What should happen if the database is **newer** than the program? Think of going back to the old version.

### **Exercise 6 — Find the problems**

```sql
-- +goose Up
ALTER TABLE products RENAME COLUMN price TO price_taka;
ALTER TABLE products ADD COLUMN slug text NOT NULL;
UPDATE products SET slug = lower(replace(name, ' ', '-'));
CREATE UNIQUE INDEX CONCURRENTLY products_slug_idx ON products (slug);
ALTER TABLE products DROP COLUMN description;

-- +goose Down
ALTER TABLE products DROP COLUMN slug;
```

There are at least six.

### **Bonus — Go further**

1. **Your own goose:** write a tiny migration tool in about 60 lines: read the files, sort them, one table for the numbers, one transaction per file. Which details were harder than you thought?
2. **Protect rule 1:** store a checksum of every applied file, and let `status` warn when a file has been changed later
3. **Be gentle:** let `countItems` pause between the steps, and measure the slowest write with different batch sizes: 1,000, 10,000 and 100,000

## **Phase 6 progress**

**Database + SQL**

# **4/7**

- 41\. `database/sql` + PostgreSQL ✅
- 42\. Connection Pool, Context & Safety ✅
- 43\. Transactions ✅
- 44\. Migrations ✅
- 45\. sqlc
- 46\. GORM
- 47\. Repository Layer + Phase 6 capstone

Next lesson — **Lesson 45: sqlc**: you've written `rows.Next()`, `Scan` and lists of columns by hand many times now. sqlc reads your migrations and your SQL and writes that Go code for you. If a query doesn't fit your tables, you find out before the program even starts.
