# Lesson 12.4: Zero-Downtime Migrations

> **Level:** Advanced · **Time:** about 90 minutes · **Needs:** Lessons 8.2 (batched procedures), 9.5 (`CREATE INDEX CONCURRENTLY`, `INVALID` indexes), 11.3 (lock modes, the lock queue, `lock_timeout`), 11.6 (dead tuples, `VACUUM`), 11.7 (WAL), 12.1 (why `order_items` needs `order_placed_at`), 12.2 (`app.seller_id`)

## What you'll learn

1. The two ways a migration takes a shop down: **holding a strong lock** (and the lock queue behind it) and **rewriting or scanning** a big table while holding it
2. `lock_timeout` plus a **retry loop** for every migration
3. Which `ADD COLUMN`s are instant and which **rewrite the table**
4. **Backfilling** millions of rows in batches without long locks or doubled table size
5. Adding `NOT NULL`, `CHECK`, `UNIQUE` and **foreign keys** in two steps: **`NOT VALID`** now, **`VALIDATE`** later, including PostgreSQL 18's `NOT NULL … NOT VALID`
6. Which **type changes** rewrite, and the expand/contract recipe for `int` → `bigint` on a primary key
7. **Expand / contract**: renaming and dropping columns while old and new app versions both run
8. **Migration 021:** `order_items.order_placed_at`, applied in five zero-downtime steps

> 🔄 This lesson adds **migration 021** as five files (`021a` … `021e`, section 9). Two of them must run **without** `-1`. No seed changes are needed: a trigger fills the new column, so `./seeds/reset.sh` keeps working.
>
> ⚠️ Timings are from PostgreSQL 18 in Docker on a laptop, on a 5-million-row lab table. On a 100-million-row table, multiply them by about 20. The **lock modes** are the same everywhere, and they're what matters.

---

## 0. Setup: a 5-million-row orders table

```sql
CREATE SCHEMA IF NOT EXISTS lab;

DROP TABLE IF EXISTS lab.zd_orders;
CREATE TABLE lab.zd_orders (
    id           int           GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    customer_id  bigint        NOT NULL,
    status       text          NOT NULL,
    total_amount numeric(12,2) NOT NULL,
    placed_at    timestamptz   NOT NULL
);

INSERT INTO lab.zd_orders (customer_id, status, total_amount, placed_at)
SELECT 1 + (g % 200000),
       CASE WHEN g % 100 < 85 THEN 'delivered' WHEN g % 100 < 95 THEN 'paid' ELSE 'cancelled' END,
       round((15 + (g % 250) * 0.85)::numeric, 2),
       timestamptz '2024-01-01 00:00+00' + g * interval '18 seconds'
FROM   generate_series(1, 5000000) AS g;            -- takes a minute or so

CREATE INDEX zd_orders_customer_idx ON lab.zd_orders (customer_id);
VACUUM ANALYZE lab.zd_orders;
-- 502 MB
```

(`id` is deliberately `int`, not `bigint`. Section 7 needs that.)

---

## 1. The ShopNest problem

Last Friday at 18:00, a developer ran this migration on production to add the new "sales region" feature:

```sql
ALTER TABLE shop.orders ADD COLUMN region text NOT NULL DEFAULT 'dhaka';  -- fine
UPDATE shop.orders SET region = …;                                         -- 100 M rows
ALTER TABLE shop.orders ADD CONSTRAINT orders_customer_fkey …;             -- re-adding an FK
```

Checkout stopped working for **eleven minutes**. Nothing was wrong with the SQL. It did exactly what was asked, while holding locks that blocked everyone else.

The team's next migration is bigger: Lesson 12.1 showed that partitioning `orders` needs an `order_placed_at` column in `order_items`, **filled in for every existing row**, `NOT NULL`, with a composite foreign key to `orders (id, placed_at)`. On production that's hundreds of millions of rows, and the shop can't close for it.

**Zero-downtime migration** means: every statement either takes only weak locks, or takes a strong lock for **milliseconds**. The rest of this lesson shows how for each kind of change.

---

## 2. What can go wrong: locks and rewrites

Every DDL statement takes a table lock (Lesson 11.3). Most `ALTER TABLE` forms take **`ACCESS EXCLUSIVE`**, which blocks even `SELECT`. That's fine if it's held for 5 ms. Two things turn it into an outage:

1. **Waiting for the lock.** While the `ALTER` waits for a long-running query to finish, every query that arrives after it queues **behind** it.
2. **Working while holding it.** Some `ALTER`s rewrite or scan the whole table while holding the lock.

### 2.1 The lock queue, seen live

Three sessions: a 12-second report, then the migration, then a checkout query 1 second later.

```sql
-- report:    BEGIN; SELECT count(*) FROM lab.zd_orders WHERE id < 10; SELECT pg_sleep(12); COMMIT;
-- migration: ALTER TABLE lab.zd_orders ADD COLUMN coupon_code text;
-- checkout:  SELECT status FROM lab.zd_orders WHERE id = 42;

SELECT application_name AS app, state, wait_event_type AS wait_type, wait_event,
       pg_blocking_pids(pid) AS blocked_by, left(query, 50) AS query, pid
FROM   pg_stat_activity
WHERE  application_name IN ('report', 'migration', 'checkout')
ORDER  BY backend_start;
```

```
    app    | state  | wait_type | wait_event | blocked_by |                       query                        | pid
-----------+--------+-----------+------------+------------+----------------------------------------------------+-----
 report    | active | Timeout   | PgSleep    | {}         | SELECT pg_sleep(12)                                | 127
 migration | active | Lock      | relation   | {127}      | ALTER TABLE lab.zd_orders ADD COLUMN coupon_code t | 128
 checkout  | active | Lock      | relation   | {128}      | SELECT status FROM lab.zd_orders WHERE id = 42     | 130
```

The checkout is blocked by the **migration** (`{128}`), which is blocked by the report. The `ALTER` itself would take 9 ms, but:

```
[checkout] done after 10.0 s
[migration] done after 11.0 s
```

A primary-key lookup took **10 seconds**. In production, that's every request to the orders table, piling up until the connection pool is exhausted.

### 2.2 `lock_timeout` + retry

The same scene, with `SET lock_timeout = '2s'` in the migration:

```
[migration] ERROR:  canceling statement due to lock timeout
[checkout] done after 1.0 s
[migration] done after 2.0 s
```

The migration gave up after 2 seconds and released its place in the queue, and the checkout went through. Now the migration has to **try again**. A small wrapper does that:

```bash
#!/usr/bin/env bash
# run_migration.sh FILE: apply one migration in a transaction, retrying on lock timeouts.
file="$1"
for attempt in 1 2 3 4 5; do
  if out=$(psql -v ON_ERROR_STOP=1 -1 -f "$file" 2>&1); then
    echo "applied $file (attempt $attempt)"; exit 0
  fi
  if grep -q "lock timeout" <<<"$out"; then
    echo "attempt $attempt: lock timeout, retrying in $((attempt * 2)) s"; sleep $((attempt * 2))
  else
    echo "$out"; exit 1                     # a real error: don't retry
  fi
done
echo "giving up on $file"; exit 1
```

With a 7-second report running and `SET LOCAL lock_timeout = '2s';` at the top of the migration file:

```
attempt 1: lock timeout, retrying in 2 s
attempt 2: lock timeout, retrying in 4 s
applied migration.sql (attempt 3)
```

> 🧭 **Rule 1:** every migration file starts with `SET LOCAL lock_timeout = '…'` (a few seconds at most), and is run by something that retries. Migration tools (Flyway, Sqitch, Rails, Prisma, …) can do this. Check that yours does, or wrap it.

The rest of the lesson is about **rule 2: never do slow work while holding a strong lock.**

---

## 3. Adding columns

```sql
\timing on
ALTER TABLE lab.zd_orders ADD COLUMN gift_note text;                                -- Time: 8.990 ms
ALTER TABLE lab.zd_orders ADD COLUMN channel text NOT NULL DEFAULT 'web';           -- Time: 13.990 ms
ALTER TABLE lab.zd_orders ADD COLUMN created_at timestamptz NOT NULL DEFAULT clock_timestamp();
-- Time: 16095.198 ms (00:16.095)
```

| `ADD COLUMN` | Time (5M rows) | Table file (`pg_relation_filenode`) |
|---|---|---|
| Nullable, no default | 9 ms | 17757 → 17757 (unchanged) |
| `NOT NULL DEFAULT 'web'` (constant) | 14 ms | unchanged |
| `DEFAULT clock_timestamp()` (volatile) | **16.1 s** | 17757 → **17784**: rewritten |

Since PostgreSQL 11, a **constant** default isn't written into 5 million rows. It's stored **once** in the catalog, and rows that predate the column read it from there:

```sql
ALTER TABLE lab.zd_orders ADD COLUMN source text NOT NULL DEFAULT 'web';
SELECT attname, atthasmissing, attmissingval
FROM   pg_attribute WHERE attrelid = 'lab.zd_orders'::regclass AND attname = 'source';
```

```
 attname | atthasmissing | attmissingval
---------+---------------+---------------
 source  | t             | {web}
```

