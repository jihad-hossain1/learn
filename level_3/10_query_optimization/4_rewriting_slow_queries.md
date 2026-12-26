# Lesson 10.4: Rewriting Slow Queries

> **Level:** Advanced · **Time:** about 90 minutes · **Needs:** Lessons 2.5 (pagination), 4.4 (subqueries), 5.1 (CTEs), 10.1–10.3

## What you'll learn

1. **N+1 queries**: a page that loads 50 customers and then each one's orders took **119 ms** over a 2 ms network, and **5.5 ms** as two queries or **4.3 ms** as one
2. **`OFFSET` vs keyset pagination**, measured from page 1 to page 7,001: `OFFSET 140000` read 140,020 rows (18.8 ms); keyset read 20 (**0.09 ms**) at every depth. Plus the tie-breaker bug and the `OR` spelling that's as slow as `OFFSET`
3. **Aggregate first, join last**: a top-10 report from 70.7 to 41.0 ms by joining 10 rows instead of 142,500
4. **`NOT IN` vs `NOT EXISTS`**: equal at 12 ms, until the subquery no longer fit in `work_mem` and `NOT IN` took **7.5 seconds**
5. `OR` across joined tables → `UNION` (30.6 → 0.6 ms), correlated subqueries in `SELECT` → one join, `MATERIALIZED` CTEs that hide indexes (0.05 → 11 ms)
6. Conditions an index can't use (`date_trunc(…)`: 22.3 ms, the same range: **0.14 ms**), and what to do instead of `count(*)` on every page

> 🔄 Uses `lab.opt_customers` and `lab.opt_orders` from Lesson 10.1 (as Lesson 10.3 left them). Section 3 adds an index, `opt_orders_placed_id_idx`, that stays for Lesson 10.5.

All output is from PostgreSQL 18.7 with default settings, in a Podman container. Timings are medians of five runs unless shown as a single plan. The network measurements in section 2 used `pgbench` (shipped with PostgreSQL) through a TCP connection.

---

## 1. The ShopNest problem

The statistics are right (Lesson 10.3) and the indexes exist (section 9), yet some ShopNest pages are slow:

- The **customer list** of the admin app loads 50 customers, then each customer's orders, one query per customer.
- The **order feed** of the mobile app is fast on the first screen and gets slower the further you scroll; users also report seeing the same order twice.
- The **"top customers" report** and the **"customers without a cancelled order"** filter take tens of milliseconds, sometimes seconds.

None of these is fixed by an index or a setting. The SQL asks for more work than the answer needs, and has to be written differently. Each section below takes one pattern, measures it, and measures the rewrite.

---

## 2. N+1 queries

### 2.1 The pattern

The admin app's customer page, as an ORM with lazy loading writes it:

```js
// 1 query for the page...
const customers = await db.query(
  'SELECT id, full_name, city FROM lab.opt_customers WHERE id >= $1 ORDER BY id LIMIT 50', [from]);
// ...and 1 more per customer: 50 more
for (const c of customers.rows) {
  c.orders = (await db.query(
    'SELECT id, status, total_amount, placed_at FROM lab.opt_orders WHERE customer_id = $1', [c.id])).rows;
}
```

**1 + N** queries for a page of N customers. Each query is fast; each one is also a **round trip**: the application sends it, waits for the network, the database runs it, the answer travels back. The app does nothing else while it waits.

### 2.2 Two rewrites

**Two queries**: the page, then all children of the page in one go with `= ANY` (Lesson 6.2):

```sql
SELECT id, full_name, city FROM lab.opt_customers WHERE id >= $1 ORDER BY id LIMIT 50;

SELECT customer_id, id, status, total_amount, placed_at
FROM   lab.opt_orders
WHERE  customer_id = ANY ($1::bigint[])        -- the 50 ids from the first query
ORDER  BY customer_id, placed_at;
```

The application groups the second result by `customer_id`. One query per *level* of the page, however many rows it has.

**One query**: the children aggregated per parent with `LATERAL` (Lesson 4.4) and `json_agg`:

```sql
SELECT c.id, c.full_name, c.city, o.orders
FROM   (SELECT id, full_name, city FROM lab.opt_customers WHERE id >= $1 ORDER BY id LIMIT 50) c
LEFT   JOIN LATERAL (
    SELECT json_agg(json_build_object('id', o.id, 'status', o.status,
                                      'total', o.total_amount, 'placed_at', o.placed_at)
                    ORDER BY o.placed_at) AS orders
    FROM   lab.opt_orders o
    WHERE  o.customer_id = c.id
) o ON true
ORDER  BY c.id;
```

### 2.3 Measured

The three versions as `pgbench` scripts, each page for a random block of 50 customers (750 orders), one client, prepared statements, for 10 seconds. Once over a local TCP connection, once through a small proxy that delays every packet by 1 ms in each direction, a 2 ms round trip, about what an application sees when it runs in a different availability zone from its database:

| Version | Queries per page | Local TCP | 2 ms round trip |
|---|---:|---:|---:|
| N+1 | 51 | 2.69 ms | **119.2 ms** |
| `= ANY` | 2 | 0.87 ms | **5.5 ms** |
| `LATERAL` + `json_agg` | 1 | 1.94 ms | **4.3 ms** |

