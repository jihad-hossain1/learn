# Lesson 13.2: Row-Level Security

> **Level:** Production · **Time:** about 80 minutes · **Needs:** Lessons 7.3 (views, materialized views), 8.1 (SQL functions), 9.3 (GIN), 10.1 (`EXPLAIN ANALYZE`), 12.2 (sellers, `app.seller_id`), 13.1 (`shopnest_web`, `shopnest_jobs`, `shopnest_readonly`)

## What you'll learn

1. What **Row-Level Security** (RLS) does: the database adds a filter to every query on a table, whatever SQL the application sends
2. **Policies**: `USING` (which rows a command can see) and `WITH CHECK` (which rows it may write), per command and per role
3. Who **bypasses** RLS: superusers, `BYPASSRLS` roles, and the **table owner** (unless `FORCE ROW LEVEL SECURITY`)
4. **Permissive** policies are OR-ed and **restrictive** policies are AND-ed, and the leak you get when you forget that
5. **Migration 022:** sellers, shoppers, the storefront, staff reports, scheduled jobs and suspended sellers
6. Where RLS **doesn't reach**: views, materialized views, `SECURITY DEFINER` functions, foreign keys, and `set_config()`
7. What RLS **costs**, measured: inlined policies, per-row functions, InitPlans and leakproof operators

> 🔄 This lesson adds **migration 022** (section 3). It needs the roles from Lesson 13.1 (`ops/roles.sql` and migration 021). Seeds and migrations keep working unchanged: they run as `shopnest_app`, the owner, and the owner isn't subject to these policies (section 4).
>
> ⚠️ Timings are from PostgreSQL 18 in Docker. Yours will differ, but the ratios won't.

---

## 1. The ShopNest problem

Lesson 12.2 ended with a leak. Logged in as Dhaka Crafts (seller 2), a developer's order-detail endpoint returned **River Loom's** order 14, because the query forgot `AND seller_id = …`:

```sql
BEGIN;
SET LOCAL app.seller_id = '2';
SELECT id, seller_id, status, total_amount FROM shop.orders WHERE id = 14;
```

```
 id | seller_id | status  | total_amount
----+-----------+---------+--------------
 14 |         3 | pending |        45.00
```

ShopNest has hundreds of queries, and more every week. Code review will miss one eventually. The security team wants the rule enforced **in the database**:

- A **seller** reads and writes only their own products, orders and order items.
- A **shopper** sees the public catalog, plus their own orders from every seller.
- **Staff** (`report_user`) read everything for reports, and change nothing.
- **Scheduled jobs** (`shopnest_jobs`) archive old orders across all sellers.
- A **suspended seller** can't read or change anything.

That's what Row-Level Security is for.

---

## 2. How RLS works

Normally, `GRANT SELECT ON shop.orders` gives a role **every row** of the table. RLS adds a second layer: after the privilege check, PostgreSQL adds the table's **policies** to the query as extra conditions.

```
 SELECT * FROM shop.orders WHERE id = 14          ← what the app sends
        │
        ├─ 1. Privileges (GRANT)    shopnest_web has SELECT on shop.orders? yes
        │
        ├─ 2. RLS enabled on orders? yes → add the policies for shopnest_web:
        │         WHERE id = 14
        │           AND (seller_id = shop.current_seller_id()          ← policy orders_seller
        │                OR customer_id = shop.current_customer_id())  ← policy orders_customer
        │
        └─ 3. Plan and run as usual
```

The app can't avoid the added condition: it's part of the table, not part of the app's SQL.

### 2.1 Four rules to remember

**1. Enabling RLS denies everything.** `ALTER TABLE … ENABLE ROW LEVEL SECURITY` with no policies means a non-owner sees **zero rows** and can't insert any:

```sql
-- as shopnest_web, RLS enabled on shop.orders, no policies yet
SELECT count(*) FROM shop.orders;
INSERT INTO shop.orders (customer_id, seller_id) VALUES (1, 2);
```

```
 count
-------
     0

ERROR:  new row violates row-level security policy for table "orders"
```

The default is **closed**: forgetting a policy hides data, it doesn't leak it.

**2. Policies only add filters. Privileges come first.** RLS never grants anything. A role without `UPDATE` on the table gets `permission denied` before any policy is checked.

**3. A policy has two expressions:**

| Clause | Question it answers | Applies to |
|---|---|---|
| `USING (…)` | Which **existing** rows can this command see? Rows that fail are silently skipped. | `SELECT`, `UPDATE`, `DELETE` |
| `WITH CHECK (…)` | Is this **new or changed** row allowed? A row that fails is an **error**. | `INSERT`, `UPDATE` |

Policies can be `FOR SELECT`, `INSERT`, `UPDATE`, `DELETE` or `ALL`, and `TO` one or more roles.

**4. Some roles skip RLS entirely:**

| Role | Subject to RLS? |
|---|---|
| Superuser (`postgres`) | **No**, never |
| A role with `BYPASSRLS` | **No** |
| The **table owner** (`shopnest_app`) | **No**, unless the table has `FORCE ROW LEVEL SECURITY` |
| Everyone else (`shopnest_web`, `shopnest_jobs`, `report_user`) | **Yes** |

That's why Lesson 13.1 moved the API off the owner role. If the app still connected as `shopnest_app`, every policy in this lesson would do nothing.

---

## 3. Migration 022

Every policy below reads the **request context** that the app sets at the start of each transaction (`app.seller_id` from Lesson 12.2, plus a new `app.customer_id` for logged-in shoppers). Create `migrations/022_row_level_security.sql`:

