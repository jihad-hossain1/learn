# Lesson 5.4: CASE, COALESCE, NULLIF

> **Level:** Intermediate · **Time:** about 60 minutes · **Needs:** Lessons 2.4 (NULL), 2.6 (aggregates)

## What you'll learn

1. **`CASE`**: if/then logic inside a query (simple and searched forms)
2. Labels, buckets, custom sort orders and segments with `CASE`
3. The traps: **first match wins**, missing `ELSE`, mixed types, `CASE x WHEN NULL`
4. **Pivot-style reports**: statuses as columns (`FILTER` vs `sum(CASE …)`)
5. Conditional `UPDATE`s: different rules for different rows, in one statement
6. **Safe division** with `NULLIF`, and the integer-division trap
7. **`COALESCE`** for defaults and fallbacks, and **`NULLIF`** for cleaning data
8. **`GREATEST` / `LEAST`** for clamping values
9. Why a `CASE` guard doesn't always prevent an error

> 🔄 **Reset first:** `./seeds/reset.sh`

---

## 1. The ShopNest problem

| Request | Problem |
|---------|---------|
| "Show customers friendly order statuses, not `paid`/`shipped`" | Turn codes into labels |
| "Group orders into open / fulfilled / closed" | Buckets |
| "A product list with tiers and 'Only 5 left!' badges" | Conditions per row |
| "Orders per day **with one column per status**" | A pivot |
| "% of each category's products that have sold" | Garden has 0 products, so the dashboard **crashes** with `division by zero` |
| "Show phone, or email if there's no phone" | Fallbacks for NULL |

---

## 2. CASE: two forms

### 2.1 Simple CASE: compare one value with a list

```sql
SELECT id, status,
       CASE status
           WHEN 'pending'   THEN 'Awaiting payment'
           WHEN 'paid'      THEN 'Preparing your order'
           WHEN 'shipped'   THEN 'On the way'
           WHEN 'delivered' THEN 'Delivered'
           WHEN 'cancelled' THEN 'Cancelled'
           ELSE 'Unknown'
       END AS customer_label
FROM   orders
ORDER  BY id
LIMIT  5;
```

```
 id |  status   |    customer_label
----+-----------+----------------------
  1 | delivered | Delivered
  2 | delivered | Delivered
  3 | delivered | Delivered
  4 | delivered | Delivered
  5 | shipped   | On the way
```

### 2.2 Searched CASE: any conditions

```sql
CASE
    WHEN status IN ('pending', 'paid')       THEN 'open'
    WHEN status IN ('shipped', 'delivered')  THEN 'fulfilled'
    ELSE 'closed'
END AS stage
```

| Form | Syntax | Use when |
|------|--------|----------|
| Simple | `CASE x WHEN v1 THEN … WHEN v2 THEN … END` | Mapping exact values (codes → labels) |
| Searched | `CASE WHEN condition THEN … END` | Ranges, `IN`, `IS NULL`, several columns |

`CASE` is an **expression**: it returns one value, so it works anywhere a value does: `SELECT`, `WHERE`, `ORDER BY`, `GROUP BY`, inside aggregates, in `UPDATE … SET`.

### 2.3 Grouping by a CASE

"How many orders, and how much money, at each stage?"

```sql
SELECT CASE
           WHEN status IN ('pending', 'paid')      THEN 'open'
           WHEN status IN ('shipped', 'delivered') THEN 'fulfilled'
           ELSE 'closed'
       END                AS stage,
       count(*)           AS orders,
       sum(total_amount)  AS value
FROM   orders
GROUP  BY 1
ORDER  BY 1;
```

```
   stage   | orders | value
-----------+--------+--------
 closed    |      1 |  12.50
 fulfilled |      6 | 221.95
 open      |      5 | 310.95      ← money not yet delivered
```

> 💡 If the same `CASE` appears in many queries, it's a sign to move it into the schema: a lookup table `order_statuses (code, label, stage)` (Lesson 6.3 compares the options), or a view (Lesson 7.3).

---

## 3. The traps

### 3.1 First match wins, so order matters

