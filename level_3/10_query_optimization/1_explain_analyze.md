# Lesson 10.1: `EXPLAIN ANALYZE`: How to Read Query Plans

> **Level:** Advanced · **Time:** about 90 minutes · **Needs:** Section 9 (Indexing)

## What you'll learn

1. **`EXPLAIN` vs `EXPLAIN ANALYZE`**: estimates vs a real run, why a write needs `BEGIN … ROLLBACK` (an `EXPLAIN ANALYZE DELETE` deleted 7,500 orders), and what measuring costs (a 20.5 ms query showed **29.6 ms** under `EXPLAIN ANALYZE`)
2. Reading a plan **from the innermost node out**, and the numbers on each node: `cost`, `rows`, `width`, `actual time`, `loops`. You'll compute a `Seq Scan`'s cost by hand (**3,250** = 1,375 pages + 150,000 rows × 0.0125)
3. **Inclusive vs exclusive time**, **startup vs total cost** (why `LIMIT 10` can be instant or not), and the **`loops` trap**: per-loop averages, in nested loops and in parallel plans
4. **`BUFFERS`**, which PostgreSQL 18 shows by default: `hit`, `read`, `dirtied`, `temp`. A cold run read 1,460 pages in **0.53 ms** (from the OS cache, not the disk), and an index scan touched a 1,375-page table **150,160 times**
5. The two ways a plan goes wrong: a **bad estimate** (750 rows expected, 22,320 found) and a **bad cost model** (the planner chose a Hash Join taking **18.5 ms** over a Nested Loop taking **1.1 ms**, with exact row counts)
6. **Spills and `work_mem`**: a sort that spilled 6 MB to disk ran no slower than in memory, a hash join in 8 batches ran **37 % slower**, and `work_mem` changed the plan itself
7. The other options: `SETTINGS`, `SERIALIZE`, `VERBOSE`, `WAL`, `MEMORY`, `GENERIC_PLAN`, `FORMAT JSON`

> 🆕 **New section, new folder:** `level_3/10_query_optimization/`. Section 0 creates two lab tables, `lab.opt_customers` (10,000 rows) and `lab.opt_orders` (150,000 rows), used in Lessons 10.1 to 10.4.

All plans were produced by PostgreSQL 18.7 in a Podman container (default settings: `shared_buffers = 128MB`, `work_mem = 4MB`) on a 12-core machine. Your times will differ; the plan shapes, actual row counts and buffer counts should match. Estimates and costs can differ slightly, because `ANALYZE` reads a random sample (Lesson 10.3).

---

## 0. Setup: the Section 10 lab

These tables live in their own schema, `lab`, so they never mix with ShopNest's data. Run this as `shopnest_app`:

```sql
CREATE SCHEMA IF NOT EXISTS lab;
DROP TABLE IF EXISTS lab.opt_orders, lab.opt_customers;

CREATE TABLE lab.opt_customers (
    id        bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    full_name text NOT NULL,
    city      text NOT NULL,
    tier      text NOT NULL
);

CREATE TABLE lab.opt_orders (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    customer_id  bigint        NOT NULL REFERENCES lab.opt_customers (id),
    status       text          NOT NULL,
    total_amount numeric(12,2) NOT NULL,
    placed_at    timestamptz   NOT NULL
);

INSERT INTO lab.opt_customers (full_name, city, tier)
SELECT 'Customer ' || g,
       (ARRAY['Dhaka','Chattogram','Sylhet','Rajshahi','Khulna'])[1 + ((g / 10) % 5)],
       CASE WHEN g % 10 = 0 THEN 'vip' ELSE 'standard' END
FROM   generate_series(1, 10000) AS g;

INSERT INTO lab.opt_orders (customer_id, status, total_amount, placed_at)
SELECT 1 + (g % 10000),
       CASE WHEN g % 100 < 80 THEN 'delivered'
            WHEN g % 100 < 95 THEN 'paid'
            ELSE 'cancelled' END,
       round((15 + (g % 250) * 0.85)::numeric, 2),
       timestamptz '2026-01-01 00:00+00' + (g * interval '2 minutes')
FROM   generate_series(1, 150000) AS g;

CREATE INDEX opt_orders_cust_idx ON lab.opt_orders (customer_id);
ANALYZE lab.opt_customers, lab.opt_orders;
```

The data is generated, so everyone gets the same rows: 1,000 VIP customers (every tenth), 15 orders per customer, 80 % delivered, 15 % paid, 5 % cancelled, one order every two minutes from 1 January to 28 July 2026. Check the sizes:

```sql
SELECT relname, relpages, reltuples, pg_size_pretty(pg_total_relation_size(oid)) AS size
FROM   pg_class
WHERE  relnamespace = 'lab'::regnamespace AND relkind IN ('r', 'i')
ORDER  BY relname;
```

```
       relname        | relpages | reltuples |  size
----------------------+----------+-----------+---------
 opt_customers        |       86 |     10000 | 960 kB
 opt_customers_pkey   |       30 |     10000 | 240 kB
 opt_orders           |     1375 |    150000 | 15 MB
 opt_orders_cust_idx  |      161 |    150000 | 1288 kB
 opt_orders_pkey      |      414 |    150000 | 3312 kB
```

`relpages` is the size in 8 kB **pages** (also called blocks), as of the last `ANALYZE`. You'll meet these numbers again in the plans.

---

## 1. The ShopNest problem

Finance runs a "VIP revenue by city" report:

```sql
SELECT c.city, count(o.id) AS orders, sum(o.total_amount) AS revenue
FROM   lab.opt_customers c
JOIN   lab.opt_orders o ON o.customer_id = c.id
WHERE  c.tier = 'vip'
  AND  o.status <> 'cancelled'
GROUP  BY c.city
ORDER  BY revenue DESC;
```

It's slower than they'd like, and someone suggests "an index on `city`, since we group by it". Try it, in a transaction so it disappears afterwards, and ask PostgreSQL what it would do:

```sql
BEGIN;
CREATE INDEX opt_customers_city_idx ON lab.opt_customers (city);
EXPLAIN (COSTS OFF)
SELECT c.city, count(o.id) AS orders, sum(o.total_amount) AS revenue
FROM   lab.opt_customers c
JOIN   lab.opt_orders o ON o.customer_id = c.id
WHERE  c.tier = 'vip' AND o.status <> 'cancelled'
GROUP  BY c.city
ORDER  BY revenue DESC;
ROLLBACK;
```

```
 Sort
   Sort Key: (sum(o.total_amount)) DESC
   ->  HashAggregate
         Group Key: c.city
         ->  Hash Join
               Hash Cond: (o.customer_id = c.id)
               ->  Seq Scan on opt_orders o
                     Filter: (status <> 'cancelled'::text)
               ->  Hash
                     ->  Seq Scan on opt_customers c
                           Filter: (tier = 'vip'::text)
```

The new index appears nowhere. The plan doesn't look anything up by city, so an index on it can't help, and it would have cost disk space and slowed every insert for nothing. That plan is the starting point of every performance question: **what does PostgreSQL actually do, and where does the time go?** `EXPLAIN` answers the first half, `EXPLAIN ANALYZE` the second.

---

