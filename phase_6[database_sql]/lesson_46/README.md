# **Phase 6 — Database + SQL**

## **Lesson 46: GORM**

Phase 6

Lesson 46 of 47 (Phase 6: 6 of 7)

Intermediate · **Optional, an overview**

GORM is Go's best-known **ORM** (object-relational mapper): you work with structs and method calls, and it writes the SQL. You'll meet it in many companies and job descriptions, so you should be able to **read** it and know where it bites.

For your own new projects, this course recommends sqlc or `database/sql`. After this lesson, you can judge for yourself whether you agree.

If you know TypeORM or Sequelize, much will look familiar. One difference is important: in Go, a missing field and a field with the value `0` look the same. Several of GORM's surprises come from exactly that.

### **What you'll learn**

- Models, reading, writing, relations and transactions
- Making GORM show its SQL
- **Seven surprises**, each with the SQL behind it
- What `AutoMigrate` does, and what it does silently
- When GORM is a good choice
- **Project:** the shop in GORM, with every statement visible

### **Before you start**

```
podman start learn-go-db
podman exec learn-go-db createdb -U learn lesson46
export DATABASE_URL='postgres://learn:learn@localhost:5434/lesson46'
go get gorm.io/gorm@v1.31.1 gorm.io/driver/postgres@v1.6.0 github.com/jackc/pgx/v5@v5.8.0
```

