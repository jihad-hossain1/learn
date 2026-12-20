# Lesson 9.2: Composite, Partial & Expression Indexes

> **Level:** Advanced · **Time:** about 75 minutes · **Needs:** Lesson 9.1 (`lab.orders_bench` with 200,000 rows)

## What you'll learn

1. **Composite (multi-column) indexes:** the **leftmost-prefix** rule (and PostgreSQL 18's **skip scan** exception), **Equality → Sort / Range** column ordering, and spotting redundant single-column indexes
2. **Partial indexes (`WHERE …`):** indexing *only* `status = 'pending'` orders — **98% smaller**, zero write overhead on delivered orders, plus partial **unique** indexes
3. **Expression (functional) indexes:** making `WHERE lower(email) = ...` use an index, and the `IMMUTABLE` requirement
4. Verifying every index with `EXPLAIN (ANALYZE, BUFFERS)` and `pg_relation_size()`

> 🔄 This lesson builds directly on `lab.orders_bench` from Lesson 9.1 (200,000 rows). If you haven't created it yet, run section 0 of Lesson 9.1 first.

---

## 1. The ShopNest problems

Single-column B-Tree indexes got us far in Lesson 9.1, but three real ShopNest queries still waste work or RAM:

| Query | Problem with single-column indexes | Solution |
|---|---|---|
| `WHERE customer_id = 42 ORDER BY placed_at DESC LIMIT 5` | Index on `(customer_id)` fetches all of customer 42's orders and **sorts** them | **Composite index** `(customer_id, placed_at DESC)` |
| `WHERE status = 'pending' ORDER BY placed_at ASC LIMIT 20` | Full index on `(status, placed_at)` wastes 97% of its space on `'delivered'` orders | **Partial index** `(placed_at) WHERE status = 'pending'` |
| `WHERE lower(email) = 'user42000@shopnest.com'` | Plain index on `(email)` is completely ignored (`Seq Scan`) | **Expression index** `(lower(email))` |

---

## 2. Composite (multi-column) indexes

A composite B-Tree index sorts rows by the **first column**, and within each equal value of the first column, sorts by the **second column**:

```sql
CREATE INDEX orders_bench_cust_placed_idx
    ON lab.orders_bench (customer_id, placed_at DESC);

ANALYZE lab.orders_bench;
```

Think of it like a phone book sorted by `(last_name, first_name)`:
- All of customer `42`'s orders sit right next to each other, **already sorted newest-first**!

Watch what happens to "Customer 42's 5 most recent orders":

```sql
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT id, status, total_amount, placed_at
FROM   lab.orders_bench
WHERE  customer_id = 42
ORDER  BY placed_at DESC
LIMIT  5;
```

```
 Limit (actual time=0.015..0.018 rows=5 loops=1)
   Buffers: shared hit=8
   ->  Index Scan using orders_bench_cust_placed_idx on orders_bench (actual time=0.014..0.016 rows=5 loops=1)
         Index Cond: (customer_id = 42)
         Buffers: shared hit=8
 Execution Time: 0.025 ms
```

**Zero `Sort` node, 8 buffers, 0.025 ms!** PostgreSQL jumps straight to `customer_id = 42`, reads the first 5 entries in `placed_at DESC` order, and stops.

### 2.1 The Leftmost-Prefix Rule

An index on `(A, B, C)` can serve queries filtering on:
- ✅ `(A)`
- ✅ `(A, B)`
- ✅ `(A, B, C)`
- ❌ `(B)` alone or `(C)` alone (just like you can't use a phone book sorted by `(last_name, first_name)` to look up everyone named "Rahim" without reading the whole book!). PostgreSQL 18 has an exception when `A` has few distinct values: see *skip scan* below.

Verify this on `orders_bench_cust_placed_idx (customer_id, placed_at DESC)`:

```sql
-- Leading column only (customer_id = 42): ✅ USES the composite index!
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT count(*) FROM lab.orders_bench WHERE customer_id = 42;
-- Bitmap Index Scan on orders_bench_cust_placed_idx  (0.033 ms)

-- Second column only (placed_at >= ...): ❌ IGNORES the composite index (if no standalone placed_at index)!
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT count(*) FROM lab.orders_bench
WHERE  placed_at >= timestamptz '2026-07-01 00:00+00';
-- Seq Scan on orders_bench  (11.179 ms, 1,783 buffers)
```

#### PostgreSQL 18: skip scan

PostgreSQL 18 added **skip scan** for B-tree indexes: for a condition on a later column only, it can search the index **once per distinct value of the leading column**, skipping from one value to the next, instead of reading the whole index or table. Whether that's cheaper depends on **how many distinct values the leading column has**.

With `customer_id` first (20,000 customers), the planner doesn't skip, even for a single day. The second query above is still a sequential scan on PostgreSQL 18.7 (11.6 ms, 1,783 buffers), and so is this one:

```sql
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT count(*) FROM lab.orders_bench
WHERE  placed_at >= '2026-07-01 00:00+00' AND placed_at < '2026-07-02 00:00+00';
-- Parallel Seq Scan on orders_bench  (9.2 ms, 1,783 buffers)
```

With a leading column that has **few** values, such as `status` (5 values), the same query uses the composite index:

```sql
CREATE INDEX orders_bench_status_placed_idx ON lab.orders_bench (status, placed_at);
ANALYZE lab.orders_bench;

EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT count(*) FROM lab.orders_bench
WHERE  placed_at >= '2026-07-01 00:00+00' AND placed_at < '2026-07-02 00:00+00';
```

```
 Aggregate (actual time=0.439..0.440 rows=1.00 loops=1)
   Buffers: shared hit=30 read=22
   ->  Bitmap Heap Scan on orders_bench (actual time=0.303..0.386 rows=960.00 loops=1)
         Recheck Cond: ((placed_at >= '2026-07-01 00:00:00+00'::timestamp with time zone) AND (placed_at < '2026-07-02 00:00:00+00'::timestamp with time zone))
         Heap Blocks: exact=10
         ->  Bitmap Index Scan on orders_bench_status_placed_idx (actual time=0.288..0.289 rows=960.00 loops=1)
               Index Cond: ((placed_at >= '2026-07-01 00:00:00+00'::timestamp with time zone) AND (placed_at < '2026-07-02 00:00:00+00'::timestamp with time zone))
               Index Searches: 11
               Buffers: shared hit=20 read=22
 Execution Time: 0.459 ms
```

The `Index Cond` lists only `placed_at`, and **`Index Searches: 11`** shows the skipping: 11 descents of the index for the 5 status values, instead of 1. That took **0.46 ms and 52 buffers**, against 9.2 ms for the sequential scan. An index of its own is still better:

```sql
CREATE INDEX orders_bench_placed_idx ON lab.orders_bench (placed_at);
-- the same query: Index Only Scan using orders_bench_placed_idx, Index Searches: 1, 17 buffers, 0.30 ms
```

So the leftmost-prefix rule still decides how you **design** indexes. Skip scan is a bonus for queries you didn't design for, when the leading column has few distinct values. `Index Searches` in `EXPLAIN ANALYZE` (new in PostgreSQL 18) tells you whether it happened. (Drop the two lab indexes again, `DROP INDEX lab.orders_bench_status_placed_idx, lab.orders_bench_placed_idx;`, so the rest of this lesson's plans match.)

> 💡 **Spotting redundant indexes:** Because `(customer_id, placed_at DESC)` already serves `WHERE customer_id = 42`, the standalone `orders_bench_customer_id_idx (customer_id)` from Lesson 9.1 is now **100% redundant**! Drop it (`DROP INDEX lab.orders_bench_customer_id_idx;`) so you don't pay double write and RAM costs.

### 2.2 Column order: Equality first, Sort / Range second

When designing a composite index for `WHERE customer_id = 42 AND placed_at >= '2026-06-01'`, **always put the equality column (`=`) first and the range/sort column (`>=`, `<`, `ORDER BY`) second**:

- **`(customer_id, placed_at DESC)`** ✅: jumps directly to `customer_id = 42` and scans only the matching dates for that customer.
- **`(placed_at DESC, customer_id)`** ❌: has to scan **every customer's** orders since June 1 and filter out the 19,999 other customers!

**Rule of thumb (ESR):** put **`E`quality** columns first, then **`S`ort** / **`R`ange** columns. (Between two equality columns, put the one you also query on its own first — or the more selective one.)

---

## 3. Partial indexes (`WHERE …`)

Only **3%** of rows in `lab.orders_bench` have `status = 'pending'` (~6,000 rows out of 200,000). The ops queue and payment-timeout worker constantly ask for the oldest pending orders:

```sql
SELECT id, customer_id, total_amount, placed_at
FROM   lab.orders_bench
WHERE  status = 'pending'
ORDER  BY placed_at ASC
LIMIT  20;
```

Compare a **full** composite index vs a **partial** index that only indexes `'pending'` rows:

```sql
-- Full index: indexes all 200,000 rows
CREATE INDEX orders_bench_status_placed_full_idx
    ON lab.orders_bench (status, placed_at);

-- Partial index: indexes ONLY the 6,000 pending rows!
CREATE INDEX orders_bench_pending_partial_idx
    ON lab.orders_bench (placed_at)
    WHERE status = 'pending';

ANALYZE lab.orders_bench;

SELECT pg_size_pretty(pg_relation_size('lab.orders_bench_status_placed_full_idx')) AS full_idx_size,
       pg_size_pretty(pg_relation_size('lab.orders_bench_pending_partial_idx'))    AS partial_idx_size;
```

```
 full_idx_size | partial_idx_size
---------------+------------------
 7544 kB       | 152 kB
```

**`7,544 kB` → `152 kB` — 50× smaller (98% less space)!**

And notice three huge wins:
1. **Fits easily in RAM** even when `orders` grows to 50 million rows.
2. **Zero write overhead for 97% of orders:** inserting or updating `'delivered'`, `'shipped'`, or `'cancelled'` orders never touches this index! And when a `'pending'` order becomes `'paid'`, it leaves the index.
3. **You don't even need `status` in the index key columns** — every entry in the index is already guaranteed to have `status = 'pending'`, so `(placed_at)` alone is enough!

Verify the query plan:

```sql
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT id, customer_id, total_amount, placed_at
FROM   lab.orders_bench
WHERE  status = 'pending'
ORDER  BY placed_at ASC
LIMIT  20;
```

```
 Limit (actual time=0.009..0.020 rows=20 loops=1)
   Buffers: shared hit=9
   ->  Index Scan using orders_bench_pending_partial_idx on orders_bench (actual time=0.008..0.018 rows=20 loops=1)
         Buffers: shared hit=9
 Execution Time: 0.026 ms
```

### ⚠️ Trap: the query's `WHERE` must imply the index's `WHERE`

PostgreSQL will only use `orders_bench_pending_partial_idx` when it can **prove** the query only wants rows with `status = 'pending'`:
- ✅ `WHERE status = 'pending'` → **uses partial index**
- ✅ `WHERE status = 'pending' AND total_amount > 50` → **uses partial index**
- ❌ `WHERE status IN ('pending', 'paid')` → **cannot use it** (`'paid'` rows aren't in the index!)
- ❌ `WHERE status = $1` (a generic bind parameter) → **cannot use it** unless PostgreSQL knows `$1 = 'pending'` at plan time!

### Partial `UNIQUE` indexes (a favorite PostgreSQL pattern)

You already saw partial unique indexes in Lessons 7.2 and 8.4 — they enforce uniqueness on a **subset** of rows:

```sql
-- Only one active email per active customer (soft-deleted accounts don't block re-registration!)
CREATE UNIQUE INDEX customers_active_email_uidx
    ON shop.customers (lower(email))
    WHERE is_active;
```

---

## 4. Expression (functional) indexes

What if your login endpoint searches case-insensitively with `WHERE lower(email) = 'user42000@shopnest.com'`?

Create a 50,000-row lab table `lab.customers_bench` to see what happens:

```sql
DROP TABLE IF EXISTS lab.customers_bench;
CREATE TABLE lab.customers_bench (
    id    bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    email text NOT NULL
);

INSERT INTO lab.customers_bench (email)
SELECT 'User' || g || '@ShopNest.com'
FROM   generate_series(1, 50000) AS g;

CREATE INDEX customers_bench_email_idx ON lab.customers_bench (email);
ANALYZE lab.customers_bench;
```

Query with `lower(email)` — the plain `(email)` index is **completely ignored**:

```sql
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT id, email
FROM   lab.customers_bench
WHERE  lower(email) = 'user42000@shopnest.com';
```

```
 Seq Scan on customers_bench (actual time=9.642..11.428 rows=1 loops=1)
   Filter: (lower(email) = 'user42000@shopnest.com'::text)
   Rows Removed by Filter: 49999
   Buffers: shared hit=368
 Execution Time: 11.436 ms
```

Now create an **expression index** on `(lower(email))` (note the extra parentheses around the expression!):

```sql
CREATE INDEX customers_bench_lower_email_idx
    ON lab.customers_bench (lower(email));
ANALYZE lab.customers_bench;

EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT id, email
FROM   lab.customers_bench
WHERE  lower(email) = 'user42000@shopnest.com';
```

```
 Index Scan using customers_bench_lower_email_idx on customers_bench (actual time=0.010..0.010 rows=1 loops=1)
   Index Cond: (lower(email) = 'user42000@shopnest.com'::text)
   Buffers: shared hit=4
 Execution Time: 0.018 ms
```

**`11.44 ms` (368 buffers) → `0.018 ms` (4 buffers) — 635× faster!**

### Expression index rules & traps

1. **Exact expression match:** `CREATE INDEX ... (lower(email))` only matches `WHERE lower(email) = ...`. It won't match `WHERE lower(trim(email)) = ...` or `WHERE upper(email) = ...`.
2. **Must be `IMMUTABLE`:** Just like generated columns (Lesson 6.5), PostgreSQL rejects expressions that depend on session settings:

```sql
CREATE INDEX bad_day_idx
    ON lab.orders_bench (date_trunc('day', placed_at));
-- ERROR:  functions in index expression must be marked IMMUTABLE
```

Why? `date_trunc('day', timestamptz)` depends on the session's `TIME ZONE`! Fix it by pinning a time zone (`date_trunc('day', placed_at AT TIME ZONE 'UTC')`), or better yet, keep the plain `(placed_at)` index and write sargable range queries (`placed_at >= ... AND placed_at < ...`)!
3. **JSONB scalar extraction:** Expression indexes are also super handy for indexing one hot JSONB key without a full GIN index:

```sql
CREATE INDEX products_material_idx
    ON shop.products ((attributes ->> 'material'));
```

---

## 5. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Putting the range/sort column first in a composite index `(placed_at, customer_id)` | Scans way too many index entries for `WHERE customer_id = 42 AND placed_at >= ...` | Put **Equality** columns first, **Sort / Range** columns second |
| Keeping `(customer_id)` after adding `(customer_id, placed_at DESC)` | Double write cost and wasted RAM | Drop the redundant leading-prefix index |
| Expecting `(customer_id, placed_at)` to speed up `WHERE placed_at >= ...` alone | `Seq Scan` (leftmost-prefix rule violated; PostgreSQL 18's skip scan only helps when the leading column has few distinct values, and 20,000 customers is too many) | Add a separate index on `(placed_at)` if you query by date alone |
| Indexing a 3%-true status with a full index `(status, placed_at)` | 50× bigger index + write overhead on 97% of rows | Use a **partial index** `(placed_at) WHERE status = 'pending'` |
| Querying a partial index with a bind parameter (`WHERE status = $1`) | Planner can't prove `$1 = 'pending'` and skips the partial index | Write the literal `WHERE status = 'pending'` in the query |
| Indexing `date_trunc('day', timestamptz_col)` | `ERROR: functions in index expression must be marked IMMUTABLE` | Use a sargable range on `timestamptz_col`, or pin `AT TIME ZONE 'UTC'` |
| Forgetting `ANALYZE` after creating an expression index | Bad row estimates on the expression | Always run `ANALYZE table_name;` after creating an expression index |

---

## 6. Exercises

Use `lab.orders_bench` and `lab.customers_bench`.

**Q1.** Drop `orders_bench_status_placed_full_idx` so it doesn't clutter `lab.orders_bench`, then create a partial index `orders_bench_cancelled_idx` on `(placed_at DESC) WHERE status = 'cancelled'`. Check its size with `pg_size_pretty(pg_relation_size(...))` and run `EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)` for the 10 most recent cancelled orders.

**Q2.** Test the **Equality-First** rule: temporarily create `orders_bench_placed_cust_idx` on `(placed_at, customer_id)` (range column first!) and compare its `EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)` against `orders_bench_cust_placed_idx` `(customer_id, placed_at DESC)` for:
```sql
SELECT id, total_amount
FROM   lab.orders_bench
WHERE  customer_id = 42
  AND  placed_at >= timestamptz '2026-04-01 00:00+00';
```
Which index does PostgreSQL pick? Drop `orders_bench_placed_cust_idx` afterwards.

**Q3.** On `lab.orders_bench`, write a query that asks for `WHERE status IN ('pending', 'paid') ORDER BY placed_at ASC LIMIT 20` and run `EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)`. Does it use `orders_bench_pending_partial_idx`? Why or why not?

**Q4.** On `lab.customers_bench`, test `WHERE email = 'User42000@ShopNest.com'` vs `WHERE lower(email) = 'user42000@shopnest.com'`. Which index does each query use?

**Q5.** Suppose `lab.orders_bench` needs to answer: "What is the highest-value order (`ORDER BY total_amount DESC LIMIT 1`) for customer 42?" What **single** composite index would answer this with zero sort and ~4 buffers? Create it, verify with `EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)`, then drop it.

**Q6.** Look at these three indexes on a table `t(a, b, c)`:
- `idx_1 ON t (a)`
- `idx_2 ON t (a, b)`
- `idx_3 ON t (b, a)`
Which one is 100% redundant? Why are the other two *not* redundant with each other?

**Q7.** Why does a partial index `WHERE status = 'pending'` speed up **writes** (`INSERT`/`UPDATE`) compared to a full index on `(status, placed_at)`?

**Q8. (Design)** ShopNest's `shop.orders` table has 10 million rows: 9.8M are `'delivered'`, `'cancelled'`, or `'refunded'`; only 200k are active (`'pending'`, `'paid'`, `'shipped'`). The warehouse app frequently queries `WHERE status IN ('paid', 'shipped') ORDER BY placed_at ASC LIMIT 100`. Design the smallest, fastest index for that query.

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
DROP INDEX IF EXISTS lab.orders_bench_status_placed_full_idx;

CREATE INDEX orders_bench_cancelled_idx
    ON lab.orders_bench (placed_at DESC)
    WHERE status = 'cancelled';

ANALYZE lab.orders_bench;

SELECT pg_size_pretty(pg_relation_size('lab.orders_bench_cancelled_idx'));
-- ~104 kB

EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT id, customer_id, total_amount, placed_at
FROM   lab.orders_bench
WHERE  status = 'cancelled'
ORDER  BY placed_at DESC
LIMIT  10;
-- Index Scan using orders_bench_cancelled_idx, ~4-10 buffers!
```

**A2.** PostgreSQL picks **`orders_bench_cust_placed_idx (customer_id, placed_at DESC)`** because `customer_id = 42` narrows the search to 10 rows immediately, and then walks only the subset after `2026-04-01`. `(placed_at, customer_id)` would have to scan tens of thousands of rows after `2026-04-01` across all customers!

**A3.** **No**, it cannot use `orders_bench_pending_partial_idx` because the index only contains `'pending'` rows — `'paid'` rows aren't in it at all!

**A4.**
- `WHERE email = 'User42000@ShopNest.com'` uses `customers_bench_email_idx (email)`.
- `WHERE lower(email) = 'user42000@shopnest.com'` uses `customers_bench_lower_email_idx (lower(email))`.

**A5.**
```sql
CREATE INDEX orders_bench_cust_amount_idx
    ON lab.orders_bench (customer_id, total_amount DESC);
ANALYZE lab.orders_bench;

EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT id, total_amount
FROM   lab.orders_bench
WHERE  customer_id = 42
ORDER  BY total_amount DESC
LIMIT  1;
-- Index Scan using orders_bench_cust_amount_idx, ~4 buffers, no Sort!

DROP INDEX lab.orders_bench_cust_amount_idx;
```

**A6.** **`idx_1 (a)`** is 100% redundant because `idx_2 (a, b)` already has `a` as its leftmost prefix. `idx_2 (a, b)` and `idx_3 (b, a)` are **not** redundant with each other: `idx_2` serves queries filtering on `a` alone (or `a = ? ORDER BY b`), while `idx_3` serves queries filtering on `b` alone (or `b = ? ORDER BY a`).

**A7.** Because 97% of orders are not `'pending'`, inserting or updating `'delivered'`, `'shipped'`, `'paid'`, or `'cancelled'` orders does **not** have to insert or update any entry in the partial index — saving CPU, WAL, and index bloat on almost every write.

**A8.**
```sql
CREATE INDEX orders_fulfillment_queue_idx
    ON shop.orders (placed_at ASC)
    WHERE status IN ('paid', 'shipped');
```
*(Or `(status, placed_at ASC) WHERE status IN ('paid', 'shipped')` if the app also filters by `status = 'paid'` alone!)* It indexes only the ~2% active fulfillment rows instead of all 10 million rows.

</details>

---

## Summary

- **Composite indexes `(A, B)`** follow the **leftmost-prefix rule** (serve `A` and `A, B`, not `B` alone) and **Equality → Sort / Range** column ordering. Drop redundant leading-prefix indexes!
- **PostgreSQL 18's skip scan** lets `(A, B)` serve a condition on `B` alone when `A` has **few** distinct values: `(status, placed_at)` answered a one-day query in 0.46 ms with 11 index searches, while `(customer_id, placed_at)` (20,000 customers) still meant a sequential scan. A dedicated `(placed_at)` index was faster still (0.30 ms): design indexes by the leftmost-prefix rule, and treat skip scan as a bonus.
- **Partial indexes (`WHERE …`)** index only the hot subset of rows (like `status = 'pending'`), cutting index size by up to 98% and eliminating write overhead on all other rows. The query's `WHERE` must imply the index's `WHERE`.
- **Expression indexes (`(lower(email))`)** index computed values so queries using that exact expression don't fall back to `Seq Scan`. The expression must be **`IMMUTABLE`**.
- Always check sizes with `pg_size_pretty(pg_relation_size(...))` and verify plans with `EXPLAIN (ANALYZE, BUFFERS)`.

**Next:** [Lesson 9.3: GIN, GiST, BRIN & Hash Indexes](3_gin_gist_brin_hash.md). Choosing the right non-B-Tree index — GIN for JSONB, arrays, and full-text search; GiST for ranges and geometry; BRIN for tiny indexes on 100M-row time-series logs; and Hash for exact equality.
