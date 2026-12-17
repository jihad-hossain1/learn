# Lesson 14.1: pg_dump & pg_restore

> **Level:** Production · **Time:** about 80 minutes · **Needs:** Lessons 1.2 (Docker, `compose.yaml`, `~/.pgpass`), 1.4 (database-level `search_path`), 8.3 and 12.3 (`shop.audit_log` and its `old_data`), 11.3 (lock modes, the lock queue, `lock_timeout`), 11.6 (`backend_xmin` and bloat), 13.1 (`ops/roles.sql`, the ShopNest roles), 13.2 (row-level security), 13.3 (`ops/pg_hba.conf`, secrets)

## What you'll learn

1. **Logical vs physical** backups, and the two numbers every backup plan answers to: **RPO** and **RTO**
2. Why your laptop's `pg_dump` may refuse to back up your server, and how to run the right version
3. A dedicated **`shopnest_backup`** role: why not the owner, and the **row-level security trap** that produces an empty backup with exit code 0
4. The four **output formats**, compression (`zstd`), and parallel dump and restore, measured on a 2-million-order copy
5. What a dump **doesn't** contain: roles, database settings, planner statistics, server config
6. What a running dump does to production: a **snapshot**, `ACCESS SHARE` locks, and the lock queue
7. **`ops/backup/logical_backup.sh`**: the nightly job, with checksums, retention and no silent failures
8. **The 14:31 incident:** putting back the rows a bad `DELETE` removed, from last night's backup, without losing the morning's orders
9. **`ops/backup/verify_restore.sh`**: proving every backup actually restores

> 🔄 This lesson adds the **`shopnest_backup`** role to `ops/roles.sql` and one line to `ops/pg_hba.conf` (section 4), and two scripts: **`ops/backup/logical_backup.sh`** (section 8) and **`ops/backup/verify_restore.sh`** (section 10). There's no migration: nothing in the schema changes.
>
> ⚠️ Output is from PostgreSQL 18.7 in Docker. Timings are from a 1.2 GB copy of ShopNest with 2 million orders, on a 12-core laptop; yours will differ, but the ratios won't. **About the clock:** the story uses production times (the nightly backup at 02:00, the bad `DELETE` at 14:31). In the lab, the "nightly" backup ran at 16:56 UTC and the `DELETE` at 16:58 UTC, and that's what the output shows.

---

## 1. The ShopNest problem

Lesson 13.4 closed with a question: if an injected or mistaken `DELETE FROM shop.orders` ever gets through, how do you get the rows back?

Right now ShopNest can't. Its data lives in one Docker volume, `shopnest_pgdata`. People often treat that as a backup. It isn't:

| What happens | Does the volume save you? |
|---|---|
| `docker compose down -v`, or someone prunes volumes | No. The volume **is** the data, and it's gone |
| The disk dies | No. One copy, one disk |
| `DELETE FROM shop.orders WHERE status = 'pending'` (forgot the rest of the `WHERE`) | No. The volume faithfully stores the result |
| Ransomware encrypts the host | No |

A backup is **a separate copy, in a separate place, that you have restored at least once**. This lesson builds ShopNest's first one: a nightly **logical** backup. Lesson 14.2 adds continuous **physical** backups on top of it.

---

## 2. Logical vs physical, RPO and RTO

| | Logical (`pg_dump`) | Physical (`pg_basebackup`, pgBackRest, Lesson 14.2) |
|---|---|---|
| What it copies | SQL objects and rows: `CREATE TABLE`, `COPY … data` | The data directory's files, plus the WAL (Lesson 11.7) |
| Granularity | One database, schema or table | The whole server (every database) |
| Restore to another major version | **Yes** (dump from 16, restore into 18) | No, same major version only |
| Restore to a point in time | No, only to the moment the dump started | **Yes**, to any second (with WAL archiving) |
| Restore one table | **Easy** (section 9) | Hard: restore everything somewhere, then copy the table |
| Speed on a large database | Slow: indexes are rebuilt on restore | Fast: files are copied back as they are |
| Survives silent corruption | Often: rows are re-read and re-inserted | Copies the corruption along with the files |

Two numbers decide which you need:

- **RPO** (recovery point objective): how much data you can afford to lose, measured in time. A dump at 02:00 and a disaster at 14:31 lose **12.5 hours** of orders.
- **RTO** (recovery time objective): how long you can afford to be down while restoring.

A nightly dump gives ShopNest an RPO of up to 24 hours. That's fine for a dev database and a "restore last week's version of this table" safety net, and not fine as the only backup of a shop taking orders. Production needs both kinds: logical dumps for **granular, portable** restores (this lesson), physical backups with WAL for **point-in-time** recovery (Lesson 14.2).

---

## 3. The first dump, and the version trap

Fedora 42's `pg_dump` is version 16. The server is 18:

```bash
pg_dump -h localhost -U shopnest_app -d shopnest_dev -f shopnest.sql
```

```
pg_dump: error: aborting because of server version mismatch
pg_dump: detail: server version: 18.7 (Debian 18.7-1.pgdg13+5); pg_dump version: 16.13
```

