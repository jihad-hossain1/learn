# Lesson 9.4: Covering Indexes & Index-Only Scans

> **Level:** Advanced · **Time:** about 65 minutes · **Needs:** Lessons 9.1–9.2 (`lab.orders_bench` with 200,000 rows)

## What you'll learn

1. Why a regular **Index Scan** still jumps to random table heap pages — and how an **Index-Only Scan** avoids touching the heap completely
2. Building **covering indexes** with **`INCLUDE (...)`** (PG 11+)
3. **`(A, B) INCLUDE (C, D)` vs `(A, B, C, D)`:** smaller branch pages, non-sortable columns, and **`UNIQUE` covering indexes**
4. **The Visibility Map & `Heap Fetches`:** why a brand-new covering index won't do zero-heap Index-Only Scans until **`VACUUM`** runs
5. **The trade-off (index size & HOT updates):** why you should never `INCLUDE` every column or frequently updated columns

> 🔄 This lesson builds directly on `lab.orders_bench` (200,000 rows) from Lesson 9.1.

---

## 1. The ShopNest problem

The **"My Orders"** summary and **customer lifetime value** queries run thousands of times per minute:

```sql
SELECT placed_at, status, total_amount
FROM   lab.orders_bench
WHERE  customer_id = 42
ORDER  BY placed_at DESC;
```

With our composite index `(customer_id, placed_at DESC)` from Lesson 9.2, PostgreSQL finds the 10 matching entries in 3 index pages — and then has to jump to **10 separate heap pages** just to read `status` and `total_amount`:

```
 Sort (actual time=0.038..0.038 rows=10 loops=1)
   Buffers: shared hit=16
   ->  Bitmap Heap Scan on orders_bench (actual time=0.026..0.033 rows=10 loops=1)
         Recheck Cond: (customer_id = 42)
         Heap Blocks: exact=10
         ->  Bitmap Index Scan on orders_bench_cust_placed_idx
               Index Cond: (customer_id = 42)
 Execution Time: 0.049 ms
```

On 10 rows that's 10 extra page reads. On a range query summing **2,000 orders** (`WHERE customer_id BETWEEN 1 AND 200`), jumping to ~1,500 random heap pages becomes the main bottleneck!

**Solution:** store `status` and `total_amount` right inside the index leaf pages with **`INCLUDE`** so PostgreSQL can answer the query **entirely from the index** (**Index-Only Scan**).

---

## 2. Creating a covering index with `INCLUDE`

Add `INCLUDE (status, total_amount)` to the composite index:

```sql
CREATE INDEX orders_bench_cust_covering_idx
    ON lab.orders_bench (customer_id, placed_at DESC)
    INCLUDE (status, total_amount);

ANALYZE lab.orders_bench;
```

Compare the sizes of the regular index vs the covering index:

```sql
SELECT pg_size_pretty(pg_relation_size('lab.orders_bench_cust_placed_idx'))   AS regular_idx_size,
       pg_size_pretty(pg_relation_size('lab.orders_bench_cust_covering_idx')) AS covering_idx_size;
```

```
 regular_idx_size | covering_idx_size
------------------+-------------------
 6184 kB          | 10 MB
```

The covering index is ~60% larger because each leaf entry now carries `status` and `total_amount` alongside the keys.

### Why `INCLUDE (status, total_amount)` beats `(customer_id, placed_at DESC, status, total_amount)`

You *could* put all four columns as key columns, so why does `INCLUDE` exist? Three big reasons:

1. **Smaller internal branch pages:** `INCLUDE` columns are stored **only in the leaf pages**, never in the upper branch pages — keeping the B-Tree shallow and fast to navigate.
2. **`UNIQUE` covering indexes:** Suppose you want `sku` to be unique **and** want `SELECT name, price FROM products WHERE sku = $1` to be an Index-Only Scan:
   ```sql
   CREATE UNIQUE INDEX products_sku_covering_uidx
       ON shop.products (sku) INCLUDE (name, price);
   ```
   Uniqueness is enforced **strictly on `(sku)`**, while `name` and `price` ride along in the leaves! (Putting `name, price` in the key would wrongly allow duplicate SKUs with different prices!)
