# Lesson 10.2: Scan & Join Strategies

> **Level:** Advanced · **Time:** about 70 minutes · **Needs:** Lesson 10.1 (`lab.opt_customers` 10k rows, `lab.opt_orders` 150k rows)

## What you'll learn

1. **The four scan strategies** — **Seq Scan**, **Index Scan**, **Index-Only Scan**, and **Bitmap Index + Bitmap Heap Scan** — and *why* PostgreSQL picks each one
2. How **Bitmap Scans** combine **two separate indexes** (`BitmapAnd` / `BitmapOr`) and turn random heap I/O into sequential I/O
3. **The three join strategies** — **Nested Loop**, **Hash Join**, and **Merge Join** — when each shines and when each blows up
4. **Parallel Query** (`Gather` / `Parallel Seq Scan` / `Parallel Hash Join`) — when PostgreSQL splits a heavy query across CPU cores
5. Testing alternative plans safely in dev with `SET LOCAL enable_seqscan = off` / `enable_hashjoin = off` (and why you **never** use those in production!)

> 🔄 Uses `lab.opt_customers` (10,000 rows) and `lab.opt_orders` (150,000 rows) from Lesson 10.1.

---

## 1. The ShopNest problem

You run `EXPLAIN (ANALYZE, BUFFERS)` on three different ShopNest reports:
- Report A uses a **Nested Loop** and finishes in `0.3 ms`.
- Report B uses a **Hash Join** and finishes in `21 ms`.
- Report C uses a **Merge Join** and finishes in `0.05 ms`.
- Report D used a **Nested Loop** when it should have used a **Hash Join**, and took **12 seconds**!

To optimize queries reliably, you need to understand the **exact mechanics** behind PostgreSQL's scan and join algorithms.

---

## 2. The four scan strategies

PostgreSQL chooses how to read a table based on **how many rows it expects to match** and **how scattered they are on disk**:

| Scan type | How it works | Best when… |
|---|---|---|
| **Seq Scan** | Reads every 8 KB heap page sequentially from start to finish | Returning a large fraction of the table (> ~10–20%), or tiny tables (1–5 pages) |
| **Index Scan** | Walks B-Tree leaf entries one by one, jumping to the heap page for each matching `ctid` | Very few rows (< ~1–2%), or **`ORDER BY … LIMIT`** (needs sorted output!) |
| **Index-Only Scan** | Reads only the index leaf pages, skipping the heap when the Visibility Map says "all-visible" | Covering index (`INCLUDE` or key-only query) after `VACUUM` (Lesson 9.4) |
| **Bitmap Index + Bitmap Heap Scan** | **Step 1:** scans index(es) and builds an in-memory bitmap of matching heap page numbers.<br>**Step 2:** visits each matching heap page **once**, in **sequential physical order**! | Medium selectivity (~1%–15% of rows), or combining **multiple** indexes (`BitmapAnd` / `BitmapOr`) |

### Why Bitmap Heap Scan is so clever

Suppose 2,000 matching orders are scattered across 1,200 heap pages:
- A plain **Index Scan** would bounce randomly back and forth between the same heap pages over and over.
- A **Bitmap Scan** collects all matching page numbers into a sorted bitmap first, then reads each heap page **in sequential disk order, at most once**.
- Bonus: if a query has `WHERE a = 1 AND b = 2` (or `OR`) with two separate single-column indexes, PostgreSQL can intersect (`BitmapAnd`) or union (`BitmapOr`) the bitmaps in RAM before touching the heap!
- Watch for **`Heap Blocks: lossy=N`** in `EXPLAIN ANALYZE`: if the bitmap exceeds `work_mem`, PostgreSQL tracks whole pages instead of individual row slots and re-checks every row on those pages (`Recheck Cond`).

---

## 3. The three join strategies

When PostgreSQL joins two tables `A JOIN B ON A.id = B.a_id`, it picks one of **three** algorithms:

### 3.1 Nested Loop Join

```
for each row in Outer (A):
    find matching rows in Inner (B)   -- ideally via an Index Scan!
```

- **When it shines:** Outer side is **small** (e.g., 1 to a few hundred rows) AND the inner side has an **index** on the join key! Also works for **non-equality joins** (`<`, `>`, `BETWEEN`, `&&`, `LIKE`).
- **Real example (Lesson 10.1, `c.id <= 50`):** Outer = 50 customers, Inner = Index/Bitmap scan on `opt_orders_cust_idx` (`loops=50`, `0.373 ms`).
- **When it blows up:** If the planner *thinks* the outer side has `5` rows (`rows=5`), picks Nested Loop, and the outer side actually has **`50,000` rows** (`loops=50000`) — suddenly it runs 50,000 index lookups! *(Lesson 10.3 fixes bad row estimates.)*

### 3.2 Hash Join

```
Step 1 (Hash):       Read the SMALLER side into an in-memory hash table (sized by work_mem).
Step 2 (Hash Join):  Stream the LARGER side once, probing the hash table in O(1) per row.
```

