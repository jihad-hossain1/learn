# Lesson 9.4: Covering Indexes & Index-Only Scans

> **Level:** Advanced · **Time:** about 75 minutes · **Needs:** Lessons 9.1 and 9.2 (with `lab.orders_bench`)

## What you'll learn

1. Where an index lookup spends its time: 5 pages in the index, then **1,829 in the table**
2. **Index-only scans**: the same report from 1,834 pages to **14**, and 3.6 times faster
3. **`INCLUDE`**: extra columns in an index that aren't part of its key, and what that means for searching, sorting and `UNIQUE`
4. The price: the covering index is **39 MB instead of 7 MB**, and why
5. The **visibility map** and `Heap Fetches`: why an index-only scan still visits the table, and depends on `VACUUM`
6. A single updated row that costs its **neighbours** a table visit, even after a `VACUUM`
7. Why `stock` doesn't belong in an index: updates **5 times slower**
8. When a covering index isn't worth it

> 🔄 This lesson uses `lab.orders_bench` as Lesson 9.2 left it (indexes on `id`, `(customer_id, placed_at DESC)` and `placed_at DESC`), and creates a second table with 1,000,000 order items. Everything in `lab` from Section 9 can go at the end.

> 🧪 No migration. All outputs come from PostgreSQL 18.7 with default settings, from the second run of a query unless noted. Your times will differ; page counts should be very close.

---

## 0. Setup: a million order items

```sql
SELECT setseed(0.42);

CREATE TABLE lab.items_bench (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    order_id   bigint        NOT NULL,
    product_id bigint        NOT NULL,
    quantity   int           NOT NULL,
    unit_price numeric(12,2) NOT NULL,
    note       text          NOT NULL
);
INSERT INTO lab.items_bench (order_id, product_id, quantity, unit_price, note)
SELECT 1 + g / 3,
       1 + floor(random() * 500)::bigint,
       1 + floor(random() * 3)::int,
       round((5 + random() * 95)::numeric, 2),
       'Packed at Dhaka warehouse'
FROM   generate_series(1, 1000000) AS g;

CREATE INDEX items_bench_product_idx ON lab.items_bench (product_id);
VACUUM ANALYZE lab.items_bench;
```

500 products with about 2,000 sales each, in the order in which they were sold. This takes a few seconds.

---

## 1. The ShopNest problem

The seller dashboard shows units and revenue for each product:

```sql
EXPLAIN (ANALYZE)
SELECT sum(quantity) AS units, sum(quantity * unit_price) AS revenue
FROM   lab.items_bench
WHERE  product_id = 42;
```

```
 Aggregate  (cost=5203.34..5203.35 rows=1 width=40) (actual time=1.117..1.118 rows=1.00 loops=1)
   Buffers: shared hit=1834
   ->  Bitmap Heap Scan on items_bench  (cost=23.92..5183.35 rows=1999 width=10) (actual time=0.237..0.812 rows=1995.00 loops=1)
         Recheck Cond: (product_id = 42)
         Heap Blocks: exact=1829
         Buffers: shared hit=1834
         ->  Bitmap Index Scan on items_bench_product_idx  (cost=0.00..23.42 rows=1999 width=0) (actual time=0.104..0.104 rows=1995.00 loops=1)
               Index Cond: (product_id = 42)
               Index Searches: 1
               Buffers: shared hit=5
 Execution Time: 1.133 ms
```

The index does its job: 1,995 sales found in **5 pages**. But `quantity` and `unit_price` are in the table, and the sales of one product are scattered over it: **1,829 more pages**, for two small numbers from each row.

1.1 ms is fine while everything is in memory. When it isn't, that's up to 1,829 random reads. Even from a fast SSD with 0.1 ms per read, that's about 0.2 seconds for one product on a dashboard that shows twenty.

---

## 2. The index-only scan

If the query needs **only columns that are in the index**, PostgreSQL can skip the table. Count the sales instead:

```sql
EXPLAIN (ANALYZE) SELECT count(*) FROM lab.items_bench WHERE product_id = 42;
```