(GORM's PostgreSQL driver uses pgx, which you already know.)

## **1. The basics**

A **model** is a struct. GORM guesses the names: `Product` belongs to the table `products`, `UserID` to the column `user_id`.

```go
type Product struct {
	ID          string  `gorm:"primaryKey"`
	Name        string  `gorm:"not null"`
	Price       int     `gorm:"not null;check:price > 0"`
	Stock       int     `gorm:"not null;check:stock >= 0"`
	Description *string // may be NULL
}
```

| GORM | SQL that it sends |
| ---- | --- |
| `db.Create(&p)` | `INSERT INTO "products" (...) VALUES (...)` |
| `db.First(&p, "id = ?", "LAP-1")` | `SELECT * FROM "products" WHERE id = 'LAP-1' ORDER BY "products"."id" LIMIT 1` |
| `db.Where("price < ?", 50000).Order("price").Limit(20).Find(&list)` | `SELECT * FROM "products" WHERE price < 50000 ORDER BY price LIMIT 20` |
| `db.Model(&Product{}).Where("id = ?", id).Update("stock", 5)` | `UPDATE "products" SET "stock"=5 WHERE id = 'LAP-1'` |
| `db.Where("id = ?", id).Delete(&Product{})` | `DELETE FROM "products" WHERE id = 'LAP-1'` |

**Errors are in a field,** because the calls are chained:

```go
err := db.First(&p, "id = ?", id).Error
if errors.Is(err, gorm.ErrRecordNotFound) {
	// ...
}
```

The compiler doesn't help if you forget `.Error`. And only `First`, `Take` and `Last` report "not found". `Find` finds nothing and is happy.

**Conditional filters** are where GORM is really pleasant. Compare this with Lesson 42's `buildSearch`:

```go
q := db.Order("price")
if maxPrice > 0 {
	q = q.Where("price <= ?", maxPrice)
}
err := q.Find(&list).Error
```

**One rule for everything that follows: look at the SQL.** In development, switch it on with `db.Debug()` or a logger. The project has one that you can switch on with `-sql`. Without it, you're guessing.

## **2. Seven surprises**

### **1. Zero isn't written**

The last item is sold, so the stock is 0:

```go
db.Model(&Product{ID: "LAP-1"}).Updates(Product{Price: 70000, Stock: 0})
```

```sql
UPDATE "products" SET "price"=70000 WHERE "id" = 'LAP-1'
```

The stock is missing! With a struct, `Updates` skips everything that is `0`, `""` or `false`. No error, and the shop goes on selling. The solution is to name the columns:

```go
db.Model(&Product{ID: "LAP-1"}).Select("price", "stock").Updates(Product{Price: 70000, Stock: 0})
db.Model(&Product{ID: "LAP-1"}).Updates(map[string]any{"price": 70000, "stock": 0})
```

The same happens with `db.Where(&Product{Name: "Laptop", Stock: 0})`: the condition for the stock disappears.

### **2. `default` replaces your zero**

```go
type Setting struct {
	ID     int64
	Name   string
	Limit  int  `gorm:"default:10"`
	Active bool `gorm:"default:true"`
}
db.Create(&Setting{Name: "x", Limit: 0, Active: false})
```

```sql
INSERT INTO "settings" ("name","limit","active") VALUES ('x',10,true) RETURNING "id"
```

You said "not active", and it's active. With `default`, use pointers (`*bool`), so that "not given" and `false` are different.

### **3. `Save` writes everything**

Two people open the same product. One sells a laptop, the other changes the price:

```go
a.Stock -= 1
db.Save(&a)
b.Price = 69000
db.Save(&b)
```

```sql
UPDATE "products" SET "name"='Laptop',"price"=70000,"stock"=9,"description"=NULL WHERE "id" = 'LAP-1'
UPDATE "products" SET "name"='Laptop',"price"=69000,"stock"=10,"description"=NULL WHERE "id" = 'LAP-1'
```

The stock is 10 again. `b` only wanted to change the price, but `Save` writes **all** columns with old values: the lost update from Lesson 43, built in. Change only single columns, and let the database calculate: `Update("stock", gorm.Expr("stock - ?", 1))`.

### **4. Relations are empty, or slow**

```go
type Order struct {
	ID    int64
	Items []OrderItem
}
db.Where("user_id = ?", "karim").Find(&orders) // orders[0].Items is nil: no error, no hint
```

Whoever then loads the items in a loop gets the N+1 problem: 3 orders, 4 statements; 100 orders, 101. The right way is `Preload`:

```go
db.Preload("Items").Where("user_id = ?", "karim").Find(&orders)
```

```sql
SELECT * FROM "orders" WHERE user_id = 'karim'
SELECT * FROM "order_items" WHERE "order_items"."order_id" IN (2,3,4)
```

Two statements, no matter how many orders: exactly what you wrote by hand in Lesson 45.

### **5. Conditions add up**

```go
base := db.Where("price > ?", 0)
base.Where("name = ?", "Laptop").Find(&list)
base.Where("name = ?", "Mouse").Find(&list)
```

```sql
... WHERE price > 0 AND name = 'Laptop'
... WHERE price > 0 AND name = 'Laptop' AND name = 'Mouse'
```

The second query finds nothing. `base` remembers what the first one added. And if two requests use the same `base`, it's a data race. If you want to use a beginning several times: `base := db.Where(...).Session(&gorm.Session{})`.

A relative of this bug: you fill the **same variable** twice. If `p` already contains the laptop, `db.First(&p, "id = ?", "MOU-1")` searches for `id = 'MOU-1' AND id = 'LAP-1'`. Always use a fresh variable.

### **6. Deleted isn't deleted**

Many examples begin with `gorm.Model`. It gives you `ID`, `CreatedAt`, `UpdatedAt` and also `DeletedAt`, and that changes what "delete" means:

```go
type User struct {
	gorm.Model
	Email string `gorm:"uniqueIndex"`
}
db.Delete(&u)
```

```sql
UPDATE "users" SET "deleted_at"='2026-12-28 21:53:51' WHERE "users"."id" = 1 AND "users"."deleted_at" IS NULL
```

GORM hides such rows from now on, but they're still there. If the customer wants to register again:

```
ERROR: duplicate key value violates unique constraint "idx_users_email" (SQLSTATE 23505)
```

And every query **outside** GORM still sees them. If somebody asks you to delete their data, this isn't enough. Write the fields you need yourself, and choose this behaviour only on purpose. (`Unscoped()` deletes for real.)

### **7. Text can become SQL**

`?` is as safe as `$1`. But some methods take **SQL**, although they look harmless:

```go
db.Find(&list, input)                // input = "1=1"
db.Find(&list, "id = ?", input)      // safe
```

```sql
SELECT * FROM "products" WHERE 1=1          -- everything!
SELECT * FROM "products" WHERE id = '1=1'   -- nothing
```

The same goes for `Order(input)`, `Select(input)`, `Group(input)` and `Table(input)`. As in Lesson 42: input from outside only through `?`, and sort orders from a fixed list.

### **What GORM does well**

Fair is fair. An update or delete without any condition is refused:

```go
db.Model(&Product{}).Update("price", 1)
```

```
WHERE conditions required
```

In plain SQL, all prices would now be 1.

## **3. `AutoMigrate`**

`db.AutoMigrate(&Product{})` creates the table from the struct, and changes it when the struct changes. It's great for a first try. Now somebody renames `Name` to `Title` and writes the struct without the `not null` tags:

```go
type Product struct {
	ID    string `gorm:"primaryKey"`
	Title string
	Price int64
}
```

```sql
ALTER TABLE "products" ADD "title" text
ALTER TABLE "products" ALTER COLUMN "price" DROP NOT NULL
```

- `name` still exists, with all the data, and `title` is **empty**. GORM can't know that it was meant as a new name
- **The protection of `price` is gone,** without an error or a warning
- There's no history, no "down", and nobody has seen this SQL before it ran. Locks and large tables (Lesson 44)? Not considered

So for a real project: **goose for the tables, GORM only for the queries.** The project does it like that: the tables come from an SQL file, and the structs only describe them.

## **4. Transactions, and SQL when you need it**

```go
err := db.Transaction(func(tx *gorm.DB) error {
	// use only tx in here
	return nil // commit; an error means rollback
})
```

It's your `withTx` from Lesson 43. The same rules apply, and so does the same trap: `db` instead of `tx` runs outside.

For reports and anything complicated, there's plain SQL:

```go
var report []struct {
	UserID string
	N      int
}
err := db.Raw(`SELECT user_id, count(*) AS n FROM orders GROUP BY user_id`).Scan(&report).Error
```

**A newer style** exists since version 1.30. The type is a parameter, the context is required, and errors are returned normally:

```go
p, err := gorm.G[Product](db).Where("id = ?", "LAP-1").First(ctx)
```

If you start something new with GORM, prefer it. Most existing code uses the classic style.

## **5. When GORM?**

| | `database/sql` | sqlc | GORM |
| --- | --- | --- | --- |
| Simple create, read, update, delete | Much typing | Little | **Very little** |
| Many optional filters | By hand | Awkward | **Pleasant** |
| Complicated queries | ✅ | ✅ | Plain SQL anyway |
| Finds a wrong column name | When it runs | **When generating** | When it runs |
| You see the SQL | ✅ | ✅ | Only in the log |
| Surprises | Few | Few | See Section 2 |
| Reading 10,000 small rows | 6.5 ms | The same | 13.4 ms |

(Speed is rarely the reason for or against it. A missing index costs a thousand times more.)

**Reasons for GORM:** the project already uses it. Or it's an internal tool with many simple tables and little traffic.

**Reasons against it:** money, stock, many users at the same time. There you have to know exactly which SQL is running, and then you may as well write it.

**In an existing GORM project:** don't rewrite everything. Switch on the SQL log, look for the seven surprises, and write the difficult queries with `Raw`.

## **6. Practical project — The shop in GORM**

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
    total      bigint      NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE order_items (
    order_id   bigint  NOT NULL REFERENCES orders (id) ON DELETE CASCADE,
    product_id text    NOT NULL,
    name       text    NOT NULL,
    price      integer NOT NULL,
    quantity   integer NOT NULL CHECK (quantity > 0),
    PRIMARY KEY (order_id, product_id)
);

INSERT INTO products VALUES
    ('LAP-1', 'Laptop', 74500, 10),
    ('MOU-1', 'Mouse',    850, 100);
```

**`shop/store.go`**

```go
package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// GORM finds the tables by name: Product → products, UserID → user_id.
type Product struct {
	ID    string `gorm:"primaryKey"`
	Name  string
	Price int
	Stock int
}

type Order struct {
	ID        int64
	UserID    string
	Total     int64
	CreatedAt time.Time
	Items     []OrderItem // no column: a relation, through OrderItem.OrderID
}

type OrderItem struct {
	OrderID   int64  `gorm:"primaryKey"`
	ProductID string `gorm:"primaryKey"`
	Name      string
	Price     int
	Quantity  int
}

var (
	ErrNotFound = errors.New("not found")
	ErrStock    = errors.New("not enough in stock")
)

type Store struct{ db *gorm.DB }

func (s *Store) Products(ctx context.Context, maxPrice int) ([]Product, error) {
	q := s.db.WithContext(ctx).Order("price, id").Limit(20)
	if maxPrice > 0 { // here GORM is really pleasant
		q = q.Where("price <= ?", maxPrice)
	}
	var list []Product
	err := q.Find(&list).Error
	return list, err
}

func (s *Store) SetStock(ctx context.Context, id string, stock int) error {
	res := s.db.WithContext(ctx).Model(&Product{}).Where("id = ?", id).
		Update("stock", stock) // one named column, so 0 is written, too
	if res.Error == nil && res.RowsAffected == 0 {
		return ErrNotFound
	}
	return res.Error
}

func (s *Store) PlaceOrder(ctx context.Context, userID string, cart map[string]int) (Order, error) {
	order := Order{UserID: userID}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var products []Product
		// FOR UPDATE, in a fixed order (Lesson 43)
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id IN ?", slices.Collect(maps.Keys(cart))).
			Order("id").
			Find(&products).Error
		if err != nil {
			return err
		}
		if len(products) != len(cart) {
			return fmt.Errorf("a product: %w", ErrNotFound)
		}
		for _, p := range products {
			n := cart[p.ID]
			if p.Stock < n {
				return fmt.Errorf("%w: %s (only %d left)", ErrStock, p.ID, p.Stock)
			}
			err := tx.Model(&Product{}).Where("id = ?", p.ID).
				Update("stock", gorm.Expr("stock - ?", n)).Error
			if err != nil {
				return err
			}
			order.Total += int64(p.Price) * int64(n)
			order.Items = append(order.Items, OrderItem{ProductID: p.ID, Name: p.Name, Price: p.Price, Quantity: n})
		}
		return tx.Create(&order).Error // the order and all its items
	})
	return order, err
}

