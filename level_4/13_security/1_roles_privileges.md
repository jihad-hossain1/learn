# Lesson 13.1: Roles & Privileges

> **Level:** Production · **Time:** about 75 minutes · **Needs:** Lessons 1.2 (`shopnest_app`), 1.4 (roles, the three locks, default privileges), 8.1–8.3 (functions, procedures, the audit trigger), 11.3 (`email_jobs`), 12.1 (partitioned `audit_log`), 12.2 (sellers), 12.3 (soft delete, price history)

## What you'll learn

1. Why the role your API connects as is your **blast radius**, measured on what an injected statement can do today
2. **Least privilege** for ShopNest: an owner for migrations, a runtime role for the API, a jobs role, analysts and named human admins
3. What **only an owner** can do, and the privileges **`PUBLIC`** quietly gets by default
4. **Column-level privileges**: products can't move to another seller, analysts can't see emails
5. **`SECURITY DEFINER`** functions: let a role do one thing it otherwise can't, safely (`search_path`, `session_user`)
6. PostgreSQL 16+ **membership options** (`INHERIT`, `SET`) and PostgreSQL 17+ **`MAINTAIN`**
7. **Auditing** privileges: `\dp`, `\ddp`, `has_*_privilege()`, and an ownership-drift check
8. **`ops/roles.sql`** and **migration 021**

> 🔄 This lesson adds **`ops/roles.sql`** (cluster-level roles, run once as `postgres`, section 4) and **migration 021** (grants, run as `shopnest_app`, section 5). Afterwards the **API connects as `shopnest_web`**, scheduled jobs as `shopnest_jobs`. Migrations and seeds still run as `shopnest_app`, unchanged.
>
> ⚠️ Output is from PostgreSQL 18 in Docker. `GRANT … WITH INHERIT/SET` needs PostgreSQL 16+, and `MAINTAIN` needs 17+.

---

## 1. The ShopNest problem

Since Lesson 1.2, one role has done everything: `shopnest_app` owns every table, runs every migration, and is the role the API connects as. Lesson 1.2 said "never connect as `postgres`", and we didn't, but `shopnest_app` is nearly as dangerous for ShopNest's own data, because **the owner of an object can do anything to it**.

Suppose one endpoint has an SQL injection bug (Lesson 13.4) and an attacker can run any statement through it. Here's what that statement could do. Run this as `shopnest_app`, inside a transaction we roll back:

```sql
BEGIN;
SELECT current_user, count(*) AS audit_rows FROM shop.audit_log;
ALTER TABLE shop.orders DISABLE TRIGGER orders_audit_trg;            -- stop auditing
UPDATE shop.orders SET total_amount = 0.01 WHERE id = 1;             -- unlogged change
DELETE FROM shop.audit_log WHERE table_name = 'orders';              -- erase the history
TRUNCATE shop.payments, shop.email_jobs;
DROP TABLE shop.archived_orders;
CREATE FUNCTION shop.backdoor() RETURNS void LANGUAGE sql AS 'SELECT 1';
SELECT count(*) AS audit_rows FROM shop.audit_log;
ROLLBACK;
```

```
 current_user | audit_rows
--------------+------------
 shopnest_app |         73

ALTER TABLE
UPDATE 1
DELETE 14
TRUNCATE TABLE
DROP TABLE
CREATE FUNCTION
 audit_rows
------------
         59
```

Every statement succeeded. The attacker turned off the audit trigger, changed an order without a trace, deleted the audit rows for orders, emptied the payments table, dropped the archive and planted a function. The audit log from Lesson 8.3 is useless as evidence if the role it's meant to watch can rewrite it.

The API doesn't need any of these powers. It never drops tables, never disables triggers and never reads the audit log. The fix is the oldest rule in security:

> **Least privilege:** every role gets exactly the privileges its job needs, and nothing more.

---

## 2. One role per job

```
                      ┌────────────────────────────────────────────┐
                      │ shopnest_app   owns every object            │
 migrations, seeds ──▶│ (LOGIN, used only by the deploy pipeline)  │
                      └────────────────────────────────────────────┘
                          ▲ SET ROLE (explicit, logged)
 dba_rahim ──▶ shopnest_admin ──▶ shopnest_readonly, pg_monitor, pg_signal_backend

 API servers  ──▶ shopnest_web    SELECT/INSERT/UPDATE on what the API uses; owns nothing
 cron / jobs  ──▶ shopnest_jobs   archiving, email reaper, matview refresh, partitions
 report_user  ──▶ shopnest_readonly   SELECT, minus customers' personal data
```

| Role | Login? | Who uses it | Can |
|---|---|---|---|
| `shopnest_app` | Yes | Migrations and seeds (CI or a deploy host) | Everything on ShopNest's objects: it **owns** them |
| `shopnest_web` | Yes | The Node.js API | Read and write the rows the API works with. No DDL, no `TRUNCATE`, no audit log |
| `shopnest_jobs` | Yes | Scheduled jobs | Archive old orders, reset stuck email jobs, refresh the dashboard, create partitions |
| `shopnest_readonly` | No | Group for analysts (Lesson 1.4) | Read everything except customers' personal columns |
| `report_user` | Yes | The analyst | Member of `shopnest_readonly`, read-only sessions |
| `shopnest_admin` | No | Group for staff DBAs | Monitor and cancel sessions, read like an analyst, **become** the owner on purpose |
| `dba_rahim` | Yes | One person | Member of `shopnest_admin` |

Two design choices:

- **The owner keeps its name.** `shopnest_app` stays the owner, so every `psql -U shopnest_app -f migrations/…` command from earlier lessons still works. The API changes one thing: its connection string now says `shopnest_web`.
- **The runtime role owns nothing.** That's the important line in the table. Owners can `ALTER`, `DROP` and `GRANT`, and (Lesson 13.2) they **bypass row-level security** by default. A role that owns nothing can only do what it's been granted.

---

## 3. How the checks work

### 3.1 What only the owner can do

Privileges (`SELECT`, `INSERT`, `UPDATE`, `DELETE`, `TRUNCATE`, `REFERENCES`, `TRIGGER`, `MAINTAIN`, `EXECUTE`, `USAGE`, `CREATE`, `CONNECT`, `TEMPORARY`) can be granted. Some things **can't be granted at all**. They belong to the owner (and superusers):

- `ALTER` and `DROP` the object, including `ALTER TABLE … DISABLE TRIGGER`
- `GRANT` and `REVOKE` privileges on it
- `CREATE INDEX` on it
- `VACUUM`, `ANALYZE`, `CLUSTER`, `REINDEX`, `REFRESH MATERIALIZED VIEW`, unless the role has the `MAINTAIN` privilege (PostgreSQL 17+, section 5.3)
- Change its owner (`ALTER … OWNER TO`, also requires membership in the new owner)

