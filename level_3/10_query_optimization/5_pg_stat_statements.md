# Lesson 10.5: `pg_stat_statements`

> **Level:** Advanced · **Time:** about 80 minutes · **Needs:** Lessons 1.2 (`compose.yaml`), 10.1–10.4

## What you'll learn

1. Which queries to fix first: a slow-query log shows the slow ones; **`pg_stat_statements`** shows where the time goes. In one minute of ShopNest-like traffic, a query called 592 times used **61 %** of all database time, and one called 122,600 times used 1 %
2. Setting it up: `shared_preload_libraries` in `compose.yaml`, `CREATE EXTENSION` as a superuser, and who may read and reset the numbers
3. How queries are grouped (**normalization**): constants become `$1`, spacing and case don't matter, and PostgreSQL 18 folds `IN` lists of any length into one entry
4. Four rankings, by **total time**, **mean time**, **calls** and **I/O / temp files**, and what each one finds: a 7 GB-per-minute sort spill, an `OFFSET` that's fast or slow depending on the page, an N+1 at 20 calls per page, statements inside functions
5. **Proving a fix**: snapshots before and after a change. Throughput went from 985 to **2,436** transactions per second, while the total time stayed flat, and why
6. What it costs (nothing measurable here) and what it can't tell you: parameters, plans, network time. That's `auto_explain`'s and the application's job

> 🔄 This lesson changes **`compose.yaml`** (section 0) and ends Section 10 by dropping the `lab` schema (section 8).

All output is from PostgreSQL 18.7 in a Podman container (`pg_stat_statements` 1.12). The workload of section 3 ran with `pgbench`, 4 clients for 60 seconds; your counts will differ with your machine's speed, the proportions shouldn't.

---

## 0. Setup

### 0.1 Load the module at server start

`pg_stat_statements` keeps its numbers in shared memory, which is allocated when the server starts, so the module has to be in **`shared_preload_libraries`**. Add a `command:` to the `db` service in `compose.yaml` (Lesson 1.2):

```yaml
services:
  db:
    # ...image, container_name, environment, ports, volumes, healthcheck as before...
    command:
      - -c
      - shared_preload_libraries=pg_stat_statements
      - -c
      - pg_stat_statements.track=all        # also count statements run inside functions
      - -c
      - track_io_timing=on                  # time spent reading and writing blocks
```

```bash
docker compose up -d        # recreates the container with the new options; the data volume stays
```

(Lesson 15.1 adds more settings to this `command:` list, and Lesson 15.3 adds `auto_explain` to the libraries.)

### 0.2 Create the extension

The extension adds the `pg_stat_statements` view and its functions to one database. It needs a superuser:

```bash
psql -h localhost -U shopnest_app -d shopnest_dev -c "CREATE EXTENSION pg_stat_statements"
```

```
ERROR:  permission denied to create extension "pg_stat_statements"
HINT:  Must be superuser to create this extension.
```

```bash
psql -h localhost -U postgres -d shopnest_dev -c "CREATE EXTENSION pg_stat_statements"
psql -h localhost -U postgres -d shopnest_dev \
     -c "GRANT EXECUTE ON FUNCTION pg_stat_statements_reset(oid, oid, bigint, boolean) TO shopnest_app"
```

The grant lets `shopnest_app` reset the statistics, which this lesson does before each experiment (by default only superusers may).

If the module isn't preloaded, `CREATE EXTENSION` still works, but the view doesn't:

```
CREATE EXTENSION
ERROR:  pg_stat_statements must be loaded via "shared_preload_libraries"
```

Check the settings:

```sql
SHOW pg_stat_statements.max;              -- 5000
SHOW pg_stat_statements.track;            -- all
SHOW pg_stat_statements.track_planning;   -- off
```

### 0.3 The lab

Section 3 uses Lesson 10.1's tables with Lesson 10.4's feed index (`opt_orders_placed_id_idx`); re-run 10.1's section 0 and create the index if you dropped them. Add one PL/pgSQL function, to see what happens to queries inside functions:

```sql
CREATE FUNCTION lab.customer_summary(p_customer_id bigint)
RETURNS TABLE (orders bigint, revenue numeric, last_order timestamptz)
LANGUAGE plpgsql STABLE AS $$
BEGIN
    RETURN QUERY
    SELECT count(*), sum(o.total_amount), max(o.placed_at)
    FROM   lab.opt_orders o
    WHERE  o.customer_id = p_customer_id AND o.status <> 'cancelled';
END;
$$;
```

---

## 1. The ShopNest problem

ShopNest's database server is busy at peak hours, and the team has a list of suspects from Lesson 10.4: `OFFSET` pages, an N+1 page, a report that joins before aggregating. Which one first? Each fix costs a developer a day.

The first idea is a **slow-query log**: `log_min_duration_statement = '500ms'` logs every statement slower than half a second. It finds the slow ones, and only those. Consider:

| | Time per call | Calls per hour | Time per hour |
|---|---:|---:|---:|
| Query A, monthly report | 800 ms | 10 | 8 s |
| Query B, product lookup | 4 ms | 400,000 | **1,600 s** |

