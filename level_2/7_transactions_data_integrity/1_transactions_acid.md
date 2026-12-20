# Lesson 7.1: Transactions & ACID

> **Level:** Intermediate · **Time:** about 90 minutes · **Needs:** Lessons 2.3 (`UPDATE … RETURNING`), 3.2 (foreign keys, `seeds/reset.sh`), 3.3 (`products_stock_chk`), 3.4 (`order_items`), 5.1 (data-modifying CTEs), 6.3 (order statuses)

## What you'll learn

1. Why a checkout run as separate statements loses stock: **two mugs vanished** with no order to show for them
2. **`BEGIN`**, **`COMMIT`** and **`ROLLBACK`**, and what another session sees (and waits for) while your transaction is open
3. **ACID**, each letter shown on ShopNest, including a **power cut** after `COMMIT`: the committed order survived, the open one didn't
4. The **aborted-transaction** state (`25P02`): every later command refused, and **`COMMIT` answered with `ROLLBACK`**; and the psql setting that quietly brings the bug back
5. **Savepoints**: undoing one step, what each one costs, and the **64-subtransaction** cache that overflowed at the 65th
6. **Transactional DDL**: a whole migration that rolls back, and the four commands that refuse to run in a transaction
7. What a transaction **can't undo**: sequence numbers (an order ID jumped from 14 to **34** after a crash) and anything outside the database
8. **Short transactions**: a forgotten `BEGIN` that blocked checkout, `idle_in_transaction_session_timeout` ending it, `SET LOCAL`, and the two-transaction payment flow

> 🔄 This lesson adds **migration 011** (`shop.payments`, section 0) and one table to the `TRUNCATE` line of `seeds/001_seed_core.sql`. Sections 3 and 4 need **two psql terminals** side by side: call them **A** and **B**.

---

## 0. Setup: migration 011

Create `migrations/011_payments.sql`:

```sql
-- migrations/011_payments.sql
-- Payment attempts linked to orders (used in checkout and Lesson 8.4).
CREATE TABLE shop.payments (
    id           bigint        GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    order_id     bigint        NOT NULL REFERENCES shop.orders (id) ON DELETE RESTRICT,
    amount       numeric(12,2) NOT NULL CONSTRAINT payments_amount_chk CHECK (amount > 0),
    status       text          NOT NULL
                 CONSTRAINT payments_status_chk
                 CHECK (status IN ('pending', 'captured', 'failed', 'refunded')),
    provider_ref text,
    created_at   timestamptz   NOT NULL DEFAULT now()
);

CREATE INDEX payments_order_id_idx ON shop.payments (order_id);
```

- **`ON DELETE RESTRICT`**: an order with a payment can't be deleted. Money records are history (Lesson 3.2).
- **`status`** is a short, fixed list, so a `CHECK` is enough here (Lesson 6.3 weighed `CHECK` against a lookup table).
- **`provider_ref`** is the payment provider's ID for the charge. It's empty until the provider answers (section 9.3).

Apply it in a transaction (section 7 explains the `-1`):

```bash
psql -h localhost -U shopnest_app -d shopnest_dev \
     -v ON_ERROR_STOP=1 -1 -f migrations/011_payments.sql
```

`payments` references `orders`, so the reset must empty it too. The `TRUNCATE` line in `seeds/001_seed_core.sql` now lists every table that Lessons 3.2–6.4 added, plus `payments`:

```sql
TRUNCATE shop.payments, shop.flash_sales, shop.order_items, shop.product_tags, shop.tags, shop.orders,
         shop.products, shop.customers, shop.categories RESTART IDENTITY;
```

```bash
./seeds/reset.sh
```

Reset again before each section that changes data; every output below starts from a fresh reset.

---

## 1. The ShopNest problem

Rahim (`customer_id = 1`) clicks **Place order** with two items in his cart:

- 2 × **Ceramic Mug** (`KIT-MUG-350`, $12.50)
- 1 × **Glass Storage Jar** (`KIT-JAR-GLS`, $7.50), which sold out a minute ago

The checkout code runs its steps one statement at a time:

```sql
SELECT sku, stock FROM products WHERE sku IN ('KIT-MUG-350', 'KIT-JAR-GLS') ORDER BY sku;
UPDATE products SET stock = stock - 2 WHERE sku = 'KIT-MUG-350';
UPDATE products SET stock = stock - 1 WHERE sku = 'KIT-JAR-GLS';
-- … then create the order, its items and the payment
```

```
     sku     | stock
-------------+-------
 KIT-JAR-GLS |     0
 KIT-MUG-350 |   120

UPDATE 1
ERROR:  new row for relation "products" violates check constraint "products_stock_chk"
DETAIL:  Failing row contains (5, 1, KIT-JAR-GLS, Glass Storage Jar, …, -1, …).
```

The jar's `CHECK (stock >= 0)` (Lesson 3.3) did its job, and the code stopped. Look at what's left:

```sql
SELECT sku, stock FROM products WHERE sku IN ('KIT-MUG-350', 'KIT-JAR-GLS') ORDER BY sku;
SELECT count(*) AS rahims_orders FROM orders WHERE customer_id = 1;
```

```
     sku     | stock
-------------+-------
 KIT-JAR-GLS |     0
 KIT-MUG-350 |   118

 rahims_orders
---------------
             3
```

**Two mugs are gone from stock, and there's no order for them** (Rahim's three orders are from the seed). The first `UPDATE` was already permanent when the second one failed.

