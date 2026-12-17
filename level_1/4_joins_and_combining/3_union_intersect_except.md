# Lesson 4.3: UNION, INTERSECT, EXCEPT

> **Level:** Intermediate · **Time:** about 50 minutes · **Needs:** Lesson 4.2

## What you'll learn

1. How set operations **stack results vertically**, where joins combine them **side by side**
2. **`UNION`** vs **`UNION ALL`**: removing duplicates or keeping them
3. **`INTERSECT`** (in both) and **`EXCEPT`** (in the first but not the second)
4. The rules: column count, types, column names, `ORDER BY`, precedence
5. How NULLs and duplicates behave (and the `ALL` variants)
6. Real uses: merging contact lists, customer timelines, **checking two queries give the same result**
7. `EXCEPT` vs `NOT EXISTS`: which to use when

> 🔄 **Reset first:** `./seeds/reset.sh`

---

## 1. The ShopNest problem

Marketing exported the **newsletter subscriber list** from their email tool. They want to know:

| Question | Operation |
|----------|-----------|
| "Give me **one list** of everyone we can email: customers **and** subscribers" | `UNION` |
| "Which customers are **also** subscribed?" | `INTERSECT` |
| "Which customers **aren't** subscribed yet? Invite them." | `EXCEPT` |
| "Which subscribers **haven't bought anything**? Send them a first-order coupon." | `EXCEPT` |

### Set up the lab

Create `labs/newsletter.sql`:

```sql
-- labs/newsletter.sql : newsletter signups exported from the email tool
-- Load in psql with:  \i labs/newsletter.sql   (TEMP: reload in each new session)
DROP TABLE IF EXISTS newsletter_subscribers;
CREATE TEMP TABLE newsletter_subscribers (
    email          text NOT NULL,
    subscribed_at  date NOT NULL,
    source         text NOT NULL
);

INSERT INTO newsletter_subscribers VALUES
  ('rahim@mail.com',    '2026-10-01', 'footer'),
  ('NADIA@mail.com',    '2026-10-05', 'popup'),       -- same person as nadia@mail.com
  ('fatema.k@mail.com', '2026-10-07', 'footer'),
  ('lina.h@mail.com',   '2026-10-10', 'instagram'),   -- not a customer (yet)
  ('jamal@mail.com',    '2026-11-02', 'popup'),       -- not a customer
  ('imran.h@mail.com',  '2026-11-15', 'checkout'),
  ('sara.b@mail.com',   '2026-11-20', 'footer'),      -- not a customer
  ('jamal@mail.com',    '2026-11-25', 'instagram');   -- signed up twice
```

```
shopnest_dev=> \i labs/newsletter.sql
```

This export has the usual problems: **inconsistent capital letters** (`NADIA@mail.com`), a **repeat signup** (Jamal), and **people who aren't customers**.

---

## 2. Joins combine sideways, set operations stack

```
JOIN: columns side by side            UNION: rows stacked on top of each other
┌───────┬───────┐                     ┌──────────────────┐
│ A.col │ B.col │                     │ rows from query 1 │
├───────┼───────┤                     ├──────────────────┤
│   …   │   …   │                     │ rows from query 2 │
└───────┴───────┘                     └──────────────────┘
(match rows by a condition)           (same shape, no matching needed)
```

| Operation | Returns | Like in maths |
|-----------|---------|-----------------|
| `A UNION B` | Rows in A **or** B (duplicates removed) | A ∪ B |
| `A UNION ALL B` | Every row of A, **then** every row of B | — |
| `A INTERSECT B` | Rows in **both** A and B | A ∩ B |
| `A EXCEPT B` | Rows in A that are **not** in B | A − B |

---

## 3. UNION: one combined list

```sql
SELECT lower(email) AS email FROM customers
UNION
SELECT lower(email) FROM newsletter_subscribers
ORDER  BY email;
```

```
       email
-------------------
 arif@mail.com
 fatema.k@mail.com
 imran.h@mail.com
 jamal@mail.com
 karim@mail.com
 lina.h@mail.com
 mitu@mail.com
 nadia@mail.com
 rahim@mail.com
 sadia.r@mail.com
 sara.b@mail.com
 tanvir@mail.com
(12 rows)
```

Count what each version gives:

```sql
-- UNION ALL: everything, duplicates included
SELECT email FROM customers UNION ALL SELECT email FROM newsletter_subscribers;   -- 17 rows (9 + 8)

-- UNION without lower(): duplicates removed, but case still differs
SELECT email FROM customers UNION SELECT email FROM newsletter_subscribers;       -- 13 rows

-- UNION with lower(): real people
SELECT lower(email) FROM customers UNION SELECT lower(email) FROM newsletter_subscribers;  -- 12 ✅
```

