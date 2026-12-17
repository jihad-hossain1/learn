# Lesson 7.1: Transactions & ACID

> **Level:** Intermediate · **Time:** about 75 minutes · **Needs:** Lessons 2.3 (`INSERT`/`UPDATE`, `RETURNING`), 3.2 (foreign keys), 3.3 (`CHECK` constraints), 3.4 (`order_items`)

## What you'll learn

1. Why running multi-step work as separate statements corrupts your database (**partial failure** during checkout)
2. **Autocommit** vs explicit transactions: **`BEGIN`**, **`COMMIT`**, **`ROLLBACK`**
3. **ACID** — what Atomicity, Consistency, Isolation, and Durability actually mean in PostgreSQL
4. **The aborted-transaction trap (`25P02`):** why one error inside a transaction blocks every command after it, and why `COMMIT` silently becomes `ROLLBACK`
5. **Savepoints** (`SAVEPOINT`, `ROLLBACK TO SAVEPOINT`, `RELEASE SAVEPOINT`) for partial rollbacks — and why you shouldn't create thousands of them
6. **Transactional DDL:** why PostgreSQL lets you roll back `CREATE TABLE` / `ALTER TABLE` (and the few commands that can't)
7. **What transactions do NOT roll back:** sequence gaps and external API calls (why you **never** call Stripe inside an open DB transaction)
8. **`SET LOCAL`**, `statement_timeout`, and why `idle in transaction` sessions are dangerous

> 🆕 **New section, new folder:** `level_2/7_transactions_data_integrity/`. This lesson adds **migration 011** (`shop.payments`, section 0). Remember to add `shop.payments` to the `TRUNCATE` line in `seeds/001_seed_core.sql` so `./seeds/reset.sh` keeps working.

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

Apply it in a transaction:

```bash
psql -h localhost -U shopnest_app -d shopnest_dev \
     -v ON_ERROR_STOP=1 -1 -f migrations/011_payments.sql
```

Add `shop.payments` to the `TRUNCATE` list in `seeds/001_seed_core.sql` (because `payments` references `orders`), then reset:

```bash
./seeds/reset.sh
```

---

## 1. The ShopNest problem

Rahim clicks **Place Order** with two items in his cart:
- 2 × `Ceramic Mug` (`KIT-MUG-350`, `$12.50`, stock: `120`)
- 1 × `Glass Storage Jar` (`KIT-JAR-GLS`, `$7.50`, stock: `0` — just sold out!)

A naive checkout runs four statements one after another, without a transaction:

```sql
-- Step 1: deduct stock for item 1
UPDATE products SET stock = stock - 2 WHERE sku = 'KIT-MUG-350';   -- ✅ succeeds! stock is now 118

-- Step 2: deduct stock for item 2
UPDATE products SET stock = stock - 1 WHERE sku = 'KIT-JAR-GLS';   -- ❌ FAILS! CHECK (stock >= 0)

-- Step 3 & 4 never run (create order, insert order_items, record payment)
```

Look at the mess left behind:
- **No order exists** for Rahim.
- **2 Ceramic Mugs vanished from inventory** (`120 → 118`) with no order to account for them.
- Or suppose step 3 succeeded (order created) and step 4 crashed (network blip, server restart): now you have an order with **no payment** or **no line items**.

By default, PostgreSQL runs in **autocommit mode**: every individual statement is wrapped in its own tiny transaction and committed immediately when it finishes. Once step 1 commits, step 2 failing cannot undo step 1.

**Explicit transactions** group all the steps into **one indivisible unit of work**: either every step succeeds together, or none of them happen.

---

## 2. `BEGIN`, `COMMIT`, and `ROLLBACK`

Wrap the checkout steps in `BEGIN` … `COMMIT`:

```sql
BEGIN;

-- 1. Deduct stock for both items
UPDATE products SET stock = stock - 2 WHERE sku = 'KIT-MUG-350' RETURNING sku, stock;
UPDATE products SET stock = stock - 1 WHERE sku = 'LGT-PND-RTN' RETURNING sku, stock;

-- 2. Create the order, its lines, and the payment record
WITH new_order AS (
    INSERT INTO orders (customer_id, status, total_amount)
    VALUES (1, 'paid', 2 * 12.50 + 1 * 129.00)
    RETURNING id
),
items AS (
    INSERT INTO order_items (order_id, product_id, quantity, unit_price)
    SELECT o.id, p.id, v.qty, p.price
    FROM   new_order o
    CROSS  JOIN (VALUES ('KIT-MUG-350', 2), ('LGT-PND-RTN', 1)) AS v(sku, qty)
    JOIN   products p ON p.sku = v.sku
)
INSERT INTO payments (order_id, amount, status, provider_ref)
SELECT id, 154.00, 'captured', 'pay_demo_001'
FROM   new_order
RETURNING id, order_id, amount, status;

COMMIT;
```

```
     sku     | stock
-------------+-------
 KIT-MUG-350 |   118
(1 row)

     sku     | stock
-------------+-------
 LGT-PND-RTN |     4
(1 row)

 id | order_id | amount |  status
----+----------+--------+----------
  1 |       13 | 154.00 | captured
(1 row)

COMMIT
```

### What other sessions see while it's running

Open **two** `psql` terminals side by side to see this for yourself:

| Time | Session A (checkout) | Session B (storefront) |
|---|---|---|
| 1 | `BEGIN;` | |
| 2 | `UPDATE products SET stock = stock - 2 WHERE sku = 'KIT-MUG-350';` | |
| 3 | `SELECT stock FROM products WHERE sku = 'KIT-MUG-350';` → **`118`** | `SELECT stock FROM products WHERE sku = 'KIT-MUG-350';` → **`120`** |
| 4 | `COMMIT;` | |
| 5 | | `SELECT stock FROM products WHERE sku = 'KIT-MUG-350';` → **`118`** |

- **Inside the transaction**, Session A sees its own uncommitted changes (`118`).
- **Outside the transaction**, Session B never sees half-finished work — it sees `120` until Session A commits, and then `118` atomically.
- If Session A runs **`ROLLBACK;`** (or disconnects before committing!), PostgreSQL discards all uncommitted changes and Session B never knew anything happened.

> 💡 **Read-only transactions:** If a transaction only reads data (e.g., generating a multi-query report), you can start it with `BEGIN READ ONLY;`. PostgreSQL will reject any accidental `INSERT`/`UPDATE`/`DELETE` inside it.

---

## 3. ACID — what each letter means in PostgreSQL

You've probably heard "PostgreSQL is ACID-compliant." Here is what each letter concretely buys ShopNest:

| Letter | Meaning | ShopNest checkout example |
|---|---|---|
| **A — Atomicity** | **All or nothing.** Every statement in the transaction commits together, or all of them are undone. | If item 2 is out of stock, item 1's stock deduction is rolled back too. |
| **C — Consistency** | Every rule the database knows about (`NOT NULL`, `CHECK`, `UNIQUE`, foreign keys, exclusion constraints) must hold when the transaction commits. | `CHECK (stock >= 0)` can never be violated; an `order_items` row can never point to a nonexistent order. |
| **I — Isolation** | Concurrent transactions don't see each other's half-finished work. | Another customer checking stock never sees a deducted mug with no order. *(Lesson 11.2 covers isolation levels in depth — including how two concurrent buyers fighting for the last item behave!)* |
| **D — Durability** | Once `COMMIT` returns `OK`, the data is written to the **Write-Ahead Log (WAL)** on disk and survives a crash or power cut. | If the server loses power 1 millisecond after `COMMIT`, Rahim's paid order is still there when Postgres restarts. *(Lesson 11.7 covers WAL internals.)* |

### A quick note on **deferred constraints** (`DEFERRABLE`)

Normally PostgreSQL checks every constraint **immediately** after each statement. Occasionally two rows depend on each other (for example, swapping two unique display positions, or inserting a circular foreign key).

If a `UNIQUE` or `FOREIGN KEY` constraint is declared **`DEFERRABLE INITIALLY DEFERRED`**, PostgreSQL waits until **`COMMIT`** to check it — so Consistency still holds at commit time, even if the intermediate state temporarily broke uniqueness. *(Note: `NOT NULL` and `CHECK` constraints cannot be deferred.)*

---

## 4. The aborted-transaction trap (`25P02`)

Now try the failed checkout from section 1 **inside** a transaction:

```sql
BEGIN;

UPDATE products SET stock = stock - 1 WHERE sku = 'KIT-MUG-350';
-- UPDATE 1

UPDATE products SET stock = stock - 1 WHERE sku = 'KIT-JAR-GLS';
-- ERROR:  new row for relation "products" violates check constraint "products_stock_chk"
-- DETAIL:  Failing row contains (..., KIT-JAR-GLS, Glass Storage Jar, ..., -1).

SELECT 1;
-- ERROR:  current transaction is aborted, commands ignored until end of transaction block

COMMIT;
-- ROLLBACK
```

Look closely at the last two lines — they trip up almost everyone coming from MySQL:

1. **Once any statement errors inside a transaction, PostgreSQL puts the transaction in the *aborted* state (`SQLSTATE 25P02`).**
2. Every subsequent command — even a harmless `SELECT 1;` — is **ignored** with `ERROR: current transaction is aborted, commands ignored until end of transaction block`.
3. Even if you type **`COMMIT;`**, PostgreSQL refuses to commit partial work and prints **`ROLLBACK`** instead!

Check `KIT-MUG-350`'s stock afterwards: it's completely untouched! Atomicity worked.

> ⚠️ **Why this matters in app code:** In Node.js / Python / Go, if you catch a SQL error inside a `try/catch` block inside a transaction and try to run another query on the same connection without rolling back first, you will get `25P02: current transaction is aborted`. Either **`ROLLBACK` the whole transaction** in your `catch` block, or use a **savepoint** (next section).

---

## 5. Savepoints: partial rollback inside a transaction

Sometimes you *want* to try a risky or optional step inside a transaction, and if it fails, **undo only that step** and keep the rest of the transaction alive.

That's what **`SAVEPOINT`** is for:

```sql
BEGIN;

-- Create the order
INSERT INTO orders (customer_id, status, total_amount)
VALUES (1, 'pending', 12.50)
RETURNING id;

-- Mark a checkpoint before trying an optional/risky step
SAVEPOINT before_optional_jar;

UPDATE products SET stock = stock - 1 WHERE sku = 'KIT-JAR-GLS';
-- ERROR:  new row for relation "products" violates check constraint "products_stock_chk"

-- Undo ONLY back to the savepoint (exits the aborted state!)
ROLLBACK TO SAVEPOINT before_optional_jar;

-- Now the transaction is healthy again — continue with the in-stock item
UPDATE products SET stock = stock - 1 WHERE sku = 'KIT-MUG-350'
RETURNING sku, stock;

-- Clean up the savepoint once you no longer need it
RELEASE SAVEPOINT before_optional_jar;

COMMIT;
```

```
 id
----
 14
(1 row)

SAVEPOINT
ERROR:  new row for relation "products" violates check constraint "products_stock_chk"
ROLLBACK
     sku     | stock
-------------+-------
 KIT-MUG-350 |   117
(1 row)

RELEASE
COMMIT
```

Three rules to remember about savepoints:
- **`ROLLBACK TO SAVEPOINT name`** undoes everything after `name`, clears the aborted state, and **keeps the savepoint itself** (you can roll back to it again).
- **`RELEASE SAVEPOINT name`** destroys the savepoint and keeps all changes made after it (it does *not* commit the outer transaction — only `COMMIT` does that).
- **Nesting works:** you can create `sp1`, then `sp2` inside `sp1`. Rolling back to `sp1` also discards `sp2`.

> ⚠️ **Performance trap — don't put a `SAVEPOINT` inside a 10,000-row loop!** Each savepoint creates a **subtransaction** with its own transaction ID. PostgreSQL caches at most **64** active subtransaction IDs per session; once a transaction exceeds 64 subtransactions under concurrency, PostgreSQL spills to `pg_subtrans` on disk and performance can fall off a cliff. For bulk imports that need to skip duplicates, use **`INSERT … ON CONFLICT`** (Lesson 7.2) instead of a savepoint per row!

---

## 6. Transactional DDL (a PostgreSQL superpower)

In MySQL and Oracle, running `ALTER TABLE` or `CREATE TABLE` **implicitly commits** any open transaction — if step 2 of your migration fails, step 1 is already permanently applied and you're left with a half-migrated schema.

In PostgreSQL, **almost all DDL is fully transactional**:

```sql
BEGIN;

CREATE TABLE shop.scratch_test (id int PRIMARY KEY, note text);
ALTER TABLE shop.scratch_test ADD COLUMN created_at timestamptz DEFAULT now();

-- Oops, changed our mind (or a later migration step failed)
ROLLBACK;

SELECT * FROM shop.scratch_test;
-- ERROR:  relation "shop.scratch_test" does not exist
```

That is why every migration in this course has used:

```bash
psql -v ON_ERROR_STOP=1 -1 -f migrations/011_payments.sql
```

`-1` (`--single-transaction`) wraps the entire `.sql` file in `BEGIN` … `COMMIT`. If line 40 fails, lines 1–39 roll back cleanly — **zero half-applied migrations**.

### The few commands that CANNOT run inside a transaction block

PostgreSQL will reject these with `ERROR: ... cannot run inside a transaction block`:
- `CREATE DATABASE` / `DROP DATABASE`
- `VACUUM`
- `CREATE INDEX CONCURRENTLY` / `DROP INDEX CONCURRENTLY` (Lesson 12.4)
- `ALTER SYSTEM`

---

## 7. What transactions do NOT roll back

Two things surprise developers when they assume `ROLLBACK` rewinds the universe:

### 7.1 Sequences (`IDENTITY` / `SERIAL`) leave gaps

Watch what happens to `orders.id` when an insert rolls back:

```sql
BEGIN;
INSERT INTO orders (customer_id, status, total_amount)
VALUES (2, 'pending', 12.50)
RETURNING id;
-- id = 15
ROLLBACK;

INSERT INTO orders (customer_id, status, total_amount)
VALUES (2, 'pending', 12.50)
RETURNING id;
-- id = 16   (15 is gone forever!)
```

**This is by design.** If rolling back rewound a sequence, every other session trying to `INSERT` into `orders` would have to **wait** until your transaction finished — destroying write throughput. Never assume `id` values are gapless (if you need gapless invoice numbers for legal/tax reasons, that's a separate locked counter table, not `IDENTITY`).

### 7.2 External side effects (payment APIs, emails, webhooks)

PostgreSQL can only roll back **database changes**. It cannot un-charge a credit card at Stripe or un-send an email!

**❌ Never do this (anti-pattern):**

```
BEGIN;
  UPDATE products SET stock = stock - 2 ...;   -- holds a row lock on Ceramic Mug!
  INSERT INTO orders ...;
  await stripe.charges.create(...);            -- ⏳ takes 2–10 seconds over the internet!
  INSERT INTO payments ...;
COMMIT;
```

Two disasters happen here:
1. **Lock contention & connection exhaustion:** while Stripe takes 3 seconds (or hangs for 30 seconds!), your DB connection is pinned and `Ceramic Mug`'s row is **locked**, blocking every other customer trying to buy a mug!
2. **Split-brain on crash:** if Stripe succeeds and *then* your app crashes before `COMMIT`, the customer was charged and PostgreSQL rolled back the order.

**✅ The production pattern (short transactions + state machine):**

1. **Transaction 1 (fast, < 5 ms):** Reserve stock, create the order with `status = 'pending'`, create a `payments` row with `status = 'pending'`, and **`COMMIT`**.
2. **Outside any DB transaction:** Call Stripe/payment gateway (passing an **idempotency key** like `order.public_id`).
3. **Transaction 2 (fast, < 5 ms):**
   - If payment succeeded → update `payments.status = 'captured'` and `orders.status = 'paid'`, **`COMMIT`**.
   - If payment failed → update `payments.status = 'failed'`, `orders.status = 'cancelled'`, and **restore `products.stock`**, **`COMMIT`**.

*(Lesson 16.1 builds this exact checkout flow in Node.js!)*

---

## 8. Transaction timeouts & `idle in transaction`

One of the most common production incidents in PostgreSQL is a bug in app code that runs `BEGIN`, does a query, throws an unhandled exception (or waits on a user), and **forgets to `COMMIT` or `ROLLBACK`**.

The connection sits in state **`idle in transaction`**:
- It holds onto any row/table locks it already acquired (blocking other requests!).
- It holds a database snapshot open, which prevents **`VACUUM`** from cleaning up dead rows across the **entire database** (causing table bloat — Lesson 11.6).

### Protecting yourself with timeouts and `SET LOCAL`

Use **`SET LOCAL`** to apply a setting **only for the current transaction** (it automatically resets on `COMMIT` or `ROLLBACK`):

```sql
BEGIN;
SET LOCAL statement_timeout = '2s';       -- cancel any single query taking > 2s
SET LOCAL lock_timeout      = '1s';       -- don't wait > 1s for a lock
SHOW statement_timeout;
-- 2s
COMMIT;

SHOW statement_timeout;
-- 0   (back to session default!)
```

And on the server or role (Lesson 15.1), always set **`idle_in_transaction_session_timeout`** (for example, `'30s'` or `'1min'`) so PostgreSQL automatically kills any session that forgets to close its transaction:

```sql
-- Check currently idle-in-transaction sessions (DBA essential!)
SELECT pid, usename, state, xact_start, query
FROM   pg_stat_activity
WHERE  state = 'idle in transaction';
```

---

## 9. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Multi-step checkout without `BEGIN … COMMIT` | Stock vanishes or half an order is saved when step 2 fails | Wrap all related DB writes in one transaction |
| Ignoring `25P02` (`current transaction is aborted`) | Every query after an error fails; `COMMIT` silently rolls back | `ROLLBACK` in your `catch` block, or use a `SAVEPOINT` |
| Putting a `SAVEPOINT` inside a large loop (1,000+ iterations) | Subtransaction overflow → severe slowdown under concurrency | Use `INSERT … ON CONFLICT` (Lesson 7.2) or validate in bulk |
| Calling Stripe / HTTP APIs inside an open DB transaction | Row locks held for seconds, connection pool exhausted, split-brain on crash | Short DB transaction to create `'pending'` order → call API → short DB transaction to finalize |
| Assuming `IDENTITY` IDs have no gaps | Broken reports or invoice numbering after rollbacks | Accept gaps in surrogate keys; use a separate counter if gapless numbers are legally required |
| Leaving a transaction open (`idle in transaction`) | Blocked queries, blocked `VACUUM`, table bloat | Always `COMMIT`/`ROLLBACK` in `finally`; set `idle_in_transaction_session_timeout` |
| Running `CREATE INDEX CONCURRENTLY` inside `psql -1` | `ERROR: CREATE INDEX CONCURRENTLY cannot run inside a transaction block` | Run concurrent index builds outside a transaction block |
| Using `SET statement_timeout` instead of `SET LOCAL` in a pooled connection | Timeout leaks to the next request on that pooled connection | Use `SET LOCAL` inside a transaction |

---

## 10. Exercises

Make sure migration 011 is applied and run `./seeds/reset.sh`. Wrap experimental changes in `BEGIN … ROLLBACK` (or re-run `./seeds/reset.sh` afterwards).

**Q1.** Write a single transaction for Nadia (`customer_id = 3`) buying **3 × `Ceramic Mug` (`KIT-MUG-350`)** at its current price: deduct stock, insert the order (`status = 'paid'`), insert the `order_items` row, and insert a `payments` row (`status = 'captured'`, `provider_ref = 'pay_nadia_001'`). Verify all four tables updated cleanly, then reset with `./seeds/reset.sh`.

**Q2.** Reproduce the **aborted-transaction trap**: start a transaction, deduct 1 from `KIT-MUG-350`, then try to deduct 1 from `KIT-JAR-GLS` (stock 0), then run `SELECT count(*) FROM products;`, then run `COMMIT;`. What happened to `KIT-MUG-350`'s stock?

**Q3.** Start a transaction that creates an order for `customer_id = 1` (`total_amount = 12.50`), sets a savepoint `try_jar`, tries to deduct 1 from `KIT-JAR-GLS` (fails), rolls back to `try_jar`, deducts 1 from `KIT-MUG-350` instead, releases `try_jar`, and commits. Verify the order exists and `KIT-MUG-350` dropped by 1.

**Q4.** Prove **transactional DDL**: inside `BEGIN … ROLLBACK`, create a table `shop.temp_promo (id int PRIMARY KEY, code text)`, insert a row, verify it's visible inside the transaction, then `ROLLBACK` and verify the table no longer exists.

**Q5.** Demonstrate a **sequence gap**: insert a row into `shop.orders` inside `BEGIN … ROLLBACK` using `RETURNING id`, then insert another row outside (and commit or roll back). What two IDs did you get, and why didn't the second one reuse the first?

**Q6.** Inside a transaction, use `SET LOCAL statement_timeout = '100ms'` and run `SELECT pg_sleep(1);`. What error do you get? After rolling back, verify `SHOW statement_timeout;` is back to its original value.

**Q7.** A junior developer writes a checkout endpoint that opens `BEGIN`, deducts stock, calls an external shipping-label API (takes 4 seconds), and then `COMMIT`s. Give **two** concrete reasons this will break ShopNest in production, and describe the better design.

**Q8.** Explain the difference between `ROLLBACK`, `ROLLBACK TO SAVEPOINT sp1`, and `RELEASE SAVEPOINT sp1`. Which one(s) end the outer transaction?

**Q9.** Which of these commands can run inside `BEGIN … COMMIT` in PostgreSQL?
1. `ALTER TABLE shop.products ADD COLUMN barcode text;`
2. `CREATE INDEX CONCURRENTLY products_price_idx ON shop.products (price);`
3. `DROP TABLE shop.payments;`
4. `VACUUM shop.products;`

**Q10. (Scenario)** Your monitoring alert fires: `pg_stat_activity` shows 12 connections in state `idle in transaction` for 45 minutes. Why is this an emergency even if those connections are using 0% CPU? What PostgreSQL setting prevents it from happening again?

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
BEGIN;

UPDATE products
SET    stock = stock - 3
WHERE  sku = 'KIT-MUG-350'
RETURNING sku, stock;

WITH item AS (
    SELECT id, price FROM products WHERE sku = 'KIT-MUG-350'
),
new_order AS (
    INSERT INTO orders (customer_id, status, total_amount)
    SELECT 3, 'paid', 3 * price FROM item
    RETURNING id, total_amount
),
new_line AS (
    INSERT INTO order_items (order_id, product_id, quantity, unit_price)
    SELECT o.id, i.id, 3, i.price
    FROM   new_order o, item i
)
INSERT INTO payments (order_id, amount, status, provider_ref)
SELECT id, total_amount, 'captured', 'pay_nadia_001'
FROM   new_order
RETURNING id, order_id, amount, status;

COMMIT;
```

**A2.**
```sql
BEGIN;
UPDATE products SET stock = stock - 1 WHERE sku = 'KIT-MUG-350';   -- UPDATE 1
UPDATE products SET stock = stock - 1 WHERE sku = 'KIT-JAR-GLS';   -- ERROR: violates check constraint "products_stock_chk"
SELECT count(*) FROM products;                                      -- ERROR: current transaction is aborted...
COMMIT;                                                             -- prints ROLLBACK
```
`KIT-MUG-350`'s stock stayed at `120` — the entire transaction rolled back atomically, even though we typed `COMMIT`.

**A3.**
```sql
BEGIN;

INSERT INTO orders (customer_id, status, total_amount)
VALUES (1, 'pending', 12.50)
RETURNING id;

SAVEPOINT try_jar;
UPDATE products SET stock = stock - 1 WHERE sku = 'KIT-JAR-GLS';   -- fails
ROLLBACK TO SAVEPOINT try_jar;

UPDATE products SET stock = stock - 1 WHERE sku = 'KIT-MUG-350'
RETURNING sku, stock;

RELEASE SAVEPOINT try_jar;
COMMIT;
```
The order is committed and `KIT-MUG-350` stock is `119`.

**A4.**
```sql
BEGIN;
CREATE TABLE shop.temp_promo (id int PRIMARY KEY, code text);
INSERT INTO shop.temp_promo VALUES (1, 'WINTER20');
SELECT * FROM shop.temp_promo;   -- returns (1, WINTER20)
ROLLBACK;

SELECT * FROM shop.temp_promo;
-- ERROR:  relation "shop.temp_promo" does not exist
```

**A5.**
```sql
BEGIN;
INSERT INTO orders (customer_id, status, total_amount)
VALUES (2, 'pending', 12.50)
RETURNING id;   -- e.g. 13
ROLLBACK;

BEGIN;
INSERT INTO orders (customer_id, status, total_amount)
VALUES (2, 'pending', 12.50)
RETURNING id;   -- 14 (13 was skipped)
ROLLBACK;
```
Sequences are **non-transactional** on purpose: once `nextval()` hands out `13`, it never rewinds, so concurrent transactions don't have to lock and wait on each other to get IDs.

**A6.**
```sql
BEGIN;
SET LOCAL statement_timeout = '100ms';
SELECT pg_sleep(1);
-- ERROR:  canceling statement due to statement timeout
ROLLBACK;

SHOW statement_timeout;
-- 0
```

**A7.**
1. **Lock contention & pool exhaustion:** holding a transaction open for 4 seconds keeps row locks on every product in the cart (blocking other buyers of those products) and ties up a DB connection from the pool for 4 seconds.
2. **Split-brain on failure:** if the shipping API succeeds and creates a paid label, then the DB `COMMIT` fails (or the app crashes), the database rolls back while the external shipping label still exists.

**Better design:** Commit a fast DB transaction that reserves stock and creates a `'pending'` order → call the external API outside any DB transaction (with an idempotency key) → run a second fast DB transaction to save the label / mark `'paid'` (or compensate and restore stock if it failed).

**A8.**
- **`ROLLBACK`** ends the **entire** outer transaction and undoes all changes since `BEGIN`.
- **`ROLLBACK TO SAVEPOINT sp1`** undoes only the changes after `sp1`, clears the aborted state, and **keeps the outer transaction open** (and keeps `sp1`).
- **`RELEASE SAVEPOINT sp1`** discards the savepoint marker and keeps its changes, while **keeping the outer transaction open** (nothing is committed until `COMMIT`).
Only **`ROLLBACK`** (and `COMMIT`) ends the outer transaction.

**A9.**
- **1 (`ALTER TABLE`)** and **3 (`DROP TABLE`)** CAN run inside `BEGIN … COMMIT` (transactional DDL).
- **2 (`CREATE INDEX CONCURRENTLY`)** and **4 (`VACUUM`)** CANNOT run inside a transaction block.

**A10.**
Even at 0% CPU, `idle in transaction` sessions:
1. **Hold locks** acquired earlier in the transaction, blocking other queries and migrations.
2. **Hold a snapshot open**, preventing `VACUUM` from reclaiming dead tuples anywhere in the database (causing runaway table bloat).

Set **`idle_in_transaction_session_timeout`** (e.g. `30s`–`1min`) so PostgreSQL automatically terminates abandoned transactions.

</details>

---

## Summary

- **Autocommit** commits every statement individually; wrap multi-step work in **`BEGIN` … `COMMIT`** so it succeeds or fails as one unit (**Atomicity**).
- **ACID:** Atomicity (all-or-nothing), Consistency (constraints hold at commit), Isolation (no half-finished reads), Durability (WAL on disk after `COMMIT`).
- Any error inside a transaction puts it in the **aborted state (`25P02`)**: all further commands fail, and `COMMIT` becomes `ROLLBACK`.
- Use **`SAVEPOINT` / `ROLLBACK TO SAVEPOINT` / `RELEASE SAVEPOINT`** for partial rollbacks — but never inside large loops (subtransaction limit).
- PostgreSQL supports **transactional DDL** (why `psql -1` makes migrations safe), except for a few commands like `VACUUM` and `CREATE INDEX CONCURRENTLY`.
- **Sequences** and **external API calls** never roll back — keep transactions short and never call external HTTP/payment APIs while holding a DB transaction open.
- Use **`SET LOCAL`** for per-transaction timeouts, and configure **`idle_in_transaction_session_timeout`** to kill forgotten transactions.
- New in the schema: **migration 011** (`shop.payments`). Add `shop.payments` to the `TRUNCATE` in `seeds/001_seed_core.sql`.

**Next:** [Lesson 7.2: UPSERT (`ON CONFLICT`) & `MERGE`](2_upsert_on_conflict.md). Syncing inventory from a supplier feed — insert new products, update existing ones, `EXCLUDED`, `DO NOTHING`, conditional updates, and SQL-standard `MERGE`.