A **volatile** default (`clock_timestamp()`, `random()`, `gen_random_uuid()`) must produce a **different** value per row, so PostgreSQL rewrites the whole table, holding `ACCESS EXCLUSIVE` for those 16 seconds. (`now()` is fine: it's the same for the whole statement, so it counts as constant here.)

**Safe pattern for a volatile or computed value:**

1. `ADD COLUMN … ` nullable, no default (instant).
2. `ALTER COLUMN … SET DEFAULT …` (instant: it only affects **future** inserts).
3. Backfill old rows in batches (section 4).
4. Add `NOT NULL` in two steps (section 5).

---

## 4. Backfilling millions of rows

Fill a new nullable `region` column for all 5 million orders.

### 4.1 One big `UPDATE`

```sql
ALTER TABLE lab.zd_orders ADD COLUMN region text;
UPDATE lab.zd_orders
SET    region = (ARRAY['dhaka', 'chattogram', 'khulna', 'sylhet'])[1 + customer_id % 4];
```

Five seconds in, a customer's order is updated by checkout:

```sql
SET lock_timeout = '3s';
UPDATE lab.zd_orders SET status = 'shipped' WHERE id = 42;
```

```
ERROR:  canceling statement due to lock timeout
CONTEXT:  while updating tuple (0,42) in relation "zd_orders"
```

The big `UPDATE` has already **row-locked** order 42 (Lesson 11.3), and it keeps every row lock until it commits, **97 seconds** later. Afterwards:

```
dead tuples: 5000000
size: 1246 MB          (was 502 MB)
```

Every row now has a dead old version (Lesson 11.1), and the table and its indexes more than doubled. One transaction also kept a snapshot open for 97 seconds, holding back `VACUUM` everywhere (Lesson 11.6), and wrote gigabytes of WAL in one burst that replicas must replay (Lesson 14.3).

### 4.2 In batches

Update 50,000 rows per transaction, by primary-key range, and **commit each batch** (Lesson 8.2's procedure pattern):

```sql
CREATE OR REPLACE PROCEDURE lab.backfill_region(p_batch int DEFAULT 50000)
LANGUAGE plpgsql
AS $$
DECLARE
    v_last_id int := 0;
    v_max_id  int;
BEGIN
    SELECT max(id) INTO v_max_id FROM lab.zd_orders;
    WHILE v_last_id < v_max_id LOOP
        UPDATE lab.zd_orders
        SET    region = (ARRAY['dhaka', 'chattogram', 'khulna', 'sylhet'])[1 + customer_id % 4]
        WHERE  id > v_last_id AND id <= v_last_id + p_batch
        AND    region IS NULL;                    -- idempotent: safe to re-run after a crash
        v_last_id := v_last_id + p_batch;
        COMMIT;                                   -- release row locks, end the snapshot
    END LOOP;
END;
$$;

CALL lab.backfill_region(50000);                  -- Time: 73049.751 ms (01:13.050)
```

The same checkout update during the backfill: **`Time: 26.991 ms`**. Each batch holds its row locks for well under a second.

But the table still ended up at **1,286 MB**, with **5,000,001** dead tuples: nothing cleaned up between batches, so every new row version went to new pages.

### 4.3 Batches + `VACUUM`

`VACUUM` can't run inside a procedure or transaction, so drive the batches from psql. `\gexec` (Lesson 12.1) runs each generated statement in its own transaction, with a `VACUUM` after every 10th batch:

```sql
\set ON_ERROR_STOP on
SELECT format('UPDATE lab.zd_orders SET region = (ARRAY[''dhaka'',''chattogram'',''khulna'',''sylhet''])[1 + customer_id %% 4] WHERE id > %s AND id <= %s AND region IS NULL',
              b * 50000, (b + 1) * 50000),
       CASE WHEN b % 10 = 9 THEN 'VACUUM lab.zd_orders' END
FROM   generate_series(0, 99) AS b
\gexec
```

(`%%` is a literal `%` inside `format()`.)

| Backfill of 5M rows | Time | Concurrent row update | Table after (from 620 MB) | WAL |
|---|---|---|---|---|
| One `UPDATE` | 97 s | **blocked** (lock timeout) | 1,246 MB (from 502 MB) | (gigabytes, in one burst) |
| Batches of 50,000 | 73 s | 27 ms | **1,286 MB** | 2,668 MB |
| Batches + `VACUUM` every 10 | 161 s | fast | **821 MB** | 2,620 MB |

(Between runs the table was rebuilt with `VACUUM FULL`. It started at 620 MB because the earlier `created_at` rewrite filled in the new columns.)

Batch + `VACUUM` is slower in total, and that's fine: nobody is waiting for it. What matters is that **no single transaction holds locks or a snapshot for long**, and the space freed by one round of batches is reused by the next.

> 🧭 **Backfill checklist:** batches by primary-key range (not `OFFSET`, Lesson 10.4); `WHERE new_col IS NULL` so it can resume after a failure; commit per batch; `VACUUM` every few batches; watch replication lag (Lesson 14.3) and sleep between batches if replicas fall behind. Run it in a quiet hour, not at 18:00 on a Friday.

---

## 5. `NOT NULL` without a long lock

`region` is now filled for every row. Make it `NOT NULL`.

### 5.1 Directly: scans while holding `ACCESS EXCLUSIVE`

```sql
ALTER TABLE lab.zd_orders ALTER COLUMN region SET NOT NULL;     -- Time: 557.961 ms
```

PostgreSQL must check all 5 million rows for NULLs, and it does that **while holding `ACCESS EXCLUSIVE`** (verified with `pg_locks` inside a transaction). On 100 million rows, that's about ten seconds with every query on the table queued behind it.

### 5.2 PostgreSQL 18: `NOT NULL … NOT VALID`, then `VALIDATE`

PostgreSQL 18 lets a `NOT NULL` constraint be added **without checking existing rows**, and validated later:

```sql
ALTER TABLE lab.zd_orders
    ADD CONSTRAINT zd_orders_region_not_null NOT NULL region NOT VALID;      -- Time: 19.708 ms

SELECT conname, contype, convalidated
FROM   pg_constraint WHERE conrelid = 'lab.zd_orders'::regclass AND conname LIKE '%region%';
```

```
          conname          | contype | convalidated
---------------------------+---------+--------------
 zd_orders_region_not_null | n       | f
```

It's enforced for **new and updated rows immediately**:

```sql
INSERT INTO lab.zd_orders (customer_id, status, total_amount, placed_at, region)
VALUES (1, 'paid', 10, now(), NULL);
```

```
ERROR:  null value in column "region" of relation "zd_orders" violates not-null constraint
```

Then check the old rows:

```sql
ALTER TABLE lab.zd_orders VALIDATE CONSTRAINT zd_orders_region_not_null;  -- Time: 550.931 ms
```

The same 0.55 s scan as `SET NOT NULL`, but `VALIDATE` holds only **`SHARE UPDATE EXCLUSIVE`**, which doesn't block reads or writes. Afterwards `\d` shows the column as `not null` (`convalidated = t`).

### 5.3 Before PostgreSQL 18: via a `CHECK` constraint

```sql
ALTER TABLE lab.zd_orders ADD CONSTRAINT zd_orders_region_not_null_chk
    CHECK (region IS NOT NULL) NOT VALID;                                    -- 6 ms
ALTER TABLE lab.zd_orders VALIDATE CONSTRAINT zd_orders_region_not_null_chk;  -- 396 ms, weak lock
ALTER TABLE lab.zd_orders ALTER COLUMN region SET NOT NULL;                  -- 6 ms: no scan!
ALTER TABLE lab.zd_orders DROP CONSTRAINT zd_orders_region_not_null_chk;     -- 6 ms
```

Since PostgreSQL 12, `SET NOT NULL` skips its scan when a **validated** `CHECK (col IS NOT NULL)` already proves there are no NULLs. You'll see this recipe in older codebases.

| Step | Lock held | Time (5M rows) |
|---|---|---|
| `SET NOT NULL` | `ACCESS EXCLUSIVE` (blocks everything) | 558 ms |
| `ADD … NOT NULL … NOT VALID` (PG 18) | `ACCESS EXCLUSIVE`, briefly | 20 ms |
| `VALIDATE CONSTRAINT` (`NOT NULL` or `CHECK`) | **`SHARE UPDATE EXCLUSIVE`** (reads and writes continue) | 396–551 ms |

---

## 6. Constraints and indexes

### 6.1 Foreign keys: `NOT VALID`, then `VALIDATE`

Adding a foreign key from the 5-million-row table to a 200,000-row `lab.zd_customers`:

```sql
ALTER TABLE lab.zd_orders ADD CONSTRAINT zd_orders_customer_fkey
    FOREIGN KEY (customer_id) REFERENCES lab.zd_customers (id);           -- Time: 710.574 ms
```

During those 0.7 seconds it holds **`SHARE ROW EXCLUSIVE` on both tables**, which blocks every `INSERT`, `UPDATE` and `DELETE` on orders **and** customers. The two-step version:

```sql
ALTER TABLE lab.zd_orders ADD CONSTRAINT zd_orders_customer_fkey
    FOREIGN KEY (customer_id) REFERENCES lab.zd_customers (id) NOT VALID;  -- Time: 7.195 ms
ALTER TABLE lab.zd_orders VALIDATE CONSTRAINT zd_orders_customer_fkey;      -- Time: 686.845 ms
```

```
   step   |     relation     |           mode
----------+------------------+--------------------------
 VALIDATE | lab.zd_orders    | ShareUpdateExclusiveLock
 VALIDATE | lab.zd_customers | RowShareLock
```

`NOT VALID` still takes the strong lock, but only for 7 ms, and from then on it checks every new or changed row. `VALIDATE` does the 0.7 s scan with locks that block **no** reads or writes. `CHECK` constraints work the same way (`… CHECK (…) NOT VALID`, then `VALIDATE`).

### 6.2 Unique constraints: build the index first

```sql
ALTER TABLE lab.zd_orders ADD CONSTRAINT zd_orders_id_placed_key UNIQUE (id, placed_at);
-- Time: 1749.223 ms, holding AccessExclusiveLock (blocks even SELECT)
```

Instead, build the index without blocking (Lesson 9.5), then turn it into a constraint:

```sql
CREATE UNIQUE INDEX CONCURRENTLY zd_orders_id_placed_key ON lab.zd_orders (id, placed_at);
ALTER TABLE lab.zd_orders ADD CONSTRAINT zd_orders_id_placed_key UNIQUE USING INDEX zd_orders_id_placed_key;
-- Time: 0.450 ms
```

The same trick works for primary keys (`ADD CONSTRAINT … PRIMARY KEY USING INDEX …`, section 7).

### 6.3 Indexes

Covered in Lessons 9.5 and 11.3: always **`CREATE INDEX CONCURRENTLY`** and **`DROP INDEX CONCURRENTLY`** on live tables. Remember:

- `CONCURRENTLY` **can't run inside a transaction**, so a migration file containing it must be run **without** `-1`, and must contain nothing that needs to be atomic with it.
- A failed concurrent build leaves an **`INVALID`** index behind. Make the file re-runnable: `DROP INDEX CONCURRENTLY IF EXISTS …;` first.

---

## 7. Changing column types

Some type changes only touch the catalog; others rewrite the table **and rebuild its indexes**, under `ACCESS EXCLUSIVE`:

```sql
SELECT pg_relation_filenode('lab.zd_orders');                         -- 17804
ALTER TABLE lab.zd_orders ALTER COLUMN status TYPE varchar(20);       -- 11.4 s   → 17826 (rewritten)
ALTER TABLE lab.zd_orders ALTER COLUMN status TYPE varchar(50);       -- 51 ms    → 17826
ALTER TABLE lab.zd_orders ALTER COLUMN status TYPE text;              -- 35 ms    → 17826
ALTER TABLE lab.zd_orders ALTER COLUMN id     TYPE bigint;            -- 19.6 s   → 17839 (rewritten)
```

| Change | Rewrite? |
|---|---|
| `varchar(n)` → larger `varchar(m)`, `varchar` → `text` | No: catalog only |
| `text` → `varchar(n)` (or a smaller `n`) | **Yes** |
| `int` → `bigint`, `numeric(10,2)` → `numeric(12,4)`, `timestamp` → `timestamptz` | **Yes** (and indexes rebuilt) |

### 7.1 `int` → `bigint` on a primary key

ShopNest's tables use `bigint` ids from day one, but many real tables don't, and an `int` id overflows at **2,147,483,647**. The `ALTER COLUMN … TYPE bigint` above blocked the table for 19.6 seconds on 5 million rows. At 2 billion rows it's hours. The **expand/contract** way, tested on a 200,000-row table:

```sql
-- 1. Expand: a new bigint column, kept in sync for new and changed rows
ALTER TABLE lab.zd_events ADD COLUMN id_new bigint;

CREATE FUNCTION lab.zd_events_sync_id() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN NEW.id_new := NEW.id; RETURN NEW; END $$;

CREATE TRIGGER zd_events_sync_id_trg BEFORE INSERT OR UPDATE ON lab.zd_events
    FOR EACH ROW EXECUTE FUNCTION lab.zd_events_sync_id();

-- 2. Backfill old rows in batches (section 4)
UPDATE lab.zd_events SET id_new = id WHERE id_new IS NULL AND id <= 200000;

-- 3. Unique index and NOT NULL, without long locks (sections 5 and 6)
CREATE UNIQUE INDEX CONCURRENTLY zd_events_id_new_key ON lab.zd_events (id_new);
ALTER TABLE lab.zd_events ADD CONSTRAINT zd_events_id_new_not_null NOT NULL id_new NOT VALID;
ALTER TABLE lab.zd_events VALIDATE CONSTRAINT zd_events_id_new_not_null;

-- 4. The switch: one short transaction
BEGIN;
SET LOCAL lock_timeout = '2s';
LOCK TABLE lab.zd_events IN ACCESS EXCLUSIVE MODE;
SELECT max(id) + 1 AS next_id FROM lab.zd_events \gset
ALTER TABLE lab.zd_events DROP CONSTRAINT zd_events_pkey;
ALTER TABLE lab.zd_events ALTER COLUMN id DROP IDENTITY;
ALTER TABLE lab.zd_events RENAME COLUMN id TO id_old;
ALTER TABLE lab.zd_events RENAME COLUMN id_new TO id;
ALTER TABLE lab.zd_events ADD CONSTRAINT zd_events_pkey PRIMARY KEY USING INDEX zd_events_id_new_key;
ALTER TABLE lab.zd_events ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (START WITH :next_id);
DROP TRIGGER zd_events_sync_id_trg ON lab.zd_events;
ALTER TABLE lab.zd_events ALTER COLUMN id_old DROP NOT NULL;
COMMIT;

-- 5. Contract, later: once no code reads id_old
ALTER TABLE lab.zd_events DROP COLUMN id_old;
DROP FUNCTION lab.zd_events_sync_id();
```

```sql
INSERT INTO lab.zd_events (kind) VALUES ('click') RETURNING id;   -- 200001
```

```
 Column  |  Type  | Collation | Nullable |           Default
---------+--------+-----------+----------+------------------------------
 kind    | text   |           | not null |
 payload | text   |           |          |
 id      | bigint |           | not null | generated always as identity
Indexes:
    "zd_events_pkey" PRIMARY KEY, btree (id)
```

Every step either takes weak locks or holds `ACCESS EXCLUSIVE` for milliseconds. The new identity continues at 200001, with a `bigint` sequence. Note that `id` is now the **last** column: code that relies on column order (`SELECT *` into a fixed tuple, `INSERT … VALUES` without a column list) must not exist. If other tables have foreign keys to this primary key, they need the same treatment, first.

---

## 8. Expand / contract: renames and drops

Schema changes and code deploys don't happen at the same instant. During a rolling deploy, the **old** and **new** app versions run **at the same time**, so every intermediate schema must work for both.

**Dropping a column** is instant:

```sql
ALTER TABLE lab.zd_orders DROP COLUMN gift_note;     -- Time: 7.167 ms
```

PostgreSQL only marks it as dropped (`attisdropped`, shown as `........pg.dropped.6........` in `pg_attribute`). Its space is reclaimed as rows are rewritten. The danger is the **old app version**, which still selects or inserts `gift_note` and starts failing the moment it's gone. Order matters:

1. Deploy code that no longer reads or writes the column.
2. Then `DROP COLUMN`.

**Renaming a column** (`ALTER TABLE … RENAME COLUMN full_name TO display_name`) is also instant, and breaks every old app instance at once. The zero-downtime way is **expand / contract**:

| Step | Schema | App |
|---|---|---|
| 1. **Expand** | Add `display_name` (nullable); trigger copies `full_name` ↔ `display_name` on every write | Old version still uses `full_name` |
| 2. Backfill | Batched `UPDATE … SET display_name = full_name WHERE display_name IS NULL` | — |
| 3. Switch reads/writes | — | Deploy: use `display_name` only |
| 4. Constrain | `NOT NULL … NOT VALID` + `VALIDATE` on `display_name` | — |
| 5. **Contract** | Drop the trigger, then `full_name` | Old version is gone everywhere |

The `int` → `bigint` recipe in section 7.1 is the same pattern. So is migration 021.

---

## 9. Migration 021: `order_items.order_placed_at`

Goal (Lesson 12.1, section 7.3): every order item carries its order's `placed_at`, `NOT NULL`, with a foreign key `(order_id, order_placed_at) → orders (id, placed_at)`. That's step one towards partitioning orders and order items by month. The rows exist and the shop is open, so the migration runs as **five files**.

### 9.1 `021a`: expand (transaction)

```sql
-- migrations/021a_order_items_order_placed_at_expand.sql      (run with -1)
-- Step 1 of migration 021 (Lesson 12.4): add order_items.order_placed_at,
-- the first step towards partitioning orders and order_items by month (Lesson 12.1).
SET LOCAL lock_timeout = '3s';

-- Nullable, no default: a catalog-only change, instant on any table size
ALTER TABLE shop.order_items ADD COLUMN order_placed_at timestamptz;

COMMENT ON COLUMN shop.order_items.order_placed_at IS
    'Copy of orders.placed_at, kept in sync by trigger and FK (ON UPDATE CASCADE). Future partition key.';

-- From now on, every new or re-pointed order item gets the value from its order,
-- so the backfill only has to deal with rows that existed before this moment.
CREATE OR REPLACE FUNCTION shop.set_order_placed_at()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    SELECT o.placed_at INTO NEW.order_placed_at
    FROM   shop.orders o
    WHERE  o.id = NEW.order_id;
    RETURN NEW;
END;
$$;

CREATE TRIGGER order_items_set_order_placed_at_trg
    BEFORE INSERT OR UPDATE OF order_id ON shop.order_items
    FOR EACH ROW
    EXECUTE FUNCTION shop.set_order_placed_at();
```

The trigger makes the column the **database's** job: the app (and the seed files) don't have to change, and a wrong value supplied by the app is overwritten with the right one.

### 9.2 `021b`: the unique index (no transaction)

```sql
-- migrations/021b_orders_id_placed_at_index.sql      (run WITHOUT -1: CONCURRENTLY can't run in a transaction)
-- Step 2: the unique index the new foreign key will point at, built without blocking writes.
SET lock_timeout = '3s';
DROP INDEX CONCURRENTLY IF EXISTS shop.orders_id_placed_at_key;   -- leftover INVALID index from a failed run
CREATE UNIQUE INDEX CONCURRENTLY orders_id_placed_at_key ON shop.orders (id, placed_at);
```

### 9.3 `021c`: constraints, `NOT VALID` (transaction)

```sql
-- migrations/021c_order_items_constraints_not_valid.sql      (run with -1)
-- Step 3: constraints that apply to NEW rows at once; old rows are checked later (021e).
SET LOCAL lock_timeout = '3s';

-- Turn the index into a constraint (instant: the index already exists)
ALTER TABLE shop.orders
    ADD CONSTRAINT orders_id_placed_at_key UNIQUE USING INDEX orders_id_placed_at_key;

ALTER TABLE shop.order_items
    ADD CONSTRAINT order_items_order_placed_at_not_null NOT NULL order_placed_at NOT VALID,
    ADD CONSTRAINT order_items_order_placed_at_fkey
        FOREIGN KEY (order_id, order_placed_at) REFERENCES shop.orders (id, placed_at)
        ON UPDATE CASCADE ON DELETE CASCADE
        NOT VALID;
```

`ON UPDATE CASCADE`: if an order's `placed_at` is ever corrected, its items follow automatically. `ON DELETE CASCADE` matches the existing `order_items_order_seller_fkey` from Lesson 12.2.

### 9.4 `021d`: backfill (no transaction)

```sql
-- migrations/021d_order_items_backfill.sql      (run WITHOUT -1: each batch commits on its own)
-- Step 4: fill order_placed_at for old rows, 10,000 orders per batch, VACUUM every 10 batches.
\set ON_ERROR_STOP on
SET lock_timeout = '3s';

SELECT format($q$UPDATE shop.order_items oi
                 SET    order_placed_at = o.placed_at
                 FROM   shop.orders o
                 WHERE  o.id = oi.order_id
                 AND    oi.order_id > %s AND oi.order_id <= %s
                 AND    oi.order_placed_at IS NULL$q$, b * 10000, (b + 1) * 10000),
       CASE WHEN b % 10 = 9 THEN 'VACUUM shop.order_items' END
FROM   generate_series(0, (SELECT coalesce(max(order_id), 0) / 10000 FROM shop.order_items)) AS b
\gexec

SELECT count(*) AS rows_still_null FROM shop.order_items WHERE order_placed_at IS NULL;
```

(`$q$ … $q$` is dollar quoting, Lesson 8.1, so the quotes inside the `UPDATE` don't need escaping.)

### 9.5 `021e`: validate (transaction)

```sql
-- migrations/021e_order_items_validate.sql      (run with -1)
-- Step 5: prove the old rows are valid. Scans, but with locks that don't block reads or writes.
SET LOCAL lock_timeout = '3s';
ALTER TABLE shop.order_items VALIDATE CONSTRAINT order_items_order_placed_at_not_null;
ALTER TABLE shop.order_items VALIDATE CONSTRAINT order_items_order_placed_at_fkey;
```

### 9.6 Run it

```bash
psql -h localhost -U shopnest_app -d shopnest_dev -v ON_ERROR_STOP=1 -1 -f migrations/021a_order_items_order_placed_at_expand.sql
psql -h localhost -U shopnest_app -d shopnest_dev -v ON_ERROR_STOP=1    -f migrations/021b_orders_id_placed_at_index.sql
psql -h localhost -U shopnest_app -d shopnest_dev -v ON_ERROR_STOP=1 -1 -f migrations/021c_order_items_constraints_not_valid.sql
psql -h localhost -U shopnest_app -d shopnest_dev -v ON_ERROR_STOP=1    -f migrations/021d_order_items_backfill.sql
psql -h localhost -U shopnest_app -d shopnest_dev -v ON_ERROR_STOP=1 -1 -f migrations/021e_order_items_validate.sql
```

Between `021c` and `021d`, a new order item already gets the column from the trigger, while old rows are still NULL (allowed until `021e`, because the `NOT NULL` isn't validated yet):

```sql
BEGIN;
SET LOCAL app.seller_id = '1';
INSERT INTO shop.order_items (order_id, product_id, quantity, unit_price)
VALUES (12, 14, 1, 30.00)
RETURNING order_id, product_id, order_placed_at;
COMMIT;
```

```
 order_id | product_id |    order_placed_at
----------+------------+------------------------
       12 |         14 | 2026-12-05 13:20:00+00
```

```
 old_rows_null | total
---------------+-------
            17 |    18
```

`021d` fills them (`UPDATE 17`, `rows_still_null = 0`), and `021e` validates both constraints. (That test row added to order 12 goes away with the next `./seeds/reset.sh`.)

```sql
\d shop.order_items
```

```
     Column      |           Type           | Collation | Nullable | Default
-----------------+--------------------------+-----------+----------+---------
 …
 order_placed_at | timestamp with time zone |           | not null |
…
Foreign-key constraints:
    "order_items_order_placed_at_fkey" FOREIGN KEY (order_id, order_placed_at) REFERENCES shop.orders(id, placed_at) ON UPDATE CASCADE ON DELETE CASCADE
    "order_items_order_seller_fkey" FOREIGN KEY (order_id, seller_id) REFERENCES shop.orders(id, seller_id) ON DELETE CASCADE
    "order_items_product_seller_fkey" FOREIGN KEY (product_id, seller_id) REFERENCES shop.products(id, seller_id) ON DELETE RESTRICT
Triggers:
    order_items_set_order_placed_at_trg BEFORE INSERT OR UPDATE OF order_id ON shop.order_items FOR EACH ROW EXECUTE FUNCTION shop.set_order_placed_at()
```

And it stays consistent:

```sql
UPDATE shop.orders SET placed_at = placed_at + interval '1 hour' WHERE id = 12;
SELECT order_id, product_id, order_placed_at FROM shop.order_items WHERE order_id = 12;
```

```
 order_id | product_id |    order_placed_at
----------+------------+------------------------
       12 |          3 | 2026-12-05 14:20:00+00
       12 |         14 | 2026-12-05 14:20:00+00
```

The cascade updated both items. And an app that sends a wrong date (`order_placed_at = '2020-01-01'`) gets the right one stored, courtesy of the trigger.

---

## 10. Cheat sheet

| Operation | Naive version | Zero-downtime version |
|---|---|---|
| Add a nullable column / constant default | Already safe (ms) | + `lock_timeout` |
| Add a column with a volatile default | Rewrites the table under `ACCESS EXCLUSIVE` | Nullable column + `SET DEFAULT` + batched backfill |
| Backfill | One `UPDATE`: long row locks, doubled table | Batches by key range, commit each, `VACUUM` between |
| `SET NOT NULL` | Scan under `ACCESS EXCLUSIVE` | `ADD … NOT NULL col NOT VALID` + `VALIDATE` (PG 18), or `CHECK … NOT VALID` + `VALIDATE` + `SET NOT NULL` |
| Add a foreign key / `CHECK` | Scan holding write-blocking locks | `… NOT VALID` + `VALIDATE CONSTRAINT` |
| Add a unique constraint / primary key | Index build under `ACCESS EXCLUSIVE` | `CREATE UNIQUE INDEX CONCURRENTLY` + `ADD CONSTRAINT … USING INDEX` |
| Create / drop an index | Blocks writes (`SHARE`) / everything | `CREATE` / `DROP INDEX CONCURRENTLY`, outside a transaction |
| Change a type that rewrites (`int` → `bigint`) | Rewrite + index rebuild under `ACCESS EXCLUSIVE` | New column + sync trigger + backfill + short switch |
| Rename a column | Breaks the running app | Expand / contract |
| Drop a column | Breaks the running app | Deploy code first, then drop |

Before **every** production migration: `SET LOCAL lock_timeout`, a retry loop, and a quick look for long transactions:

```sql
SELECT pid, now() - xact_start AS xact_age, state, left(query, 60)
FROM   pg_stat_activity
WHERE  xact_start < now() - interval '1 minute'
ORDER  BY xact_start;
```

---

## 11. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| No `lock_timeout` in the migration | A 9 ms `ALTER` makes every query wait behind a long report | `SET LOCAL lock_timeout = '3s'` + retry |
| `ADD COLUMN … DEFAULT gen_random_uuid()` on a big table | Table rewritten while fully locked | Nullable column, `SET DEFAULT`, batched backfill |
| Backfilling with one `UPDATE` | Row locks for minutes; table doubles; replicas lag | Batches + commit + `VACUUM` |
| `ALTER COLUMN … SET NOT NULL` directly | Seconds to minutes of `ACCESS EXCLUSIVE` | `NOT NULL … NOT VALID` + `VALIDATE` |
| `ADD FOREIGN KEY` directly | Writes to **both** tables blocked during the scan | `NOT VALID` + `VALIDATE` |
| `ADD CONSTRAINT … UNIQUE (…)` directly | Index built under `ACCESS EXCLUSIVE` (1.7 s here) | `CREATE UNIQUE INDEX CONCURRENTLY` + `USING INDEX` |
| `CREATE INDEX CONCURRENTLY` in a `-1` migration | `cannot run inside a transaction block` | Put it in its own file, run without `-1` |
| Re-running a failed concurrent index build | `relation … already exists` (the `INVALID` leftover) | `DROP INDEX CONCURRENTLY IF EXISTS` first |
| `text` → `varchar(n)` "for validation" | Full rewrite | A `CHECK (length(col) <= n) NOT VALID` + `VALIDATE` |
| Renaming or dropping a column in the same deploy as the code change | Errors from old app instances during the rollout | Expand / contract |

---

## 12. Exercises

**Q1.** For each statement on a busy 100-million-row `shop.orders`, say whether it's safe as written. If not, why, and what would you run instead?

```sql
a) ALTER TABLE shop.orders ADD COLUMN notes text;
b) ALTER TABLE shop.orders ADD COLUMN tracking_id uuid NOT NULL DEFAULT gen_random_uuid();
c) ALTER TABLE shop.orders ALTER COLUMN currency TYPE varchar(3);
d) CREATE INDEX orders_status_idx ON shop.orders (status);
e) ALTER TABLE shop.orders ADD CONSTRAINT orders_total_positive_chk CHECK (total_amount > 0);
f) ALTER TABLE shop.orders DROP COLUMN notes;
```

**Q2.** Customer support wants a human-friendly, unique **order number** like `SN-00000042` on every order, old and new. Write the zero-downtime steps for `shop.orders`.

**Q3.** Rename `shop.customers.full_name` to `display_name` while two app versions run side by side for an hour. Write the expand-phase SQL (column + sync trigger).

**Q4.** `021d` crashed after batch 37 of 90 (the server restarted). What state is the table in, and what do you do? And if `021b` had failed halfway?

**Q5.** Why does `021d` use `lock_timeout`, and what would `statement_timeout` add? What value would you choose for each?

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.**
- a) **Safe**: nullable, no default: catalog only. Still add `lock_timeout`.
- b) **Unsafe**: volatile default → full rewrite under `ACCESS EXCLUSIVE`. Instead: add `tracking_id uuid` (nullable), `ALTER COLUMN tracking_id SET DEFAULT gen_random_uuid()` (new rows), batched backfill, then `NOT NULL … NOT VALID` + `VALIDATE`.
- c) **Unsafe**: `text` → `varchar(3)` rewrites the table. If the goal is "max 3 characters": `ADD CONSTRAINT orders_currency_len_chk CHECK (length(currency) = 3) NOT VALID` + `VALIDATE` (ShopNest already has `orders_currency_chk` for this, Lesson 3.3).
- d) **Unsafe**: blocks all writes for the whole build. `CREATE INDEX CONCURRENTLY`, in a file without `-1`.
- e) **Unsafe**: scans 100 M rows holding `ACCESS EXCLUSIVE`. Add it `NOT VALID`, then `VALIDATE CONSTRAINT`. (And check first whether any old order has `total_amount = 0`. `VALIDATE` will fail if one does.)
- f) **Instant, but only safe after** every running app version has stopped using `notes`.

