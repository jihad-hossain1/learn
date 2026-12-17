# Lesson 4.4: Subqueries

> **Level:** Intermediate · **Time:** about 75 minutes · **Needs:** Lessons 4.1 to 4.3

## What you'll learn

1. What a subquery is, and the **four places** it can go
2. **Scalar subqueries**: one value (and the "more than one row" error)
3. **`IN`** and the **`NOT IN` + NULL** trap, this time with a real ShopNest example
4. **`EXISTS` / `NOT EXISTS`**: "is there at least one?", without multiplying rows
5. **Correlated subqueries**: "products priced above **their own** category's average"
6. **Derived tables** (subqueries in `FROM`): aggregate first, then join
7. **`ANY` / `ALL`**, and the empty-set surprise
8. **`LATERAL`**: "the latest order per customer", "top 2 per category"
9. Subqueries in **`UPDATE`** and **`DELETE`**
10. How to choose between a subquery, a join and (soon) a CTE

> 🔄 **Reset first:** `./seeds/reset.sh`

---

## 1. The ShopNest problem

Questions from the business that need **one query's result inside another**:

| Question | Pattern |
|----------|---------|
| "Which products cost more than the **average** price?" | Scalar subquery |
| "Which products are expensive **for their category**?" | Correlated subquery |
| "Which customers have **ever** bought lighting?" | `EXISTS` |
| "Which customers have referred **nobody**?" | `NOT EXISTS` (not `NOT IN`!) |
| "Show each customer's **latest** order" | `LATERAL` |
| "Fix any order whose total doesn't match its items" | Correlated `UPDATE` |

---

## 2. What a subquery is

A **subquery** is a `SELECT` in brackets, used inside another statement. It can go in four places:

```sql
SELECT name,
       (SELECT avg(price) FROM products) AS avg_price          -- ① in SELECT: one value per row
FROM   (SELECT * FROM products WHERE is_published) AS p        -- ② in FROM: a temporary table
WHERE  price > (SELECT avg(price) FROM products)               -- ③ in WHERE: a value or a set
GROUP  BY name, price
HAVING count(*) > (SELECT 0);                                  -- ④ in HAVING
```

It can return:

| Shape | Name | Used with |
|-------|------|-----------|
| One row, one column | **Scalar** | `=`, `>`, arithmetic, `SELECT` list |
| Many rows, one column | **List** | `IN`, `NOT IN`, `ANY`, `ALL` |
| Rows or no rows (content irrelevant) | **Existence** | `EXISTS`, `NOT EXISTS` |
| Many rows, many columns | **Table** | `FROM`, `JOIN`, `LATERAL` |

---

## 3. Scalar subqueries: a single value

"Products priced above the store's average":

```sql
SELECT name, price
FROM   products
WHERE  price > (SELECT avg(price) FROM products)     -- 37.41
ORDER  BY price DESC;
```

```
         name         | price
----------------------+--------
 Rattan Pendant Light | 129.00
 Jute Rug             |  89.00
 Round Mirror         |  64.50
 Cast Iron Pan        |  59.00
 Wool Throw Blanket   |  49.00
 Steel Kettle         |  45.00
 Table Lamp           |  40.00
(7 rows)
```

You can't write `WHERE price > avg(price)`, because aggregates aren't allowed in `WHERE` (Lesson 2.6). The subquery calculates the average **first** and hands back one number.

### 3.1 More than one row is an error

```sql
SELECT name FROM products WHERE category_id = (SELECT id FROM categories);
-- ERROR:  more than one row returned by a subquery used as an expression
```

`=` needs **one** value. This usually means a missing `WHERE` in the subquery, or that you wanted `IN`.

### 3.2 Zero rows give NULL, without any error

```sql
SELECT (SELECT id FROM categories WHERE slug = 'nope') AS missing;     -- ∅

SELECT count(*) FROM products
WHERE  category_id = (SELECT id FROM categories WHERE slug = 'nope'); -- 0 (category_id = NULL is never true)
```

