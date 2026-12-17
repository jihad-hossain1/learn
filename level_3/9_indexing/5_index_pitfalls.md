# Lesson 9.5: Index Pitfalls (Unused Indexes, Bloat & Write Cost)

> **Level:** Advanced · **Time:** about 65 minutes · **Needs:** Lessons 9.1–9.4 (B-Tree, composite, partial, covering indexes)

## What you'll learn

1. **Write amplification:** measuring how 6 extra indexes make `INSERT`s **4× slower** and make indexes **2× larger than the table itself**
2. **Finding unused indexes** with **`pg_stat_user_indexes`** — and the **3 safety checks** you must run before dropping any index in production
3. **Finding duplicate and redundant indexes** automatically via `pg_index`
4. **Finding `INVALID` indexes** left behind by failed `CREATE INDEX CONCURRENTLY` runs
5. **Index bloat:** why B-Trees grow hollow air over time, and rebuilding them with zero downtime using **`REINDEX INDEX CONCURRENTLY`**
6. Dropping indexes safely in production with **`DROP INDEX CONCURRENTLY`**

> 🔄 This lesson uses scratch tables in `lab` (`lab.orders_lean`, `lab.orders_bloated`) and catalog queries you can run directly against any PostgreSQL database.

---

## 1. The ShopNest problem

Over two years of fast growth, engineers added an index every time a query looked slow — and never removed old ones. Now ShopNest has **40 unused or redundant indexes** across its tables:
- Bulk imports and checkouts feel sluggish.
- Disk usage and WAL volume have doubled.
- `shared_buffers` (RAM) is crowded with index pages nobody reads.

Indexes are **not free**. Every index speeds up *some* reads while slowing down *every* write on that table. Let's measure the cost and clean up the mess safely.

---

## 2. Pitfall 1: Write amplification (every index slows writes)

Compare inserting 100,000 rows into two identical tables:
- **`lab.orders_lean`:** primary key only (0 extra indexes)
- **`lab.orders_bloated`:** primary key + **6 extra indexes**

```sql
DROP TABLE IF EXISTS lab.orders_lean, lab.orders_bloated;

CREATE TABLE lab.orders_lean (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    customer_id  bigint        NOT NULL,
    status       text          NOT NULL,
    total_amount numeric(12,2) NOT NULL,
    placed_at    timestamptz   NOT NULL,
    note         text          NOT NULL
);

CREATE TABLE lab.orders_bloated (LIKE lab.orders_lean INCLUDING ALL);

CREATE INDEX ob_idx1 ON lab.orders_bloated (customer_id);
CREATE INDEX ob_idx2 ON lab.orders_bloated (customer_id, placed_at DESC);
CREATE INDEX ob_idx3 ON lab.orders_bloated (status);
CREATE INDEX ob_idx4 ON lab.orders_bloated (total_amount);
CREATE INDEX ob_idx5 ON lab.orders_bloated (placed_at);
CREATE INDEX ob_idx6 ON lab.orders_bloated (note);

\timing on
INSERT INTO lab.orders_lean (customer_id, status, total_amount, placed_at, note)
SELECT 1 + (g % 20000),
       (ARRAY['delivered','shipped','paid','pending'])[1 + (g % 4)],
       round((10 + (g % 200) * 0.75)::numeric, 2),
       timestamptz '2026-01-01 00:00+00' + (g * interval '60 seconds'),
       'order-ref-' || md5(g::text)
FROM   generate_series(1, 100000) AS g;
-- Time: 298.855 ms

INSERT INTO lab.orders_bloated (customer_id, status, total_amount, placed_at, note)
SELECT 1 + (g % 20000),
       (ARRAY['delivered','shipped','paid','pending'])[1 + (g % 4)],
       round((10 + (g % 200) * 0.75)::numeric, 2),
       timestamptz '2026-01-01 00:00+00' + (g * interval '60 seconds'),
       'order-ref-' || md5(g::text)
FROM   generate_series(1, 100000) AS g;
-- Time: 1186.827 ms (4× slower!)
\timing off
```

Now compare table size vs index size:

```sql
SELECT relname,
       pg_size_pretty(pg_table_size(oid))          AS table_size,
       pg_size_pretty(pg_indexes_size(oid))        AS indexes_size,
       pg_size_pretty(pg_total_relation_size(oid)) AS total_size
FROM   pg_class
WHERE  relnamespace = 'lab'::regnamespace
  AND  relname IN ('orders_lean', 'orders_bloated')
ORDER  BY relname;
```