| Version | Rows | Why |
|---------|------|-----|
| `UNION ALL` | 17 | No deduplication: Rahim, Fatema, Imran, Nadia and Jamal counted twice |
| `UNION` | 13 | `nadia@mail.com` ≠ `NADIA@mail.com`: still a "duplicate" person |
| `UNION` + `lower()` | **12** | One row per real email address |

> 🔑 Set operations compare **whole rows, exactly**. Normalize values first (`lower()`, `trim()`), or "duplicates" survive.

### UNION vs UNION ALL

| | `UNION` | `UNION ALL` |
|-|---------|-------------|
| Duplicates | Removed | Kept |
| Cost | Needs a sort or hash over **all** rows | Just appends, **faster** |
| Use when | You need a distinct list | The branches can't overlap, or duplicates are meaningful (counting, labelling) |

> ✅ **Default to `UNION ALL`** and use `UNION` only when you actually need deduplication. Plain `UNION` "just to be safe" quietly costs time on big results, and can **hide** duplicates you should have noticed.

### UNION ALL with a label: where each contact came from

```sql
SELECT email,
       string_agg(DISTINCT source, ', ' ORDER BY source) AS sources,
       count(*)                                           AS records
FROM (
    SELECT lower(email) AS email, 'customer' AS source FROM customers
    UNION ALL
    SELECT lower(email), 'newsletter:' || source       FROM newsletter_subscribers
) AS contacts
GROUP  BY email
ORDER  BY email;
```

```
       email       |                sources                 | records
-------------------+----------------------------------------+---------
 arif@mail.com     | customer                               |       1
 fatema.k@mail.com | customer, newsletter:footer            |       2
 imran.h@mail.com  | customer, newsletter:checkout          |       2
 jamal@mail.com    | newsletter:instagram, newsletter:popup |       2
 karim@mail.com    | customer                               |       1
 lina.h@mail.com   | newsletter:instagram                   |       1
 mitu@mail.com     | customer                               |       1
 nadia@mail.com    | customer, newsletter:popup             |       2
 rahim@mail.com    | customer, newsletter:footer            |       2
 sadia.r@mail.com  | customer                               |       1
 sara.b@mail.com   | newsletter:footer                      |       1
 tanvir@mail.com   | customer                               |       1
```

This pattern is used everywhere: **stack sources with `UNION ALL` + a label column, then `GROUP BY`**. Here, `UNION` would have been wrong, because it would merge rows we want to count.

---

## 4. INTERSECT: in both

"Customers who are also subscribed":

```sql
SELECT email FROM customers
INTERSECT
SELECT email FROM newsletter_subscribers
ORDER  BY 1;
-- fatema.k@mail.com, imran.h@mail.com, rahim@mail.com      (3) ← Nadia missing!

SELECT lower(email) AS email FROM customers
INTERSECT
SELECT lower(email) FROM newsletter_subscribers
ORDER  BY 1;
-- fatema.k@mail.com, imran.h@mail.com, nadia@mail.com, rahim@mail.com   (4) ✅
```

Same lesson: compare **normalized** values.

---

## 5. EXCEPT: in the first, not in the second

**Order matters.** `A EXCEPT B` ≠ `B EXCEPT A`.

"Customers who **aren't** subscribed" (invite them):

```sql
SELECT lower(email) AS email FROM customers WHERE is_active
EXCEPT
SELECT lower(email) FROM newsletter_subscribers
ORDER  BY 1;
-- karim@mail.com, mitu@mail.com, sadia.r@mail.com, tanvir@mail.com   (4)
```

