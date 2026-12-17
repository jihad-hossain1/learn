# Lesson 12.2: Multi-Tenancy Patterns

> **Level:** Advanced · **Time:** about 75 minutes · **Needs:** Lessons 1.4 (databases, schemas, `search_path`), 3.2 (foreign keys), 7.2 (`ON CONFLICT`), 8.3 (`SET LOCAL app.user_id`), 9.2 (composite indexes), 10.3 (statistics), 12.1 (partitioning)

## What you'll learn

1. The three ways to give many customers ("tenants") their own data in PostgreSQL: **database per tenant**, **schema per tenant**, and **shared tables** with a tenant column
2. What each one really costs, measured: disk, catalog size, per-connection memory, migrations and cross-tenant reports
3. Shared tables done properly: a `seller_id` on every tenant-owned table, **uniqueness per tenant**, and **tenant-safe composite foreign keys** that make cross-tenant mix-ups impossible
4. Passing the **tenant context** with `SET LOCAL app.seller_id`
5. Indexes that lead with the tenant column, and the **"one huge tenant"** problem with plans and statistics
6. **Migration 019:** ShopNest becomes a marketplace with sellers

> 🔄 This lesson adds **migration 019** (`shop.sellers`, plus `seller_id` on `products`, `orders` and `order_items`, section 5) and **seed 007** (two marketplace sellers). After the migration, the seeds need a tenant context: add `SET app.seller_id = '1';` near the top of `seeds/001_seed_core.sql`, `seeds/002_seed_orders.sql` and `seeds/003_seed_items_tags.sql` (section 5.3). Don't add `shop.sellers` to the `TRUNCATE` line: seller 1 is created by the migration and must survive a reset.
>
> ⚠️ Timings, sizes and memory figures are from PostgreSQL 18 in Docker. Yours will differ, but the ratios won't.

---

## 1. The ShopNest problem

ShopNest is opening up to **independent sellers**: potters in Dhaka, weavers in Rajshahi, and eventually thousands more. Each seller manages their own products and sees their own orders. Requirements from the product team:

- A seller must **never** see another seller's products, orders or customers' order details.
- ShopNest's own staff need reports **across all sellers** ("top sellers this month").
- Two large sellers have asked whether they can have **"their own database"**.
- The engineering team has one database, one schema (`shop`) and no idea how to change it without rewriting everything.

The general name for this is **multi-tenancy**: one application serving many **tenants** (here: sellers), each with data that must stay separate. There are three standard designs.

---

## 2. Three patterns

```
1. Database per tenant         2. Schema per tenant              3. Shared tables
┌───────────┐ ┌───────────┐    ┌────────── shopnest ─────────┐   ┌──────── shopnest ───────────┐
│ seller_1  │ │ seller_2  │    │ seller_1.products            │   │ shop.products               │
│ products  │ │ products  │    │ seller_1.orders              │   │  (seller_id, id, sku, …)    │
│ orders    │ │ orders    │    │ seller_2.products            │   │ shop.orders                 │
│ …         │ │ …         │    │ seller_2.orders   …          │   │  (seller_id, id, …)         │
└───────────┘ └───────────┘    └──────────────────────────────┘   └─────────────────────────────┘
 isolation: strongest           isolation: medium                  isolation: up to you (and RLS)
```

| | Database per tenant | Schema per tenant | Shared tables |
|---|---|---|---|
| Separation | Separate databases | Same tables repeated in a schema per tenant; `search_path` picks one | One set of tables; every row has `seller_id` |
| Cross-tenant query | **Impossible** in SQL | `UNION ALL` over N schemas | Plain `GROUP BY seller_id` |
| Migrations | Run N times, in N databases | Run N times, in N schemas | Run **once** |
| Connections / pooling | A pool **per database** | One pool, but per-connection caches grow with N | One pool |
| Comfortable tenant count | Tens | Tens to a few hundred | Thousands to millions |
| Leak risk | Very low | Low (wrong `search_path`) | **A missing `WHERE seller_id = …`**, unless the database enforces it (Lesson 13.2) |

Let's measure the first two before choosing.

---

## 3. Database per tenant

Each seller gets `CREATE DATABASE tenant_N`. Twenty empty tenant databases:

```sql
SELECT count(*),
       pg_size_pretty(min(pg_database_size(datname))) AS one_db,
       pg_size_pretty(sum(pg_database_size(datname))) AS total
FROM   pg_database
WHERE  datname ~ '^tenant_[0-9]+$';
```

```
 count | one_db  | total
-------+---------+--------
    20 | 7673 kB | 150 MB
```

- Each empty database costs about **7.5 MB** (its own copy of the system catalogs) and about **90 ms** to create (20 took 1.8 s).
- A connection belongs to **one** database. Cross-tenant reports can't be written in SQL:

```sql
-- connected to tenant_1
SELECT count(*) FROM tenant_2.public.orders;
```

```
ERROR:  cross-database references are not implemented: "tenant_2.public.orders"
```

  You'd export every tenant's data to a separate warehouse instead.
- Connection pools are per database. With 500 tenants and a pool of 5 connections each, that's 2,500 connections, against a default `max_connections` of **100** (Lesson 15.2 covers pooling).
- Every migration, every extension upgrade and every index rebuild happens **N times**.

What you get in return: the strongest isolation inside one server, easy per-tenant backup/restore (`pg_dump tenant_7`), per-tenant settings, and the ability to move a tenant to its own server.

**Good for:** a few dozen big tenants, B2B contracts that demand separation, data-residency rules ("EU customers' data stays in the EU server").

---

## 4. Schema per tenant

One database. Each seller gets a schema with the same tables, and the app sets `search_path` to the right one per request:

```sql
SET search_path = seller_s42;
SELECT * FROM orders;          -- seller_s42.orders
```

### 4.1 What 1,000 tenants cost

A small 6-table schema (products, orders, order_items, payments, reviews, settings, with their keys and one extra index), created for 1,000 tenants by a procedure:

```sql
CREATE OR REPLACE PROCEDURE create_tenant(p_slug text)
LANGUAGE plpgsql AS $$
BEGIN
    EXECUTE format('CREATE SCHEMA %I', 'seller_' || p_slug);
    EXECUTE format('SET LOCAL search_path = %I', 'seller_' || p_slug);
    CREATE TABLE products (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, sku text NOT NULL UNIQUE, …);
    CREATE TABLE orders   (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, …);
    CREATE INDEX ON orders (placed_at);
    -- … order_items, payments, reviews, settings …
END $$;

DO $$ BEGIN
    FOR i IN 1..1000 LOOP CALL create_tenant('s' || i); COMMIT; END LOOP;
END $$;
-- Time: 13877.618 ms (00:13.878)
```

| | Empty database | 1,000 tenant schemas (no data yet) |
|---|---|---|
| Rows in `pg_class` (tables, indexes, sequences…) | 415 | **28,415** |
| Size of the main catalog tables | 1.8 MB | **76 MB** |
| Database size | 7.8 MB | **220 MB** |

Every tenant adds 28 relations: tables, indexes, sequences, TOAST tables. Each has catalog rows, files on disk, and statistics.

### 4.2 The hidden cost: memory per connection

Each backend caches metadata about every table it touches (the relcache and catcache, in `CacheMemoryContext`). A pooled connection serves requests for **many** tenants over its lifetime:

```sql
-- one connection, a small query against each of the 1,000 tenants
DO $$ DECLARE n bigint; BEGIN
    FOR i IN 1..1000 LOOP
        EXECUTE format('SELECT count(*) FROM %I.orders o JOIN %I.order_items oi ON oi.order_id = o.id',
                       'seller_s' || i, 'seller_s' || i) INTO n;
    END LOOP;
END $$;

SELECT pg_size_pretty(sum(total_bytes)) AS backend_mem FROM pg_backend_memory_contexts;
```

| | Backend memory before | After the loop |
|---|---|---|
| 1,000 tenant schemas | 1.6 MB | **38 MB** (24 MB of it metadata cache) |
| 1,000 sellers in **one shared table** (`WHERE seller_id = i`) | 1.4 MB | **2.0 MB** |

Times 100 pooled connections, that's **3.8 GB** of RAM just for metadata, and it keeps growing with the number of tenants and tables.

### 4.3 Migrations and reports

A migration is a loop:

```sql
DO $$ BEGIN
    FOR i IN 1..1000 LOOP
        EXECUTE format('ALTER TABLE %I.products ADD COLUMN weight_g int', 'seller_s' || i);
    END LOOP;
END $$;
-- Time: 93.892 ms
```

Fast here, because adding a nullable column only changes the catalog. The real problems are operational: a migration that fails at tenant 613 leaves 612 schemas migrated and 388 not, unless you run them all in one transaction (holding 1,000 locks). Your migration tool has to track the version **per schema**. And "revenue per seller this month" becomes a generated `UNION ALL` over 1,000 schemas.

**Good for:** tens to a few hundred tenants that need easy per-tenant export or deletion (`DROP SCHEMA seller_s42 CASCADE`), or per-tenant customizations of the schema.

---

## 5. Shared tables: ShopNest's choice

ShopNest expects thousands of sellers, needs cross-seller reports, and wants one migration path. **Shared tables** it is: the existing `shop.*` tables get a `seller_id`.

### 5.1 Which tables get a tenant column?

Not all of them. Ask "who owns this row?":