## 2. `EXPLAIN` and `EXPLAIN ANALYZE`

### 2.1 `EXPLAIN` plans, `EXPLAIN ANALYZE` runs

```sql
EXPLAIN
SELECT c.city, count(o.id) AS orders, sum(o.total_amount) AS revenue
FROM   lab.opt_customers c
JOIN   lab.opt_orders o ON o.customer_id = c.id
WHERE  c.tier = 'vip' AND o.status <> 'cancelled'
GROUP  BY c.city
ORDER  BY revenue DESC;
```

```
 Sort  (cost=3954.17..3954.19 rows=5 width=48)
   Sort Key: (sum(o.total_amount)) DESC
   ->  HashAggregate  (cost=3954.05..3954.12 rows=5 width=48)
         Group Key: c.city
         ->  Hash Join  (cost=223.50..3847.30 rows=14234 width=22)
               Hash Cond: (o.customer_id = c.id)
               ->  Seq Scan on opt_orders o  (cost=0.00..3250.00 rows=142340 width=22)
                     Filter: (status <> 'cancelled'::text)
               ->  Hash  (cost=211.00..211.00 rows=1000 width=16)
                     ->  Seq Scan on opt_customers c  (cost=0.00..211.00 rows=1000 width=16)
                           Filter: (tier = 'vip'::text)
```

`EXPLAIN` alone shows the plan the planner chose and its **estimates**. It doesn't run the query, so it's safe and instant on anything, even a `DELETE` of the whole table.

`EXPLAIN ANALYZE` **runs** the query, measures every node, and throws the result rows away. For a `SELECT` that's harmless. For a write, it does the write:

```sql
SELECT count(*) FROM lab.opt_orders WHERE status = 'cancelled';

BEGIN;
EXPLAIN (ANALYZE)
DELETE FROM lab.opt_orders WHERE status = 'cancelled';
SELECT count(*) FROM lab.opt_orders WHERE status = 'cancelled';
ROLLBACK;

SELECT count(*) FROM lab.opt_orders WHERE status = 'cancelled';
```

```
 count
-------
  7500

 Delete on opt_orders  (cost=0.00..3250.00 rows=0 width=0) (actual time=22.035..22.036 rows=0.00 loops=1)
   Buffers: shared hit=8875 dirtied=1375
   ->  Seq Scan on opt_orders  (cost=0.00..3250.00 rows=7660 width=6) (actual time=0.011..10.195 rows=7500.00 loops=1)
         Filter: (status = 'cancelled'::text)
         Rows Removed by Filter: 142500
         Buffers: shared hit=1375
 Planning Time: 0.044 ms
 Execution Time: 22.326 ms

 count
-------
     0

 count
-------
  7500
```

Inside the transaction the 7,500 orders were really gone; the `ROLLBACK` brought them back. **Every `EXPLAIN ANALYZE` of an `INSERT`, `UPDATE`, `DELETE` or `MERGE` goes between `BEGIN` and `ROLLBACK`.** The same goes for a `SELECT` that calls a function with side effects (`nextval()`, a function that writes): `EXPLAIN ANALYZE` calls it.

### 2.2 `BUFFERS` is on by default in PostgreSQL 18

```sql
EXPLAIN (ANALYZE)
SELECT c.city, count(o.id) AS orders, sum(o.total_amount) AS revenue
FROM   lab.opt_customers c
JOIN   lab.opt_orders o ON o.customer_id = c.id
WHERE  c.tier = 'vip' AND o.status <> 'cancelled'
GROUP  BY c.city
ORDER  BY revenue DESC;
```

```
 Sort  (cost=3954.17..3954.19 rows=5 width=48) (actual time=28.595..28.598 rows=5.00 loops=1)
   Sort Key: (sum(o.total_amount)) DESC
   Sort Method: quicksort  Memory: 25kB
   Buffers: shared hit=1461
   ->  HashAggregate  (cost=3954.05..3954.12 rows=5 width=48) (actual time=28.581..28.585 rows=5.00 loops=1)
         Group Key: c.city
         Batches: 1  Memory Usage: 32kB
         Buffers: shared hit=1461
         ->  Hash Join  (cost=223.50..3847.30 rows=14234 width=22) (actual time=0.834..25.543 rows=13500.00 loops=1)
               Hash Cond: (o.customer_id = c.id)
               Buffers: shared hit=1461
               ->  Seq Scan on opt_orders o  (cost=0.00..3250.00 rows=142340 width=22) (actual time=0.007..12.964 rows=142500.00 loops=1)
                     Filter: (status <> 'cancelled'::text)
                     Rows Removed by Filter: 7500
                     Buffers: shared hit=1375
               ->  Hash  (cost=211.00..211.00 rows=1000 width=16) (actual time=0.821..0.822 rows=1000.00 loops=1)
                     Buckets: 1024  Batches: 1  Memory Usage: 58kB
                     Buffers: shared hit=86
                     ->  Seq Scan on opt_customers c  (cost=0.00..211.00 rows=1000 width=16) (actual time=0.006..0.678 rows=1000.00 loops=1)
                           Filter: (tier = 'vip'::text)
                           Rows Removed by Filter: 9000
                           Buffers: shared hit=86
 Planning:
   Buffers: shared hit=12
 Planning Time: 0.202 ms
 Execution Time: 28.643 ms
```

Two things are new in PostgreSQL 18, and older blog posts won't show them:

- **`Buffers:` lines appear without asking.** Before 18 you had to write `EXPLAIN (ANALYZE, BUFFERS)`; that still works and means the same. `EXPLAIN (ANALYZE, BUFFERS OFF)` hides them.
- **Actual rows have two decimals** (`rows=5.00`). Actual rows are an average per loop (section 6), and an average needn't be whole. The estimates (`rows=14234`) stay integers.

### 2.3 Measuring has a price

The same report, five runs each way (median shown):

| How it was run | Time |
|---|---:|
| The query itself (`\timing`, result sent to `/dev/null`) | 20.5 ms |
| `EXPLAIN (ANALYZE)` | 29.6 ms |
| `EXPLAIN (ANALYZE, TIMING OFF)` | 23.7 ms |

`EXPLAIN ANALYZE` reads the clock at least twice for every row passing through every node, and that took 9 ms here, about 45 %. The **shape** of the time (which node is slow) stays right, but the absolute numbers are inflated, most for nodes that handle many cheap rows. `TIMING OFF` keeps the row counts and buffers and drops the per-node times:

```
 Sort  (cost=3954.17..3954.19 rows=5 width=48) (actual rows=5.00 loops=1)
   ...
         ->  Hash Join  (cost=223.50..3847.30 rows=14234 width=22) (actual rows=13500.00 loops=1)
```

Use it when you only need "how many rows really came out?", or when the per-row clock overhead is large.

It can also be the other way round: `EXPLAIN ANALYZE` discards the result, so the time it takes to format rows and send them to the client isn't in `Execution Time`. Section 10 measures that.

---

## 3. Reading the plan

A plan is a tree. Each line starting with `->` is a **node**, an operation that produces rows; its children are the lines indented below it, and it consumes their rows. The top line is the root, which produces the query's result.

Read it **from the innermost nodes out**. In the VIP plan of section 2.2:

