# Lesson 15.4: Upgrades

> **Level:** Production · **Time:** about 90 minutes · **Needs:** Lessons 1.2 (`compose.yaml`), 10.3 (planner statistics, extended statistics), 14.1 (`pg_dump`/`pg_restore`), 14.4 (logical replication, the analytics server), 14.5 (Patroni switchover), 15.2 (PgBouncer `PAUSE`), 15.3 (monitoring)

## What you'll learn

1. **Minor vs major** versions: what changes, how often, how long each major version is supported
2. A **minor upgrade** (18.6 → 18.7): new binaries, same data, 1.5 seconds down; and on ShopNest's Patroni cluster, one switchover
3. What happens when you just change the image tag from `postgres:16` to `postgres:18`, and the **collation trap** when the operating system underneath changes
4. Three ways to move a database from PostgreSQL **16 to 18**, measured on the same 828 MB database:
   - **dump and restore**, and the statistics it leaves behind
   - **`pg_upgrade`** in its four modes (`--copy`, `--clone`, `--link`, and 18's new `--swap`), the **checksums** error you'll hit first, and what PostgreSQL 18 keeps that earlier versions threw away
   - **logical replication**: the old server keeps taking writes, a 10-second cutover, and the **sequences** it forgets
5. Turning on **data checksums** after the upgrade, and the after-upgrade checklist
6. ShopNest's plan: minor upgrades every quarter, the analytics server to 18 now, the main cluster's next major version later

> 🔄 This lesson adds **`ops/upgrade/sync_sequences.sql`** (section 7.4) and **`ops/runbooks/major_upgrade.md`** (section 9.3). It changes **`compose.yaml`** (section 9.1).
>
> 🧪 The lab runs in **Podman** (rootless); every `podman` command works with `docker` too. All output is from PostgreSQL 16.16, 18.6 and 18.7 in the official images.

---

## 1. The ShopNest problem

Two upgrade requests land in the same week:

1. **PostgreSQL 18.7 is out**, with a security fix. ShopNest's three servers (Lesson 14.5) run 18.6. The security team wants it within two weeks.
2. **The analytics server** (Lesson 14.4) was set up from an old image and runs **PostgreSQL 16**. The analysts want 18's features, and 16 has under three years of support left. Its database is a copy of ShopNest's orders, subscribed from the main cluster.

The first should be routine. The second is the one people put off for years, until a version is out of support and the upgrade has become an emergency.

---

## 2. Versions

PostgreSQL's version number has two parts: **18.7** is major version **18**, minor release **7**.

| | Major (16 → 18) | Minor (18.6 → 18.7) |
|---|---|---|
| How often | Once a year (each autumn) | Every three months (February, May, August, November), sooner for urgent security fixes |
| What changes | New features, changed defaults, **on-disk format of the system catalogs** | Bug and security fixes only |
| Data directory | **Not compatible**: must be converted or reloaded | **Compatible**: same files, new binaries |
| Effort | A project: test, plan, rehearse | A restart |

Each major version gets minor releases for **five years**. PostgreSQL 16 (released 2023) is supported until November 2028; PostgreSQL 18 until November 2030. The PostgreSQL project's advice is to always run the latest minor release of your major version: minor releases rarely change behavior, and skipping them leaves known bugs (sometimes data-corrupting ones) in place.

Each minor release's notes sometimes include an extra step ("if you use X, reindex Y after upgrading"). Read the notes of **every** minor release you skip over, not just the latest.

---

## 3. Lab setup

```bash
podman network create --subnet 10.15.4.0/24 lab154net
```

Podman stores images under full names; use `docker.io/library/postgres:…` as below (or add Docker Hub to `unqualified-search-registries` in `/etc/containers/registries.conf`).

---

## 4. Minor upgrade: 18.6 → 18.7

### 4.1 On one server

A server on 18.6 with some data:

```bash
podman volume create lab154minor
podman run -d --name lab154minor --network lab154net -v lab154minor:/var/lib/postgresql \
       -e POSTGRES_PASSWORD=postgres docker.io/library/postgres:18.6
podman exec lab154minor psql -U postgres -c "CREATE TABLE t AS SELECT g AS id FROM generate_series(1, 100000) g"
```

The upgrade: stop, start the same volume with the new image:

```bash
podman stop lab154minor && podman rm lab154minor
podman run -d --name lab154minor --network lab154net -v lab154minor:/var/lib/postgresql \
       -e POSTGRES_PASSWORD=postgres docker.io/library/postgres:18
podman exec lab154minor psql -U postgres -Atc "SELECT version()" -c "SELECT count(*) FROM t"
```

```
down for 1.5 s
PostgreSQL 18.7 (Debian 18.7-1.pgdg13+5) on x86_64-pc-linux-gnu, compiled by gcc (Debian 14.2.0-19) 14.2.0, 64-bit
100000
```

**1.5 seconds**: a clean shutdown and a start. Nothing in the data directory changed. On a server with packages instead of containers, it's the same thing: install the new packages (`dnf upgrade postgresql18-server`), restart the service.

`postgres:18` always means "the latest 18.x". In `compose.yaml`, pin the exact minor version (`postgres:18.7`), so an upgrade is a commit you chose, not a side effect of `podman pull` (section 9.1).

### 4.2 On ShopNest's cluster

Lesson 14.5's rolling procedure, with the new packages installed on all three servers first (installing doesn't restart anything):

```bash
patronictl restart shopnest db2 db3        # replicas first: they come back on 18.7
patronictl switchover --candidate db2      # db1 restarts as a replica, on 18.7
patronictl list                            # all three running and streaming; then SELECT version() on each
```

One write interruption of a few seconds, for the switchover. Before each restart of a replica that serves reads, `PAUSE` its PgBouncer and `RESUME` after (Lesson 15.2, section 7.5), and silence the expected alerts in Alertmanager for the window (Lesson 15.3).

---

## 5. Changing the image tag isn't an upgrade

### 5.1 `postgres:16` → `postgres:18` on the same volume