- **On the local connection, N+1 is only 3 times slower.** That's why it goes unnoticed on a developer's laptop: 51 round trips of a few microseconds each.
- **Over a real network, the round trips are the page.** 51 × 2.3 ms = 119 ms, of which the database worked about 2 ms. On a 10 ms connection (another region) it would be about half a second.
- **One query isn't always faster than two.** Building the JSON costs CPU: locally, the `json_agg` version took twice as long as `= ANY`. It wins when round trips are expensive, and it returns a single nested document, handy for an API. `= ANY` keeps each row flat and the SQL simple.

N+1 has a cost the table doesn't show either: the connection is busy for the whole page, 119 ms instead of 5, so the same connection pool (Lesson 15.2) serves 20 times fewer pages. Lesson 10.5 finds N+1 patterns in production: one short query with a huge `calls` count.

ORMs have a setting for this: "eager loading" (`include` in Prisma, `prefetch_related` in Django, `includes` in Rails) issues the `= ANY` version, or a join.

---

## 3. Pagination: `OFFSET` vs keyset

### 3.1 The feed and its index

The order feed shows the newest orders first, 20 at a time. `placed_at` alone isn't a unique sort order (two orders can share a timestamp), so `id` breaks ties, and an index matches the sort exactly:

```sql
CREATE INDEX opt_orders_placed_id_idx ON lab.opt_orders (placed_at DESC, id DESC);
VACUUM (ANALYZE) lab.opt_orders;
```

### 3.2 `OFFSET` reads everything it skips

Page 7,001 with `OFFSET`:

```sql
EXPLAIN (ANALYZE)
SELECT id, customer_id, total_amount, placed_at
FROM   lab.opt_orders
ORDER  BY placed_at DESC, id DESC
LIMIT  20 OFFSET 140000;
```

```
 Limit  (cost=7235.04..7236.07 rows=20 width=30) (actual time=24.073..24.077 rows=20.00 loops=1)
   Buffers: shared hit=1833
   ->  Index Scan using opt_orders_placed_id_idx on opt_orders  (cost=0.42..7751.80 rows=150000 width=30) (actual time=0.008..19.905 rows=140020.00 loops=1)
         Index Searches: 1
         Buffers: shared hit=1833
 Execution Time: 24.087 ms
```

The index delivers rows in the right order, but `OFFSET` can only count them: **140,020 rows** fetched, 140,000 thrown away. An index has no "go to row number 140,000".

### 3.3 Keyset: continue after the last row

Lesson 2.5 introduced it: the client sends back the sort values of the last row it showed, and the next page starts **after** that row:

```sql
EXPLAIN (ANALYZE)
SELECT id, customer_id, total_amount, placed_at
FROM   lab.opt_orders
WHERE  (placed_at, id) < ('2026-01-14 21:22+00', 10001)     -- last row of the previous page
ORDER  BY placed_at DESC, id DESC
LIMIT  20;
```

```
 Limit  (cost=0.42..6.08 rows=20 width=30) (actual time=0.013..0.018 rows=20.00 loops=1)
   Buffers: shared hit=4
   ->  Index Scan using opt_orders_placed_id_idx on opt_orders  (cost=0.42..2788.06 rows=9858 width=30) (actual time=0.012..0.015 rows=20.00 loops=1)
         Index Cond: (ROW(placed_at, id) < ROW('2026-01-14 21:22:00+00'::timestamp with time zone, 10001))
         Index Searches: 1
         Buffers: shared hit=4
 Execution Time: 0.031 ms
```

The row comparison is an **`Index Cond`**: the index scan starts right at the cursor and reads 20 rows, 4 buffers. At every depth, five runs each:

| Page starts at row | `OFFSET` | Buffers | Keyset | Buffers |
|---:|---:|---:|---:|---:|
| 0 | 0.05 ms | 4 | 0.05 ms | 4 |
| 1,000 | 0.19 ms | 17 | 0.06 ms | 5 |
| 10,000 | 1.40 ms | 135 | 0.07 ms | 4 |
| 50,000 | 6.76 ms | 657 | 0.08 ms | 5 |
| 100,000 | 13.74 ms | 1,310 | 0.08 ms | 5 |
| 140,000 | 18.82 ms | 1,832 | 0.09 ms | 4 |

`OFFSET` grows with the depth, about 0.13 ms per 1,000 rows skipped here; keyset stays flat. On a table of 50 million orders, the bottom of `OFFSET`'s column is seconds.

### 3.4 Keyset doesn't drift

Lesson 2.5's other problem with `OFFSET`: rows that shift between pages. A new order arrives while a user reads page 1:

```sql
BEGIN;
SELECT id, placed_at FROM lab.opt_orders ORDER BY placed_at DESC, id DESC LIMIT 5;      -- page 1
INSERT INTO lab.opt_orders (customer_id, status, total_amount, placed_at)
VALUES (42, 'paid', 30.00, '2026-07-28 08:05+00');                                      -- a new order
SELECT id, placed_at FROM lab.opt_orders ORDER BY placed_at DESC, id DESC LIMIT 5 OFFSET 5;   -- page 2, OFFSET
SELECT id, placed_at FROM lab.opt_orders
WHERE  (placed_at, id) < ('2026-07-28 07:52+00', 149996)
ORDER  BY placed_at DESC, id DESC LIMIT 5;                                              -- page 2, keyset
ROLLBACK;
```

