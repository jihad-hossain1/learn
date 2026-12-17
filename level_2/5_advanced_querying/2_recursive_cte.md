# Lesson 5.2: Recursive CTEs

> **Level:** Intermediate → Advanced · **Time:** about 70 minutes · **Needs:** Lesson 5.1 (CTEs), Lesson 4.2 (self joins and the category tree)

## What you'll learn

1. How `WITH RECURSIVE` works: the **anchor**, the **recursive step**, and when it stops
2. Walking a tree **down** (all descendants) and **up** (all ancestors), however deep it is
3. Depth, breadcrumb paths, indented tree output, and correct tree ordering
4. Real ShopNest data: **full referral chains** and **referral networks**
5. "Products in this category **and all its subcategories**"
6. **Cycles**: a real infinite loop, and four ways to protect yourself (including PG 14's `CYCLE` clause)
7. `SEARCH DEPTH FIRST` / `BREADTH FIRST`
8. What the recursive part may not contain

> 🔄 **Reset first:** `./seeds/reset.sh`

---

## 1. The ShopNest problem

Lesson 4.2 hit a wall: self joins handle a **fixed** number of levels. The breadcrumb query had 3 joins, so it could show at most 4 levels. Now:

- Product adds **"Espresso Cups"** under Mugs, a **5th** level.
- The Kitchen page must show products from Kitchen **and every subcategory** below it.
- Marketing wants each customer's **complete referral chain** ("who referred whom, all the way back"), and each founder's **entire network**.

These are all "follow the link **until there are no more links**" problems. That's what `WITH RECURSIVE` is for.

---

## 2. Set up the lab

Create `labs/category_tree.sql`. It's the tree from Lesson 4.2, one level deeper, plus a mapping from ShopNest's real products to tree categories:

```sql
-- labs/category_tree.sql : category hierarchy prototype (Lesson 4.2, now one level deeper)
-- Load in psql with:  \i labs/category_tree.sql   (TEMP: reload in each new session)
DROP TABLE IF EXISTS tree_products;
DROP TABLE IF EXISTS category_tree;

CREATE TEMP TABLE category_tree (
    id        int  PRIMARY KEY,
    name      text NOT NULL,
    parent_id int  REFERENCES category_tree (id)
);
CREATE INDEX ON category_tree (parent_id);

INSERT INTO category_tree VALUES
  (1, 'Home',       NULL),
  (2, 'Kitchen',    1), (3, 'Home Decor', 1), (4, 'Lighting', 1), (5, 'Textiles', 1),
  (6, 'Drinkware',  2), (7, 'Cookware',   2), (8, 'Storage',  2),
  (9, 'Wall Art',   3), (10, 'Rugs',      3),
  (11, 'Lamps',     4), (12, 'Ceiling Lights', 4),
  (13, 'Mugs',      6), (14, 'Glasses',   6),
  (15, 'Espresso Cups', 13);                       -- level 5: deeper than 4.2's query could reach

-- Which leaf category each real ShopNest product belongs to (by SKU)
CREATE TEMP TABLE tree_products (sku text PRIMARY KEY, category_id int NOT NULL REFERENCES category_tree (id));
INSERT INTO tree_products VALUES
  ('KIT-MUG-350', 13), ('KIT-TRAY-BMB', 8), ('KIT-KETL-STL', 7), ('KIT-SPN-SET', 7),
  ('KIT-JAR-GLS', 8),  ('KIT-PAN-CI', 7),
  ('DEC-CLK-WAL', 9),  ('DEC-RUG-JUT', 10), ('DEC-FRM-A4', 9), ('DEC-VAS-TER', 3), ('DEC-MIR-RND', 9),
  ('LGT-LMP-TBL', 11), ('LGT-PND-RTN', 12), ('LGT-LMP-DSK', 11), ('LGT-STR-LED', 4),
  ('TEX-CUS-CTN', 5),  ('TEX-THR-WOL', 5),  ('TEX-NAP-LIN', 5);
```

```
shopnest_dev=> \i labs/category_tree.sql
```

---

## 3. How a recursive CTE works

```sql
WITH RECURSIVE nums AS (
    SELECT 1 AS n                          -- ① anchor: the starting rows
  UNION ALL
    SELECT n + 1 FROM nums WHERE n < 5     -- ② recursive step: refers to nums itself
)
SELECT n FROM nums;
-- 1, 2, 3, 4, 5
```

PostgreSQL runs it like this:

```
step 0: run the anchor                       → {1}            output so far: 1
step 1: run ② on the rows from step 0 {1}    → {2}            output: 1, 2
step 2: run ② on {2}                         → {3}            …
step 3: run ② on {3}                         → {4}
step 4: run ② on {4}                         → {5}
step 5: run ② on {5}: WHERE 5 < 5 fails      → {}  ← no new rows → STOP
result: everything produced along the way
```

Key points:
- **`WITH RECURSIVE`** is required. It applies to the whole `WITH` list, even if only one CTE is recursive.
- **Anchor `UNION ALL` recursive step.** The anchor runs **once**.
- Each round, the recursive step sees **only the rows produced in the previous round** (not the whole result so far).
- It **stops when a round produces no rows**. If that never happens, it runs forever (section 8).

(For plain number sequences, `generate_series` is simpler. Recursion matters for **following links**.)

---

## 4. Walking a tree down: the whole hierarchy

```sql
WITH RECURSIVE tree AS (
    -- anchor: the root(s)
    SELECT id, name, parent_id,
           1           AS depth,
           name::text  AS path,
           ARRAY[name] AS sort_path
    FROM   category_tree
    WHERE  parent_id IS NULL
  UNION ALL
    -- step: the children of the rows found in the previous round
    SELECT c.id, c.name, c.parent_id,
           t.depth + 1,
           t.path || ' > ' || c.name,
           t.sort_path || c.name
    FROM   category_tree c
    JOIN   tree t ON c.parent_id = t.id
)
SELECT repeat('    ', depth - 1) || name AS category, depth, path
FROM   tree
ORDER  BY sort_path;
```

```
           category            | depth |                       path
-------------------------------+-------+---------------------------------------------------
 Home                          |     1 | Home
     Home Decor                |     2 | Home > Home Decor
         Rugs                  |     3 | Home > Home Decor > Rugs
         Wall Art              |     3 | Home > Home Decor > Wall Art
     Kitchen                   |     2 | Home > Kitchen
         Cookware              |     3 | Home > Kitchen > Cookware
         Drinkware             |     3 | Home > Kitchen > Drinkware
             Glasses           |     4 | Home > Kitchen > Drinkware > Glasses
             Mugs              |     4 | Home > Kitchen > Drinkware > Mugs
                 Espresso Cups |     5 | Home > Kitchen > Drinkware > Mugs > Espresso Cups   ← level 5 ✅
         Storage               |     3 | Home > Kitchen > Storage
     Lighting                  |     2 | Home > Lighting
         Ceiling Lights        |     3 | Home > Lighting > Ceiling Lights
         Lamps                 |     3 | Home > Lighting > Lamps
     Textiles                  |     2 | Home > Textiles
(15 rows)
```

The query doesn't know or care how deep the tree is. Add a 6th, 10th or 50th level and it still works.

What each column is for:

| Column | Built how | Used for |
|--------|-----------|---------|
| `depth` | `1`, then `parent depth + 1` | Indentation, "show 2 levels only" (`WHERE depth <= 2`) |
| `path` (text) | parent path `\|\| ' > ' \|\|` name | Breadcrumbs for display |
| `sort_path` (array) | parent array `\|\|` name | **Ordering**: sorting by the array puts every child right under its parent, siblings A to Z |

> Why sort by an **array** and not the text path? Text sorting compares characters, so `' > '` and names that share a prefix can put things in the wrong order. Arrays compare **element by element**, exactly level by level.

### 4.1 Column types must match

The anchor fixes each column's type. The recursive step must produce **the same type**. `name::text` in the anchor makes sure the path column is `text`, matching what `||` produces in the step. If `name` were `varchar(50)`, leaving out the cast gives:

```
ERROR:  recursive query "tree" column 2 has type character varying(50) in non-recursive term
        but type character varying overall
HINT:  Cast the output of the non-recursive term to the correct type.
```

Casting in the anchor (`::text`) is a good habit either way.

---

## 5. Walking a tree up: ancestors (breadcrumbs)

Start at the **leaf** and follow `parent_id` **upwards**:

```sql
WITH RECURSIVE ancestors AS (
    SELECT id, name, parent_id, 0 AS steps_up
    FROM   category_tree
    WHERE  name = 'Espresso Cups'                    -- anchor: where we are
  UNION ALL
    SELECT p.id, p.name, p.parent_id, a.steps_up + 1
    FROM   category_tree p
    JOIN   ancestors a ON p.id = a.parent_id         -- ← note the direction: p is a's PARENT
)
SELECT string_agg(name, ' > ' ORDER BY steps_up DESC) AS breadcrumb
FROM   ancestors;
```

```
                    breadcrumb
---------------------------------------------------
 Home > Kitchen > Drinkware > Mugs > Espresso Cups
```

Compare the join conditions:

| Direction | Join in the recursive step | Reads as |
|-----------|----------------------------|----------|
| **Down** (descendants) | `c.parent_id = t.id` | "rows whose parent is a row I've already found" |
| **Up** (ancestors) | `p.id = a.parent_id` | "the row that a row I've already found points to" |

That's the same direction question as in Lesson 4.2's self joins, now repeated until it stops.

---

## 6. Subtrees: "this category and everything below it"

The Kitchen page should list products in Kitchen **and all its subcategories**. First collect the subtree's ids, then join the products:

```sql
WITH RECURSIVE subtree AS (
    SELECT id FROM category_tree WHERE name = 'Kitchen'
  UNION ALL
    SELECT c.id FROM category_tree c JOIN subtree s ON c.parent_id = s.id
)
SELECT p.name, ct.name AS category, p.price
FROM   subtree s
JOIN   tree_products tp ON tp.category_id = s.id
JOIN   category_tree ct ON ct.id = tp.category_id
JOIN   products p       ON p.sku = tp.sku               -- the REAL ShopNest products
ORDER  BY p.price DESC;
```

```
        name         | category | price
---------------------+----------+-------
 Cast Iron Pan       | Cookware | 59.00
 Steel Kettle        | Cookware | 45.00
 Bamboo Serving Tray | Storage  | 25.00
 Ceramic Mug         | Mugs     | 12.50     ← two levels below Kitchen
 Wooden Spoon Set    | Cookware |  9.99
 Glass Storage Jar   | Storage  |  7.50
```

### 6.1 Product counts for every node, including descendants

Navigation menus often show "Kitchen (6)". You need, for **every** category, all of its descendants. A recursive CTE can build every (ancestor, descendant) pair, which is called a **closure**:

```sql
WITH RECURSIVE closure AS (
    SELECT id AS ancestor_id, id AS descendant_id FROM category_tree     -- each node is its own descendant
  UNION ALL
    SELECT cl.ancestor_id, c.id
    FROM   closure cl
    JOIN   category_tree c ON c.parent_id = cl.descendant_id              -- extend one level down
)
SELECT a.name, count(tp.sku) AS products_in_subtree
FROM   closure cl
JOIN   category_tree a       ON a.id = cl.ancestor_id
LEFT   JOIN tree_products tp ON tp.category_id = cl.descendant_id
GROUP  BY a.id
ORDER  BY a.id;
```

```
      name      | products_in_subtree
----------------+---------------------
 Home           |                  18
 Kitchen        |                   6
 Home Decor     |                   5
 Lighting       |                   4
 Textiles       |                   3
 Drinkware      |                   1
 Cookware       |                   3
 Storage        |                   2
 Wall Art       |                   3
 Rugs           |                   1
 Lamps          |                   2
 Ceiling Lights |                   1
 Mugs           |                   1
 Glasses        |                   0
 Espresso Cups  |                   0
```

> 🏗️ **Design note:** for big, read-heavy trees, some schemas **store** this closure as a real table (a "closure table"), or use the `ltree` extension's materialized paths. Recursive CTEs over a simple `parent_id` are the right starting point. They're fast with an index on `parent_id`.

---

## 7. Real ShopNest data: referral chains

`customers.referred_by_id` (Lesson 3.2) is a tree as well: each customer points to their referrer.

### 7.1 Up: Mitu's complete referral chain

```sql
WITH RECURSIVE chain AS (
    SELECT id, full_name, referred_by_id, 0 AS level
    FROM   customers
    WHERE  email = 'mitu@mail.com'
  UNION ALL
    SELECT r.id, r.full_name, r.referred_by_id, ch.level + 1
    FROM   customers r
    JOIN   chain ch ON r.id = ch.referred_by_id
)
SELECT level, full_name FROM chain ORDER BY level;
```

```
 level |   full_name
-------+---------------
     0 | Mitu Akter
     1 | Fatema Khatun
     2 | Nadia Islam
     3 | Rahim Uddin       ← the original referrer
```

Lesson 4.2 needed a separate join per level. This finds the whole chain, however long.

### 7.2 Down: Rahim's whole network

```sql
WITH RECURSIVE network AS (
    SELECT id, full_name, 0 AS generation, ARRAY[full_name] AS path
    FROM   customers
    WHERE  email = 'rahim@mail.com'
  UNION ALL
    SELECT c.id, c.full_name, n.generation + 1, n.path || c.full_name
    FROM   customers c
    JOIN   network n ON c.referred_by_id = n.id
)
SELECT generation,
       repeat('  ', generation) || full_name AS member,
       array_to_string(path, ' → ')          AS chain
FROM   network
ORDER  BY path;
```

```
 generation |      member       |                         chain
------------+-------------------+--------------------------------------------------------
          0 | Rahim Uddin       | Rahim Uddin
          1 |   Nadia Islam     | Rahim Uddin → Nadia Islam
          2 |     Fatema Khatun | Rahim Uddin → Nadia Islam → Fatema Khatun
          3 |       Mitu Akter  | Rahim Uddin → Nadia Islam → Fatema Khatun → Mitu Akter
          2 |     Imran Hossain | Rahim Uddin → Nadia Islam → Imran Hossain
```

### 7.3 Every founder's network size and revenue

Combine recursion with "aggregate first, then join" (Lessons 4.2 and 5.1):

```sql
WITH RECURSIVE network AS (
    SELECT id AS root_id, id AS member_id
    FROM   customers
    WHERE  referred_by_id IS NULL                    -- founders: nobody referred them
  UNION ALL
    SELECT n.root_id, c.id
    FROM   customers c
    JOIN   network n ON c.referred_by_id = n.member_id
),
spend AS (
    SELECT customer_id, sum(total_amount) AS total
    FROM   orders
    WHERE  status <> 'cancelled'
    GROUP  BY customer_id
)
SELECT r.full_name                     AS root,
       count(*) - 1                    AS referred_downline,
       coalesce(sum(s.total), 0)       AS network_revenue
FROM   network n
JOIN   customers r  ON r.id = n.root_id
LEFT   JOIN spend s ON s.customer_id = n.member_id
GROUP  BY r.id
ORDER  BY referred_downline DESC, r.full_name;
```

```
      root      | referred_downline | network_revenue
----------------+-------------------+-----------------
 Rahim Uddin    |                 4 |          352.99
 Arif Chowdhury |                 1 |           59.96
 Karim Ahmed    |                 0 |           70.00
 Sadia Rahman   |                 0 |           49.95
```

Rahim's referrals brought in 352.99 of revenue, including his own orders. Arif never bought anything, but the customer he referred (Tanvir) spent 59.96.

---

## 8. ⚠️ Cycles: the infinite loop

What if the data loops? Rahim → Nadia → Fatema → Mitu → **Rahim**? The CHECK from Lesson 3.3 only blocks customers referring **themselves** directly, so a longer loop is possible. Create one, inside a transaction:

```sql
BEGIN;
UPDATE customers
SET    referred_by_id = (SELECT id FROM customers WHERE email = 'mitu@mail.com')
WHERE  email = 'rahim@mail.com';

SET LOCAL statement_timeout = '2s';             -- a safety net for the demo

WITH RECURSIVE chain AS (
    SELECT id, full_name, referred_by_id, 0 AS level FROM customers WHERE email = 'mitu@mail.com'
  UNION ALL
    SELECT r.id, r.full_name, r.referred_by_id, ch.level + 1
    FROM   customers r JOIN chain ch ON r.id = ch.referred_by_id
)
SELECT count(*) FROM chain;
-- ERROR:  canceling statement due to statement timeout      ← it would never have finished
ROLLBACK;
```

Every round produces a new row (Mitu → Fatema → Nadia → Rahim → Mitu → …), so the "no new rows" stopping condition is **never** reached. On a server without a timeout, it runs until it fills the disk with temporary data or someone kills it.

Here are four ways to protect against it. (Re-create the cycle with `BEGIN; UPDATE …;` before each one, and `ROLLBACK` at the end.)

### 8.1 A depth limit

```sql
WITH RECURSIVE chain AS (
    SELECT id, full_name, referred_by_id, 0 AS level FROM customers WHERE email = 'mitu@mail.com'
  UNION ALL
    SELECT r.id, r.full_name, r.referred_by_id, ch.level + 1
    FROM   customers r JOIN chain ch ON r.id = ch.referred_by_id
    WHERE  ch.level < 6                                    -- ← stop after 6 steps
)
SELECT level, full_name FROM chain;
--  0 Mitu, 1 Fatema, 2 Nadia, 3 Rahim, 4 Mitu, 5 Fatema, 6 Nadia     ← terminates, but repeats people
```

It's simple and always terminates, but it **doesn't detect** the cycle, and you have to choose a limit.

### 8.2 Track the path in an array

```sql
WITH RECURSIVE chain AS (
    SELECT id, full_name, referred_by_id, ARRAY[id] AS visited, false AS is_cycle
    FROM   customers WHERE email = 'mitu@mail.com'
  UNION ALL
    SELECT r.id, r.full_name, r.referred_by_id,
           ch.visited || r.id,
           r.id = ANY (ch.visited)                         -- seen before?
    FROM   customers r JOIN chain ch ON r.id = ch.referred_by_id
    WHERE  NOT ch.is_cycle                                 -- stop expanding after a repeat
)
SELECT full_name, visited, is_cycle FROM chain;
```

```
   full_name   |   visited   | is_cycle
---------------+-------------+----------
 Mitu Akter    | {8}         | f
 Fatema Khatun | {8,4}       | f
 Nadia Islam   | {8,4,3}     | f
 Rahim Uddin   | {8,4,3,1}   | f
 Mitu Akter    | {8,4,3,1,8} | t        ← cycle detected, recursion stops
```

This works in every PostgreSQL version and tells you **where** the loop is.

### 8.3 The `CYCLE` clause (PG 14+): the same thing, built in

```sql
WITH RECURSIVE chain AS (
    SELECT id, full_name, referred_by_id FROM customers WHERE email = 'mitu@mail.com'
  UNION ALL
    SELECT r.id, r.full_name, r.referred_by_id
    FROM   customers r JOIN chain ch ON r.id = ch.referred_by_id
)
CYCLE id SET is_cycle USING path           -- ← PostgreSQL tracks ids and flags the repeat
SELECT full_name, is_cycle, path FROM chain;
```

```
   full_name   | is_cycle |         path
---------------+----------+-----------------------
 Mitu Akter    | f        | {(8)}
 Fatema Khatun | f        | {(8),(4)}
 Nadia Islam   | f        | {(8),(4),(3)}
 Rahim Uddin   | f        | {(8),(4),(3),(1)}
 Mitu Akter    | t        | {(8),(4),(3),(1),(8)}
```

`CYCLE id SET is_cycle USING path` adds two columns, the flag and the visited path, and stops automatically.

### 8.4 `UNION` instead of `UNION ALL`

```sql
WITH RECURSIVE chain AS (
    SELECT id, full_name, referred_by_id FROM customers WHERE email = 'mitu@mail.com'
  UNION                                                    -- ← discards rows already produced
    SELECT r.id, r.full_name, r.referred_by_id
    FROM   customers r JOIN chain ch ON r.id = ch.referred_by_id
)
SELECT full_name FROM chain;
-- Mitu, Fatema, Nadia, Rahim     (stops: the next Mitu row is a duplicate)
```

It only works when the repeated rows are **exactly identical**. Add a `level` column and every row is different (level 4 ≠ level 0), so the loop runs forever again. **Prefer 8.2 or 8.3.**

### Finding every cycle in the data

```sql
-- (with the cycle created as above)
WITH RECURSIVE walk AS (
    SELECT id AS start_id, referred_by_id AS next_id, 1 AS steps
    FROM   customers WHERE referred_by_id IS NOT NULL
  UNION ALL
    SELECT w.start_id, c.referred_by_id, w.steps + 1
    FROM   walk w JOIN customers c ON c.id = w.next_id
    WHERE  c.referred_by_id IS NOT NULL
      AND  w.next_id <> w.start_id
      AND  w.steps < 100
)
SELECT DISTINCT c.full_name
FROM   walk w JOIN customers c ON c.id = w.start_id
WHERE  w.next_id = w.start_id;           -- walked back to where we started
-- Fatema Khatun, Mitu Akter, Nadia Islam, Rahim Uddin
```

> 🛡️ **Better still, prevent cycles when data is written.** A CHECK can't look at other rows (Lesson 3.3), so this needs a **trigger** that walks up from the new referrer and rejects the change if it reaches the row being updated (Lesson 8.3). Until then, write recursive queries over user-editable links defensively.

---

## 9. SEARCH DEPTH FIRST / BREADTH FIRST (PG 14+)

The output order of a recursive CTE isn't defined. You built a `sort_path` array for tree order in section 4. PG 14 can build it for you:

```sql
WITH RECURSIVE tree AS (
    SELECT id, name, parent_id FROM category_tree WHERE parent_id IS NULL
  UNION ALL
    SELECT c.id, c.name, c.parent_id FROM category_tree c JOIN tree t ON c.parent_id = t.id
)
SEARCH DEPTH FIRST BY name SET ordercol
SELECT name FROM tree ORDER BY ordercol;
-- Home, Home Decor, Rugs, Wall Art, Kitchen, Cookware, …    (each branch fully, like a file explorer)
```

```sql
… SEARCH BREADTH FIRST BY name SET ordercol
SELECT name FROM tree ORDER BY ordercol;
-- Home, Home Decor, Kitchen, Lighting, Textiles, Ceiling Lights, …   (level by level)
```

| Order | Looks like | Use for |
|-------|-----------|---------|
| Depth first | A folder tree, an indented menu | Displaying hierarchies |
| Breadth first | One level at a time | "Direct reports first", nearest relations first |

---

## 10. What the recursive part may not contain

```sql
WITH RECURSIVE t AS (SELECT 1 AS n UNION ALL SELECT count(*)::int FROM t WHERE n < 3) SELECT * FROM t;
-- ERROR:  aggregate functions are not allowed in a recursive query's recursive term

WITH RECURSIVE t AS (SELECT 1 AS n UNION ALL SELECT n + 1 FROM t WHERE n < 3 LIMIT 1) SELECT * FROM t;
-- ERROR:  LIMIT in a recursive query is not implemented
```

The recursive step also can't use `GROUP BY`, `DISTINCT`, window functions, or refer to the CTE more than once (e.g. in a subquery as well as the join). **Do aggregation in the final `SELECT`**, outside the recursion, as sections 6.1 and 7.3 did.

A curiosity: a `LIMIT` on the **outer** query can stop an otherwise infinite recursion, because PostgreSQL only produces rows as they're requested:

```sql
WITH RECURSIVE t AS (SELECT 1 AS n UNION ALL SELECT n + 1 FROM t)   -- no stopping condition!
SELECT * FROM t LIMIT 5;    -- 1..5, then stops
```

Don't rely on this. Add `ORDER BY` or an aggregate and it runs forever. Always write a real stopping condition.

---

## 11. Performance notes

- Each round joins the new rows to the table by `parent_id` / `referred_by_id`, so **index those columns** (we did: `category_tree (parent_id)`, and `customers_referred_by_id_idx` from migration 003).
- Recursive CTEs are always **materialized** (Lesson 5.1), with no inlining.
- Filter **as early as possible**: start from a specific node in the anchor (`WHERE name = 'Kitchen'`) instead of building the whole tree and filtering at the end.

---

## 12. Common mistakes

| ❌ Mistake | ✅ Fix |
|-----------|-------|
| Forgetting `RECURSIVE` | `WITH RECURSIVE …` (once, at the start) |
| Join direction reversed (getting ancestors instead of descendants) | Down: `child.parent_id = found.id`. Up: `parent.id = found.parent_id`. |
| No stopping condition | Make sure each round can produce **no rows** eventually |
| Trusting data to have no cycles | Use the `CYCLE` clause or a path array, plus a depth limit for safety |
| Using `UNION` as cycle protection with a level or path column | Rows always differ, so it doesn't protect you |
| Type mismatch between anchor and step | Cast in the anchor (`name::text`) |
| Aggregating or `LIMIT` inside the recursive step | Aggregate in the final `SELECT` |
| Ordering a tree by the text path | Order by an **array** path, or `SEARCH DEPTH FIRST` |
| Building the whole tree, then filtering | Filter in the **anchor** |
| No index on the parent column | Index it |

---

## 13. Exercises

Load the lab (`\i labs/category_tree.sql`) after `./seeds/reset.sh`.

**Q1.** With a recursive CTE (not `generate_series`), produce the numbers 1 to 10 alongside their squares.

**Q2.** Print the indented tree **starting from Kitchen** (Kitchen at depth 1), in correct tree order.

**Q3.** Produce the breadcrumb string for **Ceiling Lights**.

**Q4.** List every real product that would appear on the **Home Decor** page (Home Decor and all subcategories), with its tree category, most expensive first.

**Q5.** What's the **maximum depth** of the tree, and which categories are at that depth?

**Q6.** Show **Imran's** complete referral chain upwards, with levels.

**Q7.** Show **Nadia's** entire downline (people she referred, people *they* referred, …), with the generation number, but **not** Nadia herself.

**Q8.** Inside a transaction, create a cycle by making **Rahim** referred by **Imran**. Write a query using the **`CYCLE` clause** that walks up from Imran and shows where the cycle is detected. Then roll back.

**Q9.** Write a "safe" upward referral-chain query that stops at a cycle **and** never goes deeper than 20 levels, using a path array (no `CYCLE` clause). Test it with and without the cycle from Q8.

**Q10. (Thinking)** Why doesn't `UNION` (instead of `UNION ALL`) protect the query in section 7.1 from a cycle, while it does protect the simpler query in section 8.4?

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
WITH RECURSIVE nums AS (
    SELECT 1 AS n
  UNION ALL
    SELECT n + 1 FROM nums WHERE n < 10
)
SELECT n, n * n AS square FROM nums;
-- 1|1, 2|4, 3|9, … 10|100
```

**A2.**
```sql
WITH RECURSIVE tree AS (
    SELECT id, name, 1 AS depth, ARRAY[name] AS sort_path
    FROM   category_tree WHERE name = 'Kitchen'
  UNION ALL
    SELECT c.id, c.name, t.depth + 1, t.sort_path || c.name
    FROM   category_tree c JOIN tree t ON c.parent_id = t.id
)
SELECT repeat('    ', depth - 1) || name AS category
FROM   tree ORDER BY sort_path;
```
```
 Kitchen
     Cookware
     Drinkware
         Glasses
         Mugs
             Espresso Cups
     Storage
```

**A3.**
```sql
WITH RECURSIVE ancestors AS (
    SELECT id, name, parent_id, 0 AS steps_up FROM category_tree WHERE name = 'Ceiling Lights'
  UNION ALL
    SELECT p.id, p.name, p.parent_id, a.steps_up + 1
    FROM   category_tree p JOIN ancestors a ON p.id = a.parent_id
)
SELECT string_agg(name, ' > ' ORDER BY steps_up DESC) FROM ancestors;
-- Home > Lighting > Ceiling Lights
```

**A4.**
```sql
WITH RECURSIVE subtree AS (
    SELECT id FROM category_tree WHERE name = 'Home Decor'
  UNION ALL
    SELECT c.id FROM category_tree c JOIN subtree s ON c.parent_id = s.id
)
SELECT p.name, ct.name AS category, p.price
FROM   subtree s
JOIN   tree_products tp ON tp.category_id = s.id
JOIN   category_tree ct ON ct.id = tp.category_id
JOIN   products p       ON p.sku = tp.sku
ORDER  BY p.price DESC;
```
```
      name       |  category  | price
-----------------+------------+-------
 Jute Rug        | Rugs       | 89.00
 Round Mirror    | Wall Art   | 64.50
 Wall Clock      | Wall Art   | 35.99
 Terracotta Vase | Home Decor | 22.00
 Photo Frame     | Wall Art   |  9.99
```
(The Terracotta Vase sits directly in Home Decor. The anchor row includes the starting category itself.)

**A5.**
```sql
WITH RECURSIVE tree AS (
    SELECT id, name, 1 AS depth FROM category_tree WHERE parent_id IS NULL
  UNION ALL
    SELECT c.id, c.name, t.depth + 1 FROM category_tree c JOIN tree t ON c.parent_id = t.id
)
SELECT depth, name FROM tree
WHERE  depth = (SELECT max(depth) FROM tree);
--  5 | Espresso Cups
```
(The CTE is referenced twice, in the `FROM` and in the subquery. That's fine in the **outer** query. Only the recursive step itself may reference it just once.)

**A6.**
```sql
WITH RECURSIVE chain AS (
    SELECT id, full_name, referred_by_id, 0 AS level FROM customers WHERE email = 'imran.h@mail.com'
  UNION ALL
    SELECT r.id, r.full_name, r.referred_by_id, ch.level + 1
    FROM   customers r JOIN chain ch ON r.id = ch.referred_by_id
)
SELECT level, full_name FROM chain ORDER BY level;
--  0 Imran Hossain
--  1 Nadia Islam
--  2 Rahim Uddin
```

**A7.**
```sql
WITH RECURSIVE downline AS (
    SELECT id, full_name, 0 AS generation FROM customers WHERE email = 'nadia@mail.com'
  UNION ALL
    SELECT c.id, c.full_name, d.generation + 1
    FROM   customers c JOIN downline d ON c.referred_by_id = d.id
)
SELECT generation, full_name FROM downline
WHERE  generation > 0
ORDER  BY generation, full_name;
--  1 Fatema Khatun
--  1 Imran Hossain
--  2 Mitu Akter
```

**A8.**
```sql
BEGIN;
UPDATE customers
SET    referred_by_id = (SELECT id FROM customers WHERE email = 'imran.h@mail.com')
WHERE  email = 'rahim@mail.com';

WITH RECURSIVE chain AS (
    SELECT id, full_name, referred_by_id FROM customers WHERE email = 'imran.h@mail.com'
  UNION ALL
    SELECT r.id, r.full_name, r.referred_by_id
    FROM   customers r JOIN chain ch ON r.id = ch.referred_by_id
)
CYCLE id SET is_cycle USING path
SELECT full_name, is_cycle, path FROM chain;
--  Imran Hossain | f | {(9)}
--  Nadia Islam   | f | {(9),(3)}
--  Rahim Uddin   | f | {(9),(3),(1)}
--  Imran Hossain | t | {(9),(3),(1),(9)}      ← back to Imran: cycle
ROLLBACK;
```

**A9.**
```sql
WITH RECURSIVE chain AS (
    SELECT id, full_name, referred_by_id, ARRAY[id] AS visited, false AS is_cycle, 0 AS level
    FROM   customers WHERE email = 'imran.h@mail.com'
  UNION ALL
    SELECT r.id, r.full_name, r.referred_by_id,
           ch.visited || r.id,
           r.id = ANY (ch.visited),
           ch.level + 1
    FROM   customers r JOIN chain ch ON r.id = ch.referred_by_id
    WHERE  NOT ch.is_cycle
      AND  ch.level < 20
)
SELECT level, full_name, is_cycle FROM chain ORDER BY level;
```
Without the cycle: Imran, Nadia, Rahim (3 rows, all `f`). With the cycle from Q8: 4 rows, and the last one (Imran again) has `is_cycle = t`.

**A10.** `UNION` removes rows that are **identical in every column**. Section 7.1's rows include `level`, so when the loop comes back to Mitu, her new row has `level = 4`, not `0`. It's a **different** row, it isn't removed, and the recursion continues for ever. Section 8.4's rows contain only `(id, full_name, referred_by_id)`, which **is** identical the second time round, so `UNION` throws it away and the round produces no new rows. Any path or depth column defeats `UNION`'s protection, which is why `CYCLE` or a path array is the reliable method.

</details>

---

## Summary

- `WITH RECURSIVE` = **anchor** `UNION ALL` **recursive step**. Each round processes only the previous round's new rows, and it **stops when a round adds nothing**.
- **Down** a tree: `child.parent_id = found.id`. **Up**: `parent.id = found.parent_id`. It works at **any depth**.
- Build `depth`, a text `path` (breadcrumbs) and an **array path** (for correct tree **ordering**), or use **`SEARCH DEPTH/BREADTH FIRST`** (PG 14+).
- **Subtrees** ("this category and everything below") and **closures** (all ancestor/descendant pairs) give menu counts and category pages.
- On ShopNest: full **referral chains** upwards and **networks** downwards, with revenue per founder.
- **Cycles** loop for ever. Protect with **`CYCLE … SET … USING`** (PG 14+) or a path array, plus a **depth limit**. `UNION` only helps when repeated rows are identical.
- No aggregates, `LIMIT`, `DISTINCT` or window functions in the recursive step. Aggregate in the final query. Cast types in the anchor, and index the parent column.

**Next:** [Lesson 5.3: Window Functions](3_window_functions.md). `ROW_NUMBER`, `RANK`, `LAG`/`LEAD` and running totals: top 3 products per category, order-to-order gaps, and month-over-month growth, all without collapsing rows the way `GROUP BY` does.
