# Lesson 9.1: How Indexes Work & B-Tree

> **Level:** Advanced · **Time:** about 75 minutes · **Needs:** Level 1 & 2 complete (especially Lessons 2.5 `ORDER BY`/`LIMIT`, 3.1 primary keys, 5.5 time zones)

## What you'll learn

1. Why queries that felt instant on 12 orders crawl on 200,000+ orders (**Sequential Scan**)
2. How PostgreSQL stores tables (**8 KB heap pages** + `ctid`) and **B-Tree indexes** on disk
3. Reading **`EXPLAIN (ANALYZE, BUFFERS)`** — and why **buffer count** beats wall-clock milliseconds when tuning
4. Using B-Tree indexes for **lookups** (`=`), **ranges** (`<`, `>`, `BETWEEN`), and **eliminating sorts** (`ORDER BY … LIMIT`)
5. **Five reasons PostgreSQL ignores your B-Tree index** (low selectivity, functions on columns, leading `%`, type mismatch, tiny tables / stale stats)
6. **NULLs in B-Tree indexes** (`IS NULL`, `NULLS FIRST` / `NULLS LAST`)
7. The hidden cost of creating an index on a live table (and why production uses `CREATE INDEX CONCURRENTLY`)

> 🆕 **Welcome to Level 3 (Advanced)!** Indexes don't show their real effect on 12 rows (PostgreSQL rightly prefers a Seq Scan on a 1-page table). Section 0 builds a 200,000-row benchmark table `lab.orders_bench` in ~1 second so every `EXPLAIN (ANALYZE, BUFFERS)` plan in Section 9 is real and measurable.

---

## 0. Setup: a 200,000-row benchmark table (`lab.orders_bench`)

Keep `shop.orders` clean for your core ShopNest schema, and create a dedicated `lab` schema for Level 3 performance benchmarks:

```sql
CREATE SCHEMA IF NOT EXISTS lab;

DROP TABLE IF EXISTS lab.orders_bench;
CREATE TABLE lab.orders_bench (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    customer_id  bigint        NOT NULL,
    status       text          NOT NULL,
    total_amount numeric(12,2) NOT NULL,
    placed_at    timestamptz   NOT NULL
);

-- Generate 200,000 realistic orders across 20,000 customers (~1 second)
INSERT INTO lab.orders_bench (customer_id, status, total_amount, placed_at)
SELECT 1 + (g % 20000),
       CASE
           WHEN g % 100 < 75 THEN 'delivered'
           WHEN g % 100 < 88 THEN 'shipped'
           WHEN g % 100 < 95 THEN 'paid'
           WHEN g % 100 < 98 THEN 'pending'
           ELSE 'cancelled'
       END,
       round((10 + (g % 200) * 0.75)::numeric, 2),
       timestamptz '2026-01-01 00:00+00' + (g * interval '90 seconds')
FROM   generate_series(1, 200000) AS g;

-- Always ANALYZE after a bulk load so the planner knows the row counts & distributions
ANALYZE lab.orders_bench;

SELECT pg_size_pretty(pg_relation_size('lab.orders_bench')) AS table_size;
-- 14 MB (about 1,783 pages of 8 KB each)
```

---

## 1. The ShopNest problem

ShopNest has grown to hundreds of thousands of orders (and millions in production). Suddenly the **"My Orders"** page (`WHERE customer_id = 42`) and the **"Latest Orders"** admin page (`ORDER BY placed_at DESC LIMIT 20`) are taking seconds under load.

Let's measure `WHERE customer_id = 42` on `lab.orders_bench` with **no index** on `customer_id`:

```sql
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT id, status, total_amount, placed_at
FROM   lab.orders_bench
WHERE  customer_id = 42;
```

```
 Seq Scan on orders_bench (actual time=0.007..9.784 rows=10 loops=1)
   Filter: (customer_id = 42)
   Rows Removed by Filter: 199990
   Buffers: shared read=1783
 Planning Time: 0.076 ms
 Execution Time: 9.792 ms
```

