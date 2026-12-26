# Lesson 8.3: Triggers

> **Level:** Intermediate · **Time:** about 90 minutes · **Needs:** Lessons 6.1 (JSONB), 7.1 (transactions), 7.3 (views), 8.1 (PL/pgSQL functions)

## What you'll learn

1. Why ShopNest moves two rules into the database: **`updated_at`** that nobody has to remember, and an **audit log** that says who changed what, even when the change came from `psql`
2. The two parts of a PostgreSQL trigger: a **`RETURNS trigger` function** and a **`CREATE TRIGGER`** that attaches it, plus `NEW`, `OLD`, `TG_OP` and the other variables PostgreSQL fills in
3. **`BEFORE` vs `AFTER`**: the order they fire in, what their return value does (a missing `RETURN` is an **error**, a `RETURN NULL` silently gives **`INSERT 0 0`**), and why a failed `CHECK` never reaches the audit log
4. **`WHEN (OLD IS DISTINCT FROM NEW)`** to skip no-op updates, and why PostgreSQL refuses it on `products`, which has a generated column
5. **Migration 015**: `shop.audit_log`, `shop.set_updated_at()`, `shop.log_audit()`, and the actor passed in with **`SET LOCAL app.user_id`** (after the transaction it reads back as `''`, not `NULL`)
6. Answering "who dropped the mug price to $1.25?" with one query, and listing only the columns that changed
7. **Several triggers on one table** fire in name order: the same email normalizer bumped `updated_at` on a no-op update when it was called `zz_…`, and didn't when renamed
8. A trigger that keeps `orders.total_amount` in sync **lost $9.99 under two concurrent checkouts**; the version that adds and subtracts didn't
9. **`FOR EACH STATEMENT`**, **transition tables**, an append-only guard, and what triggers cost: 100,000 product updates took **3.6 s** without triggers and **8.9 s** with migration 015's
10. **`INSTEAD OF`** triggers that make a join view updatable, and the traps: recursion (782 levels deep, then `stack depth limit exceeded`), `TRUNCATE` skipping row triggers, and `DISABLE TRIGGER`

> 🔄 This lesson adds **migration 015** (section 0) and one table to the `TRUNCATE` line of `seeds/001_seed_core.sql`. Section 8 needs **two psql terminals**, A and B.

All timings were measured on PostgreSQL 18.7 in a Podman container on a 12-core machine. Your numbers will differ; the ratios between them are what matter. Timestamps and audit `id`s in the outputs will differ too.

---

## 0. Setup: migration 015

Create `migrations/015_triggers_and_audit_log.sql`:

```sql
-- migrations/015_triggers_and_audit_log.sql
-- 1. Audit log table
CREATE TABLE shop.audit_log (
    id         bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    table_name text        NOT NULL,
    record_id  bigint,
    action     text        NOT NULL CONSTRAINT audit_log_action_chk
                           CHECK (action IN ('INSERT', 'UPDATE', 'DELETE')),
    changed_by text        NOT NULL,
    old_data   jsonb,
    new_data   jsonb,
    changed_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX audit_log_table_record_idx
    ON shop.audit_log (table_name, record_id, changed_at DESC);

-- 2. Reusable trigger function: auto-bump updated_at on real changes.
--    Trigger arguments (TG_ARGV) name generated columns to leave out of the
--    no-op check: in a BEFORE trigger they are still NULL in NEW (section 2.1).
CREATE OR REPLACE FUNCTION shop.set_updated_at()
RETURNS trigger
LANGUAGE plpgsql
AS $$
DECLARE
    v_ignore text[] := coalesce(TG_ARGV, '{}');   -- TG_ARGV is NULL when there are no arguments
BEGIN
    IF to_jsonb(NEW) - v_ignore IS DISTINCT FROM to_jsonb(OLD) - v_ignore THEN
        NEW.updated_at := now();
    END IF;
    RETURN NEW;
END;
$$;

-- 3. Reusable trigger function: record INSERT/UPDATE/DELETE in shop.audit_log
CREATE OR REPLACE FUNCTION shop.log_audit()
RETURNS trigger
LANGUAGE plpgsql
AS $$
DECLARE
    v_actor text;
BEGIN
    -- Prefer app-supplied user (via SET LOCAL app.user_id = '...'), fall back to DB role
    v_actor := coalesce(
        nullif(current_setting('app.user_id', true), ''),
        current_user
    );

    IF TG_OP = 'INSERT' THEN
        INSERT INTO shop.audit_log (table_name, record_id, action, changed_by, new_data)
        VALUES (TG_TABLE_NAME, NEW.id, TG_OP, v_actor, to_jsonb(NEW));
    ELSIF TG_OP = 'UPDATE' THEN
        IF OLD IS NOT DISTINCT FROM NEW THEN
            RETURN NULL;
        END IF;
        INSERT INTO shop.audit_log (table_name, record_id, action, changed_by, old_data, new_data)
        VALUES (TG_TABLE_NAME, NEW.id, TG_OP, v_actor, to_jsonb(OLD), to_jsonb(NEW));
    ELSIF TG_OP = 'DELETE' THEN
        INSERT INTO shop.audit_log (table_name, record_id, action, changed_by, old_data)
        VALUES (TG_TABLE_NAME, OLD.id, TG_OP, v_actor, to_jsonb(OLD));
    END IF;

    RETURN NULL;   -- return value is ignored for AFTER triggers
END;
$$;

-- 4. Attach updated_at triggers (BEFORE UPDATE, skipping no-op updates)
--    products has a generated column (search_vec, Lesson 6.5), so it can't use
--    WHEN (OLD IS DISTINCT FROM NEW); the function does the check instead (section 2.1).
CREATE TRIGGER products_set_updated_at_trg
    BEFORE UPDATE ON shop.products
    FOR EACH ROW
    EXECUTE FUNCTION shop.set_updated_at('search_vec');

CREATE TRIGGER orders_set_updated_at_trg
    BEFORE UPDATE ON shop.orders
    FOR EACH ROW
    WHEN (OLD IS DISTINCT FROM NEW)
    EXECUTE FUNCTION shop.set_updated_at();

CREATE TRIGGER customers_set_updated_at_trg
    BEFORE UPDATE ON shop.customers
    FOR EACH ROW
    WHEN (OLD IS DISTINCT FROM NEW)
    EXECUTE FUNCTION shop.set_updated_at();

-- 5. Attach audit log triggers (AFTER INSERT/UPDATE/DELETE)
CREATE TRIGGER products_audit_trg
    AFTER INSERT OR UPDATE OR DELETE ON shop.products
    FOR EACH ROW
    EXECUTE FUNCTION shop.log_audit();

CREATE TRIGGER orders_audit_trg
    AFTER INSERT OR UPDATE OR DELETE ON shop.orders
    FOR EACH ROW
    EXECUTE FUNCTION shop.log_audit();
```

Sections 2 to 6 go through it. Apply it in a transaction:

```bash
psql -h localhost -U shopnest_app -d shopnest_dev \
     -v ON_ERROR_STOP=1 -1 -f migrations/015_triggers_and_audit_log.sql
```

```
CREATE TABLE
CREATE INDEX
CREATE FUNCTION
CREATE FUNCTION
CREATE TRIGGER
CREATE TRIGGER
CREATE TRIGGER
CREATE TRIGGER
CREATE TRIGGER
```

`reset.sh` must empty the new table too, or every reset would pile more audit rows on top of the old ones. Add it at the front of the `TRUNCATE` in `seeds/001_seed_core.sql`:

```sql
TRUNCATE shop.audit_log, shop.archived_orders, shop.payments, shop.flash_sales, shop.order_items, shop.product_tags, shop.tags, shop.orders,
         shop.products, shop.customers, shop.categories RESTART IDENTITY;
```

Then reset and count:

```bash
./seeds/reset.sh
```

```sql
SELECT table_name, action, changed_by, count(*)
FROM   shop.audit_log
GROUP  BY 1, 2, 3
ORDER  BY 1, 2;
```

```
 table_name | action |  changed_by  | count
------------+--------+--------------+-------
 orders     | INSERT | shopnest_app |    12
 products   | INSERT | shopnest_app |    18
 products   | UPDATE | shopnest_app |    27
(3 rows)
```

The audit log isn't empty after a reset. The triggers are now part of the tables, so the seed files' own writes are recorded: 18 products and 12 orders inserted, then 27 product updates from the attribute and image seeds (Lessons 6.1 and 6.2). From now on a fresh reset leaves **57 audit rows**, and new ones start at `id` 58.

> 💡 `TRUNCATE` itself wrote nothing to the log, although it emptied both audited tables. Section 11.2 explains why.

---

## 1. The ShopNest problem

Two incidents last week.