Query B never appears in the log, and costs the server 200 times more than query A. To choose what to fix, you need **every** query's count and total time. That's what `pg_stat_statements` records: for each distinct query, how often it ran, how long it took in total, on average, at most, how many rows it returned and how many blocks it read, written and spilled.

---

## 2. What it records

### 2.1 One entry per query shape

Reset the statistics, then run a few similar queries:

```sql
SELECT pg_stat_statements_reset();

SELECT count(*) FROM lab.opt_orders WHERE customer_id = 42;
SELECT count(*) FROM lab.opt_orders WHERE customer_id = 43;
select COUNT(*)  from lab.opt_orders   where customer_id = 44;
SELECT count(*) FROM lab.opt_orders WHERE customer_id = 45 AND status = 'paid';
SELECT count(*) FROM lab.opt_orders WHERE customer_id IN (1, 2, 3);
SELECT count(*) FROM lab.opt_orders WHERE customer_id IN (1, 2, 3, 4, 5, 6, 7);
SELECT count(*) FROM lab.opt_orders WHERE customer_id = ANY ('{1,2,3}'::bigint[]);

SELECT calls, queryid, query FROM pg_stat_statements
WHERE  query ILIKE '%opt_orders%' ORDER BY query;
```

```
 calls |       queryid        |                                   query
-------+----------------------+----------------------------------------------------------------------------
     3 |  5517361749379354514 | SELECT count(*) FROM lab.opt_orders WHERE customer_id = $1
     1 | -7332599617856864750 | SELECT count(*) FROM lab.opt_orders WHERE customer_id = $1 AND status = $2
     1 | -4189901444404056626 | SELECT count(*) FROM lab.opt_orders WHERE customer_id = ANY ($1::bigint[])
     2 | -6028606391647354403 | SELECT count(*) FROM lab.opt_orders WHERE customer_id IN ($1 /*, ... */)
```

- **Constants become placeholders** (`$1`, `$2`). The three lookups of customers 42, 43 and 44 are one entry with `calls = 3`.
- **Spacing and case don't matter**: the entry is identified by the parsed query, not its text. The text shown is the first one seen, with the constants replaced.
- **A different structure is a different entry**: the extra `AND status = $2` made a new one.
- **`IN` lists are folded** (new in PostgreSQL 18): 3 values and 7 values are the same entry, `IN ($1 /*, ... */)`. Before 18, every list length was a separate entry, and an application that built `IN` lists from user selections could fill the table with near-duplicates.
- **`queryid`** is the identity of the entry: a hash of the query's structure. It's the same across sessions and stays stable while the schema does, so you can track a query over time (section 4) or reset it alone.

One trap: a query sent **with a real parameter** (by a driver such as node-postgres, or with `PREPARE`) is a **different entry** from the same query written with a literal, though both show `$1`:

```
 calls |       queryid       |                           query
-------+---------------------+------------------------------------------------------------
    10 | 3279624876121835088 | SELECT count(*) FROM lab.opt_orders WHERE customer_id = $1     -- sent with a parameter
     1 | 5517361749379354514 | SELECT count(*) FROM lab.opt_orders WHERE customer_id = $1     -- written with 7 in the text
```

An application and a person in `psql` running "the same" query produce two rows; add them up when you compare.

### 2.2 The columns

`pg_stat_statements` has 52 columns. The ones you'll use:

| Columns | Meaning |
|---|---|
| `calls`, `rows` | Executions, and rows returned (or affected) in total |
| `total_exec_time`, `mean_exec_time`, `min_…`, `max_…`, `stddev_exec_time` | Execution time in milliseconds |
| `shared_blks_hit`, `shared_blks_read` | Buffers found in `shared_buffers`, and read from the OS (Lesson 10.1, section 7) |
| `shared_blks_dirtied`, `shared_blks_written` | Pages this query modified, and had to write out itself |
| `temp_blks_read`, `temp_blks_written` | Temporary files: spills (Lesson 10.1, section 9) |
| `shared_blk_read_time`, `temp_blk_write_time`, … | Time spent in that I/O (needs `track_io_timing`) |
| `wal_records`, `wal_fpi`, `wal_bytes` | Write-ahead log generated (Lesson 11.7) |
| `plans`, `total_plan_time`, … | Planning, only with `pg_stat_statements.track_planning = on` |
| `jit_*`, `parallel_workers_to_launch`, `parallel_workers_launched` | JIT compilation, parallel workers planned vs started |
| `userid`, `dbid`, `toplevel` | Who ran it, in which database, and whether it was a top-level statement (section 3.5) |
| `stats_since` | When this entry started counting |

All counters are **cumulative** since the entry was created or last reset. A number only means something together with the period it covers.

### 2.3 Limits and privileges

**Entries are limited**: `pg_stat_statements.max` (5,000 by default) per server. When it's full, the least-used entries are evicted, and `pg_stat_statements_info` counts it:

```sql
SELECT dealloc, stats_reset FROM pg_stat_statements_info;
```

```
 dealloc |          stats_reset
---------+-------------------------------
       0 | 2026-12-26 10:00:09.906229+00
```

A growing `dealloc` means queries are being forgotten. Usually the cause is an application that builds SQL with values pasted into the text in ways normalization can't fold, which is also an SQL injection risk (Lesson 13.4). Raise `max` (it needs a restart) after fixing that.