**A2.**

```sql
-- 1. expand (one transaction)
BEGIN;
SET LOCAL lock_timeout = '3s';
ALTER TABLE shop.orders ADD COLUMN order_number text;
CREATE OR REPLACE FUNCTION shop.set_order_number()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    NEW.order_number := 'SN-' || lpad(NEW.id::text, 8, '0');
    RETURN NEW;
END;
$$;
CREATE TRIGGER orders_set_order_number_trg
    BEFORE INSERT ON shop.orders
    FOR EACH ROW
    EXECUTE FUNCTION shop.set_order_number();
COMMIT;

-- 2. backfill old orders in batches by id (one batch shown)
UPDATE shop.orders SET order_number = 'SN-' || lpad(id::text, 8, '0')
WHERE  order_number IS NULL AND id <= 10000;

-- 3. unique index without blocking, then constraints
SET lock_timeout = '3s';
CREATE UNIQUE INDEX CONCURRENTLY orders_order_number_key ON shop.orders (order_number);
BEGIN;
SET LOCAL lock_timeout = '3s';
ALTER TABLE shop.orders ADD CONSTRAINT orders_order_number_key UNIQUE USING INDEX orders_order_number_key;
ALTER TABLE shop.orders ADD CONSTRAINT orders_order_number_not_null NOT NULL order_number NOT VALID;
COMMIT;
ALTER TABLE shop.orders VALIDATE CONSTRAINT orders_order_number_not_null;
```

