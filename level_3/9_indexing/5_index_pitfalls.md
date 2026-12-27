# Lesson 9.5: Index Pitfalls (Unused Indexes, Bloat & Write Cost)

> **Level:** Advanced · **Time:** about 80 minutes · **Needs:** Lessons 9.1–9.4

## What you'll learn

1. **What indexes cost on writes**: six extra ones made a bulk import **4.1 times slower** and wrote 3.5 times the WAL, but a single checkout only 8 % slower
2. Finding **unused indexes** with `pg_stat_user_indexes`, and five ways in which `idx_scan` misleads you. One of them: after a crash the counters are 0, and `stats_reset` doesn't tell you
3. Finding **redundant indexes** with one catalog query, without its false alarms
4. **Dropping an index safely**: try it in a transaction, avoid the lock queue, keep the way back
5. **`INVALID` indexes**: which ones cost nothing, which ones grow with every write, and why `IF NOT EXISTS` hides them
6. **Index bloat**: measuring it, `REINDEX CONCURRENTLY`, and when a rebuild isn't worth it

> 🔄 This lesson creates its own tables in `lab` (`lab.orders_lean`, `lab.orders_bloated` and `lab.bench_customers`) and drops them at the end. The catalog queries work in any PostgreSQL database.

> 🧪 No migration. All outputs come from PostgreSQL 18.7 with default settings, plans from the second run. Your times will differ; sizes and page counts should be very close. Sections 5 and 6 need a second `psql` window.

---

## 0. Setup

Two identical order tables. One has only its primary key, the other has six more indexes, as they pile up over the years:

```sql
CREATE SCHEMA IF NOT EXISTS lab;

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

-- 100,000 orders to import, one per minute, from 20,000 customers
CREATE VIEW lab.new_orders AS
SELECT 1 + (g % 20000)::bigint                                      AS customer_id,
       (ARRAY['delivered','shipped','paid','pending'])[1 + (g % 4)] AS status,
       round((10 + (g % 200) * 0.75)::numeric, 2)                   AS total_amount,
       timestamptz '2026-01-01 00:00+00' + (g * interval '1 minute') AS placed_at,
       'order-ref-' || md5(g::text)                                 AS note
FROM   generate_series(1, 100000) AS g;
```

(`ob_idx1` is a bad name. So are many index names you'll find in a real database, and the queries in this lesson have to tell you what the names don't.)

---

## 1. The ShopNest problem

For two years, someone at ShopNest added an index whenever a query was slow. Nobody ever removed one. Now there are about 40 indexes that might be unnecessary, the nightly import takes too long, and backups and replicas carry gigabytes that nobody reads.

Deleting them all on a Friday afternoon would be a mistake, too. One of them may be needed only on the first of the month. The job is to find out **what they cost**, **which ones can go**, and **how to remove them without stopping the shop**.

---

## 2. What indexes cost

### 2.1 Bulk writes

Run the same import into both tables:

```sql
\timing on
INSERT INTO lab.orders_lean    (customer_id, status, total_amount, placed_at, note) SELECT * FROM lab.new_orders;
INSERT INTO lab.orders_bloated (customer_id, status, total_amount, placed_at, note) SELECT * FROM lab.new_orders;
\timing off
```

Medians of five runs, each into an empty table:

| | Time | WAL written |
|---|---:|---:|
| Primary key only | **317 ms** | 20 MB |
| Primary key + 6 indexes | **1,305 ms** | **70 MB** |

**4.1 times slower.** The WAL (the log of all changes, Lesson 11.7) matters as much: it's written to disk, archived for backups and sent to every replica.

```sql
VACUUM ANALYZE lab.orders_lean, lab.orders_bloated;

SELECT relname,
       pg_size_pretty(pg_table_size(oid))          AS table_size,
       pg_size_pretty(pg_indexes_size(oid))        AS indexes_size,
       pg_size_pretty(pg_total_relation_size(oid)) AS total_size
FROM   pg_class
WHERE  relnamespace = 'lab'::regnamespace AND relname IN ('orders_lean', 'orders_bloated')
ORDER  BY relname;
```

```
    relname     | table_size | indexes_size | total_size
----------------+------------+--------------+------------
 orders_bloated | 11 MB      | 23 MB        | 34 MB
 orders_lean    | 11 MB      | 2208 kB      | 13 MB
```

The indexes are twice as large as the table they belong to.

### 2.2 Not every index costs the same

One extra index at a time on the lean table, median of three:

| Extra index | Import | Added |
|---|---:|---:|
| none | 317 ms | |
| `placed_at` | 401 ms | 84 ms |
| `customer_id` | 410 ms | 93 ms |
| `customer_id, placed_at DESC` | 418 ms | 101 ms |
| `status` | 421 ms | 104 ms |
| `total_amount` | 468 ms | 151 ms |
| `note` | **760 ms** | **443 ms** |

`note` costs almost as much as the other five together (533 ms). Its values are long and in random order: every insert goes to a different place in the index, and comparing texts takes longer than comparing numbers. New `placed_at` values always go to the end. So when you clean up, start with indexes on long, random values: tokens, hashes, UUIDs, free text.

### 2.3 Single writes