```
    relname     | table_size | indexes_size | total_size
----------------+------------+--------------+------------
 orders_bloated | 11 MB      | 23 MB        | 34 MB
 orders_lean    | 11 MB      | 2208 kB      | 13 MB
```

Adding 6 indexes made writes **4× slower** (`299 ms → 1,187 ms`), tripled total disk/WAL footprint (`13 MB → 34 MB`), and made the indexes **more than 2× bigger than the table itself**! Plus, every indexed column also blocks **HOT updates** (Lesson 9.4) and adds work for `VACUUM`.

---

## 3. Pitfall 2: Unused indexes (`pg_stat_user_indexes`)

PostgreSQL tracks how many times every index has been used for a scan in **`pg_stat_user_indexes.idx_scan`**.

Run this audit query to find candidate unused indexes — **filtering out primary keys, unique indexes, and exclusion constraints**:

```sql
SELECT s.schemaname,
       s.relname      AS table_name,
       s.indexrelname AS index_name,
       s.idx_scan,
       pg_size_pretty(pg_relation_size(s.indexrelid)) AS index_size
FROM   pg_stat_user_indexes s
JOIN   pg_index i ON i.indexrelid = s.indexrelid
WHERE  s.schemaname IN ('shop', 'lab')
  AND  s.idx_scan = 0
  AND  NOT i.indisprimary
  AND  NOT i.indisunique
  AND  NOT i.indisexclusion
ORDER  BY pg_relation_size(s.indexrelid) DESC;
```

```
 schemaname |   table_name   | index_name | idx_scan | index_size
------------+----------------+------------+----------+------------
 lab        | orders_bloated | ob_idx6    |        0 | 8664 kB
 lab        | orders_bloated | ob_idx2    |        0 | 4328 kB
 lab        | orders_bloated | ob_idx4    |        0 | 3232 kB
 lab        | orders_bloated | ob_idx5    |        0 | 2208 kB
 lab        | orders_bloated | ob_idx1    |        0 | 1768 kB
 lab        | orders_bloated | ob_idx3    |        0 | 656 kB
```

### ⚠️ Three mandatory safety checks BEFORE dropping an `idx_scan = 0` index

1. **Check when stats were last reset!**
   ```sql
   SELECT datname, stats_reset FROM pg_stat_database WHERE datname = current_database();
   ```
   If `stats_reset` was yesterday (or the server was just restored), a **month-end billing report** index will show `idx_scan = 0` today — and dropping it will break billing on the 1st of next month! Wait at least one full business cycle.
2. **Check every read replica!**
   An index might have `idx_scan = 0` on the primary while being used 10,000 times a day by analytics queries on a **read replica** (Lesson 14.3). Query `pg_stat_user_indexes` on **all replicas** too!
3. **NEVER drop `UNIQUE` or `EXCLUDE` indexes** just because `idx_scan = 0` — they are enforced on every `INSERT`/`UPDATE` to protect data integrity (even if no `SELECT` scans them). That's why our query has `NOT i.indisprimary AND NOT i.indisunique AND NOT i.indisexclusion`.

---

## 4. Pitfall 3: Duplicate & redundant indexes

PostgreSQL happily lets you create **exact duplicate indexes** on the same column, or keep a leading-prefix index (`(customer_id)`) after creating `(customer_id, placed_at DESC)`.

Find both automatically with this catalog query:

```sql
SELECT i1.indrelid::regclass   AS table_name,
       i1.indexrelid::regclass AS redundant_index,
       i2.indexrelid::regclass AS covered_by
FROM   pg_index i1
JOIN   pg_index i2
  ON   i1.indrelid = i2.indrelid
 AND   i1.indexrelid <> i2.indexrelid
 AND   NOT i1.indisprimary
 AND   NOT i1.indisunique
 AND   i1.indpred IS NOT DISTINCT FROM i2.indpred
 AND   i1.indexprs IS NULL AND i2.indexprs IS NULL
 AND   (string_to_array(i2.indkey::text, ' '))[1:i1.indnkeyatts]
     = (string_to_array(i1.indkey::text, ' '))[1:i1.indnkeyatts]
 AND   i2.indnkeyatts >= i1.indnkeyatts
WHERE  i1.indrelid = 'lab.orders_bloated'::regclass;
```

```
     table_name     | redundant_index | covered_by
--------------------+-----------------+-------------
 lab.orders_bloated | lab.ob_idx1     | lab.ob_idx2
```

