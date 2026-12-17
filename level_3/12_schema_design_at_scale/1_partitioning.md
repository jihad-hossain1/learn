# Lesson 12.1: Partitioning

> **Level:** Advanced · **Time:** about 85 minutes · **Needs:** Lessons 8.2 (archiving procedure), 8.3 (`shop.audit_log`), 9.5 (`CREATE INDEX CONCURRENTLY`), 10.1 (`EXPLAIN ANALYZE`), 11.3 (lock levels, `lock_timeout`), 11.6 (dead tuples and bloat)

## What you'll learn

1. What **declarative partitioning** is: one logical table, many physical tables, and rows routed automatically
2. **Range** partitioning by month, created in bulk with `\gexec`
3. **Partition pruning**, at plan time and at run time, and what it does **not** speed up
4. Retention the cheap way: **`DETACH` + `DROP`** instead of `DELETE`
5. The rules that bite: the **partition key must be in every primary key and unique constraint**, foreign keys need it too, and the **default partition** trap
6. Indexing a live partitioned table, and turning an **existing** table into a partition without a long lock
7. **List** and **hash** partitioning, and how many partitions is too many
8. **Migration 018:** partitioning ShopNest's `audit_log` by month

> 🆕 **New section, new folder:** `level_3/12_schema_design_at_scale/`. This lesson adds **migration 018** (`shop.audit_log` becomes partitioned, section 11). `audit_log` is already in the `TRUNCATE` line of `seeds/001_seed_core.sql` (Lesson 8.3), and `TRUNCATE … RESTART IDENTITY` works on partitioned tables, so `./seeds/reset.sh` needs no change.
>
> ⚠️ Timings and sizes depend on your machine. The output here is from PostgreSQL 18 in Docker, with the server's `TimeZone` set to `UTC`.

---

## 0. Setup: two years of orders

The lab uses a 2.4-million-row copy of `orders`, spread evenly over **2025 and 2026** (about 100,000 orders a month), first as an ordinary table:

```sql
CREATE SCHEMA IF NOT EXISTS lab;

DROP TABLE IF EXISTS lab.orders_plain;
CREATE TABLE lab.orders_plain (
    id           bigint        GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    customer_id  bigint        NOT NULL,
    status       text          NOT NULL,
    total_amount numeric(12,2) NOT NULL,
    placed_at    timestamptz   NOT NULL
);

INSERT INTO lab.orders_plain (customer_id, status, total_amount, placed_at)
SELECT 1 + (g % 50000),
       CASE WHEN g % 100 < 85 THEN 'delivered' WHEN g % 100 < 95 THEN 'paid' ELSE 'cancelled' END,
       round((15 + (g % 250) * 0.85)::numeric, 2),
       timestamptz '2025-01-01 00:00+00' + g * interval '26.27 seconds'
FROM   generate_series(1, 2400000) AS g;

CREATE INDEX orders_plain_placed_at_idx ON lab.orders_plain (placed_at);
CREATE INDEX orders_plain_customer_idx  ON lab.orders_plain (customer_id);
VACUUM ANALYZE lab.orders_plain;
```

---

## 1. The ShopNest problem

ShopNest's data policy: **keep orders online for 2 years, and audit history for 12 months.** Three years in, the two biggest tables cause trouble every night:

- The archiving job (Lesson 8.2) **deletes** a month of old orders. On a big table, that means millions of `DELETE`s, gigabytes of WAL (Lesson 11.7), and millions of dead tuples that autovacuum must clean up (Lesson 11.6). The table file never shrinks.
- `audit_log` gets a row for **every** change to products, orders and customers. Deleting a year-old month of it is the same story, only bigger.
- Indexes on these tables are huge, and `VACUUM` has to scan all of them, even though only the latest month changes.

What the team wants: **"Drop January 2025" as one cheap, instant operation.** That's what partitioning gives you.

---

## 2. What partitioning is

A **partitioned table** is a parent that holds **no data** of its own. The rows live in **partitions**, which are ordinary tables, each responsible for a slice of the **partition key**:

```
                lab.orders_part   (partitioned by RANGE (placed_at), stores nothing)
        ┌───────────────┬───────────────┬─────────┬───────────────┐
        ▼               ▼               ▼         ▼               ▼
  orders_2025_01  orders_2025_02  orders_2025_03  …        orders_2026_12
  [Jan 1, Feb 1)  [Feb 1, Mar 1)  [Mar 1, Apr 1)           [Dec 1, Jan 1)
```

- You `INSERT`, `SELECT`, `UPDATE` and `DELETE` through the **parent**, as if it were one table. PostgreSQL **routes** each row to the right partition.
- Each partition has its own files, its own indexes, its own statistics, and is vacuumed on its own.
- Three methods: **`RANGE`** (dates, ids), **`LIST`** (explicit values, like countries), **`HASH`** (spread evenly by a key).

This is **declarative** partitioning, built in since PostgreSQL 10. (Before that, people used table inheritance plus triggers. You'll still see that in old blog posts. Don't copy it.)

---

## 3. A range-partitioned orders table

### 3.1 The primary key must include the partition key

The obvious definition fails:

```sql
CREATE TABLE lab.bad_part (
    id        bigint      PRIMARY KEY,
    placed_at timestamptz NOT NULL
) PARTITION BY RANGE (placed_at);
```

```
ERROR:  unique constraint on partitioned table must include all partitioning columns
DETAIL:  PRIMARY KEY constraint on table "bad_part" lacks column "placed_at" which is part of the partition key.
```

Each partition enforces uniqueness with **its own** index. PostgreSQL can only guarantee a key is unique across the whole table if the key decides which partition the row is in. So the primary key becomes **`(id, placed_at)`**:

```sql
DROP TABLE IF EXISTS lab.orders_part;
CREATE TABLE lab.orders_part (
    id           bigint        GENERATED ALWAYS AS IDENTITY,
    customer_id  bigint        NOT NULL,
    status       text          NOT NULL,
    total_amount numeric(12,2) NOT NULL,
    placed_at    timestamptz   NOT NULL,
    PRIMARY KEY (id, placed_at)
) PARTITION BY RANGE (placed_at);
```

