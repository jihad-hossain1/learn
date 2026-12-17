# Lesson 14.3: Streaming Replication & Read Replicas

> **Level:** Production · **Time:** about 80 minutes · **Needs:** Lessons 11.1 and 11.6 (MVCC, `VACUUM`), 11.7 (WAL, LSNs, slots), 13.1 (`report_user`, `shopnest_web`), 13.3 (`pg_hba.conf`, `.pgpass`, `compose.yaml`), 14.2 (WAL archiving)

## What you'll learn

1. How **streaming replication** works: the primary sends its WAL, and a **standby** replays it, byte for byte
2. Building a read replica with **`pg_basebackup`**: the replication role, the `pg_hba.conf` line, `standby.signal` and `primary_conninfo`
3. What a replica **refuses**, and what is and isn't copied to it (roles yes, `pg_hba.conf` no)
4. **Replication lag**: measuring it in bytes and seconds, and the two lag numbers that lie
5. **Query conflicts**: why a report on the replica gets cancelled, and what `hot_standby_feedback` costs the primary
6. **Replication slots**: a replica that's down makes the primary keep WAL, and `max_slot_wal_keep_size` sets a limit
7. **Synchronous replication**: what each `synchronous_commit` level waits for, and why a commit can hang forever
8. **Routing reads** in the app: `target_session_attrs`, two pools in Node.js, and **read-your-writes**
9. Why a replica is **not a backup**, and what **promoting** it does (a new timeline, and the split-brain risk)

> 🔄 This lesson adds four files: **`ops/replication.sql`** (section 14.1), **`ops/replica/init_replica.sh`** (14.3), **`ops/replication_health.sql`** (14.5) and a **`replication`** line in **`ops/pg_hba.conf`** (14.2). It also adds a **`db-replica`** service to **`compose.yaml`** (14.4) and changes the API's **`db.js`** (section 12). There's no migration: nothing in the schema changes.
>
> 🧪 Sections 3–13 use **two lab containers** on their own Docker network: `lab143p` (the primary, `db1.shopnest.internal`) and `lab143r` (the replica, `db2.shopnest.internal`). All output is from PostgreSQL 18.7 in Docker, Node.js 22 and `pg` 8.23.1.

---

## 1. The ShopNest problem

On the first working day of every month, ShopNest's analysts run the month-end reports as `report_user` (Lesson 13.1). That morning:

1. **Checkout gets slow.** The reports scan `shop.orders` for minutes, fill the cache with old orders, and use CPU and disk the API needs. p95 checkout latency triples from 9:00 to 11:00.
2. **`VACUUM` falls behind.** A long report holds a snapshot, so dead rows from the night's order updates can't be cleaned up (Lesson 11.6).
3. **There's one copy of the data.** The nightly `pg_dump` (Lesson 14.1) and the WAL archive (Lesson 14.2) can bring the database back, but a restore takes hours. If the server's disk dies, the shop is down until then.

The fix for all three: a second PostgreSQL server that keeps an **up-to-date, read-only copy** of the primary. Reports run there. And if the primary is lost, the copy is seconds behind, not hours (Lesson 14.5 turns that into automatic failover).

---

## 2. How streaming replication works

Lesson 11.7 showed that every change is written to the **WAL** before it reaches the data files, and that crash recovery replays the WAL. A **standby** is a server that does crash recovery **forever**: it never finishes, it keeps receiving the primary's WAL and replaying it.

```
        db1 (primary)                                       db2 (standby / read replica)
 ┌──────────────────────────┐                        ┌─────────────────────────────────┐
 │ INSERT … COMMIT          │                        │                                 │
 │   │                      │   replication          │                                 │
 │   ▼                      │   connection (TCP)     │                                 │
 │ WAL buffers ─► pg_wal/ ──┼─► walsender ─────────► │ walreceiver ─► pg_wal/          │
 │                          │                        │                    │            │
 │ data files               │ ◄── "I wrote / flushed │                    ▼            │
 │                          │      / replayed up to  │ startup process: replays WAL    │
 │                          │      LSN X" (feedback) │   into the data files ─► reads  │
 └──────────────────────────┘                        └─────────────────────────────────┘
```

| Process | Where | Job |
|---|---|---|
| **walsender** | Primary, one per replica | Reads WAL from `pg_wal/` and sends it as soon as it's written |
| **walreceiver** | Replica | Receives WAL, writes it to the replica's `pg_wal/`, reports its position back |
| **startup** | Replica | Replays WAL into the data files, the same code as crash recovery |

What that means:

- It's **physical**: the replica gets "change these bytes in block 812 of this file", not "insert this row". So the replica is a copy of the **whole cluster**: every database, table, index, role and sequence. You can't replicate one table, and the replica needs the **same major version** and CPU architecture. (Lesson 14.4's **logical** replication sends row changes instead, and lifts those limits.)
- It's **read-only**: the only thing allowed to change the replica's data is replay. With `hot_standby = on` (the default) it accepts read-only queries while it replays. That's a **hot standby**, or a **read replica**.
- It's **asynchronous** by default: `COMMIT` on the primary returns before the replica has the WAL. The replica is usually milliseconds behind, but it can fall further behind (section 7).

---

## 3. Lab setup

A primary at a fixed address on a private Docker network, with the host name the app will use:

```bash
mkdir -p lab143 && cd lab143                     # run the rest of the lesson from here
docker network create --subnet 10.14.3.0/24 lab143net
docker run -d --name lab143p --network lab143net --ip 10.14.3.5 \
       --network-alias db1.shopnest.internal \
       -e POSTGRES_PASSWORD=postgres -p 127.0.0.1:55543:5432 postgres:18
```

Two shell helpers, one per server:

```bash
db1() { docker exec -i lab143p psql -U postgres -d shopnest_dev "$@"; }
db2() { docker exec -i lab143r psql -U postgres -d shopnest_dev "$@"; }
```

Some ShopNest data with **lab-only** passwords: half a million orders, so reports take a moment:

```bash
docker exec -i lab143p psql -U postgres -v ON_ERROR_STOP=1 <<'SQL'
CREATE ROLE shopnest_app LOGIN PASSWORD 'app_pw';
CREATE DATABASE shopnest_dev OWNER shopnest_app;
CREATE ROLE report_user LOGIN PASSWORD 'report_pw';
ALTER ROLE report_user SET statement_timeout = '2min';          -- as in Lesson 13.1
\c shopnest_dev shopnest_app
CREATE SCHEMA shop;
CREATE TABLE shop.customers (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
                             email text NOT NULL, full_name text NOT NULL);
CREATE TABLE shop.orders (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
                          customer_id bigint NOT NULL REFERENCES shop.customers,
                          status text NOT NULL DEFAULT 'pending',
                          total numeric(10,2) NOT NULL,
                          created_at timestamptz NOT NULL DEFAULT now());
INSERT INTO shop.customers (email, full_name)
SELECT 'c' || g || '@mail.com', 'Customer ' || g FROM generate_series(1, 20000) g;
INSERT INTO shop.orders (customer_id, status, total, created_at)
SELECT 1 + g % 20000, (ARRAY['pending','paid','shipped','delivered'])[1 + g % 4],
       round((5 + random() * 300)::numeric, 2), now() - (g % 365) * interval '1 day'
FROM   generate_series(1, 500000) g;
GRANT USAGE ON SCHEMA shop TO report_user;
GRANT SELECT ON ALL TABLES IN SCHEMA shop TO report_user;
SQL
```

The lab's network plan. In production, `db1` and `db2` are separate machines, ideally in different availability zones:

| Address | Host name | What |
|---|---|---|
| `10.14.3.5` | `db1.shopnest.internal` | The primary (`lab143p`) |
| `10.14.3.6` | `db2.shopnest.internal` | The read replica (`lab143r`), section 5 |
| `10.14.3.20`–`.21` | | Throwaway client containers (psql, Node.js) |

---

## 4. Preparing the primary

### 4.1 Settings: the defaults are already right

```sql
SELECT name, setting, context FROM pg_settings
WHERE  name IN ('wal_level', 'max_wal_senders', 'max_replication_slots', 'hot_standby',
                'wal_keep_size', 'max_slot_wal_keep_size', 'synchronous_standby_names',
                'hot_standby_feedback', 'max_standby_streaming_delay')
ORDER  BY name;
```

```
            name             | setting |  context
-----------------------------+---------+------------
 hot_standby                 | on      | postmaster
 hot_standby_feedback        | off     | sighup
 max_replication_slots       | 10      | postmaster
 max_slot_wal_keep_size      | -1      | sighup
 max_standby_streaming_delay | 30000   | sighup
 max_wal_senders             | 10      | postmaster
 synchronous_standby_names   |         | sighup
 wal_keep_size               | 0       | sighup
 wal_level                   | replica | postmaster
```

| Setting | Default | Meaning |
|---|---|---|
| `wal_level` | `replica` | WAL contains enough to rebuild the data on another server. `minimal` can't replicate; `logical` (Lesson 14.4) adds more. **Restart** to change |
| `max_wal_senders` | 10 | At most 10 replication connections (replicas, `pg_basebackup` runs). **Restart** |
| `max_replication_slots` | 10 | At most 10 slots (section 9). **Restart** |
| `hot_standby` | `on` | A replica accepts read-only queries while it replays. Read **on the replica** |
| The rest | | Sections 7–10 |

Since PostgreSQL 10 a fresh server can be a replication primary without changing anything. If your PostgreSQL 14.2 setup already archives WAL (`archive_mode = on` for pgBackRest), that doesn't change either.

### 4.2 A role for replication

The replica logs in to the primary to fetch WAL. Give it its own role, with the **`REPLICATION`** attribute and nothing else:

```sql
CREATE ROLE shopnest_replicator WITH LOGIN REPLICATION PASSWORD 'repl_pw';   -- lab only
```

`REPLICATION` lets a role open replication connections and stream **all** WAL, which contains every row of every table. Treat its password like a superuser's. But it can't run `SELECT` on a table, change data or create objects.

### 4.3 `pg_hba.conf`: `all` doesn't match replication

Try to clone the primary from the replica's address before allowing it (a throwaway container at `10.14.3.6`):

```bash
docker run --rm --network lab143net --ip 10.14.3.6 -e PGPASSWORD=repl_pw postgres:18 \
       pg_basebackup -h db1.shopnest.internal -U shopnest_replicator -D /tmp/x
```

```
pg_basebackup: error: connection to server at "10.14.3.5", port 5432 failed: FATAL:  no pg_hba.conf entry for replication connection from host "10.14.3.6", user "shopnest_replicator", no encryption
```

The Docker image's catch-all line is `host all all all scram-sha-256`, and it didn't match. In `pg_hba.conf`, **`all` in the DATABASE column means every database, but not replication connections**. Those match only the keyword **`replication`** (Lesson 13.3, exercise Q6). Add a line for `db2`, check it, reload:

```bash
docker exec lab143p sh -c 'sed -i "/^host all all all scram-sha-256/i host    replication     shopnest_replicator 10.14.3.6/32    scram-sha-256" "$PGDATA/pg_hba.conf"'
db1 -c "SELECT line_number, type, database, user_name, address, auth_method, error
        FROM pg_hba_file_rules WHERE 'replication' = ANY(database)" \
    -c "SELECT pg_reload_conf()"
```

```
 line_number | type  |   database    |       user_name       |  address  |  auth_method  | error
-------------+-------+---------------+-----------------------+-----------+---------------+-------
         124 | local | {replication} | {all}                 |           | trust         |
         125 | host  | {replication} | {all}                 | 127.0.0.1 | trust         |
         126 | host  | {replication} | {all}                 | ::1       | trust         |
         128 | host  | {replication} | {shopnest_replicator} | 10.14.3.6 | scram-sha-256 |
```

Lines 124–126 are the image's defaults: replication from inside the container, without a password. ShopNest's production `ops/pg_hba.conf` (Lesson 13.3) already rejects those. Section 14.2 adds the `hostssl` version of line 128 to it.

### 4.4 A replication slot

```sql
SELECT * FROM pg_create_physical_replication_slot('db2');
```

```
 slot_name | lsn
-----------+-----
 db2       |
```

A **slot** is the primary's promise to keep WAL until the replica named `db2` has received it, even if `db2` is down for a while. Without one, the primary recycles WAL after each checkpoint, and a replica that falls behind can't catch up. Section 9 shows both sides of that promise. Name each slot after the replica that uses it.

---

## 5. Cloning: `pg_basebackup`

A replica starts as an **exact copy of the primary's data directory**. `pg_basebackup` makes that copy over a replication connection, while the primary keeps working.

The replica's password goes in **`~/.pgpass`** for the `postgres` user (Lesson 13.3), not on the command line. In the `postgres:18` image, `~` is `/var/lib/postgresql`, which is on the volume, so the file stays with the replica's data:

```bash
docker volume create lab143r_data
docker run --rm --user postgres --network lab143net --ip 10.14.3.6 \
       -v lab143r_data:/var/lib/postgresql postgres:18 sh -c '
  echo "db1.shopnest.internal:5432:replication:shopnest_replicator:repl_pw" > ~/.pgpass
  chmod 600 ~/.pgpass
  pg_basebackup -d "host=db1.shopnest.internal user=shopnest_replicator application_name=db2" \
                -D "$PGDATA" -R -S db2 -X stream -c fast -P -v'
```

```
pg_basebackup: initiating base backup, waiting for checkpoint to complete
pg_basebackup: checkpoint completed
pg_basebackup: write-ahead log start point: 0/8000028 on timeline 1
pg_basebackup: starting background WAL receiver
79216/79216 kB (100%), 1/1 tablespace
pg_basebackup: write-ahead log end point: 0/8000120
pg_basebackup: waiting for background process to finish streaming ...
pg_basebackup: syncing data to disk ...
pg_basebackup: renaming backup_manifest.tmp to backup_manifest
pg_basebackup: base backup completed
```

The `.pgpass` line's database field is **`replication`**, the same keyword as in `pg_hba.conf`.

| Option | Meaning |
|---|---|
| `-d "host=… user=… application_name=db2"` | How to connect. `application_name` is the name the primary shows for this replica (and uses for synchronous replication, section 10) |
| `-D "$PGDATA"` | Where to write the copy: the replica's (empty) data directory |
| **`-R`** | Write the files that make it a **replica** (below) |
| **`-S db2`** | Stream through slot `db2` during the copy, and use it afterwards (`-C` also creates it) |
| `-X stream` | Also stream the WAL written **during** the copy (the default). Without it, the copy is inconsistent |
| `-c fast` | Start with an immediate checkpoint instead of waiting for the next one |
| `-P -v` | Progress and details |

The data files are copied **while the primary is changing them**, so some are half-old, half-new. That's fine: the copy starts at the checkpoint's LSN (`0/8000028`), and replaying the WAL up to the end point (`0/8000120`) makes it consistent. It's the same idea as PITR in Lesson 14.2.

### 5.1 What `-R` wrote

```bash
docker run --rm -v lab143r_data:/var/lib/postgresql postgres:18 sh -c \
  'cd $PGDATA; ls -l standby.signal; cat postgresql.auto.conf'
```

```
-rw-------. 1 postgres postgres 0 Dec 17 16:44 standby.signal
# Do not edit this file manually!
# It will be overwritten by the ALTER SYSTEM command.
primary_conninfo = 'user=shopnest_replicator passfile=''/var/lib/postgresql/.pgpass'' channel_binding=prefer host=db1.shopnest.internal port=5432 application_name=db2 sslmode=prefer sslnegotiation=postgres sslcompression=0 sslcertmode=allow sslsni=1 ssl_min_protocol_version=TLSv1.2 gssencmode=prefer krbsrvname=postgres gssdelegation=0 target_session_attrs=any load_balance_hosts=disable'
primary_slot_name = 'db2'
```

| File / setting | Meaning |
|---|---|
| **`standby.signal`** | An empty file. If it exists at startup, the server starts as a **standby** and stays in recovery |
| **`primary_conninfo`** | How the walreceiver connects to the primary: a libpq connection string |
| **`primary_slot_name`** | Which slot on the primary to use |

> 🔑 If you give `pg_basebackup` the password through `PGPASSWORD`, `-R` writes it into `primary_conninfo` **in plain text**, as `password=repl_pw`, in a file that every later base backup and file-level copy of the replica carries along. With `.pgpass`, the connection string has `passfile=…` instead. In production, also set `sslmode=verify-full sslrootcert=…` in the `-d` string (Lesson 13.3): it's copied into `primary_conninfo` too.

### 5.2 Start the replica

The image's entrypoint sees an existing `PG_VERSION` and skips `initdb`:

```bash
docker run -d --name lab143r --network lab143net --ip 10.14.3.6 \
       --network-alias db2.shopnest.internal -v lab143r_data:/var/lib/postgresql postgres:18
docker logs lab143r 2>&1 | tail -6
```

```
LOG:  starting backup recovery with redo LSN 0/8000028, checkpoint LSN 0/8000080, on timeline ID 1
LOG:  entering standby mode
LOG:  redo starts at 0/8000028
LOG:  consistent recovery state reached at 0/8000120
LOG:  database system is ready to accept read-only connections
LOG:  started streaming WAL from primary at 0/9000000 on timeline 1
```

`entering standby mode` (because of `standby.signal`), `ready to accept read-only connections` (hot standby), `started streaming` (the walreceiver is connected).

---

## 6. Is it working?

### 6.1 From the primary: `pg_stat_replication`

One row per connected walsender:

```bash
db1 -x -c "SELECT * FROM pg_stat_replication"
```

```
-[ RECORD 1 ]----+------------------------------
pid              | 174
usesysid         | 16427
usename          | shopnest_replicator
application_name | db2
client_addr      | 10.14.3.6
backend_start    | 2026-12-17 16:44:23.479087+00
backend_xmin     |
state            | streaming
sent_lsn         | 0/D000060
write_lsn        | 0/D000060
flush_lsn        | 0/D000060
replay_lsn       | 0/D000060
write_lag        | 00:00:00.0451
flush_lag        | 00:00:00.055679
replay_lag       | 00:00:00.055683
sync_priority    | 0
sync_state       | async
reply_time       | 2026-12-17 16:44:23.540147+00
```

The four LSNs are four steps for each piece of WAL:

| Column | The WAL has been… |
|---|---|
| `sent_lsn` | sent over the network by the primary |
| `write_lsn` | written by the replica to its `pg_wal/` (in the OS cache) |
| `flush_lsn` | flushed to the replica's disk: it survives a replica crash |
| `replay_lsn` | replayed into the data files: **queries on the replica can see it** |

`state = streaming` is the normal state. `catchup` means the replica is still downloading a backlog. No row at all means **no replica is connected**: that's the alert.

### 6.2 From the replica: `pg_stat_wal_receiver`

```bash
db2 -x -c "SELECT status, sender_host, slot_name, written_lsn, flushed_lsn, last_msg_receipt_time FROM pg_stat_wal_receiver" \
       -c "SELECT pg_is_in_recovery()"
```

```
-[ RECORD 1 ]---------+------------------------------
status                | streaming
sender_host           | db1.shopnest.internal
slot_name             | db2
written_lsn           | 0/D000060
flushed_lsn           | 0/D000060
last_msg_receipt_time | 2026-12-17 16:44:23.484518+00

-[ RECORD 1 ]-----+--
pg_is_in_recovery | t
```

`pg_is_in_recovery()` is `true` on a replica and `false` on a primary. Scripts use it to tell them apart (section 14.5 does).

### 6.3 A write on the primary, read on the replica

```bash
db1 -c "INSERT INTO shop.customers (email, full_name) VALUES ('nadia@mail.com', 'Nadia Rahman') RETURNING id"
db2 -c "SELECT id, email, full_name FROM shop.customers WHERE email = 'nadia@mail.com'"
```

```
  id
-------
 20001

  id   |     email      |  full_name
-------+----------------+--------------
 20001 | nadia@mail.com | Nadia Rahman
```

---

## 7. What a replica refuses, and what it gets

### 7.1 No writes of any kind

```bash
db2 -c "INSERT INTO shop.customers (email, full_name) VALUES ('x@mail.com', 'X')"
db2 -c "CREATE TEMP TABLE t (x int)"
db2 -c "CREATE INDEX ON shop.orders (status)"
db2 -c "VACUUM shop.orders"
db2 -c "SELECT nextval('shop.orders_id_seq')"
db2 -c "SELECT id FROM shop.customers WHERE id = 1 FOR UPDATE"
db2 -c "BEGIN ISOLATION LEVEL SERIALIZABLE"
db2 -c "SET transaction_read_only = off"
```

```
ERROR:  cannot execute INSERT in a read-only transaction
ERROR:  cannot execute CREATE TABLE in a read-only transaction
ERROR:  cannot execute CREATE INDEX in a read-only transaction
ERROR:  cannot execute VACUUM during recovery
ERROR:  cannot execute nextval() in a read-only transaction
ERROR:  cannot execute SELECT FOR UPDATE in a read-only transaction
ERROR:  cannot use serializable mode in a hot standby
HINT:  You can use REPEATABLE READ instead.
ERROR:  cannot set transaction read-write mode during recovery
```

| Refused on a replica | What to do instead |
|---|---|
| `INSERT`/`UPDATE`/`DELETE`, DDL, `nextval()` | Send them to the primary |
| **Temporary tables** | Reports that build temp tables need rewriting with CTEs (Lesson 5.1), or run on the primary |
| `SELECT … FOR UPDATE`/`FOR SHARE` | Locks are writes. The job queue (Lesson 11.3) stays on the primary |
| `SERIALIZABLE` | `REPEATABLE READ` (Lesson 11.2) gives a report one consistent snapshot |
| `VACUUM`, `ANALYZE`, `CREATE INDEX` | Run them on the primary: the result replicates |

### 7.2 What's copied, and what isn't

Replication copies everything that goes through the **WAL**. Files in the data directory that you edit by hand don't:

| Copied to the replica | **Not** copied |
|---|---|
| Every database, schema, table, index, sequence, view | **`pg_hba.conf`**, `postgresql.conf`, `pg_ident.conf`: copied once by `pg_basebackup`, never again |
| **Roles and passwords**, grants, RLS policies | **`ALTER SYSTEM`** settings: `postgresql.auto.conf` is a file. Copied once by `pg_basebackup` |
| Per-role settings (`ALTER ROLE report_user SET statement_timeout`) | TLS certificates and keys |
| `ANALYZE` statistics | `pg_stat_*` activity statistics: each server counts its own |
| Extensions' objects | The extension's **binaries**: install the same packages on the replica |

So `report_user`, its password and its 2-minute `statement_timeout` from Lesson 13.1 arrive on `db2` automatically. But when you add a VPN subnet to `pg_hba.conf` on `db1`, you have to install the same file on `db2`. That's why `ops/pg_hba.conf` is one file in Git, installed on both servers.

---

## 8. Replication lag

### 8.1 Making lag visible

A healthy replica on the same network is a few milliseconds behind. To see what lag looks like, **pause replay** on the replica (it keeps receiving WAL, but stops applying it):

```bash
db2 -c "SELECT pg_wal_replay_pause()"
db1 -c "INSERT INTO shop.orders (customer_id, total) VALUES (20001, 42.50) RETURNING id"
db2 -c "SELECT id, status, total FROM shop.orders WHERE customer_id = 20001"
```

```
   id
--------
 500001

 id | status | total
----+--------+-------
(0 rows)
```

Nadia just paid for order 500001, and the replica says she has **no orders**. If the "Your orders" page reads from the replica, that's what she sees. Section 12 fixes that.

A bigger write, then the lag in **bytes**, from the primary:

```bash
db1 -c "UPDATE shop.orders SET total = total WHERE id <= 100000"
db1 -c "SELECT application_name, state,
               pg_size_pretty(pg_wal_lsn_diff(pg_current_wal_lsn(), sent_lsn))  AS not_sent,
               pg_size_pretty(pg_wal_lsn_diff(sent_lsn, flush_lsn))             AS not_flushed,
               pg_size_pretty(pg_wal_lsn_diff(flush_lsn, replay_lsn))           AS not_replayed,
               write_lag, flush_lag, replay_lag
        FROM pg_stat_replication"
```

```
 application_name |   state   | not_sent | not_flushed | not_replayed |    write_lag    |    flush_lag    |   replay_lag
------------------+-----------+----------+-------------+--------------+-----------------+-----------------+-----------------
 db2              | streaming | 0 bytes  | 0 bytes     | 33 MB        | 00:00:00.188882 | 00:00:00.213897 | 00:00:01.211354
```

And in **time**, from the replica:

```bash
db2 -c "SELECT pg_is_wal_replay_paused(),
               pg_size_pretty(pg_wal_lsn_diff(pg_last_wal_receive_lsn(), pg_last_wal_replay_lsn())) AS replay_behind,
               now() - pg_last_xact_replay_timestamp() AS replay_age"
```

```
 pg_is_wal_replay_paused | replay_behind |   replay_age
-------------------------+---------------+-----------------
 t                       | 33 MB         | 00:00:12.309109
```

The byte columns tell you **where** the lag is:

| Lag in… | Means | Usual cause |
|---|---|---|
| `not_sent` | The primary can't send fast enough | Network bandwidth, a slow or distant link |
| `not_flushed` | The replica receives but can't write fast enough | Slow disk on the replica |
| `not_replayed` | WAL is on the replica but not applied | Replay is single-threaded and can't keep up, or it's **blocked by a query** (section 8.2) or paused |

### 8.2 Two lag numbers that lie

Look again at the output above. Replay had been paused for 12 seconds and was 33 MB behind, but **`replay_lag` said 1.2 seconds**. The `*_lag` columns are measured when the replica reports progress. While replay is stuck, nothing new gets measured, and the column shows an old value. **Bytes don't lie: alert on bytes, and use `*_lag` only as a rough guide.**

Resume, wait half a minute with no writes, and measure again:

```bash
db2 -c "SELECT pg_wal_replay_resume()"
sleep 30
db2 -c "SELECT pg_size_pretty(pg_wal_lsn_diff(pg_last_wal_receive_lsn(), pg_last_wal_replay_lsn())) AS replay_behind,
               now() - pg_last_xact_replay_timestamp() AS replay_age"
```

```
 replay_behind |   replay_age
---------------+-----------------
 0 bytes       | 00:00:38.086383
```

Now the replica is fully caught up (0 bytes), but `replay_age` says **38 seconds**. `pg_last_xact_replay_timestamp()` is the commit time of the last **replayed transaction**. If nobody commits anything on the primary, it gets older and older. A monitoring check built on it alone pages someone at 3 AM every quiet night. The fix: count as 0 when there is nothing left to replay:

```sql
SELECT CASE WHEN pg_last_wal_receive_lsn() = pg_last_wal_replay_lsn() THEN interval '0'
            ELSE now() - pg_last_xact_replay_timestamp() END AS replay_lag;
```

Section 14.5's health check and section 12's `db.js` both use this form.

---

## 9. Query conflicts: when replay and a report collide

### 9.1 A report gets cancelled

On the primary, `VACUUM` waits for every open snapshot before removing dead rows (Lesson 11.6). But the primary doesn't know about snapshots **on the replica**. So `VACUUM` on the primary can remove row versions that a report on the replica still needs, and when that WAL record arrives, the replica must choose: **wait** (replication lag grows) or **cancel the query**.

A 60-second month-end report on the replica (`pg_sleep(60)` stands in for a slow query):

```bash
db2 -c '\timing on' -c "SELECT count(*) AS orders, sum(total) AS revenue, pg_sleep(60)
                        FROM shop.orders WHERE created_at >= now() - interval '30 days'" &
sleep 3
db1 -c "DELETE FROM shop.orders WHERE created_at < now() - interval '360 days'" -c "VACUUM shop.orders"
wait
```

```
DELETE 6845
VACUUM
ERROR:  canceling statement due to conflict with recovery
DETAIL:  User query might have needed to see row versions that must be removed.
Time: 33996.297 ms (00:33.996)
```

34 seconds: the 3-second head start, then replay waited **`max_standby_streaming_delay`** (30 s by default) for the report to finish, gave up, and cancelled it. Each replica counts these cancellations:

```bash
db2 -c "SELECT datname, confl_snapshot, confl_lock, confl_bufferpin, confl_deadlock
        FROM pg_stat_database_conflicts WHERE datname = 'shopnest_dev'"
```

```
   datname    | confl_snapshot | confl_lock | confl_bufferpin | confl_deadlock
--------------+----------------+------------+-----------------+----------------
 shopnest_dev |              1 |          0 |               0 |              0
```

### 9.2 DDL on the primary freezes the table on the replica

`ALTER TABLE`, `DROP`, `TRUNCATE` and `VACUUM` shrinking a table's file take an `ACCESS EXCLUSIVE` lock (Lesson 11.3). The replica must take the same lock while it replays that record. A report that holds even a read lock on the table blocks it:

```bash
db2 -c "BEGIN" -c "SELECT count(*) FROM shop.customers" -c "SELECT pg_sleep(45)" &     # a report, in a transaction
sleep 3
db1 -c "ALTER TABLE shop.customers ADD COLUMN birthday date"                         # a 7 ms migration on db1
sleep 3
db2 -c '\timing on' -c "SELECT count(*) FROM shop.customers WHERE birthday IS NULL"  # any other query on db2
wait
```

```
 count
-------
 20001

Time: 26918.202 ms (00:26.918)
```

A one-row `SELECT` took **27 seconds**. Replay was waiting for the report's lock, and every new query on `shop.customers` queued behind replay. After 30 s the report was cancelled (`DETAIL: User was holding a relation lock for too long.`), replay applied the `ALTER TABLE`, and the queue moved. A migration that took 7 ms on the primary froze the table on the replica for half a minute, and **all replication** stopped meanwhile: replay is one process, applying WAL in order. That's one more reason for Lesson 12.4's short `lock_timeout` migrations.

### 9.3 The choices

| Setting (on the **replica**) | Effect | Cost |
|---|---|---|
| `max_standby_streaming_delay = 30s` (default) | Replay waits up to 30 s for conflicting queries, then cancels them | Reports over ~30 s can be cancelled if `VACUUM` runs on their tables |
| `max_standby_streaming_delay = -1` | Replay waits forever, never cancels | The replica falls **arbitrarily far behind** while a report runs. Fine for a reports-only replica, bad for one the app reads from |
| **`hot_standby_feedback = on`** | The replica tells the primary its oldest snapshot, so `VACUUM` on the primary keeps those rows | **Bloat on the primary**, as if the report ran there (Lesson 11.6). Doesn't help with lock conflicts (9.2) |

With feedback on, the same report and the same `DELETE` + `VACUUM`:

```bash
db2 -c "ALTER SYSTEM SET hot_standby_feedback = on" -c "SELECT pg_reload_conf()"
# … same report as in 9.1, and the same DELETE on db1, then:
db1 -c "VACUUM (VERBOSE) shop.orders" 2>&1 | grep -E "tuples:|removable cutoff"
db1 -c "SELECT slot_name, active, xmin FROM pg_replication_slots"
```

```
tuples: 0 removed, 575333 remain, 6845 are dead but not yet removable
removable cutoff: 815, which was 2 XIDs old when operation ended

 slot_name | active | xmin
-----------+--------+------
 db2       | t      |  818
```

```
 orders |  revenue   | pg_sleep
--------+------------+----------
  41100 | 6368775.17 |
Time: 60036.112 ms (01:00.036)
```

The report finished. The price: `6845 are dead but not yet removable` on the primary until it did. The replica's oldest snapshot appears as the slot's **`xmin`** in `pg_replication_slots` (when a replica uses a slot; without one, it's `backend_xmin` in `pg_stat_replication`). Lesson 11.6's bloat checklist looks there.

**ShopNest's choice:** `hot_standby_feedback = on` on `db2`. The bloat it causes is limited by `report_user`'s 2-minute `statement_timeout` from Lesson 13.1, which replicates with the role, and by `shopnest_web`'s 5 seconds. A long report can't hold `VACUUM` back for more than 2 minutes. If analysts one day need hour-long queries, give them a **separate** replica with `max_standby_streaming_delay = -1` and no feedback, which may fall behind without hurting anyone else.

---

## 10. Slots: when the replica is down

### 10.1 The primary keeps WAL for it

Stop the replica (a crash, a maintenance window, a full disk), and keep writing:

```bash
docker stop lab143r
db1 -c "UPDATE shop.orders SET total = total" -c "CHECKPOINT" \
    -c "UPDATE shop.orders SET total = total" -c "CHECKPOINT"
db1 -c "SELECT slot_name, active, wal_status,
               pg_size_pretty(pg_wal_lsn_diff(pg_current_wal_lsn(), restart_lsn)) AS retained,
               pg_size_pretty(safe_wal_size) AS safe_wal_size
        FROM pg_replication_slots"
docker exec lab143p du -sh /var/lib/postgresql/18/docker/pg_wal
```

```
 slot_name | active | wal_status | retained | safe_wal_size
-----------+--------+------------+----------+---------------
 db2       | f      | reserved   | 338 MB   |

353M	/var/lib/postgresql/18/docker/pg_wal
```

Checkpoints normally recycle old WAL. The inactive slot stops that: `db2` will need it all when it comes back. That's the point of the slot. It's also the risk: a replica that's **gone for good** (deleted VM, forgotten test server) makes the primary keep WAL **forever**, until its disk is full and it stops (Lesson 11.7).

### 10.2 `max_slot_wal_keep_size`: a limit

```bash
db1 -c "ALTER SYSTEM SET max_slot_wal_keep_size = '128MB'" -c "SELECT pg_reload_conf()"
db1 -c "SELECT slot_name, wal_status, pg_size_pretty(safe_wal_size) AS safe_wal_size FROM pg_replication_slots"
db1 -c "CHECKPOINT"
db1 -c "SELECT slot_name, active, wal_status, invalidation_reason FROM pg_replication_slots"
```

```
 slot_name | wal_status | safe_wal_size
-----------+------------+---------------
 db2       | unreserved | -199 MB

 slot_name | active | wal_status | invalidation_reason
-----------+--------+------------+---------------------
 db2       | f      | lost       | wal_removed
```

```
LOG:  invalidating obsolete replication slot "db2"
DETAIL:  The slot's restart_lsn 0/10497CE8 exceeds the limit by 213287704 bytes.
HINT:  You might need to increase "max_slot_wal_keep_size".
```

| `wal_status` | Meaning |
|---|---|
| `reserved` | Normal. The WAL the slot needs is within `max_wal_size` |
| `extended` | Beyond `max_wal_size`, but still kept |
| `unreserved` | Past `max_slot_wal_keep_size`: will be removed at the next checkpoint. `safe_wal_size` < 0 |
| `lost` | Removed. The slot is invalidated and useless |

The primary is safe. The replica isn't:

```bash
docker start lab143r && sleep 8 && docker logs lab143r 2>&1 | tail -3
```

```
FATAL:  could not start WAL streaming: ERROR:  can no longer access replication slot "db2"
	DETAIL:  This replication slot has been invalidated due to "wal_removed".
LOG:  waiting for WAL to become available at 0/10002000
```

It retries every 5 seconds, forever. It still answers queries, with data that's **getting older**, which is why monitoring has to check that replicas are streaming, not just up.

### 10.3 Rebuilding a replica

A replica that has lost its WAL is rebuilt from scratch: drop the slot, wipe the replica's data, clone again. (`-C` creates the slot this time.)

```bash
docker rm -f lab143r && docker volume rm lab143r_data
db1 -c "SELECT pg_drop_replication_slot('db2')"
docker volume create lab143r_data
docker run --rm --user postgres --network lab143net --ip 10.14.3.6 \
       -v lab143r_data:/var/lib/postgresql postgres:18 sh -c '
  echo "db1.shopnest.internal:5432:replication:shopnest_replicator:repl_pw" > ~/.pgpass && chmod 600 ~/.pgpass
  pg_basebackup -d "host=db1.shopnest.internal user=shopnest_replicator application_name=db2" \
                -D "$PGDATA" -R -C -S db2 -X stream -c fast && cat "$PGDATA/postgresql.auto.conf"'
docker run -d --name lab143r --network lab143net --ip 10.14.3.6 \
       --network-alias db2.shopnest.internal -v lab143r_data:/var/lib/postgresql postgres:18
```

```
# Do not edit this file manually!
# It will be overwritten by the ALTER SYSTEM command.
max_slot_wal_keep_size = '128MB'
primary_conninfo = 'user=shopnest_replicator passfile=''/var/lib/postgresql/.pgpass'' … application_name=db2 …'
primary_slot_name = 'db2'
```

Notice `max_slot_wal_keep_size = '128MB'`: the primary's `ALTER SYSTEM` settings came along in the copy (section 7.2). Harmless here, since the setting only matters on a primary, but check `postgresql.auto.conf` on a new replica for settings you don't want there.

For the 54 MB lab database that took seconds. For a 2 TB database it takes hours of network and disk, so size the limit generously: **ShopNest uses `max_slot_wal_keep_size = '20GB'`**, enough for a replica to be down for a day, and well below the free space on `db1`'s disk.

### 10.4 The archive as a safety net

Since Lesson 14.2, the primary also archives every WAL segment to the pgBackRest repository. A replica can fetch WAL from there when streaming can't give it what it needs. On the replica:

```
restore_command = 'pgbackrest --stanza=shopnest archive-get %f "%p"'
```

With that, a replica whose slot was lost catches up from the archive and then switches back to streaming, with no rebuild. It needs pgBackRest installed on the replica with read access to the repository (`/var/backups/shopnest/pgbackrest`, Lesson 14.2), and the repository's encryption passphrase.

Leave the replica's `archive_mode` at the default `off`. The primary already archives every segment. (`archive_mode = always` makes a standby archive what it receives as well. It's for setups that want the archive fed from the standby's side too, and with pgBackRest that needs extra configuration.)

| Way to keep WAL for a replica | Good | Bad |
|---|---|---|
| **Slot** | Exactly the WAL the replica needs, no guessing | An abandoned slot fills the primary's disk. Always set `max_slot_wal_keep_size` |
| `wal_keep_size = '2GB'` | Simple, fixed size | A replica down longer than 2 GB of WAL is lost anyway |
| **`restore_command`** from the archive | Unlimited history, no extra disk on the primary | Needs the archive to be reachable; catching up is slower |

ShopNest uses a slot (with a limit) **and** `restore_command`. PostgreSQL 18 also has `idle_replication_slot_timeout`, which invalidates slots unused for a set time. Lesson 14.4 uses it for logical slots.

---

## 11. Synchronous replication

### 11.1 What "committed" means

With asynchronous replication, `COMMIT` returns as soon as the WAL is flushed **on the primary**. If the primary's disk dies one millisecond later, the last transactions never reached the replica. They're lost, even though the customer saw "Order confirmed". **Synchronous** replication makes `COMMIT` also wait for a replica.

Name the replicas that must confirm, on the primary:

```bash
db1 -c "ALTER SYSTEM SET synchronous_standby_names = 'db2'" -c "SELECT pg_reload_conf()"
db1 -c "SELECT application_name, sync_priority, sync_state FROM pg_stat_replication"
```

```
 application_name | sync_priority | sync_state
------------------+---------------+------------
 db2              |             1 | sync
```

The name is the replica's `application_name` from `primary_conninfo`. That's why section 5 set it. Then `synchronous_commit`, which can be set **per transaction**, chooses what the commit waits for:

| `synchronous_commit` | `COMMIT` returns when the WAL is… | A primary crash loses… | Replica reads see the commit? |
|---|---|---|---|
| `off` | in the primary's WAL buffers (not even flushed: Lesson 11.7) | Up to ~0.6 s of commits | No guarantee |
| `local` | flushed on the primary | Commits not yet streamed | No guarantee |
| `remote_write` | …and written (not flushed) on the replica | Only if **both** servers' OS crash | No guarantee |
| **`on`** (default) | …and **flushed** on the replica | Nothing | No guarantee |
| `remote_apply` | …and **replayed** on the replica | Nothing | **Yes** |

Without `synchronous_standby_names`, all levels above `local` behave like `local`.

### 11.2 What it costs

Each synchronous commit waits for **one network round trip** to the replica. In the lab both containers are on one machine, so to see the cost add 100 ms of delay to the replica's network, the way a replica in another region would be (`tc netem`, in a helper container that shares the replica's network):

```bash
docker run --rm --net container:lab143r --cap-add NET_ADMIN nicolaka/netshoot tc qdisc add dev eth0 root netem delay 100ms
docker exec lab143p sh -c 'echo "INSERT INTO t VALUES (1);" > /tmp/ins.sql'
db1 -c "CREATE TABLE public.t (id int)"
for mode in local on remote_write remote_apply; do
  echo "$mode: $(docker exec -e PGOPTIONS="-c synchronous_commit=$mode" lab143p \
         pgbench -U postgres -n -c 1 -t 30 -f /tmp/ins.sql shopnest_dev | grep 'latency average')"
done
```

```
local: latency average = 32.390 ms
on: latency average = 115.585 ms
remote_write: latency average = 108.940 ms
remote_apply: latency average = 169.669 ms
```

The lab's disk is shared with other containers, so even a local commit takes ~30 ms, and the numbers are noisy. The pattern isn't: every synchronous level adds about one round trip to **every commit**, and `remote_apply` adds the replica's replay time on top. Inside one data center a round trip is well under 1 ms. To another region it's 30–100 ms. (`docker run --rm --net container:lab143r --cap-add NET_ADMIN nicolaka/netshoot tc qdisc del dev eth0 root` removes the delay.)

### 11.3 The real danger: the replica goes away

```bash
docker stop lab143r
db1 -c "INSERT INTO shop.orders (customer_id, total) VALUES (20001, 19.99) RETURNING id" &
sleep 5
db1 -c "SELECT pid, wait_event_type, wait_event, now() - query_start AS waiting, query
        FROM pg_stat_activity WHERE wait_event = 'SyncRep'"
```

```
 pid | wait_event_type | wait_event |     waiting     |                                      query
-----+-----------------+------------+-----------------+---------------------------------------------------------------------------------
 596 | IPC             | SyncRep    | 00:00:04.995517 | INSERT INTO shop.orders (customer_id, total) VALUES (20001, 19.99) RETURNING id
```

The `INSERT` is done, but its `COMMIT` waits for `db2`, which is gone. It will wait **forever**: `statement_timeout` doesn't apply to this wait. Every checkout in the shop now hangs. Cancelling it:

```bash
db1 -c "SELECT pg_cancel_backend(596)"
```

```
WARNING:  canceling wait for synchronous replication due to user request
DETAIL:  The transaction has already committed locally, but might not have been replicated to the standby.
   id
--------
 500002
INSERT 0 1
```

Read the `DETAIL` carefully: the order **is committed** on the primary. Cancelling the wait doesn't undo it, and an app that treated the error as "order failed" and retried would create a duplicate.

With **one** synchronous replica, the primary is only as available as that replica. Use synchronous replication with at least **two** replicas and a quorum:

```sql
ALTER SYSTEM SET synchronous_standby_names = 'ANY 1 (db2, db3)';   -- wait for whichever answers first
```

```
 application_name | sync_priority | sync_state
------------------+---------------+------------
 db2              |             1 | quorum
```

With `db3` not even built yet, commits still succeeded at once: `db2` was enough.

**ShopNest's choice: asynchronous**, `synchronous_standby_names` stays empty. With one replica, synchronous replication would turn every replica restart into a checkout outage. If `db1` is lost, the async replica has everything but the last few milliseconds, and the WAL archive (Lesson 14.2) is a second line at most `archive_timeout` (60 s) behind (section 13.2). Lesson 14.5 revisits this with three servers and Patroni.

```bash
db1 -c "ALTER SYSTEM RESET synchronous_standby_names" -c "SELECT pg_reload_conf()"
docker start lab143r
```

---

## 12. Sending reads to the replica

### 12.1 In the connection string: `target_session_attrs`

libpq (psql, and every driver built on it) accepts **several hosts** and tries them in order. `target_session_attrs` says which kind of server you want:

```bash
for tsa in any read-write read-only primary standby prefer-standby; do
  echo "$tsa: $(docker run --rm --network lab143net --ip 10.14.3.20 postgres:18 psql \
    "host=db1.shopnest.internal,db2.shopnest.internal dbname=shopnest_dev user=report_user password=report_pw target_session_attrs=$tsa" \
    -Atc "SELECT inet_server_addr() || ' in_recovery=' || pg_is_in_recovery()")"
done
```

```
any: 10.14.3.5/32 in_recovery=false
read-write: 10.14.3.5/32 in_recovery=false
read-only: 10.14.3.6/32 in_recovery=true
primary: 10.14.3.5/32 in_recovery=false
standby: 10.14.3.6/32 in_recovery=true
prefer-standby: 10.14.3.6/32 in_recovery=true
```

| `target_session_attrs` | Connects to | Use for |
|---|---|---|
| `any` (default) | The first host that answers | |
| `read-write` / `primary` | The primary, wherever it is | Writes. After a failover (Lesson 14.5) it finds the new primary by itself |
| `read-only` / `standby` | A replica, or fail | |
| **`prefer-standby`** | A replica if one is up, else the primary | **Reports** |

With the replica stopped, `prefer-standby` falls back to the primary:

```bash
docker stop lab143r
docker run --rm --network lab143net --ip 10.14.3.20 postgres:18 psql \
  "host=10.14.3.6,10.14.3.5 dbname=shopnest_dev user=report_user password=report_pw target_session_attrs=prefer-standby connect_timeout=5" \
  -Atc "SELECT inet_server_addr() || ' in_recovery=' || pg_is_in_recovery()"
docker start lab143r
```

```
10.14.3.5/32 in_recovery=false
```

So the analysts' `~/.pg_service.conf` entry (Lesson 13.3) becomes:

```ini
[shopnest_reports]
host=db2.shopnest.internal,db1.shopnest.internal
target_session_attrs=prefer-standby
connect_timeout=5
dbname=shopnest_dev
user=report_user
sslmode=verify-full
sslrootcert=/etc/shopnest/ca.crt
```

Their tools (psql, DBeaver, Metabase) use libpq or JDBC, which has the same feature (`targetServerType=preferSecondary`).

### 12.2 The read-your-writes trap

node-postgres doesn't support multiple hosts, so the API uses **two pools**. Before writing the routing code, look at what happens in the simplest version, "writes to the primary, reads to the replica", with a **healthy** replica:

```js
// stale.mjs: checkout, then show the order (the "Thank you" page)
let stale = 0;
for (let i = 0; i < 100; i++) {
  const { rows: [o] } = await pool.query(
    'INSERT INTO shop.orders (customer_id, total) VALUES (20001, 1.00) RETURNING id');
  const { rows } = await replicaPool.query('SELECT 1 FROM shop.orders WHERE id = $1', [o.id]);
  if (rows.length === 0) stale++;
}
console.log(`order missing on the replica right after checkout: ${stale} of 100`);
```

```
order missing on the replica right after checkout: 99 of 100
```

The replica was **0 bytes behind** the whole time, by every measure in section 8. But "behind" is measured in milliseconds, and the next request comes in less than a millisecond. Asynchronous replication means **you never read your own write from a replica straight away**. Every read that follows a write by the same user has to know about this.

### 12.3 `db.js`: two pools, a lag check, and read-your-writes

```js
// db.js (API server): the primary for writes, the replica for reads that may be a little stale (Lesson 14.3)
import fs from 'node:fs';
import pg from 'pg';

const common = {
  password: fs.readFileSync('/run/secrets/shopnest_web_pw', 'utf8').trim(),
  ssl: { ca: fs.readFileSync('/etc/shopnest/ca.crt', 'utf8') },     // Lesson 13.3
};
export const pool = new pg.Pool({ connectionString: process.env.DATABASE_URL, ...common });                // db1
export const replicaPool = new pg.Pool({ connectionString: process.env.DATABASE_REPLICA_URL, ...common }); // db2

const MAX_LAG_SECONDS = 10;
let replicaOk = false;

// Every 5 s: is the replica up, and how far behind is it?
// 0 when it has replayed everything it received, so a quiet night doesn't look like lag (section 8.2).
async function checkReplica() {
  try {
    const { rows } = await replicaPool.query(`
      SELECT CASE WHEN pg_last_wal_receive_lsn() = pg_last_wal_replay_lsn() THEN 0
                  ELSE extract(epoch FROM now() - pg_last_xact_replay_timestamp()) END AS lag`);
    replicaOk = Number(rows[0].lag) <= MAX_LAG_SECONDS;
  } catch {
    replicaOk = false;                       // replica down or restarting: everything goes to the primary
  }
}
await checkReplica();
setInterval(checkReplica, 5000).unref();

// Reads that may be a few seconds old: product listings, search, reports.
export function readQuery(text, values) {
  return (replicaOk ? replicaPool : pool).query(text, values);
}

// After a write, remember the primary's WAL position (keep it in the user's session) …
export async function currentLsn(client = pool) {
  const { rows } = await client.query('SELECT pg_current_wal_lsn()::text AS lsn');
  return rows[0].lsn;
}

// … and read from the replica only once it has replayed that far ("read your writes").
export async function readAfter(lsn, text, values) {
  if (replicaOk && lsn) {
    const r = await replicaPool.connect();
    try {
      const { rows } = await r.query('SELECT pg_last_wal_replay_lsn() >= $1::pg_lsn AS caught_up', [lsn]);
      if (rows[0].caught_up) return await r.query(text, values);
    } finally {
      r.release();
    }
  }
  return pool.query(text, values);
}
```

```
# .env (no passwords: those are in /run/secrets, Lesson 13.3)
DATABASE_URL=postgresql://shopnest_web@db1.shopnest.internal:5432/shopnest_dev
DATABASE_REPLICA_URL=postgresql://shopnest_web@db2.shopnest.internal:5432/shopnest_dev
```

`shopnest_web` needs no new grants or `pg_hba.conf` lines on `db2`: the role arrived by replication, and `ops/pg_hba.conf` is installed on both servers (section 7.2).

A test: a checkout (write), then `readAfter(lsn)` for the order page, then `readQuery` for a listing, in four replica states (the lab ran without TLS):

| Replica | Checkout, then `readAfter(lsn)` | `readQuery` a moment later |
|---|---|---|
| Healthy | **Primary**: the replica hadn't replayed the commit yet, 1 ms later. Order shown ✅ | Replica, order shown |
| Replay paused just now | Primary, order shown ✅ | Replica, **without the new order** (stale but under 10 s, accepted) |
| Paused for over 10 s | Primary ✅ | Primary (`replicaOk = false`) |
| Down | Primary ✅ | Primary |

Which call each page uses:

| Page / job | Use | Why |
|---|---|---|
| Checkout, cart changes, any write | `pool` | Writes go to the primary |
| "Thank you", "My orders" right after an order | `readAfter(session.lsn, …)` | The user must see their own write |
| Product listing, search, category pages | `readQuery` | A price 1 s old is fine |
| Stock check before taking an order | `pool` (in the checkout transaction) | Must be exact (Lesson 11.2) |
| Analysts' reports | Their own `prefer-standby` connection | Never on the API's pools |

A simpler alternative to `readAfter`: after any write, send that user's reads to the primary for the next few seconds (a timestamp in the session). It's cruder, but it needs no LSN.

---

## 13. Losing data, losing the primary

### 13.1 A replica is not a backup

```bash
db1 -c "SELECT count(*) FROM shop.orders"
db1 -c '\timing on' -c "TRUNCATE shop.orders CASCADE"
sleep 1
db2 -c "SELECT count(*) FROM shop.orders"
```

```
 count
--------
 486517

TRUNCATE TABLE
Time: 22.926 ms

 count
-------
     0
```

The replica copies **mistakes** as faithfully as anything else, within milliseconds: a bad `DELETE`, a dropped table, an SQL injection (Lesson 13.4), a migration with a bug. A replica protects you from **losing a server**. It doesn't protect you from **losing data**. For that you need backups you can restore **to a point in time before the mistake**: that's Lesson 14.2's PITR.

There's a middle ground, a **delayed replica**, which replays WAL only after a fixed delay:

```
recovery_min_apply_delay = '1h'      # on the replica
```

It receives WAL at once (so nothing is lost) but applies it an hour late. If someone drops a table, you have an hour to pause replay on the delayed replica and copy the table out. It's a useful extra, but it doesn't replace PITR: an hour is short, and you might notice too late. Exercise Q1 tries it.

### 13.2 Losing the primary: promotion

The other side of the story: `db1`'s disk dies. With only the WAL archive, Lesson 14.2 restores the last backup and replays the archive, which takes hours, and loses up to `archive_timeout` (60 s) of orders. With a replica, the data is already there, milliseconds behind. Turning it into the primary is called **promotion**:

```bash
db2 -c "SELECT pg_is_in_recovery(), timeline_id FROM pg_control_checkpoint()"
db2 -c '\timing on' -c "SELECT pg_promote()"
docker logs lab143r 2>&1 | grep -E "redo done|last completed|timeline|ready"
```

```
 pg_is_in_recovery | timeline_id
-------------------+-------------
 t                 |           1

 pg_promote
------------
 t
Time: 100.661 ms

LOG:  redo done at 0/300EF28 …
LOG:  last completed transaction was at log time 2026-12-17 17:37:35.622423+00
LOG:  selected new timeline ID: 2
LOG:  database system is ready to accept connections
```

A tenth of a second. `db2` replayed what it had, removed `standby.signal`, and now accepts writes. Like the recovered copy in Lesson 14.2 (section 5.4), it started **timeline 2**: its WAL files are now named `00000002…`, and `00000002.history` records where it branched off from timeline 1:

```bash
db2 -c "SELECT pg_walfile_name(pg_current_wal_lsn())"
docker exec lab143r cat /var/lib/postgresql/18/docker/pg_wal/00000002.history
```

```
 000000020000000000000003

1	0/300EFE0	no recovery target specified
```

The timeline keeps the two histories apart in the WAL archive. Something else doesn't: in this lab, `db1` isn't dead. Nothing told it about the promotion, and nothing stops the app from writing to it:

```bash
db2 -c "INSERT INTO shop.orders (total) VALUES (20) RETURNING id"
db1 -c "INSERT INTO shop.orders (total) VALUES (30) RETURNING id"
```

```
  id
------
 1001

  id
------
 1001
```

Two primaries, two different orders numbered 1001. That's a **split brain**: from here, the two databases disagree, and no tool merges them automatically. The old primary can't simply become a replica of the new one either: its timeline-1 history has writes the new primary never saw (it needs `pg_rewind` or a rebuild).

So promotion itself is one function call, and the hard part is everything around it: being sure the old primary is really gone (or **fencing** it off), moving the app's connections, and rebuilding the old primary as a replica. Doing that by hand at 3 AM goes wrong. That's what Lesson 14.5 automates with Patroni.

| Setup | If `db1` is lost, ShopNest loses… | Back in… |
|---|---|---|
| Archive only (Lesson 14.2) | Up to ~60 s of orders (`archive_timeout`) | Hours: restore + replay |
| Async replica | The last few milliseconds of commits (what `db2` hadn't received) | Seconds to minutes: promote, move the app |
| Sync replica (`synchronous_commit = on`) | Nothing that was confirmed to a customer | Same |

---

## 14. Apply it to ShopNest

### 14.1 `ops/replication.sql`

Run once on the primary, as `postgres`, like `ops/roles.sql`:

```sql
-- ops/replication.sql
-- Streaming replication, primary side (Lesson 14.3). Run as a superuser on the PRIMARY:
--   psql -U postgres -d postgres -v ON_ERROR_STOP=1 -v repl_pw="$REPL_PW" -f ops/replication.sql
-- Also needs a "replication" line in pg_hba.conf for each replica (ops/pg_hba.conf).

-- 1. The role replicas log in as. REPLICATION lets it stream WAL; it can't read tables.
SELECT 'CREATE ROLE shopnest_replicator WITH LOGIN REPLICATION'
WHERE  NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'shopnest_replicator') \gexec
ALTER ROLE shopnest_replicator PASSWORD :'repl_pw';

-- 2. One physical slot per replica, named after it: the primary keeps WAL until db2 has it.
SELECT pg_create_physical_replication_slot('db2')
WHERE  NOT EXISTS (SELECT FROM pg_replication_slots WHERE slot_name = 'db2');

-- 3. …but never more than this. Past it, the slot is invalidated and db2 must be rebuilt,
--    which beats the primary's disk filling up (Lesson 11.7).
ALTER SYSTEM SET max_slot_wal_keep_size = '20GB';
SELECT pg_reload_conf();
```

The script can run again safely: the role and slot are only created if missing, and the password is reset to the current one.

### 14.2 `ops/pg_hba.conf`

Add the replication line to Lesson 13.3's file, **above** the catch-all `reject` lines. `db2` is at `10.13.3.6` in that file's network plan:

```
# Replication: db2 streams WAL as shopnest_replicator. "all" above doesn't match replication connections.
hostssl   replication    shopnest_replicator 10.13.3.6/32       scram-sha-256
```

Install the same file on **both** servers (section 7.2). On `db2` the line does nothing today. But when Lesson 14.5 promotes `db2` to primary, `db1` will need to replicate from it, and you'll add `db1`'s line for that.

### 14.3 `ops/replica/init_replica.sh`

For the dev environment, a replica that sets itself up the first time it starts:

```bash
#!/bin/sh
# ops/replica/init_replica.sh: entrypoint for a streaming replica (Lesson 14.3).
# First start (empty volume): clone the primary with pg_basebackup. Every start: run as a standby.
# Needs: PRIMARY_HOST, REPLICA_NAME (= its slot name), the secret /run/secrets/pg_replicator_pw.
set -eu
if [ ! -s "$PGDATA/PG_VERSION" ]; then
  pgpass=/var/lib/postgresql/.pgpass                        # postgres's ~/.pgpass, on the volume
  printf '%s:5432:replication:shopnest_replicator:%s\n' \
         "$PRIMARY_HOST" "$(cat /run/secrets/pg_replicator_pw)" > "$pgpass"
  chown postgres:postgres "$pgpass" && chmod 600 "$pgpass"
  echo "init_replica: cloning $PRIMARY_HOST into $PGDATA"
  gosu postgres pg_basebackup -D "$PGDATA" -R -S "$REPLICA_NAME" -X stream -c fast \
       -d "host=$PRIMARY_HOST user=shopnest_replicator application_name=$REPLICA_NAME"
fi
exec docker-entrypoint.sh postgres "$@"                     # sees PG_VERSION, so no initdb
```

```bash
chmod +x ops/replica/init_replica.sh
```

It starts as root so it can read the secret file (mounted with your file's owner and mode `0600`), then runs `pg_basebackup` as `postgres` with `gosu`, which the image includes. The image's own entrypoint then drops to `postgres` for the server.

### 14.4 `compose.yaml`

Add a `db-replica` service and its volume to Lesson 13.3's file. It's in a **profile**, so a plain `docker compose up -d` still starts only the primary:

```yaml
services:
  db:
    # … unchanged from Lesson 13.3 …

  db-replica:
    image: postgres:18
    container_name: shopnest-db-replica
    profiles: [replica]                                  # docker compose --profile replica up -d
    restart: unless-stopped
    depends_on:
      db:
        condition: service_healthy
    entrypoint: ["/ops/init_replica.sh"]
    command: ["-c", "hot_standby_feedback=on"]           # section 9.3
    environment:
      PRIMARY_HOST: db                                   # the primary's service name
      REPLICA_NAME: db2                                  # application_name and slot name
      TZ: UTC
    secrets:
      - pg_replicator_pw
    ports:
      - "127.0.0.1:5433:5432"                            # the replica on 5433, the primary stays on 5432
    volumes:
      - shopnest_replica_pgdata:/var/lib/postgresql
      - ./ops/replica/init_replica.sh:/ops/init_replica.sh:ro,Z
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U postgres"]
      interval: 5s
      timeout: 3s
      retries: 30

secrets:
  pg_superuser_pw:
    file: ./secrets/pg_superuser_pw.txt
  pg_replicator_pw:
    file: ./secrets/pg_replicator_pw.txt

volumes:
  shopnest_pgdata:
  shopnest_replica_pgdata:
```

`hot_standby_feedback` is on the command line rather than set with `ALTER SYSTEM` on the replica, because a rebuild replaces the replica's `postgresql.auto.conf` with the primary's (section 10.3).

Set it up, in order: the password, the primary's `pg_hba.conf` line, the role and slot, then the replica:

```bash
openssl rand -base64 24 > secrets/pg_replicator_pw.txt && chmod 600 secrets/pg_replicator_pw.txt

# dev pg_hba.conf: the Docker default has no replication line for other containers.
# "samenet" = any address on the server's own subnets (the compose network).
docker compose exec db sh -c 'echo "host    replication     shopnest_replicator samenet     scram-sha-256" >> "$PGDATA/pg_hba.conf"'

docker compose exec -T db psql -U postgres -v ON_ERROR_STOP=1 \
       -v repl_pw="$(cat secrets/pg_replicator_pw.txt)" -f - < ops/replication.sql
docker compose --profile replica up -d --wait
docker logs shopnest-db-replica 2>&1 | grep -E "init_replica|ready|streaming"
docker compose exec db psql -U postgres -c "SELECT application_name, client_addr, state, sync_state FROM pg_stat_replication"
```

```
init_replica: cloning db into /var/lib/postgresql/18/docker
LOG:  database system is ready to accept read-only connections
LOG:  started streaming WAL from primary at 0/3000000 on timeline 1

 application_name | client_addr |   state   | sync_state
------------------+-------------+-----------+------------
 db2              | 172.19.0.3  | streaming | async
```

Appending the `samenet` line **after** the catch-all `host all all all scram-sha-256` is fine here, because that catch-all never matches replication connections anyway. Restarts (`docker compose --profile replica restart db-replica`) skip the clone and resume streaming. To rebuild: `docker compose --profile replica rm -sf db-replica && docker volume rm <project>_shopnest_replica_pgdata`, then drop and recreate the slot (section 10.3) and run `up` again.

Your API in dev: `DATABASE_REPLICA_URL=postgresql://shopnest_web@localhost:5433/shopnest_dev`. Without the profile, point it at the primary (port 5432). `db.js` works the same way, it just never sees a lag.

### 14.5 `ops/replication_health.sql`

One script for both servers. It checks `pg_is_in_recovery()` and shows the right views:

```sql
-- ops/replication_health.sql
-- Replication health (Lesson 14.3). Run on the primary OR a replica, as a member of pg_monitor:
--   psql -h db1.shopnest.internal -U dba_rahim -d shopnest_dev -f ops/replication_health.sql
SELECT pg_is_in_recovery() AS is_replica \gset
\if :is_replica
\echo '== replica: receiving and replaying'
SELECT status, sender_host, slot_name,
       pg_size_pretty(pg_wal_lsn_diff(pg_last_wal_receive_lsn(), pg_last_wal_replay_lsn())) AS replay_behind,
       CASE WHEN pg_last_wal_receive_lsn() = pg_last_wal_replay_lsn() THEN interval '0'
            ELSE now() - pg_last_xact_replay_timestamp() END                              AS replay_lag,
       now() - last_msg_receipt_time                                                       AS last_heard_from_primary
FROM   pg_stat_wal_receiver;
\echo '== replica: queries cancelled by replay, since stats reset'
SELECT datname, confl_snapshot, confl_lock, confl_bufferpin, confl_deadlock
FROM   pg_stat_database_conflicts WHERE datname = current_database();
\else
\echo '== primary: connected replicas'
SELECT application_name, client_addr, state, sync_state,
       pg_size_pretty(pg_wal_lsn_diff(pg_current_wal_lsn(), replay_lsn)) AS replay_behind,
       replay_lag
FROM   pg_stat_replication ORDER BY application_name;
\echo '== primary: replication slots (an inactive slot holds WAL until it is lost)'
SELECT slot_name, slot_type, active, wal_status,
       pg_size_pretty(pg_wal_lsn_diff(pg_current_wal_lsn(), restart_lsn)) AS wal_held,
       pg_size_pretty(safe_wal_size)                                       AS until_lost,
       xmin                                                                AS feedback_xmin
FROM   pg_replication_slots ORDER BY slot_name;
\endif
```

On the lab primary, then the replica:

```
== primary: connected replicas
 application_name | client_addr |   state   | sync_state | replay_behind | replay_lag
------------------+-------------+-----------+------------+---------------+------------
 db2              | 10.14.3.6   | streaming | async      | 0 bytes       |

== primary: replication slots (an inactive slot holds WAL until it is lost)
 slot_name | slot_type | active | wal_status | wal_held | until_lost | feedback_xmin
-----------+-----------+--------+------------+----------+------------+---------------
 db2       | physical  | t      | reserved   | 0 bytes  | 10 GB      |
```

```
== replica: receiving and replaying
  status   |      sender_host      | slot_name | replay_behind | replay_lag | last_heard_from_primary
-----------+-----------------------+-----------+---------------+------------+-------------------------
 streaming | db1.shopnest.internal | db2       | 0 bytes       | 00:00:00   | 00:00:10.875288
```

(`replay_lag` on the primary is empty when there's been nothing to replay recently.) What to alert on, in Lesson 15.3's monitoring:

| Check | Alert when |
|---|---|
| A row per expected replica in `pg_stat_replication` | Missing, or `state` ≠ `streaming`, for over 1 minute |
| `replay_behind` | Over 1 GB, or growing for 5 minutes |
| Slots | `active = f` for over 15 minutes; `wal_status` = `unreserved` or `lost` |
| `last_heard_from_primary` (replica) | Over 1 minute (even with no writes, the primary sends a keepalive well within that: 10.9 s above) |
| `confl_*` (replica) | A rising rate: reports are being cancelled |

### 14.6 Clean up the lab

```bash
docker rm -f lab143p lab143r 2>/dev/null
docker volume rm lab143r_data
docker network rm lab143net
cd .. && rm -rf lab143/
```

---

## 15. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| `host all … ` for the replica in `pg_hba.conf` | `no pg_hba.conf entry for replication connection` | `all` doesn't match replication: use the database name **`replication`** |
| `PGPASSWORD` with `pg_basebackup -R` | The password in plain text in `postgresql.auto.conf`, and in every copy of the replica | `~/.pgpass` with `replication` as the database; `passfile=` in `primary_conninfo` |
| No slot and no `restore_command` | After a long replica outage: `requested WAL segment … has already been removed`, rebuild | A slot, `restore_command` from the archive (Lesson 14.2), or both |
| A slot without `max_slot_wal_keep_size` | A dead replica fills the primary's disk; the primary stops | Always set a limit; alert on inactive slots; drop slots you don't use |
| Alerting on `pg_last_xact_replay_timestamp()` alone | "Lag" alerts every quiet night | Count lag as 0 when received LSN = replayed LSN |
| Alerting on `replay_lag` alone | Shows an old value while replay is stuck | Alert on lag in **bytes** |
| Reading your own write from a replica | "My order disappeared" (99 of 100 times, even with no measurable lag) | Read from the primary, or wait until the replica has replayed the write's LSN |
| Changing `pg_hba.conf` or `ALTER SYSTEM` on the primary only | Works on `db1`, refused or different on `db2` | Config files aren't replicated: install them on every server |
| Long reports on a replica with default settings | `canceling statement due to conflict with recovery` | `hot_standby_feedback = on` with a `statement_timeout`, or a reports replica with `max_standby_streaming_delay = -1` |
| `hot_standby_feedback = on` with no query time limit | Bloat on the **primary** from replica queries | `statement_timeout` on the roles that use the replica |
| DDL on the primary while the replica runs reports | The table on the replica is frozen for up to 30 s, and all replay stops | Short `lock_timeout` migrations (Lesson 12.4), outside report hours |
| One synchronous replica | The primary's commits hang whenever it's down | Async, or `ANY 1 (db2, db3)` with two or more |
| Treating a cancelled sync-rep wait as "not committed" | Duplicate orders on retry | The warning says it **is** committed locally |
| Calling the replica "the backup" | A `DELETE` or `TRUNCATE` is gone everywhere in milliseconds | PITR (Lesson 14.2); a delayed replica as an extra |

---

## 16. Exercises

**Q1.** Turn `db2` into a **delayed replica** with a 30-second delay. Delete a customer on the primary and show that `db2` still has the row 5 seconds later. Which `pg_stat_replication` lag columns grow, and which don't? How would you save the row with an hour's delay in production?

**Q2.** ShopNest adds a second replica, `db3` at `10.14.3.7`. List every step on both `db1` and `db3`. Then make commits wait for **either** replica, and show that with `db3` not yet built, commits still succeed.

**Q3.** The API's product page uses `readQuery`. An admin changes a product's price, reloads the page, and sees the **old** price. Then it's fine a second later. Explain why, and give two fixes.

**Q4.** At 03:10 an alert fires: `db1`'s disk is 85% full, and `pg_wal` is 60 GB. Write the queries you'd run first, and explain what each possible answer means. (Hint: Lesson 11.7 lists three causes; this lesson adds one.)

**Q5.** A nightly job on `db2` fails with `cannot execute SELECT FOR UPDATE in a read-only transaction`. Another report creates temp tables and fails too. Which of the two should move to the primary, and how could the second one be rewritten to stay on the replica?

**Q6.** An analyst moves to a new VPN subnet. A DBA adds the subnet to `pg_hba.conf` on `db1` and reloads. The analyst can now connect to `db1`, but `report_user` on `db2` is still refused, even though `report_user`'s new password (set the same day) works on both. Explain.

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** On the replica (a `sighup` setting, a reload is enough):

```bash
db2 -c "ALTER SYSTEM SET recovery_min_apply_delay = '30s'" -c "SELECT pg_reload_conf()"
db1 -c "INSERT INTO shop.customers (email, full_name) VALUES ('q@mail.com', 'Quorum')"
sleep 35    # let the INSERT itself replay first
db1 -c "DELETE FROM shop.customers WHERE email = 'q@mail.com'"
sleep 5
db2 -c "SELECT id, email FROM shop.customers WHERE email = 'q@mail.com'"
db1 -c "SELECT application_name,
               pg_size_pretty(pg_wal_lsn_diff(pg_current_wal_lsn(), flush_lsn))  AS not_flushed,
               pg_size_pretty(pg_wal_lsn_diff(pg_current_wal_lsn(), replay_lsn)) AS not_replayed
        FROM pg_stat_replication"
```

```
  id   |   email
-------+------------
 20002 | q@mail.com

 application_name | not_flushed | not_replayed
------------------+-------------+--------------
 db2              | 0 bytes     | 96 bytes
```

30 seconds later the row is gone on `db2` too. The WAL is **received and flushed** at once (`not_flushed = 0`, so the delay doesn't risk data); only **replay** waits. The delay applies to commit records, so each transaction becomes visible 30 s after it committed on the primary.

To save the row in production: as soon as you notice, `SELECT pg_wal_replay_pause()` on the delayed replica, so it stops before the `DELETE`. Copy the row out (`\copy (SELECT …) TO 'row.csv'`, or `pg_dump -t` for a whole table), load it into the primary, then `pg_wal_replay_resume()`. Don't put the API's reads on a delayed replica: everything there is an hour old by design. Remove the delay with `ALTER SYSTEM RESET recovery_min_apply_delay`.

**A2.**

1. `db1`, `ops/pg_hba.conf`: `hostssl replication shopnest_replicator 10.14.3.7/32 scram-sha-256` (above the catch-all), install on both servers, check `pg_hba_file_rules`, reload.
2. `db1`: `SELECT pg_create_physical_replication_slot('db3');` (or add `db3` to `ops/replication.sql`).
3. `db3`: `~/.pgpass` with the `replication` line, then `pg_basebackup -d "host=db1.shopnest.internal user=shopnest_replicator application_name=db3" -D "$PGDATA" -R -S db3 -X stream -c fast`, then start it.
4. Check `pg_stat_replication` on `db1` shows `db3` as `streaming`.
5. `db1`: `ALTER SYSTEM SET synchronous_standby_names = 'ANY 1 (db2, db3)'; SELECT pg_reload_conf();`

Before step 3, with only `db2` connected, an `INSERT` committed in 36 ms and `pg_stat_replication` showed `db2` with `sync_state = quorum`. `ANY 1` needs one confirmation from the list, and `db2` gave it. Also add `db3` to the API's or analysts' connection strings if it should take reads.

**A3.** The admin's write went to the primary. Reloading the page called `readQuery`, which picked the replica because it was healthy (under 10 s lag), and the replica hadn't replayed the `UPDATE` yet: the same effect as the 99 of 100 test in section 12.2, but for prices. Fixes:

1. After the save, store `await currentLsn()` in the admin's session and render admin pages with `readAfter(session.lsn, …)`. It falls back to the primary until the replica has caught up.
2. Send all **admin** pages to `pool`: there are few admins, and they expect to see their own changes.

(Customers seeing the new price a second later is fine, so the public product page can stay on `readQuery`.)

**A4.**

```sql
-- 1. A slot holding WAL? (this lesson)
SELECT slot_name, active, wal_status,
       pg_size_pretty(pg_wal_lsn_diff(pg_current_wal_lsn(), restart_lsn)) AS wal_held
FROM   pg_replication_slots ORDER BY restart_lsn;
-- 2. Archiving failing? (Lesson 14.2): WAL isn't removed until it's archived
SELECT archived_count, failed_count, last_failed_wal, last_failed_time FROM pg_stat_archiver;
-- 3. wal_keep_size / max_wal_size set huge, or a checkpoint that can't finish (Lesson 11.7)
SELECT name, setting, unit FROM pg_settings WHERE name IN ('wal_keep_size', 'max_wal_size', 'max_slot_wal_keep_size');
SELECT * FROM pg_stat_checkpointer;
```

- An **inactive slot** with a large `wal_held`: its replica is down or gone. If it's coming back, fix the replica; if not, `pg_drop_replication_slot('…')`. If `max_slot_wal_keep_size` is `-1`, set it now, so this can't fill the disk.
- An **active** slot with a large `wal_held`: the replica is connected but can't keep up (section 8.1's columns tell you where).
- `failed_count` rising: the archive command fails (repository full, credentials, network). Fix that; WAL is released once it's archived.
- None of these: look at `wal_keep_size`/`max_wal_size`, and whether checkpoints are completing.

Never delete files from `pg_wal` by hand: that corrupts the server.

**A5.** The `FOR UPDATE` job writes (locks are writes), so it belongs on the primary: it's probably a job-queue worker (Lesson 11.3), and those must run there. The temp-table report only reads, so rewrite it to stay on the replica: turn each `CREATE TEMP TABLE x AS SELECT …` into a CTE (`WITH x AS (…) SELECT …`, Lesson 5.1), or into a subquery. If it really needs intermediate tables (big ones, reused many times), it needs a writable server: the primary at a quiet hour, or Lesson 14.4's analytics database.

**A6.** `pg_hba.conf` is a **file**, not data: it isn't written to the WAL, so editing it on `db1` changes nothing on `db2`. `db2` still has the copy `pg_basebackup` made. The password change, on the other hand, is a row in the `pg_authid` catalog: it went through the WAL and arrived on `db2` within milliseconds. Fix: edit `ops/pg_hba.conf` in Git, and install it on **both** servers (check `pg_hba_file_rules`, reload on each).

</details>

---

## Summary

- A **streaming replica** replays the primary's WAL forever, byte for byte: a read-only copy of the **whole cluster**, same major version. The primary's defaults (`wal_level = replica`, 10 WAL senders, 10 slots) already allow it.
- Setup: a **`REPLICATION`** role, a `pg_hba.conf` line for the database **`replication`** (`all` doesn't match it), a **slot**, then **`pg_basebackup -R -S db2`**, which writes `standby.signal` and `primary_conninfo`. Keep the password in `.pgpass`, not `PGPASSWORD`.
- Roles, grants and per-role settings replicate. **`pg_hba.conf` and `ALTER SYSTEM` don't**: install config on every server.
- Measure lag in **bytes** (`pg_wal_lsn_diff`). `replay_lag` went stale (1.2 s while 33 MB behind), and `pg_last_xact_replay_timestamp()` showed 38 s of "lag" on a fully caught-up replica.
- `VACUUM` on the primary **cancelled a report** on the replica after 30 s. A 7 ms `ALTER TABLE` froze a replica table for 27 s. `hot_standby_feedback = on` saved the report but left dead rows on the primary; a `statement_timeout` limits that.
- A down replica's **slot held 338 MB** of WAL; `max_slot_wal_keep_size` invalidated it instead of filling the disk, and the replica had to be rebuilt. `restore_command` from the pgBackRest archive is the safety net.
- **Synchronous** replication adds a round trip to every commit, and with one replica down, **commits hang forever**. Use `ANY 1 (db2, db3)` or stay async (ShopNest does).
- A healthy replica missed a just-committed order **99 times out of 100**. Route with `target_session_attrs=prefer-standby` (libpq), or two pools in Node.js, and use `readAfter(lsn)` when users must see their own writes.
- A `TRUNCATE` reached the replica in milliseconds. **A replica is not a backup**: that's what PITR is for.
- **`pg_promote()`** turned the replica into a primary in 0.1 s, on **timeline 2**. The old primary kept accepting writes, and both servers got an order 1001: a **split brain**. Fencing and moving the app safely is Lesson 14.5's job.

**Next:** [Lesson 14.4: Logical Replication & CDC](4_logical_replication_cdc.md). A physical replica is all or nothing: every table, read-only, same version. The analysts now want their own tables next to ShopNest's data, and the search index wants to hear about every product change. You'll decode the WAL into row changes and send just the tables (and columns) each consumer needs.
