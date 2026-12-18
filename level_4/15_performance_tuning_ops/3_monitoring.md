# Lesson 15.3: Monitoring

> **Level:** Production · **Time:** about 90 minutes · **Needs:** Lessons 10.5 (`pg_stat_statements`), 11.3 (locks), 11.6 (vacuum, wraparound), 11.7 (checkpoints, WAL), 13.1 (roles, `pg_monitor`), 14.3 (`ops/replication_health.sql`), 14.5 (Patroni), 15.1 (log settings), 15.2 (PgBouncer)

## What you'll learn

1. The three layers of database monitoring: **ask now** (`pg_stat_*` views), **read later** (the server log), **watch over time** (metrics, dashboards, alerts)
2. **`ops/monitoring/health.sql`**: eight queries that answer "is the database healthy right now?", used on a real incident
3. What one **forgotten transaction** does: a blocked checkout, a 20-row table grown to 188,000 dead rows, and the alerts that would have caught it
4. **Logging** that helps: `log_line_prefix`, slow queries with their plans (`auto_explain`), lock waits, temp files
5. **`postgres_exporter`** and **`pgbouncer_exporter`** with a least-privilege monitoring role, **Prometheus**, and **14 alert rules**, each tied to a lesson
6. A **Grafana** dashboard that is provisioned from files, not clicked together
7. What ShopNest monitors in production, from which hosts

> 🔄 This lesson adds **`ops/monitoring/health.sql`** (section 3), **`ops/monitoring/shopnest_alerts.yml`** (6.2), **`ops/monitoring/prometheus.yml`** (9.2), **`ops/monitoring/grafana/`** (7) and a **`shopnest_monitor`** role in **`ops/roles.sql`** (2.2). It changes **`ops/pgbouncer/pgbouncer.ini`** (`stats_users`) and **`ops/patroni/tuning.yml`** (`auto_explain`, 4.3).
>
> 🧪 The lab runs in **Podman** (rootless, on Fedora). Every `podman` command works with `docker` too. All output is from PostgreSQL 18.7, postgres_exporter 0.21.1, pgbouncer_exporter, PgBouncer 1.26.2, Prometheus 3.17 and Grafana 13.4.

---

## 1. The ShopNest problem

On a Tuesday afternoon, support gets three tickets in ten minutes: "payment went through but my order still says pending". The on-call engineer checks the API logs: some `UPDATE shop.orders … SET status = 'paid'` calls take 30 seconds and time out. The database server's CPU is at 20%. Disk is fine. Nothing obvious is wrong.

Two hours later someone finds it: an admin-panel page opened a transaction, changed order 42, and never committed. Every payment for order 42 since then has waited for that lock. And `VACUUM` has been unable to clean up anything changed since the transaction began, on **every** table in the cluster.

None of it was hard to see. Nobody was looking. This lesson sets up the looking:

| Layer | Answers | Tools |
|---|---|---|
| **Ask now** | What is happening at this moment? | `pg_stat_activity`, `pg_locks`, `pg_stat_*` views, `health.sql` |
| **Read later** | What happened at 14:03, and with which query? | The server log: slow queries, plans, lock waits, autovacuum |
| **Watch over time** | Is anything getting worse? Wake someone if it is | Exporters → Prometheus → alerts; Grafana dashboards |

---

## 2. Lab setup

### 2.1 The server

A PostgreSQL 18 server with Lesson 15.1's observability settings, plus `auto_explain` (section 4.3):

```bash
podman network create --subnet 10.15.3.0/24 lab153net
podman run -d --name lab153db --network lab153net --ip 10.15.3.5 --cpus 2 --memory 2g --shm-size 256m \
  -e POSTGRES_PASSWORD=postgres docker.io/library/postgres:18 \
  -c shared_preload_libraries=pg_stat_statements,auto_explain -c track_io_timing=on \
  -c log_min_duration_statement=200ms -c auto_explain.log_min_duration=500ms \
  -c auto_explain.log_analyze=on -c auto_explain.log_buffers=on \
  -c log_lock_waits=on -c log_temp_files=10MB -c log_autovacuum_min_duration=1s \
  -c "log_line_prefix=%m [%p] %q%u@%d %a "
```

Podman needs the full image name (`docker.io/library/postgres:18`) unless your `registries.conf` lists Docker Hub for short names. Rootless Podman applies `--cpus` and `--memory` through cgroups v2, as Docker does.

### 2.2 The monitoring role

Monitoring tools should see everything and change nothing. PostgreSQL has a built-in role for exactly that, **`pg_monitor`**: it can read every `pg_stat_*` view, every session's query text, and `pg_stat_statements`, without owning or reading any table. Add to Lesson 13.1's `ops/roles.sql`:

```sql
-- ops/roles.sql (Lesson 15.3): the role exporters and dashboards log in as
SELECT 'CREATE ROLE shopnest_monitor LOGIN CONNECTION LIMIT 5'
WHERE  NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'shopnest_monitor') \gexec
ALTER ROLE shopnest_monitor PASSWORD :'monitor_pw';
GRANT pg_monitor TO shopnest_monitor;
```

`CONNECTION LIMIT 5`: an exporter that leaks connections can't eat the server's slots. The lab's setup, with lab-only passwords:

```sql
-- lab153/setup.sql (lab-only passwords)
CREATE ROLE shopnest_web     LOGIN PASSWORD 'web_pw';
CREATE ROLE report_user      LOGIN PASSWORD 'report_pw';
CREATE ROLE shopnest_monitor LOGIN PASSWORD 'monitor_pw' CONNECTION LIMIT 5 IN ROLE pg_monitor;
CREATE DATABASE shopnest_dev;
CREATE DATABASE bench OWNER shopnest_web;
\c shopnest_dev
CREATE EXTENSION pg_stat_statements;
CREATE SCHEMA shop;
CREATE TABLE shop.orders (
  id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  public_id   uuid NOT NULL DEFAULT uuidv7() UNIQUE,
  customer_id bigint NOT NULL,
  status      text NOT NULL DEFAULT 'pending',
  total       numeric(10,2) NOT NULL,
  created_at  timestamptz NOT NULL DEFAULT now()
);
INSERT INTO shop.orders (customer_id, status, total, created_at)
SELECT 1 + g % 20000, (ARRAY['pending','paid','shipped','delivered'])[1 + g % 4], 10 + g % 90,
       now() - (g % 365) * interval '1 day'
FROM generate_series(1, 500000) g;
VACUUM ANALYZE shop.orders;
GRANT USAGE ON SCHEMA shop TO shopnest_web, report_user;
GRANT SELECT, INSERT, UPDATE ON shop.orders TO shopnest_web;
GRANT SELECT ON shop.orders TO report_user;
```

```bash
podman exec -i lab153db psql -U postgres -q -v ON_ERROR_STOP=1 < setup.sql
podman exec lab153db pgbench -U shopnest_web -h localhost -i -s 20 -q bench
podman exec lab153db psql -U postgres -d bench -c "CREATE EXTENSION pg_stat_statements"
```

### 2.3 Tuesday afternoon, recreated

A steady background load (300 transactions per second), the admin panel's forgotten transaction, a payment stuck behind it, and an analyst's report:

```bash
PG=docker.io/library/postgres:18
podman run -d --name lab153load --network lab153net -e PGPASSWORD=web_pw $PG \
  pgbench -h 10.15.3.5 -U shopnest_web -c 6 -j 2 -T 3600 -R 300 bench

podman run -d --name lab153idle --network lab153net -e PGPASSWORD=web_pw $PG \
  psql "host=10.15.3.5 dbname=shopnest_dev user=shopnest_web application_name=admin-panel" \
  -c "BEGIN" -c "UPDATE shop.orders SET status = 'cancelled' WHERE id = 42" -c "\! sleep 3600"

podman run -d --name lab153blocked --network lab153net -e PGPASSWORD=web_pw $PG \
  psql "host=10.15.3.5 dbname=shopnest_dev user=shopnest_web application_name=checkout-api" \
  -c "UPDATE shop.orders SET status = 'paid' WHERE id = 42"
```

`application_name` is the most useful thing a client can set for monitoring: it shows up in every view and log line below. Set it in every app's connection string (`?application_name=checkout-api`) or pool config.

---

## 3. Ask now: `ops/monitoring/health.sql`

### 3.1 The view behind everything: `pg_stat_activity`

One row per server process: who, from where, in which state, waiting for what, running which query.