func (s *Store) Orders(ctx context.Context, userID string) ([]Order, error) {
	var orders []Order
	err := s.db.WithContext(ctx).
		Preload("Items"). // without it, Items would silently be empty
		Where("user_id = ?", userID).
		Order("id DESC").Limit(20).
		Find(&orders).Error
	return orders, err
}
```

**`shop/main.go`**

```go
// Command shop is a small shop with GORM. With -sql, it shows every statement.
package main

import (
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

//go:embed schema.sql
var schema string

var errUsage = errors.New(`usage: shop [-sql] <command>

  setup               create the tables again, with test data
  products [MAX]      all products, or only up to this price
  stock ID N          set the stock
  buy USER ID=QTY...
  orders USER
  rush N              N customers buy one laptop each`)

func main() {
	if err := run(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// sqlPrinter implements GORM's logger interface and prints every statement.
type sqlPrinter struct{ on bool }

func (p sqlPrinter) LogMode(logger.LogLevel) logger.Interface { return p }
func (p sqlPrinter) Info(context.Context, string, ...any)     {}
func (p sqlPrinter) Warn(context.Context, string, ...any)     {}
func (p sqlPrinter) Error(context.Context, string, ...any)    {}
func (p sqlPrinter) Trace(_ context.Context, _ time.Time, fc func() (string, int64), _ error) {
	if p.on {
		sql, rows := fc()
		fmt.Printf("    %s  [%d]\n", sql, rows)
	}
}

func run(ctx context.Context) error {
	showSQL := flag.Bool("sql", false, "show every SQL statement")
	flag.Parse()
	if flag.NArg() == 0 {
		return errUsage
	}
	db, err := gorm.Open(postgres.Open(os.Getenv("DATABASE_URL")), &gorm.Config{
		Logger: sqlPrinter{on: *showSQL},
	})
	if err != nil {
		return err
	}
	pool, err := db.DB() // the *sql.DB underneath: everything from Lesson 42 applies
	if err != nil {
		return err
	}
	defer pool.Close()
	pool.SetMaxOpenConns(10)
	pool.SetMaxIdleConns(10)
	store := &Store{db: db}

	cmd, args := flag.Arg(0), flag.Args()[1:]
	switch {
	case cmd == "setup" && len(args) == 0:
		_, err := pool.ExecContext(ctx, schema)
		return err
	case cmd == "products" && len(args) <= 1:
		maxPrice := 0
		if len(args) == 1 {
			if maxPrice, err = strconv.Atoi(args[0]); err != nil {
				return errUsage
			}
		}
		list, err := store.Products(ctx, maxPrice)
		if err != nil {
			return err
		}
		for _, p := range list {
			fmt.Printf("%s %s ৳%d, %d in stock\n", p.ID, p.Name, p.Price, p.Stock)
		}
		return nil
	case cmd == "stock" && len(args) == 2:
		n, err := strconv.Atoi(args[1])
		if err != nil {
			return errUsage
		}
		return store.SetStock(ctx, args[0], n)
	case cmd == "buy" && len(args) >= 2:
		cart := map[string]int{}
		for _, arg := range args[1:] {
			id, text, _ := strings.Cut(arg, "=")
			n, err := strconv.Atoi(text)
			if err != nil || n < 1 {
				return errUsage
			}
			cart[id] += n
		}
		o, err := store.PlaceOrder(ctx, args[0], cart)
		if err != nil {
			return err
		}
		fmt.Printf("order %d, total ৳%d\n", o.ID, o.Total)
		return nil
	case cmd == "orders" && len(args) == 1:
		orders, err := store.Orders(ctx, args[0])
		if err != nil {
			return err
		}
		for _, o := range orders {
			fmt.Printf("order %d, ৳%d\n", o.ID, o.Total)
			for _, it := range o.Items {
				fmt.Printf("  %d × %s at ৳%d\n", it.Quantity, it.Name, it.Price)
			}
		}
		return nil
	case cmd == "rush" && len(args) == 1:
		n, err := strconv.Atoi(args[0])
		if err != nil || n < 1 {
			return errUsage
		}
		return rush(ctx, store, n)
	}
	return errUsage
}

func rush(ctx context.Context, store *Store, n int) error {
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			_, errs[i] = store.PlaceOrder(ctx, fmt.Sprint("user", i), map[string]int{"LAP-1": 1, "MOU-1": 1})
		})
	}
	wg.Wait()
	ordered, soldOut := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			ordered++
		case errors.Is(err, ErrStock):
			soldOut++
		default:
			return err
		}
	}
	fmt.Printf("%d ordered, %d were too late\n", ordered, soldOut)
	return nil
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

