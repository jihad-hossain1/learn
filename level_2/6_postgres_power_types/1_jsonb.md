# Lesson 6.1: JSONB

> **Level:** Intermediate · **Time:** about 90 minutes · **Needs:** Lessons 3.3 (constraints), 5.1 (CTEs), 5.4 (CASE/COALESCE)

## What you'll learn

1. **Why** products need flexible attributes, and the three ways to store them (wide table, EAV, JSONB)
2. **`json` vs `jsonb`**, and why you almost always want `jsonb`
3. Reading values: **`->`, `->>`, `#>`, `#>>`**, and the operator-precedence trap
4. **The type trap:** `->>` gives you text, so `'12' > '5'` is false
5. **Missing key vs JSON `null`**: two different things that `->>` makes look the same
6. Searching with **`@>`** (containment) and **`?`, `?|`, `?&`** (key exists)
7. **SQL/JSON path** (`@?`, `@@`, `jsonb_path_query`): filters, variables, `lax` vs `strict`
8. **Turning JSON into rows** (`jsonb_each`, `jsonb_array_elements`, `jsonb_to_recordset`)
9. **Changing JSON** (`||`, `-`, `#-`, `jsonb_set`, `jsonb_insert`), and the four ways an update silently goes wrong
10. **Building JSON** for an API response (`jsonb_build_object`, `jsonb_agg`), plus the `[null]` trap
11. **Guarding JSON** with `CHECK` constraints, and a first look at **GIN indexes**
12. A real import: **reading a supplier's JSON feed** and syncing stock
13. **When _not_ to use JSONB**

> 🆕 **New section, new folder:** `level_2/6_postgres_power_types/`. This lesson adds **migration 006** and **seed 004**, both shown in section 0.

---

## 0. Setup: migration 006 and seed 004

Create `migrations/006_product_attributes.sql`:

```sql
-- migrations/006_product_attributes.sql
-- Flexible, per-category product attributes.
ALTER TABLE shop.products
    ADD COLUMN attributes jsonb NOT NULL DEFAULT '{}'::jsonb;

-- The column must always hold a JSON *object*, never an array, string or null.
ALTER TABLE shop.products
    ADD CONSTRAINT products_attributes_object_chk
    CHECK (jsonb_typeof(attributes) = 'object');

-- Makes @>, @? and @@ searches on attributes fast (section 12).
CREATE INDEX products_attributes_gin_idx
    ON shop.products USING gin (attributes jsonb_path_ops);
```

Apply it in a transaction, as always:

```bash
psql -h localhost -U shopnest_app -d shopnest_dev \
     -v ON_ERROR_STOP=1 -1 -f migrations/006_product_attributes.sql
```

Then create `seeds/004_seed_attributes.sql`. `reset.sh` runs every `0*.sql` file in order, so it picks this one up automatically, after `001` has inserted the products:

```sql
-- seeds/004_seed_attributes.sql
UPDATE shop.products AS p
SET    attributes = v.attrs::jsonb
FROM  (VALUES
  ('KIT-MUG-350',  '{"material": "ceramic", "capacity_ml": 350, "dishwasher_safe": true, "colors": ["white", "sage", "charcoal"]}'),
  ('KIT-TRAY-BMB', '{"material": "bamboo", "dimensions_cm": {"l": 45, "w": 30, "h": 4}}'),
  ('KIT-KETL-STL', '{"material": "steel", "capacity_ml": 1700, "stovetop": ["gas", "induction"]}'),
  ('KIT-SPN-SET',  '{"material": "wood", "pieces": 5, "dishwasher_safe": false}'),
  ('KIT-JAR-GLS',  '{"material": "glass", "capacity_ml": 1000, "dishwasher_safe": true}'),
  ('KIT-PAN-CI',   '{"material": "cast iron", "diameter_cm": 26, "stovetop": ["gas", "induction", "oven"]}'),
  ('DEC-CLK-WAL',  '{"material": "wood", "diameter_cm": 30, "battery": "AA"}'),
  ('DEC-RUG-JUT',  '{"material": "jute", "dimensions_cm": {"l": 180, "w": 120}}'),
  ('DEC-FRM-A4',   '{"material": "wood", "dimensions_cm": {"l": 30, "w": 21}, "colors": ["black", "white"]}'),
  ('DEC-VAS-TER',  '{"material": "terracotta", "height_cm": 25}'),
  ('DEC-MIR-RND',  '{"material": "glass", "diameter_cm": 60}'),
  ('LGT-LMP-TBL',  '{"wattage": 9, "bulb": "E27", "color_temp_k": 2700, "dimmable": true}'),
  ('LGT-PND-RTN',  '{"material": "rattan", "wattage": 12, "bulb": "E27", "color_temp_k": 3000, "dimmable": false}'),
  ('LGT-LMP-DSK',  '{"wattage": 7, "bulb": "LED", "color_temp_k": 4000, "dimmable": true}'),
  ('LGT-STR-LED',  '{"wattage": 4.5, "bulb": "LED", "length_m": 10, "power": "USB"}'),
  ('TEX-CUS-CTN',  '{"material": "cotton", "dimensions_cm": {"l": 45, "w": 45}, "colors": ["ivory", "rust", "olive"]}'),
  ('TEX-THR-WOL',  '{"material": "wool", "dimensions_cm": {"l": 180, "w": 130}, "care": null}'),
  ('TEX-NAP-LIN',  '{"material": "linen", "pieces": 4, "colors": ["natural"]}')
) AS v(sku, attrs)
WHERE  p.sku = v.sku;
```

> ⚠️ **Mistake I made while writing this seed:** I first wrote `SET attributes = v.attrs`, with no `::jsonb`. PostgreSQL refused it:
> ```
> ERROR:  column "attributes" is of type jsonb but expression is of type text
> HINT:  You will need to rewrite or cast the expression.
> ```
> A bare `'{"a": 1}'` in an `INSERT … VALUES` or `SET x = '…'` works, because the literal has no type yet and takes the column's type. Inside a `VALUES` list used as a **table**, PostgreSQL has to choose the column type on its own, and it picks `text`. Cast once with `v.attrs::jsonb`.

Now reset:

```bash
./seeds/reset.sh
```

> 🔄 From now on, `./seeds/reset.sh` needs migration 006 applied, because seed 004 writes to `attributes`.

---

## 1. The ShopNest problem

The product team wants to show **specifications** on product pages, and to filter by them:

| Category | What customers ask about |
|----------|--------------------------|
| Kitchen | capacity (ml), material, dishwasher safe?, works on induction? |
| Lighting | wattage, bulb type (E27/LED), colour temperature, dimmable? |
| Textiles | material, size (l × w), available colours, care instructions |
| Home Decor | material, diameter or size, battery type |

Each category has **different** attributes, and the team adds new ones every month ("Can we add `warranty_months` to lamps?"). How should you store them?

---

## 2. Three designs

**Option A: one column per attribute (wide table).**

```sql
ALTER TABLE products ADD COLUMN capacity_ml int, ADD COLUMN wattage numeric,
                     ADD COLUMN bulb text, ADD COLUMN dishwasher_safe boolean, ...
```

✅ Typed, with constraints and simple queries. ❌ Dozens of mostly-NULL columns, and a **migration for every new attribute**. Lamps have no `capacity_ml`, and mugs have no `wattage`.

**Option B: Entity–Attribute–Value (EAV).**

```sql
CREATE TABLE product_attributes (product_id bigint, name text, value text,
                                 PRIMARY KEY (product_id, name));
```

✅ Flexible. ❌ **Everything becomes text** (no types, no `CHECK` per attribute). A filter on two attributes needs two self-joins, and reading one product back needs a pivot. EAV is the classic "looked clever, became a nightmare" design.

**Option C: one `jsonb` column.**

```sql
ALTER TABLE products ADD COLUMN attributes jsonb NOT NULL DEFAULT '{}';
```

✅ Flexible, and it keeps JSON types (number, boolean, string, array, object). It can be indexed, and PostgreSQL has a whole query language for it. ❌ Weaker guarantees than real columns (you add them back with `CHECK`), and it's easy to misuse, which this lesson covers.

**ShopNest's rule**, the one most teams use:

> **Core, always-present, business-critical fields → real columns** (`price`, `stock`, `sku`, `category_id`).
> **Optional, varying, display-and-filter specs → `jsonb`** (`attributes`).

---

## 3. `json` vs `jsonb`

PostgreSQL has two JSON types:

```sql
SELECT '{"b": 1,   "a": 2, "a": 3}'::json  AS as_json,
       '{"b": 1,   "a": 2, "a": 3}'::jsonb AS as_jsonb;
```