There's one more, and it surprised me while testing this lesson: **the owner of a schema can `DROP` any object in it**, even one owned by someone else. A table created by `postgres` in the `shop` schema:

```sql
-- as postgres
CREATE TABLE shop.t_by_postgres (id int);

SET ROLE shopnest_app;                                      -- owns the schema, not the table
ALTER TABLE shop.t_by_postgres ADD COLUMN note text;        -- ERROR:  must be owner of table t_by_postgres
GRANT SELECT ON shop.t_by_postgres TO shopnest_web;         -- ERROR:  permission denied for table t_by_postgres
SELECT * FROM shop.t_by_postgres;                           -- ERROR:  permission denied for table t_by_postgres
DROP TABLE shop.t_by_postgres;                              -- DROP TABLE  ✔
```

So ownership of the **schema** matters as much as ownership of the tables. Never give a runtime role ownership of, or `CREATE` on, a schema.

### 3.2 What `PUBLIC` gets for free

`PUBLIC` means "every role, including ones created tomorrow". PostgreSQL grants it a few things by default:

| Object | `PUBLIC` gets by default | ShopNest after this lesson |
|---|---|---|
| Database | `CONNECT`, `TEMPORARY` | Revoked. Each role is granted `CONNECT`; nobody needs temp tables |
| Schema `public` | `USAGE` (and, before PG 15, `CREATE`) | Fine as is: ShopNest doesn't use it |
| Functions and procedures | **`EXECUTE`** | Revoked. Each role is granted the functions it calls |
| Languages (`plpgsql`, `sql`) | `USAGE` | Fine as is |
| Tables, sequences, schemas you create | Nothing | Nothing |

`EXECUTE` is the one people forget. Today any role that can connect can call `shop.archive_old_orders()`. Here are the functions' access lists before this lesson:

```sql
SELECT p.oid::regprocedure, p.proacl FROM pg_proc p WHERE pronamespace = 'shop'::regnamespace;
```

```
                               oid                               | proacl
-----------------------------------------------------------------+--------
 apply_discount(numeric,numeric)                                 |
 archive_old_orders(timestamp with time zone,integer,integer)    |
 …
```

An empty (`NULL`) `proacl` means "the defaults", and for functions the defaults are **the owner and `PUBLIC`**.

---

## 4. `ops/roles.sql`: the roles

Roles belong to the **whole server** (every database on it), and creating them needs a superuser or `CREATEROLE`. So they don't go into `migrations/`, which run as `shopnest_app` against one database. Create `ops/roles.sql`:

```sql
-- ops/roles.sql
-- Cluster-level roles for ShopNest (Lesson 13.1). Run as a superuser, once per server:
--   psql -h localhost -U postgres -d shopnest_dev -v ON_ERROR_STOP=1 \
--        -v web_pw="$WEB_PW" -v jobs_pw="$JOBS_PW" -v rahim_pw="$RAHIM_PW" -f ops/roles.sql
-- Roles belong to the whole server, not to one database, so they live outside migrations/.

-- 1. Login roles for software: one per job, none of them owns anything
CREATE ROLE shopnest_web  LOGIN PASSWORD :'web_pw'  CONNECTION LIMIT 80;   -- the API
CREATE ROLE shopnest_jobs LOGIN PASSWORD :'jobs_pw' CONNECTION LIMIT 5;    -- scheduled jobs

-- 2. Humans: a group role, and one login per person
CREATE ROLE shopnest_admin NOLOGIN;
CREATE ROLE dba_rahim LOGIN PASSWORD :'rahim_pw';
GRANT shopnest_admin TO dba_rahim;

-- Admins can BECOME the owner (SET ROLE shopnest_app), but don't hold its powers by default
GRANT shopnest_app TO shopnest_admin WITH INHERIT FALSE, SET TRUE;
-- Day to day they read like analysts and can watch and cancel sessions
GRANT shopnest_readonly, pg_monitor, pg_signal_backend TO shopnest_admin;

-- 3. Per-role safety settings (applied when the role connects)
ALTER ROLE shopnest_web  SET statement_timeout = '5s';
ALTER ROLE shopnest_web  SET idle_in_transaction_session_timeout = '15s';
ALTER ROLE shopnest_jobs SET statement_timeout = '30min';
ALTER ROLE report_user   SET statement_timeout = '2min';
ALTER ROLE report_user   SET default_transaction_read_only = on;
```

```bash
export WEB_PW='web_dev_pw' JOBS_PW='jobs_dev_pw' RAHIM_PW='rahim_dev_pw'   # dev only; real ones from your secret store
psql -h localhost -U postgres -d shopnest_dev -v ON_ERROR_STOP=1 \
     -v web_pw="$WEB_PW" -v jobs_pw="$JOBS_PW" -v rahim_pw="$RAHIM_PW" -f ops/roles.sql
```

### 4.1 Passwords stay out of the repository

`:'web_pw'` is a psql variable, quoted as a string literal. The file in Git contains no password. Two more facts about passwords:

- PostgreSQL stores them as **SCRAM-SHA-256** hashes (the default since PG 14), as `pg_dumpall --roles-only` shows: `PASSWORD 'SCRAM-SHA-256$4096:…'`.
- A plaintext `CREATE ROLE … PASSWORD '…'` can end up in the **server log** if `log_statement` is `ddl` or `all`, and in your shell history. To change a password by hand, use psql's `\password shopnest_web`: it hashes the password on your machine and sends only the hash.

Lesson 13.3 covers how these passwords are checked (`pg_hba.conf`) and where to keep them.

### 4.2 Membership options (PostgreSQL 16+)

Since PG 16, every membership grant has three options:

| Option | Meaning | Default |
|---|---|---|
| `INHERIT` | The member **automatically** has the role's privileges | `TRUE` (follows the member's `INHERIT` attribute) |
| `SET` | The member may `SET ROLE` to the role | `TRUE` |
| `ADMIN` | The member may grant the role to others | `FALSE` |

`GRANT shopnest_app TO shopnest_admin WITH INHERIT FALSE, SET TRUE` means a DBA can become the owner, but only by saying so:

```sql
SELECT r.rolname AS member, g.rolname AS role, m.inherit_option, m.set_option
FROM   pg_auth_members m
JOIN   pg_roles r ON r.oid = m.member
JOIN   pg_roles g ON g.oid = m.roleid
WHERE  r.rolname !~ '^pg_' ORDER BY 1, 2;
```

```
     member     |       role        | inherit_option | set_option
----------------+-------------------+----------------+------------
 dba_rahim      | shopnest_admin    | t              | t
 report_user    | shopnest_readonly | t              | t
 shopnest_admin | pg_monitor        | t              | t
 shopnest_admin | pg_signal_backend | t              | t
 shopnest_admin | shopnest_app      | f              | t
 shopnest_admin | shopnest_readonly | t              | t
```

Section 7 shows what that does in practice.