**`updated_at` lies.** The catalog sync sends the search service every product whose `updated_at` changed since the last run. Lesson 2.3 set `updated_at` by hand in every `UPDATE`, and not every script does. This is what a forgetful script did before migration 015:

```sql
SELECT sku, price, updated_at FROM shop.products WHERE sku = 'KIT-MUG-350';
UPDATE shop.products SET price = 1.25 WHERE sku = 'KIT-MUG-350';
SELECT sku, price, updated_at FROM shop.products WHERE sku = 'KIT-MUG-350';
```

```
     sku     | price |          updated_at
-------------+-------+-------------------------------
 KIT-MUG-350 | 12.50 | 2026-12-26 08:01:01.063702+00
(1 row)

UPDATE 1
     sku     | price |          updated_at
-------------+-------+-------------------------------
 KIT-MUG-350 |  1.25 | 2026-12-26 08:01:01.063702+00
(1 row)
```

The price changed and `updated_at` didn't. The sync skipped the mug, and the search service kept showing $12.50.

**Nobody knows who did it.** For two hours the Ceramic Mug sold at $1.25. Was it the admin UI, the supplier price feed, or someone in `psql`? The database had no record of the old price, the person or the time. The `orders` table has the same gap: when support asks why order 7 went from `paid` back to `pending`, nobody can say.

Asking every developer and every script to remember `updated_at = now()` and an `INSERT INTO audit_log` will fail again. A **trigger** is a function PostgreSQL runs on every `INSERT`, `UPDATE` or `DELETE` of a table, no matter which program sent it. Put both rules there and nobody can forget them.

---

## 2. How a trigger works

A PostgreSQL trigger has two parts.

**1. A trigger function.** It's declared `RETURNS trigger`, takes no parameters, and gets its input from variables PostgreSQL fills in before each call:

| Variable | Contains |
|---|---|
| `NEW` | The new row: set for `INSERT` and `UPDATE`, `NULL` for `DELETE` and in statement-level triggers |
| `OLD` | The old row: set for `UPDATE` and `DELETE`, `NULL` for `INSERT` |
| `TG_OP` | `'INSERT'`, `'UPDATE'`, `'DELETE'` or `'TRUNCATE'` |
| `TG_WHEN` | `'BEFORE'`, `'AFTER'` or `'INSTEAD OF'` |
| `TG_LEVEL` | `'ROW'` or `'STATEMENT'` |
| `TG_NAME` | The trigger's name |
| `TG_TABLE_NAME`, `TG_TABLE_SCHEMA` | The table that fired it |
| `TG_ARGV` | The arguments given in `CREATE TRIGGER` (as `text[]`) |

**2. A `CREATE TRIGGER`** that attaches the function to a table, and says when to call it:

```sql
CREATE TRIGGER orders_set_updated_at_trg
    BEFORE UPDATE ON shop.orders        -- timing and event(s)
    FOR EACH ROW                        -- once per row (or FOR EACH STATEMENT)
    WHEN (OLD IS DISTINCT FROM NEW)     -- optional filter
    EXECUTE FUNCTION shop.set_updated_at();
```

Because the two parts are separate, one `shop.set_updated_at()` serves `products`, `orders` and `customers`, and one `shop.log_audit()` serves `products` and `orders`. `TG_TABLE_NAME` tells the function which table called it.

`\d` lists a table's triggers at the end:

```
\d shop.orders
```

```
...
Triggers:
    orders_audit_trg AFTER INSERT OR DELETE OR UPDATE ON orders FOR EACH ROW EXECUTE FUNCTION log_audit()
    orders_set_updated_at_trg BEFORE UPDATE ON orders FOR EACH ROW WHEN (old.* IS DISTINCT FROM new.*) EXECUTE FUNCTION set_updated_at()
```

**`WHEN`** is checked before the function is called. `OLD IS DISTINCT FROM NEW` compares the whole rows, column by column, treating two `NULL`s as equal. An `UPDATE` that changes nothing (`SET status = status`) fails the test, the function isn't called, and `updated_at` keeps its value. The `UPDATE` still counts the row (`UPDATE 1`): the trigger only decides whether `updated_at` moves.

### 2.1 Tables with a generated column

Try the same `WHEN` on `products`:

```sql
CREATE TRIGGER products_set_updated_at_trg2
    BEFORE UPDATE ON shop.products
    FOR EACH ROW
    WHEN (OLD IS DISTINCT FROM NEW)
    EXECUTE FUNCTION shop.set_updated_at();
```

```
ERROR:  BEFORE trigger's WHEN condition cannot reference NEW generated columns
LINE 4:     WHEN (OLD IS DISTINCT FROM NEW)
                                       ^
DETAIL:  A whole-row reference is used and the table contains generated columns.
```

`products` has the generated `search_vec` column from Lesson 6.5. PostgreSQL computes generated columns **after** the `BEFORE` triggers, so in a `BEFORE` trigger `NEW.search_vec` isn't computed yet. A whole-row comparison would always find a difference, so PostgreSQL refuses the `WHEN` rather than let it misbehave.

That's why `shop.set_updated_at()` also checks inside the function, comparing the rows as JSONB **without** the columns named in the trigger's arguments:

```sql
DECLARE
    v_ignore text[] := coalesce(TG_ARGV, '{}');
BEGIN
    IF to_jsonb(NEW) - v_ignore IS DISTINCT FROM to_jsonb(OLD) - v_ignore THEN
        NEW.updated_at := now();
    END IF;
    RETURN NEW;
```

The `products` trigger passes the generated column's name, `EXECUTE FUNCTION shop.set_updated_at('search_vec')`. `jsonb - text[]` removes those keys from both sides before comparing. On `orders` and `customers`, which have no generated columns, `WHEN` filters first and the check inside the function agrees with it. If you add a generated column to one of those tables later, PostgreSQL doesn't stop you: it checks the `WHEN` only when the trigger is **created**. The trap shows up later. Adding a generated `status_label` to `orders` worked, but restoring a `pg_dump` of that database (Lesson 14.1) creates the table first and the trigger after it, and the restore failed:

```
ERROR:  BEFORE trigger's WHEN condition cannot reference NEW generated columns
```

So when you add a generated column to a table, switch its `updated_at` trigger to the argument form in the same migration.

The `AFTER` trigger, `shop.log_audit()`, can compare `OLD IS NOT DISTINCT FROM NEW` directly: by the time it runs, `search_vec` has been computed.

---

## 3. `BEFORE` vs `AFTER`

| | `BEFORE` | `AFTER` |
|---|---|---|
| Runs | Before the row is written, before constraints are checked | After the row is written and every constraint passed |
| Can change the row | Yes: assign to `NEW.col` and `RETURN NEW` | No, the row is already written |
| `RETURN NULL` | **Skips this row**, silently | Ignored |
| Use it for | Filling in columns (`updated_at`), normalizing input, checks a `CHECK` can't express | Audit logs, writing to other tables, `NOTIFY` (Lesson 16.4) |

### 3.1 The order things happen in

A tracing trigger shows it. Run this; everything ends in `ROLLBACK`:

```sql
BEGIN;

CREATE FUNCTION shop.trace_trigger() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE NOTICE '% % % (%): price % -> %', TG_WHEN, TG_OP, TG_NAME, TG_LEVEL,
        OLD.price, NEW.price;
    IF TG_WHEN = 'BEFORE' THEN RETURN NEW; END IF;
    RETURN NULL;
END;
$$;

CREATE TRIGGER zz_trace_before BEFORE UPDATE ON shop.products
    FOR EACH ROW EXECUTE FUNCTION shop.trace_trigger();
CREATE TRIGGER aa_trace_before BEFORE UPDATE ON shop.products
    FOR EACH ROW EXECUTE FUNCTION shop.trace_trigger();
CREATE TRIGGER trace_after AFTER UPDATE ON shop.products
    FOR EACH ROW EXECUTE FUNCTION shop.trace_trigger();

UPDATE shop.products SET price = 13.00 WHERE sku = 'KIT-MUG-350';
```

```
NOTICE:  BEFORE UPDATE aa_trace_before (ROW): price 12.50 -> 13.00
NOTICE:  BEFORE UPDATE zz_trace_before (ROW): price 12.50 -> 13.00
NOTICE:  AFTER UPDATE trace_after (ROW): price 12.50 -> 13.00
UPDATE 1
```

