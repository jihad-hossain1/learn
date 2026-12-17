# Lesson 1.4: Databases, Schemas & Roles (Intro)

> **Level:** Beginner · **Time:** about 60 minutes · **Needs:** Lessons 1.2 and 1.3 (server running, `psql` set up)

## What you'll learn

1. The full hierarchy: **cluster → database → schema → object**, and what is shared at each level
2. Databases: creating, copying and dropping them, and why you can't join across them
3. Schemas: namespaces, qualified names, `search_path`, and the `public` schema
4. Roles: users and groups are the same thing; attributes and membership
5. Privileges: `GRANT`/`REVOKE` at the database, schema and table levels, plus **default privileges**
6. Building the **ShopNest structure that the rest of this course uses**

---

## 1. The ShopNest problem

ShopNest is growing, and the team now needs:

- **A home for the real tables.** The app's tables shouldn't be mixed in with experiments or reporting objects.
- **A separate test database**, so automated tests can wipe data freely.
- **A data analyst** who must be able to *read* sales data but **must not** change or delete anything.
- **Future tables to follow the same rules automatically**, without someone remembering to run `GRANT` every time.

These are exactly what **databases, schemas and roles** are for.

---

## 2. The hierarchy

```
CLUSTER  (one server instance = one data directory = one port, e.g. 5432)
│
├── Roles ─────────────── shared by the WHOLE cluster (shopnest_app, postgres, ...)
├── Tablespaces ───────── shared by the whole cluster (Lesson 15)
│
├── Database: postgres        (default maintenance database)
├── Database: template0       (clean, read-only template)
├── Database: template1       (template copied by CREATE DATABASE)
│
├── Database: shopnest_dev ──────────── isolated: can't query other databases
│    ├── Schema: pg_catalog        (system tables, always searched)
│    ├── Schema: information_schema (SQL-standard metadata views)
│    ├── Schema: public            (created by default)
│    ├── Schema: shop              ← ShopNest's tables (this lesson)
│    │    ├── Table: customers
│    │    ├── Table: products
│    │    ├── View, Index, Sequence, Function, Type ...
│    └── Schema: analytics         ← reporting views
│
└── Database: shopnest_test
```

| Level | Analogy | Isolation |
|-------|---------|-----------|
| **Cluster** | A building | Separate servers have nothing in common |
| **Database** | A flat in the building | **Strong**: one connection = one database. No joins across databases. |
| **Schema** | A room in the flat | **Weak**: just a namespace. You *can* join across schemas freely. |
| **Object** (table, ...) | Furniture in the room | |

> 🔑 **Roles belong to the cluster, not to a database.** `shopnest_app` exists once and can be given access to any database.

---

## 3. Databases

### 3.1 Create, list, connect

Connect as the superuser:

```bash
psql -h localhost -U postgres
```

```sql
\l                                           -- list databases
CREATE DATABASE playground;                  -- copy of template1, owned by you
CREATE DATABASE shopnest_test OWNER shopnest_app;   -- skip if you made it in Lesson 1.2 Q3
\c playground                                -- switch database (it opens a NEW connection)
SELECT current_database();
\c postgres
```

### 3.2 Template databases

`CREATE DATABASE x` actually **copies** `template1`:

| Template | Purpose |
|----------|---------|
| `template1` | The default source. Anything you add to it (an extension, a table) appears in every database created afterwards. |
| `template0` | Kept clean and unchanged. Use it to create a database with a different encoding or locale, or to restore a dump. |

```sql
CREATE DATABASE clean_db TEMPLATE template0;
```

**A useful trick:** copy a whole database, schema *and* data, by using it as a template:

```sql
CREATE DATABASE shopnest_dev_backup TEMPLATE shopnest_dev;
-- ⚠️ fails if anyone is connected to shopnest_dev at that moment
```

### 3.3 You can't join across databases

