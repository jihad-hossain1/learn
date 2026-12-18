# Lesson 15.2: Connection Pooling with PgBouncer

> **Level:** Production · **Time:** about 80 minutes · **Needs:** Lessons 11.5 (advisory locks), 12.4 (`lock_timeout` in migrations), 13.1 (roles, `CONNECTION LIMIT`), 13.3 (`pg_hba.conf`, SCRAM, TLS), 14.5 (Patroni, HAProxy on each client host, `db.js` retries), 15.1 (`max_connections`, memory budget, per-role settings)

## What you'll learn

1. Why **2,000 application connections** can't go straight to a server with `max_connections = 200`, and what each connection costs
2. What a **connection pooler** does, and why the application's own pool (`pg.Pool`) isn't enough
3. **PgBouncer**: installing it, `auth_query` so it never stores the application's passwords, and its admin console
4. The three **pool modes** and why ShopNest uses **transaction** mode
5. What **breaks** in transaction mode, each shown on a pool of one connection: `SET`, session advisory locks, SQL `PREPARE`, startup options, and what PgBouncer handles for you (protocol-level prepared statements, `TimeZone`)
6. **Sizing**: a pool of 4 server connections matched 90 direct ones, with 40% less CPU; `max_client_conn`, the reserve pool, `query_wait_timeout`, and the open-files limit that silently capped PgBouncer at ~1,000 clients
7. **Maintenance without errors**: `PAUSE`/`RESUME` around a restart (0 errors) versus without it (15 seconds of errors)
8. Where PgBouncer goes in ShopNest's Patroni setup, and what still connects directly

> 🔄 This lesson adds **`ops/pgbouncer/pgbouncer.ini`** (section 9.2), **`ops/pgbouncer/pgbouncer_hba.conf`** (9.3) and **`migrations/024_pgbouncer_auth.sql`** (section 4.2). It changes **`ops/haproxy/haproxy.cfg`** (9.4), **`ops/pg_hba.conf`** (9.3) and the API's **`db.js`** (section 8).
>
> 🧪 The lab is a PostgreSQL 18.7 container (4 CPUs, 4 GB, `max_connections = 100`) and a PgBouncer 1.26.2 container (1 CPU) on their own Docker network. Clients run in separate containers.

---

## 1. The ShopNest problem

ShopNest's API runs on four servers, as **50 Node.js processes** (containers) in total, each with a `pg.Pool` of up to **10** connections. The jobs host adds 20 more, the admin panel 10. At peak, that's up to **530 connections**. The Black Friday plan doubles the API to 100 processes: **1,030**. And the mobile team wants to run its own backend-for-frontend service with another 100 processes.

Lesson 15.1 set `max_connections = 200` and budgeted memory for it. Raising it to 2,000 isn't an option:

- Each connection is a **process** with its own memory (1–10 MB, Lesson 15.1 section 4.1, before any `work_mem`).
- 4 vCPUs can run about 4 queries at the same time. 2,000 connections all running queries don't make the server faster: they take turns, and each turn costs context switches and lock contention.
- Most of those connections sit **idle** most of the time: a Node process holds its pool open whether or not a request is running.

The answer is to put a **connection pooler** between the applications and PostgreSQL: thousands of client connections, a few dozen server connections.

---

## 2. Lab setup

### 2.1 The database

```bash
docker network create --subnet 10.15.2.0/24 lab152net
docker run -d --name lab152db --network lab152net --ip 10.15.2.5 \
       --cpus 4 --memory 4g --memory-swap 4g --shm-size 256m \
       -e POSTGRES_PASSWORD=postgres postgres:18
```

```sql
-- lab152/setup.sql (lab-only passwords), run as postgres
CREATE ROLE shopnest_web  LOGIN PASSWORD 'web_pw';
CREATE ROLE report_user   LOGIN PASSWORD 'report_pw';
CREATE DATABASE shopnest_dev;
CREATE DATABASE bench OWNER shopnest_web;
\c shopnest_dev
CREATE SCHEMA shop;
CREATE TABLE shop.orders (
  id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  public_id   uuid NOT NULL DEFAULT uuidv7() UNIQUE,
  customer_id bigint NOT NULL,
  status      text NOT NULL DEFAULT 'pending',
  total       numeric(10,2) NOT NULL,
  created_at  timestamptz NOT NULL DEFAULT now()
);
INSERT INTO shop.orders (customer_id, total) SELECT 1 + g % 5000, 10 + g % 90 FROM generate_series(1, 100000) g;
GRANT USAGE ON SCHEMA shop TO shopnest_web, report_user;
GRANT SELECT, INSERT, UPDATE ON shop.orders TO shopnest_web;
GRANT SELECT ON shop.orders TO report_user;
```

```bash
docker exec -i lab152db psql -U postgres -q -v ON_ERROR_STOP=1 < setup.sql
docker exec lab152db pgbench -U shopnest_web -h localhost -i -s 50 -q bench     # 5 million accounts, for benchmarks
```

Section 4 adds PgBouncer.

### 2.2 A benchmark helper

```bash
#!/bin/bash
# lab152/b.sh <label> <host> <port> <pgbench options…>: pgbench as shopnest_web, from a client container
label=$1; host=$2; port=$3; shift 3
docker run --rm --network lab152net --cpus 4 -e PGPASSWORD=web_pw postgres:18 \
  pgbench -h $host -p $port -U shopnest_web "$@" bench 2>&1 | grep -E "^tps|latency average|failed|error|aborted" | sed "s/^/$label: /"
```

---

## 3. Too many connections

### 3.1 The limit

110 clients, each holding a connection for 15 seconds, straight to PostgreSQL:

```bash
docker run --rm --network lab152net -e PGPASSWORD=web_pw postgres:18 bash -c '
for i in $(seq 1 110); do
  ( psql -h 10.15.2.5 -U shopnest_web -d shopnest_dev -Atc "SELECT pg_sleep(15)" 2>&1 | head -1 ) & sleep 0.02
done; wait' | sed 's/^$/ok/' | sort | uniq -c
```

```
     97 ok
     13 psql: error: connection to server at "10.15.2.5", port 5432 failed: FATAL:  remaining connection slots are reserved for roles with the SUPERUSER attribute
```

`max_connections` is 100, and `superuser_reserved_connections = 3` keeps three for administrators, so an emergency `psql` still gets in when the application has used everything else. Ordinary roles get 97. (Once the reserved slots are also taken, the message becomes `sorry, too many clients already`.) In Node.js, it's an exception from `pool.connect()` with SQLSTATE `53300`, and a 500 for the customer.

### 3.2 What a new connection costs

Some applications (PHP, serverless functions, scripts) open a **new connection per request**. `pgbench -C` does that: a new connection for every one-query transaction. Compared with keeping 8 connections open:

```bash
./b.sh "direct, new conn each txn" 10.15.2.5 5432 -S -C -c 8 -j 4 -T 30
./b.sh "direct, persistent"        10.15.2.5 5432 -S    -c 8 -j 4 -T 30
```

