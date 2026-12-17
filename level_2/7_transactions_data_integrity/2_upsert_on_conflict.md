# Lesson 7.2: UPSERT (`ON CONFLICT`) & `MERGE`

> **Level:** Intermediate · **Time:** about 75 minutes · **Needs:** Lessons 2.3 (`INSERT`/`UPDATE`, `RETURNING`), 3.3 (`UNIQUE` constraints), 5.1 (CTEs), 7.1 (transactions)

## What you'll learn

1. Why "check with `SELECT`, then `INSERT` or `UPDATE`" in app code is slow **and** breaks under concurrency
2. **`INSERT … ON CONFLICT DO NOTHING`** for idempotent inserts, and the CTE pattern to return both new and existing IDs
3. **`INSERT … ON CONFLICT DO UPDATE`** (UPSERT) and the **`EXCLUDED`** pseudo-table
4. **Conditional updates (`WHERE … IS DISTINCT FROM`)** to skip no-op writes and avoid bloat
5. Telling inserts from updates with **`(xmax = 0) AS was_inserted`**
6. Four `ON CONFLICT` traps: missing unique index, partial unique indexes, duplicate keys inside the same batch, and sequence burn
7. SQL-standard **`MERGE`** (PG 15+, plus PG 17 additions): multi-branch syncs, `DELETE`, and why `MERGE` is **not** a drop-in replacement for `ON CONFLICT` under concurrency

> 🔄 No new migration or seed file is needed for this lesson. Wrap your sync experiments in `BEGIN … ROLLBACK` (or run `./seeds/reset.sh` afterwards) to keep the ShopNest seed clean.

---

## 1. The ShopNest problem

Every morning at 6 AM, a supplier sends ShopNest a CSV/JSON inventory feed with 500 rows:
- **Existing SKUs** need their `price` and `stock` updated (only if they actually changed!).
- **Brand-new SKUs** need to be inserted.
- **Discontinued SKUs** need to be unpublished and zeroed out.
- Sometimes the same feed runs **twice** (a retry after a network timeout) — re-running it must be **idempotent** (safe to repeat with the same result).

The naive app-code approach loops over each row:

```js
// ❌ Slow (500+ round trips) AND racy under concurrency
const existing = await db.query('SELECT id FROM products WHERE sku = $1', [row.sku]);
if (existing.rows.length > 0) {
  await db.query('UPDATE products SET price = $1, stock = $2 WHERE sku = $3', ...);
} else {
  await db.query('INSERT INTO products (...) VALUES (...)', ...);
}
```

Two problems:
1. **N+1 round trips:** 500 rows = 1,000 queries.
2. **Race condition:** if two workers process the same new SKU at the same millisecond, both `SELECT` 0 rows, both run `INSERT`, and the second one crashes with `duplicate key value violates unique constraint`.

PostgreSQL gives you two single-statement tools for this: **`INSERT … ON CONFLICT`** (atomic UPSERT) and **`MERGE`** (multi-branch sync).

---

## 2. `INSERT … ON CONFLICT DO NOTHING`

Start with the simplest case: adding tags to `shop.tags` without crashing if a tag already exists.

Suppose `shop.tags` currently holds `gift`, `handmade`, `eco` (IDs 1–3). Try inserting four tags — two duplicates and two new ones:

```sql
BEGIN;

INSERT INTO tags (name)
VALUES ('gift'), ('minimalist'), ('eco'), ('seasonal')
ON CONFLICT (name) DO NOTHING
RETURNING id, name;

ROLLBACK;
```

```
 id |    name
----+------------
  5 | minimalist
  7 | seasonal
(2 rows)
```

Look closely at two things in that output:
1. **`RETURNING` only returns the rows that were actually inserted** (`minimalist` and `seasonal`). Skipped rows are silent.
2. **Look at the IDs: `5` and `7` (not `4` and `5`)!** Even though `'gift'` and `'eco'` conflicted and were skipped, PostgreSQL already consumed sequence numbers `4` and `6` before checking the unique index. That's the same non-transactional sequence behavior from Lesson 7.1 — don't run millions of `ON CONFLICT DO NOTHING` inserts against a 32-bit `integer` PK (use `bigint`!).

### Always name the conflict target

