# Lesson 10.1: `EXPLAIN ANALYZE` — How to Read Query Plans

> **Level:** Advanced · **Time:** about 75 minutes · **Needs:** Section 9 (Indexing)

## What you'll learn

1. **`EXPLAIN` vs `EXPLAIN (ANALYZE, BUFFERS)`** — and the mandatory `BEGIN … ROLLBACK` safety rule for `UPDATE`/`DELETE`
2. Reading a query plan tree **bottom-up** (innermost nodes first)
3. Decoding every number on a plan node: **`cost=startup..total`**, **`rows` vs `actual rows`**, **inclusive vs exclusive time**, and the **`loops=N` multiplier trap**
4. Reading **`BUFFERS`** (`shared hit`, `shared read`, `temp read`/`temp written`)
5. Spotting **`Sort` / `Hash` disk spills** (`external merge Disk`) and fixing them with `SET LOCAL work_mem`
6. Essential `EXPLAIN` options (`SETTINGS`, `VERBOSE`, `FORMAT JSON`) and visual plan tools

> 🆕 **New section, new folder:** `level_3/10_query_optimization/`. Section 0 creates two realistic benchmark tables (`lab.opt_customers` with 10,000 rows and `lab.opt_orders` with 150,000 rows) used across Lessons 10.1–10.4.

---

## 0. Setup: the Section 10 optimization lab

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

---

## 1. The ShopNest problem

Finance says: *"Our VIP revenue-by-city report is slow."*

Beginners guess ("maybe add an index on `city`?"). Senior PostgreSQL engineers **never guess** — they run **`EXPLAIN (ANALYZE, BUFFERS)`** first to see *exactly* what PostgreSQL did, where every millisecond went, and how many 8 KB pages were touched.

---

## 2. `EXPLAIN` vs `EXPLAIN (ANALYZE, BUFFERS)`

| Command | Runs the query? | Shows | Safe on `DELETE`/`UPDATE`? |
|---|---|---|---|
| `EXPLAIN <sql>` | ❌ No (plans only) | **Estimated** plan, costs, and row counts | ✅ Always safe |
| **`EXPLAIN (ANALYZE, BUFFERS) <sql>`** | ✅ **YES!** | Estimates **+ actual** time, rows, loops, and 8 KB buffer I/O | ⚠️ **Modifies real data unless wrapped in `BEGIN … ROLLBACK`!** |

> 🚨 **Golden rule for `UPDATE` / `DELETE` / `INSERT`:** Always wrap `EXPLAIN ANALYZE` of any write statement in `BEGIN; EXPLAIN (ANALYZE, BUFFERS) DELETE ...; ROLLBACK;` so the write is undone immediately!

---

## 3. Reading a real query plan bottom-up

Run `EXPLAIN (ANALYZE, BUFFERS)` on the VIP revenue report:

```sql
EXPLAIN (ANALYZE, BUFFERS)
SELECT c.city, count(o.id) AS orders, sum(o.total_amount) AS revenue
FROM   lab.opt_customers c
JOIN   lab.opt_orders o ON o.customer_id = c.id
WHERE  c.tier = 'vip'
  AND  o.status <> 'cancelled'
GROUP  BY c.city
ORDER  BY revenue DESC;
```

```
 Sort  (cost=3953.68..3953.69 rows=5 width=48) (actual time=21.376..21.377 rows=5 loops=1)
   Sort Key: (sum(o.total_amount)) DESC
   Sort Method: quicksort  Memory: 25kB
   Buffers: shared hit=483 read=977
   ->  HashAggregate  (cost=3953.56..3953.62 rows=5 width=48) (actual time=21.371..21.372 rows=5 loops=1)
         Group Key: c.city
         Batches: 1  Memory Usage: 24kB
         ->  Hash Join  (cost=222.50..3846.69 rows=14249 width=22) (actual time=0.591..19.404 rows=14250 loops=1)
               Hash Cond: (o.customer_id = c.id)
               ->  Seq Scan on opt_orders o  (cost=0.00..3250.00 rows=142490 width=22) (actual time=0.006..10.922 rows=142500 loops=1)
                     Filter: (status <> 'cancelled'::text)
                     Rows Removed by Filter: 7500
                     Buffers: shared hit=398 read=977
               ->  Hash  (cost=210.00..210.00 rows=1000 width=16) (actual time=0.581..0.581 rows=1000 loops=1)
                     Buckets: 1024  Batches: 1  Memory Usage: 55kB
                     ->  Seq Scan on opt_customers c  (cost=0.00..210.00 rows=1000 width=16) (actual time=0.002..0.498 rows=1000 loops=1)
                           Filter: (tier = 'vip'::text)
                           Rows Removed by Filter: 9000
                           Buffers: shared hit=85
 Planning Time: 0.237 ms
 Execution Time: 21.397 ms
```

