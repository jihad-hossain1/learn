# Lesson 14.4: Logical Replication & Change Data Capture (CDC)

> **Level:** Production · **Time:** about 90 minutes · **Needs:** Lessons 6.5 (product search), 12.2 (sellers), 13.1 (roles), 13.2 (RLS), 14.3 (streaming replication, slots)

## What you'll learn

1. **Physical vs logical** replication: copying disk blocks vs sending *row changes*
2. **Logical decoding**: turn the WAL into `INSERT`/`UPDATE`/`DELETE` events, and see them with `test_decoding`
3. **Replica identity**: what an `UPDATE` or `DELETE` event says about the *old* row
4. **Publications and subscriptions**: send four ShopNest tables to a separate analytics server, with **column lists** that leave out personal data
5. What breaks it: **RLS on the initial copy**, **DDL** that isn't replicated, **conflicts** on the subscriber, and **row filters** that block writes on the primary
6. **CDC** in Node.js: a search indexer that reads a `pgoutput` slot, applies changes, and acknowledges them safely
7. **Slots that hold WAL**: idle consumers, heartbeats, `idle_replication_slot_timeout` (PostgreSQL 18)

> 🧪 Migration 023 (publications) plus one ops file (the CDC role). The lab has two servers: a ShopNest primary and an analytics server. Every output in this lesson comes from PostgreSQL 18.7, Node.js 22, `pg` 8.23 and `pg-logical-replication` 2.6.

---

## 1. The ShopNest problem

ShopNest has two copies of its data that are always wrong.

**The search index.** Product search moved from `tsvector` (Lesson 6.5) to a dedicated search engine. The API writes to PostgreSQL and then to the search engine:

```js
await pool.query('UPDATE shop.products SET price = $1 WHERE id = $2', [price, id]);
await search.updateDocument(id, { price });      // ← what if this fails, or the process dies here?
```

When the second call fails, the search engine shows the old price forever. When a seller fixes a price with a SQL script, the search engine never hears about it. Every week someone runs a "full reindex" to clean up.

**The analytics database.** Analysts run heavy reports. Lesson 14.3 sent them to the read replica `db2`, but now they want things a replica can't give:

- **Their own tables and indexes** next to ShopNest's data (a physical replica is read-only, byte for byte the primary).
- **Only some tables**, and **no personal data**: no customer emails, phones or birthdays on the analytics server.
- **A different PostgreSQL version** and different settings, upgraded on their own schedule.

Both problems have the same answer: let PostgreSQL itself tell other systems **what changed, row by row, in commit order**. That's **logical replication** when the other system is PostgreSQL, and **change data capture (CDC)** when it's anything else.

---

## 2. Physical vs logical

Lesson 14.3's replica receives the WAL **as is**: "change these bytes in block 812 of file 16391". The replica must be an identical copy of the whole cluster.

Logical replication **decodes** the WAL first, on the primary, into row changes: "`UPDATE shop.products`: id 1, price 11.99". Anything that understands rows can apply them.

```
                       ┌─────────────────────── primary (db1) ───────────────────────┐
 INSERT/UPDATE/DELETE ─►  WAL ──┬──────────────────────────────► walsender ─► db2 (physical replica, Lesson 14.3)
                       │        │                                              same bytes, whole cluster
                       │        └► logical decoding ─► output plugin
                       │           (per database,       ├ pgoutput ──► walsender ─► analytics server (subscription)
                       │            one slot each)      │                         └► search indexer (CDC, Node.js)
                       │                                └ test_decoding ─► SQL functions (learning, debugging)
                       └─────────────────────────────────────────────────────────────┘
```

| | Physical (Lesson 14.3) | Logical (this lesson) |
|---|---|---|
| Unit | WAL blocks | Rows: insert, update, delete, truncate |
| Scope | Whole cluster, every database | Chosen tables, columns and rows, in one database |
| Target | Read-only, same major version, same platform | A normal, writable database, any version ≥ 10, or any program |
| DDL (`ALTER TABLE`) | Replicated | **Not** replicated |
| Sequences, large objects | Replicated | **Not** replicated |
| Uses | HA, read replicas, PITR | Analytics, CDC, partial copies, major-version upgrades, merging databases |
| `wal_level` | `replica` | **`logical`** |

The two work together. ShopNest keeps `db2` for failover (Lesson 14.5) and adds logical replication for everything else.

---

## 3. Lab setup

Two servers on a private Docker network:

| Container | Address | Host port | What |
|---|---|---|---|
| `lab144p` | `10.14.4.5` | `55544` | The ShopNest primary (publisher) |
| `lab144a` | `10.14.4.6` | `55545` | The analytics server (subscriber) |

```bash
mkdir -p lab144 && cd lab144
docker network create --subnet 10.14.4.0/24 lab144net
docker run -d --name lab144p --network lab144net --ip 10.14.4.5 \
       -e POSTGRES_PASSWORD=postgres -p 127.0.0.1:55544:5432 postgres:18
docker run -d --name lab144a --network lab144net --ip 10.14.4.6 \
       -e POSTGRES_PASSWORD=postgres -p 127.0.0.1:55545:5432 postgres:18
```

Copy your ShopNest database (roles first, because the dump has grants and policies that name them). `pg` is the main dev container from "How to use this guide":

```bash
docker exec pg pg_dumpall -U postgres --roles-only > roles.sql
docker exec pg pg_dump    -U postgres -d shopnest_dev > shopnest_dev.sql

docker exec -i lab144p psql -U postgres -q < roles.sql          # "role postgres already exists" is fine
docker exec -i lab144p psql -U postgres -q -c 'CREATE DATABASE shopnest_dev OWNER shopnest_app'
docker exec -i lab144p psql -U postgres -d shopnest_dev -q < shopnest_dev.sql
```

### 3.1 `wal_level = logical`

The default `wal_level` is `replica`. It writes enough for a physical copy, but not enough to rebuild rows (for example, which columns form the key of an updated row). Logical decoding needs `logical`, and changing it needs a **restart**:

```bash
docker exec lab144p psql -U postgres -c "ALTER SYSTEM SET wal_level = logical"
docker restart lab144p
```

On the real primary `db1`, plan that restart like any other maintenance (Lesson 14.5 shows how to do it with a switchover and almost no downtime). `logical` writes slightly more WAL than `replica`. Archiving and PITR from Lesson 14.2 keep working, because `logical` includes everything `replica` writes.

The settings that matter, with their PostgreSQL 18 defaults:

```sql
SELECT name, setting, context FROM pg_settings
WHERE name IN ('wal_level','max_replication_slots','max_wal_senders','max_slot_wal_keep_size',
               'idle_replication_slot_timeout','max_active_replication_origins',
               'max_logical_replication_workers','max_sync_workers_per_subscription',
               'max_parallel_apply_workers_per_subscription','logical_decoding_work_mem')
ORDER BY 1;
```

```
                    name                     | setting |  context
---------------------------------------------+---------+------------
 idle_replication_slot_timeout               | 0       | sighup
 logical_decoding_work_mem                   | 65536   | user
 max_active_replication_origins              | 10      | postmaster
 max_logical_replication_workers             | 4       | postmaster
 max_parallel_apply_workers_per_subscription | 2       | sighup
 max_replication_slots                       | 10      | postmaster
 max_slot_wal_keep_size                      | -1      | sighup
 max_sync_workers_per_subscription           | 2       | sighup
 max_wal_senders                             | 10      | postmaster
 wal_level                                   | logical | postmaster
```

| Setting | Where | Meaning |
|---|---|---|
| `max_replication_slots`, `max_wal_senders` | Publisher | Each subscription and each CDC consumer uses **one slot and one walsender** (plus temporary ones during the initial copy). Physical replicas from Lesson 14.3 count too |
| `max_slot_wal_keep_size` | Publisher | The safety limit from Lesson 14.3: a slot may not keep more WAL than this. `-1` = unlimited |
| `idle_replication_slot_timeout` | Publisher | New in 18: invalidate slots that nobody has used for this long (section 9.4) |
| `logical_decoding_work_mem` | Publisher | Memory per decoded transaction before it spills to disk or streams (section 9.5) |
| `max_active_replication_origins` | Subscriber | New in 18 (was part of `max_replication_slots`): how many subscriptions can apply at once |
| `max_logical_replication_workers` | Subscriber | Apply workers + table-sync workers + parallel apply workers |

---

## 4. Logical decoding by hand: `test_decoding`

Before any subscription, look at what decoding produces. A **logical replication slot** has a name, a database and an **output plugin**. `test_decoding` ships with PostgreSQL and prints changes as text:

```sql
-- as postgres, in shopnest_dev on lab144p
SELECT * FROM pg_create_logical_replication_slot('peek_demo', 'test_decoding');
```

```
 slot_name |    lsn
-----------+-----------
 peek_demo | 0/1E34B80
```

From this LSN on, the slot **keeps every change** in this database until someone reads it. Make some:

```sql
BEGIN;
UPDATE shop.products SET price = 79.00 WHERE id = 1;
INSERT INTO shop.order_statuses (code, label, sort_order) VALUES ('on_hold', 'On hold', 99);
COMMIT;

BEGIN; DELETE FROM shop.order_statuses WHERE code = 'on_hold'; ROLLBACK;

SELECT lsn, xid, data FROM pg_logical_slot_peek_changes('peek_demo', NULL, NULL);
```

```
    lsn    | xid |                                  data
-----------+-----+-------------------------------------------------------------------------
 0/1E34B80 | 998 | BEGIN 998
 0/1E34BF0 | 998 | table shop.products: UPDATE: id[bigint]:1 category_id[bigint]:1 sku[text]:'KIT-MUG-350' name[text]:'Ceramic Mug' … price[numeric]:79.00 stock[integer]:118 …
 0/1E351E8 | 998 | table shop.audit_log_2026_12: INSERT: id[bigint]:80 table_name[text]:'products' record_id[bigint]:1 action[text]:'UPDATE' …
 0/1E358B8 | 998 | table shop.product_price_history: UPDATE: old-key: product_id[bigint]:1 valid[tstzrange]:'["2026-12-17 15:08:40.434554+00",)' new-tuple: … valid[tstzrange]:'["2026-12-17 15:08:40.434554+00","2026-12-17 16:44:48.549544+00")'
 0/1E359B0 | 998 | table shop.product_price_history: INSERT: product_id[bigint]:1 seller_id[bigint]:1 price[numeric]:79.00 …
 0/1E35A70 | 998 | table shop.order_statuses: INSERT: code[text]:'on_hold' label[text]:'On hold' sort_order[smallint]:99 is_final[boolean]:false is_active[boolean]:true
 0/1E35B70 | 998 | COMMIT 998
```

(Long rows shortened with `…`.) Four things to notice:

1. **Whole transactions, in commit order.** A consumer never sees half a transaction, or a transaction before the ones that committed earlier.
2. **The rolled-back `DELETE` isn't there.** Only committed work is decoded.
3. **Trigger writes are included.** The audit-log row (Lesson 8.3) and the price-history rows (Lesson 12.3) were written by triggers, and they are ordinary changes in the WAL.
4. **Full new rows**, with the values of every column, not the SQL that was run. `UPDATE … SET price = 79.00` became a complete row.

`peek` reads without moving the slot. `get` reads **and consumes**: the slot moves forward and PostgreSQL may delete that WAL.

```sql
SELECT count(*) FROM pg_logical_slot_get_changes('peek_demo', NULL, NULL);   -- 7
SELECT count(*) FROM pg_logical_slot_get_changes('peek_demo', NULL, NULL);   -- 0: already consumed
```

### 4.1 Replica identity: what do we know about the old row?

```sql
UPDATE shop.order_statuses SET label = 'On hold (fraud check)' WHERE code = 'on_hold';
DELETE FROM shop.order_statuses WHERE code = 'on_hold';
SELECT data FROM pg_logical_slot_get_changes('peek_demo', NULL, NULL);
```

```
 BEGIN 1000
 table shop.order_statuses: UPDATE: code[text]:'on_hold' label[text]:'On hold (fraud check)' sort_order[smallint]:99 is_final[boolean]:false is_active[boolean]:true
 COMMIT 1000
 BEGIN 1001
 table shop.order_statuses: DELETE: code[text]:'on_hold'
 COMMIT 1001
```

The `DELETE` says only **`code = 'on_hold'`**: the primary key, nothing else. The `UPDATE` has the new row and no old values at all (the key didn't change, so the new row's key is enough to find the old one). What is logged about the old row is the table's **replica identity**:

| `REPLICA IDENTITY` | Old row in `UPDATE`/`DELETE` | Cost | Use |
|---|---|---|---|
| `DEFAULT` | Primary-key columns (only if the key changed, for `UPDATE`) | None | Almost always |
| `USING INDEX idx` | The columns of a unique, `NOT NULL` index | None | Tables whose natural key isn't the PK |
| `FULL` | **Every column** of the old row | More WAL on every update/delete; the subscriber may need to scan to find the row | Tables with no key; consumers that need "before" values |
| `NOTHING` | Nothing. `UPDATE`/`DELETE` **fail** once the table is in a publication that publishes them | | Insert-only tables |

```sql
ALTER TABLE shop.order_statuses REPLICA IDENTITY FULL;
INSERT INTO shop.order_statuses (code, label, sort_order) VALUES ('on_hold','On hold',99);
UPDATE shop.order_statuses SET label = 'On hold (fraud check)' WHERE code = 'on_hold';
DELETE FROM shop.order_statuses WHERE code = 'on_hold';
SELECT data FROM pg_logical_slot_get_changes('peek_demo', NULL, NULL,
                                             'include-xids', '0', 'skip-empty-xacts', '1');
```

```
 BEGIN
 table shop.order_statuses: INSERT: code[text]:'on_hold' label[text]:'On hold' sort_order[smallint]:99 is_final[boolean]:false is_active[boolean]:true
 COMMIT
 BEGIN
 table shop.order_statuses: UPDATE: old-key: code[text]:'on_hold' label[text]:'On hold' sort_order[smallint]:99 is_final[boolean]:false is_active[boolean]:true new-tuple: code[text]:'on_hold' label[text]:'On hold (fraud check)' sort_order[smallint]:99 is_final[boolean]:false is_active[boolean]:true
 COMMIT
 BEGIN
 table shop.order_statuses: DELETE: code[text]:'on_hold' label[text]:'On hold (fraud check)' sort_order[smallint]:99 is_final[boolean]:false is_active[boolean]:true
 COMMIT
```

Now the old values are there, which an audit consumer might want ("price went from 12.75 to 79.00"). ShopNest doesn't need that here, so put it back:

```sql
ALTER TABLE shop.order_statuses REPLICA IDENTITY DEFAULT;
```

Every ShopNest table has a primary key (Lesson 3.1), so `DEFAULT` works everywhere. **A table without a primary key can't replicate `UPDATE` or `DELETE`** unless you give it a replica identity.

### 4.2 What a slot holds on to

```sql
SELECT slot_name, plugin, slot_type, database, active,
       restart_lsn, confirmed_flush_lsn, catalog_xmin, wal_status
FROM pg_replication_slots;
```

```
 slot_name |    plugin     | slot_type |   database   | active | restart_lsn | confirmed_flush_lsn | catalog_xmin | wal_status
-----------+---------------+-----------+--------------+--------+-------------+---------------------+--------------+------------
 peek_demo | test_decoding | logical   | shopnest_dev | f      | 0/1E34B48   | 0/1E36138           |          998 | reserved
```

A logical slot holds **two** things that a physical slot (Lesson 14.3) mostly doesn't:

| Column | What it keeps |
|---|---|
| `confirmed_flush_lsn` | The consumer has confirmed everything **up to here**. Decoding restarts after this point |
| `restart_lsn` | The oldest WAL decoding may still need. **WAL after this can't be removed** |
| `catalog_xmin` | Decoding must read old versions of **system catalogs** (a row may have been written when `products` had different columns). VACUUM can't remove dead catalog rows newer than this |

So a forgotten logical slot fills the disk with WAL **and** bloats `pg_class`, `pg_attribute` and friends. Drop the demo slot:

```sql
SELECT pg_drop_replication_slot('peek_demo');
```

---

## 5. Migration 023: the CDC role and publications

### 5.1 The role

The connection that reads changes needs the **`REPLICATION`** attribute, plus `SELECT` on each table for the initial copy. Only a superuser can create such a role, so this goes in an ops file, run as `postgres`, like `ops/roles.sql` in Lesson 13.1:

```sql
-- ops/cdc_role.sql: the role logical-replication subscribers and CDC consumers log in as (Lesson 14.4).
-- Run as postgres. Set the password with:  psql -v cdc_pw=… -f ops/cdc_role.sql
CREATE ROLE shopnest_cdc LOGIN REPLICATION PASSWORD :'cdc_pw';
GRANT USAGE ON SCHEMA shop TO shopnest_cdc;
GRANT SELECT ON shop.customers, shop.products, shop.orders, shop.order_items TO shopnest_cdc;
```

```bash
docker exec -i lab144p psql -U postgres -d shopnest_dev -v cdc_pw=cdc_pw < ops/cdc_role.sql
```

`shopnest_cdc` is a different role from Lesson 14.3's `shopnest_replicator`. A physical replica receives **every byte of every database** and can't be limited. A logical consumer can be limited by publication and by grants, so it gets its own, narrower role. (Section 6.2 adds one more attribute to it.)

**`pg_hba.conf`.** A logical replication connection names a **database**. It's matched by a normal line for `shopnest_dev`, **not** by the `replication` keyword (that one is only for physical replication). Add this to Lesson 13.3's `ops/pg_hba.conf`, above the catch-all reject:

```
hostssl   shopnest_dev   shopnest_cdc   10.13.3.50/32   scram-sha-256   # analytics server + search indexer
```

### 5.2 Publications

A **publication** is a named set of tables (and optionally columns and rows) whose changes may be sent out. It lives in the publisher's database, is owned by a role, and is part of the schema (`pg_dump` includes it). The owner must own the tables, so publications are created by `shopnest_app`, in a migration:

```sql
-- migrations/023_publications.sql
-- Publications for logical replication and CDC (Lesson 14.4). Run as shopnest_app.
-- Needs wal_level = logical on the server (a restart) to be USED; creating them works anyway.

-- 1. Analytics server: orders and items in full, products without description/attributes,
--    customers WITHOUT personal data (no email, full_name, phone, date_of_birth).
--    A column list must include the replica identity (the PK) so UPDATE/DELETE can be applied.
CREATE PUBLICATION shopnest_analytics FOR TABLE
    shop.orders,
    shop.order_items,
    shop.products  (id, seller_id, category_id, sku, name, price, stock,
                    is_published, created_at, updated_at, deleted_at),
    shop.customers (id, public_id, is_active, created_at, referred_by_id);

-- 2. Search indexer (CDC): only what the search engine shows.
--    No row filter: the indexer must also hear about products that become unpublished (section 8).
CREATE PUBLICATION shopnest_search FOR TABLE
    shop.products (id, seller_id, category_id, sku, name, description, price, stock,
                   attributes, is_published, deleted_at);
```

```bash
psql -h localhost -p 55544 -U shopnest_app -d shopnest_dev \
     -v ON_ERROR_STOP=1 -1 -f migrations/023_publications.sql
```

```sql
\dRp+ shopnest_analytics
```

```
                                   Publication shopnest_analytics
    Owner     | All tables | Inserts | Updates | Deletes | Truncates | Generated columns | Via root
--------------+------------+---------+---------+---------+-----------+-------------------+----------
 shopnest_app | f          | t       | t       | t       | t         | none              | f
Tables:
    "shop.customers" (id, is_active, created_at, public_id, referred_by_id)
    "shop.order_items"
    "shop.orders"
    "shop.products" (id, category_id, sku, name, price, stock, is_published, created_at, updated_at, seller_id, deleted_at)
```

```sql
SELECT tablename, attnames FROM pg_publication_tables WHERE pubname = 'shopnest_analytics';
```

```
  tablename  |                                             attnames
-------------+---------------------------------------------------------------------------------------------------
 customers   | {id,is_active,created_at,public_id,referred_by_id}
 orders      | {id,public_id,customer_id,status,total_amount,currency,placed_at,created_at,updated_at,seller_id}
 order_items | {order_id,product_id,quantity,unit_price,seller_id}
 products    | {id,category_id,sku,name,price,stock,is_published,created_at,updated_at,seller_id,deleted_at}
```

`order_items` has no column list, yet `line_total` is missing. It's a **generated column** (Lesson 3.3), and generated columns aren't published by default (`Generated columns | none`). PostgreSQL 18 can publish stored generated columns with `WITH (publish_generated_columns = stored)`, but recomputing them on the subscriber is simpler, so ShopNest leaves it off.

Other publication options you'll meet:

| Option | Meaning |
|---|---|
| `FOR ALL TABLES` / `FOR TABLES IN SCHEMA shop` | Every table, including tables created later. Convenient, but new tables (with whatever they contain) start flowing without a review |
| `WITH (publish = 'insert, update')` | Leave out deletes (or truncates). An archive that keeps everything |
| `WITH (publish_via_partition_root = true)` | Partitioned tables (Lesson 12.1) are sent as the parent table, so the subscriber doesn't need the same partitions |
| `… WHERE (expr)` | A **row filter**. Powerful, with a trap (section 8) |

---

## 6. The analytics server: a subscription

### 6.1 The subscriber's schema

**Logical replication doesn't create tables.** The subscriber needs tables with the **same schema-qualified names** and at least the published columns, with compatible types. Everything else can differ: fewer constraints, extra indexes, extra columns, no RLS, no triggers.

```sql
-- ops/analytics_schema.sql: tables on the analytics server that receive shopnest_analytics (Lesson 14.4).
-- Same names as the publisher; types match. No FKs, no RLS, no triggers: this copy is for reading.
CREATE SCHEMA shop;

CREATE TABLE shop.customers (
    id             bigint PRIMARY KEY,
    public_id      uuid        NOT NULL,
    is_active      boolean     NOT NULL,
    created_at     timestamptz NOT NULL,
    referred_by_id bigint
);

CREATE TABLE shop.products (
    id           bigint PRIMARY KEY,
    seller_id    bigint        NOT NULL,
    category_id  bigint        NOT NULL,
    sku          text          NOT NULL,
    name         text          NOT NULL,
    price        numeric(12,2) NOT NULL,
    stock        integer       NOT NULL,
    is_published boolean       NOT NULL,
    created_at   timestamptz   NOT NULL,
    updated_at   timestamptz   NOT NULL,
    deleted_at   timestamptz
);

CREATE TABLE shop.orders (
    id           bigint PRIMARY KEY,
    public_id    uuid          NOT NULL,
    customer_id  bigint        NOT NULL,
    seller_id    bigint        NOT NULL,
    status       text          NOT NULL,
    total_amount numeric(12,2) NOT NULL,
    currency     text          NOT NULL,
    placed_at    timestamptz   NOT NULL,
    created_at   timestamptz   NOT NULL,
    updated_at   timestamptz   NOT NULL
);

CREATE TABLE shop.order_items (
    order_id   bigint        NOT NULL,
    product_id bigint        NOT NULL,
    seller_id  bigint        NOT NULL,
    quantity   integer       NOT NULL,
    unit_price numeric(12,2) NOT NULL,
    line_total numeric(12,2) GENERATED ALWAYS AS (quantity * unit_price) STORED,
    PRIMARY KEY (order_id, product_id)
);

CREATE INDEX ON shop.orders (placed_at);              -- the analysts' own indexes
CREATE INDEX ON shop.order_items (product_id);
```

Three choices worth explaining:

- **`id bigint PRIMARY KEY`, not `GENERATED ALWAYS AS IDENTITY`.** IDs come from the primary. Sequences aren't replicated, so an identity column here would have a counter stuck at 1.
- **No foreign keys.** The apply worker writes in the publisher's commit order, so FKs would usually hold, but a table added to the publication later, or a filtered row, would break them. The primary already checked them.
- **A primary key on every table.** The apply worker finds the row for an `UPDATE`/`DELETE` by its replica identity. Without an index on it, every replicated update is a sequential scan.

```bash
docker exec -i lab144a psql -U postgres -q -c 'CREATE DATABASE shopnest_analytics'
docker exec -i lab144a psql -U postgres -d shopnest_analytics -v ON_ERROR_STOP=1 < ops/analytics_schema.sql
```

### 6.2 `CREATE SUBSCRIPTION`, and the first surprise

```sql
-- as postgres, in shopnest_analytics on lab144a
CREATE SUBSCRIPTION analytics_sub
    CONNECTION 'host=10.14.4.5 port=5432 dbname=shopnest_dev user=shopnest_cdc password=cdc_pw'
    PUBLICATION shopnest_analytics;
```

```
NOTICE:  created replication slot "analytics_sub" on publisher
CREATE SUBSCRIPTION
```

That one statement:

1. Connects to the publisher and **creates a logical slot** named after the subscription.
2. Starts one **table-sync worker** per table: each one copies the table's current rows with `COPY`, then catches up from its own temporary slot.
3. Starts the **apply worker**, which streams changes through `analytics_sub` from then on.

A few seconds later:

```sql
SELECT 'customers' t, count(*) FROM shop.customers UNION ALL
SELECT 'products', count(*) FROM shop.products     UNION ALL
SELECT 'orders', count(*) FROM shop.orders         UNION ALL
SELECT 'order_items', count(*) FROM shop.order_items;

SELECT srrelid::regclass, srsubstate FROM pg_subscription_rel;
```

```
      t      | count
-------------+-------
 customers   |     9
 products    |     0
 orders      |     0
 order_items |     0

     srrelid      | srsubstate
------------------+------------
 shop.products    | r
 shop.order_items | r
 shop.orders      | r
 shop.customers   | r
```

Every table is `r` (**ready**: initial copy done), the logs say "has finished", and there are no errors. But **products, orders and order items are empty**.

The tables with zero rows are exactly the tables with **Row-Level Security** (Lesson 13.2). The initial copy is a normal `COPY (SELECT …)` as `shopnest_cdc`, RLS applies to it, and `shopnest_cdc` has no policy, so it **sees no rows, without an error**. `customers` has no RLS and copied fine.

It gets worse. Changes after the copy come through the WAL, and decoding **ignores RLS**, so updates do arrive. But they arrive for rows the subscriber doesn't have:

```sql
-- publisher
UPDATE shop.products SET stock = stock - 1 WHERE id = 2;
```

```
-- subscriber log
LOG:  conflict detected on relation "shop.products": conflict=update_missing
DETAIL:  Could not find the row to be updated.
        Remote row (2, 1, 1, KIT-TRAY-BMB, Bamboo Serving Tray, 25.00, 39, t, …); replica identity (id)=(2).
```

```sql
-- subscriber
SELECT subname, apply_error_count, confl_update_missing FROM pg_stat_subscription_stats;
```

```
    subname    | apply_error_count | confl_update_missing
---------------+-------------------+----------------------
 analytics_sub |                 0 |                    2
```

