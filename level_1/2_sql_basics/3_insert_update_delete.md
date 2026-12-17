# Lesson 2.3: INSERT, UPDATE, DELETE

> **Level:** Beginner · **Time:** about 75 minutes · **Needs:** Lesson 2.2 (migration `001` applied: `shop.categories`, `shop.customers`, `shop.products` exist)

## What you'll learn

1. `INSERT`: single rows, many rows, `DEFAULT`, `INSERT ... SELECT`
2. **`RETURNING`**: get generated IDs and changed rows back without a second query
3. `UPDATE`: expressions, multiple columns, `UPDATE ... FROM` (updating from another table)
4. **Atomic updates:** selling stock safely when many people buy at once
5. `DELETE`, `DELETE ... USING`, and when **not** to delete
6. Safety habits so that one missing `WHERE` doesn't ruin your day
7. **ShopNest's seed data**, which every lesson from here on uses

---

## 1. The ShopNest problem

The tables exist but they're empty. This week the team has to:

- Load the **launch catalog**: categories, products and the first customers
- Add new products and **get their IDs back** for the admin screen
- Run a **10% price increase** on lighting
- **Sell stock** without two shoppers buying the same last item
- **Restock** from a supplier delivery list
- **Remove** discontinued products, and **archive** them first

---

## 2. Load the seed data

First, here's the file you'll rely on for the rest of the course. Create `seeds/001_seed_core.sql`:

```sql
-- seeds/001_seed_core.sql
-- ShopNest launch data. Safe to re-run: it empties the tables first.
-- Run as shopnest_app:
--   psql -h localhost -U shopnest_app -d shopnest_dev -v ON_ERROR_STOP=1 -1 -f seeds/001_seed_core.sql

-- Reset (dev only!). List the tables together because products references categories.
-- (Lesson 3.2 adds shop.orders to this list. Every new table that references these must be added too.)
TRUNCATE shop.products, shop.customers, shop.categories RESTART IDENTITY;

-- ---------------------------------------------------------------
-- Categories ("garden" has no products on purpose: it's used in Lesson 4.1)
-- ---------------------------------------------------------------
INSERT INTO shop.categories (name, slug) VALUES
  ('Kitchen',    'kitchen'),
  ('Home Decor', 'home-decor'),
  ('Lighting',   'lighting'),
  ('Textiles',   'textiles'),
  ('Garden',     'garden');

-- ---------------------------------------------------------------
-- Customers
-- ---------------------------------------------------------------
INSERT INTO shop.customers (email, full_name, phone, date_of_birth, is_active) VALUES
  ('rahim@mail.com',    'Rahim Uddin',    '+8801711000001', '1990-04-12', true),
  ('karim@mail.com',    'Karim Ahmed',    NULL,             NULL,         true),
  ('nadia@mail.com',    'Nadia Islam',    '+8801811000003', '1995-09-30', true),
  ('fatema.k@mail.com', 'Fatema Khatun',  '+8801911000004', '1988-01-15', true),
  ('tanvir@mail.com',   'Tanvir Hasan',   NULL,             '2000-07-07', true),
  ('sadia.r@mail.com',  'Sadia Rahman',   '+8801611000006', NULL,         true),
  ('arif@mail.com',     'Arif Chowdhury', '+8801511000007', '1992-11-02', false),
  ('mitu@mail.com',     'Mitu Akter',     NULL,             '1999-02-28', true),
  ('imran.h@mail.com',  'Imran Hossain',  '+8801311000009', '1985-06-21', true),
  ('Rahim@Mail.com',    'Rahim Uddin',    NULL,             NULL,         true);  -- keep this row: Lesson 3.3

-- ---------------------------------------------------------------
-- Products. Look up category_id by slug instead of hard-coding numbers.
-- The scalar subquery keeps rows in the listed order (so ids are 1..18 as listed),
-- and a misspelled slug gives NULL → NOT NULL error, instead of silently skipping the row.
-- ---------------------------------------------------------------
INSERT INTO shop.products (category_id, sku, name, description, price, stock, weight_grams, is_published)
SELECT (SELECT c.id FROM shop.categories c WHERE c.slug = v.category_slug),
       v.sku, v.name, v.description, v.price, v.stock, v.weight_grams, v.is_published
FROM (VALUES
  ('kitchen',    'KIT-MUG-350',  'Ceramic Mug',          'Handmade stoneware, 350ml',  12.50, 120,  400, true),
  ('kitchen',    'KIT-TRAY-BMB', 'Bamboo Serving Tray',  NULL,                         25.00,  40,  900, true),
  ('kitchen',    'KIT-KETL-STL', 'Steel Kettle',         'Stovetop, 1.5L',             45.00,  30, 1200, true),
  ('kitchen',    'KIT-SPN-SET',  'Wooden Spoon Set',     'Set of 5',                    9.99, 200,  300, true),
  ('kitchen',    'KIT-JAR-GLS',  'Glass Storage Jar',    NULL,                          7.50,   0,  500, true),
  ('kitchen',    'KIT-PAN-CI',   'Cast Iron Pan',        'Pre-seasoned, 26cm',         59.00,  12, 2600, false),
  ('home-decor', 'DEC-CLK-WAL',  'Wall Clock',           'Silent movement',            35.99,  15,  800, true),
  ('home-decor', 'DEC-RUG-JUT',  'Jute Rug',             '120x180cm',                  89.00,   0, 3500, true),
  ('home-decor', 'DEC-FRM-A4',   'Photo Frame',          NULL,                          9.99, 200,  350, true),
  ('home-decor', 'DEC-VAS-TER',  'Terracotta Vase',      'Hand-painted',               22.00,   8, 1100, true),
  ('home-decor', 'DEC-MIR-RND',  'Round Mirror',         NULL,                         64.50,   5, 4200, false),
  ('lighting',   'LGT-LMP-TBL',  'Table Lamp',           'Warm white LED',             40.00,  22, 1500, true),
  ('lighting',   'LGT-PND-RTN',  'Rattan Pendant Light', NULL,                        129.00,   5, 2000, true),
  ('lighting',   'LGT-LMP-DSK',  'Desk Lamp',            'Adjustable arm',             32.50,  18, 1300, true),
  ('lighting',   'LGT-STR-LED',  'LED String Lights',    '10m, warm white',            14.99,  75,  250, true),
  ('textiles',   'TEX-CUS-CTN',  'Cotton Cushion Cover', '45x45cm',                    11.00,  60,  200, true),
  ('textiles',   'TEX-THR-WOL',  'Wool Throw Blanket',   NULL,                         49.00,   0, 1400, true),
  ('textiles',   'TEX-NAP-LIN',  'Linen Napkins',        'Set of 4',                   16.50,  35,  300, false)
) AS v(category_slug, sku, name, description, price, stock, weight_grams, is_published);
```

