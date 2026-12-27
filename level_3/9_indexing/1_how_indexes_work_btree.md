# Lesson 9.1: How Indexes Work: The B-Tree

> **Level:** Advanced · **Time:** about 90 minutes · **Needs:** Levels 1 and 2 (especially 2.5 `ORDER BY`/`LIMIT`, 3.1 primary keys, 3.2 foreign keys, 5.5 time zones)

## What you'll learn

1. Why "My Orders" got slow: PostgreSQL read **1,783 pages** to find 10 rows. With 50 users at once, one request took **57 ms** without an index and **0.44 ms** with it
2. How a table is stored (**8 kB pages**, row addresses called **`ctid`**), and what's inside a **B-tree**: you'll open real index pages and see the entries
3. Why a B-tree stays shallow: **4 levels for 30 million rows**, so 4 page reads to find any key
4. The first things to read in **`EXPLAIN (ANALYZE)`**: scan type, `Index Cond` vs `Filter`, `Rows Removed by Filter`, `Index Searches`, `Buffers`
5. The three jobs of a B-tree: **lookups** (`=`, `IN`), **ranges**, and **sorted output** (`ORDER BY … LIMIT 20` from 22 ms to **0.013 ms**), and where it doesn't help: `OFFSET 100000`
6. **Six reasons PostgreSQL ignores your index**, each reproduced, including a Node.js-style trap: `customer_id = 42.0`
7. **`NULL`s** in an index, and why `NULLS LAST` can bring the sort back
8. What an index costs: inserts **2.7× slower** with three extra indexes, and a plain **`CREATE INDEX` that blocks every write**

> 🆕 **New level, new folder:** `level_3/9_indexing/`. Section 0 creates the lab table `lab.orders_bench` (200,000 rows), used in Lessons 9.1 to 9.4.

> 🧪 No migration, and nothing in the `shop` schema changes. All plans come from PostgreSQL 18.7 with default settings. Your times will differ; the plan shapes and page counts should match, or be very close.

---

## 0. Setup: 200,000 orders

ShopNest's 12 orders are too few to show anything: the whole table fits in one page. Index behaviour needs volume, so Level 3 uses generated tables in their own schema, `lab`. Run this as `shopnest_app`:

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

VACUUM ANALYZE lab.orders_bench;
```

`ANALYZE` collects the statistics the planner needs (row counts, common values). `VACUUM` also marks the pages as fully visible, which section 5 benefits from. Autovacuum would do both within a minute or so; doing it by hand gives everyone the same plans.

The data: 20,000 customers with 10 orders each, one order every 90 seconds from 1 January to 28 July 2026, and these statuses:

```sql
SELECT status, count(*) FROM lab.orders_bench GROUP BY status ORDER BY count(*) DESC;
```

```
  status   | count
-----------+--------
 delivered | 150000
 shipped   |  26000
 paid      |  14000
 pending   |   6000
 cancelled |   4000
```

And the sizes on disk:

```sql
SELECT relname, relpages, reltuples, pg_size_pretty(pg_relation_size(oid)) AS size
FROM   pg_class
WHERE  oid IN ('lab.orders_bench'::regclass, 'lab.orders_bench_pkey'::regclass)
ORDER  BY relname;
```

```
      relname      | relpages | reltuples |  size
-------------------+----------+-----------+---------
 orders_bench      |     1783 |    200000 | 14 MB
 orders_bench_pkey |      551 |    200000 | 4408 kB
```

Remember **1,783**: that's the number of 8 kB pages in the table, and it will show up in every slow plan of this lesson. There's already one index, `orders_bench_pkey`: every `PRIMARY KEY` and `UNIQUE` constraint creates one (Lesson 3.1).

---

## 1. The ShopNest problem

The "My Orders" page runs this for the logged-in customer:

```sql
EXPLAIN (ANALYZE)
SELECT id, status, total_amount, placed_at
FROM   lab.orders_bench
WHERE  customer_id = 42;
```

```
 Seq Scan on orders_bench  (cost=0.00..4283.00 rows=10 width=31) (actual time=0.005..6.133 rows=10.00 loops=1)
   Filter: (customer_id = 42)
   Rows Removed by Filter: 199990
   Buffers: shared hit=1783
 Planning Time: 0.028 ms
 Execution Time: 6.142 ms
```

`EXPLAIN (ANALYZE)` runs the query and shows how PostgreSQL executed it. Lesson 10.1 covers all of it; for now, four lines are enough:

- **`Seq Scan`** (sequential scan): it read the table from the first page to the last.
- **`Rows Removed by Filter: 199990`**: it looked at 200,000 rows and threw away 199,990.
- **`Buffers: shared hit=1783`**: it touched 1,783 pages, the whole table. `hit` means they were in PostgreSQL's cache; `read` would mean it had to ask the operating system.
- **`rows=10.00`**: the actual number of rows. PostgreSQL 18 prints two decimals, older versions `rows=10`.

6 ms doesn't sound bad. But a sequential scan uses the CPU the entire time, and it grows with the table. Here are random customers' pages, requested with `pgbench` for 5 seconds on a 12-core machine:

| Concurrent users | No index: latency | No index: requests/s | With an index: latency | With an index: requests/s |
|---:|---:|---:|---:|---:|
| 1 | 6.1 ms | 165 | 0.054 ms | 18,540 |
| 50 | 57 ms | 875 | 0.44 ms | 112,610 |

With 50 users the cores are saturated and everyone waits for everyone else. Now take the table to 20 million orders, 100 times larger: each request has to go through about 178,000 pages, 1.4 GB. From a disk delivering 200 MB/s, that's about 7 seconds. That's how an orders page ends up taking 8 seconds, without anyone having changed the code.

With an index, the number of pages barely changes when the table grows. The rest of this lesson explains why.

---

## 2. How a table is stored

PostgreSQL stores a table as a file of **8 kB pages** (also called blocks), known as the **heap**. A new row goes wherever there's room; no order is kept. Every row version has a physical address, the **`ctid`**: `(page number, position in the page)`.

```sql
SELECT ctid, id, customer_id FROM lab.orders_bench WHERE customer_id = 42;
```

```
    ctid    |   id   | customer_id
------------+--------+-------------
 (0,41)     |     41 |          42
 (178,72)   |  20041 |          42
 (356,102)  |  40041 |          42
 (535,18)   |  60041 |          42
 (713,47)   |  80041 |          42
 (891,78)   | 100041 |          42
 (1069,106) | 120041 |          42
 (1248,23)  | 140041 |          42
 (1426,53)  | 160041 |          42
 (1604,82)  | 180041 |          42
```

Customer 42's ten orders are on ten different pages. Nothing in the heap says which ones, so without an index PostgreSQL has to look at all 1,783.

Given the address, getting a row costs one page:

```sql
EXPLAIN (ANALYZE) SELECT * FROM lab.orders_bench WHERE ctid = '(178,72)';
```

```
 Tid Scan on orders_bench  (cost=0.00..4.01 rows=1 width=39) (actual time=0.002..0.002 rows=1.00 loops=1)
   TID Cond: (ctid = '(178,72)'::tid)
   Buffers: shared hit=1
