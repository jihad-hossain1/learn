# Lesson 2.4: SELECT & Filtering

> **Level:** Beginner · **Time:** about 75 minutes · **Needs:** Lesson 2.3, with a **fresh seed** loaded (`seeds/001_seed_core.sql`)

## What you'll learn

1. `SELECT`: choosing columns, expressions and aliases
2. The **logical order** in which PostgreSQL runs a query, and why an alias doesn't work in `WHERE`
3. `WHERE` with comparisons, `AND` / `OR` / `NOT`, and **operator precedence**
4. `IN`, `BETWEEN`, `= ANY(array)`
5. Pattern matching with `LIKE` / `ILIKE`
6. **NULL in filters:** `IS NULL`, the `NOT IN` trap, `IS DISTINCT FROM`, `coalesce`
7. `DISTINCT`
8. Filtering by date and time correctly

> 🔄 **Reset first:** `psql -h localhost -U shopnest_app -d shopnest_dev -v ON_ERROR_STOP=1 -1 -f seeds/001_seed_core.sql`
> Every output in this lesson comes from that exact data.

---

## 1. The ShopNest problem

The seed data is in. Now people across the business are asking questions:

| Who | Question |
|-----|----------|
| Marketing | "Which products cost **under $20**? We want a 'gifts under 20' page." |
| Support | "Which customers have **no phone number**? We can't send them SMS updates." |
| Search | "Show everything with **'lamp'** in the name." |
| Warehouse | "What's **published but nearly sold out**?" |
| Finance | "How much money is sitting on the shelves, per product?" |

Every one of these is a `SELECT` with a `WHERE`.

---

## 2. SELECT basics

### 2.1 Choosing columns

```sql
SELECT * FROM categories;                   -- every column (fine for exploring)
SELECT name, slug FROM categories;          -- only what you need ✅
```

> 💡 In application code, **avoid `SELECT *`**. It sends columns you don't use over the network, it breaks code that relies on column order when someone adds a column, and it stops index-only scans from working (Lesson 9.4). Use it freely in `psql` when exploring.

### 2.2 Expressions and aliases (`AS`)

Finance's question: how much stock value is on the shelves?

```sql
SELECT sku,
       name,
       price,
       stock,
       price * stock AS stock_value
FROM   products
WHERE  stock > 0
ORDER  BY stock_value DESC
LIMIT  5;
```

```
     sku      |       name        | price | stock | stock_value
--------------+-------------------+-------+-------+-------------
 KIT-SPN-SET  | Wooden Spoon Set  |  9.99 |   200 |     1998.00
 DEC-FRM-A4   | Photo Frame       |  9.99 |   200 |     1998.00
 KIT-MUG-350  | Ceramic Mug       | 12.50 |   120 |     1500.00
 KIT-KETL-STL | Steel Kettle      | 45.00 |    30 |     1350.00
 LGT-STR-LED  | LED String Lights | 14.99 |    75 |     1124.25
```

(`ORDER BY` and `LIMIT` are covered properly in Lesson 2.5.)

More things you can put in the `SELECT` list:

```sql
SELECT name,
       upper(sku)                       AS sku_upper,
       name || ' (' || sku || ')'       AS label,          -- || joins strings
       round(price * 1.15, 2)           AS price_with_vat,
       weight_grams / 1000.0            AS weight_kg,
       stock > 0                        AS in_stock,       -- a boolean expression
       'ShopNest'                       AS store           -- a constant
FROM   products
LIMIT  3;
```

Alias rules:
- `AS` is optional (`price * stock stock_value` also works), but **writing it is clearer**.
- An alias with spaces or capitals needs double quotes: `AS "Stock Value"`. Fine for a report, avoid it elsewhere (Lesson 2.2).
- **Table aliases** shorten long queries: `FROM products AS p` → `p.name`. You'll need them for joins (Lesson 4).

### 2.3 SELECT without a table

```sql
SELECT 2 + 2, now(), version(), gen_random_uuid();
```

PostgreSQL doesn't need a `FROM`. It's handy for quick calculations and for testing expressions.

---

## 3. The logical order of a query