```
 id | order_number
----+--------------
 15 | SN-00000015      ← a new order, numbered by the trigger
  1 | SN-00000001      ← old orders, from the backfill
```

A column `DEFAULT` can't refer to another column (`id`), hence the trigger. A `BEFORE INSERT` trigger sees the identity value already assigned in `NEW.id`. A stored generated column (`GENERATED ALWAYS AS ('SN-' || lpad(id::text, 8, '0')) STORED`) would also work for new tables, but adding one to an existing table rewrites it.

**A3.**

```sql
BEGIN;
SET LOCAL lock_timeout = '3s';
ALTER TABLE shop.customers ADD COLUMN display_name text;

CREATE OR REPLACE FUNCTION shop.sync_customer_name()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        NEW.display_name := coalesce(NEW.display_name, NEW.full_name);
        NEW.full_name    := coalesce(NEW.full_name, NEW.display_name);
    ELSIF NEW.display_name IS DISTINCT FROM OLD.display_name THEN   -- new app wrote display_name
        NEW.full_name := NEW.display_name;
    ELSIF NEW.full_name IS DISTINCT FROM OLD.full_name THEN         -- old app wrote full_name
        NEW.display_name := NEW.full_name;
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER customers_sync_name_trg
    BEFORE INSERT OR UPDATE ON shop.customers
    FOR EACH ROW
    EXECUTE FUNCTION shop.sync_customer_name();
COMMIT;
```