Price tiers: budget under 20, mid from 20, premium from 50.

```sql
-- ❌ conditions in the wrong order
SELECT CASE WHEN price >= 20 THEN 'mid'
            WHEN price >= 50 THEN 'premium'     -- never reached: anything ≥ 50 is also ≥ 20
            ELSE 'budget' END AS tier,
       count(*)
FROM   products GROUP BY 1 ORDER BY 1;
--  budget |  7
--  mid    | 11        ← no 'premium' at all
```

```sql
-- ✅ most specific condition first
SELECT CASE WHEN price >= 50 THEN 'premium'
            WHEN price >= 20 THEN 'mid'
            ELSE 'budget' END AS tier,
       count(*), min(price), max(price)
FROM   products GROUP BY 1 ORDER BY min(price);
```

```
  tier   | count |  min  |  max
---------+-------+-------+--------
 budget  |     7 |  7.50 |  16.50
 mid     |     7 | 22.00 |  49.00
 premium |     4 | 59.00 | 129.00
```

`CASE` checks the `WHEN`s **top to bottom** and stops at the first true one. For ranges, go **from highest to lowest** (or the reverse), so each `WHEN` only has to check one boundary.

### 3.2 No `ELSE` means NULL

```sql
SELECT name, stock,
       CASE WHEN stock = 0  THEN 'SOLD OUT'
            WHEN stock < 10 THEN 'Only ' || stock || ' left!'
       END AS badge
FROM   products WHERE category_id = 3 ORDER BY id;
```

```
         name         | stock |    badge
----------------------+-------+--------------
 Table Lamp           |    22 | ∅
 Rattan Pendant Light |     5 | Only 5 left!
 Desk Lamp            |    18 | ∅
 LED String Lights    |    75 | ∅
```

Here NULL ("no badge") is what we want. In other cases it hides bugs: a new status `'refunded'` added later would silently become NULL in a report. Write `ELSE 'Unknown'` (or similar) when a missing case would be an error.

### 3.3 All branches must have one type

```sql
SELECT CASE WHEN stock = 0 THEN 'sold out' ELSE stock END FROM products;
-- ERROR:  invalid input syntax for type integer: "sold out"
```

PostgreSQL decided the result type was `integer` (from `stock`) and then failed to convert `'sold out'`. Make the branches agree: `ELSE stock::text`.

### 3.4 `CASE x WHEN NULL` never matches

```sql
SELECT full_name, phone,
       CASE phone WHEN NULL THEN 'no phone' ELSE 'has phone' END AS wrong,
       CASE WHEN phone IS NULL THEN 'no phone' ELSE 'has phone' END AS correct
FROM   customers WHERE id IN (1, 2) ORDER BY id;
```

```
  full_name  |     phone      |   wrong   |  correct
-------------+----------------+-----------+-----------
 Rahim Uddin | +8801711000001 | has phone | has phone
 Karim Ahmed | ∅              | has phone | no phone     ← simple CASE compares with =, and NULL = NULL isn't true
```

The simple form compares with `=` (Lesson 2.4), so **checks for NULL always need the searched form with `IS NULL`**.

---

## 4. Pivot-style reports: values as columns

"Orders per day, **one column per status**":

```sql
SELECT placed_at::date AS day,
       count(*) FILTER (WHERE status = 'pending')   AS pending,
       count(*) FILTER (WHERE status = 'paid')      AS paid,
       count(*) FILTER (WHERE status = 'shipped')   AS shipped,
       count(*) FILTER (WHERE status = 'delivered') AS delivered,
       count(*) FILTER (WHERE status = 'cancelled') AS cancelled,
       count(*)                                     AS total
FROM   orders
GROUP  BY 1
ORDER  BY 1;
```

```
    day     | pending | paid | shipped | delivered | cancelled | total
------------+---------+------+---------+-----------+-----------+-------
 2026-12-01 |       0 |    0 |       0 |         3 |         0 |     3
 2026-12-02 |       0 |    0 |       2 |         1 |         0 |     3
 2026-12-03 |       0 |    2 |       0 |         0 |         0 |     2
 2026-12-04 |       1 |    0 |       0 |         0 |         1 |     2
 2026-12-05 |       1 |    1 |       0 |         0 |         0 |     2
```

