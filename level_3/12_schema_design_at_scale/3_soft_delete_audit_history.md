# Lesson 12.3: Soft Delete, Audit & History

> **Level:** Advanced · **Time:** about 80 minutes · **Needs:** Lessons 6.1 (JSONB), 6.4 (range types, exclusion constraints), 7.2 (`ON CONFLICT`), 8.3 (`shop.audit_log` and its trigger), 9.2 (partial indexes), 12.1 (partitioned `audit_log`), 12.2 (sellers, composite FKs)

## What you'll learn

1. Why a **hard `DELETE`** is often impossible or harmful (foreign keys, cascades, lost history)
2. **Restoring** a deleted row from the audit log with `jsonb_populate_record`, and what that can't bring back
3. **Soft delete** with `deleted_at`: partial unique indexes, views, `ON CONFLICT`, and the queries that quietly forget the filter
4. Using the audit log to answer **"who changed what, when"**, and how much full-row auditing costs
5. **History tables** with PostgreSQL 18's **temporal primary keys** (`WITHOUT OVERLAPS`): "what was the price on 15 November?"
6. **Temporal foreign keys** (`PERIOD`), also new in PostgreSQL 18
7. The **right to be forgotten**: why soft delete and audit logs aren't enough, and how to anonymize

> 🔄 This lesson adds **migration 020** (soft delete for `products`, and `shop.product_price_history`, section 0). Add `shop.product_price_history` to the `TRUNCATE` line in `seeds/001_seed_core.sql` (it references `products`), then run `./seeds/reset.sh` and `seeds/007_seed_sellers.sql`.
>
> ⚠️ Timestamps in the output are from the day this lesson was run (2026-12-17). Yours will be your own "now".

---

## 0. Setup: migration 020

Create `migrations/020_soft_delete_price_history.sql`:

```sql
-- migrations/020_soft_delete_price_history.sql
-- Soft delete for products + a temporal price history table (Lesson 12.3).
-- Needs PostgreSQL 18 (WITHOUT OVERLAPS) and btree_gist (migration 009).

-- ---------------------------------------------------------------
-- 1. Soft delete
-- ---------------------------------------------------------------
ALTER TABLE shop.products ADD COLUMN deleted_at timestamptz;

COMMENT ON COLUMN shop.products.deleted_at IS
    'NULL = live. Set = deleted by the seller; hidden from the store, kept for order history.';

-- A SKU must be unique among a seller's LIVE products only, so a deleted SKU can be reused.
ALTER TABLE shop.products DROP CONSTRAINT products_seller_sku_key;
CREATE UNIQUE INDEX products_seller_sku_live_key
    ON shop.products (seller_id, sku)
    WHERE deleted_at IS NULL;

-- The storefront must never show deleted products
CREATE OR REPLACE VIEW shop.published_catalog
WITH (security_invoker = true) AS
SELECT p.id,
       p.sku,
       p.name,
       c.name AS category_name,
       c.slug AS category_slug,
       p.price,
       p.stock
FROM   shop.products p
JOIN   shop.categories c ON c.id = p.category_id
WHERE  p.is_published
AND    p.deleted_at IS NULL;

-- ---------------------------------------------------------------
-- 2. Price history: one row per period during which a price was valid
-- ---------------------------------------------------------------
CREATE TABLE shop.product_price_history (
    product_id bigint        NOT NULL,
    seller_id  bigint        NOT NULL,
    price      numeric(12,2) NOT NULL,
    valid      tstzrange     NOT NULL,
    CONSTRAINT product_price_history_pkey PRIMARY KEY (product_id, valid WITHOUT OVERLAPS),
    CONSTRAINT product_price_history_product_fkey
        FOREIGN KEY (product_id, seller_id) REFERENCES shop.products (id, seller_id) ON DELETE CASCADE
);

COMMENT ON TABLE shop.product_price_history IS
    'Price of each product over time. valid = [from, to); an open upper bound means "current price".';

CREATE OR REPLACE FUNCTION shop.track_price_history()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF TG_OP = 'UPDATE' AND OLD.price IS NOT DISTINCT FROM NEW.price THEN
        RETURN NULL;
    END IF;

    -- A second price change in the same transaction: now() hasn't moved, so fix the current row
    UPDATE shop.product_price_history
    SET    price = NEW.price
    WHERE  product_id = NEW.id AND upper_inf(valid) AND lower(valid) = now();
    IF FOUND THEN
        RETURN NULL;
    END IF;

    -- Close the current period, then open a new one
    UPDATE shop.product_price_history
    SET    valid = tstzrange(lower(valid), now())
    WHERE  product_id = NEW.id AND upper_inf(valid);

    INSERT INTO shop.product_price_history (product_id, seller_id, price, valid)
    VALUES (NEW.id, NEW.seller_id, NEW.price, tstzrange(now(), NULL));

    RETURN NULL;
END;
$$;

CREATE TRIGGER products_price_history_trg
    AFTER INSERT OR UPDATE OF price ON shop.products
    FOR EACH ROW
    EXECUTE FUNCTION shop.track_price_history();

-- Backfill: the current price has been valid since the product was created
INSERT INTO shop.product_price_history (product_id, seller_id, price, valid)
SELECT id, seller_id, price, tstzrange(created_at, NULL)
FROM   shop.products;
```

