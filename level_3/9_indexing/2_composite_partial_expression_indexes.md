# Lesson 9.2: Composite, Partial & Expression Indexes

> **Level:** Advanced · **Time:** about 90 minutes · **Needs:** Lesson 9.1 (with its table `lab.orders_bench`), 3.3 (unique indexes), 8.1 (`IMMUTABLE`)

## What you'll learn

1. **Composite indexes**: one index for "customer 42's latest orders", and the **leftmost-prefix rule** that decides which queries it serves
2. **Skip scan**, new in PostgreSQL 18: when an index helps although its first column isn't in the query (0.15 ms with 5 statuses, not worth it with 20,000 customers)
3. **Column order**: equality first, then range or sort. The wrong order read **443 pages instead of 8**
4. Which single-column indexes a composite index makes **redundant**
5. **Partial indexes**: a work queue from **15.5 ms to 0.013 ms**, with an index **86× smaller** than a full one
6. The trap that shows up in production only: a parameterized query that takes 0.07 ms five times, and **16.6 ms from the sixth execution on**
7. **Expression indexes** for `lower(email)`, why they need `ANALYZE`, the `IMMUTABLE` rule, and indexing one JSONB key
8. **Partial unique indexes**: one active account per email address

> 🔄 This lesson continues with `lab.orders_bench` as Lesson 9.1 left it: 200,000 orders, with indexes on `id`, `customer_id` and `placed_at DESC`. If you don't have it, run section 0 of Lesson 9.1 and the two `CREATE INDEX` statements from its sections 3 and 5.

> 🧪 No migration: everything happens in the `lab` schema. All outputs come from PostgreSQL 18.7 with default settings. Your times will differ; page counts should be very close.

---

## 1. The ShopNest problem

Three queries are still slower than they should be, although every column in them is indexed:

| Query | What happens now | Section |
|---|---|---|
| "My Orders": customer 42's five latest | Reads **all** of the customer's orders, then sorts | 2 |
| Warehouse queue: the 20 oldest pending orders | Reads **194,040 orders** to find 20 | 3 |
| Login: `lower(email) = …` | Ignores the index on `email` | 4 |

An index on a single plain column fits none of them. Each needs one of the three refinements in this lesson: several columns, fewer rows, or a computed value.

---

## 2. Composite indexes

Here's the first query with Lesson 9.1's index on `customer_id`:

```sql
EXPLAIN (ANALYZE)
SELECT id, status, total_amount, placed_at
FROM   lab.orders_bench
WHERE  customer_id = 42
ORDER  BY placed_at DESC
LIMIT  5;
```

```
 Limit  (cost=42.42..42.43 rows=5 width=31) (actual time=0.016..0.017 rows=5.00 loops=1)
   Buffers: shared hit=12
   ->  Sort  (cost=42.42..42.44 rows=10 width=31) (actual time=0.016..0.016 rows=5.00 loops=1)
         Sort Key: placed_at DESC
         Sort Method: quicksort  Memory: 25kB
         Buffers: shared hit=12
         ->  Bitmap Heap Scan on orders_bench  (cost=4.37..42.25 rows=10 width=31) (actual time=0.009..0.013 rows=10.00 loops=1)
               Recheck Cond: (customer_id = 42)
               Heap Blocks: exact=10
               Buffers: shared hit=12
               ->  Bitmap Index Scan on orders_bench_customer_id_idx  (cost=0.00..4.37 rows=10 width=0) (actual time=0.003..0.003 rows=10.00 loops=1)
                     Index Cond: (customer_id = 42)
                     Index Searches: 1
                     Buffers: shared hit=2
```

It reads all ten orders and sorts them to return five. With ten orders that's nothing. For a wholesale customer with 50,000 orders, it's 50,000 rows for every page view.

A **composite index** (multi-column index) has several columns in its key:

```sql
CREATE INDEX orders_bench_cust_placed_idx
    ON lab.orders_bench (customer_id, placed_at DESC);
```

It's sorted by the first column, and **within each value of the first column** by the second. Its entries around customer 42:

```
 customer_id |       placed_at        |    ctid
-------------+------------------------+------------
          42 | 2026-07-07 13:01:30+00 | (1604,82)     ◄─ a search for customer 42 lands here
          42 | 2026-06-16 17:01:30+00 | (1426,53)
          42 | 2026-05-26 21:01:30+00 | (1248,23)
          42 | …                      | …
          42 | 2026-01-01 01:01:30+00 | (0,41)
          43 | 2026-07-07 13:03:00+00 | (1604,83)     ◄─ the dates start over
          43 | 2026-06-16 17:03:00+00 | (1426,54)
```

The same query now:

```sql
EXPLAIN (ANALYZE)
SELECT id, status, total_amount, placed_at
FROM   lab.orders_bench
WHERE  customer_id = 42
ORDER  BY placed_at DESC
LIMIT  5;
```

```
 Limit  (cost=0.42..22.40 rows=5 width=31) (actual time=0.004..0.006 rows=5.00 loops=1)
   Buffers: shared hit=8
   ->  Index Scan using orders_bench_cust_placed_idx on orders_bench  (cost=0.42..44.38 rows=10 width=31) (actual time=0.004..0.005 rows=5.00 loops=1)
         Index Cond: (customer_id = 42)
         Index Searches: 1
         Buffers: shared hit=8
```

No `Sort`, and the `Index Scan` stopped after 5 rows: 3 index pages and 5 table pages. The number stays the same for the customer with 50,000 orders.

### 2.1 The leftmost-prefix rule

