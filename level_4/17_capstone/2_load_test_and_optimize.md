# Lesson 17.2: Load Test and Optimize

> **Level:** Production · **Time:** about 100 minutes · **Needs:** Lessons 9.2–9.5 (index types, covering indexes, pitfalls), 10.1 (`EXPLAIN`), 10.4 (rewriting queries), 10.5 (`pg_stat_statements`), 11.3 (lock waits), 11.7 (WAL, commit), 12.4 (`CONCURRENTLY`), 13.2 (RLS performance, section 10), 15.1 (server settings), 17.1 (`ops/rebuild.sh`, the lint, the smoke test)

## What you'll learn

1. A **data generator** for the exact ShopNest schema: **12.9 million rows, 3.6 GB in 6 minutes**, with power-law sellers and customers, and two years of orders that grow every month
2. What the schema's own triggers and foreign keys cost on a bulk load: **48 of 116 seconds** for 2 million orders went to the audit trigger
3. A **workload** that behaves like the API (pgbench scripts as `shopnest_web`, with the RLS context): **313 transactions/s**, and two statements taking **96.6%** of all database time
4. Why two permissive RLS policies made an index useless (**497 ms**), and why the fix was **in the query**, not only the index (**15.6 ms**)
5. A category page that read **35,724 rows to show 24** (**28 ms → 0.10 ms**) by giving the planner a constant
6. The nightly archive: **71 ms per order**, about 2.5 hours, because a foreign key had only a **partial** index, and the 17.1 lint passed it. After the fix: **126,107 orders in 17.6 s**
7. After migration 033: **313 → 4,365 transactions/s**, average latency **51 → 3.7 ms**
8. A **flash sale** on one product: **193 checkouts/s**, whatever the SQL order. The limit is one commit flush per sale, and splitting the stock across 8 rows brings it to **785/s**
9. When to **stop**: the next item on the list (search, 2 ms, a correct plan) isn't a problem, and the unused-index list was mostly load-bearing

> 🔄 This lesson adds **`ops/loadtest/`** (`generate.sql`, `run.sh`, `top.sql`, `workload/*.sql`) and **migration 033** (`033_load_test_indexes.sql`). It fixes **rule 2 of `ops/checks/schema_lint.sql`**, and changes two API queries (the category page and the seller dashboard, section 7).
>
> 🧪 The lab is Lesson 17.1's image (`shopnest-pg:18`: PostgreSQL 18.7, PostGIS 3.6.4, pgvector 1.0.0) on a 12-core machine with 15 GB of RAM and an NVMe disk, server settings from Lesson 15.1 scaled to the lab. Your numbers will differ; the ratios between them are what matters.

---

## 1. The ShopNest problem

ShopNest's schema now builds from Git in 2.5 seconds, passes its lint and its smoke test. With 22 products.

The business plan says 2 million orders over the next two years, 2,000 sellers, half a million customers. Nobody knows what happens to the 55 indexes, 31 policies and 8 triggers at that size:

- Do the RLS policies (Lesson 13.2) still let the indexes work, with **several** policies per table?
- Do the triggers (audit log, `order_placed_at`, price history) slow writes down?
- Do the nightly jobs (archiving, materialized views) finish in the night?
- What happens when 16 API workers hit all of it at once, or all buy the same product?

Waiting for production to answer is expensive. This lesson builds the future on a lab server, measures it, fixes what breaks, and measures again. The method matters more than the fixes:

1. **Data**: realistic sizes and **skew**, through the real schema.
2. **Workload**: the API's queries, as the API's role, in the API's proportions.
3. **Measure**: `pg_stat_statements` says *where* the time goes, `EXPLAIN` says *why*.
4. **Fix one thing, measure again.** A fix that wasn't measured is a guess.
5. **Stop** when what's left is acceptable or not fixable with SQL.

---

## 2. Lab setup

```bash
cd shopnest                                        # your project: migrations/, seeds/, ops/
podman build -t shopnest-pg:18 ops/ci              # Lesson 17.1
podman run -d --name lab172 --env-file ops/ci/lab.env -v "$PWD:/shopnest:z" --shm-size=1g shopnest-pg:18 \
  -c shared_buffers=2GB -c effective_cache_size=8GB -c work_mem=16MB -c maintenance_work_mem=1GB \
  -c max_wal_size=8GB -c random_page_cost=1.1 -c track_io_timing=on \
  -c shared_preload_libraries=pg_stat_statements -c pg_stat_statements.track=all
podman exec lab172 bash -c 'cd /shopnest && ops/rebuild.sh'
podman exec lab172 psql -U postgres -d shopnest_dev -c 'CREATE EXTENSION pg_stat_statements SCHEMA extensions'
```

- The `-c` settings are Lesson 15.1's, sized for a lab machine that runs other things too. `track_io_timing` adds read and write times to `EXPLAIN (BUFFERS)`.
- **`pg_stat_statements.track = all`** records statements **inside** functions too (`search_catalog`'s queries, the audit trigger's `INSERT`). With `top`, a slow function would be one opaque line.
- `SCHEMA extensions`: Lesson 17.1's lint rule 8 checks it.

A load test needs a **separate server**. It writes gigabytes of fake data, runs the CPU at 100% and is reset many times. None of that belongs near real customers.

---

## 3. Data: 12.9 million rows

### 3.1 What makes test data realistic

Ten million identical rows test nothing. What matters:

- **Sizes** in the right ratios: 2,000 sellers, 500,000 customers, 200,000 products, 2 million orders, about 1.8 items per order.
- **Skew.** Real marketplaces have a few huge sellers and many tiny ones, and a few customers who order every week. Queries that are fast for an average seller can be slow for the biggest one. `power(random(), 3)` puts most products in the first sellers' catalogs.
- **Time.** More orders every month (`sqrt(random())` over two years), old orders delivered, recent ones pending, paid or shipped, because the dashboards and the archive filter by date and status.
- **The real write path.** The rows go through the real tables, with their constraints, triggers and foreign keys, as the owner (`shopnest_app`). So the load is itself a measurement.
- **Determinism.** `setseed()` makes every run produce the same data, so a before/after comparison compares the schema and not luck.

### 3.2 `ops/loadtest/generate.sql`

