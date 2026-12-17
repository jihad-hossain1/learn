# Lesson 4.2: Self & Cross Joins

> **Level:** Intermediate · **Time:** about 60 minutes · **Needs:** Lesson 4.1

## What you'll learn

1. **Self joins**: joining a table to itself with two aliases
2. Following a **self-referencing FK** (who referred whom, and their referrer)
3. Finding **pairs** in the same table without duplicate or mirrored pairs (`a.id < b.id`)
4. Comparing rows to each other (reorders within 3 days)
5. **Hierarchies** (category trees) with self joins, and why they hit a depth limit
6. **`CROSS JOIN`** on purpose: product variants, and **date × category report grids**
7. A sneaky LEFT JOIN bug in report grids, and how to fix it

> 🔄 **Reset first:** `./seeds/reset.sh`

---

## 1. The ShopNest problem

Four requests this week:

| Team | Request | Technique |
|------|---------|-----------|
| Marketing | "Who referred whom? Who gets a referral bonus?" | Self join on `referred_by_id` |
| Merchandising | "Which products are **bought together**?" | Self join on `order_items` |
| Product | "Build a **category tree**: Home > Kitchen > Drinkware > Mugs" | Self join on `parent_id` |
| Textiles buyer | "Generate SKUs for every **size × colour** of the cushion cover" | `CROSS JOIN` |
| CEO | "Daily revenue **per category**, with **zero** on days with no sales" | `CROSS JOIN` + `LEFT JOIN` |

---

## 2. Self join: one table, two roles

A self join is an ordinary join where **both sides are the same table**. The trick is **two aliases**, so each copy plays a different **role**:

```sql
SELECT c.full_name AS customer,
       r.full_name AS referred_by
FROM   customers c                               -- role 1: the customer
JOIN   customers r ON r.id = c.referred_by_id    -- role 2: their referrer
ORDER  BY c.id;
```

```
   customer    |  referred_by
---------------+----------------
 Nadia Islam   | Rahim Uddin
 Fatema Khatun | Nadia Islam
 Tanvir Hasan  | Arif Chowdhury
 Mitu Akter    | Fatema Khatun
 Imran Hossain | Nadia Islam
(5 rows)
```

```
 customers AS c                          customers AS r
 ┌────┬───────────────┬────────────────┐  ┌────┬─────────────┐
 │ id │ full_name     │ referred_by_id │  │ id │ full_name   │
 │  3 │ Nadia Islam   │       1 ───────┼─►│  1 │ Rahim Uddin │
 │  4 │ Fatema Khatun │       3 ───────┼─►│  3 │ Nadia Islam │
 └────┴───────────────┴────────────────┘  └────┴─────────────┘
          (same physical table, two roles)
```

Everything from Lesson 4.1 still applies:
- `JOIN` keeps only customers **who were referred** (5 rows).
- `LEFT JOIN` keeps **everyone** (9 rows), with NULL for "not referred".

### 2.1 Getting the direction right

The most common self-join bug is joining the wrong way round:

```sql
-- "Nadia's referrer"?
SELECT c.full_name, r.full_name
FROM   customers c
JOIN   customers r ON r.referred_by_id = c.id      -- ⚠️ reversed!
WHERE  c.email = 'nadia@mail.com';
--  Nadia Islam | Imran Hossain
--  Nadia Islam | Fatema Khatun        ← these are the people NADIA referred
```

Read the condition aloud: `r.id = c.referred_by_id` means "r is the person **c points to**" (the referrer). `r.referred_by_id = c.id` means "r points **to c**" (people c referred). Both are useful, but they answer **different questions**. **Name your aliases after their role** (`referrer`, `referee`) when it's confusing.

### 2.2 Two levels up

Chain another self join:

```sql
SELECT c.full_name  AS customer,
       r.full_name  AS referred_by,
       rr.full_name AS referrers_referrer
FROM   customers c
LEFT   JOIN customers r  ON r.id  = c.referred_by_id
LEFT   JOIN customers rr ON rr.id = r.referred_by_id
ORDER  BY c.id;
```