```sql
-- migrations/022_row_level_security.sql
-- Row-Level Security for the marketplace (Lesson 13.2).
-- The database, not the application, now limits every tenant-owned row to its seller.
-- Run as shopnest_app, the owner. The owner bypasses RLS (no FORCE, see section 4);
-- the roles that are limited are shopnest_web, shopnest_jobs and shopnest_readonly (Lesson 13.1).

-- ---------------------------------------------------------------
-- 1. The request context as functions.
--    Plain SQL + STABLE: the planner inlines them, so seller_id indexes still work.
--    A missing or empty setting returns NULL, and "seller_id = NULL" matches nothing.
-- ---------------------------------------------------------------
CREATE FUNCTION shop.current_seller_id() RETURNS bigint
LANGUAGE sql STABLE PARALLEL SAFE
RETURN nullif(current_setting('app.seller_id', true), '')::bigint;

CREATE FUNCTION shop.current_customer_id() RETURNS bigint
LANGUAGE sql STABLE PARALLEL SAFE
RETURN nullif(current_setting('app.customer_id', true), '')::bigint;

REVOKE EXECUTE ON FUNCTION shop.current_seller_id(), shop.current_customer_id() FROM PUBLIC;
GRANT  EXECUTE ON FUNCTION shop.current_seller_id(), shop.current_customer_id()
    TO shopnest_web, shopnest_jobs, shopnest_readonly;

-- ---------------------------------------------------------------
-- 2. Turn RLS on. From here, a role with no matching policy sees no rows.
-- ---------------------------------------------------------------
ALTER TABLE shop.products              ENABLE ROW LEVEL SECURITY;
ALTER TABLE shop.orders                ENABLE ROW LEVEL SECURITY;
ALTER TABLE shop.order_items           ENABLE ROW LEVEL SECURITY;
ALTER TABLE shop.payments              ENABLE ROW LEVEL SECURITY;
ALTER TABLE shop.product_price_history ENABLE ROW LEVEL SECURITY;

-- ---------------------------------------------------------------
-- 3. Sellers (shopnest_web with app.seller_id): their own rows, and only those.
--    USING filters the rows a command can see; WITH CHECK validates new/changed rows.
--    Table privileges from migration 021 still apply on top (e.g. no DELETE on orders).
-- ---------------------------------------------------------------
CREATE POLICY products_seller ON shop.products
    FOR ALL TO shopnest_web
    USING      (seller_id = shop.current_seller_id())
    WITH CHECK (seller_id = shop.current_seller_id());

CREATE POLICY orders_seller ON shop.orders
    FOR ALL TO shopnest_web
    USING      (seller_id = shop.current_seller_id())
    WITH CHECK (seller_id = shop.current_seller_id());

CREATE POLICY order_items_seller ON shop.order_items
    FOR ALL TO shopnest_web
    USING      (seller_id = shop.current_seller_id())
    WITH CHECK (seller_id = shop.current_seller_id());

CREATE POLICY price_history_seller ON shop.product_price_history
    FOR SELECT TO shopnest_web
    USING (seller_id = shop.current_seller_id());

-- payments has no seller_id: a payment is visible when its order is.
-- The subquery on shop.orders is itself filtered by the orders policies.
CREATE POLICY payments_via_order ON shop.payments
    FOR SELECT TO shopnest_web
    USING (EXISTS (SELECT 1 FROM shop.orders o WHERE o.id = payments.order_id));

-- ---------------------------------------------------------------
-- 4. Shoppers (shopnest_web without app.seller_id).
-- ---------------------------------------------------------------
-- The public catalog. "current_seller_id() IS NULL" matters: permissive policies are
-- OR-ed, and without it every seller's dashboard would also see other sellers' products.
CREATE POLICY products_storefront ON shop.products
    FOR SELECT TO shopnest_web
    USING (shop.current_seller_id() IS NULL AND is_published AND deleted_at IS NULL);

-- "My orders" across all sellers (app.customer_id from the shopper's login).
CREATE POLICY orders_customer ON shop.orders
    FOR SELECT TO shopnest_web
    USING (customer_id = shop.current_customer_id());

CREATE POLICY order_items_customer ON shop.order_items
    FOR SELECT TO shopnest_web
    USING (EXISTS (SELECT 1 FROM shop.orders o
                   WHERE  o.id = order_items.order_id
                   AND    o.customer_id = shop.current_customer_id()));

-- ---------------------------------------------------------------
-- 5. Suspended sellers: a RESTRICTIVE policy is AND-ed with the permissive ones.
--    In a seller context, the seller must be active, for reads and writes.
--    Wrapped in (SELECT ...): evaluated once per query (InitPlan), not once per row.
-- ---------------------------------------------------------------
CREATE FUNCTION shop.seller_context_is_active() RETURNS boolean
LANGUAGE sql STABLE PARALLEL SAFE
RETURN shop.current_seller_id() IS NULL
    OR EXISTS (SELECT 1 FROM shop.sellers s
               WHERE  s.id = shop.current_seller_id() AND s.status = 'active');

REVOKE EXECUTE ON FUNCTION shop.seller_context_is_active() FROM PUBLIC;
GRANT  EXECUTE ON FUNCTION shop.seller_context_is_active() TO shopnest_web;

CREATE POLICY products_active_seller ON shop.products
    AS RESTRICTIVE FOR ALL TO shopnest_web
    USING      ((SELECT shop.seller_context_is_active()))
    WITH CHECK ((SELECT shop.seller_context_is_active()));

CREATE POLICY orders_active_seller ON shop.orders
    AS RESTRICTIVE FOR ALL TO shopnest_web
    USING      ((SELECT shop.seller_context_is_active()))
    WITH CHECK ((SELECT shop.seller_context_is_active()));

CREATE POLICY order_items_active_seller ON shop.order_items
    AS RESTRICTIVE FOR ALL TO shopnest_web
    USING      ((SELECT shop.seller_context_is_active()))
    WITH CHECK ((SELECT shop.seller_context_is_active()));

-- ---------------------------------------------------------------
-- 6. Back-office roles that work across sellers, by explicit policy (no BYPASSRLS).
-- ---------------------------------------------------------------
-- Staff reports (report_user, via shopnest_readonly): read everything.
CREATE POLICY products_staff_read      ON shop.products              FOR SELECT TO shopnest_readonly USING (true);
CREATE POLICY orders_staff_read        ON shop.orders                FOR SELECT TO shopnest_readonly USING (true);
CREATE POLICY order_items_staff_read   ON shop.order_items           FOR SELECT TO shopnest_readonly USING (true);
CREATE POLICY payments_staff_read      ON shop.payments              FOR SELECT TO shopnest_readonly USING (true);
CREATE POLICY price_history_staff_read ON shop.product_price_history FOR SELECT TO shopnest_readonly USING (true);

-- Scheduled jobs (shopnest_jobs): archive_old_orders reads and deletes across sellers.
CREATE POLICY orders_jobs      ON shop.orders      FOR ALL    TO shopnest_jobs USING (true) WITH CHECK (true);
CREATE POLICY payments_jobs    ON shop.payments    FOR ALL    TO shopnest_jobs USING (true) WITH CHECK (true);
CREATE POLICY order_items_jobs ON shop.order_items FOR SELECT TO shopnest_jobs USING (true);
```

```bash
psql -h localhost -U shopnest_app -d shopnest_dev \
     -v ON_ERROR_STOP=1 -1 -f migrations/022_row_level_security.sql
```

Check what's there. `\dp shop.orders` shows the policies next to the privileges; `pg_policies` lists them all:

```sql
SELECT tablename, policyname, permissive, roles, cmd
FROM   pg_policies
WHERE  schemaname = 'shop'
ORDER  BY tablename, permissive DESC, policyname;
```