The rule: **`pg_dump` must be the same major version as the server, or newer.** A newer `pg_dump` can read an older server (that's how you move a database to a new major version, Lesson 15.4). An older one can't understand catalogs that didn't exist when it was written. `pg_restore` follows the same rule: use the version you'll restore **into**. `psql` is more forgiving: a version 16 `psql` runs ordinary queries against 18 fine.

Two ways to get version 18 tools:

- **On a real backup host:** install the client from the PostgreSQL project's repository (on Fedora: the PGDG repo, package `postgresql18`). Distribution packages lag behind.
- **On your laptop:** run them from the same image the server uses. Add this function to your shell config:

```bash
# ~/.bashrc or ~/.zshrc: PostgreSQL 18 client tools from the postgres:18 image
pg18() {
    docker run --rm -i --network host -u "$(id -u):$(id -g)" -e HOME=/tmp \
        -e PGHOST=127.0.0.1 -e PGPORT=5432 \
        -v "$HOME/.pgpass:/tmp/.pgpass:ro" \
        -v /var/backups/shopnest:/var/backups/shopnest \
        -v "$PWD/ops:/ops:ro" \
        postgres:18 "$@"
}
```

`--network host` lets the container reach `127.0.0.1:5432` (the port `compose.yaml` publishes on loopback since Lesson 13.3), and your `~/.pgpass` supplies passwords. Create the backup folder once:

```bash
sudo install -d -o "$USER" -m 700 /var/backups/shopnest
pg18 pg_dump --version
```

```
pg_dump (PostgreSQL) 18.7 (Debian 18.7-1.pgdg13+5)
```

From here on, `pg_dump`, `pg_dumpall` and `pg_restore` in this lesson mean the version 18 tools.

---

## 4. Which role takes the backup?

### 4.1 Not the owner

`shopnest_app` owns everything, so it can dump everything:

```bash
pg18 pg_dump -U shopnest_app -d shopnest_dev -f /var/backups/shopnest/try1.sql     # works
```

But the backup job's password will sit on a backup host, in a cron job, maybe in a CI secret, and it's the credential most likely to be copied around. Lesson 13.1 showed what the owner can do: `DROP`, `TRUNCATE`, disable the audit trigger. A backup job only needs to **read**.

> 🧪 If the owner's dump fails with `permission denied for table audit_log_2026_07`, your database still has the **ownership drift** from Lesson 13.1, section 8.3 (partitions created as `postgres`). Run that section's fix. A backup is often the first thing to find drift.

### 4.2 Not the analyst

`report_user` reads almost everything, so try it:

```bash
pg18 pg_dump -U report_user -d shopnest_dev -f /var/backups/shopnest/try2.sql
```

```
pg_dump: error: query failed: ERROR:  permission denied for table customers
pg_dump: detail: Query was: LOCK TABLE shop.sellers, shop.archived_orders, shop.audit_log, … IN ACCESS SHARE MODE
```

Lesson 13.1 took `email` and `full_name` away from analysts with column privileges. `pg_dump` needs **every** column of every table, so one hidden column stops the whole dump. Good: you don't want a backup that's missing customers' emails.

### 4.3 `pg_read_all_data`, and the empty backup

PostgreSQL 14+ has a built-in role made for this: **`pg_read_all_data`** reads every table, view and sequence, in every schema, without any `GRANT` on them. A first attempt:

```sql
-- as postgres
CREATE ROLE shopnest_backup LOGIN PASSWORD 'backup_dev_pw';
GRANT pg_read_all_data TO shopnest_backup;
GRANT CONNECT ON DATABASE shopnest_dev TO shopnest_backup;   -- Lesson 13.1 revoked it from PUBLIC
```

```bash
pg18 pg_dump -U shopnest_backup -d shopnest_dev -f /var/backups/shopnest/try3.sql
```

```
pg_dump: error: query failed: ERROR:  query would be affected by row-level security policy for table "archived_orders"
pg_dump: detail: Query was: COPY shop.archived_orders (id, public_id, customer_id, status, …) TO stdout;
```

Lesson 13.2's policies apply to `shopnest_backup` too. `pg_read_all_data` grants **privileges**, and RLS decides **which rows** a privileged role sees. The policies are written `TO shopnest_web`, `TO shopnest_jobs` and so on, so a role with no policy sees **no rows**.

`pg_dump` refuses rather than dump a partial table, because it runs with `row_security = off`, which means "error out instead of filtering". The error message mentions an option that looks like the fix:

```bash
pg18 pg_dump -U shopnest_backup -d shopnest_dev --enable-row-security -f /var/backups/shopnest/try4.sql
echo "exit code: $?"
```

```
exit code: 0
```

Success, it seems. Now count the rows in the dump:

| Table | Rows in the `--enable-row-security` dump | Rows in the database |
|---|---|---|
| `shop.orders` | **0** | 14 |
| `shop.order_items` | **0** | 17 |
| `shop.products` | **0** | 23 |
| `shop.payments`, `shop.archived_orders` | **0** | 0 |

**A backup with every order missing, and exit code 0.** Nothing in a cron log would tell you. `--enable-row-security` exists for dumping *as a tenant* (only the rows you may see). It's never what you want for a backup.

The fix is the attribute that exists for exactly this: **`BYPASSRLS`**.

```sql
ALTER ROLE shopnest_backup BYPASSRLS;
```

Now the dump succeeds and contains all 14 orders.

### 4.4 What `shopnest_backup` can now see

`pg_read_all_data` means **all** data, system catalogs included:

```sql
-- as shopnest_backup
SELECT rolname, left(rolpassword, 30) || '…' AS rolpassword
FROM   pg_authid WHERE rolname IN ('postgres', 'shopnest_web');
```

```
   rolname    |           rolpassword
--------------+---------------------------------
 shopnest_web | SCRAM-SHA-256$4096:DM3n38l5reD…
 postgres     | SCRAM-SHA-256$4096:jbrrKAgo6/g…
```

`report_user` gets `permission denied for table pg_authid` here. The backup role can read **every password hash on the server**, including the superuser's. SCRAM hashes are hard to crack if the passwords are long and random (Lesson 13.3), but this makes two things clear:

- `shopnest_backup`'s password and **the backup files themselves** are as sensitive as anything ShopNest has. Every customer's email and address is in them.
- `pg_dumpall` run by this role writes those hashes into `globals.sql` unless you pass **`--no-role-passwords`** (section 6.1). The nightly script does.

### 4.5 `ops/roles.sql` and `ops/pg_hba.conf`

Append to **`ops/roles.sql`** (run as `postgres`, like the rest of the file, with `-v backup_pw="$BACKUP_PW"`):

```sql
-- 4. Backups (Lesson 14.1): reads everything, writes nothing, owns nothing.
--    BYPASSRLS: otherwise Lesson 13.2's policies hide every row and pg_dump fails
--    (or, with --enable-row-security, "succeeds" with empty tables).
--    pg_read_all_data includes pg_authid: this role can read password hashes. Guard it.
CREATE ROLE shopnest_backup LOGIN BYPASSRLS PASSWORD :'backup_pw' CONNECTION LIMIT 10;
GRANT pg_read_all_data TO shopnest_backup;
GRANT CONNECT ON DATABASE shopnest_dev TO shopnest_backup;
ALTER ROLE shopnest_backup SET default_transaction_read_only = on;   -- belt and braces
```

`pg_read_all_data` grants no write privileges at all (`DELETE FROM shop.tags` fails with `permission denied`). `default_transaction_read_only` is an extra guard in case someone later grants it more. `pg_dump` works with it, since a dump only reads.

`CONNECTION LIMIT 10` leaves room for `--jobs=4` plus a restore test. A parallel dump opens one connection **per job, plus one**.

In **`ops/pg_hba.conf`**, above the catch-all `reject` lines, allow the backup host. `pg_dumpall` connects to the `postgres` database, so that one is listed as well:

```
# Backups: from the backup host only (Lesson 14.1)
hostssl   shopnest_dev,postgres   shopnest_backup   10.13.3.44/32   scram-sha-256
```

On the backup host, the password goes in `~/.pgpass` (mode `0600`, Lesson 13.3), never in the script:

```
*:*:*:shopnest_backup:the-real-password-from-your-secret-store
```

> ℹ️ Lesson 14.2's pgBackRest runs on the database host as the OS user `postgres`, over the local socket. It doesn't use this role.

---

## 5. Formats, compression and parallelism

### 5.1 The four formats

| Format | Flag | What you get | Restore with | Parallel dump | Parallel restore | Pick tables at restore time |
|---|---|---|---|---|---|---|
| Plain | `-Fp` (default) | One `.sql` file | `psql -f` | No | No | No (edit the file) |
| Custom | `-Fc` | One compressed archive | `pg_restore` | No | **Yes** | **Yes** |
| Directory | `-Fd` | A folder: one file per table + `toc.dat` | `pg_restore` | **Yes** | **Yes** | **Yes** |
| Tar | `-Ft` | One `.tar` of the directory format | `pg_restore` | No | No | Yes |

Plain format is readable and greppable, but you restore it all or nothing, on one CPU core. **Custom** and **directory** archives come with a table of contents (TOC) that `pg_restore` can list, filter and reorder:

```bash
pg18 pg_restore --list /var/backups/shopnest/logical/2026-12-17_1656/shopnest_dev.dir | head -20
```

```
;
; Archive created at 2026-12-17 16:56:47 UTC
;     dbname: shopnest_dev
;     TOC Entries: 410
;     Compression: zstd
;     Dump Version: 1.16-0
;     Format: DIRECTORY
;     Integer: 4 bytes
;     Offset: 8 bytes
;     Dumped from database version: 18.7 (Debian 18.7-1.pgdg13+5)
;     Dumped by pg_dump version: 18.7 (Debian 18.7-1.pgdg13+5)
;
; Selected TOC Entries:
;
8; 2615 17737 SCHEMA - analytics shopnest_app
4261; 0 0 ACL - SCHEMA analytics shopnest_app
7; 2615 16403 SCHEMA - shop shopnest_app
4262; 0 0 ACL - SCHEMA shop shopnest_app
2; 3079 16404 EXTENSION - btree_gist
…
```

Each line is one object: a schema, a table, its data (`TABLE DATA`), an index, a constraint, a policy, its grants (`ACL`). Section 9 uses this list to restore just two tables.

### 5.2 Measured: dump time and size

A lab copy, `shopnest_big`: ShopNest plus 2,000,000 orders and 6,000,000 order items, **1,217 MB** on disk. Each dump runs as `shopnest_backup`:

| Command | Time | Size |
|---|---|---|
| `-Fp` (plain, uncompressed) | 3.4 s | 409 MB |
| `-Fp \| gzip` | 13.2 s | 95 MB |
| `-Fc` (default compression: gzip) | 17.1 s | 96 MB |
| `-Fc --compress=lz4` | 3.6 s | 154 MB |
| `-Fc --compress=zstd` | 3.9 s | **83 MB** |
| `-Fd -j1` (gzip) | 11.6 s | 96 MB |
| `-Fd -j4` (gzip) | 9.5 s | 96 MB |
| `-Fd -j4 --compress=zstd` | **2.8 s** | **83 MB** |
| `-Fd -j8 --compress=zstd` | 2.7 s | 83 MB |
| `-Ft` (tar, can't compress) | 4.2 s | 409 MB |

Three lessons in one table:

1. **Compression is the bottleneck, not the database.** An uncompressed dump takes 3.4 s, and gzip stretches it to 13–17 s on one core. **zstd** (PostgreSQL 16+) is both faster and smaller. Use `--compress=zstd`.
2. **`-j` parallelizes by table, not within a table.** Going from 4 to 8 jobs barely helps, because 95% of the data is in two tables (`orders`, `order_items`), and one job dumps each. The biggest table sets the minimum time. (Lesson 12.1's partitions help here: each partition is a separate table.)
3. Only the **directory** format can dump in parallel.

### 5.3 Measured: restore time

Restoring into an empty database, as `postgres`:

| Command | Time |
|---|---|
| `psql -f big.sql` (plain) | 50.4 s |
| `pg_restore` (custom, zstd), one job | 61.6 s |
| `pg_restore -j4` (custom or directory) | 35.0 s |
| `pg_restore -j8` (directory) | 29.1 s |
| `pg_restore --single-transaction` | 36.3 s |

**Restore is 10–20 times slower than dump.** The dump only reads rows. The restore writes every row, writes the WAL for it, **builds every index** and **validates every foreign key**. `-j` helps because independent indexes and tables are built at the same time.

That's your RTO. Lesson 17.2's 10-million-row database is about ten times this one: a nightly dump in under a minute, a restore in 5 to 10 minutes. At 500 GB, a logical restore takes hours, which is one reason Lesson 14.2 exists.

`--single-transaction` (`-1`) makes a restore all-or-nothing, which is useful when restoring *into* a database people are using, but it can't be combined with `-j`.

**ShopNest's choice:** directory format, `--compress=zstd`, `--jobs=4`.

---

## 6. What a dump doesn't contain

`pg_dump` backs up **one database**. Several things that ShopNest needs to run are outside any database.

### 6.1 Roles: `pg_dumpall --globals-only`

Roles belong to the whole server (Lesson 13.1). Restore last night's dump into a brand-new server, without them:

```bash
pg_restore -U postgres -d postgres --create /backup/shopnest_dev.dir
```

```
pg_restore: error: could not execute query: ERROR:  role "shopnest_app" does not exist
pg_restore: error: could not execute query: ERROR:  role "shopnest_readonly" does not exist
pg_restore: error: could not execute query: ERROR:  role "shopnest_web" does not exist
…
pg_restore: warning: errors ignored on restore: 127
```

127 errors: 44 for `shopnest_app`, 43 for `shopnest_readonly`, 34 for `shopnest_web`, 6 for `shopnest_jobs`. No object got its owner, no grant was applied, and the RLS policies (written `TO shopnest_web` and so on) weren't created at all. **A restored database without its policies is one where Lesson 13.2's protection silently doesn't exist.**

`pg_dumpall --globals-only` dumps roles, their attributes, memberships and per-role settings, and tablespaces:

```bash
pg18 pg_dumpall -U shopnest_backup --globals-only --no-role-passwords -l postgres \
     -f /var/backups/shopnest/globals.sql
```

```sql
CREATE ROLE shopnest_web;
ALTER ROLE shopnest_web WITH NOSUPERUSER INHERIT NOCREATEROLE NOCREATEDB LOGIN NOREPLICATION NOBYPASSRLS CONNECTION LIMIT 80;
…
ALTER ROLE shopnest_web SET statement_timeout TO '5s';
ALTER ROLE shopnest_web SET idle_in_transaction_session_timeout TO '15s';
…
GRANT shopnest_app TO shopnest_admin WITH INHERIT FALSE GRANTED BY postgres;
GRANT shopnest_readonly TO report_user WITH INHERIT TRUE GRANTED BY postgres;
```

- **`-l postgres`**, not `-d postgres`: for `pg_dumpall`, `-d` takes a full connection string, and `-d postgres` fails with `missing "=" after "postgres" in connection info string`.
- **`--no-role-passwords`**: no password hashes in the file (section 4.4). After a restore, set passwords from your secret store, the same way `ops/roles.sql` does.

"But `ops/roles.sql` is in Git, isn't that enough?" It's the **intended** state. `globals.sql` is the **actual** state that night, including the `ALTER ROLE` someone ran by hand last month. Keep both: when they differ, you've found drift.

### 6.2 The database's own settings: `--create`

Without `--create` (`-C`), a dump contains what's *inside* the database, but not the database itself. A restore into a database you created by hand loses Lesson 1.4's `ALTER DATABASE … SET search_path` and Lesson 13.1's `CONNECT` grants:

```sql
-- in the restored copy, as shopnest_web
SHOW search_path;
SELECT count(*) FROM orders;
```

```
   search_path
-----------------
 "$user", public

ERROR:  relation "orders" does not exist
LINE 1: SELECT count(*) FROM orders
```

Every query the API sends with unqualified names breaks, and with the `CONNECT` grants gone, `PUBLIC` can connect again. `pg_dump --create` adds `CREATE DATABASE`, its `ALTER DATABASE … SET` settings and its grants to the archive. `pg_restore --create -d postgres` then creates the database with its original name and settings. Without `--create` at restore time, those entries are skipped, which is exactly what you want when restoring into a scratch database under another name (section 9).

### 6.3 Planner statistics: `--statistics` (PostgreSQL 18)

A restored database has no statistics until `ANALYZE` runs (Lesson 10.3). Until autovacuum gets to it, the planner guesses:

```sql
EXPLAIN SELECT * FROM shop.orders WHERE status = 'cancelled' AND customer_id = 3;
```

| Restored from | Planner's estimate | Actual rows |
|---|---|---|
| A normal dump | `rows=50` | 44,444 |
| A dump made with `--statistics` | `rows=45552` | 44,444 |

PostgreSQL 18 can dump the statistics themselves (`pg_restore_relation_stats()` and `pg_restore_attribute_stats()` calls in the archive, 91 entries for ShopNest). In 18.7 that's **off by default**. Turn it on with `--statistics` at dump time, and `pg_restore` applies them automatically. A database restored at 3 AM after an incident then plans like production from its first query, instead of picking nested loops over 44,000 rows until someone remembers `vacuumdb --analyze-in-stages`.

### 6.4 Server configuration

`postgresql.conf` and `ALTER SYSTEM` settings, `pg_hba.conf`, TLS certificates and keys (Lesson 13.3) are **files**, not database objects. No dump contains them. ShopNest keeps the first three in `ops/` in Git, and the private keys in the secret store. Check that you could rebuild the server from those alone.

---

## 7. What a running dump does to production

### 7.1 A consistent snapshot

`pg_dump` runs in one `REPEATABLE READ` transaction (Lesson 11.2). Every table is dumped **as of the moment the dump started**, even though copying takes minutes. While a dump of `shopnest_big` was running, another session inserted an order:

```sql
INSERT INTO shop.orders (customer_id, status, total_amount) VALUES (3, 'pending', 12345.67) RETURNING id;
-- id 2000019, committed while the dump was still copying order_items
```

```bash
zcat snap.sql.gz | grep -c '12345.67'      # 0: not in the dump
```

So `orders` and `order_items` in the dump always match each other: no item without its order. That's why a dump can be restored with every foreign key valid. With `-j`, the parallel workers share one exported snapshot, so this holds for directory-format dumps too.

### 7.2 Locks, and the lock queue

To stop tables being dropped or altered under it, `pg_dump` takes an **`ACCESS SHARE`** lock on every table it dumps (26 in `shop`) and holds them until it finishes. `ACCESS SHARE` blocks only `ACCESS EXCLUSIVE`: `ALTER TABLE`, `DROP`, `TRUNCATE`, `VACUUM FULL`. Normal reads and writes carry on.

But Lesson 11.3's **lock queue** makes it worse than it sounds. A dump is running, a migration starts an `ALTER TABLE`, and then the API sends an ordinary `SELECT`:

```sql
SELECT pid, application_name AS app, wait_event_type AS wait, pg_blocking_pids(pid) AS blocked_by, left(query, 45) AS query
FROM   pg_stat_activity WHERE application_name IN ('pg_dump', 'migration', 'api') ORDER BY backend_start;
```

```
 pid  |    app    |  wait  | blocked_by |                     query
------+-----------+--------+------------+-----------------------------------------------
 1243 | pg_dump   | Client | {}         | COPY shop.orders (id, public_id, customer_id,
 1246 | migration | Lock   | {1243}     | ALTER TABLE shop.orders ADD COLUMN gift_note
 1249 | api       | Lock   | {1246}     | SELECT count(*) FROM shop.orders WHERE id = 1
```

The `ALTER` waits for the dump. The API's `SELECT` waits for the `ALTER`, because it would conflict with the lock the `ALTER` is queued for. **Until the dump finishes, every query on `orders` is stuck.** On a 2-hour dump, that's a 2-hour outage caused by a 10-millisecond migration.

Lesson 12.4 already gave the fix: migrations run with `SET lock_timeout = '3s'`. With it, the migration gives up instead of queuing:

```
ERROR:  canceling statement due to lock timeout
```

Retry it after the backup window. And don't schedule deploys during the dump.

The other direction: if an `ALTER` is already waiting when the dump starts, `pg_dump` queues behind it. `--lock-wait-timeout=60s` makes the dump fail instead of hanging all night (the script uses it, and the failure gets reported).

### 7.3 The snapshot holds back `VACUUM`

The dump's transaction keeps a `backend_xmin` (Lesson 11.6) for as long as it runs. Dead rows newer than that xmin can't be removed **anywhere in the database**, so on a busy shop a 2-hour dump means 2 hours of bloat that `VACUUM` can't clean yet. For ShopNest's size, it's seconds. For a big database, it's one reason to take the dump from a **replica** (Lesson 14.3) instead of the primary.

---

## 8. `ops/backup/logical_backup.sh`: the nightly job

### 8.1 How a backup script fails silently

The classic one-liner from a hundred blog posts:

```bash
pg_dump -U shopnest_backup -d shopnest_dve | gzip > nightly.sql.gz     # a typo in the database name
echo "exit=$?"
```

```
pg_dump: error: connection to server on socket "/var/run/postgresql/.s.PGSQL.5432" failed: FATAL:  database "shopnest_dve" does not exist
exit=0
```

A pipeline's exit status is that of its **last** command, and `gzip` happily compressed nothing. Cron sees success, and `nightly.sql.gz` is a valid 20-byte file. With `set -o pipefail`, the same line returns `exit=1`.

The script below guards against that and several other silent failures:

```bash
#!/usr/bin/env bash
# ops/backup/logical_backup.sh: ShopNest's nightly logical backup (Lesson 14.1).
# Connects as shopnest_backup (password from ~/.pgpass). Needs PostgreSQL 18 client tools.
# Writes   $BACKUP_ROOT/<UTC stamp>/{globals.sql, <db>.dir/, SHA256SUMS}
# and prints the backup's path on success. Exits non-zero on any failure.
set -Eeuo pipefail
umask 077                                        # backups contain customer data: owner-only files

BACKUP_ROOT=${BACKUP_ROOT:-/var/backups/shopnest/logical}
DATABASES=${DATABASES:-shopnest_dev}
JOBS=${JOBS:-4}
KEEP_DAYS=${KEEP_DAYS:-14}
export PGUSER=${PGUSER:-shopnest_backup}
export PGAPPNAME=logical_backup

stamp=$(date -u +%Y-%m-%d_%H%M)
work="$BACKUP_ROOT/.partial-$stamp"              # nothing under this name counts as a backup
final="$BACKUP_ROOT/$stamp"
mkdir -p "$work"
trap 'echo "logical_backup: FAILED, removing $work" >&2; rm -rf "$work"' ERR

# 1. Roles and tablespaces: shared by every database, so pg_dump never includes them.
#    No password hashes: shopnest_backup could read them (pg_read_all_data includes pg_authid),
#    but they don't belong in backup files. Passwords live in the secret store.
pg_dumpall --globals-only --no-role-passwords -l postgres -f "$work/globals.sql"

# 2. Each database: directory format (parallel), zstd, with CREATE DATABASE, its settings and grants,
#    and planner statistics. -w: fail instead of waiting for a password prompt.
for db in $DATABASES; do
    pg_dump -w -d "$db" --format=directory --jobs="$JOBS" --compress=zstd \
            --create --statistics --lock-wait-timeout=60s -f "$work/$db.dir"
    pg_restore --list "$work/$db.dir" > /dev/null # the table of contents must be readable
done

# 3. Checksums, then publish the backup under its final name in one step.
(cd "$work" && find . -type f ! -name SHA256SUMS -print0 | sort -z | xargs -0 sha256sum > SHA256SUMS)
mv "$work" "$final"

# 4. Retention: delete complete backups older than KEEP_DAYS, and partial ones older than a day.
find "$BACKUP_ROOT" -mindepth 1 -maxdepth 1 -type d -name '20??-??-??_????' -mtime +"$KEEP_DAYS" -exec rm -rf {} +
find "$BACKUP_ROOT" -mindepth 1 -maxdepth 1 -type d -name '.partial-*' -mtime +1 -exec rm -rf {} +

echo "$final"
```

What each part prevents:

| Line | Without it |
|---|---|
| `set -Eeuo pipefail` | A failed `pg_dump` is ignored and the script carries on (section 8.1). `-u` catches a typo'd variable name; `-E` makes the `ERR` trap fire inside functions too |
| `umask 077` | Files readable by every user on the backup host. They contain every customer's email |
| `.partial-…`, then `mv` | A dump that died halfway (disk full, network drop) sits next to the good ones looking like a backup. `mv` within one filesystem is atomic: a folder named like a date is always complete |
| `trap … ERR` | Half-written folders pile up |
| `-w` | With no password available, `pg_dump` waits for a prompt forever, and cron has no keyboard |
| `--lock-wait-timeout=60s` | The dump hangs all night behind a stuck `ALTER` (section 7.2) |
| `pg_restore --list` | A truncated `toc.dat` isn't noticed until the day you need it |
| `SHA256SUMS` | You can't tell whether a file changed after it was written (bit rot, a bad copy to offsite storage, tampering) |
| Retention by name pattern | `find … -mtime +14 -exec rm -rf` on the wrong folder. The pattern only matches folders this script made |

### 8.2 Run it

On the laptop, through the `pg18` wrapper from section 3:

```bash
chmod +x ops/backup/logical_backup.sh
pg18 /ops/backup/logical_backup.sh
```

```
/var/backups/shopnest/logical/2026-12-17_1656
```

```bash
ls -la /var/backups/shopnest/logical/2026-12-17_1656
head -3 /var/backups/shopnest/logical/2026-12-17_1656/SHA256SUMS
```

```
drwx------. 3 jihad jihad  100 Dec 17 22:56 .
-rw-------. 1 jihad jihad 2633 Dec 17 22:56 globals.sql
-rw-------. 1 jihad jihad 2623 Dec 17 22:56 SHA256SUMS
drwx------. 2 jihad jihad  560 Dec 17 22:56 shopnest_dev.dir

523d1cffe1814c3100edbc8b93b94c98f229c7f41f230f7bf17faccfe753387e  ./globals.sql
5a70f23820130f13be6d1b743cb8fe7143997313504bad4ee45cfb56f3c8d6a1  ./shopnest_dev.dir/4217.dat.zst
432ec0164988d4b0d823bb5cd99bae1553eacddcbef44e405645f65fec9e7cb1  ./shopnest_dev.dir/4218.dat.zst
```

Owner-only (`drwx------`, `-rw-------`), checksummed, 332 KB for the dev database.

When I first wrote the script with `pg_dumpall … -d postgres`, it failed on step 1. The output shows the trap doing its job:

```
pg_dumpall: error: missing "=" after "postgres" in connection info string
logical_backup: FAILED, removing /var/backups/shopnest/logical/.partial-2026-12-17_1656
```

Exit code 1, and no half-made folder left behind.

### 8.3 Schedule it

On the backup host, as a dedicated OS user with the `~/.pgpass` from section 4.5:

```
# crontab -e   (times in UTC)
0 2 * * *   /opt/shopnest/ops/backup/logical_backup.sh >> /var/log/shopnest/logical_backup.log 2>&1 || /opt/shopnest/ops/alert.sh "logical backup failed"
30 3 * * 0  /opt/shopnest/ops/backup/verify_restore.sh >> /var/log/shopnest/verify_restore.log 2>&1 || /opt/shopnest/ops/alert.sh "restore test failed"
```

A failure alert only fires if the job runs. If the cron daemon is dead or the host is off, nothing fires. Monitoring (Lesson 15.3) should also alert when **the newest backup folder is more than 26 hours old**.

### 8.4 One copy isn't a backup either

`/var/backups/shopnest` on one host is a single copy. The usual rule is **3-2-1**: three copies, on two kinds of storage, one of them off-site. Sync each finished backup folder to object storage in another region, encrypted, with a bucket policy that the backup host can **write but not delete** (so ransomware on that host can't destroy the off-site copies). The `SHA256SUMS` file travels with it, so you can verify the off-site copy too.

---

## 9. The 14:31 incident

### 9.1 What happened

02:00: the nightly backup runs. During the morning, the shop keeps working: two new orders come in (19 from Arif, 20 from Fatema) and order 12 ships.

At 14:31, Rahim cleans up test orders from a QA account. He means to run:

```sql
DELETE FROM shop.orders
WHERE status = 'pending'
  AND customer_id = 9;     -- the QA test customer
```

In his SQL editor, he selects only the first two lines before pressing Run:

```sql
-- as dba_rahim
SET ROLE shopnest_app;
DELETE FROM shop.orders
WHERE status = 'pending'
RETURNING id, seller_id, customer_id, total_amount;
```

```
 id | seller_id | customer_id | total_amount
----+-----------+-------------+--------------
  9 |         1 |           6 |        49.95
 11 |         1 |           8 |        65.00
 14 |         3 |           5 |        45.00
 19 |         1 |           7 |        25.50
 20 |         2 |           4 |         9.50
(5 rows)

DELETE 5
```

Five real orders, from three sellers, and `ON DELETE CASCADE` (Lesson 12.2) took their 7 `order_items` with them.

### 9.2 Choose the restore

| Option | What you get back | What you lose |
|---|---|---|
| Restore the whole 02:00 backup over production | Orders 9, 11, 14 | **Everything since 02:00**: orders 19 and 20, order 12's shipment, every other change. The shop is down during the restore |
| **Restore the backup somewhere else, copy back only the deleted rows** | Orders 9, 11, 14, with their items | Orders 19 and 20 (placed after 02:00) |
| Point-in-time recovery to 14:30:59 (Lesson 14.2) | All five | Nothing, if WAL archiving was set up beforehand |

Restoring a whole database over production to undo one statement is almost never right. Take the second option.

### 9.3 Find exactly what was deleted

Don't guess with "all orders in the backup that aren't in production". The nightly archiving job (Lesson 8.2) **legitimately** deletes orders every day, and you'd bring those back too. The audit log (Lesson 8.3) recorded each deleted row, who deleted it, and when:

```sql
SELECT changed_at, changed_by, count(*) AS orders, string_agg(record_id::text, ', ' ORDER BY record_id) AS ids
FROM   shop.audit_log
WHERE  table_name = 'orders' AND action = 'DELETE'
GROUP  BY 1, 2;
```

```
          changed_at           | changed_by | orders |        ids
-------------------------------+------------+--------+-------------------
 2026-12-17 16:58:31.196074+00 | dba_rahim  |      5 | 9, 11, 14, 19, 20
```

All five rows share one `changed_at`: `now()` is the transaction's start time. That timestamp identifies this one statement exactly. It's a good first guess for where Lesson 14.2's point-in-time recovery should stop, but only a guess: it's when the transaction **started**, and recovery targets are compared with **commit** times.

### 9.4 Restore two tables into a scratch database

Restoring the whole backup works, but for a large database you'd wait the full restore time (section 5.3) to get two tables back. `pg_restore -t` restores only the tables you name. Look at what it selects first:

```bash
B=/var/backups/shopnest/logical/2026-12-17_1656/shopnest_dev.dir
pg18 pg_restore --list -t orders -t order_items $B | grep -v '^;'
```

```
255; 1259 17340 TABLE shop orders shopnest_app
4304; 0 0 COMMENT shop TABLE orders shopnest_app
4305; 0 0 ACL shop TABLE orders shopnest_app
4306; 0 0 ACL shop COLUMN orders.status shopnest_app
265; 1259 17406 TABLE shop order_items shopnest_app
4310; 0 0 COMMENT shop TABLE order_items shopnest_app
4311; 0 0 COMMENT shop COLUMN order_items.unit_price shopnest_app
4312; 0 0 ACL shop TABLE order_items shopnest_app
4240; 0 17406 TABLE DATA shop order_items shopnest_app
4234; 0 17340 TABLE DATA shop orders shopnest_app
4365; 0 0 STATISTICS DATA shop order_items
4367; 0 0 STATISTICS DATA shop orders
```

The table, its data, comments, grants and statistics. **No schema, no indexes, no constraints except `CHECK`s, no triggers, no policies.** `-t` is for getting rows out, not for rebuilding a table. (Exercise 5 rebuilds one with its indexes.) For a scratch copy that you only read from, that's ideal: no index builds, no foreign keys to other tables you didn't restore.

Without a schema, it fails:

```
pg_restore: error: could not execute query: ERROR:  schema "shop" does not exist
```

So create the scratch database and the schema first (`createdb` needs `postgres`; everything else runs as the owner):

```bash
docker compose exec db createdb -U postgres -O shopnest_app shopnest_restore
psql -h localhost -U shopnest_app -d shopnest_restore -c 'CREATE SCHEMA shop'
pg18 pg_restore -U shopnest_app -d shopnest_restore -t orders -t order_items --exit-on-error $B
```

```sql
-- in shopnest_restore
SELECT id, status FROM shop.orders WHERE id IN (9, 11, 12, 14, 19, 20) ORDER BY id;
```

```
 id | status
----+---------
  9 | pending
 11 | pending
 12 | paid
 14 | pending
```

Three of the five deleted orders are in the backup. Order 12 shows its 02:00 status (`paid`, it shipped later), which is a reminder of why we copy back only the deleted rows. Orders 19 and 20 didn't exist at 02:00.

> On a big production server, restore into a database on **another** server (the restore-test box from section 10 is perfect) so the restore's I/O doesn't slow down the shop. The rest of this section works the same.

### 9.5 Copy the rows across

`shopnest_restore` and `shopnest_dev` are separate databases, and a query can't join across them. The simplest bridge is `COPY` through a pipe, into a `recovery` schema in production:

```sql
-- in shopnest_dev, as dba_rahim
SET ROLE shopnest_app;
CREATE SCHEMA recovery;
CREATE TABLE recovery.orders      (LIKE shop.orders);
CREATE TABLE recovery.order_items (LIKE shop.order_items);
```

```bash
psql -h localhost -U shopnest_app -d shopnest_restore -c "\copy shop.orders TO STDOUT" \
  | psql -h localhost -U shopnest_app -d shopnest_dev -c "\copy recovery.orders FROM STDIN"
psql -h localhost -U shopnest_app -d shopnest_restore -c "\copy shop.order_items TO STDOUT" \
  | psql -h localhost -U shopnest_app -d shopnest_dev -c "\copy recovery.order_items FROM STDIN"
```

```
COPY 14
ERROR:  missing data for column "seller_id"
CONTEXT:  COPY order_items, line 1: "1	1	2	12.50	1"
```

That's what happened when I ran it. **`COPY … TO` leaves out generated columns** (`line_total`, Lesson 3.4's `GENERATED ALWAYS AS … STORED`), but `LIKE` copied `line_total` into `recovery.order_items` as an ordinary column. The second copy sent 5 columns to a 6-column table.

I didn't notice at first: my next step (section 9.6) ran without `ON_ERROR_STOP`, reported `INSERT 0 0` for the items, and committed. Three orders were back **with no items**. **During a recovery, stop on the first error, and check every count against what you expect.** Name the columns:

```bash
cols="order_id, product_id, quantity, unit_price, seller_id"
psql -h localhost -U shopnest_app -d shopnest_restore -v ON_ERROR_STOP=1 -c "\copy shop.order_items ($cols) TO STDOUT" \
  | psql -h localhost -U shopnest_app -d shopnest_dev -v ON_ERROR_STOP=1 -c "\copy recovery.order_items ($cols) FROM STDIN"
```

```
COPY 17
```

(On a big server you could use `postgres_fdw` (Lesson 16.2) instead, and query the scratch database from production as if it were local.)

### 9.6 Put back only the deleted rows

One transaction, as the owner (who isn't subject to RLS, Lesson 13.2), with `app.user_id` set so the audit log says who restored them:

```sql
-- in shopnest_dev, as dba_rahim
\set ON_ERROR_STOP on
SET ROLE shopnest_app;
BEGIN;
SET LOCAL app.user_id = 'restore:INC-1217 (dba_rahim)';

-- Exactly the rows the bad statement deleted (section 9.3)
CREATE TEMP TABLE lost ON COMMIT DROP AS
SELECT record_id AS id
FROM   shop.audit_log
WHERE  table_name = 'orders' AND action = 'DELETE'
AND    changed_by = 'dba_rahim'
AND    changed_at = '2026-12-17 16:58:31.196074+00';

INSERT INTO shop.orders OVERRIDING SYSTEM VALUE        -- keep the original ids (GENERATED ALWAYS)
SELECT r.* FROM recovery.orders r JOIN lost USING (id);

INSERT INTO shop.order_items (order_id, product_id, quantity, unit_price, seller_id)
SELECT order_id, product_id, quantity, unit_price, seller_id
FROM   recovery.order_items
WHERE  order_id IN (SELECT id FROM lost);

SELECT l.id, (o.id IS NOT NULL) AS restored
FROM   lost l LEFT JOIN shop.orders o USING (id) ORDER BY l.id;
```

```
SELECT 5
INSERT 0 3
INSERT 0 5
 id | restored
----+----------
  9 | t
 11 | t
 14 | t
 19 | f
 20 | f
```

3 orders and 5 items, as expected (orders 9 and 11 have two items each, 14 has one). Check the totals before committing:

```sql
SELECT o.id, o.status, o.total_amount, count(i.*) AS items, sum(i.line_total) AS items_total
FROM   shop.orders o LEFT JOIN shop.order_items i ON i.order_id = o.id
WHERE  o.id IN (9, 11, 14) GROUP BY o.id ORDER BY o.id;
```

```
 id | status  | total_amount | items | items_total
----+---------+--------------+-------+-------------
  9 | pending |        49.95 |     2 |       49.95
 11 | pending |        65.00 |     2 |       65.00
 14 | pending |        45.00 |     1 |       45.00
```

```sql
COMMIT;
DROP SCHEMA recovery CASCADE;
```

```bash
docker compose exec db dropdb -U postgres shopnest_restore
```

The audit trigger recorded the restore like any other change:

```
          changed_at           |          changed_by          | action | count
-------------------------------+------------------------------+--------+-------
 2026-12-17 16:58:31.196074+00 | dba_rahim                    | DELETE |     5
 2026-12-17 16:59:14.269192+00 | restore:INC-1217 (dba_rahim) | INSERT |     3
```

Two details that made this work:

- **`OVERRIDING SYSTEM VALUE`**: `orders.id` is `GENERATED ALWAYS`, and the restored orders must keep their ids. Customers have order confirmation emails with those numbers, and `order_items` points at them.
- **The cascade**: `order_items` was restored by `order_id` from the same `lost` list. Lesson 12.2's `email_jobs` also cascades from `orders`. It had no rows for these orders, but check every `ON DELETE CASCADE` child in a real incident:

```sql
SELECT conrelid::regclass AS child FROM pg_constraint
WHERE  contype = 'f' AND confrelid = 'shop.orders'::regclass AND confdeltype = 'c';
-- email_jobs, order_items
```

### 9.7 What's still lost

Orders 19 and 20 were placed after the 02:00 backup. The audit log has their **order rows** in `old_data` (you could rebuild them with `jsonb_populate_record`, Lesson 12.3), but `order_items` isn't audited, so what Arif and Fatema bought is gone. That's 12.5 hours of exposure every day. Someone has to email two customers, and in a busier shop that would be hundreds.

That gap is the whole case for Lesson 14.2: with WAL archiving, ShopNest can replay every transaction up to the one just before Rahim's `DELETE`, and lose nothing.

---

## 10. Test your restores: `ops/backup/verify_restore.sh`

**A backup that has never been restored is a hope, not a backup.** Every failure in this lesson produced a file that looked fine: the empty RLS dump (exit 0), the 20-byte gzip (exit 0), a dump with no roles (127 errors, but only at restore time). The only proof is a restore.

The script restores the newest backup into a **brand-new, empty server** (a throwaway container with no network), the way a disaster recovery would, and checks what came back:

```bash
#!/usr/bin/env bash
# ops/backup/verify_restore.sh: prove the newest logical backup restores (Lesson 14.1).
# Restores it into a throwaway PostgreSQL 18 container with no network, runs checks, removes it.
# Live-side comparisons connect with the usual PG* variables (PGUSER=shopnest_backup).
set -Eeuo pipefail

BACKUP_ROOT=${BACKUP_ROOT:-/var/backups/shopnest/logical}
DB=${DB:-shopnest_dev}
export PGUSER=${PGUSER:-shopnest_backup}
box=shopnest-restore-test

backup=${1:-$(ls -d "$BACKUP_ROOT"/20??-??-??_???? | sort | tail -n 1)}
echo "Verifying $backup"
fail() { echo "FAIL: $*" >&2; exit 1; }

# 1. Every file is exactly what the backup job wrote
(cd "$backup" && sha256sum --check --quiet SHA256SUMS) || fail "checksum mismatch"

# 2. A brand-new, empty server: no roles, no databases, no network
docker rm -f "$box" > /dev/null 2>&1 || true
trap 'docker rm -f "$box" > /dev/null 2>&1 || true' EXIT
docker run -d --name "$box" --network none -e POSTGRES_PASSWORD=unused \
       -v "$backup:/backup:ro" postgres:18 > /dev/null
# TCP, not the socket: during first-start init the image runs a temporary socket-only server
until docker exec "$box" pg_isready -h 127.0.0.1 -U postgres -q; do sleep 1; done
in_box() { docker exec -i "$box" "$@"; }
SECONDS=0

# 3. Roles first (the postgres role already exists), then the database with -C (its settings and grants)
in_box bash -c "grep -vE '^(CREATE|ALTER) ROLE postgres( |;)' /backup/globals.sql \
                | psql -U postgres -X -q -v ON_ERROR_STOP=1" || fail "globals.sql"
in_box pg_restore -U postgres -d postgres --create --exit-on-error --jobs=4 "/backup/$DB.dir" \
       || fail "pg_restore"
echo "Restored in ${SECONDS}s"

q_box()  { in_box psql -U postgres -d "$DB" -X -At -v ON_ERROR_STOP=1 -c "$1"; }
q_live() { psql -d "$DB" -X -At -v ON_ERROR_STOP=1 -c "$1"; }

# 4. Same schema as production: tables, columns, constraints, indexes, policies, functions
fingerprint="SELECT md5(string_agg(x, '|' ORDER BY x)) FROM (
    SELECT format('%s.%s %s', attrelid::regclass, attname, format_type(atttypid, atttypmod)) FROM pg_attribute
     WHERE attrelid IN (SELECT oid FROM pg_class WHERE relnamespace = 'shop'::regnamespace) AND attnum > 0 AND NOT attisdropped
    UNION ALL SELECT format('%s %s %s', conrelid::regclass, conname, convalidated) FROM pg_constraint WHERE connamespace = 'shop'::regnamespace
    UNION ALL SELECT indexrelid::regclass::text FROM pg_index WHERE indrelid IN (SELECT oid FROM pg_class WHERE relnamespace = 'shop'::regnamespace)
    UNION ALL SELECT format('%s %s', tablename, policyname) FROM pg_policies WHERE schemaname = 'shop'
    UNION ALL SELECT oid::regprocedure::text FROM pg_proc WHERE pronamespace = 'shop'::regnamespace) s(x)"
[ "$(q_box "$fingerprint")" = "$(q_live "$fingerprint")" ] || fail "schema differs from live $DB"

# 5. Database-level settings survived (Lesson 1.4's search_path)
q_box "SHOW search_path" | grep -q '^shop' || fail "search_path not restored"

# 6. The app can work: shopnest_web logs in, sees the tables, and RLS still filters by seller
q_box "SET ROLE shopnest_web; SET app.seller_id = '1'; SELECT count(*) FROM shop.orders" > /dev/null \
    || fail "shopnest_web smoke test"

# 7. Row counts, restored vs live now (live keeps growing; a big gap means a broken or old backup)
counts="SELECT c.relname, (xpath('/row/n/text()', query_to_xml(format('SELECT count(*) AS n FROM %s', c.oid::regclass), false, true, '')))[1]::text
        FROM pg_class c WHERE c.relnamespace = 'shop'::regnamespace AND c.relkind IN ('r', 'p') AND NOT c.relispartition ORDER BY 1"
echo "table|restored|live now"
join -t '|' <(q_box "$counts") <(q_live "$counts")
echo "Newest order in backup: $(q_box 'SELECT max(placed_at) FROM shop.orders')"
echo "OK: $backup restores, $(du -sh "$backup" | cut -f1) on disk, ${SECONDS}s"
```

It runs on the host (it needs Docker). The live-side queries use your normal `psql`, and version 16 is fine for those. Run it against the 02:00 backup, before the incident:

```bash
chmod +x ops/backup/verify_restore.sh
PGHOST=127.0.0.1 ./ops/backup/verify_restore.sh
```

```
Verifying /var/backups/shopnest/logical/2026-12-17_1656
Restored in 2s
table|restored|live now
archived_orders|0|0
audit_log|73|73
categories|5|5
customers|9|9
email_jobs|0|0
flash_sales|8|8
order_items|17|17
order_statuses|6|6
orders|14|14
payments|0|0
product_price_history|26|26
product_tags|19|19
products|23|23
schema_migrations|1|1
sellers|3|3
tags|5|5
Newest order in backup: 2026-12-14 14:05:00+00
OK: /var/backups/shopnest/logical/2026-12-17_1656 restores, 332K on disk, 2s
```

Now damage one byte of one data file (a copy of the backup, so the real one stays good) and run it again:

```bash
cp -a /var/backups/shopnest/logical/2026-12-17_1656 /var/backups/shopnest/logical/2026-12-17_1657
printf 'X' | dd of=/var/backups/shopnest/logical/2026-12-17_1657/shopnest_dev.dir/4224.dat.zst bs=1 seek=40 conv=notrunc
./ops/backup/verify_restore.sh
```

```
Verifying /var/backups/shopnest/logical/2026-12-17_1657
./shopnest_dev.dir/4224.dat.zst: FAILED
sha256sum: WARNING: 1 computed checksum did NOT match
FAIL: checksum mismatch
```

What each check catches:

| Check | Catches |
|---|---|
| Checksums | Bit rot, a truncated copy to off-site storage, tampering |
| Restore into an **empty** server, `--exit-on-error` | Missing roles (section 6.1), a missing extension, a corrupt archive, a dump from a newer version than your restore tools |
| Schema fingerprint vs live | A backup of the wrong database, or one older than the last migration |
| `search_path` | A dump made without `--create` (section 6.2) |
| `shopnest_web` smoke test | Missing grants, roles or policies: a database that restores but where the API can't work |
| Row counts vs live | The empty RLS dump (section 4.3), a dump of a half-empty staging database. Live numbers are a little higher than the backup's on a busy day; a gap of **90%** is the alarm |
| Newest order | A stale backup: if it's days old on a shop that takes orders every minute, the nightly job isn't running |
| Time | Your real RTO, measured weekly. Watch it grow with the data |

`--network none` matters: a restored copy of production must never send email, call webhooks or be reachable. Lesson 12.3's warning applies here too: **restored data is real customer data**. A restore test box isn't a place to give developers access.

---

## 11. Restoring somewhere else: staging and laptops

To give staging a copy of production, the usual advice is "`pg_restore --no-owner --no-acl`, so you don't need the roles". With ShopNest's backup, that fails:

```
pg_restore: error: could not execute query: ERROR:  role "shopnest_jobs" does not exist
Command was: CREATE POLICY archived_orders_jobs ON shop.archived_orders TO shopnest_jobs USING (true) WITH CHECK (true);
```

`--no-owner` drops `ALTER … OWNER`, and `--no-acl` drops `GRANT`/`REVOKE`, but **RLS policies name roles too**, and nothing removes those. Restore `globals.sql` first, exactly as `verify_restore.sh` does, then set staging's own passwords.

And think twice before you do it at all. A production dump on a developer laptop contains every customer's email and address. Lesson 12.3's anonymization (or a seed script) is usually the better source for staging.

---

## 12. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| `pg_dump` older than the server | `aborting because of server version mismatch` | Client tools ≥ server version (PGDG package, or the `postgres:18` image) |
| Backing up as the owner | The most-copied credential can `DROP` everything | `shopnest_backup`: `pg_read_all_data` + `BYPASSRLS`, read-only |
| `--enable-row-security` to "fix" the RLS error | **Exit 0, empty tables** | `BYPASSRLS` on the backup role |
| Forgetting `pg_read_all_data` includes `pg_authid` | Password hashes in `globals.sql` and readable by the backup role | `--no-role-passwords`; guard the backup credential like a superuser's |
| `pg_dump … \| gzip` without `pipefail` | Failed dump, exit 0, tiny valid `.gz` | `set -o pipefail` (or `--compress`, no pipe) |
| No `pg_dumpall --globals-only` | `role "…" does not exist` ×127, RLS policies missing after restore | Dump globals with every backup; restore them first |
| No `--create` | Restored DB has no `search_path`: `relation "orders" does not exist` | `pg_dump --create`, `pg_restore --create -d postgres` |
| No `--statistics` (PG 18) | Bad plans right after a restore (`rows=50` for 44,444) | `--statistics`, or `vacuumdb --analyze-in-stages` after restoring |
| gzip on a big database | 4–5× slower dump | `--compress=zstd` |
| Expecting `-j` to speed up one huge table | No gain beyond 2 jobs | Partitioning (Lesson 12.1); `-j` works per table |
| A migration without `lock_timeout` during the dump | `ALTER` waits for the dump, every query waits for the `ALTER` | `SET lock_timeout`; no deploys in the backup window |
| Writing straight to the final file name | A half-written dump looks like a backup | Write to `.partial-…`, `mv` when complete |
| Restoring a whole backup to undo one `DELETE` | Everything since the backup is lost | Restore to a scratch DB, copy back the deleted rows |
| "Restore everything that's missing" | Resurrects rows deleted on purpose (archiving) | Take the exact ids from the audit log |
| `COPY` between a table and its `LIKE` copy with generated columns | `missing data for column …` | Name the columns |
| A recovery script without `ON_ERROR_STOP` | One step fails, the next commits a partial fix | `-v ON_ERROR_STOP=1`; check every row count |
| `pg_restore -t` to rebuild a table | No indexes, FKs, triggers or policies | `-L` with an edited `--list` (Exercise 5) |
| Never restoring a backup | You find out on the worst day | `verify_restore.sh` every week, plus an alert on its failure |

---

## 13. Exercises

**Q1.** A teammate's backup, in a crontab on the database host:

```
0 2 * * * pg_dump -U shopnest_app shopnest_dev | gzip > /backups/shopnest-$(date +\%F).sql.gz
```

List at least six problems, each with its consequence.

**Q2.** ShopNest's database grows to 400 GB. The nightly dump takes 70 minutes and the weekly restore test 6 hours. The business says: "we can lose at most 15 minutes of orders, and must be back within 1 hour". Which of those two goals can a nightly `pg_dump` meet? What changes?

**Q3.** A support agent asks: "What did order 12 look like at 02:00 this morning?" Using only the latest backup and a scratch database, answer with one query that shows the 02:00 and current versions side by side. (Use the `recovery` schema approach from section 9.5.)

**Q4.** `verify_restore.sh` restores into a container. Why not just `pg_restore` the backup into a new database `shopnest_verify` on the production server, which would be simpler? Give three reasons.

**Q5.** You need a scratch copy of `shop.orders` **with its primary key and indexes** (to run fast lookups on a big table), but without its foreign keys, triggers and policies. Write the `pg_restore` commands using `--list` and `-L`.

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.**

1. **Version:** the host's `pg_dump` may be older than the server: `server version mismatch`, every night.
2. **Owner role:** the backup credential can `DROP` everything (section 4.1).
3. **No `pipefail`:** if `pg_dump` fails, `gzip` succeeds, cron reports success, and the file is 20 bytes (section 8.1).
4. **No globals:** a restore on a new server fails on missing roles and loses the RLS policies (section 6.1).
5. **No `--create`:** a restore loses `search_path` and the database grants (section 6.2).
6. **Plain format:** no parallel restore, no `-t`/`-L` selection without editing a huge SQL file; gzip is slow.
7. **Same host:** if the server's disk or host dies, the backups die with it. No off-site copy (section 8.4).
8. **No retention:** `/backups` fills up, and then the **database's** disk fills up if they share it.
9. **Permissions:** created with the default umask, probably world-readable, containing every customer's data.
10. **No verification and no alerting:** nobody knows if it works until it's needed.
11. **Partial files:** a dump that dies halfway leaves `shopnest-2026-12-17.sql.gz` looking complete.

**A2.** Neither:

- **RPO 15 minutes:** a nightly dump loses up to 24 hours. Even hourly dumps (impossible at 70 minutes each) would lose an hour. This needs **continuous WAL archiving and PITR** (Lesson 14.2).
- **RTO 1 hour:** a logical restore takes 6 hours, because every index is rebuilt. A **physical** restore copies files back (plus WAL replay), and a **standby** (Lessons 14.3 and 14.5) can take over in seconds.

Keep the nightly dump anyway: it's the only backup that restores across major versions, restores single tables cheaply, and survives physical corruption (section 2). Move it to a **replica** so its 70 minutes of `backend_xmin` and locks don't touch the primary (section 7).

**A3.**

```bash
B=/var/backups/shopnest/logical/<latest>/shopnest_dev.dir
docker compose exec db createdb -U postgres -O shopnest_app shopnest_restore
psql -h localhost -U shopnest_app -d shopnest_restore -c 'CREATE SCHEMA shop'
pg18 pg_restore -U shopnest_app -d shopnest_restore -t orders --exit-on-error $B
psql -h localhost -U shopnest_app -d shopnest_dev -c 'CREATE SCHEMA recovery' \
     -c 'CREATE TABLE recovery.orders (LIKE shop.orders)'
psql -h localhost -U shopnest_app -d shopnest_restore -v ON_ERROR_STOP=1 -c "\copy shop.orders TO STDOUT" \
  | psql -h localhost -U shopnest_app -d shopnest_dev -v ON_ERROR_STOP=1 -c "\copy recovery.orders FROM STDIN"
```

```sql
SELECT 'backup 02:00' AS version, id, status, total_amount, updated_at FROM recovery.orders WHERE id = 12
UNION ALL
SELECT 'now', id, status, total_amount, updated_at FROM shop.orders WHERE id = 12;
```

```
   version    | id | status  | total_amount |          updated_at
--------------+----+---------+--------------+-------------------------------
 backup 02:00 | 12 | paid    |        45.00 | 2026-12-17 15:07:49.314261+00
 now          | 12 | shipped |        45.00 | 2026-12-17 16:58:27.118678+00
```

`orders` has no generated columns, so `COPY` without a column list is fine here. Drop `recovery` and `shopnest_restore` afterwards. (For this particular question, Lesson 12.3's audit log would also answer it without any restore: the `UPDATE` row's `old_data`.)

**A4.**

1. **It doesn't test what a disaster needs.** On the production server the roles already exist, so a backup with a broken or missing `globals.sql` would pass. A new, empty server is what you'd restore into after losing the old one.
2. **It competes with production.** A restore writes every row, builds every index and generates WAL. It would slow the shop down for the whole restore, and fill the disk if space is tight.
3. **It's a live copy of production data, reachable.** A database on the production server can be reached by everything that can reach production. The container has `--network none`: nothing can connect to it, and it can't send anything (Lesson 16.4's `LISTEN/NOTIFY` workers, webhooks).

Also: it replicates nothing anywhere if it's on a primary with streaming replicas (Lesson 14.3), it'd be included in physical backups, and you'd have to remember to drop it.

**A5.** Select the schema, the table, its data and its indexes and constraints, then drop the foreign keys from the list (they'd fail anyway: `relation "shop.customers" does not exist`):

```bash
B=/var/backups/shopnest/logical/<latest>/shopnest_dev.dir
pg18 pg_restore --list $B \
  | grep -E '(SCHEMA - shop |TABLE shop orders |TABLE DATA shop orders |CONSTRAINT shop orders |INDEX shop orders)' \
  | grep -v 'FK CONSTRAINT' > /var/backups/shopnest/orders.list
cat /var/backups/shopnest/orders.list
```

```
7; 2615 16403 SCHEMA - shop shopnest_app
255; 1259 17340 TABLE shop orders shopnest_app
4234; 0 17340 TABLE DATA shop orders shopnest_app
3922; 1259 17607 INDEX shop orders_customer_id_idx shopnest_app
3926; 2606 17563 CONSTRAINT shop orders orders_id_seller_key shopnest_app
3929; 2606 17565 CONSTRAINT shop orders orders_pkey shopnest_app
3932; 2606 17567 CONSTRAINT shop orders orders_public_id_key shopnest_app
3933; 1259 17608 INDEX shop orders_seller_placed_at_idx shopnest_app
```

```bash
docker compose exec db createdb -U postgres -O shopnest_app shopnest_restore
pg18 pg_restore -U shopnest_app -d shopnest_restore -L /var/backups/shopnest/orders.list --exit-on-error $B
```

`\d shop.orders` in `shopnest_restore` now shows the primary key, both unique constraints and both indexes. `pg_restore -L` restores exactly the entries in the list, in the archive's dependency order, so the schema comes first and the indexes after the data. A line can also be disabled by starting it with `;`.

</details>

---

## Summary

- A Docker volume isn't a backup. A backup is a **separate copy, in a separate place, that you've restored**. **RPO** is how much you can lose, **RTO** how long a restore may take.
- **Logical** (`pg_dump`): one database, portable across major versions, easy single-table restores, point in time = when the dump started. **Physical** (Lesson 14.2): whole server, any point in time, fast restore.
- `pg_dump` and `pg_restore` must be **at least the server's version**. Run them from the `postgres:18` image if your distribution's are older.
- **`shopnest_backup`**: `pg_read_all_data` + **`BYPASSRLS`** + read-only. Without `BYPASSRLS` the dump fails, and with **`--enable-row-security` it "succeeds" with every RLS table empty**. `pg_read_all_data` can read **`pg_authid`**: guard the role and the files.
- **Directory format + `--compress=zstd` + `--jobs`**: 2.8 s instead of 17 s for 1.2 GB. `-j` works per table. Restores are 10–20× slower than dumps, because indexes are rebuilt.
- A dump doesn't include **roles** (`pg_dumpall --globals-only --no-role-passwords`), **database settings** (`--create`), **statistics** (`--statistics`, PG 18, off by default), or **server config files**.
- A running dump reads one **snapshot**, holds **`ACCESS SHARE`** on every table (an `ALTER` queued behind it blocks the API: use `lock_timeout`), and holds back `VACUUM` with its xmin.
- **`logical_backup.sh`**: `pipefail`, `umask 077`, write-then-rename, `-w`, `--lock-wait-timeout`, TOC check, checksums, retention. Alert on failure **and** on a missing backup.
- **The 14:31 incident:** `-t` into a scratch database, `COPY` into a `recovery` schema (name the columns: generated columns aren't copied), put back **exactly** the rows the audit log says were deleted, with `OVERRIDING SYSTEM VALUE`. Orders placed after 02:00 stay lost.
- **`verify_restore.sh`**: checksums, a restore into an empty, network-less server, schema fingerprint, `search_path`, an API smoke test, row counts. Weekly.

**Next:** [Lesson 14.2: PITR & WAL Archiving](2_pitr_wal_archiving.md). Orders 19 and 20 were lost because the backup was 12.5 hours old. With WAL archiving and pgBackRest, ShopNest restores to the instant before Rahim's `DELETE`: first to a time, then exactly, to the transaction before his.