```sql
SELECT pid, usename, application_name, state,
       wait_event_type || ':' || wait_event AS wait,
       clock_timestamp() - xact_start AS xact_age, left(query, 40) AS query
FROM   pg_stat_activity
WHERE  backend_type = 'client backend' AND pid <> pg_backend_pid()
ORDER  BY xact_start NULLS LAST;
```

```
 pid |   usename    | application_name |        state        |        wait        |    xact_age     |                  query
-----+--------------+------------------+---------------------+--------------------+-----------------+------------------------------------------
  91 | shopnest_web | admin-panel      | idle in transaction | Client:ClientRead  | 00:00:07.68785  | UPDATE shop.orders SET status = 'cancell
  92 | shopnest_web | checkout-api     | active              | Lock:transactionid | 00:00:05.407492 | UPDATE shop.orders SET status = 'paid' W
  89 | shopnest_web | pgbench          | active              | LWLock:WALWrite    | 00:00:00.00191  | END;
  86 | shopnest_web | pgbench          | active              | IO:WalSync         | 00:00:00.00092  | END;
  …
```

| `state` | Means |
|---|---|
| `active` | Running a query (possibly waiting: see `wait_event`) |
| `idle` | Connected, no transaction open. Normal for pooled connections |
| `idle in transaction` | **A transaction is open and nothing is running.** The client is thinking, or forgot. Locks and the snapshot are held |
| `idle in transaction (aborted)` | Same, after an error: waiting for a `ROLLBACK` |

`wait_event_type` says what an `active` query is waiting for: `Lock` (a heavyweight lock, Lesson 11.3), `LWLock` (internal short locks; `WALWrite` here is commits queueing for the WAL), `IO` (disk), `Client` (waiting for the client to send something), `IPC` (another process, e.g. a synchronous standby). An `active` query with no wait event is using CPU.

`query` is the **current or last** statement. For the admin panel, it's the `UPDATE` it ran a while ago, not something running now.

Use `clock_timestamp()`, not `now()`, for ages: `now()` is when your own transaction started, so a session that started after it gets a negative age.

### 3.2 The file

```sql
-- ops/monitoring/health.sql: "is the database healthy right now?" (Lesson 15.3)
-- Run as a member of pg_monitor:  psql -U shopnest_monitor -d shopnest_dev -f ops/monitoring/health.sql
\pset footer off

\echo '== 1. Connections: how many, doing what'
SELECT count(*) FILTER (WHERE state = 'active')                        AS active,
       count(*) FILTER (WHERE state = 'idle')                          AS idle,
       count(*) FILTER (WHERE state LIKE 'idle in transaction%')       AS idle_in_xact,
       count(*) FILTER (WHERE wait_event_type = 'Lock')                AS waiting_on_lock,
       count(*)                                                        AS total,
       current_setting('max_connections')::int                         AS max_connections
FROM   pg_stat_activity WHERE backend_type = 'client backend';

\echo '== 2. Oldest transactions (> 1 min): they block VACUUM and hold locks'
SELECT pid, usename, application_name, state,
       date_trunc('second', clock_timestamp() - xact_start)  AS xact_age,
       date_trunc('second', clock_timestamp() - state_change) AS in_state_for,
       left(query, 50) AS last_query
FROM   pg_stat_activity
WHERE  xact_start < clock_timestamp() - interval '1 minute'
ORDER  BY xact_start;

\echo '== 3. Who is blocked, and by whom'
SELECT blocked.pid                     AS blocked_pid,
       blocked.application_name        AS blocked_app,
       date_trunc('second', clock_timestamp() - blocked.query_start) AS waiting_for,
       left(blocked.query, 40)         AS blocked_query,
       blocker.pid                     AS blocker_pid,
       blocker.application_name        AS blocker_app,
       blocker.state                   AS blocker_state,
       left(blocker.query, 40)         AS blocker_last_query
FROM   pg_stat_activity blocked
JOIN   LATERAL unnest(pg_blocking_pids(blocked.pid)) AS b(pid) ON true
JOIN   pg_stat_activity blocker ON blocker.pid = b.pid
ORDER  BY waiting_for DESC;

\echo '== 4. Per database since the last stats reset'
SELECT datname,
       xact_commit, xact_rollback,
       round(100.0 * blks_hit / nullif(blks_hit + blks_read, 0), 2) AS cache_hit_pct,
       deadlocks, conflicts, temp_files, pg_size_pretty(temp_bytes) AS temp,
       date_trunc('second', stats_reset) AS stats_reset
FROM   pg_stat_database WHERE datname IN ('shopnest_dev', 'bench');

\echo '== 5. Transaction ID age: autovacuum must freeze before 2 billion (Lesson 11.6)'
SELECT datname, age(datfrozenxid) AS xid_age,
       round(100.0 * age(datfrozenxid) / 2000000000, 1) AS pct_to_wraparound
FROM   pg_database ORDER BY 2 DESC LIMIT 3;

\echo '== 6. Tables that need vacuum'
SELECT schemaname || '.' || relname AS table_name, n_live_tup, n_dead_tup,
       round(100.0 * n_dead_tup / nullif(n_live_tup + n_dead_tup, 0), 1) AS dead_pct,
       date_trunc('second', greatest(last_autovacuum, last_vacuum)) AS last_vacuum
FROM   pg_stat_user_tables
WHERE  n_dead_tup > 1000
ORDER  BY n_dead_tup DESC LIMIT 5;

\echo '== 7. Top 5 queries by total time (pg_stat_statements, Lesson 10.5)'
SELECT calls, round(total_exec_time)::bigint AS total_ms, round(mean_exec_time::numeric, 2) AS mean_ms,
       rows, left(regexp_replace(query, '\s+', ' ', 'g'), 60) AS query
FROM   pg_stat_statements ORDER BY total_exec_time DESC LIMIT 5;

\echo '== 8. Checkpoints and WAL (Lessons 11.7, 15.1)'
SELECT num_timed, num_requested, buffers_written,
       (SELECT pg_size_pretty(wal_bytes) FROM pg_stat_wal) AS wal_since_reset,
       (SELECT wal_fpi FROM pg_stat_wal) AS full_page_images
FROM   pg_stat_checkpointer;
```

Replication health is Lesson 14.3's `ops/replication_health.sql`; run both.

### 3.3 Running it on the incident

A minute and a half after the admin panel's `UPDATE`:

```bash
podman exec -i -e PGPASSWORD=monitor_pw lab153db psql -h localhost -U shopnest_monitor -d shopnest_dev < health.sql
```

```
== 1. Connections: how many, doing what
 active | idle | idle_in_xact | waiting_on_lock | total | max_connections
--------+------+--------------+-----------------+-------+-----------------
      8 |    0 |            1 |               1 |     9 |             100

== 2. Oldest transactions (> 1 min): they block VACUUM and hold locks
 pid |   usename    | application_name |        state        | xact_age | in_state_for |                     last_query
-----+--------------+------------------+---------------------+----------+--------------+----------------------------------------------------
  91 | shopnest_web | admin-panel      | idle in transaction | 00:01:26 | 00:01:26     | UPDATE shop.orders SET status = 'cancelled' WHERE
  92 | shopnest_web | checkout-api     | active              | 00:01:24 | 00:01:24     | UPDATE shop.orders SET status = 'paid' WHERE id =

== 3. Who is blocked, and by whom
 blocked_pid | blocked_app  | waiting_for |              blocked_query               | blocker_pid | blocker_app |    blocker_state    |            blocker_last_query
-------------+--------------+-------------+------------------------------------------+-------------+-------------+---------------------+------------------------------------------
          92 | checkout-api | 00:01:24    | UPDATE shop.orders SET status = 'paid' W |          91 | admin-panel | idle in transaction | UPDATE shop.orders SET status = 'cancell

== 4. Per database since the last stats reset
   datname    | xact_commit | xact_rollback | cache_hit_pct | deadlocks | conflicts | temp_files |  temp   | stats_reset
--------------+-------------+---------------+---------------+-----------+-----------+------------+---------+-------------
 shopnest_dev |          26 |             0 |        100.00 |         0 |         0 |          1 | 6836 kB |
 bench        |       25257 |             0 |         93.59 |         0 |         0 |          4 | 38 MB   |

== 5. Transaction ID age: autovacuum must freeze before 2 billion (Lesson 11.6)
   datname    | xid_age | pct_to_wraparound
--------------+---------+-------------------
 postgres     |   25272 |               0.0
 shopnest_dev |   25272 |               0.0
 template1    |   25272 |               0.0

== 6. Tables that need vacuum
 table_name | n_live_tup | n_dead_tup | dead_pct | last_vacuum
------------+------------+------------+----------+-------------

== 7. Top 5 queries by total time (pg_stat_statements, Lesson 10.5)
 calls | total_ms | mean_ms |  rows   |                            query
-------+----------+---------+---------+--------------------------------------------------------------
 25216 |    26996 |    1.07 |   25216 | UPDATE pgbench_branches SET bbalance = bbalance + $1 WHERE b
 25216 |     4080 |    0.16 |   25216 | UPDATE pgbench_tellers SET tbalance = tbalance + $1 WHERE ti
     1 |     2475 | 2474.66 |  500000 | INSERT INTO shop.orders (customer_id, status, total, created
     1 |     1934 | 1933.71 | 2000000 | copy pgbench_accounts from stdin with (freeze on)
 25216 |     1115 |    0.04 |   25216 | UPDATE pgbench_accounts SET abalance = abalance + $1 WHERE a

== 8. Checkpoints and WAL (Lessons 11.7, 15.1)
 num_timed | num_requested | buffers_written | wal_since_reset | full_page_images
-----------+---------------+-----------------+-----------------+------------------
         0 |             1 |               0 | 398 MB          |             8260
```