That's **autocommit**: unless you say otherwise, PostgreSQL runs every statement as its own transaction and commits it the moment it finishes. A checkout isn't one statement; it's five or six, and they must succeed or fail **together**.

---

## 2. `BEGIN`, `COMMIT` and `ROLLBACK`

### 2.1 A checkout in one transaction

`BEGIN` starts a transaction; nothing in it is permanent until `COMMIT`. This time Rahim buys 2 mugs and a Rattan Pendant Light (in stock):

```sql
BEGIN;
UPDATE products SET stock = stock - 2 WHERE sku = 'KIT-MUG-350' RETURNING sku, stock;
UPDATE products SET stock = stock - 1 WHERE sku = 'LGT-PND-RTN' RETURNING sku, stock;
WITH new_order AS (
    INSERT INTO orders (customer_id, status, total_amount)
    VALUES (1, 'paid', 2 * 12.50 + 1 * 129.00)
    RETURNING id, total_amount
), items AS (
    INSERT INTO order_items (order_id, product_id, quantity, unit_price)
    SELECT o.id, p.id, v.qty, p.price
    FROM   new_order o
    CROSS  JOIN (VALUES ('KIT-MUG-350', 2), ('LGT-PND-RTN', 1)) AS v(sku, qty)
    JOIN   products p ON p.sku = v.sku
)
INSERT INTO payments (order_id, amount, status, provider_ref)
SELECT id, total_amount, 'captured', 'pay_demo_001' FROM new_order
RETURNING id, order_id, amount, status;
COMMIT;
```

```
BEGIN
     sku     | stock
-------------+-------
 KIT-MUG-350 |   118

     sku     | stock
-------------+-------
 LGT-PND-RTN |     4

 id | order_id | amount |  status
----+----------+--------+----------
  1 |       13 | 154.00 | captured

COMMIT
```

The order, its two lines and the payment were created by one statement (a data-modifying CTE, Lesson 5.1); the stock changes by two others. All of it became visible at `COMMIT`, together:

```sql
SELECT o.id, o.status, o.total_amount, sum(i.line_total) AS items_total, count(*) AS lines
FROM   orders o JOIN order_items i ON i.order_id = o.id
WHERE  o.id = 13 GROUP BY o.id;
```

```
 id | status | total_amount | items_total | lines
----+--------+--------------+-------------+-------
 13 | paid   |       154.00 |      154.00 |     2
```

(Section 9.3 shows why a real checkout splits the payment off into a second transaction.)

### 2.2 The failing checkout, in a transaction

Now section 1's cart again, inside `BEGIN … COMMIT`:

```sql
BEGIN;
UPDATE products SET stock = stock - 2 WHERE sku = 'KIT-MUG-350';
UPDATE products SET stock = stock - 1 WHERE sku = 'KIT-JAR-GLS';
INSERT INTO orders (customer_id, status, total_amount) VALUES (1, 'paid', 32.50);
COMMIT;
SELECT sku, stock FROM products WHERE sku IN ('KIT-MUG-350', 'KIT-JAR-GLS') ORDER BY sku;
SELECT count(*) AS orders FROM orders;
```

```
BEGIN
UPDATE 1
ERROR:  new row for relation "products" violates check constraint "products_stock_chk"
DETAIL:  Failing row contains (5, 1, KIT-JAR-GLS, …).
ERROR:  current transaction is aborted, commands ignored until end of transaction block
ROLLBACK
     sku     | stock
-------------+-------
 KIT-JAR-GLS |     0
 KIT-MUG-350 |   118

 orders
--------
     13
```

(Run right after 2.1, so 118 mugs and 13 orders are where 2.1 left them.)

The mug update **was undone**, no order was created, and the `COMMIT` printed **`ROLLBACK`**. Section 5 explains those last two lines. Nothing half-done is left behind: that's the point.

`ROLLBACK` does the same on purpose. And if the connection drops, the app crashes or the server restarts before `COMMIT`, PostgreSQL rolls the transaction back by itself (section 4.2 pulls the plug to prove it).

---

## 3. What other sessions see

Open two psql terminals, **A** (the checkout) and **B** (the storefront, or another customer), and reset first.

### 3.1 Uncommitted changes are invisible

```sql
-- A
BEGIN;
UPDATE products SET stock = stock - 2 WHERE sku = 'KIT-MUG-350';
SELECT stock AS a_sees FROM products WHERE sku = 'KIT-MUG-350';
```

```
 a_sees
--------
    118
```

```sql
-- B
SELECT stock AS b_sees FROM products WHERE sku = 'KIT-MUG-350';
```

```
 b_sees
--------
    120
```

A sees its own change; B sees the last **committed** value. B never sees a half-finished checkout (stock taken, no order yet): that's isolation (section 4). PostgreSQL never shows anyone uncommitted data, at any isolation level.

### 3.2 But writing the same row waits

B now wants to sell a mug too:

```sql
-- B
UPDATE products SET stock = stock - 1 WHERE sku = 'KIT-MUG-350' RETURNING stock;
-- … hangs
```

B's `UPDATE` doesn't return: A's transaction has **locked** that row, until it commits or rolls back. From a third terminal:

```sql
SELECT application_name, state, wait_event_type, wait_event, pg_blocking_pids(pid) AS blocked_by
FROM   pg_stat_activity WHERE application_name LIKE 'session_%';
```

(In the lab, A and B ran `SET application_name = 'session_a'` / `'session_b'` first.)