(`WHERE is_active` belongs to the **first** query only. Arif is inactive, so we don't invite him.)

"Subscribers who **aren't** customers" (first-order coupon):

```sql
SELECT lower(email) AS email FROM newsletter_subscribers
EXCEPT
SELECT lower(email) FROM customers
ORDER  BY 1;
-- jamal@mail.com, lina.h@mail.com, sara.b@mail.com   (3)
```

Jamal signed up twice, but appears **once**: plain `EXCEPT` (like `UNION` and `INTERSECT`) **removes duplicates**.

---

## 6. The rules

### 6.1 Same number of columns, compatible types

```sql
SELECT email, full_name FROM customers
UNION
SELECT email FROM newsletter_subscribers;
-- ERROR:  each UNION query must have the same number of columns

SELECT id FROM customers
UNION
SELECT email FROM newsletter_subscribers;
-- ERROR:  UNION types bigint and text cannot be matched
```

Columns are matched by **position**, not by name. If one side lacks a column, supply a placeholder of the right type:

```sql
SELECT email, full_name     FROM customers
UNION ALL
SELECT email, NULL::text    FROM newsletter_subscribers;
```

Compatible types are converted automatically, e.g. `date` and `timestamptz` become `timestamptz` (see the timeline in section 8.1).

### 6.2 Column names come from the first query

```sql
SELECT email AS contact FROM customers
UNION
SELECT email AS foo     FROM newsletter_subscribers
ORDER  BY contact;        -- the result column is called "contact"
```

### 6.3 `ORDER BY` and `LIMIT` apply to the whole result

```sql
SELECT email FROM customers ORDER BY email
UNION
SELECT email FROM newsletter_subscribers;
-- ERROR:  syntax error at or near "UNION"
```

Put `ORDER BY` **once, at the end**. It can only use **output column names or positions**:

```sql
SELECT email FROM customers
UNION
SELECT email FROM newsletter_subscribers
ORDER  BY lower(email);
-- ERROR:  invalid UNION/INTERSECT/EXCEPT ORDER BY clause
-- DETAIL: Only result column names can be used, not expressions or functions.
-- HINT:   Add the expression/function to every SELECT, or move the UNION into a FROM clause.
```

To sort or limit **one branch**, wrap it in brackets:

```sql
(SELECT name, price FROM products ORDER BY price DESC, id LIMIT 2)   -- 2 most expensive
UNION ALL
(SELECT name, price FROM products ORDER BY price,      id LIMIT 2);  -- 2 cheapest
```

```
         name         | price
----------------------+--------
 Rattan Pendant Light | 129.00
 Jute Rug             |  89.00
 Glass Storage Jar    |   7.50
 Wooden Spoon Set     |   9.99
```

(The `id` tie-breaker matters: Wooden Spoon Set and Photo Frame both cost 9.99. Lesson 2.5.)

### 6.4 Precedence: INTERSECT binds tighter

```sql
SELECT 1 UNION SELECT 2 INTERSECT SELECT 3;
-- 1          read as:  1 UNION (2 INTERSECT 3)

(SELECT 1 UNION SELECT 2) INTERSECT SELECT 3;
-- (0 rows)
```

As with `AND`/`OR` (Lesson 2.4): **use brackets** when you mix operations.

---

## 7. NULLs and duplicates

### 7.1 NULLs count as equal here

```sql
SELECT NULL::text UNION SELECT NULL::text;    -- 1 row: the two NULLs were merged
```

Unlike `=` (where `NULL = NULL` is unknown), set operations treat NULLs as **duplicates of each other**, the same as `DISTINCT` and `GROUP BY` do (Lesson 2.6).

### 7.2 The `ALL` variants keep duplicates

```sql
-- A = {1, 1, 1, 2}      B = {1, 1, 3}
SELECT x FROM (VALUES (1),(1),(1),(2)) a(x)  INTERSECT ALL  SELECT x FROM (VALUES (1),(1),(3)) b(x);
-- 1, 1         (1 appears min(3, 2) = 2 times)

SELECT x FROM (VALUES (1),(1),(1),(2)) a(x)  EXCEPT ALL     SELECT x FROM (VALUES (1),(1),(3)) b(x);
-- 1, 2         (1 appears 3 − 2 = 1 time)

SELECT x FROM (VALUES (1),(1),(1),(2)) a(x)  EXCEPT         SELECT x FROM (VALUES (1),(1),(3)) b(x);
-- 2            (plain EXCEPT: 1 is in B, so it's removed entirely)
```

One practical use is finding duplicate signups:

```sql
SELECT lower(email) FROM newsletter_subscribers
EXCEPT ALL
SELECT DISTINCT lower(email) FROM newsletter_subscribers;
-- jamal@mail.com     ← "all rows minus one copy of each" leaves only the extras
```

(`GROUP BY … HAVING count(*) > 1` from Lesson 2.6 does the same job and is usually clearer.)

---

## 8. Practical uses

### 8.1 A customer timeline from different tables

Support wants Nadia's history in one list: her orders **and** her newsletter signup:

```sql
SELECT o.placed_at AS happened_at,
       'order'     AS event,
       'Order #' || o.id || ' – ' || o.status || ' – ' || o.total_amount AS detail
FROM   orders o
JOIN   customers c ON c.id = o.customer_id
WHERE  lower(c.email) = 'nadia@mail.com'

UNION ALL

SELECT n.subscribed_at, 'newsletter', 'Subscribed via ' || n.source
FROM   newsletter_subscribers n
WHERE  lower(n.email) = 'nadia@mail.com'

ORDER  BY happened_at;
```

```
      happened_at       |   event    |            detail
------------------------+------------+------------------------------
 2026-10-05 00:00:00+00 | newsletter | Subscribed via popup
 2026-12-02 03:20:00+00 | order      | Order #4 – delivered – 36.00
 2026-12-03 05:00:00+00 | order      | Order #7 – paid – 22.00
```

- Each branch puts **its own** columns into the **same shape** (time, type, description).
- `subscribed_at` is a `date`, `placed_at` a `timestamptz`, so PostgreSQL converts the date to midnight in the session time zone (UTC here).
- `UNION ALL`: an order and a signup can never be "duplicates", so there's no point paying for deduplication.

Activity feeds, audit logs and notification lists are all built this way. (For many sources, a single `events` table may be better. That's a design decision for later.)

### 8.2 Checking two queries return the same result

When you rewrite a query (for speed or readability), how do you **prove** the new one returns the same rows? Use `EXCEPT` **in both directions**:

```sql
(  -- old version: LEFT JOIN anti-join
   SELECT c.id FROM customers c LEFT JOIN orders o ON o.customer_id = c.id WHERE o.id IS NULL
   EXCEPT
   -- new version: NOT EXISTS
   SELECT c.id FROM customers c WHERE NOT EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id)
)
UNION ALL
(
   SELECT c.id FROM customers c WHERE NOT EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id)
   EXCEPT
   SELECT c.id FROM customers c LEFT JOIN orders o ON o.customer_id = c.id WHERE o.id IS NULL
);
-- (0 rows) ✅  nothing in one that isn't in the other
```

**0 rows = same result.** Now try it on Lesson 4.1's `ON` vs `WHERE` pair:

```sql
SELECT c.id FROM customers c
LEFT JOIN orders o ON o.customer_id = c.id AND o.status = 'delivered'
GROUP BY c.id
EXCEPT
SELECT c.id FROM customers c
LEFT JOIN orders o ON o.customer_id = c.id
WHERE o.status = 'delivered'
GROUP BY c.id
ORDER BY 1;
-- 4, 5, 6, 7, 8, 9    ← the 6 customers the WHERE version silently lost
```

This is a great habit for refactoring reports, checking a data migration (old table vs new table), and writing tests for SQL.

> ⚠️ Plain `EXCEPT` ignores **how many times** a row appears. If duplicates matter, use `EXCEPT ALL` in both directions.

---

## 9. EXCEPT vs NOT EXISTS

Both answer "in A but not in B":

```sql
SELECT lower(email) FROM newsletter_subscribers
EXCEPT
SELECT lower(email) FROM customers;
-- jamal, lina.h, sara.b   (3: duplicates removed)

SELECT n.email FROM newsletter_subscribers n
WHERE  NOT EXISTS (SELECT 1 FROM customers c WHERE lower(c.email) = lower(n.email));
-- jamal, jamal, lina.h, sara.b   (4: every matching row, with all its columns available)
```

| | `EXCEPT` | `NOT EXISTS` |
|-|----------|--------------|
| Compares | **Whole rows** (every selected column) | Only the condition you write |
| Extra columns in the output | ❌ They'd become part of the comparison | ✅ `SELECT n.*` and filter on email only |
| Duplicates in A | Removed (unless `EXCEPT ALL`) | Kept |
| NULLs | Treated as equal | Your condition decides (`=` never matches NULL) |
| Best for | Comparing two **lists of values** | Filtering a **table** by "has no match" |

Rule of thumb: **comparing lists → `EXCEPT`. Filtering rows of a table → `NOT EXISTS`.**

---

## 10. Common mistakes

| ❌ Mistake | ✅ Fix |
|-----------|-------|
| `UNION` everywhere "to be safe" | `UNION ALL` unless you really need distinct rows |
| Comparing un-normalized values (case, spaces) | `lower()`, `trim()` in **every** branch |
| `ORDER BY` inside a branch without brackets | One `ORDER BY` at the end, or bracket the branch |
| `ORDER BY lower(col)` after a UNION | Sort by an output column, or wrap the UNION in a subquery |
| Different column order in each branch | Columns match by **position**. Keep the order identical. |
| Using `UNION` where a JOIN is needed (or the other way round) | Same entity, more rows → UNION. More columns about the same row → JOIN. |
| `A EXCEPT B` when you meant `B EXCEPT A` | Say it aloud: "in A but not in B" |
| Mixing UNION and INTERSECT without brackets | Brackets |
| Checking a refactor by eye | `EXCEPT` both ways → 0 rows |

---

## 11. Exercises

Load the lab (`\i labs/newsletter.sql`) after `./seeds/reset.sh`.

**Q1.** Produce the single combined list of unique, lowercased email addresses. How many are there?

**Q2.** Which customers are **also** newsletter subscribers? Show the result with and without `lower()`, and explain the difference.

**Q3.** Which **active** customers should be invited to the newsletter?

**Q4.** Which subscribers should get a "first order" coupon (subscribed, never been a customer)? Write it with `EXCEPT` **and** with `NOT EXISTS`, and explain why the row counts differ.

**Q5.** Build the contact list with sources from section 3 yourself, then filter it to contacts that appear **only** in the newsletter.

**Q6.** Find duplicate newsletter signups two ways: `EXCEPT ALL`, and `GROUP BY … HAVING`.

**Q7.** Build **Rahim's** timeline: his orders (with status and total) and his newsletter signup, oldest first.

**Q8.** Prove, using `EXCEPT` in both directions, that these two queries return the same products:
```sql
SELECT p.id FROM products p LEFT JOIN order_items oi ON oi.product_id = p.id WHERE oi.product_id IS NULL;
SELECT p.id FROM products p WHERE NOT EXISTS (SELECT 1 FROM order_items oi WHERE oi.product_id = p.id);
```

**Q9.** Fix each broken query:
```sql
a) SELECT email, full_name FROM customers UNION SELECT email FROM newsletter_subscribers;
b) SELECT email FROM customers ORDER BY email UNION SELECT email FROM newsletter_subscribers;
c) SELECT id FROM customers UNION SELECT email FROM newsletter_subscribers;
```

**Q10. (Thinking)** A teammate wants "all products with their category name and their tag names" and writes `SELECT … FROM products UNION SELECT … FROM categories UNION SELECT … FROM tags`. Explain why that's the wrong tool, and what the right one is.

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
SELECT lower(email) AS email FROM customers
UNION
SELECT lower(email) FROM newsletter_subscribers
ORDER  BY email;
-- 12 rows
```

**A2.**
```sql
SELECT email FROM customers INTERSECT SELECT email FROM newsletter_subscribers;
-- 3 rows: fatema.k, imran.h, rahim

SELECT lower(email) FROM customers INTERSECT SELECT lower(email) FROM newsletter_subscribers;
-- 4 rows: + nadia
```
The newsletter has `NADIA@mail.com`, which isn't **exactly** equal to `nadia@mail.com`. Set operations compare values exactly, so normalize first.

**A3.**
```sql
SELECT lower(email) FROM customers WHERE is_active
EXCEPT
SELECT lower(email) FROM newsletter_subscribers;
-- karim, mitu, sadia.r, tanvir   (4)
```

**A4.**
```sql
SELECT lower(email) FROM newsletter_subscribers
EXCEPT
SELECT lower(email) FROM customers;
-- 3 rows: jamal, lina.h, sara.b

SELECT n.email, n.source
FROM   newsletter_subscribers n
WHERE  NOT EXISTS (SELECT 1 FROM customers c WHERE lower(c.email) = lower(n.email));
-- 4 rows: jamal (popup), lina.h, sara.b, jamal (instagram)
```
`EXCEPT` removes duplicate rows. `NOT EXISTS` returns every subscriber row with no matching customer, and Jamal has two. For sending coupons you want each person once, so `EXCEPT`, or `NOT EXISTS` + `DISTINCT`. `NOT EXISTS` is the one that can also return **other columns** (source, date) without them affecting the comparison.

**A5.**
```sql
SELECT email, string_agg(DISTINCT source, ', ' ORDER BY source) AS sources
FROM (
    SELECT lower(email) AS email, 'customer' AS source FROM customers
    UNION ALL
    SELECT lower(email), 'newsletter:' || source FROM newsletter_subscribers
) AS contacts
GROUP  BY email
HAVING NOT bool_or(source = 'customer')          -- "no customer record in this group"
ORDER  BY email;
-- jamal@mail.com  | newsletter:instagram, newsletter:popup
-- lina.h@mail.com | newsletter:instagram
-- sara.b@mail.com | newsletter:footer
```
(`bool_or` from Lesson 2.6 is true if *any* row in the group is a customer row.)

**A6.**
```sql
SELECT lower(email) FROM newsletter_subscribers
EXCEPT ALL
SELECT DISTINCT lower(email) FROM newsletter_subscribers;
-- jamal@mail.com

SELECT lower(email) AS email, count(*)
FROM   newsletter_subscribers
GROUP  BY lower(email)
HAVING count(*) > 1;
-- jamal@mail.com | 2
```

**A7.**
```sql
SELECT o.placed_at AS happened_at, 'order' AS event,
       'Order #' || o.id || ' – ' || o.status || ' – ' || o.total_amount AS detail
FROM   orders o JOIN customers c ON c.id = o.customer_id
WHERE  lower(c.email) = 'rahim@mail.com'
UNION ALL
SELECT n.subscribed_at, 'newsletter', 'Subscribed via ' || n.source
FROM   newsletter_subscribers n
WHERE  lower(n.email) = 'rahim@mail.com'
ORDER  BY happened_at;
```
```
      happened_at       |   event    |              detail
------------------------+------------+-----------------------------------
 2026-10-01 00:00:00+00 | newsletter | Subscribed via footer
 2026-12-01 04:15:00+00 | order      | Order #1 – delivered – 25.00
 2026-12-01 10:05:00+00 | order      | Order #3 – delivered – 40.00
 2026-12-04 11:15:00+00 | order      | Order #10 – cancelled – 12.50
```

**A8.**
```sql
(SELECT p.id FROM products p LEFT JOIN order_items oi ON oi.product_id = p.id WHERE oi.product_id IS NULL
 EXCEPT
 SELECT p.id FROM products p WHERE NOT EXISTS (SELECT 1 FROM order_items oi WHERE oi.product_id = p.id))
UNION ALL
(SELECT p.id FROM products p WHERE NOT EXISTS (SELECT 1 FROM order_items oi WHERE oi.product_id = p.id)
 EXCEPT
 SELECT p.id FROM products p LEFT JOIN order_items oi ON oi.product_id = p.id WHERE oi.product_id IS NULL);
-- (0 rows) → identical results ✅
```

**A9.**
```sql
-- a) different column counts → add a placeholder of the same type
SELECT email, full_name  FROM customers
UNION
SELECT email, NULL::text FROM newsletter_subscribers;

-- b) ORDER BY inside the first branch → move it to the end
SELECT email FROM customers
UNION
SELECT email FROM newsletter_subscribers
ORDER  BY email;