A phone book is sorted by last name, then first name. It finds "Hossain", and "Hossain, Karim", quickly. It's no help in finding everyone called Karim. The same is true for an index on `(customer_id, placed_at)`:

| Condition | Can search the index? |
|---|---|
| `customer_id = 42` | Yes: the first column |
| `customer_id = 42 AND placed_at >= …` | Yes: both columns |
| `customer_id = 42 ORDER BY placed_at` | Yes: search and order |
| `placed_at >= …` | **No**: the matching dates are scattered over 20,000 customers |

An index on `(a, b, c)` serves conditions on `a`, on `a, b` and on `a, b, c`. The order in which you write the conditions in the query doesn't matter.

To see the last case, the separate index on `placed_at` has to go. Do it in a transaction, and it comes back afterwards:

```sql
BEGIN;
DROP INDEX lab.orders_bench_placed_at_idx;

EXPLAIN (ANALYZE)
SELECT id, total_amount FROM lab.orders_bench
WHERE  placed_at >= '2026-07-01 00:00+00' AND placed_at < '2026-07-02 00:00+00';
ROLLBACK;
```

```
 Gather  (cost=1000.00..4634.21 rows=865 width=14) (actual time=4.876..7.420 rows=960.00 loops=1)
   Workers Planned: 1
   Workers Launched: 1
   Buffers: shared hit=1783
   ->  Parallel Seq Scan on orders_bench  (cost=0.00..3547.71 rows=509 width=14) (actual time=3.711..4.409 rows=480.00 loops=2)
         Filter: ((placed_at >= '2026-07-01 00:00:00+00'::timestamp with time zone) AND (placed_at < '2026-07-02 00:00:00+00'::timestamp with time zone))
         Rows Removed by Filter: 99520
         Buffers: shared hit=1783
```

The whole table: 1,783 pages, 7.5 ms. (`DROP INDEX` in a transaction is fine in a lab. On a live table, it blocks everyone until the `ROLLBACK`.)

#### PostgreSQL 18: skip scan

PostgreSQL 18 softened the rule. When the first column isn't in the query, it can search the index **once per distinct value of that column** and skip what's in between. Whether that pays off depends on **how many distinct values** there are.

`customer_id` has 20,000, and the planner preferred to read the table, as you just saw. `status` has five:

```sql
BEGIN;
DROP INDEX lab.orders_bench_placed_at_idx;
CREATE INDEX orders_bench_status_placed_idx ON lab.orders_bench (status, placed_at);

EXPLAIN (ANALYZE)
SELECT id, total_amount FROM lab.orders_bench
WHERE  placed_at >= '2026-07-01 00:00+00' AND placed_at < '2026-07-02 00:00+00';
ROLLBACK;
```

```
 Bitmap Heap Scan on orders_bench  (cost=35.38..1528.99 rows=865 width=14) (actual time=0.065..0.127 rows=960.00 loops=1)
   Recheck Cond: ((placed_at >= '2026-07-01 00:00:00+00'::timestamp with time zone) AND (placed_at < '2026-07-02 00:00:00+00'::timestamp with time zone))
   Heap Blocks: exact=10
   Buffers: shared hit=50
   ->  Bitmap Index Scan on orders_bench_status_placed_idx  (cost=0.00..35.16 rows=865 width=0) (actual time=0.061..0.061 rows=960.00 loops=1)
         Index Cond: ((placed_at >= '2026-07-01 00:00:00+00'::timestamp with time zone) AND (placed_at < '2026-07-02 00:00:00+00'::timestamp with time zone))
         Index Searches: 11
         Buffers: shared hit=40
 Execution Time: 0.153 ms
```

**`Index Searches: 11`** gives it away: 11 descents from the root for 5 statuses, where a normal range needs 1. The result is 0.15 ms instead of 7.5 ms. (This is a second run; the first took 0.42 ms with a cold index.)

An index starting with `placed_at` answers the same query with 1 search and 17 pages, against 11 searches and 50 pages. In this small case both take about 0.15 ms. So **design** your indexes by the leftmost-prefix rule, and treat skip scan as a bonus: it may save you an extra index when the first column has only a handful of values.

### 2.2 Column order: equality first, then range or sort

"Customer 42's orders since April" has an equality and a range. Compare both orders:

```sql
BEGIN;
DROP INDEX lab.orders_bench_customer_id_idx, lab.orders_bench_placed_at_idx;

-- A: (customer_id, placed_at DESC)
EXPLAIN (ANALYZE)
SELECT id, total_amount FROM lab.orders_bench
WHERE  customer_id = 42 AND placed_at >= '2026-04-01 00:00+00';

-- B: (placed_at, customer_id)
DROP INDEX lab.orders_bench_cust_placed_idx;
CREATE INDEX orders_bench_placed_cust_idx ON lab.orders_bench (placed_at, customer_id);
EXPLAIN (ANALYZE)
SELECT id, total_amount FROM lab.orders_bench
WHERE  customer_id = 42 AND placed_at >= '2026-04-01 00:00+00';
ROLLBACK;
```

