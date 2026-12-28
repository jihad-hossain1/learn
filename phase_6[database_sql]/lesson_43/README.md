# **Phase 6 — Database + SQL**

## **Lesson 43: Transactions**

Phase 6

Lesson 43 of 47 (Phase 6: 3 of 7)

Advanced

An order changes several tables: the stock goes down, an order appears, and so do its items. What if the program crashes after the first step? What if somebody else orders the same laptop at the same moment?

In Phase 5, one mutex answered both questions. In a database, the answer is a **transaction**: several statements that count as one.

- **All or nothing:** either every change is saved, or none of them
- **Isolation:** others don't see half-finished work

The first part is easy. The second has surprises, and this lesson makes each of them happen.

Node.js comparison:

| Node.js                                      | Go                                             |
| -------------------------------------------- | ---------------------------------------------- |
| `client.query("BEGIN")`                      | `tx, err := db.BeginTx(ctx, nil)`              |
| `client.query("COMMIT")`                     | `tx.Commit()`                                  |
| `catch { client.query("ROLLBACK") }`         | `defer tx.Rollback()`                          |
| `prisma.$transaction(async (tx) => { ... })` | `withTx(ctx, db, nil, func(tx *sql.Tx) error { ... })`, which you write yourself |

### **What you'll learn**

- `BeginTx`, `Commit`, `Rollback`, and a helper that gets them right
- What two transactions can see of each other
- Why a transaction alone **doesn't** prevent lost updates
- Three ways to prevent them, and when to use which
- Deadlocks in the database, and how to avoid them
- When and how to repeat a transaction
- **Project:** the Phase 5 capstone's `PlaceOrder`, in SQL

### **Before you start**

```
podman start learn-go-db
podman exec learn-go-db createdb -U learn lesson43
export DATABASE_URL='postgres://learn:learn@localhost:5434/lesson43'
go get github.com/jackc/pgx/v5@v5.8.0
```

We use a small bank, because everybody notices when money disappears:

```go
func prepare(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, `
		DROP TABLE IF EXISTS accounts;
		CREATE TABLE accounts (
			name    text PRIMARY KEY,
			balance integer NOT NULL CHECK (balance >= 0)
		);
		INSERT INTO accounts VALUES ('rahim', 1000), ('karim', 1000);`)
	return err
}

func show(ctx context.Context, db *sql.DB, label string) {
	var rahim, karim int
	err := db.QueryRowContext(ctx, `
		SELECT (SELECT balance FROM accounts WHERE name = 'rahim'),
		       (SELECT balance FROM accounts WHERE name = 'karim')`).Scan(&rahim, &karim)
	fmt.Println(label, "rahim:", rahim, "karim:", karim, "together:", rahim+karim, err)
}
```

Together, they have 2000. A transfer must never change that. Run `prepare` before each example.

## **1. Half a transfer**

```go
func transferNaive(ctx context.Context, db *sql.DB, amount int) error {
	_, err := db.ExecContext(ctx, `UPDATE accounts SET balance = balance - $1 WHERE name = 'rahim'`, amount)
	if err != nil {
		return err
	}
	return errors.New("power failure") // the second UPDATE never happens
}
```

```
power failure
rahim: 700 karim: 1000 together: 1700
```

300 has vanished. The database did exactly what it was told.

## **2. A transaction**

```go
tx, err := db.BeginTx(ctx, nil)
if err != nil {
	return err
}
defer tx.Rollback()
// ... tx.ExecContext, tx.QueryRowContext ...
return tx.Commit()
```

- **`BeginTx`** takes **one** connection out of the pool and keeps it until the end
- **`Commit`** saves everything. Only now can others see it
- **`Rollback`** undoes everything. After a successful `Commit`, it does nothing (it returns `sql.ErrTxDone`, which we ignore). So `defer` it right away, and every `return` and even a panic is covered

If you forget both, the connection never comes back, and its locks stay. That's worse than a forgotten `rows.Close()`.

Because this must be right every time, write it **once**:

```go
func withTx(ctx context.Context, db *sql.DB, opts *sql.TxOptions, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer tx.Rollback() // does nothing after a successful Commit
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}
```

Now the transfer. `fail` is only there to try out a crash in the middle:

```go
func transfer(ctx context.Context, db *sql.DB, from, to string, amount int, fail error) error {
	return withTx(ctx, db, nil, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE accounts SET balance = balance - $2 WHERE name = $1`, from, amount)
		if err != nil {
			return err
		}
		if fail != nil {
			return fail
		}
		_, err = tx.ExecContext(ctx, `UPDATE accounts SET balance = balance + $2 WHERE name = $1`, to, amount)
		return err
	})
}
```

```
fail = "power failure"   → rahim: 1000 karim: 1000 together: 2000
fail = nil               → rahim: 700 karim: 1300 together: 2000
amount = 5000            → violates check constraint "accounts_balance_check"
                           rahim: 700 karim: 1300 together: 2000
