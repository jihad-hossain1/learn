# Lesson 8.3: Triggers

> **Level:** Intermediate · **Time:** about 75 minutes · **Needs:** Lessons 6.1 (JSONB), 7.1 (transactions), 8.1 (PL/pgSQL functions)

## What you'll learn

1. Why ShopNest needs database triggers for **`updated_at`** and an **audit log** (no script or admin can forget them)
2. The two-step PostgreSQL trigger model: **`RETURNS trigger` function** + **`CREATE TRIGGER`**
3. **`BEFORE` vs `AFTER` triggers** — modifying `NEW`, skipping writes with `RETURN NULL`, and why audit logs belong in `AFTER`
4. Automatic **`updated_at`** with **`WHEN (OLD IS DISTINCT FROM NEW)`** so no-op updates don't bump timestamps, and what to do on tables with **generated columns**, where that `WHEN` isn't allowed
5. A reusable JSONB **`shop.audit_log`** (**migration 015**) using `TG_OP`, `TG_TABLE_NAME`, `to_jsonb(OLD)`/`to_jsonb(NEW)`, and passing the logged-in app user via **`SET LOCAL app.user_id`**
6. **`FOR EACH ROW` vs `FOR EACH STATEMENT`** (and transition tables)
7. Trigger traps: infinite recursion, forgetting `RETURN NEW`, alphabetical firing order, and keeping triggers fast and side-effect-free

> 🔄 This lesson adds **migration 015** (`shop.audit_log`, `shop.set_updated_at()`, `shop.log_audit()`, and triggers on `products`, `orders`, and `customers`, section 0). Add `shop.audit_log` to the `TRUNCATE` line in `seeds/001_seed_core.sql` so `./seeds/reset.sh` resets it cleanly.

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

Apply it in a transaction:

```bash
psql -h localhost -U shopnest_app -d shopnest_dev \
     -v ON_ERROR_STOP=1 -1 -f migrations/015_triggers_and_audit_log.sql
```

> 💡 In `psql`, run **`\d shop.products`** and scroll to the bottom — PostgreSQL lists every attached trigger under `Triggers:`.

---

## 1. The ShopNest problem

Two real operational bugs just bit the team:
1. **Stale `updated_at` timestamps:** half the `UPDATE` queries in the codebase forgot `SET updated_at = now()`, breaking the incremental catalog sync that looks for recently updated products.
2. **Mystery price drop:** yesterday `Ceramic Mug`'s price dropped from `$12.50` to `$1.25` for two hours. Nobody knows **who** changed it, **when**, or whether it was an admin UI click, a supplier sync, or a manual `psql` command.

Relying on every developer and every script to remember `updated_at = now()` and `INSERT INTO audit_log` will always fail eventually. **Triggers** enforce both rules inside PostgreSQL on **every** write, no matter where it came from.

---

## 2. How PostgreSQL triggers work (two parts)

Unlike some databases where the trigger body lives inside `CREATE TRIGGER`, PostgreSQL separates the **reusable function** from the **table attachment**:

1. **Create a trigger function** (`RETURNS trigger`, taking **no** parameters in its signature). PostgreSQL automatically populates special variables inside it:
   - **`NEW`** — the new row (`INSERT` and `UPDATE`; `NULL` on `DELETE`).
   - **`OLD`** — the previous row (`UPDATE` and `DELETE`; `NULL` on `INSERT`).
   - **`TG_OP`** — `'INSERT'`, `'UPDATE'`, `'DELETE'`, or `'TRUNCATE'`.
   - **`TG_TABLE_NAME`** / **`TG_TABLE_SCHEMA`** — the table that fired the trigger.
2. **Attach it to one or more tables** with `CREATE TRIGGER`:

```sql
CREATE TRIGGER orders_set_updated_at_trg
    BEFORE UPDATE ON shop.orders
    FOR EACH ROW
    WHEN (OLD IS DISTINCT FROM NEW)
    EXECUTE FUNCTION shop.set_updated_at();
```

Because the function is separate, **one** `shop.set_updated_at()` function serves `products`, `orders`, `customers`, and any future table!

The optional **`WHEN (…)`** condition is checked **before** the function is even called. `OLD IS DISTINCT FROM NEW` compares the whole old and new rows, so an `UPDATE` that changes nothing (`SET status = status`) doesn't call the function at all, and `updated_at` stays put.

### 2.1 Tables with generated columns

Try the same `WHEN` on `products`:

```sql
CREATE TRIGGER products_set_updated_at_trg
    BEFORE UPDATE ON shop.products
    FOR EACH ROW
    WHEN (OLD IS DISTINCT FROM NEW)
    EXECUTE FUNCTION shop.set_updated_at();
```

```
ERROR:  BEFORE trigger's WHEN condition cannot reference NEW generated columns
DETAIL:  A whole-row reference is used and the table contains generated columns.
```

`products` has the generated `search_vec` column from Lesson 6.5. Generated columns are computed **after** `BEFORE` triggers run, so inside a `BEFORE` trigger `NEW.search_vec` is still `NULL`. Comparing whole rows would always say "changed", and PostgreSQL refuses the `WHEN` rather than let it silently misbehave.

That's why `shop.set_updated_at()` does the no-op check itself, comparing the rows as JSONB **without** the columns named in the trigger's arguments (`TG_ARGV`):

```sql
IF to_jsonb(NEW) - v_ignore IS DISTINCT FROM to_jsonb(OLD) - v_ignore THEN
    NEW.updated_at := now();
END IF;
```

and the `products` trigger passes the generated column's name:

```sql
CREATE TRIGGER products_set_updated_at_trg
    BEFORE UPDATE ON shop.products
    FOR EACH ROW
    EXECUTE FUNCTION shop.set_updated_at('search_vec');
```

On `orders` and `customers` (no generated columns) the `WHEN` filters first, and the check inside the function simply agrees. If you add a generated column to a table later, add its name to that table's trigger arguments too.

---

## 3. `BEFORE` vs `AFTER` triggers

| Timing | Runs when | Can modify `NEW`? | What `RETURN NULL` does | Best used for |
|---|---|---|---|---|
| **`BEFORE`** | Before the row is written & before constraints run | ✅ **Yes** (`NEW.updated_at := now()`) | **Silently cancels** the `INSERT`/`UPDATE`/`DELETE` for that row! | Auto-populating columns (`updated_at`), normalizing input (`lower(trim(email))`), custom validation |
| **`AFTER`** | After the row is written & all constraints passed | ❌ No (row is already written) | Ignored (always `RETURN NULL`) | **Audit logs**, syncing other tables, `NOTIFY` events (Lesson 16.4) |

### ⚠️ Trap: forgetting `RETURN NEW;` in a `BEFORE` trigger

In a `BEFORE INSERT` or `BEFORE UPDATE` trigger, if you forget `RETURN NEW;` (or accidentally `RETURN NULL;`), PostgreSQL **silently skips writing the row** — no error, just `INSERT 0 0` or `UPDATE 0`! Always end `BEFORE INSERT`/`UPDATE` triggers with **`RETURN NEW;`** (and `BEFORE DELETE` with **`RETURN OLD;`**).

### Why audit logs MUST be `AFTER` triggers

Suppose a `BEFORE UPDATE` trigger logs a price change, and then a `CHECK (price >= 0)` constraint or another `BEFORE` trigger rejects the row (or modifies `NEW` afterwards!). An **`AFTER`** trigger runs **only** once the final row has passed every `BEFORE` trigger and every constraint — so the audit log always records the exact truth.

*(And if the outer transaction rolls back later, the `audit_log` row rolls back with it!)*

---

## 4. Seeing both triggers in action

Let's run an `INSERT`, a no-op `UPDATE`, a real `UPDATE`, and a `DELETE` inside `BEGIN … ROLLBACK`, passing the logged-in admin via `SET LOCAL app.user_id`:

```sql
BEGIN;

SET LOCAL app.user_id = 'admin:sadia';

-- 1. Real price change on Ceramic Mug
UPDATE shop.products
SET    price = 14.00
WHERE  sku = 'KIT-MUG-350'
RETURNING sku, price, updated_at;

-- 2. No-op update (price is already 14.00) -> neither trigger logs/bumps!
UPDATE shop.products
SET    price = 14.00
WHERE  sku = 'KIT-MUG-350';

-- Inspect what shop.audit_log captured
SELECT id, table_name, record_id, action, changed_by,
       old_data->>'price' AS old_price,
       new_data->>'price' AS new_price
FROM   shop.audit_log
ORDER  BY id DESC
LIMIT  5;

ROLLBACK;
```

```
 id | table_name | record_id | action | changed_by  | old_price | new_price
----+------------+-----------+--------+-------------+-----------+-----------
  1 | products   |         1 | UPDATE | admin:sadia | 12.50     | 14.00
```