(Identity columns on partitioned tables need **PostgreSQL 17+**.)

### 3.2 Create 24 monthly partitions with `\gexec`

Writing 24 `CREATE TABLE` statements by hand is error-prone. Generate them with a query, and let psql's **`\gexec`** run each result row as a statement:

```sql
SELECT format('CREATE TABLE lab.orders_%s PARTITION OF lab.orders_part FOR VALUES FROM (%L) TO (%L)',
              to_char(m, 'YYYY_MM'), m, m + interval '1 month')
FROM   generate_series(timestamptz '2025-01-01 00:00+00',
                       timestamptz '2026-12-01 00:00+00',
                       interval '1 month') AS m
\gexec
```

```
CREATE TABLE
CREATE TABLE
… (24 times)
```

Range bounds are **inclusive** at `FROM` and **exclusive** at `TO`, so adjacent months share a boundary with no gaps and no overlap. A row at exactly `2025-02-01 00:00` goes into February.

> ⚠️ **Time zones.** `m + interval '1 month'` and `to_char(m, …)` use your **session** time zone. This lab's server runs in UTC. If yours doesn't, run `SET timezone = 'UTC';` first, or your "months" will start at midnight local time. Pick one convention (UTC is the usual choice) and use it everywhere.

Indexes created on the **parent** are created on **every** partition, including ones added later:

```sql
CREATE INDEX orders_part_placed_at_idx ON lab.orders_part (placed_at);
CREATE INDEX orders_part_customer_idx  ON lab.orders_part (customer_id);

INSERT INTO lab.orders_part (customer_id, status, total_amount, placed_at)
SELECT customer_id, status, total_amount, placed_at FROM lab.orders_plain ORDER BY id;
-- INSERT 0 2400000

VACUUM ANALYZE lab.orders_part;
```

```sql
\d+ lab.orders_part
```

```
                Partitioned table "lab.orders_part"
…
Partition key: RANGE (placed_at)
Indexes:
    "orders_part_pkey" PRIMARY KEY, btree (id, placed_at)
    "orders_part_customer_idx" btree (customer_id)
    "orders_part_placed_at_idx" btree (placed_at)
Partitions: lab.orders_2025_01 FOR VALUES FROM ('2025-01-01 00:00:00+00') TO ('2025-02-01 00:00:00+00'),
            lab.orders_2025_02 FOR VALUES FROM ('2025-02-01 00:00:00+00') TO ('2025-03-01 00:00:00+00'),
            …
            lab.orders_2026_12 FOR VALUES FROM ('2026-12-01 00:00:00+00') TO ('2027-01-01 00:00:00+00')
```

### 3.3 Where did my row go?

Every row has a hidden **`tableoid`** column: the table it physically lives in.

```sql
SELECT tableoid::regclass AS partition, count(*)
FROM   lab.orders_part
WHERE  placed_at >= '2026-10-01'
GROUP  BY 1 ORDER BY 1;
```

```
     partition      | count
--------------------+--------
 lab.orders_2026_10 | 101957
 lab.orders_2026_11 |  98667
 lab.orders_2026_12 | 101044
```

`pg_partition_tree()` lists the whole tree. That's useful for sizes, because `pg_total_relation_size()` on the parent returns **0**:

```sql
SELECT pg_size_pretty(pg_total_relation_size('lab.orders_plain')) AS plain,
       (SELECT pg_size_pretty(sum(pg_total_relation_size(relid)))
        FROM pg_partition_tree('lab.orders_part'))                AS partitioned;
```

```
 plain  | partitioned
--------+-------------
 295 MB | 345 MB
```

The partitioned copy is a bit bigger, mostly because its primary key index is `(id, placed_at)` instead of `(id)`.

A row with **no** matching partition is rejected:

```sql
INSERT INTO lab.orders_part (customer_id, status, total_amount, placed_at)
VALUES (1, 'paid', 10, '2027-01-03 09:00+00');
```

```
ERROR:  no partition of relation "orders_part" found for row
DETAIL:  Partition key of the failing row contains (placed_at) = (2027-01-03 09:00:00+00).
```

That's checkout failing on January 1st because nobody created next month's partition. Section 6 covers how to prevent it.

`UPDATE`s that change the partition key **move** the row to the right partition (internally a delete plus an insert):

```sql
UPDATE lab.orders_part SET placed_at = '2026-12-01 00:10+00'
WHERE  id = 2400003 AND placed_at = '2026-11-30 23:50+00'
RETURNING tableoid::regclass, id, placed_at;
```

```
      tableoid      |   id    |       placed_at
--------------------+---------+------------------------
 lab.orders_2026_12 | 2400003 | 2026-12-01 00:10:00+00
```

---

## 4. Partition pruning

**Partition pruning** means the planner skips partitions that can't contain matching rows. One month's revenue:

```sql
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT count(*), sum(total_amount) FROM lab.orders_part
WHERE  placed_at >= '2026-11-01 00:00+00' AND placed_at < '2026-12-01 00:00+00';
```

```
 Aggregate (actual time=17.370..17.370 rows=1.00 loops=1)
   Buffers: shared hit=906
   ->  Seq Scan on orders_2026_11 orders_part (actual time=0.007..8.805 rows=98667.00 loops=1)
         Filter: ((placed_at >= '2026-11-01 …') AND (placed_at < '2026-12-01 …'))
         Buffers: shared hit=906
 Planning Time: 0.217 ms
 Execution Time: 17.386 ms
```

One partition out of 24, read with a plain sequential scan: the **whole partition** is the answer, so no index is needed. The same query on the ordinary table:

```
 Aggregate (actual time=22.059..22.060 rows=1.00 loops=1)
   Buffers: shared hit=1332
   ->  Index Scan using orders_plain_placed_at_idx on orders_plain (actual time=0.018..11.701 rows=98667.00 loops=1)
 Execution Time: 22.115 ms
```