| | tps | Latency |
|---|---|---|
| New connection per transaction | 446 | 17.9 ms |
| Persistent connections | 89,964 | 0.089 ms |

**200× slower.** Where does the time go? During the reconnecting run:

```
lab152cli CPU 388.26%       ← the client container (pgbench)
lab152db  CPU   9.77%       ← PostgreSQL
```

PostgreSQL was nearly idle. The client was burning all its 4 CPUs on **SCRAM authentication**: the client computes a proof from the password with 4,096 rounds of hashing (Lesson 13.3), on every login. Forking a backend and loading catalog caches add a little more on the server. Whatever the mix on your machine, the lesson is the same: **an application must keep its connections open**. That's what `pg.Pool` is for, and a pooler in the middle doesn't change it (section 5.1).

---

## 4. PgBouncer

**PgBouncer** is a small, single-threaded proxy that speaks the PostgreSQL protocol. Clients connect to it as if it were PostgreSQL; it keeps a pool of real server connections and lends them to clients:

```
 50 API processes × pool of 10            PgBouncer                   PostgreSQL
 ┌──────────┐                       ┌──────────────────────┐      ┌───────────────┐
 │ pg.Pool  │══ 500 client conns ══►│ pool (shopnest_dev,  │══20══►│ 20 backends   │
 │ (×50)    │                       │       shopnest_web)  │      │               │
 └──────────┘                       │ waiting clients queue│      └───────────────┘
                                    └──────────────────────┘
```

Two pools, two jobs: the application's `pg.Pool` avoids **reconnecting** (section 3.2); PgBouncer avoids having **one server process per client connection**.

### 4.1 The image

PgBouncer is packaged in the PostgreSQL project's Debian repository, which the `postgres` image already uses:

```dockerfile
# lab152/Dockerfile: PgBouncer from the PostgreSQL project's Debian repository
FROM postgres:18
RUN apt-get update \
 && apt-get install -y --no-install-recommends pgbouncer \
 && rm -rf /var/lib/apt/lists/*
USER postgres
ENTRYPOINT ["pgbouncer", "/etc/pgbouncer/pgbouncer.ini"]
```

```bash
docker build -t lab152-pgbouncer .          # add --network host if apt-get can't resolve names
docker run --rm --entrypoint pgbouncer lab152-pgbouncer --version
```

```
PgBouncer 1.26.2
```

### 4.2 Passwords: `auth_query`, not a copy of every password

PgBouncer must check each client's password before lending it a server connection. The simple way, a `userlist.txt` with every role's SCRAM secret copied from `pg_authid`, means a second place to update on every password rotation (Lesson 13.3), and a file full of secrets.

Instead, PgBouncer can **ask PostgreSQL**: it logs in as one dedicated role and runs a query that returns the secret of the user who is connecting. That role must not be able to read `pg_authid` itself (only superusers can), so the query calls a `SECURITY DEFINER` function owned by a superuser:

```sql
-- migrations/024_pgbouncer_auth.sql
-- PgBouncer's password lookup (Lesson 15.2). Run as a superuser (it reads pg_authid).
-- PgBouncer logs in as shopnest_pgbouncer and calls pgbouncer.get_auth(user) for every client login.
SELECT 'CREATE ROLE shopnest_pgbouncer LOGIN'
WHERE  NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'shopnest_pgbouncer') \gexec

CREATE SCHEMA IF NOT EXISTS pgbouncer;
CREATE OR REPLACE FUNCTION pgbouncer.get_auth(p_usename text)
RETURNS TABLE (usename name, passwd text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog AS $$
  SELECT rolname, rolpassword FROM pg_authid
  WHERE  rolname = p_usename AND rolcanlogin AND NOT rolsuper   -- never hand out a superuser's secret
$$;
REVOKE ALL ON FUNCTION pgbouncer.get_auth(text) FROM PUBLIC;
GRANT USAGE ON SCHEMA pgbouncer TO shopnest_pgbouncer;
GRANT EXECUTE ON FUNCTION pgbouncer.get_auth(text) TO shopnest_pgbouncer;
```

