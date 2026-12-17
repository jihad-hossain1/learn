# Lesson 3.3: Constraints

> **Level:** Intermediate · **Time:** about 75 minutes · **Needs:** Lesson 3.2 (migrations 001 to 003 applied, `./seeds/reset.sh` working)

## What you'll learn

1. Why rules belong **in the database**, not only in the app
2. **`NOT NULL`** and **`DEFAULT`** (a recap, with new details)
3. **`UNIQUE`**: single-column, multi-column, NULL behaviour, `NULLS NOT DISTINCT`
4. **Unique indexes:** case-insensitive (`lower(email)`) and **partial** ("only one open cart")
5. **`CHECK`:** column and table rules, the **NULL loophole**, and what a CHECK can't do
6. Adding constraints to tables that already have data, including **cleaning up duplicates first**
7. Turning constraint errors into **friendly app messages** (SQLSTATE codes)
8. **Migration 004:** every ShopNest rule that's still missing

> 🔄 **Reset first:** `./seeds/reset.sh`

---

## 1. The ShopNest problem

The bug tracker is filling up:

| Bug | Why the database allowed it |
|-----|-----------------------------|
| "Rahim has two accounts: `rahim@mail.com` and `Rahim@Mail.com`" | No uniqueness on email (ignoring case) |
| "Two products share SKU `KIT-MUG-350` and the warehouse shipped the wrong one" | No uniqueness on SKU |
| "Product price shows **-$5.00**" | No rule that price ≥ 0 |
| "Stock is **-3**" | No rule that stock ≥ 0 |
| "Order status is `shiped`, and the dashboard doesn't count it" | No list of allowed statuses |
| "Phone number `01711` can't receive SMS" | No format rule |

The app *has* validation, but the bad data still got in: through an admin script, a CSV import, a bug in one endpoint, or a manual fix in `psql`.

> 🔑 **App validation is for user experience** (fast, friendly messages). **Database constraints are for correctness** (they apply to *every* write, from *every* source, *forever*). You want both.

---

## 2. The constraint toolkit

| Constraint | Rule | Lesson |
|------------|------|--------|
| `NOT NULL` | A value is required | 2.2, here |
| `DEFAULT` | The value used when none is given (not really a constraint, but related) | 2.2, here |
| `PRIMARY KEY` | Unique + not null identifier | 3.1 |
| `FOREIGN KEY` | The value must exist in another table | 3.2 |
| **`UNIQUE`** | No duplicates | **here** |
| **`CHECK`** | A condition each row must satisfy | **here** |
| `EXCLUDE` | No two rows may "conflict", e.g. overlapping date ranges | 6.4 |

---

## 3. NOT NULL and DEFAULT, revisited

```sql
-- Adding NOT NULL fails while NULLs exist (Lesson 2.2)
ALTER TABLE customers ALTER COLUMN phone SET NOT NULL;
-- ERROR:  column "phone" of relation "customers" contains null values
```

When should a column be `NOT NULL`? Ask: **"Does a row make sense without this value?"**

| Column | NOT NULL? | Why |
|--------|-----------|-----|
| `products.price` | ✅ | A product without a price can't be sold |
| `products.description` | ❌ | Optional content |
| `customers.phone` | ❌ | Not everyone gives one |
| `orders.status` | ✅ + `DEFAULT 'pending'` | Every order is in *some* state |

> 💡 `DEFAULT` only applies when the column is **left out** of the `INSERT`. An explicit `NULL` is **not** replaced by the default. It's rejected by `NOT NULL`, or stored as NULL if the column allows it.

---

## 4. UNIQUE

### 4.1 Single column

```sql
ALTER TABLE products ADD CONSTRAINT products_sku_key UNIQUE (sku);
```

Like a primary key, a `UNIQUE` constraint **creates a unique B-tree index**, which is why `WHERE sku = 'KIT-MUG-350'` is fast afterwards.

### 4.2 Several columns: unique combinations

"A customer can have several saved addresses, but each label (`home`, `office`) only once":

```sql
CREATE TEMP TABLE addr (customer_id bigint, label text, UNIQUE (customer_id, label));
INSERT INTO addr VALUES (1, 'home'), (1, 'office'), (2, 'home');   -- ✅ all combinations differ
INSERT INTO addr VALUES (1, 'home');
-- ERROR:  duplicate key value violates unique constraint "addr_customer_id_label_key"
-- DETAIL: Key (customer_id, label)=(1, home) already exists.
```