> PG 16 also narrowed `CREATEROLE`: a role with it can now manage only the roles **it created** (it gets `ADMIN` on them automatically), not every non-superuser role. Hand `CREATEROLE` to a "user manager" role if you need one, never to an application role.

### 4.3 Settings per role

`ALTER ROLE … SET` stores a setting that applies whenever that role connects:

```
\drds
                            List of settings
     Role      |   Database   |                Settings
---------------+--------------+-----------------------------------------
 report_user   |              | statement_timeout=2min                 +
               |              | default_transaction_read_only=on
 shopnest_jobs |              | statement_timeout=30min
 shopnest_web  |              | statement_timeout=5s                   +
               |              | idle_in_transaction_session_timeout=15s
               | shopnest_dev | search_path=shop, analytics, public
```

- **`shopnest_web`: 5 s.** No API request should run a 5-second query. One that does is a bug (or an attack, like `pg_sleep(600)`), and it's better cancelled than holding a connection and locks.
- **`idle_in_transaction_session_timeout`** ends a session that left a transaction open, a classic way an app bug holds locks and blocks `VACUUM` (Lesson 11.6).
- **`report_user`: read-only.** An analyst's tool can't change data even if they try.

A session can still `SET statement_timeout` itself. These are defaults, not hard limits, so they protect you from accidents and simple attacks, not from a determined one.

---

## 5. Migration 021: the grants

Create `migrations/021_least_privilege.sql`:

```sql
-- migrations/021_least_privilege.sql
-- Least privilege (Lesson 13.1). Run as the owner, shopnest_app, after ops/roles.sql.
-- shopnest_app keeps owning everything; the API moves to shopnest_web, scheduled jobs to shopnest_jobs.

-- ---------------------------------------------------------------
-- 1. Close the doors PUBLIC (= every role) gets by default
-- ---------------------------------------------------------------
REVOKE ALL ON DATABASE shopnest_dev FROM PUBLIC;                    -- CONNECT and TEMPORARY
GRANT CONNECT ON DATABASE shopnest_dev TO shopnest_web, shopnest_jobs, shopnest_admin;

REVOKE EXECUTE ON ALL ROUTINES IN SCHEMA shop FROM PUBLIC;          -- functions and procedures
ALTER DEFAULT PRIVILEGES FOR ROLE shopnest_app
    REVOKE EXECUTE ON ROUTINES FROM PUBLIC;                         -- and future ones (no IN SCHEMA!)

GRANT USAGE ON SCHEMA shop TO shopnest_web, shopnest_jobs;

-- ---------------------------------------------------------------
-- 2. shopnest_web: what the API actually does
-- ---------------------------------------------------------------
-- Reference data and read-only tables
GRANT SELECT ON shop.categories, shop.tags, shop.order_statuses, shop.sellers,
                shop.published_catalog, shop.product_price_history,
                shop.payments, shop.archived_orders
    TO shopnest_web;

-- Customers sign up and edit their profile; nobody deletes them from the API
GRANT SELECT, INSERT, UPDATE ON shop.customers, shop.email_jobs TO shopnest_web;

-- Products: soft delete only (Lesson 12.3), and a product can never move to another seller
GRANT SELECT, INSERT ON shop.products TO shopnest_web;
GRANT UPDATE (category_id, sku, name, description, price, compare_at_price, stock,
              weight_grams, is_published, attributes, image_paths, deleted_at)
    ON shop.products TO shopnest_web;

-- Orders: created at checkout, then only their status changes
GRANT SELECT, INSERT ON shop.orders TO shopnest_web;
GRANT UPDATE (status) ON shop.orders TO shopnest_web;

GRANT SELECT, INSERT, UPDATE, DELETE ON shop.order_items, shop.product_tags, shop.flash_sales
    TO shopnest_web;

GRANT EXECUTE ON FUNCTION shop.calculate_cart_total(text[], integer[], timestamptz),
                          shop.effective_price(bigint, timestamptz),
                          shop.apply_discount(numeric, numeric),
                          shop.process_payment_result(bigint, numeric, text, text)
    TO shopnest_web;

-- ---------------------------------------------------------------
-- 3. shopnest_jobs: nightly archiving, the email reaper, dashboard refresh, partitions
-- ---------------------------------------------------------------
GRANT SELECT, DELETE ON shop.orders, shop.payments TO shopnest_jobs;
GRANT UPDATE (status) ON shop.orders TO shopnest_jobs;    -- SELECT … FOR UPDATE needs an UPDATE privilege
GRANT SELECT ON shop.order_items TO shopnest_jobs;
GRANT SELECT, INSERT ON shop.archived_orders TO shopnest_jobs;
GRANT SELECT, UPDATE ON shop.email_jobs TO shopnest_jobs;
GRANT MAINTAIN ON shop.daily_sales_mv TO shopnest_jobs;   -- REFRESH without owning it (PostgreSQL 17+)

GRANT EXECUTE ON PROCEDURE shop.archive_old_orders(timestamptz, integer, integer) TO shopnest_jobs;
GRANT EXECUTE ON FUNCTION  shop.create_audit_log_partitions(integer, timestamptz) TO shopnest_jobs;

-- ---------------------------------------------------------------
-- 4. Analysts: no personal data
-- ---------------------------------------------------------------
REVOKE SELECT ON shop.customers FROM shopnest_readonly;
GRANT SELECT (id, public_id, is_active, created_at, updated_at, referred_by_id)
    ON shop.customers TO shopnest_readonly;

-- ---------------------------------------------------------------
-- 5. Functions that must do more than their caller may: SECURITY DEFINER
--    Always with a fixed search_path that ends in pg_temp.
-- ---------------------------------------------------------------
-- The audit trigger writes to audit_log; shopnest_web can't touch audit_log at all.
-- current_user would now always be 'shopnest_app', so the fallback becomes session_user.
CREATE OR REPLACE FUNCTION shop.log_audit()
RETURNS trigger
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
DECLARE
    v_actor text := coalesce(nullif(current_setting('app.user_id', true), ''), session_user);
BEGIN
    IF TG_OP = 'INSERT' THEN
        INSERT INTO shop.audit_log (table_name, record_id, action, changed_by, new_data)
        VALUES (TG_TABLE_NAME, NEW.id, TG_OP, v_actor, to_jsonb(NEW));
    ELSIF TG_OP = 'UPDATE' THEN
        IF OLD IS NOT DISTINCT FROM NEW THEN
            RETURN NULL;
        END IF;
        INSERT INTO shop.audit_log (table_name, record_id, action, changed_by, old_data, new_data)
        VALUES (TG_TABLE_NAME, NEW.id, TG_OP, v_actor, to_jsonb(OLD), to_jsonb(NEW));
    ELSE
        INSERT INTO shop.audit_log (table_name, record_id, action, changed_by, old_data)
        VALUES (TG_TABLE_NAME, OLD.id, TG_OP, v_actor, to_jsonb(OLD));
    END IF;
    RETURN NULL;
END;
$$;

-- Price history is written only by its trigger
ALTER FUNCTION shop.track_price_history()
    SECURITY DEFINER SET search_path = pg_catalog, pg_temp;

-- Payments are written only through the webhook function
ALTER FUNCTION shop.process_payment_result(bigint, numeric, text, text)
    SECURITY DEFINER SET search_path = pg_catalog, pg_temp;

-- Creating a partition needs the owner of shop.audit_log
ALTER FUNCTION shop.create_audit_log_partitions(integer, timestamptz)
    SECURITY DEFINER SET search_path = pg_catalog, pg_temp;
```