```

**That's the idea of an index: a second structure that answers "which `ctid`s have `customer_id = 42`?" quickly.**

> ⚠️ Don't store a `ctid` or use it as an identifier in an app. It changes when the row is updated (exercise 5) or the table is rewritten.

---

## 3. Inside a B-tree

`CREATE INDEX` builds a **B-tree** unless you ask for another type (Lesson 9.3). It's a file of 8 kB pages, separate from the table, arranged as a tree:

```
                          ┌──────────────────────┐
 root page                │ <88 │ 88… │ 175… │ … │        "for key 42, go to the first page"
                          └──┬─────┬──────┬──────┘
               ┌─────────────┘     │      └────────────┐
        ┌──────▼──────┐     ┌──────▼──────┐     ┌──────▼──────┐
 leaf   │ 1  → ctids  │ ◄─► │ 88 → ctids  │ ◄─► │ 175 → ctids │ ◄─► …
 pages  │ 2  → ctids  │     │ 89 → ctids  │     │ 176 → ctids │
        │ …           │     │ …           │     │ …           │
        │ 42 → ctids ─┼──┐  └─────────────┘     └─────────────┘
        └─────────────┘  └──► heap pages 0, 178, 356, …
```

- **Leaf pages** hold every key in sorted order, each with the `ctid`s of its rows.
- The **root** (and the internal pages, in larger indexes) holds only "keys from here on are in that page".
- Leaf pages are linked to their neighbours in **both directions**, so PostgreSQL can walk through the keys forwards or backwards without going back to the root.

Create the index the "My Orders" page needs:

```sql
CREATE INDEX orders_bench_customer_id_idx
    ON lab.orders_bench (customer_id);
```

### 3.1 Looking at real pages

You don't have to believe the drawing. The extension `pageinspect` shows the contents of pages. It needs a superuser, so connect as `postgres` for this section only:

```bash
psql -h localhost -U postgres -d shopnest_dev
```

```sql
CREATE EXTENSION IF NOT EXISTS pageinspect;

SELECT root, level FROM bt_metap('lab.orders_bench_customer_id_idx');
```

```
 root | level
------+-------
    3 |     1
```

The root is page 3, at **level 1**. Leaves are always level 0, so this tree has two levels: root and leaves. The page types:

```sql
SELECT type, count(*)
FROM   bt_multi_page_stats('lab.orders_bench_customer_id_idx', 1, -1)
GROUP  BY type;
```

```
 type | count
------+-------
 r    |     1
 l    |   230
```

One root (`r`) pointing to 230 leaves (`l`). And the first entries of the first leaf:

```sql
SELECT itemoffset, itemlen, data, tids[1:3] AS first_tids
FROM   bt_page_items('lab.orders_bench_customer_id_idx', 1)
LIMIT  4;
```

```
 itemoffset | itemlen |          data           |             first_tids
------------+---------+-------------------------+------------------------------------
          1 |      16 | 58 00 00 00 00 00 00 00 |
          2 |      80 | 01 00 00 00 00 00 00 00 | {"(178,31)","(356,61)","(534,89)"}
          3 |      80 | 02 00 00 00 00 00 00 00 | {"(0,1)","(178,32)","(356,62)"}
          4 |      80 | 03 00 00 00 00 00 00 00 | {"(0,2)","(178,33)","(356,63)"}
```

`data` is the key in hexadecimal, lowest byte first. Entry 2 is customer 1, entry 3 customer 2, entry 4 customer 3: **sorted**, each with a list of `ctid`s. Entry 1 is the page's **high key**: hex `58` = 88, so everything on this page is below 88, and larger keys are to the right.

Each customer appears **once**, with all ten `ctid`s in one entry of 80 bytes. This is **deduplication** (PostgreSQL 13+), and it makes a difference: this index takes 1,856 kB, while the primary key's index, which has 200,000 different keys, takes 4,408 kB for the same number of rows.

### 3.2 Why it stays shallow

A leaf of the primary key's index holds up to 367 entries, and an internal page about as many pointers. Each extra level multiplies the capacity by a few hundred. I built four indexes on a `bigint` column with distinct values:

| Rows | Index size | Levels (root to leaf) |
|---:|---:|---:|
| 300 | 16 kB | 1 |
| 100,000 | 2 MB | 2 |
| 1,000,000 | 21 MB | 3 |
| 30,000,000 | 643 MB | **4** |

From 1 million to 30 million rows, a lookup costs **one page more**. A sequential scan would cost 30 times more. (Level = `bt_metap`'s `level` + 1.)

You can check it with the primary key, which has three levels:

```sql
EXPLAIN (ANALYZE) SELECT * FROM lab.orders_bench WHERE id = 150000;
```

```
 Index Scan using orders_bench_pkey on orders_bench  (cost=0.42..8.44 rows=1 width=39) (actual time=0.004..0.004 rows=1.00 loops=1)
   Index Cond: (id = 150000)
   Index Searches: 1
   Buffers: shared hit=4
```

`Buffers: shared hit=4`: root, internal page, leaf, and one heap page for the row.

---

## 4. The lookup, with the index

Back as `shopnest_app`, run the "My Orders" query again:

```sql
EXPLAIN (ANALYZE)
SELECT id, status, total_amount, placed_at
FROM   lab.orders_bench
WHERE  customer_id = 42;
```

```
 Bitmap Heap Scan on orders_bench  (cost=4.37..42.25 rows=10 width=31) (actual time=0.006..0.010 rows=10.00 loops=1)
   Recheck Cond: (customer_id = 42)
   Heap Blocks: exact=10
   Buffers: shared hit=12
   ->  Bitmap Index Scan on orders_bench_customer_id_idx  (cost=0.00..4.37 rows=10 width=0) (actual time=0.003..0.003 rows=10.00 loops=1)
         Index Cond: (customer_id = 42)
         Index Searches: 1
         Buffers: shared hit=2
 Planning Time: 0.018 ms
 Execution Time: 0.015 ms
