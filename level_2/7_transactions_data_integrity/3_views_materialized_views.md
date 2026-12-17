# Lesson 7.3: Views & Materialized Views

> **Level:** Intermediate · **Time:** about 70 minutes · **Needs:** Lessons 2.6 (`GROUP BY`), 4.1 (`JOIN`), 5.5 (time zones), 7.1 (transactions)

## What you'll learn

1. **Regular views (`CREATE OR REPLACE VIEW`):** saved queries that hide join boilerplate and enforce consistent filters (like `is_published`)
2. How PostgreSQL executes views (**predicate pushdown**) and the **`CREATE OR REPLACE`** column rules
3. **`WITH (security_invoker = true)`** (PG 15+): why views run with the owner's permissions by default, and how to stop them bypassing Row-Level Security
4. **Updatable views & `WITH CHECK OPTION`:** writing through a view, and stopping rows from vanishing out of it
5. **Materialized views (`CREATE MATERIALIZED VIEW`):** caching expensive dashboard queries on disk, plus `WITH DATA` vs `WITH NO DATA`
6. **`REFRESH MATERIALIZED VIEW` vs `CONCURRENTLY`:** why a plain refresh blocks all dashboard readers, and the mandatory `UNIQUE` index for zero-downtime refreshes
7. **Regular View vs Materialized View vs Summary Table:** choosing the right tool for your dashboard

> 🔄 This lesson adds **migration 012** (`shop.published_catalog` and `shop.daily_sales_mv`, section 0). Add `REFRESH MATERIALIZED VIEW shop.daily_sales_mv;` to the end of `seeds/reset.sh` so the materialized view always reflects freshly seeded orders.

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

Apply it in a transaction:

```bash
psql -h localhost -U shopnest_app -d shopnest_dev \
     -v ON_ERROR_STOP=1 -1 -f migrations/012_reporting_views.sql
```

Check both objects right away:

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
```

> 💡 In `psql`, use **`\dv shop.*`** to list regular views, **`\dm shop.*`** to list materialized views, and **`\d+ shop.daily_sales_mv`** to inspect the stored query and indexes.

---

## 1. The ShopNest problem

Two real headaches have crept into ShopNest's codebase:

1. **Repeated boilerplate and leaked drafts:** Six different queries join `products` to `categories` and filter `WHERE is_published`. Last week, a new endpoint forgot `WHERE is_published`, and unpublished draft products (`Cast Iron Pan`, `Round Mirror`, `Linen Napkins`) showed up on the storefront.
2. **A slow admin dashboard:** The sales dashboard shows daily revenue, order counts, and average order value. Every time an executive reloads the page — or 10 analysts open it at 9 AM — PostgreSQL scans and aggregates `shop.orders` all over again. On 500,000 orders, that query takes seconds and competes with live checkouts for CPU and I/O.

**Regular views** solve problem 1 (clean, always-fresh abstraction).
**Materialized views** solve problem 2 (precomputed results stored on disk).

---

## 2. Regular views (`CREATE OR REPLACE VIEW`)

A regular view stores **only the SQL query definition**, never any rows. When you query a view, PostgreSQL rewrites your query by splicing the view's SQL into yours and optimizes the combined plan together:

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
```

Because PostgreSQL merges the view with your query (**predicate pushdown**), `WHERE category_slug = 'lighting'` uses the index on `categories.slug` just as if you had written the join by hand — there is **zero** performance penalty for a simple view.

### 2.1 Updating a view: `CREATE OR REPLACE VIEW` rules

You can evolve a view without dropping it (which would break anything depending on it), **as long as you keep the existing columns in the same order with the same names and types**. You *can* append new columns at the end:

```sql
-- ✅ Allowed: adding weight_grams at the end
CREATE OR REPLACE VIEW shop.published_catalog
WITH (security_invoker = true) AS
SELECT p.id, p.sku, p.name, c.name AS category_name, c.slug AS category_slug,
       p.price, p.stock, p.weight_grams
FROM   shop.products p
JOIN   shop.categories c ON c.id = p.category_id
WHERE  p.is_published;
```