```bash
psql -h localhost -U shopnest_app -d shopnest_dev \
     -v ON_ERROR_STOP=1 -1 -f migrations/021_least_privilege.sql
```

Then change the API's connection string:

```bash
# .env
DATABASE_URL=postgresql://shopnest_web:web_dev_pw@localhost:5432/shopnest_dev
```

The rest of this section explains the parts that aren't obvious.

### 5.1 The default-privileges trap

Section 1 of the migration revokes `EXECUTE` from `PUBLIC` on today's functions **and** on future ones. The future part has a trap. The obvious version, with `IN SCHEMA`, is accepted and does **nothing**:

```sql
SET ROLE shopnest_app;
ALTER DEFAULT PRIVILEGES IN SCHEMA shop REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC;
CREATE FUNCTION shop.t_f() RETURNS int LANGUAGE sql AS 'SELECT 1';
SELECT proacl FROM pg_proc WHERE proname = 't_f';
```

```
ALTER DEFAULT PRIVILEGES
 proacl
--------
                          ← NULL: PUBLIC can still execute it
```

Per-schema default privileges can only **add** to the global defaults, and `PUBLIC`'s `EXECUTE` is a global default. Only the form **without** `IN SCHEMA` removes it:

```sql
ALTER DEFAULT PRIVILEGES REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC;
CREATE FUNCTION shop.t_f() RETURNS int LANGUAGE sql AS 'SELECT 1';
SELECT proacl FROM pg_proc WHERE proname = 't_f';
```

```
            proacl
-------------------------------
 {shopnest_app=X/shopnest_app}
```

Now each new function is callable only by its owner until a migration grants it.

**Why no default `INSERT/UPDATE/DELETE` for `shopnest_web`?** Lesson 1.4 added `ALTER DEFAULT PRIVILEGES … GRANT SELECT ON TABLES TO shopnest_readonly`, and that stays. For the API, ShopNest chooses the opposite: a new table gets **no** API privileges until its migration says which ones. If someone forgets, the first request fails loudly with `permission denied for table coupons`, and the fix is one line in the migration. A forgotten restriction would fail silently, which is worse.

So the ShopNest rule from now on: **a migration that creates a table or function also contains its `GRANT`s.**

### 5.2 Table, column and sequence privileges for the API

**Column-level `UPDATE`.** `shopnest_web` may update a product's price or stock, but not `seller_id`, `id` or `created_at`. A bug or an attacker that tries to move Dhaka Crafts' mug to River Loom:

```sql
UPDATE shop.products SET seller_id = 3 WHERE id = 19;
```

```
ERROR:  permission denied for table products
```

That's the same guarantee as Lesson 12.2's composite foreign keys, one level higher: the API can't even try. Orders are similar: once placed, only `status` changes.

**No `DELETE` on products.** Since Lesson 12.3, products are soft-deleted (`UPDATE … SET deleted_at = now()`). With no `DELETE` privilege, a hard delete is impossible from the API, not just discouraged.

**Sequences.** Identity columns (`GENERATED ALWAYS AS IDENTITY`, every ShopNest table) need **no sequence grant** for `INSERT`. A `serial` column does:

```sql
INSERT INTO shop.sellers (slug, display_name) VALUES ('test-seller', 'Test');   -- identity: INSERT 0 1
INSERT INTO shop.t_serial (v) VALUES ('x');      -- serial: ERROR:  permission denied for sequence t_serial_id_seq
```

One catch that bit me while testing: **`currval()`** on an identity column's sequence still checks the sequence:

```sql
INSERT INTO shop.customers (email, full_name) VALUES ('sumi@mail.com', 'Sumi Akter');
INSERT INTO shop.orders (customer_id, seller_id, status, total_amount)
VALUES (currval(pg_get_serial_sequence('shop.customers', 'id')), 2, 'pending', 21.00);
```

```
INSERT 0 1
ERROR:  permission denied for sequence customers_id_seq
```

Seed 007 uses `currval()`, and that's fine because it runs as the owner. App code should use **`RETURNING id`** instead, which needs no extra privilege and works with any number of rows.

### 5.3 The jobs role

Three things came up while giving `shopnest_jobs` "just enough":

**`SELECT … FOR UPDATE` needs an `UPDATE` privilege.** `archive_old_orders` locks its batch with `FOR UPDATE SKIP LOCKED`. With only `SELECT, DELETE` on `orders`:

```
ERROR:  permission denied for table orders
```

The rule: row locks need `UPDATE` on at least one column. `GRANT UPDATE (status)` is enough.