### How to read the tree

Start at the **deepest indented arrows (`->`)** and follow the data upward to the root:
1. **`Seq Scan on opt_customers`** reads 10,000 rows (`85` buffers, `0.50 ms`), filters `tier = 'vip'`, and passes `1,000` rows to **`Hash`** (which builds a 55 kB hash table in RAM).
2. **`Seq Scan on opt_orders`** reads 150,000 rows (`1,375` buffers, `10.92 ms`), filters out `7,500` cancelled rows, and passes `142,500` rows into **`Hash Join`**.
3. **`Hash Join`** probes the hash table (`19.40 ms` inclusive) and emits `14,250` matching VIP orders.
4. **`HashAggregate`** groups by `city` (`21.37 ms` inclusive) into `5` rows.
5. **`Sort`** sorts those `5` rows by `revenue DESC` in `25 kB` of RAM (`21.38 ms` total).

---

## 4. Decoding every number on a plan node

Look at one node:
```
Hash Join  (cost=222.50..3846.69 rows=14249 width=22) (actual time=0.591..19.404 rows=14250 loops=1)
```

| Field | Meaning | What to watch for |
|---|---|---|
| **`cost=222.50..3846.69`** | `startup_cost..total_cost` in arbitrary planner units (roughly "sequential page fetches"). **Not milliseconds!** | High startup cost hurts `LIMIT 10` queries; total cost is how the planner compares two plans. |
| **`rows=14249`** vs **`actual rows=14250`** | Planner's **estimate** vs **reality**. | **The #1 bug detector:** if `rows` and `actual rows` differ by **10× or 100×**, the planner probably chose the wrong join or scan! (Lesson 10.3 fixes bad estimates.) |
| **`width=22`** | Estimated average byte width of each output row. | Wide rows make `Sort` and `Hash` use more `work_mem`. |
| **`actual time=0.591..19.404`** | Milliseconds until the **first row** (`0.591`) and until the **last row** (`19.404`) — **inclusive** of all child nodes! | Subtract child times to get **exclusive** time spent in this node: `19.404 - (10.922 + 0.581) = 7.90 ms`. |
| **`loops=1`** | How many times this node was executed! | **MULTIPLIER TRAP (below!)** |

### ⚠️ The `loops=N` multiplier trap!

`actual time` and `actual rows` are **averages per loop**, NOT totals! Look at this Nested Loop plan:

```sql
EXPLAIN (ANALYZE, BUFFERS)
SELECT c.full_name, o.id, o.total_amount
FROM   lab.opt_customers c
JOIN   lab.opt_orders o ON o.customer_id = c.id
WHERE  c.id <= 50;
```

```
 Nested Loop  (cost=4.22..2454.44 rows=750 width=27) (actual time=0.011..0.345 rows=750 loops=1)
   Buffers: shared hit=848 read=5
   ->  Index Scan using opt_customers_pkey on opt_customers c  (actual time=0.002..0.005 rows=50 loops=1)
         Index Cond: (id <= 50)
         Buffers: shared hit=3
   ->  Bitmap Heap Scan on opt_orders o  (actual time=0.002..0.005 rows=15 loops=50)
         Recheck Cond: (c.id = customer_id)
         Buffers: shared hit=845 read=5
         ->  Bitmap Index Scan on opt_orders_cust_idx  (actual time=0.001..0.001 rows=15 loops=50)
               Index Cond: (customer_id = c.id)
               Buffers: shared hit=100
 Execution Time: 0.373 ms
```

Look at the inner `Bitmap Heap Scan`:
- It says `actual time=0.002..0.005 rows=15 loops=50`.
- Total rows returned = `15 × 50` = **`750` rows**!
- Total time spent = `0.005 ms × 50` = **`0.25 ms`**!
- *(Note: `Buffers` on a node ARE already the cumulative total across all loops — `850` buffers total, not `850 × 50`!)*

On a slow query where `loops=50000`, a tiny-looking `0.050 ms` inner scan is actually **`2,500 ms` (2.5 seconds)**! Always multiply `actual time × loops`.

---

## 5. Reading `BUFFERS` and spotting disk spills (`work_mem`)

Always include **`BUFFERS`** in `EXPLAIN (ANALYZE, BUFFERS)`:
- **`shared hit=N`**: `N` 8 KB pages found in PostgreSQL's RAM (`shared_buffers`).
- **`shared read=N`**: `N` 8 KB pages missed `shared_buffers` and had to be read from OS cache or disk.
- **`temp read=N written=M`**: **🚨 Disk spill!** A `Sort`, `Hash`, or `HashAggregate` ran out of `work_mem` and wrote temporary files to disk!

