# Lesson 7.2: UPSERT (`ON CONFLICT`) & `MERGE`

> **Level:** Intermediate · **Time:** about 90 minutes · **Needs:** Lessons 2.5 (`DISTINCT ON`), 3.3 (unique constraints, `customers_email_lower_key`), 5.1 (data-modifying CTEs), 6.1 (the supplier feed), 6.4 (exclusion constraints), 7.1 (transactions, sequences)

## What you'll learn

1. Why "look it up, then insert or update" in application code is slow and **breaks under concurrency**: a second worker got `duplicate key` for the same new SKU
2. **`INSERT … ON CONFLICT DO NOTHING`** for idempotent inserts, the sequence numbers it uses up, and a **get-or-create** query that returns new and existing rows
3. **`INSERT … ON CONFLICT DO UPDATE`** with **`EXCLUDED`**, and the **change guard** that took an unchanged feed from about **17,000 row rewrites to 0**
4. Telling inserts from updates with **`(xmax = 0)`**, and adding deltas instead of overwriting
5. The traps: a **conflict target** that doesn't match an index, **duplicate keys in one batch**, batches in opposite order that **deadlocked**, partial unique indexes and exclusion constraints
6. Why two concurrent `ON CONFLICT` inserts of the same key **can't** fail, while two `MERGE`s **can**
7. **`MERGE`** for multi-rule syncs, with PostgreSQL 17's **`RETURNING merge_action()`** and **`WHEN NOT MATCHED BY SOURCE`**
8. A 500-row supplier feed: **4–9 s** as 1,000 separate statements, **24 ms** as one

> 🔄 No migration or seed file in this lesson. Run `./seeds/reset.sh` first, and wrap experiments in `BEGIN … ROLLBACK` (or reset again afterwards). Section 6 needs **two psql terminals**, A and B.

---

## 1. The ShopNest problem

Lesson 6.1 read the suppliers' JSON feeds and **updated** stock for the SKUs ShopNest already sells. It left two problems for this lesson: products ShopNest doesn't have yet (`KIT-BWL-WOD`, a wooden bowl) weren't added, and a SKU sent twice would be applied in an unpredictable order.

So every morning a sync job has to apply a feed of a few hundred rows: insert new SKUs, update changed prices and stock, ignore what didn't change, and produce the same result if the job runs twice (a retry after a timeout). The first version, in the application, looked up each SKU and then decided:

```js
// for each row of the feed
const { rows } = await db.query('SELECT id FROM products WHERE sku = $1', [row.sku]);
if (rows.length) await db.query('UPDATE products SET price = $1, stock = $2 WHERE sku = $3', [row.price, row.stock, row.sku]);
else             await db.query('INSERT INTO products (category_id, sku, name, price, stock) VALUES (…)', […]);
```

**It's slow.** Two statements per row, each its own transaction (Lesson 7.1). A 500-row feed run this way, statement by statement, took **4.0 to 9.5 seconds** on the lab server, over a local connection with no network in between (section 9.2). The same feed as **one** statement took **24 ms**.

**And it's wrong under concurrency.** Two workers process feeds that both contain the new wooden bowl. In two terminals:

```sql
-- A
BEGIN;
SELECT count(*) AS a_found FROM products WHERE sku = 'KIT-BWL-WOD';
-- B
SELECT count(*) AS b_found FROM products WHERE sku = 'KIT-BWL-WOD';
```

```
 a_found
---------
       0
 b_found
---------
       0
```

Both see no bowl, so both insert it:

```sql
-- A
INSERT INTO products (category_id, sku, name, price, stock, is_published)
VALUES (1, 'KIT-BWL-WOD', 'Wooden Bowl', 14.00, 40, true);
-- B (the same INSERT): waits…
-- A
COMMIT;
```

B's `INSERT` waited for A (the unique index can't decide until A commits or rolls back), then failed:

```
ERROR:  duplicate key value violates unique constraint "products_sku_key"
DETAIL:  Key (sku)=(KIT-BWL-WOD) already exists.
```

Between B's `SELECT` and B's `INSERT`, the answer changed. No amount of application code can close that gap; the database has to make "insert, or else update" **one** operation. That's `INSERT … ON CONFLICT`.

---

## 2. `ON CONFLICT DO NOTHING`

### 2.1 Idempotent inserts

The seed has five tags: `gift`, `handmade`, `eco`, `bestseller`, `clearance`. Add four, two of which exist:

```sql
INSERT INTO tags (name) VALUES ('gift'), ('minimalist'), ('eco'), ('seasonal')
ON CONFLICT (name) DO NOTHING
RETURNING id, name;
```

```
 id |    name
----+------------
  7 | minimalist
  9 | seasonal
(2 rows)

INSERT 0 2
```

- **`ON CONFLICT (name)`**: if a row would violate the unique constraint on `name`, skip it instead of raising an error.
- **`RETURNING` only returns rows that were inserted.** Skipped rows are silent.
- **IDs 7 and 9, not 6 and 7.** Each proposed row took the next sequence number **before** PostgreSQL found the conflict; `gift` used 6 and `eco` used 8, and those numbers are gone (Lesson 7.1, section 8.1). A feed that is mostly duplicates, run every few minutes, uses numbers much faster than it creates rows: one more reason for `bigint` IDs.