`SET search_path = pg_catalog` stops anyone from hijacking the function with their own `pg_authid` view (Lesson 8.1's `SECURITY DEFINER` rule). `NOT rolsuper`: superusers never log in through PgBouncer. Unlike the other migrations, this one runs as `postgres`, because it creates a role and a function that reads `pg_authid`. In the lab:

```bash
docker exec -i lab152db psql -U postgres -d shopnest_dev -v ON_ERROR_STOP=1 < migrations/024_pgbouncer_auth.sql
docker exec lab152db psql -U postgres -c "ALTER ROLE shopnest_pgbouncer PASSWORD 'bouncer_pw'"
```

### 4.3 `pgbouncer.ini`

```ini
;; lab152/conf/pgbouncer.ini (Lesson 15.2). Comments must be on their own lines.
[databases]
;; a client asking for "shopnest_dev" here is connected to this server and database
shopnest_dev = host=10.15.2.5 port=5432 dbname=shopnest_dev
bench        = host=10.15.2.5 port=5432 dbname=bench
;; lab only: the same database through a pool of ONE server connection (section 6)
shopnest_one = host=10.15.2.5 port=5432 dbname=shopnest_dev pool_size=1

[pgbouncer]
listen_addr = 0.0.0.0
listen_port = 6432

;; Authentication: clients log in with their own PostgreSQL passwords (SCRAM).
;; PgBouncer looks each secret up with auth_query, logged in as auth_user,
;; whose own password is the only one in auth_file.
auth_type   = scram-sha-256
auth_file   = /etc/pgbouncer/userlist.txt
auth_user   = shopnest_pgbouncer
auth_query  = SELECT usename, passwd FROM pgbouncer.get_auth($1)
auth_dbname = shopnest_dev

;; Pooling: a server connection is lent to a client for one transaction.
pool_mode         = transaction
;; clients PgBouncer accepts in total
max_client_conn   = 5000
;; server connections per (database, user) pair
default_pool_size = 20
;; extra server connections once a client has waited reserve_pool_timeout seconds
reserve_pool_size    = 5
reserve_pool_timeout = 3
;; all users together, per database
max_db_connections = 60
;; a client that waits longer than this for a server connection gets an error
query_wait_timeout = 30

;; Admin console: psql -h <pgbouncer> -p 6432 -U pgbouncer_admin pgbouncer
;; (pgbouncer_admin exists only in auth_file, not in PostgreSQL)
admin_users = pgbouncer_admin
stats_users = shopnest_pgbouncer
```

A **pool** is one (database, user) pair: `shopnest_web` on `shopnest_dev` gets up to 20 server connections, `report_user` on `shopnest_dev` another 20, and `max_db_connections` caps them together.

PgBouncer doesn't allow a comment after a value on the same line. The first version of this file had `pool_mode = transaction   ; lend for one transaction` and PgBouncer refused to start:

```
ERROR invalid value "transaction   ; a server connection is lent out for one transaction" for parameter pool_mode in configuration (/etc/pgbouncer/pgbouncer.ini:20)
FATAL cannot load config file
```

`userlist.txt`, mode `0600`:

```
"shopnest_pgbouncer" "bouncer_pw"
"pgbouncer_admin" "admin_pw"
```

Two plain-text passwords, and why:

- **`shopnest_pgbouncer`** logs in **to PostgreSQL**, so PgBouncer needs its actual password. With its SCRAM secret here instead, every client login failed with `server login failed: wrong password type`: a SCRAM secret proves a password to a server, but can't be used to log in.
- **`pgbouncer_admin`** exists only in PgBouncer, for the admin console. An admin user that is a PostgreSQL superuser (like `postgres`) is rejected: `get_auth` never returns superusers, so the login fails with `no such user`.

Neither is an application password. Rotating `shopnest_web`'s password needs no change to PgBouncer.

### 4.4 Start it, and the first surprise

```bash
docker run -d --name lab152pgb --network lab152net --ip 10.15.2.6 --cpus 1 \
       --ulimit nofile=65536:65536 \
       -v "$PWD/conf:/etc/pgbouncer:ro,Z" lab152-pgbouncer
docker run --rm --network lab152net -e PGPASSWORD=web_pw postgres:18 \
  psql "host=10.15.2.6 port=6432 dbname=shopnest_dev user=shopnest_web" \
  -Atc "SELECT current_user, inet_server_addr(), inet_client_addr(), count(*) FROM shop.orders GROUP BY 1,2,3"
```

```
shopnest_web|10.15.2.5|10.15.2.6|100000
```

The client talked to `10.15.2.6:6432`, and PostgreSQL sees the connection coming **from PgBouncer** (`inet_client_addr() = 10.15.2.6`), like HAProxy in Lesson 14.5. A wrong password is still refused:

```
psql: error: connection to server at "10.15.2.6", port 6432 failed: FATAL:  SASL authentication failed
```

`--ulimit nofile=65536:65536` matters, and section 7.3 shows what happens without it.

If PgBouncer can't log in to PostgreSQL (wrong `auth_user` password, server down), it **caches the error** for `server_login_retry` (15 s) and gives every client that error without trying again:

```
FATAL:  server login has been failing, cached error: failed to answer authreq (server_login_retry)
```

After fixing a login problem, wait 15 seconds before deciding the fix didn't work. Section 7.5 shows the same cache turning a 1-second restart into 15 seconds of errors.

### 4.5 The admin console

PgBouncer answers `SHOW` commands on a virtual database called `pgbouncer`:

```bash
ADM() { docker exec -e PGPASSWORD=admin_pw lab152pgb psql -h 127.0.0.1 -p 6432 -U pgbouncer_admin -c "$1" pgbouncer; }
ADM "SHOW POOLS"
```

The columns that matter:

| Column | Meaning |
|---|---|
| `cl_active` | Clients that have a server connection, or are idle and don't need one |
| `cl_waiting` | Clients that sent a query and are **waiting** for a server connection |
| `sv_active` / `sv_idle` | Server connections lent out / free in the pool |
| `maxwait`, `maxwait_us` | How long the oldest waiting client has waited |

Also useful: `SHOW STATS` (queries, transactions and average wait time per database), `SHOW CLIENTS`, `SHOW SERVERS`, `SHOW CONFIG`, `SHOW DATABASES`, and commands: `RELOAD` (or `kill -HUP`), `PAUSE`, `RESUME`, `RECONNECT`.

---

## 5. Pool modes

When does PgBouncer take a server connection back from a client?

| `pool_mode` | Server connection is lent… | Server connections needed | Session features |
|---|---|---|---|
| `session` | For the client's whole connection | One per connected client: no saving for idle clients | All work |
| **`transaction`** | For one transaction (or one statement outside a transaction) | One per **running transaction** | Only what lives inside a transaction (section 6) |
| `statement` | For one statement; multi-statement transactions are refused | One per running statement | Even less |

ShopNest's API is a web application: a request runs a few short transactions and then the connection sits idle in `pg.Pool`. In **session** mode, PgBouncer would still need one server connection per idle `pg.Pool` connection, which is exactly the problem. **Transaction** mode is the one that turns 2,000 clients into 20 server connections. It's also the mode that breaks things, so section 6 goes through them one by one.

### 5.1 PgBouncer doesn't make reconnecting cheap

The reconnect-per-transaction test from section 3.2, through PgBouncer:

| New connection per transaction | tps |
|---|---|
| Direct to PostgreSQL | 446 |
| Through PgBouncer | 551 |

Only 24% better: PostgreSQL no longer forks a process per client, but the client still does a full **SCRAM login** with PgBouncer every time, and that was the expensive part. (PgBouncer's own CPU was 6%.) Code that can't keep a pool, like serverless functions, should at least reuse one connection across invocations where the platform allows it.

### 5.2 2,000 clients, 20 server connections

2,000 `pgbench` clients through PgBouncer, with `SHOW POOLS` sampled during the run:

```bash
./b.sh "2000 clients via pgbouncer" 10.15.2.6 6432 -S -c 2000 -j 4 -T 30 -P 10
```

```
progress: 10.0 s, 31332.2 tps, lat 40.283 ms stddev 3.844, 0 failed
progress: 20.0 s, 55350.3 tps, lat 36.103 ms stddev 2.746, 0 failed
progress: 30.0 s, 58070.9 tps, lat 34.397 ms stddev 2.691, 0 failed
initial connection time = 3664.021 ms
tps = 54905.655768 (without initial connection time)
```

```
t=12s cl_active=53 cl_waiting=1947 sv_active=20 sv_idle=0 maxwait_us=46928
t=24s cl_active=60 cl_waiting=1940 sv_active=20 sv_idle=0 maxwait_us=70987
```

```sql
SELECT count(*) FROM pg_stat_activity WHERE usename = 'shopnest_web';   -- on PostgreSQL
```

```
20
```

2,000 clients, **20** backends, 55,000 queries per second, no errors. The `cl_waiting` column shows the trade: at any moment, about 1,950 clients were **queued in PgBouncer** waiting for one of the 20 connections, which is where most of the 36 ms latency came from. That's the right place for them to wait: in PgBouncer's queue they cost a few kilobytes each, while as backends they'd cost megabytes and CPU time. In the real API, most of those 2,000 connections are idle at any moment and nobody waits at all.

---

## 6. What breaks in transaction mode

In transaction mode, **two consecutive transactions from one client can run on different server connections**, and one server connection serves many clients in turn. Anything a client leaves behind *on the server connection*, outside a transaction, leaks to the next client; anything it expects to find there later may be gone.

The lab's `shopnest_one` database has a pool of **one** server connection, so every client shares it and the effects show every time.

```bash
C() { docker run --rm --network lab152net -e PGPASSWORD=web_pw postgres:18 \
        psql "host=10.15.2.6 port=6432 dbname=shopnest_one user=shopnest_web" "$@"; }
```

### 6.1 `SET` leaks to the next client

Client A sets a short statement timeout and leaves:

```bash
C -c "SET statement_timeout = '100ms'"
```

Later, client B, a different program with its own connection, runs the month-end report:

```bash
C -c "SHOW statement_timeout" -c "SELECT pg_sleep(0.5), 'report done'"
```

```
 statement_timeout
-------------------
 100ms

ERROR:  canceling statement due to statement timeout
```

B never set anything. It got A's setting because it got A's server connection. Imagine the reverse: a migration sets `lock_timeout = 0` (Lesson 12.4), and a random API request inherits it.

PgBouncer does protect a few parameters. It tracks what each client set for `client_encoding`, `DateStyle`, `TimeZone`, `standard_conforming_strings` and `application_name` (more with `track_extra_parameters`), and sets them back on the server connection for each client:

```bash
C -c "SET TimeZone = 'Asia/Dhaka'"
C -Atc "SHOW TimeZone"
```

```
Etc/UTC
```

For anything else, use one of these instead of a session `SET`:

| Need | In transaction mode |
|---|---|
| A setting for one transaction | `SET LOCAL statement_timeout = '2s'` inside `BEGIN … COMMIT` |
| A setting for a whole role | `ALTER ROLE shopnest_web SET statement_timeout = '5s'` (Lesson 15.1). Server connections are opened per role, so they get it |
| A setting for a function | `CREATE FUNCTION … SET search_path = …` |

### 6.2 Session advisory locks protect nothing

Lesson 11.5 made sure only one copy of a cron job runs: `pg_try_advisory_lock(4242)`, held while the job runs. Job A takes the lock and keeps working:

```bash
C -c "SELECT pg_try_advisory_lock(4242) AS job_a_got_lock" -c "SELECT pg_sleep(1)" -c "\! sleep 20"   # keeps its connection
```

```
 job_a_got_lock
----------------
 t
```

A second copy of the job starts:

```bash
C -c "SELECT pg_try_advisory_lock(4242) AS job_b_got_lock"
```

```
 job_b_got_lock
----------------
 t
```

```sql
SELECT pid, locktype, objid, granted FROM pg_locks WHERE locktype = 'advisory';   -- on PostgreSQL
```

```
  pid  | locktype | objid | granted
-------+----------+-------+---------
 14137 | advisory |  4242 | t
```

**Both jobs "got" the lock, and both run.** There's one lock, held by the one backend, and session advisory locks are re-entrant: the same session asking again gets `true`. PgBouncer gave job B the same session. (With a bigger pool, B might get another backend and be refused correctly, or A's next transaction might run on a backend that doesn't hold the lock. It's a matter of luck.)

The fix is a **transaction-level** lock, with the job's work in the same transaction:

```sql
BEGIN;
SELECT pg_try_advisory_xact_lock(4242);     -- released at COMMIT/ROLLBACK, never leaks
-- … the job's work …
COMMIT;
```

```
 job_a_got_lock          job_b_got_lock (while A's transaction runs)
----------------         ----------------
 t                        f
```

A job that can't run in one transaction (it calls external APIs for minutes) should connect in **session** mode instead (section 9.2's `shopnest_session`).

