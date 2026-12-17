# Lesson 3.2: Foreign Keys

> **Level:** Intermediate · **Time:** about 75 minutes · **Needs:** Lesson 3.1 (migrations 001 and 002 applied), with a fresh seed loaded

## What you'll learn

1. What a foreign key checks, in **both** directions
2. Syntax: column-level and table-level, and naming constraints
3. Optional (nullable) and **self-referencing** foreign keys
4. **`ON DELETE`** actions: `NO ACTION`, `RESTRICT`, `CASCADE`, `SET NULL`, `SET DEFAULT`
5. **Indexing foreign key columns**, which PostgreSQL does **not** do for you
6. Adding a foreign key to existing data: `NOT VALID` + `VALIDATE`
7. Deferrable constraints
8. **Migration 003:** ShopNest's `orders` table and customer referrals, plus a reset script for all seeds

---

## 1. The ShopNest problem

ShopNest is ready to take real orders. The team needs:

- An **`orders`** table where every order belongs to a **real** customer
- **Referrals:** "Nadia joined because Rahim invited her", for a referral bonus programme
- Clear rules for **deletion**:
  - Deleting a customer who has orders? ❌ Never. Accounting needs the history.
  - Deleting a customer who referred someone? ✅ Allowed. The referral link is just cleared.
  - Deleting a cart? ✅ Its cart items should go with it.