Someone edits `compose.yaml` from `postgres:16` to `postgres:18` and runs `up -d`. The volume holds a PostgreSQL 16 data directory:

```bash
podman volume create lab154old
podman run -d --name lab154old -v lab154old:/var/lib/postgresql/data -e POSTGRES_PASSWORD=postgres \
       docker.io/library/postgres:16-trixie
podman exec lab154old psql -U postgres -c "CREATE TABLE important AS SELECT 1 AS id"
podman rm -f lab154old
podman run --name lab154old18 -v lab154old:/var/lib/postgresql/data -e POSTGRES_PASSWORD=postgres \
       docker.io/library/postgres:18
```

```
Error: in 18+, these Docker images are configured to store database data in a
       format which is compatible with "pg_ctlcluster" (specifically, using
       major-version-specific directory names).  This better reflects how
       PostgreSQL itself works, and how upgrades are to be performed.
       …
       Counter to that, there appears to be PostgreSQL data in:
         /var/lib/postgresql/data

       This is usually the result of upgrading the Docker image without
       upgrading the underlying database using "pg_upgrade" …
```

The 18 image keeps its data in `/var/lib/postgresql/18/docker` (mount the volume at `/var/lib/postgresql`), so 16's and 18's directories can sit side by side for `pg_upgrade`. Forcing the old path with `-e PGDATA=/var/lib/postgresql/data` gets PostgreSQL's own refusal:

```
FATAL:  database files are incompatible with server
DETAIL:  The data directory was initialized by PostgreSQL version 16, which is not compatible with this version 18.7 (Debian 18.7-1.pgdg13+5).
```

Mounting the old volume at the 18 image's own path (`/var/lib/postgresql`) gets the same error from the image. Nothing was damaged: PostgreSQL never starts on a data directory from another major version. Change the tag back and the old server runs again.

### 5.2 Same PostgreSQL, different operating system: collations

Text indexes are sorted with the **collation** of the database, and with the default `libc` provider, that sorting comes from the operating system's C library. Upgrade the OS (or move to an image built on a newer Debian) and the rules can change under the index.

The `postgres:16` image exists on Debian 12 (`16-bookworm`, glibc 2.36) and Debian 13 (`16-trixie`, glibc 2.41). A database created on the first:

```bash
podman run -d --name lab154c -v lab154coll:/var/lib/postgresql/data -e POSTGRES_PASSWORD=postgres \
       docker.io/library/postgres:16-bookworm
```

```sql
CREATE DATABASE shop_coll;
\c shop_coll
CREATE TABLE customers (id int GENERATED ALWAYS AS IDENTITY PRIMARY KEY, last_name text NOT NULL);
INSERT INTO customers (last_name)
SELECT (ARRAY['Rahman','rahman','Ahmed','ahmed','Öztürk','O''Brien','o-brien','Chowdhury','chowdhury',
              'Khan','khan','-dash','_under','a b','ab'])[1 + g % 15] || g % 1000
FROM generate_series(1, 200000) g;
CREATE INDEX customers_last_name_idx ON customers (last_name);
SELECT datname, datcollate, datcollversion FROM pg_database WHERE datname = 'shop_coll';
```

```
 datname  | datcollate | datcollversion
----------+------------+----------------
 shop_coll| en_US.utf8 | 2.36
```

Same PostgreSQL 16, same volume, the trixie image:

```bash
podman rm -f lab154c
podman run -d --name lab154c -v lab154coll:/var/lib/postgresql/data -e POSTGRES_PASSWORD=postgres \
       docker.io/library/postgres:16-trixie
podman exec lab154c psql -U postgres -d shop_coll -c "SELECT count(*) FROM customers"
```

```
WARNING:  database "shop_coll" has a collation version mismatch
DETAIL:  The database was created using collation version 2.36, but the operating system provides version 2.41.
HINT:  Rebuild all objects in this database that use the default collation and run ALTER DATABASE shop_coll REFRESH COLLATION VERSION, or build PostgreSQL with the right library version.
```

PostgreSQL recorded the C library's version when it created the database, and warns on every connection that it changed. Is the index actually wrong? `amcheck` verifies that an index is in the order its collation says:

```sql
CREATE EXTENSION amcheck;
SELECT bt_index_check('customers_last_name_idx', true);
```

```
 bt_index_check
----------------

(1 row)
```

No error: between glibc 2.36 and 2.41, these strings didn't change order. That's not always so. **glibc 2.28** (Debian 10 → 11, RHEL 7 → 8, Ubuntu 18.04 → 20.04) changed the sorting of many strings with spaces and punctuation, and indexes built before it returned wrong results afterwards: rows missing from `WHERE last_name = …`, duplicate values in `UNIQUE` indexes. You can't know in advance which OS update is harmless, so treat the warning as an instruction:

```sql
REINDEX DATABASE shop_coll;                         -- rebuild every index in the new order (locks; plan a window)
ALTER DATABASE shop_coll REFRESH COLLATION VERSION; -- record the new version: the warning stops
```

```
REINDEX
NOTICE:  changing version from 2.36 to 2.41
ALTER DATABASE
```

Two ways to never have this problem again:

- **PostgreSQL 17+'s built-in provider**: `initdb --locale-provider=builtin --builtin-locale=C.UTF-8` (or `CREATE DATABASE … LOCALE_PROVIDER builtin BUILTIN_LOCALE 'C.UTF-8'`). Its rules are part of PostgreSQL itself and only change with a major version, which already needs a migration. The sort order is by code point (not dictionary order); use an ICU collation on the columns where users see sorted text.
- **ICU collations**, which have their own versions, recorded per collation. Still a dependency, but one you upgrade on purpose.

This matters for upgrades because a major upgrade is often done **together with** an OS upgrade (a new image, a new server). `pg_upgrade` keeps the old recorded versions, and the first connection to the upgraded server shows the warning if the C library changed.

---

## 6. The analytics server: a PostgreSQL 16 database

