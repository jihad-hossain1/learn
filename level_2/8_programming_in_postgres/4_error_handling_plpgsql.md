# Lesson 8.4: Error Handling in PL/pgSQL

> **Level:** Intermediate · **Time:** about 70 minutes · **Needs:** Lessons 7.1 (transactions & savepoints), 8.1 (PL/pgSQL functions), 8.3 (triggers)

## What you'll learn

1. Why unhandled raw SQL errors leak cryptic internals — and how to handle a **payment failure** cleanly
2. **Raising structured errors** with `RAISE EXCEPTION … USING ERRCODE, DETAIL, HINT` so application code can branch on stable `SQLSTATE` codes
3. **Catching errors** with **`BEGIN … EXCEPTION WHEN`**, and how PostgreSQL uses an **implicit savepoint** (subtransaction) under the hood
4. **Inspecting caught errors:** `SQLSTATE`, `SQLERRM`, and **`GET STACKED DIAGNOSTICS`** (`CONSTRAINT_NAME`, `TABLE_NAME`, `PG_EXCEPTION_DETAIL`, `PG_EXCEPTION_CONTEXT`)
5. **The `WHEN OTHERS` anti-pattern:** why swallowing unknown errors hides real outages, and how to log + re-throw with bare `RAISE;`
6. **`ASSERT`** for development-time invariants
7. **Performance rule:** never put `BEGIN … EXCEPTION` inside a tight loop

> 🔄 This lesson adds **migration 016** (`payments_provider_ref_uidx` + `shop.process_payment_result()`, section 0). No new seed file is needed.

---

## 0. Setup: migration 016

Create `migrations/016_payment_processing.sql`:

```sql
-- migrations/016_payment_processing.sql
-- 1. Enforce idempotent provider references (allows multiple NULLs).
CREATE UNIQUE INDEX IF NOT EXISTS payments_provider_ref_uidx
    ON shop.payments (provider_ref)
    WHERE provider_ref IS NOT NULL;

-- 2. Safely process a payment capture or failure for a pending order.
CREATE OR REPLACE FUNCTION shop.process_payment_result(
    p_order_id     bigint,
    p_amount       numeric,
    p_status       text,        -- 'captured' or 'failed'
    p_provider_ref text
) RETURNS TABLE (
    outcome     text,
    payment_id  bigint,
    detail_msg  text
)
LANGUAGE plpgsql
AS $$
DECLARE
    v_order      record;
    v_payment_id bigint;
    v_constraint text;
    v_err_msg    text;
BEGIN
    IF p_status NOT IN ('captured', 'failed') THEN
        RAISE EXCEPTION 'Invalid payment result status: %', p_status
            USING ERRCODE = '22023',   -- invalid_parameter_value
                  HINT    = 'Allowed values are ''captured'' or ''failed''.';
    END IF;

    -- Lock the order row so concurrent webhooks cannot double-process it
    BEGIN
        SELECT id, status, total_amount
        INTO STRICT v_order
        FROM   shop.orders
        WHERE  id = p_order_id
        FOR UPDATE;
    EXCEPTION
        WHEN no_data_found THEN
            RAISE EXCEPTION 'Order % does not exist', p_order_id
                USING ERRCODE = 'P0002',
                      DETAIL  = format('No row in shop.orders with id=%s', p_order_id);
    END;

    IF v_order.status <> 'pending' THEN
        RAISE EXCEPTION 'Order % cannot be processed (current status: %)',
                        p_order_id, v_order.status
            USING ERRCODE = 'P0001',
                  HINT    = 'Only pending orders can accept a payment result.';
    END IF;

    IF p_amount <> v_order.total_amount THEN
        RAISE EXCEPTION 'Payment amount (%) does not match order total (%)',
                        p_amount, v_order.total_amount
            USING ERRCODE = 'P0001';
    END IF;

    -- Insert payment record; catch duplicate webhook delivery cleanly
    BEGIN
        INSERT INTO shop.payments (order_id, amount, status, provider_ref)
        VALUES (p_order_id, p_amount, p_status, p_provider_ref)
        RETURNING id INTO v_payment_id;
    EXCEPTION
        WHEN unique_violation THEN
            GET STACKED DIAGNOSTICS
                v_constraint = CONSTRAINT_NAME,
                v_err_msg    = MESSAGE_TEXT;

            RETURN QUERY
            SELECT 'duplicate_ignored'::text,
                   (SELECT id FROM shop.payments WHERE provider_ref = p_provider_ref),
                   format('Duplicate webhook ignored (%s): %s', v_constraint, v_err_msg);
            RETURN;
    END;

    IF p_status = 'captured' THEN
        UPDATE shop.orders SET status = 'paid' WHERE id = p_order_id;
        RETURN QUERY
        SELECT 'paid'::text, v_payment_id, 'Order marked paid'::text;
    ELSE
        -- Payment failed: cancel the order and restore reserved stock atomically
        UPDATE shop.orders SET status = 'cancelled' WHERE id = p_order_id;

        UPDATE shop.products p
        SET    stock = p.stock + oi.quantity
        FROM   shop.order_items oi
        WHERE  oi.order_id = p_order_id
          AND  p.id = oi.product_id;

        RETURN QUERY
        SELECT 'failed_and_restocked'::text,
               v_payment_id,
               'Order cancelled and stock restored'::text;
    END IF;
END;
$$;
```

