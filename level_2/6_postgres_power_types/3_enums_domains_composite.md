# Lesson 6.3: Enums, Domains & Composite Types

> **Level:** Intermediate · **Time:** about 75 minutes · **Needs:** Lessons 3.2 (foreign keys), 3.3 (constraints), 6.2 (arrays)

## What you'll learn

1. Three ways to restrict a column to a fixed list: **`CHECK`, `ENUM`, lookup table**
2. **ENUMs:** what's good about them (lifecycle ordering, 4 bytes) and the pain (no removing values, text-parameter errors, `ADD VALUE` inside transactions)
3. **Lookup tables:** labels, ordering and flags as data, and why ShopNest moves `orders.status` to one (**migration 008**)
4. **Domains:** a named type with rules attached (`email_address`, `sku_code`, `money_amount`), written once and reused everywhere
5. Changing domain rules safely with **`NOT VALID` / `VALIDATE`**
6. **Composite types:** a postal address as one value, the `(col).field` syntax, and the **`IS NULL` trap**
7. Every table is also a composite type
8. A decision guide: which tool for which job

> 🔄 This lesson adds **migration 008** (section 3). The other labs create scratch objects and clean up after themselves (section 2 drops its objects at the end; sections 4 and 5 run inside `BEGIN … ROLLBACK`).

---

## 1. The ShopNest problem

Since Lesson 3.3, order status has been protected by a `CHECK`:

```sql
CONSTRAINT orders_status_chk
  CHECK (status IN ('pending', 'paid', 'shipped', 'delivered', 'cancelled', 'refunded'))
```

It works, but the team keeps running into its limits:

| Request | Problem with the CHECK |
|---|---|
| "Sort the orders report by **lifecycle** (pending → paid → shipped …)" | Text sorts alphabetically: `cancelled, delivered, paid, pending, shipped` |
| "Show 'On the way' instead of `shipped` in the app, in English and Bangla" | Labels live in app code, duplicated in 3 places (Lesson 5.4 used `CASE`) |
| "Which statuses are **final**, i.e. no more changes allowed?" | Hard-coded lists everywhere: `status IN ('delivered', 'cancelled', 'refunded')` |
| "Add an `on_hold` status for payment checks" | Drop the CHECK and re-create it with one more value |

And the same rules are copied all over the schema: the email regex on `customers`, the SKU regex on `products`, `>= 0` on every money column. Next month, a `supplier_prices` table will need them all again.

Here's the alphabetical-sort problem:

```sql
SELECT status, count(*) FROM orders GROUP BY status ORDER BY status;
```

```
  status   | count
-----------+-------
 cancelled |     1
 delivered |     4
 paid      |     3
 pending   |     2
 shipped   |     2
```

---

## 2. ENUM types

An **ENUM** is a type whose values are a fixed, **ordered** list of labels.

Try it on a copy of the orders. Run this lab **without** `BEGIN` (autocommit), because Pain 2 below depends on it. Section 2 ends with a cleanup.

```sql
CREATE TYPE shop.order_status AS ENUM
    ('pending', 'paid', 'shipped', 'delivered', 'cancelled', 'refunded');

CREATE TABLE lab_orders AS
    SELECT id, customer_id, status, total_amount, placed_at FROM orders;

ALTER TABLE lab_orders
    ALTER COLUMN status TYPE order_status USING status::order_status;
ALTER TABLE lab_orders ALTER COLUMN status SET DEFAULT 'pending';
```

### The good parts

**Values sort in the order you declared them**, not alphabetically:

```sql
SELECT status, count(*) FROM lab_orders GROUP BY status ORDER BY status;
```

```
  status   | count
-----------+-------
 pending   |     2
 paid      |     3
 shipped   |     2
 delivered |     4
 cancelled |     1
```

So you can compare positions. "Everything before delivered":

```sql
SELECT id, status FROM lab_orders WHERE status < 'delivered' ORDER BY id;
```

```
 id | status
----+---------
  5 | shipped
  6 | shipped
  7 | paid
  8 | paid
  9 | pending
 11 | pending
 12 | paid
```

PostgreSQL can also list the values for you:

```sql
SELECT enum_range(NULL::order_status), enum_first(NULL::order_status), enum_last(NULL::order_status);
```

```
                     enum_range                      | enum_first | enum_last
-----------------------------------------------------+------------+-----------
 {pending,paid,shipped,delivered,cancelled,refunded} | pending    | refunded
```

An enum value takes **4 bytes**, whatever the label length (`'pending'` as text takes 11). Invalid values are rejected, and the error says exactly what was wrong:

```sql
INSERT INTO lab_orders VALUES (99, 1, 'Paid', 1, now());
-- ERROR:  invalid input value for enum order_status: "Paid"
INSERT INTO lab_orders VALUES (99, 1, 'paid ', 1, now());
-- ERROR:  invalid input value for enum order_status: "paid "
```

### Pain 1: an enum isn't text

```sql
PREPARE q(text) AS SELECT count(*) FROM lab_orders WHERE status = $1;
```

```
ERROR:  operator does not exist: order_status = text
HINT:  No operator matches the given name and argument types. You might need to add explicit type casts.
```

`WHERE status = 'paid'` works, because the untyped literal becomes an `order_status`. But your app's driver often sends parameters **typed as text**, and then the comparison fails. Text functions don't work either:

```sql
SELECT count(*) FROM lab_orders WHERE status LIKE 'p%';
-- ERROR:  operator does not exist: order_status ~~ unknown
SELECT upper(status) FROM lab_orders;
-- ERROR:  function upper(order_status) does not exist
```