```

**From 6.1 ms to 0.015 ms, and from 1,783 pages to 12.** Read it from the inside out:

1. **`Bitmap Index Scan`** searched the index: 2 pages, the root and one leaf. It returns addresses, not rows.
2. **`Bitmap Heap Scan`** sorted those addresses by page and fetched the 10 heap pages (`Heap Blocks: exact=10`).

A plain **`Index Scan`**, as for the primary key above, fetches each row as soon as it finds the entry. The bitmap version first collects all addresses, so each heap page is visited only once and in order. PostgreSQL chooses between them by cost. Lesson 10.2 compares them.

### 4.1 `Index Cond` and `Filter`

These two lines tell you most about an index:

| Line | Meaning |
|---|---|
| **`Index Cond`** | Used to **find** the entries. Rows that don't match are never touched |
| **`Filter`** | Checked on each row **after** fetching it. `Rows Removed by Filter` counts the wasted work |

A plan can contain an index scan and still be slow, because the index finds many rows and a `Filter` throws most of them away. When you see that, the index lacks a column (Lesson 9.2).

### 4.2 Judge by buffers first

Times change with the machine, the load and the cache. The first run right after `CREATE INDEX` took 0.039 ms instead of 0.015 ms, because two index pages weren't cached yet. The page count was 12 both times. Compare **`Buffers`** first (`hit` + `read`), then the time of a second or third run.

Buffers aren't everything, though: section 6.1 has a plan that touches *more* pages and is still several times faster.

### 4.3 `IN` and `Index Searches`

`Index Searches` (new in PostgreSQL 18) counts how many times PostgreSQL went from the root down to a leaf:

```sql
EXPLAIN (ANALYZE) SELECT id, status FROM lab.orders_bench WHERE customer_id IN (42, 43, 44);
EXPLAIN (ANALYZE) SELECT id, status FROM lab.orders_bench WHERE customer_id IN (42, 9000, 19000);
```

The inner nodes:

```
   ->  Bitmap Index Scan on orders_bench_customer_id_idx  (cost=0.00..13.11 rows=30 width=0) (actual time=0.005..0.005 rows=30.00 loops=1)
         Index Cond: (customer_id = ANY ('{42,43,44}'::bigint[]))
         Index Searches: 1
         Buffers: shared hit=2

   ->  Bitmap Index Scan on orders_bench_customer_id_idx  (cost=0.00..13.11 rows=30 width=0) (actual time=0.038..0.038 rows=30.00 loops=1)
         Index Cond: (customer_id = ANY ('{42,9000,19000}'::bigint[]))
         Index Searches: 3
         Buffers: shared hit=4 read=2
```

Customers 42, 43 and 44 are on the same leaf, so one search found all three. The other three are far apart: three searches, 2 pages each.

> 💡 **Foreign keys don't create an index on the referencing column** (Lesson 3.2). `lab.orders_bench.customer_id` is the typical case: ShopNest's real table has `orders_customer_id_idx` because Lesson 3.2 created it explicitly.

---

## 5. Ranges and sorted output

Because the leaves are sorted, a B-tree does more than find single values.

### 5.1 `ORDER BY … LIMIT`

The admin page shows the 20 latest orders:

```sql
EXPLAIN (ANALYZE)
SELECT id, customer_id, total_amount, placed_at
FROM   lab.orders_bench
ORDER  BY placed_at DESC
LIMIT  20;
```

```
 Limit  (cost=7090.02..7092.30 rows=20 width=30) (actual time=20.742..22.163 rows=20.00 loops=1)
   Buffers: shared hit=1821
   ->  Gather Merge  (cost=7090.02..29884.14 rows=200000 width=30) (actual time=20.741..22.161 rows=20.00 loops=1)
         Workers Planned: 1
         Workers Launched: 1
         Buffers: shared hit=1821
         ->  Sort  (cost=6090.01..6384.13 rows=117647 width=30) (actual time=19.796..19.797 rows=10.50 loops=2)
               Sort Key: placed_at DESC
               Sort Method: top-N heapsort  Memory: 27kB
               Buffers: shared hit=1821
               Worker 0:  Sort Method: top-N heapsort  Memory: 27kB
               ->  Parallel Seq Scan on orders_bench  (cost=0.00..2959.47 rows=117647 width=30) (actual time=0.005..6.232 rows=100000.00 loops=2)
                     Buffers: shared hit=1783
 Planning Time: 0.042 ms
 Execution Time: 22.175 ms
```

All 200,000 rows were read and sorted to keep 20. PostgreSQL even split the work between two processes (`Workers Launched: 1`, plus the main one; each read half). Now with an index on the sort column:

```sql
CREATE INDEX orders_bench_placed_at_idx
    ON lab.orders_bench (placed_at DESC);

EXPLAIN (ANALYZE)
SELECT id, customer_id, total_amount, placed_at
FROM   lab.orders_bench
ORDER  BY placed_at DESC
LIMIT  20;
```

```
 Limit  (cost=0.42..1.12 rows=20 width=30) (actual time=0.005..0.008 rows=20.00 loops=1)
   Buffers: shared hit=4
   ->  Index Scan using orders_bench_placed_at_idx on orders_bench  (cost=0.42..6990.42 rows=200000 width=30) (actual time=0.005..0.007 rows=20.00 loops=1)
         Index Searches: 1
         Buffers: shared hit=4
 Planning Time: 0.020 ms
 Execution Time: 0.013 ms
```

**From 22 ms to 0.013 ms, from 1,821 pages to 4.** There's no `Sort` node: PostgreSQL goes to the first leaf, reads 20 entries in order, and `Limit` stops it.

Did it need `DESC` in the index? No. The oldest 20 orders use the same index, walked the other way:

```sql
EXPLAIN (ANALYZE)
SELECT id, customer_id, total_amount, placed_at
FROM   lab.orders_bench
ORDER  BY placed_at
LIMIT  20;
```

```
   ->  Index Scan Backward using orders_bench_placed_at_idx on orders_bench  (cost=0.42..6990.42 rows=200000 width=30) (actual time=0.019..0.021 rows=20.00 loops=1)
```

For one column, `ASC` and `DESC` are interchangeable. The direction starts to matter with several columns (Lesson 9.2) and with `NULL`s (section 7).

### 5.2 Ranges

Orders of 15 June (UTC), as a half-open range (Lesson 2.4):

```sql
EXPLAIN (ANALYZE)
SELECT id, total_amount
FROM   lab.orders_bench
WHERE  placed_at >= '2026-06-15 00:00+00'
  AND  placed_at <  '2026-06-16 00:00+00';
```

```
 Index Scan using orders_bench_placed_at_idx on orders_bench  (cost=0.42..44.18 rows=988 width=14) (actual time=0.011..0.109 rows=960.00 loops=1)
   Index Cond: ((placed_at >= '2026-06-15 00:00:00+00'::timestamp with time zone) AND (placed_at < '2026-06-16 00:00:00+00'::timestamp with time zone))
   Index Searches: 1
   Buffers: shared hit=15
```

One search for one end of the range, then along the linked leaves to the other: 960 rows from 15 pages.

### 5.3 `min` and `max`

The smallest and largest keys are at the two ends of the index:

```sql
EXPLAIN (ANALYZE) SELECT min(placed_at), max(placed_at) FROM lab.orders_bench;
```

```
 Result  (cost=0.89..0.90 rows=1 width=16) (actual time=0.046..0.046 rows=1.00 loops=1)
   Buffers: shared hit=8
   InitPlan 1
     ->  Limit  (cost=0.42..0.45 rows=1 width=8) (actual time=0.019..0.019 rows=1.00 loops=1)
           Buffers: shared hit=4
           ->  Index Only Scan Backward using orders_bench_placed_at_idx on orders_bench  (cost=0.42..5204.42 rows=200000 width=8) (actual time=0.019..0.019 rows=1.00 loops=1)
                 Heap Fetches: 0
                 Index Searches: 1
                 Buffers: shared hit=4
   InitPlan 2
     ->  Limit  (cost=0.42..0.45 rows=1 width=8) (actual time=0.024..0.024 rows=1.00 loops=1)
           Buffers: shared hit=4
           ->  Index Only Scan using orders_bench_placed_at_idx on orders_bench orders_bench_1  (cost=0.42..5204.42 rows=200000 width=8) (actual time=0.024..0.024 rows=1.00 loops=1)
                 Heap Fetches: 0
                 Index Searches: 1
                 Buffers: shared hit=4
