# Lesson 2.2: CREATE, ALTER, DROP TABLE

> **Level:** Beginner · **Time:** about 75 minutes · **Needs:** Lesson 2.1, plus `setup_shopnest.sql` from Lesson 1.4 (the `shop` schema and the `shopnest_app` role must exist)

## What you'll learn

1. Writing `CREATE TABLE`: columns, types, `NOT NULL`, `DEFAULT`, `PRIMARY KEY`
2. Naming conventions, and the trap of quoted identifiers
3. Other ways to create tables: `LIKE`, `CREATE TABLE AS`, `TEMP`, `UNLOGGED`, generated columns
4. `ALTER TABLE`: adding, dropping, renaming and changing columns
5. `DROP` vs `TRUNCATE` vs `DELETE`
6. **Transactional DDL**, one of PostgreSQL's best features
7. Writing your first **migration file**, and creating ShopNest's real tables

> **DDL** (Data Definition Language) = statements that define structure: `CREATE`, `ALTER`, `DROP`.
> **DML** (Data Manipulation Language) = statements that change data: `INSERT`, `UPDATE`, `DELETE` (next lesson).

---

## 1. The ShopNest problem

The type plan from Lesson 2.1 is ready. Now the team needs to:

1. Create the **real** `categories`, `customers` and `products` tables in the `shop` schema.
2. Make the structure **reproducible**, so every developer, test run and server gets exactly the same tables.
3. Be able to **change** tables later (the business will ask for new columns every week) without breaking anything.

---

## 2. Anatomy of `CREATE TABLE`

```sql
CREATE TABLE schema_name.table_name (
    column_name  data_type  [column constraints],
    column_name  data_type  [column constraints],
    ...
    [table constraints]
);
```