```

The same happens after a real crash: a transaction without a `COMMIT` never happened. It's also rolled back when `ctx` ends before the commit.

### **One hole is left**

```go
transfer(ctx, db, "karim", "nobody", 100, nil)
```

```
error: <nil>
rahim: 700 karim: 1200 together: 1900
```

100 is gone after all! The second `UPDATE` changed **0 rows**, and that isn't an error (Lesson 41). A transaction protects you from half the work, not from wrong work. Check `RowsAffected` (Exercise 1).

### **Inside a transaction, use only `tx`**

```go
withTx(ctx, db, nil, func(tx *sql.Tx) error {
	db.ExecContext(ctx, `UPDATE accounts SET balance = 0 WHERE name = 'karim'`) // db, not tx!
	return errors.New("undo everything")
})
```

```
rahim: 1000 karim: 0 together: 1000
```

Nothing was undone. `db` takes **another** connection, which knows nothing about the transaction. With a full pool, it even blocks forever (Lesson 42, Section 5). The compiler can't warn you, because both types have the same methods.

## **3. After an error, it's over**

```go
func aborted(ctx context.Context, db *sql.DB) error {
	return withTx(ctx, db, nil, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO accounts VALUES ('rahim', 5)`)
		fmt.Println("1:", err)
		_, err = tx.ExecContext(ctx, `UPDATE accounts SET balance = 5 WHERE name = 'karim'`)
		fmt.Println("2:", err)
		return nil // the errors are ignored
	})
}
```

```
1: ERROR: duplicate key value violates unique constraint "accounts_pkey" (SQLSTATE 23505)
2: ERROR: current transaction is aborted, commands ignored until end of transaction block (SQLSTATE 25P02)
aborted returned: commit unexpectedly resulted in rollback
```

After the first error, PostgreSQL refuses everything else, and even `Commit` turns into a rollback. So:

- **Return at the first error.** If you see `25P02` in a log, look for the error **before** it. That's the real one
- **Always check the error of `Commit`**
- If something is **expected** to exist already, don't provoke an error. `INSERT ... ON CONFLICT DO NOTHING` avoids it. (Savepoints can undo a part of a transaction, but you rarely need them)

## **4. What can others see?**

One transaction reads three times, while another one changes the value:

```go
func visible(ctx context.Context, db *sql.DB, level sql.IsolationLevel) error {
	balance := func(tx *sql.Tx) (n int) {
		if err := tx.QueryRowContext(ctx, `SELECT balance FROM accounts WHERE name = 'karim'`).Scan(&n); err != nil {
			fmt.Println(err)
		}
		return n
	}
	reader, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: level})
	if err != nil {
		return err
	}
	defer reader.Rollback()
	writer, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer writer.Rollback()

	fmt.Println(level)
	fmt.Println("  at the start:       ", balance(reader))
	if _, err := writer.ExecContext(ctx, `UPDATE accounts SET balance = balance + 1 WHERE name = 'karim'`); err != nil {
		return err
	}
	fmt.Println("  changed, no commit: ", balance(reader), "| the writer sees", balance(writer))
	if err := writer.Commit(); err != nil {
		return err
	}
	fmt.Println("  after the commit:   ", balance(reader))
	return nil
}
```

```
Read Committed
  at the start:        1000
  changed, no commit:  1000 | the writer sees 1001
  after the commit:    1001
Repeatable Read
  at the start:        1001
  changed, no commit:  1001 | the writer sees 1002
  after the commit:    1001
```

Nobody ever sees uncommitted changes. (PostgreSQL doesn't allow that at any level.) The difference is in the last line:

| Level                  | Each statement sees | For |
| ---------------------- | ------------------- | --- |
| **Read Committed** (the default) | Everything committed before **this statement** | Almost everything |
| **Repeatable Read**    | Everything committed before the transaction's **first statement** | Reports whose numbers must match |
| **Serializable**       | The same, plus a guarantee: the result is as if all transactions had run **one after another** | Complicated rules |

Notice that the reader didn't **wait** for the writer. In PostgreSQL, reading and writing don't block each other. Only two **writers** of the same row do.

## **5. The lost update, again**

"I use a transaction, so I'm safe." Are you?

```go
func withdraw(ctx context.Context, tx *sql.Tx, lock string) error {
	var balance int
	err := tx.QueryRowContext(ctx, `SELECT balance FROM accounts WHERE name = 'rahim' `+lock).Scan(&balance)
	if err != nil {
		return err
	}
	balance -= 10 // imagine a complicated calculation in Go
	_, err = tx.ExecContext(ctx, `UPDATE accounts SET balance = $1 WHERE name = 'rahim'`, balance)
	return err
}
```

50 goroutines each withdraw 10 with `withTx` and `lock = ""`. From 1000, 500 should be left:

```
map[ok:50]
rahim: 960
```

50 times "ok", but only 4 withdrawals counted. (Your number will vary.) Two transactions both read 1000, both write 990. **Read Committed doesn't prevent that,** and this is the most common misunderstanding about transactions.

### **Solution 1: calculate in SQL**

`UPDATE accounts SET balance = balance - 10`, as in Lesson 41. If the calculation fits into SQL, always choose this.

### **Solution 2: `FOR UPDATE`**

With `lock = "FOR UPDATE"`, the `SELECT` **locks the row** until the transaction ends. Everybody else who wants to change or lock it waits:

```
map[ok:50]
rahim: 500
```

It's a mutex for exactly one row, and it works across all your servers. It's the right choice when you have to read, decide in Go, and then write. The project uses it.

### **Solution 3: a stricter level, and retries**

With `&sql.TxOptions{Isolation: sql.LevelRepeatableRead}`, PostgreSQL notices the conflict and ends the later transaction:

```
map[ERROR: could not serialize access due to concurrent update (SQLSTATE 40001):47 ok:3]
rahim: 970
```

Now the result is **correct**: 3 successes, 30 withdrawn. But 47 customers got an error. `40001` means "nothing is wrong, just **try again**":

```go
func withRetry(ctx context.Context, db *sql.DB, opts *sql.TxOptions, fn func(*sql.Tx) error) error {
	const attempts = 10
	for i := 1; ; i++ {
		err := withTx(ctx, db, opts, fn)
		if err == nil || !canRetry(err) || i == attempts {
			return err
		}
		// wait a little longer each time, and never exactly the same time
		wait := time.Duration(i) * time.Duration(5+rand.IntN(10)) * time.Millisecond
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func canRetry(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) &&
		(pgErr.Code == "40001" || pgErr.Code == "40P01") // serialization failure, deadlock
}
```

```
map[ERROR: could not serialize access due to concurrent update (SQLSTATE 40001):1 ok:49]
rahim: 510
attempts: 315
```

It took 315 attempts for 50 withdrawals, and one customer still gave up after 10. When many want **the same row**, waiting in a queue (`FOR UPDATE`) is much better than bumping into each other. Retries are good when conflicts are **rare**.

Rules for retrying:

- **The whole transaction, from the beginning.** What it read before is out of date
- **Nothing except database work in `fn`.** It may run several times. An email or a payment inside would be sent several times, too

## **6. When every row is fine, but the result isn't**

A hospital's rule: at least one doctor must be on call. Anika and Babul both want to go home:

```go
func leave(ctx context.Context, tx *sql.Tx, name string, meet func()) error {
	var onCall int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM doctors WHERE on_call`).Scan(&onCall); err != nil {
		return err
	}
	meet() // only for the demonstration: both have counted before anyone writes
	if onCall < 2 {
		return errors.New("you're the last one")
	}
	_, err := tx.ExecContext(ctx, `UPDATE doctors SET on_call = false WHERE name = $1`, name)
	return err
}
```

Both count 2 at the same moment. Then both leave:

```
Repeatable Read → no error | on call: 0
Serializable    → ERROR: could not serialize access due to read/write dependencies
                  among transactions (SQLSTATE 40001) | on call: 1
```

Each changed only **their own** row, so there was no conflict to notice. This is called **write skew**. You'll meet it whenever a rule concerns **several** rows: "no two bookings at the same time", "at most 5 open orders per customer".

| Solution                                     | |
| -------------------------------------------- | --- |
| A constraint, if one can express the rule    | The best one, because nobody can go around it |
| Lock something they all share: `SELECT ... FROM customers WHERE id = $1 FOR UPDATE` | Simple and easy to understand |
| `LevelSerializable` with `withRetry`         | Works for every rule. **All** transactions involved must use it |

## **7. Deadlocks**

One transfer goes from Rahim to Karim, another from Karim to Rahim. Both lock their first row, and then want the other one:

```go
func deadlock(ctx context.Context, db *sql.DB) {
	var ready sync.WaitGroup
	ready.Add(2)
	move := func(from, to string) error {
		return withTx(ctx, db, nil, func(tx *sql.Tx) error {
			const q = `UPDATE accounts SET balance = balance + $2 WHERE name = $1`
			if _, err := tx.ExecContext(ctx, q, from, -10); err != nil {
				return err
			}
			ready.Done() // wait until both hold their first row
			ready.Wait()
			_, err := tx.ExecContext(ctx, q, to, 10)
			return err
		})
	}
	begin := time.Now()
	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Go(func() { errs[0] = move("rahim", "karim") })
	wg.Go(func() { errs[1] = move("karim", "rahim") })
	wg.Wait()
	fmt.Println(errors.Join(errs...), "| after", time.Since(begin).Round(100*time.Millisecond))
}
```

```
ERROR: deadlock detected (SQLSTATE 40P01) | after 1s
rahim: 1010 karim: 990 together: 2000
```

You know this from Lesson 33, but PostgreSQL is kinder than Go: after one second, it looks for a circle, ends **one** of the transactions, and the other one finishes. No money is lost.

`40P01` can be retried. But that second is expensive, because meanwhile all locks are held. The real solution is the same as in Lesson 33: **lock rows in the same order everywhere**, for example sorted by ID. The project shows how much that matters.

## **8. Keep them short**

While a transaction is open, it holds a connection and all its locks. So:

- **No HTTP calls inside,** no emails, no waiting for a user. Prepare everything before, or do it after the commit
- **Lock as late as possible,** and change only what's necessary
- A safety net against forgotten transactions: the setting `idle_in_transaction_session_timeout` (for example `10000` milliseconds, set like `statement_timeout` in Lesson 42)

**And the payment?** Money at a bank and rows in your database can't be in **one** transaction. The usual way: save the order as "waiting for payment" and commit; call the bank with an idempotency key; then save the result in a second transaction. If something breaks in between, a background job finds the waiting orders and asks the bank.

A single statement doesn't need a transaction. It's always all or nothing.

## **9. Practical project — `PlaceOrder` in PostgreSQL**

Remember the capstone's requirements: all or nothing, never sell too much, cancel only once, the same key gives the same order. There, one mutex protected everything. Now, any number of programs may run at the same time.

```
mkdir shop
```

**`shop/schema.sql`** — it deletes the tables first, so use the separate database

```sql
DROP TABLE IF EXISTS order_items, orders, products;

CREATE TABLE products (
    id    text    PRIMARY KEY,
    name  text    NOT NULL,
    price integer NOT NULL CHECK (price > 0),
    stock integer NOT NULL CHECK (stock >= 0)
);

CREATE TABLE orders (
    id         bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id    text        NOT NULL,
    status     text        NOT NULL DEFAULT 'new' CHECK (status IN ('new', 'shipped', 'cancelled')),
    total      bigint      NOT NULL DEFAULT 0,
    idem_key   text,                             -- NULL: sent without a key
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (user_id, idem_key)                   -- many NULLs are allowed
);

CREATE TABLE order_items (
    order_id   bigint  NOT NULL REFERENCES orders (id) ON DELETE CASCADE,
    product_id text    NOT NULL,                 -- no REFERENCES: products may be deleted
    name       text    NOT NULL,                 -- a copy, like the price
    price      integer NOT NULL,
    quantity   integer NOT NULL CHECK (quantity > 0),
    PRIMARY KEY (order_id, product_id)
);

INSERT INTO products VALUES
    ('LAP-1', 'Laptop', 74500, 10),
    ('MOU-1', 'Mouse',    850, 100);
```

**`shop/tx.go`**

```go
package main

import (
	"context"
	"database/sql"
	"errors"
	"math/rand/v2"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// withTx runs fn in a transaction: commit if it returns nil, otherwise undo.
func withTx(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // does nothing after a successful Commit
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// withRetry repeats the WHOLE transaction if PostgreSQL ended it because of
// another one. fn may run several times, so it must only touch the database.
func withRetry(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) error {
	const attempts = 5
	for i := 1; ; i++ {
		err := withTx(ctx, db, fn)
		if err == nil || !canRetry(err) || i == attempts {
			return err
		}
		wait := time.Duration(i) * time.Duration(5+rand.IntN(10)) * time.Millisecond
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func canRetry(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "40001" || pgErr.Code == "40P01")
}
```

**`shop/orders.go`**

```go
package main

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
)

type Line struct {
	ProductID string
	Quantity  int
}

type Item struct {
	Line
	Name  string
	Price int
}

type Order struct {
	ID     int64
	UserID string
	Status string
	Total  int
	Items  []Item
}

var (
	ErrNotFound  = errors.New("no such order")
	ErrStatus    = errors.New("only a new order can be cancelled")
	ErrKeyReused = errors.New("this key was used for a different order")
	ErrProduct   = errors.New("no such product")
	ErrStock     = errors.New("not enough in stock")
)

type Store struct{ db *sql.DB }

// querier is what *sql.DB and *sql.Tx have in common, so that loadOrder works
// inside and outside a transaction.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// PlaceOrder takes the stock and saves the order: everything or nothing.
// created is false if the same user has already used this key.
func (s *Store) PlaceOrder(ctx context.Context, userID, key string, lines []Line) (o Order, created bool, err error) {
	// Every transaction locks products in the same order: no deadlocks.
	lines = slices.SortedFunc(slices.Values(lines), func(a, b Line) int { return cmp.Compare(a.ProductID, b.ProductID) })

	err = withRetry(ctx, s.db, func(tx *sql.Tx) error {
		o, created = Order{}, false // this may be the second attempt

		// 1. Claim the key. If another request with the same key is still
		// running, this statement waits until that one has finished.
		var id int64
		err := tx.QueryRowContext(ctx, `
			INSERT INTO orders (user_id, idem_key) VALUES ($1, NULLIF($2, ''))
			ON CONFLICT (user_id, idem_key) DO NOTHING
			RETURNING id`, userID, key).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) { // the key exists already
			o, err = orderByKey(ctx, tx, userID, key, lines)
			return err
		}
		if err != nil {
			return err
		}

		// 2. Lock the products, then check every line.
		items, err := lockProducts(ctx, tx, lines)
		if err != nil {
			return err
		}

		// 3. Change everything.
		total := 0
		for _, it := range items {
			if _, err := tx.ExecContext(ctx,
				`UPDATE products SET stock = stock - $2 WHERE id = $1`, it.ProductID, it.Quantity); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO order_items (order_id, product_id, name, price, quantity)
				VALUES ($1, $2, $3, $4, $5)`, id, it.ProductID, it.Name, it.Price, it.Quantity); err != nil {
				return err
			}
			total += it.Price * it.Quantity
		}
		if _, err := tx.ExecContext(ctx, `UPDATE orders SET total = $2 WHERE id = $1`, id, total); err != nil {
			return err
		}
		created = true
		o, err = loadOrder(ctx, tx, id)
		return err
	})
	if err != nil {
		return Order{}, false, err
	}
	return o, created, nil
}

// lockProducts locks the rows until the transaction ends, like a mutex for
// exactly these products. lines must be sorted.
func lockProducts(ctx context.Context, tx *sql.Tx, lines []Line) ([]Item, error) {
	var items []Item
	var problems []error
	for _, line := range lines {
		it, stock := Item{Line: line}, 0
		err := tx.QueryRowContext(ctx,
			`SELECT name, price, stock FROM products WHERE id = $1 FOR UPDATE`, line.ProductID).
			Scan(&it.Name, &it.Price, &stock)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			problems = append(problems, fmt.Errorf("%w: %s", ErrProduct, line.ProductID))
		case err != nil:
			return nil, err
		case stock < line.Quantity:
			problems = append(problems, fmt.Errorf("%w: %s (only %d left)", ErrStock, line.ProductID, stock))
		}
		items = append(items, it)
	}
	return items, errors.Join(problems...) // nil if there are none
}

func orderByKey(ctx context.Context, tx *sql.Tx, userID, key string, lines []Line) (Order, error) {
	var id int64
	if err := tx.QueryRowContext(ctx,
		`SELECT id FROM orders WHERE user_id = $1 AND idem_key = $2`, userID, key).Scan(&id); err != nil {
		return Order{}, err
	}
	o, err := loadOrder(ctx, tx, id)
	if err != nil {
		return Order{}, err
	}
	same := slices.EqualFunc(o.Items, lines, func(it Item, l Line) bool { return it.Line == l })
	if !same {
		return Order{}, ErrKeyReused
	}
	return o, nil
}

func loadOrder(ctx context.Context, q querier, id int64) (Order, error) {
	o := Order{ID: id}
	err := q.QueryRowContext(ctx, `SELECT user_id, status, total FROM orders WHERE id = $1`, id).
		Scan(&o.UserID, &o.Status, &o.Total)
	if errors.Is(err, sql.ErrNoRows) {
		return Order{}, ErrNotFound
	}
	if err != nil {
		return Order{}, err
	}
	rows, err := q.QueryContext(ctx, `
		SELECT product_id, quantity, name, price FROM order_items
		WHERE order_id = $1 ORDER BY product_id COLLATE "C"`, id) // the same order as in Go
	if err != nil {
		return Order{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var it Item
		if err := rows.Scan(&it.ProductID, &it.Quantity, &it.Name, &it.Price); err != nil {
			return Order{}, err
		}
		o.Items = append(o.Items, it)
	}
	return o, rows.Err()
}

func (s *Store) Order(ctx context.Context, id int64) (Order, error) {
	return loadOrder(ctx, s.db, id)
}

// CancelOrder puts the items back into stock, but only once.
func (s *Store) CancelOrder(ctx context.Context, id int64) error {
	return withRetry(ctx, s.db, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`UPDATE orders SET status = 'cancelled' WHERE id = $1 AND status = 'new'`, id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		o, err := loadOrder(ctx, tx, id) // ErrNotFound if it doesn't exist
		if err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("%w, this one is %s", ErrStatus, o.Status)
		}
		for _, it := range o.Items { // sorted by product, as in PlaceOrder
			if _, err := tx.ExecContext(ctx,
				`UPDATE products SET stock = stock + $2 WHERE id = $1`, it.ProductID, it.Quantity); err != nil {
				return err
			}
		}
		return nil
	})
}
```

**`shop/main.go`**

```go
// Command shop places and cancels orders in PostgreSQL.
package main

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

//go:embed schema.sql
var schema string

var errUsage = errors.New(`usage: shop <command>

  setup                          create the tables again, with test data
  stock                          show all products
  buy USER KEY ID=QTY...         place an order (KEY may be "")
  show ORDER
  cancel ORDER
  rush N                         N customers buy a laptop and a mouse at once
  repeat N                       one order, sent N times at once with one key
  cancels ORDER N                cancel one order N times at once`)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx, os.Args[1:])
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	db, err := sql.Open("pgx", os.Getenv("DATABASE_URL"))
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(10)
	store := &Store{db: db}

	cmd, args := args[0], args[1:]
	switch {
	case cmd == "setup" && len(args) == 0:
		_, err := db.ExecContext(ctx, schema)
		return err
	case cmd == "stock" && len(args) == 0:
		return printStock(ctx, db)
	case cmd == "buy" && len(args) >= 3:
		lines, err := parseLines(args[2:])
		if err != nil {
			return err
		}
		o, created, err := store.PlaceOrder(ctx, args[0], args[1], lines)
		if err != nil {
			return err
		}
		fmt.Println("new order:", created)
		printOrder(o)
		return nil
	}

	numbers := make([]int, len(args))
	for i, text := range args {
		if numbers[i], err = strconv.Atoi(text); err != nil || numbers[i] < 1 {
			return errUsage
		}
	}
	switch {
	case cmd == "show" && len(numbers) == 1:
		o, err := store.Order(ctx, int64(numbers[0]))
		if err != nil {
			return err
		}
		printOrder(o)
		return nil
	case cmd == "cancel" && len(numbers) == 1:
		return store.CancelOrder(ctx, int64(numbers[0]))
	case cmd == "rush" && len(numbers) == 1:
		atOnce(numbers[0], func(i int) (string, error) {
			lines := []Line{{"LAP-1", 1}, {"MOU-1", 1}}
			if i%2 == 1 { // every second customer has them the other way round
				lines[0], lines[1] = lines[1], lines[0]
			}
			_, _, err := store.PlaceOrder(ctx, fmt.Sprint("user", i), "", lines)
			return "ordered", err
		})
		return printStock(ctx, db)
	case cmd == "repeat" && len(numbers) == 1:
		key := fmt.Sprint("key-", time.Now().UnixNano())
		atOnce(numbers[0], func(int) (string, error) {
			o, created, err := store.PlaceOrder(ctx, "rahim", key, []Line{{"MOU-1", 2}})
			return fmt.Sprintf("order %d, new: %t", o.ID, created), err
		})
		return printStock(ctx, db)
	case cmd == "cancels" && len(numbers) == 2:
		atOnce(numbers[1], func(int) (string, error) {
			return "cancelled", store.CancelOrder(ctx, int64(numbers[0]))
		})
		return printStock(ctx, db)
	}
	return errUsage
}

// parseLines reads LAP-1=2 MOU-1=1.
func parseLines(args []string) ([]Line, error) {
	var lines []Line
	seen := map[string]bool{}
	for _, arg := range args {
		id, text, _ := strings.Cut(arg, "=")
		n, err := strconv.Atoi(text)
		if err != nil || n < 1 || n > 100 || seen[id] {
			return nil, errUsage
		}
		seen[id] = true
		lines = append(lines, Line{id, n})
	}
	return lines, nil
}

// atOnce runs fn n times in parallel and counts the different results.
func atOnce(n int, fn func(i int) (string, error)) {
	results := map[string]int{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			text, err := fn(i)
			if err != nil {
				text = err.Error()
			}
			mu.Lock()
			defer mu.Unlock()
			results[text]++
		})
	}
	wg.Wait()
	for text, count := range results {
		fmt.Printf("%4d × %s\n", count, text)
	}
}

func printStock(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, `SELECT id, stock FROM products ORDER BY id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var stock int
		if err := rows.Scan(&id, &stock); err != nil {
			return err
		}
		fmt.Println(id, "in stock:", stock)
	}
	return rows.Err()
}

func printOrder(o Order) {
	fmt.Printf("order %d for %s (%s)\n", o.ID, o.UserID, o.Status)
	for _, it := range o.Items {
		fmt.Printf("  %d × %s at ৳%d\n", it.Quantity, it.Name, it.Price)
	}
	fmt.Printf("  total ৳%d\n", o.Total)
}
```

### **Run the project**

```
go mod tidy
go build -o bin/ ./shop
```

(Below, `shop` stands for `./bin/shop`.)

```
$ shop setup
$ shop buy rahim k1 MOU-1=3 LAP-1=2
new order: true
order 1 for rahim (new)
  2 × Laptop at ৳74500
  3 × Mouse at ৳850
  total ৳151550

$ shop buy rahim k1 LAP-1=2 MOU-1=3
new order: false
order 1 for rahim (new)
  ...

$ shop buy rahim k1 LAP-1=1
this key was used for a different order

$ shop buy karim k1 MOU-1=1
new order: true
order 4 for karim (new)
  1 × Mouse at ৳850
  total ৳850

$ shop buy karim "" LAP-1=99 NOPE=1 MOU-1=1
not enough in stock: LAP-1 (only 8 left)
no such product: NOPE

$ shop stock
LAP-1 in stock: 8
MOU-1 in stock: 96
```

**Why order 4 and not 2?** An `IDENTITY` number that has been handed out isn't taken back, not even by a rollback or by `ON CONFLICT DO NOTHING`. Otherwise, everybody would have to wait for everybody. So never expect numbers without gaps. If the law requires them for invoices, you need your own counter row and `FOR UPDATE`.

Now everything at once:

```
$ shop cancels 1 20
   1 × cancelled
  19 × only a new order can be cancelled, this one is cancelled
LAP-1 in stock: 10
MOU-1 in stock: 99

$ shop repeat 20
   1 × order 6, new: true
  19 × order 6, new: false
LAP-1 in stock: 10
MOU-1 in stock: 97

$ shop rush 50
  10 × ordered
  40 × not enough in stock: LAP-1 (only 0 left)
LAP-1 in stock: 0
MOU-1 in stock: 87
```

20 identical requests, one order. 50 customers, 10 laptops, 10 orders, and exactly 10 mice were taken: none for the 40 who got nothing.

### **Experiment: without the sorting**

Delete the line in `PlaceOrder` that sorts `lines` (and the import of `cmp`). In `rush`, half of the customers order laptop and mouse, and the others mouse and laptop. With enough stock (`UPDATE products SET stock = 1000` in `psql`), `rush 40` gave:

| Version                    | Orders placed | Time |
| -------------------------- | ------------- | --- |
| Sorted                     | **40**        | 1.4 s |
| Not sorted, no retries (`attempts = 1`) | 8, and 32 deadlocks | 14 s |
| Not sorted, with 5 attempts | **4**, the rest ran into the 30-second limit | 30 s |

Look at the last line. **Retrying made it worse:** each new attempt walked into the next deadlock. One line of sorting solves the problem that no amount of retrying could. Retries are for the rare case, never a replacement for a clean order of locks.

(The numbers vary. `podman logs learn-go-db` shows exactly which statements waited for each other.)

### **What did we practice?**

- **The key comes first.** `INSERT ... ON CONFLICT DO NOTHING` asks and claims in one step. If the same key is being used right now, the statement **waits** for the other transaction: if that one commits, we get its order, and if it fails, it's our turn
- **Lock, check, change.** `FOR UPDATE` plays the role of the mutex, but only for these products. Orders for other products don't wait
- **All problems are reported at once** with `errors.Join`, and returning the error undoes everything, including the claimed key. So the customer can try again with the same one
- **`o, created = Order{}, false`** at the start of the function: a second attempt must not see anything left from the first
- **`CancelOrder` checks and changes in one `UPDATE`.** With `AND status = 'new'`, only one of 20 can win. The second one waits for the row, looks at it **again**, and finds `cancelled`
- **`querier`** is a small interface that both `*sql.DB` and `*sql.Tx` satisfy. `loadOrder` works in both worlds
- **`COLLATE "C"`** makes PostgreSQL sort like Go, byte by byte. The two would otherwise disagree about `a` and `B`
- **`CHECK (stock >= 0)`** is still there. Our code should never reach it, and that's exactly what a last line of defence is for

## **10. Common mistakes**

| Mistake                                              | Fix |
| ---------------------------------------------------- | --- |
| No `defer tx.Rollback()`                             | Directly after `BeginTx`, or use `withTx` |
| Ignoring the error of `Commit`                       | Without a successful commit, nothing is saved |
| `db` instead of `tx` inside a transaction            | Only `tx`. Naming it `db` in helper functions hides the problem |
| "A transaction prevents lost updates"                | Calculate in SQL, `FOR UPDATE`, or a stricter level |
| Continuing after an error                            | Return. The transaction is dead (`25P02`) |
| Repeating only the last statement                    | The whole transaction |
| Emails or HTTP calls inside                          | After the commit |
| Rows locked in a random order                        | Sort by ID |
| Retries instead of a fixed order                     | First the order, then retries for the rest |
| `Serializable` in only one of two transactions       | In all that belong to the same rule |
| Using one `tx` in several goroutines                 | A transaction is one connection: one goroutine |
| `SELECT` first, then `INSERT` if it's missing        | `INSERT ... ON CONFLICT` |

## **11. Practice exercises**

### **Exercise 1 — A transfer without holes**

Improve `transfer`: unknown accounts, negative amounts and transfers to yourself are errors. Lock both accounts in a fixed order. Then let 100 goroutines make random transfers between 5 accounts. The sum must be the same at the end, with no deadlock.

### **Exercise 2 — Two terminals**

Open `psql` twice. Repeat Sections 4, 5 and 7 by hand with `BEGIN`, `UPDATE`, `SELECT ... FOR UPDATE` and `COMMIT`. When exactly does the second window wait? Also try `FOR UPDATE NOWAIT`.

### **Exercise 3 — Import, all or nothing**

Take Lesson 41's Exercise 4 (the CSV import), and put it into one transaction. If line 50 is wrong, nothing is imported. Measure 10,000 lines, once with and once without a transaction around them. Where does the difference come from?

### **Exercise 4 — A job queue**

Create a table `jobs (id, payload, done_at)`. Several workers each take the next open job:

```sql
SELECT id, payload FROM jobs WHERE done_at IS NULL
ORDER BY id LIMIT 1 FOR UPDATE SKIP LOCKED
```

What does `SKIP LOCKED` do, and what happens without it? Prove that 5 workers do 100 jobs exactly once each. What happens to a job when its worker crashes?

### **Exercise 5 — At most 3 open orders**

A customer may have at most 3 orders with the status `new`. Write it without any protection first, and break it with 20 parallel orders. Then fix it, once with a lock and once with `LevelSerializable`.

### **Exercise 6 — Find the bugs**

```go
func (s *Store) Checkout(ctx context.Context, userID string, cart map[string]int) error {
	tx, _ := s.db.Begin()
	for id, n := range cart {
		var stock int
		tx.QueryRow("SELECT stock FROM products WHERE id = $1", id).Scan(&stock)
		if stock < n {
			return ErrStock
		}
		_, err := s.db.Exec("UPDATE products SET stock = $1 WHERE id = $2", stock-n, id)
		if err != nil {
			tx.Rollback()
			return err
		}
	}
	if err := s.payment.Charge(userID, cart); err != nil {
		tx.Rollback()
		return err
	}
	tx.Exec("INSERT INTO orders (user_id) VALUES ($1)", userID)
	tx.Commit()
	return nil
}
```

There are at least eight. (Hint for one of them: in which order does `range` visit a map?)

### **Bonus — Go further**

1. **The outbox:** the order confirmation must be sent if, and only if, the order was committed. Write the email into a table `outbox` in the **same** transaction, and send it with Exercise 4's worker. Can it be sent twice?
2. **Optimistic locking:** give `products` a `version` column. `UPDATE ... SET version = version + 1 WHERE id = $1 AND version = $2` tells you whether somebody else was faster. Compare Lesson 36, Exercise 4
3. **Fewer round trips:** `PlaceOrder` sends several statements per product. Rewrite it so that the number of statements no longer depends on the number of products (`= ANY`, `unnest`). Does the lock order still hold?

## **Phase 6 progress**

**Database + SQL**

# **3/7**

- 41\. `database/sql` + PostgreSQL ✅
- 42\. Connection Pool, Context & Safety ✅
- 43\. Transactions ✅
- 44\. Migrations
- 45\. sqlc
- 46\. GORM
- 47\. Repository Layer + Phase 6 capstone

Next lesson — **Lesson 44: Migrations**: until now, `setup` deletes everything and starts again. With real customers, that's not an option. You'll change tables that are full of data, step by step, forwards and backwards, and without stopping the shop.
