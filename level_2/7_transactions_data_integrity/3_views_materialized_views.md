# Lesson 7.3: Views & Materialized Views

> **Level:** Intermediate · **Time:** about 90 minutes · **Needs:** Lessons 1.4 (roles, `shopnest_readonly`), 2.6 (`GROUP BY`), 4.1 (`JOIN`), 5.5 (time zones), 6.5 (full-text search, for Q10), 7.1 (transactions, locks), 7.2 (`ON CONFLICT`)

## What you'll learn

1. **Regular views**: a saved query that hides the `products`–`categories` join and the `is_published` filter, so a new endpoint can't leak draft products again
2. How PostgreSQL **inlines** a view: the plan for the view and for the hand-written join were **identical**, and why a filter on an aggregated view still read all **13,334 pages** of `orders`
3. Changing a view: what **`CREATE OR REPLACE VIEW`** allows, the four errors it gives, and how views **pin the columns** they use (`cannot alter type of a column used by a view or rule`)
4. **Who a view runs as**: by default the view's owner, so a role with no access to `products` read it anyway, and a view **ignored a Row-Level Security policy** (15 rows instead of 12). **`security_invoker = true`** fixes both
5. **Updatable views**: a row that vanished after an `UPDATE`, an `INSERT` that went in but never showed up, and **`WITH CHECK OPTION`** (`LOCAL` and `CASCADED`) to stop both
6. **Materialized views**: the dashboard over 1 million orders went from **254 ms** to **0.019 ms**; ten users went from **18** to **84,234** queries per second
7. **`REFRESH`** vs **`REFRESH … CONCURRENTLY`**: a reader **blocked for 550 ms** by a plain refresh and not blocked by a concurrent one, the **unique index** `CONCURRENTLY` needs, and its price: **5.4 s instead of 1.0 s** and **50,055 dead rows** on a 1-million-row view
8. Refreshing safely: the **`MAINTAIN`** privilege (PostgreSQL 17+), the fixed **`search_path`** during refresh, and why a refresh in a trigger turned a **3 ms** insert into **255 ms**
9. When to move on to an **incremental summary table**: one day's figures updated in **0.47 ms**

> 🔄 This lesson adds **migration 012** (`shop.published_catalog` and `shop.daily_sales_mv`, section 0) and one line to `seeds/reset.sh`. Section 5 loads a large lab data set (`labs/sales_history.sql`); `./seeds/reset.sh` removes it again. Section 6.1 needs **two psql terminals**, A and B.

All timings were measured on PostgreSQL 18.7 in a Podman container on a 12-core machine. Your numbers will differ; the ratios between them are what matter.

---

## 0. Setup: migration 012

Create `migrations/012_reporting_views.sql`:

```sql
-- migrations/012_reporting_views.sql
-- 1. Regular view: clean storefront catalog (hides unpublished products).
CREATE OR REPLACE VIEW shop.published_catalog
WITH (security_invoker = true) AS
SELECT p.id,
       p.sku,
       p.name,
       c.name AS category_name,
       c.slug AS category_slug,
       p.price,
       p.stock
FROM   shop.products p
JOIN   shop.categories c ON c.id = p.category_id
WHERE  p.is_published;

-- 2. Materialized view: pre-aggregated daily sales for the admin dashboard.
CREATE MATERIALIZED VIEW shop.daily_sales_mv AS
SELECT (placed_at AT TIME ZONE 'UTC')::date AS sale_day,
       count(*)                             AS order_count,
       sum(total_amount)                    AS revenue,
       round(avg(total_amount), 2)          AS avg_order_value
FROM   shop.orders
WHERE  status NOT IN ('cancelled', 'refunded')
GROUP  BY 1
WITH DATA;

-- Required so REFRESH MATERIALIZED VIEW CONCURRENTLY can run without blocking readers!
CREATE UNIQUE INDEX daily_sales_mv_day_idx
    ON shop.daily_sales_mv (sale_day);
```

Every line of it is explained in sections 2 to 6. Apply it in a transaction:

```bash
psql -h localhost -U shopnest_app -d shopnest_dev \
     -v ON_ERROR_STOP=1 -1 -f migrations/012_reporting_views.sql
```

```
CREATE VIEW
SELECT 5
CREATE INDEX
```

`SELECT 5`: creating the materialized view ran its query and stored 5 rows, one per day of the seed's orders.

```sql
SELECT * FROM daily_sales_mv ORDER BY sale_day;
```

```
  sale_day  | order_count | revenue | avg_order_value
------------+-------------+---------+-----------------
 2026-12-01 |           3 |   90.00 |           30.00
 2026-12-02 |           3 |  131.95 |           43.98
 2026-12-03 |           2 |  151.00 |           75.50
 2026-12-04 |           1 |   49.95 |           49.95
 2026-12-05 |           2 |  110.00 |           55.00
(5 rows)
```

psql has a command for each kind:

```
shopnest_dev=> \dv shop.*
                  List of views
 Schema |       Name        | Type |    Owner
--------+-------------------+------+--------------
 shop   | published_catalog | view | shopnest_app

shopnest_dev=> \dm shop.*
                 List of materialized views
 Schema |      Name      |       Type        |    Owner
--------+----------------+-------------------+--------------
 shop   | daily_sales_mv | materialized view | shopnest_app
```

`\d+ shop.published_catalog` shows a view's columns and its stored query.

### 0.1 `reset.sh` refreshes the materialized view

The seed files truncate and reload `orders`, but a materialized view keeps the rows it stored until it's refreshed (section 5.2). Add one command at the end of `seeds/reset.sh`:

```bash
#!/usr/bin/env bash
# Reload all ShopNest seed data, in order. Usage: ./seeds/reset.sh
set -euo pipefail
cd "$(dirname "$0")"
for f in 0*.sql; do
  echo "→ $f"
  psql -h localhost -U shopnest_app -d shopnest_dev -X -q -v ON_ERROR_STOP=1 -1 -f "$f"
done
psql -h localhost -U shopnest_app -d shopnest_dev -X -q -v ON_ERROR_STOP=1 \
     -c 'REFRESH MATERIALIZED VIEW shop.daily_sales_mv'
echo "✅ seed data reset"
```

---

## 1. The ShopNest problem

Two problems have built up in ShopNest's code.

**Draft products leaked.** Six queries in the API join `products` to `categories` and filter `WHERE is_published`. Last week a new endpoint forgot the filter, and the three unpublished drafts (`Cast Iron Pan`, `Round Mirror`, `Linen Napkins`) appeared on the storefront. The rule "the storefront shows published products only" lives in six copies of the same SQL, and the seventh copy got it wrong.

**The admin dashboard is slow.** It shows revenue, order count and average order value per day. With two years of history (1,000,000 orders, section 5), the query takes **254 ms** and reads the whole 170 MB `orders` table every time. When ten people open the dashboard at 9 a.m., PostgreSQL manages **18** dashboard loads per second, and those queries compete with checkouts for CPU.

Both get a view:

- A **regular view** gives the storefront query a name. It stores no rows: every read runs the query on the current data. That fixes the leak.
- A **materialized view** stores the query's result like a table, and reads that. That fixes the dashboard, at the price of data that is only as fresh as the last refresh.

---

## 2. Regular views

### 2.1 A view is a stored query

The view from migration 012 is a name for a `SELECT`. Read from it like a table:

```sql
SELECT sku, name, category_name, price
FROM   published_catalog
WHERE  category_slug = 'lighting'
ORDER  BY price;
```

```
     sku     |         name         | category_name | price
-------------+----------------------+---------------+--------
 LGT-STR-LED | LED String Lights    | Lighting      |  14.99
 LGT-LMP-DSK | Desk Lamp            | Lighting      |  32.50
 LGT-LMP-TBL | Table Lamp           | Lighting      |  40.00
 LGT-PND-RTN | Rattan Pendant Light | Lighting      | 129.00
(4 rows)
```

No join, no `is_published`: the view supplies both. `SELECT count(*) FROM published_catalog` returns **15**, the 18 products minus the 3 drafts, and every endpoint that reads the view gets the same 15.

What PostgreSQL stored is the query, not rows:

```sql
SELECT pg_get_viewdef('shop.published_catalog'::regclass, true);
SELECT relname, relkind, pg_relation_size(oid)
FROM   pg_class
WHERE  relname IN ('published_catalog', 'daily_sales_mv', 'daily_sales_mv_day_idx');
```

```
                 pg_get_viewdef
------------------------------------------------
  SELECT p.id,                                 +
     p.sku,                                    +
     p.name,                                   +
     c.name AS category_name,                  +
     c.slug AS category_slug,                  +
     p.price,                                  +
     p.stock                                   +
    FROM products p                            +
      JOIN categories c ON c.id = p.category_id+
   WHERE p.is_published;

        relname         | relkind | pg_relation_size
------------------------+---------+------------------
 published_catalog      | v       |                0
 daily_sales_mv         | m       |             8192
 daily_sales_mv_day_idx | i       |            16384
```

