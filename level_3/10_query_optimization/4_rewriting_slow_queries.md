# Lesson 10.4: Rewriting Slow Queries

> **Level:** Advanced · **Time:** about 75 minutes · **Needs:** Lessons 4.4 (subqueries), 6.2 (`= ANY`), 9.2 (composite indexes), 10.1 (`EXPLAIN ANALYZE`)

## What you'll learn

1. **The N+1 query problem:** why 501 tiny 0.5 ms queries take 250+ ms over a network — and fixing them with **`JOIN`**, **`WHERE id = ANY($1)`**, or **`LATERAL`**
2. **Why `OFFSET` pagination dies on deep pages** (`OFFSET 140000` scans and throws away 140,000 rows!)
3. **Keyset (cursor) pagination** with tuple comparison `(placed_at, id) < ($1, $2)` — **617× faster** and immune to duplicate/skipped rows during infinite scroll!
4. Four more high-impact SQL rewrites: **`NOT IN` → `NOT EXISTS`**, **`OR` across tables/columns → `UNION ALL`**, **correlated scalar subqueries → `JOIN`/`LATERAL`**, and **avoiding exact `COUNT(*)`** on giant feeds

> 🔄 Uses `lab.opt_orders` (150,000 rows) and `lab.opt_customers` (10,000 rows) from Lesson 10.1.

---

## 1. The ShopNest problem

ShopNest's mobile app has an **infinite-scroll orders/products feed**:
- Page 1 feels instant (`0.1 ms`).
- By page 500 (`OFFSET 10000`) it's noticeably laggy; by page 7,000 (`OFFSET 140000`) it's grinding CPU and throwing away 140,000 rows on every swipe!
- Worse: while a user scrolls, a new order arrives at the top, shifting every row down by 1 — so the user sees **duplicate items**!
- Meanwhile, the orders list endpoint runs 1 query to load 50 orders, and then **50 separate queries** in a loop to load each order's line items (**N+1**).

No index alone can fix bad query shapes — you have to **rewrite the SQL**.

---

## 2. Killer #1: The N+1 query problem

### The slow pattern (51 round trips!)

```js
// ❌ N+1: 1 query for orders + 50 separate queries for items = 51 network round trips!
const orders = await db.query('SELECT id, total_amount FROM shop.orders ORDER BY id DESC LIMIT 50');
for (const o of orders.rows) {
  o.items = (await db.query('SELECT * FROM shop.order_items WHERE order_id = $1', [o.id])).rows;
}
```

Even if each query takes only `0.3 ms` in Postgres, 51 sequential network round trips (at `2 ms` RTT each) add **>100 ms** of pure network wait and hog a DB connection.

### Fix A: Two queries with `= ANY($1)` (best for ORMs & clean JSON shaping)

```sql
-- Query 1: get the 50 order IDs
SELECT id, customer_id, total_amount, placed_at
FROM   shop.orders
ORDER  BY placed_at DESC, id DESC
LIMIT  50;

-- Query 2: fetch ALL items for all 50 orders in ONE round trip!
SELECT order_id, product_id, quantity, unit_price
FROM   shop.order_items
WHERE  order_id = ANY($1::bigint[])
ORDER  BY order_id, product_id;
```

51 queries → **2 queries**!

### Fix B: One query with `LATERAL` + `jsonb_agg`

```sql
SELECT o.id, o.total_amount,
       coalesce(i.items, '[]'::jsonb) AS items
FROM   shop.orders o
LEFT   JOIN LATERAL (
    SELECT jsonb_agg(jsonb_build_object(
               'product_id', oi.product_id,
               'quantity',   oi.quantity,
               'unit_price', oi.unit_price
           ) ORDER BY oi.product_id) AS items
    FROM   shop.order_items oi
    WHERE  oi.order_id = o.id
) i ON true
ORDER  BY o.placed_at DESC, o.id DESC
LIMIT  50;
```

51 queries → **1 query**, zero duplicated parent columns!

---

## 3. Killer #2: `OFFSET` pagination vs Keyset (Cursor) pagination

First, add a composite index matching the feed's sort order `(placed_at DESC, id DESC)` on `lab.opt_orders` (`id` is the **tie-breaker** so the sort order is 100% deterministic even when two orders share the exact same timestamp!):

```sql
CREATE INDEX opt_orders_placed_id_idx
    ON lab.opt_orders (placed_at DESC, id DESC);
ANALYZE lab.opt_orders;
```

### 3.1 The `OFFSET` cliff (`OFFSET 140000`)

```sql
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT id, customer_id, total_amount, placed_at
FROM   lab.opt_orders
ORDER  BY placed_at DESC, id DESC
LIMIT  20 OFFSET 140000;
```

```
 Limit (actual time=15.422..15.425 rows=20 loops=1)
   Buffers: shared hit=1832
   ->  Index Scan using opt_orders_placed_id_idx on opt_orders (actual time=0.009..12.550 rows=140020 loops=1)
         Buffers: shared hit=1832
 Execution Time: 15.431 ms
```