```
 Aggregate  (cost=48.30..48.31 rows=1 width=8) (actual time=0.141..0.141 rows=1.00 loops=1)
   Buffers: shared hit=6
   ->  Index Only Scan using items_bench_product_idx on items_bench  (cost=0.42..43.32 rows=1994 width=0) (actual time=0.004..0.079 rows=1995.00 loops=1)
         Index Cond: (product_id = 42)
         Heap Fetches: 0
         Index Searches: 1
         Buffers: shared hit=6
 Execution Time: 0.147 ms
```

**`Index Only Scan`**, 6 pages. `count(*)` needs no column at all, and the condition is on the indexed one. (Section 4 explains `Heap Fetches`.)

Even a `count(*)` of the whole table can use it. PostgreSQL reads the smallest index that contains every row: here 875 pages of `items_bench_product_idx`, instead of the table's 11,364.

### 2.1 `INCLUDE`

The dashboard also needs `quantity` and `unit_price`. **`INCLUDE`** adds columns to the index's entries without making them part of the key:

```sql
CREATE INDEX items_bench_product_cover_idx
    ON lab.items_bench (product_id) INCLUDE (quantity, unit_price);

EXPLAIN (ANALYZE)
SELECT sum(quantity) AS units, sum(quantity * unit_price) AS revenue
FROM   lab.items_bench
WHERE  product_id = 42;
```

```
 Aggregate  (cost=95.40..95.41 rows=1 width=40) (actual time=0.378..0.378 rows=1.00 loops=1)
   Buffers: shared hit=14
   ->  Index Only Scan using items_bench_product_cover_idx on items_bench  (cost=0.42..75.41 rows=1999 width=10) (actual time=0.006..0.137 rows=1995.00 loops=1)
         Index Cond: (product_id = 42)
         Heap Fetches: 0
         Index Searches: 1
         Buffers: shared hit=14
 Execution Time: 0.385 ms
```

**1,834 pages → 14.** An index that contains everything a query needs is called a **covering index**. It's always covering *for a query*, not in itself.

In memory, that's 2.9 times faster in this run. For random products with `pgbench` (5 seconds each):

| Concurrent users | Index on `product_id` | Covering index |
|---:|---:|---:|
| 1 | 1.35 ms, 740 requests/s | **0.38 ms**, 2,670 requests/s |
| 20 | 4.5 ms, 4,480 requests/s | **1.5 ms**, 13,290 requests/s |

The pages went down by a factor of 130, the time by about 3.5. Reading a page from the cache is cheap, and calculating the sums takes the same time in both. The factor of 130 shows when the pages have to come from a disk.

### 2.2 All columns, or none

One missing column is enough to lose it. Add an index for the "My Orders" page, which shows date, status and total:

```sql
CREATE INDEX orders_bench_cust_covering_idx
    ON lab.orders_bench (customer_id, placed_at DESC) INCLUDE (status, total_amount);

EXPLAIN (ANALYZE)
SELECT placed_at, status, total_amount
FROM   lab.orders_bench
WHERE  customer_id = 42
ORDER  BY placed_at DESC;

EXPLAIN (ANALYZE)
SELECT id, placed_at, status, total_amount
FROM   lab.orders_bench
WHERE  customer_id = 42
ORDER  BY placed_at DESC;
```

```
 Index Only Scan using orders_bench_cust_covering_idx on orders_bench  (cost=0.42..4.59 rows=10 width=23) (actual time=0.003..0.004 rows=10.00 loops=1)
   Index Cond: (customer_id = 42)
   Heap Fetches: 0
   Index Searches: 1
   Buffers: shared hit=4
 Execution Time: 0.008 ms

 Sort  (cost=42.54..42.57 rows=10 width=31) (actual time=0.011..0.012 rows=10.00 loops=1)
   Sort Key: placed_at DESC
   Sort Method: quicksort  Memory: 25kB
   Buffers: shared hit=13
   ->  Bitmap Heap Scan on orders_bench  (cost=4.50..42.38 rows=10 width=31) (actual time=0.006..0.009 rows=10.00 loops=1)
         ...
         Heap Blocks: exact=10
 Execution Time: 0.017 ms
```

