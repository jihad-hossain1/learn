# Lesson 11.3: Locking

> **Level:** Advanced · **Time:** about 85 minutes · **Needs:** Lessons 3.2 (foreign keys), 7.1 (transactions, side effects), 8.2 (`SKIP LOCKED` preview), 11.1 (MVCC), 11.2 (isolation levels)

## What you'll learn

1. The two kinds of locks in PostgreSQL: **row locks** (stored on the tuple itself) and **table-level locks** (in shared memory, visible in `pg_locks`)
2. The four row lock modes, **`FOR UPDATE`**, **`FOR NO KEY UPDATE`**, **`FOR SHARE`** and **`FOR KEY SHARE`**, and why foreign keys use the weakest one
3. Controlling waits with **`NOWAIT`**, **`lock_timeout`** and **`SKIP LOCKED`**
4. The eight table lock modes, which commands take which, and the **lock queue** that lets one `ALTER TABLE` freeze your whole shop
5. Finding who blocks whom with **`pg_locks`** and **`pg_blocking_pids()`**
6. Building a correct, parallel **job queue** for order emails with `FOR UPDATE SKIP LOCKED`, including retries and crashed workers

> 🆕 This lesson adds **migration 017** (`shop.email_jobs`, section 0). Add `shop.email_jobs` to the `TRUNCATE` line in `seeds/001_seed_core.sql` (it references `orders`) so `./seeds/reset.sh` keeps working.

---

## 0. Setup: migration 017

Create `migrations/017_email_jobs.sql`:

```sql
-- migrations/017_email_jobs.sql
-- A job queue for transactional emails, processed by background workers (Lesson 11.3).
CREATE TABLE shop.email_jobs (
    id         bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    order_id   bigint      NOT NULL REFERENCES shop.orders (id) ON DELETE CASCADE,
    kind       text        NOT NULL
               CONSTRAINT email_jobs_kind_chk
               CHECK (kind IN ('order_confirmation', 'shipping_update', 'payment_failed')),
    status     text        NOT NULL DEFAULT 'pending'
               CONSTRAINT email_jobs_status_chk
               CHECK (status IN ('pending', 'processing', 'sent', 'failed')),
    attempts   int         NOT NULL DEFAULT 0,
    run_after  timestamptz NOT NULL DEFAULT now(),
    locked_at  timestamptz,
    locked_by  text,
    last_error text,
    sent_at    timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);

-- Workers only ever look for pending jobs that are due, oldest first
CREATE INDEX email_jobs_pending_idx
    ON shop.email_jobs (run_after, id)
    WHERE status = 'pending';

-- One confirmation email per order, even if the checkout code enqueues it twice
CREATE UNIQUE INDEX email_jobs_one_confirmation_key
    ON shop.email_jobs (order_id)
    WHERE kind = 'order_confirmation';
```

Apply it, then update the seed's `TRUNCATE` line and reset:

```bash
psql -h localhost -U shopnest_app -d shopnest_dev \
     -v ON_ERROR_STOP=1 -1 -f migrations/017_email_jobs.sql
./seeds/reset.sh
```

Jobs are operational data, not seed data, so enqueue them by hand. Every non-cancelled order gets a confirmation email:

```sql
INSERT INTO shop.email_jobs (order_id, kind, run_after)
SELECT id, 'order_confirmation', placed_at
FROM   shop.orders
WHERE  status <> 'cancelled'
ORDER  BY id;
-- INSERT 0 11
```

To reset the queue between experiments, run `TRUNCATE shop.email_jobs RESTART IDENTITY;` and the `INSERT` again.

> 💡 `email_jobs_one_confirmation_key` makes enqueueing **idempotent**. A second insert for the same order fails with `23505`, or does nothing with `ON CONFLICT (order_id) WHERE kind = 'order_confirmation' DO NOTHING` (`INSERT 0 0`). The `WHERE` must match the partial index (Lesson 7.2).

---

## 1. The ShopNest problem

ShopNest runs **two** email workers so confirmations go out quickly on sale days. Each worker loops:

```sql
BEGIN;
SELECT id FROM shop.email_jobs
WHERE  status = 'pending' AND run_after <= now()
ORDER  BY run_after, id
LIMIT  1;                                   -- → job 1
-- … send the email …
UPDATE shop.email_jobs
SET    status = 'processing', locked_by = 'w1', locked_at = now(), attempts = attempts + 1
WHERE  id = 1;
COMMIT;
```

The two workers started 0.1 s apart:

```
[w1] w1 picked job 1
[w1] UPDATE 1
[w2] w2 picked job 1
[w2] UPDATE 1
```

```
 id |   status   | locked_by | attempts
----+------------+-----------+----------
  1 | processing | w2        |        2
  2 | pending    |           |        0
```

Both workers picked **job 1**. `attempts = 2` gives it away: Rahim got **two** confirmation emails for one order, and job 2 waited. It's the same read-then-write gap as the oversold lamp in Lesson 11.2, and plain `SELECT` never locks anything (Lesson 11.1). We need a **lock**.

---

## 2. Two kinds of locks

| | Row-level locks | Table-level locks |
|---|---|---|
| **Protects** | Individual rows | A whole table (or index, sequence…) |
| **Taken by** | `UPDATE`, `DELETE`, `SELECT ... FOR UPDATE/SHARE`, foreign-key checks | **Every** statement: even `SELECT` takes a (weak) table lock |
| **Stored in** | The tuple's **`xmax`** on disk (Lesson 11.1), so there's no limit on how many rows you lock | Shared memory, listed in **`pg_locks`** |
| **Released** | At `COMMIT` / `ROLLBACK` | At `COMMIT` / `ROLLBACK` |

There's **no "unlock" statement**. Every lock is held until the transaction ends, which is why short transactions matter so much.

---

## 3. Row locks

### 3.1 `SELECT ... FOR UPDATE`

`FOR UPDATE` reads rows **and** locks them, as if you were about to update them:

```sql
BEGIN;
SELECT id FROM shop.products WHERE sku = 'LGT-LMP-DSK' FOR UPDATE;

SELECT ctid, xmin, xmax FROM shop.products WHERE sku = 'LGT-LMP-DSK';
```

```
  ctid  |  xmin  |  xmax
--------+--------+--------
 (0,32) | 102953 | 103085
```

Nothing was updated, yet `xmax` is set. Here `103085` is **our** XID, written on the tuple as a **lock marker** (a flag in the tuple header says "lock only, not a delete"). This is why PostgreSQL can lock millions of rows without running out of memory: the lock lives on the row itself.

Any other transaction that tries to `UPDATE`, `DELETE` or `SELECT ... FOR UPDATE` this row now waits, exactly like Session C in Lesson 11.1. Plain `SELECT`s are **not** affected.

> 🔍 Superusers can list locked rows with the `pgrowlocks` contrib extension: `CREATE EXTENSION pgrowlocks; SELECT * FROM pgrowlocks('shop.products');`. It reads the whole table, so keep it for dev.

### 3.2 The four row lock modes

| Mode | Taken by | Means |
|---|---|---|
| `FOR UPDATE` | `DELETE`; `UPDATE` that changes a **key column** (one with a unique index); `SELECT ... FOR UPDATE` | "I may delete this row or change its identity" |
| `FOR NO KEY UPDATE` | `UPDATE` that **doesn't** change key columns (most updates); `SELECT ... FOR NO KEY UPDATE` | "I'll change this row, but not its key" |
| `FOR SHARE` | `SELECT ... FOR SHARE` | "Nobody may change this row while I read it" |
| `FOR KEY SHARE` | **Foreign-key checks** (insert/update of a child row); `SELECT ... FOR KEY SHARE` | "Nobody may delete this row or change its key" |

Which modes conflict (✋ = must wait):

| Requested ↓ / held → | `FOR KEY SHARE` | `FOR SHARE` | `FOR NO KEY UPDATE` | `FOR UPDATE` |
|---|---|---|---|---|
| `FOR KEY SHARE` | | | | ✋ |
| `FOR SHARE` | | | ✋ | ✋ |
| `FOR NO KEY UPDATE` | | ✋ | ✋ | ✋ |
| `FOR UPDATE` | ✋ | ✋ | ✋ | ✋ |

### 3.3 Why foreign keys use `FOR KEY SHARE`