```
       tablename       |        policyname         | permissive  |        roles        |  cmd
-----------------------+---------------------------+-------------+---------------------+--------
 order_items           | order_items_active_seller | RESTRICTIVE | {shopnest_web}      | ALL
 order_items           | order_items_customer      | PERMISSIVE  | {shopnest_web}      | SELECT
 order_items           | order_items_jobs          | PERMISSIVE  | {shopnest_jobs}     | SELECT
 order_items           | order_items_seller        | PERMISSIVE  | {shopnest_web}      | ALL
 order_items           | order_items_staff_read    | PERMISSIVE  | {shopnest_readonly} | SELECT
 orders                | orders_active_seller      | RESTRICTIVE | {shopnest_web}      | ALL
 orders                | orders_customer           | PERMISSIVE  | {shopnest_web}      | SELECT
 orders                | orders_jobs               | PERMISSIVE  | {shopnest_jobs}     | ALL
 orders                | orders_seller             | PERMISSIVE  | {shopnest_web}      | ALL
 orders                | orders_staff_read         | PERMISSIVE  | {shopnest_readonly} | SELECT
 payments              | payments_jobs             | PERMISSIVE  | {shopnest_jobs}     | ALL
 payments              | payments_staff_read       | PERMISSIVE  | {shopnest_readonly} | SELECT
 payments              | payments_via_order        | PERMISSIVE  | {shopnest_web}      | SELECT
 product_price_history | price_history_seller      | PERMISSIVE  | {shopnest_web}      | SELECT
 product_price_history | price_history_staff_read  | PERMISSIVE  | {shopnest_readonly} | SELECT
 products              | products_active_seller    | RESTRICTIVE | {shopnest_web}      | ALL
 products              | products_seller           | PERMISSIVE  | {shopnest_web}      | ALL
 products              | products_staff_read       | PERMISSIVE  | {shopnest_readonly} | SELECT
 products              | products_storefront       | PERMISSIVE  | {shopnest_web}      | SELECT
(19 rows)
```

The rest of this lesson checks each part. Connect as the API role: `psql -h localhost -U shopnest_web -d shopnest_dev`.

### 3.1 Sellers: the leak is closed

The same query as in section 1:

```sql
BEGIN;
SET LOCAL app.seller_id = '2';      -- Dhaka Crafts
SELECT id, seller_id, status, total_amount FROM shop.orders WHERE id = 14;
SELECT id, seller_id, status, total_amount FROM shop.orders;
SELECT id, seller_id, sku, name FROM shop.products ORDER BY id;
COMMIT;
```

```
 id | seller_id | status | total_amount
----+-----------+--------+--------------
(0 rows)

 id | seller_id | status | total_amount
----+-----------+--------+--------------
 13 |         2 | paid   |        37.00

 id | seller_id |     sku     |       name
----+-----------+-------------+-------------------
 19 |         2 | KIT-MUG-350 | Terracotta Mug
 20 |         2 | DEC-VAS-JUT | Jute-Wrapped Vase
```

No `WHERE seller_id` in any of these queries, and Dhaka Crafts sees only its own rows. River Loom's order 14 isn't "forbidden", it simply **doesn't exist** for this request. That's also what a guessed id now returns: 404, not 403.

### 3.2 Writes: `USING` skips, `WITH CHECK` refuses

```sql
BEGIN;
SET LOCAL app.seller_id = '2';
UPDATE shop.orders SET status = 'cancelled' WHERE id = 14;               -- River Loom's order
INSERT INTO shop.orders (customer_id, seller_id, total_amount) VALUES (1, 3, 10);   -- as River Loom
ROLLBACK;
```

```
UPDATE 0
ERROR:  new row violates row-level security policy for table "orders"
```

The `UPDATE` can't see order 14 (`USING`), so it updates nothing, **silently**. The `INSERT` writes a row the policy wouldn't allow (`WITH CHECK`), so it **fails**. Moving your own order to another seller is a "changed row" and fails too:

```sql
BEGIN;
SET LOCAL app.seller_id = '2';
UPDATE shop.orders SET seller_id = 3 WHERE id = 13;
ROLLBACK;
```

```
ERROR:  new row violates row-level security policy for table "orders"
```

And the normal path still works: with the context set, the column default from Lesson 12.2 fills `seller_id`, and the policy accepts it:

```sql
BEGIN;
SET LOCAL app.seller_id = '2';
INSERT INTO shop.orders (customer_id, total_amount) VALUES (1, 10) RETURNING id, seller_id;
ROLLBACK;
```

```
 id | seller_id
----+-----------
 17 |         2        ← your id may differ
```

> 💡 `UPDATE 0` is easy to miss. If an endpoint "saves" without error but nothing changes, check the policies before the code. Application code should treat "0 rows affected" as **not found**.

### 3.3 No context: fail closed

A request that forgot to set any context, or a developer poking around in `psql` as `shopnest_web`:

```sql
SELECT count(*) FROM shop.orders;
```

```
 count
-------
     0
```

`shop.current_seller_id()` and `shop.current_customer_id()` return `NULL`, and `seller_id = NULL` is never true. **No context, no rows**. That's why the functions turn an empty string into `NULL` with `nullif(…, '')`. After any `SET LOCAL` has ended, the setting still exists in that session with the value `''` (exercise Q4 shows what happens without `nullif`).

---

## 4. The owner, and `FORCE ROW LEVEL SECURITY`

Connected as the owner:

```sql
-- psql -U shopnest_app
SELECT count(*) FROM shop.orders;
```

```
 count
-------
    14
```

All 14, with no context. The owner bypasses RLS on its own tables. `FORCE` changes that:

```sql
BEGIN;
ALTER TABLE shop.orders FORCE ROW LEVEL SECURITY;
SELECT count(*) FROM shop.orders;
SET LOCAL app.seller_id = '1';
SELECT count(*) FROM shop.orders;
ROLLBACK;
```

```
 count
-------
     0

 count
-------
     0
```

Even with a seller context, the owner sees **nothing**: every policy is `TO shopnest_web` (or the other roles), none is for `shopnest_app`, so the default "deny" applies.

**Why ShopNest doesn't use `FORCE`:** the owner only runs migrations and seeds (Lesson 13.1). With `FORCE`, a backfill like `UPDATE shop.orders SET currency = 'BDT' WHERE …` in a future migration would quietly update **0 rows**. That's a silent data bug, the worst kind. Keeping the owner unrestricted and the app off the owner role is simpler and safer.

**When `FORCE` is the right tool:** when the application *must* connect as the table owner, which is common in small projects, older code, and some hosted platforms. Then `FORCE` plus policies `TO` that role is the only way RLS applies to the app.

> ⚠️ `BYPASSRLS` and superuser can't be "forced". If a role with either one runs the app, there's no RLS at all. Check now and then:
> ```sql
> SELECT rolname FROM pg_roles WHERE rolsuper OR rolbypassrls;
> ```
> ```
>  rolname
> ----------
>  postgres
> ```

---

## 5. Many audiences: permissive policies are OR-ed

`shop.orders` has two policies for `shopnest_web`: `orders_seller` and `orders_customer`. Policies are **permissive** by default, and PostgreSQL combines them with **OR**: a row is visible if **any** of them allows it.

### 5.1 Shoppers: "My orders"

Nadia (customer 3) has bought from ShopNest and from Dhaka Crafts:

```sql
BEGIN;
SELECT set_config('app.customer_id', id::text, true) FROM shop.customers WHERE email = 'nadia@mail.com';
SELECT o.id, s.display_name AS seller, o.status, o.total_amount
FROM   shop.orders o JOIN shop.sellers s ON s.id = o.seller_id
ORDER  BY o.id;
UPDATE shop.orders SET status = 'cancelled' WHERE customer_id = shop.current_customer_id();
COMMIT;
```

```
 id |    seller    |  status   | total_amount
----+--------------+-----------+--------------
  4 | ShopNest     | delivered |        36.00
  7 | ShopNest     | paid      |        22.00
 13 | Dhaka Crafts | paid      |        37.00

UPDATE 0
```

Her own orders across sellers, read-only (`orders_customer` is `FOR SELECT`, so it doesn't give `UPDATE` access to any row). `shop.sellers` has no RLS: seller names are public.

### 5.2 The OR trap: the storefront policy

The storefront has no seller context and must show **every** seller's published products. The obvious policy:

```sql
-- ❌ the first version, tried in a lab transaction
CREATE POLICY products_storefront ON shop.products FOR SELECT TO shopnest_web
    USING (is_published AND deleted_at IS NULL);
```

Now open Dhaka Crafts' dashboard:

```sql
SET LOCAL app.seller_id = '2';
SELECT seller_id, count(*) FROM shop.products GROUP BY 1 ORDER BY 1;
```

```
 seller_id | count
-----------+-------
         1 |    15
         2 |     2
         3 |     1
```

Dhaka Crafts' product list now contains **ShopNest's and River Loom's** products: `products_seller OR products_storefront`, and the second is true for every published product. Each policy looked correct on its own. Together they leak.

The fix in migration 022 makes the storefront policy apply **only when there is no seller context**:

```sql
USING (shop.current_seller_id() IS NULL AND is_published AND deleted_at IS NULL)
```

```
-- seller 2:              -- no context (storefront):
 seller_id | count         seller_id | count
-----------+-------        -----------+-------
         2 |     2                 1 |    15
                                   2 |     2
                                   3 |     1
```

> 💡 For every new permissive policy, ask: **"for which requests is this true, and what do those requests already see through the other policies?"** Read the policies of a table together, never one at a time.

The storefront view `shop.published_catalog` from Lesson 7.3 has `security_invoker = true` (section 8.1 explains why that matters), so it runs under these same policies. The soft-deleted products from Lesson 12.3 are hidden from shoppers by the policy itself. Sellers still see their own deleted products, which they need for "restore my deleted product".

### 5.3 Staff and jobs: a policy per role

`report_user` (a member of `shopnest_readonly`) gets `FOR SELECT … USING (true)` on each table:

```sql
-- psql -U report_user
SELECT s.slug, count(o.id) AS orders, coalesce(sum(o.total_amount), 0) AS revenue
FROM   shop.sellers s LEFT JOIN shop.orders o ON o.seller_id = s.id
GROUP  BY s.id, s.slug ORDER BY s.id;

UPDATE shop.orders SET status = 'paid' WHERE id = 14;
```

```
     slug     | orders | revenue
--------------+--------+---------
 shopnest     |     12 |  545.40
 dhaka-crafts |      1 |   37.00
 river-loom   |      1 |   45.00

ERROR:  permission denied for table orders
```

Reports see everything. The `UPDATE` fails on **privileges** before RLS even runs (rule 2 in section 2.1).

`shopnest_jobs` gets `USING (true)` on `orders` and `payments`, so `CALL shop.archive_old_orders(…)` still archives every seller's old orders. A policy for each back-office role is better than `BYPASSRLS`:

- It's **per table and per command**. The job role can't suddenly read `product_price_history`.
- It's **visible** in `pg_policies`, next to the other rules, and it's versioned in a migration.
- A new table with RLS is **closed** to the role until someone adds a policy on purpose.

---

## 6. Restrictive policies: suspended sellers

A **restrictive** policy (`AS RESTRICTIVE`) is combined with **AND**. A row must pass **at least one** permissive policy **and every** restrictive one:

```
visible = (permissive_1 OR permissive_2 OR …) AND restrictive_1 AND restrictive_2 …
```

Migration 022 adds one restrictive policy per seller-owned table: "in a seller context, the seller must be active". Suspend River Loom in a lab transaction and act as River Loom:

```sql
BEGIN;
UPDATE shop.sellers SET status = 'suspended' WHERE slug = 'river-loom';   -- as an admin
SET LOCAL app.seller_id = '3';                                             -- then as shopnest_web
SELECT id, sku, stock FROM shop.products;
UPDATE shop.products SET price = 1;
INSERT INTO shop.products (category_id, sku, name, price) VALUES (1, 'TEX-NEW-001', 'New Throw', 30);
ROLLBACK;
```

```
 id | sku | stock
----+-----+-------
(0 rows)

UPDATE 0
ERROR:  new row violates row-level security policy "products_active_seller" for table "products"
```

Nothing to read, nothing to change, nothing to add, even if a session from before the suspension is still alive. When a **restrictive** policy rejects a row, the error names it (`products_active_seller`), which helps debugging. The storefront (no seller context) isn't affected: `seller_context_is_active()` is true when there's no seller. The suspended seller's products leave the storefront because suspension soft-deletes them (Lesson 12.3, exercise A5).

**A restrictive policy alone allows nothing.** With only restrictive policies on a table, no row passes the empty "OR" part:

```sql
CREATE TABLE lab.r (id int);
ALTER TABLE lab.r ENABLE ROW LEVEL SECURITY;
INSERT INTO lab.r VALUES (1), (2);
CREATE POLICY only_r ON lab.r AS RESTRICTIVE FOR SELECT TO shopnest_web USING (true);
-- as shopnest_web:
SELECT count(*) FROM lab.r;
```

```
 count
-------
     0
```

Use restrictive policies for **cross-cutting rules** (active seller, not-deleted, a region), and permissive policies for **who sees what**.

The `(SELECT …)` around the function isn't decoration. Section 10.3 shows it's the difference between 181 ms and 1.8 s.

---

## 7. Setting the context from Node.js

Every request runs in a transaction that sets its context with `set_config(…, true)`, the function form of `SET LOCAL`:

```js
// db/withContext.js
import pg from 'pg';
export const pool = new pg.Pool({ connectionString: process.env.DATABASE_URL });  // as shopnest_web

// Run fn in one transaction with the request's context.
// set_config(..., true) = SET LOCAL: it ends with the transaction.
export async function withContext({ sellerId = null, customerId = null }, fn) {
  const client = await pool.connect();
  try {
    await client.query('BEGIN');
    await client.query(
      `SELECT set_config('app.seller_id', $1, true), set_config('app.customer_id', $2, true)`,
      [sellerId === null ? '' : String(sellerId), customerId === null ? '' : String(customerId)]);
    const result = await fn(client);
    await client.query('COMMIT');
    return result;
  } catch (err) {
    await client.query('ROLLBACK');
    throw err;
  } finally {
    client.release();
  }
}
```

```js
// GET /seller/orders: sellerId comes from the authenticated session, never from the request
const { rows } = await withContext({ sellerId: req.session.sellerId }, c =>
  c.query('SELECT id, status, total_amount FROM shop.orders ORDER BY id'));
```

```
[ { id: '13', status: 'paid', total_amount: '37.00' } ]
```

Always pass **both** settings, using `''` for "none". With a pool, a connection that served a seller a moment ago serves a shopper next. `SET LOCAL` guarantees nothing carries over, and an explicit `''` makes it obvious.

Here's what happens with a plain `SET` instead, using a pool of one connection to make it obvious:

```js
let c = await pool.connect();
await c.query(`SET app.seller_id = '3'`);        // ❌ session-level, survives the request
c.release();
c = await pool.connect();                        // next request: a shopper, no context set
console.log((await c.query('SELECT id, seller_id, status FROM shop.orders')).rows);
```

```
[ { id: '14', seller_id: '3', status: 'pending' } ]
```

The shopper's request sees River Loom's orders. RLS enforces whatever context the session holds, so a context that leaks between requests leaks data. `SET LOCAL` inside a transaction (`set_config(…, true)`) is required, not just good style. The same applies behind PgBouncer (Lesson 15.2).

---

## 8. Where RLS doesn't reach

Policies filter queries **on the table**. Several paths read the table without going through the caller's policies. Each one below was tested as `shopnest_web` with `app.seller_id = '2'` (Dhaka Crafts).

### 8.1 Views run as their owner

```sql
-- created by shopnest_app, GRANT SELECT to shopnest_web
CREATE VIEW shop.seller_order_summary AS
SELECT seller_id, count(*) AS orders, sum(total_amount) AS revenue
FROM   shop.orders GROUP BY seller_id;

-- as shopnest_web, seller 2:
SELECT * FROM shop.seller_order_summary ORDER BY 1;
```

```
 seller_id | orders | revenue
-----------+--------+---------
         1 |     12 |  545.40
         2 |      1 |   37.00
         3 |      1 |   45.00
```

Every seller's revenue. By default a view accesses its tables **with the view owner's rights**, and the owner (`shopnest_app`) bypasses RLS. Since PostgreSQL 15, `security_invoker` makes the view use the **caller's** rights and policies:

```sql
ALTER VIEW shop.seller_order_summary SET (security_invoker = true);
```

```
 seller_id | orders | revenue
-----------+--------+---------
         2 |      1 |   37.00
```

**Rule:** every view on an RLS table that the app can read gets `WITH (security_invoker = true)`.

### 8.2 Materialized views have no RLS

```sql
SELECT sum(order_count) AS orders, sum(revenue) AS revenue FROM shop.daily_sales_mv;
```

```
 orders | revenue
--------+---------
     13 |  614.90
```

`daily_sales_mv` (Lesson 7.3) stores the result of a query over **all** sellers. Materialized views can't have policies, and `security_invoker` doesn't apply: the data was copied when the view was refreshed. Either keep them away from the app role (`REVOKE SELECT … FROM shopnest_web`) or include `seller_id` in them and read them only through a `security_invoker` view or function that filters on it.

### 8.3 `SECURITY DEFINER` functions run as their owner

```sql
-- owned by shopnest_app
CREATE FUNCTION shop.order_total(p_order_id bigint) RETURNS numeric
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp
RETURN (SELECT total_amount FROM shop.orders WHERE id = p_order_id);

-- as shopnest_web, seller 2:
SELECT shop.order_total(14);
```

```
 order_total
-------------
       45.00
```

River Loom's order total. Inside the function, the current user is `shopnest_app`, which bypasses RLS. That's sometimes **exactly** what you want. Lesson 13.1 made `shop.process_payment_result()` `SECURITY DEFINER` because the payment webhook has no seller context and must find any order. The function then *is* the security boundary, so it must check everything itself. Rules:

- A `SECURITY DEFINER` function must enforce the tenant itself (`WHERE seller_id = shop.current_seller_id()`) unless it's deliberately cross-tenant.
- Default to `SECURITY INVOKER` (the default). Use `DEFINER` only on purpose, with `SET search_path` (Lesson 13.1).

### 8.4 Foreign keys and unique constraints see every row

`shop.product_tags` has no RLS and a single-column foreign key to `products`:

```sql
SELECT * FROM shop.products WHERE id = 21;                          -- River Loom's throw
INSERT INTO shop.product_tags (product_id, tag_id) VALUES (21, 1);
INSERT INTO shop.product_tags (product_id, tag_id) VALUES (9999, 1);
```

```
(0 rows)

INSERT 0 1

ERROR:  insert or update on table "product_tags" violates foreign key constraint "product_tags_product_id_fkey"
DETAIL:  Key (product_id)=(9999) is not present in table "products".
```

Product 21 is invisible to Dhaka Crafts, but the foreign-key check **sees it**: constraint checks ignore RLS, or they couldn't work. So Dhaka Crafts just learned that product 21 exists (9999 doesn't), and **tagged River Loom's product**. Unique constraints behave the same way: a duplicate-key error reveals that a row you can't see exists.