Sections 2 and 3 tell the whole story in two rows: `admin-panel` (pid 91) has had a transaction open for 86 seconds, doing nothing, and `checkout-api` (pid 92) has waited 84 seconds for it. The fix is a decision for a person: end the blocker's transaction, or wait for whoever owns it.

```sql
SELECT pg_terminate_backend(91);       -- the admin panel's session; its UPDATE is rolled back
```

```
UPDATE 1                               ← printed by the checkout session, which was waiting
```

`pg_cancel_backend(pid)` stops a running **query**; it does nothing to an idle session holding a transaction. `pg_terminate_backend(pid)` ends the session. Members of `pg_signal_backend` (Lesson 13.1) can do this to non-superusers' sessions.

Before terminating it, look at what else that one transaction was doing.

### 3.4 What one forgotten transaction does to vacuum

Section 6 was empty at 86 seconds. Ten minutes later, in the **other** database:

```sql
-- in bench
SELECT relname, n_live_tup, n_dead_tup, last_autovacuum FROM pg_stat_user_tables
WHERE  relname IN ('pgbench_tellers','pgbench_branches','pgbench_accounts') ORDER BY n_dead_tup DESC;
```

```
     relname      | n_live_tup | n_dead_tup |        last_autovacuum
------------------+------------+------------+-------------------------------
 pgbench_accounts |    1999999 |     190443 |
 pgbench_branches |         20 |     184614 | 2026-12-18 02:44:45.497903+00
 pgbench_tellers  |        200 |     131355 | 2026-12-18 02:44:45.545966+00
```

**A table with 20 live rows has 184,614 dead ones**, and autovacuum ran a minute ago. Why didn't it clean up?

```sql
VACUUM (VERBOSE) pgbench_branches;
```

```
pages: 0 removed, 838 remain, 838 scanned (100.00% of total), 0 eagerly scanned
tuples: 0 removed, 188791 remain, 188771 are dead but not yet removable
removable cutoff: 848, which was 194761 XIDs old when operation ended
```

```sql
SELECT pid, application_name, backend_xid, backend_xmin FROM pg_stat_activity
WHERE  backend_xid IS NOT NULL OR backend_xmin IS NOT NULL ORDER BY xact_start LIMIT 1;
```

```
 pid | application_name | backend_xid | backend_xmin
-----+------------------+-------------+--------------
  91 | admin-panel      |         848 |
```

The **removable cutoff** is transaction 848: the admin panel's. A dead row can only be removed when no transaction could still see it (Lesson 11.1), and transaction 848 is still open, in a **different database**. The cutoff is cluster-wide. So every row updated since then, in every database, is kept. The 20-row table grew to **838 pages** (6.5 MB), and every query on it reads all of them.

After terminating pid 91:

```
tuples: 469 removed, 60 remain, 14 are dead but not yet removable
removable cutoff: 198216, which was 20 XIDs old when operation ended
pages: 0 removed, 849 remain
```

The cutoff jumped to the present, and the dead rows went away (most were already cleaned up by page pruning before `VACUUM` got there). But the table **stays at 849 pages**: `VACUUM` makes the space reusable, it doesn't give it back (Lesson 11.6). The bloat outlives the incident.

Two defences, both from earlier lessons:

- **`idle_in_transaction_session_timeout = 5min`** (Lesson 15.1) ends such sessions automatically.
- **An alert on old transactions** (section 6.2), long before five minutes of damage. The lab sets the timeout to `0` (off), so the incident can happen.

---

## 4. Read later: the server log

`pg_stat_activity` shows the present. When someone asks "why was checkout slow at 14:03?", the answer is in the log, if the log was set up to keep it.

### 4.1 `log_line_prefix`

The default prefix is only a timestamp and process ID. ShopNest's, set in section 2.1:

```
log_line_prefix = '%m [%p] %q%u@%d %a '
```

| Escape | Value |
|---|---|
| `%m` | Timestamp with milliseconds |
| `%p` | Process ID: matches `pg_stat_activity.pid` |
| `%q` | Stops here for background processes (no user or database) |
| `%u@%d` | User and database |
| `%a` | `application_name` |

### 4.2 Lock waits

`log_lock_waits = on` logs any lock wait longer than `deadlock_timeout` (1 s):

```
2026-12-18 02:34:29.055 UTC [92] shopnest_web@shopnest_dev checkout-api LOG:  process 92 still waiting for ShareLock on transaction 848 after 1000.043 ms
2026-12-18 02:34:29.055 UTC [92] shopnest_web@shopnest_dev checkout-api DETAIL:  Process holding the lock: 91. Wait queue: 92.
```

Who waited, who held it, from the first second. With the prefix, `grep checkout-api` finds every wait the API had today.

### 4.3 Slow queries, with their plans: `auto_explain`

`log_min_duration_statement = 200ms` logs every statement slower than 200 ms, with its duration. That tells you *what* was slow. **`auto_explain`** also logs *why*: the execution plan, as `EXPLAIN (ANALYZE, BUFFERS)` would show it, for statements slower than `auto_explain.log_min_duration`. The analyst's report:

```
2026-12-18 02:36:06.282 UTC [105] report_user@shopnest_dev metabase LOG:  duration: 655.382 ms  plan:
	Query Text: SELECT customer_id, sum(total) OVER (PARTITION BY customer_id ORDER BY created_at) FROM shop.orders ORDER BY 2 DESC LIMIT 3
	Limit  (cost=84201.33..84201.34 rows=3 width=48) (actual time=655.369..655.371 rows=3.00 loops=1)
	  Buffers: shared hit=10 read=5154, temp read=1898 written=1905
	  I/O Timings: shared read=8.185, temp read=2.630 write=7.816
	  ->  Sort  (cost=84201.33..85451.33 rows=500000 width=48) (actual time=655.368..655.369 rows=3.00 loops=1)
	        Sort Key: (sum(total) OVER w1) DESC
	        Sort Method: top-N heapsort  Memory: 25kB
	        ->  WindowAgg  (cost=67738.94..77738.92 rows=500000 width=48) (actual time=170.171..570.629 rows=500000.00 loops=1)
	              Window: w1 AS (PARTITION BY orders.customer_id ORDER BY orders.created_at)
	              ->  Sort  (cost=67738.92..68988.92 rows=500000 width=21) (actual time=170.151..269.805 rows=500000.00 loops=1)
	                    Sort Key: customer_id, created_at
	…
2026-12-18 02:36:06.284 UTC [105] report_user@shopnest_dev metabase LOG:  duration: 661.240 ms  statement: SELECT customer_id, sum(total) OVER …
```

Everything Lesson 10.1 taught you to read, captured when it happened: the temp spill (`temp written=1905`), the time per node, the I/O timing (`track_io_timing`). Nobody has to reproduce it.

`auto_explain.log_analyze = on` adds measurement overhead to **every** statement (the timing is collected in case the statement turns out slow). On a busy server, sample it:

```
auto_explain.log_min_duration = 500ms
auto_explain.log_analyze = on
auto_explain.log_timing = off        # row counts per node, without per-node timing (much cheaper)
auto_explain.sample_rate = 0.1       # only consider 10% of statements
```

`auto_explain` goes in `shared_preload_libraries` (a restart), next to `pg_stat_statements`. Add it to Lesson 15.1's `ops/patroni/tuning.yml`:

```yaml
    shared_preload_libraries: pg_stat_statements,auto_explain
    auto_explain.log_min_duration: 500ms
    auto_explain.log_analyze: "on"
    auto_explain.log_timing: "off"
    auto_explain.log_buffers: "on"
    auto_explain.sample_rate: 0.1
```

### 4.4 Everything else worth logging

| Setting | ShopNest | Logs |
|---|---|---|
| `log_min_duration_statement` | 500ms (Lesson 15.1) | Slow statements, with parameters |
| `auto_explain.*` | above | Their plans |
| `log_lock_waits` | on | Lock waits > 1 s |
| `log_temp_files` | 100MB | Big spills (Lesson 15.1, section 6.4) |
| `log_autovacuum_min_duration` | 1s | What each slow autovacuum did, including "dead but not yet removable" |
| `log_checkpoints` | on (default) | Each checkpoint, and "too frequently" warnings |
| `log_connections` | `authentication,authorization` (Lesson 13.3) | Who logged in, and which `pg_hba.conf` line matched |

The log is only useful if it's kept and searchable. On the servers, PostgreSQL writes to journald (or files via `logging_collector`); ShopNest ships it to its central log system with the rest of the application logs. `log_destination = 'jsonlog'` (PostgreSQL 15+) writes one JSON object per line, which log systems parse without regular expressions.

---

## 5. Watch over time: exporters and Prometheus

Views and logs answer questions you thought to ask. Metrics record numbers **all the time**, so you can see trends ("dead rows have been rising since Monday") and get woken up by rules instead of tickets.

```
 db1 / db2 / db3                                  monitoring host
 ┌────────────────────────────────────────┐      ┌──────────────────────────────────────┐
 │ PostgreSQL ◄── postgres_exporter :9187 │◄─────┤ Prometheus: scrapes every 15 s,      │
 │ PgBouncer  ◄── pgbouncer_exporter :9127│◄─────┤   stores time series, evaluates rules │──► Alertmanager ──► pager, chat
 │ Patroni /metrics :8008                 │◄─────┤                                       │
 │ node_exporter :9100 (CPU, RAM, disk)   │◄─────┤                                       │
 └────────────────────────────────────────┘      │ Grafana: dashboards (queries Prometheus)│
                                                 └──────────────────────────────────────┘
```

An **exporter** is a small HTTP server that, when Prometheus asks, runs queries against the system it watches and answers with plain-text metrics.

### 5.1 `postgres_exporter`

```bash
podman run -d --name lab153pgexp --network lab153net --ip 10.15.3.20 \
  -e DATA_SOURCE_URI="10.15.3.5:5432/shopnest_dev?sslmode=disable" \
  -e DATA_SOURCE_USER=shopnest_monitor -e DATA_SOURCE_PASS=monitor_pw \
  quay.io/prometheuscommunity/postgres-exporter:latest \
  --collector.stat_statements --collector.stat_statements.include_query \
  --collector.long_running_transactions --collector.stat_checkpointer \
  --collector.database_wraparound --collector.replication_slots
```

Several collectors are **off by default**: without the flags above there were no checkpointer, wraparound, slot or `pg_stat_statements` metrics. `stat_checkpointer` matters on PostgreSQL 17+: checkpoint counters moved out of `pg_stat_bgwriter` (Lesson 11.7), and the default `stat_bgwriter` collector no longer has them.

What it answers, a few lines of many:

```bash
podman run --rm --network lab153net docker.io/curlimages/curl:latest -s http://10.15.3.20:9187/metrics | grep -E '^pg_(up|long_running|stat_activity_max_tx_duration)'
```

```
pg_long_running_transactions 2
pg_long_running_transactions_oldest_timestamp_seconds 161.388945
pg_stat_activity_max_tx_duration{application_name="admin-panel",backend_type="client backend",datname="shopnest_dev",state="idle in transaction",usename="shopnest_web",wait_event="ClientRead",wait_event_type="Client"} 161.40167
pg_stat_activity_max_tx_duration{application_name="checkout-api",backend_type="client backend",datname="shopnest_dev",state="active",usename="shopnest_web",wait_event="transactionid",wait_event_type="Lock"} 159.121312
pg_up 1
```

The incident from section 3, as numbers Prometheus can alert on. Other useful families: `pg_stat_database_*` (commits, rollbacks, blocks hit/read, deadlocks, temp bytes), `pg_stat_user_tables_*` (dead rows, autovacuum counts), `pg_replication_lag_seconds`, `pg_replication_slots_pg_wal_lsn_diff` (WAL held by each slot), `pg_database_wraparound_age_datfrozenxid`, `pg_stat_statements_seconds_total` (per query, with `include_query` the text too).

Two things to know:

- **Per-table statistics come only from the database the exporter connects to.** This one connects to `shopnest_dev`, so `bench`'s bloated `pgbench_branches` (section 3.4) never appeared in `pg_stat_user_tables_n_dead_tup`. Database-wide views (`pg_stat_activity`, `pg_stat_database`, `pg_database`) cover the whole server. For per-table metrics from several databases, run one exporter per database or use `--auto-discover-databases`.
- `include_query` puts query text into metric labels. Text can contain literals; `pg_stat_statements` normalizes most constants to `$1`, but review what you expose.

### 5.2 `pgbouncer_exporter`

It connects to PgBouncer's admin console (Lesson 15.2) as a **stats user**. Add `shopnest_monitor` to `stats_users` in `ops/pgbouncer/pgbouncer.ini`:

```ini
stats_users = shopnest_pgbouncer, shopnest_monitor
```