### 6.3 Prepared statements

There are two kinds, and PgBouncer handles only one.

**Protocol-level** prepared statements are what drivers create: node-postgres for `{ name: 'get-order', text, values }`, `pgbench -M prepared`, JDBC after a few executions. Since version 1.21, PgBouncer tracks them and prepares them again on whichever server connection a client gets (`max_prepared_statements`, default 200 in 1.26):

```bash
./b.sh "prepared, max_prepared_statements=200" 10.15.2.6 6432 -S -M prepared -c 50 -j 4 -T 10
```

```
prepared, max_prepared_statements=200: number of failed transactions: 0 (0.000%)
prepared, max_prepared_statements=200: tps = 53240.007390 (without initial connection time)
```

With `max_prepared_statements = 0` (older PgBouncers behave this way):

```
ERROR:  prepared statement "P_0" does not exist
ERROR:  prepared statement "P_0" already exists
```

And from Node.js, 2,000 named queries over a pool of 20:

```js
pool.query({ name: 'get-order', text: 'SELECT id, total FROM shop.orders WHERE id = $1', values: [id] });
```

```
named prepared statement: 2000 ok, 0 failed
```

**SQL-level** `PREPARE` / `EXECUTE` is just SQL to PgBouncer, so it leaks like `SET`:

```bash
C -c "PREPARE order_total(bigint) AS SELECT total FROM shop.orders WHERE id = \$1" -c "EXECUTE order_total(1)"
C -c "PREPARE order_total(bigint) AS SELECT total FROM shop.orders WHERE id = \$1"     # another client
```

```
ERROR:  prepared statement "order_total" already exists
```

Don't use SQL `PREPARE` through a transaction pool.

### 6.4 Startup options are refused

Connection-string options that set parameters at login are sent in the **startup packet**, which PgBouncer must accept for a client before it has any server connection to give them to:

```bash
psql "host=10.15.2.6 port=6432 dbname=shopnest_dev user=shopnest_web options='-c statement_timeout=5s'"
```

```
FATAL:  unsupported startup parameter in options: statement_timeout
```

node-postgres's `statement_timeout` config option is sent the same way:

```js
new pg.Client({ ...base, statement_timeout: 5000 });
```

```
statement_timeout option: unsupported startup parameter: statement_timeout
```

Put it on the role instead, which works through PgBouncer because the server connection is opened as that role:

```sql
ALTER ROLE shopnest_web SET statement_timeout = '5s';
```

```bash
ADM "RECONNECT shopnest_dev"         # close and reopen server connections, to pick up role settings
psql "host=10.15.2.6 port=6432 dbname=shopnest_dev user=shopnest_web" -Atc "SHOW statement_timeout"
```

```
5s
```

`ignore_startup_parameters = extra_float_digits` is a common line for Java clients (pgJDBC sends it); add only what a driver really sends, never `options`.

### 6.5 The whole list

| Feature | Transaction mode | Instead |
|---|---|---|
| `SET` (session) | ❌ leaks (6.1) | `SET LOCAL`, `ALTER ROLE … SET`, function `SET` |
| `TimeZone`, `DateStyle`, `application_name`, … | ✅ tracked by PgBouncer | |
| Session advisory locks | ❌ shared or lost (6.2) | `pg_advisory_xact_lock`, or session mode |
| Protocol prepared statements (drivers) | ✅ with `max_prepared_statements` > 0 | |
| SQL `PREPARE` / `EXECUTE` | ❌ leaks (6.3) | Driver-level prepared statements |
| Startup `options`, driver `statement_timeout` | ❌ refused (6.4) | `ALTER ROLE … SET` |
| `LISTEN` / `NOTIFY` | ❌ `LISTEN` is lost between transactions | A dedicated direct connection (Lesson 16.4) |
| Temporary tables | ❌ unless created and dropped in one transaction | `ON COMMIT DROP` |
| `WITH HOLD` cursors | ❌ | Keyset pagination (Lesson 10.4) |
| `pg_backend_pid()`, `pg_cancel_backend` by PID | ❌ meaningless | PgBouncer forwards protocol cancel requests correctly |
| Replication connections | ❌ | Direct to PostgreSQL |

