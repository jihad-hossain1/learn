# Lesson 17.1: The Full ShopNest Schema

> **Level:** Production · **Time:** about 90 minutes · **Needs:** every lesson so far, especially 1.4 (`setup_shopnest.sql`), 2.2 (`schema_migrations`, exercise A8), 3.2 (`seeds/reset.sh`), 12.4 (`021a`–`021e`), 13.1 (`ops/roles.sql`, migration 021), 13.2 (row-level security and its exercises), 14.1 (`shopnest_backup`, the RLS trap), 16.2 and 16.3 (`ops/extensions.sql`)

## What you'll learn

1. What ShopNest's database is now: **19 tables, 21 routines, 31 policies, 11 roles**, built by **38 migration files** and 4 `ops/` files, and the order they must run in
2. A **migration runner** (`ops/migrate.sh`): pending migrations in order, each committed **together with its `schema_migrations` row**, and per-file `no-transaction` and `superuser` markers
3. **Rebuilding from nothing**: the first attempt applied every migration in 1.6 s, printed **212 warnings** and then **failed in the seeds**
4. **Drift**: exercise answers that later lessons treated as applied, a migration that said "as in section 4.3" instead of containing the function, and a grant that Lesson 16.4 assumed didn't exist
5. A **schema lint** in SQL: **216 violations** on migrations 000–029, including two tables where **one seller could set another seller's flash sales to 90% off**
6. A **smoke test** that runs checkout, search, payments, jobs and reports **as the real roles**. It found a cart-total bug that went unnoticed for five chapters, and a fix of mine that would have broken checkout.
7. **Adopting the runner** on the database you built by hand, and proving it equals a fresh build: **3,075 lines of schema, identical except the order of two `GRANT` lines**
8. A committed **schema snapshot** (`schema/shopnest.sql`) so every pull request shows its real effect

> 🔄 This lesson adds **`ops/migrate.sh`**, **`ops/rebuild.sh`**, **`ops/bootstrap.sql`**, **`ops/adopt_runner.sql`**, **`ops/dump_schema.sh`**, **`ops/checks/schema_lint.sql`**, **`ops/checks/smoke_test.sql`**, **`ops/ci/`** (`Containerfile`, `lab.env`, `pgpass`) and migrations **030**, **031** and **032**. It changes **`ops/roles.sql`**, **`ops/extensions.sql`**, **`ops/cdc_role.sql`**, the headers of migrations **021b**, **021d**, **024** and **026** (and 026's missing function), **`seeds/001_seed_core.sql`** and **`seeds/reset.sh`**.
>
> 🧪 The lab runs in **Podman** with an image built from `postgis/postgis:18-3.6` plus pgvector 1.0.0 (PostgreSQL 18.7, PostGIS 3.6.4); every `podman` command works with `docker` too. Your own `shopnest_dev` is only touched in section 8, and only after a check.

---

## 1. The ShopNest problem

A new engineer joins on Monday and asks for a development database. The answers they get:

- *"Copy mine. `pg_dump` my laptop."* That laptop has lab tables, test rows and three exercise answers typed by hand.
- *"Run the migrations."* Which ones, as which role, in which order? Is `021_least_privilege.sql` before or after `021a_…`? What about `ops/roles.sql`?
- *"Restore last night's backup."* That gives them every customer's email address (Lesson 14.1).

None of these is a build. Since Lesson 3, every migration has been applied **once**, by hand, to a database that already had everything before it. Nobody has checked that `migrations/` and `ops/` still produce the database ShopNest actually runs.

This lesson answers one question: **if the server disappeared and only Git survived, would we get the same ShopNest back?** First, an inventory of what Git holds.

---

## 2. The inventory

### 2.1 The files

```
shopnest/
├── setup_shopnest.sql        Lesson 1.4: schemas, shopnest_readonly, report_user   → becomes ops/bootstrap.sql
├── migrations/
│   ├── 000_schema_migrations.sql … 029_notifications.sql      35 files
│   └── 030_close_drift.sql, 031_btree_gist_schema.sql, 032_cart_total_by_product_id.sql   (this lesson)
├── seeds/
│   ├── 001_seed_core.sql … 007_seed_sellers.sql
│   └── reset.sh
├── ops/
│   ├── roles.sql             13.1, 14.1, 15.3: cluster roles                       (as postgres)
│   ├── extensions.sql        16.2, 16.3: PostGIS, pgvector                          (as postgres)
│   ├── cdc_role.sql          14.4: shopnest_cdc                                     (as postgres)
│   ├── replication.sql, security.sql, pg_hba.conf, tls/, backup/, patroni/, haproxy/,
│   │   pgbouncer/, monitoring/, upgrade/, runbooks/       server and cluster files, not the schema
│   └── analytics_schema.sql, analytics_timeseries.sql     the analytics server (14.4, 16.5)
└── src/                      the API (Lessons 13.4, 16.1–16.5)
```

The **schema** is what `bootstrap`, `roles.sql`, `extensions.sql`, `migrations/` and `cdc_role.sql` produce in `shopnest_dev`. The rest configures servers, clusters and the analytics database, and has its own lessons.

### 2.2 The migrations

| Version | Lesson | What it does | Runs |
|---|---|---|---|
| 000 | 2.2 (A8) | `shop.schema_migrations` | |
| 001 | 2.2 | `categories`, `customers`, `products` | |
| 002 | 3.1 | `customers.public_id` (UUID) | |
| 003 | 3.2 | `orders`, referrals, FK indexes | |
| 004 | 3.3 | Uniqueness and `CHECK` rules, duplicate-customer merge | |
| 005 | 3.4 | `order_items`, `tags`, `product_tags` | |
| 006 | 6.1 | `products.attributes` (JSONB, GIN) | |
| 007 | 6.2 | `products.image_paths` (array) | |
| 008 | 6.3 | `order_statuses` lookup table replaces the `CHECK` | |
| 009 | 6.4 | `flash_sales` with an exclusion constraint, `btree_gist` | |
| 010 | 6.5 | `products.search_vec` (generated `tsvector`, GIN) | |
| 011 | 7.1 | `payments` | |
| 012 | 7.3 | `published_catalog` view, `daily_sales_mv` | |
| 013 | 8.1 | Pricing functions, `calculate_cart_total` | |
| 014 | 8.2 | `archived_orders`, `archive_old_orders` procedure | |
| 015 | 8.3 | `audit_log`, `set_updated_at`, `log_audit` triggers | |
| 016 | 8.4 | `process_payment_result`, unique `provider_ref` | |
| 017 | 11.3 | `email_jobs` queue | |
| 018 | 12.1 | `audit_log` partitioned by month (PostgreSQL 17+) | |
| 019 | 12.2 | `sellers`, `seller_id`, tenant-safe composite FKs | |
| 020 | 12.3 | Soft delete, `product_price_history` (PostgreSQL 18) | |
| 021a–e | 12.4 | `order_items.order_placed_at`, in five zero-downtime steps | b, d: no transaction |
| 021 | 13.1 | Least privilege: grants, `SECURITY DEFINER` | after `ops/roles.sql` |
| 022 | 13.2 | Row-level security | |
| 023 | 14.4 | Publications | |
| 024 | 15.2 | `pgbouncer.get_auth` | superuser |
| 025 | 16.1 | `checkouts` (idempotency keys) | |
| 026 | 16.2 | `pg_trgm`, `unaccent`, `search_words`, `search_catalog` | no transaction |
| 027 | 16.2 | `pickup_points` (PostGIS) | after `ops/extensions.sql` |
| 028 | 16.3 | `product_embeddings` (pgvector), similar and hybrid search | after `ops/extensions.sql` |
| 029 | 16.4 | `email_jobs` grant for checkout, `product_changed` trigger | |

Two things stand out already.

**Two lessons used the number 021.** Lesson 12.4 wrote `021a` … `021e`, and Lesson 13.1 wrote `021_least_privilege.sql` a chapter later. They're different versions (`'021'` and `'021a'`), so a tracking table can tell them apart. But sorted by file name, `_` (0x5F) comes before `a` (0x61), so a rebuild runs `021` **before** `021a`, the opposite of history. Section 8 checks whether that changes the result (it doesn't). From now on, a number is used once: the next migration is 030.

**Some migrations can't run the way most do.** 021b and 026 use `CREATE INDEX CONCURRENTLY` and 021d commits batch by batch, so none of them can run inside one transaction (Lesson 12.4). 024 reads `pg_authid`, which only a superuser can. Until now, the lesson text said so. A script can't read lesson text, so the files must say it themselves.

---

## 3. A migration runner

### 3.1 What it must do

- Apply the migrations that aren't recorded in `shop.schema_migrations` yet, **in file-name order** (`LC_ALL=C`, so the order is the same on every machine).
- Commit each migration **together with its row** in `schema_migrations`. If either fails, neither exists, so the table never claims a migration that didn't happen (Lesson 2.2, A8).
- Stop at the first error (`ON_ERROR_STOP`), so 012 never runs on top of a failed 011.
- Read the special cases from the file itself.

### 3.2 Markers in the files

Add one line under the first comment of four files:

```sql
-- migrations/021b_orders_id_placed_at_index.sql      (run WITHOUT -1: CONCURRENTLY can't run in a transaction)
-- migrate:no-transaction
```

```sql
-- migrations/021d_order_items_backfill.sql      (run WITHOUT -1: each batch commits on its own)
-- migrate:no-transaction
```

```sql
-- migrations/024_pgbouncer_auth.sql
-- migrate:superuser   (reads pg_authid)
```

```sql
-- migrations/026_search_extensions.sql
-- migrate:no-transaction   (CREATE INDEX CONCURRENTLY)
```

A comment changes nothing in a database where the file already ran. That's what makes this edit safe on an applied migration. A change to the SQL wouldn't be (exercise Q4).

**026 needs one more fix.** Its last line is:

```sql
-- shop.search_catalog(text, integer): as in section 4.3
```

In Lesson 16.2 you created the function from section 4.3 by hand, so your database has it. A rebuild from the file wouldn't: the storefront's search would be missing. Replace that line with the whole `CREATE FUNCTION shop.search_catalog …` block from Lesson 16.2, section 4.3, including its `REVOKE` and `GRANT`. A migration must contain everything it creates; a pointer to a lesson isn't a migration.

### 3.3 `ops/migrate.sh`

```bash
#!/usr/bin/env bash
# ops/migrate.sh: apply every migration not yet recorded in shop.schema_migrations, in file-name order.
#   ops/migrate.sh              apply what's pending
#   ops/migrate.sh --status     list pending migrations, change nothing
# Connection: PGHOST/PGPORT from the environment, passwords from ~/.pgpass (Lesson 1.2).
# A migration runs as shopnest_app inside one transaction, together with its schema_migrations row,
# unless its header says otherwise:
#   -- migrate:no-transaction   CONCURRENTLY, VACUUM, batches that commit on their own (Lesson 12.4)
#   -- migrate:superuser        needs postgres (e.g. reads pg_authid)
set -euo pipefail
cd "$(dirname "$0")/../migrations"
DB=${DB:-shopnest_dev}
as_app()   { psql -X -q -v ON_ERROR_STOP=1 -U shopnest_app -d "$DB" "$@"; }
as_super() { psql -X -q -v ON_ERROR_STOP=1 -U postgres     -d "$DB" "$@"; }

# Before 000 has run, the table doesn't exist: everything is pending.
applied=$(as_app -At -c "SELECT version FROM shop.schema_migrations" 2>/dev/null || true)
record="INSERT INTO shop.schema_migrations (version) VALUES (:'v') ON CONFLICT DO NOTHING"

pending=0
for f in $(LC_ALL=C ls [0-9]*.sql); do
  v=${f%%_*}                                    # 021a_order_items_….sql → 021a
  grep -qxF "$v" <<<"$applied" && continue
  pending=$((pending + 1))
  if [[ ${1:-} == --status ]]; then echo "pending: $f"; continue; fi

  run=as_app
  grep -q '^-- migrate:superuser' "$f" && run=as_super
  echo "→ $f"
  if grep -q '^-- migrate:no-transaction' "$f"; then
    $run -f "$f"                                 # must be safe to re-run if it fails halfway
    as_app -v v="$v" <<<"$record"
  else
    $run -1 -v v="$v" -f "$f" -f - <<<"$record"  # -1: the migration and its record commit together
  fi
done
[[ $pending -eq 0 ]] && echo "✅ up to date" || true
```

How it works:

- **`-1 -f "$f" -f -`**: psql runs the migration file, then the `INSERT` read from standard input, all inside **one** transaction. If the migration fails, the `INSERT` never happens. If the `INSERT` fails, the migration is rolled back too.
- **`:'v'`**: the version goes in as a psql variable, quoted by psql (Lesson 13.4's rule applies to shell scripts too).
- **`ON CONFLICT DO NOTHING`**: migration 000 records `'000'` itself (Lesson 2.2's design), and the runner records it again.
- **No-transaction files** are recorded *after* they succeed. If one fails halfway, it's re-run from the start next time, so it must be safe to re-run. 021b (`DROP INDEX CONCURRENTLY IF EXISTS` first) and 021d (`AND order_placed_at IS NULL`) are, by Lesson 12.4's design. 026 isn't: its `CREATE FUNCTION` fails the second time. If 026 ever failed halfway, you'd finish it by hand and record it (exercise Q3).

---

## 4. Rebuild from nothing

### 4.1 The server

Migrations 027 and 028 need PostGIS and pgvector **installed on the server** (Lesson 16.2, section 2). No official image has both, so ShopNest builds one:

```dockerfile
# ops/ci/Containerfile: the server ShopNest's migrations need (Lesson 17.1).
# PostgreSQL 18 + PostGIS (Lesson 16.2) + pgvector (Lesson 16.3). Build: podman build -t shopnest-pg:18 ops/ci
FROM docker.io/postgis/postgis:18-3.6
RUN apt-get update \
 && apt-get install -y --no-install-recommends postgresql-18-pgvector \
 && rm -rf /var/lib/apt/lists/*
```

Why an image and not `apt-get install` in a running container? I tried that first. The pgvector package pulled in a newer PostgreSQL minor version (18.6 → 18.7) as a dependency, while the **18.6 server was still running**:

```
ERROR:  could not load library "/usr/lib/postgresql/18/lib/plpgsql.so":
        /usr/lib/postgresql/18/lib/plpgsql.so: undefined symbol: heap_datum_update_type
```

The old server loaded a library built for the new one. A restart fixed it. But that's the same lesson as Lesson 15.4: a minor upgrade replaces the binaries, and the server must restart to use them. An image built once has matching binaries from the first start.

Lab passwords, for this throwaway server only:

```bash
# ops/ci/lab.env: lab and CI passwords only. Never a real password in Git (Lesson 13.3).
POSTGRES_PASSWORD=postgres
PGHOST=localhost
PGPASSFILE=/shopnest/ops/ci/pgpass
APP_PW=app_pw
REPORT_PW=report_pw
WEB_PW=web_pw
JOBS_PW=jobs_pw
RAHIM_PW=rahim_pw
BACKUP_PW=backup_pw
MONITOR_PW=monitor_pw
CDC_PW=cdc_pw
```

```
# ops/ci/pgpass: lab and CI passwords only (mode 0600). Never a real password in Git (Lesson 13.3).
localhost:5432:*:postgres:postgres
localhost:5432:*:shopnest_app:app_pw
localhost:5432:*:shopnest_web:web_pw
localhost:5432:*:shopnest_jobs:jobs_pw
localhost:5432:*:report_user:report_pw
```

`PGHOST=localhost` makes every connection go through TCP with SCRAM, like a real deployment, instead of the container's trusted local socket. Run `chmod 600 ops/ci/pgpass`: psql ignores a password file that others can read.

### 4.2 The `ops/` files, final versions

**`ops/bootstrap.sql`** is Lesson 1.2's role and database plus Lesson 1.4's `setup_shopnest.sql`, without the lab parts:

```sql
-- ops/bootstrap.sql
-- The starting point of a ShopNest server (Lessons 1.2 and 1.4). Run as postgres, once per server:
--   psql -U postgres -d postgres -v ON_ERROR_STOP=1 -v app_pw="$APP_PW" -v report_pw="$REPORT_PW" -f ops/bootstrap.sql

-- 1. The owner: owns the database, the schemas and every object the migrations create
CREATE ROLE shopnest_app LOGIN PASSWORD :'app_pw';
CREATE DATABASE shopnest_dev OWNER shopnest_app;
\connect shopnest_dev

-- 2. Schemas, owned by the app role; unqualified names resolve to shop first
CREATE SCHEMA shop      AUTHORIZATION shopnest_app;
CREATE SCHEMA analytics AUTHORIZATION shopnest_app;
ALTER DATABASE shopnest_dev SET search_path = shop, analytics, public;

-- 3. Read-only group: today's tables and tomorrow's
CREATE ROLE shopnest_readonly NOLOGIN;
REVOKE CONNECT ON DATABASE shopnest_dev FROM PUBLIC;
GRANT  CONNECT ON DATABASE shopnest_dev TO shopnest_readonly;
GRANT  USAGE ON SCHEMA shop, analytics TO shopnest_readonly;
ALTER DEFAULT PRIVILEGES FOR ROLE shopnest_app IN SCHEMA shop, analytics
    GRANT SELECT ON TABLES TO shopnest_readonly;

-- 4. The analyst login
CREATE ROLE report_user LOGIN PASSWORD :'report_pw' CONNECTION LIMIT 3;
GRANT shopnest_readonly TO report_user;
```

**`ops/roles.sql`** is the file from Lesson 13.1, with what Lessons 14.1 and 15.3 appended:

```sql
-- ops/roles.sql
-- Cluster-level roles for ShopNest (Lessons 13.1, 14.1, 15.3). Run as postgres, after ops/bootstrap.sql:
--   psql -U postgres -d shopnest_dev -v ON_ERROR_STOP=1 -v web_pw="$WEB_PW" -v jobs_pw="$JOBS_PW" \
--        -v rahim_pw="$RAHIM_PW" -v backup_pw="$BACKUP_PW" -v monitor_pw="$MONITOR_PW" -f ops/roles.sql
-- Roles belong to the whole server, not to one database, so they live outside migrations/.

-- 1. Login roles for software: one per job, none of them owns anything
CREATE ROLE shopnest_web  LOGIN PASSWORD :'web_pw'  CONNECTION LIMIT 80;   -- the API
CREATE ROLE shopnest_jobs LOGIN PASSWORD :'jobs_pw' CONNECTION LIMIT 5;    -- scheduled jobs

-- 2. Humans: a group role, and one login per person
CREATE ROLE shopnest_admin NOLOGIN;
CREATE ROLE dba_rahim LOGIN PASSWORD :'rahim_pw';
GRANT shopnest_admin TO dba_rahim;
GRANT shopnest_app TO shopnest_admin WITH INHERIT FALSE, SET TRUE;
GRANT shopnest_readonly, pg_monitor, pg_signal_backend TO shopnest_admin;

-- 3. Per-role safety settings (applied when the role connects)
ALTER ROLE shopnest_web  SET statement_timeout = '5s';
ALTER ROLE shopnest_web  SET idle_in_transaction_session_timeout = '15s';
ALTER ROLE shopnest_jobs SET statement_timeout = '30min';
ALTER ROLE report_user   SET statement_timeout = '2min';
ALTER ROLE report_user   SET default_transaction_read_only = on;

-- 4. Backups (Lesson 14.1): reads everything, writes nothing, owns nothing.
CREATE ROLE shopnest_backup LOGIN BYPASSRLS PASSWORD :'backup_pw' CONNECTION LIMIT 10;
GRANT pg_read_all_data TO shopnest_backup;
GRANT CONNECT ON DATABASE shopnest_dev TO shopnest_backup;
ALTER ROLE shopnest_backup SET default_transaction_read_only = on;

-- 5. Monitoring (Lesson 15.3): exporters and dashboards
CREATE ROLE shopnest_monitor LOGIN PASSWORD :'monitor_pw' CONNECTION LIMIT 5;
GRANT pg_monitor TO shopnest_monitor;
```

**`ops/extensions.sql`** gains one line (section 5.3 explains it):

```sql
-- ops/extensions.sql: extensions that need a superuser (Lessons 16.2, 16.3, 17.1). Run as postgres, once per database:
--   psql -U postgres -d shopnest_dev -v ON_ERROR_STOP=1 -f ops/extensions.sql
-- Trusted extensions (pg_trgm, unaccent, pgcrypto…) are created by the migrations instead.
CREATE SCHEMA IF NOT EXISTS extensions AUTHORIZATION shopnest_app;
CREATE EXTENSION IF NOT EXISTS postgis    SCHEMA extensions;
CREATE EXTENSION IF NOT EXISTS vector     SCHEMA extensions;     -- pgvector (Lesson 16.3): not trusted
CREATE EXTENSION IF NOT EXISTS btree_gist SCHEMA extensions;     -- before migration 009, which then skips it (Lesson 17.1)
```

**`ops/cdc_role.sql`** combines Lesson 14.4's file with its section 6.2 fix (`BYPASSRLS`) and the `payments` grant from its solutions. It grants on `shop` tables, so it runs **after** the migrations:

```sql
-- ops/cdc_role.sql: the role logical-replication subscribers and CDC consumers log in as (Lesson 14.4).
-- Run as postgres, AFTER the migrations (it grants on shop tables):  psql -v cdc_pw=… -f ops/cdc_role.sql
CREATE ROLE shopnest_cdc LOGIN REPLICATION BYPASSRLS PASSWORD :'cdc_pw';   -- BYPASSRLS: section 6.2
GRANT USAGE ON SCHEMA shop TO shopnest_cdc;
GRANT SELECT ON shop.customers, shop.products, shop.orders, shop.order_items, shop.payments TO shopnest_cdc;
```

### 4.3 `ops/rebuild.sh`

```bash
#!/usr/bin/env bash
# ops/rebuild.sh: build ShopNest on an EMPTY server, from Git alone:
# bootstrap → roles → extensions → migrations → CDC role → seeds → lint → smoke test → seeds.
# For CI and new environments. It refuses to run if shopnest_dev already exists.
# Passwords come from the environment (APP_PW, REPORT_PW, WEB_PW, JOBS_PW, RAHIM_PW,
# BACKUP_PW, MONITOR_PW, CDC_PW) and ~/.pgpass, never from Git (Lesson 13.3).
set -euo pipefail
cd "$(dirname "$0")/.."
as_super() { psql -X -q -v ON_ERROR_STOP=1 -U postgres "$@"; }

if [[ -n $(as_super -d postgres -Atc "SELECT 1 FROM pg_database WHERE datname = 'shopnest_dev'") ]]; then
  echo "shopnest_dev already exists: rebuild.sh only runs on an empty server" >&2; exit 1
fi

echo "== bootstrap";  as_super -d postgres -v app_pw="$APP_PW" -v report_pw="$REPORT_PW" -f ops/bootstrap.sql
echo "== roles";      as_super -d shopnest_dev -v web_pw="$WEB_PW" -v jobs_pw="$JOBS_PW" -v rahim_pw="$RAHIM_PW" \
                               -v backup_pw="$BACKUP_PW" -v monitor_pw="$MONITOR_PW" -f ops/roles.sql
echo "== extensions"; as_super -d shopnest_dev -f ops/extensions.sql
echo "== migrations"; ops/migrate.sh
echo "== cdc role";   as_super -d shopnest_dev -v cdc_pw="$CDC_PW" -f ops/cdc_role.sql
echo "== seeds";      seeds/reset.sh
echo "== lint";       psql -X -U shopnest_app -d shopnest_dev -v ON_ERROR_STOP=1 -f ops/checks/schema_lint.sql
echo "== smoke test"; psql -X -U shopnest_app -d shopnest_dev -v ON_ERROR_STOP=1 -f ops/checks/smoke_test.sql
echo "== seeds again (the smoke test changed data)"; seeds/reset.sh
```

The guard at the top matters. This script creates roles and a database from scratch. Pointed at a server that already has ShopNest, it would stop at `CREATE ROLE shopnest_app` with an error, but only by luck. The guard makes the refusal deliberate:

```
shopnest_dev already exists: rebuild.sh only runs on an empty server
```

### 4.4 The first run

In your project folder, with the lint and smoke test files from sections 5 and 7 not written yet, and migrations only up to 029:

```bash
podman build -t shopnest-pg:18 ops/ci
podman run -d --name lab171 --env-file ops/ci/lab.env -v "$PWD:/shopnest:z" shopnest-pg:18
podman exec lab171 bash -c 'cd /shopnest && time ops/rebuild.sh'
```

The container runs the scripts from your folder (`-v`). Inside it, `psql` reaches the server at `localhost`.

```
== bootstrap
== roles
== extensions
== migrations
→ 000_schema_migrations.sql
→ 001_create_core_tables.sql
…
→ 018_partition_audit_log.sql
 create_audit_log_partitions
-----------------------------
                           4
→ 019_sellers_multi_tenancy.sql
→ 020_soft_delete_price_history.sql
→ 021_least_privilege.sql
psql:021_least_privilege.sql:11: WARNING:  no privileges could be revoked for "gbtreekey4_in"
psql:021_least_privilege.sql:11: WARNING:  no privileges could be revoked for "gbtreekey4_out"
…                                                                  (212 warnings)
→ 021a_order_items_order_placed_at_expand.sql
→ 021b_orders_id_placed_at_index.sql
…
→ 023_publications.sql
psql:023_publications.sql:13: WARNING:  "wal_level" is insufficient to publish logical changes
…
→ 029_notifications.sql
== cdc role
== seeds
→ 001_seed_core.sql
psql:001_seed_core.sql:11: ERROR:  cannot truncate a table referenced in a foreign key constraint
DETAIL:  Table "product_embeddings" references "products".
HINT:  Truncate table "product_embeddings" at the same time, or use TRUNCATE ... CASCADE.

real    0m1.604s
```

The good news first: **all 35 migration files apply to an empty PostgreSQL 18 server, in 1.6 seconds, without an error.** Sixteen chapters of schema history replay. Then three findings:

**1. The seed reset is broken.** Lessons 8.2 to 12.3 each said "add the new table to the `TRUNCATE` line in `seeds/001_seed_core.sql`". Lessons 16.1 (`checkouts`) and 16.3 (`product_embeddings`) didn't, and nobody ran `./seeds/reset.sh` after 16.1. The final line:

```sql
SET app.seller_id = '1';   -- ShopNest's own store (Lesson 12.2)
TRUNCATE shop.products, shop.customers, shop.categories, shop.orders, shop.order_items,
         shop.product_tags, shop.tags, shop.flash_sales, shop.payments, shop.archived_orders,
         shop.audit_log, shop.email_jobs, shop.product_price_history,
         shop.checkouts, shop.product_embeddings RESTART IDENTITY;
```

(`sellers`, `order_statuses` and `pickup_points` stay. Seller 1 and the statuses are reference data created by migrations 019 and 008, and pickup points don't reference products, orders or customers.)

And **`reset.sh`** must refresh both materialized views. `shop.search_words` (Lesson 16.2) was built by migration 026 from an empty catalog, so after a rebuild the "did you mean" search had **no words at all** until the nightly job ran:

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
     -c 'REFRESH MATERIALIZED VIEW shop.daily_sales_mv' -c 'REFRESH MATERIALIZED VIEW shop.search_words'
echo "✅ seed data reset"
```

**2. 212 warnings from migration 021.** `REVOKE EXECUTE ON ALL ROUTINES IN SCHEMA shop FROM PUBLIC` found 212 functions in `shop` that it couldn't revoke anything on. They're all **`btree_gist`**'s. Migration 009 ran `CREATE EXTENSION btree_gist` without a `SCHEMA`, so it went into the first schema on the `search_path`: `shop`. A trusted extension created by a non-superuser still has its objects **owned by the bootstrap superuser**, so `shopnest_app` can't change their privileges. Section 5.3 deals with it.

**3. The `wal_level` warnings are expected.** Publications can be created on any server, but they're only used where `wal_level = logical` (Lesson 14.4). The lab server doesn't need it.

Fix the seed and `reset.sh`, then run the seeds again: `podman exec lab171 bash -c 'cd /shopnest && seeds/reset.sh'`. The data loads. Now the schema builds and the data loads. Does the result follow the rules the lessons taught?

---

## 5. Checking the schema against its rules

### 5.1 Rules as queries

Every lesson ended with rules: index your foreign keys, give tenant tables RLS, fix the `search_path` of every `SECURITY DEFINER` function. A rule that only lives in a lesson is checked by whoever remembers it. A rule written as a **query that lists violations** is checked on every build:

```sql
-- ops/checks/schema_lint.sql
-- Rules the ShopNest schema must keep (Lesson 17.1). Each rule INSERTs its violations;
-- the script prints them and fails (psql exit code 3) if there are any. CI runs it after ops/rebuild.sh:
--   psql -U shopnest_app -d shopnest_dev -v ON_ERROR_STOP=1 -f ops/checks/schema_lint.sql
\set QUIET on
CREATE TEMP TABLE lint (rule text, object text, detail text);

-- 1. Tenant data and API-writable tables need row-level security (Lesson 13.2)
INSERT INTO lint
SELECT '1 rls', c.oid::regclass::text,
       concat_ws(', ', CASE WHEN has_table_privilege('shopnest_web', c.oid, 'INSERT,UPDATE,DELETE') THEN 'API can write' END,
                       CASE WHEN a.attname IS NOT NULL THEN 'has seller_id' END)
FROM   pg_class c
LEFT   JOIN pg_attribute a ON a.attrelid = c.oid AND a.attname = 'seller_id' AND NOT a.attisdropped
WHERE  c.relnamespace = 'shop'::regnamespace
AND    c.relkind IN ('r', 'p') AND NOT c.relispartition
AND    NOT c.relrowsecurity
AND    (a.attname IS NOT NULL OR has_table_privilege('shopnest_web', c.oid, 'INSERT,UPDATE,DELETE'))
AND    c.oid NOT IN ('shop.customers'::regclass,    -- global, not tenant data (Lesson 12.2)
                     'shop.email_jobs'::regclass);  -- INSERT only, at checkout (migrations 029, 030)

-- 2. Foreign keys need an index on their first column (Lesson 3.2)
INSERT INTO lint
SELECT '2 fk index', con.conrelid::regclass::text, con.conname
FROM   pg_constraint con
WHERE  con.contype = 'f'
AND    con.connamespace = 'shop'::regnamespace
AND    con.conname <> 'orders_status_fkey'          -- 6-row lookup table, statuses are never deleted
AND    NOT EXISTS (SELECT FROM pg_index i
                   WHERE  i.indrelid = con.conrelid AND i.indkey[0] = con.conkey[1]);

-- 3. SECURITY DEFINER needs a fixed search_path (Lesson 13.1)
INSERT INTO lint
SELECT '3 definer path', p.oid::regprocedure::text, 'SECURITY DEFINER without SET search_path'
FROM   pg_proc p
WHERE  p.pronamespace IN ('shop'::regnamespace, 'pgbouncer'::regnamespace)
AND    p.prosecdef
AND    NOT EXISTS (SELECT FROM unnest(p.proconfig) AS c WHERE c LIKE 'search_path=%');

-- 4. Nothing in shop is executable by PUBLIC (Lesson 13.1)
INSERT INTO lint
SELECT '4 public execute', p.oid::regprocedure::text, 'EXECUTE granted to PUBLIC'
FROM   pg_proc p
WHERE  p.pronamespace = 'shop'::regnamespace
AND    has_function_privilege('public', p.oid, 'EXECUTE');

-- 5. Every table has a primary key
INSERT INTO lint
SELECT '5 primary key', c.oid::regclass::text, 'no primary key'
FROM   pg_class c
WHERE  c.relnamespace = 'shop'::regnamespace
AND    c.relkind IN ('r', 'p') AND NOT c.relispartition
AND    NOT EXISTS (SELECT FROM pg_constraint k WHERE k.conrelid = c.oid AND k.contype = 'p');

-- 6. No half-finished work: invalid indexes, NOT VALID constraints (Lessons 9.5, 12.4)
INSERT INTO lint
SELECT '6 unfinished', i.indexrelid::regclass::text, 'invalid index'
FROM   pg_index i JOIN pg_class c ON c.oid = i.indexrelid
WHERE  c.relnamespace = 'shop'::regnamespace AND NOT i.indisvalid
UNION ALL
SELECT '6 unfinished', conrelid::regclass::text, conname || ' is NOT VALID'
FROM   pg_constraint
WHERE  connamespace = 'shop'::regnamespace AND NOT convalidated;

-- 7. Types the project avoids (Lesson 2.1)
INSERT INTO lint
SELECT '7 column type', a.attrelid::regclass || '.' || a.attname, format_type(a.atttypid, a.atttypmod)
FROM   pg_attribute a JOIN pg_class c ON c.oid = a.attrelid
WHERE  c.relnamespace = 'shop'::regnamespace
AND    c.relkind IN ('r', 'p') AND NOT c.relispartition
AND    a.attnum > 0 AND NOT a.attisdropped
AND    a.atttypid IN ('timestamp'::regtype, 'bpchar'::regtype, 'varchar'::regtype, 'money'::regtype, 'json'::regtype);

-- 8. Extensions live in the extensions schema (Lesson 16.2)
INSERT INTO lint
SELECT '8 extension schema', e.extname, 'in schema ' || e.extnamespace::regnamespace
FROM   pg_extension e
WHERE  e.extname <> 'plpgsql' AND e.extnamespace <> 'extensions'::regnamespace;

-- 9. Audit-log partitions exist for this month and the next two; the default partition is empty (Lesson 12.1)
INSERT INTO lint
SELECT '9 partitions', 'shop.audit_log', 'missing partition ' || to_char(m AT TIME ZONE 'UTC', 'YYYY_MM')
FROM   generate_series(date_trunc('month', now(), 'UTC'), date_trunc('month', now(), 'UTC') + interval '2 months',
                       interval '1 month') AS m
WHERE  to_regclass('shop.audit_log_' || to_char(m AT TIME ZONE 'UTC', 'YYYY_MM')) IS NULL
UNION ALL
SELECT '9 partitions', 'shop.audit_log_default', count(*) || ' rows'
FROM   shop.audit_log_default HAVING count(*) > 0;

\set QUIET off
SELECT rule, object, detail FROM lint ORDER BY rule, object, detail;

DO $$
DECLARE n int := (SELECT count(*) FROM lint);
BEGIN
    IF n > 0 THEN
        RAISE EXCEPTION 'schema lint: % violation(s)', n;
    END IF;
    RAISE NOTICE 'schema lint: all rules pass';
END;
$$;
```

Design notes:

- **Each rule cites its lesson.** When a rule fails, the reason is one click away.
- **Exceptions are written down, with the reason.** `customers` has no RLS on purpose: a customer isn't any seller's data, and the API finds one by login (Lesson 12.2, section 5.1). `orders_status_fkey` points at a 6-row lookup table whose rows are never deleted, so the index would never be used. An exception in the rule is reviewed like code. An exception that lives in someone's head is how rules decay.
- **The `DO` block turns "rows found" into an exit code.** `RAISE EXCEPTION` + `ON_ERROR_STOP` makes psql exit with 3, which fails CI. A query that prints violations and exits 0 gets ignored within a month.
- Rule 2 checks the **first** column: a foreign key on `(order_id, seller_id)` is served by the primary key `(order_id, product_id)`, because a lookup by `order_id` finds an order's few items either way (Lesson 9.2).
- Rule 4 uses `has_function_privilege('public', …)`: the pseudo-role `PUBLIC` written as a string.

### 5.2 216 violations

Against the database from section 4.4 (migrations 000–029):

```
        rule        |             object             |           detail
--------------------+--------------------------------+----------------------------
 1 rls              | flash_sales                    | API can write
 1 rls              | product_tags                   | API can write
 2 fk index         | checkouts                      | checkouts_customer_id_fkey
 4 public execute   | cash_dist(money,money)         | EXECUTE granted to PUBLIC
 4 public execute   | date_dist(date,date)           | EXECUTE granted to PUBLIC
 …                                                      (212 rows of rule 4: all btree_gist)
 8 extension schema | btree_gist                     | in schema shop
(216 rows)

psql:ops/checks/schema_lint.sql:101: ERROR:  schema lint: 216 violation(s)
```

Rules 3, 5, 6, 7 and 9 pass: every definer function has its `search_path` (Lesson 13.1's work held), every table has a primary key, 12.4's constraints were validated, no `timestamp` without time zone, partitions are ready. The four findings that remain:

### 5.3 `btree_gist` in `shop` (rules 4 and 8)

212 functions like `gbt_int8_consistent(internal, …)` that anyone may execute, in ShopNest's own schema. They're harmless to call (most take `internal` arguments, which SQL can't produce), but they clutter `\df shop.*`, they made migration 021 print 212 warnings, and a lint rule that always fails would get switched off. Move the extension to `extensions`, where Lesson 16.2 put everything else:

```sql
-- migrations/031_btree_gist_schema.sql
-- migrate:superuser   (the extension's objects belong to the bootstrap superuser)
-- Migration 009 created btree_gist in the first schema on the search_path: shop. Its 200-odd
-- support functions then sit next to ShopNest's own, and every "ON ALL ROUTINES IN SCHEMA shop"
-- (migration 021) trips over them. Move it next to the other extensions (Lesson 16.2).
-- A fresh build already has it there (ops/extensions.sql), so this does nothing.
DO $$
BEGIN
    IF (SELECT extnamespace::regnamespace::text FROM pg_extension WHERE extname = 'btree_gist') <> 'extensions' THEN
        ALTER EXTENSION btree_gist SET SCHEMA extensions;
    END IF;
END;
$$;
```

Why `migrate:superuser`? As `shopnest_app`:

```
ERROR:  must be owner of type gbtreekey4
```

The extension belongs to `shopnest_app`, but its types and functions belong to `postgres`. The flash-sale exclusion constraint survives the move: it refers to the operator class by its internal id, not by name.

**Fresh builds** get it right from the start: `ops/extensions.sql` now creates `btree_gist` in `extensions` **before** migration 009, whose `CREATE EXTENSION IF NOT EXISTS btree_gist` then does nothing:

```
psql:009_flash_sales.sql:3: NOTICE:  extension "btree_gist" already exists, skipping
```

Both paths end in the same place: existing databases through 031, new ones through `ops/extensions.sql`. Section 8 proves it.

### 5.4 Two tables any seller can write (rule 1)

Migration 021 granted `shopnest_web` `SELECT, INSERT, UPDATE, DELETE` on `flash_sales` and `product_tags`. Migration 022 turned on RLS for products, orders, order items, payments and price history, but not for these two. Lesson 13.2's exercises Q1 and Q3 found exactly this, and their answers wrote the policies. Did a lesson ever turn them into a migration? No. As Dhaka Crafts, on the database from section 4.4:

```sql
BEGIN;
SELECT set_config('app.seller_id', id::text, true) FROM shop.sellers WHERE slug = 'dhaka-crafts';
SELECT f.id, p.sku, p.seller_id, f.name, f.discount_pct
FROM   shop.flash_sales f JOIN shop.products p ON p.id = f.product_id
WHERE  f.name = 'Victory Day';
```

```
 id | sku | seller_id | name | discount_pct
----+-----+-----------+------+--------------
(0 rows)
```

The products are ShopNest's, so RLS hides them. Dhaka Crafts can't even see which products are on sale. And yet:

```sql
UPDATE shop.flash_sales SET discount_pct = 90 WHERE name = 'Victory Day';
INSERT INTO shop.product_tags (product_id, tag_id) VALUES (1, 5);
ROLLBACK;
```

```
UPDATE 2
INSERT 0 1
```

**One seller just put another seller's mug and wall clock on sale at 90% off**, and tagged ShopNest's mug `clearance`. Any bug or SQL injection in a seller's session can do the same. RLS protects only the tables it's turned on for.

### 5.5 The missing index (rule 2)

`checkouts.customer_id` (migration 025) references `customers` with no index. Every check that a customer has no checkouts (deleting one, merging duplicates like migration 004 did) scans the whole table, and `checkouts` gains a row at every checkout. Lesson 3.2's rule, broken in Lesson 16.1.

---

## 6. Drift: what the lessons did by hand

The lint found what its rules describe. Reading the lessons in order finds the rest: places where a later lesson **assumed** something that no migration did.

| Drift | Where it started | Who relied on it | Fixed by |
|---|---|---|---|
| `archived_orders.seller_id` | 12.2, exercise A1 ("put both changes in a new migration") | 13.2 (§8.5: "has `seller_id`"), 14.1 | 030 |
| RLS on `archived_orders` | 13.2, exercise A2 | 14.1 (the `pg_dump` error names its policy) | 030 |
| RLS on `product_tags`, `flash_sales` | 13.2, exercises A1, A3 | nobody: the hole stayed open | 030 |
| `checkouts.customer_id` index | 16.1 | | 030 |
| `shopnest_web` can read and update every email job | 13.1 (021's grant) | 16.4 says the API "had no privileges on `email_jobs`" | 030 |
| `search_catalog` missing from 026 | 16.2 ("as in section 4.3") | the storefront search | 026 (section 3.2) |
| Seed `TRUNCATE` without `checkouts`, `product_embeddings` | 16.1, 16.3 | `./seeds/reset.sh` | seeds (section 4.4) |
| `search_words` never refreshed by `reset.sh` | 16.2 | typo correction after a reset | `reset.sh` (section 4.4) |
| `btree_gist` in `shop` | 6.4 (migration 009) | 021's 212 warnings | 031, `ops/extensions.sql` |

The email-jobs one needs a closer look. Lesson 16.4 needed `shopnest_web` to insert into the queue at checkout, and wrote migration 029 carefully: `INSERT`, plus `SELECT` on just the two columns `ON CONFLICT` reads. But migration 021 had already granted much more:

```sql
GRANT SELECT, INSERT, UPDATE ON shop.customers, shop.email_jobs TO shopnest_web;
```

Lesson 16.4's lab built its roles from scratch and never ran 021, so it never saw this. In the real schema, the API role reads the whole queue, including what the email worker wrote:

```
 order_id |      kind      | status |                   last_error
----------+----------------+--------+------------------------------------------------
        9 | payment_failed | failed | SMTP 550: mailbox sadia.r@mail.com unavailable
```

A customer's email address, readable by the role that SQL injection would run as. Migration 029's column grant was the intended permission. The fix revokes the rest.

### 6.1 `migrations/030_close_drift.sql`

```sql
-- migrations/030_close_drift.sql
-- Lesson 17.1: what the rebuild and the schema checks found. Exercise answers that later lessons
-- relied on, a missing foreign-key index, and a grant wider than migration 029 assumed.
-- Safe on a database where you already ran some of these by hand.

-- ---------------------------------------------------------------
-- 1. Archived orders keep their seller (Lesson 12.2, A1)
-- ---------------------------------------------------------------
ALTER TABLE shop.archived_orders
    ADD COLUMN IF NOT EXISTS seller_id bigint NOT NULL DEFAULT 1
        CONSTRAINT archived_orders_seller_id_fkey REFERENCES shop.sellers (id);
ALTER TABLE shop.archived_orders ALTER COLUMN seller_id DROP DEFAULT;
CREATE INDEX IF NOT EXISTS archived_orders_seller_id_idx ON shop.archived_orders (seller_id);

-- Migration 014's procedure, copied whole, with step 2 copying seller_id (Lesson 12.2, A1)
CREATE OR REPLACE PROCEDURE shop.archive_old_orders(
    IN    p_older_than     timestamptz,
    IN    p_batch_size     int DEFAULT 1000,
    INOUT p_archived_count int DEFAULT 0
)
LANGUAGE plpgsql
AS $$
-- … the body of migration 014, unchanged except step 2:
        INSERT INTO shop.archived_orders
            (id, public_id, seller_id, customer_id, status, total_amount, currency, placed_at, items, payments)
        SELECT o.id, o.public_id, o.seller_id, o.customer_id, o.status, o.total_amount, o.currency, o.placed_at,
-- … the rest of migration 014's body
$$;

-- ---------------------------------------------------------------
-- 2. Row-level security on the three tables 022 left open (Lesson 13.2, A1–A3)
--    DROP POLICY IF EXISTS first: a database where you ran the answers keeps working.
-- ---------------------------------------------------------------
ALTER TABLE shop.archived_orders ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS archived_orders_seller     ON shop.archived_orders;
DROP POLICY IF EXISTS archived_orders_staff_read ON shop.archived_orders;
DROP POLICY IF EXISTS archived_orders_jobs       ON shop.archived_orders;
CREATE POLICY archived_orders_seller ON shop.archived_orders
    FOR SELECT TO shopnest_web
    USING (seller_id = shop.current_seller_id());
CREATE POLICY archived_orders_staff_read ON shop.archived_orders
    FOR SELECT TO shopnest_readonly USING (true);
CREATE POLICY archived_orders_jobs ON shop.archived_orders
    FOR ALL TO shopnest_jobs USING (true) WITH CHECK (true);

-- Tags follow the product: visible when the product is, writable only on your own products
ALTER TABLE shop.product_tags ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS product_tags_via_product ON shop.product_tags;
DROP POLICY IF EXISTS product_tags_staff_read  ON shop.product_tags;
CREATE POLICY product_tags_via_product ON shop.product_tags
    FOR ALL TO shopnest_web
    USING      (EXISTS (SELECT 1 FROM shop.products p WHERE p.id = product_tags.product_id))
    WITH CHECK (EXISTS (SELECT 1 FROM shop.products p
                        WHERE  p.id = product_tags.product_id
                        AND    p.seller_id = shop.current_seller_id()));
CREATE POLICY product_tags_staff_read ON shop.product_tags
    FOR SELECT TO shopnest_readonly USING (true);

-- Flash sales: the same pattern
ALTER TABLE shop.flash_sales ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS flash_sales_via_product  ON shop.flash_sales;
DROP POLICY IF EXISTS flash_sales_seller_write ON shop.flash_sales;
DROP POLICY IF EXISTS flash_sales_staff_read   ON shop.flash_sales;
CREATE POLICY flash_sales_via_product ON shop.flash_sales
    FOR SELECT TO shopnest_web
    USING (EXISTS (SELECT 1 FROM shop.products p WHERE p.id = flash_sales.product_id));
CREATE POLICY flash_sales_seller_write ON shop.flash_sales
    FOR ALL TO shopnest_web
    USING      (EXISTS (SELECT 1 FROM shop.products p
                        WHERE p.id = flash_sales.product_id AND p.seller_id = shop.current_seller_id()))
    WITH CHECK (EXISTS (SELECT 1 FROM shop.products p
                        WHERE p.id = flash_sales.product_id AND p.seller_id = shop.current_seller_id()));
CREATE POLICY flash_sales_staff_read ON shop.flash_sales
    FOR SELECT TO shopnest_readonly USING (true);

-- ---------------------------------------------------------------
-- 3. Every checkout has a customer; deleting or merging a customer must not scan all checkouts
-- ---------------------------------------------------------------
CREATE INDEX IF NOT EXISTS checkouts_customer_id_idx ON shop.checkouts (customer_id);

-- ---------------------------------------------------------------
-- 4. The API only enqueues emails (migration 029). Migration 021 also let it read and change
--    every job of every customer. A table-level REVOKE also removes the column grants,
--    so 029's column grant (for ON CONFLICT) is given back right after.
-- ---------------------------------------------------------------
REVOKE SELECT, UPDATE ON shop.email_jobs FROM shopnest_web;
GRANT  SELECT (order_id, kind) ON shop.email_jobs TO shopnest_web;
```

(In the file, write out the procedure's whole body, as in migration 014 with Lesson 12.2's change. The `…` lines above only keep this page short.)

Design notes:

- **Idempotent where it can be**: `IF NOT EXISTS`, `DROP POLICY IF EXISTS`, `CREATE OR REPLACE`. If you ran Lesson 13.2's answers by hand, the policies are replaced with identical ones, not duplicated. If you ran 12.2's A1, the column is kept.
- **The `staff_read` policies are new.** Lesson 13.2's A3 gave `flash_sales` policies for `shopnest_web` only. With RLS on, `report_user` would then see **zero flash sales**, with no error (the same trap as 14.1's backup). Every table with RLS needs a policy for every role that reads it (exercise Q2 turns that into a lint rule).
- **The last two lines.** My first version of 030 had only the `REVOKE`. The lint passed. But a table-level `REVOKE` **also revokes the column-level grants** on that table, so 029's `SELECT (order_id, kind)` was gone too:

```
INSERT INTO shop.email_jobs (order_id, kind) VALUES (11, 'order_confirmation')
ON CONFLICT (order_id) WHERE kind = 'order_confirmation' DO NOTHING;
ERROR:  permission denied for table email_jobs
```

Every checkout would have failed. The lint checks what the schema **is**, not whether the application can still **work**. That needs a different check.

---

## 7. The smoke test: real work, as the real roles

### 7.1 Why

A lint rule can say "this table has RLS". It can't say "and a shopper can still check out". The checkout path crosses five tables, three policies, two triggers and two grants that 029 and 030 just changed. The only proof it works is to **do it, as `shopnest_web`**, and the same for every other role.

The smoke test connects as each production role with `\connect - <role>`, so it gets that role's `CONNECT` right, grants, RLS policies and `ALTER ROLE … SET` settings. It doesn't `SET ROLE` from a superuser, which would skip some of them. For the things that must **fail**, a `DO` block raises unless the right error happened. A refusal that suddenly succeeds is a test failure, not a silent pass.

### 7.2 `ops/checks/smoke_test.sql`

```sql
-- ops/checks/smoke_test.sql
-- The main flows, each as the role that runs it in production (Lesson 17.1). Lint checks the rules;
-- this checks that the grants, policies and functions still let the real work happen, and that
-- the forbidden things fail. It CHANGES DATA: run it on a fresh build, then ./seeds/reset.sh.
--   psql -X -v ON_ERROR_STOP=1 -d shopnest_dev -f ops/checks/smoke_test.sql
-- Logins come from ~/.pgpass. A failed expectation raises an error and psql stops (exit code 3).
\set QUIET on
\pset footer off

-- ---------------------------------------------------------------
\echo '== 1. Shopper checkout (shopnest_web, Lessons 16.1 and 16.4)'
-- ---------------------------------------------------------------
\connect - shopnest_web
BEGIN;
SELECT set_config('app.customer_id', id::text, true) FROM shop.customers WHERE email = 'nadia@mail.com' \gset
SELECT set_config('app.seller_id', '', true) \gset

INSERT INTO shop.checkouts (id, customer_id)
VALUES ('5e1f0000-0000-4000-8000-000000000171', shop.current_customer_id());

-- One cart, two sellers: ShopNest's desk lamp and River Loom's throw
SELECT set_config('app.seller_id', '1', true) \gset
UPDATE shop.products SET stock = stock - 1 WHERE sku = 'LGT-LMP-DSK' AND seller_id = 1 AND stock >= 1;
INSERT INTO shop.orders (customer_id, checkout_id, total_amount)
SELECT shop.current_customer_id(), '5e1f0000-0000-4000-8000-000000000171', price
FROM   shop.products WHERE sku = 'LGT-LMP-DSK' AND seller_id = 1
RETURNING id AS order_1 \gset
INSERT INTO shop.order_items (order_id, product_id, quantity, unit_price)
SELECT :order_1, id, 1, price FROM shop.products WHERE sku = 'LGT-LMP-DSK' AND seller_id = 1;
INSERT INTO shop.email_jobs (order_id, kind) VALUES (:order_1, 'order_confirmation')
ON CONFLICT (order_id) WHERE kind = 'order_confirmation' DO NOTHING;

SELECT set_config('app.seller_id', id::text, true) FROM shop.sellers WHERE slug = 'river-loom' \gset
UPDATE shop.products SET stock = stock - 1 WHERE sku = 'TEX-THR-NKS' AND stock >= 1;
INSERT INTO shop.orders (customer_id, checkout_id, total_amount)
SELECT shop.current_customer_id(), '5e1f0000-0000-4000-8000-000000000171', price
FROM   shop.products WHERE sku = 'TEX-THR-NKS'
RETURNING id AS order_2 \gset
INSERT INTO shop.order_items (order_id, product_id, quantity, unit_price)
SELECT :order_2, id, 1, price FROM shop.products WHERE sku = 'TEX-THR-NKS';
INSERT INTO shop.email_jobs (order_id, kind) VALUES (:order_2, 'order_confirmation')
ON CONFLICT (order_id) WHERE kind = 'order_confirmation' DO NOTHING;
SELECT set_config('app.seller_id', '', true) \gset
COMMIT;

\set QUIET off
-- "My orders", across sellers (RLS: orders_customer)
BEGIN;
SELECT set_config('app.customer_id', id::text, true) FROM shop.customers WHERE email = 'nadia@mail.com' \gset
SELECT o.id, s.slug AS seller, o.status, o.total_amount,
       count(i.*) AS items, bool_and(i.order_placed_at = o.placed_at) AS items_have_placed_at
FROM   shop.orders o
JOIN   shop.sellers s     ON s.id = o.seller_id
JOIN   shop.order_items i ON i.order_id = o.id
WHERE  o.checkout_id = '5e1f0000-0000-4000-8000-000000000171'
GROUP  BY o.id, s.slug
ORDER  BY o.id;
COMMIT;

-- ---------------------------------------------------------------
\echo '== 2. Storefront functions (shopnest_web, no context)'
-- ---------------------------------------------------------------
-- Two mugs (product 1, in the Victory Day sale on Dec 16) and a table lamp (product 12)
SELECT * FROM shop.calculate_cart_total(ARRAY[1, 12]::bigint[], ARRAY[2, 1], '2026-12-16 12:00+06');
DO $$
BEGIN
    PERFORM shop.calculate_cart_total(ARRAY['KIT-MUG-350'], ARRAY[1]);
    RAISE EXCEPTION 'FAIL: an ambiguous SKU was priced';
EXCEPTION WHEN raise_exception THEN
    RAISE NOTICE 'ok: %', SQLERRM;
END $$;
SELECT name, price, searched_for FROM shop.search_catalog('cermaic mug', 3);   -- typo: the fallback corrects it (Lesson 16.2)
SELECT count(*) AS similar_without_embeddings FROM shop.similar_products(1);
SELECT count(*) AS pickup_points_near FROM shop.pickup_points_near(90.4125, 23.8103);

-- The payment webhook (Lesson 8.4, SECURITY DEFINER since 13.1): the shopper context isn't needed
SELECT outcome, detail_msg
FROM   shop.process_payment_result(:order_1, 32.50, 'captured', 'pi_smoke_171');

-- ---------------------------------------------------------------
\echo '== 3. Seller isolation (shopnest_web as Dhaka Crafts)'
-- ---------------------------------------------------------------
BEGIN;
SELECT set_config('app.seller_id', id::text, true) FROM shop.sellers WHERE slug = 'dhaka-crafts' \gset
SELECT count(*) AS my_orders, (SELECT count(*) FROM shop.products) AS my_products FROM shop.orders;
-- Another seller's flash sale: UPDATE can't see it (migration 030)
DO $$
DECLARE n int;
BEGIN
    UPDATE shop.flash_sales SET discount_pct = 90 WHERE name = 'Victory Day';
    GET DIAGNOSTICS n = ROW_COUNT;
    IF n <> 0 THEN RAISE EXCEPTION 'FAIL: a seller changed % flash sales of another seller', n; END IF;
    RAISE NOTICE 'ok: another seller''s flash sales are out of reach (0 rows updated)';
END $$;
-- Tagging another seller's product (migration 030), reading the email queue (migration 030)
DO $$
BEGIN
    INSERT INTO shop.product_tags (product_id, tag_id) VALUES (1, 1);
    RAISE EXCEPTION 'FAIL: a seller tagged another seller''s product';
EXCEPTION WHEN insufficient_privilege THEN
    RAISE NOTICE 'ok: refused: %', SQLERRM;
END $$;
DO $$
BEGIN
    PERFORM * FROM shop.email_jobs;          -- count(*) would work: it needs SELECT on any one column
    RAISE EXCEPTION 'FAIL: the API can read the email queue';
EXCEPTION WHEN insufficient_privilege THEN
    RAISE NOTICE 'ok: refused: %', SQLERRM;
END $$;
COMMIT;

-- ---------------------------------------------------------------
\echo '== 4. Scheduled jobs (shopnest_jobs, Lessons 8.2, 12.1, 13.1)'
-- ---------------------------------------------------------------
\connect - shopnest_jobs
CALL shop.archive_old_orders('2026-12-03 00:00+00', 2);
SELECT id, seller_id, status, jsonb_array_length(items) AS items FROM shop.archived_orders ORDER BY id;
REFRESH MATERIALIZED VIEW CONCURRENTLY shop.daily_sales_mv;
REFRESH MATERIALIZED VIEW CONCURRENTLY shop.search_words;
SELECT shop.create_audit_log_partitions(3) AS partitions_created;

-- ---------------------------------------------------------------
\echo '== 5. Analysts (report_user): reports yes, personal data no'
-- ---------------------------------------------------------------
\connect - report_user
SELECT sale_day, order_count, revenue FROM shop.daily_sales_mv ORDER BY sale_day DESC LIMIT 3;
-- Who changed the smoke test's orders: the audit trigger records the login role (Lesson 13.1)
SELECT a.record_id AS order_id, a.action, a.changed_by, a.new_data->>'status' AS status
FROM   shop.audit_log a
WHERE  a.table_name = 'orders'
AND    a.record_id IN (SELECT id FROM shop.orders WHERE checkout_id = '5e1f0000-0000-4000-8000-000000000171')
ORDER  BY a.id;
DO $$
BEGIN
    PERFORM email FROM shop.customers LIMIT 1;
    RAISE EXCEPTION 'FAIL: report_user can read emails';
EXCEPTION WHEN insufficient_privilege THEN
    RAISE NOTICE 'ok: refused: %', SQLERRM;
END $$;
DO $$
BEGIN
    UPDATE shop.tags SET name = name WHERE false;
    RAISE EXCEPTION 'FAIL: report_user can write';
EXCEPTION WHEN insufficient_privilege OR read_only_sql_transaction THEN
    RAISE NOTICE 'ok: refused: %', SQLERRM;
END $$;
```

Notes:

- **Two RLS contexts in one checkout**, as Lesson 16.1 does it: `app.customer_id` for the whole transaction, `app.seller_id` switched per seller so each seller's stock and order pass that seller's `WITH CHECK`.
- **`items_have_placed_at`** checks 12.4's trigger: every new item got its order's `placed_at`.
- **The `count(*)` comment** came from the test's first version, which failed: `SELECT count(*) FROM shop.email_jobs` **works** for `shopnest_web`, because `count(*)` needs `SELECT` on any one column, and the API keeps `order_id` and `kind`. The test now asks for every column.
- **Rule 4's `\connect - shopnest_jobs`** runs the nightly jobs with their real privileges: Lesson 13.1's `MAINTAIN` for the refreshes, 030's policy for the archive.

### 7.3 The bug in `calculate_cart_total`

The smoke test's first version priced a cart by SKU, the way migration 013 was written:

```sql
SELECT * FROM shop.calculate_cart_total(ARRAY['KIT-MUG-350', 'LGT-LMP-TBL'], ARRAY[2, 1]);
```

```
ERROR:  One or more SKUs were not found or are unpublished
CONTEXT:  PL/pgSQL function calculate_cart_total(text[],integer[],timestamp with time zone) line 30 at RAISE
```

Both products exist and are published. Since migration 019, **a SKU is unique per seller only**, and seed 007 gives Dhaka Crafts a `KIT-MUG-350` of its own:

```
 id |     slug     |     sku     |      name      | price
----+--------------+-------------+----------------+-------
  1 | shopnest     | KIT-MUG-350 | Ceramic Mug    | 12.50
 19 | dhaka-crafts | KIT-MUG-350 | Terracotta Mug |  9.50
```

The join found **three** products for two SKUs, the count didn't match, and the function reported "not found". It had been broken since Lesson 12.2. No lesson after 12.2 called it with that mug, and it also still priced soft-deleted products, because it was written before `deleted_at` existed (Lesson 12.3).

You can't fix this by editing 013 (exercise Q4). It gets its own migration:

```sql
-- migrations/032_cart_total_by_product_id.sql
-- Lesson 17.1. shop.calculate_cart_total (migration 013) finds products by SKU. Since migration 019 a SKU is
-- unique per seller only, and seed 007's Dhaka Crafts sells a KIT-MUG-350 too: a cart with the mug matched
-- two products and failed with "not found". It also still priced soft-deleted products (migration 020).
-- Carts now pass product ids; the SKU version stays for old callers and refuses an ambiguous SKU clearly.

-- 1. By product id: the version the API should call
CREATE FUNCTION shop.calculate_cart_total(
    p_product_ids bigint[],
    p_qtys        int[],
    p_at          timestamptz DEFAULT now()
) RETURNS TABLE (
    subtotal    numeric(12,2),
    discount    numeric(12,2),
    shipping    numeric(12,2),
    grand_total numeric(12,2)
)
LANGUAGE plpgsql
STABLE
AS $$
DECLARE
    v_subtotal    numeric(12,2) := 0;
    v_discounted  numeric(12,2) := 0;
    v_found_count int;
BEGIN
    IF p_product_ids IS NULL OR p_qtys IS NULL
       OR cardinality(p_product_ids) <> cardinality(p_qtys)
       OR cardinality(p_product_ids) = 0 THEN
        RAISE EXCEPTION 'p_product_ids and p_qtys must be non-empty arrays of equal length';
    END IF;

    IF EXISTS (SELECT 1 FROM unnest(p_qtys) AS q WHERE q IS NULL OR q <= 0) THEN
        RAISE EXCEPTION 'All quantities must be positive integers';
    END IF;

    SELECT count(*),
           coalesce(sum(p.price * c.qty), 0),
           coalesce(sum(shop.effective_price(p.id, p_at) * c.qty), 0)
    INTO   v_found_count, v_subtotal, v_discounted
    FROM   unnest(p_product_ids, p_qtys) AS c(product_id, qty)
    JOIN   shop.products p ON p.id = c.product_id
    WHERE  p.is_published AND p.deleted_at IS NULL;

    IF v_found_count <> cardinality(p_product_ids) THEN
        RAISE EXCEPTION 'One or more products were not found, are unpublished or deleted';
    END IF;

    RETURN QUERY
    SELECT v_subtotal,
           v_subtotal - v_discounted,
           CASE WHEN v_discounted >= 50.00 THEN 0.00 ELSE 5.00 END::numeric(12,2),  -- free shipping from $50
           v_discounted + CASE WHEN v_discounted >= 50.00 THEN 0.00 ELSE 5.00 END;
END;
$$;

GRANT EXECUTE ON FUNCTION shop.calculate_cart_total(bigint[], integer[], timestamptz) TO shopnest_web;

-- 2. By SKU (migration 013's signature): resolve to ids, or say exactly what's wrong
CREATE OR REPLACE FUNCTION shop.calculate_cart_total(
    p_skus text[],
    p_qtys int[],
    p_at   timestamptz DEFAULT now()
) RETURNS TABLE (
    subtotal    numeric(12,2),
    discount    numeric(12,2),
    shipping    numeric(12,2),
    grand_total numeric(12,2)
)
LANGUAGE plpgsql
STABLE
AS $$
DECLARE
    v_ambiguous text;
    v_ids       bigint[];
BEGIN
    SELECT min(s.sku) INTO v_ambiguous
    FROM  (SELECT DISTINCT unnest(p_skus) AS sku) s
    WHERE (SELECT count(*) FROM shop.products p
           WHERE p.sku = s.sku AND p.is_published AND p.deleted_at IS NULL) > 1;
    IF v_ambiguous IS NOT NULL THEN
        RAISE EXCEPTION 'SKU % is sold by more than one seller', v_ambiguous
            USING HINT = 'Pass product ids: shop.calculate_cart_total(bigint[], integer[], timestamptz).';
    END IF;

    SELECT array_agg(p.id ORDER BY c.n) INTO v_ids     -- an unknown SKU becomes NULL: "not found" below
    FROM   unnest(p_skus) WITH ORDINALITY AS c(sku, n)
    LEFT   JOIN shop.products p ON p.sku = c.sku AND p.is_published AND p.deleted_at IS NULL;

    RETURN QUERY SELECT * FROM shop.calculate_cart_total(v_ids, p_qtys, p_at);
END;
$$;
```

- **A new overload, not a changed signature.** `calculate_cart_total(text[], …)` and `calculate_cart_total(bigint[], …)` coexist, and PostgreSQL picks one by the argument type. Old callers keep working, and their error now says what's actually wrong.
- **The `GRANT` is needed**: Lesson 13.1's default privileges revoke `EXECUTE` from `PUBLIC` for every new routine. Without the grant, lint rule 4 would pass and the API would get `permission denied`. The smoke test calls the new version as `shopnest_web`, so it would catch the missing grant.
- The same ambiguity affects any API code that looks up products by SKU alone. Lesson 16.1's checkout ran against its own lab data, where SKUs were unique. The cart should carry **product ids** (or `public_id`s), not SKUs.

### 7.4 The whole build, passing

With 030–032 in `migrations/`, a new container:

```bash
podman rm -f -v lab171
podman run -d --name lab171 --env-file ops/ci/lab.env -v "$PWD:/shopnest:z" shopnest-pg:18
podman exec lab171 bash -c 'cd /shopnest && time ops/rebuild.sh'
```

```
== migrations
psql:009_flash_sales.sql:3: NOTICE:  extension "btree_gist" already exists, skipping
…
→ 030_close_drift.sql
→ 031_btree_gist_schema.sql
→ 032_cart_total_by_product_id.sql
== cdc role
== seeds
…
✅ seed data reset
== lint
 rule | object | detail
------+--------+--------
(0 rows)

NOTICE:  schema lint: all rules pass
== smoke test
== 1. Shopper checkout (shopnest_web, Lessons 16.1 and 16.4)
 id |   seller   | status  | total_amount | items | items_have_placed_at
----+------------+---------+--------------+-------+----------------------
 15 | shopnest   | pending |        32.50 |     1 | t
 16 | river-loom | pending |        45.00 |     1 | t

== 2. Storefront functions (shopnest_web, no context)
 subtotal | discount | shipping | grand_total
----------+----------+----------+-------------
    65.00 |     4.00 |     0.00 |       61.00

NOTICE:  ok: SKU KIT-MUG-350 is sold by more than one seller
    name     | price | searched_for
-------------+-------+--------------
 Ceramic Mug | 12.50 | ceramic mug

 similar_without_embeddings
----------------------------
                          0

 pickup_points_near
--------------------
                  0

 outcome |    detail_msg
---------+-------------------
 paid    | Order marked paid

== 3. Seller isolation (shopnest_web as Dhaka Crafts)
 my_orders | my_products
-----------+-------------
         1 |           2

NOTICE:  ok: another seller's flash sales are out of reach (0 rows updated)
NOTICE:  ok: refused: new row violates row-level security policy for table "product_tags"
NOTICE:  ok: refused: permission denied for table email_jobs
== 4. Scheduled jobs (shopnest_jobs, Lessons 8.2, 12.1, 13.1)
NOTICE:  Archived batch of 2 orders (total: 2)
NOTICE:  Archived batch of 2 orders (total: 4)
 id | seller_id |  status   | items
----+-----------+-----------+-------
  1 |         1 | delivered |     1
  2 |         1 | delivered |     1
  3 |         1 | delivered |     1
  4 |         1 | delivered |     1

REFRESH MATERIALIZED VIEW
REFRESH MATERIALIZED VIEW
 partitions_created
--------------------
                  0

== 5. Analysts (report_user): reports yes, personal data no
  sale_day  | order_count | revenue
------------+-------------+---------
 2026-12-20 |           2 |   77.50
 2026-12-14 |           1 |   45.00
 2026-12-10 |           1 |   37.00

 order_id | action |  changed_by  | status
----------+--------+--------------+---------
       15 | INSERT | shopnest_web | pending
       16 | INSERT | shopnest_web | pending
       15 | UPDATE | shopnest_web | paid

NOTICE:  ok: refused: permission denied for table customers
NOTICE:  ok: refused: cannot execute UPDATE in a read-only transaction
== seeds again (the smoke test changed data)
…
✅ seed data reset

real    0m2.180s
```

(Your `sale_day` is the day you run it. `partitions_created` is 0 because the build created this month and three ahead a few seconds earlier.)

**An empty server to a seeded, checked, smoke-tested ShopNest in 2.2 seconds, exit code 0.** A few things to read in it:

- The cart: two mugs on Victory Day at 16% off (2 × 10.50) plus a 40.00 lamp: 61.00, so shipping is free. Lesson 8.1's arithmetic, through Lesson 6.4's flash sale, through the new overload.
- `search_catalog('cermaic mug')`: no match as typed, corrected to `ceramic mug` from `search_words`, which is only possible because `reset.sh` now refreshes it.
- Dhaka Crafts sees **its own** 1 order and 2 products: Lesson 13.2's policies.
- The archive kept `seller_id = 1`: 030's procedure.
- `changed_by = shopnest_web` for all three audit rows, including the `UPDATE` made by the `SECURITY DEFINER` payment function. Lesson 13.1 switched the audit to `session_user` for exactly this.

---

## 8. Your database: adopting the runner

### 8.1 Don't run `migrate.sh` yet

Your `shopnest_dev` was built by hand. Its `schema_migrations` has one row, `'000'`. To the runner, everything else is pending:

```bash
ops/migrate.sh --status | wc -l
```

```
37
```

If you run it anyway:

```
→ 001_create_core_tables.sql
psql:001_create_core_tables.sql:15: ERROR:  relation "categories" already exists
```

It stops at once, and because 001 ran inside a transaction, nothing changed. A runner that doesn't use transactions would be dangerous here. This one fails safely. But the database must first be told what it already has.

### 8.2 Prove it matches before you record it

Recording 000–029 as applied is a **claim**: "this database is what those files produce". Check it before you make it. Compare your database with a fresh build up to 029, by dumping both schemas:

```bash
#!/usr/bin/env bash
# ops/dump_schema.sh: write schema/shopnest.sql, the whole schema as the database sees it (Lesson 17.1).
# CI runs it after ops/rebuild.sh, then `git diff --exit-code schema/`: commit the file with your migration.
# --restrict-key: a fixed key instead of a random one (pg_dump 18), so identical schemas give identical files.
# Monthly audit-log partitions are left out: they change with the calendar, not with migrations.
set -euo pipefail
cd "$(dirname "$0")/.."
mkdir -p schema
pg_dump -U postgres -d shopnest_dev --schema-only --restrict-key=shopnest \
        --exclude-table='shop.audit_log_2*' --file=schema/shopnest.sql
echo "schema/shopnest.sql: $(wc -l < schema/shopnest.sql) lines"
```

- **`--restrict-key`**: since the August 2025 security releases, `pg_dump` wraps its output in `\restrict <key>` … `\unrestrict <key>` with a **random** key, so two dumps of the same schema always differ in those two lines. A fixed key makes the output reproducible.
- **`--exclude-table='shop.audit_log_2*'`**: `audit_log_2026_12` exists because of the date the build ran, not because of a migration. Leaving the monthly partitions out keeps the file stable from month to month. The default partition and the parent table stay.

Run it against your database (as `postgres`, from your machine) and against the lab's fresh build, and `diff` the two files. Expect differences, and read each one:

- **Objects that exist only in yours**: lab leftovers (a `lab` schema from Level 3, a test table you forgot to drop), or an exercise answer. Drop the leftovers. Keep the answers that 030 covers.
- **Objects that exist only in the fresh build**: something your database never got. For example, if you skipped Lesson 16.2's section 4.3, `search_catalog`.
- **Same objects, different definitions**: a migration you changed after running it, or something you changed by hand afterwards.

Make yours match, then record it. I simulated this path: a database built lesson by lesson with `psql -f` in history's order (`021a`–`021e` **before** `021`, `ops/roles.sql` just before `021`, PostGIS just before 027), then adopted:

```sql
-- ops/adopt_runner.sql: one time, on a database built by hand before ops/migrate.sh existed (Lesson 17.1).
-- Records 000–029 as applied. Check first that your database really has them: Lesson 17.1, section 8.2.
--   psql -U shopnest_app -d shopnest_dev -v ON_ERROR_STOP=1 -1 -f ops/adopt_runner.sql
INSERT INTO shop.schema_migrations (version)
SELECT v FROM unnest(ARRAY['000','001','002','003','004','005','006','007','008','009',
                           '010','011','012','013','014','015','016','017','018','019','020',
                           '021a','021b','021c','021d','021e','021',
                           '022','023','024','025','026','027','028','029']) AS v
ON CONFLICT (version) DO NOTHING;
SELECT count(*) AS recorded FROM shop.schema_migrations;
```

```
INSERT 0 34
 recorded
----------
       35
```

```bash
ops/migrate.sh --status
ops/migrate.sh
```

```
pending: 030_close_drift.sql
pending: 031_btree_gist_schema.sql
pending: 032_cart_total_by_product_id.sql
→ 030_close_drift.sql
→ 031_btree_gist_schema.sql
→ 032_cart_total_by_product_id.sql
```

The lint passed, the smoke test passed, and then the comparison with a completely fresh build:

```bash
diff hand_built/schema/shopnest.sql fresh/schema/shopnest.sql
```

```
2606d2605
< GRANT SELECT ON TABLE shop.products TO shopnest_cdc;
2607a2607
> GRANT SELECT ON TABLE shop.products TO shopnest_cdc;
```

**3,075 lines, and the only difference is the order of two `GRANT` lines.** `pg_dump` writes a table's privileges in the order they were granted. In history, `ops/cdc_role.sql` (Lesson 14.4) ran before migration 028 granted `SELECT` to `shopnest_jobs`. In a rebuild, `cdc_role.sql` runs after all migrations. Same privileges, different order.

So the different `021` order (section 2.2) didn't matter, `btree_gist` ended up in the same place by two routes, and 030 converged a database where exercise answers might or might not have been applied. History and rebuild agree.

---

## 9. The schema snapshot

`ops/dump_schema.sh` is useful beyond the comparison above. Commit its output, `schema/shopnest.sql`, and have CI check it on every pull request:

```bash
podman build -t shopnest-pg:18 ops/ci
podman run -d --name ci --env-file ops/ci/lab.env -v "$PWD:/shopnest:z" shopnest-pg:18
podman exec ci bash -c 'cd /shopnest && ops/rebuild.sh && ops/dump_schema.sh'
git diff --exit-code -- schema/      # fails if the committed snapshot is out of date
podman rm -f -v ci
```

What that buys:

- **A migration's real effect, in the review.** A pull request with `030_close_drift.sql` also changes `schema/shopnest.sql`: the reviewer sees the new policies, the column, the changed grants as PostgreSQL stores them. That includes `REVOKE`'s side effect on the column grant, which reading 030 alone wouldn't show.
- **`git log -p schema/shopnest.sql`** answers "when did `email_jobs` lose `UPDATE` for the API?" in one command.
- **The search for "which migration created this?"** becomes a `grep` in one file instead of 38.

The snapshot is generated, never edited. If CI's version differs from the committed one, a migration is missing from the pull request or the snapshot wasn't regenerated.

Things you'll notice when you read it:

```sql
CREATE TABLE shop.audit_log (
    id bigint CONSTRAINT audit_log_id_not_null1 NOT NULL,
    table_name text CONSTRAINT audit_log_table_name_not_null1 NOT NULL,
```

PostgreSQL 18 stores `NOT NULL` as named constraints. Why the `1`? Migration 018 created the new `audit_log` while the old one, renamed `audit_log_old`, still held the name `audit_log_id_not_null`. Your schema carries the history of how it was built, even in names.

---

## 10. The finished schema

### 10.1 By numbers

```
                       what                        |           n
---------------------------------------------------+-----------------------
 tables                                            | 19
 partitions                                        | 5
 views / materialized                              | 1 / 2
 indexes (not on partitions)                       | 55
 constraints: pk / fk / unique / check / exclusion | 19 / 20 / 10 / 28 / 1
 routines                                          | 21
 triggers                                          | 8
 RLS tables / policies                             | 10 / 31
 roles (ShopNest)                                  | 11
 migrations recorded                               | 38
```

### 10.2 The map

```
                 ┌──────────────┐        ┌─────────────────┐
                 │  categories  │        │ order_statuses  │  reference data
                 └──────┬───────┘        └────────┬────────┘
┌─────────┐             │                         │
│ sellers ├──┬──────────┼───────────────┐         │
└─────────┘  │   ┌──────▼──────┐   ┌────▼─────────▼───┐    ┌───────────┐
             ├──►│  products   │◄──┤   order_items    ├───►│  orders   │◄──── customers
             │   └──┬──┬──┬──┬─┘   └──────────────────┘    └─┬──┬──┬───┘        ▲  │ referred_by
             │      │  │  │  │                               │  │  │            │  └──┘
             │      │  │  │  └─► product_price_history       │  │  └─► payments │
             │      │  │  └────► product_embeddings          │  └────► email_jobs│
             │      │  └───────► flash_sales                 └───────► checkouts ┘
             │      └──────────► product_tags ◄── tags
             └─► pickup_points
                                       archived_orders (copies, no FKs into the live tables but sellers)
 platform:  schema_migrations · audit_log (partitioned by month) · search_words (mat. view)
            daily_sales_mv (mat. view) · published_catalog (view)
```

### 10.3 Tables, rows, and who may do what

After `./seeds/reset.sh`, privileges as `S`elect, `I`nsert, `U`pdate, `D`elete (lower case: some columns only):

```
      table_name       | rows | rls | policies | web  | jobs | readonly
-----------------------+------+-----+----------+------+------+----------
 published_catalog     |   18 | f   |        0 | S    |      | S
 archived_orders       |    0 | t   |        3 | S    | SI   | S
 categories            |    5 | f   |        0 | S    |      | S
 checkouts             |    0 | t   |        1 | SI   |      | S
 customers             |    9 | f   |        0 | SIU  |      | s
 email_jobs            |    0 | f   |        0 | sI   | SU   | S
 flash_sales           |    8 | t   |        3 | SIUD |      | S
 order_items           |   17 | t   |        5 | SIUD | S    | S
 order_statuses        |    6 | f   |        0 | S    |      | S
 orders                |   14 | t   |        5 | SIu  | SuD  | S
 payments              |    0 | t   |        3 | S    | SD   | S
 pickup_points         |    0 | t   |        2 | SIu  |      | S
 product_embeddings    |    0 | f   |        0 |      | SIU  | S
 product_price_history |   22 | t   |        2 | S    |      | S
 product_tags          |   21 | t   |        2 | SIUD |      | S
 products              |   22 | t   |        5 | SIu  | S    | S
 schema_migrations     |   38 | f   |        0 |      |      | S
 sellers               |    3 | f   |        0 | S    |      | S
 tags                  |    5 | f   |        0 | S    |      | S
 audit_log             |   63 | f   |        0 |      |      | S
 daily_sales_mv        |    7 | f   |        0 |      |      | S
 search_words          |   40 | f   |        0 |      |      | S
```

How to read it:

- **`web` with RLS**: the privilege says *which commands*, the policies say *which rows*. `orders: SIu` means the API can create orders and change only their `status`, and only in the right seller or customer context.
- **`web` without RLS**: `categories`, `tags`, `order_statuses`, `sellers` are read-only reference data. `customers` is global (section 5.1). `email_jobs` is insert-only plus the two columns `ON CONFLICT` needs.
- **No `web` access at all** to `audit_log` and `product_embeddings`: the API reaches them only through `SECURITY DEFINER` functions (the audit trigger, `similar_products`, `hybrid_search`).
- **`jobs`** has exactly the four jobs: archiving (`orders SuD`, `payments SD`, `archived_orders SI`), the email worker (`email_jobs SU`), the embedding worker (`product_embeddings SIU`), and the refreshes (`MAINTAIN`, not shown).
- **`readonly`** reads everything except personal data: `customers` is `s`, without `email`, `full_name`, `phone`, `date_of_birth` (Lesson 13.1).

### 10.4 Routines

```
                                routine                                |  kind   | definer |                   callers
-----------------------------------------------------------------------+---------+---------+----------------------------------------------
 apply_discount(numeric,numeric)                                       | func    | f       | shopnest_web
 effective_price(bigint,timestamp with time zone)                      | func    | f       | shopnest_web
 calculate_cart_total(text[],integer[],timestamp with time zone)       | func    | f       | shopnest_web
 process_payment_result(bigint,numeric,text,text)                      | func    | t       | shopnest_web
 create_audit_log_partitions(integer,timestamp with time zone)         | func    | t       | shopnest_jobs
 current_seller_id()                                                   | func    | f       | shopnest_jobs shopnest_readonly shopnest_web
 current_customer_id()                                                 | func    | f       | shopnest_jobs shopnest_readonly shopnest_web
 seller_context_is_active()                                            | func    | f       | shopnest_web
 immutable_unaccent(text)                                              | func    | f       |
 search_catalog(text,integer)                                          | func    | t       | shopnest_web
 pickup_points_near(double precision,double precision,integer,integer) | func    | f       | shopnest_web
 embedding_input(text,text)                                            | func    | f       | shopnest_jobs
 similar_products(bigint,integer,double precision)                     | func    | t       | shopnest_web
 hybrid_search(text,halfvec,integer)                                   | func    | t       | shopnest_web
 calculate_cart_total(bigint[],integer[],timestamp with time zone)     | func    | f       | shopnest_web
 archive_old_orders(timestamp with time zone,integer,integer)          | proc    | f       | shopnest_jobs
 set_updated_at()                                                      | trigger | f       |
 log_audit()                                                           | trigger | t       |
 track_price_history()                                                 | trigger | t       |
 set_order_placed_at()                                                 | trigger | f       |
 notify_product_changed()                                              | trigger | f       |
```

Every routine has an explicit list of callers. `immutable_unaccent` has none: it's only called inside `search_words`' definition and by the owner. Trigger functions need no `EXECUTE` (Lesson 16.4: "firing doesn't check `EXECUTE`"). Seven `SECURITY DEFINER` routines, each a deliberate door: payments, partitions, the three storefront searches, and two triggers that write tables the caller can't.

### 10.5 The rules the schema follows

These are the conventions behind the tables above. They're the short version of sixteen chapters, and the checklist for migration 033 and every one after it:

| Area | Rule | Lessons | Checked by |
|---|---|---|---|
| Keys | `bigint GENERATED ALWAYS AS IDENTITY` primary keys; `uuid` `public_id` for anything in a URL | 3.1 | lint 5 |
| Types | `text` + `CHECK`, `numeric(12,2)` for money, `timestamptz` always | 2.1, 3.3 | lint 7 |
| Integrity | Constraints in the database, not only in the API; lookup tables over `CHECK` lists that change | 3.3, 6.3 | |
| Relations | Every FK indexed; `ON DELETE` chosen deliberately (`RESTRICT` for money, `CASCADE` for parts) | 3.2, 3.4 | lint 2 |
| Tenancy | `seller_id` on tenant tables, composite FKs that make cross-tenant rows impossible | 12.2 | |
| Access | One owner, roles per job, default privileges, no `PUBLIC` `EXECUTE` | 13.1 | lint 4, smoke |
| Rows | RLS on tenant data and on every table the API can write; a policy for every reader | 13.2 | lint 1, smoke |
| Definer | `SECURITY DEFINER` only with `SET search_path = pg_catalog, pg_temp`, schema-qualified names | 13.1 | lint 3 |
| History | Audit log by trigger, partitioned by month; price history as temporal ranges | 8.3, 12.1, 12.3 | lint 9 |
| Changes | Additive migrations; `CONCURRENTLY`, `NOT VALID` + `VALIDATE`, batches on big tables | 12.4 | lint 6 |
| Extensions | In `extensions`; untrusted ones in `ops/extensions.sql` | 16.2 | lint 8 |
| Process | Every change is a numbered migration; never edit an applied one; snapshot in Git | 17.1 | CI |

The empty "Checked by" cells are candidates for the next lint rules (exercise Q2 adds one).

### 10.6 Clean up the lab

```bash
podman rm -f -v lab171
podman rmi shopnest-pg:18          # keep it if CI on this machine will use it
```

---

## 11. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Never building from scratch | Nobody knows if `migrations/` still produces the real database | `ops/rebuild.sh` in CI, on every pull request |
| A migration that refers to a lesson or a wiki ("as in section 4.3") | The rebuild silently lacks `search_catalog` | Everything a migration creates is in the migration |
| Exercise or hotfix SQL run by hand, never written down | 13.2's policies existed on one laptop; a seller could rewrite another's flash sales | Every change is a migration, even a one-liner; lint and diff against a fresh build |
| Reusing a migration number | `021_` sorts before `021a_`: the rebuild's order differs from history | Numbers are used once; check `ls migrations | cut -d_ -f1 | uniq -d` |
| Recording migrations as applied without checking | The runner believes a database has what it doesn't | `dump_schema.sh` on both, `diff`, then `adopt_runner.sql` |
| No-transaction migration that can't be re-run | Half-applied, and re-running fails | Make them idempotent (`IF NOT EXISTS`, `WHERE … IS NULL`), or split the non-transactional statement out |
| `CREATE EXTENSION` without `SCHEMA` | `btree_gist`'s 212 functions in `shop`, 212 warnings from `REVOKE … ON ALL ROUTINES` | `SCHEMA extensions`; create untrusted and early ones in `ops/extensions.sql` |
| Table-level `REVOKE` to narrow access | Column grants vanish too: checkout's `ON CONFLICT` fails with `permission denied` | Re-grant the columns in the same migration; test as the role |
| RLS on, but no policy for a reading role | `report_user` sees 0 rows, without an error | A policy per reading role (exercise Q2's lint rule) |
| Testing grants and policies as a superuser or the owner | Everything works, in tests | Smoke test with `\connect - <role>` as each production role |
| A check that prints problems and exits 0 | Ignored within a month | `RAISE EXCEPTION` under `ON_ERROR_STOP`: CI goes red |
| A function written before a later rule (`deleted_at`, per-seller SKUs) | Prices deleted products; "not found" for products that exist | When a migration changes a rule, `grep` the functions that depend on it; smoke-test them |
| Rebuild script that doesn't refuse existing databases | One wrong `PGHOST` away from disaster | The guard at the top of `rebuild.sh` |

---

## 12. Exercises

**Q1.** Migrations 021 and 026 name the database: `GRANT CONNECT ON DATABASE shopnest_dev`, `ALTER DATABASE shopnest_dev SET search_path …`. CI wants to build `shopnest_ci` and `shopnest_test` on one server. Make those statements work for any database name without changing what they do on `shopnest_dev`. Is it safe to edit these two applied migrations?

**Q2.** Write a lint rule that lists tables with RLS where `shopnest_readonly` has `SELECT` but no policy lets it see any row. Run it against the finished schema: what does it find, and what does `report_user` see in those tables?

**Q3.** Migration 026 is `no-transaction`. Suppose the server restarts after its `CREATE FUNCTION shop.immutable_unaccent` but before its `CREATE INDEX CONCURRENTLY` finishes. What state is the database in, what does `ops/migrate.sh` do next time, and how do you recover?

**Q4.** A colleague fixes the SKU bug by editing `013_pricing_functions.sql` directly instead of writing 032. CI is green. What happens to production, to staging (built last month), and to the next new environment? How would ShopNest's tooling reveal it, and what would you add to `migrate.sh` to stop it?

**Q5.** In a year, ShopNest has 120 migrations and the rebuild takes 15 seconds. Someone proposes replacing 000–119 with one `000_baseline.sql` made by `pg_dump --schema-only`. What would that baseline be missing, what happens to existing databases, and how would you do it safely?

**Q6.** Add a check to the smoke test: when a seller is suspended (Lesson 13.2's restrictive policies), `shopnest_web` in that seller's context can't change or add products. Leave the seller active again at the end.

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** psql has a built-in variable with the current database's name, `:DBNAME`. Written as `:"DBNAME"` it becomes a quoted identifier:

```sql
GRANT CONNECT ON DATABASE :"DBNAME" TO shopnest_web, shopnest_jobs, shopnest_admin;
ALTER DATABASE :"DBNAME" SET search_path = shop, analytics, public, extensions;
```

```
GRANT CONNECT ON DATABASE "shopnest_dev" TO shopnest_web;
GRANT
ALTER DATABASE "shopnest_dev" SET search_path = shop, analytics, public, extensions;
ALTER DATABASE
```

Since the migrations run through psql, this works in every environment. `ops/bootstrap.sql`, `ops/roles.sql` and `rebuild.sh`'s guard name the database too: give them a `-v db=…` variable and use `:"db"` there. Editing 021 and 026 is one of the few safe edits to applied migrations: on `shopnest_dev` the statements do **exactly** what they did, and databases that already ran them aren't affected (the runner never re-runs them). Say so in the pull request. The schema snapshot shows no change, which proves it.

**A2.**

```sql
SELECT c.oid::regclass AS table_name
FROM   pg_class c
WHERE  c.relnamespace = 'shop'::regnamespace AND c.relkind IN ('r', 'p') AND NOT c.relispartition
AND    c.relrowsecurity
AND    has_table_privilege('shopnest_readonly', c.oid, 'SELECT')
AND    NOT EXISTS (SELECT FROM pg_policy p
                   WHERE p.polrelid = c.oid AND p.polpermissive
                   AND   p.polcmd IN ('r', '*')
                   AND   (0 = ANY (p.polroles) OR 'shopnest_readonly'::regrole = ANY (p.polroles)))
ORDER  BY 1;
```

```
  table_name
---------------
 checkouts
 pickup_points
```

(`polcmd` `'r'` is `SELECT`, `'*'` is `ALL`; role `0` in `polroles` means `PUBLIC`.) Both come from Level 4 lessons whose policies only name `shopnest_web`. With one checkout in the table, the owner counts 1 and `report_user` counts **0**, without an error: a conversion report built on `checkouts` would show nobody ever checking out. It's not a security problem, but it's a correctness one. Add `CREATE POLICY …_staff_read … FOR SELECT TO shopnest_readonly USING (true)` for both in migration 033, and the rule to the lint as rule 10. (`has_table_privilege` follows role membership, so `report_user` is covered through `shopnest_readonly`. Policies, however, name roles exactly, which is why the rule checks `shopnest_readonly` by name.)

**A3.** Each statement of a no-transaction migration commits on its own. After the crash, the extensions and `immutable_unaccent` exist. The interrupted `CREATE INDEX CONCURRENTLY` left an **invalid** index `products_name_trgm_idx` (Lesson 9.5). Nothing after it ran (`search_words`, `search_catalog`), and `'026'` isn't recorded. Next time, `migrate.sh` runs 026 from the top: `CREATE EXTENSION IF NOT EXISTS` and `ALTER DATABASE` pass, then `CREATE FUNCTION shop.immutable_unaccent` fails with "already exists" and the runner stops. Lint rule 6 would also report the invalid index. Recover by hand: `DROP INDEX CONCURRENTLY shop.products_name_trgm_idx;`, run the rest of the file from the `CREATE INDEX CONCURRENTLY` line on, then `INSERT INTO shop.schema_migrations (version) VALUES ('026');`. The better fix is in the file: `CREATE OR REPLACE FUNCTION`, `DROP INDEX CONCURRENTLY IF EXISTS` before the `CREATE INDEX CONCURRENTLY`, `CREATE MATERIALIZED VIEW IF NOT EXISTS`, `CREATE OR REPLACE FUNCTION` for the search, just as 021b does it. Or split the index into its own small file, as 12.4 did with 021b.

**A4.** CI builds from scratch, so it runs the edited 013: green. **Production and staging** recorded `'013'` long ago and never run it again: they keep the broken function, while every **new** environment gets the fixed one. The environments now differ, and the difference doesn't show anywhere until a customer hits the bug in production. ShopNest's tooling shows it only if someone compares: `dump_schema.sh` on production versus CI's snapshot shows a different `calculate_cart_total` body. To stop it, record a **checksum** with each migration: add `checksum text` to `schema_migrations`, have `migrate.sh` insert `sha256sum` of the file, and on every run compare each recorded checksum with the file's current one, failing on a mismatch ("013 was changed after it was applied"). Comment-only changes like section 3.2's markers would trip it too, so either checksum the file with comment lines stripped, or record those edits deliberately (an `--accept-checksum 013` flag that updates the row, used in a reviewed pull request). Most migration tools (Flyway, Sqitch, golang-migrate's variants) do some version of this.

**A5.** A schema-only dump is missing:

- **Data that migrations insert**: migration 008's six `order_statuses`, 019's seller 1 and 000's own row. Without them, the first order fails its FK to `order_statuses`, and every seed fails on seller 1.
- **Roles and extensions' prerequisites**: the dump's `GRANT … TO shopnest_web` needs `ops/roles.sql` first, and `CREATE EXTENSION postgis` needs the package and a superuser, as now.
- **The `audit_log` partitions** if you dump with `dump_schema.sh`'s exclusion: the baseline must call `create_audit_log_partitions()`.

The procedure: generate the baseline from a fresh build (never from production, which may have drift), add the reference data (`pg_dump --data-only --table=shop.order_statuses`, plus seller 1 as an explicit `INSERT`), and call the partition function. Then **prove** it: build A from 000–119, build B from the baseline, `dump_schema.sh` both, `diff` must be empty. Existing databases already have all of 000–119 recorded. Give the baseline a version they'll treat as applied (e.g. `'119-baseline'`) and add it to their `schema_migrations` with an adoption script like section 8's. Move the old files to `migrations/archive/` rather than deleting them: they're the history of why each thing is the way it is. And ask whether 15 seconds is actually a problem: ShopNest's 38 files take 1.6 s.

**A6.** As the owner, suspend the seller, then test as `shopnest_web`:

```sql
\connect - shopnest_app
UPDATE shop.sellers SET status = 'suspended' WHERE slug = 'dhaka-crafts';
\connect - shopnest_web
DO $$
BEGIN
    PERFORM set_config('app.seller_id', (SELECT id::text FROM shop.sellers WHERE slug = 'dhaka-crafts'), true);
    UPDATE shop.products SET price = price WHERE true;
    IF FOUND THEN RAISE EXCEPTION 'FAIL: a suspended seller changed products'; END IF;
    INSERT INTO shop.products (category_id, sku, name, price) VALUES (1, 'KIT-NEW-1', 'New', 1);
    RAISE EXCEPTION 'FAIL: a suspended seller added a product';
EXCEPTION WHEN insufficient_privilege THEN
    RAISE NOTICE 'ok: suspended seller refused: %', SQLERRM;
END $$;
\connect - shopnest_app
UPDATE shop.sellers SET status = 'active' WHERE slug = 'dhaka-crafts';
```

```
NOTICE:  ok: suspended seller refused: new row violates row-level security policy "products_active_seller" for table "products"
```

The `UPDATE` finds no rows (the restrictive policy's `USING` hides all of the seller's products), so `FOUND` is false. The `INSERT` fails the restrictive `WITH CHECK`, and the error names the policy. `shopnest_web` can't change `sellers` (it only has `SELECT`), which is why the suspension runs as the owner, as the back office would. If an earlier check in the file fails, the script stops before reactivating the seller. On a CI server that's thrown away afterwards, that doesn't matter.

</details>

---

## Summary

- ShopNest's database is **19 tables, 5 audit partitions, 55 indexes, 21 routines, 8 triggers, 31 RLS policies and 11 roles**, built by `ops/bootstrap.sql`, `ops/roles.sql`, `ops/extensions.sql`, **38 migration files** and `ops/cdc_role.sql`, in that order.
- **`ops/migrate.sh`** applies pending migrations in `LC_ALL=C` order, each **in one transaction with its `schema_migrations` row**; files mark themselves `-- migrate:no-transaction` or `-- migrate:superuser`. No-transaction files must be safe to re-run.
- The first rebuild from Git applied 000–029 in **1.6 s**, printed **212 warnings** (`btree_gist` installed in `shop` by migration 009) and **failed in the seeds** (`checkouts` and `product_embeddings` never added to the `TRUNCATE`). Migration 026 referred to a lesson instead of containing `search_catalog`.
- **`schema_lint.sql`** turns the course's rules into queries that fail CI: **216 violations** before this lesson's fixes. One of them was real damage waiting to happen: in another seller's context, **`UPDATE 2` set ShopNest's flash sales to 90% off**, because `flash_sales` and `product_tags` never got RLS.
- **Drift** came from exercise answers that later lessons relied on (`archived_orders.seller_id` and RLS), a lab that never ran 021 (the API could read every email job, including a customer's address in `last_error`), and steps that later lessons forgot (seed `TRUNCATE`, `search_words` refresh). **Migration 030** closes them all and is safe where you already applied some by hand.
- A table-level **`REVOKE` also removes column grants**: 030's first draft broke checkout's `ON CONFLICT`, and the lint passed. The **smoke test** runs checkout, search, payment, seller isolation, jobs and reports **as each real role**, and asserts that forbidden things fail.
- The smoke test found **`calculate_cart_total` broken since Lesson 12.2** (SKUs are per seller; it also priced deleted products). **Migration 032** adds a product-id overload and a clear error for ambiguous SKUs.
- A fresh build runs **in 2.2 s with exit code 0**. A database built by hand, lesson by lesson, adopted with `ops/adopt_runner.sql` and brought to 032, matches it: **3,075 lines of schema, identical except the order of two `GRANT` lines**.
- **`schema/shopnest.sql`** (`pg_dump --schema-only --restrict-key`, monthly partitions excluded) is committed and checked in CI, so every pull request shows the schema it actually produces.

**Next:** [Lesson 17.2: Load Test and Optimize](2_load_test_and_optimize.md). ShopNest builds from Git in two seconds with 22 products. Next, 10 million rows: generate realistic data for this exact schema, find which of these 55 indexes, 31 policies and 8 triggers turn into the slow spots, and fix them.