```sql
\c shopnest_dev
SELECT * FROM playground.public.some_table;
-- ERROR:  cross-database references are not implemented: "playground.public.some_table"
```

Each connection belongs to exactly **one** database. If you need data from another database, use the `postgres_fdw` or `dblink` extensions (Lesson 16), or better, put related data in the **same database and separate it with schemas**.

### 3.4 Settings per database

```sql
ALTER DATABASE shopnest_dev SET timezone = 'UTC';
-- applies to NEW connections to this database
```

### 3.5 Drop a database

```sql
DROP DATABASE playground;                       -- fails if anyone is connected
DROP DATABASE IF EXISTS playground WITH (FORCE); -- disconnects them first (PG 13+)
DROP DATABASE clean_db;
DROP DATABASE IF EXISTS shopnest_dev_backup;
```

> ⚠️ There's no "undo" and no recycle bin. In production, `DROP DATABASE` is about as destructive as it gets.

### 3.6 When to use a separate database, and when a separate schema

| Use **separate databases** when... | Use **separate schemas** when... |
|-------------------------------------|----------------------------------|
| The environments are different (dev / test / staging) | The parts belong to the same application (sales, inventory, analytics) |
| Different apps share one server | You need to join data between the parts |
| You want to back up or restore each one separately | You want to organize and control permissions within one app |
| Separating data per customer must be strict | Many customers share one app (Lesson 12.2 covers the options) |

---

## 4. Schemas

A **schema** is a **namespace**: a named container for tables, views, functions and other objects. Two schemas can each have a table called `products` without any conflict.

### 4.1 Create schemas and use qualified names

```sql
\c shopnest_dev postgres

CREATE SCHEMA demo_a;
CREATE SCHEMA demo_b;

CREATE TABLE demo_a.items (name text);
CREATE TABLE demo_b.items (name text);       -- same name, different schema ✅

INSERT INTO demo_a.items VALUES ('from A');
INSERT INTO demo_b.items VALUES ('from B');

-- A fully qualified name: schema.table
SELECT * FROM demo_a.items;
SELECT * FROM demo_b.items;

-- Joining across schemas works fine (same database)
SELECT a.name, b.name FROM demo_a.items a CROSS JOIN demo_b.items b;
```

The full form is `database.schema.object`, but the database part must always be the current database, so in practice you write `schema.object`.

### 4.2 `search_path`: how unqualified names are found

When you write just `items`, PostgreSQL checks the schemas in `search_path` **in order** and uses the first match:

```sql
SHOW search_path;          -- "$user", public

SELECT * FROM items;       -- ERROR: relation "items" does not exist (not in "$user" or public)

SET search_path TO demo_b, demo_a;
SELECT * FROM items;       -- 'from B'  (demo_b comes first)

SET search_path TO demo_a, demo_b;
SELECT * FROM items;       -- 'from A'

-- New objects are created in the FIRST schema in the path
CREATE TABLE created_where (x int);
\dt *.created_where        -- demo_a.created_where
```

How the search works:
- `"$user"` means "a schema with the same name as the current role, if it exists".
- **`pg_catalog` is always searched first**, even if it's not listed. That's how `now()` and `count()` are found.
- `SET search_path` only lasts for the current session. To make it permanent:
  ```sql
  ALTER DATABASE shopnest_dev SET search_path = shop, public;          -- for everyone in this database
  ALTER ROLE some_role IN DATABASE shopnest_dev SET search_path = ...;  -- for one role in one database
  ```

> 🛡️ **Security note:** application code and functions should either use **qualified names** or set a fixed `search_path`. If someone can create objects in a schema that's earlier in your path, they could "shadow" a function or table you rely on. Lesson 13 covers this.

Clean up:

```sql
RESET search_path;
DROP SCHEMA demo_a CASCADE;   -- CASCADE also drops everything inside the schema
DROP SCHEMA demo_b CASCADE;
```

### 4.3 The `public` schema (this changed in PostgreSQL 15)

