# Lesson 11.6: VACUUM, Autovacuum & Bloat

> **Level:** Advanced · **Time:** about 80 minutes · **Needs:** Lessons 9.4 (Visibility Map, `Heap Fetches`), 9.5 (`REINDEX CONCURRENTLY`), 11.1 (dead tuples, the long-transaction trap, XIDs)

## What you'll learn

1. Exactly what **`VACUUM`** does: removing dead tuples, the **free space map**, the **visibility map**, freezing, and truncating
2. Measuring **bloat** with `pg_stat_user_tables` and the **`pgstattuple`** extension
3. **`VACUUM` vs `VACUUM FULL`**: why the first never shrinks the file and the second locks the table
4. How **autovacuum** decides when to run, why the defaults fail on **big** tables, and how to tune it **per table**
5. **HOT updates** and **`fillfactor`**: avoiding dead index entries in the first place
6. What **stops** `VACUUM` from cleaning up, and how to find it
7. **XID wraparound**: freezing, `autovacuum_freeze_max_age`, and the monitoring query every production database needs

> 🧪 No migration. You'll build a 300,000-row lab table, `lab.bloat_orders`. `pgstattuple` needs a superuser (or the `pg_stat_scan_tables` role), so connect as `postgres` to `shopnest_dev` for the lab.

---

## 0. Setup: a bloated orders table

```sql
CREATE EXTENSION IF NOT EXISTS pgstattuple;
CREATE SCHEMA IF NOT EXISTS lab;

DROP TABLE IF EXISTS lab.bloat_orders;
CREATE TABLE lab.bloat_orders (
    id           bigint        GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    customer_id  bigint        NOT NULL,
    status       text          NOT NULL,
    total_amount numeric(12,2) NOT NULL,
    note         text,
    placed_at    timestamptz   NOT NULL
) WITH (autovacuum_enabled = off);   -- lab only: we'll vacuum by hand

INSERT INTO lab.bloat_orders (customer_id, status, total_amount, note, placed_at)
SELECT 1 + (g % 10000),
       CASE WHEN g % 100 < 80 THEN 'delivered'
            WHEN g % 100 < 95 THEN 'paid'
            ELSE 'cancelled' END,
       round((15 + (g % 250) * 0.85)::numeric, 2),
       repeat('x', 60),
       timestamptz '2025-01-01 00:00+00' + g * interval '2 minutes'
FROM   generate_series(1, 300000) AS g;

CREATE INDEX bloat_orders_customer_idx ON lab.bloat_orders (customer_id);
VACUUM ANALYZE lab.bloat_orders;

SELECT pg_size_pretty(pg_table_size('lab.bloat_orders'))   AS table_size,
       pg_size_pretty(pg_indexes_size('lab.bloat_orders')) AS indexes_size;
```

```
 table_size | indexes_size
------------+--------------
 38 MB      | 8840 kB
```

---

## 1. The ShopNest problem

Two years in, the DBA dashboard says the `orders` table is **10 GB**. A `count(*)` says it holds 4 million rows, which should be about **1 GB**. Every report that scans `orders` reads ten times more pages than it needs to, backups take longer, and the index-only scans from Lesson 9.4 show huge `Heap Fetches`.

What happened:

- A nightly job **deletes** old cancelled and abandoned orders.
- Every order is **updated** 4–6 times (`pending → paid → shipped → delivered`, plus `updated_at` from the Lesson 8.3 trigger). Each update leaves a dead tuple (Lesson 11.1).
- **Autovacuum** is on, with default settings that were designed for small tables.
- Once, an analytics session sat **`idle in transaction`** over a long weekend.

That gap between file size and live data is **bloat**. This lesson shows how to measure it, how to get rid of it, and how to tune things so it doesn't come back.

---

## 2. What `VACUUM` does

Plain `VACUUM` (no `FULL`) runs **alongside** normal traffic. It takes a `SHARE UPDATE EXCLUSIVE` lock (Lesson 11.3), which blocks only DDL and other vacuums. On each table it:

1. **Removes dead tuples** that no snapshot can still see (Lesson 11.1), from the heap **and** from every index.
2. Records the freed space in the **Free Space Map (FSM)**, so future `INSERT`s and `UPDATE`s reuse it instead of growing the file.
3. Updates the **Visibility Map**: pages with only live, all-visible tuples are marked, so index-only scans can skip them (Lesson 9.4) and the next `VACUUM` can skip them too.
4. **Freezes** old tuples, so XID wraparound can't make them look like they're from the future (section 8).
5. **Truncates** completely empty pages **at the end** of the file (only there), and gives that space back to the operating system.