**17 ms vs 22 ms.** Better, but not dramatically. A good index on `placed_at` already did most of the work. **Partitioning is mainly a data-management tool, not a query-speed tool.** The big wins are retention, vacuum and index maintenance per partition, not `SELECT` speed.

### 4.1 Run-time pruning

Pruning also works when the value is only known at **execution** time, such as `now()` or a parameter in a prepared statement:

```sql
EXPLAIN (ANALYZE, COSTS OFF, BUFFERS OFF)
SELECT count(*) FROM lab.orders_part WHERE placed_at >= now() - interval '30 days';
```

```
 Finalize Aggregate (actual time=15.725..17.728 rows=1.00 loops=1)
   ->  Gather (actual time=15.666..17.723 rows=3.00 loops=1)
         ->  Partial Aggregate (actual time=12.792..12.793 rows=1.00 loops=3)
               ->  Parallel Append (actual time=0.019..10.898 rows=48348.67 loops=3)
                     Subplans Removed: 22
                     ->  Parallel Index Only Scan using orders_2026_11_placed_at_idx on orders_2026_11 …
                     ->  Parallel Seq Scan on orders_2026_12 …
```

**`Subplans Removed: 22`**: the executor pruned 22 partitions when the query started (today is 2026-12-17, so only November and December qualify).

### 4.2 Pruning needs the bare partition key

```sql
EXPLAIN (COSTS OFF)
SELECT count(*) FROM lab.orders_part WHERE placed_at::date = '2026-11-15';
```

```
 Finalize Aggregate
   ->  Gather
         ->  Partial Aggregate
               ->  Parallel Append
                     ->  Parallel Seq Scan on orders_2025_01 orders_part_1
                           Filter: ((placed_at)::date = '2026-11-15'::date)
                     ->  Parallel Seq Scan on orders_2025_03 orders_part_2
                     … every partition …
```

The planner can't prune on an **expression** of the key (here a cast that also depends on the time zone). Write a range on the column itself:

```sql
WHERE placed_at >= '2026-11-15 00:00+00' AND placed_at < '2026-11-16 00:00+00'
-- → Index Only Scan using orders_2026_11_placed_at_idx on orders_2026_11
```

### 4.3 Queries without the partition key get slower

"All orders of customer 4242" doesn't mention `placed_at`, so **every** partition must be searched:

```sql
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT id, placed_at, total_amount FROM lab.orders_part WHERE customer_id = 4242;
```

```
 Append (actual time=0.019..0.616 rows=48.00 loops=1)
   Buffers: shared hit=30 read=66
   ->  Index Scan using orders_2025_01_customer_id_idx on orders_2025_01 orders_part_1 (… rows=2.00 …)
         Index Cond: (customer_id = 4242)
   ->  Index Scan using orders_2025_02_customer_id_idx on orders_2025_02 orders_part_2 (… rows=2.00 …)
   … 24 index scans in total …
 Execution Time: 0.668 ms
```

| | Index scans | Buffers | Time |
|---|---|---|---|
| `orders_plain` | 1 | 54 | 0.40 ms |
| `orders_part` (24 partitions) | **24** | **96** | 0.67 ms |

Each partition has its own small B-tree, and each one costs a few page reads to descend. With 24 partitions that's fine. Section 10 shows what happens with hundreds.

> 🧭 **Choose the partition key from your most important _maintenance_ operation** (here: "drop old months"), and make sure the hot queries either include it or are fine visiting every partition.

---

## 5. Retention: `DROP` instead of `DELETE`

Remove February 2025 from both tables:

```sql
-- ordinary table
DELETE FROM lab.orders_plain
WHERE  placed_at >= '2025-02-01 00:00+00' AND placed_at < '2025-03-01 00:00+00';
-- DELETE 92090

-- partitioned table
ALTER TABLE lab.orders_part DETACH PARTITION lab.orders_2025_02 CONCURRENTLY;
DROP TABLE lab.orders_2025_02;
```

(WAL measured with `pg_current_wal_lsn()` before and after, as in Lesson 11.7.)

| | `DELETE` (92,090 rows) | `DETACH CONCURRENTLY` + `DROP` |
|---|---|---|
| Time | 92 ms | 15 ms + 10 ms |
| WAL written | **14 MB** | **16 kB** |
| Dead tuples left for `VACUUM` | **92,090** | 0 |
| Disk space | File stays 295 MB (Lesson 11.6) | Partition's files deleted, space back to the OS |
| Indexes | Every index has 92,090 dead entries | Partition's indexes gone with it |

The `DELETE` cost grows with the number of rows. On a production table with 15 million orders a month, it's hours of work, WAL and vacuum. The `DROP` cost is the same whether the partition has 100 rows or 100 million: it removes **files**.

**`DETACH PARTITION`** turns a partition back into a normal, standalone table. Plain `DETACH` takes an `ACCESS EXCLUSIVE` lock on the parent (blocking all queries on it for a moment). **`DETACH … CONCURRENTLY`** (PostgreSQL 14+) uses a weaker lock and waits for running queries to finish, so reads and writes continue. It can't run inside a transaction block.

Instead of dropping, you can also **detach and keep** the old month as a normal table, `pg_dump` it to cheap storage (Lesson 14.1), and drop it afterwards. That's an archive with zero `DELETE`s.

---

## 6. The default partition

A **default partition** catches every row that matches no other partition:

```sql
CREATE TABLE lab.orders_default PARTITION OF lab.orders_part DEFAULT;

INSERT INTO lab.orders_part (customer_id, status, total_amount, placed_at)
VALUES (1, 'paid', 10, '2027-01-03 09:00+00');           -- no 2027-01 partition yet

SELECT tableoid::regclass, id, placed_at FROM lab.orders_part WHERE placed_at >= '2027-01-01';
```