```
-- A
 Bitmap Heap Scan on orders_bench  (cost=4.48..27.53 rows=6 width=14) (actual time=0.017..0.023 rows=5.00 loops=1)
   Recheck Cond: ((customer_id = 42) AND (placed_at >= '2026-04-01 00:00:00+00'::timestamp with time zone))
   Heap Blocks: exact=5
   Buffers: shared hit=8
   ->  Bitmap Index Scan on orders_bench_cust_placed_idx  (cost=0.00..4.48 rows=6 width=0) (actual time=0.008..0.008 rows=5.00 loops=1)
         Index Cond: ((customer_id = 42) AND (placed_at >= '2026-04-01 00:00:00+00'::timestamp with time zone))

-- B (second run)
 Index Scan using orders_bench_placed_cust_idx on orders_bench  (cost=0.42..2912.55 rows=6 width=14) (actual time=0.214..1.560 rows=5.00 loops=1)
   Index Cond: ((placed_at >= '2026-04-01 00:00:00+00'::timestamp with time zone) AND (customer_id = 42))
   Index Searches: 1
   Buffers: shared hit=443
```

**8 pages against 443**, for the same five rows. In A, all matching entries are next to each other. In B, the search starts at 1 April and goes through every customer's entries up to the end of the index, checking `customer_id` on each.

⚠️ Both plans list both conditions under `Index Cond`, and nothing in B says "removed by filter". Only the `Buffers` show that B reads most of the index.

**The rule: equality columns first, then the range or sort column.** After the first range column, the entries for further columns are no longer next to each other.

- With **several equality columns**, their order doesn't matter for that query: `(status, customer_id)` and `(customer_id, status)` both go straight to the matching entries. Put the column first that other queries use alone.
- With **a range and a different sort column**, you have to choose: `WHERE customer_id = 42 AND total_amount > 100 ORDER BY placed_at DESC LIMIT 5`. `(customer_id, placed_at)` avoids the sort and filters the amounts; `(customer_id, total_amount)` finds the rows and sorts them. With a small `LIMIT` and a condition most rows fulfil, take the sort column.

### 2.3 Sort direction

For one column, `ASC` or `DESC` makes no difference (Lesson 9.1). With two, the index `(customer_id, placed_at DESC)` can be read forwards or backwards:

| `ORDER BY` | Plan |
|---|---|
| `customer_id, placed_at DESC` | `Index Scan` |
| `customer_id DESC, placed_at` | `Index Scan Backward` (everything reversed) |
| `customer_id, placed_at` | `Index Scan` + **`Incremental Sort`** |

The third is neither of the two directions:

```
 Limit  (cost=1.24..3.18 rows=20 width=24) (actual time=0.026..0.028 rows=20.00 loops=1)
   Buffers: shared hit=24
   ->  Incremental Sort  (cost=1.24..19409.92 rows=200000 width=24) (actual time=0.025..0.026 rows=20.00 loops=1)
         Sort Key: customer_id, placed_at
         Presorted Key: customer_id
         ->  Index Scan using orders_bench_cust_placed_idx on orders_bench  (cost=0.42..13193.08 rows=200000 width=24) (actual time=0.007..0.014 rows=21.00 loops=1)
```

The rows already arrive sorted by customer (`Presorted Key`), so only each customer's few orders need sorting. That's cheap here. It would be expensive if each customer had 50,000. The direction matters only when the `ORDER BY` **mixes** them across columns that aren't fixed by `=`: with `WHERE customer_id = 42`, both `ORDER BY placed_at` and `placed_at DESC` work with either index.

### 2.4 Redundant indexes

`(customer_id, placed_at DESC)` also answers `WHERE customer_id = 42`, so is the index on `customer_id` alone still needed?

```sql
SELECT relname, pg_size_pretty(pg_relation_size(oid)) AS size
FROM   pg_class
WHERE  relname IN ('orders_bench_customer_id_idx', 'orders_bench_cust_placed_idx');
```

```
           relname            |  size
------------------------------+---------
 orders_bench_customer_id_idx | 1856 kB
 orders_bench_cust_placed_idx | 6184 kB
```

It's three times smaller, because equal keys are stored once (deduplication, Lesson 9.1), while every `(customer_id, placed_at)` pair is different. As long as it exists, the planner prefers it for that query. But the gain is one page per lookup: 12 pages with it, 13 without. For that, every insert has to maintain another index. Drop it:

```sql
DROP INDEX lab.orders_bench_customer_id_idx;
```

An index is redundant when its columns are the **first** columns of another one, in the same order. Exceptions:

- it's `UNIQUE` or belongs to a constraint: `UNIQUE (email)` isn't replaced by `(email, placed_at)`,
- it's partial or of another type (Lesson 9.3),
- it's very much smaller and used very often. Measure first.

`(b, a)` isn't redundant with `(a, b)`: they serve different queries.

---

## 3. Partial indexes

### 3.1 The work queue

The warehouse asks for the oldest pending orders, several times per second. In `lab.orders_bench`, pending orders are spread evenly from January to July, and that isn't how a shop looks: old orders are done, and **pending ones are recent**. So here's a second table with a realistic distribution:

```sql
CREATE TABLE lab.queue_bench AS
SELECT id, customer_id,
       CASE WHEN id > 194000 AND id % 2 = 0 THEN 'pending'
            WHEN status = 'pending'         THEN 'delivered'
            ELSE status END AS status,
       total_amount, placed_at
FROM   lab.orders_bench
ORDER  BY id;

ALTER TABLE lab.queue_bench ADD PRIMARY KEY (id);
CREATE INDEX queue_bench_placed_at_idx ON lab.queue_bench (placed_at);
VACUUM ANALYZE lab.queue_bench;

SELECT status, count(*), min(placed_at) AS oldest
FROM   lab.queue_bench GROUP BY status ORDER BY count(*) DESC;
```