This is called a **pivot** (or crosstab): values of `status` become **columns**.

### `FILTER` vs `sum(CASE …)`

You'll see both in the wild. They give the same results:

```sql
count(*) FILTER (WHERE p.stock = 0)                -- PostgreSQL, SQL standard
sum(CASE WHEN p.stock = 0 THEN 1 ELSE 0 END)       -- works in every database
```

Stock health per category:

```sql
SELECT c.name AS category,
       count(p.id) FILTER (WHERE p.stock = 0)              AS sold_out,
       count(p.id) FILTER (WHERE p.stock BETWEEN 1 AND 19) AS low,
       count(p.id) FILTER (WHERE p.stock >= 20)            AS healthy
FROM   categories c
LEFT   JOIN products p ON p.category_id = c.id
GROUP  BY c.id
ORDER  BY c.name;
```

```
  category  | sold_out | low | healthy
------------+----------+-----+---------
 Garden     |        0 |   0 |       0
 Home Decor |        1 |   3 |       1
 Kitchen    |        1 |   1 |       4
 Lighting   |        0 |   2 |       2
 Textiles   |        1 |   0 |       2
```

`FILTER` is clearer and lets PostgreSQL skip rows. `CASE` inside an aggregate is more flexible when the **value** changes too, not just whether the row counts:

```sql
sum(CASE WHEN status = 'delivered' THEN total_amount ELSE 0 END)   -- = sum(total_amount) FILTER (WHERE status = 'delivered')
sum(CASE WHEN status = 'refunded'  THEN -total_amount ELSE total_amount END)  -- only CASE can do this
```

> The columns must be **written out** in the query. For a dynamic number of columns, use the `crosstab()` function from the `tablefunc` extension, or pivot in the app or BI tool.

---

## 5. CASE in UPDATE: different rules per row, one statement

Supplier price changes: under $10 add $1.00, under $50 add 5%, $50 and over unchanged:

```sql
BEGIN;
UPDATE products
SET    price = CASE
                   WHEN price < 10 THEN price + 1.00
                   WHEN price < 50 THEN round(price * 1.05, 2)
                   ELSE price
               END,
       updated_at = now()
WHERE  category_id = 1
RETURNING sku, price;
```

```
     sku      | price
--------------+-------
 KIT-MUG-350  | 13.13
 KIT-TRAY-BMB | 26.25
 KIT-KETL-STL | 47.25
 KIT-SPN-SET  | 10.99
 KIT-JAR-GLS  |  8.50
 KIT-PAN-CI   | 59.00      ← ELSE price: unchanged
```

```sql
ROLLBACK;
```

One statement means one pass over the table, and every row is changed **exactly once**. Running three separate `UPDATE`s would risk changing a product twice (9.99 → 10.99 by the first, then +5% by the second).

> The `ELSE price` matters. Without it, products ≥ 50 would get **NULL**, which `NOT NULL` would reject, or worse, accept on a nullable column.

---

## 6. Safe division

### 6.1 The crash

"What % of each category's products have sold at least once?"

```sql
SELECT c.name,
       count(DISTINCT oi.product_id) AS sold,
       count(DISTINCT p.id)          AS products,
       100 * count(DISTINCT oi.product_id) / count(DISTINCT p.id) AS pct_sold
FROM   categories c
LEFT   JOIN products p     ON p.category_id = c.id
LEFT   JOIN order_items oi ON oi.product_id = p.id
GROUP  BY c.id;
-- ERROR:  division by zero          ← Garden: 0 / 0
```

**One** empty category breaks the **whole** report. A dashboard query that worked yesterday fails today because someone added a new, empty category.

### 6.2 The fix: `NULLIF(denominator, 0)`

`NULLIF(a, b)` returns **NULL if a = b**, otherwise `a`. Dividing by NULL gives NULL instead of an error:

```sql
SELECT c.name,
       count(DISTINCT oi.product_id) AS sold,
       count(DISTINCT p.id)          AS products,
       round(100.0 * count(DISTINCT oi.product_id)
                   / NULLIF(count(DISTINCT p.id), 0), 1) AS pct_sold
FROM   categories c
LEFT   JOIN products p     ON p.category_id = c.id
LEFT   JOIN order_items oi ON oi.product_id = p.id
GROUP  BY c.id
ORDER  BY c.name;
```

```
    name    | sold | products | pct_sold
------------+------+----------+----------
 Garden     |    0 |        0 |        ∅     ← "not applicable", not a crash
 Home Decor |    2 |        5 |     40.0
 Kitchen    |    4 |        6 |     66.7
 Lighting   |    3 |        4 |     75.0
 Textiles   |    1 |        3 |     33.3
```

Want 0 instead of NULL? Wrap it: `coalesce(round(… / NULLIF(…, 0), 1), 0)`. But think first: "0% sold" and "no products to sell" mean different things. NULL is often the more honest answer.

> ✅ **Make it a habit:** every division in a report gets `/ NULLIF(denominator, 0)`.

### 6.3 The integer-division trap again

```sql
SELECT 3 / 5          AS int_div,     -- 0
       100 * 3 / 5    AS pct_int,     -- 60
       100.0 * 3 / 5  AS pct_num;     -- 60.0000000000000000
```

`count(…)` returns integers, so `100 * sold / products` truncates (Lesson 2.1). Start with **`100.0`** (or cast to `numeric`) to get decimals.

### 6.4 Average order value per customer

```sql
SELECT c.full_name,
       count(o.id)         FILTER (WHERE o.status <> 'cancelled') AS orders,
       sum(o.total_amount) FILTER (WHERE o.status <> 'cancelled') AS spent,
       round(sum(o.total_amount) FILTER (WHERE o.status <> 'cancelled')
             / NULLIF(count(o.id) FILTER (WHERE o.status <> 'cancelled'), 0), 2) AS avg_order_value
FROM   customers c
LEFT   JOIN orders o ON o.customer_id = c.id
GROUP  BY c.id
ORDER  BY avg_order_value DESC NULLS LAST;
```

```
   full_name    | orders | spent  | avg_order_value
----------------+--------+--------+-----------------
 Imran Hossain  |      1 | 129.00 |          129.00
 Mitu Akter     |      1 |  65.00 |           65.00
 ...
 Karim Ahmed    |      2 |  70.00 |           35.00
 Rahim Uddin    |      2 |  65.00 |           32.50
 Nadia Islam    |      2 |  58.00 |           29.00
 Arif Chowdhury |      0 |      ∅ |               ∅     ← no crash
```

---

## 7. COALESCE: the first non-NULL value

`coalesce(a, b, c, …)` returns the **first argument that isn't NULL** (Lesson 2.4).

```sql
SELECT full_name,
       coalesce(phone, email)       AS contact,          -- a fallback chain
       coalesce(phone, 'not given') AS phone_display     -- a display default
FROM   customers ORDER BY id LIMIT 3;
```

```
  full_name  |    contact     | phone_display
-------------+----------------+----------------
 Rahim Uddin | +8801711000001 | +8801711000001
 Karim Ahmed | karim@mail.com | not given
 Nadia Islam | +8801811000003 | +8801811000003
```

Common uses:

| Use | Example |
|-----|---------|
| Display defaults | `coalesce(description, '(no description)')` |
| Fallback chains | `coalesce(nickname, full_name, email)` |
| Sum of nothing → 0 | `coalesce(sum(total_amount), 0)` (Lesson 2.6) |
| LEFT JOIN zeros | `coalesce(b.revenue, 0)` (Lesson 5.1) |
| Optional filter parameters | `WHERE category_id = coalesce($1, category_id)` |

### Types must match

```sql
SELECT coalesce(date_of_birth, 'unknown') FROM customers;
-- ERROR:  invalid input syntax for type date: "unknown"

SELECT coalesce(date_of_birth::text, 'unknown') FROM customers;   -- ✅ both text
```