The fix is a cast in every such query: `status = $1::order_status`, or `status::text LIKE 'p%'`. Many ORMs need extra configuration to understand enum types.

### Pain 2: adding a value inside a transaction

```sql
BEGIN;
ALTER TYPE order_status ADD VALUE 'on_hold' AFTER 'paid';
UPDATE lab_orders SET status = 'on_hold' WHERE id = 7;
```

```
ERROR:  unsafe use of new value "on_hold" of enum type order_status
HINT:  New enum values must be committed before they can be used.
```

```sql
ROLLBACK;   -- the failed transaction must be ended; this also undoes the ADD VALUE
```

Our migrations run as **one transaction** (`psql -1`). A migration that adds an enum value **and** uses it (an `UPDATE`, a `DEFAULT`, a backfill) fails. You have to split it into two migrations: add the value, commit, then use it. In autocommit mode (no `BEGIN`), the same two statements work, because the `ALTER TYPE` commits by itself first:

```sql
ALTER TYPE order_status ADD VALUE 'on_hold' AFTER 'paid';
UPDATE lab_orders SET status = 'on_hold' WHERE id = 7;     -- UPDATE 1
```

`ADD VALUE` can place the value anywhere with `BEFORE` / `AFTER`, and `IF NOT EXISTS` makes it re-runnable:

```sql
ALTER TYPE order_status ADD VALUE IF NOT EXISTS 'on_hold';
-- NOTICE:  enum label "on_hold" already exists, skipping
```

### Pain 3: you can't remove a value

```sql
ALTER TYPE order_status DROP VALUE 'refunded';
-- ERROR:  syntax error at or near "VALUE"
```

**There's no `DROP VALUE`.** Renaming is supported (PG 10+), and it's instant because rows store an internal reference, not the label:

```sql
ALTER TYPE order_status RENAME VALUE 'cancelled' TO 'canceled';
```

To *remove* a value, you build a new type and convert the column to it, which is a full table rewrite. I tested this procedure on a scratch table (the steps run in one transaction, so a mistake leaves nothing half-done):

```sql
BEGIN;
CREATE TYPE order_status_new AS ENUM
    ('pending', 'paid', 'on_hold', 'shipped', 'delivered', 'canceled');   -- no 'refunded' (and 'cancelled' was renamed above)

ALTER TABLE lab_orders ALTER COLUMN status DROP DEFAULT;                    -- (1)
ALTER TABLE lab_orders ALTER COLUMN status
    TYPE order_status_new USING status::text::order_status_new;             -- (2)
ALTER TABLE lab_orders ALTER COLUMN status SET DEFAULT 'pending';

DROP TYPE order_status;
ALTER TYPE order_status_new RENAME TO order_status;
COMMIT;
```

Each step exists because skipping it failed:

| Skipped | Error |
|---|---|
| (1) drop the default first | `default for column "status" cannot be cast automatically to type order_status_new` |
| `::text` in the middle of (2) | `cannot cast type order_status to order_status_new` (no direct cast between two enums) |
| Rows still using the removed value | `invalid input value for enum …: "cancelled"`: fix the data first |
| `DROP TYPE` while a column uses it | `cannot drop type order_status because other objects depend on it` |

And you repeat it for **every table** that uses the type, while holding a heavy lock on each one.

Clean up the lab:

```sql
DROP TABLE lab_orders;
DROP TYPE order_status;
```

> 💡 **Where enums shine:** a short, truly fixed list that is **never removed from**, needs **no extra data** (labels, flags), and benefits from **ordering**. Examples: `log_level` (`debug < info < warn < error`), `day_part`, `size` (`xs < s < m < l < xl`). For business states that product people change, use a lookup table.

---

## 3. Lookup tables: ShopNest's choice for order status

A **lookup table** stores the allowed values as **rows**, and a foreign key does the restricting. Everything the team asked for in section 1 becomes a column.

Create `migrations/008_order_statuses.sql`:

```sql
-- migrations/008_order_statuses.sql
-- Order statuses become data: labels, lifecycle order and flags in one place.
CREATE TABLE shop.order_statuses (
    code       text     PRIMARY KEY
                        CONSTRAINT order_statuses_code_chk CHECK (code ~ '^[a-z]+(_[a-z]+)*$'),
    label      text     NOT NULL,
    sort_order smallint NOT NULL UNIQUE,
    is_final   boolean  NOT NULL DEFAULT false,
    is_active  boolean  NOT NULL DEFAULT true
);

INSERT INTO shop.order_statuses (code, label, sort_order, is_final) VALUES
    ('pending',   'Awaiting payment',     10, false),
    ('paid',      'Preparing your order', 20, false),
    ('shipped',   'On the way',           30, false),
    ('delivered', 'Delivered',            40, true),
    ('cancelled', 'Cancelled',            50, true),
    ('refunded',  'Refunded',             60, true);

-- The FK replaces the CHECK from migration 004.
ALTER TABLE shop.orders DROP CONSTRAINT orders_status_chk;

ALTER TABLE shop.orders
    ADD CONSTRAINT orders_status_fkey
    FOREIGN KEY (status) REFERENCES shop.order_statuses (code)
    ON UPDATE CASCADE ON DELETE RESTRICT;
```

```bash
psql -h localhost -U shopnest_app -d shopnest_dev \
     -v ON_ERROR_STOP=1 -1 -f migrations/008_order_statuses.sql
```

Some choices to notice:

- **The key is the readable `code`** (`'paid'`), not a numeric ID. `orders.status` stays a text column with the same values, so **every query from earlier lessons still works unchanged**, and the data is readable without a join.
- `sort_order` uses gaps (10, 20, 30) so a new status can go **between** two others without renumbering.
- **Statuses are reference data, so they live in the migration, not in a seed.** `reset.sh` truncates orders but never touches `order_statuses`.
- `ON UPDATE CASCADE` makes renaming a code safe (shown below).