Run it:

```bash
mkdir -p seeds
psql -h localhost -U shopnest_app -d shopnest_dev -v ON_ERROR_STOP=1 -1 -f seeds/001_seed_core.sql
```

Check it:

```sql
SELECT count(*) FROM shop.categories;   -- 5
SELECT count(*) FROM shop.customers;    -- 10
SELECT count(*) FROM shop.products;     -- 18
```

> 💡 **The seed file is your reset button.** Break things freely in this lesson. Re-running the seed puts everything back, with IDs starting from 1.

From here on, the examples drop the `shop.` prefix, because `search_path` finds it (Lesson 1.4). Connect:

```bash
psql -h localhost -U shopnest_app -d shopnest_dev
```

---

## 3. INSERT

### 3.1 Basic form: always list the columns

```sql
INSERT INTO categories (name, slug) VALUES ('Bathroom', 'bathroom');
```

```sql
-- ❌ Without a column list you must supply EVERY column in table order
INSERT INTO categories VALUES (DEFAULT, 'Bathroom', 'bathroom', DEFAULT);
```

The second form breaks the moment someone adds or reorders a column. **Always name your columns.**

### 3.2 Many rows in one statement

```sql
INSERT INTO categories (name, slug) VALUES
  ('Storage', 'storage'),
  ('Kids',    'kids'),
  ('Pets',    'pets');
-- INSERT 0 3
```

One statement with 1,000 rows is **much** faster than 1,000 separate statements: it's one round trip and one transaction. For tens of thousands of rows or more, use `\copy` or `COPY` (Lesson 1.3).

