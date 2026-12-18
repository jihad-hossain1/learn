# Lesson 16.4: LISTEN/NOTIFY & Queues

> **Level:** Production · **Time:** about 90 minutes · **Needs:** Lessons 7.1 (side effects outside transactions), 11.3 (`email_jobs`, `SKIP LOCKED`, claim and commit, the reaper), 13.1 (roles, revoked default privileges), 14.3 (replicas), 14.5 (HAProxy, failover, `pool.on('error')`), 15.1 (`idle_in_transaction_session_timeout`), 15.2 (PgBouncer transaction pooling, the `shopnest_session` alias), 15.3 (alerts), 16.1 (`withTransaction`, checkout), 16.3 (the embedding worker)

## What you'll learn

1. What **`LISTEN`** and **`NOTIFY`** deliver, and when: at `COMMIT`, never after `ROLLBACK`, duplicates merged, 8,000 bytes at most, to whoever is listening **at that moment**
2. The **doorbell pattern**: the table stays the queue, `NOTIFY` only wakes the worker. Lesson 11.3's email queue went from **p95 852 ms** (polling every second) to **58 ms**
3. The cost nobody mentions: a transaction that notifies **commits one at a time**. Checkout-like commits fell from **4,250 to 155 a second**; notifying **after** `COMMIT` cost nothing
4. Where notifications disappear: a dead listener connection (**139 emails** waited up to 29 s), **PgBouncer's transaction pool** (they went to **another client**), **HAProxy's idle timeout** (TCP keepalive didn't help), replicas
5. How one stuck listener made **checkout fail** with `too many notifications in the NOTIFY queue`
6. Channels have **no privileges**: an analyst read a customer's email from a payload
7. Live order notifications for sellers' dashboards with **Server-Sent Events**: one connection per API process for 500 dashboards (**p95 7 ms**), instead of one per dashboard (out of connections at **92**)
8. A statement-level trigger that wakes Lesson 16.3's embedding worker: **2,000 notifications → 1**

> 🔄 This lesson adds **`migrations/029_notifications.sql`** (section 10), changes Lesson 16.1's **`src/checkout.js`** (section 4.4), and adds **`src/listener.js`**, **`src/notify.js`**, **`src/email-worker.js`** and **`src/dashboard.js`** to the API, plus a new wake-up loop for Lesson 16.3's **`src/embed-worker.js`** (section 9.2).
>
> 🧪 The lab runs in **Podman** with `postgres:18` (PostgreSQL 18.7), PgBouncer 1.26 (Lesson 15.2's image) and `haproxy:3.2` (Lesson 14.5's); every `podman` command works with `docker` too. Node.js 22.24, `pg` 8.23.1, Express 5.3.

---

## 1. The ShopNest problem

Three things in ShopNest wait for something to happen in the database:

1. **Order confirmation emails.** Lesson 11.3's workers claim jobs from `shop.email_jobs` with `FOR UPDATE SKIP LOCKED`. They poll: every second, each worker asks "anything new?". At night the answer is "no" 86,400 times per worker. At noon a customer still waits up to a second before anything happens, and customers who expect the email "right away" write to support.
2. **Sellers' dashboards.** Sellers want to see a new order the moment it's placed, without reloading the page. The dashboard reloads every 30 seconds today: 2,000 open dashboards, 67 order queries a second, almost all returning nothing new.
3. **The embedding worker** (Lesson 16.3) checks for changed products once a minute.

Lesson 11.3 ended with a hint: *workers can wait for new jobs with `LISTEN email_jobs;` and the producer can `NOTIFY email_jobs;` after enqueueing, instead of polling.* This lesson takes that hint seriously, measures what it costs, and finds the five ways it silently fails.

---

## 2. Lab setup

### 2.1 The database

The parts of ShopNest this lesson touches, condensed like Lesson 16.1's (lab-only passwords):

```sql
-- lab164/schema.sql: the parts of ShopNest this lesson touches, as earlier lessons built them
-- (migrations 001–028, condensed; lab-only passwords). Run as postgres.
CREATE ROLE shopnest_app      LOGIN PASSWORD 'app_pw';
CREATE ROLE shopnest_web      LOGIN PASSWORD 'web_pw';
CREATE ROLE shopnest_jobs     LOGIN PASSWORD 'jobs_pw';
CREATE ROLE shopnest_readonly LOGIN PASSWORD 'ro_pw';
CREATE DATABASE shopnest_dev OWNER shopnest_app;
\c shopnest_dev
REVOKE ALL ON DATABASE shopnest_dev FROM PUBLIC;
GRANT CONNECT ON DATABASE shopnest_dev TO shopnest_web, shopnest_jobs, shopnest_readonly;
SET ROLE shopnest_app;
ALTER DEFAULT PRIVILEGES FOR ROLE shopnest_app REVOKE EXECUTE ON ROUTINES FROM PUBLIC;   -- Lesson 13.1
CREATE SCHEMA shop;
CREATE TABLE shop.sellers (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, slug text NOT NULL UNIQUE, name text NOT NULL);
CREATE TABLE shop.customers (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, email text NOT NULL UNIQUE, full_name text NOT NULL);
CREATE TABLE shop.products (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  seller_id bigint NOT NULL REFERENCES shop.sellers,
  sku text NOT NULL, name text NOT NULL, description text,
  price numeric(12,2) NOT NULL, stock integer NOT NULL DEFAULT 0,
  updated_at timestamptz NOT NULL DEFAULT now());
CREATE TABLE shop.orders (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  public_id uuid NOT NULL DEFAULT uuidv7() UNIQUE,
  seller_id bigint NOT NULL REFERENCES shop.sellers,
  customer_id bigint NOT NULL REFERENCES shop.customers,
  status text NOT NULL DEFAULT 'pending',
  total_amount numeric(12,2) NOT NULL DEFAULT 0,
  placed_at timestamptz NOT NULL DEFAULT now());
-- Lesson 11.3, migration 017
CREATE TABLE shop.email_jobs (
    id         bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    order_id   bigint      NOT NULL REFERENCES shop.orders (id) ON DELETE CASCADE,
    kind       text        NOT NULL CONSTRAINT email_jobs_kind_chk
               CHECK (kind IN ('order_confirmation', 'shipping_update', 'payment_failed')),
    status     text        NOT NULL DEFAULT 'pending' CONSTRAINT email_jobs_status_chk
               CHECK (status IN ('pending', 'processing', 'sent', 'failed')),
    attempts   int         NOT NULL DEFAULT 0,
    run_after  timestamptz NOT NULL DEFAULT now(),
    locked_at  timestamptz, locked_by text, last_error text, sent_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now());
CREATE INDEX email_jobs_pending_idx ON shop.email_jobs (run_after, id) WHERE status = 'pending';
CREATE UNIQUE INDEX email_jobs_one_confirmation_key ON shop.email_jobs (order_id) WHERE kind = 'order_confirmation';
-- data
INSERT INTO shop.sellers (slug, name) SELECT 'seller-' || g, 'Seller ' || g FROM generate_series(1, 50) g;
INSERT INTO shop.customers (email, full_name) SELECT 'c' || g || '@mail.test', 'Customer ' || g FROM generate_series(1, 1000) g;
INSERT INTO shop.products (seller_id, sku, name, description, price, stock)
SELECT 1 + g % 50, 'SKU-' || g, 'Product ' || g, 'Description of product ' || g, 5 + g % 100, 100 FROM generate_series(1, 2000) g;
-- Lesson 13.2's seller policy, and the jobs role's own policies
CREATE FUNCTION shop.current_seller_id() RETURNS bigint LANGUAGE sql STABLE PARALLEL SAFE
  RETURN nullif(current_setting('app.seller_id', true), '')::bigint;
ALTER TABLE shop.orders ENABLE ROW LEVEL SECURITY;
CREATE POLICY orders_seller ON shop.orders FOR ALL TO shopnest_web
  USING (seller_id = shop.current_seller_id()) WITH CHECK (seller_id = shop.current_seller_id());
CREATE POLICY orders_jobs ON shop.orders FOR ALL TO shopnest_jobs USING (true) WITH CHECK (true);
-- Lesson 13.1's grants
GRANT USAGE ON SCHEMA shop TO shopnest_web, shopnest_jobs, shopnest_readonly;
GRANT SELECT ON shop.sellers, shop.customers, shop.products TO shopnest_web;
GRANT SELECT, INSERT ON shop.orders TO shopnest_web;
GRANT SELECT, DELETE ON shop.orders TO shopnest_jobs;
GRANT SELECT, UPDATE ON shop.email_jobs TO shopnest_jobs;
GRANT EXECUTE ON FUNCTION shop.current_seller_id() TO shopnest_web;
```

```bash
mkdir -p lab164/api/src lab164/migrations && cd lab164
podman network create --subnet 10.16.4.0/24 lab164net
podman run -d --name lab164db --network lab164net --ip 10.16.4.5 \
       -e POSTGRES_PASSWORD=postgres docker.io/library/postgres:18 -c shared_buffers=256MB
podman exec -i lab164db psql -U postgres -q -v ON_ERROR_STOP=1 < schema.sql
```

### 2.2 Node.js, and a listener to watch with

As in Lesson 16.1, Node runs in containers on the lab network:

```bash
cd api
podman run --rm -v "$PWD:/app:z" -w /app docker.io/library/node:22-alpine \
  sh -c 'npm init -y >/dev/null && npm pkg set type=module && npm install pg@8 express@5'
```

A small script prints every notification it receives, with the time:

```js
// src/listen.js (lab): print every notification on the given channels, with the time it arrived
//   node src/listen.js orders email_jobs
import pg from 'pg';
const client = new pg.Client({ connectionString: process.env.DATABASE_URL, application_name: 'lab-listener' });
await client.connect();
client.on('notification', (n) =>
  console.log(new Date().toISOString().slice(11, 23), `channel=${n.channel} payload=${JSON.stringify(n.payload)} from pid ${n.processId}`));
for (const ch of process.argv.slice(2)) await client.query(`LISTEN ${client.escapeIdentifier(ch)}`);
console.log('listening on', process.argv.slice(2).join(', '), 'as pid', (await client.query('SELECT pg_backend_pid() AS pid')).rows[0].pid);
```

```bash
podman run -d --name l1 --network lab164net -v "$PWD:/app:z" -w /app \
  -e DATABASE_URL=postgres://shopnest_app:app_pw@10.16.4.5/shopnest_dev \
  docker.io/library/node:22-alpine node src/listen.js orders Orders
podman logs -f l1          # in a second terminal
```

The other scripts in this lesson run the same way, with their own role in `DATABASE_URL`.

---

## 3. `LISTEN` and `NOTIFY`

### 3.1 The first notification

A session says which **channels** it wants to hear about; any session can send to a channel:

```sql
LISTEN orders;                       -- in the listening session (the script above did this)
NOTIFY orders, 'order 1';            -- in any session
```

```
15:59:42.526 channel=orders payload="order 1" from pid 79
```

A notification has a channel name, an optional text **payload**, and the PID of the sending backend. It goes to every session listening on that channel **in the same database**, at that moment. That's all `LISTEN`/`NOTIFY` is: no queue per listener, no history, no acknowledgement.

### 3.2 Delivered at `COMMIT`, or never

```sql
BEGIN;
NOTIFY orders, 'order 2 (sent in a transaction)';
SELECT now()::time(3) AS notify_at, pg_sleep(2);
COMMIT;
SELECT now()::time(3) AS committed_at;

BEGIN;
NOTIFY orders, 'order 3 (rolled back)';
ROLLBACK;
```

```
  notify_at
--------------
 15:59:42.526
 committed_at
--------------
 15:59:44.529
```

The listener:

```
15:59:44.528 channel=orders payload="order 2 (sent in a transaction)" from pid 79
```

`NOTIFY` is **transactional**. The notification waits until `COMMIT` (2 seconds later) and is thrown away on `ROLLBACK`: order 3 never arrives. A listener that hears "new order" can be sure the order is committed and visible to its next query. That's exactly Lesson 7.1's rule about side effects, built in.

The same holds on the listening side: a listener that is **inside a transaction** gets nothing until that transaction ends (section 7 shows why that matters).

### 3.3 Duplicates are merged

```sql
BEGIN;
NOTIFY orders, 'same'; NOTIFY orders, 'same'; NOTIFY orders, 'same';
NOTIFY orders, 'different';
COMMIT;
```

```
15:59:44.529 channel=orders payload="same" from pid 79
15:59:44.529 channel=orders payload="different" from pid 79
```

Within one transaction, identical channel and payload are delivered **once**. Between transactions, they aren't merged: 1,000 transactions each sending `NOTIFY email_jobs` deliver 1,000 notifications (section 4.3).

### 3.4 Payloads, `pg_notify()` and channel names

```sql
SELECT pg_notify('orders', 'via pg_notify');
NOTIFY Orders, 'unquoted Orders';
SELECT pg_notify('Orders', 'pg_notify(''Orders'')');
SELECT pg_notify('orders', repeat('x', 7999));
SELECT pg_notify('orders', repeat('x', 8000));
NOTIFY orders, (SELECT 'computed');
```

```
15:59:44.529 channel=orders payload="via pg_notify" from pid 79
15:59:44.529 channel=orders payload="unquoted Orders" from pid 79
15:59:44.529 channel=Orders payload="pg_notify('Orders')" from pid 79
15:59:44.530 channel=orders payload="xxxx…(7999 chars)" from pid 79

ERROR:  payload string too long
ERROR:  syntax error at or near "("
```

- **`NOTIFY` takes only literals.** For a computed channel or payload (a trigger, a parameter from the app), use the function `pg_notify(channel, payload)`.
- **Payloads are under 8,000 bytes.** Send an **id**, not the data.
- **Channel names are identifiers.** `NOTIFY Orders` sends to `orders` (unquoted, folded to lower case), `pg_notify('Orders', …)` to `Orders`. The lab listener heard both only because it listened to both. Use lower-case channel names and the problem disappears.

### 3.5 What it isn't

```sql
-- nobody listening: the notification is simply gone
NOTIFY email_jobs, 'job 41';
```

There's no message waiting when a listener connects later. `LISTEN`/`NOTIFY` is a **doorbell**: whoever is home hears it, nobody else ever will.

| Property | `LISTEN`/`NOTIFY` |
|---|---|
| Delivery | To sessions listening **at commit time**; at most once |
| Durability | None: a notification isn't written to WAL (section 4.3), lost on crash, on disconnect, or if nobody listens |
| Replication | None: replicas can't `LISTEN` (section 5.4) |
| Ordering | In the order the sending transactions committed |
| Payload | Text, under 8,000 bytes |
| Access control | **None** (section 6) |

So the rule for the whole lesson: **the data lives in tables; a notification only says "go and look"**. Every listener must be able to catch up from the tables after missing any number of notifications.

---

## 4. A doorbell for the email queue

### 4.1 Polling

Lesson 11.3's worker claims jobs in a loop. Without notifications it has to poll: run the claim query every second, whether or not anything is new. The worker below runs either way; first with `LISTEN=off` and a 1-second poll. A load script places **300 orders in 30 seconds** at random intervals, each with its confirmation email job, and the worker records how long each job waited (`claimed_at - created_at`):

```
[poll every 1 s] w1: sent=300 claims=96 empty=38 waited p50=401 ms p95=852 ms max=953 ms
```

Half the customers waited over 0.4 s before their email was even started, some almost a second. And the worker sent its claim query every second through the whole night as well: 86,400 queries a day per worker, for nothing. Polling faster makes the first number better and the second worse.

### 4.2 `NOTIFY` inside the transaction: 155 commits a second

The obvious design: a trigger on `email_jobs` (or the checkout code) runs `NOTIFY email_jobs` in the same transaction that creates the job. Transactional, can't be forgotten. Before using it, measure what it does to commits. Two pgbench scripts, one insert per transaction, with and without a notification:

```sql
-- /tmp/plain.sql
INSERT INTO shop.email_jobs (order_id, kind) VALUES ((SELECT min(id) FROM shop.orders), 'shipping_update');

-- /tmp/notify.sql
BEGIN;
INSERT INTO shop.email_jobs (order_id, kind) VALUES ((SELECT min(id) FROM shop.orders), 'shipping_update');
SELECT pg_notify('email_jobs', '');
COMMIT;
```

```bash
podman exec lab164db pgbench -U postgres -n -c 64 -j 4 -T 15 -f /tmp/notify.sql shopnest_dev
```

| Clients | Without `NOTIFY`: commits/s | latency | With `NOTIFY`: commits/s | latency |
|---|---|---|---|---|
| 1 | 148 | 6.7 ms | 130 | 7.7 ms |
| 16 | 1,172 | 13.7 ms | **153** | **105 ms** |
| 64 | 4,250 | 15.1 ms | **155** | **413 ms** |

Without notifications, more clients give more commits: PostgreSQL flushes the WAL once for many waiting commits (**group commit**, Lesson 11.7). With notifications, the rate stays at **~150 a second whatever the number of clients**, and latency grows with the queue.

The reason is in how `NOTIFY` keeps its promise of commit order: a committing transaction that has notifications takes a **single lock for the whole cluster**, adds its notifications to the queue, and holds the lock **until its commit is on disk**. Notifying transactions therefore commit one at a time, each waiting for its own WAL flush. This lab's disk flushes in about 6.7 ms, so the ceiling is 1 / 6.7 ms ≈ 150 a second. A fast NVMe flushing in 0.5 ms raises the ceiling to about 2,000 a second; it's still a ceiling, and it's still a queue in front of every checkout. Transactions that don't notify aren't affected: they don't take that lock. "The whole cluster" is meant literally: pgbench notifying in `shopnest_dev` and in a second database at the same time got **77 + 76 = 153 commits/s together**, while plain inserts in the second database, next to notifying ones in `shopnest_dev`, ran at 2,443/s.

### 4.3 After `COMMIT` instead

What does a transaction that *only* notifies cost?

```sql
SELECT pg_current_wal_lsn() AS lsn1 \gset
SELECT pg_notify('email_jobs', '') \watch interval=0 count=1000
SELECT pg_wal_lsn_diff(pg_current_wal_lsn(), :'lsn1') AS wal_bytes_1000_notify_transactions;
BEGIN; SELECT pg_notify('email_jobs', 'x'); SELECT pg_current_xact_id_if_assigned() AS xid_after_notify; COMMIT;
```

```
 wal_bytes_1000_notify_transactions
------------------------------------
                                  0

 xid_after_notify
------------------
 (null)
```

**No WAL, no transaction ID**, and so no flush to wait for; the listener still received all 1,000 notifications. Notifications live in a queue in shared memory (spilling to `pg_notify/` files), not in the WAL. pgbench again:

| Script, 64 clients | Commits/s | Latency |
|---|---|---|
| Insert, nothing else | 4,250 | 15.1 ms |
| Insert + `NOTIFY` in the same transaction | 155 | 413 ms |
| `SELECT pg_notify(…)` alone | 90,644 | 0.7 ms |
| **Insert, then `SELECT pg_notify(…)` as its own statement** | **4,889** | 13.1 ms |

Ringing the doorbell **after** the data is committed costs nothing measurable. What it gives up: if the API process dies between its `COMMIT` and the notification, the job is committed but nobody is told. That's the same failure as a listener that was disconnected at the wrong moment (section 5), and the same fix covers both: the worker also **polls slowly** as a fallback.

```js
// src/notify.js (Lesson 16.4): ring the doorbell AFTER the data is committed.
// A transaction that only notifies writes no WAL and doesn't wait for a disk flush (section 4.3),
// so it never holds up other commits. If it's lost (crash, network), the worker's fallback poll finds the work.
import { pool } from './db.js';

export function notifyAfterCommit(channel, payload = '') {
  pool.query('SELECT pg_notify($1, $2)', [channel, payload])
      .catch((err) => console.warn(`notify ${channel} failed (the fallback poll will catch it):`, err.message));
}
```

It goes through the ordinary pool, even through PgBouncer's transaction pool: sending is a normal one-statement transaction. Only **listening** needs a session of its own (section 5.2).

### 4.4 Checkout enqueues, then rings

Lesson 16.1's checkout creates one order per seller in one transaction. Two additions: the confirmation email job is created **inside** the transaction (it exists if and only if the order does: the "transactional outbox" pattern), and the doorbells ring **after** `withTransaction` has committed:

```js
// src/checkout.js (Lesson 16.1), changes for Lesson 16.4
import { notifyAfterCommit } from './notify.js';

export async function checkout({ customerId, checkoutId, items }) {
  const result = await withTransaction({ customerId }, async (db) => {
    // … steps 1–6 as in Lesson 16.1; after inserting each order:
    await db.query(
      `INSERT INTO shop.email_jobs (order_id, kind) VALUES ($1, 'order_confirmation')
       ON CONFLICT (order_id) WHERE kind = 'order_confirmation' DO NOTHING`, [order.id]);
    // …
  });
  // Committed. withTransaction may have retried after a deadlock; we're past all of that.
  if (!result.replayed) {
    notifyAfterCommit('email_jobs');
    for (const o of result.orders)
      notifyAfterCommit('seller_orders', JSON.stringify({ seller_id: o.seller, order_id: o.publicId }));
  }
  return result;
}
```

`shopnest_web` had no privileges on `email_jobs` (Lesson 13.1 gave the queue to `shopnest_jobs`). `INSERT` alone wasn't enough:

```
ERROR:  permission denied for table email_jobs
```

`ON CONFLICT (order_id) WHERE kind = 'order_confirmation'` has to read those two columns to find a conflict. Migration 029 grants `INSERT` and `SELECT (order_id, kind)`: the API can enqueue, and still can't read anyone's email jobs.

### 4.5 The worker

A worker that listens needs one connection that stays open, listening, for as long as the process runs. Not a pooled connection: `pool.query()` gives the connection back after each query, and with it the `LISTEN`. Lesson 16.1 already noted that `pg.Client` is for `LISTEN`. Because that connection *will* fail (section 5), it lives in a small module that reconnects, listens again, and tells its owner to catch up:

```js
// src/listener.js (Lesson 16.4): one dedicated connection for LISTEN, that comes back after failures.
// Never a pooled connection, never through PgBouncer's transaction pool (section 5.2).
import pg from 'pg';

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

export function createListener({ connectionString, channels, onNotification, onConnect,
                                 heartbeatMs = 60_000, name = 'listener' }) {
  let client = null;
  let stopped = false;

  async function connect() {
    for (let delay = 500; !stopped; delay = Math.min(delay * 2, 30_000)) {
      const c = new pg.Client({ connectionString, application_name: name });
      c.on('notification', onNotification);
      c.on('error', (err) => console.warn(`${name}: connection error: ${err.message}`));
      c.on('end', () => {                                  // lost after it was working: start over
        if (client === c) { client = null; if (!stopped) connect(); }
      });
      try {
        await c.connect();
        for (const ch of channels) await c.query(`LISTEN ${c.escapeIdentifier(ch)}`);
        client = c;
        console.log(`${name}: listening on ${channels.join(', ')}`);
        await onConnect?.();      // catch up on anything that happened while nobody was listening
        return;
      } catch (err) {
        console.warn(`${name}: connect failed (${err.message}), retrying in ${delay} ms`);
        c.end().catch(() => {});
        await sleep(delay);
      }
    }
  }

  // Heartbeat: keeps proxies with idle timeouts (HAProxy, Lesson 14.5) from cutting a quiet connection,
  // and finds out that a connection is dead before the next notification would have been missed.
  const heartbeat = setInterval(() => {
    client?.query('SELECT 1').catch((err) => console.warn(`${name}: heartbeat failed: ${err.message}`));
  }, heartbeatMs);

  const ready = connect();
  return {
    ready,
    async stop() { stopped = true; clearInterval(heartbeat); await client?.end(); },
  };
}
```

- **`'error'` handled.** An unhandled `'error'` event crashes a Node process (Lesson 14.5's `pool.on('error')`, same reason).
- **`application_name`**, so a DBA can find listeners in `pg_stat_activity`. PostgreSQL has no view of who listens to what; `pg_listening_channels()` shows only your own session's channels.
- **`onConnect` after every (re)connect.** Notifications sent while the connection was down are gone (section 3.5). Catching up from the table is the only way to find that work.
- **`escapeIdentifier`** for the channel: `LISTEN` takes an identifier, not a parameter.

The worker, on top of Lesson 11.3's claim-and-commit:

```js
// src/email-worker.js (Lesson 16.4): sends Lesson 11.3's email_jobs, woken by NOTIFY, with a fallback poll.
import { pool } from './db.js';
import { createListener } from './listener.js';

const WORKER = process.env.WORKER ?? `email-worker-${process.pid}`;
const POLL_MS = Number(process.env.POLL_MS ?? 30_000);    // fallback: notifications can be lost (section 3.5)
const USE_LISTEN = process.env.LISTEN !== 'off';
const stats = { sent: 0, claims: 0, empty: 0, waited: [] };

// Lesson 11.3's claim-and-commit, in batches of 10
const CLAIM = `
  WITH claimed AS (
    UPDATE shop.email_jobs
    SET    status = 'processing', locked_at = now(), locked_by = $1, attempts = attempts + 1
    WHERE  id IN (SELECT id FROM shop.email_jobs
                  WHERE  status = 'pending' AND run_after <= now()
                  ORDER  BY run_after, id LIMIT 10
                  FOR UPDATE SKIP LOCKED)
    RETURNING id, order_id, kind, extract(epoch FROM clock_timestamp() - created_at) * 1000 AS waited_ms)
  SELECT * FROM claimed ORDER BY id`;

async function send(job) {
  await new Promise((r) => setTimeout(r, 30));              // the email provider's API call (lab: 30 ms)
  await pool.query(`UPDATE shop.email_jobs SET status = 'sent', sent_at = now(), locked_at = NULL, locked_by = NULL
                    WHERE id = $1 AND status = 'processing' AND locked_by = $2`, [job.id, WORKER]);
  stats.sent++;
  stats.waited.push(job.waited_ms);
}

// Drain the queue. Notifications that arrive during a drain don't start a second one;
// they make the running one go round again, so nothing committed meanwhile is left behind.
let draining = false;
let again = false;
async function drain() {
  if (draining) { again = true; return; }
  draining = true;
  try {
    do {
      again = false;
      for (;;) {
        const { rows } = await pool.query(CLAIM, [WORKER]);
        stats.claims++;
        if (rows.length === 0) { stats.empty++; break; }
        await Promise.all(rows.map(send));
      }
    } while (again);
  } catch (err) {
    console.error('drain failed:', err.message);             // the next notification or poll tries again
  } finally {
    draining = false;
  }
}

if (USE_LISTEN) {
  createListener({
    connectionString: process.env.LISTEN_URL ?? process.env.DATABASE_URL,   // direct, or PgBouncer's session alias
    channels: ['email_jobs'],
    name: WORKER,
    onNotification: () => drain(),
    onConnect: () => drain(),                                // jobs committed while we weren't listening
  });
}
setInterval(drain, POLL_MS);                                 // the fallback, and run_after retries (Lesson 11.3)

function report() {
  const w = stats.waited.sort((a, b) => a - b);
  const p = (q) => (w.length ? Math.round(w[Math.min(w.length - 1, Math.floor(q * w.length))]) : '-');
  console.log(`${WORKER}: sent=${stats.sent} claims=${stats.claims} empty=${stats.empty} ` +
              `waited p50=${p(0.5)} ms p95=${p(0.95)} ms max=${p(1)} ms`);
}
setInterval(report, Number(process.env.REPORT_MS ?? 60_000));
process.on('SIGTERM', () => { report(); process.exit(0); });
```

- **The notification carries nothing.** It means "the queue may have something", and the worker drains the queue. A notification for job 17 might arrive after job 17 was claimed by another worker; it doesn't matter.
- **A drain loops until the queue is empty**, and a notification that arrives during a drain sets `again`: a job committed in the gap between "the last claim found nothing" and "the drain ended" is never left until the next poll.
- **The fallback poll** (30 s here) catches lost notifications, and also Lesson 11.3's retries: a job with `run_after` in the future rings no bell when it becomes due.
- **The claim goes through the pool** (through PgBouncer's transaction pool, if you like); only the listener needs its own connection.

### 4.6 Measured

The same 300 orders in 30 seconds, with the load script ringing `email_jobs` after each commit (`src/load.js` in section 8.2 does that and more):

```
[poll every 1 s]      w1: sent=300 claims=96  empty=38  waited p50=401 ms p95=852 ms max=953 ms
[LISTEN + 30 s poll]  w1: sent=300 claims=496 empty=230 waited p50=11 ms  p95=58 ms  max=137 ms
```

**p95 from 852 ms to 58 ms.** Under load the listening worker actually ran *more* claim queries (496): almost every notification ends with one claim that finds nothing. Those are cheap index lookups on `email_jobs_pending_idx`. At night there are none, where 1-second polling makes 86,400.

Three workers, all listening, all woken by every notification:

```
w1: sent=97  claims=375 empty=281 waited p50=20 ms p95=44 ms max=64 ms
w2: sent=93  claims=367 empty=278 waited p50=21 ms p95=42 ms max=79 ms
w3: sent=110 claims=375 empty=269 waited p50=22 ms p95=54 ms max=74 ms
```

```
 jobs | orders | max_attempts
------+--------+--------------
  300 |    300 |            1
```

Every job sent exactly once (`max_attempts = 1`): `SKIP LOCKED` keeps three woken workers from taking the same job (Lesson 11.3), and the losers of each race run one empty claim. This "thundering herd" is harmless with a handful of workers. With hundreds, wake only some (a channel per worker group) or let one process listen and hand work to the others.

---

## 5. Keeping the listener connected

### 5.1 A connection that dies

A listener's connection is long-lived and mostly silent, so it meets every way a connection can end: a server restart, a failover (Lesson 14.5), a network blip, a DBA terminating it. The test: 300 orders over 30 seconds, and 10 seconds in, the listener's backend is terminated:

```sql
SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE application_name = 'w1';
```

First with a naive worker: one `pg.Client`, `LISTEN`, an `'error'` handler that logs, and nothing else:

```
listener error: terminating connection due to administrator command
listener error: Connection terminated unexpectedly
w1: sent=300 claims=154 empty=60 waited p50=4290 ms p95=27197 ms max=28765 ms
sent 300, waited > 5 s: 139
```

The process kept running, its log said "error" once, and from then on it heard nothing. **139 confirmation emails waited more than 5 seconds**, up to 29 s, until the 30-second fallback poll found them. Without the poll they'd have waited for the next deploy.

With `listener.js`:

```
w1: connection error: terminating connection due to administrator command
w1: connection error: Connection terminated unexpectedly
w1: listening on email_jobs
w1: sent=300 claims=506 empty=237 waited p50=14 ms p95=62 ms max=133 ms
sent 300, waited > 5 s: 0
```

Reconnected, listened again, drained what had arrived meanwhile (`onConnect`), and **no job waited more than 5 seconds**.

### 5.2 Not through PgBouncer's transaction pool

Lesson 15.2's table said `LISTEN` doesn't work in transaction mode. Here's what that looks like. PgBouncer with the transaction-mode alias and 15.2's session-mode alias `shopnest_session` (`lab164/pgb/pgbouncer.ini`):

```ini
[databases]
shopnest_dev     = host=10.16.4.5 port=5432 dbname=shopnest_dev
shopnest_session = host=10.16.4.5 port=5432 dbname=shopnest_dev pool_mode=session
[pgbouncer]
listen_addr = 0.0.0.0
listen_port = 6432
auth_type = scram-sha-256
auth_file = /etc/pgbouncer/userlist.txt
pool_mode = transaction
default_pool_size = 2
max_client_conn = 500
```

One listener through each alias, other traffic from the same role through the transaction pool, and five notifications. The "other traffic" logs any notification its connections receive:

```js
// lab: other traffic through the transaction pool, as the same user, logging any notification it receives
import pg from 'pg';
const pool = new pg.Pool({ connectionString: process.env.DATABASE_URL, max: 6 });
pool.on('connect', (c) => c.on('notification', (n) =>
  console.log(new Date().toISOString().slice(11, 23), `busy client got channel=${n.channel} payload=${JSON.stringify(n.payload)}`)));
const end = Date.now() + Number(process.env.MS ?? 8000);
await Promise.all(Array.from({ length: 6 }, async () => { while (Date.now() < end) await pool.query('SELECT pg_sleep(0.05)'); }));
await pool.end();
```

```bash
podman run -d --name lab164pgb --network lab164net --ip 10.16.4.7 -v "$PWD/../pgb:/etc/pgbouncer:z" docker.io/library/lab152-pgbouncer:latest
RUN() { podman run -d --network lab164net -v "$PWD:/app:z" -w /app "$@"; }
RUN --name ltx   -e DATABASE_URL=postgres://shopnest_jobs:jobs_pw@10.16.4.7:6432/shopnest_dev     docker.io/library/node:22-alpine node src/listen.js email_jobs
RUN --name lsess -e DATABASE_URL=postgres://shopnest_jobs:jobs_pw@10.16.4.7:6432/shopnest_session docker.io/library/node:22-alpine node src/listen.js email_jobs
RUN --name busy  -e DATABASE_URL=postgres://shopnest_jobs:jobs_pw@10.16.4.7:6432/shopnest_dev     docker.io/library/node:22-alpine node src/busy.js
for i in 1 2 3 4 5; do podman exec lab164db psql -U postgres -d shopnest_dev -qc "NOTIFY email_jobs, 'job $i'"; sleep 1; done
podman logs ltx; podman logs lsess; podman logs busy
```

(`pgb/userlist.txt` holds the lab users' passwords, `"shopnest_jobs" "jobs_pw"`, one per line. The session listener and the "other traffic" were run in two separate rounds; the output is combined.)

```
--- via transaction pool:
listening on email_jobs as pid 663
--- via session alias:
listening on email_jobs as pid 664
16:06:56.350 channel=email_jobs payload="job 1" from pid 668
…
16:07:01.048 channel=email_jobs payload="job 5" from pid 677
--- other clients of the transaction pool:
16:07:32.257 busy client got channel=email_jobs payload="job 1"
…
16:07:38.348 busy client got channel=email_jobs payload="job 5"
```

**`LISTEN` through the transaction pool succeeded, with no error, and the listener never heard anything.** PgBouncer ran the `LISTEN` on a server connection and took the connection back at the end of the statement. The server connection stayed subscribed, and whichever client borrowed it next got the notifications: an unrelated request received another process's messages. With a payload that names a customer, that's a data leak between requests.

The rule from Lesson 15.2: listeners connect **directly** to PostgreSQL, or through the **session** alias (`shopnest_session`, `pool_mode=session`), where the client keeps its server connection. Sending (`pg_notify` after commit) works anywhere.

### 5.3 HAProxy's idle timeout

ShopNest's clients reach the primary through a local HAProxy (Lesson 14.5) with `timeout client 30m` and `timeout server 30m`. A listener on a quiet channel can be silent for longer than that (a seller's dashboard channel at 3 a.m., `product_changed` on a Sunday). The lab's HAProxy (`lab164/hap/haproxy.cfg`), with 10 seconds instead of 30 minutes:

```
global
    maxconn 1000
defaults
    mode tcp
    timeout connect 4s
    timeout client  10s      # Lesson 14.5 uses 30m; 10s to see it in the lab
    timeout server  10s
listen primary
    bind *:5000
    server db 10.16.4.5:5432
```

```bash
podman run -d --name lab164hap --network lab164net --ip 10.16.4.8 \
       -v "$PWD/hap:/usr/local/etc/haproxy:z" docker.io/library/haproxy:3.2
```

Three listeners through it, receiving nothing for 25 seconds, then one notification:

```js
// lab: a listener through HAProxy that receives nothing for a while. MODE = plain | keepalive | heartbeat
import pg from 'pg';
const mode = process.env.MODE ?? 'plain';
const t = () => new Date().toISOString().slice(11, 23);
const client = new pg.Client({ connectionString: process.env.DATABASE_URL,
  keepAlive: mode === 'keepalive', keepAliveInitialDelayMillis: 2000 });
client.on('error', (e) => console.log(t(), 'error event:', e.message));
client.on('end', () => console.log(t(), 'connection ended'));
client.on('notification', (n) => console.log(t(), 'got', n.payload));
await client.connect();
await client.query('LISTEN email_jobs');
console.log(t(), `listening (${mode})`);
if (mode === 'heartbeat') setInterval(() => client.query('SELECT 1').catch(() => {}), 5000);
```

```bash
for m in plain keepalive heartbeat; do
  podman run -d --name idle-$m --network lab164net -v "$PWD:/app:z" -w /app -e MODE=$m \
    -e DATABASE_URL=postgres://shopnest_jobs:jobs_pw@10.16.4.8:5000/shopnest_dev docker.io/library/node:22-alpine node src/idle-listener.js
done
sleep 25; podman exec lab164db psql -U postgres -d shopnest_dev -qc "NOTIFY email_jobs, 'job after 25 s of silence'"
```

```
--- plain
16:08:55.238 listening (plain)
16:09:05.241 error event: Connection terminated unexpectedly
--- keepalive
16:08:55.343 listening (keepalive)
16:09:05.351 error event: Connection terminated unexpectedly
--- heartbeat
16:08:55.539 listening (heartbeat)
16:09:20.588 got job after 25 s of silence
```

HAProxy closed the silent connections after exactly its timeout. **TCP keepalive didn't help**: keepalive probes carry no data, and HAProxy's timeouts count data. Only real traffic did: an application **heartbeat**, a `SELECT 1` more often than the proxy's timeout. `listener.js` sends one every minute; it also turns a dead connection into an error within a minute instead of at the next missed notification.

### 5.4 Replicas and failover

```sql
-- on a streaming replica (Lesson 14.3)
LISTEN email_jobs;
NOTIFY email_jobs;
```

```
ERROR:  cannot execute LISTEN during recovery
ERROR:  cannot execute NOTIFY during recovery
```

Notifications aren't in the WAL (section 4.3), so a replica has nothing to deliver, and refuses to pretend. Listeners connect to the **primary**: through HAProxy's write port (5000), not the replica port.

At a failover, every listener loses its connection, and notifications sent on the old primary in its last moments are gone. `listener.js` reconnects through HAProxy to the new primary (backing off while there is none, about 14 seconds in Lesson 14.5's test), listens again, and catches up from the tables. A notification is never the only record of anything, so nothing is lost but time.

---

## 6. Who can listen

There's no privilege on channels:

```sql
GRANT USAGE ON CHANNEL seller_orders TO shopnest_web;
```

```
ERROR:  syntax error at or near "seller_orders"
```

Any role that can connect to the database can `LISTEN` to any channel. The analysts' read-only role (Lesson 13.1) listening while the app sends a "helpful" payload:

```sql
-- as shopnest_app
SELECT pg_notify('seller_orders', json_build_object('seller_id', 7, 'order_id', 1,
                 'customer_email', 'c42@mail.test', 'total', 64.00)::text);
```

```
listening on seller_orders as pid 696        (shopnest_readonly)
16:08:07.084 channel=seller_orders payload="{\"seller_id\" : 7, \"order_id\" : 1, \"customer_email\" : \"c42@mail.test\", \"total\" : 64.00}"
```

Row-level security, column grants, the API's checks: none of them apply to a payload. ShopNest's rule: **payloads carry ids only**, and a listener that needs the data reads it with its own privileges. Even ids say something (how many orders seller 7 gets an hour); if that matters, `CONNECT` on the database is the only gate.

---

## 7. A full queue stops checkout

Notifications wait in a queue until **every** listening session has read them. A listener that doesn't read holds back the queue for everybody. What doesn't read? A listener **inside a transaction** (section 3.2): a worker that uses its listening connection for a long job, or a forgotten `BEGIN`.

The queue is 8 GB by default (`max_notify_queue_pages = 1048576` pages, PostgreSQL 17+). To fill it in the lab, it was cut to 64 pages (512 kB; needs a restart):

```sql
ALTER SYSTEM SET max_notify_queue_pages = 64;     -- lab only; then restart
```

A listener that starts a transaction and sits in it, as `shopnest_jobs`, with `-e HOLD_MS=25000`:

```js
// lab: a listener that opens a transaction and sits in it (like a worker doing a long job on its LISTEN connection)
import pg from 'pg';
const c = new pg.Client({ connectionString: process.env.DATABASE_URL, application_name: 'slow-listener' });
await c.connect();
let n = 0;
c.on('notification', () => { n++; });
await c.query('LISTEN email_jobs');
await c.query('BEGIN');
await c.query('SELECT 1');
console.log(new Date().toISOString().slice(11, 23), 'in a transaction, holding the queue');
await new Promise((r) => setTimeout(r, Number(process.env.HOLD_MS ?? 20000)));
await c.query('COMMIT');
console.log(new Date().toISOString().slice(11, 23), 'committed; received so far', n);
await new Promise((r) => setTimeout(r, 2000));
console.log(new Date().toISOString().slice(11, 23), 'received after commit', n);
await c.end();
```

Meanwhile, notifications with 900-byte payloads, then an ordinary order:

```sql
DO $$ BEGIN FOR i IN 1..300 LOOP PERFORM pg_notify('email_jobs', i || ':' || repeat('x', 900)); COMMIT; END LOOP; END $$;
SELECT round(pg_notification_queue_usage()::numeric, 3) AS usage_after_300;
DO $$ BEGIN FOR i IN 301..2000 LOOP PERFORM pg_notify('email_jobs', i || ':' || repeat('x', 900)); COMMIT; END LOOP; END $$;
BEGIN; INSERT INTO shop.orders (seller_id, customer_id) VALUES (1, 1); SELECT pg_notify('email_jobs', 'order placed'); COMMIT;
SELECT count(*) AS orders FROM shop.orders;
```

```
WARNING:  NOTIFY queue is 50% full
DETAIL:  The server process with PID 31 is among those with the oldest transactions.
HINT:  The NOTIFY queue cannot be emptied until that process ends its current transaction.
 usage_after_300
-----------------
           0.578

ERROR:  too many notifications in the NOTIFY queue
CONTEXT:  PL/pgSQL function inline_code_block line 1 at COMMIT

BEGIN
INSERT 0 1
ERROR:  too many notifications in the NOTIFY queue
 orders
--------
      0
```

The stuck listener's own log:

```
16:00:26.263 in a transaction, holding the queue
16:00:51.286 committed; received so far 512
```

**The order's `COMMIT` failed.** A transaction that notifies can't commit when its notifications don't fit, so it rolls back: with a trigger that notifies inside checkout, one stuck listener stops every checkout. (Section 4.3's design notifies after `COMMIT`: the order would have been saved and only the doorbell lost.) The stuck listener got its 512 notifications when it finally committed; nobody got the ones that didn't fit.

The defences, in order:

- **Never run work in the listening session.** `listener.js` uses its connection only for `LISTEN` and the heartbeat; work goes through the pool.
- **Lesson 15.1's `idle_in_transaction_session_timeout = 5min`** ends a forgotten `BEGIN`, and Lesson 15.3's `PostgresLongTransaction` alert fires before that.
- **Watch the queue.** `SELECT pg_notification_queue_usage()` (0 to 1) belongs in the workers' health report and in monitoring; the server log's `NOTIFY queue is 50% full` warning names the PID to look at.
- **Notify after `COMMIT`**, so a full queue costs doorbells, not orders.

At 8 GB the queue takes a long time to fill, which is the danger: a listener stuck for a weekend, at ShopNest's rate, could do it, and the first symptom would be failed checkouts on Monday.

---

## 8. Sellers' live dashboards

### 8.1 One connection per dashboard?

Each open dashboard could keep its own database connection and `LISTEN`. With 150 dashboards:

```js
// lab: the naive design, one LISTEN connection per open dashboard
for (let i = 1; i <= 150; i++) {
  const c = new pg.Client({ connectionString: process.env.DATABASE_URL, application_name: 'dashboard-' + i });
  try { await c.connect(); await c.query('LISTEN seller_orders'); clients.push(c); }
  catch (err) { console.log(`dashboard ${i}: ${err.message}`); break; }
}
```

```
dashboard 93: remaining connection slots are reserved for roles with the SUPERUSER attribute
92 dashboards listening, one connection each
```

At **92** the server was out of connections (`max_connections = 100`, 3 reserved for superusers, a few in use). Checkout would have failed next. Lesson 15.1's `max_connections = 200` only moves the wall.

### 8.2 One listener per process, Server-Sent Events to the browsers

Each API process holds **one** listening connection and passes events on to the dashboards connected to it, over **Server-Sent Events** (SSE): a plain HTTP response that stays open and receives `event:`/`data:` lines, which browsers read with `new EventSource(url)` and reconnect automatically.

```js
// src/dashboard.js (Lesson 16.4): live "new order" events for sellers' dashboards, over Server-Sent Events.
// One LISTEN connection per API process, however many dashboards are open.
import { createListener } from './listener.js';

const streams = new Map();        // seller_id → Set of open responses

export function startDashboardListener() {
  return createListener({
    connectionString: process.env.LISTEN_URL,          // direct to the primary, or PgBouncer's session alias
    channels: ['seller_orders'],
    name: 'dashboard-listener',
    onNotification: (n) => {
      let msg;
      try { msg = JSON.parse(n.payload); } catch { return; }
      const set = streams.get(msg.seller_id);
      if (!set) return;                                 // nobody from this seller is watching
      const data = JSON.stringify(msg);
      for (const res of set) res.write(`event: order\ndata: ${data}\n\n`);
    },
    onConnect: () => {                                  // events may have been missed: tell the dashboards to reload
      for (const set of streams.values()) for (const res of set) res.write('event: resync\ndata: {}\n\n');
    },
  });
}

// GET /seller/orders/stream. sellerId comes from the authenticated session (Lesson 16.1), never from the URL.
export function orderStream(req, res) {
  const sellerId = req.sellerId;
  res.set({ 'Content-Type': 'text/event-stream', 'Cache-Control': 'no-cache', Connection: 'keep-alive' });
  res.flushHeaders();
  if (!streams.has(sellerId)) streams.set(sellerId, new Set());
  streams.get(sellerId).add(res);
  const ping = setInterval(() => res.write(': ping\n\n'), 25_000);     // proxies drop silent streams too
  req.on('close', () => {
    clearInterval(ping);
    streams.get(sellerId)?.delete(res);
  });
}
```

In `src/server.js`:

```js
import { startDashboardListener, orderStream } from './dashboard.js';

app.get('/seller/orders/stream', requireSeller, orderStream);    // requireSeller: the seller's session, as for every seller route
startDashboardListener();
```

- **The event carries ids.** The dashboard reacts by fetching `GET /seller/orders/:id` through the normal API, with RLS (Lesson 13.2) checking that it's this seller's order. The SSE stream never carries order data a seller couldn't fetch anyway.
- **`resync` after a reconnect.** Events sent while the listener was down are lost (section 3.5), so the dashboards reload their order list once.
- **The seller comes from the session, never from the URL or a header**: otherwise anyone could watch any seller's orders. (The lab's server took it from an `X-Seller-Id` header, to keep the test simple; never do that in production.)

The lab: 500 dashboards (10 for each of 50 sellers), 300 orders in 30 seconds, and halfway through, the dashboard listener's backend terminated. The load script, after each checkout-like transaction, rings both doorbells:

```js
// src/load.js (lab): ORDERS orders over SECONDS seconds at random (Poisson) intervals, like checkout:
// order + email job in one transaction, then the doorbells after COMMIT.
const order = await withTransaction({ sellerId }, async (db) => {
  const { rows: [o] } = await db.query(
    'INSERT INTO shop.orders (seller_id, customer_id, total_amount) VALUES ($1, $2, $3) RETURNING id, seller_id', [sellerId, customerId, 25]);
  await db.query(`INSERT INTO shop.email_jobs (order_id, kind) VALUES ($1, 'order_confirmation')`, [o.id]);
  return o;
});
notifyAfterCommit('email_jobs');
notifyAfterCommit('seller_orders', JSON.stringify({ seller_id: order.seller_id, order_id: order.id,
                                                    ...(process.env.LAB_TS ? { ts: Date.now() } : {}) }));   // ts: lab only
```

```
500 dashboards: 3000 order events, 500 resyncs; delay after commit p50=2 ms p95=7 ms max=30 ms
```

```
dashboard-listener: listening on seller_orders
database connections: 6
dashboard-listener: connection error: terminating connection due to administrator command
dashboard-listener: connection error: Connection terminated unexpectedly
dashboard-listener: listening on seller_orders
database connections: 12
```

Every order reached all 10 of its seller's dashboards (**3,000 events**), **7 ms** after commit at the 95th percentile, and each dashboard got one `resync` when the listener came back. The database saw a handful of connections (the API's pool, the load script's, the listener), not 500.

With four API servers (Lesson 15.2's layout), that's four listening connections for all dashboards. Each process sees every seller's events and drops those it has no stream for: a `Map` lookup per event, fine at ShopNest's scale. At much larger scale, one channel per seller group is the next step; one channel *per seller* means a `LISTEN` per seller per process.

---

## 9. Product changes and the embedding worker

### 9.1 A statement-level trigger

Lesson 16.3's worker polls for changed products every minute. Products change from many places (the seller dashboard, CSV imports, back-office scripts), so here a **trigger** is the right place to ring: no code path can forget it. Row-level or statement-level? A bulk edit of 2,000 products, with a listener counting:

```sql
CREATE TRIGGER products_changed_row AFTER UPDATE OF name, description ON shop.products
  FOR EACH ROW EXECUTE FUNCTION shop.notify_product_changed_row();      -- pg_notify('product_changed', NEW.id::text)
UPDATE shop.products SET description = description || ' ' WHERE id <= 2000;
-- then the same with
CREATE TRIGGER products_changed AFTER UPDATE OF name, description ON shop.products
  FOR EACH STATEMENT EXECUTE FUNCTION shop.notify_product_changed_stmt(); -- pg_notify('product_changed', '')
```

| Trigger | Notifications for one 2,000-row `UPDATE` | `UPDATE` time |
|---|---|---|
| None | 0 | 20 ms |
| `FOR EACH ROW`, payload = id | **2,000** | 26 ms |
| `FOR EACH STATEMENT`, empty payload | **1** | 22 ms |

The worker doesn't need the ids: Lesson 16.3's staleness check (the content hash) finds exactly what changed. One notification per statement is enough.

Two details:

- **`UPDATE OF name, description`.** Checkout updates `products.stock` in every order (Lesson 16.1). Without the column list, every checkout would fire the trigger and notify **inside its transaction**, section 4.2's 155-commits-a-second ceiling. With it, `UPDATE shop.products SET stock = stock - 1` rang nothing.
- **This trigger does notify inside the transaction**, so product edits do queue behind each other at commit. They're rare compared with checkouts; if an import of 50,000 single-row transactions ever matters, it should be one transaction (Lesson 12.4's batching) or ring once at the end.

Firing doesn't check `EXECUTE` on the trigger function: `shopnest_web` has none (Lesson 13.1's revoked default) and its updates still rang.

### 9.2 The embedding worker, woken

In Lesson 16.3's `src/embed-worker.js`, the polling loop at the end becomes:

```js
// src/embed-worker.js (Lesson 16.3), wake-up for Lesson 16.4: replaces the 60-second polling loop
import { createListener } from './listener.js';

let timer = null, running = false, pending = false;
function schedule() {                         // a burst of notifications → one run, 2 s after the first
  if (!timer) timer = setTimeout(run, 2000);
}
async function run() {
  timer = null;
  if (running) { pending = true; return; }    // a run is in progress: go round once more when it ends
  running = true;
  try {
    do { pending = false; const n = await runOnce(); if (n) console.log(`embedded ${n} products`); } while (pending);
  } finally { running = false; }
}

createListener({
  connectionString: process.env.LISTEN_URL ?? process.env.DATABASE_URL,
  channels: ['product_changed'], name: 'embed-worker',
  onNotification: schedule,
  onConnect: schedule,                         // catch up after (re)connecting
});
setInterval(schedule, 10 * 60_000);            // fallback
```

Tested with `runOnce()` replaced by a 1.5-second stub (the lab has no embedding model) and an import of 2,000 products in 50 transactions over 3.7 seconds:

```
embed-worker: listening on product_changed
16:18:53.226 runOnce: embedding what changed…        ← onConnect: catch up at startup
16:18:56.212 notifications so far: 14
16:18:57.295 runOnce: embedding what changed…
16:18:59.310 runOnce: embedding what changed…
16:19:01.212 notifications so far: 50
```

50 notifications, **2 runs**. The 2-second debounce gathers a burst; the `pending` flag makes sure products committed during a run are picked up by one more run, not left for the 10-minute fallback.

---

## 10. `migrations/029_notifications.sql`

```sql
-- migrations/029_notifications.sql
-- Doorbells: NOTIFY channels for workers and dashboards (Lesson 16.4). Run as shopnest_app.
--
-- ShopNest's channels. A notification says "look", never "here is the data": the tables are the truth,
-- and anyone who can connect can LISTEN to any channel (section 6), so payloads carry ids only.
--   channel          payload                              sent by                              heard by
--   email_jobs       ''                                   the API, after checkout's COMMIT     email workers (Lesson 11.3's queue)
--   seller_orders    {"seller_id": …, "order_id": …}       the API, after checkout's COMMIT     sellers' dashboards (SSE)
--   product_changed  ''                                   the trigger below                    the embedding worker (Lesson 16.3)

-- Checkout (shopnest_web) now enqueues the confirmation email in its own transaction (section 4.4).
-- ON CONFLICT (order_id) WHERE kind = … reads those two columns: SELECT on them, nothing else.
GRANT INSERT ON shop.email_jobs TO shopnest_web;
GRANT SELECT (order_id, kind) ON shop.email_jobs TO shopnest_web;

-- One notification per statement, not per row: a 5,000-row import rings once (section 9.1).
-- Only name and description: stock changes at every checkout and doesn't change the embedding.
CREATE FUNCTION shop.notify_product_changed() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog, pg_temp
AS $$
BEGIN
    PERFORM pg_notify('product_changed', '');
    RETURN NULL;
END;
$$;
CREATE TRIGGER products_notify_changed
    AFTER INSERT OR UPDATE OF name, description ON shop.products
    FOR EACH STATEMENT EXECUTE FUNCTION shop.notify_product_changed();
```

```bash
podman exec -i -e PGPASSWORD=app_pw lab164db psql -h localhost -U shopnest_app -d shopnest_dev \
  -v ON_ERROR_STOP=1 -1 < migrations/029_notifications.sql
```

A check after applying it, with a listener on `product_changed`:

```sql
INSERT INTO shop.products (seller_id, sku, name, price) SELECT 1, 'NEW-' || g, 'New ' || g, 9 FROM generate_series(1, 100) g;
UPDATE shop.products SET stock = stock - 1 WHERE id = 1;
UPDATE shop.products SET name = name WHERE id = 2;
```

```
16:19:36.202 channel=product_changed payload="" from pid 1003
16:19:36.228 channel=product_changed payload="" from pid 1003
```

One for the 100-row insert, none for the stock change, one for the name change.

Where the pieces connect, with Lesson 15.2's layout:

```
 API process (×4)                                   jobs host
 ┌──────────────────────────────────────┐          ┌───────────────────────────────────────┐
 │ pool ──► HAProxy :5000 ──► PgBouncer │          │ email workers, embed worker            │
 │   checkout: COMMIT, then pg_notify   │          │   pool ──► PgBouncer shopnest_session  │
 │ dashboard listener ──► HAProxy :5000 │          │   listener ──► shopnest_session        │
 │   ──► PgBouncer shopnest_session     │          │     (session mode: keeps its server    │
 │ SSE ──► sellers' browsers            │          │      connection; heartbeat every 60 s) │
 └──────────────────────────────────────┘          └───────────────────────────────────────┘
```

Each listener permanently holds one of `shopnest_session`'s server connections (Lesson 15.2: `pool_size=10`): four API processes and three workers use seven. Count them when sizing that pool.

### 10.1 Clean up the lab

```bash
podman rm -f -v lab164db lab164pgb lab164hap
podman network rm lab164net
```

---

## 11. Polling, `NOTIFY`, logical decoding or a broker?

| Tool | Latency | Lost messages | Good for |
|---|---|---|---|
| **Polling a table** (Lesson 11.3) | The poll interval | None: the table is the queue | Anything; the baseline and the fallback |
| **`LISTEN`/`NOTIFY` + a table** (this lesson) | Milliseconds | Doorbells can be lost; the table can't | Waking workers and dashboards inside one PostgreSQL |
| **Logical decoding** (Lesson 14.4's CDC) | Milliseconds to seconds | None: a replication slot keeps WAL until it's read | Streaming every change to other systems (search, analytics) |
| **A message broker** (RabbitMQ, Kafka, Redis streams, a cloud queue) | Milliseconds | Depends on its configuration | Many consumers, other services, fan-out across systems; another system to run |

ShopNest's jobs stay in PostgreSQL tables because enqueueing happens in the same transaction as the order (section 4.4): a broker can't join a PostgreSQL transaction, so "order committed, message not sent" (or the reverse) needs an outbox table anyway. `NOTIFY` is how that table gets noticed quickly. When another *system* needs the events, Lesson 14.4's logical decoding reads them from the WAL without anyone remembering to send them.

---

## 12. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Treating `NOTIFY` as the queue | Work lost whenever no worker is listening, connected, or alive | The table is the queue; `NOTIFY` only wakes the worker; a fallback poll |
| `NOTIFY` (or a notifying trigger) inside a busy transaction | Commits serialized: 4,250 → 155 a second, latency 413 ms | Notify after `COMMIT`, in its own statement (0 WAL, no flush) |
| A listener without reconnect | After one disconnect, silence: 139 emails waited up to 29 s | `listener.js`: reconnect with backoff, re-`LISTEN`, catch up in `onConnect` |
| No `'error'` handler on the listening client | The process crashes at the first network error | Handle `'error'` and `'end'` |
| `LISTEN` through PgBouncer's transaction pool | No error, no notifications; other clients get them | Direct connection or the session-mode alias |
| A listener through HAProxy without traffic | Cut after `timeout client/server` (30 min); TCP keepalive doesn't help | A heartbeat query more often than the timeout |
| `LISTEN` on a replica | `cannot execute LISTEN during recovery` | Listeners connect to the primary (the write port) |
| Doing work in a transaction on the listening connection | Queue fills; at 100% notifying commits fail, with a trigger checkout fails | Only `LISTEN` and heartbeats on that connection; `idle_in_transaction_session_timeout`; watch `pg_notification_queue_usage()` |
| Data in payloads | Anyone who can connect reads it; 8,000-byte limit | Ids only; read the data with the listener's own privileges |
| One `LISTEN` connection per browser | Out of connections at 92 dashboards | One listener per process, fan out with SSE or WebSockets |
| Row-level notifying trigger on bulk changes | 2,000 notifications for one statement | `FOR EACH STATEMENT`, empty payload, catch up from the table |
| Trigger on any `UPDATE` of a hot table | Every checkout notifies inside its transaction | `UPDATE OF` the columns that matter |
| Unquoted mixed-case channel names | `NOTIFY Orders` and `pg_notify('Orders')` reach different channels | Lower-case channel names |
| Assuming a notification means "exactly this job is waiting" | Errors when another worker already took it | Drain the queue; treat the notification as "maybe something" |

---

## 13. Exercises

**Q1.** Lesson 11.3's failed jobs retry with `run_after = now() + 2^attempts minutes`. Nobody notifies when that time comes. With the worker of section 4.5, how long can a retry be late, and what would you change if retries must start within 5 seconds of `run_after`?

**Q2.** The email provider is down for 20 minutes during a sale. What does the worker of section 4.5 do with each notification during those 20 minutes? Is anything wrong with that, and what would you add?

**Q3.** Write the SQL for a health check that the email worker can run every minute and that fails (for the orchestrator to restart the process) when something is wrong with notifications on the database side. What can SQL see, and what can't it?

**Q4.** The marketing team wants a public "live sales ticker" on the home page: "Someone in Dhaka just bought a Rustic Teak Wooden Toy". Design it with what this lesson built: which channel, what payload, what the browser gets, and what must never be in it.

**Q5.** A colleague proposes to replace `email_jobs` entirely: checkout calls `pg_notify('send_email', <order JSON>)`, and the worker sends the email when the notification arrives. List every situation in this lesson where a customer would then get no email, and one where they'd get it twice.

**Q6.** The API runs 40 processes instead of 4, and each opens one dashboard listener. What does that do to PgBouncer's `shopnest_session` pool from Lesson 15.2 (`pool_size=10`), and what are two ways out?

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** A retry becomes due silently: only the fallback poll finds it, so it can be up to `POLL_MS` (30 s) late, plus the drain time. Options, from simplest:

- Poll more often: `POLL_MS = 5000` costs one cheap claim query every 5 s per worker (17,280 a day), still far fewer than section 4.1's 1-second polling, and only needed for retries.
- Schedule a wake-up: after each drain, ask for the earliest future `run_after` and set a timer for it:

```sql
SELECT min(run_after) AS next_due FROM shop.email_jobs WHERE status = 'pending' AND run_after > now();
```

```js
const { rows: [r] } = await pool.query(NEXT_DUE);
if (r.next_due) { clearTimeout(dueTimer); dueTimer = setTimeout(drain, Math.max(0, new Date(r.next_due) - Date.now())); }
```

`email_jobs_pending_idx (run_after, id) WHERE status = 'pending'` answers it with one index probe. Keep the fallback poll anyway.

**A2.** Every notification starts a drain; each claim takes up to 10 jobs, each send fails, and Lesson 11.3's failure `UPDATE` sets `run_after = now() + 2^attempts minutes`. So the worker behaves correctly: jobs back off. What's wrong is the waste: every new order wakes the worker to try (and fail) its job at once, hammering a provider that's down, and logs fill with errors. Add a **circuit breaker** in the worker: after N consecutive provider failures, stop claiming for a minute (ignore notifications, keep the fallback timer), then try one job; resume when it succeeds. Jobs wait safely in the table meanwhile; that's the point of the table.

**A3.**

```sql
SELECT pg_notification_queue_usage() < 0.1 AS queue_ok,                                  -- section 7
       EXISTS (SELECT 1 FROM pg_stat_activity
               WHERE application_name LIKE 'email-worker-%' AND state = 'idle') AS some_listener_idle,
       NOT EXISTS (SELECT 1 FROM pg_stat_activity
                   WHERE state LIKE 'idle in transaction%' AND state_change < now() - interval '1 minute') AS no_stuck_tx,
       coalesce(extract(epoch FROM now() - min(created_at)), 0) < 120 AS oldest_pending_ok
FROM   shop.email_jobs WHERE status = 'pending' AND run_after <= now();
```

SQL can see the queue usage, sessions idle in a transaction (the thing that blocks the queue), whether listener sessions exist (by `application_name`), and, most importantly, the **outcome**: how old the oldest due job is. That last check catches everything, including causes SQL can't see. SQL can't see *which channels* other sessions listen to (`pg_listening_channels()` is per session), or whether a listener's process is actually handling its notifications. The worker should also run `SELECT 1` on its own listening connection as part of the check: if that fails, its listener is dead.

**A4.** Channel `public_sales`, sent after checkout's `COMMIT` (for a sample, say one order in ten) with the **product id and the city only**: `{"product_id": 1234, "city": "Dhaka"}`. The API process's listener (as in section 8.2, but one stream for everyone) looks up the product's public name through the storefront's rules (published, not deleted, Lesson 13.2) and sends the browser `{"text": "Someone in Dhaka just bought a Rustic Teak Wooden Toy"}`. Never in the payload or the event: customer names, emails, addresses, order ids, prices paid (discounts can identify customers), exact times. Remember section 6: whatever is in the payload is readable by every role that can connect. Rate-limit the stream (one event every few seconds per browser) and send nothing for products of sellers who opted out.

**A5.** No email when:

- no worker is listening at the moment of commit: deploy, restart, crash (section 3.5);
- the listener's connection was dead: killed, failover, network (5.1, 5.4), or cut by HAProxy's idle timeout (5.3);
- the worker listens through PgBouncer's transaction pool: no error, no notifications, and another client gets the order JSON (5.2);
- the queue is full, so the checkout's notification fails, and with it, if sent inside the transaction, **the order** (7);
- the worker receives it and crashes before sending; nothing retries, because there's no record;
- the email provider fails: no retry, no backoff (Lesson 11.3's `attempts`, `run_after`);
- the order JSON is over 8,000 bytes (a large cart): `payload string too long`.

Twice: with three workers listening (4.6), **every** worker receives every notification. Without `SKIP LOCKED` on a table, each of them sends the email: three copies. (And the order JSON is readable by any role that can connect: section 6.)

**A6.** 40 listeners, each holding a session-mode server connection permanently, plus the three workers: 43 connections for a pool of 10. In session mode a client keeps its server connection for as long as it's connected, so the eleventh listener waits for a free one forever (PgBouncer's `query_wait_timeout` errors it out after 2 minutes), and the jobs host's session work (advisory locks, migrations) queues behind them. Ways out:

1. Give listeners their own alias and pool, e.g. `shopnest_listen = … pool_mode=session pool_size=60`, sized for processes × listeners, and count those connections in `max_connections` (Lesson 15.1). Listeners are idle connections: cheap for PostgreSQL, but each is a backend.
2. Connect listeners **directly** to PostgreSQL through HAProxy's write port (no PgBouncer: they don't need pooling, they're one long session each), and keep `shopnest_session` for the jobs host.
3. Fewer listeners: one small "events" service listens and fans out to the 40 API processes (over Redis pub/sub, or SSE from that service directly), or only processes that serve dashboards listen.

</details>

---

## Summary

- **`LISTEN`/`NOTIFY`** delivers a channel name and a payload (under 8,000 bytes) to sessions listening **at commit time**: nothing after `ROLLBACK`, duplicates within a transaction merged, nothing stored, nothing replicated, no privileges. Use `pg_notify()` for computed values and lower-case channel names.
- **The doorbell pattern**: the work stays in a table (Lesson 11.3's `email_jobs`, created in checkout's transaction); a notification only says "look"; the worker drains the queue on every notification, after every reconnect, and on a slow fallback poll. Email delay went from **p95 852 ms** (polling every second) to **58 ms**; three listening workers sent every email once.
- **A notifying transaction commits alone.** Insert + `NOTIFY` in one transaction capped commits at **~155/s** (1 / one WAL flush) with 413 ms latency, against 4,250/s without. A transaction that only notifies writes **no WAL**: notifying **after `COMMIT`** gave 4,889/s.
- Notifications disappear when the listener's **connection dies** (139 emails waited up to 29 s with a naive listener; none with `listener.js`), through **PgBouncer's transaction pool** (silently, delivered to other clients), after **HAProxy's idle timeout** (TCP keepalive didn't help; a heartbeat query did), and on **replicas** (`cannot execute LISTEN during recovery`).
- A listener **stuck in a transaction** fills the queue; at 100% a notifying `COMMIT` fails: an order was **rolled back**. Keep work off the listening connection, keep 15.1's `idle_in_transaction_session_timeout`, watch `pg_notification_queue_usage()`.
- Any role can listen to any channel: the analysts' role read a customer's email. **Ids only** in payloads.
- Sellers' dashboards: one listener per API process and **Server-Sent Events** delivered 3,000 events to 500 dashboards, **p95 7 ms**, where one connection per dashboard ran out at 92.
- **Migration 029**: a `FOR EACH STATEMENT` trigger, `UPDATE OF name, description` (not `stock`), rings `product_changed` once per statement (2,000 → 1); the embedding worker debounces a burst of 50 into 2 runs.

**Next:** [Lesson 16.5: Time-Series & Analytics](5_timeseries_and_analytics.md). The sellers' dashboards now show new orders live; next they want charts: clicks, views and sales per hour over months, from a clickstream that grows by millions of rows a day. TimescaleDB's hypertables and continuous aggregates, and when Citus's distributed tables are the next step.