**Each role sees its own queries' text.** Another role sees the numbers, but not the text:

```sql
-- as report_reader, a role with no special rights
SELECT calls, userid::regrole, left(query, 50) AS query FROM pg_stat_statements ORDER BY calls DESC LIMIT 3;
```

```
 calls  |    userid    |          query
--------+--------------+--------------------------
 122600 | shopnest_app | <insufficient privilege>
  30129 | shopnest_app | <insufficient privilege>
  15066 | shopnest_app | <insufficient privilege>
```

`GRANT pg_read_all_stats TO report_reader` (as a superuser) shows the text too. Monitoring roles get that grant (Lesson 15.3); keep in mind that query text can contain data, such as values that weren't parameters.

---

## 3. Finding the expensive queries

### 3.1 A workload

To have something to rank, run a mix of the query patterns of Lesson 10.4 against the lab tables. Create these files in a `labs/pgss/` folder of your project:

`feed_keyset.sql`, the mobile feed done right:

```sql
\set g random(20, 150000)
SELECT id, customer_id, total_amount, placed_at FROM lab.opt_orders
WHERE (placed_at, id) < (timestamptz '2026-01-01 00:00+00' + :g * interval '2 minutes', :g)
ORDER BY placed_at DESC, id DESC LIMIT 20;
```

`feed_offset.sql`, the admin feed with page numbers:

```sql
\set off random(0, 7000) * 20
SELECT id, customer_id, total_amount, placed_at FROM lab.opt_orders
ORDER BY placed_at DESC, id DESC LIMIT 20 OFFSET :off;
```

`customer_page.sql`, an N+1 page of 20 customers. It repeats the last two lines for `k` = 0 to 19; generate it with a shell loop:

```bash
{ echo '\set cid random(1, 9981)'
  echo 'SELECT id, full_name, city FROM lab.opt_customers WHERE id >= :cid ORDER BY id LIMIT 20;'
  for k in $(seq 0 19); do
    echo "\\set c :cid + $k"
    echo 'SELECT id, status, total_amount, placed_at FROM lab.opt_orders WHERE customer_id = :c;'
  done; } > labs/pgss/customer_page.sql
```

The result starts like this:

```sql
\set cid random(1, 9981)
SELECT id, full_name, city FROM lab.opt_customers WHERE id >= :cid ORDER BY id LIMIT 20;
\set c :cid + 0
SELECT id, status, total_amount, placed_at FROM lab.opt_orders WHERE customer_id = :c;
-- ... 19 more pairs with :cid + 1 ... :cid + 19
```

`summary.sql`, the function:

```sql
\set cid random(1, 10000)
SELECT * FROM lab.customer_summary(:cid);
```

`top_report.sql`, Lesson 10.4's report, joining first:

```sql
SELECT c.id, c.full_name, c.city, sum(o.total_amount) AS revenue
FROM lab.opt_customers c JOIN lab.opt_orders o ON o.customer_id = c.id
WHERE o.status <> 'cancelled'
GROUP BY c.id, c.full_name, c.city ORDER BY revenue DESC, c.id LIMIT 10;
```

`export.sql`, a CSV export of all orders that someone scheduled every few seconds, with a small `work_mem`:

```sql
BEGIN;
SET LOCAL work_mem = '1MB';
SELECT id, customer_id, total_amount, placed_at FROM lab.opt_orders ORDER BY total_amount DESC, placed_at DESC;
COMMIT;
```

Copy them into the container and run them for a minute with `pgbench` (Lesson 10.4), 4 clients, each picking a script at random by weight (`@50` is 50 times as likely as `@1`):

```bash
podman cp labs/pgss shopnest-db:/tmp/
psql -h localhost -U shopnest_app -d shopnest_dev -c "SELECT pg_stat_statements_reset()"
podman exec shopnest-db pgbench -U shopnest_app -n -c 4 -j 2 -T 60 \
    -f /tmp/pgss/feed_keyset.sql@50 -f /tmp/pgss/feed_offset.sql@10 -f /tmp/pgss/customer_page.sql@10 \
    -f /tmp/pgss/summary.sql@25 -f /tmp/pgss/top_report.sql@1 -f /tmp/pgss/export.sql@1 shopnest_dev
```

```
number of transactions actually processed: 58542
latency average = 4.115 ms
tps = 971.966644 (without initial connection time)
```

### 3.2 By total time: where the server's time goes

```sql
SELECT calls,
       round(total_exec_time)                                            AS total_ms,
       round(mean_exec_time::numeric, 3)                                 AS mean_ms,
       round(100 * total_exec_time / sum(total_exec_time) OVER ())::int  AS pct,
       rows,
       left(regexp_replace(query, '\s+', ' ', 'g'), 70)                  AS query
FROM   pg_stat_statements
WHERE  dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
ORDER  BY total_exec_time DESC
LIMIT  8;
```