Every new database comes with a schema named `public`.

| | PostgreSQL ≤ 14 | PostgreSQL ≥ 15 |
|-|-----------------|-----------------|
| Who can **create** objects in `public` | **Everyone** (`PUBLIC`) 😬 | Only the **database owner** (and superusers) |
| Owner of `public` | `postgres` | `pg_database_owner`, meaning whoever owns the database |

So in your PostgreSQL 18 setup, `shopnest_app` (the owner of `shopnest_dev`) can create tables in `public`, but a new role can't until you grant permission. Many old tutorials assume the PG 14 behaviour, so watch out for that.

> **Note on the word `PUBLIC`:** in `GRANT ... TO PUBLIC`, `PUBLIC` is a keyword meaning "every role, including ones created later". It has nothing to do with the `public` **schema**. The two names are confusingly similar.

### 4.4 Inspecting schemas

```sql
\dn              -- list schemas
\dn+             -- with owner, privileges and description
SELECT current_schema();   -- first existing schema in search_path
SELECT current_schemas(true);  -- the full effective path, including pg_catalog
```

---

## 5. Roles

### 5.1 Users and groups are both just roles

PostgreSQL has a single concept: the **role**. What people call a "user" or a "group" depends only on the role's attributes:

```sql
-- These two are the same:
CREATE USER bob   PASSWORD 'x';            -- CREATE USER = CREATE ROLE ... LOGIN
CREATE ROLE bob2  LOGIN PASSWORD 'x';

-- A "group" is just a role that can't log in; other roles become members of it
CREATE ROLE readers NOLOGIN;
GRANT readers TO bob;                      -- bob now has every privilege readers has
```

### 5.2 Role attributes

| Attribute | Meaning | Default |
|-----------|---------|---------|
| `LOGIN` | Can connect | `NOLOGIN` (except `CREATE USER`) |
| `SUPERUSER` | Skips **every** permission check | `NOSUPERUSER` |
| `CREATEDB` | Can create databases | `NOCREATEDB` |
| `CREATEROLE` | Can create and manage other roles | `NOCREATEROLE` |
| `INHERIT` | Automatically uses the privileges of groups it belongs to | `INHERIT` |
| `REPLICATION` | Can start streaming replication (Lesson 14) | `NOREPLICATION` |
| `BYPASSRLS` | Ignores row-level security (Lesson 13.2) | `NOBYPASSRLS` |
| `CONNECTION LIMIT n` | Maximum number of simultaneous connections | `-1` (no limit) |
| `PASSWORD '...'` / `VALID UNTIL '...'` | Password and expiry date | — |

```sql
ALTER ROLE bob CONNECTION LIMIT 5 VALID UNTIL '2027-12-31';
ALTER ROLE bob RENAME TO robert;
\du                 -- list roles with attributes and memberships
DROP ROLE robert;   -- fails if the role still owns objects or has privileges
DROP ROLE bob2;
DROP ROLE readers;
```

### 5.3 Ownership

Every object has exactly **one owner**: the role that created it, unless that's changed.

- The owner can do **anything** with the object, including `DROP` and `ALTER`, and can grant privileges to others.
- Other roles can do **nothing** with it until they're granted a privilege.
- Change the owner with `ALTER TABLE t OWNER TO role;`.

That's why ShopNest's tables should be **owned by `shopnest_app`** (or, in larger setups, a separate owner role used only for migrations), and not by `postgres`.

### 5.4 Predefined roles

PostgreSQL ships with some built-in group roles you can grant:

| Role | Allows |
|------|--------|
| `pg_read_all_data` | `SELECT` on every table in every database (PG 14+) |
| `pg_write_all_data` | `INSERT/UPDATE/DELETE` everywhere (PG 14+) |
| `pg_monitor` | Reading monitoring views (`pg_stat_*`) |
| `pg_read_server_files` | Server-side `COPY FROM` a file |
| `pg_signal_backend` | Cancelling or ending other sessions' queries |