```
  status   | count  |         oldest
-----------+--------+------------------------
 delivered | 153660 | 2026-01-01 00:01:30+00
 shipped   |  25640 | 2026-01-01 01:52:30+00
 paid      |  13760 | 2026-01-01 02:12:00+00
 cancelled |   3940 | 2026-01-01 02:27:00+00
 pending   |   3000 | 2026-07-22 02:03:00+00
```

3,000 pending orders, 1.5 %, all from the last week. The queue query:

```sql
EXPLAIN (ANALYZE)
SELECT id, customer_id, total_amount, placed_at
FROM   lab.queue_bench
WHERE  status = 'pending'
ORDER  BY placed_at
LIMIT  20;
```

```
 Limit  (cost=0.42..52.37 rows=20 width=30) (actual time=15.499..15.505 rows=20.00 loops=1)
   Buffers: shared hit=2265
   ->  Index Scan using queue_bench_placed_at_idx on queue_bench  (cost=0.42..7499.42 rows=2887 width=30) (actual time=15.498..15.503 rows=20.00 loops=1)
         Filter: (status = 'pending'::text)
         Rows Removed by Filter: 194020
         Index Searches: 1
         Buffers: shared hit=2265
 Execution Time: 15.516 ms
```

An `Index Scan`, a cost of only 52, and yet it read **more pages than the whole table has**. The planner assumed pending orders to be spread evenly: 1.5 % of the rows, so 20 of them should turn up within the first 1,400. In fact, it had to walk past 194,020 finished orders from January to July. And it gets worse every day, because the history grows and the queue doesn't.

A **partial index** contains only the rows that fulfil its `WHERE`:

```sql
CREATE INDEX queue_bench_pending_idx
    ON lab.queue_bench (placed_at)
    WHERE status = 'pending';

EXPLAIN (ANALYZE)
SELECT id, customer_id, total_amount, placed_at
FROM   lab.queue_bench
WHERE  status = 'pending'
ORDER  BY placed_at
LIMIT  20;
```

```
 Limit  (cost=0.28..1.09 rows=20 width=30) (actual time=0.005..0.009 rows=20.00 loops=1)
   Buffers: shared hit=4
   ->  Index Scan using queue_bench_pending_idx on queue_bench  (cost=0.28..116.59 rows=2887 width=30) (actual time=0.005..0.008 rows=20.00 loops=1)
         Index Searches: 1
         Buffers: shared hit=4
 Execution Time: 0.013 ms
```

**15.5 ms → 0.013 ms, 2,265 pages → 4.** There's no `Filter` and no `Index Cond`: every entry in the index is a pending order, and the oldest comes first. `status` doesn't even need to be a column of the index.

### 3.2 Compared with a full index

`(status, placed_at)` follows the equality-first rule and would be about as fast for this query. The difference is what it costs:

```sql
CREATE INDEX queue_bench_status_placed_idx ON lab.queue_bench (status, placed_at);

SELECT relname, pg_size_pretty(pg_relation_size(oid)) AS size
FROM   pg_class
WHERE  relname IN ('queue_bench_status_placed_idx', 'queue_bench_pending_idx')
ORDER  BY relname;

DROP INDEX lab.queue_bench_status_placed_idx;
```

```
            relname            |  size
-------------------------------+---------
 queue_bench_pending_idx       | 88 kB
 queue_bench_status_placed_idx | 7576 kB
```

The full index is 86 times larger, and 98.5 % of it is orders nobody looks up by status. In a shop with 50 million finished orders, the difference is gigabytes against the same small queue.

Writing 200,000 orders into an empty copy of `lab.orders_bench` (median of five runs):

| Besides the primary key | Time |
|---|---:|
| Nothing | 360 ms |
| Partial index on `placed_at`, `WHERE status = 'pending'` (3 % of the rows) | 383 ms |
| Full index on `(status, placed_at)` | **727 ms** |

Rows that don't match the condition cost only the check.

**One cost remains, for updates.** When an update changes no indexed column and there's room on the page, PostgreSQL can leave all indexes alone (a **HOT update**, Lesson 11.6). A column in a partial index's `WHERE` counts as indexed. On a test table with free space on each page, I changed 3,750 orders from `delivered` to `refunded`:

| | HOT updates |
|---|---:|
| No index mentioning `status` | 3,750 of 3,750 |
| Partial index `WHERE status = 'pending'` | **0** of 3,750 |

Neither the old nor the new version belongs in that index, but the update still had to write a new entry into the primary key's index. An update of another column was still HOT. It's a price worth paying for the queue, but "a partial index costs nothing for other rows" isn't quite true.

### 3.3 The query must imply the condition

PostgreSQL uses a partial index only if it can **prove** from the query's `WHERE` that all requested rows are in it:

| Query condition | Uses `… WHERE status = 'pending'`? |
|---|---|
| `status = 'pending'` | Yes |
| `status = 'pending' AND total_amount > 150` | Yes, the amount becomes a `Filter` |
| `status IN ('pending', 'paid')` | No: paid orders aren't in it |
| `lower(status) = 'pending'` | No: it can't conclude anything about `status` |
| No condition on `status` | No |

The proof covers simple logic, such as `=`, `IN`, `AND` and comparisons with constants. An index `WHERE status IN ('paid', 'shipped')` also serves `status = 'paid'`. When in doubt, repeat the index's condition word for word in the query.

### 3.4 ⚠️ The sixth execution

What if the status is a parameter? Applications send `WHERE status = $1`, often as a prepared statement. I timed the same one seven times:

```sql
PREPARE oldest(text) AS
SELECT id, customer_id, total_amount, placed_at
FROM   lab.queue_bench
WHERE  status = $1
ORDER  BY placed_at
LIMIT  20;

EXECUTE oldest('pending');    -- seven times, with \timing on
```