A typo in a slug **doesn't fail**: it quietly matches nothing. Keep that in mind when "the report is empty".

---

## 4. IN: is the value in the subquery's list?

"Customers who have bought something from **Lighting**":

```sql
SELECT full_name
FROM   customers
WHERE  id IN (SELECT o.customer_id
              FROM   orders o
              JOIN   order_items oi ON oi.order_id = o.id
              JOIN   products p     ON p.id = oi.product_id
              JOIN   categories cat ON cat.id = p.category_id
              WHERE  cat.slug = 'lighting')
ORDER  BY full_name;
-- Imran Hossain, Mitu Akter, Rahim Uddin, Tanvir Hasan
```

There's no `DISTINCT` and no duplicate rows. `IN` only asks "is this id in the list?", so a customer appears **once** however many lighting items they bought. Compare that with a plain join:

```sql
SELECT c.full_name
FROM   customers c
JOIN   orders o       ON o.customer_id = c.id
JOIN   order_items oi ON oi.order_id = o.id
JOIN   products p     ON p.id = oi.product_id
WHERE  p.category_id = 1                     -- Kitchen
ORDER  BY 1;
-- Karim Ahmed, Karim Ahmed, Mitu Akter, Nadia Islam, Rahim Uddin, Rahim Uddin, Sadia Rahman
--     ↑ duplicates: one row per matching order line (Lesson 4.1's fan-out)
```

> 🔑 When the question is "**which A have at least one B?**", filter A with `IN` or `EXISTS` instead of joining B. You avoid duplicates **and** the `DISTINCT` that would otherwise hide them.

### 4.1 ⚠️ The NOT IN trap, with real data

"Customers who have referred **nobody**." The natural way to write it:

```sql
SELECT full_name
FROM   customers
WHERE  id NOT IN (SELECT referred_by_id FROM customers);
-- (0 rows)   😱
```

Zero rows, but Karim, Sadia and others never referred anyone. Why?

`referred_by_id` is **NULL** for customers who weren't referred, so the subquery returns `{NULL, NULL, 1, 3, 7, 4, NULL, 3, …}`. As Lesson 2.4 showed, `x NOT IN (…, NULL, …)` can **never be true**, so every row is thrown away.

Two fixes:

```sql
-- Fix 1: remove the NULLs from the list
SELECT full_name FROM customers
WHERE  id NOT IN (SELECT referred_by_id FROM customers WHERE referred_by_id IS NOT NULL);

-- Fix 2 ✅: NOT EXISTS, which doesn't have this trap
SELECT c.full_name
FROM   customers c
WHERE  NOT EXISTS (SELECT 1 FROM customers x WHERE x.referred_by_id = c.id)
ORDER  BY c.id;
```

```
   full_name
---------------
 Karim Ahmed
 Tanvir Hasan
 Sadia Rahman
 Mitu Akter
 Imran Hossain
```

> ✅ **Rule:** `IN (subquery)` is fine. For the negative, **always use `NOT EXISTS`**. Even if the column is NOT NULL today, a later migration might change that, and every `NOT IN` query would silently start returning nothing.

---

## 5. EXISTS / NOT EXISTS

```sql
SELECT c.full_name
FROM   customers c
WHERE  EXISTS (
         SELECT 1
         FROM   orders o
         JOIN   order_items oi ON oi.order_id = o.id
         JOIN   products p     ON p.id = oi.product_id
         JOIN   categories cat ON cat.id = p.category_id
         WHERE  o.customer_id = c.id          -- ← links to the outer row
           AND  cat.slug = 'lighting')
ORDER  BY c.full_name;
-- Imran Hossain, Mitu Akter, Rahim Uddin, Tanvir Hasan
```

- `EXISTS (…)` is **true if the subquery returns at least one row**. The columns it returns are irrelevant, so `SELECT 1` is the convention.
- PostgreSQL **stops at the first match**. It doesn't count all of them.
- The subquery mentions `c.id` from the **outer** query, which makes it a **correlated** subquery (next section).