```sql
-- ops/loadtest/generate.sql
-- Two years of a busy ShopNest marketplace, for load tests (Lesson 17.2). NEVER on production.
-- Runs as shopnest_app on a fresh build (ops/rebuild.sh), after ./seeds/reset.sh; the seed rows stay.
--   psql -U shopnest_app -d shopnest_dev -v ON_ERROR_STOP=1 -f ops/loadtest/generate.sql
-- Deterministic: setseed() makes every run produce the same data.
\set ON_ERROR_STOP on
\timing on
SELECT setseed(0.17);
SET work_mem = '256MB';

-- ---------------------------------------------------------------
-- 1. Sellers and customers
-- ---------------------------------------------------------------
INSERT INTO shop.sellers (slug, display_name, created_at)
SELECT 'seller-' || g, 'Seller ' || g, timestamptz '2024-06-01' + random() * interval '500 days'
FROM   generate_series(1, 2000) AS g;

INSERT INTO shop.customers (email, full_name, is_active, created_at, updated_at)
SELECT 'c' || g || '@mail.test', 'Customer ' || g, random() < 0.97,
       timestamptz '2024-06-01' + random() * interval '900 days', now()
FROM   generate_series(1, 500000) AS g;

-- ---------------------------------------------------------------
-- 2. Products: a few big sellers, many small ones (power law)
-- ---------------------------------------------------------------
CREATE TEMP TABLE words AS
SELECT ARRAY['Rustic','Handmade','Classic','Modern','Vintage','Minimal','Woven','Carved','Glazed','Painted',
             'Hammered','Polished','Natural','Organic','Soft','Large','Small','Round','Square','Tall'] AS adj,
       ARRAY['Bamboo','Ceramic','Cotton','Jute','Linen','Brass','Copper','Teak','Oak','Glass',
             'Terracotta','Wool','Silk','Rattan','Steel'] AS mat,
       ARRAY['Mug','Bowl','Plate','Vase','Lamp','Basket','Tray','Cushion','Throw','Rug','Clock','Mirror',
             'Jar','Kettle','Candle','Planter','Frame','Shelf','Stool','Napkin','Coaster','Pendant','Lantern',
             'Teapot','Cup','Spoon','Board','Box','Hook','Bell'] AS noun;

-- random() in a select list runs once per row: every product gets its own seller, name and price.
-- power(random(), 3): most products belong to the first sellers, most sellers have a handful.
-- Ids are looked up, not assumed: sequences skip values (a seed's ON CONFLICT uses one up).
INSERT INTO shop.products (seller_id, category_id, sku, name, description, price, stock, weight_grams,
                           is_published, deleted_at, created_at, updated_at)
SELECT (SELECT min(id) FROM shop.sellers WHERE slug LIKE 'seller-%') + floor(2000 * power(random(), 3))::int,
       1 + floor(random() * 5)::int,
       'GEN-' || g,
       w.adj[1 + floor(random() * 20)::int] || ' ' || w.mat[1 + floor(random() * 15)::int] || ' '
           || w.noun[1 + floor(random() * 30)::int],
       'Made by hand, ' || lower(w.adj[1 + floor(random() * 20)::int]) || ' finish',
       round((3 + random() * random() * 300)::numeric, 2),
       floor(random() * 200)::int,
       100 + floor(random() * 4000)::int,
       random() < 0.92,
       CASE WHEN random() < 0.03 THEN now() - random() * interval '300 days' END,
       timestamptz '2024-06-01' + random() * interval '500 days',
       now()
FROM   generate_series(1, 200000) AS g, words AS w;

-- ---------------------------------------------------------------
-- 3. Orders: one seller each (Lesson 16.1), more of them every month, 2 years
-- ---------------------------------------------------------------
CREATE TEMP TABLE sellable AS
SELECT row_number() OVER (ORDER BY id) AS rn, id, seller_id, price
FROM   shop.products
WHERE  is_published AND deleted_at IS NULL AND sku LIKE 'GEN-%';
CREATE INDEX ON sellable (rn);
CREATE TEMP TABLE seller_catalog AS
SELECT seller_id, array_agg(id) AS ids, array_agg(price) AS prices, count(*)::int AS n
FROM   sellable GROUP BY seller_id;
CREATE UNIQUE INDEX ON seller_catalog (seller_id);
ANALYZE sellable, seller_catalog;

-- Each order: a random sellable product decides the seller (big catalogs get more orders),
-- customers follow a power law too, and later months have more orders (sqrt).
CREATE TEMP TABLE gen_orders AS
SELECT x.id, sp.seller_id, x.customer_id, x.placed_at, x.n_items, x.r
FROM  (SELECT (SELECT max(id) FROM shop.orders) + g                                 AS id,
              1 + floor(random() * (SELECT count(*) FROM sellable))::int            AS rn,
              (SELECT min(id) FROM shop.customers WHERE email LIKE 'c%@mail.test')
                + floor(500000 * power(random(), 1.6))::int                         AS customer_id,
              timestamptz '2025-01-01'
                + sqrt(random()) * (now() - interval '1 hour' - timestamptz '2025-01-01') AS placed_at,
              1 + floor(random() * random() * 5)::int                               AS n_items,
              random()                                                              AS r
       FROM   generate_series(1, 2000000) AS g) AS x
JOIN   sellable sp ON sp.rn = x.rn;

CREATE TEMP TABLE gen_items AS
SELECT DISTINCT ON (o.id, c.ids[k.idx])
       o.id AS order_id, o.seller_id, c.ids[k.idx] AS product_id,
       1 + floor(random() * random() * 3)::int AS quantity, c.prices[k.idx] AS unit_price
FROM   gen_orders o
JOIN   seller_catalog c ON c.seller_id = o.seller_id
CROSS  JOIN LATERAL (SELECT 1 + floor(random() * c.n)::int AS idx
                     FROM generate_series(1, o.n_items) AS i) AS k
ORDER  BY o.id, c.ids[k.idx];

\echo 'orders (audit trigger fires per row):'
EXPLAIN (ANALYZE, COSTS OFF)
INSERT INTO shop.orders (id, seller_id, customer_id, status, total_amount, placed_at, created_at, updated_at)
OVERRIDING SYSTEM VALUE
SELECT o.id, o.seller_id, o.customer_id,
       CASE WHEN o.placed_at < now() - interval '14 days' THEN
                CASE WHEN o.r < 0.92 THEN 'delivered' WHEN o.r < 0.97 THEN 'cancelled' ELSE 'refunded' END
            ELSE CASE WHEN o.r < 0.10 THEN 'pending' WHEN o.r < 0.40 THEN 'paid'
                      WHEN o.r < 0.80 THEN 'shipped' ELSE 'delivered' END END,
       t.total, o.placed_at, o.placed_at, o.placed_at
FROM   gen_orders o
JOIN  (SELECT order_id, sum(quantity * unit_price) AS total FROM gen_items GROUP BY order_id) t ON t.order_id = o.id
ORDER  BY o.id;
SELECT setval(pg_get_serial_sequence('shop.orders', 'id'), (SELECT max(id) FROM shop.orders));

\echo 'order_items (set_order_placed_at trigger fires per row):'
EXPLAIN (ANALYZE, COSTS OFF)
INSERT INTO shop.order_items (order_id, seller_id, product_id, quantity, unit_price)
SELECT order_id, seller_id, product_id, quantity, unit_price FROM gen_items ORDER BY order_id;

-- ---------------------------------------------------------------
-- 4. Payments for every order that was paid, the confirmation email of every order
-- ---------------------------------------------------------------
INSERT INTO shop.payments (order_id, amount, status, provider_ref, created_at)
SELECT o.id, o.total_amount,
       CASE WHEN o.status = 'refunded' THEN 'refunded' ELSE 'captured' END,
       'pi_gen_' || o.id, o.placed_at + interval '2 minutes'
FROM   gen_orders g JOIN shop.orders o ON o.id = g.id
WHERE  o.status IN ('paid', 'shipped', 'delivered', 'refunded');

INSERT INTO shop.email_jobs (order_id, kind, status, attempts, run_after, sent_at, created_at)
SELECT o.id, 'order_confirmation', 'sent', 1, o.placed_at, o.placed_at + interval '30 seconds', o.placed_at
FROM   gen_orders o;

-- ---------------------------------------------------------------
-- 5. Tags and flash sales
-- ---------------------------------------------------------------
INSERT INTO shop.product_tags (product_id, tag_id)
SELECT DISTINCT p.id, 1 + floor(random() * 5)::int
FROM   shop.products p, generate_series(1, 2) AS i
WHERE  p.sku LIKE 'GEN-%' AND random() < 0.6;

INSERT INTO shop.flash_sales (product_id, name, discount_pct, active_during)
SELECT id, 'Generated sale', 5 + floor(random() * 40),
       tstzrange(d, d + interval '3 days')
FROM  (SELECT id, now() - random() * interval '600 days' AS d
       FROM shop.products WHERE sku LIKE 'GEN-%' AND random() < 0.05) s;

ANALYZE;
\timing off

-- ---------------------------------------------------------------
-- 6. What we have
-- ---------------------------------------------------------------
SELECT c.relname AS table_name, to_char(c.reltuples, 'FM99,999,999') AS rows,
       pg_size_pretty(pg_total_relation_size(c.oid)) AS size
FROM   pg_class c
WHERE  c.relnamespace = 'shop'::regnamespace AND c.relkind = 'r' AND c.reltuples > 1000
ORDER  BY c.reltuples DESC;
SELECT pg_size_pretty(pg_database_size(current_database())) AS database_size;
```

Design notes:

- **`random()` in a select list runs once per row.** In an uncorrelated subquery it runs **once**, and every row gets the same value. The first draft had `JOIN sellable ON rn = 1 + floor(random() * …)`: a volatile function in a join condition, which the planner may evaluate for every *pair* of rows. Section 3's subquery `x` computes `rn` first, then joins on a plain column.
- **Each order has one seller**, and its items come from that seller's catalog (`seller_catalog.ids`): the composite foreign keys from Lesson 12.2 would reject anything else.
- **Totals come from the items**, computed before the orders are inserted. Inserting orders first and updating their totals later would fire the audit trigger a second time on 2 million rows.
- **Look ids up, don't assume them.** My first run assumed generated sellers started at id 4. They started at 6, because `ops/rebuild.sh` runs the seeds twice and seed 007's `INSERT … ON CONFLICT DO NOTHING` uses up a sequence value even when it inserts nothing. The products insert failed with `Key (seller_id)=(5) is not present in table "sellers"`.

### 3.3 Running it

```bash
podman exec lab172 bash -c 'cd /shopnest && time psql -X -U shopnest_app -d shopnest_dev -v ON_ERROR_STOP=1 -f ops/loadtest/generate.sql'
```

```
INSERT 0 2000                       Time: 13.942 ms
INSERT 0 500000                     Time: 4744.390 ms (00:04.744)
INSERT 0 200000                     Time: 25292.922 ms (00:25.293)
SELECT 2000000                      Time: 1705.998 ms (00:01.706)
SELECT 3622868                      Time: 77237.478 ms (01:17.237)
…
      table_name       |   rows    |  size
-----------------------+-----------+---------
 order_items           | 3,622,869 | 437 MB
 audit_log_2026_12     | 2,199,847 | 1265 MB
 orders                | 2,000,017 | 600 MB
 email_jobs            | 2,000,000 | 294 MB
 payments              | 1,896,309 | 331 MB
 customers             | 500,009   | 122 MB
 product_tags          | 225,268   | 20 MB
 product_price_history | 200,022   | 30 MB
 products              | 200,022   | 117 MB
 flash_sales           | 9,751     | 2240 kB
 sellers               | 2,003     | 368 kB

 database_size
---------------
 3636 MB

real    6m2.022s
```

(`ANALYZE` without a table name also prints a warning for each shared catalog, such as `permission denied to analyze "pg_authid"`. The owner of a database can't analyze the cluster's shared tables. Harmless.)

**12.9 million rows, 3.6 GB, 6 minutes.** Two things are already worth noticing:

- **`audit_log` is the biggest table**: 1,265 MB, twice the size of `orders`. Every inserted order and product writes a JSONB copy of the whole row (Lesson 8.3). That's the price of a complete history, and the reason Lesson 12.1 partitioned it by month: retention is a `DROP TABLE` per month. Plan the disk for it.
- **The load itself was a measurement.** `EXPLAIN ANALYZE` on an `INSERT` lists the time of every trigger, including the hidden ones that check foreign keys:

```
 Insert on orders (actual time=29232.356..29232.358 rows=0.00 loops=1)
 …
 Trigger for constraint orders_customer_id_fkey: time=16848.822 calls=2000000
 Trigger for constraint orders_status_fkey: time=9948.644 calls=2000000
 Trigger for constraint orders_seller_id_fkey: time=10294.272 calls=2000000
 Trigger for constraint orders_checkout_id_fkey: time=1402.371 calls=2000000
 Trigger orders_audit_trg: time=48156.984 calls=2000000
 Execution Time: 116318.644 ms
```