What it does **not** do: move live rows around to compact the table. A table that's 90 % empty space after `VACUUM` stays the same size on disk, just with lots of reusable room.

> 💡 `ANALYZE` (Lesson 10.3) is a separate job: it refreshes the planner's statistics. `VACUUM ANALYZE` does both. Autovacuum runs each one when it's needed.

---

## 3. Measuring bloat

### 3.1 Quick check: `pg_stat_user_tables`

Delete the oldest 90 % of orders, as a cleanup job would:

```sql
DELETE FROM lab.bloat_orders WHERE id <= 270000;
-- DELETE 270000

SELECT n_dead_tup, last_vacuum, last_autovacuum
FROM   pg_stat_user_tables
WHERE  relid = 'lab.bloat_orders'::regclass;
```

```
 n_dead_tup |          last_vacuum          | last_autovacuum
------------+-------------------------------+-----------------
     270000 | 2026-12-17 18:00:11.001032+06 |
```

```sql
SELECT pg_size_pretty(pg_table_size('lab.bloat_orders')) AS table_size;   -- 38 MB
```

`n_dead_tup` is an **estimate** maintained by the statistics system. It's cheap and good enough for dashboards. (Statistics are sent in batches, so a just-finished statement can take up to a second to show. In PostgreSQL 15+ you can call `SELECT pg_stat_force_next_flush();` in your own session first.)

### 3.2 Exact numbers: `pgstattuple`

`pgstattuple(table)` reads **every page** and reports exactly what's in it:

```sql
SELECT table_len, tuple_count, tuple_percent,
       dead_tuple_count, dead_tuple_percent, free_percent
FROM   pgstattuple('lab.bloat_orders');
```

```
 table_len | tuple_count | tuple_percent | dead_tuple_count | dead_tuple_percent | free_percent
-----------+-------------+---------------+------------------+--------------------+--------------
  40296448 |       30000 |          9.52 |           270000 |              85.71 |         1.45
```

Only **9.5 %** of the 38 MB is live data. **85.7 %** is dead tuples.

> ⚠️ `pgstattuple` reads the whole table: on a 10 GB table that's 10 GB of I/O. Use **`pgstattuple_approx(table)`** in production. It skips pages the visibility map says are all-visible and estimates the rest.

---

## 4. `VACUUM` vs `VACUUM FULL`

### 4.1 Plain `VACUUM`

```sql
VACUUM (VERBOSE) lab.bloat_orders;
```

```
INFO:  vacuuming "lab11.lab.bloat_orders"
INFO:  launched 1 parallel vacuum worker for index vacuuming (planned: 1)
INFO:  finished vacuuming "lab11.lab.bloat_orders": index scans: 1
pages: 0 removed, 4919 remain, 4428 scanned (90.02% of total)
tuples: 270000 removed, 29994 remain, 0 are dead but not yet removable
removable cutoff: 103151, which was 0 XIDs old when operation ended
index scan needed: 4427 pages from table (90.00% of total) had 270000 dead item identifiers removed
index "bloat_orders_pkey": pages: 825 in total, 739 newly deleted, 739 currently deleted, 0 reusable
index "bloat_orders_customer_idx": pages: 280 in total, 0 newly deleted, 0 currently deleted, 0 reusable
…
Time: 53.985 ms
```

How to read it:

- `tuples: 270000 removed`: all the dead tuples are gone. (`29994 remain` is VACUUM's estimate of the 30,000 live rows.)
- `pages: 0 removed, 4919 remain`: **no** pages were given back. The live rows (ids 270,001–300,000) sit in the **last** pages of the file, so there's no empty tail to truncate.
- `index scans: 1`: the indexes were scanned once to remove the dead entries.

```
 table_size | indexes_size
------------+--------------
 38 MB      | 8840 kB
```

```
 table_len | tuple_count | tuple_percent | dead_tuple_count | dead_tuple_percent | free_percent
-----------+-------------+---------------+------------------+--------------------+--------------
  40296448 |       30000 |          9.52 |                0 |                  0 |        89.79
```

Still **38 MB**. The dead tuples turned into **89.8 % free space**, which new orders will fill before the file grows again. For a table that keeps receiving inserts, that's fine: the bloat stops growing. For a table that will **stay** small (like here, after deleting 90 % for good), the space is wasted.

The index tells the same story. `pgstatindex` shows how full the B-tree's leaf pages are:

```sql
SELECT avg_leaf_density, leaf_fragmentation
FROM   pgstatindex('lab.bloat_orders_customer_idx');
```

```
 avg_leaf_density | leaf_fragmentation
------------------+--------------------
            19.71 |                  0
```

A freshly built B-tree is about **90 %** full. This one is **20 %** full: index bloat. Index scans read 4–5 times more pages than they should.

### 4.2 `VACUUM FULL`: rewrite the table

```sql
VACUUM FULL lab.bloat_orders;   -- Time: 45.264 ms

SELECT pg_size_pretty(pg_table_size('lab.bloat_orders'))   AS table_size,
       pg_size_pretty(pg_indexes_size('lab.bloat_orders')) AS indexes_size;
```

```
 table_size | indexes_size
------------+--------------
 3944 kB    | 1168 kB
```

```
 table_len | tuple_count | tuple_percent | free_percent
-----------+-------------+---------------+--------------
   4030464 |       30000 |         95.21 |         1.47
```

**38 MB → 3.9 MB**, and the indexes were rebuilt too (**8.8 MB → 1.2 MB**). `VACUUM FULL` copies all live rows into a **new file**, rebuilds every index, and deletes the old file.

The catch:

| | `VACUUM` | `VACUUM FULL` |
|---|---|---|
| Lock | `SHARE UPDATE EXCLUSIVE`: reads and writes continue | **`ACCESS EXCLUSIVE`**: blocks **everything**, including `SELECT` (Lesson 11.3) |
| Disk space needed | None | Room for a **full copy** of the table + indexes while it runs |
| Gives space back to the OS | Only empty pages at the very end | Yes, all of it |
| Run it | All the time (autovacuum) | Rarely, by hand, in a maintenance window |

On the 10 GB `orders` table, `VACUUM FULL` means the shop **can't read orders** for as long as the rewrite takes, plus the lock-queue effect from Lesson 11.3.

**Online alternatives:**

- **`pg_repack`** (a widely used third-party extension and command-line tool) rebuilds a table online, holding `ACCESS EXCLUSIVE` only for a moment at the start and end. Many managed PostgreSQL services include it.
- For **index** bloat only: **`REINDEX INDEX CONCURRENTLY lab.bloat_orders_customer_idx;`** (Lesson 9.5), with no blocking of reads or writes.

> 🧭 **Rule:** fix the **cause** (autovacuum settings, long transactions, delete patterns), then shrink **once** with `pg_repack` or a planned `VACUUM FULL`. If you need `VACUUM FULL` every month, the cause isn't fixed.

---

## 5. Autovacuum

The **autovacuum launcher** wakes up every **`autovacuum_naptime`** (default `1min`). For each database, it checks every table's statistics and starts a **worker** (up to **`autovacuum_max_workers`**, default `3`) for tables that cross a threshold.

### 5.1 When does a table get vacuumed?

| Trigger | Fires when | Defaults |
|---|---|---|
| **Dead tuples** | `n_dead_tup > autovacuum_vacuum_threshold + autovacuum_vacuum_scale_factor × reltuples` | `50 + 0.2 × rows` |
| **Inserts** (PostgreSQL 13+) | inserts since last vacuum `> autovacuum_vacuum_insert_threshold + autovacuum_vacuum_insert_scale_factor × reltuples` | `1000 + 0.2 × rows` |
| **Analyze** | rows changed since last analyze `> autovacuum_analyze_threshold + autovacuum_analyze_scale_factor × reltuples` | `50 + 0.1 × rows` |
| **Wraparound** | `age(relfrozenxid) > autovacuum_freeze_max_age` | `200 million` (section 8) |

(The insert trigger exists so append-only tables, like logs, still get their visibility map set and their tuples frozen.)

The scale factor is the problem. **20 % of the table must be dead** before autovacuum starts:

| Table rows | Dead tuples before autovacuum runs |
|---|---|
| 10,000 | 2,050 |
| 4,000,000 (`orders`) | 800,050 |
| 100,000,000 | **20,000,050** |

On a large, busy table that's millions of dead tuples, and a vacuum that takes a long time when it finally runs.

> 🆕 **PostgreSQL 18** adds **`autovacuum_vacuum_max_threshold`** (default `100,000,000`), which caps that number for very large tables. On PostgreSQL 16 and 17 you need the per-table settings below.

### 5.2 See it: under the threshold, nothing happens

A 100,000-row table, freshly vacuumed, with 15,000 rows updated:

```sql
SELECT now()::time(0) AS now, c.reltuples::bigint AS est_rows, s.n_dead_tup,
       50 + 0.2 * c.reltuples AS vacuum_trigger_at, s.last_autovacuum::time(0)
FROM   pg_stat_user_tables s
JOIN   pg_class c ON c.oid = s.relid
WHERE  s.relid = 'lab.av_demo'::regclass;
```

```
   now    | est_rows | n_dead_tup | vacuum_trigger_at | last_autovacuum
----------+----------+------------+-------------------+-----------------
 18:03:27 |   100000 |      15000 |             20050 |
```

80 seconds later (more than one `autovacuum_naptime`):

```
 18:04:47 |   100000 |      15000 |             20050 |
```

15,000 dead tuples is under 20,050, so autovacuum leaves the table alone.

### 5.3 Per-table settings

Lower the threshold for **this table only**, to "1,000 + 1 % of rows":

```sql
ALTER TABLE lab.av_demo SET (
    autovacuum_vacuum_scale_factor = 0.01,
    autovacuum_vacuum_threshold    = 1000
);
-- set at 18:04:47
```

```
   now    | est_rows | n_dead_tup | vacuum_trigger_at | last_autovacuum
----------+----------+------------+-------------------+-----------------
 18:05:42 |    89614 |          0 |           17972.8 | 18:05:40
```

The launcher's next round (53 seconds later) saw `15000 > 1000 + 0.01 × 100000 = 2000` and vacuumed the table. (`vacuum_trigger_at` in this query still uses the global formula. `est_rows` is now VACUUM's own estimate.)