They're handy, but they apply **to the whole cluster**, so they're too broad for "read only the ShopNest sales data". In section 7 we'll build exactly the access we need.

---

## 6. Privileges: the three locks

To read a table, a role must get through **three** checks:

```
   ① DATABASE            ② SCHEMA              ③ TABLE
   CONNECT          →    USAGE            →    SELECT / INSERT / UPDATE / DELETE ...
  "may I enter        "may I see what's     "may I touch
   the building?"      in this room?"        this furniture?"
```

If any one is missing, access is denied. Beginners usually remember ③ and forget ②.

| Object | Common privileges |
|--------|------------------|
| Database | `CONNECT`, `CREATE` (create schemas), `TEMPORARY` |
| Schema | `USAGE` (look up objects in it), `CREATE` (create objects in it) |
| Table / view | `SELECT`, `INSERT`, `UPDATE`, `DELETE`, `TRUNCATE`, `REFERENCES`, `TRIGGER` |
| Sequence | `USAGE`, `SELECT`, `UPDATE` |
| Function | `EXECUTE` |

```sql
GRANT  SELECT ON shop.products TO analyst_role;
GRANT  SELECT ON ALL TABLES IN SCHEMA shop TO analyst_role;   -- only the tables that exist NOW
REVOKE INSERT ON shop.products FROM analyst_role;
GRANT  SELECT, INSERT ON shop.products TO app_role;
```

### Default privileges: rules for tables that don't exist yet

`GRANT ... ON ALL TABLES` only covers tables that exist **right now**. A table created tomorrow gets nothing. Default privileges fix that:

```sql
ALTER DEFAULT PRIVILEGES FOR ROLE shopnest_app IN SCHEMA shop
  GRANT SELECT ON TABLES TO analyst_role;
-- "Whenever shopnest_app creates a table in shop, grant SELECT on it to analyst_role"
```

> ⚠️ Default privileges apply to objects created **by the role named in `FOR ROLE`**. If `postgres` creates a table instead, the rule doesn't fire. This is one more reason to always create app tables as the app role.

---

## 7. ShopNest setup: the structure for the rest of the course

Here's the plan:

```
Database: shopnest_dev   (owner: shopnest_app)
 ├── schema shop        owner shopnest_app  ← ALL ShopNest tables from Section 2 onwards
 └── schema analytics   owner shopnest_app  ← reporting views

Roles
 ├── shopnest_app        LOGIN    owns everything, used by the API and for migrations
 ├── shopnest_readonly   NOLOGIN  group: read-only access to shop and analytics
 └── report_user         LOGIN    the data analyst, member of shopnest_readonly
```

### 7.1 The setup script

Save as `setup_shopnest.sql` and run it **as `postgres`, connected to `shopnest_dev`**:

```sql
-- setup_shopnest.sql
-- Run:  psql -h localhost -U postgres -d shopnest_dev -v ON_ERROR_STOP=1 -f setup_shopnest.sql
\set ON_ERROR_STOP on

-- ---------- 1. Schemas (owned by the app role) ----------
CREATE SCHEMA IF NOT EXISTS shop      AUTHORIZATION shopnest_app;
CREATE SCHEMA IF NOT EXISTS analytics AUTHORIZATION shopnest_app;

-- Unqualified names resolve to shop first, for everyone in this database
ALTER DATABASE shopnest_dev SET search_path = shop, analytics, public;

-- ---------- 2. Read-only group role ----------
CREATE ROLE shopnest_readonly NOLOGIN;

-- Lock ①: database. Close the default "anyone can connect" first
REVOKE CONNECT ON DATABASE shopnest_dev FROM PUBLIC;
GRANT  CONNECT ON DATABASE shopnest_dev TO shopnest_readonly;

-- Lock ②: schemas
GRANT USAGE ON SCHEMA shop, analytics TO shopnest_readonly;

-- Lock ③: tables. Both existing ones AND future ones
GRANT SELECT ON ALL TABLES IN SCHEMA shop, analytics TO shopnest_readonly;

ALTER DEFAULT PRIVILEGES FOR ROLE shopnest_app IN SCHEMA shop, analytics
  GRANT SELECT ON TABLES TO shopnest_readonly;

-- ---------- 3. The analyst login ----------
CREATE ROLE report_user LOGIN PASSWORD 'report_pw' CONNECTION LIMIT 3;
GRANT shopnest_readonly TO report_user;

-- ---------- 4. Check ----------
\dn+
\du
\ddp
```

