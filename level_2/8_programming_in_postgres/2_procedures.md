# Lesson 8.2: Stored Procedures (`CREATE PROCEDURE`)

> **Level:** Intermediate · **Time:** about 90 minutes · **Needs:** Lessons 6.1 (JSONB), 7.1 (transactions, `statement_timeout`), 7.2 (`ON CONFLICT`), 7.3 (`labs/sales_history.sql`), 8.1 (functions, PL/pgSQL)

## What you'll learn

1. Why one big archiving statement hurts a live shop: 246,122 orders in one transaction kept a refund **waiting 2.3 s** and then **lost it** (`UPDATE 0`); cancelled after 1 s, it archived **nothing** and still wrote 31 MB of WAL
2. **Procedures vs functions**: `CALL` instead of `SELECT`, `IN`/`INOUT`/`OUT` parameters instead of `RETURNS`, and **`COMMIT` inside the body**
3. Running **`shop.archive_old_orders`** (**migration 014**): batches that commit one by one, order lines and payments kept as JSONB, a safe re-run
4. What `COMMIT` inside a procedure really does: a **new transaction** (new transaction ID, `SET LOCAL` gone), loops that commit, and a `statement_timeout` that covers the whole `CALL`
5. The **five ways to get `invalid transaction termination`**: `BEGIN` around the `CALL`, a function caller, a `SET` clause, `SECURITY DEFINER`, and an `EXCEPTION` block (which gives its own error)
6. The batch loop at scale: **23.1 s** without an index for the batch query (106 ms per batch), **6.0 s** with one (2.6 ms per batch); batch sizes 100 / 1,000 / 10,000; a run cancelled after 52,000 orders and **resumed** where it stopped
7. **`FOR UPDATE SKIP LOCKED`**: an order locked by a checkout was skipped and archived the next night, not waited for

> 🔄 This lesson adds **migration 014** (`shop.archived_orders` and `shop.archive_old_orders`, section 0) and one table to the `TRUNCATE` line of `seeds/001_seed_core.sql`. Section 8 uses the million orders of `labs/sales_history.sql` (Lesson 7.3); `./seeds/reset.sh` removes them.

All timings were measured on PostgreSQL 18.7 in a Podman container on a 12-core machine. Your numbers will differ; the ratios between them are what matter.

---

## 0. Setup: migration 014

Create `migrations/014_order_archiving.sql`:

```sql
-- migrations/014_order_archiving.sql
-- Cold archive table for old completed/cancelled orders + nightly archiving procedure.

CREATE TABLE shop.archived_orders (
    id           bigint        PRIMARY KEY,
    public_id    uuid          NOT NULL,
    customer_id  bigint        NOT NULL,
    status       text          NOT NULL,
    total_amount numeric(12,2) NOT NULL,
    currency     text          NOT NULL,
    placed_at    timestamptz   NOT NULL,
    items        jsonb         NOT NULL DEFAULT '[]'::jsonb,
    payments     jsonb         NOT NULL DEFAULT '[]'::jsonb,
    archived_at  timestamptz   NOT NULL DEFAULT now()
);

CREATE INDEX archived_orders_customer_id_idx
    ON shop.archived_orders (customer_id);

CREATE OR REPLACE PROCEDURE shop.archive_old_orders(
    IN    p_older_than     timestamptz,
    IN    p_batch_size     int DEFAULT 1000,
    INOUT p_archived_count int DEFAULT 0
)
LANGUAGE plpgsql
AS $$
DECLARE
    v_batch_count int;
    v_batch_ids   bigint[];
BEGIN
    IF p_batch_size <= 0 THEN
        RAISE EXCEPTION 'p_batch_size must be positive, got %', p_batch_size;
    END IF;

    p_archived_count := 0;

    LOOP
        -- 1. Pick one batch of eligible old orders without blocking live rows
        SELECT array_agg(id)
        INTO   v_batch_ids
        FROM (
            SELECT id
            FROM   shop.orders
            WHERE  status IN ('delivered', 'cancelled', 'refunded')
              AND  placed_at < p_older_than
            ORDER  BY placed_at, id
            LIMIT  p_batch_size
            FOR UPDATE SKIP LOCKED
        ) batch;

        EXIT WHEN v_batch_ids IS NULL;

        -- 2. Snapshot order + items + payments into archived_orders
        INSERT INTO shop.archived_orders
            (id, public_id, customer_id, status, total_amount, currency, placed_at, items, payments)
        SELECT o.id, o.public_id, o.customer_id, o.status, o.total_amount, o.currency, o.placed_at,
               coalesce((
                   SELECT jsonb_agg(jsonb_build_object(
                       'product_id', oi.product_id,
                       'quantity',   oi.quantity,
                       'unit_price', oi.unit_price
                   ))
                   FROM shop.order_items oi WHERE oi.order_id = o.id
               ), '[]'::jsonb),
               coalesce((
                   SELECT jsonb_agg(jsonb_build_object(
                       'id',           pay.id,
                       'amount',       pay.amount,
                       'status',       pay.status,
                       'provider_ref', pay.provider_ref
                   ))
                   FROM shop.payments pay WHERE pay.order_id = o.id
               ), '[]'::jsonb)
        FROM   shop.orders o
        WHERE  o.id = ANY(v_batch_ids)
        ON CONFLICT (id) DO NOTHING;

        -- 3. Delete payments first (ON DELETE RESTRICT), then orders (order_items cascades)
        DELETE FROM shop.payments WHERE order_id = ANY(v_batch_ids);
        DELETE FROM shop.orders   WHERE id = ANY(v_batch_ids);

        GET DIAGNOSTICS v_batch_count = ROW_COUNT;
        p_archived_count := p_archived_count + v_batch_count;

        RAISE NOTICE 'Archived batch of % orders (total: %)', v_batch_count, p_archived_count;

        -- 4. Commit this batch: releases locks and keeps WAL small!
        COMMIT;
    END LOOP;
END;
$$;
```

Sections 3 to 8 go through it. Apply it in a transaction:

```bash
psql -h localhost -U shopnest_app -d shopnest_dev \
     -v ON_ERROR_STOP=1 -1 -f migrations/014_order_archiving.sql
```

```
CREATE TABLE
CREATE INDEX
CREATE PROCEDURE
```

(Creating a procedure inside `-1` is fine. Only *running* one that commits needs to be outside a transaction block, section 6.)