And a junior developer asks: "Why not just check in the Node.js code that the customer exists?" (You'll answer that in Q10.)

---

## 2. What a foreign key checks

A **foreign key (FK)** says: *the value in this column must exist as a key in that other table*.

```
 customers (parent)                orders (child)
 ┌────┬─────────────┐              ┌────┬─────────────┬───────┐
 │ id │ full_name   │◄─────────────│ id │ customer_id │ total │
 ├────┼─────────────┤   references ├────┼─────────────┼───────┤
 │  1 │ Rahim Uddin │              │  1 │           1 │ 25.00 │
 │  2 │ Karim Ahmed │              │  2 │           2 │ 25.00 │
 └────┴─────────────┘              └────┴─────────────┴───────┘
```

It's checked from **both sides**:

| Action | On which table | Check |
|--------|---------------|-------|
| `INSERT` / `UPDATE` of `customer_id` | **child** (`orders`) | Does that customer exist? |
| `DELETE` / `UPDATE` of `id` | **parent** (`customers`) | Is it still referenced? → depends on `ON DELETE` |

The parent's referenced column must have a **PRIMARY KEY or UNIQUE** constraint, and both columns must have **compatible types** (ideally exactly the same):

```sql
CREATE TABLE y (cid text REFERENCES customers(id));
-- ERROR:  foreign key constraint "y_cid_fkey" cannot be implemented
-- DETAIL: Key columns "cid" and "id" are of incompatible types: text and bigint.
```

(`int` → `bigint` **is** accepted, but avoid it. Use exactly the same type, as Lesson 3.1 explained.)

---

## 3. Migration 003: orders and referrals

First, look for a problem migration 001 left behind. Here's a query that lists FK columns **without an index** (section 6 explains why this matters):

```sql
SELECT c.conrelid::regclass AS table_name, a.attname AS fk_column, c.conname
FROM   pg_constraint c
JOIN   pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = c.conkey[1]
WHERE  c.contype = 'f'
  AND  c.connamespace = 'shop'::regnamespace
  AND  NOT EXISTS (
         SELECT 1 FROM pg_index i
         WHERE  i.indrelid = c.conrelid AND i.indkey[0] = c.conkey[1]);
```

```
 table_name | fk_column   |          conname
------------+-------------+---------------------------
 products   | category_id | products_category_id_fkey      ← no index yet
```

(This simple version checks single-column FKs. That's all ShopNest has.)

Now create `migrations/003_orders_and_referrals.sql`:

```sql
-- migrations/003_orders_and_referrals.sql
-- Orders (linked to customers) + customer referrals (self-reference) + missing FK index.
-- Run as shopnest_app:
--   psql -h localhost -U shopnest_app -d shopnest_dev -v ON_ERROR_STOP=1 -1 \
--        -f migrations/003_orders_and_referrals.sql

-- ---------------------------------------------------------------
-- 1. Index the FK column that migration 001 left unindexed
-- ---------------------------------------------------------------
CREATE INDEX products_category_id_idx ON shop.products (category_id);

-- ---------------------------------------------------------------
-- 2. Referrals: a customer may have been referred by another customer
-- ---------------------------------------------------------------
ALTER TABLE shop.customers
    ADD COLUMN referred_by_id bigint
        CONSTRAINT customers_referred_by_id_fkey
        REFERENCES shop.customers (id)
        ON DELETE SET NULL;

CREATE INDEX customers_referred_by_id_idx ON shop.customers (referred_by_id);

COMMENT ON COLUMN shop.customers.referred_by_id IS
    'Customer who referred this one. NULL = not referred, or referrer was deleted.';

-- ---------------------------------------------------------------
-- 3. Orders
-- ---------------------------------------------------------------
CREATE TABLE shop.orders (
    id            bigint        GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    public_id     uuid          NOT NULL DEFAULT gen_random_uuid(),   -- PG 18+: uuidv7()
    customer_id   bigint        NOT NULL,
    status        text          NOT NULL DEFAULT 'pending',          -- rules added in Lesson 3.3
    total_amount  numeric(12,2) NOT NULL DEFAULT 0,
    currency      text          NOT NULL DEFAULT 'USD',
    placed_at     timestamptz   NOT NULL DEFAULT now(),
    created_at    timestamptz   NOT NULL DEFAULT now(),
    updated_at    timestamptz   NOT NULL DEFAULT now(),

    CONSTRAINT orders_public_id_key UNIQUE (public_id),
    CONSTRAINT orders_customer_id_fkey
        FOREIGN KEY (customer_id) REFERENCES shop.customers (id)
        ON DELETE RESTRICT
);

CREATE INDEX orders_customer_id_idx ON shop.orders (customer_id);

COMMENT ON TABLE shop.orders IS 'One row per checkout. Line items arrive in Lesson 3.4.';
```

```bash
psql -h localhost -U shopnest_app -d shopnest_dev -v ON_ERROR_STOP=1 -1 -f migrations/003_orders_and_referrals.sql
```

### 3.1 The two ways to write a foreign key

```sql
-- Column-level: short, inline
customer_id bigint NOT NULL REFERENCES shop.customers (id) ON DELETE RESTRICT

-- Table-level: required for multi-column FKs, and lets you name it clearly
CONSTRAINT orders_customer_id_fkey
    FOREIGN KEY (customer_id) REFERENCES shop.customers (id) ON DELETE RESTRICT
```

> 💡 **Name your constraints** (`orders_customer_id_fkey`). The name appears in every error message your app logs, and in every future `ALTER TABLE … DROP CONSTRAINT`. PostgreSQL's auto-generated names follow the same `table_column_fkey` pattern, but writing them yourself makes migrations clear and predictable.

---

## 4. Update the seeds (important!)

Run the old seed now and it fails:

```
psql:seeds/001_seed_core.sql:7: ERROR:  cannot truncate a table referenced in a foreign key constraint
DETAIL:  Table "orders" references "customers".
HINT:  Truncate table "orders" at the same time, or use TRUNCATE ... CASCADE.
```

The FK is already protecting you: you can't empty `customers` while orders point at it.

### 4.1 Fix `seeds/001_seed_core.sql`

Change the `TRUNCATE` line to list **every** related table:

```sql
TRUNCATE shop.orders, shop.products, shop.customers, shop.categories RESTART IDENTITY;
```

> We list them on purpose instead of using `CASCADE`. When the next table arrives (Lesson 3.4), this line fails loudly until you add it. `CASCADE` would quietly empty tables you didn't mean to touch (Lesson 2.2).

### 4.2 Create `seeds/002_seed_orders.sql`

```sql
-- seeds/002_seed_orders.sql
-- Referrals + first orders. Run AFTER seeds/001_seed_core.sql.

-- ---------------------------------------------------------------
-- Referrals  (Rahim → Nadia → Fatema → Mitu,  Nadia → Imran,  Arif → Tanvir)
-- ---------------------------------------------------------------
UPDATE shop.customers AS c
SET    referred_by_id = r.id
FROM (VALUES
        ('nadia@mail.com',    'rahim@mail.com'),
        ('fatema.k@mail.com', 'nadia@mail.com'),
        ('mitu@mail.com',     'fatema.k@mail.com'),
        ('imran.h@mail.com',  'nadia@mail.com'),
        ('tanvir@mail.com',   'arif@mail.com')
     ) AS v(customer_email, referrer_email)
JOIN shop.customers AS r ON r.email = v.referrer_email
WHERE c.email = v.customer_email;

-- ---------------------------------------------------------------
-- Orders (times in UTC). Totals match the line items added in Lesson 3.4.
-- ---------------------------------------------------------------
INSERT INTO shop.orders (customer_id, status, total_amount, placed_at)
SELECT (SELECT c.id FROM shop.customers c WHERE c.email = v.email),
       v.status, v.total_amount, v.placed_at
FROM (VALUES
  ('rahim@mail.com',    'delivered',  25.00, timestamptz '2026-12-01 04:15+00'),
  ('karim@mail.com',    'delivered',  25.00, timestamptz '2026-12-01 06:30+00'),
  ('rahim@mail.com',    'delivered',  40.00, timestamptz '2026-12-01 10:05+00'),
  ('nadia@mail.com',    'delivered',  36.00, timestamptz '2026-12-02 03:20+00'),
  ('fatema.k@mail.com', 'shipped',    35.99, timestamptz '2026-12-02 08:45+00'),
  ('tanvir@mail.com',   'shipped',    59.96, timestamptz '2026-12-02 14:10+00'),
  ('nadia@mail.com',    'paid',       22.00, timestamptz '2026-12-03 05:00+00'),
  ('imran.h@mail.com',  'paid',      129.00, timestamptz '2026-12-03 09:30+00'),
  ('sadia.r@mail.com',  'pending',    49.95, timestamptz '2026-12-04 07:00+00'),
  ('rahim@mail.com',    'cancelled',  12.50, timestamptz '2026-12-04 11:15+00'),
  ('mitu@mail.com',     'pending',    65.00, timestamptz '2026-12-05 02:40+00'),
  ('karim@mail.com',    'paid',       45.00, timestamptz '2026-12-05 13:20+00')
) AS v(email, status, total_amount, placed_at);
```

These are the same purchases as Lesson 2.6's sales log (minus the guest checkouts), now as real orders. Arif (inactive) and the duplicate Rahim account (id 10) have **no orders**, which matters in Lesson 4.1.

### 4.3 A reset script for all the seeds

Seeds will keep growing, so create `seeds/reset.sh`:

```bash
#!/usr/bin/env bash
# Reload all ShopNest seed data, in order. Usage: ./seeds/reset.sh
set -euo pipefail
cd "$(dirname "$0")"
for f in 0*.sql; do
  echo "→ $f"
  psql -h localhost -U shopnest_app -d shopnest_dev -X -q -v ON_ERROR_STOP=1 -1 -f "$f"
done
echo "✅ seed data reset"
```

```bash
chmod +x seeds/reset.sh
./seeds/reset.sh
```

> 🔄 **From now on, "reset" means `./seeds/reset.sh`.**

### 4.4 Check it

```sql
SELECT count(*) FROM orders;    -- 12

SELECT o.id, c.email, o.status, o.total_amount, o.placed_at
FROM   orders o
JOIN   customers c ON c.id = o.customer_id
ORDER  BY o.id
LIMIT  3;
```

```
 id |     email      |  status   | total_amount |       placed_at
----+----------------+-----------+--------------+------------------------
  1 | rahim@mail.com | delivered |        25.00 | 2026-12-01 04:15:00+00
  2 | karim@mail.com | delivered |        25.00 | 2026-12-01 06:30:00+00
  3 | rahim@mail.com | delivered |        40.00 | 2026-12-01 10:05:00+00
```

> If your times show `+06` (or another offset), your session isn't using UTC. It's the **same moment**, just displayed differently (Lesson 2.1). To make UTC the default for the database: `ALTER DATABASE shopnest_dev SET timezone = 'UTC';` (as `postgres`), then reconnect.

---

## 5. Foreign keys in action

### 5.1 The child side: the parent must exist

```sql
INSERT INTO orders (customer_id, total_amount) VALUES (999, 10);
-- ERROR:  insert or update on table "orders" violates foreign key constraint "orders_customer_id_fkey"
-- DETAIL: Key (customer_id)=(999) is not present in table "customers".

UPDATE orders SET customer_id = 999 WHERE id = 1;
-- ERROR:  (same)
```

### 5.2 The parent side: what happens on delete?

```sql
DELETE FROM customers WHERE email = 'rahim@mail.com';
-- ERROR:  update or delete on table "customers" violates foreign key constraint
--         "orders_customer_id_fkey" on table "orders"
-- DETAIL: Key (id)=(1) is still referenced from table "orders".
```

Rahim has orders, and `ON DELETE RESTRICT` protects them. ✅

### 5.3 `TRUNCATE` is checked too

```sql
TRUNCATE customers;
-- ERROR:  cannot truncate a table referenced in a foreign key constraint
-- DETAIL: Table "orders" references "customers".
```

---

## 6. ON DELETE actions

| Action | When the parent row is deleted | Use for | ShopNest example |
|--------|-----------------------------|---------|------------------|
| `NO ACTION` (default) | Error if any children exist (checked at the **end of the statement**, or at commit if deferred) | The general default | `products → categories` |
| `RESTRICT` | Error if any children exist (checked **immediately**, can't be deferred) | "Never orphan these" | `orders → customers` |
| `CASCADE` | **Delete the children too** | Children that are *part of* the parent and meaningless without it | `cart_items → carts`, `order_items → orders` |
| `SET NULL` | Set the child's FK to NULL | Optional links | `customers.referred_by_id` |
| `SET DEFAULT` | Set the child's FK to its default value | Rare: "reassign to the default category" | — |

The same options exist for `ON UPDATE` (when the parent **key** changes). Surrogate keys never change, so ShopNest leaves it at the default.

### 6.1 `SET NULL`: deleting a referrer

Arif referred Tanvir. Arif has no orders and wants his account removed:

```sql
BEGIN;
DELETE FROM customers WHERE email = 'arif@mail.com' RETURNING id;   -- 7

SELECT full_name, referred_by_id FROM customers WHERE email = 'tanvir@mail.com';
--   full_name   | referred_by_id
--  Tanvir Hasan |              ∅      ← link cleared automatically, Tanvir is untouched
ROLLBACK;
```

### 6.2 `CASCADE`: deleting a cart

Temporary tables can only reference other temporary tables, so we use a small pair of lab tables:

```sql
CREATE TEMP TABLE carts (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    customer_id bigint NOT NULL
);
CREATE TEMP TABLE cart_items (
    cart_id    bigint NOT NULL REFERENCES carts (id) ON DELETE CASCADE,
    product_id bigint NOT NULL,
    qty        int    NOT NULL,
    PRIMARY KEY (cart_id, product_id)
);

INSERT INTO carts (customer_id) VALUES (1), (2);                     -- carts 1 and 2
INSERT INTO cart_items VALUES (1, 1, 2), (1, 12, 1), (2, 5, 3);

DELETE FROM carts WHERE id = 1;
SELECT * FROM cart_items;
--  cart_id | product_id | qty
--        2 |          5 |   3      ← cart 1's items were deleted with it
```

### 6.3 ⚠️ How dangerous CASCADE can be

Imagine `orders → customers` were `ON DELETE CASCADE`. A support agent removing a spam account types the wrong `WHERE`, and **every order of every matching customer disappears**, along with, through a second cascade, every order item and every payment. There's no warning: the `DELETE` reports only the rows from the table you named.

> ✅ **How to choose:**
> - **Business records** (orders, payments, invoices) → `RESTRICT`. Delete them explicitly, or better, never (soft delete, Lesson 12.3).
> - **True parts of a whole** (cart items, order items, a post's attachments) → `CASCADE`.
> - **Optional associations** (referrer, assigned staff member, chosen coupon) → `SET NULL`.

### 6.4 `NO ACTION` vs `RESTRICT`

Both raise an error if children exist. The difference is **timing**:
- `RESTRICT` checks **immediately**, for each row.
- `NO ACTION` checks at the **end of the statement**, or at **commit** if the constraint is deferred (section 8). So a statement or transaction that deletes the parent *and* re-creates it, or moves the children, is allowed.

In everyday use they behave the same. `RESTRICT` states your intent more clearly.

---

## 7. Index your foreign key columns

PostgreSQL **automatically** creates an index for the **parent's** key (the PK or UNIQUE constraint). It does **not** create one for the **child's** FK column:

```sql
\d orders
-- Indexes:
--     "orders_pkey" PRIMARY KEY, btree (id)
--     "orders_customer_id_idx" btree (customer_id)        ← we created this ourselves
--     "orders_public_id_key" UNIQUE CONSTRAINT, btree (public_id)
```

Without `orders_customer_id_idx`:

| Operation | What happens with 10 million orders |
|-----------|-------------------------------------|
| "Show this customer's orders" (`WHERE customer_id = $1`) | Reads **all 10 M rows** |
| Joining customers to orders | Much slower |
| **Deleting or updating a customer** | For the `RESTRICT`/`CASCADE` check, PostgreSQL searches `orders` for that customer, **reading the whole table for every deleted customer** |

The last one surprises people. Deleting 1,000 spam accounts means 1,000 full scans of `orders`, possibly taking hours while holding locks.

> ✅ **Rule:** create an index on **every FK column**, unless you've measured that you don't need it. Migration 003 did this for all three FKs. Run the "unindexed FK" query from section 3 again: it now returns **0 rows**.

(Lesson 9 covers indexes properly, including multi-column indexes where the FK column comes first, which also count.)

---

## 8. Advanced: existing data and deferrable constraints

### 8.1 Adding a foreign key to a table that already has data

```sql
CREATE TEMP TABLE parent_t (id int PRIMARY KEY);
CREATE TEMP TABLE child_t  (id int PRIMARY KEY, parent_id int);
INSERT INTO parent_t VALUES (1), (2);
INSERT INTO child_t  VALUES (1, 1), (2, 2), (3, 99);      -- 99 doesn't exist!

ALTER TABLE child_t ADD CONSTRAINT child_parent_fk
    FOREIGN KEY (parent_id) REFERENCES parent_t (id);
-- ERROR:  insert or update on table "child_t" violates foreign key constraint "child_parent_fk"
-- DETAIL: Key (parent_id)=(99) is not present in table "parent_t".
```

The **two-step method** (also the safe way on big production tables):

```sql
-- Step 1: protect NEW data immediately, without checking old rows (fast, short lock)
ALTER TABLE child_t ADD CONSTRAINT child_parent_fk
    FOREIGN KEY (parent_id) REFERENCES parent_t (id) NOT VALID;

INSERT INTO child_t VALUES (4, 77);
-- ERROR: ... Key (parent_id)=(77) is not present   ✅ new bad data is already blocked

-- Step 2: find and fix the old bad rows
SELECT c.* FROM child_t c
WHERE  NOT EXISTS (SELECT 1 FROM parent_t p WHERE p.id = c.parent_id);
--  3 | 99
UPDATE child_t SET parent_id = NULL WHERE id = 3;          -- or delete, or fix

-- Step 3: check all existing rows (a lighter lock: reads and writes keep working)
ALTER TABLE child_t VALIDATE CONSTRAINT child_parent_fk;   ✅
```

Notice `parent_id = NULL` passed the FK check: **NULL foreign keys aren't checked**. That's how optional relationships like `referred_by_id` work.

### 8.2 Deferrable constraints: checking at COMMIT

Sometimes you need to insert the child **before** the parent within one transaction, for example when importing data in a fixed order, or with circular references:

```sql
CREATE TEMP TABLE dp (id int PRIMARY KEY);
CREATE TEMP TABLE dc (
    id    int PRIMARY KEY,
    dp_id int REFERENCES dp (id) DEFERRABLE INITIALLY IMMEDIATE
);

BEGIN;
SET CONSTRAINTS ALL DEFERRED;        -- for this transaction: check FKs at COMMIT
INSERT INTO dc VALUES (1, 10);       -- parent 10 doesn't exist yet... allowed for now
INSERT INTO dp VALUES (10);          -- now it does
COMMIT;                              -- checked here ✅
```

| Option | Meaning |
|--------|---------|
| `NOT DEFERRABLE` (default) | Always checked straight away |
| `DEFERRABLE INITIALLY IMMEDIATE` | Checked straight away, **unless** a transaction runs `SET CONSTRAINTS … DEFERRED` |
| `DEFERRABLE INITIALLY DEFERRED` | Always checked at COMMIT |

Use it only when you need it: deferred checks hide errors until the very end of a transaction.

---

## 9. Inspecting foreign keys

```sql
\d customers
-- Foreign-key constraints:     (FKs this table has)
--     "customers_referred_by_id_fkey" FOREIGN KEY (referred_by_id) REFERENCES customers(id) ON DELETE SET NULL
-- Referenced by:               (FKs that point AT this table)
--     TABLE "customers" CONSTRAINT "customers_referred_by_id_fkey" ...
--     TABLE "orders" CONSTRAINT "orders_customer_id_fkey" ... ON DELETE RESTRICT
```

All the FKs in the schema:

```sql
SELECT conname,
       conrelid::regclass  AS child,
       confrelid::regclass AS parent,
       confdeltype         AS on_delete     -- a=no action r=restrict c=cascade n=set null d=set default
FROM   pg_constraint
WHERE  contype = 'f' AND connamespace = 'shop'::regnamespace
ORDER  BY conname;
```

```
            conname            |   child   |   parent   | on_delete
-------------------------------+-----------+------------+-----------
 customers_referred_by_id_fkey | customers | customers  | n
 orders_customer_id_fkey       | orders    | customers  | r
 products_category_id_fkey     | products  | categories | a
```

---

## 10. Common mistakes

| ❌ Mistake | ✅ Fix |
|-----------|-------|
| Checking "does the parent exist?" only in app code | A real FK: the app check races (Q10) |
| No index on the FK column | `CREATE INDEX` on every FK column |
| `ON DELETE CASCADE` on business records | `RESTRICT`. Delete explicitly, or soft delete. |
| FK type different from the parent PK type | The exact same type (`bigint` → `bigint`) |
| Letting PostgreSQL name everything | Name constraints: `<table>_<column>_fkey` |
| `TRUNCATE … CASCADE` in a seed or reset | List the tables explicitly |
| Adding an FK to a big table in one step | `NOT VALID`, then fix the data, then `VALIDATE CONSTRAINT` |
| Making every FK deferrable "just in case" | Defer only where the insert order really requires it |
| Expecting a NULL FK value to be checked | NULL isn't checked. Add `NOT NULL` if the link is required. |

---

## 11. Exercises

Reset first: `./seeds/reset.sh`. Use `BEGIN … ROLLBACK` for anything that changes real data.

**Q1.** Insert a new order for `nadia@mail.com` (total 18.00, status `pending`) **without hard-coding her ID**, and return the new order's `id` and `public_id`. Then try the same for `nobody@mail.com`. What happens, and why does it fail **differently** from inserting `customer_id = 999`?

**Q2.** Try to delete customer `sadia.r@mail.com`. Read the error. Without changing the schema, what are the two ways to actually remove her, and which would a real shop choose?

**Q3.** Choose the `ON DELETE` action for each relationship, with one sentence each:
  a) `reviews.product_id → products`
  b) `order_items.order_id → orders`
  c) `orders.coupon_id → coupons` (optional)
  d) `payments.order_id → orders`
  e) `password_reset_tokens.customer_id → customers`
  f) `products.category_id → categories`