`coalesce` is just shorthand for a `CASE`, so the same "one result type" rule applies.

> 💡 Use `coalesce` for **display** and **calculations**, but don't hide NULLs that mean something. A report that shows "0" for "unknown" can mislead.

---

## 8. NULLIF for cleaning data

Imports often contain **empty strings** where NULL was meant (Lesson 2.4: `''` is not NULL). Clean them as they arrive:

```sql
SELECT v AS raw, NULLIF(btrim(v), '') AS cleaned
FROM   (VALUES ('+8801700000000'), (''), ('   '), (NULL)) AS t(v);
```

```
      raw       |    cleaned
----------------+----------------
 +8801700000000 | +8801700000000
                | ∅
                | ∅
 ∅              | ∅
```

`btrim` removes surrounding spaces, and `NULLIF(…, '')` turns what's left, if empty, into NULL. It's typical in `INSERT … SELECT` from a staging table:

```sql
INSERT INTO customers (email, full_name, phone)
SELECT lower(btrim(email)), btrim(full_name), NULLIF(btrim(phone), '')
FROM   staging_customers;
```

Otherwise the phone CHECK from Lesson 3.3 would reject `''`, which matches neither NULL nor the E.164 pattern.

| Function | Does | Think of it as |
|----------|------|----------------|
| `coalesce(x, d)` | NULL → d | "fill in missing values" |
| `NULLIF(x, v)` | v → NULL | "treat this value as missing" |

---

## 9. GREATEST and LEAST: clamping values

```sql
SELECT name, price,
       greatest(price - 15, 5.00) AS flash_price,      -- $15 off, but never below $5
       least(stock, 10)           AS max_per_order     -- limit 10 per order, or the stock if lower
FROM   products WHERE category_id = 1 ORDER BY id;
```

```
        name         | price | flash_price | max_per_order
---------------------+-------+-------------+---------------
 Ceramic Mug         | 12.50 |        5.00 |            10
 Bamboo Serving Tray | 25.00 |       10.00 |            10
 Steel Kettle        | 45.00 |       30.00 |            10
 Wooden Spoon Set    |  9.99 |        5.00 |            10
 Glass Storage Jar   |  7.50 |        5.00 |             0
 Cast Iron Pan       | 59.00 |       44.00 |            10
```

- `greatest(…)` / `least(…)` pick the largest or smallest **of their arguments** (across columns), while `max`/`min` work **across rows**.
- PostgreSQL's versions **ignore NULLs**: `greatest(1, NULL, 3) = 3`. Only if **all** arguments are NULL is the result NULL. (Some other databases return NULL if any argument is NULL, so watch out when porting SQL.)

---

## 10. When a CASE guard doesn't protect you

`CASE` evaluates branches **lazily for each row**, so this is safe:

```sql
SELECT CASE WHEN x = 0 THEN 0 ELSE 10 / x END
FROM   (VALUES (0), (5)) v(x);
-- 0, 2   ✅ 10/0 is never evaluated for the x = 0 row
```

But PostgreSQL **simplifies constant expressions while planning**, before any rows are read:

```sql
SELECT CASE WHEN count(*) = 0 THEN 0 ELSE 1/0 END FROM products;
-- ERROR:  division by zero          ← 1/0 is a constant and was evaluated during planning
```

There are 18 products, so the `ELSE` branch would never "really" run for a zero count, but the constant `1/0` is calculated first. Aggregates in the condition (`count(*) = 0`) don't prevent this either.

In practice:
- A guard **does** protect expressions that use **column values** (`10 / x`).
- It **doesn't** protect expressions that are **constant** in the query, and that includes values your application inserts as literals instead of parameters.
- **`/ NULLIF(d, 0)` doesn't depend on any evaluation order**, which is another reason to prefer it.

---

## 11. Common mistakes