```
 application_name | state  | wait_event_type |  wait_event   | blocked_by
------------------+--------+-----------------+---------------+------------
 session_b        | active | Lock            | transactionid | {193}
 session_a        | active |                 |               |
```

B is waiting for a `Lock` on A's **transaction ID**; 193 is A's process ID. Now A commits:

```sql
-- A
COMMIT;
```

B's `UPDATE` returns at once:

```
 stock
-------
   117
```

B didn't use the 120 it saw before: it waited, then **re-read** the row A had just committed (118) and took one from that. Readers never wait for writers; two writers of the **same row** wait for each other. Lesson 11.1 explains how (MVCC) and Lesson 11.3 covers the locks.

The practical consequence: **the longer a transaction stays open after its first write, the longer everyone who needs those rows waits.** Sections 8 and 9 come back to it.

> 💡 A report that only reads can say so: `BEGIN READ ONLY;` makes PostgreSQL refuse any write in it.

---

## 4. ACID

"PostgreSQL is ACID" means four guarantees, each one something ShopNest relies on:

| Letter | Meaning | In ShopNest |
|---|---|---|
| **A**tomicity | All of the transaction, or none of it | Section 2.2: the failed jar undid the mugs |
| **C**onsistency | Every constraint holds whenever a transaction commits | `CHECK (stock >= 0)`, foreign keys, `UNIQUE`: a commit can't leave them broken |
| **I**solation | Concurrent transactions don't see each other's unfinished work | Section 3.1: B saw 120, never a half-done checkout. Lesson 11.2 covers the isolation levels |
| **D**urability | Once `COMMIT` returns, the change survives a crash | Section 4.2 |

### 4.1 Consistency and deferred constraints

Constraints are normally checked **after each statement**. A foreign key or `UNIQUE` constraint declared `DEFERRABLE INITIALLY DEFERRED` is checked at `COMMIT` instead, which helps when two rows briefly break a rule between statements (swapping two unique positions, two rows that reference each other). `NOT NULL` and `CHECK` can't be deferred. Either way, the rule holds at every commit; that's the "C".

### 4.2 Durability: pulling the plug

`COMMIT` returns only after the transaction's changes are written to the **write-ahead log** (WAL) and flushed to disk (Lesson 11.7). To see what that buys, commit one order in terminal A:

```sql
-- A
INSERT INTO orders (customer_id, status, total_amount) VALUES (3, 'paid', 25.00)
RETURNING id, status, now()::time(0) AS committed_at;
```

```
 id | status | committed_at
----+--------+--------------
 13 | paid   | 16:34:15
```

In terminal B, start another and **don't** commit:

```sql
-- B
BEGIN;
INSERT INTO orders (customer_id, status, total_amount) VALUES (4, 'paid', 45.00) RETURNING id;
```

```
 id
----
 14
```

Now kill the server the hard way: `SIGKILL`, no chance to clean up, like a power cut:

```bash
docker kill --signal KILL shopnest-db      # podman kill works the same
docker compose start                       # (it may already be back: compose.yaml has restart: unless-stopped)
docker compose logs db | tail -6
```

```
LOG:  database system was interrupted; last known up at 2026-12-20 16:32:30 UTC
LOG:  database system was not properly shut down; automatic recovery in progress
LOG:  redo starts at 0/1773F88
LOG:  redo done at 0/1E1B4F0 system usage: CPU: user: 0.01 s, system: 0.02 s, elapsed: 0.06 s
LOG:  checkpoint starting: end-of-recovery immediate wait
LOG:  database system is ready to accept connections
```

On restart, PostgreSQL replayed the WAL from the last checkpoint ("redo", 0.06 s here). Both terminals lost their connections; reconnect and look:

```sql
SELECT id, customer_id, status, total_amount FROM orders WHERE id >= 12 ORDER BY id;
```

```
 id | customer_id | status | total_amount
----+-------------+--------+--------------
 12 |           2 | paid   |        45.00
 13 |           3 | paid   |        25.00
```

**Order 13, committed, survived. Order 14, never committed, doesn't exist.** Nobody needs to clean up half-finished work after a crash; there isn't any.

(Lesson 11.7 shows the setting that trades this guarantee for speed, `synchronous_commit = off`, and what it lost. Never turn off `fsync`.)

---

## 5. The aborted transaction (`25P02`)

### 5.1 One error, and the transaction is over

Back to section 2.2's output:

```
UPDATE 1
ERROR:  new row for relation "products" violates check constraint "products_stock_chk"
ERROR:  current transaction is aborted, commands ignored until end of transaction block
ROLLBACK
```

1. When a statement inside a transaction fails, the transaction becomes **aborted** (`SQLSTATE 25P02`). Its changes so far will be undone; the only question is when.
2. **Every** later command is refused with `current transaction is aborted, commands ignored until end of transaction block`: the `INSERT`, even a `SELECT 1`.
3. **`COMMIT` on an aborted transaction rolls it back** and answers `ROLLBACK`. Nothing is committed, whatever you type.

Some databases let a transaction carry on after a failed statement; PostgreSQL doesn't. That's what made section 2.2 safe: the code couldn't accidentally commit the mugs without the jar.

**In application code**, the error usually arrives as an exception in the middle of a function. If the code catches it and runs another query on the same connection, that query fails with `25P02`; if it returns the connection to a pool without `ROLLBACK`, the next request gets an aborted transaction (Lesson 16.1 shows exactly that bug, and the `withTransaction` helper that prevents it). The rule: **on any error, `ROLLBACK`**, or use a savepoint (section 6) when one step is allowed to fail.