You **write** a query in this order:

```
SELECT … FROM … WHERE … GROUP BY … HAVING … ORDER BY … LIMIT
```

…but PostgreSQL **evaluates** it in this order:

```
1. FROM       which table(s)?
2. WHERE      keep only matching rows
3. GROUP BY   form groups                     (Lesson 2.6)
4. HAVING     keep only matching groups       (Lesson 2.6)
5. SELECT     calculate the output columns and aliases
6. DISTINCT   remove duplicate rows
7. ORDER BY   sort                            (Lesson 2.5)
8. LIMIT      cut
```

This explains a very common error:

```sql
SELECT name, price * stock AS stock_value
FROM   products
WHERE  stock_value > 1000;
-- ERROR:  column "stock_value" does not exist
```

`WHERE` (step 2) runs **before** `SELECT` (step 5) creates the alias. Fix it by repeating the expression:

```sql
SELECT name, price * stock AS stock_value
FROM   products
WHERE  price * stock > 1000;
```

`ORDER BY` (step 7) runs **after** `SELECT`, which is why `ORDER BY stock_value` *does* work. (Lesson 5.1 shows how a CTE or subquery lets you reuse an alias.)

---

## 4. WHERE: comparisons

| Operator | Meaning | Example |
|----------|---------|---------|
| `=` | equal | `sku = 'KIT-MUG-350'` |
| `<>` or `!=` | not equal | `category_id <> 1` |
| `<` `>` `<=` `>=` | less / greater | `price < 20` |
| `IS NULL` / `IS NOT NULL` | missing / present | `phone IS NULL` |

Marketing's "gifts under 20":

```sql
SELECT name, price
FROM   products
WHERE  price < 20
ORDER  BY price;
```

```
         name         | price
----------------------+-------
 Glass Storage Jar    |  7.50
 Wooden Spoon Set     |  9.99
 Photo Frame          |  9.99
 Cotton Cushion Cover | 11.00
 Ceramic Mug          | 12.50
 LED String Lights    | 14.99
 Linen Napkins        | 16.50
(7 rows)
```

### Text comparison is case-sensitive and alphabetical

```sql
SELECT 'Lamp' = 'lamp';            -- false
SELECT 'apple' < 'banana';         -- true
SELECT '9' > '10';                 -- true! (text compares character by character: '9' > '1')
```

That last one is exactly why stock is an `integer` and not text (Lesson 2.1).

### Boolean columns

```sql
WHERE is_published               -- ✅ clean
WHERE is_published = true        -- works, but wordy
WHERE NOT is_published           -- ✅
```

---

## 5. Combining conditions: AND, OR, NOT

The warehouse wants published products that are in stock:

```sql
SELECT name, stock
FROM   products
WHERE  is_published AND stock > 0
ORDER  BY id;
-- 12 rows
```

### ⚠️ Precedence: `AND` is evaluated before `OR`

Buyers ask for "Kitchen **or** Lighting products **over $30**". Kitchen has `category_id = 1` and Lighting `3`.

```sql
-- ❌ WRONG
SELECT name, category_id, price
FROM   products
WHERE  category_id = 1 OR category_id = 3 AND price > 30
ORDER  BY id;
```

```
         name         | category_id | price
----------------------+-------------+--------
 Ceramic Mug          |           1 |  12.50   ← $12.50 isn't over 30!
 Bamboo Serving Tray  |           1 |  25.00   ←
 Steel Kettle         |           1 |  45.00
 Wooden Spoon Set     |           1 |   9.99   ←
 Glass Storage Jar    |           1 |   7.50   ←
 Cast Iron Pan        |           1 |  59.00
 Table Lamp           |           3 |  40.00
 Rattan Pendant Light |           3 | 129.00
 Desk Lamp            |           3 |  32.50
(9 rows)
```

PostgreSQL read it as `category_id = 1 OR (category_id = 3 AND price > 30)`, so it returned **every** kitchen item.

```sql
-- ✅ RIGHT: brackets say what you mean
SELECT name, category_id, price
FROM   products
WHERE  (category_id = 1 OR category_id = 3) AND price > 30
ORDER  BY id;
```

