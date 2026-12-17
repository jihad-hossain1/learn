# Lesson 8.2: Stored Procedures (`CREATE PROCEDURE`)

> **Level:** Intermediate · **Time:** about 65 minutes · **Needs:** Lessons 6.1 (JSONB), 7.1 (transactions), 8.1 (functions & PL/pgSQL)

## What you'll learn

1. Why a single giant `DELETE` / archive query hurts a live database, and why a `FUNCTION` can't fix it
2. **Functions vs Procedures:** the exact differences (`SELECT` vs `CALL`, return values vs `IN`/`INOUT`/`OUT`, transaction control)
3. Creating and calling **`shop.archive_old_orders`** (**migration 014**) with **`CALL`** and named arguments (`=>`)
4. **Batched `COMMIT` loops** (`LIMIT`, `FOR UPDATE SKIP LOCKED`, `GET DIAGNOSTICS`, `RAISE NOTICE`, `COMMIT`)
5. **The three transaction-control traps** that raise `invalid transaction termination` (calling inside `BEGIN`, inside `EXCEPTION`, or with `SET` attached to the procedure)
6. Making nightly procedures **idempotent** and safe to re-run after a crash

> 🔄 This lesson adds **migration 014** (`shop.archived_orders` + `shop.archive_old_orders`, section 0). Add `shop.archived_orders` to the `TRUNCATE` line in `seeds/001_seed_core.sql` so `./seeds/reset.sh` clears archived orders too.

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

Apply it in a transaction:

```bash
psql -h localhost -U shopnest_app -d shopnest_dev \
     -v ON_ERROR_STOP=1 -1 -f migrations/014_order_archiving.sql
```

> 💡 In `psql`, list procedures with **`\dfp shop.*`** (not `\dp`, which shows table privileges!) and view a procedure's body with **`\sf shop.archive_old_orders`**.

---

## 1. The ShopNest problem

Three years after launch, `shop.orders` has 5 million rows. Almost all queries only care about recent orders, while old `'delivered'`, `'cancelled'`, and `'refunded'` orders bloat the table and its indexes.

The ops team wants a **nightly archiving job** to move orders older than 1 year into `shop.archived_orders`.

Why **not** run one single `INSERT … SELECT` + `DELETE` for all 200,000 old orders?
1. **Long-held locks:** 200,000 rows stay locked for the entire run, blocking concurrent updates or maintenance.
2. **WAL & bloat spike:** one huge transaction generates gigabytes of WAL and prevents `VACUUM` from reclaiming space until the very end.
3. **All-or-nothing crash:** if the job is cancelled at row 199,000, the entire 15 minutes of work rolls back.

And why can't a **Function** (Lesson 8.1) commit in batches of 1,000? Because functions always run inside the caller's transaction — calling `COMMIT` inside a function raises `ERROR: invalid transaction termination`.

**Stored Procedures** (`CREATE PROCEDURE`, added in PostgreSQL 11) exist specifically for **multi-step operational work that needs to manage its own transactions**.

---

## 2. Functions vs Procedures

| Feature | `FUNCTION` (Lesson 8.1) | `PROCEDURE` (this lesson) |
|---|---|---|
| **How you run it** | `SELECT shop.effective_price(1);` | `CALL shop.archive_old_orders(...);` |
| **Usable inside `SELECT`/`WHERE`/`JOIN`?** | ✅ Yes | ❌ No — standalone `CALL` only |
| **Return values** | `RETURNS type` or `RETURNS TABLE (...)` | No `RETURNS` clause — uses **`INOUT`** / **`OUT`** (PG 14+) parameters |
| **Can `COMMIT` / `ROLLBACK` inside?** | ❌ Never | ✅ **Yes!** (when called at top level) |
| **Volatility (`IMMUTABLE`/`STABLE`)** | Yes | Not applicable |
| **Best for** | Calculations, queries, triggers | Batch maintenance, archiving, ETL jobs, multi-transaction workflows |

---

## 3. Running `shop.archive_old_orders` with `CALL`

Let's archive all eligible orders placed before `2026-12-03` in tiny batches of **2** so we can watch the loop commit batch by batch:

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
(1 row)
```

Check what's left in `shop.orders` and what moved to `shop.archived_orders`:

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

Orders 1–4 (`'delivered'`) were archived in **two separate committed batches of 2**. Orders 5–6 are still `'shipped'` (not yet delivered), so they stayed untouched in `shop.orders`!

And inspect `shop.archived_orders` — every order kept its line items (and payments) as JSONB snapshots:

```sql
SELECT id, status, total_amount,
       jsonb_array_length(items)    AS item_cnt,
       jsonb_array_length(payments) AS pay_cnt