```
   id   |       placed_at
--------+------------------------
 150000 | 2026-07-28 08:00:00+00
 149999 | 2026-07-28 07:58:00+00
 149998 | 2026-07-28 07:56:00+00
 149997 | 2026-07-28 07:54:00+00
 149996 | 2026-07-28 07:52:00+00           ← last row of page 1

   id   |       placed_at                    (OFFSET 5)
--------+------------------------
 149996 | 2026-07-28 07:52:00+00           ← shown again
 149995 | 2026-07-28 07:50:00+00
 ...

   id   |       placed_at                    (keyset)
--------+------------------------
 149995 | 2026-07-28 07:50:00+00           ← continues where page 1 ended
 149994 | 2026-07-28 07:48:00+00
 ...
```

The new order pushed every row down one place, so `OFFSET 5` showed order 149996 a second time. Keyset continued after 149996, whatever was inserted above it.

### 3.5 Getting keyset right

**A unique tie-breaker.** Without `id`, the cursor is only a timestamp, and rows sharing it are lost. Three orders placed in the same second, in a transaction:

```
page 1:                     150007 | 09:00:00,   150006 | 09:00:00
page 2, WHERE placed_at < '09:00':            150000 | 08:00:00, 149999 | 07:58:00
page 2, WHERE (placed_at, id) < ('09:00', 150006):   150005 | 09:00:00, 150000 | 08:00:00
```

With the timestamp alone, order 150005 is skipped: it's neither in page 1 nor after 09:00. Always end the sort and the cursor with a unique column.

**The row comparison, not its expansion.** `(a, b) < (x, y)` means `a < x OR (a = x AND b < y)`, and you can write it that way. Don't:

```sql
WHERE placed_at < '2026-01-14 21:22+00'
   OR (placed_at = '2026-01-14 21:22+00' AND id < 10001)
```

```
   ->  Index Scan using opt_orders_placed_id_idx on opt_orders  (...) (actual time=15.643..15.646 rows=20.00 loops=1)
         Filter: ((placed_at < '2026-01-14 21:22:00+00'::timestamp with time zone) OR (...))
         Rows Removed by Filter: 140000
 Execution Time: 15.663 ms
```

Same result, but the planner can't turn the `OR` into an index range: it's a **`Filter`**, and the scan reads the 140,000 rows before the cursor, as slow as `OFFSET`. If an ORM can only produce the `OR` form, adding a redundant `placed_at <= '2026-01-14 21:22+00' AND (…)` gives the index a range to start from (0.09 ms).

**Same direction for every column.** The row comparison works when all sort columns go the same way (`DESC, DESC` or `ASC, ASC`). For `ORDER BY placed_at DESC, id ASC`, there's no single row comparison; use the expanded form with the redundant range above, or keep the directions aligned.

**"Previous page"** reverses the comparison and the order, then flips the rows back:

```sql
SELECT id, placed_at FROM (
    SELECT id, placed_at FROM lab.opt_orders
    WHERE  (placed_at, id) > ('2026-01-14 21:22+00', 10001)    -- first row of the current page
    ORDER  BY placed_at, id
    LIMIT  20
) p
ORDER BY placed_at DESC, id DESC;
```

The inner query is an `Index Only Scan Backward` with the same `Index Cond`: as fast as going forward.

What keyset can't do is "jump to page 47". For feeds, infinite scroll, APIs and batch jobs (Lesson 12.4 backfills in primary-key batches the same way), that's no loss. For admin tables where users do jump to page 47, keep `OFFSET`, limit how deep it can go, or filter first so there are few pages.

### 3.6 "Is there a next page?" without `count(*)`

Many pages show "Page 3 of 7,125" or decide whether to show a "Next" button by counting:

```
SELECT count(*) FROM lab.opt_orders WHERE status <> 'cancelled';    -- 14.0 ms, every page view
```

The count reads every matching row (Lesson 10.2): 14 ms here, seconds on a big table, on every page view. Alternatives:

- **"Next" button**: fetch `LIMIT 21` for a page of 20. If 21 rows came back, there's a next page; show 20. **0.03 ms**.
- **"About 142,000 orders"**: the planner's estimate, `SELECT reltuples FROM pg_class WHERE oid = 'lab.opt_orders'::regclass`, **0.02 ms**, for the whole table. For a filtered count, the `rows=` of `EXPLAIN` (without `ANALYZE`) gives an estimate in under a millisecond.
- **An exact count that matters** (an invoice, a dashboard tile) can be maintained by a trigger or computed periodically into a summary table (Lesson 7.3).

---

## 4. Aggregate first, join last

The "top 10 customers by revenue" report, written the natural way:

```sql
EXPLAIN (ANALYZE)
SELECT c.id, c.full_name, c.city, sum(o.total_amount) AS revenue
FROM   lab.opt_customers c
JOIN   lab.opt_orders o ON o.customer_id = c.id
WHERE  o.status <> 'cancelled'
GROUP  BY c.id, c.full_name, c.city
ORDER  BY revenue DESC, c.id
LIMIT  10;
```

