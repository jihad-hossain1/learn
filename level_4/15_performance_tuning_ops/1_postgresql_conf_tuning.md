# Lesson 15.1: postgresql.conf Tuning

> **Level:** Production · **Time:** about 75 minutes · **Needs:** Lessons 1.2 (`compose.yaml`), 10.1 (`EXPLAIN (ANALYZE, BUFFERS)`, disk spills), 10.3 (`random_page_cost`, `effective_cache_size`), 10.5 (`pg_stat_statements`), 11.6 (autovacuum settings), 11.7 (checkpoints, `max_wal_size`), 13.1 (`report_user`), 14.5 (`patronictl edit-config`, rolling restarts)

## What you'll learn

1. Where a setting's value **comes from** (file, `ALTER SYSTEM`, command line, role, session), which one wins, and how to see it: `pg_settings`, `pg_file_settings`, `pending_restart`
2. A **memory budget** for a 16 GB server: what `shared_buffers`, `work_mem`, `maintenance_work_mem` and each connection really cost
3. **`shared_buffers`**: measured on a read-heavy load, and why the OS page cache makes the default less bad than it looks
4. **`work_mem`**: why "a bigger sort buffer" crashed the whole server when 20 reports ran at once, and how to give memory only to the queries that need it
5. **Checkpoints and WAL**: sizing `max_wal_size` from your own WAL rate, what it buys, and what it costs in crash recovery
6. The **Docker traps**: a 64 MB `/dev/shm` that breaks parallel queries, a CPU quota PostgreSQL can't see, and swap that hides memory problems
7. ShopNest's settings for its three 16 GB servers, applied once with **`patronictl edit-config`** and rolled out with one switchover

> 🔄 This lesson adds **`ops/patroni/tuning.yml`** (section 9.2) and changes **`compose.yaml`** (section 9.4). There's no migration: nothing in the schema changes.
>
> 🧪 The lab is one PostgreSQL 18.7 container **limited to 4 CPUs and 6 GB of RAM**, a scaled-down ShopNest server. Benchmarks run from a separate client container so they don't use the server's CPU. Your numbers will differ: what matters is the comparison on your own machine.

---

## 1. The ShopNest problem

ShopNest's three database servers (Lesson 14.5) each have **4 vCPUs and 16 GB of RAM**. Their PostgreSQL settings are the defaults, plus whatever earlier lessons changed one at a time. Some symptoms from the last month:

1. **`shared_buffers` is 128 MB** on a 16 GB machine. Twelve gigabytes of RAM are "free" according to `free -h`.
2. The month-end report spills to disk. An analyst found Lesson 10.1's fix (`SET work_mem`) and asked for `work_mem = 1GB` "for everyone, since we have the RAM".
3. During the nightly import, the log says `checkpoints are occurring too frequently`.
4. Some settings were changed with `ALTER SYSTEM` on `db1` only. Since Lesson 14.5, `db2` is the primary, and those changes are gone.
5. Index builds in migrations (Lesson 12.4) take minutes and hold up the deploy.

This lesson turns the defaults into a configuration sized for the machine. It's also measured, so every change has a reason, and it's applied to all three servers at once.

---

## 2. Lab setup

```bash
docker network create --subnet 10.15.1.0/24 lab151net
docker run -d --name lab151 --network lab151net --ip 10.15.1.5 \
       --cpus 4 --memory 6g --memory-swap 6g \
       -e POSTGRES_PASSWORD=postgres postgres:18
```

`--memory-swap 6g` (equal to `--memory`) means **no swap**, like a typical database server. Section 7.3 shows why that matters.

Two databases: `pgbench`'s standard tables (about 2.2 GB) for throughput tests, and a 5-million-row ShopNest `orders` table for reports:

```bash
docker exec lab151 psql -U postgres -c "CREATE DATABASE bench"
docker exec lab151 pgbench -U postgres -i -s 150 -q bench
```

```sql
-- in lab151, as postgres
CREATE DATABASE shopnest_dev;
\c shopnest_dev
CREATE SCHEMA shop;
CREATE TABLE shop.orders (
  id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  public_id   uuid NOT NULL DEFAULT uuidv7(),
  customer_id bigint NOT NULL,
  status      text NOT NULL,
  total       numeric(10,2) NOT NULL,
  created_at  timestamptz NOT NULL
);
INSERT INTO shop.orders (customer_id, status, total, created_at)
SELECT 1 + g % 200000, (ARRAY['pending','paid','shipped','delivered'])[1 + g % 4],
       round((5 + random() * 300)::numeric, 2), now() - (g % 730) * interval '1 day' - random() * interval '1 day'
FROM generate_series(1, 5000000) g;
VACUUM ANALYZE shop.orders;
CREATE ROLE report_user LOGIN PASSWORD 'report_pw';
GRANT USAGE ON SCHEMA shop TO report_user;
GRANT SELECT ON shop.orders TO report_user;
```

A benchmark helper. It resets the statistics, runs `pgbench` from a **client container** (so the benchmark doesn't use the server's 4 CPUs), and prints the cache hit ratio:

```bash
#!/bin/bash
# lab151/bench.sh <label> <pgbench options…>
label=$1; shift
docker exec lab151 psql -U postgres -d bench -qc "SELECT pg_stat_reset()" >/dev/null
docker run --rm --network lab151net --cpus 4 -e PGPASSWORD=postgres postgres:18 \
  pgbench -h 10.15.1.5 -U postgres "$@" bench 2>&1 | grep -E "^tps|latency average" | sed "s/^/$label: /"
docker exec lab151 psql -U postgres -d bench -Atc "
  SELECT '$label: hit ratio ' || round(100.0 * blks_hit / nullif(blks_hit + blks_read, 0), 2)
         || '%, blks_read ' || blks_read
  FROM pg_stat_database WHERE datname = 'bench'"
```

---

## 3. Where a setting comes from

### 3.1 The defaults

```sql
SELECT name, setting, unit, context, source FROM pg_settings
WHERE name IN ('shared_buffers','work_mem','maintenance_work_mem','effective_cache_size','max_connections',
               'max_wal_size','checkpoint_timeout','random_page_cost','effective_io_concurrency','io_method',
               'huge_pages','max_worker_processes','max_parallel_workers_per_gather','hash_mem_multiplier',
               'autovacuum_work_mem','track_io_timing','log_lock_waits')
ORDER BY name;
```