An `update_missing` conflict is **skipped and only logged**. Replication keeps running, and the copy silently drifts.

**The fix.** A role with `REPLICATION` can already read every committed change of every table in the database through decoding, whatever RLS says. Letting its `SELECT` bypass RLS too gives it nothing new, and it makes the initial copy match the stream:

```sql
-- add to ops/cdc_role.sql (as postgres)
ALTER ROLE shopnest_cdc BYPASSRLS;
```

A table that was already copied isn't copied again, so start over on the subscriber:

```sql
DROP SUBSCRIPTION analytics_sub;              -- also drops the slot on the publisher
TRUNCATE shop.customers, shop.products, shop.orders, shop.order_items;
CREATE SUBSCRIPTION analytics_sub
    CONNECTION 'host=10.14.4.5 port=5432 dbname=shopnest_dev user=shopnest_cdc password=cdc_pw'
    PUBLICATION shopnest_analytics;
```

```
      t      | count
-------------+-------
 customers   |     9
 products    |    23
 orders      |    14
 order_items |    17
```

```sql
SELECT order_id, product_id, quantity, unit_price, line_total FROM shop.order_items ORDER BY 1,2 LIMIT 3;
```

```
 order_id | product_id | quantity | unit_price | line_total
----------+------------+----------+------------+------------
        1 |          1 |        2 |      12.50 |      25.00
        2 |          2 |        1 |      25.00 |      25.00
        3 |         12 |        1 |      40.00 |      40.00
```

`line_total` was never sent. The subscriber computed it.

> **Check counts after every initial copy.** `srsubstate = 'r'` means "the copy finished", not "the copy is complete". Compare `count(*)` on both sides (section 10 has a query).

### 6.3 Live changes

Place an order on the primary, in one transaction:

```sql
-- publisher
BEGIN;
INSERT INTO shop.orders (customer_id, seller_id, status, total_amount)
VALUES (3, 1, 'pending', 50.50) RETURNING id;            -- 19 here; yours may differ
INSERT INTO shop.order_items (order_id, product_id, seller_id, quantity, unit_price)
VALUES (currval(pg_get_serial_sequence('shop.orders','id')), 1, 1, 2, 12.75),
       (currval(pg_get_serial_sequence('shop.orders','id')), 2, 1, 1, 25.00);
UPDATE shop.products SET stock = stock - 2 WHERE id = 1;
UPDATE shop.products SET stock = stock - 1 WHERE id = 2;
COMMIT;
```

```sql
-- subscriber, a moment later
SELECT o.id, o.status, o.total_amount, sum(i.line_total) AS items_total
FROM shop.orders o JOIN shop.order_items i ON i.order_id = o.id
WHERE o.id = 19 GROUP BY o.id;
```

```
 id | status  | total_amount | items_total
----+---------+--------------+-------------
 19 | pending |        50.50 |       50.50
```

The subscriber applies the whole transaction as one transaction: an analyst never sees the order without its items.

### 6.4 Watching it

On the **publisher**, the subscription is a walsender like Lesson 14.3's replica, and a slot:

```sql
SELECT application_name, client_addr, state, sent_lsn, flush_lsn, replay_lsn
FROM pg_stat_replication;

SELECT slot_name, plugin, slot_type, active, confirmed_flush_lsn, wal_status
FROM pg_replication_slots;
```

```
 application_name | client_addr |   state   | sent_lsn  | flush_lsn | replay_lsn
------------------+-------------+-----------+-----------+-----------+------------
 analytics_sub    | 10.14.4.6   | streaming | 0/25E7D78 | 0/25E7D78 | 0/25E7D78

   slot_name   |  plugin  | slot_type | active | confirmed_flush_lsn | wal_status
---------------+----------+-----------+--------+---------------------+------------
 analytics_sub | pgoutput | logical   | t      | 0/25E7D78           | reserved
```

`pgoutput` is the built-in output plugin that subscriptions use. It sends a compact binary format, filtered by publication.

On the **subscriber**:

```sql
\x
SELECT * FROM pg_stat_subscription;          -- one row per worker; pid is NULL when it isn't running
\dRs+
```

```
-[ RECORD 1 ]---------+------------------------------
subname               | analytics_sub
worker_type           | apply
pid                   | 100
received_lsn          | 0/25AF6B0
last_msg_receipt_time | 2026-12-17 16:45:43.724631+00
latest_end_lsn        | 0/25AF6B0
…
List of subscriptions
-[ RECORD 1 ]------+-------------------------------------------------
Name               | analytics_sub
Enabled            | t
Publication        | {shopnest_analytics}
Binary             | f
Streaming          | parallel
Disable on error   | f
Origin             | any
Run as owner?      | f
Failover           | f
Synchronous commit | off
Skip LSN           | 0/0
```

`Streaming | parallel` is the PostgreSQL 18 default: big transactions are sent **while they run** and applied by parallel workers, instead of waiting for the commit (section 9.5). `Failover | f` matters when the primary dies (section 9.6).

---

## 7. What breaks a subscription

### 7.1 DDL isn't replicated

A developer adds coupons, with the usual migration, on the primary only:

```sql
-- publisher (shopnest_app)
ALTER TABLE shop.orders ADD COLUMN coupon_code text;
INSERT INTO shop.orders (customer_id, seller_id, total_amount, coupon_code)
VALUES (2, 1, 9.99, 'WINTER10');
```

```
-- subscriber log, every 5 seconds
ERROR:  logical replication target relation "shop.orders" is missing replicated column: "coupon_code"
CONTEXT:  processing remote data for replication origin "pg_16462" during message type "INSERT" in transaction 1434, finished at 0/25EDE48
LOG:  background worker "logical replication apply worker" (PID 128) exited with exit code 1
LOG:  logical replication apply worker for subscription "analytics_sub" has started
ERROR:  logical replication target relation "shop.orders" is missing replicated column: "coupon_code"
```

The `ALTER TABLE` itself didn't break anything. The first **row** with the new column did. The apply worker fails, restarts, fails again on the same transaction, forever. **Nothing after it is applied**, for any table, and the publisher keeps the WAL:

```sql
-- publisher
SELECT slot_name, active, pg_size_pretty(pg_wal_lsn_diff(pg_current_wal_lsn(), confirmed_flush_lsn)) AS behind
FROM pg_replication_slots;
```

```
   slot_name   | active |   behind
---------------+--------+------------
 analytics_sub | f      | 1408 bytes
```

Fix it on the subscriber:

```sql
-- subscriber
ALTER TABLE shop.orders ADD COLUMN coupon_code text;
```

The next retry succeeds, and the stuck row arrives:

```
 id | total_amount | coupon_code
----+--------------+-------------
 19 |        50.50 |
 20 |         9.99 | WINTER10
```

**The rule for schema changes on a replicated table:**

| Change | Order |
|---|---|
| Add a column | **Subscriber first**, then publisher. An extra column on the subscriber is fine (it stays `NULL` or its default) |
| Drop a column | **Publisher first**, then subscriber |
| Change a type | Add a new column (both sides), backfill, switch, drop the old one: Lesson 12.4's expand/contract |
| New table | Create on the subscriber, add to the publication, then `ALTER SUBSCRIPTION analytics_sub REFRESH PUBLICATION` (this copies the new table) |

A column added to a publication's **column list** later isn't backfilled: existing rows get it only when they're next updated. To fill it, copy it once yourself, or re-create the subscription.

ShopNest adds a step to its migration checklist (Lesson 12.4): *"Does this touch a published table? Apply the subscriber change first."*

### 7.2 Conflicts: someone wrote on the subscriber

The subscriber is a normal, writable database. An analyst inserts a test row:

```sql
-- subscriber
ALTER SUBSCRIPTION analytics_sub SET (disable_on_error = true);   -- stop instead of looping
INSERT INTO shop.orders (id, public_id, customer_id, seller_id, status, total_amount,
                         currency, placed_at, created_at, updated_at)
VALUES (21, gen_random_uuid(), 1, 1, 'pending', 1.00, 'USD', now(), now(), now());
```

Then the primary creates its own order 21, and 22:

```
-- subscriber log
ERROR:  conflict detected on relation "shop.orders": conflict=insert_exists
DETAIL:  Key already exists in unique index "orders_pkey", modified in transaction 820.
        Key (id)=(21); existing local row (21, 5dc23158-…, 1, 1, pending, 1.00, USD, …); remote row (21, 5ed90262-…, 4, 2, pending, 18.00, USD, …).
CONTEXT:  processing remote data for replication origin "pg_16462" during message type "INSERT" for replication target relation "shop.orders" in transaction 1435, finished at 0/25EE450
LOG:  subscription "analytics_sub" has been disabled because of an error
```

```sql
SELECT subname, subenabled FROM pg_subscription;
SELECT subname, apply_error_count, confl_insert_exists FROM pg_stat_subscription_stats;
```

```
    subname    | subenabled
---------------+------------
 analytics_sub | f

    subname    | apply_error_count | confl_insert_exists
---------------+-------------------+---------------------
 analytics_sub |                 4 |                   1
```

PostgreSQL 18 names the conflict type and shows **both rows**. The conflicts it detects:

| Conflict | Meaning | What happens |
|---|---|---|
| `insert_exists` | `INSERT` hits an existing key | **Error**: apply stops |
| `update_exists` | `UPDATE` would create a duplicate key | **Error** |
| `multiple_unique_conflicts` | Several unique indexes collide | **Error** |
| `update_missing`, `delete_missing` | Row to change isn't there | Skipped, logged |
| `update_origin_differs`, `delete_origin_differs` | Row was last changed locally, not by replication | Applied anyway, logged (needs `track_commit_timestamp = on` to detect) |

There are two ways out:

```sql
-- 1. The right fix: remove the local row, so the primary's version wins.
DELETE FROM shop.orders WHERE id = 21;
ALTER SUBSCRIPTION analytics_sub ENABLE;
```

```
 id | customer_id | total_amount
----+-------------+--------------
 20 |           2 |         9.99
 21 |           4 |        18.00
 22 |           5 |        22.00
```

```sql
-- 2. Last resort: skip the WHOLE failing transaction, using "finished at" from the log.
ALTER SUBSCRIPTION analytics_sub SKIP (lsn = '0/25EE450');
ALTER SUBSCRIPTION analytics_sub ENABLE;
```

`SKIP` throws away **every change** in that transaction, not just the bad row: here, real order 21. The copy is now wrong and nothing will tell you. Use it only when you'll fix the data yourself.

**Prevent it.** Analysts read; only replication writes. On the analytics server, give analysts `SELECT` only on the `shop` schema and their own schema for scratch tables. The apply worker runs as the **table owner** (`Run as owner? | f`, the default since PostgreSQL 16), so revoking writes from everyone else doesn't stop replication.

### 7.3 Dropping a subscription when the publisher is gone

`DROP SUBSCRIPTION` connects to the publisher to drop the slot. If the publisher is unreachable, it fails. Detach the slot first, then drop the slot **on the publisher** by hand when it's back, or it keeps WAL forever (section 9):

```sql
-- subscriber
ALTER SUBSCRIPTION analytics_sub DISABLE;
ALTER SUBSCRIPTION analytics_sub SET (slot_name = NONE);
DROP SUBSCRIPTION analytics_sub;

-- publisher, later
SELECT pg_drop_replication_slot('analytics_sub');
```

### 7.4 Other things that aren't replicated

| Not replicated | Consequence | What to do |
|---|---|---|
| Sequences | The subscriber's counters don't move | Use plain `bigint` there (as above). For an upgrade cut-over, `setval()` every sequence before switching (Lesson 15.4) |
| `TRUNCATE` | It **is** replicated (`Truncates | t`), across all tables in the publication | Leave `truncate` out of `publish` if the subscriber must keep history |
| Triggers on the subscriber | Don't fire for replicated rows (the apply worker runs as `session_replication_role = replica`) | `ALTER TABLE … ENABLE ALWAYS TRIGGER name` for a trigger that must fire on replicated rows |
| Large objects (`lo_*`), DDL, roles, grants | Not sent | Manage them like schema: migrations on both sides |

---

## 8. Row filters, and a migration that stopped every product update

The first version of the search publication used a row filter, so that the indexer would only get products that should be searchable:

```sql
-- DON'T: an early version of shopnest_search
CREATE PUBLICATION shopnest_search FOR TABLE shop.products
    (id, seller_id, category_id, sku, name, description, price, stock, attributes, is_published, deleted_at)
    WHERE (is_published AND deleted_at IS NULL);
```

Seconds after the migration ran, every seller saw errors:

```sql
UPDATE shop.products SET price = 13.50 WHERE id = 1;
```

```
ERROR:  cannot update table "products"
DETAIL:  Column used in the publication WHERE expression is not part of the replica identity.
```

```sql
DELETE FROM shop.products WHERE id = 99;
```

```
ERROR:  cannot delete from table "products"
DETAIL:  Column used in the publication WHERE expression is not part of the replica identity.
```

`INSERT` still worked. To decide whether an `UPDATE` or `DELETE` passes the filter, PostgreSQL needs the filter's columns of the **old** row. With `REPLICA IDENTITY DEFAULT`, the old row only has `id`. So PostgreSQL refuses the write on the **primary**: a publication, which looks like a read-only object, blocked every product update.

Three ways out:

| Fix | Cost |
|---|---|
| Remove the filter: `ALTER PUBLICATION shopnest_search SET TABLE shop.products (…)` | The consumer filters instead. ShopNest's choice |
| `ALTER TABLE shop.products REPLICA IDENTITY FULL` | Every update and delete on `products` logs the whole old row: more WAL |
| Filter only on key columns (`WHERE (seller_id = 3)` needs `seller_id` in the replica identity: a unique index `USING INDEX` on `(id, seller_id)`) | Only works when the filter is on a key |

There's a second reason ShopNest dropped the filter. When an `UPDATE` makes a row **leave** the filter (a product is unpublished), PostgreSQL sends it as a **`DELETE`**, and when a row **enters** it, as an **`INSERT`**. That's correct for a subscriber table, but a consumer that wants to know *why* a product disappeared from search can't tell. Without the filter, the indexer gets the full row and decides for itself (`is_published`, `deleted_at`), as the next section shows.

```sql
-- what migration 023 does instead (section 5.2)
ALTER PUBLICATION shopnest_search SET TABLE shop.products
    (id, seller_id, category_id, sku, name, description, price, stock, attributes, is_published, deleted_at);
```

> **Test publications on a copy with real traffic.** `CREATE PUBLICATION` takes milliseconds and looks harmless, but a row filter, `REPLICA IDENTITY NOTHING`, or a table without a primary key in it makes **writes on the primary** fail.

---

## 9. CDC: a search indexer in Node.js

A subscription only writes to PostgreSQL. To feed a search engine, a cache or a message bus, a program reads the slot itself. That's **change data capture**. In production this is often [Debezium](https://debezium.io) (which reads `pgoutput` and writes to Kafka). The protocol is the same, so here is a small consumer you can read in one sitting.

### 9.1 The design

```
 shop.products ──WAL──► slot search_cdc (pgoutput, publication shopnest_search)
                              │  BEGIN … UPDATE … COMMIT (commit_end_lsn = X)
                              ▼
                        indexer.js ── 1. apply changes to the search index
                                  ── 2. make the index durable
                                  ── 3. acknowledge X  ──► slot's confirmed_flush_lsn = X
```

The order of steps 2 and 3 is the whole design. **Acknowledge only what you've safely stored.** If the indexer crashes between 2 and 3, PostgreSQL sends the transaction again after restart, and the indexer applies it twice. So applying must be **idempotent**: "set product 1 to these values" is safe to repeat; "add 1 to the view count" isn't. This is **at-least-once** delivery, and it's what every CDC system gives you.

### 9.2 The code

```bash
mkdir search-indexer && cd search-indexer
npm init -y && npm install pg pg-logical-replication
```