Look at what PostgreSQL had to do to find **10 rows**:
- **`Seq Scan`**: read **all 1,783 pages** (14 MB) of the table from start to finish.
- **`Rows Removed by Filter: 199990`**: checked and threw away 99.995% of the table!
- On 200k rows in RAM, that's 10 ms. On 20 million rows on disk, that's **seconds** — and 50 concurrent users refreshing "My Orders" will saturate your disk I/O!

---

## 2. How tables and B-Tree indexes work on disk

### 2.1 The table heap (`8 KB` pages + `ctid`)

PostgreSQL stores a table as an **unordered pile of 8 KB pages** (called the **heap**). Every row has a physical address called **`ctid`** — `(page_number, slot_number)`:

```sql
SELECT ctid, id, customer_id, status
FROM   lab.orders_bench
LIMIT  3;
```

```
 ctid  | id | customer_id |  status
-------+----+-------------+-----------
 (0,1) |  1 |           2 | delivered
 (0,2) |  2 |           3 | delivered
 (0,3) |  3 |           4 | delivered
```

Without an index, finding `customer_id = 42` means opening page 0, page 1, page 2, …, page 1782 and inspecting every slot.

### 2.2 The B-Tree index

A **B-Tree** (the default index type in PostgreSQL — what `CREATE INDEX` builds) is a **balanced, sorted tree** stored in its own 8 KB pages, completely separate from the table heap:

```
                   [ Root Page: 10000 ]
                    /                \
         [ 1 .. 9999 ]              [ 10000 .. 20000 ]
         /           \              /                \
  [1, 2, ... 42 ...] <-> [43 ..] <-> [10000 ..] <-> [.. 20000]   <-- Sorted Leaf Pages
         │                                                           (doubly linked!)
         ▼
   (42 -> ctid (0,41), (178,12), ...)   ──▶ jumps straight to exact heap pages!
```

Three properties make B-Tree a superpower:
1. **Tiny height:** Each 8 KB branch page holds ~300–500 pointers. Even on **100 million rows**, a B-Tree is only **4 levels deep** — finding any key takes at most **3–4 page reads**!
2. **Sorted leaf pages with doubly-linked pointers (`<->`):** Once PostgreSQL lands on `placed_at = '2026-06-15'`, it just walks sideways along the leaf pages for range scans (`BETWEEN`, `>=`, `<`) and `ORDER BY` (both `ASC` and `DESC`!).
3. **Every `PRIMARY KEY` and `UNIQUE` constraint** automatically creates a unique B-Tree index behind the scenes. *(Foreign keys do **not** automatically create an index on the referencing column — remember Lesson 3.2!)*

### What operators a B-Tree supports

`=` · `<` · `<=` · `>` · `>=` · `BETWEEN` · `IN (...)` · `IS NULL` · `IS NOT NULL` · `ORDER BY` · `MIN()` / `MAX()` · prefix `LIKE 'abc%'` *(in `C` locale, or with `text_pattern_ops`)*

---

## 3. Adding a B-Tree index and reading `BUFFERS`

Now add a B-Tree index on `customer_id` and re-run the exact same query:

```sql
CREATE INDEX orders_bench_customer_id_idx
    ON lab.orders_bench (customer_id);

ANALYZE lab.orders_bench;

SELECT pg_size_pretty(pg_relation_size('orders_bench_customer_id_idx')) AS index_size;
-- 1856 kB  (under 2 MB for 200,000 rows!)

EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT id, status, total_amount, placed_at
FROM   lab.orders_bench
WHERE  customer_id = 42;
```

```
 Bitmap Heap Scan on orders_bench (actual time=0.016..0.027 rows=10 loops=1)
   Recheck Cond: (customer_id = 42)
   Heap Blocks: exact=10
   Buffers: shared hit=12
   ->  Bitmap Index Scan on orders_bench_customer_id_idx (actual time=0.011..0.011 rows=10 loops=1)
         Index Cond: (customer_id = 42)
         Buffers: shared hit=2
 Planning Time: 0.060 ms
 Execution Time: 0.035 ms
```

