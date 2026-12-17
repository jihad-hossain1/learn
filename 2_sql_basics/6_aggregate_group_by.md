# Lesson 2.6: Aggregates & GROUP BY

> **Level:** Beginner · **Time:** about 75 minutes · **Needs:** Lesson 2.5, with a **fresh seed** loaded (`seeds/001_seed_core.sql`)

## What you'll learn

1. Aggregate functions: `count`, `sum`, `avg`, `min`, `max`
2. **`count(*)` vs `count(column)` vs `count(DISTINCT column)`**
3. How aggregates handle **NULL** and **empty input**
4. `GROUP BY` on one column, several columns, and expressions
5. The **GROUP BY rule**, and the error everyone hits
6. **`WHERE` vs `HAVING`**
7. The **`FILTER`** clause: several conditional counts in one pass
8. Useful extras: `string_agg`, `array_agg`, `bool_or`, median, `ROLLUP` for totals

> 🔄 **Reset first:** `psql -h localhost -U shopnest_app -d shopnest_dev -v ON_ERROR_STOP=1 -1 -f seeds/001_seed_core.sql`

---

## 1. The ShopNest problem

The weekly management meeting wants **numbers, not rows**:

| Question | Kind of answer |
|----------|----------------|
| "How many products do we have? What's the average price?" | One number for the whole table |
| "How many products and how much stock value **per category**?" | One row **per group** |
| "Which categories have **more than 3** published products?" | Groups filtered by a total |
| "What were the **daily sales** in the first week?" | Totals per day |
| "Who are our **best customers**?" | Totals per customer, sorted |

The real `orders` table arrives in Lesson 3.4. For the first week of sales, the team exported the **old spreadsheet** into a lab table.

### Set up the sales lab

Create `labs/sales_log.sql`:

```sql
-- labs/sales_log.sql : first week of sales (exported from the old spreadsheet)
-- Load in psql with:  \i labs/sales_log.sql      (TEMP table: reload it in each new session)
DROP TABLE IF EXISTS sales_log;
CREATE TEMP TABLE sales_log (
    sold_on        date          NOT NULL,
    sku            text          NOT NULL,
    qty            int           NOT NULL,
    unit_price     numeric(12,2) NOT NULL,
    customer_email text                       -- NULL = guest checkout
);

INSERT INTO sales_log VALUES
  ('2026-12-01', 'KIT-MUG-350',  2,  12.50, 'rahim@mail.com'),
  ('2026-12-01', 'KIT-TRAY-BMB', 1,  25.00, 'karim@mail.com'),
  ('2026-12-01', 'LGT-LMP-TBL',  1,  40.00, 'rahim@mail.com'),
  ('2026-12-02', 'KIT-MUG-350',  3,  12.00, 'nadia@mail.com'),
  ('2026-12-02', 'DEC-CLK-WAL',  1,  35.99, 'fatema.k@mail.com'),
  ('2026-12-02', 'LGT-STR-LED',  4,  14.99, 'tanvir@mail.com'),
  ('2026-12-03', 'TEX-CUS-CTN',  2,  11.00, 'nadia@mail.com'),
  ('2026-12-03', 'LGT-PND-RTN',  1, 129.00, 'imran.h@mail.com'),
  ('2026-12-04', 'KIT-SPN-SET',  5,   9.99, 'sadia.r@mail.com'),
  ('2026-12-04', 'KIT-MUG-350',  1,  12.50, 'rahim@mail.com'),
  ('2026-12-04', 'DEC-FRM-A4',   3,   9.99, NULL),
  ('2026-12-05', 'LGT-LMP-DSK',  2,  32.50, 'mitu@mail.com'),
  ('2026-12-05', 'KIT-KETL-STL', 1,  45.00, 'karim@mail.com'),
  ('2026-12-05', 'DEC-VAS-TER',  2,  22.00, NULL);
```

```bash
mkdir -p labs
psql -h localhost -U shopnest_app -d shopnest_dev
```