`shopnest_monitor` is a normal PostgreSQL role, so PgBouncer checks its password with `auth_query` like any client. In the lab, PgBouncer (Lesson 15.2's image and config, with a small `bench` pool so clients queue) and the exporter:

```bash
podman run -d --name lab153pgbexp --network lab153net --ip 10.15.3.21 \
  quay.io/prometheuscommunity/pgbouncer-exporter:latest \
  --pgBouncer.connectionString="postgres://shopnest_monitor:monitor_pw@10.15.3.6:6432/pgbouncer?sslmode=disable"
```

```
pgbouncer_up 1
pgbouncer_version_info{version="PgBouncer 1.26.2"} 1
pgbouncer_databases_pool_size{database="bench",…} 4
pgbouncer_pools_client_waiting_connections{database="bench",user="shopnest_web"} 36
pgbouncer_pools_client_maxwait_seconds{database="bench",user="shopnest_web"} 1
```

### 5.3 Prometheus

```yaml
# lab153/prometheus/prometheus.yml (Lesson 15.3)
global:
  scrape_interval: 15s
  evaluation_interval: 15s

rule_files:
  - /etc/prometheus/shopnest_alerts.yml

scrape_configs:
  - job_name: postgres
    static_configs:
      - targets: ['10.15.3.20:9187']
        labels: { instance: db1 }
  - job_name: pgbouncer
    static_configs:
      - targets: ['10.15.3.21:9127']
        labels: { instance: db1 }
```

```bash
podman run --rm -v "$PWD/prometheus:/etc/prometheus:ro,Z" --entrypoint promtool \
  docker.io/prom/prometheus:latest check config /etc/prometheus/prometheus.yml
podman run -d --name lab153prom --network lab153net --ip 10.15.3.30 \
  -v "$PWD/prometheus:/etc/prometheus:ro,Z" docker.io/prom/prometheus:latest --config.file=/etc/prometheus/prometheus.yml
```

```
Checking /etc/prometheus/shopnest_alerts.yml
  SUCCESS: 14 rules found
```

Run `promtool check` before every change to the rules: a broken rule file stops Prometheus from loading **any** rules.

---

## 6. Alerts

### 6.1 What deserves an alert

An alert should mean "a person must act". Every alert that fires without needing action teaches people to ignore alerts. ShopNest's rules:

- **Page** (wake someone): the database or PgBouncer is down; wraparound is getting close.
- **Warn** (look today): long transactions, lock waits, deadlocks, inactive slots, lag, waiting clients.
- **Info** (look this week): checkpoint tuning, bloat.

And each alert names the lesson that explains the fix.

### 6.2 `ops/monitoring/shopnest_alerts.yml`

```yaml
# ops/monitoring/shopnest_alerts.yml: ShopNest's PostgreSQL alerts (Lesson 15.3).
# Each alert names the lesson that explains the problem. Thresholds are starting points: tune them.
groups:
  - name: postgres
    rules:
      - alert: PostgresDown
        expr: pg_up == 0
        for: 1m
        labels: { severity: page }
        annotations:
          summary: "PostgreSQL on {{ $labels.instance }} is not answering the exporter"

      - alert: PostgresConnectionsNearLimit           # Lesson 15.2
        expr: sum by (instance) (pg_stat_activity_count) / on (instance) pg_settings_max_connections > 0.8
        for: 5m
        labels: { severity: warn }
        annotations:
          summary: "{{ $labels.instance }}: {{ $value | humanizePercentage }} of max_connections in use"

      - alert: PostgresLongTransaction                # Lessons 11.6, 15.1 (idle_in_transaction_session_timeout)
        expr: max by (instance, datname, application_name, state) (pg_stat_activity_max_tx_duration{state=~"active|idle in transaction"}) > 300
        for: 1m
        labels: { severity: warn }
        annotations:
          summary: "{{ $labels.instance }}: a transaction from '{{ $labels.application_name }}' ({{ $labels.state }}) has been open {{ $value | humanizeDuration }}"

      - alert: PostgresSessionsWaitingOnLocks         # Lessons 11.3, 12.4
        expr: sum by (instance, datname) (pg_stat_activity_count{wait_event_type="Lock"}) > 0
        for: 2m
        labels: { severity: warn }
        annotations:
          summary: "{{ $labels.instance }}/{{ $labels.datname }}: {{ $value }} sessions waiting on a lock for 2+ minutes"

      - alert: PostgresDeadlocks                      # Lesson 11.4
        expr: increase(pg_stat_database_deadlocks[10m]) > 0
        labels: { severity: warn }
        annotations:
          summary: "{{ $labels.instance }}/{{ $labels.datname }}: {{ $value }} deadlocks in 10 minutes"

      - alert: PostgresXidWraparoundApproaching       # Lesson 11.6
        expr: max by (instance, datname) (pg_database_wraparound_age_datfrozenxid) > 1000000000
        labels: { severity: page }
        annotations:
          summary: "{{ $labels.instance }}/{{ $labels.datname }}: transaction ID age {{ $value }} (50% of the way to wraparound)"

      - alert: PostgresInactiveReplicationSlot        # Lessons 14.3, 14.4
        expr: pg_replication_slots_active == 0
        for: 10m
        labels: { severity: warn }
        annotations:
          summary: "{{ $labels.instance }}: slot {{ $labels.slot_name }} is inactive and holding WAL"

      - alert: PostgresSlotHoldingLotsOfWAL           # Lesson 14.3 (max_slot_wal_keep_size)
        expr: pg_replication_slots_pg_wal_lsn_diff > 5e9
        labels: { severity: warn }
        annotations:
          summary: "{{ $labels.instance }}: slot {{ $labels.slot_name }} holds {{ $value | humanize1024 }}B of WAL"

      - alert: PostgresReplicationLag                 # Lesson 14.3
        expr: pg_replication_lag_seconds > 30 and pg_replication_is_replica == 1
        for: 2m
        labels: { severity: warn }
        annotations:
          summary: "{{ $labels.instance }} is {{ $value | humanizeDuration }} behind"

      - alert: PostgresTooManyRequestedCheckpoints    # Lessons 11.7, 15.1
        expr: >
          rate(pg_stat_checkpointer_num_requested_total[1h])
          / (rate(pg_stat_checkpointer_num_requested_total[1h]) + rate(pg_stat_checkpointer_num_timed_total[1h])) > 0.5
        for: 1h
        labels: { severity: info }
        annotations:
          summary: "{{ $labels.instance }}: most checkpoints are requested by WAL volume: max_wal_size too small?"

      - alert: PostgresTableBloating                  # Lesson 11.6
        expr: >
          pg_stat_user_tables_n_dead_tup > 10000
          and pg_stat_user_tables_n_dead_tup / (pg_stat_user_tables_n_live_tup + pg_stat_user_tables_n_dead_tup) > 0.2
        for: 15m
        labels: { severity: info }
        annotations:
          summary: "{{ $labels.instance }}: {{ $labels.schemaname }}.{{ $labels.relname }} has {{ $value }} dead rows"

      - alert: PostgresExporterErrors
        expr: pg_exporter_last_scrape_error == 1
        for: 5m
        labels: { severity: warn }
        annotations:
          summary: "postgres_exporter on {{ $labels.instance }} can't read some statistics (permissions?)"

  - name: pgbouncer
    rules:
      - alert: PgBouncerDown
        expr: pgbouncer_up == 0
        for: 1m
        labels: { severity: page }
        annotations:
          summary: "PgBouncer on {{ $labels.instance }} is down"

      - alert: PgBouncerClientsWaiting                # Lesson 15.2
        expr: max by (instance, database, user) (pgbouncer_pools_client_maxwait_seconds) >= 1   # whole seconds
        for: 1m
        labels: { severity: warn }
        annotations:
          summary: "{{ $labels.instance }}: clients of {{ $labels.database }}/{{ $labels.user }} wait {{ $value }}s for a server connection"
```

`for:` is how long the condition must hold before the alert **fires**. Until then it's **pending**. It filters out blips: a lock wait of a few seconds is normal; one of two minutes isn't.

### 6.3 The incident, through the alerts

Prometheus's alert list (`/api/v1/alerts`), a few minutes into the incident:

```bash
podman run --rm --network lab153net docker.io/curlimages/curl:latest -s 'http://10.15.3.30:9090/api/v1/alerts' \
  | python3 -c 'import json,sys
for a in json.load(sys.stdin)["data"]["alerts"]:
    print(a["state"].ljust(8), a["labels"]["alertname"].ljust(34), a["annotations"]["summary"])'
```

```
firing   PostgresLongTransaction            db1: a transaction from 'admin-panel' (idle in transaction) has been open 10m 53s
firing   PostgresLongTransaction            db1: a transaction from 'checkout-api' (active) has been open 10m 50s
firing   PostgresSessionsWaitingOnLocks     db1/shopnest_dev: 1 sessions waiting on a lock for 2+ minutes
pending  PostgresInactiveReplicationSlot    db1: slot db4 is inactive and holding WAL
firing   PgBouncerClientsWaiting            db1: clients of bench/shopnest_web wait 1s for a server connection
```

The summaries say which application and how long, so the on-call engineer knows where to look before opening a laptop. (Slot `db4` is a physical slot created in the lab and never used: a replica that was removed without dropping its slot, Lesson 14.3. Its alert fires after 10 minutes.)

A minute after `pg_terminate_backend(91)`, both `PostgresLongTransaction` alerts and the `shopnest_dev` lock alert were gone: Prometheus resolves an alert as soon as its condition stops being true.

One rule was wrong the first time, and the lab caught it. `PgBouncerClientsWaiting` was written as `maxwait > 1`, and never fired, even with 36 clients queueing: the exporter reports `maxwait` in **whole seconds**, and the clients waited about 1 s. `>= 1` fires. Test every new rule against a situation that should trigger it.

### 6.4 Routing: Alertmanager

Prometheus decides **that** an alert fires; **Alertmanager** decides **who hears about it**: `severity: page` to the on-call pager, `warn` to the team's chat channel, `info` to a daily summary. It also groups related alerts (one message for five tables bloating, not five) and silences them during planned maintenance (Lesson 15.4's upgrade window). Its configuration is specific to your pager and chat tools; the labels in the rules above are what it routes on.

---

## 7. Grafana: a dashboard from files

Alerts say something is wrong. A dashboard shows the context: what changed, when, and what else changed at the same time.

### 7.1 Provisioning

Grafana can be configured by clicking, and then the configuration lives only in Grafana's database. ShopNest **provisions** it from files in Git instead, so a rebuilt Grafana comes back identical:

```yaml
# ops/monitoring/grafana/provisioning/datasources/prometheus.yml
apiVersion: 1
datasources:
  - name: Prometheus
    uid: prometheus
    type: prometheus
    access: proxy
    url: http://10.15.3.30:9090          # production: http://mon.shopnest.internal:9090
    isDefault: true
```

```yaml
# ops/monitoring/grafana/provisioning/dashboards/shopnest.yml
apiVersion: 1
providers:
  - name: shopnest
    folder: ShopNest
    type: file
    options:
      path: /var/lib/grafana/dashboards
```

### 7.2 The dashboard

`ops/monitoring/grafana/dashboards/shopnest_health.json`, one panel per line:

```json
{
  "uid": "shopnest-health", "title": "ShopNest database health", "schemaVersion": 39,
  "time": {"from": "now-30m", "to": "now"}, "refresh": "30s",
  "panels": [
    {"title": "PostgreSQL up", "type": "stat", "datasource": {"type": "prometheus", "uid": "prometheus"}, "gridPos": {"x": 0, "y": 0, "w": 4, "h": 4}, "targets": [{"refId": "A", "expr": "pg_up", "legendFormat": ""}], "fieldConfig": {"defaults": {}, "overrides": []}},
    {"title": "PgBouncer up", "type": "stat", "datasource": {"type": "prometheus", "uid": "prometheus"}, "gridPos": {"x": 4, "y": 0, "w": 4, "h": 4}, "targets": [{"refId": "A", "expr": "pgbouncer_up", "legendFormat": ""}], "fieldConfig": {"defaults": {}, "overrides": []}},
    {"title": "Commits / s", "type": "stat", "datasource": {"type": "prometheus", "uid": "prometheus"}, "gridPos": {"x": 8, "y": 0, "w": 4, "h": 4}, "targets": [{"refId": "A", "expr": "sum(rate(pg_stat_database_xact_commit{datname=~\"shopnest_dev|bench\"}[1m]))", "legendFormat": ""}], "fieldConfig": {"defaults": {"unit": "ops"}, "overrides": []}},
    {"title": "Longest open transaction", "type": "stat", "datasource": {"type": "prometheus", "uid": "prometheus"}, "gridPos": {"x": 12, "y": 0, "w": 4, "h": 4}, "targets": [{"refId": "A", "expr": "max(pg_stat_activity_max_tx_duration)", "legendFormat": ""}], "fieldConfig": {"defaults": {"unit": "s"}, "overrides": []}},
    {"title": "Sessions waiting on locks", "type": "stat", "datasource": {"type": "prometheus", "uid": "prometheus"}, "gridPos": {"x": 16, "y": 0, "w": 4, "h": 4}, "targets": [{"refId": "A", "expr": "sum(pg_stat_activity_count{wait_event_type=\"Lock\"})", "legendFormat": ""}], "fieldConfig": {"defaults": {}, "overrides": []}},
    {"title": "Oldest XID age (% of wraparound)", "type": "stat", "datasource": {"type": "prometheus", "uid": "prometheus"}, "gridPos": {"x": 20, "y": 0, "w": 4, "h": 4}, "targets": [{"refId": "A", "expr": "max(pg_database_wraparound_age_datfrozenxid) / 2e9", "legendFormat": ""}], "fieldConfig": {"defaults": {"unit": "percentunit"}, "overrides": []}},
    {"title": "Connections by state", "type": "timeseries", "datasource": {"type": "prometheus", "uid": "prometheus"}, "gridPos": {"x": 0, "y": 4, "w": 12, "h": 8}, "targets": [{"refId": "A", "expr": "sum by (state) (pg_stat_activity_count{backend_type=\"client backend\"})", "legendFormat": "{{state}}"}], "fieldConfig": {"defaults": {}, "overrides": []}},
    {"title": "PgBouncer: clients waiting / max wait", "type": "timeseries", "datasource": {"type": "prometheus", "uid": "prometheus"}, "gridPos": {"x": 12, "y": 4, "w": 12, "h": 8}, "targets": [{"refId": "A", "expr": "sum by (database) (pgbouncer_pools_client_waiting_connections)", "legendFormat": "waiting {{database}}"}, {"refId": "B", "expr": "max by (database) (pgbouncer_pools_client_maxwait_seconds)", "legendFormat": "maxwait s {{database}}"}], "fieldConfig": {"defaults": {}, "overrides": []}},
    {"title": "Cache hit ratio", "type": "timeseries", "datasource": {"type": "prometheus", "uid": "prometheus"}, "gridPos": {"x": 0, "y": 12, "w": 8, "h": 8}, "targets": [{"refId": "A", "expr": "sum by (datname) (rate(pg_stat_database_blks_hit[5m])) / (sum by (datname) (rate(pg_stat_database_blks_hit[5m])) + sum by (datname) (rate(pg_stat_database_blks_read[5m])))", "legendFormat": "{{datname}}"}], "fieldConfig": {"defaults": {"unit": "percentunit"}, "overrides": []}},
    {"title": "Temp files written / s", "type": "timeseries", "datasource": {"type": "prometheus", "uid": "prometheus"}, "gridPos": {"x": 8, "y": 12, "w": 8, "h": 8}, "targets": [{"refId": "A", "expr": "sum by (datname) (rate(pg_stat_database_temp_bytes[5m]))", "legendFormat": "{{datname}}"}], "fieldConfig": {"defaults": {"unit": "Bps"}, "overrides": []}},
    {"title": "Checkpoints: timed vs requested (per hour)", "type": "timeseries", "datasource": {"type": "prometheus", "uid": "prometheus"}, "gridPos": {"x": 16, "y": 12, "w": 8, "h": 8}, "targets": [{"refId": "A", "expr": "increase(pg_stat_checkpointer_num_timed_total[1h])", "legendFormat": "timed"}, {"refId": "B", "expr": "increase(pg_stat_checkpointer_num_requested_total[1h])", "legendFormat": "requested"}], "fieldConfig": {"defaults": {}, "overrides": []}},
    {"title": "Top 5 queries by time spent (s per s)", "type": "timeseries", "datasource": {"type": "prometheus", "uid": "prometheus"}, "gridPos": {"x": 0, "y": 20, "w": 12, "h": 8}, "targets": [{"refId": "A", "expr": "topk(5, sum by (queryid, query) (rate(pg_stat_statements_seconds_total[5m])))", "legendFormat": "{{query}}"}], "fieldConfig": {"defaults": {}, "overrides": []}},
    {"title": "Dead rows, top 5 tables", "type": "timeseries", "datasource": {"type": "prometheus", "uid": "prometheus"}, "gridPos": {"x": 12, "y": 20, "w": 6, "h": 8}, "targets": [{"refId": "A", "expr": "topk(5, pg_stat_user_tables_n_dead_tup)", "legendFormat": "{{datname}}.{{schemaname}}.{{relname}}"}], "fieldConfig": {"defaults": {}, "overrides": []}},
    {"title": "WAL held by replication slots", "type": "timeseries", "datasource": {"type": "prometheus", "uid": "prometheus"}, "gridPos": {"x": 18, "y": 20, "w": 6, "h": 8}, "targets": [{"refId": "A", "expr": "pg_replication_slots_pg_wal_lsn_diff", "legendFormat": "{{slot_name}}"}], "fieldConfig": {"defaults": {}, "overrides": []}}
  ]
}
```

The rows: **is it up and how busy** (six numbers), **who is connected and who is waiting**, **how well the cache and checkpoints work**, **what's using the time and space**. Every panel is a PromQL query you can paste into Prometheus's own query page to check it.

```bash
podman run -d --name lab153grafana --network lab153net --ip 10.15.3.31 -p 127.0.0.1:3000:3000 \
  -e GF_SECURITY_ADMIN_PASSWORD=admin_pw \
  -v "$PWD/grafana/provisioning:/etc/grafana/provisioning:ro,Z" \
  -v "$PWD/grafana/dashboards:/var/lib/grafana/dashboards:ro,Z" \
  docker.io/grafana/grafana:latest
```

The first start takes about a minute (Grafana creates its own database). Then open `http://127.0.0.1:3000`, log in as `admin` / `admin_pw`, and find **ShopNest → ShopNest database health**. Or check from the command line:

```bash
curl -s -u admin:admin_pw 'http://127.0.0.1:3000/api/search?query=ShopNest' | python3 -m json.tool | grep -E '"title"|folderTitle'
curl -s -u admin:admin_pw 'http://127.0.0.1:3000/api/datasources/uid/prometheus/health'
```

```
        "title": "ShopNest",
        "title": "ShopNest database health",
        "folderTitle": "ShopNest",
{"details":{"application":"Prometheus","features":{"rulerApiEnabled":false}},"message":"Successfully queried the Prometheus API.","status":"OK"}
```

During the incident, each panel's query returned (first values shown):

```
PostgreSQL up                              series= 1 ['1']
PgBouncer up                               series= 1 ['1']
Commits / s                                series= 1 ['193.3555']
Longest open transaction                   series= 1 ['638.1165']
Sessions waiting on locks                  series= 1 ['2']
Oldest XID age (% of wraparound)           series= 1 ['0.000092']
Connections by state                       series= 3 ['3', '1', '11']
PgBouncer: clients waiting / max wait      series= 3 ['36', '0', '0']
Cache hit ratio                            series= 5 ['0.594520', '0.989605', '0.997480']
Checkpoints: timed vs requested (per hour) series= 1 ['1.062960']
Top 5 queries by time spent (s per s)      series= 5 ['3.997295', '0.717792', '0.110899']
Dead rows, top 5 tables                    series= 1 ['0']
WAL held by replication slots              series= 1 ['95853963']
```