FROM   shop.archived_orders
ORDER  BY id;
```

```
 id |  status   | total_amount | item_cnt | pay_cnt
----+-----------+--------------+----------+---------
  1 | delivered |        25.00 |        1 |       0
  2 | delivered |        25.00 |        1 |       0
  3 | delivered |        40.00 |        1 |       0
  4 | delivered |        36.00 |        1 |       0
```

*(Run `./seeds/reset.sh` whenever you want to restore all 12 orders back to `shop.orders`!)*

### Named arguments (`=>`) and `INOUT` parameters

- **`p_older_than => ...`** lets you pass arguments by name, in any order, and skip optional parameters with defaults (like `p_archived_count`).
- **`INOUT p_archived_count int DEFAULT 0`** lets the procedure return a summary value to the caller (`4` above) without needing a `RETURNS` clause.

---

## 4. Anatomy of a safe batch loop

Look at the four production habits built into `shop.archive_old_orders`:

1. **`FOR UPDATE SKIP LOCKED` (preview of Lesson 11.3):** if a live request or another worker happens to hold a lock on order 42, the archiver simply skips order 42 for this batch instead of blocking or causing a deadlock.
2. **`ON CONFLICT (id) DO NOTHING`:** makes the insert into `archived_orders` idempotent if anything is ever re-run.
3. **`GET DIAGNOSTICS v_batch_count = ROW_COUNT;`:** captures the exact number of rows affected by the previous SQL statement (`DELETE FROM shop.orders`).
4. **`COMMIT;` at the end of each loop iteration:** immediately finishes the current transaction and implicitly starts a fresh transaction for the next iteration. Locks are released, WAL flushes in small chunks, and if the job is stopped halfway through, the already-committed batches stay archived — restarting the procedure simply picks up where it left off!

---

## 5. Three transaction-control traps in procedures

PostgreSQL enforces strict rules on when `COMMIT` and `ROLLBACK` are allowed inside a procedure. Hit any of these three and you'll see **`ERROR: invalid transaction termination`**:

### Trap 1: Calling the procedure inside `BEGIN … END`

```sql
BEGIN;
CALL shop.archive_old_orders(timestamptz '2026-12-10 00:00+00', 2);
-- ERROR:  invalid transaction termination
-- CONTEXT:  PL/pgSQL function archive_old_orders(...) line 61 at COMMIT
ROLLBACK;
```

Because *you* explicitly opened a transaction with `BEGIN`, the procedure is **not** allowed to commit it out from under you. Always run procedures that manage transactions as a **top-level `CALL`** (outside any `BEGIN … COMMIT` block — and in Node.js/Python, don't wrap `CALL` in `BEGIN`!).

### Trap 2: Calling `COMMIT` inside a `BEGIN … EXCEPTION` block

In PL/pgSQL, a `BEGIN … EXCEPTION` block creates an internal **savepoint (subtransaction)**. PostgreSQL forbids `COMMIT` or `ROLLBACK` while a subtransaction is active (`ERROR: cannot commit while a subtransaction is active`). Keep your `COMMIT` outside any `EXCEPTION` block.

### Trap 3: Attaching `SET` parameters to the procedure definition

```sql
CREATE OR REPLACE PROCEDURE shop.bad_set_proc()
LANGUAGE plpgsql
SET search_path = shop, public     -- ❌ breaks COMMIT inside the procedure!
AS $$
BEGIN
    COMMIT;
END;
$$;