**Cascades don't need privileges.** The procedure deletes orders, and `order_items` rows go with them (`ON DELETE CASCADE`). `shopnest_jobs` has only `SELECT` on `order_items`, but the delete works and the items are gone: referential actions run with the owner's rights. (The audit trigger fires too, and works because it's `SECURITY DEFINER`, section 5.5.)

**`MAINTAIN` (PostgreSQL 17+)** allows `REFRESH MATERIALIZED VIEW`, `VACUUM`, `ANALYZE`, `CLUSTER`, `REINDEX` and `LOCK TABLE` without owning the object. Before PG 17, refreshing a materialized view required its owner.

```sql
-- as shopnest_jobs
REFRESH MATERIALIZED VIEW CONCURRENTLY shop.daily_sales_mv;   -- REFRESH MATERIALIZED VIEW
SELECT shop.create_audit_log_partitions(4);                   -- 1   (created audit_log_2027_04, owned by shopnest_app)
CALL shop.archive_old_orders(now() - interval '5 days', 100);
```

```
NOTICE:  Archived batch of 5 orders (total: 5)
 p_archived_count
------------------
                5
```

Lesson 12.1's monthly **retention** job (`DROP TABLE` of old partitions) is owner-only. It stays with `shopnest_app`, run by the deploy pipeline. `DROP` can't be granted.

### 5.4 Analysts: column privileges

`shopnest_readonly` had `SELECT` on all of `shop.customers`. Migration 021 swaps that for a column list without `email`, `full_name`, `phone` and `date_of_birth`. **The table-level grant has to be revoked first**: a table-level `SELECT` covers every column, and column grants can't take anything away from it.

```sql
-- as report_user
SELECT * FROM shop.customers LIMIT 1;
```

```
ERROR:  permission denied for table customers
```

```sql
SELECT id, is_active, created_at FROM shop.customers ORDER BY id LIMIT 2;   -- works
SELECT count(*) FROM shop.customers;                                         -- works: no column is read
UPDATE shop.orders SET status = 'paid' WHERE id = 1;
```

```
ERROR:  cannot execute UPDATE in a read-only transaction
```

`SELECT *` fails because `*` includes columns they can't read. Analysts must list columns, which is better practice anyway. The read-only error comes from the role setting in `ops/roles.sql`.

> ⚠️ Lesson 1.4's default privileges still give `shopnest_readonly` `SELECT` on every **new** table. If a future table holds personal data (say, `seller_payout_accounts`), its migration must `REVOKE` that again. Add it to your migration review checklist.

### 5.5 `SECURITY DEFINER`: doing one thing the caller can't

`shopnest_web` has no privileges on `shop.audit_log`, yet every product update must write an audit row. Before the migration, the trigger function ran with the **caller's** rights (`SECURITY INVOKER`, the default). Here's an update as `shopnest_web` with the old function:

```
UPDATE shop.orders SET total_amount = total_amount + 1 WHERE id = 1;
ERROR:  permission denied for table audit_log
CONTEXT:  SQL statement "INSERT INTO shop.audit_log (…)"
PL/pgSQL function log_audit() line 18 at SQL statement
```

A `SECURITY DEFINER` function runs with the rights of its **owner** (`shopnest_app`). The API can now update products and orders, and the trigger writes the audit row, but the API still can't read, change or delete the audit log directly. Migration 021 uses the same pattern three more times:

| Function | Caller | What it can do that the caller can't |
|---|---|---|
| `log_audit()` | any writer | Insert into `audit_log` |
| `track_price_history()` | any writer of `products` | Write `product_price_history` (the API only reads it) |
| `process_payment_result()` | `shopnest_web` | Insert into `payments`, but only after checking the order, status and amount |
| `create_audit_log_partitions()` | `shopnest_jobs` | `CREATE TABLE … PARTITION OF shop.audit_log` (owner-only) |

`process_payment_result()` shows the general idea: the API can't insert payments at will. It can only call a function that checks the order is pending and the amount matches:

```sql
-- as shopnest_web, in a transaction
SELECT * FROM shop.process_payment_result(:order_id, 21.00, 'captured', 'pay_test_1');
INSERT INTO shop.payments (order_id, amount, status) VALUES (:order_id, 21.00, 'captured');
```

```
 outcome | payment_id |    detail_msg
---------+------------+-------------------
 paid    |          1 | Order marked paid

ERROR:  permission denied for table payments
```

> A trigger function needs no `EXECUTE` grant: the privilege is checked when the trigger is **created** (by the owner), not when it fires. That's why `log_audit()` can have `EXECUTE` revoked from everyone and still work for every writer.

Three rules make `SECURITY DEFINER` safe.

**Rule 1: `current_user` changes inside it.** The old fallback, `coalesce(app.user_id, current_user)`, would now record every change as `shopnest_app`. A diagnostic function shows the difference:

```sql
-- as shopnest_web
SELECT current_user, session_user;     -- shopnest_web | shopnest_web
SELECT * FROM shop.whoami();           -- a SECURITY DEFINER function returning both
```

```
 current_user_ | session_user_
---------------+---------------
 shopnest_app  | shopnest_web
```

`session_user` is the role that **logged in**, so migration 021 uses it. When the app sets `app.user_id` (Lesson 8.3), that still wins.

**Rule 2: fix the `search_path`, and put `pg_temp` last.** If a definer function uses unqualified names, the **caller** can redirect them. Here's a function that checks whether a seller is active, with `SET search_path = shop`, which looks safe. River Loom (seller 3) is suspended. Run as `shopnest_web`, given `TEMPORARY` for the demo:

```sql
SELECT shop.t_seller_is_active(3) AS real_answer;          -- f

CREATE TEMP TABLE sellers (id bigint, status text);
INSERT INTO sellers VALUES (3, 'active');
GRANT SELECT ON sellers TO shopnest_app;                    -- let the function's owner read it
SELECT shop.t_seller_is_active(3) AS hijacked;
```

```
 hijacked
----------
 t
```

Unless `pg_temp` is listed explicitly, PostgreSQL searches the session's **temporary schema first** for tables and views. The function, running as the owner, trusted a table the attacker controlled. With `SET search_path = shop, pg_temp` the same trick returns `f`. Migration 021 goes further: `search_path = pg_catalog, pg_temp`, so every ShopNest name **must** be schema-qualified (all four functions already are), and revoking `TEMPORARY` (section 5, part 1) removes the attacker's tool entirely.

**Rule 3: revoke `EXECUTE` from `PUBLIC`, and grant it to exactly who needs it.** A definer function is a door into the owner's rights. Migration 021 revokes `EXECUTE` from `PUBLIC` on every function, then grants `process_payment_result` to `shopnest_web` only, and `create_audit_log_partitions` to `shopnest_jobs` only.

One limit: **procedures that `COMMIT` can't be `SECURITY DEFINER`**:

```
CALL shop.t_proc();      -- a SECURITY DEFINER procedure that runs COMMIT
ERROR:  invalid transaction termination
```

That's why `archive_old_orders` (which commits each batch, Lesson 8.2) stays `SECURITY INVOKER`, and `shopnest_jobs` gets the table privileges it needs (section 5.3).

---

## 6. Replaying the attack

Connect as the API:

```bash
psql -h localhost -U shopnest_web -d shopnest_dev
```

The statements from section 1, plus a few more:

```sql
ALTER TABLE shop.orders DISABLE TRIGGER orders_audit_trg;
DELETE FROM shop.audit_log WHERE table_name = 'orders';
SELECT count(*) FROM shop.audit_log;
TRUNCATE shop.payments, shop.email_jobs;
DROP TABLE shop.archived_orders;
CREATE FUNCTION shop.backdoor() RETURNS void LANGUAGE sql AS 'SELECT 1';
CREATE TEMP TABLE sellers (id bigint, status text);
DELETE FROM shop.orders WHERE id = 1;
UPDATE shop.products SET seller_id = 3 WHERE id = 19;
DELETE FROM shop.products WHERE id = 19;
CALL shop.archive_old_orders(now());
SET ROLE shopnest_app;
SELECT pg_sleep(6);
```

```
ERROR:  must be owner of table orders
ERROR:  permission denied for table audit_log
ERROR:  permission denied for table audit_log
ERROR:  permission denied for table payments
ERROR:  must be owner of table archived_orders
ERROR:  permission denied for schema shop
ERROR:  permission denied to create temporary tables in database "shopnest_dev"
ERROR:  permission denied for table orders
ERROR:  permission denied for table products
ERROR:  permission denied for table products
ERROR:  permission denied for procedure archive_old_orders
ERROR:  permission denied to set role "shopnest_app"
ERROR:  canceling statement due to statement timeout
```

Every one is refused. And the API's real work still succeeds:

```sql
BEGIN;
SET LOCAL app.user_id = 'seller:dhaka-crafts:karim';
UPDATE shop.products SET price = 10.50 WHERE id = 19;             -- UPDATE 1
UPDATE shop.products SET deleted_at = now() WHERE id = 20;        -- UPDATE 1 (soft delete)
SELECT price, valid FROM shop.product_price_history WHERE product_id = 19 ORDER BY lower(valid);
ROLLBACK;
```

```
 price |                               valid
-------+-------------------------------------------------------------------
  9.50 | ["2026-12-17 15:07:49.436276+00","2026-12-17 15:18:00.696515+00")
 10.50 | ["2026-12-17 15:18:00.696515+00",)
```

The price-history trigger wrote rows the API itself can't write.

**What least privilege does *not* stop:** the API can still read and change the data it legitimately works with. An injection in the product editor can still set every price to 0.01 (`UPDATE` on `price` is granted), and a forgotten `WHERE seller_id = …` still shows one seller another seller's orders (Lesson 12.2, section 5.6). Least privilege limits **what kind** of damage is possible. Lesson 13.2 (row-level security) limits **which rows**, and Lesson 13.4 stops the injection itself.

---

## 7. Humans: named logins and `SET ROLE`

People get their **own** login (`dba_rahim`), never a shared one, so `pg_stat_activity`, the server log and the audit log say who did what. Day to day, Rahim can monitor and read:

```sql
-- as dba_rahim
SELECT count(*) FROM shop.orders;                                  -- 14 (via shopnest_readonly)
SELECT pid, usename, state FROM pg_stat_activity WHERE datname = 'shopnest_dev';   -- every session (pg_monitor)
SELECT email FROM shop.customers LIMIT 1;                          -- ERROR:  permission denied for table customers
UPDATE shop.products SET stock = stock + 1 WHERE id = 19;          -- ERROR:  permission denied for table products
DROP TABLE shop.tags;                                              -- ERROR:  must be owner of table tags
```

Membership in `shopnest_app` is `INHERIT FALSE`, so none of the owner's powers apply **until he asks for them**:

```sql
SET ROLE shopnest_app;
SELECT current_user, session_user;
```

```
 current_user | session_user
--------------+--------------
 shopnest_app | dba_rahim
```

```sql
UPDATE shop.products SET stock = stock + 1 WHERE id = 19;          -- UPDATE 1
RESET ROLE;
```

The audit log records the person, not the role. These are two real updates, one from the API (no `app.user_id`) and one from Rahim:

```
 changed_at |  changed_by  | record_id | old_stock | new_stock
------------+--------------+-----------+-----------+-----------
 15:18:18   | shopnest_web |        19 | 40        | 39
 15:18:18   | dba_rahim    |        19 | 39        | 40
```

That's `session_user` at work. With the old `current_user` fallback, the second row would say `shopnest_app`, which tells you nothing.

**Superuser** (`postgres`) is for things no other role can do: creating roles in `ops/roles.sql`, installing extensions, changing server settings. Keep its password out of daily use (a "break-glass" procedure), and don't give `SUPERUSER` to people's logins.

---

## 8. Auditing privileges

### 8.1 Reading `\dp`

```
\dp shop.orders
                                            Access privileges
 Schema |  Name  | Type  |         Access privileges          |       Column privileges        | Policies
--------+--------+-------+------------------------------------+--------------------------------+----------
 shop   | orders | table | shopnest_app=arwdDxtm/shopnest_app+| status:                       +|
        |        |       | shopnest_readonly=r/shopnest_app  +|   shopnest_web=w/shopnest_app +|
        |        |       | shopnest_web=ar/shopnest_app      +|   shopnest_jobs=w/shopnest_app |
        |        |       | shopnest_jobs=rd/shopnest_app      |                                |
```

Each entry reads `grantee=privileges/grantor`:

| Letter | Privilege | Letter | Privilege |
|---|---|---|---|
| `r` | SELECT ("read") | `x` | REFERENCES |
| `a` | INSERT ("append") | `t` | TRIGGER |
| `w` | UPDATE ("write") | `m` | MAINTAIN (PG 17+) |
| `d` | DELETE | `X` | EXECUTE |
| `D` | TRUNCATE | `U` | USAGE |
| `C` | CREATE | `c` / `T` | CONNECT / TEMPORARY |

So: the API may insert and read orders (`ar`) and update only `status`; jobs may read and delete (`rd`) and update `status` (for `FOR UPDATE`). `\ddp` shows default privileges, and `\dn+`, `\l` and `\df+` show schemas, databases and functions.

### 8.2 Asking questions

`has_*_privilege()` answers "can this role do this?", following memberships like a real session would:

```sql
SELECT has_table_privilege('shopnest_web', 'shop.orders', 'DELETE')                        AS web_delete_orders,
       has_column_privilege('shopnest_web', 'shop.products', 'seller_id', 'UPDATE')        AS web_move_product,
       has_function_privilege('shopnest_web', 'shop.archive_old_orders(timestamptz,int,int)', 'EXECUTE') AS web_archive;
```

```
 web_delete_orders | web_move_product | web_archive
-------------------+------------------+-------------
 f                 | f                | f
```

Everything one role has been granted, per table (`aclexplode` turns an access list into rows):

```sql
SELECT c.relname AS object,
       string_agg(DISTINCT a.privilege_type, ', ' ORDER BY a.privilege_type) AS table_privileges
FROM   pg_class c
CROSS  JOIN LATERAL aclexplode(c.relacl) a
WHERE  c.relnamespace = 'shop'::regnamespace
AND    a.grantee = 'shopnest_web'::regrole
GROUP  BY c.relname
ORDER  BY c.relname;
```

```
        object         |        table_privileges
-----------------------+--------------------------------
 archived_orders       | SELECT
 categories            | SELECT
 customers             | INSERT, SELECT, UPDATE
 email_jobs            | INSERT, SELECT, UPDATE
 flash_sales           | DELETE, INSERT, SELECT, UPDATE
 order_items           | DELETE, INSERT, SELECT, UPDATE
 order_statuses        | SELECT
 orders                | INSERT, SELECT
 payments              | SELECT
 product_price_history | SELECT
 product_tags          | DELETE, INSERT, SELECT, UPDATE
 products              | INSERT, SELECT
 published_catalog     | SELECT
 sellers               | SELECT
 tags                  | SELECT
```

`audit_log` and `schema_migrations` aren't in the list. Column grants (`UPDATE (status)` and so on) are in `information_schema.column_privileges`. Keep this query's output in your repository and review the diff when a migration changes it.

And the review that matters most, **dangerous role attributes**:

```sql
SELECT rolname, rolsuper, rolcreaterole, rolcreatedb, rolbypassrls, rolcanlogin
FROM   pg_roles WHERE rolname !~ '^pg_' ORDER BY rolname;
```

```
      rolname      | rolsuper | rolcreaterole | rolcreatedb | rolbypassrls | rolcanlogin
-------------------+----------+---------------+-------------+--------------+-------------
 dba_rahim         | f        | f             | f           | f            | t
 postgres          | t        | t             | t           | t            | t
 report_user       | f        | f             | f           | f            | t
 shopnest_admin    | f        | f             | f           | f            | f
 shopnest_app      | f        | f             | f           | f            | t
 shopnest_jobs     | f        | f             | f           | f            | t
 shopnest_readonly | f        | f             | f           | f            | f
 shopnest_web      | f        | f             | f           | f            | t
```

Only `postgres` has any `t` besides login.

### 8.3 Ownership drift

Every object in `shop` should be owned by `shopnest_app`. One `CREATE TABLE` run as `postgres` "just to fix something quickly" breaks that. My lab database had exactly this: two `audit_log` partitions had been created by hand as `postgres`:

```sql
SELECT c.oid::regclass::text AS object, c.relkind::text AS kind, pg_get_userbyid(c.relowner) AS owner
FROM   pg_class c
WHERE  c.relnamespace = 'shop'::regnamespace
AND    c.relowner <> 'shopnest_app'::regrole
UNION ALL
SELECT p.oid::regprocedure::text, p.prokind::text, pg_get_userbyid(p.proowner)
FROM   pg_proc p
WHERE  p.pronamespace = 'shop'::regnamespace
AND    p.proowner <> 'shopnest_app'::regrole;
```

```
                        object                         | kind |  owner
-------------------------------------------------------+------+----------
 audit_log_2026_08                                     | r    | postgres
 audit_log_2026_07                                     | r    | postgres
 audit_log_2026_08_pkey                                | i    | postgres
 …                                                     |      |
```

Why it matters: Lesson 1.4's default privileges fire only for objects created **by `shopnest_app`** (so `shopnest_readonly` can't read a table `postgres` creates), and a migration running as `shopnest_app` can't `ALTER` or `GRANT` on it (section 3.1). Fix it as a superuser. `ALTER TABLE … OWNER` also moves the table's indexes:

```sql
\set ON_ERROR_STOP on
SELECT format('ALTER TABLE %s OWNER TO shopnest_app', c.oid::regclass)
FROM   pg_class c
WHERE  c.relnamespace = 'shop'::regnamespace AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
AND    c.relowner <> 'shopnest_app'::regrole
\gexec
```

```
ALTER TABLE
ALTER TABLE
```

(`REASSIGN OWNED BY postgres TO shopnest_app` looks tempting, but it refuses: objects owned by the bootstrap superuser are "required by the database system".) Run the drift query in CI or monitoring, so it's caught the day it happens.

---

## 9. Where this leaves row-level security

Section 6 showed the limit: `shopnest_web` can read **every** seller's orders. Lesson 13.2 adds row-level security policies that use `app.seller_id` to restrict that. RLS has one big exception: **a table's owner bypasses its policies** by default, and so does any role with `BYPASSRLS`. Before this lesson, the API *was* the owner, so RLS couldn't have protected anything. Now the API is a role that owns nothing and has no `BYPASSRLS`, and that's what makes Lesson 13.2 possible.

---

## 10. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| The API connects as the owner | An injection can `DROP`, `TRUNCATE`, disable triggers, erase the audit log; RLS is bypassed | Separate owner (migrations) and runtime role (no ownership) |
| `GRANT shopnest_app TO shopnest_web` "to fix permission errors" | The API inherits everything the owner can do | Grant the specific privilege the error names |
| `ALTER DEFAULT PRIVILEGES IN SCHEMA s REVOKE EXECUTE … FROM PUBLIC` | Accepted, does nothing: new functions are still public | Use the form **without** `IN SCHEMA` |
| Forgetting `EXECUTE` is public by default | Any role can `CALL` your maintenance procedures | `REVOKE EXECUTE ON ALL ROUTINES … FROM PUBLIC`, plus the default-privileges revoke |
| Column grants on top of a table grant | The "hidden" column is still readable | `REVOKE` the table-level privilege first |
| `SECURITY DEFINER` without `SET search_path` (or with `pg_temp` not last) | The caller redirects table names to their own temp tables | `SET search_path = pg_catalog, pg_temp` and qualified names |
| `current_user` for "who did it" inside a definer function | Every audit row says the owner | `session_user` (or the app-supplied user) |
| A `SECURITY DEFINER` procedure that commits | `invalid transaction termination` | Keep it `SECURITY INVOKER`; grant the table privileges |
| `currval()` in app code after an identity insert | `permission denied for sequence …` | `RETURNING id` |
| Running DDL as `postgres` "just this once" | Objects default privileges ignore; migrations can't alter them | Create as `shopnest_app` (`SET ROLE`); run the drift check |
| A shared admin login | Nobody knows who changed what | One login per person, `SET ROLE` to the owner when needed |
| Plaintext `CREATE ROLE … PASSWORD 'x'` typed on the server | Password in the server log and shell history | Pass it as a variable, or use `\password` |