The second query also wants `id`, for the link to the order. It isn't in the index, so all ten rows come from the table, and the index-only scan is gone. **`SELECT *` never gets one** from an index like this. This is also why such indexes break quietly: a developer adds a column to the query, the result is correct, and only the plan changes.

> 💡 An index on an **expression** has a surprise here: `SELECT lower(email) … WHERE lower(email) = '…'` isn't index-only with an index on `lower(email)`. The planner wants the column `email` itself, although it has the result. `(lower(email)) INCLUDE (email)` makes it work.

---

## 3. What `INCLUDE` does, and doesn't

Why not simply `(product_id, quantity, unit_price)`? That's covering as well. The differences:

| | Key column | `INCLUDE` column |
|---|---|---|
| Find entries (`Index Cond`) | Yes | No |
| Check while scanning (`Filter`) | Yes | Yes, without visiting the table |
| Sort (`ORDER BY`) | Yes | No |
| Counts for `UNIQUE` | Yes | **No** |
| Type | Needs an order: `point` fails with `no default operator class for access method "btree"` | Any |

### 3.1 The case that needs it: `UNIQUE`

The API looks up products by SKU, and shows name and price. SKUs are unique:

```sql
CREATE TABLE lab.stock_bench (
    id    bigint PRIMARY KEY,
    sku   text          NOT NULL,
    name  text          NOT NULL,
    price numeric(12,2) NOT NULL,
    stock int           NOT NULL
) WITH (fillfactor = 45);
INSERT INTO lab.stock_bench
SELECT g, 'SKU-' || g, 'Product ' || g, 10, 100 FROM generate_series(1, 20000) AS g;

CREATE UNIQUE INDEX stock_bench_sku_uidx ON lab.stock_bench (sku) INCLUDE (name, price);
VACUUM ANALYZE lab.stock_bench;

EXPLAIN (ANALYZE) SELECT name, price FROM lab.stock_bench WHERE sku = 'SKU-777';
INSERT INTO lab.stock_bench VALUES (99999, 'SKU-777', 'Another product', 5, 1);
```

```
 Index Only Scan using stock_bench_sku_uidx on stock_bench  (cost=0.29..4.30 rows=1 width=18) (actual time=0.005..0.005 rows=1.00 loops=1)
   Index Cond: (sku = 'SKU-777'::text)
   Heap Fetches: 0
   Index Searches: 1
   Buffers: shared hit=3
 Execution Time: 0.009 ms

ERROR:  duplicate key value violates unique constraint "stock_bench_sku_uidx"
DETAIL:  Key (sku)=(SKU-777) already exists.
```

One index for the rule and the query. `UNIQUE (sku, name, price)` would have accepted the second product: another name makes another key. It works in a constraint too: `UNIQUE (sku) INCLUDE (name, price)`, and in a `PRIMARY KEY`. (`fillfactor = 45` leaves free space on each page, for section 5.)

### 3.2 It isn't smaller

You'll often read that `INCLUDE` makes a smaller, flatter index than extra key columns, because included columns are stored only in the leaf pages. The second part is true. The first, on the million items:

| Index | Size | Levels | Pages above the leaves |
|---|---:|---:|---:|
| `(product_id)` | **7 MB** | | |
| `(product_id) INCLUDE (quantity, unit_price)` | 39 MB | 3 | 26 |
| `(product_id, quantity, unit_price)` | 39 MB | 3 | 33 |

Seven pages of almost 5,000. Choose `INCLUDE` for `UNIQUE`, for types without an order, and to tell the reader that these columns are only along for the ride. Not for the size.

### 3.3 It's much larger than the plain index

From 7 MB to 39 MB is more than the two columns need. The plain index stores each of the 500 product IDs once per group of rows, followed by a list of addresses (deduplication, Lesson 9.1). **An index with `INCLUDE` columns can't do that**: every row gets its own full entry. The index on "My Orders" grew less, from 6 MB to 10 MB, since its keys were all different to begin with.

So a covering index costs most where the plain one is most compact: on columns with few distinct values.

Large columns don't belong there at all: adding a `text` column with 12,800 characters failed with `index row requires 12816 bytes, maximum size is 8191`.