```bash
podman volume create lab154pg16
podman run -d --name lab154pg16 --network lab154net --ip 10.15.4.16 --cpus 4 --memory 4g \
       -v lab154pg16:/var/lib/postgresql/data -e POSTGRES_PASSWORD=postgres docker.io/library/postgres:16-trixie
```

```sql
-- lab154/analytics16.sql: the analytics server's database, on PostgreSQL 16 (lab-only passwords)
CREATE ROLE analyst LOGIN PASSWORD 'analyst_pw';
CREATE DATABASE shopnest_analytics;
\c shopnest_analytics
CREATE EXTENSION pg_trgm;
CREATE SCHEMA shop;
CREATE TABLE shop.products (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, name text NOT NULL, category text NOT NULL, price numeric(10,2) NOT NULL);
CREATE TABLE shop.orders (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, customer_id bigint NOT NULL, status text NOT NULL,
                          total numeric(10,2) NOT NULL, created_at timestamptz NOT NULL);
CREATE TABLE shop.order_items (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, order_id bigint NOT NULL REFERENCES shop.orders,
                               product_id bigint NOT NULL REFERENCES shop.products, qty int NOT NULL, price numeric(10,2) NOT NULL);
INSERT INTO shop.products (name, category, price)
SELECT 'Product ' || g || ' ' || md5(g::text), (ARRAY['books','toys','kitchen','garden'])[1 + g % 4], 5 + g % 200 FROM generate_series(1, 20000) g;
INSERT INTO shop.orders (customer_id, status, total, created_at)
SELECT 1 + g % 100000, (ARRAY['pending','paid','shipped','delivered'])[1 + g % 4], 10 + g % 300, now() - (g % 1000) * interval '1 day'
FROM generate_series(1, 2000000) g;
INSERT INTO shop.order_items (order_id, product_id, qty, price)
SELECT 1 + g % 2000000, 1 + g % 20000, 1 + g % 3, 5 + g % 200 FROM generate_series(1, 6000000) g;
CREATE INDEX ON shop.orders (customer_id);
CREATE INDEX ON shop.orders (created_at);
CREATE INDEX ON shop.order_items (order_id);
CREATE INDEX products_name_trgm ON shop.products USING gin (name gin_trgm_ops);
CREATE STATISTICS orders_status_created ON status, created_at FROM shop.orders;     -- extended statistics (Lesson 10.3)
CREATE FUNCTION shop.order_total(p_order bigint) RETURNS numeric LANGUAGE sql STABLE
  RETURN (SELECT sum(qty * price) FROM shop.order_items WHERE order_id = p_order);
ANALYZE;
GRANT USAGE ON SCHEMA shop TO analyst;
GRANT SELECT ON ALL TABLES IN SCHEMA shop TO analyst;
```

```bash
podman exec -i lab154pg16 psql -U postgres -q -v ON_ERROR_STOP=1 < analytics16.sql
podman exec lab154pg16 psql -U postgres -d shopnest_analytics -Atc "SELECT pg_size_pretty(pg_database_size(current_database()))" \
  -c "SELECT extversion FROM pg_extension WHERE extname = 'pg_trgm'" -c "SHOW data_checksums"
```

```
828 MB
1.6
off
```

The extension, the extended statistics, the SQL-standard function body and the missing checksums each affect at least one of the methods below.

---

## 7. Three ways from 16 to 18

### 7.1 Dump and restore

A new PostgreSQL 18 server, and Lesson 14.1's tools, run **from the new version** (a newer `pg_dump` reads older servers; an older one refuses newer servers):

```bash
podman volume create lab154pg18
podman run -d --name lab154pg18 --network lab154net --ip 10.15.4.18 --cpus 4 --memory 4g \
       -v lab154pg18:/var/lib/postgresql -e POSTGRES_PASSWORD=postgres docker.io/library/postgres:18
podman exec -e PGPASSWORD=postgres lab154pg18 bash -c '
  pg_dumpall -h 10.15.4.16 -U postgres --roles-only > /tmp/roles.sql
  psql -q -U postgres -f /tmp/roles.sql 2>&1 | grep -v "already exists"
  pg_dump -h 10.15.4.16 -U postgres -Fd -j 4 -f /tmp/dump shopnest_analytics
  createdb -U postgres shopnest_analytics
  pg_restore -U postgres -j 4 -d shopnest_analytics /tmp/dump'
```

```
dump: 6 s, restore: 18 s, total: 24 s
```

24 seconds for 828 MB, and **writes must stop for all of it**: anything written to 16 after the dump started isn't in the copy. Dump and restore time grows with the data: at 500 GB, that's hours (Lesson 14.1 measured parallel dumps).

Then look at the new database's planner statistics:

```sql
SELECT count(*) AS columns_with_stats FROM pg_stats WHERE schemaname = 'shop';
```

```
 columns_with_stats
--------------------
                  0
```

**None.** Until autovacuum's analyze reaches each table, the planner guesses, and the first reports on the new server can choose terrible plans. PostgreSQL 18's `pg_dump` can also dump statistics: `--statistics`:

```bash
pg_dump -h 10.15.4.16 -U postgres -Fd -j 4 --statistics -f /tmp/dump2 shopnest_analytics
```

```
 columns_with_stats
--------------------
                 14
```

All 14 columns, plus row counts (`reltuples`). Extended statistics (`CREATE STATISTICS`) still come over empty: run `ANALYZE` after any restore anyway, but with `--statistics` the server isn't flying blind while it runs.

**Dump and restore is the right choice** when the database is small enough for the downtime, when you're also changing a lot (another OS, encoding, collation provider, moving to a managed service), or to clean up bloat as a side effect: everything is rewritten.

### 7.2 `pg_upgrade`

`pg_upgrade` doesn't copy rows through SQL. It creates the new version's **system catalogs** (from a schema-only dump of the old ones) and then moves the **data files** over unchanged: the table and index file format hasn't changed in many major versions. It needs both versions' binaries on one machine:

```dockerfile
# lab154/Containerfile: PostgreSQL 18 plus the PostgreSQL 16 binaries, for pg_upgrade
FROM docker.io/library/postgres:18
RUN apt-get update \
 && apt-get install -y --no-install-recommends postgresql-16 \
 && rm -rf /var/lib/apt/lists/*
```

```bash
podman build -t lab154-upgrade .
podman stop lab154pg16            # pg_upgrade needs the old server cleanly shut down
```

Both data directories in one container: the old volume, and a new, empty one:

```bash
podman volume create lab154up18
podman run --rm -it --user postgres \
  -v lab154pg16:/var/lib/postgresql/16/data -v lab154up18:/var/lib/postgresql/18/data \
  --entrypoint bash localhost/lab154-upgrade
```

Inside, first create the new cluster, and **check** before changing anything:

```bash
cd /tmp      # pg_upgrade writes logs to the current directory
/usr/lib/postgresql/18/bin/initdb -D /var/lib/postgresql/18/data -U postgres
/usr/lib/postgresql/18/bin/pg_upgrade --check \
  --old-bindir /usr/lib/postgresql/16/bin --new-bindir /usr/lib/postgresql/18/bin \
  --old-datadir /var/lib/postgresql/16/data --new-datadir /var/lib/postgresql/18/data
```

```
Performing Consistency Checks
-----------------------------
Checking cluster versions                                     ok

old cluster does not use data checksums but the new one does
Failure, exiting
```

The first trap of upgrading to 18: **`initdb` turns data checksums on by default since PostgreSQL 18**, and 16's didn't. Both clusters must match. Create the new one without checksums (and turn them on after the upgrade, section 8.2):

```bash
rm -rf /var/lib/postgresql/18/data/*
/usr/lib/postgresql/18/bin/initdb -D /var/lib/postgresql/18/data -U postgres --no-data-checksums
/usr/lib/postgresql/18/bin/pg_upgrade --check \
  --old-bindir /usr/lib/postgresql/16/bin --new-bindir /usr/lib/postgresql/18/bin \
  --old-datadir /var/lib/postgresql/16/data --new-datadir /var/lib/postgresql/18/data -j 4
```

```
…
Checking for prepared transactions                            ok
Checking for new cluster tablespace directories               ok

*Clusters are compatible*
```

Match the other `initdb` options too: encoding, locale, and the same `-U` superuser name. `--check` reports any difference. Run it days before the upgrade, not during the window. Then the upgrade itself (without `--check`):

```bash
/usr/lib/postgresql/18/bin/pg_upgrade --copy -j 4 \
  --old-bindir /usr/lib/postgresql/16/bin --new-bindir /usr/lib/postgresql/18/bin \
  --old-datadir /var/lib/postgresql/16/data --new-datadir /var/lib/postgresql/18/data
```

```
…
Copying user relation files                                   ok
Sync data directory to disk                                   ok
Creating script to delete old cluster                         ok
Checking for extension updates                                ok

Upgrade Complete
----------------
Some statistics are not transferred by pg_upgrade.
Once you start the new server, consider running these two commands:
    /usr/lib/postgresql/18/bin/vacuumdb --all --analyze-in-stages --missing-stats-only
    /usr/lib/postgresql/18/bin/vacuumdb --all --analyze-only
Running this script will delete the old cluster's data files:
    ./delete_old_cluster.sh
```

### 7.3 The four transfer modes

How the data files get from the old directory to the new one is the main choice. Each was timed on a fresh copy of the same 16 cluster, on a btrfs disk:

| Mode | What it does | Time here | Grows with | Old cluster afterwards |
|---|---|---|---|---|
| `--copy` (default) | Copies every file | 8.2 s, 10.7 s | **Data size** (bytes) | Untouched: you can go back |
| `--clone` | Copy-on-write clones (btrfs, XFS with reflink, APFS) | 5.7 s | Number of files | Untouched: you can go back |
| `--link` | Hard links: both directories share the files | 2.0 s, 9.7 s, 13.0 s | Number of files | **Unusable once the new server starts** |
| `--swap` (new in 18) | Moves the old cluster's data directories into the new cluster, then swaps in the new catalog files | 2.3 s, 4.8 s | Number of files | **Gone** (it was moved) |

On 828 MB, everything takes seconds, and the fixed steps (dumping and restoring the catalogs, syncing to disk) and disk noise dominate: `--link` varied from 2 to 13 seconds between identical runs. What matters is the "grows with" column. At 500 GB, `--copy` needs the time to write 500 GB (and the disk space for a second copy); the others still take seconds to minutes, depending only on how many tables and indexes there are.

The price of `--link` and `--swap` is the way back. With `--copy` or `--clone`, if something goes wrong on 18, you stop it and start 16 again on its untouched directory. With `--link`, as soon as 18 has started and written to a shared file, the old cluster is damaged; with `--swap`, the old directory is gone. For those two, **take a backup first** (Lesson 14.2: a pgBackRest backup of the old cluster, tested), and that backup is your way back.

### 7.4 What came across, and what didn't

Starting PostgreSQL 18 on the upgraded directory:

```bash
podman run -d --name lab154new --network lab154net -v lab154up18:/var/lib/postgresql/18/data \
       -e PGDATA=/var/lib/postgresql/18/data docker.io/library/postgres:18
```

```sql
SELECT count(*) AS column_stats FROM pg_stats WHERE schemaname = 'shop';
SELECT s.stxname, d.stxdndistinct IS NOT NULL AS has_data
FROM   pg_statistic_ext s LEFT JOIN pg_statistic_ext_data d ON d.stxoid = s.oid;
SELECT e.extname, e.extversion, a.default_version
FROM   pg_extension e JOIN pg_available_extensions a ON a.name = e.extname;
```

```
 column_stats
--------------
           14

        stxname        | has_data
-----------------------+----------
 orders_status_created | f

 extname | extversion | default_version
---------+------------+-----------------
 pg_trgm | 1.6        | 1.6
 plpgsql | 1.0        | 1.0
```

