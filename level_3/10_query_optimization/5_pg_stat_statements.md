# Lesson 10.5: `pg_stat_statements`

> **Level:** Advanced · **Time:** about 55 minutes · **Needs:** Lessons 10.1–10.4 (`EXPLAIN ANALYZE`, indexing, query rewrites)

## What you'll learn

1. Why slow-query logs alone miss the **real** CPU killers (a 3 ms query called 500,000 times = 25 minutes of CPU!)
2. Enabling **`pg_stat_statements`** in Docker / `postgresql.conf` (`shared_preload_libraries`)
3. How query **normalization** works (`$1`, `$2` grouping)
4. **The 4 essential DBA queries** to find:
   - Top 10 by **total execution time** (overall CPU/load hogs)
   - Top 10 by **mean execution time** (slowest individual requests)
   - Top 10 by **call count** (hidden N+1 storms!)
   - Top 10 by **buffer reads & temp disk spills** (I/O hogs and `work_mem` spills)
5. Resetting stats cleanly after a deployment (`pg_stat_statements_reset()`) and pairing with **`log_min_duration_statement`** / **`auto_explain`**

---

## 1. The ShopNest problem

ShopNest's database CPU sits at **85%** during peak hours. You have 200 endpoints and thousands of queries — which 3 queries should you optimize *first*?

Checking only `log_min_duration_statement = '500ms'` (slow-query log) misses the biggest culprit:
- Query A takes **800 ms**, called **10 times/hour** → **8 seconds/hour** of DB time.
- Query B takes **4 ms**, called **400,000 times/hour** (an N+1 bug!) → **1,600 seconds/hour** (**200× more load than Query A**, and **never** shows up in a 500 ms slow-query log!).

**`pg_stat_statements`** is PostgreSQL's built-in flight recorder: it tracks execution counts, total/mean/max timings, row counts, and buffer I/O for **every** normalized query with almost zero overhead. Every production PostgreSQL server should have it enabled from day one.

---

## 2. Enabling `pg_stat_statements`

`pg_stat_statements` allocates shared memory at startup, so it requires **two** steps:

### Step 1: Add it to `shared_preload_libraries` (requires a restart)

**In Docker:**
```bash
docker run --name pg -e POSTGRES_PASSWORD=pass -p 5432:5432 -d postgres:18 \
  -c shared_preload_libraries=pg_stat_statements \
  -c pg_stat_statements.track=all \
  -c track_io_timing=on
```

**Or on a local PostgreSQL server (`postgresql.conf` / `ALTER SYSTEM`):**
```sql
-- Run as superuser, then restart PostgreSQL
ALTER SYSTEM SET shared_preload_libraries = 'pg_stat_statements';
ALTER SYSTEM SET pg_stat_statements.track = 'all';
ALTER SYSTEM SET track_io_timing = 'on';
```
*(Restart PostgreSQL with `sudo systemctl restart postgresql` or `docker restart pg`.)*

### Step 2: Create the extension in your database

```sql
CREATE EXTENSION IF NOT EXISTS pg_stat_statements;
```

Verify it's active:

```sql
SELECT count(*) FROM pg_stat_statements;
```

### How query normalization works

PostgreSQL automatically replaces literal constants with placeholders (`$1`, `$2`) so:
- `SELECT * FROM shop.orders WHERE customer_id = 42`
- `SELECT * FROM shop.orders WHERE customer_id = 99`

are grouped into **one single row**:
```sql
SELECT * FROM shop.orders WHERE customer_id = $1
```
with `calls = 2`!

---

## 3. The 4 essential `pg_stat_statements` queries

### 3.1 Top 10 by **total time** (biggest overall DB load — optimize these FIRST!)

```sql
SELECT calls,
       round(total_exec_time::numeric, 1) AS total_ms,
       round(mean_exec_time::numeric, 2)  AS mean_ms,
       round((100.0 * total_exec_time / nullif(sum(total_exec_time) OVER (), 0))::numeric, 1) AS pct_total,
       rows,
       left(regexp_replace(query, '\s+', ' ', 'g'), 90) AS query_snippet
FROM   pg_stat_statements
WHERE  dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
ORDER  BY total_exec_time DESC
LIMIT  10;
```