```
      tableoid      |   id    |       placed_at
--------------------+---------+------------------------
 lab.orders_default | 2400002 | 2027-01-03 09:00:00+00
```

Checkout keeps working. But now try to create January's partition:

```sql
CREATE TABLE lab.orders_2027_01 PARTITION OF lab.orders_part
    FOR VALUES FROM ('2027-01-01 00:00+00') TO ('2027-02-01 00:00+00');
```

```
ERROR:  updated partition constraint for default partition "orders_default" would be violated by some row
```

The default partition already holds a January row, and a row can't be in two partitions. To fix it, move the rows in one transaction:

```sql
BEGIN;
ALTER TABLE lab.orders_part DETACH PARTITION lab.orders_default;
CREATE TABLE lab.orders_2027_01 PARTITION OF lab.orders_part
    FOR VALUES FROM ('2027-01-01 00:00+00') TO ('2027-02-01 00:00+00');
INSERT INTO lab.orders_part OVERRIDING SYSTEM VALUE        -- keep the original ids
SELECT * FROM lab.orders_default
WHERE  placed_at >= '2027-01-01 00:00+00' AND placed_at < '2027-02-01 00:00+00';
DELETE FROM lab.orders_default
WHERE  placed_at >= '2027-01-01 00:00+00' AND placed_at < '2027-02-01 00:00+00';
ALTER TABLE lab.orders_part ATTACH PARTITION lab.orders_default DEFAULT;
COMMIT;
```

```
      tableoid      |   id    |       placed_at
--------------------+---------+------------------------
 lab.orders_2027_01 | 2400002 | 2027-01-03 09:00:00+00
```

Two more things to know:

- Every `CREATE TABLE … PARTITION OF` must **scan the default partition** to check that it holds no rows for the new range. Keep the default partition **empty**, and it stays instant.
- **`DETACH … CONCURRENTLY` is not allowed while a default partition exists**: `ERROR: cannot detach partitions concurrently when a default partition exists`. Retention then uses a plain `DROP TABLE` of the partition, with a short `lock_timeout` (section 11.3).

> 🧭 **Default partition or not?** Without one, a missing partition makes **inserts fail**. With one, inserts never fail, but you must watch it and move strays. Either way, **create partitions well ahead of time** (a scheduled job, or the `pg_partman` extension), and alert if the default partition is ever non-empty.

---

## 7. Indexes, uniqueness and foreign keys

### 7.1 Building an index on a live partitioned table

```sql
CREATE INDEX CONCURRENTLY orders_part_status_idx ON lab.orders_part (status);
```

```
ERROR:  cannot create index on partitioned table "orders_part" concurrently
```

A plain `CREATE INDEX` on the parent would block writes to **every** partition until all of them are indexed (Lesson 9.5). The non-blocking way takes three steps:

```sql
-- 1. An index on the parent only: created INVALID, with no partitions yet
CREATE INDEX orders_part_status_idx ON ONLY lab.orders_part (status);

-- 2. Build each partition's index concurrently, then attach it to the parent index
SELECT format('CREATE INDEX CONCURRENTLY %I ON %s (status)', c.relname || '_status_idx', c.oid::regclass),
       format('ALTER INDEX lab.orders_part_status_idx ATTACH PARTITION lab.%I', c.relname || '_status_idx')
FROM   pg_inherits i
JOIN   pg_class c ON c.oid = i.inhrelid
WHERE  i.inhparent = 'lab.orders_part'::regclass
ORDER  BY c.relname
\gexec

-- 3. Once every partition's index is attached, the parent index becomes valid
SELECT indisvalid FROM pg_index WHERE indexrelid = 'lab.orders_part_status_idx'::regclass;   -- t
```

### 7.2 `id` is no longer guaranteed unique

The primary key is `(id, placed_at)`. Nothing stops **the same `id`** from appearing in two partitions with different dates. The identity column normally prevents it, but a data import, a manual `OVERRIDING SYSTEM VALUE`, or an attached table (section 8) can create duplicates. In this lab, the table attached in section 8 had its own ids, and afterwards:

```sql
SELECT count(*) AS ids_in_two_partitions
FROM  (SELECT id FROM lab.orders_part GROUP BY id HAVING count(*) > 1) d;
```

```
 ids_in_two_partitions
-----------------------
               2205955
```

The primary key happily accepted 2.2 million duplicate ids. `WHERE id = 2000000` now returns **two** orders. If you need `id` to be globally unique, guarantee it yourself: always generate it from one sequence, and look rows up by `(id, placed_at)` where you can.

### 7.3 Foreign keys must point at the full key

```sql
CREATE TABLE lab.order_items_part (
    order_id bigint NOT NULL REFERENCES lab.orders_part (id),
    qty      int
);
```

```
ERROR:  there is no unique constraint matching given keys for referenced table "orders_part"
```

A foreign key needs a unique constraint to point at, and the only one is `(id, placed_at)`. So every referencing table needs a copy of the date:

```sql
CREATE TABLE lab.order_items_part (
    order_id        bigint      NOT NULL,
    order_placed_at timestamptz NOT NULL,
    qty             int,
    FOREIGN KEY (order_id, order_placed_at) REFERENCES lab.orders_part (id, placed_at)
);
```

For ShopNest's real `orders` table, that means adding `order_placed_at` to `order_items`, `payments` and `email_jobs`, filling it in, and changing every insert in the app. That's a big migration, and it's the main reason section 11 partitions `audit_log` first.

---

## 8. Partitioning an existing table

You can't `ALTER TABLE … PARTITION BY` an existing table. The usual plan:

1. Create the new partitioned table.
2. **Attach the old table as a partition** for the range of data it already holds (no copying!).
3. Create normal monthly partitions for new data, and swap the names in one short transaction.

`ATTACH PARTITION` must check that every row in the table fits the partition's range. A 3-million-row January table:

```sql
CREATE TABLE lab.orders_2025_01 (
    id           bigint        NOT NULL,
    customer_id  bigint        NOT NULL,
    status       text          NOT NULL,
    total_amount numeric(12,2) NOT NULL,
    placed_at    timestamptz   NOT NULL,
    PRIMARY KEY (id, placed_at)
);
INSERT INTO lab.orders_2025_01
SELECT g, 1 + g % 50000, 'delivered', 20,
       timestamptz '2025-01-01 00:00+00' + (g % 2678000) * interval '1 second'
FROM   generate_series(1, 3000000) g;
-- (+ the customer_id and placed_at indexes, so ATTACH doesn't have to build them)

ALTER TABLE lab.orders_part ATTACH PARTITION lab.orders_2025_01
    FOR VALUES FROM ('2025-01-01 00:00+00') TO ('2025-02-01 00:00+00');
-- Time: 216.367 ms   (scans all 3M rows)
```

During that scan, the table being attached is locked `ACCESS EXCLUSIVE`. On a 500 GB table, that's a long outage. The fix: add a **`CHECK` constraint** that proves the range **before** attaching. PostgreSQL then skips the scan:

```sql
ALTER TABLE lab.orders_2025_01 ADD CONSTRAINT orders_2025_01_range_chk
    CHECK (placed_at >= '2025-01-01 00:00+00' AND placed_at < '2025-02-01 00:00+00') NOT VALID;
-- Time: 6.736 ms   (NOT VALID: no scan yet)
ALTER TABLE lab.orders_2025_01 VALIDATE CONSTRAINT orders_2025_01_range_chk;
-- Time: 202.383 ms (scans, but with a weaker lock: reads and writes continue)
ALTER TABLE lab.orders_part ATTACH PARTITION lab.orders_2025_01
    FOR VALUES FROM ('2025-01-01 00:00+00') TO ('2025-02-01 00:00+00');
-- Time: 7.429 ms   (no scan)
ALTER TABLE lab.orders_2025_01 DROP CONSTRAINT orders_2025_01_range_chk;   -- no longer needed
```

`NOT VALID` + `VALIDATE` is the same trick Lesson 12.4 uses for adding constraints to big tables without downtime.

When attaching, PostgreSQL also creates any index the parent has and the new partition lacks. On a big table, create those indexes **before** attaching (concurrently), or `ATTACH` builds them while holding its lock.

---

## 9. List and hash partitioning

**List**: each partition holds an explicit set of values. Good for a small number of known categories with very different sizes or rules:

```sql
CREATE TABLE lab.shipments (
    id       bigint GENERATED ALWAYS AS IDENTITY,
    country  text   NOT NULL,
    order_id bigint NOT NULL,
    PRIMARY KEY (id, country)
) PARTITION BY LIST (country);

CREATE TABLE lab.shipments_bd    PARTITION OF lab.shipments FOR VALUES IN ('BD');
CREATE TABLE lab.shipments_south PARTITION OF lab.shipments FOR VALUES IN ('IN', 'NP', 'LK');
CREATE TABLE lab.shipments_other PARTITION OF lab.shipments DEFAULT;

INSERT INTO lab.shipments (country, order_id) VALUES ('BD', 1), ('NP', 2), ('DE', 3), ('BD', 4);
SELECT tableoid::regclass AS partition, country, order_id FROM lab.shipments ORDER BY order_id;
```

```
      partition      | country | order_id
---------------------+---------+----------
 lab.shipments_bd    | BD      |        1
 lab.shipments_south | NP      |        2
 lab.shipments_other | DE      |        3
 lab.shipments_bd    | BD      |        4
```

**Hash**: rows are spread evenly by a hash of the key. There's no "drop old data" benefit. Use it to split one huge table into a few equal parts that can be vacuumed and indexed separately:

```sql
CREATE TABLE lab.carts (
    customer_id bigint NOT NULL,
    product_id  bigint NOT NULL,
    quantity    int    NOT NULL,
    PRIMARY KEY (customer_id, product_id)
) PARTITION BY HASH (customer_id);

CREATE TABLE lab.carts_p0 PARTITION OF lab.carts FOR VALUES WITH (MODULUS 4, REMAINDER 0);
CREATE TABLE lab.carts_p1 PARTITION OF lab.carts FOR VALUES WITH (MODULUS 4, REMAINDER 1);
CREATE TABLE lab.carts_p2 PARTITION OF lab.carts FOR VALUES WITH (MODULUS 4, REMAINDER 2);
CREATE TABLE lab.carts_p3 PARTITION OF lab.carts FOR VALUES WITH (MODULUS 4, REMAINDER 3);

INSERT INTO lab.carts SELECT c, p, 1 FROM generate_series(1, 20000) c, generate_series(1, 5) p;
SELECT tableoid::regclass AS partition, count(*) FROM lab.carts GROUP BY 1 ORDER BY 1;
```

```
  partition   | count
--------------+-------
 lab.carts_p0 | 24860
 lab.carts_p1 | 25240
 lab.carts_p2 | 25255
 lab.carts_p3 | 24645
```

A lookup by `customer_id = 42` is pruned to one partition (`Bitmap Heap Scan on carts_p2`). Changing the number of hash partitions later means rewriting the data, so choose the modulus generously.

Partitions can themselves be partitioned (**sub-partitioning**, e.g. by month, then by hash of customer), but each level multiplies the number of tables. You rarely need it.

---

## 10. How many partitions?

The same 2.4 million orders, partitioned **daily** (730 partitions) instead of monthly. Customer 4242's orders again, a query that can't be pruned (second run of each, so the catalog caches are warm):

| Table | Partitions | Planning time | Execution time |
|---|---|---|---|
| `orders_plain` | — | 0.21 ms | 0.61 ms |
| `orders_part` (monthly) | ~24 | 0.33 ms | 0.28 ms |
| `orders_daily` | **730** | **8.93 ms** | **6.26 ms** |

(The first run on the daily table took **50 ms** to plan, while each backend loaded metadata for 730 tables.) Every partition is a table with its own catalog entries, statistics, files, locks and indexes. Too many of them make planning, locking and memory use expensive, and an app running this query 1,000 times a second would spend most of its time planning.