`archived_orders` has no foreign keys (customers may be deleted one day; the archive keeps their orders anyway), but `reset.sh` must still empty it, or archived seed orders would collide with the reloaded ones on `id`. Add it at the front of the `TRUNCATE` in `seeds/001_seed_core.sql`:

```sql
TRUNCATE shop.archived_orders, shop.payments, shop.flash_sales, shop.order_items, shop.product_tags, shop.tags, shop.orders,
         shop.products, shop.customers, shop.categories RESTART IDENTITY;
```

psql lists procedures with **`\dfp`** (`p` for procedure; `\dp` is something else, table privileges):

```
shopnest_dev=> \dfp shop.*arch*
                                                                                List of functions
 Schema |        Name        | Result data type |                                                   Argument data types                                                    | Type
--------+--------------------+------------------+--------------------------------------------------------------------------------------------------------------------------+------
 shop   | archive_old_orders |                  | IN p_older_than timestamp with time zone, IN p_batch_size integer DEFAULT 1000, INOUT p_archived_count integer DEFAULT 0 | proc
```

No result type, `Type` is `proc`. `\sf shop.archive_old_orders` prints the body.

---

## 1. The ShopNest problem

Most of ShopNest's queries are about recent orders: what's pending, what ships today, what a customer bought this month. Orders that were delivered, cancelled or refunded long ago are rarely read, but they're most of the `orders` table, its indexes and its backups. The ops team wants a nightly job that moves finished orders older than a cutoff into `shop.archived_orders`.

The obvious version is one statement. With the million orders of `labs/sales_history.sql` loaded (`\i labs/sales_history.sql`), archive everything finished before July 2025:

```sql
BEGIN;
WITH moved AS (
    DELETE FROM shop.orders
    WHERE  status IN ('delivered', 'cancelled', 'refunded') AND placed_at < '2025-07-01'
    RETURNING *
)
INSERT INTO shop.archived_orders (id, public_id, customer_id, status, total_amount, currency, placed_at)
SELECT id, public_id, customer_id, status, total_amount, currency, placed_at FROM moved;
COMMIT;
```

```
INSERT 0 246122
Time: 2806.241 ms (00:02.806)
```

2.8 seconds and 78 MB of WAL for 246,122 orders. Fast, but look at what it does to everyone else:

**It locks every archived order until the end.** While it ran, support refunded order 13, one of the first rows the `DELETE` had locked:

```sql
UPDATE shop.orders SET status = 'refunded' WHERE id = 13;
```

```
UPDATE 0        (after waiting 2,347 ms)
```

The `UPDATE` waited for the whole archive transaction, then found the row gone. The refund wasn't recorded anywhere: the archive holds order 13 as `delivered`. On ShopNest's real data (order lines and payments turned into JSONB, several million orders), the same statement takes minutes, and every request touching an old order waits that long.

**It's all or nothing.** The same statement with `SET statement_timeout = '1s'`:

```
ERROR:  canceling statement due to statement timeout
Time: 1222.474 ms (00:01.222)
```

```
 archived
----------
        0
```

Nothing archived, and still **31 MB of WAL** written and thrown away. A job killed at 99% starts again from zero.

**It holds back cleanup.** Until it commits, none of the deleted rows can be vacuumed, and a long transaction keeps `VACUUM` from removing dead rows in *every* table (Lesson 11.6).

The fix is to work in **batches**, each its own short transaction: a thousand orders, commit, the next thousand. A function can't do that: it runs inside its caller's transaction, and `COMMIT` in a function fails with `invalid transaction termination` (Lesson 8.1, section 7.2). A **procedure** can.

Run `./seeds/reset.sh` before section 2.

---

## 2. Procedures vs functions

| | `FUNCTION` (Lesson 8.1) | `PROCEDURE` |
|---|---|---|
| **Run it with** | `SELECT f(…)`, or anywhere an expression goes | `CALL p(…)`, as a statement of its own |
| **Result** | `RETURNS type` or `RETURNS TABLE (…)` | No `RETURNS`; `INOUT` and `OUT` parameters (section 4) |
| **`COMMIT` / `ROLLBACK` inside** | Never | Yes, when called at top level (section 6) |
| **Volatility** (`IMMUTABLE`, `STABLE`) | Yes | No |
| **Use in a query, an index, a trigger** | Yes | No |
| **Good for** | Calculations and lookups | Jobs: archiving, bulk cleanup, data fixes, imports |

They're not interchangeable:

```sql
SELECT shop.archive_old_orders(timestamptz '2026-12-03 00:00+00', 2);
CALL shop.calculate_cart_total(ARRAY['KIT-MUG-350'], ARRAY[1]);
```

```
ERROR:  shop.archive_old_orders(timestamp with time zone, integer) is a procedure
LINE 1: SELECT shop.archive_old_orders(timestamptz '2026-12-03 00:00...
               ^
HINT:  To call a procedure, use CALL.

ERROR:  procedure shop.calculate_cart_total(text[], integer[]) does not exist
LINE 1: CALL shop.calculate_cart_total(ARRAY['KIT-MUG-350'], ARRAY[1...
             ^
HINT:  No procedure matches the given name and argument types. You might need to add explicit type casts.
```

---

## 3. Running `shop.archive_old_orders`

The seed has no payments yet, so add three to orders 3 and 4 (one failed attempt and a successful retry for order 4) to see them archived too:

```sql
INSERT INTO shop.payments (order_id, amount, status, provider_ref)
VALUES (3, 40.00, 'captured', 'pi_3001'),
       (4, 36.00, 'failed',   'pi_4001'),
       (4, 36.00, 'captured', 'pi_4002');
```

Archive everything finished before December 3, in batches of **2** so you can watch the loop:

```sql
CALL shop.archive_old_orders(
    p_older_than => timestamptz '2026-12-03 00:00+00',
    p_batch_size => 2
);
```

```
NOTICE:  Archived batch of 2 orders (total: 2)
NOTICE:  Archived batch of 2 orders (total: 4)
 p_archived_count
------------------
                4
```

`CALL` shows the `INOUT` parameter's final value as a one-row result. What's left before December 3:

```sql
SELECT id, status, total_amount, placed_at
FROM   shop.orders
WHERE  placed_at < timestamptz '2026-12-03 00:00+00'
ORDER  BY id;
```

```
 id | status  | total_amount |       placed_at
----+---------+--------------+------------------------
  5 | shipped |        35.99 | 2026-12-02 08:45:00+00
  6 | shipped |        59.96 | 2026-12-02 14:10:00+00
```

Orders 1 to 4 were delivered and moved; 5 and 6 are still on their way, so they stay. In the archive:

```sql
SELECT id, status, total_amount,
       jsonb_array_length(items)    AS item_cnt,
       jsonb_array_length(payments) AS pay_cnt,
       archived_at
FROM   shop.archived_orders
ORDER  BY id;
```

```
 id |  status   | total_amount | item_cnt | pay_cnt |          archived_at
----+-----------+--------------+----------+---------+-------------------------------
  1 | delivered |        25.00 |        1 |       0 | 2026-12-21 04:58:43.039302+00
  2 | delivered |        25.00 |        1 |       0 | 2026-12-21 04:58:43.039302+00
  3 | delivered |        40.00 |        1 |       1 | 2026-12-21 04:58:43.042836+00
  4 | delivered |        36.00 |        1 |       2 | 2026-12-21 04:58:43.042836+00
```

Look at `archived_at`. It defaults to `now()`, the start time of the current **transaction**. Orders 1 and 2 share one time, orders 3 and 4 another: two batches, two transactions. Each order's payments came along as a JSONB array:

```sql
SELECT jsonb_pretty(payments) FROM shop.archived_orders WHERE id = 4;
```

```
[
    {
        "id": 2,
        "amount": 36.00,
        "status": "failed",
        "provider_ref": "pi_4001"
    },
    {
        "id": 3,
        "amount": 36.00,
        "status": "captured",
        "provider_ref": "pi_4002"
    }
]
```

and `SELECT count(*) FROM shop.payments` is now 0: the payment rows were deleted with their orders. Why JSONB instead of an `archived_order_items` table? An archived order is never changed again, it's read as a whole ("show me order 4 from 2025"), and its lines must not depend on products that may be deleted later. One row per order, everything inside it, is the simplest shape for that (Lesson 6.1).

Run it again, and the procedure validates its input:

```sql
CALL shop.archive_old_orders(timestamptz '2026-12-03 00:00+00', 2);
CALL shop.archive_old_orders(timestamptz '2026-12-03 00:00+00', 0);
```

```
 p_archived_count
------------------
                0

ERROR:  p_batch_size must be positive, got 0
CONTEXT:  PL/pgSQL function archive_old_orders(timestamp with time zone,integer,integer) line 7 at RAISE
```

