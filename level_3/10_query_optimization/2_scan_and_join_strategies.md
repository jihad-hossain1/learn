# Lesson 10.2: Scan & Join Strategies

> **Level:** Advanced · **Time:** about 90 minutes · **Needs:** Lesson 10.1 (`EXPLAIN ANALYZE`, `lab.opt_customers` and `lab.opt_orders`)

## What you'll learn

1. The four ways to read a table: **Seq Scan**, **Index Scan**, **Bitmap Heap Scan** and **Index-Only Scan**, what each one reads, and how to recognize it in a plan
2. Why the **physical order** of rows decides what an index costs: the same 15,000 orders took **15,043** buffer accesses through one index and **182** through another
3. Where the strategies cross over, measured from 0.4 % to 60 % of the table, and how well the planner's choices matched: on one column, a bitmap scan beat the planner's Seq Scan by **36 %** at 50 % of the rows
4. **Bitmap tricks**: `BitmapOr` and `BitmapAnd` over two indexes, and **lossy** bitmaps when `work_mem` runs out
5. **Index-only scans** and `Heap Fetches`: 0 after `VACUUM`, 2,967 after updating 1,440 rows, and a `VACUUM` that didn't bring it back to 0
6. The three join strategies, **Nested Loop**, **Hash Join** and **Merge Join**, plus **Memoize**, semi-joins and anti-joins. Without an index, a Nested Loop compared 7.5 million row pairs (**848 ms** for 750 rows)
7. Where the planner switches join strategy (at 100 customers) and where it should (between 2,000 and 5,000 here), and what `random_page_cost` has to do with it
8. **Parallel query**: workers, `Parallel Hash`, what each process uses of `work_mem`, and **53 → 17 ms** with 0 to 4 workers
9. Using `enable_*` settings to see the plans the planner rejected, and PostgreSQL 18's **`Disabled: true`**

> 🔄 Uses `lab.opt_customers` and `lab.opt_orders` from Lesson 10.1. Section 0 adds two indexes, which section 6 removes again.

All plans are from PostgreSQL 18.7 with default settings, in a Podman container on a 12-core machine, with everything in memory. Timings are the median of five runs of `EXPLAIN (ANALYZE, TIMING OFF)`, with parallel query off (`SET max_parallel_workers_per_gather = 0`) except in section 4. Your times will differ; compare the ratios.

---

## 0. Setup

Lesson 10.1's tables must exist (re-run its section 0 if you dropped them). Add an index on two more columns and `VACUUM` the tables, so that every page is marked all-visible (section 2.5 needs that):

```sql
CREATE INDEX opt_orders_total_idx  ON lab.opt_orders (total_amount);
CREATE INDEX opt_orders_placed_idx ON lab.opt_orders (placed_at);
VACUUM (ANALYZE) lab.opt_customers, lab.opt_orders;
```

Now the orders table has four indexes: the primary key on `id`, and `customer_id`, `total_amount` and `placed_at`. One more fact about these columns will matter a lot. `pg_stats` (Lesson 10.3) holds what `ANALYZE` measured:

```sql
SELECT attname, n_distinct, correlation
FROM   pg_stats
WHERE  schemaname = 'lab' AND tablename = 'opt_orders';
```

```
   attname    | n_distinct | correlation
--------------+------------+-------------
 customer_id  |      10026 |  0.07035358
 status       |          3 |   0.6659948
 total_amount |        250 | 0.010235379
 id           |         -1 |           1
 placed_at    |         -1 |           1
```

**`correlation`** measures how well the column's sort order matches the order of the rows on disk: 1 means "stored in exactly this order", 0 means "no relation". Orders were inserted in time order, so `placed_at` (and `id`) are perfectly correlated. `total_amount` cycles through 250 values every 250 rows, so sorting by it jumps all over the table. (`n_distinct = -1` means "all values distinct".)

---

## 1. The ShopNest problem

Two reports each read 15,000 orders through an index:

```sql
SELECT sum(customer_id) FROM lab.opt_orders WHERE total_amount < 36.25;                   -- 15,000 orders
SELECT sum(customer_id) FROM lab.opt_orders WHERE placed_at < '2026-01-21 20:00+00';      -- 14,999 orders
```

Same table, same number of rows, both with an index on their column. Forced to use a plain Index Scan (section 5 shows how), they read:

| Query | Buffers | Time |
|---|---:|---:|
| `total_amount < 36.25` | **15,043** | 5.9 ms |
| `placed_at < …` | **182** | 2.0 ms |

80 times more page accesses for the same number of rows. And for the first query, the planner didn't choose an Index Scan at all, for exactly that reason. To read plans, and to know when the planner got it wrong, you need to know what each strategy does with the pages.

---

## 2. Reading a table

### 2.1 Seq Scan

```sql
EXPLAIN (ANALYZE) SELECT sum(customer_id) FROM lab.opt_orders WHERE total_amount < 121.25;
```

```
 Aggregate  (cost=3437.47..3437.49 rows=1 width=32) (actual time=18.495..18.496 rows=1.00 loops=1)
   ->  Seq Scan on opt_orders  (cost=0.00..3250.00 rows=74989 width=8) (actual time=0.004..14.874 rows=75000.00 loops=1)
         Filter: (total_amount < 121.25)
         Rows Removed by Filter: 75000
 Execution Time: 18.506 ms
```

Read every page from first to last, test every row against the `Filter`. Its cost doesn't depend on how many rows match (Lesson 10.1 computed it: pages + rows × 0.0125), and it's always possible, with or without indexes. Reading pages in order is the cheapest way to read them, and the operating system reads ahead.

**`Filter`** vs **`Index Cond`**: a `Filter` is checked on rows already read; an `Index Cond` decides which rows get read. `Rows Removed by Filter` is the work wasted on rows nobody wanted.

### 2.2 Index Scan

```sql
EXPLAIN (ANALYZE) SELECT sum(customer_id) FROM lab.opt_orders WHERE placed_at < '2026-01-21 20:00+00';
```

```
 Aggregate  (cost=612.80..612.81 rows=1 width=32) (actual time=2.475..2.475 rows=1.00 loops=1)
   Buffers: shared hit=182
   ->  Index Scan using opt_orders_placed_idx on opt_orders  (cost=0.42..575.00 rows=15119 width=8) (actual time=0.014..1.644 rows=14999.00 loops=1)
         Index Cond: (placed_at < '2026-01-21 20:00:00+00'::timestamp with time zone)
         Index Searches: 1
         Buffers: shared hit=182
 Execution Time: 2.487 ms
```

Walk the index in key order (`Index Searches: 1`: one descent from the root, Lesson 9.1), and for each matching entry, fetch the row from the table (the **heap**). Rows come out **in index order**, which is why an Index Scan can serve `ORDER BY … LIMIT` without sorting (Lesson 10.1, section 5).