`BEFORE` triggers fire first, in **name order** (`aa_…` before `zz_…`; migration 015's `products_set_updated_at_trg` ran between them, silently). Then the row is written, then the `AFTER` triggers run. Now an update that breaks `CHECK (price >= 0)`:

```sql
SAVEPOINT s;
UPDATE shop.products SET price = -1 WHERE sku = 'KIT-MUG-350';
```

```
NOTICE:  BEFORE UPDATE aa_trace_before (ROW): price 13.00 -> -1.00
NOTICE:  BEFORE UPDATE zz_trace_before (ROW): price 13.00 -> -1.00
ERROR:  new row for relation "products" violates check constraint "products_price_chk"
DETAIL:  Failing row contains (1, 1, KIT-MUG-350, Ceramic Mug, Handmade stoneware, 350ml, -1.00, 120, 400, t, 2026-12-26 08:01:59.734989+00, 2026-12-26 08:02:49.744569+00, null, {"colors": ["white", "sage", "charcoal"], "material": "ceramic",..., {mug-front.jpg,mug-side.jpg,mug-colors.jpg}, '350':9C '350ml':5B 'ceram':1A 'handmad':3B 'kit':7C 'kit-mug':6...).
```

```sql
ROLLBACK TO s;
SELECT count(*) FROM shop.audit_log WHERE new_data->>'price' = '-1.00';
ROLLBACK;
```

```
 count
-------
     0
```

The `BEFORE` triggers ran (the failing row even shows a fresh `updated_at`: `set_updated_at` had already done its work). Then the `CHECK` failed and the `AFTER` triggers never ran.

That's why the audit log is an `AFTER` trigger. A `BEFORE` trigger sees a row that may still be rejected by a constraint, or changed by a later `BEFORE` trigger. An `AFTER` trigger sees the row exactly as it was stored. (A `BEFORE` trigger's audit row wouldn't survive the error either, since it's in the same statement. But it would record the values *before* other triggers changed them.)

### 3.2 What a `BEFORE` trigger returns

A `BEFORE` row trigger's return value is the row PostgreSQL writes. Here's an email normalizer for `customers`, first with the `RETURN` forgotten:

```sql
BEGIN;

CREATE FUNCTION shop.normalize_customer_email() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.email := lower(trim(NEW.email));
END;
$$;

CREATE TRIGGER customers_normalize_email_trg
    BEFORE INSERT OR UPDATE OF email ON shop.customers
    FOR EACH ROW EXECUTE FUNCTION shop.normalize_customer_email();

SAVEPOINT s;
INSERT INTO shop.customers (email, full_name) VALUES ('  Farhana.Akter@Mail.COM ', 'Farhana Akter');
```

```
ERROR:  control reached end of trigger procedure without RETURN
CONTEXT:  PL/pgSQL function normalize_customer_email()
```

A forgotten `RETURN` is an error, so you'll notice it. The dangerous one is `RETURN NULL`, which many people write out of habit from `AFTER` triggers:

```sql
ROLLBACK TO s;

CREATE OR REPLACE FUNCTION shop.normalize_customer_email() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.email := lower(trim(NEW.email));
    RETURN NULL;
END;
$$;

INSERT INTO shop.customers (email, full_name) VALUES ('  Farhana.Akter@Mail.COM ', 'Farhana Akter')
RETURNING id, email;
```

```
 id | email
----+-------
(0 rows)

INSERT 0 0
```

No error, no row. `RETURN NULL` from a `BEFORE` row trigger means "skip this row", and the rest of the statement carries on. An app that doesn't check the row count thinks the customer was created. With `RETURN NEW`:

```sql
CREATE OR REPLACE FUNCTION shop.normalize_customer_email() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.email := lower(trim(NEW.email));
    RETURN NEW;
END;
$$;

INSERT INTO shop.customers (email, full_name) VALUES ('  Farhana.Akter@Mail.COM ', 'Farhana Akter')
RETURNING id, email;

ROLLBACK;
```

```
 id |         email
----+------------------------
 15 | farhana.akter@mail.com
(1 row)

INSERT 0 1
```

The row is stored with the trigger's changes, and `RETURNING` shows them. (The `id` is 15, not 10: the failed and skipped inserts each took a value from the identity sequence, and sequences don't roll back. Lesson 3.1 covered why gaps are normal.)

The rules:

- `BEFORE INSERT` / `BEFORE UPDATE`: `RETURN NEW` (possibly changed). `RETURN NULL` only when you really mean to skip the row.
- `BEFORE DELETE`: `RETURN OLD` to let the delete happen; `NEW` is `NULL` there, so `RETURN NEW` would skip every delete.
- `AFTER`, and every statement-level trigger: the value is ignored; write `RETURN NULL`.

`UPDATE OF email` makes the trigger fire only when `email` is in the `UPDATE`'s `SET` list. It fires even if the value doesn't change, and doesn't fire for an `UPDATE` that leaves `email` out of the `SET` list.

---

## 4. Migration 015 at work

A no-op update, a price change, and a stock change two seconds later, all in one transaction, as the admin `sadia`:

```sql
BEGIN;
SET LOCAL app.user_id = 'admin:sadia';
SELECT now() AS tx_start;

-- 1. No-op: the price is already 12.50
UPDATE shop.products SET price = 12.50 WHERE sku = 'KIT-MUG-350'
RETURNING sku, price, updated_at;

-- 2. A real change
UPDATE shop.products SET price = 14.00 WHERE sku = 'KIT-MUG-350'
RETURNING sku, price, updated_at;

SELECT pg_sleep(2);

-- 3. Another real change
UPDATE shop.products SET stock = stock - 1 WHERE sku = 'KIT-MUG-350'
RETURNING sku, stock, updated_at, clock_timestamp();
```

```
           tx_start
-------------------------------
 2026-12-26 08:02:40.282158+00

     sku     | price |          updated_at
-------------+-------+-------------------------------
 KIT-MUG-350 | 12.50 | 2026-12-26 08:02:00.685677+00
UPDATE 1

     sku     | price |          updated_at
-------------+-------+-------------------------------
 KIT-MUG-350 | 14.00 | 2026-12-26 08:02:40.282158+00
UPDATE 1

     sku     | stock |          updated_at           |        clock_timestamp
-------------+-------+-------------------------------+-------------------------------
 KIT-MUG-350 |   119 | 2026-12-26 08:02:40.282158+00 | 2026-12-26 08:02:42.290045+00
UPDATE 1
```

```sql
SELECT id, record_id, action, changed_by,
       old_data->>'price' AS old_price, new_data->>'price' AS new_price,
       old_data->>'stock' AS old_stock, new_data->>'stock' AS new_stock
FROM   shop.audit_log
WHERE  changed_by = 'admin:sadia'
ORDER  BY id;

ROLLBACK;
```

```
 id | record_id | action | changed_by  | old_price | new_price | old_stock | new_stock
----+-----------+--------+-------------+-----------+-----------+-----------+-----------
 59 |         1 | UPDATE | admin:sadia | 12.50     | 14.00     | 120       | 120
 60 |         1 | UPDATE | admin:sadia | 14.00     | 14.00     | 120       | 119
(2 rows)
```

What happened:

- **The no-op** kept `updated_at` at its reset time (`08:02:00`) and wrote no audit row. `set_updated_at` found no difference outside `search_vec`, and `log_audit` returned early on `OLD IS NOT DISTINCT FROM NEW`.
- **Both real changes** got `updated_at` = `08:02:40.282158`, the transaction's start, even though the second ran two seconds later (`clock_timestamp()` shows the real time). `now()` is the start time of the **transaction** (Lesson 7.1). For a sync that asks "what changed since my last run?" that's what you want: everything one transaction changed shares one timestamp. If you need the time of each statement, use `statement_timestamp()` in the function.
- **The audit rows** carry the actor from `app.user_id`, and each row's `old_data` and `new_data` are complete JSONB copies of the row.
- **The `id`s start at 59**, not 58: an earlier transaction that was rolled back had used 58. Like any identity column, `audit_log.id` has gaps, so don't use it to count events.

---

## 5. Who made the change

ShopNest's API connects to PostgreSQL as one role for all users. `current_user` would say `shopnest_app` for every change, whether Sadia clicked a button or the supplier feed ran. So the application passes the real actor in a **custom setting**, and `log_audit()` reads it:

```sql
v_actor := coalesce(
    nullif(current_setting('app.user_id', true), ''),
    current_user
);
```

Any setting name with a dot in it (`app.user_id`, `myapp.tenant`) can be set by any role and holds a string. Each part of the expression is there for a reason:

```sql
\pset null '(null)'
SELECT current_setting('app.user_id', true) AS before_any_set;
SELECT current_setting('app.user_id');
```

```
 before_any_set
----------------
 (null)

ERROR:  unrecognized configuration parameter "app.user_id"
```

Without the second argument (`missing_ok => true`), reading a setting nobody has set is an error, and every `UPDATE` from a `psql` session would fail inside the trigger. With it, you get `NULL`.

```sql
BEGIN;
SET LOCAL app.user_id = 'admin:sadia';
SELECT current_setting('app.user_id', true) AS inside_tx;
COMMIT;
SELECT current_setting('app.user_id', true) AS after_commit;
```

```
  inside_tx
-------------
 admin:sadia

 after_commit
--------------

(1 row)
```