Running the same statement again inserts nothing (`INSERT 0 0`): that's **idempotent**, safe to repeat.

### 2.2 Name the conflict target

`categories` has two unique constraints, on `name` and on `slug`. Try to add a category whose name already exists, with a new slug:

```sql
INSERT INTO categories (name, slug) VALUES ('Kitchen', 'kitchen-2') ON CONFLICT (slug) DO NOTHING;
INSERT INTO categories (name, slug) VALUES ('Kitchen', 'kitchen-2') ON CONFLICT DO NOTHING;
```

```
ERROR:  duplicate key value violates unique constraint "categories_name_key"
DETAIL:  Key (name)=(Kitchen) already exists.
INSERT 0 0
```

With a target, `ON CONFLICT (slug)` handles **only** conflicts on `slug`; the unexpected conflict on `name` still raises an error, which is what you want: it's a different problem (a duplicate category name). Without a target, **every** unique and exclusion violation is silently skipped. Always name the target you expect.

The target must match a unique constraint or unique index exactly:

```sql
INSERT INTO products (category_id, sku, name, price, stock)
VALUES (1, 'KIT-NEW-1', 'Ceramic Mug', 12.50, 10)
ON CONFLICT (name) DO NOTHING;
```

```
ERROR:  there is no unique or exclusion constraint matching the ON CONFLICT specification
```

`products.sku` is unique; `products.name` isn't. The target can also be an **expression**, if a unique index exists on it. Lesson 3.3 made customer emails unique case-insensitively, with an index on `lower(email)`:

```sql
INSERT INTO customers (email, full_name) VALUES ('RAHIM@mail.com', 'Rahim Uddin')
ON CONFLICT (lower(email)) DO NOTHING RETURNING id;
INSERT INTO customers (email, full_name) VALUES ('RAHIM@mail.com', 'Rahim Uddin')
ON CONFLICT (email) DO NOTHING;
```

```
 id
----
(0 rows)

INSERT 0 0
ERROR:  there is no unique or exclusion constraint matching the ON CONFLICT specification
```

The target is the **index's** expression, `lower(email)`, not the column.

---

## 3. Get-or-create

An API receives a list of tag names and needs the ID of each one, whether it existed or not. `ON CONFLICT DO NOTHING … RETURNING` only returns the new ones, so the existing ones are added with a second query in the same statement:

```sql
WITH input(name) AS (VALUES ('gift'), ('wedding')),
ins AS (
    INSERT INTO tags (name) SELECT name FROM input
    ON CONFLICT (name) DO NOTHING
    RETURNING id, name
)
SELECT id, name, 'created' AS how FROM ins
UNION ALL
SELECT t.id, t.name, 'existed' FROM tags t JOIN input i ON i.name = t.name
WHERE  NOT EXISTS (SELECT 1 FROM ins WHERE ins.name = t.name)
ORDER  BY name;
```

```
 id |  name   |   how
----+---------+---------
  1 | gift    | existed
 11 | wedding | created
```

The second `SELECT` sees `gift` (committed earlier) but not `wedding`: all parts of a statement see the same snapshot, taken before the `INSERT` (Lesson 5.1). That's why the new rows come from `RETURNING` and the old ones from the table.

A shorter version is often suggested: `ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name RETURNING id`. It returns every row, but it **rewrites** each existing row (a new row version, `UPDATE` triggers, a row lock) only to read its ID. Fine for a handful of rows; not for a hot table.

---

## 4. `ON CONFLICT DO UPDATE`

### 4.1 `EXCLUDED`, and the change guard

The supplier's feed: the mug unchanged, the jar restocked at a new price, and a new bulb.

```sql
INSERT INTO products (category_id, sku, name, price, stock, is_published)
SELECT c.id, v.sku, v.name, v.price, v.stock, true
FROM (VALUES
  ('kitchen',  'KIT-MUG-350', 'Ceramic Mug',       12.50, 120),
  ('kitchen',  'KIT-JAR-GLS', 'Glass Storage Jar',  8.00,  50),
  ('lighting', 'LGT-BLB-E27', 'Warm LED Bulb E27',  6.50, 300)
) AS v(cat, sku, name, price, stock)
JOIN categories c ON c.slug = v.cat
ON CONFLICT (sku) DO UPDATE
SET    price = EXCLUDED.price, stock = EXCLUDED.stock, updated_at = now()
WHERE  products.price IS DISTINCT FROM EXCLUDED.price
   OR  products.stock IS DISTINCT FROM EXCLUDED.stock
RETURNING sku, price, stock, (xmax = 0) AS was_inserted;
```

```
     sku     | price | stock | was_inserted
-------------+-------+-------+--------------
 KIT-JAR-GLS |  8.00 |    50 | f
 LGT-BLB-E27 |  6.50 |   300 | t
(2 rows)

INSERT 0 2
```

- In `DO UPDATE`, **`products.price`** is the existing row and **`EXCLUDED.price`** is the row you tried to insert (the one "excluded" by the conflict).
- **The `WHERE` is the change guard**: if nothing changed, the row isn't updated at all. The mug isn't in the result: it was found, compared, and left alone.
- **`(xmax = 0) AS was_inserted`**: a freshly inserted row version has no `xmax`; an updated one has the updating transaction's ID there (Lesson 11.1 explains `xmax`). `t` means inserted, `f` updated.