- **When it shines:** Joining **medium-to-large** datasets with an **equality (`=`)** join condition, no pre-sorted order needed! (Remember Lesson 10.1's VIP report: 1,000 VIP customers hashed in `55 kB`, probed by 142,500 orders in `19.4 ms`!)
- **Watch for `Batches: > 1`:** In `EXPLAIN (ANALYZE, BUFFERS)`, `Buckets: 1024  Batches: 1  Memory Usage: 55kB` means the hash table fit in `work_mem`. If `Batches: 4` or `16`, the hash table **spilled to disk** (raising `SET LOCAL work_mem` fixes it).
- **Limit:** Only works for **`=`** joins (not `<` or `BETWEEN`).

### 3.3 Merge Join

```
Requires BOTH sides to be sorted on the join key (either via indexes or explicit Sort nodes).
Walks both sorted streams in parallel like zipping up a zipper — O(N + M)!
```

- **When it shines:** Both sides are **already sorted** by indexes on the join key (or the query wants `ORDER BY` on the join key with `LIMIT`!), or joining **huge** tables that wouldn't fit in a Hash Join's `work_mem`.
- **Real example on `lab.opt_customers` + `lab.opt_orders`:**

```sql
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT c.id, o.id
FROM   lab.opt_customers c
JOIN   lab.opt_orders o ON o.customer_id = c.id
ORDER  BY c.id
LIMIT  50;
```

```
 Limit (actual time=0.011..0.036 rows=50 loops=1)
   Buffers: shared hit=55
   ->  Merge Join (actual time=0.011..0.033 rows=50 loops=1)
         Merge Cond: (c.id = o.customer_id)
         ->  Index Only Scan using opt_customers_pkey on opt_customers c (actual time=0.007..0.007 rows=4 loops=1)
         ->  Index Scan using opt_orders_cust_idx on opt_orders o (actual time=0.002..0.019 rows=50 loops=1)
 Execution Time: 0.046 ms
```

Because `opt_customers_pkey (id)` and `opt_orders_cust_idx (customer_id)` are **both already sorted**, Merge Join zipped the first 4 customers with their 50 orders and stopped in **`0.046 ms`** — zero `Sort`, zero `Hash`!

### Join strategy summary

| Join | Join operator | Best input size | Memory | Startup cost |
|---|---|---|---|---|
| **Nested Loop** | Any (`=`, `<`, `&&`, …) | **Small** outer + **indexed** inner | Tiny | Very low (great for `LIMIT`) |
| **Hash Join** | `=` only | **Medium–large** unsorted tables | Needs `work_mem` for smaller side | High (must build hash table first) |
| **Merge Join** | `=` only | **Large** tables, or **both pre-sorted** by indexes | Tiny (if pre-sorted) | Very low if pre-sorted; high if it must `Sort` |

---

## 4. Parallel Query (`Gather`, `Parallel Seq Scan`)

For large sequential scans, hash joins, and aggregates, PostgreSQL can automatically spawn **background worker processes** (controlled by `max_parallel_workers_per_gather`, default `2`):

```
Finalize Aggregate
  -> Gather (Workers Planned: 2, Workers Launched: 2)
       -> Partial Aggregate
            -> Parallel Seq Scan on huge_orders
```

- **`Gather`** collects results from all workers; **`Gather Merge`** preserves sort order.
- You don't need to rewrite SQL to get parallelism — just make sure functions called in `WHERE`/`SELECT` are marked `PARALLEL SAFE` if you want parallel plans!

---

## 5. Testing alternative plans safely (`SET LOCAL enable_*`)

Ever wonder *"would a Hash Join have been faster than this Nested Loop?"* You can force PostgreSQL to try another strategy **inside a dev transaction** using planner switches:

```sql
BEGIN;
SET LOCAL enable_nestloop = off;   -- discourages Nested Loop (adds huge penalty)
EXPLAIN (ANALYZE, BUFFERS)
SELECT c.full_name, o.id, o.total_amount
FROM   lab.opt_customers c
JOIN   lab.opt_orders o ON o.customer_id = c.id
WHERE  c.id <= 50;
ROLLBACK;
```

Available switches: `enable_seqscan`, `enable_indexscan`, `enable_bitmapscan`, `enable_nestloop`, `enable_hashjoin`, `enable_mergejoin`.

> 🚨 **Never leave `enable_seqscan = off` or `enable_nestloop = off` in production code!** They are **diagnostic tools** to test hypotheses. If the planner picked the wrong strategy, fix the root cause: add the right index, run `ANALYZE`, or create extended statistics (Lesson 10.3)!

---

## 6. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Assuming `Seq Scan` is always bad | Wasting time indexing 80%-match queries | Seq Scan is the *fastest* plan for high-match queries and tiny tables |
| Putting `SET enable_seqscan = off` in production | Breaks other queries that genuinely need a Seq Scan | Use `enable_*` only for dev diagnostics; fix indexes/stats instead |
| Ignoring `Batches: > 1` on a `Hash Join` | Hash table is spilling to temporary disk files | Increase `SET LOCAL work_mem` for that query |
| Missing index on the inner table of a `Nested Loop` | `Seq Scan` inside a Nested Loop (`O(N × M)`)! | Add an index on the join FK column (`orders.customer_id`) |
| Joining on `<` or `&&` and wondering why Hash Join isn't used | PostgreSQL uses Nested Loop | Hash Join and Merge Join only support `=`; add a GiST/B-Tree index for the inner side |

---

## 7. Exercises

Use `lab.opt_customers` and `lab.opt_orders`.

**Q1.** Run `EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)` on `SELECT c.full_name, o.id FROM lab.opt_customers c JOIN lab.opt_orders o ON o.customer_id = c.id WHERE c.id = 42;` vs `WHERE c.tier = 'vip'`. Which join strategy did PostgreSQL pick for each, and why?

**Q2.** Inside `BEGIN … ROLLBACK`, force `SET LOCAL enable_hashjoin = off; SET LOCAL enable_mergejoin = off;` on the `WHERE c.tier = 'vip'` query from Q1. How much slower is the forced Nested Loop compared to the Hash Join?

**Q3.** Run `EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)` on the Merge Join query from section 3.3 (`ORDER BY c.id LIMIT 50`), then remove `LIMIT 50`. Does PostgreSQL still pick Merge Join, or does it switch?

**Q4.** Inside `BEGIN … ROLLBACK`, set `SET LOCAL work_mem = '64kB';` and run the VIP Hash Join query from Lesson 10.1. Check the `Batches:` number on the `Hash` node — did it spill to multiple batches?

**Q5.** Explain why a **Bitmap Heap Scan** is often faster than a plain **Index Scan** when 5,000 matching rows are scattered across a 100,000-row table.

**Q6.** Which join strategy (Nested Loop, Hash Join, or Merge Join) is the **only** one that can execute a range join like `JOIN shop.flash_sales f ON f.product_id = p.id AND f.active_during @> o.placed_at`? Why?

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
- `WHERE c.id = 42`: **Nested Loop** (outer side is 1 customer, inner side uses `opt_orders_cust_idx` once!).
- `WHERE c.tier = 'vip'`: **Hash Join** (outer side is 1,000 customers → 15,000 orders; hashing 1,000 customers in 55 kB and streaming `opt_orders` sequentially once beats 1,000 random index lookups!).

**A2.**
```sql
BEGIN;
SET LOCAL enable_hashjoin = off;
SET LOCAL enable_mergejoin = off;
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT c.full_name, o.id
FROM   lab.opt_customers c
JOIN   lab.opt_orders o ON o.customer_id = c.id
WHERE  c.tier = 'vip';
ROLLBACK;
```
The forced Nested Loop runs 1,000 separate index/bitmap scans (`loops=1000`) and touches far more buffers than the Hash Join.

**A3.** Without `LIMIT 50`, PostgreSQL must join all 150,000 rows (and sort/merge all of them) — it may switch to a **Hash Join + Sort** or keep **Merge Join** depending on total cost, touching ~1,460+ buffers instead of 55.

**A4.**
```sql
BEGIN;
SET LOCAL work_mem = '64kB';
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT c.city, count(o.id)
FROM   lab.opt_customers c
JOIN   lab.opt_orders o ON o.customer_id = c.id
WHERE  c.tier = 'vip'
GROUP  BY c.city;
ROLLBACK;
```
With `64kB`, `Hash` exceeds `work_mem` and increases `Batches: 2` (or `4`), spilling batches to temp disk!

**A5.** A plain Index Scan jumps randomly from heap page to heap page (often visiting the same page multiple times). A Bitmap Scan collects all matching page numbers into a sorted bitmap first, then reads each heap page **once, in sequential order**.

**A6.** **Nested Loop** (or Hash/Merge on `product_id = id` with `@>` as a `Join Filter`, if there's an equality condition too). On a pure non-equality join (`a.x < b.y` or `r && s` alone), only **Nested Loop** works because Hash and Merge Joins strictly require `=`.

</details>

---

## Summary

- **Scans:** **Seq Scan** (high match / tiny table), **Index Scan** (few rows / `ORDER BY … LIMIT`), **Index-Only Scan** (covering index + `VACUUM`), **Bitmap Scan** (medium match / combining multiple indexes in sequential heap order).
- **Joins:** **Nested Loop** (small outer + indexed inner, or non-equality joins), **Hash Join** (medium–large `=` joins, watch `Batches: 1`), **Merge Join** (large `=` joins or both sides pre-sorted by indexes).
- Use `SET LOCAL enable_* = off` **only** in dev to test hypotheses — never in production.

**Next:** [Lesson 10.3: Statistics & the Query Planner](3_statistics_planner.md). How PostgreSQL estimates row counts (`pg_stats`), why correlated columns (`city` + `district`) fool the planner by 5×–100×, and how **`CREATE STATISTICS`** fixes bad plans.