After the transaction the setting isn't `NULL` but an **empty string**: once a custom setting has existed in a session, resetting it leaves `''`. Without `nullif(…, '')`, the audit log would record a blank `changed_by` for every later change on that connection. With it, the empty string becomes `NULL` and `coalesce` falls back to `current_user`:

```sql
BEGIN;
UPDATE shop.orders SET status = 'shipped' WHERE id = 7;
SELECT record_id, action, changed_by, old_data->>'status' AS old_status, new_data->>'status' AS new_status
FROM   shop.audit_log WHERE table_name = 'orders' AND action = 'UPDATE';
ROLLBACK;
```

```
 record_id | action |  changed_by  | old_status | new_status
-----------+--------+--------------+------------+------------
         7 | UPDATE | shopnest_app | paid       | shipped
```

**Use `SET LOCAL`, never `SET`.** `SET LOCAL` lasts until the end of the transaction. Plain `SET` lasts for the whole connection:

```sql
SET app.user_id = 'admin:sadia';
BEGIN; SELECT current_setting('app.user_id', true) AS next_tx_same_connection; COMMIT;
```

```
 next_tx_same_connection
-------------------------
 admin:sadia
```

Behind a connection pool (Lesson 16.1), the next request to get this connection may belong to another user, and its changes would be logged as Sadia's. The application's pattern for every request that writes:

```sql
BEGIN;
SET LOCAL app.user_id = 'admin:sadia';   -- from the logged-in session, never from user input
-- ... the request's writes ...
COMMIT;
```

`SET LOCAL` outside a transaction block does nothing useful (PostgreSQL warns `SET LOCAL can only be used in transaction blocks`), so the `BEGIN` is required.

> ⚠️ `app.user_id` is a label, not a security check: any session can set it to anything. It records which person the application acted for. Who is allowed to write is decided by roles and privileges (Lesson 13.1), which also decide who may change the audit log itself.

---

## 6. Answering "who dropped the mug price?"

Replay last week's incident with the triggers in place. The supplier feed sets the bad price, Sadia fixes it and corrects the stock, and someone edits the description from `psql`:

```sql
BEGIN;
SET LOCAL app.user_id = 'sync:supplier-feed';
UPDATE shop.products SET price = 1.25 WHERE sku = 'KIT-MUG-350';
COMMIT;

BEGIN;
SET LOCAL app.user_id = 'admin:sadia';
UPDATE shop.products SET price = 12.50, stock = 118 WHERE sku = 'KIT-MUG-350';
COMMIT;

UPDATE shop.products SET description = 'Handmade stoneware, 350 ml' WHERE sku = 'KIT-MUG-350';
```

The product's history, oldest first:

```sql
SELECT a.id, a.action, a.changed_by, a.changed_at,
       a.old_data ->> 'price' AS old_price,
       a.new_data ->> 'price' AS new_price
FROM   shop.audit_log a
WHERE  a.table_name = 'products'
  AND  a.record_id = (SELECT id FROM shop.products WHERE sku = 'KIT-MUG-350')
ORDER  BY a.changed_at, a.id;
```

```
 id | action |     changed_by     |          changed_at           | old_price | new_price
----+--------+--------------------+-------------------------------+-----------+-----------
  1 | INSERT | shopnest_app       | 2026-12-26 08:07:14.247966+00 |           | 12.50
 31 | UPDATE | shopnest_app       | 2026-12-26 08:07:15.140026+00 | 12.50     | 12.50
 49 | UPDATE | shopnest_app       | 2026-12-26 08:07:15.373982+00 | 12.50     | 12.50
 58 | UPDATE | sync:supplier-feed | 2026-12-26 08:07:17.44665+00  | 12.50     | 1.25
 59 | UPDATE | admin:sadia        | 2026-12-26 08:07:17.456897+00 | 1.25      | 12.50
 60 | UPDATE | shopnest_app       | 2026-12-26 08:07:17.487654+00 | 12.50     | 12.50
(6 rows)
```

Row 58 answers the question: the supplier feed did it, and row 59 shows when it was fixed. `audit_log_table_record_idx` on `(table_name, record_id, changed_at DESC)` serves exactly this query.

Rows 31, 49 and 60 changed something other than the price. To see **which columns** each update changed, unpack `new_data` into key/value pairs with `jsonb_each` (Lesson 6.1) and keep the keys whose value differs from `old_data`:

```sql
SELECT a.id, a.changed_by, n.key AS column_name,
       a.old_data -> n.key AS old_value,
       n.value             AS new_value
FROM   shop.audit_log a
CROSS  JOIN LATERAL jsonb_each(a.new_data) AS n(key, value)
WHERE  a.table_name = 'products'
  AND  a.action = 'UPDATE'
  AND  a.record_id = 1
  AND  n.key NOT IN ('updated_at', 'search_vec')
  AND  a.old_data -> n.key IS DISTINCT FROM n.value
ORDER  BY a.id, n.key;
```

```
 id |     changed_by     | column_name |          old_value          |                                                   new_value
----+--------------------+-------------+-----------------------------+---------------------------------------------------------------------------------------------------------------
 31 | shopnest_app       | attributes  | {}                          | {"colors": ["white", "sage", "charcoal"], "material": "ceramic", "capacity_ml": 350, "dishwasher_safe": true}
 49 | shopnest_app       | image_paths | []                          | ["mug-front.jpg", "mug-side.jpg", "mug-colors.jpg"]
 58 | sync:supplier-feed | price       | 12.50                       | 1.25
 59 | admin:sadia        | price       | 1.25                        | 12.50
 59 | admin:sadia        | stock       | 120                         | 118
 60 | shopnest_app       | description | "Handmade stoneware, 350ml" | "Handmade stoneware, 350 ml"
(6 rows)
```

`updated_at` and `search_vec` are left out because they change whenever anything else does. Rows 31 and 49 are the seed files adding attributes and images, and row 60 is the `psql` edit, logged as `shopnest_app` because nobody set `app.user_id`.

Run `./seeds/reset.sh` before section 7.

> 💡 Storing the whole row twice per update is simple and complete, but it's big: in section 9.3, 100,000 product inserts and updates grew `audit_log` to **164 MB**, more than twice the size of `products`. Lesson 12.1 partitions the table by month so old months can be dropped, and Lesson 12.3 rewrites the trigger to store only the changed columns.

---

## 7. Several triggers on one table

Section 3.1 showed that triggers with the same timing and event fire in **name order**. Usually that doesn't matter. Here it does. Put the email normalizer from section 3.2 on `customers`, but name it `zz_…`:

```sql
BEGIN;

CREATE FUNCTION shop.normalize_customer_email() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.email := lower(trim(NEW.email));
    RETURN NEW;
END;
$$;

CREATE TRIGGER zz_normalize_email_trg
    BEFORE INSERT OR UPDATE OF email ON shop.customers
    FOR EACH ROW EXECUTE FUNCTION shop.normalize_customer_email();

SELECT tgname FROM pg_trigger
WHERE  tgrelid = 'shop.customers'::regclass AND NOT tgisinternal
ORDER  BY tgname;

UPDATE shop.customers SET email = 'RAHIM@mail.com ' WHERE id = 1
RETURNING id, email, updated_at;
```

```
            tgname
------------------------------
 customers_set_updated_at_trg
 zz_normalize_email_trg

 id |     email      |          updated_at
----+----------------+-------------------------------
  1 | rahim@mail.com | 2026-12-26 08:03:10.608183+00
UPDATE 1
```

The email is stored exactly as before (`rahim@mail.com`), yet `updated_at` moved. `customers_set_updated_at_trg` ran first and saw `'RAHIM@mail.com '`, which differs from the old value, so it set `updated_at`. Only then did the normalizer turn the email back into the old value. Rename the normalizer so it sorts first, and try customer 2:

```sql
ALTER TRIGGER zz_normalize_email_trg ON shop.customers RENAME TO customers_normalize_email_trg;

UPDATE shop.customers SET email = 'KARIM@mail.com ' WHERE id = 2
RETURNING id, email, updated_at;

ROLLBACK;
```

```
 id |     email      |          updated_at
----+----------------+-------------------------------
  2 | karim@mail.com | 2026-12-26 08:01:59.734989+00
UPDATE 1
```

Now the normalizer runs first, and `set_updated_at`'s `WHEN` sees an unchanged row. A `WHEN` on a `BEFORE` trigger is evaluated just before that trigger's turn, so it sees what earlier triggers did to `NEW`.

When order matters, make it visible in the names. A common convention puts a number in them (`customers_10_normalize_email`, `customers_90_set_updated_at`), so that "normalize, then validate, then stamp" can be read from `\d`.

---

## 8. Keeping a total in sync, and where it breaks

`orders.total_amount` is a copy of `sum(order_items.line_total)` (Lesson 3.5). Lesson 3.4 kept the two in sync by updating both in one transaction. A trigger on `order_items` can do it for every writer. The obvious version recomputes the sum:

```sql
CREATE OR REPLACE FUNCTION shop.sync_order_total() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE shop.orders o
    SET    total_amount = (SELECT coalesce(sum(line_total), 0)
                           FROM   shop.order_items
                           WHERE  order_id = NEW.order_id)
    WHERE  o.id = NEW.order_id;
    RETURN NULL;
END;
$$;

CREATE TRIGGER order_items_sync_total_trg
    AFTER INSERT ON shop.order_items
    FOR EACH ROW EXECUTE FUNCTION shop.sync_order_total();
```

This one is committed, not rolled back, because the test needs two sessions to see it. Order 11 has a total of 65.00. Two people add a line to it at the same time:

**Terminal A:**

```sql
BEGIN;
INSERT INTO shop.order_items (order_id, product_id, quantity, unit_price) VALUES (11, 4, 1, 9.99);
```

**Terminal B** (waits):

```sql
INSERT INTO shop.order_items (order_id, product_id, quantity, unit_price) VALUES (11, 9, 1, 9.99);
```

**Terminal A:**

```sql
COMMIT;
```

B finishes as soon as A commits. Now compare:

```sql
SELECT o.id, o.total_amount, sum(i.line_total) AS items_total
FROM   shop.orders o JOIN shop.order_items i ON i.order_id = o.id
WHERE  o.id = 11
GROUP  BY o.id;
```

```
 id | total_amount | items_total
----+--------------+-------------
 11 |        74.99 |       84.98
```

**$9.99 lost.** Each insert's trigger ran `UPDATE orders … WHERE id = 11`. B's `UPDATE` waited for A's row lock. When A committed, B re-read **the orders row** (Lesson 11.2 explains this re-check in `READ COMMITTED`), but its subquery still used the snapshot taken when B's statement started, in which A's new line didn't exist yet. B computed 65.00 + 9.99 and overwrote A's 74.99.

The fix is to change the total **relative to the row** rather than recompute it from other rows. The re-read row already includes A's change:

```sql
CREATE OR REPLACE FUNCTION shop.sync_order_total() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP IN ('UPDATE', 'DELETE') THEN
        UPDATE shop.orders SET total_amount = total_amount - OLD.line_total
        WHERE  id = OLD.order_id;
    END IF;
    IF TG_OP IN ('INSERT', 'UPDATE') THEN
        UPDATE shop.orders SET total_amount = total_amount + NEW.line_total
        WHERE  id = NEW.order_id;
    END IF;
    RETURN NULL;
END;
$$;

DROP TRIGGER order_items_sync_total_trg ON shop.order_items;
CREATE TRIGGER order_items_sync_total_trg
    AFTER INSERT OR UPDATE OR DELETE ON shop.order_items
    FOR EACH ROW EXECUTE FUNCTION shop.sync_order_total();
```

Reset (`./seeds/reset.sh`; the trigger and function stay, because reset only reloads data) and repeat the two-terminal test:

```
 id | total_amount | items_total
----+--------------+-------------
 11 |        84.98 |       84.98
```

Changing a line's quantity and deleting a line keep it right too (`UPDATE` subtracts the old line and adds the new one, which also covers a line moved to another order):

```sql
UPDATE shop.order_items SET quantity = 3 WHERE order_id = 11 AND product_id = 9;
DELETE FROM shop.order_items WHERE order_id = 11 AND product_id = 4;
```

```
 id | total_amount | items_total
----+--------------+-------------
 11 |        94.97 |       94.97
```

**ShopNest still doesn't install this trigger.** Run `./seeds/reset.sh` once more with it in place, and check every order:

```sql
SELECT o.id, o.total_amount, sum(i.line_total) AS items_total
FROM   shop.orders o JOIN shop.order_items i ON i.order_id = o.id
GROUP  BY o.id
HAVING o.total_amount <> sum(i.line_total)
ORDER  BY o.id
LIMIT  4;
```

```
 id | total_amount | items_total
----+--------------+-------------
  1 |        50.00 |       25.00
  2 |        50.00 |       25.00
  3 |        80.00 |       40.00
  4 |        72.00 |       36.00
(4 rows)
```

All 12 orders are doubled. The seed files, like the checkout in Lesson 7.1 and the load tests in Lesson 17.2, insert the order **with** its total and then its lines, and the trigger added the lines again. A trigger that maintains a column only works if every writer stops writing that column. Moving ShopNest to it would mean changing every insert path at once. ShopNest keeps totals in the checkout transaction, plus the consistency check from Lesson 3.4. Remove the experiment:

```sql
DROP TRIGGER order_items_sync_total_trg ON shop.order_items;
DROP FUNCTION shop.sync_order_total();
```

```bash
./seeds/reset.sh
```

The two lessons from this section apply to any trigger that maintains data in another table: **write relative changes** (`x = x + delta`) instead of recomputing from rows another transaction may be adding, and **pick one owner** for each derived column.

---

## 9. `FOR EACH ROW` vs `FOR EACH STATEMENT`

- **`FOR EACH ROW`** runs once per affected row: an `UPDATE` of 10,000 rows calls it 10,000 times, each time with that row's `OLD` and `NEW`. An `UPDATE` that matches no rows calls it zero times.
- **`FOR EACH STATEMENT`** runs once per statement, even when no row matched. `OLD` and `NEW` are `NULL`.

### 9.1 An append-only guard

A statement-level trigger is enough to forbid a whole kind of statement:

```sql
BEGIN;

CREATE FUNCTION shop.block_audit_tampering() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION '% on shop.audit_log is not allowed', TG_OP
        USING HINT = 'The audit log is append-only.';
END;
$$;

CREATE TRIGGER audit_log_no_tamper_trg
    BEFORE UPDATE OR DELETE OR TRUNCATE ON shop.audit_log
    FOR EACH STATEMENT EXECUTE FUNCTION shop.block_audit_tampering();

SAVEPOINT s;
DELETE FROM shop.audit_log WHERE false;
```

```
ERROR:  DELETE on shop.audit_log is not allowed
HINT:  The audit log is append-only.
CONTEXT:  PL/pgSQL function block_audit_tampering() line 3 at RAISE
```

The `DELETE` matched no rows and was still refused: the trigger fires per statement. `TRUNCATE` is refused the same way; a row-level trigger can't catch `TRUNCATE` at all (section 11.2). But the table's owner can switch the guard off:

```sql
ROLLBACK TO s;
ALTER TABLE shop.audit_log DISABLE TRIGGER audit_log_no_tamper_trg;
DELETE FROM shop.audit_log WHERE table_name = 'orders';
ROLLBACK;
```

```
ALTER TABLE
DELETE 12
```

`shopnest_app` owns `audit_log`, and the owner can disable, drop or replace any trigger on it. A trigger can stop accidents, not a role that wants to hide something. That's why ShopNest doesn't add this guard in migration 015. Lesson 13.1 protects the log with **privileges** instead: the API connects as a role that can't read, change or delete `audit_log` at all, and only the audit trigger writes to it.

### 9.2 Transition tables

An `AFTER … FOR EACH STATEMENT` trigger can see every row the statement changed, as tables, with `REFERENCING`:

```sql
BEGIN;

CREATE FUNCTION shop.report_status_changes() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    r record;
BEGIN
    FOR r IN
        SELECT o.status AS from_status, n.status AS to_status, count(*) AS orders
        FROM   old_rows o JOIN new_rows n USING (id)
        WHERE  o.status IS DISTINCT FROM n.status
        GROUP  BY 1, 2 ORDER BY 1, 2
    LOOP
        RAISE NOTICE '% -> %: % orders', r.from_status, r.to_status, r.orders;
    END LOOP;
    RETURN NULL;
END;
$$;

CREATE TRIGGER orders_report_status_trg
    AFTER UPDATE ON shop.orders
    REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows
    FOR EACH STATEMENT EXECUTE FUNCTION shop.report_status_changes();

UPDATE shop.orders
SET    status = CASE status WHEN 'paid' THEN 'shipped' WHEN 'shipped' THEN 'delivered' ELSE status END
WHERE  status IN ('paid', 'shipped', 'pending');

ROLLBACK;
```

```
NOTICE:  paid -> shipped: 3 orders
NOTICE:  shipped -> delivered: 2 orders
UPDATE 7
```

One call saw all 7 rows. `old_rows` and `new_rows` are queried like tables, so set-based work (an `INSERT … SELECT`, a `GROUP BY`) replaces thousands of single-row calls. A trigger with transition tables can have only one event:

```
ERROR:  transition tables cannot be specified for triggers with more than one event
```

so an audit trigger needs three of them: one per event, each with the tables that event has (`INSERT`: `NEW TABLE`; `UPDATE`: both; `DELETE`: `OLD TABLE`).