### 5.2 psql's `ON_ERROR_ROLLBACK`: convenient, and dangerous

psql has a setting that makes it carry on after errors inside a transaction:

```sql
\set ON_ERROR_ROLLBACK on
BEGIN;
UPDATE products SET stock = stock - 2 WHERE sku = 'KIT-MUG-350';
UPDATE products SET stock = stock - 1 WHERE sku = 'KIT-JAR-GLS';
SELECT sku, stock FROM products WHERE sku = 'KIT-MUG-350';
COMMIT;
SELECT sku, stock FROM products WHERE sku = 'KIT-MUG-350';
```

```
BEGIN
UPDATE 1
ERROR:  new row for relation "products" violates check constraint "products_stock_chk"
     sku     | stock
-------------+-------
 KIT-MUG-350 |   118

COMMIT
     sku     | stock
-------------+-------
 KIT-MUG-350 |   118
```

psql set a savepoint before each statement and rolled back only the failed one, so the transaction stayed alive, and **`COMMIT` committed the mugs without the jar**: section 1's bug, back inside a transaction. Useful when you type by hand and mistype a column name. Never in a script: use `\set ON_ERROR_ROLLBACK interactive` (only at the prompt) if you want it at all, and `-v ON_ERROR_STOP=1` for files.

---

## 6. Savepoints

### 6.1 Undoing one step

Sometimes one step is **allowed** to fail: an optional extra in the cart, a "try this, else that". A **savepoint** marks a point inside the transaction you can roll back to, without losing the rest:

```sql
BEGIN;
INSERT INTO orders (customer_id, status, total_amount) VALUES (1, 'pending', 12.50) RETURNING id;
SAVEPOINT before_optional_jar;
UPDATE products SET stock = stock - 1 WHERE sku = 'KIT-JAR-GLS';
ROLLBACK TO SAVEPOINT before_optional_jar;
UPDATE products SET stock = stock - 1 WHERE sku = 'KIT-MUG-350' RETURNING sku, stock;
RELEASE SAVEPOINT before_optional_jar;
COMMIT;
```

```
BEGIN
 id
----
 13

SAVEPOINT
ERROR:  new row for relation "products" violates check constraint "products_stock_chk"
ROLLBACK
     sku     | stock
-------------+-------
 KIT-MUG-350 |   119

RELEASE
COMMIT
```

The jar failed, `ROLLBACK TO SAVEPOINT` undid only what happened after the savepoint and **cleared the aborted state**, and the transaction went on to take a mug and commit the order.

| Command | Undoes | Ends the transaction? |
|---|---|---|
| `ROLLBACK TO SAVEPOINT sp` | Everything after `sp` (the savepoint stays, you can return to it again) | No |
| `RELEASE SAVEPOINT sp` | Nothing: forgets the marker, keeps the changes | No |
| `ROLLBACK` | Everything since `BEGIN` | Yes |
| `COMMIT` | Nothing: makes it all permanent (or rolls back, if aborted) | Yes |

Savepoints nest: rolling back to an outer one discards the inner ones. In PL/pgSQL, a `BEGIN … EXCEPTION … END` block is a savepoint too (Lesson 8.4).

### 6.2 What they cost

A savepoint that's followed by a write becomes a **subtransaction**, with its own transaction ID. That has two costs. The first is per row: 100,000 inserts in a loop, plain and with an exception block (a savepoint) around each one:

```sql
DO $$ BEGIN FOR i IN 1..100000 LOOP INSERT INTO import_log VALUES (i); END LOOP; END $$;
DO $$ BEGIN FOR i IN 1..100000 LOOP
  BEGIN INSERT INTO import_log VALUES (i); EXCEPTION WHEN unique_violation THEN NULL; END;
END LOOP; END $$;
```

```
Time: 187.919 ms
Time: 289.558 ms
```

About 1 µs more per row: noticeable, not dramatic. The second cost is the one that hurts. Each session keeps the IDs of its open subtransactions in a small shared cache of **64**; beyond that, other sessions that need to know whether those rows are visible must look them up in `pg_subtrans` on disk, and under concurrency that becomes a bottleneck for the whole server. PostgreSQL shows the moment it happens:

```sql
SELECT pg_stat_clear_snapshot();
SELECT s.subxact_count, s.subxact_overflowed
FROM   pg_stat_get_backend_idset() b, pg_stat_get_backend_subxact(b) s
WHERE  pg_stat_get_backend_pid(b) = pg_backend_pid();
```

Run after 10, 64 and 65 savepoints (each followed by an insert) in one transaction:

```
 savepoints | subxact_count | subxact_overflowed
------------+---------------+--------------------
         10 |            10 | f
         64 |            64 | f
         65 |            64 | t
```

At the 65th, the cache **overflowed**. (`pg_stat_clear_snapshot()` matters: statistics functions otherwise show the same snapshot for the whole transaction.)

So: savepoints for a few optional steps, yes. **One per row in a big import, no.** To skip duplicates in bulk, use `INSERT … ON CONFLICT DO NOTHING` (Lesson 7.2), which needs no savepoint at all.

---

## 7. Transactional DDL

In PostgreSQL, `CREATE TABLE`, `ALTER TABLE`, `DROP TABLE` and almost every other schema change are transactional too:

```sql
BEGIN;
CREATE TABLE shop.scratch_test (id int PRIMARY KEY, note text);
ALTER TABLE shop.scratch_test ADD COLUMN created_at timestamptz DEFAULT now();
INSERT INTO shop.scratch_test (id, note) VALUES (1, 'visible inside');
SELECT id, note FROM shop.scratch_test;
ROLLBACK;
SELECT * FROM shop.scratch_test;
```