If you need to **drop, rename, reorder, or change the type** of an existing column, PostgreSQL rejects `CREATE OR REPLACE VIEW` — you must `DROP VIEW` and recreate it (inside a transaction!).

### 2.2 ⚠️ Trap: View permissions & `security_invoker = true` (PG 15+)

By default in PostgreSQL, a view executes with the permissions of the **role that created the view** (`security_invoker = false`).

Why can that be a surprise?
- Sometimes it's intentional: you grant an `analyst` role `SELECT` on a sanitized view (`customer_public_info` with no email/phone) without granting access to the underlying `customers` table.
- **But** if you enable **Row-Level Security** (Lesson 13.2) so sellers only see their own rows, a view created by an admin role will silently **bypass** RLS unless you set **`WITH (security_invoker = true)`**!

Rule of thumb: set `WITH (security_invoker = true)` on views by default, and only omit it when you *intentionally* want the view to grant access to an otherwise-restricted table.

---

## 3. Updatable views & `WITH CHECK OPTION`

A view is **automatically updatable** (`INSERT`, `UPDATE`, `DELETE` work directly on the view!) if it selects from a **single table** and has no `JOIN`, `GROUP BY`, `DISTINCT`, `LIMIT`, `UNION`, or aggregates.

### The "vanishing row" trap

Suppose we create a single-table view of published products:

```sql
BEGIN;

CREATE VIEW shop.published_products AS
SELECT id, category_id, sku, name, price, stock, is_published
FROM   shop.products
WHERE  is_published
WITH CHECK OPTION;
```

Watch what happens when you update through it:

```sql
-- Updating price works (row still satisfies WHERE is_published)
UPDATE shop.published_products
SET    price = 13.00
WHERE  sku = 'KIT-MUG-350'
RETURNING sku, price;
-- KIT-MUG-350 | 13.00

-- Trying to unpublish through the view is BLOCKED by WITH CHECK OPTION!
UPDATE shop.published_products
SET    is_published = false
WHERE  sku = 'KIT-MUG-350';
-- ERROR:  new row violates check option for view "published_products"
-- DETAIL:  Failing row contains (1, ..., KIT-MUG-350, Ceramic Mug, ..., 13.00, 120, f).

ROLLBACK;
```

Without `WITH CHECK OPTION`, that second `UPDATE` would have **succeeded** — and `Ceramic Mug` would have instantly disappeared from the very view you just edited! Adding `WITH CHECK OPTION` (short for `WITH CASCADED CHECK OPTION`) enforces that every `INSERT` or `UPDATE` through the view must still satisfy the view's `WHERE` clause.

---

## 4. Materialized views (`CREATE MATERIALIZED VIEW`)

A regular view re-runs its query every time you `SELECT` from it. A **materialized view** runs the query **once** and **stores the resulting rows on disk**, just like a real table.

That gives you two big advantages for dashboards:
1. **Instant reads:** `SELECT * FROM daily_sales_mv` reads 5 pre-aggregated rows instead of scanning millions of `orders`.
2. **You can index it:** add B-tree, GIN (e.g., for cross-table full-text search from Lesson 6.5!), or any other index directly on the materialized view.

### The trade-off: data is stale until you refresh

Watch what happens when a new order arrives:

```sql
BEGIN;

-- A new $80 order arrives on Dec 5
INSERT INTO orders (customer_id, status, total_amount, placed_at)
VALUES (1, 'paid', 80.00, timestamptz '2026-12-05 15:00+00');

-- The materialized view STILL shows the old snapshot!
SELECT * FROM daily_sales_mv WHERE sale_day = '2026-12-05';
```

```
  sale_day  | order_count | revenue | avg_order_value
------------+-------------+---------+-----------------
 2026-12-05 |           2 |  110.00 |           55.00
```

PostgreSQL does **not** automatically update materialized views when `orders` changes. You explicitly tell it when to recompute with `REFRESH MATERIALIZED VIEW`.

