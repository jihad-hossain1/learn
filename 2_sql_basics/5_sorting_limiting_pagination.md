# Lesson 2.5: Sorting, Limiting & Pagination

> **Level:** Beginner · **Time:** about 60 minutes · **Needs:** Lesson 2.4, with a **fresh seed** loaded (`seeds/001_seed_core.sql`)

## What you'll learn

1. `ORDER BY`: ascending and descending, several columns, expressions, custom order
2. **Tie-breakers:** why the same query can return rows in a different order
3. Where NULLs go: `NULLS FIRST` / `NULLS LAST`
4. Text sorting and **collations**
5. `LIMIT`, `OFFSET` and `FETCH FIRST … WITH TIES`
6. **Page-by-page listings** with `LIMIT`/`OFFSET`, and their two problems
7. A first look at **keyset pagination** (the scalable alternative)
8. **`DISTINCT ON`:** "the first row in each group", a PostgreSQL extra

> 🔄 **Reset first:** `psql -h localhost -U shopnest_app -d shopnest_dev -v ON_ERROR_STOP=1 -1 -f seeds/001_seed_core.sql`

---

## 1. The ShopNest problem

The front-end team is building the **product listing page**:

```
 ┌──────────────────────────────────────────────────────┐
 │  Sort by: [Price: low → high ▾]     Showing 1–5 of 18  │
 │  ┌──────┐ ┌──────┐ ┌──────┐ ┌──────┐ ┌──────┐          │
 │  │ ...  │ │ ...  │ │ ...  │ │ ...  │ │ ...  │          │
 │  └──────┘ └──────┘ └──────┘ └──────┘ └──────┘          │
 │              « Prev   1  [2]  3  4   Next »           │
 └──────────────────────────────────────────────────────┘
```

It needs: several sort options, "in stock first", 5 products per page, page numbers, and a "cheapest item in each category" widget. A tester has already reported a bug: **"Sometimes the same product shows up on page 1 AND page 2."** We'll find out why.

---

## 2. Without `ORDER BY`, the order isn't guaranteed

```sql
SELECT name FROM products LIMIT 3;
```

This may return the rows in insertion order today, and a **different** order after an `UPDATE`, a `VACUUM`, a new index or a PostgreSQL upgrade.

> 🔑 **SQL tables have no built-in order.** If the order matters, and for anything a user sees it always does, **you must write `ORDER BY`.**

---

## 3. ORDER BY

### 3.1 Ascending and descending

```sql
SELECT name, price FROM products ORDER BY price DESC LIMIT 5;    -- most expensive first
```

```
         name         | price
----------------------+--------
 Rattan Pendant Light | 129.00
 Jute Rug             |  89.00
 Round Mirror         |  64.50
 Cast Iron Pan        |  59.00
 Wool Throw Blanket   |  49.00
```

- `ASC` (ascending, the default): smallest → largest, A → Z, oldest → newest.
- `DESC`: the opposite.

### 3.2 Several columns

Each later column only decides the order **among rows that tie on the earlier ones**:

```sql
SELECT category_id, name, price
FROM   products
ORDER  BY category_id, price DESC;      -- category ascending, then most expensive first inside each category
```

```
 category_id |         name         | price
-------------+----------------------+--------
           1 | Cast Iron Pan        |  59.00
           1 | Steel Kettle         |  45.00
           1 | Bamboo Serving Tray  |  25.00
           1 | Ceramic Mug          |  12.50
           1 | Wooden Spoon Set     |   9.99
           1 | Glass Storage Jar    |   7.50
           2 | Jute Rug             |  89.00
           2 | Round Mirror         |  64.50
           ...
           4 | Cotton Cushion Cover |  11.00
```

`ASC`/`DESC` applies to **each column separately**: `ORDER BY a DESC, b` means `a` descending, `b` ascending.

### 3.3 Sorting by expressions, aliases or positions

```sql
SELECT name, price * stock AS stock_value
FROM   products
ORDER  BY stock_value DESC;          -- an alias works here (ORDER BY runs after SELECT)

ORDER BY price * stock DESC          -- an expression works too
ORDER BY 2 DESC                      -- by position (2nd column). OK in psql, avoid in app code
ORDER BY lower(name)                 -- ignore capital letters
```