### 4.3 NULL and UNIQUE

```sql
CREATE TEMP TABLE u1 (code text UNIQUE);
INSERT INTO u1 VALUES (NULL), (NULL);     -- ✅ both accepted!
SELECT count(*) FROM u1;                   -- 2
```

By default, **NULLs don't count as duplicates of each other**, because two unknowns aren't known to be equal. That's usually what you want: many customers can have *no* phone, but no two can share the *same* phone.

When you want "at most one NULL" (PG 15+):

```sql
CREATE TEMP TABLE u2 (code text UNIQUE NULLS NOT DISTINCT);
INSERT INTO u2 VALUES (NULL);
INSERT INTO u2 VALUES (NULL);
-- ERROR:  duplicate key value violates unique constraint "u2_code_key"
-- DETAIL: Key (code)=(null) already exists.
```

---

## 5. Unique indexes: rules a plain UNIQUE can't express

### 5.1 Case-insensitive uniqueness (the Rahim bug)

You might think a plain `UNIQUE (email)` fixes it. Try it:

```sql
BEGIN;
ALTER TABLE customers ADD CONSTRAINT test_email_key UNIQUE (email);
-- ✅ succeeds!?
ROLLBACK;
```

It succeeds, because `'rahim@mail.com'` and `'Rahim@Mail.com'` **are** different strings. A plain `UNIQUE` would never have caught this bug.

The rule we actually want is "unique **after lowercasing**". A `UNIQUE` *constraint* can only list columns, but a unique *index* can be built on an **expression**:

```sql
CREATE UNIQUE INDEX customers_email_lower_key ON customers (lower(email));
-- ERROR:  could not create unique index "customers_email_lower_key"
-- DETAIL: Key (lower(email))=(rahim@mail.com) is duplicated.
```

The index **refuses to exist** while duplicates do. That's the right behaviour: first clean up the data (section 7), then add the rule.

> Bonus: the same index speeds up the login lookup, `WHERE lower(email) = lower($1)`. (Other options are the `citext` extension, a case-insensitive collation, or storing emails already lowercased with `CHECK (email = lower(email))`.)

### 5.2 Partial unique index: "only one open cart"

A customer may have many **checked-out** carts, but only **one open** cart at a time:

```sql
CREATE TEMP TABLE carts (
    id          int GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    customer_id bigint NOT NULL,
    status      text   NOT NULL
);
CREATE UNIQUE INDEX one_open_cart ON carts (customer_id) WHERE status = 'open';

INSERT INTO carts (customer_id, status)
VALUES (1, 'open'), (1, 'checked_out'), (1, 'checked_out');      -- ✅
INSERT INTO carts (customer_id, status) VALUES (1, 'open');
-- ERROR:  duplicate key value violates unique constraint "one_open_cart"
-- DETAIL: Key (customer_id)=(1) already exists.
```

Uniqueness applies **only to rows matching the `WHERE`**. Other classic uses: "SKU unique among *non-deleted* products" (soft delete, Lesson 12.3), and "one *default* address per customer".

| | `UNIQUE` constraint | Unique index |
|-|--------------------|--------------|
| Columns | ✅ | ✅ |
| Expressions (`lower(email)`) | ❌ | ✅ |
| Partial (`WHERE …`) | ❌ | ✅ |
| Can be the target of a foreign key | ✅ | ✅ (if not partial or an expression) |
| Shown in `\d` as | `UNIQUE CONSTRAINT` | an ordinary unique index |

---

## 6. CHECK

A `CHECK` is a boolean expression that **every row** must satisfy.

### 6.1 Column and table checks

```sql
-- On one column
price numeric(12,2) NOT NULL CONSTRAINT products_price_chk CHECK (price >= 0)

-- Across several columns (table-level): the "was" price must be higher than the price
CONSTRAINT products_compare_at_price_chk CHECK (compare_at_price > price)
```

A multi-column check protects **both directions**. If the Table Lamp's "was" price is 49.00 and someone raises its price to 55.00:

```sql
UPDATE products SET price = 55.00 WHERE sku = 'LGT-LMP-TBL';
-- ERROR:  new row for relation "products" violates check constraint "products_compare_at_price_chk"
```

### 6.2 ⚠️ The NULL loophole

A `CHECK` **fails only when the expression is `false`**. If it's `NULL` (unknown), the row **passes**:

```sql
CREATE TEMP TABLE ck (a int CHECK (a > 0), b int, c int, CHECK (b < c));
INSERT INTO ck VALUES (NULL, NULL, 5);     -- ✅ accepted!  NULL > 0 → unknown → pass
INSERT INTO ck VALUES (0, 1, 2);           -- ❌ a > 0 is false
INSERT INTO ck VALUES (1, 3, 2);           -- ❌ b < c is false
```

That's convenient for **optional** columns: `CHECK (phone ~ '^\+…')` doesn't reject customers without a phone, and `compare_at_price > price` doesn't reject products that aren't on sale. But if a value is **required**, `CHECK` alone isn't enough. **Add `NOT NULL`** as well.

### 6.3 Conditional rules: "if A then B"

"A **published** product must have a description." In logic, "A implies B" = **`NOT A OR B`**:

```sql
CHECK (NOT is_published OR description IS NOT NULL)
```

(You'll add this one in exercise Q4. The existing data breaks it.)

### 6.4 What a CHECK can't do

```sql
ALTER TABLE products ADD CONSTRAINT x CHECK (category_id IN (SELECT id FROM categories));
-- ERROR:  cannot use subquery in check constraint
```

| Rule | Tool |
|------|------|
| Condition on **this row's** values | ✅ `CHECK` |
| The value must exist in another table | `FOREIGN KEY` |
| Depends on **other rows** or tables ("a customer may have at most 5 open orders") | Trigger (Lesson 8.3) or app logic with locking |
| No two rows overlap | `EXCLUDE` (Lesson 6.4) |

**Also avoid functions whose result changes over time**, like `now()` or `current_date`:

```sql
ALTER TABLE customers ADD CONSTRAINT dob_not_future CHECK (date_of_birth <= current_date);
-- ⚠️ PostgreSQL ACCEPTS this... but it's checked only when a row is written.
```

PostgreSQL assumes a CHECK result never changes. A rule based on "today" can make a **backup fail to restore** later, or allow rows that are valid today and invalid tomorrow (`expires_at > now()`). Put time-based rules in the app or a trigger.

### 6.5 Regex checks for formats

```sql
CHECK (sku   ~ '^[A-Z0-9]+(-[A-Z0-9]+)*$')        -- KIT-MUG-350 ✅   kit-mug ❌   'KIT-MUG ' ❌ (space)
CHECK (slug  ~ '^[a-z0-9]+(-[a-z0-9]+)*$')        -- home-decor ✅    Home Decor ❌
CHECK (phone ~ '^\+[1-9][0-9]{7,14}$')            -- E.164: +8801711000001 ✅   01711000000 ❌
CHECK (currency ~ '^[A-Z]{3}$')                   -- USD ✅  usd ❌
CHECK (email ~ '^[^@\s]+@[^@\s]+\.[^@\s]+$')      -- a sanity check, NOT full email validation
```

> 💡 Keep database regexes **simple and lenient**. They catch obvious garbage. The only real email validation is sending a confirmation email. (Regex syntax is covered in Lesson 5.6.)

### 6.6 A list of allowed values

```sql
CHECK (status IN ('pending', 'paid', 'shipped', 'delivered', 'cancelled', 'refunded'))
```

Compared with an `enum` type or a lookup table, this is the simplest option and easy to change (drop and re-add the constraint). Lesson 6.3 compares all three.

---

## 7. Cleaning up existing data first

A constraint can only be added when **all existing rows** satisfy it. The workflow:

```
1. FIND violators   →   2. FIX or MERGE them   →   3. ADD the constraint
```

### 7.1 Find

```sql
-- Duplicate emails, ignoring case (you wrote this in Lesson 2.6, Q8)
SELECT lower(email), count(*), array_agg(id ORDER BY id)
FROM   customers
GROUP  BY lower(email)
HAVING count(*) > 1;
--      lower      | count | array_agg
--  rahim@mail.com |     2 | {1,10}

-- Rows that would break a CHECK: query the NEGATED condition
SELECT id, sku, price FROM products WHERE NOT (price >= 0);
```

### 7.2 Merge duplicates (don't just delete them)

The duplicate account might have orders, referrals, addresses… Deleting it would fail (FK `RESTRICT`), or worse, cascade. The safe pattern is **move the children to the account you keep, then delete**:

```sql
-- keep id 1, remove id 10
UPDATE orders    SET customer_id    = 1 WHERE customer_id    = 10;
UPDATE customers SET referred_by_id = 1 WHERE referred_by_id = 10;
DELETE FROM customers WHERE id = 10;
```

Migration 004 below does this **for every** case-duplicate, not just Rahim. It uses a window function, `min(id) OVER (PARTITION BY lower(email))`, which means "the smallest id among rows with the same lowercased email". Lesson 5.3 explains window functions in detail.

### 7.3 Big tables: `NOT VALID` works for CHECK too

```sql
CREATE TEMP TABLE pr (price numeric);
INSERT INTO pr VALUES (5), (-3);

ALTER TABLE pr ADD CONSTRAINT pr_chk CHECK (price >= 0);
-- ERROR:  check constraint "pr_chk" of relation "pr" is violated by some row

ALTER TABLE pr ADD CONSTRAINT pr_chk CHECK (price >= 0) NOT VALID;   -- new rows are checked now
INSERT INTO pr VALUES (-1);                                           -- ❌ blocked
UPDATE pr SET price = 0 WHERE price < 0;                              -- fix the old rows
ALTER TABLE pr VALIDATE CONSTRAINT pr_chk;                            -- ✅ check everything
```

The same method as foreign keys in Lesson 3.2. (`UNIQUE` has no `NOT VALID`. On a big table you use `CREATE UNIQUE INDEX CONCURRENTLY` instead, covered in Lesson 12.4.)

---

## 8. Migration 004: ShopNest's rules

Create `migrations/004_constraints.sql`:

```sql
-- migrations/004_constraints.sql
-- Business rules: uniqueness, valid values, non-negative amounts.
-- Run as shopnest_app:
--   psql -h localhost -U shopnest_app -d shopnest_dev -v ON_ERROR_STOP=1 -1 \
--        -f migrations/004_constraints.sql

-- ---------------------------------------------------------------
-- 0. Data fix: merge customer accounts whose emails differ only by case.
--    Keep the oldest account (lowest id); move its orders and referrals first.
-- ---------------------------------------------------------------
CREATE TEMP TABLE customer_merge ON COMMIT DROP AS
SELECT id, min(id) OVER (PARTITION BY lower(email)) AS keep_id
FROM   shop.customers;

UPDATE shop.orders o
SET    customer_id = m.keep_id
FROM   customer_merge m
WHERE  o.customer_id = m.id AND m.id <> m.keep_id;

UPDATE shop.customers c
SET    referred_by_id = m.keep_id
FROM   customer_merge m
WHERE  c.referred_by_id = m.id AND m.id <> m.keep_id;

DELETE FROM shop.customers c
USING  customer_merge m
WHERE  c.id = m.id AND m.id <> m.keep_id;

-- ---------------------------------------------------------------
-- 1. categories
-- ---------------------------------------------------------------
ALTER TABLE shop.categories
    ADD CONSTRAINT categories_name_key  UNIQUE (name),
    ADD CONSTRAINT categories_slug_key  UNIQUE (slug),
    ADD CONSTRAINT categories_slug_format_chk
        CHECK (slug ~ '^[a-z0-9]+(-[a-z0-9]+)*$');

-- ---------------------------------------------------------------
-- 2. customers
-- ---------------------------------------------------------------
CREATE UNIQUE INDEX customers_email_lower_key ON shop.customers (lower(email));

ALTER TABLE shop.customers
    ADD CONSTRAINT customers_email_format_chk
        CHECK (email ~ '^[^@\s]+@[^@\s]+\.[^@\s]+$'),
    ADD CONSTRAINT customers_full_name_not_blank_chk
        CHECK (btrim(full_name) <> ''),
    ADD CONSTRAINT customers_phone_e164_chk
        CHECK (phone ~ '^\+[1-9][0-9]{7,14}$'),
    ADD CONSTRAINT customers_date_of_birth_chk
        CHECK (date_of_birth >= DATE '1900-01-01'),
    ADD CONSTRAINT customers_not_self_referred_chk
        CHECK (referred_by_id <> id);

-- ---------------------------------------------------------------
-- 3. products
-- ---------------------------------------------------------------
ALTER TABLE shop.products
    ADD COLUMN compare_at_price numeric(12,2);

ALTER TABLE shop.products
    ADD CONSTRAINT products_sku_key UNIQUE (sku),
    ADD CONSTRAINT products_sku_format_chk
        CHECK (sku ~ '^[A-Z0-9]+(-[A-Z0-9]+)*$'),
    ADD CONSTRAINT products_price_chk        CHECK (price >= 0),
    ADD CONSTRAINT products_stock_chk        CHECK (stock >= 0),
    ADD CONSTRAINT products_weight_grams_chk CHECK (weight_grams > 0),
    ADD CONSTRAINT products_compare_at_price_chk
        CHECK (compare_at_price > price);       -- the "was" price must be higher

COMMENT ON COLUMN shop.products.compare_at_price IS
    'Optional "was" price shown crossed out. Must be greater than price.';

-- ---------------------------------------------------------------
-- 4. orders
-- ---------------------------------------------------------------
ALTER TABLE shop.orders
    ADD CONSTRAINT orders_status_chk
        CHECK (status IN ('pending', 'paid', 'shipped', 'delivered', 'cancelled', 'refunded')),
    ADD CONSTRAINT orders_total_amount_chk CHECK (total_amount >= 0),
    ADD CONSTRAINT orders_currency_chk     CHECK (currency ~ '^[A-Z]{3}$');
```

```bash
psql -h localhost -U shopnest_app -d shopnest_dev -v ON_ERROR_STOP=1 -1 -f migrations/004_constraints.sql
```

```sql
SELECT count(*) FROM customers;   -- 9   (the duplicate Rahim was merged into id 1)
```

Design notes:
- **Step 0 runs first, in the same transaction.** If any constraint below fails, the merge is rolled back too, so it's all or nothing (Lesson 2.2).
- `CREATE TEMP TABLE … ON COMMIT DROP` makes a scratch table that disappears when the migration commits.
- The CHECKs on optional columns (`phone`, `date_of_birth`, `weight_grams`, `compare_at_price`, `referred_by_id`) rely on the **NULL loophole** on purpose: missing is fine, wrong is not.
- `customers_not_self_referred_chk` compares two columns of the same row: nobody can refer themselves.

### 8.1 Now the seed is caught too

Run the reset:

```bash
./seeds/reset.sh
```

```
→ 001_seed_core.sql
psql:001_seed_core.sql:NN: ERROR:  duplicate key value violates unique constraint "customers_email_lower_key"
DETAIL:  Key (lower(email))=(rahim@mail.com) already exists.
```

🎉 The constraint caught the **seed file's own duplicate**, the row marked "keep this row: Lesson 3.3". Its job is done. **Delete this line** from `seeds/001_seed_core.sql`, and end the previous line with `;` instead of `,`:

```sql
  ('Rahim@Mail.com',    'Rahim Uddin',    NULL,             NULL,         true);  -- keep this row: Lesson 3.3
```

So the last customer row becomes:

```sql
  ('imran.h@mail.com',  'Imran Hossain',  '+8801311000009', '1985-06-21', true);
```

```bash
./seeds/reset.sh        # ✅ now passes
```

> From now on the seed has **9 customers**. Earlier lessons showed outputs with 10. That's expected.

---

## 9. Seeing constraints at work

```sql
INSERT INTO customers (email, full_name) VALUES ('RAHIM@mail.com', 'X');
-- ERROR:  duplicate key value violates unique constraint "customers_email_lower_key"
-- DETAIL: Key (lower(email))=(rahim@mail.com) already exists.

INSERT INTO customers (email, full_name, phone) VALUES ('ok@mail.com', 'X', '01711000000');
-- ERROR:  new row for relation "customers" violates check constraint "customers_phone_e164_chk"

UPDATE products SET stock = stock - 500 WHERE sku = 'KIT-MUG-350';
-- ERROR:  new row for relation "products" violates check constraint "products_stock_chk"

UPDATE orders SET status = 'shiped' WHERE id = 1;
-- ERROR:  new row for relation "orders" violates check constraint "orders_status_chk"

INSERT INTO categories (name, slug) VALUES ('Garden 2', 'Garden Stuff');
-- ERROR:  new row for relation "categories" violates check constraint "categories_slug_format_chk"
```

### A safety net for stock

Remember the atomic sell from Lesson 2.3, `… WHERE stock >= n`? `products_stock_chk` is the **safety net** behind it. Even if some code forgets the guard, stock can **never** go negative:

```sql
UPDATE products SET stock = stock - 200 WHERE sku = 'KIT-MUG-350';   -- no guard!
-- ERROR:  ... violates check constraint "products_stock_chk"
```

Keep the guard anyway. `UPDATE 0` is a clean "sold out" answer for the app, and the CHECK catches the bugs.

---

## 10. Friendly error messages in the app

Every constraint error comes with a **SQLSTATE code** and the **constraint name**:

```
\errverbose
ERROR:  23514: new row for relation "products" violates check constraint "products_price_chk"
SCHEMA NAME:  shop
TABLE NAME:  products
CONSTRAINT NAME:  products_price_chk
```

| SQLSTATE | Name | Caused by |
|----------|------|-----------|
| `23502` | not_null_violation | NOT NULL |
| `23503` | foreign_key_violation | FOREIGN KEY |
| `23505` | unique_violation | PRIMARY KEY / UNIQUE / unique index |
| `23514` | check_violation | CHECK |

In Node.js (`pg` driver), these arrive as `err.code` and `err.constraint`:

```js
const messages = {
  customers_email_lower_key:  'An account with this email already exists.',
  customers_phone_e164_chk:   'Phone must look like +8801711000000.',
  products_sku_key:           'That SKU is already used by another product.',
  products_stock_chk:         'Not enough stock.',
};

try {
  await pool.query('INSERT INTO customers (email, full_name, phone) VALUES ($1, $2, $3)', [email, name, phone]);
} catch (err) {
  if (err.code?.startsWith('23')) {                 // integrity constraint violation
    return res.status(409).json({ error: messages[err.constraint] ?? 'Invalid data.' });
  }
  throw err;
}
```

This is why **naming constraints well** (Lesson 3.2) pays off: the name is your key to the message.

> 🔐 Don't send the raw PostgreSQL message to the browser. The `DETAIL: Failing row contains (…)` line includes **the whole row**, which may contain emails, phone numbers or other private data. The same goes for application logs that are widely accessible.

> 💡 For "insert, or do something else if it already exists", don't catch `23505`. Use `INSERT … ON CONFLICT` (Lesson 7.2).

---

## 11. Inspecting constraints

```sql
\d products
-- Indexes:            … "products_sku_key" UNIQUE CONSTRAINT, btree (sku)
-- Check constraints:  "products_price_chk" CHECK (price >= 0::numeric) …

-- Every UNIQUE and CHECK constraint in the schema
SELECT conrelid::regclass AS tbl, conname, contype, pg_get_constraintdef(oid)
FROM   pg_constraint
WHERE  connamespace = 'shop'::regnamespace AND contype IN ('c', 'u')
ORDER  BY 1, 2;
-- contype: c = check, u = unique, p = primary key, f = foreign key, x = exclusion
```

Expression and partial unique indexes aren't constraints, so look for them with `\di` or `pg_indexes`:

```sql
SELECT indexname, indexdef FROM pg_indexes
WHERE  schemaname = 'shop' AND indexdef LIKE 'CREATE UNIQUE%';
```

---

## 12. Common mistakes

| ❌ Mistake | ✅ Fix |
|-----------|-------|
| Validating only in the app | App for UX, constraints for correctness |
| `UNIQUE (email)` and expecting it to be case-insensitive | `CREATE UNIQUE INDEX … (lower(email))` |
| `CHECK (x > 0)` on a required column without `NOT NULL` | NULL passes CHECK. Add `NOT NULL`. |
| A CHECK with `now()` or `current_date` | The app or a trigger |
| A CHECK with a subquery | FK, trigger or app logic |
| Deleting duplicates that have children | Move the children to the kept row first |
| Strict "perfect email" regexes | A lenient sanity check plus a confirmation email |
| Unnamed constraints | Name them. Your app uses the name. |
| Sending raw constraint errors to users | Map `err.constraint` to a friendly message |
| Adding constraints without checking data | Find → fix → add (or `NOT VALID` → `VALIDATE`) |

---

## 13. Exercises

Reset first (`./seeds/reset.sh`, with the fixed seed). Use `BEGIN … ROLLBACK` for every change.

**Q1.** Which constraint (by name) rejects each of these, and why?
  a) `INSERT INTO products (category_id, sku, name, price) VALUES (1, 'kit-new', 'X', 5);`
  b) the same with `sku = 'KIT-MUG-350 '` (trailing space)
  c) `UPDATE customers SET referred_by_id = id WHERE id = 1;`
  d) `INSERT INTO customers (email, full_name) VALUES ('new@mail.com', '   ');`

