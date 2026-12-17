# Lesson 4.1: INNER, LEFT, RIGHT, FULL JOIN

> **Level:** Intermediate · **Time:** about 75 minutes · **Needs:** Section 3 done (migrations 001 to 005, three seed files)

## What you'll learn

1. What a join actually does (a mental model you can always fall back on)
2. **`INNER JOIN`**: only rows that match
3. **`LEFT JOIN`**: keep every row from the left, even with no match
4. **Anti-joins**: "customers who have **never** ordered"
5. The **`ON` vs `WHERE` trap** that silently turns a LEFT JOIN into an INNER JOIN
6. **`count(*)` vs `count(column)`** after a LEFT JOIN
7. `RIGHT JOIN`, **`FULL JOIN`** (reconciling two lists), `CROSS JOIN`
8. **Row multiplication**: the join bug that inflates revenue reports
9. `USING`, aliases, ambiguous columns, joins on ranges

> 🔄 **Reset first:** `./seeds/reset.sh`

---

## 1. The ShopNest problem

You've been writing `JOIN … ON …` since Lesson 2.6, mostly by copying. Some results have been odd:

- The **Garden** category never shows up in category reports.
- The **clearance** tag disappears from tag counts.
- "Customers and their order counts" doesn't include customers with no orders.

And a new problem has come in from finance:

> "The revenue report says **$660.35**, but the orders add up to **$545.40**. Which is right?"

All four come from **not knowing exactly what each join does**.

---

## 2. What a join does

A join combines rows from two tables. The mental model:

1. Pair **every** row of A with **every** row of B (all combinations).
2. Keep the pairs where the **`ON` condition** is true.
3. (For outer joins) **add back** rows that found no partner, with NULLs filling the other side.

PostgreSQL doesn't *actually* build every combination. It uses smart algorithms (nested loop, hash join and merge join, Lesson 10.2), but the **result is always as if it had**.

Step 1 on its own is the `CROSS JOIN`:

```sql
SELECT count(*) FROM customers CROSS JOIN orders;   -- 108 = 9 customers × 12 orders
```

Step 2 keeps only the pairs that belong together (`o.customer_id = c.id`): **12 rows**, one per order.

---

## 3. INNER JOIN: only matches

```sql
SELECT o.id, c.full_name, o.status, o.total_amount
FROM   orders o
INNER  JOIN customers c ON c.id = o.customer_id
ORDER  BY o.id
LIMIT  4;
```

```
 id |  full_name  |  status   | total_amount
----+-------------+-----------+--------------
  1 | Rahim Uddin | delivered |        25.00
  2 | Karim Ahmed | delivered |        25.00
  3 | Rahim Uddin | delivered |        40.00
  4 | Nadia Islam | delivered |        36.00
```

- `INNER JOIN` and plain `JOIN` are the same thing.
- A row appears **only if it has a partner** on the other side.

```sql
SELECT count(*) AS rows, count(DISTINCT c.id) AS customers
FROM   customers c
JOIN   orders o ON o.customer_id = c.id;
--  rows | customers
--    12 |         8           ← but we have 9 customers!
```

One customer **vanished**: the one with no orders. With INNER JOIN, rows without a match are **dropped without warning**.

```
   customers          orders              INNER JOIN result
 ┌──────────┐      ┌──────────┐
 │ Rahim    │──┬──►│ order 1  │          Rahim  – order 1
 │          │  ├──►│ order 3  │          Rahim  – order 3
 │          │  └──►│ order 10 │          Rahim  – order 10
 │ Karim    │──┬──►│ order 2  │          Karim  – order 2
 │          │  └──►│ order 12 │          Karim  – order 12
 │ …        │      │ …        │          …
 │ Arif     │  ✗   │          │          (Arif: no match → dropped)
 └──────────┘      └──────────┘
```

---

## 4. LEFT JOIN: keep everything on the left

```sql
SELECT c.full_name, o.id AS order_id, o.status
FROM   customers c
LEFT   JOIN orders o ON o.customer_id = c.id
WHERE  c.full_name IN ('Arif Chowdhury', 'Karim Ahmed')
ORDER  BY c.id, o.id;
```

```
   full_name    | order_id |  status
----------------+----------+-----------
 Karim Ahmed    |        2 | delivered
 Karim Ahmed    |       12 | paid
 Arif Chowdhury |        ∅ | ∅          ← kept, with NULLs for the order columns
```