It immediately caught `ob_idx1 (customer_id)` being completely covered by `ob_idx2 (customer_id, placed_at DESC)`!

---

## 5. Pitfall 4: `INVALID` indexes (failed `CREATE INDEX CONCURRENTLY`)

If `CREATE INDEX CONCURRENTLY` fails midway (for example, a unique-key violation or a cancelled build), PostgreSQL does **not** remove the broken index — it leaves it behind marked **`INVALID`**:
- PostgreSQL **never uses an invalid index for reads**.
- PostgreSQL **still wastes time updating it on writes**!

Always check for invalid indexes in your monitoring:

```sql
SELECT indexrelid::regclass AS invalid_index,
       indrelid::regclass   AS table_name
FROM   pg_index
WHERE  NOT indisvalid;
```

If any show up, drop them with `DROP INDEX CONCURRENTLY <name>;` and recreate them cleanly.

---

## 6. Pitfall 5: Index bloat & `REINDEX CONCURRENTLY`

When rows are updated or deleted heavily, B-Tree pages can become sparse (full of empty space — **bloat**). Even after `VACUUM` cleans dead pointers, B-Tree pages rarely merge back together unless a page becomes 100% empty. A bloated index:
- Takes 2–5× more disk and RAM (`shared_buffers`) than it should.
- Makes range scans and Index-Only Scans read extra mostly-empty pages.

### Rebuilding a bloated index with zero downtime (PG 12+)

```sql
REINDEX INDEX CONCURRENTLY lab.ob_idx2;
```

- Builds a fresh, compact copy of the index **without blocking reads or writes**, swaps it in, and drops the bloated old one.
- Cannot run inside a `BEGIN … COMMIT` transaction block.
- Note: if you want to measure exact B-Tree leaf density (`avg_leaf_density`), install the built-in `pgstattuple` extension (`CREATE EXTENSION pgstattuple;`) and run `SELECT avg_leaf_density FROM pgstatindex('lab.ob_idx2');` (healthy freshly built B-Trees are ~90%; under ~50% on a large index means heavy bloat).

### Dropping unused indexes safely in production

Plain `DROP INDEX` takes an **`ACCESS EXCLUSIVE` lock** (briefly blocking all queries on the table — and if a long-running query is open, `DROP INDEX` queues behind it and blocks everyone behind *it*!). Always drop indexes in production with:

```sql
DROP INDEX CONCURRENTLY lab.ob_idx1;
```

---

## 7. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Adding an index to every column "just in case" | Writes slow down 3–5×, WAL spikes, RAM wasted | Index only for **proven** query patterns |
| Dropping an `idx_scan = 0` index without checking `stats_reset` or replicas | Breaks month-end reports or replica BI dashboards | Check `stats_reset`, wait a full business cycle, check all replicas |
| Dropping a `UNIQUE` or `EXCLUDE` index because `idx_scan = 0` | Duplicate emails or overlapping flash sales corrupt data | Always filter `NOT indisprimary AND NOT indisunique AND NOT indisexclusion` |
| Ignoring failed `CREATE INDEX CONCURRENTLY` builds | `INVALID` index slows writes and is never used for reads | Query `pg_index WHERE NOT indisvalid` and drop/recreate |
| Running plain `REINDEX` or `DROP INDEX` on a hot table | Blocks checkouts (`ACCESS EXCLUSIVE` lock) | Use `REINDEX INDEX CONCURRENTLY` and `DROP INDEX CONCURRENTLY` |

---

## 8. Exercises

**Q1.** Run the **unused indexes** query from section 3 against `lab.orders_bloated`, then run `SELECT count(*) FROM lab.orders_bloated WHERE status = 'pending';`, wait 1 second, and re-run the unused indexes query. Did `ob_idx3` disappear from the `idx_scan = 0` list?

**Q2.** Create a **deliberate exact duplicate** index `CREATE INDEX ob_idx5_dup ON lab.orders_bloated (placed_at);` and run the **redundant indexes** query from section 4. Does it catch `ob_idx5` / `ob_idx5_dup`?

**Q3.** Drop `lab.ob_idx1` and `lab.ob_idx5_dup` using **`DROP INDEX CONCURRENTLY`**. Remember: run them at top level (not inside `BEGIN … COMMIT`).

**Q4.** Run `REINDEX INDEX CONCURRENTLY lab.ob_idx2;` and verify it completes with zero errors. Why can't you wrap `REINDEX INDEX CONCURRENTLY` in `BEGIN … COMMIT`?