### 3.3 `DEFAULT` and `DEFAULT VALUES`

```sql
INSERT INTO customers (email, full_name, is_active)
VALUES ('new@mail.com', 'New Person', DEFAULT);   -- explicitly use the column default

CREATE TEMP TABLE visits (id int GENERATED ALWAYS AS IDENTITY, at timestamptz DEFAULT now());
INSERT INTO visits DEFAULT VALUES;                 -- every column gets its default
```

### 3.4 `RETURNING`: get the generated values back

The admin screen adds a product and must open its edit page. It needs the new **ID**:

```sql
-- ❌ Two queries, and the second one is a race condition under load
INSERT INTO products (...) VALUES (...);
SELECT max(id) FROM products;      -- someone else may have inserted in between!

-- ✅ One query, always correct
INSERT INTO products (category_id, sku, name, price, stock)
VALUES (3, 'LGT-LMP-FLR', 'Floor Lamp', 79.00, 10)
RETURNING id, sku, created_at;
--  id |     sku     |          created_at
--  19 | LGT-LMP-FLR | 2026-12-17 09:15:42.11+00
```

`RETURNING` works with **INSERT, UPDATE, DELETE and MERGE**. `RETURNING *` returns whole rows. It's one of PostgreSQL's most useful features, and every Node.js example in Lesson 16 uses it.

### 3.5 `INSERT ... SELECT`: insert the result of a query

Hard-coding `category_id = 3` is fragile: is Lighting really 3 on every database? Look it up instead:

```sql
INSERT INTO products (category_id, sku, name, price, stock)
SELECT id, 'LGT-LMP-WAL', 'Wall Sconce', 55.00, 14
FROM categories
WHERE slug = 'lighting'
RETURNING id, category_id, name;
```

If the slug doesn't exist, the `SELECT` returns no rows and **nothing is inserted** (`INSERT 0 0`). The seed file uses a variation of this: a **scalar subquery** `(SELECT id FROM categories WHERE slug = ...)` for each row, which returns NULL for a misspelled slug, so the `NOT NULL` rule turns the typo into a loud error.

Copy rows from one table to another:

```sql
CREATE TEMP TABLE price_list AS SELECT sku, name, price FROM products WHERE false;  -- empty copy of the structure
INSERT INTO price_list (sku, name, price)
SELECT sku, name, price FROM products WHERE is_published;
```

### 3.6 You can't override a `GENERATED ALWAYS` ID

```sql
INSERT INTO categories (id, name, slug) VALUES (100, 'Test', 'test');
-- ERROR:  cannot insert a non-DEFAULT value into column "id"
-- DETAIL: Column "id" is an identity column defined as GENERATED ALWAYS.
-- HINT:  Use OVERRIDING SYSTEM VALUE to override.
```

That's on purpose: the database owns the IDs. (`OVERRIDING SYSTEM VALUE` exists for data migrations. Lesson 3.1 covers it.)

### 3.7 Generate test data quickly

```sql
CREATE TEMP TABLE load_test AS
SELECT g AS n, 'Product ' || g AS name, round((random() * 100)::numeric, 2) AS price
FROM generate_series(1, 100000) AS g;
SELECT count(*) FROM load_test;   -- 100000
```

`generate_series` + `INSERT ... SELECT` is how you'll create millions of rows for the performance lessons.

---

## 4. UPDATE

### 4.1 Basic form

```sql
UPDATE products
SET    price = 13.00,
       updated_at = now()
WHERE  sku = 'KIT-MUG-350';
-- UPDATE 1
```

- `SET` can change several columns, separated by commas.
- **`WHERE` decides which rows change.** Without it, **every row** changes.
- PostgreSQL reports how many rows changed (`UPDATE 1`). **Always read that number.**
- We set `updated_at` by hand for now. A trigger will do it automatically in Lesson 8.3.

### 4.2 Expressions: new value based on the old one

The 10% lighting price increase. You need the Lighting category's ID, which is 3 in the seed data, but don't take that on trust:

```sql
UPDATE products
SET    price = round(price * 1.10, 2),
       updated_at = now()
WHERE  category_id = (SELECT id FROM categories WHERE slug = 'lighting')
RETURNING sku, name, price;
--     sku      |         name         | price
-- LGT-LMP-TBL  | Table Lamp           |  44.00
-- LGT-PND-RTN  | Rattan Pendant Light | 141.90
-- ...
```