```

PostgreSQL rewrote each into "the first entry from this end". An **`Index Only Scan`** doesn't visit the table at all, because the index already contains the value. That's Lesson 9.4.

### 5.4 Where sorting doesn't save you: `OFFSET`

Page 5,001 of the admin list:

```sql
EXPLAIN (ANALYZE)
SELECT id, customer_id, total_amount, placed_at
FROM   lab.orders_bench
ORDER  BY placed_at DESC
LIMIT  20 OFFSET 100000;
```

```
 Limit  (cost=3495.42..3496.12 rows=20 width=30) (actual time=13.291..13.294 rows=20.00 loops=1)
   Buffers: shared hit=1190
   ->  Index Scan using orders_bench_placed_at_idx on orders_bench  (cost=0.42..6990.42 rows=200000 width=30) (actual time=0.005..11.196 rows=100020.00 loops=1)
         Index Searches: 1
         Buffers: shared hit=1190
```

The index is used, and it still takes 13 ms: a B-tree can find a **key** quickly, but not "the 100,000th entry", so PostgreSQL walks over 100,000 rows and discards them. Give it a key instead, the `placed_at` of the last row the user saw (keyset pagination, Lesson 2.5):

```sql
EXPLAIN (ANALYZE)
SELECT id, customer_id, total_amount, placed_at
FROM   lab.orders_bench
WHERE  placed_at < '2026-04-15 04:01:30+00'
ORDER  BY placed_at DESC
LIMIT  20;
```

```
 Limit  (cost=0.42..1.17 rows=20 width=30) (actual time=0.012..0.015 rows=20.00 loops=1)
   Buffers: shared hit=4
   ->  Index Scan using orders_bench_placed_at_idx on orders_bench  (cost=0.42..3721.51 rows=99262 width=30) (actual time=0.012..0.014 rows=20.00 loops=1)
         Index Cond: (placed_at < '2026-04-15 04:01:30+00'::timestamp with time zone)
         Index Searches: 1
         Buffers: shared hit=4
 Execution Time: 0.023 ms
```

The same 20 rows from 4 pages. (With real data, two orders can have the same `placed_at`, so the key needs `id` as a tie-breaker, and the index a second column.)

### 5.5 What a B-tree can do

| Works with | Examples |
|---|---|
| Equality | `=`, `IN (…)`, `= ANY(array)` |
| Ranges | `<`, `<=`, `>=`, `>`, `BETWEEN` |
| `NULL` tests | `IS NULL`, `IS NOT NULL` |
| Sorted output | `ORDER BY`, `min()`, `max()`, both directions |
| Prefixes | `LIKE 'abc%'`, with the right operator class (section 6.3) |

It can't help with "contains": `LIKE '%mug%'`, JSONB `@>`, arrays, overlapping ranges or full-text search. Those need the other index types (Lesson 9.3).

---

## 6. Six reasons PostgreSQL ignores your index

"I created the index and it still does a Seq Scan." It's almost always one of these.

### 6.1 Too many rows match

```sql
CREATE INDEX orders_bench_status_idx ON lab.orders_bench (status);

EXPLAIN (ANALYZE) SELECT id, total_amount FROM lab.orders_bench WHERE status = 'delivered';
EXPLAIN (ANALYZE) SELECT id, total_amount FROM lab.orders_bench WHERE status = 'cancelled';
```

```
 Seq Scan on orders_bench  (cost=0.00..4283.00 rows=149980 width=14) (actual time=0.007..13.189 rows=150000.00 loops=1)
   Filter: (status = 'delivered'::text)
   Rows Removed by Filter: 50000
   Buffers: shared hit=1783
 Execution Time: 16.585 ms

 Bitmap Heap Scan on orders_bench  (cost=49.75..1886.49 rows=4300 width=14) (actual time=0.325..1.417 rows=4000.00 loops=1)
   Recheck Cond: (status = 'cancelled'::text)
   Heap Blocks: exact=1783
   Buffers: shared hit=1783 read=6
   ->  Bitmap Index Scan on orders_bench_status_idx  (cost=0.00..48.67 rows=4300 width=0) (actual time=0.179..0.179 rows=4000.00 loops=1)
         Index Cond: (status = 'cancelled'::text)
         Index Searches: 1
         Buffers: shared read=6
 Execution Time: 1.530 ms
```

Same column, same index, two plans. For 75 % of the rows the index only adds work: every page has to be read anyway. Forcing the index (`SET enable_seqscan = off`) gave 16.2 ms, no gain, for 131 pages more.

The second plan is instructive too. The cancelled orders are spread over all 1,783 pages, so the index saved **no pages at all** (1,789 against 1,783). It's faster because PostgreSQL looked at 4,000 rows instead of 200,000. The sequential scan took 8 to 12 ms for the same rows. While everything is cached, the index wins clearly; when the pages have to come from a slow disk, saving no pages means it wins much less.

**There's no fixed percentage where the switch happens.** It depends on how the rows are spread over the pages. These two each select half the table:

```sql
EXPLAIN (ANALYZE) SELECT id, total_amount FROM lab.orders_bench WHERE placed_at < '2026-04-15 00:00+00';
EXPLAIN (ANALYZE) SELECT id, total_amount FROM lab.orders_bench WHERE customer_id <= 10000;
```

```
 Index Scan using orders_bench_placed_at_idx on orders_bench  (cost=0.42..3733.79 rows=99564 width=14) (actual time=0.017..13.687 rows=99839.00 loops=1)
   Index Cond: (placed_at < '2026-04-15 00:00:00+00'::timestamp with time zone)
   Index Searches: 1
   Buffers: shared hit=996 read=190

 Seq Scan on orders_bench  (cost=0.00..4283.00 rows=99796 width=14) (actual time=0.005..10.437 rows=100000.00 loops=1)
   Filter: (customer_id <= 10000)
   Rows Removed by Filter: 100000
   Buffers: shared hit=1783
```

Orders are inserted in time order, so the older half of the orders is the first half of the file, and the index leads to just those pages. Half of the customers are scattered over the whole file. PostgreSQL knows this from a statistic called **correlation**, between the column's order and the order in the table:

```sql
SELECT attname, round(correlation::numeric, 2) AS correlation
FROM   pg_stats
WHERE  schemaname = 'lab' AND tablename = 'orders_bench'
ORDER  BY attname;
```

```
   attname    | correlation
--------------+-------------
 customer_id  |        0.11
 id           |        1.00
 placed_at    |        1.00
 status       |        0.58
 total_amount |        0.01