```
    customer    |  referred_by   | referrers_referrer
----------------+----------------+--------------------
 Rahim Uddin    | ∅              | ∅
 Karim Ahmed    | ∅              | ∅
 Nadia Islam    | Rahim Uddin    | ∅
 Fatema Khatun  | Nadia Islam    | Rahim Uddin
 Tanvir Hasan   | Arif Chowdhury | ∅
 Sadia Rahman   | ∅              | ∅
 Arif Chowdhury | ∅              | ∅
 Mitu Akter     | Fatema Khatun  | Nadia Islam
 Imran Hossain  | Nadia Islam    | Rahim Uddin
```

Both joins must be **LEFT**. With `JOIN rr`, everyone without a grandparent referrer would disappear.

### 2.3 Counting in the other direction: "who referred the most?"

```sql
SELECT r.full_name,
       count(c.id) AS referrals,
       string_agg(c.full_name, ', ' ORDER BY c.full_name) AS referred
FROM   customers r
LEFT   JOIN customers c ON c.referred_by_id = r.id      -- people r referred
GROUP  BY r.id
ORDER  BY referrals DESC, r.full_name;
```

```
   full_name    | referrals |           referred
----------------+-----------+------------------------------
 Nadia Islam    |         2 | Fatema Khatun, Imran Hossain
 Arif Chowdhury |         1 | Tanvir Hasan
 Fatema Khatun  |         1 | Mitu Akter
 Rahim Uddin    |         1 | Nadia Islam
 Imran Hossain  |         0 | ∅
 ...
```

### 2.4 Referral bonus: referees who actually paid

Marketing pays a bonus per referred customer who has at least one **paid, shipped or delivered** order:

```sql
SELECT r.full_name AS referrer, count(DISTINCT c.id) AS paying_referrals
FROM   customers r
JOIN   customers c ON c.referred_by_id = r.id
WHERE  EXISTS (SELECT 1 FROM orders o
               WHERE  o.customer_id = c.id
                 AND  o.status IN ('paid', 'shipped', 'delivered'))
GROUP  BY r.id
ORDER  BY paying_referrals DESC, r.full_name;
```

```
    referrer    | paying_referrals
----------------+------------------
 Nadia Islam    |                2
 Arif Chowdhury |                1
 Rahim Uddin    |                1
```

Fatema referred Mitu, but Mitu's only order is still **pending**, so no bonus yet. (`EXISTS` checks "at least one" without joining orders and multiplying rows. That's the fan-out lesson from 4.1. More in Lesson 4.4.)

---

## 3. Pairs within one table

### 3.1 "Frequently bought together"

Two products are bought together if they appear in the **same order**. Join `order_items` to itself on `order_id`:

```sql
SELECT a.order_id, pa.name AS product_a, pb.name AS product_b
FROM   order_items a
JOIN   order_items b ON b.order_id = a.order_id
                    AND a.product_id < b.product_id      -- ← the key detail
JOIN   products pa ON pa.id = a.product_id
JOIN   products pb ON pb.id = b.product_id
ORDER  BY a.order_id;
```

```
 order_id |      product_a      |  product_b
----------+---------------------+-------------
        9 | Wooden Spoon Set    | Photo Frame
       11 | Bamboo Serving Tray | Table Lamp
```

Why `a.product_id < b.product_id`? Count what each condition produces for our 14 order lines:

| Condition | Rows | What's wrong |
|-----------|------|--------------|
| only `b.order_id = a.order_id` | **18** | Every line is also paired **with itself** (14 self-pairs) |
| `… AND a.product_id <> b.product_id` | **4** | Each pair appears **twice**: (Spoon, Frame) **and** (Frame, Spoon) |
| `… AND a.product_id < b.product_id` | **2** ✅ | Each unordered pair exactly once |

> 🔑 **The `<` trick:** when you want **unordered pairs** from one table, require `a.id < b.id`. It removes self-pairs and mirrored duplicates in one condition.