**Every expression on the right-hand side sees the row's values from *before* the update**, even if the same statement changes them:

```sql
CREATE TEMP TABLE swap (a int, b int);
INSERT INTO swap VALUES (1, 2);
UPDATE swap SET a = b, b = a;      -- swaps! no temporary variable needed
SELECT * FROM swap;                -- 2 | 1
```

### 4.3 `RETURNING` with UPDATE, and seeing the old values (PG 18+)

```sql
-- Any version: returns the NEW values
UPDATE products SET stock = stock + 5 WHERE sku = 'DEC-VAS-TER'
RETURNING sku, stock;

-- PG 18+: old and new values in one statement (useful for audit logs)
UPDATE products SET price = 24.00 WHERE sku = 'DEC-VAS-TER'
RETURNING sku, old.price AS old_price, new.price AS new_price;
--     sku      | old_price | new_price
-- DEC-VAS-TER  |     22.00 |     24.00
```

> On PG 16 or 17 the `old.` / `new.` form gives a syntax error. Use the container from Lesson 1.2, or read the old value first inside a transaction.

### 4.4 `UPDATE ... FROM`: update from another table

**Scenario:** a supplier delivery arrives. The delivery note is a list of SKUs and quantities:

```sql
UPDATE products AS p
SET    stock      = p.stock + d.qty,
       updated_at = now()
FROM (VALUES
        ('KIT-JAR-GLS', 100),
        ('DEC-RUG-JUT',  10),
        ('TEX-THR-WOL',  25),
        ('NOPE-999',     50)        -- unknown SKU: simply doesn't match
     ) AS d(sku, qty)
WHERE  p.sku = d.sku
RETURNING p.sku, p.stock;
-- UPDATE 3   ← only 3: the unknown SKU matched nothing
```

The rows in `FROM` are joined to the target using the `WHERE` condition. In real life `d` would be a staging table loaded with `\copy` from the supplier's CSV.

> ⚠️ If a product matches **more than one** row in `FROM` (for example, a SKU listed twice in the delivery), only **one** of those rows is applied, and you can't predict which. The quantities are **not** added together. Add up duplicates first (Lesson 2.6) when that can happen.

### 4.5 Atomic stock updates: selling the last item

A shopper buys 2 Rattan Pendant Lights. Here's the naive way:

```sql
-- ❌ Read in the app, check in the app, then write
SELECT stock FROM products WHERE sku = 'LGT-PND-RTN';   -- app sees 5
-- app: 5 >= 2, OK → new stock = 3
UPDATE products SET stock = 3 WHERE sku = 'LGT-PND-RTN';
```

Two shoppers doing this at the same time both read `5` and both write `3`, so **4 items sell but only 2 come off the stock count**. This is called a **lost update**.

✅ **Do the check and the change in one statement:**

```sql
UPDATE products
SET    stock = stock - 2,
       updated_at = now()
WHERE  sku = 'LGT-PND-RTN'
  AND  stock >= 2                   -- the guard
RETURNING stock;
```

| Result | Meaning |
|--------|---------|
| `UPDATE 1` + new stock | ✅ Sold. Stock was reduced safely. |
| `UPDATE 0` | ❌ Not enough stock. Show "sold out" to the shopper. |

Why is this safe? `stock = stock - 2` uses the row's **current** value at the moment it changes, and PostgreSQL **locks the row** while it updates it. A second, simultaneous `UPDATE` waits, then checks the guard again with the new stock value. Lesson 11 explains how this works inside. Remember the pattern now: **let the database do the arithmetic and the check together.**

Try it until it runs out:

```sql
UPDATE products SET stock = stock - 2 WHERE sku = 'LGT-PND-RTN' AND stock >= 2 RETURNING stock;  -- 1
UPDATE products SET stock = stock - 2 WHERE sku = 'LGT-PND-RTN' AND stock >= 2 RETURNING stock;  -- UPDATE 0
```

---

## 5. DELETE

### 5.1 Basic form

```sql
DELETE FROM categories WHERE slug = 'pets'
RETURNING id, name;
-- DELETE 1
```