### 3.4 Custom order: in stock first

The listing page should show **in-stock items first**, then sold-out ones, each group A to Z:

```sql
SELECT name, stock
FROM   products
WHERE  is_published
ORDER  BY stock = 0, name;     -- false (in stock) sorts before true (sold out)
```

```
         name         | stock
----------------------+-------
 Bamboo Serving Tray  |    40
 Ceramic Mug          |   120
 ...
 Wooden Spoon Set     |   200
 Glass Storage Jar    |     0     ← sold out, at the end
 Jute Rug             |     0
 Wool Throw Blanket   |     0
(15 rows)
```

When you need a fully custom order, use `CASE` (covered properly in Lesson 5.4):

```sql
-- Navigation menu: Lighting first, then Kitchen, then the rest A to Z
SELECT slug
FROM   categories
ORDER  BY CASE slug WHEN 'lighting' THEN 1
                    WHEN 'kitchen'  THEN 2
                    ELSE 3 END,
          name;
-- lighting, kitchen, garden, home-decor, textiles
```

---

## 4. Tie-breakers: the cause of the bug

The two cheapest products after the Glass Storage Jar both cost **$9.99**. Watch what PostgreSQL does with them:

```sql
SELECT id, name, price FROM products ORDER BY price LIMIT 4;
```

```
 id |         name         | price
----+----------------------+-------
  5 | Glass Storage Jar    |  7.50
  9 | Photo Frame          |  9.99     ← Photo Frame first
  4 | Wooden Spoon Set     |  9.99
 16 | Cotton Cushion Cover | 11.00
```

```sql
SELECT name, price FROM products ORDER BY price LIMIT 2;
```

```
       name        | price
-------------------+-------
 Glass Storage Jar |  7.50
 Wooden Spoon Set  |  9.99     ← now Wooden Spoon Set "wins"
```

**Same data, same `ORDER BY`, different result.** These are real outputs from the seed data. When rows **tie** on every `ORDER BY` column, PostgreSQL may return them in **any** order, and that order can change with the `LIMIT`, the query plan or the data.

Now picture pagination: page 1 ends with the spoon, page 2 starts with… the spoon again, and the frame is never shown. **That's the tester's bug.**

> ✅ **Rule:** always end `ORDER BY` with a **unique column** (usually `id`) as a tie-breaker.
> ```sql
> ORDER BY price, id
> ORDER BY name, id
> ORDER BY created_at DESC, id DESC
> ```

### A tie you might not expect: `created_at`

```sql
SELECT count(DISTINCT created_at) FROM products;   -- 1   😮
```

All 18 products have **exactly the same** `created_at`. The seed ran as **one transaction** (`-1`), and `now()` stays fixed for the whole transaction (Lesson 2.1). So `ORDER BY created_at DESC` alone is one big 18-way tie. Bulk imports in production cause exactly the same thing.

---

## 5. Where do NULLs go?

PostgreSQL treats **NULL as larger than any value**:

| Order | Where NULLs go by default |
|-------|-------------------|
| `ASC` | **last** |
| `DESC` | **first** |

```sql
SELECT full_name, date_of_birth FROM customers ORDER BY date_of_birth DESC;
```

```
   full_name    | date_of_birth
----------------+---------------
 Rahim Uddin    | ∅              ← NULLs on top: "youngest customers" starts with unknowns 😕
 Karim Ahmed    | ∅
 Sadia Rahman   | ∅
 Tanvir Hasan   | 2000-07-07
 Mitu Akter     | 1999-02-28
 ...
```

Fix it with `NULLS LAST`:

```sql
SELECT full_name, date_of_birth
FROM   customers
ORDER  BY date_of_birth DESC NULLS LAST, id;
```