At scale, add `count(*)` grouped by the pair to rank the most frequent combinations. That's the basis of "customers also bought…" recommendations.

### 3.2 Similar products: same category, similar price

"If this product is out of stock, suggest a similar one":

```sql
SELECT a.name AS product_a, b.name AS product_b, a.price, b.price,
       abs(a.price - b.price) AS diff
FROM   products a
JOIN   products b ON b.category_id = a.category_id
                 AND a.id < b.id
WHERE  abs(a.price - b.price) <= 5
ORDER  BY diff, a.name;
```

```
    product_a     |     product_b     | price | price | diff
------------------+-------------------+-------+-------+------
 Wooden Spoon Set | Glass Storage Jar |  9.99 |  7.50 | 2.49
 Ceramic Mug      | Wooden Spoon Set  | 12.50 |  9.99 | 2.51
 Ceramic Mug      | Glass Storage Jar | 12.50 |  7.50 | 5.00
```

> ⚠️ **Pair queries grow quadratically.** 18 products → at most 153 pairs. 100,000 products → about **5 billion**. Always restrict the pairing condition with something selective and indexed (same order, same category), never `ON true`.

---

## 4. Comparing rows with each other

"Which customers reordered **within 3 days** of a previous order?"

```sql
SELECT c.full_name, o1.id AS first_order, o2.id AS next_order,
       o2.placed_at - o1.placed_at AS gap
FROM   orders o1
JOIN   orders o2 ON o2.customer_id = o1.customer_id
               AND o2.placed_at   >  o1.placed_at
               AND o2.placed_at  <= o1.placed_at + interval '3 days'
JOIN   customers c ON c.id = o1.customer_id
ORDER  BY c.full_name, o1.id;
```

```
  full_name  | first_order | next_order |      gap
-------------+-------------+------------+----------------
 Nadia Islam |           4 |          7 | 1 day 01:40:00
 Rahim Uddin |           1 |          3 | 05:50:00
```

The join condition mixes `=` (same customer) with **range** conditions (later, but within 3 days).

> Self joins **can** compare "each order with the previous one", but it gets awkward ("previous" means "the latest earlier order", which needs another anti-join). **Window functions** (`LAG`, Lesson 5.3) make that a single, fast line.

---

## 5. Hierarchies: a category tree

ShopNest's categories are flat today. Product wants a **tree**. Each category points to its **parent**, a self-referencing FK just like `referred_by_id`. We'll prototype it as a lab table:

```sql
CREATE TEMP TABLE category_tree (
    id        int  PRIMARY KEY,
    name      text NOT NULL,
    parent_id int  REFERENCES category_tree (id)      -- NULL = top level
);

INSERT INTO category_tree VALUES
  (1, 'Home',       NULL),
  (2, 'Kitchen',    1), (3, 'Home Decor', 1), (4, 'Lighting', 1), (5, 'Textiles', 1),
  (6, 'Drinkware',  2), (7, 'Cookware',   2), (8, 'Storage',  2),
  (9, 'Wall Art',   3), (10, 'Rugs',      3),
  (11, 'Lamps',     4), (12, 'Ceiling Lights', 4),
  (13, 'Mugs',      6), (14, 'Glasses',   6);
```

```
Home
├── Kitchen
│   ├── Drinkware
│   │   ├── Mugs
│   │   └── Glasses
│   ├── Cookware
│   └── Storage
├── Home Decor
│   ├── Wall Art
│   └── Rugs
├── Lighting
│   ├── Lamps
│   └── Ceiling Lights
└── Textiles
```

### 5.1 Each category with its parent

```sql
SELECT child.name AS category, parent.name AS parent
FROM   category_tree child
LEFT   JOIN category_tree parent ON parent.id = child.parent_id
ORDER  BY child.id;
-- Home | ∅,  Kitchen | Home,  …,  Mugs | Drinkware,  Glasses | Drinkware
```

### 5.2 Breadcrumbs (full paths) with chained self joins