```
          as_json           |     as_jsonb
----------------------------+------------------
 {"b": 1,   "a": 2, "a": 3} | {"a": 3, "b": 1}
```

| | `json` | `jsonb` |
|---|---|---|
| Stores | the **exact text** you sent | a **parsed binary** form |
| Whitespace, key order | kept | normalized |
| Duplicate keys | all kept | **last one wins** |
| Operators `@>`, `?`, and so on | ❌ | ✅ |
| GIN indexes | ❌ | ✅ |
| Equality (`=`) | ❌ no operator | ✅ |
| Speed | fast to write, slow to read (re-parsed each time) | slightly slower to write, **fast to read** |

**Use `jsonb`.** Use `json` only when you must keep the exact original text, for example a signed webhook payload whose signature covers the raw bytes.

> 💡 Notice how `jsonb` orders keys: **shorter keys first**, then byte order. `{"material":1, "colors":2, "a":3, "zz":4}` comes back as `{"a": 3, "zz": 4, "colors": 2, "material": 1}`. This is a storage detail. **Never rely on key order in JSON objects**, and if order matters, use an array.

---

## 4. Reading values: `->`, `->>`, `#>`, `#>>`

```sql
SELECT sku, attributes FROM products WHERE id IN (1, 12, 17) ORDER BY id;
```

```
     sku     |                                                  attributes
-------------+---------------------------------------------------------------------------------------------------------------
 KIT-MUG-350 | {"colors": ["white", "sage", "charcoal"], "material": "ceramic", "capacity_ml": 350, "dishwasher_safe": true}
 LGT-LMP-TBL | {"bulb": "E27", "wattage": 9, "dimmable": true, "color_temp_k": 2700}
 TEX-THR-WOL | {"care": null, "material": "wool", "dimensions_cm": {"l": 180, "w": 130}}
```

| Operator | Returns | Example |
|---|---|---|
| `-> 'key'` / `-> 0` | **jsonb** (object field / array element) | `attributes -> 'colors'` |
| `->> 'key'` / `->> 0` | **text** | `attributes ->> 'material'` |
| `#> '{a,b}'` | **jsonb** at a path | `attributes #> '{dimensions_cm,l}'` |
| `#>> '{a,b}'` | **text** at a path | `attributes #>> '{dimensions_cm,l}'` |

Remember it like this: **the extra `>` means "give me text".**

```sql
SELECT sku,
       attributes -> 'material'             AS arrow,
       attributes ->> 'material'            AS double_arrow,
       pg_typeof(attributes -> 'material')  AS t1,
       pg_typeof(attributes ->> 'material') AS t2
FROM   products WHERE id IN (1, 12) ORDER BY id;
```

```
     sku     |   arrow   | double_arrow |  t1   |  t2
-------------+-----------+--------------+-------+------
 KIT-MUG-350 | "ceramic" | ceramic      | jsonb | text
 LGT-LMP-TBL | ∅         | ∅            | jsonb | text
```

`->` keeps the quotes because the result is still JSON (a JSON string). The table lamp has no `material` key, so you get NULL, **not an error**. Missing keys never raise errors in PostgreSQL's JSON operators.

### Nested objects and arrays

```sql
SELECT sku,
       attributes -> 'dimensions_cm' ->> 'l'   AS length_chain,
       attributes #>> '{dimensions_cm,w}'      AS width_path,
       attributes -> 'colors' ->> 0            AS first_color,
       attributes -> 'colors' -> -1            AS last_color
FROM   products
WHERE  attributes ? 'dimensions_cm' OR attributes ? 'colors'
ORDER  BY id;
```

```
     sku      | length_chain | width_path | first_color | last_color
--------------+--------------+------------+-------------+------------
 KIT-MUG-350  | ∅            | ∅          | white       | "charcoal"
 KIT-TRAY-BMB | 45           | 30         | ∅           | ∅
 DEC-RUG-JUT  | 180          | 120        | ∅           | ∅
 DEC-FRM-A4   | 30           | 21         | black       | "white"
 TEX-CUS-CTN  | 45           | 45         | ivory       | "olive"
 TEX-THR-WOL  | 180          | 130        | ∅           | ∅
 TEX-NAP-LIN  | ∅            | ∅          | natural     | "natural"
```

- Array indexes start at **0**, unlike PostgreSQL's own arrays (Lesson 6.2), which start at 1.
- **Negative indexes** count from the end: `-1` is the last element.
- Chain `->` for each level, then finish with `->>` when you want text.

### ⚠️ Trap: operator precedence

Try to remove `"sage"` from the mug's colours:

```sql
SELECT attributes -> 'colors' - 'sage' FROM products WHERE id = 1;
```

```
ERROR:  operator is not unique: unknown - unknown
LINE 1: SELECT attributes -> 'colors' - 'sage' FROM products WHERE i...
                                      ^
```

**`-` binds tighter than `->`**, so PostgreSQL reads it as `attributes -> ('colors' - 'sage')`. All the JSON operators (`->`, `->>`, `@>`, `?`, `||`, …) share the low "any other operator" precedence, below `+ - * /`. **Use parentheses:**

```sql
SELECT (attributes -> 'colors') - 'sage' FROM products WHERE id = 1;
```

```
       ?column?
-----------------------
 ["white", "charcoal"]
```

---

## 5. The type trap: `->>` always gives you text

"Show lamps over 5 watts, sorted by wattage":

```sql
SELECT sku, attributes ->> 'wattage' AS wattage
FROM   products
WHERE  attributes ->> 'wattage' > '5'
ORDER  BY attributes ->> 'wattage';
```

```
     sku     | wattage
-------------+---------
 LGT-LMP-DSK | 7
 LGT-LMP-TBL | 9
```

**The 12 W Rattan Pendant is missing.** `->>` returns text, and as text `'12' > '5'` is **false**, because `'1'` sorts before `'5'`. The sort is wrong too:

```sql
SELECT sku, attributes ->> 'wattage' AS w FROM products
WHERE attributes ? 'wattage' ORDER BY attributes ->> 'wattage';
```

```
     sku     |  w
-------------+-----
 LGT-PND-RTN | 12
 LGT-STR-LED | 4.5
 LGT-LMP-DSK | 7
 LGT-LMP-TBL | 9
```

**Fix: cast to a real SQL type** before you compare or sort:

```sql
SELECT sku, (attributes ->> 'wattage')::numeric AS wattage
FROM   products
WHERE  (attributes ->> 'wattage')::numeric > 5
ORDER  BY wattage;
```

```
     sku     | wattage
-------------+---------
 LGT-LMP-DSK |       7
 LGT-LMP-TBL |       9
 LGT-PND-RTN |      12
```

Rows with no `wattage` give `NULL::numeric`, so `NULL > 5` filters them out. That's safe. But if a key holds something that **isn't** a number, the cast fails for the whole query:

```sql
SELECT (attributes ->> 'material')::int FROM products WHERE id = 1;
```

```
ERROR:  invalid input syntax for type integer: "ceramic"
```

One bad value in one row breaks the whole report. Section 11 shows how to stop bad types getting in.

> 💡 Sorting by `->` (jsonb, not text) also works, because jsonb numbers compare as numbers: `ORDER BY attributes -> 'wattage'` gives 4.5, 7, 9, 12. But comparisons between jsonb values of **different** JSON types follow odd rules, so casting is clearer and safer.

---

## 6. Missing key vs JSON `null`

The wool throw has `"care": null`, meaning the supplier sent the key without a value. The cushion cover has no `care` key at all. Do they look different?

```sql
SELECT sku,
       attributes -> 'care'          AS arrow,
       attributes ->> 'care'         AS text_value,
       attributes ? 'care'           AS has_key,
       attributes -> 'care' = 'null' AS is_json_null
FROM   products WHERE id IN (16, 17) ORDER BY id;
```

```
     sku     | arrow | text_value | has_key | is_json_null
-------------+-------+------------+---------+--------------
 TEX-CUS-CTN | ∅     | ∅          | f       | ∅
 TEX-THR-WOL | null  | ∅          | t       | t
```

- `->` returns **SQL NULL** (`∅`) for a missing key, and the **JSON value `null`** (printed `null`) for an explicit null.
- `->>` turns **both** into SQL NULL. So `WHERE attributes ->> 'care' IS NULL` matches **all 18 products**, not just the one with `"care": null`.

To find explicit JSON nulls:

```sql
SELECT id, sku FROM products WHERE attributes @> '{"care": null}';
-- or
SELECT id, sku FROM products WHERE jsonb_typeof(attributes -> 'care') = 'null';
```

```
 id |     sku
----+-------------
 17 | TEX-THR-WOL
```