Settings to consider for ShopNest's big, busy tables:

```sql
ALTER TABLE shop.orders SET (
    autovacuum_vacuum_scale_factor  = 0.01,    -- vacuum at ~1 % dead instead of 20 %
    autovacuum_vacuum_threshold     = 1000,
    autovacuum_analyze_scale_factor = 0.02     -- keep planner stats fresher too
);
-- see what's set:
SELECT relname, reloptions FROM pg_class WHERE reloptions IS NOT NULL;
```

Per-table settings live in `pg_class.reloptions` and are part of your schema, so put them in a **migration**.

### 5.4 Speed: the cost limit

Autovacuum deliberately runs **slowly**, so it doesn't eat all the disk I/O. It counts the "cost" of the pages it touches and sleeps `autovacuum_vacuum_cost_delay` (default `2ms`) every time it reaches `autovacuum_vacuum_cost_limit` (default `-1`, meaning: use `vacuum_cost_limit` = `200`). The `200` dates from spinning disks. On SSDs, a busy shop usually raises it:

```sql
ALTER SYSTEM SET autovacuum_vacuum_cost_limit = 2000;   -- then SELECT pg_reload_conf();
```

If autovacuum can't keep up, you'll see `n_dead_tup` climbing on the same tables at every check, and workers that are always busy.

### 5.5 Watching vacuum work

```sql
SELECT p.pid, p.relid::regclass AS table_name, p.phase,
       p.heap_blks_total, p.heap_blks_scanned, p.index_vacuum_count,
       round(100.0 * p.heap_blks_scanned / nullif(p.heap_blks_total, 0), 1) AS pct_scanned
FROM   pg_stat_progress_vacuum p;
```

```
  pid   | table_name  |     phase     | heap_blks_total | heap_blks_scanned | index_vacuum_count | pct_scanned
--------+-------------+---------------+-----------------+-------------------+--------------------+-------------
 148524 | lab.av_demo | scanning heap |            2554 |              2183 |                  0 |        85.5
```

And log every autovacuum run that takes longer than a second, with the same details as `VACUUM VERBOSE`:

```sql
ALTER SYSTEM SET log_autovacuum_min_duration = '1s';   -- default is 10min
SELECT pg_reload_conf();
```

---

## 6. HOT updates and `fillfactor`: less garbage to begin with

Lesson 11.1 showed a **HOT update** (Heap-Only Tuple): when an `UPDATE` changes **no indexed column** and the new version **fits on the same page**, PostgreSQL writes no new index entries, and the old version can be cleaned up by any later visit to the page (**page pruning**), without waiting for `VACUUM`.