```
 calls  | total_ms | mean_ms | pct |   rows   |                                 query
--------+----------+---------+-----+----------+------------------------------------------------------------------------
    592 |   140655 | 237.593 |  61 | 88800000 | SELECT id, customer_id, total_amount, placed_at FROM lab.opt_orders OR
   6028 |    49273 |   8.174 |  21 |   120560 | SELECT id, customer_id, total_amount, placed_at FROM lab.opt_orders OR
    597 |    35788 |  59.946 |  16 |     5970 | SELECT c.id, c.full_name, c.city, sum(o.total_amount) AS revenue FROM
 122600 |     2192 |   0.018 |   1 |  1839000 | SELECT id, status, total_amount, placed_at FROM lab.opt_orders WHERE c
  15066 |      762 |   0.051 |   0 |    15066 | SELECT * FROM lab.customer_summary($1)
  30129 |      602 |   0.020 |   0 |   602580 | SELECT id, customer_id, total_amount, placed_at FROM lab.opt_orders WH
  15066 |      432 |   0.029 |   0 |    15066 | SELECT count(*), sum(o.total_amount), max(o.placed_at) FROM lab.opt_or
   6130 |      101 |   0.016 |   0 |   122600 | SELECT id, full_name, city FROM lab.opt_customers WHERE id >= $1 ORDER
```

**This is the ranking to fix by.** Three queries are 98 % of the database's time:

1. **The export**: 1 % of the calls, **61 %** of the time. 592 runs × 150,000 rows = 88.8 million rows sent in a minute. No user waits for it, and it takes most of the server.
2. **The `OFFSET` feed**: 21 %.
3. **The report** that joins before aggregating: 16 %.

The keyset feed, half of all page views, is 0.3 %. `pct` is computed over all the entries in the view: with `track = all`, it includes statements inside functions (section 3.5), so some time is counted twice, once in the function's entry and once in its inner statement's. Rank by `toplevel` entries only (`WHERE toplevel`) for an exact share.

### 3.3 By mean time: the slowest requests

```sql
SELECT calls, round(mean_exec_time::numeric, 2) AS mean_ms, round(min_exec_time::numeric, 2) AS min_ms,
       round(max_exec_time::numeric, 2) AS max_ms, round(stddev_exec_time::numeric, 2) AS stddev_ms,
       rows / calls AS rows_per_call, left(regexp_replace(query, '\s+', ' ', 'g'), 60) AS query
FROM   pg_stat_statements
WHERE  dbid = (SELECT oid FROM pg_database WHERE datname = current_database()) AND calls >= 100
ORDER  BY mean_exec_time DESC
LIMIT  6;
```

```
 calls | mean_ms | min_ms | max_ms | stddev_ms | rows_per_call |                            query
-------+---------+--------+--------+-----------+---------------+--------------------------------------------------------------
   592 |  237.59 | 223.36 | 324.88 |     10.84 |        150000 | SELECT id, customer_id, total_amount, placed_at FROM lab.opt
   597 |   59.95 |  55.77 |  94.43 |      4.79 |            10 | SELECT c.id, c.full_name, c.city, sum(o.total_amount) AS rev
  6028 |    8.17 |   0.01 |  32.59 |      4.91 |            20 | SELECT id, customer_id, total_amount, placed_at FROM lab.opt
 15066 |    0.05 |   0.02 |   0.94 |      0.02 |             1 | SELECT * FROM lab.customer_summary($1)
 15066 |    0.03 |   0.01 |   0.13 |      0.01 |             1 | SELECT count(*), sum(o.total_amount), max(o.placed_at) FROM
 30129 |    0.02 |   0.01 |   0.11 |      0.01 |            20 | SELECT id, customer_id, total_amount, placed_at FROM lab.opt
```

Mean time is what one user waits for. Look at the **spread** too: the report is always about 60 ms (stddev 4.8), a stable cost. The `OFFSET` feed ranges from **0.01 to 32.6 ms** for the same query text: its time depends on the parameter (the page number), which is exactly Lesson 10.4's finding. A large `max` against a small `mean` points to a parameter-dependent plan, data skew, or lock waits: that query needs a look with real parameters (section 6). `rows_per_call = 10` for a 60 ms query: much work for little result, the classic sign of a query that could be written better.

`calls >= 100` hides one-off statements (a migration, a manual `ANALYZE`) that would otherwise top the list.

### 3.4 By calls: chatty code

```sql
SELECT calls, round(mean_exec_time::numeric, 3) AS mean_ms, round(total_exec_time) AS total_ms,
       round(rows::numeric / calls, 1) AS rows_per_call, toplevel,
       left(regexp_replace(query, '\s+', ' ', 'g'), 60) AS query
FROM   pg_stat_statements
WHERE  dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
ORDER  BY calls DESC
LIMIT  6;
```

```
 calls  | mean_ms | total_ms | rows_per_call | toplevel |                            query
--------+---------+----------+---------------+----------+--------------------------------------------------------------
 122600 |   0.018 |     2192 |          15.0 | t        | SELECT id, status, total_amount, placed_at FROM lab.opt_orde
  30129 |   0.020 |      602 |          20.0 | t        | SELECT id, customer_id, total_amount, placed_at FROM lab.opt
  15066 |   0.051 |      762 |           1.0 | t        | SELECT * FROM lab.customer_summary($1)
  15066 |   0.029 |      432 |           1.0 | f        | SELECT count(*), sum(o.total_amount), max(o.placed_at) FROM
   6130 |   0.016 |      101 |          20.0 | t        | SELECT id, full_name, city FROM lab.opt_customers WHERE id >=
  6028 |   8.174 |    49273 |          20.0 | t        | SELECT id, customer_id, total_amount, placed_at FROM lab.opt
```