Fixes: give child tables RLS too (exercise Q1), use the composite tenant-safe foreign keys from Lesson 12.2, and make uniqueness **per tenant** where it's tenant data (`UNIQUE (seller_id, sku)`). Ids that can be enumerated (`1, 2, 3…`) make probing easier, one reason for exposing `public_id` UUIDs instead.

### 8.5 Copies of the data

RLS protects a table, not the data. Every **copy** needs its own protection:

- `shop.audit_log` stores `to_jsonb(OLD)` and `to_jsonb(NEW)` of every seller's orders. Lesson 13.1 already took all access to it away from `shopnest_web`, and the audit trigger writes through a `SECURITY DEFINER` function.
- `shop.archived_orders` has `seller_id` but no RLS (exercise Q2).
- Exports, replicas (Lesson 14.3) and change streams (Lesson 14.4) carry every row.

A query that finds tables with a `seller_id` but no RLS belongs in your CI checks:

```sql
SELECT c.oid::regclass AS table_name, c.relrowsecurity AS rls,
       (SELECT count(*) FROM pg_policy p WHERE p.polrelid = c.oid) AS policies
FROM   pg_class c
WHERE  c.relnamespace = 'shop'::regnamespace
AND    c.relkind IN ('r', 'p')
AND    NOT c.relispartition
AND    (EXISTS (SELECT 1 FROM pg_attribute a
                WHERE a.attrelid = c.oid AND a.attname = 'seller_id' AND NOT a.attisdropped)
        OR c.relrowsecurity)
ORDER  BY rls, 1;
```

```
         table_name         | rls | policies
----------------------------+-----+----------
 shop.archived_orders       | f   |        0
 shop.orders                | t   |        5
 shop.order_items           | t   |        5
 shop.payments              | t   |        3
 shop.product_price_history | t   |        2
 shop.products              | t   |        4
```

