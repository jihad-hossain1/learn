# Lesson 5.3: Window Functions

> **Level:** Intermediate → Advanced · **Time:** about 90 minutes · **Needs:** Lessons 2.6 (aggregates), 5.1 (CTEs)

## What you'll learn

1. What a window function is: an aggregate **that doesn't collapse rows**
2. `OVER ()`, **`PARTITION BY`**, **`ORDER BY`**
3. Ranking: `ROW_NUMBER`, `RANK`, `DENSE_RANK`, `NTILE`, and **top N per group**
4. **`LAG` / `LEAD`**: compare a row with the previous or next one
5. **Running totals** and **moving averages**
6. **Frames**: `ROWS` vs `RANGE`, and the **`last_value` trap**
7. Window functions **after `GROUP BY`**: shares of a total, ranking groups
8. Where window functions fit in the query order, and how to filter on them

> 🔄 **Reset first:** `./seeds/reset.sh`

---

## 1. The ShopNest problem

Management's new dashboard needs:

| Widget | Needs |
|--------|-------|
| "Top 2 products in each category" | Ranking **within groups** |
| "Price vs category average" for every product | A group figure **on every row** |
| "Days between a customer's orders" | Compare each order with the **previous** one |
| "Revenue so far this month" | A **running total** |
| "Day-over-day change" and "3-day moving average" | Previous rows, and a sliding window |
| "Each category's share of revenue, ranked" | Totals **after** grouping |

`GROUP BY` can't do these, because it **collapses** rows. Self joins and correlated subqueries can, but they're slow and hard to read. **Window functions** are built for exactly this.

---

## 2. Aggregate vs window

```sql
-- GROUP BY: one row PER GROUP
SELECT category_id, avg(price) FROM products GROUP BY category_id;
-- 4 rows

-- Window: the same average, but on EVERY row
SELECT category_id, name, avg(price) OVER (PARTITION BY category_id) FROM products;
-- 18 rows
```

```
GROUP BY (collapses)                      WINDOW (keeps every row)
┌──────────┬───────┐                      ┌──────────┬──────────────┬────────────┐
│ category │  avg  │                      │ category │ name         │ cat avg    │
├──────────┼───────┤                      ├──────────┼──────────────┼────────────┤
│ 1        │ 26.50 │                      │ 1        │ Cast Iron Pan│ 26.50      │
│ 3        │ 54.12 │                      │ 1        │ Steel Kettle │ 26.50      │
└──────────┴───────┘                      │ 1        │ …            │ 26.50      │
                                          │ 3        │ Table Lamp   │ 54.12      │
                                          │ …        │ …            │ …          │
                                          └──────────┴──────────────┴────────────┘
```

The syntax: **any aggregate** (`sum`, `avg`, `count`, `min`, `max`, …) or a **window-only function** (`row_number`, `rank`, `lag`, …) followed by **`OVER (…)`**:

```sql
function(args) OVER (
    PARTITION BY …      -- split rows into groups ("windows")      (optional)
    ORDER BY …          -- order rows inside each window          (optional)
    frame               -- which rows around the current one      (optional, section 7)
)
```

---

## 3. `OVER ()` and `PARTITION BY`: group figures on every row

"Every Kitchen and Lighting product, compared with the average of the rows shown and with its category's average":

```sql
SELECT name, category_id, price,
       round(avg(price) OVER (), 2)                              AS avg_shown,
       round(avg(price) OVER (PARTITION BY category_id), 2)      AS category_avg,
       round(price - avg(price) OVER (PARTITION BY category_id), 2) AS vs_category
FROM   products
WHERE  category_id IN (1, 3)
ORDER  BY category_id, price DESC;
```

```
         name         | category_id | price  | avg_shown | category_avg | vs_category
----------------------+-------------+--------+-----------+--------------+-------------
 Cast Iron Pan        |           1 |  59.00 |     37.55 |        26.50 |       32.50
 Steel Kettle         |           1 |  45.00 |     37.55 |        26.50 |       18.50
 Bamboo Serving Tray  |           1 |  25.00 |     37.55 |        26.50 |       -1.50
 Ceramic Mug          |           1 |  12.50 |     37.55 |        26.50 |      -14.00
 Wooden Spoon Set     |           1 |   9.99 |     37.55 |        26.50 |      -16.51
 Glass Storage Jar    |           1 |   7.50 |     37.55 |        26.50 |      -19.00
 Rattan Pendant Light |           3 | 129.00 |     37.55 |        54.12 |       74.88
 Table Lamp           |           3 |  40.00 |     37.55 |        54.12 |      -14.12
 Desk Lamp            |           3 |  32.50 |     37.55 |        54.12 |      -21.62
 LED String Lights    |           3 |  14.99 |     37.55 |        54.12 |      -39.13
```