Watch a real disk spill happen on `lab.opt_orders` when `work_mem` is too small (`1MB`) vs large enough (`32MB`):

```sql
BEGIN;

SET LOCAL work_mem = '1MB';
EXPLAIN (ANALYZE, BUFFERS)
SELECT id, customer_id, total_amount, placed_at
FROM   lab.opt_orders
ORDER  BY total_amount DESC, placed_at DESC;
```

```
 Sort  (cost=22952.95..23327.95 rows=150000 width=30) (actual time=104.374..121.882 rows=150000 loops=1)
   Sort Key: total_amount DESC, placed_at DESC
   Sort Method: external merge  Disk: 6184kB
   Buffers: shared hit=737 read=638, temp read=1545 written=1557
   ->  Seq Scan on opt_orders  (cost=0.00..2875.00 rows=150000 width=30) (actual time=0.005..10.431 rows=150000 loops=1)
```

Look at those two smoking guns:
- **`Sort Method: external merge  Disk: 6184kB`** (spilled 6 MB to disk!)
- **`temp read=1545 written=1557`** (over 3,100 temporary disk page operations!)

Now give **just this transaction** more sort memory with `SET LOCAL work_mem = '32MB';`:

```sql
SET LOCAL work_mem = '32MB';
EXPLAIN (ANALYZE, BUFFERS)
SELECT id, customer_id, total_amount, placed_at
FROM   lab.opt_orders
ORDER  BY total_amount DESC, placed_at DESC;

ROLLBACK;
```

```
 Sort  (cost=15770.95..16145.95 rows=150000 width=30) (actual time=118.167..130.072 rows=150000 loops=1)
   Sort Key: total_amount DESC, placed_at DESC
   Sort Method: quicksort  Memory: 14348kB
   Buffers: shared hit=549 read=826
```

