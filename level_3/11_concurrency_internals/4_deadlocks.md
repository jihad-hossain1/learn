# Lesson 11.4: Deadlocks

> **Level:** Advanced · **Time:** about 50 minutes · **Needs:** Lessons 11.1 (writers wait on `transactionid`), 11.2 (retry loop for `40001`/`40P01`), 11.3 (row lock modes, `pg_blocking_pids`)

## What you'll learn

1. What a **deadlock** is, and why waiting alone (Lesson 11.3) can never resolve one
2. How to **reproduce** a deadlock between two ShopNest checkouts
3. How PostgreSQL **detects** it (`deadlock_timeout`), picks a victim, and what the client and the **server log** say
4. The main fix: **take locks in a consistent order**
5. Two other ShopNest deadlocks: **lock upgrades** (`FOR SHARE` → `UPDATE`) and different tables in different orders
6. Monitoring: `pg_stat_database.deadlocks`, `log_lock_waits`, and why `40P01` belongs in your retry list

> 🧪 No migration. Uses `shop.products` in `shopnest_dev`. Run `./seeds/reset.sh` afterwards to restore stock.

---

## 1. The ShopNest problem

Two customers check out at the same moment:

- **Nadia's cart:** 2 × Ceramic Mug (`KIT-MUG-350`), then 1 × Table Lamp (`LGT-LMP-TBL`)
- **Tanvir's cart:** 1 × Table Lamp, then 3 × Ceramic Mug

The checkout decrements stock line by line, in **cart order**, inside one transaction. Most days that's fine. On sale days the error tracker now and then shows:

```
ERROR:  deadlock detected
```

and the order fails. Nobody did anything wrong in their own transaction. The problem is the **order** in which the two transactions take locks.

---

## 2. What a deadlock is

In Lesson 11.3, a blocked transaction simply **waits** until the holder commits. A deadlock is a wait that can never end:

```
Nadia (A) holds: Mug row        wants: Lamp row  ──┐
                                                   │  A waits for B
Tanvir (B) holds: Lamp row      wants: Mug row  ◄──┘  B waits for A
```

A waits for B to finish, and B waits for A to finish. Neither will ever commit, so neither lock is ever released. Some outside party has to break the cycle by **killing one of them**. In PostgreSQL, that's the **deadlock detector**.

---

## 3. Reproduce it

Open two `psql` terminals. Each step is one statement. The stock values come from the seed (mug `120`, table lamp `22`).

| Time | Session A (Nadia) | Session B (Tanvir) |
|---|---|---|
| 1 | `BEGIN;`<br>`UPDATE shop.products SET stock = stock - 2 WHERE sku = 'KIT-MUG-350';` → `UPDATE 1` (locks the **mug**) | |
| 2 | | `BEGIN;`<br>`UPDATE shop.products SET stock = stock - 1 WHERE sku = 'LGT-LMP-TBL';` → `UPDATE 1` (locks the **lamp**) |
| 3 | `UPDATE shop.products SET stock = stock - 1 WHERE sku = 'LGT-LMP-TBL';` → **waits for B** | |
| 4 | | `UPDATE shop.products SET stock = stock - 3 WHERE sku = 'KIT-MUG-350';` → **waits for A** → deadlock! |
| 5 | about 1 second later, one of them gets an error | |

In a real run, Session A got the error **1 second** after it started waiting:

```
[A] ERROR:  deadlock detected
[A] DETAIL:  Process 147677 waits for ShareLock on transaction 103132; blocked by process 147681.
[A] Process 147681 waits for ShareLock on transaction 103131; blocked by process 147677.
[A] HINT:  See server log for query details.
[A] CONTEXT:  while updating tuple (0,42) in relation "products"
[A] Time: 1000.541 ms (00:01.001)
[A] SQLSTATE 40P01
[A] ROLLBACK
```

and Session B, freed from the wait, carried on:

```
[B] UPDATE 1
[B] Time: 799.324 ms
[B] COMMIT
```