**Q4.** Inside a transaction, delete **Nadia's referrer link** by deleting the customer who referred her… then explain why that `DELETE` fails, and which FK stopped it. (Hint: who referred Nadia, and does that person have orders?)

**Q5.** Create a **wishlist** table, `shop.wishlist_items (customer_id, product_id, added_at)`, with a composite PK and two FKs. A wishlist entry should disappear when its customer **or** product is deleted. Do it inside `BEGIN … ROLLBACK`: create it, add two items for Rahim, delete **one of those products** (choose one with no other dependents), and show that the item disappeared.

**Q6.** Write a query showing every customer with the **name of the person who referred them** (or NULL). Hint: join `customers` to itself with two different aliases (Lesson 4.2 covers self-joins).

**Q7.** Using the "unindexed FK" query from section 3, prove that every FK in `shop` now has an index. Then, inside a transaction, drop `orders_customer_id_idx` and run it again. Roll back.

**Q8.** You inherit a `TEMP` table `reviews_import (id int, product_id bigint)` from an old system, containing product IDs 1, 2, 3 and 999. Create a temp `products_copy` table (`id bigint PRIMARY KEY`) with IDs 1 to 18, then add an FK from `reviews_import` to it **without** failing, find the bad row, fix it, and validate.

**Q9.** In one transaction, using **deferred** checking, insert a temp `dc` row that points at a `dp` row created afterwards. Then do the same **without** `SET CONSTRAINTS … DEFERRED` and show the difference.