```
shopnest_dev=> \i labs/sales_log.sql
```

Each row is one **sale line**: a product, a quantity and a price. Notice the mug sold at 12.00 on Dec 2 (a discount), and the two guest checkouts with no email.

---

## 2. Aggregate functions: many rows in, one value out

```sql
SELECT count(*)                  AS products,
       count(description)        AS with_desc,
       count(DISTINCT category_id) AS categories_used
FROM   products;
```

```
 products | with_desc | categories_used
----------+-----------+-----------------
       18 |        12 |               4
```

```sql
SELECT sum(stock)               AS total_units,
       round(avg(price), 2)     AS avg_price,
       min(price),
       max(price),
       sum(price * stock)       AS stock_value
FROM   products;
```

```
 total_units | avg_price | min  |  max   | stock_value
-------------+-----------+------+--------+-------------
         845 |     37.41 | 7.50 | 129.00 |    14064.10
```

| Function | Returns | Works on |
|----------|---------|----------|
| `count(*)` | Number of **rows** | Any |
| `count(col)` | Number of **non-NULL** values in `col` | Any |
| `count(DISTINCT col)` | Number of **different** non-NULL values | Any |
| `sum(col)` | Total | Numbers, intervals |
| `avg(col)` | Average | Numbers, intervals |
| `min(col)` / `max(col)` | Smallest / largest | Numbers, text, dates, … |

> 💡 `min` and `max` work on **text and dates** too: `min(created_at)` = the first row created, `max(name)` = the last name alphabetically.

### 2.1 Three different counts

This matters for the sales log:

```sql
SELECT count(*)                       AS lines,
       count(customer_email)          AS with_customer,
       count(DISTINCT customer_email) AS unique_customers
FROM   sales_log;
```

```
 lines | with_customer | unique_customers
-------+---------------+------------------
    14 |            12 |                8
```

- **14** sale lines in total
- **12** of them have a customer (2 were guest checkouts with a NULL email)
- **8** different customers (Rahim, Karim and Nadia bought more than once)

"How many customers bought something?" is **8**, not 14. Mixing these up is one of the most common reporting bugs.

---

## 3. NULL and empty input

### 3.1 Aggregates ignore NULLs (except `count(*)`)

```sql
SELECT avg(x), sum(x) / count(*) AS wrong, count(x), count(*)
FROM   (VALUES (10), (20), (NULL::int)) AS v(x);
```

```
         avg         | wrong | count | count
---------------------+-------+-------+-------
 15.0000000000000000 |    10 |     2 |     3
```

`avg` = (10 + 20) / **2**. The NULL row isn't counted as zero, it's left out entirely. Dividing `sum` by `count(*)` gives a different answer. Decide which one your report actually means.

### 3.2 No rows in: `count` = 0, everything else = NULL

```sql
SELECT count(*), sum(price), avg(price), max(price)
FROM   products
WHERE  price > 1000;           -- no product matches
```

```
 count | sum | avg | max
-------+-----+-----+-----
     0 |  ∅  |  ∅  |  ∅
```

`sum` of nothing is **NULL, not 0**. A dashboard showing "Revenue today: (blank)" is usually this. Fix it with `coalesce`:

```sql
SELECT coalesce(sum(price), 0) FROM products WHERE price > 1000;   -- 0
```

---

## 4. GROUP BY: one result row per group

### 4.1 One column

"Per category: number of products, average price, units in stock":

```sql
SELECT category_id,
       count(*)              AS products,
       round(avg(price), 2)  AS avg_price,
       sum(stock)            AS units
FROM   products
GROUP  BY category_id
ORDER  BY category_id;
```

```
 category_id | products | avg_price | units
-------------+----------+-----------+-------
           1 |        6 |     26.50 |   402
           2 |        5 |     44.30 |   228
           3 |        4 |     54.12 |   120
           4 |        3 |     25.50 |    95
```

What happens:

```
products (18 rows)              GROUP BY category_id                 aggregate each group
┌────┬─────────┬───────┐        ┌─ group 1: 6 rows ─┐               ┌───┬───┬───────┐
│ id │ cat_id  │ price │  ───►  ├─ group 2: 5 rows ─┤   ───►        │ 1 │ 6 │ 26.50 │
│ …  │   …     │   …   │        ├─ group 3: 4 rows ─┤               │ 2 │ 5 │ 44.30 │
└────┴─────────┴───────┘        └─ group 4: 3 rows ─┘               │ … │ … │   …   │
                                                                    └───┴───┴───────┘
```

### 4.2 The GROUP BY rule (and the error everyone hits)

```sql
SELECT category_id, name, count(*)
FROM   products
GROUP  BY category_id;
```

```
ERROR:  column "products.name" must appear in the GROUP BY clause or be used in an aggregate function
```

Category 1 has **6** product names, but the result has **one** row for category 1. Which name should PostgreSQL show? It refuses to guess.

> 🔑 **Rule:** every column in `SELECT` must be **either** in `GROUP BY` **or** inside an aggregate function.

(MySQL used to silently pick a random value here. PostgreSQL never does.)

### 4.3 Showing category names: grouping by the primary key

We want names, not IDs, so we join `categories` (Lesson 4.1 explains joins):

```sql
SELECT c.name             AS category,
       count(*)           AS products,
       sum(p.price * p.stock) AS stock_value
FROM   products p
JOIN   categories c ON c.id = p.category_id
GROUP  BY c.id
ORDER  BY stock_value DESC;
```

```
  category  | products | stock_value
------------+----------+-------------
 Kitchen    |        6 |     6556.00
 Lighting   |        4 |     3234.25
 Home Decor |        5 |     3036.35
 Textiles   |        3 |     1237.50
```

Why is `c.name` allowed when only `c.id` is in `GROUP BY`? `c.id` is the **primary key** of `categories`, so each id has exactly one name. PostgreSQL knows this and allows it (this is called *functional dependency*). Grouping by the PK is the cleanest choice, because two categories could share a name.

Garden doesn't appear, because it has no products and the join drops it. Showing it with `0` needs a `LEFT JOIN` (Lesson 4.1).

### 4.4 Several columns

Each **combination** of values becomes one group:

```sql
SELECT category_id, is_published, count(*)
FROM   products
GROUP  BY category_id, is_published
ORDER  BY 1, 2;
```

```
 category_id | is_published | count
-------------+--------------+-------
           1 | f            |     1
           1 | t            |     5
           2 | f            |     1
           2 | t            |     4
           3 | t            |     4
           4 | f            |     1
           4 | t            |     2
```

(Category 3 has no `f` row: no group with zero rows is created.)

### 4.5 Grouping by an expression

The management team's **daily sales**:

```sql
SELECT sold_on,
       count(*)              AS lines,
       sum(qty)              AS units,
       sum(qty * unit_price) AS revenue
FROM   sales_log
GROUP  BY sold_on
ORDER  BY sold_on;
```

```
  sold_on   | lines | units | revenue
------------+-------+-------+---------
 2026-12-01 |     3 |     4 |   90.00
 2026-12-02 |     3 |     8 |  131.95
 2026-12-03 |     2 |     3 |  151.00
 2026-12-04 |     3 |     9 |   92.42
 2026-12-05 |     3 |     5 |  154.00
```

You can group by any expression: per week, month or weekday, or per lowercased email:

```sql
SELECT date_trunc('week', sold_on)::date AS week, sum(qty * unit_price) AS revenue
FROM   sales_log
GROUP  BY 1;                                  -- 1 = the first SELECT column
-- 2026-11-30 | 619.37   (weeks start on Monday)
```