Compare before and after:
- **Execution time:** `9.792 ms` → **`0.035 ms`** (**280× faster!**)
- **Buffers (8 KB pages touched):** **`1,783` → `12`** (2 index pages + 10 heap pages!)

> 💡 **Why watch `Buffers` instead of just `Execution Time`?** Wall-clock milliseconds fluctuate with CPU load and OS cache warmth. **Buffer count (`shared hit` + `shared read`)** is deterministic — cutting buffers from `1,783` to `12` guarantees a real, lasting speedup!

---

## 4. Eliminating sorts: B-Tree for `ORDER BY … LIMIT`

The admin dashboard runs:

```sql
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT id, customer_id, total_amount, placed_at
FROM   lab.orders_bench
ORDER  BY placed_at DESC
LIMIT  20;
```

**Before indexing `placed_at`:**

```
 Limit (actual time=40.788..40.791 rows=20 loops=1)
   Buffers: shared hit=1783
   ->  Sort (actual time=40.788..40.788 rows=20 loops=1)
         Sort Key: placed_at DESC
         Sort Method: top-N heapsort  Memory: 27kB
         ->  Seq Scan on orders_bench (actual time=0.003..14.879 rows=200000 loops=1)
 Execution Time: 40.798 ms
```

PostgreSQL had to read **all 200,000 rows** and sort them just to keep the top 20!

Now add an index on `(placed_at DESC)` and re-run:

```sql
CREATE INDEX orders_bench_placed_at_idx
    ON lab.orders_bench (placed_at DESC);
ANALYZE lab.orders_bench;

EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT id, customer_id, total_amount, placed_at
FROM   lab.orders_bench
ORDER  BY placed_at DESC
LIMIT  20;
```

```
 Limit (actual time=0.009..0.012 rows=20 loops=1)
   Buffers: shared hit=4
   ->  Index Scan using orders_bench_placed_at_idx on orders_bench (actual time=0.008..0.010 rows=20 loops=1)
         Buffers: shared hit=4
 Execution Time: 0.018 ms
```

**`40.80 ms` (1,783 buffers) → `0.018 ms` (4 buffers) — over 2,200× faster!** Because the B-Tree leaf pages are already sorted by `placed_at DESC`, PostgreSQL grabs the first 20 entries and immediately stops.

*(Note: for a **single-column** index, PostgreSQL can walk an `ASC` index backwards just as easily! Explicitly specifying `DESC` matters most in **multi-column** composite indexes — Lesson 9.2.)*

---

## 5. Five reasons PostgreSQL IGNORES your B-Tree index

Adding an index does **not** guarantee PostgreSQL will use it. Here are the five most common reasons:

### 5.1 Low selectivity (too many rows match)

Let's index `status` and query two very different statuses:

```sql
CREATE INDEX orders_bench_status_idx ON lab.orders_bench (status);
ANALYZE lab.orders_bench;

-- 75% of the table (150,000 rows): planner IGNORES the index!
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT count(*) FROM lab.orders_bench WHERE status = 'delivered';
```

```
 Aggregate (actual time=17.593..17.594 rows=1 loops=1)
   ->  Seq Scan on orders_bench (actual time=0.012..13.155 rows=150000 loops=1)
         Filter: (status = 'delivered'::text)
         Buffers: shared read=1783
 Execution Time: 17.606 ms
```

```sql
-- 2% of the table (4,000 rows): planner USES the index!
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT count(*) FROM lab.orders_bench WHERE status = 'cancelled';
```

```
 Aggregate (actual time=3.540..3.541 rows=1 loops=1)
   ->  Bitmap Heap Scan on orders_bench (actual time=0.281..3.367 rows=4000 loops=1)
         ->  Bitmap Index Scan on orders_bench_status_idx (actual time=0.134..0.135 rows=4000 loops=1)
               Index Cond: (status = 'cancelled'::text)
 Execution Time: 3.560 ms
```