- **Planner statistics came across.** New in PostgreSQL 18: before 18, `pg_upgrade` left every table without statistics, and the first hour on the new version ran on guesses unless you ran `ANALYZE` on everything first. That analyze was often the longest part of the downtime.
- **Extended statistics did not** (the object exists, its data doesn't), hence the hint to run `vacuumdb --missing-stats-only`, which analyzes only what's missing:

```bash
vacuumdb -U postgres --all --analyze-in-stages --missing-stats-only
vacuumdb -U postgres --all --analyze-only
```

```
missing-stats-only: 0 s
full analyze: 2 s
orders_status_created|t
```

  Run the first one before letting traffic in (it's quick); the full analyze can run afterwards.
- **Extensions** keep their installed version. `pg_upgrade` checks whether a newer one is available and, if so, writes `update_extensions.sql` to run with `psql` after the upgrade. Here `pg_trgm` 1.6 is current in 18, so there was nothing to do. Extensions that aren't shipped with PostgreSQL (PostGIS, TimescaleDB, `pgvector`) must be installed for the **new** version **before** `pg_upgrade`, or `--check` fails.
- **`pg_stat_statements`** and the other cumulative statistics start from zero, and so does Lesson 15.3's dashboard history for the old server.
- **`delete_old_cluster.sh`** removes the old data directory. Run it once you're sure you won't go back.

### 7.5 Logical replication: upgrade while the old server works

Lesson 14.4 replicated ShopNest's tables to the analytics server. The same mechanism can move a database to a new major version **while the old one keeps taking writes**: subscribe a new 18 server to the 16 one, let it catch up, and switch over.

The old server needs `wal_level = logical` (a restart, done in advance) and a publication:

```sql
-- on 16
ALTER SYSTEM SET wal_level = logical;              -- then restart
CREATE PUBLICATION upgrade_pub FOR ALL TABLES;
```

While a writer keeps inserting an order (and an item) every 0.1 s on 16, create the schema on 18 and subscribe:

```bash
podman exec -e PGPASSWORD=postgres lab154pg18 bash -c '
  createdb -U postgres shopnest_analytics
  pg_dump -h 10.15.4.16 -U postgres --schema-only shopnest_analytics | psql -q -U postgres -d shopnest_analytics'
```

```
WARNING:  "wal_level" is insufficient to publish logical changes
```

The schema dump includes the **publication** `upgrade_pub`, so it was recreated on 18 too: harmless, but drop it after the cutover.

```sql
-- on 18
CREATE SUBSCRIPTION upgrade_sub
  CONNECTION 'host=10.15.4.16 dbname=shopnest_analytics user=postgres password=postgres'
  PUBLICATION upgrade_pub;
```

```
NOTICE:  created replication slot "upgrade_sub" on publisher
CREATE SUBSCRIPTION
```

The initial copy of all three tables took **about 42 seconds**, while 16 kept taking orders. Then the subscription streams changes:

```
16: 2000314 | 18: 2000315
16: 2000330 | 18: 2000331
```

(The highest order ID on each side, read one after the other: 18 is caught up.)

**The cutover.** Stop the writes (in production: `PAUSE` PgBouncer, Lesson 15.2), wait for 18 to have everything, then point the application at 18:

```
--- cutover starts 03:12:45.2
16: 2000339 | 18: 2000339
```

And the first new order on 18:

```sql
INSERT INTO shop.orders (customer_id, status, total, created_at) VALUES (7, 'paid', 25, now()) RETURNING id;
```

```
ERROR:  duplicate key value violates unique constraint "orders_pkey"
DETAIL:  Key (id)=(1) already exists.
```

**Logical replication copies rows, not sequences.** On 18, every identity sequence is still at its start, so the first new order got ID 1, which already exists. A version of this mistake that doesn't fail is worse: a table whose sequence happens to be ahead of the existing IDs for a while, then collides days later.

Copy each sequence's position from the old server as part of the cutover:

```sql
-- ops/upgrade/sync_sequences.sql (Lesson 15.4)
-- Run on the OLD server after writes have stopped; it prints setval() calls to run on the NEW one:
--   psql -h old … -Atf ops/upgrade/sync_sequences.sql > /tmp/sequences.sql
--   psql -h new … -f /tmp/sequences.sql
SELECT format('SELECT setval(%L, %s, true);',
              quote_ident(schemaname) || '.' || quote_ident(sequencename), last_value)
FROM   pg_sequences
WHERE  last_value IS NOT NULL;
```

```
SELECT setval('shop.products_id_seq', 20000, true);
SELECT setval('shop.orders_id_seq', 2000339, true);
SELECT setval('shop.order_items_id_seq', 6000339, true);
```

Then, on 18:

```sql
DROP SUBSCRIPTION upgrade_sub;          -- also drops the slot on 16
DROP PUBLICATION upgrade_pub;           -- the copy from the schema dump
INSERT INTO shop.orders (customer_id, status, total, created_at) VALUES (7, 'paid', 25, now()) RETURNING id;
```

```
NOTICE:  dropped replication slot "upgrade_sub" on publisher
DROP SUBSCRIPTION
DROP PUBLICATION
   id
---------
 2000340
```

```
first write on 18 at 03:12:55.9
```

**10.7 seconds** from stopping writes to the first write on 18, typed by hand. A script makes it a few seconds, and that doesn't grow with the database's size. The bulk of the work (the initial copy) happened while 16 was in use.

What else logical replication doesn't carry (Lesson 14.4): **DDL** (freeze schema changes from the schema dump until the cutover), **large objects**, and tables without a primary key or replica identity (they can't replicate `UPDATE`/`DELETE`). And the way back is cheap: before the cutover, set up a subscription in the other direction (18 → 16), so 16 keeps receiving writes made on 18 for as long as you might want to return.

### 7.6 Which one

| | Dump/restore | `pg_upgrade --link`/`--swap` | Logical replication |
|---|---|---|---|
| Downtime (828 MB here) | 24 s, **grows with size** | Seconds, **grows with number of files** | ~10 s cutover, **doesn't grow** |
| Extra disk during | A dump + a new copy | None | A full second server |
| Extra hardware | A second server (or the same, later) | None | A second server |
| Way back | Old server untouched | A backup (Lesson 14.2) | The old server, kept in sync in reverse |
| Statistics | Only with `--statistics` (18's `pg_dump`) | Kept (since 18), except extended | None: run `ANALYZE` before cutover |
| Also cleans up bloat, changes collation/encoding | Yes | No | Yes |
| Traps | Downtime | Checksums mismatch; extensions; no going back | Sequences, DDL, large objects |

**ShopNest's analytics server (828 MB in the lab, 60 GB in production): `pg_upgrade --link`** on a Sunday morning, after a tested backup. It's a replica of other data anyway (Lesson 14.4): if everything fails, it can be rebuilt from the main cluster.

**ShopNest's main cluster, at its next major version: logical replication** to a new Patroni cluster built on the new version, with a rehearsed cutover script. Customers see a few seconds of `PAUSE`, and the old cluster stays as the way back for a day.

For a **Patroni** cluster, `pg_upgrade` is also possible but more involved: the replicas can't be upgraded with `pg_upgrade` separately, so they're either rebuilt from the upgraded primary or synced with the `rsync --hard-links` procedure from the `pg_upgrade` documentation, and Patroni's configuration must be updated for the new version. PostgreSQL 17+'s `pg_createsubscriber` can turn a physical standby into a logical subscriber, which avoids the initial copy of the logical method.

---

## 8. After the upgrade

### 8.1 The checklist

1. **Statistics**: `vacuumdb --all --analyze-in-stages --missing-stats-only` before traffic, a full `--analyze-only` after (with dump/restore without `--statistics`, or logical replication: a full analyze before traffic).
2. **Extensions**: run `update_extensions.sql` if `pg_upgrade` wrote one; `\dx` on every database.
3. **Collation warnings** in the log on first connections (section 5.2): `REINDEX` and `REFRESH COLLATION VERSION`.
4. **Configuration**: compare `pg_settings` with the old server (Lesson 15.1's "differs from default" query, exercise 4). New defaults in 18: `io_method`, `effective_io_concurrency = 16`, checksums at `initdb`; MD5 passwords are deprecated (Lesson 13.3).
5. **Monitoring**: exporters may need new collectors for new views (Lesson 15.3 needed `stat_checkpointer` for 17+); reset dashboards' baselines; check `PostgresExporterErrors`.
6. **`pg_stat_statements_reset()`** and compare query times with the old server's numbers from before (Lesson 15.3, exercise 5).
7. **Delete the old cluster** (`delete_old_cluster.sh`) after the agreed waiting period.

### 8.2 Turning on data checksums afterwards

The upgraded cluster has no checksums, because 16's had none. **Data checksums** let PostgreSQL detect a page that was corrupted on disk (by storage, firmware or kernel bugs) instead of reading wrong data silently. `pg_checksums` turns them on, with the server **stopped**:

```bash
podman stop lab154new
podman run --rm --user postgres -v lab154up18:/var/lib/postgresql/18/data --entrypoint pg_checksums \
       docker.io/library/postgres:18 --enable -D /var/lib/postgresql/18/data
podman start lab154new
podman exec lab154new psql -U postgres -Atc "SHOW data_checksums"
```

```
Files written:  1052
Blocks written: 108938
pg_checksums: syncing data directory
pg_checksums: updating control file
Checksums enabled in cluster
took 8170 ms
on
```

8 seconds for 850 MB: it rewrites **every block**, so about 100 MB/s here, and at 60 GB about 10 minutes of downtime; at 500 GB, more than an hour. Options: do it in the same window as the upgrade; or on a Patroni cluster, one replica at a time (stop, `pg_checksums --enable`, start, let it catch up), then switch over and do the old primary.

---

## 9. Apply it to ShopNest

### 9.1 The dev `compose.yaml`: pin the version

```yaml
services:
  db:
    image: docker.io/library/postgres:18.7     # was postgres:18: upgrade by changing this line, on purpose
    # …everything from Lessons 13.3 and 15.1 stays…
```

A minor upgrade in development is a one-line change and `podman compose up -d` (or `docker compose up -d`). A major one is never a one-line change (section 5.1).

### 9.2 The minor-upgrade routine

Every quarter, when the release is announced:

1. Read the release notes of every minor release since the current one, looking for "post-upgrade steps".
2. Update the dev `compose.yaml` and the staging cluster; run the test suite.
3. Production, rolling (section 4.2): replicas, switchover, old primary. PgBouncer `PAUSE` around each restart of a read replica; Alertmanager silence for the window.
4. Check: `SELECT version()` on all three; Patroni `list`; no new errors in the log; Lesson 15.3's dashboard back to normal.

### 9.3 `ops/runbooks/major_upgrade.md`

```markdown
# Runbook: major upgrade of the analytics server, 16 → 18, with pg_upgrade --link (Lesson 15.4)

## Days before
- [ ] Rehearse on a copy restored from the latest backup (Lesson 14.2), timing every step below.
- [ ] Install PostgreSQL 18 packages + the same extensions for 18. Do not start an 18 server.
- [ ] initdb the new cluster with the old one's settings: --no-data-checksums, same encoding/locale, -U postgres.
- [ ] pg_upgrade --check: "Clusters are compatible".
- [ ] Copy postgresql.conf / pg_hba.conf settings over (diff the two; don't copy the files blindly).
- [ ] Tell the analysts; schedule an Alertmanager silence.

## In the window
- [ ] Disable analytics_sub on this server (Lesson 14.4): ALTER SUBSCRIPTION analytics_sub DISABLE.
- [ ] Full pgBackRest backup of the 16 cluster; confirm it finished. This is the way back.
- [ ] Stop PostgreSQL 16.
- [ ] pg_upgrade --link -j 4 …; keep the output.
- [ ] Start 18. vacuumdb --all --analyze-in-stages --missing-stats-only.
- [ ] psql -f update_extensions.sql (if written). \dx in each database.
- [ ] Check the log for collation warnings (section 5.2).
- [ ] ALTER SUBSCRIPTION analytics_sub ENABLE; confirm it catches up (pg_stat_subscription).
- [ ] Analysts' smoke test: the top 5 reports from pg_stat_statements.

## After
- [ ] vacuumdb --all --analyze-only.
- [ ] Checksums: pg_checksums --enable in a second short window (~10 min at 60 GB).
- [ ] Monitoring: exporter collectors, dashboards, alerts all green.
- [ ] After 7 days without problems: delete_old_cluster.sh.
```

### 9.4 Clean up the lab

```bash
podman rm -f lab154pg16 lab154pg18 lab154new lab154minor lab154c
podman volume rm lab154pg16 lab154pg18 lab154up18 lab154minor lab154coll lab154old
podman network rm lab154net
```

The PostgreSQL images in the lab create anonymous volumes for their data; `podman volume prune` removes those once no container uses them, along with **every other unused volume**, so list them first (`podman volume ls`).

---

## 10. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Staying on an old minor release | Known bugs and security holes in production | Minor upgrades every quarter; rolling restarts |
| Reading only the latest minor release notes | A skipped "reindex X after upgrading" step | Read every release in between |
| `image: postgres:18` (unpinned) | Minor upgrades happen when someone pulls, untested | Pin `postgres:18.7` |
| Changing `postgres:16` to `postgres:18` and expecting an upgrade | The 18 image refuses to start | `pg_upgrade`, dump/restore or logical replication |
| OS or image upgrade with libc collations | `collation version mismatch`; at worst wrong query results from indexes | `REINDEX` + `REFRESH COLLATION VERSION`; the built-in or ICU provider |
| `initdb` for 18 with defaults, from a 16 cluster without checksums | `old cluster does not use data checksums but the new one does` | `--no-data-checksums`, then `pg_checksums --enable` |
| Skipping `pg_upgrade --check` until the window | Surprises during the downtime | Run it days before |
| Extensions not installed for the new version | `--check` fails, or functions missing | Install them for the new version first |
| `--link` or `--swap` without a backup | No way back | A tested backup (Lesson 14.2), or `--copy`/`--clone` |
| Old `pg_dump` against a new server | It refuses (newer server) | Always dump with the **newer** version's tools |
| Restoring without statistics | Bad plans until autovacuum analyzes everything | `pg_dump --statistics` (18), or `ANALYZE` before traffic |
| Not running `--missing-stats-only` after `pg_upgrade` | Extended statistics empty | `vacuumdb --analyze-in-stages --missing-stats-only` |
| Forgetting sequences in a logical-replication upgrade | `duplicate key` on the first insert, or later | `ops/upgrade/sync_sequences.sql` at cutover |
| Schema changes during a logical-replication upgrade | Replication stops on a missing column | Freeze DDL until the cutover |
| Leaving the old publication/subscription/slot around | WAL kept on the old server forever (Lesson 14.3) | Drop the subscription (it drops the slot) and the copied publication |

---

## 11. Exercises

**Q1.** It's March, and ShopNest's servers run 18.4. 18.5, 18.6 and 18.7 are out. What do you read, and in which order do you apply them? Is it 18.4 → 18.5 → 18.6 → 18.7, or straight to 18.7? Explain.

**Q2.** Redo section 7.2's upgrade with `--clone` on your machine. Does it work? If not, what does the error say, and what does that tell you about your filesystem? (Hint: `df -T`.)

**Q3.** Plan a logical-replication upgrade where writes keep going on 16 for one day after the cutover's rehearsal, and the team wants to be able to go back to 16 for 24 hours after the real cutover without losing anything written to 18. Write the subscription and publication statements on both servers, in order.

**Q4.** After a `pg_upgrade` from 17 to 18 on a 400 GB database, the first hour's reports are fine, but one dashboard query that uses a multi-column condition (`WHERE status = 'paid' AND created_at > …`) is 50× slower than on 17. What's the likely cause, and what's the fix? Why didn't it happen to the other queries?

**Q5.** Write a query for the **new** server, after a logical-replication cutover, that compares every sequence's value with the highest value in the column it feeds, and lists sequences that are behind. (Hint: `pg_get_serial_sequence`, or `pg_depend` for identity columns.)

**Q6.** The collation warning appears after ShopNest's analytics server moves from a Debian 12-based image to a Debian 13-based one. The database has 60 GB and 40 indexes on text columns. `REINDEX DATABASE` takes an hour with locks. How do you do it without blocking the analysts for an hour?

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** Straight to 18.7: minor releases are cumulative, and any 18.x runs on any other 18.x's data directory (section 4.1 went 18.6 → 18.7 directly, and could go back). But **read the release notes of 18.5, 18.6 and 18.7**, each one's "Migration" section: a post-upgrade step (for example "reindex GIN indexes on …" or "if you use X, run Y") in 18.5 still applies when you jump to 18.7. Apply the steps after installing 18.7, in release order.

**A2.** On btrfs (as in the lab) or XFS created with `reflink=1`, `--clone` works and leaves the old cluster untouched (section 7.3). On ext4, it fails during `--check` with an error that file cloning isn't supported between the two directories. Cloning needs a copy-on-write filesystem, and both directories must be on the **same** filesystem. Use `--copy` (slow, safe) or `--link` (fast, with a backup) there.

**A3.**

```sql
-- 1. On 16 (wal_level = logical already):
CREATE PUBLICATION upgrade_pub FOR ALL TABLES;
-- 2. On 18, after the schema-only restore:
DROP PUBLICATION IF EXISTS upgrade_pub;                           -- the copy from the schema dump
CREATE SUBSCRIPTION upgrade_sub CONNECTION 'host=analytics-16 …' PUBLICATION upgrade_pub;
-- … initial copy and catch-up; rehearse. At the real cutover, after writes stop on 16:
-- 3. On 18: sync sequences (ops/upgrade/sync_sequences.sql), then
DROP SUBSCRIPTION upgrade_sub;                                    -- also drops the slot on 16
CREATE PUBLICATION rollback_pub FOR ALL TABLES;                   -- needs wal_level = logical on 18 too
-- 4. On 16:
CREATE SUBSCRIPTION rollback_sub CONNECTION 'host=analytics-18 …' PUBLICATION rollback_pub
  WITH (copy_data = false);                                       -- 16 already has everything up to the cutover
-- 5. Point the application at 18.
```

For 24 hours, every write on 18 flows back to 16. To go back: stop writes, sync sequences from 18 to 16, point the app at 16. After 24 hours: `DROP SUBSCRIPTION rollback_sub` on 16, `DROP PUBLICATION rollback_pub` on 18. `copy_data = false` is essential: with the default, 16 would try to copy every row again and fail on duplicate keys.

**A4.** `pg_upgrade` to 18 keeps **column statistics**, so most queries plan as before, but **extended statistics** (`CREATE STATISTICS … ON status, created_at`) come over **empty** (section 7.4). A query whose estimate relied on the dependency between two columns (Lesson 10.3) now multiplies their selectivities as if they were independent, underestimates the rows, and picks a nested loop over a hash join or similar. Fix: `vacuumdb --all --analyze-in-stages --missing-stats-only` (it targets exactly the missing ones), or `ANALYZE shop.orders`. It hit only this query because only it had a condition covered by an extended statistics object.

**A5.**

```sql
SELECT seq.relname AS sequence_name,
       pg_sequence_last_value(seq.oid) AS sequence_value,
       tbl.relname AS table_name, att.attname AS column_name,
       format('SELECT max(%I) FROM %I.%I', att.attname, ns.nspname, tbl.relname) AS check_query
FROM   pg_class seq
JOIN   pg_depend d    ON d.objid = seq.oid AND d.classid = 'pg_class'::regclass AND d.deptype IN ('a', 'i')
JOIN   pg_class tbl   ON tbl.oid = d.refobjid
JOIN   pg_namespace ns ON ns.oid = tbl.relnamespace
JOIN   pg_attribute att ON att.attrelid = tbl.oid AND att.attnum = d.refobjsubid
WHERE  seq.relkind = 'S';
```

On a test database with an identity column whose table has a row with `id = 100` and a `serial` column with a row `50`, both inserted without using the sequence:

```
 sequence_name | sequence_value | table_name | column_name |         check_query
---------------+----------------+------------+-------------+------------------------------
 a_id_seq      |                | a          | id          | SELECT max(id) FROM public.a
 b_id_seq      |                | b          | id          | SELECT max(id) FROM public.b
```

Both sequences were never used (`NULL`), while their columns hold 100 and 50: the next insert into either would collide. That lists each sequence with the column it feeds (`deptype` `'a'` for `serial`, `'i'` for identity columns) and a query to run for the column's maximum. To compare in one step, wrap it in a `DO` block or `\gexec` the check queries; any sequence whose value is `NULL` or below the column's maximum must be `setval`ed before the first insert.

**A6.** Rebuild each index without blocking reads and writes: `REINDEX INDEX CONCURRENTLY` (or `REINDEX TABLE CONCURRENTLY` per table), one at a time, outside peak hours (Lesson 12.4: concurrent builds take longer and use more I/O, but only lock briefly). Only the indexes on **text columns with the default collation** need it: find them through `pg_index.indcollation` against the database's default collation; indexes on integers, timestamps or `"C"`-collated columns don't depend on glibc. Then `ALTER DATABASE … REFRESH COLLATION VERSION`. Until the reindex is done, check the most important unique indexes with `amcheck` (`bt_index_check(…, true)`) to know whether any actually disagree with the new order.

</details>

---

## Summary

- **Minor releases** (every three months) change no data format: swap binaries, restart. **1.5 seconds** on one server; on Patroni, a rolling restart and one switchover. Pin the exact version in `compose.yaml`.
- **Major versions** (yearly, 5 years of support) need a migration. Changing the image tag isn't one: the 18 image refused the 16 volume, and PostgreSQL refuses foreign data directories.
- An OS change under the same PostgreSQL raised a **collation version mismatch** warning. `amcheck` found no damage this time; glibc 2.28 did corrupt indexes. Fix with `REINDEX` + `REFRESH COLLATION VERSION`, or avoid it with PostgreSQL 17's **built-in** provider.
- **Dump/restore**: 24 s for 828 MB, all of it downtime, growing with size; restored with **no statistics** unless `pg_dump --statistics` (18).
- **`pg_upgrade`**: first error `old cluster does not use data checksums but the new one does` (18's `initdb` default). `--copy` grows with data size and keeps the old cluster; `--clone`, `--link` and 18's new **`--swap`** take seconds regardless of size, and `--link`/`--swap` need a backup as the way back. PostgreSQL 18 **keeps planner statistics** across `pg_upgrade`, except extended statistics: `vacuumdb --missing-stats-only`.
- **Logical replication**: the initial copy ran while 16 took orders; the cutover took **10.7 s by hand**, but the first insert on 18 failed with **`duplicate key`**, because **sequences aren't replicated**: sync them at cutover.
- **`pg_checksums --enable`** after the upgrade: 8 s for 850 MB, offline, every block rewritten.
- ShopNest: quarterly minor upgrades, the analytics server via `pg_upgrade --link` with a tested backup, the main cluster's next major version via logical replication to a new Patroni cluster.

**Next:** [Lesson 16.1: PostgreSQL with Node.js](../16_ecosystem_and_app_integration/1_postgres_with_nodejs.md). The database side of ShopNest is in production shape. Level 4 ends by looking at it from the application: the API's checkout endpoint with `pg`, transactions in application code, and where an ORM like Prisma or Drizzle helps or gets in the way.