A first example (we'll build the real tables in section 8):

```sql
CREATE TEMP TABLE demo_customers (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    email       text        NOT NULL,
    full_name   text        NOT NULL,
    phone       text,                                  -- NULL allowed (optional field)
    is_active   boolean     NOT NULL DEFAULT true,
    created_at  timestamptz NOT NULL DEFAULT now()
);
```

| Part | Meaning |
|------|---------|
| `bigint` | The column's type (Lesson 2.1) |
| `GENERATED ALWAYS AS IDENTITY` | The database creates the next number automatically: 1, 2, 3… (Lesson 3.1 goes deeper) |
| `PRIMARY KEY` | Unique and not NULL. It identifies each row. |
| `NOT NULL` | A value is **required** |
| `DEFAULT x` | The value used when an `INSERT` leaves this column out |
| no constraint | Optional: NULL is allowed |

Try it:

```sql
INSERT INTO demo_customers (email, full_name) VALUES ('rahim@mail.com', 'Rahim Uddin');
SELECT * FROM demo_customers;
-- id | email          | full_name   | phone | is_active | created_at
--  1 | rahim@mail.com | Rahim Uddin | ∅     | t         | 2026-12-17 08:00:00+00
--  ↑ generated                         ↑ NULL  ↑ DEFAULT     ↑ DEFAULT now()

INSERT INTO demo_customers (full_name) VALUES ('No Email');
-- ERROR:  null value in column "email" of relation "demo_customers" violates not-null constraint ✅
```

### `IF NOT EXISTS`

```sql
CREATE TABLE IF NOT EXISTS demo_x (id int);   -- creates it
CREATE TABLE IF NOT EXISTS demo_x (id int);   -- NOTICE: relation "demo_x" already exists, skipping
```

> ⚠️ `IF NOT EXISTS` only checks the **name**. If a table with that name already exists but has *different* columns, it still skips silently. Don't rely on it for changing a schema. Use migrations (section 7).

---

## 3. Naming conventions

### 3.1 The convention ShopNest uses

| Thing | Convention | Example |
|-------|-----------|---------|
| Tables | `snake_case`, **plural** | `customers`, `order_items` |
| Columns | `snake_case`, singular | `full_name`, `created_at` |
| Primary key | `id` | `customers.id` |
| Foreign key | `<singular_table>_id` | `orders.customer_id` |
| Booleans | `is_` / `has_` prefix | `is_active`, `has_discount` |
| Timestamps | `_at` suffix | `created_at`, `paid_at` |
| Dates | `_on` or `_date` | `birth_date` |
| Amounts with units | the unit as a suffix | `weight_grams`, `duration_minutes` |

Plural or singular table names? Both are fine. **Be consistent.**

### 3.2 The quoted identifier trap

PostgreSQL **converts unquoted names to lowercase**:

```sql
CREATE TEMP TABLE Products (ID int, ProductName text);
\d products
-- columns: id, productname   ← everything was lowercased

SELECT ProductName FROM PRODUCTS;   -- works (all lowercased again)
```

**Double quotes** keep the exact case. After that, you have to quote the name *forever*:

```sql
CREATE TEMP TABLE "Orders" ("OrderID" int);
SELECT OrderID FROM Orders;
-- ERROR:  relation "orders" does not exist   😩
SELECT "OrderID" FROM "Orders";   -- the only way
```

ORMs and GUI tools sometimes create quoted `camelCase` names like this. **Rule:** always use lowercase `snake_case` and never quote names. If you need `camelCase` in your JavaScript, convert names in the app or ORM layer.

Also avoid **reserved words** as names (`user`, `order`, `group`, `table`). That's one more reason to use plural table names: `orders` is fine, `order` is not.

---

## 4. Other ways to create tables

### 4.1 `LIKE`: copy the structure

```sql
CREATE TEMP TABLE demo_customers_copy (LIKE demo_customers INCLUDING ALL);
-- copies columns, types, defaults, constraints and indexes. No data.
```

### 4.2 `CREATE TABLE AS`: create a table from a query

```sql
CREATE TEMP TABLE active_emails AS
SELECT id, email FROM demo_customers WHERE is_active;
```

This copies **data and column types**, but **no** constraints, defaults or indexes. It's useful for one-off snapshots and reports.

### 4.3 Special kinds of table

| Kind | Created with | Behaviour | Use for |
|------|-------------|-----------|---------|
| Temporary | `CREATE TEMP TABLE` | Only visible to your session, dropped when you disconnect | Calculations within one session, labs |
| Unlogged | `CREATE UNLOGGED TABLE` | Skips the WAL: **fast writes**, but **emptied after a crash** and not replicated | Staging data you can reload, caches |
| Normal | `CREATE TABLE` | Durable (ACID) | Everything that matters |

### 4.4 Generated columns: values calculated from other columns

```sql
CREATE TEMP TABLE demo_items (
    unit_price numeric(12,2) NOT NULL,
    qty        int           NOT NULL,
    line_total numeric(12,2) GENERATED ALWAYS AS (unit_price * qty) STORED
);

INSERT INTO demo_items (unit_price, qty) VALUES (12.50, 3);
SELECT * FROM demo_items;          -- 12.50 | 3 | 37.50  ✅ calculated automatically

INSERT INTO demo_items VALUES (1, 1, 999);
-- ERROR:  cannot insert a non-DEFAULT value into column "line_total"   ✅ can't be faked
```

- **`STORED`**: calculated when the row is written and saved on disk. Works in PG 12+.
- **`VIRTUAL`**: calculated each time it's read, so it uses no disk space. **PG 18+ only**, where it's also the default when you write neither keyword.
- The expression may only use columns from the **same row**, and only functions that always return the same result for the same input (no `now()`).

---

## 5. `ALTER TABLE`: changing tables

Businesses change, so tables change. Practise on a **lab copy** of a products table:

```sql
CREATE TEMP TABLE lab_products (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name       text NOT NULL,
    price      numeric(10,2) NOT NULL,
    stock      int
);
INSERT INTO lab_products (name, price, stock)
VALUES ('Ceramic Mug', 12.50, 120), ('Table Lamp', 40.00, NULL);
```

### 5.1 Columns

```sql
-- ADD a column
ALTER TABLE lab_products ADD COLUMN description text;
ALTER TABLE lab_products ADD COLUMN is_published boolean NOT NULL DEFAULT false;
-- existing rows get the DEFAULT. Since PG 11 this is instant, even on huge tables

-- RENAME a column
ALTER TABLE lab_products RENAME COLUMN name TO title;

-- DROP a column
ALTER TABLE lab_products DROP COLUMN description;
ALTER TABLE lab_products DROP COLUMN IF EXISTS description;   -- no error if it's already gone
```

### 5.2 Defaults and NOT NULL

```sql
ALTER TABLE lab_products ALTER COLUMN stock SET DEFAULT 0;
ALTER TABLE lab_products ALTER COLUMN stock DROP DEFAULT;

-- Make a column required. Fails while any row has NULL in it!
ALTER TABLE lab_products ALTER COLUMN stock SET NOT NULL;
-- ERROR:  column "stock" of relation "lab_products" contains null values

-- The fix: clean up the data first, then add the rule
UPDATE lab_products SET stock = 0 WHERE stock IS NULL;
ALTER TABLE lab_products ALTER COLUMN stock SET NOT NULL;   ✅

ALTER TABLE lab_products ALTER COLUMN stock DROP NOT NULL;  -- make it optional again
```

### 5.3 Changing a column's type

```sql
-- Widening is easy
ALTER TABLE lab_products ALTER COLUMN price TYPE numeric(12,2);

-- When PostgreSQL can't convert automatically, tell it how with USING
ALTER TABLE lab_products ADD COLUMN weight text;
UPDATE lab_products SET weight = '350';
ALTER TABLE lab_products ALTER COLUMN weight TYPE int;
-- ERROR:  column "weight" cannot be cast automatically to type integer
-- HINT:  You might need to specify "USING weight::integer".
ALTER TABLE lab_products ALTER COLUMN weight TYPE int USING weight::int;   ✅

-- Combine several changes in ONE statement (one pass over the table)
ALTER TABLE lab_products
    RENAME COLUMN weight TO weight_grams;
ALTER TABLE lab_products
    ALTER COLUMN weight_grams SET DEFAULT 0,
    ADD COLUMN   updated_at timestamptz NOT NULL DEFAULT now();
```

(`RENAME` can't be combined with other actions in the same `ALTER TABLE`, which is why it's a separate statement above.)

### 5.4 Renaming the table and moving it to another schema

```sql
ALTER TABLE lab_products RENAME TO lab_items;
-- ALTER TABLE lab_items SET SCHEMA analytics;   -- moves it to another schema (not allowed for TEMP tables)
```

### 5.5 Documenting the schema with `COMMENT`

```sql
COMMENT ON TABLE  lab_items IS 'Lab copy for Lesson 2.2';
COMMENT ON COLUMN lab_items.weight_grams IS 'Shipping weight in grams, including packaging';
\d+ lab_items       -- the comments appear in the "Description" column
```

Comments are stored inside the database, so they're versioned with your migrations and visible in every GUI tool. Use them.

### 5.6 ⚠️ Production warning: locks

Most `ALTER TABLE` statements take an **`ACCESS EXCLUSIVE` lock**, which blocks *every* read and write on the table while it runs.

| Operation | On a table with 50M rows |
|-----------|--------------------------|
| `ADD COLUMN` (nullable, or with a constant default) | ⚡ Instant |
| `DROP COLUMN` | ⚡ Instant (the space is reclaimed later) |
| `RENAME` | ⚡ Instant, but **breaks app code** still using the old name |
| `ALTER COLUMN TYPE` (most changes) | 🐢 **Rewrites the whole table**, blocking it for minutes |
| `SET NOT NULL` | 🐢 Scans the whole table |

Small tables in dev: don't worry. Big tables in production: Lesson 12.4 (zero-downtime migrations) covers the safe patterns.

---

## 6. Removing things: DROP vs TRUNCATE vs DELETE

| Statement | Removes | Table still exists? | Speed | Resets identity? | Can be rolled back? |
|-----------|---------|---------------------|-------|------------------|---------------------|
| `DELETE FROM t WHERE ...` | Matching **rows** | ✅ | Slower (row by row) | ❌ | ✅ |
| `TRUNCATE t` | **All rows** | ✅ | ⚡ Instant | Only with `RESTART IDENTITY` | ✅ (inside a transaction) |
| `DROP TABLE t` | The **table** and everything in it | ❌ | ⚡ | — | ✅ (inside a transaction) |

```sql
TRUNCATE lab_items RESTART IDENTITY;    -- empty it, next id = 1
DROP TABLE lab_items;
DROP TABLE IF EXISTS lab_items;         -- no error if it's already gone
```

### `CASCADE`: read this twice

```sql
DROP TABLE shop.categories;
-- ERROR:  cannot drop table shop.categories because other objects depend on it
-- DETAIL: constraint products_category_id_fkey on table shop.products depends on table shop.categories
-- HINT:  Use DROP ... CASCADE to drop the dependent objects too.
```

This error is **protecting you**. `DROP ... CASCADE` would also remove the foreign key on `products`, and every view built on `categories`. With `TRUNCATE ... CASCADE` it's worse: it **empties every table that references this one**, which could include all your orders.

> 🛑 **Never add `CASCADE` just to make an error go away.** Read the DETAIL line, understand the dependency, then decide.

---

## 7. Transactional DDL

In MySQL and Oracle, every `CREATE`, `ALTER` and `DROP` commits immediately and can't be undone. **In PostgreSQL, DDL runs inside transactions like any other statement.**

```sql
CREATE TEMP TABLE precious (id int);
INSERT INTO precious VALUES (1), (2), (3);

BEGIN;
DROP TABLE precious;
SELECT * FROM precious;        -- ERROR: relation "precious" does not exist
ROLLBACK;                      -- 😅

SELECT * FROM precious;        -- 1, 2, 3  ✅ still there
```

Why this matters a lot for **migrations**:

```sql
BEGIN;
  CREATE TABLE a (...);         -- ✅
  ALTER TABLE b ADD COLUMN ...; -- ✅
  CREATE INDEX ... typo ...;    -- ❌ ERROR
COMMIT;                          -- → becomes ROLLBACK: NOTHING was applied
```

In other databases you'd be left with a half-applied migration (table `a` exists, the index doesn't) and a broken deployment. In PostgreSQL the database is **either fully migrated or untouched**.

