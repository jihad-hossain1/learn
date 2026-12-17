# Lesson 14.5: High Availability & Failover

> **Level:** Production · **Time:** about 100 minutes · **Needs:** Lessons 10.5 (`pg_stat_statements`), 11.7 (WAL, LSNs, sequences), 13.3 (`ops/pg_hba.conf`, TLS, secrets), 14.2 (timelines), 14.3 (`db1`/`db2`, `shopnest_replicator`, slots, synchronous replication, `db.js`), 14.4 (`shopnest_cdc`, `analytics_sub`, `search_cdc`)

## What you'll learn

1. The four jobs of automatic failover: **detect**, **decide**, **fence**, **redirect**. Why a script that "promotes the replica when the primary doesn't answer" creates two primaries
2. How **Patroni** does them: a **leader key with a TTL** in **etcd**, an HA loop on every node, and a REST API that tells a proxy which node is the primary
3. Building a 3-node Patroni cluster with etcd and **HAProxy**, then **killing the primary**: 32 seconds without writes, no human, and the old primary rejoins by itself with **`pg_rewind`**
4. Making **14.4's logical slots follow the primary**: `failover = true`, `sync_replication_slots`, and the "sync-ready" check that decides whether a slot survives
5. What a failover can **lose**: an acknowledged order that vanished and whose ID went to another customer, and how **quorum synchronous replication** (`ANY 1 (db2, db3)`) stops it
6. **Split brain**: a cut-off primary demotes itself, what a **watchdog** adds, and why an etcd outage stopped all writes until **`failsafe_mode`**
7. The **application side**: HAProxy, a retry wrapper for the API, and **idempotent** checkout with `public_id`
8. **Day-2 operations** with `patronictl`: switchover, configuration changes, rolling restarts, maintenance mode

> 🔄 This lesson adds four files: **`ops/patroni/patroni.yml`** (section 12.1), **`ops/haproxy/haproxy.cfg`** (12.3), **`ops/failover_slots_check.sql`** (7.4) and **`ops/runbooks/primary_down.md`** (12.6). It changes **`ops/pg_hba.conf`** (12.2), the API's **`db.js`** (10.3), and 14.4's **`analytics_sub`** and **`search_cdc`** (12.4). There's no migration: nothing in the schema changes.
>
> 🧪 Sections 3–11 use a **Docker Compose lab**: three etcd members, three PostgreSQL servers managed by Patroni (`db1`, `db2`, `db3`), HAProxy, and 14.4's analytics server. All output is from PostgreSQL 18.7, Patroni 5.0.0, etcd 3.6.6, HAProxy 3.2, Node.js 20 and `pg` 8.23.1.

---

## 1. The ShopNest problem

At 03:07 on a Saturday, the host under `db1` loses power. Lesson 14.3's replica `db2` is fine, and less than a second behind. Here's how the night goes:

| Time | What happens |
|---|---|
| 03:07 | Checkout fails. Every API request returns 500 |
| 03:09 | The monitoring alert pages the on-call engineer |
| 03:21 | She's at her laptop. Is `db1` really dead, or is it the network? She can't SSH to it. She decides it's dead |
| 03:26 | `SELECT pg_promote()` on `db2` |
| 03:31 | `DATABASE_URL` changed on the four API servers, API restarted |
| 03:34 | Checkout works again. 27 minutes down |
| 03:50 | `analytics_sub` and the search indexer are still broken: their slots were on `db1` (Lesson 14.4, section 9.6) |
| 04:40 | The cloud provider restarts `db1`'s host. `db1` starts **as a primary**. The jobs host, whose config still says `db1`, writes 31 order-status updates to it |
| 05:15 | Someone notices. Those 31 updates are only on `db1` and must be copied over by hand. Then `db1` is rebuilt as a replica from scratch |

Every step was correct and still too slow, and step 04:40 created **two primaries**. ShopNest's goal for a server failure:

- **RTO under a minute, with nobody awake.** The replica takes over by itself.
- **RPO zero for acknowledged orders.** If the API told a customer "order confirmed", that order exists after the failover.
- **Never two primaries.** A primary that might be cut off from the others must stop accepting writes.
- **Everything follows the primary**: the API, the jobs host, the analytics subscription and the search indexer.

---

## 2. What automatic failover needs

Four jobs, each harder than it looks:

| Job | Question | The naive answer | Why it fails |
|---|---|---|---|
| **Detect** | Is the primary dead? | `db2` pings `db1`; no answer for 10 s means dead | `db2` may be the one that's cut off. Or `db1` is just slow |
| **Decide** | Who becomes the new primary? | `db2`, the replica | With two replicas, both decide. And a replica far behind must not win |
| **Fence** | How do we stop the old primary from taking writes? | It's dead, it can't | A "dead" primary on the other side of a network split is alive, and clients can still reach it |
| **Redirect** | How do clients find the new primary? | Change `DATABASE_URL` | Needs a human, a deploy, or both |

The answer to the first three is to let the servers agree through a **consensus store** instead of trusting their own view of the network. ShopNest uses **etcd** (a small key-value store built on the Raft protocol; Consul and ZooKeeper work the same way). With three etcd members, any **two** of them form a majority, and only a majority can change a key. A network split can leave one side with a majority, never both.

**Patroni** is a program that runs next to PostgreSQL on every database server and does the rest:

```
         etcd1        etcd2        etcd3       ← the DCS: /service/shopnest/leader = "db1", TTL 30 s
           ▲            ▲            ▲
   ┌───────┴────────────┼────────────┴───────┐
 Patroni             Patroni              Patroni          ← one per server, HA loop every 10 s
 db1 (primary) ──WAL──► db2 (replica)        db3 (replica)
   REST :8008          REST :8008           REST :8008
      ▲                    ▲                    ▲
      └──────── HAProxy: "who answers 200 on /primary?" ────── API, jobs, analytics
                pgproxy:5000 (writes) · pgproxy:5001 (reads)
```

Patroni calls etcd the **DCS** (distributed configuration store). Every `loop_wait` seconds (10 by default), each node runs its **HA loop**:

- **The primary** renews the **leader key**, a key in etcd with a **TTL** (30 s). If it can't renew it within `retry_timeout` (10 s), it **demotes itself**: it restarts PostgreSQL as a read-only replica. That's the fence.
- **A replica** checks the leader key. If it names a leader, the replica follows that leader. If the key has **expired**, there's a **leader race**: each replica asks the others (through their REST APIs) how far they've replayed. Only a replica that is the most up to date, and no more than `maximum_lag_on_failover` behind the old primary, tries to create the leader key. etcd lets exactly one create succeed. The winner promotes itself.
- **A proxy** (HAProxy) asks each node's REST API `GET /primary`. Only the node holding the leader key answers `200`.

Patroni enforces one rule between its three timers: **`loop_wait + 2 × retry_timeout ≤ ttl`** (10 + 20 ≤ 30). The primary must give up its role before its key expires, so a replica can never promote while the old primary still thinks it's in charge.

---

## 3. Lab setup

### 3.1 The image

Patroni is a Python program. The lab image is the official `postgres:18` image with Patroni added:

```bash
mkdir -p lab145/conf lab145/app && cd lab145      # run the rest of the lesson from here
```

```dockerfile
# lab145/Dockerfile: PostgreSQL 18 + Patroni (with etcd v3 support)
FROM postgres:18
RUN apt-get update \
 && apt-get install -y --no-install-recommends python3-venv curl \
 && python3 -m venv /opt/patroni \
 && /opt/patroni/bin/pip install --no-cache-dir 'patroni[etcd3]' psycopg2-binary \
 && ln -s /opt/patroni/bin/patroni /opt/patroni/bin/patronictl /usr/local/bin/ \
 && rm -rf /var/lib/apt/lists/*
USER postgres
ENTRYPOINT ["patroni", "/etc/patroni.yml"]
```

```bash
docker build -t lab145-patroni .
docker run --rm --entrypoint patroni lab145-patroni --version
```

```
patroni 5.0.0
```

If `apt-get` hangs on `Temporary failure resolving 'deb.debian.org'`, Docker's build network can't reach your DNS server. `docker build --network host -t lab145-patroni .` works around it.

The image's entry point is Patroni, not PostgreSQL. **Patroni starts and stops PostgreSQL**: you never run `pg_ctl` or `docker restart` to manage the database yourself.

### 3.2 `conf/patroni.yml`

One file for all three nodes. The parts that differ per node (its name and addresses) come from environment variables in `compose.yaml`, and so do the passwords:

```yaml
# lab145/conf/patroni.yml: one file for all three database nodes (Lesson 14.5).
# Each node's name and addresses, and all passwords, come from PATRONI_* environment variables.
scope: shopnest                # the cluster's name: every node with the same scope is one cluster
namespace: /service/           # key prefix in etcd: /service/shopnest/…

restapi:
  listen: 0.0.0.0:8008         # health checks (HAProxy) and patronictl talk to this

etcd3:
  hosts: 10.14.5.11:2379,10.14.5.12:2379,10.14.5.13:2379

bootstrap:
  # Written to etcd ONCE, when the cluster is created. Change it later with: patronictl edit-config
  dcs:
    ttl: 30                    # the leader key expires 30 s after its last renewal
    loop_wait: 10              # every node runs its HA loop every 10 s
    retry_timeout: 10          # how long to retry etcd or PostgreSQL before giving up
    maximum_lag_on_failover: 1048576   # never promote a replica more than 1 MB behind
    postgresql:
      use_pg_rewind: true      # a failed primary rejoins as a replica without a full copy
      use_slots: true          # a physical slot for every member, on every member
      parameters:
        wal_level: logical     # for 14.4's publications
        wal_log_hints: on      # pg_rewind needs it
        hot_standby_feedback: on
        max_wal_senders: 10
        max_replication_slots: 10
        max_slot_wal_keep_size: 20GB   # as in Lesson 14.3
        sync_replication_slots: on     # PostgreSQL 17+: standbys keep copies of failover slots
  initdb:
    - encoding: UTF8
    - locale: C.UTF-8

postgresql:
  listen: 0.0.0.0:5432
  use_unix_socket: true        # Patroni's own connections go through the Unix socket…
  use_unix_socket_repl: true   # …including its replication connections
  data_dir: /var/lib/postgresql/data
  bin_dir: /usr/lib/postgresql/18/bin
  pgpass: /tmp/pgpass
  authentication:
    superuser:
      username: postgres
    replication:
      username: shopnest_replicator    # the role from Lesson 14.3
    rewind:
      username: shopnest_rewind
  pg_hba:                      # Patroni writes pg_hba.conf from this list, on every node
    - local   all          postgres                             peer
    - local   replication  shopnest_replicator                  scram-sha-256
    - local   all          all                                  reject
    - host    replication  shopnest_replicator  10.14.5.0/24    scram-sha-256
    - host    replication  shopnest_cdc         10.14.5.0/24    scram-sha-256
    - host    all          all                  10.14.5.0/24    scram-sha-256
    - host    all          all                  0.0.0.0/0       reject
```

Three kinds of settings live here:

| Section | Stored in | Applies to | Changed with |
|---|---|---|---|
| `bootstrap.dcs` | **etcd**, once, when the cluster is created | Every node | `patronictl edit-config` (section 11.3) |
| `postgresql`, `restapi`, `etcd3` | This file | This node | Edit the file, `patronictl reload` |
| `PATRONI_*` variables | The environment | This node | Restart Patroni |

PostgreSQL settings that must be the same on every node, like `wal_level` or `max_connections`, belong in the DCS. Patroni writes them into each node's `postgresql.conf`. **Don't use `ALTER SYSTEM`** on a Patroni node: it changes one node only, and the next failover lands on a node without the change.

Patroni creates the `replication` and `rewind` users when it bootstraps the cluster. `shopnest_rewind` gets only the functions `pg_rewind` needs, so it's not a superuser.

Both `use_unix_socket` lines matter. Without the second one, every replica's Patroni connected to itself over `127.0.0.1` every second, and the log filled with `no pg_hba.conf entry for replication connection from host "127.0.0.1"` (section 14).

### 3.3 `conf/haproxy.cfg`

HAProxy forwards TCP connections. It doesn't understand PostgreSQL at all: it asks Patroni's REST API which node to send each port to:

```
# lab145/conf/haproxy.cfg: route each port to the right node by asking Patroni (Lesson 14.5)
global
    maxconn 500

defaults
    mode tcp
    timeout connect 4s
    timeout client  30m
    timeout server  30m
    timeout check   2s

listen stats
    mode http
    bind *:7000
    stats enable
    stats uri /

# Writes: only the node whose Patroni answers 200 on /primary
listen primary
    bind *:5000
    option httpchk OPTIONS /primary
    http-check expect status 200
    default-server inter 2s fall 2 rise 2 on-marked-down shutdown-sessions
    server db1 10.14.5.5:5432 check port 8008
    server db2 10.14.5.6:5432 check port 8008
    server db3 10.14.5.7:5432 check port 8008

# Reads: any replica that is streaming (200 on /replica), round robin
listen replicas
    bind *:5001
    balance roundrobin
    option httpchk OPTIONS /replica
    http-check expect status 200
    default-server inter 2s fall 2 rise 2 on-marked-down shutdown-sessions
    server db1 10.14.5.5:5432 check port 8008
    server db2 10.14.5.6:5432 check port 8008
    server db3 10.14.5.7:5432 check port 8008
```

`inter 2s fall 2 rise 2`: check every 2 s; a node is out after 2 failed checks and back in after 2 good ones. `on-marked-down shutdown-sessions` closes the connections HAProxy already forwarded to a node when that node stops being the primary, so no client stays connected to a demoted server.