### 9.3 What triggers cost

To measure it, insert 100,000 products and then update all of them, inside `BEGIN … ROLLBACK`, with four trigger setups. Each was run three times; the table shows the median.

```sql
INSERT INTO shop.products (category_id, sku, name, price, stock)
SELECT 1, 'LAB-' || g, 'Lab product ' || g, 10 + g % 90, 50
FROM   generate_series(1, 100000) g;

UPDATE shop.products SET price = price + 1 WHERE sku LIKE 'LAB-%';
```

The setups: no triggers (`ALTER TABLE shop.products DISABLE TRIGGER USER`); only `set_updated_at` (`DISABLE TRIGGER products_audit_trg`); migration 015 as it is; and `set_updated_at` plus a statement-level audit (three triggers like section 9.2, each doing one `INSERT INTO shop.audit_log … SELECT … FROM new_rows`).

| Setup | `INSERT` 100,000 | `UPDATE` 100,000 | Audit rows |
|---|---:|---:|---:|
| No triggers | 3.1 s | 3.6 s | 0 |
| `set_updated_at` only | 3.1 s | 5.4 s | 0 |
| Migration 015 (row audit) | 5.4 s | 8.9 s | 200,000 |
| `set_updated_at` + statement-level audit | 4.3 s | 8.0 s | 200,000 |

- **The audit trigger nearly doubles the cost of a write.** It writes a second row, with two full JSONB copies of the product, for every row changed. Those 200,000 audit rows took **164 MB**, while `products` grew to 69 MB.
- **`set_updated_at` added 1.8 s to the update**, about 18 µs per row, for its `to_jsonb` comparison. Inserts don't fire it. On `orders` and `customers`, `WHEN` does the comparison without calling a PL/pgSQL function at all for a no-op update.
- **Statement-level auditing saved 10–20 %.** It removes one function call per row, but not the cost of writing the audit rows, which is most of the work.