```
         name         | category_id | price
----------------------+-------------+--------
 Steel Kettle         |           1 |  45.00
 Cast Iron Pan        |           1 |  59.00
 Table Lamp           |           3 |  40.00
 Rattan Pendant Light |           3 | 129.00
 Desk Lamp            |           3 |  32.50
(5 rows)
```

> ✅ **Rule:** whenever you mix `AND` and `OR`, **add brackets**, even when you think you don't need them. The next person to read the query will thank you.

The order PostgreSQL evaluates them in: `NOT` → `AND` → `OR`.

---

## 6. IN, BETWEEN, ANY

### 6.1 `IN`: is the value in a list?

```sql
-- Same as: category_id = 1 OR category_id = 3
WHERE category_id IN (1, 3)

-- With a subquery: no hard-coded IDs
SELECT name
FROM   products
WHERE  category_id IN (SELECT id FROM categories WHERE slug IN ('lighting', 'textiles'))
ORDER  BY id;
```

```
         name
----------------------
 Table Lamp
 Rattan Pendant Light
 Desk Lamp
 LED String Lights
 Cotton Cushion Cover
 Wool Throw Blanket
 Linen Napkins
(7 rows)
```

(Lesson 4.4 covers subqueries in depth.)

### 6.2 `BETWEEN`: includes both ends

```sql
SELECT name, price
FROM   products
WHERE  price BETWEEN 10 AND 25        -- same as: price >= 10 AND price <= 25
ORDER  BY price;
```

```
         name         | price
----------------------+-------
 Cotton Cushion Cover | 11.00
 Ceramic Mug          | 12.50
 LED String Lights    | 14.99
 Linen Napkins        | 16.50
 Terracotta Vase      | 22.00
 Bamboo Serving Tray  | 25.00     ← 25 is INCLUDED
(6 rows)
```

It's great for dates:

```sql
SELECT full_name, date_of_birth
FROM   customers
WHERE  date_of_birth BETWEEN '1990-01-01' AND '1999-12-31'
ORDER  BY date_of_birth;
```

```
   full_name    | date_of_birth
----------------+---------------
 Rahim Uddin    | 1990-04-12
 Arif Chowdhury | 1992-11-02
 Nadia Islam    | 1995-09-30
 Mitu Akter     | 1999-02-28
```

…but **dangerous with timestamps**. See section 9.

### 6.3 `= ANY(array)`: an `IN` that takes one parameter

```sql
SELECT sku, name
FROM   products
WHERE  sku = ANY ('{KIT-MUG-350,LGT-LMP-TBL,NOPE}')
ORDER  BY id;
```

```
     sku     |    name
-------------+-------------
 KIT-MUG-350 | Ceramic Mug
 LGT-LMP-TBL | Table Lamp
```

Why it matters: from Node.js you can pass **one array parameter** instead of building `IN ($1, $2, $3, …)` by hand, with a different number of placeholders each time:

```js
await pool.query('SELECT * FROM products WHERE sku = ANY($1)', [['KIT-MUG-350', 'LGT-LMP-TBL']]);
```

---

## 7. Pattern matching: LIKE and ILIKE

| Wildcard | Matches | Example | Matches |
|----------|---------|---------|---------|
| `%` | Any number of characters (including none) | `'%lamp%'` | "desk lamp", "lamp", "lampshade" |
| `_` | Exactly one character | `'LGT-LMP-___'` | `LGT-LMP-` + any 3 characters |

The search team's "lamp" request:

```sql
SELECT name FROM products WHERE name LIKE '%lamp%';
-- (0 rows)   😕  LIKE is CASE-SENSITIVE and our data says "Lamp"

SELECT name FROM products WHERE name ILIKE '%lamp%' ORDER BY id;
--     name
-- ------------
--  Table Lamp
--  Desk Lamp
```

**`ILIKE`** = case-**i**nsensitive `LIKE` (a PostgreSQL extension).

More patterns:

```sql
WHERE sku LIKE 'KIT-%'               -- starts with KIT-   (all kitchen SKUs)
WHERE sku LIKE '%-LED'               -- ends with -LED
WHERE sku LIKE 'LGT-LMP-___'         -- LGT-LMP-TBL, LGT-LMP-DSK
WHERE sku NOT LIKE 'KIT-%'           -- doesn't start with KIT-
WHERE email ILIKE 'rahim@%'          -- both Rahim rows (rahim@… and Rahim@…)! See Lesson 3.3
```

### Searching for a literal `%` or `_`

```sql
SELECT '50% off' LIKE '%\%%';     -- true:  \% means "a real percent sign"
SELECT '50 off'  LIKE '%\%%';     -- false
```

### Performance warning

`LIKE 'KIT-%'` (fixed start) **can** use a normal index (with the right operator class, Lesson 9.2).
`ILIKE '%lamp%'` (wildcard at the start) **can't**, and has to read every row. That's fine for 18 products, slow for 10 million. Lesson 6.5 (full-text search) and Lesson 16.2 (`pg_trgm`) fix this.

(Regular expressions, `~` and `~*`, are covered in Lesson 5.6.)

---

## 8. NULL in filters (the part that catches everyone)

### 8.1 `= NULL` never matches

Support's question: customers with no phone number.

```sql
SELECT count(*) FROM customers WHERE phone = NULL;
-- 0   ❌ always 0: "unknown = unknown" is unknown, not true

SELECT full_name, email FROM customers WHERE phone IS NULL ORDER BY id;
```

```
  full_name   |      email
--------------+-----------------
 Karim Ahmed  | karim@mail.com
 Tanvir Hasan | tanvir@mail.com
 Mitu Akter   | mitu@mail.com
 Rahim Uddin  | Rahim@Mail.com
(4 rows)  ✅
```

### 8.2 Three-valued logic

`WHERE` keeps a row **only when the condition is `true`**. Both `false` and `NULL` (unknown) are thrown away.

| A | B | A AND B | A OR B | NOT A |
|---|---|---------|--------|-------|
| true | NULL | **NULL** | true | false |
| false | NULL | false | **NULL** | true |
| NULL | NULL | NULL | NULL | **NULL** |

So `WHERE phone <> '+8801711000001'` **also skips** the 4 customers whose phone is NULL. Their phone isn't known to be different, so the answer is unknown.

### 8.3 ⚠️ The `NOT IN` + NULL trap

```sql
SELECT count(*) FROM customers WHERE phone NOT IN ('+8801711000001');
-- 5
```

Why 5 and not 9? There are 10 customers: **6** have a phone, **4** have NULL. One of the 6 has that number, which leaves 5. The 4 NULL phones are thrown away because "unknown is not in the list" is *unknown* (section 8.2). Now put a NULL **in the list**:

```sql
SELECT count(*) FROM customers WHERE phone NOT IN ('+8801711000001', NULL);
-- 0   😱
```

`x NOT IN (a, NULL)` means `x <> a AND x <> NULL`, and `x <> NULL` is always NULL. So the whole condition can **never be true**, and every row is thrown away.

This usually happens by accident with a **subquery**:

```sql
-- "Customers whose phone isn't on the blocklist"
WHERE phone NOT IN (SELECT phone FROM blocklist)   -- if ANY blocklist phone is NULL, you get 0 rows
```

> ✅ **Rule:** use `NOT EXISTS` instead of `NOT IN (subquery)` (Lesson 4.4), or make sure the subquery can't return NULL.

### 8.4 `IS DISTINCT FROM`: comparison that treats NULL as a value

```sql
SELECT count(*) FROM customers WHERE phone IS DISTINCT FROM '+8801711000001';
-- 9   ✅ includes the 4 NULL phones
```

| Expression | `NULL` vs `'x'` | `NULL` vs `NULL` |
|------------|-----------------|------------------|
| `a <> b` | NULL | NULL |
| `a IS DISTINCT FROM b` | **true** | **false** |
| `a = b` | NULL | NULL |
| `a IS NOT DISTINCT FROM b` | **false** | **true** |

It's very useful when you're asking "did this value change?" and either side may be NULL.