> With a real `timestamptz` column (like orders' `placed_at`), `date_trunc('day', placed_at)` uses the **session time zone**. "Sales per day" in UTC and in Dhaka time are different reports. Lesson 5.5 covers this.

### 4.6 NULL forms its own group

Revenue per customer, including guests:

```sql
SELECT coalesce(customer_email, '(guest)') AS customer,
       count(*)              AS lines,
       sum(qty * unit_price) AS spent
FROM   sales_log
GROUP  BY customer_email
ORDER  BY spent DESC;
```

```
     customer      | lines | spent
-------------------+-------+--------
 imran.h@mail.com  |     1 | 129.00
 rahim@mail.com    |     3 |  77.50
 (guest)           |     2 |  73.97     ← both NULL rows grouped together
 karim@mail.com    |     2 |  70.00
 mitu@mail.com     |     1 |  65.00
 tanvir@mail.com   |     1 |  59.96
 nadia@mail.com    |     2 |  58.00
 sadia.r@mail.com  |     1 |  49.95
 fatema.k@mail.com |     1 |  35.99
```

Unlike `=` (where `NULL = NULL` is unknown), **`GROUP BY` and `DISTINCT` treat all NULLs as one group**.

---

## 5. WHERE vs HAVING

"Which categories have **more than 3 published** products?"

```sql
SELECT category_id, count(*)
FROM   products
WHERE  is_published               -- ① filter ROWS before grouping
GROUP  BY category_id
HAVING count(*) > 3               -- ② filter GROUPS after aggregating
ORDER  BY category_id;
```

```
 category_id | count
-------------+-------
           1 |     5
           2 |     4
           3 |     4
```

Remember the logical order (Lesson 2.4): `FROM → WHERE → GROUP BY → HAVING → SELECT → ORDER BY`.

| | `WHERE` | `HAVING` |
|-|---------|----------|
| Filters | Individual **rows** | Whole **groups** |
| Runs | Before grouping | After grouping |
| Can use aggregates | ❌ `WHERE count(*) > 3` gives an error | ✅ |
| Example | `WHERE is_published` | `HAVING count(*) > 3` |

> ⚡ **Performance tip:** if a condition doesn't need an aggregate, put it in `WHERE`, not `HAVING`. Rows removed early never have to be grouped.

---

## 6. FILTER: conditional aggregates

"Per category: total products, how many are **sold out**, how many are **hidden**", all in **one** query:

```sql
SELECT category_id,
       count(*)                                  AS total,
       count(*) FILTER (WHERE stock = 0)         AS sold_out,
       count(*) FILTER (WHERE NOT is_published)  AS hidden
FROM   products
GROUP  BY category_id
ORDER  BY 1;
```

```
 category_id | total | sold_out | hidden
-------------+-------+----------+--------
           1 |     6 |        1 |      1
           2 |     5 |        1 |      1
           3 |     4 |        0 |      0
           4 |     3 |        1 |      1
```

`FILTER (WHERE …)` works with **every** aggregate: `sum(qty) FILTER (WHERE sold_on = '2026-12-01')`. It's the cleanest way to build **side-by-side comparison** reports (this week vs last week, paid vs unpaid, and so on).

(In other databases you'll see `sum(CASE WHEN … THEN 1 ELSE 0 END)`. It's the same idea, but `FILTER` is clearer.)

---

## 7. Useful extra aggregates

### 7.1 `string_agg` / `array_agg`: collect values

```sql
SELECT category_id, string_agg(name, ', ' ORDER BY name) AS products
FROM   products
GROUP  BY category_id
ORDER  BY 1;
```

```
 category_id |                         products
-------------+------------------------------------------------------------------
           1 | Bamboo Serving Tray, Cast Iron Pan, Ceramic Mug, Glass Storage Jar, Steel Kettle, Wooden Spoon Set
           2 | Jute Rug, Photo Frame, Round Mirror, Terracotta Vase, Wall Clock
           3 | Desk Lamp, LED String Lights, Rattan Pendant Light, Table Lamp
           4 | Cotton Cushion Cover, Linen Napkins, Wool Throw Blanket
```

```sql
SELECT array_agg(sku ORDER BY price DESC) FROM products WHERE category_id = 3;
-- {LGT-PND-RTN,LGT-LMP-TBL,LGT-LMP-DSK,LGT-STR-LED}
```

Note the `ORDER BY` **inside** the brackets: it controls the order of the collected values.

### 7.2 `bool_or` / `bool_and`: "any?" and "all?"

```sql
SELECT category_id,
       bool_or(stock = 0)      AS any_sold_out,
       bool_and(is_published)  AS all_published
FROM   products
GROUP  BY 1
ORDER  BY 1;
-- 1 | t | f
-- 2 | t | f
-- 3 | f | t
-- 4 | t | f
```

### 7.3 Median vs average

```sql
SELECT round(avg(price), 2)                                AS avg,
       percentile_cont(0.5) WITHIN GROUP (ORDER BY price)  AS median
FROM   products;
-- avg 37.41 | median 28.75
```

The average is pulled up by the $129 pendant light. **The median is the "typical" product price.** For prices, salaries and delivery times, the median usually tells the truer story.

### 7.4 `ROLLUP`: subtotals and a grand total

```sql
SELECT sold_on, sum(qty * unit_price) AS revenue
FROM   sales_log
GROUP  BY ROLLUP (sold_on)
ORDER  BY sold_on NULLS LAST;
```

```
  sold_on   | revenue
------------+---------
 2026-12-01 |   90.00
 2026-12-02 |  131.95
 2026-12-03 |  151.00
 2026-12-04 |   92.42
 2026-12-05 |  154.00
 ∅          |  619.37     ← grand total row
```

`ROLLUP (a, b)` gives totals per `(a, b)`, subtotals per `a`, and a grand total. (Its relatives `CUBE` and `GROUPING SETS`, and the `grouping()` function that tells a "total" NULL from a real NULL, come up in Lesson 5.)

---

## 8. Putting it together: top sellers

```sql
SELECT sku,
       sum(qty)              AS units,
       sum(qty * unit_price) AS revenue
FROM   sales_log
GROUP  BY sku
ORDER  BY units DESC, sku
LIMIT  5;
```

```
     sku     | units | revenue
-------------+-------+---------
 KIT-MUG-350 |     6 |   73.50
 KIT-SPN-SET |     5 |   49.95
 LGT-STR-LED |     4 |   59.96
 DEC-FRM-A4  |     3 |   29.97
 DEC-VAS-TER |     2 |   44.00
```

Ceramic Mug revenue is 73.50, not 6 × 12.50 = 75.00, because 3 were sold at the discounted 12.00. That's why sale lines store **the price actually paid** (Lesson 1.1, Q2).

### The full query order, one last time

```sql
SELECT   category_id, count(*) AS n          -- 5. calculate output
FROM     products                            -- 1. source
WHERE    is_published                        -- 2. filter rows
GROUP BY category_id                         -- 3. group
HAVING   count(*) > 3                        -- 4. filter groups
ORDER BY n DESC, category_id                 -- 6. sort
LIMIT    10;                                 -- 7. cut
```

---

## 9. Common mistakes

| ❌ Mistake | ✅ Fix |
|-----------|-------|
| A non-aggregated column missing from `GROUP BY` | Add it to `GROUP BY`, wrap it in an aggregate, or group by the PK |
| `count(*)` when you mean "number of customers" | `count(DISTINCT customer_id)` |
| `count(col)` and expecting NULLs to be counted | `count(*)` counts rows, `count(col)` counts non-NULL values |
| Showing `sum()` directly in a dashboard | `coalesce(sum(x), 0)`, because no rows gives NULL |
| `WHERE count(*) > 3` | `HAVING count(*) > 3` |
| A row filter written in `HAVING` | Move it to `WHERE` (faster, clearer) |
| Grouping by `name` when names aren't unique | Group by the `id` (PK) and show the name |
| `avg` of prices with a few huge outliers | Also show the median (`percentile_cont(0.5)`) |
| Several queries for "total / sold out / hidden" | One query with `FILTER` |
| `string_agg` in a random order | `string_agg(x, ', ' ORDER BY x)` |

---

## 10. Exercises

Use the fresh seed data, plus `\i labs/sales_log.sql` for the sales questions.

**Q1.** How many customers are **active** and how many are **inactive**? (One query, two rows.)

**Q2.** For each **category name**, show the number of products, the **cheapest** and **most expensive** price, and the **average** price rounded to 2 decimals. Sort by category name.

**Q3.** Which categories have a **total stock value** (price × stock) **over 3000**?

**Q4.** In **one row**, show: total customers, customers with a phone, customers with a date of birth, and customers with **both**.

**Q5.** Which product sold the **most units** in the sales log? If several products tie for first place, show them all.

**Q6.** Which **day** had the highest revenue, and how much was it?

**Q7.** Explain the three numbers 14, 12 and 8 from section 2.1. Which one would you put on a slide titled "Customers who bought this week"?

**Q8. (Data quality)** Use `GROUP BY` and `HAVING` to find **email addresses used by more than one customer account, ignoring capital letters**. Show the email, how many accounts there are, and their IDs as an array. (You saw this problem in Lesson 2.4 Q10. This is the query you'd run *before* adding a rule that prevents it.)

**Q9.** Show revenue for **Dec 1 and Dec 2 only**, per day **and** per SKU, with a **subtotal per day** and a **grand total**, in one query.

**Q10. (Thinking)** Why does this query fail? Give two different ways to fix it.
```sql
SELECT sold_on, sku, sum(qty) FROM sales_log GROUP BY sold_on;
```

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
SELECT is_active, count(*)
FROM   customers
GROUP  BY is_active
ORDER  BY is_active DESC;
```
```
 is_active | count
-----------+-------
 t         |     9
 f         |     1
```

**A2.**
```sql
SELECT c.name                 AS category,
       count(*)               AS products,
       min(p.price)           AS cheapest,
       max(p.price)           AS priciest,
       round(avg(p.price), 2) AS avg_price
FROM   products p
JOIN   categories c ON c.id = p.category_id
GROUP  BY c.id
ORDER  BY c.name;
```
```
  category  | products | cheapest | priciest | avg_price
------------+----------+----------+----------+-----------
 Home Decor |        5 |     9.99 |    89.00 |     44.30
 Kitchen    |        6 |     7.50 |    59.00 |     26.50
 Lighting   |        4 |    14.99 |   129.00 |     54.12
 Textiles   |        3 |    11.00 |    49.00 |     25.50
```

**A3.**
```sql
SELECT category_id, sum(price * stock) AS stock_value
FROM   products
GROUP  BY category_id
HAVING sum(price * stock) > 3000
ORDER  BY category_id;
```
```
 category_id | stock_value
-------------+-------------
           1 |     6556.00
           2 |     3036.35
           3 |     3234.25
```
(Kitchen, Home Decor and Lighting. Textiles has only 1237.50.)

**A4.**
```sql
SELECT count(*)                AS total,
       count(phone)            AS with_phone,
       count(date_of_birth)    AS with_dob,
       count(*) FILTER (WHERE phone IS NOT NULL AND date_of_birth IS NOT NULL) AS with_both
FROM   customers;
```
```
 total | with_phone | with_dob | with_both
-------+------------+----------+-----------
    10 |          6 |        7 |         5
```
(`count(column)` counts non-NULL values, which is exactly what we need here.)

**A5.**
```sql
SELECT sku, sum(qty) AS units
FROM   sales_log
GROUP  BY sku
ORDER  BY units DESC
FETCH  FIRST 1 ROW WITH TIES;
-- KIT-MUG-350 | 6
```

**A6.**
```sql
SELECT sold_on, sum(qty * unit_price) AS revenue
FROM   sales_log
GROUP  BY sold_on
ORDER  BY revenue DESC
LIMIT  1;
-- 2026-12-05 | 154.00
```
(For a fair answer when two days tie, use `FETCH FIRST 1 ROW WITH TIES`.)

**A7.**
- **14** = `count(*)`: sale **lines** (rows).
- **12** = `count(customer_email)`: lines **with** a known customer (2 guest lines have a NULL email).
- **8** = `count(DISTINCT customer_email)`: **different** known customers.

For "Customers who bought this week", use **8**, plus a note like "+ 2 guest checkouts", since guests may or may not be different people.

**A8.**
```sql
SELECT lower(email)              AS email,
       count(*)                  AS accounts,
       array_agg(id ORDER BY id) AS customer_ids
FROM   customers
GROUP  BY lower(email)
HAVING count(*) > 1;
```
```
     email      | accounts | customer_ids
----------------+----------+--------------
 rahim@mail.com |        2 | {1,10}
```
You'll run this kind of query before adding a unique rule in Lesson 3.3, because **the rule can't be created while duplicates exist**. You must find and merge them first.

**A9.**
```sql
SELECT sold_on, sku, sum(qty * unit_price) AS revenue
FROM   sales_log
WHERE  sold_on <= '2026-12-02'
GROUP  BY ROLLUP (sold_on, sku)
ORDER  BY sold_on NULLS LAST, sku NULLS LAST;
```
```
  sold_on   |     sku      | revenue
------------+--------------+---------
 2026-12-01 | KIT-MUG-350  |   25.00
 2026-12-01 | KIT-TRAY-BMB |   25.00
 2026-12-01 | LGT-LMP-TBL  |   40.00
 2026-12-01 | ∅            |   90.00   ← Dec 1 subtotal
 2026-12-02 | DEC-CLK-WAL  |   35.99
 2026-12-02 | KIT-MUG-350  |   36.00
 2026-12-02 | LGT-STR-LED  |   59.96
 2026-12-02 | ∅            |  131.95   ← Dec 2 subtotal
 ∅          | ∅            |  221.95   ← grand total
```

**A10.** `sku` is neither in `GROUP BY` nor inside an aggregate. Each day has several SKUs, so PostgreSQL can't choose one:
```
ERROR:  column "sales_log.sku" must appear in the GROUP BY clause or be used in an aggregate function
```
Fix 1, if you want one row per day **and** SKU: add it to the grouping.
```sql
SELECT sold_on, sku, sum(qty) FROM sales_log GROUP BY sold_on, sku;
```
Fix 2, if you want one row per day: aggregate the SKUs.
```sql
SELECT sold_on, string_agg(sku, ', ' ORDER BY sku) AS skus, sum(qty)
FROM   sales_log GROUP BY sold_on;
```

</details>

---

## Summary

- **Aggregates** turn many rows into one value: `count`, `sum`, `avg`, `min`, `max`.
- `count(*)` counts rows, `count(col)` counts non-NULL values, and `count(DISTINCT col)` counts different values. **Choose deliberately.**
- Aggregates **skip NULLs**. Over **no rows**, `sum`/`avg`/`max` return **NULL**, so use `coalesce(…, 0)`.
- **`GROUP BY`** gives one row per group. Every selected column is grouped or aggregated, and grouping by the **PK** lets you show the other columns of that table.
- **`WHERE`** filters rows *before* grouping, **`HAVING`** filters groups *after*.
- **`FILTER (WHERE …)`** gives several conditional totals in one pass.
- Extras: `string_agg`/`array_agg` (with an internal `ORDER BY`), `bool_or`/`bool_and`, the median (`percentile_cont`), and `ROLLUP` for subtotals.

---

## 🎓 Section 2 complete!

You can now pick the right types, create and change tables with migrations, insert, update and delete data safely, filter with confidence (NULLs included), sort and paginate correctly, and build summary reports.

**Next section:** [3_relationships_constraints/1_primary_keys_identity.md](../3_relationships_constraints/1_primary_keys_identity.md). You'll look closely at how rows are identified: `SERIAL` vs `IDENTITY` vs UUID, natural vs surrogate keys, and the `bigint` + public `uuid` pattern ShopNest's orders will use.