### Combining conditions: customers who bought from **both** Kitchen and Lighting

```sql
SELECT c.full_name
FROM   customers c
WHERE  EXISTS (SELECT 1 FROM orders o
               JOIN order_items oi ON oi.order_id = o.id
               JOIN products p     ON p.id = oi.product_id
               JOIN categories cat ON cat.id = p.category_id
               WHERE o.customer_id = c.id AND cat.slug = 'kitchen')
  AND  EXISTS (SELECT 1 FROM orders o
               JOIN order_items oi ON oi.order_id = o.id
               JOIN products p     ON p.id = oi.product_id
               JOIN categories cat ON cat.id = p.category_id
               WHERE o.customer_id = c.id AND cat.slug = 'lighting')
ORDER  BY 1;
-- Mitu Akter, Rahim Uddin
```

Each `EXISTS` is an independent yes/no check, which makes them easy to combine with `AND`, `OR` and `NOT`. (The repetition is annoying. Lesson 5.1's CTEs clean it up.)

---

## 6. Correlated subqueries: relative to each row

**The headline question:** "Which products are priced above the average **of their own category**?"

The overall average (37.41) isn't the right yardstick: a $45 kettle is expensive for Kitchen, but a $40 lamp is cheap for Lighting.

```sql
SELECT p.name, p.category_id, p.price
FROM   products p
WHERE  p.price > (SELECT avg(p2.price)
                  FROM   products p2
                  WHERE  p2.category_id = p.category_id)    -- ← the outer row's category
ORDER  BY p.category_id, p.price DESC;
```

```
         name         | category_id | price
----------------------+-------------+--------
 Cast Iron Pan        |           1 |  59.00     (Kitchen avg 26.50)
 Steel Kettle         |           1 |  45.00
 Jute Rug             |           2 |  89.00     (Home Decor avg 44.30)
 Round Mirror         |           2 |  64.50
 Rattan Pendant Light |           3 | 129.00     (Lighting avg 54.12)
 Wool Throw Blanket   |           4 |  49.00     (Textiles avg 25.50)
```

### How to read a correlated subquery

Think of it as running **once per outer row**:

```
for each product p:
    avg_for_its_category = SELECT avg(price) FROM products WHERE category_id = p.category_id
    keep p if p.price > avg_for_its_category
```

- Two aliases for the same table (`p` outside, `p2` inside), just like a self join (4.2).
- A **non-correlated** subquery (section 3) can run once. A **correlated** one depends on each outer row.

PostgreSQL often finds smarter plans, but the **mental model** above always gives the right answer. If a correlated subquery is slow on a big table, rewrite it as a **derived table** (next section) or a window function (5.3).

---

## 7. Derived tables: subqueries in FROM

A subquery in `FROM` acts like a temporary table for the rest of the query. The same question as above, written as **aggregate first, then join**:

```sql
SELECT p.name, c.name AS category, p.price, round(ca.avg_price, 2) AS category_avg
FROM   products p
JOIN  (SELECT category_id, avg(price) AS avg_price
       FROM   products
       GROUP  BY category_id) AS ca ON ca.category_id = p.category_id
JOIN   categories c ON c.id = p.category_id
WHERE  p.price > ca.avg_price
ORDER  BY c.name, p.price DESC;
```

```
         name         |  category  | price  | category_avg
----------------------+------------+--------+--------------
 Jute Rug             | Home Decor |  89.00 |        44.30
 Round Mirror         | Home Decor |  64.50 |        44.30
 Cast Iron Pan        | Kitchen    |  59.00 |        26.50
 Steel Kettle         | Kitchen    |  45.00 |        26.50
 Rattan Pendant Light | Lighting   | 129.00 |        54.12
 Wool Throw Blanket   | Textiles   |  49.00 |        25.50
```

Advantages over the correlated version:
- The category averages are calculated **once** (4 rows), then joined.
- You can **show** the average (`category_avg`), which a `WHERE` subquery can't do.

This is the "**aggregate first, then join**" fix for fan-out from Lessons 4.1 and 4.2.

> Give derived tables an alias (`AS ca`). PostgreSQL **16+** allows leaving it out, but older versions raise `subquery in FROM must have an alias`. Aliases also make queries readable.

### Nested aggregation: "customers who spend more than the average customer"

You can't write `avg(sum(…))` directly. Aggregate per customer in a derived table, then aggregate that:

```sql
SELECT s.full_name, s.spent
FROM  (SELECT c.full_name, sum(o.total_amount) AS spent
       FROM   customers c
       JOIN   orders o ON o.customer_id = c.id
       WHERE  o.status <> 'cancelled'
       GROUP  BY c.id) AS s
WHERE  s.spent > (SELECT avg(spent)
                  FROM  (SELECT sum(total_amount) AS spent
                         FROM   orders
                         WHERE  status <> 'cancelled'
                         GROUP  BY customer_id) AS per_customer)    -- 66.61
ORDER  BY s.spent DESC;
```

```
   full_name   | spent
---------------+--------
 Imran Hossain | 129.00
 Karim Ahmed   |  70.00
```

It works, but nesting gets hard to read quickly. **CTEs (Lesson 5.1) exist exactly for this**: naming each step.

---

## 8. ANY and ALL

```sql
-- More expensive than EVERY Kitchen product (> the maximum, 59.00)
SELECT name, price
FROM   products
WHERE  price > ALL (SELECT price FROM products WHERE category_id = 1)
ORDER  BY price DESC;
-- Rattan Pendant Light 129.00, Jute Rug 89.00, Round Mirror 64.50

-- Kitchen products more expensive than AT LEAST ONE Lighting product (> the minimum, 14.99)
SELECT name, price
FROM   products
WHERE  category_id = 1
  AND  price > ANY (SELECT price FROM products WHERE category_id = 3)
ORDER  BY price;
-- Bamboo Serving Tray 25.00, Steel Kettle 45.00, Cast Iron Pan 59.00
```

| Expression | Means | Same as |
|------------|-------|---------|
| `x = ANY (subquery)` | equals at least one | `x IN (subquery)` |
| `x > ANY (subquery)` | greater than at least one | `x > min(…)` |
| `x > ALL (subquery)` | greater than every one | `x > max(…)` |
| `x <> ALL (subquery)` | different from every one | `x NOT IN (…)` (same NULL trap!) |

### ⚠️ The empty-set surprise

```sql
SELECT count(*) FROM products
WHERE  price > ALL (SELECT price FROM products WHERE category_id = 5);   -- Garden: no products
-- 18   ← EVERY product is "more expensive than all Garden products"
```

"Greater than **all** of nothing" is **true** (logicians call this *vacuous truth*). If the subquery can be empty, `> (SELECT max(…))` is often what you really mean: `max` of nothing is NULL, so it matches **nothing**.

---

## 9. Scalar subqueries in SELECT

"Each customer with their order count and last order date":

```sql
SELECT c.full_name,
       (SELECT count(*)         FROM orders o WHERE o.customer_id = c.id) AS orders,
       (SELECT max(o.placed_at) FROM orders o WHERE o.customer_id = c.id) AS last_order
FROM   customers c
ORDER  BY c.id;
```

```
   full_name    | orders |       last_order
----------------+--------+------------------------
 Rahim Uddin    |      3 | 2026-12-04 11:15:00+00
 Karim Ahmed    |      2 | 2026-12-05 13:20:00+00
 ...
 Arif Chowdhury |      0 | ∅                          ← count(*) of no rows = 0 ✅
 ...
```

It's easy to read, and it can't fan out. Each subquery runs **per customer**, though, so with many columns or many rows, a single `LEFT JOIN … GROUP BY` (Lesson 4.1) or `LATERAL` (next) is usually faster.

---

## 10. LATERAL: a subquery that can see the row before it

A normal subquery in `FROM` **can't** refer to other tables in the same `FROM`:

```sql
SELECT *
FROM   categories cat
CROSS  JOIN (SELECT p.name FROM products p WHERE p.category_id = cat.id LIMIT 2) t;
-- ERROR:  invalid reference to FROM-clause entry for table "cat"
-- HINT:  To reference that table, you must mark this subquery with LATERAL.
```

`LATERAL` allows it. The subquery then runs **for each row** on its left, like a correlated subquery that can return **several rows and columns**.

### 10.1 Top 2 most expensive published products per category

```sql
SELECT cat.name AS category, t.name, t.price
FROM   categories cat
CROSS  JOIN LATERAL (
         SELECT p.name, p.price
         FROM   products p
         WHERE  p.category_id = cat.id AND p.is_published
         ORDER  BY p.price DESC, p.id
         LIMIT  2) AS t
ORDER  BY cat.name, t.price DESC;
```

```
  category  |         name         | price
------------+----------------------+--------
 Home Decor | Jute Rug             |  89.00
 Home Decor | Wall Clock           |  35.99
 Kitchen    | Steel Kettle         |  45.00
 Kitchen    | Bamboo Serving Tray  |  25.00
 Lighting   | Rattan Pendant Light | 129.00
 Lighting   | Table Lamp           |  40.00
 Textiles   | Wool Throw Blanket   |  49.00
 Textiles   | Cotton Cushion Cover |  11.00
```

"Top N per group" is one of the most common report requests. Lesson 2.5's `DISTINCT ON` only does **top 1**. `LATERAL … LIMIT n` does any N. (Window functions, Lesson 5.3, are the other main option.)

`CROSS JOIN LATERAL` drops categories whose subquery returns nothing (Garden). Use `LEFT JOIN LATERAL … ON true` to keep them.

### 10.2 Each customer's latest order, including customers with none

```sql
SELECT c.full_name, lo.id AS last_order_id, lo.status, lo.placed_at
FROM   customers c
LEFT   JOIN LATERAL (
         SELECT o.id, o.status, o.placed_at
         FROM   orders o
         WHERE  o.customer_id = c.id
         ORDER  BY o.placed_at DESC
         LIMIT  1) AS lo ON true
ORDER  BY c.id;
```

```
   full_name    | last_order_id |  status   |       placed_at
----------------+---------------+-----------+------------------------
 Rahim Uddin    |            10 | cancelled | 2026-12-04 11:15:00+00
 Karim Ahmed    |            12 | paid      | 2026-12-05 13:20:00+00
 Nadia Islam    |             7 | paid      | 2026-12-03 05:00:00+00
 Fatema Khatun  |             5 | shipped   | 2026-12-02 08:45:00+00
 Tanvir Hasan   |             6 | shipped   | 2026-12-02 14:10:00+00
 Sadia Rahman   |             9 | pending   | 2026-12-04 07:00:00+00
 Arif Chowdhury |             ∅ | ∅         | ∅
 Mitu Akter     |            11 | pending   | 2026-12-05 02:40:00+00
 Imran Hossain  |             8 | paid      | 2026-12-03 09:30:00+00
```

- `LEFT JOIN LATERAL … ON true`: the join condition is already inside the subquery (`WHERE o.customer_id = c.id`), so `ON true` just means "keep the left row even if the subquery returns nothing".
- With an index on `orders (customer_id, placed_at)`, each lookup is very fast (Lesson 9.2).

Compare: a scalar subquery in `SELECT` can return only **one column**, so the id, status and date would need **three** subqueries. `LATERAL` returns them all at once.

---

## 11. Subqueries in UPDATE and DELETE

### 11.1 Correlated UPDATE: repair order totals

Simulate a broken total, then fix **every** order whose total doesn't match its items:

```sql
BEGIN;
UPDATE orders SET total_amount = 0 WHERE id = 5;          -- break one

UPDATE orders o
SET    total_amount = (SELECT sum(oi.line_total) FROM order_items oi WHERE oi.order_id = o.id),
       updated_at   = now()
WHERE  o.total_amount IS DISTINCT FROM
       (SELECT sum(oi.line_total) FROM order_items oi WHERE oi.order_id = o.id)
RETURNING id, total_amount;
--  id | total_amount
--   5 |        35.99      ← only the broken order was touched
ROLLBACK;
```

- The `WHERE` makes sure only **wrong** rows are updated (no unnecessary writes, and `updated_at` stays honest).
- `IS DISTINCT FROM` handles NULL safely (Lesson 2.4), e.g. an order with no items, whose sum is NULL.

The same with `UPDATE … FROM` and a derived table (Lesson 2.3), which calculates all sums **once**:

```sql
BEGIN;
UPDATE orders SET total_amount = 0 WHERE id IN (5, 9);

UPDATE orders o
SET    total_amount = t.items_total
FROM  (SELECT order_id, sum(line_total) AS items_total
       FROM   order_items GROUP BY order_id) AS t
WHERE  t.order_id = o.id
  AND  o.total_amount <> t.items_total
RETURNING o.id, o.total_amount;
--  5 | 35.99
--  9 | 49.95
ROLLBACK;
```

### 11.2 DELETE with NOT EXISTS

"Remove unpublished products that have never been sold":

```sql
BEGIN;
DELETE FROM products p
WHERE  NOT p.is_published
  AND  NOT EXISTS (SELECT 1 FROM order_items oi WHERE oi.product_id = p.id)
RETURNING sku;
-- KIT-PAN-CI, DEC-MIR-RND, TEX-NAP-LIN
ROLLBACK;
```

The `NOT EXISTS` guard also avoids hitting `order_items_product_id_fkey` (RESTRICT), so the delete never fails halfway.

---

## 12. Subquery, join or CTE?

| You want… | Best tool |
|-----------|-----------|
| Filter A by "has / doesn't have a B" | `EXISTS` / `NOT EXISTS` |
| Filter by a list of values | `IN (subquery)`, never `NOT IN` |
| Columns from B in the output | `JOIN` |
| One number to compare with (an average, a max) | Scalar subquery |
| Compare each row with its **group's** figure | Derived table join, correlated subquery, or window function (5.3) |
| Top N / latest per group | `LATERAL` (or `DISTINCT ON` for N = 1, or window functions) |
| Several steps that build on each other | **CTE** (Lesson 5.1) |

> PostgreSQL's planner often rewrites subqueries into joins (and back) internally. **Write the version that states the question most clearly**, then check the plan with `EXPLAIN` (Lesson 10) only if it's slow.

---

## 13. Common mistakes

| ❌ Mistake | ✅ Fix |
|-----------|-------|
| `NOT IN (subquery)` | `NOT EXISTS` |
| `=` with a subquery that can return several rows | `IN`, or fix the subquery's `WHERE` |
| Assuming a scalar subquery fails when nothing matches | It returns **NULL**. Check for typos. |
| `JOIN` + `DISTINCT` to ask "has at least one" | `EXISTS` |
| Selecting columns inside `EXISTS` | `SELECT 1`. The columns are ignored. |
| Forgetting the correlation (`WHERE o.customer_id = c.id`) in `EXISTS` | Without it, `EXISTS` is true for **every** row if **any** row matches |
| `> ALL (subquery)` that may be empty | Remember vacuous truth, or use `> (SELECT max(…))` |
| Many scalar subqueries in `SELECT` over big tables | One `LEFT JOIN … GROUP BY`, or `LATERAL` |
| A subquery in `FROM` without an alias | Always alias it (required before PG 16) |
| Deeply nested subqueries | CTEs (Lesson 5.1) |

---

## 14. Exercises

Reset first (`./seeds/reset.sh`).

**Q1.** List products that are **cheaper** than the average product price, cheapest first. How many are there?

**Q2.** Using a **correlated** subquery, find products priced **below** their category's average. Then rewrite it with a **derived table** and show the category average next to each product.

**Q3.** "Customers who have referred nobody": write the `NOT IN` version and show it returns 0 rows. Explain why in one sentence, then write the correct `NOT EXISTS` version.

**Q4.** Find customers who have **never** bought anything from **Kitchen** (including customers who never ordered at all).

**Q5.** Which customers bought from **both** Kitchen **and** Lighting? Use two `EXISTS`.

**Q6.** For **every** customer, show their latest order's id, status and total, keeping customers with no orders. Use `LEFT JOIN LATERAL`.

**Q7.** Show the **cheapest 2 published products** per category with `LATERAL`, including **Garden** (with NULLs).

**Q8.** Which categories have an average price **above** the overall average product price? (Subquery in `HAVING`.)

**Q9.** In a transaction, set orders 2 and 7 to a wrong total, then write **one** `UPDATE` that repairs **only** the wrong orders and returns which ones it fixed. Roll back.

**Q10. (Thinking)** What does this query return, and why is it a bug?
```sql
SELECT c.full_name
FROM   customers c
WHERE  EXISTS (SELECT 1 FROM orders o WHERE o.status = 'cancelled');
```

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
SELECT name, price
FROM   products
WHERE  price < (SELECT avg(price) FROM products)
ORDER  BY price;
-- 11 products (18 total − the 7 above the average from section 3)
```

**A2.**
```sql
-- Correlated
SELECT p.name, p.category_id, p.price
FROM   products p
WHERE  p.price < (SELECT avg(p2.price) FROM products p2 WHERE p2.category_id = p.category_id)
ORDER  BY p.category_id, p.price;

-- Derived table
SELECT p.name, c.name AS category, p.price, round(ca.avg_price, 2) AS category_avg
FROM   products p
JOIN  (SELECT category_id, avg(price) AS avg_price FROM products GROUP BY category_id) ca
       ON ca.category_id = p.category_id
JOIN   categories c ON c.id = p.category_id
WHERE  p.price < ca.avg_price
ORDER  BY c.name, p.price;
-- 12 products (18 − the 6 above their category average)
```

**A3.**
```sql
SELECT full_name FROM customers
WHERE  id NOT IN (SELECT referred_by_id FROM customers);
-- 0 rows
```
`referred_by_id` contains NULLs, and `x NOT IN (…, NULL, …)` is never true, so every row is filtered out.
```sql
SELECT c.full_name
FROM   customers c
WHERE  NOT EXISTS (SELECT 1 FROM customers x WHERE x.referred_by_id = c.id)
ORDER  BY c.id;
-- Karim Ahmed, Tanvir Hasan, Sadia Rahman, Mitu Akter, Imran Hossain
```

**A4.**
```sql
SELECT c.full_name
FROM   customers c
WHERE  NOT EXISTS (
         SELECT 1
         FROM   orders o
         JOIN   order_items oi ON oi.order_id = o.id
         JOIN   products p     ON p.id = oi.product_id
         JOIN   categories cat ON cat.id = p.category_id
         WHERE  o.customer_id = c.id AND cat.slug = 'kitchen')
ORDER  BY c.full_name;
-- Arif Chowdhury, Fatema Khatun, Imran Hossain, Tanvir Hasan
```
(Arif never ordered. The other three only bought from other categories. `NOT EXISTS` covers both cases naturally.)

**A5.** The query from section 5 → **Mitu Akter, Rahim Uddin**.

**A6.**
```sql
SELECT c.full_name, lo.id, lo.status, lo.total_amount
FROM   customers c
LEFT   JOIN LATERAL (
         SELECT o.id, o.status, o.total_amount
         FROM   orders o
         WHERE  o.customer_id = c.id
         ORDER  BY o.placed_at DESC
         LIMIT  1) lo ON true
ORDER  BY c.id;
-- 9 rows; Arif has NULLs; Rahim's latest is order 10 (cancelled, 12.50)
```

**A7.**
```sql
SELECT cat.name AS category, t.name, t.price
FROM   categories cat
LEFT   JOIN LATERAL (
         SELECT p.name, p.price
         FROM   products p
         WHERE  p.category_id = cat.id AND p.is_published
         ORDER  BY p.price, p.id
         LIMIT  2) t ON true
ORDER  BY cat.name, t.price;
```
```
  category  |         name         | price
------------+----------------------+-------
 Garden     | ∅                    |     ∅
 Home Decor | Photo Frame          |  9.99
 Home Decor | Terracotta Vase      | 22.00
 Kitchen    | Glass Storage Jar    |  7.50
 Kitchen    | Wooden Spoon Set     |  9.99
 Lighting   | LED String Lights    | 14.99
 Lighting   | Desk Lamp            | 32.50
 Textiles   | Cotton Cushion Cover | 11.00
 Textiles   | Wool Throw Blanket   | 49.00
```

**A8.**
```sql
SELECT c.name, round(avg(p.price), 2) AS avg_price
FROM   categories c
JOIN   products p ON p.category_id = c.id
GROUP  BY c.id
HAVING avg(p.price) > (SELECT avg(price) FROM products)
ORDER  BY avg_price DESC;
--  Lighting   | 54.12
--  Home Decor | 44.30
```

**A9.**
```sql
BEGIN;
UPDATE orders SET total_amount = 999 WHERE id IN (2, 7);

UPDATE orders o
SET    total_amount = (SELECT sum(oi.line_total) FROM order_items oi WHERE oi.order_id = o.id),
       updated_at   = now()
WHERE  o.total_amount IS DISTINCT FROM
       (SELECT sum(oi.line_total) FROM order_items oi WHERE oi.order_id = o.id)
RETURNING id, total_amount;
--  2 | 25.00
--  7 | 22.00
ROLLBACK;
```

**A10.** It returns **all 9 customers**. The subquery has **no link to the outer row** (no `o.customer_id = c.id`), so it asks "does **any** cancelled order exist anywhere?" That's true (order 10), so `EXISTS` is true for every customer. The intended query, "customers with a cancelled order", needs the correlation:
```sql
WHERE EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.status = 'cancelled')
-- Rahim Uddin only
```

</details>

---

## Summary

- A **subquery** is a `SELECT` inside another statement, in `SELECT`, `FROM`, `WHERE` or `HAVING`.
- **Scalar** subqueries return one value: more rows is an error, **no rows is NULL** (silently).
- **`IN`** is fine. For the negative, **always `NOT EXISTS`**: `NOT IN` returns nothing if the list has a NULL (ShopNest's `referred_by_id` proved it).
- **`EXISTS`** answers "at least one?" without fan-out or `DISTINCT`. Don't forget the **correlation** to the outer row.
- **Correlated** subqueries are evaluated per outer row ("above **its** category's average"). **Derived tables** aggregate first, then join, and can show the figures.
- **`ANY` / `ALL`** compare against a set. `> ALL (empty)` is **true**.
- **`LATERAL`** = a per-row subquery returning many rows and columns: **top N per group**, **latest per parent** (`LEFT JOIN LATERAL … ON true`).
- Subqueries power **targeted `UPDATE`s** (repair only wrong rows) and **safe `DELETE`s**.

---

## 🏆 Level 1 complete!

You started with "what is a database?" and can now:

| Skill | Lessons |
|-------|---------|
| Run PostgreSQL, use `psql`, organize databases, schemas and roles | 1.1 to 1.4 |
| Choose types, write migrations, change data safely | 2.1 to 2.3 |
| Filter, sort, paginate and summarise data correctly (NULLs included) | 2.4 to 2.6 |
| Design keys, foreign keys, constraints and relationships, and normalize | 3.1 to 3.5 |
| Combine data with every kind of join, set operation and subquery | 4.1 to 4.4 |

**ShopNest so far:** 7 tables in 3NF, 5 migrations, 3 seed files, every rule enforced in the database, and a full set of reports you can build.

**Next: Level 2 (Intermediate).** [5_advanced_querying/1_cte_with_clause.md](../../level_2/5_advanced_querying/1_cte_with_clause.md). You'll turn this lesson's nested subqueries into **readable, named steps** with CTEs (`WITH`), then move on to recursive queries, window functions and serious date/time reporting.