```
 Insert on order_items (actual time=31876.399..31876.400 rows=0.00 loops=1)
 …
 Trigger for constraint order_items_order_seller_fkey: time=19183.544 calls=3622868
 Trigger for constraint order_items_product_seller_fkey: time=21698.776 calls=3622868
 Trigger for constraint order_items_order_placed_at_fkey: time=18810.626 calls=3622868
 Trigger order_items_set_order_placed_at_trg: time=16887.621 calls=3622868
 Execution Time: 92004.286 ms
```

| 2 million orders | seconds | share |
|---|---|---|
| Writing the rows and indexes | 29.2 | 25% |
| 4 foreign-key checks | 38.5 | 33% |
| Audit trigger (`to_jsonb` + an insert into `audit_log`) | 48.2 | 41% |

The insert itself was a quarter of the time. Per order, the audit trigger costs about **24 µs** and the foreign keys about **19 µs**: invisible at checkout (one order at a time), decisive in a bulk load. A one-time import of a big seller's 50,000 historical orders would spend most of its time here. Lesson 12.4's rules apply: batches, off-peak, and a deliberate decision about the audit trail. Disabling the trigger (`ALTER TABLE … DISABLE TRIGGER`) would leave those orders **without history**, which is a business decision, not a speed-up.

`order_items`' three foreign-key checks are composite (`(order_id, seller_id)`, `(product_id, seller_id)`, `(order_id, order_placed_at)`): Lesson 12.2's tenant safety and 12.4's partition preparation, at 16 µs per item. Worth it, and now measured.

---

## 4. Workload: the API as pgbench

### 4.1 The scripts

pgbench runs **custom scripts** (`-f`) with weights, and reports latency per statement (`-r`). Each script is one thing the API does, written the way the API does it (Lesson 16.1): one transaction, the RLS context with `set_config(…, true)`, logged in as `shopnest_web`. As a superuser or the owner, RLS wouldn't apply, and the test would measure a different database.

```sql
-- ops/loadtest/workload/browse.sql
-- Storefront: a product page and a category page, as a shopper (no context)
\set pid random(1, 200022)
\set cat random(1, 5)
SELECT id, sku, name, price, stock, attributes, image_paths FROM shop.products WHERE id = :pid;
SELECT id, sku, name, price FROM shop.published_catalog
WHERE  category_slug = (SELECT slug FROM shop.categories WHERE id = :cat)
ORDER  BY price LIMIT 24;
```

```sql
-- ops/loadtest/workload/search.sql
-- Storefront search (Lesson 16.2); 2 of 8 queries have a typo and take the fallback path
\set q random(1, 8)
SELECT id, name, price FROM shop.search_catalog(
  CASE :q WHEN 1 THEN 'ceramic mug' WHEN 2 THEN 'teak tray'    WHEN 3 THEN 'wool throw'  WHEN 4 THEN 'brass lamp'
          WHEN 5 THEN 'jute basket' WHEN 6 THEN 'glass vase'   WHEN 7 THEN 'cermaic bowl' ELSE 'ratan lantern' END, 20);
```

```sql
-- ops/loadtest/workload/cart.sql
-- Cart total (migration 032), two published products
\set r1 random(1, 200022)
\set r2 random(1, 200022)
SELECT id AS p1 FROM shop.products WHERE id >= :r1 ORDER BY id LIMIT 1 \gset
SELECT id AS p2 FROM shop.products WHERE id >= :r2 ORDER BY id LIMIT 1 \gset
SELECT * FROM shop.calculate_cart_total(ARRAY[:p1, :p2]::bigint[], ARRAY[1, 2]);
```

```sql
-- ops/loadtest/workload/my_orders.sql
-- "My orders" (Lesson 13.2): the customer context does the filtering
\set c random(10, 500009)
BEGIN;
SELECT set_config('app.customer_id', ':c', true);
SELECT o.public_id, o.status, o.total_amount, o.placed_at, s.display_name
FROM   shop.orders o JOIN shop.sellers s ON s.id = o.seller_id
ORDER  BY o.placed_at DESC LIMIT 20;
END;
```

```sql
-- ops/loadtest/workload/seller_dashboard.sql
-- Seller dashboard (Lesson 12.2): last 30 days, and best sellers; the seller context does the filtering
\set s random(6, 2005)
BEGIN;
SELECT set_config('app.seller_id', ':s', true);
SELECT (placed_at AT TIME ZONE 'Asia/Dhaka')::date AS day, count(*) AS orders, sum(total_amount) AS revenue
FROM   shop.orders
WHERE  placed_at >= now() - interval '30 days' AND status NOT IN ('cancelled', 'refunded')
GROUP  BY 1 ORDER BY 1;
SELECT p.name, sum(i.quantity) AS sold
FROM   shop.order_items i JOIN shop.products p ON p.id = i.product_id
WHERE  i.order_placed_at >= now() - interval '30 days'
GROUP  BY p.id, p.name ORDER BY sold DESC LIMIT 10;
END;
```

```sql
-- ops/loadtest/workload/checkout.sql
-- Checkout (Lessons 16.1, 16.4) and the payment webhook (Lesson 8.4): one product, one seller
\set c random(10, 500009)
\set r random(1, 200022)
BEGIN;
SELECT set_config('app.customer_id', ':c', true);
SELECT id AS pid, seller_id AS sid, price FROM shop.products WHERE id >= :r ORDER BY id LIMIT 1 \gset
INSERT INTO shop.checkouts (id, customer_id) VALUES (gen_random_uuid(), :c) RETURNING id AS checkout_id \gset
SELECT set_config('app.seller_id', ':sid', true);
UPDATE shop.products SET stock = stock - 1 WHERE id = :pid AND stock >= 1;
INSERT INTO shop.orders (customer_id, checkout_id, total_amount)
VALUES (:c, ':checkout_id', :price) RETURNING id AS oid \gset
INSERT INTO shop.order_items (order_id, product_id, quantity, unit_price) VALUES (:oid, :pid, 1, :price);
INSERT INTO shop.email_jobs (order_id, kind) VALUES (:oid, 'order_confirmation')
ON CONFLICT (order_id) WHERE kind = 'order_confirmation' DO NOTHING;
END;
SELECT outcome FROM shop.process_payment_result(:oid, :price, 'captured', 'pi_lt_:oid');
```

Notes:

- **`WHERE id >= :r ORDER BY id LIMIT 1`** picks a random product that the storefront can see. A random id may be unpublished or deleted, and RLS hides it, so "the next visible one" is a valid product every time. `\gset` stores the result in pgbench variables, as in psql.
- **The seller and customer ranges** (`6, 2005`, `10, 500009`) come from the generated data (section 3.2's note on ids).
- **Simplified on purpose:** the checkout script doesn't roll back when the stock `UPDATE` finds nothing. The real API does (Lesson 16.1). With 0–200 in stock and random products, it rarely matters for a load test.

### 4.2 `run.sh` and `top.sql`

```bash
#!/usr/bin/env bash
# ops/loadtest/run.sh LABEL [seconds]: the API's mix, as shopnest_web, 16 clients (Lesson 17.2).
# Resets pg_stat_statements first, so ops/loadtest/top.sql shows only this run.
set -euo pipefail
cd "$(dirname "$0")/workload"
psql -X -q -U postgres -d shopnest_dev -c 'SELECT pg_stat_statements_reset()' >/dev/null
echo "== $1"
pgbench -n -U shopnest_web -d shopnest_dev -c 16 -j 4 -T "${2:-60}" -r \
        -f browse.sql@40 -f search.sql@15 -f cart.sql@15 -f my_orders.sql@10 \
        -f seller_dashboard.sql@10 -f checkout.sql@10
```

```sql
-- ops/loadtest/top.sql: where the last run's time went (Lesson 10.5), statements inside functions included
SELECT calls,
       round(total_exec_time)                                        AS total_ms,
       round(mean_exec_time::numeric, 2)                             AS mean_ms,
       round((100 * total_exec_time / sum(total_exec_time) FILTER (WHERE toplevel) OVER ())::numeric, 1) AS pct,
       CASE WHEN toplevel THEN '' ELSE '↳' END                       AS nested,
       left(regexp_replace(query, '\s+', ' ', 'g'), 80)              AS query
FROM   pg_stat_statements
WHERE  dbid = (SELECT oid FROM pg_database WHERE datname = 'shopnest_dev')
AND    query NOT LIKE 'SELECT set_config%' AND query NOT IN ('BEGIN', 'END')
ORDER  BY total_exec_time DESC
LIMIT  12;
```

- **`-n`**: no `VACUUM` of pgbench's own tables (there are none).
- **The weights** are the API's real mix, from its request logs: 40% browsing, 15% search, 15% cart updates, 10% each for orders, dashboards and checkouts. A load test with the wrong mix optimizes the wrong thing.
- **`pct`** is each statement's share of **top-level** time. Nested statements (`↳`) are part of their caller's time, so their percentages overlap with it.

### 4.3 Baseline

```bash
podman exec lab172 bash -c 'cd /shopnest && ops/loadtest/run.sh baseline 60'
```

```
number of clients: 16
number of threads: 4
duration: 60 s
number of transactions actually processed: 18786
number of failed transactions: 0 (0.000%)
latency average = 51.176 ms
tps = 312.649378 (without initial connection time)
SQL script 1: browse.sql
 - latency average = 81.054 ms
         0.881           0 SELECT id, sku, name, price, stock, attributes, image_paths FROM shop.products WHERE id = :pid;
        80.094           0 SELECT id, sku, name, price FROM shop.published_catalog
SQL script 2: search.sql
 - latency average = 4.122 ms
SQL script 3: cart.sql
 - latency average = 2.836 ms
SQL script 4: my_orders.sql
 - latency average = 3.733 ms
SQL script 5: seller_dashboard.sql
 - latency average = 153.520 ms
         2.323           0 SELECT (placed_at AT TIME ZONE 'Asia/Dhaka')::date AS day, count(*) AS orders, sum(total_amount) AS revenue
       149.961           0 SELECT p.name, sum(i.quantity) AS sold
SQL script 6: checkout.sql
 - latency average = 20.796 ms
```

```bash
podman exec lab172 psql -X -U postgres -d shopnest_dev -f /shopnest/ops/loadtest/top.sql
```

```
 calls | total_ms | mean_ms | pct  | nested |                                      query
-------+----------+---------+------+--------+----------------------------------------------------------------------------------
  7552 |   596760 |   79.02 | 66.2 |        | SELECT id, sku, name, price FROM shop.published_catalog WHERE category_slug = (S
  1849 |   274227 |  148.31 | 30.4 |        | SELECT p.name, sum(i.quantity) AS sold FROM shop.order_items i JOIN shop.product
  2784 |     9044 |    3.25 |  1.0 |        | SELECT id, name, price FROM shop.search_catalog( CASE $1 WHEN $2 THEN $3 WHEN $4
  3489 |     8099 |    2.32 |  0.9 | ↳      | SELECT p.id, p.sku, p.name, p.price, ts_rank(p.search_vec, q), v_query FROM shop
  1883 |     5477 |    2.91 |  0.6 |        | INSERT INTO shop.orders (customer_id, checkout_id, total_amount) VALUES ($1, $2,
  1847 |     3675 |    1.99 |  0.4 |        | SELECT o.public_id, o.status, o.total_amount, o.placed_at, s.display_name FROM s
…
```

**313 transactions per second, 51 ms on average, and two statements take 96.6% of the database's time.** That's the typical shape of a first load test: not "everything is a bit slow", but one or two things are very slow and the rest waits for the CPU they use. With 16 clients on 12 cores, every CPU-heavy query slows down every other one. Fix the top two first.

Things that looked suspicious and turned out fine: "My orders" (2.6 ms) relies entirely on RLS (`orders_seller` OR `orders_customer`), and the planner combined two indexes with a `BitmapOr` (0.8 ms alone, section 5.3 and exercise Q2). Checkout's statements are each under 4 ms.

---

## 5. Slow spot 1: the seller's best sellers

### 5.1 Why

As `shopnest_web`, in the context of seller 6 (the biggest: the power law gave them 15,934 products):

```sql
BEGIN;
SELECT set_config('app.seller_id', '6', true);
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT p.name, sum(i.quantity) AS sold
FROM   shop.order_items i JOIN shop.products p ON p.id = i.product_id
WHERE  i.order_placed_at >= now() - interval '30 days'
GROUP  BY p.id, p.name ORDER BY sold DESC LIMIT 10;
COMMIT;
```

```
 Limit (actual time=486.186..486.190 rows=10.00 loops=1)
   Buffers: shared hit=351241
   ->  Sort …
         ->  GroupAggregate (actual time=0.244..285.985 rows=11635.00 loops=1)
               ->  Nested Loop (actual time=0.126..282.350 rows=24174.00 loops=1)
                     ->  Index Scan using products_pkey on products p (actual time=0.082..62.669 rows=15934.00 loops=1)
                           Filter: ((InitPlan 6).col1 AND ((((NULLIF(current_setting('app.seller_id'::text, true), ''::text))::bigint IS NULL)
                                    AND is_published AND (deleted_at IS NULL)) OR (seller_id = (NULLIF(current_setting('app.seller_id'::text, true), ''::text))::bigint)))
                           Rows Removed by Filter: 184088
                     ->  Index Scan using order_items_product_id_idx on order_items i (actual time=0.007..0.014 rows=1.52 loops=15934)
                           Index Cond: (product_id = p.id)
                           Filter: ((InitPlan 1).col1 AND (order_placed_at >= (now() - '30 days'::interval))
                                    AND ((seller_id = (NULLIF(…))::bigint) OR (ANY (order_id = (hashed SubPlan 5).col1))))
                           Rows Removed by Filter: 17
 Execution Time: 497.272 ms
```

Read the `Filter` lines. The query has no seller condition: it relies on RLS, as Lesson 13.2 allows. But `products` has **two** permissive policies for `shopnest_web`: `products_seller` (`seller_id = current_seller_id()`) and `products_storefront` (`current_seller_id() IS NULL AND is_published AND deleted_at IS NULL`). Permissive policies are **OR-ed**. A condition of the form `x OR y` can't be an index condition on `seller_id`. So PostgreSQL reads **all 200,022 products** in primary-key order, throws away 184,088, and probes `order_items` 15,934 times. On `order_items` it's the same: `order_items_seller` OR `order_items_customer`.

Lesson 13.2, section 10, measured RLS on a lab table with **one** policy, and the policy became an index condition. The real schema has a seller policy **and** a shopper policy on the same tables, for the same role. That's the difference between a lab and the full schema.

### 5.2 An index alone doesn't help

The obvious fix is an index for "a seller's recent items". With `order_items (seller_id, order_placed_at)` created, the same query takes **477 ms**, with the same plan: the index can't be used for a condition the query doesn't contain.

### 5.3 Say what you mean, then aggregate first

Lesson 13.2's rule: **keep the explicit tenant filter in hot queries; RLS is the safety net.** With `WHERE i.seller_id = shop.current_seller_id()` added, the planner gets an `AND`-ed condition it can use (Lesson 13.2, section 10.1: the function is inlined):

```
                           ->  Index Scan using order_items_seller_placed_at_idx on order_items i (actual time=0.076..14.218 rows=24174.00 loops=1)
                                 Index Cond: ((seller_id = (NULLIF(current_setting('app.seller_id'::text, true), ''::text))::bigint) AND (order_placed_at >= (now() - '30 days'::interval)))
                           ->  Index Scan using products_pkey on products p (actual time=0.002..0.002 rows=1.00 loops=24174)
 Execution Time: 80.309 ms
```

**80 ms.** It still looks up the product for each of 24,174 items, to show 10 names. Lesson 10.4's rewrite: **aggregate first, join last**:

```sql
WITH top AS (
    SELECT product_id, sum(quantity) AS sold
    FROM   shop.order_items
    WHERE  seller_id = shop.current_seller_id()
    AND    order_placed_at >= now() - interval '30 days'
    GROUP  BY product_id
    ORDER  BY sold DESC
    LIMIT  10)
SELECT p.name, top.sold
FROM   top JOIN shop.products p ON p.id = top.product_id
ORDER  BY top.sold DESC;
```

```
 Nested Loop (actual time=36.896..36.970 rows=10.00 loops=1)
   ->  Limit …
               ->  GroupAggregate (actual time=32.302..35.963 rows=11635.00 loops=1)
                     ->  Sort …
                           ->  Index Scan using order_items_seller_placed_at_idx on order_items (actual time=0.298..28.134 rows=24174.00 loops=1)
   ->  Index Scan using products_id_seller_key on products p (actual time=0.013..0.013 rows=1.00 loops=10)
 Execution Time: 37.122 ms
```

**10 product lookups instead of 24,174: 37 ms.** Most of what's left is reading 24,174 items from the table. An index with `INCLUDE (product_id, quantity)` should make it index-only (Lesson 9.4), but it didn't. The RLS filter still needs `order_id`, for the shopper policy's `order_id = ANY (…)`. With `order_id` included too:

```
                           ->  Index Only Scan using order_items_seller_placed_at_idx on order_items (actual time=0.263..6.723 rows=24174.00 loops=1)
                                 Heap Fetches: 0
 Execution Time: 15.596 ms
```

| Best sellers, the biggest seller | ms |
|---|---|
| Original query, no new index | 497 |
| Original query + index | 477 |
| Explicit seller filter + index | 80 |
| …and aggregate first | 37 |
| …and a covering index (`INCLUDE (product_id, quantity, order_id)`) | **15.6** |

**The price:** the covering index is 219 MB on a table whose heap is 302 MB. Every checkout writes one more index entry, on the hottest write table. Without `INCLUDE`, the index would be roughly half that size and the query 37 ms. ShopNest pays for the covering version: dashboards are 10% of the API's requests, sellers open them all day, and 37 ms for the biggest seller would grow with that seller. With a smaller budget, the plain index and 37 ms would be a perfectly good answer. **Decide with both numbers on the table.**

The same "name your tenant" rule applies to the dashboard's first query (`WHERE seller_id = shop.current_seller_id()` on `orders`). It averaged 2.3 ms because both of `orders`' policies are indexable, so the planner could combine `orders_seller_placed_at_idx` and `orders_customer_id_idx` with a `BitmapOr`. For the biggest seller, it was 49 ms. An explicit condition doesn't depend on every policy staying indexable (exercise Q2).

---

## 6. Slow spot 2: the category page

### 6.1 Why

```
 Limit (actual time=28.451..28.454 rows=24.00 loops=1)
   ->  Sort (actual time=28.450..28.451 rows=24.00 loops=1)
         Sort Key: p.price
         Sort Method: top-N heapsort  Memory: 27kB
         ->  Nested Loop (actual time=2.946..22.698 rows=35724.00 loops=1)
               ->  Seq Scan on categories c (actual time=0.010..0.013 rows=1.00 loops=1)
                     Filter: (slug = (InitPlan 1).col1)
               ->  Bitmap Heap Scan on products p (actual time=2.935..20.731 rows=35724.00 loops=1)
                     Recheck Cond: (c.id = category_id)
 Execution Time: 28.525 ms
```

**35,724 products read and sorted to show 24.** 28 ms alone, 80 ms under load (the CPU is shared with 15 other clients doing the same). Each category holds a fifth of the catalog, and the page sorts all of it by price.

The usual fix is an index in the order the page wants: `products (category_id, price) WHERE is_published AND deleted_at IS NULL`, partial because the storefront only shows live products (Lesson 9.2). With it: **22.8 ms**. Barely better: the plan uses it as a bitmap (to find the category's rows), then still sorts all 35,724.

The reason is the query's shape. The category comes from a **join** on `slug`. The planner can't read the index in `price` order **for a category it only learns while joining**. It has no constant to put in `Index Cond`.

### 6.2 Give the planner a constant

The API knows the category's id: it looked the slug up to render the page header. The view just doesn't expose it. Add `category_id` to `shop.published_catalog` (migration 033, section 8), and the query becomes:

```sql
SELECT id, sku, name, price FROM shop.published_catalog
WHERE  category_id = 3
ORDER  BY price LIMIT 24;
```

```
 Limit (actual time=0.781..0.872 rows=24.00 loops=1)
   Buffers: shared hit=27 read=4
   ->  Nested Loop (actual time=0.780..0.870 rows=24.00 loops=1)
         ->  Index Scan using products_category_price_live_idx on products p (actual time=0.685..0.769 rows=24.00 loops=1)
               Index Cond: (category_id = 3)
         ->  Materialize (actual time=0.004..0.004 rows=1.00 loops=24)
               ->  Seq Scan on categories c (actual time=0.094..0.094 rows=1.00 loops=1)
                     Filter: (id = 3)
 Execution Time: 0.890 ms
```

**28 ms → under 1 ms, 7,682 buffers → 31**, with a cold cache in this run. Under load, `pg_stat_statements` measured **0.10 ms** on average over 105,163 calls (section 9). An ordered index scan that stops after 24 rows (Lesson 2.5's `LIMIT`, Lesson 9.2's index order). The view's `WHERE p.is_published AND p.deleted_at IS NULL` matches the partial index's predicate, and the RLS filter is evaluated on 24 rows only.

The join to `categories` is still there, for `category_name` and `category_slug`. PostgreSQL removes unnecessary **left** joins, not inner ones. But it costs one lookup, remembered (`Materialize`) for all 24 rows. The plan changed shape because the condition moved from the joined table (`slug`) to the table being sorted (`category_id`): now the outer side of the loop can deliver rows already in price order, and `Limit` can stop it.

---

## 7. Slow spot 3: the nightly archive

pgbench measures the API. The jobs run at night and need their own test. As `shopnest_jobs`, Lesson 8.2's procedure on the oldest orders:

```sql
CALL shop.archive_old_orders('2025-01-15 00:00+00', 1000);
```

```
 p_archived_count
------------------
              756

Time: 53979.233 ms (00:53.979)
```

**71 ms per order.** The first half of 2025 holds 126,107 finished orders: about **2.5 hours** at this rate, for six months of data. One order's delete, rolled back:

```sql
BEGIN;
DELETE FROM shop.payments WHERE order_id = 9325;
EXPLAIN (ANALYZE, COSTS OFF, TIMING OFF) DELETE FROM shop.orders WHERE id = 9325;
ROLLBACK;
```

```
 Delete on orders (actual rows=0.00 loops=1)
   ->  Index Scan using orders_id_placed_at_key on orders (actual rows=1.00 loops=1)
 Trigger for constraint payments_order_id_fkey: calls=1
 Trigger for constraint email_jobs_order_id_fkey: calls=1
 Trigger for constraint order_items_order_seller_fkey: calls=1
 Trigger for constraint order_items_order_placed_at_fkey: calls=1
 Trigger orders_audit_trg: calls=1
 Execution Time: 77.323 ms
```

77 ms to delete one row. The `ON DELETE CASCADE` to `email_jobs` runs, in effect, `DELETE FROM shop.email_jobs WHERE order_id = $1`:

```
 Delete on email_jobs (actual time=64.870..64.871 rows=0.00 loops=1)
   ->  Seq Scan on email_jobs (actual time=0.321..64.865 rows=1.00 loops=1)
         Filter: (order_id = 9325)
         Rows Removed by Filter: 2001876
 Execution Time: 64.887 ms
```

**A sequential scan of 2 million email jobs, for every archived order.** The only index on `email_jobs.order_id` is migration 017's `email_jobs_one_confirmation_key (order_id) WHERE kind = 'order_confirmation'`. It's **partial**, and a foreign-key check looks rows up by key alone, without the index's `WHERE`. The planner can't prove that the rows to delete all have `kind = 'order_confirmation'`, because they don't have to.

**And Lesson 17.1's lint passed it.** Rule 2 accepted any index whose first column is the FK's first column. The fixed rule:

```sql
-- 2. Foreign keys need an index on their first column (Lesson 3.2). A partial index doesn't count:
--    the foreign-key check looks rows up by key alone, without the index's WHERE (Lesson 17.2)
INSERT INTO lint
SELECT '2 fk index', con.conrelid::regclass::text, con.conname
FROM   pg_constraint con
WHERE  con.contype = 'f'
AND    con.connamespace = 'shop'::regnamespace
AND    con.conname <> 'orders_status_fkey'          -- 6-row lookup table, statuses are never deleted
AND    NOT EXISTS (SELECT FROM pg_index i
                   WHERE  i.indrelid = con.conrelid AND i.indkey[0] = con.conkey[1] AND i.indpred IS NULL);
```

```
    rule    |   object   |           detail
------------+------------+--------------------------
 2 fk index | email_jobs | email_jobs_order_id_fkey
 2 fk index | products   | products_seller_id_fkey
```

It found a second one: `products.seller_id` is covered only by migration 020's partial unique index on live products. Sellers aren't deleted (they're suspended), but the seller back office lists "my products, including deleted ones". A load test checks the lint too.

The second half of each batch's cost is **picking** it:

```sql
EXPLAIN (ANALYZE, COSTS OFF)
SELECT id FROM shop.orders
WHERE  status IN ('delivered', 'cancelled', 'refunded') AND placed_at < '2025-07-01'
ORDER  BY placed_at, id LIMIT 1000 FOR UPDATE SKIP LOCKED;
```

```
 Limit (actual time=104.817..105.783 rows=1000.00 loops=1)
   ->  LockRows …
         ->  Sort (actual time=104.799..104.911 rows=1000.00 loops=1)
               Sort Key: placed_at, id
               ->  Bitmap Heap Scan on orders (actual time=34.064..82.993 rows=126863.00 loops=1)
                     Recheck Cond: (placed_at < '2025-07-01 00:00:00+00'::timestamp with time zone)
                     Filter: (status = ANY ('{delivered,cancelled,refunded}'::text[]))
                     ->  Bitmap Index Scan on orders_seller_placed_at_idx (actual time=30.533..30.533 rows=126863.00 loops=1)
                           Index Cond: (placed_at < '2025-07-01 00:00:00+00'::timestamp with time zone)
                           Index Searches: 1983
 Execution Time: 106.216 ms
```

`Index Searches: 1983` is PostgreSQL 18's **skip scan**: it used `orders_seller_placed_at_idx` without a `seller_id` condition by jumping through the index once per seller. Clever, but every batch still reads **all 126,863 candidates** and sorts them to take 1,000. 127 batches, each re-reading what's left. An index that delivers finished orders **already in `placed_at` order** lets each batch stop after 1,000 rows:

```sql
CREATE INDEX CONCURRENTLY orders_archivable_idx
    ON shop.orders (placed_at, id) WHERE status IN ('delivered', 'cancelled', 'refunded');
```

The `WHERE` is copied from the procedure character for character. A partial index is used only when the planner can prove the query's condition implies the index's, and an identical `IN` list is the simple case.

After migration 033, the whole first half of 2025:

```sql
CALL shop.archive_old_orders('2025-07-01 00:00+00', 1000);
```

```
NOTICE:  Archived batch of 1000 orders (total: 1000)
…
NOTICE:  Archived batch of 107 orders (total: 126107)
 p_archived_count
------------------
           126107

Time: 17603.724 ms (00:17.604)
```

**126,107 orders in 17.6 s: 0.14 ms per order instead of 71.** About 2.5 hours became 18 seconds.

The other nightly jobs were fine, and measuring them was the point:

| Job | Time |
|---|---|
| `REFRESH MATERIALIZED VIEW CONCURRENTLY shop.daily_sales_mv` (2 M orders) | 0.52 s |
| `REFRESH MATERIALIZED VIEW CONCURRENTLY shop.search_words` (200,022 products) | 0.53 s |

Half a second each. Nothing to fix. Not every query that *looks* heavy is slow.

---

## 8. Migration 033

```sql
-- migrations/033_load_test_indexes.sql
-- migrate:no-transaction   (CREATE INDEX CONCURRENTLY: live tables, Lesson 12.4)
-- What the 10-million-row load test found (Lesson 17.2). Each index is dropped first if it exists,
-- so a run that failed halfway (an INVALID index, Lesson 9.5) can simply be run again.
SET lock_timeout = '3s';

-- 1. Seller dashboard, best sellers (section 5): the seller's recent items, and everything the
--    query and the RLS filter read, so it's an index-only scan.
DROP INDEX CONCURRENTLY IF EXISTS shop.order_items_seller_placed_at_idx;
CREATE INDEX CONCURRENTLY order_items_seller_placed_at_idx
    ON shop.order_items (seller_id, order_placed_at) INCLUDE (product_id, quantity, order_id);

-- 2. Category pages (section 6): the published catalog of one category, already in price order.
DROP INDEX CONCURRENTLY IF EXISTS shop.products_category_price_live_idx;
CREATE INDEX CONCURRENTLY products_category_price_live_idx
    ON shop.products (category_id, price) WHERE is_published AND deleted_at IS NULL;

-- 3. Foreign keys that only had a PARTIAL index (section 7): a key lookup can't use those.
DROP INDEX CONCURRENTLY IF EXISTS shop.email_jobs_order_id_idx;
CREATE INDEX CONCURRENTLY email_jobs_order_id_idx ON shop.email_jobs (order_id);
DROP INDEX CONCURRENTLY IF EXISTS shop.products_seller_id_idx;
CREATE INDEX CONCURRENTLY products_seller_id_idx ON shop.products (seller_id);

-- 4. The nightly archive (section 7): finished orders, oldest first, so each batch stops after p_batch_size rows.
--    The WHERE matches archive_old_orders' exactly, or the planner can't use the index.
DROP INDEX CONCURRENTLY IF EXISTS shop.orders_archivable_idx;
CREATE INDEX CONCURRENTLY orders_archivable_idx
    ON shop.orders (placed_at, id) WHERE status IN ('delivered', 'cancelled', 'refunded');

-- 5. The category page filters by id, not by slug: add category_id to the storefront view.
--    CREATE OR REPLACE VIEW may only add columns at the end.
CREATE OR REPLACE VIEW shop.published_catalog
WITH (security_invoker = true) AS
SELECT p.id,
       p.sku,
       p.name,
       c.name AS category_name,
       c.slug AS category_slug,
       p.price,
       p.stock,
       p.category_id
FROM   shop.products p
JOIN   shop.categories c ON c.id = p.category_id
WHERE  p.is_published
AND    p.deleted_at IS NULL;
```

- **`no-transaction`** because of `CONCURRENTLY` (Lesson 17.1's runner). **Re-runnable** because each `CREATE` is preceded by `DROP … IF EXISTS`: if the server restarts halfway, `ops/migrate.sh` runs the whole file again, and a leftover `INVALID` index is replaced (Lesson 12.4's 021b pattern).
- **`lock_timeout`**: `CREATE INDEX CONCURRENTLY` still needs a brief lock at the start and end. It should give up rather than queue behind a long transaction and block everyone queued behind it (Lesson 11.3).
- **The view stays compatible.** `CREATE OR REPLACE VIEW` can only add columns **at the end**; reordering would need `DROP VIEW`, which would drop its grants too (Lesson 13.1).

```bash
podman exec lab172 bash -c 'cd /shopnest && time ops/migrate.sh'
```

```
→ 033_load_test_indexes.sql
real    0m3.293s
```

**3.3 seconds on 12.9 million rows.** Index sizes:

```
            index_name            |  size   | idx_scan
----------------------------------+---------+----------
 order_items_seller_placed_at_idx | 219 MB  |    26246
 orders_archivable_idx            | 58 MB   |      129
 email_jobs_order_id_idx          | 45 MB   |   126107
 products_category_price_live_idx | 5544 kB |   105163
 products_seller_id_idx           | 1480 kB |        0
```

329 MB of new indexes (9% of the database). `email_jobs_order_id_idx` was used exactly once per archived order: 126,107.

**And the API's two queries change.** An index doesn't fix a query that can't use it. `browse.sql` now filters `WHERE category_id = :cat`, and `seller_dashboard.sql` names its seller and aggregates first:

```sql
-- Seller dashboard (Lesson 12.2): last 30 days, and best sellers.
-- The queries name their seller (Lesson 13.2, 10.2): RLS is the safety net, not the filter.
\set s random(6, 2005)
BEGIN;
SELECT set_config('app.seller_id', ':s', true);
SELECT (placed_at AT TIME ZONE 'Asia/Dhaka')::date AS day, count(*) AS orders, sum(total_amount) AS revenue
FROM   shop.orders
WHERE  seller_id = shop.current_seller_id()
AND    placed_at >= now() - interval '30 days' AND status NOT IN ('cancelled', 'refunded')
GROUP  BY 1 ORDER BY 1;
WITH top AS (
    SELECT product_id, sum(quantity) AS sold
    FROM   shop.order_items
    WHERE  seller_id = shop.current_seller_id()
    AND    order_placed_at >= now() - interval '30 days'
    GROUP  BY product_id
    ORDER  BY sold DESC
    LIMIT  10)
SELECT p.name, top.sold
FROM   top JOIN shop.products p ON p.id = top.product_id
ORDER  BY top.sold DESC;
END;
```

`shop.current_seller_id()` in the query, not a parameter. It reads the same setting the policy reads, so the filter and the policy can never disagree. If the API forgot `set_config`, the query returns nothing instead of everything.

---

## 9. After

```bash
podman exec lab172 bash -c 'cd /shopnest && ops/loadtest/run.sh after-033 60'
```

```
number of transactions actually processed: 261993
number of failed transactions: 0 (0.000%)
latency average = 3.665 ms
tps = 4365.234609 (without initial connection time)
```

| | Baseline | After 033 |
|---|---|---|
| Transactions per second | 313 | **4,365** (14×) |
| Average latency | 51.2 ms | **3.7 ms** |
| Category page | 80.1 ms | **0.50 ms** |
| Seller dashboard, best sellers | 150.0 ms | **1.30 ms** |
| Seller dashboard, last 30 days | 2.3 ms | 0.87 ms |
| Search | 4.1 ms | 4.8 ms |
| Checkout (whole script) | 20.8 ms | 20.5 ms |

Two slow statements were eating the CPU that everything else needed. With them fixed, the server does **14 times** the work with the same hardware. Most statements also got faster without being touched: "my orders" from 2.6 to 0.6 ms, the product page from 0.9 to 0.35 ms. They had been waiting for CPU.

```
 calls  | total_ms | mean_ms | pct  | nested |                                      query
--------+----------+---------+------+--------+----------------------------------------------------------------------------------
  39312 |   178900 |    4.55 | 60.7 |        | SELECT id, name, price FROM shop.search_catalog( CASE $1 WHEN $2 THEN $3 WHEN $4
  49142 |   166239 |    3.38 | 56.4 | ↳      | SELECT p.id, p.sku, p.name, p.price, ts_rank(p.search_vec, q), v_query FROM shop
  39225 |    22575 |    0.58 |  7.7 |        | SELECT * FROM shop.calculate_cart_total(ARRAY[$1 /*, ... */]::bigint[], ARRAY[$2
  25997 |    20619 |    0.79 |  7.0 |        | INSERT INTO shop.orders (customer_id, checkout_id, total_amount) VALUES ($1, $2,
  25997 |    14975 |    0.58 |  5.1 |        | SELECT outcome FROM shop.process_payment_result($1, $2, $3, $4)
…
 105163 |    10125 |    0.10 |  3.4 |        | SELECT id, sku, name, price FROM shop.published_catalog WHERE category_id = $1 O
…
  26246 |     7614 |    0.29 |  2.6 |        | WITH top AS ( SELECT product_id, sum(quantity) AS sold FROM shop.order_items WHE
```

### 9.1 When to stop

There's always a new top line. Search is now 60.7% of the time. Is it the next thing to fix?

```
 Limit (actual time=1.944..1.946 rows=20.00 loops=1)
   ->  Sort (actual time=1.943..1.944 rows=20.00 loops=1)
         Sort Key: (ts_rank(p.search_vec, '''ceram'' & ''mug'''::tsquery)) DESC, p.id
         ->  Bitmap Heap Scan on products p (actual time=0.652..1.859 rows=357.00 loops=1)
               Recheck Cond: (search_vec @@ '''ceram'' & ''mug'''::tsquery)
               Filter: (is_published AND (deleted_at IS NULL))
               Rows Removed by Filter: 61
               ->  Bitmap Index Scan on products_search_vec_gin_idx (actual time=0.605..0.605 rows=434.00 loops=1)
 Execution Time: 1.978 ms
```

No. The GIN index finds the 434 products that contain both words, and `ts_rank` scores the 357 visible ones: **2 ms**, which is the work the question requires. A search that matches more products costs more, and there's no index that makes ranking free. The next steps are outside SQL: cache popular queries in the API, or send search to the search engine that Lesson 14.4's CDC already feeds. Neither is needed at 4.8 ms.

**Stop when the remaining time is spent on necessary work with a correct plan.** A top list always has a top line; it isn't automatically a problem.

The other remaining cost is **`END` in checkout: 10.2 ms**, the commit. That's the WAL flush (Lesson 11.7), and indexes can't change it. It matters most in one situation.

---

## 10. The flash sale

### 10.1 Everyone buys the same product

The mix spreads purchases over 200,000 products. During a sale, thousands of customers buy **one**. The same checkout script, once with random products and once with product 100,000 for everyone (`checkout_hot.sql`, with stock set to a million):

```bash
podman exec lab172 bash -c 'cd /shopnest/ops/loadtest/workload && pgbench -n -U shopnest_web -d shopnest_dev -c 16 -j 4 -T 30 -f checkout.sql'
podman exec lab172 bash -c 'cd /shopnest/ops/loadtest/workload && pgbench -n -U shopnest_web -d shopnest_dev -c 16 -j 4 -T 30 -f checkout_hot.sql'
```

| Checkout, 16 clients | per second | latency |
|---|---|---|
| Random products | 1,056 | 15.2 ms |
| **One product for everyone** | **193** | **82.9 ms** |

What the 16 sessions were doing, sampled once a second during the hot run:

```sql
SELECT coalesce(wait_event_type, 'CPU') || ':' || coalesce(wait_event, '-'), count(*)
FROM   pg_stat_activity
WHERE  usename = 'shopnest_web' AND state = 'active'
GROUP  BY 1 ORDER BY 2 DESC;
```

Three of the samples, side by side:

```
Lock:transactionid|10        Lock:tuple|13        Lock:tuple|11
Lock:tuple|4                 IO:WalSync|1         Lock:transactionid|3
CPU:-|1                      Lock:transactionid|1 IO:WalSync|1
IO:WalSync|1                 LWLock:WALWrite|1    LWLock:WALWrite|1
```

**14 of the 16 sessions waiting for a row lock** in every sample, and one flushing WAL. The product's row is locked by `UPDATE … SET stock = stock - 1` until the transaction **commits** (Lesson 11.3). The others queue for it (`Lock:tuple`, then `Lock:transactionid` for the holder's transaction to end).

### 10.2 Shorter transaction? Barely

The usual advice for a hot row: take its lock as late as possible. `checkout_hot_late.sql` inserts the order, items and email job first, and updates the stock last, just before `END`:

| | per second |
|---|---|
| Stock first | 193 |
| Stock last | 202 |

5% better. The lock is now held from the `UPDATE` to the end of `COMMIT`, and the commit is most of that: writing and **flushing** the WAL. Two experiments to prove it, both measured with the stock-last script:

| Hot product, 16 clients | per second | latency |
|---|---|---|
| Stock last | 202 | 79.0 ms |
| Stock last + `SET LOCAL synchronous_commit = off` (diagnosis only) | 790 | 20.2 ms |
| Stock last, **stock split into 8 rows** | **785** | 20.4 ms |

- **`synchronous_commit = off`** doesn't wait for the flush, and throughput quadruples. That proves the commit flush is the limit. It isn't a fix for checkout: an acknowledged order could be lost in a crash (Lesson 11.7). Money needs durable commits.
- **Eight rows instead of one.** A table `stock_buckets (product_id, bucket, stock)` with the stock split into 8 buckets, and each checkout takes one at random (`WHERE product_id = :pid AND bucket = :b AND stock >= 1`). Eight locks, eight queues, and the same durable commits: **785 per second, four times the single row.**

A single row can change at most about once per commit flush, and no SQL rewrite gets past that. To sell faster, sell from more rows. Bucketed stock is a real design (exercise Q4), with its own costs: "in stock" becomes `sum(stock)`, a bucket can run dry while others have stock (so retry another bucket), and every place that touches `products.stock` must change. ShopNest doesn't need it until a sale is expected to pass a few hundred orders a second for one product. Now that number is **measured**, and the design is ready for when it's needed.

---

## 11. The indexes nobody used

After all the runs, the indexes with `idx_scan = 0`:

```sql
SELECT s.relname AS table_name, s.indexrelname AS index_name, s.idx_scan,
       pg_size_pretty(pg_relation_size(s.indexrelid)) AS size,
       i.indisunique OR i.indisprimary AS enforces_constraint
FROM   pg_stat_user_indexes s JOIN pg_index i ON i.indexrelid = s.indexrelid
WHERE  s.schemaname = 'shop' AND s.idx_scan = 0 AND s.relname NOT LIKE 'audit_log_2%'
ORDER  BY pg_relation_size(s.indexrelid) DESC;
```

```
     table_name     |           index_name            | idx_scan |    size    | enforces_constraint
--------------------+---------------------------------+----------+------------+---------------------
 payments           | payments_provider_ref_uidx      |        0 | 101 MB     | t
 orders             | orders_public_id_key            |        0 | 84 MB      | t
 orders             | orders_id_seller_key            |        0 | 67 MB      | t
 email_jobs         | email_jobs_pkey                 |        0 | 45 MB      | t
 payments           | payments_pkey                   |        0 | 43 MB      | t
 customers          | customers_email_lower_key       |        0 | 34 MB      | t
 customers          | customers_public_id_key         |        0 | 19 MB      | t
 products           | products_name_trgm_idx          |        0 | 15 MB      | f
 …
 products           | products_attributes_gin_idx     |        0 | 4312 kB    | f
 email_jobs         | email_jobs_pending_idx          |        0 | 3800 kB    | f
 …
 product_embeddings | product_embeddings_hnsw         |        0 | 16 kB      | f
(25 rows)
```

Lesson 9.5 says to drop unused indexes. Not one of these:

- **The seven largest enforce constraints**: the payment webhook's idempotency (`provider_ref`, Lesson 8.4), unique emails and public ids, primary keys, and `orders_id_seller_key`, the target of `order_items`' tenant-safe foreign key (Lesson 12.2). Checking uniqueness on insert doesn't count as a scan. Dropping them would remove the rule, not just the index.
- **The rest serve features the workload doesn't exercise**: the seller back office's `ILIKE` search (`name_trgm`), attribute filters (`attributes_gin`), the email workers' queue (`pending_idx`), "similar products" (`hnsw`).

`idx_scan = 0` means "unused **by this workload**". The real evidence is production's `pg_stat_user_indexes` over weeks, including month-end reports and nightly jobs (Lesson 9.5). A load test that drops indexes based on its own mix optimizes for the test.

---

## 12. Running it again

```bash
podman rm -f -v lab172      # and start again from section 2, with 033 in migrations/
```

A fresh rebuild with 033 takes **2.5 s**, then lint and smoke test pass. The generated data, the workload and `top.sql` are in Git, so the next load test, after migration 040 or before Black Friday, is the same commands and compares against these numbers. Keep a short results file next to the scripts (date, commit, tps, top 5 statements). Without a history, "is it slower than last time?" has no answer.

One warning: **don't run `ops/checks/smoke_test.sql` on the load-test database.** Its header says "run it on a fresh build". I ran it anyway after section 9: its archive step, `CALL shop.archive_old_orders('2026-12-03', 2)`, was written for 14 seeded orders. On 2 million it started archiving nearly all of them, two at a time, and I had to cancel it with `pg_cancel_backend`. Every script has an assumption about the data it runs on. Write it in the header, and believe the header.

---

## 13. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Uniform test data | Everything fast; the biggest seller's dashboard takes 500 ms in production | Power laws for sellers and customers; test the biggest tenant, not the average |
| Loading test data with triggers disabled, or with `COPY` into a copy of the schema | The test measures a different database; the load's own costs stay unknown | Load through the real schema as the owner; `EXPLAIN ANALYZE INSERT` shows each trigger's cost |
| `random()` in an uncorrelated subquery or a join condition | Every row gets the same value, or a nested loop over all pairs | `random()` in the select list of a subquery, join on the result |
| Benchmarking as a superuser or the owner | RLS is skipped; the slow plans never appear | pgbench as `shopnest_web`, with `set_config` in each transaction |
| Relying on RLS as the filter in hot queries | Two permissive policies are OR-ed; no index condition; 497 ms | Name the tenant in the query (`seller_id = shop.current_seller_id()`); RLS stays the safety net |
| Adding an index for a query that can't use it | 497 → 477 ms; the index only costs writes | Read the plan: does the query give the planner the column as a constant or equality? |
| Joining before aggregating | 24,174 product lookups to show 10 names | Aggregate in a CTE with `LIMIT`, join last (Lesson 10.4) |
| A partial index as the only index on a foreign-key column | Cascading deletes scan the child table: 65 ms per parent row | A full index on the FK column; lint rule 2 with `indpred IS NULL` |
| Batch jobs that re-read all candidates per batch | 106 ms per batch to pick 1,000 rows | An index in the batch's order, with the job's `WHERE` as its predicate |
| Optimizing until the top list is empty | Days spent on a 2 ms query with a correct plan | Stop when the remaining time is necessary work |
| Treating a hot row as an SQL problem | Reordering statements: 193 → 202/s | Measure the waits; one row ≈ one commit flush at a time; spread the row (buckets) |
| `synchronous_commit = off` for checkout | Fast, until a crash loses acknowledged orders | Use it only to diagnose; durable commits for money |
| Dropping indexes with `idx_scan = 0` after a load test | Duplicate payments, a broken FK, a dead back-office feature | Check constraints and features; decide from production statistics |
| Running fresh-build checks on a big database | A smoke test starts a real archive job | Each script states its assumptions in its header |
| No record of past runs | "Is it slower?" has no answer | Results file in Git: date, commit, tps, top statements |

---

## 14. Exercises

**Q1.** The load test used `\set c random(10, 500009)` for customers, but the data gave a few customers many orders (`power(random(), 1.6)`). Change `my_orders.sql` so that the busiest customers are requested more often, using pgbench's built-in distributions. Which customer would you also test on purpose, and why?

**Q2.** "My orders" was fast (2.6 ms) even though it relies only on RLS. Explain from the policies why the planner could use indexes there but not for the best sellers. What would make "My orders" slow?

**Q3.** A seller with a 12-year history (an import of 400,000 old orders) joins ShopNest. Using section 3.3's measurements, estimate how long the import takes through the normal tables, where the time goes, and what you'd change in the import (not in the schema).

**Q4.** Design bucketed stock for flash sales: the table, how checkout takes one unit, how the product page shows "in stock", and how a seller sets the stock. What happens when the chosen bucket is empty but others aren't?

**Q5.** A teammate proposes removing `products_storefront` from `shopnest_web` and creating a second role, `shopnest_store`, for the storefront only, so that each role has exactly one permissive policy per table. What would it improve, what would it cost, and what's the alternative this lesson used?

**Q6.** `email_jobs` keeps every sent email forever: 2 million rows after two years, and a sequential scan of it cost 65 ms. Propose a retention design, and check what Lesson 17.1's schema and today's migration 033 require of it.

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** pgbench has `random_exponential(lb, ub, parameter)` and `random_zipfian(lb, ub, parameter)`. Zipfian matches "a few customers order a lot":

```
\set c random_zipfian(10, 500009, 1.07)
```

(pgbench accepts a parameter between 1.001 and 1000; `0.5` fails with `zipfian parameter must be in range [1.001, 1000]`.) Test the **single busiest customer** on purpose too: `SELECT customer_id, count(*) FROM shop.orders GROUP BY 1 ORDER BY 2 DESC LIMIT 1`. "My orders" shows 20 rows, but the plan has to find that customer's orders and sort them by date. With thousands of orders, the `BitmapOr` + sort that was fine for an average customer can become a large sort. A dedicated test catches it before that customer, probably also your best one, notices.

**A2.** For `orders`, the two permissive policies are `orders_seller` (`seller_id = current_seller_id()`) and `orders_customer` (`customer_id = current_customer_id()`). Both are **equality on an indexed column**: `orders_seller_placed_at_idx` starts with `seller_id`, and `orders_customer_id_idx` exists. An OR of two indexable conditions becomes a `BitmapOr` of two index scans. With no seller context, one side is `seller_id = NULL`, which finds nothing instantly. For `products`, the storefront policy is `current_seller_id() IS NULL AND is_published AND deleted_at IS NULL`, which has no indexable column. One side of the OR can't use an index, so neither can the whole OR. `order_items`' customer policy is `order_id = ANY (subquery)`, also not a simple index condition. "My orders" would become slow for a customer with many orders (the sort, A1), or if someone adds a third permissive policy to `orders` with a non-indexable condition, for example a support role's `USING (true)` given to `shopnest_web` by mistake. Then the whole OR is unindexable.

**A3.** Section 3.3: about 58 µs per order (116 s / 2 M) plus 25 µs per item (92 s / 3.6 M). 400,000 orders with about 1.8 items each: 23 s + 18 s ≈ **41 s** of inserts, plus payments and email jobs, so about a minute: no reason to change the schema. Where it goes: 41% audit trigger, 33% foreign keys (section 3.3's table). What to change in the import:

- **Batches** of 10,000 orders per transaction (Lesson 12.4), off-peak, with `lock_timeout`, so that it never holds locks for a minute in the middle of the day.
- **Decide about the audit trail explicitly.** 400,000 audit rows of `INSERT`s, at about 575 bytes each (1,265 MB / 2.2 M), add about 230 MB. If the business agrees that "imported on 2026-12-20 by job X" is enough history for imported orders, the import can run with `SET LOCAL app.user_id = 'import-2026-12-20'` (Lesson 8.3) and keep the trigger, so the rows are at least labelled. Don't disable the trigger silently.
- **Don't create email jobs** for imported orders: those customers were never sent a confirmation by ShopNest, and must not get 400,000 emails now.
- **Run `ANALYZE`** on the touched tables afterwards. The seller's statistics just changed by an order of magnitude (Lesson 10.3).

**A4.**

```sql
CREATE TABLE shop.stock_buckets (
    product_id bigint NOT NULL,
    seller_id  bigint NOT NULL,
    bucket     smallint NOT NULL CHECK (bucket BETWEEN 1 AND 16),
    stock      integer  NOT NULL CHECK (stock >= 0),
    PRIMARY KEY (product_id, bucket),
    FOREIGN KEY (product_id, seller_id) REFERENCES shop.products (id, seller_id) ON DELETE CASCADE
);
```

Checkout takes one unit from a random bucket, and **falls back** to any bucket with stock if that one is empty:

```sql
UPDATE shop.stock_buckets SET stock = stock - $2
WHERE  product_id = $1 AND bucket = $3 AND stock >= $2;           -- $3 = random 1..8
-- 0 rows: try the bucket with the most stock, skipping locked ones
UPDATE shop.stock_buckets SET stock = stock - $2
WHERE  (product_id, bucket) = (SELECT product_id, bucket FROM shop.stock_buckets
                               WHERE product_id = $1 AND stock >= $2
                               ORDER BY stock DESC LIMIT 1 FOR UPDATE SKIP LOCKED);
```

(`SKIP LOCKED`, Lesson 11.3: don't queue behind the hot buckets. If both find nothing, it's sold out, or every bucket with stock is locked at this instant; retry once before saying "sold out".) The product page shows `sum(stock)` over the buckets. With 8 rows per product that's cheap, and it only needs to be approximately right ("in stock" / "only a few left"). The seller sets the total; the API spreads it evenly over the buckets in one transaction. Use buckets only for products that need them (a flag on the product, set before the sale), so that everything else keeps the simple `products.stock`, and both code paths are tested. RLS: the same seller policy as `products`, and lint rule 1 will remind you.

**A5.** It would improve plans: with one permissive policy per table and role, `seller_id = current_seller_id()` becomes an index condition, as in Lesson 13.2's lab, and queries that forget the filter get fast too. It would cost a second connection pool and pgbouncer configuration (Lesson 15.2), a second role in every grant and policy migration (31 policies to review), and an API that picks the right pool for every request. A mistake there means a seller's request running in the store pool, where `products_seller` doesn't exist. The alternative this lesson used: keep one role, and make the hot queries **name their tenant** explicitly. That fixed the measured problem with two small query changes and no new moving parts. The role split is worth revisiting if many queries turn out to have the problem. The load test is how you'd find out.

**A6.** Delete sent jobs after, say, 90 days, in batches (Lesson 8.2's pattern), or partition `email_jobs` by month (Lesson 12.1) and drop old partitions. Partitioning is the cleaner fit for an append-mostly queue, but constraints get in the way:

- Migration 017's `email_jobs_one_confirmation_key (order_id) WHERE kind = 'order_confirmation'` is a unique index, and on a partitioned table **every unique index must include the partition key** (Lesson 12.1). "One confirmation per order, ever" can't be enforced across partitions. Partition by order date and include it, or accept "one per order per month", or enforce it in the API.
- Migration 033's `email_jobs_order_id_idx` is fine on a partitioned table (it becomes a partitioned index).
- The foreign key to `orders` with `ON DELETE CASCADE` still needs that index in every partition, and archiving an order (section 7) still has to find its jobs. With retention at 90 days and orders archived after 6 months, sent jobs are usually already gone when the order is archived.
- The email worker's `email_jobs_pending_idx` (partial, `WHERE status = 'pending'`) stays tiny either way.

The simplest version that fits today's schema: a nightly `DELETE … WHERE status = 'sent' AND sent_at < now() - interval '90 days'` in batches of 10,000, as `shopnest_jobs`. That needs a `DELETE` grant (and a policy if `email_jobs` ever gets RLS), and an index on `sent_at`, partial `WHERE status = 'sent'`, so that each batch stops early: section 7's lesson again.

</details>

---

## Summary

- **Generate** realistic data through the real schema: sizes, **skew** (power laws), time, determinism (`setseed`). 12.9 million rows, 3.6 GB, 6 minutes. `audit_log` became the largest table (1,265 MB).
- **`EXPLAIN ANALYZE` on an `INSERT`** shows every trigger's cost: for 2 M orders, 48 s audit trigger, 38 s foreign keys, 29 s for the rows themselves. Cheap per row, decisive in bulk.
- **pgbench scripts** as `shopnest_web`, with the RLS context and the API's mix, plus **`pg_stat_statements`**: baseline **313 tps, 51 ms**, and two statements using **96.6%** of the time.
- **Two permissive policies are OR-ed**, and an OR with an unindexable side can't use any index: best sellers read all 200,022 products (**497 ms**). An index alone: 477 ms. **Naming the tenant in the query**, aggregating first and a covering index: **15.6 ms**, for a 219 MB index whose cost was weighed.
- **A join hid the constant** the category page needed: 35,724 rows sorted to show 24 (28 ms). Adding `category_id` to the view and a partial `(category_id, price)` index: an ordered scan that stops at 24 rows, **0.10 ms** on average under load.
- **A partial index doesn't serve a foreign key.** The archive's cascade scanned 2 M email jobs per order: 71 ms per order, about 2.5 hours per half year. Lint rule 2 missed it and is fixed (`indpred IS NULL`). With a full FK index and a batch-order index: **126,107 orders in 17.6 s**.
- **Migration 033** (5 indexes, a view column) took 3.3 s on the full data with `CONCURRENTLY`. Result: **4,365 tps (14×), 3.7 ms**.
- **Stop** when the top line is necessary work with a correct plan (search: 2 ms). **Don't drop** `idx_scan = 0` indexes from a load test: the biggest enforce constraints.
- **A hot row** sells about once per commit flush: **193/s** for one product, 202/s with the stock taken last. Asynchronous commit (diagnosis only) gave 790/s, and **8 stock buckets 785/s** with durable commits.

**Next:** [Lesson 17.3: Interview Questions](3_interview_questions.md). Seventeen chapters, one marketplace. The last lesson turns them into the questions PostgreSQL interviews actually ask, from "what's MVCC?" to "this dashboard takes 500 ms, walk me through it", each answered with what ShopNest showed.