Run it:

```bash
psql -h localhost -U postgres -d shopnest_dev -v ON_ERROR_STOP=1 -f setup_shopnest.sql
```

> Why does `shopnest_app` still get in after `REVOKE CONNECT ... FROM PUBLIC`? **The owner of the database** always has `CONNECT`, and superusers skip the check entirely.

### 7.2 Test it as the app

```bash
psql -h localhost -U shopnest_app -d shopnest_dev
```

```sql
SHOW search_path;                    -- shop, analytics, public

CREATE TABLE test_orders (           -- no schema given, so it's created in "shop"
    id    int GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    total numeric(10,2) NOT NULL
);
INSERT INTO test_orders (total) VALUES (49.99), (120.00);

\dt shop.*                           -- shop.test_orders, owner shopnest_app ✅
\dp shop.test_orders                 -- shopnest_readonly=r/shopnest_app  (r = SELECT)
```

Notice the last line: we never ran `GRANT` on `test_orders`, but the **default privileges** added the analyst's `SELECT` automatically. ✅

### 7.3 Test it as the analyst

```bash
psql -h localhost -U report_user -d shopnest_dev
```

```sql
SELECT * FROM test_orders;            -- ✅ works (search_path finds shop.test_orders)

INSERT INTO test_orders (total) VALUES (1);
-- ERROR:  permission denied for table test_orders   ✅ good

DELETE FROM test_orders;
-- ERROR:  permission denied for table test_orders   ✅ good

CREATE TABLE shop.hack (x int);
-- ERROR:  permission denied for schema shop         ✅ good (no CREATE on the schema)

\c postgres
-- connects. Why? See exercise Q6.
```

### 7.4 Useful functions for checking access

```sql
SELECT current_user, session_user;

-- "Can role X do Y on Z?"
SELECT has_database_privilege('report_user', 'shopnest_dev', 'CONNECT');      -- t
SELECT has_schema_privilege('report_user', 'shop', 'CREATE');                  -- f
SELECT has_table_privilege('report_user', 'shop.test_orders', 'SELECT');       -- t
SELECT has_table_privilege('report_user', 'shop.test_orders', 'INSERT');       -- f

-- Superuser only: act as another role to test
SET ROLE report_user;
SELECT current_user;      -- report_user (session_user is still postgres)
RESET ROLE;
```

### 7.5 Clean up the test table

```sql
-- as shopnest_app
DROP TABLE shop.test_orders;
```

From **Section 2 onwards, every ShopNest table goes in `shop`** and is created by `shopnest_app`. Because of the `search_path` setting, the lessons simply write `customers`, not `shop.customers`.

---

## 8. Inspection cheat sheet

```
\l              databases            \c db role      switch database or role
\dn+            schemas + privileges \du             roles + attributes + memberships
\dp tbl         table privileges     \ddp            default privileges
\drds           per-role/per-database settings (e.g. search_path)
SHOW search_path;        SELECT current_user, session_user, current_database();
```

**How to read `\dp` output:** `report_user=r/shopnest_app` means "report_user has **r** (SELECT), granted by shopnest_app".
The letters: `a`=INSERT, `r`=SELECT, `w`=UPDATE, `d`=DELETE, `D`=TRUNCATE, `x`=REFERENCES, `t`=TRIGGER, `U`=USAGE, `C`=CREATE, `c`=CONNECT, `X`=EXECUTE.