When you insert an `order_items` row, PostgreSQL must be sure the referenced product **still exists** at commit time, so the FK check locks the product row in `FOR KEY SHARE` mode. Now picture a sale: one transaction decrements the Desk Lamp's stock while another adds a Desk Lamp to an order.

**Test 1.** Session A runs a normal stock update and keeps the transaction open. Session B inserts an order line for the same product:

```sql
-- Session A
BEGIN;
UPDATE shop.products SET stock = stock - 1 WHERE sku = 'LGT-LMP-DSK';   -- FOR NO KEY UPDATE

-- Session B
BEGIN;
INSERT INTO shop.order_items (order_id, product_id, quantity, unit_price)
SELECT 11, id, 1, price FROM shop.products WHERE sku = 'LGT-LMP-DSK';   -- FK check: FOR KEY SHARE
```

```
INSERT 0 1
Time: 1.206 ms
```

**No wait.** `FOR KEY SHARE` and `FOR NO KEY UPDATE` don't conflict: B only needs the product's **id** to stay, and A isn't changing it. While both are open, `pgrowlocks` shows both locks on the same tuple, shared through a **MultiXact** (a "group of transactions" ID stored in `xmax`):

```
 locked_row | multi |      xids       |             modes
------------+-------+-----------------+-------------------------------
 (0,32)     | t     | {103083,103084} | {"No Key Update","Key Share"}
```

**Test 2.** Same, but Session A uses `SELECT ... FOR UPDATE` (the strongest mode):

```sql
-- Session A
BEGIN;
SELECT id FROM shop.products WHERE sku = 'LGT-LMP-DSK' FOR UPDATE;
-- … 1.5 seconds later: ROLLBACK;
```

```
-- Session B
INSERT 0 1
Time: 1201.387 ms (00:01.201)
```

B **waited** until A finished. During a sale, that means every order containing a Desk Lamp queues behind whoever holds the lock.

> 🧭 **Rule:** use the **weakest** lock that does the job. If you lock a row only to update non-key columns (stock, status, totals), use **`FOR NO KEY UPDATE`**, not `FOR UPDATE`. `FOR UPDATE` also blocks every FK check against that row.

### 3.4 Lesson 11.2's checkout, with an explicit row lock

When the decision needs more than one `UPDATE ... WHERE` can express (check stock, check a per-customer limit, compute a price), lock the row first:

```sql
BEGIN;
SELECT stock, price
FROM   shop.products
WHERE  sku = 'LGT-PND-RTN'
FOR NO KEY UPDATE;          -- the second buyer waits here
-- app: stock >= 1? compute the price, check limits…
UPDATE shop.products SET stock = stock - 1 WHERE sku = 'LGT-PND-RTN';
COMMIT;
```

The second buyer's `SELECT ... FOR NO KEY UPDATE` waits. In `READ COMMITTED`, when the first buyer commits, it returns the **newest** version (`stock = 0`), so the app correctly says "Sold out". (In `REPEATABLE READ` it would fail with `40001` instead, Lesson 11.2.)

---

## 4. Controlling the wait

By default, a lock request waits **forever** (or until a deadlock is detected, Lesson 11.4). Three ways to change that:

### 4.1 `NOWAIT`: fail at once

```sql
SELECT id, stock FROM shop.products WHERE sku = 'LGT-LMP-DSK' FOR UPDATE NOWAIT;
```

```
ERROR:  could not obtain lock on row in relation "products"
Time: 1.075 ms
```

SQLSTATE **`55P03` (`lock_not_available`)**. Good for user-facing actions: "Someone else is editing this product, try again".

### 4.2 `lock_timeout`: wait a little, then fail

```sql
BEGIN;
SET LOCAL lock_timeout = '500ms';
UPDATE shop.products SET stock = stock - 1 WHERE sku = 'LGT-LMP-DSK';
```

```
ERROR:  canceling statement due to lock timeout
CONTEXT:  while updating tuple (0,32) in relation "products"
Time: 500.510 ms
```

Same SQLSTATE, `55P03`. `lock_timeout` covers **every** lock (row and table), so it's the right tool for migrations (section 5.3). Unlike `statement_timeout`, it only counts time spent **waiting for locks**.

### 4.3 `SKIP LOCKED`: ignore locked rows