Rules of thumb:

- Pick the **largest** interval that still matches your retention unit. If you drop data monthly, partition monthly.
- Partitions of a few GB to a few hundred GB each work well. Tens to a few hundred partitions per table is comfortable. Thousands need care.
- Don't partition small tables "for later". A 2 GB table gets nothing from it except complexity. Typical reasons to partition: the table is hundreds of GB, **or** you regularly delete large time slices of it.

---

## 11. Migration 018: partition `audit_log` by month

### 11.1 Why `audit_log`, not `orders`?

| | `shop.orders` | `shop.audit_log` |
|---|---|---|
| Referenced by foreign keys | Yes: `order_items`, `payments`, `email_jobs` (all would need `order_placed_at`, section 7.3) | **No** |
| Looked up by `id` alone | Constantly (`WHERE id = $1`) | Rarely; by `(table_name, record_id)` |
| Retention by time | Archive after 2 years (Lesson 8.2) | **Drop after 12 months** |
| Growth | One row per order | One row per **change** to products, orders and customers |

`audit_log` is the textbook case: append-only, time-based retention, and nothing points at it. Partitioning `orders` is the same technique plus a bigger application change, and you'd plan it with the zero-downtime methods from Lesson 12.4.

### 11.2 The migration

Create `migrations/018_partition_audit_log.sql`:

```sql
-- migrations/018_partition_audit_log.sql
-- Turn shop.audit_log into a table partitioned by month (Lesson 12.1),
-- so old audit history can be dropped a month at a time instead of DELETEd.
-- Needs PostgreSQL 17+ (identity columns on partitioned tables).

-- Block writers (the audit triggers) while we swap tables.
-- lock_timeout: give up instead of queueing behind a long transaction (Lesson 11.3).
SET LOCAL lock_timeout = '5s';
LOCK TABLE shop.audit_log IN ACCESS EXCLUSIVE MODE;

-- 1. Move the old table (and its index/sequence names) out of the way
ALTER TABLE    shop.audit_log                  RENAME TO audit_log_old;
ALTER INDEX    shop.audit_log_pkey             RENAME TO audit_log_old_pkey;
ALTER INDEX    shop.audit_log_table_record_idx RENAME TO audit_log_old_table_record_idx;
ALTER SEQUENCE shop.audit_log_id_seq           RENAME TO audit_log_old_id_seq;

-- 2. The new partitioned table. The partition key (changed_at) must be part of the primary key.
CREATE TABLE shop.audit_log (
    id         bigint      GENERATED ALWAYS AS IDENTITY,
    table_name text        NOT NULL,
    record_id  bigint,
    action     text        NOT NULL CONSTRAINT audit_log_action_chk
                           CHECK (action IN ('INSERT', 'UPDATE', 'DELETE')),
    changed_by text        NOT NULL,
    old_data   jsonb,
    new_data   jsonb,
    changed_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT audit_log_pkey PRIMARY KEY (id, changed_at)
) PARTITION BY RANGE (changed_at);

CREATE INDEX audit_log_table_record_idx
    ON shop.audit_log (table_name, record_id, changed_at DESC);

COMMENT ON TABLE shop.audit_log IS
    'Row-change history written by shop.log_audit(). Partitioned by month (UTC); drop old partitions for retention.';

-- 3. Safety net: rows with no matching month land here instead of failing the
--    business transaction that fired the audit trigger. Should stay empty: monitor it.
CREATE TABLE shop.audit_log_default PARTITION OF shop.audit_log DEFAULT;

-- 4. Create monthly partitions (UTC months) from p_from up to p_months_ahead months after now().
--    Idempotent: existing partitions are skipped. Run it monthly from a scheduler.
CREATE OR REPLACE FUNCTION shop.create_audit_log_partitions(
    p_months_ahead int         DEFAULT 3,
    p_from         timestamptz DEFAULT now()
)
RETURNS int
LANGUAGE plpgsql
AS $$
DECLARE
    v_month   timestamptz := date_trunc('month', p_from, 'UTC');
    v_last    timestamptz := date_trunc('month', now(), 'UTC') + make_interval(months => p_months_ahead);
    v_name    text;
    v_created int := 0;
BEGIN
    WHILE v_month <= v_last LOOP
        v_name := 'audit_log_' || to_char(v_month AT TIME ZONE 'UTC', 'YYYY_MM');
        IF to_regclass('shop.' || v_name) IS NULL THEN
            EXECUTE format(
                'CREATE TABLE shop.%I PARTITION OF shop.audit_log FOR VALUES FROM (%L) TO (%L)',
                v_name, v_month, v_month + interval '1 month');
            v_created := v_created + 1;
        END IF;
        v_month := v_month + interval '1 month';
    END LOOP;
    RETURN v_created;
END;
$$;

-- 5. Partitions for the existing history, this month and 3 months ahead
SELECT shop.create_audit_log_partitions(
           3, coalesce((SELECT min(changed_at) FROM shop.audit_log_old), now()));

-- 6. Copy the history, keeping the ids, then continue the identity after the highest one
INSERT INTO shop.audit_log
       (id, table_name, record_id, action, changed_by, old_data, new_data, changed_at)
OVERRIDING SYSTEM VALUE
SELECT id, table_name, record_id, action, changed_by, old_data, new_data, changed_at
FROM   shop.audit_log_old;

SELECT setval(pg_get_serial_sequence('shop.audit_log', 'id'),
              coalesce((SELECT max(id) FROM shop.audit_log), 0) + 1, false);

DROP TABLE shop.audit_log_old;
```

```bash
psql -h localhost -U shopnest_app -d shopnest_dev \
     -v ON_ERROR_STOP=1 -1 -f migrations/018_partition_audit_log.sql
```

Notes on the design:

- **`date_trunc('month', …, 'UTC')`** (the three-argument form) computes UTC months whatever the session's time zone is, so the function creates the same partitions for every caller.
- `shop.log_audit()` (Lesson 8.3) needs **no change**. It inserts into `shop.audit_log`, and the rows are routed to the right month.
- The copy (step 6) is fine for ShopNest's dev data. For a 200 GB production `audit_log`, you'd attach the old table as one big partition instead (section 8) and let it age out.
- The **default partition** is there because a missing partition would otherwise make the **audit trigger fail**, and with it the `UPDATE` on `orders` that fired it. Losing checkouts because of the audit log is not acceptable.

### 11.3 Check it

```sql
\d+ shop.audit_log
```

```
Partition key: RANGE (changed_at)
Indexes:
    "audit_log_pkey" PRIMARY KEY, btree (id, changed_at)
    "audit_log_table_record_idx" btree (table_name, record_id, changed_at DESC)
…
Partitions: shop.audit_log_2026_12 FOR VALUES FROM ('2026-12-01 00:00:00+00') TO ('2027-01-01 00:00:00+00'),
            shop.audit_log_2027_01 FOR VALUES FROM ('2027-01-01 00:00:00+00') TO ('2027-02-01 00:00:00+00'),
            shop.audit_log_2027_02 FOR VALUES FROM ('2027-02-01 00:00:00+00') TO ('2027-03-01 00:00:00+00'),
            shop.audit_log_2027_03 FOR VALUES FROM ('2027-03-01 00:00:00+00') TO ('2027-04-01 00:00:00+00'),
            shop.audit_log_default DEFAULT
```

```sql
BEGIN;
SET LOCAL app.user_id = 'admin:nadia';
UPDATE shop.orders SET status = 'shipped' WHERE id = 3;
COMMIT;

SELECT tableoid::regclass AS partition, id, table_name, record_id, action, changed_by
FROM   shop.audit_log ORDER BY id DESC LIMIT 2;
```

```
       partition        | id | table_name | record_id | action |  changed_by
------------------------+----+------------+-----------+--------+--------------
 shop.audit_log_2026_12 | 58 | orders     |         3 | UPDATE | admin:nadia
 shop.audit_log_2026_12 | 57 | products   |        17 | UPDATE | shopnest_app
```

The 57 seed-era rows kept their ids, and new rows continue at 58.

### 11.4 Monthly maintenance