**Q5.** Check `SELECT datname, stats_reset FROM pg_stat_database WHERE datname = current_database();`. Why is this the **very first** query a DBA runs before trusting `idx_scan = 0`?

**Q6.** Suppose `shop.flash_sales` has `flash_sales_no_overlap` (an exclusion constraint from Lesson 6.4) showing `idx_scan = 0` in `pg_stat_user_indexes`. Why would dropping it be a catastrophe?

**Q7.** Clean up all Section 9 scratch tables (`DROP SCHEMA lab CASCADE;`) when you're ready — Section 10 will build its own fresh query-optimization lab!

**Q8. (Scenario)** A developer complains that `INSERT` throughput on `orders` dropped by 60% after a sprint where 5 new GIN and B-Tree indexes were added. List the 4 concrete steps you would take to diagnose and fix it without downtime.

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
SELECT count(*) FROM lab.orders_bloated WHERE status = 'pending';
-- Now re-run the unused index query: if the planner used ob_idx3, idx_scan is now 1 and it disappears!
-- (Note: on 25% selectivity 'pending' in orders_bloated, PostgreSQL may still pick Seq Scan and leave idx_scan = 0 — which proves ob_idx3 is genuinely unused!)
```

**A2.**
```sql
CREATE INDEX ob_idx5_dup ON lab.orders_bloated (placed_at);
-- Re-running the redundant-index query catches BOTH (ob_idx5 covered by ob_idx5_dup AND ob_idx5_dup covered by ob_idx5)!
```

**A3.**
```sql
DROP INDEX CONCURRENTLY lab.ob_idx1;
DROP INDEX CONCURRENTLY lab.ob_idx5_dup;
```

**A4.**
```sql
REINDEX INDEX CONCURRENTLY lab.ob_idx2;
```
`CONCURRENTLY` index operations perform multiple internal transactions (waiting for concurrent snapshots to finish) so they don't hold blocking locks — therefore PostgreSQL forbids running them inside an explicit `BEGIN … COMMIT` block.

**A5.** `idx_scan` only counts scans **since `stats_reset`**. If stats were reset recently (e.g., 2 days ago), indexes used only by weekly/monthly/quarterly jobs will still show `idx_scan = 0` even though they are critical.

**A6.** `flash_sales_no_overlap` enforces the **no-overlapping-sales** rule on every `INSERT`/`UPDATE`. Even if no `SELECT` query ever scans it (`idx_scan = 0`), dropping it removes the exclusion constraint and allows overlapping flash sales!

**A7.**
```sql
DROP SCHEMA IF EXISTS lab CASCADE;
```

**A8.**
1. Query `pg_stat_user_indexes` (across primary **and** all read replicas, after checking `stats_reset`) to find `idx_scan = 0` non-unique/non-PK/non-exclusion indexes.
2. Query `pg_index` to find exact duplicates, leading-prefix redundant indexes, and `NOT indisvalid` invalid indexes.
3. Replace any full-table indexes on rare statuses with tiny **partial indexes**, and verify whether any GIN indexes are causing write spikes (`fastupdate`).
4. Drop unnecessary indexes one by one with **`DROP INDEX CONCURRENTLY`** (zero write blocking) and monitor `INSERT` latency and WAL volume.

</details>

---

## Summary

- **Every index has a write cost:** 6 extra indexes made 100,000 inserts **4× slower** and made indexes **2× bigger than the table**.
- Find unused indexes with **`pg_stat_user_indexes`** (`idx_scan = 0`), **excluding** `indisprimary`, `indisunique`, and `indisexclusion` — and always check **`stats_reset`** and **read replicas** before dropping.
- Audit for **duplicate/redundant prefix indexes** and **`INVALID` indexes** (`pg_index WHERE NOT indisvalid`).
- Rebuild bloated indexes with **`REINDEX INDEX CONCURRENTLY`** and remove unused indexes with **`DROP INDEX CONCURRENTLY`** to avoid blocking production traffic.

🎉 **You've finished Section 9 (Indexing)!**

**Next:** [Lesson 10.1: `EXPLAIN ANALYZE` — How to Read Query Plans](../10_query_optimization/1_explain_analyze.md). Diagnosing a slow ShopNest report — reading plan trees bottom-up, startup vs total cost, `rows` vs `actual rows`, `loops`, `BUFFERS`, and `Sort` / `Hash` memory spills to disk.