Look how clean that is:
- The real price change automatically updated `updated_at` AND wrote one audit row showing `12.50 → 14.00` by `admin:sadia`.
- The no-op `UPDATE` didn't bump `updated_at` (`shop.set_updated_at()` found no difference outside `search_vec`, section 2.1) and didn't write a noisy duplicate row into `audit_log` (thanks to `IF OLD IS NOT DISTINCT FROM NEW THEN RETURN NULL;` in the `AFTER` trigger, where generated columns are already computed).
- If someone runs an `UPDATE` directly in `psql` without setting `app.user_id`, `current_setting('app.user_id', true)` returns `NULL` (the second argument `true` means "return NULL instead of throwing an error if the setting doesn't exist"), so `coalesce(...)` falls back to `current_user` (e.g., `shopnest_app` or `postgres`).

---

## 5. `FOR EACH ROW` vs `FOR EACH STATEMENT`

- **`FOR EACH ROW`**: runs once for **every affected row**. Updating 10,000 products fires the trigger 10,000 times. Required when you need `OLD` and `NEW` per row (like `updated_at` and row-level audit logs).
- **`FOR EACH STATEMENT`**: runs **once per SQL statement**, even if 0 rows or 10,000 rows were affected!

Example: prevent anyone from accidentally running `TRUNCATE` on `shop.audit_log`:

```sql
CREATE OR REPLACE FUNCTION shop.block_audit_tampering()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    RAISE EXCEPTION 'Modifying or truncating shop.audit_log is forbidden';
END;
$$;

CREATE TRIGGER audit_log_no_tamper_trg
    BEFORE UPDATE OR DELETE OR TRUNCATE ON shop.audit_log
    FOR EACH STATEMENT
    EXECUTE FUNCTION shop.block_audit_tampering();
```

Now `shop.audit_log` is **append-only**: inserts succeed, while `UPDATE`, `DELETE`, and `TRUNCATE` are blocked! *(If you add this trigger in production, remember to `DROP TRIGGER` or `DISABLE TRIGGER` only during authorized retention purges.)*

> 💡 **Transition tables (`REFERENCING NEW TABLE AS ...`):** For bulk auditing on `AFTER ... FOR EACH STATEMENT` triggers, PostgreSQL also lets you inspect all affected rows as a single set (`NEW TABLE` / `OLD TABLE`) and insert them into `audit_log` in **one** bulk `INSERT` instead of 10,000 row-by-row inserts.

---

## 6. Trigger pitfalls & rules of thumb

1. **Infinite recursion:** Never write an `AFTER UPDATE` trigger on `products` that runs `UPDATE products SET updated_at = now() WHERE id = NEW.id` — that fires the trigger again, which fires it again, until `ERROR: stack depth limit exceeded`! Always modify columns on the same row in a **`BEFORE`** trigger via `NEW.col := ...`.
2. **Multiple triggers fire in alphabetical order:** If two `BEFORE UPDATE` triggers exist on `products`, PostgreSQL runs them in alphabetical order by trigger name (`a_...` before `z_...`). Name them intentionally if order ever matters.
3. **Hidden cost on bulk loads:** Every `FOR EACH ROW` trigger adds overhead to `INSERT`/`UPDATE`/`DELETE`. Keep triggers tiny, fast, and purely in-DB — **never** call external APIs, send emails, or `REFRESH MATERIALIZED VIEW` inside a trigger!
4. **Transactions apply to triggers:** If a statement fails or the transaction rolls back, everything the trigger wrote rolls back too.
5. **Disabling/dropping triggers:** Use `DROP TRIGGER IF EXISTS name ON table;` (or temporarily `ALTER TABLE table DISABLE TRIGGER name;` during a one-off migration, then re-enable).

---