> Exceptions: a few commands can't run inside a transaction block, e.g. `CREATE DATABASE`, `DROP DATABASE`, `VACUUM`, and `CREATE INDEX CONCURRENTLY`.

---

## 8. ShopNest: the first migration

### 8.1 What's a migration?

A **migration** is a numbered SQL file that changes the schema from one version to the next. Every environment applies the same files **in the same order**:

```
migrations/
  001_create_core_tables.sql      ← this lesson
  002_...                         ← later lessons
```

Tools like Flyway, Prisma Migrate, Drizzle Kit or node-pg-migrate automate this (Lesson 16.1). For now you'll write and run the files yourself, which teaches you what those tools do.

### 8.2 Write it

Create `migrations/001_create_core_tables.sql` in your learning folder:

```sql
-- migrations/001_create_core_tables.sql
-- ShopNest core tables: categories, customers, products
-- Run as shopnest_app:
--   psql -h localhost -U shopnest_app -d shopnest_dev \
--        -v ON_ERROR_STOP=1 --single-transaction -f migrations/001_create_core_tables.sql

-- ---------------------------------------------------------------
-- categories
-- ---------------------------------------------------------------
CREATE TABLE shop.categories (
    id          bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name        text        NOT NULL,
    slug        text        NOT NULL,          -- URL-friendly: 'kitchen', 'home-decor'
    created_at  timestamptz NOT NULL DEFAULT now()
);

COMMENT ON TABLE shop.categories IS 'Product categories shown in the store navigation';

-- ---------------------------------------------------------------
-- customers
-- ---------------------------------------------------------------
CREATE TABLE shop.customers (
    id             bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    email          text        NOT NULL,
    full_name      text        NOT NULL,
    phone          text,                       -- optional, text: keeps +880 and leading zeros
    date_of_birth  date,                       -- optional
    is_active      boolean     NOT NULL DEFAULT true,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now()
);

COMMENT ON TABLE  shop.customers       IS 'People who can log in and place orders';
COMMENT ON COLUMN shop.customers.phone IS 'E.164 format, e.g. +8801711000000';

-- ---------------------------------------------------------------
-- products
-- ---------------------------------------------------------------
CREATE TABLE shop.products (
    id            bigint        GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    category_id   bigint        NOT NULL REFERENCES shop.categories (id),  -- FK: Lesson 3.2
    sku           text          NOT NULL,
    name          text          NOT NULL,
    description   text,
    price         numeric(12,2) NOT NULL,
    stock         integer       NOT NULL DEFAULT 0,
    weight_grams  integer,
    is_published  boolean       NOT NULL DEFAULT false,
    created_at    timestamptz   NOT NULL DEFAULT now(),
    updated_at    timestamptz   NOT NULL DEFAULT now()
);

COMMENT ON TABLE  shop.products              IS 'Items for sale';
COMMENT ON COLUMN shop.products.price        IS 'Current selling price; order_items keep the historical price';
COMMENT ON COLUMN shop.products.weight_grams IS 'Shipping weight including packaging';
```