Two jobs, run by a scheduler (cron on the server, your app's job runner, or the `pg_cron` extension):

```sql
-- 1. Keep 3 months of partitions ready (idempotent: returns how many it created)
SELECT shop.create_audit_log_partitions(3);

-- 2. Alert if anything ever landed in the default partition
SELECT count(*) AS rows_in_default FROM shop.audit_log_default;   -- should be 0
```

And retention: drop partitions that ended more than 12 months ago. Because `audit_log` has a default partition, `DETACH CONCURRENTLY` isn't allowed (section 6), so drop directly, with a short `lock_timeout` so a long-running query on `audit_log` can't make the whole table queue up behind you (Lesson 11.3):

```sql
\set ON_ERROR_STOP on
SET lock_timeout = '3s';

SELECT format('DROP TABLE %s', c.oid::regclass)
FROM   pg_inherits i
JOIN   pg_class c ON c.oid = i.inhrelid
WHERE  i.inhparent = 'shop.audit_log'::regclass
AND    c.relname ~ '^audit_log_\d{4}_\d{2}$'
AND    to_timestamp(substring(c.relname from '\d{4}_\d{2}'), 'YYYY_MM') + interval '1 month'
       <= date_trunc('month', now(), 'UTC') - interval '12 months'
ORDER  BY c.relname
\gexec
```

> ⚠️ **Always `\set ON_ERROR_STOP on` before `\gexec`.** Without it, psql keeps going after a failed statement. While testing this lesson, a generated `DETACH … CONCURRENTLY` failed (because of the default partition), and psql went straight on to run the `DROP TABLE` that was meant to come after it.

If the lock can't be taken in 3 seconds, the script fails and the scheduler retries tomorrow. That's much better than an `ACCESS EXCLUSIVE` request blocking every audit insert, and with it every order update, while it waits.

---

## 12. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Partitioning a small table "for the future" | More complexity, slower non-key queries, no benefit | Partition when the table is huge or you drop time slices of it |
| No partition for next month | `no partition of relation … found for row`: inserts fail at midnight | Create partitions months ahead from a scheduler, or use a default partition and monitor it |
| Rows piling up in the default partition | Creating a new partition fails; every new partition scans the default | Alert on its row count; move strays (section 6) |
| Filtering on an expression of the key (`placed_at::date = …`) | No pruning: every partition is scanned | Use a range on the bare column |
| Expecting `PRIMARY KEY (id)` | `unique constraint on partitioned table must include all partitioning columns` | `PRIMARY KEY (id, placed_at)`; enforce `id` uniqueness through a single sequence |
| `CREATE INDEX` on a busy partitioned parent | Writes blocked on every partition | `ON ONLY` + `CREATE INDEX CONCURRENTLY` per partition + `ATTACH PARTITION` |
| `ATTACH PARTITION` of a big table without a `CHECK` | Long `ACCESS EXCLUSIVE` lock while it scans | Add a matching `CHECK … NOT VALID`, `VALIDATE` it, then attach |
| Daily partitions for years of data | Thousands of tables, slow planning | Match the partition size to your retention unit |
| Month boundaries in local time on one server, UTC on another | Partitions with overlapping or missing hours | Use UTC boundaries (`date_trunc(…, 'UTC')`) |
| `\gexec` without `ON_ERROR_STOP` | A later statement runs after an earlier one failed | `\set ON_ERROR_STOP on` first |

---

## 13. Exercises

**Q1.** A report runs `SELECT … FROM lab.orders_part WHERE date_trunc('month', placed_at) = '2026-11-01'`. Does it prune? Rewrite it so it does, and check with `EXPLAIN`.

**Q2.** Write a query that lists every partition of `lab.orders_part` with its bounds (`pg_get_expr(c.relpartbound, c.oid)`), its row estimate (`reltuples`), and its total size, ordered by name.

**Q3.** It's 2027-02-01 09:00. The scheduler that creates `audit_log` partitions has been broken for two months, and `shop.audit_log_default` holds 4 million rows from December 2026 to now. Nothing has failed, but the on-call engineer is worried. What exactly do you run to get back to a clean state?

**Q4.** Would you list-partition `shop.email_jobs` (Lesson 11.3) by `status` (`pending`, `processing`, `sent`, `failed`)? What would happen on each status change, and what would you do instead?

**Q5.** The team wants to partition `shop.order_items` too. What partition key would you pick, and why? What does `order_items` need, given section 7.3?

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** No. `date_trunc('month', placed_at)` is an expression of the key, so every partition is scanned (like the `::date` cast in section 4.2). Use a half-open range on the column:

```sql
EXPLAIN (COSTS OFF)
SELECT count(*) FROM lab.orders_part
WHERE  placed_at >= '2026-11-01 00:00+00' AND placed_at < '2026-12-01 00:00+00';
-- → only orders_2026_11
```

**A2.**

```sql
SELECT c.oid::regclass                         AS partition,
       pg_get_expr(c.relpartbound, c.oid)      AS bounds,
       c.reltuples::bigint                     AS est_rows,
       pg_size_pretty(pg_total_relation_size(c.oid)) AS size
FROM   pg_inherits i
JOIN   pg_class c ON c.oid = i.inhrelid
WHERE  i.inhparent = 'lab.orders_part'::regclass
ORDER  BY c.relname;
```

(`reltuples` is `-1` for a partition that has never been vacuumed or analyzed.)

**A3.** The months December, January and February can't be created while the default partition holds their rows. Do it in one transaction per batch, during a quiet time (audit inserts are blocked while the default is detached):

```sql
BEGIN;
SET LOCAL lock_timeout = '5s';
ALTER TABLE shop.audit_log DETACH PARTITION shop.audit_log_default;

-- create the missing months + 3 ahead, starting from the oldest stray row
SELECT shop.create_audit_log_partitions(3, (SELECT min(changed_at) FROM shop.audit_log_default));

-- move the strays (keeping their ids); they're routed to the new partitions
INSERT INTO shop.audit_log OVERRIDING SYSTEM VALUE
SELECT * FROM shop.audit_log_default;
TRUNCATE shop.audit_log_default;

ALTER TABLE shop.audit_log ATTACH PARTITION shop.audit_log_default DEFAULT;
COMMIT;
```

With 4 million rows, this transaction blocks audit writes (and so order and product updates) for as long as the copy takes. On a busy system, move the rows in batches instead, before detaching: create each month's partition **as a standalone table** (`CREATE TABLE shop.audit_log_2026_12 (LIKE shop.audit_log INCLUDING ALL)`), copy that month's rows into it, delete them from the default partition, then `ATTACH` it with a `CHECK` constraint (section 8). Then fix the scheduler and add the default-partition alert.

**A4.** No. Every status change (`pending → processing → sent`) would **move** the row to another partition, which is a delete plus an insert: a dead tuple, new index entries in the target partition, and never a HOT update (Lesson 11.6). The queue would churn far more than it does now. The existing design is better: one table, a **partial index** `WHERE status = 'pending'` that stays tiny (Lesson 11.3), and a regular cleanup of old `sent` rows. If `sent` jobs pile up into the hundreds of millions, partition by **`created_at`** by month and drop old months. A job's `created_at` never changes, so rows never move.

**A5.** Partition it by the **same key** as `orders`: `order_placed_at`, by month. Then a month of orders and its items are dropped together, and joins between matching partitions can be done partition by partition (turn on `enable_partitionwise_join`, which is off by default). `order_items` needs an `order_placed_at timestamptz NOT NULL` column (copied from the order at insert time) and the foreign key `(order_id, order_placed_at) REFERENCES orders (id, placed_at)`. That only works after `orders` itself is partitioned with primary key `(id, placed_at)`.

</details>

---

## Summary

- A **partitioned table** stores nothing itself. Rows are routed to **partitions**, which are normal tables with their own indexes, statistics and vacuum. Methods: **range**, **list**, **hash**.
- Generate partitions with **`\gexec`**. Ranges are `[FROM, TO)`. Use **UTC** boundaries.
- **Pruning** skips partitions, at plan time or at run time (`Subplans Removed: 22`). It needs a condition on the **bare key**. One month's revenue: 17 ms vs 22 ms. Partitioning is mainly a **data-management** tool. Queries without the key visit every partition (24 index scans instead of 1).
- **Retention:** `DETACH CONCURRENTLY` + `DROP` took 25 ms and 16 kB of WAL. `DELETE` of the same month wrote 14 MB of WAL and left 92,090 dead tuples.
- Every **primary key, unique constraint and foreign key** must include the partition key, and `id` alone is no longer guaranteed unique (2.2 million duplicates in the lab).
- The **default partition** prevents failed inserts but must stay empty. It blocks `CREATE … PARTITION OF` for ranges it already holds, and disables `DETACH CONCURRENTLY`.
- Index live partitioned tables with **`ON ONLY` + per-partition `CONCURRENTLY` + `ATTACH`**. Attach existing tables after a validated **`CHECK`** constraint (216 ms of locked scanning → 7 ms).
- **Too many partitions** hurt: 730 daily partitions took 8.9 ms to plan a query that 24 monthly ones planned in 0.3 ms.
- **Migration 018** partitions `shop.audit_log` by month with a default partition, `shop.create_audit_log_partitions()`, and a monthly `DROP`-based retention job.

**Next:** [Lesson 12.2: Multi-Tenancy Patterns](2_multi_tenancy_patterns.md). ShopNest becomes a marketplace with many sellers: shared tables with a `seller_id`, a schema per seller, or a database per seller?