Look at **`pct_total`**: in real production systems, it's common to find **2–3 queries responsible for 60%+ of all database time**! Fixing just those 3 can cut CPU in half.

### 3.2 Top 10 by **mean time** (slowest individual user requests)

```sql
SELECT calls,
       round(mean_exec_time::numeric, 2) AS mean_ms,
       round(max_exec_time::numeric, 2)  AS max_ms,
       rows / nullif(calls, 0)           AS avg_rows,
       left(regexp_replace(query, '\s+', ' ', 'g'), 90) AS query_snippet
FROM   pg_stat_statements
WHERE  dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
  AND  calls >= 5
ORDER  BY mean_exec_time DESC
LIMIT  10;
```

### 3.3 Top 10 by **call count** (catching hidden N+1 storms!)

```sql
SELECT calls,
       round(mean_exec_time::numeric, 2)  AS mean_ms,
       round(total_exec_time::numeric, 1) AS total_ms,
       rows / nullif(calls, 0)            AS avg_rows,
       left(regexp_replace(query, '\s+', ' ', 'g'), 90) AS query_snippet
FROM   pg_stat_statements
WHERE  dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
ORDER  BY calls DESC
LIMIT  10;
```

**Classic N+1 signature:** `calls = 450,000`, `avg_rows = 1` or `2`, `mean_ms = 0.4`, querying a child table like `WHERE order_id = $1`!

### 3.4 Top 10 by **disk I/O & temp spills** (`work_mem` problems!)

```sql
SELECT calls,
       shared_blks_hit,
       shared_blks_read,
       round(100.0 * shared_blks_hit / nullif(shared_blks_hit + shared_blks_read, 0), 1) AS cache_hit_pct,
       temp_blks_written,
       left(regexp_replace(query, '\s+', ' ', 'g'), 80) AS query_snippet
FROM   pg_stat_statements
WHERE  dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
  AND (shared_blks_read > 0 OR temp_blks_written > 0)
ORDER  BY temp_blks_written DESC, shared_blks_read DESC
LIMIT  10;
```

- High **`shared_blks_read`** + low `cache_hit_pct`: missing index causing massive table scans!
- **`temp_blks_written > 0`**: `Sort` or `Hash` spilling to disk (`work_mem` too small or missing index for `ORDER BY`!).

---

## 4. Workflow: from `pg_stat_statements` to a verified fix

1. **Find the #1 offender** in `pg_stat_statements` (highest `pct_total` or `temp_blks_written`).
2. **Run `EXPLAIN (ANALYZE, BUFFERS)`** (Lesson 10.1) on that query with realistic parameters.
3. **Apply the fix** — add a composite/partial/covering index (Section 9), fix correlated stats (Lesson 10.3), or rewrite N+1 / `OFFSET` (Lesson 10.4).
4. **Reset stats** (or take a snapshot before/after) so you can prove the improvement in production:
   ```sql
   SELECT pg_stat_statements_reset();
   ```
   *(In PG 12+, you can also reset just one query or database: `SELECT pg_stat_statements_reset(userid, dbid, queryid);`.)*

### Pairing with `log_min_duration_statement` & `auto_explain`

- `pg_stat_statements` tells you **which** queries are expensive on average, but doesn't save the query plan or exact bind parameters of one slow outlier.
- Pair it with **`log_min_duration_statement = '500ms'`** (logs individual slow queries with parameters) and the built-in **`auto_explain`** module (automatically logs the full `EXPLAIN (ANALYZE, BUFFERS)` plan for any query slower than your threshold — e.g., `auto_explain.log_min_duration = '1s'`)!

---