The view (`relkind` `v`) takes no space. The materialized view (`m`) has a data file of its own, and an index, like a table.

### 2.2 The view disappears from the plan

When a query uses a view, PostgreSQL replaces the view's name with its query and plans the whole thing at once. Compare the view with the join written by hand:

```sql
EXPLAIN (COSTS OFF)
SELECT sku, name, price FROM published_catalog WHERE category_slug = 'lighting';

EXPLAIN (COSTS OFF)
SELECT p.sku, p.name, p.price
FROM   products p JOIN categories c ON c.id = p.category_id
WHERE  p.is_published AND c.slug = 'lighting';
```

```
                          QUERY PLAN
---------------------------------------------------------------
 Nested Loop
   ->  Index Scan using categories_slug_key on categories c
         Index Cond: (slug = 'lighting'::text)
   ->  Index Scan using products_category_id_idx on products p
         Index Cond: (category_id = c.id)
         Filter: is_published
(6 rows)
```

Both statements produce this same plan, line for line. There is no "view" step in it: `category_slug = 'lighting'` became `slug = 'lighting'` on `categories` and used its unique index. A simple view costs nothing at run time. It also saves nothing: the query runs in full every time.

### 2.3 What inlining can't do

Inlining moves your filter *into* the view's query when it can. Try it on a regular-view version of the dashboard, after loading the large data set from section 5.1:

```sql
CREATE VIEW shop.daily_sales_v AS
SELECT (placed_at AT TIME ZONE 'UTC')::date AS sale_day,
       count(*) AS order_count, sum(total_amount) AS revenue,
       round(avg(total_amount), 2) AS avg_order_value
FROM   shop.orders
WHERE  status NOT IN ('cancelled', 'refunded')
GROUP  BY 1;

EXPLAIN (ANALYZE, BUFFERS, TIMING OFF, COSTS OFF)
SELECT * FROM shop.daily_sales_v WHERE sale_day = '2026-11-30';
```

```
                                   QUERY PLAN
--------------------------------------------------------------------------------
 Finalize GroupAggregate (actual rows=1.00 loops=1)
   Buffers: shared hit=13334
   ->  Gather (actual rows=3.00 loops=1)
         Workers Planned: 2
         Workers Launched: 2
         Buffers: shared hit=13334
         ->  Partial GroupAggregate (actual rows=1.00 loops=3)
               Buffers: shared hit=13334
               ->  Parallel Seq Scan on orders (actual rows=426.67 loops=3)
                     Filter: ((status <> ALL ('{cancelled,refunded}'::text[])) AND (((placed_at AT TIME ZONE 'UTC'::text))::date = '2026-11-30'::date))
                     Rows Removed by Filter: 332911
                     Buffers: shared hit=13334
 Planning Time: 0.084 ms
 Execution Time: 49.312 ms
```

The good news: PostgreSQL pushed `sale_day = '2026-11-30'` below the `GROUP BY`, into the scan's `Filter`, so it aggregated 1,280 rows, not a million. The bad news: the filter is on an **expression** (`(placed_at AT TIME ZONE 'UTC')::date`), there's no index on it, so the scan still read **all 13,334 pages** of `orders` to find them, in 49 ms. A view can't make a query faster than the query itself. Drop it again:

```sql
DROP VIEW shop.daily_sales_v;
```

Some views can't take your filter at all: if the view uses `LIMIT`, window functions or `DISTINCT ON`, filtering first would change the result, so PostgreSQL computes the whole view and filters afterwards. Keep such views small, or put the filter inside them.

### 2.4 Changing a view: `CREATE OR REPLACE VIEW`

`CREATE OR REPLACE VIEW` swaps the query of an existing view without dropping it. It has one rule: **the existing columns must stay, in the same order, with the same names and types.** Try the four ways to break it (each in `BEGIN … ROLLBACK`):

| Change | Error |
|---|---|
| Leave out `stock` | `ERROR:  cannot drop columns from view` |
| `p.name AS product_name` | `ERROR:  cannot change name of view column "name" to "product_name"`<br>`HINT:  Use ALTER VIEW ... RENAME COLUMN ... to change name of view column instead.` |
| `p.price::float8 AS price` | `ERROR:  cannot change data type of view column "price" from numeric(12,2) to double precision` |
| Insert `p.weight_grams` after `p.name` | `ERROR:  cannot change name of view column "category_name" to "weight_grams"` |

The last one is the same rule seen from PostgreSQL's side: it compares columns by **position**, so a new column in the middle "renames" every column after it. A new column at the **end** is allowed:

```sql
BEGIN;

CREATE OR REPLACE VIEW shop.published_catalog
WITH (security_invoker = true) AS
SELECT p.id, p.sku, p.name, c.name AS category_name, c.slug AS category_slug,
       p.price, p.stock, p.weight_grams
FROM   shop.products p
JOIN   shop.categories c ON c.id = p.category_id
WHERE  p.is_published;

SELECT sku, weight_grams FROM published_catalog ORDER BY id LIMIT 3;

ROLLBACK;
```

```
CREATE VIEW
     sku      | weight_grams
--------------+--------------
 KIT-MUG-350  |          400
 KIT-TRAY-BMB |          900
 KIT-KETL-STL |         1200
(3 rows)
```

(Later lessons replace this view twice, within these rules: Lesson 12.3 adds a condition to its `WHERE`, and Lesson 17.2 appends `category_id` at the end.)

A rename has its own command, `ALTER VIEW shop.published_catalog RENAME COLUMN name TO product_name`, but every query that reads `name` breaks the moment it commits. To remove or retype a column, `DROP VIEW` and `CREATE VIEW` again in **one transaction**, so no query ever finds the view missing, then grant its privileges again: dropping a view drops its grants too.

> ⚠️ Always repeat `WITH (security_invoker = true)` in `CREATE OR REPLACE VIEW`. Options you leave out are **reset**, so a replace without it quietly turns the view back into an owner-rights view (section 3).

### 2.5 Views pin the columns they use

A view depends on the tables and columns it reads, and PostgreSQL protects that dependency:

```sql
ALTER TABLE shop.products ALTER COLUMN price TYPE numeric(14,2);
ALTER TABLE shop.products DROP COLUMN stock;
```

```
ERROR:  cannot alter type of a column used by a view or rule
DETAIL:  rule _RETURN on view published_catalog depends on column "price"

ERROR:  cannot drop column stock of table products because other objects depend on it
DETAIL:  view published_catalog depends on column stock of table products
HINT:  Use DROP ... CASCADE to drop the dependent objects too.
```

(`rule _RETURN` is how PostgreSQL stores a view internally: as a rewrite rule that returns the query.) Don't reach for `CASCADE`: it drops the view, and the storefront with it. Migrations that change a column used by views follow a fixed pattern: in one transaction, drop the views, change the table, create the views again, re-grant.

Renaming a table column is allowed, because the view refers to columns by their internal number, not their name:

```sql
BEGIN;
ALTER TABLE shop.products RENAME COLUMN name TO title;
SELECT pg_get_viewdef('shop.published_catalog'::regclass, true);
ROLLBACK;
```

```
  SELECT p.id,
     p.sku,
     p.title AS name,
     ...
```

The view kept working and kept its column name `name`.

To find out what depends on a table before you change it:

```sql
SELECT DISTINCT v.oid::regclass AS dependent_view, v.relkind
FROM   pg_depend d
JOIN   pg_rewrite r ON r.oid = d.objid
JOIN   pg_class   v ON v.oid = r.ev_class
WHERE  d.classid = 'pg_rewrite'::regclass
AND    d.refobjid IN ('shop.products'::regclass, 'shop.orders'::regclass)
AND    v.oid <> d.refobjid
ORDER  BY 1;
```

```
  dependent_view   | relkind
-------------------+---------
 published_catalog | v
 daily_sales_mv    | m
```

**`SELECT *` is frozen when the view is created.** PostgreSQL expands the star into a column list at `CREATE VIEW` time:

```sql
BEGIN;
CREATE VIEW shop.products_all AS SELECT * FROM shop.products;
ALTER TABLE shop.products ADD COLUMN brand text;

SELECT count(*) AS view_columns  FROM information_schema.columns
WHERE  table_schema = 'shop' AND table_name = 'products_all';
SELECT count(*) AS table_columns FROM information_schema.columns
WHERE  table_schema = 'shop' AND table_name = 'products';
ROLLBACK;
```

```
 view_columns
--------------
           15

 table_columns
---------------
            16
```

The new `brand` column isn't in the view, and `pg_get_viewdef` shows the 15 columns listed one by one. List the columns yourself: then the view's definition says what it really returns.

---