| Table | Owner | Tenant column? |
|---|---|---|
| `products`, `orders` | One seller | **Yes**, `seller_id` |
| `order_items` | The order's seller | **Yes**: copied from the order, so the database can enforce it (section 5.4) |
| `payments`, `email_jobs` | The order's seller | Not now. Reached through `orders` |
| `customers` | **ShopNest**: one shopper buys from many sellers | No, global |
| `categories`, `tags`, `order_statuses` | ShopNest | No, global |

A marketplace order is placed with **one seller**. A cart with items from three sellers becomes three orders at checkout, a common marketplace design (Etsy, for example, creates one order per shop) that keeps each order fully owned by one tenant.

### 5.2 Migration 019

Create `migrations/019_sellers_multi_tenancy.sql`:

```sql
-- migrations/019_sellers_multi_tenancy.sql
-- ShopNest becomes a marketplace (Lesson 12.2): shared tables with a seller_id tenant column.
-- Existing products and orders belong to ShopNest's own store, seller 1.

-- 1. Sellers (the tenants)
CREATE TABLE shop.sellers (
    id           bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    slug         text        NOT NULL CONSTRAINT sellers_slug_key UNIQUE
                             CONSTRAINT sellers_slug_format_chk CHECK (slug ~ '^[a-z0-9]+(-[a-z0-9]+)*$'),
    display_name text        NOT NULL,
    status       text        NOT NULL DEFAULT 'active'
                             CONSTRAINT sellers_status_chk CHECK (status IN ('active', 'suspended')),
    created_at   timestamptz NOT NULL DEFAULT now()
);

INSERT INTO shop.sellers (slug, display_name) VALUES ('shopnest', 'ShopNest');   -- id 1

COMMENT ON TABLE shop.sellers IS 'Marketplace tenants. Seller 1 is ShopNest''s own store.';

-- 2. Add seller_id to the tenant-owned tables.
--    "NOT NULL DEFAULT 1" fills existing rows without rewriting the table (Lesson 12.4);
--    then the default switches to the tenant context of the session (SET LOCAL app.seller_id).
ALTER TABLE shop.products    ADD COLUMN seller_id bigint NOT NULL DEFAULT 1;
ALTER TABLE shop.orders      ADD COLUMN seller_id bigint NOT NULL DEFAULT 1;
ALTER TABLE shop.order_items ADD COLUMN seller_id bigint NOT NULL DEFAULT 1;

ALTER TABLE shop.products    ALTER COLUMN seller_id SET DEFAULT nullif(current_setting('app.seller_id', true), '')::bigint;
ALTER TABLE shop.orders      ALTER COLUMN seller_id SET DEFAULT nullif(current_setting('app.seller_id', true), '')::bigint;
ALTER TABLE shop.order_items ALTER COLUMN seller_id SET DEFAULT nullif(current_setting('app.seller_id', true), '')::bigint;

ALTER TABLE shop.products
    ADD CONSTRAINT products_seller_id_fkey FOREIGN KEY (seller_id) REFERENCES shop.sellers (id),
    DROP CONSTRAINT products_sku_key,                                       -- SKUs are now unique per seller
    ADD CONSTRAINT products_seller_sku_key UNIQUE (seller_id, sku),
    ADD CONSTRAINT products_id_seller_key  UNIQUE (id, seller_id);         -- target for tenant-safe FKs

ALTER TABLE shop.orders
    ADD CONSTRAINT orders_seller_id_fkey FOREIGN KEY (seller_id) REFERENCES shop.sellers (id),
    ADD CONSTRAINT orders_id_seller_key  UNIQUE (id, seller_id);

CREATE INDEX orders_seller_placed_at_idx ON shop.orders (seller_id, placed_at DESC);

-- 3. Tenant-safe foreign keys: an order item must belong to the same seller
--    as its order AND its product. Replace the single-column FKs.
ALTER TABLE shop.order_items
    DROP CONSTRAINT order_items_order_id_fkey,
    DROP CONSTRAINT order_items_product_id_fkey,
    ADD CONSTRAINT order_items_order_seller_fkey
        FOREIGN KEY (order_id, seller_id) REFERENCES shop.orders (id, seller_id) ON DELETE CASCADE,
    ADD CONSTRAINT order_items_product_seller_fkey
        FOREIGN KEY (product_id, seller_id) REFERENCES shop.products (id, seller_id) ON DELETE RESTRICT;
```

```bash
psql -h localhost -U shopnest_app -d shopnest_dev \
     -v ON_ERROR_STOP=1 -1 -f migrations/019_sellers_multi_tenancy.sql
```

Three design decisions in there deserve a closer look.

**Uniqueness becomes per tenant.** Two sellers can both sell a `KIT-MUG-350`. `UNIQUE (sku)` becomes `UNIQUE (seller_id, sku)`. Every other "unique" rule in a multi-tenant schema needs the same question: unique **globally**, or unique **per tenant**? (Seller slugs: globally. SKUs, invoice numbers, coupon codes: per tenant.)