CALL shop.bad_set_proc();
-- ERROR:  invalid transaction termination
```

Attaching `SET search_path = ...` (or `SET statement_timeout = ...`) to `CREATE PROCEDURE` forces PostgreSQL to wrap the procedure in a subtransaction so it can restore the setting on exit — which blocks `COMMIT`! Instead, **schema-qualify every table name** (`shop.orders`, `shop.archived_orders`) inside the procedure body.

---

## 6. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Trying to `CALL` a procedure inside `SELECT` | `ERROR: syntax error` or `is a procedure` | Procedures are always invoked with standalone `CALL` |
| Wrapping `CALL my_batch_proc()` in `BEGIN … COMMIT` | `ERROR: invalid transaction termination` | Run transaction-managing procedures at top level (autocommit mode) |
| Putting `SET search_path = ...` on a procedure that `COMMIT`s | `ERROR: invalid transaction termination` | Remove `SET` from `CREATE PROCEDURE` and schema-qualify all table names |
| Putting `COMMIT` inside a `BEGIN … EXCEPTION` block | `ERROR: cannot commit while a subtransaction is active` | Place `COMMIT` outside the `EXCEPTION` block |
| Deleting 1M rows in one transaction without batching | Long locks, WAL spike, blocked `VACUUM`, lost work on cancel | Loop in batches of 1,000–5,000 rows with `COMMIT` per batch |
| Forgetting child tables with `ON DELETE RESTRICT` | `ERROR: update or delete on table "orders" violates foreign key constraint` | Archive/delete child rows (`shop.payments`) before deleting `shop.orders` |

---

## 7. Exercises

Make sure migration 014 is applied. Run `./seeds/reset.sh` between exercises that archive orders so you start from all 12 seeded orders.

**Q1.** Reset seeds (`./seeds/reset.sh`), then call `shop.archive_old_orders` for orders older than `'2026-12-05 00:00+00'` with `p_batch_size => 2`. How many batches ran, and which orders were archived? Why did order 9 (`pending`, Dec 4) stay in `shop.orders`?

**Q2.** Query `shop.archived_orders` after Q1 to inspect the JSONB `items` of archived order `1` (using `jsonb_pretty(items)`).

**Q3.** Prove Trap 1: run `BEGIN; CALL shop.archive_old_orders(timestamptz '2026-12-10 00:00+00', 2); ROLLBACK;`. What exact error do you get?

**Q4.** Write a procedure `shop.restock_low_products(IN p_threshold int, IN p_add_qty int, INOUT p_updated int DEFAULT 0)` that adds `p_add_qty` to every published product whose `stock <= p_threshold`, sets `p_updated` via `GET DIAGNOSTICS`, and prints a `RAISE NOTICE`. Test it with `p_threshold => 10, p_add_qty => 25`, then reset seeds (and drop the scratch procedure if you like).

**Q5.** Write a batched procedure `shop.purge_old_cancelled_orders(IN p_older_than timestamptz, IN p_batch_size int DEFAULT 500, INOUT p_deleted int DEFAULT 0)` that deletes `'cancelled'` orders older than `p_older_than` in batches with `COMMIT` per batch (remember to delete any `shop.payments` for those orders first!). Test it on `'2026-12-05 00:00+00'`.

**Q6.** Why did `shop.archive_old_orders` NOT attach `SET search_path = shop, public` to `CREATE PROCEDURE`, even though Lesson 8.1 recommended pinning `search_path` on `SECURITY DEFINER` functions?

**Q7.** Compare `shop.calculate_cart_total` (Lesson 8.1) and `shop.archive_old_orders` (this lesson): why is the first a **function** and the second a **procedure**? Could you swap them?

**Q8.** What happens if the server loses power after batch 3 of 10 in `shop.archive_old_orders`, and the nightly cron job re-runs the procedure when PostgreSQL restarts?

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
CALL shop.archive_old_orders(
    p_older_than => timestamptz '2026-12-05 00:00+00',
    p_batch_size => 2
);
```
```
NOTICE:  Archived batch of 2 orders (total: 2)
NOTICE:  Archived batch of 2 orders (total: 4)
NOTICE:  Archived batch of 1 orders (total: 5)
 p_archived_count
------------------
                5
```
**3 batches** ran, archiving orders `1, 2, 3, 4` (`delivered`) and `10` (`cancelled`, Dec 4). Order 9 (`pending`, Dec 4) stayed in `shop.orders` because the `WHERE` clause only archives `'delivered'`, `'cancelled'`, and `'refunded'` orders — never active `'pending'`, `'paid'`, or `'shipped'` orders.

**A2.**
```sql
SELECT id, jsonb_pretty(items)
FROM   shop.archived_orders
WHERE  id = 1;
```

**A3.**
```
ERROR:  invalid transaction termination
CONTEXT:  PL/pgSQL function shop.archive_old_orders(...) line ... at COMMIT
```
Because the caller opened an explicit `BEGIN` block, the procedure is not allowed to commit it.