```
   full_name    | date_of_birth
----------------+---------------
 Tanvir Hasan   | 2000-07-07
 Mitu Akter     | 1999-02-28
 Nadia Islam    | 1995-09-30
 Arif Chowdhury | 1992-11-02
 Rahim Uddin    | 1990-04-12
 Fatema Khatun  | 1988-01-15
 Imran Hossain  | 1985-06-21
 Karim Ahmed    | ∅
 Sadia Rahman   | ∅
 Rahim Uddin    | ∅
```

> 💡 "Sort descending" in a UI almost always means `DESC NULLS LAST`. Make it your habit for nullable columns.

---

## 6. Sorting text: collations

How strings sort depends on the **collation** (the language rules) of the database or column:

```sql
SELECT datcollate FROM pg_database WHERE datname = current_database();
-- en_US.UTF-8   (yours may differ)

SELECT w FROM (VALUES ('apple'),('Banana'),('cherry'),('Apple'),('banana2'),('Zebra')) v(w)
ORDER BY w;
-- apple, Apple, Banana, banana2, cherry, Zebra           ← language-aware (en_US)

SELECT w FROM (VALUES ('apple'),('Banana'),('cherry'),('Apple'),('banana2'),('Zebra')) v(w)
ORDER BY w COLLATE "C";
-- Apple, Banana, Zebra, apple, banana2, cherry           ← "C": plain byte order, UPPERCASE first
```

| Collation | Behaviour | When |
|-----------|-----------|------|
| Language collation (`en_US.UTF-8`, ICU) | Natural "dictionary" order | Names, product titles shown to users |
| `"C"` | Byte order, fast, the same on every machine | Codes, SKUs, internal keys |

> ⚠️ Language collations come from the operating system's library (or ICU), and a **library upgrade can change the sort order** of some characters. Lesson 15.4 covers why that matters for indexes.

---

## 7. LIMIT, OFFSET, FETCH

```sql
SELECT ... ORDER BY ... LIMIT 5;             -- at most 5 rows
SELECT ... ORDER BY ... LIMIT 5 OFFSET 10;   -- skip 10, then take 5
SELECT ... ORDER BY ... OFFSET 10 ROWS FETCH FIRST 5 ROWS ONLY;   -- SQL-standard spelling of the same thing
```

### `WITH TIES`: don't cut a tie in half

"Show the 2 cheapest products", but two products both cost $9.99:

```sql
SELECT name, price FROM products ORDER BY price FETCH FIRST 2 ROWS ONLY;
-- Glass Storage Jar 7.50, Wooden Spoon Set 9.99          ← one 9.99 item quietly left out

SELECT name, price FROM products ORDER BY price FETCH FIRST 2 ROWS WITH TIES;
```

```
       name        | price
-------------------+-------
 Glass Storage Jar |  7.50
 Photo Frame       |  9.99
 Wooden Spoon Set  |  9.99     ← 3 rows: every product tied with the 2nd one is included
```

That's fair for things like "top 3 best sellers", where ties shouldn't be hidden at random. (`WITH TIES` needs `ORDER BY` and PG 13+.)

---

## 8. Page-by-page listings with LIMIT/OFFSET

### 8.1 The formula

```
page size  = 5
page n     → LIMIT 5 OFFSET (n - 1) * 5
total pages = ceil(total_rows / 5.0)
```

```sql
SELECT count(*) AS total, ceil(count(*) / 5.0) AS pages FROM products;
-- total 18, pages 4
```

Page 1, sorted A to Z (with a tie-breaker!):

```sql
SELECT id, name, price FROM products ORDER BY name, id LIMIT 5 OFFSET 0;
```

```
 id |         name         | price
----+----------------------+-------
  2 | Bamboo Serving Tray  | 25.00
  6 | Cast Iron Pan        | 59.00
  1 | Ceramic Mug          | 12.50
 16 | Cotton Cushion Cover | 11.00
 14 | Desk Lamp            | 32.50
```

Page 2: `OFFSET 5`

```
 id |       name        | price
----+-------------------+-------
  5 | Glass Storage Jar |  7.50
  8 | Jute Rug          | 89.00
 15 | LED String Lights | 14.99
 18 | Linen Napkins     | 16.50
  9 | Photo Frame       |  9.99
```

Page 4: `OFFSET 15` (the last page, only 3 rows)