### 5.2 Foreign keys protect you

```sql
DELETE FROM categories WHERE slug = 'kitchen';
-- ERROR:  update or delete on table "categories" violates foreign key constraint
--         "products_category_id_fkey" on table "products"
-- DETAIL: Key (id)=(1) is still referenced from table "products".
```

You can't delete a category while products still use it. That's the `REFERENCES` from migration 001 at work. Lesson 3.2 covers the options (`RESTRICT`, `CASCADE`, `SET NULL`).

### 5.3 `DELETE ... USING`: delete based on another table

Remove the **unpublished textiles** products. The condition needs the `categories` table:

```sql
DELETE FROM products AS p
USING  categories AS c
WHERE  c.id = p.category_id
  AND  c.slug = 'textiles'
  AND  NOT p.is_published
RETURNING p.sku, p.name;
--     sku      |     name
-- TEX-NAP-LIN  | Linen Napkins
```

(The same thing can be written with a subquery: `WHERE category_id IN (SELECT id FROM categories WHERE slug = 'textiles')`. Both are fine.)

### 5.4 Archive, then delete: one statement with `WITH`

Before deleting discontinued products, the business wants a copy. A **data-modifying CTE** does both in one statement (Lesson 5.1 explains `WITH` properly):

```sql
CREATE TEMP TABLE products_archive (LIKE products);
ALTER TABLE products_archive ADD COLUMN archived_at timestamptz NOT NULL DEFAULT now();

WITH removed AS (
    DELETE FROM products
    WHERE  NOT is_published AND stock < 10
    RETURNING *
)
INSERT INTO products_archive
SELECT *, now() FROM removed;
-- INSERT 0 1   (Round Mirror: unpublished, stock 5)

SELECT sku, name, archived_at FROM products_archive;
```

The delete and the insert happen in **one statement**, so a row can never end up deleted without being archived.

### 5.5 Should you delete at all?

In real shops you often **don't** delete business data:

| Instead of `DELETE`... | Do this | Why |
|------------------------|---------|-----|
| Deleting a customer | `UPDATE customers SET is_active = false` | Their old orders still need them (accounting, the law) |
| Deleting a product | `is_published = false` | Old orders reference it |
| Deleting anything you might need back | A `deleted_at timestamptz` column (**soft delete**) | You can undo it, and you can audit it. Lesson 12.3. |

Delete for real when the data truly has no value: expired sessions, temporary tokens, test data, or personal data a customer has asked you to remove (GDPR).

---

## 6. Safety habits

A missing `WHERE` in `UPDATE` or `DELETE` is one of the most common, and most expensive, mistakes in the industry.

### Habit 1: write the SELECT first

```sql
-- Step 1: see exactly which rows match
SELECT id, sku, name, price FROM products WHERE category_id = 2 AND price < 30;
-- Step 2: once it's right, change only the first line
UPDATE products SET price = price + 1    WHERE category_id = 2 AND price < 30;
```

### Habit 2: wrap it in a transaction and check the count

```sql
BEGIN;
DELETE FROM customers WHERE NOT is_active;
-- DELETE 1     ← what you expected?  (DELETE 10 would mean something's wrong!)
SELECT count(*) FROM customers;            -- check
COMMIT;   -- or ROLLBACK;
```

### Habit 3: use `RETURNING` to see what changed

```sql
UPDATE ... RETURNING id, old_column, new_column;   -- look at it before COMMIT
```

### Habit 4: give yourself a safety net in psql

```
\set ON_ERROR_ROLLBACK interactive     -- from Lesson 1.3
```

…and in production, connect with a **read-only role** unless you mean to change something.

> 🧯 **If it already happened:** a committed `DELETE` can't be rolled back. Recovery means restoring from a backup to a point in time (Lesson 14.2). That's why habits 1 to 3 exist.

---

## 7. Reset

Finished experimenting? Restore the clean data:

```bash
psql -h localhost -U shopnest_app -d shopnest_dev -v ON_ERROR_STOP=1 -1 -f seeds/001_seed_core.sql
```

**Every later lesson assumes this clean seed data.** Re-run it whenever your results don't match the lesson.

---

## 8. Common mistakes