---

## 7. Sizing, limits and maintenance

### 7.1 How many server connections?

90 clients running read queries, straight to PostgreSQL and through PgBouncer with smaller and smaller pools:

| Server connections | tps | Latency | PostgreSQL CPU |
|---|---|---|---|
| 90 (direct) | 62,507 | 1.44 ms | 399% (all 4 CPUs) |
| 20 (PgBouncer) | 63,317 | 1.42 ms | |
| 8 (PgBouncer) | 64,057 | 1.41 ms | |
| 4 (PgBouncer) | 61,505 | 1.46 ms | 244% |

**Four server connections did the same work as ninety, using 40% less CPU.** With 90 backends on 4 CPUs, 86 are always waiting for a CPU anyway; the operating system switches between them and they compete for the same locks. With 4, each runs uninterrupted, and the other 86 clients wait in PgBouncer's queue instead.

PgBouncer adds one network hop to every query. With 8 persistent clients, direct gave 89,964 tps at 0.089 ms, through PgBouncer 73,882 tps at 0.108 ms: about 20 µs more per query, which only matters for very short queries.

So a pool doesn't need to be large. A common starting point is **2–4 × the CPU count** for queries that mostly use CPU, more when queries wait on disk or locks. ShopNest uses `default_pool_size = 20` per role on 4 vCPUs: its queries include some I/O waits and short lock waits, and the measurement above says even 20 costs nothing in throughput.

The direct test also needed PgBouncer stopped first: with its 20 + 4 server connections open, 90 more no longer fit in the 97 slots. **Count PgBouncer's pools in `max_connections`.**

### 7.2 When the pool is full: the reserve, and `query_wait_timeout`

Change `shopnest_one`'s line to `pool_size=2` and reload (`ADM "RELOAD"`). Two clients run long reports (`SELECT pg_sleep(40)`) on it, and a third client asks for `SELECT 1`:

```
1
after 3 s
```

It waited 3 seconds and then ran. That's the **reserve pool**: after `reserve_pool_timeout` (3 s), PgBouncer opened up to `reserve_pool_size` (5) extra server connections for the waiting client. It's a safety margin for bursts, not extra capacity: if the reserve is in use often, the pool is too small.

With the reserve turned off for that pool (`reserve_pool_size=0` on the database line):

```
NOTICE:  No server connection available in postgres backend, client being queued
after 15 s: cl_active=2 cl_waiting=1 sv_active=2 maxwait=14 s
FATAL:  query_wait_timeout
after 30 s
```

The client waited `query_wait_timeout` (30 s), then got an error. That's what Black Friday looks like when every server connection is busy with a slow query: requests queue in PgBouncer, then fail. Keep `query_wait_timeout` shorter than the API's own request timeout, so the API gets a clear error it can turn into a `503` instead of a hung request. Alert on `cl_waiting` > 0 for more than a few seconds and on `maxwait`.

### 7.3 The 1,024 clients limit nobody configured

The first time the 2,000-client test ran, PgBouncer had been started **without** `--ulimit`. `pgbench` reported:

```
pgbench: error: connection to server at "10.15.2.6", port 6432 failed: timeout expired
pgbench: error: could not create connection for client N
```

and PgBouncer's log:

```
ERROR accept() failed: Too many open files
```

Every client connection and every server connection is an **open file**. The container's default limit was **1,024**, whatever `max_client_conn` said. PgBouncer had even warned at startup:

```
LOG kernel file descriptor limit: 1024 (hard: 524288); max_client_conn: 5000, max expected fd use: 5092
```

At 1,000 clients plus server connections, the next client simply wasn't accepted, not even the admin console: a `SHOW POOLS` during that run waited until the benchmark ended. With `--ulimit nofile=65536:65536`:

```
LOG kernel file descriptor limit: 65536 (hard: 65536); max_client_conn: 5000, max expected fd use: 5132
```

On a server, the packaged systemd unit sets `LimitNOFILE`; check that it's at least "max expected fd use" from that log line, and **read PgBouncer's startup log after every config change**.

### 7.4 PgBouncer is single-threaded

One PgBouncer process uses one CPU core. In the 90-client tests it used about 70% of its core; at higher rates it becomes the bottleneck, and every query waits for it. Watch its CPU. If it approaches 100%, run several PgBouncer processes on the same port with `so_reuseport = 1` (each with its own pools, so divide `default_pool_size` between them), rather than adding more servers.

### 7.5 Restarting PostgreSQL without errors: `PAUSE` and `RESUME`

A client runs a query every 0.2 seconds through PgBouncer while PostgreSQL is restarted (a 1-second `docker restart`):

```
     13 02:16:34.2 100000
      1 02:16:37.3
     44 02:16:42.5 psql: error: connection to server at "10.15.2.6", port 6432 failed: FATAL:  server login has been failing, cached error: connect failed (server_login_retry)
     30 02:16:52.6 100000
```

PostgreSQL was back at 02:16:37.7. Clients got errors until 02:16:52.6: **15 seconds of errors after a 1-second restart.** PgBouncer tried to log in while PostgreSQL was down, failed, and cached that failure for `server_login_retry` (15 s), refusing every client in the meantime. It happened in 4 of 5 runs (once, no new server login happened during the restart).

The same restart, with PgBouncer paused first:

```bash
ADM "PAUSE shopnest_dev"      # wait for running transactions to finish, then hold new queries
docker restart lab152db
ADM "RESUME shopnest_dev"     # reconnect and release the held queries
```

```
02:12:24.5 100000
02:12:24.7 100000
02:12:25.6 100000          ← this query waited 0.9 s
02:12:25.9 100000
```

**Zero errors.** The client's query waited in PgBouncer for 0.9 seconds and then ran. For planned restarts (Lesson 15.1's rolling restart, minor upgrades in Lesson 15.4), `PAUSE` → restart → `RESUME` turns an outage into a short delay. `PAUSE` waits for running transactions, so a long one delays it; `PAUSE` with a time limit is done by watching `SHOW POOLS` and giving up after N seconds.

`server_login_retry` itself can be lowered (e.g. to `2`) so an unplanned failure stops being cached so long.

---

## 8. The application side

`db.js` from Lessons 14.3 and 14.5 needs three changes:

```js
// db.js (API server), Lesson 15.2 changes
export const pool = new pg.Pool({
  connectionString: process.env.DATABASE_URL,   // local HAProxy → PgBouncer on the primary (section 9)
  password: process.env.PGPASSWORD,
  max: 10,                                      // per process: 50 processes × 10 = 500 PgBouncer clients
  idleTimeoutMillis: 30_000,
  connectionTimeoutMillis: 2000,
  keepAlive: true,
  // NO statement_timeout / options here: PgBouncer refuses them (section 6.4).
  // shopnest_web's statement_timeout is a role setting (Lesson 15.1, ops/roles.sql).
});
```