**`UNIQUE (id, seller_id)` looks redundant**, since `id` alone is already unique. It exists so other tables can point a **composite foreign key** at it (section 5.4).

**The column default reads the tenant context** (section 5.3). The `NOT NULL DEFAULT 1` first step is there because adding a column with a constant default doesn't rewrite the table, which matters on a big table (Lesson 12.4).

### 5.3 The tenant context: `SET LOCAL app.seller_id`

Lesson 8.3 passed the logged-in user to the audit trigger with `SET LOCAL app.user_id`. The seller works the same way. The app sets it at the start of every transaction:

```sql
BEGIN;
SET LOCAL app.seller_id = '2';      -- from the seller's login session, never from user input
INSERT INTO shop.products (category_id, sku, name, price) VALUES (…);   -- seller_id = 2 automatically
COMMIT;
```

`SET LOCAL` ends with the transaction, so the next request on the same pooled connection can't inherit it. That matters with PgBouncer in transaction mode (Lesson 15.2), where consecutive transactions on one server connection come from different users.

If nothing sets the context, the default is `NULL` and the `NOT NULL` constraint fails **loudly**. That's what happened to the old seed files after the migration:

```
ERROR:  null value in column "seller_id" of relation "products" violates not-null constraint
```

A loud error is exactly what you want: silently putting a product in the wrong store would be far worse. So the seeds declare their tenant. Add one line near the top of `seeds/001_seed_core.sql`, `seeds/002_seed_orders.sql` and `seeds/003_seed_items_tags.sql`:

```sql
SET app.seller_id = '1';   -- ShopNest's own store (Lesson 12.2)
```

Then create `seeds/007_seed_sellers.sql`:

```sql
-- seeds/007_seed_sellers.sql
-- Two marketplace sellers, each with their own products and one order (Lesson 12.2).
-- Safe to re-run after seeds 001-006: sellers are upserted, products/orders were truncated by seed 001.

INSERT INTO shop.sellers (slug, display_name) VALUES
  ('dhaka-crafts', 'Dhaka Crafts'),
  ('river-loom',   'River Loom')
ON CONFLICT (slug) DO NOTHING;

-- ---------------------------------------------------------------
-- Dhaka Crafts: set the tenant context, then insert without naming seller_id
-- ---------------------------------------------------------------
SELECT set_config('app.seller_id', id::text, false) FROM shop.sellers WHERE slug = 'dhaka-crafts';

INSERT INTO shop.products (category_id, sku, name, description, price, stock, weight_grams, is_published)
VALUES
  ((SELECT id FROM shop.categories WHERE slug = 'kitchen'),    'KIT-MUG-350', 'Terracotta Mug',    'Hand-thrown terracotta mug, 350 ml', 9.50, 40, 380, true),
  ((SELECT id FROM shop.categories WHERE slug = 'home-decor'), 'DEC-VAS-JUT', 'Jute-Wrapped Vase', 'Glass vase wrapped in jute rope',    18.00, 15, 900, true);

INSERT INTO shop.orders (customer_id, status, total_amount, placed_at)
VALUES ((SELECT id FROM shop.customers WHERE email = 'nadia@mail.com'), 'paid', 37.00, '2026-12-10 11:20+06');

INSERT INTO shop.order_items (order_id, product_id, quantity, unit_price)
SELECT currval(pg_get_serial_sequence('shop.orders', 'id')), id, 2, price
FROM   shop.products
WHERE  sku = 'KIT-MUG-350' AND seller_id = current_setting('app.seller_id')::bigint;

INSERT INTO shop.order_items (order_id, product_id, quantity, unit_price)
SELECT currval(pg_get_serial_sequence('shop.orders', 'id')), id, 1, price
FROM   shop.products
WHERE  sku = 'DEC-VAS-JUT' AND seller_id = current_setting('app.seller_id')::bigint;

-- ---------------------------------------------------------------
-- River Loom
-- ---------------------------------------------------------------
SELECT set_config('app.seller_id', id::text, false) FROM shop.sellers WHERE slug = 'river-loom';

INSERT INTO shop.products (category_id, sku, name, description, price, stock, weight_grams, is_published)
VALUES
  ((SELECT id FROM shop.categories WHERE slug = 'textiles'), 'TEX-THR-NKS', 'Nakshi Kantha Throw', 'Hand-stitched cotton throw', 45.00, 6, 1100, true),
  ((SELECT id FROM shop.categories WHERE slug = 'textiles'), 'TEX-CUS-SLK', 'Silk Cushion Cover',  'Rajshahi silk, 45 x 45 cm',  22.00, 0,  200, false);

INSERT INTO shop.orders (customer_id, status, total_amount, placed_at)
VALUES ((SELECT id FROM shop.customers WHERE email = 'tanvir@mail.com'), 'pending', 45.00, '2026-12-14 20:05+06');

INSERT INTO shop.order_items (order_id, product_id, quantity, unit_price)
SELECT currval(pg_get_serial_sequence('shop.orders', 'id')), id, 1, price
FROM   shop.products
WHERE  sku = 'TEX-THR-NKS' AND seller_id = current_setting('app.seller_id')::bigint;

RESET app.seller_id;
```