### 3.4 `compose.yaml`

```yaml
# lab145/compose.yaml: 3 etcd + 3 Patroni/PostgreSQL + HAProxy + an analytics server (Lesson 14.5). Lab only.
name: lab145

x-etcd: &etcd
  image: quay.io/coreos/etcd:v3.6.6
  environment: &etcd-env
    ETCD_INITIAL_CLUSTER: etcd1=http://10.14.5.11:2380,etcd2=http://10.14.5.12:2380,etcd3=http://10.14.5.13:2380
    ETCD_INITIAL_CLUSTER_STATE: new
    ETCD_INITIAL_CLUSTER_TOKEN: lab145
    ETCD_LISTEN_PEER_URLS: http://0.0.0.0:2380
    ETCD_LISTEN_CLIENT_URLS: http://0.0.0.0:2379
    ETCD_DATA_DIR: /etcd-data

x-db: &db
  image: lab145-patroni
  volumes:
    - ./conf/patroni.yml:/etc/patroni.yml:ro,Z
  environment: &db-env
    PATRONI_SUPERUSER_PASSWORD: lab_super_pw      # lab-only passwords (Lesson 13.3 for real ones)
    PATRONI_REPLICATION_PASSWORD: lab_repl_pw
    PATRONI_REWIND_PASSWORD: lab_rewind_pw
  stop_grace_period: 30s

services:
  etcd1:
    <<: *etcd
    container_name: lab145-etcd1
    environment: { <<: *etcd-env, ETCD_NAME: etcd1, ETCD_INITIAL_ADVERTISE_PEER_URLS: http://10.14.5.11:2380, ETCD_ADVERTISE_CLIENT_URLS: http://10.14.5.11:2379 }
    networks: { lab145net: { ipv4_address: 10.14.5.11 } }
  etcd2:
    <<: *etcd
    container_name: lab145-etcd2
    environment: { <<: *etcd-env, ETCD_NAME: etcd2, ETCD_INITIAL_ADVERTISE_PEER_URLS: http://10.14.5.12:2380, ETCD_ADVERTISE_CLIENT_URLS: http://10.14.5.12:2379 }
    networks: { lab145net: { ipv4_address: 10.14.5.12 } }
  etcd3:
    <<: *etcd
    container_name: lab145-etcd3
    environment: { <<: *etcd-env, ETCD_NAME: etcd3, ETCD_INITIAL_ADVERTISE_PEER_URLS: http://10.14.5.13:2380, ETCD_ADVERTISE_CLIENT_URLS: http://10.14.5.13:2379 }
    networks: { lab145net: { ipv4_address: 10.14.5.13 } }

  db1:
    <<: *db
    container_name: lab145-db1
    environment: { <<: *db-env, PATRONI_NAME: db1, PATRONI_RESTAPI_CONNECT_ADDRESS: 10.14.5.5:8008, PATRONI_POSTGRESQL_CONNECT_ADDRESS: 10.14.5.5:5432 }
    networks: { lab145net: { ipv4_address: 10.14.5.5 } }
  db2:
    <<: *db
    container_name: lab145-db2
    environment: { <<: *db-env, PATRONI_NAME: db2, PATRONI_RESTAPI_CONNECT_ADDRESS: 10.14.5.6:8008, PATRONI_POSTGRESQL_CONNECT_ADDRESS: 10.14.5.6:5432 }
    networks: { lab145net: { ipv4_address: 10.14.5.6 } }
  db3:
    <<: *db
    container_name: lab145-db3
    environment: { <<: *db-env, PATRONI_NAME: db3, PATRONI_RESTAPI_CONNECT_ADDRESS: 10.14.5.7:8008, PATRONI_POSTGRESQL_CONNECT_ADDRESS: 10.14.5.7:5432 }
    networks: { lab145net: { ipv4_address: 10.14.5.7 } }

  haproxy:
    image: haproxy:3.2
    container_name: lab145-haproxy
    volumes:
      - ./conf/haproxy.cfg:/usr/local/etc/haproxy/haproxy.cfg:ro,Z
    ports:
      - "127.0.0.1:55550:5000"    # writes → the primary, wherever it is
      - "127.0.0.1:55551:5001"    # reads  → the replicas
      - "127.0.0.1:55552:7000"    # HAProxy's stats page: http://127.0.0.1:55552/
    networks:
      lab145net:
        ipv4_address: 10.14.5.10
        aliases: [pgproxy.shopnest.internal]

  analytics:                      # Lesson 14.4's analytics server: a plain PostgreSQL that subscribes
    image: postgres:18
    container_name: lab145-analytics
    environment: { POSTGRES_PASSWORD: lab_super_pw }
    networks: { lab145net: { ipv4_address: 10.14.5.40 } }

networks:
  lab145net:
    name: lab145net
    ipam:
      config:
        - subnet: 10.14.5.0/24
```

The lab's network plan:

| Address | Name | What |
|---|---|---|
| `10.14.5.5`, `.6`, `.7` | `db1`, `db2`, `db3` | PostgreSQL + Patroni (REST API on port 8008) |
| `10.14.5.10` | `pgproxy.shopnest.internal` | HAProxy: 5000 writes, 5001 reads, 7000 stats |
| `10.14.5.11`–`.13` | `etcd1`–`etcd3` | The DCS |
| `10.14.5.20` | | The "checkout API" writer (section 5) |
| `10.14.5.40` | | The analytics server (Lesson 14.4) |

In production, `etcd` runs either on its own three small machines or next to Patroni on the three database servers (section 12.1). It never runs on just one machine: a single etcd is a single point of failure for the whole cluster.

### 3.5 Start it

```bash
docker compose up -d
sleep 30
docker exec lab145-db1 patronictl -c /etc/patroni.yml list
```

```
+ Cluster: shopnest (7720327847821086753) -+----+-------------+-----+------------+-----+
| Member | Host      | Role    | State     | TL | Receive LSN | Lag | Replay LSN | Lag |
+--------+-----------+---------+-----------+----+-------------+-----+------------+-----+
| db1    | 10.14.5.5 | Replica | streaming |  1 |   0/4000060 |   0 |  0/4000060 |   0 |
| db2    | 10.14.5.6 | Replica | streaming |  1 |   0/4000060 |   0 |  0/4000060 |   0 |
| db3    | 10.14.5.7 | Leader  | running   |  1 |             |     |            |     |
+--------+-----------+---------+-----------+----+-------------+-----+------------+-----+
```

Three empty containers became a replicated cluster with no `initdb`, `pg_basebackup` or `standby.signal` typed by you. The logs show the race (`docker logs lab145-db3`, `docker logs lab145-db1`):

```
db3: 17:35:01,847 INFO: Lock owner: None; I am db3
db3: 17:35:01,949 INFO: trying to bootstrap a new cluster
db1: 17:35:01,999 INFO: failed to acquire initialize lock
db1: 17:35:11,867 INFO: waiting for leader to bootstrap
db3: 17:35:12,503 INFO: initialized a new cluster
db1: 17:35:12,443 INFO: trying to bootstrap from leader 'db3'
db1: 17:35:21,298 INFO: replica has been created using basebackup
db3: 17:35:22,546 INFO: no action. I am (db3), the leader with the lock
```

All three tried to create the `initialize` key in etcd. `db3` won and ran `initdb`; the others waited, then cloned `db3` with `pg_basebackup`. Your winner may be different.

To match Lesson 14.3 (and the rest of this lesson), make `db1` the primary. A **switchover** is a planned, clean change of primary (section 11.1):

```bash
docker exec lab145-db1 patronictl -c /etc/patroni.yml switchover --candidate db1 --force
```

```
+ Cluster: shopnest (7720327847821086753) -+----+-------------+-----+------------+-----+
| Member | Host      | Role    | State     | TL | Receive LSN | Lag | Replay LSN | Lag |
+--------+-----------+---------+-----------+----+-------------+-----+------------+-----+
| db1    | 10.14.5.5 | Leader  | running   |  2 |             |     |            |     |
| db2    | 10.14.5.6 | Replica | streaming |  2 |   0/40002E8 |   0 |  0/40002E8 |   0 |
| db3    | 10.14.5.7 | Replica | streaming |  2 |   0/40002E8 |   0 |  0/40002E8 |   0 |
+--------+-----------+---------+-----------+----+-------------+-----+------------+-----+
```

`TL` is the **timeline** (Lesson 14.2). Every promotion starts a new one.

Two helpers. `pctl` runs `patronictl` on the first node that's running, because the node you'd normally use may be the one you just killed. `cpsql` is `psql` from a throwaway client container on the lab network:

```bash
pctl() {
  for n in db1 db2 db3; do
    if [ "$(docker inspect -f '{{.State.Running}}' lab145-$n)" = true ]; then
      docker exec -i lab145-$n patronictl -c /etc/patroni.yml "$@"; return
    fi
  done
}
cpsql() { docker run --rm -i --network lab145net postgres:18 psql "$@"; }
```

> Each experiment below says which node should be the primary at the start. Failovers make that random, so if yours differs, run `pctl switchover --candidate dbN --force` first.

### 3.6 ShopNest data, and 14.4's consumers

Just enough of ShopNest, with **lab-only** passwords:

```sql
-- lab145/setup.sql: just enough ShopNest for this lesson (lab-only passwords)
CREATE ROLE shopnest_app LOGIN PASSWORD 'app_pw';
CREATE ROLE shopnest_web LOGIN PASSWORD 'web_pw';
CREATE ROLE report_user  LOGIN PASSWORD 'report_pw';
CREATE ROLE shopnest_cdc LOGIN REPLICATION BYPASSRLS PASSWORD 'cdc_pw';      -- as in Lesson 14.4
CREATE DATABASE shopnest_dev OWNER shopnest_app;
\c shopnest_dev
SET ROLE shopnest_app;
CREATE SCHEMA shop;
CREATE TABLE shop.products (
  id    bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  name  text NOT NULL,
  price numeric(10,2) NOT NULL
);
CREATE TABLE shop.orders (
  id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  public_id   uuid NOT NULL DEFAULT uuidv7() UNIQUE,
  customer_id bigint NOT NULL,
  status      text NOT NULL DEFAULT 'pending',
  total       numeric(10,2) NOT NULL,
  created_at  timestamptz NOT NULL DEFAULT now()
);
INSERT INTO shop.products (name, price) SELECT 'Product ' || g, 5 + g % 50 FROM generate_series(1, 200) g;
INSERT INTO shop.orders (customer_id, total) SELECT 1 + g % 500, 10 + g % 90 FROM generate_series(1, 1000) g;
GRANT USAGE ON SCHEMA shop TO shopnest_web, report_user, shopnest_cdc;
GRANT SELECT, INSERT ON shop.orders TO shopnest_web;
GRANT SELECT ON shop.products TO shopnest_web;
GRANT SELECT ON ALL TABLES IN SCHEMA shop TO report_user, shopnest_cdc;
CREATE PUBLICATION shopnest_analytics FOR TABLE shop.orders, shop.products;   -- 14.4 (fewer tables here)
CREATE PUBLICATION shopnest_search    FOR TABLE shop.products;
```

And the analytics server's copy, subscribed **exactly the way Lesson 14.4 did it**, straight to `db1`:

```sql
-- lab145/analytics.sql: the analytics server's copy, subscribed the way Lesson 14.4 did it
CREATE DATABASE shopnest_analytics;
\c shopnest_analytics
CREATE SCHEMA shop;
CREATE TABLE shop.products (id bigint PRIMARY KEY, name text NOT NULL, price numeric(10,2) NOT NULL);
CREATE TABLE shop.orders (id bigint PRIMARY KEY, public_id uuid NOT NULL, customer_id bigint NOT NULL,
                          status text NOT NULL, total numeric(10,2) NOT NULL, created_at timestamptz NOT NULL);
CREATE SUBSCRIPTION analytics_sub
    CONNECTION 'host=10.14.5.5 port=5432 dbname=shopnest_dev user=shopnest_cdc password=cdc_pw'
    PUBLICATION shopnest_analytics;
```

```bash
docker exec -i lab145-db1 psql -U postgres -q -v ON_ERROR_STOP=1 < setup.sql
docker exec lab145-db1 psql -U postgres -d shopnest_dev \
       -c "SELECT slot_name FROM pg_create_logical_replication_slot('search_cdc', 'pgoutput')"   # 14.4's indexer slot
docker exec -i lab145-analytics psql -U postgres -v ON_ERROR_STOP=1 < analytics.sql
```

```
NOTICE:  created replication slot "analytics_sub" on publisher
CREATE SUBSCRIPTION
```

`setup.sql` ran once, on `db1`. Roles, databases, tables and publications reached `db2` and `db3` through replication.

---

## 4. A tour of the running cluster

### 4.1 What's in etcd

```bash
docker exec lab145-etcd1 etcdctl get --prefix /service/shopnest --keys-only
docker exec lab145-etcd1 etcdctl get /service/shopnest/leader --print-value-only
```

```
/service/shopnest/config
/service/shopnest/failover
/service/shopnest/history
/service/shopnest/initialize
/service/shopnest/leader
/service/shopnest/members/db1
/service/shopnest/members/db2
/service/shopnest/members/db3
/service/shopnest/status
db1
```

| Key | Holds |
|---|---|
| `leader` | The name of the primary. **Attached to a lease with a TTL** |
| `members/<name>` | Each node's state, role, addresses, WAL position. Also has a TTL: a node that stops reporting disappears |
| `config` | The `bootstrap.dcs` settings, shared by every node |
| `initialize` | The cluster's system identifier: proof it was bootstrapped |
| `history` | Every promotion: timeline, LSN, time, new leader |
| `status` | The leader's latest WAL position and its slots' positions |