### 4.2 What the guard saves

A sync job that runs every few minutes sends mostly unchanged rows. The whole 18-product catalogue, unchanged, upserted 1,000 times, once without the `WHERE` and once with it (lab measurement, with `updated_at` compared to the start time):

| Feed applied 1,000 times | Rows rewritten | WAL written | `updated_at` changed |
|---|---|---|---|
| No guard | about 17,000 | 2.7 MB | 18 of 18 products |
| `IS DISTINCT FROM` guard | **0** | 1.1 MB | **0** |

Without the guard, every run rewrote every product: a new row version each time (Lesson 11.1), dead rows for `VACUUM`, WAL for every replica and backup, and an `updated_at` that no longer means "last changed": every product looked edited a minute ago. (The guarded run still wrote some WAL: `ON CONFLICT DO UPDATE` locks each conflicting row even when its `WHERE` then skips the update.)

### 4.3 `IS DISTINCT FROM`, not `<>`

The bamboo tray has no description (`NULL`); the feed sends one:

```sql
BEGIN;
INSERT INTO products (category_id, sku, name, price, stock, description)
VALUES (1, 'KIT-TRAY-BMB', 'Bamboo Serving Tray', 25.00, 40, 'Natural bamboo, 45x30 cm')
ON CONFLICT (sku) DO UPDATE SET description = EXCLUDED.description
WHERE  products.description <> EXCLUDED.description
RETURNING sku, description;
```

```
 sku | description
-----+-------------
(0 rows)

INSERT 0 0
```

`NULL <> 'Natural bamboo…'` is not true but **unknown**, so the `WHERE` skipped the update, silently. With `IS DISTINCT FROM`, which treats NULL as a value:

```sql
INSERT INTO products (category_id, sku, name, price, stock, description)
VALUES (1, 'KIT-TRAY-BMB', 'Bamboo Serving Tray', 25.00, 40, 'Natural bamboo, 45x30 cm')
ON CONFLICT (sku) DO UPDATE SET description = EXCLUDED.description
WHERE  products.description IS DISTINCT FROM EXCLUDED.description
RETURNING sku, description;
ROLLBACK;
```

```
     sku      |       description
--------------+--------------------------
 KIT-TRAY-BMB | Natural bamboo, 45x30 cm
```

Always `IS DISTINCT FROM` in change guards (Lesson 2.4).

### 4.4 Deltas: add, don't overwrite

Some feeds send **received units** rather than the current stock. Combine the existing row and `EXCLUDED`:

```sql
INSERT INTO products (category_id, sku, name, price, stock)
SELECT c.id, v.sku, v.name, v.price, v.stock
FROM (VALUES ('kitchen', 'KIT-MUG-350', 'Ceramic Mug', 12.50, 30),
             ('kitchen', 'KIT-JAR-GLS', 'Glass Storage Jar', 8.00, 25)) AS v(cat, sku, name, price, stock)
JOIN categories c ON c.slug = v.cat
ON CONFLICT (sku) DO UPDATE SET stock = products.stock + EXCLUDED.stock, updated_at = now()
RETURNING sku, stock;
```

```
     sku     | stock
-------------+-------
 KIT-MUG-350 |   150
 KIT-JAR-GLS |    75
```