Apply it in a transaction:

```bash
psql -h localhost -U shopnest_app -d shopnest_dev \
     -v ON_ERROR_STOP=1 -1 -f migrations/016_payment_processing.sql
```

---

## 1. The ShopNest problem

Remember the 2-phase checkout from Lesson 7.1:
1. Transaction 1 reserves stock and creates a `'pending'` order.
2. Outside the DB, ShopNest calls the payment gateway.
3. The gateway calls back with `'captured'` or `'failed'`.

Lots of things can go wrong in step 3:
- The card **declines** (`'failed'`): we must record the failed attempt, cancel the `'pending'` order, and **give the reserved stock back** to `shop.products`.
- The gateway sends the **same webhook twice** (same `provider_ref`): we must return a clean `'duplicate_ignored'` result instead of crashing with `23505`.
- A bug passes a **nonexistent order ID**, an **already-paid order**, or the **wrong amount**: we must fail loudly with a clear, structured error code that the API can turn into HTTP `400`/`404`/`409`.

---

## 2. Raising structured errors (`RAISE`)

PL/pgSQL's `RAISE` statement has several severity levels:
- `RAISE DEBUG` / `LOG` / `INFO` / `NOTICE` / `WARNING` — logs a message and **keeps running**.
- **`RAISE EXCEPTION`** — aborts the current block/transaction and returns an error to the caller.

Instead of raising a bare string, attach **`ERRCODE`**, **`DETAIL`**, and **`HINT`**:

```sql
RAISE EXCEPTION 'Order % cannot be processed (current status: %)',
                p_order_id, v_order.status
    USING ERRCODE = 'P0001',
          DETAIL  = format('order_id=%s, status=%s', p_order_id, v_order.status),
          HINT    = 'Only pending orders can accept a payment result.';
```

Why bother with `ERRCODE`? Because every PostgreSQL client driver (`pg` in Node.js, `psycopg` in Python, `pgx` in Go) exposes `err.code` as a structured 5-character **`SQLSTATE`**. Your API can do:

```js
if (err.code === 'P0002') return res.status(404).json({ error: err.message });
if (err.code === 'P0001') return res.status(409).json({ error: err.message });
```

instead of fragile string matching against English error messages!

### Useful standard `SQLSTATE` codes

| Condition name | `SQLSTATE` | Meaning |
|---|---|---|
| `unique_violation` | `23505` | Duplicate primary key or unique index |
| `foreign_key_violation` | `23503` | Referenced row doesn't exist (or still referenced) |
| `check_violation` | `23514` | `CHECK` constraint failed (e.g., `stock >= 0`) |
| `not_null_violation` | `23502` | `NULL` into a `NOT NULL` column |
| `invalid_parameter_value` | `22023` | Bad argument passed by caller |
| `no_data_found` | `P0002` | `SELECT … INTO STRICT` returned 0 rows |
| `raise_exception` | `P0001` | Generic application-defined `RAISE EXCEPTION` |