## 7. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Forgetting `RETURN NEW;` in a `BEFORE INSERT/UPDATE` trigger | Rows silently fail to insert or update (`INSERT 0 0`) | Always `RETURN NEW;` in `BEFORE INSERT/UPDATE` (`RETURN OLD;` in `BEFORE DELETE`) |
| Putting an `UPDATE same_table` inside an `AFTER UPDATE` trigger | `ERROR: stack depth limit exceeded` (infinite recursion) | Modify `NEW.col := ...` in a **`BEFORE`** trigger instead |
| Auditing in a `BEFORE` trigger | Logs changes that later fail constraints or get altered by another trigger | Always put audit logging in an **`AFTER`** trigger |
| Calling `current_setting('app.user_id')` without `, true` | `ERROR: unrecognized configuration parameter "app.user_id"` for psql users | Always pass `true`: `current_setting('app.user_id', true)` |
| Triggering `updated_at` without a no-op check | No-op updates falsely bump `updated_at` and clutter `audit_log` | Add `WHEN (OLD IS DISTINCT FROM NEW)`, or check inside the function on tables with generated columns |
| `WHEN (OLD IS DISTINCT FROM NEW)` on a table with a generated column | `ERROR: BEFORE trigger's WHEN condition cannot reference NEW generated columns` | Compare `to_jsonb(NEW) - 'col'` with `to_jsonb(OLD) - 'col'` inside the function (section 2.1) |
| Expecting `audit_log` to keep rows when a transaction rolls back | Audit row disappears on `ROLLBACK` | Triggers share the outer transaction (that's usually what you want — rolled-back changes didn't happen!) |
| Heavy logic / `REFRESH MATERIALIZED VIEW` inside a row trigger | Bulk updates become 100× slower | Keep triggers tiny; offload heavy work to async jobs or `LISTEN/NOTIFY` |

---

## 8. Exercises

Make sure migration 015 is applied. Wrap test writes in `BEGIN … ROLLBACK` so the seed stays clean.

**Q1.** Inside `BEGIN … ROLLBACK`, set `SET LOCAL app.user_id = 'admin:rahim'`, update `KIT-MUG-350`'s price to `15.00`, then update its stock to `100`. Query `shop.audit_log` to verify both changes were logged with `old_data` and `new_data`.

**Q2.** Inside `BEGIN … ROLLBACK`, run a no-op update `UPDATE shop.products SET price = price WHERE sku = 'KIT-MUG-350';`. Verify that `updated_at` did **not** change and `shop.audit_log` gained **0** rows.

**Q3.** Write a query against `shop.audit_log` (after making 2 price changes inside a transaction) that shows only the **changed fields** between `old_data` and `new_data` for `UPDATE` rows on `products` (hint: compare `old_data->>'price'` vs `new_data->>'price'`, or use `jsonb_each(new_data)`).

**Q4.** Inside `BEGIN … ROLLBACK`, create a `BEFORE INSERT OR UPDATE` trigger on `shop.customers` that normalizes `NEW.email := lower(trim(NEW.email))`. Test inserting `'  NewUser@Mail.COM  '` and verify what gets stored.

**Q5.** Prove the `RETURN NULL` trap: inside `BEGIN … ROLLBACK`, create a `BEFORE INSERT` trigger on a scratch temp table `t(x int)` that returns `NULL` when `NEW.x < 0` and `RETURN NEW` otherwise. Insert `(-5)` and `(10)` — which row gets stored?

**Q6.** Explain why `shop.log_audit()` checks `current_setting('app.user_id', true)` instead of just using `current_user`. What does `true` do as the second argument?

**Q7.** A teammate attaches an `AFTER UPDATE` trigger to `shop.products` that runs `UPDATE shop.products SET updated_at = now() WHERE id = NEW.id;`. What happens the first time someone updates a product, and how do you fix it?

**Q8.** If you insert a product, see the new row in `shop.audit_log` inside the same transaction, and then run `ROLLBACK`, is the row still in `shop.audit_log`? Why or why not?

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
BEGIN;

SET LOCAL app.user_id = 'admin:rahim';

UPDATE shop.products SET price = 15.00 WHERE sku = 'KIT-MUG-350';
UPDATE shop.products SET stock = 100   WHERE sku = 'KIT-MUG-350';

SELECT id, action, changed_by,
       old_data->>'price' AS old_price, new_data->>'price' AS new_price,
       old_data->>'stock' AS old_stock, new_data->>'stock' AS new_stock
FROM   shop.audit_log
WHERE  table_name = 'products'
ORDER  BY id;

ROLLBACK;
```

**A2.**
```sql
BEGIN;

SELECT updated_at FROM shop.products WHERE sku = 'KIT-MUG-350';
UPDATE shop.products SET price = price WHERE sku = 'KIT-MUG-350';
SELECT updated_at FROM shop.products WHERE sku = 'KIT-MUG-350';  -- identical!

SELECT count(*) FROM shop.audit_log;                              -- 0 new rows!