The leader key's lease:

```bash
LEASE=$(docker exec lab145-etcd1 etcdctl get /service/shopnest/leader -w json \
        | python3 -c 'import json,sys; print(format(json.load(sys.stdin)["kvs"][0]["lease"], "x"))')
docker exec lab145-etcd1 etcdctl lease timetolive $LEASE
```

```
lease 315ba2851256ed04 granted with TTL(30s), remaining(20s)
```

`remaining(20s)`: `db1` renewed it 10 s ago, on its last HA loop. If `db1` stops renewing, the key is gone 20 s from now. That's the clock a failover runs on.

A member key:

```bash
docker exec lab145-etcd1 etcdctl get /service/shopnest/members/db2 --print-value-only | python3 -m json.tool
```

```json
{
    "conn_url": "postgres://10.14.5.6:5432/postgres",
    "api_url": "http://10.14.5.6:8008/patroni",
    "state": "running",
    "role": "replica",
    "version": "5.0.0",
    "xlog_location": 72015288,
    "replay_lsn": 72015288,
    "receive_lsn": 72015288,
    "replication_state": "streaming",
    "timeline": 2
}
```

### 4.2 The REST API

Every Patroni answers HTTP health checks on port 8008. The status code is the answer:

```bash
for p in primary replica; do for n in 5 6 7; do
  printf "GET /%-8s on 10.14.5.$n → " $p
  docker run --rm --network lab145net curlimages/curl -s -o /dev/null -w '%{http_code}\n' http://10.14.5.$n:8008/$p
done; done
```

```
GET /primary  on 10.14.5.5 → 200
GET /primary  on 10.14.5.6 → 503
GET /primary  on 10.14.5.7 → 503
GET /replica  on 10.14.5.5 → 503
GET /replica  on 10.14.5.6 → 200
GET /replica  on 10.14.5.7 → 200
```

| Endpoint | `200` when the node is… | Use |
|---|---|---|
| `/primary` | The leader, running | The write port |
| `/replica` | A running, streaming replica | The read port |
| `/replica?lag=1MB` | A replica less than 1 MB behind | A read port that drops lagging replicas |
| `/read-only` | The leader **or** a replica | Reads that may fall back to the primary |
| `/quorum` | A quorum standby (section 8.2) | Reads that must be (nearly) current |
| `/health` | PostgreSQL running, any role | Monitoring |
| `/patroni`, `/cluster` | Always; JSON with all the details | `patronictl`, dashboards |

### 4.3 Slots everywhere

```bash
for n in db1 db2 db3; do echo "== $n"
  docker exec lab145-$n psql -U postgres -Atc "SELECT slot_name, slot_type, active FROM pg_replication_slots ORDER BY 1"
done
```

```
== db1
analytics_sub|logical|t
db2|physical|t
db3|physical|t
search_cdc|logical|f
== db2
db1|physical|f
db3|physical|f
== db3
db1|physical|f
db2|physical|f
```

With `use_slots`, Patroni keeps a **physical slot for every other member on every member** (Lesson 14.3 created them by hand). On the replicas they aren't used yet, but they hold back WAL for the others, so whichever node is promoted already keeps the WAL its new replicas need.

And the logical slots? `analytics_sub` and `search_cdc` exist **only on `db1`**. Keep that in mind.

### 4.4 The shared configuration

```bash
pctl show-config
```

```yaml
loop_wait: 10
maximum_lag_on_failover: 1048576
postgresql:
  parameters:
    hot_standby_feedback: true
    max_replication_slots: 10
    max_slot_wal_keep_size: 20GB
    max_wal_senders: 10
    sync_replication_slots: true
    wal_level: logical
    wal_log_hints: true
  use_pg_rewind: true
  use_slots: true
retry_timeout: 10
ttl: 30
```

That's the `config` key in etcd, copied from `bootstrap.dcs` on the first start. Editing `bootstrap.dcs` in the file afterwards does nothing.

---

## 5. 03:07: kill the primary

`db1` is the primary. A pretend checkout API opens a new connection for every order, through HAProxy's write port, twice a second:

```sh
#!/bin/sh
# lab145/writer.sh: a pretend checkout API. Opens a new connection for every order, through HAProxy's write port.
while true; do
  out=$(psql "host=pgproxy.shopnest.internal port=5000 dbname=shopnest_dev user=shopnest_web connect_timeout=2" -qAtc \
    "INSERT INTO shop.orders (customer_id, total) VALUES (7, 19.99)
     RETURNING 'order ' || id || ' on ' || host(inet_server_addr())" 2>&1 | head -1 | cut -c1-95)
  echo "$(date +%T.%1N) $out"
  sleep 0.5
done
```

```bash
chmod +x writer.sh
docker run -d --name lab145-writer --network lab145net --ip 10.14.5.20 -e PGPASSWORD=web_pw \
       -v "$PWD/writer.sh:/writer.sh:ro,Z" postgres:18 /writer.sh
sleep 4; date -u +%T.%N | cut -c1-10; docker kill lab145-db1     # SIGKILL: like pulling the power cord
sleep 50; docker logs lab145-writer | uniq -c -f1
```

```
17:36:50.8
      1 17:36:50.1 order 1007 on 10.14.5.5
      1 17:36:50.7 order 1008 on 10.14.5.5
     49 17:36:53.2 psql: error: connection to server at "pgproxy.shopnest.internal" (10.14.5.10), port 5000 failed
      1 17:37:23.1 order 1024 on 10.14.5.6
      1 17:37:23.7 order 1025 on 10.14.5.6
      1 17:37:24.2 order 1026 on 10.14.5.6
```

(`uniq -c -f1` folds repeated lines into one with a count.) **32.3 seconds** after `db1` died, orders were going to `db2` (`10.14.5.6`). Nobody did anything.

```bash
pctl list
```

```
+ Cluster: shopnest (7720327847821086753) -+----+-------------+-----+------------+-----+
| Member | Host      | Role    | State     | TL | Receive LSN | Lag | Replay LSN | Lag |
+--------+-----------+---------+-----------+----+-------------+-----+------------+-----+
| db2    | 10.14.5.6 | Leader  | running   |  3 |             |     |            |     |
| db3    | 10.14.5.7 | Replica | streaming |  3 |   0/44C58E0 |   0 |  0/44C58E0 |   0 |
+--------+-----------+---------+-----------+----+-------------+-----+------------+-----+
```

`db1` isn't even listed: its member key expired. `db3` already follows `db2`.

### 5.1 The 32 seconds, step by step

From `docker logs lab145-db2` and `lab145-db3` (shortened):

```
db2: 17:36:47,431 INFO: no action. I am (db2), a secondary, and following a leader (db1)
db2: 17:36:57,912 INFO: no action. I am (db2), a secondary, and following a leader (db1)
db2: 17:37:07,849 INFO: no action. I am (db2), a secondary, and following a leader (db1)
db2: 17:37:17,769 INFO: Got response from db3 http://10.14.5.7:8008/patroni: {"state": "running", … "role": "replica", …
db3: 17:37:17,770 INFO: Got response from db2 http://10.14.5.6:8008/patroni: {"state": "running", … "role": "replica", …
db2: 17:37:19,761 WARNING: Request failed to db1: GET http://10.14.5.5:8008/patroni (… ConnectTimeoutError …)
db2: 17:37:19,911 INFO: promoted self to leader by acquiring session lock
db3: 17:37:19,868 INFO: Could not take out TTL lock
db3: 17:37:19,898 INFO: following new leader after trying and failing to obtain lock
db2: 17:37:21,122 INFO: no action. I am (db2), the leader with the lock
```

| Time | Seconds | What |
|---|---|---|
| 17:36:47 | | `db1`'s last successful HA loop: leader key renewed, expires at about 17:37:17 |
| 17:36:50.8 | 0 | `db1` killed. Replication stops; the replicas' WAL receivers retry |
| 17:36:57, 17:37:07 | 6, 16 | HA loops on `db2` and `db3`: **the leader key still exists**, so they keep waiting. They can't tell a dead primary from a slow one |
| 17:37:17.8 | 27 | The key has expired. Leader race: each replica asks the other **and `db1`** for its WAL position. `db1` doesn't answer (2 s timeout) |
| 17:37:19.9 | 29.1 | Both are equally up to date. Both try to create the leader key; etcd lets `db2` win. `db2` promotes itself, `db3` follows it |
| 17:37:23.1 | 32.3 | HAProxy's checks (every 2 s, 2 in a row) see `db2` answer `200` on `/primary`. The first order goes through |

Most of the 32 seconds is the **TTL**: waiting to be sure. That's the price of never having two primaries. Exercise 1 makes it shorter, and shows what that costs.

The order IDs jumped from 1008 to 1024. A sequence writes its state to the WAL only every 32 values (Lesson 11.7), so the new primary continues from the last value `db1` logged. Gaps in IDs are normal after a failover. Never use an order ID to check that no order is missing.

### 5.2 A clean stop is much faster

`docker stop` (SIGTERM) is what a reboot or a host maintenance does. Patroni catches it, stops PostgreSQL cleanly, and **deletes the leader key itself**, so the replicas don't wait for the TTL. The same writer, with `db3` as the primary:

```bash
docker stop lab145-db3
```

```
      1 17:59:32.1 order 2108 on 10.14.5.7
      2 17:59:34.7 psql: error: connection to server at "pgproxy.shopnest.internal" (10.14.5.10), port 5000 failed
      1 17:59:37.8 order 2132 on 10.14.5.6
```

**5.7 seconds.** A crash costs about 30 s, a clean shutdown about 6 s, and a planned switchover is in between (section 11.1).

### 5.3 The API is back. The analytics server isn't

```bash
docker logs lab145-analytics 2>&1 | grep ERROR | tail -1
docker exec lab145-analytics psql -U postgres -d shopnest_analytics -Atc "SELECT max(id) FROM shop.orders"
```

```
ERROR:  apply worker for subscription "analytics_sub" could not connect to the publisher: connection to server at "10.14.5.5", port 5432 failed: Connection refused
1008
```

`analytics_sub` still points at `10.14.5.5`. Point it at the write port instead:

```sql
-- on the analytics server
ALTER SUBSCRIPTION analytics_sub
  CONNECTION 'host=pgproxy.shopnest.internal port=5000 dbname=shopnest_dev user=shopnest_cdc password=cdc_pw';
```

Nothing changed for 30 seconds: the apply worker was stuck in a TCP connect to the dead `db1`, and the connection string had no `connect_timeout`. Terminating it made the new connection string take effect, and showed the real problem:

```sql
SELECT pg_terminate_backend(pid) FROM pg_stat_subscription WHERE subname = 'analytics_sub';
```

```
ERROR:  could not start WAL streaming: ERROR:  replication slot "analytics_sub" does not exist
```

The slot lived on `db1` only (section 4.3). The changes made between the last thing the analytics server received and the moment someone creates a new slot are **gone for the subscriber**. The only safe repair is a full re-copy. `search_cdc` is gone too, and the search index has the same gap. Section 7 fixes this.

---

## 6. The old primary comes back

Section 1's 04:40 problem: `db1`'s host restarts. In the lab:

```bash
docker start lab145-db1
docker logs lab145-db1 2>&1 | grep -E "crash recovery|timeline|rewind|Done|starting as"
```

```
17:38:48,767 INFO: doing crash recovery in a single user mode
17:38:51,512 INFO: Local timeline=2 lsn=0/5000028
17:38:51,526 INFO: primary_timeline=3
17:38:51,574 INFO: running pg_rewind from db2
17:38:56,221 INFO: pg_rewind exit code=0
17:38:56,221 INFO:  stderr=pg_rewind: servers diverged at WAL location 0/44AE780 on timeline 2
pg_rewind: rewinding from last common checkpoint at 0/4000270 on timeline 2
pg_rewind: Done!
17:38:56,265 INFO: starting as a secondary
```

Before starting PostgreSQL, Patroni looked in etcd: the leader is `db2`, on timeline 3. So `db1` did **not** start as a primary. It:

1. Ran crash recovery, so its data files were consistent.
2. Compared timelines. `db1` was on timeline 2 up to `0/5000028`, but `db2` left timeline 2 at `0/44AE780`. Even the end-of-recovery record `db1` just wrote is something `db2` doesn't have, so `db1` **can't just follow `db2`**.
3. Ran **`pg_rewind`**: it copied from `db2` only the blocks that changed since the last common checkpoint, instead of the whole database. Without `pg_rewind`, Patroni would delete `db1`'s data directory and clone `db2` from scratch: hours for a big database.
4. Started as a replica of `db2`.

`pg_rewind` needs `wal_log_hints = on` or data checksums (both are on here), and the `shopnest_rewind` login on the current primary.

```bash
pctl history
```

```
+----+----------+------------------------------+----------------------------------+------------+
| TL |      LSN | Reason                       | Timestamp                        | New Leader |
+----+----------+------------------------------+----------------------------------+------------+
|  1 | 67109288 | no recovery target specified | 2026-12-17T17:36:16.275835+00:00 | db1        |
|  2 | 72017792 | no recovery target specified | 2026-12-17T17:37:20.031457+00:00 | db2        |
+----+----------+------------------------------+----------------------------------+------------+
```

Each line: "timeline `TL` ended at `LSN`, and `New Leader` started the next one". Timeline 1 ended at the switchover to `db1` (section 3.5), timeline 2 at the crash.