**`LEFT JOIN`** = every row from the **left** table (the one written first), **plus** matches from the right where there are any. Where there's no match, the right-side columns are **NULL**.

### 4.1 Counting with LEFT JOIN: `count(*)` vs `count(column)`

"Every customer and their number of orders":

```sql
SELECT c.full_name,
       count(o.id) AS orders,          -- ✅ counts matched orders
       count(*)    AS wrong_count      -- ❌ counts ROWS (including the NULL-filled one)
FROM   customers c
LEFT   JOIN orders o ON o.customer_id = c.id
GROUP  BY c.id
ORDER  BY orders DESC, c.full_name;
```

```
   full_name    | orders | wrong_count
----------------+--------+-------------
 Rahim Uddin    |      3 |           3
 Karim Ahmed    |      2 |           2
 Nadia Islam    |      2 |           2
 Fatema Khatun  |      1 |           1
 Imran Hossain  |      1 |           1
 Mitu Akter     |      1 |           1
 Sadia Rahman   |      1 |           1
 Tanvir Hasan   |      1 |           1
 Arif Chowdhury |      0 |           1     ← count(*) says 1 order. Wrong!
```

Arif's row exists in the result (with NULLs), so `count(*)` counts it. `count(o.id)` skips NULLs (Lesson 2.6), so it gives the right answer: **0**.

> ✅ **Rule:** after a LEFT JOIN, count a **column from the right table**, ideally its primary key.

### 4.2 The missing Garden and clearance, finally

```sql
SELECT cat.name, count(p.id) AS products
FROM   categories cat
LEFT   JOIN products p ON p.category_id = cat.id
GROUP  BY cat.id
ORDER  BY products DESC, cat.name;
```

```
    name    | products
------------+----------
 Kitchen    |        6
 Home Decor |        5
 Lighting   |        4
 Textiles   |        3
 Garden     |        0      ← finally!
```

```sql
SELECT t.name, count(pt.product_id) AS products
FROM   tags t
LEFT   JOIN product_tags pt ON pt.tag_id = t.id
GROUP  BY t.id
ORDER  BY products DESC, t.name;
-- gift 7, handmade 6, eco 5, bestseller 3, clearance 0  ✅
```

---

## 5. Anti-join: rows **without** a match

"Customers who have **never** ordered", for a win-back email campaign:

```sql
SELECT c.full_name, c.email
FROM   customers c
LEFT   JOIN orders o ON o.customer_id = c.id
WHERE  o.id IS NULL;              -- keep only the rows where no order matched
```

```
   full_name    |     email
----------------+---------------
 Arif Chowdhury | arif@mail.com
```

How it works: the LEFT JOIN keeps Arif with `o.id = NULL`, and `WHERE o.id IS NULL` keeps **only** those unmatched rows.

Test the right table's **primary key** (or any NOT NULL column) for NULL. Then a NULL can only mean "no match", never "the column happened to be empty".

The same query written with `NOT EXISTS` (Lesson 3.4, Q9):

```sql
SELECT c.full_name, c.email
FROM   customers c
WHERE  NOT EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id);
```

Both are correct, and PostgreSQL usually runs them **the same way** (as an "anti join"). Prefer `NOT EXISTS` when the intent is "doesn't exist", and **never** use `NOT IN` with a subquery that might return NULL (Lesson 2.4).

"Products that have never been ordered":

```sql
SELECT p.sku, p.name
FROM   products p
LEFT   JOIN order_items oi ON oi.product_id = p.id
WHERE  oi.product_id IS NULL
ORDER  BY p.id;
-- 8 products: Glass Storage Jar, Cast Iron Pan, Jute Rug, Terracotta Vase,
--             Round Mirror, Desk Lamp, Wool Throw Blanket, Linen Napkins
```

---

## 6. ⚠️ The `ON` vs `WHERE` trap

"Every customer, with their number of **delivered** orders (0 if none)":

```sql
-- ❌ WRONG: the filter is in WHERE
SELECT c.full_name, count(o.id) AS delivered
FROM   customers c
LEFT   JOIN orders o ON o.customer_id = c.id
WHERE  o.status = 'delivered'
GROUP  BY c.id
ORDER  BY c.id;
```