```bash
psql -h localhost -U shopnest_app -d shopnest_dev \
     -v ON_ERROR_STOP=1 -1 -f migrations/020_soft_delete_price_history.sql
# add shop.product_price_history to the TRUNCATE line in seeds/001_seed_core.sql, then:
./seeds/reset.sh
psql -h localhost -U shopnest_app -d shopnest_dev -v ON_ERROR_STOP=1 -1 -f seeds/007_seed_sellers.sql
```

Sections 3 and 5 explain each part.

---

## 1. The ShopNest problem

A support ticket from ShopNest's own store team:

> "Rafi deleted the **Terracotta Vase** by mistake this morning. Can you **restore** it, with its tags? Also, someone deleted the **Jute Rug** last week, and finance says the November sales report now shows different numbers than it did in November. And while you're at it: what was the mug's price on 15 November? A customer says they were overcharged."

Three different needs hide in there:

1. **Undo** a delete (restore).
2. Make deletes **not destroy history** that reports and orders depend on.
3. Know what data looked like **at a point in time**.

---

## 2. Why a hard `DELETE` hurts

### 2.1 Often you can't

```sql
DELETE FROM shop.products WHERE id = 1;    -- the Ceramic Mug
```

```
ERROR:  update or delete on table "products" violates RESTRICT setting of foreign key constraint "order_items_product_seller_fkey" on table "order_items"
DETAIL:  Key (id, seller_id)=(1, 1) is referenced from table "order_items".
```

Good: the foreign key from Lesson 12.2 (`ON DELETE RESTRICT`) protects order history. You can't delete a product that was ever sold. But the seller still wants it **gone from the store**.

### 2.2 When you can, it takes more than you think

The Terracotta Vase (product 10) was never ordered, so the delete works. Rafi logs in, and the app passes his name to the audit trigger as in Lesson 8.3:

```sql
BEGIN;
SET LOCAL app.user_id = 'seller:shopnest:rafi';
DELETE FROM shop.products WHERE id = 10;
COMMIT;
```

The delete **cascaded** (Lesson 3.2):

```sql
SELECT count(*) AS tags_left       FROM shop.product_tags          WHERE product_id = 10;   -- 0 (it had: gift, handmade)
SELECT count(*) AS price_rows_left FROM shop.product_price_history WHERE product_id = 10;   -- 0
```

What survived is the audit row. `shop.log_audit()` stores the whole old row as JSONB:

```sql
SELECT id, action, changed_by, changed_at,
       old_data ->> 'name' AS name, old_data ->> 'price' AS price
FROM   shop.audit_log
WHERE  table_name = 'products' AND record_id = 10 AND action = 'DELETE';
```

```
 id | action |      changed_by      |          changed_at           |      name       | price
----+--------+----------------------+-------------------------------+-----------------+-------
 64 | DELETE | seller:shopnest:rafi | 2026-12-17 15:08:07.895357+00 | Terracotta Vase | 22.00
```

---

## 3. Restoring a row from the audit log

`jsonb_populate_record(NULL::shop.products, json)` turns a JSONB object back into a `shop.products` row: each key fills the column of the same name. The obvious version fails twice:

```sql
INSERT INTO shop.products
SELECT * FROM jsonb_populate_record(NULL::shop.products,
                                    (SELECT old_data FROM shop.audit_log WHERE id = 64));
```

```
ERROR:  cannot insert a non-DEFAULT value into column "id"
DETAIL:  Column "id" is an identity column defined as GENERATED ALWAYS.
HINT:  Use OVERRIDING SYSTEM VALUE to override.
```

Adding `OVERRIDING SYSTEM VALUE` (to keep id 10, so old links still work) gets you to the next problem:

```
ERROR:  cannot insert a non-DEFAULT value into column "search_vec"
DETAIL:  Column "search_vec" is a generated column.
```

`search_vec` (Lesson 6.5) is computed from the other columns, so leave it out and list the rest:

```sql
BEGIN;
SET LOCAL app.user_id = 'admin:nadia';

INSERT INTO shop.products
      (id, category_id, sku, name, description, price, stock, weight_grams, is_published,
       created_at, updated_at, compare_at_price, attributes, image_paths, seller_id, deleted_at)
OVERRIDING SYSTEM VALUE
SELECT r.id, r.category_id, r.sku, r.name, r.description, r.price, r.stock, r.weight_grams, r.is_published,
       r.created_at, r.updated_at, r.compare_at_price, r.attributes, r.image_paths, r.seller_id, r.deleted_at
FROM   shop.audit_log a
CROSS  JOIN LATERAL jsonb_populate_record(NULL::shop.products, a.old_data) AS r
WHERE  a.id = 64;

COMMIT;
```

```
 id |     sku     |      name       | price | is_published
----+-------------+-----------------+-------+--------------
 10 | DEC-VAS-TER | Terracotta Vase | 22.00 | t
```

The product is back, with its original id, price, attributes and images. But:

```sql
SELECT count(*) AS tags FROM shop.product_tags WHERE product_id = 10;              -- 0
SELECT price, valid FROM shop.product_price_history WHERE product_id = 10;
```

```
 price |               valid
-------+------------------------------------
 22.00 | ["2026-12-17 15:08:14.382667+00",)
```

The **tags are gone for good**: `product_tags` isn't audited. The price history starts again **now**. The audit log only brings back what it recorded. Restoring from it is a good emergency tool, not a design for "undo".

> 💡 The restore itself is audited (an `INSERT` by `admin:nadia`), so the history shows both the delete and the restore.

---

## 4. Soft delete

Instead of deleting the row, **mark** it deleted. Migration 020 added `products.deleted_at`: `NULL` means live, a timestamp means deleted.

```sql
BEGIN;
SET LOCAL app.user_id = 'seller:shopnest:rafi';
UPDATE shop.products SET deleted_at = now() WHERE id = 8;     -- the Jute Rug
COMMIT;
```

Nothing cascades, `order_items` still points at a real row, the audit log records an `UPDATE`, and an "undo" is `UPDATE … SET deleted_at = NULL`. The storefront view hides it:

```sql
SELECT count(*) FROM shop.published_catalog;   -- 18 before, 17 after
```

That's the easy part. Soft delete changes the meaning of **every** query, index and constraint on the table.

### 4.1 Uniqueness: only among live rows

The seller wants to list a new, round Jute Rug with the same SKU. With the plain `UNIQUE (seller_id, sku)` from Lesson 12.2, the **deleted** rug would block it forever. Migration 020 replaced it with a **partial unique index** (Lesson 9.2):

```sql
CREATE UNIQUE INDEX products_seller_sku_live_key
    ON shop.products (seller_id, sku)
    WHERE deleted_at IS NULL;
```

```sql
BEGIN;
SET LOCAL app.seller_id = '1';
INSERT INTO shop.products (category_id, sku, name, price, stock, is_published)
VALUES (2, 'DEC-RUG-JUT', 'Jute Rug (round, 120 cm)', 39.00, 10, true)
RETURNING id, sku, name;
COMMIT;

SELECT id, sku, name, deleted_at IS NOT NULL AS deleted
FROM   shop.products WHERE sku = 'DEC-RUG-JUT' ORDER BY id;
```

```
 id |     sku     |           name           | deleted
----+-------------+--------------------------+---------
  8 | DEC-RUG-JUT | Jute Rug                 | t
 23 | DEC-RUG-JUT | Jute Rug (round, 120 cm) | f
```

Now try to **undo** the old delete:

```sql
UPDATE shop.products SET deleted_at = NULL WHERE id = 8;
```

```
ERROR:  duplicate key value violates unique constraint "products_seller_sku_live_key"
DETAIL:  Key (seller_id, sku)=(1, DEC-RUG-JUT) already exists.
```

Correct: two live products can't share a SKU. "Restore" needs a rule for this case (rename one SKU, or refuse). Exercise Q3.

### 4.2 `ON CONFLICT` must name the partial index's condition

The upserts from Lessons 7.2 and 12.2 break again:

```sql
INSERT INTO shop.products (category_id, sku, name, price, stock, seller_id)
VALUES (1, 'KIT-MUG-350', 'Ceramic Mug', 12.50, 100, 1)
ON CONFLICT (seller_id, sku) DO UPDATE SET price = EXCLUDED.price;
```

```
ERROR:  there is no unique or exclusion constraint matching the ON CONFLICT specification
```

There's no longer a unique constraint on `(seller_id, sku)`, only a partial unique **index**. Tell PostgreSQL which one by repeating its `WHERE`, exactly as with `email_jobs` in Lesson 11.3:

```sql
INSERT INTO shop.products (category_id, sku, name, price, stock, seller_id)
VALUES (1, 'KIT-MUG-350', 'Ceramic Mug', 12.50, 100, 1)
ON CONFLICT (seller_id, sku) WHERE deleted_at IS NULL
DO UPDATE SET price = EXCLUDED.price
RETURNING id, sku, price;
```

```
 id |     sku     | price
----+-------------+-------
  1 | KIT-MUG-350 | 12.50
```

### 4.3 Every query must remember

Finance's report counts products per category straight from the table:

```sql
SELECT c.slug, count(*) AS all_rows, count(*) FILTER (WHERE p.deleted_at IS NULL) AS live
FROM   shop.products p
JOIN   shop.categories c ON c.id = p.category_id
WHERE  c.slug = 'home-decor'
GROUP  BY c.slug;
```

```
    slug    | all_rows | live
------------+----------+------
 home-decor |        7 |    6
```

Without the filter, the deleted rug still counts. That's the most common soft-delete bug: **every** query must add `deleted_at IS NULL`, and nothing reminds you. Ways to make it harder to get wrong:

- **Views** for "live" data (like `published_catalog`), and point most code at them.
- **Partial indexes** `… WHERE deleted_at IS NULL` for live-row queries. They're smaller, and they only help queries that include the condition.
- **Row-Level Security** (Lesson 13.2) can hide deleted rows from the app role entirely, leaving them visible only to admin and report roles.

And sometimes you **want** deleted rows: November's sales report must include products that were sold in November and deleted later. That's why `order_items` points at the product, not at a copy.

### 4.4 When to use what

| Approach | Good for | Watch out for |
|---|---|---|
| **Hard delete** | Data with no history value: sessions, carts, expired tokens | Cascades; FK `RESTRICT` errors; no undo |
| **Soft delete** (`deleted_at`) | Rows other data points at (products, customers), and "undo"/"trash" features | Every query, unique constraint and upsert must account for it; the table never shrinks |
| **Archive table** (move on delete) | Old data rarely read (`shop.archived_orders`, Lesson 8.2) | Two places to query; FKs can't point into the archive |
| **Audit log** | Who changed what, and emergency restores | Not a substitute for soft delete: only audited tables, and restoring is manual |

---

## 5. History: "what was the price on 15 November?"

### 5.1 The audit log answers "who changed what"

Some price changes on the mug, by two admins:

```sql
BEGIN; SET LOCAL app.user_id = 'admin:nadia'; UPDATE shop.products SET price = 14.00 WHERE id = 1; COMMIT;
BEGIN; SET LOCAL app.user_id = 'admin:sadia'; UPDATE shop.products SET price = 11.00, compare_at_price = 14.00 WHERE id = 1; COMMIT;
BEGIN; SET LOCAL app.user_id = 'admin:nadia'; UPDATE shop.products SET stock = stock - 2 WHERE id = 1; COMMIT;
BEGIN; SET LOCAL app.user_id = 'admin:sadia';
UPDATE shop.products SET price = 13.00, compare_at_price = NULL WHERE id = 1;
UPDATE shop.products SET price = 12.75 WHERE id = 1;          -- changed her mind, same transaction
COMMIT;
```

Each audit row holds the whole old and new row. To see only **what changed**, compare them key by key with `jsonb_each` (Lesson 6.1):

```sql
SELECT a.changed_at::time(0) AS at, a.changed_by, d.key AS field,
       a.old_data -> d.key AS old_value, d.value AS new_value
FROM   shop.audit_log a
CROSS  JOIN LATERAL jsonb_each(a.new_data) AS d
WHERE  a.table_name = 'products' AND a.record_id = 1 AND a.action = 'UPDATE'
AND    d.value IS DISTINCT FROM a.old_data -> d.key
AND    d.key NOT IN ('updated_at', 'search_vec')
ORDER  BY a.id, d.key;
```

```
    at    |  changed_by  |      field       | old_value | new_value
----------+--------------+------------------+-----------+------------------------------
 15:07:49 | shopnest_app | attributes       | {}        | {"colors": ["white", …], …}
 15:07:49 | shopnest_app | image_paths      | []        | ["mug-front.jpg", …]
 15:08:37 | admin:nadia  | price            | 12.50     | 14.00
 15:08:38 | admin:sadia  | compare_at_price | null      | 14.00
 15:08:38 | admin:sadia  | price            | 14.00     | 11.00
 15:08:39 | admin:nadia  | stock            | 120       | 118
 15:08:40 | admin:sadia  | compare_at_price | 14.00     | null
 15:08:40 | admin:sadia  | price            | 11.00     | 13.00
 15:08:40 | admin:sadia  | price            | 13.00     | 12.75
```

