# Lesson 5.1: CTEs (the WITH Clause)

> **Level:** Intermediate · **Time:** about 70 minutes · **Needs:** Level 1 done (especially 4.4, Subqueries)

## What you'll learn

1. What a **CTE** (Common Table Expression) is, and why it makes SQL readable
2. Several CTEs in a row, each **building on the one before**
3. Rewriting nested subqueries as **named steps**
4. A real **multi-step report** (revenue share per category)
5. Scope, column lists, and CTEs used more than once
6. **Inlining vs `MATERIALIZED`**: what PostgreSQL does with a CTE
7. **Data-modifying CTEs**: archive and delete, and a **whole checkout in one statement**
8. The rules for data-modifying CTEs (and three traps, all tested)

> 🔄 **Reset first:** `./seeds/reset.sh`

---

## 1. The ShopNest problem

In Lesson 4.4 you wrote this to find customers spending above the average:

```sql
SELECT s.full_name, s.spent
FROM  (SELECT c.full_name, sum(o.total_amount) AS spent
       FROM   customers c JOIN orders o ON o.customer_id = c.id
       WHERE  o.status <> 'cancelled'
       GROUP  BY c.id) AS s
WHERE  s.spent > (SELECT avg(spent)
                  FROM  (SELECT sum(total_amount) AS spent
                         FROM   orders WHERE status <> 'cancelled'
                         GROUP  BY customer_id) AS per_customer)
ORDER  BY s.spent DESC;
```

It's correct, but you have to read it **inside out**, and "spend per customer" is calculated **twice**. A new teammate asks: "What does this do?" Two weeks later, so do you.

There's also a new request from engineering: **"Make checkout one atomic statement: create the order, its items, and reduce the stock."**

CTEs solve both.

---

## 2. What a CTE is

A CTE gives a name to a query, so the rest of the statement can use it like a table:

```sql
WITH name AS (
    SELECT …                 -- a step
)
SELECT … FROM name;          -- the main query uses it
```

The same report, written **top to bottom** as named steps:

```sql
WITH customer_spend AS (                         -- step 1: spend per customer
    SELECT c.id, c.full_name, sum(o.total_amount) AS spent
    FROM   customers c
    JOIN   orders o ON o.customer_id = c.id
    WHERE  o.status <> 'cancelled'
    GROUP  BY c.id
),
avg_spend AS (                                   -- step 2: average of step 1
    SELECT avg(spent) AS value FROM customer_spend
)
SELECT cs.full_name, cs.spent, round(a.value, 2) AS avg_spent   -- step 3: compare
FROM   customer_spend cs
CROSS  JOIN avg_spend a
WHERE  cs.spent > a.value
ORDER  BY cs.spent DESC;
```

```
   full_name   | spent  | avg_spent
---------------+--------+-----------
 Imran Hossain | 129.00 |     66.61
 Karim Ahmed   |  70.00 |     66.61
```

What improved:
- **It reads in order**: compute spend, compute the average, compare. Each step has a **name that says what it is**.
- `customer_spend` is defined **once** and used by both later steps.
- The average is now **in the output** (it was hidden inside a subquery before).
- You can **debug step by step**: run `WITH customer_spend AS (…) SELECT * FROM customer_spend;` alone.

Syntax rules:
- One `WITH`, several CTEs **separated by commas**: `WITH a AS (…), b AS (…), c AS (…)`.
- A CTE can use **any CTE defined before it** (`avg_spend` uses `customer_spend`).
- The main statement comes last, with **no comma** before it.

---

## 3. A real multi-step report

Management wants **revenue per category with each category's share of total revenue**, including categories with no sales:

```sql
WITH sales_lines AS (                 -- 1. every sold line, with its category
    SELECT p.category_id, oi.quantity, oi.line_total
    FROM   orders o
    JOIN   order_items oi ON oi.order_id = o.id
    JOIN   products p     ON p.id = oi.product_id
    WHERE  o.status <> 'cancelled'
),
by_category AS (                      -- 2. totals per category
    SELECT category_id, sum(quantity) AS units, sum(line_total) AS revenue
    FROM   sales_lines
    GROUP  BY category_id
),
grand_total AS (                      -- 3. one number: total revenue
    SELECT sum(revenue) AS revenue FROM by_category
)
SELECT c.name                                                  AS category,   -- 4. assemble
       coalesce(b.units, 0)                                    AS units,
       coalesce(b.revenue, 0)                                  AS revenue,
       round(100 * coalesce(b.revenue, 0) / g.revenue, 1)      AS pct_of_revenue
FROM   categories c
LEFT   JOIN by_category b ON b.category_id = c.id
CROSS  JOIN grand_total g
ORDER  BY revenue DESC, c.name;
```

```
  category  | units | revenue | pct_of_revenue
------------+-------+---------+----------------
 Lighting   |     7 |  268.96 |           50.5
 Kitchen    |    10 |  175.98 |           33.0
 Home Decor |     4 |   65.96 |           12.4
 Textiles   |     2 |   22.00 |            4.1
 Garden     |     0 |       0 |            0.0
```

Notice how the CTEs **separate concerns**:
- **Step 1** does the joins (and only there can a fan-out happen, Lesson 4.1).
- **Step 2** aggregates.
- **Step 4** joins the **already aggregated** results to `categories`, which is "aggregate first, then join" (Lesson 4.2), so nothing multiplies.

> 💡 **A good habit:** start every report as a chain of CTEs, `raw facts → cleaned → aggregated → final shape`. Each step can be checked on its own.

### 3.1 The report grid from Lesson 4.2, cleaned up

```sql
WITH days AS (
    SELECT d::date AS day
    FROM   generate_series(date '2026-12-01', date '2026-12-05', interval '1 day') AS d
),
sales AS (
    SELECT o.placed_at::date AS day, p.category_id, oi.line_total
    FROM   orders o
    JOIN   order_items oi ON oi.order_id = o.id
    JOIN   products p     ON p.id = oi.product_id
    WHERE  o.status <> 'cancelled'
),
grid AS (
    SELECT d.day, c.id AS category_id, c.name
    FROM   days d CROSS JOIN categories c
    WHERE  c.slug IN ('kitchen', 'lighting')
)
SELECT g.day, g.name AS category, coalesce(sum(s.line_total), 0) AS revenue
FROM   grid g
LEFT   JOIN sales s ON s.day = g.day AND s.category_id = g.category_id
GROUP  BY g.day, g.name
ORDER  BY g.day, g.name;
-- 10 rows, with the 0 for Kitchen on Dec 3 and Lighting on Dec 4 (same as 4.2)
```

Compare it with the nested version in Lesson 4.2: same logic, but every piece now has a name.

### 3.2 Replacing repeated EXISTS blocks

Lesson 4.4 needed two nearly identical `EXISTS` blocks for "bought from both Kitchen and Lighting". With a CTE, you define "which categories each customer bought from" **once**:

```sql
WITH customer_categories AS (
    SELECT DISTINCT o.customer_id, cat.slug
    FROM   orders o
    JOIN   order_items oi ON oi.order_id = o.id
    JOIN   products p     ON p.id = oi.product_id
    JOIN   categories cat ON cat.id = p.category_id
)
SELECT c.full_name
FROM   customers c
JOIN   customer_categories cc ON cc.customer_id = c.id
WHERE  cc.slug IN ('kitchen', 'lighting')
GROUP  BY c.id
HAVING count(*) = 2                    -- relational division (Lesson 3.4)
ORDER  BY 1;
-- Mitu Akter, Rahim Uddin
```

Changing the question to "Kitchen **and** Lighting **and** Textiles" is now a one-word change.

---

## 4. Details

### 4.1 Naming columns in the CTE header