*(Roll back that test order, or keep going in section 5 to see the refresh in action!)*

### `WITH DATA` vs `WITH NO DATA`

- **`WITH DATA`** (the default): runs the query immediately when `CREATE MATERIALIZED VIEW` executes.
- **`WITH NO DATA`**: creates the empty structure instantly (useful in fast migrations), leaving it unpopulated until the first refresh. Querying it before that first refresh raises an error:

```sql
CREATE MATERIALIZED VIEW shop.empty_mv AS SELECT 1 AS x WITH NO DATA;
SELECT * FROM shop.empty_mv;
-- ERROR:  materialized view "empty_mv" has not been populated
-- HINT:  Use the REFRESH MATERIALIZED VIEW command.
```

---

## 5. Refreshing materialized views: plain vs `CONCURRENTLY`

### 5.1 Plain refresh (blocks all readers!)

```sql
REFRESH MATERIALIZED VIEW shop.daily_sales_mv;
```

This runs the query from scratch and replaces the stored data. **The catch:** it acquires an **`ACCESS EXCLUSIVE` lock** on `daily_sales_mv` for the entire duration of the query. If the refresh takes 12 seconds, **every dashboard user trying to `SELECT` from `daily_sales_mv` hangs for 12 seconds**.

### 5.2 Concurrent refresh (zero-downtime for readers!)

```sql
REFRESH MATERIALIZED VIEW CONCURRENTLY shop.daily_sales_mv;
```

With `CONCURRENTLY`:
- PostgreSQL runs the query into a temporary snapshot, **diffs** it against the old materialized view, and applies only the changed rows (`INSERT`/`UPDATE`/`DELETE`).
- Dashboard readers keep querying the old snapshot with **zero blocking**.
- After the new `$80` order on `2026-12-05`, refreshing concurrently updates `daily_sales_mv`:

```
  sale_day  | order_count | revenue | avg_order_value
------------+-------------+---------+-----------------
 2026-12-05 |           3 |  190.00 |           63.33
```

### The two requirements for `CONCURRENTLY`

1. **A `UNIQUE` index with no `WHERE` clause** on one or more plain columns (no expressions). Without it:

```sql
-- Before creating daily_sales_mv_day_idx:
REFRESH MATERIALIZED VIEW CONCURRENTLY shop.daily_sales_mv;
-- ERROR:  cannot refresh materialized view "shop.daily_sales_mv" concurrently
-- HINT:  Create a unique index with no WHERE clause on one or more columns of the materialized view.
```

2. **The view must already be populated** (you cannot use `CONCURRENTLY` on a `WITH NO DATA` view for its very first population).

> ⚠️ **Two caveats with `CONCURRENTLY`:**
> - It's slightly slower than a plain refresh because it has to compute the diff (and takes extra temporary memory/disk). Unlike `CREATE INDEX CONCURRENTLY`, `REFRESH MATERIALIZED VIEW CONCURRENTLY` *can* run inside a transaction, though in production you should run it on its own schedule (`pg_cron`, Node cron, etc.) every 5–15 minutes — never inside a checkout!
> - **Never** put `REFRESH MATERIALIZED VIEW` inside a trigger on `orders` — every single checkout would recompute the entire materialized view!

---

## 6. Decision guide: View vs Materialized View vs Summary Table

| | Regular View | Materialized View | Summary Table (maintained by triggers or batch upsert) |
|---|---|---|---|
| **Data freshness** | Always 100% live | Stale between refreshes (e.g., 5 min / hourly) | Live (triggers) or scheduled (incremental batch) |
| **Read speed** | Runs underlying query every time | Instant (stored on disk, indexable) | Instant (stored on disk, indexable) |
| **Write/refresh cost** | Zero on writes | Recomputes **entire** query on refresh | Updates **only changed rows** (incremental!) |
| **Best for** | Hiding joins, enforcing `WHERE is_published`, column-level access control | Dashboards, reports, cross-table search views where slight staleness is OK | Huge append-only tables (100M+ rows) where full refresh is too slow |