```
              name               | setting | unit |  context   |       source
---------------------------------+---------+------+------------+--------------------
 autovacuum_work_mem             | -1      | kB   | sighup     | default
 checkpoint_timeout              | 300     | s    | sighup     | default
 effective_cache_size            | 524288  | 8kB  | user       | default
 effective_io_concurrency        | 16      |      | user       | default
 hash_mem_multiplier             | 2       |      | user       | default
 huge_pages                      | try     |      | postmaster | default
 io_method                       | worker  |      | postmaster | default
 log_lock_waits                  | off     |      | superuser  | default
 maintenance_work_mem            | 65536   | kB   | user       | default
 max_connections                 | 100     |      | postmaster | configuration file
 max_parallel_workers_per_gather | 2       |      | user       | default
 max_wal_size                    | 1024    | MB   | sighup     | configuration file
 max_worker_processes            | 8       |      | postmaster | default
 random_page_cost                | 4       |      | user       | default
 shared_buffers                  | 16384   | 8kB  | postmaster | configuration file
 track_io_timing                 | off     |      | superuser  | default
 work_mem                        | 4096    | kB   | user       | default
```

Read `setting` together with `unit`: `shared_buffers` is 16,384 × 8 kB = **128 MB**, `effective_cache_size` is **4 GB**, `work_mem` **4 MB**, `maintenance_work_mem` **64 MB**. These defaults are chosen so PostgreSQL starts on almost anything. They aren't sized for any real server.

### 3.2 `context`: what a change needs

| `context` | Settings (PostgreSQL 18) | A change takes effect… |
|---|---|---|
| `postmaster` | 69, e.g. `shared_buffers`, `max_connections`, `huge_pages`, `io_method` | Only after a **restart** |
| `sighup` | 104, e.g. `max_wal_size`, `checkpoint_timeout`, `autovacuum_*` | After a **reload** (`SELECT pg_reload_conf()`) |
| `superuser` | 50, e.g. `log_lock_waits`, `track_io_timing` | Reload, or `SET` by a superuser |
| `user` | 151, e.g. `work_mem`, `random_page_cost`, `effective_cache_size` | Reload, or `SET` by anyone, per role, per database |

A reload never applies a `postmaster` setting. It flags it instead:

```sql
ALTER SYSTEM SET shared_buffers = '1536MB';
SELECT pg_reload_conf();
SELECT name, setting, unit, pending_restart FROM pg_settings WHERE name = 'shared_buffers';
```

```
      name      | setting | unit | pending_restart
----------------+---------+------+-----------------
 shared_buffers | 262144  | 8kB  | t
```

```
LOG:  parameter "shared_buffers" cannot be changed without restarting the server
```

`pending_restart = t` is the column to check after every config change. Patroni shows the same thing as "Pending restart" in `patronictl list` (Lesson 14.5). The reload is asynchronous: query `pg_settings` a moment **after** `pg_reload_conf()`, or you'll read the old state.

### 3.3 Which source wins

From lowest to highest priority:

1. `postgresql.conf` (in Docker: `/var/lib/postgresql/18/docker/postgresql.conf`)
2. `postgresql.auto.conf`, written by **`ALTER SYSTEM`**
3. The **command line**: `postgres -c work_mem=8MB`, which is what `command:` in `compose.yaml` does
4. Per database: `ALTER DATABASE shopnest_dev SET …`
5. Per role: `ALTER ROLE report_user SET …` (and per role in one database: `ALTER ROLE … IN DATABASE … SET`)
6. The session: `SET`, and `SET LOCAL` inside a transaction

Rows 4–6 work only for settings whose context allows it (`user`, or `superuser` when the role is a superuser).

The trap is row 3. A second container, started the way `compose.yaml` does it, with `-c` options, and then changed with `ALTER SYSTEM`:

```bash
docker run -d --name lab151b --network lab151net -e POSTGRES_PASSWORD=postgres postgres:18 \
       -c shared_buffers=256MB -c work_mem=8MB
docker exec lab151b psql -U postgres -c "ALTER SYSTEM SET shared_buffers = '1GB'" -c "ALTER SYSTEM SET work_mem = '32MB'"
docker restart lab151b
```

```sql
SELECT name, setting, unit, source FROM pg_settings WHERE name IN ('shared_buffers','work_mem');
SELECT sourcefile, sourceline, name, setting, applied, error FROM pg_file_settings
WHERE  name IN ('shared_buffers','work_mem');
```

```
      name      | setting | unit |    source
----------------+---------+------+--------------
 shared_buffers | 32768   | 8kB  | command line
 work_mem       | 8192    | kB   | command line

                     sourcefile                     | sourceline |      name      | setting | applied |            error
----------------------------------------------------+------------+----------------+---------+---------+------------------------------
 /var/lib/postgresql/18/docker/postgresql.conf      |        132 | shared_buffers | 128MB   | f       |
 /var/lib/postgresql/18/docker/postgresql.auto.conf |          3 | shared_buffers | 1GB     | f       | setting could not be applied
 /var/lib/postgresql/18/docker/postgresql.auto.conf |          4 | work_mem       | 32MB    | t       |
```

Both `ALTER SYSTEM` changes were silently ignored: the server still runs with 256 MB and 8 MB. And `pg_file_settings` claims the `work_mem` line is `applied = t`. That column only says the file line was valid and accepted; the command line still overrides it. **`pg_settings.source` is the truth.** On a server where you didn't set things up yourself, check it before changing anything.

```bash
docker rm -f lab151b
```

The rule for ShopNest: **one place per environment**. In development that's `compose.yaml` (section 9.4). In production it's Patroni's DCS (section 9.2), and `ALTER SYSTEM` is never used (Lesson 14.5).

---

## 4. A memory budget

PostgreSQL's memory has three parts, and only one of them is fixed:

```
 16 GB server
 ┌──────────────────────────────────────────────────────────────────────────────┐
 │ shared_buffers (fixed, allocated at start)     │ per connection: a few MB each │
 │ the database's own page cache                  │ + work_mem × sort/hash nodes  │
 │                                                │   while a query runs          │
 ├────────────────────────────────────────────────┼───────────────────────────────┤
 │ maintenance: maintenance_work_mem per CREATE INDEX / VACUUM,                   │
 │              autovacuum_work_mem × autovacuum workers                          │
 ├──────────────────────────────────────────────────────────────────────────────┤
 │ the OS page cache: everything else. PostgreSQL reads through it, so it's      │
 │ a second cache, not waste                                                     │
 └──────────────────────────────────────────────────────────────────────────────┘
```

### 4.1 What a connection costs

90 connections that do nothing, then 90 that ran three small queries before going idle. Memory is read from the container's cgroup (`anon` = private memory of all processes; shared buffers are counted separately):

```bash
docker exec lab151 grep -E '^anon ' /sys/fs/cgroup/memory.stat
```

| State | `anon` | Per connection |
|---|---|---|
| No client connections | 7 MB | |
| 90 idle connections | 126 MB | about **1.3 MB** |
| 90 connections after a few queries | 204 MB | about **2.2 MB** |

A connection that has run the application's real queries for hours caches more catalog entries and query plans, typically 5–10 MB. And while it runs a query, add `work_mem` for each sort or hash in the plan. For the budget, ShopNest counts **10 MB per connection**, plus `work_mem` for the connections that are actually running something.

### 4.2 ShopNest's budget (16 GB)

| Part | Setting | Budget |
|---|---|---|
| Shared buffers | `shared_buffers = 4GB` (25%) | 4 GB |
| Connections | `max_connections = 200`, 10 MB each | 2 GB (worst case: all open) |
| Queries running at once | ~30 API queries × 2 sort/hash nodes × `work_mem = 16MB` | 1 GB |
| Reports | `report_user`: `work_mem = 64MB`, `CONNECTION LIMIT 3` (Lesson 13.1), 2 nodes each | 0.4 GB |
| Maintenance | one `CREATE INDEX` with `maintenance_work_mem = 1GB`, + 3 autovacuum workers × `autovacuum_work_mem = 256MB` | 1.75 GB |
| OS, other processes (Patroni, etcd, agents) | | 1 GB |
| **Total** | | **≈ 10 GB**, leaving ~6 GB as page cache in the worst case, much more normally |

`effective_cache_size` isn't memory anyone allocates: it tells the planner how much of the database is probably cached (shared buffers **plus** page cache), Lesson 10.3. ShopNest sets it to `12GB`, 75% of RAM.

The budget is the method. Section 6 shows what happens when one line of it is wrong.

---

## 5. `shared_buffers`

PostgreSQL never reads a table directly: it copies 8 kB pages into `shared_buffers`, and reads them there (Lesson 11.7). A page that isn't there is requested from the OS. If the OS has it in its page cache, that's a memory copy; if not, a disk read. `pg_stat_database` counts both as `blks_read`: it can't tell the two apart.

A read-only `pgbench` load (`-S`: one primary-key lookup per transaction) on the 2.2 GB `bench` database, 8 clients, 60 seconds, after a 20-second warm-up. First with the default 128 MB:

```bash
./bench.sh warmup -S -c 8 -j 4 -T 20 >/dev/null
./bench.sh "sb=128MB" -S -c 8 -j 4 -T 60
```

```
sb=128MB: latency average = 0.094 ms
sb=128MB: tps = 85303.966245 (without initial connection time)
sb=128MB: hit ratio 55.61%, blks_read 9085730
```

Then 2 GB, a third of the container's 6 GB, the same share as 4–5 GB on a 16 GB server:

```bash
docker exec lab151 psql -U postgres -c "ALTER SYSTEM SET shared_buffers = '2GB'"
docker restart lab151
./bench.sh warmup -S -c 8 -j 4 -T 30 >/dev/null
./bench.sh "sb=2GB" -S -c 8 -j 4 -T 60
```

```
sb=2GB: latency average = 0.077 ms
sb=2GB: tps = 103981.216635 (without initial connection time)
sb=2GB: hit ratio 97.46%, blks_read 633647
```

| `shared_buffers` | tps | Hit ratio | Pages from the OS in 60 s |
|---|---|---|---|
| 128 MB | 85,304 | 55.6% | 9.1 million |
| 2 GB | 103,981 (+22%) | 97.5% | 0.6 million |

Two lessons in one table:

- **The hit ratio went from 56% to 97%, but throughput only rose 22%.** With 128 MB, 9 million "reads" came from the OS page cache, not from disk: the whole database fit in the container's RAM either way. Each one cost a system call and a copy, not a disk seek. The default is bad, but not as bad as the hit ratio suggests.
- **When the database doesn't fit in RAM**, it's different: every miss is a disk read, and the difference between cache sizes becomes the difference between microseconds and milliseconds.

```sql
CREATE EXTENSION IF NOT EXISTS pg_buffercache;
SELECT pg_size_pretty(count(*) * 8192) FROM pg_buffercache WHERE relfilenode IS NOT NULL;
```

```
 2048 MB
```

All 2 GB were in use after one benchmark. Shared buffers always fill up; that alone doesn't mean they're too small.

**How big?** Start at **25% of RAM** (4 GB on 16 GB). Going far beyond 40% usually stops helping: the same pages end up cached twice (in shared buffers and in the page cache), and less RAM is left for `work_mem` and the OS. On very large servers, `pg_buffercache` and the hit ratio over a normal day tell you whether more would be used.

### 5.1 Huge pages

Shared buffers are one big block of memory. With normal 4 kB pages, a 4 GB block needs about a million page-table entries **in every connection's process**. **Huge pages** (2 MB) cut that by 512×. PostgreSQL tells you how many it needs:

```sql
SELECT name, setting FROM pg_settings
WHERE name IN ('huge_pages', 'huge_pages_status', 'shared_memory_size', 'shared_memory_size_in_huge_pages');
```

```
               name               | setting
----------------------------------+---------
 huge_pages                       | try
 huge_pages_status                | off
 shared_memory_size               | 2142
 shared_memory_size_in_huge_pages | 1071
```