> ⚠️ `pg_rewind` **throws away** everything the old primary had that the new one doesn't. Here that was just an end-of-recovery record. Section 8.1 shows a case where it's a customer's order.

---

## 7. Logical slots that follow the primary

### 7.1 Failover slots (PostgreSQL 17+)

A logical slot remembers how far its consumer has read. That position exists only on the server where the slot was created. PostgreSQL 17 added **failover slots**: a standby keeps its own copy of the primary's slot, moved forward as the consumer reads. When the standby is promoted, the slot is there, at the right position.

| Piece | Where | In the lab |
|---|---|---|
| `failover = true` on the slot | The slot, on the primary | Set by `CREATE SUBSCRIPTION … WITH (failover = true)`, `pg_create_logical_replication_slot(…, failover => true)`, or `ALTER_REPLICATION_SLOT` |
| `sync_replication_slots = on` | Every standby | `bootstrap.dcs` (section 3.2): starts the **slot sync worker** |
| `hot_standby_feedback = on` | Every standby | `bootstrap.dcs` |
| A physical slot for the standby (`primary_slot_name`) | Every standby | Patroni's `use_slots` |
| `dbname` in `primary_conninfo` | Every standby | Patroni adds it |
| `synchronized_standby_slots` | The primary | Section 8.2 |

Patroni writes the standby side for you:

```bash
docker exec lab145-db1 psql -U postgres -Atc "SHOW primary_conninfo" -c "SHOW primary_slot_name"
```

```
dbname=postgres user=shopnest_replicator passfile=/tmp/pgpass host=10.14.5.7 port=5432 sslmode=prefer application_name=db1 gssencmode=prefer channel_binding=prefer sslnegotiation=postgres
db1
```

The slot sync worker uses that connection as a **normal** connection to the database `postgres`, not a replication connection. In `pg_hba.conf`, `shopnest_replicator` therefore needs a line for the database `postgres` as well as the `replication` line (section 12.2).

### 7.2 Rebuild 14.4's consumers

Start with `db1` as the primary (`pctl switchover --candidate db1 --force`). The subscription's slot is gone, so it has to be created again, with a full copy:

```sql
-- on the analytics server
ALTER SUBSCRIPTION analytics_sub DISABLE;
ALTER SUBSCRIPTION analytics_sub SET (slot_name = NONE);   -- the slot is gone; don't try to drop it
DROP SUBSCRIPTION analytics_sub;
TRUNCATE shop.orders, shop.products;                        -- the copy has a gap: start again
CREATE SUBSCRIPTION analytics_sub
    CONNECTION 'host=pgproxy.shopnest.internal port=5000 dbname=shopnest_dev user=shopnest_cdc password=cdc_pw connect_timeout=10'
    PUBLICATION shopnest_analytics
    WITH (failover = true);
```

```
NOTICE:  created replication slot "analytics_sub" on publisher
CREATE SUBSCRIPTION
```

Two changes from Lesson 14.4: the **write port** instead of a server address, so the subscription follows the primary; and **`failover = true`**, so the slot does too. `connect_timeout=10` stops the apply worker from hanging on a dead address, as in section 5.3.

A **subscription that already exists** with a slot that's still there can be switched without a re-copy: `ALTER SUBSCRIPTION analytics_sub DISABLE; ALTER SUBSCRIPTION analytics_sub SET (failover = true); ALTER SUBSCRIPTION analytics_sub ENABLE;`. That's the path for production (section 12.4).

For `search_cdc`, the same applies to an existing slot. A **replication connection** can change it, as `shopnest_cdc`, through the write port:

```bash
cpsql "host=pgproxy.shopnest.internal port=5000 dbname=shopnest_dev user=shopnest_cdc password=cdc_pw replication=database" \
      -c "ALTER_REPLICATION_SLOT search_cdc (FAILOVER true)"
```

```
ALTER_REPLICATION_SLOT
```

(`ALTER_REPLICATION_SLOT` is a replication-protocol command, not SQL: it works only with `replication=database`.) In the lab, the old `search_cdc` was lost with `db1`, so create it again with the flag, on the primary:

```sql
SELECT slot_name FROM pg_create_logical_replication_slot('search_cdc', 'pgoutput', failover => true);
```

In 14.4's indexer, add `failover => true` to the `pg_create_logical_replication_slot` call in the setup step.

### 7.3 "Sync-ready": a copy isn't a slot yet

A minute later, on the standbys (the query is in section 7.4; save it in `lab145/` as `failover_slots_check.sql`):

```bash
for n in db2 db3; do echo "== $n"; docker exec -i lab145-$n psql -U postgres < failover_slots_check.sql; done
```

```
== db2
   slot_name   | ready | temporary | invalidation_reason | confirmed_flush_lsn
---------------+-------+-----------+---------------------+---------------------
 analytics_sub | t     | f         |                     | 0/46612E8
 search_cdc    | f     | t         |                     |
(2 rows)

== db3
   slot_name   | ready | temporary | invalidation_reason | confirmed_flush_lsn
---------------+-------+-----------+---------------------+---------------------
 analytics_sub | t     | f         |                     | 0/46612E8
 search_cdc    | f     | t         |                     |
(2 rows)
```

`analytics_sub` is ready. `search_cdc` has a copy on each standby, but it's **temporary**, and a temporary synced slot is **dropped at promotion**. The standby logs say why:

```
LOG:  could not synchronize replication slot "analytics_sub"
DETAIL:  Synchronization could lead to data loss, because the remote slot needs WAL at LSN 0/45E3788 and catalog xmin 1429, but the standby has LSN 0/45E5448 and catalog xmin 1433.
```

A standby can only take over a slot once the slot on the primary has moved **past** the point where the standby's copy was created. Until then the copy might need WAL or catalog rows the standby has already removed. So a copy becomes ready only after the **consumer reads and confirms something new**. `analytics_sub` reads continuously. `search_cdc` had nothing to read since it was created. One product change, read by the consumer (here by SQL, standing in for 14.4's indexer), and 30 s later the same check (with `psql -At` for short output):

```bash
docker exec lab145-db1 psql -U postgres -d shopnest_dev -c "SET ROLE shopnest_app; UPDATE shop.products SET price = price WHERE id = 3"
docker exec lab145-db1 psql -U postgres -d shopnest_dev -Atc "
  SELECT count(*) FROM pg_logical_slot_get_binary_changes('search_cdc', NULL, NULL,
         'proto_version', '4', 'publication_names', 'shopnest_search')"
```

```
== db2
analytics_sub|t|f||0/46613F0
search_cdc|t|f||0/46613B8
== db3
analytics_sub|t|f||0/46613F0
search_cdc|t|f||0/46613B8
```

Both slots are ready on both standbys. Two consequences for production:

- **A new failover slot isn't protected until its consumer has confirmed a change.** A slot created on a quiet Sunday is still unprotected on Monday morning.
- **A consumer that is stuck stops protecting its own slot.** Every time a standby is rebuilt or rejoins (section 6), its copies start again as temporary, and only the consumer's progress makes them ready. This happened in the lab: a later experiment left `analytics_sub` stuck on an apply error (section 8.1), and nobody noticed. `db2` rejoined after a crash, its copy of `analytics_sub` stayed temporary, and when `db2` was promoted in section 9.1, the slot was gone:

```
ERROR:  could not start WAL streaming: ERROR:  replication slot "analytics_sub" does not exist
```

### 7.4 `ops/failover_slots_check.sql`

The check above, as a file for monitoring:

```sql
-- ops/failover_slots_check.sql
-- Run on each STANDBY: is every failover slot ready to take over? (Lesson 14.5)
-- Alert when any row has ready = false for more than a few minutes.
SELECT slot_name,
       synced AND NOT temporary AND invalidation_reason IS NULL AS ready,
       temporary, invalidation_reason, confirmed_flush_lsn
FROM   pg_replication_slots
WHERE  slot_type = 'logical' AND failover
ORDER  BY slot_name;
```

Alert on it, and on a primary-side slot that is inactive or lagging (Lesson 14.4, section 10).

---

## 8. What a failover can lose

### 8.1 An order that was confirmed, then lost

Replication so far is **asynchronous** (Lesson 14.3): `COMMIT` returns once the WAL is on the primary's disk. To see what that means in a failover, cut both replicas off from the network, take an order, then crash the primary. Start with `db1` as the primary:

```bash
docker network disconnect lab145net lab145-db2
docker network disconnect lab145net lab145-db3
cpsql "host=pgproxy.shopnest.internal port=5000 dbname=shopnest_dev user=shopnest_web password=web_pw" -qAtc "
  INSERT INTO shop.orders (customer_id, total) VALUES (99, 2500.00)
  RETURNING 'order ' || id || ' committed on ' || host(inet_server_addr())"
docker kill lab145-db1
docker network connect --ip 10.14.5.6 lab145net lab145-db2
docker network connect --ip 10.14.5.7 lab145net lab145-db3
```

```
order 1703 committed on 10.14.5.5
```

The customer saw "Order 1703 confirmed: $2,500". 40 seconds later `db2` is the primary, and:

```bash
cpsql "host=pgproxy.shopnest.internal port=5000 dbname=shopnest_dev user=shopnest_web password=web_pw" \
      -Atc "SELECT count(*) FROM shop.orders WHERE id = 1703"
cpsql "host=pgproxy.shopnest.internal port=5000 dbname=shopnest_dev user=shopnest_web password=web_pw" -qAtc "
  INSERT INTO shop.orders (customer_id, total) VALUES (8, 12.00)
  RETURNING 'order ' || id || ' committed on ' || host(inet_server_addr())"
```

```
0
order 1703 committed on 10.14.5.6
```

The $2,500 order is gone, and **the next customer got order number 1703**. The payment provider, the confirmation email and the customer all say 1703 means $2,500. The database says it means $12 for someone else.

Why `db2` was allowed to win: Patroni checks a replica's lag against the **last position the old leader reported to etcd**, and the leader reports it once per HA loop. Order 1703 was written after that report, so `db2` looked fully caught up.

When `db1` comes back, `pg_rewind` makes it a replica:

```
pg_rewind: servers diverged at WAL location 0/45B9138 on timeline 5
```

Everything `db1` wrote after that point, including the original order 1703, is thrown away.

It's worse on the analytics server. `db1` had **sent** order 1703 to `analytics_sub` before it died: logical decoding sends a transaction as soon as it's committed on the primary, whether or not any standby has it. When the new 1703 arrived, the subscription stopped:

```
ERROR:  conflict detected on relation "shop.orders": conflict=insert_exists
DETAIL:  Key already exists in unique index "orders_pkey", modified in transaction 1275.
	Key (id)=(1703); existing local row (1703, 01a2851b-…, 99, pending, 2500.00, 2026-12-17 17:45:07…); remote row (1703, 01a2851c-…, 8, pending, 12.00, 2026-12-17 17:46:00…).
```

Analytics has an order that no longer exists in ShopNest, and stops receiving anything until someone fixes it by hand. (This stuck subscription is the one that later lost its slot, section 7.3.) Rebuild `analytics_sub` as in section 7.2 before you continue.

Two fixes, one for each problem: commits that wait for a replica (8.2), and a logical walsender that waits for the standbys (8.5).

### 8.2 Quorum commit

Lesson 14.3 rejected synchronous replication with **one** replica: when it's down, commits hang. With **two**, wait for **either**: `ANY 1 (db2, db3)`. Patroni manages that setting for you in **quorum mode**. `db2` is the primary now:

```bash
pctl edit-config -s synchronous_mode=quorum -s manage_synchronized_standby_slots=on --force
pctl list
```

```
+ Cluster: shopnest (7720327847821086753) --------+----+-------------+-----+------------+-----+
| Member | Host      | Role           | State     | TL | Receive LSN | Lag | Replay LSN | Lag |
+--------+-----------+----------------+-----------+----+-------------+-----+------------+-----+
| db1    | 10.14.5.5 | Quorum Standby | streaming |  6 |   0/45E5550 |   0 |  0/45E5550 |   0 |
| db2    | 10.14.5.6 | Leader         | running   |  6 |             |     |            |     |
| db3    | 10.14.5.7 | Quorum Standby | streaming |  6 |   0/45E5550 |   0 |  0/45E5550 |   0 |
+--------+-----------+----------------+-----------+----+-------------+-----+------------+-----+
```

What Patroni set on the primary:

```sql
SELECT name, setting FROM pg_settings WHERE name IN ('synchronous_standby_names', 'synchronized_standby_slots');
SELECT application_name, sync_state FROM pg_stat_replication ORDER BY 1;
```

```
            name            |     setting
----------------------------+-----------------
 synchronized_standby_slots | db1,db3
 synchronous_standby_names  | ANY 1 (db1,db3)

 application_name | sync_state
------------------+------------
 analytics_sub    | async
 db1              | quorum
 db3              | quorum
```

`ANY 1 (db1,db3)`: every `COMMIT` waits until **one** of the two replicas has the WAL on disk. Patroni also records the quorum in etcd, and uses it in a failover: a replica may only promote itself if, together with the votes it collects, it can be sure it has every acknowledged commit.

`synchronized_standby_slots` is section 8.5.

The cost is one network round trip on every commit, to the nearer of the two replicas. In one data center that's well under a millisecond; across availability zones, a millisecond or two. Measure it on yours with Lesson 10.5's `pg_stat_statements` before and after.

### 8.3 One replica down: commits don't wait

With `db3` cut off, and the writer from section 5 running:

```bash
docker network disconnect lab145net lab145-db3
cpsql "host=pgproxy.shopnest.internal port=5000 dbname=shopnest_dev user=shopnest_web password=web_pw" \
      -qAt -c '\timing on' -c "INSERT INTO shop.orders (customer_id, total) VALUES (7, 19.99) RETURNING 'order ' || id"
```

```
order 1289
Time: 11.867 ms
```

`db1` alone answered the quorum. The writer didn't print a single error. About 30 s later, when `db3`'s member key had expired, Patroni dropped it from the list:

```
17:40:21,350 INFO: Assigning synchronous_standby_names to ANY 1 (db1)
LOG:  parameter "synchronized_standby_slots" changed to "db1"
```

When `db3` came back, Patroni put it back. Compare that with plain `synchronous_mode: on`, which names **one** synchronous standby: in the same test with that standby cut off, a commit waited **37 seconds**, until Patroni gave up on it and named the other replica.

If **both** replicas are gone, Patroni turns synchronous replication off so the primary keeps taking orders, unprotected. `synchronous_mode_strict: true` makes commits wait instead (Lesson 14.3's "commits hang forever"). ShopNest keeps the default: with three servers, losing both replicas at once is rare, and an alert fires (section 12.5).

### 8.4 The same crash, with quorum commit

`db2` is the primary. Cut off both replicas again, start an order, and kill the primary while the order waits:

```bash
docker network disconnect lab145net lab145-db1
docker network disconnect lab145net lab145-db3
( cpsql "host=pgproxy.shopnest.internal port=5000 dbname=shopnest_dev user=shopnest_web password=web_pw" -qAtc "
    INSERT INTO shop.orders (customer_id, total) VALUES (99, 3100.00) RETURNING 'order ' || id || ' committed'"
  echo "psql exit code: $?" ) &
sleep 4
docker exec lab145-db2 psql -U postgres -Atc "SELECT wait_event, left(query, 45) FROM pg_stat_activity WHERE wait_event = 'SyncRep'"
docker kill lab145-db2
docker network connect --ip 10.14.5.5 lab145net lab145-db1
docker network connect --ip 10.14.5.7 lab145net lab145-db3
wait
```

```
SyncRep|INSERT INTO shop.orders (customer_id, total)
server closed the connection unexpectedly
	This probably means the server terminated abnormally
	before or while processing the request.
connection to server was lost
psql exit code: 2
```

The commit **waited** (`SyncRep`), and the client got an **error**, not a confirmation. The API shows "something went wrong, please try again" instead of a confirmation it can't keep, and section 10's retry handles it. Then:

```
db3: 17:47:20,147 INFO: Got quorum vote from db1
db3: 17:47:20,314 INFO: promoted self to leader by acquiring session lock
```

`db3` promoted only after `db1` confirmed that together they had everything the quorum had acknowledged.

The order was written to `db2`'s disk before it died, and `pg_rewind` will discard it, as in 8.1. The difference is that this time **nobody was told it existed**. That is what "RPO zero for acknowledged orders" means.

### 8.5 Consumers can't run ahead of the standbys

Section 8.1's analytics problem: the walsender sent order 1703 to the subscriber before any standby had it. `synchronized_standby_slots` (set by Patroni with `manage_synchronized_standby_slots`, to the quorum standbys' slots) makes a walsender for a **failover slot** wait until those standbys have confirmed the WAL.

Same test, `db1` as the primary, the analytics server at order 1857:

```bash
docker network disconnect lab145net lab145-db2
docker network disconnect lab145net lab145-db3
( cpsql "host=pgproxy.shopnest.internal port=5000 dbname=shopnest_dev user=shopnest_web password=web_pw" -qAtc "
    INSERT INTO shop.orders (customer_id, total) VALUES (99, 4200.00) RETURNING 'order ' || id || ' committed'" ) &
sleep 5
docker exec lab145-analytics psql -U postgres -d shopnest_analytics -Atc "SELECT max(id) FROM shop.orders"
docker exec lab145-db1 psql -U postgres -Atc "
  SELECT application_name, wait_event FROM pg_stat_activity
  WHERE  wait_event IN ('SyncRep', 'WaitForStandbyConfirmation')"
```

```
1857
psql|SyncRep
analytics_sub|WaitForStandbyConfirmation
```

The order waits for the quorum, and `analytics_sub`'s walsender waits for the standbys. After the failover (`db3` won), with one new order:

```
primary max: 1868  analytics max: 1868
```

No phantom order, no conflict.

> `manage_synchronized_standby_slots` works only with `synchronous_mode` on (Patroni computes the list from the synchronous standbys). With asynchronous replication, `synchronized_standby_slots` stays empty, which is how 8.1 happened even though the slots themselves were failover slots.

### 8.6 03:07 again, with everything on

Quorum commit, failover slots, `db2` as the primary, the writer running, and one product change that the search indexer hasn't read yet:

```bash
docker exec lab145-db2 psql -U postgres -d shopnest_dev -c "SET ROLE shopnest_app; UPDATE shop.products SET price = 99.00 WHERE id = 2"
docker kill lab145-db2
```

```
      1 17:42:26.3 order 1573 on 10.14.5.6
     47 17:42:28.8 psql: error: connection to server at "pgproxy.shopnest.internal" (10.14.5.10), port 5000 failed
      1 17:42:57.8 order 1604 on 10.14.5.7
```

31.5 seconds, as in section 5. Then, on the new primary `db3`:

```sql
SELECT slot_name, failover, synced, active FROM pg_replication_slots WHERE slot_type = 'logical' ORDER BY 1;
SELECT count(*) AS messages FROM pg_logical_slot_get_binary_changes('search_cdc', NULL, NULL,
       'proto_version', '4', 'publication_names', 'shopnest_search');
```

```
   slot_name   | failover | synced | active
---------------+----------+--------+--------
 analytics_sub | t        | t      | t
 search_cdc    | t        | t      | f

 messages
----------
        4
```

`analytics_sub` is **active**: the subscription reconnected through HAProxy by itself. `search_cdc` handed out the price change that was waiting (begin, relation, update, commit). And every order the writer was told about, since it started in section 5:

```bash
docker logs lab145-writer | grep -oE "order [0-9]+" | awk '{print $2}' > acked.txt
docker exec -i lab145-db3 psql -U postgres -d shopnest_dev -Atc "
  CREATE TEMP TABLE acked (id bigint); COPY acked FROM STDIN;
  SELECT count(*) AS acknowledged, count(o.id) AS still_there FROM acked a LEFT JOIN shop.orders o USING (id)" < acked.txt
```

```
608|608
```

```
primary:   1658
analytics: 1658
```

The API was down for 31.5 s, every confirmed order survived, and both consumers carried on.

---

## 9. Split brain and fencing

### 9.1 A primary on the wrong side of a split

The 04:40 problem from section 1 in its worst form: the primary isn't dead, it's **cut off** from etcd and the other servers, while some clients may still reach it. `db3` is the primary:

```bash
docker network disconnect lab145net lab145-db3
sleep 30
docker logs lab145-db3 2>&1 | grep -E "demot|Error communicating"
```

```
17:48:21,368 ERROR: Error communicating with DCS
17:48:21,369 INFO: demoting self because DCS is not accessible and I was a leader
LOG:  received fast shutdown request
```

| Time | What |
|---|---|
| 17:48:10 | `db3` cut off |
| 17:48:21.4 | `db3` couldn't renew the leader key within `retry_timeout`: it **demotes itself** and kills all client connections |
| 17:48:35.4 | The key expires; `db2` promotes itself |

For 14 seconds there's no primary, and at no moment are there two. That gap is the safety margin from `loop_wait + 2 × retry_timeout ≤ ttl`. `db3` shut down at once (clients got `the database system is shutting down`) and 27 s later started again as a read-only standby (`entering standby mode`). A client that can still reach it gets an error, never a successful write that would later be thrown away.

### 9.2 When Patroni can't fence: the watchdog

Self-demotion needs Patroni to be running. If the whole VM freezes (a hypervisor pause, a stuck disk, swapping), Patroni can't demote anything. When the VM wakes up a minute later, PostgreSQL is still a primary, and so is the replica promoted in the meantime.

A **watchdog** closes that gap. The leader's Patroni opens `/dev/watchdog` and must write to it on every HA loop. If it misses the deadline, the kernel (or the hardware) **resets the machine**. Patroni sets the deadline to expire before the leader key does, so the old primary is dead before any replica can be promoted:

```yaml
# patroni.yml, on every node (Linux: load the softdog module if there's no hardware watchdog)
watchdog:
  mode: required        # don't become leader without a working watchdog
  device: /dev/watchdog
  safety_margin: 5      # reset the machine at least 5 s before the leader key could expire
```

A container shouldn't be able to reboot its host, so the lab doesn't use one. On real database servers, use `mode: required`. Cloud VMs with a virtual watchdog device and bare metal both have one; Linux's `softdog` module is the fallback.

### 9.3 When etcd fails

Patroni's safety depends on etcd. Stop two of the three etcd members, so etcd has no majority. `db2` is the primary:

```bash
docker stop -t 1 lab145-etcd2 lab145-etcd3
sleep 40
cpsql "host=pgproxy.shopnest.internal port=5000 dbname=shopnest_dev user=shopnest_web password=web_pw connect_timeout=3" \
      -qAtc "INSERT INTO shop.orders (customer_id, total) VALUES (7, 19.99) RETURNING id"
for n in db1 db2 db3; do echo "$n in recovery: $(docker exec lab145-$n psql -U postgres -Atc 'SELECT pg_is_in_recovery()')"; done
```

```
psql: error: connection to server at "pgproxy.shopnest.internal" (10.14.5.10), port 5000 failed: server closed the connection unexpectedly
db1 in recovery: t
db2 in recovery: t
db3 in recovery: t
```

```
17:49:19,756 INFO: demoting self because DCS is not accessible and I was a leader
```

**Every PostgreSQL server is healthy, and ShopNest can't take a single order.** From `db2`'s point of view, losing etcd looks exactly like being cut off in 9.1, so it demotes itself.