```
  full_name  | delivered
-------------+-----------
 Rahim Uddin |         2
 Karim Ahmed |         1
 Nadia Islam |         1
(3 rows)                     ← 6 customers missing!
```

Why? Step by step:
1. The LEFT JOIN keeps Arif with `o.status = NULL`, and Fatema with `o.status = 'shipped'`.
2. `WHERE o.status = 'delivered'` throws away **every row** where that isn't true: NULL rows (customers with no orders) **and** rows with other statuses.
3. Customers left without any row disappear. **The LEFT JOIN has quietly become an INNER JOIN.**

```sql
-- ✅ RIGHT: the filter on the right table goes in ON
SELECT c.full_name, count(o.id) AS delivered
FROM   customers c
LEFT   JOIN orders o ON o.customer_id = c.id
                    AND o.status = 'delivered'      -- "match only delivered orders"
GROUP  BY c.id
ORDER  BY c.id;
```

```
   full_name    | delivered
----------------+-----------
 Rahim Uddin    |         2
 Karim Ahmed    |         1
 Nadia Islam    |         1
 Fatema Khatun  |         0
 Tanvir Hasan   |         0
 Sadia Rahman   |         0
 Arif Chowdhury |         0
 Mitu Akter     |         0
 Imran Hossain  |         0
(9 rows) ✅
```

| Where the condition goes | Effect in a LEFT JOIN |
|---------------------------|----------------------|
| `ON` (on the **right** table) | Decides **which right rows count as a match**. Left rows are always kept. |
| `WHERE` (on the **right** table) | **Removes rows after the join**, including the NULL-filled ones, so it behaves like INNER |
| `WHERE` (on the **left** table) | ✅ Normal filtering of the left side (`WHERE c.is_active`) |
| `WHERE right.pk IS NULL` | ✅ The deliberate anti-join |

> 🔑 **For INNER JOIN, `ON` and `WHERE` give the same result.** For **outer** joins they're very different. Filter the **optional side in `ON`**.

---

## 7. RIGHT JOIN, FULL JOIN, CROSS JOIN

### 7.1 RIGHT JOIN: a mirrored LEFT JOIN

```sql
SELECT c.full_name, o.id
FROM   orders o
RIGHT  JOIN customers c ON c.id = o.customer_id     -- keep all CUSTOMERS (the right table)
WHERE  o.id IS NULL;
-- Arif Chowdhury | ∅
```

`A RIGHT JOIN B` = `B LEFT JOIN A`. Most teams **only write LEFT JOINs** (put the "keep everything" table first), because queries read more easily from top to bottom.

### 7.2 FULL JOIN: keep unmatched rows from both sides

**Scenario: a stock-take.** The warehouse counted the Kitchen and Lighting shelves by hand. Compare their count with the system:

```sql
CREATE TEMP TABLE stock_count (sku text PRIMARY KEY, counted int NOT NULL);
INSERT INTO stock_count VALUES
  ('KIT-MUG-350', 118), ('KIT-TRAY-BMB', 40), ('KIT-KETL-STL', 30),
  ('LGT-LMP-TBL',  22), ('LGT-PND-RTN',   4),
  ('BTH-TWL-CTN',  12);                     -- found on a shelf, but not in the catalog!

SELECT coalesce(p.sku, sc.sku) AS sku,
       p.stock                 AS system_stock,
       sc.counted,
       CASE WHEN p.sku  IS NULL       THEN 'not in catalog'
            WHEN sc.sku IS NULL       THEN 'not counted'
            WHEN p.stock <> sc.counted THEN 'mismatch'
            ELSE 'ok' END            AS status
FROM   products p
FULL   JOIN stock_count sc ON sc.sku = p.sku
WHERE  p.sku IS NULL                                  -- unknown items
   OR  p.category_id IN (1, 3)                        -- Kitchen and Lighting only
ORDER  BY status, sku;
```

```
     sku      | system_stock | counted |     status
--------------+--------------+---------+----------------
 KIT-MUG-350  |          120 |     118 | mismatch        ← 2 mugs missing
 LGT-PND-RTN  |            5 |       4 | mismatch
 KIT-JAR-GLS  |            0 |       ∅ | not counted
 KIT-PAN-CI   |           12 |       ∅ | not counted
 KIT-SPN-SET  |          200 |       ∅ | not counted     ← someone skipped a shelf
 LGT-LMP-DSK  |           18 |       ∅ | not counted
 LGT-STR-LED  |           75 |       ∅ | not counted
 BTH-TWL-CTN  |            ∅ |      12 | not in catalog  ← only FULL JOIN can show this
 KIT-KETL-STL |           30 |      30 | ok
 KIT-TRAY-BMB |           40 |      40 | ok
 LGT-LMP-TBL  |           22 |      22 | ok
```