```
Sort                                         5. sort the 5 cities by revenue
└─ HashAggregate                             4. one row per city: count and sum
   └─ Hash Join                              3. match each order with a VIP customer
      ├─ Seq Scan on opt_orders o            2. read all orders, drop cancelled ones
      └─ Hash                                1b. build a hash table of the VIPs, keyed by id
         └─ Seq Scan on opt_customers c      1a. read all customers, keep VIPs
```

1. **`Seq Scan on opt_customers`** reads the whole table (86 pages, `shared hit=86`), keeps the 1,000 VIPs and drops 9,000 (`Rows Removed by Filter`). **`Hash`** puts those 1,000 into a hash table in memory (58 kB).
2. **`Seq Scan on opt_orders`** reads all 1,375 pages and passes 142,500 non-cancelled orders up.
3. **`Hash Join`** looks up each order's `customer_id` in the hash table. 13,500 orders belong to a VIP.
4. **`HashAggregate`** groups those into 5 rows, one per city.
5. **`Sort`** orders the 5 rows by revenue.

The `Hash` side is built first, entirely, before the join reads a single order. That's why `Hash` is listed second but runs first: for a `Hash Join`, the second child is the one hashed.

Under each node, the extra lines tell you *how* it worked: `Filter` and `Rows Removed by Filter`, `Hash Cond`, `Sort Method`, `Batches` and `Memory Usage`. They matter as much as the numbers on the node line.

---

## 4. The numbers on a node

```
Hash Join  (cost=223.50..3847.30 rows=14234 width=22) (actual time=0.834..25.543 rows=13500.00 loops=1)
           └──────────── estimates ────────────────┘ └──────────────── measured ──────────────────────┘
```

| Field | Meaning |
|---|---|
| `cost=223.50..3847.30` | **Startup cost** (before the first row) `..` **total cost** (all rows), in the planner's own units |
| `rows=14234` | Estimated rows this node will output |
| `width=22` | Estimated average size of an output row, in bytes |
| `actual time=0.834..25.543` | Milliseconds until the first row, and until the last, **including the children** |
| `rows=13500.00` | Rows actually output, **per loop** |
| `loops=1` | How many times the node was executed |

### 4.1 Cost is a unit, not a time

The planner compares plans by **cost**, an arbitrary unit where reading one page sequentially costs 1.0. The settings behind it:

| Setting | Default | Charged for |
|---|---:|---|
| `seq_page_cost` | 1.0 | Each page read in sequence |
| `random_page_cost` | 4.0 | Each page read at a random place (index lookups) |
| `cpu_tuple_cost` | 0.01 | Each row processed |
| `cpu_operator_cost` | 0.0025 | Each operator or function call, such as the `<>` in a filter |

The `Seq Scan on opt_orders` costs 3,250. Recompute it from section 0's sizes:

```
1,375 pages   × 1.0     = 1,375    (read every page)
150,000 rows  × 0.01    = 1,500    (look at every row)
150,000 rows  × 0.0025  =   375    (evaluate status <> 'cancelled' once per row)
                          -----
                          3,250
```

And `opt_customers`: 86 + 100 + 25 = **211**. The costs above a scan add the work of that node: hashing, comparing, aggregating. Cost doesn't convert to milliseconds; it's only meaningful **compared with other plans for the same query**, which is what the planner does with it. Section 8.2 shows what happens when the units don't match the machine.

### 4.2 Estimated vs actual rows

The most useful comparison in any plan: **`rows=14234` estimated, `13500.00` actual.** Close enough: the planner multiplied "10 % of customers are VIP" by "95 % of orders aren't cancelled" and by the join, assuming the two facts are independent. In this data they're not quite (VIPs' orders happen to be cancelled 10 % of the time, not 5 %), hence the 5 % error. When estimate and actual differ by **10× or more**, the planner chose its strategy for a different query than the one that ran. Section 8 shows such a case, and Lesson 10.3 how to fix it.

### 4.3 Inclusive time, and finding the slow node

`actual time` **includes the children**: the `Hash Join` finished at 25.543 ms, but 12.964 ms of that was its `Seq Scan` child producing orders and 0.822 ms its `Hash` child. The time spent in the join itself (its **exclusive** time):

```
25.543 − 12.964 − 0.822 = 11.76 ms
```

Do that for every node and you know where the time went:

| Node | Inclusive | Exclusive |
|---|---:|---:|
| Seq Scan on opt_orders | 12.96 ms | 12.96 ms |
| Hash Join | 25.54 ms | **11.76 ms** |
| HashAggregate | 28.58 ms | 3.04 ms |
| Seq Scan on opt_customers + Hash | 0.82 ms | 0.82 ms |
| Sort | 28.60 ms | 0.01 ms |

Reading the orders and matching them is 86 % of the report. Any improvement has to make those two cheaper, for example by not reading all 142,500 orders when only 13,500 matter. An index on `city` would have touched neither.