```
 id |      note
----+----------------
  1 | visible inside

ROLLBACK
ERROR:  relation "shop.scratch_test" does not exist
```

That's why every migration in this guide runs with **`psql -1`** (`--single-transaction`): the whole file is one transaction, so if its fifth statement fails, the first four are undone, and the schema is never left half-migrated. (Several other databases commit automatically before each schema change, so a failed migration leaves whatever ran before it.)

Four commands refuse to run inside a transaction block:

```sql
BEGIN; VACUUM shop.products; ROLLBACK;
BEGIN; CREATE INDEX CONCURRENTLY products_price_idx ON shop.products (price); ROLLBACK;
BEGIN; CREATE DATABASE scratch_db; ROLLBACK;
BEGIN; ALTER SYSTEM SET work_mem = '8MB'; ROLLBACK;
```

```
ERROR:  VACUUM cannot run inside a transaction block
ERROR:  CREATE INDEX CONCURRENTLY cannot run inside a transaction block
ERROR:  CREATE DATABASE cannot run inside a transaction block
ERROR:  ALTER SYSTEM cannot run inside a transaction block
```

(`DROP DATABASE` and `DROP INDEX CONCURRENTLY` likewise.) A migration that needs one of them can't use `-1`: Lesson 12.4 runs them as separate steps.

---

## 8. What a transaction can't undo

### 8.1 Sequence numbers

```sql
BEGIN;
INSERT INTO orders (customer_id, status, total_amount) VALUES (2, 'pending', 12.50) RETURNING id;
ROLLBACK;
INSERT INTO orders (customer_id, status, total_amount) VALUES (2, 'pending', 12.50) RETURNING id;
```

```
 id
----
 13
ROLLBACK
 id
----
 14
```

Order 13 never existed, and 13 will never be used. A sequence hands out each number once and never takes it back, even on `ROLLBACK`; otherwise every transaction inserting orders would have to wait for every other one to finish, to know whether its number was free. Section 4.2's crash shows a bigger gap: after recovery, the next order got **ID 34**, not 14. A sequence writes its state to the WAL a batch of values ahead (32 at a time), and a crash skips the ones that were never used.

**Gaps in IDs are normal.** Never use `max(id) + 1`, never read meaning into the numbers, and if the law requires gapless invoice numbers, that's a separate counter row, updated in the invoice's transaction (and a point of contention, Lesson 11.3).

### 8.2 Time stands still

```sql
BEGIN;
SELECT now()::time(3) AS now_1, clock_timestamp()::time(3) AS clock_1;
SELECT pg_sleep(1.5);
SELECT now()::time(3) AS now_2, clock_timestamp()::time(3) AS clock_2;
COMMIT;
```

```
    now_1     |   clock_1
--------------+--------------
 16:34:53.086 | 16:34:53.086

    now_2     |   clock_2
--------------+--------------
 16:34:53.086 | 16:34:54.588
```

`now()` is the time the **transaction started**, the same in every statement of it: an order, its items and its payment all get the same `created_at`, which is usually what you want. `clock_timestamp()` is the real time, for measuring durations.

### 8.3 Anything outside the database

`ROLLBACK` undoes database changes. It can't refund a card, unsend an email or cancel a shipping label. And a transaction that calls a slow outside service while it's open holds its row locks the whole time (section 3.2). Section 9.3 shows the design that avoids both problems.

---

## 9. Keep transactions short

### 9.1 The forgotten `BEGIN`

The most common transaction incident in production isn't a failed checkout. It's code (or a person in an admin tool) that runs `BEGIN`, changes something, and then stops, without `COMMIT` or `ROLLBACK`: an unhandled exception, a web request that's waiting for something else, a psql window left open over lunch. The session stays **`idle in transaction`**.

An admin panel opens a transaction and touches a product:

```sql
-- admin_panel
BEGIN;
UPDATE products SET price = price WHERE sku = 'KIT-MUG-350';
-- … and nothing more
```

```sql
-- anyone
SELECT application_name, state, date_trunc('second', now() - xact_start) AS in_transaction_for
FROM   pg_stat_activity WHERE application_name = 'admin_panel';
```

```
 application_name |        state        | in_transaction_for
------------------+---------------------+--------------------
 admin_panel      | idle in transaction | 00:00:02
```

Meanwhile a checkout needs that mug:

```sql
SET lock_timeout = '1s';
UPDATE products SET stock = stock - 1 WHERE sku = 'KIT-MUG-350';
```

```
ERROR:  canceling statement due to lock timeout
CONTEXT:  while updating tuple (0,29) in relation "products"
```

An idle-in-transaction session costs no CPU and does a lot of damage:

- It **holds its locks**: every checkout of that product waits behind it (here, until `lock_timeout` gave up).
- It **holds its snapshot**: `VACUUM` can't remove rows that it might still need to see, in any table of the database (Lessons 11.1, 11.6).

The defence is a server setting that ends such sessions. The admin panel's session had it at 5 seconds (`SET idle_in_transaction_session_timeout = '5s'`); five seconds later:

```
FATAL:  terminating connection due to idle-in-transaction timeout
```

Its transaction rolled back, its locks were released, and the same checkout went through at once:

```sql
UPDATE products SET stock = stock - 1 WHERE sku = 'KIT-MUG-350' RETURNING stock;
```