The import isn't typical for a shop. Here's one order per transaction, with `pgbench` (5 seconds each):

| Concurrent customers | Primary key only | With 6 more indexes |
|---:|---:|---:|
| 1 | 1.62 ms | 1.75 ms |
| 8 | 3.17 ms, 2,525 orders/s | 3.44 ms, 2,328 orders/s |

**8 % slower, not 4 times.** Most of the time goes into committing: waiting until the WAL is safely on disk. That's the same with any number of indexes.

So "indexes make writes 4 times slower" is true for imports, backfills and batch updates. For a checkout, you'll hardly measure it, as long as the index pages are in the cache. When indexes grow larger than memory, each insert into a random position may have to read a page from disk first, and then it does hurt.

### 2.4 Costs you don't see in an `INSERT`

- **Updates.** An index on a column that changes prevents HOT updates, and then *every* index of the table gets a new entry. In Lesson 9.4, section 5, that made updates 5 times slower.
- **`VACUUM`** has to scan every index of the table to remove dead entries.
- **Memory.** Index pages compete with table pages for the same cache.
- **Backups and replicas.** A physical backup copies all indexes, and restoring a dump rebuilds them.
- **Planning.** The planner considers every index of a table for each query.

---

## 3. Finding unused indexes

### 3.1 `idx_scan`

PostgreSQL counts the scans of every index. Here's a small workload, the three queries that ShopNest's application really runs on this table:

```sql
-- "My Orders"
SELECT placed_at, status FROM lab.orders_bloated WHERE customer_id = 42 ORDER BY placed_at DESC LIMIT 5;
-- number of orders, on the profile page
SELECT count(*) FROM lab.orders_bloated WHERE customer_id = 42;
-- orders of one day, for the dashboard
SELECT count(*) FROM lab.orders_bloated WHERE placed_at >= '2026-02-01' AND placed_at < '2026-02-02';
```