`set_config(name, value, false)` is the function form of `SET`, useful when the value comes from a query. (`true` as the third argument would mean `SET LOCAL`.)

```bash
./seeds/reset.sh
psql -h localhost -U shopnest_app -d shopnest_dev -v ON_ERROR_STOP=1 -1 -f seeds/007_seed_sellers.sql
```

```sql
SELECT s.slug, count(DISTINCT p.id) AS products, count(DISTINCT o.id) AS orders
FROM   shop.sellers s
LEFT   JOIN shop.products p ON p.seller_id = s.id
LEFT   JOIN shop.orders   o ON o.seller_id = s.id
GROUP  BY s.id, s.slug ORDER BY s.id;
```

```
     slug     | products | orders
--------------+----------+--------
 shopnest     |       18 |     12
 dhaka-crafts |        2 |      1
 river-loom   |        2 |      1
```

```sql
SELECT seller_id, sku, name FROM shop.products WHERE sku = 'KIT-MUG-350';
```

```
 seller_id |     sku     |      name
-----------+-------------+----------------
         1 | KIT-MUG-350 | Ceramic Mug
         2 | KIT-MUG-350 | Terracotta Mug
```

The same SKU, two sellers: allowed by `UNIQUE (seller_id, sku)`.

### 5.4 Tenant-safe foreign keys

The orders and products of the two marketplace sellers:

```
 order id | seller_id          product id | seller_id | sku
----------+-----------         -----------+-----------+-------------
       13 |         2                  19 |         2 | KIT-MUG-350
       14 |         3                  20 |         2 | DEC-VAS-JUT
                                       21 |         3 | TEX-THR-NKS
                                       22 |         3 | TEX-CUS-SLK
```

A bug in Dhaka Crafts' order editor tries to add River Loom's throw (product 21) to Dhaka Crafts' order 13. With the old single-column foreign keys, both ids exist, so the row would be accepted. Now:

```sql
BEGIN;
SET LOCAL app.seller_id = '2';
INSERT INTO shop.order_items (order_id, product_id, quantity, unit_price) VALUES (13, 21, 1, 45.00);
ROLLBACK;
```

```
ERROR:  insert or update on table "order_items" violates foreign key constraint "order_items_product_seller_fkey"
DETAIL:  Key (product_id, seller_id)=(21, 2) is not present in table "products".
```

And if the code passes the wrong `seller_id` explicitly:

```sql
INSERT INTO shop.order_items (order_id, product_id, seller_id, quantity, unit_price)
VALUES (13, 21, 3, 1, 45.00);
```

```
ERROR:  insert or update on table "order_items" violates foreign key constraint "order_items_order_seller_fkey"
DETAIL:  Key (order_id, seller_id)=(13, 3) is not present in table "orders".
```

One `seller_id` column on `order_items`, two composite foreign keys, and **an order can never contain another seller's product**, whatever the application does. This is the cheapest strong guarantee in shared-table multi-tenancy. Use it for every parent–child pair that must stay inside one tenant.

### 5.5 What changes for existing code

```sql
INSERT INTO shop.products (category_id, sku, name, price, stock, seller_id)
VALUES (1, 'KIT-MUG-350', 'Ceramic Mug', 13.00, 100, 1)
ON CONFLICT (sku) DO UPDATE SET price = EXCLUDED.price;
```

```
ERROR:  there is no unique or exclusion constraint matching the ON CONFLICT specification
```

The upserts from Lesson 7.2 must name the new key, `ON CONFLICT (seller_id, sku)`:

```
 id | seller_id |     sku     | price
----+-----------+-------------+-------
  1 |         1 | KIT-MUG-350 | 12.50
```

Likewise, the Node.js error mapping from Lesson 3.3 now checks for `products_seller_sku_key` instead of `products_sku_key`. Search your code for every constraint name you've dropped.

### 5.6 The real risk: a forgotten filter

Dhaka Crafts' dashboard has an order-detail endpoint. The developer wrote:

```sql
BEGIN;
SET LOCAL app.seller_id = '2';      -- logged in as Dhaka Crafts
SELECT id, seller_id, status, total_amount FROM shop.orders WHERE id = 14;
```

```
 id | seller_id | status  | total_amount
----+-----------+---------+--------------
 14 |         3 | pending |        45.00
```

Dhaka Crafts just read **River Loom's** order by guessing an id. Every query on a tenant-owned table needs the tenant filter:

```sql
SELECT id, seller_id, status, total_amount FROM shop.orders
WHERE  id = 14 AND seller_id = current_setting('app.seller_id')::bigint;
-- (0 rows)
```

With hundreds of queries, someone will eventually forget one. Code review and a query helper that always adds the filter help, but the real fix is to let **the database** add the filter to every query: **Row-Level Security**, Lesson 13.2, which uses exactly this `app.seller_id` setting.

---

## 6. Performance with shared tables

A bigger lab table: 2 million orders across **1,000 sellers**, where one seller, "MegaMart" (`seller_id = 1`), has **40 %** of all orders:

```sql
CREATE TABLE lab.mt_orders (
    id           bigint        GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    seller_id    bigint        NOT NULL,
    customer_id  bigint        NOT NULL,
    status       text          NOT NULL,
    total_amount numeric(12,2) NOT NULL,
    placed_at    timestamptz   NOT NULL
);
INSERT INTO lab.mt_orders (seller_id, customer_id, status, total_amount, placed_at)
SELECT CASE WHEN g % 10 < 4 THEN 1 ELSE 2 + (g % 999) END,
       1 + (g % 80000),
       CASE WHEN g % 100 < 90 THEN 'delivered' WHEN g % 100 < 97 THEN 'paid' ELSE 'pending' END,
       round((10 + (g % 300) * 0.5)::numeric, 2),
       timestamptz '2025-01-01 00:00+00' + g * interval '31.5 seconds'
FROM   generate_series(1, 2000000) g;
CREATE INDEX mt_orders_placed_at_idx ON lab.mt_orders (placed_at);
VACUUM ANALYZE lab.mt_orders;
-- MegaMart: 800,000 orders. Seller 500: 1,202 orders.
```

### 6.1 Lead your indexes with the tenant

A seller's dashboard shows their 20 latest orders. With only the `placed_at` index:

```sql
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT id, status, total_amount, placed_at FROM lab.mt_orders
WHERE  seller_id = 500 ORDER BY placed_at DESC LIMIT 20;
```

```
 Limit (actual time=0.090..3.718 rows=20.00 loops=1)
   Buffers: shared hit=309 read=89 written=89
   ->  Index Scan Backward using mt_orders_placed_at_idx on mt_orders (actual time=0.089..3.714 rows=20.00 loops=1)
         Filter: (seller_id = 500)
         Rows Removed by Filter: 31453
 Execution Time: 3.732 ms
```

It walks **all** sellers' orders newest-first and throws away 31,453 that aren't seller 500's. With `(seller_id, placed_at DESC)`:

```sql
CREATE INDEX mt_orders_seller_placed_idx ON lab.mt_orders (seller_id, placed_at DESC);
```

```
 Limit (actual time=0.033..0.055 rows=20.00 loops=1)
   Buffers: shared hit=23 read=3
   ->  Index Scan using mt_orders_seller_placed_idx on mt_orders (actual time=0.032..0.053 rows=20.00 loops=1)
         Index Cond: (seller_id = 500)
 Execution Time: 0.068 ms
```