`try` used them if available, and none are reserved on this host (`HugePages_Total: 0` in `/proc/meminfo`), so `huge_pages_status = off`. On a dedicated server: reserve a few more than `shared_memory_size_in_huge_pages` with `vm.nr_hugepages` (via `sysctl`), then set `huge_pages = on`. PostgreSQL then refuses to start without them, instead of quietly running without. Also disable *transparent* huge pages (`/sys/kernel/mm/transparent_hugepage/enabled = never`): they cause latency spikes and don't apply to shared memory anyway.

---

## 6. `work_mem`: the setting that crashed the server

### 6.1 What one report needs

The month-end report computes each customer's running total. That needs all 5 million orders sorted by customer and date:

```sql
SELECT max(running) FROM (
  SELECT sum(total) OVER (PARTITION BY customer_id ORDER BY created_at) AS running
  FROM shop.orders) s;
```

With `EXPLAIN (ANALYZE)` at three `work_mem` values:

| `work_mem` | Sort | Time |
|---|---|---|
| 4 MB (default) | `external merge  Disk: 161376kB` | 5.2 s |
| 64 MB | `external merge  Disk: 161368kB` | 5.0 s |
| 1 GB | `quicksort  Memory: 391921kB` | 4.7 s |

Sorting in memory needed **392 MB** and saved **10%**. The spill went to temp files that the OS cached, so it was cheap. Lesson 10.1 saw the same with a 6 MB sort spill (no slower than in memory), while its hash join in 8 batches was 37 % slower. Measure before you assume a spill is the problem.

### 6.2 Twenty reports at once

The analyst's request: `work_mem = 1GB` for `report_user`. One report is fine. Then month-end comes, and twenty of them run at the same time:

```bash
docker exec lab151 psql -U postgres -c "ALTER ROLE report_user SET work_mem = '1GB'"
docker run --rm --network lab151net -e PGPASSWORD=report_pw postgres:18 bash -c '
for i in $(seq 1 20); do
  ( psql -h 10.15.1.5 -U report_user -d shopnest_dev -Atc "SELECT max(running) FROM (SELECT sum(total) OVER (PARTITION BY customer_id ORDER BY created_at) AS running FROM shop.orders) s" 2>&1 | head -1 ) &
done; wait' | sort | uniq -c
```

```
      2 server closed the connection unexpectedly
     18 WARNING:  terminating connection because of crash of another server process
```

**All 20 reports failed, and so did everything else on the server.** The server log:

```
LOG:  client backend (PID 403) was terminated by signal 9: Killed
DETAIL:  Failed process was running: SELECT max(running) FROM (SELECT sum(total) OVER (PARTITION BY customer_id ORDER BY created_at) AS running FROM shop.orders) s
LOG:  terminating any other active server processes
LOG:  all server processes terminated; reinitializing
LOG:  database system was not properly shut down; automatic recovery in progress
LOG:  redo starts at 0/D0875C78
LOG:  redo done at 1/452457E8 system usage: CPU: user: 5.19 s, system: 2.37 s, elapsed: 8.08 s
LOG:  database system is ready to accept connections
```

20 × 392 MB of sorts plus 2 GB of shared buffers is more than 6 GB. The kernel's **OOM killer** killed one backend (`signal 9`). A backend dying that way might have left shared memory half-written, so **the postmaster kills every other connection** and runs crash recovery: here 20 seconds without a database, for every client, not just the reports. On the production primary, that's also a checkout outage (and with Patroni, possibly a failover).

`docker inspect` and the cgroup confirm it:

```bash
docker exec lab151 grep oom_kill /sys/fs/cgroup/memory.events
```

```
oom_kill 2
```

### 6.3 What `work_mem` actually limits

`work_mem` is **per operation**, not per query or per connection:

- Each **sort** and each **hash** in a plan may use up to `work_mem` (hashes up to `work_mem × hash_mem_multiplier`, 2× by default).
- With **parallel query**, each worker has its own (Lesson 10.2): one query with 2 workers can use 3× the amount.
- Nothing limits the **total**. Twenty connections × two sort nodes × 1 GB is 40 GB, and PostgreSQL will try.

### 6.4 The same 20 reports with 64 MB

```bash
docker exec lab151 psql -U postgres -c "ALTER ROLE report_user SET work_mem = '64MB'"
```

```
     20 5774.97
all 20 done in 44 s
```

All 20 finished. The spills are visible in the statistics, and with `log_temp_files` in the log:

```sql
ALTER SYSTEM SET log_temp_files = '100MB';     -- log every temp file larger than this
SELECT pg_reload_conf();
SELECT pg_size_pretty(temp_bytes), temp_files FROM pg_stat_database WHERE datname = 'shopnest_dev';
```

```
 pg_size_pretty | temp_files
----------------+------------
 3152 MB        |         20
```

```
LOG:  temporary file: path "base/pgsql_tmp/pgsql_tmp607.0", size 165240832
STATEMENT:  SELECT max(running) FROM (SELECT sum(total) OVER (PARTITION BY customer_id ORDER BY created_at) AS running FROM shop.orders) s
```

3 GB of temp files instead of a crash. ShopNest's rules:

| Who | `work_mem` | How |
|---|---|---|
| Everyone | 16 MB | Global (section 9.2). Covers the API's sorts with room to spare |
| `report_user` | 64 MB | `ALTER ROLE report_user SET work_mem = '64MB'`, with `CONNECTION LIMIT 3` from Lesson 13.1 capping the total |
| One known big query | Whatever it needs | `SET LOCAL work_mem = '512MB'` inside its transaction (Lesson 10.1), in code, reviewed |

And find the queries that spill before changing anything: `log_temp_files`, `pg_stat_statements.temp_blks_written` (Lesson 10.5).

---

## 7. Docker traps

### 7.1 `/dev/shm` is 64 MB

Parallel queries share data between workers through **dynamic shared memory**, which on Linux lives in `/dev/shm`. Docker gives containers **64 MB** there:

```bash
docker exec lab151 df -h /dev/shm
```

```
shm              64M     0   64M   0% /dev/shm
```