- A **LEFT** JOIN from products would miss `BTH-TWL-CTN`.
- A **RIGHT** (or reversed LEFT) JOIN would miss the products that weren't counted.
- **FULL JOIN** shows both kinds of mismatch at once. `coalesce(p.sku, sc.sku)` picks whichever side has the SKU.

> FULL JOIN is the go-to tool for **reconciliation**: bank statement vs payments, supplier invoice vs purchase order, old system vs new system after a migration.

### 7.3 CROSS JOIN: every combination

```sql
SELECT count(*) FROM customers CROSS JOIN orders;   -- 108
SELECT count(*) FROM customers, orders;             -- 108, same thing (old comma syntax)
```

It's useful on purpose for things like "every product × every size" or "every day × every category" (to fill gaps in reports, Lesson 5.5). By accident, usually a **forgotten join condition**, it can produce millions of rows.

---

## 8. ⚠️ Row multiplication: the $660.35 bug

Finance's mystery:

```sql
SELECT sum(total_amount) FROM orders;
-- 545.40   ← the truth

SELECT sum(o.total_amount) AS wrong_revenue, sum(oi.line_total) AS items_revenue
FROM   orders o
JOIN   order_items oi ON oi.order_id = o.id;
-- wrong_revenue | items_revenue
--        660.35 |        545.40
```

`orders` has 12 rows. After joining `order_items` there are **14**, because orders 9 and 11 have **two lines each**, so their order row appears **twice**. Their `total_amount` is added twice:

```
545.40 + 49.95 (order 9 again) + 65.00 (order 11 again) = 660.35
```

Per customer, the damage hides even better:

```sql
SELECT c.full_name, sum(o.total_amount) AS wrong
FROM   customers c
JOIN   orders o       ON o.customer_id = c.id
JOIN   order_items oi ON oi.order_id = o.id
GROUP  BY c.id ORDER BY c.id;
-- Sadia Rahman  99.90   ← really 49.95
-- Mitu Akter   130.00   ← really 65.00
-- (everyone else looks right, so the bug passes a quick glance)
```

### The rule

> 🔑 **Joining a "one" row to "many" rows repeats the "one" row.** Columns from the "one" side (`orders.total_amount`) are **multiplied**. Only aggregate columns from the **most detailed** table in the join (`order_items.line_total`), or aggregate **before** joining.

### Worse: two one-to-manys from the same parent

```sql
-- Ceramic Mug: 3 order lines × 3 tags = 9 rows
SELECT p.name, count(*) AS rows, sum(oi.quantity) AS wrong_units
FROM   products p
JOIN   order_items  oi ON oi.product_id = p.id
JOIN   product_tags pt ON pt.product_id = p.id
WHERE  p.sku = 'KIT-MUG-350'
GROUP  BY p.id;
--     name     | rows | wrong_units
--  Ceramic Mug |    9 |          18     ← real units sold: 6
```

Order lines and tags have **nothing to do with each other**, but joining both to the product creates every combination of them (lines × tags). This is called a **fan-out**.

**Fixes:**
1. Only join what you need for **this** question. Don't join `product_tags` to count units.
2. **Aggregate first, then join** the small results (subqueries and CTEs, Lessons 4.4 and 5.1).
3. `count(DISTINCT …)` can save counts, but **not sums**, because two different lines with the same amount would be merged.

> ✅ **Habit:** before trusting a report built on joins, compare a quick **row count** with and without the joins, and **compare totals with a known figure** (`SELECT sum(total_amount) FROM orders`).

---

## 9. Practical details

### 9.1 Aliases and ambiguous columns

```sql
SELECT id, status FROM orders JOIN customers ON customers.id = orders.customer_id;
-- ERROR:  column reference "id" is ambiguous
```

Both tables have `id`. **Always qualify columns with a short table alias** in joins (`o.id`, `c.id`). It also documents where each value comes from.