### 8.6 RLS is not a defense against SQL injection

The context is a session setting, and **any SQL** running as `shopnest_web` can change it. An injected `UNION` (Lesson 13.4) can switch tenants inside a single query:

```sql
BEGIN;
SET LOCAL app.seller_id = '2';
-- the attacker's input turned "... WHERE sku = '<input>'" into:
SELECT id, seller_id, sku FROM shop.products WHERE sku = 'x'
UNION ALL
SELECT o.id, o.seller_id, o.status FROM (SELECT set_config('app.seller_id', '3', true)) s, shop.orders o;
ROLLBACK;
```

```
 id | seller_id |   sku
----+-----------+---------
 14 |         3 | pending
```

RLS based on `app.seller_id` stops **forgotten filters**: honest code with a bug. It doesn't stop **attackers who can run SQL**. Parameterized queries (Lesson 13.4) stop those. (Stronger designs exist, such as a database role per tenant with policies on `current_user`, or a signed token checked by a `SECURITY DEFINER` function. They cost connection pooling or complexity, and most applications don't need them.)

### 8.7 `row_security = off`: fail loudly instead of filtering

```sql
-- as shopnest_web
SET row_security = off;
SELECT count(*) FROM shop.orders;
```

```
ERROR:  query would be affected by row-level security policy for table "orders"
```

`row_security = off` doesn't turn RLS off. It turns "silently filter" into "error". `pg_dump` sets it by default, so a backup taken by a role that RLS would filter **fails** instead of producing an incomplete dump without a warning. Run backups as the owner or a dedicated backup role (Lesson 14.1).

---

## 9. Testing policies

Policies are code. Test them the way an attacker would use them: as the API role, with each kind of context.

In your Docker lab, the quickest way is a superuser session and `SET LOCAL ROLE` inside a transaction you roll back. `SET ROLE` changes `current_user`, and RLS follows it:

```sql
-- docker exec -it pg psql -U postgres -d shopnest_dev   (lab only)
BEGIN;
SET LOCAL ROLE shopnest_web;
SET LOCAL app.seller_id = '2';
SELECT count(*) FROM shop.orders WHERE seller_id <> 2;    -- must be 0
ROLLBACK;
```

For the test suite, connect as `shopnest_web` itself and assert, for **every** RLS table:

| Context | Expect |
|---|---|
| Seller A | Only A's rows; `UPDATE`/`INSERT` of B's rows → 0 rows / error |
| Customer C | Only C's orders and their items |
| None | Storefront products only; 0 orders |
| Suspended seller | 0 rows, every write fails |
| `report_user` | All rows; every write → `permission denied` |

Run these tests on every migration that adds a table or a policy.

---

## 10. Performance

A policy is just an extra `WHERE` condition, so it follows the usual rules (Lessons 9 and 10), with three RLS-specific twists. The lab table from Lesson 12.2: 2 million orders, 1,000 sellers, MegaMart (seller 1) with 800,000 of them, an index on `(seller_id, placed_at DESC)`, and the policy `USING (seller_id = shop.current_seller_id())`.

### 10.1 An inlined policy uses your indexes

A seller's dashboard (20 latest orders) as `shopnest_web`, with no `WHERE` in the query:

```sql
SET app.seller_id = '500';
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT id, status, total_amount, placed_at FROM lab.mt_orders ORDER BY placed_at DESC LIMIT 20;
```

```
 Limit (actual time=0.016..0.099 rows=20.00 loops=1)
   Buffers: shared hit=23
   ->  Index Scan using mt_orders_seller_placed_idx on mt_orders (actual time=0.015..0.096 rows=20.00 loops=1)
         Index Cond: (seller_id = (NULLIF(current_setting('app.seller_id'::text, true), ''::text))::bigint)
```

`shop.current_seller_id()` disappeared. Because it's a one-expression `LANGUAGE sql` function marked `STABLE`, the planner **inlined** it, and the result is an ordinary **index condition**. The planner even uses the setting's current value to estimate rows, so MegaMart still gets its parallel sequential scan and seller 500 gets the index. Written as a PL/pgSQL function (`VOLATILE` unless you say otherwise), it would be a black box: called once per row, never an index condition.

### 10.2 …but the setting is read once per row

| `sum(total_amount)` for… | No RLS, `WHERE seller_id = 1` | RLS (inlined) | RLS + the query also says `WHERE seller_id = 1` |
|---|---|---|---|
| MegaMart (800,000 rows, parallel seq scan) | **72 ms** | **160 ms** | **87 ms** |
| Seller 500 (1,202 rows, bitmap scan) | 4.1 ms | 4.1 ms | 4.1 ms |
| Dashboard, 20 latest, seller 500 | 0.07 ms | 0.06 ms | — |

Index lookups don't care. But a sequential scan evaluates `current_setting()` for **every row it filters** (2 million calls). That's the 88 ms difference. When the query **also** has `WHERE seller_id = 1`, the planner turns the policy into a one-time check (`One-Time Filter: current_seller_id() = 1`) and filters on the constant.

So the best of both: **keep the explicit tenant filter in hot queries, and let RLS be the safety net**. RLS catches the query that forgot it. The query that didn't forget runs at full speed.

The popular tip "wrap it in `(SELECT …)`" doesn't help here:

```sql
USING (seller_id = (SELECT shop.current_seller_id()))    -- an InitPlan
```

```
 Bitmap Heap Scan on mt_orders (cost=47.93..5906.39 rows=2000 …) (actual … rows=800000.00 …)
   Recheck Cond: (seller_id = (InitPlan 1).col1)
 Execution Time: 222.277 ms
```

The value is computed once, but the planner **can't see it** when planning, so it guesses 2,000 rows (an "average" seller), picks a bitmap scan for MegaMart, and takes **222 ms**: worse than both. It's the same trap as the generic plan in Lesson 12.2. Keep tenant equality conditions inlinable.

### 10.3 Functions that don't depend on the row: wrap them

`seller_context_is_active()` contains an `EXISTS` subquery, so PostgreSQL **can't inline** it. Without the wrapper, the plan shows it as a per-row filter:

```
 Filter: (shop.seller_context_is_active() AND (seller_id = …))
```

That's one `EXISTS` query on `shop.sellers` **per row**:

| Restrictive policy on the 2M-row table | MegaMart `sum()` | Seller 500 `sum()` |
|---|---|---|
| `USING (shop.seller_context_is_active())` | **1,756 ms** | 12.7 ms |
| `USING ((SELECT shop.seller_context_is_active()))` | **181 ms** | 4.5 ms |

The result doesn't depend on the row, so wrapping it in `(SELECT …)` makes it an **InitPlan**, computed once per query:

```
 InitPlan 1
   ->  Result (actual time=0.399..0.400 rows=1.00 loops=1)
 ->  Bitmap Heap Scan on mt_orders …
       Filter: (InitPlan 1).col1
```