Then backfill (`UPDATE … SET display_name = full_name WHERE display_name IS NULL`, in batches), deploy the new version, add `NOT NULL … NOT VALID` + `VALIDATE` on `display_name`, and when the old version is gone everywhere: drop the trigger, the function and `full_name`. Note that `full_name` is still `NOT NULL` (and has the not-blank check) until then. The trigger's `INSERT` branch makes sure inserts from the new version, which only know `display_name`, still satisfy it.

**A4.** Each batch committed on its own, so batches 1–37 are done and stay done, and nothing is half-written (a crashed transaction simply never committed, Lesson 11.7). The column is NULL for the rest, which is allowed because the `NOT NULL` isn't validated yet, and the trigger keeps handling new rows. **Run `021d` again**: `AND oi.order_placed_at IS NULL` skips finished rows, so it resumes where it stopped. If `021b` failed, the index is left `INVALID` (Lesson 9.5). Run `021b` again: its `DROP INDEX CONCURRENTLY IF EXISTS` removes the leftover first. Don't run `021c` until `021b` has succeeded: `USING INDEX` refuses an invalid index.

**A5.** `lock_timeout` makes a batch give up if it has to **wait for row locks** held by a long checkout transaction, instead of queueing (and making things queue behind it). A few seconds is right, followed by a retry. `statement_timeout` caps the total **run time** of each batch, a guard against a batch that is unexpectedly slow (a missing index, a bad plan) and would hold its row locks for minutes. Choose it at several times a normal batch's duration (e.g. 30 s if batches take ~2 s), and make the batch smaller if it fires.