You *can* write `ON CONFLICT DO NOTHING` with no target, which silently swallows **any** unique or exclusion violation on the table. Prefer naming the target explicitly (`ON CONFLICT (name) DO NOTHING` or `ON CONFLICT ON CONSTRAINT tags_name_key DO NOTHING`) so you only ignore the conflict you *expected* — not an accidental collision on a different unique column!

### Pattern: "get or create" (return both new AND existing IDs)

When an API sends a list of tag names (`'gift'`, `'bestseller'`) and needs the `id` of **every** tag (whether it already existed or was just created), combine `ON CONFLICT DO NOTHING` with a CTE:

```sql
BEGIN;

WITH input(name) AS (
    VALUES ('gift'), ('bestseller')
),
ins AS (
    INSERT INTO tags (name)
    SELECT name FROM input
    ON CONFLICT (name) DO NOTHING
    RETURNING id, name
)
SELECT id, name FROM ins
UNION ALL
SELECT t.id, t.name
FROM   tags t
JOIN   input i ON i.name = t.name
WHERE  NOT EXISTS (SELECT 1 FROM ins WHERE ins.name = t.name)
ORDER  BY name;

ROLLBACK;
```

```
 id |    name
----+------------
  9 | bestseller
  1 | gift
(2 rows)
```

Why not use `ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name RETURNING id, name` instead? You *can* for small tables, and it's shorter — **but** a dummy `UPDATE` still writes a new row version (creating dead tuples / bloat, firing `UPDATE` triggers, and taking a row lock). The CTE pattern avoids touching existing rows at all.

---

## 3. `INSERT … ON CONFLICT DO UPDATE` (UPSERT)

Now let's sync a supplier inventory feed into `shop.products` in **one single statement**.

Inside `DO UPDATE`, PostgreSQL gives you two ways to refer to columns:
- **`products.price`** (the target table) — the **existing** row already in the database.
- **`EXCLUDED.price`** — the **proposed** row you tried to insert (the one that was "excluded" by the conflict).

```sql
BEGIN;

INSERT INTO products (category_id, sku, name, price, stock)
SELECT (SELECT id FROM categories WHERE slug = v.cat),
       v.sku, v.name, v.price, v.stock
FROM (VALUES
  ('kitchen',  'KIT-MUG-350',  'Ceramic Mug',         12.50, 120),  -- unchanged!
  ('kitchen',  'KIT-JAR-GLS',  'Glass Storage Jar',    8.00,  50),  -- restocked + price change
  ('lighting', 'LGT-BULB-E27', 'Warm LED Bulb E27',    6.50, 300)   -- brand new SKU
) AS v(cat, sku, name, price, stock)
ON CONFLICT (sku) DO UPDATE
SET    price      = EXCLUDED.price,
       stock      = EXCLUDED.stock,
       updated_at = now()
WHERE  products.price IS DISTINCT FROM EXCLUDED.price
   OR  products.stock IS DISTINCT FROM EXCLUDED.stock
RETURNING sku, price, stock, (xmax = 0) AS was_inserted;

ROLLBACK;
```

```
     sku      | price | stock | was_inserted
--------------+-------+-------+--------------
 KIT-JAR-GLS  |  8.00 |    50 | f
 LGT-BULB-E27 |  6.50 |   300 | t
(2 rows)
```

Look how much work that single statement just did:

1. **`KIT-MUG-350`** had the exact same price (`12.50`) and stock (`120`). Because of the **`WHERE … IS DISTINCT FROM`** guard on `DO UPDATE`, PostgreSQL **skipped the update completely** — no wasted write, no dead tuple, and `updated_at` stayed honest.
2. **`KIT-JAR-GLS`** existed with `price = 7.50, stock = 0`. It was updated to `8.00` and `50`, and `was_inserted` is **`f`**.
3. **`LGT-BULB-E27`** didn't exist yet. It was inserted, and `was_inserted` is **`t`**.

### Why `IS DISTINCT FROM` instead of `<>`?

If a nullable column like `description` changes from `NULL` to `'Handmade'`, `NULL <> 'Handmade'` evaluates to `NULL` (falsy!) and `WHERE` would skip the update. **`IS DISTINCT FROM`** treats `NULL` as a normal value (`NULL IS DISTINCT FROM 'Handmade'` is `true`, and `NULL IS DISTINCT FROM NULL` is `false`). Always use `IS DISTINCT FROM` in conditional upserts.

### Adding to existing values instead of replacing

If the supplier feed sends **newly received units** (a delta like `+50`) instead of the absolute stock count, combine the existing column and `EXCLUDED`:

```sql
ON CONFLICT (sku) DO UPDATE
SET    stock      = products.stock + EXCLUDED.stock,
       updated_at = now()
```

### How `(xmax = 0) AS was_inserted` works

Every PostgreSQL row has hidden system columns (`xmin`, `xmax` — covered in Lesson 11.1 on MVCC). A freshly inserted row has `xmax = 0`; an updated row has `xmax` set to the current transaction ID (non-zero). So `(xmax = 0)` cleanly tells your app whether each returned row was **inserted** (`true`) or **updated** (`false`).

---

## 4. Four `ON CONFLICT` traps

### Trap 1: No matching unique index

```sql
INSERT INTO products (category_id, sku, name, price, stock)
VALUES (1, 'KIT-NEW-1', 'Ceramic Mug', 12.50, 10)
ON CONFLICT (name) DO NOTHING;
-- ERROR:  there is no unique or exclusion constraint matching the ON CONFLICT specification
```

`ON CONFLICT (col)` only works if `col` has a **unique constraint or unique index** (or exclusion constraint for `DO NOTHING` only — Lesson 6.4). `products.sku` is unique; `products.name` is not.

### Trap 2: Partial unique indexes need their `WHERE` predicate repeated

Suppose `shop.customers` has a partial unique index on active emails:

```sql
CREATE UNIQUE INDEX customers_active_email_idx
    ON shop.customers (lower(email)) WHERE is_active;
```

Writing `ON CONFLICT (lower(email))` alone fails with the exact same "no unique constraint matching" error. You **must** repeat the index's `WHERE` clause so PostgreSQL knows which unique index to infer:

```sql
INSERT INTO shop.customers (email, full_name, is_active)
VALUES ('rahim@mail.com', 'Rahim Uddin', true)
ON CONFLICT (lower(email)) WHERE is_active DO NOTHING;
```

### Trap 3: Duplicate keys inside the same `INSERT` batch

If the supplier's CSV accidentally lists `KIT-MUG-350` **twice** in the same batch:

```sql
INSERT INTO products (category_id, sku, name, price, stock)
VALUES
  (1, 'KIT-MUG-350', 'Ceramic Mug', 13.00, 100),
  (1, 'KIT-MUG-350', 'Ceramic Mug', 14.00,  90)
ON CONFLICT (sku) DO UPDATE SET price = EXCLUDED.price;
-- ERROR:  ON CONFLICT DO UPDATE command cannot affect row a second time
-- HINT:  Ensure that no rows proposed for insertion within the same command have duplicate constrained values.
```