The most frequent query, the orders of **one** customer, ran **122,600** times, and the customer list it belongs to ran **6,130** times: exactly **20 child queries per page**. That ratio is the fingerprint of an N+1 (Lesson 10.4, section 2): a cheap query whose `calls` is a multiple of another query's.

It used **1 %** of the database's time, so the total-time ranking puts it near the bottom. That's the catch: `pg_stat_statements` measures time **inside the server**. The 21 round trips per page happen outside, and in Lesson 10.4 they made a page take 119 ms on a 2 ms network while the database worked for 2 ms. A query can be cheap for the database and expensive for users. Rank by calls too, and compare with your request counts.

### 3.5 By I/O and temp files

```sql
SELECT calls, shared_blks_hit, shared_blks_read, temp_blks_written,
       round(temp_blk_write_time::numeric, 1) AS temp_write_ms,
       left(regexp_replace(query, '\s+', ' ', 'g'), 60) AS query
FROM   pg_stat_statements
WHERE  dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
ORDER  BY temp_blks_written DESC, shared_blks_hit + shared_blks_read DESC
LIMIT  5;
```

```
 calls  | shared_blks_hit | shared_blks_read | temp_blks_written | temp_write_ms |                            query
--------+-----------------+------------------+-------------------+---------------+--------------------------------------------------------------
    592 |          814012 |                0 |            921152 |        4377.8 | SELECT id, customer_id, total_amount, placed_at FROM lab.opt
   6028 |         5550543 |              493 |                 0 |           0.0 | SELECT id, customer_id, total_amount, placed_at FROM lab.opt
 122600 |         2084154 |               46 |                 0 |           0.0 | SELECT id, status, total_amount, placed_at FROM lab.opt_orde
    597 |          872241 |                0 |                 0 |           0.0 | SELECT c.id, c.full_name, c.city, sum(o.total_amount) AS rev
  15066 |          256516 |              112 |                 0 |           0.0 | SELECT * FROM lab.customer_summary($1)
```

- **`temp_blks_written = 921,152`**: the export's sort spilled to temporary files on every run, 921,152 × 8 kB = **7 GB written in one minute**, 4.4 s of it spent writing (`track_io_timing`). On a real disk, that's the I/O budget of the whole server. `log_temp_files` (Lesson 15.1) logs each spill with its query.
- **`shared_blks_hit = 5,550,543`** for the `OFFSET` feed: 920 blocks per call to show 20 rows. Lesson 10.4's keyset version touched 4.
- Everything was a `hit` here: the lab fits in memory. On a production server, a query with high `shared_blks_read` and `shared_blk_read_time` is the one waiting for the disk.

### 3.6 Statements inside functions

With `pg_stat_statements.track = all`, the query inside `lab.customer_summary()` has its own entry, marked `toplevel = f`, with `p_customer_id` and a `$2` where the function had a literal:

```
 calls | toplevel | query
-------+----------+----------------------------------------------------------
 15066 | t        | SELECT * FROM lab.customer_summary($1)
 15066 | f        | SELECT count(*), sum(o.total_amount), max(o.placed_at)
       |          |     FROM   lab.opt_orders o
       |          |     WHERE  o.customer_id = p_customer_id AND o.status <> $2
```

With the default, `track = top`, only the first line exists, and a slow function is a black box: you know it's slow, not which of its statements. ShopNest runs much of its logic in functions and procedures (Lessons 8.1–8.4), and Lesson 17.2 relies on this setting to see inside them.

---

## 4. Proving a fix

Rankings say what to fix; after the fix, the same numbers should show it worked. Because the counters are cumulative, compare **snapshots**: copies of the view taken at known times.

```sql
CREATE TABLE lab.pgss_snapshot (
    label             text,
    taken_at          timestamptz,
    queryid           bigint,
    query             text,
    calls             bigint,
    total_exec_time   double precision,
    mean_exec_time    double precision,
    temp_blks_written bigint
);
```

The procedure, as in a deployment:

1. `SELECT pg_stat_statements_reset();`, run the workload for 60 seconds, then take the `before` snapshot:
   ```sql
   INSERT INTO lab.pgss_snapshot
   SELECT 'before', now(), queryid, left(regexp_replace(query, '\s+', ' ', 'g'), 60),
          calls, total_exec_time, mean_exec_time, temp_blks_written
   FROM   pg_stat_statements
   WHERE  dbid = (SELECT oid FROM pg_database WHERE datname = current_database()) AND toplevel;
   ```
2. Apply the fixes: keyset instead of `OFFSET` in `feed_offset.sql`, `= ANY` instead of the N+1 in `customer_page.sql`, Lesson 10.4's aggregate-first report in `top_report.sql`, and for the export an index matching its sort, so it reads in order instead of sorting:
   ```sql
   CREATE INDEX opt_orders_total_placed_idx ON lab.opt_orders (total_amount DESC, placed_at DESC);
   ```
3. Reset, run the same mix for 60 seconds, take the `after` snapshot.

Compare by query:

```sql
SELECT label, calls, round(total_exec_time) AS total_ms, round(mean_exec_time::numeric, 3) AS mean_ms,
       temp_blks_written AS temp_blks, query
FROM   lab.pgss_snapshot
WHERE  total_exec_time > 300
ORDER  BY label DESC, total_exec_time DESC;
```