| Execution | 1 | 2 | 3 | 4 | 5 | 6 | 7 |
|---|---:|---:|---:|---:|---:|---:|---:|
| Time (ms) | 0.09 | 0.07 | 0.07 | 0.09 | 0.07 | **16.6** | **16.5** |

From the sixth execution on, it's **240 times slower**, and it stays that way for as long as the connection lives. After seven executions:

```sql
EXPLAIN (ANALYZE) EXECUTE oldest('pending');
```

```
 Limit  (cost=0.42..4.17 rows=20 width=30) (actual time=16.725..16.731 rows=20.00 loops=1)
   Buffers: shared hit=2265
   ->  Index Scan using queue_bench_placed_at_idx on queue_bench  (cost=0.42..7499.42 rows=40000 width=30) (actual time=16.724..16.729 rows=20.00 loops=1)
         Filter: (status = $1)
         Rows Removed by Filter: 194020
         Index Searches: 1
         Buffers: shared hit=2265
```

For the first five executions, PostgreSQL plans with the actual value (a **custom plan**), sees `status = 'pending'`, and uses the partial index. Then it considers a **generic plan** that works for any value, to save the planning. A generic plan can't use the partial index, because `$1` could be anything. But it assumes 40,000 matching rows (a fifth of the table, for five statuses), so `LIMIT 20` looks very cheap: 4.17. It takes it. `Filter: (status = $1)`, with the `$1` still there, is how you recognize a generic plan.

This is hard to find: `EXPLAIN` with a literal value shows the fast plan, and a test that runs the query once is fast as well. What to do:

- **Write the condition that selects the index as a literal**: `WHERE status = 'pending'`. The queue is always about pending orders, so it isn't a parameter. Keep real parameters (`customer_id = $1`) as they are.
- If you can't change the query, set `plan_cache_mode = force_custom_plan` for that session or role. It then plans each time, and the query above is back at 0.018 ms plus 0.08 ms of planning.

Not every parameter is affected. It takes a prepared statement that is executed repeatedly on one connection. In Node.js, `pg` prepares a query only if you give it a `name`; other drivers and ORMs do it on their own.

### 3.5 Partial unique indexes

A `UNIQUE` index with a `WHERE` enforces the rule only among the matching rows. You know one from Lesson 3.3: `one_open_cart ON carts (customer_id) WHERE status = 'open'`, one open cart per customer, any number of old ones. Section 4.4 combines it with an expression.

### 3.6 No `now()` in the condition

"Index only the last 30 days" sounds useful:

```sql
CREATE INDEX queue_bench_recent_idx ON lab.queue_bench (placed_at)
    WHERE placed_at > now() - interval '30 days';
```

```
ERROR:  functions in index predicate must be marked IMMUTABLE
```

A row enters the index or not at the moment it's written. Nothing happens to it when 30 days have passed. The condition may only depend on the row. For "recent rows", use a constant date and rebuild the index now and then, or partition the table (Lesson 12.1).

---

## 4. Expression indexes

### 4.1 `lower(email)`

ShopNest compares email addresses without regard to case. A table with 50,000 customers, and an index on `email`:

```sql
CREATE TABLE lab.customers_bench (
    id        bigint  GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    email     text    NOT NULL,
    is_active boolean NOT NULL DEFAULT true
);
INSERT INTO lab.customers_bench (email)
SELECT 'User' || g || '@ShopNest.com' FROM generate_series(1, 50000) AS g;

CREATE INDEX customers_bench_email_idx ON lab.customers_bench (email);
VACUUM ANALYZE lab.customers_bench;

EXPLAIN (ANALYZE)
SELECT id, email FROM lab.customers_bench WHERE lower(email) = 'user42000@shopnest.com';
```

```
 Seq Scan on customers_bench  (cost=0.00..1118.00 rows=250 width=30) (actual time=11.294..13.171 rows=1.00 loops=1)
   Filter: (lower(email) = 'user42000@shopnest.com'::text)
   Rows Removed by Filter: 49999
   Buffers: shared hit=368
 Execution Time: 13.184 ms
```

The index contains `User42000@ShopNest.com`, not its lower-case form (Lesson 9.1, section 6.2). An **expression index** stores the result of the expression:

```sql
CREATE INDEX customers_bench_lower_email_idx ON lab.customers_bench (lower(email));
ANALYZE lab.customers_bench;

EXPLAIN (ANALYZE)
SELECT id, email FROM lab.customers_bench WHERE lower(email) = 'user42000@shopnest.com';
```

```
 Index Scan using customers_bench_lower_email_idx on customers_bench  (cost=0.41..8.43 rows=1 width=30) (actual time=0.006..0.006 rows=1.00 loops=1)
   Index Cond: (lower(email) = 'user42000@shopnest.com'::text)
   Index Searches: 1
   Buffers: shared hit=4
 Execution Time: 0.025 ms
```

**13.2 ms → 0.025 ms, 368 pages → 4.** In the app, pass the value through the same function: `WHERE lower(email) = lower($1)`.

### 4.2 Run `ANALYZE` after creating one

Unlike an ordinary index, an expression index brings **new statistics**: PostgreSQL collects them for the expression's values, and only at the next `ANALYZE`. Between `CREATE INDEX` and `ANALYZE`, the plan above looked like this:

```
 Bitmap Heap Scan on customers_bench  (cost=10.35..362.19 rows=250 width=30) (actual time=0.036..0.037 rows=1.00 loops=1)
```