---

## 9. Common mistakes

| ❌ Mistake | ✅ Fix |
|-----------|-------|
| `GRANT SELECT ON ALL TABLES` and expecting it to cover new tables | Add `ALTER DEFAULT PRIVILEGES` too |
| Granting table privileges but forgetting `USAGE` on the schema | You need all three: CONNECT → USAGE → SELECT |
| Creating app tables as `postgres` | Ownership is wrong and default privileges don't apply. Create them as the app role. |
| Expecting `CREATE` in `public` for any role (old tutorials) | PG 15+ only allows the database owner. Grant it, or better, use your own schema. |
| Thinking one role per database exists | Roles are **cluster-wide**. `DROP ROLE` affects every database. |
| Trying to `JOIN` across databases | Use schemas inside one database, or `postgres_fdw` |
| Using separate databases for parts of one app that need to join | Use schemas |
| Mixing up `PUBLIC` (all roles) and `public` (a schema) | Read the context. `TO PUBLIC` / `FROM PUBLIC` always means all roles. |
| `DROP ROLE` fails with "role cannot be dropped because some objects depend on it" | `REASSIGN OWNED BY r TO other;` then `DROP OWNED BY r;` and repeat in **each** database, then `DROP ROLE r;` |

---

## 10. Exercises

**Q1.** Draw (or write out) the hierarchy for your current server: every database, and every schema inside `shopnest_dev`. Use only `psql` commands.

**Q2.** Without changing `search_path`, create a table `staging.supplier_feed (sku text, qty int)` in a new schema `staging` (owned by `shopnest_app`). Then explain why `SELECT * FROM supplier_feed;` fails, and fix it **for your session only**.

**Q3.** ShopNest hires a marketing intern who should only read the `analytics` schema, **not** `shop`. Create a group role `marketing_ro` and a login `intern_user` that does exactly that, including future views in `analytics`.

**Q4.** As `shopnest_app`, create a view `analytics.product_count AS SELECT 1 AS n;`. Without running any new `GRANT`, check whether `report_user` and `intern_user` can read it. Explain why.

**Q5.** What's the difference between `GRANT shopnest_readonly TO report_user;` and `GRANT SELECT ON ALL TABLES IN SCHEMA shop TO report_user;`? Which is better for managing 20 analysts, and why?

**Q6.** In 7.3, `report_user` could still connect to the `postgres` database. Why? Write the statement that stops it.

**Q7.** Create a copy of `shopnest_dev` called `shopnest_snapshot`, check that the `shop` schema exists in it, then drop it. What has to be true for the copy to succeed?

**Q8. (Challenge)** Remove `intern_user` completely and cleanly. What has to happen first if the role owned objects or had been granted privileges?

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```
\l                     -- databases: postgres, shopnest_dev, shopnest_test, template0, template1
\c shopnest_dev
\dn                    -- schemas: analytics, public, shop
```
(`pg_catalog` and `information_schema` also exist. Use `\dnS` to show system schemas.)

**A2.**
```sql
-- as shopnest_app (owner of the database, so allowed to create schemas)
CREATE SCHEMA staging;
CREATE TABLE staging.supplier_feed (sku text, qty int);

SELECT * FROM supplier_feed;
-- ERROR: relation "supplier_feed" does not exist
-- because staging isn't in search_path (shop, analytics, public)

SET search_path TO staging, shop, analytics, public;   -- this session only
SELECT * FROM supplier_feed;     -- ✅
```