```
 label  | calls  | total_ms | mean_ms | temp_blks |                            query
--------+--------+----------+---------+-----------+--------------------------------------------------------------
 before |    580 |   140698 | 242.583 |    902480 | SELECT id, customer_id, total_amount, placed_at FROM lab.opt
 before |   5982 |    49444 |   8.265 |         0 | SELECT id, customer_id, total_amount, placed_at FROM lab.opt
 before |    568 |    34767 |  61.209 |         0 | SELECT c.id, c.full_name, c.city, sum(o.total_amount) AS rev
 before | 122160 |     2237 |   0.018 |         0 | SELECT id, status, total_amount, placed_at FROM lab.opt_orde
 before |  15422 |      800 |   0.052 |         0 | SELECT * FROM lab.customer_summary($1)
 before |  30613 |      625 |   0.020 |         0 | SELECT id, customer_id, total_amount, placed_at FROM lab.opt
 after  |   1478 |   158191 | 107.031 |         0 | SELECT id, customer_id, total_amount, placed_at FROM lab.opt
 after  |   1493 |    58463 |  39.158 |         0 | WITH top AS ( SELECT customer_id, sum(total_amount) AS reven
 after  |  15052 |     4577 |   0.304 |         0 | SELECT customer_id, id, status, total_amount, placed_at FROM
 after  |  90717 |     1763 |   0.019 |         0 | SELECT id, customer_id, total_amount, placed_at FROM lab.opt
 after  |  37584 |     1575 |   0.042 |         0 | SELECT * FROM lab.customer_summary($1)
```

| | Before | After |
|---|---:|---:|
| Export, mean | 242.6 ms, 902,480 temp blocks | **107.0 ms**, no spill |
| Report, mean | 61.2 ms | **39.2 ms** |
| Feed, mean (`OFFSET` → keyset) | 8.27 ms | **0.019 ms** |
| Customer page | 1 + 20 queries | 1 + 1 query (0.30 ms) |
| pgbench throughput | 985 tps, 4.06 ms per transaction | **2,436 tps**, 1.64 ms |

Every fixed query got cheaper per call, and the same four clients completed **2.5 times as many** transactions. But look at the totals:

```sql
SELECT label, sum(calls) AS calls, round(sum(total_exec_time)) AS total_ms
FROM   lab.pgss_snapshot GROUP BY label ORDER BY label DESC;
```

```
 label  | calls  | total_ms
--------+--------+----------
 before | 183174 |   228678
 after  | 165812 |   224928
```

Almost the same total. pgbench's four clients send their next request the moment the previous one finishes, so the database is busy about 4 × 60 seconds whatever the queries cost; faster queries meant more of them, not less total time. The export shows it best: its mean halved, but it ran 2.5 times as often, so its total grew. A real shop works the other way round: requests arrive at their own pace, and faster queries leave the server idle more of the time. So compare **per-call** numbers (`mean_exec_time`, blocks per call) and **throughput**, not totals, unless the number of calls is the same. And compare over periods of the same length and the same kind of traffic: a Monday-morning snapshot against a Sunday-night one shows the traffic, not your fix.

In production, a reset at every deploy loses history. Lesson 15.3 keeps snapshots continuously instead (in Prometheus) and compares rates before and after a deploy.

---

## 5. What it costs

`pg_stat_statements` hashes each statement's structure and updates a shared entry after it runs. The cheapest possible workload, `pgbench -S` (single-row primary-key lookups, prepared, 4 clients, 15 seconds, three runs each):

| | Transactions per second |
|---|---:|
| Without `pg_stat_statements` | 164,400 – 170,300 |
| With it (`track = all`) | 165,800 – 168,100 |

No difference beyond the run-to-run noise, at 166,000 statements per second. `track_planning = on` costs more (it times planning too, and on very busy servers the shared entries of the hottest queries become a point of contention), so leave it off unless you're looking for slow planning. Every production server should run with `pg_stat_statements` loaded: the one time you need the history, it's too late to start collecting.

---

## 6. What it doesn't tell you

- **Parameters.** The entry says `WHERE customer_id = $1`, not which customer made the 32 ms `max`. 
- **Plans.** It doesn't store the plan; the plan might also differ between calls.
- **Time outside the server**: network, the application, waiting for a connection from the pool. Section 3.4's N+1 looked cheap here.
- **Single events**: one 30-second outlier is averaged into thousands of normal calls.

Two server-side tools fill the gaps:

**`log_min_duration_statement`** logs every statement slower than a threshold, with its parameters. It's a superuser-only setting (`shopnest_app` gets `permission denied to set parameter "log_min_duration_statement"`): set it for the server in Lesson 15.1, or as `postgres` in a session to try it:

```sql
SET log_min_duration_statement = '100ms';
```

**`auto_explain`** logs the **plan** of every statement slower than a threshold, as it ran. It's a library, loaded by a superuser for a session to try it (as `shopnest_app`: `access to library "auto_explain" is not allowed`):

```sql
LOAD 'auto_explain';
SET auto_explain.log_min_duration = '20ms';
SET auto_explain.log_analyze = on;
SELECT c.id, c.full_name, c.city, sum(o.total_amount) AS revenue ...;   -- the report
```