250 rows expected, the default guess of 0.5 % of the table for an unknown expression, and 1 found. It's harmless in this query. As a part of a join, the wrong number would mislead everything above it (Lesson 10.3). Autovacuum won't help soon: it runs `ANALYZE` when enough rows have changed, and creating an index changes none.

### 4.3 The expression must match

The query has to contain the **same expression**:

| Condition | Plan |
|---|---|
| `lower(email) = 'user42000@shopnest.com'` | Index |
| `lower(email) = lower('User42000@ShopNest.com')` | Index: the right side is calculated first |
| `email = 'User42000@ShopNest.com'` | The other index, on `email` |
| `lower(trim(email)) = …` | `Seq Scan` |
| `email ILIKE 'user42000@shopnest.com'` | `Seq Scan` |

If several places in the code have to agree on an expression, give it a name. In PostgreSQL 18, a **virtual generated column** works with the existing index:

```sql
ALTER TABLE lab.customers_bench
    ADD COLUMN email_key text GENERATED ALWAYS AS (lower(email)) VIRTUAL;

EXPLAIN SELECT id FROM lab.customers_bench WHERE email_key = 'user42000@shopnest.com';
```

```
 Index Scan using customers_bench_lower_email_idx on customers_bench  (cost=0.41..8.43 rows=1 width=8)
   Index Cond: (lower(email) = 'user42000@shopnest.com'::text)
```

PostgreSQL replaces the column by its expression before planning, so the index on `lower(email)` matches. You can't index the virtual column itself (`ERROR:  indexes on virtual generated columns are not supported`); index the expression, as above.

### 4.4 Combined: one active account per email

Deactivated customers keep their row, but their address should be free for a new account. That's an expression, a condition and `UNIQUE` in one index:

```sql
CREATE UNIQUE INDEX customers_bench_active_email_uidx
    ON lab.customers_bench (lower(email))
    WHERE is_active;

INSERT INTO lab.customers_bench (email) VALUES ('USER7@shopnest.com');
```

```
ERROR:  duplicate key value violates unique constraint "customers_bench_active_email_uidx"
DETAIL:  Key (lower(email))=(user7@shopnest.com) already exists.
```

```sql
UPDATE lab.customers_bench SET is_active = false WHERE id = 7;
INSERT INTO lab.customers_bench (email) VALUES ('USER7@shopnest.com');

SELECT id, email, is_active FROM lab.customers_bench WHERE lower(email) = 'user7@shopnest.com';
```

```
  id   |       email        | is_active
-------+--------------------+-----------
     7 | User7@ShopNest.com | f
 50002 | USER7@shopnest.com | t
```

(ID 50001 went to the insert that failed, Lesson 3.1.) A `UNIQUE` **constraint** can't do this: neither expressions nor conditions are allowed in one. It has to be a unique index.

### 4.5 The expression must be `IMMUTABLE`

```sql
CREATE INDEX orders_bench_day_idx ON lab.orders_bench (date_trunc('day', placed_at));
```

```
ERROR:  functions in index expression must be marked IMMUTABLE
```

`placed_at` is a `timestamptz`, and on which day it falls depends on the session's `TimeZone`. Stored results would be wrong for the next session. With the time zone fixed, it works: `date_trunc('day', placed_at AT TIME ZONE 'UTC')`. That index is even small, 1,448 kB, since a day's orders all have the same key. But it serves only this one expression, while the plain index on `placed_at` with a range (Lesson 9.1) serves every period and the sorting too. Prefer the range.

> ⚠️ You can get around the error by wrapping the expression in your own function and declaring it `IMMUTABLE`. PostgreSQL believes you. If the result does change, the index contains values that no longer match the rows, and queries silently miss some of them. Lesson 8.1 shows what a false `IMMUTABLE` does.

### 4.6 One key of a JSONB column

To filter by one attribute, you don't need an index over the whole document (Lesson 9.3). 50,000 products with a weight:

```sql
CREATE TABLE lab.products_bench (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    attributes jsonb NOT NULL
);
INSERT INTO lab.products_bench (attributes)
SELECT jsonb_build_object(
           'material', (ARRAY['cotton','ceramic','wood','steel'])[1 + g % 4],
           'weight_g', g % 5000)
FROM   generate_series(1, 50000) AS g;

CREATE INDEX products_bench_weight_idx
    ON lab.products_bench (((attributes ->> 'weight_g')::int));
VACUUM ANALYZE lab.products_bench;

EXPLAIN (ANALYZE)
SELECT id FROM lab.products_bench
WHERE  (attributes ->> 'weight_g')::int BETWEEN 100 AND 102;
```

```
 Bitmap Heap Scan on products_bench  (cost=4.61..107.83 rows=31 width=8) (actual time=0.022..0.031 rows=30.00 loops=1)
   Recheck Cond: ((((attributes ->> 'weight_g'::text))::integer >= 100) AND (((attributes ->> 'weight_g'::text))::integer <= 102))
   Heap Blocks: exact=10
   Buffers: shared hit=10 read=2
   ->  Bitmap Index Scan on products_bench_weight_idx  (cost=0.00..4.60 rows=31 width=0) (actual time=0.017..0.017 rows=30.00 loops=1)
         Index Cond: ((((attributes ->> 'weight_g'::text))::integer >= 100) AND (((attributes ->> 'weight_g'::text))::integer <= 102))
```

It gives you a numeric range on a JSONB value, which a GIN index can't search. Two things to watch:

- **Parentheses.** An expression that isn't a plain function call needs its own pair: `(attributes ->> 'material')` in the column list is a syntax error, `((attributes ->> 'material'))` works.
- **The cast is part of the expression.** With `::numeric` instead of `::int`, or compared as text, the query was a `Seq Scan`. The cast also becomes a rule for the data: once the index exists, inserting `"weight_g": "heavy"` fails.

---

## 5. Which index for which query?

1. **Collect the conditions and the sort.** Start with the query, not the table.
2. **Equality columns first**, then the sort or range column.
3. **Is one condition always the same constant** (`status = 'pending'`, `deleted_at IS NULL`), and does it select few rows? Move it from the columns to the `WHERE`.
4. **Is a column inside a function?** Rewrite the condition if you can, as with dates. If you can't, as with `lower(email)`, index the expression.
5. **Does an existing index start with the same columns?** Extend that one instead of adding another, and drop what has become redundant.
6. **Check with `EXPLAIN (ANALYZE)`**: no `Sort`, no large `Rows Removed by Filter`, few `Buffers`. For a parameterized query, check the generic plan as well (exercise 5).

---

## 6. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Range column first: `(placed_at, customer_id)` | 443 pages for 5 rows, with a clean-looking `Index Cond` | Equality columns first |
| Two single-column indexes for `WHERE a = … ORDER BY b LIMIT …` | A `Sort`, or a large `Rows Removed by Filter` | One index on `(a, b)` |
| Expecting `(customer_id, placed_at)` to serve `placed_at` alone | `Seq Scan` | An index starting with `placed_at` |
| Relying on skip scan | Works in the test with 5 values, not with 20,000 | Treat it as a bonus; check `Index Searches` |
| Keeping `(a)` next to `(a, b)` | Every write maintains both | Drop `(a)`, unless it's unique |
| Full index for a rare status | A large index of rows nobody looks up | Partial index |
| The partial index's condition as a parameter | Fast in tests, slow from the sixth execution on | Write the literal, or `force_custom_plan` |
| Testing with evenly spread data | "The index on `placed_at` is enough" | Test with a realistic distribution: pending orders are recent |
| `now()` in an index condition | `must be marked IMMUTABLE` | Constant date, or partitioning |
| No `ANALYZE` after an expression index | Estimate stays at 0.5 % (250 rows for 1) | `ANALYZE` right after `CREATE INDEX` |
| A slightly different expression in the query | `Seq Scan` | Same expression, same cast |
| Declaring a function `IMMUTABLE` to silence the error | Queries miss rows later | Make it truly immutable, or rewrite the query |

---

## 7. Exercises

**Q1.** The support team often opens "customer 42's most expensive order". Create the one index that answers it without a sort, check the plan, and drop the index again.

**Q2.** For each condition, say whether an index on `(customer_id, status, placed_at)` can be searched, and with which columns:
a) `customer_id = 42 AND placed_at >= '2026-06-01'`
b) `status = 'paid' AND customer_id = 42`
c) `status = 'paid'`
d) `customer_id = 42 AND status IN ('paid', 'shipped') ORDER BY placed_at DESC`

**Q3.** Customer service shows the 10 latest cancelled orders. Build a partial index for it on `lab.orders_bench`, compare its size with `orders_bench_placed_at_idx`, and look at the plan.

**Q4.** A table has these indexes. Which ones can go, and why not the others?
`(a)` · `(a, b)` · `(b, a)` · `UNIQUE (a)` · `(a) WHERE b = 1`

**Q5.** Find the generic plan of `SELECT id FROM lab.queue_bench WHERE status = $1 ORDER BY placed_at LIMIT 20` without executing the query six times. Does it use the partial index?

**Q6.** The warehouse app has a screen for orders to pack: `WHERE status IN ('paid', 'shipped') ORDER BY placed_at LIMIT 100`. In production, there are 10 million orders, 200,000 of them active. Design the index. Would you put `status` in the columns?

**Q7.** A developer creates `CREATE INDEX ON shop.products (attributes ->> 'material')` and gets a syntax error. They fix it, and the query `WHERE lower(attributes ->> 'material') = 'ceramic'` is still slow. What went wrong, twice?

**Q8.** Why can't `UNIQUE (email)` on `shop.customers` prevent both `Rahim@example.com` and `rahim@example.com`, and what did Lesson 3.3 do about it?

**Q9.** Clean up for Lesson 9.3: drop `lab.queue_bench`, `lab.customers_bench` and `lab.products_bench`. Keep `lab.orders_bench` with its indexes on `(customer_id, placed_at DESC)` and `placed_at`; Lesson 9.4 uses them.

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** Equality on the customer, then the sort column:

```sql
CREATE INDEX orders_bench_cust_amount_idx ON lab.orders_bench (customer_id, total_amount DESC);
EXPLAIN (ANALYZE)
SELECT id, total_amount FROM lab.orders_bench
WHERE  customer_id = 42 ORDER BY total_amount DESC LIMIT 1;
DROP INDEX lab.orders_bench_cust_amount_idx;
```

```
 Limit  (cost=0.42..4.82 rows=1 width=14) (actual time=0.013..0.014 rows=1.00 loops=1)
   Buffers: shared hit=1 read=3
   ->  Index Scan using orders_bench_cust_amount_idx on orders_bench  (cost=0.42..44.38 rows=10 width=14) (actual time=0.012..0.012 rows=1.00 loops=1)
         Index Cond: (customer_id = 42)
```

Four pages, no `Sort`. (With ten orders per customer, dropping it is right: sorting ten rows is free.)