> 💡 The FK has no index on `orders.status`. Lesson 3.2 said "index your FK columns", but that matters when **parent** rows get deleted or updated often. Statuses almost never change. Lesson 9.2 shows a better index for status queries (a partial index on `status = 'pending'`).

### What the team gets

**Labels and lifecycle order**, with no `CASE` in every query:

```sql
SELECT s.label, count(o.id) AS orders
FROM   order_statuses s
LEFT   JOIN orders o ON o.status = s.code
GROUP  BY s.code, s.label, s.sort_order
ORDER  BY s.sort_order;
```

```
        label         | orders
----------------------+--------
 Awaiting payment     |      2
 Preparing your order |      3
 On the way           |      2
 Delivered            |      4
 Cancelled            |      1
 Refunded             |      0
```

The `LEFT JOIN` from the lookup table shows **unused** statuses too (`Refunded | 0`), which a `GROUP BY` on orders alone could never do.

**Business rules as data:** "open orders" is no longer a hard-coded list:

```sql
SELECT o.id, o.status
FROM   orders o JOIN order_statuses s ON s.code = o.status
WHERE  NOT s.is_final
ORDER  BY o.id;
-- 5 shipped, 6 shipped, 7 paid, 8 paid, 9 pending, 11 pending, 12 paid
```

**Invalid values are still rejected**:

```sql
UPDATE orders SET status = 'Paid' WHERE id = 7;
```

```
ERROR:  insert or update on table "orders" violates foreign key constraint "orders_status_fkey"
DETAIL:  Key (status)=(Paid) is not present in table "order_statuses".
```

**Adding a status is an `INSERT`, and you can use it in the same transaction** (compare enum Pain 2):

```sql
BEGIN;
INSERT INTO order_statuses (code, label, sort_order) VALUES ('on_hold', 'On hold (payment check)', 25);
UPDATE orders SET status = 'on_hold' WHERE id = 8 RETURNING id, status;
--  8 | on_hold
ROLLBACK;
```

**Renaming cascades** to every order:

```sql
BEGIN;
UPDATE order_statuses SET code = 'canceled' WHERE code = 'cancelled';
SELECT id, status FROM orders WHERE id = 10;
--  10 | canceled
ROLLBACK;
```

**Deleting is protected while the status is in use, and allowed when it isn't:**

```sql
DELETE FROM order_statuses WHERE code = 'cancelled';
-- ERROR:  update or delete on table "order_statuses" violates foreign key constraint "orders_status_fkey" on table "orders"
-- DETAIL:  Key (code)=(cancelled) is still referenced from table "orders".
```

**Text parameters just work**, because the column is text:

```sql
PREPARE q(text) AS SELECT count(*) FROM orders WHERE status = $1;
EXECUTE q('paid');   -- 3
```

### ⚠️ Trap: `is_active = false` doesn't stop anything

"Retire `refunded`, so no new orders can get it":

```sql
BEGIN;
UPDATE order_statuses SET is_active = false WHERE code = 'refunded';
UPDATE orders SET status = 'refunded' WHERE id = 10 RETURNING id, status;
--  10 | refunded       ← accepted!
ROLLBACK;
```

**A foreign key only checks that the key exists.** It knows nothing about other columns in the parent row. `is_active` is just information until you enforce it: in the app (only offer active statuses in the dropdown), or in the database with a trigger (Lesson 8.3). The flag is still useful: old orders keep a valid status, and new ones can't pick it in the UI.

### CHECK vs ENUM vs lookup table