`failsafe_mode` fixes it. When etcd is unreachable, the primary asks **every other member** directly, over the REST API. If they all answer, nobody else can have been promoted (they'd need etcd for that too), and it's safe to stay primary:

```bash
docker start lab145-etcd2 lab145-etcd3
pctl edit-config -s failsafe_mode=on --force
docker stop -t 1 lab145-etcd2 lab145-etcd3
sleep 42
cpsql "host=pgproxy.shopnest.internal port=5000 dbname=shopnest_dev user=shopnest_web password=web_pw connect_timeout=3" \
      -qAtc "INSERT INTO shop.orders (customer_id, total) VALUES (7, 19.99) RETURNING 'order ' || id || ' on ' || host(inet_server_addr())"
```

```
order 1736 on 10.14.5.6
```

```
17:51:17,854 INFO: Got response from db3 http://10.14.5.7:8008/failsafe: Accepted
17:51:17,854 INFO: Got response from db1 http://10.14.5.5:8008/failsafe: Accepted
17:51:17,854 INFO: continue to run as a leader because failsafe mode is enabled and all members are accessible
```

If even one member doesn't answer, the primary demotes itself as before: it can't rule out that the missing member was promoted. `failsafe_mode` keeps writes going through an etcd outage; it doesn't stop a failover from working when etcd is healthy. ShopNest turns it on.

```bash
docker start lab145-etcd2 lab145-etcd3
```

---

## 10. The application side

### 10.1 HAProxy hides the client's address

```bash
docker run --rm --network lab145net --ip 10.14.5.21 postgres:18 psql \
  "host=pgproxy.shopnest.internal port=5000 dbname=shopnest_dev user=shopnest_web password=web_pw" \
  -Atc "SELECT 'client address seen by the server: ' || host(inet_client_addr())"
```

```
client address seen by the server: 10.14.5.10
```

Every connection now comes **from HAProxy**. Lesson 13.3's `pg_hba.conf` allows each role only from its own hosts (`shopnest_web` from the API servers, and so on). Behind one central HAProxy, those lines either reject everyone or must allow HAProxy's address for every role, which allows everyone.

The usual fix, and ShopNest's: run **HAProxy on each client machine**, listening on `127.0.0.1`. The API connects to its own local HAProxy, which connects to the database from the API server's address, so `pg_hba.conf` sees the real host. It also removes the proxy as a single point of failure: if an API server's HAProxy dies, only that API server is affected.

Other ways to find the primary:

| Option | How | Notes |
|---|---|---|
| HAProxy per client host | `127.0.0.1:5000` → `/primary` check | ShopNest's choice; works with any driver |
| libpq **multi-host** | `host=db1,db2,db3 target_session_attrs=read-write` | No proxy. psql, subscriptions, JDBC. **Not node-postgres** (Lesson 14.3) |
| A floating IP | `vip-manager` moves an IP to the node with the leader key | One address, no proxy; needs a network that lets an IP move between hosts |
| PgBouncer | In front of the primary (Lesson 15.2) | Connection pooling; still needs one of the above to find the primary |

The multi-host form, against the lab:

```bash
H="host=10.14.5.5,10.14.5.6,10.14.5.7 dbname=shopnest_dev user=report_user password=report_pw connect_timeout=2"
cpsql "$H target_session_attrs=read-write" -Atc "SELECT host(inet_server_addr())"
cpsql "$H target_session_attrs=prefer-standby load_balance_hosts=random" -Atc "SELECT host(inet_server_addr())"
```

```
10.14.5.6
10.14.5.7
```

The analytics server can use it in its subscription, with no HAProxy on that host at all:

```sql
ALTER SUBSCRIPTION analytics_sub CONNECTION
  'host=10.14.5.5,10.14.5.6,10.14.5.7 target_session_attrs=read-write connect_timeout=10 dbname=shopnest_dev user=shopnest_cdc password=cdc_pw';
```

It connected to `db2` (`db1` was a replica and was skipped), showed up in `pg_stat_replication` with its own address `10.14.5.40`, and after a switchover to `db3` reconnected to `db3` by itself.

### 10.2 Errors the API sees during a failover

| Moment | Error | SQLSTATE / code |
|---|---|---|
| Primary killed, connection open | `Connection terminated unexpectedly` | (none; node-postgres error) |
| Connecting while nothing answers `/primary` | `Connection terminated due to connection timeout` | (none) |
| Primary shutting down (switchover, demote) | `terminating connection due to administrator command` | `57P01` |
| Primary starting up or shutting down | `the database system is starting up` / `shutting down` | `57P03` |
| A new connection reached a node just demoted, before HAProxy noticed | `cannot execute INSERT in a read-only transaction` | `25006` |
| `COMMIT` sent, connection dropped before the reply | `Connection terminated unexpectedly` | **unknown outcome** |

The `25006` case is real: in one switchover run, the writer got it once, about 4 s after the switchover started. The old primary had already restarted as a replica, and HAProxy's next check hadn't run yet.

The last row is the hard one. If the connection dies after `COMMIT` was sent, the order **may or may not exist**. Retrying blindly can create it twice.

### 10.3 `db.js`: retry, and make retries safe

The fix for the unknown outcome is **idempotency**: give every order its identity **before** the first attempt, so a retry can't create a second one. ShopNest already has that identity: `orders.public_id` (Lessons 3.1 and 3.2), `UNIQUE`. The API generates it, instead of letting the database default do it.

Additions to Lesson 14.3's `db.js`:

```js
// db.js (API server), Lesson 14.5 additions: survive a failover
import pg from 'pg';

export const pool = new pg.Pool({
  connectionString: process.env.DATABASE_URL,   // the local HAProxy's write port, never a node's own address
  password: process.env.PGPASSWORD,
  connectionTimeoutMillis: 2000,                // a dead node must fail fast, not hang
  keepAlive: true,
});

// A failover also kills IDLE pooled connections. Without a listener, that 'error' event crashes Node.
pool.on('error', (err) => console.warn(`pool: idle connection lost (${err.code ?? err.message})`));

// "This server is gone, or is no longer the primary": safe to try again on a new connection.
const RETRY_SQLSTATES = new Set([
  '57P01',  // admin_shutdown: terminating connection due to administrator command
  '57P02',  // crash_shutdown
  '57P03',  // cannot_connect_now: the database system is starting up / shutting down
  '25006',  // read_only_sql_transaction: we reached a node that was just demoted
  '40001',  // serialization_failure (Lesson 11.2): retrying is correct anyway
]);
function isRetryable(err) {
  return RETRY_SQLSTATES.has(err.code)
      || err.code?.startsWith('08')                                  // connection_exception class
      || ['ECONNREFUSED', 'ECONNRESET', 'ETIMEDOUT', 'EPIPE'].includes(err.code)
      || /Connection terminated|connection timeout/i.test(err.message);
}

// Run fn(client) in a transaction, retrying through a failover for up to maxWaitMs.
// fn MUST be idempotent: if the connection dies during COMMIT, nobody knows whether it committed.
export async function withRetry(fn, { maxWaitMs = 40_000 } = {}) {
  const start = Date.now();
  for (let attempt = 1, delay = 250; ; attempt++, delay = Math.min(delay * 2, 2000)) {
    let client;
    try {
      client = await pool.connect();
      await client.query('BEGIN');
      const result = await fn(client);
      await client.query('COMMIT');
      client.release();
      return result;
    } catch (err) {
      client?.release(true);                       // true: destroy it, never reuse a broken connection
      if (!isRetryable(err) || Date.now() - start > maxWaitMs) throw err;
      console.warn(`attempt ${attempt}: ${err.code ?? err.message}; retrying in ${delay} ms`);
      await new Promise((r) => setTimeout(r, delay));
    }
  }
}
```

The checkout, idempotent:

```js
// checkout_test.mjs: one order every 300 ms for 70 s, through withRetry (Lesson 14.5)
import { randomUUID } from 'node:crypto';
import { pool, withRetry } from './db.js';

// The API creates public_id BEFORE the first attempt, so every retry inserts the SAME order.
async function placeOrder(publicId, customerId, total) {
  return withRetry(async (client) => {
    await client.query(
      `INSERT INTO shop.orders (public_id, customer_id, total) VALUES ($1, $2, $3)
       ON CONFLICT (public_id) DO NOTHING`,            // an earlier attempt did commit: don't add it twice
      [publicId, customerId, total]);
    const { rows } = await client.query('SELECT id FROM shop.orders WHERE public_id = $1', [publicId]);
    return rows[0].id;
  });
}

const ids = [];
let failed = 0;
const end = Date.now() + 70_000;
while (Date.now() < end) {
  const publicId = randomUUID();
  ids.push(publicId);
  const t0 = Date.now();
  try {
    const id = await placeOrder(publicId, 7, 19.99);
    if (Date.now() - t0 > 1000) console.log(`order ${id} placed after ${Date.now() - t0} ms`);
  } catch (err) {
    failed++; console.log(`order FAILED: ${err.message}`);
  }
  await new Promise((r) => setTimeout(r, 300));
}
const { rows: [r] } = await pool.query(
  'SELECT count(*)::int AS stored FROM shop.orders WHERE public_id = ANY($1::uuid[])', [ids]);
console.log(`attempted ${ids.length}, failed ${failed}, stored ${r.stored}`);
await pool.end();
```

Save both files in `lab145/app/`, install `pg` once, then run the test and kill the primary (`db3`) 8 seconds in:

```bash
docker run --rm -v "$PWD/app:/app:Z" -w /app node:20-alpine \
  sh -c 'npm init -y >/dev/null && npm pkg set type=module && npm install pg@8'       # once
(sleep 8; docker kill lab145-db3) &
docker run --rm --network lab145net -v "$PWD/app:/app:ro,Z" -w /app \
  -e DATABASE_URL=postgresql://shopnest_web@pgproxy.shopnest.internal:5000/shopnest_dev -e PGPASSWORD=web_pw \
  node:20-alpine node checkout_test.mjs
```

```
pool: idle connection lost (Connection terminated unexpectedly)
attempt 1: Connection terminated due to connection timeout; retrying in 250 ms
attempt 2: Connection terminated due to connection timeout; retrying in 500 ms
attempt 3: Connection terminated due to connection timeout; retrying in 1000 ms
attempt 4: Connection terminated unexpectedly; retrying in 2000 ms
…
attempt 13: Connection terminated unexpectedly; retrying in 2000 ms
order 1901 placed after 27809 ms
attempted 134, failed 0, stored 134
```

134 orders, none failed, none missing, none twice. One customer waited 28 seconds.

In the real API, `maxWaitMs` must be shorter than the HTTP request's own timeout. When it runs out, return `503` with `Retry-After`, and have the **client** resend the same `public_id` (as an `Idempotency-Key` header): the customer's second click then completes the first order instead of creating another.

### 10.4 Reads

`readQuery` and `readAfter` from Lesson 14.3 keep working, pointed at HAProxy's read port instead of `db2`:

```
DATABASE_URL=postgresql://shopnest_web@db.shopnest.internal:5000/shopnest_dev          # local HAProxy: primary
DATABASE_REPLICA_URL=postgresql://shopnest_web@db.shopnest.internal:5001/shopnest_dev  # local HAProxy: replicas
```

Port 5001 spreads connections over the healthy replicas. When none is left, it has no servers; `readQuery` already falls back to the primary when the replica check fails. With quorum commit, a read from a `/quorum` replica sees every commit that the quorum acknowledged **once replayed**; replay still lags, so `readAfter(lsn)` is still the way to read your own write.

---

## 11. Day-2 operations

### 11.1 Switchover

For planned work on the primary (OS patching, a restart for a setting like `wal_level`, moving to a new machine):

```bash
pctl switchover --leader db2 --candidate db1 --force
```

```
2026-12-17 17:52:04.01549 Successfully switched over to "db1"
```

```
      1 17:51:51.9 order 1745 on 10.14.5.6
     20 17:51:54.4 psql: error: connection to server at "pgproxy.shopnest.internal" (10.14.5.10), port 5000 failed
      1 17:52:05.8 order 1769 on 10.14.5.5
```

About 14 seconds without writes. The logs show where they went:

```
db2: 17:51:52,129 INFO: switchover: demoting myself
db2: 17:51:52,433 LOG:  database system is shut down
db2: 17:51:53,513 INFO: Leader key released
db1: 17:52:03,706 INFO: promoted self to leader by acquiring session lock
```

`db2` was done in 1.5 seconds. `db1` then waited 10 seconds for its next HA loop (`loop_wait`) before taking the key. In another run, the same switchover took 6 seconds, because the candidate's loop happened to run right after the key was released. Expect anything from about 5 to 15 seconds, and do switchovers at quiet times.

A switchover never loses data: the old primary shuts down cleanly, and the candidate takes over only once it has received everything. `pctl switchover --scheduled "2026-12-20T04:00"` schedules one.

### 11.2 `failover`: the manual override

`pctl failover --candidate db3` promotes a replica **without** the old primary's cooperation. Use it only when automatic failover can't decide by itself, for example with every replica further behind than `maximum_lag_on_failover`. It can lose data, and Patroni asks for confirmation.

### 11.3 Changing settings, and rolling restarts

Settings are changed **once, in etcd**, and Patroni applies them on every node:

```bash
pctl edit-config -p max_connections=200 --force
pctl list
```

```
+ Cluster: shopnest (7720327847821086753) --------+----+-------------+-----+------------+-----+-----------------+---------------------------+
| Member | Host      | Role           | State     | TL | Receive LSN | Lag | Replay LSN | Lag | Pending restart | Pending restart reason    |
+--------+-----------+----------------+-----------+----+-------------+-----+------------+-----+-----------------+---------------------------+
| db1    | 10.14.5.5 | Quorum Standby | streaming | 14 |   0/469CC70 |   0 |  0/469CC70 |   0 | *               | max_connections: 100->200 |
| db2    | 10.14.5.6 | Leader         | running   | 14 |             |     |            |     | *               | max_connections: 100->200 |
| db3    | 10.14.5.7 | Quorum Standby | streaming | 14 |   0/469CC70 |   0 |  0/469CC70 |   0 | *               | max_connections: 100->200 |
+--------+-----------+----------------+-----------+----+-------------+-----+------------+-----+-----------------+---------------------------+
```

Settings that need a reload are applied at once. `max_connections` needs a restart, so it's **pending**. Restart the replicas first, then move the primary away and restart it last:

```bash
pctl restart shopnest db1 db3 --pending --force     # the replicas
pctl switchover --leader db2 --candidate db1 --force  # db1 already has the new setting
pctl list
```

```
Success: restart on member db1
Success: restart on member db3
2026-12-17 18:01:01.18464 Successfully switched over to "db1"
+ Cluster: shopnest (7720327847821086753) --------+----+-------------+-----+------------+-----+
| Member | Host      | Role           | State     | TL | Receive LSN | Lag | Replay LSN | Lag |
+--------+-----------+----------------+-----------+----+-------------+-----+------------+-----+
| db1    | 10.14.5.5 | Leader         | running   | 15 |             |     |            |     |
| db2    | 10.14.5.6 | Quorum Standby | streaming | 15 |   0/469F020 |   0 |  0/469F020 |   0 |
| db3    | 10.14.5.7 | Quorum Standby | streaming | 15 |   0/469F020 |   0 |  0/469F020 |   0 |
+--------+-----------+----------------+-----------+----+-------------+-----+------------+-----+
```

The switchover restarted `db2` as a replica, with the new setting, so nothing is pending anywhere. Writes stopped once, for the switchover. That's how Lesson 14.4's `wal_level = logical` restart and Lesson 15.1's tuning should be done.

Two settings are special: for `max_connections`, `max_wal_senders`, `max_prepared_transactions`, `max_locks_per_transaction` and `max_worker_processes`, a replica must have **at least** the primary's value. When you **raise** them, Patroni's order (replicas first) is right. When you **lower** them, change the primary first.

### 11.4 Maintenance mode

`pctl pause` stops Patroni from doing anything automatically: no failover, no restarts. Use it when you must work on PostgreSQL by hand.

```bash
pctl pause --wait
docker exec lab145-db1 pg_ctl stop -m fast -D /var/lib/postgresql/data    # the primary!
sleep 40; pctl list
```

```
+ Cluster: shopnest (7720327847821086753) ------+----+-------------+-----+------------+-----+
| Member | Host      | Role           | State   | TL | Receive LSN | Lag | Replay LSN | Lag |
+--------+-----------+----------------+---------+----+-------------+-----+------------+-----+
| db1    | 10.14.5.5 | Replica        | stopped |    |     unknown |     |    unknown |     |
| db2    | 10.14.5.6 | Quorum Standby | running | 15 |   0/469F100 |   0 |  0/469F100 |   0 |
| db3    | 10.14.5.7 | Quorum Standby | running | 15 |   0/469F100 |   0 |  0/469F100 |   0 |
+--------+-----------+----------------+---------+----+-------------+-----+------------+-----+
 Maintenance mode: on
```

The primary has been down for 40 seconds, and nothing happened: no writes, and no failover. Now resume **without** starting `db1` first:

```bash
pctl resume --wait; sleep 20; pctl list
```

```
| db1    | 10.14.5.5 | Quorum Standby | streaming | 16 |   0/46A1330 |   0 |  0/46A1330 |   0 |
| db2    | 10.14.5.6 | Leader         | running   | 16 |             |     |            |     |
| db3    | 10.14.5.7 | Quorum Standby | streaming | 16 |   0/46A1330 |   0 |  0/46A1330 |   0 |
```

Patroni acted on what it found when it woke up: no running primary, so a failover to `db2`. `db1` came back as a replica. Paused, Patroni does nothing; resumed, it does what it would have done all along. Before `resume`, put every server back the way you found it.

### 11.5 `patronictl` cheat sheet

| Command | Does |
|---|---|
| `list` | Members, roles, lag, timeline, pending restarts |
| `history` | Every promotion |
| `show-config` / `edit-config` | Read / change the shared settings (`-s key=value`, `-p pg_param=value`) |
| `switchover [--candidate X] [--scheduled T]` | Planned, clean change of primary |
| `failover --candidate X` | Forced promotion; can lose data |
| `restart <cluster> [members] [--pending] [--role replica]` | Restart PostgreSQL through Patroni |
| `reload <cluster>` | Re-read the local `patroni.yml` on every node |
| `reinit <cluster> <member>` | Delete a member's data and clone it again (when `pg_rewind` can't fix it) |
| `pause` / `resume` | Maintenance mode |
| `topology` | Who replicates from whom |