$ shop -sql products 1000
    SELECT * FROM "products" WHERE price <= 1000 ORDER BY price, id LIMIT 20  [1]
MOU-1 Mouse ৳850, 100 in stock

$ shop -sql buy rahim LAP-1=1 MOU-1=2
    SELECT * FROM "products" WHERE id IN ('LAP-1','MOU-1') ORDER BY id FOR UPDATE  [2]
    UPDATE "products" SET "stock"=stock - 1 WHERE id = 'LAP-1'  [1]
    UPDATE "products" SET "stock"=stock - 2 WHERE id = 'MOU-1'  [1]
    INSERT INTO "order_items" (...) VALUES (1,'LAP-1',...),(1,'MOU-1',...) ON CONFLICT ("order_id","product_id") DO UPDATE SET "order_id"="excluded"."order_id"  [2]
    INSERT INTO "orders" ("user_id","total","created_at") VALUES ('rahim',76200,'...') RETURNING "id"  [1]
order 1, total ৳76200

$ shop -sql orders rahim
    SELECT * FROM "order_items" WHERE "order_items"."order_id" = 1  [2]
    SELECT * FROM "orders" WHERE user_id = 'rahim' ORDER BY id DESC LIMIT 20  [1]
order 1, ৳76200
  1 × Laptop at ৳74500
  2 × Mouse at ৳850