The cost is in the heap fetches. Here the index order is the table order (correlation 1), so consecutive entries point into the same page: 14,999 rows came from about 140 heap pages, plus about 40 index pages, **182 buffers**. Now the same through `total_amount`, which has correlation 0.01:

```
 Aggregate  (cost=5966.33..5966.34 rows=1 width=32) (actual time=5.756..5.757 rows=1.00 loops=1)
   Buffers: shared hit=15043
   ->  Index Scan using opt_orders_total_idx on opt_orders  (cost=0.42..5929.09 rows=14896 width=8) (actual time=0.018..4.885 rows=15000.00 loops=1)
         Index Cond: (total_amount < 36.25)
         Index Searches: 1
         Buffers: shared hit=15043
```

**15,043 buffers**: every entry points to a different page than the previous one, so every row is its own page access, and many pages are visited over and over. The planner knows this from `correlation` and estimated cost 5,929 here vs 575: on a disk, each of these jumps would be a random read. That's why it chose a different strategy for this query.

### 2.3 Bitmap Heap Scan

```sql
EXPLAIN (ANALYZE) SELECT sum(customer_id) FROM lab.opt_orders WHERE total_amount < 36.25;
```

```
 Aggregate  (cost=1882.31..1882.32 rows=1 width=32) (actual time=3.858..3.859 rows=1.00 loops=1)
   Buffers: shared hit=779
   ->  Bitmap Heap Scan on opt_orders  (cost=283.86..1845.06 rows=14896 width=8) (actual time=0.708..3.007 rows=15000.00 loops=1)
         Recheck Cond: (total_amount < 36.25)
         Heap Blocks: exact=736
         Buffers: shared hit=779
         ->  Bitmap Index Scan on opt_orders_total_idx  (cost=0.00..280.14 rows=14896 width=0) (actual time=0.612..0.613 rows=15000.00 loops=1)
               Index Cond: (total_amount < 36.25)
               Index Searches: 1
               Buffers: shared hit=43
 Execution Time: 3.943 ms
```

Two steps:

1. **`Bitmap Index Scan`** reads the matching index entries (43 index pages) and builds a **bitmap** in memory: which rows on which pages match. It returns no rows, only the bitmap.
2. **`Bitmap Heap Scan`** visits the marked pages **in physical order, each once**, and takes the marked rows from them.

`Heap Blocks: exact=736`: the 15,000 rows were on 736 pages, each read once. **779 buffers** instead of the Index Scan's 15,043, and 3.9 ms instead of 5.9. The price: rows come out in table order, not index order, so a bitmap scan can't serve an `ORDER BY`.

**`Recheck Cond`** is the condition applied again to each row read. It's only needed when the bitmap couldn't remember individual rows (section 2.4); with `exact` blocks only, it doesn't remove anything.

### 2.4 Combining indexes, and lossy bitmaps

Bitmaps can be combined before the heap is touched. An `OR` over two columns, each with its own index:

```sql
EXPLAIN (ANALYZE)
SELECT id, total_amount FROM lab.opt_orders WHERE customer_id = 42 OR total_amount = 100.00;
```

```
 Bitmap Heap Scan on opt_orders  (cost=17.61..1123.54 rows=612 width=14) (actual time=0.210..1.437 rows=615.00 loops=1)
   Recheck Cond: ((customer_id = 42) OR (total_amount = 100.00))
   Heap Blocks: exact=608
   Buffers: shared hit=618
   ->  BitmapOr  (cost=17.61..17.61 rows=612 width=0) (actual time=0.127..0.128 rows=0.00 loops=1)
         ->  Bitmap Index Scan on opt_orders_cust_idx  (cost=0.00..4.41 rows=15 width=0) (actual time=0.030..0.030 rows=15.00 loops=1)
               Index Cond: (customer_id = 42)
         ->  Bitmap Index Scan on opt_orders_total_idx  (cost=0.00..12.90 rows=597 width=0) (actual time=0.097..0.097 rows=600.00 loops=1)
               Index Cond: (total_amount = 100.00)
 Execution Time: 1.509 ms
```