**Q2.** Explain why `ALTER TABLE customers ADD CONSTRAINT … UNIQUE (email)` **succeeded** on the data with the duplicate Rahim, while `CREATE UNIQUE INDEX … (lower(email))` **failed**.

**Q3.** Put the Table Lamp on sale: "was" 49.00, now 40.00. Then try to (a) set the "was" price to 39.00, and (b) raise the price to 55.00. Which constraint stops both, and why does one CHECK protect two different columns?

**Q4.** Add the rule "a **published** product must have a description".
  a) First find the products that break it.
  b) Try adding the constraint. What happens?
  c) Add it with `NOT VALID`, then show that a **new** published product without a description is rejected.
  d) Write descriptions for the existing violators (anything short), then `VALIDATE` the constraint.

**Q5.** Inside a transaction, add `is_featured boolean NOT NULL DEFAULT false` to `products` and enforce **at most one featured product per category**. Show that featuring a second Kitchen product fails, while featuring a Lighting product works.

**Q6.** Decide which tool fits each rule: `NOT NULL`, `UNIQUE` (constraint or index), `CHECK`, `FOREIGN KEY`, or "trigger / app". Give one line of reasoning each.
  a) No two customers may share the same phone number
  b) An order item's quantity is between 1 and 100
  c) A review's `product_id` must be a real product
  d) One review per customer per product
  e) `delivered_at` must be after `shipped_at`
  f) A product may only be added to a category that is **active**
  g) Coupon codes are unique **ignoring case**