Look at **`rows=140020`** and **`Buffers: 1832`**! PostgreSQL cannot "jump" to row 140,000 in a B-Tree — it has to walk and **discard all 140,000 rows** before returning 20!

### 3.2 Keyset (Cursor) pagination — **617× faster!**

Instead of asking for "page 7,001 (`OFFSET 140000`)", remember the `(placed_at, id)` of the **last row** from the previous page (say `('2026-01-14 21:20+00', 10000)`), and ask for the next 20 rows **after that cursor** using PostgreSQL's **row-value (tuple) comparison**:

```sql
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT id, customer_id, total_amount, placed_at
FROM   lab.opt_orders
WHERE  (placed_at, id) < (timestamptz '2026-01-14 21:20+00', 10000)
ORDER  BY placed_at DESC, id DESC
LIMIT  20;
```

```
 Limit (actual time=0.009..0.012 rows=20 loops=1)
   Buffers: shared hit=4
   ->  Index Scan using opt_orders_placed_id_idx on opt_orders (actual time=0.008..0.010 rows=20 loops=1)
         Index Cond: (ROW(placed_at, id) < ROW('2026-01-14 21:20:00+00'::timestamptz, 10000))
         Buffers: shared hit=4
 Execution Time: 0.025 ms
```

Compare `OFFSET` vs Keyset on page 7,001:
- **Rows scanned:** `140,020` → **`20`**
- **Buffers:** `1,832` → **`4`**
- **Execution time:** `15.431 ms` → **`0.025 ms`** (**617× faster — and constant $O(\log N)$ on page 1, page 10,000, or page 1,000,000!**)
- **Zero drift:** If a new order arrives at the top of the feed while the user scrolls, the cursor stays anchored — **zero duplicate or skipped items**!

> 💡 **Keyset pagination tip:** Always include a **unique tie-breaker** (`id`) in both `ORDER BY (placed_at DESC, id DESC)` and the index `(placed_at DESC, id DESC)`, and make sure both columns use the **same direction** (`DESC, DESC` or `ASC, ASC`) so PostgreSQL can use the single tuple `Index Cond: (ROW(placed_at, id) < ROW(...))`!

*(The only trade-off: keyset pagination gives you "Next / Previous / Infinite Scroll", not arbitrary "Jump to Page 47". For almost every feed, timeline, and API cursor, keyset is vastly superior.)*

---

## 4. Four more high-impact SQL rewrites

### 4.1 `NOT IN (subquery)` → `NOT EXISTS` (or `LEFT JOIN … IS NULL`)

As Lesson 4.4 warned, `NOT IN` breaks on `NULL`s — **and** forces PostgreSQL to avoid its fastest **Anti-Join** plans whenever the subquery column is nullable! Always rewrite to `NOT EXISTS`:

```sql
-- ❌ Slow & broken if customer_id can be NULL
SELECT id FROM shop.customers WHERE id NOT IN (SELECT customer_id FROM shop.orders);

-- ✅ Fast Hash Anti Join & NULL-safe
SELECT c.id
FROM   shop.customers c
WHERE  NOT EXISTS (SELECT 1 FROM shop.orders o WHERE o.customer_id = c.id);
```

### 4.2 `OR` across different columns/tables → `UNION ALL`

An `OR` across two different indexed columns (or across two joined tables) often forces a `Seq Scan`:

```sql
-- ❌ Often falls back to Seq Scan
SELECT id FROM shop.orders WHERE customer_id = 42 OR public_id = '...';

-- ✅ Each branch uses its own index cleanly (use UNION if branches can overlap)
SELECT id FROM shop.orders WHERE customer_id = 42
UNION
SELECT id FROM shop.orders WHERE public_id = '...';
```

### 4.3 `LIMIT 21` instead of `SELECT COUNT(*)` for "Has Next Page?"

Running `SELECT COUNT(*) FROM huge_orders WHERE ...` on every page load just to decide whether to show a **"Next"** button forces PostgreSQL to count millions of rows!
- **Fix:** Fetch **`LIMIT 21`** when displaying 20 items. If you got 21 rows, `has_next_page = true` and drop the 21st row before rendering! Zero `COUNT(*)` query needed!
- If you truly need an approximate total ("About 150,000 orders"), read `reltuples` from `pg_class` in `0.01 ms`:
  ```sql
  SELECT reltuples::bigint AS approx_rows FROM pg_class WHERE oid = 'lab.opt_orders'::regclass;
  ```

### 4.4 Avoid `SELECT *` (especially with wide TOASTed columns or covering indexes)

Selecting only the columns you actually render shrinks network traffic, reduces `Sort`/`Hash` `work_mem` usage (`width`), avoids decompressing TOASTed `text`/`jsonb` blobs, and unlocks **Index-Only Scans** (Lesson 9.4)!

---