`BitmapOr` merges the two bitmaps; `rows=0.00` on it is normal (bitmaps aren't rows). 15 + 600 = 615 rows. An `AND`:

```sql
EXPLAIN (ANALYZE)
SELECT id, total_amount FROM lab.opt_orders WHERE customer_id BETWEEN 1 AND 500 AND total_amount < 19.25;
```

```
 Bitmap Heap Scan on opt_orders  (cost=157.98..555.16 rows=134 width=14) (actual time=0.326..0.365 rows=150.00 loops=1)
   Recheck Cond: ((total_amount < 19.25) AND (customer_id >= 1) AND (customer_id <= 500))
   Heap Blocks: exact=33
   ->  BitmapAnd  (cost=157.98..157.98 rows=134 width=0) (actual time=0.317..0.317 rows=0.00 loops=1)
         ->  Bitmap Index Scan on opt_orders_total_idx  (...) (actual time=0.161..0.161 rows=3000.00 loops=1)
               Index Cond: (total_amount < 19.25)
         ->  Bitmap Index Scan on opt_orders_cust_idx  (...) (actual time=0.126..0.126 rows=7500.00 loops=1)
               Index Cond: ((customer_id >= 1) AND (customer_id <= 500))
 Execution Time: 0.379 ms
```

3,000 candidates from one index, 7,500 from the other; only the 150 in both are fetched, from 33 pages. With two single-column indexes, PostgreSQL can answer conditions on both columns without a composite index. A composite index (Lesson 9.2) is still faster when that combination is frequent: one index read instead of two plus the merge.

A bitmap with one bit per row needs memory, and it gets `work_mem`. When it doesn't fit, PostgreSQL makes parts of it **lossy**: it remembers only the page, and checks every row on that page. With the minimum `work_mem` and a third of the table matching:

```sql
BEGIN;
SET LOCAL work_mem = '64kB';
SET LOCAL enable_seqscan = off; SET LOCAL enable_indexscan = off;
EXPLAIN (ANALYZE) SELECT sum(customer_id) FROM lab.opt_orders WHERE total_amount < 121.25;
ROLLBACK;
```

```
   ->  Bitmap Heap Scan on opt_orders  (cost=1414.49..4315.89 rows=75106 width=8) (actual time=3.023..14.301 rows=75000.00 loops=1)
         Recheck Cond: (total_amount < 121.25)
         Rows Removed by Index Recheck: 21824
         Heap Blocks: exact=768 lossy=520
 Execution Time: 18.332 ms
```

`lossy=520`: for 520 pages only the page was kept, so all their rows were checked again, and 21,824 that didn't match were thrown away (`Rows Removed by Index Recheck`). With the default 4 MB: `exact=1288`, nothing removed, 13.5 ms. Lossy blocks in a plan mean `work_mem` is too small for this bitmap.

### 2.5 Index-Only Scan

When every column a query needs is in the index, PostgreSQL can skip the heap:

```sql
EXPLAIN (ANALYZE)
SELECT count(*) FROM lab.opt_orders WHERE placed_at >= '2026-03-01' AND placed_at < '2026-04-01';
```

```
 Aggregate  (cost=751.52..751.53 rows=1 width=8) (actual time=2.962..2.963 rows=1.00 loops=1)
   Buffers: shared hit=65
   ->  Index Only Scan using opt_orders_placed_idx on opt_orders  (cost=0.42..695.62 rows=22360 width=0) (actual time=0.038..1.947 rows=22320.00 loops=1)
         Index Cond: (...)
         Heap Fetches: 0
         Index Searches: 1
         Buffers: shared hit=65
 Execution Time: 3.023 ms
```

22,320 rows from **65 index pages**, no heap at all: `Heap Fetches: 0`. But the index doesn't know whether an entry's row is visible to this transaction (Lesson 11.1). PostgreSQL skips the heap only for pages that the **visibility map** marks *all-visible*, meaning that every row on them is visible to everyone. `VACUUM` sets those marks; any change to a page clears it. Update 1,440 of these orders:

```sql
UPDATE lab.opt_orders SET status = status WHERE placed_at >= '2026-03-10' AND placed_at < '2026-03-12';
```

```
         Heap Fetches: 2967
         Buffers: shared hit=2951
 Execution Time: 3.977 ms
```

The updated pages are no longer all-visible, and the old row versions left dead index entries behind, so 2,967 entries needed a heap visit. Then `VACUUM`:

```
         Heap Fetches: 943
         Buffers: shared hit=83
```

Not 0. `VACUUM (VERBOSE)` says why:

```
index scan bypassed: 14 pages from table (1.01% of total) have 1440 dead item identifiers
visibility map: 0 pages set all-visible, 0 pages set all-frozen (0 were all-visible)
```

When fewer than 2 % of a table's pages have dead rows, `VACUUM` skips cleaning the indexes to save time, and a page that still has dead entries can't be marked all-visible. `VACUUM (INDEX_CLEANUP ON)` forces the index cleanup:

```
index scan needed: 14 pages from table (1.01% of total) had 1440 dead item identifiers removed
visibility map: 14 pages set all-visible, 12 pages set all-frozen (0 were all-visible)
```

and `Heap Fetches: 0` again. On a busy table, `Heap Fetches` tells you how much of an index-only scan is really index-only; autovacuum (Lesson 11.6) decides how close to 0 it stays. Lesson 9.4 builds covering indexes with `INCLUDE` for this kind of plan.

### 2.6 Which one when: measured

The query `SELECT sum(customer_id) FROM lab.opt_orders WHERE <condition>`, with conditions matching from 0.4 % to 60 % of the table. For each, the plan the planner chose, and the time of each strategy forced in turn. On `total_amount` (correlation 0.01):

| Matching rows | Planner chose | Seq Scan | Bitmap | Index Scan |
|---:|---|---:|---:|---:|
| 600 (0.4 %) | Bitmap | 14.1 ms | 1.5 ms | **1.3 ms** |
| 3,000 (2 %) | Bitmap | 14.4 ms | **1.8 ms** | 2.1 ms |
| 15,000 (10 %) | Bitmap | 14.7 ms | **3.3 ms** | 5.9 ms |
| 30,000 (20 %) | Bitmap | 15.3 ms | **5.1 ms** | 10.5 ms |
| 45,000 (30 %) | Bitmap | 15.7 ms | **7.0 ms** | 15.1 ms |
| 75,000 (50 %) | Seq Scan | 16.6 ms | **10.6 ms** | 24.4 ms |
| 90,000 (60 %) | Seq Scan | 17.3 ms | **12.3 ms** | 28.9 ms |

On `placed_at` (correlation 1):

| Matching rows | Planner chose | Seq Scan | Bitmap | Index Scan |
|---:|---|---:|---:|---:|
| 599 (0.4 %) | Index Scan | 8.0 ms | **0.15 ms** | **0.16 ms** |
| 2,999 (2 %) | Index Scan | 8.1 ms | **0.44 ms** | 0.47 ms |
| 14,999 (10 %) | Index Scan | 8.5 ms | **1.8 ms** | 2.0 ms |
| 29,999 (20 %) | Index Scan | 9.1 ms | **3.5 ms** | 3.9 ms |
| 44,999 (30 %) | Index Scan | 9.6 ms | **5.3 ms** | 5.8 ms |
| 74,999 (50 %) | Index Scan | 10.6 ms | **8.6 ms** | 9.8 ms |
| 89,999 (60 %) | Seq Scan | 11.1 ms | **10.3 ms** | 11.6 ms |

What the numbers say:

- **Correlation decides the Index Scan.** On `placed_at` it stayed within 15 % of the best strategy up to 50 % of the table. On `total_amount` it was the worst choice beyond 10 % and cost twice the bitmap at 20 %. The planner read `correlation` correctly: it never chose an Index Scan on `total_amount`, and always chose it on `placed_at` up to 50 %.
- **The Seq Scan's cost is flat**, and on these columns it never won: even at 60 %, a bitmap scan that visits nearly every page beat it, because it only examines the marked rows instead of testing each of 150,000 against a `numeric` condition. (The Seq Scan on `placed_at` is faster than on `total_amount` for the same reason: comparing timestamps is cheaper than comparing `numeric`s.)
- **The planner switched to a Seq Scan too early** on `total_amount`: at 50 % its choice took 16.6 ms where the bitmap took 10.6. Its cost model assumes pages can come from disk, where reading the whole table in order beats visiting most of it in a bitmap's order. With everything in memory, the bitmap's random order costs nothing. Lesson 10.3 tunes `random_page_cost` and `effective_cache_size` for this.

The rough rule that results: **a few rows → Index Scan; a few percent → Bitmap; most of the table → Seq Scan**, with the boundaries set by correlation and by where your data lives.

---

## 3. Joining tables

A join is always computed two tables at a time: the planner joins two inputs, then joins the result with the next. For each pair, it has three algorithms.

### 3.1 Nested Loop

```
for each row r of the outer input:
    find the rows of the inner input that match r
```

```sql
EXPLAIN (ANALYZE)
SELECT c.full_name, o.id, o.total_amount
FROM   lab.opt_customers c
JOIN   lab.opt_orders o ON o.customer_id = c.id
WHERE  c.id <= 10;
```

```
 Nested Loop  (cost=4.70..608.95 rows=150 width=27) (actual time=0.031..0.192 rows=150.00 loops=1)
   Buffers: shared hit=173
   ->  Index Scan using opt_customers_pkey on opt_customers c  (cost=0.29..8.46 rows=10 width=21) (actual time=0.003..0.005 rows=10.00 loops=1)
         Index Cond: (id <= 10)
   ->  Bitmap Heap Scan on opt_orders o  (cost=4.41..59.90 rows=15 width=22) (actual time=0.005..0.016 rows=15.00 loops=10)
         Recheck Cond: (c.id = customer_id)
         Heap Blocks: exact=150
         ->  Bitmap Index Scan on opt_orders_cust_idx  (cost=0.00..4.41 rows=15 width=0) (actual time=0.002..0.002 rows=15.00 loops=10)
               Index Cond: (customer_id = c.id)
               Index Searches: 10
 Execution Time: 0.247 ms
```

The first child is the **outer** input (10 customers), the second the **inner**, run once per outer row (`loops=10`), each time with that customer's `id` in its `Index Cond`. A Nested Loop needs no memory and has no startup cost: it can return its first row immediately, which suits `LIMIT`. Its cost grows with *outer rows × cost of one inner lookup*, so it's the right choice when the outer side is small and the inner side has an index on the join column.

Without that index, the inner side is a full scan, once per outer row. Drop `opt_orders_cust_idx` inside a transaction and force a Nested Loop with no index help:

```sql
BEGIN;
DROP INDEX lab.opt_orders_cust_idx;
SET LOCAL enable_hashjoin = off; SET LOCAL enable_mergejoin = off; SET LOCAL enable_memoize = off;
SET LOCAL enable_indexscan = off; SET LOCAL enable_bitmapscan = off; SET LOCAL enable_material = off;
EXPLAIN (ANALYZE) SELECT c.full_name, o.id, o.total_amount
FROM lab.opt_customers c JOIN lab.opt_orders o ON o.customer_id = c.id WHERE c.id <= 50;
ROLLBACK;
```

```
 Nested Loop  (cost=0.00..237711.00 rows=750 width=27) (actual time=17.529..723.470 rows=750.00 loops=1)
   Join Filter: (c.id = o.customer_id)
   Rows Removed by Join Filter: 7499250
   Buffers: shared hit=68836
   ->  Seq Scan on opt_customers c  (cost=0.00..211.00 rows=50 width=21) (actual time=16.473..16.849 rows=50.00 loops=1)
         Filter: (id <= 50)
   ->  Seq Scan on opt_orders o  (cost=0.00..2875.00 rows=150000 width=22) (actual time=0.001..6.413 rows=150000.00 loops=50)
         Buffers: shared hit=68750
 JIT:
   Functions: 8
   ...
 Execution Time: 848.180 ms
```

50 full scans of 150,000 orders: 7.5 million row pairs compared (`Rows Removed by Join Filter: 7499250`), 68,750 buffers, **848 ms** for 750 rows. (The `JIT` section appears because the plan's cost passed `jit_above_cost`, 100,000: PostgreSQL compiled the expressions to machine code, which took 17 ms of its own.) This is the plan behind most "the query takes minutes" reports: a Nested Loop whose inner side has no usable index, often because the planner expected far fewer outer rows than it got (Lesson 10.1, section 8.1). **Index the foreign key columns you join on** (Lesson 3.2).

The planner itself would never choose this. Without the `customer_id` index, and only hash and merge joins switched off, it found something smarter:

```
 Nested Loop  (cost=0.30..9713.37 rows=750 width=27) (actual time=0.202..46.706 rows=750.00 loops=1)
   ->  Seq Scan on opt_orders o  (...) (actual time=0.003..6.663 rows=150000.00 loops=1)
   ->  Memoize  (cost=0.30..0.32 rows=1 width=21) (actual time=0.000..0.000 rows=0.01 loops=150000)
         Cache Key: o.customer_id
         Cache Mode: logical
         Hits: 140000  Misses: 10000  Evictions: 0  Overflows: 0  Memory Usage: 706kB
         ->  Index Scan using opt_customers_pkey on opt_customers c  (...) (actual time=0.000..0.000 rows=0.01 loops=10000)
               Index Cond: ((id = o.customer_id) AND (id <= 50))
 Execution Time: 46.821 ms
```

It **swapped the sides**: orders outer, customers inner, using the customers' primary key. And it put a **`Memoize`** node in front of the inner side: a cache of lookup results by `customer_id`. 150,000 orders, but only 10,000 different customers, so 140,000 lookups were answered from the cache. `rows=0.01` per loop: on average, 1 in 100 lookups found a customer with `id <= 50`.

### 3.2 Hash Join

```
1. read the inner input entirely and build a hash table on the join key
2. read the outer input, and look up each row's key in the hash table
```

```sql
EXPLAIN (ANALYZE)
SELECT c.full_name, o.id, o.total_amount
FROM   lab.opt_customers c
JOIN   lab.opt_orders o ON o.customer_id = c.id
WHERE  c.id <= 1000;
```

```
 Hash Join  (cost=54.29..3323.20 rows=15000 width=27) (actual time=0.321..20.482 rows=15000.00 loops=1)
   Hash Cond: (o.customer_id = c.id)
   Buffers: shared hit=1388
   ->  Seq Scan on opt_orders o  (cost=0.00..2875.00 rows=150000 width=22) (actual time=0.003..7.283 rows=150000.00 loops=1)
   ->  Hash  (cost=41.79..41.79 rows=1000 width=21) (actual time=0.310..0.311 rows=1000.00 loops=1)
         Buckets: 1024  Batches: 1  Memory Usage: 63kB
         ->  Index Scan using opt_customers_pkey on opt_customers c  (...) (actual time=0.010..0.146 rows=1000.00 loops=1)
               Index Cond: (id <= 1000)
 Execution Time: 20.977 ms
```

The planner hashes the **smaller** input (1,000 customers, 63 kB) and streams the larger one past it, each table read once. A Hash Join costs roughly *rows of both inputs*, whatever the number of matches, and needs the whole hash table before the first output row: a high startup cost. It needs the hash table to fit in `work_mem`, or it splits the work into `Batches` (Lesson 10.1, section 9.2). And it only works for **equality**: a hash can find "equal to 42", not "between 40 and 50".

### 3.3 Merge Join

```
sort both inputs by the join key (or read them in that order from an index),
then walk both in step, like merging two sorted lists
```

The same join, with the other two strategies switched off:

```
 Merge Join  (cost=0.58..8939.91 rows=15000 width=27) (actual time=0.015..5.531 rows=15000.00 loops=1)
   Merge Cond: (c.id = o.customer_id)
   Buffers: shared hit=15031
   ->  Index Scan using opt_customers_pkey on opt_customers c  (...) (actual time=0.008..0.126 rows=1000.00 loops=1)
         Index Cond: (id <= 1000)
   ->  Index Scan using opt_orders_cust_idx on opt_orders o  (cost=0.29..8370.98 rows=150000 width=22) (actual time=0.003..3.499 rows=15001.00 loops=1)
 Execution Time: 6.030 ms
```

Both inputs come out of an index already sorted by the join key, so no sort is needed. And the merge **stops early**: the orders scan is planned for all 150,000 rows but delivered 15,001, because after the first order of customer 1,001 there was nothing left to match. **6.0 ms**, against the chosen Hash Join's 21.0.

A Merge Join is cheap when both inputs are already sorted (indexes on both join columns, or the output of an earlier sort), and when the query wants the result in join-key order anyway:

```sql
EXPLAIN (ANALYZE, COSTS OFF)
SELECT c.id, o.id FROM lab.opt_customers c JOIN lab.opt_orders o ON o.customer_id = c.id
ORDER  BY c.id LIMIT 50;
```

```
 Limit (actual time=0.025..0.058 rows=50.00 loops=1)
   Buffers: shared hit=55
   ->  Merge Join (actual time=0.024..0.053 rows=50.00 loops=1)
         Merge Cond: (c.id = o.customer_id)
         ->  Index Only Scan using opt_customers_pkey on opt_customers c (actual time=0.015..0.016 rows=4.00 loops=1)
         ->  Index Scan using opt_orders_cust_idx on opt_orders o (actual time=0.006..0.027 rows=50.00 loops=1)
 Execution Time: 0.089 ms
```

4 customers, 50 orders, 55 buffers. If an input isn't sorted, the Merge Join needs a `Sort` below it, which reads everything first, and it usually loses to a Hash Join. Like the Hash Join, it only handles equality.

### 3.4 Where the planner switches, and where it should

The `c.id <= N` join for growing N. The plan the planner chose, and each strategy forced:

| Customers (N) | Orders out | Planner chose | Nested Loop | Hash Join | Merge Join |
|---:|---:|---|---:|---:|---:|
| 10 | 150 | Nested Loop | 0.25 ms | 10.3 ms | **0.20 ms** |
| 50 | 750 | Nested Loop | 0.60 ms | 10.7 ms | **0.38 ms** |
| 100 | 1,500 | **Hash Join** | 1.08 ms | 10.9 ms | **0.64 ms** |
| 200 | 3,000 | Hash Join | 2.00 ms | 11.3 ms | **1.16 ms** |
| 500 | 7,500 | Hash Join | 2.75 ms | 12.8 ms | **2.63 ms** |
| 1,000 | 15,000 | Hash Join | 5.32 ms | 14.6 ms | **5.07 ms** |
| 2,000 | 30,000 | Hash Join | 10.5 ms | 16.2 ms | **10.0 ms** |
| 5,000 | 75,000 | Hash Join | 45.4 ms | **19.6 ms** | 24.7 ms |
| 10,000 | 150,000 | Hash Join | 57.6 ms | **26.2 ms** | 49.1 ms |

- **The Hash Join's time is nearly flat**: it reads all 150,000 orders whatever N is. The Nested Loop's and Merge Join's grow with N.
- **The real crossover is between 2,000 and 5,000 customers.** The planner switched at 100, so from 100 to 2,000 its choice was 1.6 to 17 times slower than the best alternative.
- The estimates were exact at every N (`rows=1500` for 1,500, and so on). As in Lesson 10.1's section 8.2, the problem is the **cost** of an index lookup: `random_page_cost = 4` prices every heap page the Nested Loop and the Merge Join visit as a random read from disk. With `SET random_page_cost = 1.1`, a typical value for SSDs, the planner keeps the Nested Loop up to 2,000 customers and switches to the Hash Join at 5,000, close to the measured crossover. Lesson 10.3 makes that change properly.

Expect the same pattern wherever data is mostly in memory: the default costs favour reading whole tables over many index lookups.

### 3.5 Joins on something other than `=`

Hash and Merge Joins need an equality in the join condition. For anything else, only the Nested Loop is left. Revenue by order size band:

```sql
EXPLAIN (ANALYZE)
SELECT b.band, count(*) AS orders
FROM   lab.opt_orders o
JOIN   (VALUES ('small', 0, 50), ('medium', 50, 150), ('large', 150, 1000)) AS b (band, lo, hi)
       ON o.total_amount >= b.lo AND o.total_amount < b.hi
GROUP  BY b.band;
```

```
 HashAggregate  (cost=2235.34..2235.37 rows=3 width=40) (actual time=42.259..42.261 rows=3.00 loops=1)
   Group Key: "*VALUES*".column1
   ->  Nested Loop  (cost=0.42..1985.34 rows=50000 width=32) (actual time=0.055..24.714 rows=150000.00 loops=1)
         ->  Values Scan on "*VALUES*"  (cost=0.00..0.04 rows=3 width=40) (actual time=0.003..0.006 rows=3.00 loops=1)
         ->  Index Only Scan using opt_orders_total_idx on opt_orders o  (cost=0.42..495.10 rows=16667 width=6) (actual time=0.026..4.686 rows=50000.00 loops=3)
               Index Cond: ((total_amount >= ("*VALUES*".column2)::numeric) AND (total_amount < ("*VALUES*".column3)::numeric))
               Heap Fetches: 0
               Index Searches: 3
 Execution Time: 42.362 ms
```

Three bands, three range lookups in the `total_amount` index (an index-only scan, since `total_amount` is all it needs). Switch Nested Loops off and look at the plan:

```sql
BEGIN;
SET LOCAL enable_nestloop = off;
EXPLAIN (COSTS OFF) SELECT b.band, count(*) ...;   -- same query
ROLLBACK;
```

```
 HashAggregate
   Group Key: "*VALUES*".column1
   ->  Nested Loop
         Disabled: true
         ->  Values Scan on "*VALUES*"
         ->  Index Only Scan using opt_orders_total_idx on opt_orders o
```

Still a Nested Loop, now marked **`Disabled: true`**: there was no other way to compute the join, so PostgreSQL used the disabled strategy anyway and says so. That line is new in PostgreSQL 18; before, a disabled node only showed up as an absurdly high cost. ShopNest's flash-sale lookup (Lesson 6.4: `f.active_during @> o.placed_at`) is the same kind of join: a Nested Loop with an index lookup (GiST) on the inner side, or an equality on `product_id` first and the range as a filter.

### 3.6 `EXISTS` and `NOT EXISTS`: semi- and anti-joins

```sql
EXPLAIN (ANALYZE)
SELECT count(*) FROM lab.opt_customers c
WHERE  EXISTS (SELECT 1 FROM lab.opt_orders o WHERE o.customer_id = c.id AND o.status = 'cancelled');
```

```
 Aggregate  (cost=3667.00..3667.01 rows=1 width=8) (actual time=11.682..11.683 rows=1.00 loops=1)
   ->  Hash Right Semi Join  (cost=311.00..3647.71 rows=7716 width=0) (actual time=1.856..11.656 rows=500.00 loops=1)
         Hash Cond: (o.customer_id = c.id)
         ->  Seq Scan on opt_orders o  (cost=0.00..3250.00 rows=7735 width=8) (actual time=0.011..8.902 rows=7500.00 loops=1)
               Filter: (status = 'cancelled'::text)
         ->  Hash  (cost=186.00..186.00 rows=10000 width=8) (actual time=1.776..1.776 rows=10000.00 loops=1)
               Buckets: 16384  Batches: 1  Memory Usage: 519kB
 Execution Time: 11.772 ms
```

`EXISTS` becomes a **semi-join**: each customer is returned once if at least one order matches, however many do. `NOT EXISTS` becomes an **anti-join** (`Hash Right Anti Join`, 9,500 customers), returning the customers with no match. Any of the three strategies can do them. "Right" means the hash table was built on the side you'd expect to be the outer one (customers), so that the orders could be streamed past it. Writing `EXISTS` rather than `IN (SELECT …)` or a join with `DISTINCT` gives the planner this choice; Lesson 10.4 compares the forms.

Look at the estimate: **7,716 customers expected, 500 found**, 15 times fewer. The planner knows 7,735 orders are cancelled and assumed they were spread over different customers. In this data, all of a customer's orders have the same status, so the 7,500 cancelled orders belong to only 500 customers. Here it didn't matter, but a semi-join estimated 15 times too high feeds 15 times too many rows into whatever comes next. Lesson 10.3 is about where these assumptions come from.

---

## 4. Parallel query

A large scan or join can be split between several processes. The "revenue by city" join over all orders, with parallelism allowed, as PostgreSQL chose by default:

```sql
EXPLAIN (ANALYZE)
SELECT c.city, sum(o.total_amount)
FROM   lab.opt_customers c JOIN lab.opt_orders o ON o.customer_id = c.id
GROUP  BY c.city;
```

```
 Finalize GroupAggregate  (cost=4241.38..4242.41 rows=5 width=40) (actual time=36.263..38.756 rows=5.00 loops=1)
   Group Key: c.city
   ->  Gather Merge  (cost=4241.38..4242.29 rows=8 width=40) (actual time=36.255..38.743 rows=10.00 loops=1)
         Workers Planned: 1
         Workers Launched: 1
         ->  Sort  (...) (actual time=34.288..34.291 rows=5.00 loops=2)
               Sort Key: c.city
               ->  Partial HashAggregate  (...) (actual time=34.258..34.262 rows=5.00 loops=2)
                     Group Key: c.city
                     ->  Hash Join  (cost=311.00..2800.07 rows=88235 width=14) (actual time=2.619..19.145 rows=75000.00 loops=2)
                           Hash Cond: (o.customer_id = c.id)
                           ->  Parallel Seq Scan on opt_orders o  (...) (actual time=0.006..3.892 rows=75000.00 loops=2)
                           ->  Hash  (cost=186.00..186.00 rows=10000 width=16) (actual time=2.520..2.521 rows=10000.00 loops=2)
                                 Buckets: 16384  Batches: 1  Memory Usage: 628kB
                                 Buffers: shared hit=172
                                 ->  Seq Scan on opt_customers c  (...) (actual time=0.013..0.820 rows=10000.00 loops=2)
 Execution Time: 38.945 ms
```

Reading it from the inside out:

- **`Parallel Seq Scan`** divides the table's pages between the processes: each got about 75,000 orders (`loops=2`: the worker plus the leader, Lesson 10.1, section 6.2).
- The **`Hash`** below it is *not* parallel: **each process built its own complete hash table** of all 10,000 customers (`rows=10000.00 loops=2`, 172 buffers for an 86-page table). Each used 628 kB of its own `work_mem`.
- Each process aggregated its share (`Partial HashAggregate`, 5 rows each), the leader collected the 10 partial rows (`Gather Merge`) and combined them (`Finalize GroupAggregate`).

With `min_parallel_table_scan_size = 0` and the parallel costs set to 0 (to let the planner use more workers on this small table), more workers give a **`Parallel Hash`**: one shared hash table, built by all processes together:

```
                     ->  Parallel Hash Join  (cost=179.75..2343.88 rows=62500 width=14) (actual time=0.881..12.405 rows=50000.00 loops=3)
                           ->  Parallel Seq Scan on opt_orders o  (...) (actual time=0.005..2.979 rows=50000.00 loops=3)
                           ->  Parallel Hash  (cost=127.67..127.67 rows=4167 width=16) (actual time=0.771..0.771 rows=3333.33 loops=3)
                                 Buckets: 16384  Batches: 1  Memory Usage: 640kB
```

| Workers | Time |
|---:|---:|
| 0 (serial) | 53.0 ms |
| 1 (the default plan) | 31.9 ms |
| 2 | 23.9 ms |
| 4 | 16.9 ms |

Three processes (2 workers + leader) took 45 % of the serial time, five took 32 %: good, not perfect, since starting workers and combining their results cost time too.

How PostgreSQL decides:

| Setting | Default | Effect |
|---|---:|---|
| `max_parallel_workers_per_gather` | 2 | Workers one `Gather` may use; 0 switches parallel query off |
| `max_parallel_workers` | 8 | Workers for the whole server; when they're busy, `Workers Launched` is less than `Workers Planned` |
| `min_parallel_table_scan_size` | 8 MB | Smaller tables aren't scanned in parallel; each tripling of the size allows one more worker, which is why `opt_orders` (11 MB) got only 1 |
| `parallel_setup_cost`, `parallel_tuple_cost` | 1000, 0.1 | The planner's price for starting workers and passing rows between them |
| `ALTER TABLE … SET (parallel_workers = n)` | | Overrides the size rule for one table |

A few things prevent parallel plans: functions marked `PARALLEL UNSAFE` (the default for functions you create without saying otherwise, Lesson 8.1), most writes, and cursors. And **memory multiplies**: `work_mem` is per node *per process*, so the non-parallel `Hash` above used 2 × 628 kB, and with 4 workers it would use 5 times as much. Lesson 15.1 sizes `work_mem` with that in mind.

---

## 5. Looking at the rejected plans: `enable_*`

The planner shows only the plan it chose. To see what an alternative would have cost and taken, discourage a strategy for one transaction:

```sql
BEGIN;
SET LOCAL enable_hashjoin = off;
SET LOCAL enable_mergejoin = off;
EXPLAIN (ANALYZE) SELECT ...;
ROLLBACK;
```

| Setting | Discourages |
|---|---|
| `enable_seqscan`, `enable_indexscan`, `enable_indexonlyscan`, `enable_bitmapscan` | Each scan type |
| `enable_nestloop`, `enable_hashjoin`, `enable_mergejoin` | Each join type |
| `enable_memoize`, `enable_material` | The caching nodes in front of a Nested Loop's inner side |
| `enable_hashagg`, `enable_sort`, `enable_incremental_sort` | Aggregation and sorting choices |

They **discourage**, they don't forbid: when there's no other way (a range join, a table with no index), PostgreSQL uses the disabled strategy anyway, and from PostgreSQL 18 marks it `Disabled: true` (section 3.5). That's what makes them good for diagnosis: compare the forced plan's estimated cost and actual time with the chosen one's. If the forced plan is faster but costs more, the cost model is off (section 3.4); if its estimates are far from the actuals, the statistics are (Lesson 10.3).

Never leave them off in an application: they apply to every query in the session, including all the ones the default plan suits, and the forced plan of today is the wrong plan when the data grows. Fix the cause: an index, the statistics, the cost settings.

---

## 6. Cleanup

Lesson 10.3 starts from the tables as Lesson 10.1 left them. Drop this lesson's two indexes:

```sql
DROP INDEX lab.opt_orders_total_idx, lab.opt_orders_placed_idx;
```

---

## 7. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| "Seq Scan means a missing index" | Indexing columns for queries that read most of the table | For many rows, a Seq Scan or bitmap is right; check how many rows match |
| Judging an index without looking at correlation | An Index Scan touching a page per row (15,043 buffers for 15,000 rows) | `pg_stats.correlation`; expect bitmaps on uncorrelated columns |
| Expecting an index to keep `ORDER BY` with a bitmap scan | An extra `Sort` above the bitmap | Only an Index (or Index-Only) Scan returns rows in index order |
| Ignoring `lossy` in `Heap Blocks` | `Rows Removed by Index Recheck` in the thousands | More `work_mem` for that query, or a more selective condition |
| Assuming an index-only scan never touches the table | `Heap Fetches` in the thousands | Keep the table vacuumed; `INDEX_CLEANUP ON` when VACUUM bypassed the indexes |
| A join on a foreign key without an index on it | Nested Loop with a `Seq Scan` inside, millions of `Rows Removed by Join Filter` | Index the column (`CREATE INDEX … (customer_id)`) |
| Thinking Hash Join is always the safe choice | 2–10× slower than a Nested Loop for small outer inputs (section 3.4) | Check the forced alternatives; tune `random_page_cost` (Lesson 10.3) |
| Expecting a Hash or Merge Join on `<`, `BETWEEN`, `@>` | Nested Loop, `Disabled: true` when forced off | Give the inner side an index that supports the operator |
| Writing `IN (SELECT …)` with `DISTINCT` or a join instead of `EXISTS` | Duplicate work, or no semi-join | `EXISTS` / `NOT EXISTS` (Lesson 10.4) |
| Forgetting memory per parallel process | `work_mem` × processes × nodes | Count `loops` under `Gather` when sizing `work_mem` |
| Leaving `enable_*` off in the application | Other queries slow down later | `SET LOCAL` for diagnosis only |

---

## 8. Exercises

Use the lab tables with this lesson's two indexes (re-create them if you already ran section 6). Set `max_parallel_workers_per_gather = 0` in your session for stable plans.

**Q1.** Run the join `SELECT c.full_name, o.id FROM lab.opt_customers c JOIN lab.opt_orders o ON o.customer_id = c.id` once with `WHERE c.id = 42` and once with `WHERE c.tier = 'vip'`. Which join strategy did PostgreSQL choose for each, and why? Then force a Nested Loop for the VIP version. Was the planner right?

**Q2.** Run the Merge Join of section 3.3 (`ORDER BY c.id LIMIT 50`) and then without `LIMIT`. Does the plan change? How many buffers does each use, and why does the second one look like section 2.2's bad Index Scan?

**Q3.** Inside `BEGIN … ROLLBACK`, create an index on `status` and look at the plans for `WHERE status = 'cancelled'` (5 % of rows) and `WHERE status = 'delivered'` (80 %), with `SELECT sum(total_amount)`. Explain both choices. What does `Heap Blocks` tell you about the first?

**Q4.** For which of these queries can PostgreSQL use an Index-Only Scan with this lesson's indexes? (a) `SELECT count(*) FROM lab.opt_orders WHERE customer_id = 42` (b) `SELECT id FROM lab.opt_orders WHERE placed_at > now() - interval '1 day'` (c) `SELECT placed_at FROM lab.opt_orders ORDER BY placed_at DESC LIMIT 5` (d) `SELECT sum(total_amount) FROM lab.opt_orders WHERE total_amount > 200`

**Q5.** In section 2.6, why did the bitmap scan still beat the Seq Scan at 60 % of the rows, even though it visited almost every page? Would you expect the same on a 500 GB table on network storage?

**Q6.** A plan shows `Nested Loop … (actual time=… rows=48000.00 loops=1)` over an outer `Seq Scan … (rows=12 …) (actual … rows=48000.00 loops=1)` and an inner `Index Scan … (actual time=0.010..0.012 rows=1.00 loops=48000)`. What went wrong, and what would the planner probably have chosen with a correct estimate?

**Q7.** `work_mem` is 64 MB, `max_parallel_workers_per_gather` is 4. A query has two non-parallel `Hash` nodes below a `Gather` with 4 workers launched. How much memory can those hash tables use in total? What changes with `Parallel Hash`?

**Q8.** Write the query "customers who have never had a cancelled order" with `NOT EXISTS`. Which join appears? How many rows did it estimate and return, and what does the difference have to do with section 3.6?

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** `c.id = 42`: a **Nested Loop**: the outer side is one customer, found through the primary key, and the inner side is one bitmap lookup of their 15 orders (23 buffers, 0.18 ms). `c.tier = 'vip'`: a **Hash Join**: 1,000 customers hashed (63 kB), all 150,000 orders streamed past (1,461 buffers, 22.1 ms). Forced:

```sql
BEGIN;
SET LOCAL enable_hashjoin = off; SET LOCAL enable_mergejoin = off;
EXPLAIN (ANALYZE, COSTS OFF)
SELECT c.full_name, o.id FROM lab.opt_customers c JOIN lab.opt_orders o ON o.customer_id = c.id
WHERE  c.tier = 'vip';
ROLLBACK;
```

```
 Nested Loop (actual time=0.029..7.546 rows=15000.00 loops=1)
   Buffers: shared hit=17086
   ->  Seq Scan on opt_customers c (actual time=0.013..0.679 rows=1000.00 loops=1)
   ->  Index Scan using opt_orders_cust_idx on opt_orders o (actual time=0.001..0.005 rows=15.00 loops=1000)
         Index Searches: 1000
 Execution Time: 8.055 ms
```

8.1 ms, **2.7 times faster** than the Hash Join, with 12 times the buffers. The planner wasn't right here, for the reason of section 3.4: 1,000 index lookups are priced as if their 17,000 page accesses were random disk reads, and here they were memory.

**A2.** With `LIMIT 50`: Merge Join, 55 buffers, 0.09 ms. Without:

```
 Merge Join (actual time=0.018..52.785 rows=150000.00 loops=1)
   Buffers: shared hit=150190
   ->  Index Only Scan using opt_customers_pkey on opt_customers c (actual time=0.012..1.022 rows=10000.00 loops=1)
   ->  Index Scan using opt_orders_cust_idx on opt_orders o (actual time=0.004..35.290 rows=150000.00 loops=1)
         Buffers: shared hit=150160
 Execution Time: 57.664 ms
```

Still a Merge Join, because the query wants the result in `c.id` order, and the indexes deliver that without a sort. But walking all orders in `customer_id` order is an Index Scan on a column with correlation 0.07: one page access per row, 150,160 buffers for a 1,375-page table, as in section 2.2. A Hash Join plus a `Sort` of 150,000 rows was estimated to be more expensive.

**A3.**

```sql
BEGIN;
CREATE INDEX opt_orders_status_idx ON lab.opt_orders (status);
EXPLAIN (ANALYZE, COSTS OFF) SELECT sum(total_amount) FROM lab.opt_orders WHERE status = 'cancelled';
EXPLAIN (ANALYZE, COSTS OFF) SELECT sum(total_amount) FROM lab.opt_orders WHERE status = 'delivered';
ROLLBACK;
```

```
 Aggregate (actual time=2.671..2.672 rows=1.00 loops=1)
   ->  Bitmap Heap Scan on opt_orders (actual time=0.480..1.909 rows=7500.00 loops=1)
         Recheck Cond: (status = 'cancelled'::text)
         Heap Blocks: exact=1375
 Execution Time: 2.703 ms

 Aggregate (actual time=38.667..38.668 rows=1.00 loops=1)
   ->  Seq Scan on opt_orders (actual time=0.010..20.011 rows=120000.00 loops=1)
         Filter: (status = 'delivered'::text)
         Rows Removed by Filter: 30000
 Execution Time: 38.694 ms
```

5 % of the rows: a bitmap scan. `Heap Blocks: exact=1375` means it visited **every page** of the table, since cancelled orders (every 20th) are on all of them; it still won, by only examining 7,500 rows. 80 %: a Seq Scan, as expected. An index on a column with three values is rarely worth it; Lesson 9.2's partial index (`WHERE status = 'cancelled'`) is the better tool for a rare value.

**A4.** (a) Yes: `count(*)` with a condition on `customer_id` needs nothing but the index. (b) No: it needs `id`, which isn't in `opt_orders_placed_idx`. An Index Scan, or an index on `(placed_at) INCLUDE (id)` (Lesson 9.4). (c) Yes, reading the index backwards: an `Index Only Scan Backward`. (d) Yes: the index on `total_amount` contains everything needed. In all three, `Heap Fetches` depends on how recently the table was vacuumed.

**A5.** The bitmap scan visits about the same pages as the Seq Scan, but only examines the rows its bitmap marks, while the Seq Scan evaluates `total_amount < …` on all 150,000 rows; and visiting pages out of order costs nothing when they're in memory. On a 500 GB table on network storage, few pages are in memory: the Seq Scan reads in large sequential chunks with read-ahead, while the bitmap's jumps become separate I/O requests. There, the Seq Scan wins well below 60 %. Which is exactly the situation the planner's default costs are made for.

**A6.** The outer `Seq Scan` was estimated at 12 rows and returned 48,000: the planner chose a Nested Loop for 12 lookups and got 48,000 of them. With the right estimate, it would most likely have hashed the inner table once (a Hash Join) instead of 48,000 index lookups. The time per lookup looks tiny (0.012 ms) and isn't: × 48,000 = 576 ms. Fix the estimate on that outer scan (Lesson 10.3).

**A7.** A non-parallel `Hash` is built by **each** process: 5 processes (4 workers + leader) × 2 nodes × 64 MB = **640 MB** at most, for one query. (PostgreSQL also lets hash tables use `hash_mem_multiplier` × `work_mem`, 2 by default, so up to twice that.) With `Parallel Hash`, the processes share one hash table per node, which may use `work_mem` × (number of processes) between them, so the worst case is similar, but the table is built once, not five times, and can be bigger before spilling.

**A8.**

```sql
EXPLAIN (ANALYZE)
SELECT count(*) FROM lab.opt_customers c
WHERE  NOT EXISTS (SELECT 1 FROM lab.opt_orders o WHERE o.customer_id = c.id AND o.status = 'cancelled');
```

```
 Aggregate  (cost=3653.42..3653.43 rows=1 width=8) (actual time=11.428..11.429 rows=1.00 loops=1)
   ->  Hash Right Anti Join  (cost=311.00..3647.71 rows=2284 width=0) (actual time=10.338..10.993 rows=9500.00 loops=1)
```

An anti-join, estimated at **2,284** customers, actually **9,500**. It's the mirror image of section 3.6: the planner assumed the 7,500 cancelled orders belong to about 7,700 different customers, leaving only 2,284 without one. In fact they belong to 500, so 9,500 customers have none. The same wrong assumption about how the rows are distributed, once too high and once too low.

</details>

---

## Summary

- **Seq Scan** reads every page and tests every row; its cost doesn't depend on matches. **Index Scan** fetches the heap row of each index entry, in index order (good for `ORDER BY … LIMIT`). **Bitmap Heap Scan** collects matches first and visits each page once in table order. **Index-Only Scan** skips the heap for pages the visibility map marks all-visible (`Heap Fetches` shows the rest).
- **Correlation** (`pg_stats`) decides what an Index Scan costs: 182 buffers for 15,000 rows on `placed_at`, 15,043 on `total_amount`.
- Measured: a few rows → Index Scan; a few percent and beyond → Bitmap, which here beat the Seq Scan even at 60 %. The planner switched to a Seq Scan at 50 %, which took 57 % longer than the bitmap, because its costs assume disk.
- Bitmaps combine indexes (`BitmapOr`, `BitmapAnd`) and become **lossy** when `work_mem` is short (`Rows Removed by Index Recheck`).
- **Nested Loop**: small outer side, indexed inner side, no memory, any join condition. Without an inner index: 7.5 million comparisons, 848 ms. **Memoize** caches repeated inner lookups. **Hash Join**: equality only, reads both inputs once, flat cost. **Merge Join**: equality only, cheap when both inputs come sorted, stops early.
- The planner switched to a Hash Join at 100 customers; the measured crossover was 2,000–5,000. Estimates were exact; `random_page_cost` (Lesson 10.3) wasn't.
- `EXISTS` / `NOT EXISTS` become **semi-** and **anti-joins**; both were misestimated 15× and 4× here because cancelled orders cluster on 500 customers.
- **Parallel query** split the join over 1–4 workers (53 → 17 ms). A non-parallel `Hash` is built by every process, each with its own `work_mem`.
- `enable_*` settings show the rejected plans; PostgreSQL 18 marks unavoidable ones `Disabled: true`. Diagnosis only, never in the application.

**Next:** [Lesson 10.3: Statistics & the Query Planner](3_statistics_planner.md). Where the planner's row estimates come from (`pg_stats`, histograms, most common values), why correlated columns fool it, and how `CREATE STATISTICS` and the cost settings fix the plans of Lessons 10.1 and 10.2.