**Q10. (Thinking)** The junior developer's idea: "Before inserting an order, `SELECT` the customer in Node.js, and if they exist, insert the order. No FK needed." Describe a concrete sequence of events where this goes wrong, and explain why the FK doesn't have the same problem.

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
INSERT INTO orders (customer_id, status, total_amount)
SELECT id, 'pending', 18.00 FROM customers WHERE email = 'nadia@mail.com'
RETURNING id, public_id;
-- 13 | <uuid>

INSERT INTO orders (customer_id, status, total_amount)
SELECT id, 'pending', 18.00 FROM customers WHERE email = 'nobody@mail.com'
RETURNING id, public_id;
-- INSERT 0 0
```
With `INSERT … SELECT … WHERE email = …` the `SELECT` finds **no rows**, so **nothing** is inserted and there's no error. The FK is never involved. Your app must treat "0 rows" as "customer not found".
With a hard-coded `customer_id = 999`, the row **is** attempted, and the FK rejects it with an error.

**A2.**
```
ERROR:  update or delete on table "customers" violates foreign key constraint "orders_customer_id_fkey" …
DETAIL: Key (id)=(6) is still referenced from table "orders".
```
1. Delete her orders first, then her (`DELETE FROM orders WHERE customer_id = 6; DELETE FROM customers WHERE id = 6;`). That destroys business history, so it's almost never right.
2. **Deactivate** her instead: `UPDATE customers SET is_active = false … WHERE id = 6`. For privacy requests, also anonymise her personal data (email, name, phone). ✅ This is what a real shop does: the orders stay correct for accounting.

**A3.**
- a) `CASCADE` (or `RESTRICT` if reviews must outlive a product): a review of a deleted product usually has no value.
- b) **`CASCADE`**: line items are part of the order. (But orders themselves are rarely deleted.)
- c) **`SET NULL`**: the order stays, only the coupon link is lost.
- d) **`RESTRICT`**: payments are financial records and must never vanish silently.
- e) **`CASCADE`**: tokens are worthless without the customer.
- f) **`RESTRICT`**: don't let a category deletion orphan or destroy products. Reassign products first.

**A4.** Nadia was referred by **Rahim** (id 1):
```sql
BEGIN;
DELETE FROM customers WHERE id = (SELECT referred_by_id FROM customers WHERE email = 'nadia@mail.com');
-- ERROR: ... violates foreign key constraint "orders_customer_id_fkey" on table "orders"
ROLLBACK;
```
The `SET NULL` on `referred_by_id` would have cleared Nadia's link without complaint, but **`orders_customer_id_fkey` (RESTRICT)** blocks it, because Rahim has orders. All FKs pointing at a row must allow the delete.

**A5.**
```sql
BEGIN;
CREATE TABLE shop.wishlist_items (
    customer_id bigint      NOT NULL REFERENCES shop.customers (id) ON DELETE CASCADE,
    product_id  bigint      NOT NULL REFERENCES shop.products  (id) ON DELETE CASCADE,
    added_at    timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (customer_id, product_id)
);
CREATE INDEX wishlist_items_product_id_idx ON shop.wishlist_items (product_id);
-- (customer_id needs no separate index: it's the FIRST column of the PK)

INSERT INTO shop.wishlist_items (customer_id, product_id)
VALUES (1, 11), (1, 13);                       -- Round Mirror, Rattan Pendant Light

DELETE FROM shop.products WHERE id = 11;       -- Round Mirror: no orders reference products yet
SELECT * FROM shop.wishlist_items;             -- only (1, 13) remains ✅
ROLLBACK;
```

**A6.**
```sql
SELECT c.full_name, r.full_name AS referred_by
FROM   customers c
LEFT   JOIN customers r ON r.id = c.referred_by_id
ORDER  BY c.id;
```
```
   full_name    |  referred_by
----------------+----------------
 Rahim Uddin    | ∅
 Karim Ahmed    | ∅
 Nadia Islam    | Rahim Uddin
 Fatema Khatun  | Nadia Islam
 Tanvir Hasan   | Arif Chowdhury
 Sadia Rahman   | ∅
 Arif Chowdhury | ∅
 Mitu Akter     | Fatema Khatun
 Imran Hossain  | Nadia Islam
 Rahim Uddin    | ∅
```
(`LEFT JOIN` keeps customers who weren't referred. With a plain `JOIN` they'd disappear. Lesson 4.1.)

**A7.**
```sql
-- (run the query from section 3)  → 0 rows ✅
BEGIN;
DROP INDEX shop.orders_customer_id_idx;
-- (run it again)  → orders | customer_id | orders_customer_id_fkey
ROLLBACK;
```

**A8.**
```sql
CREATE TEMP TABLE products_copy (id bigint PRIMARY KEY);
INSERT INTO products_copy SELECT generate_series(1, 18);
CREATE TEMP TABLE reviews_import (id int PRIMARY KEY, product_id bigint);
INSERT INTO reviews_import VALUES (1, 1), (2, 2), (3, 3), (4, 999);

ALTER TABLE reviews_import ADD CONSTRAINT reviews_import_product_fk
    FOREIGN KEY (product_id) REFERENCES products_copy (id) NOT VALID;

SELECT r.* FROM reviews_import r
WHERE NOT EXISTS (SELECT 1 FROM products_copy p WHERE p.id = r.product_id);   -- (4, 999)

DELETE FROM reviews_import WHERE id = 4;          -- a review of an unknown product: drop it
ALTER TABLE reviews_import VALIDATE CONSTRAINT reviews_import_product_fk;     ✅
```

**A9.**
```sql
CREATE TEMP TABLE dp (id int PRIMARY KEY);
CREATE TEMP TABLE dc (id int PRIMARY KEY, dp_id int REFERENCES dp (id) DEFERRABLE INITIALLY IMMEDIATE);

BEGIN;
SET CONSTRAINTS ALL DEFERRED;
INSERT INTO dc VALUES (1, 10);
INSERT INTO dp VALUES (10);
COMMIT;                                          -- ✅

BEGIN;
INSERT INTO dc VALUES (2, 20);
-- ERROR: ... Key (dp_id)=(20) is not present in table "dp"   (checked immediately)
ROLLBACK;
```

**A10.** Here's a sequence of events with two requests running at the same time:

| Time | Request A (checkout) | Request B (admin) |
|------|---------------------|-------------------|
| t1 | `SELECT … customer 6` → exists ✅ | |
| t2 | | `DELETE customer 6` → succeeds (no FK to stop it) |
| t3 | `INSERT order (customer_id = 6)` → succeeds | |

Result: an **orphan order** pointing at a customer that no longer exists. Between the check (t1) and the insert (t3), the world changed. This class of bug is called a *time-of-check to time-of-use* race. App checks also miss every other route to the data: scripts, admin tools, manual SQL fixes and other services.

The FK is checked **inside the database, as part of the insert itself**, and it **locks the referenced customer row** (a light row lock) until the transaction ends. So a concurrent `DELETE` of that customer has to **wait**, and then fails the FK check. No sequence of events can leave an orphan. (Lesson 11 explains these locks.)

</details>

---

## Summary

- A **foreign key** makes the child's value exist in the parent's PK or UNIQUE column, and it's checked **from both sides**.
- Write it column-level or table-level, and **name it** (`orders_customer_id_fkey`). Types must match exactly.
- **`ON DELETE`:** `RESTRICT` for business records, `CASCADE` for parts of a whole, `SET NULL` for optional links. Use `CASCADE` carefully.
- **NULL FK values aren't checked**, which is how optional relationships like referrals work.
- PostgreSQL does **not** index FK columns: **create the index yourself** (joins, and fast parent deletes).
- For existing data: **`NOT VALID` → fix → `VALIDATE CONSTRAINT`**. `DEFERRABLE` constraints check at commit when insert order requires it.
- ShopNest now has **`orders`** (`RESTRICT` to customers), **referrals** (self-referencing, `SET NULL`), all FKs indexed, and a **`seeds/reset.sh`** script.

**Next:** [Lesson 3.3: Constraints](3_constraints.md). You'll add the rules still missing from ShopNest: `UNIQUE` SKUs and slugs, **case-insensitive unique emails** (fixing the duplicate Rahim at last), `CHECK (price >= 0)`, valid order statuses, and more.