Final stock:

```
  1 | KIT-MUG-350 | 117
 12 | LGT-LMP-TBL |  21
```

That's `120 − 3` and `22 − 1`: **only Tanvir's order** went through. Nadia's whole transaction, including her first `UPDATE` of the mug, was rolled back.

### Reading the error

- `waits for ShareLock on transaction 103132`: a writer waiting for another transaction to finish, which you met in Lesson 11.1 as `wait_event = transactionid`. Row-lock waits always look like this.
- The two `DETAIL` lines are the **cycle**: 147677 → 147681 → 147677.
- **SQLSTATE `40P01` (`deadlock_detected`)**: the victim's transaction is aborted (Lesson 7.1's `25P02` trap), so `COMMIT` becomes `ROLLBACK`.
- `HINT: See server log for query details.` The client doesn't show the **other** session's query (it might belong to another user). The server log has both.

### The server log

The server log entry (find the file with `SELECT * FROM pg_ls_logdir();` as a superuser, or look in the `log/` folder of the data directory) adds the query each process was running:

```
2026-12-17 17:58:49.311 +06 [147677] ERROR:  deadlock detected
2026-12-17 17:58:49.311 +06 [147677] DETAIL:  Process 147677 waits for ShareLock on transaction 103132; blocked by process 147681.
	Process 147681 waits for ShareLock on transaction 103131; blocked by process 147677.
	Process 147677: UPDATE shop.products SET stock = stock - 1 WHERE sku = 'LGT-LMP-TBL';
	Process 147681: UPDATE shop.products SET stock = stock - 3 WHERE sku = 'KIT-MUG-350';
2026-12-17 17:58:49.311 +06 [147677] CONTEXT:  while updating tuple (0,42) in relation "products"
2026-12-17 17:58:49.311 +06 [147677] STATEMENT:  UPDATE shop.products SET stock = stock - 1 WHERE sku = 'LGT-LMP-TBL';
```

It shows the statement each one was **waiting in**, not the earlier statement that took the first lock. You have to work out the "first locked X, then wanted Y" part from your code.

---

## 4. How PostgreSQL detects deadlocks

Checking for cycles on every lock wait would be expensive, and most waits end quickly on their own. So PostgreSQL waits **`deadlock_timeout`** first (default **`1s`**). Only a session that has been waiting that long runs the deadlock check, looking for a cycle in the "who waits for whom" graph.

- If there's a cycle, **the session that ran the check** is cancelled with `40P01`. Here that was A, because A started waiting first and so reached its 1-second mark first.
- PostgreSQL doesn't pick the "cheapest" victim. Don't design around which side wins.
- Each deadlock costs the survivors at least `deadlock_timeout` of waiting. That's 1 second added to Tanvir's checkout.

```sql
SHOW deadlock_timeout;   -- 1s
```

> 💡 Don't lower `deadlock_timeout` to "find deadlocks faster". It makes every normal lock wait over that time run the (costly) check. Fix the lock order instead.

---

## 5. The fix: always lock in the same order

A deadlock needs a **cycle**. If every transaction takes its locks in the **same global order** (for example by ascending primary key), a cycle is impossible: whoever gets the first lock in the order goes first, and the others queue behind.

### 5.1 Lock all cart products up front, sorted by `id`

```sql
BEGIN;

-- 1. lock every product in the cart, lowest id first
SELECT id, sku, stock
FROM   shop.products
WHERE  sku IN ('KIT-MUG-350', 'LGT-LMP-TBL')
ORDER  BY id
FOR NO KEY UPDATE;

-- 2. now update in any order you like: you already hold all the locks
UPDATE shop.products SET stock = stock - 2 WHERE sku = 'KIT-MUG-350';
UPDATE shop.products SET stock = stock - 1 WHERE sku = 'LGT-LMP-TBL';

COMMIT;
```