(The first two rows are seeds 004 and 005, run without `app.user_id`, so the database role is recorded.)

This answers **who** and **when**. Answering "what was the price at 15:08:39?" from it means finding the last price change before that moment. That's possible, but awkward and slow on millions of audit rows.

### 5.2 What full-row auditing costs

```sql
SELECT action, count(*),
       round(avg(coalesce(pg_column_size(old_data), 0) + coalesce(pg_column_size(new_data), 0))) AS avg_bytes
FROM   shop.audit_log WHERE table_name = 'products' GROUP BY action;
```

```
 action | count | avg_bytes
--------+-------+-----------
 UPDATE |    33 |      1256
 INSERT |    24 |       554
 DELETE |     1 |       616
```

Nadia's stock change (`120 → 118`) produced an audit row of **1,480 bytes** of JSONB: the full product twice, including the description and the generated `search_vec`. The changed columns alone would have been **80 bytes**. At a million product updates a day, that's the difference between ~1.4 GB and ~80 MB of audit data per day. Exercise Q1 rewrites the trigger to store only changes. Whatever the format, **retention** is what keeps it bounded, and since Lesson 12.1 that's a monthly `DROP` of the oldest partition.

### 5.3 A history table with a temporal primary key

For questions about **values over time**, store them that way. `shop.product_price_history` has one row per period during which a price was valid, as a `tstzrange` (Lesson 6.4): `[from, to)`, with an open upper bound for the current price.

The key line in migration 020:

```sql
CONSTRAINT product_price_history_pkey PRIMARY KEY (product_id, valid WITHOUT OVERLAPS)
```

**`WITHOUT OVERLAPS`** (new in PostgreSQL 18) makes this a **temporal primary key**: for each `product_id`, the `valid` ranges may not overlap. A product can't have two prices at the same moment. Under the hood it's a GiST index and works like the exclusion constraint you built for flash sales in Lesson 6.4 (`EXCLUDE USING gist (product_id WITH =, active_during WITH &&)`), but it's a real primary key, and other tables can reference it (section 6).

The trigger `shop.track_price_history()` maintains it. After the changes in section 5.1:

```sql
SELECT price, lower(valid)::time(0) AS valid_from, upper(valid)::time(0) AS valid_to
FROM   shop.product_price_history WHERE product_id = 1 ORDER BY lower(valid);
```

```
 price | valid_from | valid_to
-------+------------+----------
 12.50 | 15:07:49   | 15:08:37
 14.00 | 15:08:37   | 15:08:38
 11.00 | 15:08:38   | 15:08:40
 12.75 | 15:08:40   |
```

- The stock change didn't create a row: the trigger is `AFTER INSERT OR UPDATE OF price`, and it also skips updates that leave the price unchanged.
- Sadia's two changes in one transaction became **one** period at 12.75. Inside a transaction `now()` doesn't move, so a second period would be `[15:08:40, 15:08:40)`, an **empty** range. The trigger updates the current row instead.

"What was the price at 15:08:39?" is one indexed lookup with `@>` ("contains"):

```sql
SELECT price FROM shop.product_price_history
WHERE  product_id = 1 AND valid @> timestamptz '2026-12-17 15:08:39+00';
```

```
 price
-------
 11.00
```

The constraint protects the history from bad writes:

```sql
INSERT INTO shop.product_price_history (product_id, seller_id, price, valid)
VALUES (1, 1, 9.99, tstzrange('2026-12-17 15:08:00+00', '2026-12-17 15:09:00+00'));
```

```
ERROR:  conflicting key value violates exclusion constraint "product_price_history_pkey"
DETAIL:  Key (product_id, valid)=(1, ["2026-12-17 15:08:00+00","2026-12-17 15:09:00+00")) conflicts with existing key (product_id, valid)=(1, ["2026-12-17 15:07:49.268814+00","2026-12-17 15:08:36.800981+00")).
```

```sql
INSERT INTO shop.product_price_history (product_id, seller_id, price, valid) VALUES (1, 1, 9.99, 'empty');
```

```
ERROR:  empty WITHOUT OVERLAPS value found in column "valid" in relation "product_price_history"
```

(That second error is why the trigger handles same-transaction changes specially.)

> 💡 `order_items.unit_price` already stores the price **each customer paid** (Lesson 3.4). The history table answers a different question: what the **catalog** price was at any moment, including times nobody bought anything. That's what the customer's "overcharged on 15 November" complaint needs, and what price-change analytics need (exercise Q4).

---

## 6. Temporal foreign keys