1. **No startup options.** Settings go on the role.
2. **`max` per process stays small.** The total is `processes × max`, and it all lands on PgBouncer: 10 is plenty for a Node process, which runs one query at a time per connection and doesn't block.
3. **Retries now also see PgBouncer's errors.** `withRetry` (Lesson 14.5) treats connection errors as retryable. Add PgBouncer's `query_wait_timeout` and cached `server_login_retry` errors, recognised by their message:

```js
// in isRetryable() from Lesson 14.5
|| /query_wait_timeout|server login has been failing/i.test(err.message)
```

Everything that uses session features gets its own connection, outside the transaction pool: the jobs host's advisory locks (if they span transactions), Lesson 12.4's migrations (`SET lock_timeout`), Lesson 16.4's `LISTEN`. Section 9.2's `shopnest_session` alias is for them.

---

## 9. Apply it to ShopNest

### 9.1 Where PgBouncer runs

```
 API server (×4)                                    db1 / db2 / db3 (Lesson 14.5)
 ┌───────────────────────────────┐                ┌────────────────────────────────────────────┐
 │ Node (pg.Pool, max 10)        │                │ PgBouncer :6432 ──unix socket──► PostgreSQL │
 │   │                           │                │   (same config on all three)       :5432   │
 │   ▼                           │  127.0.0.1:5000│                                             │
 │ HAProxy (Lesson 14.5) ────────┼──► the primary's :6432   (health check: Patroni :8008 /primary)
 │                     ──────────┼──► a replica's   :6432   (port 5001, /replica)               │
 └───────────────────────────────┘                └────────────────────────────────────────────┘
 Direct to :5432 (not through PgBouncer): Patroni, replication, analytics_sub and the search indexer (14.4),
 the DBAs' and analysts' psql, backups (14.1, 14.2).
```

- **PgBouncer on each database server**, next to PostgreSQL, connecting through the **Unix socket**. Whichever server is primary, its PgBouncer is the one HAProxy sends writes to. Nothing in PgBouncer needs to know about failover.
- **HAProxy on each client host** (Lesson 14.5) now forwards to port **6432** instead of 5432, with the same Patroni health checks. Because HAProxy connects from the API server's own address, PgBouncer sees the real client host, and can enforce Lesson 13.3's per-host rules (9.3).
- **Total server connections per database server**: `shopnest_web` 20 + jobs and migrations (session) 10 + `report_user` 3 + the auth lookups + reserve 5 ≈ 40, well inside Lesson 15.1's `max_connections = 200`, which keeps room for everything that connects directly.

### 9.2 `ops/pgbouncer/pgbouncer.ini`

```ini
;; ops/pgbouncer/pgbouncer.ini: ShopNest's PgBouncer, the same file on db1–db3 (Lesson 15.2).
;; Installed as /etc/pgbouncer/pgbouncer.ini. Reload: systemctl reload pgbouncer. Check its log after every change.
[databases]
;; the API (transaction pooling): the local PostgreSQL through the Unix socket
shopnest_dev     = host=/var/run/postgresql port=5432 dbname=shopnest_dev
;; jobs host and migrations: session pooling, for session advisory locks and SET (section 6)
shopnest_session = host=/var/run/postgresql port=5432 dbname=shopnest_dev pool_mode=session pool_size=10

[users]
;; analysts: their psql sessions keep SET and temp tables; at most 3 server connections (Lesson 13.1)
report_user = pool_mode=session max_user_connections=3

[pgbouncer]
listen_addr = *
listen_port = 6432

;; TLS between clients and PgBouncer, with Lesson 13.3's certificate (the socket to PostgreSQL needs none)
client_tls_sslmode   = require
client_tls_cert_file = /etc/shopnest/tls/server.crt
client_tls_key_file  = /etc/shopnest/tls/server.key
client_tls_protocols = tlsv1.3

;; who may connect from where, and how: Lesson 13.3's rules, in PgBouncer's hba file (9.3)
auth_type     = hba
auth_hba_file = /etc/pgbouncer/pgbouncer_hba.conf
auth_file     = /etc/pgbouncer/userlist.txt
auth_user     = shopnest_pgbouncer
auth_query    = SELECT usename, passwd FROM pgbouncer.get_auth($1)
auth_dbname   = shopnest_dev

pool_mode            = transaction
max_client_conn      = 5000
default_pool_size    = 20
reserve_pool_size    = 5
reserve_pool_timeout = 3
max_db_connections   = 60
max_prepared_statements = 200
query_wait_timeout   = 10
server_login_retry   = 2
;; pgJDBC sends this at login; nothing else is ignored
ignore_startup_parameters = extra_float_digits

admin_users = pgbouncer_admin
stats_users = shopnest_pgbouncer
log_connections    = 0
log_disconnections = 0
```

Changes from the lab:

- **Unix socket** to the local PostgreSQL: no TCP, no TLS needed between them.
- **`shopnest_session`**, a second name for the same database in **session** mode, and **`report_user`** in session mode with at most 3 connections, so analysts' `SET` and temp tables work.
- **`query_wait_timeout = 10`**: shorter than the API's 15-second request timeout.
- **`server_login_retry = 2`** (section 7.5).
- **Connection logging off**: at hundreds of logins per second the log becomes the bottleneck; `SHOW STATS` and Lesson 15.3's metrics cover it.

`userlist.txt` (mode `0600`, owner `postgres`, not in Git: Lesson 13.3) holds only the `shopnest_pgbouncer` and `pgbouncer_admin` passwords. `migrations/024_pgbouncer_auth.sql` runs once, on the primary; the role and function replicate to the others.

### 9.3 Access rules: `ops/pgbouncer/pgbouncer_hba.conf` and `ops/pg_hba.conf`

Clients now reach PostgreSQL through PgBouncer, so the per-host rules from Lesson 13.3 must be enforced **in PgBouncer**. PgBouncer reads a file in `pg_hba.conf` format (a subset: `local`, `host`, `hostssl`, `hostnossl`; methods such as `scram-sha-256`, `cert`, `peer`, `reject`):

```
# ops/pgbouncer/pgbouncer_hba.conf: who may connect to PgBouncer, from where (Lesson 15.2).
# The same rules as Lesson 13.3's ops/pg_hba.conf for these roles. First match wins.
# TYPE    DATABASE                      USER              ADDRESS           METHOD
hostssl   shopnest_dev                  shopnest_web      10.13.3.16/28     scram-sha-256
hostssl   shopnest_session              shopnest_jobs     10.13.3.36/32     scram-sha-256
hostssl   shopnest_session              shopnest_app      10.13.3.40/32     scram-sha-256
hostssl   shopnest_dev,shopnest_session report_user       10.13.3.64/26     scram-sha-256
hostssl   pgbouncer                     pgbouncer_admin   10.13.3.64/26     scram-sha-256
host      all                           all               0.0.0.0/0         reject
```

And in Lesson 13.3's `ops/pg_hba.conf` on the database servers, PgBouncer's connections arrive through the socket:

```
# PgBouncer (Lesson 15.2): local connections from the PgBouncer on this server
local     shopnest_dev   shopnest_pgbouncer,shopnest_web,shopnest_jobs,shopnest_app,report_user   scram-sha-256
```