| ❌ Mistake | ✅ Fix |
|-----------|-------|
| `INSERT INTO t VALUES (...)` with no column list | Always list the columns |
| `SELECT max(id)` after inserting | `RETURNING id` |
| Hard-coding foreign key IDs (`category_id = 3`) | Look them up: `INSERT ... SELECT ... WHERE slug = ...` |
| `UPDATE` or `DELETE` without `WHERE` | SELECT first, `BEGIN`, check the count |
| Read stock in the app, then write a new number | `SET stock = stock - n WHERE ... AND stock >= n` |
| Many single-row inserts in a loop | One multi-row `INSERT`, or `\copy` |
| `UPDATE ... FROM` with duplicate keys in the source | Add up or remove duplicates first |
| `DELETE` business data such as customers and orders | `is_active` / soft delete |
| Forgetting `updated_at = now()` | Include it (a trigger automates this in Lesson 8.3) |
| Ignoring the `UPDATE 0` result | `0` usually means "not found" or "the guard failed". Handle it in the app. |

---

## 9. Exercises

Start from a fresh seed. Use `RETURNING` in every statement that changes data.

**Q1.** Add a new category, **Bathroom** (`bathroom`), and in the **same statement** get its `id` and `created_at` back.

**Q2.** Add two bathroom products in one statement, **without** typing the category ID. Look it up by slug:
- `BTH-TWL-CTN`, Cotton Bath Towel, 18.00, stock 50, 600 g, published
- `BTH-SOP-CER`, Ceramic Soap Dish, 8.50, stock 30, 250 g, published

**Q3.** Mark every product with `stock = 0` as unpublished, and return the SKUs that changed. How many rows changed?

**Q4.** Black Friday: reduce every **Kitchen** product priced **over 20.00** by 15%, rounded to 2 decimal places. Use a transaction, check the result with `RETURNING`, then `COMMIT`.

**Q5.** Write the safe "sell" statement for a customer buying **3 Terracotta Vases** (`DEC-VAS-TER`). Run it until it fails. What's the stock after each run, and what does the failed run return?

**Q6.** Customer `karim@mail.com` updates their profile: phone `+8801722000002`, date of birth `1993-03-08`. Write one `UPDATE` that changes both fields and `updated_at`.

**Q7.** Restock from this delivery with a single `UPDATE ... FROM`, and return each SKU with its **new** stock:
```
KIT-MUG-350  +30
LGT-PND-RTN  +10
DEC-CLK-WAL  +5
```

**Q8.** Delete every customer who is **inactive** and has **no phone number**, inside a transaction. Predict the count before you run it. (Hint: check the seed data.) Then `ROLLBACK`.

**Q9. (Challenge)** Using a data-modifying `WITH`, move every **unpublished** product into a `TEMP` archive table **and** delete it from `products`, in one statement. Return how many were moved.

**Q10. (Thinking)** Why is `UPDATE products SET stock = stock - 1 WHERE id = 5 AND stock >= 1` safe when 100 shoppers run it at the same moment, while "SELECT the stock, subtract in JavaScript, UPDATE with the new number" is not?

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
INSERT INTO categories (name, slug) VALUES ('Bathroom', 'bathroom')
RETURNING id, created_at;
--  id |          created_at
--   6 | 2026-12-17 ...
```

**A2.**
```sql
INSERT INTO products (category_id, sku, name, price, stock, weight_grams, is_published)
SELECT c.id, v.sku, v.name, v.price, v.stock, v.weight_grams, true
FROM (VALUES
        ('BTH-TWL-CTN', 'Cotton Bath Towel', 18.00, 50, 600),
        ('BTH-SOP-CER', 'Ceramic Soap Dish',  8.50, 30, 250)
     ) AS v(sku, name, price, stock, weight_grams)
JOIN categories c ON c.slug = 'bathroom'
RETURNING id, sku, category_id;
```

**A3.**
```sql
UPDATE products
SET    is_published = false, updated_at = now()
WHERE  stock = 0 AND is_published
RETURNING sku;
-- KIT-JAR-GLS, DEC-RUG-JUT, TEX-THR-WOL   → UPDATE 3
```
(`AND is_published` skips rows that are already unpublished, so `updated_at` isn't changed for nothing.)

**A4.**
```sql
BEGIN;
UPDATE products
SET    price = round(price * 0.85, 2), updated_at = now()
WHERE  category_id = (SELECT id FROM categories WHERE slug = 'kitchen')
  AND  price > 20.00