Two things to notice:
- **`OVER ()`** = one window containing **all rows of the result**. **`PARTITION BY category_id`** = one window per category.
- `avg_shown` is **37.55**, not the store average of **37.41**. Window functions run **after `WHERE`**, so they only see the 10 rows that passed the filter. If you need the whole-store figure while filtering, calculate it separately (a subquery or CTE) or filter afterwards.

Compare with Lesson 4.4: "price vs its category's average" needed a **correlated subquery** or a **derived-table join**. With a window function it's one expression, and you can show the average too.

---

## 4. Ranking

### 4.1 ROW_NUMBER, RANK, DENSE_RANK

They differ only in how they treat **ties**. The two 9.99 products show it:

```sql
SELECT name, price,
       row_number() OVER w AS row_number,
       rank()       OVER w AS rank,
       dense_rank() OVER w AS dense_rank
FROM   products
WINDOW w AS (ORDER BY price)          -- a named window, reused 3 times (section 9)
ORDER  BY price, id
LIMIT  6;
```

```
         name         | price | row_number | rank | dense_rank
----------------------+-------+------------+------+------------
 Glass Storage Jar    |  7.50 |          1 |    1 |          1
 Wooden Spoon Set     |  9.99 |          3 |    2 |          2
 Photo Frame          |  9.99 |          2 |    2 |          2
 Cotton Cushion Cover | 11.00 |          4 |    4 |          3
 Ceramic Mug          | 12.50 |          5 |    5 |          4
 LED String Lights    | 14.99 |          6 |    6 |          5
```

| Function | Ties get | After a tie | Use for |
|----------|----------|-------------|---------|
| `row_number()` | **Different** numbers, in an **arbitrary** order | Continues 1, 2, 3… | Picking exactly N rows, numbering, de-duplicating |
| `rank()` | The **same** number | **Skips** (1, 2, 2, **4**) | Competition rankings ("joint 2nd") |
| `dense_rank()` | The **same** number | **No gap** (1, 2, 2, **3**) | "Price levels", "top 3 distinct values" |

⚠️ Look at `row_number`: the Wooden Spoon Set (id 4) got **3** and the Photo Frame (id 9) got **2**. Among tied rows, `row_number` order is **arbitrary**. It's the tie problem from Lesson 2.5 again. **Add a tie-breaker** to the window's `ORDER BY` (`ORDER BY price, id`) whenever you use `row_number` for anything that matters.

### 4.2 Top N per group

"The 2 most expensive published products in each category":

```sql
WITH ranked AS (
    SELECT c.name AS category, p.name, p.price,
           row_number() OVER (PARTITION BY p.category_id
                              ORDER BY p.price DESC, p.id) AS rn
    FROM   products p
    JOIN   categories c ON c.id = p.category_id
    WHERE  p.is_published
)
SELECT category, name, price, rn
FROM   ranked
WHERE  rn <= 2
ORDER  BY category, rn;
```

```
  category  |         name         | price  | rn
------------+----------------------+--------+----
 Home Decor | Jute Rug             |  89.00 |  1
 Home Decor | Wall Clock           |  35.99 |  2
 Kitchen    | Steel Kettle         |  45.00 |  1
 Kitchen    | Bamboo Serving Tray  |  25.00 |  2
 Lighting   | Rattan Pendant Light | 129.00 |  1
 Lighting   | Table Lamp           |  40.00 |  2
 Textiles   | Wool Throw Blanket   |  49.00 |  1
 Textiles   | Cotton Cushion Cover |  11.00 |  2
```

It's the same result as Lesson 4.4's `LATERAL`. Use `rank()` instead of `row_number()` if tied products should **all** be included ("top 2 **prices**").

### 4.3 Why you can't filter in WHERE

```sql
SELECT name FROM products WHERE row_number() OVER (ORDER BY price) <= 3;
-- ERROR:  window functions are not allowed in WHERE

SELECT name, row_number() OVER (ORDER BY price) AS rn FROM products WHERE rn <= 3;
-- ERROR:  column "rn" does not exist
```