GiST indexes support `INCLUDE` as well. Hash and GIN don't.

---

## 4. The visibility map

### 4.1 Why the index isn't enough

An index entry doesn't say whether its row is **visible** to your transaction. The row may have been deleted, or inserted by a transaction that hasn't committed. That information is in the table (Lesson 11.1). So does PostgreSQL have to visit the table after all?

It keeps a small summary: the **visibility map**, with a bit for each page of the table that says "every row on this page is visible to everyone". Before an index-only scan uses an entry, it checks the bit:

- **Set**: use the entry, skip the table.
- **Not set**: fetch the row from the table and check. That's a **`Heap Fetch`**.

The map is tiny: one 8 kB page covers 32,672 table pages, 255 MB. It's the one extra page in the `Buffers` of the plans above.

**`VACUUM` sets the bits. Any change to a page clears its bit.**

### 4.2 A table that was never vacuumed

```sql
CREATE TABLE lab.fresh_bench (LIKE lab.orders_bench) WITH (autovacuum_enabled = off);
INSERT INTO lab.fresh_bench SELECT * FROM lab.orders_bench ORDER BY id;
CREATE INDEX fresh_bench_cover_idx
    ON lab.fresh_bench (customer_id, placed_at DESC) INCLUDE (status, total_amount);
ANALYZE lab.fresh_bench;

SELECT relpages, relallvisible FROM pg_class WHERE oid = 'lab.fresh_bench'::regclass;

EXPLAIN SELECT sum(total_amount) FROM lab.fresh_bench WHERE customer_id BETWEEN 1 AND 200;
VACUUM lab.fresh_bench;
EXPLAIN SELECT sum(total_amount) FROM lab.fresh_bench WHERE customer_id BETWEEN 1 AND 200;
```

```
 relpages | relallvisible
----------+---------------
     1783 |             0

 Aggregate  (cost=1984.79..1984.80 rows=1 width=32)
   ->  Bitmap Heap Scan on fresh_bench  (cost=77.58..1979.62 rows=2064 width=6)
         Recheck Cond: ((customer_id >= 1) AND (customer_id <= 200))
         ->  Bitmap Index Scan on fresh_bench_cover_idx  (cost=0.00..77.06 rows=2064 width=0)
               Index Cond: ((customer_id >= 1) AND (customer_id <= 200))

 Aggregate  (cost=102.86..102.87 rows=1 width=32)
   ->  Index Only Scan using fresh_bench_cover_idx on fresh_bench  (cost=0.42..97.70 rows=2064 width=6)
         Index Cond: ((customer_id >= 1) AND (customer_id <= 200))
```

The same index, the same rows. Before the `VACUUM`, no page was marked (`relallvisible = 0`), and the planner knew that an index-only scan would have to visit the table for every row, so it didn't use one. If you create a covering index and nothing happens, check `relallvisible` first.

Autovacuum does this for you, on a table that's only inserted into, after about 20 % new rows. After a large import, or for a benchmark, run `VACUUM ANALYZE` yourself.

### 4.3 Updates bring the fetches back

Update one item in a thousand, without even changing a value:

```sql
UPDATE lab.items_bench SET quantity = quantity WHERE id % 1000 = 0;

EXPLAIN (ANALYZE)
SELECT sum(quantity) AS units, sum(quantity * unit_price) AS revenue
FROM   lab.items_bench
WHERE  product_id = 42;
```

The first run:

```
   ->  Index Only Scan using items_bench_product_cover_idx on items_bench  (cost=0.42..83.35 rows=1996 width=10) (actual time=0.010..0.626 rows=1995.00 loops=1)
         Index Cond: (product_id = 42)
         Heap Fetches: 167
         Index Searches: 1
         Buffers: shared hit=160 read=9 dirtied=1 written=1
```

0.1 % of the rows were changed, and **167 of 1,995 entries, 8 %, need the table**. A bit covers a whole page, about 88 items, so one updated row costs all its neighbours the shortcut. It's still called an `Index Only Scan`. `Heap Fetches` tells you how much of that is true.

```sql
VACUUM lab.items_bench;
```