**3.7 ms → 0.07 ms**, 398 → 26 buffers. In a shared-table design, almost every index on a tenant-owned table should **start with `seller_id`** (Lesson 9.2's equality-first rule), because almost every query filters on it. That's why migration 019 creates `orders_seller_placed_at_idx`. The `products_seller_sku_key` constraint already gives `products` an index starting with `seller_id`.

### 6.2 One huge tenant: different plans per seller

The same query, two sellers:

```sql
EXPLAIN (COSTS OFF) SELECT sum(total_amount) FROM lab.mt_orders WHERE seller_id = 500;
EXPLAIN (COSTS OFF) SELECT sum(total_amount) FROM lab.mt_orders WHERE seller_id = 1;
```

```
 Aggregate
   ->  Bitmap Heap Scan on mt_orders
         Recheck Cond: (seller_id = 500)
         ->  Bitmap Index Scan on mt_orders_seller_placed_idx

 Finalize Aggregate
   ->  Gather
         Workers Planned: 2
         ->  Partial Aggregate
               ->  Parallel Seq Scan on mt_orders
                     Filter: (seller_id = 1)
```

That's correct: MegaMart's 800,000 rows are 40 % of the table, so a parallel sequential scan wins. The planner knows because MegaMart is in the column's **most common values** statistics (Lesson 10.3).

The trap is **prepared statements**. After five executions, PostgreSQL may switch to a cached **generic plan** that ignores the actual parameter, planned for an "average" seller of about 2,000 rows. Forcing it shows what happens to MegaMart:

```sql
PREPARE seller_revenue(bigint) AS
SELECT sum(total_amount) FROM lab.mt_orders WHERE seller_id = $1;

SET plan_cache_mode = force_generic_plan;
EXPLAIN (ANALYZE, COSTS OFF, BUFFERS OFF) EXECUTE seller_revenue(1);
```

```
 Aggregate (actual time=200.632..200.633 rows=1.00 loops=1)
   ->  Bitmap Heap Scan on mt_orders (actual time=37.074..126.375 rows=800000.00 loops=1)
         Recheck Cond: (seller_id = $1)
         ->  Bitmap Index Scan on mt_orders_seller_placed_idx (… rows=800000.00 …)
 Execution Time: 200.795 ms
```

| `EXECUTE seller_revenue(1)` | Plan | Time |
|---|---|---|
| Custom plan (for MegaMart) | Parallel seq scan | **71 ms** |
| Generic plan (for "average seller") | Bitmap scan of 800,000 rows | **201 ms** |

In this test, the default `plan_cache_mode = auto` noticed the generic plan would be worse and kept making custom plans (`pg_prepared_statements` showed 7 custom, 0 generic). With other data and queries it can pick the generic plan, and then one tenant's slow pages show up as a mystery. If you see that pattern, check `pg_prepared_statements.generic_plans`, and consider `SET plan_cache_mode = force_custom_plan` for those queries' sessions.

Other "big tenant" effects:

- **Noisy neighbors.** MegaMart's month-end export competes with everyone else for CPU and I/O. Shared tables offer no per-tenant limits; use `statement_timeout` on export roles, run reports on a replica (Lesson 14.3), or move the biggest tenants out (section 7).
- **Scaling out.** When one server isn't enough, hash-partition by `seller_id` (Lesson 12.1) or shard across servers with Citus (Lesson 16.5). Both work naturally because every table already has `seller_id`, and composite keys keep each tenant's rows together.

---

## 7. Hybrid: shared by default, isolated when needed

Real platforms often combine patterns: **all small tenants share tables**, and a few very large or regulated tenants get **their own database** (sometimes their own server), running the **same schema**, including `seller_id`.

Because every row already carries `seller_id`, moving a seller out is a filtered copy (`COPY (SELECT * FROM shop.orders WHERE seller_id = 7) TO …`), and the application routes that seller's connections elsewhere. Designing for shared tables first keeps both doors open. Going the other way, merging 500 separate databases into one, is much harder.

---

## 8. Choosing

| If you have… | Choose |
|---|---|
| Thousands of small tenants, cross-tenant reporting, one dev team | **Shared tables** + composite FKs + RLS (Lesson 13.2) |
| Tens of large B2B tenants with contractual isolation, per-tenant backups, or data-residency rules | **Database per tenant** (or per-tenant servers) |
| A few hundred tenants that need per-tenant schema customizations or one-command deletion | **Schema per tenant**, but watch catalog size and connection memory |
| A marketplace with a long tail plus a few giants | **Shared tables**, moving giants out when they need it (hybrid) |

ShopNest is the first and last rows.

---

## 9. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Forgetting `WHERE seller_id = …` in one query | One seller sees another's data | Always filter; enforce it with RLS (Lesson 13.2) |
| Taking the tenant id from request input | A seller edits the URL and becomes another seller | Take it from the authenticated session only |
| `SET` instead of `SET LOCAL` behind a pooler | The next request on that connection runs as the previous seller | `SET LOCAL` inside the transaction (or `set_config(…, true)`) |
| Keeping `UNIQUE (sku)` | Seller B can't use a SKU seller A already has | `UNIQUE (seller_id, sku)` |
| Single-column FKs between tenant-owned tables | An order can reference another seller's product | Composite FKs `(x_id, seller_id)` |
| Indexes that don't start with `seller_id` | Dashboards scan every tenant's rows | `(seller_id, …)` indexes |
| Schema per tenant for thousands of tenants | Huge catalog, GBs of per-connection cache memory, slow migrations | Shared tables |
| Database per tenant for thousands of tenants | Thousands of connection pools, no cross-tenant SQL | Shared tables (hybrid for the giants) |
| A constant `DEFAULT 1` tenant on new rows | Forgotten context silently puts data in the wrong store | Default from the session context, failing loudly when it's missing |

---

## 10. Exercises

**Q1.** The archiving procedure from Lesson 8.2 copies orders into `shop.archived_orders`, which has no `seller_id`. Archived orders lose their owner. Fix the table and the procedure.

**Q2.** Write the query for a seller's dashboard: "my revenue per day for the last 30 days, excluding cancelled and refunded orders", for the seller in `app.seller_id`. Which index from migration 019 does it use?

**Q3.** A customer's "My orders" page lists their orders from **all** sellers. Does that query need `seller_id`? Which index serves it?

**Q4.** River Loom wants a **flash sale** on one of its products (`shop.flash_sales`, Lesson 6.4). What stops a River Loom admin, through a bug, from creating a flash sale on Dhaka Crafts' product? Propose a schema change.

**Q5.** A B2B SaaS company has 40 enterprise customers. Three are banks that require their data on a dedicated server in their own country. The other 37 are fine with sharing. Which pattern(s) would you use?

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** Add the column (existing archived rows came from ShopNest's own store, seller 1), then copy `seller_id` in the procedure's `INSERT … SELECT`:

```sql
ALTER TABLE shop.archived_orders
    ADD COLUMN seller_id bigint NOT NULL DEFAULT 1
        CONSTRAINT archived_orders_seller_id_fkey REFERENCES shop.sellers (id);
ALTER TABLE shop.archived_orders ALTER COLUMN seller_id DROP DEFAULT;
CREATE INDEX archived_orders_seller_id_idx ON shop.archived_orders (seller_id);
```

In `CREATE OR REPLACE PROCEDURE shop.archive_old_orders(…)` (copy it from migration 014), change step 2:

```sql
INSERT INTO shop.archived_orders
    (id, public_id, seller_id, customer_id, status, total_amount, currency, placed_at, items, payments)
SELECT o.id, o.public_id, o.seller_id, o.customer_id, o.status, o.total_amount, o.currency, o.placed_at,
       …
```

Dropping the default afterwards means every future insert must name the seller, which the procedure now does. Put both changes in a new migration.

**A2.**

```sql
SELECT (placed_at AT TIME ZONE 'Asia/Dhaka')::date AS day,
       count(*)                                    AS orders,
       sum(total_amount)                           AS revenue
FROM   shop.orders
WHERE  seller_id = current_setting('app.seller_id')::bigint
AND    placed_at >= now() - interval '30 days'
AND    status NOT IN ('cancelled', 'refunded')
GROUP  BY 1
ORDER  BY 1;
```

`orders_seller_placed_at_idx (seller_id, placed_at DESC)`: equality on the first column, range on the second. With ShopNest's 14 seed orders the planner may still pick a sequential scan; on real data it uses the index.

**A3.** No: the shopper is **global** (section 5.1), and their orders span sellers. It filters on `customer_id` and uses the existing `orders_customer_id_idx` (Lesson 3.2). The page should still show each order's seller (`JOIN shop.sellers`). Authorization here is "this customer's orders", enforced by the customer filter, not the seller one.

**A4.** Nothing, today: `flash_sales.product_id` is a single-column FK to `products (id)`. Make it tenant-safe like `order_items`:

```sql
ALTER TABLE shop.flash_sales
    ADD COLUMN seller_id bigint NOT NULL DEFAULT 1;
ALTER TABLE shop.flash_sales
    ALTER COLUMN seller_id SET DEFAULT nullif(current_setting('app.seller_id', true), '')::bigint,
    DROP CONSTRAINT flash_sales_product_id_fkey,
    ADD CONSTRAINT flash_sales_product_seller_fkey
        FOREIGN KEY (product_id, seller_id) REFERENCES shop.products (id, seller_id) ON DELETE CASCADE;
```

Now a flash sale created in River Loom's context (`seller_id = 3`) can only reference products with `seller_id = 3`.

**A5.** A **hybrid**: the 37 share tables (with a tenant column, composite FKs and RLS), and each bank gets its **own database on a dedicated server** in its country, running the same schema and the same migrations. Keep the tenant column even in the dedicated databases, so the code paths stay identical and a tenant can move in either direction.

</details>

---

## Summary

- **Database per tenant:** strongest isolation, ~7.5 MB and ~90 ms per empty database, no cross-tenant SQL, a connection pool per tenant. For tens of large tenants.
- **Schema per tenant:** 1,000 tenants of a 6-table schema = 28,000 relations, a 76 MB catalog, and **38 MB** of metadata cache in one connection that touched them all (vs 2 MB with shared tables). For up to a few hundred tenants.
- **Shared tables** (ShopNest, **migration 019**): `seller_id` on tenant-owned tables only (customers and categories stay global), **per-tenant uniqueness** (`UNIQUE (seller_id, sku)`), and **composite foreign keys** so an order can never contain another seller's product.
- The **tenant context** comes from `SET LOCAL app.seller_id`. The column default reads it, and a missing context fails loudly (`NOT NULL`).
- **Index with `seller_id` first:** the dashboard query went from 3.7 ms to 0.07 ms.
- Big tenants get different plans. A cached **generic plan** made MegaMart's query 201 ms instead of 71 ms. Watch `pg_prepared_statements` and `plan_cache_mode`.
- A forgotten `WHERE seller_id = …` leaks data. **Row-Level Security** (Lesson 13.2) makes the database enforce it.

**Next:** [Lesson 12.3: Soft Delete, Audit & History](3_soft_delete_audit_history.md). "Restore my deleted product": soft deletes and their traps, restoring rows from the audit log, and keeping price history with PostgreSQL 18's temporal constraints.