"Dead rows" shows 0 while `bench` had 184,614: the exporter only sees `shopnest_dev`'s tables (section 5.1). In production that's the database that matters; know which databases your dashboard can't see.

Grafana 13 logs two harmless errors at start (`can't read alerting provisioning files`, and the same for plugins) because those provisioning folders don't exist. Create them empty to silence it.

---

## 8. Two more views worth knowing

**`pg_stat_io`** (PostgreSQL 16+, with WAL and bytes in 18): who reads and writes, and how.

```sql
SELECT backend_type, object, context, reads, writes, extends, fsyncs, round(write_time) AS write_ms
FROM   pg_stat_io WHERE (reads > 0 OR writes > 0 OR fsyncs > 0) AND object = 'relation'
ORDER  BY writes DESC NULLS LAST LIMIT 6;
```

```
    backend_type    |  object  |  context  | reads  | writes | extends | fsyncs | write_ms
--------------------+----------+-----------+--------+--------+---------+--------+----------
 background writer  | relation | normal    |        | 187537 |         |      0 |     2065
 client backend     | relation | bulkwrite |      0 |  30788 |     517 |        |      138
 autovacuum worker  | relation | vacuum    |   9261 |  23842 |       0 |        |      472
 checkpointer       | relation | normal    |        |   9126 |         |    649 |      355
 client backend     | relation | normal    | 192085 |    581 |   14795 |      0 |       13
```

The healthy pattern: the **background writer** and **checkpointer** do the writing, and client backends (the ones customers wait on) write almost nothing in the `normal` context. If `client backend / normal / writes` grows large, queries are writing dirty pages themselves because shared buffers are too small or the background writer can't keep up (Lesson 15.1).

**`pg_stat_progress_*`**: for anything long that's running *now*: `pg_stat_progress_vacuum`, `_create_index`, `_analyze`, `_basebackup`, `_copy`, `_cluster`. "How far along is that `CREATE INDEX CONCURRENTLY`?" (Lesson 12.4):

```sql
SELECT pid, phase, round(100.0 * blocks_done / nullif(blocks_total, 0), 1) AS pct
FROM   pg_stat_progress_create_index;
```

---

## 9. Apply it to ShopNest

### 9.1 What runs where

| Host | Runs | Scraped as |
|---|---|---|
| `db1`, `db2`, `db3` | `postgres_exporter` (connects through the local Unix socket as `shopnest_monitor`), `pgbouncer_exporter`, `node_exporter` | `:9187`, `:9127`, `:9100` |
| `db1`–`db3` | Patroni's REST API also serves Prometheus metrics at `/metrics` (Lesson 14.5) | `:8008` |
| `db1`–`db3` | etcd serves `/metrics` on its client port | `:2379` |
| `mon.shopnest.internal` (`10.13.3.46`) | Prometheus, Alertmanager, Grafana | |

