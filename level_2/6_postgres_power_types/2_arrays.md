# Lesson 6.2: Arrays

> **Level:** Intermediate · **Time:** about 75 minutes · **Needs:** Lessons 3.4 (junction tables), 4.4 (subqueries, LATERAL), 6.1 (JSONB)

## What you'll learn

1. **Array basics:** `text[]`, writing arrays, **1-based** indexing, slices
2. **Empty array vs NULL**, and why `array_length('{}', 1)` isn't 0
3. **`= ANY` / `<> ALL`**, and the NULL trap (it's `NOT IN` again)
4. **Set operators:** `@>`, `<@`, `&&`, and why `=` cares about order
5. **Changing arrays:** `||`, `array_append`, `array_remove`, `array_replace`, and the "malformed array literal" trap
6. **`unnest`** (array → rows) and **`array_agg` / `ARRAY(…)`** (rows → array)
7. The two most useful app patterns: **`WHERE id = ANY($1)`** and **bulk updates with `unnest`**
8. **Array column vs junction table:** when each is the right design
9. **GIN indexes** on arrays, and which operators can use them

> 🔄 This lesson adds **migration 007** and **seed 005** (section 0). After that, `./seeds/reset.sh` works as before.

---

## 0. Setup: migration 007 and seed 005

Each product page shows a **gallery**: a cover image, then more photos, **in a fixed order** chosen by the product team, at most 8. Create `migrations/007_product_images.sql`:

```sql
-- migrations/007_product_images.sql
-- Ordered image gallery: element 1 is the cover photo.
ALTER TABLE shop.products
    ADD COLUMN image_paths text[] NOT NULL DEFAULT '{}';

ALTER TABLE shop.products
    ADD CONSTRAINT products_image_paths_chk
    CHECK (cardinality(image_paths) <= 8                -- at most 8 images
           AND array_position(image_paths, NULL) IS NULL);  -- no NULL elements
```

```bash
psql -h localhost -U shopnest_app -d shopnest_dev \
     -v ON_ERROR_STOP=1 -1 -f migrations/007_product_images.sql
```

Then create `seeds/005_seed_images.sql`:

```sql
-- seeds/005_seed_images.sql
UPDATE shop.products AS p
SET    image_paths = v.paths
FROM  (VALUES
  ('KIT-MUG-350',  ARRAY['mug-front.jpg', 'mug-side.jpg', 'mug-colors.jpg']),
  ('KIT-TRAY-BMB', ARRAY['tray-top.jpg', 'tray-angle.jpg']),
  ('KIT-KETL-STL', ARRAY['kettle-front.jpg']),
  ('DEC-CLK-WAL',  ARRAY['clock-front.jpg', 'clock-wall.jpg']),
  ('DEC-RUG-JUT',  ARRAY['rug-room.jpg']),
  ('LGT-LMP-TBL',  ARRAY['lamp-off.jpg', 'lamp-on.jpg', 'lamp-detail.jpg']),
  ('LGT-PND-RTN',  ARRAY['pendant-room.jpg', 'pendant-close.jpg']),
  ('TEX-CUS-CTN',  ARRAY['cushion-ivory.jpg', 'cushion-rust.jpg']),
  ('TEX-THR-WOL',  ARRAY['throw-sofa.jpg'])
) AS v(sku, paths)
WHERE  p.sku = v.sku;
```

```bash
./seeds/reset.sh
```

Unlike the `'{…}'` strings in Lesson 6.1's seed, `ARRAY[...]` has a type of its own (`text[]`), so no cast is needed here. The other 9 products keep the default `'{}'`.

> 🧭 **Why an array here, when Lesson 3.4 used a junction table for tags?** The images belong to **one product only**, are always read **together and in order**, are few, and nothing else references them. That's exactly when an array is a good fit. Section 9 compares the two designs properly.

---

## 1. The ShopNest problems

| Request | Array tool |
|---|---|
| "Show each product's cover photo" | `image_paths[1]` |
| "Which published products have no photos?" | `image_paths = '{}'` |
| "Move this photo to the front" / "delete this photo" | `array_prepend`, `array_remove` |
| The app sends a list of 50 product IDs to load | `WHERE id = ANY($1)` |
| The admin edits 200 prices and saves them in one go | `UPDATE … FROM unnest($1, $2)` |
| "Each customer's orders, newest first, in one column" | `array_agg(id ORDER BY placed_at DESC)` |
| "Products sharing tags with this one" | `&&`, `unnest`, `INTERSECT` |

---

## 2. Array basics

Any type can be made into an array by adding `[]`: `text[]`, `bigint[]`, `numeric[]`, `date[]`, and so on. There are two ways to write one:

```sql
SELECT ARRAY['eco', 'gift']   AS ctor,       -- constructor: typed from its elements
       '{eco,gift}'::text[]   AS literal,    -- string literal: needs a cast or a known context
       pg_typeof(ARRAY[1,2,3]) AS t;
```

```
    ctor    |  literal   |     t
------------+------------+-----------
 {eco,gift} | {eco,gift} | integer[]
```

psql always **prints** arrays as `{…}`. **Prefer `ARRAY[...]` in hand-written SQL.** The literal form has quoting rules you'll trip over:

```sql
SELECT '{"Home Decor", "a,b", "say \"hi\"", NULL, "NULL"}'::text[] AS tricky;
```

```
                    tricky
-----------------------------------------------
 {"Home Decor","a,b","say \"hi\"",NULL,"NULL"}
```

That's 5 elements: values with spaces, commas or quotes must be double-quoted, a bare `NULL` is a **real NULL**, and `"NULL"` is the four-letter **string**. (From an app you pass a JavaScript array as a parameter and the driver handles all of this, as section 7 shows.)

An empty array needs a type:

```sql
SELECT ARRAY[];
-- ERROR:  cannot determine type of empty array
-- HINT:  Explicitly cast to the desired type, for example ARRAY[]::integer[].
SELECT ARRAY[]::text[];     -- {}      (or '{}'::text[])
```

### Indexing and slices: arrays start at **1**

```sql
SELECT sku, image_paths,
       image_paths[1]                         AS cover,
       image_paths[0]                         AS zero,
       image_paths[99]                        AS ninetynine,
       image_paths[2:3]                       AS rest,
       image_paths[cardinality(image_paths)]  AS last
FROM   products WHERE id IN (1, 3, 4) ORDER BY id;
```

```
     sku      |                 image_paths                 |      cover       | zero | ninetynine |             rest              |       last
--------------+---------------------------------------------+------------------+------+------------+-------------------------------+------------------
 KIT-MUG-350  | {mug-front.jpg,mug-side.jpg,mug-colors.jpg} | mug-front.jpg    | ∅    | ∅          | {mug-side.jpg,mug-colors.jpg} | mug-colors.jpg
 KIT-KETL-STL | {kettle-front.jpg}                          | kettle-front.jpg | ∅    | ∅          | {}                            | kettle-front.jpg
 KIT-SPN-SET  | {}                                          | ∅                | ∅    | ∅          | {}                            | ∅
```

- **`[1]` is the first element.** JSON arrays (Lesson 6.1) and JavaScript start at 0, but PostgreSQL arrays start at 1. `[0]` isn't an error: it's just NULL, which makes off-by-one bugs **silent**.
- Indexes past the end give **NULL**, and slices past the end give **fewer elements** (or `{}`). Nothing ever raises an error.
- Slices can be open-ended: `arr[2:]` (from the 2nd to the end), `arr[:2]` (the first two).
- There's **no negative indexing**: for the last element use `arr[cardinality(arr)]`.

> 🔬 Arrays can technically have other lower bounds: `'[0:2]={a,b,c}'::text[]` is a valid array where `[1]` is `b`. You'll almost never see one, but if `[1]` gives a surprising answer, check `array_lower(arr, 1)`.

---

## 3. Empty array vs NULL, and the `array_length` trap

```sql
SELECT sku,
       cardinality(image_paths)                     AS card,
       array_length(image_paths, 1)                 AS len,
       coalesce(array_length(image_paths, 1), 0)    AS len0
FROM   products WHERE id IN (1, 4) ORDER BY id;
```

```
     sku     | card | len | len0
-------------+------+-----+------
 KIT-MUG-350 |    3 |   3 |    3
 KIT-SPN-SET |    0 |   ∅ |    0
```

**`array_length('{}', 1)` is NULL, not 0**, because an empty array has *no* dimension 1. So this "find products without images" query is wrong:

```sql
SELECT count(*) FILTER (WHERE array_length(image_paths, 1) = 0) AS len_eq_0,
       count(*) FILTER (WHERE cardinality(image_paths) = 0)      AS card_eq_0,
       count(*) FILTER (WHERE image_paths = '{}')                AS eq_empty
FROM   products;
```

```
 len_eq_0 | card_eq_0 | eq_empty
----------+-----------+----------
        0 |         9 |        9
```

**Use `cardinality(arr)`** (total number of elements, 0 for empty) **or `arr = '{}'`**.

Empty and NULL are also different things:

| | `'{}'::text[]` (empty) | `NULL::text[]` |
|---|---|---|
| Meaning | "no images" | "unknown" |
| `IS NULL` | false | true |
| `cardinality(…)` | 0 | NULL |
| `'x' = ANY (…)` | false | NULL |

That's why migration 007 uses `NOT NULL DEFAULT '{}'`: **one** way to say "none", so queries don't have to handle both.

The content team's report, "published products with no photos":

```sql
SELECT id, sku FROM products WHERE image_paths = '{}' AND is_published ORDER BY id;
```

```
 id |     sku
----+-------------
  4 | KIT-SPN-SET
  5 | KIT-JAR-GLS
  9 | DEC-FRM-A4
 10 | DEC-VAS-TER
 14 | LGT-LMP-DSK
 15 | LGT-STR-LED
```

---

## 4. `ANY` and `ALL`

`value op ANY (array)` is true if the comparison holds for **at least one** element, and `value op ALL (array)` is true if it holds for **every** element:

```sql
-- Which product uses this photo?
SELECT id, sku FROM products WHERE 'lamp-on.jpg' = ANY (image_paths);
-- 12 | LGT-LMP-TBL

-- A list of IDs
SELECT id, sku, price FROM products WHERE id = ANY ('{3, 7, 12}'::bigint[]) ORDER BY id;
--  3 | KIT-KETL-STL | 45.00
--  7 | DEC-CLK-WAL  | 35.99
-- 12 | LGT-LMP-TBL  | 40.00

-- More expensive than every price in the list
SELECT id, sku, price FROM products WHERE price > ALL (ARRAY[40, 50, 60]) ORDER BY id;
--  8 | DEC-RUG-JUT |  89.00
-- 11 | DEC-MIR-RND |  64.50
-- 13 | LGT-PND-RTN | 129.00
```

In fact, `IN (…)` with a list of values **is** `= ANY` internally. Look at the plan:

```sql
EXPLAIN (COSTS OFF) SELECT sku FROM products WHERE id IN (1, 2, 3);
```

```
 Seq Scan on products
   Filter: (id = ANY ('{1,2,3}'::bigint[]))
```

### ⚠️ The NULL trap: `<> ALL` is `NOT IN` in disguise

```sql
SELECT 3 <> ALL ('{1,2}'::int[])      AS a,
       3 <> ALL ('{1,2,NULL}'::int[]) AS b,
       3 = ANY ('{1,2,NULL}'::int[])  AS c,
       1 = ANY ('{1,2,NULL}'::int[])  AS d;
```

```
 a | b | c | d
---+---+---+---
 t | ∅ | ∅ | t
```

`3 <> NULL` is unknown, so "3 differs from **all** elements" is unknown. This is the exact trap from Lesson 4.4, where `NOT IN` returned nothing because `referred_by_id` contains NULLs:

```sql
-- "Customers who never referred anyone"
SELECT id, full_name FROM customers
WHERE  id <> ALL (ARRAY(SELECT referred_by_id FROM customers))
ORDER  BY id;
-- (0 rows)    ← wrong!

SELECT id, full_name FROM customers
WHERE  id <> ALL (ARRAY(SELECT referred_by_id FROM customers WHERE referred_by_id IS NOT NULL))
ORDER  BY id;
```

```
 id |   full_name
----+---------------
  2 | Karim Ahmed
  5 | Tanvir Hasan
  6 | Sadia Rahman
  8 | Mitu Akter
  9 | Imran Hossain
```

That's why migration 007 forbids NULL **elements**. Also note the edge cases with an **empty** array: `x = ANY ('{}')` is **false** and `x <> ALL ('{}')` is **true**. Both make sense, but remember them when an app sends an empty list.

---

## 5. Comparing arrays as sets: `@>`, `<@`, `&&`

```sql
SELECT '{a,b,c}'::text[] @> '{c,a}'  AS contains,    -- left has all of right's elements
       '{a}'::text[]     <@ '{a,b}'  AS contained,   -- left's elements are all in right
       '{a,b}'::text[]   && '{b,z}'  AS overlaps,    -- at least one element in common
       '{a,b}'::text[]   =  '{b,a}'  AS eq,          -- = compares element by element, IN ORDER
       '{a,a,b}'::text[] @> '{a,b}' AND '{a,b}'::text[] @> '{a,a,b}' AS same_set;
```

```
 contains | contained | overlaps | eq | same_set
----------+-----------+-----------+----+----------
 t        | t         | t         | f  | t
```

- `=` treats arrays as **lists**: order matters, and `{a,b} = {b,a}` is false.
- `@>`, `<@` and `&&` treat them as **sets**: order and duplicates are ignored.
- To ask "same set of elements?", check `@>` both ways.

The types must match exactly:

```sql
SELECT ARRAY[1,2]::int[] @> ARRAY[1]::bigint[];
-- ERROR:  operator does not exist: integer[] @> bigint[]
```

`= ANY` is more forgiving (`1::bigint = ANY (ARRAY[1,2]::int[])` works). With `@>` and `&&`, cast so that both sides have the same element type, for example `$1::bigint[]`.

---

## 6. Changing arrays

| Tool | Result |
|---|---|
| `array_append(arr, x)` / `arr \|\| x::type` | add to the end |
| `array_prepend(x, arr)` / `x::type \|\| arr` | add to the front |
| `arr1 \|\| arr2` / `array_cat` | concatenate |
| `array_remove(arr, x)` | remove **every** element equal to `x` |
| `array_replace(arr, x, y)` | replace every `x` with `y` |
| `array_position(arr, x)` / `array_positions(arr, x)` | first index of `x` / all indexes |
| `arr[n] = x` (in `UPDATE … SET`) | set one element |

```sql
SELECT array_append('{a,b}'::text[], 'c')        AS app,
       array_prepend('z', '{a,b}'::text[])       AS pre,
       '{a,b}'::text[] || 'c'::text              AS cat_el,
       '{a,b}'::text[] || '{c,d}'                AS cat_arr;
--   app   |   pre   | cat_el  |  cat_arr
-- {a,b,c} | {z,a,b} | {a,b,c} | {a,b,c,d}

SELECT array_remove('{a,b,a}'::text[], 'a')        AS rem,       -- {b}
       array_replace('{a,b,a}'::text[], 'a', 'x')  AS rep,       -- {x,b,x}
       array_position('{a,b,a}'::text[], 'a')      AS pos,       -- 1
       array_positions('{a,b,a}'::text[], 'a')     AS poss,      -- {1,3}
       array_position('{a,b}'::text[], 'z')        AS notfound;  -- ∅
```

### ⚠️ Trap: `arr || 'text'` gives "malformed array literal"

Add a photo to the mug's gallery:

```sql
UPDATE products SET image_paths = image_paths || 'mug-in-hand.jpg' WHERE sku = 'KIT-MUG-350';
```

```
ERROR:  malformed array literal: "mug-in-hand.jpg"
LINE 1: UPDATE products SET image_paths = image_paths || 'mug-in-han...
                                                         ^
DETAIL:  Array value must start with "{" or dimension information.
```

`||` exists both as *array || element* and as *array || array*. A quoted literal has **no type yet**, so PostgreSQL prefers the version where both sides have the same type and tries to read `'mug-in-hand.jpg'` as a `text[]` literal. **Give it a type, or use the function**, which has only one meaning:

```sql
UPDATE products SET image_paths = image_paths || 'mug-in-hand.jpg'::text WHERE sku = 'KIT-MUG-350' RETURNING image_paths;
-- {mug-front.jpg,mug-side.jpg,mug-colors.jpg,mug-in-hand.jpg}
-- (array_append(image_paths, 'mug-in-hand.jpg') does the same)
```

### Gallery edits in practice

```sql
-- Delete a photo
UPDATE products SET image_paths = array_remove(image_paths, 'mug-side.jpg')
WHERE  sku = 'KIT-MUG-350' RETURNING image_paths;
-- {mug-front.jpg,mug-colors.jpg,mug-in-hand.jpg}

-- Make a photo the cover: remove it, then put it at the front
UPDATE products SET image_paths = array_prepend('mug-colors.jpg', array_remove(image_paths, 'mug-colors.jpg'))
WHERE  sku = 'KIT-MUG-350' RETURNING image_paths;
-- {mug-colors.jpg,mug-front.jpg,mug-in-hand.jpg}

-- Replace the 2nd photo
UPDATE products SET image_paths[2] = 'mug-handle.jpg'
WHERE  sku = 'KIT-MUG-350' RETURNING image_paths;
-- {mug-colors.jpg,mug-handle.jpg,mug-in-hand.jpg}
```

### ⚠️ Trap: assigning past the end fills the gap with NULLs

```sql
UPDATE products SET image_paths[6] = 'gap.jpg' WHERE sku = 'KIT-MUG-350';
```

```
ERROR:  new row for relation "products" violates check constraint "products_image_paths_chk"
DETAIL:  Failing row contains (..., {mug-colors.jpg,mug-handle.jpg,mug-in-hand.jpg,NULL,NULL,gap.jpg...).
```

The array had 3 elements. Setting element 6 created elements 4 and 5 as **NULL**, and the front end would have shown two broken images. The `array_position(image_paths, NULL) IS NULL` check caught it. Without the check, that row would be saved.

A NULL can also sneak in through `||`. Appending a **NULL element** adds it, while appending a **NULL array** changes nothing:

```sql
SELECT ARRAY['a'] || NULL::text   AS app_null_elem,   -- {a,NULL}
       ARRAY['a'] || NULL::text[] AS app_null_arr,    -- {a}
       array_append(NULL::text[], 'a') AS fn;         -- {a}   (NULL array is treated as empty)
```

The other guards in migration 007:

```sql
UPDATE products SET image_paths = ARRAY['1','2','3','4','5','6','7','8','9'] WHERE id = 5;
-- ERROR:  new row for relation "products" violates check constraint "products_image_paths_chk"
UPDATE products SET image_paths = NULL WHERE id = 5;
-- ERROR:  null value in column "image_paths" of relation "products" violates not-null constraint
```

> 🔬 **The column type doesn't fix the number of dimensions.** `text[]` accepts a 2-D array such as `ARRAY[['a','b'],['c','d']]`. Here it's rejected anyway, because `array_position` refuses 2-D arrays (`ERROR: searching for elements in multidimensional arrays is not supported`). Multidimensional arrays are rare in application schemas: if you need a grid, you usually want a table. Note also that `(ARRAY[[1,2],[3,4]])[2]` is **NULL**, not `{3,4}`. You need the slice `[2:2]`, which returns `{{3,4}}`.

---

## 7. Arrays ↔ rows: `unnest`, `array_agg`, `ARRAY(…)`

### `unnest`: one row per element

```sql
SELECT p.sku, img, pos
FROM   products p, unnest(p.image_paths) WITH ORDINALITY AS u(img, pos)
WHERE  p.id IN (1, 12)
ORDER  BY p.id, pos;
```

```
     sku     |       img       | pos
-------------+-----------------+-----
 KIT-MUG-350 | mug-front.jpg   |   1
 KIT-MUG-350 | mug-side.jpg    |   2
 KIT-MUG-350 | mug-colors.jpg  |   3
 LGT-LMP-TBL | lamp-off.jpg    |   1
 LGT-LMP-TBL | lamp-on.jpg     |   2
 LGT-LMP-TBL | lamp-detail.jpg |   3
```

As with `jsonb_array_elements` (Lesson 6.1), a product with an **empty** array produces **no** rows and drops out of a comma join:

```sql
SELECT count(*) AS total_images, count(DISTINCT p.id) AS products_with_images
FROM   products p, unnest(p.image_paths) img;
-- total_images = 17, products_with_images = 9

SELECT count(*) FROM products p LEFT JOIN LATERAL unnest(p.image_paths) img ON true;
-- 26   (17 image rows + 9 products with no images, kept as one row each)
```

`unnest` with **several arrays** "zips" them together, padding the shorter ones with NULL:

```sql
SELECT * FROM unnest(ARRAY[1,2,3], ARRAY['a','b']) AS t(n, s);
```

```
 n | s
---+---
 1 | a
 2 | b
 3 | ∅
```

Section 8 uses this to send **columns** of data from an app in one parameter each.

### `array_agg`: rows → one array

```sql
-- Each customer's orders, newest first, plus just the last two
SELECT o.customer_id, c.full_name,
       array_agg(o.id ORDER BY o.placed_at DESC)        AS orders,
       (array_agg(o.id ORDER BY o.placed_at DESC))[1:2] AS last_two
FROM   orders o JOIN customers c ON c.id = o.customer_id
GROUP  BY o.customer_id, c.full_name
HAVING count(*) > 1
ORDER  BY o.customer_id;
```

```
 customer_id |  full_name  |  orders  | last_two
-------------+-------------+----------+----------
           1 | Rahim Uddin | {10,3,1} | {10,3}
           2 | Karim Ahmed | {12,2}   | {12,2}
           3 | Nadia Islam | {7,4}    | {7,4}
```

Note the parentheses in `(array_agg(…))[1:2]`: you must wrap a function call before indexing it. `array_agg(DISTINCT status ORDER BY status)` also works (the `ORDER BY` must use the same expression as the `DISTINCT`).

The **`[null]` trap from Lesson 6.1 appears here too**, as `{NULL}`:

```sql
SELECT c.slug,
       array_agg(p.sku)                                         AS a,
       array_agg(p.sku) FILTER (WHERE p.id IS NOT NULL)         AS f,
       coalesce(array_agg(p.sku) FILTER (WHERE p.id IS NOT NULL), '{}') AS fixed
FROM   categories c LEFT JOIN products p ON p.category_id = c.id
WHERE  c.slug = 'garden'
GROUP  BY c.slug;
```

```
  slug  |   a    | f | fixed
--------+--------+---+-------
 garden | {NULL} | ∅ | {}
```

### `ARRAY(subquery)`: a subquery's column as an array

```sql
SELECT ARRAY(SELECT sku FROM products WHERE category_id = 5)                  AS garden,
       ARRAY(SELECT sku FROM products WHERE category_id = 3 ORDER BY price) AS lighting;
```

```
 garden |                     lighting
--------+---------------------------------------------------
 {}     | {LGT-STR-LED,LGT-LMP-DSK,LGT-LMP-TBL,LGT-PND-RTN}
```

`ARRAY(…)` over **no rows** gives `{}`, not NULL and not `{NULL}`. That makes it the cleanest choice for "the list of X for this row", inside a `SELECT` list or in a correlated subquery.

Common combinations:

```sql
-- Deduplicate (and sort) an array
SELECT ARRAY(SELECT DISTINCT unnest('{b,a,b,c,a}'::text[]) ORDER BY 1);   -- {a,b,c}

-- Text ↔ array
SELECT string_to_array('red, green,,blue', ',');            -- {red," green","",blue}   (spaces kept!)
SELECT regexp_split_to_array('red, green,  blue', '\s*,\s*'); -- {red,green,blue}
SELECT array_to_string(ARRAY['a', NULL, 'c'], '|');           -- a|c       (NULLs skipped...)
SELECT array_to_string(ARRAY['a', NULL, 'c'], '|', '-');      -- a|-|c     (...unless you give a replacement)
```

---

## 8. Two patterns every app should use

### 8.1 `WHERE id = ANY($1)`: one parameter for a whole list

The cart page needs products 2, 13 and 18. The usual mistake is to build `IN (2, 13, 18)` by gluing strings together, which risks SQL injection, and with a different SQL text for every list length, prepared statements can't be reused. **Send one array parameter instead:**

```sql
PREPARE by_ids(bigint[]) AS
  SELECT id, sku FROM products WHERE id = ANY ($1) ORDER BY id;

EXECUTE by_ids('{2,13,18}');
```

```
 id |     sku
----+--------------
  2 | KIT-TRAY-BMB
 13 | LGT-PND-RTN
 18 | TEX-NAP-LIN
```

```sql
EXECUTE by_ids('{}');      -- (0 rows), with no special case for an empty list (IN () is a syntax error)
```

In Node (Lesson 16.1) it looks like this:

```js
await pool.query('SELECT id, sku FROM shop.products WHERE id = ANY($1::bigint[])', [[2, 13, 18]]);
```

The `pg` driver turns the JavaScript array into a PostgreSQL array for you.

**Keep the caller's order.** "Recently viewed" must come back in the order the app sent:

```sql
PREPARE by_skus(text[]) AS
  SELECT p.id, p.sku, u.pos
  FROM   unnest($1) WITH ORDINALITY AS u(sku, pos)
  JOIN   products p ON p.sku = u.sku
  ORDER  BY u.pos;

EXECUTE by_skus('{LGT-STR-LED,KIT-MUG-350,DEC-RUG-JUT}');
```

```
 id |     sku     | pos
----+-------------+-----
 15 | LGT-STR-LED |   1
  1 | KIT-MUG-350 |   2
  8 | DEC-RUG-JUT |   3
```

### 8.2 Bulk update with parallel arrays

The admin changes 3 prices (or 300) and clicks Save. Instead of 300 `UPDATE` statements, send **two arrays**, IDs and prices, and let `unnest` zip them into rows:

```sql
UPDATE products p
SET    price = v.price
FROM   unnest('{1,4,9}'::bigint[], '{13.00,10.49,10.49}'::numeric[]) AS v(id, price)
WHERE  p.id = v.id
RETURNING p.id, p.sku, p.price;
```

```
 id |     sku     | price
----+-------------+-------
  4 | KIT-SPN-SET | 10.49
  9 | DEC-FRM-A4  | 10.49
  1 | KIT-MUG-350 | 13.00
```

```js
await pool.query(
  `UPDATE shop.products p SET price = v.price
   FROM unnest($1::bigint[], $2::numeric[]) AS v(id, price)
   WHERE p.id = v.id`,
  [ids, prices]);
```

That's one round trip and one statement, so the whole change is atomic. The same trick works for bulk `INSERT … SELECT * FROM unnest(...)`.

---

## 9. Array column vs junction table

Lesson 3.4 modelled tags with `tags` + `product_tags`. Couldn't a `tags text[]` column on `products` do the same job? Let's build one in a lab table and compare. Create `labs/tag_array.sql`:

```sql
-- labs/tag_array.sql: tags as an array column, built from the junction table
DROP TABLE IF EXISTS shop.lab_products;
CREATE TABLE shop.lab_products AS
SELECT p.id, p.sku,
       coalesce(array_agg(t.name ORDER BY t.name) FILTER (WHERE t.id IS NOT NULL), '{}') AS tags
FROM   shop.products p
LEFT   JOIN shop.product_tags pt ON pt.product_id = p.id
LEFT   JOIN shop.tags t          ON t.id = pt.tag_id
GROUP  BY p.id, p.sku;

CREATE INDEX lab_products_tags_gin ON shop.lab_products USING gin (tags);
ANALYZE shop.lab_products;
```

```sql
SELECT * FROM lab_products WHERE tags <> '{}' ORDER BY id;
```

```
 id |     sku      |            tags
----+--------------+----------------------------
  1 | KIT-MUG-350  | {bestseller,gift,handmade}
  2 | KIT-TRAY-BMB | {eco,gift}
  4 | KIT-SPN-SET  | {eco,handmade}
  5 | KIT-JAR-GLS  | {eco}
  7 | DEC-CLK-WAL  | {gift}
  8 | DEC-RUG-JUT  | {eco,handmade}
  9 | DEC-FRM-A4   | {gift}
 10 | DEC-VAS-TER  | {gift,handmade}
 12 | LGT-LMP-TBL  | {bestseller}
 13 | LGT-PND-RTN  | {eco,handmade}
 15 | LGT-STR-LED  | {bestseller,gift}
 17 | TEX-THR-WOL  | {gift,handmade}
```

### Where the array is nicer

The filters are short:

```sql
SELECT id, sku FROM lab_products WHERE tags @> '{gift,handmade}' ORDER BY id;   -- has BOTH: 1, 10, 17
SELECT id, sku FROM lab_products WHERE tags && '{eco,bestseller}' ORDER BY id;  -- has ANY: 1, 2, 4, 5, 8, 12, 13, 15
```

With the junction table, "has both" needs `GROUP BY … HAVING count(*) = 2` or two `EXISTS` subqueries (Lesson 4.4). Reading a product back needs no join at all.

**"Related products"** (how many tags each product shares with the mug):

```sql
SELECT b.sku, b.tags,
       cardinality(ARRAY(SELECT unnest(a.tags) INTERSECT SELECT unnest(b.tags))) AS shared
FROM   lab_products a
JOIN   lab_products b ON b.id <> a.id AND b.tags && a.tags
WHERE  a.sku = 'KIT-MUG-350'
ORDER  BY shared DESC, b.sku;
```

```
     sku      |       tags        | shared
--------------+-------------------+--------
 DEC-VAS-TER  | {gift,handmade}   |      2
 LGT-STR-LED  | {bestseller,gift} |      2
 TEX-THR-WOL  | {gift,handmade}   |      2
 DEC-CLK-WAL  | {gift}            |      1
 DEC-FRM-A4   | {gift}            |      1
 DEC-RUG-JUT  | {eco,handmade}    |      1
 KIT-SPN-SET  | {eco,handmade}    |      1
 KIT-TRAY-BMB | {eco,gift}        |      1
 LGT-LMP-TBL  | {bestseller}      |      1
 LGT-PND-RTN  | {eco,handmade}    |      1
```

The junction-table version is just as short, and gives the same 10 rows:

```sql
SELECT p.sku, count(*) AS shared
FROM   product_tags mine
JOIN   product_tags other ON other.tag_id = mine.tag_id AND other.product_id <> mine.product_id
JOIN   products p ON p.id = other.product_id
WHERE  mine.product_id = 1
GROUP  BY p.sku
ORDER  BY shared DESC, p.sku;
```

### Where the array hurts

```sql
-- An editor tags the clock "hand-made", then adds "gift" again by mistake
UPDATE lab_products SET tags = array_append(tags, 'hand-made') WHERE sku = 'DEC-CLK-WAL';
UPDATE lab_products SET tags = array_append(tags, 'gift')      WHERE sku = 'DEC-CLK-WAL' RETURNING tags;
-- {gift,hand-made,gift}

SELECT tag, count(*) FROM lab_products, unnest(tags) tag GROUP BY tag ORDER BY tag;
```

```
    tag     | count
------------+-------
 bestseller |     3
 eco        |     5
 gift       |     8      ← 7 products, but counted 8 times
 hand-made  |     1      ← a typo, now a "new tag"
 handmade   |     6
```

| Problem | Junction table (Lesson 3.4) | `text[]` column |
|---|---|---|
| Typo `hand-made` | ❌ FK to `tags` rejects it | ✅ silently accepted |
| Duplicate `gift` | ❌ composite PK rejects it | ✅ silently accepted |
| Rename `handmade` → `artisan` | 1 row in `tags` | Rewrite **every product row** that has it (`array_replace`) |
| Delete a tag everywhere | `ON DELETE CASCADE` | `UPDATE … array_remove` on every row |
| Extra data per tag link (who added it, when) | add columns to `product_tags` | impossible |
| "Unused tags" (like `clearance`) | `tags` LEFT JOIN | no tag list exists anywhere |
| Filter "has all of these tags" | `GROUP BY/HAVING` | `@>` (short, GIN-indexable) |

**Rule of thumb:**

> **Use an array** when the values belong to **this row only**, have **no identity of their own** (nothing references them, no extra attributes), are **read together**, and the list is **short**: a gallery, a list of allowed shipping countries, aliases, a fixed set of weekday numbers.
>
> **Use a junction table** when the values are **entities** (they have names to keep consistent, can be renamed or deleted, or are shared across rows), or when you need **foreign keys**.

ShopNest keeps `product_tags`. A reasonable compromise at scale is to **also** keep a `tags text[]` **copy** (kept up to date by a trigger, Lesson 8.3) purely for fast filtering, with the junction table as the source of truth.

If you do use an array of values, at least guard against duplicates when appending:

```sql
UPDATE lab_products
SET    tags = CASE WHEN 'gift' = ANY (tags) THEN tags ELSE tags || 'gift'::text END
WHERE  sku = 'KIT-PAN-CI';
```

---

## 10. Indexing arrays: GIN

With the lab's GIN index (sequential scans turned off just to show which plans *can* use it, as in Lesson 6.1):

```sql
SET enable_seqscan = off;
EXPLAIN (COSTS OFF) SELECT sku FROM lab_products WHERE tags @> '{gift}';
```

```
 Bitmap Heap Scan on lab_products
   Recheck Cond: (tags @> '{gift}'::text[])
   ->  Bitmap Index Scan on lab_products_tags_gin
         Index Cond: (tags @> '{gift}'::text[])
```

```sql
EXPLAIN (COSTS OFF) SELECT sku FROM lab_products WHERE tags && '{eco,gift}';
--  Bitmap Index Scan on lab_products_tags_gin   (same shape)

EXPLAIN (COSTS OFF) SELECT sku FROM lab_products WHERE 'gift' = ANY (tags);
```

```
 Seq Scan on lab_products
   Filter: ('gift'::text = ANY (tags))
```

```sql
RESET enable_seqscan;
```

**A GIN index on an array supports `@>`, `<@`, `&&` and `=`, but not `= ANY`.** `'gift' = ANY (tags)` and `tags @> '{gift}'` mean the same thing, but only the second can use the index. On a big table, write the `@>` form.

(Don't confuse this with section 8.1: `id = ANY ($1)` compares a plain **column** to an array parameter, and that uses the column's ordinary B-tree index. The rule is about searching *inside* an array **column**.)

---

## 11. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Treating arrays as 0-based | `arr[0]` is NULL: silent off-by-one | Arrays start at **1**. Last element: `arr[cardinality(arr)]` |
| `array_length(arr, 1) = 0` | Never true; empty arrays are missed | `cardinality(arr) = 0` or `arr = '{}'` |
| Allowing both NULL and `'{}'` | Two meanings of "none", and NULL breaks `ANY`/`ALL` | `NOT NULL DEFAULT '{}'` |
| `x <> ALL (arr)` where `arr` may contain NULL | Returns nothing | Filter NULLs out, or forbid NULL elements |
| `arr \|\| 'value'` | `malformed array literal` | `arr \|\| 'value'::text` or `array_append(arr, 'value')` |
| `UPDATE … SET arr[10] = x` on a short array | NULL elements fill the gap | Append instead; add the no-NULLs CHECK |
| `ARRAY[]` with no type | `cannot determine type of empty array` | `ARRAY[]::text[]` or `'{}'::text[]` |
| `arr1 = arr2` to compare sets | Order matters, so `{a,b} ≠ {b,a}` | `@>` both ways, or compare sorted copies |
| `int[] @> bigint[]` | `operator does not exist` | Cast so both sides match: `$1::bigint[]` |
| `array_agg` over a LEFT JOIN | `{NULL}` | `FILTER (WHERE … IS NOT NULL)` + `coalesce(…, '{}')`, or `ARRAY(subquery)` |
| `array_agg(x)[1]` | Syntax error | `(array_agg(x))[1]` |
| Building `IN (…)` strings in the app | Injection risk; no reusable statements; `IN ()` breaks | `= ANY($1::bigint[])` |
| `'x' = ANY (array_col)` on a big table | GIN index unused | `array_col @> ARRAY['x']` |
| Array of **entities** (tags, category IDs) | Typos, duplicates, no FKs, expensive renames | Junction table |

---

## 12. Exercises

Run `./seeds/reset.sh` first, and wrap anything that changes data in `BEGIN … ROLLBACK`.

**Q1.** For every **published** product, show the cover image, or `'placeholder.jpg'` if it has none.

**Q2.** List products with **2 or more** images, most images first (ties by SKU).

**Q3.** A content report per category: number of products, total number of images, and number of products with no images.

**Q4.** For orders with more than one line item, show the order ID and an array of its SKUs in alphabetical order.

**Q5.** Which customers have orders in **more than one** status? Show the distinct statuses as a sorted array.

**Q6.** (a) The file `lamp-on.jpg` was renamed to `lamp-lit.jpg`. Update every gallery that uses it, without needing to know which products those are. (b) Then move the table lamp's current cover image to the **end** of its gallery, using slices.

**Q7.** The app sends the SKU list `{KIT-MUG-350,NOPE-1,LGT-STR-LED,kit-pan-ci}`. Return the SKUs that **don't** match any product. Why does `kit-pan-ci` show up?

**Q8.** Explain why this returns no rows, and fix it:
```sql
SELECT id, full_name FROM customers
WHERE  id <> ALL (ARRAY(SELECT referred_by_id FROM customers));
```

**Q9.** Using `array_agg` and indexing (no window functions), show the `total_amount` of each customer's **first** order.

**Q10. (Design)** A teammate proposes dropping `tags`/`product_tags` and adding `products.tags text[]`, because "queries are shorter and GIN makes them fast". Give your recommendation, with at least four concrete arguments from this lesson.

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
SELECT id, sku, coalesce(image_paths[1], 'placeholder.jpg') AS cover
FROM   products
WHERE  is_published
ORDER  BY id;
```
```
 id |     sku      |       cover
----+--------------+-------------------
  1 | KIT-MUG-350  | mug-front.jpg
  2 | KIT-TRAY-BMB | tray-top.jpg
  3 | KIT-KETL-STL | kettle-front.jpg
  4 | KIT-SPN-SET  | placeholder.jpg
  5 | KIT-JAR-GLS  | placeholder.jpg
  7 | DEC-CLK-WAL  | clock-front.jpg
  8 | DEC-RUG-JUT  | rug-room.jpg
  9 | DEC-FRM-A4   | placeholder.jpg
 10 | DEC-VAS-TER  | placeholder.jpg
 12 | LGT-LMP-TBL  | lamp-off.jpg
 13 | LGT-PND-RTN  | pendant-room.jpg
 14 | LGT-LMP-DSK  | placeholder.jpg
 15 | LGT-STR-LED  | placeholder.jpg
 16 | TEX-CUS-CTN  | cushion-ivory.jpg
 17 | TEX-THR-WOL  | throw-sofa.jpg
```
`'{}'[1]` is NULL (no error), so `coalesce` handles it.

**A2.**
```sql
SELECT sku, cardinality(image_paths) AS n
FROM   products
WHERE  cardinality(image_paths) >= 2
ORDER  BY n DESC, sku;
```
```
     sku      | n
--------------+---
 KIT-MUG-350  | 3
 LGT-LMP-TBL  | 3
 DEC-CLK-WAL  | 2
 KIT-TRAY-BMB | 2
 LGT-PND-RTN  | 2
 TEX-CUS-CTN  | 2
```

**A3.**
```sql
SELECT c.name,
       count(*)                                        AS products,
       sum(cardinality(p.image_paths))                 AS images,
       count(*) FILTER (WHERE p.image_paths = '{}')    AS without_images
FROM   categories c JOIN products p ON p.category_id = c.id
GROUP  BY c.name
ORDER  BY c.name;
```
```
    name    | products | images | without_images
------------+----------+--------+----------------
 Home Decor |        5 |      3 |              3
 Kitchen    |        6 |      6 |              3
 Lighting   |        4 |      5 |              2
 Textiles   |        3 |      3 |              1
```
(Using `sum(array_length(p.image_paths, 1))` happens to give the same totals, because `sum` ignores NULLs. But `count(*) FILTER (WHERE array_length(...) = 0)` would wrongly show 0 everywhere.)

**A4.**
```sql
SELECT o.id, array_agg(p.sku ORDER BY p.sku) AS skus
FROM   orders o
JOIN   order_items oi ON oi.order_id = o.id
JOIN   products p     ON p.id = oi.product_id
GROUP  BY o.id
HAVING count(*) > 1
ORDER  BY o.id;
```
```
 id |            skus
----+----------------------------
  9 | {DEC-FRM-A4,KIT-SPN-SET}
 11 | {KIT-TRAY-BMB,LGT-LMP-TBL}
```

**A5.**
```sql
SELECT c.full_name, array_agg(DISTINCT o.status ORDER BY o.status) AS statuses
FROM   customers c JOIN orders o ON o.customer_id = c.id
GROUP  BY c.id, c.full_name
HAVING count(DISTINCT o.status) > 1
ORDER  BY c.id;
```
```
  full_name  |       statuses
-------------+-----------------------
 Rahim Uddin | {cancelled,delivered}
 Karim Ahmed | {delivered,paid}
 Nadia Islam | {delivered,paid}
```
(`HAVING cardinality(array_agg(DISTINCT o.status)) > 1` also works, but `count(DISTINCT …)` says what you mean.)

**A6.**
```sql
BEGIN;
-- (a) only rows that contain it (Lesson 6.1's rule: always use a WHERE)
UPDATE products
SET    image_paths = array_replace(image_paths, 'lamp-on.jpg', 'lamp-lit.jpg')
WHERE  image_paths @> ARRAY['lamp-on.jpg']
RETURNING sku, image_paths;
-- LGT-LMP-TBL | {lamp-off.jpg,lamp-lit.jpg,lamp-detail.jpg}

-- (b) everything after the first element, then the first element
UPDATE products
SET    image_paths = image_paths[2:] || image_paths[1]
WHERE  sku = 'LGT-LMP-TBL'
RETURNING image_paths;
-- {lamp-lit.jpg,lamp-detail.jpg,lamp-off.jpg}
ROLLBACK;
```
In (b), `image_paths[1]` has type `text`, so `||` chooses *array || element* and no cast is needed. The cast is only needed for an **untyped literal**. I used `@>` in (a) rather than `= ANY` so a GIN index could help on a big table.

**A7.**
```sql
SELECT u.sku AS missing
FROM   unnest('{KIT-MUG-350,NOPE-1,LGT-STR-LED,kit-pan-ci}'::text[]) AS u(sku)
LEFT   JOIN products p ON p.sku = u.sku
WHERE  p.id IS NULL;
```
```
  missing
------------
 NOPE-1
 kit-pan-ci
```
`kit-pan-ci` is a real product, but SKUs are stored in upper case (migration 004's format check) and `=` on text is case-sensitive. Normalize on the way in with `unnest(…)` → `upper(u.sku)`, as the supplier feed lab in Lesson 6.1 did. (`SELECT … FROM unnest(...) EXCEPT SELECT sku FROM products` works too, but it removes duplicates and loses the input order.)

**A8.** `referred_by_id` is NULL for customers nobody referred, so the array contains NULLs. `id <> ALL (…)` means `id <> e1 AND id <> e2 AND … AND id <> NULL`, and an `AND` chain containing an unknown can never be **true**, so every row is filtered out. It's the `NOT IN` trap from Lesson 4.4. Fix:
```sql
SELECT id, full_name FROM customers
WHERE  id <> ALL (ARRAY(SELECT referred_by_id FROM customers WHERE referred_by_id IS NOT NULL))
ORDER  BY id;
-- 2 Karim Ahmed, 5 Tanvir Hasan, 6 Sadia Rahman, 8 Mitu Akter, 9 Imran Hossain
```
(Better still: `WHERE NOT EXISTS (SELECT 1 FROM customers r WHERE r.referred_by_id = c.id)`, which is immune to NULLs.)

**A9.**
```sql
SELECT customer_id, (array_agg(total_amount ORDER BY placed_at))[1] AS first_total
FROM   orders
GROUP  BY customer_id
ORDER  BY customer_id;
```
```
 customer_id | first_total
-------------+-------------
           1 |       25.00
           2 |       25.00
           3 |       36.00
           4 |       35.99
           5 |       59.96
           6 |       49.95
           8 |       65.00
           9 |      129.00
```
It works and it's short, but it builds a whole array per customer just to keep one element. On big tables, `DISTINCT ON (customer_id) … ORDER BY customer_id, placed_at` or `row_number()` (Lesson 5.3) is usually better.

**A10.** **Keep the junction table.** Arguments:
1. **Integrity:** the FK from `product_tags.tag_id` stops typos (`hand-made`). An array accepts any string.
2. **No duplicates:** the composite PK `(product_id, tag_id)` makes a duplicate impossible. With an array, `{gift,hand-made,gift}` was accepted and inflated the counts.
3. **Renames and deletes:** renaming a tag is a 1-row update in `tags`. With arrays, every product row containing it must be rewritten. Deleting is a CASCADE versus a full-table `array_remove`.
4. **Tags are entities:** they have a name and could have a slug, a description or a display order, and the `clearance` tag exists with no products. An array has nowhere to store any of that.
5. **Extra data per link** (who tagged it, when, a display position) fits naturally as columns in `product_tags`.
6. **"Short queries"** isn't a strong argument: "related products" was just as short with the junction table, and "has all of these tags" is a standard `GROUP BY … HAVING`.

**Compromise:** if filter speed becomes a real problem, keep `product_tags` as the **source of truth** and add a trigger-maintained `tags text[]` copy with a GIN index for searches (Lesson 8.3).

</details>

---

## Summary

- **Arrays are 1-based.** Out-of-range indexes and slices give NULL or `{}`, never errors. Use `arr[cardinality(arr)]` for the last element.
- **`cardinality(arr)`, not `array_length(arr, 1)`**, because the latter is NULL for `'{}'`. Use `NOT NULL DEFAULT '{}'` so "none" has one meaning.
- **`= ANY` / `<> ALL`:** `IN (list)` is `= ANY` internally. NULL elements make `<> ALL` return nothing, just like `NOT IN`.
- **`@>` `<@` `&&`** compare as **sets**, while `=` compares in **order**. Element types must match.
- **Change arrays** with `array_append/prepend/remove/replace` and slices. `arr || 'x'` needs `'x'::text`. Assigning past the end pads with NULLs, so guard with `array_position(arr, NULL) IS NULL`.
- **`unnest`** (with `WITH ORDINALITY`, and multi-array zipping) turns arrays into rows. **`array_agg`** and **`ARRAY(subquery)`** turn rows into arrays; `ARRAY(…)` gives `{}` for no rows, while `array_agg` over a LEFT JOIN gives `{NULL}`.
- **App patterns:** `WHERE id = ANY($1::bigint[])` for lists, and `UPDATE … FROM unnest($1, $2)` for bulk updates.
- **Array vs junction table:** arrays suit small, ordered lists that belong to one row (galleries). **Entities** (tags, categories) belong in junction tables with FKs.
- **GIN on arrays** speeds up `@>`, `<@`, `&&` and `=`, but not `= ANY`.
- New in the schema: **migration 007** (`products.image_paths`) and **seed 005**.

**Next:** [Lesson 6.3: Enums, Domains & Composite Types](3_enums_domains_composite.md). Should `orders.status` be a `CHECK`, an `ENUM` or a lookup table? Reusable rules with `DOMAIN` (email, SKU, money amounts), composite types for addresses, and the migration pain each choice brings later.