```

(`ANALYZE` works on a sample, so the values between 0 and 1 vary a little.)

For a rare status, don't index the whole column: a **partial index** (Lesson 9.2) covers only the rows you look for.

### 6.2 The column is inside an expression

"Orders of 15 June", written with a function on the column:

```sql
EXPLAIN (ANALYZE)
SELECT count(*)
FROM   lab.orders_bench
WHERE  date_trunc('day', placed_at AT TIME ZONE 'UTC') = timestamp '2026-06-15';
```

```
 Finalize Aggregate  (cost=4843.51..4843.52 rows=1 width=8) (actual time=11.931..13.262 rows=1.00 loops=1)
   Buffers: shared hit=1783
   ->  Gather  (cost=4843.29..4843.50 rows=2 width=8) (actual time=11.888..13.259 rows=2.00 loops=1)
         ...
               ->  Parallel Seq Scan on orders_bench  (cost=0.00..3841.82 rows=588 width=0) (actual time=8.578..10.809 rows=480.00 loops=2)
                     Filter: (date_trunc('day'::text, (placed_at AT TIME ZONE 'UTC'::text)) = '2026-06-15 00:00:00'::timestamp without time zone)
                     Rows Removed by Filter: 99520
 Execution Time: 13.275 ms
```

The index is sorted by `placed_at`, not by `date_trunc(…)` of it, and PostgreSQL doesn't try to work out that the two orders agree. Leave the column alone and put the computation on the other side:

```sql
EXPLAIN (ANALYZE)
SELECT count(*)
FROM   lab.orders_bench
WHERE  placed_at >= '2026-06-15 00:00+00'
  AND  placed_at <  '2026-06-16 00:00+00';
```

```
 Aggregate  (cost=34.65..34.66 rows=1 width=8) (actual time=0.127..0.127 rows=1.00 loops=1)
   Buffers: shared hit=6
   ->  Index Only Scan using orders_bench_placed_at_idx on orders_bench  (cost=0.42..32.18 rows=988 width=0) (actual time=0.014..0.082 rows=960.00 loops=1)
         Index Cond: ((placed_at >= '2026-06-15 00:00:00+00'::timestamp with time zone) AND (placed_at < '2026-06-16 00:00:00+00'::timestamp with time zone))
         Heap Fetches: 0
         Index Searches: 1
         Buffers: shared hit=6
 Execution Time: 0.135 ms
```

**13.3 ms and 1,783 pages against 0.14 ms and 6 pages**, with the same answer. A condition that an index can use this way is called **sargable** (from "search argument").

It applies to arithmetic too: `customer_id + 1 = 43` was a sequential scan, although any person can see it means `customer_id = 42`. When you really need the function, as in `lower(email) = …`, index the expression itself (Lesson 9.2).

### 6.3 `LIKE` and the collation

Another table, with 50,000 product names:

```sql
CREATE TABLE lab.names_bench (
    id   bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name text NOT NULL
);
INSERT INTO lab.names_bench (name)
SELECT (ARRAY['Ceramic Mug','Table Lamp','Desk Mat','Notebook','Water Bottle'])[1 + g % 5] || ' ' || g
FROM   generate_series(1, 50000) AS g;
CREATE INDEX names_bench_name_idx ON lab.names_bench (name);
VACUUM ANALYZE lab.names_bench;

EXPLAIN (ANALYZE) SELECT id FROM lab.names_bench WHERE name LIKE 'Table Lamp 10%';
```

```
 Seq Scan on names_bench  (cost=0.00..973.00 rows=505 width=8) (actual time=0.009..2.355 rows=222.00 loops=1)
   Filter: (name ~~ 'Table Lamp 10%'::text)
   Rows Removed by Filter: 49778
   Buffers: shared hit=348
```

A prefix search should suit a sorted structure, and yet the index isn't used. The database's collation is `en_US.utf8`, which sorts by the rules of a language: it compares letters first, and punctuation and case only afterwards. In such an order, strings with the same prefix aren't guaranteed to be next to each other. An index with **`text_pattern_ops`** sorts character by character:

```sql
CREATE INDEX names_bench_name_pattern_idx
    ON lab.names_bench (name text_pattern_ops);

EXPLAIN (ANALYZE) SELECT id FROM lab.names_bench WHERE name LIKE 'Table Lamp 10%';
```

```
 Bitmap Heap Scan on names_bench  (cost=17.49..389.48 rows=505 width=8) (actual time=0.035..0.064 rows=222.00 loops=1)
   Filter: (name ~~ 'Table Lamp 10%'::text)
   Heap Blocks: exact=11
   Buffers: shared hit=11 read=4
   ->  Bitmap Index Scan on names_bench_name_pattern_idx  (cost=0.00..17.36 rows=495 width=0) (actual time=0.028..0.028 rows=222.00 loops=1)
         Index Cond: ((name ~>=~ 'Table Lamp 10'::text) AND (name ~<~ 'Table Lamp 11'::text))
         Index Searches: 1
         Buffers: shared read=4
```

(You may get a plain `Index Scan` instead: `ANALYZE` works on a random sample, and the two plans cost nearly the same here.) PostgreSQL turned the prefix into a range, "from `Table Lamp 10` up to before `Table Lamp 11`". Such an index also serves `=`, but not `ORDER BY name` or `name > 'M'`, which need the normal one.

If the database's collation is `C`, or the column has `COLLATE "C"`, a normal index works for prefixes. Check yours with `SELECT datcollate FROM pg_database WHERE datname = current_database();`.

**No B-tree helps with `LIKE '%Lamp 101%'`** or with `ILIKE`: without a known beginning, there's nowhere to start searching. Both were sequential scans here, and `ILIKE` took 18 ms against 3 ms for `LIKE`. Use full-text search (Lesson 6.5) or trigrams (Lesson 16.2).

### 6.4 The value has a different type

`customer_id` is a `bigint`. What happens with other types?

| Condition | Plan |
|---|---|
| `customer_id = 42` | Index |
| `customer_id = 42::int` | Index (`int` and `bigint` can be compared directly) |
| `customer_id = '42'` | Index (an untyped literal becomes a `bigint`) |
| `customer_id = 42.0` or `42::numeric` | **Sequential scan** |

```sql
EXPLAIN (ANALYZE) SELECT id, status FROM lab.orders_bench WHERE customer_id = 42.0;
```

```
 Gather  (cost=1000.00..4647.71 rows=1000 width=17) (actual time=0.103..10.208 rows=10.00 loops=1)
   Workers Planned: 1
   Workers Launched: 1
   Buffers: shared hit=1783
   ->  Parallel Seq Scan on orders_bench  (cost=0.00..3547.71 rows=588 width=17) (actual time=0.298..7.335 rows=5.00 loops=2)
         Filter: ((customer_id)::numeric = 42.0)
         Rows Removed by Filter: 99995
         Buffers: shared hit=1783