ROLLBACK;
```

**A3.**
```sql
SELECT a.id, a.record_id, a.changed_by,
       n.key AS changed_column,
       a.old_data ->> n.key AS old_val,
       n.value #>> '{}'     AS new_val
FROM   shop.audit_log a
CROSS  JOIN LATERAL jsonb_each(a.new_data) AS n(key, value)
WHERE  a.table_name = 'products'
  AND  a.action = 'UPDATE'
  AND  a.old_data -> n.key IS DISTINCT FROM n.value
ORDER  BY a.id, n.key;
```

**A4.**
```sql
BEGIN;

CREATE OR REPLACE FUNCTION shop.normalize_customer_email()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    NEW.email := lower(trim(NEW.email));
    RETURN NEW;
END;
$$;

CREATE TRIGGER customers_normalize_email_trg
    BEFORE INSERT OR UPDATE OF email ON shop.customers
    FOR EACH ROW
    EXECUTE FUNCTION shop.normalize_customer_email();

INSERT INTO shop.customers (email, full_name)
VALUES ('  NewUser@Mail.COM  ', 'Test User')
RETURNING email;
-- newuser@mail.com

ROLLBACK;
```

**A5.**
```sql
BEGIN;

CREATE TEMP TABLE t (x int);

CREATE OR REPLACE FUNCTION pg_temp.skip_negatives()
RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.x < 0 THEN
        RETURN NULL;   -- silently skips the row!
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER t_skip_neg_trg
    BEFORE INSERT ON t
    FOR EACH ROW
    EXECUTE FUNCTION pg_temp.skip_negatives();

INSERT INTO t VALUES (-5), (10);
SELECT * FROM t;
-- Only 10 is stored!

ROLLBACK;
```

**A6.** Web apps connect through a single shared DB role (`shopnest_app`), so `current_user` alone would always say `shopnest_app` regardless of which human admin clicked the button. Having the app run `SET LOCAL app.user_id = 'admin:sadia'` inside the request's transaction lets the trigger record the real actor. Passing `true` (`missing_ok = true`) tells PostgreSQL to return `NULL` instead of raising an error when `app.user_id` wasn't set (e.g., manual `psql` sessions).

**A7.** **Infinite recursion** (`ERROR: stack depth limit exceeded`) — the `UPDATE` inside the trigger fires the `AFTER UPDATE` trigger again forever. Fix: use a **`BEFORE UPDATE`** trigger that assigns `NEW.updated_at := now(); RETURN NEW;` without running a second `UPDATE`.

**A8.** **No** — the audit row disappears on `ROLLBACK`. Triggers run inside the same transaction as the triggering statement, so when the product insert rolls back, the audit row rolls back too (which is accurate: the product was never actually inserted!).

</details>

---

## Summary

- PostgreSQL triggers have two parts: a reusable **`RETURNS trigger` function** and a **`CREATE TRIGGER`** binding it to a table.
- **`BEFORE`** triggers can modify `NEW` (always `RETURN NEW;`) or cancel a write (`RETURN NULL;`) — ideal for **`updated_at`** and input normalization.
- **`AFTER`** triggers run once constraints have passed (`RETURN NULL;`) — ideal for **`shop.audit_log`**.
- Use **`WHEN (OLD IS DISTINCT FROM NEW)`** so no-op updates don't bump `updated_at` or spam `audit_log`. On tables with **generated columns** (like `products.search_vec`) that `WHEN` is refused, so compare the rows inside the function, leaving the generated columns out.
- Pass the real application user into triggers with **`SET LOCAL app.user_id = '...'`** and read it safely with **`current_setting('app.user_id', true)`**.
- Keep triggers tiny, fast, and purely in-DB — never run `UPDATE same_table` inside an `AFTER UPDATE` trigger or call external APIs from a trigger.
- New in the schema: **migration 015** (`shop.audit_log`, `shop.set_updated_at()`, `shop.log_audit()`, and triggers on `products`, `orders`, `customers`). Add `shop.audit_log` to `TRUNCATE` in `seeds/001_seed_core.sql`.

**Next:** [Lesson 8.4: Error Handling in PL/pgSQL](4_error_handling_plpgsql.md). Handling a payment failure safely — `EXCEPTION WHEN`, `SQLSTATE` / `SQLERRM`, `GET STACKED DIAGNOSTICS`, custom `RAISE EXCEPTION USING ERRCODE`, and how `EXCEPTION` blocks create hidden savepoints.