```
 Limit  (actual time=75.207..75.212 rows=10.00 loops=1)
   ->  Sort  (...)
         Sort Key: (sum(o.total_amount)) DESC, c.id
         ->  HashAggregate  (cost=4647.38..4772.38 rows=10000 width=61) (actual time=70.791..73.147 rows=9500.00 loops=1)
               Group Key: c.id
               Batches: 1  Memory Usage: 4113kB
               ->  Hash Join  (cost=311.00..3935.10 rows=142455 width=35) (actual time=2.456..40.496 rows=142500.00 loops=1)
                     Hash Cond: (o.customer_id = c.id)
                     ->  Seq Scan on opt_orders o  (...) (actual time=0.007..14.616 rows=142500.00 loops=1)
                     ->  Hash  (...)
                           ->  Seq Scan on opt_customers c  (...) (actual time=0.004..0.741 rows=10000.00 loops=1)
```

The join happens first: **142,500 orders** each matched with their customer and carrying the customer's name and city through the aggregation, only for 10 rows to be shown. The names are only needed for those 10. Aggregate the orders by `customer_id` first, keep the top 10, then join:

```sql
EXPLAIN (ANALYZE)
WITH top AS (
    SELECT customer_id, sum(total_amount) AS revenue
    FROM   lab.opt_orders
    WHERE  status <> 'cancelled'
    GROUP  BY customer_id
    ORDER  BY revenue DESC, customer_id
    LIMIT  10
)
SELECT c.id, c.full_name, c.city, top.revenue
FROM   top
JOIN   lab.opt_customers c ON c.id = top.customer_id
ORDER  BY top.revenue DESC, c.id;
```

```
 Nested Loop  (actual time=45.736..45.765 rows=10.00 loops=1)
   ->  Limit  (actual time=45.712..45.715 rows=10.00 loops=1)
         ->  Sort  (...)
               ->  HashAggregate  (cost=3962.27..4087.46 rows=10015 width=40) (actual time=42.265..44.442 rows=9500.00 loops=1)
                     Group Key: opt_orders.customer_id
                     ->  Seq Scan on opt_orders  (...) (actual time=0.008..13.383 rows=142500.00 loops=1)
   ->  Index Scan using opt_customers_pkey on opt_customers c  (...) (actual time=0.004..0.004 rows=1.00 loops=10)
         Index Cond: (id = opt_orders.customer_id)
```

10 lookups by primary key instead of a 142,500-row join. Medians: **70.7 ms → 41.0 ms**, with the same 10 rows (checked with `EXCEPT` both ways). The planner can't do this rewrite itself: it doesn't know that joining afterwards gives the same result.

Note the **`c.id` / `customer_id` tie-breaker** in both versions. The top customers here all have exactly the same revenue (3,399.75); without a tie-breaker, the two queries would be free to return different "top 10s" and both be correct, which makes any comparison (or a cached page) unreliable. Lesson 17.2 uses the same rewrite on ShopNest's best-sellers query.

---

## 5. `NOT IN` vs `NOT EXISTS`

"Customers who never had a cancelled order", two ways:

```sql
SELECT count(*) FROM lab.opt_customers c
WHERE  c.id NOT IN (SELECT customer_id FROM lab.opt_orders WHERE status = 'cancelled');

SELECT count(*) FROM lab.opt_customers c
WHERE  NOT EXISTS (SELECT 1 FROM lab.opt_orders o WHERE o.customer_id = c.id AND o.status = 'cancelled');
```

With the default `work_mem` both take **12.2 ms** and return 9,500. Their plans differ:

```
 NOT IN:
   ->  Seq Scan on opt_customers c  (...) (actual time=10.586..11.692 rows=9500.00 loops=1)
         Filter: (NOT (ANY (id = (hashed SubPlan 1).col1)))
         SubPlan 1
           ->  Seq Scan on opt_orders  (...) (actual time=0.010..9.388 rows=7500.00 loops=1)

 NOT EXISTS:
   ->  Hash Right Anti Join  (...) (actual time=11.034..11.728 rows=9500.00 loops=1)
         Hash Cond: (o.customer_id = c.id)
```

`NOT EXISTS` is an **anti-join** (Lesson 10.2, section 3.6), with all three join strategies to choose from, and it can spill to disk. `NOT IN` is a **hashed subplan**: the subquery's 7,500 rows in a hash table, which must fit in `work_mem`. If it doesn't fit, for example because the shop has grown, or because someone lowered `work_mem`:

```sql
SET work_mem = '64kB';
```

```
 NOT IN:
 Aggregate  (cost=16683161.00..16683161.01 rows=1 width=8) (actual time=7352.198..7352.200 rows=1.00 loops=1)
   ->  Seq Scan on opt_customers c  (...) (actual time=122.601..7351.065 rows=9500.00 loops=1)
         Filter: (NOT (ANY (id = (SubPlan 1).col1)))
         SubPlan 1
           ->  Materialize  (...) (actual time=0.001..0.395 rows=7137.52 loops=10000)
                 Storage: Disk  Maximum Storage: 132kB
 Execution Time: 7468.159 ms

 NOT EXISTS:
   ->  Hash Right Anti Join  (...) (actual time=11.175..13.119 rows=9500.00 loops=1)
         ->  Hash  (...)
               Buckets: 4096  Batches: 8  Memory Usage: 80kB
 Execution Time: 13.580 ms
```

`NOT IN` falls back to a plain subplan: for **each** of the 10,000 customers, it reads through the list of cancelled orders again (`loops=10000`), 7.5 **seconds**. `NOT EXISTS` split its hash into 8 batches and took 13.6 ms. Same query, same data; one of them has a cliff in it.

And `NOT IN` has the `NULL` problem of Lesson 4.4: if the subquery returns a single `NULL`, `x NOT IN (…)` is never true:

```sql
SELECT count(*) FROM lab.opt_customers
WHERE  id NOT IN (SELECT customer_id FROM lab.opt_orders WHERE status = 'cancelled' UNION ALL SELECT NULL);
```

```
 count
-------
     0
```

PostgreSQL can't turn `NOT IN` into an anti-join because of that `NULL` rule. **Write `NOT EXISTS`.** (`NOT IN` with a short literal list, `status NOT IN ('cancelled', 'refunded')`, is fine.)

---

## 6. Three more patterns

### 6.1 `OR` across joined tables → `UNION`

Support searches by order number *or* customer name in one box:

```sql
EXPLAIN (ANALYZE)
SELECT o.id FROM lab.opt_orders o JOIN lab.opt_customers c ON c.id = o.customer_id
WHERE  o.id = 77777 OR c.full_name = 'Customer 4242';
```

```
 Hash Join  (cost=311.00..3579.75 rows=16 width=8) (actual time=2.844..30.567 rows=16.00 loops=1)
   Hash Cond: (o.customer_id = c.id)
   Join Filter: ((o.id = 77777) OR (c.full_name = 'Customer 4242'::text))
   Rows Removed by Join Filter: 149984
 Execution Time: 30.640 ms
```

The condition spans both tables, so it can only be checked after the join: every order joined with its customer, 149,984 pairs thrown away. Lesson 10.2's `BitmapOr` combines conditions on *one* table. Split the `OR` into one query per branch:

```sql
EXPLAIN (ANALYZE)
SELECT o.id FROM lab.opt_orders o WHERE o.id = 77777
UNION
SELECT o.id FROM lab.opt_orders o JOIN lab.opt_customers c ON c.id = o.customer_id
WHERE  c.full_name = 'Customer 4242';
```

```
 Unique  (actual time=0.569..0.575 rows=16.00 loops=1)
   ->  Sort  (...)
         ->  Append  (...)
               ->  Index Only Scan using opt_orders_pkey on opt_orders o  (...) (actual time=0.009..0.009 rows=1.00 loops=1)
                     Index Cond: (id = 77777)
               ->  Nested Loop  (...) (actual time=0.227..0.535 rows=15.00 loops=1)
                     ->  Seq Scan on opt_customers c  (...)
                           Filter: (full_name = 'Customer 4242'::text)
                     ->  Bitmap Heap Scan on opt_orders o_1  (...)
 Execution Time: 0.597 ms
```

Each branch uses the best path for its own condition: **30.6 → 0.6 ms**. `UNION` removes duplicates (an order matching both branches appears once), at the cost of the `Sort` + `Unique`; when the branches can't overlap, `UNION ALL` skips that step. (An index on `full_name`, or a trigram index for partial names, Lesson 9.3, would speed up the second branch further.)

### 6.2 Correlated subqueries in `SELECT` → one join

```sql
EXPLAIN (ANALYZE)
SELECT c.id, c.full_name,
       (SELECT count(*)       FROM lab.opt_orders o WHERE o.customer_id = c.id) AS orders,
       (SELECT max(placed_at) FROM lab.opt_orders o WHERE o.customer_id = c.id) AS last_order
FROM   lab.opt_customers c
WHERE  c.city = 'Dhaka';
```

```
 Seq Scan on opt_customers c  (cost=0.00..129313.31 rows=2000 width=37) (actual time=6.648..35.634 rows=2000.00 loops=1)
   SubPlan 1
     ->  Aggregate  (...) (actual time=0.003..0.003 rows=1.00 loops=2000)
           ->  Index Only Scan using opt_orders_cust_idx on opt_orders o  (...) (actual ... loops=2000)
   SubPlan 2
     ->  Aggregate  (...) (actual time=0.010..0.011 rows=1.00 loops=2000)
           ->  Bitmap Heap Scan on opt_orders o_1  (...) (actual ... loops=2000)
                 Heap Blocks: exact=30000
 JIT:
   ...
 Execution Time: 51.829 ms
```

Each subquery runs once per customer: 2 × 2,000 index lookups, the second one visiting all 30,000 of their orders' pages. (The total cost, 129,313, passed `jit_above_cost`, so JIT compilation added 7 ms of its own.) The same numbers from one join and one `GROUP BY`:

```sql
SELECT c.id, c.full_name, count(o.id) AS orders, max(o.placed_at) AS last_order
FROM   lab.opt_customers c
LEFT   JOIN lab.opt_orders o ON o.customer_id = c.id
WHERE  c.city = 'Dhaka'
GROUP  BY c.id, c.full_name;
```

```
 HashAggregate  (...) (actual time=26.850..27.071 rows=2000.00 loops=1)
   ->  Hash Right Join  (...) (actual time=0.882..22.561 rows=30000.00 loops=1)
 Execution Time: 27.244 ms
```

**51.8 → 27.2 ms**, and every extra figure (sum, average) is one more aggregate, not one more subquery per row. `LEFT JOIN` and `count(o.id)` (not `count(*)`) keep customers without orders with a count of 0. A correlated subquery is fine for a handful of rows, or when it's a cheap index lookup the planner can't express as a join; over thousands of rows, it's a loop.

### 6.3 CTEs: inlined unless you say otherwise

Since PostgreSQL 12, a `WITH` query that's used once and has no side effects is **inlined**: the planner treats it as part of the main query and pushes conditions into it.