$ shop buy rahim LAP-1=99
not enough in stock: LAP-1 (only 9 left)

$ shop -sql stock MOU-1 0
    UPDATE "products" SET "stock"=0 WHERE id = 'MOU-1'  [1]

$ shop stock MOU-1 50
$ shop rush 50
9 ordered, 41 were too late
```

(The items appear **before** their order, because GORM logs a statement when it's completely finished, and the order waits for its items. The number in brackets is the number of rows.)

### **What did we practice?**

- **`Create(&order)` saves the order and all its items** and fills in the new ID everywhere. That's the comfortable side of GORM
- **But look at its SQL:** where did `ON CONFLICT ... DO UPDATE` come from? GORM adds it for relations, without asking. You'd never know without `-sql`
- **`PlaceOrder` isn't shorter than with sqlc.** Locks, the order of locks, checks and the calculation in SQL still have to be right. An ORM saves typing, not thinking
- **`SetStock` uses `Update` with a column name.** With `Updates(Product{Stock: 0})`, surprise number 1 would strike
- **`RowsAffected` has to be checked,** as always
- **`db.DB()`** gives you the `*sql.DB`. The pool needs the same settings as in Lesson 42

## **7. Common mistakes**

| Mistake                                       | Fix |
| --------------------------------------------- | --- |
| Forgetting `.Error`                           | Check it after every chain |
| `Updates` with a struct that contains zeros   | `Select(...)` or a map |
| `Save` for a small change                     | `Update` for single columns |
| Reading relations without `Preload`           | `Preload`, and look at the number of statements |
| `gorm.Model` out of habit                     | Your own fields. Soft delete only on purpose |
| `AutoMigrate` in production                   | goose |
| `Find` and waiting for "not found"            | `First` or `Take`, or check the length |
| `db.First(&u, input)`                         | `db.First(&u, "id = ?", input)` |
| Never looking at the SQL                      | Switch on the log in development |

## **8. Practice exercises**

### **Exercise 1 — Predict the SQL**

Write down the SQL first, then check with `db.Debug()`:

```go
db.Where("price > ?", 100).Or("stock = ?", 0).Where("name <> ?", "").Find(&list)
db.Model(&Product{}).Where("stock = 0").Count(&n)
db.Select("name").Find(&list)
db.Where(map[string]any{"stock": 0}).Find(&list)
```

### **Exercise 2 — Cancel an order**

Give `orders` a `status`, and write `CancelOrder` in GORM. Only one of 20 parallel attempts may succeed. Which condition belongs into the `UPDATE`?

### **Exercise 3 — See the surprises**

Reproduce numbers 1, 3 and 4 with the project's tables, and look at the SQL. Then fix each one.

### **Exercise 4 — Compare**

Put the `PlaceOrder` of Lessons 43 (`database/sql`), 45 (sqlc) and 46 (GORM) next to each other. Count the lines, and note for each: which mistakes would the compiler or the tool find? Which one would you like to correct at 3 o'clock in the morning?

### **Exercise 5 — Find the problems**

```go
type Account struct {
	gorm.Model
	Owner   string
	Balance int
	Blocked bool `gorm:"default:true"`
}

func Withdraw(db *gorm.DB, id string, amount int) error {
	var a Account
	db.First(&a, id)
	if a.Balance < amount {
		return errors.New("not enough money")
	}
	a.Balance -= amount
	db.Save(&a)
	return nil
}

func Unblock(db *gorm.DB, a Account) {
	db.Model(&a).Updates(Account{Blocked: false})
}
```

There are at least six.

### **Bonus — A test for the number of statements**

Extend `sqlPrinter` so that it **counts** the statements. Create 20 orders and make sure that `Orders` needs exactly 2, not 21. That's a good test for any project with an ORM.

## **Phase 6 progress**

**Database + SQL**

# **6/7**

- 41\. `database/sql` + PostgreSQL ✅
- 42\. Connection Pool, Context & Safety ✅
- 43\. Transactions ✅
- 44\. Migrations ✅
- 45\. sqlc ✅
- 46\. GORM ✅
- 47\. Repository Layer + Phase 6 capstone

Next lesson — **Lesson 47: Repository Layer + Phase 6 capstone**: everything comes together. The shop API from Phase 5 gets PostgreSQL, with migrations, transactions, paging and filters. And `go run ./check` from Lesson 40 will show whether it still keeps all its promises.