| ❌ Mistake | ✅ Fix |
|-----------|-------|
| Range conditions in the wrong order | Most specific first: first match wins |
| No `ELSE` where a missing case is a bug | `ELSE 'Unknown'`, or an explicit error value |
| Mixing text and numbers in branches | Cast so every branch has the same type |
| `CASE col WHEN NULL …` | `CASE WHEN col IS NULL …` |
| `x / y` in reports | `x / NULLIF(y, 0)` |
| `100 * a / b` with integers | `100.0 * a / b` |
| `coalesce(date_col, 'unknown')` | `coalesce(date_col::text, 'unknown')` |
| `coalesce(x, 0)` that hides meaningful NULLs | Show NULL or "n/a" when "unknown" differs from "zero" |
| Several `UPDATE`s for tiered changes | One `UPDATE … SET col = CASE … END` |
| The same `CASE` copied into 10 queries | A lookup table or a view |
| Relying on CASE to avoid errors in constant expressions | `NULLIF`, or proper guards on column values |

---

## 12. Exercises

Reset first (`./seeds/reset.sh`).

**Q1.** Segment customers by non-cancelled spend: `'VIP'` (≥ 100), `'regular'` (≥ 50), `'new'` (> 0), `'never ordered'` (nothing). Show each customer's segment, then the **count per segment**.

**Q2.** Product list badges: `'SOLD OUT'` if stock = 0, `'Only N left!'` if stock < 10, `'On sale'` if `compare_at_price` is set, otherwise no badge. Also show the description, or `'(no description)'`. (Test the "On sale" case by setting one `compare_at_price` inside a transaction.)

**Q3.** Pivot per customer: number of **open**, **fulfilled** and **closed** orders as three columns, plus a total. Include customers with no orders.

**Q4.** For each customer with orders, what % of their orders were **delivered**? Use safe division, 1 decimal place.

**Q5.** **Average order value per category**: revenue from non-cancelled lines in that category ÷ number of distinct orders that contain that category. Include Garden without crashing.

**Q6.** Explain why the "wrong order" tier query produced no premium products, and rewrite it correctly in **ascending** order (budget first).

**Q7.** Clean this imported phone list: trim spaces, turn empty values into NULL, then label each result `'valid'`, `'invalid'` or `'missing'` using the E.164 pattern `^\+[1-9][0-9]{7,14}$`.
```sql
VALUES ('+8801711000099'), (' +8801811000088 '), (''), ('01711000077'), (NULL)
```

**Q8.** In a transaction, apply a tiered price change to **Lighting**: under $20 → +$2, $20 to $99.99 → +10%, $100+ → −5%, rounded to 2 decimals. Return the old and new price of each product (hint: join or use a CTE to keep the old price). Roll back.

**Q9.** Free shipping starts at $50. For each non-cancelled order, show the total and **how much more** the customer would have needed to spend for free shipping (0 if they already qualified), using `greatest`.

**Q10. (Thinking)** Why does `SELECT CASE WHEN count(*) = 0 THEN 0 ELSE 1/0 END FROM products` fail even though there are 18 products? Why is `x / NULLIF(y, 0)` a more reliable pattern than `CASE WHEN y = 0 THEN NULL ELSE x / y END`?

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
WITH spend AS (
    SELECT c.id, c.full_name,
           coalesce(sum(o.total_amount) FILTER (WHERE o.status <> 'cancelled'), 0) AS spent
    FROM   customers c
    LEFT   JOIN orders o ON o.customer_id = c.id
    GROUP  BY c.id
),
segmented AS (
    SELECT full_name, spent,
           CASE WHEN spent >= 100 THEN 'VIP'
                WHEN spent >= 50  THEN 'regular'
                WHEN spent > 0    THEN 'new'
                ELSE 'never ordered'
           END AS segment
    FROM   spend
)
SELECT segment, count(*) AS customers, string_agg(full_name, ', ' ORDER BY full_name) AS who
FROM   segmented
GROUP  BY segment
ORDER  BY min(spent) DESC;
```
```
    segment    | customers |                              who