## 5. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Querying child rows inside a `for` loop in app code | N+1 queries; hundreds of ms of network RTT | Batch with `WHERE order_id = ANY($1)` or `LATERAL` + `jsonb_agg` |
| Deep `OFFSET` pagination on large tables | Latency grows linearly with page number; duplicates on scroll | Use **keyset pagination** `(placed_at, id) < ($1, $2)` with a matching composite index |
| Keyset pagination without a unique tie-breaker (`WHERE placed_at < $1`) | Rows sharing the exact same timestamp get **skipped**! | Always add a unique tie-breaker: `(placed_at, id) < ($1, $2)` |
| Running exact `SELECT COUNT(*)` on every feed page | Full index/table count on every scroll | Fetch `LIMIT page_size + 1` for `has_next_page` |
| Using `NOT IN (SELECT ...)` on nullable columns | Wrong results on `NULL` + worse query plan | Use `NOT EXISTS (...)` |

---

## 6. Exercises

Use `lab.opt_orders` (with `opt_orders_placed_id_idx`) and `shop.*`.

**Q1.** Run `EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)` for `OFFSET 50000` vs keyset pagination `(placed_at, id) < (...)` on `lab.opt_orders`. Compare buffers and execution time.

**Q2.** Suppose two orders in `lab.opt_orders` have the **exact same `placed_at`**, and your keyset query only checks `WHERE placed_at < $1`. What bug happens when the page boundary lands between those two orders?

**Q3.** Rewrite this N+1 app loop on `shop.products` + `shop.product_tags` + `shop.tags` into **one single SQL query** returning `product_id, sku, name, tags` (as a `text[]` or `jsonb` array) for the first 10 published products:
```js
// N+1: 1 query for 10 products + 10 queries for each product's tags
```

**Q4.** How do you implement a **"Next Page"** button on a 20-item feed **without** running `SELECT COUNT(*)`?

**Q5.** Rewrite `SELECT id, full_name FROM shop.customers WHERE id NOT IN (SELECT referred_by_id FROM shop.customers);` into a fast, `NULL`-safe query using `NOT EXISTS`. (Remember: `referred_by_id` has `NULL`s — what did `NOT IN` return?!)

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
-- OFFSET 50000: scans 50,020 rows (~650+ buffers)
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT id, customer_id, total_amount, placed_at
FROM   lab.opt_orders
ORDER  BY placed_at DESC, id DESC
LIMIT  20 OFFSET 50000;

-- Keyset: scans 20 rows (~4 buffers, ~0.02 ms!)
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT id, customer_id, total_amount, placed_at
FROM   lab.opt_orders
WHERE  (placed_at, id) < (timestamptz '2026-05-20 00:00+00', 100000)
ORDER  BY placed_at DESC, id DESC
LIMIT  20;
```

**A2.** The second order (with the exact same `placed_at`) fails `placed_at < $1` (strictly less than) and is **permanently skipped**! Using `(placed_at, id) < ($last_placed_at, $last_id)` breaks ties cleanly so no row is ever skipped or duplicated.

**A3.**
```sql
SELECT p.id, p.sku, p.name,
       coalesce(t.tags, '{}') AS tags
FROM   shop.products p
LEFT   JOIN LATERAL (
    SELECT array_agg(tg.name ORDER BY tg.name) AS tags
    FROM   shop.product_tags pt
    JOIN   shop.tags tg ON tg.id = pt.tag_id
    WHERE  pt.product_id = p.id
) t ON true
WHERE  p.is_published
ORDER  BY p.id
LIMIT  10;
```

**A4.** Query `LIMIT 21` (one extra row). If PostgreSQL returns 21 rows, there **is** a next page — display the first 20 and show the "Next" button. If it returns ≤ 20 rows, you're on the last page!

**A5.**
With `NOT IN`, `referred_by_id` contains `NULL`s, so `NOT IN` returned **0 rows**!
```sql
SELECT c.id, c.full_name
FROM   shop.customers c
WHERE  NOT EXISTS (
    SELECT 1
    FROM   shop.customers r
    WHERE  r.referred_by_id = c.id
)
ORDER  BY c.id;
```

</details>

---

## Summary

- Eliminate **N+1 queries** with `WHERE fk = ANY($1)` (2 queries total) or `LEFT JOIN LATERAL` + `jsonb_agg`/`array_agg` (1 query total).
- Replace deep **`OFFSET`** pagination with **keyset pagination** `WHERE (sort_col, id) < ($1, $2) ORDER BY sort_col DESC, id DESC LIMIT 20` — constant $O(\log N)$ speed (**617× faster** at offset 140k) and zero scroll drift.
- Use **`LIMIT page_size + 1`** instead of `SELECT COUNT(*)` for "has next page", prefer **`NOT EXISTS`** over `NOT IN`, and avoid `SELECT *`.

**Next:** [Lesson 10.5: `pg_stat_statements`](5_pg_stat_statements.md). Finding the **top 10 most expensive queries** across all of ShopNest automatically — enabling `pg_stat_statements`, ranking by `total_exec_time` vs `mean_exec_time` vs `shared_blks_read`, and spotting hidden N+1 storms.