The server log (`docker compose logs db`) then contains:

```
LOG:  duration: 72.374 ms  plan:
	Query Text: SELECT c.id, c.full_name, c.city, sum(o.total_amount) AS revenue FROM lab.opt_customers c JOIN ...
	Limit  (cost=4986.98..4987.01 rows=10 width=61) (actual time=72.352..72.357 rows=10.00 loops=1)
	  ->  Sort  (cost=4986.98..5011.98 rows=10000 width=61) (actual time=72.350..72.353 rows=10.00 loops=1)
	        Sort Key: (sum(o.total_amount)) DESC, c.id
	        ->  HashAggregate  (...) (actual time=67.772..70.300 rows=9500.00 loops=1)
	              ->  Hash Join  (cost=311.00..3934.59 rows=142260 width=35) (actual time=2.360..38.720 rows=142500.00 loops=1)
	...
```

Lesson 10.1's `EXPLAIN ANALYZE`, captured when it happened, with the real parameters and cache state. Lesson 15.3 loads it permanently, next to `pg_stat_statements`.

The workflow they make together:

1. **`pg_stat_statements`**: which query, by total time, mean time, calls, I/O.
2. **`auto_explain`** / `log_min_duration_statement`: a plan and parameters for its slow calls.
3. **`EXPLAIN (ANALYZE)`** with those parameters (Lesson 10.1): why.
4. Fix it: an index (Section 9), statistics or settings (Lesson 10.3), a rewrite (Lesson 10.4).
5. **Snapshots** before and after (section 4): did it work?

---