## 5. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Running `CREATE EXTENSION pg_stat_statements` without `shared_preload_libraries` | `ERROR: pg_stat_statements must be loaded via shared_preload_libraries` | Add it to `shared_preload_libraries` and restart PostgreSQL |
| Optimizing only by `mean_exec_time` | Fixing a rare 2-second admin report while a 3 ms N+1 query burns 70% of CPU | Always check **`total_exec_time` (`pct_total`)** and **`calls`** first |
| Leaving `pg_stat_statements.max` at 5,000 on an app with huge dynamic SQL | Useful queries get evicted (`dealloc` count climbs) | Increase `pg_stat_statements.max = 10000` and fix unparameterized dynamic SQL |
| Forgetting to filter `WHERE dbid = ...` on a multi-database server | Mixing stats from other databases on the same cluster | Filter by `current_database()`'s `oid` |
| Expecting `pg_stat_statements` to show exact parameter values | Only shows `$1`, `$2` | Pair with `log_min_duration_statement` or `auto_explain` |

---

## 6. Exercises

**Q1.** Check whether `pg_stat_statements` is loaded on your PostgreSQL instance (`SHOW shared_preload_libraries;`). If not, restart your Docker container with `-c shared_preload_libraries=pg_stat_statements` and run `CREATE EXTENSION IF NOT EXISTS pg_stat_statements;`.

**Q2.** Reset stats with `SELECT pg_stat_statements_reset();`, then run the exact same query on `lab.opt_orders` 3 times with **different** `customer_id`s (`42`, `43`, `44`). Query `pg_stat_statements` and verify that all 3 collapsed into **1 row** with `calls = 3` and `$1`!

**Q3.** Run a heavy sort with `SET LOCAL work_mem = '512kB';` on `lab.opt_orders`, then run the **I/O & temp spills** query from section 3.4. Confirm `temp_blks_written > 0` flags your query immediately!

**Q4.** You open `pg_stat_statements` on ShopNest production and see two queries:
- Query 1: `calls = 2`, `mean_exec_time = 1800 ms`, `total_exec_time = 3600 ms`
- Query 2: `calls = 120000`, `mean_exec_time = 3.5 ms`, `total_exec_time = 420000 ms`
Which one is hurting your server's CPU more right now, and by how many times?

**Q5.** Clean up `lab.opt_customers` and `lab.opt_orders` (`DROP SCHEMA IF EXISTS lab CASCADE;`) once you're done with Section 10!

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
SHOW shared_preload_libraries;
CREATE EXTENSION IF NOT EXISTS pg_stat_statements;
```

**A2.**
```sql
SELECT pg_stat_statements_reset();
SELECT count(*) FROM lab.opt_orders WHERE customer_id = 42;
SELECT count(*) FROM lab.opt_orders WHERE customer_id = 43;
SELECT count(*) FROM lab.opt_orders WHERE customer_id = 44;

SELECT calls, query
FROM   pg_stat_statements
WHERE  query LIKE '%opt_orders%';
-- calls = 3 | SELECT count(*) FROM lab.opt_orders WHERE customer_id = $1
```

**A3.**
```sql
BEGIN;
SET LOCAL work_mem = '512kB';
SELECT id FROM lab.opt_orders ORDER BY total_amount DESC, placed_at DESC;
ROLLBACK;
-- Now run section 3.4's query: your ORDER BY query appears at the top with temp_blks_written > 0!
```

**A4.** **Query 2** (`420,000 ms` = 7 minutes of DB time vs `3,600 ms` = 3.6 seconds) is consuming **116× more total database time** than Query 1! Always check `total_exec_time`, not just `mean_exec_time`.

**A5.**
```sql
DROP SCHEMA IF EXISTS lab CASCADE;
```

</details>

---

## Summary

- Enable **`pg_stat_statements`** (via `shared_preload_libraries` + `CREATE EXTENSION`) on every production PostgreSQL server.
- Rank queries by **`total_exec_time`** (biggest overall load), **`mean_exec_time`** (slowest requests), **`calls`** (N+1 storms), and **`temp_blks_written` / `shared_blks_read`** (disk spills & missing indexes).
- Pair `pg_stat_statements` with **`log_min_duration_statement`** and **`auto_explain`** to capture exact parameters and plans for outlier slow queries.

🎉 **You've finished Section 10 (Query Optimization)!**

**Next:** [Lesson 11.1: MVCC Explained](../11_concurrency_internals/1_mvcc_explained.md). Inside PostgreSQL's concurrency engine — tuple versions, `xmin`/`xmax`, snapshots, and why readers never block writers (and writers never block readers).
