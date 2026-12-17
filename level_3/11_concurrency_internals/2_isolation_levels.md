# Lesson 11.2: Isolation Levels

> **Level:** Advanced · **Time:** about 80 minutes · **Needs:** Lessons 2.3 (the atomic stock guard), 7.1 (transactions, `25P02`), 11.1 (MVCC, snapshots)

## What you'll learn

1. The four **read phenomena** (dirty read, non-repeatable read, phantom read, serialization anomaly) and the SQL-standard **isolation levels** that forbid them
2. How PostgreSQL really implements **`READ COMMITTED`**, **`REPEATABLE READ`** and **`SERIALIZABLE`** (and why `READ UNCOMMITTED` doesn't exist in practice)
3. The **lost update**: how "read the stock in the app, then write it back" oversells the last item, and three ways to stop it
4. Why `READ COMMITTED` **re-checks** a row after waiting, and `REPEATABLE READ` **fails** with `40001` instead
5. **Write skew**: a race that `REPEATABLE READ` can't see, and how `SERIALIZABLE` (SSI) catches it
6. Writing a correct **retry loop** for serialization failures in Node.js
7. How to choose a level, and `READ ONLY DEFERRABLE` for long reports

> 🧪 No migration. Sections 2–5 use `shop.products` in `shopnest_dev` (set one product's stock to `1` and reset with `./seeds/reset.sh` at the end). Section 6 adds a small lab table, `lab.preorders`.

---

## 1. The ShopNest problem

The **Rattan Pendant Light** (`LGT-PND-RTN`) is down to **1** in stock. Nadia and Tanvir both press **Buy** within the same second. The checkout code looks like this:

```js
// checkout v1 (buggy)
await client.query('BEGIN');
const { rows } = await client.query(
  `SELECT stock FROM shop.products WHERE sku = $1`, [sku]);
if (rows[0].stock < 1) throw new Error('Sold out');
// … create the order, call the payment API, etc. …
await client.query(
  `UPDATE shop.products SET stock = $1 WHERE sku = $2`, [rows[0].stock - 1, sku]);
await client.query('COMMIT');
```

Both requests read `stock = 1`, both pass the check, both write `stock = 0`, and both get a confirmation email. ShopNest has sold **one lamp twice**.

It ran inside a transaction, so why didn't "I" in ACID prevent it? Because the **default isolation level** doesn't promise what you probably assumed. This lesson shows exactly what each level promises.

Get the stage ready (as `shopnest_app`):

```sql
UPDATE shop.products SET stock = 1 WHERE sku = 'LGT-PND-RTN';
```

---

## 2. Phenomena and levels

The SQL standard defines isolation levels by which **anomalies** they allow:

| Phenomenon | What happens | Example |
|---|---|---|
| **Dirty read** | You read another transaction's **uncommitted** change | You see `stock = 0` from a checkout that then rolls back |
| **Non-repeatable read** | You read the same row twice in one transaction and get **different values** | Report reads `stock = 1`, later in the same transaction `stock = 4` |
| **Phantom read** | You re-run the same `WHERE` and get **different rows** | `count(*)` of pending orders goes from 7 to 8 mid-report |
| **Serialization anomaly** | The result of concurrent transactions matches **no** one-at-a-time order | Two pre-orders each check "you have 1, limit 2" and both succeed → 3 |

What PostgreSQL actually allows at each level:

| Level | Dirty read | Non-repeatable read | Phantom read | Serialization anomaly |
|---|---|---|---|---|
| `READ UNCOMMITTED` | ❌ never (PostgreSQL treats it as `READ COMMITTED`) | ✅ possible | ✅ possible | ✅ possible |
| **`READ COMMITTED`** (default) | ❌ | ✅ possible | ✅ possible | ✅ possible |
| **`REPEATABLE READ`** | ❌ | ❌ | ❌ (stricter than the standard requires) | ✅ possible |
| **`SERIALIZABLE`** | ❌ | ❌ | ❌ | ❌ |

> 💡 MVCC (Lesson 11.1) makes dirty reads impossible: a snapshot never includes uncommitted transactions. So PostgreSQL has really **three** levels.

### Choosing the level

```sql
BEGIN ISOLATION LEVEL REPEATABLE READ;   -- for one transaction
-- or, as the very first statement after BEGIN:
SET TRANSACTION ISOLATION LEVEL SERIALIZABLE;

SHOW transaction_isolation;               -- check what you're in

-- default for every new transaction in this session / for a role:
SET default_transaction_isolation = 'repeatable read';
ALTER ROLE shopnest_app SET default_transaction_isolation = 'read committed';
```

`SET TRANSACTION` must come **before any query** in the transaction:

```
ERROR:  SET TRANSACTION ISOLATION LEVEL must be called before any query
```

The level decides **when the snapshot is taken**:

| Level | Snapshot |
|---|---|
| `READ COMMITTED` | A **new snapshot for every statement** |
| `REPEATABLE READ` / `SERIALIZABLE` | **One snapshot** at the transaction's **first query**, used until `COMMIT` |

Almost every difference below follows from that one line.

---

## 3. `READ COMMITTED`: each statement sees the latest commits

### 3.1 Non-repeatable read

| Time | Session A | Session B |
|---|---|---|
| 1 | `BEGIN;`<br>`SELECT stock FROM shop.products WHERE sku = 'LGT-PND-RTN';` → **`1`** | |
| 2 | | `UPDATE shop.products SET stock = 4 WHERE sku = 'LGT-PND-RTN';` (autocommit) |
| 3 | `SELECT stock FROM shop.products WHERE sku = 'LGT-PND-RTN';` → **`4`** | |
| 4 | `COMMIT;` | |

Same transaction, same query, different answer: the second `SELECT` took a **fresh snapshot** that includes B's commit. For a checkout that's usually what you want ("show the latest stock"). For a multi-query **report** it's a problem: page 1 and page 2 of the report can disagree.

Set the stock back to `1` before the next test.

### 3.2 The lost update (checkout v1)

Both sessions run checkout v1's SQL. Session B starts 0.3 s after A:

| Time | Session A (Nadia) | Session B (Tanvir) |
|---|---|---|
| 1 | `BEGIN;`<br>`SELECT stock …;` → **`1`** | |
| 2 | | `BEGIN;`<br>`SELECT stock …;` → **`1`** |
| 3 | app: `1 >= 1`, OK!<br>`UPDATE shop.products SET stock = 0 WHERE sku = 'LGT-PND-RTN';` → `UPDATE 1`<br>`COMMIT;` | |
| 4 | | app: `1 >= 1`, OK!<br>`UPDATE shop.products SET stock = 0 WHERE sku = 'LGT-PND-RTN';` → `UPDATE 1`<br>`COMMIT;` |

```
 stock
-------
     0
```

Two buyers, two `UPDATE 1`, two `COMMIT`s, and `stock = 0` looks fine. But **two lamps were sold** and only one existed. Both sessions computed `0` from a value that was already **stale**. (If B had read `stock = 5` and written `4` after A wrote `4`, the decrease from A would simply vanish: a **lost update**.)

`READ COMMITTED` allowed it because each statement was correct **on its own**. The bug is the **gap** between the `SELECT` and the `UPDATE`, where the app made a decision on old data.

### 3.3 Fix 1: let the database do read-check-write in one statement

You've known this since Lesson 2.3:

```sql
BEGIN;
UPDATE shop.products
SET    stock = stock - 1
WHERE  sku = 'LGT-PND-RTN' AND stock >= 1
RETURNING stock;
-- … create the order only if a row came back …
COMMIT;
```

Run it in both sessions (B starts 0.3 s after A, A commits 1 s later):

```
-- Session A
 session | stock
---------+-------
 A       |     0
UPDATE 1

-- Session B (waits for A's COMMIT, then:)
 session | stock
---------+-------
(0 rows)
UPDATE 0
```

B didn't fail and didn't oversell. Here's what happened inside B's `UPDATE`:

1. B found the row and saw it was being updated by A (Lesson 11.1: `xmax` = A's XID), so it **waited**.
2. When A committed, B did **not** give up and did **not** use its old snapshot. In `READ COMMITTED`, PostgreSQL **re-reads the newest version** of that row and **re-checks the `WHERE` clause** on it.
3. The new version has `stock = 0`, so `stock >= 1` is false → the row is skipped → `UPDATE 0`.

The app treats "0 rows" as **sold out**. This is the simplest, fastest correct checkout, and it's what ShopNest uses.

> ⚠️ The re-check only looks at **the row being updated**. If your `WHERE` or `SET` depends on **other** rows (a subquery, a join), those are **not** re-read, and you can still get surprises in `READ COMMITTED`. When the decision needs other rows, use a row lock (Lesson 11.3) or `SERIALIZABLE`.

**Fix 2** is to lock the row before reading it (`SELECT ... FOR UPDATE`, Lesson 11.3). **Fix 3** is a stricter isolation level, next.

---

## 4. `REPEATABLE READ`: one snapshot for the whole transaction

### 4.1 Consistent reads

Repeat test 3.1 with `BEGIN ISOLATION LEVEL REPEATABLE READ;` in Session A:

| Time | Session A (`REPEATABLE READ`) | Session B |
|---|---|---|
| 1 | `SELECT stock …;` → **`1`** | |
| 2 | | `UPDATE shop.products SET stock = 4 …;` (autocommit) |
| 3 | `SELECT stock …;` → still **`1`** | |

A keeps the snapshot from its **first query**. Every query in the transaction sees the database **frozen at that moment**, whatever other sessions commit. That's exactly what a multi-query report needs: the "orders" page and the "revenue" page of the finance report always agree. And thanks to MVCC, it costs no locks. (It does hold back `VACUUM` while it runs, Lesson 11.1, section 8.)

### 4.2 Checkout v1 under `REPEATABLE READ`

Run the buggy checkout from 3.2 again, but with `BEGIN ISOLATION LEVEL REPEATABLE READ;`:

```
-- Session A
 session | seen
---------+------
 A       |    1
UPDATE 1
COMMIT

-- Session B
 session | seen
---------+------
 B       |    1
ERROR:  could not serialize access due to concurrent update
ROLLBACK
```

B's `UPDATE` waited for A, just like before. But now, when A committed, B **could not** simply re-read the newest version: that would break its promise of "everything I see is from my snapshot". So PostgreSQL raises **SQLSTATE `40001` (`serialization_failure`)**, and the transaction is aborted (Lesson 7.1's `25P02` trap: `COMMIT` becomes `ROLLBACK`).

Even the safe guarded `UPDATE ... AND stock >= 1` from 3.3 gets `40001` under `REPEATABLE READ` when another transaction changed the row after B's snapshot:

```
ERROR:  could not serialize access due to concurrent update
```

| Level | What a writer does after waiting for a concurrent update on the same row |
|---|---|
| `READ COMMITTED` | Re-reads the newest version, re-checks `WHERE`, carries on |
| `REPEATABLE READ` / `SERIALIZABLE` | **Fails with `40001`.** The app must **retry the whole transaction** |

So no oversell, but the app **must** catch `40001` and retry (section 7). On retry, B takes a new snapshot, reads `stock = 0` and says "sold out".

---

## 5. Write skew: the race `REPEATABLE READ` can't see

The lost update needs two transactions to write the **same row**. Write skew is sneakier: they read the **same data** but write **different rows**, so nobody ever waits.

### 5.1 The scenario: a per-customer limit

The Rattan Pendant Light comes back as a **limited pre-order: at most 2 per customer**. The rule spans many rows, so a `CHECK` constraint can't express it.

```sql
CREATE SCHEMA IF NOT EXISTS lab;
DROP TABLE IF EXISTS lab.preorders;
CREATE TABLE lab.preorders (
    id          bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    customer_id bigint      NOT NULL,
    sku         text        NOT NULL,
    qty         int         NOT NULL CHECK (qty > 0),
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX preorders_customer_sku_idx ON lab.preorders (customer_id, sku);

-- Rahim (customer 1) already pre-ordered one
INSERT INTO lab.preorders (customer_id, sku, qty) VALUES (1, 'LGT-PND-RTN', 1);
```

Rahim has ShopNest open in **two browser tabs** and clicks **Pre-order** in both. Each tab runs:

```sql
BEGIN ISOLATION LEVEL REPEATABLE READ;

SELECT coalesce(sum(qty), 0) AS already_bought
FROM   lab.preorders
WHERE  customer_id = 1 AND sku = 'LGT-PND-RTN';
-- app: 1 + 1 <= 2, OK!

INSERT INTO lab.preorders (customer_id, sku, qty) VALUES (1, 'LGT-PND-RTN', 1);
COMMIT;
```

### 5.2 Under `REPEATABLE READ`: both succeed

```
-- Tab A                         -- Tab B
 already_bought                   already_bought
----------------                 ----------------
              1                                1
INSERT 0 1                       INSERT 0 1
COMMIT                           COMMIT
```

```
 customer_id |     sku     | total
-------------+-------------+-------
           1 | LGT-PND-RTN |     3
```

**3 lamps, limit 2.** Each tab inserted a **new** row, so there was no row-level conflict to detect. Each snapshot was perfectly consistent. The problem is that the results can't be put in any **serial order**: if A ran fully before B, B would have seen `2` and refused.

### 5.3 Under `SERIALIZABLE`: one of them fails

Change only the first line to `BEGIN ISOLATION LEVEL SERIALIZABLE;` and reset the table to one row:

```
[A]  already_bought
[A] ----------------
[A]               1
[A] INSERT 0 1
[A] COMMIT

[B]  already_bought
[B] ----------------
[B]               1
[B] ERROR:  could not serialize access due to read/write dependencies among transactions
[B] DETAIL:  Reason code: Canceled on identification as a pivot, during write.
[B] HINT:  The transaction might succeed if retried.
[B] ROLLBACK
```

```
 customer_id |     sku     | total
-------------+-------------+-------
           1 | LGT-PND-RTN |     2
```

The limit holds. The error is the same SQLSTATE **`40001`**, and the hint says it plainly: **retry**.

### 5.4 How `SERIALIZABLE` works (SSI)

PostgreSQL uses **Serializable Snapshot Isolation (SSI)**. It's `REPEATABLE READ` plus bookkeeping:

1. Every read takes a **predicate lock** (`SIReadLock`) on what it read: an index range, a page, or a whole table. These "locks" **never block** anyone. They only record "transaction A depends on this data".
2. When transaction B writes something that A **read** (or would have read), PostgreSQL records a **read/write dependency** (`A → B`).
3. If the dependencies form a dangerous pattern (two `rw` edges in a row, the "pivot"), one transaction is **cancelled** with `40001`.

Things to know in practice:

- **No extra blocking.** `SERIALIZABLE` doesn't make readers wait. It makes some transactions **fail** instead.
- **False positives happen.** SSI is conservative: it can cancel a transaction that wasn't really a conflict, especially when a read used a **sequential scan** (the predicate lock covers the whole table). Good indexes on the columns you filter by reduce false positives. That's why `lab.preorders` has `preorders_customer_sku_idx`.
- **All participants must use `SERIALIZABLE`.** A `READ COMMITTED` transaction that writes to the same data isn't tracked, and the guarantee is lost.
- **Read replicas (hot standby) refuse `SERIALIZABLE`** with an error. Use `REPEATABLE READ` for reports that run on a replica.

> 🧭 **Could a constraint do this instead?** Sometimes. "At most **1** per customer" is just `UNIQUE (customer_id, sku)`, always the best answer when it fits (Lesson 3.3). "No overlapping flash sales" is an `EXCLUDE` constraint (Lesson 6.4). `SERIALIZABLE` is for rules like "at most 2" or "total ≤ budget" that no constraint can express.

---

## 6. `40001` means "retry the whole transaction"

A serialization failure isn't a bug in your SQL. It's PostgreSQL saying "I couldn't make this look serial, please run it again". So:

- Retry the **entire** transaction from `BEGIN`, including the reads, because the decision must be made on **fresh** data. Re-running only the failed statement is wrong (and impossible: the transaction is aborted).
- Retry **`40P01` (`deadlock_detected`, Lesson 11.4)** the same way.
- Use a **small, jittered backoff** and a **maximum number of attempts**.
- Keep **side effects outside** the transaction (Lesson 7.1, section 7.2). If you send the confirmation email inside the retried code, a retry sends it twice.
- You **can't** retry from inside PL/pgSQL. The transaction is already aborted, so the loop must live in the **client** (or a procedure that commits, Lesson 8.2).

### A tested Node.js retry helper (`pg` driver)

```js
// db/withSerializableTx.js
const RETRYABLE = new Set(['40001', '40P01']); // serialization_failure, deadlock_detected

async function withSerializableTx(pool, fn, { maxAttempts = 5 } = {}) {
  for (let attempt = 1; ; attempt++) {
    const client = await pool.connect();
    try {
      await client.query('BEGIN ISOLATION LEVEL SERIALIZABLE');
      const result = await fn(client);
      await client.query('COMMIT');
      return result;
    } catch (err) {
      await client.query('ROLLBACK').catch(() => {});
      if (!RETRYABLE.has(err.code) || attempt >= maxAttempts) throw err;
      const delay = Math.random() * 20 * 2 ** attempt; // jittered backoff: up to 40, 80, 160 ms…
      console.log(`  attempt ${attempt} failed with ${err.code}, retrying in ${delay.toFixed(0)} ms`);
      await new Promise((r) => setTimeout(r, delay));
    } finally {
      client.release();
    }
  }
}

// The pre-order, with the limit check inside the retried function
const LIMIT = 2;
function preorder(pool, customerId, sku) {
  return withSerializableTx(pool, async (client) => {
    const { rows } = await client.query(
      `SELECT coalesce(sum(qty), 0)::int AS bought
       FROM lab.preorders WHERE customer_id = $1 AND sku = $2`, [customerId, sku]);
    if (rows[0].bought + 1 > LIMIT) throw new Error(`limit of ${LIMIT} reached`);
    await client.query(
      `INSERT INTO lab.preorders (customer_id, sku, qty) VALUES ($1, $2, 1)`, [customerId, sku]);
    return 'preorder saved';
  });
}
```

Real output from firing two tabs at once with `Promise.all` (with a `pg_sleep(0.5)` between the read and the insert so they overlap), starting from Rahim's one existing pre-order:

```
  attempt 1 failed with 40001, retrying in 37 ms
tab A: preorder saved
tab B: rejected (limit of 2 reached)
total bought: 2
```

Tab B failed once, retried with a fresh snapshot, saw `2`, and got the **correct business answer** ("limit reached") instead of a database error.

---

## 7. `READ ONLY DEFERRABLE`: serializable reports that never fail

A long `SERIALIZABLE` report can be cancelled with `40001` after running for minutes. For read-only work, ask PostgreSQL to **wait for a safe snapshot** first:

```sql
BEGIN ISOLATION LEVEL SERIALIZABLE READ ONLY DEFERRABLE;
SELECT count(*) FROM shop.orders;
-- … the rest of the report …
COMMIT;
```

It may pause briefly at the first query until no conflicting transactions are running. After that it can **never** fail with a serialization error and adds no SSI overhead. For most reports, plain `REPEATABLE READ` (consistent, never cancelled for read-only work) is enough.

---

## 8. Which level should ShopNest use?

| Situation | Level | Why |
|---|---|---|
| Normal web requests, single-row writes | **`READ COMMITTED`** (default) | Fast, no retries. Make writes atomic (`stock = stock - 1 WHERE stock >= 1`) |
| Multi-query report, export, dashboard | **`REPEATABLE READ`** (read-only) | All queries see the same moment; never fails for read-only transactions |
| Read-then-decide on **one** row (checkout, wallet) | `READ COMMITTED` + atomic `UPDATE`, or `SELECT ... FOR UPDATE` (11.3) | Blocking is cheaper than retrying |
| A rule spanning **many** rows that no constraint can express (limits, budgets, "at least one on duty") | **`SERIALIZABLE`** + retry loop | The only level that catches write skew without hand-written locking |
| Read-modify-write in `REPEATABLE READ` | Possible, but **needs a retry loop** for `40001` | |

> 🚨 Raising the level is **not** a free safety upgrade. `REPEATABLE READ` and `SERIALIZABLE` turn races into `40001` errors. Without a retry loop, you've swapped "oversold lamp" for "500 Internal Server Error".

---

## 9. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| "It's in a transaction, so it's safe" | Overselling in `READ COMMITTED` (lost update) | Do read-check-write in **one** statement, or lock the row (11.3) |
| Switching to `SERIALIZABLE` without retries | Random `40001` errors shown to users | Wrap the transaction in a retry helper (section 6) |
| Retrying only the failed statement | `25P02 current transaction is aborted` | Retry from `BEGIN`, re-reading everything |
| Sending emails / calling APIs inside the retried code | Duplicate emails or charges on retry | Do side effects after `COMMIT` (or via a job queue, Lesson 11.3) |
| Mixing levels on the same data | `SERIALIZABLE` misses anomalies | Every transaction that touches that data must be `SERIALIZABLE` |
| Running a 20-minute `REPEATABLE READ` report on the primary | Bloat, `VACUUM` can't clean (Lesson 11.1) | Run long reports on a replica, or split them |
| Expecting `READ UNCOMMITTED` to be faster | It behaves exactly like `READ COMMITTED` | Don't bother with it |
| Using `SET TRANSACTION` after a query | `ERROR: SET TRANSACTION ISOLATION LEVEL must be called before any query` | Use `BEGIN ISOLATION LEVEL …` |

---

## 10. Exercises

Use two `psql` terminals. Start each test with `UPDATE shop.products SET stock = 1 WHERE sku = 'LGT-PND-RTN';`, and run `./seeds/reset.sh` when you finish.

**Q1.** In `READ COMMITTED`, Session A runs `BEGIN;` and `UPDATE shop.products SET stock = stock - 1 WHERE sku = 'LGT-PND-RTN' AND stock >= 1;` but doesn't commit. Session B runs the same `UPDATE` (autocommit). What does B do now, and what does it print after A runs `ROLLBACK` instead of `COMMIT`?

**Q2.** Session A: `BEGIN ISOLATION LEVEL REPEATABLE READ;` and **no query yet**. Session B updates the stock to `4` (autocommit). Session A now runs `SELECT stock ...`. Does A see `1` or `4`? Why?

**Q3.** A finance report runs three queries: count of paid orders, sum of paid totals, and the top 5 products. Which level should it use, and what does it protect against?

**Q4.** Rewrite checkout v1 (section 1) so it can never oversell in `READ COMMITTED`, using **one** SQL statement for the stock part. How does the app know the item is sold out?

**Q5.** The warehouse has a rule: "At least one staff member must be on night duty". Two managers, at the same time, each check `SELECT count(*) FROM staff_shifts WHERE night_duty` (→ 2) and each takes **a different** staff member off night duty. Which phenomenon is this? Which level prevents it?

**Q6.** Your colleague's retry helper retries on **every** error, up to 5 times. What's wrong with that?

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** B **waits** (the row is being updated by A, `wait_event = transactionid`). After A's `ROLLBACK`, B re-reads the newest committed version, which is still `stock = 1`, re-checks `stock >= 1` (true), and prints **`UPDATE 1`**. Stock ends at `0` and exactly one lamp is sold. If A had committed, B would print `UPDATE 0`.

**A2.** **`4`.** The `REPEATABLE READ` snapshot is taken at the **first query**, not at `BEGIN`. B's commit happened before A's first query, so it's in the snapshot. (If you need the snapshot to start earlier, run a query, e.g. `SELECT 1;`, right after `BEGIN`.)

**A3.** `REPEATABLE READ` (`BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;`). All three queries use one snapshot, so the count, the sum and the top 5 describe **the same moment**, even while new orders are being paid. It protects against non-repeatable and phantom reads between the queries. Being read-only, it can't fail with `40001`. (`SERIALIZABLE READ ONLY DEFERRABLE` also works.)

**A4.**

```sql
UPDATE shop.products
SET    stock = stock - 1
WHERE  sku = $1 AND stock >= 1
RETURNING stock;
```

If it returns **0 rows** (`UPDATE 0`), the item is sold out (or the SKU doesn't exist): roll back and show "Sold out". Concurrent buyers queue on the row lock, and each re-checks `stock >= 1` against the newest committed value.

**A5.** **Write skew** (a serialization anomaly): both read the same set, each updates a **different** row, so there's no row conflict and both commit, leaving 0 on duty. `READ COMMITTED` and `REPEATABLE READ` both allow it. **`SERIALIZABLE`** prevents it (one manager gets `40001` and, on retry, sees only 1 on duty). The alternative is explicit locking: `SELECT ... FROM staff_shifts WHERE night_duty FOR UPDATE` (Lesson 11.3) so the second manager waits.

**A6.** Most errors **aren't** transient: a `CHECK` violation (`23514`), a unique violation (`23505`), a syntax error or "limit reached" will fail the same way 5 times, wasting time and hiding the real error. Retry only on **`40001`** and **`40P01`** (some teams add connection errors), and rethrow everything else immediately.

</details>

---

## Summary

- PostgreSQL has three real levels. **`READ COMMITTED`** (default) takes a **new snapshot per statement**. **`REPEATABLE READ`** and **`SERIALIZABLE`** take **one snapshot per transaction**.
- A transaction alone doesn't stop a **lost update**: "`SELECT` in the app, then `UPDATE` with the computed value" oversells in `READ COMMITTED`.
- In `READ COMMITTED`, a writer that waited **re-reads the newest row version and re-checks `WHERE`**. That's why `SET stock = stock - 1 WHERE stock >= 1` is safe.
- In `REPEATABLE READ` / `SERIALIZABLE`, the same situation raises **`40001` could not serialize access**. The app must **retry the whole transaction**.
- **Write skew** (different rows written from the same reads) slips through `REPEATABLE READ`. **`SERIALIZABLE` (SSI)** detects it with non-blocking predicate locks.
- Prefer a **constraint** when one fits (`UNIQUE`, `EXCLUDE`, `CHECK`). Use `SERIALIZABLE` for multi-row rules that no constraint can express.
- Reports: `REPEATABLE READ READ ONLY`, or `SERIALIZABLE READ ONLY DEFERRABLE`.

**Next:** [Lesson 11.3: Locking](3_locking.md). Row locks (`FOR UPDATE`, `FOR NO KEY UPDATE`, `FOR SHARE`, `FOR KEY SHARE`), table locks and the dangerous migration lock queue, and a real job queue for order emails built on `SELECT ... FOR UPDATE SKIP LOCKED`.