`SKIP LOCKED` returns only the rows it **can** lock and silently skips the rest. That gives an **inconsistent** view of the table on purpose, so it's wrong for business queries ("count my orders"). It's exactly right for a **queue**, where any free job will do (section 7).

---

## 5. Table-level locks

### 5.1 The eight modes (simplified)

| Mode | Taken by (examples) | Blocks |
|---|---|---|
| `ACCESS SHARE` | `SELECT` | Only `ACCESS EXCLUSIVE` |
| `ROW SHARE` | `SELECT ... FOR UPDATE/SHARE` | `EXCLUSIVE`, `ACCESS EXCLUSIVE` |
| `ROW EXCLUSIVE` | `INSERT`, `UPDATE`, `DELETE`, `MERGE` | `SHARE` and stronger |
| `SHARE UPDATE EXCLUSIVE` | `VACUUM`, `ANALYZE`, `CREATE INDEX CONCURRENTLY`, `ALTER TABLE ... VALIDATE CONSTRAINT` | Itself and stronger (two of these can't run at once) |
| `SHARE` | `CREATE INDEX` (non-concurrent) | **All writes**; reads still work |
| `SHARE ROW EXCLUSIVE` | `CREATE TRIGGER`, `ALTER TABLE ... ADD FOREIGN KEY` | Writes and the modes above |
| `EXCLUSIVE` | `REFRESH MATERIALIZED VIEW CONCURRENTLY` | Everything except `SELECT` |
| `ACCESS EXCLUSIVE` | **Most `ALTER TABLE`**, `DROP`, `TRUNCATE`, `VACUUM FULL`, `CLUSTER`, `REFRESH MATERIALIZED VIEW`, `LOCK TABLE` | **Everything, including `SELECT`** |

Three facts carry most of the value:

1. Normal reads and writes (`ACCESS SHARE`, `ROW EXCLUSIVE`) **never** block each other at table level. Conflicts between writers are handled per row.
2. Plain `CREATE INDEX` blocks **writes** for the whole build. On a live table use `CREATE INDEX CONCURRENTLY` (Lesson 9.5).
3. **`ACCESS EXCLUSIVE` blocks even `SELECT`.** Most `ALTER TABLE` forms need it, even the ones that finish in milliseconds.

### 5.2 The lock queue: how a 1-ms `ALTER TABLE` takes the shop down

Adding a column with a constant default is instant in PostgreSQL 11+ (it only changes the catalog). So this migration should be harmless:

```sql
ALTER TABLE shop.products ADD COLUMN gift_wrap boolean NOT NULL DEFAULT false;
```

But it needs `ACCESS EXCLUSIVE`. Watch what happens when a slow report is running (three terminals, each started a moment after the previous one):

| Time | Report | Migration | Shopper |
|---|---|---|---|
| 0.0 s | `BEGIN; SELECT count(*) FROM shop.products;` then 3 s of other work | | |
| 0.3 s | | `ALTER TABLE shop.products ADD COLUMN gift_wrap …;` → **waits** | |
| 0.6 s | | | `SELECT name, stock FROM shop.products WHERE sku = 'KIT-MUG-350';` → **waits!** |

A fourth terminal shows the chain:

```sql
SELECT a.pid, pg_blocking_pids(a.pid) AS blocked_by, a.wait_event_type AS wait,
       l.mode, l.granted, left(a.query, 55) AS query
FROM   pg_stat_activity a
JOIN   pg_locks l ON l.pid = a.pid AND l.relation = 'shop.products'::regclass
WHERE  a.pid <> pg_backend_pid()
ORDER  BY a.backend_start;
```

```
  pid   | blocked_by |  wait   |        mode         | granted |                          query
--------+------------+---------+---------------------+---------+---------------------------------------------------------
 146548 | {}         | Timeout | AccessShareLock     | t       | SELECT pg_sleep(3)
 146554 | {146548}   | Lock    | AccessExclusiveLock | f       | ALTER TABLE shop.products ADD COLUMN gift_wrap boolean
 146560 | {146554}   | Lock    | AccessShareLock     | f       | SELECT name, stock FROM shop.products WHERE sku = 'KIT-
(3 rows)
```

Read it from the bottom: the **shopper** (a plain `SELECT`!) is blocked by the **migration**, which is blocked by the **report**. Lock requests form a **queue**: a new `ACCESS SHARE` request doesn't conflict with the report's lock, but it **would** conflict with the `ACCESS EXCLUSIVE` request already waiting in line, so it queues behind it. Every page that touches `products` hangs until the report finishes.

```
[migration] ALTER TABLE
[migration] Time: 2704.277 ms (00:02.704)
[shopper]  Ceramic Mug |   120
[shopper] Time: 2404.213 ms (00:02.404)
```

A simple product lookup took **2.4 seconds**. With a 30-minute report, the storefront is down for 30 minutes, and connection pools fill up with waiting requests.

### 5.3 The fix: `lock_timeout` in every migration

```sql
SET lock_timeout = '1s';
ALTER TABLE shop.products ADD COLUMN gift_wrap boolean NOT NULL DEFAULT false;
```

Same three terminals:

```
[migration] ERROR:  canceling statement due to lock timeout
[migration] Time: 1000.499 ms (00:01.000)
[shopper]  Ceramic Mug |   120
[shopper] Time: 700.479 ms
```

The migration gave up after 1 s, the queue cleared, and the shopper got the answer. The migration tool retries a few seconds later, when the report is done. Waiting a little is fine. Holding up the whole queue is not.

> 🧭 **Migration checklist:** `SET lock_timeout = '1s'` (or a few seconds) + retry, one risky `ALTER` per transaction, and check `pg_stat_activity` for long transactions first. Lesson 12.4 builds on this for zero-downtime migrations.

### 5.4 `LOCK TABLE`

You can take a table lock explicitly:

```sql
BEGIN;
LOCK TABLE shop.products IN SHARE MODE;   -- block all writes, allow reads
-- … consistent multi-step work …
COMMIT;
```

You'll rarely need it. Row locks, constraints and isolation levels cover almost every case, and `LOCK TABLE` without a mode means `ACCESS EXCLUSIVE`, the most disruptive one.

---

## 6. Seeing locks and ending a blocker

The query from 5.2 is your everyday tool. A shorter version that only shows sessions that are waiting:

```sql
SELECT pid,
       pg_blocking_pids(pid)  AS blocked_by,
       now() - query_start   AS waiting_for,
       left(query, 60)       AS query
FROM   pg_stat_activity
WHERE  cardinality(pg_blocking_pids(pid)) > 0;
```

Then look at the blocker in `pg_stat_activity` (its `state`, `xact_start` and `query`). If it has to go:

```sql
SELECT pg_cancel_backend(146548);     -- cancel its current query (gentle)
SELECT pg_terminate_backend(146548);  -- close the whole connection (rolls back its transaction)
```

> ⚠️ An `idle in transaction` session has **no running query**, so `pg_cancel_backend` does nothing. Only `pg_terminate_backend` (or `idle_in_transaction_session_timeout`, Lesson 7.1) releases its locks.

`pg_locks` itself has one row per lock held **or requested** (`granted = false`). Remember that row locks normally **don't** appear there. A waiting row lock shows up as a wait on the holder's **`transactionid`** (Lesson 11.1, section 5).

---

## 7. A real job queue with `FOR UPDATE SKIP LOCKED`

### 7.1 Attempt 2: `FOR UPDATE` alone (correct, but no parallelism)

Add `FOR UPDATE` to the worker's `SELECT`. Worker 1 holds its job for 1 s:

```
[w1]  id
[w1] ----
[w1]   1
[w1] Time: 0.729 ms

[w2]  id
[w2] ----
[w2]   2
[w2] Time: 802.973 ms
```

No duplicates: worker 2 got job **2**. But it **waited 0.8 s** for worker 1 to commit first. The plan shows why:

```
 Limit
   ->  LockRows
         ->  Index Scan using email_jobs_pending_idx on email_jobs
               Index Cond: (run_after <= now())
               Filter: (status = 'pending'::text)
```

`LockRows` tries to lock job 1, waits for worker 1, then re-checks the row (Lesson 11.2: `READ COMMITTED` re-reads the newest version). Job 1 is no longer `pending`, so it moves on to job 2. With ten workers, they'd all queue on job 1, then on job 2… one at a time. That's a **single-threaded** queue.

### 7.2 Attempt 3: `FOR UPDATE SKIP LOCKED`

Each worker claims a batch of 3 in **one statement**, and commits right away:

```sql
WITH claimed AS (
    UPDATE shop.email_jobs
    SET    status    = 'processing',
           locked_at = now(),
           locked_by = 'worker-1',
           attempts  = attempts + 1
    WHERE  id IN (
        SELECT id
        FROM   shop.email_jobs
        WHERE  status = 'pending' AND run_after <= now()
        ORDER  BY run_after, id
        LIMIT  3
        FOR UPDATE SKIP LOCKED
    )
    RETURNING id, order_id, kind, attempts
)
SELECT * FROM claimed ORDER BY id;
```

(`RETURNING` has no `ORDER BY`, so the CTE wrapper sorts the result.)

Three workers, started 0.1 s apart, each holding its transaction for 0.5 s:

```
 locked_by |  jobs
-----------+---------
 w1        | {1,2,3}
 w2        | {4,5,6}
 w3        | {7,8,9}
           | {10,11}
```

**No duplicates and no waiting.** Each worker skipped the rows the others had locked and took the next free ones. Jobs 10 and 11 are left for the next round.

### 7.3 Finishing a job: success, failure, and crashed workers

The claim above **commits immediately**, before the email is sent. The job's `status = 'processing'` (not a held lock) tells other workers to leave it alone. Then the worker sends the email **outside any transaction** (Lesson 7.1: never call external APIs inside an open transaction) and records the result:

```sql
-- success
UPDATE shop.email_jobs
SET    status = 'sent', sent_at = now(), locked_at = NULL, locked_by = NULL
WHERE  id = 1 AND status = 'processing' AND locked_by = 'worker-1';

-- failure: try again later with exponential backoff (2, 4, 8, 16… minutes), give up after 5 attempts
UPDATE shop.email_jobs
SET    status     = CASE WHEN attempts >= 5 THEN 'failed' ELSE 'pending' END,
       run_after  = now() + interval '1 minute' * power(2, attempts),
       last_error = 'SMTP 451: mailbox busy',
       locked_at  = NULL,
       locked_by  = NULL
WHERE  id = 2 AND status = 'processing' AND locked_by = 'worker-1';
```

`AND locked_by = 'worker-1'` makes sure a slow worker can't overwrite a job that was meanwhile reclaimed by someone else.

If a worker **crashes** after claiming, its jobs stay in `processing` forever. A **reaper** (run every minute, Lesson 11.5 makes sure only one runs) puts them back:

```sql
UPDATE shop.email_jobs
SET    status = 'pending', locked_at = NULL, locked_by = NULL
WHERE  status = 'processing' AND locked_at < now() - interval '10 minutes'
RETURNING id, attempts;
```

After claiming jobs 1–3, sending job 1, failing job 2, and "crashing" on job 3 (`locked_at` 20 minutes ago):

```
 id | status  | attempts | delayed |       last_error       | sent
----+---------+----------+---------+------------------------+------
  1 | sent    |        1 | f       |                        | t
  2 | pending |        1 | t       | SMTP 451: mailbox busy | f
  3 | pending |        1 | f       |                        | f
  4 | pending |        0 | f       |                        | f
```

Job 2 is waiting for its retry time (`delayed`), job 3 was reclaimed and can be picked up again at once.

### 7.4 Two queue designs

| | **Claim and commit** (above) | **Hold the lock while working** |
|---|---|---|
| How | Claim with `SKIP LOCKED`, set `processing`, `COMMIT`, then do the work | `BEGIN`, `SELECT ... FOR UPDATE SKIP LOCKED`, do the work, mark `sent`, `COMMIT` |
| Crashed worker | Job stuck in `processing` until the reaper resets it | Connection drops → transaction rolls back → job is free again automatically |
| Long jobs | Fine | An open transaction for the whole job: holds back `VACUUM` (11.1), uses a connection |
| External calls inside a transaction | No | Yes (risk of "sent but not recorded" if the commit fails) |

For emails, webhooks and anything slow or external, use **claim and commit**. Holding the lock is fine for **short, database-only** jobs (like Lesson 8.2's batch archiver).

> 💡 **Delivery is "at least once".** If a worker sends the email and then crashes before marking it `sent`, the reaper re-queues it and the customer gets it twice. Reduce that risk by sending an **idempotency key** (e.g. `email_jobs.id`) to the email provider so it ignores duplicates.

> 💡 Workers can wait for new jobs with `LISTEN email_jobs;` and the producer can `NOTIFY email_jobs;` after enqueueing, instead of polling every second.

---

## 8. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Worker reads a job with plain `SELECT`, then updates it | Duplicate emails, `attempts = 2` on the first try | Claim with `UPDATE ... WHERE id IN (SELECT ... FOR UPDATE SKIP LOCKED)` |
| `FOR UPDATE` without `SKIP LOCKED` in a queue | Workers run one at a time | Add `SKIP LOCKED` |
| `SKIP LOCKED` in normal business queries | Reports and counts silently miss rows | Use it only for queues and "any free item will do" work |
| `FOR UPDATE` when you'll only change non-key columns | Order inserts (FK checks) wait on product rows | `FOR NO KEY UPDATE` |
| Sending email inside the claiming transaction | Long transactions, locks held for seconds, emails sent for rolled-back claims | Claim → commit → send → record the result |
| Running `ALTER TABLE` on a busy table without `lock_timeout` | Every query on the table hangs behind the migration | `SET lock_timeout = '1s'` and retry |
| `CREATE INDEX` (non-concurrent) on a live table | All writes to the table block during the build | `CREATE INDEX CONCURRENTLY` |
| `pg_cancel_backend` on an `idle in transaction` blocker | Nothing happens, locks stay | `pg_terminate_backend`, and set `idle_in_transaction_session_timeout` |
| No partial index for the queue | Workers scan all the `sent` jobs on every poll | `CREATE INDEX ... WHERE status = 'pending'` |

---

## 9. Exercises

Reset the queue before each one (section 0).

**Q1.** Session A: `BEGIN; SELECT * FROM shop.email_jobs WHERE id = 1 FOR UPDATE;`. In Session B, predict and then check each statement (run them one at a time, Ctrl+C a blocked one):
(a) `SELECT * FROM shop.email_jobs WHERE id = 1;`
(b) `UPDATE shop.email_jobs SET attempts = 0 WHERE id = 2;`
(c) `SELECT * FROM shop.email_jobs WHERE id = 1 FOR UPDATE SKIP LOCKED;`
(d) `SELECT * FROM shop.email_jobs WHERE id = 1 FOR UPDATE NOWAIT;`

**Q2.** Session A: `BEGIN; UPDATE shop.orders SET status = 'paid' WHERE id = 9;` (don't commit). Session B inserts a payment-failed email job for order 9. Does B wait? What lock does each side take on the `orders` row?

**Q3.** Session A changes the **primary key** in a transaction: `BEGIN; UPDATE shop.email_jobs SET id = 100 WHERE id = 11;`. Fails? (Hint: `GENERATED ALWAYS`.) Explain which row lock an `UPDATE` of a key column would take, and why it would block FK checks.

**Q4.** Write a query that shows, for every session waiting on a lock, its PID, how long it has waited, its query, and the PID, state and query of the session blocking it.

**Q5.** Your migration is `ALTER TABLE shop.orders ADD COLUMN gift_message text;`. Write the safe version for a busy shop, and describe what the deploy script should do when it fails.

**Q6.** A worker claims jobs 4–6, commits, sends emails for 4 and 5, then the server is killed before it sends 6. What state are the three jobs in? What happens next, and who might get a duplicate email?

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.**
(a) Returns **immediately**. Plain `SELECT` takes no row lock and isn't blocked by one (Lesson 11.1).
(b) Returns **immediately** (`UPDATE 1`). Row locks are per row, and job 2 isn't locked.
(c) Returns **0 rows** immediately: job 1 is locked, so it's skipped.
(d) `ERROR: could not obtain lock on row in relation "email_jobs"` (`55P03`).

**A2.** **No wait.** A's `UPDATE` doesn't change a key column, so it takes `FOR NO KEY UPDATE` on order 9. B's insert into `email_jobs` runs the FK check on `orders.id = 9`, which takes `FOR KEY SHARE`. Those two modes don't conflict (section 3.2).

```sql
INSERT INTO shop.email_jobs (order_id, kind) VALUES (9, 'payment_failed');
```

**A3.** It fails before any locking question comes up:

```
ERROR:  column "id" can only be updated to DEFAULT
DETAIL:  Column "id" is an identity column defined as GENERATED ALWAYS.
```

In general, an `UPDATE` that changes a column with a unique index (a "key" column) takes **`FOR UPDATE`**, the strongest row lock, because the old key value disappears. `FOR UPDATE` conflicts with `FOR KEY SHARE`, so any FK check against that row (inserting a child that references it) must wait. Changing keys is rare, and that's one reason to use surrogate keys that never change (Lesson 3.1).

**A4.**

```sql
SELECT w.pid                       AS waiting_pid,
       now() - w.query_start       AS waiting_for,
       left(w.query, 50)           AS waiting_query,
       b.pid                       AS blocking_pid,
       b.state                     AS blocking_state,
       now() - b.xact_start        AS blocking_xact_age,
       left(b.query, 50)           AS blocking_query
FROM   pg_stat_activity w
CROSS  JOIN LATERAL unnest(pg_blocking_pids(w.pid)) AS bp(pid)
JOIN   pg_stat_activity b ON b.pid = bp.pid
ORDER  BY waiting_for DESC;
```

(`blocking_query` is the blocker's **latest** query. If its state is `idle in transaction`, the statement that took the lock may have finished long ago.)

**A5.**

```sql
SET lock_timeout = '2s';
ALTER TABLE shop.orders ADD COLUMN gift_message text;
```

If it fails with `canceling statement due to lock timeout` (`55P03`), the script should wait a few seconds and **retry** (for example up to 10 times with a growing delay), and alert someone if it still can't get the lock. Before deploying, check `pg_stat_activity` for long-running transactions on `orders`. The column itself is a catalog-only change, so once the lock is granted it finishes in milliseconds.

**A6.** All three are `status = 'processing'` with the dead worker's `locked_by` (4 and 5 were sent but never marked `sent`). After 10 minutes the **reaper** sets all three back to `pending`, and a worker sends them again. Customers for orders **4 and 5** get a **duplicate** email, and order 6 gets its first. This is "at least once" delivery. Fix it with an idempotency key at the email provider (`email_jobs.id`), and by marking each job `sent` right after it's sent rather than all at the end of the batch.

</details>

---

## Summary

- **Row locks** live in the tuple's `xmax` (unlimited, not in `pg_locks`). **Table locks** live in shared memory (`pg_locks`). All locks are held until `COMMIT`/`ROLLBACK`.
- Row lock modes, weakest to strongest: `FOR KEY SHARE` (FK checks) < `FOR SHARE` < `FOR NO KEY UPDATE` (normal `UPDATE`) < `FOR UPDATE` (`DELETE`, key changes). Use the weakest that works, usually **`FOR NO KEY UPDATE`**.
- Control waiting with **`NOWAIT`** (fail now), **`lock_timeout`** (fail after N ms) and **`SKIP LOCKED`** (skip locked rows, for queues only).
- **`ACCESS EXCLUSIVE`** (most `ALTER TABLE`) blocks even `SELECT`, and the **lock queue** makes later queries wait behind a waiting `ALTER`. Always `SET lock_timeout` in migrations.
- Diagnose with `pg_stat_activity` + **`pg_blocking_pids()`** + `pg_locks`. `pg_terminate_backend` ends an `idle in transaction` blocker.
- Job queue recipe: `UPDATE ... WHERE id IN (SELECT ... FOR UPDATE SKIP LOCKED LIMIT n)` → commit → do the work → record the result → reaper for crashed workers. Delivery is **at least once**.
- New in the schema: **migration 017** (`shop.email_jobs`). Add it to the `TRUNCATE` in `seeds/001_seed_core.sql`.

**Next:** [Lesson 11.4: Deadlocks](4_deadlocks.md). Two checkouts lock the same two products in opposite order. You'll reproduce a deadlock, read PostgreSQL's deadlock report, and fix it by locking in a consistent order.