**Q7.** Write the Node.js `catch` block that returns **409** with a friendly message for a duplicate SKU, and **422** for any CHECK violation. Which two `err` fields do you use?

**Q8. (Challenge)** Lesson 2.3's checkout used `WHERE stock >= n` and now `products_stock_chk` exists too. Show, inside a transaction, the **different results** of selling 500 Ceramic Mugs **with** the guard and **without** it. Which one should the app use, and why keep both?

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
- a) **`products_sku_format_chk`**: lowercase letters don't match `^[A-Z0-9]+(-[A-Z0-9]+)*$`.
- b) **`products_sku_format_chk`**: the space doesn't match the pattern. That's good, because invisible trailing spaces cause "duplicate" SKUs that look identical.
- c) **`customers_not_self_referred_chk`**: `referred_by_id <> id` is false.
- d) **`customers_full_name_not_blank_chk`**: `btrim('   ') = ''`. (`NOT NULL` alone would accept it, because it isn't NULL.)

**A2.** `UNIQUE (email)` compares the **exact strings**. `'rahim@mail.com'` and `'Rahim@Mail.com'` are different, so there's no duplicate, and the constraint would have let the bug happen. The expression index compares `lower(email)`, so both become `'rahim@mail.com'`, a duplicate, and the index refuses to be built until the data is cleaned up.

**A3.**
```sql
BEGIN;
UPDATE products SET compare_at_price = 49.00 WHERE sku = 'LGT-LMP-TBL';   -- ✅ (price 40.00)

UPDATE products SET compare_at_price = 39.00 WHERE sku = 'LGT-LMP-TBL';
-- ❌ products_compare_at_price_chk
UPDATE products SET price = 55.00 WHERE sku = 'LGT-LMP-TBL';
-- ❌ products_compare_at_price_chk
ROLLBACK;
```
A CHECK is evaluated against the **whole new row** after any change. `compare_at_price > price` mentions both columns, so changing either one triggers the check.

**A4.**
```sql
BEGIN;
-- a)
SELECT sku, name FROM products WHERE is_published AND description IS NULL ORDER BY id;
--  KIT-TRAY-BMB | Bamboo Serving Tray
--  KIT-JAR-GLS  | Glass Storage Jar
--  DEC-FRM-A4   | Photo Frame
--  LGT-PND-RTN  | Rattan Pendant Light
--  TEX-THR-WOL  | Wool Throw Blanket

-- b)
ALTER TABLE products ADD CONSTRAINT products_published_needs_description_chk
    CHECK (NOT is_published OR description IS NOT NULL);
-- ERROR:  check constraint "products_published_needs_description_chk" of relation "products" is violated by some row
ROLLBACK;

BEGIN;
-- c)
ALTER TABLE products ADD CONSTRAINT products_published_needs_description_chk
    CHECK (NOT is_published OR description IS NOT NULL) NOT VALID;
INSERT INTO products (category_id, sku, name, price, is_published)
VALUES (1, 'KIT-NEW-1', 'New Thing', 5, true);
-- ERROR: ... violates check constraint "products_published_needs_description_chk"

-- d)
UPDATE products SET description = 'Coming soon'
WHERE  is_published AND description IS NULL;            -- UPDATE 5
ALTER TABLE products VALIDATE CONSTRAINT products_published_needs_description_chk;   -- ✅
ROLLBACK;
```
(Round Mirror also has no description, but it's unpublished, so `NOT is_published` is true and it passes.)

**A5.**
```sql
BEGIN;
ALTER TABLE products ADD COLUMN is_featured boolean NOT NULL DEFAULT false;
CREATE UNIQUE INDEX products_one_featured_per_category
    ON products (category_id) WHERE is_featured;

UPDATE products SET is_featured = true WHERE sku = 'KIT-MUG-350';    -- ✅ Kitchen
UPDATE products SET is_featured = true WHERE sku = 'KIT-KETL-STL';   -- ❌ second Kitchen
-- ERROR:  duplicate key value violates unique constraint "products_one_featured_per_category"
-- DETAIL: Key (category_id)=(1) already exists.
ROLLBACK;
```
(After the error, the transaction is aborted. Run the Lighting test, `UPDATE … WHERE sku = 'LGT-LMP-TBL'`, in a fresh transaction after the first Kitchen update, or use `SAVEPOINT`. It succeeds, because only featured rows count, and per category.)

**A6.**
- a) **`UNIQUE (phone)`**: NULLs aren't duplicates, so customers without a phone are fine.
- b) **`CHECK (quantity BETWEEN 1 AND 100)`** + `NOT NULL`.
- c) **`FOREIGN KEY`** → `products(id)`.
- d) **`UNIQUE (customer_id, product_id)`**, or make it the composite PK.
- e) **Table `CHECK (delivered_at > shipped_at)`**: passes while either is still NULL.
- f) **Trigger / app**: depends on another table's row (`categories.is_active`), and a FK can't check a condition on the parent.
- g) **`CREATE UNIQUE INDEX … (lower(code))`**: an expression, so it must be an index.