**A3.**
```sql
-- as postgres, connected to shopnest_dev
CREATE ROLE marketing_ro NOLOGIN;
GRANT CONNECT ON DATABASE shopnest_dev TO marketing_ro;
GRANT USAGE ON SCHEMA analytics TO marketing_ro;
GRANT SELECT ON ALL TABLES IN SCHEMA analytics TO marketing_ro;
ALTER DEFAULT PRIVILEGES FOR ROLE shopnest_app IN SCHEMA analytics
  GRANT SELECT ON TABLES TO marketing_ro;

CREATE ROLE intern_user LOGIN PASSWORD 'intern_pw';
GRANT marketing_ro TO intern_user;
```
There's no `USAGE` on `shop`, so `intern_user` can't even look up tables there.

**A4.**
```sql
-- as shopnest_app
CREATE VIEW analytics.product_count AS SELECT 1 AS n;

-- as postgres
SELECT has_table_privilege('report_user', 'analytics.product_count', 'SELECT');  -- t
SELECT has_table_privilege('intern_user', 'analytics.product_count', 'SELECT');  -- t
```
Both are true. **In PostgreSQL, views count as "tables" for privileges.** `ON TABLES` in `ALTER DEFAULT PRIVILEGES` covers views too, and both group roles have default privileges for `shopnest_app` in `analytics`.

**A5.** The first makes `report_user` a **member of a group**. Privileges come from the group and change when the group changes. The second grants privileges **directly** to one person, and only for tables that exist right now.
For 20 analysts, use **group roles**: manage permissions once on `shopnest_readonly`, and onboarding or removing someone is a single `GRANT` or `REVOKE` of membership.

**A6.** By default, `PUBLIC` (every role) has `CONNECT` on every database. We only revoked it on `shopnest_dev`.
```sql
REVOKE CONNECT ON DATABASE postgres FROM PUBLIC;
```
(Superusers still get in. `shopnest_app` would then also need an explicit `GRANT CONNECT` if it ever needed `postgres`.)

**A7.**
```sql
-- as postgres; nobody (including you) may be connected to shopnest_dev
\c postgres
CREATE DATABASE shopnest_snapshot TEMPLATE shopnest_dev;
\c shopnest_snapshot
\dn                       -- shop and analytics are there
\c postgres
DROP DATABASE shopnest_snapshot;
```
For the copy to succeed, there must be **no other active connections** to the source database. Close any `psql`, DBeaver or app sessions connected to `shopnest_dev`.

**A8.**
```sql
-- in EACH database where the role owns objects or has privileges:
\c shopnest_dev
REASSIGN OWNED BY intern_user TO shopnest_app;  -- hand over anything it owns
DROP OWNED BY intern_user;                      -- removes its privileges (and any objects it still owns)
-- then, once, cluster-wide:
DROP ROLE intern_user;
```
`DROP ROLE` fails while any object, privilege or default privilege in **any** database still refers to the role.

</details>

---

## Summary

- **Cluster → database → schema → object.** Roles and tablespaces belong to the **cluster**.
- **Databases** are strongly isolated: one connection = one database, and no joins across databases. Use them for environments or separate apps.
- **Schemas** are namespaces inside one database. Joins across them work. Use them to organize one app.
- **`search_path`** decides which schema unqualified names come from. ShopNest sets `shop, analytics, public` at the database level.
- **`public` schema in PG 15+:** only the database owner can create objects there.
- **Roles** cover both users (`LOGIN`) and groups (`NOLOGIN`). Grant privileges to **groups**, then add members.
- Access has **three locks**: database `CONNECT` → schema `USAGE` → table privileges. **`ALTER DEFAULT PRIVILEGES`** covers future tables.
- ShopNest now has the `shop` and `analytics` schemas, an app owner, and a read-only analyst set up the right way.

---

## 🎓 Section 1 complete!

You can now explain what PostgreSQL is, run it, use `psql` comfortably, and organize a cluster safely.

**Next section:** [2_sql_basics/1_data_types.md](../2_sql_basics/1_data_types.md). Before creating ShopNest's real tables, you'll learn to choose the right **data types**: why prices should never be `float`, why `timestamptz` usually beats `timestamp`, and when to use `uuid`.