PostgreSQL 18 also adds **temporal foreign keys**: a reference that must hold **for the whole period**, not just at one point. A lab example: a promotion may only run while its product is listed in the store.

```sql
CREATE TABLE lab.product_listings (
    product_id bigint    NOT NULL,
    listed     tstzrange NOT NULL,
    PRIMARY KEY (product_id, listed WITHOUT OVERLAPS)
);

CREATE TABLE lab.promotions (
    id         bigint    GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    product_id bigint    NOT NULL,
    during     tstzrange NOT NULL,
    FOREIGN KEY (product_id, PERIOD during)
        REFERENCES lab.product_listings (product_id, PERIOD listed)
);

-- Listed Jan–May and Jun–Aug (back to back), then again from November
INSERT INTO lab.product_listings VALUES
    (1, '[2026-01-01, 2026-06-01)'),
    (1, '[2026-06-01, 2026-09-01)'),
    (1, '[2026-11-01, 2027-01-01)');
```

```sql
INSERT INTO lab.promotions (product_id, during) VALUES (1, '[2026-05-20, 2026-06-10)');
-- INSERT 0 1: covered by two adjacent listings together

INSERT INTO lab.promotions (product_id, during) VALUES (1, '[2026-08-25, 2026-11-05)');
```

```
ERROR:  insert or update on table "promotions" violates foreign key constraint "promotions_product_id_during_fkey"
DETAIL:  Key (product_id, during)=(1, ["2026-08-25 00:00:00+00","2026-11-05 00:00:00+00")) is not present in table "product_listings".
```

The second promotion runs through September and October, when the product wasn't listed. And the reference protects the other side too:

```sql
DELETE FROM lab.product_listings WHERE product_id = 1 AND listed = '[2026-06-01, 2026-09-01)';
```

```
ERROR:  update or delete on table "product_listings" violates foreign key constraint "promotions_product_id_during_fkey" on table "promotions"
DETAIL:  Key (product_id, listed)=(1, ["2026-06-01 00:00:00+00","2026-09-01 00:00:00+00")) is still referenced from table "promotions".
```

Before PostgreSQL 18, this rule needed a trigger with careful locking. Now it's one line of DDL. (Temporal FKs currently support `NO ACTION`/`RESTRICT` only, without `CASCADE`.)

---

## 7. The right to be forgotten