```

`(customer_id)::numeric` gives it away: PostgreSQL converted the **column**, on every row, so this is the previous problem in disguise. The estimate suffers as well (1,000 rows instead of 10). It happens when an app declares a parameter as `numeric` or `decimal`, or computes an ID with a function that returns `numeric`. The result is correct, so nobody notices. Look for `::` next to a column name in the `Filter` line.

A mismatch between text and number, on the other hand, isn't slow but an error:

```sql
SELECT id FROM lab.orders_bench WHERE status = 5;
```

```
ERROR:  operator does not exist: text = integer
HINT:  No operator matches the given name and argument types. You might need to add explicit type casts.
```

If you "fix" it by casting the column (`sku::int = 5`), you've lost the index. Cast the value: `sku = '5'`.

### 6.5 The table is tiny

```sql
CREATE TABLE lab.tiny_products AS
SELECT g::bigint AS id, 'SKU-' || g AS sku FROM generate_series(1, 18) AS g;
ALTER TABLE lab.tiny_products ADD PRIMARY KEY (id);
ANALYZE lab.tiny_products;

EXPLAIN (ANALYZE) SELECT * FROM lab.tiny_products WHERE id = 7;
```

```
 Seq Scan on tiny_products  (cost=0.00..1.23 rows=1 width=14) (actual time=0.003..0.004 rows=1.00 loops=1)
   Filter: (id = 7)
   Rows Removed by Filter: 17
   Buffers: shared hit=1
```

All 18 rows are in one page. An index would mean at least two pages, one for the index and one for the row, and the planner knows it: estimated cost 8.15 with the index, 1.23 without. This is why you can't judge an index on development data. **A `Seq Scan` isn't a mistake in itself.** On a small table, or when you need most of the rows, it's the best plan.

### 6.6 The statistics don't match the table

The planner decides from statistics, not from the data. I loaded the 200,000 orders into a new table with autovacuum turned off, created an index on `customer_id`, and looked at the estimate for customer 42 (really 10 rows):

| State | Estimated rows |
|---|---:|
| Never analyzed | 722 |
| After `ANALYZE` | **10** |
| Analyzed with 10 rows in it, then 200,000 loaded | 1 |

The index was used all three times here, because a single condition on a selective column is an easy decision. With 722 instead of 10, a join or a sort on top can go wrong, and Lesson 10.3 shows how. Autovacuum runs `ANALYZE` in the background, usually within a minute of a large load, but a report that starts directly after the load gets the old numbers. **After a bulk load, run `ANALYZE table_name;` yourself.**

Creating an ordinary index doesn't require an `ANALYZE`: statistics belong to the table's columns, not to the index. (An index on an expression does need one, Lesson 9.2.)

### 6.7 A checklist

When an index isn't used:

1. Is the table large, and does the query return a small part of it? (6.1, 6.5)
2. Is the column alone on its side of the condition, with no function, arithmetic or cast? (6.2, 6.4)
3. For `LIKE`: is it a prefix, and does the index have `text_pattern_ops`? (6.3)
4. Is the estimated `rows=` close to the actual one? If not, run `ANALYZE`. (6.6)
5. Still unclear: `SET enable_seqscan = off;` in your session, and compare the plan, cost and time. If the index is slower, the planner was right. If it's still not used, the index can't serve this condition. Then `RESET enable_seqscan;`. Never put this setting in the app.

---

## 7. `NULL`s in a B-tree

PostgreSQL's B-tree stores `NULL`s (Oracle's doesn't store rows where all indexed columns are `NULL`). A lab table with shipments, 2 % of them not shipped yet:

```sql
CREATE TABLE lab.shipments_bench (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    order_id   bigint NOT NULL,
    shipped_at timestamptz
);
INSERT INTO lab.shipments_bench (order_id, shipped_at)
SELECT g, CASE WHEN g % 50 <> 0
               THEN timestamptz '2026-01-01 00:00+00' + g * interval '2 minutes' END
FROM   generate_series(1, 100000) AS g;
CREATE INDEX shipments_bench_shipped_at_idx ON lab.shipments_bench (shipped_at);
VACUUM ANALYZE lab.shipments_bench;

EXPLAIN (ANALYZE) SELECT id, order_id FROM lab.shipments_bench WHERE shipped_at IS NULL;
```

```
 Index Scan using shipments_bench_shipped_at_idx on shipments_bench  (cost=0.29..73.72 rows=1910 width=16) (actual time=0.022..0.498 rows=2000.00 loops=1)
   Index Cond: (shipped_at IS NULL)
   Index Searches: 1
   Buffers: shared hit=637 read=4
```

`IS NULL` works as an `Index Cond`. But where are the `NULL`s in the order? PostgreSQL treats them as larger than every value: **last** in `ASC`, **first** in `DESC`. "The latest shipments" therefore starts with those that haven't been shipped:

```sql
SELECT id, shipped_at FROM lab.shipments_bench ORDER BY shipped_at DESC LIMIT 3;
```

```
  id   | shipped_at
-------+------------
 99050 |
 99100 |
 99150 |
```

The usual fix is `NULLS LAST` (Lesson 2.5), and it has a price:

```sql
EXPLAIN (ANALYZE)
SELECT id, shipped_at FROM lab.shipments_bench
ORDER  BY shipped_at DESC NULLS LAST LIMIT 20;
```

```
 Limit  (cost=4297.96..4298.01 rows=20 width=16) (actual time=17.081..17.084 rows=20.00 loops=1)
   Buffers: shared hit=637
   ->  Sort  (cost=4297.96..4547.96 rows=100000 width=16) (actual time=17.081..17.082 rows=20.00 loops=1)
         Sort Key: shipped_at DESC NULLS LAST
         Sort Method: top-N heapsort  Memory: 26kB
         Buffers: shared hit=637
         ->  Seq Scan on shipments_bench  (cost=0.00..1637.00 rows=100000 width=16) (actual time=0.004..5.732 rows=100000.00 loops=1)
               Buffers: shared hit=637
```

The sort is back: 17 ms. The index can be read as "ascending, `NULL`s last" or, backwards, "descending, `NULL`s first". "Descending, `NULL`s last" is neither. Two solutions:

```sql
-- 1. You don't want unshipped rows anyway: say so. The existing index works.
EXPLAIN (ANALYZE)
SELECT id, shipped_at FROM lab.shipments_bench
WHERE  shipped_at IS NOT NULL
ORDER  BY shipped_at DESC LIMIT 20;
```

```
 Limit  (cost=0.29..0.99 rows=20 width=16) (actual time=0.016..0.020 rows=20.00 loops=1)
   Buffers: shared hit=3
   ->  Index Scan Backward using shipments_bench_shipped_at_idx on shipments_bench  (cost=0.29..3412.87 rows=98090 width=16) (actual time=0.015..0.018 rows=20.00 loops=1)
         Index Cond: (shipped_at IS NOT NULL)
         Index Searches: 1
         Buffers: shared hit=3
```

```sql
-- 2. You want them, at the end: build the index in exactly that order.
CREATE INDEX shipments_bench_shipped_nl_idx
    ON lab.shipments_bench (shipped_at DESC NULLS LAST);