**A4.**
```sql
CREATE OR REPLACE PROCEDURE shop.restock_low_products(
    IN    p_threshold int,
    IN    p_add_qty   int,
    INOUT p_updated   int DEFAULT 0
)
LANGUAGE plpgsql
AS $$
BEGIN
    IF p_add_qty <= 0 THEN
        RAISE EXCEPTION 'p_add_qty must be positive';
    END IF;

    UPDATE shop.products
    SET    stock      = stock + p_add_qty,
           updated_at = now()
    WHERE  is_published
      AND  stock <= p_threshold;

    GET DIAGNOSTICS p_updated = ROW_COUNT;
    RAISE NOTICE 'Restocked % products by +% units', p_updated, p_add_qty;
END;
$$;

CALL shop.restock_low_products(p_threshold => 10, p_add_qty => 25);
```

**A5.**
```sql
CREATE OR REPLACE PROCEDURE shop.purge_old_cancelled_orders(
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
        FROM (
            SELECT id
            FROM   shop.orders
            WHERE  status = 'cancelled'
              AND  placed_at < p_older_than
            ORDER  BY placed_at, id
            LIMIT  p_batch_size
            FOR UPDATE SKIP LOCKED
        ) b;

        EXIT WHEN v_batch_ids IS NULL;

        DELETE FROM shop.payments WHERE order_id = ANY(v_batch_ids);
        DELETE FROM shop.orders   WHERE id = ANY(v_batch_ids);

        GET DIAGNOSTICS v_batch_count = ROW_COUNT;
        p_deleted := p_deleted + v_batch_count;

        COMMIT;
    END LOOP;
END;
$$;

CALL shop.purge_old_cancelled_orders(timestamptz '2026-12-05 00:00+00', 100);
```

**A6.** Attaching `SET search_path = ...` to `CREATE PROCEDURE` forces PostgreSQL to run the procedure in a subtransaction so it can revert the setting on exit, which forbids `COMMIT` inside the procedure (`ERROR: invalid transaction termination`). Instead, we schema-qualified every table (`shop.orders`, `shop.archived_orders`, `shop.payments`, `shop.order_items`).

**A7.**
- `calculate_cart_total` is a **function** because it computes and returns a table result that callers compose inside `SELECT ... FROM shop.calculate_cart_total(...)`, and it is read-only (`STABLE`). A procedure cannot be used in a `SELECT`.
- `archive_old_orders` is a **procedure** because it performs batched writes with **`COMMIT`** between batches. A function cannot execute `COMMIT`.
You cannot swap them without losing those capabilities.

**A8.** Batches 1–3 were already `COMMIT`ted (durable in WAL), so those orders are safely in `shop.archived_orders` and deleted from `shop.orders`. Batch 4 (uncommitted at crash) rolls back automatically on recovery. When the cron job re-runs `CALL shop.archive_old_orders(...)`, it simply picks up from batch 4 and finishes the remaining orders — zero duplicates and zero lost work!

</details>

---

## Summary

- Use **`CREATE PROCEDURE`** (invoked with **`CALL`**) for operational jobs that need **transaction control (`COMMIT` / `ROLLBACK`)**, such as batched archiving or bulk cleanup.
- Use **`IN`**, **`INOUT`**, and **`OUT`** (PG 14+) parameters instead of a `RETURNS` clause, and pass arguments cleanly by name with **`=>`**.
- Process large tables in **batches** (`LIMIT` + `FOR UPDATE SKIP LOCKED` + `COMMIT` per loop) to avoid long locks, WAL spikes, and lost progress on failure.
- Avoid the three `invalid transaction termination` traps: don't wrap `CALL` in `BEGIN`, don't `COMMIT` inside an `EXCEPTION` block, and don't attach `SET` clauses to a `COMMIT`-ing procedure (schema-qualify table names instead).
- New in the schema: **migration 014** (`shop.archived_orders` + `shop.archive_old_orders`). Add `shop.archived_orders` to the `TRUNCATE` in `seeds/001_seed_core.sql`.

**Next:** [Lesson 8.3: Triggers](3_triggers.md). Automatic `updated_at` timestamps and a tamper-evident audit log — `BEFORE` vs `AFTER` triggers, `FOR EACH ROW` vs `FOR EACH STATEMENT`, `OLD` / `NEW` / `TG_OP`, `WHEN` clauses, and why triggers should stay small and fast.