Window functions are calculated **after** `WHERE`, `GROUP BY` and `HAVING`:

```
FROM → WHERE → GROUP BY → HAVING → WINDOW functions → SELECT → DISTINCT → ORDER BY → LIMIT
```

So you **wrap the query** (in a CTE or subquery) and filter in the outer query, as in 4.2. (Some databases have a `QUALIFY` clause for this. PostgreSQL doesn't.)

### 4.4 NTILE: buckets

```sql
SELECT name, price, ntile(4) OVER (ORDER BY price) AS quartile
FROM   products
ORDER  BY price, id;
-- 18 products → quartiles of 5, 5, 4, 4:
-- quartile 1: Glass Storage Jar … Ceramic Mug     (7.50 – 12.50)
-- quartile 4: Cast Iron Pan … Rattan Pendant Light (59.00 – 129.00)
```

It's useful for "budget / mid / premium" tiers and customer segments ("top 25% of spenders").

---

## 5. LAG and LEAD: the previous and next row

"For each customer's orders: when was the previous one, how long ago, and what came next?"

```sql
SELECT c.full_name, o.id, o.placed_at,
       lag(o.placed_at)               OVER w AS previous_order_at,
       o.placed_at - lag(o.placed_at) OVER w AS gap,
       lead(o.id)                     OVER w AS next_order_id,
       row_number()                   OVER w AS order_number
FROM   orders o
JOIN   customers c ON c.id = o.customer_id
WHERE  c.full_name IN ('Rahim Uddin', 'Karim Ahmed', 'Nadia Islam')
WINDOW w AS (PARTITION BY o.customer_id ORDER BY o.placed_at)
ORDER  BY c.full_name, o.placed_at;
```

```
  full_name  | id |       placed_at        |   previous_order_at    |       gap       | next_order_id | order_number
-------------+----+------------------------+------------------------+-----------------+---------------+--------------
 Karim Ahmed |  2 | 2026-12-01 06:30:00+00 | ∅                      | ∅               |            12 |            1
 Karim Ahmed | 12 | 2026-12-05 13:20:00+00 | 2026-12-01 06:30:00+00 | 4 days 06:50:00 |             ∅ |            2
 Nadia Islam |  4 | 2026-12-02 03:20:00+00 | ∅                      | ∅               |             7 |            1
 Nadia Islam |  7 | 2026-12-03 05:00:00+00 | 2026-12-02 03:20:00+00 | 1 day 01:40:00  |             ∅ |            2
 Rahim Uddin |  1 | 2026-12-01 04:15:00+00 | ∅                      | ∅               |             3 |            1
 Rahim Uddin |  3 | 2026-12-01 10:05:00+00 | 2026-12-01 04:15:00+00 | 05:50:00        |            10 |            2
 Rahim Uddin | 10 | 2026-12-04 11:15:00+00 | 2026-12-01 10:05:00+00 | 3 days 01:10:00 |             ∅ |            3
```

- `lag(x)` = x from the **previous** row in the window. `lead(x)` = from the **next** row.
- The first row has no previous one, so `lag` returns NULL. You can give a default: `lag(x, 1, 0)`. The second argument is how many rows back, `lag(x, 2)` = two rows back.
- `PARTITION BY customer_id` makes sure Karim's first order isn't compared with Nadia's last one.

Lesson 4.2 did "reorders within 3 days" with a self join and range conditions, and noted that "previous order" was awkward. With `lag` it's one line.

---

## 6. Running totals and moving averages

### 6.1 A running total

```sql
SELECT id, placed_at, total_amount,
       sum(total_amount) OVER (ORDER BY placed_at) AS running_revenue,
       count(*)          OVER (ORDER BY placed_at) AS orders_so_far
FROM   orders
WHERE  status <> 'cancelled'
ORDER  BY placed_at;
```

```
 id |       placed_at        | total_amount | running_revenue | orders_so_far
----+------------------------+--------------+-----------------+---------------
  1 | 2026-12-01 04:15:00+00 |        25.00 |           25.00 |             1
  2 | 2026-12-01 06:30:00+00 |        25.00 |           50.00 |             2
  3 | 2026-12-01 10:05:00+00 |        40.00 |           90.00 |             3
  4 | 2026-12-02 03:20:00+00 |        36.00 |          126.00 |             4
  ...
 11 | 2026-12-05 02:40:00+00 |        65.00 |          487.90 |            10
 12 | 2026-12-05 13:20:00+00 |        45.00 |          532.90 |            11
```

**Adding `ORDER BY` inside `OVER` turns an aggregate into a running aggregate**: "everything from the start up to this row". With `PARTITION BY` it restarts for each group, e.g. **lifetime spend per customer**:

```sql
SELECT c.full_name, o.id, o.total_amount,
       sum(o.total_amount) OVER (PARTITION BY o.customer_id ORDER BY o.placed_at) AS lifetime_spend
FROM   orders o JOIN customers c ON c.id = o.customer_id
WHERE  o.status <> 'cancelled' AND c.full_name IN ('Rahim Uddin', 'Karim Ahmed', 'Nadia Islam')
ORDER  BY c.full_name, o.placed_at;
--  Karim Ahmed |  2 | 25.00 |  25.00
--  Karim Ahmed | 12 | 45.00 |  70.00
--  Nadia Islam |  4 | 36.00 |  36.00
--  Nadia Islam |  7 | 22.00 |  58.00
--  Rahim Uddin |  1 | 25.00 |  25.00
--  Rahim Uddin |  3 | 40.00 |  65.00
```

### 6.2 The daily dashboard: change, % change, moving average, cumulative total

```sql
WITH daily AS (
    SELECT placed_at::date AS day, count(*) AS orders, sum(total_amount) AS revenue
    FROM   orders
    WHERE  status <> 'cancelled'
    GROUP  BY 1
)
SELECT day, orders, revenue,
       lag(revenue) OVER (ORDER BY day)                         AS prev_day,
       revenue - lag(revenue) OVER (ORDER BY day)               AS change,
       round(100.0 * (revenue - lag(revenue) OVER (ORDER BY day))
                   / lag(revenue) OVER (ORDER BY day), 1)       AS pct_change,
       round(avg(revenue) OVER (ORDER BY day
                                ROWS BETWEEN 2 PRECEDING AND CURRENT ROW), 2) AS moving_avg_3d,
       sum(revenue) OVER (ORDER BY day)                         AS cumulative
FROM   daily
ORDER  BY day;
```

```
    day     | orders | revenue | prev_day | change  | pct_change | moving_avg_3d | cumulative
------------+--------+---------+----------+---------+------------+---------------+------------
 2026-12-01 |      3 |   90.00 |        ∅ |       ∅ |          ∅ |         90.00 |      90.00
 2026-12-02 |      3 |  131.95 |    90.00 |   41.95 |       46.6 |        110.98 |     221.95
 2026-12-03 |      2 |  151.00 |   131.95 |   19.05 |       14.4 |        124.32 |     372.95
 2026-12-04 |      1 |   49.95 |   151.00 | -101.05 |      -66.9 |        110.97 |     422.90
 2026-12-05 |      2 |  110.00 |    49.95 |   60.05 |      120.2 |        103.65 |     532.90
```

The **moving average** smooths out the Dec 4 dip: daily revenue swings from −66.9% to +120.2%, while the 3-day average stays around 104 to 124. The same pattern gives **month-over-month growth**: group by `date_trunc('month', …)` instead of by day (Lesson 5.5).

> ⚠️ `lag` means "the previous **row**", not "the previous **day**". If a day has no orders, it has no row, so "previous" silently becomes two days back. For calendar-correct comparisons, build a **date grid** first (Lessons 4.2 and 5.1), then apply `lag`.

---

## 7. Frames: which rows around the current one

A **frame** decides which rows of the window an aggregate uses **for the current row**:

```sql
ROWS  BETWEEN 2 PRECEDING AND CURRENT ROW          -- this row and the 2 before it
ROWS  BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW  -- from the start to here (running total)
ROWS  BETWEEN UNBOUNDED PRECEDING AND UNBOUNDED FOLLOWING   -- the whole window
RANGE BETWEEN interval '7 days' PRECEDING AND CURRENT ROW   -- by VALUE: the last 7 days
```

### 7.1 The default frame, and why ties matter

With `ORDER BY` in `OVER` and no explicit frame, the default is:

```
RANGE BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW
```

**`RANGE`** includes the current row's **peers**: every row with the **same** `ORDER BY` value. **`ROWS`** counts physical rows only. With the two 9.99 products:

```sql
SELECT name, price,
       sum(price) OVER (ORDER BY price)                          AS range_default,
       sum(price) OVER (ORDER BY price ROWS UNBOUNDED PRECEDING) AS rows_frame,
       sum(price) OVER (ORDER BY price, id)                      AS with_tiebreak
FROM   products
ORDER  BY price, id
LIMIT  4;
```

```
         name         | price | range_default | rows_frame | with_tiebreak
----------------------+-------+---------------+------------+---------------
 Glass Storage Jar    |  7.50 |          7.50 |       7.50 |          7.50
 Wooden Spoon Set     |  9.99 |         27.48 |      17.49 |         17.49
 Photo Frame          |  9.99 |         27.48 |      27.48 |         27.48
 Cotton Cushion Cover | 11.00 |         38.48 |      38.48 |         38.48
```

With the default `RANGE`, both 9.99 rows show **27.48**: the running total **jumps** past both tied rows at once. It's correct by definition, but surprising in a "running total" column.

> ✅ **For running totals, make the order unique** (`ORDER BY placed_at, id`) or use `ROWS`. Then every row adds exactly one row's value.

### 7.2 ⚠️ The `last_value` trap

"Cheapest and most expensive product in each category":

```sql
SELECT name, price,
       last_value(name) OVER (PARTITION BY category_id ORDER BY price) AS last_value_default
FROM   products
WHERE  category_id = 3
ORDER  BY price;
```

```
         name         | price  |  last_value_default
----------------------+--------+----------------------
 LED String Lights    |  14.99 | LED String Lights       ← "most expensive" = itself?!
 Desk Lamp            |  32.50 | Desk Lamp
 Table Lamp           |  40.00 | Table Lamp
 Rattan Pendant Light | 129.00 | Rattan Pendant Light
```

The default frame ends at the **current row**, so the "last value" of the frame is always the current row itself. `first_value` works by luck, because the frame always starts at the beginning. Fix it by making the frame cover the **whole window**:

```sql
SELECT DISTINCT category_id,
       first_value(name) OVER w AS cheapest,
       last_value(name)  OVER w AS priciest
FROM   products
WINDOW w AS (PARTITION BY category_id
             ORDER BY price, id
             ROWS BETWEEN UNBOUNDED PRECEDING AND UNBOUNDED FOLLOWING)
ORDER  BY category_id;
```

```
 category_id |       cheapest       |       priciest
-------------+----------------------+----------------------
           1 | Glass Storage Jar    | Cast Iron Pan
           2 | Photo Frame          | Jute Rug
           3 | LED String Lights    | Rattan Pendant Light
           4 | Cotton Cushion Cover | Wool Throw Blanket
```

(The simpler alternative is `first_value(name) OVER (PARTITION BY category_id ORDER BY price DESC)`: reverse the order and use `first_value`.)

---

## 8. Window functions after GROUP BY

Window functions run **after** grouping, so they can work on the **grouped** results, including aggregates of aggregates:

```sql
SELECT c.name,
       sum(oi.line_total)                                                AS revenue,
       round(100 * sum(oi.line_total) / sum(sum(oi.line_total)) OVER (), 1) AS pct,
       rank() OVER (ORDER BY sum(oi.line_total) DESC)                    AS rnk
FROM   order_items oi
JOIN   orders o     ON o.id = oi.order_id
JOIN   products p   ON p.id = oi.product_id
JOIN   categories c ON c.id = p.category_id
WHERE  o.status <> 'cancelled'
GROUP  BY c.id
ORDER  BY rnk;
```

```
    name    | revenue | pct  | rnk
------------+---------+------+-----
 Lighting   |  268.96 | 50.5 |   1
 Kitchen    |  175.98 | 33.0 |   2
 Home Decor |   65.96 | 12.4 |   3
 Textiles   |   22.00 |  4.1 |   4
```

Read `sum(sum(oi.line_total)) OVER ()` from the inside out:
- the inner `sum(oi.line_total)` is the **GROUP BY** aggregate, one value per category;
- the outer `sum(…) OVER ()` is a **window** over those 4 results, the grand total.

Lesson 5.1 needed a separate `grand_total` CTE for this. Here it's one expression.

### Share within a group

"How much of each order does each line make up?"

```sql
SELECT oi.order_id, p.name, oi.line_total,
       round(100 * oi.line_total / sum(oi.line_total) OVER (PARTITION BY oi.order_id), 1) AS pct_of_order
FROM   order_items oi
JOIN   products p ON p.id = oi.product_id
WHERE  oi.order_id IN (9, 11)
ORDER  BY oi.order_id, oi.line_total DESC;
```

```
 order_id |        name         | line_total | pct_of_order
----------+---------------------+------------+--------------
        9 | Photo Frame         |      29.97 |         60.0
        9 | Wooden Spoon Set    |      19.98 |         40.0
       11 | Table Lamp          |      40.00 |         61.5
       11 | Bamboo Serving Tray |      25.00 |         38.5
```

---

## 9. Named windows, and a few useful functions

When several columns use the same window, name it once:

```sql
SELECT …, lag(x) OVER w, lead(x) OVER w, row_number() OVER w
FROM   …
WINDOW w AS (PARTITION BY customer_id ORDER BY placed_at);
```

| Function | Returns |
|----------|---------|
| `row_number()`, `rank()`, `dense_rank()` | Position (section 4) |
| `ntile(n)` | A bucket number from 1 to n |
| `percent_rank()`, `cume_dist()` | Relative position from 0 to 1 ("cheaper than 80% of products") |
| `lag(x, n, default)`, `lead(…)` | The value n rows before or after |
| `first_value(x)`, `last_value(x)`, `nth_value(x, n)` | A value from a position in the frame (mind the frame!) |
| Any aggregate + `OVER` | `sum`, `avg`, `count`, `min`, `max`, `string_agg`, … over the window |

Aggregate window functions also accept `FILTER`: `count(*) FILTER (WHERE status = 'paid') OVER (PARTITION BY customer_id)`.

---

## 10. Window functions or other tools?

| Task | Window function | Earlier tool |
|------|-----------------|---------------|
| A group figure on every row | `avg(x) OVER (PARTITION BY g)` | Correlated subquery / derived join (4.4) |
| Top N per group | `row_number()` in a CTE | `LATERAL … LIMIT n` (4.4), `DISTINCT ON` for N = 1 (2.5) |
| Previous / next row | `lag` / `lead` | Self join with range conditions (4.2) |
| Running total | `sum(x) OVER (ORDER BY …)` | Correlated subquery: `sum` of all earlier rows (slow) |
| Share of total | `x / sum(x) OVER ()` | CROSS JOIN with a total CTE (4.2, 5.1) |

**Performance:** each distinct `PARTITION BY … ORDER BY …` needs the rows sorted that way. An index matching it (e.g. `orders (customer_id, placed_at)`) can avoid the sort (Lessons 9 and 10). `LATERAL … LIMIT` can beat `row_number()` when the groups are large and you only need a few rows from each, because it can stop early.

---

## 11. Common mistakes

| ❌ Mistake | ✅ Fix |
|-----------|-------|
| Filtering on a window function in `WHERE` | Wrap it in a CTE or subquery, filter outside |
| `row_number()` over a non-unique order | Add a tie-breaker (`…, id`) |
| `rank` vs `dense_rank` vs `row_number` chosen at random | Decide how ties should behave |
| Forgetting `PARTITION BY`, so values leak between groups | Partition by the group (customer, category) |
| `last_value` with the default frame | `ROWS BETWEEN UNBOUNDED PRECEDING AND UNBOUNDED FOLLOWING`, or reverse + `first_value` |
| Running totals jumping on ties | Unique `ORDER BY`, or a `ROWS` frame |
| Expecting `OVER ()` to see rows removed by `WHERE` | Windows only see rows that passed `WHERE` |
| `lag` across missing days | Build a date grid first |
| Correlated subqueries for running totals | `sum(…) OVER (ORDER BY …)` |

---

## 12. Exercises

Reset first (`./seeds/reset.sh`).

**Q1.** Show every product with its category name, price, its **rank** within its category by price (most expensive = 1), and **how many products** its category has, keeping all 18 rows.

**Q2.** Show the **3 cheapest published** products per category. Use `row_number()` with a tie-breaker. Then explain when `rank()` would return **more** than 3 rows per category.

**Q3.** For **every** order, show the customer, their order number (1st, 2nd, …) and the **number of days** (as a decimal, 1 place) since their previous order. (Hint: `extract(epoch FROM interval) / 86400`.)

**Q4.** Show daily revenue (non-cancelled), the cumulative revenue, and the cumulative revenue as a **% of the final total**.

**Q5.** Show the day-over-day change in the **number of orders**.

**Q6.** Show the cheapest and most expensive product **name** per category, correctly. Then show the broken `last_value` version and explain in one sentence why it's broken.

**Q7.** Rank customers by non-cancelled spend with **both** `rank()` and `dense_rank()`. Where do the two columns differ, and why?

**Q8.** Show each customer's total spend and their **share (%) of all revenue**, using a window function over a `GROUP BY` result (no CTE).

**Q9.** Keep **every** non-cancelled order row, but add each customer's **first order date** and **total number of orders** as columns.

**Q10. (Thinking)** (a) Why does `SELECT name, row_number() OVER (ORDER BY price) AS rn FROM products WHERE rn <= 3` fail, and how do you fix it? (b) In section 3, why was `avg(price) OVER ()` 37.55 and not the store average of 37.41?

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
SELECT c.name AS category, p.name, p.price,
       rank()   OVER (PARTITION BY p.category_id ORDER BY p.price DESC) AS price_rank,
       count(*) OVER (PARTITION BY p.category_id)                       AS products_in_category
FROM   products p
JOIN   categories c ON c.id = p.category_id
ORDER  BY c.name, price_rank;
-- 18 rows; e.g. Home Decor: Jute Rug 1, Round Mirror 2, Wall Clock 3, Terracotta Vase 4, Photo Frame 5 (count 5)
```

**A2.**
```sql
WITH ranked AS (
    SELECT c.name AS category, p.name, p.price,
           row_number() OVER (PARTITION BY p.category_id ORDER BY p.price, p.id) AS rn
    FROM   products p JOIN categories c ON c.id = p.category_id
    WHERE  p.is_published
)
SELECT category, name, price FROM ranked WHERE rn <= 3 ORDER BY category, rn;
```
```
  category  |         name         | price
------------+----------------------+-------
 Home Decor | Photo Frame          |  9.99
 Home Decor | Terracotta Vase      | 22.00
 Home Decor | Wall Clock           | 35.99
 Kitchen    | Glass Storage Jar    |  7.50
 Kitchen    | Wooden Spoon Set     |  9.99
 Kitchen    | Ceramic Mug          | 12.50
 Lighting   | LED String Lights    | 14.99
 Lighting   | Desk Lamp            | 32.50
 Lighting   | Table Lamp           | 40.00
 Textiles   | Cotton Cushion Cover | 11.00
 Textiles   | Wool Throw Blanket   | 49.00
```
`rank()` gives tied rows the **same** number, so if the 3rd and 4th cheapest products in a category had the same price, both would get rank 3 and `rank <= 3` would return **4** rows. (Textiles shows only 2 rows because only 2 of its products are published.)

**A3.**
```sql
SELECT c.full_name, o.id,
       row_number() OVER w AS order_number,
       round((extract(epoch FROM o.placed_at - lag(o.placed_at) OVER w) / 86400)::numeric, 1) AS days_since_prev
FROM   orders o JOIN customers c ON c.id = o.customer_id
WINDOW w AS (PARTITION BY o.customer_id ORDER BY o.placed_at)
ORDER  BY c.full_name, order_number;
-- e.g. Karim: order 2 (1st, ∅), order 12 (2nd, 4.3)
--      Rahim: 1 (∅), 3 (0.2), 10 (3.0)
```

**A4.**
```sql
WITH daily AS (
    SELECT placed_at::date AS day, sum(total_amount) AS revenue
    FROM   orders WHERE status <> 'cancelled' GROUP BY 1
)
SELECT day, revenue,
       sum(revenue) OVER (ORDER BY day)                                  AS cumulative,
       round(100 * sum(revenue) OVER (ORDER BY day) / sum(revenue) OVER (), 1) AS pct_of_total
FROM   daily ORDER BY day;
```
```
    day     | revenue | cumulative | pct_of_total
------------+---------+------------+--------------
 2026-12-01 |   90.00 |      90.00 |         16.9
 2026-12-02 |  131.95 |     221.95 |         41.6
 2026-12-03 |  151.00 |     372.95 |         70.0
 2026-12-04 |   49.95 |     422.90 |         79.4
 2026-12-05 |  110.00 |     532.90 |        100.0
```
(Two windows in one row: a running one, `ORDER BY day`, and a whole-result one, `OVER ()`.)

**A5.**
```sql
WITH daily AS (
    SELECT placed_at::date AS day, count(*) AS orders
    FROM   orders WHERE status <> 'cancelled' GROUP BY 1
)
SELECT day, orders, orders - lag(orders) OVER (ORDER BY day) AS change
FROM   daily ORDER BY day;
--  12-01 3 ∅ | 12-02 3 0 | 12-03 2 -1 | 12-04 1 -1 | 12-05 2 1
```

**A6.** The correct query is the one in section 7.2 (`ROWS BETWEEN UNBOUNDED PRECEDING AND UNBOUNDED FOLLOWING`). The broken version uses the default frame, which **ends at the current row**, so `last_value` returns the current row's own name instead of the category's last one.

**A7.**
```sql
SELECT c.full_name, sum(o.total_amount) AS spent,
       rank()       OVER (ORDER BY sum(o.total_amount) DESC) AS rnk,
       dense_rank() OVER (ORDER BY sum(o.total_amount) DESC) AS dense
FROM   customers c JOIN orders o ON o.customer_id = c.id
WHERE  o.status <> 'cancelled'
GROUP  BY c.id
ORDER  BY rnk, c.full_name;
```
```
   full_name   | spent  | rnk | dense
---------------+--------+-----+-------
 Imran Hossain | 129.00 |   1 |     1
 Karim Ahmed   |  70.00 |   2 |     2
 Mitu Akter    |  65.00 |   3 |     3
 Rahim Uddin   |  65.00 |   3 |     3
 Tanvir Hasan  |  59.96 |   5 |     4     ← differ from here on
 Nadia Islam   |  58.00 |   6 |     5
 Sadia Rahman  |  49.95 |   7 |     6
 Fatema Khatun |  35.99 |   8 |     7
```
Mitu and Rahim tie at 65.00. `rank` **skips** a number after a tie (3, 3, **5**), while `dense_rank` doesn't (3, 3, **4**).

**A8.**
```sql
SELECT c.full_name,
       sum(o.total_amount) AS spent,
       round(100 * sum(o.total_amount) / sum(sum(o.total_amount)) OVER (), 1) AS pct
FROM   customers c JOIN orders o ON o.customer_id = c.id
WHERE  o.status <> 'cancelled'
GROUP  BY c.id
ORDER  BY spent DESC;
-- Imran 129.00 24.2 | Karim 70.00 13.1 | Mitu 65.00 12.2 | Rahim 65.00 12.2 | …
```

**A9.**
```sql
SELECT o.id, o.customer_id, o.placed_at, o.total_amount,
       min(o.placed_at) OVER (PARTITION BY o.customer_id) AS first_order_at,
       count(*)         OVER (PARTITION BY o.customer_id) AS customer_orders
FROM   orders o
WHERE  o.status <> 'cancelled'
ORDER  BY o.customer_id, o.placed_at;
-- 11 rows; Rahim's rows (orders 1 and 3) both show first_order_at 2026-12-01 04:15 and customer_orders 2
```

**A10.**
(a) `WHERE` runs **before** window functions are calculated, and before `SELECT` aliases exist, so `rn` doesn't exist yet. Wrap the query: `WITH r AS (SELECT name, row_number() OVER (ORDER BY price, id) AS rn FROM products) SELECT * FROM r WHERE rn <= 3;`.
(b) `WHERE category_id IN (1, 3)` kept only 10 products, and windows see **only the rows that passed `WHERE`**. 37.55 is the average of those 10. The store average (37.41) needs all 18 rows: compute it in a separate subquery or CTE, or apply the category filter **after** the window (in an outer query).

</details>

---

## Summary

- A **window function** is `function(…) OVER (…)`. It calculates across related rows but **keeps every row** (unlike `GROUP BY`).
- **`PARTITION BY`** = the groups. **`ORDER BY`** = the order inside them, which also turns aggregates into **running** aggregates.
- **Ranking:** `row_number` (unique, so add a tie-breaker), `rank` (gaps after ties), `dense_rank` (no gaps), `ntile`. **Top N per group** = `row_number()` in a CTE + `WHERE rn <= n`.
- **`lag` / `lead`** compare with the previous or next row: gaps between orders, day-over-day changes.
- **Frames:** the default is `RANGE … CURRENT ROW`, which includes **ties**. Use `ROWS` or a unique order for running totals, and widen the frame for **`last_value`**.
- Windows run **after `WHERE`/`GROUP BY`/`HAVING`**: they see only filtered rows, can't be filtered in `WHERE`, and **can** work on grouped results (`sum(sum(x)) OVER ()`).

**Next:** [Lesson 5.4: CASE, COALESCE, NULLIF](4_case_coalesce_nullif.md). Conditional logic inside queries: readable order status labels, buckets, pivot-style reports, and **safe division** (no more division-by-zero errors in dashboards).