```js
// indexer.js: keep ShopNest's product search index in sync with shop.products (Lesson 14.4).
// Reads the publication "shopnest_search" through the logical slot "search_cdc".
// The "search index" here is a JSON file, a stand-in for Meilisearch, OpenSearch or Typesense.
//
//   SLOT_SETUP=1 node indexer.js   # once: create the slot, then copy every product
//   node indexer.js                # stream changes forever
const fs = require('node:fs');
const { Client } = require('pg');
const { LogicalReplicationService, PgoutputPlugin } = require('pg-logical-replication');

const conn = {
  host: process.env.PGHOST ?? '127.0.0.1',
  port: Number(process.env.PGPORT ?? 55544),
  database: 'shopnest_dev',
  user: 'shopnest_cdc',
  password: process.env.PGPASSWORD,          // never hard-code it (Lesson 13.3)
};
const SLOT = 'search_cdc';
const COLUMNS = `id::text, seller_id::text, category_id::text, sku, name, description, price::text,
                 stock, attributes, is_published, deleted_at`;
const INDEX_FILE = process.env.INDEX_FILE ?? './search_index.json';

// ---- the "search index" ----------------------------------------------------------------
const index = fs.existsSync(INDEX_FILE) ? JSON.parse(fs.readFileSync(INDEX_FILE, 'utf8')) : {};

function toDoc(row) {                       // what the search engine stores for one product
  return { id: row.id, sku: row.sku, name: row.name, description: row.description,
           price: row.price, in_stock: row.stock > 0, seller_id: row.seller_id,
           attributes: row.attributes };
}
function apply(row) {                       // idempotent: replaying the same change is harmless
  if (row.is_published && row.deleted_at === null) index[row.id] = toDoc(row);
  else delete index[row.id];
}
function save() {                           // write-then-rename: never a half-written file
  fs.writeFileSync(INDEX_FILE + '.tmp', JSON.stringify(index, null, 2));
  fs.renameSync(INDEX_FILE + '.tmp', INDEX_FILE);
}

// ---- one-time setup: slot first, then the full copy ------------------------------------
async function setup() {
  const c = new Client(conn);
  await c.connect();
  // 1. The slot starts keeping every change from this moment on.
  const { rows: [slot] } = await c.query(
    `SELECT lsn FROM pg_create_logical_replication_slot($1, 'pgoutput')`, [SLOT]);
  console.log(`slot ${SLOT} created at ${slot.lsn}`);
  // 2. Copy what exists now. Changes made during the copy are also in the slot, and
  //    replaying them later is safe because apply() is idempotent.
  const { rows } = await c.query(`SELECT ${COLUMNS} FROM shop.products`);
  rows.forEach(apply);
  save();
  console.log(`backfill: ${Object.keys(index).length} of ${rows.length} products indexed`);
  await c.end();
}

// ---- streaming ---------------------------------------------------------------------------
async function stream() {
  const service = new LogicalReplicationService(
    { ...conn, application_name: 'search_indexer' },
    { acknowledge: { auto: false, timeoutSeconds: 10 },   // we confirm progress ourselves
      flowControl: { enabled: true } });                  // one message at a time
  const plugin = new PgoutputPlugin({ protoVersion: 2, publicationNames: ['shopnest_search'],
                                     messages: true });   // also receive heartbeat messages

  const db = new Client(conn);                             // a normal connection, for lookups
  await db.connect();                                     // and heartbeats

  let pending = [];                                       // changes of the current transaction
  service.on('data', async (lsn, msg) => {
    switch (msg.tag) {
      case 'begin':  pending = []; break;
      case 'insert':
      case 'update': pending.push(msg.new); break;
      case 'delete': pending.push({ ...msg.key, is_published: false }); break;
      case 'truncate': pending.push('TRUNCATE'); break;
      case 'message':  break;                             // our heartbeat: nothing to index
      case 'commit': {
        for (let row of pending) {
          if (row === 'TRUNCATE') { Object.keys(index).forEach((k) => delete index[k]); continue; }
          if (Object.values(row).includes(undefined)) {   // an unchanged TOASTed column (section 9.4)
            const { rows } = await db.query(`SELECT ${COLUMNS} FROM shop.products WHERE id = $1`, [row.id]);
            row = rows[0] ?? { id: row.id, is_published: false };   // gone by now: remove it
          }
          apply(row);
        }
        save();                                           // 1. the change is durable in the index
        await service.acknowledge(msg.commitEndLsn);      // 2. only then: PostgreSQL may drop it
        console.log(`commit ${msg.commitEndLsn}: ${pending.length} change(s), ` +
                    `${Object.keys(index).length} products in index`);
        break;
      }
    }
  });
  service.on('error', (err) => console.error('replication error:', err.message));

  // Heartbeat: if nobody touches shop.products, PostgreSQL sends us no commits, so we would
  // never acknowledge and the slot would keep all WAL (section 9.5). A tiny decoded message
  // once a minute gives us a commit to acknowledge.
  setInterval(() => db.query(`SELECT pg_logical_emit_message(true, 'search_cdc.heartbeat', '')`)
                      .catch((err) => console.error('heartbeat failed:', err.message)),
              Number(process.env.HEARTBEAT_MS ?? 60_000));

  // Reconnect forever: the slot remembers where we stopped.
  for (;;) {
    try { await service.subscribe(plugin, SLOT); }
    catch (err) { console.error('subscribe failed:', err.message); }
    await new Promise((r) => setTimeout(r, 1000));
  }
}

(process.env.SLOT_SETUP ? setup() : stream()).catch((err) => { console.error(err); process.exit(1); });
```

Why **slot first, then copy**: if you copied first, a change made between the copy and the slot's creation would be in neither. With the slot first, a change made during the copy is in both, and the idempotent `apply()` makes the duplicate harmless. (Subscriptions do the same thing internally, with an exported snapshot so that there's no overlap at all.)

### 9.3 Run it

```bash
export PGPASSWORD=cdc_pw              # lab only: use ~/.pgpass or a secret store in production (Lesson 13.3)
SLOT_SETUP=1 node indexer.js
```

```
slot search_cdc created at 0/C6CD5D0
backfill: 17 of 23 products indexed
```

Six products are drafts or soft-deleted, so they aren't searchable. Start streaming in one terminal, and change products in another:

```bash
node indexer.js
```

```sql
-- publisher, as shopnest_app
UPDATE shop.products SET price = 11.99 WHERE id = 1;          -- a price change
UPDATE shop.products SET is_published = false WHERE id = 2;   -- unpublished
BEGIN;
UPDATE shop.products SET stock = 0 WHERE id = 3;              -- sold out
UPDATE shop.products SET deleted_at = now() WHERE id = 6;     -- soft delete (Lesson 12.3)
COMMIT;
UPDATE shop.orders SET status = 'shipped' WHERE id = 20;      -- not in shopnest_search
```

```
commit 00000000/0C6D0130: 1 change(s), 17 products in index
commit 00000000/0C6D0978: 1 change(s), 16 products in index
commit 00000000/0C6D1D40: 2 change(s), 16 products in index
```

```js
index[1]  // {"id":"1","sku":"KIT-MUG-350","name":"Ceramic Mug",…,"price":"11.99","in_stock":true,…}
index[2]  // undefined: unpublished, removed from search
index[3]  // {"id":"3","sku":"KIT-KETL-STL","name":"Steel Kettle",…,"price":"45.00","in_stock":false,…}
index[6]  // undefined (the Cast Iron Pan was a draft, so it was never in the index)
```

- The two-statement transaction arrived as **one** commit with 2 changes.
- The `orders` update produced **nothing**: `pgoutput` only sends tables in the publication, and skips transactions that have nothing for it.
- A price change in PostgreSQL reaches search **whatever** made it: the API, a seller's CSV import, a DBA's fix in `psql`. There's no second write in the API to forget.

The publisher sees the indexer as a second walsender:

```
 application_name |   state   | sent_lsn  | flush_lsn
------------------+-----------+-----------+-----------
 analytics_sub    | streaming | 0/25F6788 | 0/25F6788
 search_indexer   | streaming | 0/25F6788 | 0/25F6788
```

### 9.4 Unchanged TOASTed columns