```sql
SELECT concat_ws(' > ', ggp.name, gp.name, p.name, c.name) AS path
FROM   category_tree c
LEFT   JOIN category_tree p   ON p.id   = c.parent_id
LEFT   JOIN category_tree gp  ON gp.id  = p.parent_id
LEFT   JOIN category_tree ggp ON ggp.id = gp.parent_id
ORDER  BY path;
```

```
                 path
--------------------------------------
 Home
 Home > Home Decor
 Home > Home Decor > Rugs
 Home > Home Decor > Wall Art
 Home > Kitchen
 Home > Kitchen > Cookware
 Home > Kitchen > Drinkware
 Home > Kitchen > Drinkware > Glasses
 Home > Kitchen > Drinkware > Mugs
 Home > Kitchen > Storage
 Home > Lighting
 Home > Lighting > Ceiling Lights
 Home > Lighting > Lamps
 Home > Textiles
```

`concat_ws(separator, …)` skips NULLs, so shorter paths don't get stray `>` separators.

### 5.3 Leaf categories (ones with no children)

An anti-join of the table against itself:

```sql
SELECT c.name
FROM   category_tree c
LEFT   JOIN category_tree child ON child.parent_id = c.id
WHERE  child.id IS NULL
ORDER  BY c.id;
-- Textiles, Cookware, Storage, Wall Art, Rugs, Lamps, Ceiling Lights, Mugs, Glasses
```

Products are usually attached only to leaf categories.

### 5.4 The limit of self joins

The breadcrumb query handles **at most 4 levels**, because it has 3 joins. Add "Home > Kitchen > Drinkware > Mugs > **Espresso Cups**" and it's silently cut short. A tree can be **any depth**, but a query has a **fixed** number of joins.

The fix is a **recursive CTE** (Lesson 5.2), which keeps following `parent_id` until it reaches the top, however deep the tree is. You'll use it on this tree and on the referral chain.

---

## 6. CROSS JOIN on purpose

### 6.1 Product variants: every size × every colour

The cushion cover now comes in 3 sizes and 4 colours:

```sql
CREATE TEMP TABLE sizes   (code text PRIMARY KEY, label text, sort int);
CREATE TEMP TABLE colours (code text PRIMARY KEY, label text);
INSERT INTO sizes   VALUES ('S', '45x45cm', 1), ('M', '50x50cm', 2), ('L', '60x60cm', 3);
INSERT INTO colours VALUES ('NAT', 'Natural'), ('GRY', 'Grey'), ('BLU', 'Indigo'), ('MUS', 'Mustard');

SELECT 'TEX-CUS-CTN-' || s.code || '-' || c.code AS variant_sku,
       s.label AS size, c.label AS colour
FROM   sizes s
CROSS  JOIN colours c
ORDER  BY s.sort, c.code;
```

```
    variant_sku    |  size   | colour
-------------------+---------+---------
 TEX-CUS-CTN-S-BLU | 45x45cm | Indigo
 TEX-CUS-CTN-S-GRY | 45x45cm | Grey
 TEX-CUS-CTN-S-MUS | 45x45cm | Mustard
 TEX-CUS-CTN-S-NAT | 45x45cm | Natural
 TEX-CUS-CTN-M-BLU | 50x50cm | Indigo
 ...
 TEX-CUS-CTN-L-NAT | 60x60cm | Natural
(12 rows)            ← 3 × 4
```

The supplier doesn't make **large** cushions in Indigo or Mustard. Remove those combinations with an anti-join:

```sql
CREATE TEMP TABLE excluded_combos (size_code text, colour_code text);
INSERT INTO excluded_combos VALUES ('L', 'MUS'), ('L', 'BLU');

SELECT 'TEX-CUS-CTN-' || s.code || '-' || c.code AS variant_sku
FROM   sizes s
CROSS  JOIN colours c
WHERE  NOT EXISTS (SELECT 1 FROM excluded_combos e
                   WHERE e.size_code = s.code AND e.colour_code = c.code)
ORDER  BY s.sort, c.code;
-- 10 rows
```