**`Sort Method: quicksort  Memory: 14348kB` — zero `temp` buffers!** *(Never set `work_mem` recklessly high globally — it's per sort/hash node **per connection**, so 200 connections × 3 sorts × 64 MB = 38 GB! Use a conservative global default like `8MB–16MB` and `SET LOCAL work_mem` for heavy analytics queries — Lesson 15.1.)*

---

## 6. Useful `EXPLAIN` options & visualizers

```sql
EXPLAIN (ANALYZE, BUFFERS, SETTINGS, VERBOSE)
SELECT ...;
```

- **`BUFFERS`**: always include it — shows `shared hit`, `shared read`, `temp read`/`written`.
- **`SETTINGS`** (PG 12+): prints any non-default planner settings (`work_mem`, `random_page_cost`, etc.) at the bottom of the plan — essential when debugging why prod plans differently from staging!
- **`VERBOSE`**: shows the exact output column list of every node.
- **`FORMAT JSON`**: paste the JSON output into **explain.dalibo.com** or **explain.depesz.com** to get an interactive color-coded flame/tree view of huge 100-line plans!

---

## 7. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Running `EXPLAIN ANALYZE DELETE …` without `BEGIN … ROLLBACK` | Actually deletes real rows from the database! | Always wrap write statements in `BEGIN; EXPLAIN (ANALYZE, BUFFERS) ...; ROLLBACK;` |
| Reading `cost=0..1000` as "1000 milliseconds" | Completely wrong time assumptions | `cost` is arbitrary planner units; real time is `actual time=...` |
| Forgetting to multiply `actual time` by `loops` | Missing a 5-second Nested Loop bottleneck that printed `0.10 ms` | Total node time = `actual time × loops`; total rows = `actual rows × loops` |
| Forgetting that parent `actual time` includes child times | Double-counting time across the tree | Exclusive node time = parent time − sum of direct child times |
| Running `EXPLAIN ANALYZE` without `BUFFERS` | Can't see disk I/O or `temp` spills | Make **`EXPLAIN (ANALYZE, BUFFERS)`** your muscle memory |
| Cranking global `work_mem` to `512MB` to fix one slow report | Server runs out of RAM (OOM crash) under concurrency | Keep global `work_mem` modest; use `SET LOCAL work_mem` for heavy reports |

---

## 8. Exercises

Use `lab.opt_customers` and `lab.opt_orders` from section 0.

**Q1.** Run `EXPLAIN (ANALYZE, BUFFERS)` on the VIP revenue report from section 3. Calculate:
1. The **exclusive** time spent inside `Hash Join` (excluding its two child nodes).
2. The total `shared` buffers touched by `opt_orders` vs `opt_customers`.

**Q2.** Run `EXPLAIN (ANALYZE, BUFFERS)` on:
```sql
SELECT c.full_name, o.id, o.total_amount
FROM   lab.opt_customers c
JOIN   lab.opt_orders o ON o.customer_id = c.id
WHERE  c.id <= 100;
```
Look at the inner scan on `opt_orders`: what is `loops`, what is `actual rows` per loop, and what is the **total** rows returned by that inner scan?

**Q3.** Force a `HashAggregate` or `Sort` disk spill on `lab.opt_orders` using `BEGIN; SET LOCAL work_mem = '512kB'; EXPLAIN (ANALYZE, BUFFERS) SELECT ... ORDER BY ...; ROLLBACK;`. Spot both the `Sort Method` line and the `temp read`/`temp written` buffer numbers.

**Q4.** Run `EXPLAIN (ANALYZE, BUFFERS, SETTINGS)` inside a transaction where you ran `SET LOCAL work_mem = '32MB';`. Confirm that `Settings: work_mem = '32MB'` appears at the bottom of the plan!

**Q5.** Safely run `EXPLAIN (ANALYZE, BUFFERS)` on `DELETE FROM lab.opt_orders WHERE id = 1;` **without** actually deleting order 1, then verify order 1 still exists.

**Q6.** Look at this snippet from a production plan:
```
->  Index Scan on products  (cost=0.29..8.30 rows=1 width=40) (actual time=0.040..0.045 rows=1 loops=80000)
```
Roughly how many **seconds** did this single node take in total?

**Q7.** Why did `Sort` in section 5 show `cost=22952.95..23327.95` (startup cost almost equal to total cost), whereas `Seq Scan` showed `cost=0.00..2875.00` (startup cost `0.00`)?

**Q8.** Keep `lab.opt_customers` and `lab.opt_orders` around — Lesson 10.2 uses them to explore every scan and join strategy!

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
From section 3's plan:
1. `Hash Join` inclusive time = `19.404 ms`. Its two children are `Seq Scan on opt_orders` (`10.922 ms`) and `Hash` (`0.581 ms`). Exclusive `Hash Join` time = `19.404 - (10.922 + 0.581) ≈ 7.90 ms`.
2. `opt_orders`: `398 + 977 = 1,375` buffers (~11 MB). `opt_customers`: `85` buffers (~680 kB).

**A2.**
`loops = 100`, `actual rows = 15` (per loop), so total rows = `15 × 100 = 1,500` rows.

**A3.**
```sql
BEGIN;
SET LOCAL work_mem = '512kB';
EXPLAIN (ANALYZE, BUFFERS)
SELECT id, customer_id, total_amount, placed_at
FROM   lab.opt_orders
ORDER  BY total_amount DESC, placed_at DESC;
ROLLBACK;
```
Look for `Sort Method: external merge  Disk: ...kB` and `temp read=... written=...`.

**A4.**
```sql
BEGIN;
SET LOCAL work_mem = '32MB';
EXPLAIN (ANALYZE, BUFFERS, SETTINGS)
SELECT count(*) FROM lab.opt_orders;
ROLLBACK;
-- Bottom of output includes: Settings: work_mem = '32MB'
```

**A5.**
```sql
BEGIN;
EXPLAIN (ANALYZE, BUFFERS)
DELETE FROM lab.opt_orders WHERE id = 1;
ROLLBACK;

SELECT id FROM lab.opt_orders WHERE id = 1;
-- 1 (still there!)
```

**A6.** `0.045 ms × 80,000 loops` = **`3,600 ms` (3.6 seconds)**!

**A7.** A `Seq Scan` can emit its very first row immediately (`startup cost = 0.00`). A `Sort` cannot emit even its **first** sorted row until it has read and sorted **all 150,000 input rows** — so almost all of its work happens before row 1 (`startup cost ≈ total cost`)!

**A8.** No SQL needed — leave `lab.opt_customers` and `lab.opt_orders` in place for Lesson 10.2.

</details>

---

## Summary

- Always use **`EXPLAIN (ANALYZE, BUFFERS)`** (wrapped in `BEGIN … ROLLBACK` for writes!) to diagnose slow queries with facts, not guesses.
- Read plans **bottom-up** (innermost arrows first).
- Compare **`rows` (estimated)** vs **`actual rows`** — big mismatches are the #1 root cause of bad plans.
- Always multiply **`actual time × loops`** and **`actual rows × loops`**, and remember parent `actual time` **includes** child times.
- Watch **`BUFFERS`** (`shared hit`, `shared read`) and **`temp read`/`temp written`** (disk spills from low `work_mem`).

**Next:** [Lesson 10.2: Scan & Join Strategies](2_scan_and_join_strategies.md). Understanding *why* PostgreSQL picks Seq Scan vs Index Scan vs Bitmap Heap Scan, and Nested Loop vs Hash Join vs Merge Join — and how to spot when it picks the wrong one.