3. **Non-B-Tree types allowed:** `INCLUDE` columns don't even need B-Tree comparison operators — you can `INCLUDE` a `point`, `box`, or `jsonb` column if it's small.

*(Note: because `INCLUDE` columns aren't part of the sort key, they cannot be used for `Index Cond` lookups or `ORDER BY` — only to satisfy `SELECT` or post-index `Filter`.)*

---

## 3. The Visibility Map & `Heap Fetches` (the #1 Index-Only Scan trap!)

Now drop the old non-covering index (`DROP INDEX lab.orders_bench_cust_placed_idx;`) and test our query **before** running `VACUUM`:

```sql
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT placed_at, status, total_amount
FROM   lab.orders_bench
WHERE  customer_id = 42
ORDER  BY placed_at DESC;
```

```
 Sort (actual time=0.053..0.054 rows=10 loops=1)
   Buffers: shared hit=13
   ->  Bitmap Heap Scan on orders_bench (actual time=0.026..0.042 rows=10 loops=1)
         Heap Blocks: exact=10
         ->  Bitmap Index Scan on orders_bench_cust_covering_idx
               Index Cond: (customer_id = 42)
 Execution Time: 0.075 ms
```

**Wait — why didn't it do an Index-Only Scan?!**

Because in PostgreSQL's MVCC design (Lesson 11.1), **index entries do NOT store visibility info (`xmin`/`xmax`)!** Even if the index has every column your `SELECT` needs, PostgreSQL still has to know whether that row is visible to your transaction (not deleted or uncommitted).

How does PostgreSQL check visibility without reading the heap page? Through the **Visibility Map (VM)** — a tiny per-table bitmap (2 bits per 8 KB page) maintained by **`VACUUM`**:
- If the page's **"all-visible"** bit is **`1`**: every row on that page is visible to everyone → **skip the heap page (`Heap Fetches: 0`)!**
- If the bit is **`0`** (freshly bulk-loaded or recently updated pages before `VACUUM` runs): PostgreSQL must visit the heap page anyway (`Heap Fetches > 0`)!

Now run **`VACUUM`** on `lab.orders_bench` and re-run the exact same query:

```sql
VACUUM lab.orders_bench;

EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT placed_at, status, total_amount
FROM   lab.orders_bench
WHERE  customer_id = 42
ORDER  BY placed_at DESC;
```

```
 Index Only Scan using orders_bench_cust_covering_idx on orders_bench (actual time=0.015..0.017 rows=10 loops=1)
   Index Cond: (customer_id = 42)
   Heap Fetches: 0
   Buffers: shared hit=4
 Execution Time: 0.031 ms
```

**`Heap Fetches: 0`, `Buffers: shared hit=4`, zero `Sort`, `0.031 ms`!**

And look how huge the payoff is on a multi-customer sum (2,000 rows):

```sql
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT sum(total_amount)
FROM   lab.orders_bench
WHERE  customer_id BETWEEN 1 AND 200;
```

```
 Aggregate (actual time=0.567..0.568 rows=1 loops=1)
   Buffers: shared hit=17
   ->  Index Only Scan using orders_bench_cust_covering_idx on orders_bench (actual time=0.009..0.343 rows=2000 loops=1)
         Index Cond: ((customer_id >= 1) AND (customer_id <= 200))
         Heap Fetches: 0
         Buffers: shared hit=17
 Execution Time: 0.583 ms
```

Summing **2,000 orders** touched only **17 index pages** and **0 heap pages** (`0.583 ms`)!

> ⚠️ **In production:** if you see `Index Only Scan` in `EXPLAIN ANALYZE` with a huge `Heap Fetches` number, it means **`autovacuum` is falling behind** on that table (or the table is updated so heavily that pages rarely stay all-visible). Lesson 11.6 shows how to tune autovacuum so the Visibility Map stays fresh!

---

## 4. When NOT to use `INCLUDE` (Size & HOT Updates)

Covering indexes aren't free. Two hidden costs to watch for:

1. **Index bloat & RAM pressure:** Every `INCLUDE` column is copied into every leaf entry. Never `INCLUDE` large `text` descriptions, `jsonb` blobs, or 15 columns just to chase an Index-Only Scan — a bloated index evicts useful pages from `shared_buffers`.
2. **Disabling HOT (Heap-Only Tuple) updates:** In PostgreSQL, if an `UPDATE` changes **only columns that are NOT referenced in any index** (including `INCLUDE` columns!), PostgreSQL performs a super-fast **HOT update** that updates zero indexes. The moment you put a frequently updated column (like `products.stock` or `orders.updated_at`) into an `INCLUDE` clause, you **break HOT updates** for that column and force PostgreSQL to rewrite index entries on every update!

**Rule of thumb:** Use `INCLUDE` selectively for **1–3 small, rarely-updated columns** on your **hottest** read queries (especially `UNIQUE` lookups and high-frequency dashboard sums).

---

## 5. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Seeing `Heap Fetches: 10000` on an Index-Only Scan and blaming the index | Index-Only Scan is barely faster than a regular Index Scan | Run `VACUUM` (and tune `autovacuum` in Lesson 11.6) so the Visibility Map marks pages all-visible |
| Asking for `SELECT *` when testing a covering index | Falls back to regular `Index Scan` (because `*` needs columns not in the index) | Select **only** the columns covered by the index |
| Putting `INCLUDE` columns into a `UNIQUE` key instead | Breaks uniqueness (allows duplicate keys with different extra values) | Keep `UNIQUE` strictly on the key columns and put extra columns in `INCLUDE (...)` |
| `INCLUDE`-ing frequently updated columns (`stock`, `updated_at`) | Disables HOT updates, increases write amplification and index bloat | Only `INCLUDE` small, mostly static columns |
| `INCLUDE`-ing huge `text` or `jsonb` columns | Giant index that wastes RAM and slows down scans | Keep `INCLUDE` payloads small (IDs, timestamps, prices, short statuses) |

---

## 6. Exercises

Use `lab.orders_bench` (with `orders_bench_cust_covering_idx` created and `VACUUM`ed).

**Q1.** Run `EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)` on:
```sql
SELECT id, placed_at, status, total_amount
FROM   lab.orders_bench
WHERE  customer_id = 42
ORDER  BY placed_at DESC;
```
Why did adding **`id`** to `SELECT` turn the `Index Only Scan` back into a regular `Index Scan`?

**Q2.** Update **one** row for `customer_id = 42` (`UPDATE lab.orders_bench SET status = 'delivered' WHERE customer_id = 42 AND id = (SELECT min(id) FROM lab.orders_bench WHERE customer_id = 42);`), then immediately run `EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)` for `SELECT placed_at, status, total_amount FROM lab.orders_bench WHERE customer_id = 42`. What happened to **`Heap Fetches`**? Now run `VACUUM lab.orders_bench;` and check `Heap Fetches` again!

**Q3.** On `shop.products`, design a **unique covering index** so that `SELECT name, price FROM shop.products WHERE sku = $1` can run as an Index-Only Scan while still enforcing that `sku` is unique.

**Q4.** Suppose you run `SELECT count(*) FROM lab.orders_bench WHERE customer_id = 42;` with `orders_bench_cust_covering_idx` (after `VACUUM`). Does `count(*)` qualify for an Index-Only Scan? Verify with `EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)`.

**Q5.** Why are `INCLUDE` columns stored only in the B-Tree **leaf** pages and not in the upper **branch** pages?

**Q6.** Explain in one or two sentences why adding `stock` to `INCLUDE (name, price, stock)` on a busy `products` table can slow down checkouts.

**Q7.** Can a covering index with `INCLUDE` also be a **partial** index (e.g., `CREATE INDEX ... ON lab.orders_bench (placed_at) INCLUDE (total_amount) WHERE status = 'pending'`)? Test it on `lab.orders_bench` for `SELECT sum(total_amount) FROM lab.orders_bench WHERE status = 'pending';` (remember to `VACUUM` if needed!) and check `EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)`.

**Q8.** Drop any scratch indexes you added in Q7, keeping `lab.orders_bench` ready for Lesson 9.5!

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.** `id` is **not** in `orders_bench_cust_covering_idx (customer_id, placed_at DESC) INCLUDE (status, total_amount)`, so PostgreSQL has to visit the heap to fetch `id` — disqualifying an Index-Only Scan!

**A2.** After updating that 1 row, its heap page's "all-visible" bit in the Visibility Map is cleared to `0`, so **`Heap Fetches`** becomes **`1`** (or `2` if the new tuple landed on a different page). After `VACUUM lab.orders_bench;`, the Visibility Map bit is set back to `1` and **`Heap Fetches`** drops right back to **`0`**.

**A3.**
```sql
CREATE UNIQUE INDEX products_sku_covering_uidx
    ON shop.products (sku) INCLUDE (name, price);
```
Uniqueness applies only to `sku`, while `name` and `price` are stored in the leaf pages to serve the `SELECT`.

**A4.** **Yes!** `count(*)` doesn't need any extra columns from the heap — as long as the Visibility Map shows the pages are all-visible, PostgreSQL counts matching entries straight from the index with `Heap Fetches: 0`.

**A5.** Upper branch pages only need the **sort key** columns (`customer_id, placed_at`) to route searches down to the right leaf page. Keeping `INCLUDE` payload columns out of branch pages fits more routing keys per 8 KB branch page, keeping the tree shorter and faster.

**A6.** Every checkout updates `products.stock`. Putting `stock` inside an index (`INCLUDE`) disables **HOT updates** on `stock`, forcing PostgreSQL to write a new index entry (and generate extra WAL and index bloat) on every single purchase.

**A7.** **Yes!** Partial + Covering indexes combine beautifully:
```sql
CREATE INDEX orders_bench_pending_sum_idx
    ON lab.orders_bench (placed_at)
    INCLUDE (total_amount)
    WHERE status = 'pending';
VACUUM ANALYZE lab.orders_bench;

EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT sum(total_amount)
FROM   lab.orders_bench
WHERE  status = 'pending';
-- Index Only Scan using orders_bench_pending_sum_idx, Heap Fetches: 0!
```

**A8.**
```sql
DROP INDEX IF EXISTS lab.orders_bench_pending_sum_idx;
```

</details>

---

## Summary

- **Covering indexes (`INCLUDE (col1, col2)`)** store extra non-key columns in B-Tree leaf pages so PostgreSQL can answer queries with an **Index-Only Scan** — zero heap touches!
- `INCLUDE` keeps upper branch pages compact, allows non-sortable column types, and lets **`UNIQUE`** indexes cover extra columns without weakening uniqueness.
- **Visibility Map (`VACUUM`):** Index-Only Scans only achieve **`Heap Fetches: 0`** when `VACUUM` has marked pages all-visible. High `Heap Fetches` is a sign to tune `autovacuum`.
- Don't over-`INCLUDE`: keep it to 1–3 small, rarely-updated columns so you don't bloat the index or disable **HOT updates**.

**Next:** [Lesson 9.5: Index Pitfalls (Unused Indexes, Bloat & Write Cost)](5_index_pitfalls.md). Cleaning up 40 unused indexes — measuring write overhead, finding unused and duplicate indexes with `pg_stat_user_indexes`, spotting index bloat, and safely dropping indexes in production.