---

## 12. Apply it to ShopNest

The production layout, in Lesson 13.3's network plan:

| Address | Host | Runs |
|---|---|---|
| `10.13.3.5` | `db1.shopnest.internal` | PostgreSQL 18, Patroni, etcd |
| `10.13.3.6` | `db2.shopnest.internal` | PostgreSQL 18, Patroni, etcd |
| `10.13.3.7` | `db3.shopnest.internal` | PostgreSQL 18, Patroni, etcd (new; Lesson 14.3, exercise Q2) |
| `10.13.3.16/28` | API servers | HAProxy on `127.0.0.1:5000`/`5001` |
| `10.13.3.36` | Jobs host | HAProxy on `127.0.0.1:5000` |
| `10.13.3.50` | Analytics server + search indexer | Multi-host subscription; HAProxy for the indexer |

Three machines in **three availability zones**. etcd runs next to Patroni on each: a lost machine takes one etcd member with it, and two remain. Separate etcd machines are better when the database servers are heavily loaded (etcd needs a fast disk and stalls under I/O pressure).

### 12.1 `ops/patroni/patroni.yml`

```yaml
# ops/patroni/patroni.yml: ShopNest's Patroni config (Lesson 14.5). Install as /etc/patroni/patroni.yml on db1–db3.
# Per node, in /etc/patroni/patroni.env (mode 0600, loaded by the systemd unit; never in Git, Lesson 13.3):
#   PATRONI_NAME=db1
#   PATRONI_RESTAPI_CONNECT_ADDRESS=10.13.3.5:8008
#   PATRONI_POSTGRESQL_CONNECT_ADDRESS=10.13.3.5:5432
#   PATRONI_SUPERUSER_PASSWORD=…  PATRONI_REPLICATION_PASSWORD=…  PATRONI_REWIND_PASSWORD=…
#   PATRONI_RESTAPI_PASSWORD=…
scope: shopnest
namespace: /service/

restapi:
  listen: 0.0.0.0:8008
  certfile: /etc/shopnest/tls/server.crt       # Lesson 13.3's CA; the REST API over HTTPS
  keyfile: /etc/shopnest/tls/server.key
  authentication:                              # needed for anything that changes state (POST, PATCH…)
    username: patroni

ctl:
  cacert: /etc/shopnest/tls/ca.crt

etcd3:
  hosts: 10.13.3.5:2379,10.13.3.6:2379,10.13.3.7:2379
  protocol: https
  cacert: /etc/shopnest/tls/ca.crt

bootstrap:
  dcs:
    ttl: 30
    loop_wait: 10
    retry_timeout: 10
    maximum_lag_on_failover: 1048576
    synchronous_mode: quorum                   # ANY 1 of the replicas confirms every commit (section 8.2)
    manage_synchronized_standby_slots: true    # logical consumers never get ahead of the quorum (8.5)
    failsafe_mode: true                        # an etcd outage doesn't stop writes (9.3)
    postgresql:
      use_pg_rewind: true
      use_slots: true
      parameters:
        wal_level: logical
        wal_log_hints: on
        hot_standby_feedback: on
        max_wal_senders: 10
        max_replication_slots: 10
        max_slot_wal_keep_size: 20GB
        sync_replication_slots: on
        ssl: on                                # Lesson 13.3's settings now live here, not in ALTER SYSTEM
        ssl_cert_file: /etc/shopnest/tls/server.crt
        ssl_key_file: /etc/shopnest/tls/server.key
        ssl_min_protocol_version: TLSv1.3
        password_encryption: scram-sha-256
        archive_mode: on                       # Lesson 14.2: every node archives once it's primary
        archive_command: pgbackrest --stanza=shopnest archive-push %p
  initdb:                                      # only for a brand-new cluster (12.7 adopts db1's data instead)
    - encoding: UTF8
    - data-checksums

postgresql:
  listen: 0.0.0.0:5432
  use_unix_socket: true
  use_unix_socket_repl: true
  data_dir: /var/lib/postgresql/18/main
  bin_dir: /usr/lib/postgresql/18/bin
  pgpass: /var/lib/postgresql/.pgpass.patroni
  authentication:
    superuser:
      username: postgres
    replication:
      username: shopnest_replicator
      sslmode: verify-full
      sslrootcert: /etc/shopnest/tls/ca.crt
    rewind:
      username: shopnest_rewind
      sslmode: verify-full
      sslrootcert: /etc/shopnest/tls/ca.crt
  parameters:
    hba_file: /etc/shopnest/pg_hba.conf        # ops/pg_hba.conf, the same file on every node (12.2)
  create_replica_methods: [pgbackrest, basebackup]   # clone from the backup repository first (Lesson 14.2)
  pgbackrest:
    command: /usr/bin/pgbackrest --stanza=shopnest --delta restore
    keep_data: true
    no_params: true

watchdog:
  mode: required
  device: /dev/watchdog
  safety_margin: 5

tags:
  nofailover: false
  noloadbalance: false
```

What changed from the lab file:

- **TLS everywhere**: the REST API, etcd, and replication connections (`verify-full`, Lesson 13.3). Each server's certificate must list `db.shopnest.internal` and its own name (`db1.shopnest.internal`, …) in its SAN, since clients reach any of them under the shared name (12.3).
- **`hba_file`** instead of Patroni's `pg_hba` list: 13.3's `ops/pg_hba.conf` stays the one place where access rules live.
- **Quorum, slot management, failsafe and watchdog**, as tested in sections 8–9.
- **`archive_command` in the DCS**: whichever node is primary archives WAL to pgBackRest. Lesson 14.2's stanza must be reachable from all three.
- **New replicas restore from pgBackRest** first (`create_replica_methods`), so cloning a replica doesn't read the whole database from the primary.

### 12.2 `ops/pg_hba.conf`

Patroni needs a few connections that Lesson 13.3's file doesn't have. Add above the catch-all `reject` lines. `10.13.3.4/30` covers `.4`–`.7`, the three database servers (`.4` is unused):

```
# Patroni (Lesson 14.5): replication, slot sync and pg_rewind between the database servers
local     replication    shopnest_replicator                    scram-sha-256
hostssl   replication    shopnest_replicator 10.13.3.4/30       scram-sha-256
hostssl   postgres       shopnest_replicator 10.13.3.4/30       scram-sha-256   # slot sync worker (PG 17+)
hostssl   postgres       shopnest_rewind     10.13.3.4/30       scram-sha-256   # pg_rewind
```

Lesson 14.3's `replication` line for `10.13.3.6/32` is covered by the `/30` line, so remove it. The `local` line is for Patroni's own replication connection through the socket (section 3.2). Lesson 13.3's `local all postgres peer` line already covers Patroni's superuser connection: Patroni runs as the OS user `postgres`.

**The same file on all three servers**, as in Lesson 14.3: any of them can be the primary tomorrow.

### 12.3 `ops/haproxy/haproxy.cfg` on each client host

```
# ops/haproxy/haproxy.cfg: local HAProxy on each API server and the jobs host (Lesson 14.5).
# The app connects to 127.0.0.1; PostgreSQL sees this host's own address, so pg_hba.conf rules still work.
global
    maxconn 2000

defaults
    mode tcp
    timeout connect 4s
    timeout client  30m
    timeout server  30m
    timeout check   2s

listen primary
    bind 127.0.0.1:5000
    option httpchk OPTIONS /primary
    http-check expect status 200
    default-server inter 2s fall 2 rise 2 on-marked-down shutdown-sessions check-ssl verify required ca-file /etc/shopnest/tls/ca.crt
    server db1 10.13.3.5:5432 check port 8008
    server db2 10.13.3.6:5432 check port 8008
    server db3 10.13.3.7:5432 check port 8008

listen replicas
    bind 127.0.0.1:5001
    balance roundrobin
    option httpchk OPTIONS /replica?lag=16MB
    http-check expect status 200
    default-server inter 2s fall 2 rise 2 on-marked-down shutdown-sessions check-ssl verify required ca-file /etc/shopnest/tls/ca.crt
    server db1 10.13.3.5:5432 check port 8008
    server db2 10.13.3.6:5432 check port 8008
    server db3 10.13.3.7:5432 check port 8008
```

`check-ssl` is for the health check to Patroni's HTTPS REST API. The PostgreSQL connection itself passes through HAProxy untouched, TLS included.

On those hosts, `db.shopnest.internal` must resolve to `127.0.0.1` (one line in `/etc/hosts`), so the app connects to its local HAProxy while `sslmode=verify-full` still checks the name `db.shopnest.internal` against the certificate of whichever server answers. The `.env` lines are in section 10.4.

### 12.4 14.4's consumers

On the **analytics server**: no HAProxy, a multi-host connection string, and failover for the existing slot, without a re-copy:

```sql
-- on the analytics server, in shopnest_analytics
ALTER SUBSCRIPTION analytics_sub DISABLE;
ALTER SUBSCRIPTION analytics_sub CONNECTION
  'host=db1.shopnest.internal,db2.shopnest.internal,db3.shopnest.internal target_session_attrs=read-write
   connect_timeout=10 dbname=shopnest_dev user=shopnest_cdc sslmode=verify-full sslrootcert=/etc/shopnest/tls/ca.crt';
ALTER SUBSCRIPTION analytics_sub SET (failover = true);
ALTER SUBSCRIPTION analytics_sub ENABLE;
```

The password comes from the analytics server's `~/.pgpass` for the `postgres` OS user (Lesson 13.3). **The search indexer** uses node-postgres, so it needs HAProxy on its host (12.3, port 5000), and its slot gets the flag once:

```bash
psql "host=db.shopnest.internal port=5000 dbname=shopnest_dev user=shopnest_cdc replication=database" \
     -c "ALTER_REPLICATION_SLOT search_cdc (FAILOVER true)"
```

and in its setup code, `pg_create_logical_replication_slot($1, 'pgoutput', failover => true)` for next time. Then run `ops/failover_slots_check.sql` on both replicas until every row says `ready`.

### 12.5 Monitoring

Add to Lesson 14.3's `ops/replication_health.sql` checks (and Lesson 15.3's dashboard):

| Alert | From | Why |
|---|---|---|
| No leader, or more than one member not `running`/`streaming` | `GET /cluster` on any node | The cluster can't fail over again |
| `synchronous_standby_names` has fewer than 2 names | Primary | One more failure and commits are unprotected (or hang, with strict mode) |
| A failover slot not `ready` for 5 minutes | `ops/failover_slots_check.sql` on each replica | That slot won't survive a failover |
| `Pending restart` on any member | `GET /cluster` | A setting someone thinks is active isn't |
| A new line in `patronictl history` | etcd `history` key | A failover happened: find out why, even if nobody noticed |
| etcd member down; etcd `fsync` latency | etcd's own metrics | etcd problems become database problems (section 9.3) |
| Watchdog not active on the leader | `GET /patroni` (`watchdog_failed`) | Fencing is weaker than you think |

### 12.6 `ops/runbooks/primary_down.md`

```markdown
# Runbook: the primary is down (Lesson 14.5)

Patroni fails over by itself in about 30 s. This runbook is for what comes after, or when it didn't.

1. `patronictl -c /etc/patroni/patroni.yml list` on any database server.
   - A Leader exists → go to 3.
   - No Leader for more than 2 minutes → 2.
2. Why no leader?
   - etcd: `etcdctl endpoint health --cluster`. Fewer than 2 healthy → fix etcd first. Don't touch PostgreSQL.
   - All replicas lagging more than maximum_lag_on_failover → `patronictl failover --candidate <least behind>`;
     record what may be lost (`pg_controldata`, the old primary's last WAL) for the incident report.
3. API working? (orders in the last minute, HAProxy stats). If not: HAProxy health checks, pg_hba.conf.
4. Consumers:
   - `ops/failover_slots_check.sql` was all ready before? Then `analytics_sub` and the indexer resume by themselves.
   - "replication slot … does not exist" → full re-sync (Lesson 14.4, section 6) and a search reindex.
5. The old primary: Patroni rewinds it when it comes back. If `pg_rewind` fails: `patronictl reinit shopnest <member>`.
6. Never `pg_ctl start` or `pg_promote()` by hand on a Patroni node.
7. Write down: time of failure, time of first successful order, `patronictl history`, any lost slot.
```