## 3. Who the view runs as: `security_invoker`

### 3.1 By default, a view uses its owner's privileges

When you read a view, PostgreSQL checks **your** privilege on the view, then reads the tables underneath with the privileges of the **view's owner**. That's a feature: it lets you give a role part of a table without the table. As `postgres`, make a role for the storefront that may read only one owner-rights view:

```sql
BEGIN;
CREATE ROLE storefront NOLOGIN;
GRANT USAGE ON SCHEMA shop TO storefront;

SET ROLE shopnest_app;
CREATE VIEW shop.catalog_owner_rights AS
SELECT p.id, p.sku, p.name, p.price FROM shop.products p WHERE p.is_published;
GRANT SELECT ON shop.catalog_owner_rights TO storefront;

SET ROLE storefront;
SELECT count(*) FROM shop.catalog_owner_rights;
SELECT count(*) FROM shop.products;
ROLLBACK;
```

```
 count
-------
    15

ERROR:  permission denied for table products
```

`storefront` has no privilege on `products`, but the view read it as `shopnest_app`, its owner. It's how you hand out a cleaned-up slice: a view of `customers` without `email` and `phone`, say.

### 3.2 `security_invoker = true`: the caller's privileges

`published_catalog` was created `WITH (security_invoker = true)` (PostgreSQL 15+). Then the tables underneath are read with the privileges of whoever is **querying** the view. Grant `storefront` the view alone and it isn't enough:

```sql
BEGIN;
CREATE ROLE storefront NOLOGIN;
GRANT USAGE ON SCHEMA shop TO storefront;
GRANT SELECT ON shop.published_catalog TO storefront;
SET ROLE storefront;
SELECT count(*) FROM shop.published_catalog;
ROLLBACK;
```

```
ERROR:  permission denied for table products
```

The caller needs `SELECT` on the view **and** on `products` and `categories`. That sounds like a step backwards, until Row-Level Security is involved.

### 3.3 Owner-rights views ignore Row-Level Security

Lesson 13.2 adds **Row-Level Security** (RLS): policies that decide, per role, which rows of a table it may see. RLS policies apply to the role that reads the table. For an owner-rights view that's the owner, and the owner of a table normally isn't subject to its own policies at all.

Give `storefront` a policy that shows only products in stock, then read the same products three ways:

```sql
BEGIN;
CREATE ROLE storefront NOLOGIN;
GRANT USAGE ON SCHEMA shop TO storefront;

SET ROLE shopnest_app;
GRANT SELECT ON shop.products, shop.categories TO storefront;
ALTER TABLE shop.products ENABLE ROW LEVEL SECURITY;
CREATE POLICY storefront_in_stock ON shop.products
    FOR SELECT TO storefront USING (stock > 0);

CREATE VIEW shop.catalog_owner_rights AS
SELECT p.id, p.sku, p.name, p.price, p.stock FROM shop.products p WHERE p.is_published;
GRANT SELECT ON shop.catalog_owner_rights, shop.published_catalog TO storefront;

SET ROLE storefront;
SELECT count(*) AS direct            FROM shop.products WHERE is_published;
SELECT count(*) AS owner_rights_view FROM shop.catalog_owner_rights;
SELECT count(*) AS invoker_view      FROM shop.published_catalog;
RESET ROLE;
ROLLBACK;
```

```
 direct
--------
     12

 owner_rights_view
-------------------
                15

 invoker_view
--------------
           12
```

The policy hides the three published products with `stock = 0`. Read directly, `storefront` sees 12. Through the owner-rights view it sees **15**: the view read `products` as `shopnest_app`, the table's owner, and the policy never applied. Through `published_catalog` (`security_invoker = true`) it sees 12, the same as reading the table.

You can check which views have the option:

```sql
SELECT relname, reloptions FROM pg_class
WHERE  relname IN ('published_catalog', 'catalog_owner_rights') ORDER BY 1;
```

```
       relname        |       reloptions
----------------------+-------------------------
 catalog_owner_rights |
 published_catalog    | {security_invoker=true}
```

**Rule of thumb:** create views `WITH (security_invoker = true)`. Leave it out only on purpose, for a view whose job is to give a role a slice of a table it can't read, and then make sure the view itself filters everything that role mustn't see. Lesson 13.1 sets up ShopNest's roles and grants, and Lesson 13.2 relies on `published_catalog` being a `security_invoker` view.

---

## 4. Writing through a view

### 4.1 Which views are updatable

PostgreSQL lets you `INSERT`, `UPDATE` and `DELETE` through a view without any extra code when the view reads **one** table (or one updatable view), with no `GROUP BY`, `HAVING`, `DISTINCT`, `LIMIT`, `OFFSET`, `UNION`, aggregates or window functions. It turns the write into a write on the table.

`published_catalog` joins two tables, so it isn't:

```sql
UPDATE shop.published_catalog SET price = 13.00 WHERE sku = 'KIT-MUG-350';
```

```
ERROR:  cannot update view "published_catalog"
DETAIL:  Views that do not select from a single table or view are not automatically updatable.
HINT:  To enable updating the view, provide an INSTEAD OF UPDATE trigger or an unconditional ON UPDATE DO INSTEAD rule.
```

(Lesson 8.3 covers `INSTEAD OF` triggers.) A single-table view is:

```sql
BEGIN;

CREATE VIEW shop.published_products AS
SELECT id, category_id, sku, name, price, stock, is_published
FROM   shop.products
WHERE  is_published;

SELECT table_name, is_updatable, is_insertable_into
FROM   information_schema.views WHERE table_name = 'published_products';
```

```
     table_name     | is_updatable | is_insertable_into
--------------------+--------------+--------------------
 published_products | YES          | YES
```

### 4.2 Rows that vanish, rows that never appear

Still in that transaction, change a price, then unpublish the mug, through the view:

```sql
UPDATE published_products SET price = 13.00 WHERE sku = 'KIT-MUG-350' RETURNING sku, price;
UPDATE published_products SET is_published = false WHERE sku = 'KIT-MUG-350';
SELECT count(*) FROM published_products WHERE sku = 'KIT-MUG-350';
```

```
     sku     | price
-------------+-------
 KIT-MUG-350 | 13.00

UPDATE 1

 count
-------
     0
```

The second `UPDATE` succeeded, and the mug left the view you just wrote through. Now insert a new product through it:

```sql
INSERT INTO published_products (category_id, sku, name, price, stock)
VALUES (1, 'KIT-BWL-WOD', 'Wooden Bowl', 14.00, 40)
RETURNING *;
SELECT count(*) FROM published_products WHERE sku = 'KIT-BWL-WOD';
```

```
 id | category_id |     sku     |    name     | price | stock | is_published
----+-------------+-------------+-------------+-------+-------+--------------
 19 |           1 | KIT-BWL-WOD | Wooden Bowl | 14.00 |    40 | f

 count
-------
     0
```

The `INSERT` didn't set `is_published`, so the table's default (`false`) applied, and the row went into `products` without ever being visible through `published_products`. Writes only ever touch rows the view can see, though: updating or deleting a draft through it does nothing.

```sql
UPDATE published_products SET price = 99 WHERE sku = 'KIT-PAN-CI';
DELETE FROM published_products WHERE sku = 'KIT-PAN-CI';
ROLLBACK;
```

```
UPDATE 0
DELETE 0
```

### 4.3 `WITH CHECK OPTION`

Add `WITH CHECK OPTION` and PostgreSQL checks every row written through the view against the view's `WHERE`:

```sql
BEGIN;

CREATE VIEW shop.published_products AS
SELECT id, category_id, sku, name, price, stock, is_published
FROM   shop.products
WHERE  is_published
WITH CHECK OPTION;

UPDATE published_products SET price = 13.00 WHERE sku = 'KIT-MUG-350' RETURNING sku, price;
UPDATE published_products SET is_published = false WHERE sku = 'KIT-MUG-350';
ROLLBACK;
```

```
     sku     | price
-------------+-------
 KIT-MUG-350 | 13.00

ERROR:  new row violates check option for view "published_products"
DETAIL:  Failing row contains (1, 1, KIT-MUG-350, Ceramic Mug, Handmade stoneware, 350ml, 13.00, 120, 400, f, …).
```