RETURNING sku, name, price;
-- KIT-TRAY-BMB | Bamboo Serving Tray | 21.25
-- KIT-KETL-STL | Steel Kettle        | 38.25
-- KIT-PAN-CI   | Cast Iron Pan       | 50.15
COMMIT;
```

**A5.**
```sql
UPDATE products
SET    stock = stock - 3, updated_at = now()
WHERE  sku = 'DEC-VAS-TER' AND stock >= 3
RETURNING stock;
```
Seed stock is 8 → **5** → **2** → then `UPDATE 0` with **no rows returned**, because 2 < 3 makes the guard fail. The app treats "0 rows" as "not enough stock".

**A6.**
```sql
UPDATE customers
SET    phone = '+8801722000002',
       date_of_birth = '1993-03-08',
       updated_at = now()
WHERE  email = 'karim@mail.com'
RETURNING id, email, phone, date_of_birth;
```

**A7.**
```sql
UPDATE products AS p
SET    stock = p.stock + d.qty, updated_at = now()
FROM (VALUES ('KIT-MUG-350', 30), ('LGT-PND-RTN', 10), ('DEC-CLK-WAL', 5)) AS d(sku, qty)
WHERE  p.sku = d.sku
RETURNING p.sku, p.stock;
-- KIT-MUG-350 | 150
-- LGT-PND-RTN |  15
-- DEC-CLK-WAL |  20
```
(The row order may differ. Lesson 2.5 covers `ORDER BY`.)

**A8.**
```sql
BEGIN;
DELETE FROM customers
WHERE  NOT is_active AND phone IS NULL
RETURNING email;
-- DELETE 0
ROLLBACK;
```
The prediction is **0**. The only inactive customer (Arif) **has** a phone number. Note `phone IS NULL`, not `phone = NULL` (Lesson 2.1), which would match nothing even if such a customer existed.

**A9.**
```sql
CREATE TEMP TABLE unpublished_archive (LIKE products);

WITH moved AS (
    DELETE FROM products
    WHERE  NOT is_published
    RETURNING *
)
INSERT INTO unpublished_archive
SELECT * FROM moved;
-- INSERT 0 3   (Cast Iron Pan, Round Mirror, Linen Napkins)
```
Reset with the seed file afterwards.

**A10.** In the single-statement version, PostgreSQL reads the **current** stock, checks the guard and writes the new value **while holding a lock on that row**. The other 99 transactions queue up, and each one checks `stock >= 1` again against the newly committed value. Stock can never go below zero and no sale is lost.
In the app version, the read and the write are **separate steps**. Many shoppers read the same old value (say 5) before anyone writes, then each writes `5 - 1 = 4`. Most of the decreases are lost and items get **oversold**. Lesson 11 shows other fixes too (`SELECT ... FOR UPDATE`, isolation levels), but the single-statement guard is the simplest.

</details>

---

## Summary

- **Always list columns** in `INSERT`, and insert many rows per statement.
- **`RETURNING`** gives you generated IDs and changed rows straight away. Never use `SELECT max(id)`.
- **`INSERT ... SELECT`** lets you look up foreign keys by a meaningful value (slug, SKU) instead of hard-coding IDs.
- In `UPDATE`, the right-hand side sees the **old** row values. **`UPDATE ... FROM`** updates from a list or another table.
- **Atomic guard pattern:** `SET stock = stock - n WHERE ... AND stock >= n`. A count of `0` means "can't do it".
- **`DELETE ... USING`** and **`WITH ... DELETE ... RETURNING`** let you archive and delete in one statement.
- Prefer **deactivating** or **soft deleting** business data.
- **Safety habits:** SELECT first, `BEGIN`, read the row count, use `RETURNING`, then `COMMIT`.
- ShopNest now has **5 categories, 10 customers and 18 products** from `seeds/001_seed_core.sql`.

**Next:** [Lesson 2.4: SELECT & Filtering](4_select_filtering.md). You'll answer real questions about the catalog: "products under $20", "customers with no phone number", "everything with 'lamp' in the name".