---------------+-----------+------------------------------------------------------------------
 VIP           |         1 | Imran Hossain
 regular       |         5 | Karim Ahmed, Mitu Akter, Nadia Islam, Rahim Uddin, Tanvir Hasan
 new           |         2 | Fatema Khatun, Sadia Rahman
 never ordered |         1 | Arif Chowdhury
```

**A2.**
```sql
BEGIN;
UPDATE products SET compare_at_price = 49.00 WHERE sku = 'LGT-LMP-TBL';

SELECT name, stock,
       CASE WHEN stock = 0                    THEN 'SOLD OUT'
            WHEN stock < 10                   THEN 'Only ' || stock || ' left!'
            WHEN compare_at_price IS NOT NULL THEN 'On sale'
       END AS badge,
       coalesce(description, '(no description)') AS description
FROM   products
WHERE  is_published
ORDER  BY id;
-- Table Lamp → 'On sale'; Rattan Pendant Light → 'Only 5 left!'; Jute Rug → 'SOLD OUT'; …
ROLLBACK;
```
(The order of the `WHEN`s is a **business decision**: a sold-out product on sale shows "SOLD OUT".)

**A3.**
```sql
SELECT c.full_name,
       count(o.id) FILTER (WHERE o.status IN ('pending', 'paid'))      AS open,
       count(o.id) FILTER (WHERE o.status IN ('shipped', 'delivered')) AS fulfilled,
       count(o.id) FILTER (WHERE o.status IN ('cancelled', 'refunded')) AS closed,
       count(o.id)                                                     AS total
FROM   customers c
LEFT   JOIN orders o ON o.customer_id = c.id
GROUP  BY c.id
ORDER  BY total DESC, c.full_name;
-- Rahim: 0 open, 2 fulfilled, 1 closed (3) | Karim: 1, 1, 0 | … | Arif: 0, 0, 0
```
(`count(o.id)`, not `count(*)`: after the LEFT JOIN, Arif's NULL row must count as 0. That's Lesson 4.1.)

**A4.**
```sql
SELECT c.full_name,
       count(*) FILTER (WHERE o.status = 'delivered') AS delivered,
       count(*)                                        AS orders,
       round(100.0 * count(*) FILTER (WHERE o.status = 'delivered')
                   / NULLIF(count(*), 0), 1)           AS pct_delivered
FROM   customers c
JOIN   orders o ON o.customer_id = c.id
GROUP  BY c.id
ORDER  BY pct_delivered DESC, c.full_name;
-- Rahim 2/3 66.7 | Karim 1/2 50.0 | Nadia 1/2 50.0 | the others 0.0
```
(With an inner join every group has ≥ 1 order, so `NULLIF` isn't strictly needed here. Keep it anyway: the query may later become a LEFT JOIN.)

**A5.**
```sql
WITH lines AS (
    SELECT p.category_id, oi.order_id, oi.line_total
    FROM   order_items oi
    JOIN   orders o   ON o.id = oi.order_id
    JOIN   products p ON p.id = oi.product_id
    WHERE  o.status <> 'cancelled'
)
SELECT c.name,
       coalesce(sum(l.line_total), 0)  AS revenue,
       count(DISTINCT l.order_id)      AS orders,
       round(sum(l.line_total) / NULLIF(count(DISTINCT l.order_id), 0), 2) AS avg_order_value
FROM   categories c
LEFT   JOIN lines l ON l.category_id = c.id
GROUP  BY c.id
ORDER  BY avg_order_value DESC NULLS LAST;
```
```
    name    | revenue | orders | avg_order_value
------------+---------+--------+-----------------
 Lighting   |  268.96 |      4 |           67.24
 Home Decor |   65.96 |      2 |           32.98
 Kitchen    |  175.98 |      6 |           29.33
 Textiles   |   22.00 |      1 |           22.00
 Garden     |       0 |      0 |               ∅
```

**A6.** `CASE` stops at the **first** true `WHEN`. Every price ≥ 50 is also ≥ 20, so it matched `'mid'` first and the `'premium'` branch was never reached. Ascending version: test the **upper** bound each time.
```sql
CASE WHEN price < 20 THEN 'budget'
     WHEN price < 50 THEN 'mid'
     ELSE 'premium'