### 8.5 `coalesce`: use a fallback for NULL in the output

```sql
SELECT name, coalesce(description, '(no description)') AS description
FROM   products
WHERE  category_id = 2
ORDER  BY id;
```

```
      name       |   description
-----------------+------------------
 Wall Clock      | Silent movement
 Jute Rug        | 120x180cm
 Photo Frame     | (no description)
 Terracotta Vase | Hand-painted
 Round Mirror    | (no description)
```

`coalesce(a, b, c, …)` returns the **first non-NULL** argument.

---

## 9. Filtering by date and time correctly

### 9.1 Use half-open ranges `[start, end)` for timestamps

"Products added **today**":

```sql
-- ❌ BETWEEN with timestamps leaves gaps or counts things twice
WHERE created_at BETWEEN '2026-12-17' AND '2026-12-17 23:59:59'
--    misses 23:59:59.5 (timestamps have microseconds)

-- ❌ Casting the column
WHERE created_at::date = '2026-12-17'
--    works, but can't use a normal index on created_at, and the date depends on the session time zone

-- ✅ Half-open range: start included, end excluded
WHERE created_at >= '2026-12-17'
  AND created_at <  '2026-12-18'
```

The same pattern works for any period:

```sql
-- this month
WHERE created_at >= date_trunc('month', now())
  AND created_at <  date_trunc('month', now()) + interval '1 month'

-- last 7 days
WHERE created_at >= now() - interval '7 days'
```

> ✅ **Rule:** `>=` start **and** `<` end. No gaps, no overlaps, and the index can be used. Every report in this course uses this.

### 9.2 Remember the time zone

`'2026-12-17'` compared with a `timestamptz` means **midnight in the session's time zone**. ShopNest's database is set to UTC (Lesson 1.4), so "today" means a UTC day. For "today in Dhaka":

```sql
WHERE created_at >= '2026-12-17 00:00 Asia/Dhaka'
  AND created_at <  '2026-12-18 00:00 Asia/Dhaka'
```

### 9.3 Filtering by part of a date

```sql
-- Customers born in the first quarter (Jan to Mar), any year
SELECT full_name, date_of_birth
FROM   customers
WHERE  extract(month FROM date_of_birth) IN (1, 2, 3)
ORDER  BY id;
```

---

## 10. DISTINCT: remove duplicate rows

```sql
SELECT DISTINCT category_id FROM products ORDER BY category_id;
-- 1, 2, 3, 4   ← category 5 (Garden) has no products
```

```sql
SELECT DISTINCT category_id, is_published FROM products ORDER BY 1, 2;
-- unique COMBINATIONS of both columns
```

> 💡 If you reach for `DISTINCT` to "fix" duplicates from a join, stop and check the join. That usually means a join condition is wrong or missing (Lesson 4.1).

PostgreSQL also has `DISTINCT ON (...)` ("the first row per group"), which is covered in Lesson 2.5.

---

## 11. Quick reference

```sql
SELECT col, expr AS alias              -- choose and calculate
FROM   table AS t
WHERE  col = 'x'                        -- equal                 (<> not equal)
  AND  col IN (1, 2, 3)                 -- in a list             (= ANY(array) for app parameters)
  AND  col BETWEEN 10 AND 25            -- includes both ends    (NOT for timestamps)
  AND  ts >= '2026-12-01' AND ts < '2027-01-01'   -- half-open range for timestamps
  AND  name ILIKE '%lamp%'              -- case-insensitive pattern
  AND  phone IS NULL                    -- NEVER  = NULL
  AND  a IS DISTINCT FROM b             -- NULL-safe "not equal"
  AND  (x OR y)                         -- BRACKETS when mixing AND and OR
```

---

## 12. Common mistakes