Notes on these choices:
- **Schema-qualified names** (`shop.customers`): a migration shouldn't depend on whoever runs it having the right `search_path`.
- `REFERENCES shop.categories (id)` stops a product from pointing to a category that doesn't exist. Lesson 3.2 explains foreign keys fully.
- What's **deliberately missing** (we add it in Section 3, as migration 002): `UNIQUE` on `email`/`sku`/`slug`, `CHECK (price >= 0)` and `CHECK (stock >= 0)`. You'll see the bugs they prevent first, then add them.
- `updated_at` doesn't update itself yet. A trigger takes care of that in Lesson 8.3.

### 8.3 Run it (as the app role!)

```bash
psql -h localhost -U shopnest_app -d shopnest_dev \
     -v ON_ERROR_STOP=1 --single-transaction \
     -f migrations/001_create_core_tables.sql
```

`--single-transaction` + `ON_ERROR_STOP` = **all or nothing** (section 7).

### 8.4 Check it

```sql
\dt shop.*
--  Schema |    Name    | Type  |    Owner
--  shop   | categories | table | shopnest_app
--  shop   | customers  | table | shopnest_app
--  shop   | products   | table | shopnest_app

\d+ shop.products           -- columns, defaults, FK and comments
\dp shop.*                  -- shopnest_readonly=r/shopnest_app on every table ✅
```