The price change still works; the unpublish is refused. The insert without `is_published` fails in the same way, and succeeds once it says `is_published = true`. (The `DETAIL` is shortened here. It shows the whole table row, including columns the view doesn't have, to anyone with `SELECT` on them.)

### 4.4 `LOCAL` and `CASCADED`

Views can be built on views. A restock list for published products with fewer than 10 in stock, on top of a `published_products` view **without** a check option:

```sql
BEGIN;

CREATE VIEW shop.published_products AS
SELECT id, category_id, sku, name, price, stock, is_published
FROM   shop.products WHERE is_published;

CREATE VIEW shop.restock_list AS
SELECT id, sku, name, stock, is_published FROM shop.published_products
WHERE  stock < 10
WITH LOCAL CHECK OPTION;

CREATE VIEW shop.restock_list_c AS
SELECT id, sku, name, stock, is_published FROM shop.published_products
WHERE  stock < 10
WITH CASCADED CHECK OPTION;

SELECT sku, stock, is_published FROM restock_list ORDER BY sku;
```

```
     sku     | stock | is_published
-------------+-------+--------------
 DEC-RUG-JUT |     0 | t
 DEC-VAS-TER |     8 | t
 KIT-JAR-GLS |     0 | t
 LGT-PND-RTN |     5 | t
 TEX-THR-WOL |     0 | t
```

```sql
SAVEPOINT s;
UPDATE restock_list SET stock = 50 WHERE sku = 'DEC-VAS-TER';
ROLLBACK TO s;
UPDATE restock_list SET is_published = false WHERE sku = 'DEC-VAS-TER' RETURNING sku, is_published;
ROLLBACK TO s;
UPDATE restock_list_c SET is_published = false WHERE sku = 'DEC-VAS-TER';
ROLLBACK;
```

```
ERROR:  new row violates check option for view "restock_list"

     sku     | is_published
-------------+--------------
 DEC-VAS-TER | f
UPDATE 1

ERROR:  new row violates check option for view "published_products"
```

- **`LOCAL`** checks only this view's own condition (`stock < 10`). Unpublishing went through, because `is_published` is the *underlying* view's condition.
- **`CASCADED`** checks this view's condition and those of every view below it. The error names the view whose condition failed. Plain `WITH CHECK OPTION` means `CASCADED`, the one you usually want.

### 4.5 Computed columns are read-only

A view may compute columns and still be updatable; only the computed columns can't be written:

```sql
BEGIN;
CREATE VIEW shop.product_prices AS
SELECT id, sku, price, round(price * 1.15, 2) AS price_with_vat FROM shop.products;

UPDATE product_prices SET price = 13 WHERE sku = 'KIT-MUG-350'
RETURNING sku, price, price_with_vat;
UPDATE product_prices SET price_with_vat = 15 WHERE sku = 'KIT-MUG-350';
ROLLBACK;
```

```
     sku     | price | price_with_vat
-------------+-------+----------------
 KIT-MUG-350 | 13.00 |          14.95

ERROR:  cannot update column "price_with_vat" of view "product_prices"
DETAIL:  View columns that are not columns of their base relation are not updatable.
```

`information_schema.columns` shows it per column: `is_updatable` is `YES` for `id`, `sku` and `price`, `NO` for `price_with_vat`.

---

## 5. Materialized views

### 5.1 A dashboard with real work to do

Twelve orders don't make anything slow. Create `labs/sales_history.sql`, which adds a million orders from the past two years:

```sql
-- labs/sales_history.sql
-- Adds 1,000,000 past orders (2025-01-01 to 2026-11-30) so the dashboard has real work to do.
-- ./seeds/reset.sh removes them again.
SELECT setseed(0.73);

INSERT INTO shop.orders (customer_id, status, total_amount, placed_at)
SELECT 1 + floor(random() * 9)::int,
       CASE WHEN r < 0.86 THEN 'delivered'
            WHEN r < 0.92 THEN 'cancelled'
            WHEN r < 0.95 THEN 'refunded'
            ELSE 'shipped' END,
       round((5 + random() * 195)::numeric, 2),
       timestamptz '2025-01-01 00:00+00' + random() * interval '699 days'
FROM  (SELECT random() AS r FROM generate_series(1, 1000000)) s;

ANALYZE shop.orders;
```

```sql
\i labs/sales_history.sql
SELECT count(*), pg_size_pretty(pg_total_relation_size('shop.orders')) AS orders_size FROM orders;
SELECT count(*) FROM daily_sales_mv;
```

```
INSERT 0 1000000      (about 15 s)

  count  | orders_size
---------+-------------
 1000012 | 170 MB

 count
-------
     5
```

The materialized view still has the 5 days it stored in section 0. It doesn't know about the new orders until it's refreshed:

```sql
\timing on
REFRESH MATERIALIZED VIEW shop.daily_sales_mv;
\timing off
SELECT count(*), min(sale_day), max(sale_day), sum(order_count) FROM daily_sales_mv;
SELECT pg_size_pretty(pg_total_relation_size('shop.daily_sales_mv')) AS mv_size;
```

```
REFRESH MATERIALIZED VIEW
Time: 255.585 ms

 count |    min     |    max     |  sum
-------+------------+------------+--------
   704 | 2025-01-01 | 2026-12-05 | 910006

 mv_size
---------
 112 kB
```

704 days, 910,006 orders that count as sales (the rest are cancelled or refunded), in 112 kB instead of 170 MB.

### 5.2 The same dashboard, twice

The dashboard's query, straight from `orders`:

```sql
EXPLAIN (ANALYZE, BUFFERS, TIMING OFF)
SELECT (placed_at AT TIME ZONE 'UTC')::date AS sale_day,
       count(*) AS order_count, sum(total_amount) AS revenue,
       round(avg(total_amount), 2) AS avg_order_value
FROM   shop.orders
WHERE  status NOT IN ('cancelled', 'refunded')
GROUP  BY 1;
```

```
                                              QUERY PLAN
------------------------------------------------------------------------------------------------------
 HashAggregate  (cost=90882.89..120211.63 rows=908978 width=76) (actual rows=704.00 loops=1)
   Group Key: ((placed_at AT TIME ZONE 'UTC'::text))::date
   Planned Partitions: 64  Batches: 1  Memory Usage: 849kB
   Buffers: shared hit=13334
   ->  Seq Scan on orders  (cost=0.00..30379.04 rows=908978 width=10) (actual rows=910006.00 loops=1)
         Filter: (status <> ALL ('{cancelled,refunded}'::text[]))
         Rows Removed by Filter: 90006
         Buffers: shared hit=13334
 Planning Time: 0.044 ms
 JIT:
   Functions: 11
   Options: Inlining false, Optimization false, Expressions true, Deforming true
 Execution Time: 253.857 ms
```

All 13,334 pages, 910,006 rows aggregated into 704, **254 ms**. And from the materialized view, one day:

```sql
EXPLAIN (ANALYZE, BUFFERS, TIMING OFF)
SELECT * FROM shop.daily_sales_mv WHERE sale_day = '2026-11-30';
```

```
                                                       QUERY PLAN
-------------------------------------------------------------------------------------------------------------------------
 Index Scan using daily_sales_mv_day_idx on daily_sales_mv  (cost=0.28..8.29 rows=1 width=76) (actual rows=1.00 loops=1)
   Index Cond: (sale_day = '2026-11-30'::date)
   Index Searches: 1
   Buffers: shared hit=1 read=2
 Planning Time: 0.042 ms
 Execution Time: 0.019 ms
```

**0.019 ms**, three pages. A materialized view is a table: it can have indexes, and `daily_sales_mv_day_idx` is one (section 6.2 explains why it has to be `UNIQUE`). The last 30 days need a few more pages:

```sql
EXPLAIN (ANALYZE, BUFFERS, TIMING OFF)
SELECT * FROM shop.daily_sales_mv WHERE sale_day >= date '2026-11-30' - 29 ORDER BY sale_day;
```

```
 Sort  (cost=26.05..26.64 rows=235 width=76) (actual rows=35.00 loops=1)
   Sort Key: sale_day
   Sort Method: quicksort  Memory: 26kB
   Buffers: shared hit=8
   ->  Seq Scan on daily_sales_mv  (cost=0.00..16.80 rows=235 width=76) (actual rows=35.00 loops=1)
         Filter: (sale_day >= '2026-11-01'::date)
         Rows Removed by Filter: 669
         Buffers: shared hit=8
 Execution Time: 0.043 ms
```

All 8 pages of the view in 0.043 ms (35 rows: the 30 days plus the 5 seed days in December). `rows=235` is a guess: a refresh doesn't gather statistics, and autovacuum hadn't analyzed the view yet. Run `ANALYZE shop.daily_sales_mv` after a big refresh if plans on the view matter.

Now ten dashboard users at once. Save each query to a file (`dash_direct.sql` with the `orders` query plus `ORDER BY 1 DESC LIMIT 30`, and `dash_mv.sql` with `SELECT * FROM shop.daily_sales_mv ORDER BY sale_day DESC LIMIT 30;`) and run each with `pgbench` for 15 seconds, 10 clients:

```bash
pgbench -h localhost -U shopnest_app -d shopnest_dev -n -c 10 -j 4 -T 15 -f dash_direct.sql
pgbench -h localhost -U shopnest_app -d shopnest_dev -n -c 10 -j 4 -T 15 -f dash_mv.sql
```

| Source | Dashboards loaded in 15 s | Average latency | Per second |
|---|---|---|---|
| `orders` (the query) | 281 | 548 ms | **18** |
| `daily_sales_mv` | 1,263,203 | 0.119 ms | **84,234** |

Under load the direct query got slower (548 ms instead of 254 ms): ten of them fought over the CPU cores. The materialized view did 4,600 times more work in the same time.

### 5.3 The price: stale data

A materialized view shows the data as it was at the last refresh. This is easier to see on the small seed, so run `./seeds/reset.sh` (the seed again, and the view refreshed), then:

```sql
BEGIN;
INSERT INTO orders (customer_id, status, total_amount, placed_at)
VALUES (1, 'paid', 80.00, timestamptz '2026-12-05 15:00+00');

SELECT * FROM daily_sales_mv WHERE sale_day = '2026-12-05';
```

```
  sale_day  | order_count | revenue | avg_order_value
------------+-------------+---------+-----------------
 2026-12-05 |           2 |  110.00 |           55.00
```

The new order isn't counted. PostgreSQL never updates a materialized view by itself; you tell it when, with `REFRESH`:

```sql
REFRESH MATERIALIZED VIEW CONCURRENTLY shop.daily_sales_mv;
SELECT * FROM daily_sales_mv WHERE sale_day = '2026-12-05';
ROLLBACK;
```

```
  sale_day  | order_count | revenue | avg_order_value
------------+-------------+---------+-----------------
 2026-12-05 |           3 |  190.00 |           63.33
```

After `ROLLBACK` the view shows 2 orders and 110.00 again: a refresh is transactional, like any other write.

Sections 6 and 7 need the large data set again: `\i labs/sales_history.sql`, then `REFRESH MATERIALIZED VIEW shop.daily_sales_mv;`.

Before you choose a materialized view, ask how stale the answer may be. "Revenue per day, refreshed every 10 minutes" is fine for a dashboard. "Is this product in stock?" is not.

### 5.4 `WITH DATA` and `WITH NO DATA`

`CREATE MATERIALIZED VIEW … WITH DATA` (the default) runs the query right away, like migration 012 did. `WITH NO DATA` only creates the structure: fast, useful in a migration when the query is slow, but the view can't be read until its first refresh:

```sql
BEGIN;
CREATE MATERIALIZED VIEW shop.empty_mv AS SELECT 1 AS x WITH NO DATA;
CREATE UNIQUE INDEX ON shop.empty_mv (x);
SELECT matviewname, ispopulated FROM pg_matviews WHERE schemaname = 'shop' ORDER BY 1;

SAVEPOINT s;
SELECT * FROM shop.empty_mv;
ROLLBACK TO s;
REFRESH MATERIALIZED VIEW CONCURRENTLY shop.empty_mv;
ROLLBACK TO s;
REFRESH MATERIALIZED VIEW shop.empty_mv;
SELECT * FROM shop.empty_mv;
ROLLBACK;
```

```
  matviewname   | ispopulated
----------------+-------------
 daily_sales_mv | t
 empty_mv       | f

ERROR:  materialized view "empty_mv" has not been populated
HINT:  Use the REFRESH MATERIALIZED VIEW command.

ERROR:  CONCURRENTLY cannot be used when the materialized view is not populated

REFRESH MATERIALIZED VIEW
 x
---
 1
```

The first refresh must be a plain one. (`REFRESH MATERIALIZED VIEW … WITH NO DATA` empties a view and frees its space, back to `ispopulated = f`.)

A materialized view can't be written to: `UPDATE shop.daily_sales_mv SET revenue = 0 …` fails with `ERROR:  cannot change materialized view "daily_sales_mv"`. The only way in is `REFRESH`.

---

## 6. Refreshing

### 6.1 A plain refresh blocks every reader

```sql
REFRESH MATERIALIZED VIEW shop.daily_sales_mv;
```

A plain refresh runs the query into a **new data file** and swaps it in. To swap the file, it holds an **`ACCESS EXCLUSIVE`** lock on the view from start to finish, the strongest lock there is: it conflicts with everything, even `SELECT`.

See it with two terminals. A refresh inside a transaction keeps its lock until `COMMIT`, so it's easy to catch:

```sql
-- A
BEGIN;
REFRESH MATERIALIZED VIEW shop.daily_sales_mv;

-- B: waits…
SELECT sale_day, revenue FROM shop.daily_sales_mv ORDER BY sale_day DESC LIMIT 1;
```

From a third session (or from A):

```sql
SELECT a.pid, l.mode, l.granted, a.wait_event_type AS wait_type, a.wait_event, left(a.query, 45) AS query
FROM   pg_locks l JOIN pg_stat_activity a USING (pid)
WHERE  l.relation = 'shop.daily_sales_mv'::regclass
ORDER  BY l.granted DESC;
```

```
 pid |        mode         | granted | wait_type | wait_event |                     query
-----+---------------------+---------+-----------+------------+-----------------------------------------------
 585 | AccessExclusiveLock | t       | Timeout   | PgSleep    | SELECT pg_sleep(3)
 585 | ExclusiveLock       | t       | Timeout   | PgSleep    | SELECT pg_sleep(3)
 585 | ShareLock           | t       | Timeout   | PgSleep    | SELECT pg_sleep(3)
 588 | AccessShareLock     | f       | Lock      | relation   | SELECT sale_day, revenue FROM shop.daily_sale
```

(A's last command in this capture was a `pg_sleep(3)` to hold the transaction open.) B wants an `AccessShareLock`, the lock every `SELECT` takes, and waits (`granted = f`, `wait_event = relation`) behind A's `AccessExclusiveLock`. `COMMIT` in A, and B returns at once.

Without the transaction it's the same, only shorter: the reader waits for whatever is left of the refresh. On a 1-million-row materialized view (section 6.3) whose plain refresh took 869 ms, a reader that started 0.3 s into it took **550 ms** to answer; the same query took 46 ms during a concurrent refresh (section 6.2). Every dashboard request arriving during a refresh waits like that, and so does every request behind it in the queue.

### 6.2 `REFRESH … CONCURRENTLY`

```sql
REFRESH MATERIALIZED VIEW CONCURRENTLY shop.daily_sales_mv;
```

With `CONCURRENTLY`, PostgreSQL computes the new result into a temporary table, compares it with the current contents, and applies the difference with ordinary deletes and inserts, while readers keep reading the old rows. It takes an **`EXCLUSIVE`** lock instead, which allows `SELECT` but blocks other writers, including another refresh:

```sql
-- A
BEGIN;
REFRESH MATERIALIZED VIEW CONCURRENTLY shop.daily_sales_mv;

-- B: answers immediately
SELECT sale_day, revenue FROM shop.daily_sales_mv ORDER BY sale_day DESC LIMIT 1;

-- C: a second concurrent refresh, waits…
REFRESH MATERIALIZED VIEW CONCURRENTLY shop.daily_sales_mv;
```

```
 pid |       mode       | granted | wait_type | wait_event |                           query
-----+------------------+---------+-----------+------------+------------------------------------------------------------
 593 | ExclusiveLock    | t       | Timeout   | PgSleep    | SELECT pg_sleep(3)
 593 | RowExclusiveLock | t       | Timeout   | PgSleep    | SELECT pg_sleep(3)
 593 | AccessShareLock  | t       | Timeout   | PgSleep    | SELECT pg_sleep(3)
 598 | ExclusiveLock    | f       | Lock      | relation   | REFRESH MATERIALIZED VIEW CONCURRENTLY shop.daily_sales_mv
```

B's `SELECT` returned during A's refresh; in the 1-million-row test, the reader took **46 ms**, against 550 ms behind a plain refresh. Two refreshes of the same view queue up, which is what you want.

`CONCURRENTLY` matches old and new rows by a **unique index without a `WHERE` clause, on plain columns**. That's why migration 012 creates `daily_sales_mv_day_idx`. Without it, or with a partial index, or with an index on an expression such as `(sale_day + 0)`, the refresh refuses:

```
ERROR:  cannot refresh materialized view "shop.daily_sales_mv" concurrently
HINT:  Create a unique index with no WHERE clause on one or more columns of the materialized view.
```

The unique index also guarantees that the query really produces one row per key. If it doesn't, you find out when you create the index:

```sql
CREATE MATERIALIZED VIEW shop.status_mv AS SELECT status FROM shop.orders WHERE id <= 12;
CREATE UNIQUE INDEX ON shop.status_mv (status);
```

```
ERROR:  could not create unique index "status_mv_status_idx"
DETAIL:  Key (status)=(delivered) is duplicated.
```

### 6.3 What `CONCURRENTLY` costs

On `daily_sales_mv` (704 rows) the difference is invisible: the refresh time is the query's time either way.

| Refresh of `daily_sales_mv` (1 M orders) | Time |
|---|---|
| Plain | 254 ms |
| `CONCURRENTLY`, nothing changed | 254 ms |
| `CONCURRENTLY`, one day changed | 247 ms |

The comparison step works on the **whole** view, though, so its cost grows with the view's size, not with the number of changed rows. A materialized view with one row per order shows it:

```sql
CREATE MATERIALIZED VIEW shop.order_list_mv AS
SELECT o.id, o.customer_id, c.full_name, o.status, o.total_amount, o.placed_at
FROM   shop.orders o JOIN shop.customers c ON c.id = o.customer_id;
CREATE UNIQUE INDEX ON shop.order_list_mv (id);
```

```
SELECT 1000062        (103 MB)
```

| Refresh of `order_list_mv` (1,000,062 rows) | Time |
|---|---|
| Plain | 0.92–1.09 s |
| `CONCURRENTLY`, nothing changed | 5.41–5.54 s |
| `CONCURRENTLY`, after `UPDATE orders SET status = 'delivered' WHERE status = 'shipped'` (50,055 orders) | 6.08 s |

`CONCURRENTLY` was **5 times slower** with nothing to do. Where did the 50,055 changes go?

```sql
SELECT n_live_tup, n_dead_tup FROM pg_stat_user_tables WHERE relname = 'order_list_mv';
```

```
 n_live_tup | n_dead_tup
------------+------------
    1000062 |      50055
```

Each changed row was applied as a delete plus an insert, leaving **50,055 dead rows** for vacuum to clean up (Lesson 11.6), and the view grew from 102 MB to 106 MB. A plain refresh writes a brand-new file each time (`pg_relation_filenode` changes: 17545 before, 17573 after), so it leaves no dead rows: after the next plain refresh the view was back to 102 MB.

So:

- **Small or medium view, readers all the time** (dashboards): `CONCURRENTLY`. Readers never wait, and the extra cost is small.
- **Large view, readers that can wait** (a nightly export, a report nobody reads at 3 a.m.): plain, at night. Faster, and no bloat.

Drop the test view: `DROP MATERIALIZED VIEW shop.order_list_mv;`

### 6.4 Who may refresh

Only the owner of a materialized view could refresh it, until PostgreSQL 17 added the **`MAINTAIN`** privilege (it also covers `VACUUM`, `ANALYZE`, `CLUSTER`, `REINDEX` and `LOCK TABLE`). `report_user` can read the view but not refresh it:

```bash
psql -h localhost -U report_user -d shopnest_dev -c 'REFRESH MATERIALIZED VIEW shop.daily_sales_mv'
```

```
ERROR:  permission denied for materialized view daily_sales_mv
```

`GRANT MAINTAIN ON shop.daily_sales_mv TO some_role;` lets a scheduler role refresh it without owning it. Lesson 13.1 does that for ShopNest's job role.

### 6.5 The `search_path` during a refresh (PostgreSQL 17+)

Since PostgreSQL 17, `REFRESH MATERIALIZED VIEW` (and `CREATE MATERIALIZED VIEW`, `VACUUM`, `ANALYZE`, `CREATE INDEX`) run the view's query with `search_path` set to `pg_catalog, pg_temp`. The view's own SQL is stored with every name resolved, so `daily_sales_mv` doesn't care. A function it calls, whose body names a table without a schema, does:

```sql
BEGIN;
CREATE TABLE shop.vat_rates (rate numeric NOT NULL);
INSERT INTO shop.vat_rates VALUES (0.15);
CREATE FUNCTION shop.with_vat(amount numeric) RETURNS numeric
LANGUAGE sql STABLE AS 'SELECT round(amount * (1 + (SELECT rate FROM vat_rates)), 2)';

SELECT with_vat(100);
CREATE MATERIALIZED VIEW shop.vat_mv AS
SELECT sale_day, shop.with_vat(revenue) AS revenue_with_vat FROM shop.daily_sales_mv;
```

```
 with_vat
----------
   115.00

ERROR:  relation "vat_rates" does not exist
LINE 1: SELECT round(amount * (1 + (SELECT rate FROM vat_rates)), 2)
                                                     ^
QUERY:  SELECT round(amount * (1 + (SELECT rate FROM vat_rates)), 2)
CONTEXT:  SQL function "with_vat" during inlining
```

The function works in your session (your `search_path` contains `shop`) and fails inside the materialized view. Created `WITH NO DATA`, the view is created, and the same error comes at the first `REFRESH`. The fix is to give the function its own `search_path` (or to write `shop.vat_rates` in its body):

```sql
ALTER FUNCTION shop.with_vat(numeric) SET search_path = shop, pg_temp;
REFRESH MATERIALIZED VIEW shop.vat_mv;   -- after creating it WITH NO DATA
SELECT * FROM shop.vat_mv WHERE sale_day = '2026-12-01';
ROLLBACK;
```

```
  sale_day  | revenue_with_vat
------------+------------------
 2026-12-01 |           103.50
```

Lesson 8.1 pins `search_path` on functions with `SET search_path`. A materialized view that worked on PostgreSQL 16 and fails to refresh after an upgrade to 17 or 18 is usually this.

### 6.6 When to refresh, and when not

Refresh on a **schedule**, from a job: a cron entry, the application's scheduler, or the `pg_cron` extension where it's available, running `REFRESH MATERIALIZED VIEW CONCURRENTLY shop.daily_sales_mv` every 10 minutes. The schedule is the staleness you promise the dashboard's users.

Don't refresh from the checkout. It's tempting to keep the view always fresh with a trigger on `orders` that refreshes it after every insert (triggers are Lesson 8.3). Measured on the 1-million-order data, inside `BEGIN … ROLLBACK`:

| `INSERT` of one order | Time |
|---|---|
| Without the trigger | 3.1 ms |
| With an `AFTER INSERT` trigger that refreshes `daily_sales_mv` | **255 ms** and 242 ms |

Every checkout would pay for recomputing two years of sales, and would hold the view's lock while doing it, so concurrent checkouts would queue behind each other.

---

## 7. When a refresh is too slow: summary tables

A refresh always recomputes **everything**. When the history is 100 million orders and only today's figures change, that's mostly wasted work. The next step is a **summary table** that you update yourself, a day at a time, with the upsert from Lesson 7.2:

```sql
BEGIN;
CREATE TABLE shop.daily_sales_summary (LIKE shop.daily_sales_mv);
ALTER TABLE shop.daily_sales_summary ADD PRIMARY KEY (sale_day);
INSERT INTO shop.daily_sales_summary SELECT * FROM shop.daily_sales_mv;

-- Recompute one day only
INSERT INTO shop.daily_sales_summary
SELECT (placed_at AT TIME ZONE 'UTC')::date, count(*), sum(total_amount), round(avg(total_amount), 2)
FROM   shop.orders
WHERE  status NOT IN ('cancelled', 'refunded')
AND    placed_at >= timestamptz '2026-12-05 00:00+00'
AND    placed_at <  timestamptz '2026-12-06 00:00+00'
GROUP  BY 1
ON CONFLICT (sale_day) DO UPDATE
SET    order_count = EXCLUDED.order_count,
       revenue = EXCLUDED.revenue,
       avg_order_value = EXCLUDED.avg_order_value;
ROLLBACK;
```

With 1 million orders:

| Update today's figures | Time |
|---|---|
| `REFRESH MATERIALIZED VIEW` (all 704 days) | 254 ms |
| Summary table, one day, no index on `placed_at` | 79.5 ms |
| Summary table, one day, with an index on `orders (placed_at)` | **0.47 ms** |

The filter is on `placed_at` itself, not on an expression, so an index on `placed_at` can find the day's rows. The catch: **you** now decide what to recompute. An order cancelled today that was placed three weeks ago changes a day three weeks ago, and the job must recompute that day too (for example: every day touched by an order whose `updated_at` changed since the last run). A trigger can keep the table up to date on every write instead (Lesson 8.3), at the price of a little work in every checkout. Start with a materialized view, and move to this only when the refresh is too slow.

Reset the lab when you're done: `./seeds/reset.sh` empties `orders` and refreshes `daily_sales_mv` back to its 5 seed days.

---

## 8. Choosing

| | Regular view | Materialized view | Summary table |
|---|---|---|---|
| **Stores** | The query only | The query's result | Rows you maintain |
| **Freshness** | Always current | As of the last refresh | As of your last update (or live, with triggers) |
| **Read cost** | The full query, every time (254 ms for the dashboard) | A table read (0.019 ms) | A table read |
| **Update cost** | None | The full query on every refresh | Only what changed (0.47 ms per day) |
| **Indexes** | Uses the tables' indexes | Its own | Its own |
| **Good for** | Hiding joins and filters (`is_published`), one name for a rule, a column subset for a role | Dashboards and reports where minutes of staleness are fine | Large histories where only recent rows change |

Start with a regular view. When reads are too slow and slight staleness is acceptable, use a materialized view, with a unique index and `CONCURRENTLY`. When the refresh itself becomes too slow, move to a summary table.

---

## 9. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Expecting a regular view to cache results | The dashboard is as slow as before | A view runs its query every time; use a materialized view |
| A regular view over an aggregate, filtered on a computed column | Still reads the whole table (13,334 pages for one day) | Index the expression, filter on a real column, or materialize |
| `CREATE OR REPLACE VIEW` to remove, rename, retype or insert a column | `cannot drop columns from view`, `cannot change name of view column …` | Add columns at the end only; otherwise `DROP` and `CREATE` in one transaction, and re-grant |
| `CREATE OR REPLACE VIEW` without `WITH (security_invoker = true)` | The view silently becomes owner-rights again | Repeat every option in every replace |
| `SELECT *` in a view | New table columns never appear in the view | List the columns |
| `ALTER TABLE … DROP COLUMN … CASCADE` to get past a view | The view (and the storefront) is gone | Drop the views, change the table, recreate the views, in one migration |
| Owner-rights view over a table with RLS | Rows hidden by a policy show up (15 instead of 12) | `WITH (security_invoker = true)` |
| A filtered updatable view without `WITH CHECK OPTION` | Updated rows vanish from it; inserted rows never appear | `WITH CHECK OPTION` (cascaded) |
| Plain `REFRESH` while users read the view | Every reader waits for the refresh to finish (550 ms in the test) | Unique index + `REFRESH … CONCURRENTLY` |
| Unique index with `WHERE` or on an expression, for `CONCURRENTLY` | `cannot refresh materialized view … concurrently` | A unique index on plain columns, covering all rows |
| `CONCURRENTLY` on a huge view refreshed often | 5 times slower than plain; tens of thousands of dead rows | Plain refresh off-hours, or a summary table |
| Forgetting to refresh after a reload or bulk load | The view shows old (or `has not been populated`) data | Refresh in `reset.sh`, after loads, and on a schedule |
| `REFRESH` from a trigger on `orders` | Each checkout 3 ms → 255 ms, and checkouts queue | Refresh on a schedule, or maintain a summary table |
| A function in the view's query with unqualified table names | `relation … does not exist` on refresh (PostgreSQL 17+) | `SET search_path` on the function, or qualify the names |
| Views on views on views | Plans nobody can read, duplicate joins, painful changes | One or two layers at most |

---

## 10. Exercises

Run `./seeds/reset.sh` first (with migration 012 applied and `reset.sh` updated), and wrap anything that changes data or creates objects in `BEGIN … ROLLBACK`.

**Q1.** Using `published_catalog`, show the stock value (`sum(price * stock)`) per category, highest first. What didn't you have to write?

**Q2.** Create a view `shop.customer_order_summary` (with `security_invoker = true`) with every customer's `id`, `full_name`, `order_count` (not counting cancelled and refunded orders) and `total_spent` (0 for customers without such orders). Show the top 3 by `total_spent`, and the customers with no orders.

**Q3.** Create an updatable view `shop.in_stock_products` (`id, sku, name, price, stock` of products with `stock > 0`) `WITH CHECK OPTION`. Through it, change the mug's price to 13.00, then set its stock to 0. Then try to restock the glass jar (`KIT-JAR-GLS`, stock 0) to 50 through it. Explain all three results.

**Q4.** `daily_sales_mv` shows one order on 2026-12-04, but the seed has two orders that day. Why?

**Q5.** Insert a `paid` order of 100.00 for customer 1 at `2026-12-06 10:00+00`. Query `daily_sales_mv` for that day, refresh it concurrently, and query again.

**Q6.** Create a materialized view `shop.category_sales_mv` with each category's `category_id`, `category_name`, `units_sold` and `revenue` (from `order_items`, not counting cancelled and refunded orders), including categories that sold nothing. Add what `CONCURRENTLY` needs, refresh it concurrently, and show it.

**Q7.** An admin creates a role `storefront`, grants it `USAGE` on `shop` and `SELECT` on `shop.published_catalog`, and gets `permission denied for table products` when it reads the view. Why, and what are the two ways to fix it? Which one does ShopNest want?

**Q8.** The front-end team wants `published_catalog.name` renamed to `product_name`. What does `CREATE OR REPLACE VIEW` say, what command does the rename, and why shouldn't you just run it?

**Q9.** The support team wants a materialized view with one row per order (like `order_list_mv` in section 6.3: 1 million rows), refreshed every 5 minutes, read all day. Plain refresh or `CONCURRENTLY`? What does each cost?

**Q10. (Design)** The search bar should search product names, descriptions, category names and tag names together. A generated column (Lesson 6.5) can't read other tables. Design `shop.product_search_mv` with the indexes for full-text search and for `REFRESH … CONCURRENTLY`, and search it for `gift lighting`.

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.**

```sql
SELECT category_name, sum(price * stock) AS inventory_value
FROM   published_catalog
GROUP  BY category_name
ORDER  BY inventory_value DESC;
```

```
 category_name | inventory_value
---------------+-----------------
 Kitchen       |         5848.00
 Lighting      |         3234.25
 Home Decor    |         2713.85
 Textiles      |          660.00
```

No join to `categories` and no `WHERE is_published`: the view has both. The three drafts aren't counted (the cast-iron pan alone would add 708.00 to Kitchen). Garden has no products, so it doesn't appear.

**A2.**

```sql
BEGIN;

CREATE VIEW shop.customer_order_summary
WITH (security_invoker = true) AS
SELECT c.id,
       c.full_name,
       count(o.id)                      AS order_count,
       coalesce(sum(o.total_amount), 0) AS total_spent
FROM   shop.customers c
LEFT   JOIN shop.orders o
         ON o.customer_id = c.id
        AND o.status NOT IN ('cancelled', 'refunded')
GROUP  BY c.id, c.full_name;

SELECT * FROM customer_order_summary ORDER BY total_spent DESC, id LIMIT 3;
SELECT * FROM customer_order_summary WHERE order_count = 0;

ROLLBACK;
```

```
 id |   full_name   | order_count | total_spent
----+---------------+-------------+-------------
  9 | Imran Hossain |           1 |      129.00
  2 | Karim Ahmed   |           2 |       70.00
  1 | Rahim Uddin   |           2 |       65.00

 id |   full_name    | order_count | total_spent
----+----------------+-------------+-------------
  7 | Arif Chowdhury |           0 |           0
```

The status condition must be in the `ON`, not the `WHERE` (Lesson 4.1): in the `WHERE` it would remove Arif's row. Rahim has three orders, but one is cancelled.

**A3.**

```sql
BEGIN;

CREATE VIEW shop.in_stock_products AS
SELECT id, sku, name, price, stock FROM shop.products WHERE stock > 0
WITH CHECK OPTION;

UPDATE in_stock_products SET price = 13.00 WHERE sku = 'KIT-MUG-350' RETURNING sku, price, stock;
UPDATE in_stock_products SET stock = 0 WHERE sku = 'KIT-MUG-350';
ROLLBACK;
```

```
     sku     | price | stock
-------------+-------+-------
 KIT-MUG-350 | 13.00 |   120

ERROR:  new row violates check option for view "in_stock_products"
```

Then, in a new transaction with the view created again:

```sql
UPDATE in_stock_products SET stock = 50 WHERE sku = 'KIT-JAR-GLS';
```

```
UPDATE 0
```

The price change keeps the mug in the view. Stock 0 would take it out, so the check option refuses. The jar has stock 0, so it isn't in the view at all, and an `UPDATE` through a view only reaches rows the view shows: nothing happens, and no error says so. Restocking belongs on the table (or on a view that includes out-of-stock products).

**A4.**

```sql
SELECT id, status, total_amount, placed_at FROM orders
WHERE  placed_at >= '2026-12-04' AND placed_at < '2026-12-05' ORDER BY id;
```

```
 id |  status   | total_amount |       placed_at
----+-----------+--------------+------------------------
  9 | pending   |        49.95 | 2026-12-04 07:00:00+00
 10 | cancelled |        12.50 | 2026-12-04 11:15:00+00
```

Order 10 (Rahim's 12.50) is cancelled, and the view's query has `WHERE status NOT IN ('cancelled', 'refunded')`. (Order 9 is still `pending` and is counted: whether unpaid orders count as sales is a business decision the view makes for every reader. That's one reason to give the rule a name.)

**A5.**

```sql
BEGIN;
INSERT INTO shop.orders (customer_id, status, total_amount, placed_at)
VALUES (1, 'paid', 100.00, timestamptz '2026-12-06 10:00+00');

SELECT * FROM shop.daily_sales_mv WHERE sale_day = '2026-12-06';
REFRESH MATERIALIZED VIEW CONCURRENTLY shop.daily_sales_mv;
SELECT * FROM shop.daily_sales_mv WHERE sale_day = '2026-12-06';
ROLLBACK;
```

```
 sale_day | order_count | revenue | avg_order_value
----------+-------------+---------+-----------------
(0 rows)

REFRESH MATERIALIZED VIEW

  sale_day  | order_count | revenue | avg_order_value
------------+-------------+---------+-----------------
 2026-12-06 |           1 |  100.00 |          100.00
```

Before the refresh the day doesn't exist in the view; the concurrent refresh inserted one row.

**A6.**

```sql
BEGIN;

CREATE MATERIALIZED VIEW shop.category_sales_mv AS
SELECT c.id                           AS category_id,
       c.name                         AS category_name,
       coalesce(sum(s.quantity), 0)   AS units_sold,
       coalesce(sum(s.line_total), 0) AS revenue
FROM   shop.categories c
LEFT   JOIN shop.products p ON p.category_id = c.id
LEFT   JOIN (SELECT oi.product_id, oi.quantity, oi.line_total
             FROM   shop.order_items oi
             JOIN   shop.orders o ON o.id = oi.order_id
             WHERE  o.status NOT IN ('cancelled', 'refunded')) s ON s.product_id = p.id
GROUP  BY c.id, c.name;

CREATE UNIQUE INDEX category_sales_mv_id_idx ON shop.category_sales_mv (category_id);

REFRESH MATERIALIZED VIEW CONCURRENTLY shop.category_sales_mv;
SELECT * FROM shop.category_sales_mv ORDER BY revenue DESC, category_id;

ROLLBACK;
```

```
SELECT 5
CREATE INDEX
REFRESH MATERIALIZED VIEW

 category_id | category_name | units_sold | revenue
-------------+---------------+------------+---------
           3 | Lighting      |          7 |  268.96
           1 | Kitchen       |         10 |  175.98
           2 | Home Decor    |          4 |   65.96
           4 | Textiles      |          2 |   22.00
           5 | Garden        |          0 |       0
```

The status filter sits in the subquery, so a cancelled order can't turn a `LEFT JOIN` into an inner one. `category_id` is unique in the result (one row per category), so it can carry the unique index.

**A7.** `published_catalog` is a `security_invoker` view: `products` and `categories` are read with the privileges of the role querying the view, and `storefront` has none on them (section 3.2). Two fixes:

1. Grant `storefront` `SELECT` on `shop.products` and `shop.categories` too (or only on the columns it needs: `GRANT SELECT (id, category_id, sku, name, price, stock, is_published) ON shop.products TO storefront`).
2. Make the view owner-rights (no `security_invoker`), so it reads the tables as `shopnest_app`.

ShopNest wants the first. With the second, the view would bypass the Row-Level Security policies Lesson 13.2 puts on `products` (section 3.3 showed 15 rows instead of 12).

**A8.** `CREATE OR REPLACE VIEW` with `p.name AS product_name` gives:

```
ERROR:  cannot change name of view column "name" to "product_name"
HINT:  Use ALTER VIEW ... RENAME COLUMN ... to change name of view column instead.
```

`ALTER VIEW shop.published_catalog RENAME COLUMN name TO product_name;` does it. But every query that reads `published_catalog.name` fails from the moment it commits: the API, reports, other views. A rename needs a transition: append `product_name` at the end (`CREATE OR REPLACE` allows that), move the readers over, and remove `name` later with `DROP VIEW` + `CREATE VIEW`. Often the cheaper answer is an alias in the API.

**A9.** `CONCURRENTLY`, if the view is read all day: a plain refresh holds `ACCESS EXCLUSIVE` for about a second, every 5 minutes, and every support screen that loads during it waits (550 ms in section 6.1). The price, measured in section 6.3: each refresh takes about **5.5 s instead of 1 s**, even when nothing changed, and every changed order leaves a dead row (50,055 after one batch of status changes), so autovacuum must keep up with the view. At 5.5 s every 5 minutes that's acceptable. If the table grows to tens of millions of rows, the refresh time grows with it, and a summary table or a regular view with good indexes (support usually looks at a few orders at a time) is the better design.

**A10.**

```sql
BEGIN;

CREATE MATERIALIZED VIEW shop.product_search_mv AS
SELECT p.id AS product_id,
       p.sku,
       p.name,
       p.price,
       p.is_published,
       setweight(to_tsvector('english', p.name), 'A') ||
       setweight(to_tsvector('english', c.name), 'B') ||
       setweight(to_tsvector('english', coalesce(string_agg(t.name, ' '), '')), 'B') ||
       setweight(to_tsvector('english', coalesce(p.description, '')), 'C') ||
       setweight(to_tsvector('simple',  p.sku), 'D') AS search_vec
FROM   shop.products p
JOIN   shop.categories c         ON c.id = p.category_id
LEFT   JOIN shop.product_tags pt ON pt.product_id = p.id
LEFT   JOIN shop.tags t          ON t.id = pt.tag_id
GROUP  BY p.id, c.name;

-- For REFRESH ... CONCURRENTLY: one row per product
CREATE UNIQUE INDEX product_search_mv_id_idx ON shop.product_search_mv (product_id);
-- For @@ searches
CREATE INDEX product_search_mv_vec_idx ON shop.product_search_mv USING gin (search_vec);

REFRESH MATERIALIZED VIEW CONCURRENTLY shop.product_search_mv;

SELECT sku, name, ts_rank(search_vec, q) AS rank
FROM   shop.product_search_mv, websearch_to_tsquery('english', 'gift lighting') q
WHERE  search_vec @@ q AND is_published
ORDER  BY rank DESC, sku;

ROLLBACK;
```

```
SELECT 18
CREATE INDEX
CREATE INDEX
REFRESH MATERIALIZED VIEW

     sku     |       name        |   rank
-------------+-------------------+-----------
 LGT-STR-LED | LED String Lights | 0.7671452
```

The LED string lights are the only product tagged `gift` in the Lighting category. The same search on `products.search_vec` (Lesson 6.5) finds nothing, because neither word appears in any product's name, description or SKU. `GROUP BY p.id` may list `p.name`, `p.price` and the other product columns without grouping by them, because `p.id` is the primary key; `c.name` must be grouped. The `LEFT JOIN`s keep products without tags. The view is as fresh as its last refresh: a new product or tag is searchable after the next scheduled `REFRESH … CONCURRENTLY`.

</details>

---

## Summary

- A **regular view** stores a query, not rows. It's inlined into the query that uses it: the storefront view and the hand-written join had the **same plan**. It gives one name to a rule (`is_published`), so a new endpoint can't forget it. It caches nothing: a filtered aggregate view still read all 13,334 pages of `orders`.
- **`CREATE OR REPLACE VIEW`** keeps the existing columns as they are: add new ones at the **end** only, and repeat `WITH (security_invoker = true)`. Views **pin** the columns they use (`cannot alter type of a column used by a view or rule`), and `SELECT *` is expanded once, at creation.
- By default a view reads its tables with its **owner's** privileges, which can give a role a slice of a table, and which **bypassed RLS** (15 rows instead of 12). **`security_invoker = true`** uses the caller's privileges and policies; ShopNest's views use it.
- Single-table views are **updatable**. Without **`WITH CHECK OPTION`** an updated row vanished and an inserted one never appeared. `CASCADED` (the default) checks the views below too; `LOCAL` only its own.
- A **materialized view** stores the result and can be indexed: the dashboard went from **254 ms to 0.019 ms**, ten users from **18 to 84,234** loads per second. It's stale until refreshed, and only `REFRESH` can change it.
- A plain **`REFRESH`** holds `ACCESS EXCLUSIVE` and blocks readers (one waited 550 ms). **`CONCURRENTLY`** lets them read, needs a **unique index on plain columns without `WHERE`** and a populated view, and on a 1-million-row view costs **5.4 s instead of 1.0 s** plus dead rows.
- Refreshing needs ownership or **`MAINTAIN`** (PostgreSQL 17+), runs with a fixed **`search_path`** (give functions their own), and belongs in a **scheduled job**, not a trigger (an insert went from 3 ms to 255 ms).
- When refreshing everything is too slow, maintain a **summary table** incrementally: one day in **0.47 ms**, but you decide what to recompute.
- New in the schema: **migration 012** (`shop.published_catalog`, `shop.daily_sales_mv` and its unique index), and a `REFRESH MATERIALIZED VIEW` at the end of `seeds/reset.sh`.

**Next:** [Lesson 8.1: Functions (SQL & PL/pgSQL)](../8_programming_in_postgres/1_functions_sql_plpgsql.md). Moving reusable business logic into PostgreSQL: a function that calculates a ShopNest cart total, `LANGUAGE sql` vs `LANGUAGE plpgsql`, volatility (`IMMUTABLE`/`STABLE`/`VOLATILE`), and table-returning functions.