PgBouncer logs in to PostgreSQL as each user with the SCRAM keys from the client's own login (it never knows the password), which works because `get_auth` hands it the same secret PostgreSQL checks. The direct `hostssl` lines for those roles from the API subnet can now be removed from `ops/pg_hba.conf`: the API has no reason to reach port 5432 any more.

### 9.4 `ops/haproxy/haproxy.cfg`

Lesson 14.5's file, with the server port changed from 5432 to **6432** in both `listen` sections (the health checks still go to Patroni on 8008):

```
listen primary
    bind 127.0.0.1:5000
    option httpchk OPTIONS /primary
    http-check expect status 200
    default-server inter 2s fall 2 rise 2 on-marked-down shutdown-sessions check-ssl verify required ca-file /etc/shopnest/tls/ca.crt
    server db1 10.13.3.5:6432 check port 8008
    server db2 10.13.3.6:6432 check port 8008
    server db3 10.13.3.7:6432 check port 8008
```

(and the same for `replicas`). The jobs host connects to `dbname=shopnest_session` on the same port. Patroni's own checks are unchanged: a server whose PostgreSQL isn't the primary answers `503` on `/primary`, so its PgBouncer gets no writes.

During a planned switchover (Lesson 14.5, section 11.1) the old primary's PgBouncer keeps its clients for a moment; HAProxy's `shutdown-sessions` closes them when the check fails, and `withRetry` reconnects to the new primary. For single-server maintenance without failover (a minor upgrade on a replica), use `PAUSE`/`RESUME` (section 7.5).

### 9.5 Monitoring

| Metric | From | Alert when |
|---|---|---|
| `cl_waiting`, `maxwait` | `SHOW POOLS` | Waiting > 0 for more than ~5 s; `maxwait` > 1 s |
| `avg_wait_time` | `SHOW STATS` | Rising: the pool is too small or queries got slower |
| Server connections in use vs `pool_size` | `SHOW POOLS` (`sv_active`) | At the limit for long periods |
| Reserve pool in use | `SHOW POOLS` | Often: raise `default_pool_size`, or find the slow query |
| PgBouncer CPU | OS | > 70% of one core (section 7.4) |
| Open files | `/proc/<pid>/limits` vs `SHOW LISTS` | Approaching the limit (section 7.3) |
| `53300` / `query_wait_timeout` errors in the API | Application logs | Any |

Lesson 15.3 wires these into the health dashboard (`pgbouncer_exporter` reads the admin console for Prometheus).

### 9.6 Clean up the lab

```bash
docker rm -f lab152pgb lab152db
docker network rm lab152net
docker image rm lab152-pgbouncer
```

---

## 10. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Raising `max_connections` to 2,000 | Memory per process, CPU thrashing, OOM risk (Lesson 15.1) | A pooler; keep `max_connections` small |
| A new connection per request | 200× slower; the client burns CPU on SCRAM | `pg.Pool` in every process; PgBouncer doesn't fix this |
| Session mode for a web API | One server connection per idle client: no saving | Transaction mode |
| `SET` in transaction mode | Another client's queries get the setting | `SET LOCAL`, `ALTER ROLE … SET` |
| Session advisory locks through PgBouncer | Two copies of a "single" job both run | `pg_advisory_xact_lock`, or a session-mode alias |
| SQL `PREPARE` | `prepared statement … already exists` / `does not exist` | Driver-level prepared statements with `max_prepared_statements` |
| `statement_timeout` / `options` in the connection config | `unsupported startup parameter` | Role settings |
| `LISTEN` through a transaction pool | Notifications never arrive | A direct connection |
| Copying every SCRAM secret into `userlist.txt` | A second place to rotate passwords; a file full of secrets | `auth_query` with a `SECURITY DEFINER` function |
| `auth_user`'s SCRAM secret in `userlist.txt` | `server login failed: wrong password type` | Its plain password, file mode 0600 |
| A superuser as PgBouncer admin via `auth_query` | `no such user` | A PgBouncer-only admin user in `auth_file` |
| Comment after a value in `pgbouncer.ini` | `invalid value … for parameter` | Comments on their own lines |
| Default open-files limit (1,024) | `accept() failed: Too many open files`, clients time out | `LimitNOFILE` / `--ulimit` ≥ the "max expected fd use" in the log |
| Not counting PgBouncer's pools in `max_connections` | Direct connections (DBAs, replication) refused | Budget pools + direct connections |
| A huge `default_pool_size` | No throughput gain, more CPU and memory | 2–4 × CPUs to start; measure |
| `query_wait_timeout` longer than the API timeout | Hung requests instead of clear errors | Shorter than the request timeout |
| Restarting PostgreSQL under PgBouncer without `PAUSE` | ~15 s of `server login has been failing` errors | `PAUSE` → restart → `RESUME`; lower `server_login_retry` |
| One PgBouncer at 100% CPU | Latency for everyone | `so_reuseport` with several processes |

---

## 11. Exercises

**Q1.** ShopNest's peak, after Black Friday's scaling: 100 API processes with `max: 10`, 20 jobs-host workers, 3 analysts. Compute the client connections to PgBouncer and the server connections to PostgreSQL with section 9.2's configuration. Is `max_connections = 200` (Lesson 15.1) still enough, and what else connects directly?

**Q2.** A developer adds this to a request handler, and a week later some unrelated reports start failing with `canceling statement due to statement timeout`. Explain, and rewrite it so it's safe.

```js
await pool.query("SET statement_timeout = '200ms'");
const { rows } = await pool.query('SELECT … FROM shop.products WHERE …');
```

**Q3.** Lesson 11.5's nightly cleanup takes `pg_try_advisory_lock(1)`, deletes in batches of 10,000 rows (one transaction per batch, for ~20 minutes), then unlocks. It moves behind PgBouncer. Which connection should it use, and why can't you simply switch to `pg_try_advisory_xact_lock`?

**Q4.** `SHOW POOLS` shows `cl_waiting = 300`, `sv_active = 20`, `maxwait = 4` for `shopnest_dev/shopnest_web` during a sale, and the API's p95 latency has gone from 40 ms to 4 s. A colleague wants to set `default_pool_size = 200`. What do you check first, and when would a bigger pool be the right answer?

**Q5.** Write the steps to apply a PostgreSQL **minor** upgrade (18.7 → 18.8) to a **replica** without a single error for the reports that read from it through PgBouncer. Which PgBouncer and Patroni commands, in which order?

**Q6.** Why does section 9.2 set `client_tls_sslmode = require` and not `verify-full`? What does the client side need for `verify-full` to work through HAProxy and PgBouncer (hint: Lesson 14.5, section 12.3)?

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** Clients to PgBouncer (on the primary): 100 × 10 = 1,000 from the API + 20 jobs + up to 3 analysts = **1,023**, well under `max_client_conn = 5000` (check the file limit: section 7.3). Server connections from the primary's PgBouncer: `shopnest_web` ≤ 20 (+ 5 reserve), `shopnest_session` ≤ 10, `report_user` ≤ 3, plus `shopnest_pgbouncer`'s lookups (a few): about **40**, and `max_db_connections = 60` caps `shopnest_dev` anyway. Direct connections: 2 replication (`db2`, `db3`), the slot sync workers are on the replicas, `analytics_sub` and the search indexer (Lesson 14.4), Patroni's own (a couple), monitoring (1–2), backups (`pgBackRest`, a few during a backup), DBAs (3 reserved for superusers). Total well under 100, so `max_connections = 200` has room. It could even go down, but it needs a restart and the memory isn't wasted while slots are unused (Lesson 15.1 budgets the worst case).