The last check matters: because `shopnest_app` created the tables, the **default privileges from Lesson 1.4** gave the read-only analyst `SELECT` automatically.

### 8.5 Test whether it can be run twice

Run the migration a second time:

```
ERROR:  relation "categories" already exists
```

…and **nothing** changes, because the whole file is one transaction. That's correct behaviour: each migration runs **exactly once**. Migration tools record which files have run in a tracking table, which is how they know to skip them. You'll build that tracking table yourself in Exercise Q8.

---

## 9. Common mistakes

| ❌ Mistake | ✅ Fix |
|-----------|-------|
| `CREATE TABLE "Customers"` with quotes or camelCase | Lowercase `snake_case`, never quoted |
| A table named `order` or `user` | Plural (`orders`), or another name. Reserved words cause errors. |
| Changing the schema by hand in a GUI | Migration files in Git |
| Running a migration without `--single-transaction` and `ON_ERROR_STOP` | Half-applied schema. Use both. |
| Creating tables as `postgres` | Wrong owner, and default privileges don't apply. Use `shopnest_app`. |
| `SET NOT NULL` before cleaning up NULLs | `UPDATE` the NULLs first |
| `ALTER COLUMN TYPE` on a huge production table in a quick deploy | The table is blocked while it's rewritten. See Lesson 12.4. |
| Adding `CASCADE` to silence an error | Read the dependency DETAIL first |
| `TRUNCATE` and expecting IDs to start at 1 again | `TRUNCATE ... RESTART IDENTITY` |
| Using `CREATE TABLE AS` to copy a table and expecting constraints | Use `LIKE ... INCLUDING ALL` for structure |