The planner is being **smart**: when 75% of the table matches, reading the table sequentially once is much faster than reading the index *plus* visiting almost every heap page anyway! *(In Lesson 9.2, we'll replace this wasteful full `status` index with a tiny **partial index** on `WHERE status = 'pending'`!)*

### 5.2 Wrapping the indexed column in a function (non-sargable predicate)

Compare these two equivalent queries for "orders on June 15, 2026 (UTC)":

```sql
-- ❌ Function on column -> Seq Scan (23.61 ms, 1,783 buffers!)
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT count(*)
FROM   lab.orders_bench
WHERE  date_trunc('day', placed_at AT TIME ZONE 'UTC') = timestamp '2026-06-15 00:00:00';
```

```sql
-- ✅ Sargable range -> Index Only Scan (0.144 ms, 15 buffers — 164× faster!)
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT count(*)
FROM   lab.orders_bench
WHERE  placed_at >= timestamptz '2026-06-15 00:00+00'
  AND  placed_at <  timestamptz '2026-06-16 00:00+00';
```

Never wrap an indexed column in `date_trunc(...)`, `extract(...)`, `lower(...)`, or `col + 1 = 10` if you can keep the column **bare** on one side of the operator. (When you truly need `lower(email)`, build an **expression index** — Lesson 9.2!)

### 5.3 Leading wildcard `LIKE '%mug%'` (or `ILIKE`)

A B-Tree is sorted left-to-right like a phone book:
- `WHERE name LIKE 'Ceramic%'` can use a B-Tree (in `C` locale, or with `CREATE INDEX ... (name text_pattern_ops)` in UTF-8 locales like `en_US.UTF-8`).
- `WHERE name LIKE '%mug%'` or `ILIKE '%mug%'` **cannot** use a B-Tree — use Full-Text Search (Lesson 6.5) or `pg_trgm` (Lesson 16.2).

### 5.4 Implicit type mismatch

If `sku` is `text` and you write `WHERE sku = 12345` (or pass the wrong parameter type), PostgreSQL may have to cast the column (`sku::int`) — which is the same as wrapping it in a function and breaks the index! Always match parameter types to column types.

### 5.5 Tiny table or stale statistics

On `shop.products` (18 rows), the entire table fits in **one 8 KB page**, so a Seq Scan is always faster than an index. And if you just loaded 200,000 rows without running `ANALYZE`, the planner may still think the table has 0 rows — always run `ANALYZE` after large bulk loads.

---

## 6. `NULL`s in B-Tree indexes

Unlike Oracle, **PostgreSQL B-Tree indexes DO store `NULL`s**. That means:
- `WHERE shipped_at IS NULL` **can** use a B-Tree index!
- By default, `NULL`s sort **last** in `ASC` indexes and **first** in `DESC` indexes.
- If your query does `ORDER BY shipped_at DESC NULLS LAST LIMIT 20`, match the index definition to the query:

```sql
CREATE INDEX orders_shipped_at_idx
    ON shop.orders (shipped_at DESC NULLS LAST);
```

If the index's `NULLS FIRST`/`NULLS LAST` doesn't match the query's `ORDER BY`, PostgreSQL can't use it to skip the sort!

---

## 7. Production warning: `CREATE INDEX` locks out writes

Plain `CREATE INDEX` takes a `SHARE` lock on the table: **reads (`SELECT`) keep working, but all `INSERT`, `UPDATE`, and `DELETE` queries block** until the index finishes building! On a 50M-row `orders` table, that's a multi-minute checkout outage.

In production, always use **`CREATE INDEX CONCURRENTLY`**:

```sql
CREATE INDEX CONCURRENTLY orders_placed_at_idx
    ON shop.orders (placed_at DESC);
```

It takes slightly longer and cannot run inside a `BEGIN … COMMIT` block, but **never blocks checkouts**. *(Lesson 12.4 covers zero-downtime migrations and `CONCURRENTLY` in full detail.)*

---

## 8. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Testing indexes on a 12-row dev table | Planner always picks `Seq Scan` | Test with realistic row counts (e.g., 100k+ rows in `lab.*`) |
| Wrapping an indexed column in a function (`date_trunc(col)`, `lower(col)`) | Index ignored → `Seq Scan` | Rewrite as a sargable range (`col >= ... AND col < ...`) or add an expression index (Lesson 9.2) |
| Judging queries only by milliseconds instead of `BUFFERS` | Misled by warm/cold cache noise | Always use `EXPLAIN (ANALYZE, BUFFERS)` and watch buffer counts |
| Indexing a low-cardinality column like `is_published` or `status` blindly | Index ignored for common values, wastes RAM and slows writes | Use a **partial index** for the rare value (Lesson 9.2) |
| Assuming foreign keys are automatically indexed | Slow joins and slow `DELETE`s on parent tables | Explicitly `CREATE INDEX` on FK columns (like `orders.customer_id`) |
| Running plain `CREATE INDEX` on a busy production table | Checkouts hang until the index build finishes | Use `CREATE INDEX CONCURRENTLY` outside a transaction |
| Forgetting `ANALYZE` after bulk inserts | Planner uses stale row estimates and picks bad plans | Run `ANALYZE table_name;` after bulk loads |

---

## 9. Exercises

Use `lab.orders_bench` from section 0 for all hands-on exercises.

**Q1.** Drop `orders_bench_customer_id_idx` if needed, or test `WHERE total_amount = 159.25` **before** and **after** creating a B-Tree index on `total_amount`. Record both `Execution Time` and `Buffers` from `EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)`.

**Q2.** Run `EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)` on:
```sql
SELECT id, placed_at FROM lab.orders_bench WHERE extract(year FROM placed_at) = 2026 AND extract(month FROM placed_at) = 3;
```
Why does it do a `Seq Scan` even though `orders_bench_placed_at_idx` exists? Rewrite the `WHERE` clause so it uses the index, and compare the buffer count!

**Q3.** Test `SELECT min(placed_at), max(placed_at) FROM lab.orders_bench;` with `EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)`. How many buffers does PostgreSQL touch to find both the earliest and latest order out of 200,000 rows?

**Q4.** Run `EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)` for `WHERE status = 'pending'` (3% of rows) vs `WHERE status = 'delivered'` (75% of rows). Why does the planner choose an index for one and a Seq Scan for the other?

**Q5.** Inspect `ctid` on `lab.orders_bench`: pick one row (`id = 1`), record its `ctid`, run `UPDATE lab.orders_bench SET status = status WHERE id = 1;`, and check its `ctid` again. What happened? *(Sneak peek of MVCC in Lesson 11.1!)*

**Q6.** Why does `WHERE name LIKE 'Table%'` sometimes **not** use a plain B-Tree index `(name)` on Linux/macOS PostgreSQL databases (where the locale is `en_US.UTF-8`), and what operator class fixes it?

**Q7.** Why does a B-Tree index on 100 million rows only need ~4 page reads to find a single key, instead of 100 million?

**Q8.** Clean up `orders_bench_status_idx` (`DROP INDEX lab.orders_bench_status_idx;`) — we'll replace it with a much better **partial index** in Lesson 9.2! Keep `lab.orders_bench` around because Lesson 9.2 builds directly on it.

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT id, customer_id, total_amount
FROM   lab.orders_bench
WHERE  total_amount = 159.25;
-- Seq Scan, ~1,783 buffers

CREATE INDEX orders_bench_total_amount_idx ON lab.orders_bench (total_amount);
ANALYZE lab.orders_bench;

EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT id, customer_id, total_amount
FROM   lab.orders_bench
WHERE  total_amount = 159.25;
-- Bitmap Index Scan / Index Scan, far fewer buffers!
```
*(Drop `orders_bench_total_amount_idx` afterwards if you want to keep `lab.orders_bench` tidy.)*

**A2.** Wrapping `placed_at` in `extract(...)` makes the predicate **non-sargable** — the planner can't map `extract(month FROM placed_at) = 3` onto sorted `timestamptz` values in the B-Tree.

Sargable rewrite:
```sql
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT id, placed_at
FROM   lab.orders_bench
WHERE  placed_at >= timestamptz '2026-03-01 00:00+00'
  AND  placed_at <  timestamptz '2026-04-01 00:00+00';
```
This uses `orders_bench_placed_at_idx` and touches only a fraction of the buffers.

**A3.**
```sql
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT min(placed_at), max(placed_at) FROM lab.orders_bench;
```
PostgreSQL uses a **Result + two `Limit` + `Index Only Scan`** plans (one reading the very first entry of `orders_bench_placed_at_idx`, one reading the very last entry) — touching roughly **6–8 buffers** total instead of 1,783!

**A4.** `'pending'` matches only ~3% of rows (~6,000), so using the index skips most of the table. `'delivered'` matches 75% of rows (150,000), which are spread across virtually every 8 KB heap page — reading the index *plus* all 1,783 heap pages would do *more* work than a single sequential scan.

**A5.**
```sql
SELECT ctid, id FROM lab.orders_bench WHERE id = 1;
-- e.g. (0,1)
UPDATE lab.orders_bench SET status = status WHERE id = 1;
SELECT ctid, id FROM lab.orders_bench WHERE id = 1;
-- e.g. (1783,1)  -- new physical tuple location!
```
In PostgreSQL (MVCC), an `UPDATE` writes a **brand-new row version** at a new `ctid` and leaves the old version for concurrent readers until `VACUUM` cleans it up.

**A6.** Standard B-Tree indexes sort strings using the database's collation rules (e.g., `en_US.UTF-8`), which don't always match byte-by-byte `LIKE` prefix rules. Creating the index with **`text_pattern_ops`** (`CREATE INDEX ... ON products (name text_pattern_ops)`) tells PostgreSQL to sort by raw character code so `LIKE 'Table%'` can use the B-Tree.

**A7.** Because a B-Tree has a huge **branching factor** (~300–500 keys per 8 KB page) and stays balanced. Each level multiplies capacity by ~300: $300^1 = 300$, $300^2 = 90\text{K}$, $300^3 = 27\text{M}$, $300^4 = 8.1\text{B}$! So finding one key among 100 million rows only descends ~4 levels.

**A8.**
```sql
DROP INDEX IF EXISTS lab.orders_bench_status_idx;
```

</details>

---

## Summary

- Tables are unordered piles of **8 KB heap pages** (`ctid`); **B-Tree indexes** are balanced, sorted trees whose leaf pages point straight to matching `ctid`s in ~3–4 page reads even on 100M rows.
- Always measure with **`EXPLAIN (ANALYZE, BUFFERS)`** and compare **buffer counts**, not just milliseconds.
- B-Trees accelerate **`=`, ranges (`<`, `>`, `BETWEEN`), `IS NULL`, `MIN`/`MAX`, and `ORDER BY … LIMIT`** (eliminating full-table sorts).
- PostgreSQL ignores a B-Tree when selectivity is too low (e.g., 75% of rows), when the column is wrapped in a function (`date_trunc`, `lower`), on leading wildcards (`LIKE '%x%'`), on type mismatches, or on tiny tables.
- In production, build indexes with **`CREATE INDEX CONCURRENTLY`** so writes aren't blocked.

**Next:** [Lesson 9.2: Composite, Partial & Expression Indexes](2_composite_partial_expression_indexes.md). Indexing *only* `status = 'pending'` orders (a 97% smaller index!), multi-column leftmost-prefix rules, and indexing `lower(email)`.
