# Lesson 8.4: Error Handling in PL/pgSQL

> **Level:** Intermediate · **Time:** about 90 minutes · **Needs:** Lessons 7.1 (transactions, savepoints), 7.2 (`ON CONFLICT`), 8.1 (PL/pgSQL functions), 8.3 (triggers)

## What you'll learn

1. Why ShopNest's payment webhook needs more than an `INSERT`: a redelivered event **charged order 9 twice in the books** (99.90 captured for a 49.95 order), and a unique index alone turned it into a raw `23505` and an aborted transaction
2. **Raising errors** the application can act on: `RAISE` levels, `RAISE EXCEPTION … USING ERRCODE, DETAIL, HINT`, and ShopNest's own SQLSTATE codes (`SN001`–`SN004`)
3. **Migration 016**: `shop.process_payment_result()`, an idempotent webhook. A redelivered event returns `duplicate_ignored`, even when two copies arrive **at the same moment** (the second waited 2.2 s and then answered from the first)
4. **Catching errors** with `BEGIN … EXCEPTION WHEN`: the hidden savepoint, why **variables are not rolled back**, and what `WHEN OTHERS` doesn't catch (`statement_timeout`, `ASSERT`)
5. **`GET STACKED DIAGNOSTICS`** (constraint, table, column, context) to handle only the error you expected and re-raise the rest
6. The **`WHEN OTHERS` anti-pattern**: a misspelled column turned every stock level into 0, silently; and why bare **`RAISE;`** keeps `23505` while `RAISE EXCEPTION '%', SQLERRM` turns it into `P0001`
7. What an `EXCEPTION` block costs: 100,000 inserts took about the same time with or without one, but used **100,001 transaction IDs instead of 1**
8. **`ASSERT`** for programmer mistakes, and why it's no place for input checks: any session can switch it off

> 🔄 This lesson adds **migration 016** (`payments_provider_ref_uidx` and `shop.process_payment_result()`, section 0). No seed changes: `payments` is already in the `TRUNCATE` line (Lesson 7.1).

All timings were measured on PostgreSQL 18.7 in a Podman container on a 12-core machine. Your numbers will differ; the ratios between them are what matter. In section 2 onwards, outputs are shown with `\set VERBOSITY verbose` where the error code matters (section 2.4).

---

## 0. Setup: migration 016

Create `migrations/016_payment_processing.sql`:

```sql
-- migrations/016_payment_processing.sql
-- Payment webhook: record a provider's 'captured' or 'failed' result for a pending order,
-- exactly once per provider event.

-- 1. One payment per provider reference (payments without one, e.g. cash, stay allowed).
CREATE UNIQUE INDEX IF NOT EXISTS payments_provider_ref_uidx
    ON shop.payments (provider_ref)
    WHERE provider_ref IS NOT NULL;

-- 2. The webhook function. Errors use ShopNest's own SQLSTATE class 'SN' (section 2.3):
--      SN001 order not found          SN003 amount doesn't match the order
--      SN002 order isn't pending      SN004 provider_ref belongs to another payment
CREATE OR REPLACE FUNCTION shop.process_payment_result(
    p_order_id     bigint,
    p_amount       numeric,
    p_status       text,        -- 'captured' or 'failed'
    p_provider_ref text
) RETURNS TABLE (
    outcome     text,           -- 'paid', 'failed_and_restocked' or 'duplicate_ignored'
    payment_id  bigint,
    detail_msg  text
)
LANGUAGE plpgsql
AS $$
DECLARE
    v_order      record;
    v_payment    record;
    v_payment_id bigint;
BEGIN
    -- 1. Check the arguments
    IF p_status IS NULL OR p_status NOT IN ('captured', 'failed') THEN
        RAISE EXCEPTION 'Invalid payment result status: %', coalesce(p_status, 'NULL')
            USING ERRCODE = 'invalid_parameter_value',
                  HINT    = 'Allowed values are ''captured'' and ''failed''.';
    END IF;

    IF p_provider_ref IS NULL THEN
        RAISE EXCEPTION 'A payment result needs a provider reference'
            USING ERRCODE = 'null_value_not_allowed';
    END IF;

    -- 2. Lock the order: deliveries for the same order now run one at a time
    SELECT o.id, o.status, o.total_amount
    INTO   v_order
    FROM   shop.orders o
    WHERE  o.id = p_order_id
    FOR UPDATE;

    IF NOT FOUND THEN
        RAISE EXCEPTION 'Order % does not exist', p_order_id
            USING ERRCODE = 'SN001';
    END IF;

    -- 3. A redelivered event: answer as before, change nothing
    SELECT p.id, p.order_id, p.amount, p.status
    INTO   v_payment
    FROM   shop.payments p
    WHERE  p.provider_ref = p_provider_ref;

    IF FOUND THEN
        IF v_payment.order_id = p_order_id
           AND v_payment.amount = p_amount
           AND v_payment.status = p_status THEN
            RETURN QUERY
            SELECT 'duplicate_ignored'::text, v_payment.id,
                   format('Event %s was already recorded as payment %s', p_provider_ref, v_payment.id);
            RETURN;
        END IF;

        RAISE EXCEPTION 'Provider reference % already belongs to payment %', p_provider_ref, v_payment.id
            USING ERRCODE = 'SN004',
                  DETAIL  = format('Payment %s: order %s, %s, %s. This call: order %s, %s, %s.',
                                   v_payment.id, v_payment.order_id, v_payment.amount, v_payment.status,
                                   p_order_id, p_amount, p_status);
    END IF;

    -- 4. Only a pending order with the right amount can take a result
    IF v_order.status <> 'pending' THEN
        RAISE EXCEPTION 'Order % cannot be processed (current status: %)', p_order_id, v_order.status
            USING ERRCODE = 'SN002',
                  HINT    = 'Only pending orders can accept a payment result.';
    END IF;

    IF p_amount <> v_order.total_amount THEN
        RAISE EXCEPTION 'Payment amount (%) does not match order total (%)', p_amount, v_order.total_amount
            USING ERRCODE = 'SN003',
                  DETAIL  = format('Order %s', p_order_id);
    END IF;

    -- 5. Record the payment. The same reference sent for another order at the same
    --    moment isn't serialized by the order lock: ON CONFLICT catches it without an error.
    INSERT INTO shop.payments (order_id, amount, status, provider_ref)
    VALUES (p_order_id, p_amount, p_status, p_provider_ref)
    ON CONFLICT (provider_ref) WHERE provider_ref IS NOT NULL DO NOTHING
    RETURNING id INTO v_payment_id;

    IF v_payment_id IS NULL THEN
        RAISE EXCEPTION 'Provider reference % was just recorded by another call', p_provider_ref
            USING ERRCODE = 'SN004';
    END IF;

    -- 6. Apply the result
    IF p_status = 'captured' THEN
        UPDATE shop.orders SET status = 'paid' WHERE id = p_order_id;

        RETURN QUERY
        SELECT 'paid'::text, v_payment_id, 'Order marked paid'::text;
    ELSE
        -- The checkout reserved the stock (Lesson 7.1): give it back
        UPDATE shop.orders SET status = 'cancelled' WHERE id = p_order_id;

        UPDATE shop.products p
        SET    stock = p.stock + oi.quantity
        FROM   shop.order_items oi
        WHERE  oi.order_id = p_order_id
          AND  p.id = oi.product_id;

        RETURN QUERY
        SELECT 'failed_and_restocked'::text, v_payment_id, 'Order cancelled and stock restored'::text;
    END IF;
END;
$$;
```