| ❌ Mistake | ✅ Fix |
|-----------|-------|
| `WHERE phone = NULL` | `WHERE phone IS NULL` |
| `a OR b AND c` without brackets | `(a OR b) AND c` |
| Using a `SELECT` alias in `WHERE` | Repeat the expression, or use a subquery or CTE |
| `LIKE '%lamp%'` misses "Lamp" | `ILIKE` |
| `NOT IN (subquery)` where the subquery can return NULL | `NOT EXISTS` |
| `BETWEEN` with timestamps | `>= start AND < end` |
| `WHERE created_at::date = ...` | A half-open range (keeps indexes usable) |
| `<>` silently skipping NULL rows | `IS DISTINCT FROM` |
| `SELECT *` in app code | List the columns you need |
| `DISTINCT` to hide duplicates from a join | Fix the join |
| Building `IN ($1,$2,…)` strings in the app | `= ANY($1)` with an array parameter |

---

## 13. Exercises

Use the fresh seed data. Add `ORDER BY id` so your output order matches the solutions.

**Q1.** The warehouse wants **published** products with stock **between 1 and 20** (low stock). Show name, price and stock.

**Q2.** Marketing wants **active** customers who have **both** a phone number **and** a date of birth (for a birthday SMS campaign). Show name and email.

**Q3.** Which **unpublished** products weigh **more than 1 kg**? Show name and weight.

**Q4.** Find customers whose phone starts with `+88017` **or** `+88018`.

**Q5.** Find **published** products that are either **very cheap (under $10)** or **premium (over $100)**. (Watch the precedence!)

**Q6.** Which customers were born in **January, February or March** (any year)?

**Q7.** Show every **Lighting** product with a `sale_price` 10% off, rounded to 2 decimal places. Use a subquery for the category, not a hard-coded ID.

**Q8.** This query should return the products whose stock value (price × stock) is over 1000, but it errors. Fix it and say how many rows match.
```sql
SELECT name, price * stock AS stock_value FROM products WHERE stock_value > 1000;
```

**Q9.** Without running it first, predict the result, then explain:
```sql
SELECT count(*) FROM customers
WHERE phone NOT IN (SELECT phone FROM customers WHERE NOT is_active);
```
Then change the subquery so that it contains a NULL (hint: use `WHERE is_active` instead) and explain the new result.