### 9.2 `USING`: when both columns have the same name

```sql
SELECT product_id, count(DISTINCT order_id) AS orders, count(DISTINCT tag_id) AS tags
FROM   order_items
JOIN   product_tags USING (product_id)          -- = ON order_items.product_id = product_tags.product_id
GROUP  BY product_id
ORDER  BY product_id;
```

`USING (col)` is shorter and outputs a **single** `product_id` column. It only works when the names match, which is why `orders.customer_id = customers.id` still needs `ON`.

> ❌ Avoid `NATURAL JOIN`: it joins on **every** column with the same name, so `created_at` and `updated_at` silently become join conditions too.

### 9.3 Joining on a range (non-equi join)

Join conditions don't have to use `=`. Shipping fees by weight band:

```sql
CREATE TEMP TABLE shipping_bands (band text, min_grams int, max_grams int, fee numeric(6,2));
INSERT INTO shipping_bands VALUES
  ('S', 0, 499, 2.50), ('M', 500, 1499, 4.00), ('L', 1500, 2999, 6.50), ('XL', 3000, 99999, 9.00);

SELECT p.name, p.weight_grams, b.band, b.fee
FROM   products p
JOIN   shipping_bands b ON p.weight_grams BETWEEN b.min_grams AND b.max_grams
WHERE  p.is_published
ORDER  BY p.weight_grams DESC
LIMIT  5;
```

```
         name         | weight_grams | band | fee
----------------------+--------------+------+------
 Jute Rug             |         3500 | XL   | 9.00
 Rattan Pendant Light |         2000 | L    | 6.50
 Table Lamp           |         1500 | L    | 6.50
 Wool Throw Blanket   |         1400 | M    | 4.00
 Desk Lamp            |         1300 | M    | 4.00
```