(The subtraction works for nodes that run their children once and in sequence. With `loops` greater than 1, multiply first, section 6. With parallel workers, times overlap, so it's an approximation.)

---

## 5. Startup cost and `LIMIT`

The first number of `cost` and of `actual time` is about the **first** row. It matters when you don't want all rows. Three `LIMIT 10` queries:

```sql
EXPLAIN (ANALYZE) SELECT id, customer_id, total_amount FROM lab.opt_orders ORDER BY id LIMIT 10;
```

```
 Limit  (cost=0.42..0.77 rows=10 width=22) (actual time=1.024..1.027 rows=10.00 loops=1)
   Buffers: shared hit=1 read=3
   ->  Index Scan using opt_orders_pkey on opt_orders  (cost=0.42..5284.42 rows=150000 width=22) (actual time=1.023..1.025 rows=10.00 loops=1)
         Index Searches: 1
         Buffers: shared hit=1 read=3
 Execution Time: 1.047 ms
```

The primary key index already has the rows in `id` order. Its total cost is 5,284 for all 150,000 rows, but its startup cost is 0.42, and `Limit` stops it after 10: `Limit` costs 0.42 plus 10/150,000 of the rest, **0.77**. It touched 4 pages.

```sql
EXPLAIN (ANALYZE) SELECT id, customer_id, total_amount FROM lab.opt_orders ORDER BY total_amount DESC LIMIT 10;
```

```
 Limit  (cost=5164.09..5165.23 rows=10 width=22) (actual time=17.875..19.700 rows=10.00 loops=1)
   Buffers: shared hit=1412
   ->  Gather Merge  (cost=5164.09..22259.68 rows=150000 width=22) (actual time=17.874..19.697 rows=10.00 loops=1)
         Workers Planned: 1
         Workers Launched: 1
         ->  Sort  (cost=4164.08..4384.67 rows=88235 width=22) (actual time=16.185..16.186 rows=10.00 loops=2)
               Sort Key: total_amount DESC
               Sort Method: top-N heapsort  Memory: 26kB
               Worker 0:  Sort Method: top-N heapsort  Memory: 26kB
               ->  Parallel Seq Scan on opt_orders  (cost=0.00..2257.35 rows=88235 width=22) (actual time=0.006..6.409 rows=75000.00 loops=2)
                     Buffers: shared hit=1375
 Execution Time: 19.724 ms
```

No index on `total_amount`, so every row must be read before the first one is known: the `Sort`'s startup cost (4,164) is almost its total. `LIMIT` doesn't help much, except that the sort only keeps the best 10 (`top-N heapsort`, 26 kB). `Gather Merge` and the `loops=2` are a parallel plan, section 6.2.

```sql
EXPLAIN (ANALYZE) SELECT id, customer_id, total_amount FROM lab.opt_orders WHERE status = 'cancelled' LIMIT 10;
```

```
 Limit  (cost=0.00..4.24 rows=10 width=22) (actual time=0.015..0.024 rows=10.00 loops=1)
   Buffers: shared hit=3
   ->  Seq Scan on opt_orders  (cost=0.00..3250.00 rows=7660 width=22) (actual time=0.014..0.022 rows=10.00 loops=1)
         Filter: (status = 'cancelled'::text)
         Rows Removed by Filter: 189
         Buffers: shared hit=3
 Execution Time: 0.035 ms
```

A `Seq Scan` with a filter has startup cost 0 and can stop early. Cancelled orders are spread evenly, so ten of them were found after 199 rows and 3 pages. If they had all been at the end of the table, the same plan would have read all 1,375 pages: the planner's `LIMIT` cost assumes matching rows are spread evenly, and it's wrong when they aren't.

---

## 6. `loops`: per-loop averages

### 6.1 In a Nested Loop

```sql
EXPLAIN (ANALYZE)
SELECT c.full_name, o.id, o.total_amount
FROM   lab.opt_customers c
JOIN   lab.opt_orders o ON o.customer_id = c.id
WHERE  c.id <= 50;
```

```
 Nested Loop  (cost=4.22..2454.44 rows=750 width=27) (actual time=0.035..0.535 rows=750.00 loops=1)
   Buffers: shared hit=853
   ->  Index Scan using opt_customers_pkey on opt_customers c  (cost=0.29..9.16 rows=50 width=21) (actual time=0.006..0.012 rows=50.00 loops=1)
         Index Cond: (id <= 50)
         Index Searches: 1
         Buffers: shared hit=3
   ->  Bitmap Heap Scan on opt_orders o  (cost=3.93..48.76 rows=15 width=22) (actual time=0.003..0.008 rows=15.00 loops=50)
         Recheck Cond: (c.id = customer_id)
         Heap Blocks: exact=750
         Buffers: shared hit=850
         ->  Bitmap Index Scan on opt_orders_cust_idx  (cost=0.00..3.93 rows=15 width=0) (actual time=0.002..0.002 rows=15.00 loops=50)
               Index Cond: (customer_id = c.id)
               Index Searches: 50
               Buffers: shared hit=100
 Execution Time: 0.591 ms
```

A Nested Loop runs its inner side **once per outer row**: 50 customers, `loops=50`. On a node with `loops` greater than 1:

| Number | Per loop or total? | Here |
|---|---|---|
| `actual time`, `rows` | **Per loop** (average) | 0.008 ms and 15 rows, **each** |
| `cost`, estimated `rows` | Per loop | 48.76 and 15, each |
| `Buffers`, `Heap Blocks`, `Index Searches`, `Rows Removed` | **Total** of all loops | 850 buffers, 750 blocks, 50 searches |

So the inner scan returned 15 × 50 = **750 rows** and spent about 0.008 × 50 = **0.40 ms**. Here that's small. In a production plan, this line:

```
->  Index Scan using products_pkey on products  (cost=0.29..8.30 rows=1 width=40) (actual time=0.040..0.045 rows=1.00 loops=80000)
```

looks like 0.045 ms, and is **3.6 seconds** (0.045 × 80,000). The most expensive node in a plan often has the smallest-looking time, multiplied by a big `loops`.

### 6.2 In a parallel plan

A count of the orders placed in March, written with `date_trunc`:

```sql
EXPLAIN (ANALYZE)
SELECT count(*) FROM lab.opt_orders
WHERE  date_trunc('month', placed_at AT TIME ZONE 'UTC') = '2026-03-01';
```

```
 Finalize Aggregate  (cost=3920.44..3920.45 rows=1 width=8) (actual time=14.550..16.212 rows=1.00 loops=1)
   Buffers: shared hit=1375
   ->  Gather  (cost=3920.22..3920.43 rows=2 width=8) (actual time=14.439..16.206 rows=2.00 loops=1)
         Workers Planned: 1
         Workers Launched: 1
         Buffers: shared hit=1375
         ->  Partial Aggregate  (cost=2920.22..2920.23 rows=1 width=8) (actual time=12.941..12.942 rows=1.00 loops=2)
               Buffers: shared hit=1375
               ->  Parallel Seq Scan on opt_orders  (cost=0.00..2919.12 rows=441 width=0) (actual time=3.439..12.414 rows=11160.00 loops=2)
                     Filter: (date_trunc('month'::text, (placed_at AT TIME ZONE 'UTC'::text)) = '2026-03-01 00:00:00'::timestamp without time zone)
                     Rows Removed by Filter: 63840
                     Buffers: shared hit=1375
 Execution Time: 16.236 ms
```

**`Gather`** starts parallel workers (here 1, plus the main process, the *leader*, which works too). Everything below it runs in each process: `loops=2` means two processes, and `rows=11160.00` is the average per process, so the scan returned **22,320** rows in total. The estimate is per process too: `rows=441` is the planner's 750 divided by 1.7 (one worker, plus the share of the work it expects from the leader). Each process counted its share (`Partial Aggregate`), and the leader added the two counts (`Finalize Aggregate`). The times of parallel processes overlap, so don't multiply them by `loops`.

The planner considers a parallel scan for tables bigger than `min_parallel_table_scan_size` (8 MB, 1,024 pages); `opt_orders` just passes. That 750-vs-22,320 estimate is the subject of section 8.

---

## 7. `BUFFERS`

PostgreSQL reads and writes data in 8 kB pages, through a shared cache, `shared_buffers` (128 MB by default). `Buffers:` counts the pages each node asked for:

| Counter | Meaning |
|---|---|
| `shared hit` | Found in `shared_buffers`: no I/O at all |
| `shared read` | Not in `shared_buffers`: requested from the operating system, which may have it in its own cache, or go to the disk |
| `shared dirtied` | Pages this query modified (a write, or hint bits, below) |
| `shared written` | Pages this query had to write out itself to make room |
| `temp read` / `temp written` | Temporary files: an operation that didn't fit in `work_mem` (section 9) |

Like `actual time`, a node's buffers **include its children's**.

### 7.1 A cold run

After a restart of the container, `shared_buffers` is empty. The same VIP report, as `postgres` with `track_io_timing` on (a superuser-only setting; Lesson 15.1 turns it on for the whole server):

```sql
SET track_io_timing = on;
EXPLAIN (ANALYZE) SELECT c.city, ...;   -- the VIP report
```

```
 Sort  (cost=3954.17..3954.19 rows=5 width=48) (actual time=29.815..29.818 rows=5.00 loops=1)
   ...
   Buffers: shared hit=4 read=1460 dirtied=15
   I/O Timings: shared read=0.527
   ...
               ->  Seq Scan on opt_orders o  (...) (actual time=0.091..13.726 rows=142500.00 loops=1)
                     Buffers: shared hit=1 read=1374 dirtied=15
                     I/O Timings: shared read=0.214
               ->  Hash  (...)
                     Buffers: shared read=86
                     I/O Timings: shared read=0.312
 Planning:
   Buffers: shared hit=226 read=43 dirtied=1
   I/O Timings: shared read=2.318
 Planning Time: 3.014 ms
 Execution Time: 29.935 ms
```

Almost every page was a `read`, and yet reading 1,460 pages took **0.53 ms**, 0.4 µs a page. That's not a disk: the pages came from the operating system's file cache, which still had them from before the restart. `shared read` means "not in PostgreSQL's cache", not "from disk". Only `I/O Timings` tells you whether the reads were actually slow. On a real cold disk, the same reads would take milliseconds, and the query would be dominated by them.

The second run shows `shared hit=1461` and no reads: everything stayed in `shared_buffers`. When comparing two versions of a query, run each a few times and compare warm runs, or you're comparing caches, not queries.

`dirtied=15` on a `SELECT`: the first query to read rows after they were written sets **hint bits** in the page (a note that the inserting transaction committed, Lesson 11.1), so later readers don't have to look it up. That modifies the page, and it will be written to disk later. A `SELECT` that writes is normal right after a bulk load.

The `Planning:` section has buffers too: the planner reads the system catalogs and statistics. 3 ms of planning on a cold cache, 0.2 ms warm.

### 7.2 Buffers count accesses, not pages

With a smaller `work_mem` (section 9 explains why it changes the plan), a per-customer, per-day revenue query read the orders through an index:

```
 GroupAggregate  (cost=1.46..17134.48 rows=150000 width=44) (actual time=0.137..156.353 rows=150000.00 loops=1)
   Group Key: customer_id, ((placed_at)::date)
   Buffers: shared hit=150009 read=157
   ->  Incremental Sort  (...)
         ->  Index Scan using opt_orders_cust_idx on opt_orders  (...) (actual time=0.013..58.292 rows=150000.00 loops=1)
               Index Searches: 1
               Buffers: shared hit=150003 read=157
```

**150,160 buffer accesses for a table of 1,375 pages.** Walking the index in `customer_id` order visits the orders in an order that has nothing to do with where they're stored: each of the 150,000 rows is on a different page than the previous one, so each is a separate access, and every page is accessed about 109 times. The same query with a `Seq Scan` touched 1,375 buffers. When `Buffers` is much larger than the table, the plan is jumping around it. Lesson 10.2 covers when that's still the right choice.

---

## 8. When the plan is wrong

There are two different ways for the planner to choose badly, and the plan tells you which one you have.

### 8.1 A bad estimate

Section 6.2's March count: estimated **750** rows, found **22,320**, 30 times more. The planner has statistics on `placed_at` (Lesson 10.3), but not on `date_trunc('month', placed_at AT TIME ZONE 'UTC')`, an expression it can't look into. For "expression = constant" it falls back to a default guess of 0.5 % of the rows: 150,000 × 0.005 = **750**. The same question as a range on the column itself:

```sql
EXPLAIN (ANALYZE)
SELECT count(*) FROM lab.opt_orders
WHERE  placed_at >= '2026-03-01 00:00+00' AND placed_at < '2026-04-01 00:00+00';
```

```
 Aggregate  (cost=3681.69..3681.70 rows=1 width=8) (actual time=9.394..9.395 rows=1.00 loops=1)
   Buffers: shared hit=1375
   ->  Seq Scan on opt_orders  (cost=0.00..3625.00 rows=22675 width=0) (actual time=1.969..8.375 rows=22320.00 loops=1)
         Filter: ((placed_at >= '2026-03-01 00:00:00+00'::timestamp with time zone) AND (placed_at < '2026-04-01 00:00:00+00'::timestamp with time zone))
         Rows Removed by Filter: 127680
 Execution Time: 9.421 ms
```

22,675 estimated, 22,320 found. Here the bad estimate did no harm, because both plans scan the table anyway. Inside a bigger query, a node that expects 750 rows and gets 22,320 makes the planner choose a Nested Loop that runs 22,320 times where it planned for 750, or a hash table sized 30 times too small. **Look for the lowest node where estimated and actual rows part ways**: everything above it was planned on wrong numbers. Lesson 10.3 covers the fixes: rewriting the condition (as here), extended statistics, expression indexes.

### 8.2 Right estimates, wrong costs

The `c.id <= 50` join of section 6.1 used a Nested Loop. With `c.id <= 100`:

```sql
EXPLAIN (ANALYZE)
SELECT c.full_name, o.id, o.total_amount
FROM   lab.opt_customers c
JOIN   lab.opt_orders o ON o.customer_id = c.id
WHERE  c.id <= 100;
```

```
 Hash Join  (cost=11.29..3280.20 rows=1500 width=27) (actual time=0.069..18.339 rows=1500.00 loops=1)
   Hash Cond: (o.customer_id = c.id)
   Buffers: shared hit=1378
   ->  Seq Scan on opt_orders o  (cost=0.00..2875.00 rows=150000 width=22) (actual time=0.009..7.292 rows=150000.00 loops=1)
         Buffers: shared hit=1375
   ->  Hash  (cost=10.04..10.04 rows=100 width=21) (actual time=0.045..0.047 rows=100.00 loops=1)
         Buckets: 1024  Batches: 1  Memory Usage: 14kB
         ->  Index Scan using opt_customers_pkey on opt_customers c  (cost=0.29..10.04 rows=100 width=21) (actual time=0.011..0.024 rows=100.00 loops=1)
               Index Cond: (id <= 100)
 Execution Time: 18.450 ms
```

Every estimate is exact (100 customers, 1,500 orders), and the planner switched to reading all 150,000 orders to find 1,500. To see what it rejected, switch hash and merge joins off for one transaction:

```sql
BEGIN;
SET LOCAL enable_hashjoin = off;
SET LOCAL enable_mergejoin = off;
EXPLAIN (ANALYZE) SELECT ...;   -- same query
ROLLBACK;
```

```
 Nested Loop  (cost=3.78..4137.07 rows=1500 width=27) (actual time=0.037..1.102 rows=1500.00 loops=1)
   Buffers: shared hit=1705
   ->  Index Scan using opt_customers_pkey on opt_customers c  (...) (actual time=0.010..0.025 rows=100.00 loops=1)
   ->  Bitmap Heap Scan on opt_orders o  (cost=3.49..41.12 rows=15 width=22) (actual time=0.003..0.008 rows=15.00 loops=100)
         Recheck Cond: (c.id = customer_id)
         Heap Blocks: exact=1502
         Buffers: shared hit=1702
 ...
 Execution Time: 1.170 ms
```

| Plan | Cost | Time |
|---|---:|---:|
| Hash Join (chosen) | 3,280 | 18.5 ms |
| Nested Loop (rejected) | 4,137 | **1.1 ms** |

The planner picked the plan that's **16 times slower**, with perfect row estimates. The rows weren't the problem; the cost units were. The Nested Loop visits 1,502 heap pages at scattered places, and with `random_page_cost = 4.0` each one is charged as 4 sequential pages, as if they came from a spinning disk. Here they all came from memory. Lesson 10.3 sets `random_page_cost` to match SSDs and caches, and this plan flips.

The `enable_*` settings are for **diagnosis only**: they tell you what the alternative would cost and take. Never leave them off in an application; they apply to every query in the session, including the ones the default plan suits.

So: **when estimated and actual rows agree and the plan is still slow, look at the costs; when they disagree, look at the estimates.**

---

## 9. Spills and `work_mem`

Sorts, hash tables and hash aggregates get `work_mem` of memory each (4 MB by default). If the data doesn't fit, they write the overflow to **temporary files** and read it back: a **spill**.

### 9.1 A sort that spilled, and didn't care

Sorting all orders, with three `work_mem` values (parallelism off for comparable plans):

```sql
SET max_parallel_workers_per_gather = 0;
BEGIN;
SET LOCAL work_mem = '1MB';
EXPLAIN (ANALYZE)
SELECT id, customer_id, total_amount, placed_at FROM lab.opt_orders ORDER BY total_amount DESC, placed_at DESC;
```

```
 Sort  (cost=22952.95..23327.95 rows=150000 width=30) (actual time=170.495..188.108 rows=150000.00 loops=1)
   Sort Key: total_amount DESC, placed_at DESC
   Sort Method: external merge  Disk: 6200kB
   Buffers: shared hit=1381, temp read=1546 written=1556
   ->  Seq Scan on opt_orders  (cost=0.00..2875.00 rows=150000 width=30) (actual time=0.008..11.447 rows=150000.00 loops=1)
 Execution Time: 193.811 ms
```

`external merge  Disk: 6200kB` and `temp written=1556` are the signs of a spill: the sort wrote 6 MB of sorted runs to a temporary file and merged them. With `work_mem = '32MB'`:

```
 Sort  (cost=15770.95..16145.95 rows=150000 width=30) (actual time=191.581..202.890 rows=150000.00 loops=1)
   Sort Key: total_amount DESC, placed_at DESC
   Sort Method: quicksort  Memory: 13176kB
   Buffers: shared hit=1375
```

In memory, no temp buffers. And no faster. Three runs each, `TIMING OFF`:

| `work_mem` | Sort method | Time |
|---|---|---:|
| 1 MB | `external merge  Disk: 6200kB` | 181 ms |
| 4 MB (default) | `external merge  Disk: 6184kB` | 195 ms |
| 32 MB | `quicksort  Memory: 13176kB` | 195 ms |

The 6 MB of temporary files never reached the disk: the operating system kept them in its cache, and writing and reading them cost less than the sorting itself (comparing 150,000 `numeric` pairs). A spill is a reason to look, not a verdict. It's expensive when the temp files are large compared with the OS cache, or the disk is slow; Lesson 15.1 measures a 160 MB one.

### 9.2 A hash join in batches

```sql
SET LOCAL work_mem = '64kB';
EXPLAIN (ANALYZE)
SELECT c.city, sum(o.total_amount)
FROM   lab.opt_customers c JOIN lab.opt_orders o ON o.customer_id = c.id
GROUP  BY c.city;
```

```
 HashAggregate  (cost=5893.92..5893.98 rows=5 width=40) (actual time=85.832..85.837 rows=5.00 loops=1)
   Group Key: c.city
   Batches: 1  Memory Usage: 32kB
   Buffers: shared hit=1461, temp read=627 written=627
   ->  Hash Join  (cost=360.00..5143.92 rows=150000 width=14) (actual time=2.752..56.742 rows=150000.00 loops=1)
         Hash Cond: (o.customer_id = c.id)
         Buffers: shared hit=1461, temp read=627 written=627
         ->  Seq Scan on opt_orders o  (...) (actual time=0.009..10.508 rows=150000.00 loops=1)
         ->  Hash  (cost=186.00..186.00 rows=10000 width=16) (actual time=2.589..2.590 rows=10000.00 loops=1)
               Buckets: 4096  Batches: 8  Memory Usage: 94kB
               Buffers: shared hit=86, temp written=38
 Execution Time: 85.905 ms
```

With the default 4 MB:

```
         ->  Hash  (cost=186.00..186.00 rows=10000 width=16) (actual time=2.156..2.157 rows=10000.00 loops=1)
               Buckets: 16384  Batches: 1  Memory Usage: 628kB
 Execution Time: 62.597 ms
```

The hash of 10,000 customers needs 628 kB. In 64 kB it was split into **`Batches: 8`**: one batch kept in memory, seven written to temp files, and the orders split the same way, so each order whose customer was in a written-out batch was also written out and read back. 627 temp pages each way, and **37 % slower**. `Batches: 1` on every `Hash` node is what you want to see.

### 9.3 `work_mem` changes the plan

The planner knows `work_mem` and plans around it. A per-customer, per-day revenue query:

```sql
SELECT customer_id, placed_at::date AS day, sum(total_amount)
FROM   lab.opt_orders
GROUP  BY 1, 2;
```

| `work_mem` | Plan | Memory | Buffers | Time |
|---|---|---:|---:|---:|
| 4 MB (default) | Index Scan → Incremental Sort → GroupAggregate | 26 kB | 150,160 | 142 ms |
| 64 MB | Seq Scan → HashAggregate | **61,457 kB** | 1,375 | 153 ms |

With 4 MB, a hash table of 150,000 groups wouldn't fit, so the planner chose to read the orders already sorted by `customer_id` through the index (section 7.2's 150,160 buffers) and sort each customer's few rows. With 64 MB, it hashed everything in one go, and used **61 MB** for one node of one query. Both were about as fast.