Nothing left to do, nothing done: the job is safe to run twice. (A procedure's error `CONTEXT` says "PL/pgSQL function"; the engine underneath is the same.)

---

## 4. Parameters: `IN`, `INOUT`, `OUT`

A procedure has no `RETURNS`. It passes values back through parameters:

- **`IN`** (the default): a value going in.
- **`INOUT`**: going in, and its final value comes back. `p_archived_count int DEFAULT 0` lets callers leave it out.
- **`OUT`** (procedures support it since PostgreSQL 14): only coming back. The caller still has to put something in its place, usually `NULL`.

```sql
BEGIN;
CREATE PROCEDURE shop.order_stats(IN p_status text, OUT o_count bigint, OUT o_total numeric)
LANGUAGE sql
AS $$ SELECT count(*), coalesce(sum(total_amount), 0) FROM shop.orders WHERE status = p_status $$;

CALL shop.order_stats('delivered', NULL, NULL);
CALL shop.order_stats('paid');
ROLLBACK;
```

```
 o_count | o_total
---------+---------
       4 |  126.00

ERROR:  procedure shop.order_stats(unknown) does not exist
HINT:  No procedure matches the given name and argument types. You might need to add explicit type casts.
```

(On the fresh seed: four delivered orders.) The second call left out the `OUT` arguments, and PostgreSQL found no procedure with one argument. That's the one surprise with `OUT` in procedures; with an `INOUT … DEFAULT`, as in migration 014, callers can leave it out. A procedure can also be `LANGUAGE sql`, as here, as long as it doesn't need `COMMIT`.

Pass arguments by name with `=>` (Lesson 8.1, section 2.2): `CALL shop.archive_old_orders(p_older_than => …, p_batch_size => 2)` is clear in a cron entry six months later; `CALL shop.archive_old_orders('2026-12-03', 2)` isn't.

From application code, a procedure is called like any other statement, and its `INOUT`/`OUT` values come back as a result row. In Node.js with `pg`: `const { rows } = await db.query('CALL shop.archive_old_orders($1, $2)', [cutoff, 1000]);` gives `rows[0].p_archived_count`. Don't call it inside a transaction the driver opened (section 6.1).

---

## 5. What `COMMIT` inside a procedure does

### 5.1 It ends one transaction and starts the next

```sql
CREATE PROCEDURE shop.t_tx() LANGUAGE plpgsql AS $$
BEGIN
    SET LOCAL lock_timeout = '2s';
    RAISE NOTICE 'before COMMIT: xid %, lock_timeout %', txid_current(), current_setting('lock_timeout');
    COMMIT;
    RAISE NOTICE 'after COMMIT:  xid %, lock_timeout %', txid_current(), current_setting('lock_timeout');
    ROLLBACK;
    RAISE NOTICE 'after ROLLBACK: xid %', txid_current();
END $$;

CALL shop.t_tx();
DROP PROCEDURE shop.t_tx();
```

```
NOTICE:  before COMMIT: xid 812, lock_timeout 2s
NOTICE:  after COMMIT:  xid 813, lock_timeout 0
NOTICE:  after ROLLBACK: xid 814
CALL
```

- After `COMMIT` the procedure is in a **new transaction** (a new ID, `txid_current()`), started for it automatically. `ROLLBACK` works the same way: it undoes the current transaction's work and starts a new one.
- **`SET LOCAL` ended with the transaction.** The `lock_timeout` set before the `COMMIT` was gone after it. Set per-transaction options again after each `COMMIT`, or use plain `SET` (for the session).
- Variables (`v_batch_ids`, `p_archived_count`) survive `COMMIT`: they belong to the procedure, not the transaction. That's how `p_archived_count` keeps adding up across batches.

### 5.2 A `FOR` loop can commit as it goes

```sql
CREATE PROCEDURE shop.t_loop() LANGUAGE plpgsql AS $$
DECLARE r record;
BEGIN
    FOR r IN SELECT id FROM shop.orders WHERE id <= 3 ORDER BY id LOOP
        UPDATE shop.orders SET updated_at = now() WHERE id = r.id;
        COMMIT;
        RAISE NOTICE 'order % touched', r.id;
    END LOOP;
END $$;
CALL shop.t_loop();
```

```
NOTICE:  order 1 touched
NOTICE:  order 2 touched
NOTICE:  order 3 touched
CALL
```

The loop's query keeps running across the commits (PostgreSQL turns its cursor into one that survives `COMMIT`). But it sees the data as of when the loop **started**. For "process everything that's eligible", a loop that re-selects a batch each time, like `archive_old_orders`, also picks up rows that became eligible meanwhile.

### 5.3 `statement_timeout` covers the whole `CALL`

`CALL` is one statement, however many transactions it commits inside:

```sql
CREATE PROCEDURE shop.t_slow() LANGUAGE plpgsql AS $$
BEGIN
    FOR i IN 1..5 LOOP
        PERFORM pg_sleep(0.4);
        COMMIT;
        RAISE NOTICE 'step % committed at %', i, clock_timestamp()::time(0);
    END LOOP;
END $$;

SET statement_timeout = '1s';
CALL shop.t_slow();
RESET statement_timeout;
```

```
NOTICE:  step 1 committed at 04:59:01
NOTICE:  step 2 committed at 04:59:01
ERROR:  canceling statement due to statement timeout
CONTEXT:  SQL statement "SELECT pg_sleep(0.4)"
PL/pgSQL function t_slow() line 4 at PERFORM
```

Steps 1 and 2 stay committed; step 3 was cancelled. If your application or pooler sets a `statement_timeout` of a few seconds, a nightly job needs its own session setting (`SET statement_timeout = 0` at the top of the job's script) or it dies after the first few batches. Section 8.3 turns this into a feature: a timeout as a time budget.

### 5.4 Who may commit: `CALL` at top level, `DO`, nested `CALL`s

A procedure may commit when the chain of callers above it contains only `CALL`s and `DO` blocks, starting from a top-level statement:

```sql
CREATE PROCEDURE shop.t_commit() LANGUAGE plpgsql AS $$ BEGIN COMMIT; END $$;
CREATE PROCEDURE shop.t_outer()  LANGUAGE plpgsql AS $$ BEGIN CALL shop.t_commit(); RAISE NOTICE 'nested CALL: fine'; END $$;
CALL shop.t_outer();
DO $$ BEGIN CALL shop.t_commit(); RAISE NOTICE 'DO block: committed fine'; END $$;
```

```
NOTICE:  nested CALL: fine
CALL
NOTICE:  DO block: committed fine
DO
```

Section 6 is everything else.

---

## 6. `invalid transaction termination`: five ways to get it

### 6.1 `BEGIN` around the `CALL`

```sql
BEGIN;
CALL shop.archive_old_orders(timestamptz '2026-12-10 00:00+00', 2);
ROLLBACK;
```

```
NOTICE:  Archived batch of 1 orders (total: 1)
ERROR:  invalid transaction termination
CONTEXT:  PL/pgSQL function archive_old_orders(timestamp with time zone,integer,integer) line 63 at COMMIT
```

(After section 3, only order 10, cancelled on December 4, was left to archive.) The transaction belongs to whoever wrote `BEGIN`; the procedure may not end it. The first batch ran, the `COMMIT` failed, and the `ROLLBACK` undid the batch. The same happens, less visibly, when:

- a driver or ORM wraps every call in a transaction (Python's `psycopg` does by default: use `autocommit=True` for the connection that runs jobs);
- psql runs with `\set AUTOCOMMIT off`, which sends an invisible `BEGIN` before your `CALL`;
- a migration tool runs files in a transaction.

Procedures that don't commit (like the restock in exercise Q4) work fine inside `BEGIN`.

### 6.2 A function anywhere above it

```sql
CREATE FUNCTION shop.t_fn() RETURNS void LANGUAGE plpgsql AS $$ BEGIN CALL shop.t_commit(); END $$;
SELECT shop.t_fn();
```

```
ERROR:  invalid transaction termination
CONTEXT:  PL/pgSQL function t_commit() line 1 at COMMIT
SQL statement "CALL shop.t_commit()"
PL/pgSQL function t_fn() line 1 at CALL
```

A function runs inside a statement, so nothing it calls may end the transaction (this includes triggers, Lesson 8.3).

### 6.3 A `SET` clause on the procedure

Lesson 8.1 pinned `search_path` with a `SET` clause. On a procedure that commits:

```sql
CREATE PROCEDURE shop.t_set() LANGUAGE plpgsql SET search_path = shop, pg_temp
AS $$ BEGIN COMMIT; END $$;
CALL shop.t_set();
```

```
ERROR:  invalid transaction termination
CONTEXT:  PL/pgSQL function t_set() line 1 at COMMIT
```

To restore the setting on exit, PostgreSQL ties it to the transaction the call started in, and then won't let the procedure end that transaction. That's why migration 014 has no `SET` and writes every name schema-qualified instead (`shop.orders`, `shop.payments`, `shop.order_items`, `shop.archived_orders`). Inside the body, a plain `SET search_path = …` statement works.

### 6.4 `SECURITY DEFINER`

```sql
CREATE PROCEDURE shop.t_definer() LANGUAGE plpgsql SECURITY DEFINER AS $$ BEGIN COMMIT; END $$;
CALL shop.t_definer();
```

```
ERROR:  invalid transaction termination
CONTEXT:  PL/pgSQL function t_definer() line 1 at COMMIT
```

Same reason: the switch of user is undone at the end of the call. A committing job runs with the privileges of whoever calls it. Lesson 13.1 gives ShopNest's job role exactly the table privileges `archive_old_orders` needs, for this reason.

### 6.5 `COMMIT` inside a block with `EXCEPTION`

A `BEGIN … EXCEPTION … END` block in PL/pgSQL runs inside a savepoint (Lesson 8.4 covers it), and you can't commit in the middle of one:

```sql
CREATE PROCEDURE shop.t_exc() LANGUAGE plpgsql AS $$
BEGIN
    BEGIN
        COMMIT;
    EXCEPTION WHEN division_by_zero THEN
        RAISE NOTICE 'caught';
    END;
END $$;
CALL shop.t_exc();
```

```
ERROR:  cannot commit while a subtransaction is active
CONTEXT:  PL/pgSQL function t_exc() line 4 at COMMIT
```

Put the `EXCEPTION` block around the work of one batch, and the `COMMIT` after the block's `END`. Drop the test procedures: `DROP FUNCTION shop.t_fn(); DROP PROCEDURE shop.t_commit(), shop.t_outer(), shop.t_set(), shop.t_definer(), shop.t_exc(), shop.t_loop(), shop.t_slow();`

---

## 7. The batch loop, step by step

Back to `archive_old_orders`. Each pass of its `LOOP`:

1. **Picks a batch**: the oldest `p_batch_size` finished orders, `ORDER BY placed_at, id`, as an array of IDs. **`FOR UPDATE`** locks them, so nobody changes an order between its copy and its delete. **`SKIP LOCKED`** passes over orders someone else has locked (section 7.1).
2. **`EXIT WHEN v_batch_ids IS NULL`**: `array_agg` over zero rows is `NULL`, which ends the loop.
3. **Copies** the batch into `archived_orders`, with lines and payments as JSONB. **`ON CONFLICT (id) DO NOTHING`** (Lesson 7.2) makes the copy safe if an order is ever archived twice.
4. **Deletes payments, then orders.** `payments` references `orders` with `ON DELETE RESTRICT` (Lesson 7.1), so the order can't go first:

    ```
    ERROR:  update or delete on table "orders" violates RESTRICT setting of foreign key constraint "payments_order_id_fkey" on table "payments"
    DETAIL:  Key (id)=(3) is referenced from table "payments".
    ```

    `order_items` has `ON DELETE CASCADE`, so its rows go with their order.
5. **`GET DIAGNOSTICS v_batch_count = ROW_COUNT`** reads how many rows the last statement (the `DELETE FROM shop.orders`) affected.
6. **`COMMIT`**: the batch is done and durable, its locks are released, and the next batch starts in a new transaction.

### 7.1 `SKIP LOCKED` in action

Reset, and in terminal A hold a lock on order 2, as a checkout or a support tool would:

```sql
-- A
BEGIN;
UPDATE shop.orders SET updated_at = now() WHERE id = 2;
```

```sql
-- B
CALL shop.archive_old_orders(timestamptz '2026-12-03 00:00+00', 2);
SELECT id FROM shop.archived_orders ORDER BY id;
```

```
NOTICE:  Archived batch of 2 orders (total: 2)
NOTICE:  Archived batch of 1 orders (total: 3)
 p_archived_count
------------------
                3

 id
----
  1
  3
  4
```

B didn't wait. It skipped order 2 and archived 1, 3 and 4. Once A commits, the next run picks order 2 up:

```
NOTICE:  Archived batch of 1 orders (total: 1)
 p_archived_count
------------------
                1
```

Without `SKIP LOCKED`, B would wait for A; with `NOWAIT` it would fail. For a background job, "skip it, get it tomorrow" is the right answer: the live request wins. Lesson 11.3 covers `NOWAIT` and `SKIP LOCKED` in depth, including job queues built on it.

---

## 8. Batches at scale

Load the million orders again: `./seeds/reset.sh`, then `\i labs/sales_history.sql`. 246,122 of them are finished and placed before July 2025.

### 8.1 Each batch has to find its orders

```sql
\timing on
CALL shop.archive_old_orders('2025-07-01', 1000);
```

```
 p_archived_count
------------------
           246122

Time: 23129.109 ms (00:23.129)
```

**23.1 seconds**, eight times the single statement's 2.8 s. The batch query explains it:

```sql
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF, TIMING OFF)
SELECT id FROM shop.orders
WHERE  status IN ('delivered', 'cancelled', 'refunded') AND placed_at < '2025-07-01'
ORDER  BY placed_at, id
LIMIT  1000
FOR UPDATE SKIP LOCKED;
```

```
 Limit (actual rows=1000.00 loops=1)
   Buffers: shared hit=14154 read=1186 dirtied=83, temp read=492 written=968
   ->  LockRows (actual rows=1000.00 loops=1)
         ->  Sort (actual rows=1000.00 loops=1)
               Sort Key: placed_at, id
               Sort Method: external merge  Disk: 7720kB
               ->  Seq Scan on orders (actual rows=246122.00 loops=1)
                     Filter: ((placed_at < '2025-07-01 00:00:00+00'::timestamp with time zone) AND (status = ANY ('{delivered,cancelled,refunded}'::text[])))
                     Rows Removed by Filter: 753890
 Execution Time: 106.111 ms
```

To find the 1,000 oldest finished orders, PostgreSQL reads all million orders and sorts every eligible one (spilling 7.7 MB to disk), then keeps 1,000. 106 ms, **for every batch**, 247 times. The work per batch should be proportional to the batch, not to the table.

An index that holds the finished orders in batch order does that:

```sql
CREATE INDEX orders_archivable_idx ON shop.orders (placed_at, id)
WHERE status IN ('delivered', 'cancelled', 'refunded');
```

Its `WHERE` is the procedure's `WHERE` exactly, and its columns are the `ORDER BY`. The same `EXPLAIN`:

```
 Limit (actual rows=1000.00 loops=1)
   Buffers: shared hit=3000 read=6
   ->  LockRows (actual rows=1000.00 loops=1)
         ->  Index Scan using orders_archivable_idx on orders (actual rows=1000.00 loops=1)
               Index Cond: (placed_at < '2025-07-01 00:00:00+00'::timestamp with time zone)
               Filter: (status = ANY ('{delivered,cancelled,refunded}'::text[]))
               Index Searches: 1
 Execution Time: 2.575 ms
```

It reads the first 1,000 entries and stops: **2.6 ms** per batch. On fresh data, the whole archive:

| Method | Time | WAL | Longest lock on an order |
|---|---|---|---|
| One statement | 2.8 s | 78 MB | the whole 2.8 s |
| Procedure, batches of 1,000, no index | 23.1 s | 111 MB | one batch, ~95 ms |
| Procedure, batches of 1,000, `orders_archivable_idx` | **6.0 s** | 110 MB | one batch, ~25 ms |

Batches cost more in total (each commit is a WAL flush, and the work is repeated in small pieces), and that's the trade: the job takes a little longer, everyone else stops noticing it. During the indexed batched run, the support refund from section 1 waited **26 ms** and succeeded (`UPDATE 1`), and the order went to the archive later with status `refunded`.

The index costs 29 MB here, and every insert into `orders` maintains it. Lesson 17.2 finds the same problem on its load-test data and adds this index for real (migration 033). Here, drop it again: `DROP INDEX shop.orders_archivable_idx;`

### 8.2 Batch size

Same data, with the index:

| `p_batch_size` | Batches | Time |
|---|---|---|
| 100 | 2,462 | 10.9 s |
| 1,000 | 247 | 6.1 s |
| 10,000 | 25 | 6.3 s |

Small batches pay the per-transaction cost (a WAL flush per commit, planning, the loop) thousands of times. Past about 1,000, the time barely moves, but each transaction holds its locks longer and writes more before it commits. 1,000 to 5,000 rows is a good default; lower it if live traffic touches the rows being archived.

### 8.3 Stop and resume

Give the job a time budget and let it be cancelled:

```sql
SET statement_timeout = '2s';
CALL shop.archive_old_orders('2025-07-01', 1000);
RESET statement_timeout;
SELECT count(*) AS archived_so_far FROM shop.archived_orders;
```

```
ERROR:  canceling statement due to statement timeout
CONTEXT:  PL/pgSQL function archive_old_orders(timestamp with time zone,integer,integer) line 14 at SQL statement

 archived_so_far
-----------------
           52000
```

52 batches committed before the cancel, and they stay committed. The 53rd rolled back. Run it again:

```sql
CALL shop.archive_old_orders('2025-07-01', 1000);
```

```
NOTICE:  Archived batch of 122 orders (total: 194122)
 p_archived_count
------------------
           194122
Time: 6268.378 ms (00:06.268)
```

It took the 194,122 that were left, and the archive has all 246,122. The procedure doesn't need to remember where it stopped: "eligible and still in `orders`" *is* its progress. That's what makes a job **idempotent**: running it again after a crash, a deploy or a timeout does only the remaining work, and a run with nothing to do does nothing. A server crash in the middle behaves the same way: committed batches survive (Lesson 7.1), the open one is rolled back during recovery.

Run `./seeds/reset.sh` when you're done.

### 8.4 Choosing the cutoff is a business decision

The single statement in section 1 lost a refund outright, and in another batched test run the refund `UPDATE` waited 71 ms and also reported `UPDATE 0`: its order's batch committed first. Any archive job races with changes to the orders it moves. Batches make the race short; only the cutoff makes it go away. Archive orders only when nothing can change them any more: if refunds are possible for 90 days after delivery, archive orders older than, say, a year:

```sql
CALL shop.archive_old_orders(p_older_than => now() - interval '1 year');
```

And make the application check the row count of every `UPDATE` by ID: `UPDATE 0` on an order that existed yesterday is an error to report, not a success.

---

## 9. Scheduling the job

A procedure is called by something: a cron entry on a jobs server, the application's scheduler, or `pg_cron` where it's available.

```bash
# crontab: every night at 03:15, as the jobs role (Lesson 13.1)
15 3 * * * psql "service=shopnest_jobs" -X -q -v ON_ERROR_STOP=1 \
    -c "SET statement_timeout = '30min'" \
    -c "CALL shop.archive_old_orders(p_older_than => now() - interval '1 year', p_batch_size => 1000)"
```

- **`-c` per statement**: psql sends each `-c` on its own, in autocommit mode, so the `CALL` isn't inside a transaction (section 6.1).
- **A time budget**: if a night isn't enough, the next night continues (section 8.3).
- **Only one at a time**: two copies of the job would mostly skip each other's locked rows, which is safe but wasteful. Lesson 11.5 shows how an advisory lock keeps a second copy from starting.
- **Watch the output**: the `NOTICE`s and the final count belong in the job's log.

---

## 10. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| One huge `DELETE`/`INSERT` for an archive or purge | Concurrent updates wait for the whole run (2.3 s here, minutes in production); a cancel loses everything | A procedure that commits per batch |
| `SELECT my_procedure()` | `… is a procedure` with `HINT: To call a procedure, use CALL.` | `CALL` |
| `BEGIN` (or a driver, ORM, `AUTOCOMMIT off`) around a committing `CALL` | `invalid transaction termination`, and the first batch rolled back | Call it in autocommit mode |
| `SET search_path` or `SECURITY DEFINER` on a committing procedure | `invalid transaction termination` | Schema-qualify names; give the calling role the privileges it needs |
| `COMMIT` inside a block with `EXCEPTION` | `cannot commit while a subtransaction is active` | `COMMIT` after the block's `END` |
| Calling a committing procedure from a function or trigger | `invalid transaction termination` | Only `CALL`s and `DO` blocks may be above it |
| `SET LOCAL` before the loop | The setting is gone after the first `COMMIT` | Set it again per batch, or use `SET` |
| An application-wide `statement_timeout` | The job dies after a few seconds | `SET statement_timeout` for the job's session |
| No index matching the batch query | Each batch scans and sorts the table (106 ms per batch, 23 s instead of 6 s) | A partial index on the `ORDER BY` columns with the same `WHERE` |
| Tiny batches | 2,462 commits, 10.9 s instead of 6.1 s | 1,000–5,000 rows per batch |
| Deleting the parent before `RESTRICT` children | `violates RESTRICT setting of foreign key constraint` | Delete (or archive) `payments` first |
| A cutoff inside the refund window | A refund hits `UPDATE 0`; the archive keeps the old status | Archive only orders nothing can change any more; check update row counts |
| Leaving out an `OUT` argument in `CALL` | `procedure … does not exist` | Pass `NULL` in its place, or use `INOUT … DEFAULT` |

---

## 11. Exercises

Run `./seeds/reset.sh` before each exercise that archives or deletes orders.

**Q1.** Archive everything finished before `2026-12-05 00:00+00` in batches of 2. How many batches ran, which orders moved, and why did order 9 (December 4) stay?

**Q2.** After Q1, show archived order 1's `items` with `jsonb_pretty`. Then write one query that lists every archived order line with its SKU, quantity and unit price, by joining the JSONB back to `products`.

**Q3.** Run `BEGIN; CALL shop.archive_old_orders(timestamptz '2026-12-10 00:00+00', 2); ROLLBACK;` on a fresh reset. What's the error, and how many orders are archived afterwards?

**Q4.** Write a procedure `shop.restock_low_products(IN p_threshold int, IN p_add_qty int, INOUT p_updated int DEFAULT 0)` that adds `p_add_qty` to every **published** product with `stock <= p_threshold`, reports the count through `p_updated` (`GET DIAGNOSTICS`) and a `NOTICE`, and refuses a non-positive quantity. Call it with `p_threshold => 10, p_add_qty => 25`. Then call it again inside `BEGIN … ROLLBACK`: why does that work here, when Q3 didn't?

**Q5.** Write a batched, committing procedure `shop.purge_old_cancelled_orders(IN p_older_than timestamptz, IN p_batch_size int DEFAULT 500, INOUT p_deleted int DEFAULT 0)` that deletes cancelled orders older than the cutoff. Give order 10 a refunded payment first (`INSERT INTO shop.payments (order_id, amount, status) VALUES (10, 12.50, 'refunded')`) and test it with `2026-12-05 00:00+00`. What happened to order 10's lines and payment?

**Q6.** Lesson 8.1 said to pin `search_path` with a `SET` clause. Why doesn't migration 014 do that, and what does it do instead?

**Q7.** `shop.calculate_cart_total` is a function, `shop.archive_old_orders` a procedure. Why? Could either be the other?

**Q8.** The job is cancelled after batch 3 of 10. What state is the data in, and what happens when it runs again? What if the server lost power instead?

**Q9.** A colleague changes the archive's batch query to `ORDER BY random()` "to spread the load". What does that do to each batch's cost, and does any index help?

**Q10.** The ops team wants `archive_old_orders` to stop by itself after 20 minutes, even if work remains, without relying on `statement_timeout`. Sketch the change. (Hint: `clock_timestamp()`.)

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.**

```sql
CALL shop.archive_old_orders(p_older_than => timestamptz '2026-12-05 00:00+00', p_batch_size => 2);
SELECT id, status, placed_at FROM shop.archived_orders ORDER BY id;
SELECT id, status, placed_at FROM shop.orders WHERE placed_at < '2026-12-05' ORDER BY id;
```

```
NOTICE:  Archived batch of 2 orders (total: 2)
NOTICE:  Archived batch of 2 orders (total: 4)
NOTICE:  Archived batch of 1 orders (total: 5)
 p_archived_count
------------------
                5

 id |  status   |       placed_at
----+-----------+------------------------
  1 | delivered | 2026-12-01 04:15:00+00
  2 | delivered | 2026-12-01 06:30:00+00
  3 | delivered | 2026-12-01 10:05:00+00
  4 | delivered | 2026-12-02 03:20:00+00
 10 | cancelled | 2026-12-04 11:15:00+00

 id | status  |       placed_at
----+---------+------------------------
  5 | shipped | 2026-12-02 08:45:00+00
  6 | shipped | 2026-12-02 14:10:00+00
  7 | paid    | 2026-12-03 05:00:00+00
  8 | paid    | 2026-12-03 09:30:00+00
  9 | pending | 2026-12-04 07:00:00+00
```

Three batches (2 + 2 + 1). Order 9 is `pending`: only `delivered`, `cancelled` and `refunded` orders are finished. Shipped, paid and pending orders can still change.

**A2.**

```sql
SELECT id, jsonb_pretty(items) FROM shop.archived_orders WHERE id = 1;

SELECT a.id,
       p.sku,
       (i->>'quantity')::int       AS qty,
       (i->>'unit_price')::numeric AS unit_price
FROM   shop.archived_orders a
CROSS  JOIN jsonb_array_elements(a.items) AS i
JOIN   shop.products p ON p.id = (i->>'product_id')::bigint
ORDER  BY a.id;
```

```
 id |        jsonb_pretty
----+-----------------------------
  1 | [                          +
    |     {                      +
    |         "quantity": 2,     +
    |         "product_id": 1,   +
    |         "unit_price": 12.50+
    |     }                      +
    | ]

 id |     sku      | qty | unit_price
----+--------------+-----+------------
  1 | KIT-MUG-350  |   2 |      12.50
  2 | KIT-TRAY-BMB |   1 |      25.00
  3 | LGT-LMP-TBL  |   1 |      40.00
  4 | KIT-MUG-350  |   3 |      12.00
 10 | KIT-MUG-350  |   1 |      12.50
```

`jsonb_array_elements` turns each array into rows (Lesson 6.1). Order 4's mugs cost 12.00 each: `unit_price` is the price at the time of the order, which is why the archive stores it instead of looking it up. Use a `LEFT JOIN` if products may have been deleted since.

**A3.**

```
NOTICE:  Archived batch of 2 orders (total: 2)
ERROR:  invalid transaction termination
CONTEXT:  PL/pgSQL function archive_old_orders(timestamp with time zone,integer,integer) line 63 at COMMIT
```

`SELECT count(*) FROM shop.archived_orders` returns **0**. The first batch ran inside your transaction, its `COMMIT` was refused, and your `ROLLBACK` undid it.

**A4.**

```sql
CREATE PROCEDURE shop.restock_low_products(
    IN    p_threshold int,
    IN    p_add_qty   int,
    INOUT p_updated   int DEFAULT 0
)
LANGUAGE plpgsql
AS $$
BEGIN
    IF p_add_qty <= 0 THEN
        RAISE EXCEPTION 'p_add_qty must be positive, got %', p_add_qty;
    END IF;

    UPDATE shop.products
    SET    stock      = stock + p_add_qty,
           updated_at = now()
    WHERE  is_published
    AND    stock <= p_threshold;

    GET DIAGNOSTICS p_updated = ROW_COUNT;
    RAISE NOTICE 'Restocked % products by +% units', p_updated, p_add_qty;
END;
$$;

CALL shop.restock_low_products(p_threshold => 10, p_add_qty => 25);
SELECT sku, stock FROM shop.products
WHERE  sku IN ('DEC-RUG-JUT', 'DEC-VAS-TER', 'KIT-JAR-GLS', 'LGT-PND-RTN', 'TEX-THR-WOL', 'DEC-MIR-RND')
ORDER  BY sku;
```

```
NOTICE:  Restocked 5 products by +25 units
 p_updated
-----------
         5

     sku     | stock
-------------+-------
 DEC-MIR-RND |     5
 DEC-RUG-JUT |    25
 DEC-VAS-TER |    33
 KIT-JAR-GLS |    25
 LGT-PND-RTN |    30
 TEX-THR-WOL |    25
```

The round mirror (stock 5) is a draft, so it wasn't restocked. The second call:

```sql
BEGIN;
CALL shop.restock_low_products(10, 25);
ROLLBACK;
```

```
NOTICE:  Restocked 0 products by +25 units
 p_updated
-----------
         0
```

No error: this procedure never commits, so it may run inside your transaction, like any statement. (0 products, because the first call already brought them all above 10.) Only procedures with `COMMIT` or `ROLLBACK` in them care who opened the transaction. A procedure that doesn't need to commit could just as well be a function; the procedure form here is a matter of style ("this is an action, not a value").

**A5.**

```sql
CREATE PROCEDURE shop.purge_old_cancelled_orders(
    IN    p_older_than timestamptz,
    IN    p_batch_size int DEFAULT 500,
    INOUT p_deleted    int DEFAULT 0
)
LANGUAGE plpgsql
AS $$
DECLARE
    v_batch_ids   bigint[];
    v_batch_count int;
BEGIN
    p_deleted := 0;
    LOOP
        SELECT array_agg(id)
        INTO   v_batch_ids
        FROM  (SELECT id
               FROM   shop.orders
               WHERE  status = 'cancelled'
               AND    placed_at < p_older_than
               ORDER  BY placed_at, id
               LIMIT  p_batch_size
               FOR UPDATE SKIP LOCKED) b;

        EXIT WHEN v_batch_ids IS NULL;

        DELETE FROM shop.payments WHERE order_id = ANY (v_batch_ids);
        DELETE FROM shop.orders   WHERE id = ANY (v_batch_ids);

        GET DIAGNOSTICS v_batch_count = ROW_COUNT;
        p_deleted := p_deleted + v_batch_count;
        COMMIT;
    END LOOP;
END;
$$;

INSERT INTO shop.payments (order_id, amount, status) VALUES (10, 12.50, 'refunded');
CALL shop.purge_old_cancelled_orders(timestamptz '2026-12-05 00:00+00', 100);
```

```
 p_deleted
-----------
         1
```

Order 10 is gone; its `order_items` row went with it (`ON DELETE CASCADE`), and its payment was deleted first, as `RESTRICT` requires. Unlike the archive, a purge keeps no copy, so a refunded payment record is lost. For money records that's usually wrong: archive them, or keep payments and purge only orders without any.

**A6.** A `SET` clause makes PostgreSQL restore the setting when the call ends, and that forbids `COMMIT` inside the procedure (section 6.3: `invalid transaction termination`). Migration 014 schema-qualifies every table instead: `shop.orders`, `shop.payments`, `shop.order_items`, `shop.archived_orders`. The procedure isn't `SECURITY DEFINER` (it can't be, section 6.4), so it runs with its caller's privileges, and a hijacked `search_path` couldn't gain the caller anything they don't already have.

**A7.** `calculate_cart_total` computes a value (a one-row table) that callers use inside queries: `SELECT … FROM shop.calculate_cart_total(…)`, `LATERAL` per cart. It changes nothing, so it's `STABLE`. A procedure can't appear in a query. `archive_old_orders` changes data and must `COMMIT` between batches, which only a procedure can do. A function version of the archive would run as one transaction, which is exactly the single big statement of section 1. Neither can be the other without losing the reason it exists.

**A8.** Batches 1 to 3 committed: those orders are in `archived_orders` and gone from `orders`. Batch 4 was rolled back: its orders are still in `orders`, untouched. The next run selects "finished, older than the cutoff, still in `orders`" and continues with what was batch 4 (section 8.3: 52,000 before the cancel, the remaining 194,122 after). A power loss is the same: committed batches survive crash recovery (Lesson 7.1, the `D` in ACID), the open one is undone. `ON CONFLICT (id) DO NOTHING` would cover the one gap left, an order already copied but not deleted, which a single transaction per batch already prevents.

**A9.** `ORDER BY random()` must compute a random number for **every** eligible order and sort them all, in every batch: no index can return rows in random order. It's section 8.1's 106 ms per batch, by design. Batches also stop being "the oldest first", so a time budget (Q10) leaves random gaps instead of a clean "everything before date X is archived". Spread load with smaller batches or a pause between them (`PERFORM pg_sleep(0.05)` after `COMMIT`), not with a random order.

**A10.** Record the start time before the loop and check it after each commit:

```sql
DECLARE
    v_started  timestamptz := clock_timestamp();
    ...
BEGIN
    ...
    LOOP
        ...
        COMMIT;
        IF clock_timestamp() - v_started > interval '20 minutes' THEN
            RAISE NOTICE 'Time budget used up after % orders; the next run continues', p_archived_count;
            EXIT;
        END IF;
    END LOOP;
END;
```

`clock_timestamp()` is the real current time; `now()` would be the start of the current transaction, which changes at every `COMMIT` and so can't measure the whole run. Unlike a `statement_timeout`, this ends cleanly between batches, with a message and a correct `p_archived_count`, and never cancels a batch halfway. Make it a parameter (`p_time_budget interval DEFAULT '20 minutes'`) in a new migration, not by editing 014.

</details>

---

## Summary

- A **single statement** archived 246,122 orders in 2.8 s, but locked them all for the whole run: a concurrent refund waited 2.3 s and then hit `UPDATE 0`. Cancelled after 1 s, it archived nothing and wasted 31 MB of WAL.
- A **procedure** (`CREATE PROCEDURE`, run with **`CALL`**) can **`COMMIT`** and **`ROLLBACK`** inside its body. It returns values through **`INOUT`** and **`OUT`** parameters (pass `NULL` for an `OUT`), and can't be used inside queries.
- `COMMIT` in a procedure starts a **new transaction**: new ID, `SET LOCAL` settings gone, variables kept. A `statement_timeout` covers the whole `CALL`, and batches committed before it fires stay committed.
- **`invalid transaction termination`** comes from a `BEGIN` (or driver, or `AUTOCOMMIT off`) around the `CALL`, a function above it, a `SET` clause, or `SECURITY DEFINER`. An `EXCEPTION` block gives `cannot commit while a subtransaction is active`.
- **`archive_old_orders`** picks a batch with `FOR UPDATE SKIP LOCKED` (a locked order is skipped and archived next time), copies lines and payments as JSONB with `ON CONFLICT DO NOTHING`, deletes `payments` before `orders`, counts with `GET DIAGNOSTICS`, and commits.
- **The batch query needs an index** matching its `WHERE` and `ORDER BY`: 106 ms per batch and **23.1 s** without, 2.6 ms and **6.0 s** with. Batches of 1,000–5,000 rows; 100 took 10.9 s.
- The job is **idempotent**: cancelled after 52,000 orders, the next run archived the remaining 194,122. Archive only orders that can't change any more, and run the job in autocommit mode with its own timeout.
- New in the schema: **migration 014** (`shop.archived_orders`, `shop.archive_old_orders`), and `shop.archived_orders` in the `TRUNCATE` of `seeds/001_seed_core.sql`.

**Next:** [Lesson 8.3: Triggers](3_triggers.md). Automatic `updated_at` timestamps and a tamper-evident audit log: `BEFORE` vs `AFTER` triggers, `FOR EACH ROW` vs `FOR EACH STATEMENT`, `OLD` / `NEW` / `TG_OP`, `WHEN` clauses, and why triggers should stay small and fast.