A parallel hash join builds one **shared** hash table there. With `work_mem = 256MB`:

```sql
SET work_mem = '256MB';
EXPLAIN (ANALYZE, COSTS OFF) SELECT a.customer_id, count(*)
FROM shop.orders a JOIN shop.orders b ON b.public_id = a.public_id GROUP BY 1 ORDER BY 2 DESC LIMIT 3;
```

```
ERROR:  could not resize shared memory segment "/PostgreSQL.704733230" to 67244032 bytes: No space left on device
```

The query fails, and with the default `work_mem` you'd never see it (the hash would be split into batches small enough to fit). It appears the day someone raises `work_mem`. The same query in a container started with `--shm-size 1g`:

```
->  Parallel Hash (actual rows=1666666.67 loops=3)
      Buckets: 8388608  Batches: 1  Memory Usage: 300192kB
Execution Time: 1743.268 ms
```

A 300 MB shared hash table, 1.7 seconds. In `compose.yaml`: `shm_size: 1gb` (section 9.4). On a normal Linux server, `/dev/shm` is half of RAM by default, so this is a container problem.

### 7.2 The CPU limit PostgreSQL can't see

```bash
docker exec lab151 nproc
```

```
12
```

`--cpus 4` is a **quota** (4 CPUs' worth of time), but the container still sees all 12 of the host's CPUs. Nothing in PostgreSQL reads the CPU count, but tools that suggest settings do, and so does your own reasoning. Size `max_parallel_workers` and `max_worker_processes` for the CPUs the server really gets: **4** for ShopNest.

### 7.3 Swap hides memory problems

The first time this lesson's 20-report test ran, the container had swap (Docker's default allows as much swap as memory, and this Fedora host has compressed swap in RAM). Nothing crashed: the cgroup hit its limit 1,508 times and pushed 500 MB to swap. The reports were just slow, and the problem stayed hidden until the swap ran out. On a database server, swapping shared buffers or a sort turns a memory problem into a latency problem that's much harder to diagnose. ShopNest's servers use **little or no swap** (`vm.swappiness = 1`), and keep memory under control with the budget in section 4.

The PostgreSQL documentation also recommends `vm.overcommit_memory = 2` on dedicated database servers: the kernel then refuses an allocation that doesn't fit (the query gets `out of memory` and fails alone) instead of killing a process later (and with it, every connection). Set it together with `vm.overcommit_ratio` so that your RAM budget fits, and test it under load first.

---

## 8. Checkpoints, WAL and maintenance

### 8.1 `max_wal_size`

Lesson 11.7 explained checkpoints: when `max_wal_size` (1 GB) of WAL has been written since the last one, a checkpoint starts early (`requested`). Then the first change to each page after it writes a **full-page image** into the WAL. The nightly import shows the symptom (here, `pgbench -i`):

```
LOG:  checkpoints are occurring too frequently (9 seconds apart)
HINT:  Consider increasing the configuration parameter "max_wal_size".
```

`pgbench`'s write test (`TPC-B`-like, 16 clients, 2 minutes) at 1 GB and at 8 GB, measuring WAL with `pg_current_wal_lsn()` before and after:

| `max_wal_size` | tps | Checkpoints (timed / requested) | WAL written | WAL per transaction |
|---|---|---|---|---|
| 1 GB | 1,049 | 0 / 2 | 1,467 MB | 11.9 kB |
| 8 GB | 933 | 0 / 0 | 982 MB | 9.0 kB |

**Throughput didn't improve.** The 10% difference is noise: on this machine every commit waits for the disk's `fsync` (15–17 ms latency), and that, not checkpoints, is the limit. What did change is the **WAL per transaction: 24% less**, because fewer checkpoints meant fewer full-page images. Less WAL means less to replicate (Lesson 14.3), to archive and back up (14.2), and to replay in recovery.

**How big?** Measure your WAL rate at the busiest hour:

```sql
SELECT pg_current_wal_lsn();          -- note it, wait 15 minutes at peak, run again
SELECT pg_size_pretty(pg_wal_lsn_diff('<second>', '<first>'));
```

Then size `max_wal_size` so that checkpoints are started by `checkpoint_timeout`, not by WAL volume: about **2–3× the WAL written per `checkpoint_timeout`**. ShopNest's peak is about 2 GB per 15 minutes, so `checkpoint_timeout = 15min` and `max_wal_size = 6GB`. Check `pg_stat_checkpointer` a week later: `num_requested` should be a small fraction of `num_timed`.

### 8.2 The cost: crash recovery

The OOM crash in section 6.2 happened after 8 GB of `max_wal_size` and a few minutes of writes since the last checkpoint:

```
LOG:  redo starts at 0/D0875C78
LOG:  redo done at 1/452457E8 … elapsed: 8.08 s
LOG:  checkpoint complete: wrote 191794 buffers (73.2%) … total=11.200 s
LOG:  database system is ready to accept connections
```

1.9 GB of WAL replayed in 8 seconds, then a checkpoint, 20 seconds in all. Recovery time grows with the WAL since the last checkpoint, so `max_wal_size` and `checkpoint_timeout` are also the upper limit on crash recovery. For ShopNest, a primary crash means a Patroni failover anyway (Lesson 14.5), so a long recovery on the old primary doesn't extend the outage. On a single server it would.

`checkpoint_completion_target = 0.9` (the default since PostgreSQL 14) spreads each checkpoint's writes over 90% of the interval. Leave it.

### 8.3 `maintenance_work_mem`

`CREATE INDEX`, `VACUUM` and `ALTER TABLE … ADD FOREIGN KEY` use `maintenance_work_mem`. Building an index on `(customer_id, created_at)` on the 5-million-row table:

| `maintenance_work_mem` | `CREATE INDEX` |
|---|---|
| 64 MB (default) | 7.26 s |
| 1 GB | 1.70 s |

4.3× faster, for memory used only while the index is built. Migrations that build indexes (Lesson 12.4) should `SET maintenance_work_mem = '1GB'` in their session. Globally, 1 GB is safe on a 16 GB server: few maintenance operations run at once.