That last number is why `work_mem` stays small globally: it's a limit **per sort or hash node, per query**, not per connection or per server. A query with three hash nodes, run by 50 connections at once, can use 150 times `work_mem`. Raise it for one heavy report with `SET LOCAL work_mem` inside its transaction, as above, and check the plan and the time both before and after. Lesson 15.1 sizes it for a whole server.

---

## 10. The other `EXPLAIN` options

```sql
EXPLAIN (ANALYZE, SETTINGS, SERIALIZE) ...
```

Options can be combined in any order. The useful ones:

**`SETTINGS`** lists the planner settings that differ from the defaults, so a plan pasted into a ticket shows the conditions it was made under:

```
 Settings: work_mem = '32MB', random_page_cost = '1.1'
```

**`SERIALIZE`** (PostgreSQL 17+) also converts the result rows to the format the client would receive, and reports the cost. The 150,000-row sort of section 9.1:

```
 Planning Time: 0.254 ms
 Serialization: time=43.184 ms  output=8020kB  format=text
 Execution Time: 278.309 ms
```

8 MB of text to send, and 43 ms to produce it, none of which a plain `EXPLAIN ANALYZE` shows. That's part of why the plain query took 235 ms in `psql`, more than `EXPLAIN ANALYZE`'s 195 ms. And the network transfer itself isn't in any `EXPLAIN`.

