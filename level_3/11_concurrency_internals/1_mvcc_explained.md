# Lesson 11.1: MVCC Explained

> **Level:** Advanced · **Time:** about 70 minutes · **Needs:** Lessons 7.1 (transactions), 9.1 (`ctid`), 9.4 (Visibility Map, `Heap Fetches`)

## What you'll learn

1. What **MVCC** (Multi-Version Concurrency Control) means: an `UPDATE` never overwrites a row, it writes a **new row version**
2. The hidden system columns **`xmin`**, **`xmax`** and **`ctid`**, and how to read them
3. How to look inside a real 8 KB heap page with the **`pageinspect`** extension
4. **Snapshots**: how PostgreSQL decides which row versions your query is allowed to see
5. Why **readers never block writers** and **writers never block readers**, but **writers on the same row do wait** for each other
6. What `ROLLBACK` really does (almost nothing!) and why that makes it instant
7. The price of MVCC: **dead tuples**, table growth, and why a **long-running transaction** stops `VACUUM` from cleaning up

> 🆕 **New section, new folder:** `level_3/11_concurrency_internals/`. No migration in this lesson. You'll work in a small lab table, `lab.mvcc_stock`, so the row-version numbers stay easy to follow.
>
> ⚠️ **Your numbers will differ.** Transaction IDs (`102994`, …) are a server-wide counter. Yours will be different, but the **pattern** (which numbers match which) will be the same.

---

## 0. Setup: the MVCC lab

`pageinspect` reads raw disk pages, so it needs a **superuser**. Connect as `postgres` to your dev database (never do this in production):

```bash
psql -h localhost -U postgres -d shopnest_dev
```

```sql
CREATE EXTENSION IF NOT EXISTS pageinspect;
CREATE SCHEMA IF NOT EXISTS lab;   -- Lesson 10.5 dropped it

DROP TABLE IF EXISTS lab.mvcc_stock;
CREATE TABLE lab.mvcc_stock (
    id    int  PRIMARY KEY,
    sku   text NOT NULL,
    stock int  NOT NULL
) WITH (autovacuum_enabled = off);   -- lab only: keep dead rows around so we can look at them

INSERT INTO lab.mvcc_stock (id, sku, stock)
VALUES (1, 'KIT-MUG-350', 120),
       (2, 'LGT-PND-RTN',   5),
       (3, 'DEC-MIR-RND',   5);
```

> 🧪 `autovacuum_enabled = off` is **only** for this lab, so autovacuum doesn't tidy the page while you're looking at it. Never turn autovacuum off on real ShopNest tables (Lesson 11.6).

---

## 1. The ShopNest problem

It's **11.11 Mega Sale** day. Two things happen at the same time:

- The finance team runs a **40-second** "stock value by category" report that reads every product.
- Hundreds of shoppers check out, and every checkout runs `UPDATE products SET stock = stock - n`.

In a database that uses **read locks**, one side has to wait: either the report blocks every checkout for 40 seconds (lost sales), or checkouts block the report (it never finishes). Some databases also let the report read **half-finished** changes, so its total is wrong.

In PostgreSQL, **neither side waits**, and the report's total is still exactly right. The trick is MVCC: PostgreSQL keeps **several versions** of a row at once, and each transaction reads the versions that were committed when it took its **snapshot**.

---

## 2. An `UPDATE` is really "insert a new version + expire the old one"

Every row in a PostgreSQL table carries hidden **system columns**. You don't see them with `SELECT *`, but you can ask for them by name:

| Column | Meaning |
|---|---|
| `xmin` | The transaction ID (XID) that **created** this row version |
| `xmax` | The XID that **deleted or replaced** this version. `0` means nobody has (it's the newest version). It's also used to mark **row locks** (Lesson 11.3) |
| `ctid` | The physical address of this version: `(page number, item number on the page)` (Lesson 9.1) |

Look at the fresh rows:

```sql
SELECT ctid, xmin, xmax, id, sku, stock FROM lab.mvcc_stock;
```

```
 ctid  |  xmin  | xmax | id |     sku     | stock
-------+--------+------+----+-------------+-------
 (0,1) | 102994 |    0 |  1 | KIT-MUG-350 |   120
 (0,2) | 102994 |    0 |  2 | LGT-PND-RTN |     5
 (0,3) | 102994 |    0 |  3 | DEC-MIR-RND |     5
(3 rows)
```

All three rows were created by the same transaction (the `INSERT`, XID `102994`), sit on page `0` in slots 1–3, and have `xmax = 0` (still current).

Now sell two mugs:

```sql
UPDATE lab.mvcc_stock SET stock = 118 WHERE id = 1;

SELECT ctid, xmin, xmax, id, sku, stock FROM lab.mvcc_stock;
```

```
 ctid  |  xmin  | xmax | id |     sku     | stock
-------+--------+------+----+-------------+-------
 (0,2) | 102994 |    0 |  2 | LGT-PND-RTN |     5
 (0,3) | 102994 |    0 |  3 | DEC-MIR-RND |     5
 (0,4) | 102995 |    0 |  1 | KIT-MUG-350 |   118
(3 rows)
```

Look closely at the mug (`id = 1`):

- Its **`ctid` moved** from `(0,1)` to `(0,4)`. It's a **new tuple** in a new slot.
- Its **`xmin` changed** to `102995`, the XID of the `UPDATE`.
- It now comes **last** in the output, because a plain `SELECT` returns rows in physical order (that's why you need `ORDER BY`, Lesson 2.5).

So where did the old `120` row go? Nowhere. It's still on the page.

---

## 3. Look inside the page with `pageinspect`

`heap_page_items(get_raw_page(table, page_no))` lists **every** tuple in a page, including the ones `SELECT` hides:

```sql
SELECT lp, t_xmin, t_xmax, t_ctid
FROM   heap_page_items(get_raw_page('lab.mvcc_stock', 0));
```

```
 lp | t_xmin | t_xmax | t_ctid
----+--------+--------+--------
  1 | 102994 | 102995 | (0,4)
  2 | 102994 |      0 | (0,2)
  3 | 102994 |      0 | (0,3)
  4 | 102995 |      0 | (0,4)
(4 rows)
```

- **Slot 1** is the old mug row (`stock = 120`). Its `t_xmax = 102995` says "transaction 102995 replaced me", and its `t_ctid = (0,4)` **points forward** to the newer version. This is the **version chain**.
- **Slot 4** is the new version (`stock = 118`), with `t_xmax = 0`.

Now delete the mirror:

```sql
DELETE FROM lab.mvcc_stock WHERE id = 3;

SELECT lp, t_xmin, t_xmax, t_ctid
FROM   heap_page_items(get_raw_page('lab.mvcc_stock', 0));
```

```
 lp | t_xmin | t_xmax | t_ctid
----+--------+--------+--------
  1 | 102994 | 102995 | (0,4)
  2 | 102994 |      0 | (0,2)
  3 | 102994 | 102996 | (0,3)
  4 | 102995 |      0 | (0,4)
(4 rows)
```

A `DELETE` doesn't erase anything either. It only **stamps `xmax`** (`102996`) on slot 3. The bytes stay on disk until `VACUUM` removes them.

| Statement | What it physically does |
|---|---|
| `INSERT` | Writes a new tuple with `xmin = my XID`, `xmax = 0` |
| `DELETE` | Sets `xmax = my XID` on the current tuple |
| `UPDATE` | `DELETE` + `INSERT`: sets `xmax` on the old tuple **and** writes a new tuple with `xmin = my XID` |

> 💡 This is why Lesson 7.2 could tell an inserted row from an updated one in `ON CONFLICT ... RETURNING (xmax = 0)`, and why Lesson 6.1 warned that rewriting a big JSONB document writes a **whole new copy** of the row.

---

## 4. Snapshots: who can see which version?

When a statement starts (in the default `READ COMMITTED` level), PostgreSQL takes a **snapshot**: a note of which transactions had **already committed** at that moment. You can print yours:

```sql
SELECT pg_current_snapshot();
```

It looks like `xmin:xmax:xip_list`. Here is a real one, taken while transaction `102985` was still running and a later transaction `102986` had already committed:

```
 pg_current_snapshot
----------------------
 102985:102987:102985
(1 row)
```

| Part | Value | Meaning |
|---|---|---|
| `xmin` | `102985` | Every XID **below** this had finished (committed or aborted) when the snapshot was taken |
| `xmax` | `102987` | Every XID **at or above** this hadn't started yet, so its changes are **invisible** |
| `xip_list` | `102985` | XIDs in between that were **still in progress**, also **invisible** |

So `102986` (committed, between `xmin` and `xmax`, not in the list) is visible, and `102985` (in progress) isn't.

### The visibility rule (simplified)

A tuple is visible to your snapshot when **both** of these are true:

1. Its **`xmin` is committed** and was committed **before** your snapshot (or `xmin` is your own transaction).
2. Its **`xmax` is `0`**, or `xmax` **aborted**, or `xmax` **hadn't committed yet** when your snapshot was taken.

Rule 2 is the clever part. While a checkout is updating the mug, the old `120` tuple has `xmax` = the checkout's XID. To everyone else that XID is "still in progress", so the old tuple is **still visible to them**. Nobody has to wait.

> 🔍 **How does PostgreSQL know if an XID committed?** It looks in the **commit log** (`pg_xact`, 2 bits per transaction: in progress / committed / aborted). The first reader to check also saves the answer on the tuple as **hint bits**, so later readers don't look it up again. (That's why the first `SELECT` after a big load can *write* to disk.)

---

## 5. Two sessions: readers vs writers

Rerun the section 0 setup first, so the mug is back at `120`. Then open **three** `psql` terminals. The outputs below come from a real run (Session A's XID was `103001`).

| Time | Session A (checkout) | Session B (report) | Session C (another checkout) |
|---|---|---|---|
| 1 | `BEGIN;`<br>`UPDATE lab.mvcc_stock SET stock = stock - 2 WHERE id = 1;` | | |
| 2 | sees `stock = 118`, `xmin = 103001` | | |
| 3 | | `SELECT ctid, xmin, xmax, stock FROM lab.mvcc_stock WHERE id = 1;` → returns **at once** | |
| 4 | | | `UPDATE lab.mvcc_stock SET stock = stock - 1 WHERE id = 1 RETURNING stock;` → **waits…** |
| 5 | `COMMIT;` | | |
| 6 | | | returns **`117`** (after waiting `3004 ms`) |

Session A, inside its open transaction, sees its own new version:

```
 ctid  |  xmin  | xmax | stock
-------+--------+------+-------
 (0,4) | 103001 |    0 |   118
```

Session B, at the same moment, reads the **old** version, and doesn't wait at all:

```
 ctid  |  xmin  |  xmax  | stock
-------+--------+--------+-------
 (0,1) | 103000 | 103001 |   120
(1 row)

Time: 0.395 ms
```

The old tuple has `xmax = 103001` (A's XID), but A hasn't committed, so for B the old version is still the right one. **Reader not blocked by writer.** ✅

Session C wants to **change the same row**. It can't build a new version on top of a version that might still be rolled back, so it **waits for A's transaction to finish**. A fourth terminal shows the wait:

```sql
SELECT pid, state, wait_event_type, wait_event,
       pg_blocking_pids(pid) AS blocked_by, left(query, 60) AS query
FROM   pg_stat_activity
WHERE  datname = current_database() AND pid <> pg_backend_pid();
```

```
  pid   | state  | wait_event_type |  wait_event   | blocked_by |                            query
--------+--------+-----------------+---------------+------------+--------------------------------------------------------------
 145888 | active | Timeout         | PgSleep       | {}         | SELECT pg_sleep(4);
 145901 | active | Lock            | transactionid | {145888}   | UPDATE lab.mvcc_stock SET stock = stock - 1 WHERE id = 1 RET
(2 rows)
```

C is waiting on a **`transactionid`** lock: "wait until transaction 103001 commits or aborts". (Session A was a script, so its current query is `pg_sleep`. In real life it's often `idle in transaction`.) When A commits, C re-reads the **new** version (`118`) and subtracts 1, giving `117`. No sale is lost.

| Who | Waits for whom? |
|---|---|
| Reader vs writer (`SELECT` while someone `UPDATE`s) | **Never** waits |
| Writer vs reader (`UPDATE` while someone `SELECT`s) | **Never** waits |
| Writer vs writer **on the same row** | **Waits** until the first transaction ends |
| Writers on **different rows** | Never wait |

> 💡 The "re-read the newest version, then apply `stock - 1`" step is a `READ COMMITTED` rule. In `REPEATABLE READ`, C would **fail** instead of re-reading. That difference is the whole of Lesson 11.2.

---

## 6. `ROLLBACK` is instant (it barely does anything)

```sql
BEGIN;
UPDATE lab.mvcc_stock SET stock = 0 WHERE id = 2;
SELECT pg_current_xact_id() AS rolled_back_xid \gset
ROLLBACK;

SELECT ctid, xmin, xmax, id, sku, stock FROM lab.mvcc_stock ORDER BY id;
```

```
 ctid  |  xmin  |  xmax  | id |     sku     | stock
-------+--------+--------+----+-------------+-------
 (0,4) | 102995 |      0 |  1 | KIT-MUG-350 |   118
 (0,2) | 102994 | 102997 |  2 | LGT-PND-RTN |     5
(2 rows)
```

Strange: the pendant light still has **`xmax = 102997`**, and the page has a new tuple in slot 5:

```sql
SELECT lp, t_xmin, t_xmax, t_ctid
FROM   heap_page_items(get_raw_page('lab.mvcc_stock', 0));
```

```
 lp | t_xmin | t_xmax | t_ctid
----+--------+--------+--------
  1 | 102994 | 102995 | (0,4)
  2 | 102994 | 102997 | (0,5)
  3 | 102994 | 102996 | (0,3)
  4 | 102995 |      0 | (0,4)
  5 | 102997 |      0 | (0,5)
(5 rows)
```

```sql
SELECT pg_xact_status(:'rolled_back_xid');
```

```
 pg_xact_status
----------------
 aborted
(1 row)
```

`ROLLBACK` didn't undo anything on the page. It only wrote **"102997 = aborted"** in the commit log. From now on:

- Slot 5 (`stock = 0`) has an **aborted `xmin`**, so nobody will ever see it.
- Slot 2 has an **aborted `xmax`**, which counts as "never deleted", so it's still the live version.

That's why `ROLLBACK` of a 10-million-row `UPDATE` returns **immediately**, while in an undo-log database it can take as long as the update itself. The catch: the 10 million aborted tuples are now **garbage** in your table.

---

## 7. `VACUUM` removes dead tuples

A tuple is **dead** when no running or future transaction could ever see it. `VACUUM` (Lesson 11.6) finds dead tuples and frees their space for reuse:

```sql
VACUUM lab.mvcc_stock;

SELECT lp, lp_flags, t_xmin, t_xmax, t_ctid
FROM   heap_page_items(get_raw_page('lab.mvcc_stock', 0));
```

```
 lp | lp_flags | t_xmin | t_xmax | t_ctid
----+----------+--------+--------+--------
  1 |        2 |      ∅ |      ∅ | ∅
  2 |        1 | 102994 | 102997 | (0,5)
  3 |        0 |      ∅ |      ∅ | ∅
  4 |        1 | 102995 |      0 | (0,4)
(4 rows)
```

`lp_flags`: `0` = unused (free), `1` = normal tuple, `2` = **redirect**, `3` = dead.

- Slot 3 (deleted mirror) and slot 5 (aborted update) are gone.
- Slot 1 became a **redirect** to slot 4. The mug `UPDATE` didn't change any indexed column and the new version fit on the same page, so it was a **HOT update** (Heap-Only Tuple): the primary-key index still points at slot 1, and slot 1 forwards to slot 4. HOT updates skip writing new index entries, which is a big win (Lesson 11.6).

### What dead tuples cost

```sql
CREATE TABLE lab.mvcc_bulk (id int PRIMARY KEY, stock int NOT NULL)
WITH (autovacuum_enabled = off);
INSERT INTO lab.mvcc_bulk SELECT g, 100 FROM generate_series(1, 10000) g;
-- 360 kB (45 pages)

UPDATE lab.mvcc_bulk SET stock = stock - 1;    -- every row gets a new version
-- 712 kB (89 pages): the table doubled

VACUUM lab.mvcc_bulk;
UPDATE lab.mvcc_bulk SET stock = stock - 1;
-- still 712 kB: the new versions reused the space VACUUM freed
```

(Measured with `SELECT pg_size_pretty(pg_relation_size('lab.mvcc_bulk'));`.)

Updating every row once **doubled** the table. Plain `VACUUM` doesn't give the space back to the operating system, but it makes it **reusable**, so the next round of updates doesn't grow the table again. Without `VACUUM`, every update round would add another 352 kB. That is **bloat** (Lesson 11.6).

---

## 8. The long-transaction trap: `VACUUM` can't clean what someone might still see

`VACUUM` may only remove a tuple if **no open snapshot** could still need it. One forgotten transaction holds back cleanup for the **whole database**.

| Time | Session A (40-second report) | Session B (checkouts + VACUUM) |
|---|---|---|
| 1 | `BEGIN ISOLATION LEVEL REPEATABLE READ;`<br>`SELECT sum(stock) FROM lab.mvcc_bulk;` → `1000000` | |
| 2 | (still running…) | `UPDATE lab.mvcc_bulk SET stock = stock - 1;` → `UPDATE 10000` |
| 3 | | `VACUUM (VERBOSE) lab.mvcc_bulk;` |
| 4 | `SELECT sum(stock) FROM lab.mvcc_bulk;` → still **`1000000`**<br>`COMMIT;` | |
| 5 | | `VACUUM (VERBOSE) lab.mvcc_bulk;` |

*(Reset `lab.mvcc_bulk` to `stock = 100` first if you want the same totals.)*

`VACUUM` at time 3:

```
INFO:  finished vacuuming "lab11.lab.mvcc_bulk": index scans: 0
pages: 0 removed, 89 remain, 89 scanned (100.00% of total)
tuples: 0 removed, 20000 remain, 10000 are dead but not yet removable
removable cutoff: 102987, which was 1 XIDs old when operation ended
```

**`10000 are dead but not yet removable`**: Session A's snapshot still sees the old versions (look, its second `sum` was still `1000000` after B's update committed), so `VACUUM` must keep them.

`VACUUM` at time 5, after A committed:

```
tuples: 10000 removed, 10000 remain, 0 are dead but not yet removable
```

### Find the transaction holding back cleanup

```sql
SELECT pid, state, backend_xmin, age(backend_xmin) AS xmin_age,
       now() - xact_start AS xact_age, left(query, 40) AS query
FROM   pg_stat_activity
WHERE  backend_xmin IS NOT NULL AND pid <> pg_backend_pid()
ORDER  BY age(backend_xmin) DESC;
```

```
  pid   | state  | backend_xmin | xmin_age |    xact_age     |        query
--------+--------+--------------+----------+-----------------+---------------------
 145464 | active |       102987 |        1 | 00:00:01.025786 | SELECT pg_sleep(5);
(1 row)
```

`backend_xmin` is the oldest XID that session's snapshot still needs. The session at the top is the one holding back `VACUUM`. In production the usual culprits are:

- an app connection left **`idle in transaction`** (a missing `COMMIT`, Lesson 7.1, section 9.1),
- a multi-hour analytics query or `pg_dump`,
- an abandoned **replication slot** or **prepared transaction** (Lesson 11.6).

> 🚨 A transaction that's open for 6 hours on a busy ShopNest means 6 hours of dead tuples that nothing can remove: tables and indexes grow, every scan reads more pages, and index-only scans start doing `Heap Fetches` again (Lesson 9.4). Set `idle_in_transaction_session_timeout` (Lesson 7.1) and alert on old `xact_start`.

---

## 9. One more thing: XIDs are 32-bit

XIDs are 32-bit counters, so they **wrap around** after about 4 billion transactions. Comparing XIDs works on a circle ("2 billion behind me is the past, 2 billion ahead is the future"). To stop very old rows from suddenly looking like they're "in the future", `VACUUM` **freezes** old tuples: it marks them as "visible to everyone, forever".

If freezing falls too far behind, PostgreSQL warns, and in the end **refuses new writes** to protect your data. Autovacuum normally handles this for you. Lesson 11.6 covers it in detail. For now, remember: **MVCC needs `VACUUM`, and `VACUUM` needs short transactions.**

---

## 10. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Thinking `UPDATE` changes the row in place | Surprise when a table doubles in size after updating every row | An `UPDATE` writes a new version. Update only the rows that really change (`WHERE col IS DISTINCT FROM new_value`) |
| Thinking `SELECT` takes locks that block checkouts | Reports moved to "quiet hours" for no reason | Plain `SELECT` never blocks writers in PostgreSQL. Only `SELECT ... FOR UPDATE/SHARE` locks rows (Lesson 11.3) |
| Leaving a transaction open in an app or `psql` | `n_dead_tup` grows, `VACUUM` reports "dead but not yet removable" | Commit promptly; set `idle_in_transaction_session_timeout`; find culprits by `backend_xmin` |
| Using `xmin` as a "last modified" timestamp | Breaks after freezing and XID wraparound | Use an `updated_at timestamptz` column (Lesson 8.3's trigger) |
| Relying on `ctid` as a permanent row ID | `ctid` changes on every `UPDATE` and after `VACUUM FULL` | Use the primary key |
| Turning off autovacuum "to save I/O" | Bloat, slow queries, and finally wraparound protection | Leave it on and tune it (Lesson 11.6) |

---

## 11. Exercises

Use `lab.mvcc_stock`. Recreate it with section 0 when you need a clean start.

**Q1.** Predict, then check: after `INSERT` of a new row and **three** `UPDATE`s of it (each in its own autocommit statement), how many tuples does `heap_page_items` show for that row, and which ones have `t_xmax = 0`?

**Q2.** Run `UPDATE lab.mvcc_stock SET stock = stock WHERE id = 1;` (the value doesn't change). Does PostgreSQL still write a new row version? Prove it with `ctid` and `xmin`.

**Q3.** Inside **one** transaction, update the same row twice. Then look at the page. How many new versions were written? What do their `t_xmin` values have in common?

**Q4.** Two-terminal test. Session A: `BEGIN; DELETE FROM lab.mvcc_stock WHERE id = 2;` (don't commit). Session B: `SELECT xmin, xmax, * FROM lab.mvcc_stock WHERE id = 2;`. Does B see the row? What is its `xmax`? Then A runs `ROLLBACK`. What does B see now?

**Q5.** Your monitoring shows `lab.mvcc_bulk` with `n_dead_tup = 10000` even though autovacuum (pretend it's on) ran a minute ago. Write the query you'd run first, and say what you'd look for.

**Q6.** Why can't Session C in section 5 simply read the old version (`120`) and write `119`, like Session B was allowed to read it?

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** **Four** tuples: the original insert plus one new version per `UPDATE`. Only the **last** one has `t_xmax = 0`. The other three each have `t_xmax` = the XID of the update that replaced them, and their `t_ctid` points to the next version, forming a chain.

```sql
INSERT INTO lab.mvcc_stock VALUES (4, 'TEX-NAP-LIN', 35);
UPDATE lab.mvcc_stock SET stock = 34 WHERE id = 4;
UPDATE lab.mvcc_stock SET stock = 33 WHERE id = 4;
UPDATE lab.mvcc_stock SET stock = 32 WHERE id = 4;

SELECT lp, t_xmin, t_xmax, t_ctid
FROM   heap_page_items(get_raw_page('lab.mvcc_stock', 0));
```

**A2.** Yes. PostgreSQL doesn't compare old and new values; every updated row gets a new version, a new `ctid`, and a new `xmin`:

```sql
SELECT ctid, xmin FROM lab.mvcc_stock WHERE id = 1;
UPDATE lab.mvcc_stock SET stock = stock WHERE id = 1;
SELECT ctid, xmin FROM lab.mvcc_stock WHERE id = 1;   -- both changed
```

That's why bulk fixes should filter: `UPDATE ... SET x = 'new' WHERE x IS DISTINCT FROM 'new'`. (The `suppress_redundant_updates_trigger()` built-in trigger can also skip no-op updates.)

**A3.** **Two** new versions, one per `UPDATE`. Both have the **same `t_xmin`**, because one transaction has one XID. (The first new version also has `t_xmax` = that same XID: the transaction replaced its own version. PostgreSQL tells the two apart with a per-transaction **command counter**, `cmin`/`cmax`.)

```sql
BEGIN;
UPDATE lab.mvcc_stock SET stock = stock - 1 WHERE id = 1;
UPDATE lab.mvcc_stock SET stock = stock - 1 WHERE id = 1;
SELECT lp, t_xmin, t_xmax, t_ctid
FROM   heap_page_items(get_raw_page('lab.mvcc_stock', 0));
COMMIT;
```

**A4.** B **still sees** the row, with **`xmax` = A's XID**: the delete isn't committed, so for B the row is alive. After A's `ROLLBACK`, B still sees the row and `xmax` still shows A's XID, but that XID is now **aborted**, so it counts as "not deleted". (A later `VACUUM` or the next update clears it.)

**A5.**

```sql
SELECT pid, state, backend_xmin, age(backend_xmin) AS xmin_age,
       now() - xact_start AS xact_age, left(query, 40) AS query
FROM   pg_stat_activity
WHERE  backend_xmin IS NOT NULL AND pid <> pg_backend_pid()
ORDER  BY age(backend_xmin) DESC;
```

Look for a session with a large `xmin_age` and an old `xact_start`, often `state = 'idle in transaction'`. Its snapshot keeps the 10,000 dead tuples "possibly visible", so `VACUUM` reports them as **dead but not yet removable**. End that transaction (fix the app, or `SELECT pg_terminate_backend(pid);` as a last resort), and the next `VACUUM` removes them.

**A6.** B only **reads**, so any consistent snapshot is fine for it. C wants to **write** a new version based on the current one. If C built on the `120` version and wrote `119`, A's sale of two mugs would be **lost** (a "lost update"). So a writer must wait to learn whether A committed (then work from `118`) or rolled back (then work from `120`). Lesson 11.2 shows what each isolation level does after that wait.

</details>

---

## Summary

- **MVCC:** PostgreSQL keeps **several versions** of a row. An `UPDATE` = expire the old tuple (`xmax`) + insert a new tuple (`xmin`). A `DELETE` only sets `xmax`.
- `xmin` = creating XID, `xmax` = deleting/replacing XID (or a row lock), `ctid` = physical location. `pageinspect` shows every tuple, including dead ones.
- A **snapshot** (`xmin:xmax:xip_list`) decides which versions you can see. In-progress and future transactions are invisible.
- **Readers never block writers, writers never block readers.** Two writers on the **same row** wait for each other (`wait_event = transactionid`).
- `ROLLBACK` is instant: it just marks the XID **aborted** in `pg_xact`. The aborted tuples stay behind as garbage.
- Dead tuples take space until **`VACUUM`** frees them for reuse. Updating every row once can **double** a table.
- A **long-running transaction** stops `VACUUM` from removing any tuple it might still see, in every table. Find it with `backend_xmin` in `pg_stat_activity`.

**Next:** [Lesson 11.2: Isolation Levels](2_isolation_levels.md). Two buyers, one Rattan Pendant Light left. You'll watch `READ COMMITTED`, `REPEATABLE READ` and `SERIALIZABLE` handle the race differently, and build a retry loop for serialization failures.