Mitu emails: "Please delete my account and all my personal data." Data-protection laws (the EU's GDPR and similar laws in many other countries) can require that. Soft delete doesn't do it, since the data is still there. A hard delete is blocked by her orders, which the accounting rules require you to keep.

The usual answer is **anonymization**: keep the row (and the order history pointing at it), but replace everything that identifies the person:

```sql
BEGIN;
SET LOCAL app.user_id = 'gdpr-erasure:ticket-4812';

UPDATE shop.customers
SET    email         = 'deleted-' || id || '@deleted.invalid',
       full_name     = 'Deleted customer',
       phone         = NULL,
       date_of_birth = NULL,
       is_active     = false
WHERE  id = 8;

-- Personal data also lives in audit history. Scrub it there too.
UPDATE shop.audit_log
SET    old_data = old_data - ARRAY['email', 'full_name', 'phone', 'date_of_birth'],
       new_data = new_data - ARRAY['email', 'full_name', 'phone', 'date_of_birth']
WHERE  table_name = 'customers' AND record_id = 8;

COMMIT;
```

```
UPDATE 1
UPDATE 0
```

```
 id |           email           |    full_name     | is_active
----+---------------------------+------------------+-----------
  8 | deleted-8@deleted.invalid | Deleted customer | f
```

Her order (`SELECT count(*) FROM shop.orders WHERE customer_id = 8;` → 1) stays for accounting, now pointing at an anonymous customer. The audit scrub touched **0 rows**, because ShopNest's audit triggers (Lesson 8.3) cover `products` and `orders`, not `customers`. If you add auditing to a table with personal data, the erasure job must scrub it, as above.

Places personal data hides, to check for every erasure:

- **Audit logs and history tables** (old values!)
- **Soft-deleted rows** that were never purged
- **JSONB blobs** (`attributes`, `items` in `archived_orders`, email payloads)
- **Backups and replicas** (Lesson 14): you can't edit old backups, so your retention policy must expire them, and your privacy policy should say so
- **Logs**: slow-query logs with literal values, application logs

---

## 8. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Adding `deleted_at` but keeping a plain `UNIQUE` | Deleted rows block new ones with the same SKU/email | Partial unique index `… WHERE deleted_at IS NULL` |
| Forgetting `deleted_at IS NULL` in one query | Deleted products in reports, search, sitemaps | Views for live data, RLS (Lesson 13.2), code review |
| `ON CONFLICT (cols)` against a partial unique index | `no unique or exclusion constraint matching the ON CONFLICT specification` | `ON CONFLICT (cols) WHERE deleted_at IS NULL` |
| Treating the audit log as a backup | Restored product without tags or history | Soft delete for "undo"; audit for forensics |
| `SELECT *` restore from `jsonb_populate_record` | Identity / generated-column errors | Explicit column list + `OVERRIDING SYSTEM VALUE` |
| Auditing full rows of wide tables forever | Audit log bigger than the data | Store changed columns only (Q1), partition and drop old months (12.1) |
| History with `timestamptz` "from" and "to" columns and no constraint | Overlapping or gapped periods, two prices at once | `tstzrange` + `PRIMARY KEY (…, valid WITHOUT OVERLAPS)` |
| Two changes in one transaction in a history trigger | `empty WITHOUT OVERLAPS value` error | Update the current period when `lower(valid) = now()` |
| Soft delete as "GDPR delete" | Personal data still in the table, the audit log and history | Anonymize, scrub history, purge on schedule |

---

## 9. Exercises

**Q1.** Rewrite `shop.log_audit()` so that `UPDATE` rows store **only the columns that changed** (in both `old_data` and `new_data`), never store `search_vec` or `updated_at`, and write nothing if only those changed. Keep `INSERT` and `DELETE` as full rows (minus `search_vec` and `updated_at`). Why keep `DELETE` rows complete?

**Q2.** The seller dashboard lists a seller's live products in one category, newest first. Write the query, and a partial index for it.

**Q3.** The seller wants the deleted Jute Rug (product 8) back, but product 23 now uses its SKU `DEC-RUG-JUT`. Write the restore so it succeeds, and describe the rule you chose.

**Q4.** Using `shop.product_price_history`, list every price change in the last 30 days larger than **15 %** (up or down), with the SKU, old price, new price and percentage.

**Q5.** A seller closes their shop. Their products must disappear from the store immediately, their orders must stay for 7 years (tax law), and their payout bank details must be deleted. Using what you've learned in 12.2 and 12.3, outline the changes.

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.**

```sql
CREATE OR REPLACE FUNCTION shop.log_audit()
RETURNS trigger
LANGUAGE plpgsql
AS $$
DECLARE
    v_actor text := coalesce(nullif(current_setting('app.user_id', true), ''), current_user);
    v_old   jsonb;
    v_new   jsonb;
    v_skip  text[] := ARRAY['search_vec', 'updated_at'];   -- derived columns: never worth storing
BEGIN
    IF TG_OP = 'INSERT' THEN
        INSERT INTO shop.audit_log (table_name, record_id, action, changed_by, new_data)
        VALUES (TG_TABLE_NAME, NEW.id, TG_OP, v_actor, to_jsonb(NEW) - v_skip);
    ELSIF TG_OP = 'UPDATE' THEN
        -- keep only the columns whose value changed
        SELECT jsonb_object_agg(n.key, o.value), jsonb_object_agg(n.key, n.value)
        INTO   v_old, v_new
        FROM   jsonb_each(to_jsonb(NEW) - v_skip) AS n
        JOIN   jsonb_each(to_jsonb(OLD) - v_skip) AS o USING (key)
        WHERE  n.value IS DISTINCT FROM o.value;

        IF v_new IS NULL THEN          -- nothing (that we track) changed
            RETURN NULL;
        END IF;
        INSERT INTO shop.audit_log (table_name, record_id, action, changed_by, old_data, new_data)
        VALUES (TG_TABLE_NAME, NEW.id, TG_OP, v_actor, v_old, v_new);
    ELSE
        INSERT INTO shop.audit_log (table_name, record_id, action, changed_by, old_data)
        VALUES (TG_TABLE_NAME, OLD.id, TG_OP, v_actor, to_jsonb(OLD) - v_skip);
    END IF;
    RETURN NULL;
END;
$$;
```

A stock change is now logged as:

```
   old_data     |    new_data     | bytes
----------------+-----------------+-------
 {"stock": 118} | {"stock": 117}  |    58
```

58 bytes instead of ~1,470. An update that only touches `updated_at` writes nothing. (`jsonb - text[]` removes several keys at once.) `DELETE` rows stay complete because they're your only copy of the deleted row: section 3's restore depends on them. The section 5.1 "what changed" query still works, and gets simpler, because every key in `new_data` is now a change.

**A2.**

```sql
SELECT id, sku, name, price, stock, created_at
FROM   shop.products
WHERE  seller_id   = current_setting('app.seller_id')::bigint
AND    category_id = $1
AND    deleted_at IS NULL
ORDER  BY created_at DESC
LIMIT  50;

CREATE INDEX products_seller_category_live_idx
    ON shop.products (seller_id, category_id, created_at DESC)
    WHERE deleted_at IS NULL;
```

Equality columns first, then the sort column (Lesson 9.2), and the partial `WHERE` matches the query's condition, so deleted products aren't even in the index. The query **must** contain `deleted_at IS NULL` for the planner to use a partial index.

**A3.** One reasonable rule: the restored product gets a **new SKU** chosen by the seller, because the live product 23 owns the old one now. In one statement, so the unique index is never violated:

```sql
UPDATE shop.products
SET    sku = 'DEC-RUG-JUT-RECT', deleted_at = NULL
WHERE  id = 8;
```

```
 id |       sku        |           name           | deleted_at
----+------------------+--------------------------+------------
  8 | DEC-RUG-JUT-RECT | Jute Rug                 |
 23 | DEC-RUG-JUT      | Jute Rug (round, 120 cm) |
```

The alternative is refusing the restore with a clear message ("SKU now in use by product 23"). Never silently swap SKUs between products: order history and external systems refer to them.

**A4.** Compare each period with the previous one using `lag()` (Lesson 5.3):

```sql
SELECT p.sku, h.prev_price, h.price,
       round(100 * (h.price - h.prev_price) / h.prev_price, 1) AS change_pct,
       lower(h.valid) AS changed_at
FROM  (SELECT product_id, price, valid,
              lag(price) OVER (PARTITION BY product_id ORDER BY lower(valid)) AS prev_price
       FROM   shop.product_price_history) h
JOIN   shop.products p ON p.id = h.product_id
WHERE  h.prev_price IS NOT NULL
AND    lower(h.valid) >= now() - interval '30 days'
AND    abs(h.price - h.prev_price) / h.prev_price > 0.15
ORDER  BY lower(h.valid);
```

```
     sku     | prev_price | price | change_pct |      changed_at
-------------+------------+-------+------------+----------------------
 KIT-MUG-350 |      14.00 | 11.00 |      -21.4 | 2026-12-17 15:08:38…
 KIT-MUG-350 |      11.00 | 12.75 |       15.9 | 2026-12-17 15:08:40…
```

**A5.**
- **Seller row:** `shop.sellers.status = 'suspended'` (the check constraint from migration 019 allows it) plus a `closed_at timestamptz` column. Never delete the seller: orders reference it.
- **Products:** soft-delete them all: `UPDATE shop.products SET deleted_at = now() WHERE seller_id = $1 AND deleted_at IS NULL;`. The storefront (`published_catalog`) hides them at once. Order items keep pointing at them.
- **Orders:** keep them, untouched. Retention after 7 years by the archiving procedure, and eventually by partition drops if orders are partitioned (12.1).
- **Bank details:** these are sensitive and not needed for history. Keep them in a separate table (`shop.seller_payout_accounts`) and **hard-delete** that row. If that table is audited, scrub its audit rows too (section 7), or better, don't audit columns like account numbers at all.
- With RLS (Lesson 13.2), suspended sellers can't log in and change anything.

</details>

---

## Summary

- **Hard deletes** are blocked by `RESTRICT` foreign keys (good) or **cascade** into tags and history (bad). The audit log keeps the deleted row as JSONB.
- **Restore from the audit log** with `jsonb_populate_record` + `OVERRIDING SYSTEM VALUE` + an explicit column list (no generated columns). It can't bring back unaudited child rows: the vase came back without its tags.
- **Soft delete** (`deleted_at`) keeps rows and references intact, but needs a **partial unique index** (`… WHERE deleted_at IS NULL`), `ON CONFLICT … WHERE deleted_at IS NULL`, filtered views, and discipline in every query (the report counted 7 instead of 6).
- The **audit log** answers "who changed what, when" with a `jsonb_each` diff query. Full-row audit rows cost 1,480 bytes for a 2-byte stock change. Store changes only, and drop old partitions.
- **History tables** with `PRIMARY KEY (product_id, valid WITHOUT OVERLAPS)` (PostgreSQL 18) guarantee one price at a time, reject overlaps and empty periods, and answer "price at time T" with `valid @> T`.
- **Temporal foreign keys** (`FOREIGN KEY (…, PERIOD during) REFERENCES … (…, PERIOD listed)`) require the reference to hold for the whole period.
- **Right to be forgotten:** anonymize instead of delete, scrub audit/history, and remember backups and logs.

**Next:** [Lesson 12.4: Zero-Downtime Migrations](4_zero_downtime_migrations.md). Add a column, an index, a constraint or a `NOT NULL` to a 100-million-row `orders` table while the shop keeps taking orders.