```
 id |        name        | price
----+--------------------+-------
  7 | Wall Clock         | 35.99
  4 | Wooden Spoon Set   |  9.99
 17 | Wool Throw Blanket | 49.00
```

### 8.2 From Node.js

```js
const pageSize = 5;
const page = Number(req.query.page) || 1;
const { rows } = await pool.query(
  `SELECT id, name, price
     FROM products
    WHERE is_published
    ORDER BY name, id
    LIMIT $1 OFFSET $2`,
  [pageSize, (page - 1) * pageSize]
);
```

> 🛡️ **Never** paste a user-supplied sort column straight into SQL (`ORDER BY ${req.query.sort}`). That's SQL injection (Lesson 13.4). Map allowed values to fixed SQL instead:
> ```js
> const sorts = { price_asc: 'price, id', price_desc: 'price DESC, id DESC', name: 'name, id' };
> const orderBy = sorts[req.query.sort] ?? sorts.name;
> ```

### 8.3 Problem 1: rows shift when the data changes

A shopper is browsing "newest first" (`ORDER BY id DESC`):

```
Page 1 (OFFSET 0):  18, 17, 16, 15, 14
```

…meanwhile an admin adds a product (id 19)…

```
Page 2 (OFFSET 5):  14, 13, 12, 11, 10      ← 14 AGAIN! Everything moved down one place.
```

When a row is deleted, the opposite happens and a product is **skipped**.

### 8.4 Problem 2: OFFSET gets slower the deeper you go

`OFFSET 100000` doesn't jump to row 100,001. PostgreSQL **builds and throws away 100,000 rows** first. Page 1 is fast, page 5,000 is slow. (You'll measure this in Lesson 10.4.)

---

## 9. Keyset pagination: a first look

Instead of "skip N rows", say **"continue after the last row I showed"**. The page sends back the sort values of its last row:

```sql
-- Page 1
SELECT id, name FROM products ORDER BY name, id LIMIT 5;
-- last row: (name 'Desk Lamp', id 14)

-- "Next page": everything AFTER that row in the same order
SELECT id, name
FROM   products
WHERE  (name, id) > ('Desk Lamp', 14)        -- row comparison: compares name first, then id
ORDER  BY name, id
LIMIT  5;
-- Glass Storage Jar, Jute Rug, LED String Lights, Linen Napkins, Photo Frame
```

`(a, b) > (x, y)` means "`a > x`, or `a = x AND b > y`", which is exactly the `ORDER BY name, id` order.

| | OFFSET | Keyset |
|-|--------|--------|
| Jump to page 37 | ✅ Easy | ❌ Only next and previous |
| Rows shifting when data changes | ❌ Duplicates or skipped rows | ✅ Stable |
| Speed on deep pages | ❌ Gets slower | ✅ Constant (with a matching index) |
| Good for | Admin tables, small result sets | **Infinite scroll**, APIs, large tables |

Lesson 10.4 builds the full version with indexes and benchmarks.

---

## 10. DISTINCT ON: the first row in each group

The "cheapest item in each category" widget:

```sql
SELECT DISTINCT ON (category_id)
       category_id, name, price
FROM   products
ORDER  BY category_id, price, id;
```

```
 category_id |         name         | price
-------------+----------------------+-------
           1 | Glass Storage Jar    |  7.50
           2 | Photo Frame          |  9.99
           3 | LED String Lights    | 14.99
           4 | Cotton Cushion Cover | 11.00
```

How it works:
1. `ORDER BY` sorts the rows: by category, then cheapest first within each category.
2. `DISTINCT ON (category_id)` keeps **only the first row** of each `category_id` group.

The rules:
- The **leftmost** `ORDER BY` expressions must match the `DISTINCT ON` expressions.
- The **remaining** `ORDER BY` columns decide **which** row counts as "first".
- Add a tie-breaker (`id`) so the result is predictable when two items have the same price.

For the most expensive per category, change only the ordering:

```sql
SELECT DISTINCT ON (category_id) category_id, name, price
FROM   products
ORDER  BY category_id, price DESC, id;
-- 1 Cast Iron Pan 59.00 | 2 Jute Rug 89.00 | 3 Rattan Pendant Light 129.00 | 4 Wool Throw Blanket 49.00
```