## 7. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| `CREATE EXTENSION` without `shared_preload_libraries` | `pg_stat_statements must be loaded via "shared_preload_libraries"` | Add it to the server's settings and restart |
| Relying on a slow-query log alone | Frequent fast queries never show up (query B: 200× query A's load) | Rank `pg_stat_statements` by `total_exec_time` |
| Optimizing by `mean_exec_time` only | Fixing a rare 2 s report while a 4 ms query takes most of the server | Total time first, then mean, then calls |
| Trusting total time for N+1 | The 122,600-call query looked like 1 % | Rank by `calls`; compare with request counts; remember the network |
| Comparing totals before and after a fix | "No improvement" (228 s vs 225 s) while throughput rose 2.5× | Compare per-call numbers and throughput over equal periods |
| Default `track = top` with logic in functions | A slow function, no idea which statement | `pg_stat_statements.track = all` |
| `pct` over all entries with `track = all` | Function time counted twice | Filter `WHERE toplevel` for shares |
| No `dbid` filter on a server with several databases | Other databases' queries in your list | `dbid = (SELECT oid FROM pg_database WHERE datname = current_database())` |
| Ignoring `dealloc` | Queries forgotten as `max` overflows | Fix unparameterized SQL, then raise `pg_stat_statements.max` |
| Granting `pg_read_all_stats` widely | Query text with data visible to many roles | Only monitoring roles |
| Expecting parameter values or plans | `$1`, no plan | `log_min_duration_statement`, `auto_explain` |

---

## 8. Cleanup: the end of Section 10

The lab tables have served Lessons 10.1 to 10.5. Drop the schema with everything in it (the tables, the snapshot table, the function):

```sql
DROP SCHEMA lab CASCADE;
```

Keep `pg_stat_statements` loaded and the extension created: the following lessons use it (Lessons 11.7, 15.3, 17.2). Reset it once, so ShopNest's own queries start from zero:

```sql
SELECT pg_stat_statements_reset();
```

---

## 9. Exercises

Run them before section 8's cleanup, or re-create the lab tables.

**Q1.** Reset the statistics. Run `SELECT count(*) FROM lab.opt_orders WHERE customer_id = 42`, then the same for 43 written in lowercase with extra spaces, then `… WHERE customer_id IN (42, 43)` and `… WHERE customer_id IN (1, 2, 3, 4)`. How many entries do you expect, with how many calls each? Check.

**Q2.** In production you see two entries: query 1 with `calls = 2`, `mean_exec_time = 1800 ms`; query 2 with `calls = 120000`, `mean_exec_time = 3.5 ms`, over the same day. Which costs the server more, and by how much? Which one would a slow-query log with a 500 ms threshold show?

**Q3.** In section 3.4, how do you tell from the numbers alone that the 122,600-call query is an N+1, and on which page? What would you ask the application team to check?

**Q4.** How much data did the export of section 3.5 write to temporary files per run, and in total? Which two settings or logs would you check, and what are the two ways to fix it (one was used in section 4)?

**Q5.** After fixing one query, you want its numbers to start from zero without losing the others'. How?

**Q6.** Give the monitoring role `report_reader` the right to see all queries' text. What's the risk?

**Q7.** A colleague reads section 4's totals (228,678 ms before, 224,928 ms after) and concludes the fixes didn't help. Explain why the totals are nearly equal, and which numbers show the improvement.

**Q8.** Which column tells you which statements produce the most write-ahead log, and what do you need to set to see planning time?

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.**

```sql
SELECT pg_stat_statements_reset();
SELECT count(*) FROM lab.opt_orders WHERE customer_id = 42;
select   count(*) from lab.opt_orders where customer_id = 43;
SELECT count(*) FROM lab.opt_orders WHERE customer_id IN (42, 43);
SELECT count(*) FROM lab.opt_orders WHERE customer_id IN (1, 2, 3, 4);

SELECT calls, query FROM pg_stat_statements WHERE query ILIKE '%opt_orders%' ORDER BY query;
```

Two entries: `… WHERE customer_id = $1` with `calls = 2` (case and spacing don't count), and `… WHERE customer_id IN ($1 /*, ... */)` with `calls = 2` (PostgreSQL 18 folds lists of different lengths). Before PostgreSQL 18, the two `IN` lists would be two entries.

**A2.** Query 1: 2 × 1,800 ms = 3.6 s. Query 2: 120,000 × 3.5 ms = 420 s, **117 times** more. A 500 ms slow-query log shows only query 1. Fix query 2 first; if query 1's 1.8 s is a problem for the person waiting for it, it's a separate, smaller job.

**A3.** Its `calls` (122,600) is an exact multiple of another entry's, the customer list (6,130): 20 per page, and the page shows 20 customers. Its `rows_per_call` (15) is one customer's orders, and its text filters on one `customer_id = $1`. Ask the team to check the endpoint that renders the customer list for a loop that loads each customer's orders (lazy loading in an ORM), and to load them with one `= ANY` query or eager loading (Lesson 10.4).

**A4.** 921,152 blocks in 592 runs: 1,556 blocks per run, about **12 MB**, and **7 GB** in total in one minute. Check `log_temp_files` (logs each spill with its size and query, Lesson 15.1) and the query's plan (`external merge Disk: 6200kB` in Lesson 10.1). Fixes: more `work_mem` for that query only (`SET LOCAL`, which turns the spill into an in-memory sort), or an index matching the `ORDER BY` so there's nothing to sort (section 4: 242.6 → 107 ms, no spill). And ask whether a full export every few seconds is needed at all.

**A5.** With its `queryid`:

```sql
SELECT queryid FROM pg_stat_statements WHERE query LIKE 'SELECT id, status, total_amount, placed_at FROM lab.opt_orders%';
SELECT pg_stat_statements_reset(0, 0, 7960922574721720366);   -- userid 0 and dbid 0 mean "any"
```

The entry disappears and starts again at its next call. (`pg_stat_statements_reset(0, 0, 0, true)` resets only the min and max times of all entries.)

**A6.** As a superuser: `GRANT pg_read_all_stats TO report_reader;`. It also lets the role read other statistics views fully (`pg_stat_activity` with every session's current query). The risk is the query text: values that weren't sent as parameters (an email in a hand-written query, a token in a `SET` statement) are visible in it. Grant it to monitoring roles only, and send parameters as parameters.

**A7.** pgbench's 4 clients start a new transaction as soon as the previous one ends, so the database is busy for about 4 × 60 s in both runs: the total can't drop much, the extra capacity was spent on more transactions (2,436 per second instead of 985). The improvement shows in **mean time per call** (export 242.6 → 107 ms, report 61.2 → 39.2 ms, feed 8.27 → 0.019 ms), in **blocks per call**, and in **throughput**. With real traffic, which doesn't speed up when the database does, the totals would have dropped instead.

**A8.** `wal_bytes` (with `wal_records` and `wal_fpi`, full-page images): rank by it to find the statements that write the most (Lesson 11.7). Planning time is recorded only with `pg_stat_statements.track_planning = on`, a server setting (in `compose.yaml`'s `command:`); then `total_plan_time` and `mean_plan_time` are filled.

</details>

---

## Summary

- A slow-query log finds slow statements; **`pg_stat_statements`** finds where the time goes: every normalized query's calls, total/mean/min/max time, rows, blocks, temp files, WAL. Load it in `shared_preload_libraries` (restart), create it as a superuser, track nested statements with `pg_stat_statements.track = all`, and enable `track_io_timing`.
- **Normalization**: constants become `$1`, spacing and case don't matter, and in PostgreSQL 18 `IN` lists of any length share an entry. `queryid` identifies it. Watch `dealloc` in `pg_stat_statements_info`. Other roles see `<insufficient privilege>` instead of the text unless granted `pg_read_all_stats`.
- **Four rankings**: total time (what to fix: an export with 1 % of the calls used 61 % of the time), mean time with min/max (an `OFFSET` feed from 0.01 to 32.6 ms), calls (an N+1 at exactly 20 calls per page, only 1 % of server time but most of the page time), I/O and temp (7 GB of spill in a minute).
- **Prove fixes with snapshots** over equal periods, and compare per-call numbers and throughput: the fixed workload ran 2.5× more transactions in the same total time.
- The overhead was within noise at 166,000 statements per second. For parameters and plans, add `log_min_duration_statement` and **`auto_explain`** (Lesson 15.3).
- Section 10 ends here: `DROP SCHEMA lab CASCADE`.

🎉 **You've finished Section 10 (Query Optimization).**

**Next:** [Lesson 11.1: MVCC Explained](../11_concurrency_internals/1_mvcc_explained.md). Inside PostgreSQL's concurrency engine: row versions, `xmin` and `xmax`, snapshots, and why readers never block writers.