(In real life you'd `INSERT INTO products … SELECT …` from this query, or store variants in their own table, a design question for later.)

### 6.2 A single-row CROSS JOIN: compare against a total

A subquery that returns **one row** can be cross-joined to attach that value to **every** row:

```sql
SELECT p.name, p.price,
       round(p.price / s.avg_price * 100) AS pct_of_avg
FROM   products p
CROSS  JOIN (SELECT avg(price) AS avg_price FROM products) s
WHERE  p.category_id = 3
ORDER  BY p.price DESC;
```

```
         name         | price  | pct_of_avg
----------------------+--------+------------
 Rattan Pendant Light | 129.00 |        345
 Table Lamp           |  40.00 |        107
 Desk Lamp            |  32.50 |         87
 LED String Lights    |  14.99 |         40
```

(Window functions, Lesson 5.3, do this more neatly: `avg(price) OVER ()`.)

### 6.3 Report grids: show the zeros

The CEO wants daily revenue per category for Dec 1 to 5, **including days with no sales**. Without a grid, missing days just **don't appear**:

```sql
SELECT o.placed_at::date AS day, cat.name, sum(oi.line_total) AS revenue
FROM   orders o
JOIN   order_items oi ON oi.order_id = o.id
JOIN   products p     ON p.id = oi.product_id
JOIN   categories cat ON cat.id = p.category_id
WHERE  o.status <> 'cancelled' AND cat.slug IN ('kitchen', 'lighting')
GROUP  BY 1, 2 ORDER BY 1, 2;
```

```
    day     |   name   |  sum
------------+----------+--------
 2026-12-01 | Kitchen  |  50.00
 2026-12-01 | Lighting |  40.00
 2026-12-02 | Kitchen  |  36.00
 2026-12-02 | Lighting |  59.96
 2026-12-03 | Lighting | 129.00        ← no Kitchen row for Dec 3
 2026-12-04 | Kitchen  |  19.98        ← no Lighting row for Dec 4
 2026-12-05 | Kitchen  |  70.00
 2026-12-05 | Lighting |  40.00
(8 rows)
```

A chart built from this would **draw a line straight across** the missing days instead of dropping to 0. The fix:

1. **Build the grid**: every day × every category, using `generate_series` and `CROSS JOIN`.
2. **LEFT JOIN** the facts onto the grid.

#### ⚠️ The first attempt (a real bug)

```sql
SELECT d::date AS day, cat.name AS category, coalesce(sum(oi.line_total), 0) AS revenue
FROM   generate_series(date '2026-12-01', date '2026-12-05', interval '1 day') AS d
CROSS  JOIN categories cat
LEFT   JOIN orders o       ON o.placed_at >= d AND o.placed_at < d + interval '1 day'
                          AND o.status <> 'cancelled'
LEFT   JOIN order_items oi ON oi.order_id = o.id
LEFT   JOIN products p     ON p.id = oi.product_id AND p.category_id = cat.id
WHERE  cat.slug IN ('kitchen', 'lighting')
GROUP  BY d, cat.id ORDER BY day, category;
```

```
    day     | category | revenue
------------+----------+---------
 2026-12-01 | Kitchen  |   90.00
 2026-12-01 | Lighting |   90.00     ← identical?!
 2026-12-02 | Kitchen  |  131.95
 2026-12-02 | Lighting |  131.95     ← every day, both categories get the SAME total
 ...
```

The category condition is on the **last** LEFT JOIN (`products`). When a product doesn't match the category, only the `p.*` columns become NULL. **The `order_items` row is still there**, and `sum(oi.line_total)` adds it anyway. So each category got **all** items of the day.

> 🔑 In a chain of LEFT JOINs, a condition on a later table **doesn't remove** rows contributed by earlier tables. It only NULLs out that later table's columns.

#### ✅ The fix: build the facts first, then LEFT JOIN them as one unit

```sql
SELECT d::date AS day, cat.name AS category, coalesce(sum(s.revenue), 0) AS revenue
FROM   generate_series(date '2026-12-01', date '2026-12-05', interval '1 day') AS d
CROSS  JOIN categories cat
LEFT   JOIN (SELECT o.placed_at, p.category_id, oi.line_total AS revenue
             FROM   orders o
             JOIN   order_items oi ON oi.order_id = o.id
             JOIN   products p     ON p.id = oi.product_id
             WHERE  o.status <> 'cancelled') AS s
       ON  s.category_id = cat.id
       AND s.placed_at >= d AND s.placed_at < d + interval '1 day'
WHERE  cat.slug IN ('kitchen', 'lighting')
GROUP  BY d, cat.id
ORDER  BY day, category;
```

```
    day     | category | revenue
------------+----------+---------
 2026-12-01 | Kitchen  |   50.00
 2026-12-01 | Lighting |   40.00
 2026-12-02 | Kitchen  |   36.00
 2026-12-02 | Lighting |   59.96
 2026-12-03 | Kitchen  |       0     ← the zero we wanted
 2026-12-03 | Lighting |  129.00
 2026-12-04 | Kitchen  |   19.98
 2026-12-04 | Lighting |       0     ← and here
 2026-12-05 | Kitchen  |   70.00
 2026-12-05 | Lighting |   40.00
(10 rows) ✅
```

The **inner** joins inside the subquery build complete "sale line + its category" rows. The grid then LEFT JOINs those **whole rows** by category and day, so nothing can leak across categories. (Lesson 5.1 writes this more readably with a CTE.)

> 🕐 `generate_series(date, date, interval)` produces `timestamptz` values at **midnight in your session's time zone**. The results above assume UTC (Lesson 3.2, section 4.4). Run them with `SET timezone = 'Asia/Dhaka'` and the day boundaries move. Lesson 5.5 covers this properly.

---

## 7. Accidental CROSS JOINs

```sql
-- Old comma syntax: forget one condition and you get a cross join
SELECT count(*) FROM customers, orders;           -- 108, not 12

-- Same mistake, modern syntax: an ON that's always true
SELECT count(*) FROM customers c JOIN orders o ON true;   -- 108
```

On real tables (100,000 customers × 2 million orders = 200 **billion** rows) that query runs until it fills the disk or someone kills it.

> ✅ Use explicit `JOIN … ON` and write `CROSS JOIN` **only** when you mean it, so readers know it's deliberate.

---

## 8. Common mistakes

| ❌ Mistake | ✅ Fix |
|-----------|-------|
| One alias for both sides of a self join | Two aliases, named after their **role** |
| Reversed self-join condition | Read it aloud: "r is the one **c points to**" |
| INNER self join that drops rows at the top or bottom of a tree | LEFT JOIN for optional parents |
| Pairs with `<>` (mirrored duplicates) or no condition (self-pairs) | `a.id < b.id` |
| Unbounded pair queries on large tables | Restrict with a selective, indexed condition |
| Fixed-depth self joins for trees of any depth | Recursive CTE (Lesson 5.2) |
| Report with missing days or categories | `generate_series` × dimension (`CROSS JOIN`) + LEFT JOIN facts |
| Filtering a later table in a LEFT JOIN chain and summing an earlier one | Pre-join the facts in a subquery or CTE, then LEFT JOIN |
| Comma joins | Explicit `JOIN … ON` / `CROSS JOIN` |

---

## 9. Exercises

Reset first (`./seeds/reset.sh`). For the lab questions, create the lab tables from this lesson again in your session.

**Q1.** List every **referred** customer with their **referrer's email**. Then change it to list **all** customers (the email is NULL if they weren't referred). How many rows does each version return?