Start with a **regular view**. When the query gets too slow for repeated reads and slight staleness is acceptable, switch to a **materialized view** (with a unique index + `CONCURRENTLY`). When even refreshing the materialized view takes too long (because it rescans 100M historical rows just to update today), move to an **incremental summary table** updated with `INSERT … ON CONFLICT` (Lesson 7.2) or triggers (Lesson 8.3).

---

## 7. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Expecting a regular view to cache results | Dashboard is still slow | A regular view is just a saved query — use a **materialized view** |
| Running `REFRESH MATERIALIZED VIEW` without `CONCURRENTLY` in production | Dashboard freezes during every refresh (`ACCESS EXCLUSIVE` lock) | Add a `UNIQUE` index and use `REFRESH MATERIALIZED VIEW CONCURRENTLY` |
| Creating a partial unique index (`WHERE ...`) for `CONCURRENTLY` | `ERROR: cannot refresh materialized view ... concurrently` | The unique index must cover **all rows** (no `WHERE` clause, no expressions) |
| Forgetting to refresh after seeding or bulk loads | Materialized view returns stale or empty results | Refresh in `seeds/reset.sh` and via a scheduled job in production |
| Calling `REFRESH MATERIALIZED VIEW` inside a row trigger on `orders` | Every checkout recomputes the entire dashboard and crawls to a halt | Refresh on a schedule (cron / `pg_cron`) or use an incremental summary table |
| Stacking views on top of views 5 levels deep | Unreadable plans, accidental duplicate joins, hard to drop/alter columns | Keep views shallow (1–2 layers max) |
| Updating a filtered view without `WITH CHECK OPTION` | Edited rows silently vanish from the view | Add `WITH CHECK OPTION` on updatable filtered views |
| Omitting `WITH (security_invoker = true)` on views over RLS tables | View accidentally bypasses Row-Level Security | Set `WITH (security_invoker = true)` (PG 15+) |

---

## 8. Exercises

Make sure migration 012 is applied (`./seeds/reset.sh` + `REFRESH MATERIALIZED VIEW shop.daily_sales_mv;`). Wrap experimental writes/views in `BEGIN … ROLLBACK` (or drop scratch views afterwards).

**Q1.** Query `shop.published_catalog` to show the total inventory value (`sum(price * stock)`) per `category_name`, highest first. Notice you didn't have to write the `JOIN` or `WHERE is_published`!

**Q2.** Create a regular view `shop.customer_order_summary` (with `security_invoker = true`) that shows every customer's `id`, `full_name`, `order_count` (excluding cancelled/refunded), and `total_spent` (0 for customers with no valid orders). Query it for the top 3 customers by `total_spent`.

**Q3.** Create an updatable view `shop.in_stock_products` showing `id, sku, name, price, stock` from `shop.products` where `stock > 0`, **with `WITH CHECK OPTION`**. Test updating `KIT-MUG-350`'s price (should succeed), then test setting `stock = 0` through the view (should fail). Roll back afterwards.

**Q4.** Look at `shop.daily_sales_mv`. Why does `2026-12-04` show only `1` order (`$49.95`) even though `seeds/002_seed_orders.sql` has **two** orders on `2026-12-04`?

**Q5.** Insert a new `'paid'` order of `$100.00` for `customer_id = 1` on `'2026-12-06 10:00+00'`. Query `shop.daily_sales_mv` before refreshing, then run `REFRESH MATERIALIZED VIEW CONCURRENTLY shop.daily_sales_mv;`, then query it again. (Run `./seeds/reset.sh` afterwards to restore the seed.)

**Q6.** Create a materialized view `shop.category_sales_mv` showing each category's `category_id`, `category_name`, `units_sold`, and `revenue` (from `order_items` + `orders` excluding cancelled/refunded), **plus** the unique index needed for concurrent refreshes. Test `REFRESH MATERIALIZED VIEW CONCURRENTLY shop.category_sales_mv;`, then drop it.