The first version of the indexer had no lookup in the `commit` branch. A seller pasted a long description into the Glass Storage Jar (more than about 2 KB, so it's stored in TOAST, Lesson 11.7), and later changed only its price:

```sql
UPDATE shop.products SET price = price + 1 WHERE id = 5;
```

```js
index[5]  // { name: 'Glass Storage Jar', price: '8.50', description: undefined }
```

The description was **gone from search**. When an `UPDATE` doesn't change a TOASTed value, PostgreSQL doesn't write it to the WAL again, so `pgoutput` marks that column as **"unchanged"**, with no value. A subscription keeps the old value it already has. A CDC consumer must do the same thing: merge with the previous version, or (as `indexer.js` now does) re-read the row:

```js
index[5]  // { name: 'Glass Storage Jar', price: '9.50', description: '… 6599 characters …' }
```

`REPLICA IDENTITY FULL` also fixes it (the old row is logged in full, so the value is in the "old" tuple), at the cost of more WAL. Debezium shows these columns as a placeholder value (`__debezium_unavailable_value`) by default, for the same reason.

### 9.5 A consumer that stops, or that's quiet

**Stop the indexer** (Ctrl+C), change two products, and write a lot of unrelated data:

```sql
UPDATE shop.products SET price = 14.00 WHERE id = 1;
UPDATE shop.products SET is_published = true WHERE id = 2;
CREATE TABLE public.wal_filler AS
SELECT g AS id, md5(g::text) AS junk FROM generate_series(1, 1000000) g;
CHECKPOINT;
```

```sql
SELECT slot_name, active, inactive_since,
       pg_size_pretty(pg_wal_lsn_diff(pg_current_wal_lsn(), restart_lsn))         AS retained_wal,
       pg_size_pretty(pg_wal_lsn_diff(pg_current_wal_lsn(), confirmed_flush_lsn)) AS behind,
       catalog_xmin
FROM pg_replication_slots;
```

```
   slot_name   | active |        inactive_since         | retained_wal | behind  | catalog_xmin
---------------+--------+-------------------------------+--------------+---------+--------------
 analytics_sub | t      |                               | 656 bytes    | 0 bytes |         1448
 search_cdc    | f      | 2026-12-17 16:48:17.273601+00 | 92 MB        | 92 MB   |         1441
```

The stopped consumer's slot keeps **92 MB** of WAL, all of the 1-million-row table it doesn't even publish, because the WAL is one stream for the whole server. Its `catalog_xmin` is also stuck. Start the indexer again: it continues **exactly where it stopped**, and nothing is lost:

```
commit 00000000/025F72B8: 1 change(s), 16 products in index
commit 00000000/025F7B00: 1 change(s), 17 products in index
```

But `behind` was **still 92 MB** after it caught up, and it would stay there until someone changed a product. The indexer only acknowledges at a `commit`, and `pgoutput` sends no commits for transactions that don't touch `shopnest_search`. On a quiet table, the slot never moves, and the WAL keeps growing.

That's what the heartbeat in `indexer.js` is for. `pg_logical_emit_message(true, …)` writes a small transactional message into the WAL. With `messages: true`, `pgoutput` sends it as `BEGIN` / `MESSAGE` / `COMMIT` to this consumer, which acknowledges the commit, and the slot moves:

```
commit 00000000/0C68E938: 0 change(s), 17 products in index

   slot_name   | active | retained_wal | behind
---------------+--------+--------------+---------
 analytics_sub | t      | 176 bytes    | 0 bytes
 search_cdc    | t      | 176 bytes    | 0 bytes
```

(Subscriptions don't need this. The apply worker also confirms the positions from keepalive messages when it has nothing pending. Debezium's equivalent is `heartbeat.interval.ms` with a heartbeat table.)

**Big transactions cost every slot.** `pg_stat_replication_slots` shows what decoding that table did:

```sql
SELECT slot_name, spill_txns, pg_size_pretty(spill_bytes) AS spilled, stream_txns, total_txns
FROM pg_stat_replication_slots;
```

```
   slot_name   | spill_txns | spilled | stream_txns | total_txns
---------------+------------+---------+-------------+------------
 analytics_sub |          0 | 0 bytes |           1 |         55
 search_cdc    |          1 | 165 MB  |           0 |         42
```

Both slots had to **decode** the 1-million-row transaction before they could know it had nothing for them. `analytics_sub` (`streaming = parallel`) streamed it as it ran. `search_cdc` didn't ask for streaming, so the transaction went over `logical_decoding_work_mem` (64 MB) and **spilled 165 MB to disk** on the primary. Big batch jobs and `CREATE TABLE … AS` on a server with many logical slots have this cost, once per slot.

### 9.6 Failover: slots live on the primary

A logical slot exists only on the server where it was created. If `db1` fails and `db2` is promoted (Lesson 14.5), `analytics_sub` and `search_cdc` **don't exist on the new primary**: the subscription can't connect, and the changes in between are lost to the consumers. PostgreSQL 17+ can keep logical slots on a standby in sync (`failover = true` on the slot or subscription, `sync_replication_slots = on` on the standby). Lesson 14.5 sets that up and shows what Patroni does with it.

---

## 10. Operating it

### 10.1 Guard the disk

A logical slot whose consumer is gone keeps WAL **until the disk is full, and then the primary stops**. Two limits, on top of monitoring:

```sql
-- ops: publisher settings (postgresql.conf / ALTER SYSTEM)
ALTER SYSTEM SET max_slot_wal_keep_size = '20GB';         -- Lesson 14.3: no slot may keep more than this
ALTER SYSTEM SET idle_replication_slot_timeout = '2d';    -- PostgreSQL 18: drop slots idle this long
SELECT pg_reload_conf();
```

What `idle_replication_slot_timeout` does, tested in the lab with `'1min'` and a forgotten slot:

```sql
SELECT pg_create_logical_replication_slot('old_experiment', 'test_decoding');
-- … more than a minute later
CHECKPOINT;
SELECT slot_name, active, inactive_since, wal_status, invalidation_reason
FROM pg_replication_slots ORDER BY 1;
```

```
   slot_name    | active |        inactive_since         | wal_status | invalidation_reason
----------------+--------+-------------------------------+------------+---------------------
 analytics_sub  | t      |                               | reserved   |
 old_experiment | f      | 2026-12-17 16:49:36.414555+00 | lost       | idle_timeout
 search_cdc     | t      |                               | reserved   |
```

```
LOG:  invalidating obsolete replication slot "old_experiment"
DETAIL:  The slot's idle time of 71s exceeds the configured "idle_replication_slot_timeout" duration of 60s.
```

```sql
SELECT * FROM pg_logical_slot_get_changes('old_experiment', NULL, NULL);
```

```
ERROR:  can no longer access replication slot "old_experiment"
DETAIL:  This replication slot has been invalidated due to "idle_timeout".
```

The check runs at checkpoints. An invalidated slot keeps no WAL, but it's **useless**: its consumer must start over (a new slot and a full copy). Both limits trade "the primary's disk fills" for "a consumer needs a rebuild". Pick values longer than your longest planned outage of a consumer (a weekend, a deploy freeze), and alert long before they're reached.

### 10.2 Health checks

Add these to Lesson 14.3's `ops/replication_health.sql`. On the publisher:

```sql
-- Logical slots: are consumers connected, and how far behind are they?
SELECT slot_name, plugin, active, inactive_since,
       pg_size_pretty(pg_wal_lsn_diff(pg_current_wal_lsn(), confirmed_flush_lsn)) AS behind,
       pg_size_pretty(pg_wal_lsn_diff(pg_current_wal_lsn(), restart_lsn))         AS retained_wal,
       age(catalog_xmin)                                                          AS catalog_xmin_age,
       wal_status, invalidation_reason
FROM pg_replication_slots
WHERE slot_type = 'logical'
ORDER BY pg_wal_lsn_diff(pg_current_wal_lsn(), restart_lsn) DESC;
```

On each subscriber:

```sql
-- Is the apply worker running, and has it hit errors or conflicts?
SELECT s.subname, s.subenabled, w.pid IS NOT NULL AS running,
       w.last_msg_receipt_time, st.apply_error_count, st.sync_error_count,
       st.confl_insert_exists + st.confl_update_exists + st.confl_multiple_unique_conflicts AS blocking_conflicts,
       st.confl_update_missing + st.confl_delete_missing                                  AS skipped_changes
FROM pg_subscription s
LEFT JOIN pg_stat_subscription w ON w.subid = s.oid AND w.worker_type = 'apply'
LEFT JOIN pg_stat_subscription_stats st ON st.subid = s.oid;
```

| Alert when | Why |
|---|---|
| A logical slot is `active = f` for more than 15 minutes | The consumer is down; WAL is piling up |
| `retained_wal` > 25% of `max_slot_wal_keep_size` | Time to act before the slot is invalidated |
| `subenabled = f`, or `running = f` while enabled | Apply stopped (`disable_on_error`) or is crash-looping (section 7.1) |
| `apply_error_count` or `skipped_changes` increases | Data is wrong or about to be |
| Row counts differ on the two sides | The initial copy or a skipped conflict lost rows (section 6.2) |

---

## 11. Where else logical replication fits

| Use | How |
|---|---|
| **Major-version upgrades with seconds of downtime** | Subscribe a new PostgreSQL 18 server to the old 16 one, let it catch up, stop writes, `setval()` the sequences, switch the app. Lesson 15.4 compares this with `pg_upgrade` |
| **Turning a physical replica into a logical one** | `pg_createsubscriber` (PostgreSQL 17+) converts a streaming standby into a subscriber, skipping the initial copy of a huge database |
| **Splitting or merging databases** | Move one seller's data out (a row filter on `seller_id`, Lesson 12.2), or combine regional databases into one |
| **Events for other services** | The **outbox pattern**: the API inserts into `shop.outbox` in the same transaction as the order, and a CDC consumer publishes those rows to a message bus. The event exists if and only if the order committed |
| **Two-way replication** | Possible (`origin = none` stops loops), but every conflict in section 7.2 becomes your problem. ShopNest doesn't do it |

---

## 12. Clean up the lab

Stop `node indexer.js` (Ctrl+C), then:

```bash
docker rm -f lab144p lab144a
docker network rm lab144net
rm -rf lab144/          # contains a dump of shopnest_dev
```

On a real publisher, remove a consumer's slot when you remove the consumer: `DROP SUBSCRIPTION` does it for subscriptions, `SELECT pg_drop_replication_slot('search_cdc')` for CDC.

---

## 13. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| `wal_level = replica` | `ERROR: logical decoding requires "wal_level" >= "logical"` | `ALTER SYSTEM SET wal_level = logical` and **restart** |
| CDC role without `BYPASSRLS` on tables with RLS | Initial copy "succeeds" with 0 rows; later `update_missing` conflicts | `ALTER ROLE shopnest_cdc BYPASSRLS`, re-create the subscription, compare counts |
| `ALTER TABLE ADD COLUMN` on the publisher first | Apply worker crash-loops: `missing replicated column` | Add on the subscriber first; drop on the publisher first |
| Table without a primary key in a publication | `UPDATE`/`DELETE` on the **primary** fail | Add a PK, or `REPLICA IDENTITY USING INDEX` / `FULL` |
| Row filter on non-key columns | `cannot update table … not part of the replica identity` on the primary | Filter in the consumer, or `REPLICA IDENTITY FULL` |
| Writing to subscriber tables | `insert_exists` stops replication | Analysts get `SELECT` only; fix by deleting the local row |
| `ALTER SUBSCRIPTION … SKIP` as a routine fix | Whole transactions silently missing | Fix the data, then `ENABLE`; `SKIP` only with a plan to repair |
| A consumer removed, its slot left behind | WAL grows until the disk is full; catalog bloat | `pg_drop_replication_slot()`; `max_slot_wal_keep_size`, `idle_replication_slot_timeout`, alerts |
| CDC consumer acknowledges before storing | Changes lost on crash | Store, **then** acknowledge; make apply idempotent |
| CDC consumer only acknowledges at its own commits | Slot never moves on quiet tables | Heartbeat with `pg_logical_emit_message` (or a heartbeat table) |
| Treating a missing column value as `NULL` | Large text/JSON fields vanish after unrelated updates | Unchanged TOAST: keep the old value or re-read the row |
| Expecting sequences on the subscriber to follow | Duplicate keys after switching to the subscriber | `setval()` before cut-over, or plain `bigint` columns |
| Matching logical connections with `replication` in `pg_hba.conf` | `no pg_hba.conf entry for … database "shopnest_dev"` | A normal line for the database name |

---

## 14. Exercises

**Q1.** After the first `CREATE SUBSCRIPTION`, `customers` had 9 rows but `products` had 0, and `pg_subscription_rel` said `r` for both. Explain the difference, and why updates to products after that were "skipped" instead of failing.

**Q2.** Product brands are coming: `shop.products` gets `brand text`, and the analysts want it. List the commands, in order, on which server. What value will existing products have on the analytics server right after, and how do you fix that?

**Q3.** The finance team wants their own copy of `shop.payments` on the analytics server, including refunds, but **without** `provider_ref`, and they want payments never to disappear from their copy, even if a row is deleted on the primary. Write the publisher and subscriber commands.

**Q4.** In `indexer.js`, swap the two lines at the end of the `commit` branch, so it acknowledges first and saves after. Describe a crash that loses a change. Then explain why the original order can apply a change twice, and why that's fine for this indexer but not for a consumer that sends "Your order shipped" emails.

**Q5.** Write one query for the on-call dashboard on the **publisher** that lists only the logical slots that need attention: inactive for more than 15 minutes, **or** more than 5 GB behind, **or** invalidated.

**Q6.** A teammate proposes `CREATE PUBLICATION shopnest_seller_3 FOR TABLE shop.orders WHERE (seller_id = 3)` to give one big seller a live copy of their orders. Will `UPDATE`s on `shop.orders` still work on the primary? What would you change, and what does the seller's copy receive when an order's `seller_id` changes from 3 to 5?

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** The initial copy runs `COPY` as `shopnest_cdc`, and `products`, `orders` and `order_items` have RLS from Lesson 13.2. `shopnest_cdc` matched no policy, so `COPY` saw zero rows. That's not an error under RLS, so the table was marked ready. `customers` has no RLS. After the copy, changes come from **decoding the WAL**, which doesn't apply RLS, so updates arrived for rows the subscriber didn't have. `update_missing` (and `delete_missing`) conflicts are logged and skipped, not errors, so the subscription kept running and drifting. Fix: `ALTER ROLE shopnest_cdc BYPASSRLS`, then truncate, re-create the subscription and compare counts.

**A2.**

```sql
-- 1. analytics server (subscriber) first
ALTER TABLE shop.products ADD COLUMN brand text;

-- 2. publisher: the migration
ALTER TABLE shop.products ADD COLUMN brand text;

-- 3. publisher: add it to the column list (SET TABLE replaces the whole list)
ALTER PUBLICATION shopnest_analytics SET TABLE
    shop.orders,
    shop.order_items,
    shop.products  (id, seller_id, category_id, sku, name, price, stock,
                    is_published, created_at, updated_at, deleted_at, brand),
    shop.customers (id, public_id, is_active, created_at, referred_by_id);
```

Right after, existing products have `brand = NULL` on the analytics server, even once sellers fill brands in on the primary, **until each product is next updated** (then the whole row, with `brand`, is sent). The column isn't backfilled. Fix it with a one-time copy, for example export `id, brand` from the primary with `\copy` and `UPDATE … FROM` a temp table on the analytics side. Since this change rewrote a migration (023) object, put step 3 in a new migration.

**A3.**

`publish` options apply to a whole publication, so adding `payments` to `shopnest_analytics` would also send its deletes. "Never disappear" needs its own publication without `delete` and `truncate`:

```sql
-- publisher (shopnest_app), in a new migration
CREATE PUBLICATION shopnest_finance FOR TABLE
    shop.payments (id, order_id, amount, status, created_at)
    WITH (publish = 'insert, update');
```

```
    Owner     | All tables | Inserts | Updates | Deletes | Truncates | Generated columns | Via root
--------------+------------+---------+---------+---------+-----------+-------------------+----------
 shopnest_app | f          | t       | t       | f       | f         | none              | f
```

Also, as `postgres`: `GRANT SELECT ON shop.payments TO shopnest_cdc;` (its RLS is bypassed by `BYPASSRLS`).

```sql
-- analytics server
CREATE TABLE shop.payments (
    id         bigint PRIMARY KEY,
    order_id   bigint        NOT NULL,
    amount     numeric(12,2) NOT NULL,
    status     text          NOT NULL,
    created_at timestamptz   NOT NULL
);
CREATE SUBSCRIPTION finance_sub
    CONNECTION 'host=10.14.4.5 port=5432 dbname=shopnest_dev user=shopnest_cdc password=cdc_pw'
    PUBLICATION shopnest_finance;
```

A second subscription means a second slot on the primary: count it against `max_replication_slots`. (One subscription can also take several publications, `PUBLICATION shopnest_analytics, shopnest_finance`, as long as the same table doesn't appear in both with different column lists.)

**A4.** Acknowledge first, save after: the indexer acknowledges commit X, then crashes before `save()`. PostgreSQL has moved `confirmed_flush_lsn` past X, so after restart it sends only what follows. The change in X is in neither the index nor the slot: **lost**, and the index is wrong until something else updates that product.

In the original order (save, then acknowledge), a crash between the two means PostgreSQL resends X after restart, and the indexer applies it again. `apply()` sets the product to the values in the row, so doing it twice gives the same result: **at-least-once delivery + idempotent apply = correct**. An email sender isn't idempotent: a replay sends "Your order shipped" twice. It needs to remember what it did, for example by recording `(order_id, 'shipped')` in a table with a unique key in the same transaction as queuing the email, and skipping duplicates (or by storing the last processed LSN with its own data, atomically).

**A5.**

```sql
SELECT slot_name, active, inactive_since, wal_status, invalidation_reason,
       pg_size_pretty(pg_wal_lsn_diff(pg_current_wal_lsn(), confirmed_flush_lsn)) AS behind
FROM pg_replication_slots
WHERE slot_type = 'logical'
  AND (   (NOT active AND inactive_since < now() - interval '15 minutes')
       OR pg_wal_lsn_diff(pg_current_wal_lsn(), confirmed_flush_lsn) > 5 * 1024^3
       OR invalidation_reason IS NOT NULL
       OR wal_status = 'lost');
```

An empty result means healthy. `inactive_since` (PostgreSQL 17+) is `NULL` while the slot is in use.

**A6.** No. `seller_id` isn't part of `orders`' replica identity (the primary key `id`), so every `UPDATE` and `DELETE` on `shop.orders` fails on the primary with `Column used in the publication WHERE expression is not part of the replica identity`, for **all** sellers, as soon as the publication exists. `shop.orders` already has a unique constraint on `(id, seller_id)` (Lesson 12.2), so:

```sql
ALTER TABLE shop.orders REPLICA IDENTITY USING INDEX orders_id_seller_key;
```

makes `seller_id` part of the identity at no extra WAL cost (both columns are `NOT NULL`, which `USING INDEX` requires). Test this on a copy first: from then on, a subscriber that finds rows by identity needs a matching unique index on `(id, seller_id)`.

When an order's `seller_id` changes from 3 to 5, the old row matched the filter and the new one doesn't, so the seller's copy receives a **`DELETE`** of that order. The order simply disappears from their copy, which is the right result for "only seller 3's orders".

</details>

---

## Summary

- **Logical replication** sends **row changes**, decoded from the WAL on the primary, in commit order, whole transactions only. It needs **`wal_level = logical`** (a restart).
- A **logical slot** remembers how far its consumer got (`confirmed_flush_lsn`) and keeps WAL (`restart_lsn`) **and** old catalog rows (`catalog_xmin`) until then.
- **Replica identity** decides what an `UPDATE`/`DELETE` says about the old row: the primary key by default, everything with `FULL`. Tables without one can't replicate updates and deletes.
- A **publication** lists tables, **columns** (leave personal data out) and optionally **rows**. A **subscription** copies the tables once, then streams changes. **DDL, sequences and large objects are not replicated**: create tables on the subscriber, add columns there first.
- Traps found in this lesson: **RLS** makes the initial copy silently empty (`BYPASSRLS` for the CDC role); a **new column** crash-loops the subscriber; **local writes** cause conflicts that stop apply (`disable_on_error`, PostgreSQL 18's conflict stats); a **row filter** on non-key columns blocks updates **on the primary**.
- **CDC** reads a `pgoutput` slot directly. Store, **then** acknowledge, and make applying idempotent (at-least-once). Send **heartbeats** so quiet slots move, and handle **unchanged TOAST** columns.
- **Slots are a liability**: alert on inactive and lagging slots, set `max_slot_wal_keep_size` and `idle_replication_slot_timeout`, drop slots with their consumers. They also don't survive failover by default.

**Next:** [Lesson 14.5: High Availability & Failover](./5_high_availability_failover.md). The primary dies at 3 AM. You'll let Patroni promote `db2` automatically, and make sure `analytics_sub` and `search_cdc` follow it to the new primary.