After it, `Heap Fetches: 0`, and 14 pages again.

### 4.4 When `VACUUM` doesn't help

Now a single order. Order 41 belongs to customer 42, and is on page 0:

```sql
UPDATE lab.orders_bench SET status = 'refunded' WHERE id = 41;
VACUUM (VERBOSE) lab.orders_bench;

EXPLAIN (ANALYZE)
SELECT placed_at, status, total_amount FROM lab.orders_bench WHERE customer_id = 43;
```

From the output of `VACUUM`:

```
index scan bypassed: 1 pages from table (0.06% of total) have 1 dead item identifiers
```

And the plan for customer **43**, whose orders nobody touched:

```
 Index Only Scan using orders_bench_cust_covering_idx on orders_bench  (cost=0.42..8.59 rows=10 width=23) (actual time=0.004..0.005 rows=10.00 loops=1)
   Index Cond: (customer_id = 43)
   Heap Fetches: 1
   Index Searches: 1
   Buffers: shared hit=5
```

A `Heap Fetch` right after a `VACUUM`. Removing the old row version completely means scanning every index for its entries. For less than 2 % of the pages, `VACUUM` considers that too much work and postpones it. As long as the dead entry remains, page 0 can't be marked, and customer 43 has an order on page 0.

You can insist:

```sql
VACUUM (INDEX_CLEANUP ON) lab.orders_bench;
```

Now it's `Heap Fetches: 0`. In production, leave the default: a few fetches are cheaper than scanning all indexes for one row. Just don't be puzzled when the number isn't exactly 0.

**What to watch for:** `Heap Fetches` close to the number of rows means the covering index isn't paying off. Either autovacuum doesn't keep up with the table (Lesson 11.6), or the table changes so constantly that it can't.

---

## 5. Don't include what changes

Products are read all the time, and `stock` changes with every sale. It would be convenient to have it in the index as well. In section 3.1, the index includes `name` and `price`. Sell one of everything, and look at the WAL (the log of all changes, Lesson 11.7) and at the kind of update:

```sql
EXPLAIN (ANALYZE, WAL, COSTS OFF, TIMING OFF) UPDATE lab.stock_bench SET stock = stock - 1;
SELECT n_tup_upd, n_tup_hot_upd FROM pg_stat_user_tables WHERE relid = 'lab.stock_bench'::regclass;
```

The two counters both show 20,000 (they can lag by a second; repeat the query if you see 0). I repeated it on a freshly loaded table with `stock` added to the `INCLUDE` list:

| Index on `sku` | Time | WAL | HOT updates | Index after |
|---|---:|---:|---:|---:|
| `INCLUDE (name, price)` | **22 ms** | 1.4 MB | 20,000 of 20,000 | 984 kB |
| `INCLUDE (name, price, stock)` | **113 ms** | 5.3 MB | **0** of 20,000 | 2,120 kB |

An update that changes no indexed column can be a **HOT update**: a new row version on the same page, and no index is touched (Lesson 9.2, section 3.2). `INCLUDE` columns count as indexed. With `stock` in one index, **every** index of the table gets a new entry for each sale, including the primary key's. Five times slower, almost four times the WAL, and an index twice the size.

It would also have been pointless: a page with constantly changing rows is hardly ever marked all-visible, so you'd pay for the covering index and get the `Heap Fetches` anyway.

---

## 6. When it's worth it

**Good candidates:**

- a **frequent** query that reads **many rows** per call, scattered over the table: sums and counts per product, seller or customer,
- a lookup by a unique key that needs one or two small columns, many thousand times per second,
- a table that's mostly inserted into, such as order items, payments or events.

**Poor candidates:**

- Queries that return few rows. "My Orders" went from 13 pages to 4, and from 0.020 ms to 0.008 ms. Nobody will notice, and the index is 10 MB instead of 6.
- Rows that are close together in the table. `sum(total_amount)` for customers 1 to 200 covers 2,000 orders, but they're on only 28 pages: 0.31 ms with the plain index, 0.27 ms with the covering one.
- Columns that change often, or are large.
- Queries with `SELECT *`.

