# Lesson 16.1: PostgreSQL with Node.js

> **Level:** Production · **Time:** about 100 minutes · **Needs:** Lessons 7.1 (transactions), 11.2 (the conditional stock `UPDATE`), 11.4 (deadlocks), 12.2 (sellers, `app.seller_id`), 13.1 (`shopnest_web`'s grants), 13.2 (RLS), 13.4 (parameterized queries), 14.5 (`withRetry`, `public_id` idempotency), 15.2 (no startup options, `SET LOCAL`)

## What you'll learn

1. **node-postgres** (`pg`): `Client` vs `Pool`, and what it returns for ShopNest's types: `bigint` and `numeric` as **strings**, `price + price = "12.5012.50"`, and a delivery date that turns into the **day before** in JSON
2. The most common transaction bug in Node.js: **`pool.query('BEGIN')`**, and what it did to a pooled connection
3. A **`withTransaction`** helper: one connection, the RLS context with `set_config(…, true)`, `ROLLBACK` on error, retry on deadlock
4. ShopNest's **checkout endpoint** in Express: one order per seller, Lesson 11.2's stock check, money computed in SQL, **idempotent** with an `Idempotency-Key`
5. Measured under load: 50 customers and 10 lamps (exactly 10 sold), five double-clicks (one order), and **deadlocks** that also emptied the connection pool, until locks were taken in a fixed order
6. **Prisma** and **Drizzle** on the same database: what they generate, what they can't express, and a "natural" Prisma version that sold **50 lamps from a stock of 10**

> 🔄 This lesson adds **`migrations/025_checkouts.sql`** (section 6.1) and the API's **`src/db.js`**, **`src/checkout.js`** and **`src/server.js`** (sections 5–6). `db.js` replaces the versions from Lessons 14.3, 14.5 and 15.2 (section 9.1).
>
> 🧪 The lab runs in **Podman**; every `podman` command works with `docker` too. All output is from PostgreSQL 18.7, Node.js 22.24, `pg` 8.23.1, Express 5.3, Prisma 7.10.1 and Drizzle ORM 0.45.4.

---

## 1. The ShopNest problem

ShopNest's checkout endpoint was written in the first weeks and has grown by patches. A month of support tickets:

- "I clicked **Place order** twice and got charged twice." (Two orders, same cart, 400 ms apart.)
- "The confirmation says my vase costs **$1800**." (`"18.00"` multiplied as a string somewhere.)
- "My delivery date shows **one day early**." (Only for customers in Asia.)
- Every few days, an order from one seller contains another seller's item, and a customer's money is "missing": the order was created, the stock wasn't taken.
- Once a week, `checkout-api` connections pile up `idle in transaction` (Lesson 15.3's alert fires), and nobody can explain why.

Since then ShopNest has become a marketplace (Lesson 12.2) with row-level security (Lesson 13.2): a cart with products from two sellers must become **two orders**, each created inside that seller's context. This lesson rewrites checkout from the database outwards and tests every one of those tickets.

---

## 2. Lab setup

### 2.1 The database

The parts of ShopNest that checkout touches, as the earlier migrations built them: sellers, customers, products with `seller_id` and `stock`, orders with `public_id` and `total_amount`, order items with a generated `line_total`, Lesson 13.2's request-context functions and policies, and Lesson 13.1's grants (all condensed into one file, lab-only passwords):

```sql
-- lab161/schema.sql: the parts of ShopNest that checkout touches, as earlier lessons built them
-- (migrations 001–022, condensed; lab-only passwords). Run as postgres.
CREATE ROLE shopnest_app LOGIN PASSWORD 'app_pw';
CREATE ROLE shopnest_web LOGIN PASSWORD 'web_pw';
CREATE DATABASE shopnest_dev OWNER shopnest_app;
\c shopnest_dev
SET ROLE shopnest_app;
CREATE SCHEMA shop;
CREATE TABLE shop.sellers (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, slug text NOT NULL UNIQUE,
                           name text NOT NULL, status text NOT NULL DEFAULT 'active');
CREATE TABLE shop.customers (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, public_id uuid NOT NULL DEFAULT uuidv7() UNIQUE,
                             email text NOT NULL UNIQUE, full_name text NOT NULL, created_at timestamptz NOT NULL DEFAULT now());
CREATE TABLE shop.products (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  seller_id bigint NOT NULL DEFAULT nullif(current_setting('app.seller_id', true), '')::bigint REFERENCES shop.sellers,
  sku text NOT NULL, name text NOT NULL, price numeric(12,2) NOT NULL CHECK (price >= 0),
  stock integer NOT NULL DEFAULT 0 CONSTRAINT products_stock_chk CHECK (stock >= 0),
  is_published boolean NOT NULL DEFAULT false, deleted_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (seller_id, sku));
CREATE TABLE shop.orders (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  public_id uuid NOT NULL DEFAULT uuidv7() CONSTRAINT orders_public_id_key UNIQUE,
  seller_id bigint NOT NULL DEFAULT nullif(current_setting('app.seller_id', true), '')::bigint REFERENCES shop.sellers,
  customer_id bigint NOT NULL REFERENCES shop.customers,
  status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','paid','shipped','delivered','cancelled','refunded')),
  total_amount numeric(12,2) NOT NULL DEFAULT 0 CHECK (total_amount >= 0),
  currency text NOT NULL DEFAULT 'USD', placed_at timestamptz NOT NULL DEFAULT now(),
  created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now());
CREATE TABLE shop.order_items (
  order_id bigint NOT NULL REFERENCES shop.orders ON DELETE CASCADE,
  product_id bigint NOT NULL REFERENCES shop.products ON DELETE RESTRICT,
  seller_id bigint NOT NULL DEFAULT nullif(current_setting('app.seller_id', true), '')::bigint REFERENCES shop.sellers,
  quantity integer NOT NULL CHECK (quantity BETWEEN 1 AND 100),
  unit_price numeric(12,2) NOT NULL CHECK (unit_price >= 0),
  line_total numeric(12,2) GENERATED ALWAYS AS (quantity * unit_price) STORED,
  PRIMARY KEY (order_id, product_id));
-- Lesson 13.2's request context and policies (the ones checkout meets)
CREATE FUNCTION shop.current_seller_id() RETURNS bigint LANGUAGE sql STABLE PARALLEL SAFE
  RETURN nullif(current_setting('app.seller_id', true), '')::bigint;
CREATE FUNCTION shop.current_customer_id() RETURNS bigint LANGUAGE sql STABLE PARALLEL SAFE
  RETURN nullif(current_setting('app.customer_id', true), '')::bigint;
ALTER TABLE shop.products ENABLE ROW LEVEL SECURITY;
ALTER TABLE shop.orders ENABLE ROW LEVEL SECURITY;
ALTER TABLE shop.order_items ENABLE ROW LEVEL SECURITY;
CREATE POLICY products_seller ON shop.products FOR ALL TO shopnest_web
  USING (seller_id = shop.current_seller_id()) WITH CHECK (seller_id = shop.current_seller_id());
CREATE POLICY orders_seller ON shop.orders FOR ALL TO shopnest_web
  USING (seller_id = shop.current_seller_id()) WITH CHECK (seller_id = shop.current_seller_id());
CREATE POLICY order_items_seller ON shop.order_items FOR ALL TO shopnest_web
  USING (seller_id = shop.current_seller_id()) WITH CHECK (seller_id = shop.current_seller_id());
CREATE POLICY products_storefront ON shop.products FOR SELECT TO shopnest_web
  USING (shop.current_seller_id() IS NULL AND is_published AND deleted_at IS NULL);
CREATE POLICY orders_customer ON shop.orders FOR SELECT TO shopnest_web
  USING (customer_id = shop.current_customer_id());
CREATE POLICY order_items_customer ON shop.order_items FOR SELECT TO shopnest_web
  USING (EXISTS (SELECT 1 FROM shop.orders o WHERE o.id = order_items.order_id AND o.customer_id = shop.current_customer_id()));
-- Lesson 13.1's grants
GRANT USAGE ON SCHEMA shop TO shopnest_web;
GRANT SELECT ON shop.sellers TO shopnest_web;
GRANT SELECT, INSERT, UPDATE ON shop.customers TO shopnest_web;
GRANT SELECT, INSERT ON shop.products TO shopnest_web;
GRANT UPDATE (sku, name, price, stock, is_published, deleted_at) ON shop.products TO shopnest_web;
GRANT SELECT, INSERT ON shop.orders TO shopnest_web;
GRANT UPDATE (status) ON shop.orders TO shopnest_web;
GRANT SELECT, INSERT, UPDATE, DELETE ON shop.order_items TO shopnest_web;
GRANT EXECUTE ON FUNCTION shop.current_seller_id(), shop.current_customer_id() TO shopnest_web;
-- data: two sellers, a few products, two customers
INSERT INTO shop.sellers (slug, name) VALUES ('shopnest', 'ShopNest'), ('dhaka-crafts', 'Dhaka Crafts');
INSERT INTO shop.products (seller_id, sku, name, price, stock, is_published) VALUES
  (1, 'KIT-MUG-350', 'Ceramic Mug', 12.50, 120, true),
  (1, 'KIT-JAR-GLS', 'Glass Storage Jar', 7.50, 0, true),
  (2, 'DEC-VAS-JUT', 'Jute Vase', 18.00, 40, true),
  (2, 'LGT-PND-RTN', 'Rattan Pendant Lamp', 64.00, 10, true);
INSERT INTO shop.customers (email, full_name) VALUES ('rahim@mail.com', 'Rahim Uddin'), ('nadia@mail.com', 'Nadia Rahman');
```

```bash
mkdir -p lab161/api && cd lab161
podman network create --subnet 10.16.1.0/24 lab161net
podman run -d --name lab161db --network lab161net --ip 10.16.1.5 \
       -e POSTGRES_PASSWORD=postgres docker.io/library/postgres:18
podman exec -i lab161db psql -U postgres -q -v ON_ERROR_STOP=1 < schema.sql
```

### 2.2 Node.js

Node runs in a container too, with the project folder mounted:

```bash
cd api
podman run --rm -v "$PWD:/app:z" -w /app docker.io/library/node:22-alpine \
  sh -c 'npm init -y >/dev/null && npm pkg set type=module && npm install pg@8 express@5'
```

```
+-- express@5.3.0
`-- pg@8.23.1
```

**`:z`, lowercase.** On Fedora (SELinux), a bind mount needs a label. Lesson 1.2 used `:Z`, which labels the folder **private to one container**. In this lesson the API server and a test runner mount the same folder at the same time; with `:Z`, the second container's start relabeled the folder and the running API lost access to its own files:

```
Error: Cannot find module '../encodings'
Require stack:
- /app/node_modules/iconv-lite/lib/index.js
```

```bash
podman exec lab161api ls /app/node_modules/iconv-lite/
```

```
ls: /app/node_modules/iconv-lite/: Permission denied
```

`:z` gives a label that several containers can share.

---

## 3. node-postgres: the basics

`pg` has two ways to talk to PostgreSQL:

| | `new pg.Client()` | `new pg.Pool()` |
|---|---|---|
| Connections | One, opened with `connect()` | Up to `max`, opened on demand, reused |
| `query()` | On that connection | On **any** free connection, returned right after |
| For | Scripts, migrations, `LISTEN` (Lesson 16.4) | Servers: every request borrows and returns |

Every query uses **parameters** (`$1`, `$2`) for values, never string concatenation (Lesson 13.4). And `pool.query()` is fine for **one** statement. Section 5 shows why it's wrong for more than one.

### 3.1 What comes back: types

```js
// types.mjs: what node-postgres returns for ShopNest's column types (Lesson 16.1)
import pg from 'pg';
const client = new pg.Client({ connectionString: process.env.DATABASE_URL });
await client.connect();
const { rows: [p] } = await client.query(`
  SELECT id, price, stock, created_at, 9007199254740993::bigint AS big, count(*) OVER () AS n
  FROM shop.products WHERE sku = 'KIT-MUG-350'`);
for (const [k, v] of Object.entries(p)) console.log(k.padEnd(10), typeof v, JSON.stringify(v));
console.log('price + price =', p.price + p.price);
console.log('big =', p.big, ' Number(big) =', Number(p.big));
const { rows: [t] } = await client.query(`SELECT '2026-12-18 10:15:30.123456+06'::timestamptz AS ts, '2026-12-18'::date AS d`);
console.log('ts', t.ts.toISOString(), ' d', t.d.toString());
await client.end();
```

```bash
podman run --rm --network lab161net -v "$PWD:/app:ro,z" -w /app -e TZ=Asia/Dhaka \
  -e DATABASE_URL=postgresql://shopnest_app:app_pw@10.16.1.5/shopnest_dev \
  docker.io/library/node:22-alpine node types.mjs
```

```
id         string "1"
price      string "12.50"
stock      number 120
created_at object "2026-12-18T03:22:12.648Z"
big        string "9007199254740993"
n          string "1"
price + price = 12.5012.50
big = 9007199254740993  Number(big) = 9007199254740992
ts 2026-12-18T04:15:30.123Z  d Fri Dec 18 2026 00:00:00 GMT+0600 (Bangladesh Standard Time)
```

| PostgreSQL | `pg` returns | Why | The bug it causes |
|---|---|---|---|
| `integer` | `number` | Fits exactly | |
| `bigint` (all ShopNest IDs, `count(*)`) | **string** | A JS `number` is exact only up to 2⁵³ | `id === 1` is false; `Number()` silently rounds 9007199254740993 to …992 |
| `numeric` (prices, totals) | **string** | A JS `number` can't hold `0.10` exactly | `price + price` concatenates: **`"12.5012.50"`** |
| `timestamptz` | `Date` | | Microseconds are cut: `.123456` → `.123` |
| `date` | `Date` at **local** midnight | | See below |

The `date` one is the "delivery date one day early" ticket. The same query, serialized to JSON as Express does, with the server in three time zones:

```js
const { rows: [r] } = await c.query(`SELECT '2026-12-18'::date AS delivery_date`);
console.log(process.env.TZ.padEnd(16), JSON.stringify(r));
```

```
UTC              {"delivery_date":"2026-12-18T00:00:00.000Z"}
Asia/Dhaka       {"delivery_date":"2026-12-17T18:00:00.000Z"}
America/New_York {"delivery_date":"2026-12-18T05:00:00.000Z"}
```

A **calendar day** became an **instant** (midnight in the server's zone), and JSON writes instants in UTC: midnight in Dhaka is 18:00 the day before. The front end shows "December 17".

### 3.2 Decide types once

Section 5's `db.js` sets the rules for the whole app, before the pool is created:

```js
// bigint (int8): IDs and counts. Number is exact up to 2^53; refuse anything bigger instead of rounding it.
pg.types.setTypeParser(pg.types.builtins.INT8, (s) => {
  const n = Number(s);
  if (!Number.isSafeInteger(n)) throw new RangeError(`bigint ${s} doesn't fit in a JS number`);
  return n;
});
// numeric: money. Keep the exact decimal string; do arithmetic in SQL, never with JS floats.
// date: a calendar day, not an instant. Keep '2026-12-18' instead of a Date at local midnight.
pg.types.setTypeParser(pg.types.builtins.DATE, (s) => s);
```

- **`bigint` → `number`, with a check.** ShopNest's IDs will never reach 2⁵³ (9 quadrillion); if one ever did, an error beats a silently wrong ID. (The alternative, `BigInt`, can't be serialized by `JSON.stringify`: section 8.2.)
- **`numeric` stays a string.** Money is added up **in SQL** (`sum(quantity * unit_price)`), where `numeric` is exact. The API passes strings through to JSON; the front end formats them. If JS must calculate money, use integer cents or a decimal library, never `parseFloat`.
- **`date` stays a string.**

---

## 4. Transactions: the `pool.query('BEGIN')` bug

The checkout code from the first weeks:

```js
await pool.query('BEGIN');
await pool.query('INSERT INTO …');
await pool.query('ROLLBACK');     // or COMMIT
```

It looks like a transaction. Each `pool.query()` borrows **a** connection and returns it, and nothing says it's the same one. On a quiet test machine it usually is (the pool hands back the connection that was just returned), so the bug passes every test. Under load, with requests waiting for connections, it isn't:

```js
// pooltx2.mjs: which connection runs each statement? (Lesson 16.1)
import pg from 'pg';
const pool = new pg.Pool({ connectionString: process.env.DATABASE_URL, max: 3 });
pool.on('connect', (c) => c.on('notice', (n) => console.log(`   notice from server: ${n.message}`)));

let running = true;
const traffic = Array.from({ length: 8 }, async () => { while (running) await pool.query('SELECT pg_sleep(0.001)'); });

for (let i = 1; i <= 5; i++) {
  const r1 = await pool.query("BEGIN; SELECT pg_backend_pid() AS p");
  const r2 = await pool.query("INSERT INTO shop.customers (email, full_name) VALUES ($1, 'Should Not Exist') RETURNING pg_backend_pid() AS p", [`ghost${i}@mail.com`]);
  const r3 = await pool.query("ROLLBACK");
  console.log(`request ${i}: BEGIN on backend ${r1[1].rows[0].p}, INSERT on backend ${r2.rows[0].p}`);
}
running = false; await Promise.all(traffic);
const check = new pg.Client({ connectionString: process.env.DATABASE_URL }); await check.connect();
const { rows: st } = await check.query(`SELECT pid, state, left(query, 60) AS last_query FROM pg_stat_activity
  WHERE usename = current_user AND pid <> pg_backend_pid() ORDER BY pid`);
console.table(st);
await check.end(); await pool.end();
```

Eight other "requests" use a pool of three connections all the time, like a busy API server:

```
request 1: BEGIN on backend 116, INSERT on backend 116
request 2: BEGIN on backend 116, INSERT on backend 116
request 3: BEGIN on backend 116, INSERT on backend 116
   notice from server: there is no transaction in progress
request 4: BEGIN on backend 116, INSERT on backend 116
request 5: BEGIN on backend 117, INSERT on backend 117
┌─────────┬─────┬───────────────────────┬──────────────────────────┐
│ (index) │ pid │ state                 │ last_query               │
├─────────┼─────┼───────────────────────┼──────────────────────────┤
│ 0       │ 115 │ 'idle'                │ 'SELECT pg_sleep(0.001)' │
│ 1       │ 116 │ 'idle in transaction' │ 'SELECT pg_sleep(0.001)' │
│ 2       │ 117 │ 'idle'                │ 'SELECT pg_sleep(0.001)' │
└─────────┴─────┴───────────────────────┴──────────────────────────┘
```

Request 3's `ROLLBACK` ran on a **different** connection, which had no transaction (`there is no transaction in progress`). Backend 116 was left **inside request 3's transaction**, back in the pool. Request 4's `BEGIN` and `INSERT` then ran inside that leftover transaction, and so did other requests' queries (`last_query` is a traffic query, and the state is still `idle in transaction`). From here, whatever happens to backend 116 next (a `COMMIT` from any request, or a `ROLLBACK`) happens to all of that work together: one customer's failed checkout can commit, another's successful one can vanish. And the open transaction holds locks and vacuum's horizon (Lesson 15.3, section 3.4). That's the weekly `idle in transaction` alert.

The rule: **a transaction needs one connection, borrowed for its whole duration**: `pool.connect()`, all statements on that client, `release()` at the end.

---

## 5. `src/db.js`: the pool and `withTransaction`

```js
// db.js: the API's connection pool and transaction helper (Lesson 16.1)
import pg from 'pg';

// ---- 1. Types: decide once, for the whole app ----------------------------------------
// bigint (int8): IDs and counts. Number is exact up to 2^53; refuse anything bigger instead of rounding it.
pg.types.setTypeParser(pg.types.builtins.INT8, (s) => {
  const n = Number(s);
  if (!Number.isSafeInteger(n)) throw new RangeError(`bigint ${s} doesn't fit in a JS number`);
  return n;
});
// numeric: money. Keep the exact decimal string; do arithmetic in SQL, never with JS floats.
// date: a calendar day, not an instant. Keep '2026-12-18' instead of a Date at local midnight.
pg.types.setTypeParser(pg.types.builtins.DATE, (s) => s);

// ---- 2. The pool -------------------------------------------------------------------------
export const pool = new pg.Pool({
  connectionString: process.env.DATABASE_URL,     // local HAProxy → PgBouncer → primary (Lessons 14.5, 15.2)
  application_name: 'shopnest-api',               // shows up in pg_stat_activity and the logs (Lesson 15.3)
  max: 10,
  connectionTimeoutMillis: 2000,
  idleTimeoutMillis: 30_000,
});
pool.on('error', (err) => console.error('idle pool connection lost:', err.message));   // Lesson 14.5

// ---- 3. Transactions -----------------------------------------------------------------------
const RETRY = new Set(['40001', '40P01']);   // serialization failure, deadlock: the whole transaction may be retried

// Run fn(client) in one transaction on ONE connection, with the request context set inside it.
// fn must be safe to run again (idempotent): it may be retried after a deadlock.
export async function withTransaction(ctx, fn, { attempts = 3 } = {}) {
  for (let attempt = 1; ; attempt++) {
    const client = await pool.connect();
    let broken = false;
    try {
      await client.query('BEGIN');
      // Lesson 13.2's request context. set_config(…, true) = SET LOCAL: it ends with the transaction,
      // so it can't leak to the next request that gets this connection (Lesson 15.2, section 6.1).
      await client.query(`SELECT set_config('app.customer_id', $1, true), set_config('app.seller_id', $2, true)`,
                         [String(ctx.customerId ?? ''), String(ctx.sellerId ?? '')]);
      const result = await fn(client);
      await client.query('COMMIT');
      return result;
    } catch (err) {
      try { await client.query('ROLLBACK'); } catch { broken = true; }   // connection gone: don't reuse it
      if (RETRY.has(err.code) && attempt < attempts) {
        console.warn(`retrying after ${err.code} (attempt ${attempt})`);
        continue;
      }
      throw err;
    } finally {
      client.release(broken);       // true destroys the connection instead of returning it to the pool
    }
  }
}
```

The pieces, and where they come from:

- **One `client` for everything**, `release()` in `finally`, so even a thrown error returns the connection. A connection that can't even `ROLLBACK` is destroyed (`release(true)`), never returned to the pool broken.
- **The RLS context inside the transaction**, with `set_config(name, value, true)`, the function form of `SET LOCAL`. It can take parameters (`SET LOCAL app.customer_id = $1` can't) and it's undone at `COMMIT`/`ROLLBACK`: through PgBouncer's transaction pooling, a plain `SET` would leak to another customer's request (Lesson 15.2).
- **Retry on deadlock and serialization failure**: PostgreSQL rolled the transaction back, and running it again is correct, *if* the function is idempotent. Section 6 makes checkout idempotent.
- **No `statement_timeout` here**: through PgBouncer it can't be a connection option (Lesson 15.2, section 6.4); it's a role setting on `shopnest_web`.

---

## 6. The checkout

### 6.1 Migration 025: checkouts

A marketplace cart becomes **one order per seller**, so "this request was already processed" can't be a property of a single order (Lesson 14.5 used `orders.public_id` for single orders). A checkout gets its own row, keyed by the client's **`Idempotency-Key`**:

```sql
-- migrations/025_checkouts.sql
-- One row per checkout attempt, keyed by the client's Idempotency-Key (Lesson 16.1).
-- A marketplace cart becomes one order per seller; checkout_id ties them together,
-- and a repeated request with the same key returns the same orders instead of new ones.
CREATE TABLE shop.checkouts (
    id          uuid        PRIMARY KEY,                       -- the Idempotency-Key header
    customer_id bigint      NOT NULL REFERENCES shop.customers (id),
    created_at  timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE shop.orders ADD COLUMN checkout_id uuid REFERENCES shop.checkouts (id);
CREATE INDEX orders_checkout_id_idx ON shop.orders (checkout_id);

ALTER TABLE shop.checkouts ENABLE ROW LEVEL SECURITY;
CREATE POLICY checkouts_customer ON shop.checkouts
    FOR ALL TO shopnest_web
    USING      (customer_id = shop.current_customer_id())
    WITH CHECK (customer_id = shop.current_customer_id());
GRANT SELECT, INSERT ON shop.checkouts TO shopnest_web;
```

```bash
podman exec -i lab161db psql -U shopnest_app -d shopnest_dev -v ON_ERROR_STOP=1 -q < migrations/025_checkouts.sql
```

The browser (or mobile app) creates the key when the customer opens the checkout page, and sends the same key with every attempt to place that order, including retries after a timeout.

### 6.2 `src/checkout.js`

```js
// checkout.js: one cart → one order per seller, in one transaction (Lesson 16.1)
import { withTransaction } from './db.js';

export class CheckoutError extends Error {
  constructor(status, code, detail) { super(code); this.status = status; this.code = code; this.detail = detail; }
}

// items: [{ sku, quantity }]. Returns { checkoutId, replayed, orders: [{ publicId, seller, total, items }] }
export function checkout({ customerId, checkoutId, items }) {
  return withTransaction({ customerId }, async (db) => {
    // 1. Idempotency: the first request with this key creates the checkout row. A repeat (a double
    //    click, a retry after a timeout) finds it and gets the same orders back. A repeat that arrives
    //    while the first is still running waits here for its COMMIT.
    const created = await db.query(
      `INSERT INTO shop.checkouts (id, customer_id) VALUES ($1, $2)
       ON CONFLICT (id) DO NOTHING RETURNING id`, [checkoutId, customerId]);
    if (created.rowCount === 0) return { checkoutId, replayed: true, orders: await ordersOf(db, checkoutId) };

    // 2. The cart's products, as the shopper sees them (RLS: published, not deleted; Lesson 13.2).
    const skus = items.map((i) => i.sku);
    const { rows: products } = await db.query(
      `SELECT id, seller_id, sku FROM shop.products WHERE sku = ANY($1::text[])`, [skus]);
    const bySku = new Map(products.map((p) => [p.sku, p]));
    const unknown = skus.filter((s) => !bySku.has(s));
    if (unknown.length) throw new CheckoutError(422, 'unknown_products', unknown);

    // 3. Group by seller. Lock rows in one global order (seller, then product id) so two carts with
    //    the same products in a different order can't deadlock (Lesson 11.4).
    const lines = items.map((i) => ({ ...bySku.get(i.sku), quantity: i.quantity }));
    lines.sort((a, b) => a.seller_id - b.seller_id || a.id - b.id);
    const sellers = [...new Set(lines.map((l) => l.seller_id))];

    const orders = [];
    for (const sellerId of sellers.sort((a, b) => a - b)) {
      // 4. This seller's part runs in that seller's context: RLS lets the transaction update this
      //    seller's stock and create this seller's order, and nothing else.
      await db.query(`SELECT set_config('app.seller_id', $1, true)`, [String(sellerId)]);
      const mine = lines.filter((l) => l.seller_id === sellerId);

      // 5. Take the stock with Lesson 11.2's conditional UPDATE: no read-then-write race.
      //    The price comes from the locked row, so the customer pays the current price.
      const taken = [];
      for (const l of mine) {
        const { rows } = await db.query(
          `UPDATE shop.products SET stock = stock - $2
           WHERE id = $1 AND stock >= $2 RETURNING id, price`, [l.id, l.quantity]);
        if (rows.length === 0) throw new CheckoutError(409, 'out_of_stock', l.sku);
        taken.push({ ...l, unitPrice: rows[0].price });
      }

      // 6. The order, with its total computed by PostgreSQL in numeric (exact), not by JS floats.
      const { rows: [order] } = await db.query(
        `INSERT INTO shop.orders (customer_id, checkout_id, total_amount)
         SELECT $1, $2, sum(q * p) FROM unnest($3::int[], $4::numeric[]) AS t(q, p)
         RETURNING id, public_id, total_amount`,
        [customerId, checkoutId, taken.map((t) => t.quantity), taken.map((t) => t.unitPrice)]);
      await db.query(
        `INSERT INTO shop.order_items (order_id, product_id, quantity, unit_price)
         SELECT $1, * FROM unnest($2::bigint[], $3::int[], $4::numeric[])`,
        [order.id, taken.map((t) => t.id), taken.map((t) => t.quantity), taken.map((t) => t.unitPrice)]);
      orders.push({ publicId: order.public_id, seller: sellerId, total: order.total_amount,
                    items: taken.map((t) => ({ sku: t.sku, quantity: t.quantity, unitPrice: t.unitPrice })) });
    }
    await db.query(`SELECT set_config('app.seller_id', '', true)`);   // back to the shopper's context
    return { checkoutId, replayed: false, orders };
  });
}

async function ordersOf(db, checkoutId) {
  // The shopper's own orders (RLS: orders_customer), with their items
  const { rows } = await db.query(
    `SELECT o.public_id, o.seller_id, o.total_amount,
            json_agg(json_build_object('sku', p.sku, 'quantity', i.quantity, 'unitPrice', i.unit_price::text)   -- ::text: keep "12.50", not the JSON number 12.5
                     ORDER BY p.id) AS items
     FROM   shop.orders o
     JOIN   shop.order_items i ON i.order_id = o.id
     JOIN   shop.products p    ON p.id = i.product_id
     WHERE  o.checkout_id = $1
     GROUP  BY o.id ORDER BY o.seller_id`, [checkoutId]);
  return rows.map((r) => ({ publicId: r.public_id, seller: r.seller_id, total: r.total_amount, items: r.items }));
}
```

The design decisions, each answering a ticket from section 1:

| Step | Decision | Why |
|---|---|---|
| 1 | `INSERT … ON CONFLICT DO NOTHING` on the key, **first** | Double clicks: the second request finds the row and returns the first's orders. If it arrives while the first is still running, its `INSERT` **waits** for the first to commit, then sees the conflict |
| 2 | Read products in the shopper's context | RLS hides unpublished and deleted products (Lesson 13.2): the app doesn't need to repeat those filters |
| 3 | Sort by seller, then product ID | One lock order for everybody: no deadlocks (section 7.3) |
| 4 | `set_config('app.seller_id', …, true)` per seller | Each order and its stock change happen in that seller's context. Its `WITH CHECK` makes a mixed-seller order impossible: the "another seller's item" ticket |
| 5 | `UPDATE … WHERE stock >= $2 RETURNING price` | No overselling (Lesson 11.2); the price is read from the row the transaction now holds locked |
| 6 | `sum(q * p)` in SQL, `numeric[]` parameters | Money stays exact `numeric` from the database and back. JS never adds prices |
| all | One transaction | Out of stock on the second seller's item rolls back the first seller's order too: no "order created, stock not taken" |

`seller_id` isn't in any `INSERT`: the column default (`current_setting('app.seller_id')`, migration 019) fills it from the context, and RLS checks it.

The first version of step 5 also set `updated_at = now()`, and every checkout failed:

```
error: permission denied for table products
  code: '42501',
```

Lesson 13.1 granted `shopnest_web` `UPDATE` on specific **columns** of `products`, and `updated_at` isn't one of them: Lesson 8.3's trigger maintains it. Column grants are doing their job: the API can't change what it has no business changing.

The `ordersOf` query had a subtler bug: without `::text`, `json_build_object` turned `unit_price` into a JSON **number**, `pg` parsed it as `12.5`, and replayed checkouts returned `"unitPrice": 12.5` while new ones returned `"12.50"`. Anything that converts `numeric` to JSON inside SQL needs the cast.

### 6.3 `src/server.js`

```js
// server.js: the ShopNest API's checkout endpoint (Lesson 16.1)
import express from 'express';
import { pool } from './db.js';
import { checkout, CheckoutError } from './checkout.js';

const app = express();
app.use(express.json({ limit: '50kb' }));
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

app.post('/api/checkout', async (req, res, next) => {
  const customerId = Number(req.header('x-customer-id'));   // lab stand-in for the logged-in session
  const checkoutId = req.header('idempotency-key');
  const items = req.body?.items;
  if (!Number.isSafeInteger(customerId) || customerId <= 0) return res.status(401).json({ error: 'not_logged_in' });
  if (!UUID.test(checkoutId ?? '')) return res.status(400).json({ error: 'idempotency_key_required' });
  if (!Array.isArray(items) || items.length === 0 || items.length > 50 ||
      !items.every((i) => typeof i?.sku === 'string' && Number.isInteger(i?.quantity) && i.quantity >= 1 && i.quantity <= 100))
    return res.status(400).json({ error: 'invalid_cart' });
  try {
    const result = await checkout({ customerId, checkoutId, items });
    res.status(result.replayed ? 200 : 201).json(result);
  } catch (err) { next(err); }
});

// One place that turns errors into HTTP answers. Never send err.message from the database to the client.
app.use((err, req, res, next) => {
  if (err instanceof CheckoutError) return res.status(err.status).json({ error: err.code, detail: err.detail });
  if (err.code === '40001' || err.code === '40P01') return res.status(503).json({ error: 'conflict_try_again' }); // retried 3 times already
  if (err.code === '57014') return res.status(503).json({ error: 'timeout' });               // statement_timeout
  if (/timeout exceeded when trying to connect/.test(err.message)) return res.status(503).json({ error: 'pool_exhausted' }); // no free connection in 2 s
  console.error(err);
  res.status(500).json({ error: 'internal' });
});

const server = app.listen(3000, () => console.log('listening on :3000'));
// Graceful shutdown: finish running requests, then close the pool's connections cleanly.
process.on('SIGTERM', () => server.close(() => pool.end().then(() => process.exit(0))));
```

The `x-customer-id` header stands in for the logged-in session, which the real API takes from its auth middleware, **never** from the client. Validation happens before any connection is borrowed: a malformed cart costs no database time. The error handler maps database errors to HTTP answers in one place and never forwards PostgreSQL's message (it can reveal table and constraint names, Lesson 13.4).

```bash
podman run -d --name lab161api --network lab161net --ip 10.16.1.10 -v "$PWD:/app:ro,z" -w /app \
  -e DATABASE_URL=postgresql://shopnest_web:web_pw@10.16.1.5/shopnest_dev \
  docker.io/library/node:22-alpine node server.js
```

### 6.4 Three requests

A helper that posts a cart:

```sh
#!/bin/sh
# req.sh <customer> <idempotency-key> <json-body>
curl -s -w '  → HTTP %{http_code}\n' -X POST http://10.16.1.10:3000/api/checkout \
  -H 'content-type: application/json' -H "x-customer-id: $1" -H "idempotency-key: $2" -d "$3"
```

**A. A cart with two sellers' products:**

```bash
./req.sh 1 0193f2a1-0000-7000-8000-000000000001 \
  '{"items":[{"sku":"KIT-MUG-350","quantity":2},{"sku":"DEC-VAS-JUT","quantity":1}]}'
```

```json
{
  "checkoutId": "0193f2a1-0000-7000-8000-000000000001",
  "replayed": false,
  "orders": [
    { "publicId": "01a2872e-6048-7b5f-98ba-9bee32518a8a", "seller": 1, "total": "25.00",
      "items": [ { "sku": "KIT-MUG-350", "quantity": 2, "unitPrice": "12.50" } ] },
    { "publicId": "01a2872e-604b-7e2d-8a5b-7fa7375d2e9a", "seller": 2, "total": "18.00",
      "items": [ { "sku": "DEC-VAS-JUT", "quantity": 1, "unitPrice": "18.00" } ] }
  ]
}
→ HTTP 201
```

Two orders, one per seller, money as exact strings.

**B. One item out of stock** (the glass jar has 0):

```bash
./req.sh 1 0193f2a1-0000-7000-8000-000000000002 \
  '{"items":[{"sku":"KIT-MUG-350","quantity":2},{"sku":"KIT-JAR-GLS","quantity":1}]}'
```

```
{"error":"out_of_stock","detail":"KIT-JAR-GLS"}  → HTTP 409
```

```
KIT-MUG-350|118
KIT-JAR-GLS|0
DEC-VAS-JUT|39
LGT-PND-RTN|10
```

The mugs are at 118: A took two, B's two were given back by the `ROLLBACK`. Still 2 orders in total.

**C. A's request again, same key** (the customer's browser retried after a timeout):

```
{"checkoutId":"0193f2a1-0000-7000-8000-000000000001","replayed":true,"orders":[{"publicId":"01a2872e-6048-7b5f-98ba-9bee32518a8a","seller":1,"total":"25.00","items":[{"sku":"KIT-MUG-350","quantity":2,"unitPrice":"12.50"}]},{"publicId":"01a2872e-604b-7e2d-8a5b-7fa7375d2e9a","seller":2,"total":"18.00","items":[{"sku":"DEC-VAS-JUT","quantity":1,"unitPrice":"18.00"}]}]}  → HTTP 200
```

The same two orders, `200` instead of `201`, stock still 118 and 39.

---

## 7. Under load

### 7.1 50 customers, 10 lamps

```js
// rush.mjs: 50 customers buy the last 10 lamps at once; one customer double-clicks 5 times (Lesson 16.1)
import { randomUUID } from 'node:crypto';
const post = (customer, key, items) => fetch('http://10.16.1.10:3000/api/checkout', {
  method: 'POST', headers: { 'content-type': 'application/json', 'x-customer-id': String(customer), 'idempotency-key': key },
  body: JSON.stringify({ items }) }).then(async (r) => ({ status: r.status, body: await r.json() }));

const lamp = [{ sku: 'LGT-PND-RTN', quantity: 1 }];
const customers = process.env.CUSTOMERS.split(',').map(Number);           // 50 real customer IDs
const results = await Promise.all(customers.map((c) => post(c, randomUUID(), lamp)));
const tally = {};
for (const r of results) { const k = `${r.status} ${r.body.error ?? 'created'}`; tally[k] = (tally[k] ?? 0) + 1; }
console.log('50 customers, 10 lamps:', tally);

const key = randomUUID();
const clicks = await Promise.all(Array.from({ length: 5 }, () => post(2, key, [{ sku: 'DEC-VAS-JUT', quantity: 1 }])));
console.log('5 clicks, one key:', clicks.map((c) => `${c.status} ${c.body.orders?.[0]?.publicId ?? c.body.error}`));
```

```bash
podman exec lab161db psql -U postgres -d shopnest_dev -c \
  "INSERT INTO shop.customers (email, full_name) SELECT 'c' || g || '@mail.com', 'Customer ' || g FROM generate_series(3, 52) g"
CUSTOMERS=$(podman exec lab161db psql -U postgres -d shopnest_dev -Atc \
  "SELECT string_agg(id::text, ',' ORDER BY id) FROM shop.customers WHERE email LIKE 'c%@mail.com'")
podman run --rm --network lab161net -v "$PWD:/app:ro,z" -w /app -e CUSTOMERS=$CUSTOMERS \
  docker.io/library/node:22-alpine node rush.mjs
```

```
50 customers, 10 lamps: { '201 created': 10, '409 out_of_stock': 40 }
5 clicks, one key: [
  '201 01a2872e-e2d5-71fa-a684-1a8787cd7bb6',
  '200 01a2872e-e2d5-71fa-a684-1a8787cd7bb6',
  '200 01a2872e-e2d5-71fa-a684-1a8787cd7bb6',
  '200 01a2872e-e2d5-71fa-a684-1a8787cd7bb6',
  '200 01a2872e-e2d5-71fa-a684-1a8787cd7bb6'
]
```

```
LGT-PND-RTN|0
10 lamp orders
```

**Exactly ten sold**, forty clear `409`s, stock at 0. And five simultaneous clicks with one key: **one** order, four `200`s returning it. The four waited on the first's uncommitted `checkouts` row, then found it.

(The customer IDs come from the table, not from "3 to 52": the first version of this script assumed that, and 46 checkouts failed with `violates foreign key constraint "checkouts_customer_id_fkey"`. Section 4's rolled-back inserts had used up sequence values. Lesson 11.7 again: IDs have gaps.)

### 7.2 Deadlocks, and an empty pool

Without step 3's sort, each cart locks its products in the order the customer added them. 100 carts, half "vase then lamp", half "lamp then vase", all at once:

```js
// deadlock.mjs: 100 carts with the same two products, half in each order (Lesson 16.1)
const vaseLamp = [{ sku: 'DEC-VAS-JUT', quantity: 1 }, { sku: 'LGT-PND-RTN', quantity: 1 }];
const lampVase = [{ sku: 'LGT-PND-RTN', quantity: 1 }, { sku: 'DEC-VAS-JUT', quantity: 1 }];
const results = await Promise.all(Array.from({ length: 100 }, (_, i) => post(customers[i % 50], i % 2 ? vaseLamp : lampVase)));
```

| Lock order | Created | `503 conflict_try_again` | `503 pool_exhausted` | Retries logged |
|---|---|---|---|---|
| As added to the cart | **4** | 9 | **87** | 21 (12 first, 9 second) |
| Sorted (step 3) | **100** | 0 | 0 | 0 |

PostgreSQL's log, for one of them:

```
ERROR:  deadlock detected
DETAIL:  Process 173 waits for ShareLock on transaction 960; blocked by process 167.
	Process 167 waits for ShareLock on transaction 962; blocked by process 170.
	Process 170 waits for ExclusiveLock on tuple (0,27) of relation 16423 of database 16386; blocked by process 173.
```

The deadlocks themselves were handled as designed: PostgreSQL detected them, `withTransaction` retried, and 9 requests gave up after three attempts. The bigger damage was **87 requests that never reached the database**: PostgreSQL only checks for a deadlock after `deadlock_timeout` (1 s), and for that second both transactions hold a pooled connection while waiting. With 10 connections and a steady flow of deadlocks, every connection was waiting, and new requests timed out after `connectionTimeoutMillis` (2 s). A lock-order bug looks like a capacity problem from the outside.

Sorted, all 100 succeeded: when everyone locks the vase before the lamp, the second transaction simply waits for the first to commit.

---

## 8. ORMs: Prisma and Drizzle

ShopNest's migrations are SQL files (`migrations/001…025`), and the database enforces the rules: constraints, RLS, column grants, triggers. Any ORM must work **with** that database, not generate its own.

### 8.1 Prisma: introspecting ShopNest

Prisma 7 with its PostgreSQL driver adapter (npm's `latest` tag pointed at a Prisma 8 release candidate when this was written; pin the version):

```bash
npm install prisma@7.10.1 @prisma/client@7.10.1 @prisma/adapter-pg@7.10.1
```

```ts
// prisma.config.ts (Prisma 7)
import { defineConfig } from 'prisma/config';
export default defineConfig({
  schema: 'prisma/schema.prisma',
  datasource: { url: process.env.DATABASE_URL },
});
```

```prisma
// prisma/schema.prisma, before introspection
generator client {
  provider = "prisma-client"
  output   = "../generated/prisma"
}

datasource db {
  provider = "postgresql"
  schemas  = ["shop"]
}
```

`prisma db pull` reads the existing tables into Prisma models (as the owner, who can see everything):

```
✔ Introspected 6 models and wrote them into prisma/schema.prisma in 72ms

*** WARNING ***

These tables contain row level security, which is not yet fully supported. Read more: https://pris.ly/d/row-level-security
  - "checkouts"
  - "order_items"
  - "orders"
  - "products"

These constraints are not supported by Prisma Client, because Prisma currently does not fully support check constraints. Read more: https://pris.ly/d/check-constraints
  - Model: "order_items", constraint: "order_items_quantity_check"
  - Model: "order_items", constraint: "order_items_unit_price_check"
  - Model: "orders", constraint: "orders_status_check"
  - Model: "orders", constraint: "orders_total_amount_check"
  - Model: "products", constraint: "products_price_check"
  - Model: "products", constraint: "products_stock_chk"
```

The constraints and policies still work (they're in the database); Prisma just doesn't know about them, so `prisma migrate` must never be allowed to manage this schema: it would generate migrations without them. Keep SQL migrations as the source of truth and use `db pull` to refresh the models. The model for `orders`:

```prisma
model orders {
  id           BigInt        @id @default(autoincrement())
  public_id    String        @unique @default(dbgenerated("uuidv7()")) @db.Uuid
  seller_id    BigInt        @default(dbgenerated("(NULLIF(current_setting('app.seller_id'::text, true), ''::text))::bigint"))
  customer_id  BigInt
  status       String        @default("pending")
  total_amount Decimal       @default(0) @db.Decimal(12, 2)
  …
```

### 8.2 Prisma: types, the "natural" checkout, and RLS

```ts
// prisma_test.ts: ShopNest's checkout concerns in Prisma 7 (Lesson 16.1)
import { PrismaClient } from './generated/prisma/client.ts';
import { PrismaPg } from '@prisma/adapter-pg';

const prisma = new PrismaClient({ adapter: new PrismaPg({ connectionString: process.env.DATABASE_URL, max: 10 }) });
const LAMP = 'LGT-PND-RTN';

// 1. Types
const p = await prisma.products.findFirst({ where: { sku: 'KIT-MUG-350' } });
console.log('id:', typeof p!.id, p!.id, '| price:', p!.price.constructor.name, p!.price.toString(), '| price JSON:', JSON.stringify(p!.price));
try { JSON.stringify(p); } catch (e) { console.log('JSON.stringify(product):', (e as Error).message); }

// a helper: a transaction in a seller's context (Lesson 13.2), as Prisma sees it
const inSeller = <T>(sellerId: number, fn: (tx: any) => Promise<T>) =>
  prisma.$transaction(async (tx) => {
    await tx.$queryRaw`SELECT set_config('app.seller_id', ${String(sellerId)}, true)`;
    return fn(tx);
  });

const reset = () => inSeller(2, (tx) => tx.products.updateMany({ where: { sku: LAMP }, data: { stock: 10 } }));
const rush = async (label: string, buyOne: () => Promise<boolean>) => {
  await reset();
  const ok = (await Promise.all(Array.from({ length: 50 }, () => buyOne().catch(() => false)))).filter(Boolean).length;
  const stock = await inSeller(2, (tx) => tx.products.findFirst({ where: { sku: LAMP }, select: { stock: true } }));
  console.log(`${label}: ${ok} sold, stock now ${stock.stock}`);
};

// 2. The "natural" ORM version: read, check in JS, write
await rush('read-check-write', () => inSeller(2, async (tx) => {
  const lamp = await tx.products.findFirst({ where: { sku: LAMP } });
  if (lamp.stock < 1) return false;
  await tx.products.update({ where: { id: lamp.id }, data: { stock: lamp.stock - 1 } });
  return true;
}));

// 3. The conditional update, Prisma style
await rush('updateMany where stock >= 1', () => inSeller(2, async (tx) => {
  const { count } = await tx.products.updateMany({ where: { sku: LAMP, stock: { gte: 1 } }, data: { stock: { decrement: 1 } } });
  return count === 1;
}));

// 4. Without the seller context, RLS hides the row: no error, nothing updated
const { count } = await prisma.products.updateMany({ where: { sku: LAMP }, data: { stock: { decrement: 1 } } });
console.log('updateMany outside a seller context:', count, 'rows');
await prisma.$disconnect();
```

```bash
podman run --rm --network lab161net -v "$PWD:/app:z" -w /app \
  -e DATABASE_URL=postgresql://shopnest_web:web_pw@10.16.1.5/shopnest_dev \
  docker.io/library/node:22-alpine node prisma_test.ts
```

(Node 22 runs TypeScript files directly by stripping the types.)

```
id: bigint 1n | price: Decimal2 12.5 | price JSON: "12.5"
JSON.stringify(product): Do not know how to serialize a BigInt
read-check-write: 50 sold, stock now 0
updateMany where stock >= 1: 10 sold, stock now 0
updateMany outside a seller context: 0 rows
```

- **Types.** `bigint` becomes a JS `BigInt` (exact, but `JSON.stringify` refuses it, so every API response needs a serializer), and `numeric` becomes a `Decimal` object, whose JSON drops the trailing zero (`"12.5"`).
- **The natural version oversold: 50 lamps sold from a stock of 10.** Read the row, check `stock >= 1` in JS, write `stock - 1`: every one of the 50 transactions read `stock = 10`, wrote `9`, and committed. Being inside `$transaction` didn't help: at Read Committed (the default, Lesson 11.2), a transaction doesn't stop others from reading the same row. This is the code an ORM's API invites, and it's wrong.
- **`updateMany` with a condition** is Lesson 11.2's conditional `UPDATE`, and sold exactly 10. But it returns only a **count**, not the locked row's price; for that, use `$queryRaw` with `UPDATE … RETURNING`, or a separate read after the update (the row is locked by then).
- **RLS is invisible.** Outside a seller context the `updateMany` updated **0 rows**, without an error: the policy hid the row. Any Prisma code that touches tenant tables must set the context inside the same `$transaction` (interactive transactions run on one connection, like `withTransaction`). Note Prisma's interactive transactions have their own limits (`maxWait` 2 s to get a connection, `timeout` 5 s by default).

### 8.3 Drizzle

Drizzle is a thinner layer: TypeScript (or JS) table definitions, a query builder that looks like SQL, and node-postgres underneath:

```js
// drizzle_test.mjs: the checkout's stock step in Drizzle (Lesson 16.1)
import pg from 'pg';
import { drizzle } from 'drizzle-orm/node-postgres';
import { pgSchema, bigint, text, numeric, integer, boolean, timestamp } from 'drizzle-orm/pg-core';
import { sql, eq, and, gte } from 'drizzle-orm';

// The schema, written by hand to match the SQL migrations (Drizzle can also generate it: drizzle-kit pull)
const shop = pgSchema('shop');
export const products = shop.table('products', {
  id:          bigint('id', { mode: 'number' }).primaryKey().generatedAlwaysAsIdentity(),
  sellerId:    bigint('seller_id', { mode: 'number' }).notNull(),
  sku:         text('sku').notNull(),
  name:        text('name').notNull(),
  price:       numeric('price', { precision: 12, scale: 2 }).notNull(),   // string in JS
  stock:       integer('stock').notNull(),
  isPublished: boolean('is_published').notNull(),
  deletedAt:   timestamp('deleted_at', { withTimezone: true }),
});

const pool = new pg.Pool({ connectionString: process.env.DATABASE_URL, max: 10 });
const db = drizzle(pool);

const inSeller = (sellerId, fn) => db.transaction(async (tx) => {
  await tx.execute(sql`SELECT set_config('app.seller_id', ${String(sellerId)}, true)`);
  return fn(tx);
});

const [mug] = await inSeller(1, (tx) => tx.select().from(products).where(eq(products.sku, 'KIT-MUG-350')));
console.log('types:', typeof mug.id, mug.id, '| price', typeof mug.price, mug.price, '| JSON:', JSON.stringify({ id: mug.id, price: mug.price }));

await inSeller(2, (tx) => tx.update(products).set({ stock: 10 }).where(eq(products.sku, 'LGT-PND-RTN')));
const sold = (await Promise.all(Array.from({ length: 50 }, () => inSeller(2, async (tx) => {
  const rows = await tx.update(products)
    .set({ stock: sql`${products.stock} - 1` })
    .where(and(eq(products.sku, 'LGT-PND-RTN'), gte(products.stock, 1)))
    .returning({ id: products.id, price: products.price });
  return rows.length === 1;
})))).filter(Boolean).length;
const [lamp] = await inSeller(2, (tx) => tx.select({ stock: products.stock }).from(products).where(eq(products.sku, 'LGT-PND-RTN')));
console.log(`conditional update with returning(): ${sold} sold, stock now ${lamp.stock}`);
console.log('the SQL it sends:', db.update(products).set({ stock: sql`${products.stock} - 1` })
  .where(and(eq(products.sku, 'LGT-PND-RTN'), gte(products.stock, 1))).returning({ id: products.id, price: products.price }).toSQL().sql);
await pool.end();
```

```
types: number 1 | price string 12.50 | JSON: {"id":1,"price":"12.50"}
conditional update with returning(): 10 sold, stock now 0
the SQL it sends: update "shop"."products" set "stock" = "shop"."products"."stock" - 1 where ("shop"."products"."sku" = $1 and "shop"."products"."stock" >= $2) returning "id", "price"
```

The types are the ones section 3.2 chose (`bigint` as `number`, `numeric` as a string), the conditional update with `RETURNING` is expressible directly and sold exactly 10, and `toSQL()` shows the SQL it sends, which is the SQL from section 6.2.

### 8.4 Which one

| | `pg` + SQL | Drizzle | Prisma |
|---|---|---|---|
| Schema source | SQL migrations | SQL migrations; TS table definitions (by hand or `drizzle-kit pull`) | `schema.prisma` (`db pull` from SQL migrations) |
| Type safety | None by itself (add types by hand) | Yes, from the table definitions | Yes, generated |
| Conditional `UPDATE … RETURNING` | Yes | Yes | `updateMany` (count only) or raw SQL |
| RLS context | `set_config` in the transaction | Same, `tx.execute(sql…)` | Same, `$queryRaw` in `$transaction` |
| `bigint` / `numeric` | Your choice (section 3.2) | `mode: 'number'` / string | `BigInt` / `Decimal` (serializers needed) |
| CHECK constraints, policies, triggers | Native | Native SQL | Not modeled (warnings) |
| Footprint | 1 package | ORM package + `pg` | CLI + client + adapter, generated code (341 MB of `node_modules` in the lab) |

ShopNest's choice: **`pg` and SQL for checkout and other critical paths** (every statement is visible and reviewed, as above), and **Drizzle** where a typed query builder saves work: admin screens, reports, seller dashboards. Whatever the tool, the rules are the same: one transaction on one connection, the context with `set_config(…, true)`, conditional updates instead of read-check-write, money in SQL, and SQL migrations as the source of truth.

---

## 9. Apply it to ShopNest

### 9.1 `src/db.js`, merged

The API has had a `db.js` since Lesson 14.3. The production version combines all of them:

| From | Keeps |
|---|---|
| 14.3 | `replicaPool`, `readQuery`, `readAfter(lsn)` for reads from replicas |
| 14.5 | `isRetryable()` for connection errors during failover (`57P01`, `57P03`, `25006`, `08xxx`, dropped connections): merge it into `withTransaction`'s retry set, next to `40001`/`40P01` |
| 15.2 | No startup options; `pool.max` small per process; PgBouncer's `query_wait_timeout` treated as retryable |
| 16.1 | Type parsers, `application_name`, `withTransaction` with `set_config(…, true)` |

One retry loop, not two: a transaction that failed because of a failover or a deadlock is retried the same way, and checkout's idempotency key makes every retry safe.

### 9.2 Tests that belong in CI

The lab's scripts become integration tests, run against a real PostgreSQL in CI (a service container), never against mocks:

- Section 6.4's A, B, C: two sellers; out of stock rolls back everything; replay returns the same orders.
- Section 7.1: N customers, fewer items than customers: exactly `stock` sold, never negative.
- Five parallel requests with one key: one order.
- Section 7.2 with sorting: no deadlocks.
- A type test: an order total like `0.10 + 0.20` comes back as `"0.30"`, and a `date` column as `"2026-12-18"`.

### 9.3 Clean up the lab

```bash
podman rm -f -v lab161api lab161db     # -v: also the anonymous volume with the database files
podman network rm lab161net
```

---

## 10. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| `pool.query('BEGIN')` … `pool.query('COMMIT')` | Statements on different connections; a pooled connection left `idle in transaction`; other requests' work inside it | `pool.connect()`, one client, `release()` in `finally` |
| Not releasing a client on error | The pool runs dry; `timeout exceeded when trying to connect` | `try … finally { client.release() }` |
| `release()` of a broken connection | The next request gets a dead connection | `release(true)` after a failed `ROLLBACK` |
| Adding `numeric` strings in JS | `"12.50" + "12.50"` = `"12.5012.50"` | Money in SQL; or integer cents |
| `parseFloat` on prices | `0.1 + 0.2 = 0.30000000000000004` | Same |
| Default `bigint` handling | IDs are strings (`id === 1` false), or rounded if converted carelessly | One type parser with a safe-integer check |
| Default `date` handling | Dates one day off in JSON for time zones ahead of UTC | Parse `date` as a string |
| `json_build_object` with `numeric` | `12.50` becomes the JSON number `12.5` | `::text` |
| `SET app.seller_id` (session) per request | Context leaks to the next request on that connection (through PgBouncer, to another customer's) | `set_config(…, true)` inside the transaction |
| Read stock, check in JS, write `stock - n` | **Overselling** (50 sold from 10 in the lab) | Conditional `UPDATE … WHERE stock >= n` |
| Locking rows in cart order | Deadlocks, then an exhausted pool | One global lock order |
| No idempotency key | Double clicks create double orders | A key per checkout, `ON CONFLICT DO NOTHING` first |
| Sending `err.message` to the client | Table and constraint names leak (Lesson 13.4) | Map errors to codes in one handler |
| `prisma migrate` on a SQL-managed schema | Constraints, policies, triggers missing from the generated migrations | SQL migrations; `db pull` for models |
| ORM code that ignores RLS | Updates affect 0 rows, silently | Set the context inside the ORM's transaction |
| `:Z` on a folder shared by two containers | `Permission denied`, "Cannot find module" | `:z` |

---

## 11. Exercises

**Q1.** Add `GET /api/orders/:publicId` for the logged-in customer. Which context does it set, which RLS policy lets it see the order, and what does it return for another customer's order? Make sure a malformed `publicId` gives `400`, not `500`.

**Q2.** Make checkout reject a cart whose total is above $5,000, computed in SQL, without taking any stock first. Where in the transaction does the check go, and why not after the orders are created?

**Q3.** A colleague "simplifies" step 1 of checkout to: `SELECT 1 FROM shop.checkouts WHERE id = $1`; if found, return the old orders; else continue and `INSERT` the checkout at the end. Describe exactly what happens with two simultaneous clicks.

**Q4.** `withTransaction` retries the whole transaction on `40P01`. Which statements in checkout can fail with a deadlock error, and which can't? Why is retrying from `BEGIN` safe for all of them? And what changes if checkout had **no** idempotency key and the connection dropped while `COMMIT` was running?

**Q5.** Write the Prisma version of step 5 (take stock, get the price of the locked row) in a way that's correct under concurrency, with `$queryRaw`. What type do you get back for `price`, and how do you pass it on to the order insert?

**Q6.** The API runs as 50 processes with `max: 10`, behind PgBouncer with `default_pool_size = 20` (Lesson 15.2). A load test shows `pool_exhausted` errors in the API, while PgBouncer's `cl_waiting` is 0 and PostgreSQL is at 30% CPU. Where is the bottleneck, and what do you change?

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.**

```js
app.get('/api/orders/:publicId', async (req, res, next) => {
  const customerId = req.session.customerId;                      // from auth, not a header
  if (!UUID.test(req.params.publicId)) return res.status(400).json({ error: 'invalid_id' });
  try {
    const order = await withTransaction({ customerId }, async (db) => {
      const { rows } = await db.query(
        `SELECT o.public_id, o.status, o.total_amount, o.placed_at,
                json_agg(json_build_object('sku', p.sku, 'quantity', i.quantity, 'unitPrice', i.unit_price::text)) AS items
         FROM shop.orders o JOIN shop.order_items i ON i.order_id = o.id JOIN shop.products p ON p.id = i.product_id
         WHERE o.public_id = $1 GROUP BY o.id`, [req.params.publicId]);
      return rows[0];
    });
    order ? res.json(order) : res.status(404).json({ error: 'not_found' });
  } catch (err) { next(err); }
});
```

Context: `app.customer_id` only (no seller). `orders_customer` and `order_items_customer` make the order visible; the product names come through `products_storefront` only while the product is published, so for history use a `LEFT JOIN` or store the name on the order item. Another customer's order returns **404**, the same as a non-existent one: don't reveal that it exists. Without the UUID check, PostgreSQL would fail with `invalid input syntax for type uuid` (`22P02`), a 500 in section 6.3's handler.

**A2.** Right after reading the products (step 2), before any `UPDATE`:

```sql
SELECT sum(p.price * c.quantity) > 5000 AS too_big
FROM   unnest($1::text[], $2::int[]) AS c(sku, quantity)
JOIN   shop.products p ON p.sku = c.sku;
```

→ `CheckoutError(422, 'cart_too_large')`. Checking first means no row is locked and no stock is touched for a cart that will be refused anyway: less lock time for everyone else. Checking at the end would also be correct (the `ROLLBACK` undoes everything) but holds locks on popular products for a request that was always going to fail. The authoritative total is still computed in step 6 from the locked prices; this is a cheap early rejection.

**A3.** Both requests run `SELECT … WHERE id = $1` at about the same time; neither has inserted the checkout yet, so **both find nothing** and both continue. Both take stock and create orders: **two sets of orders**. At the end, both `INSERT` the checkout row: the second one gets a unique violation (`23505`), the whole transaction rolls back, and that customer sees an error, but only if the `INSERT` comes after everything else in the same transaction; with an `ON CONFLICT DO NOTHING` there, it would silently succeed with duplicate orders. The original order works because the `INSERT` comes **first**: the second request's `INSERT` blocks on the first's uncommitted row, the only point where the database itself serializes the two.

**A4.** In checkout, `40P01` can be raised by any statement that **waits for a lock**: the `UPDATE`s of stock (row locks on products), and the `INSERT INTO shop.checkouts` (waiting on another transaction's uncommitted row with the same key). `COMMIT` itself doesn't wait for row locks, so it doesn't deadlock. When PostgreSQL reports a deadlock, it has **rolled back the victim's whole transaction**: nothing it did is left. Retrying from `BEGIN` therefore starts from a clean state, and with the idempotency key, even a retry after an *unknown* outcome (a connection drop during `COMMIT`, Lesson 14.5) can't create a second set of orders: the key is either committed (replay) or not (fresh attempt). Without the key, a deadlock retry is still safe (the rollback was complete), but a retry after a lost `COMMIT` response could double-order.

**A5.**

```ts
const rows = await tx.$queryRaw<{ id: bigint; price: Prisma.Decimal }[]>`
  UPDATE shop.products SET stock = stock - ${qty}
  WHERE id = ${productId} AND stock >= ${qty}
  RETURNING id, price`;
if (rows.length === 0) throw new CheckoutError(409, 'out_of_stock', sku);
```

`price` comes back as a Prisma `Decimal`; pass it on as a string (`rows[0].price.toFixed(2)`) or keep it as `Decimal` for Prisma's own `create`, and compute the order total in SQL (`$queryRaw` with `unnest`), or with `Decimal` methods, never by converting to `number`. `id` is a `BigInt`.

**A6.** PostgreSQL and PgBouncer are idle, so the limit is in the **API's own pools**: each process can run at most 10 queries at a time, and requests queue in Node waiting for `pool.connect()` until `connectionTimeoutMillis`. Usually that means connections are **held too long**, not that there are too few: look for slow external calls inside a transaction (a payment API call between `BEGIN` and `COMMIT`), `await`s on non-database work while holding a client, or a leak (a code path that doesn't release). Fix those first (Lesson 7.1: never call external services inside a transaction). If the holding time is legitimate, raise `max` per process (PgBouncer absorbs the extra client connections; 50 × 20 = 1,000 clients is fine, Lesson 15.2) while keeping PgBouncer's server pool where the measurement in Lesson 15.2 put it.

</details>

---

## Summary

- `pg` returns **`bigint` and `numeric` as strings**, `timestamptz` as a `Date` without microseconds, and **`date` as local midnight**, which became **the day before** in JSON for a server in Dhaka. Decide once with type parsers: `bigint` → safe `number`, `numeric` stays a string with **money computed in SQL**, `date` stays a string.
- **`pool.query('BEGIN')`** under load ran `ROLLBACK` on another connection (`there is no transaction in progress`) and left a pooled connection **inside a transaction** that other requests then used. A transaction needs **one client**: `withTransaction` with `pool.connect()`, `release()` in `finally`, and the RLS context via **`set_config(…, true)`**.
- Checkout: an **`Idempotency-Key` row first** (migration 025), products read in the shopper's context, **one order per seller in that seller's context**, Lesson 11.2's **conditional `UPDATE … RETURNING price`**, totals in `numeric`. Column grants caught an `updated_at` the API had no business setting; `json_build_object` needed `::text` to keep `"12.50"`.
- Under load: **10 of 10 lamps sold** to 50 customers, 40 clean `409`s; **five double-clicks made one order**. Locking in cart order caused **deadlocks that emptied the pool** (4 of 100 checkouts succeeded, 87 failed waiting for a connection); a **fixed lock order** made it 100 of 100.
- **Prisma** introspects ShopNest but doesn't model its **RLS or CHECK constraints**; gives `BigInt` (not JSON-serializable) and `Decimal` (`"12.5"`); its natural read-check-write code **sold 50 lamps from 10**; `updateMany` with a condition was correct; RLS made a contextless update touch **0 rows silently**. **Drizzle** expressed the conditional `UPDATE … RETURNING` directly with section 3.2's types.
- ShopNest: `pg` + SQL for checkout, Drizzle for typed CRUD; SQL migrations stay the source of truth; one merged `db.js` with one retry loop.

**Next:** [Lesson 16.2: Extensions](2_extensions.md). The product search box still needs exact spelling, and customers want "stores near me". PostgreSQL's extensions add both, and more: `pg_trgm` for typo-tolerant search, PostGIS for distances, and `pgcrypto` and `uuid-ossp` for the jobs that built-in functions don't yet cover.
