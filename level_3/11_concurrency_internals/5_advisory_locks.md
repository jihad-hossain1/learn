# Lesson 11.5: Advisory Locks

> **Level:** Advanced · **Time:** about 50 minutes · **Needs:** Lessons 11.2 (write skew, `lab.preorders`), 11.3 (email job queue and reaper, `pg_locks`), 11.4 (lock order)

## What you'll learn

1. What an **advisory lock** is: a lock on a **number** that means whatever your app decides
2. **Session-level** (`pg_advisory_lock`) vs **transaction-level** (`pg_advisory_xact_lock`) locks, and **try** vs **blocking** variants
3. Turning names into keys with `hashtextextended()`, and the two-key form
4. **Only one cron job at a time**: a tested Node.js `runExclusive()` helper
5. **Serializing work per customer** (the pre-order limit from Lesson 11.2) without `SERIALIZABLE`
6. The traps: lock **stacking**, locks that survive `ROLLBACK`, **connection poolers**, and advisory locks inside big queries

> 🧪 No migration. Uses `shop.email_jobs` (migration 017) and `lab.preorders` (Lesson 11.2, section 5.1; recreate it if you dropped it).

---

## 1. The ShopNest problem

Lesson 11.3 needs a **reaper** that puts stuck email jobs back to `pending` every minute. ShopNest runs **three app servers**, and each one has the same cron schedule. At 10:00:00 all three start the reaper. Today that's merely wasteful. Tomorrow's jobs are worse:

- the **nightly sales report** emails the finance team three times,
- the **stock sync** with the warehouse runs three times in parallel and fights over the same rows,
- the **daily settlement** with the payment provider gets charged three times.

You need "only one instance at a time", across servers. There's no row to lock ("the reaper" isn't a row), and you don't want a lock table that someone has to clean up after a crash. PostgreSQL has a lock for exactly this.

---

## 2. Advisory locks: locks on numbers

An **advisory lock** is a lock on a **64-bit number** (or a pair of 32-bit numbers). PostgreSQL attaches no meaning to it. It never locks a row or table. It only guarantees that **two sessions can't hold the same number exclusively at once**. "Advisory" means the app must cooperate: code that doesn't ask for the lock isn't stopped by it.

The functions come in a grid:

| | Waits until free | Returns `true`/`false` at once |
|---|---|---|
| **Session-level** (held until unlocked or disconnect) | `pg_advisory_lock(key)` | `pg_try_advisory_lock(key)` |
| **Transaction-level** (held until `COMMIT`/`ROLLBACK`) | `pg_advisory_xact_lock(key)` | `pg_try_advisory_xact_lock(key)` |

- Release a session lock with `pg_advisory_unlock(key)`, or all of yours with `pg_advisory_unlock_all()`. Transaction locks **can't** be released early.
- Each has a `_shared` variant (`pg_advisory_lock_shared`, …). Shared holders don't block each other, only exclusive ones. You'll rarely need it.
- They are **fast** (in shared memory, like table locks), they show up in **`pg_locks`**, and they're **released automatically** if the connection dies.

### Choosing keys

Keys are numbers, but you think in names. Hash the name into a `bigint`:

```sql
SELECT hashtext('shopnest:email_jobs_reaper')              AS key,
       hashtextextended('shopnest:email_jobs_reaper', 0)   AS key64;
```

```
    key     |        key64
------------+---------------------
 1138999220 | 6374657313028161460
```

Use **`hashtextextended(name, 0)`** (64-bit): with only 32 bits, two names are more likely to collide. Prefix every name with your app (`shopnest:`) so you don't clash with other apps or extensions on the same database.

The **two-key form** `pg_advisory_lock(int4, int4)` is handy for "kind + id" pairs, e.g. `pg_advisory_lock(1, 42)` for "lock type 1, customer 42". The one-key and two-key forms are **separate key spaces**: `pg_advisory_lock(1, 42)` doesn't conflict with `pg_advisory_lock(42)`. In `pg_locks` you can tell them apart by `objsubid` (`1` = one bigint key, `2` = two int4 keys).

---

## 3. Only one cron job at a time

### 3.1 In SQL