**Q2.** Who referred the **most** customers? Return all referrers tied for first place in one query, without hard-coding the number. (Hint: Lesson 2.5's `WITH TIES`.)

**Q3.** List customers who were referred by someone **who was also referred** (second-level referrals). Show the customer, their referrer and the referrer's referrer.

**Q4.** Write the "bought together" query and run it three times, with `a.product_id < b.product_id`, with `<>`, and with no product condition at all. Record the row counts and explain each.

**Q5.** Find **every** pair of orders by the same customer (any time gap), showing both order IDs and the gap. Each pair once, earlier order first.

**Q6.** In `category_tree`, list every **top-level** category's **direct children count**, and the names of the **grandchildren** of `Home`.

**Q7.** The textiles buyer adds a 5th colour, `('TER', 'Terracotta')`, which is only available in size **M**. Add it, and adjust your variant query so Terracotta appears **only** in M. How many variants are there now?

**Q8.** Build the daily revenue grid (Dec 1 to 5) for **all five** categories, including **Garden** (which is always 0). How many rows should the result have, and how many have revenue 0?

**Q9.** Show every **Kitchen** product's price as a percentage of the **overall** average product price, using a single-row `CROSS JOIN`.

**Q10. (Thinking)** Explain in your own words why the first grid attempt in section 6.3 gave Kitchen and Lighting identical totals. Then explain why moving `p.category_id = cat.id` from `ON` into `WHERE` would **not** be a correct fix either.

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
SELECT c.full_name, r.email AS referrer_email
FROM   customers c
JOIN   customers r ON r.id = c.referred_by_id
ORDER  BY c.id;                                  -- 5 rows

SELECT c.full_name, r.email AS referrer_email
FROM   customers c
LEFT   JOIN customers r ON r.id = c.referred_by_id
ORDER  BY c.id;                                  -- 9 rows
```

**A2.**
```sql
SELECT r.full_name, count(*) AS referrals
FROM   customers r
JOIN   customers c ON c.referred_by_id = r.id
GROUP  BY r.id
ORDER  BY referrals DESC
FETCH  FIRST 1 ROW WITH TIES;
--  Nadia Islam | 2
```
(An INNER join is fine here: people with 0 referrals can't be the top referrer.)

**A3.**
```sql
SELECT c.full_name AS customer, r.full_name AS referred_by, rr.full_name AS referrers_referrer
FROM   customers c
JOIN   customers r  ON r.id  = c.referred_by_id
JOIN   customers rr ON rr.id = r.referred_by_id
ORDER  BY c.id;
```
```
   customer    | referred_by   | referrers_referrer
---------------+---------------+--------------------
 Fatema Khatun | Nadia Islam   | Rahim Uddin
 Mitu Akter    | Fatema Khatun | Nadia Islam
 Imran Hossain | Nadia Islam   | Rahim Uddin
```
Here both joins are **INNER** on purpose, because the question requires both levels to exist.

**A4.**
- `a.product_id < b.product_id` → **2** rows: each unordered pair once (orders 9 and 11).
- `a.product_id <> b.product_id` → **4** rows: each pair in both orders, (A, B) and (B, A).
- no product condition → **18** rows: the 14 lines each paired with **themselves**, plus the 4 above.

**A5.**
```sql
SELECT o1.customer_id, o1.id AS earlier, o2.id AS later, o2.placed_at - o1.placed_at AS gap
FROM   orders o1
JOIN   orders o2 ON o2.customer_id = o1.customer_id
               AND o2.placed_at > o1.placed_at
ORDER  BY o1.customer_id, o1.id, o2.id;
```
Rahim has 3 orders (1, 3, 10), so 3 pairs: (1,3), (1,10), (3,10). Karim (2,12) and Nadia (4,7) have 1 pair each. **5 rows** in total. (Comparing `placed_at` works like `a.id < b.id`, provided two orders by the same customer never have exactly the same timestamp.)

**A6.**
```sql
-- Direct children of every top-level category
SELECT p.name, count(c.id) AS children
FROM   category_tree p
LEFT   JOIN category_tree c ON c.parent_id = p.id
WHERE  p.parent_id IS NULL
GROUP  BY p.id;
--  Home | 4

-- Grandchildren of Home
SELECT gc.name
FROM   category_tree root
JOIN   category_tree ch ON ch.parent_id = root.id
JOIN   category_tree gc ON gc.parent_id = ch.id
WHERE  root.name = 'Home'
ORDER  BY gc.id;
--  Drinkware, Cookware, Storage, Wall Art, Rugs, Lamps, Ceiling Lights   (7)
```

**A7.**
```sql
INSERT INTO colours VALUES ('TER', 'Terracotta');
INSERT INTO excluded_combos VALUES ('S', 'TER'), ('L', 'TER');

SELECT 'TEX-CUS-CTN-' || s.code || '-' || c.code AS variant_sku
FROM   sizes s CROSS JOIN colours c
WHERE  NOT EXISTS (SELECT 1 FROM excluded_combos e
                   WHERE e.size_code = s.code AND e.colour_code = c.code)
ORDER  BY s.sort, c.code;
```
3 × 5 = 15 combinations, minus 4 excluded (L-MUS, L-BLU, S-TER, L-TER) = **11 variants**.
(When "allowed" lists are shorter than "excluded" lists, store the **allowed** combinations instead and join to them.)

**A8.** Use the fixed grid query without the `WHERE cat.slug IN (…)` line: 5 days × 5 categories = **25 rows**.
Garden is 0 every day (5 rows). Home Decor sold only on Dec 2 (clock 35.99) and Dec 4 (frames 29.97), so it has 3 zero days. Textiles sold only on Dec 3 (cushions 22.00), so 4 zero days. Kitchen has 1 zero day (Dec 3) and Lighting 1 (Dec 4). **5 + 3 + 4 + 1 + 1 = 14 zero rows.**

**A9.**
```sql
SELECT p.name, p.price, round(p.price / s.avg_price * 100) AS pct_of_avg
FROM   products p
CROSS  JOIN (SELECT avg(price) AS avg_price FROM products) s
WHERE  p.category_id = (SELECT id FROM categories WHERE slug = 'kitchen')
ORDER  BY p.price DESC;
```
```
        name         | price | pct_of_avg
---------------------+-------+------------
 Cast Iron Pan       | 59.00 |        158
 Steel Kettle        | 45.00 |        120
 Bamboo Serving Tray | 25.00 |         67
 Ceramic Mug         | 12.50 |         33
 Wooden Spoon Set    |  9.99 |         27
 Glass Storage Jar   |  7.50 |         20
```

**A10.** The grid row (day, category) LEFT JOINs **all** orders of that day and **all** their items. The category condition sits on the last LEFT JOIN (`products`), so for items of another category only the product columns become NULL. The `order_items` row stays, and `sum(oi.line_total)` counts it. Every category therefore receives the whole day's revenue.
Moving `p.category_id = cat.id` into **`WHERE`** would remove the mismatched rows, but it would also remove the grid rows **with no sales at all** (their `p.category_id` is NULL). That's the "WHERE turns LEFT into INNER" trap from Lesson 4.1, and the zeros, the reason for the grid, would be gone. The correct fix is to **join the facts first** (subquery or CTE) and LEFT JOIN them as one unit.

</details>

---

## Summary

- A **self join** uses the same table twice with **two aliases**, each playing a role. Read the join condition aloud to get the **direction** right.
- Use **LEFT** self joins for optional links (people who weren't referred, top-level categories).
- **Pairs** within a table: join on the shared attribute + **`a.id < b.id`** to avoid self-pairs and mirrored duplicates. Watch the quadratic growth.
- Self joins handle **fixed-depth** hierarchies. **Any** depth needs a **recursive CTE** (Lesson 5.2).
- **CROSS JOIN** is for every combination: variants (size × colour), single-row values attached to every row, and **report grids** (`generate_series` × dimension).
- For grids, **build the facts first, then LEFT JOIN them**. Conditions on later tables in a LEFT JOIN chain don't remove earlier rows.
- Write `CROSS JOIN` explicitly. Accidental cross joins come from comma joins and missing conditions.

**Next:** [Lesson 4.3: UNION, INTERSECT, EXCEPT](3_union_intersect_except.md). You'll combine the **results** of queries instead of joining tables: merging customer and newsletter lists, finding who's on both, and who's on one but not the other.