**`VERBOSE`** adds each node's output columns and schema-qualified names:

```
   ->  Hash Join
         Output: c.city, o.id
         Inner Unique: true
         Hash Cond: (o.customer_id = c.id)
         ->  Seq Scan on lab.opt_orders o
               Output: o.id, o.customer_id, o.status, o.total_amount, o.placed_at
```

`Inner Unique: true`: the planner knows each order matches at most one customer (the primary key), so the join can stop at the first match.

**`WAL`** reports the write-ahead log a write produced (in `BEGIN … ROLLBACK`, of course):

```sql
BEGIN;
EXPLAIN (ANALYZE, WAL, COSTS OFF)
UPDATE lab.opt_orders SET status = 'paid' WHERE customer_id = 42;
ROLLBACK;
```

```
 Update on opt_orders (actual time=5.071..5.072 rows=0.00 loops=1)
   Buffers: shared hit=172 read=17 dirtied=16
   WAL: records=60 fpi=16 bytes=122772
```

15 rows updated: 60 WAL records, 16 full-page images (`fpi`: the first change to a page after a checkpoint logs the whole 8 kB page, Lesson 11.7), 120 kB. Useful when a bulk job fills the disk with WAL.

**`MEMORY`** (17+) shows how much memory planning used (`Memory: used=13kB  allocated=16kB`). Only interesting for huge queries or many partitions.