```sql
EXPLAIN (ANALYZE, TIMING OFF)
WITH recent AS (SELECT * FROM lab.opt_orders WHERE status = 'paid')
SELECT * FROM recent WHERE customer_id = 42;
```

```
 Bitmap Heap Scan on opt_orders  (cost=4.41..59.93 rows=2 width=39) (actual rows=0.00 loops=1)
   Filter: (status = 'paid'::text)
   Rows Removed by Filter: 15
   ->  Bitmap Index Scan on opt_orders_cust_idx  (...)
         Index Cond: (customer_id = 42)
 Execution Time: 0.049 ms
```

`customer_id = 42` reached the index. `AS MATERIALIZED` makes the CTE compute its result first, as all CTEs did before version 12:

```
 CTE Scan on recent  (cost=3250.00..3753.44 rows=2 width=72) (actual rows=0.00 loops=1)
   Filter: (customer_id = 42)
   Rows Removed by Filter: 22500
   Storage: Memory  Maximum Storage: 1663kB
   CTE recent
     ->  Seq Scan on opt_orders  (...) (actual rows=22500.00 loops=1)
 Execution Time: 11.081 ms
```

All 22,500 paid orders computed and stored, then filtered: **0.05 → 11 ms**. Use `MATERIALIZED` deliberately: when a CTE is referenced several times and is expensive, or to stop the planner from pushing a condition into it that makes a worse plan. Queries written for PostgreSQL 11 and earlier sometimes relied on the old behaviour as an "optimization fence"; on newer versions they get the inlined plan unless they say `MATERIALIZED`.

---

## 7. Conditions an index can't use

A condition can use an index only if it compares the **indexed expression** with something computed before the scan. `date_trunc` on the column breaks that, even with section 3's index on `placed_at`:

```sql
EXPLAIN (ANALYZE, TIMING OFF)
SELECT count(*) FROM lab.opt_orders
WHERE  date_trunc('day', placed_at AT TIME ZONE 'UTC') = '2026-03-15';
```

```
   ->  Seq Scan on opt_orders  (cost=0.00..4000.00 rows=750 width=0) (actual rows=720.00 loops=1)
         Filter: (date_trunc('day'::text, (placed_at AT TIME ZONE 'UTC'::text)) = '2026-03-15 00:00:00'::timestamp without time zone)
         Rows Removed by Filter: 149280
 Execution Time: 22.254 ms
```

The same question as a range on the bare column:

```sql
EXPLAIN (ANALYZE, TIMING OFF)
SELECT count(*) FROM lab.opt_orders
WHERE  placed_at >= '2026-03-15 00:00+00' AND placed_at < '2026-03-16 00:00+00';
```

```
   ->  Index Only Scan using opt_orders_placed_id_idx on opt_orders  (cost=0.42..26.68 rows=713 width=0) (actual rows=720.00 loops=1)
         Index Cond: ((placed_at >= '2026-03-15 00:00:00+00'::timestamp with time zone) AND (placed_at < '2026-03-16 00:00:00+00'::timestamp with time zone))
 Execution Time: 0.136 ms
```

**22.3 → 0.14 ms**, and a correct estimate (713 for 720, instead of the default 750 guess, Lesson 10.3). The same applies to `placed_at::date = …` (14 ms, a parallel Seq Scan), `lower(email) = …` without an expression index, `customer_id + 0 = 42` (6 ms instead of an index lookup), and comparing a column with a value of another type that forces the *column* to be converted. Move the computation to the constant's side; when you can't (case-insensitive search), index the expression (Lesson 9.2).

---

## 8. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Querying child rows in a loop (N+1) | 51 queries per page, 119 ms on a 2 ms network | `= ANY($1)` per level, or `LATERAL` + `json_agg`; ORM eager loading |
| Testing N+1 only on a laptop | "It's fast" locally (2.7 ms) | Measure with real latency, or count queries per request |
| `OFFSET` on deep pages | Time grows with the page (18.8 ms at 140,000) | Keyset pagination with a matching index |
| Keyset cursor without a unique tie-breaker | Rows with the same timestamp skipped | `(placed_at, id)` in the sort, the cursor and the index |
| Keyset written as `a < x OR (a = x AND b < y)` | `Filter`, reads everything before the cursor | Row comparison `(a, b) < (x, y)` |
| `count(*)` on every page for "page X of Y" | A full count per page view | `LIMIT n + 1`; `reltuples` or `EXPLAIN` estimates |
| Joining before aggregating for a top-N | 142,500 rows joined to show 10 | Aggregate and limit first, join last |
| Top-N without a tie-breaker | Different rows on each run | Add a unique column to `ORDER BY` |
| `NOT IN (SELECT …)` | 7.5 s when the subquery outgrows `work_mem`; 0 rows with one `NULL` | `NOT EXISTS` |
| `OR` across joined tables | Join everything, filter afterwards | `UNION` (or `UNION ALL`) of one query per branch |
| Correlated subqueries in the select list over many rows | One subquery per row per column | `LEFT JOIN … GROUP BY`, or one `LATERAL` |
| `AS MATERIALIZED` (or pre-12 CTE habits) by default | Conditions don't reach the indexes | Let CTEs inline; materialize deliberately |
| Functions on the indexed column in `WHERE` | Seq Scan, default estimates | Range on the bare column, or an expression index |