(After section 4.1's run, the jar had 50.) A delta feed is **not** idempotent: running it twice adds twice. Record which delivery you applied (a `UNIQUE` batch ID, inserted with `ON CONFLICT DO NOTHING` first) if retries are possible.

---

## 5. Batches

### 5.1 The same key twice in one statement

The supplier's file lists the mug twice, with two prices:

```sql
INSERT INTO products (category_id, sku, name, price, stock)
VALUES (1, 'KIT-MUG-350', 'Ceramic Mug', 13.00, 100),
       (1, 'KIT-MUG-350', 'Ceramic Mug', 14.00,  90)
ON CONFLICT (sku) DO UPDATE SET price = EXCLUDED.price;
```

```
ERROR:  ON CONFLICT DO UPDATE command cannot affect row a second time
HINT:  Ensure that no rows proposed for insertion within the same command have duplicate constrained values.
```

PostgreSQL won't guess which line should win. Decide yourself, before the insert: the last line of the file wins with `DISTINCT ON` (Lesson 2.5), or a delta feed sums them with `GROUP BY`:

```sql
WITH raw_feed(line, sku, price, stock) AS (
    VALUES (1, 'KIT-MUG-350', 13.00, 100), (2, 'KIT-MUG-350', 14.00, 90)
), latest AS (
    SELECT DISTINCT ON (sku) sku, price, stock FROM raw_feed ORDER BY sku, line DESC
)
INSERT INTO products (category_id, sku, name, price, stock)
SELECT 1, sku, 'Ceramic Mug', price, stock FROM latest
ON CONFLICT (sku) DO UPDATE SET price = EXCLUDED.price, stock = EXCLUDED.stock, updated_at = now()
RETURNING sku, price, stock;
```

```
     sku     | price | stock
-------------+-------+-------
 KIT-MUG-350 | 14.00 |    90
```

(`DO NOTHING` accepts duplicates in a batch: the second copy just conflicts with the first.)

### 5.2 Two batches, opposite order: a deadlock

Two sync jobs run at once. Job A's feed lists the mug, then the spoons; job B's lists the spoons, then the mug. Each upsert locks the row it updates, until its transaction commits:

```sql
-- A
BEGIN;
INSERT INTO products (category_id, sku, name, price, stock) VALUES (1, 'KIT-MUG-350', 'Ceramic Mug', 12.50, 100)
ON CONFLICT (sku) DO UPDATE SET stock = EXCLUDED.stock;
-- B
BEGIN;
INSERT INTO products (category_id, sku, name, price, stock) VALUES (1, 'KIT-SPN-SET', 'Wooden Spoon Set', 9.99, 150)
ON CONFLICT (sku) DO UPDATE SET stock = EXCLUDED.stock;
INSERT INTO products (category_id, sku, name, price, stock) VALUES (1, 'KIT-MUG-350', 'Ceramic Mug', 12.50, 90)
ON CONFLICT (sku) DO UPDATE SET stock = EXCLUDED.stock;      -- waits for A's mug
-- A
INSERT INTO products (category_id, sku, name, price, stock) VALUES (1, 'KIT-SPN-SET', 'Wooden Spoon Set', 9.99, 160)
ON CONFLICT (sku) DO UPDATE SET stock = EXCLUDED.stock;      -- waits for B's spoons
```

Each waits for the other. After one second PostgreSQL notices and cancels one of them:

```
ERROR:  deadlock detected
DETAIL:  Process 249 waits for ShareLock on transaction 4885; blocked by process 248.
Process 248 waits for ShareLock on transaction 4886; blocked by process 249.
```

The other one carries on. The fix is to make every job lock rows in the **same order**: sort the feed by the key (`ORDER BY sku` in the `SELECT` that feeds the `INSERT`), and keep each batch in its own short transaction. Lesson 11.4 covers deadlocks in depth.

---

## 6. Why `ON CONFLICT` doesn't race

Section 1's race, with `ON CONFLICT` instead of look-up-then-insert. Two terminals, same new SKU:

```sql
-- A
BEGIN;
INSERT INTO products (category_id, sku, name, price, stock) VALUES (1, 'KIT-BWL-WOD', 'Wooden Bowl', 14.00, 40)
ON CONFLICT (sku) DO UPDATE SET stock = EXCLUDED.stock
RETURNING sku, stock, (xmax = 0) AS was_inserted;
```

```
     sku     | stock | was_inserted
-------------+-------+--------------
 KIT-BWL-WOD |    40 | t
```

```sql
-- B: the same, with stock 35. It waits…
-- A
COMMIT;
```

B's statement then finishes, **without an error**:

```
     sku     | stock | was_inserted
-------------+-------+--------------
 KIT-BWL-WOD |    35 | f
```

`ON CONFLICT` checks the unique index and inserts as one operation ("speculative insertion"). B found A's uncommitted row in the index, waited for A to commit, and then took the `DO UPDATE` path. Had A rolled back, B would have inserted. Either way, no `duplicate key` error: the guarantee that section 1's code couldn't give.

---

## 7. Partial unique indexes and exclusion constraints

### 7.1 Repeat the index's `WHERE`

Lesson 8.4 will add a **partial** unique index so a payment provider's ID can't be recorded twice, while payments without one (cash, manual) stay allowed:

```sql
CREATE UNIQUE INDEX payments_provider_ref_uidx ON payments (provider_ref) WHERE provider_ref IS NOT NULL;
```

To use it as a conflict target, the `ON CONFLICT` must **repeat its `WHERE`**:

```sql
-- in BEGIN … ROLLBACK, after the CREATE INDEX above
INSERT INTO payments (order_id, amount, status, provider_ref) VALUES (12, 45.00, 'captured', 'evt_123')
ON CONFLICT (provider_ref) WHERE provider_ref IS NOT NULL DO NOTHING RETURNING id;
INSERT INTO payments (order_id, amount, status, provider_ref) VALUES (12, 45.00, 'captured', 'evt_123')
ON CONFLICT (provider_ref) WHERE provider_ref IS NOT NULL DO NOTHING RETURNING id;
INSERT INTO payments (order_id, amount, status, provider_ref) VALUES (12, 45.00, 'captured', 'evt_123')
ON CONFLICT (provider_ref) DO NOTHING;
```

```
 id
----
  1
INSERT 0 1
 id
----
(0 rows)
INSERT 0 0
ERROR:  there is no unique or exclusion constraint matching the ON CONFLICT specification
```

The first delivery of event `evt_123` was recorded, the second skipped (an idempotent webhook, exercise Q10), and without the `WHERE` PostgreSQL couldn't find an index that applies to every row.

### 7.2 Exclusion constraints: `DO NOTHING` only

Lesson 6.4's flash sales can't overlap (`flash_sales_no_overlap`, an exclusion constraint). Inserting a copy of an existing sale:

```sql
INSERT INTO flash_sales (product_id, name, discount_pct, active_during)
SELECT product_id, 'Again', 10, active_during FROM flash_sales ORDER BY id LIMIT 1
ON CONFLICT ON CONSTRAINT flash_sales_no_overlap DO UPDATE SET discount_pct = EXCLUDED.discount_pct;
-- the same with DO NOTHING
```

```
ERROR:  ON CONFLICT DO UPDATE not supported with exclusion constraints
INSERT 0 0
```

"Overlapping" can match several existing rows, so there's no single row to update. `DO NOTHING` works. (`ON CONFLICT ON CONSTRAINT name` is the other way to name a target.)

---

## 8. `MERGE`

### 8.1 Several rules in one statement

`ON CONFLICT` has two outcomes: insert, or do one thing on a conflict. The supplier's feed now also carries a `discontinued` flag, and the sync has four rules:

1. Known SKU, discontinued → unpublish it, stock 0
2. Known SKU, price or stock changed → update them
3. New SKU, not discontinued → insert it
4. New SKU, discontinued → ignore it

That's what **`MERGE`** (SQL standard, PostgreSQL 15+) is for:

```sql
BEGIN;
WITH supplier_feed(cat, sku, name, price, stock, discontinued) AS (
    VALUES
      ('kitchen',  'KIT-TRAY-BMB', 'Bamboo Serving Tray', 25.00,   0, true),    -- rule 1
      ('lighting', 'LGT-LMP-TBL',  'Table Lamp',          42.00,  35, false),   -- rule 2
      ('kitchen',  'KIT-MUG-350',  'Ceramic Mug',         12.50, 120, false),   -- unchanged
      ('textiles', 'TEX-MAT-BTH',  'Cotton Bath Mat',     18.00,  60, false),   -- rule 3
      ('textiles', 'TEX-RUG-OLD',  'Discontinued Rug',    50.00,   0, true)     -- rule 4
)
MERGE INTO products AS p
USING (SELECT c.id AS category_id, f.* FROM supplier_feed f JOIN categories c ON c.slug = f.cat) AS s
ON p.sku = s.sku
WHEN MATCHED AND s.discontinued THEN
    UPDATE SET is_published = false, stock = 0, updated_at = now()
WHEN MATCHED AND (p.price IS DISTINCT FROM s.price OR p.stock IS DISTINCT FROM s.stock) THEN
    UPDATE SET price = s.price, stock = s.stock, updated_at = now()
WHEN NOT MATCHED AND NOT s.discontinued THEN
    INSERT (category_id, sku, name, price, stock, is_published)
    VALUES (s.category_id, s.sku, s.name, s.price, s.stock, true)
RETURNING merge_action() AS action, p.sku, p.price, p.stock, p.is_published;
ROLLBACK;
```

```
 action |     sku      | price | stock | is_published
--------+--------------+-------+-------+--------------
 UPDATE | KIT-TRAY-BMB | 25.00 |     0 | f
 UPDATE | LGT-LMP-TBL  | 42.00 |    35 | t
 INSERT | TEX-MAT-BTH  | 18.00 |    60 | t
(3 rows)

MERGE 3
```

- For each source row, the `WHEN` clauses are tried **top to bottom**, and **only the first** that matches runs. The unchanged mug matched no clause and was left alone; the discontinued unknown rug matched none either.
- `ON` is any join condition; it doesn't need a unique constraint.
- A branch can also `DELETE` or `DO NOTHING`.
- **`RETURNING`** with **`merge_action()`** (`INSERT`, `UPDATE` or `DELETE`) is new in PostgreSQL 17; it's clearer than `(xmax = 0)`.

### 8.2 Rows missing from the feed

PostgreSQL 17 also added **`WHEN NOT MATCHED BY SOURCE`**: target rows that no source row matched. The textiles supplier sends its full list every night; any textile product missing from it should be unpublished:

```sql
BEGIN;
WITH feed(sku, price, stock) AS (VALUES ('TEX-CUS-CTN', 11.00, 60), ('TEX-NAP-LIN', 16.50, 40))
MERGE INTO products AS p
USING feed AS s ON p.sku = s.sku
WHEN MATCHED AND p.stock IS DISTINCT FROM s.stock THEN
    UPDATE SET stock = s.stock, updated_at = now()
WHEN NOT MATCHED BY SOURCE AND p.category_id = (SELECT id FROM categories WHERE slug = 'textiles')
                           AND p.is_published THEN
    UPDATE SET is_published = false, updated_at = now()
RETURNING merge_action() AS action, p.sku, p.stock, p.is_published;
ROLLBACK;
```

```
 action |     sku     | stock | is_published
--------+-------------+-------+--------------
 UPDATE | TEX-NAP-LIN |    40 | f
 UPDATE | TEX-THR-WOL |     0 | f
```

The napkins got their new stock (they were already unpublished in the seed); the wool throw, missing from the feed, was unpublished; the cushion cover was unchanged. **The condition on `BY SOURCE` matters**: without `p.category_id = …`, every product of every other supplier is "missing from this feed", and the statement would have unpublished the whole shop.

### 8.3 `MERGE` races

Section 6's race again, with two `MERGE`s inserting the same new SKU:

```sql
-- A
BEGIN;
MERGE INTO products p USING (VALUES ('KIT-BWL-WOD', 14.00, 40)) AS s(sku, price, stock) ON p.sku = s.sku
WHEN MATCHED THEN UPDATE SET stock = s.stock
WHEN NOT MATCHED THEN INSERT (category_id, sku, name, price, stock) VALUES (1, s.sku, 'Wooden Bowl', s.price, s.stock);
-- B: the same MERGE, with stock 35. It waits…
-- A
COMMIT;
```

```
ERROR:  duplicate key value violates unique constraint "products_sku_key"
DETAIL:  Key (sku)=(KIT-BWL-WOD) already exists.
```

`MERGE` decides "matched or not" by its join, from its snapshot, then acts. Both saw no bowl, both chose `INSERT`, and B's insert hit the unique index. **`MERGE` is not a concurrency-safe upsert.** Use it for syncs where one job runs at a time (or that can retry), and `INSERT … ON CONFLICT` wherever concurrent writers may create the same key.

---

## 9. Choosing, and the feed at full size

### 9.1 Which one

| Situation | Use | Why |
|---|---|---|
| Insert if missing, by a unique key, from concurrent requests (sign-up, get-or-create, webhooks) | **`INSERT … ON CONFLICT`** | Can't race (section 6) |
| Insert or update by a unique key | **`INSERT … ON CONFLICT DO UPDATE`** with a change guard | One statement, concurrency-safe, no useless rewrites |
| A sync with several rules (update, discontinue, delete, ignore), one job at a time | **`MERGE`** | Readable branches, any join condition, `DELETE` |
| Rows missing from a full feed must be unpublished or deleted | **`MERGE … WHEN NOT MATCHED BY SOURCE`** (PG 17+), with a condition | One statement instead of two |
| Matching on a condition with no unique index | **`MERGE`** | `ON CONFLICT` needs a unique index |

### 9.2 500 rows

A 500-row feed (the 18 known SKUs, changed, and 482 new ones), applied two ways on the lab server:

| Method | Statements | Time |
|---|---|---|
| Look up each SKU, then `INSERT` or `UPDATE` (like section 1's code), autocommit | 1,000 | **4.0–9.5 s** |
| One `INSERT … SELECT … ON CONFLICT DO UPDATE`, sorted by SKU | 1 | **24 ms** |

Every statement of the loop was a transaction that waited for its own WAL flush (Lesson 7.1, section 4.2), and that's on a local connection; over a network, each one also pays a round trip. In the application, send the whole feed as arrays and unnest them in one statement:

```js
await db.query(
  `INSERT INTO products (category_id, sku, name, price, stock)
   SELECT * FROM unnest($1::bigint[], $2::text[], $3::text[], $4::numeric[], $5::int[]) AS f(category_id, sku, name, price, stock)
   ORDER BY sku
   ON CONFLICT (sku) DO UPDATE SET price = EXCLUDED.price, stock = EXCLUDED.stock, updated_at = now()
   WHERE products.price IS DISTINCT FROM EXCLUDED.price OR products.stock IS DISTINCT FROM EXCLUDED.stock`,
  [feed.map((r) => r.categoryId), feed.map((r) => r.sku), feed.map((r) => r.name), feed.map((r) => r.price), feed.map((r) => r.stock)]);
```

For tens of thousands of rows, `COPY` the feed into a staging table first, then upsert from it in one statement.

---

## 10. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Look up, then insert or update, in application code | Slow (two statements per row); `duplicate key` when two workers create the same key | `INSERT … ON CONFLICT` |
| `ON CONFLICT DO NOTHING` without a target | Unexpected violations on other constraints silently skipped | Name the target: `ON CONFLICT (sku)` |
| A target that doesn't match a unique index (`(name)`, `(email)` instead of `(lower(email))`) | `no unique or exclusion constraint matching the ON CONFLICT specification` | Use the exact indexed column or expression |
| A partial unique index as target without its `WHERE` | The same error | Repeat the index's `WHERE` after the target |
| `DO UPDATE` without a change guard | Every unchanged row rewritten (about 17,000 rewrites for an unchanged feed), `updated_at` meaningless | `WHERE t.col IS DISTINCT FROM EXCLUDED.col` |
| `<>` in the guard | NULL → value changes silently skipped | `IS DISTINCT FROM` |
| The same key twice in one `DO UPDATE` batch | `cannot affect row a second time` | `DISTINCT ON` (last wins) or `GROUP BY` (sum) first |
| Concurrent batches in different key orders | `deadlock detected` | `ORDER BY` the key in the source; short transactions |
| `DO UPDATE` on an exclusion constraint | `ON CONFLICT DO UPDATE not supported with exclusion constraints` | `DO NOTHING`, or handle overlaps explicitly |
| `MERGE` as an upsert for concurrent requests | Occasional `duplicate key` errors | `INSERT … ON CONFLICT` |
| `WHEN NOT MATCHED BY SOURCE` without a condition | Every row not in this feed changed or deleted | Restrict it to the feed's scope (supplier, category) |
| Re-running a delta feed | Stock added twice | Record applied batches with a unique ID |

---

## 11. Exercises

Reset first, and wrap each write in `BEGIN … ROLLBACK`.

**Q1.** Insert the tags `eco`, `artisan`, `gift` and `winter-sale` in one statement, skipping existing ones and returning the new rows. Which IDs do they get, and why aren't they consecutive?

**Q2.** Write a get-or-create query for the tags `gift`, `handmade` and `kids` that returns the ID of all three without updating the existing ones.

**Q3.** Upsert this feed into `products`, skipping unchanged rows, returning `sku`, `price`, `stock` and `was_inserted`: `KIT-MUG-350` (kitchen, 12.50, 120, unchanged), `KIT-SPN-SET` (kitchen, `Wooden Spoon Set`, 10.50, 250), `DEC-CND-SOY` (home-decor, `Soy Wax Candle`, 16.00, 80, new). How many rows come back?

**Q4.** A shipment arrives: +30 mugs and +25 jars. Write the upsert that **adds** to the current stock. What happens if the job runs twice, and how would you prevent it?

**Q5.** Reproduce `cannot affect row a second time` with a feed listing `KIT-MUG-350` twice (13.00, then 13.50), then fix it so the **last** line wins.

**Q6.** Write a `MERGE` for: `KIT-JAR-GLS` discontinued (unpublish, stock 0); `DEC-CLK-WAL` at 38.00 with stock 20; `LGT-BLB-LED` (`Warm LED Bulb`, lighting, 7.00, 150) new. Return what happened to each row.

**Q7.** Why does `ON CONFLICT (name) DO NOTHING` fail on `products` but work on `tags`? And why does `ON CONFLICT (email)` fail on `customers`?

**Q8.** In section 6, what would B's statement have done if A had run `ROLLBACK` instead of `COMMIT`? And in section 1's look-up-then-insert version?

**Q9.** A colleague wants to replace every `INSERT … ON CONFLICT` in the API with `MERGE`, "because it's standard SQL". What do you tell them?

**Q10.** The payment provider delivers webhooks "at least once": the same event (`provider_ref = 'evt_123'`) can arrive twice, even at the same moment. Using Lesson 8.4's `payments_provider_ref_uidx`, make recording it idempotent, and say how the handler knows whether it was the first delivery.

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.**

```sql
INSERT INTO tags (name) VALUES ('eco'), ('artisan'), ('gift'), ('winter-sale')
ON CONFLICT (name) DO NOTHING RETURNING id, name;
```

```
 id |    name
----+-------------
  7 | artisan
  9 | winter-sale
```

(On a fresh reset.) Each proposed row took a sequence number before its conflict was detected: `eco` used 6 and `gift` 8.

**A2.**

```sql
WITH input(name) AS (VALUES ('gift'), ('handmade'), ('kids')),
ins AS (INSERT INTO tags (name) SELECT name FROM input ON CONFLICT (name) DO NOTHING RETURNING id, name)
SELECT id, name FROM ins
UNION ALL
SELECT t.id, t.name FROM tags t JOIN input i ON i.name = t.name
WHERE  NOT EXISTS (SELECT 1 FROM ins WHERE ins.name = t.name)
ORDER  BY name;
```

```
 id |   name
----+----------
  1 | gift
  2 | handmade
 12 | kids
```

(`kids` got 12 here because Q1's rolled-back attempt had already used numbers 6 to 9, and this statement used 10 and 11 for `gift` and `handmade`. Your number depends on what ran before.)

**A3.**

```sql
INSERT INTO products (category_id, sku, name, price, stock, is_published)
SELECT c.id, v.sku, v.name, v.price, v.stock, true
FROM (VALUES ('kitchen', 'KIT-MUG-350', 'Ceramic Mug', 12.50, 120),
             ('kitchen', 'KIT-SPN-SET', 'Wooden Spoon Set', 10.50, 250),
             ('home-decor', 'DEC-CND-SOY', 'Soy Wax Candle', 16.00, 80)) AS v(cat, sku, name, price, stock)
JOIN categories c ON c.slug = v.cat
ON CONFLICT (sku) DO UPDATE SET price = EXCLUDED.price, stock = EXCLUDED.stock, updated_at = now()
WHERE  products.price IS DISTINCT FROM EXCLUDED.price OR products.stock IS DISTINCT FROM EXCLUDED.stock
RETURNING sku, price, stock, (xmax = 0) AS was_inserted;
```

```
     sku     | price | stock | was_inserted
-------------+-------+-------+--------------
 KIT-SPN-SET | 10.50 |   250 | f
 DEC-CND-SOY | 16.00 |    80 | t
```

Two rows: the unchanged mug was skipped by the guard.

**A4.** Section 4.4's statement with these quantities: the mug goes 120 → 150, the jar 0 → 25. Run twice, it adds twice (180 and 50). Prevent it by recording the shipment first, in the same transaction: a table `stock_receipts (shipment_id text PRIMARY KEY, …)`, `INSERT … ON CONFLICT (shipment_id) DO NOTHING RETURNING shipment_id`, and apply the delta only if that returned a row.

**A5.** Section 5.1, with 13.00 and 13.50: the error, then `DISTINCT ON (sku) … ORDER BY sku, line DESC` returns the 13.50 line, and the upsert sets the mug's price to 13.50.

**A6.**

```sql
WITH feed(cat, sku, name, price, stock, discontinued) AS (VALUES
  ('kitchen',    'KIT-JAR-GLS', 'Glass Storage Jar', 7.50,   0, true),
  ('home-decor', 'DEC-CLK-WAL', 'Wall Clock',       38.00,  20, false),
  ('lighting',   'LGT-BLB-LED', 'Warm LED Bulb',     7.00, 150, false))
MERGE INTO products AS p
USING (SELECT c.id AS category_id, f.* FROM feed f JOIN categories c ON c.slug = f.cat) AS s ON p.sku = s.sku
WHEN MATCHED AND s.discontinued THEN UPDATE SET is_published = false, stock = 0, updated_at = now()
WHEN MATCHED AND (p.price IS DISTINCT FROM s.price OR p.stock IS DISTINCT FROM s.stock) THEN
    UPDATE SET price = s.price, stock = s.stock, updated_at = now()
WHEN NOT MATCHED AND NOT s.discontinued THEN
    INSERT (category_id, sku, name, price, stock, is_published) VALUES (s.category_id, s.sku, s.name, s.price, s.stock, true)
RETURNING merge_action() AS action, p.sku, p.price, p.stock, p.is_published;
```

```
 action |     sku     | price | stock | is_published
--------+-------------+-------+-------+--------------
 UPDATE | KIT-JAR-GLS |  7.50 |     0 | f
 UPDATE | DEC-CLK-WAL | 38.00 |    20 | t
 INSERT | LGT-BLB-LED |  7.00 |   150 | t
```

**A7.** A conflict target must match a unique constraint or unique index exactly. `tags` has `UNIQUE (name)`; `products` is unique on `sku`, not `name`. `customers` is unique on the **expression** `lower(email)` (Lesson 3.3), so the target is `(lower(email))`; plain `email` has no unique index.

**A8.** With `ON CONFLICT`: B would **insert** the bowl itself (stock 35, `was_inserted = t`): A's row never existed. With look-up-then-insert: B's `INSERT` would also succeed after A's rollback. The race only fails when both commit; the trouble is that the application can't know in advance which case it's in.

**A9.** `MERGE` is right for multi-rule syncs, but it isn't concurrency-safe for inserts: two concurrent `MERGE`s that both find no row both insert, and one fails with `duplicate key` (section 8.3). The API's upserts run concurrently by nature (two requests, two webhooks), so they should stay `INSERT … ON CONFLICT`, which waits and takes the update or skip path instead.

**A10.**

```sql
INSERT INTO payments (order_id, amount, status, provider_ref)
VALUES ($1, $2, 'captured', $3)
ON CONFLICT (provider_ref) WHERE provider_ref IS NOT NULL DO NOTHING
RETURNING id;
```

If `RETURNING` gives a row, this is the first delivery: in the same transaction, mark the order paid and enqueue the confirmation email. If it gives no row, the event was already recorded: answer the provider `200 OK` and do nothing else. Two simultaneous deliveries can't both insert: the second waits for the first and then takes the `DO NOTHING` path (section 6). The `WHERE provider_ref IS NOT NULL` must be repeated, or PostgreSQL can't use the partial index (section 7.1). Lesson 8.4 wraps exactly this in `shop.process_payment_result()`.

</details>

---

## Summary

- **Look up, then write** is slow (500 rows: **4.0–9.5 s** as 1,000 statements, **24 ms** as one) and **races**: two workers both saw no bowl, and the second got `duplicate key`.
- **`ON CONFLICT DO NOTHING`** makes inserts idempotent. `RETURNING` shows only new rows (tags got IDs 7 and 9: conflicts use sequence numbers too). **Name the target**: `ON CONFLICT (slug)` still raised the unexpected conflict on `name`, while no target hid it. The target must match a unique index exactly, including expressions (`lower(email)`).
- **Get-or-create**: `ON CONFLICT DO NOTHING RETURNING` plus a `UNION ALL` of the existing rows, without rewriting them.
- **`DO UPDATE`** uses **`EXCLUDED`** (the proposed row) and the existing row; **`(xmax = 0)`** tells inserts from updates. The **`IS DISTINCT FROM` guard** took an unchanged feed run 1,000 times from about **17,000 rewrites to 0** and kept `updated_at` honest; `<>` silently skipped a NULL description.
- **Batches**: the same key twice → `cannot affect row a second time` (use `DISTINCT ON`); two batches in opposite order → **`deadlock detected`** (sort by key).
- **`ON CONFLICT` doesn't race**: the second session waited and took the update path. Partial unique indexes need their **`WHERE` repeated**; exclusion constraints allow **`DO NOTHING` only**.
- **`MERGE`** runs the first matching `WHEN` per row, with `RETURNING merge_action()` and **`WHEN NOT MATCHED BY SOURCE`** (PostgreSQL 17+, restrict it to the feed's scope). It's **not** concurrency-safe: the second of two racing `MERGE`s failed with `duplicate key`.

**Next:** [Lesson 7.3: Views & Materialized Views](3_views_materialized_views.md). Building a ShopNest dashboard that doesn't hit the main tables on every page load: regular views, updatable views, `WITH CHECK OPTION`, materialized views, and `REFRESH MATERIALIZED VIEW CONCURRENTLY`.