</details>

---

## Summary

- Migrations cause outages by **waiting for** a strong lock (the lock queue: a 9 ms `ALTER` made a checkout wait **10 s**) or by **working while holding** one. Every migration: `SET LOCAL lock_timeout` + **retry**.
- `ADD COLUMN` nullable or with a **constant** default is instant (9–14 ms on 5M rows, `atthasmissing`). A **volatile** default rewrote the table in 16 s.
- **Backfill in batches**, committing each and running `VACUUM` between: one `UPDATE` took 97 s, blocked a concurrent row update and doubled the table; batches + `VACUUM` let it through in 27 ms and grew the table only 620 → 821 MB.
- **`NOT VALID` now, `VALIDATE` later** for `NOT NULL` (new in PostgreSQL 18), `CHECK` and foreign keys: the scan runs under `SHARE UPDATE EXCLUSIVE`, which blocks nothing. Unique constraints: `CREATE UNIQUE INDEX CONCURRENTLY` + `USING INDEX` (0.45 ms instead of 1.7 s fully locked).
- Type changes that rewrite (`int` → `bigint`: 19.6 s locked) become **new column + sync trigger + backfill + a short switch**.
- **Expand / contract** keeps old and new app versions working: add first, switch code, then drop.
- **Migration 021** added `order_items.order_placed_at` in five steps (expand, index, `NOT VALID` constraints, backfill, validate), ready for partitioning `orders` by month.

**Next:** [Lesson 13.1: Roles & Privileges](../../level_4/13_security/1_roles_privileges.md). Level 4 starts with security: separate roles for the app, analysts and admins, and least privilege with `GRANT` and `REVOKE`.