**Q10. (Investigation)** Find every customer whose email matches `rahim@mail.com` **ignoring capital letters**. What problem in the data does this reveal, and why would it hurt the business? (You'll fix it properly in Lesson 3.3.)

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
SELECT name, price, stock
FROM   products
WHERE  is_published AND stock BETWEEN 1 AND 20
ORDER  BY id;
```
```
         name         | price  | stock
----------------------+--------+-------
 Wall Clock           |  35.99 |    15
 Terracotta Vase      |  22.00 |     8
 Rattan Pendant Light | 129.00 |     5
 Desk Lamp            |  32.50 |    18
```
(`BETWEEN` is fine here, because stock is an integer, not a timestamp.)

**A2.**
```sql
SELECT full_name, email
FROM   customers
WHERE  is_active
  AND  phone IS NOT NULL
  AND  date_of_birth IS NOT NULL
ORDER  BY id;
```
```
   full_name   |       email
---------------+-------------------
 Rahim Uddin   | rahim@mail.com
 Nadia Islam   | nadia@mail.com
 Fatema Khatun | fatema.k@mail.com
 Imran Hossain | imran.h@mail.com
```
(Arif has both, but he's inactive.)

**A3.**
```sql
SELECT name, weight_grams
FROM   products
WHERE  NOT is_published AND weight_grams > 1000
ORDER  BY id;
```
```
     name      | weight_grams
---------------+--------------
 Cast Iron Pan |         2600
 Round Mirror  |         4200
```

**A4.**
```sql
SELECT full_name, phone
FROM   customers
WHERE  phone LIKE '+88017%' OR phone LIKE '+88018%'
ORDER  BY id;
```
```
  full_name  |     phone
-------------+----------------
 Rahim Uddin | +8801711000001
 Nadia Islam | +8801811000003
```

**A5.**
```sql
SELECT name, price
FROM   products
WHERE  is_published AND (price < 10 OR price > 100)
ORDER  BY id;
```
```
         name         | price
----------------------+--------
 Wooden Spoon Set     |   9.99
 Glass Storage Jar    |   7.50
 Photo Frame          |   9.99
 Rattan Pendant Light | 129.00
```
Without the brackets you'd also get unpublished products over $100, if there were any. The bug would stay hidden in the current data and surface later, which is the worst kind of bug.

**A6.**
```sql
SELECT full_name, date_of_birth
FROM   customers
WHERE  extract(month FROM date_of_birth) IN (1, 2, 3)
ORDER  BY id;
```
```
   full_name   | date_of_birth
---------------+---------------
 Fatema Khatun | 1988-01-15
 Mitu Akter    | 1999-02-28
```
(Customers with a NULL birth date give `extract(...) = NULL`, so they're left out automatically.)

**A7.**
```sql
SELECT sku, name, round(price * 0.90, 2) AS sale_price
FROM   products
WHERE  category_id = (SELECT id FROM categories WHERE slug = 'lighting')
ORDER  BY id;
```
```
     sku     |         name         | sale_price
-------------+----------------------+------------
 LGT-LMP-TBL | Table Lamp           |      36.00
 LGT-PND-RTN | Rattan Pendant Light |     116.10
 LGT-LMP-DSK | Desk Lamp            |      29.25
 LGT-STR-LED | LED String Lights    |      13.49
```

**A8.** `WHERE` runs before `SELECT`, so the alias doesn't exist yet. Repeat the expression:
```sql
SELECT name, price * stock AS stock_value
FROM   products
WHERE  price * stock > 1000
ORDER  BY id;
```
**5 rows:** Ceramic Mug (1500), Steel Kettle (1350), Wooden Spoon Set (1998), Photo Frame (1998), LED String Lights (1124.25). The Bamboo Tray is exactly 1000.00, so it doesn't count with `>`.

**A9.**
- The subquery `SELECT phone FROM customers WHERE NOT is_active` returns only Arif's phone (`+8801511000007`), with no NULLs. The result is **5**: 10 customers, minus the 4 with NULL phones (`NULL NOT IN (...)` is unknown, so they're thrown away), minus Arif himself. 10 − 4 − 1 = **5**.
- With `WHERE is_active`, the subquery includes the NULL phones of Karim, Tanvir, Mitu and the second Rahim. `x NOT IN (…, NULL, …)` can never be true, so the result is **0**. That's the `NOT IN` trap: one NULL in the subquery empties the whole result.

**A10.**
```sql
SELECT id, email, full_name, phone FROM customers WHERE email ILIKE 'rahim@mail.com';
```
```
 id |     email      |  full_name  |     phone
----+----------------+-------------+----------------
  1 | rahim@mail.com | Rahim Uddin | +8801711000001
 10 | Rahim@Mail.com | Rahim Uddin | ∅
```
The same person has **two accounts**, because the email check is case-sensitive. Email addresses are effectively case-insensitive in practice. The problems: order history split across accounts, two password resets, marketing emails sent twice, and wrong "number of customers" figures. Lesson 3.3 stops this with a unique index on `lower(email)`.

</details>

---

## Summary

- `SELECT` chooses columns and calculates **expressions**. Name them with **aliases** (`AS`).
- PostgreSQL evaluates **FROM → WHERE → GROUP BY → HAVING → SELECT → DISTINCT → ORDER BY → LIMIT**. That's why an alias isn't visible in `WHERE`.
- **`AND` binds tighter than `OR`**: always use brackets when you mix them.
- `IN`, `BETWEEN` (includes both ends), and `= ANY(array)` for app parameters.
- `LIKE` is case-sensitive. **`ILIKE`** isn't. `%` = any characters, `_` = exactly one.
- **NULL:** use `IS NULL`. `WHERE` throws away *unknown*. **`NOT IN` with a NULL returns nothing.** `IS DISTINCT FROM` and `coalesce` help.
- **Timestamps:** filter with half-open ranges, `>= start AND < end`.

**Next:** [Lesson 2.5: Sorting, Limiting & Pagination](5_sorting_limiting_pagination.md). You'll build ShopNest's product listing page: sort order, NULLs first or last, `LIMIT`/`OFFSET`, `DISTINCT ON`, and the first look at why `OFFSET` gets slow.