**Autovacuum** uses `autovacuum_work_mem` (default `-1`: the same as `maintenance_work_mem`) **per worker**. With 3 workers and a global 1 GB, that's 3 GB that autovacuum could take at once. ShopNest caps it at 256 MB per worker. Since PostgreSQL 17, vacuum stores dead row IDs much more compactly, so 256 MB covers far more rows than it used to.

---

## 9. Apply it to ShopNest

### 9.1 The settings, and why

| Setting | Default | ShopNest (16 GB, 4 vCPU, SSD) | Why |
|---|---|---|---|
| `shared_buffers` | 128MB | **4GB** | 25% of RAM (section 5). Restart |
| `huge_pages` | try | **on** | With `vm.nr_hugepages` reserved (5.1). Restart |
| `effective_cache_size` | 4GB | **12GB** | 75% of RAM (Lesson 10.3) |
| `work_mem` | 4MB | **16MB** | The budget (section 4); `report_user` gets 64MB per role |
| `maintenance_work_mem` | 64MB | **1GB** | Section 8.3 |
| `autovacuum_work_mem` | -1 | **256MB** | Per worker; caps autovacuum at 768 MB |
| `max_connections` | 100 | **200** | Kept low on purpose: Lesson 15.2 puts PgBouncer in front. Restart |
| `max_wal_size` | 1GB | **6GB** | 2–3× WAL per checkpoint interval (8.1) |
| `checkpoint_timeout` | 5min | **15min** | Fewer full-page images |
| `wal_compression` | off | **lz4** | Smaller full-page images (Lesson 11.7) |
| `random_page_cost` | 4 | **1.1** | SSD (Lesson 10.3) |
| `effective_io_concurrency` / `maintenance_io_concurrency` | 16 | **64** | Cloud SSDs handle many parallel reads; measure, and lower if latency rises |
| `max_worker_processes` | 8 | 8 | Background workers incl. parallel and logical replication. Restart |
| `max_parallel_workers` | 8 | **4** | No more parallel workers than CPUs |
| `max_parallel_workers_per_gather` | 2 | 2 | Two workers per query: a report can't take all 4 CPUs |
| `max_parallel_maintenance_workers` | 2 | 2 | Parallel `CREATE INDEX` |
| `track_io_timing` | off | **on** | I/O time in `EXPLAIN` and `pg_stat_statements` (Lesson 10.5) |
| `log_temp_files` | -1 | **100MB** | Find spills (6.4) |
| `log_lock_waits` | off | **on** | Lock waits over `deadlock_timeout` (Lesson 11.3) |
| `log_min_duration_statement` | -1 | **500ms** | Slow queries in the log, for Lesson 15.3 |
| `log_autovacuum_min_duration` | 10min | **1s** | Lesson 11.6 |
| `idle_in_transaction_session_timeout` | 0 | **5min** | A forgotten `BEGIN` holds back vacuum (Lesson 11.6) |

PostgreSQL 18's new **asynchronous I/O** (`io_method = worker`, `io_workers = 3`) is on by default and helps sequential scans and vacuum. `io_method = io_uring` can be faster on Linux but needs a build with it and a kernel that allows it. ShopNest keeps the default.

Tools like PGTune produce a similar table from RAM, CPUs and disk type. Treat their output as a starting point, like this one, and check each line against your own measurements.

### 9.2 `ops/patroni/tuning.yml`

In production the settings belong in Patroni's DCS (Lesson 14.5), so all three servers get the same values. One file, applied with `--apply`:

```yaml
# ops/patroni/tuning.yml: ShopNest's PostgreSQL settings for 16 GB / 4 vCPU servers (Lesson 15.1).
# Apply:  patronictl -c /etc/patroni/patroni.yml edit-config --apply ops/patroni/tuning.yml
# Then:   patronictl list   (Pending restart?)  → rolling restart, section 9.3
postgresql:
  parameters:
    # memory (section 4)
    shared_buffers: 4GB                 # restart
    huge_pages: "on"                    # restart; needs vm.nr_hugepages on every server
    effective_cache_size: 12GB
    work_mem: 16MB
    maintenance_work_mem: 1GB
    autovacuum_work_mem: 256MB
    max_connections: 200                # restart
    # WAL and checkpoints (section 8)
    max_wal_size: 6GB
    checkpoint_timeout: 15min
    wal_compression: lz4
    # planner and I/O (Lesson 10.3)
    random_page_cost: 1.1
    effective_io_concurrency: 64
    maintenance_io_concurrency: 64
    # parallelism: 4 vCPUs
    max_parallel_workers: 4
    max_parallel_workers_per_gather: 2
    max_parallel_maintenance_workers: 2
    # observability (Lessons 10.5, 11.3, 11.6, 15.3)
    shared_preload_libraries: pg_stat_statements   # restart
    track_io_timing: "on"
    log_temp_files: 100MB
    log_lock_waits: "on"
    log_min_duration_statement: 500ms
    log_autovacuum_min_duration: 1s
    autovacuum_vacuum_cost_limit: 2000             # Lesson 11.6
    idle_in_transaction_session_timeout: 5min
```

`--apply` **merges** the file into the existing configuration: Lesson 14.5's settings (`wal_level`, `synchronous_mode`, `max_slot_wal_keep_size`, …) stay. `"on"` is quoted because YAML would otherwise read it as the boolean `true` (Patroni accepts both, but the quotes keep `show-config` readable).

Settings that earlier lessons made with `ALTER SYSTEM` (Lessons 10.5, 11.6, 13.3) move into this file or 14.5's `patroni.yml`. On each server, empty `postgresql.auto.conf` afterwards (`ALTER SYSTEM RESET ALL`), or it keeps overriding the DCS on that one node.

Per-role settings aren't server settings, so they stay SQL, in `ops/roles.sql` (Lesson 13.1):

```sql
ALTER ROLE report_user SET work_mem = '64MB';            -- 3 connections × 64 MB (CONNECTION LIMIT 3)
ALTER ROLE shopnest_web SET statement_timeout = '5s';    -- an API query never needs longer
```

Role settings are stored in the database, so they replicate to every server with the data.

### 9.3 Rolling it out

`shared_buffers`, `huge_pages`, `max_connections` and `shared_preload_libraries` need a restart. Lesson 14.5's procedure, one write interruption in total:

```bash
patronictl edit-config --apply ops/patroni/tuning.yml     # reload-level settings apply now
patronictl list                                          # all three: Pending restart
patronictl restart shopnest db2 db3 --pending            # the replicas first
patronictl switchover --leader db1 --candidate db2       # db1 restarts as a replica, with the new settings
patronictl list                                          # nothing pending
```

Before the restart, reserve huge pages on **every** server (`vm.nr_hugepages`), or `huge_pages = on` stops PostgreSQL from starting there. Check `shared_memory_size_in_huge_pages` on one server after the change and add 10%.

After a week, compare: `pg_stat_statements` (mean time of the top queries, `temp_blks_written`), the hit ratio in `pg_stat_database`, `pg_stat_checkpointer` (timed vs requested), and the memory graphs (Lesson 15.3). If a change didn't help, take it back.

### 9.4 The dev `compose.yaml`

The development container gets settings sized for a laptop, on the command line, so that nobody's `ALTER SYSTEM` in a lesson changes them by accident (section 3.3):

```yaml
services:
  db:
    image: postgres:18
    # …everything from Lesson 13.3 stays…
    shm_size: 1gb                         # parallel queries (section 7.1)
    command:
      - -c
      - shared_buffers=1GB
      - -c
      - work_mem=16MB
      - -c
      - maintenance_work_mem=512MB
      - -c
      - effective_cache_size=4GB
      - -c
      - random_page_cost=1.1
      - -c
      - max_wal_size=4GB
      - -c
      - shared_preload_libraries=pg_stat_statements
      - -c
      - pg_stat_statements.track=all
      - -c
      - track_io_timing=on
      - -c
      - log_temp_files=100MB
```

`docker compose up -d` recreates the container with the new options. The data volume stays.

### 9.5 Clean up the lab

```bash
docker rm -f lab151
docker network rm lab151net
```

---

## 10. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| `ALTER SYSTEM` on a server started with `-c` options | The change is silently ignored; `pg_file_settings` even says `applied = t` | Check `pg_settings.source`; one config place per environment |
| `ALTER SYSTEM` on one Patroni node | The setting disappears at the next failover | `patronictl edit-config` |
| Reloading and assuming it applied | `pending_restart = t`, old value still in use | Check `pending_restart`; restart (rolling, with Patroni) |
| `shared_buffers` at 128 MB on a big server | Low hit ratio, more CPU per query | 25% of RAM |
| `shared_buffers` at 75% of RAM | Double caching, no room for sorts and connections, OOM | 25–40% |
| Judging `shared_buffers` by hit ratio alone | Misses served from page cache look like disk reads | Compare throughput and latency, and I/O wait |
| A big global `work_mem` | OOM killer, **every** connection dropped, crash recovery | Small globally; per role for reports; `SET LOCAL` for one query |
| Forgetting `work_mem` is per sort/hash node, per worker | A "64 MB" query uses 400 MB | Count nodes × (1 + workers) |
| Swap enabled on a database server | Memory problems show up as mysterious slowness | `vm.swappiness = 1`, a memory budget |
| Default `/dev/shm` in Docker | `could not resize shared memory segment … No space left on device` | `shm_size: 1gb` |
| Trusting `nproc` in a container | Parallel workers sized for CPUs you don't have | Use the real CPU quota |
| Small `max_wal_size` | `checkpoints are occurring too frequently`, more WAL (full-page images) | 2–3× WAL per `checkpoint_timeout` |
| Huge `max_wal_size` on a single server | Long crash recovery | Balance against recovery time; HA hides it |
| `huge_pages = on` without reserving them | PostgreSQL won't start | `vm.nr_hugepages` ≥ `shared_memory_size_in_huge_pages` |
| Copying a tuning tool's output without measuring | Settings nobody can explain | One change at a time; before/after numbers |

---

## 11. Exercises

**Q1.** A colleague runs `ALTER SYSTEM SET work_mem = '32MB'; SELECT pg_reload_conf();` on the dev container from section 9.4, and `SHOW work_mem` still says `16MB`. Explain, and give two ways to give **one developer** 32 MB without changing anyone else's.

**Q2.** Redo the memory budget (section 4.2) for a **64 GB, 16 vCPU** server with `max_connections = 300`. Give values for `shared_buffers`, `effective_cache_size`, `work_mem`, `maintenance_work_mem`, `autovacuum_work_mem`, `max_parallel_workers` and `max_parallel_workers_per_gather`, and show the total.

**Q3.** `pg_stat_checkpointer` on the primary after one week shows `num_timed = 410`, `num_requested = 1,630`. `max_wal_size` is 6 GB and `checkpoint_timeout` is 15 min. What does it tell you, what would you check next, and what would you change?

**Q4.** Write one query that lists every setting whose value differs from the default, with its source, and flags the ones waiting for a restart. Run it on the lab before and after section 5.

**Q5.** The month-end report runs as `report_user` with `work_mem = 64MB` and uses a **Parallel Hash Join** with 2 workers and a sort after it. What's the most memory one such query can use for sort and hash operations? What about three at once (the role's `CONNECTION LIMIT`)?

**Q6.** Why does `pg_stat_database`'s hit ratio go **down** for a while right after every Patroni switchover, even though no setting changed? What would you tell someone who wants to raise `shared_buffers` because of it?

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** The dev container sets `work_mem=16MB` on the **command line**, which beats `postgresql.auto.conf` (section 3.3). `SELECT source FROM pg_settings WHERE name = 'work_mem'` says `command line`. For one developer:

```sql
ALTER ROLE dev_nadia SET work_mem = '32MB';              -- every session of that role
-- or, in their ~/.psqlrc:
SET work_mem = '32MB';
```

Per role beats the command line (rows 5 and 3 of the list). Per database (`ALTER DATABASE shopnest_dev SET work_mem = …`) would affect everyone using that database.

**A2.** One reasonable answer:

| Part | Setting | Budget |
|---|---|---|
| Shared buffers | `shared_buffers = 16GB` (25%) | 16 GB |
| Connections | 300 × 10 MB | 3 GB |
| Running queries | ~80 at once × 2 nodes × `work_mem = 32MB` | 5 GB |
| Reports | 5 × 2 nodes × 3 (with 2 parallel workers) × 128 MB | 3.75 GB |
| Maintenance | `maintenance_work_mem = 2GB` + 5 autovacuum workers × `autovacuum_work_mem = 512MB` | 4.5 GB |
| OS and other processes | | 2 GB |
| **Total** | | **≈ 34 GB**, leaving ~30 GB of page cache |

`effective_cache_size = 48GB` (75%), `max_parallel_workers = 16`, `max_parallel_workers_per_gather = 4`, `max_worker_processes = 24` (parallel workers + logical replication + extensions; restart). Larger machines can go above 25% for `shared_buffers` if the working set is big; measure with `pg_buffercache` first.

**A3.** 80% of checkpoints are **requested**: 6 GB of WAL arrives in less than 15 minutes most of the time. The server writes more full-page images than needed, and the WAL rate estimate behind `6GB` was wrong (or the load grew). Next: measure the WAL rate at peak (`pg_current_wal_lsn()` twice, or `pg_stat_wal.wal_bytes`), and check `wal_fpi` in `pg_stat_wal` (the share of WAL that is full-page images). Look at what writes so much: a batch job, a bloated index, an import that could use `COPY`. If the rate is real, raise `max_wal_size` to 2–3× the WAL per 15 minutes (it's a reload), making sure `pg_wal`'s disk has room for it plus what replication slots may hold back (Lesson 14.3).

**A4.**

```sql
SELECT name, setting, unit, source, pending_restart
FROM   pg_settings
WHERE  source NOT IN ('default', 'override')
   AND setting IS DISTINCT FROM boot_val
    OR pending_restart
ORDER  BY pending_restart DESC, name;
```

`boot_val` is the built-in default. Filtering on `source` alone would also list settings that `initdb` wrote into `postgresql.conf` with their default values (`max_connections = 100`, …). On the lab at the end of the lesson:

```
            name            |      setting       | unit |       source       | pending_restart
----------------------------+--------------------+------+--------------------+-----------------
 application_name           | psql               |      | client             | f
 default_text_search_config | pg_catalog.english |      | configuration file | f
 lc_messages                | en_US.utf8         |      | configuration file | f
 …
 listen_addresses           | *                  |      | configuration file | f
 log_temp_files             | 102400             | kB   | configuration file | f
 max_wal_size               | 8192               | MB   | configuration file | f
 shared_buffers             | 262144             | 8kB  | configuration file | f
 TimeZone                   | Etc/UTC            |      | configuration file | f
```

The locale and `listen_addresses` lines come from `initdb` and the Docker image; the rest are this lesson's changes. Right after `ALTER SYSTEM SET shared_buffers = …` and a reload, `shared_buffers` moves to the top with `pending_restart = t` and still shows the **old** value until the restart.

**A5.** Per process, a hash may use `work_mem × hash_mem_multiplier` = 128 MB, a sort `work_mem` = 64 MB. A parallel hash join with 2 workers has **3 processes** (leader + 2) sharing one hash table, whose total limit is about 3 × 128 MB = 384 MB (that's the shared table in `/dev/shm`, section 7.1). The sort after the gather runs in the leader: 64 MB. So about **450 MB for one query**, and three at once about **1.35 GB**. That's why the budget in section 4.2 counts reports separately, and why `CONNECTION LIMIT 3` matters as much as `work_mem`.

**A6.** After a switchover, the **new primary** has been a replica. Its shared buffers held the pages that WAL replay touched, not the pages the application reads, and the old primary's cache is gone. For a while, reads miss and go to the page cache or disk, until the cache warms up again. Raising `shared_buffers` doesn't help with that: a bigger empty cache is still empty. Look at the hit ratio over a normal day instead. To warm up faster, `pg_prewarm` with `pg_prewarm.autoprewarm` (it saves the list of cached pages and reloads them at start), or keep the read replicas serving real reads (Lesson 14.3) so their caches stay warm.

</details>

---

## Summary

- A value comes from the **file**, **`ALTER SYSTEM`**, the **command line**, the **database**, the **role**, or the **session**, in increasing priority. `ALTER SYSTEM` was **silently ignored** on a server started with `-c`, and `pg_file_settings` still said `applied = t`: check **`pg_settings.source`**, and keep one place per environment (Patroni's DCS in production, `compose.yaml` in dev).
- `context` says what a change needs; **`pending_restart`** says it hasn't happened yet.
- Budget memory: **shared buffers** (fixed), **~2–10 MB per connection** (measured 1.3 MB idle, 2.2 MB after a few queries), **`work_mem` per sort/hash node per process**, **maintenance**, and the OS page cache for the rest.
- **`shared_buffers` 128 MB → 2 GB**: hit ratio 56% → 97%, but throughput only +22%, because the "misses" came from the page cache. ShopNest: 4 GB (25%), with huge pages.
- **`work_mem = 1GB`** for reports: one report 10% faster; **twenty at once got the server OOM-killed**, every connection dropped, 20 s of crash recovery. With 64 MB, all 20 finished (3 GB of temp files). Small globally, per role for reports, `SET LOCAL` for one query.
- Docker: **`/dev/shm` is 64 MB** (parallel hash: `No space left on device`; use `shm_size`); `nproc` ignores `--cpus`; **swap** hid the memory problem until it was disabled.
- **`max_wal_size` 1 → 8 GB**: no throughput change on a commit-bound disk, but **24% less WAL per transaction**; the cost is crash recovery (1.9 GB of WAL in 8 s). Size it from your peak WAL rate. **`maintenance_work_mem` 1 GB**: index build 4.3× faster.
- ShopNest's settings live in **`ops/patroni/tuning.yml`**, applied with `patronictl edit-config --apply` and a rolling restart with one switchover.

**Next:** [Lesson 15.2: Connection Pooling with PgBouncer](2_connection_pooling_pgbouncer.md). `max_connections = 200` is part of the budget. But four API servers × 50 pods × a pool of 10 is 2,000 connections, and the first one over the limit gets `sorry, too many clients already`. PgBouncer lets 2,000 clients share a few dozen server connections.