**A7.**
```js
try {
  await pool.query(sql, params);
} catch (err) {
  if (err.code === '23505' && err.constraint === 'products_sku_key') {
    return res.status(409).json({ error: 'That SKU is already used by another product.' });
  }
  if (err.code === '23514') {
    return res.status(422).json({ error: messages[err.constraint] ?? 'Invalid value.' });
  }
  throw err;
}
```
The fields are **`err.code`** (SQLSTATE) and **`err.constraint`** (the constraint name).

**A8.**
```sql
BEGIN;
-- With the guard: a clean "no"
UPDATE products SET stock = stock - 500
WHERE  sku = 'KIT-MUG-350' AND stock >= 500
RETURNING stock;
-- UPDATE 0   (no error, no rows; the transaction is still usable)

-- Without the guard: the CHECK stops it
UPDATE products SET stock = stock - 500 WHERE sku = 'KIT-MUG-350';
-- ERROR:  ... violates check constraint "products_stock_chk"
-- (the transaction is now aborted)
ROLLBACK;
```
The app should use the **guard**. "0 rows" is an expected business outcome ("sold out") that the app handles normally, without exceptions, and without aborting the surrounding transaction (which may already contain other checkout steps).
Keep the **CHECK** as a safety net: it catches *bugs*, such as a forgotten guard, a bad script or a manual fix, and guarantees stock can **never** be negative, whatever the code does.

</details>

---

## Summary

- **Constraints are the last line of defence.** They apply to every write, from every source.
- **`UNIQUE`** creates a unique index. NULLs aren't duplicates (unless `NULLS NOT DISTINCT`). Multi-column `UNIQUE` means unique **combinations**.
- **Unique indexes** cover what constraints can't: **expressions** (`lower(email)`) and **partial** rules (`WHERE status = 'open'`).
- **`CHECK`** validates one row. **NULL passes**, so add `NOT NULL` for required values. No subqueries, and don't use `now()`.
- "If A then B" = **`CHECK (NOT A OR B)`**.
- Existing data: **find → fix/merge → add**, or `NOT VALID` → `VALIDATE`.
- In the app, map **`err.code`** (23505, 23514, …) and **`err.constraint`** to friendly messages, and never show raw error details to users.
- ShopNest now has migration **004**: unique SKUs, slugs and case-insensitive emails (duplicate Rahim merged), prices and stock that can't go negative, valid statuses, currencies and formats, and the new `compare_at_price`.

**Next:** [Lesson 3.4: One-to-Many & Many-to-Many](4_one_to_many_many_to_many.md). You'll create **`order_items`**, the junction table between orders and products, plus product **tags**, and the seed data that makes every order's total match its items.