---

## 11. Exercises

**Q1.** Marketing wants `marketing_user`, a login that can read only `shop.daily_sales_mv` and the storefront view `shop.published_catalog`. Write the grants. (Hint: Lesson 12.3 made `published_catalog` a `security_invoker` view. Test it.)

**Q2.** A new migration creates `shop.coupons`. In staging, the API fails with `permission denied for table coupons`, but `report_user` can already read the table. Explain both, and write what the migration should have contained so the API can look up coupons and mark them used (column `used_at`).

**Q3.** Write a query that lists every **login** role that can `DELETE` from `shop.orders`, directly or through membership. Is `dba_rahim` in the list? Why or why not?

**Q4.** Lesson 12.1's monthly alert runs `SELECT count(*) FROM shop.audit_log_default`. Moved to `shopnest_jobs`, it fails. Give two fixes, and say which is the least privilege.

**Q5.** Sellers want to rename their shop from the dashboard, but `shopnest_web` has only `SELECT` on `shop.sellers`. A teammate writes a generic helper:

```sql
CREATE FUNCTION shop.set_seller_field(p_id bigint, p_col text, p_val text) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    EXECUTE format('UPDATE shop.sellers SET %I = %L WHERE id = %s', p_col, p_val, p_id);
END $$;
GRANT EXECUTE ON FUNCTION shop.set_seller_field(bigint, text, text) TO shopnest_web;
```

The `format()` quoting is correct, so it isn't an injection bug. Why is it still a security problem? How would you do it instead?

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** The materialized view is easy. The view isn't: a `security_invoker` view checks the **caller's** privileges on the underlying tables.