---

## 9. Exercises

Use the lab tables with `opt_orders_placed_id_idx` from section 3. Wrap anything that writes in `BEGIN … ROLLBACK`.

**Q1.** Compare `LIMIT 20 OFFSET 50000` and keyset pagination for the same page of the feed. How do you find the cursor for the keyset version? Compare rows read, buffers and time.

**Q2.** In a transaction, insert three orders with the same `placed_at` (later than all others), and show that a keyset cursor on `placed_at` alone skips one of them, while `(placed_at, id)` doesn't.

**Q3.** The VIP dashboard shows the 20 first VIP customers with their 3 most recent orders each. Write it as one query, without N+1, and look at the plan: how many orders does it read per customer?

**Q4.** A colleague writes `SELECT count(*) FROM lab.opt_customers WHERE id NOT IN (SELECT referred_by_id FROM shop.customers)` for "customers nobody referred" (imagine both tables were related). It returns 0. Why, and what's the fix? Reproduce the effect on the lab tables with `UNION ALL SELECT NULL`.

**Q5.** Write the "previous page" query for the keyset feed, starting from the first row of the current page `('2026-01-14 21:22+00', 10001)`. Check the plan.

**Q6.** For each condition, say whether it can use `opt_orders_placed_id_idx`, and rewrite the ones that can't: (a) `(placed_at AT TIME ZONE 'UTC')::date = '2026-03-15'` (b) `placed_at > now() - interval '7 days'` (c) `extract(year FROM placed_at) = 2026` (d) `placed_at::text LIKE '2026-03%'`

**Q7.** The "top customers" report must show each customer's city and their number of orders too. Extend section 4's rewrite without joining before aggregating.

**Q8.** An API endpoint takes 120 ms; `EXPLAIN ANALYZE` of each of its queries shows under 1 ms. What do you suspect, and how do you confirm it from the database side? (Hint: Lesson 10.5.)

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** The cursor is the last row of the previous page; to test, compute it with the `OFFSET` query itself:

```sql
SELECT placed_at, id FROM lab.opt_orders ORDER BY placed_at DESC, id DESC OFFSET 49999 LIMIT 1;
-- 2026-05-19 21:22:00+00 | 100001

EXPLAIN (ANALYZE)
SELECT id, customer_id, total_amount, placed_at FROM lab.opt_orders
ORDER  BY placed_at DESC, id DESC LIMIT 20 OFFSET 50000;

EXPLAIN (ANALYZE)
SELECT id, customer_id, total_amount, placed_at FROM lab.opt_orders
WHERE  (placed_at, id) < ('2026-05-19 21:22+00', 100001)
ORDER  BY placed_at DESC, id DESC LIMIT 20;
```

`OFFSET`: 50,020 rows from the index, 657 buffers, 6.8 ms. Keyset: 20 rows, 5 buffers, 0.08 ms. Both return the same 20 orders. In the application, the cursor comes from the client: the API returns it with each page (often encoded as an opaque string), and the client sends it back for the next one.

**A2.**

```sql
BEGIN;
INSERT INTO lab.opt_orders (customer_id, status, total_amount, placed_at)
SELECT 7, 'paid', 20.00, '2026-07-28 09:00+00' FROM generate_series(1, 3)
RETURNING id;                                        -- 150005, 150006, 150007 here
SELECT id, placed_at FROM lab.opt_orders ORDER BY placed_at DESC, id DESC LIMIT 2;
-- page 1: 150007, 150006

SELECT id, placed_at FROM lab.opt_orders WHERE placed_at < '2026-07-28 09:00+00'
ORDER  BY placed_at DESC, id DESC LIMIT 2;
-- 150000, 149999                       → 150005 was never shown

SELECT id, placed_at FROM lab.opt_orders WHERE (placed_at, id) < ('2026-07-28 09:00+00', 150006)
ORDER  BY placed_at DESC, id DESC LIMIT 2;
-- 150005, 150000                       → nothing lost
ROLLBACK;
```

Your ids depend on the sequence (rolled-back inserts still use up ids). With the timestamp alone, the cursor can't say "the rows at 09:00 *after* 150006", so the third one falls between the pages.

**A3.**

```sql
SELECT c.id, o.id AS order_id, o.placed_at
FROM   (SELECT id FROM lab.opt_customers WHERE tier = 'vip' ORDER BY id LIMIT 20) c
CROSS  JOIN LATERAL (
    SELECT id, placed_at FROM lab.opt_orders
    WHERE  customer_id = c.id
    ORDER  BY placed_at DESC
    LIMIT  3
) o;
```

```
 Nested Loop  (...) (actual rows=60.00 loops=1)
   ->  Limit  (...) (actual rows=20.00 loops=1)
   ->  Limit  (...) (actual rows=3.00 loops=20)
         ->  Sort  (...) (actual rows=3.00 loops=20)
               Sort Method: top-N heapsort  Memory: 25kB
               ->  Bitmap Heap Scan on opt_orders  (...) (actual rows=15.00 loops=20)
 Execution Time: 0.503 ms
```

`LATERAL` with `LIMIT 3` is "top N per group" (Lesson 4.4). It reads all 15 orders of each customer and keeps the 3 newest. With an index on `(customer_id, placed_at DESC)`, it would read exactly 3 per customer, without the sort. (`CROSS JOIN LATERAL` drops customers without orders; `LEFT JOIN LATERAL … ON true` keeps them.)