Then ask which indexes were used. (The counters can lag by a second. Repeat the query if they're all 0.)

```sql
SELECT s.indexrelname                                 AS index_name,
       s.idx_scan,
       s.last_idx_scan::date                          AS last_used,
       pg_size_pretty(pg_relation_size(s.indexrelid)) AS size,
       i.indisunique                                  AS is_unique
FROM   pg_stat_user_indexes s
JOIN   pg_index i ON i.indexrelid = s.indexrelid
WHERE  s.relid = 'lab.orders_bloated'::regclass
ORDER  BY s.idx_scan, pg_relation_size(s.indexrelid) DESC;
```

```
     index_name      | idx_scan | last_used  |  size   | is_unique
---------------------+----------+------------+---------+-----------
 ob_idx6             |        0 |            | 8664 kB | f
 ob_idx2             |        0 |            | 4328 kB | f
 ob_idx4             |        0 |            | 3232 kB | f
 orders_bloated_pkey |        0 |            | 2208 kB | t
 ob_idx3             |        0 |            | 656 kB  | f
 ob_idx5             |        1 | 2026-12-27 | 2208 kB | f
 ob_idx1             |        2 | 2026-12-27 | 1768 kB | f
```

`last_idx_scan` (PostgreSQL 16+) is often more useful than the count. An index with 50,000 scans that was last used in March is a candidate. One with 12 scans, each on the first of a month, isn't.

Look at the two on `customer_id`: `ob_idx1` got the work, and `ob_idx2` nothing. You'll see in section 4 why that doesn't mean `ob_idx2` should go.

### 3.2 The audit query

For a whole database, leave out the indexes that enforce a rule:

```sql
SELECT s.relid::regclass                              AS table_name,
       s.indexrelname                                 AS index_name,
       s.idx_scan,
       pg_size_pretty(pg_relation_size(s.indexrelid)) AS size
FROM   pg_stat_user_indexes s
JOIN   pg_index i ON i.indexrelid = s.indexrelid
WHERE  s.idx_scan = 0
AND    s.schemaname IN ('shop', 'lab')
AND    NOT i.indisunique                 -- includes primary keys
AND    NOT i.indisexclusion
ORDER  BY pg_relation_size(s.indexrelid) DESC;
```

In my lab database, which has no `shop` tables, it returns:

```
     table_name     | index_name | idx_scan |  size
--------------------+------------+----------+---------
 lab.orders_bloated | ob_idx6    |        0 | 8664 kB
 lab.orders_bloated | ob_idx2    |        0 | 4328 kB
 lab.orders_bloated | ob_idx4    |        0 | 3232 kB
 lab.orders_bloated | ob_idx3    |        0 | 656 kB
```

This is a list of **suspects**. There are five reasons why one of them may be innocent, or why a guilty one is missing.

### 3.3 Trap 1: the index enforces a rule

`orders_bloated_pkey` had 0 scans, too. Checking for duplicates on `INSERT` looks into the index, but doesn't count as a scan. The same is true for `UNIQUE` and `EXCLUDE`: `flash_sales_no_overlap` (Lesson 6.4) can show 0 for ever, and still be the only thing that prevents overlapping sales. That's what the two conditions with `NOT` are for.

If such an index belongs to a constraint, PostgreSQL protects it:

```sql
CREATE TABLE lab.bench_customers (
    id    bigint PRIMARY KEY,
    email text CONSTRAINT bench_customers_email_key UNIQUE
);
INSERT INTO lab.bench_customers SELECT g, 'c' || g || '@example.com' FROM generate_series(1, 25000) AS g;

DROP INDEX lab.bench_customers_email_key;
```

```
ERROR:  cannot drop index lab.bench_customers_email_key because constraint bench_customers_email_key on table lab.bench_customers requires it
HINT:  You can drop constraint bench_customers_email_key on table lab.bench_customers instead.
```

A `CREATE UNIQUE INDEX` without a constraint has no such protection. It would simply be gone, and the rule with it.

### 3.4 Trap 2: the counters are younger than you think

`idx_scan = 0` means "not used since counting began". When was that?

```sql
SELECT stats_reset FROM pg_stat_database WHERE datname = current_database();
```

An empty result means that nobody has reset the statistics. It does **not** mean that they're complete. I killed the server process and started it again:

| | Sum of `idx_scan` | `stats_reset` |
|---|---:|---|
| Before | 6 | empty |
| After a clean restart | 6 | empty |
| **After a crash** | **0** | **still empty** |

PostgreSQL saves the counters on a clean shutdown. After a crash, it discards them, and the database's `stats_reset` says nothing about it. They also start at 0 after a restore, after a failover to a replica (which has only its own counters), and after a major upgrade.

So don't rely on one look. Store the numbers regularly, for example once a day, and compare them over **at least one full business cycle**, month-end closing included:

```
CREATE TABLE ops.index_usage AS
SELECT now() AS seen_at, * FROM pg_stat_user_indexes;      -- then INSERT … SELECT every day
```

As a quick check, compare the primary key's `idx_scan` on a busy table. If it's a few hundred on a shop that has been running for a year, the counters are new.

### 3.5 Trap 3: used on a replica

Each server counts its own scans. An index for the analytics team's reports can have 0 scans on the primary and thousands on the read replica (Lesson 14.3). But you can only drop it on the primary, and then it disappears everywhere. **Run the audit on every server.**

### 3.6 Trap 4: used by a foreign key

Remember Lesson 3.2: when a parent row is deleted, PostgreSQL looks for its children. Such an index may have few scans, but those matter. Delete 100 customers without orders, once with the indexes on `customer_id` and once without:

```sql
ALTER TABLE lab.orders_bloated
    ADD CONSTRAINT ob_customer_fk FOREIGN KEY (customer_id) REFERENCES lab.bench_customers;
VACUUM ANALYZE lab.bench_customers;

BEGIN;
EXPLAIN (ANALYZE, COSTS OFF, BUFFERS OFF) DELETE FROM lab.bench_customers WHERE id BETWEEN 24001 AND 24100;
DROP INDEX lab.ob_idx1, lab.ob_idx2;
EXPLAIN (ANALYZE, COSTS OFF, BUFFERS OFF) DELETE FROM lab.bench_customers WHERE id BETWEEN 24101 AND 24200;
ROLLBACK;
```

```
 Delete on bench_customers (actual time=0.077..0.077 rows=0.00 loops=1)
   ->  Index Scan using bench_customers_pkey on bench_customers (actual time=0.008..0.019 rows=100.00 loops=1)
         Index Cond: ((id >= 24001) AND (id <= 24100))
         Index Searches: 1
 Trigger for constraint ob_customer_fk: time=0.950 calls=100
 Execution Time: 1.078 ms

 Delete on bench_customers (actual time=0.064..0.064 rows=0.00 loops=1)
   ->  Index Scan using bench_customers_pkey on bench_customers (actual time=0.005..0.017 rows=100.00 loops=1)
         Index Cond: ((id >= 24101) AND (id <= 24200))
         Index Searches: 1
 Trigger for constraint ob_customer_fk: time=332.650 calls=100
 Execution Time: 332.742 ms
```

The delete itself takes a tenth of a millisecond in both. The time is in the line **`Trigger for constraint ob_customer_fk`**: without an index, each deleted customer costs a scan of all orders. That's on 100,000 orders. On 100 million, the same nightly delete would take minutes instead of milliseconds. Before you drop an index, check whether its first column is a foreign key.

### 3.7 Trap 5: scans that aren't queries

The counter also goes up when nobody runs a query on the index. Run just an `EXPLAIN`, without `ANALYZE`:

```sql
CREATE INDEX orders_lean_placed_idx ON lab.orders_lean (placed_at);
EXPLAIN SELECT * FROM lab.orders_lean WHERE placed_at > '2026-03-10 10:00';
SELECT pg_sleep(1.5);
SELECT idx_scan FROM pg_stat_user_indexes WHERE indexrelname = 'orders_lean_placed_idx';
DROP INDEX lab.orders_lean_placed_idx;
```

```
 Index Scan using orders_lean_placed_idx on orders_lean  (cost=0.29..69.81 rows=1458 width=80)
   Index Cond: (placed_at > '2026-03-10 10:00:00+00'::timestamp with time zone)

 idx_scan
----------
        1
```

One scan, although the query was never executed. When a condition is close to the end of the known values, the planner looks up the current maximum in the index to improve its estimate. So an index that no query uses can collect scans. If a count is low but not 0, look for the query itself in `pg_stat_statements` (Lesson 10.5).

> 💡 An index on an **expression** can be useful without ever being scanned, because `ANALYZE` collects statistics for the expression. With an index on `left(status, 2)`, the planner expected 25,243 rows for `left(status, 2) = 'pe'` (25,000 is right). Without it: 500. If you drop such an index and plans get worse, `CREATE STATISTICS` (Lesson 10.3) gives you the statistics without the index.

---

## 4. Finding redundant indexes

An index is redundant when another one starts with the same columns (Lesson 9.2, section 2.4). PostgreSQL doesn't warn you, not even about an exact copy. This view finds both:

```sql
CREATE VIEW lab.redundant_indexes AS
WITH idx AS (
    SELECT i.indexrelid, i.indrelid, i.indisunique, c.relam,
           i.indnkeyatts                              AS n,
           i.indnatts > i.indnkeyatts                 AS has_include,
           string_to_array(i.indkey::text, ' ')       AS cols,
           string_to_array(i.indclass::text, ' ')     AS opclasses,
           string_to_array(i.indcollation::text, ' ') AS collations,
           pg_get_expr(i.indexprs, i.indrelid)        AS expressions,
           pg_get_expr(i.indpred, i.indrelid)         AS condition
    FROM   pg_index i
    JOIN   pg_class c ON c.oid = i.indexrelid
    WHERE  i.indisvalid
)
SELECT a.indrelid::regclass   AS table_name,
       a.indexrelid::regclass AS redundant_index,
       b.indexrelid::regclass AS covered_by,
       pg_size_pretty(pg_relation_size(a.indexrelid)) AS size
FROM   idx a
JOIN   idx b ON  b.indrelid = a.indrelid
             AND b.indexrelid <> a.indexrelid
             AND b.relam = a.relam                          -- same type (btree, gin, …)
             AND b.n >= a.n
             AND b.cols[1:a.n]       = a.cols[1:a.n]        -- same leading columns
             AND b.opclasses[1:a.n]  = a.opclasses[1:a.n]
             AND b.collations[1:a.n] = a.collations[1:a.n]
             AND b.expressions IS NOT DISTINCT FROM a.expressions
             AND b.condition   IS NOT DISTINCT FROM a.condition
WHERE  NOT a.indisunique                                    -- it enforces a rule
AND    NOT a.has_include;                                   -- it may cover a query

SELECT * FROM lab.redundant_indexes WHERE table_name::text LIKE 'lab.%';
```

```
     table_name     | redundant_index | covered_by  |  size
--------------------+-----------------+-------------+---------
 lab.orders_bloated | lab.ob_idx1     | lab.ob_idx2 | 1768 kB
```

There's the pair from section 3.1. **The usage numbers alone would have led you to the wrong one**: `ob_idx2` had 0 scans. It's the only one that can replace the other, though: it finds a customer's orders *and* returns them sorted. `ob_idx1` just took the work away from it, since it's smaller.

You'll find many shorter versions of this query on the internet, which compare only the columns. They also report pairs that can't replace each other: a `hash` index and a B-tree, `(note)` and `(note text_pattern_ops)` (which serves `LIKE 'abc%'`), a full and a partial index. The conditions above exclude those.

Two things to check by eye:

- **Exact copies are reported in both directions.** Drop one, not both.
- **Sort direction isn't compared.** `(placed_at)` and `(placed_at DESC)` can replace each other, since an index can be read backwards. `(a, b)` and `(a, b DESC)` can't (Lesson 9.2, section 2.3).

---

## 5. Dropping an index safely

The plan for `lab.orders_bloated`: `ob_idx6`, `ob_idx4` and `ob_idx3` are unused, `ob_idx1` is redundant.

### 5.1 Try it first

DDL is transactional, so you can drop an index, look at the plan, and undo it:

```sql
BEGIN;
DROP INDEX lab.ob_idx1;
EXPLAIN (ANALYZE) SELECT count(*) FROM lab.orders_bloated WHERE customer_id = 42;
ROLLBACK;
```

```
 Aggregate  (cost=4.52..4.53 rows=1 width=8) (actual time=0.005..0.005 rows=1.00 loops=1)
   Buffers: shared hit=4
   ->  Index Only Scan using ob_idx2 on orders_bloated  (cost=0.42..4.50 rows=5 width=0) (actual time=0.003..0.004 rows=5.00 loops=1)
         Index Cond: (customer_id = 42)
         Heap Fetches: 0
         Index Searches: 1
         Buffers: shared hit=4
 Execution Time: 0.011 ms
```

`ob_idx2` takes over: 4 pages instead of 3. But do this on a **test system with production-like data, not in production**, because of what comes next.

### 5.2 `DROP INDEX` and the lock queue

`DROP INDEX` takes only a moment, but it needs an `ACCESS EXCLUSIVE` lock on the **table**. Watch what happens when a report is running. You need two more windows:

```sql
-- session A: a long report, still open
BEGIN;
SELECT count(*) FROM lab.orders_bloated;
```

```sql
-- session B: waits for A
DROP INDEX lab.ob_idx4;
```

```sql
-- session C: an ordinary customer
SET lock_timeout = '500ms';
SELECT status FROM lab.orders_bloated WHERE id = 5;
```

```
ERROR:  canceling statement due to lock timeout
```

Session A only reads, and wouldn't disturb session C. But B is waiting in the queue, and **everyone who comes after B waits behind it**, readers included. Without the `lock_timeout`, the shop stands still until the report has finished. (Lesson 11.3 explains lock queues.) Cancel B with Ctrl+C.

The same with `CONCURRENTLY`:

```sql
-- session B
DROP INDEX CONCURRENTLY lab.ob_idx6;
```

It also waits for session A. But session C reads and updates undisturbed, because it takes a much weaker lock (`SHARE UPDATE EXCLUSIVE`). When A commits, the index goes. End session A now with `COMMIT`.

The restrictions:

- It can't run inside a transaction: `DROP INDEX CONCURRENTLY cannot run inside a transaction block`. So it needs its own migration file, run without `-1`.
- One index per command: `DROP INDEX CONCURRENTLY does not support dropping multiple objects`.
- It doesn't work for an index that belongs to a constraint. That needs `ALTER TABLE … DROP CONSTRAINT`.
- If it's cancelled while waiting, it leaves an `INVALID` index (section 6).

### 5.3 Keep the way back

Save the definition before you drop anything. Afterwards, nobody remembers it:

```sql
SELECT pg_get_indexdef(indexrelid) || ';' AS undo
FROM   pg_index
WHERE  indexrelid IN ('lab.ob_idx1'::regclass, 'lab.ob_idx3'::regclass, 'lab.ob_idx4'::regclass);
```

```
                                  undo

 CREATE INDEX ob_idx1 ON lab.orders_bloated USING btree (customer_id);
 CREATE INDEX ob_idx3 ON lab.orders_bloated USING btree (status);
 CREATE INDEX ob_idx4 ON lab.orders_bloated USING btree (total_amount);
```

Then drop them:

```sql
DROP INDEX CONCURRENTLY IF EXISTS lab.ob_idx4;
DROP INDEX CONCURRENTLY lab.ob_idx3;
DROP INDEX CONCURRENTLY lab.ob_idx1;
```

One at a time, on a live system with some days in between. If something gets slow, you know which one it was. Dropping takes a moment, but **building it again on a large table can take an hour**, during which the query is slow.

### 5.4 What it was worth

| | Import of 100,000 orders | WAL | Indexes |
|---|---:|---:|---:|
| 7 indexes | 1,305 ms | 70 MB | 23 MB |
| **3 indexes** (primary key, `ob_idx2`, `ob_idx5`) | **504 ms** | **35 MB** | **8.7 MB** |

(Measured as in section 2.1, on a table without the foreign key from section 3.6, whose check adds time to every variant.) 2.6 times faster, half the WAL, and each of the application's three queries still has its index.

---

## 6. `INVALID` indexes

`CREATE INDEX CONCURRENTLY` works in several steps and several transactions. When it fails, it can't undo the ones that are finished. The index stays behind, marked as `INVALID`.

### 6.1 The one that costs almost nothing

```sql
CREATE UNIQUE INDEX CONCURRENTLY ob_total_uidx ON lab.orders_bloated (total_amount);
```

```
ERROR:  could not create unique index "ob_total_uidx"
DETAIL:  Key (total_amount)=(84.25) is duplicated.
```

A mistake, of course: amounts aren't unique. But look at what's left:

```sql
SELECT indexrelid::regclass AS index_name, indisvalid, indisready,
       pg_size_pretty(pg_relation_size(indexrelid)) AS size
FROM   pg_index
WHERE  NOT indisvalid;
```

```
    index_name     | indisvalid | indisready |  size
-------------------+------------+------------+---------
 lab.ob_total_uidx | f          | f          | 0 bytes
```

`indisvalid = f`: no query will use it. `indisready = f`: writes don't maintain it either, and it stays at 0 bytes. It isn't entirely free. Its column still counts as indexed, so updates of `total_amount` can't be HOT: in a test with 10,000 updates, the HOT count went from 10,000 to **0** because of an empty, broken index.

### 6.2 The one that grows

The other case is a build that's cancelled near the end. Its last step waits for all transactions that still use an older snapshot, such as a running `pg_dump`. In another window:

```sql
-- session A: like pg_dump
BEGIN ISOLATION LEVEL REPEATABLE READ;
SELECT count(*) FROM lab.orders_lean;
```

It doesn't even touch the same table. Now build an index with a timeout, as migration tools do:

```sql
SET statement_timeout = '3s';
CREATE INDEX CONCURRENTLY ob_total_idx ON lab.orders_bloated (total_amount, id);
RESET statement_timeout;
```

```
ERROR:  canceling statement due to statement timeout
```

End session A with `COMMIT`. Then import some more orders and look again:

```sql
SELECT pg_size_pretty(pg_relation_size('lab.ob_total_idx')) AS before_import;
INSERT INTO lab.orders_bloated (customer_id, status, total_amount, placed_at, note) SELECT * FROM lab.new_orders;

SELECT indexrelid::regclass AS index_name, indisvalid, indisready,
       pg_size_pretty(pg_relation_size(indexrelid)) AS size
FROM   pg_index
WHERE  NOT indisvalid;
```

```
 before_import
---------------
 3104 kB

    index_name     | indisvalid | indisready |  size
-------------------+------------+------------+---------
 lab.ob_total_uidx | f          | f          | 0 bytes
 lab.ob_total_idx  | f          | t          | 9328 kB
```

`indisready = t`: this one is complete, **every write maintains it, and no query may use it**. All of the cost, none of the benefit.

### 6.3 `IF NOT EXISTS` hides it

The migration failed, so someone makes it repeatable and runs it again:

```sql
CREATE INDEX CONCURRENTLY IF NOT EXISTS ob_total_idx ON lab.orders_bloated (total_amount, id);
```

```
NOTICE:  relation "ob_total_idx" already exists, skipping
```

Success, says the migration tool. But `IF NOT EXISTS` checks only the **name**, and the broken index has it. In a repeatable migration, drop first:

```sql
DROP INDEX CONCURRENTLY IF EXISTS lab.ob_total_idx;
CREATE INDEX CONCURRENTLY ob_total_idx ON lab.orders_bloated (total_amount, id);
```

`REINDEX INDEX CONCURRENTLY lab.ob_total_idx` repairs it as well. For the `UNIQUE` index of section 6.1, neither helps until the duplicates are gone.

A cancelled `REINDEX CONCURRENTLY` leaves an invalid index, too, with the suffix `_ccnew` (or `_ccold`). The original keeps working. Drop the one with the suffix.

Put the query from section 6.1 into your monitoring. It should always return nothing. Now clean up:

```sql
DROP INDEX CONCURRENTLY lab.ob_total_uidx;
DROP INDEX CONCURRENTLY lab.ob_total_idx;
```

---

## 7. Index bloat

### 7.1 Pages that empty, but don't disappear

The table now contains each order twice. Start again from 100,000, and install `pgstattuple`, which looks inside an index. The functions need a superuser, so run the blocks marked `-- as postgres` in a second window (`psql -U postgres`, same database):

```sql
TRUNCATE lab.orders_bloated;
INSERT INTO lab.orders_bloated (customer_id, status, total_amount, placed_at, note) SELECT * FROM lab.new_orders;
VACUUM ANALYZE lab.orders_bloated;
```

```sql
-- as postgres
CREATE EXTENSION IF NOT EXISTS pgstattuple;

SELECT x::regclass AS index_name, pg_size_pretty(index_size) AS size, leaf_pages, avg_leaf_density
FROM   unnest(ARRAY['lab.ob_idx2', 'lab.ob_idx5']) AS x, pgstatindex(x);
```

```
 index_name  |  size   | leaf_pages | avg_leaf_density
-------------+---------+------------+------------------
 lab.ob_idx2 | 4328 kB |        537 |            64.21
 lab.ob_idx5 | 2208 kB |        274 |            89.78
```

`avg_leaf_density` says how full the leaf pages are, in percent. `ob_idx5` (`placed_at`) grew at its end and is packed to 90 %, the default `fillfactor`. `ob_idx2` got its entries in random places. When a page is full, it's split into two half-full ones, so after a while such an index is **about 65 to 70 % full. That's normal, not bloat.**

Now archive old orders, but keep every fifth, for instance because of open disputes:

```sql
DELETE FROM lab.orders_bloated WHERE id % 5 <> 0;
VACUUM ANALYZE lab.orders_bloated;
```

```sql
-- as postgres
SELECT x::regclass AS index_name, pg_size_pretty(index_size) AS size, leaf_pages, avg_leaf_density
FROM   unnest(ARRAY['lab.ob_idx2', 'lab.ob_idx5']) AS x, pgstatindex(x);
```

```
 index_name  |  size   | leaf_pages | avg_leaf_density
-------------+---------+------------+------------------
 lab.ob_idx2 | 4328 kB |        537 |            13.04
 lab.ob_idx5 | 2208 kB |        274 |            18.15
```

80 % of the entries are gone, and both indexes are **exactly as large as before**. `VACUUM` removes entries, but it returns a page only when it's completely empty. With every fifth row left, none is.

### 7.2 `REINDEX CONCURRENTLY`

```sql
EXPLAIN (ANALYZE) SELECT count(*) FROM lab.orders_bloated
WHERE  placed_at >= '2026-01-15' AND placed_at < '2026-02-15';

REINDEX INDEX CONCURRENTLY lab.ob_idx2;
REINDEX INDEX CONCURRENTLY lab.ob_idx5;

EXPLAIN (ANALYZE) SELECT count(*) FROM lab.orders_bloated
WHERE  placed_at >= '2026-01-15' AND placed_at < '2026-02-15';
```

```
 Aggregate  (cost=697.17..697.18 rows=1 width=8) (actual time=0.905..0.905 rows=1.00 loops=1)
   Buffers: shared hit=125
   ->  Index Only Scan using ob_idx5 on orders_bloated  (cost=0.29..674.85 rows=8928 width=0) (actual time=0.013..0.610 rows=8928.00 loops=1)
         Index Cond: ((placed_at >= '2026-01-15 00:00:00+00'::timestamp with time zone) AND (placed_at < '2026-02-15 00:00:00+00'::timestamp with time zone))
         Heap Fetches: 0
         Index Searches: 1
         Buffers: shared hit=125
 Execution Time: 0.914 ms

 Aggregate  (cost=305.17..305.18 rows=1 width=8) (actual time=0.836..0.837 rows=1.00 loops=1)
   Buffers: shared hit=27
   ->  Index Only Scan using ob_idx5 on orders_bloated  (cost=0.29..282.85 rows=8928 width=0) (actual time=0.015..0.554 rows=8928.00 loops=1)
         Index Cond: ((placed_at >= '2026-01-15 00:00:00+00'::timestamp with time zone) AND (placed_at < '2026-02-15 00:00:00+00'::timestamp with time zone))
         Heap Fetches: 0
         Index Searches: 1
         Buffers: shared hit=27
 Execution Time: 0.844 ms
```

```sql
-- as postgres
SELECT x::regclass AS index_name, pg_size_pretty(index_size) AS size, leaf_pages, avg_leaf_density
FROM   unnest(ARRAY['lab.ob_idx2', 'lab.ob_idx5']) AS x, pgstatindex(x);
```

```
 index_name  |  size  | leaf_pages | avg_leaf_density
-------------+--------+------------+------------------
 lab.ob_idx2 | 632 kB |         77 |            89.53
 lab.ob_idx5 | 456 kB |         55 |            89.45
```

`ob_idx2` shrank to about a seventh. The query reads **27 pages instead of 125**. And its time? The same. Counting 8,928 entries takes as long as before, and pages in the cache are cheap. What you gain is **memory and disk space**. That becomes speed when the index no longer has to be read from disk.

`REINDEX` without `CONCURRENTLY` blocks all writes to the table for as long as it runs, and in my test also a plain `SELECT` by primary key: the planner wants to look at every index of the table, including the locked one. With `CONCURRENTLY`, reads and writes continue. It builds a second index next to the old one, so it needs the **disk space for both**. It can't run in a transaction, waits for older ones, and `REINDEX TABLE CONCURRENTLY` does all indexes of a table.

### 7.3 When not to rebuild

I simulated a table that always keeps the newest 50,000 to 100,000 rows: delete the oldest half, insert as many new ones, and repeat.

| Index on | After loading | After round 1 | After round 2 |
|---|---:|---:|---:|
| timestamp | 2,208 kB | 3,296 kB | 3,304 kB |
| random UUID | 4,336 kB (64 % full) | 4,368 kB | 4,400 kB (63 % full) |

**Neither keeps growing.** The pages of the oldest timestamps become completely empty and are reused. In the UUID index, new entries fill the gaps. A rebuild makes the UUID index smaller, 3,104 kB. But after 10,000 more rows it was back at 3,872 kB, because full pages have to be split again. A weekly `REINDEX` job for such an index is work for nothing.

Rebuild when:

- the density of a **large** index is far below normal (under 40 to 50 %), typically after a mass delete or a batch update,
- the deleted space won't be filled again soon.

If an index keeps growing while its table doesn't, look at why `VACUUM` can't keep up (Lesson 11.6). A `REINDEX` only treats the symptom.

> ⚠️ `pgstatindex` reads the whole index. On a 50 GB index, do it at a quiet time, or on a replica.

---

## 8. A routine for ShopNest's 40 indexes

1. **Invalid** indexes first (section 6.1). They have no benefit at all.
2. **Redundant** ones (section 4). They don't need weeks of statistics.
3. **Unused** ones (section 3.2), over a full business cycle, on **every** server. Check uniqueness, foreign keys and the age of the counters.
4. Sort by size and by write load. An unused 16 kB index on `categories` isn't worth a discussion.
5. Save the definition, `DROP INDEX CONCURRENTLY`, one at a time, and watch `pg_stat_statements`.
6. Only then look at bloat. There's no point in rebuilding an index that you're about to drop.

And for new indexes: write the query that needs it into the migration, as a comment. In two years, someone will be grateful.

---

## 9. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| An index for every column, "just in case" | Imports 4 times slower, 3.5 times the WAL | Index for queries that exist |
| Trusting an empty `stats_reset` | An important index shows `idx_scan = 0` after a crash or failover | Store the counters daily and compare |
| Auditing only the primary | The analytics reports on the replica become slow | Run the audit on every server |
| Dropping a unique index because of `idx_scan = 0` | Duplicates appear weeks later | Leave out `indisunique` and `indisexclusion` |
| Dropping the index on a foreign key column | Deleting a parent row takes seconds | Check the foreign keys first |
| Dropping the unused one of a redundant pair | The more useful index is gone | Drop the one that the other covers |
| Plain `DROP INDEX` or `REINDEX` in production | All queries on the table wait | `CONCURRENTLY` |
| `CREATE INDEX CONCURRENTLY IF NOT EXISTS` after a failure | The migration succeeds, the index stays `INVALID` | `DROP INDEX CONCURRENTLY IF EXISTS` first |
| Regular `REINDEX` of everything | Lots of WAL, and the size comes back | Only when the density is far below normal |

---

## 10. Exercises

**Q1.** Create these on `lab.orders_lean`. Which will `lab.redundant_indexes` report, and which would you drop? Decide first, then check.

```sql
CREATE INDEX q1_a ON lab.orders_lean (placed_at);
CREATE INDEX q1_b ON lab.orders_lean (placed_at, customer_id);
CREATE INDEX q1_c ON lab.orders_lean (customer_id, placed_at);
CREATE INDEX q1_d ON lab.orders_lean USING hash (customer_id);
CREATE INDEX q1_e ON lab.orders_lean (placed_at) WHERE status = 'pending';
CREATE INDEX q1_f ON lab.orders_lean (id);
```

**Q2.** `q1_f` is on the primary key's column. Why does the view report it, although it leaves out unique indexes?

**Q3.** An index has `idx_scan = 0`, 12 GB, and `stats_reset` is empty. The server's uptime is four days. What do you conclude, and what do you do?

**Q4.** After a deployment, a query is still slow, although the migration with `CREATE INDEX CONCURRENTLY IF NOT EXISTS …` reported success. The plan shows a `Seq Scan`. What do you check, and how do you fix it?

**Q5.** A colleague measures `avg_leaf_density = 66` on an index on `public_id` (a random UUID) and wants to rebuild it every Sunday. What do you say?

**Q6.** After a sprint that added five indexes to `orders`, the nightly import takes three times as long, but customers notice nothing. Explain both. How would you proceed?

**Q7.** Clean up everything this lesson created.

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.**

```sql
SELECT redundant_index, covered_by FROM lab.redundant_indexes
WHERE  table_name = 'lab.orders_lean'::regclass ORDER BY 1;
```

```
 redundant_index |      covered_by
-----------------+----------------------
 lab.q1_a        | lab.q1_b
 lab.q1_f        | lab.orders_lean_pkey
```

Drop `q1_a` (`q1_b` starts with the same column) and `q1_f`. `q1_b` and `q1_c` have the same columns in a different order and serve different queries. `q1_d` is a hash index, so the view doesn't compare it with a B-tree. You'd still drop it: `q1_c` finds a customer's orders as well (Lesson 9.3). `q1_e` is partial. It might be redundant if it hardly saves anything, but that's for you to judge.

**A2.** The view leaves out unique indexes only as the *redundant* one. They may be the one that *covers*: `orders_lean_pkey` does everything `q1_f` does. An extra index on the primary key's column is a frequent find, often because an ORM created it.

**A3.** Almost nothing. The counters may have started four days ago: a crash resets them without leaving a trace in `stats_reset`. Even with a clean restart, you don't know. Look into the server's log for "was not properly shut down", start storing the counters daily, wait for a month-end, and check the replicas. At 12 GB, it's worth the wait.

**A4.** Whether the index is valid: `SELECT indexrelid::regclass FROM pg_index WHERE NOT indisvalid`. An earlier attempt probably failed, and `IF NOT EXISTS` skipped the second one because of the name. `DROP INDEX CONCURRENTLY`, then `CREATE INDEX CONCURRENTLY` without `IF NOT EXISTS`. (If it's valid, the reasons of Lesson 9.1 remain.)

**A5.** 66 % is the normal state of an index with random values. After the rebuild it's at 90 %, and the next inserts split the full pages again. That's a lot of WAL every Sunday for an effect that's soon gone. If the random order itself is a problem, UUIDv7 solves it: its values increase (`uuidv7()`, PostgreSQL 18).

**A6.** In the import, nearly all the time is work on table and indexes, so every index shows. In a checkout, most of the time is waiting for the commit, and five more index entries hardly matter. Check the five for redundancy and use, look first at those on long or random values, and drop what isn't needed with `CONCURRENTLY`. For a large initial load, you can also drop indexes before and create them after, but not on a table that's in use.

**A7.**

```sql
DROP VIEW  lab.redundant_indexes, lab.new_orders;
DROP TABLE lab.orders_lean, lab.orders_bloated, lab.bench_customers;
```

Keep `pgstattuple` if you like: Lesson 11.6 uses it again.

</details>

---

## Summary

- Every index costs something on **every** write: six extra ones made an import **4.1 times slower** and wrote 3.5 times the WAL. Single transactions were only 8 % slower.
- `idx_scan = 0` makes an index a **suspect**, not guilty. Check constraints, foreign keys, all replicas, and how old the counters really are. **A crash resets them silently.**
- **Redundant** indexes can be found from the catalog. In a pair, the covered one goes, even if it's the one with the scans.
- In production, always use **`CONCURRENTLY`** to create, drop and rebuild. Its failures leave **`INVALID`** indexes, which `IF NOT EXISTS` then hides.
- **65 to 70 % density is normal** for random values. `REINDEX CONCURRENTLY` pays off after mass deletes, and saves space before it saves time.

🎉 **You've finished Section 9 (Indexing).**

**Next:** [Lesson 10.1: `EXPLAIN ANALYZE`: How to Read Query Plans](../10_query_optimization/1_explain_analyze.md). You've read many plans in this section. Now you'll learn to read them systematically: costs, estimates, loops, buffers and spills.