**Before you add one**, look at `Heap Blocks` in the plan: that's what you can save. Then **replace** the plain index, don't keep both. `(product_id) INCLUDE (…)` does everything that `(product_id)` does. The exception is `count(*)`, for which the small one is better.

`INCLUDE` combines with a partial index (Lesson 9.2), which removes the size problem. Exercise 5 does that.

---

## 7. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Selecting one column more than the index has | A normal `Index Scan` or `Bitmap Heap Scan` | Drop the column from the query, or add it to `INCLUDE` |
| `SELECT *` | Never index-only | List the columns |
| New covering index, no `VACUUM` | The plan doesn't use it as index-only (`relallvisible = 0`) | `VACUUM ANALYZE` |
| Reading "Index Only Scan" and stopping there | Slow, with `Heap Fetches` near the row count | Look at autovacuum (Lesson 11.6) |
| Expecting to search or sort by an `INCLUDE` column | It appears under `Filter`, or a `Sort` appears | Make it a key column |
| Extra columns in the key of a `UNIQUE` index | Duplicate SKUs are accepted | `UNIQUE (sku) INCLUDE (…)` |
| `stock` or `updated_at` in `INCLUDE` | No HOT updates, updates 5 times slower | Leave out what changes |
| Keeping the plain index next to the covering one | Two indexes to maintain | Drop the plain one |
| Covering a query that returns ten rows | 4 MB more, 0.01 ms less | Leave it |

---

## 8. Exercises

**Q1.** Which of these can be index-only with `(customer_id, placed_at DESC) INCLUDE (status, total_amount)`? Decide first, then check with `EXPLAIN`.
a) `SELECT count(*) … WHERE customer_id = 42`
b) `SELECT max(placed_at) … WHERE customer_id = 42`
c) `SELECT id … WHERE customer_id = 42`
d) `SELECT total_amount … WHERE customer_id = 42 AND status = 'paid'`
e) `SELECT customer_id … WHERE status = 'paid'`

**Q2.** Run `SELECT count(*) FROM lab.orders_bench WHERE customer_id BETWEEN 1 AND 200 AND status = 'pending'`. Where does the condition on `status` appear, and does the query visit the table? What would change if `status` were a key column directly after `customer_id`?

**Q3.** The monitoring shows `Index Only Scan … rows=48000, Heap Fetches: 47200` for a dashboard query. What's going on, and what do you check?

**Q4.** Write a constraint for `shop.products` that keeps `(seller_id, sku)` unique and lets a query for `name` and `price` by seller and SKU skip the table. What do you give up if prices change every hour?

**Q5.** Finance wants the total of all pending orders, every minute. Create the smallest index on `lab.orders_bench` that makes this index-only. Compare its size to `orders_bench_cust_covering_idx`.

**Q6.** A colleague puts all eight columns of a table into `INCLUDE`, "so that every query is index-only". Give three reasons against it.

**Q7.** Clean up: drop all tables of Section 9 in `lab`. Lesson 9.5 creates its own.

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.**
a) **Yes.** Only the condition's column is needed.
b) **Yes**, and it reads just the first entry for the customer.
c) **No.** `id` isn't in the index, although it's the primary key. PostgreSQL's indexes point to a row's address, not to its key.
d) **Yes.** `customer_id` finds the entries, `status` is checked as a `Filter` in the index, `total_amount` is included.
e) **It could, but it reads the whole index**: `status` can't be searched. PostgreSQL compares that with reading the table and chooses by cost.

**A2.**

```sql
EXPLAIN (ANALYZE)
SELECT count(*) FROM lab.orders_bench
WHERE  customer_id BETWEEN 1 AND 200 AND status = 'pending';
```

```
 Aggregate  (cost=107.79..107.80 rows=1 width=8) (actual time=0.156..0.156 rows=1.00 loops=1)
   Buffers: shared hit=17
   ->  Index Only Scan using orders_bench_cust_covering_idx on orders_bench  (cost=0.42..107.63 rows=64 width=0) (actual time=0.083..0.153 rows=60.00 loops=1)
         Index Cond: ((customer_id >= 1) AND (customer_id <= 200))
         Filter: (status = 'pending'::text)
         Rows Removed by Filter: 1940
         Heap Fetches: 0
```