Sections 2 to 4 go through it. Apply it in a transaction:

```bash
psql -h localhost -U shopnest_app -d shopnest_dev \
     -v ON_ERROR_STOP=1 -1 -f migrations/016_payment_processing.sql
```

```
CREATE INDEX
CREATE FUNCTION
```

On a database that already holds duplicate references (section 1's double booking, for example), the index can't be built and the whole migration rolls back:

```
ERROR:  could not create unique index "payments_provider_ref_uidx"
DETAIL:  Key (provider_ref)=(evt_3001) is duplicated.
```

Find them with `SELECT provider_ref, count(*) FROM shop.payments WHERE provider_ref IS NOT NULL GROUP BY 1 HAVING count(*) > 1;`, decide with finance which row is real, and remove the others before running the migration again.

Every table and column name in the function is schema-qualified (`shop.orders`, `o.id`). Lesson 13.1 makes this function `SECURITY DEFINER` with `search_path = pg_catalog, pg_temp`, and it keeps working only because nothing in it relies on the search path.

---

## 1. The ShopNest problem

Lesson 7.1 split checkout in two: one transaction reserves stock and creates a `pending` order, then ShopNest sends the customer to the payment provider. The result comes back later as a **webhook**, an HTTP call from the provider with the order, the amount, `captured` or `failed`, and the provider's event ID (`provider_ref`).

Providers deliver webhooks **at least once**: if ShopNest's answer is slow or lost, the same event arrives again, sometimes twice at the same moment. The first webhook handler was two statements in the API:

```sql
BEGIN;
INSERT INTO shop.payments (order_id, amount, status, provider_ref) VALUES (9, 49.95, 'captured', 'evt_3001');
UPDATE shop.orders SET status = 'paid' WHERE id = 9;
COMMIT;
```

Here's what a redelivery of `evt_3001` did, before migration 016:

```
 id | order_id | amount |  status  | provider_ref
----+----------+--------+----------+--------------
  1 |        9 |  49.95 | captured | evt_3001
  2 |        9 |  49.95 | captured | evt_3001
(2 rows)

 captured_for_order_9
----------------------
                99.90
```

The customer was charged once, but ShopNest's books say 99.90. Finance found it when the month didn't reconcile.

Lesson 7.2 announced the fix for the duplicate: a unique index on `provider_ref`. With it, the redelivery fails:

```
BEGIN
ERROR:  23505: duplicate key value violates unique constraint "payments_provider_ref_uidx"
DETAIL:  Key (provider_ref)=(evt_3001) already exists.
SCHEMA NAME:  shop
TABLE NAME:  payments
CONSTRAINT NAME:  payments_provider_ref_uidx
ERROR:  25P02: current transaction is aborted, commands ignored until end of transaction block
ROLLBACK
```

No double booking, but no good answer either. The API sent the provider a `500` with an index name in it; the provider retried for hours, getting a `500` each time, and finally flagged ShopNest's endpoint as broken. And a redelivery isn't the only way in: an event for an order that doesn't exist, one that's already cancelled, or an amount that doesn't match all need **different** answers.

This lesson moves the webhook into one function that decides every case in the database, under a row lock, and reports each problem with an error code the API can turn into the right HTTP answer.

---

## 2. Raising errors

### 2.1 `RAISE` levels

`RAISE` sends a message. Its level decides whether the function goes on:

```sql
DO $$
BEGIN
    RAISE DEBUG   'debug: hidden by default';
    RAISE LOG     'log: goes to the server log';
    RAISE INFO    'info: always sent to the client';
    RAISE NOTICE  'notice: sent by default';
    RAISE WARNING 'warning: sent by default';
    RAISE NOTICE  'still running after the warning';
END $$;
```

```
INFO:  00000: info: always sent to the client
NOTICE:  00000: notice: sent by default
WARNING:  01000: warning: sent by default
NOTICE:  00000: still running after the warning
DO
```

`DEBUG`, `LOG`, `INFO`, `NOTICE` and `WARNING` report and carry on. Which ones reach the client depends on `client_min_messages` (default `notice`), and which reach the server log on `log_min_messages` (default `warning`). Only **`RAISE EXCEPTION`** (the default level, if you leave it out) stops: it aborts the function, the statement that called it, and the caller's transaction unless something catches it (section 5).

### 2.2 `RAISE EXCEPTION … USING`

A bare message gets the generic code `P0001`:

```sql
DO $$ BEGIN RAISE EXCEPTION 'plain message, no code'; END $$;
```

```
ERROR:  P0001: plain message, no code
CONTEXT:  PL/pgSQL function inline_code_block line 1 at RAISE
```

The application could only tell this error from any other by its English text. `USING` adds fields a program can read:

```sql
DO $$
BEGIN
    RAISE EXCEPTION 'Order % cannot be processed', 9
        USING ERRCODE = 'SN002',
              DETAIL  = 'status is paid',
              HINT    = 'Only pending orders.',
              SCHEMA  = 'shop', TABLE = 'orders', COLUMN = 'status';
END $$;
```

```
ERROR:  SN002: Order 9 cannot be processed
DETAIL:  status is paid
HINT:  Only pending orders.
CONTEXT:  PL/pgSQL function inline_code_block line 3 at RAISE
SCHEMA NAME:  shop
TABLE NAME:  orders
COLUMN NAME:  status
```

| Option | Use it for |
|---|---|
| `ERRCODE` | The SQLSTATE the application branches on (section 2.3) |
| `MESSAGE` | The message, if you don't give one after `EXCEPTION` |
| `DETAIL` | Facts about this case: ids, values, the state found |
| `HINT` | What the caller could do about it |
| `SCHEMA`, `TABLE`, `COLUMN`, `CONSTRAINT`, `DATATYPE` | Which object the error is about, in the same fields PostgreSQL's own errors use |

`%` in the message is replaced by the next argument, in order. For anything more complex (several values in a `DETAIL`, a number with two decimals), build the string with `format()`, as migration 016 does.

### 2.3 SQLSTATE codes, PostgreSQL's and your own

Every error has a five-character **SQLSTATE**. The first two characters are its class:

| Code | Condition name | Raised when |
|---|---|---|
| `23505` | `unique_violation` | A unique index or constraint would be broken |
| `23503` | `foreign_key_violation` | A referenced row is missing, or still referenced |
| `23514` | `check_violation` | A `CHECK` constraint fails |
| `23502` | `not_null_violation` | `NULL` into a `NOT NULL` column |
| `22023` | `invalid_parameter_value` | A bad argument (raised by you, usually) |
| `22004` | `null_value_not_allowed` | A `NULL` where one isn't allowed (raised by you) |
| `40001` | `serialization_failure` | Retry the transaction (Lesson 7.1) |
| `40P01` | `deadlock_detected` | Retry the transaction (Lesson 11.4) |
| `57014` | `query_canceled` | Cancel or `statement_timeout` |
| `P0001` | `raise_exception` | `RAISE EXCEPTION` without a code |
| `P0002` | `no_data_found` | `SELECT … INTO STRICT` found no row (Lesson 8.1) |
| `P0004` | `assert_failure` | A failed `ASSERT` (section 9) |

You can raise any of them by code or by condition name:

```sql
DO $$ BEGIN RAISE unique_violation USING MESSAGE = 'raised by condition name'; END $$;
DO $$ BEGIN RAISE SQLSTATE 'SN001' USING MESSAGE = 'raised by SQLSTATE'; END $$;
```

```
ERROR:  23505: raised by condition name
ERROR:  SN001: raised by SQLSTATE
```

For errors that only make sense to ShopNest ("order isn't pending"), reusing a PostgreSQL code would be ambiguous: `P0001` comes from every unlabelled `RAISE` in every function. Migration 016 uses its **own class, `SN`**, which PostgreSQL doesn't use. Codes are five digits or **uppercase** letters; anything else is read as a condition name:

```sql
DO $$ BEGIN RAISE EXCEPTION 'bad code' USING ERRCODE = 'sn001'; END $$;
DO $$ BEGIN RAISE EXCEPTION 'bad code' USING ERRCODE = 'SN01'; END $$;
```

```
ERROR:  unrecognized exception condition "sn001"
ERROR:  42704: unrecognized exception condition "SN01"
```

Keep the list of your codes in one place (migration 016's header comment, and the API's error-mapping table): a code is a contract between the database and the application.

### 2.4 What the application sees

`psql` hides the code by default. `\set VERBOSITY verbose` shows it, and after an error, `\errverbose` shows the last one in full. Drivers always get all fields: node-postgres (Lesson 16.1) puts them on the error object as `err.code`, `err.detail`, `err.hint`, `err.table`, `err.constraint`. The webhook handler maps codes to answers:

| SQLSTATE | Meaning | HTTP answer | Will the provider retry? |
|---|---|---|---|
| (none, `outcome = 'duplicate_ignored'`) | Already recorded | `200` | No |
| `SN001` | Unknown order | `404` | Yes, then alert a human |
| `SN002` | Order not pending | `409` | No; alert a human (a payment for a cancelled order needs a refund) |
| `SN003` | Wrong amount | `422` | No; alert a human |
| `SN004` | Reference belongs to another payment | `409` | No; alert a human |
| `22023`, `22004` | Malformed webhook | `400` | No |
| `40001`, `40P01` | Concurrency | Retry the transaction in the API | |
| anything else | A bug or an outage | `500` | Yes |

```js
const answers = { SN001: 404, SN002: 409, SN003: 422, SN004: 409, '22023': 400, '22004': 400 };
// ...
} catch (err) {
  await client.query('ROLLBACK');
  const status = answers[err.code] ?? 500;
  log.warn({ code: err.code, detail: err.detail }, err.message);
  res.status(status).json({ error: err.message });
}
```

The handler branches on `err.code`, never on the message. Messages can be reworded or translated (`lc_messages`); codes don't change.

---

## 3. `shop.process_payment_result` at work

Order 9 is pending at 49.95. A capture, and the same event again:

```sql
BEGIN;
SELECT * FROM shop.process_payment_result(9, 49.95, 'captured', 'evt_1001');
SELECT * FROM shop.process_payment_result(9, 49.95, 'captured', 'evt_1001');
SELECT id, order_id, amount, status, provider_ref FROM shop.payments;
SELECT id, status FROM shop.orders WHERE id = 9;
ROLLBACK;
```

```
 outcome | payment_id |    detail_msg
---------+------------+-------------------
 paid    |          1 | Order marked paid

      outcome      | payment_id |                    detail_msg
-------------------+------------+--------------------------------------------------
 duplicate_ignored |          1 | Event evt_1001 was already recorded as payment 1

 id | order_id | amount |  status  | provider_ref
----+----------+--------+----------+--------------
  1 |        9 |  49.95 | captured | evt_1001

 id | status
----+--------
  9 | paid
```

One payment, the order paid, and the redelivery answered with the same `payment_id`. The API returns `200` to both.

A failed payment for order 11 (pending, 65.00) cancels the order and gives back the stock the checkout reserved:

```sql
BEGIN;
SELECT p.sku, oi.quantity, p.stock
FROM   shop.order_items oi JOIN shop.products p ON p.id = oi.product_id
WHERE  oi.order_id = 11;

SELECT * FROM shop.process_payment_result(11, 65.00, 'failed', 'evt_1002');

SELECT p.sku, oi.quantity, p.stock
FROM   shop.order_items oi JOIN shop.products p ON p.id = oi.product_id
WHERE  oi.order_id = 11;
ROLLBACK;
```

```
     sku      | quantity | stock
--------------+----------+-------
 KIT-TRAY-BMB |        1 |    40
 LGT-LMP-TBL  |        1 |    22

       outcome        | payment_id |             detail_msg
----------------------+------------+------------------------------------
 failed_and_restocked |          2 | Order cancelled and stock restored

     sku      | quantity | stock
--------------+----------+-------
 KIT-TRAY-BMB |        1 |    41
 LGT-LMP-TBL  |        1 |    23
```

The failed attempt is recorded too (payment 2, `status = 'failed'`), so support can see it. The `payment_id` is 2 because the first transaction's 1 was used and rolled back; sequences don't roll back.

Everything else is an error, each with its own code:

```sql
SELECT * FROM shop.process_payment_result(1, 25.00, 'captured', 'evt_1003');    -- order 1 is delivered
SELECT * FROM shop.process_payment_result(11, 60.00, 'captured', 'evt_1004');   -- total is 65.00
SELECT * FROM shop.process_payment_result(404, 10.00, 'captured', 'evt_1005');  -- no such order
SELECT * FROM shop.process_payment_result(11, 65.00, 'refunded', 'evt_1006');   -- not a webhook result
SELECT * FROM shop.process_payment_result(11, 65.00, 'captured', NULL);         -- no event ID
```

```
ERROR:  SN002: Order 1 cannot be processed (current status: delivered)
HINT:  Only pending orders can accept a payment result.
CONTEXT:  PL/pgSQL function process_payment_result(bigint,numeric,text,text) line 56 at RAISE

ERROR:  SN003: Payment amount (60.00) does not match order total (65.00)
DETAIL:  Order 11
CONTEXT:  PL/pgSQL function process_payment_result(bigint,numeric,text,text) line 62 at RAISE

ERROR:  SN001: Order 404 does not exist
CONTEXT:  PL/pgSQL function process_payment_result(bigint,numeric,text,text) line 27 at RAISE

ERROR:  22023: Invalid payment result status: refunded
HINT:  Allowed values are 'captured' and 'failed'.
CONTEXT:  PL/pgSQL function process_payment_result(bigint,numeric,text,text) line 9 at RAISE

ERROR:  22004: A payment result needs a provider reference
CONTEXT:  PL/pgSQL function process_payment_result(bigint,numeric,text,text) line 15 at RAISE
```

`CONTEXT` names the function and line, which helps whoever reads the log. The `NULL` reference is refused because idempotency depends on it: a payment without a reference could never be recognized as a redelivery (and the partial unique index allows any number of `NULL`s).

A reference that already belongs to a **different** payment is the one case that looks like a duplicate but isn't:

```sql
BEGIN;
SELECT * FROM shop.process_payment_result(9, 49.95, 'captured', 'evt_1001');
SELECT * FROM shop.process_payment_result(11, 65.00, 'captured', 'evt_1001');
ROLLBACK;
```

```
ERROR:  SN004: Provider reference evt_1001 already belongs to payment 1
DETAIL:  Payment 1: order 9, 49.95, captured. This call: order 11, 65.00, captured.
```

Answering `duplicate_ignored` here would leave order 11 pending forever while the API told the provider all was well. Something is wrong (a bug in the API, or a forged webhook), and the `DETAIL` gives whoever investigates both sides.

---

## 4. Idempotent under concurrency

### 4.1 The order of the checks

Step 3 (already recorded?) runs **before** step 4 (still pending?). The earlier version of this function, in an older edition of this guide, did it the other way round, and a redelivery got:

```
ERROR:  P0001: Order 9 cannot be processed (current status: paid)
HINT:  Only pending orders can accept a payment result.
```

The first delivery had made the order `paid`, so the second one failed the status check before it could be recognized as a repeat. The API answered `409`, the provider kept the event in its retry queue, and the alerts fired for an event that had been handled perfectly. Checking for the event first makes a redelivery give the same answer as the first delivery, whatever happened to the order since. That's what *idempotent* means.

### 4.2 Two deliveries at the same moment

Two copies of one event, a second apart, with the first transaction held open for 3 seconds. **Terminal A:**

```sql
BEGIN;
SELECT * FROM shop.process_payment_result(9, 49.95, 'captured', 'evt_same');
-- wait a few seconds before committing
```

```
 outcome | payment_id |    detail_msg
---------+------------+-------------------
 paid    |          1 | Order marked paid
```

**Terminal B** (waits):

```sql
SELECT * FROM shop.process_payment_result(9, 49.95, 'captured', 'evt_same');
```

**Terminal A:** `COMMIT;`. B finishes:

```
      outcome      | payment_id |                    detail_msg
-------------------+------------+--------------------------------------------------
 duplicate_ignored |          1 | Event evt_same was already recorded as payment 1
```

B waited **2.2 s** at step 2, `SELECT … FOR UPDATE` on order 9, until A committed. Then its next statement, step 3, saw A's payment: in `READ COMMITTED` each statement takes a new snapshot (Lesson 7.1). The lock is what makes deliveries for one order run one at a time, and the check after it is what makes the second one harmless. Without the `FOR UPDATE`, both would have passed step 3 before either inserted.

Run `./seeds/reset.sh` before the next test.

### 4.3 The case the lock doesn't cover

The order lock doesn't help when one reference arrives for **two different orders** at once: each call locks its own order, and both pass step 3. Repeat the test with order 9 in A and order 11 in B, both with `'evt_shared'`. B waits, this time on the unique index, and then:

```
ERROR:  Provider reference evt_shared was just recorded by another call
CONTEXT:  PL/pgSQL function process_payment_result(bigint,numeric,text,text) line 75 at RAISE
```

B's `INSERT … ON CONFLICT … DO NOTHING` waited for A's insert of the same key, found it committed, and inserted nothing, so `RETURNING … INTO` left `v_payment_id` `NULL`, and the function raised `SN004`. Order 11 stays pending, and only A's payment exists.

The function could have caught a `unique_violation` from a plain `INSERT` instead. It uses `ON CONFLICT` because it doesn't need an `EXCEPTION` block, and section 8 shows what each of those costs. The rule from Lesson 7.2 holds: when a conflict is an expected outcome, `ON CONFLICT` is the tool; `EXCEPTION` is for errors you can't predict with a `WHERE` or a constraint.

---

## 5. Catching errors: `BEGIN … EXCEPTION`

A PL/pgSQL block can end with handlers:

```sql
BEGIN
    -- statements
EXCEPTION
    WHEN unique_violation THEN
        -- ...
    WHEN check_violation OR not_null_violation THEN
        -- ...
    WHEN SQLSTATE 'SN002' THEN
        -- ...
END;
```

When a statement in the block fails, PostgreSQL checks the handlers in order; the first one whose condition matches runs, and execution continues **after the block's `END`**. If none matches, the error goes on up to the enclosing block, then to the caller.

### 5.1 The hidden savepoint

Entering a block that has an `EXCEPTION` section starts a **savepoint** (Lesson 7.1). An error rolls back to it, so everything the block wrote is undone. Everything before the block stays:

```sql
BEGIN;
DO $$
DECLARE
    v_steps int := 0;
BEGIN
    INSERT INTO shop.tags (name) VALUES ('before-block');
    v_steps := v_steps + 1;

    BEGIN
        INSERT INTO shop.tags (name) VALUES ('inside-block');
        v_steps := v_steps + 1;
        INSERT INTO shop.tags (name) VALUES ('Bad Tag!');      -- breaks tags_name_format_chk
        v_steps := v_steps + 1;
    EXCEPTION
        WHEN check_violation THEN
            RAISE NOTICE 'caught %: %, v_steps = %', SQLSTATE, SQLERRM, v_steps;
    END;

    INSERT INTO shop.tags (name) VALUES ('after-block');
END $$;

SELECT name FROM shop.tags WHERE name LIKE '%block' ORDER BY id;
ROLLBACK;
```

```
NOTICE:  caught 23514: new row for relation "tags" violates check constraint "tags_name_format_chk", v_steps = 2
DO
     name
--------------
 before-block
 after-block
```

- `inside-block` is gone: the error rolled the block back to its savepoint, so the handler runs as if the block's writes never happened.
- `before-block` and `after-block` stayed, and the outer transaction is healthy: no `25P02`, unlike section 1.
- **`v_steps` is 2, not 1.** Variables aren't part of the database, so the rollback doesn't touch them. A counter or flag set inside the block keeps its value even though the rows it counted are gone. Don't trust variables set in a block once its handler runs.

### 5.2 Only what you name is caught

A handler for `unique_violation` doesn't see a `check_violation`:

```sql
DO $$
BEGIN
    BEGIN
        INSERT INTO shop.tags (name) VALUES ('Bad Tag!');
    EXCEPTION
        WHEN unique_violation THEN RAISE NOTICE 'duplicate';
    END;
END $$;
```

```
ERROR:  new row for relation "tags" violates check constraint "tags_name_format_chk"
DETAIL:  Failing row contains (10, Bad Tag!).
CONTEXT:  SQL statement "INSERT INTO shop.tags (name) VALUES ('Bad Tag!')"
PL/pgSQL function inline_code_block line 4 at SQL statement
```

That's what you want: an error you didn't plan for should reach someone. Condition names are checked when the function is created, so a typo fails early:

```sql
CREATE FUNCTION pg_temp.f() RETURNS void LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO shop.tags (name) VALUES ('x');
EXCEPTION WHEN unique_violaton THEN NULL;
END $$;
```

```
ERROR:  unrecognized exception condition "unique_violaton"
CONTEXT:  compilation of PL/pgSQL function "f" near line 4
```

`WHEN OTHERS` matches every error **except two**, both on purpose:

```sql
SET statement_timeout = '200ms';
DO $$
BEGIN
    PERFORM pg_sleep(1);
EXCEPTION WHEN OTHERS THEN
    RAISE NOTICE 'caught by OTHERS: %', SQLSTATE;
END $$;
RESET statement_timeout;
```

```
ERROR:  canceling statement due to statement timeout
CONTEXT:  SQL statement "SELECT pg_sleep(1)"
PL/pgSQL function inline_code_block line 3 at PERFORM
```

`query_canceled` (`57014`: a cancel or `statement_timeout`) and `assert_failure` (`P0004`) pass straight through `WHEN OTHERS`, so a function can't accidentally make itself impossible to cancel, or hide a failed assertion. You can still catch them by name (`WHEN query_canceled`), which you should almost never do.

---

## 6. Inspecting the error: `GET STACKED DIAGNOSTICS`

Inside a handler, `SQLSTATE` and `SQLERRM` hold the code and message. `GET STACKED DIAGNOSTICS` gives everything else. Here is a function that prints all of it and then re-raises:

```sql
BEGIN;

CREATE FUNCTION shop.add_tag_verbose(p_name text) RETURNS text LANGUAGE plpgsql AS $$
DECLARE
    v_state text; v_msg text; v_detail text; v_hint text;
    v_schema text; v_table text; v_column text; v_constraint text; v_context text;
BEGIN
    INSERT INTO shop.tags (name) VALUES (p_name);
    RETURN 'created';
EXCEPTION WHEN OTHERS THEN
    GET STACKED DIAGNOSTICS
        v_state      = RETURNED_SQLSTATE,
        v_msg        = MESSAGE_TEXT,
        v_detail     = PG_EXCEPTION_DETAIL,
        v_hint       = PG_EXCEPTION_HINT,
        v_schema     = SCHEMA_NAME,
        v_table      = TABLE_NAME,
        v_column     = COLUMN_NAME,
        v_constraint = CONSTRAINT_NAME,
        v_context    = PG_EXCEPTION_CONTEXT;
    RAISE NOTICE E'sqlstate:   %\nmessage:    %\ndetail:     %\nhint:       %\nschema:     %\ntable:      %\ncolumn:     %\nconstraint: %\ncontext:    %',
        v_state, v_msg, v_detail, v_hint, v_schema, v_table, v_column, v_constraint, v_context;
    RAISE;
END;
$$;

SAVEPOINT s;
SELECT shop.add_tag_verbose('eco');          -- already exists
ROLLBACK TO s;
SELECT shop.add_tag_verbose('Bad Tag!');     -- breaks the format check
ROLLBACK TO s;
SELECT shop.add_tag_verbose(NULL);           -- NOT NULL
ROLLBACK;
```

```
NOTICE:  sqlstate:   23505
message:    duplicate key value violates unique constraint "tags_name_key"
detail:     Key (name)=(eco) already exists.
hint:
schema:     shop
table:      tags
column:
constraint: tags_name_key
context:    SQL statement "INSERT INTO shop.tags (name) VALUES (p_name)"
PL/pgSQL function add_tag_verbose(text) line 6 at SQL statement

NOTICE:  sqlstate:   23514
message:    new row for relation "tags" violates check constraint "tags_name_format_chk"
detail:     Failing row contains (12, Bad Tag!).
...
constraint: tags_name_format_chk

NOTICE:  sqlstate:   23502
message:    null value in column "name" of relation "tags" violates not-null constraint
detail:     Failing row contains (13, null).
...
column:     name
constraint:
```

(Each `NOTICE` was followed by the re-raised `ERROR`, not shown.) Fields that don't apply are empty strings, not `NULL`: a unique violation has no column, a `NOT NULL` violation has a column but no constraint name.

`CONSTRAINT_NAME` is how a handler makes sure it caught **the** error it expected, not just one of the same kind. `products` has seven `CHECK` constraints; a handler meant for one of them should look like this:

```sql
EXCEPTION
    WHEN check_violation THEN
        GET STACKED DIAGNOSTICS v_constraint = CONSTRAINT_NAME;
        IF v_constraint = 'products_price_chk' THEN
            RAISE EXCEPTION 'Price can''t be negative' USING ERRCODE = 'SN007';
        END IF;
        RAISE;   -- any other check: not ours to handle
```

`GET STACKED DIAGNOSTICS` is only allowed inside a handler. Outside one, `GET DIAGNOSTICS` (without `STACKED`) reads `ROW_COUNT` and the current call stack (`PG_CONTEXT`), as Lesson 8.2 used it.

---

## 7. `WHEN OTHERS`, the swallowing handler

A helper for the storefront that "never fails":

```sql
BEGIN;

CREATE FUNCTION shop.product_stock_safe(p_sku text) RETURNS int LANGUAGE plpgsql AS $$
DECLARE
    v_stock int;
BEGIN
    SELECT stok INTO v_stock FROM shop.products WHERE sku = p_sku;
    RETURN v_stock;
EXCEPTION WHEN OTHERS THEN
    RETURN 0;
END;
$$;

SELECT sku, shop.product_stock_safe(sku) AS stock FROM shop.products WHERE sku LIKE 'KIT-%' ORDER BY id;
ROLLBACK;
```

```
     sku      | stock
--------------+-------
 KIT-MUG-350  |     0
 KIT-TRAY-BMB |     0
 KIT-KETL-STL |     0
 KIT-SPN-SET  |     0
 KIT-JAR-GLS  |     0
 KIT-PAN-CI   |     0
```

`stok` is a typo. PL/pgSQL checks the query only when it first runs, the `undefined_column` error went into `WHEN OTHERS`, and every product shows "out of stock". No error anywhere, no log line. The same handler would also turn a deadlock, a lost connection to a disk or a permissions problem into "0". A function that returns a wrong answer is worse than one that fails.

If you catch `OTHERS` at all, it's to **add information and re-raise**. Compare two ways to re-raise:

```sql
BEGIN;

CREATE FUNCTION shop.rethrow_bare() RETURNS void LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO shop.tags (name) VALUES ('eco');
EXCEPTION WHEN OTHERS THEN
    RAISE WARNING 'add tag failed: [%] %', SQLSTATE, SQLERRM;
    RAISE;
END;
$$;

CREATE FUNCTION shop.rethrow_text() RETURNS void LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO shop.tags (name) VALUES ('eco');
EXCEPTION WHEN OTHERS THEN
    RAISE EXCEPTION '%', SQLERRM;
END;
$$;

SAVEPOINT s;
SELECT shop.rethrow_bare();
ROLLBACK TO s;
SELECT shop.rethrow_text();
ROLLBACK;
```

```
WARNING:  01000: add tag failed: [23505] duplicate key value violates unique constraint "tags_name_key"
ERROR:  23505: duplicate key value violates unique constraint "tags_name_key"
DETAIL:  Key (name)=(eco) already exists.
CONTEXT:  SQL statement "INSERT INTO shop.tags (name) VALUES ('eco')"
PL/pgSQL function rethrow_bare() line 3 at SQL statement
SCHEMA NAME:  shop
TABLE NAME:  tags
CONSTRAINT NAME:  tags_name_key

ERROR:  P0001: duplicate key value violates unique constraint "tags_name_key"
CONTEXT:  PL/pgSQL function rethrow_text() line 5 at RAISE
```

Bare **`RAISE;`** re-raises the original error unchanged: `23505`, its `DETAIL`, the constraint name, and the context pointing at the `INSERT`. `RAISE EXCEPTION '%', SQLERRM` raises a **new** error with the same words: code `P0001`, no detail, no constraint, and a context pointing at the handler. An API that maps `23505` to "already exists" now answers `500`.

Bare `RAISE;` works only inside a handler. To add your own words *and* keep the code, pass it on: `RAISE EXCEPTION 'tag import failed: %', SQLERRM USING ERRCODE = SQLSTATE;`.

---

## 8. What an `EXCEPTION` block costs

Each time a block with an `EXCEPTION` section starts, PostgreSQL creates a subtransaction; when the block writes, the subtransaction gets its own **transaction ID**. To see what that means, 100,000 tags were inserted four ways, first into an empty table, then with every second name already there. Three runs each, median shown:

```sql
-- 1. One statement
INSERT INTO shop.tags (name)
SELECT 'lab-' || g FROM generate_series(1, 100000) g
ON CONFLICT (name) DO NOTHING;

-- 2. A loop, ON CONFLICT per row
DO $$ BEGIN
    FOR i IN 1..100000 LOOP
        INSERT INTO shop.tags (name) VALUES ('lab-' || i) ON CONFLICT (name) DO NOTHING;
    END LOOP;
END $$;

-- 3. A loop, an EXCEPTION block per row
DO $$ BEGIN
    FOR i IN 1..100000 LOOP
        BEGIN
            INSERT INTO shop.tags (name) VALUES ('lab-' || i);
        EXCEPTION WHEN unique_violation THEN NULL;
        END;
    END LOOP;
END $$;
```

The transaction IDs used were counted by comparing `pg_current_xact_id()` before and after.

| | No duplicates | 50,000 duplicates | Transaction IDs used |
|---|---:|---:|---:|
| One statement with `ON CONFLICT` | 1.41 s | 0.89 s | 1 |
| Loop with `ON CONFLICT` | 1.98 s | 1.47 s | 1 |
| Loop with `EXCEPTION` | 1.94 s | 1.73 s | **100,001** |

- **Time isn't the main cost.** With no errors, the `EXCEPTION` loop ran as fast as the plain loop. With 50,000 errors to catch and roll back, it was 18 % slower. The loop itself costs more than the block: one set-based statement beat both loops.
- **Transaction IDs are.** Every subtransaction that wrote used one, so the loop burned 100,000 IDs for one logical change. IDs are a finite resource: VACUUM has to "freeze" old ones before the counter wraps around (Lesson 11.6), and a job that burns them 100,000 times faster brings that work forward.
- **Many subtransactions in one transaction hurt other sessions.** Each backend remembers up to 64 subtransaction IDs in shared memory. Beyond that, other sessions that check row visibility must look them up in `pg_subtrans` instead. On this lab machine, with one reader, that made no measurable difference. Under heavy concurrency it's a known cause of sudden slowdowns, and the reason "a loop of `EXCEPTION` blocks over thousands of rows" is on every PostgreSQL performance checklist.

And one rule from Lesson 8.2: a procedure can't `COMMIT` inside a block that has an `EXCEPTION` section (`cannot commit while a subtransaction is active`).

The rule: an `EXCEPTION` block around **one** statement that can fail in a way you can't check beforehand is fine; that's what migration 016 would have done for the `INSERT` if `ON CONFLICT` didn't exist. Around every row of a loop, it's a sign the work should be one set-based statement: `ON CONFLICT` for duplicates, a `WHERE` that filters invalid rows (exercise Q4).

---

## 9. `ASSERT`

`ASSERT condition, message` raises `assert_failure` (`P0004`) when the condition is false **or `NULL`**:

```sql
DO $$
DECLARE
    v_total      numeric := 49.95;
    v_discounted numeric := 52.00;
BEGIN
    ASSERT v_discounted <= v_total,
           format('discounted total %s exceeds total %s', v_discounted, v_total);
    RAISE NOTICE 'after the assert';
END $$;

DO $$ DECLARE v numeric; BEGIN ASSERT v > 0; END $$;
```

```
ERROR:  P0004: discounted total 52.00 exceeds total 49.95
CONTEXT:  PL/pgSQL function inline_code_block line 4 at ASSERT

ERROR:  P0004: assertion failed
CONTEXT:  PL/pgSQL function inline_code_block line 1 at ASSERT
```

An assertion states something that's true if **your code** is right: a discount never raises a price, a loop never runs more than the number of rows. It isn't for checking input, because any session can switch assertions off:

```sql
SET plpgsql.check_asserts = off;
DO $$
DECLARE v_total numeric := 49.95; v_discounted numeric := 52.00;
BEGIN
    ASSERT v_discounted <= v_total, 'never checked';
    RAISE NOTICE 'after the assert (asserts off)';
END $$;
```

```
NOTICE:  after the assert (asserts off)
```

(`SHOW plpgsql.check_asserts` fails with `unrecognized configuration parameter` until the session has run some PL/pgSQL: the setting belongs to the PL/pgSQL library, which loads on first use.)

| Check | Tool | Code |
|---|---|---|
| Input from the caller is bad | `IF … THEN RAISE EXCEPTION … USING ERRCODE` | `22023`, your own `SN…` |
| A rule on stored data | A constraint (Lesson 3.3) or trigger (Lesson 8.3) | `235xx` |
| Your own code broke its logic | `ASSERT` | `P0004` |

---

## 10. Errors and the caller's transaction

An error that leaves a function aborts the statement that called it, and with it the caller's whole transaction, exactly like section 1's `23505`:

```sql
BEGIN;
UPDATE shop.customers SET full_name = 'Nadia I.' WHERE id = 3;
SELECT * FROM shop.process_payment_result(404, 10.00, 'captured', 'evt_x');   -- SN001
SELECT 1;
ROLLBACK;
```

```
UPDATE 1
ERROR:  SN001: Order 404 does not exist
ERROR:  25P02: current transaction is aborted, commands ignored until end of transaction block
ROLLBACK
```

The first `UPDATE` is lost too. That's why the webhook handler runs the function **alone in its transaction** and `ROLLBACK`s on any error (section 2.4). If a caller really must continue after a failed call, it wraps the call in a `SAVEPOINT` (Lesson 7.1), which is what an `EXCEPTION` block does inside PL/pgSQL.

The same holds for triggers: Lesson 8.3's exercise Q2 raised `check_violation` from a trigger, and the `UPDATE` that fired it failed with that code, as if a constraint had refused it.

---

## 11. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Recording webhooks with a plain `INSERT` | A redelivery books the payment twice (99.90 for a 49.95 order) | Unique `provider_ref` and an idempotent function |
| Checking the order's status before checking for a redelivery | Every redelivery gets "not pending" (`409`), the provider retries | Look up the event first, under the order lock |
| No `FOR UPDATE` on the order | Two simultaneous deliveries both pass the checks | Lock the row before checking |
| `RAISE EXCEPTION` without `ERRCODE` | Everything is `P0001`; the API matches English text | Your own code class (`SN…`) or a standard code |
| A lowercase or 4-character code | `unrecognized exception condition "sn001"` | Five digits or uppercase letters |
| Branching on `err.message` in the app | Breaks when the wording or `lc_messages` changes | Branch on `err.code` |
| `WHEN OTHERS THEN RETURN 0` (or `NULL`, `false`) | Typos, deadlocks and outages become wrong answers | Catch named conditions; for `OTHERS`, log and `RAISE;` |
| `RAISE EXCEPTION '%', SQLERRM` to re-raise | `23505` becomes `P0001`, detail and constraint lost | Bare `RAISE;`, or `USING ERRCODE = SQLSTATE` |
| Catching `check_violation` for one constraint | Other constraints' failures handled as if they were it | Check `CONSTRAINT_NAME`, re-raise the rest |
| Trusting a variable set inside the failed block | Counts rows that were rolled back | Re-read the database after the handler |
| An `EXCEPTION` block per row of a loop | 100,001 transaction IDs for one job | One statement: `ON CONFLICT`, a `WHERE` |
| `ASSERT` for input validation | Skipped when `plpgsql.check_asserts = off` | `IF … RAISE EXCEPTION` |
| Calling an error-raising function mid-transaction | Earlier writes lost with the transaction (`25P02`) | Its own transaction, or a `SAVEPOINT` |

---

## 12. Exercises

Use `BEGIN … ROLLBACK` around anything that writes.

**Q1.** Without running them, predict the result (outcome or SQLSTATE) of each call, made one after the other in a single transaction. Then check.
```sql
SELECT * FROM shop.process_payment_result(11, 65.00, 'failed',   'evt_q1_a');
SELECT * FROM shop.process_payment_result(11, 65.00, 'failed',   'evt_q1_a');
SELECT * FROM shop.process_payment_result(11, 65.00, 'captured', 'evt_q1_b');
SELECT * FROM shop.process_payment_result(11, 65,    'failed',   'evt_q1_a');
```

**Q2.** Write `shop.safe_add_tag(p_name text) RETURNS text` that returns `'created'`, `'already_exists'` or `'invalid_format'`. Use `ON CONFLICT` for duplicates and an `EXCEPTION` handler only for `tags_name_format_chk`; any other error must still reach the caller. Test it with `'eco'`, `'Bad Tag!'`, `'brand-new'` (twice).

**Q3.** Write `shop.reserve_stock(p_sku text, p_qty int) RETURNS int` (the stock left) for the checkout. Raise `22023` for a quantity that isn't positive, `SN005` for an unknown SKU, and `SN006` with a `DETAIL` like `Requested 1, in stock 0.` when there isn't enough. Do it with **one** `UPDATE … WHERE stock >= p_qty`, not a `SELECT` then an `UPDATE`. Test with the mug, the Glass Storage Jar, and `'KIT-NOPE'`.

**Q4.** A supplier sends tags to import; some are invalid: `'eco'`, `'kids'`, `'Bad Tag!'`, `'summer-2027'`, `NULL`, `'kids'`. Without any `EXCEPTION` block, list the rejected names, then insert the valid new ones in one statement.

**Q5.** In section 5.1, why does the `NOTICE` say `v_steps = 2` when only one tag survived from before the block? What would go wrong if the function returned `v_steps` as "tags created"?

**Q6.** An API developer writes `if (err.message.includes('does not exist')) return 404`. Give two ways this breaks.

**Q7.** Migration 016 refuses a `NULL` provider reference. A cash-on-delivery order has no provider. How should ShopNest record its payment, and why must it not go through `process_payment_result`?

**Q8.** Your colleague replaces step 5's `ON CONFLICT` with a plain `INSERT` inside `BEGIN … EXCEPTION WHEN unique_violation THEN RAISE EXCEPTION … USING ERRCODE = 'SN004'; END;`. Is it still correct? What does it cost per call, and what changes if `payments` gets a second unique index one day?

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.**

```
       outcome        | payment_id |             detail_msg
----------------------+------------+------------------------------------
 failed_and_restocked |          1 | Order cancelled and stock restored

      outcome      | payment_id |                     detail_msg
-------------------+------------+----------------------------------------------------
 duplicate_ignored |          1 | Event evt_q1_a was already recorded as payment 1

ERROR:  SN002: Order 11 cannot be processed (current status: cancelled)
```

The fourth call doesn't run: the third aborted the transaction (`ERROR: 25P02: current transaction is aborted`). Run it again after a `ROLLBACK` and the first call, and it's `duplicate_ignored`: `65` and `65.00` are equal as `numeric`. The redelivery of the failure is ignored even though the order is now cancelled (section 4.1), while a new event for the cancelled order gets `SN002`: a customer whose payment failed must start a new checkout.

**A2.**

```sql
BEGIN;

CREATE FUNCTION shop.safe_add_tag(p_name text) RETURNS text LANGUAGE plpgsql AS $$
DECLARE
    v_constraint text;
BEGIN
    INSERT INTO shop.tags (name) VALUES (p_name)
    ON CONFLICT (name) DO NOTHING;

    IF FOUND THEN
        RETURN 'created';
    END IF;
    RETURN 'already_exists';
EXCEPTION
    WHEN check_violation THEN
        GET STACKED DIAGNOSTICS v_constraint = CONSTRAINT_NAME;
        IF v_constraint = 'tags_name_format_chk' THEN
            RETURN 'invalid_format';
        END IF;
        RAISE;
END;
$$;

SELECT n AS name, shop.safe_add_tag(n) AS result
FROM   unnest(ARRAY['eco', 'Bad Tag!', 'brand-new', 'brand-new']) AS n;
ROLLBACK;
```

```
   name    |     result
-----------+----------------
 eco       | already_exists
 Bad Tag!  | invalid_format
 brand-new | created
 brand-new | already_exists
```

`FOUND` is true after an `INSERT` that inserted a row, false after `DO NOTHING`. A `NULL` name raises `not_null_violation`, which no handler matches, so the caller gets it.

**A3.**

```sql
BEGIN;

CREATE FUNCTION shop.reserve_stock(p_sku text, p_qty int) RETURNS int LANGUAGE plpgsql AS $$
DECLARE
    v_left  int;
    v_stock int;
BEGIN
    IF p_qty IS NULL OR p_qty <= 0 THEN
        RAISE EXCEPTION 'Quantity must be positive, got %', p_qty
            USING ERRCODE = 'invalid_parameter_value';
    END IF;

    UPDATE shop.products
    SET    stock = stock - p_qty
    WHERE  sku = p_sku AND stock >= p_qty
    RETURNING stock INTO v_left;

    IF FOUND THEN
        RETURN v_left;
    END IF;

    -- Nothing updated: find out why, to raise the right error
    SELECT stock INTO v_stock FROM shop.products WHERE sku = p_sku;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'Product % does not exist', p_sku USING ERRCODE = 'SN005';
    END IF;
    RAISE EXCEPTION 'Not enough stock for %', p_sku
        USING ERRCODE = 'SN006',
              DETAIL  = format('Requested %s, in stock %s.', p_qty, v_stock);
END;
$$;

SELECT shop.reserve_stock('KIT-MUG-350', 2) AS mugs_left;
SAVEPOINT s;
SELECT shop.reserve_stock('KIT-JAR-GLS', 1);
ROLLBACK TO s;
SELECT shop.reserve_stock('KIT-NOPE', 1);
ROLLBACK TO s;
SELECT shop.reserve_stock('KIT-MUG-350', 0);
ROLLBACK;
```

```
 mugs_left
-----------
       118

ERROR:  Not enough stock for KIT-JAR-GLS
DETAIL:  Requested 1, in stock 0.

ERROR:  Product KIT-NOPE does not exist

ERROR:  Quantity must be positive, got 0
```

The `UPDATE … WHERE stock >= p_qty` checks and reserves in one step, under the row lock, so two checkouts can't both take the last item (Lesson 7.1). The second `SELECT` only runs when nothing was reserved, to choose the error. Its `v_stock` can be a moment out of date; it's only used in the message.

**A4.**

```sql
BEGIN;
CREATE TEMP TABLE tag_import (name text);
INSERT INTO tag_import VALUES ('eco'), ('kids'), ('Bad Tag!'), ('summer-2027'), (NULL), ('kids');

SELECT name AS rejected
FROM   tag_import
WHERE  name IS NULL OR name !~ '^[a-z0-9]+(-[a-z0-9]+)*$';

INSERT INTO shop.tags (name)
SELECT DISTINCT name
FROM   tag_import
WHERE  name ~ '^[a-z0-9]+(-[a-z0-9]+)*$'
ON CONFLICT (name) DO NOTHING
RETURNING name;
ROLLBACK;
```

```
 rejected
----------
 Bad Tag!

(2 rows)

    name
-------------
 kids
 summer-2027
```

The second rejected row is the `NULL`. The `WHERE` repeats the `CHECK` constraint's regular expression, so invalid rows never reach the table; `DISTINCT` keeps the two `'kids'` from conflicting with each other (Lesson 7.2); `ON CONFLICT` skips `'eco'`. One statement, one transaction ID, and a list of rejects to send back to the supplier.

**A5.** The block's rollback undoes the database changes made inside the block, not PL/pgSQL variables. `v_steps` counted `before-block` (1) and then `inside-block` (2); the insert of `inside-block` was rolled back, the increment wasn't. Returned as "tags created", it would report 2 tags of which only one exists (and it never counted `after-block`, so the real number is also 2, by accident). Count only after statements whose effects stay, for example with `GET DIAGNOSTICS … ROW_COUNT` after the block, or re-read the table.

**A6.**
1. Other errors contain the same words: Lesson 8.1's functions, PostgreSQL's own `relation "shop.x" does not exist` (`42P01`, a deployment bug that should be a `500`) and `function … does not exist` (`42883`) would all become `404`.
2. The words change: someone rewrites the message ("No such order: 404"), or the server runs with another `lc_messages` and PostgreSQL's own messages come in another language. `SN001` stays `SN001`.

**A7.** With a plain `INSERT INTO shop.payments (order_id, amount, status) VALUES (…, 'captured')` (with `provider_ref` `NULL`), in the same transaction that marks the order paid, done by the code path that handles cash on delivery. The partial unique index allows any number of `NULL` references. It must not go through the webhook function, because that function's whole safety is recognizing repeats by their reference; without one, a double-clicked "mark as paid" button would record two payments. The cash path needs its own guard (for example, `UPDATE shop.orders SET status = 'paid' WHERE id = … AND status = 'pending'` and checking that one row changed before inserting the payment).

**A8.** It's still correct: a concurrent insert of the same reference makes the plain `INSERT` wait, then fail with `23505`, and the handler raises `SN004`. But every call, including the 99.9 % that never conflict, now runs a subtransaction and uses an extra transaction ID (section 8), for no gain. And the handler catches **every** `unique_violation` in the block: if `payments` later gets, say, a unique index on `(order_id) WHERE status = 'captured'`, its violation would be reported as "provider reference was just recorded", sending whoever investigates in the wrong direction. If you keep the handler, check `CONSTRAINT_NAME = 'payments_provider_ref_uidx'` and `RAISE;` everything else (section 6).

</details>

---

## Summary

- A webhook arrives **at least once**. A plain `INSERT` booked a redelivered payment twice (99.90 for 49.95); a unique index alone turned the redelivery into a raw `23505` and an aborted transaction.
- **`RAISE`** levels below `EXCEPTION` report and continue. **`RAISE EXCEPTION … USING ERRCODE, DETAIL, HINT`** gives the application fields it can act on. Without `ERRCODE` everything is `P0001`. ShopNest's own errors use the class **`SN`** (five digits or uppercase letters), and the API branches on `err.code`, never on the message.
- **Migration 016**: `payments_provider_ref_uidx` and **`shop.process_payment_result()`**. It locks the order, recognizes a redelivered event **before** checking the order's status (`duplicate_ignored`, same `payment_id`), refuses the other cases with `SN001`–`SN004`, `22023` and `22004`, and uses `ON CONFLICT` for the race on the reference. Two simultaneous deliveries: the second waited for the first and answered `duplicate_ignored`.
- **`BEGIN … EXCEPTION`** runs in a hidden savepoint: an error undoes the block's writes, not its **variables**, and the outer transaction carries on. Only named conditions are caught; `WHEN OTHERS` catches everything but `query_canceled` and `assert_failure`.
- **`GET STACKED DIAGNOSTICS`** gives the constraint, table, column, detail and context. Check `CONSTRAINT_NAME` before treating an error as the one you expected, and re-raise the rest with bare **`RAISE;`**, which keeps the original code (`RAISE EXCEPTION '%', SQLERRM` turned `23505` into `P0001`).
- **`WHEN OTHERS THEN RETURN 0`** turned a typo into "every product out of stock". An `EXCEPTION` block per row cost about the same time but **100,001 transaction IDs instead of 1**; use set-based statements. **`ASSERT`** is for your own logic, since any session can turn it off.
- New in the schema: **migration 016** (`payments_provider_ref_uidx`, `shop.process_payment_result()`).

🎉 **You've finished Level 2 (Intermediate: Real-World SQL).** ShopNest now has JSONB attributes, image galleries, lookup-table statuses, non-overlapping flash sales, full-text search, a transactional checkout with payments, idempotent supplier syncs, reporting views, pricing functions, batched archiving, triggers and an audit log, and a payment webhook that handles every error on purpose.

**Next (Level 3: Advanced):** [Lesson 9.1: How Indexes Work & B-Tree](../../level_3/9_indexing/1_how_indexes_work_btree.md). ShopNest hits thousands of orders a minute and the orders page takes 8 seconds: how B-tree indexes work on disk, when PostgreSQL uses them, and when it ignores them.