```sql
WITH price_band (band, min_price, max_price) AS (
    VALUES ('budget', 0, 15), ('mid', 15, 50), ('premium', 50, 1000)
)
SELECT b.band, count(p.id) AS products
FROM   price_band b
LEFT   JOIN products p ON p.price >= b.min_price AND p.price < b.max_price
GROUP  BY b.band, b.min_price
ORDER  BY b.min_price;
```

```
  band   | products
---------+----------
 budget  |        6
 mid     |        8
 premium |        4
```

A column list is handy with `VALUES`, which has no column names of its own. It's a neat way to write a small **inline lookup table** without creating a real one.

### 4.2 Scope: one statement only

```sql
WITH x AS (SELECT 1 AS n) SELECT * FROM x;    -- ✅ 1
SELECT * FROM x;
-- ERROR:  relation "x" does not exist
```

A CTE exists **only for the statement it belongs to**. To reuse something across statements, you need a **view** (Lesson 7.3) or a **temporary table**.

| Tool | Lives for | Use it to |
|------|-----------|--------|
| CTE | One statement | Structure a single query |
| Temp table | The session | Reuse intermediate results across several statements, add indexes to them |
| View | Permanently (it's just a saved query) | Reuse a query everywhere, control access |
| Materialized view | Permanently (it stores the result) | Cache expensive results (Lesson 7.3) |

---

## 5. What PostgreSQL does with a CTE: inlining vs materializing

A CTE can be executed in two ways:

| Strategy | What happens |
|----------|--------------|
| **Inlined** | The CTE is merged into the main query, as if you'd written a subquery. The planner optimizes everything together. |
| **Materialized** | The CTE runs **once**, its result is stored temporarily, and the main query reads from that stored result. |

Since **PostgreSQL 12**, the default is:
- **Inlined** if the CTE is referenced **once** and has no side effects.
- **Materialized** if it's referenced **more than once**, is a data-modifying CTE, or is `RECURSIVE` (Lesson 5.2).

You can see the difference with `EXPLAIN` (Lesson 10 teaches how to read it):

```sql
EXPLAIN (COSTS OFF)
WITH pub AS (SELECT * FROM products WHERE is_published)
SELECT name FROM pub WHERE price > 100;
```

```
 Seq Scan on products
   Filter: (is_published AND (price > '100'::numeric))     ← inlined: both filters merged
```

```sql
EXPLAIN (COSTS OFF)
WITH pub AS MATERIALIZED (SELECT * FROM products WHERE is_published)
SELECT name FROM pub WHERE price > 100;
```

```
 CTE Scan on pub
   Filter: (price > '100'::numeric)                         ← applied AFTER…
   CTE pub
     ->  Seq Scan on products
           Filter: is_published                             ← …building the whole CTE
```

You can override the default:

```sql
WITH x AS MATERIALIZED     (…)   -- compute once and store (an "optimization fence")
WITH x AS NOT MATERIALIZED (…)   -- inline it even if it's referenced several times
```

| Use | When |
|-----|------|
| Default | Almost always |
| `MATERIALIZED` | An expensive CTE used several times, or to stop the planner pushing conditions into it when that makes the plan worse |
| `NOT MATERIALIZED` | A CTE used twice where each use filters a different small slice, so inlining lets each use an index |

> 📜 **History you'll see in older articles:** before PG 12, CTEs were **always** materialized, so people said "CTEs are an optimization fence, avoid them for performance". That's no longer true by default. Write CTEs for readability, and measure if something's slow.

A materialized CTE is also evaluated **once**, which matters for volatile functions:

```sql
WITH r AS (SELECT random() AS x)
SELECT (SELECT x FROM r) = (SELECT x FROM r) AS same;    -- true: r was computed once
```

---

## 6. Data-modifying CTEs

`INSERT`, `UPDATE` and `DELETE` can be CTEs too, using `RETURNING` (Lesson 2.3) to pass their rows to the next step.

### 6.1 Archive, then delete

"Move unpublished, never-sold products to an archive table":

```sql
BEGIN;
CREATE TEMP TABLE products_archive (LIKE products);

WITH removed AS (
    DELETE FROM products p
    WHERE  NOT p.is_published
      AND  NOT EXISTS (SELECT 1 FROM order_items oi WHERE oi.product_id = p.id)
    RETURNING *                                 -- the deleted rows
)
INSERT INTO products_archive
SELECT * FROM removed;

SELECT sku FROM products_archive;
-- KIT-PAN-CI, DEC-MIR-RND, TEX-NAP-LIN
ROLLBACK;
```

It's **one statement**, so the rows are either deleted *and* archived, or neither.

### 6.2 A whole checkout in one statement

The engineering request: create the order, its items, and reduce the stock **atomically**.

#### ❌ First attempt: the trap

```sql
BEGIN;
WITH new_order AS (
    INSERT INTO orders (customer_id, status, total_amount)
    SELECT id, 'pending', 0 FROM customers WHERE email = 'karim@mail.com'
    RETURNING id
),
cart (sku, qty) AS (
    VALUES ('KIT-MUG-350', 2), ('DEC-FRM-A4', 1)
),
items AS (
    INSERT INTO order_items (order_id, product_id, quantity, unit_price)
    SELECT n.id, p.id, c.qty, p.price
    FROM   new_order n CROSS JOIN cart c JOIN products p ON p.sku = c.sku
    RETURNING order_id, line_total
)
UPDATE orders o                                  -- set the total from the items…
SET    total_amount = (SELECT sum(line_total) FROM items)
FROM   new_order n
WHERE  o.id = n.id
RETURNING o.id, o.total_amount;
-- (0 rows)   😕

SELECT id, total_amount FROM orders WHERE id = 13;
--  13 |         0.00        ← the order exists, but its total was never set!
ROLLBACK;
```

Why? **All parts of the statement see the same snapshot of the data, taken before the statement started.** The final `UPDATE orders` looks for order 13 in that snapshot, and order 13 didn't exist then, so it updates **nothing**. The new row is only visible through `new_order`'s `RETURNING` output, not by reading the `orders` table again.

#### ✅ Second attempt: calculate first, insert once

Work out the prices and total **before** inserting, and pass everything forward through `RETURNING`:

```sql
BEGIN;
WITH cart (sku, qty) AS (                          -- 1. what's in the basket
    VALUES ('KIT-MUG-350', 2), ('DEC-FRM-A4', 1)
),
priced AS (                                        -- 2. look up the current prices
    SELECT p.id AS product_id, c.qty, p.price
    FROM   cart c
    JOIN   products p ON p.sku = c.sku
),
new_order AS (                                     -- 3. create the order WITH its total
    INSERT INTO orders (customer_id, status, total_amount)
    SELECT (SELECT id FROM customers WHERE email = 'karim@mail.com'),
           'pending',
           sum(qty * price)
    FROM   priced
    RETURNING id, total_amount
),
items AS (                                         -- 4. its lines, copying the prices
    INSERT INTO order_items (order_id, product_id, quantity, unit_price)
    SELECT n.id, pr.product_id, pr.qty, pr.price
    FROM   new_order n CROSS JOIN priced pr
    RETURNING order_id, product_id, quantity
),
stock AS (                                         -- 5. take the stock
    UPDATE products p
    SET    stock = p.stock - i.quantity,
           updated_at = now()
    FROM   items i
    WHERE  p.id = i.product_id
    RETURNING p.sku, p.stock
)
SELECT n.id AS order_id, n.total_amount,           -- 6. report back
       (SELECT count(*) FROM items) AS lines,
       (SELECT string_agg(sku || '=' || stock, ', ' ORDER BY sku) FROM stock) AS new_stock
FROM   new_order n;
```

```
 order_id | total_amount | lines |            new_stock
----------+--------------+-------+---------------------------------
       13 |        34.99 |     2 | DEC-FRM-A4=199, KIT-MUG-350=118
```

```sql
ROLLBACK;     -- keep the seed data clean
```

What this gives you:
- **One round trip** from the app, and **one atomic statement**.
- `unit_price` is copied at checkout (Lesson 3.4), and the total matches the items **by construction**.
- **Out of stock?** Try 6 Rattan Pendant Lights (stock 5):
  ```
  ERROR:  new row for relation "products" violates check constraint "products_stock_chk"
  ```
  The **whole statement** fails: no order, no items, no stock change. That's the CHECK safety net from Lesson 3.3.

> In a real app you'd also guard the stock (`WHERE p.stock >= i.quantity`) and check that every cart line was priced. Lesson 7.1 builds the production version, with transactions and proper error handling.

---

## 7. Rules for data-modifying CTEs

These come straight from the PostgreSQL documentation, and **each one was tested on ShopNest's data**.

### Rule 1: Every part sees the same snapshot

Parts of the statement **can't see each other's changes** by reading tables, only through `RETURNING`:

```sql
BEGIN;
WITH upd AS (
    UPDATE products SET price = price * 2 WHERE sku = 'KIT-MUG-350' RETURNING price
)
SELECT (SELECT price FROM products WHERE sku = 'KIT-MUG-350') AS seen_by_main,
       (SELECT price FROM upd)                                AS returned;
--  seen_by_main | returned
--         12.50 |    25.00       ← the main query still sees the OLD price
ROLLBACK;
```

That's exactly what broke the first checkout attempt.

### Rule 2: Data-modifying CTEs **always run**, even if nothing uses them

```sql
BEGIN;
WITH bump AS (
    UPDATE products SET stock = stock + 1 WHERE sku = 'KIT-MUG-350' RETURNING stock
)
SELECT 'done' AS msg;                -- never mentions bump

SELECT stock FROM products WHERE sku = 'KIT-MUG-350';   -- 121: the update happened anyway
ROLLBACK;
```

(A plain `SELECT` CTE that nobody references is simply skipped.) That's why the checkout's `stock` step runs even though it's only used for the report.

### Rule 3: Don't modify the same row twice in one statement

```sql
BEGIN;
WITH a AS (
    UPDATE products SET stock = stock - 1 WHERE sku = 'KIT-MUG-350' RETURNING stock
)
UPDATE products SET stock = stock - 1 WHERE sku = 'KIT-MUG-350' RETURNING stock;
--  119      ← only ONE decrement was applied (120 → 119), not two. No error.
ROLLBACK;
```

When two parts of one statement change the same row, **only one change takes effect, and which one isn't defined**. There's no error, just quietly wrong data. Design each statement so every row is changed **at most once**.

### Summary of the rules

| Rule | Consequence |
|------|-------------|
| One snapshot for all parts | Pass new rows forward with `RETURNING`. Don't re-read the table. |
| Modifying CTEs always execute | Even unreferenced ones, so don't leave "test" updates lying around |
| Order of execution isn't guaranteed | Don't rely on one step running "before" another, except through `RETURNING` dependencies |
| One change per row per statement | Otherwise results are unpredictable |

---

## 8. Common mistakes

| ❌ Mistake | ✅ Fix |
|-----------|-------|
| Deeply nested subqueries | Named CTE steps, top to bottom |
| A comma before the main `SELECT` | Commas only **between** CTEs |
| Trying to use a CTE in the next statement | CTEs live for one statement. Use a view or temp table. |
| Believing "CTEs are always slow fences" | PG 12+ inlines single-use CTEs. Measure. |
| Re-reading a table to see rows inserted by an earlier CTE | Use the earlier CTE's `RETURNING` output |
| Computing a total with a later `UPDATE` in the same statement | Calculate it **before** the insert |
| Two CTEs updating the same rows | One change per row per statement |
| Leaving a debugging `UPDATE` CTE in a query | It runs, even if nothing references it |
| Doing the joins again in a later step | Join once in an early CTE, then aggregate |

---

## 9. Exercises

Reset first (`./seeds/reset.sh`). Wrap every data-modifying exercise in `BEGIN … ROLLBACK`.

**Q1.** Rewrite Lesson 4.4's "products priced above their category's average" with CTEs: one CTE for category averages, then the final query showing product, category name, price, category average and **how much above average** (price − average).

**Q2.** Build a **customer report** with CTEs: per customer, the number of non-cancelled orders, units bought, total spent, and their **share of total revenue (%)**. Include customers with no orders (0s). Sort by spent.

**Q3.** With a `customer_categories` CTE, list customers who bought from **2 or more** categories, with the categories as a comma-separated list.

**Q4.** Extend the `price_band` example: per band, show the number of products **and** their average price, rounded to 2 decimals. Bands with no products should still appear.

**Q5.** Run `EXPLAIN (COSTS OFF)` on a CTE referenced **twice** (e.g. join `pub` to itself). Do you see `CTE Scan`? Add `NOT MATERIALIZED` and compare. Explain the difference in one sentence.

**Q6.** Write the one-statement checkout for **Nadia**: 1 × Table Lamp, 3 × LED String Lights. Report the order id, total, number of lines and new stock levels. Roll back.

**Q7.** In your own words: why did the first checkout attempt leave the order's total at 0.00? Which rule from section 7 explains it?

**Q8.** **Archive cancelled orders** in one statement: copy their items into `order_items_archive` and the orders into `orders_archive` (temp tables created with `LIKE`), and delete the orders (their items disappear through `ON DELETE CASCADE`). Afterwards show the counts of all four tables. Roll back.

**Q9. (Thinking)** A teammate writes:
```sql
WITH a AS (UPDATE products SET price = price + 1 WHERE category_id = 1 RETURNING id),
     b AS (UPDATE products SET price = price * 2 WHERE price < 20     RETURNING id)
SELECT count(*) FROM a;
```
List **two** problems with it, using the rules from section 7.

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
WITH category_avg AS (
    SELECT category_id, avg(price) AS avg_price
    FROM   products
    GROUP  BY category_id
)
SELECT p.name, c.name AS category, p.price,
       round(ca.avg_price, 2)           AS category_avg,
       round(p.price - ca.avg_price, 2) AS above_by
FROM   products p
JOIN   category_avg ca ON ca.category_id = p.category_id
JOIN   categories c    ON c.id = p.category_id
WHERE  p.price > ca.avg_price
ORDER  BY above_by DESC;
```
```
         name         |  category  | price  | category_avg | above_by
----------------------+------------+--------+--------------+----------
 Rattan Pendant Light | Lighting   | 129.00 |        54.12 |    74.88
 Jute Rug             | Home Decor |  89.00 |        44.30 |    44.70
 Cast Iron Pan        | Kitchen    |  59.00 |        26.50 |    32.50
 Wool Throw Blanket   | Textiles   |  49.00 |        25.50 |    23.50
 Round Mirror         | Home Decor |  64.50 |        44.30 |    20.20
 Steel Kettle         | Kitchen    |  45.00 |        26.50 |    18.50
```

**A2.**
```sql
WITH order_stats AS (
    SELECT o.customer_id,
           count(DISTINCT o.id) AS orders,
           sum(oi.quantity)     AS units,
           sum(oi.line_total)   AS spent          -- item-level sum: no fan-out problem
    FROM   orders o
    JOIN   order_items oi ON oi.order_id = o.id
    WHERE  o.status <> 'cancelled'
    GROUP  BY o.customer_id
),
total AS (SELECT sum(spent) AS revenue FROM order_stats)
SELECT c.full_name,
       coalesce(s.orders, 0) AS orders,
       coalesce(s.units, 0)  AS units,
       coalesce(s.spent, 0)  AS spent,
       round(100 * coalesce(s.spent, 0) / t.revenue, 1) AS pct
FROM   customers c
LEFT   JOIN order_stats s ON s.customer_id = c.id
CROSS  JOIN total t
ORDER  BY spent DESC, c.full_name;
```
```
   full_name    | orders | units | spent  | pct
----------------+--------+-------+--------+------
 Imran Hossain  |      1 |     1 | 129.00 | 24.2
 Karim Ahmed    |      2 |     2 |  70.00 | 13.1
 Mitu Akter     |      1 |     2 |  65.00 | 12.2
 Rahim Uddin    |      2 |     3 |  65.00 | 12.2
 Tanvir Hasan   |      1 |     4 |  59.96 | 11.3
 Nadia Islam    |      2 |     5 |  58.00 | 10.9
 Sadia Rahman   |      1 |     5 |  49.95 |  9.4
 Fatema Khatun  |      1 |     1 |  35.99 |  6.8
 Arif Chowdhury |      0 |     0 |      0 |  0.0
```
(`count(DISTINCT o.id)` because the join to items repeats each order once per line.)

**A3.**
```sql
WITH customer_categories AS (
    SELECT DISTINCT o.customer_id, cat.name
    FROM   orders o
    JOIN   order_items oi ON oi.order_id = o.id
    JOIN   products p     ON p.id = oi.product_id
    JOIN   categories cat ON cat.id = p.category_id
)
SELECT c.full_name, count(*) AS categories, string_agg(cc.name, ', ' ORDER BY cc.name) AS bought_from
FROM   customers c
JOIN   customer_categories cc ON cc.customer_id = c.id
GROUP  BY c.id
HAVING count(*) >= 2
ORDER  BY categories DESC, c.full_name;
```
```
  full_name   | categories |     bought_from
--------------+------------+---------------------
 Mitu Akter   |          2 | Kitchen, Lighting
 Nadia Islam  |          2 | Kitchen, Textiles
 Rahim Uddin  |          2 | Kitchen, Lighting
 Sadia Rahman |          2 | Home Decor, Kitchen
```

**A4.**
```sql
WITH price_band (band, min_price, max_price) AS (
    VALUES ('budget', 0, 15), ('mid', 15, 50), ('premium', 50, 1000)
)
SELECT b.band, count(p.id) AS products, round(avg(p.price), 2) AS avg_price
FROM   price_band b
LEFT   JOIN products p ON p.price >= b.min_price AND p.price < b.max_price
GROUP  BY b.band, b.min_price
ORDER  BY b.min_price;
```
```
  band   | products | avg_price
---------+----------+-----------
 budget  |        6 |     11.00
 mid     |        8 |     33.25
 premium |        4 |     85.38
```

**A5.** Referenced twice, the default plan shows `CTE pub` and `CTE Scan on pub a / pub b`: the CTE is **materialized once** and read twice. With `NOT MATERIALIZED`, those disappear and you see two scans of `products` directly. The CTE was inlined into both places, so each copy can be optimized separately, at the cost of computing it twice.

**A6.**
```sql
BEGIN;
WITH cart (sku, qty) AS (VALUES ('LGT-LMP-TBL', 1), ('LGT-STR-LED', 3)),
priced AS (
    SELECT p.id AS product_id, c.qty, p.price FROM cart c JOIN products p ON p.sku = c.sku),
new_order AS (
    INSERT INTO orders (customer_id, status, total_amount)
    SELECT (SELECT id FROM customers WHERE email = 'nadia@mail.com'), 'pending', sum(qty * price)
    FROM   priced
    RETURNING id, total_amount),
items AS (
    INSERT INTO order_items (order_id, product_id, quantity, unit_price)
    SELECT n.id, pr.product_id, pr.qty, pr.price FROM new_order n CROSS JOIN priced pr
    RETURNING order_id, product_id, quantity),
stock AS (
    UPDATE products p SET stock = p.stock - i.quantity, updated_at = now()
    FROM items i WHERE p.id = i.product_id
    RETURNING p.sku, p.stock)
SELECT n.id AS order_id, n.total_amount,
       (SELECT count(*) FROM items) AS lines,
       (SELECT string_agg(sku || '=' || stock, ', ' ORDER BY sku) FROM stock) AS new_stock
FROM   new_order n;
--  order_id | total_amount | lines |           new_stock
--        13 |        84.97 |     2 | LGT-LMP-TBL=21, LGT-STR-LED=72
ROLLBACK;
```
(40.00 + 3 × 14.99 = 84.97. If you ran other inserts earlier in the session, the id may be higher. Sequences don't roll back, Lesson 3.1.)

**A7.** The final `UPDATE orders` reads the `orders` table from the **snapshot taken when the statement began**, before `new_order` inserted the row. The new order is invisible to it, so it matched **0 rows** and the total stayed at its inserted value, 0.00. **Rule 1**: all parts see the same snapshot, and new rows are only visible through `RETURNING`.

**A8.**
```sql
BEGIN;
CREATE TEMP TABLE orders_archive      (LIKE orders);
CREATE TEMP TABLE order_items_archive (LIKE order_items);   -- LIKE copies line_total as a plain column

WITH archived_items AS (
    INSERT INTO order_items_archive
    SELECT oi.*
    FROM   order_items oi
    JOIN   orders o ON o.id = oi.order_id
    WHERE  o.status = 'cancelled'
    RETURNING order_id
),
removed AS (
    DELETE FROM orders WHERE status = 'cancelled' RETURNING *
)
INSERT INTO orders_archive SELECT * FROM removed;

SELECT (SELECT count(*) FROM orders_archive)      AS orders_archived,
       (SELECT count(*) FROM order_items_archive) AS items_archived,
       (SELECT count(*) FROM orders)              AS orders_left,
       (SELECT count(*) FROM order_items)         AS items_left;
--  1 | 1 | 11 | 13
ROLLBACK;
```
`archived_items` reads the items from the **original snapshot**, so it still sees order 10's line even though `removed` deletes the order (and the cascade deletes its items) in the same statement. That's Rule 1 working **for** you. (`archived_items` isn't referenced by the main query, but Rule 2 says it runs anyway.)

**A9.**
1. **Rule 3, the same row modified twice:** Kitchen products priced under 20 (Ceramic Mug, Spoon Set, Glass Jar) match **both** CTEs. Only one of the two changes will take effect, and which one isn't defined.
2. **Rule 1 + Rule 2:** `b` runs even though it's never referenced (Rule 2). Its condition `price < 20` is checked against the **original** prices, not prices after `a`'s `+ 1` (Rule 1). If the intent was "add 1, then double what's still cheap", it doesn't do that.
(Also: there's no `updated_at`, and a "price change" like this should be reviewed in a transaction with `RETURNING` before committing.)

</details>

---

## Summary

- A **CTE** (`WITH name AS (…)`) names a query step. Chain several with commas, and later steps can use earlier ones.
- CTEs make complex SQL read **top to bottom**: **raw facts → aggregate → join small results → final shape**.
- A CTE lives for **one statement**. For reuse, use views or temp tables.
- Since **PG 12**, single-use CTEs are **inlined** (optimized with the main query), and multi-use or data-modifying ones are **materialized**. Override with `MATERIALIZED` / `NOT MATERIALIZED`.
- **Data-modifying CTEs** (`INSERT/UPDATE/DELETE … RETURNING`) make multi-step changes **atomic**: archive and delete, one-statement checkout.
- Their rules: **one snapshot** for all parts (pass rows on via `RETURNING`), modifying CTEs **always run**, and **never change the same row twice**.

**Next:** [Lesson 5.2: Recursive CTEs](2_recursive_cte.md). `WITH RECURSIVE` follows relationships to **any depth**: the full category tree (no more 4-level limit), complete referral chains, and generating sequences.