---

## 10. Exercises

Run these as `shopnest_app` in `shopnest_dev`. For anything that changes the **real** tables, use `BEGIN; ... ROLLBACK;` unless the exercise says otherwise.

**Q1.** Create a `TEMP` table `suppliers` with: an auto-generated `bigint` ID, a required `company_name`, an optional `contact_email`, a `country_code` that defaults to `'BD'`, an `is_preferred` flag that defaults to false, and a `created_at` that defaults to now. Insert one supplier with only `company_name` and show the row.

**Q2.** Predict, then check: which columns does `\d` show for this table?
```sql
CREATE TEMP TABLE "SupplierContacts" (ContactID int, "PhoneNumber" text, Email text);
```
Write a `SELECT` that returns all three columns.

**Q3.** The business wants a `compare_at_price` (the "was" price shown crossed out) on products. Add it to `shop.products` **inside a transaction**: optional, same type as `price`. Check it with `\d`, then **roll it back**. (It becomes a real migration later.)

**Q4.** Using a `TEMP` copy (`LIKE shop.products INCLUDING ALL`), change `weight_grams` to `numeric(8,3)` in kilograms, **converting existing values** in the same statement. Insert a row with weight 350 g first, and check that it becomes `0.350`. (Rename the column to `weight_kg` too.)

**Q5.** Explain, with a sentence for each, which of `DELETE`, `TRUNCATE` or `DROP` you'd use:
  a) Remove all test data before each automated test run, keeping the tables
  b) Remove customers who never confirmed their email after 30 days
  c) Remove a feature's table that's no longer used

**Q6.** As `shopnest_app`, try `DROP TABLE shop.categories;`. Read the error. What would `DROP TABLE shop.categories CASCADE;` remove? Try it **inside a transaction**, check `\d shop.products`, then `ROLLBACK`.

**Q7.** Add a `STORED` generated column `price_with_vat` (price × 1.15, rounded to 2 decimal places) to a `TEMP` copy of products. Insert a product at `100.00` and check the result. Then try to `UPDATE` `price_with_vat` directly. What happens?