Typical real uses: **latest order per customer**, **most recent price per product**, **last login per user**. `DISTINCT ON` is PostgreSQL-only. The standard-SQL version uses window functions (Lesson 5.3).

---

## 11. Quick reference

```sql
ORDER BY col                       -- ascending (default)
ORDER BY col DESC                  -- descending
ORDER BY a, b DESC, id             -- several columns, ALWAYS end with a unique tie-breaker
ORDER BY col DESC NULLS LAST       -- control where NULLs go
ORDER BY stock = 0, name           -- boolean / custom order
ORDER BY name COLLATE "C"          -- byte order
LIMIT n OFFSET m                   -- page (n = size, m = (page-1) * size)
FETCH FIRST n ROWS WITH TIES       -- top-n including ties
WHERE (a, id) > ($1, $2)           -- keyset "next page"
SELECT DISTINCT ON (g) ... ORDER BY g, x, id   -- first row per group
```

---

## 12. Common mistakes

| ❌ Mistake | ✅ Fix |
|-----------|-------|
| No `ORDER BY` and expecting a stable order | Always `ORDER BY` for anything a user sees |
| `ORDER BY price` for pagination | `ORDER BY price, id`: a unique tie-breaker |
| `ORDER BY created_at` alone | `created_at, id`: bulk inserts share timestamps |
| NULLs at the top of a "descending" list | `DESC NULLS LAST` |
| `LIMIT` without `ORDER BY` | Rows chosen effectively at random |
| Deep `OFFSET` on big tables | Keyset pagination |
| Pasting `?sort=` from the user into SQL | A whitelist mapping to fixed `ORDER BY` strings |
| `DISTINCT ON (a)` with `ORDER BY b` first | `ORDER BY a, …`: the leftmost columns must match |
| Top-N cutting off a tie at random | `FETCH FIRST n ROWS WITH TIES` |

---

## 13. Exercises

Use the fresh seed data.

**Q1.** Show the **3 heaviest** products (name, weight). Make sure a product with a NULL weight could never appear first.

**Q2.** List customers **youngest first**, unknown birth dates at the **end**, and a stable order among the unknowns.

**Q3.** The listing page sorts by **price, high to low**, with **4 products per page**. Write the query for **page 2**. What's on it?

**Q4.** List **all** products: **published ones first**, then within each group **lowest stock first**, with a stable order. Which products are at the very top, and why could this list be useful to the warehouse?

**Q5.** Using `DISTINCT ON`, show the **most expensive published product in each category**, with the **category name** (not the ID). Hint: join `categories c ON c.id = p.category_id` (joins are covered properly in Lesson 4.1).

**Q6.** "Which product(s) have the **most stock**?" If there's a tie for first place, show all of them. Use one query, with no hard-coded numbers.

**Q7.** A shopper sorting by **price low → high** (tie-breaker `id`) has just seen a page whose last row was `Ceramic Mug` (id 1, price 12.50). Write the **keyset** query for the next 4 products.

**Q8.** Explain the tester's bug ("the same product on page 1 and page 2") in your own words, and give **two different** causes from this lesson along with their fixes.

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
SELECT name, weight_grams
FROM   products
ORDER  BY weight_grams DESC NULLS LAST, id
LIMIT  3;
```
```
     name      | weight_grams
---------------+--------------
 Round Mirror  |         4200
 Jute Rug      |         3500
 Cast Iron Pan |         2600
```
(No seed product has a NULL weight, but with plain `DESC` a future one would jump to the top.)

**A2.**
```sql
SELECT full_name, date_of_birth
FROM   customers
ORDER  BY date_of_birth DESC NULLS LAST, id;
```
The output is shown in section 5. The unknowns come out in id order: Karim (2), Sadia (6), Rahim (10).

**A3.**
```sql
SELECT id, name, price
FROM   products
ORDER  BY price DESC, id
LIMIT  4 OFFSET 4;
```
```
 id |        name        | price