---

## 3. Catching errors (`BEGIN … EXCEPTION WHEN`)

Wrap **only the specific statement** that might fail in an inner `BEGIN … EXCEPTION` block:

```sql
BEGIN
    INSERT INTO shop.payments (order_id, amount, status, provider_ref)
    VALUES (p_order_id, p_amount, p_status, p_provider_ref)
    RETURNING id INTO v_payment_id;
EXCEPTION
    WHEN unique_violation THEN
        -- handle duplicate provider_ref cleanly
END;
```

### How `BEGIN … EXCEPTION` actually works under the hood

Every `BEGIN … EXCEPTION` block implicitly creates a **savepoint (subtransaction)**!
- If the `INSERT` succeeds, the subtransaction is released.
- If the `INSERT` throws `unique_violation`, PostgreSQL **rolls back only the changes inside that inner `BEGIN` block**, jumps to the `EXCEPTION` handler, and **keeps the outer transaction alive and healthy** (no `25P02` aborted state!).

> ⚠️ **Performance rule (same as `SAVEPOINT` in Lesson 7.1):** Entering a `BEGIN … EXCEPTION` block is more expensive than a plain `BEGIN … END` block, and hitting 64+ nested/looped subtransactions under concurrency hurts performance. **Never put `BEGIN … EXCEPTION` inside a 10,000-row loop** to skip duplicates — use **`INSERT … ON CONFLICT`** (Lesson 7.2) instead!

---

## 4. Seeing `shop.process_payment_result` in action