Monitor every **replica** too, not just the primary: lag, slot readiness (Lesson 14.5's `ops/failover_slots_check.sql`) and wraparound are per server, and a replica is a primary-in-waiting. Exporters run on each database server and connect **locally**, so a network problem between the monitoring host and a server shows up as `up == 0` for that target, not as wrong data.

`pg_hba.conf` (Lesson 13.3) gets one line, for the local exporter:

```
local     shopnest_dev   shopnest_monitor                        scram-sha-256
```

and the firewall lets only `10.13.3.46` reach ports 9187, 9127, 9100 and 8008.

### 9.2 `ops/monitoring/prometheus.yml`

```yaml
# ops/monitoring/prometheus.yml: ShopNest's Prometheus (Lesson 15.3)
global:
  scrape_interval: 15s
  evaluation_interval: 15s

rule_files:
  - /etc/prometheus/shopnest_alerts.yml

alerting:
  alertmanagers:
    - static_configs:
        - targets: ['127.0.0.1:9093']

scrape_configs:
  - job_name: postgres
    static_configs:
      - targets: ['db1.shopnest.internal:9187', 'db2.shopnest.internal:9187', 'db3.shopnest.internal:9187']
  - job_name: pgbouncer
    static_configs:
      - targets: ['db1.shopnest.internal:9127', 'db2.shopnest.internal:9127', 'db3.shopnest.internal:9127']
  - job_name: node
    static_configs:
      - targets: ['db1.shopnest.internal:9100', 'db2.shopnest.internal:9100', 'db3.shopnest.internal:9100']
  - job_name: patroni
    scheme: https
    tls_config: { ca_file: /etc/shopnest/tls/ca.crt }
    static_configs:
      - targets: ['db1.shopnest.internal:8008', 'db2.shopnest.internal:8008', 'db3.shopnest.internal:8008']
```

With several targets, `instance` is the `host:port` of each, and every alert says which server.

### 9.3 Beyond the database

Add alerts from `node_exporter` for what kills databases from outside: **disk space** on the data and WAL volumes (predict it: `predict_linear(node_filesystem_avail_bytes[6h], 24*3600) < 0`), memory, and CPU steal on cloud VMs. Lesson 14.5 listed the cluster-level alerts (no leader, fewer than two synchronous standbys, failover slots not ready, a new timeline). Lesson 14.2's pgBackRest checks (last successful backup, archive failures in `pg_stat_archiver`) belong here too: a backup that silently stopped is an incident.

---

## 10. Clean up the lab

```bash
podman rm -f lab153grafana lab153prom lab153pgbexp lab153pgexp lab153pgb lab153queue lab153load lab153idle lab153blocked lab153db
podman network rm lab153net
```

---

## 11. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Monitoring as `postgres` | An exporter with superuser rights; a leaked password is a full compromise | A `pg_monitor` member with `CONNECTION LIMIT` |
| No `application_name` in clients | "Some `shopnest_web` session" holds the lock: which app? | Set it in every connection string and pool |
| Ages from `now()` | Negative transaction ages | `clock_timestamp()` |
| `pg_cancel_backend` on an idle-in-transaction blocker | Nothing happens | `pg_terminate_backend` |
| No `idle_in_transaction_session_timeout` | A forgotten `BEGIN` blocks payments and vacuum for hours | 5 min, plus an alert well before it |
| Looking for bloat only in the database with the open transaction | The damage is in another database | The removable cutoff is cluster-wide |
| Expecting `VACUUM` to shrink a bloated table | Size stays the same after the incident | `VACUUM` reuses space; rewriting needs `VACUUM FULL` or `pg_repack` (Lesson 11.6) |
| `log_min_duration_statement` without `auto_explain` | You know the query was slow, not why | `auto_explain` with sampling |
| `auto_explain.log_analyze` on every statement with timing | Overhead on every query | `log_timing = off`, `sample_rate` |
| Default exporter collectors | No checkpoint, wraparound or slot metrics | Enable the collectors you alert on |
| Assuming per-table metrics cover every database | A bloated table in another database is invisible | One exporter per database, or auto-discovery |
| Alert rules nobody tested | An alert that can never fire (`maxwait > 1` on whole seconds) | Trigger each alert in a lab |
| No `for:` on noisy conditions | Pages for 3-second lock waits | `for:` long enough to be real |
| Alerting on everything | Alerts ignored, the real one missed | Page only for action-now problems |
| Dashboards clicked together | Lost when Grafana is rebuilt; nobody knows what changed | Provisioning files in Git |
| Monitoring only the primary | A replica that can't take over isn't noticed until a failover | Exporters and alerts on every server |

---

## 12. Exercises

**Q1.** Write a query for `health.sql` that shows, for each **waiting** session, the **whole chain** up to the root blocker (A waits for B, which waits for C). Test it with three sessions on order 42.

**Q2.** The `PostgresLongTransaction` alert fires every night at 02:00 for 20 minutes: Lesson 14.1's `pg_dump` (it holds one transaction for its consistent snapshot). Change the rule so the backup doesn't page anyone, without hiding a forgotten transaction from any other application.

**Q3.** Write a Prometheus alert that fires when the cache hit ratio of `shopnest_dev` drops below 95% for 15 minutes. Then explain why this alert would fire after every Patroni switchover (Lesson 15.1, A6), and what you'd do about it.

**Q4.** An engineer sets `log_min_duration_statement = 0` "to see everything" on the primary at peak. What happens, and what gives the same information more safely?

**Q5.** Using only `pg_stat_statements`, write a query that shows which queries got **slower** after today's deploy. What do you need to do at deploy time for it to work? (Lesson 10.5.)

**Q6.** Add a Grafana panel showing **replication lag in bytes** for each replica, from the primary's point of view. Which exporter metric, or which query against `pg_stat_replication`, would you use? Why is lag in bytes more reliable than seconds (Lesson 14.3)?

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.**

```sql
WITH RECURSIVE chain AS (
  SELECT a.pid, a.pid AS root_waiter, 0 AS depth, ARRAY[a.pid] AS path
  FROM   pg_stat_activity a
  WHERE  cardinality(pg_blocking_pids(a.pid)) > 0
  UNION ALL
  SELECT b.pid, c.root_waiter, c.depth + 1, c.path || b.pid
  FROM   chain c
  JOIN   LATERAL unnest(pg_blocking_pids(c.pid)) AS b(pid) ON true
  WHERE  b.pid <> ALL (c.path)                  -- stop on cycles (a deadlock about to be detected)
)
SELECT c.root_waiter, c.path, a.application_name AS last_in_chain, a.state,
       left(a.query, 40) AS its_query
FROM   chain c JOIN pg_stat_activity a ON a.pid = c.pid
WHERE  cardinality(pg_blocking_pids(c.pid)) = 0     -- the end of each chain: the root blocker
ORDER  BY cardinality(c.path) DESC;
```

Three sessions, each `BEGIN; UPDATE shop.orders … WHERE id = 42`, started two seconds apart (pids 249, 250, 251), with the lab's `pgbench` load still running:

```
 root_waiter |     path      | last_in_chain |        state        |                its_query
-------------+---------------+---------------+---------------------+------------------------------------------
         251 | {251,250,249} | session1      | idle in transaction | UPDATE shop.orders SET status = 'x1' WHE
          85 | {85,89}       | pgbench       | active              | END;
          88 | {88,87}       | pgbench       | active              | END;
         250 | {250,249}     | session1      | idle in transaction | UPDATE shop.orders SET status = 'x1' WHE
```

Session 3 waits for session 2, which waits for session 1, the root: terminate it, not the waiters. The two `pgbench` rows are normal: short row-lock waits between benchmark clients updating the same branch, gone a millisecond later. That's why the alert in section 6.2 has `for: 2m`.

**A2.** Give the backup its own `application_name` (Lesson 14.1's script: `PGAPPNAME=nightly_backup`) and exclude it by label, with a separate, looser rule for it:

```yaml
- alert: PostgresLongTransaction
  expr: max by (instance, datname, application_name, state) (pg_stat_activity_max_tx_duration{state=~"active|idle in transaction", application_name!="nightly_backup"}) > 300
  for: 1m
- alert: PostgresBackupRunningLong
  expr: max by (instance) (pg_stat_activity_max_tx_duration{application_name="nightly_backup"}) > 7200
  labels: { severity: warn }
```

Don't raise the general threshold to 30 minutes: that would hide the admin panel's forgotten transaction for 30 minutes too. (A long backup snapshot also holds back vacuum, so "the backup takes longer than 2 hours" is worth knowing in itself.)

**A3.**

```yaml
- alert: PostgresCacheHitRatioLow
  expr: >
    sum by (instance) (rate(pg_stat_database_blks_hit{datname="shopnest_dev"}[15m]))
    / (sum by (instance) (rate(pg_stat_database_blks_hit{datname="shopnest_dev"}[15m]))
       + sum by (instance) (rate(pg_stat_database_blks_read{datname="shopnest_dev"}[15m]))) < 0.95
  for: 15m
  labels: { severity: info }
```

After a switchover, the new primary's shared buffers hold pages that replay touched, not the pages the application reads, so the ratio drops until the cache warms up. Options: an `info` severity that doesn't page; `unless` a recent timeline change (`changes(...)` on a timeline metric from Patroni); or `pg_prewarm`'s autoprewarm to shorten the cold period. And remember from Lesson 15.1 that "reads" here include OS page cache hits, so a low ratio isn't automatically slow.

**A4.** Every statement is logged: at ShopNest's peak, thousands of lines per second. The log volume itself becomes a load on the disk and the logging pipeline; with `logging_collector`, the writes can slow down the server, and the log fills the disk if rotation can't keep up. The same information, safely: `pg_stat_statements` for **what** runs and how long (aggregated, no per-statement cost), `log_min_duration_statement` at a real threshold for the slow ones, and `log_statement_sample_rate` with `log_min_duration_sample` (e.g. log 1% of statements over 50 ms) when you need examples of the fast ones.

**A5.** Reset or snapshot the statistics at deploy time, then compare. With a snapshot table:

```sql
-- at deploy time
CREATE TABLE IF NOT EXISTS ops_pss_snapshot AS SELECT now() AS taken_at, queryid, calls, total_exec_time
                                                 FROM pg_stat_statements WITH NO DATA;
INSERT INTO ops_pss_snapshot SELECT now(), queryid, calls, total_exec_time FROM pg_stat_statements;

-- a few hours later: mean time since the deploy vs mean time before it
SELECT s.queryid, left(s.query, 50) AS query,
       round((b.total_exec_time / nullif(b.calls, 0))::numeric, 2) AS mean_ms_before,
       round(((s.total_exec_time - b.total_exec_time) / nullif(s.calls - b.calls, 0))::numeric, 2) AS mean_ms_since
FROM   pg_stat_statements s
JOIN   ops_pss_snapshot b USING (queryid)
WHERE  b.taken_at = (SELECT max(taken_at) FROM ops_pss_snapshot)
  AND  s.calls - b.calls > 100
ORDER  BY mean_ms_since / nullif(mean_ms_before, 0) DESC NULLS LAST
LIMIT  10;
```

(Simpler, but losing history: `pg_stat_statements_reset()` at deploy time, Lesson 10.5, and compare with the previous day's dashboard.) In Prometheus, the same comparison is `rate(pg_stat_statements_seconds_total[1h]) / rate(pg_stat_statements_calls_total[1h])` now vs `offset 1d`.

**A6.** On the primary, `pg_stat_replication` has one row per replica, and the lag in bytes is `pg_wal_lsn_diff(pg_current_wal_lsn(), replay_lsn)`. `postgres_exporter`'s replication collectors export it per `application_name`; the lab has no replica, so look up the exact metric name on yours (`curl …:9187/metrics | grep -i replication` with a replica attached) and graph it with unit `bytes`, one series per replica. Bytes are measured directly; seconds (`replay_lag`, `pg_last_xact_replay_timestamp()`) depend on recent commits, so a quiet primary shows huge "lag" in seconds for a fully caught-up replica, and a stuck replay can show an old, small value (Lesson 14.3 measured both).

</details>

---

## Summary

- Three layers: **ask now** (`pg_stat_activity`, `pg_locks`, `pg_stat_*`), **read later** (the log), **watch over time** (exporters, Prometheus, Grafana, alerts). Monitor as a **`pg_monitor`** member with a connection limit, never as a superuser, and give every client an **`application_name`**.
- **`health.sql`** found the incident in two rows: `admin-panel` idle in a transaction for 86 s, `checkout-api` waiting for it. `pg_terminate_backend` (not `pg_cancel_backend`) ended it, and the payment went through.
- The same transaction held the **cluster-wide removable cutoff**: a **20-row table in another database grew to 188,771 dead rows** and 838 pages; after the fix, vacuum could clean up, but the table stayed large.
- Logs: a **`log_line_prefix`** with user, database and application; **`log_lock_waits`** named the blocker in the first second; **`auto_explain`** captured the slow report's plan, spill and I/O timing. Sample it on busy servers.
- **`postgres_exporter`** needs extra collectors (checkpointer, wraparound, slots, statements); per-table metrics cover **only the database it connects to**. **`pgbouncer_exporter`** reads PgBouncer's console as a stats user.
- **14 alert rules**, each tied to a lesson; `for:` filters blips. The lab fired the long-transaction, lock and PgBouncer alerts on the incident, and showed one rule that could **never** fire (`maxwait` in whole seconds) until it was tested.
- **Grafana from files**: a provisioned data source and a 14-panel dashboard in Git.
- Production: exporters on **every** database server, scraped from `mon.shopnest.internal`, plus Patroni, etcd, node and backup metrics.

**Next:** [Lesson 15.4: Upgrades](4_upgrades.md). PostgreSQL 18.8 is out, with a security fix, and the analytics server is still on PostgreSQL 16. You'll do a minor upgrade without an outage, then three ways of moving a database from 16 to 18: dump and restore, `pg_upgrade`, and logical replication. You'll watch the dashboard from this lesson while you do it.