> 🧭 **Team rule:** don't store `"key": null` at all. **Leave the key out.** Then "has the key" and "has a value" mean the same thing, and `?` tells you everything. Section 10 shows how to clean these up, and how `jsonb_strip_nulls` helps.

---

## 7. Searching: containment and key existence

### `@>`: "contains this JSON"

```sql
-- Dishwasher-safe products
SELECT id, sku FROM products WHERE attributes @> '{"dishwasher_safe": true}' ORDER BY id;
```

```
 id |     sku
----+-------------
  1 | KIT-MUG-350
  5 | KIT-JAR-GLS
```

`@>` matches **types**, not text: `{"dishwasher_safe": "true"}` (a string) would match nothing. It also works **inside** arrays and nested objects:

```sql
-- Comes in white (array contains "white")
SELECT id, sku FROM products WHERE attributes @> '{"colors": ["white"]}' ORDER BY id;
--  1 | KIT-MUG-350
--  9 | DEC-FRM-A4

-- Exactly 180 cm long (nested object)
SELECT id, sku FROM products WHERE attributes @> '{"dimensions_cm": {"l": 180}}' ORDER BY id;
--  8 | DEC-RUG-JUT
-- 17 | TEX-THR-WOL

-- Works on induction AND gas (order in the array doesn't matter)
SELECT id, sku FROM products WHERE attributes @> '{"stovetop": ["induction", "gas"]}' ORDER BY id;
--  3 | KIT-KETL-STL
--  6 | KIT-PAN-CI
```

`@>` checks **equality** only. It can't do `>` or `<`. For ranges, cast (section 5) or use jsonpath (section 8).

### `?`, `?|`, `?&`: key exists

```sql
SELECT id, sku FROM products WHERE attributes ? 'capacity_ml' ORDER BY id;               -- 1, 3, 5
SELECT id, sku FROM products WHERE attributes ?| array['battery', 'power'] ORDER BY id;  -- any:  7, 15
SELECT id, sku FROM products WHERE attributes ?& array['wattage', 'dimmable'] ORDER BY id; -- all: 12, 13, 14
```

`?` on an **array** checks whether a string **element** exists:

```sql
SELECT id, sku FROM products WHERE attributes -> 'colors' ? 'white' ORDER BY id;   -- 1, 9
```

> ⚠️ **App drivers:** in JDBC (Java) and PHP's PDO, `?` is a **parameter placeholder**, so `attributes ? 'x'` breaks there. Write `??` (JDBC), or use the function form `jsonb_exists(attributes, 'x')`. Node's `pg` uses `$1` placeholders, so `?` is fine there.

---

## 8. SQL/JSON path: a query language inside JSON

**jsonpath** is a small language for navigating and filtering JSON. `$` is the document, `.key` is a field, `[*]` means every array element, and `? (…)` is a filter in which `@` is the current item.

| Operator / function | Meaning |
|---|---|
| `doc @? 'path'` | does the path return **any** item? |
| `doc @@ 'predicate'` | is the path predicate **true**? |
| `jsonb_path_exists(doc, path [, vars])` | function form of `@?` |
| `jsonb_path_query(doc, path)` | **set** of matching items (one row each) |
| `jsonb_path_query_array(doc, path)` | matching items as one JSON array |
| `jsonb_path_query_first(doc, path)` | first matching item |

```sql
-- Lamps over 5 W, with no casting
SELECT id, sku FROM products WHERE attributes @? '$.wattage ? (@ > 5)' ORDER BY id;
-- the same with @@
SELECT id, sku FROM products WHERE attributes @@ '$.wattage > 5' ORDER BY id;
```

```
 id |     sku
----+-------------
 12 | LGT-LMP-TBL
 13 | LGT-PND-RTN
 14 | LGT-LMP-DSK
```

jsonpath compares JSON numbers as **numbers**, so the 12 W pendant is included. As section 12 shows, this form **can use the GIN index**, while `(attributes->>'wattage')::numeric > 5` can't.

More filters:

```sql
-- At least 45 × 45 cm
SELECT id, sku FROM products
WHERE  attributes @? '$.dimensions_cm ? (@.l >= 45 && @.w >= 45)' ORDER BY id;
--  8 | DEC-RUG-JUT
-- 16 | TEX-CUS-CTN
-- 17 | TEX-THR-WOL

-- Any colour starting with "w"
SELECT id, sku FROM products WHERE attributes @? '$.colors[*] ? (@ starts with "w")' ORDER BY id;
--  1 | KIT-MUG-350
--  9 | DEC-FRM-A4
```

Paths can **calculate** and **return** values too:

```sql
SELECT sku, jsonb_path_query_first(attributes, '$.dimensions_cm.l * $.dimensions_cm.w') AS area_cm2
FROM   products WHERE attributes ? 'dimensions_cm' ORDER BY id;
```

```
     sku      | area_cm2
--------------+----------
 KIT-TRAY-BMB | 1350
 DEC-RUG-JUT  | 21600
 DEC-FRM-A4   | 630
 TEX-CUS-CTN  | 2025
 TEX-THR-WOL  | 23400
```

```sql
SELECT sku, jsonb_path_query_array(attributes, '$.colors[*] ? (@ != "white")') AS non_white
FROM   products WHERE attributes ? 'colors' ORDER BY id;
```

```
     sku     |         non_white
-------------+----------------------------
 KIT-MUG-350 | ["sage", "charcoal"]
 DEC-FRM-A4  | ["black"]
 TEX-CUS-CTN | ["ivory", "rust", "olive"]
 TEX-NAP-LIN | ["natural"]
```

### Variables: pass values in, don't concatenate strings

```sql
SELECT id, sku FROM products
WHERE  jsonb_path_exists(attributes, '$.wattage ? (@ > $min)', '{"min": 8}')
ORDER  BY id;
```

```
 id |     sku
----+-------------
 12 | LGT-LMP-TBL
 13 | LGT-PND-RTN
```

In your app, pass `'{"min": 8}'` as a **parameter** (`$1`). Never build the path string from user input (Lesson 13.4).

### ⚠️ Trap: `@?` and `@@` swallow errors

Forget to supply the variable:

```sql
SELECT jsonb_path_exists(attributes, '$.wattage ? (@ > $min)') FROM products WHERE id = 12;
```

```
ERROR:  could not find jsonpath variable "min"
```

The function form tells you. The **operator** form doesn't:

```sql
SELECT id, sku FROM products WHERE attributes @? '$.wattage ? (@ > $min)';
```

```
 id | sku
----+-----
(0 rows)
```

The `@?` and `@@` operators **suppress errors** and treat them as "no match". That's convenient for messy data, but it hides real bugs. When a jsonpath filter "finds nothing", test it with `jsonb_path_query()` to see the error.

### `lax` vs `strict`

Paths run in **lax** mode by default. Lax mode forgives structural mismatches: it unwraps arrays automatically, and treats a missing key as "nothing", not an error.

```sql
SELECT jsonb_path_query('{"colors": "red"}', 'lax $.colors[*]');     -- "red"  (treats a scalar as a 1-element array)
SELECT jsonb_path_query('{"colors": "red"}', 'strict $.colors[*]');
-- ERROR:  jsonpath wildcard array accessor can only be applied to an array
SELECT jsonb_path_query('{"a": 1}', 'strict $.b');
-- ERROR:  JSON object does not contain key "b"
SELECT jsonb_path_query('{"a": 1}', 'lax $.b');                      -- (0 rows)
```

Lax unwrapping can surprise you. "Products with 3 or more colours":

```sql
SELECT sku FROM products WHERE attributes @? '$.colors ? (@.size() >= 3)';
-- (0 rows)   ← wrong!
```

In lax mode, the filter `? (…)` **unwraps the array first**, so `@` is each colour **string**, never the array. Ask for the size first, or use strict:

```sql
SELECT sku FROM products WHERE attributes @? '$.colors.size() ? (@ >= 3)' ORDER BY id;
SELECT sku FROM products WHERE attributes @? 'strict $.colors ? (@.size() >= 3)' ORDER BY id;
```

```
     sku
-------------
 KIT-MUG-350
 TEX-CUS-CTN
```

---

## 9. Turning JSON into rows

SQL is best at **rows**. These set-returning functions turn JSON into rows, so you can use `GROUP BY`, joins and window functions on it.

### Objects → key/value rows

```sql
SELECT key, value, jsonb_typeof(value) FROM products, jsonb_each(attributes) WHERE id = 1;
```

```
       key       |             value             | jsonb_typeof
-----------------+-------------------------------+--------------
 colors          | ["white", "sage", "charcoal"] | array
 material        | "ceramic"                     | string
 capacity_ml     | 350                           | number
 dishwasher_safe | true                          | boolean
```

(`jsonb_each_text` does the same but returns `value` as text.)