```sql
-- ops/roles.sql (as postgres)
CREATE ROLE marketing_user LOGIN PASSWORD :'marketing_pw';

-- a migration (as shopnest_app)
GRANT CONNECT ON DATABASE shopnest_dev TO marketing_user;
GRANT USAGE ON SCHEMA shop TO marketing_user;
GRANT SELECT ON shop.daily_sales_mv, shop.published_catalog TO marketing_user;
```

```
SELECT count(*) FROM shop.published_catalog;
ERROR:  permission denied for table products
```

It also needs the columns the view reads:

```sql
GRANT SELECT (id, sku, name, category_id, price, stock, is_published, deleted_at) ON shop.products TO marketing_user;
GRANT SELECT (id, name, slug) ON shop.categories TO marketing_user;
```

Now the view works (18 rows), and `SELECT description FROM shop.products` is still denied. But `SELECT count(*) FROM shop.products` returns **23**: marketing can now query the table directly, including unpublished and soft-deleted products. That's the trade-off of an invoker view. If that's not acceptable, give marketing a separate view **without** `security_invoker` (it then runs with its owner's rights, and needs only `SELECT` on the view). In Lesson 13.2 you'll see why ShopNest's storefront view uses `security_invoker`.

**A2.** The API fails because migration 021 deliberately gives `shopnest_web` no default table privileges: each table's migration must grant them. `report_user` can read it because Lesson 1.4's `ALTER DEFAULT PRIVILEGES FOR ROLE shopnest_app … GRANT SELECT ON TABLES TO shopnest_readonly` fired when `shopnest_app` created the table. The migration should end with:

```sql
GRANT SELECT ON shop.coupons TO shopnest_web;
GRANT UPDATE (used_at) ON shop.coupons TO shopnest_web;
```

(If coupons are created by staff, not the API, no `INSERT` either. If the table has an identity column, no sequence grant is needed.)

**A3.**

```sql
SELECT rolname
FROM   pg_roles
WHERE  rolcanlogin
AND    has_table_privilege(oid, 'shop.orders', 'DELETE')
ORDER  BY 1;
```

```
    rolname
---------------
 postgres
 shopnest_app
 shopnest_jobs
```

`dba_rahim` isn't listed: his path to the owner is `shopnest_admin → shopnest_app` **with `INHERIT FALSE`**, and `has_table_privilege` only follows inherited memberships. He *can* get the privilege by running `SET ROLE shopnest_app`. To list those roles too:

```sql
SELECT rolname FROM pg_roles WHERE rolcanlogin AND pg_has_role(oid, 'shopnest_app', 'SET') ORDER BY 1;
-- dba_rahim, postgres, shopnest_app
```

A real review should check both.

**A4.** `shopnest_jobs` has no privileges on any `audit_log` table. Option 1: `GRANT SELECT ON shop.audit_log_default TO shopnest_jobs`. That works, but it lets the jobs role read whatever lands in that partition: full rows of orders and products. Option 2, least privilege: a `SECURITY DEFINER` function that returns **only the count**:

```sql
CREATE FUNCTION shop.audit_log_default_row_count() RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp
AS $$ SELECT count(*) FROM shop.audit_log_default $$;

GRANT EXECUTE ON FUNCTION shop.audit_log_default_row_count() TO shopnest_jobs;
```

(Thanks to section 5.1's default privileges, it isn't executable by `PUBLIC` until you grant it.) Alternatively, run the alert as a monitoring login that's in `shopnest_readonly`.

**A5.** It hands `shopnest_web` the **owner's** `UPDATE` on **every column of every seller**, through a function. Any bug or injection in the API that reaches it can run `set_seller_field(3, 'status', 'active')` to un-suspend a seller, or change another seller's `slug`. A `SECURITY DEFINER` function should do **one specific thing** and check its inputs, like `process_payment_result()`.

Here the simplest fix needs no function at all. The API may change exactly one column, so grant exactly that:

```sql
GRANT UPDATE (display_name) ON shop.sellers TO shopnest_web;
```

The API's query then includes `WHERE id = current_setting('app.seller_id')::bigint`, which Lesson 13.2's policies will enforce for every query. Use a definer function only when the caller must **not** have the privilege directly, and then make it narrow:

```sql
CREATE FUNCTION shop.rename_current_seller(p_display_name text) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    IF btrim(p_display_name) = '' OR length(p_display_name) > 80 THEN
        RAISE EXCEPTION 'invalid display name' USING ERRCODE = '22023';
    END IF;
    UPDATE shop.sellers
    SET    display_name = btrim(p_display_name)
    WHERE  id = nullif(current_setting('app.seller_id', true), '')::bigint;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'no seller context' USING ERRCODE = 'P0002';
    END IF;
END $$;
GRANT EXECUTE ON FUNCTION shop.rename_current_seller(text) TO shopnest_web;
```

One column, the current seller only, inputs checked.

</details>

---

## Summary

- The role the API connects as is its **blast radius**. As the owner, one injected statement disabled the audit trigger, erased 14 audit rows, truncated payments and dropped a table.
- **One role per job:** `shopnest_app` owns everything and runs migrations; `shopnest_web` (the API) and `shopnest_jobs` own nothing; analysts read through `shopnest_readonly`; people log in as themselves and are members of `shopnest_admin`.
- **Owner-only** powers (`ALTER`, `DROP`, `GRANT`, disabling triggers) can't be granted. The owner of a **schema** can drop anything in it.
- **`PUBLIC`** gets `CONNECT` and `TEMPORARY` on databases and **`EXECUTE` on functions** by default. Revoke them, and remember `ALTER DEFAULT PRIVILEGES … IN SCHEMA` can't revoke `PUBLIC`'s `EXECUTE`.
- **Column privileges**: products can't change seller, orders only change status, analysts can't see emails. Revoke the table-level grant first.
- Identity columns need no sequence grant, but `currval()` does: use `RETURNING`. `FOR UPDATE` needs `UPDATE`. Cascades need nothing. **`MAINTAIN`** (PG 17) allows `REFRESH` without ownership.
- **`SECURITY DEFINER`** lets the API write the audit log, price history and payments **only** through code: fix `search_path = pg_catalog, pg_temp` (temp tables otherwise shadow real ones), use `session_user` for "who", and grant `EXECUTE` narrowly. Procedures that commit can't be definers.
- **`WITH INHERIT FALSE, SET TRUE`** (PG 16): admins become the owner only on purpose, and the audit log still names the person.
- Audit with `\dp`, `has_*_privilege()`, `aclexplode()`, the role-attribute list, and an **ownership-drift** check.
- Migration **021** is what makes row-level security meaningful, because the API is no longer the owner.

**Next:** [Lesson 13.2: Row-Level Security](2_row_level_security.md). Sellers see only their own orders, enforced by the database for every query, using the `app.seller_id` context from Lesson 12.2.