**Rule of thumb:** compare **columns** to an inlinable function directly (10.2). Wrap **row-independent** checks (roles, flags, "is this seller active", membership lookups) in `(SELECT …)`.

### 10.4 Non-leakproof operators can't use your index

A seller searches their products by attribute (Lesson 9.3's GIN index on `attributes jsonb_path_ops`). MegaMart has 200,000 products:

```sql
-- as shopnest_web, seller 1, policy USING (seller_id = shop.current_seller_id())
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT id, sku FROM lab.mt_products WHERE attributes @> '{"batch": 42}';
```

```
 Gather (actual time=5.349..29.744 rows=100.00 loops=1)
   ->  Parallel Bitmap Heap Scan on mt_products …
         Recheck Cond: (seller_id = (NULLIF(current_setting('app.seller_id'::text, true), ''::text))::bigint)
         Filter: (attributes @> '{"batch": 42}'::jsonb)
         Rows Removed by Filter: 66633
         ->  Bitmap Index Scan on mt_products_seller_idx (… rows=200000.00 …)
 Execution Time: 29.784 ms
```

The GIN index isn't used. It reads all 200,000 of MegaMart's products and filters them. Without RLS, the same search takes **0.56 ms** through the GIN index.

The reason is **leakproofness**. An operator's function might raise an error or a notice that reveals a value it was given (`ERROR: invalid input syntax: "<secret>"`). If PostgreSQL evaluated your condition **before** the policy, it could leak data from rows you aren't allowed to see. So with RLS, a user condition is evaluated **after** the policy, unless its function is marked `LEAKPROOF`:

```sql
SELECT proname, proleakproof FROM pg_proc
WHERE  proname IN ('int8eq', 'texteq', 'textlike', 'texticlike', 'jsonb_contains', 'range_overlaps', 'ts_match_vq');
```

```
    proname     | proleakproof
----------------+--------------
 int8eq         | t
 texteq         | t
 textlike       | f
 texticlike     | f
 jsonb_contains | f
 range_overlaps | f
 ts_match_vq    | f
```

`=` on integers and text is leakproof. `LIKE`, `ILIKE`, JSONB containment (`@>`), range overlap (`&&`) and full-text match (`@@`) are **not**. So under RLS they can't use GIN, GiST or trigram indexes. On small tenants you won't notice. On MegaMart, search becomes 50× slower.

Fixes, in order of preference:

1. **Check whether it matters.** For most sellers, the policy narrows the rows to a few hundred first, and filtering those is fast.
2. **A `SECURITY DEFINER` search function** that applies the tenant filter **itself**. It runs as the owner (no RLS), so the GIN index can be used:

   ```sql
   CREATE FUNCTION shop.search_products(p_filter jsonb)
   RETURNS TABLE (id bigint, sku text)
   LANGUAGE sql STABLE SECURITY DEFINER
   SET search_path = pg_catalog, pg_temp
   BEGIN ATOMIC
     SELECT p.id, p.sku FROM shop.products p
     WHERE  p.seller_id = shop.current_seller_id()     -- the function IS the security boundary now
     AND    p.attributes @> p_filter;
   END;
   ```

   MegaMart's search: **29 ms → 2.0 ms**, and with no context or another seller's id it returns nothing. This is section 8.3's "bypass", used deliberately and narrowly.
3. Don't `ALTER FUNCTION … LEAKPROOF` built-in functions. It needs a superuser, and you'd be promising that the function never reveals its input in an error, which is a security claim you can't verify.

---

## 11. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| The app connects as the table owner | Policies exist, nothing is filtered | A non-owner runtime role (13.1), or `FORCE ROW LEVEL SECURITY` |
| A role with `BYPASSRLS` or superuser runs the app | Same | Check `pg_roles`. Use policies for back-office roles |
| `ENABLE ROW LEVEL SECURITY` without policies for a role | That role sees 0 rows, `UPDATE 0` | Add the policy (it's closed by default, which is the safe direction) |
| Two permissive policies whose OR is too wide | One seller sees another's published products | Read a table's policies together. Narrow each with its context (`current_seller_id() IS NULL`) |
| `USING` without `WITH CHECK` on a writable policy | Rows can be inserted for, or moved to, another tenant | `FOR ALL … USING (x) WITH CHECK (x)` (when omitted, `WITH CHECK` copies `USING`, but write it out) |
| `SET` instead of `SET LOCAL` behind a pool | The next request runs with the previous user's context | `set_config(…, true)` inside a transaction, every request, both settings |
| `current_setting('app.seller_id')::bigint` without `missing_ok` and `nullif` | Errors in fresh sessions and after a reset (Q4) | `nullif(current_setting('app.seller_id', true), '')::bigint` |
| A view without `security_invoker` | The view shows every tenant | `WITH (security_invoker = true)` |
| A materialized view readable by the app | Every tenant's aggregates | Revoke, or filter through a function/view |
| A `SECURITY DEFINER` function without its own tenant check | Cross-tenant reads through the function | Filter on `current_seller_id()` inside, or `SECURITY INVOKER` |
| Child tables without RLS (`product_tags`) | FK checks let one tenant attach rows to another's data | RLS on children too, composite tenant FKs |
| A non-inlinable function per row in a policy | 10× slower scans | `(SELECT fn())` for row-independent checks |
| `(SELECT current_seller_id())` for the tenant equality | Bad estimates for big tenants | Compare the column to the inlinable function directly |
| Relying on RLS against SQL injection | `set_config()` in the injected SQL changes the tenant | Parameters (13.4). RLS is for honest bugs |

---

## 12. Exercises

**Q1.** Fix section 8.4: give `shop.product_tags` RLS so a seller can only tag (and untag) their **own** products, shoppers can read the tags of products they can see, and staff can read all tags.

**Q2.** The coverage query in section 8.5 lists `shop.archived_orders` without RLS. Who should be able to read archived orders? Write the policies. (Remember that `shopnest_jobs` inserts into it.)

**Q3.** River Loom's flash sales (`shop.flash_sales`, Lesson 6.4) have no `seller_id`. The storefront must show active flash sales for every published product, and a seller must manage only their own. Design the policies without adding a column.

**Q4.** A developer "simplifies" a policy to `USING (seller_id = current_setting('app.seller_id')::bigint)`. Predict what happens for (a) a brand-new connection that runs `SELECT count(*) FROM …` with no context, (b) a transaction with `SET LOCAL app.seller_id = '500'`, and (c) the same connection's next request, again with no context. Then test it.

**Q5.** ShopNest's support team wants a "view as seller" button to debug a seller's dashboard. One engineer proposes giving the support role `BYPASSRLS`. Propose something better.

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** Visibility follows the product (whose policies already decide what each context sees). Writes additionally require that the product belongs to **this** seller:

```sql
ALTER TABLE shop.product_tags ENABLE ROW LEVEL SECURITY;

CREATE POLICY product_tags_via_product ON shop.product_tags
    FOR ALL TO shopnest_web
    USING      (EXISTS (SELECT 1 FROM shop.products p WHERE p.id = product_tags.product_id))
    WITH CHECK (EXISTS (SELECT 1 FROM shop.products p
                        WHERE  p.id = product_tags.product_id
                        AND    p.seller_id = shop.current_seller_id()));

CREATE POLICY product_tags_staff_read ON shop.product_tags
    FOR SELECT TO shopnest_readonly USING (true);
```

As seller 2:

```
INSERT INTO shop.product_tags (product_id, tag_id) VALUES (21, 1);
ERROR:  new row violates row-level security policy for table "product_tags"

INSERT INTO shop.product_tags (product_id, tag_id) VALUES (19, 1);
INSERT 0 1
```

With no context, the storefront sees the tags of all published products (18 in the seed data). The `EXISTS` subquery on `shop.products` is itself filtered by the products policies, so the `USING` clause automatically means "a product you can see". The `WITH CHECK` adds `seller_id = current_seller_id()` because the storefront policy also makes products visible, and shoppers must not be able to tag. (Without a seller context, `current_seller_id()` is `NULL` and the check fails.) The foreign-key check still sees product 21, but the tag can no longer be written.

**A2.** The same audiences as `shop.orders`, minus shoppers (archived orders are history):

```sql
ALTER TABLE shop.archived_orders ENABLE ROW LEVEL SECURITY;

CREATE POLICY archived_orders_seller ON shop.archived_orders
    FOR SELECT TO shopnest_web
    USING (seller_id = shop.current_seller_id());
CREATE POLICY archived_orders_staff_read ON shop.archived_orders
    FOR SELECT TO shopnest_readonly USING (true);
CREATE POLICY archived_orders_jobs ON shop.archived_orders
    FOR ALL TO shopnest_jobs USING (true) WITH CHECK (true);
```

Without `archived_orders_jobs`, `CALL shop.archive_old_orders(…)` as `shopnest_jobs` would fail with `new row violates row-level security policy` on the first batch. That's a good thing to catch in the test suite, not in production at 2 AM. If customers should see archived orders on "My orders", add a `FOR SELECT` policy on `customer_id = shop.current_customer_id()` too.

**A3.** Follow the product, as in A1:

```sql
ALTER TABLE shop.flash_sales ENABLE ROW LEVEL SECURITY;

CREATE POLICY flash_sales_via_product ON shop.flash_sales
    FOR SELECT TO shopnest_web
    USING (EXISTS (SELECT 1 FROM shop.products p WHERE p.id = flash_sales.product_id));

CREATE POLICY flash_sales_seller_write ON shop.flash_sales
    FOR ALL TO shopnest_web
    USING      (EXISTS (SELECT 1 FROM shop.products p
                        WHERE p.id = flash_sales.product_id AND p.seller_id = shop.current_seller_id()))
    WITH CHECK (EXISTS (SELECT 1 FROM shop.products p
                        WHERE p.id = flash_sales.product_id AND p.seller_id = shop.current_seller_id()));
```

The first policy gives the storefront (and each seller, for their own products) read access. The second limits writes to the seller's own products. Remember they're OR-ed: for `SELECT`, both apply, which is fine because the second is narrower. The `EXISTS` runs per row, but it's an index lookup on `products_pkey`. Lesson 12.2's exercise A4 (a `seller_id` column with a composite foreign key) is the stronger design: a plain `seller_id = current_seller_id()` policy, plus a constraint that makes cross-tenant rows impossible even for the owner.

**A4.** Tested:

```
-- (a) new connection, no context
ERROR:  unrecognized configuration parameter "app.seller_id"

-- (b) SET LOCAL app.seller_id = '500'
 count
-------
  1202

-- (c) same connection, after the transaction
ERROR:  invalid input syntax for type bigint: ""
```

(a) Without `missing_ok = true`, `current_setting` raises an error for a setting that was never set. (c) After `SET LOCAL` ends, the setting still **exists** in that session, but its value is `''`, and `''::bigint` fails. The storefront would then work or fail depending on which pooled connection it gets. `nullif(current_setting('app.seller_id', true), '')::bigint` returns `NULL` in both cases, and `NULL` matches nothing. Errors are at least "closed", but random 500s on half the storefront requests aren't a security feature.

**A5.** `BYPASSRLS` gives the support role **every** row of **every** table, permanently, with no record of which seller they were looking at. Better: run "view as seller" through the normal API path as `shopnest_web`, with `app.seller_id` set to the seller being viewed, so it sees exactly what the seller sees and nothing more. Then:

- allow it only for staff with a support permission (checked by the app),
- make it read-only: a separate small role `shopnest_support` with only `SELECT` grants and `FOR SELECT` policies like `shopnest_web`'s,
- **log** each impersonation (who, which seller, when, ticket number), for example with `SET LOCAL app.user_id = 'support:rina'` so the audit trigger from Lesson 8.3 records it.

</details>

---

## Summary

- **RLS** adds a table's policies to every query by roles that are subject to it. **Enabling it denies everything** until a policy allows rows.
- `USING` decides which existing rows a command **sees** (others are silently skipped: `UPDATE 0`). `WITH CHECK` decides which rows it may **write** (others **fail**).
- **Superusers, `BYPASSRLS` roles and the table owner skip RLS.** ShopNest's API connects as the non-owner `shopnest_web` (13.1). `FORCE ROW LEVEL SECURITY` is for apps that must connect as the owner.
- **Migration 022**: seller policies on `products`, `orders`, `order_items` and `product_price_history`; `payments` through their order; storefront and "my orders" for shoppers; read-all for staff; cross-seller access for jobs; and a **restrictive** policy that shuts out suspended sellers.
- **Permissive policies are OR-ed.** A naive storefront policy showed Dhaka Crafts every seller's products. **Restrictive** policies are AND-ed, and alone they allow nothing.
- RLS doesn't reach **views** (use `security_invoker`), **materialized views**, **`SECURITY DEFINER` functions**, **constraint checks**, or **copies** of the data. And it's **not** an injection defense: `set_config()` changes the tenant.
- Performance: **inlinable `STABLE` SQL functions** keep indexes working (0.06 ms dashboards). Keep explicit tenant filters in hot queries (MegaMart 160 → 87 ms). Wrap **row-independent** checks in `(SELECT …)` (1,756 → 181 ms), but not the tenant equality (222 ms). Non-**leakproof** operators (`@>`, `LIKE`, `@@`) lose their indexes under RLS (0.56 → 29 ms). A narrow `SECURITY DEFINER` function fixes that (2.0 ms).

**Next:** [Lesson 13.3: pg_hba.conf, SSL & Secrets](3_pg_hba_ssl_secrets.md). Roles and policies decide what a connection may do. Next you'll decide who may connect at all: lock down `pg_hba.conf`, require TLS, and keep `shopnest_web`'s password out of the repository.