`FROM products, jsonb_each(attributes)` is an implicit **LATERAL** join (Lesson 4.4): for each product, the function produces its rows.

**A schema audit you'll actually run**: which keys exist, with which types, and how often?

```sql
SELECT key, jsonb_typeof(value) AS type, count(*)
FROM   products, jsonb_each(attributes)
GROUP  BY 1, 2
ORDER  BY 1, 2;
```

```
       key       |  type   | count
-----------------+---------+-------
 battery         | string  |     1
 bulb            | string  |     4
 capacity_ml     | number  |     3
 care            | null    |     1
 colors          | array   |     4
 color_temp_k    | number  |     3
 diameter_cm     | number  |     3
 dimensions_cm   | object  |     5
 dimmable        | boolean |     3
 dishwasher_safe | boolean |     3
 height_cm       | number  |     1
 length_m        | number  |     1
 material        | string  |    15
 pieces          | number  |     2
 power           | string  |     1
 stovetop        | array   |     2
 wattage         | number  |     4
```

If one key shows up **twice** with two types (say `wattage | number | 3` and `wattage | string | 1`), you've found the row that will break your casts in section 5. Run this regularly on any JSONB column fed by an app or a supplier. It also catches typos such as `capactiy_ml`.

### Arrays → one row per element

"Which colours do we sell, and in which products?"

```sql
SELECT color, count(*), string_agg(sku, ', ' ORDER BY sku)
FROM   products, jsonb_array_elements_text(attributes -> 'colors') AS color
GROUP  BY color
ORDER  BY count(*) DESC, color;
```

```
  color   | count |       string_agg
----------+-------+-------------------------
 white    |     2 | DEC-FRM-A4, KIT-MUG-350
 black    |     1 | DEC-FRM-A4
 charcoal |     1 | KIT-MUG-350
 ivory    |     1 | TEX-CUS-CTN
 natural  |     1 | TEX-NAP-LIN
 olive    |     1 | TEX-CUS-CTN
 rust     |     1 | TEX-CUS-CTN
 sage     |     1 | KIT-MUG-350
```

Products with no `colors` key give `NULL` to the function, which produces zero rows, so the comma (inner) join drops those products. Use `LEFT JOIN LATERAL … ON true` if you need to keep them.

Add `WITH ORDINALITY` to keep the position:

```sql
SELECT sku, color, ord
FROM   products, jsonb_array_elements_text(attributes -> 'colors') WITH ORDINALITY AS t(color, ord)
WHERE  id = 16;
```

```
     sku     | color | ord
-------------+-------+-----
 TEX-CUS-CTN | ivory |   1
 TEX-CUS-CTN | rust  |   2
 TEX-CUS-CTN | olive |   3
```

### JSON → typed columns: `jsonb_to_record(set)`

Describe the columns you want, and PostgreSQL pulls out the keys and **casts** them:

```sql
SELECT p.sku, r.*
FROM   products p,
       jsonb_to_record(p.attributes) AS r(wattage numeric, bulb text, color_temp_k int, dimmable boolean)
WHERE  p.attributes ? 'wattage'
ORDER  BY p.id;
```

```
     sku     | wattage | bulb | color_temp_k | dimmable
-------------+---------+------+--------------+----------
 LGT-LMP-TBL |       9 | E27  |         2700 | t
 LGT-PND-RTN |      12 | E27  |         3000 | f
 LGT-LMP-DSK |       7 | LED  |         4000 | t
 LGT-STR-LED |     4.5 | LED  |            ∅ | ∅
```

Missing keys become NULL, and keys you don't list are ignored. `jsonb_to_recordset` does the same for an **array of objects**, one row per element. Section 13 uses it for the supplier feed.

---

## 10. Changing JSON

Every change **writes a whole new value**: `jsonb` has no in-place edit. These functions and operators build the new document for you.

| Tool | Does |
|---|---|
| `a \|\| b` | merge objects (**top level only**, right side wins) or concatenate arrays |
| `doc - 'key'` / `doc - '{k1,k2}'::text[]` | remove key(s) (or a string element from an array) |
| `doc - 2` | remove array element by index |
| `doc #- '{a,b}'` | remove at a path |
| `jsonb_set(doc, path, value [, create_missing])` | set a value at a path |
| `jsonb_insert(doc, path, value [, after])` | insert into an array (or add a new key) |

```sql
-- Merge: add or overwrite keys
SELECT attributes || '{"dishwasher_safe": true, "warranty_months": 12}' FROM products WHERE id = 3;
-- {"material": "steel", "stovetop": ["gas", "induction"], "capacity_ml": 1700, "dishwasher_safe": true, "warranty_months": 12}

-- Remove one key, or several
SELECT attributes - 'dimmable'                 FROM products WHERE id = 12;
-- {"bulb": "E27", "wattage": 9, "color_temp_k": 2700}
SELECT attributes - '{dimmable,bulb}'::text[]  FROM products WHERE id = 12;
-- {"wattage": 9, "color_temp_k": 2700}

-- Remove a nested key
SELECT attributes #- '{dimensions_cm,h}' FROM products WHERE id = 2;
-- {"material": "bamboo", "dimensions_cm": {"l": 45, "w": 30}}

-- Replace an array element / insert before or after one
SELECT jsonb_set(attributes,    '{colors,1}',  '"forest"')       FROM products WHERE id = 1;
-- {"colors": ["white", "forest", "charcoal"], ...}
SELECT jsonb_insert(attributes, '{colors,1}',  '"forest"')       FROM products WHERE id = 1;
-- {"colors": ["white", "forest", "sage", "charcoal"], ...}
SELECT jsonb_insert(attributes, '{colors,-1}', '"navy"', true)   FROM products WHERE id = 1;
-- {"colors": ["white", "sage", "charcoal", "navy"], ...}
```

Note that the third argument of `jsonb_set` must be **jsonb**: `'"forest"'` (a JSON string, with double quotes inside), not `'forest'`. For a value from a column or parameter, use `to_jsonb($1)`.

A real update, with the result checked by `RETURNING`:

```sql
UPDATE products
SET    attributes = attributes || jsonb_build_object('warranty_months', 24)
WHERE  attributes ? 'wattage'
RETURNING id, sku, attributes ->> 'warranty_months' AS warranty;
```

```
 id |     sku     | warranty
----+-------------+----------
 12 | LGT-LMP-TBL | 24
 13 | LGT-PND-RTN | 24
 14 | LGT-LMP-DSK | 24
 15 | LGT-STR-LED | 24
```

### Four ways a JSON update silently goes wrong

**1. `||` is a shallow merge: it replaces nested objects.** "Add a height of 5 to the tray's dimensions":

```sql
SELECT attributes || '{"dimensions_cm": {"h": 5}}' FROM products WHERE id = 2;
-- {"material": "bamboo", "dimensions_cm": {"h": 5}}            ← l and w are GONE
SELECT jsonb_set(attributes, '{dimensions_cm,h}', '5') FROM products WHERE id = 2;
-- {"material": "bamboo", "dimensions_cm": {"h": 5, "l": 45, "w": 30}}   ✅
```

**2. `jsonb_set` won't create missing parents, and gives no error.** It creates the **last** key in the path if it's missing (unless `create_missing` is `false`), but not the levels above it:

```sql
SELECT jsonb_set(attributes, '{dimensions_cm,depth}', '3') FROM products WHERE id = 10;
-- {"material": "terracotta", "height_cm": 25}     ← unchanged, no error (the vase has no dimensions_cm)
```

**3. A SQL NULL value wipes out the whole document.** `jsonb_set` is a *strict* function: if **any** argument is NULL, the result is NULL. An app sends "warranty unknown" as NULL:

```sql
UPDATE products
SET    attributes = jsonb_set(attributes, '{warranty_months}', to_jsonb(NULL::int))
WHERE  id = 12;
```

```
ERROR:  null value in column "attributes" of relation "products" violates not-null constraint
```

Migration 006's `NOT NULL` caught it. **Without it, the lamp's attributes would be silently replaced by NULL.** Use `jsonb_set_lax` (PG 13+), which lets you choose what NULL means:

```sql
SELECT jsonb_set_lax(attributes, '{warranty_months}', NULL)                        FROM products WHERE id = 12;
-- {..., "warranty_months": null}        (default: store JSON null)
SELECT jsonb_set_lax(attributes, '{dimmable}', NULL, true, 'delete_key')           FROM products WHERE id = 12;
-- {"bulb": "E27", "wattage": 9, "color_temp_k": 2700}    (NULL means "remove the key")
```

Options: `'use_json_null'` (default), `'delete_key'`, `'return_target'` (leave the document unchanged), `'raise_exception'`. Remember: **SQL NULL is not JSON `null`.** `to_jsonb(NULL::int) IS NULL` is **true**, while `'null'::jsonb IS NULL` is **false**.