The "fits on the same page" part depends on free space. A table filled by `INSERT`s packs its pages to 100 %. The table storage parameter **`fillfactor`** leaves room on each page for future updates.

Two identical 100,000-row tables, one at the default `fillfactor = 100`, one at `85`. Then update the status of every tenth order (a typical "mark as shipped" batch):

```sql
CREATE TABLE lab.hot_ff100 (id int PRIMARY KEY, status text NOT NULL, note text);
CREATE TABLE lab.hot_ff85  (id int PRIMARY KEY, status text NOT NULL, note text)
WITH (fillfactor = 85);
-- … same 100,000 rows in each …

UPDATE lab.hot_ff100 SET status = 'sent' WHERE id % 10 = 0;
UPDATE lab.hot_ff85  SET status = 'sent' WHERE id % 10 = 0;

SELECT relname, n_tup_upd, n_tup_hot_upd,
       round(100.0 * n_tup_hot_upd / nullif(n_tup_upd, 0), 1) AS hot_pct
FROM   pg_stat_user_tables
WHERE  relname IN ('hot_ff100', 'hot_ff85');
```

```
  relname  | n_tup_upd | n_tup_hot_upd | hot_pct
-----------+-----------+---------------+---------
 hot_ff85  |     10000 |         10000 |   100.0
 hot_ff100 |     10000 |             0 |     0.0
```

Sizes, before → after the update: `hot_ff100` **10 MB → 11 MB** (new versions went to new pages), `hot_ff85` **12 MB → 12 MB** (they fit in the reserved space).

- **`fillfactor = 85`:** every update was HOT. No new index entries, and the old versions can be pruned in place.
- **`fillfactor = 100`:** no page had room, so every new version went to another page, with a new entry in **every** index, and dead tuples that only `VACUUM` can remove.