**Q8. (Challenge)** Write `migrations/000_schema_migrations.sql`, which creates `shop.schema_migrations (version text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`. Then change `001` so its last line records itself (`INSERT INTO shop.schema_migrations (version) VALUES ('001');`). Why does putting this `INSERT` in the **same transaction** as the DDL make it safe?

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
CREATE TEMP TABLE suppliers (
    id             bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    company_name   text        NOT NULL,
    contact_email  text,
    country_code   text        NOT NULL DEFAULT 'BD',
    is_preferred   boolean     NOT NULL DEFAULT false,
    created_at     timestamptz NOT NULL DEFAULT now()
);
INSERT INTO suppliers (company_name) VALUES ('Dhaka Ceramics Ltd');
SELECT * FROM suppliers;
-- 1 | Dhaka Ceramics Ltd | ∅ | BD | f | 2026-12-17 ...
```

**A2.** The table name stays `SupplierContacts` (quoted). The columns become `contactid`, `PhoneNumber` and `email`. Unquoted names are lowercased, quoted names keep their case:
```sql
SELECT contactid, "PhoneNumber", email FROM "SupplierContacts";
```

**A3.**
```sql
BEGIN;
ALTER TABLE shop.products ADD COLUMN compare_at_price numeric(12,2);
\d shop.products          -- compare_at_price | numeric(12,2) | (nullable)
ROLLBACK;
\d shop.products          -- gone ✅
```

**A4.**
```sql
CREATE TEMP TABLE lab_p (LIKE shop.products INCLUDING ALL);
INSERT INTO lab_p (category_id, sku, name, price, weight_grams)
VALUES (1, 'MUG-1', 'Mug', 12.50, 350);
-- (LIKE does not copy foreign keys, so category_id 1 needn't exist)

ALTER TABLE lab_p
  ALTER COLUMN weight_grams TYPE numeric(8,3) USING weight_grams / 1000.0;
ALTER TABLE lab_p RENAME COLUMN weight_grams TO weight_kg;

SELECT name, weight_kg FROM lab_p;   -- Mug | 0.350 ✅
```

**A5.**
- a) **`TRUNCATE ... RESTART IDENTITY CASCADE`** (carefully, in a **test** database only): instant, empties everything, and IDs start from 1 again, so tests are repeatable.
- b) **`DELETE ... WHERE`**: only the matching rows, with a condition like `created_at < now() - interval '30 days' AND NOT email_confirmed`.
- c) **`DROP TABLE`** in a migration, once no code uses it. (In production, usually rename it first or wait a release, in case something still uses it.)

**A6.**
```
ERROR:  cannot drop table shop.categories because other objects depend on it
DETAIL: constraint products_category_id_fkey on table shop.products depends on table shop.categories
```
`CASCADE` drops `categories` **and the foreign key constraint** on `products`. The products table and its data stay, but nothing stops products pointing to categories that no longer exist.
```sql
BEGIN;
DROP TABLE shop.categories CASCADE;
-- NOTICE: drop cascades to constraint products_category_id_fkey on table shop.products
\d shop.products          -- the "Foreign-key constraints" section is gone
ROLLBACK;                 -- all restored ✅
```

**A7.**
```sql
CREATE TEMP TABLE lab_vat (LIKE shop.products INCLUDING ALL);   -- ALL also copies the IDENTITY on id
ALTER TABLE lab_vat
  ADD COLUMN price_with_vat numeric(12,2) GENERATED ALWAYS AS (round(price * 1.15, 2)) STORED;

INSERT INTO lab_vat (category_id, sku, name, price) VALUES (1, 'X', 'Lamp', 100.00);
SELECT price, price_with_vat FROM lab_vat;   -- 100.00 | 115.00 ✅

UPDATE lab_vat SET price_with_vat = 1;
-- ERROR:  column "price_with_vat" can only be updated to DEFAULT
UPDATE lab_vat SET price = 200;               -- price_with_vat becomes 230.00 automatically
```

**A8.**
```sql
-- migrations/000_schema_migrations.sql
CREATE TABLE shop.schema_migrations (
    version     text        PRIMARY KEY,
    applied_at  timestamptz NOT NULL DEFAULT now()
);
INSERT INTO shop.schema_migrations (version) VALUES ('000');
```
```sql
-- last line of 001_create_core_tables.sql
INSERT INTO shop.schema_migrations (version) VALUES ('001');
```
Because of **transactional DDL**, the tables and the tracking row are committed **together**. If any statement fails, *neither* the tables nor the "001 applied" record exist, so the record can never claim a migration ran when it didn't (or the other way round). And the `PRIMARY KEY` on `version` makes a second run fail immediately, which is how real migration tools protect themselves too.
(You'll have to apply 000 on its own, because 001's tables already exist. In a real project, the tracking table comes first.)

</details>

---

## Summary

- `CREATE TABLE` = columns + types + `NOT NULL` / `DEFAULT` / `PRIMARY KEY`. Lowercase **`snake_case`**, **never quoted**.
- `LIKE ... INCLUDING ALL` copies structure, `CREATE TABLE AS` copies data, `TEMP` is for labs, `UNLOGGED` gives fast writes that can be lost.
- **Generated columns** calculate values from the same row and can't be faked.
- `ALTER TABLE` adds, renames, drops and retypes columns (`USING` for conversions). In production, think about **locks and table rewrites**.
- `DELETE` (rows) vs `TRUNCATE` (all rows, instant) vs `DROP` (the table). **Don't use `CASCADE` blindly.**
- **Transactional DDL:** migrations are all or nothing, with `--single-transaction` + `ON_ERROR_STOP`.
- ShopNest now has real **`categories`, `customers` and `products`** tables in the `shop` schema, created from a migration file.

**Next:** [Lesson 2.3: INSERT, UPDATE, DELETE](3_insert_update_delete.md). You'll fill ShopNest with products and customers, change prices safely, and see what `RETURNING` can do.