```

With the second index, the `NULLS LAST` query is an `Index Scan` of 3 pages in 0.03 ms. Prefer the first solution when it fits: no additional index.

---

## 8. What an index costs

### 8.1 Every write maintains every index

An `INSERT` adds one row to the table and one entry to **each** index. Inserting the 200,000 orders into an empty copy of the table (median of five runs):

| Indexes on the table | Time | Table | Indexes |
|---|---:|---:|---:|
| Primary key only | 365 ms | 14 MB | 4 MB |
| Primary key + `customer_id`, `placed_at`, `status` | **985 ms** | 14 MB | **15 MB** |

2.7 times slower, and the indexes take more space than the table. (They're also larger than the ones you built above: an index filled row by row has fuller and emptier pages, while `CREATE INDEX` sorts first and packs them.) Reads pay a little too, since the indexes compete with tables for the cache.

So index what your queries need, not every column. Good candidates:

- foreign key columns you join or filter on, or whose parent rows get deleted (Lesson 3.2),
- columns in the `WHERE` of frequent queries that return few rows,
- the sort column of frequent `ORDER BY … LIMIT` queries.

Lesson 9.5 finds the indexes nobody uses.

### 8.2 `CREATE INDEX` blocks writes

Building an index on a live table is an operation of its own. In one session, start a transaction and create an index, without committing:

```sql
-- session A
BEGIN;
CREATE INDEX orders_bench_lock_demo_idx ON lab.orders_bench (total_amount);
SELECT mode, granted FROM pg_locks WHERE relation = 'lab.orders_bench'::regclass;
```

```
   mode    | granted
-----------+---------
 ShareLock | t
```

```sql
-- session B
SET lock_timeout = '1s';
SELECT count(*) FROM lab.orders_bench WHERE customer_id = 42;
INSERT INTO lab.orders_bench (customer_id, status, total_amount, placed_at)
VALUES (42, 'pending', 10, now());
```

```
 count
-------
    10

ERROR:  canceling statement due to lock timeout
```

Reading works, writing waits, until session A finishes. (`lock_timeout` makes session B give up after a second; without it, it would wait as long as needed.) Now undo it:

```sql
-- session A
ROLLBACK;
```

On this table a build takes 40 ms and nobody notices. On a table with 100 million orders it takes minutes, and for all that time no customer can check out. In production, use:

```sql
CREATE INDEX CONCURRENTLY orders_bench_demo_idx ON lab.orders_bench (total_amount);
DROP INDEX CONCURRENTLY lab.orders_bench_demo_idx;
```

`CONCURRENTLY` allows writes during the build. In exchange:

- it reads the table twice and is slower (60 ms against 39 ms here, more under load),
- it can't run inside a transaction block, so it needs its own migration file (Lesson 7.1),
- it waits for transactions that were already open,
- if it fails, it leaves an `INVALID` index that you have to drop (Lesson 9.5).

Lesson 12.4 builds migrations around it.

---

## 9. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Testing indexes on 12 rows | Always `Seq Scan`, whatever you create | Generate realistic volume, as in section 0 |
| Function, arithmetic or cast on the column | `Seq Scan` with the expression in `Filter` | Bare column on one side, computation on the other |
| Comparing a `bigint` with a `numeric` parameter | `(customer_id)::numeric` in `Filter`, 1,783 pages for 10 rows | Declare the parameter with the column's type |
| Indexing `status` for its frequent value | The index isn't used for 75 % of the rows, and costs every write | Partial index for the rare values (Lesson 9.2) |
| Expecting `LIKE 'abc%'` to use a normal index | `Seq Scan` in `en_US.utf8` | `text_pattern_ops` |
| Expecting any B-tree to help `LIKE '%abc%'` | `Seq Scan` | Full-text search or trigrams (6.5, 16.2) |
| Deep `OFFSET` on an indexed sort | 100,020 rows read for 20 | Keyset pagination: `WHERE placed_at < …` |
| `DESC NULLS LAST` on a plain index | The `Sort` is back (17 ms) | `WHERE … IS NOT NULL`, or an index in that order |
| Comparing only milliseconds | Cache effects look like improvements | Compare `Buffers`, then warm runs |
| Treating every `Seq Scan` as a bug | Useless indexes on small tables | It's right for small tables and large results |
| Assuming a foreign key has an index | Slow joins, slow `DELETE` on the parent | Create it yourself (Lesson 3.2) |
| Plain `CREATE INDEX` on a busy table | All writes hang until it's done | `CREATE INDEX CONCURRENTLY` |
| No `ANALYZE` after a bulk load | Estimates far off (722 for 10 rows) | `ANALYZE table_name;` |

---

## 10. Exercises

Use `lab.orders_bench` with the indexes from sections 3 and 5.

**Q1.** Finance looks for orders of exactly 159.25. Measure the query before and after creating an index on `total_amount`. How many heap pages does the index version read, and why so many for 1,000 rows? Drop the index afterwards.

**Q2.** This query for March's orders ignores the index on `placed_at`. Explain why, rewrite it, and compare the buffers and the estimated rows.

```sql
SELECT id, placed_at FROM lab.orders_bench
WHERE  extract(year FROM placed_at) = 2026 AND extract(month FROM placed_at) = 3;
```

**Q3.** `WHERE total_amount * 1.15 > 182` (the total with 15 % VAT) can't use an index on `total_amount`. Rewrite it so that it can.

**Q4.** `SELECT count(*) FROM lab.orders_bench WHERE status = 'delivered'` **does** use `orders_bench_status_idx`, although `SELECT id, total_amount … WHERE status = 'delivered'` doesn't (section 6.1). Look at the plan and explain the difference.

**Q5.** In a transaction, note the `ctid` of order 1, set its status to `'shipped'`, and look at the `ctid` again. Then roll back. What does it tell you about how PostgreSQL updates a row, and about what an update means for indexes?

**Q6.** A primary key index has three levels (`level = 2` in `bt_metap`). How many pages does `SELECT * … WHERE id = …` touch? How many for a table with 30 million rows? And a sequential scan, if 200,000 rows take 1,783 pages?

**Q7.** Which of these can use an index on `lab.orders_bench (placed_at DESC)`? Decide first, then check with `EXPLAIN`.
a) `ORDER BY placed_at ASC LIMIT 5`
b) `WHERE placed_at::date = '2026-06-15'`
c) `WHERE placed_at > now() - interval '7 days'`
d) `WHERE placed_at BETWEEN '2026-06-01' AND '2026-06-02'`

**Q8.** A colleague wants to put `CREATE INDEX orders_placed_at_idx ON shop.orders (placed_at)` into a migration that runs with `psql -1` during business hours, on a table with 50 million rows. What do you tell them?

**Q9.** Clean up: drop `orders_bench_status_idx` and the tables `lab.names_bench`, `lab.tiny_products` and `lab.shipments_bench`. Keep `lab.orders_bench` and its indexes on `customer_id` and `placed_at` for Lesson 9.2.

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.**

```sql
EXPLAIN (ANALYZE) SELECT id, customer_id, total_amount FROM lab.orders_bench WHERE total_amount = 159.25;
CREATE INDEX orders_bench_total_amount_idx ON lab.orders_bench (total_amount);
EXPLAIN (ANALYZE) SELECT id, customer_id, total_amount FROM lab.orders_bench WHERE total_amount = 159.25;
DROP INDEX lab.orders_bench_total_amount_idx;
```

Before: `Seq Scan`, 1,783 pages, 14.6 ms. After:

```
 Bitmap Heap Scan on orders_bench  (cost=20.16..1605.97 rows=999 width=22) (actual time=0.167..0.576 rows=1000.00 loops=1)
   Recheck Cond: (total_amount = 159.25)
   Heap Blocks: exact=1000
   Buffers: shared hit=1006