END
```

**A7.**
```sql
SELECT raw, cleaned,
       CASE WHEN cleaned IS NULL                      THEN 'missing'
            WHEN cleaned ~ '^\+[1-9][0-9]{7,14}$'     THEN 'valid'
            ELSE 'invalid'
       END AS status
FROM  (SELECT v AS raw, NULLIF(btrim(v), '') AS cleaned
       FROM (VALUES ('+8801711000099'), (' +8801811000088 '), (''), ('01711000077'), (NULL)) t(v)) s;
```
```
        raw        |    cleaned     | status
-------------------+----------------+---------
 +8801711000099    | +8801711000099 | valid
  +8801811000088   | +8801811000088 | valid      ← trimming saved it
                   | ∅              | missing
 01711000077       | 01711000077    | invalid
 ∅                 | ∅              | missing
```

**A8.**
```sql
BEGIN;
WITH old AS (SELECT id, price AS old_price FROM products WHERE category_id = 3)
UPDATE products p
SET    price = CASE
                   WHEN p.price < 20  THEN p.price + 2.00
                   WHEN p.price < 100 THEN round(p.price * 1.10, 2)
                   ELSE round(p.price * 0.95, 2)
               END,
       updated_at = now()
FROM   old
WHERE  p.id = old.id
RETURNING p.sku, old.old_price, p.price AS new_price;
```
```
     sku     | old_price | new_price
-------------+-----------+-----------
 LGT-LMP-TBL |     40.00 |     44.00
 LGT-PND-RTN |    129.00 |    122.55
 LGT-LMP-DSK |     32.50 |     35.75
 LGT-STR-LED |     14.99 |     16.99
```
```sql
ROLLBACK;
```
(The CTE reads the table's **snapshot** before the update (Lesson 5.1, Rule 1), so `old_price` really is the old price. On PG 18 you could write `RETURNING old.price, new.price` instead, as in Lesson 2.3.)

**A9.**
```sql
SELECT id, total_amount,
       greatest(50.00 - total_amount, 0) AS needed_for_free_shipping
FROM   orders
WHERE  status <> 'cancelled'
ORDER  BY id;
-- order 1: 25.00 → 25.00 | order 3: 40.00 → 10.00 | order 6: 59.96 → 0 | order 8: 129.00 → 0 | …
```

**A10.** `1/0` contains only constants, so PostgreSQL evaluates it while **planning** the query, before rows are read or the `WHEN` condition is checked. `CASE` only delays evaluation of expressions that depend on **row values**.
`x / NULLIF(y, 0)` never divides by zero at all: when `y = 0`, the denominator becomes NULL and the result is NULL. It doesn't depend on evaluation order, planner simplifications or branch order. It's also shorter, and the denominator is written only once.

</details>

---

## Summary

- **`CASE`** is if/then logic as an expression. **Simple** (`CASE x WHEN v …`) for exact values, **searched** (`CASE WHEN cond …`) for everything else.
- **First match wins**: order range conditions carefully. With no `ELSE`, the result is **NULL**. All branches need **one type**. Test NULL with the **searched** form and `IS NULL`.
- **Pivots:** one aggregate per column with `FILTER (WHERE …)` (or `sum(CASE …)`).
- **`UPDATE … SET x = CASE … END`** applies different rules in one pass, changing every row once. Don't forget `ELSE x`.
- **Safe division:** `x / NULLIF(y, 0)`, and use `100.0` to avoid integer division.
- **`coalesce`** fills in NULLs (with matching types). **`NULLIF`** turns a value into NULL (cleaning empty strings).
- **`greatest` / `least`** clamp values across columns, and ignore NULLs in PostgreSQL.
- A `CASE` guard protects expressions on **row values**, not **constant** expressions, which are evaluated during planning.

**Next:** [Lesson 5.5: Date & Time Mastery](5_date_time_mastery.md). Sales by hour **in the customer's time zone**, `date_trunc` and `generate_series` for reports with no missing days, intervals, week and month boundaries, and the time zone bugs that break daily reports.