With `ORDER BY`, PostgreSQL locks the rows **in the sorted order** (the `LockRows` step runs after the sort). Tanvir's transaction runs the same `SELECT`, with his SKUs in a different order in the `IN` list, but the sort gives the same order: mug (id 1), then lamp (id 12).

Real run: A holds the locks for 1.5 s. B starts 0.2 s later:

```
[A]  id |     sku     | stock
[A] ----+-------------+-------
[A]   1 | KIT-MUG-350 |   117
[A]  12 | LGT-LMP-TBL |    21
[A] Time: 0.678 ms
…
[A] COMMIT

[B]  id |     sku     | stock
[B] ----+-------------+-------
[B]   1 | KIT-MUG-350 |   115
[B]  12 | LGT-LMP-TBL |    20
[B] Time: 1303.818 ms (00:01.304)
[B] UPDATE 1
[B] UPDATE 1
[B] COMMIT
```

B **waited** 1.3 s on the mug (the first row in the order) while holding **nothing**, then got both rows with A's changes already applied. No deadlock, and both orders succeeded.

You also get a natural place for the stock check: step 1 returns the current stock of every cart line, so the app can say "Only 1 Table Lamp left" before changing anything.

> 🧭 Any consistent order works (by `id`, by SKU, by table name then id). Pick one, write it down, and use it **everywhere** that locks more than one row: checkout, refunds, stock transfers, admin bulk edits.

### 5.2 What about one multi-row `UPDATE`?

```sql
UPDATE shop.products p
SET    stock = p.stock - c.qty
FROM   (VALUES ('LGT-LMP-TBL', 1), ('KIT-MUG-350', 3)) AS c(sku, qty)
WHERE  p.sku = c.sku;
```

One statement still locks rows **one at a time**, in whatever order the **plan** visits them: physical order for a Seq Scan, index order for an Index Scan, something else for a hash join. Two such statements usually agree, but the plan can change with table size and statistics. It's much less risky than line-by-line updates in cart order, but it **isn't guaranteed**. When it must never deadlock, lock with `ORDER BY ... FOR NO KEY UPDATE` first (5.1).

---

## 6. Two more ShopNest deadlocks

### 6.1 The lock upgrade: `FOR SHARE`, then `UPDATE`

A developer "protects" the stock check with a shared lock:

```sql
BEGIN;
SELECT stock FROM shop.products WHERE sku = 'DEC-VAS-TER' FOR SHARE;   -- check stock
UPDATE shop.products SET stock = stock - 1 WHERE sku = 'DEC-VAS-TER';  -- then sell
COMMIT;
```

Two buyers of the Terracotta Vase, 0.1 s apart:

```
[A]  stock
[A]      8
[A] ERROR:  deadlock detected
[A] DETAIL:  Process 147769 waits for ShareLock on transaction 103136; blocked by process 147775.
[A] Process 147775 waits for ShareLock on transaction 103135; blocked by process 147769.

[B]  stock
[B]      8
[B] UPDATE 1
[B] COMMIT
```

**One row, two sessions, and still a deadlock.** `FOR SHARE` doesn't conflict with `FOR SHARE` (Lesson 11.3, section 3.2), so both got it. Then each one's `UPDATE` needs `FOR NO KEY UPDATE`, which conflicts with the **other's** share lock. Each waits for the other to release its share lock. That's a cycle.

**Fix:** if you're going to update the row, take the **update-strength lock from the start**:

```sql
SELECT stock FROM shop.products WHERE sku = 'DEC-VAS-TER' FOR NO KEY UPDATE;
```

Same test, same timing:

```
[A]  stock
[A]      7
[A] UPDATE 1
[A] COMMIT
[B]  stock
[B]      6
[B] UPDATE 1
[B] COMMIT
```

B simply waited, then read the stock **after** A's sale (`6`, Lesson 11.2's `READ COMMITTED` re-read). Or skip the `SELECT` and use the atomic `UPDATE ... WHERE stock >= 1` (Lesson 11.2, section 3.3), which takes only one lock.