**`GENERIC_PLAN`** (16+) plans a query with `$1` placeholders, as it appears in the server log or `pg_stat_statements` (Lesson 10.5), without values:

```sql
EXPLAIN (GENERIC_PLAN)
SELECT * FROM lab.opt_orders WHERE customer_id = $1;
```

```
 Bitmap Heap Scan on opt_orders  (cost=4.41..59.90 rows=15 width=39)
   Recheck Cond: (customer_id = $1)
   ->  Bitmap Index Scan on opt_orders_cust_idx  (cost=0.00..4.41 rows=15 width=0)
         Index Cond: (customer_id = $1)
```

It can't be combined with `ANALYZE`, since there's nothing to run it with. It's the plan a prepared statement gets once PostgreSQL switches to a generic plan.

**`COSTS OFF`**, **`TIMING OFF`**, **`SUMMARY OFF`** remove parts of the output: useful for comparing plan shapes, as in section 1.

**`FORMAT JSON`** (or `YAML`, `XML`) gives the same information as a document for tools:

```
     "Plan": {
       "Node Type": "Aggregate",
       "Actual Rows": 1.00,
       "Actual Loops": 1,
       "Shared Hit Blocks": 86,
       ...
```

Visualizers such as explain.dalibo.com and explain.depesz.com take text or JSON plans and highlight the slowest nodes, which helps with plans of a hundred lines. They're public websites: a plan contains table names, column names and the constants of the query (customer emails, ids), so check your company's rules before pasting a production plan into one. Both can be self-hosted.

---

## 11. Plans from production

`EXPLAIN ANALYZE` needs you to know which query is slow and to run it again, with the same data and parameters. Two tools find them without you:

- **`pg_stat_statements`** (Lesson 10.5) collects every query's total time, calls and buffers, so you know which ones to look at.
- **`auto_explain`** (Lesson 15.3) logs the `EXPLAIN ANALYZE` output of every query slower than a threshold, as it ran, with the real parameters and cache state.

Then reproduce the plan with `EXPLAIN (ANALYZE, SETTINGS)` on a copy of production data, never on a laptop with 12 rows: the planner chooses differently for different table sizes, as section 8.2 showed at 50 vs 100 customers.

---

## 12. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| `EXPLAIN ANALYZE` on a write outside a transaction | The rows are really changed (7,500 orders deleted) | `BEGIN; EXPLAIN (ANALYZE) …; ROLLBACK;` |
| Adding an index before reading the plan | The index isn't used, every write pays for it | Read the plan; index what it scans |
| Reading `cost` as milliseconds | Wrong conclusions about time | Cost only compares plans; time is `actual time` |
| Taking `actual time` of a node as its own | The slow node looks like its parent | Subtract the children's times (exclusive time) |
| Ignoring `loops` | 0.045 ms that's really 3.6 s | Multiply time and rows by `loops`; buffers are already totals |
| Reading per-process numbers of a parallel plan as totals | Row counts look 2–3× too small | Multiply `rows` by `loops` under `Gather` |
| Taking `shared read` as disk I/O | "We're I/O bound" when reads came from the OS cache | `track_io_timing` / `I/O Timings` |
| Comparing a cold run with a warm one | A "200× faster" rewrite that only hit the cache | Run each version several times, compare warm runs |
| Only looking at the slowest node | Missing the estimate error further down that caused it | Find the lowest node where estimated and actual rows differ |
| Leaving `enable_hashjoin = off` (etc.) in the app | Other queries get worse plans | Use `enable_*` only to diagnose, in `SET LOCAL` |
| Treating every spill as the problem | Raising `work_mem` for no gain (9.1) | Measure with and without; watch `Batches` on hashes |
| Raising `work_mem` globally | Out-of-memory under concurrency (61 MB per node) | `SET LOCAL work_mem` for the one query |
| Trusting `Execution Time` for what the app sees | Serialization and network not included | `SERIALIZE`; measure at the client |
| Pasting production plans into public tools | Leaks table names and data values | Check rules, or self-host the visualizer |

---

## 13. Exercises

Use the lab tables from section 0. Run each `EXPLAIN (ANALYZE)` two or three times and read a warm run.

**Q1.** From the VIP plan in section 2.2, compute the exclusive time of the `HashAggregate` and of the `Hash` node (without its `Seq Scan`). Which node would you try to make cheaper first, and why not the `Sort`?

**Q2.** Before running it, predict the plan for the join with `c.id <= 100` (section 8.2) after reading only section 6.1: how many `loops` would the inner scan have? Then run it. What happened instead, and what does `Heap Blocks: exact=1502` in the rejected plan tell you about why the planner avoided it?

**Q3.** Write the March count of section 6.2 with `extract(month FROM placed_at) = 3`. Compare estimated and actual rows. Is this estimate better than `date_trunc`'s? Why doesn't the range version have the problem?

**Q4.** Find out how much WAL it would take to cancel every order of customer 7, without cancelling them. Check afterwards that they're unchanged.

**Q5.** A plan from production contains `->  Index Scan using products_pkey on products  (cost=0.29..8.30 rows=1 width=40) (actual time=0.040..0.045 rows=1.00 loops=80000)`. How long did this node take in total, and how many rows did it produce? What would you look at next?

**Q6.** In section 7.1's cold run, the orders scan shows `shared hit=1 read=1374 dirtied=15` and `I/O Timings: shared read=0.214`. Explain each number. Would you call this query I/O bound?

**Q7.** A developer says: "`EXPLAIN ANALYZE` shows 0.6 ms for the customer-orders query, but the API logs 40 ms for it." List four reasons that can be true at the same time.

**Q8.** The log contains `SELECT id, total_amount FROM lab.opt_orders WHERE customer_id = $1 AND status = $2`. Show the plan PostgreSQL would use for it as a generic plan, without inventing values.

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** `HashAggregate`: 28.585 − 25.543 = **3.04 ms**. `Hash`: 0.822 − 0.678 = **0.14 ms** (building a hash table of 1,000 rows is quick). The candidates are the `Seq Scan on opt_orders` (12.96 ms) and the `Hash Join` (11.76 ms), together 86 % of the time, and both proportional to the 142,500 orders read. The `Sort` sorts 5 rows: 0.01 ms. Make the query read fewer orders, for example by finding the VIPs' orders through an index instead of probing every order against the hash (Lesson 10.2 compares the join strategies, 10.4 rewrites queries).