**A2.**
a) Yes, by `customer_id`. The range on `placed_at` is checked within that customer's entries, but they're sorted by status first, so it can't narrow the search to one stretch. (With few statuses per customer, PostgreSQL 18 can skip.)
b) Yes, by both. The order of conditions in the query doesn't matter.
c) Not in the classic way: `customer_id` is missing, and 20,000 customers are too many for a skip scan.
d) Yes, by `customer_id` and `status`. But the result needs a sort: paid and shipped orders are two separately sorted lists. If the page matters, `(customer_id, placed_at DESC)` with a `Filter` on the status is often better.

**A3.**

```sql
CREATE INDEX orders_bench_cancelled_idx
    ON lab.orders_bench (placed_at DESC) WHERE status = 'cancelled';
SELECT pg_size_pretty(pg_relation_size('lab.orders_bench_cancelled_idx')) AS partial,
       pg_size_pretty(pg_relation_size('lab.orders_bench_placed_at_idx')) AS full_index;
EXPLAIN (ANALYZE)
SELECT id, customer_id, total_amount, placed_at FROM lab.orders_bench
WHERE  status = 'cancelled' ORDER BY placed_at DESC LIMIT 10;
DROP INDEX lab.orders_bench_cancelled_idx;
```

```
 partial | full_index
---------+------------
 104 kB  | 4408 kB

 Limit  (cost=0.28..0.66 rows=10 width=30) (actual time=0.028..0.031 rows=10.00 loops=1)
   Buffers: shared hit=4 read=2 written=1
   ->  Index Scan using orders_bench_cancelled_idx on orders_bench  (cost=0.28..148.97 rows=3913 width=30) (actual time=0.027..0.029 rows=10.00 loops=1)
         Index Searches: 1
```

**A4.** Only **`(a)`** can go: `UNIQUE (a)` and `(a, b)` both start with it. `UNIQUE (a)` stays, because it enforces a rule. `(a, b)` serves conditions on both and the order by `b` within `a`; `(b, a)` serves `b` alone. `(a) WHERE b = 1` is a different, smaller index; whether it pays off next to `(b, a)`, which answers `b = 1 AND a = …` as well, depends on how often it's used and how rare `b = 1` is.

**A5.** With `GENERIC_PLAN`:

```sql
EXPLAIN (GENERIC_PLAN)
SELECT id FROM lab.queue_bench WHERE status = $1 ORDER BY placed_at LIMIT 20;
```

```
 Limit  (cost=0.42..4.17 rows=20 width=16)
   ->  Index Scan using queue_bench_placed_at_idx on queue_bench  (cost=0.42..7499.42 rows=40000 width=16)
         Filter: (status = $1)
```

It doesn't. Checking this takes seconds, and is worth doing for every query that's meant to use a partial index.

**A6.**

```sql
-- in production: CREATE INDEX CONCURRENTLY, in its own migration
CREATE INDEX orders_to_pack_idx ON shop.orders (placed_at)
    WHERE status IN ('paid', 'shipped');
```

It contains 2 % of the orders, already in the right order. Don't put `status` first: there'd be two separately sorted lists, and the `LIMIT` would need a sort. If another screen shows only `paid`, this index serves it too, with a `Filter`. Write the statuses as literals in the query (section 3.4).

**A7.** First, an expression that isn't a function call needs its own parentheses: `((attributes ->> 'material'))`. Second, the index contains `attributes ->> 'material'`, and the query asks for `lower(…)` of it: another expression. Either index `(lower(attributes ->> 'material'))`, or, better, store materials in lower case and drop the `lower()` from the query.

**A8.** For `text`, `Rahim@…` and `rahim@…` are two different values, so both are allowed. Lesson 3.3 created `CREATE UNIQUE INDEX customers_email_lower_key ON shop.customers (lower(email))`: a unique expression index. It also makes the login query fast.

**A9.**

```sql
DEALLOCATE ALL;
DROP TABLE lab.queue_bench, lab.customers_bench, lab.products_bench;

SELECT indexname FROM pg_indexes
WHERE  schemaname = 'lab' AND tablename = 'orders_bench' ORDER BY indexname;
```

```
          indexname
------------------------------
 orders_bench_cust_placed_idx
 orders_bench_pkey
 orders_bench_placed_at_idx
```

</details>

---

## Summary

- A **composite index** is sorted by its first column, then the second within it. It serves conditions on its **leftmost** columns, and can deliver "one customer's latest five" without a sort.
- **Equality columns first, then range or sort.** The reverse order read 443 pages instead of 8, and only `Buffers` showed it.
- **Skip scan** (PostgreSQL 18) can use an index whose first column isn't in the query, if that column has few values. `Index Searches` shows it. A bonus, not a design rule.
- An index whose columns are the first columns of another one is usually **redundant**. Unique ones aren't.
- A **partial index** covers only the rows you look for: 15.5 ms → 0.013 ms for the work queue, a fraction of the size, and almost no cost on insert. Changing a column in its condition rules out HOT updates.
- The query must **imply** the index's condition, with a **literal**: as a parameter, it was fast five times and 240 times slower after that.
- An **expression index** stores a computed value. The query needs the same expression, the expression must be `IMMUTABLE`, and it needs an `ANALYZE` for its statistics.
- `UNIQUE` + expression + `WHERE` enforces rules a constraint can't, such as one active account per email.

**Next:** [Lesson 9.3: GIN, GiST, BRIN & Hash Indexes](3_gin_gist_brin_hash.md). Indexes for what a B-tree can't search: JSONB, arrays, full text, overlapping ranges, and huge log tables.