**A2.** In transaction mode, the `SET` runs in its own one-statement transaction, on whatever server connection the client got. Then the server connection goes back to the pool **with `statement_timeout = 200ms` still set**, and the next client to get it (perhaps a report) inherits it (section 6.1). Even the handler's own `SELECT` may run on another server connection without the setting. Safe version:

```js
const client = await pool.connect();
try {
  await client.query('BEGIN');
  await client.query("SET LOCAL statement_timeout = '200ms'");   // ends with the transaction
  const { rows } = await client.query('SELECT … FROM shop.products WHERE …');
  await client.query('COMMIT');
} catch (e) { await client.query('ROLLBACK'); throw e; } finally { client.release(); }
```

(In node-postgres, `client` is a PgBouncer client connection; `BEGIN … COMMIT` pins one server connection for the duration.)

**A3.** It must use the **session-mode** alias, `shopnest_session` (section 9.2), or connect directly. The job's work is many transactions over 20 minutes, and the lock must cover all of them. A transaction-level lock is released at the first `COMMIT`, so the second batch would run unprotected, and making the whole job one 20-minute transaction would hold locks and a snapshot that block `VACUUM` (Lesson 11.6). In session mode, the job's client keeps one server connection for its whole connection, so the session lock behaves as in Lesson 11.5.

**A4.** 300 clients are queued because all 20 server connections are busy for a long time: either each query got slower, or there are many more of them. Check **why the 20 are busy**: `pg_stat_activity` on the primary (`state`, `wait_event_type`, `query`, `now() - query_start`), and `pg_stat_statements` (Lesson 10.5) for the queries whose total time jumped. Typical causes: a missing index on a new query, a lock queue behind a migration (Lesson 12.4), a hot row being updated by every order (Lesson 11.3). A bigger pool doesn't fix any of these: with 200 server connections on 4 CPUs, the same slow work just runs in parallel more slowly, with more memory (Lesson 15.1). A bigger pool is right when server connections are busy **waiting on something outside the CPU** (I/O on a large database, short lock waits) and PostgreSQL's CPU isn't saturated: then a few more (30, 40) can raise throughput. Measure as in section 7.1.

**A5.** For a replica, say `db3`:

```bash
# on db3
psql -p 6432 -U pgbouncer_admin pgbouncer -c "PAUSE"          # wait for running queries, hold new ones
patronictl restart shopnest db3                               # after installing 18.8 packages: Patroni restarts PostgreSQL
#   (or: patronictl pause; apt upgrade; restart; resume, per Lesson 14.5's maintenance rules)
psql -p 6432 -U pgbouncer_admin pgbouncer -c "RESUME"
```

Reports that were running finish before `PAUSE` returns; new ones wait in PgBouncer during the restart (seconds) and then run. Do the other replica, then switch over (Lesson 14.5) and do the old primary the same way. A `PAUSE` that doesn't return quickly means a long report is running: wait, or cancel it, don't restart under it. Alternatively, take `db3` out of HAProxy's read pool first (`noloadbalance` tag, Lesson 14.5 exercise A2) so no reports arrive at all.

**A6.** `client_tls_sslmode` is the **server-side** setting (PgBouncer as the server): `require` means PgBouncer refuses clients that don't use TLS. Whether the **client** verifies PgBouncer's certificate is the client's `sslmode`. ShopNest's API connects with `sslmode=verify-full` (Lesson 13.3), to `db.shopnest.internal`, which on API servers resolves to the local HAProxy (Lesson 14.5, 12.3). HAProxy passes TLS through untouched (`mode tcp`), so the certificate the API sees is **PgBouncer's**, on whichever database server is primary. So each server's PgBouncer must present a certificate whose SAN includes `db.shopnest.internal` (the same certificate as PostgreSQL's, as configured in 9.2), signed by ShopNest's CA. (`verify-ca`/`verify-full` as PgBouncer settings would mean PgBouncer requires and checks **client** certificates.)

</details>

---

## Summary

- PostgreSQL uses **one process per connection**: 97 connections fit under `max_connections = 100`, and the 98th got `remaining connection slots are reserved for roles with the SUPERUSER attribute`. Raising the limit to thousands costs memory and CPU for idle connections.
- A **new connection per request** was **200× slower** than persistent ones, mostly from **SCRAM** on the client. Keep connections open with `pg.Pool`; PgBouncer improved reconnecting by only 24%.
- **PgBouncer** in **transaction** mode ran **2,000 clients on 20 server connections** at 55,000 queries/s, with the excess clients queued cheaply in PgBouncer. **4 server connections matched 90 direct ones** with 40% less PostgreSQL CPU.
- **`auth_query`** with a `SECURITY DEFINER` function means PgBouncer stores no application passwords. `auth_user` needs its plain password in `userlist.txt`; the admin user exists only in PgBouncer.
- Transaction mode **breaks session state**, each shown on a pool of one: a **`SET statement_timeout` leaked** into another client's report; **two copies of a cron job both got the same advisory lock**; SQL `PREPARE` leaked; startup `options` and node-postgres's `statement_timeout` were **refused**. PgBouncer handles **driver prepared statements** (`max_prepared_statements`) and `TimeZone`-like parameters. Use `SET LOCAL`, role settings, `pg_advisory_xact_lock`, or a **session-mode** alias.
- Limits: the **reserve pool** served a waiting client after 3 s; without it, **`query_wait_timeout`** ended the wait after 30 s. A default **1,024 open-files** limit capped PgBouncer at ~1,000 clients with `accept() failed: Too many open files`. PgBouncer is **single-threaded**.
- Restarting PostgreSQL under PgBouncer gave **15 s of errors** from the cached failed login (`server_login_retry`). With **`PAUSE` → restart → `RESUME`**: **zero errors**, one query waited 0.9 s.
- ShopNest: **PgBouncer on each database server** (Unix socket to PostgreSQL), HAProxy on the clients forwarding to **6432**, Lesson 13.3's per-host rules in PgBouncer's **hba file**, and session-mode aliases for jobs, migrations and analysts. Replication, logical consumers, Patroni and DBAs still connect **directly**.

**Next:** [Lesson 15.3: Monitoring](3_monitoring.md). ShopNest now has three PostgreSQL servers, three PgBouncers, three etcd members and a dozen HAProxies, and you've seen a dozen things worth an alert. Next: a health dashboard with `pg_stat_*`, the logs, `postgres_exporter`, `pgbouncer_exporter`, Prometheus and Grafana.