PostgreSQL refuses to guess which of the two rows should win. **Fix:** deduplicate the batch first using `DISTINCT ON (sku)` (or aggregate quantities with `GROUP BY sku` if it's a stock-delta feed):

```sql
WITH raw_feed(row_num, sku, price, stock) AS (
    VALUES (1, 'KIT-MUG-350', 13.00, 100),
           (2, 'KIT-MUG-350', 14.00,  90)
),
deduped AS (
    SELECT DISTINCT ON (sku) sku, price, stock
    FROM   raw_feed
    ORDER  BY sku, row_num DESC   -- last row in the feed wins
)
...
```

### Trap 4: `ON CONFLICT DO UPDATE` with an exclusion constraint

As Lesson 6.4 noted, an exclusion constraint (like `flash_sales_no_overlap`) only supports `ON CONFLICT DO NOTHING` — not `DO UPDATE`.

---

## 5. SQL-standard `MERGE` (PostgreSQL 15+)

`ON CONFLICT` only handles **two** outcomes: insert, or update on a unique-key clash.

What if the supplier feed also includes a `discontinued` flag, so one sync needs **four** different behaviors?
1. Existing SKU + `discontinued = true` → **unpublish** and set `stock = 0` (or `DELETE` if it has no orders).
2. Existing SKU + changed price/stock → **update** `price`, `stock`, `updated_at`.
3. New SKU + `discontinued = false` → **insert** it.
4. New SKU + `discontinued = true` → **ignore** it (don't insert an already-discontinued product!).

That's what **`MERGE`** is built for:

```sql
BEGIN;

WITH supplier_feed(cat, sku, name, price, stock, discontinued) AS (
    VALUES
      ('kitchen',  'KIT-TRAY-BMB', 'Bamboo Serving Tray', 25.00,  0, true),   -- discontinue
      ('lighting', 'LGT-LMP-TBL',  'Table Lamp',          42.00, 35, false),  -- update
      ('textiles', 'TEX-MAT-BTH',  'Cotton Bath Mat',     18.00, 60, false),  -- insert
      ('textiles', 'TEX-OLD-999',  'Discontinued Rug',    50.00,  0, true)    -- ignore
)
MERGE INTO products AS p
USING (
    SELECT (SELECT id FROM categories WHERE slug = f.cat) AS category_id,
           f.sku, f.name, f.price, f.stock, f.discontinued
    FROM   supplier_feed f
) AS s
ON p.sku = s.sku
WHEN MATCHED AND s.discontinued THEN
    UPDATE SET is_published = false, stock = 0, updated_at = now()
WHEN MATCHED AND (p.price IS DISTINCT FROM s.price OR p.stock IS DISTINCT FROM s.stock) THEN
    UPDATE SET price = s.price, stock = s.stock, updated_at = now()
WHEN NOT MATCHED AND NOT s.discontinued THEN
    INSERT (category_id, sku, name, price, stock)
    VALUES (s.category_id, s.sku, s.name, s.price, s.stock);

-- MERGE 3  (1 discontinued, 1 updated, 1 inserted; TEX-OLD-999 ignored)

SELECT sku, name, price, stock, is_published
FROM   products
WHERE  sku IN ('KIT-TRAY-BMB', 'LGT-LMP-TBL', 'TEX-MAT-BTH', 'TEX-OLD-999')
ORDER  BY sku;

ROLLBACK;
```

```
     sku      |        name         | price | stock | is_published
--------------+---------------------+-------+-------+--------------
 KIT-TRAY-BMB | Bamboo Serving Tray | 25.00 |     0 | f
 LGT-LMP-TBL  | Table Lamp          | 42.00 |    35 | t
 TEX-MAT-BTH  | Cotton Bath Mat     | 18.00 |    60 | t
```

### How `MERGE` evaluates branches

- `WHEN` clauses are evaluated **top to bottom** for each source row; **only the first matching branch runs**.
- You can also use **`DELETE`** or **`DO NOTHING`** inside a `WHEN MATCHED` branch!
- Unlike `ON CONFLICT`, the `ON` join condition does **not** require a unique constraint — any join condition works.

### What PostgreSQL 17+ added to `MERGE`

- **`RETURNING`** (including `merge_action()`, which returns `'INSERT'`, `'UPDATE'`, or `'DELETE'` — much cleaner than `(xmax = 0)`!).
- **`WHEN NOT MATCHED BY SOURCE`**: handles rows that exist in `products` but are **missing from the supplier feed** (e.g., `WHEN NOT MATCHED BY SOURCE THEN UPDATE SET is_published = false`). In PG 15–16, you do that as a second `UPDATE … WHERE NOT EXISTS (...)` inside the same transaction.

### ⚠️ Crucial concurrency warning: `MERGE` vs `ON CONFLICT`

This is the single most important difference between the two:

- **`INSERT … ON CONFLICT`** is **guaranteed atomic under concurrent inserts**. If two sessions try to upsert the same brand-new SKU at the exact same instant, one inserts and the other cleanly runs `DO UPDATE` (or `DO NOTHING`) — **zero unique-violation errors**.
- **`MERGE`** is **NOT** immune to concurrent insert races. If two sessions run `MERGE` for the same brand-new SKU at the same instant, both check `ON p.sku = s.sku`, both see `NOT MATCHED`, both run `INSERT`, and the second one can fail with `duplicate key value violates unique constraint`!

---

## 6. Decision guide: `ON CONFLICT` vs `MERGE`

| Situation | Use | Why |
|---|---|---|
| High-concurrency API endpoint ("upsert user profile", "get or create tag", "idempotent webhook") | **`INSERT … ON CONFLICT`** | Atomic under concurrent inserts — never throws unique-key races |
| Simple insert-or-update by primary/unique key | **`INSERT … ON CONFLICT`** | Shorter, faster, concurrency-safe |
| Nightly / single-worker ETL or supplier feed sync with multiple rules (update, discontinue, delete, ignore) | **`MERGE`** | Clean multi-branch logic, supports `DELETE` and non-unique match conditions |
| Syncing a table where rows missing from the source must be deleted/archived (PG 17+) | **`MERGE`** (`WHEN NOT MATCHED BY SOURCE`) | One statement instead of two |

---

## 7. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| `SELECT` then `INSERT`/`UPDATE` in app code | Slow N+1 queries and duplicate-key crashes under concurrency | Use `INSERT … ON CONFLICT` |
| `ON CONFLICT (col)` with no unique index on `col` | `ERROR: there is no unique or exclusion constraint matching...` | Add a `UNIQUE` constraint/index on `col` |
| `ON CONFLICT (col)` against a partial unique index | Same error — PostgreSQL won't infer a partial index without its predicate | Repeat the exact `WHERE` predicate after `ON CONFLICT (col)` |
| Duplicate keys in the same `INSERT … ON CONFLICT DO UPDATE` batch | `ERROR: ON CONFLICT DO UPDATE command cannot affect row a second time` | Deduplicate the batch first (`DISTINCT ON` or `GROUP BY`) |
| Unconditional `DO UPDATE` on nightly feeds | Every unchanged row gets rewritten, bumping `updated_at` and creating bloat | Add `WHERE table.col IS DISTINCT FROM EXCLUDED.col` |
| Using `<>` instead of `IS DISTINCT FROM` in the `WHERE` guard | `NULL` → value changes are silently skipped | Always use `IS DISTINCT FROM` |
| Using `MERGE` for high-concurrency API upserts | Occasional `duplicate key value violates unique constraint` errors | Use `INSERT … ON CONFLICT` for concurrent upserts |
| Assuming `ON CONFLICT DO NOTHING` doesn't advance the sequence | Gaps in `id` (and potential 32-bit `int` exhaustion on high-volume tables) | Use `bigint` PKs and accept gaps |

---

## 8. Exercises

Wrap every write exercise in `BEGIN … ROLLBACK` so your seed data stays untouched.

**Q1.** Insert the tags `'eco'`, `'artisan'`, `'gift'`, and `'winter-sale'` into `shop.tags` in one statement, skipping existing ones, and return only the newly inserted rows.

**Q2.** Write a "get or create" query for the tags `'gift'`, `'handmade'`, and `'clearance'` that returns the `id` and `name` of **all three** tags without updating the existing rows.

**Q3.** Upsert a 3-row supplier feed into `shop.products`:
- `KIT-MUG-350` (`Ceramic Mug`, `kitchen`): `price = 12.50`, `stock = 120` (unchanged)
- `KIT-SPN-SET` (`Wooden Spoon Set`, `kitchen`): `price = 10.50`, `stock = 250` (changed)
- `DEC-CND-SOY` (`Soy Wax Candle`, `home-decor`): `price = 16.00`, `stock = 80` (new)

Skip unchanged rows with `IS DISTINCT FROM`, and return `sku`, `price`, `stock`, and `was_inserted` (`xmax = 0`). How many rows are returned?

**Q4.** A warehouse shipment arrives with **additional** stock: `+30` of `KIT-MUG-350` and `+25` of `KIT-JAR-GLS`. Write an `INSERT … ON CONFLICT (sku) DO UPDATE` that **adds** to existing stock (instead of overwriting it), and returns the new `sku` and `stock`.

**Q5.** A messy supplier feed has `KIT-MUG-350` **twice**: row 1 says `price = 13.00`, row 2 says `price = 13.50`. Reproduce the `cannot affect row a second time` error, then fix it with `DISTINCT ON (sku)` so the **last** row wins.

**Q6.** Write a `MERGE` statement on `shop.products` for this 3-row feed:
- `KIT-JAR-GLS`: `discontinued = true` → set `is_published = false, stock = 0`
- `DEC-CLK-WAL`: `discontinued = false, price = 38.00, stock = 20` → update `price` and `stock`
- `LGT-BULB-LED` (`Warm LED Bulb`, `lighting`): `discontinued = false, price = 7.00, stock = 150` → insert

Verify the final state of all three SKUs inside the transaction.

**Q7.** Why does `ON CONFLICT (name) DO NOTHING` fail on `shop.products`, and why does it succeed on `shop.tags`?

**Q8.** Suppose `shop.products` has `description = NULL` for `KIT-TRAY-BMB`, and the supplier feed sends `description = 'Natural bamboo, 45x30cm'`. What happens if your `DO UPDATE` guard says `WHERE products.description <> EXCLUDED.description`? How do you fix it?

**Q9.** Why is `INSERT … ON CONFLICT` safer than `MERGE` when 50 web workers might try to create the same customer/tag at the exact same millisecond?

**Q10. (Design)** ShopNest's webhook handler receives `payment_succeeded` events from Stripe. Stripe guarantees "at-least-once delivery", meaning the **same** webhook event (same `provider_ref`, e.g. `'evt_123'`) can arrive twice, sometimes simultaneously. How would you make recording the payment in `shop.payments` 100% idempotent using what you learned in this lesson?

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
BEGIN;

INSERT INTO tags (name)
VALUES ('eco'), ('artisan'), ('gift'), ('winter-sale')
ON CONFLICT (name) DO NOTHING
RETURNING id, name;

ROLLBACK;
```
Returns only `artisan` and `winter-sale`.

**A2.**
```sql
BEGIN;

WITH input(name) AS (
    VALUES ('gift'), ('handmade'), ('clearance')
),
ins AS (
    INSERT INTO tags (name)
    SELECT name FROM input
    ON CONFLICT (name) DO NOTHING
    RETURNING id, name
)
SELECT id, name FROM ins
UNION ALL
SELECT t.id, t.name
FROM   tags t
JOIN   input i ON i.name = t.name
WHERE  NOT EXISTS (SELECT 1 FROM ins WHERE ins.name = t.name)
ORDER  BY name;

ROLLBACK;
```

**A3.**
```sql
BEGIN;

INSERT INTO products (category_id, sku, name, price, stock)
SELECT (SELECT id FROM categories WHERE slug = v.cat),
       v.sku, v.name, v.price, v.stock
FROM (VALUES
  ('kitchen',    'KIT-MUG-350', 'Ceramic Mug',      12.50, 120),
  ('kitchen',    'KIT-SPN-SET', 'Wooden Spoon Set', 10.50, 250),
  ('home-decor', 'DEC-CND-SOY', 'Soy Wax Candle',   16.00,  80)
) AS v(cat, sku, name, price, stock)
ON CONFLICT (sku) DO UPDATE
SET    price      = EXCLUDED.price,
       stock      = EXCLUDED.stock,
       updated_at = now()
WHERE  products.price IS DISTINCT FROM EXCLUDED.price
   OR  products.stock IS DISTINCT FROM EXCLUDED.stock
RETURNING sku, price, stock, (xmax = 0) AS was_inserted;

ROLLBACK;
```
**2 rows** are returned (`KIT-SPN-SET` with `was_inserted = f`, and `DEC-CND-SOY` with `was_inserted = t`). `KIT-MUG-350` was unchanged and skipped.

**A4.**
```sql
BEGIN;

INSERT INTO products (category_id, sku, name, price, stock)
SELECT (SELECT id FROM categories WHERE slug = v.cat),
       v.sku, v.name, v.price, v.stock
FROM (VALUES
  ('kitchen', 'KIT-MUG-350', 'Ceramic Mug',       12.50, 30),
  ('kitchen', 'KIT-JAR-GLS', 'Glass Storage Jar',  7.50, 25)
) AS v(cat, sku, name, price, stock)
ON CONFLICT (sku) DO UPDATE
SET    stock      = products.stock + EXCLUDED.stock,
       updated_at = now()
RETURNING sku, stock;
-- KIT-MUG-350 | 150
-- KIT-JAR-GLS |  25

ROLLBACK;
```

**A5.**
```sql
BEGIN;

WITH raw_feed(row_num, cat, sku, name, price, stock) AS (
    VALUES (1, 'kitchen', 'KIT-MUG-350', 'Ceramic Mug', 13.00, 120),
           (2, 'kitchen', 'KIT-MUG-350', 'Ceramic Mug', 13.50, 120)
),
deduped AS (
    SELECT DISTINCT ON (sku) cat, sku, name, price, stock
    FROM   raw_feed
    ORDER  BY sku, row_num DESC
)
INSERT INTO products (category_id, sku, name, price, stock)
SELECT (SELECT id FROM categories WHERE slug = d.cat),
       d.sku, d.name, d.price, d.stock
FROM   deduped d
ON CONFLICT (sku) DO UPDATE
SET    price      = EXCLUDED.price,
       updated_at = now()
RETURNING sku, price;
-- KIT-MUG-350 | 13.50

ROLLBACK;
```

**A6.**
```sql
BEGIN;

WITH feed(cat, sku, name, price, stock, discontinued) AS (
    VALUES
      ('kitchen',    'KIT-JAR-GLS',  'Glass Storage Jar',  7.50,   0, true),
      ('home-decor', 'DEC-CLK-WAL',  'Wall Clock',        38.00,  20, false),
      ('lighting',   'LGT-BULB-LED', 'Warm LED Bulb',      7.00, 150, false)
)
MERGE INTO products AS p
USING (
    SELECT (SELECT id FROM categories WHERE slug = f.cat) AS category_id,
           f.sku, f.name, f.price, f.stock, f.discontinued
    FROM   feed f
) AS s
ON p.sku = s.sku
WHEN MATCHED AND s.discontinued THEN
    UPDATE SET is_published = false, stock = 0, updated_at = now()
WHEN MATCHED AND (p.price IS DISTINCT FROM s.price OR p.stock IS DISTINCT FROM s.stock) THEN
    UPDATE SET price = s.price, stock = s.stock, updated_at = now()
WHEN NOT MATCHED AND NOT s.discontinued THEN
    INSERT (category_id, sku, name, price, stock)
    VALUES (s.category_id, s.sku, s.name, s.price, s.stock);

SELECT sku, price, stock, is_published
FROM   products
WHERE  sku IN ('KIT-JAR-GLS', 'DEC-CLK-WAL', 'LGT-BULB-LED')
ORDER  BY sku;

ROLLBACK;
```

**A7.** `ON CONFLICT (col)` requires a **unique constraint or unique index** on `col`. `shop.tags` has `CONSTRAINT tags_name_key UNIQUE (name)`, while `shop.products` has a unique constraint on `sku`, not `name`.

**A8.** `NULL <> 'Natural bamboo, 45x30cm'` evaluates to `NULL` (unknown), which `WHERE` treats as false — so the update is **silently skipped** and `description` stays `NULL`. Fix: `WHERE products.description IS DISTINCT FROM EXCLUDED.description`.

**A9.** `INSERT … ON CONFLICT` uses speculative insertion inside the unique index: if two sessions race to insert the same new key, the second waits for the first and automatically switches to `DO UPDATE` / `DO NOTHING`. `MERGE` does a standard join first; two concurrent sessions can both see `NOT MATCHED`, both attempt `INSERT`, and the second fails with a unique-constraint violation.

**A10.**
1. Add a **unique index** on `shop.payments (provider_ref) WHERE provider_ref IS NOT NULL` (partial unique index so multiple `NULL`s are still allowed for non-provider payments).
2. In the webhook handler, run:
```sql
INSERT INTO shop.payments (order_id, amount, status, provider_ref)
VALUES ($1, $2, 'captured', $3)
ON CONFLICT (provider_ref) WHERE provider_ref IS NOT NULL DO NOTHING
RETURNING id;
```
3. If `RETURNING` gives a row, this is the **first** time we processed the event → mark the order `'paid'` and send the confirmation email. If `RETURNING` gives 0 rows, it was a duplicate delivery → return HTTP `200 OK` without doing duplicate work.

</details>

---

## Summary

- **`INSERT … ON CONFLICT (target) DO NOTHING`** makes inserts idempotent; `RETURNING` returns only newly inserted rows (use the CTE + `UNION ALL` pattern to get both new and existing IDs).
- **`INSERT … ON CONFLICT (target) DO UPDATE`** updates existing rows using **`EXCLUDED`** (the proposed row) alongside the target table's columns.
- Always guard `DO UPDATE` with **`WHERE target.col IS DISTINCT FROM EXCLUDED.col`** to skip no-op writes and avoid bloat.
- Use **`(xmax = 0) AS was_inserted`** in `RETURNING` to distinguish inserts from updates.
- Deduplicate batches (`DISTINCT ON` / `GROUP BY`) before upserting so a single statement never updates the same row twice.
- **`MERGE`** (PG 15+, with `RETURNING` and `WHEN NOT MATCHED BY SOURCE` in PG 17+) handles multi-branch syncs (insert, update, discontinue, delete) in one statement — great for single-worker ETL feeds, but use **`ON CONFLICT`** when concurrent writers may race on the same new key.

**Next:** [Lesson 7.3: Views & Materialized Views](3_views_materialized_views.md). Building a ShopNest dashboard that doesn't hammer the main tables on every page load: regular views, updatable views, `WITH CHECK OPTION`, materialized views, and `REFRESH MATERIALIZED VIEW CONCURRENTLY`.