> 🚨 **Rule:** never lock a row weakly and then "upgrade" it in the same transaction. Two transactions doing the same upgrade deadlock each other.

### 6.2 Different tables in different orders

The same cycle across **tables**:

- **Checkout:** `UPDATE shop.orders …` (mark paid), then `UPDATE shop.products …` (decrement stock)
- **Admin "cancel order" tool:** `UPDATE shop.products …` (restock), then `UPDATE shop.orders …` (mark cancelled)

If both touch the same order and product at the same time, they deadlock just like section 3. Fix it the same way: a **documented order** for the whole codebase, for example *orders → order_items → products → payments*. With triggers (Lesson 8.3) it's easy to miss that an `UPDATE` on one table also writes to another (`audit_log`), so include trigger side effects when you think about order.

### 6.3 Other sources (rarer)

- **Unique-key inserts:** two transactions insert the same pair of unique keys in opposite orders. The second insert of each waits to see if the other's conflicting row commits.
- **Advisory locks** (Lesson 11.5) taken in different orders.
- **Table locks:** two transactions that each `LOCK TABLE` (or run DDL on) two tables in opposite orders.

The cure is always the same: **consistent order**, **fewer locks**, **shorter transactions**.

---

## 7. Living with deadlocks: retry and monitor

Even with careful ordering, a big codebase will occasionally deadlock. Treat `40P01` like `40001`:

- **Retry the whole transaction** (Lesson 11.2's `withSerializableTx` helper already retries both `40001` and `40P01`; use the same loop for `READ COMMITTED` transactions).
- **Count them**, so a new deadlock-prone code path shows up as a trend:

```sql
SELECT datname, deadlocks
FROM   pg_stat_database
WHERE  datname = current_database();
```

```
 deadlocks
-----------
         1
```

(The counter is per database and only goes up. Graph it, and alert when it grows.)

- **Log long lock waits**, so you see the *near*-deadlocks and lock queues too:

```sql
ALTER SYSTEM SET log_lock_waits = on;   -- superuser, then SELECT pg_reload_conf();
```

Any lock wait longer than `deadlock_timeout` is then logged, and logged again when the lock is finally acquired. From the fixed checkout in 5.1:

```
LOG:  process 147761 still waiting for ShareLock on transaction 103133 after 1000.029 ms
DETAIL:  Process holding the lock: 147757. Wait queue: 147761.
CONTEXT:  while locking tuple (0,45) in relation "products"
STATEMENT:  SELECT id, sku, stock FROM shop.products WHERE sku IN ('LGT-LMP-TBL', 'KIT-MUG-350') ORDER BY id FOR NO KEY UPDATE;
LOG:  process 147761 acquired ShareLock on transaction 103133 after 1303.011 ms
```

That's no error, but it tells you checkouts are queuing on hot product rows for over a second. That's worth knowing on sale day.

---

## 8. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Updating cart lines in **cart order** | Occasional `40P01` on busy days | Lock all rows first with `ORDER BY id FOR NO KEY UPDATE` |
| `SELECT ... FOR SHARE` then `UPDATE` the same row | Deadlock between two buyers of **one** product | Lock with `FOR NO KEY UPDATE` from the start, or use one atomic `UPDATE` |
| Different code paths touching tables in different orders | Deadlocks between checkout and admin tools | One documented table order for the whole codebase |
| Not retrying `40P01` | User sees an error for a transient conflict | Retry the whole transaction, like `40001` |
| Lowering `deadlock_timeout` to 10 ms | More CPU on every lock wait; the deadlocks still happen | Leave it at `1s`; fix the order |
| Long transactions holding many locks | More overlap, so more deadlocks and longer waits | Keep transactions short; no external calls inside (Lesson 7.1) |
| Reading only the client error | You only see your own query | Read the **server log**: it shows both queries |

---

## 9. Exercises

**Q1.** Reproduce the deadlock from section 3, but start Session **B's** second `UPDATE` first (swap steps 3 and 4). Which session becomes the victim now, and why?

**Q2.** Rewrite this refund code so it can't deadlock with the fixed checkout from 5.1. It restocks two products in the order they appear in the order:

```sql
BEGIN;
UPDATE shop.products SET stock = stock + 1 WHERE id = 12;
UPDATE shop.products SET stock = stock + 2 WHERE id = 1;
COMMIT;
```

**Q3.** Two admins edit two products at once. Admin X runs `SELECT ... WHERE id IN (3, 7) ORDER BY id FOR UPDATE`, admin Y runs the same with `ORDER BY id DESC`. Can they deadlock? What if both used `ORDER BY id`?

**Q4.** A teammate says: "We don't need lock ordering, we'll just retry on `40P01`." Give two reasons why ordering is still better.

**Q5.** Your error tracker shows a burst of `deadlock detected` at 10:00 every day, when a stock sync job runs. Where do you look, and what are you looking for?

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** Now **B** waits first (B wants the mug, held by A), so B reaches `deadlock_timeout` first, runs the deadlock check, finds the cycle and is cancelled with `40P01`. A then gets the lamp and commits. The victim is usually the session that has been waiting **longest**, because it runs the check first.

**A2.** Lock in ascending `id` order first, the same order as the checkout:

```sql
BEGIN;
SELECT id FROM shop.products WHERE id IN (12, 1) ORDER BY id FOR NO KEY UPDATE;
UPDATE shop.products SET stock = stock + 1 WHERE id = 12;
UPDATE shop.products SET stock = stock + 2 WHERE id = 1;
COMMIT;
```

(Updating in `id` order, `1` then `12`, without the `SELECT` would also work. The explicit lock step makes the rule visible and keeps working when someone adds a third line.)

**A3.** **Yes**, they can deadlock: X locks 3 then wants 7, Y locks 7 then wants 3. With the **same** `ORDER BY id`, both try to lock 3 first. One gets it and the other waits on row 3 **holding nothing**, so no cycle is possible.

**A4.** (1) Every deadlock costs at least `deadlock_timeout` (1 s) of waiting for the survivor, plus the victim's wasted work and retry: slow checkouts exactly when the shop is busiest. (2) Under heavy load, retries can deadlock again and again, and after the last attempt the user sees an error anyway. (Also, any side effects done before the failure must be safe to repeat.) Retry is the **safety net**; ordering is the **fix**.

**A5.** The **server log** around 10:00: each `deadlock detected` entry lists both processes' queries, so you can see which sync statement and which app statement are in the cycle. You're looking for two code paths that lock the same rows (or tables) in **opposite orders**, for example the sync updating products in SKU order while checkouts lock by `id`, or the sync updating `products` then `orders` while the app does `orders` then `products`. Make the sync use the same order (and smaller batches), and turn on `log_lock_waits` to see the waits that don't quite deadlock.

</details>

---

## Summary

- A **deadlock** is a cycle of waits (A waits for B, B waits for A). Waiting alone never ends it.
- After **`deadlock_timeout`** (1 s), a waiting session checks for a cycle. If it finds one, it is cancelled with **`40P01` `deadlock detected`** and its whole transaction is rolled back. The client error shows the cycle; the **server log** shows both queries.
- **Main fix:** take locks in **one consistent order** everywhere. For many rows: `SELECT ... ORDER BY id FOR NO KEY UPDATE` first, then update.
- A multi-row `UPDATE` locks in plan order, which usually agrees but isn't guaranteed.
- Never **upgrade** a lock (`FOR SHARE` → `UPDATE`). Take the strength you need up front.
- Use one documented **table order** across the codebase, and remember triggers.
- **Retry** `40P01` like `40001`, track `pg_stat_database.deadlocks`, and enable `log_lock_waits`.

**Next:** [Lesson 11.5: Advisory Locks](5_advisory_locks.md). Locks on **ideas** instead of rows: make sure only one copy of the email-queue reaper runs, and serialize pre-orders per customer without `SERIALIZABLE`.