(If bands overlapped, a product would match two bands and be **duplicated**. Lesson 6.4's range types and exclusion constraints prevent overlapping bands.)

### 9.4 Chaining joins

```sql
-- Customers who bought anything from the Lighting category
SELECT DISTINCT c.full_name
FROM   customers   c
JOIN   orders      o   ON o.customer_id = c.id
JOIN   order_items oi  ON oi.order_id   = o.id
JOIN   products    p   ON p.id          = oi.product_id
JOIN   categories  cat ON cat.id        = p.category_id
WHERE  cat.slug = 'lighting'
ORDER  BY c.full_name;
-- Imran Hossain, Mitu Akter, Rahim Uddin, Tanvir Hasan
```

Each `JOIN` follows one FK. Write them in the order you'd walk the relationship diagram. PostgreSQL's planner chooses the actual execution order itself.

---

## 10. Choosing a join

```
Do you need rows from table A that have NO match in B?
 ├─ Only those (anti-join)?          → LEFT JOIN … WHERE b.pk IS NULL   (or NOT EXISTS)
 ├─ All A rows, matched or not?       → LEFT JOIN   (filters on B go in ON!)
 └─ Only matched rows?               → INNER JOIN
Need unmatched rows from BOTH sides?  → FULL JOIN   (reconciliation)
Need every combination?              → CROSS JOIN  (deliberately)
```

| Join | Rows kept |
|------|-----------|
| `INNER` | A ∩ B (matches only) |
| `LEFT` | All A + matched B |
| `RIGHT` | Matched A + all B |
| `FULL` | All A + all B |
| `CROSS` | A × B |

---

## 11. Common mistakes

| ❌ Mistake | ✅ Fix |
|-----------|-------|
| INNER JOIN when "include zero" is needed | LEFT JOIN |
| `count(*)` after a LEFT JOIN | `count(right_table.id)` |
| Filtering the right table in `WHERE` after a LEFT JOIN | Move the condition to `ON` |
| Summing "one"-side columns after joining "many" rows | Aggregate the detailed table, or aggregate first then join |
| Joining two unrelated child tables at once | Separate queries or pre-aggregated subqueries |
| `DISTINCT` to "fix" duplicated rows | Find the fan-out. DISTINCT hides it. |
| Unqualified column names | Alias every table and qualify every column |
| `NATURAL JOIN` | `ON` or `USING` |
| Comma joins with a forgotten condition | Explicit `JOIN … ON` |
| `NOT IN (subquery)` for anti-joins | `NOT EXISTS` or `LEFT JOIN … IS NULL` |

---

## 12. Exercises

Reset first (`./seeds/reset.sh`).

**Q1.** List every order with the customer's **email**, the order **status** and `placed_at`, oldest first.

**Q2.** For **every** customer, show their number of non-cancelled orders and total spent (0 if none), highest spender first.

**Q3.** Which products have **never** been ordered? Write it once with `LEFT JOIN` and once with `NOT EXISTS`.

**Q4.** For every category (including Garden), show how many **published** products it has. Write it so that categories with zero published products still appear.

**Q5.** Show every tag with its number of products, including tags with none.

**Q6.** This query is meant to show each customer's total spent, but two customers' numbers are wrong. Explain why, and fix it **two** ways.
```sql
SELECT c.full_name, sum(o.total_amount) AS spent
FROM   customers c
JOIN   orders o       ON o.customer_id = c.id
JOIN   order_items oi ON oi.order_id = o.id
GROUP  BY c.id;
```

**Q7.** Reproduce the stock-take from section 7.2, but list **only problem rows** (mismatches, not counted, not in catalog) for **all** products, not just Kitchen and Lighting. How many problem rows are there?

**Q8.** Which customers bought something from the **Kitchen** category? One row per customer.

**Q9.** Using the `shipping_bands` table, show each **order** with its total shipping weight (sum of `quantity × weight_grams`) and the matching band. (Hint: aggregate per order first, then join the bands. A subquery in `FROM` works: `FROM (SELECT … GROUP BY …) w JOIN shipping_bands b ON …`.)

**Q10. (Thinking)** Explain in your own words why `LEFT JOIN orders o ON … WHERE o.status = 'paid'` loses customers, while `LEFT JOIN orders o ON … AND o.status = 'paid'` doesn't. Then give one case where putting a condition in `WHERE` after a LEFT JOIN is exactly right.

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
SELECT o.id, c.email, o.status, o.placed_at
FROM   orders o
JOIN   customers c ON c.id = o.customer_id
ORDER  BY o.placed_at, o.id;
-- 12 rows, starting with order 1 (rahim@mail.com, delivered, 2026-12-01 04:15+00)
```

**A2.**
```sql
SELECT c.full_name,
       count(o.id)                       AS orders,
       coalesce(sum(o.total_amount), 0)  AS spent
FROM   customers c
LEFT   JOIN orders o ON o.customer_id = c.id
                    AND o.status <> 'cancelled'
GROUP  BY c.id
ORDER  BY spent DESC, c.full_name;
```
```
   full_name    | orders | spent
----------------+--------+--------
 Imran Hossain  |      1 | 129.00
 Karim Ahmed    |      2 |  70.00
 Mitu Akter     |      1 |  65.00
 Rahim Uddin    |      2 |  65.00     ← his cancelled 12.50 order is excluded
 Tanvir Hasan   |      1 |  59.96
 Nadia Islam    |      2 |  58.00
 Sadia Rahman   |      1 |  49.95
 Fatema Khatun  |      1 |  35.99
 Arif Chowdhury |      0 |      0
```
The `status` filter is in **`ON`**, so Arif stays. `coalesce` turns his NULL sum into 0.

**A3.**
```sql
SELECT p.sku, p.name
FROM   products p
LEFT   JOIN order_items oi ON oi.product_id = p.id
WHERE  oi.product_id IS NULL
ORDER  BY p.id;

SELECT p.sku, p.name
FROM   products p
WHERE  NOT EXISTS (SELECT 1 FROM order_items oi WHERE oi.product_id = p.id)
ORDER  BY p.id;
-- both: 8 rows (Glass Storage Jar … Linen Napkins)
```

**A4.**
```sql
SELECT cat.name, count(p.id) AS published
FROM   categories cat
LEFT   JOIN products p ON p.category_id = cat.id
                      AND p.is_published
GROUP  BY cat.id
ORDER  BY cat.name;
```
```
    name    | published
------------+-----------
 Garden     |         0
 Home Decor |         4
 Kitchen    |         5
 Lighting   |         4
 Textiles   |         2
```

**A5.** The tag query from section 4.2: `clearance` shows **0**.

**A6.** Joining `order_items` repeats each order row once per line. Orders 9 (Sadia) and 11 (Mitu) have 2 lines, so their `total_amount` is summed **twice**: Sadia 99.90 instead of 49.95, Mitu 130.00 instead of 65.00.

Fix 1: **don't join the items at all.** The question doesn't need them.
```sql
SELECT c.full_name, sum(o.total_amount) AS spent
FROM   customers c
JOIN   orders o ON o.customer_id = c.id
GROUP  BY c.id;
```
Fix 2: if you need the items join (e.g. to filter by product), **sum the item-level column** instead:
```sql
SELECT c.full_name, sum(oi.line_total) AS spent
FROM   customers c
JOIN   orders o       ON o.customer_id = c.id
JOIN   order_items oi ON oi.order_id = o.id
GROUP  BY c.id;
```
(Both give Sadia 49.95 and Mitu 65.00.)

**A7.**
```sql
SELECT coalesce(p.sku, sc.sku) AS sku, p.stock AS system_stock, sc.counted
FROM   products p
FULL   JOIN stock_count sc ON sc.sku = p.sku
WHERE  p.sku IS NULL
   OR  sc.sku IS NULL
   OR  p.stock <> sc.counted
ORDER  BY 1;
-- 16 rows: 2 mismatches + 13 products not counted + 1 not in catalog
```
(Only 5 of the 18 products were counted, and 3 of those matched.)

**A8.**
```sql
SELECT DISTINCT c.full_name
FROM   customers   c
JOIN   orders      o   ON o.customer_id = c.id
JOIN   order_items oi  ON oi.order_id   = o.id
JOIN   products    p   ON p.id          = oi.product_id
JOIN   categories  cat ON cat.id        = p.category_id
WHERE  cat.slug = 'kitchen'
ORDER  BY c.full_name;
-- Karim Ahmed, Mitu Akter, Nadia Islam, Rahim Uddin, Sadia Rahman
```
(`DISTINCT` is right here: the question is "which customers", and Rahim bought Kitchen items in several orders. Compare with `EXISTS` in Lesson 4.4.)

**A9.**
```sql
SELECT w.order_id, w.grams, b.band, b.fee
FROM  (SELECT oi.order_id, sum(oi.quantity * p.weight_grams) AS grams
       FROM   order_items oi
       JOIN   products p ON p.id = oi.product_id
       GROUP  BY oi.order_id) AS w
JOIN   shipping_bands b ON w.grams BETWEEN b.min_grams AND b.max_grams
ORDER  BY w.order_id;
```
For example: order 4 = 3 mugs × 400 g = 1200 g → band M (4.00). Order 11 = Table Lamp 1500 + Tray 900 = 2400 g → band L (6.50).
(Aggregating **before** joining the bands avoids any fan-out. That's the "aggregate first" fix from section 8.)

**A10.** The LEFT JOIN produces each customer's rows: matched orders, or one NULL-filled row if none match. **`WHERE` runs after the join** and removes every row where `o.status = 'paid'` isn't true. NULL-filled rows (no orders) and rows with other statuses are removed, so customers without a paid order disappear entirely. Putting the condition in **`ON`** changes *what counts as a match*. Customers with no paid orders simply get a NULL-filled row and are kept.
`WHERE` after a LEFT JOIN is exactly right for **the anti-join** (`WHERE o.id IS NULL`), and for conditions on the **left** table (`WHERE c.is_active`).

</details>

---

## Summary

- A join = all combinations of rows, filtered by `ON`. Outer joins **add back** unmatched rows with NULLs.
- **INNER** drops unmatched rows without warning. **LEFT** keeps every left row. **FULL** keeps both sides (for reconciliation). **CROSS** gives every combination.
- After a LEFT JOIN, use **`count(right.id)`**, not `count(*)`.
- **Anti-join:** `LEFT JOIN … WHERE right.pk IS NULL`, or `NOT EXISTS`.
- With LEFT JOIN, put **filters on the right table in `ON`**. In `WHERE` they turn it into an INNER JOIN.
- **Joining one-to-many repeats the "one" row.** Never sum its columns after the join. Two unrelated child joins **multiply** each other.
- Alias and qualify every column, prefer `ON`/`USING` over `NATURAL`, and remember that joins can use ranges, not just `=`.

**Next:** [Lesson 4.2: Self & Cross Joins](2_self_cross_join.md). You'll join a table to **itself**: the referral chain (who referred whom), customer pairs, a category tree, and generating product variants with `CROSS JOIN`.