```
 stock
-------
   119
```

ShopNest sets it per role and server-wide (Lessons 13.1, 15.1): 15 seconds for the API, 5 minutes as the server default. Lesson 15.3 adds an alert well before that.

### 9.2 `SET LOCAL`: settings for one transaction

`SET` changes a setting for the rest of the **session**; `SET LOCAL` only until the transaction ends. Inside a transaction, use `SET LOCAL`:

```sql
BEGIN;
SET LOCAL statement_timeout = '100ms';
SHOW statement_timeout;
SELECT pg_sleep(1);
ROLLBACK;
SHOW statement_timeout;
```

```
 statement_timeout
-------------------
 100ms
ERROR:  canceling statement due to statement timeout
ROLLBACK
 statement_timeout
-------------------
 0
```

| Setting | Limits | Typical use |
|---|---|---|
| `statement_timeout` | How long one statement may run | Stop a runaway query; per role for the API |
| `lock_timeout` | How long one statement may **wait for a lock** | Every migration (Lesson 12.4); a checkout that should fail fast |
| `idle_in_transaction_session_timeout` | How long a session may sit idle inside a transaction | Server default and per role |
| `transaction_timeout` (PostgreSQL 17+) | How long a whole transaction may last | A hard ceiling for batch jobs |

`SET LOCAL` matters most with connection pools: a plain `SET` stays on the connection and applies to the **next** request that borrows it (Lesson 15.2 shows a leaked timeout cancelling someone else's report).

### 9.3 The payment, in two transactions

A real checkout has to call the payment provider, which takes from a fraction of a second to many seconds, and can fail or time out. Doing it inside the checkout transaction would hold the product rows locked meanwhile (section 3.2), and if the provider charges the card and the app then crashes before `COMMIT`, the customer has paid for an order that doesn't exist.

So the database work is split in two short transactions, with the slow call **between** them:

**Transaction 1, reserve** (a few milliseconds): take the stock, create the order and a **pending** payment, commit.

```sql
BEGIN;
UPDATE products SET stock = stock - 1 WHERE sku = 'DEC-VAS-TER' AND stock >= 1 RETURNING sku, stock;
WITH o AS (INSERT INTO orders (customer_id, status, total_amount) VALUES (3, 'pending', 22.00) RETURNING id, total_amount),
     i AS (INSERT INTO order_items (order_id, product_id, quantity, unit_price)
           SELECT o.id, p.id, 1, p.price FROM o, products p WHERE p.sku = 'DEC-VAS-TER')
INSERT INTO payments (order_id, amount, status) SELECT id, total_amount, 'pending' FROM o
RETURNING order_id, id AS payment_id, status;
COMMIT;
```

```
     sku     | stock
-------------+-------
 DEC-VAS-TER |     7

 order_id | payment_id | status
----------+------------+---------
       13 |          1 | pending
```

(`AND stock >= 1` makes the update do nothing when the vase is sold out, instead of failing: the app sees `UPDATE 0` and answers "sold out". Lesson 11.2 shows why this is also what makes it safe with many buyers at once.)

**Outside any transaction:** call the provider, with the order's `public_id` as the idempotency key, so a retried call can't charge twice.

**Transaction 2, record the answer** (a few milliseconds). If the provider said yes:

```sql
BEGIN;
UPDATE payments SET status = 'captured', provider_ref = 'pay_8f3k2' WHERE order_id = 13 AND status = 'pending';
UPDATE orders   SET status = 'paid' WHERE id = 13 AND status = 'pending';
COMMIT;
```

If it said no (another order, 14), cancel and **put the stock back**:

```sql
BEGIN;
UPDATE payments SET status = 'failed' WHERE order_id = 14 AND status = 'pending';
UPDATE orders   SET status = 'cancelled' WHERE id = 14 AND status = 'pending';
UPDATE products p SET stock = p.stock + i.quantity
FROM   order_items i WHERE i.order_id = 14 AND p.id = i.product_id
RETURNING p.sku, p.stock;
COMMIT;
```

```
     sku     | stock
-------------+-------
 DEC-VAS-TER |     7
```

```sql
SELECT o.id, o.status, p.status AS payment, p.provider_ref
FROM   orders o JOIN payments p ON p.order_id = o.id ORDER BY o.id;
```

```
 id |  status   | payment  | provider_ref
----+-----------+----------+--------------
 13 | paid      | captured | pay_8f3k2
 14 | cancelled | failed   |
```

Every state in between is a real, committed state the system can recover from: an order that stays `pending` because the app crashed during the call is found by a job and checked with the provider (Lesson 8.4 turns transaction 2 into `shop.process_payment_result()`, and Lesson 16.1 builds the checkout endpoint around it). The `AND status = 'pending'` in each update makes transaction 2 safe to run twice: the second time it changes nothing.

---

## 10. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Multi-step changes without a transaction | Stock gone, no order (section 1) | `BEGIN … COMMIT` around everything that belongs together |
| Carrying on after an error inside a transaction | `25P02 current transaction is aborted` on every later query; `COMMIT` answers `ROLLBACK` | `ROLLBACK` on any error; a savepoint where a step may fail |
| Returning a connection to the pool after an error without `ROLLBACK` | The next request starts inside an aborted transaction | A transaction helper with `ROLLBACK` in `catch` and `release()` in `finally` (Lesson 16.1) |
| `\set ON_ERROR_ROLLBACK on` in a script | Part of a failed transaction gets committed | `interactive` at most; `-v ON_ERROR_STOP=1` for files |
| A savepoint (or `EXCEPTION` block) per row in a big import | Slower loops; past 64, subtransaction overflow slows other sessions | `INSERT … ON CONFLICT`, set-based statements |
| Calling a payment, email or shipping API inside a transaction | Rows locked for seconds; charged customers without orders after a crash | Commit a pending state, call outside, record the result in a second transaction |
| Expecting IDs without gaps | "Missing" orders 14 to 33 | Gaps are normal; a separate counter only where the law requires it |
| A forgotten `BEGIN` (`idle in transaction`) | Checkouts wait on locks; `VACUUM` can't clean up | `idle_in_transaction_session_timeout`, an alert, `COMMIT`/`ROLLBACK` in `finally` |
| `SET` instead of `SET LOCAL` through a pool | A timeout leaks to the next request on that connection | `SET LOCAL` inside the transaction |
| `CREATE INDEX CONCURRENTLY` or `VACUUM` in a `psql -1` migration | `cannot run inside a transaction block` | Separate, non-transactional steps (Lesson 12.4) |

---

## 11. Exercises

Run `./seeds/reset.sh` first, and wrap anything you don't want to keep in `BEGIN … ROLLBACK`.

**Q1.** Write one transaction for Nadia (`customer_id = 3`) buying **3 Ceramic Mugs** at their current price: take the stock, create the order (`status = 'paid'`), its line and a `captured` payment with `provider_ref = 'pay_nadia_001'`. Check the four tables afterwards.

**Q2.** In a transaction: take 1 mug, then 1 Glass Storage Jar (stock 0), then run `SELECT count(*) FROM products;`, then `COMMIT;`. What does each statement print, and what is the mug's stock afterwards?

**Q3.** Create an order for `customer_id = 1` (`total_amount = 12.50`), set a savepoint `try_jar`, try to take a jar, roll back to `try_jar`, take a mug instead, release `try_jar` and commit. Which changes were kept?

**Q4.** Prove transactional DDL: in `BEGIN … ROLLBACK`, create `shop.temp_promo (id int PRIMARY KEY, code text)`, insert a row, select it, roll back, and select again.

**Q5.** Insert an order in `BEGIN … ROLLBACK` with `RETURNING id`, then insert another one and commit. Which two IDs did you get, and why isn't the first one reused? What would the next ID be after a crash?

**Q6.** In a transaction, `SET LOCAL statement_timeout = '100ms'` and run `SELECT pg_sleep(1);`. What happens? What does `SHOW statement_timeout;` say after the transaction ends, and what would it say if you'd used `SET` instead?

**Q7.** A developer writes a checkout that opens a transaction, takes stock, calls a shipping-label API that takes 4 seconds, and commits. Give two concrete ways this hurts ShopNest, and describe the better design.

**Q8.** With two terminals: A starts a transaction and changes a Wall Clock's stock without committing. B reads the stock, then tries to change it too. What does B see and do? What happens when A runs `ROLLBACK` instead of `COMMIT`?

**Q9.** Which of these can run inside `BEGIN … COMMIT`? `ALTER TABLE shop.products ADD COLUMN barcode text;` · `CREATE INDEX CONCURRENTLY … ;` · `DROP TABLE shop.payments;` · `VACUUM shop.products;`

**Q10.** Monitoring shows 12 sessions `idle in transaction` for 45 minutes, using no CPU. Why is it urgent anyway? How do you find what they're blocking, end them, and stop it from happening again?

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.**

```sql
BEGIN;
UPDATE products SET stock = stock - 3 WHERE sku = 'KIT-MUG-350' RETURNING sku, stock;
WITH item AS (
    SELECT id, price FROM products WHERE sku = 'KIT-MUG-350'
), new_order AS (
    INSERT INTO orders (customer_id, status, total_amount)
    SELECT 3, 'paid', 3 * price FROM item
    RETURNING id, total_amount
), new_line AS (
    INSERT INTO order_items (order_id, product_id, quantity, unit_price)
    SELECT o.id, i.id, 3, i.price FROM new_order o, item i
)
INSERT INTO payments (order_id, amount, status, provider_ref)
SELECT id, total_amount, 'captured', 'pay_nadia_001' FROM new_order
RETURNING id, order_id, amount, status;
COMMIT;
```

```
     sku     | stock
-------------+-------
 KIT-MUG-350 |   117

 id | order_id | amount |  status
----+----------+--------+----------
  1 |       13 |  37.50 | captured
```

The price comes from the product row, not from the client: the customer pays the current price, and the order total, its line and the payment all agree.

**A2.**

```
BEGIN
UPDATE 1
ERROR:  new row for relation "products" violates check constraint "products_stock_chk"
ERROR:  current transaction is aborted, commands ignored until end of transaction block
ROLLBACK
```

The `SELECT` is refused (`25P02`), and `COMMIT` rolls back. The mug's stock is still 120: the whole transaction was undone.

**A3.**

```sql
BEGIN;
INSERT INTO orders (customer_id, status, total_amount) VALUES (1, 'pending', 12.50) RETURNING id;
SAVEPOINT try_jar;
UPDATE products SET stock = stock - 1 WHERE sku = 'KIT-JAR-GLS';      -- fails
ROLLBACK TO SAVEPOINT try_jar;
UPDATE products SET stock = stock - 1 WHERE sku = 'KIT-MUG-350' RETURNING sku, stock;
RELEASE SAVEPOINT try_jar;
COMMIT;
```

Kept: the order (created before the savepoint) and the mug (taken after rolling back to it). Undone: only the failed jar update. Mug stock 119.

**A4.**

```
 id |   code
----+----------
  1 | WINTER20

ROLLBACK
ERROR:  relation "shop.temp_promo" does not exist
```

The table, its row and its primary key index all disappeared with the rollback.

**A5.** For example 13 and 14 (after a reset: the seed's orders are 1–12). The rolled-back insert used 13, and a sequence never gives a number back, so concurrent transactions never wait for each other to get IDs. After a crash, the next ID can jump further (from 14 to 34 in section 4.2), because the sequence's position is logged a batch of values ahead.

**A6.** `ERROR:  canceling statement due to statement timeout`, which aborts the transaction (`ROLLBACK`). Afterwards `SHOW statement_timeout` is back to `0`: `SET LOCAL` ended with the transaction. With plain `SET` (and a `COMMIT` of a transaction that didn't fail), it would still be `100ms` for every later statement in the session, and through a pool, for the next request on that connection.

**A7.**

1. **Locks and connections**: for 4 seconds the transaction holds the row locks of every product in the cart (section 3.2), so other customers buying those products wait, and it occupies a pooled connection; a few slow calls at once can exhaust the pool.
2. **Inconsistency on failure**: if the label is created and then the `COMMIT` fails or the app crashes, a paid label exists for an order the database rolled back. The reverse can happen too: a timeout reported as a failure, while the provider actually created the label.

Better: transaction 1 reserves stock and records the order as awaiting a label (committed); the API call happens outside any transaction with an idempotency key; transaction 2 records the label or compensates (section 9.3). A background job retries orders stuck in between.

**A8.** B reads the old, committed stock (A's change is invisible). B's `UPDATE` waits on A's row lock (`wait_event = transactionid`). If A rolls back, B's `UPDATE` continues with the **original** value, as if A had never been there; if A commits, B re-reads A's value first (section 3.2).

**A9.** `ALTER TABLE … ADD COLUMN` and `DROP TABLE`: yes, and both are undone by `ROLLBACK`. `CREATE INDEX CONCURRENTLY` and `VACUUM`: no, `cannot run inside a transaction block`.

**A10.** Idle sessions hold whatever locks they took (checkouts, migrations and anything needing those rows wait behind them) and their snapshots stop `VACUUM` from cleaning dead rows anywhere in the database, so tables bloat while they sit there.

```sql
SELECT pid, usename, application_name, now() - xact_start AS open_for, left(query, 60) AS last_query
FROM   pg_stat_activity WHERE state LIKE 'idle in transaction%' ORDER BY xact_start;
SELECT pid, pg_blocking_pids(pid) AS blocked_by, left(query, 60) FROM pg_stat_activity WHERE cardinality(pg_blocking_pids(pid)) > 0;
SELECT pg_terminate_backend(pid) FROM pg_stat_activity
WHERE  state LIKE 'idle in transaction%' AND now() - xact_start > interval '10 minutes';
```

`pg_terminate_backend` ends the session; its transaction rolls back and releases everything. Then fix the cause (the code path that doesn't commit or roll back), set `idle_in_transaction_session_timeout` per role and server-wide, and alert on long transactions (Lesson 15.3).

</details>

---

## Summary

- **Autocommit** made each statement permanent on its own: a failed jar left **two mugs missing and no order**. `BEGIN … COMMIT` makes the steps one unit; in a transaction the same failure **undid the mugs too**.
- Uncommitted changes are **invisible** to other sessions (B saw 120 while A saw 118). Writers of the **same row wait** (`Lock / transactionid`), then re-read the committed row (B continued from 118 to 117).
- **ACID**: atomicity (all or nothing), consistency (constraints hold at every commit), isolation (no half-finished work visible), durability: after a `SIGKILL`, **the committed order survived and the open one was gone**, with WAL replay in 0.06 s.
- After an error, the transaction is **aborted** (`25P02`): every command refused, and **`COMMIT` answers `ROLLBACK`**. Roll back on every error. psql's `ON_ERROR_ROLLBACK on` committed **half a checkout**: never in scripts.
- **Savepoints** undo one step and clear the aborted state. Each costs a subtransaction (188 → 290 ms for 100,000 rows), and the **65th** overflowed the 64-entry cache: not one per row.
- **DDL is transactional**: a table, its changes and its rows vanished with `ROLLBACK`, which is why migrations run with `psql -1`. `VACUUM`, `CREATE INDEX CONCURRENTLY`, `CREATE DATABASE` and `ALTER SYSTEM` refuse to run in a transaction.
- A transaction can't undo **sequence numbers** (14 skipped; **34** after a crash) or anything outside the database; `now()` is the transaction's start time.
- Keep transactions **short**: a forgotten `BEGIN` blocked a checkout until **`idle_in_transaction_session_timeout`** ended it. Use **`SET LOCAL`** for per-transaction timeouts. Call payment providers **between** two short transactions: reserve (`pending`), call, record (`captured`, or `failed` with the stock put back).
- New in the schema: **migration 011** (`shop.payments`); `shop.payments` added to the `TRUNCATE` in `seeds/001_seed_core.sql`.

**Next:** [Lesson 7.2: UPSERT (`ON CONFLICT`) & `MERGE`](2_upsert_on_conflict.md). Syncing inventory from a supplier feed: insert new products, update existing ones and skip unchanged rows in one statement, with `ON CONFLICT`, `EXCLUDED` and the SQL-standard `MERGE`.