**Q7.** Try changing `shop.published_catalog` using `CREATE OR REPLACE VIEW` to **drop** the `stock` column. What error does PostgreSQL give, and why?

**Q8.** Explain why `REFRESH MATERIALIZED VIEW CONCURRENTLY` requires a `UNIQUE` index with no `WHERE` clause.

**Q9.** Why is calling `REFRESH MATERIALIZED VIEW shop.daily_sales_mv;` inside an `AFTER INSERT` trigger on `shop.orders` a terrible idea on a busy store?

**Q10. (Design)** ShopNest's product catalog has 50,000 products, and the search bar needs to search across `products.name`, `products.description`, `categories.name`, and aggregated `tags.name` (from `product_tags`). Remember from Lesson 6.5 that a `GENERATED` column can't join other tables. Design a materialized view (`shop.product_search_mv`) with the right indexes so both full-text search **and** `REFRESH MATERIALIZED VIEW CONCURRENTLY` work smoothly.

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
SELECT category_name,
       sum(price * stock) AS inventory_value
FROM   published_catalog
GROUP  BY category_name
ORDER  BY inventory_value DESC;
```

**A2.**
```sql
BEGIN;

CREATE OR REPLACE VIEW shop.customer_order_summary
WITH (security_invoker = true) AS
SELECT c.id,
       c.full_name,
       count(o.id) AS order_count,
       coalesce(sum(o.total_amount), 0) AS total_spent
FROM   shop.customers c
LEFT   JOIN shop.orders o
         ON o.customer_id = c.id
        AND o.status NOT IN ('cancelled', 'refunded')
GROUP  BY c.id, c.full_name;

SELECT *
FROM   shop.customer_order_summary
ORDER  BY total_spent DESC, id
LIMIT  3;

ROLLBACK;
```

**A3.**
```sql
BEGIN;

CREATE VIEW shop.in_stock_products AS
SELECT id, sku, name, price, stock
FROM   shop.products
WHERE  stock > 0
WITH CHECK OPTION;

UPDATE shop.in_stock_products
SET    price = 13.00
WHERE  sku = 'KIT-MUG-350'
RETURNING sku, price;
-- Succeeds

UPDATE shop.in_stock_products
SET    stock = 0
WHERE  sku = 'KIT-MUG-350';
-- ERROR:  new row violates check option for view "in_stock_products"

ROLLBACK;
```

**A4.** The second order on `2026-12-04` (`$12.50` by Rahim) has `status = 'cancelled'`, which `shop.daily_sales_mv` excludes via `WHERE status NOT IN ('cancelled', 'refunded')`.

**A5.**
```sql
INSERT INTO shop.orders (customer_id, status, total_amount, placed_at)
VALUES (1, 'paid', 100.00, timestamptz '2026-12-06 10:00+00');

SELECT * FROM shop.daily_sales_mv WHERE sale_day = '2026-12-06';
-- (0 rows — stale!)

REFRESH MATERIALIZED VIEW CONCURRENTLY shop.daily_sales_mv;

SELECT * FROM shop.daily_sales_mv WHERE sale_day = '2026-12-06';
-- 2026-12-06 | 1 | 100.00 | 100.00
```

**A6.**
```sql
CREATE MATERIALIZED VIEW shop.category_sales_mv AS
SELECT c.id                             AS category_id,
       c.name                           AS category_name,
       coalesce(sum(oi.quantity), 0)    AS units_sold,
       coalesce(sum(oi.line_total), 0)  AS revenue
FROM   shop.categories c
LEFT   JOIN shop.products p ON p.category_id = c.id
LEFT   JOIN (
    SELECT oi.product_id, oi.quantity, oi.line_total
    FROM   shop.order_items oi
    JOIN   shop.orders o ON o.id = oi.order_id
    WHERE  o.status NOT IN ('cancelled', 'refunded')
) oi ON oi.product_id = p.id
GROUP  BY c.id, c.name
WITH DATA;

CREATE UNIQUE INDEX category_sales_mv_id_idx
    ON shop.category_sales_mv (category_id);