**A2.** From section 6.1 you'd expect a Nested Loop with `loops=100`. Instead, the planner chose a **Hash Join** reading all 150,000 orders: 18.5 ms, while the Nested Loop it rejected takes 1.1 ms. `Heap Blocks: exact=1502` means the Nested Loop reads 1,502 heap pages at scattered places; the planner charges each `random_page_cost = 4.0`, as if from a slow disk, so the Nested Loop's estimated cost (4,137) came out higher than the Hash Join's (3,280). The estimates of rows were exact; the costs didn't match a machine where everything is in memory. Lesson 10.3 changes `random_page_cost`.

**A3.**

```sql
EXPLAIN (ANALYZE)
SELECT count(*) FROM lab.opt_orders WHERE extract(month FROM placed_at) = 3;
```

```
   ->  Seq Scan on opt_orders  (cost=0.00..3625.00 rows=750 width=0) (actual time=7.841..27.399 rows=22320.00 loops=1)
         Filter: (EXTRACT(month FROM placed_at) = '3'::numeric)
```

No better: it's an expression the planner has no statistics for, like `date_trunc`, so the estimate is the same default 0.5 % (750 rows) against 22,320 actual, and it evaluates a function for each of the 150,000 rows (28 ms here, three times the range version). (It also depends on the session's time zone: `placed_at` is a `timestamptz`.) The range version compares the column itself with two constants; PostgreSQL has a histogram of `placed_at` and estimates 22,675. Keep columns bare in `WHERE` and put the computation on the constants' side.

**A4.**

```sql
BEGIN;
EXPLAIN (ANALYZE, WAL, COSTS OFF)
UPDATE lab.opt_orders SET status = 'cancelled' WHERE customer_id = 7;
ROLLBACK;

SELECT status, count(*) FROM lab.opt_orders WHERE customer_id = 7 GROUP BY status;
```

```
 Update on opt_orders (actual time=5.191..5.192 rows=0.00 loops=1)
   Buffers: shared hit=160 read=23 dirtied=21
   WAL: records=60 fpi=21 bytes=164153
```

60 WAL records and 160 kB for 15 rows; the number of full-page images (`fpi`) depends on how many of those pages were already changed since the last checkpoint. After the `ROLLBACK`:

```
  status   | count
-----------+-------
 delivered |    15
```

Customer 7's orders all happen to be `delivered` (with this data, a customer's orders all have the same `g % 100` ending), and they still are.

**A5.** 0.045 ms × 80,000 = **3.6 s**, and 1 × 80,000 = **80,000 rows**. Next: the Nested Loop above it, and its outer side. Did the planner expect 80,000 outer rows, or far fewer? If it expected, say, 100, the estimate below is the problem (section 8.1), and with a correct estimate it would likely have hashed `products` once instead. If it expected 80,000, check whether a single join with a hash, or fetching the products in one query, is cheaper.

**A6.** `hit=1`: one page was already in `shared_buffers`. `read=1374`: the rest weren't and were requested from the operating system. `dirtied=15`: this `SELECT` set hint bits on 15 pages (section 7.1). `I/O Timings: shared read=0.214`: all 1,374 reads took 0.2 ms together, so they came from the OS cache, not the disk. Not I/O bound: 0.2 ms of a 13.7 ms scan. The time went to processing 150,000 rows.

**A7.**
1. **Network and client**: transferring and decoding the rows isn't in `EXPLAIN`.
2. **Serialization**: converting rows to text or binary (`SERIALIZE` shows it).
3. **Planning**: `Planning Time` is separate from `Execution Time`, and the app may plan every time while you ran it once.
4. **Different plan**: the app sends parameters (`$1`), and may get a generic plan (`GENERIC_PLAN`) or other parameter values than the one you tried.
5. **Cold cache** in production vs warm in your session, or **lock waits** (Lesson 11.3) that the app experienced and you didn't.
6. **Connection pool waits** in the API (Lesson 16.1).

**A8.**

```sql
EXPLAIN (GENERIC_PLAN)
SELECT id, total_amount FROM lab.opt_orders WHERE customer_id = $1 AND status = $2;
```

```
 Bitmap Heap Scan on opt_orders  (cost=4.41..59.93 rows=5 width=14)
   Recheck Cond: (customer_id = $1)
   Filter: (status = $2)
   ->  Bitmap Index Scan on opt_orders_cust_idx  (cost=0.00..4.41 rows=15 width=0)
         Index Cond: (customer_id = $1)
```

The index finds a customer's 15 orders, and the status is checked on each (`Filter`). Without values, the planner uses average selectivities: 15 rows per customer, and a third of them for "some status" (three distinct values), so `rows=5`.

</details>

---

## Summary

- **`EXPLAIN`** shows the chosen plan and its estimates without running anything. **`EXPLAIN ANALYZE`** runs the query and measures every node: put writes between `BEGIN` and `ROLLBACK`. Measuring costs time (20.5 ms became 29.6 ms); `TIMING OFF` keeps the counts.
- In PostgreSQL 18, **`BUFFERS` is shown by default** and actual rows have decimals (`rows=5.00`).
- Read plans **from the innermost nodes out**. On each node: **cost** (startup..total, in planner units: a `Seq Scan` costs pages + rows × 0.0125), estimated **rows** and **width**, **actual time** (first..last row, including children), actual rows and **loops**.
- **Exclusive time** = a node's time minus its children's. Time and rows are **per loop** (multiply by `loops`); buffers are totals. Under `Gather`, `loops` counts parallel processes.
- **Startup cost** decides whether `LIMIT` is cheap: an ordered index starts at 0.42, a sort at almost its total.
- **`Buffers`**: `hit` is PostgreSQL's cache, `read` is the OS (1,460 reads in 0.53 ms here), `dirtied` includes hint bits, `temp` is spills. Buffers count accesses: 150,160 for a 1,375-page table means the plan jumps around it.
- **Two kinds of bad plan**: estimated and actual rows differ (750 vs 22,320: fix the estimate, Lesson 10.3), or they agree and the costs are wrong (a Hash Join at 18.5 ms chosen over a 1.1 ms Nested Loop: `random_page_cost`, Lesson 10.3).
- **Spills** (`external merge Disk`, `Batches: 8`, `temp written`) are clues: the sort spill cost nothing here, the batched hash join 37 %. `work_mem` is per node and can change the plan; raise it with `SET LOCAL` for one query, never blindly for all.
- Options: `SETTINGS`, `SERIALIZE` (8 MB and 43 ms of output not in `Execution Time`), `VERBOSE`, `WAL`, `MEMORY`, `GENERIC_PLAN`, `FORMAT JSON`.

**Next:** [Lesson 10.2: Scan & Join Strategies](2_scan_and_join_strategies.md). Why PostgreSQL picks a Seq Scan, Index Scan or Bitmap Heap Scan, and a Nested Loop, Hash Join or Merge Join, and how to tell when it picked the wrong one.