```sql
SELECT pg_try_advisory_lock(hashtextextended('shopnest:email_jobs_reaper', 0)) AS got_lock;
-- if got_lock: run the job, then
SELECT pg_advisory_unlock(hashtextextended('shopnest:email_jobs_reaper', 0));
-- if not: someone else is running it; skip this round
```

Two cron runs, 0.3 s apart (run 1 holds the lock for 1.5 s):

```
[run 1]  got_lock |     at
[run 1] ----------+------------
[run 1]  t        | 17:59:27.5

[run 2]  got_lock |     at
[run 2] ----------+------------
[run 2]  f        | 17:59:27.8
```

While run 1 holds it, `pg_locks` shows the lock and its owner:

```sql
SELECT l.locktype, l.classid, l.objid, l.objsubid, l.mode, l.granted, l.pid, a.application_name
FROM   pg_locks l
JOIN   pg_stat_activity a USING (pid)
WHERE  l.locktype = 'advisory';
```

```
 locktype | classid |   objid    | objsubid |     mode      | granted |  pid   | application_name
----------+---------+------------+----------+---------------+---------+--------+------------------
 advisory |       0 | 1138999220 |        1 | ExclusiveLock | t       | 147860 | psql
```

(The 64-bit key is split into `classid` = high 32 bits and `objid` = low 32 bits.)

**Try or wait?** For cron jobs use **`pg_try_…`**: if another server is already running the job, this server should **skip**, not queue up and run it a second time right after. The blocking `pg_advisory_lock(key)` waits, like a row lock:

```
-- another session holds pg_advisory_lock(42) for 1 s
SELECT pg_advisory_lock(42);
Time: 801.097 ms
```

Use the blocking form when every caller **must** do the work, just not at the same time (section 4).

### 3.2 A tested Node.js helper

```js
// jobs/runExclusive.js
async function runExclusive(pool, jobName, fn) {
  const client = await pool.connect(); // ONE connection for lock, work and unlock
  try {
    const { rows } = await client.query(
      `SELECT pg_try_advisory_lock(hashtextextended($1, 0)) AS got`, [jobName]);
    if (!rows[0].got) {
      console.log(`${jobName}: another instance is running, skipping`);
      return;
    }
    try {
      await fn(client);
    } finally {
      await client.query(`SELECT pg_advisory_unlock(hashtextextended($1, 0))`, [jobName]);
    }
  } finally {
    client.release();
  }
}

// The reaper from Lesson 11.3, section 7.3
async function reaper(client) {
  const { rowCount } = await client.query(`
    UPDATE shop.email_jobs
    SET    status = 'pending', locked_at = NULL, locked_by = NULL
    WHERE  status = 'processing' AND locked_at < now() - interval '10 minutes'`);
  console.log(`email_jobs_reaper: reset ${rowCount} stuck jobs`);
}

// every minute, on every server:
// runExclusive(pool, 'shopnest:email_jobs_reaper', reaper);
```

Real output from firing it twice at the same moment with `Promise.all` (the reaper had a 1-second `pg_sleep` added so the runs overlap):

```
shopnest:email_jobs_reaper: another instance is running, skipping
email_jobs_reaper: reset 0 stuck jobs
```

Why the helper is written this way:

- **One client for everything.** A session lock belongs to a **connection**. With `pool.query(...)`, the lock and the unlock could run on **different** pooled connections. The unlock then fails with a warning, and the lock stays held by an idle pooled connection, so the job never runs again until that connection closes.
- **`finally` unlocks**, even if the job throws. Otherwise the lock goes back to the pool, still held, with the connection.
- The work runs **outside** one big transaction, so a long job doesn't hold back `VACUUM` (Lesson 11.1). Each statement in `fn` commits on its own.

### 3.3 If the server dies mid-job

A session lock lives as long as the **connection**. If the app server crashes, its TCP connection closes, the backend ends, and the lock is **released automatically**. Simulated with `pg_terminate_backend`:

```sql
SELECT pg_try_advisory_lock(99);                -- another session holds it → f
SELECT pg_terminate_backend(pid)
FROM   pg_locks WHERE locktype = 'advisory' AND objid = 99;   -- "crash" the holder → t
SELECT pg_try_advisory_lock(99);                -- → t
```