REFRESH MATERIALIZED VIEW CONCURRENTLY shop.category_sales_mv;
SELECT * FROM shop.category_sales_mv ORDER BY revenue DESC;

DROP MATERIALIZED VIEW shop.category_sales_mv;
```

**A7.** PostgreSQL raises:
`ERROR: cannot drop columns from view`
Other views, functions, or apps may depend on the view's exact column list and types. `CREATE OR REPLACE VIEW` only allows changing the query body or **appending** new columns at the end; dropping/renaming columns requires `DROP VIEW` + `CREATE VIEW`.

**A8.** `REFRESH MATERIALIZED VIEW CONCURRENTLY` works by diffing the old materialized view against the newly computed result to find which specific rows were inserted, updated, or deleted. Without a unique index covering every row, PostgreSQL cannot unambiguously match an old row to its new version.

**A9.** Every single `INSERT` into `orders` would re-scan and re-aggregate the **entire** `orders` table (and either lock out all readers or serialize every checkout behind a full refresh!). On a busy store, checkouts would time out immediately. Refresh on a schedule (e.g., every 5 minutes) or maintain an incremental summary table.

**A10.**
```sql
CREATE MATERIALIZED VIEW shop.product_search_mv AS
SELECT p.id AS product_id,
       p.sku,
       p.name,
       p.price,
       p.stock,
       p.is_published,
       setweight(to_tsvector('english', coalesce(p.name, '')), 'A') ||
       setweight(to_tsvector('english', coalesce(c.name, '')), 'B') ||
       setweight(to_tsvector('english', coalesce(string_agg(t.name, ' '), '')), 'B') ||
       setweight(to_tsvector('english', coalesce(p.description, '')), 'C') ||
       setweight(to_tsvector('simple',  coalesce(p.sku, '')), 'D') AS search_vec
FROM   shop.products p
JOIN   shop.categories c ON c.id = p.category_id
LEFT   JOIN shop.product_tags pt ON pt.product_id = p.id
LEFT   JOIN shop.tags t          ON t.id = pt.tag_id
GROUP  BY p.id, c.name
WITH DATA;

-- 1. Required for REFRESH MATERIALIZED VIEW CONCURRENTLY
CREATE UNIQUE INDEX product_search_mv_id_idx
    ON shop.product_search_mv (product_id);

-- 2. Makes full-text search fast
CREATE INDEX product_search_mv_vec_gin_idx
    ON shop.product_search_mv USING gin (search_vec);
```

</details>

---

## Summary

- **Regular views (`CREATE OR REPLACE VIEW`)** store only a query — always fresh, zero storage, predicate pushdown keeps them fast. Set **`WITH (security_invoker = true)`** (PG 15+) so they respect the caller's permissions and RLS.
- Simple single-table views are **updatable**; add **`WITH CHECK OPTION`** so writes can't push rows outside the view's filter.
- **Materialized views (`CREATE MATERIALIZED VIEW`)** store query results on disk and can be **indexed**, making heavy dashboards instant at the cost of staleness between refreshes.
- Always add a **`UNIQUE` index** (no `WHERE` clause) and refresh with **`REFRESH MATERIALIZED VIEW CONCURRENTLY`** so dashboard readers are never blocked.
- Don't refresh materialized views from row triggers; refresh on a schedule, or graduate to an incremental summary table when full refreshes get too slow.
- New in the schema: **migration 012** (`shop.published_catalog` view and `shop.daily_sales_mv` materialized view). Add `REFRESH MATERIALIZED VIEW shop.daily_sales_mv;` to `seeds/reset.sh`.

**Next:** [Lesson 8.1: Functions (SQL & PL/pgSQL)](../8_programming_in_postgres/1_functions_sql_plpgsql.md). Moving reusable business logic inside PostgreSQL — building a function that calculates a ShopNest cart total, `LANGUAGE sql` vs `LANGUAGE plpgsql`, volatility (`IMMUTABLE`/`STABLE`/`VOLATILE`), and table-returning functions.