It's a `Filter`, evaluated on the index entries: 1,940 are discarded without visiting the table. As a key column it could appear in the `Index Cond`. For a single customer, that would narrow the search to exactly the matching entries. After a **range** of customers it helps little (Lesson 9.2, section 2.2).

**A3.** Almost every entry needs a visit to the table, so the scan is index-only in name. The pages aren't marked all-visible: autovacuum hasn't processed the table recently, can't clean up because of a long-running transaction (Lesson 11.1), or the table changes too fast. Check `last_autovacuum` and `n_dead_tup` in `pg_stat_user_tables`, `relallvisible` against `relpages` in `pg_class`, and old transactions in `pg_stat_activity`. Run `VACUUM` once and see whether the number drops, and how fast it comes back.

**A4.**

```
ALTER TABLE shop.products
    ADD CONSTRAINT products_seller_sku_key UNIQUE (seller_id, sku) INCLUDE (name, price);
```

(ShopNest gets `seller_id` in Lesson 12.2.) With `price` in an index, a price change can't be a HOT update any more: all indexes of `products` get a new entry each time. Once an hour is harmless. Several times per second wouldn't be.

**A5.**

```sql
CREATE INDEX orders_bench_pending_sum_idx
    ON lab.orders_bench (placed_at) INCLUDE (total_amount)
    WHERE status = 'pending';

SELECT pg_size_pretty(pg_relation_size('lab.orders_bench_pending_sum_idx'))   AS pending_sum,
       pg_size_pretty(pg_relation_size('lab.orders_bench_cust_covering_idx')) AS cust_covering;

EXPLAIN (ANALYZE) SELECT sum(total_amount) FROM lab.orders_bench WHERE status = 'pending';
```

```
 pending_sum | cust_covering
-------------+---------------
 200 kB      | 10 MB

 Aggregate  (cost=206.70..206.71 rows=1 width=32) (actual time=0.762..0.762 rows=1.00 loops=1)
   Buffers: shared hit=25
   ->  Index Only Scan using orders_bench_pending_sum_idx on orders_bench  (cost=0.28..191.41 rows=6113 width=6) (actual time=0.007..0.371 rows=6000.00 loops=1)
         Heap Fetches: 0
```

6,000 orders from 25 pages. Note that `status` isn't among the index's columns: every entry fulfils the condition, so PostgreSQL doesn't need to check it. An index on `(total_amount) WHERE status = 'pending'` would do for this query as well. With `placed_at` as the key, it also serves the queue "oldest pending first".

**A6.** The index is as large as the table, or larger, and takes its place in the cache. Every update of any column becomes a non-HOT update and writes to all indexes. And the benefit disappears where the table is updated, because of the `Heap Fetches`. (Also: one large value makes an `INSERT` fail, and the next new column breaks the plan of a `SELECT *` again.)

**A7.**

```sql
DROP TABLE lab.items_bench, lab.stock_bench, lab.fresh_bench, lab.orders_bench;
```

</details>

---

## Summary

- Finding entries in an index is cheap. **Fetching the rows from the table** is what costs: 5 pages against 1,829.
- An **index-only scan** skips the table when the index contains **every** column the query needs. `INCLUDE` adds columns for that: 1,834 pages → 14.
- `INCLUDE` columns can be returned and filtered, but not searched or sorted, and they don't count for **`UNIQUE`**. That's their main use, not a smaller size.
- A covering index can be much larger than the plain one (**7 MB → 39 MB**), because entries can't be deduplicated.
- Whether the table is really skipped depends on the **visibility map**, which `VACUUM` maintains. One changed row affects its whole page. Watch **`Heap Fetches`**.
- Never include columns that change often: it rules out **HOT updates** (5 times slower here).
- It pays off for frequent queries over many scattered rows. For ten rows, it doesn't.

**Next:** [Lesson 9.5: Index Pitfalls (Unused Indexes, Bloat & Write Cost)](5_index_pitfalls.md). What too many indexes cost, how to find the unused and duplicate ones, and how to remove them safely.