| | `CHECK (x IN …)` | `ENUM` | Lookup table + FK |
|---|---|---|---|
| Add a value | drop and re-create the CHECK | `ALTER TYPE … ADD VALUE` (**can't use it in the same transaction**) | `INSERT` |
| Remove a value | re-create the CHECK | ❌ new type + rewrite every table | `DELETE` (blocked while in use) |
| Rename a value | update data + re-create the CHECK | `RENAME VALUE` (instant) | `UPDATE` + `ON UPDATE CASCADE` |
| Custom order | ❌ (needs `CASE`) | ✅ declaration order | ✅ `sort_order` column |
| Labels, flags, extra data | ❌ | ❌ | ✅ any columns |
| List the values for a UI dropdown | parse the constraint 😬 | `enum_range()` | `SELECT * FROM order_statuses` |
| Text parameters, `LIKE`, ORMs | ✅ | ⚠️ needs casts | ✅ |
| Storage per row | text | 4 bytes | text (or a small int ID) |
| Same list used by many tables | copy the CHECK | ✅ one type | ✅ one table |

**Rule of thumb:** use **CHECK** for a tiny list used in one column that rarely changes. Use **ENUM** for a fixed, ordered list with no extra data and no removals. Use a **lookup table** for business states and categories: anything with labels, flags, or that product people will change.

---

## 4. Domains: reusable rules

A **domain** is an existing type plus constraints, with a name. Define the rule once and use the domain as a column type anywhere.

Follow along in a transaction:

```sql
BEGIN;

CREATE DOMAIN email_address AS text
    CONSTRAINT email_address_format_chk CHECK (VALUE ~ '^[^@\s]+@[^@\s]+\.[^@\s]+$');

CREATE DOMAIN sku_code AS text
    CONSTRAINT sku_code_format_chk CHECK (VALUE ~ '^[A-Z0-9]+(-[A-Z0-9]+)*$');

CREATE DOMAIN money_amount AS numeric(12,2)
    CONSTRAINT money_amount_non_negative_chk CHECK (VALUE >= 0);

CREATE DOMAIN currency_code AS text
    CONSTRAINT currency_code_format_chk CHECK (VALUE ~ '^[A-Z]{3}$');
```

Inside the check, `VALUE` means "the value being checked". They're the same regexes as migration 004's table CHECKs, now with names. List them with `\dD`:

```
 Schema |     Name      |     Type      | ... |                       Check
--------+---------------+---------------+-----+----------------------------------------------------
 shop   | currency_code | text          |     | CHECK (VALUE ~ '^[A-Z]{3}$'::text)
 shop   | email_address | text          |     | CHECK (VALUE ~ '^[^@\s]+@[^@\s]+\.[^@\s]+$'::text)
 shop   | money_amount  | numeric(12,2) |     | CHECK (VALUE >= 0::numeric)
 shop   | sku_code      | text          |     | CHECK (VALUE ~ '^[A-Z0-9]+(-[A-Z0-9]+)*$'::text)
```

The new supplier price list (from Lesson 6.1's feed) uses them, and its definition reads like documentation:

```sql
CREATE TABLE supplier_prices (
    supplier      text          NOT NULL,
    sku           sku_code      NOT NULL,
    cost          money_amount  NOT NULL,
    currency      currency_code NOT NULL DEFAULT 'USD',
    contact_email email_address,
    PRIMARY KEY (supplier, sku)
);

INSERT INTO supplier_prices VALUES ('DhakaCrafts', 'KIT-MUG-350', 6.20, 'USD', 'sales@dhakacrafts.example');
```

Every rule is enforced with no table CHECKs at all:

```sql
INSERT INTO supplier_prices VALUES ('DhakaCrafts', 'kit-jar-gls', 3.10, 'USD', NULL);
-- ERROR:  value for domain sku_code violates check constraint "sku_code_format_chk"
INSERT INTO supplier_prices VALUES ('DhakaCrafts', 'KIT-JAR-GLS', -3.10, 'USD', NULL);
-- ERROR:  value for domain money_amount violates check constraint "money_amount_non_negative_chk"
INSERT INTO supplier_prices VALUES ('DhakaCrafts', 'KIT-JAR-GLS', 3.10, 'usd', NULL);
-- ERROR:  value for domain currency_code violates check constraint "currency_code_format_chk"
INSERT INTO supplier_prices VALUES ('NorthLoom', 'TEX-CUS-CTN', 4.10, 'USD', 'not-an-email');
-- ERROR:  value for domain email_address violates check constraint "email_address_format_chk"
```

The base type's behaviour comes along too: `money_amount` is `numeric(12,2)`, so `4.105` is stored as `4.11`.

> ⚠️ **Domain errors don't show the row.** A table CHECK reports `DETAIL: Failing row contains (…)`. A domain error names only the domain and its constraint, not the column, the row or the value. In a 10,000-row import that makes debugging harder. Good constraint names (`sku_code_format_chk`, not the default `sku_code_check`) help a lot.

### Domains work everywhere a type does

```sql
SELECT 'x@y.io'::email_address, pg_typeof('x@y.io'::email_address);
-- x@y.io | email_address
SELECT 'nope'::email_address;
-- ERROR:  value for domain email_address violates check constraint "email_address_format_chk"
```

A function that **returns** a domain gets its output checked:

```sql
CREATE FUNCTION normalize_sku(raw text) RETURNS sku_code
LANGUAGE sql AS $$ SELECT upper(btrim(raw)) $$;

SELECT normalize_sku('  kit-mug-350 ');    -- KIT-MUG-350
SELECT normalize_sku('kit mug');
-- ERROR:  value for domain sku_code violates check constraint "sku_code_format_chk"
```

Lesson 6.2's gallery rule as a reusable **array domain**:

```sql
CREATE DOMAIN image_list AS text[]
    CHECK (cardinality(VALUE) <= 8 AND array_position(VALUE, NULL) IS NULL);

SELECT ARRAY['a', NULL]::image_list;
-- ERROR:  value for domain image_list violates check constraint "image_list_check"
```

(Without a name, the constraint gets the default name `image_list_check`. Name your constraints.)

### ⚠️ Trap: arithmetic drops the domain

```sql
SELECT 5::money_amount - 10 AS result, pg_typeof(5::money_amount - 10);
```

```
 result | pg_typeof
--------+-----------
  -5.00 | numeric
```

Operators work on the **base type**, so the result is plain `numeric` and nothing is checked. The rule is enforced again only when the value is **stored** in a domain column (or cast to the domain). That's usually what you want: intermediate results may be negative, and only what's saved must be valid.

### ⚠️ Trap: `NOT NULL` on a domain doesn't mean the value is never NULL

```sql
CREATE DOMAIN nn_text AS text NOT NULL;
CREATE TABLE t_nn (id int, v nn_text);

INSERT INTO t_nn VALUES (1, NULL);
-- ERROR:  domain nn_text does not allow null values

SELECT a.id, b.v, pg_typeof(b.v)
FROM  (VALUES (1), (3)) a(id) LEFT JOIN t_nn b ON b.id = a.id;
```

```
 id | v | pg_typeof
----+---+-----------
  1 | ∅ | nn_text
  3 | ∅ | nn_text
```

The outer join produces NULLs of type `nn_text` anyway. The PostgreSQL docs recommend putting **`NOT NULL` on the column**, not in the domain, and keeping domains for value rules (formats, ranges). `supplier_prices` above does exactly that.

### Changing a domain's rules: `NOT VALID` and `VALIDATE`

New business rule: "a cost of 0 is a data-entry mistake, so costs must be **positive**." One `ALTER DOMAIN` changes the rule for **every column in every table** using `money_amount`. PostgreSQL first checks all existing data:

```sql
INSERT INTO supplier_prices VALUES ('NorthLoom', 'TEX-NAP-LIN', 0, 'USD', NULL);

ALTER DOMAIN money_amount ADD CONSTRAINT money_amount_positive_chk CHECK (VALUE > 0);
-- ERROR:  column "cost" of table "supplier_prices" contains values that violate the new constraint
```

To enforce the rule **for new data now** and fix the old data later, add it as `NOT VALID`:

```sql
ALTER DOMAIN money_amount ADD CONSTRAINT money_amount_positive_chk CHECK (VALUE > 0) NOT VALID;

INSERT INTO supplier_prices VALUES ('NorthLoom', 'TEX-THR-WOL', 0, 'USD', NULL);
-- ERROR:  value for domain money_amount violates check constraint "money_amount_positive_chk"

ALTER DOMAIN money_amount VALIDATE CONSTRAINT money_amount_positive_chk;
-- ERROR:  column "cost" of table "supplier_prices" contains values that violate the new constraint

UPDATE supplier_prices SET cost = 0.01 WHERE cost = 0;      -- (really: ask the supplier)
ALTER DOMAIN money_amount VALIDATE CONSTRAINT money_amount_positive_chk;   -- succeeds
```

Lesson 12.4 uses the same `NOT VALID` → fix → `VALIDATE` pattern for table constraints on large tables.

```sql
ROLLBACK;
```

> 🧭 **Should ShopNest convert existing columns to domains?** For **new** tables, yes: `supplier_prices` shows the benefit. For existing ones, `ALTER COLUMN email TYPE email_address` works but checks every row while holding a lock, and the existing named table CHECKs already do the job. A good team rule is "new tables use the domains", with no big-bang conversion. Remember that a domain is one shared definition: changing `email_address` later affects every table that uses it, which is both the point and the risk.

---

## 5. Composite types

A **composite type** groups several fields into one value, like a struct:

```sql
BEGIN;

CREATE TYPE postal_address AS (
    line1        text,
    line2        text,
    city         text,
    postal_code  text,
    country_code text
);

CREATE TABLE lab_shipments (
    order_id bigint PRIMARY KEY REFERENCES orders (id),
    ship_to  postal_address NOT NULL,
    CONSTRAINT lab_shipments_country_chk CHECK ((ship_to).country_code ~ '^[A-Z]{2}$')
);

INSERT INTO lab_shipments VALUES
  (5, ROW('House 12, Road 5', 'Dhanmondi', 'Dhaka', '1205', 'BD')),
  (6, ROW('22 Station Road', NULL, 'Chattogram', '4000', 'BD')),
  (8, ROW('Flat 3B, 9 Gulshan Ave', NULL, 'Dhaka', '1212', 'BD'));

SELECT * FROM lab_shipments ORDER BY order_id;
```

```
 order_id |                   ship_to
----------+----------------------------------------------
        5 | ("House 12, Road 5",Dhanmondi,Dhaka,1205,BD)
        6 | ("22 Station Road",,Chattogram,4000,BD)
        8 | ("Flat 3B, 9 Gulshan Ave",,Dhaka,1212,BD)
```

The text form is `(f1,f2,…)`: an empty spot is NULL, and fields containing commas or spaces are quoted. A composite type **can't have constraints itself**. Put CHECKs on the column (as above) or wrap it in a domain.

### Reading fields: the parentheses matter

```sql
SELECT order_id, ship_to.city FROM lab_shipments;
```

```
ERROR:  missing FROM-clause entry for table "ship_to"
```

`ship_to.city` looks like *table*.column to PostgreSQL. **Wrap the composite in parentheses:**

```sql
SELECT order_id, (ship_to).city FROM lab_shipments ORDER BY order_id;
SELECT s.order_id, (s.ship_to).city, (s.ship_to).postal_code FROM lab_shipments s ORDER BY 1;
```

```
 order_id |    city    | postal_code
----------+------------+-------------
        5 | Dhaka      | 1205
        6 | Chattogram | 4000
        8 | Dhaka      | 1212
```

`(ship_to).*` expands every field into its own column:

```sql
SELECT order_id, (ship_to).* FROM lab_shipments ORDER BY order_id;
```

```
 order_id |         line1          |   line2   |    city    | postal_code | country_code
----------+------------------------+-----------+------------+-------------+--------------
        5 | House 12, Road 5       | Dhanmondi | Dhaka      | 1205        | BD
        6 | 22 Station Road        | ∅         | Chattogram | 4000        | BD
        8 | Flat 3B, 9 Gulshan Ave | ∅         | Dhaka      | 1212        | BD
```

**Updating one field** uses the opposite rule: in `SET` you must **not** use parentheses:

```sql
UPDATE lab_shipments SET ship_to.line2 = 'Agrabad' WHERE order_id = 6 RETURNING ship_to;
-- ("22 Station Road",Agrabad,Chattogram,4000,BD)

UPDATE lab_shipments SET (ship_to).line2 = 'Agrabad' WHERE order_id = 6;
-- ERROR:  syntax error at or near "."
```

### ⚠️ The `IS NULL` trap

For a row value, the SQL standard defines:

- `row IS NULL` is true when **every** field is NULL.
- `row IS NOT NULL` is true when **every** field is non-NULL.

So a row with **some** NULL fields is **neither**:

```sql
SELECT ROW('a', NULL) IS NULL        AS is_null,
       ROW('a', NULL) IS NOT NULL    AS is_not_null,
       NOT (ROW('a', NULL) IS NULL)  AS not_is_null;
```

```
 is_null | is_not_null | not_is_null
---------+-------------+-------------
 f       | f           | t
```

On real data (after the update above, order 6 has a `line2` but order 8 doesn't):

```sql
SELECT order_id,
       ship_to IS NULL              AS is_null,
       ship_to IS NOT NULL          AS is_not_null,
       ship_to IS DISTINCT FROM NULL AS has_value
FROM   lab_shipments ORDER BY 1;
```

```
 order_id | is_null | is_not_null | has_value
----------+---------+-------------+-----------
        5 | f       | t           | t
        6 | f       | t           | t
        8 | f       | f           | t
```

**Order 8 has an address, but `ship_to IS NOT NULL` is false**, just because `line2` is empty. A "shipments with an address" report using `IS NOT NULL` silently drops it. Use `NOT (x IS NULL)` or `x IS DISTINCT FROM NULL` for "has a value", or better, test the specific field you care about: `(ship_to).line1 IS NOT NULL`.

It also works the other way round. The column is declared `NOT NULL`, yet:

```sql
INSERT INTO lab_shipments VALUES (11, ROW(NULL, NULL, NULL, NULL, NULL));   -- accepted!
SELECT order_id, ship_to, ship_to IS NULL AS is_null FROM lab_shipments WHERE order_id = 11;
```

```
 order_id | ship_to | is_null
----------+---------+---------
       11 | (,,,,)  | t
```

The `NOT NULL` constraint only rejects a NULL **value** (`INSERT … VALUES (12, NULL)` fails), not a row whose fields are all NULL. If fields are required, write that explicitly:

```sql
CHECK ((ship_to).line1 IS NOT NULL AND (ship_to).city IS NOT NULL)
```

### More composite features

```sql
-- Add a field later (existing values get NULL for it)
ALTER TYPE postal_address ADD ATTRIBUTE phone text;
-- ("House 12, Road 5",Dhanmondi,Dhaka,1205,BD,)

-- To and from JSON (handy at API boundaries)
SELECT to_jsonb(ship_to) FROM lab_shipments WHERE order_id = 5;
-- {"city": "Dhaka", "line1": "House 12, Road 5", "line2": "Dhanmondi", "postal_code": "1205", "country_code": "BD"}
SELECT jsonb_populate_record(NULL::postal_address, '{"city":"Sylhet","country_code":"BD","zip":"3100"}');
-- (,,Sylhet,,BD)      ← unknown keys ("zip") are silently ignored

-- An index on one field
CREATE INDEX lab_shipments_city_idx ON lab_shipments (((ship_to).city));

-- Row comparisons: field by field, with the usual NULL rules
SELECT ROW(1, NULL) = ROW(1, NULL);                      -- ∅ (unknown)
SELECT ROW(1, NULL) IS NOT DISTINCT FROM ROW(1, NULL);   -- t

ROLLBACK;
```

### Every table is a composite type

You've already used composites without knowing it. Creating a table also creates a composite type with the same name and columns:

```sql
SELECT (c).full_name, pg_typeof(c) FROM customers c WHERE id = 1;
```

```
  full_name  | pg_typeof
-------------+-----------
 Rahim Uddin | customers
```

That's why `to_jsonb(c)` worked in Lesson 6.1, and row comparisons like `(price, id) > ($1, $2)` worked for keyset pagination in Lesson 2.5. In Lesson 8.1, functions will **return** `customers` or `SETOF customers` rows.

### Composite column vs separate columns vs JSONB

For storing a shipping address on an order, ShopNest will use **plain columns** (`ship_line1`, `ship_city`, …) or a **JSONB snapshot**, not a composite column:

| | Composite column | Separate columns | JSONB |
|---|---|---|---|
| Constraints per field | via column CHECKs on `(col).field` | ✅ simple | via CHECKs (Lesson 6.1) |
| Query syntax | `(col).field`, with traps | ✅ plain | `->>` |
| `IS NULL` behaviour | ⚠️ surprising | ✅ normal | normal |
| ORM / driver support | ⚠️ poor (often arrives as a string `"(…)"`) | ✅ | ✅ |
| Change the structure | `ALTER TYPE` (affects every user) | `ALTER TABLE` | nothing to change |

**Composite types shine as function return types and parameters** (Lesson 8), not so much as column types.

---

## 6. Decision guide

| You need… | Use |
|---|---|
| A short fixed list in one column, rarely changes | `CHECK (x IN (…))` |
| A fixed, **ordered** list with no extra data, never shrinks (log levels, sizes) | `ENUM` |
| Business states or categories with labels and flags that product people change | **Lookup table + FK** |
| The same format or range rule on many columns (emails, SKUs, money) | `DOMAIN` |
| A group of fields returned or passed together | Composite type (functions) |
| A group of fields stored on a row | Separate columns, or JSONB if it's variable or a snapshot |

---

## 7. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| ENUM for business states that change | Can't remove values; full rewrites to change the list | Lookup table |
| Comparing an enum with a text parameter | `operator does not exist: order_status = text` | `$1::order_status`, or `status::text = $1` |
| `ADD VALUE` and using it in one migration | `unsafe use of new value` | Split into two migrations |
| Enum swap without `DROP DEFAULT` / `::text::` | `default … cannot be cast` / `cannot cast type` | Follow the full procedure in section 2 |
| Relying on `is_active` in a lookup table | FK still accepts retired values | Enforce in the app or a trigger (Lesson 8.3) |
| Unnamed domain constraints | Errors say `…_check`, and no row is shown | `CONSTRAINT name_format_chk CHECK (…)` |
| `NOT NULL` inside a domain | NULLs still appear via outer joins | `NOT NULL` on the column |
| Expecting arithmetic to respect a domain | `5::money_amount - 10` = -5 | Checked only when stored or cast |
| `ALTER DOMAIN ADD CONSTRAINT` on dirty data | `contains values that violate the new constraint` | `NOT VALID` → fix the data → `VALIDATE` |
| `ship_to.city` | `missing FROM-clause entry for table "ship_to"` | `(ship_to).city` (but `SET ship_to.city = …` in UPDATE) |
| `composite IS NOT NULL` to mean "has a value" | False when **any** field is NULL | `x IS DISTINCT FROM NULL`, or test specific fields |
| `NOT NULL` on a composite column | `(,,,,)` is accepted | CHECK the required fields |

---

## 8. Exercises

Apply migration 008 and run `./seeds/reset.sh`. Wrap labs in `BEGIN … ROLLBACK`.

**Q1.** List all orders with their **customer-facing label**, sorted by **lifecycle**, then by order ID.

**Q2.** How many orders are still **open** (not final), and what's their total value? Use the lookup table, not a hard-coded list.

**Q3.** Add an `on_hold` status between `paid` and `shipped`, and move order 8 to it, **in one transaction** with the lookup table. Then explain what would happen if `orders.status` were an ENUM and you did the same in a migration run with `psql -1`.

**Q4.** Create a domain `phone_e164` with migration 004's phone rule. Show that `'+8801711000001'` passes, `'01711000001'` fails, and `NULL` is allowed.

**Q5.** Create a domain `percent` (`numeric(5,2)` between 0 and 100). Show that `50::percent + 60::percent` gives `110.00` without an error, and explain why. When *is* the rule enforced?

**Q6.** Re-create section 5's `lab_shipments` (3 rows). Count shipments per city, and list orders whose address has no `line2`.

**Q7.** With the same 3 rows, a colleague's report `SELECT count(*) FROM lab_shipments WHERE ship_to IS NOT NULL` says **1**. Explain why, and give two correct ways to count shipments that have an address.

**Q8.** Write the complete, safe procedure to remove `'refunded'` from the ENUM `order_status` used by `lab_orders.status` (which has a default). Explain why each step is needed.

**Q9. (Design)** Pick CHECK, ENUM, lookup table or domain for each, and justify in one line:
(a) payment methods (`card`, `bkash`, `nagad`, `cod`), where each has a display name and a fee percentage;
(b) `log_level` for an app log table (`debug < info < warn < error`);
(c) a Bangladeshi mobile number format used in 4 tables;
(d) `t_shirt_size` (`xs`…`xxl`), used to sort product variants.

**Q10.** Mark `refunded` as inactive, then show with one query which **existing** orders use inactive statuses. Why doesn't `is_active = false` stop new orders from getting `refunded`, and what would?

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
SELECT o.id, s.label, o.total_amount
FROM   orders o JOIN order_statuses s ON s.code = o.status
ORDER  BY s.sort_order, o.id;
```
```
 id |        label         | total_amount
----+----------------------+--------------
  9 | Awaiting payment     |        49.95
 11 | Awaiting payment     |        65.00
  7 | Preparing your order |        22.00
  8 | Preparing your order |       129.00
 12 | Preparing your order |        45.00
  5 | On the way           |        35.99
  6 | On the way           |        59.96
  1 | Delivered            |        25.00
  2 | Delivered            |        25.00
  3 | Delivered            |        40.00
  4 | Delivered            |        36.00
 10 | Cancelled            |        12.50
```

**A2.**
```sql
SELECT count(*) AS open_orders, sum(o.total_amount) AS open_value
FROM   orders o JOIN order_statuses s ON s.code = o.status
WHERE  NOT s.is_final;
```
```
 open_orders | open_value
-------------+------------
           7 |     406.90
```
If the business later decides `shipped` counts as final, you change **one row** in `order_statuses`, not every report.

**A3.**
```sql
BEGIN;
INSERT INTO order_statuses (code, label, sort_order)
VALUES ('on_hold', 'On hold (payment check)', 25);
UPDATE orders SET status = 'on_hold' WHERE id = 8 RETURNING id, status;
--  8 | on_hold
ROLLBACK;
```
`sort_order` 25 fits between 20 and 30 with no renumbering. With an ENUM, `ALTER TYPE order_status ADD VALUE 'on_hold' AFTER 'paid'` succeeds inside the transaction, but the following `UPDATE` fails with `unsafe use of new value "on_hold"… New enum values must be committed before they can be used`. With `psql -1`, the whole migration rolls back. You'd need two migrations: one that only adds the value, and one that uses it.

**A4.**
```sql
BEGIN;
CREATE DOMAIN phone_e164 AS text
    CONSTRAINT phone_e164_format_chk CHECK (VALUE ~ '^\+[1-9][0-9]{7,14}$');

SELECT '+8801711000001'::phone_e164;   -- +8801711000001
SELECT '01711000001'::phone_e164;
-- ERROR:  value for domain phone_e164 violates check constraint "phone_e164_format_chk"
SELECT NULL::phone_e164 IS NULL;       -- t
ROLLBACK;
```
NULL passes because a CHECK only fails on **false**, and `NULL ~ …` is unknown (Lesson 3.3). If the phone is required, put `NOT NULL` on the column.

**A5.**
```sql
BEGIN;
CREATE DOMAIN percent AS numeric(5,2)
    CONSTRAINT percent_range_chk CHECK (VALUE BETWEEN 0 AND 100);

SELECT 50::percent + 60::percent AS s, pg_typeof(50::percent + 60::percent);
--    s    | pg_typeof
--  110.00 | numeric
SELECT (50::percent + 60::percent)::percent;
-- ERROR:  value for domain percent violates check constraint "percent_range_chk"

CREATE TABLE lab_discounts (code text PRIMARY KEY, pct percent NOT NULL);
INSERT INTO lab_discounts VALUES ('EID10', 10);
UPDATE lab_discounts SET pct = pct * 20;
-- ERROR:  value for domain percent violates check constraint "percent_range_chk"
ROLLBACK;
```
`+` is defined on `numeric`, the base type, so the result is a plain `numeric` and no domain check runs. The rule is enforced when a value is **cast** to the domain or **stored** in a domain column (as the `UPDATE` shows).

**A6.**
```sql
SELECT (ship_to).city, count(*) FROM lab_shipments GROUP BY 1 ORDER BY 1;
-- Chattogram | 1
-- Dhaka      | 2

SELECT order_id FROM lab_shipments WHERE (ship_to).line2 IS NULL ORDER BY 1;
-- 6, 8
```
(Without section 5's update, order 6 also has no `line2`.)

**A7.** `row IS NOT NULL` is true only when **every** field is non-NULL. Orders 6 and 8 have `line2 = NULL`, so for them `ship_to IS NOT NULL` is false, even though they clearly have addresses. Correct versions:
```sql
SELECT count(*) FILTER (WHERE NOT (ship_to IS NULL))         AS not_is_null,   -- 3
       count(*) FILTER (WHERE ship_to IS DISTINCT FROM NULL) AS distinct_null, -- 3
       count(*) FILTER (WHERE (ship_to).line1 IS NOT NULL)   AS has_line1      -- 3
FROM   lab_shipments;
```
The field test is the most honest: say which part of the address must exist.

**A8.**
```sql
BEGIN;
-- 0. Make sure no rows use the value (or update them first)
SELECT count(*) FROM lab_orders WHERE status = 'refunded';

-- 1. The new type, without the value
CREATE TYPE order_status_new AS ENUM ('pending', 'paid', 'shipped', 'delivered', 'cancelled');

-- 2. The default is an expression of the old type and can't be converted automatically
ALTER TABLE lab_orders ALTER COLUMN status DROP DEFAULT;

-- 3. There's no cast between two enum types, so go through text
ALTER TABLE lab_orders ALTER COLUMN status
    TYPE order_status_new USING status::text::order_status_new;

-- 4. Put the default back
ALTER TABLE lab_orders ALTER COLUMN status SET DEFAULT 'pending';

-- 5. Nothing uses the old type now, so drop it and take its name
DROP TYPE order_status;
ALTER TYPE order_status_new RENAME TO order_status;
COMMIT;
```
Step 0: any remaining `'refunded'` row makes step 3 fail with `invalid input value for enum`. Step 3 rewrites the whole table under an exclusive lock, and you'd repeat steps 2–4 for **every** table using the type. This cost is the main argument against enums for changing lists.

**A9.**
(a) **Lookup table**: it needs extra data (display name, fee), and methods get added and retired.
(b) **ENUM**: a fixed list whose order matters (`WHERE level >= 'warn'`), with no extra data, and it never shrinks.
(c) **Domain**: one format rule reused in 4 tables, defined once and changed in one place.
(d) **ENUM** (or a lookup table with `sort_order` if sizes need labels per market): the declared order gives correct size sorting for free.

**A10.**
```sql
BEGIN;
UPDATE order_statuses SET is_active = false WHERE code = 'refunded';

SELECT o.id, o.status
FROM   orders o JOIN order_statuses s ON s.code = o.status
WHERE  NOT s.is_active;
-- (0 rows): no current order is refunded

UPDATE orders SET status = 'refunded' WHERE id = 10 RETURNING id, status;
--  10 | refunded     ← still accepted
ROLLBACK;
```
A foreign key only checks that the referenced **key exists**. It never looks at other columns of the parent row. To enforce "only active statuses for new changes", you need either the app (only offer active statuses), or a `BEFORE INSERT OR UPDATE` trigger on `orders` that looks up `is_active` (Lesson 8.3).

</details>

---

## Summary

- **Three ways to restrict a column to a list:** `CHECK` (simple, local), `ENUM` (ordered, compact, rigid), **lookup table + FK** (flexible, data-driven).
- **ENUM:** declaration order is the sort order, and each value takes 4 bytes. But values **can't be removed** (new type + rewrite), a new value **can't be used in the transaction that added it**, and text parameters, `LIKE` and `upper()` need casts.
- **Lookup table:** labels, `sort_order`, `is_final` and `is_active` as data. Adding a status is an `INSERT`, renames cascade, and deletes are blocked while in use. `is_active` is **not** enforced by the FK.
- **ShopNest's choice:** migration 008 adds `order_statuses`, and `orders.status` keeps its text values, now with an FK.
- **Domains:** a named type plus constraints (`email_address`, `sku_code`, `money_amount`), checked on store, cast and function return. Name the constraints, keep `NOT NULL` on columns, and change rules with `NOT VALID` → fix → `VALIDATE`.
- **Composite types:** `(col).field` to read, `SET col.field` to update. `row IS NOT NULL` is false if **any** field is NULL, and `NOT NULL` accepts `(,,,,)`. Composites are best for function results. Every table is also a composite type.

**Next:** [Lesson 6.4: Range Types](4_range_types.md). `tstzrange` and `numrange`: flash sales with start and end times, "is this sale active now?", overlap queries, and **exclusion constraints** that make overlapping sales for the same product impossible.