Test all four paths inside `BEGIN … ROLLBACK` (using pending order `9` from `seeds/002_seed_orders.sql` — Sadia's `$49.95` order, which holds 5 × `Wooden Spoon Set`, `KIT-SPN-SET`, stock `200`):

```sql
BEGIN;

-- 1. Payment fails -> cancels order 9 and restores its reserved stock!
SELECT * FROM shop.process_payment_result(9, 49.95, 'failed', 'evt_fail_001');
```

```
       outcome        | payment_id |             detail_msg
----------------------+------------+------------------------------------
 failed_and_restocked |          1 | Order cancelled and stock restored
```

```sql
-- 2. Reset order 9 to pending and replay the SAME webhook ref -> caught cleanly!
UPDATE shop.orders SET status = 'pending' WHERE id = 9;
SELECT * FROM shop.process_payment_result(9, 49.95, 'captured', 'evt_fail_001');
```

```
      outcome      | payment_id |                                                             detail_msg
-------------------+------------+-------------------------------------------------------------------------------------------------------------------------------------
 duplicate_ignored |          1 | Duplicate webhook ignored (payments_provider_ref_uidx): duplicate key value violates unique constraint "payments_provider_ref_uidx"
```

```sql
-- 3. Fresh webhook ref -> marks order 9 paid!
SELECT * FROM shop.process_payment_result(9, 49.95, 'captured', 'evt_ok_002');
```

```
 outcome | payment_id |    detail_msg
---------+------------+-------------------
 paid    |          3 | Order marked paid
```

*(Notice `payment_id` jumped from `1` to `3` — the failed duplicate insert inside the `EXCEPTION` block consumed sequence value `2`, just like Lesson 7.1!)*

```sql
-- 4. Already-paid order -> structured P0001 error with HINT
SELECT * FROM shop.process_payment_result(9, 49.95, 'captured', 'evt_ok_003');
-- ERROR:  Order 9 cannot be processed (current status: paid)
-- HINT:  Only pending orders can accept a payment result.

ROLLBACK;
```

---

## 5. Inspecting caught errors (`GET STACKED DIAGNOSTICS`)

Inside an `EXCEPTION` block, you get two built-in variables automatically:
- **`SQLSTATE`** — the 5-character error code (e.g., `'23505'`).
- **`SQLERRM`** — the error message text.

When you need more detail (which exact constraint or table failed, or the PL/pgSQL call stack), use **`GET STACKED DIAGNOSTICS`**:

```sql
EXCEPTION
    WHEN unique_violation OR check_violation THEN
        GET STACKED DIAGNOSTICS
            v_sqlstate   = RETURNED_SQLSTATE,
            v_msg        = MESSAGE_TEXT,
            v_constraint = CONSTRAINT_NAME,
            v_table      = TABLE_NAME,
            v_detail     = PG_EXCEPTION_DETAIL,
            v_context    = PG_EXCEPTION_CONTEXT;
```

This is especially useful when a table has **multiple** unique or check constraints — checking `v_constraint = 'payments_provider_ref_uidx'` ensures you only treat the *expected* constraint violation as a duplicate webhook, and re-throw anything else!

---

## 6. The `WHEN OTHERS` anti-pattern (and bare `RAISE;`)

```sql
-- ❌ ANTI-PATTERN: silently swallows EVERY error (bugs, deadlocks, disk full!)
EXCEPTION
    WHEN OTHERS THEN
        RETURN NULL;
```

Never write `WHEN OTHERS` just to hide errors — you'll spend hours wondering why data mysteriously vanished.

**When `WHEN OTHERS` IS appropriate:** logging extra context before **re-throwing the exact original error** with bare **`RAISE;`**:

```sql
EXCEPTION
    WHEN OTHERS THEN
        RAISE WARNING 'process_payment_result failed for order %: [%] %',
                      p_order_id, SQLSTATE, SQLERRM;
        RAISE;   -- re-throws the exact original error, SQLSTATE, DETAIL, and stack!
```

> 💡 `WHEN OTHERS` catches almost all errors, **except** `query_canceled` (Ctrl+C / `statement_timeout`) and `assert_failure`.

---

## 7. `ASSERT` for development invariants

PL/pgSQL has a lightweight `ASSERT` statement for sanity checks that should *never* fail if your code is right:

```sql
ASSERT v_discounted <= v_subtotal,
       format('Discounted total (%s) exceeded subtotal (%s)!', v_discounted, v_subtotal);
```

If the condition is false (or `NULL`!), PostgreSQL raises `assert_failure` (`P0004`). Assertions are enabled by default (`plpgsql.check_asserts = on`) and can be toggled off in production if needed — so use `ASSERT` for programmer bugs, and `IF … THEN RAISE EXCEPTION` for user-input validation!

---

## 8. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Catching `WHEN OTHERS` and returning `NULL` / `false` | Real bugs (typos, deadlocks, disk errors) disappear silently | Catch specific conditions (`unique_violation`, `no_data_found`), or log and re-throw with bare `RAISE;` |
| Putting `BEGIN … EXCEPTION` inside a 10,000-row loop | Subtransaction overflow → severe performance cliff | Use `INSERT … ON CONFLICT` (Lesson 7.2) or validate in bulk |
| Raising bare text messages with no `ERRCODE` | App code has to regex-match English strings | Use `RAISE EXCEPTION … USING ERRCODE = '...', DETAIL = '...', HINT = '...'` |
| Wrapping an entire 100-line function in one `EXCEPTION WHEN unique_violation` | Accidentally catches a unique violation from the wrong table/statement | Wrap only the single `INSERT`/`UPDATE` in a tight inner `BEGIN … EXCEPTION` block, and check `CONSTRAINT_NAME` |
| Using `ASSERT` to validate user input | Can be disabled via `plpgsql.check_asserts = off` | Use `IF … THEN RAISE EXCEPTION` for user input; `ASSERT` only for internal invariants |
| Forgetting that `BEGIN … EXCEPTION` rolls back everything inside that inner block | Side effects written earlier inside the same inner `BEGIN` vanish when the exception fires | Put work you want to keep *before* the inner `BEGIN … EXCEPTION` block |

---

## 9. Exercises

Make sure migration 016 is applied. Wrap test calls in `BEGIN … ROLLBACK`.

**Q1.** Inside `BEGIN … ROLLBACK`, call `shop.process_payment_result(9999, 10.00, 'captured', 'evt_test_1')`. Verify the `ERROR` message and `DETAIL`.

**Q2.** Inside `BEGIN … ROLLBACK`, call `shop.process_payment_result(1, 25.00, 'captured', 'evt_test_2')` (order `1` is already `'delivered'`). What error and `HINT` do you get?

**Q3.** Inside `BEGIN … ROLLBACK`, call `shop.process_payment_result(9, 10.00, 'captured', 'evt_test_3')` (order `9` is `'pending'` with total `49.95`, not `10.00`). Verify the amount-mismatch guard catches it.

**Q4.** Inside `BEGIN … ROLLBACK`, test the **full failure path** on pending order `9` (`total_amount = 49.95`): check `shop.order_items` for order `9` to see which product and quantity it contains, check that product's `stock` before, call `shop.process_payment_result(9, 49.95, 'failed', 'evt_fail_9')`, and verify order `9` is now `'cancelled'` and the product's `stock` increased by that exact quantity!

**Q5.** Write a PL/pgSQL function `shop.safe_add_tag(p_name text) RETURNS text` that inserts `p_name` into `shop.tags` inside a `BEGIN … EXCEPTION` block:
- On success, returns `'created'`.
- On `unique_violation`, returns `'already_exists'`.
- On `check_violation`, uses `GET STACKED DIAGNOSTICS` to return `'invalid_format: ' || v_constraint`.
Test it inside `BEGIN … ROLLBACK` with `'eco'`, `'Bad Tag!'`, and `'brand-new'`.

**Q6.** Look at Q5: if you were importing 50,000 tags from a CSV, why would calling `shop.safe_add_tag()` in a loop be a bad idea compared to a single bulk `INSERT … ON CONFLICT DO NOTHING`?

**Q7.** Prove that an inner `BEGIN … EXCEPTION` block rolls back **only** what happened inside it: write a small `DO $$ ... $$` block inside `BEGIN … ROLLBACK` that inserts tag `'before-block'`, then inside an inner `BEGIN … EXCEPTION` inserts `'inside-block'` followed by `RAISE EXCEPTION 'boom'`, catches it, and prints which of the two tags exists in `shop.tags`.

**Q8.** Explain why `RAISE;` (with no arguments) inside `WHEN OTHERS` is better than `RAISE EXCEPTION '%', SQLERRM;`.

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
BEGIN;
SELECT * FROM shop.process_payment_result(9999, 10.00, 'captured', 'evt_test_1');
-- ERROR:  Order 9999 does not exist
-- DETAIL:  No row in shop.orders with id=9999
ROLLBACK;
```

**A2.**
```sql
BEGIN;
SELECT * FROM shop.process_payment_result(1, 25.00, 'captured', 'evt_test_2');
-- ERROR:  Order 1 cannot be processed (current status: delivered)
-- HINT:  Only pending orders can accept a payment result.
ROLLBACK;
```

**A3.**
```sql
BEGIN;
SELECT * FROM shop.process_payment_result(9, 10.00, 'captured', 'evt_test_3');
-- ERROR:  Payment amount (10.00) does not match order total (49.95)
ROLLBACK;
```

**A4.**
```sql
BEGIN;

SELECT oi.product_id, p.sku, oi.quantity, p.stock
FROM   shop.order_items oi
JOIN   shop.products p ON p.id = oi.product_id
WHERE  oi.order_id = 9;

SELECT * FROM shop.process_payment_result(9, 49.95, 'failed', 'evt_fail_9');

SELECT id, status FROM shop.orders WHERE id = 9;
SELECT oi.product_id, p.sku, p.stock
FROM   shop.order_items oi
JOIN   shop.products p ON p.id = oi.product_id
WHERE  oi.order_id = 9;

ROLLBACK;
```
Order `9` becomes `'cancelled'` and the product's `stock` increases by `oi.quantity`.

**A5.**
```sql
BEGIN;

CREATE OR REPLACE FUNCTION shop.safe_add_tag(p_name text)
RETURNS text
LANGUAGE plpgsql
AS $$
DECLARE
    v_constraint text;
BEGIN
    INSERT INTO shop.tags (name) VALUES (p_name);
    RETURN 'created';
EXCEPTION
    WHEN unique_violation THEN
        RETURN 'already_exists';
    WHEN check_violation THEN
        GET STACKED DIAGNOSTICS v_constraint = CONSTRAINT_NAME;
        RETURN 'invalid_format: ' || v_constraint;
END;
$$;

SELECT shop.safe_add_tag('eco')       AS dup,
       shop.safe_add_tag('Bad Tag!')  AS bad,
       shop.safe_add_tag('brand-new') AS ok;
-- already_exists | invalid_format: tags_name_format_chk | created

ROLLBACK;
```

**A6.** Every call to `shop.safe_add_tag()` enters a `BEGIN … EXCEPTION` block, creating an internal **subtransaction**. Running 50,000 subtransactions inside one outer transaction blows past PostgreSQL's 64-subtransaction cache and spills to `pg_subtrans`, causing severe slowdown under concurrency. A single `INSERT INTO shop.tags (name) SELECT ... ON CONFLICT (name) DO NOTHING` creates **zero** subtransactions and is orders of magnitude faster.

**A7.**
```sql
BEGIN;

DO $$
BEGIN
    INSERT INTO shop.tags (name) VALUES ('before-block');

    BEGIN
        INSERT INTO shop.tags (name) VALUES ('inside-block');
        RAISE EXCEPTION 'boom';
    EXCEPTION
        WHEN raise_exception THEN
            RAISE NOTICE 'Caught boom!';
    END;
END;
$$;

SELECT name FROM shop.tags WHERE name IN ('before-block', 'inside-block');
-- Only 'before-block' exists! 'inside-block' was rolled back by the implicit savepoint.

ROLLBACK;
```

**A8.** Bare `RAISE;` preserves the **exact original `SQLSTATE`**, `DETAIL`, `HINT`, `CONSTRAINT_NAME`, and `PG_EXCEPTION_CONTEXT`. Writing `RAISE EXCEPTION '%', SQLERRM;` overwrites `SQLSTATE` with generic `P0001` and strips away `DETAIL`, `HINT`, and the constraint metadata!

</details>

---

## Summary

- Use **`RAISE EXCEPTION … USING ERRCODE, DETAIL, HINT`** so app code can handle errors reliably by `SQLSTATE` instead of string matching.
- Wrap only the specific risky statement in **`BEGIN … EXCEPTION WHEN <condition>`** — each block creates an implicit savepoint that rolls back only what happened inside that block.
- Inspect caught errors with `SQLSTATE`, `SQLERRM`, and **`GET STACKED DIAGNOSTICS`** (`CONSTRAINT_NAME`, `TABLE_NAME`, `PG_EXCEPTION_DETAIL`, `PG_EXCEPTION_CONTEXT`).
- Never swallow errors with `WHEN OTHERS`; if you catch `WHEN OTHERS` to log context, re-throw the exact original error with bare **`RAISE;`**.
- Avoid `BEGIN … EXCEPTION` inside tight loops (subtransaction overhead — use `ON CONFLICT` for bulk upserts).
- New in the schema: **migration 016** (`payments_provider_ref_uidx` + `shop.process_payment_result()`).

🎉 **You've finished Level 2 (Intermediate — Real-World SQL)!** ShopNest now has flexible JSONB attributes, image galleries, lookup-table statuses, non-overlapping flash sales, full-text search, ACID checkout with payments, idempotent supplier syncs, reporting views, pricing functions, batched archiving, automatic triggers/auditing, and safe error handling.

**Next (Level 3 — Advanced):** [Lesson 9.1: How Indexes Work & B-Tree](../../level_3/9_indexing/1_how_indexes_work_btree.md). ShopNest hits thousands of orders a minute and the orders page takes 8 seconds — how B-tree indexes work on disk, when PostgreSQL uses them, and when it ignores them.