-- c) bigint vs text → select the same KIND of value in both branches
SELECT email FROM customers
UNION
SELECT email FROM newsletter_subscribers;
-- (or, if you really want ids as text: SELECT id::text …, though mixing ids with emails makes little sense)
```

**A10.** `UNION` stacks **rows of the same shape** from different sources: more of the same kind of thing. The teammate wants **more columns about the same product** (its category name, its tags), which means following relationships. That's **joins**: `products JOIN categories`, plus `LEFT JOIN product_tags/tags` with `string_agg` to collect the tag names (watch the fan-out from Lesson 4.1). A UNION of products, categories and tags would produce a meaningless mixed list, if the column types even matched.

</details>

---

## Summary

- Set operations **stack** query results. Joins put them **side by side**.
- **`UNION`** removes duplicates, **`UNION ALL`** keeps everything and is faster: default to `UNION ALL`.
- **`INTERSECT`** = in both. **`EXCEPT`** = in the first but not the second (**order matters**).
- Rules: same **number** and compatible **types** of columns, matched **by position**, names from the **first** query, one `ORDER BY`/`LIMIT` at the end (bracket a branch to sort or limit it alone), and `INTERSECT` binds tighter.
- Rows are compared **exactly** and **NULLs count as equal**. Normalize values first. The `ALL` variants keep duplicates.
- Patterns: **label + `UNION ALL` + `GROUP BY`** (merging sources), timelines across tables, and **`EXCEPT` both ways** to prove two queries match.
- **Comparing lists → `EXCEPT`. Filtering a table → `NOT EXISTS`.**

**Next:** [Lesson 4.4: Subqueries](4_subqueries.md). You'll nest queries inside queries: scalar subqueries, `IN`, `EXISTS` / `NOT EXISTS`, correlated subqueries ("products priced above their category's average"), and subqueries in `FROM`. That's the last lesson of Level 1.