The trade-off: the `fillfactor = 85` table started **20 % bigger** (12 MB vs 10 MB), because the room is reserved up front. Use it for tables with **frequent updates** (orders, carts, email_jobs, products' stock), not for insert-only tables (logs, audit_log, order_items).

### Indexes on updated columns kill HOT

Now add an index on `status` and update `status` again:

```sql
CREATE INDEX hot_ff85_status_idx ON lab.hot_ff85 (status);
VACUUM lab.hot_ff85;
UPDATE lab.hot_ff85 SET status = 'delivered' WHERE id % 10 = 1;
```

```
 relname  | n_tup_upd | n_tup_hot_upd
----------+-----------+---------------
 hot_ff85 |     20000 |         10000
```

The second batch of 10,000 updates added **0** HOT updates: `status` is now indexed, so every update must add an index entry. Every index you add on a frequently updated column (Lesson 9.5's "unused indexes" cleanup) makes updates more expensive **and** creates more bloat.

```sql
-- for ShopNest's orders table (a migration):
ALTER TABLE shop.orders SET (fillfactor = 90);
-- only affects pages written from now on; existing pages fill up as usual
-- until the table is rewritten (pg_repack / VACUUM FULL)
```

Check your hot ratio regularly: `n_tup_hot_upd / n_tup_upd` from `pg_stat_user_tables`.

---

## 7. What stops `VACUUM` from cleaning up

`VACUUM` can only remove tuples that are dead to **every** possible reader. Anything that keeps an old XID "possibly needed" makes it report `dead but not yet removable` (Lesson 11.1, section 8). Check these four:

```sql
-- 1. Long-running and idle-in-transaction sessions (Lesson 11.1)
SELECT pid, state, age(backend_xmin) AS xmin_age, now() - xact_start AS xact_age,
       left(query, 40) AS query
FROM   pg_stat_activity
WHERE  backend_xmin IS NOT NULL
ORDER  BY age(backend_xmin) DESC
LIMIT  5;

-- 2. Replication slots (an abandoned slot holds back cleanup forever)
SELECT slot_name, slot_type, active, age(xmin) AS xmin_age, age(catalog_xmin) AS catalog_xmin_age
FROM   pg_replication_slots;

-- 3. Forgotten prepared transactions (two-phase commit)
SELECT gid, prepared, age(transaction) AS xid_age
FROM   pg_prepared_xacts;
```

4. **Replicas with `hot_standby_feedback = on`**: a long query on a read replica sends its snapshot back to the primary, which then can't clean up either. Look at `backend_xmin` in `pg_stat_replication` on the primary.

On this dev server the slot and prepared-transaction queries return **0 rows** (and `max_prepared_transactions` is `0`, so prepared transactions are disabled). In production, an **inactive replication slot** with a growing `xmin_age` is one of the most common causes of mysterious bloat, and it also stops WAL files from being deleted (Lesson 11.7).

---

## 8. XID wraparound and freezing

Lesson 11.1 introduced the problem: XIDs are 32-bit, so after about **2 billion** transactions the "past" and the "future" would get mixed up. `VACUUM` prevents that by **freezing** tuples whose `xmin` is old enough: a frozen tuple counts as "committed long ago" for every snapshot, forever.

Every table remembers its oldest unfrozen XID in `pg_class.relfrozenxid`, and every database in `pg_database.datfrozenxid`. `age()` tells you how many transactions ago that was:

```sql
SELECT datname,
       age(datfrozenxid)                                     AS xid_age,
       round(100.0 * age(datfrozenxid) / 2147483647, 2)      AS pct_to_wraparound,
       current_setting('autovacuum_freeze_max_age')::bigint  AS freeze_max_age
FROM   pg_database
ORDER  BY age(datfrozenxid) DESC;
```

```
  datname  | xid_age | pct_to_wraparound | freeze_max_age
-----------+---------+-------------------+----------------
 postgres  |  102469 |              0.00 |      200000000
 lab11     |  102469 |              0.00 |      200000000
 …
```

Per table:

```sql
SELECT c.oid::regclass AS table_name, age(c.relfrozenxid) AS xid_age,
       pg_size_pretty(pg_table_size(c.oid)) AS size
FROM   pg_class c
JOIN   pg_namespace n ON n.oid = c.relnamespace
WHERE  c.relkind IN ('r', 'm', 't') AND n.nspname = 'shop'
ORDER  BY age(c.relfrozenxid) DESC
LIMIT  5;
```

What happens as the age grows:

| `age(relfrozenxid)` | What PostgreSQL does |
|---|---|
| > `autovacuum_freeze_max_age` (200 M) | Starts an **anti-wraparound autovacuum** on the table, **even if autovacuum is disabled** for it. It doesn't give way to lock requests like a normal autovacuum does |
| ~40 M transactions before wraparound | Logs `WARNING: database "…" must be vacuumed within N transactions` on every transaction |
| ~3 M before wraparound | **Refuses to assign new XIDs**: no more writes until someone runs `VACUUM` in that database |

A healthy database stays far below 200 M. A young dev server like this one is at 100 thousand. If you ever see an anti-wraparound vacuum running for hours on a huge table (it shows as `autovacuum: VACUUM … (to prevent wraparound)` in `pg_stat_activity`), **let it finish**. Cancelling it only means it starts again.

You can freeze a table explicitly, for example after a big bulk load:

```sql
VACUUM (FREEZE, VERBOSE) lab.av_demo;
```

```
INFO:  aggressively vacuuming "lab11.lab.av_demo"
…
new relfrozenxid: 103191, which is 9 XIDs ahead of previous value
frozen: 1236 pages from table (48.39% of total) had 100000 tuples frozen
```

```sql
SELECT age(relfrozenxid) FROM pg_class WHERE oid = 'lab.av_demo'::regclass;   -- 0
```

> 🚨 **Alert on it.** Add `max(age(datfrozenxid))` to your monitoring and alert at, say, **500 million** (25 % of the way). It's the one PostgreSQL metric that can take a production database **read-only**.

---

## 9. The ShopNest bloat playbook

For the 10 GB `orders` table from section 1:

1. **Find the cause.** Check section 7's queries for long transactions, abandoned slots and prepared transactions. Set `idle_in_transaction_session_timeout` (Lesson 7.1).
2. **Tune autovacuum** for `orders` (and other big, busy tables) with per-table `scale_factor` around `0.01`, and raise `autovacuum_vacuum_cost_limit` for SSDs.
3. **Make updates HOT:** `fillfactor = 90`, and drop unused indexes on columns that change often (Lesson 9.5).
4. **Shrink once** with `pg_repack` (online), or `VACUUM FULL` in a maintenance window. Use `REINDEX CONCURRENTLY` for bloated indexes.
5. **Change the delete pattern.** Delete in small batches (Lesson 8.2), or better: **partition by month** and `DROP` old partitions, which removes data with no dead tuples at all (Lesson 12.1).
6. **Monitor:** `n_dead_tup`, `last_autovacuum`, the hot-update ratio, `pgstattuple_approx` on the biggest tables, and `age(datfrozenxid)`.

---

## 10. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Expecting `VACUUM` to shrink the file | Table still 38 MB after removing 90 % | Plain `VACUUM` makes space **reusable**. Shrink with `pg_repack` / `VACUUM FULL` |
| Running `VACUUM FULL` on a live table | Every query on the table hangs (`ACCESS EXCLUSIVE`) | `pg_repack`, or a maintenance window |
| Turning autovacuum off "for performance" | Bloat, stale statistics, and finally wraparound | Leave it on and tune it per table |
| Default `scale_factor = 0.2` on a 100M-row table | Vacuum waits for 20M dead rows, then runs for hours | Per-table `autovacuum_vacuum_scale_factor = 0.01` (or PG18's `autovacuum_vacuum_max_threshold`) |
| Running `pgstattuple` on a 500 GB table at noon | Huge I/O | `pgstattuple_approx`, or run it on a replica |
| Ignoring an inactive replication slot | Bloat everywhere and a full WAL disk | Drop slots you don't use; monitor `pg_replication_slots` |
| Indexing every column "just in case" | No HOT updates, more bloat, slower writes | Index what queries need; drop unused indexes |
| Cancelling an anti-wraparound autovacuum | It restarts, and the age keeps growing | Let it finish; raise its cost limit if it's too slow |

---

## 11. Exercises

Use the lab tables from this lesson (recreate them from section 0 and section 6 when needed).

**Q1.** Recreate `lab.bloat_orders`, but this time delete the **newest** 90 % (`id > 30000`) instead of the oldest. Run `VACUUM (VERBOSE)`. What does the `pages:` line say now, and what's the table size? Why is it different from section 4.1?

**Q2.** Write a query that lists every table in the `shop` and `lab` schemas with `n_live_tup`, `n_dead_tup`, the dead percentage, `last_autovacuum`, and the dead-tuple count at which autovacuum will next run **using the global defaults**.

**Q3.** `shop.email_jobs` (Lesson 11.3) gets a new row per order, and each row is updated 2–3 times (`pending → processing → sent`), then never touched again. Which storage settings would you choose for it, and why?

**Q4.** After a long weekend, `orders` has `n_dead_tup = 3,000,000` and autovacuum ran this morning, but `n_dead_tup` is still 3,000,000. `VACUUM VERBOSE` says `3000000 are dead but not yet removable`. List what you'd check, in order.

**Q5.** Your monitoring shows `age(datfrozenxid) = 1,650,000,000` on production. How urgent is this? What do you do?

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** Now the 30,000 live rows are at the **start** of the file and the end is all dead tuples. `VACUUM` removes them and **truncates** the empty tail:

```sql
DELETE FROM lab.bloat_orders WHERE id > 30000;
VACUUM (VERBOSE) lab.bloat_orders;
SELECT pg_size_pretty(pg_table_size('lab.bloat_orders')),
       pg_size_pretty(pg_indexes_size('lab.bloat_orders'));
```

```
INFO:  table "bloat_orders": truncated 4919 to 492 pages
…
pages: 4427 removed, 492 remain, 4428 scanned (90.02% of total)

 pg_size_pretty | pg_size_pretty
----------------+----------------
 3976 kB        | 8840 kB
```

The table shrank from 38 MB to **3976 kB** without `VACUUM FULL`. Plain `VACUUM` only gives back empty pages at the **end** of the file. Deleting the **old** rows (section 4.1) leaves the empty pages at the start, where they can only be reused. Note that the **indexes** stayed at 8840 kB: emptied index pages are marked reusable, never truncated. Use `REINDEX CONCURRENTLY` for those.

(Truncation needs a brief `ACCESS EXCLUSIVE` lock, and vacuum skips it if it can't get the lock quickly. The table option `vacuum_truncate = false` turns it off for one table. PostgreSQL 18 also adds a server-wide `vacuum_truncate` setting.)

**A2.**

```sql
SELECT s.schemaname || '.' || s.relname AS table_name,
       s.n_live_tup,
       s.n_dead_tup,
       round(100.0 * s.n_dead_tup / nullif(s.n_live_tup + s.n_dead_tup, 0), 1) AS dead_pct,
       s.last_autovacuum,
       round(current_setting('autovacuum_vacuum_threshold')::numeric
             + current_setting('autovacuum_vacuum_scale_factor')::numeric * c.reltuples) AS autovacuum_at
FROM   pg_stat_user_tables s
JOIN   pg_class c ON c.oid = s.relid
WHERE  s.schemaname IN ('shop', 'lab')
ORDER  BY s.n_dead_tup DESC;
```

(It ignores per-table `reloptions`. A production version reads them from `c.reloptions` first. For a brand-new table `reltuples` is `-1` until the first `VACUUM`/`ANALYZE`.)

**A3.** Every row gets 2–3 updates soon after insert, so leave room for HOT updates: `fillfactor = 80`–`90`. Keep the indexes off `status` where possible: the partial index `WHERE status = 'pending'` (Lesson 11.3) must still be updated when a row leaves `pending`, but `locked_at`, `attempts` and `last_error` aren't indexed, so updates that only touch them can be HOT. Lower `autovacuum_vacuum_scale_factor` (e.g. `0.02`) because the table churns constantly, and plan to **delete or partition old `sent` jobs** (Lesson 12.1) so the table doesn't grow forever.

```sql
ALTER TABLE shop.email_jobs SET (fillfactor = 85, autovacuum_vacuum_scale_factor = 0.02);
```

**A4.** "Not yet removable" means **something still needs those versions**. In order:
1. `pg_stat_activity` sorted by `age(backend_xmin)`: a long-running query or an **`idle in transaction`** session (Lesson 11.1). End it, fix the app, set `idle_in_transaction_session_timeout`.
2. `pg_replication_slots`: an **inactive slot** with old `xmin`/`catalog_xmin`. Drop it if it's not needed.
3. `pg_prepared_xacts`: an old **prepared transaction**. `COMMIT PREPARED` or `ROLLBACK PREPARED` it.
4. Replicas with `hot_standby_feedback = on` running long queries (`backend_xmin` in `pg_stat_replication`).
Then run `VACUUM (VERBOSE) shop.orders;` again and check that the dead tuples are removed.

**A5.** **Very urgent.** Wraparound is at about 2.1 billion, and PostgreSQL stops accepting writes about 3 million before it, so roughly **500 million** transactions are left. A busy shop can use that in days. Steps:
1. Find the tables with the oldest `relfrozenxid` (section 8's per-table query), and look at `pg_stat_activity` / `pg_stat_progress_vacuum` for running anti-wraparound vacuums. Make sure nothing cancels them.
2. Remove whatever blocks freezing (section 7: long transactions, slots, prepared transactions).
3. Run `VACUUM (FREEZE, VERBOSE)` on the oldest tables (biggest first), and raise `autovacuum_vacuum_cost_limit` / `maintenance_work_mem` so it goes faster.
4. Afterwards, find out why autovacuum fell behind, and add an alert at 500 million so it never gets this close again.

</details>

---

## Summary

- **`VACUUM`** removes dead tuples from the heap and indexes, records free space (FSM), updates the visibility map, **freezes** old tuples, and truncates empty pages **at the end** of the file. It runs alongside normal traffic.
- It does **not** compact the table: after deleting 90 % of `lab.bloat_orders`, the file stayed **38 MB** with **89.8 %** free space. **`VACUUM FULL`** shrank it to **3.9 MB**, but holds **`ACCESS EXCLUSIVE`**. Prefer `pg_repack` and `REINDEX CONCURRENTLY`.
- Measure with `n_dead_tup` (cheap estimate), `pgstattuple_approx` (production) and `pgstattuple` / `pgstatindex` (exact, reads everything).
- Autovacuum runs a table at **`50 + 0.2 × rows`** dead tuples by default, far too late for big tables. Tune **per table** (`autovacuum_vacuum_scale_factor = 0.01`) and raise the **cost limit** on SSDs. PostgreSQL 18 adds `autovacuum_vacuum_max_threshold`.
- **HOT updates** avoid new index entries and dead index tuples: give update-heavy tables a **`fillfactor`** of 85–90 and don't index columns that change often. With fillfactor 85, 100 % of updates were HOT; with 100, none were.
- Cleanup is blocked by **long transactions**, **replication slots**, **prepared transactions** and **`hot_standby_feedback`**.
- **XID wraparound:** monitor `age(datfrozenxid)`, let anti-wraparound vacuums finish, and alert long before 2 billion.

**Next:** [Lesson 11.7: WAL & Storage Internals](7_wal_and_storage_internals.md). What actually happens on disk during an `INSERT`: 8 KB pages, the tuple header, TOAST for big values, and the Write-Ahead Log that makes `COMMIT` durable.