```

0.6 ms, but 1,000 heap pages: every one of the 1,000 rows is on a different page (correlation 0.01, section 6.1). The index saved 44 % of the pages and most of the time, because PostgreSQL looked at 1,000 rows rather than 200,000.

**A2.** The index is sorted by `placed_at`, not by the year or month extracted from it (section 6.2).

```sql
EXPLAIN (ANALYZE)
SELECT id, placed_at FROM lab.orders_bench
WHERE  placed_at >= '2026-03-01 00:00+00' AND placed_at < '2026-04-01 00:00+00';
```

| | Plan | Estimated rows | Actual rows | Pages | Time |
|---|---|---:|---:|---:|---:|
| `extract` | Parallel Seq Scan | 5 | 29,760 | 1,783 | 29.8 ms |
| Range | Index Scan | 29,422 | 29,760 | 357 | 4.2 ms |

The estimate is the second problem: PostgreSQL has no statistics on `extract(month FROM placed_at)` and guesses 5 rows. In a larger query, that would mislead the rest of the plan. (The range version also states its time zone; `extract` on a `timestamptz` uses the session's.)

**A3.** Move the arithmetic to the constant:

```sql
SELECT id, customer_id, total_amount FROM lab.orders_bench WHERE total_amount > 182 / 1.15;
```

With an index on `total_amount`, this is a `Bitmap Heap Scan` with `Index Cond: (total_amount > 158.2608695652173913)`: 2,000 rows in 0.8 ms, against 22 ms for the original. PostgreSQL calculates `182 / 1.15` once, while planning. Rounding can matter in such rewrites: here both return the same 2,000 rows.

**A4.**

```
 Aggregate  (cost=3528.02..3528.03 rows=1 width=8) (actual time=11.859..11.859 rows=1.00 loops=1)
   Buffers: shared hit=4 read=128
   ->  Index Only Scan using orders_bench_status_idx on orders_bench  (cost=0.42..3153.07 rows=149980 width=0) (actual time=0.018..6.781 rows=150000.00 loops=1)
         Index Cond: (status = 'delivered'::text)
         Heap Fetches: 0
```

`count(*)` needs no column other than `status`, so the index alone answers it: 132 pages instead of 1,783. The other query needs `id` and `total_amount`, which are only in the table. The rule "75 % of the rows means no index" applies when the table has to be visited (Lesson 9.4).

**A5.**

```sql
BEGIN;
SELECT ctid, status FROM lab.orders_bench WHERE id = 1;
UPDATE lab.orders_bench SET status = 'shipped' WHERE id = 1;
SELECT ctid, status FROM lab.orders_bench WHERE id = 1;
ROLLBACK;
```

```
 ctid  |  status
-------+-----------
 (0,1) | delivered

   ctid    | status
-----------+---------
 (1782,71) | shipped
```

The row moved from page 0 to the last page, 1782 (your position may differ). PostgreSQL doesn't change a row in place: it writes a **new version** and keeps the old one for transactions that still need it (Lesson 11.1). After the `ROLLBACK`, the old version at `(0,1)` is the valid one again. For the indexes, a new address means new entries, in **all** of them, even those on columns that didn't change. (PostgreSQL can avoid this when there's room on the same page and no indexed column changed.)

**A6.** 3 index pages + 1 heap page = **4**. With 30 million rows, four levels + 1 = **5**. The sequential scan grows with the table: 30,000,000 / 200,000 × 1,783 ≈ **267,000 pages**, about 2 GB.

**A7.**
a) **Yes**: `Index Scan Backward`.
b) **No**: `placed_at::date` is an expression on the column (6.2). Use a range.
c) **Yes**: `now() - interval '7 days'` is a single value, calculated once per query, and the column stands alone.
d) **Yes**, as a range. But `BETWEEN` includes both ends, so it also returns an order placed at exactly 2 June 00:00 (Lesson 2.4).

**A8.** It takes a `SHARE` lock on `orders`: no inserts, updates or deletes, so no checkouts, until the index is built **and the transaction commits** (with `psql -1`, that includes everything after it in the file). Use `CREATE INDEX CONCURRENTLY` in a separate migration that runs without `-1`, since it can't run in a transaction block, and check afterwards that the index isn't `INVALID`.

**A9.**

```sql
DROP INDEX lab.orders_bench_status_idx;
DROP TABLE lab.names_bench, lab.tiny_products, lab.shipments_bench;
VACUUM ANALYZE lab.orders_bench;

SELECT indexname FROM pg_indexes WHERE schemaname = 'lab' AND tablename = 'orders_bench';
```

```
          indexname
------------------------------
 orders_bench_pkey
 orders_bench_customer_id_idx
 orders_bench_placed_at_idx
```

</details>

---

## Summary

- A table is an **unordered heap of 8 kB pages**; a row's address is its **`ctid`**. Without an index, finding 10 rows means reading all 1,783 pages, and the work grows with the table.
- A **B-tree** keeps the keys **sorted** in linked leaf pages, each key with its `ctid`s, under a shallow tree: 4 levels for 30 million rows. Repeated keys are stored once (deduplication).
- It does three jobs: **lookups** (6.1 ms to 0.015 ms), **ranges**, and **sorted output** (22 ms to 0.013 ms for `ORDER BY … LIMIT 20`), in both directions. It can't jump to an `OFFSET`; use keyset pagination.
- In a plan, **`Index Cond`** finds rows and **`Filter`** discards them afterwards. Compare **`Buffers`** before times.
- PostgreSQL skips an index when **too many rows match** (which depends on how they're spread: `correlation`), when the column is inside an **expression** or gets **cast** (`customer_id = 42.0`), for `LIKE` without **`text_pattern_ops`**, or on a **tiny table**. Outdated **statistics** make the estimates wrong: run `ANALYZE` after bulk loads.
- **`NULL`s are indexed** and count as the largest values. `DESC NULLS LAST` needs `IS NOT NULL` in the query or an index in that order.
- Indexes aren't free: three more made inserts **2.7× slower**. A plain `CREATE INDEX` **blocks writes**; in production, use `CONCURRENTLY`.

**Next:** [Lesson 9.2: Composite, Partial & Expression Indexes](2_composite_partial_expression_indexes.md). One index for "customer 42's latest orders", a much smaller one for only the pending orders, and one that makes `lower(email)` fast.