**A4.** If any `referred_by_id` is `NULL` (most customers weren't referred by anyone), `id NOT IN (…, NULL, …)` is `NULL` for every `id` that isn't in the list, never true: 0 rows (Lesson 4.4). On the lab tables:

```sql
SELECT count(*) FROM lab.opt_customers
WHERE  id NOT IN (SELECT customer_id FROM lab.opt_orders WHERE status = 'cancelled' UNION ALL SELECT NULL);
-- 0
```

The fix is `NOT EXISTS`, which compares row by row with `=` and ignores `NULL`s:

```sql
SELECT count(*) FROM shop.customers c
WHERE  NOT EXISTS (SELECT 1 FROM shop.customers r WHERE r.referred_by_id = c.id);
```

It's also immune to section 5's performance cliff.

**A5.**

```sql
SELECT id, placed_at FROM (
    SELECT id, placed_at FROM lab.opt_orders
    WHERE  (placed_at, id) > ('2026-01-14 21:22+00', 10001)
    ORDER  BY placed_at, id
    LIMIT  20
) p
ORDER BY placed_at DESC, id DESC;
```

```
 Limit  (...) (actual rows=3.00 loops=1)          -- shown with LIMIT 3
   ->  Index Only Scan Backward using opt_orders_placed_id_idx on opt_orders  (...)
         Index Cond: (ROW(placed_at, id) > ROW('2026-01-14 21:22:00+00'::timestamp with time zone, 10001))
 Execution Time: 0.019 ms
```

The inner query walks the `DESC` index backwards, starting at the cursor; the outer one restores the feed's order. (It's an index-only scan here because the query only needs `id` and `placed_at`, both in the index.)

**A6.** (a) No: the cast is applied to the column. Rewrite: `placed_at >= '2026-03-15 00:00+00' AND placed_at < '2026-03-16 00:00+00'`. (b) Yes: `now() - interval '7 days'` is computed once, before the scan; the column is bare. (c) No. Rewrite: `placed_at >= '2026-01-01 00:00+00' AND placed_at < '2027-01-01 00:00+00'`. (d) No, and also fragile (the text form depends on `DateStyle` and the time zone). Rewrite as the March range. For all of them, decide which time zone "the day" or "the month" is in, and write the bounds in it (Lesson 2.1).

**A7.**

```sql
WITH top AS (
    SELECT customer_id, sum(total_amount) AS revenue, count(*) AS orders
    FROM   lab.opt_orders
    WHERE  status <> 'cancelled'
    GROUP  BY customer_id
    ORDER  BY revenue DESC, customer_id
    LIMIT  10
)
SELECT c.id, c.full_name, c.city, top.orders, top.revenue
FROM   top
JOIN   lab.opt_customers c ON c.id = top.customer_id
ORDER  BY top.revenue DESC, c.id;
```

Everything computed from orders goes into the aggregation; everything that describes the customer comes from the join on the 10 rows.

**A8.** Many fast queries per request, N+1 (or several sequential queries that could be one), so the time is round trips, not execution. From the database side, `pg_stat_statements` (Lesson 10.5) shows a cheap query (`mean_exec_time` well under 1 ms) with a `calls` count far higher than the endpoint's request count: 50 calls per request means 50 round trips per request. The application's logs or tracing (one span per query) confirm it.

</details>

---

## Summary

- **N+1**: one query per child row costs a round trip each. On a 2 ms network, a 50-customer page took **119 ms** as 51 queries, **5.5 ms** as two (`= ANY($1)`), **4.3 ms** as one (`LATERAL` + `json_agg`). Locally the difference was small (2.7 vs 0.9 ms), which is why it's missed.
- **`OFFSET`** reads and discards every skipped row: 140,020 rows and 18.8 ms for page 7,001. **Keyset pagination**, `WHERE (placed_at, id) < ($1, $2) ORDER BY placed_at DESC, id DESC LIMIT 20` with a matching index, read 20 rows in **0.09 ms** at every depth and doesn't show rows twice when new ones arrive. Use a unique tie-breaker, the row comparison (the `OR` form was a `Filter`, 15.7 ms), and the same direction for all columns.
- Instead of `count(*)` on each page: `LIMIT n + 1` for "next", `reltuples` or `EXPLAIN` for an approximate total.
- **Aggregate first, join last**: the top-10 report went from 70.7 to 41.0 ms. Give top-N queries a tie-breaker.
- **`NOT EXISTS`, not `NOT IN`**: equal at 12 ms, but `NOT IN` took **7.5 s** when its subquery outgrew `work_mem`, and returns nothing if the subquery yields a `NULL`.
- **`OR` across joined tables** → `UNION` (30.6 → 0.6 ms). **Correlated subqueries per row** → one `LEFT JOIN … GROUP BY` (51.8 → 27.2 ms). **CTEs** inline since PostgreSQL 12; `AS MATERIALIZED` hid an index (0.05 → 11 ms).
- Keep indexed columns **bare** in `WHERE`: `date_trunc('day', …)` took 22.3 ms, the same range 0.14 ms.

**Next:** [Lesson 10.5: `pg_stat_statements`](5_pg_stat_statements.md). Finding which queries to rewrite in the first place: the extension that records every query's calls, total and mean time, rows and buffers, and how to spot N+1 storms and the queries that cost the most in total.