For a checkout that writes a few rows, these are microseconds. For bulk jobs (a price import, a backfill, Lesson 8.2's archive) they multiply. Section 11.3 covers what to do about it.

---

## 10. `INSTEAD OF` triggers on views

Lesson 7.3 found that the join view `shop.published_catalog` can't be updated:

```
ERROR:  cannot update view "published_catalog"
DETAIL:  Views that do not select from a single table or view are not automatically updatable.
HINT:  To enable updating the view, provide an INSTEAD OF UPDATE trigger or an unconditional ON UPDATE DO INSTEAD rule.
```

An `INSTEAD OF` trigger runs **instead of** the write on a view, once per row, and decides what to do with the real tables:

```sql
BEGIN;
SET LOCAL app.user_id = 'admin:sadia';

CREATE FUNCTION shop.published_catalog_update() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.category_name IS DISTINCT FROM OLD.category_name
       OR NEW.category_slug IS DISTINCT FROM OLD.category_slug THEN
        RAISE EXCEPTION 'change the category in shop.categories, not through the catalog';
    END IF;

    UPDATE shop.products
    SET    sku = NEW.sku, name = NEW.name, price = NEW.price, stock = NEW.stock
    WHERE  id = OLD.id;

    RETURN NEW;
END;
$$;

CREATE TRIGGER published_catalog_update_trg
    INSTEAD OF UPDATE ON shop.published_catalog
    FOR EACH ROW EXECUTE FUNCTION shop.published_catalog_update();

UPDATE shop.published_catalog SET price = 13.00 WHERE sku = 'KIT-MUG-350'
RETURNING sku, name, category_name, price;

SELECT action, changed_by, old_data->>'price' AS old_price, new_data->>'price' AS new_price
FROM   shop.audit_log WHERE changed_by = 'admin:sadia';
```

```
     sku     |    name     | category_name | price
-------------+-------------+---------------+-------
 KIT-MUG-350 | Ceramic Mug | Kitchen       | 13.00
(1 row)

UPDATE 1

 action | changed_by  | old_price | new_price
--------+-------------+-----------+-----------
 UPDATE | admin:sadia | 12.50     | 13.00
```

The `UPDATE` on the view became an `UPDATE` on `products`, which fired `products`' own triggers, so the audit log recorded it. The function refuses a category change, because renaming a category through one product's row would rename it for every product in the category:

```sql
SAVEPOINT s;
UPDATE shop.published_catalog SET category_name = 'Mugs' WHERE sku = 'KIT-MUG-350';
```

```
ERROR:  change the category in shop.categories, not through the catalog
```

Only the events you write triggers for work. `DELETE` still fails:

```sql
ROLLBACK TO s;
DELETE FROM shop.published_catalog WHERE sku = 'KIT-MUG-350';
ROLLBACK;
```

```
ERROR:  cannot delete from view "published_catalog"
DETAIL:  Views that do not select from a single table or view are not automatically updatable.
HINT:  To enable deleting from the view, provide an INSTEAD OF DELETE trigger or an unconditional ON DELETE DO INSTEAD rule.
```

`INSTEAD OF` triggers exist only on views and only `FOR EACH ROW`. Return `NEW` (or `OLD` for a `DELETE`) to count the row as done and make `RETURNING` work; return `NULL` to report it as not done (`UPDATE 0`). ShopNest's admin screens write to the tables directly, so this stays an experiment, but it's the way to keep an old view working after its table is split in two.

---

## 11. Traps

### 11.1 A trigger that updates its own table

A teammate wants `updated_at` to be the exact time of each change, and writes an `AFTER` trigger:

```sql
BEGIN;

CREATE FUNCTION shop.touch_product() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE shop.products SET updated_at = clock_timestamp() WHERE id = NEW.id;
    RETURN NULL;
END;
$$;

CREATE TRIGGER products_touch_trg AFTER UPDATE ON shop.products
    FOR EACH ROW EXECUTE FUNCTION shop.touch_product();

UPDATE shop.products SET price = 13.00 WHERE sku = 'KIT-MUG-350';
```

```
ERROR:  stack depth limit exceeded
HINT:  Increase the configuration parameter "max_stack_depth" (currently 2048kB), after ensuring the platform's stack depth limit is adequate.
CONTEXT:  SQL statement "UPDATE shop.products SET updated_at = clock_timestamp() WHERE id = NEW.id"
PL/pgSQL function touch_product() line 3 at SQL statement
SQL statement "UPDATE shop.products SET updated_at = clock_timestamp() WHERE id = NEW.id"
PL/pgSQL function touch_product() line 3 at SQL statement
...
```

```sql
ROLLBACK;
```

The trigger's `UPDATE` fired the trigger again, which updated again: **782 levels deep** before the stack ran out, and the whole statement failed. Don't raise `max_stack_depth`; change the design. To change the row being written, assign to `NEW` in a `BEFORE` trigger, as `set_updated_at` does (with `clock_timestamp()` instead of `now()` if you really want the exact time). There's no second `UPDATE`, so nothing to recurse.

If a trigger really must write to its own table, `pg_trigger_depth()` returns how deeply triggers are nested (0 outside any trigger), and `WHEN (pg_trigger_depth() < 1)` on the `CREATE TRIGGER` stops the second round. Treat that as a sign the design needs another look.

### 11.2 `TRUNCATE` doesn't fire row triggers

```sql
BEGIN;
SELECT count(*) AS audit_rows_before FROM shop.audit_log;
TRUNCATE shop.orders CASCADE;
SELECT count(*) AS audit_rows_after FROM shop.audit_log;
ROLLBACK;
```

```
 audit_rows_before
-------------------
                57

NOTICE:  truncate cascades to table "order_items"
NOTICE:  truncate cascades to table "payments"
TRUNCATE TABLE
 audit_rows_after
------------------
                57
```

Twelve orders gone, nothing logged. `DELETE FROM shop.orders` would have written 12 `DELETE` rows. `TRUNCATE` removes the table's files instead of deleting rows one by one, so `ON DELETE` triggers don't fire, on the truncated table or on the tables it cascades to. Only `ON TRUNCATE` statement triggers do. That's how `reset.sh` empties `audit_log` and the audited tables without logging anything. In production, the privilege to `TRUNCATE` belongs to almost nobody (Lesson 13.1).

### 11.3 Switching triggers off

For a one-off bulk job where the audit trail isn't wanted:

```sql
BEGIN;
ALTER TABLE shop.products DISABLE TRIGGER products_audit_trg;
-- ... the bulk update ...
ALTER TABLE shop.products ENABLE TRIGGER products_audit_trg;
COMMIT;
```

Do both in one transaction, so a failure can't leave the trigger off. Know what it costs:

- `ALTER TABLE` takes a **`SHARE ROW EXCLUSIVE`** lock on the table until the transaction ends, so every other write to `products` waits for the whole job.
- `DISABLE TRIGGER USER` turns off every trigger you created, including `set_updated_at`. `DISABLE TRIGGER ALL` also turns off the internal triggers that enforce foreign keys, and needs a superuser.
- Disabling the audit trigger means **no history** for that change. Often the better choice is to keep the trigger and label the job: `SET LOCAL app.user_id = 'job:price-import-2026-12-26'`.

### 11.4 What doesn't belong in a trigger

A trigger runs inside the writer's transaction, on every write, for every writer. So:

- **No external calls.** An email or an HTTP request from a trigger happens even if the transaction later rolls back, and the transaction waits for it. Write a row to a jobs table (or `NOTIFY`, Lesson 16.4) and let a worker do it after the commit.
- **No heavy work.** Lesson 7.3 measured a `REFRESH MATERIALIZED VIEW` from a trigger on `orders`: every checkout paid for the whole refresh.
- **No hidden business logic.** A trigger is invisible to someone reading the application code. Keep triggers for rules that must hold whoever writes (`updated_at`, audit, a total, a check across tables), and name them so `\d` explains them.

---

## 12. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| `RETURN NULL` in a `BEFORE INSERT/UPDATE` trigger | `INSERT 0 0` / `UPDATE 0`, no error, no row | `RETURN NEW` (`RETURN OLD` in `BEFORE DELETE`) |
| No `RETURN` at all | `control reached end of trigger procedure without RETURN` | End every trigger function with a `RETURN` |
| `WHEN (OLD IS DISTINCT FROM NEW)` on a table with a generated column | `BEFORE trigger's WHEN condition cannot reference NEW generated columns` | Compare `to_jsonb(NEW) - 'col'` with `to_jsonb(OLD) - 'col'` in the function |
| No no-op check in an `updated_at` trigger | `SET x = x` moves `updated_at`; syncs resend unchanged rows | `WHEN (OLD IS DISTINCT FROM NEW)`, or the check in the function |
| Auditing in a `BEFORE` trigger | Logs values that a later trigger changes | Audit in an `AFTER` trigger |
| `current_setting('app.user_id')` without `true` | `unrecognized configuration parameter "app.user_id"` in every `psql` write | `current_setting('app.user_id', true)` |
| No `nullif(…, '')` around it | Blank `changed_by` after the first transaction that set it | `coalesce(nullif(current_setting(…, true), ''), current_user)` |
| `SET app.user_id` instead of `SET LOCAL` | Later requests on the pooled connection are logged as the previous user | `SET LOCAL` inside the request's transaction |
| Two `BEFORE` triggers whose order matters, named at random | `updated_at` moves on a no-op update (section 7) | Name them so they sort in the order you need |
| A trigger that recomputes a total with `sum()` | Concurrent inserts lose a line ($9.99 here) | `total = total + NEW.x - OLD.x` |
| A trigger that maintains a column the app also writes | Totals doubled | One owner per derived column |
| `UPDATE same_table` in an `AFTER UPDATE` trigger | `stack depth limit exceeded` | Assign to `NEW` in a `BEFORE` trigger |
| Expecting `TRUNCATE` to be audited | Rows gone, nothing in `audit_log` | `ON TRUNCATE` statement trigger, or revoke `TRUNCATE` |
| An append-only trigger as security | The owner disables it | Privileges (Lesson 13.1) |
| Email or HTTP calls in a trigger | Sent for rolled-back changes; slow writes | Queue the work; let a worker do it after commit |

---

## 13. Exercises

Use `BEGIN … ROLLBACK` unless an exercise says otherwise, and `./seeds/reset.sh` after one that commits.

**Q1.** Run `UPDATE shop.orders SET status = status WHERE id = 9;`, then `UPDATE shop.orders SET status = 'paid' WHERE id = 9;` in one transaction. Before running, predict: what does `updated_at` show after each, and how many audit rows does each write?

**Q2.** Write a `BEFORE INSERT OR UPDATE OF status` trigger on `shop.orders` that refuses a status whose `order_statuses.is_active` is `false` (Lesson 6.3), with `ERRCODE = 'check_violation'`. Retire `refunded` in the same transaction and test it: setting order 10 to `refunded` must fail, an update that doesn't touch `status` must still work.

**Q3.** List every change made by `admin:sadia` in the last 24 hours, newest first, with the table, the record and a short description (`price 12.50 → 14.00`) of each changed column. Test it by making two changes as Sadia in a transaction.

**Q4.** Section 3.2's normalizer is declared `BEFORE INSERT OR UPDATE OF email`. What happens with `UPDATE shop.customers SET full_name = 'Rahim U.' WHERE id = 1`? And with `UPDATE shop.customers SET email = email WHERE id = 1`? Is either a problem?

**Q5.** Write `shop.log_audit_stmt()`, the statement-level audit function of section 9.3, and its three triggers on `products`. It must log the same rows as `shop.log_audit()`, including skipping no-op updates. Test it with one `UPDATE` of three products, of which one is a no-op.

**Q6.** A developer suggests: "Let's drop `app.user_id` and log `session_user` instead: it's always correct." Why isn't it enough for ShopNest's API, and when is `session_user` the better fallback than `current_user`?

**Q7.** Your nightly price import updates 200,000 products, and the audit log grows by 2 GB a week. Give three options, with what each one costs.

**Q8.** Explain the $9.99 lost in section 8 in your own words. Would `SERIALIZABLE` isolation (Lesson 7.1) have prevented it? What would the application see instead?

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.**

```sql
BEGIN;
SELECT id, status, updated_at FROM shop.orders WHERE id = 9;
UPDATE shop.orders SET status = status WHERE id = 9;
UPDATE shop.orders SET status = 'paid' WHERE id = 9;
SELECT id, status, updated_at, now() FROM shop.orders WHERE id = 9;
SELECT id, action, old_data->>'status' AS old_status, new_data->>'status' AS new_status
FROM   shop.audit_log WHERE table_name = 'orders' AND record_id = 9 ORDER BY id;
ROLLBACK;
```

```
 id | status  |          updated_at
----+---------+-------------------------------
  9 | pending | 2026-12-26 08:12:45.948879+00

UPDATE 1
UPDATE 1
 id | status |          updated_at           |              now
----+--------+-------------------------------+-------------------------------
  9 | paid   | 2026-12-26 08:12:47.047487+00 | 2026-12-26 08:12:47.047487+00

 id | action | old_status | new_status
----+--------+------------+------------
 27 | INSERT |            | pending
 58 | UPDATE | pending    | paid
```

The no-op reports `UPDATE 1` (the row matched), but `WHEN` skipped `set_updated_at` and `log_audit` returned early: no new `updated_at`, no audit row. The real change sets `updated_at` to `now()`, the transaction start, and writes one audit row. Row 27 is the seed's insert.

**A2.**

```sql
BEGIN;

CREATE FUNCTION shop.check_order_status_active() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM shop.order_statuses WHERE code = NEW.status AND is_active) THEN
        RAISE EXCEPTION 'order status "%" is retired', NEW.status
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER orders_check_status_active_trg
    BEFORE INSERT OR UPDATE OF status ON shop.orders
    FOR EACH ROW EXECUTE FUNCTION shop.check_order_status_active();

UPDATE shop.order_statuses SET is_active = false WHERE code = 'refunded';

SAVEPOINT s;
UPDATE shop.orders SET status = 'refunded' WHERE id = 10;
ROLLBACK TO s;

UPDATE shop.orders SET total_amount = total_amount WHERE id = 10;
ROLLBACK;
```

```
ERROR:  order status "refunded" is retired
CONTEXT:  PL/pgSQL function check_order_status_active() line 4 at RAISE
ROLLBACK
UPDATE 1
```

`UPDATE OF status` means old orders that already have a retired status can still be updated in other columns. Orders already `refunded` stay valid: the trigger only checks new values. `ERRCODE = 'check_violation'` (SQLSTATE `23514`) lets the application handle it like any other `CHECK` failure (Lesson 8.4).

**A3.**

```sql
BEGIN;
SET LOCAL app.user_id = 'admin:sadia';
UPDATE shop.products SET price = 14.00 WHERE sku = 'KIT-MUG-350';
UPDATE shop.orders   SET status = 'shipped' WHERE id = 7;

SELECT a.changed_at, a.table_name, a.record_id,
       string_agg(format('%s %s → %s', n.key, a.old_data ->> n.key, n.value #>> '{}'),
                  ', ' ORDER BY n.key) AS changes
FROM   shop.audit_log a
CROSS  JOIN LATERAL jsonb_each(a.new_data) AS n(key, value)
WHERE  a.changed_by = 'admin:sadia'
  AND  a.changed_at > now() - interval '24 hours'
  AND  a.action = 'UPDATE'
  AND  n.key NOT IN ('updated_at', 'search_vec')
  AND  a.old_data -> n.key IS DISTINCT FROM n.value
GROUP  BY a.id, a.changed_at, a.table_name, a.record_id
ORDER  BY a.changed_at DESC, a.id DESC;
ROLLBACK;
```

```
          changed_at           | table_name | record_id |        changes
-------------------------------+------------+-----------+------------------------
 2026-12-26 08:12:48.516304+00 | orders     |         7 | status paid → shipped
 2026-12-26 08:12:48.516304+00 | products   |         1 | price 12.50 → 14.00
```

Both rows share one `changed_at` (one transaction), so `a.id DESC` breaks the tie. `n.value #>> '{}'` turns a JSONB value into text without quotes. `INSERT` and `DELETE` rows have no `old_data`/`new_data` pair to compare; list them separately if you need them. With a large log, `changed_by` needs its own index (or the query reads every row of the last 24 hours).

**A4.** `SET full_name = …` doesn't name `email`, so the normalizer doesn't fire, which is fine: the email didn't change. `SET email = email` names `email`, so the trigger fires even though the value is the same. It normalizes it, which is harmless and even useful: an old row stored before the trigger existed (`'Rahim@Mail.com'`) becomes `'rahim@mail.com'` the first time it's touched. Because the normalizer sorts before `customers_set_updated_at_trg`, an already-normalized email stays a no-op and `updated_at` doesn't move.

**A5.**

```sql
BEGIN;

CREATE FUNCTION shop.log_audit_stmt() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    v_actor text := coalesce(nullif(current_setting('app.user_id', true), ''), current_user);
BEGIN
    IF TG_OP = 'INSERT' THEN
        INSERT INTO shop.audit_log (table_name, record_id, action, changed_by, new_data)
        SELECT TG_TABLE_NAME, n.id, TG_OP, v_actor, to_jsonb(n)
        FROM   new_rows n;
    ELSIF TG_OP = 'UPDATE' THEN
        INSERT INTO shop.audit_log (table_name, record_id, action, changed_by, old_data, new_data)
        SELECT TG_TABLE_NAME, n.id, TG_OP, v_actor, to_jsonb(o), to_jsonb(n)
        FROM   old_rows o
        JOIN   new_rows n USING (id)
        WHERE  o IS DISTINCT FROM n;
    ELSE
        INSERT INTO shop.audit_log (table_name, record_id, action, changed_by, old_data)
        SELECT TG_TABLE_NAME, o.id, TG_OP, v_actor, to_jsonb(o)
        FROM   old_rows o;
    END IF;
    RETURN NULL;
END;
$$;

CREATE TRIGGER products_audit_ins_stmt_trg
    AFTER INSERT ON shop.products
    REFERENCING NEW TABLE AS new_rows
    FOR EACH STATEMENT EXECUTE FUNCTION shop.log_audit_stmt();
CREATE TRIGGER products_audit_upd_stmt_trg
    AFTER UPDATE ON shop.products
    REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows
    FOR EACH STATEMENT EXECUTE FUNCTION shop.log_audit_stmt();
CREATE TRIGGER products_audit_del_stmt_trg
    AFTER DELETE ON shop.products
    REFERENCING OLD TABLE AS old_rows
    FOR EACH STATEMENT EXECUTE FUNCTION shop.log_audit_stmt();

ALTER TABLE shop.products DISABLE TRIGGER products_audit_trg;   -- or every change is logged twice

UPDATE shop.products
SET    price = CASE sku WHEN 'KIT-MUG-350' THEN 14.00 WHEN 'KIT-TRAY-BMB' THEN 27.00 ELSE price END
WHERE  sku IN ('KIT-MUG-350', 'KIT-TRAY-BMB', 'KIT-KETL-STL');

SELECT record_id, old_data->>'price' AS old_price, new_data->>'price' AS new_price
FROM   shop.audit_log WHERE id > 57 ORDER BY record_id;
ROLLBACK;
```

```
UPDATE 3
 record_id | old_price | new_price
-----------+-----------+-----------
         1 | 12.50     | 14.00
         2 | 25.00     | 27.00
```

The kettle (product 3) matched but didn't change, so `o IS DISTINCT FROM n` dropped it. The join `USING (id)` relies on `id` never changing in an `UPDATE`, which `GENERATED ALWAYS` makes true.

**A6.** `session_user` is the role that logged in. The API logs in as one role for all its users, so `session_user` would be `shopnest_app` for Sadia, Rafi and the supplier feed alike. Only the application knows the person, so it has to pass it in (`app.user_id`). As a **fallback**, `session_user` is better than `current_user` when functions run as `SECURITY DEFINER`: inside one, `current_user` is the function's owner, while `session_user` is still the role that connected. Lesson 13.1 changes the fallback to `session_user` for that reason.

**A7.**
1. **Keep it and plan for it**: partition `audit_log` by month and drop old months (Lesson 12.1). Costs disk for the retention period, nothing else.
2. **Store less per change**: only the changed columns, not two full rows (Lesson 12.3). A price change shrinks from two whole product rows to one key; you lose the ability to see the whole row at a point in time without replaying the history.
3. **Skip the audit for the import**: disable the trigger in the import's transaction (section 11.3) and record the import itself in one row ("job X changed 200,000 prices from file Y"). Costs per-row history for those changes, and the import blocks other product writes while it runs. A middle way is keeping the trigger with `SET LOCAL app.user_id = 'job:price-import'`, so the rows are at least labelled and easy to drop later.

**A8.** Both sessions inserted a line and then updated order 11 from their triggers. B's `UPDATE` waited for A's lock. After A committed, B re-checked the new version of the order row, but the `sum()` subquery in its `SET` still read `order_items` with the snapshot from before A's commit, so it couldn't see A's line, and B wrote a total without it. Under `SERIALIZABLE` (or `REPEATABLE READ`), B wouldn't silently overwrite: its `UPDATE` would fail with `could not serialize access due to concurrent update` (SQLSTATE `40001`), and the application would have to retry the whole transaction. That's correct, but needs retry code everywhere. The relative update (`total = total + NEW.line_total`) is correct in `READ COMMITTED` without retries, because the re-checked row already contains A's change.

</details>

---

## Summary

- A trigger is a **`RETURNS trigger` function** plus a **`CREATE TRIGGER`** that attaches it to a table, with a timing (`BEFORE`, `AFTER`, `INSTEAD OF`), events, `FOR EACH ROW` or `FOR EACH STATEMENT`, and an optional `WHEN`. Inside, `NEW`, `OLD`, `TG_OP`, `TG_TABLE_NAME` and `TG_ARGV` describe the change.
- **`BEFORE`** triggers fire first, in name order, and can change `NEW`. `RETURN NEW` writes the row, **`RETURN NULL` skips it silently** (`INSERT 0 0`), a missing `RETURN` is an error. **`AFTER`** triggers see the row as stored, and only if every constraint passed: that's where the audit log goes.
- **Migration 015**: `set_updated_at()` on `products`, `orders` and `customers` (skipping no-op updates, with a JSONB check on `products` because of the generated `search_vec`), and `log_audit()` writing full JSONB rows of `products` and `orders` to **`shop.audit_log`**. A reset leaves 57 audit rows from the seeds. `updated_at` is the **transaction's** start time.
- The actor comes from **`SET LOCAL app.user_id`** in the request's transaction, read with `coalesce(nullif(current_setting('app.user_id', true), ''), current_user)`: `true` avoids an error, `nullif` handles the `''` left after a transaction. Plain `SET` leaks to the next user of a pooled connection.
- Trigger **order** can change results: a normalizer named `zz_…` let `updated_at` move on a no-op update.
- A trigger that recomputed an order total with `sum()` **lost a line** under two concurrent inserts; `total = total + delta` didn't. It also doubled every seeded total, because the seeds write totals themselves: one owner per derived column.
- **Statement-level** triggers fire once even for zero rows; **transition tables** give them all changed rows (one event per trigger). Migration 015's triggers took 100,000 updates from **3.6 s to 8.9 s** and wrote 164 MB of audit rows.
- **`INSTEAD OF`** triggers make a join view writable. Traps: an `UPDATE` of the same table in an `AFTER` trigger recursed 782 levels, `TRUNCATE` fires no row triggers, the owner can disable any trigger, and external calls don't belong in a trigger.
- New in the schema: **migration 015** (`shop.audit_log`, `shop.set_updated_at()`, `shop.log_audit()` and their five triggers), and `shop.audit_log` in the `TRUNCATE` of `seeds/001_seed_core.sql`.

**Next:** [Lesson 8.4: Error Handling in PL/pgSQL](4_error_handling_plpgsql.md). Handling a payment failure safely: `EXCEPTION WHEN`, `SQLSTATE` and `SQLERRM`, `GET STACKED DIAGNOSTICS`, custom `RAISE EXCEPTION USING ERRCODE`, and the hidden savepoint behind every `EXCEPTION` block.