**4. Without a `WHERE`, every row is rewritten, even when nothing changes.**

```sql
UPDATE products SET attributes = jsonb_set(attributes, '{dimensions_cm,unit}', '"cm"');
-- UPDATE 18    ← only 5 products have dimensions_cm. The other 13 were rewritten unchanged.
```

Each rewritten row is a new row version (Lesson 11.1), with index updates and WAL, for nothing. **Always filter to the rows that need the change:** `WHERE attributes ? 'dimensions_cm'`.

**Cleaning up explicit nulls** (section 6's rule):

```sql
UPDATE products SET attributes = attributes - 'care'
WHERE  attributes @> '{"care": null}'
RETURNING sku, attributes;
```

```
     sku     |                         attributes
-------------+-------------------------------------------------------------
 TEX-THR-WOL | {"material": "wool", "dimensions_cm": {"l": 180, "w": 130}}
```

(`jsonb_strip_nulls(attributes)` removes **every** key whose value is `null`, at every level.)

---

## 11. Building JSON: an API response straight from SQL

The ShopNest API needs `GET /orders/9` to return the order with its customer and line items. Instead of running 3 queries and assembling the result in JavaScript, build the JSON in one query:

```sql
SELECT jsonb_pretty(
         jsonb_build_object(
           'order_id', o.id,
           'status',   o.status,
           'customer', jsonb_build_object('name', c.full_name, 'email', c.email),
           'total',    o.total_amount,
           'items',    (SELECT jsonb_agg(jsonb_build_object(
                                 'sku', p.sku, 'name', p.name,
                                 'qty', oi.quantity, 'line_total', oi.line_total)
                               ORDER BY p.sku)
                        FROM   order_items oi JOIN products p ON p.id = oi.product_id
                        WHERE  oi.order_id = o.id)
         )) AS body
FROM   orders o JOIN customers c ON c.id = o.customer_id
WHERE  o.id = 9;
```

```
 {
     "items": [
         {
             "qty": 3,
             "sku": "DEC-FRM-A4",
             "name": "Photo Frame",
             "line_total": 29.97
         },
         {
             "qty": 2,
             "sku": "KIT-SPN-SET",
             "name": "Wooden Spoon Set",
             "line_total": 19.98
         }
     ],
     "total": 49.95,
     "status": "pending",
     "customer": {
         "name": "Sadia Rahman",
         "email": "sadia.r@mail.com"
     },
     "order_id": 9
 }
```

(psql shows `+` at the end of each line of `jsonb_pretty` output. They're psql's line-wrap marks and are omitted here. In the app you'd drop `jsonb_pretty`.)

| Function | Builds |
|---|---|
| `jsonb_build_object(k1, v1, k2, v2, …)` | an object from pairs |
| `jsonb_build_array(a, b, …)` | an array |
| `to_jsonb(anything)` | JSON from a value, **including a whole row**: `to_jsonb(c)` |
| `jsonb_agg(expr ORDER BY …)` | aggregate rows into an array |
| `jsonb_object_agg(key, value)` | aggregate rows into an object |

```sql
SELECT to_jsonb(c) - 'created_at' FROM categories c WHERE id = 1;
-- {"id": 1, "name": "Kitchen", "slug": "kitchen"}

SELECT jsonb_object_agg(sku, price ORDER BY sku) FROM products WHERE category_id = 3;
-- {"LGT-LMP-DSK": 32.50, "LGT-LMP-TBL": 40.00, "LGT-PND-RTN": 129.00, "LGT-STR-LED": 14.99}
```

Numeric values stay **numbers** (`32.50`, not `"32.50"`), and `numeric` keeps its exact digits. In JavaScript, `JSON.parse` turns them into floating-point numbers, so many APIs send money as strings. Decide on that format once, for the whole API.

### ⚠️ Trap: `jsonb_agg` over a LEFT JOIN gives `[null]`

"Every category with its products", where Garden has none (Lesson 4.1):

```sql
SELECT c.slug, jsonb_agg(p.sku)
FROM   categories c LEFT JOIN products p ON p.category_id = c.id
WHERE  c.slug = 'garden'
GROUP  BY c.slug;
```

```
  slug  | jsonb_agg
--------+-----------
 garden | [null]
```

The LEFT JOIN produced one row with `p.sku = NULL`, and `jsonb_agg` (unlike `sum` or `count(col)`) **keeps NULLs**. Your frontend now gets an "empty" category with one `null` product. `coalesce(jsonb_agg(...), '[]')` **doesn't** help, because `[null]` isn't SQL NULL. Filter out the NULLs, **then** coalesce:

```sql
SELECT c.slug,
       coalesce(jsonb_agg(p.sku ORDER BY p.sku) FILTER (WHERE p.id IS NOT NULL), '[]') AS skus
FROM   categories c LEFT JOIN products p ON p.category_id = c.id
GROUP  BY c.slug
ORDER  BY c.slug;
```

```
    slug    |                                            skus
------------+---------------------------------------------------------------------------------------------
 garden     | []
 home-decor | ["DEC-CLK-WAL", "DEC-FRM-A4", "DEC-MIR-RND", "DEC-RUG-JUT", "DEC-VAS-TER"]
 kitchen    | ["KIT-JAR-GLS", "KIT-KETL-STL", "KIT-MUG-350", "KIT-PAN-CI", "KIT-SPN-SET", "KIT-TRAY-BMB"]
 lighting   | ["LGT-LMP-DSK", "LGT-LMP-TBL", "LGT-PND-RTN", "LGT-STR-LED"]
 textiles   | ["TEX-CUS-CTN", "TEX-NAP-LIN", "TEX-THR-WOL"]
```

`FILTER` leaves the aggregate with no rows, which makes it SQL NULL, and then `coalesce` replaces that with `[]`.

### The SQL-standard syntax (PG 16 and PG 17+)

PostgreSQL 16 added the SQL standard's JSON syntax next to the `jsonb_*` functions:

```sql
-- PG 16+: validate text before casting it
SELECT s, s IS JSON AS valid, s IS JSON OBJECT AS is_object
FROM  (VALUES ('{"a":1}'), ('[1,2]'), ('{a:1}'), ('')) v(s);
```

```
    s    | valid | is_object
---------+-------+-----------
 {"a":1} | t     | t
 [1,2]   | t     | f
 {a:1}   | f     | f
         | f     | f
```

This is useful in imports: `WHERE raw IS JSON` finds rows that would make `raw::jsonb` fail.

```sql
-- PG 16+: standard constructors (they return json, not jsonb; note the " : " spacing)
SELECT JSON_OBJECT('sku': sku, 'price': price) FROM products WHERE id = 1;
-- {"sku" : "KIT-MUG-350", "price" : 12.50}
SELECT JSON_ARRAYAGG(sku ORDER BY sku) FROM products WHERE category_id = 3;
-- ["LGT-LMP-DSK", "LGT-LMP-TBL", "LGT-PND-RTN", "LGT-STR-LED"]
```

**PG 17 added** `JSON_VALUE`, `JSON_QUERY`, `JSON_EXISTS` and `JSON_TABLE`. Your local server is **PG 16**, so I couldn't run these. Try them on a PG 17/18 server (the Docker setup from Lesson 1.2):

```sql
-- PG 17+ only
SELECT sku, JSON_VALUE(attributes, '$.wattage' RETURNING numeric) AS wattage
FROM   products
WHERE  JSON_EXISTS(attributes, '$.wattage');

SELECT f.supplier, jt.*
FROM   supplier_feed f,
       JSON_TABLE(f.payload, '$.items[*]'
                  COLUMNS (sku   text          PATH '$.sku',
                           stock int           PATH '$.stock',
                           cost  numeric(12,2) PATH '$.cost')) AS jt;
```

On PG 16, use `(attributes ->> 'wattage')::numeric` / `attributes ? 'wattage'` and `jsonb_to_recordset` (section 13) instead. They do the same job.

---

## 12. Guarding and indexing JSONB

### `CHECK` constraints

JSONB is flexible, but that doesn't mean *anything* should be allowed. Migration 006 already requires an object:

```sql
UPDATE products SET attributes = '["oops"]' WHERE id = 1;
-- ERROR:  new row for relation "products" violates check constraint "products_attributes_object_chk"
UPDATE products SET attributes = 'null' WHERE id = 1;          -- JSON null, which is not SQL NULL!
-- ERROR:  new row for relation "products" violates check constraint "products_attributes_object_chk"
UPDATE products SET attributes = NULL WHERE id = 1;
-- ERROR:  null value in column "attributes" of relation "products" violates not-null constraint
```

Guard the keys that your queries **cast**, so section 5's "one bad row breaks the report" can't happen:

```sql
ALTER TABLE products ADD CONSTRAINT products_attr_wattage_chk
  CHECK (NOT attributes ? 'wattage' OR jsonb_typeof(attributes -> 'wattage') = 'number');

UPDATE products SET attributes = jsonb_set(attributes, '{wattage}', '"9W"') WHERE id = 12;
```

```
ERROR:  new row for relation "products" violates check constraint "products_attr_wattage_chk"
DETAIL:  Failing row contains (12, 3, LGT-LMP-TBL, Table Lamp, ..., {"bulb": "E27", "wattage": "9W", "dimmable": true, "color_temp_k...).
```

Read the check as "**either** there's no wattage, **or** it's a number". The same pattern works for any key: `jsonb_typeof(...) = 'boolean'`, `(attributes->>'capacity_ml')::int > 0`, and so on. Don't try to write a full JSON Schema in CHECKs, though. Guard the handful of keys that queries depend on, and validate the rest in the app.

### GIN indexes: a first look

Migration 006 created `products_attributes_gin_idx` with `jsonb_path_ops`. With 18 rows PostgreSQL would rather scan the table, so to **see** whether the index *can* be used, we discourage sequential scans for the session:

```sql
SET enable_seqscan = off;

EXPLAIN (COSTS OFF) SELECT sku FROM products WHERE attributes @> '{"material": "wood"}';
```

```
 Bitmap Heap Scan on products
   Recheck Cond: (attributes @> '{"material": "wood"}'::jsonb)
   ->  Bitmap Index Scan on products_attributes_gin_idx
         Index Cond: (attributes @> '{"material": "wood"}'::jsonb)
```

```sql
EXPLAIN (COSTS OFF) SELECT sku FROM products WHERE attributes @? '$.wattage ? (@ > 5)';
```

```
 Bitmap Heap Scan on products
   Recheck Cond: (attributes @? '$."wattage"?(@ > 5)'::jsonpath)
   ->  Bitmap Index Scan on products_attributes_gin_idx
         Index Cond: (attributes @? '$."wattage"?(@ > 5)'::jsonpath)
```

```sql
EXPLAIN (COSTS OFF) SELECT sku FROM products WHERE attributes ? 'wattage';
```

```
 Seq Scan on products
   Filter: (attributes ? 'wattage'::text)
```

Even with sequential scans discouraged, **`?` can't use a `jsonb_path_ops` index.** There are two GIN operator classes for jsonb:

| | `jsonb_ops` (default: `USING gin (attributes)`) | `jsonb_path_ops` |
|---|---|---|
| Supports | `@>`, `@?`, `@@`, **`?`, `?\|`, `?&`** | `@>`, `@?`, `@@` |
| Size / speed | bigger | **smaller and faster** for `@>` |

I tested the default class too: with `CREATE INDEX … USING gin (attributes)`, the `?` query becomes a `Bitmap Index Scan`. Pick the class that matches the operators your app uses. ShopNest filters with `@>` and jsonpath, so it uses `jsonb_path_ops`.

**Neither GIN class helps `->>` comparisons.** For a key you filter on constantly, use an **expression index** (B-tree):

```sql
EXPLAIN (COSTS OFF) SELECT sku FROM products WHERE attributes ->> 'material' = 'wood';
--  Seq Scan on products
--    Filter: ((attributes ->> 'material'::text) = 'wood'::text)

CREATE INDEX products_material_idx ON products ((attributes ->> 'material'));

EXPLAIN (COSTS OFF) SELECT sku FROM products WHERE attributes ->> 'material' = 'wood';
--  Index Scan using products_material_idx on products
--    Index Cond: ((attributes ->> 'material'::text) = 'wood'::text)

RESET enable_seqscan;
```

The query must use **exactly** the indexed expression. `attributes -> 'material' = '"wood"'` won't use this index. Lesson 9.3 covers GIN in depth.

---

## 13. Lab: importing a supplier's JSON feed

Suppliers send stock updates as JSON. ShopNest stores each payload **raw** (so nothing is lost and it can be replayed), then reads it with SQL. Create `labs/supplier_feed.sql`:

```sql
-- labs/supplier_feed.sql
DROP TABLE IF EXISTS shop.supplier_feed;
CREATE TABLE shop.supplier_feed (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    supplier    text        NOT NULL,
    received_at timestamptz NOT NULL DEFAULT now(),
    payload     jsonb       NOT NULL
);

INSERT INTO shop.supplier_feed (supplier, received_at, payload) VALUES
('DhakaCrafts', '2026-12-16 04:00+00', '{
  "batch": "DC-2026-12-16",
  "currency": "USD",
  "items": [
    {"sku": "KIT-MUG-350", "stock": 150,  "cost": 6.20},
    {"sku": "DEC-VAS-TER", "stock": "12", "cost": 9.50},
    {"sku": "lgt-lmp-dsk", "stock": 25,   "cost": 15.00},
    {"sku": "KIT-BWL-WOD", "stock": 40,   "cost": 4.00, "attrs": {"material": "wood"}},
    {"sku": "TEX-THR-WOL", "stock": null, "cost": 21.00}
  ]
}'),
('NorthLoom', '2026-12-16 06:30+00', '{
  "batch": "NL-0042",
  "currency": "USD",
  "items": [
    {"sku": "TEX-CUS-CTN", "stock": 80, "cost": 4.10},
    {"sku": "TEX-NAP-LIN", "stock": 35, "cost": 7.25}
  ]
}');
```

Real feeds are messy, and this one includes four typical problems: a number sent as a string (`"12"`), a lowercase SKU, a product ShopNest doesn't sell, and a `null` stock.

**Step 1: overview.**

```sql
SELECT id, supplier, payload ->> 'batch' AS batch,
       jsonb_array_length(payload -> 'items') AS items
FROM   supplier_feed ORDER BY id;
```

```
 id |  supplier   |     batch     | items
----+-------------+---------------+-------
  1 | DhakaCrafts | DC-2026-12-16 |     5
  2 | NorthLoom   | NL-0042       |     2
```

**Step 2: look at the raw types first.**

```sql
SELECT f.supplier, item ->> 'sku' AS sku, item -> 'stock' AS stock,
       jsonb_typeof(item -> 'stock') AS stock_type
FROM   supplier_feed f, jsonb_array_elements(f.payload -> 'items') AS item
ORDER  BY f.id, sku;
```

```
  supplier   |     sku     | stock | stock_type
-------------+-------------+-------+------------
 DhakaCrafts | DEC-VAS-TER | "12"  | string
 DhakaCrafts | KIT-BWL-WOD | 40    | number
 DhakaCrafts | KIT-MUG-350 | 150   | number
 DhakaCrafts | lgt-lmp-dsk | 25    | number
 DhakaCrafts | TEX-THR-WOL | null  | null
 NorthLoom   | TEX-CUS-CTN | 80    | number
 NorthLoom   | TEX-NAP-LIN | 35    | number
```

**Step 3: typed rows with `jsonb_to_recordset`.**

```sql
SELECT f.supplier, i.*
FROM   supplier_feed f,
       jsonb_to_recordset(f.payload -> 'items')
         AS i(sku text, stock int, cost numeric(12,2), attrs jsonb)
ORDER  BY f.id, i.sku;
```

```
  supplier   |     sku     | stock | cost  |        attrs
-------------+-------------+-------+-------+----------------------
 DhakaCrafts | DEC-VAS-TER |    12 |  9.50 | ∅
 DhakaCrafts | KIT-BWL-WOD |    40 |  4.00 | {"material": "wood"}
 DhakaCrafts | KIT-MUG-350 |   150 |  6.20 | ∅
 DhakaCrafts | lgt-lmp-dsk |    25 | 15.00 | ∅
 DhakaCrafts | TEX-THR-WOL |     ∅ | 21.00 | ∅
 NorthLoom   | TEX-CUS-CTN |    80 |  4.10 | ∅
 NorthLoom   | TEX-NAP-LIN |    35 |  7.25 | ∅
```

The string `"12"` was converted to the integer 12 without complaint, and JSON `null` became SQL NULL. But a value that **can't** be converted stops everything:

```sql
SELECT * FROM jsonb_to_recordset('[{"sku":"X","stock":"twelve"}]') AS i(sku text, stock int);
-- ERROR:  invalid input syntax for type integer: "twelve"
SELECT * FROM jsonb_to_recordset('[{"sku":"X","stock":12.5}]')     AS i(sku text, stock int);
-- ERROR:  invalid input syntax for type integer: "12.5"
```

For untrusted feeds, run the Step 2 type check first, or read `stock` as `text` and validate it with a regex before casting (Lesson 5.6).

**Step 4: a reconciliation report.** What would the sync do?

```sql
WITH feed AS (
    SELECT f.supplier, upper(i.sku) AS sku, i.stock, i.cost
    FROM   supplier_feed f,
           jsonb_to_recordset(f.payload -> 'items') AS i(sku text, stock int, cost numeric(12,2))
)
SELECT feed.supplier, feed.sku, p.stock AS our_stock, feed.stock AS their_stock,
       CASE WHEN p.id IS NULL         THEN 'unknown SKU'
            WHEN feed.stock IS NULL   THEN 'no stock value'
            WHEN feed.stock <> p.stock THEN 'update'
            ELSE 'ok' END AS action
FROM   feed LEFT JOIN products p ON p.sku = feed.sku
ORDER  BY feed.supplier, feed.sku;
```

```
  supplier   |     sku     | our_stock | their_stock |     action
-------------+-------------+-----------+-------------+----------------
 DhakaCrafts | DEC-VAS-TER |         8 |          12 | update
 DhakaCrafts | KIT-BWL-WOD |         ∅ |          40 | unknown SKU
 DhakaCrafts | KIT-MUG-350 |       120 |         150 | update
 DhakaCrafts | LGT-LMP-DSK |        18 |          25 | update
 DhakaCrafts | TEX-THR-WOL |         0 |           ∅ | no stock value
 NorthLoom   | TEX-CUS-CTN |        60 |          80 | update
 NorthLoom   | TEX-NAP-LIN |        35 |          35 | ok
```

Without `upper()`, the desk lamp would show up as an "unknown SKU". **Step 5: apply it** (only the rows that change, as section 10 recommends):

```sql
WITH feed AS (
    SELECT upper(i.sku) AS sku, i.stock
    FROM   supplier_feed f,
           jsonb_to_recordset(f.payload -> 'items') AS i(sku text, stock int)
    WHERE  i.stock IS NOT NULL
)
UPDATE products p
SET    stock = feed.stock, updated_at = now()
FROM   feed
WHERE  p.sku = feed.sku AND p.stock <> feed.stock
RETURNING p.sku, p.stock;
```

```
     sku     | stock
-------------+-------
 KIT-MUG-350 |   150
 DEC-VAS-TER |    12
 LGT-LMP-DSK |    25
 TEX-CUS-CTN |    80
```

If two suppliers sent the **same** SKU, `UPDATE … FROM` would pick one of them unpredictably. Lesson 7.2 (`ON CONFLICT` / `MERGE`) handles that properly, and also inserts the unknown SKUs.

---

## 14. When _not_ to use JSONB

| Smell | Why it hurts | Do this instead |
|---|---|---|
| `price`, `stock`, `status` inside JSON | No cheap `CHECK`/`NOT NULL`, every query casts, planner has poor statistics, and every stock change rewrites the whole document | Real columns |
| IDs of other rows in JSON (`"customer_id": 7`) | **No foreign keys**: you get orphans and nothing stops a delete | A real FK column or junction table |
| A JSON array you constantly append to (order history, a comment list) | Each append rewrites the whole document, which grows until it's TOASTed (Lesson 11.7). Concurrent appends conflict | A child table (`order_events`) |
| Every row has the same keys | You've reinvented columns, without types | Columns |
| You `GROUP BY` / `JOIN` on a JSON key in every report | Casts everywhere, poor estimates | Promote it to a column |

**Good fits:** optional, varying specs (this lesson); raw payloads you must keep (webhooks, supplier feeds, audit "before/after" snapshots in Lesson 8.3); user preferences; API response caching.

> 🧭 **Promotion rule:** when a JSON key becomes important (filtered, joined, constrained), **promote it to a column**. Add the column, backfill it with `UPDATE … SET col = (attributes->>'key')::type`, then remove the key. Lesson 12.4 shows how to do that safely on a large table.

---

## 15. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Comparing `->>` text with numbers | `'12' > '5'` is false: rows are missing and sorting is wrong | Cast: `(attributes->>'k')::numeric`, or jsonpath `@? '$.k ? (@ > 5)'` |
| `attributes -> 'k' - 'x'` with no parentheses | `operator is not unique` | `(attributes -> 'k') - 'x'` |
| `->> 'k' IS NULL` to find JSON nulls | Also matches **missing** keys | `@> '{"k": null}'` or `jsonb_typeof(...) = 'null'`, or don't store nulls |
| `\|\|` to update a nested object | Sibling keys are deleted | `jsonb_set(doc, '{parent,child}', value)` |
| `jsonb_set` on a missing parent path | Nothing changes, no error | Create the parent first, or check with `?` |
| `jsonb_set(…, NULL)` | **The whole document becomes NULL** | `jsonb_set_lax`, `coalesce(to_jsonb($1), 'null')`, plus `NOT NULL` on the column |
| `jsonb_set(doc, '{k}', 'forest')` | `invalid input syntax for type json` | The value must be JSON: `'"forest"'` or `to_jsonb('forest'::text)` |
| `VALUES (… '{…}')` used as a table, assigned to jsonb | `is of type jsonb but expression is of type text` | Cast: `v.col::jsonb` |
| `jsonb_agg` over a LEFT JOIN | `[null]` for empty groups | `coalesce(jsonb_agg(x) FILTER (WHERE x IS NOT NULL), '[]')` |
| Trusting `@?` / `@@` when they find nothing | Errors (missing variables, bad paths) are swallowed | Test with `jsonb_path_query()` / `jsonb_path_exists()` |
| Lax mode with `? (@.size() …)` on arrays | Filter runs on elements, not the array | `$.arr.size() ? (@ >= 3)` or `strict` |
| `jsonb_path_ops` index plus the `?` operator | Seq scan, index ignored | Use `@>` / jsonpath, or a `jsonb_ops` index |
| Business-critical fields in JSON | No FKs/CHECKs, casts everywhere | Real columns: JSON is for the *optional* part |
| Relying on key order | Keys come back reordered | Use arrays when order matters |

---

## 16. Exercises

Run `./seeds/reset.sh` first, and wrap anything that changes data in `BEGIN … ROLLBACK`.

**Q1.** List products with a capacity of **1000 ml or more**, showing the capacity as an integer. Write it twice: once with a cast, once with jsonpath.

**Q2.** Find every product made of **glass**, using containment.

**Q3.** Count products per `material`, most common first. Products with no material should show as `(none)`.

**Q4.** Find products available in **3 or more colours**. Write one version with `jsonb_array_length` and one with jsonpath. Explain why `'$.colors ? (@.size() >= 3)'` returns nothing.

**Q5.** Add `"eco_certified": true` to the attributes of every product tagged `eco` (Lesson 3.4's tags), in **one** `UPDATE`. How many rows change?

**Q6.** (a) Change the Rattan Pendant's `color_temp_k` to 2700. (b) Remove the `power` key from the LED String Lights. Use `RETURNING` to show the results.

**Q7.** Build **one** JSON array: one object per category (**including Garden**), `{"category": …, "products": [{"sku": …, "price": …}]}`, listing only products priced **50 or more**, most expensive first. Categories with none must have `[]`, not `[null]` or `null`.

**Q8.** A colleague says: "`WHERE attributes ->> 'wattage' > '5'` works, I tested it on the desk lamp." Show why it's wrong, and give two correct versions.

**Q9.** For the textile products, show whether `care` is **missing**, an **explicit JSON null**, or **has a value**.

**Q10. (Design)** The product manager suggests: "Let's put `price` and `stock` inside `attributes` too, so everything about a product is in one place." Give at least four concrete reasons why not, from this lesson and earlier ones.

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
SELECT sku, (attributes ->> 'capacity_ml')::int AS capacity_ml
FROM   products
WHERE  (attributes ->> 'capacity_ml')::int >= 1000
ORDER  BY capacity_ml;
```
```
     sku      | capacity_ml
--------------+-------------
 KIT-JAR-GLS  |        1000
 KIT-KETL-STL |        1700
```
```sql
SELECT sku FROM products WHERE attributes @? '$.capacity_ml ? (@ >= 1000)' ORDER BY id;
-- KIT-KETL-STL, KIT-JAR-GLS
```
The jsonpath version needs no cast and can use the GIN index.

**A2.**
```sql
SELECT id, sku, name FROM products WHERE attributes @> '{"material": "glass"}' ORDER BY id;
```
```
 id |     sku     |       name
----+-------------+-------------------
  5 | KIT-JAR-GLS | Glass Storage Jar
 11 | DEC-MIR-RND | Round Mirror
```

**A3.**
```sql
SELECT coalesce(attributes ->> 'material', '(none)') AS material, count(*)
FROM   products
GROUP  BY 1
ORDER  BY count(*) DESC, material;
```
```
  material  | count
------------+-------
 (none)     |     3
 wood       |     3
 glass      |     2
 bamboo     |     1
 cast iron  |     1
 ceramic    |     1
 cotton     |     1
 jute       |     1
 linen      |     1
 rattan     |     1
 steel      |     1
 terracotta |     1
 wool       |     1
```
(The three with no material are the table, desk and string lamps.)

**A4.**
```sql
SELECT sku, attributes -> 'colors' AS colors
FROM   products
WHERE  jsonb_array_length(attributes -> 'colors') >= 3
ORDER  BY id;
```
```
     sku     |            colors
-------------+-------------------------------
 KIT-MUG-350 | ["white", "sage", "charcoal"]
 TEX-CUS-CTN | ["ivory", "rust", "olive"]
```
```sql
SELECT sku FROM products WHERE attributes @? '$.colors.size() ? (@ >= 3)' ORDER BY id;
-- or: 'strict $.colors ? (@.size() >= 3)'
```
In the default **lax** mode, a filter applied to an array **unwraps** it first, so `@` is each colour string, never the whole array, and a string's `.size()` is never ≥ 3. Calling `.size()` **before** the filter, or switching to `strict`, fixes it. (`jsonb_array_length` on products without colours gets NULL, and `NULL >= 3` is filtered out, so it's safe.)

**A5.**
```sql
BEGIN;
UPDATE products p
SET    attributes = p.attributes || '{"eco_certified": true}'
FROM   product_tags pt JOIN tags t ON t.id = pt.tag_id
WHERE  pt.product_id = p.id AND t.name = 'eco'
RETURNING p.id, p.sku;
ROLLBACK;
```
**5 rows**: products 2, 4, 5, 8 and 13 (the tray, spoon set, jar, rug and pendant), in whatever order `RETURNING` produces. `||` is the right tool here because we're adding a top-level key, so the shallow merge is exactly what we want.

**A6.**
```sql
BEGIN;
UPDATE products SET attributes = jsonb_set(attributes, '{color_temp_k}', '2700')
WHERE  sku = 'LGT-PND-RTN' RETURNING attributes;
-- {"bulb": "E27", "wattage": 12, "dimmable": false, "material": "rattan", "color_temp_k": 2700}

UPDATE products SET attributes = attributes - 'power'
WHERE  sku = 'LGT-STR-LED' RETURNING attributes;
-- {"bulb": "LED", "wattage": 4.5, "length_m": 10}
ROLLBACK;
```
(`attributes || '{"color_temp_k": 2700}'` works for (a) as well, since the key is at the top level.)

**A7.**
```sql
SELECT jsonb_pretty(
         jsonb_agg(jsonb_build_object('category', c.name,
                                      'products', coalesce(x.items, '[]'))
                   ORDER BY c.name))
FROM   categories c
LEFT   JOIN LATERAL (
         SELECT jsonb_agg(jsonb_build_object('sku', p.sku, 'price', p.price)
                          ORDER BY p.price DESC) AS items
         FROM   products p
         WHERE  p.category_id = c.id AND p.price >= 50
       ) x ON true;
```
Result, shortened:
```
[
    {"category": "Garden",     "products": []},
    {"category": "Home Decor", "products": [{"sku": "DEC-RUG-JUT", "price": 89.00},
                                            {"sku": "DEC-MIR-RND", "price": 64.50}]},
    {"category": "Kitchen",    "products": [{"sku": "KIT-PAN-CI",  "price": 59.00}]},
    {"category": "Lighting",   "products": [{"sku": "LGT-PND-RTN", "price": 129.00}]},
    {"category": "Textiles",   "products": []}
]
```
The LATERAL subquery aggregates **only matching rows**, so an empty category gives `items = NULL` (no rows means a NULL aggregate), never `[null]`, and `coalesce` turns that into `[]`. Textiles is empty because its most expensive product, the wool throw, costs 49.00. Doing the price filter in an outer `WHERE` would have **removed** Garden and Textiles entirely, the ON-vs-WHERE trap from Lesson 4.1.

**A8.** `->>` returns **text**, so the comparison is between strings: `'7' > '5'` is true (which is why the desk lamp "worked"), but `'12' > '5'` is **false**:
```sql
SELECT '12' > '5' AS text_cmp, 12 > 5 AS num_cmp;
-- text_cmp = f, num_cmp = t
```
The 12 W pendant disappears. Correct versions:
```sql
WHERE (attributes ->> 'wattage')::numeric > 5        -- cast (add the CHECK from section 12 so the cast can't fail)
WHERE attributes @? '$.wattage ? (@ > 5)'            -- jsonpath: numeric comparison, can use the GIN index
```

**A9.**
```sql
SELECT sku,
       CASE WHEN NOT attributes ? 'care'                     THEN 'missing'
            WHEN jsonb_typeof(attributes -> 'care') = 'null' THEN 'json null'
            ELSE 'has value' END AS care_state
FROM   products WHERE category_id = 4 ORDER BY id;
```
```
     sku     | care_state
-------------+------------
 TEX-CUS-CTN | missing
 TEX-THR-WOL | json null
 TEX-NAP-LIN | missing
```
The order of the `WHEN`s matters (Lesson 5.4): check the key exists **first**, because for a missing key `jsonb_typeof(NULL)` is NULL and would fall through to `'has value'`.

**A10.** Reasons to keep `price` and `stock` as real columns:
1. **Constraints:** `CHECK (price >= 0)`, `CHECK (stock >= 0)` and `NOT NULL` are simple on columns. In JSON they need awkward `jsonb_typeof` checks, and a missing key slips through.
2. **Types:** every query would need `(attributes->>'price')::numeric`, the text-comparison trap is always one forgotten cast away, and one bad value (`"12.5O"`) breaks every report.
3. **Writes:** stock changes on **every order**. Each change would rewrite the whole attributes document (a new row version and GIN index entries), instead of one small integer.
4. **Generated columns and foreign keys:** `order_items` copies `unit_price` from `price`, and the generated `line_total` and other tables depend on these being real typed columns. You can't reference a JSON key in an FK, and generated columns and CHECKs get messier.
5. **Planner statistics:** PostgreSQL keeps statistics per column. For `attributes->>'price'` it has none (unless you add an expression index), so price-range queries get bad row estimates (Lesson 10.3).
6. **Indexing:** `WHERE price BETWEEN 10 AND 20 ORDER BY price` uses a plain B-tree. With JSON you'd need an expression index whose expression every query must match exactly.

Rule: **always-present, business-critical → columns. Optional, varying → JSONB.**

</details>

---

## Summary

- **Use `jsonb`**, not `json` (except to keep the exact original text). It's parsed, indexable, and has the operators.
- **Read:** `->` (jsonb), `->>` (text), `#>` / `#>>` (paths). Arrays are 0-based, and `-1` is the last element. **Use parentheses** around `->` when mixing it with `-` or `+`.
- **`->>` is text:** cast before comparing or sorting numbers, or use jsonpath.
- **Missing key ≠ JSON `null`.** `->>` hides the difference. Prefer leaving keys out to storing `null`.
- **Search:** `@>` for equality containment (including inside arrays), `?` / `?|` / `?&` for key existence, and jsonpath `@?` / `@@` for ranges and complex filters. `@?` and `@@` **swallow errors**.
- **Lax mode unwraps arrays.** Use `.size()` before a filter, or `strict`.
- **Rows from JSON:** `jsonb_each`, `jsonb_array_elements(_text)`, `jsonb_to_record(set)`. Run the key/type audit on every JSONB column.
- **Updates:** `||` (shallow!), `-`, `#-`, `jsonb_set` (won't create parents; **NULL wipes the document**, so use `jsonb_set_lax`), `jsonb_insert`. Always use a `WHERE`.
- **Build:** `jsonb_build_object`, `jsonb_agg`, `to_jsonb(row)`. Use `coalesce(jsonb_agg(x) FILTER (WHERE x IS NOT NULL), '[]')` for empty groups.
- **Guard** with `CHECK (jsonb_typeof(...) = 'object')` and per-key type checks. **Index** with GIN (`jsonb_path_ops` for `@>` and jsonpath, `jsonb_ops` if you also need `?`), or an expression B-tree for a single key.
- **Core fields in columns, optional specs in JSONB**, and promote keys that become important.
- New in the schema: **migration 006** (`products.attributes`) and **seed 004**.

**Next:** [Lesson 6.2: Arrays](2_arrays.md). PostgreSQL's native array type: `text[]` tags vs the `product_tags` junction table, `ANY`/`ALL`, `@>` and `&&` on arrays, `unnest` and `array_agg`, and when an array column is the right choice.