----+--------------------+-------
 17 | Wool Throw Blanket | 49.00
  3 | Steel Kettle       | 45.00
 12 | Table Lamp         | 40.00
  7 | Wall Clock         | 35.99
```
(Page 1 was Rattan Pendant Light, Jute Rug, Round Mirror and Cast Iron Pan.)

**A4.**
```sql
SELECT name, is_published, stock
FROM   products
ORDER  BY is_published DESC, stock, id;
```
```
         name         | is_published | stock
----------------------+--------------+-------
 Glass Storage Jar    | t            |     0
 Jute Rug             | t            |     0
 Wool Throw Blanket   | t            |     0
 Rattan Pendant Light | t            |     5
 ...
 Photo Frame          | t            |   200
 Round Mirror         | f            |     5
 Cast Iron Pan        | f            |    12
 Linen Napkins        | f            |    35
```
`true` sorts after `false`, so `is_published DESC` puts published products first. Within that group the **sold-out** published products come first (stock 0), which makes this a useful **restock priority list**.

**A5.**
```sql
SELECT DISTINCT ON (c.name)
       c.name AS category, p.name AS product, p.price
FROM   products p
JOIN   categories c ON c.id = p.category_id
WHERE  p.is_published
ORDER  BY c.name, p.price DESC, p.id;
```
```
  category  |       product        | price
------------+----------------------+--------
 Home Decor | Jute Rug             |  89.00
 Kitchen    | Steel Kettle         |  45.00
 Lighting   | Rattan Pendant Light | 129.00
 Textiles   | Wool Throw Blanket   |  49.00
```
Kitchen's most expensive item overall is the Cast Iron Pan (59.00), but it's **unpublished**, so the Steel Kettle wins.

**A6.**
```sql
SELECT name, stock
FROM   products
ORDER  BY stock DESC
FETCH  FIRST 1 ROW WITH TIES;
```
```
       name       | stock
------------------+-------
 Wooden Spoon Set |   200
 Photo Frame      |   200
```

**A7.**
```sql
SELECT id, name, price
FROM   products
WHERE  (price, id) > (12.50, 1)
ORDER  BY price, id
LIMIT  4;
```
```
 id |        name         | price
----+---------------------+-------
 15 | LED String Lights   | 14.99
 18 | Linen Napkins       | 16.50
 10 | Terracotta Vase     | 22.00
  2 | Bamboo Serving Tray | 25.00
```

**A8.** Pages are built by "sort, then skip N, take M". If the sort isn't **stable**, or the **data changes** between page loads, the rows shift between pages.
1. **Ties without a tie-breaker:** `ORDER BY price` alone. Two $9.99 products can swap places between queries, so one shows twice and the other never. **Fix:** add a unique column, `ORDER BY price, id`.
2. **Data changes during browsing:** a new product is inserted (or one is deleted) before the user clicks "next", so everything shifts by one under `OFFSET`. **Fix:** keyset pagination (`WHERE (price, id) > (last_price, last_id)`).
(A third, related cause: `ORDER BY created_at` when many rows share the same timestamp. Fix it the same way as cause 1.)

</details>

---

## Summary

- **There's no order without `ORDER BY`.** Always end it with a **unique tie-breaker** (`id`).
- `ASC` / `DESC` apply per column. You can sort by expressions, aliases, booleans or a `CASE`.
- NULLs are treated as the **largest** value: last for `ASC`, first for `DESC`. Use **`NULLS LAST`** to control it.
- Text order depends on the **collation**. `"C"` = byte order.
- `LIMIT`/`OFFSET` gives page numbers, but suffers from **shifting rows** and **slow deep pages**. **Keyset** (`WHERE (a, id) > (…)`) fixes both.
- `FETCH FIRST n ROWS WITH TIES` gives a fair top-N.
- **`DISTINCT ON`** returns the first row per group, using the `ORDER BY` to choose which.

**Next:** [Lesson 2.6: Aggregates & GROUP BY](6_aggregate_group_by.md). You'll answer summary questions: products and stock value per category, average price, which categories have more than 3 products, and why `count(*)` and `count(column)` give different answers.