### 12.7 Getting there from Lesson 14.3's setup

ShopNest today has `db1` (primary) and `db2` (a replica built by hand). Patroni can **adopt** a running data directory: on a node whose data directory already exists, it doesn't run `initdb`. The Patroni documentation covers it under "Convert a Standalone to a Patroni Cluster". In short:

1. Build etcd on the three machines, and `db3` with PostgreSQL installed (no data directory).
2. Create the users Patroni will use (`shopnest_replicator` exists; add `shopnest_rewind` with its function grants), and install `ops/pg_hba.conf`.
3. In a quiet hour, stop PostgreSQL on `db1`, start Patroni on `db1`: it adopts the data directory as the leader. Then `db2` (stop PostgreSQL, start Patroni: it keeps its copy and follows `db1`), then `db3` (cloned).
4. Move the API, jobs host and consumers to the new connection strings (12.3, 12.4), then `synchronous_mode: quorum`.

Rehearse it on a copy restored with Lesson 14.2's pgBackRest before doing it in production.

---

## 13. Clean up the lab

```bash
docker rm -f lab145-writer 2>/dev/null
docker compose down -v          # containers, network and data volumes
docker image rm lab145-patroni
cd .. && rm -rf lab145/
```

---

## 14. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| A failover script ("promote if the primary doesn't answer") | Two primaries after a network split | A DCS with a majority (etcd ×3) and a leader key with a TTL: Patroni |
| One etcd, or two | The cluster can't fail over (or write, section 9.3) when one etcd is down | Three (or five) members, on separate machines or zones |
| `ALTER SYSTEM` or `pg_ctl` on a Patroni node | One node differs; Patroni restarts PostgreSQL under you | `patronictl edit-config`, `patronictl restart` |
| Editing `bootstrap.dcs` after the cluster exists | Nothing changes | It's read once. `patronictl edit-config` |
| No `use_unix_socket_repl` with a `pg_hba.conf` that rejects local TCP | `no pg_hba.conf entry for replication connection from host "127.0.0.1"` every second | `use_unix_socket_repl: true` plus a `local replication` line |
| No `postgres` database line for `shopnest_replicator` | Slot sync worker can't connect; failover slots never sync | `hostssl postgres shopnest_replicator …` |
| Apps connect to `db1` directly | Down after every failover until someone edits config | HAProxy's write port, multi-host libpq, or a floating IP |
| One central HAProxy | Every client appears as the proxy's IP; `pg_hba.conf` per-host rules break; the proxy is a single point of failure | HAProxy on each client host |
| No `connect_timeout` in a subscription | The apply worker hangs for minutes on a dead address | `connect_timeout=10` |
| Logical slots without `failover = true` | `replication slot "analytics_sub" does not exist` after a failover; a full re-sync | `failover = true` on the slot or subscription (PG 17+) |
| Assuming a failover slot is protected once created | The slot vanishes at a promotion | Check `ready` on every standby (`ops/failover_slots_check.sql`) |
| A stuck consumer nobody watches | Its standby copies stay temporary; the slot is lost at the next failover | Alert on apply errors and inactive slots |
| Asynchronous replication for orders | A confirmed order vanished; its ID went to another customer | `synchronous_mode: quorum` with 2+ replicas |
| `synchronous_mode: on` (one named standby) | Commits wait ~30–40 s when that standby dies | Quorum: `ANY 1` of two or more |
| Failover slots without `synchronized_standby_slots` | The subscriber has rows the new primary doesn't; `conflict=insert_exists` | `manage_synchronized_standby_slots` (needs synchronous mode) |
| No watchdog | A frozen VM wakes up as a second primary | `watchdog: mode: required` |
| No `failsafe_mode` | An etcd outage makes every server read-only | `failsafe_mode: true` |
| Retrying a failed `COMMIT` blindly | Duplicate orders after a failover | Idempotent writes: the API's `public_id` + `ON CONFLICT DO NOTHING` |
| No `pool.on('error')` in node-postgres | The API process crashes at the failover | A listener that logs and moves on |
| `resume` with a stopped primary | An unplanned failover at the end of maintenance | Restore every node first, then `resume` |
| Using order IDs to check completeness | "Missing" orders after every failover (ID gaps of up to 32) | IDs have gaps; count rows or compare `public_id`s |

---

## 15. Exercises

**Q1.** Make the lab fail over faster: change `ttl`, `loop_wait` and `retry_timeout` so a crashed primary is replaced in about 20 seconds, keeping Patroni's rule. Measure it with `writer.sh`. What's the risk of going much lower, and which ShopNest component would you check first before doing it in production?

**Q2.** `db3` is in another region, 40 ms away, and should only ever be used as a reporting replica, never as the primary and never in the quorum. Which Patroni settings do that? What happens to `synchronous_standby_names` with `db3` excluded and `db2` down?

**Q3.** Lesson 14.4's `wal_level = logical` change needs a restart. Write the exact `patronictl` steps to apply it on the Patroni cluster with one short write interruption, and say why the replicas must be restarted first.

**Q4.** After a switchover, the API logs show `cannot execute INSERT in a read-only transaction` for about 2 seconds. Explain why, why `withRetry` handles it, and two changes that would make it rarer.

**Q5.** A teammate says: "With quorum commit, we can read from the replicas right after a write, because they have every commit." Are they right? Use section 8.2 and Lesson 14.3's read-your-writes test in your answer.

**Q6.** It's 03:07 again, and this time **etcd** is fine, `db1` is fine, but the network between `db1` and the other two servers breaks. The API servers can still reach all three. With ShopNest's production config (12.1), describe what each of `db1`, `db2` and `db3` does in the next 40 seconds, and where the API's writes go.

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** The rule is `loop_wait + 2 × retry_timeout ≤ ttl`. With `ttl: 15, loop_wait: 5, retry_timeout: 5` (5 + 10 = 15):

```bash
pctl edit-config -s ttl=15 -s loop_wait=5 -s retry_timeout=5 --force
```

```
-loop_wait: 10
+loop_wait: 5
-retry_timeout: 10
+retry_timeout: 5
-ttl: 30
+ttl: 15
```

Killing the primary with the writer running:

```
KILL 17:58:29.3
      1 17:58:29.2 order 2018 on 10.14.5.5
     29 17:58:31.8 psql: error: connection to server at "pgproxy.shopnest.internal" (10.14.5.10), port 5000 failed
      1 17:58:50.6 order 2033 on 10.14.5.7
```

**21.4 seconds**, down from 32. The risk: every node now has 5 seconds (instead of 10) to reach etcd before giving up. A slow etcd disk, a long GC pause, a short network hiccup or a busy VM now causes a **demotion and a failover** that wasn't needed, each costing ~20 s of writes, a rewind and possibly lost slots. Check **etcd's disk latency** first (`etcd_disk_wal_fsync_duration_seconds`): etcd on a slow or shared disk is the usual cause of unnecessary failovers. Put the defaults back afterwards (`-s ttl=30 -s loop_wait=10 -s retry_timeout=10`).

**A2.** Tags in `db3`'s own `patroni.yml`:

```yaml
tags:
  nofailover: true      # never promoted; also never a synchronous/quorum standby
  noloadbalance: true   # /replica returns 503, so HAProxy's read port skips it
```

Point the reporting connection (Lesson 14.3's `shopnest_reports` service) straight at `db3.shopnest.internal`. With `nofailover`, `db3` isn't a candidate for the quorum either, so `synchronous_standby_names` becomes `ANY 1 (db2)`. With `db2` down, there's no eligible standby: Patroni turns synchronous replication off and commits stop being protected (or, with `synchronous_mode_strict`, stop altogether). A remote reporting replica doesn't count toward HA: ShopNest would need a fourth server to keep "two candidates" with `db3` excluded. (`nosync: true` is the weaker tag: still a failover candidate, never synchronous.)

**A3.**

```bash
pctl edit-config -p wal_level=logical --force          # pending restart on all three
pctl restart shopnest db2 db3 --pending --force       # replicas first
pctl switchover --leader db1 --candidate db2 --force  # restarts db1 as a replica, with the new setting
pctl list                                             # nothing pending
```

One write interruption: the switchover (5–15 s, section 11.1). Replicas first, so the switchover candidate **already runs with the new setting** when it's promoted, and the old primary picks it up when the switchover restarts it as a replica: no second restart of a primary. Restarting the primary in place instead (`pctl restart shopnest db1`) also works, but it's a write outage without a switchover's checks. For settings a replica must have **at least** as high as the primary (`max_connections`, `max_wal_senders`, …, section 11.3), replicas-first when raising them is required, not just convenient: a replica with a lower value pauses recovery with an error.

**A4.** During a switchover the old primary restarts as a replica within about a second. HAProxy checks every 2 s and needs 2 failed checks (`fall 2`) to take it out of the write pool. In between, **new** connections still go to the old primary, which is now read-only, so writes fail with `25006`. `withRetry` lists `25006` as retryable, opens a new connection, and by then HAProxy points at the new primary. To make it rarer: lower `inter` (e.g. `inter 1s fall 1`, more checks per second to every server), and/or `option httpchk OPTIONS /primary` with `fastinter 500ms` so checks speed up when a server's state is changing. `on-marked-down shutdown-sessions` already closes existing connections; it can't stop new ones before the server is marked down.

**A5.** No. Quorum commit makes `COMMIT` wait until **one** replica has **flushed** the WAL to disk (`synchronous_commit = on`), not until it has **replayed** it. The other replica may not have it at all, and even the one that has it may not have replayed it yet: a query there doesn't see it. Lesson 14.3's test found the order missing on a healthy replica 99 times out of 100; quorum commit doesn't change replay. Read-your-writes still needs `readAfter(lsn)` or reading from the primary. (`synchronous_commit = remote_apply` would make the commit wait for replay, on one replica, at a higher cost per commit.)

**A6.** The question says only the link between `db1` and the other two is broken, so `db1` still reaches etcd. Then:

- **`db1` keeps renewing the leader key and stays the primary.** It isn't cut off from the DCS, so it has no reason to demote itself.
- **`db2` and `db3` see a valid leader key**, so there's no leader race, even though they can't reach `db1`. Their WAL receivers fail and retry; they stop replaying.
- **The API's writes go to `db1`** (HAProxy's checks still see `db1` answer `200` on `/primary`). With quorum commit they **wait** (`SyncRep`): neither replica can confirm.
- Patroni picks quorum standbys from what the primary sees in `pg_stat_replication`. Once the dead walsender connections are noticed (`wal_sender_timeout`, 60 s by default), there are no candidates left, and Patroni turns synchronous replication off (strict mode would keep commits waiting). From then on writes succeed, **unprotected**: if `db1` crashes now, they're lost.

So within 40 seconds: one primary (`db1`), two replicas falling behind, and commits stuck, then going through unprotected after about a minute. Never two primaries. The alert on "fewer than 2 names in `synchronous_standby_names`" (12.5) is how a human finds out. If `db1` had lost etcd as well, it would have demoted itself (failsafe needs **every** member to answer, and `db2`/`db3` can't be reached), and one of them would have been promoted after the TTL.

</details>

---

## Summary

- Automatic failover needs **detect, decide, fence, redirect**. Scripts can't do the first three safely; a **consensus store** (etcd, 3 members) and a **leader key with a TTL** can. **Patroni** runs the HA loop on every node; **HAProxy** routes by asking each node's REST API (`/primary`, `/replica`).
- **Killing the primary cost 32 seconds** of writes and no human. Most of it is the 30-second TTL. A clean stop cost 6 s; a switchover 5–15 s. Tighter timers got 21 s, at the price of more false failovers.
- The old primary came back **as a replica** by itself: Patroni checked etcd first and ran **`pg_rewind`**. Timelines and `patronictl history` record every promotion.
- **Logical slots don't fail over by default**: 14.4's `analytics_sub` and `search_cdc` were gone, and the analytics copy had a gap. With **`failover = true`** and **`sync_replication_slots`** they moved to the new primary and continued, but only once each standby's copy was **sync-ready**. A new or stuck slot isn't, and one was lost that way. Check with `ops/failover_slots_check.sql`.
- With asynchronous replication, a **confirmed $2,500 order vanished** in a failover, its ID went to another customer, and the analytics server kept the phantom row and stopped on a conflict. **`synchronous_mode: quorum`** (`ANY 1 (db1,db3)`) turned that into an error the API can retry, and **`synchronized_standby_slots`** kept logical consumers from getting ahead. One replica down didn't slow commits.
- A primary cut off from etcd **demoted itself** after 11 s, before anyone was promoted: never two primaries. A **watchdog** covers a frozen machine. An etcd outage made **every server read-only** until **`failsafe_mode`**.
- The API: connect through HAProxy (on each client host, so `pg_hba.conf` still sees real addresses), retry **`57P01`, `57P03`, `25006`, `08xxx`** and dropped connections, and make writes **idempotent** with `public_id` + `ON CONFLICT DO NOTHING`: 134 orders across a crash, none lost, none doubled.
- Operate through **`patronictl`**: `switchover`, `edit-config`, `restart --pending` (replicas first), `pause`/`resume` (and put things back before resuming).

**Next:** [Lesson 15.1: postgresql.conf Tuning](../15_performance_tuning_ops/1_postgresql_conf_tuning.md). ShopNest now survives losing a server. Next it gets more out of each one: `shared_buffers`, `work_mem` and the other settings that matter for a 16 GB machine, applied to all three servers at once with `patronictl edit-config`.