No stale lock rows to clean up, unlike a `cron_locks` table with a `locked_until` column. (If the network dies without closing the connection, it can take until TCP keepalive notices. Set `tcp_keepalives_idle` or the driver's keepalive option to keep that short.)

---

## 4. Serializing work per customer

Lesson 11.2 used `SERIALIZABLE` to enforce "at most 2 Rattan Pendant Lights per customer". An advisory lock gives the same safety in plain `READ COMMITTED`: make all pre-orders **for the same customer** take turns, while different customers still run in parallel.

```sql
BEGIN;

-- wait for any other pre-order by customer 1 to finish
SELECT pg_advisory_xact_lock(hashtextextended('shopnest:preorder:customer:' || 1, 0));

SELECT coalesce(sum(qty), 0) AS already_bought
FROM   lab.preorders
WHERE  customer_id = 1 AND sku = 'LGT-PND-RTN';

-- app: already_bought + 1 <= 2 ?
INSERT INTO lab.preorders (customer_id, sku, qty)
VALUES (1, 'LGT-PND-RTN', 1);

COMMIT;   -- releases the advisory lock
```

Here the lock is **transaction-level** (`_xact_`), so it's released at `COMMIT` or `ROLLBACK`, and there's nothing to forget.

Rahim's two tabs again, starting from one existing pre-order (in the real run, the `INSERT` also re-checks the limit in its `WHERE`):

```
[A]  pg_advisory_xact_lock
[A] Time: 0.329 ms
[A]  already_bought
[A]               1
[A] INSERT 0 1
[A] COMMIT

[B]  pg_advisory_xact_lock
[B] Time: 402.311 ms
[B]  already_bought
[B]               2
[B] INSERT 0 0
[B] COMMIT
```

```
 sum
-----
   2
```

Tab B **waited 0.4 s** at the lock, then read the count **after** A's commit (`2`) and refused. Because B's `SELECT` runs after the wait, `READ COMMITTED` gives it a fresh snapshot that includes A's row.

| | `SERIALIZABLE` (Lesson 11.2) | Advisory lock |
|---|---|---|
| Conflicts | Detected afterwards → `40001` → **retry** | Prevented up front → **wait** |
| Covers | Every read/write automatically | Only code paths that **take the lock** |
| Cost | Predicate-lock bookkeeping on every transaction | One lock call |
| Risk | Forgetting the retry loop | Forgetting the lock in one code path (an admin tool, a script) |

> ⚠️ The guarantee only holds if **every** code path that inserts pre-orders takes the same lock. Put the lock inside one function (e.g. a `shop.place_preorder()` SQL function) so it can't be skipped.

> ⚠️ The advisory lock must be taken **before** the read it protects, and in `READ COMMITTED`. In `REPEATABLE READ`, the snapshot is taken at the first query, so if anything ran before the lock, B would still see the old count after waiting.

---

## 5. Traps

### 5.1 Session locks ignore transactions

```sql
BEGIN;
SELECT pg_advisory_lock(7);
ROLLBACK;

SELECT count(*) AS still_held
FROM   pg_locks WHERE locktype = 'advisory' AND pid = pg_backend_pid();
```

```
 still_held
------------
          1
```

A session lock survives `ROLLBACK` (and `COMMIT`). Only `pg_advisory_unlock`, `pg_advisory_unlock_all` or disconnecting releases it. The `_xact_` versions behave the way you'd expect:

```sql
BEGIN;
SELECT pg_advisory_xact_lock(7);   -- held_in_tx = 1
COMMIT;                            -- after_commit = 0
```

And you can't unlock a transaction lock by hand:

```
SELECT pg_advisory_unlock(7);   -- after pg_advisory_xact_lock(7)
WARNING:  you don't own a lock of type ExclusiveLock
 pg_advisory_unlock
--------------------
 f
```

### 5.2 Locks stack

Taking the same session lock twice in one session **succeeds** (it doesn't deadlock with itself), but then it needs **two** unlocks:

```sql
SELECT pg_advisory_lock(7);
SELECT pg_advisory_lock(7);
SELECT pg_advisory_unlock(7) AS first_unlock;    -- t, but still held!
SELECT pg_advisory_unlock(7) AS second_unlock;   -- t, now released
SELECT pg_advisory_unlock(7) AS third_unlock;    -- f + WARNING: you don't own a lock of type ExclusiveLock
```

If a retry path locks again without unlocking, the lock stays held "forever". `pg_advisory_unlock_all()` is the reset button.

### 5.3 Connection poolers

With **PgBouncer in transaction mode** (common in production), consecutive transactions from one app connection can run on **different** server connections:

- A **session** lock taken in one transaction may be held by a server connection that another client gets next, and your unlock may run on a different server connection. Locks leak, and jobs stop running.
- **Transaction** locks (`pg_advisory_xact_lock`) are safe: they live and die inside one transaction, which always runs on one server connection.

So behind a transaction pooler, either use `_xact_` locks (and keep the job inside one transaction, or take the lock in each transaction), or run cron jobs on a **direct** connection to PostgreSQL that bypasses the pooler.

### 5.4 Advisory locks inside big queries

```sql
-- ⚠️ don't
SELECT id FROM shop.email_jobs
WHERE  pg_try_advisory_lock(id)
LIMIT  3;
```

The planner may evaluate `pg_try_advisory_lock(id)` on **more rows than it returns** (and in any order), so you can end up holding locks on rows you never saw. For queues, use `FOR UPDATE SKIP LOCKED` (Lesson 11.3), which was built for this.

### 5.5 Deadlocks still apply

Two sessions that take advisory locks **1 then 2** and **2 then 1** deadlock exactly like rows (Lesson 11.4), with the same `40P01`. Same fix: a consistent order.

---

## 6. When to use what

| Need | Tool |
|---|---|
| Only one instance of a cron job / migration / sync | `pg_try_advisory_lock` (session) or `pg_try_advisory_xact_lock` |
| Serialize work per **entity that isn't a single row** (customer, seller, SKU family) | `pg_advisory_xact_lock(key)` |
| Protect one existing row | `SELECT ... FOR NO KEY UPDATE` (Lesson 11.3) |
| Many workers sharing a queue | `FOR UPDATE SKIP LOCKED` (Lesson 11.3) |
| A rule spanning many rows, everywhere, automatically | A constraint, or `SERIALIZABLE` (Lesson 11.2) |

---

## 7. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Lock and unlock through `pool.query()` | `WARNING: you don't own a lock`, job never runs again | Use one checked-out client for lock, work and unlock |
| No `finally` around the job | A failed run keeps the lock; later runs always skip | Unlock in `finally`, or use an `_xact_` lock |
| Session locks behind PgBouncer transaction mode | Leaked locks, jobs silently stop | `_xact_` locks, or a direct connection for jobs |
| 32-bit `hashtext()` keys from short names | Rare collisions between unrelated jobs | `hashtextextended(name, 0)` with an app prefix |
| Expecting `ROLLBACK` to release a session lock | Lock still in `pg_locks` | `pg_advisory_unlock`, or use `pg_advisory_xact_lock` |
| Locking twice, unlocking once | Lock "stuck" | Count your locks, or `pg_advisory_unlock_all()` |
| Using an advisory lock where a constraint fits | One forgotten code path breaks the rule | `UNIQUE`/`EXCLUDE`/`CHECK` first (Lessons 3.3, 6.4) |
| Calling `pg_try_advisory_lock(id)` in a `WHERE` with `LIMIT` | Locks on rows you never returned | `FOR UPDATE SKIP LOCKED` |

---

## 8. Exercises

**Q1.** In two terminals, run `SELECT pg_advisory_lock(100);` in Session A, then `SELECT pg_try_advisory_lock(100);` and `SELECT pg_advisory_lock(100);` in Session B. What does each return? What happens to B's blocking call when A runs `\q`?

**Q2.** Write a query that lists every advisory lock currently held or awaited, with the PID, `granted`, how long that session has been connected, and its current query.

**Q3.** The nightly report must never run twice at once, and the app uses PgBouncer in **transaction mode**. The report is one long `SELECT` plus an `INSERT INTO report_runs`. Write the SQL using a lock that's safe behind the pooler.

**Q4.** Lock "seller 7, payout" with the two-key form. Can it conflict with `pg_advisory_lock(7)`? Show with `pg_locks` how the two-key lock looks (`classid`, `objid`, `objsubid`).

**Q5.** Rahim's pre-order lock uses the key `'shopnest:preorder:customer:' || customer_id`. Why not `pg_advisory_xact_lock(customer_id)` directly? Give one risk.

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** `pg_try_advisory_lock(100)` returns **`f`** at once. `pg_advisory_lock(100)` **blocks**. When A quits, its backend ends, the lock is released, and B's call returns (an empty result: the function returns `void`). B now holds it.

**A2.**

```sql
SELECT l.pid, l.granted, l.classid, l.objid, l.objsubid,
       now() - a.backend_start AS connected_for,
       a.state, left(a.query, 60) AS query
FROM   pg_locks l
JOIN   pg_stat_activity a USING (pid)
WHERE  l.locktype = 'advisory'
ORDER  BY l.granted, a.backend_start;
```

**A3.** Use a **transaction-level** try-lock, and do the whole report inside that one transaction:

```sql
BEGIN;
SELECT pg_try_advisory_xact_lock(hashtextextended('shopnest:nightly_report', 0)) AS got_lock;
-- if false: ROLLBACK and skip
-- … the report SELECT …
INSERT INTO report_runs (name, finished_at) VALUES ('nightly', now());
COMMIT;   -- releases the lock
```

A transaction always runs on one server connection, even behind a transaction-mode pooler, and the lock can't leak past `COMMIT`/`ROLLBACK`. (It is one long transaction, so keep an eye on `VACUUM`, Lesson 11.1, or run the report on a replica.)

**A4.**

```sql
SELECT pg_advisory_lock(7, 1);       -- 7 = seller id, 1 = "payout" (your own lock-type code)
SELECT pg_try_advisory_lock(7);      -- different key space → t
SELECT classid, objid, objsubid
FROM   pg_locks
WHERE  locktype = 'advisory' AND pid = pg_backend_pid()
ORDER  BY objsubid DESC;
```

```
 classid | objid | objsubid
---------+-------+----------
       7 |     1 |        2
       0 |     7 |        1
```

They **don't** conflict: the two-key lock is stored as `classid = 7, objid = 1, objsubid = 2`, and the one-key lock `7` as `classid = 0, objid = 7, objsubid = 1`. Different `objsubid`, different lock. (Run `pg_try_advisory_lock(7)` from a **second** session to see that it isn't blocked either.)

**A5.** Bare numbers share **one key space for the whole database**. `pg_advisory_xact_lock(42)` for "customer 42's pre-orders" would also block (and be blocked by) any other code that locks `42` for a different meaning: product 42, seller 42, a cron job whose hash happens to be 42. That causes mysterious waits, and even deadlocks across unrelated features. A namespaced, hashed name keeps meanings apart (or use the two-key form with a fixed type code per feature).

</details>

---

## Summary

- **Advisory locks** lock a **number** that your app gives a meaning. They never lock rows or tables, and only cooperating code respects them.
- **Session** locks (`pg_advisory_lock`) last until unlocked or disconnect, and **survive `COMMIT`/`ROLLBACK`**. **Transaction** locks (`pg_advisory_xact_lock`) end with the transaction.
- **Try** variants return `true`/`false` at once (cron: skip if busy). **Blocking** variants wait (per-entity serialization).
- Make keys from names with **`hashtextextended('app:feature:id', 0)`**. The two-key form is a separate key space.
- Cron recipe: one dedicated connection → `pg_try_advisory_lock` → job → unlock in `finally`. A crashed holder's lock disappears with its connection.
- Per-customer serialization with `pg_advisory_xact_lock` gives `SERIALIZABLE`-like safety for one rule, with **waits instead of retries**, as long as every code path takes the lock.
- Traps: lock **stacking**, session locks behind **transaction-mode poolers**, and `pg_try_advisory_lock()` inside a `WHERE ... LIMIT`.

**Next:** [Lesson 11.6: VACUUM, Autovacuum & Bloat](6_vacuum_autovacuum_bloat.md). The `orders` table is 10 GB but only 1 GB of it is live data. You'll measure bloat with `pgstattuple`, tune autovacuum per table, use fillfactor for HOT updates, and keep XID wraparound far away.
