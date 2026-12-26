# Lesson 3.4: One-to-Many & Many-to-Many

> **Level:** Intermediate · **Time:** about 75 minutes · **Needs:** Lesson 3.3 (migrations 001 to 004 applied, seed fixed to 9 customers)

## What you'll learn

1. The three relationship types: **one-to-one**, **one-to-many**, **many-to-many**
2. Where the foreign key goes, and why it's **always on the "many" side**
3. **Junction tables**, both pure (`product_tags`) and with their own data (`order_items`)
4. Anti-patterns: comma-separated IDs, `tag1, tag2, tag3` columns
5. Choosing PKs, indexes and `ON DELETE` rules for junction tables
6. **Derived data** (`orders.total_amount`) and checking it stays consistent
7. Common queries: "items in an order", "tags of a product", "products with **all** of these tags"
8. **Migration 005** + **seed 003**: ShopNest's order lines and tags

> 🔄 **Reset first:** `./seeds/reset.sh`

---

## 1. The ShopNest problem

The `orders` table from Lesson 3.2 records **who** ordered and **how much** they paid, but not **what** they bought. Meanwhile, marketing wants to label products ("gift", "handmade", "eco") and build pages like "Handmade gifts".

Someone suggests:

```sql
-- ❌ "Just add columns to orders"
ALTER TABLE orders ADD COLUMN product_ids text;   -- '1,4,9'
-- ❌ "And to products"
ALTER TABLE products ADD COLUMN tag1 text, ADD COLUMN tag2 text, ADD COLUMN tag3 text;
```

This lesson shows why those break, and how to model it properly.

---

## 2. The three relationship types

| Type | Meaning | ShopNest example | How it's modelled |
|------|---------|------------------|------------|
| **One-to-one** (1:1) | One A has at most one B | customer ↔ customer preferences | FK in B, **also UNIQUE** (often the PK) |
| **One-to-many** (1:N) | One A has many B. Each B belongs to one A | customer → orders, category → products | **FK on the "many" side** |
| **Many-to-many** (M:N) | One A has many B **and** one B has many A | orders ↔ products, products ↔ tags | A **junction table** with two FKs |

### How to decide

Ask the question **in both directions**:

| Question | Answer | | Question | Answer | → Type |
|----------|--------|-|----------|--------|--------|
| Can a customer have many orders? | Yes | | Can an order have many customers? | No | **1:N** |
| Can an order contain many products? | Yes | | Can a product be in many orders? | Yes | **M:N** |
| Can a product have many tags? | Yes | | Can a tag be on many products? | Yes | **M:N** |
| Can a customer have many preference rows? | No | | Can preferences belong to many customers? | No | **1:1** |

---

## 3. One-to-many: the FK goes on the "many" side

```
 customers (one)                       orders (many)
 ┌────┬─────────────┐                  ┌────┬─────────────┬────────┐
 │ id │ full_name   │                  │ id │ customer_id │ total  │
 │  1 │ Rahim Uddin │◄─────────────────│  1 │      1      │  25.00 │
 │    │             │◄─────────────────│  3 │      1      │  40.00 │
 │    │             │◄─────────────────│ 10 │      1      │  12.50 │
 └────┴─────────────┘                  └────┴─────────────┴────────┘
```

You already built two of these: `customers → orders` (3.2) and `categories → products` (2.2).

Why can't it go the other way round (`customers.order_id`)? Because one customer would need **many** order IDs in **one** cell. A column holds **one** value. The side with "one" of the other thing holds the FK.

---

## 4. Many-to-many: junction tables

Neither side can hold the FK, since both sides have "many". So you add a **third table** whose rows are the **connections**:

```
 products                 product_tags (junction)            tags
 ┌────┬─────────────┐     ┌────────────┬────────┐            ┌────┬──────────┐
 │ id │ name        │     │ product_id │ tag_id │            │ id │ name     │
 │  1 │ Ceramic Mug │◄────│     1      │   1    │───────────►│  1 │ gift     │
 │    │             │◄────│     1      │   2    │───────────►│  2 │ handmade │
 │ 10 │ Terracotta  │◄────│    10      │   1    │──┐         │  3 │ eco      │
 │    │ Vase        │◄────│    10      │   2    │──┼────────►│    │          │
 └────┴─────────────┘     └────────────┴────────┘  └─(gift)  └────┴──────────┘
```

Each row says "product X has tag Y". A many-to-many is really **two one-to-manys** meeting in the middle.

### 4.1 Pure junction vs junction with data

| | Pure junction | Junction with data |
|-|---------------|--------------------|
| ShopNest | `product_tags (product_id, tag_id)` | `order_items (order_id, product_id, quantity, unit_price)` |
| Holds | Only the two FKs | The two FKs **+ facts about the connection** |
| The connection's facts | — | "**how many** of this product in this order, at **what price**" |

`quantity` belongs to neither the order (an order has many products, each with its own quantity) nor the product (a product is ordered in different quantities in different orders). It belongs to the **connection**. That's how you recognise junction data.

---

## 5. Why the "quick" designs break

### 5.1 ❌ Comma-separated IDs or names in one column

```sql
products.tags = 'gift,handmade'
```

| Problem | Example |
|---------|---------|
| No foreign key, so values can be anything | `'gfit,handmade'` (a typo is accepted) |
| Searching is slow and **wrong** | `tags LIKE '%gift%'` also matches `'giftcard'` |
| No indexes | Every search reads every row |
| Hard to update | Removing "gift" from 1,000 products means string surgery |
| Can't count, join or aggregate cleanly | "How many products per tag?" becomes painful |

```sql
SELECT 'giftcard,eco' LIKE '%gift%';   -- true 😬 a false match
```

### 5.2 ❌ Numbered columns

```sql
products (…, tag1 text, tag2 text, tag3 text)
```

A 4th tag needs a schema change. "Find products tagged gift" means `WHERE tag1 = 'gift' OR tag2 = 'gift' OR tag3 = 'gift'`. Most products have empty `tag2`/`tag3` slots.

These two designs break **First Normal Form**: each cell should hold **one** value (Lesson 3.5).

> 💡 **What about PostgreSQL arrays (`tags text[]`)?** They fix some of these problems (indexable with GIN, no string surgery) and are fine for simple labels **without** their own data or integrity needs. Lesson 6.2 compares arrays with junction tables honestly. When tags need FK integrity, renaming or their own attributes, use the junction table.

---

## 6. Migration 005: order items and tags

Create `migrations/005_order_items_and_tags.sql`:

```sql
-- migrations/005_order_items_and_tags.sql
-- One-to-many: orders → order_items.  Many-to-many: orders ↔ products, products ↔ tags.
-- Run as shopnest_app:
--   psql -h localhost -U shopnest_app -d shopnest_dev -v ON_ERROR_STOP=1 -1 \
--        -f migrations/005_order_items_and_tags.sql

-- ---------------------------------------------------------------
-- order_items: junction between orders and products, WITH its own data
-- ---------------------------------------------------------------
CREATE TABLE shop.order_items (
    order_id    bigint        NOT NULL,
    product_id  bigint        NOT NULL,
    quantity    integer       NOT NULL,
    unit_price  numeric(12,2) NOT NULL,          -- price at the moment of purchase
    line_total  numeric(12,2) GENERATED ALWAYS AS (quantity * unit_price) STORED,

    CONSTRAINT order_items_pkey PRIMARY KEY (order_id, product_id),
    CONSTRAINT order_items_order_id_fkey
        FOREIGN KEY (order_id) REFERENCES shop.orders (id) ON DELETE CASCADE,
    CONSTRAINT order_items_product_id_fkey
        FOREIGN KEY (product_id) REFERENCES shop.products (id) ON DELETE RESTRICT,
    CONSTRAINT order_items_quantity_chk   CHECK (quantity BETWEEN 1 AND 100),
    CONSTRAINT order_items_unit_price_chk CHECK (unit_price >= 0)
);

-- order_id is the FIRST column of the PK, so it's already indexed; product_id isn't.
CREATE INDEX order_items_product_id_idx ON shop.order_items (product_id);

COMMENT ON TABLE  shop.order_items            IS 'Lines of an order: which product, how many, at what price.';
COMMENT ON COLUMN shop.order_items.unit_price IS 'Copied from products.price at checkout; never updated afterwards.';

-- ---------------------------------------------------------------
-- tags + product_tags: a pure many-to-many
-- ---------------------------------------------------------------
CREATE TABLE shop.tags (
    id    bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name  text   NOT NULL,
    CONSTRAINT tags_name_key        UNIQUE (name),
    CONSTRAINT tags_name_format_chk CHECK (name ~ '^[a-z0-9]+(-[a-z0-9]+)*$')
);

CREATE TABLE shop.product_tags (
    product_id  bigint NOT NULL,
    tag_id      bigint NOT NULL,
    CONSTRAINT product_tags_pkey PRIMARY KEY (product_id, tag_id),
    CONSTRAINT product_tags_product_id_fkey
        FOREIGN KEY (product_id) REFERENCES shop.products (id) ON DELETE CASCADE,
    CONSTRAINT product_tags_tag_id_fkey
        FOREIGN KEY (tag_id) REFERENCES shop.tags (id) ON DELETE CASCADE
);

CREATE INDEX product_tags_tag_id_idx ON shop.product_tags (tag_id);
```

```bash
psql -h localhost -U shopnest_app -d shopnest_dev -v ON_ERROR_STOP=1 -1 -f migrations/005_order_items_and_tags.sql
```

### 6.1 The design decisions

| Decision | Choice | Why |
|----------|--------|-----|
| `order_items` PK | **Composite `(order_id, product_id)`** | A product appears **once** per order. Buying 3 mugs means `quantity = 3`, not 3 rows. |
| `product_tags` PK | **Composite `(product_id, tag_id)`** | A tag can't be attached to the same product twice |
| Indexes | PK covers lookups by the **first** column. Add an index on the **second** (`product_id`, `tag_id`). | Both directions are queried: "items of an order" **and** "orders containing a product" |
| `order_items → orders` | **`CASCADE`** | Lines are *part of* the order |
| `order_items → products` | **`RESTRICT`** | A product that has sold must not vanish from history. Unpublish it instead. |
| `product_tags → products/tags` | **`CASCADE`** both ways | A tag link means nothing without either side |
| `unit_price` | **Copied at checkout** | Prices change, receipts don't (Lesson 1.1, Q2) |
| `line_total` | **Generated column** (Lesson 2.2) | Always `quantity × unit_price`, can't be faked |

> **When would you give `order_items` its own `id`?** When the same product can appear on **several lines** of one order (one gift-wrapped, one not), or when other tables must reference a single line (refunds or returns per line). Then: `id bigint identity PK`, with no unique `(order_id, product_id)`. Both designs are common. Choose based on the business rules.

---

## 7. Update the seeds

### 7.1 `seeds/001_seed_core.sql`: extend the `TRUNCATE`

```sql
TRUNCATE shop.order_items, shop.product_tags, shop.tags, shop.orders,
         shop.products, shop.customers, shop.categories RESTART IDENTITY;
```

(The old line now fails with `Table "order_items" references "orders"`, exactly as Lesson 3.2 predicted.)

### 7.2 Create `seeds/003_seed_items_tags.sql`

```sql
-- seeds/003_seed_items_tags.sql
-- Order lines (totals match seeds/002) + tags. Run after 001 and 002.
-- Orders are referenced by id: reset.sh restarts identities, so ids are 1..12 in seed-002 order.

-- ---------------------------------------------------------------
-- Order items
-- ---------------------------------------------------------------
INSERT INTO shop.order_items (order_id, product_id, quantity, unit_price)
SELECT v.order_id,
       (SELECT p.id FROM shop.products p WHERE p.sku = v.sku),
       v.quantity, v.unit_price
FROM (VALUES
  ( 1, 'KIT-MUG-350',   2,  12.50),
  ( 2, 'KIT-TRAY-BMB',  1,  25.00),
  ( 3, 'LGT-LMP-TBL',   1,  40.00),
  ( 4, 'KIT-MUG-350',   3,  12.00),   -- bought during a discount
  ( 5, 'DEC-CLK-WAL',   1,  35.99),
  ( 6, 'LGT-STR-LED',   4,  14.99),
  ( 7, 'TEX-CUS-CTN',   2,  11.00),
  ( 8, 'LGT-PND-RTN',   1, 129.00),
  ( 9, 'KIT-SPN-SET',   2,   9.99),
  ( 9, 'DEC-FRM-A4',    3,   9.99),
  (10, 'KIT-MUG-350',   1,  12.50),   -- cancelled order
  (11, 'LGT-LMP-TBL',   1,  40.00),
  (11, 'KIT-TRAY-BMB',  1,  25.00),
  (12, 'KIT-KETL-STL',  1,  45.00)
) AS v(order_id, sku, quantity, unit_price);

-- ---------------------------------------------------------------
-- Tags  ("clearance" has no products on purpose: Lesson 4.1)
-- ---------------------------------------------------------------
INSERT INTO shop.tags (name) VALUES
  ('gift'), ('handmade'), ('eco'), ('bestseller'), ('clearance');

INSERT INTO shop.product_tags (product_id, tag_id)
SELECT p.id, t.id
FROM (VALUES
  ('KIT-MUG-350',  'handmade'), ('KIT-MUG-350',  'gift'), ('KIT-MUG-350', 'bestseller'),
  ('KIT-TRAY-BMB', 'eco'),      ('KIT-TRAY-BMB', 'gift'),
  ('KIT-SPN-SET',  'eco'),      ('KIT-SPN-SET',  'handmade'),
  ('KIT-JAR-GLS',  'eco'),
  ('DEC-CLK-WAL',  'gift'),
  ('DEC-RUG-JUT',  'eco'),      ('DEC-RUG-JUT',  'handmade'),
  ('DEC-FRM-A4',   'gift'),
  ('DEC-VAS-TER',  'handmade'), ('DEC-VAS-TER',  'gift'),
  ('LGT-LMP-TBL',  'bestseller'),
  ('LGT-PND-RTN',  'handmade'), ('LGT-PND-RTN',  'eco'),
  ('LGT-STR-LED',  'gift'),     ('LGT-STR-LED',  'bestseller'),
  ('TEX-THR-WOL',  'handmade'), ('TEX-THR-WOL',  'gift')
) AS v(sku, tag)
JOIN shop.products p ON p.sku  = v.sku
JOIN shop.tags     t ON t.name = v.tag;
```

```bash
./seeds/reset.sh
```

```sql
SELECT (SELECT count(*) FROM customers)    AS customers,
       (SELECT count(*) FROM orders)       AS orders,
       (SELECT count(*) FROM order_items)  AS order_items,
       (SELECT count(*) FROM tags)         AS tags,
       (SELECT count(*) FROM product_tags) AS product_tags;
--  customers | orders | order_items | tags | product_tags
--          9 |     12 |          14 |    5 |           21
```

Orders 9 and 11 have **two** lines each. The others have one. The Ceramic Mug appears in three orders at **two different prices**.

---

## 8. Querying relationships

These queries use `JOIN` to follow the FKs. Lesson 4.1 explains joins in depth. For now, read `JOIN x ON x.id = y.x_id` as "follow the link".

### 8.1 One order with its items

```sql
SELECT o.id AS order_id, c.full_name, p.name AS product,
       oi.quantity, oi.unit_price, oi.line_total
FROM   orders o
JOIN   customers   c  ON c.id = o.customer_id      -- order → its customer   (N:1)
JOIN   order_items oi ON oi.order_id = o.id        -- order → its lines      (1:N)
JOIN   products    p  ON p.id = oi.product_id      -- line  → its product    (N:1)
WHERE  o.id = 9
ORDER  BY p.name;
```

```
 order_id |  full_name   |     product      | quantity | unit_price | line_total
----------+--------------+------------------+----------+------------+------------
        9 | Sadia Rahman | Photo Frame      |        3 |       9.99 |      29.97
        9 | Sadia Rahman | Wooden Spoon Set |        2 |       9.99 |      19.98
```

### 8.2 Price history: why `unit_price` is copied

```sql
SELECT p.name, p.price AS current_price, oi.order_id, oi.unit_price AS paid
FROM   order_items oi
JOIN   products p ON p.id = oi.product_id
WHERE  p.sku = 'KIT-MUG-350'
ORDER  BY oi.order_id;
```

```
    name     | current_price | order_id | paid
-------------+---------------+----------+-------
 Ceramic Mug |         12.50 |        1 | 12.50
 Ceramic Mug |         12.50 |        4 | 12.00     ← discount day: the receipt stays correct
 Ceramic Mug |         12.50 |       10 | 12.50
```

### 8.3 Tags of each product (M:N, read from the product side)

```sql
SELECT p.name, string_agg(t.name, ', ' ORDER BY t.name) AS tags
FROM   products p
JOIN   product_tags pt ON pt.product_id = p.id
JOIN   tags t          ON t.id = pt.tag_id
GROUP  BY p.id
ORDER  BY p.id;
```

```
         name         |            tags
----------------------+----------------------------
 Ceramic Mug          | bestseller, gift, handmade
 Bamboo Serving Tray  | eco, gift
 Wooden Spoon Set     | eco, handmade
 Glass Storage Jar    | eco
 Wall Clock           | gift
 Jute Rug             | eco, handmade
 Photo Frame          | gift
 Terracotta Vase      | gift, handmade
 Table Lamp           | bestseller
 Rattan Pendant Light | eco, handmade
 LED String Lights    | bestseller, gift
 Wool Throw Blanket   | gift, handmade
(12 rows)
```

Only 12 of 18 products appear, because products without tags have no rows to join to. (Showing them needs `LEFT JOIN`, Lesson 4.1.)

### 8.4 Products with a tag (M:N, read from the tag side)

The "Gift ideas" page:

```sql
SELECT p.name, p.price
FROM   products p
JOIN   product_tags pt ON pt.product_id = p.id
JOIN   tags t          ON t.id = pt.tag_id
WHERE  t.name = 'gift'
ORDER  BY p.price;
```

```
        name         | price
---------------------+-------
 Photo Frame         |  9.99
 Ceramic Mug         | 12.50
 LED String Lights   | 14.99
 Terracotta Vase     | 22.00
 Bamboo Serving Tray | 25.00
 Wall Clock          | 35.99
 Wool Throw Blanket  | 49.00
```

### 8.5 Products with **all** of several tags

"Handmade **and** gift": a product must have **both** rows in `product_tags`:

```sql
SELECT p.name
FROM   products p
JOIN   product_tags pt ON pt.product_id = p.id
JOIN   tags t          ON t.id = pt.tag_id
WHERE  t.name IN ('handmade', 'gift')         -- keep only rows for these two tags
GROUP  BY p.id
HAVING count(*) = 2                           -- …and only products that matched BOTH
ORDER  BY p.name;
```

```
        name
--------------------
 Ceramic Mug
 Terracotta Vase
 Wool Throw Blanket
```

This "match all" pattern is called **relational division**. `count(*) = 2` is safe here because the composite PK guarantees a product can't have the same tag twice.

Compare with **any** of the tags (OR):

```sql
SELECT DISTINCT p.name
FROM   products p
JOIN   product_tags pt ON pt.product_id = p.id
JOIN   tags t          ON t.id = pt.tag_id
WHERE  t.name IN ('eco', 'handmade')
ORDER  BY p.name;
-- 8 products   (without DISTINCT: 11 rows, because products with BOTH tags appear twice)
```

### 8.6 Units sold per product (excluding cancelled orders)

```sql
SELECT p.name, sum(oi.quantity) AS units, sum(oi.line_total) AS revenue
FROM   order_items oi
JOIN   orders   o ON o.id = oi.order_id
JOIN   products p ON p.id = oi.product_id
WHERE  o.status <> 'cancelled'
GROUP  BY p.id
ORDER  BY units DESC, p.name
LIMIT  4;
```

```
        name         | units | revenue
---------------------+-------+---------
 Ceramic Mug         |     5 |   61.00
 LED String Lights   |     4 |   59.96
 Photo Frame         |     3 |   29.97
 Bamboo Serving Tray |     2 |   50.00
```

---

## 9. Derived data: keeping `orders.total_amount` honest

`orders.total_amount` can be **calculated** from `order_items`. Storing it is a deliberate **denormalization**: faster order lists, and a fixed record of what was charged. But it can **drift** from the items.

### 9.1 The consistency check

```sql
SELECT o.id, o.total_amount, sum(oi.line_total) AS items_total
FROM   orders o
JOIN   order_items oi ON oi.order_id = o.id
GROUP  BY o.id
HAVING o.total_amount <> sum(oi.line_total);
-- (0 rows) ✅   the seed is consistent
```

Break it on purpose:

```sql
BEGIN;
UPDATE orders SET total_amount = 30 WHERE id = 1;
-- (run the check again)
--  id | total_amount | items_total
--   1 |        30.00 |       25.00      ← caught
ROLLBACK;
```

### 9.2 Changing an order: update items and total together

Adding a Photo Frame to order 11:

```sql
BEGIN;
INSERT INTO order_items (order_id, product_id, quantity, unit_price)
SELECT 11, id, 1, price FROM products WHERE sku = 'DEC-FRM-A4';      -- copy the CURRENT price

UPDATE orders
SET    total_amount = (SELECT sum(line_total) FROM order_items WHERE order_id = 11),
       updated_at   = now()
WHERE  id = 11
RETURNING total_amount;                                                -- 74.99
COMMIT;   -- (or ROLLBACK to keep the seed data clean)
```

**Both changes in one transaction**, so nobody ever sees the new item with the old total. Lesson 8.3 tries a **trigger** for this, and shows why ShopNest keeps it in the transaction. Lesson 3.5 discusses when denormalizing is worth it.

---

## 10. One-to-one

**Customer preferences:** each customer has at most one preferences row. The trick is a FK that is **also unique**, and the simplest way is to make the FK the PK:

```sql
BEGIN;
CREATE TABLE shop.customer_preferences (
    customer_id bigint  PRIMARY KEY                 -- PK = FK → at most one row per customer
                REFERENCES shop.customers (id) ON DELETE CASCADE,
    newsletter  boolean NOT NULL DEFAULT false,
    language    text    NOT NULL DEFAULT 'en'
);
INSERT INTO shop.customer_preferences (customer_id, newsletter) VALUES (1, true);
INSERT INTO shop.customer_preferences (customer_id) VALUES (1);
-- ERROR:  duplicate key value violates unique constraint "customer_preferences_pkey"
ROLLBACK;
```

Why not just add the columns to `customers`? Usually you **should**. Split a 1:1 only when:
- the extra data is **optional and wide** (most customers never set it),
- it's **accessed separately** or by a different service,
- it needs **different permissions** (e.g. sensitive KYC documents),
- or it's **written very often** while the main row isn't (Lesson 11.6 explains why that affects bloat).

---

## 11. Check the whole schema

```sql
\dt shop.*
-- categories, customers, order_items, orders, product_tags, products, tags
```

```
 categories ─1:N─► products ◄─M:N via product_tags─► tags
                      ▲
                      │ N:1
                 order_items          (junction with data)
                      │ N:1
                      ▼
 customers ─1:N─► orders
     ▲  │
     └──┘ referred_by_id  (self 1:N)
```

Run the "unindexed FK" query from Lesson 3.2: still **0 rows**. ✅

---

## 12. Common mistakes

| ❌ Mistake | ✅ Fix |
|-----------|-------|
| IDs or tags as a comma-separated string | A junction table |
| `tag1`, `tag2`, `tag3` columns | A junction table |
| FK on the "one" side | FK on the "many" side |
| A junction table with no PK, so duplicate links are possible | Composite PK (or surrogate id + UNIQUE pair) |
| Indexing only the PK of a junction table | Also index the **second** FK column |
| `order_items.unit_price` read from `products.price` at report time | Copy the price at checkout |
| `CASCADE` from products to order lines | `RESTRICT`. Unpublish products, don't delete them. |
| Updating items without updating the stored total | One transaction (later: a trigger) |
| `count(*)` for "matches any tag" | `DISTINCT`, or `count(DISTINCT p.id)` |
| Splitting every 1:1 into its own table | Keep columns together unless there's a reason |

---

## 13. Exercises

Reset first (`./seeds/reset.sh`).

**Q1.** Show the items of **order 11** with product name, quantity, unit price and line total.

**Q2.** Write the query that proves every order's `total_amount` equals the sum of its lines. Then explain why `HAVING` (not `WHERE`) is needed.

**Q3.** Which products sold the most **units**, excluding cancelled orders? How many units of the Ceramic Mug count, and why not 6?

**Q4.** Count how many products each tag has, most popular first. Which tag is **missing** from the result, and why?

**Q5.** Find products that are **eco AND handmade**.

**Q6.** Find products that are **eco OR handmade** with one row per product, and explain why the result has **11 rows** without `DISTINCT`.

**Q7.** Try to delete the Ceramic Mug. Which constraint stops you? Then delete the **Jute Rug** (inside a transaction): why does it succeed, and what happened to its tags?

**Q8.** In one transaction, add **2 × Glass Storage Jar** (at the current price) to **order 2**, update the order's total and `updated_at`, and show the consistency check still returns 0 rows. Roll back.

**Q9.** Using `NOT EXISTS`, list the products that have **no tags**. (You'll compare this with `LEFT JOIN` in Lesson 4.1.)

**Q10. (Design)** ShopNest wants **product reviews**: a customer can review many products, a product has many reviews, a customer can review a product **at most once**, and the rating is 1 to 5. Write the `CREATE TABLE` (inside `BEGIN … ROLLBACK`) with every constraint and index. What kind of relationship is customer ↔ product here?

**Q11. (Thinking)** A customer wants **two** Ceramic Mugs: one gift-wrapped (+$2), one not. Why can't `order_items` store that right now, and what are two ways to change the design?

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
SELECT p.name, oi.quantity, oi.unit_price, oi.line_total
FROM   order_items oi
JOIN   products p ON p.id = oi.product_id
WHERE  oi.order_id = 11
ORDER  BY p.name;
```
```
        name         | quantity | unit_price | line_total
---------------------+----------+------------+------------
 Bamboo Serving Tray |        1 |      25.00 |      25.00
 Table Lamp          |        1 |      40.00 |      40.00
```

**A2.**
```sql
SELECT o.id, o.total_amount, sum(oi.line_total) AS items_total
FROM   orders o
JOIN   order_items oi ON oi.order_id = o.id
GROUP  BY o.id
HAVING o.total_amount <> sum(oi.line_total);
-- 0 rows
```
The comparison needs `sum(oi.line_total)`, which only exists **after grouping**. `WHERE` runs before `GROUP BY` and can't use aggregates (Lesson 2.6).
(Bonus: an order with **no** items wouldn't appear at all with `JOIN`. That needs a `LEFT JOIN` check, Lesson 4.1.)

**A3.** The query from section 8.6, without the `LIMIT`. The Ceramic Mug shows **5** units: orders 1 (2) and 4 (3). Order 10 (1 mug) is **cancelled** and excluded by `WHERE o.status <> 'cancelled'`. Counting cancelled orders would overstate sales.

**A4.**
```sql
SELECT t.name, count(*) AS products
FROM   tags t
JOIN   product_tags pt ON pt.tag_id = t.id
GROUP  BY t.id
ORDER  BY products DESC, t.name;
```
```
    name    | products
------------+----------
 gift       |        7
 handmade   |        6
 eco        |        5
 bestseller |        3
```
**`clearance`** is missing. It has **no** rows in `product_tags`, so the `JOIN` has nothing to match and the tag disappears. To show it with 0, use `LEFT JOIN` + `count(pt.product_id)` (Lesson 4.1).

**A5.**
```sql
SELECT p.name
FROM   products p
JOIN   product_tags pt ON pt.product_id = p.id
JOIN   tags t          ON t.id = pt.tag_id
WHERE  t.name IN ('eco', 'handmade')
GROUP  BY p.id
HAVING count(*) = 2
ORDER  BY p.name;
```
```
 Jute Rug
 Rattan Pendant Light
 Wooden Spoon Set
```

**A6.**
```sql
SELECT DISTINCT p.name
FROM   products p
JOIN   product_tags pt ON pt.product_id = p.id
JOIN   tags t          ON t.id = pt.tag_id
WHERE  t.name IN ('eco', 'handmade')
ORDER  BY p.name;
-- Bamboo Serving Tray, Ceramic Mug, Glass Storage Jar, Jute Rug,
-- Rattan Pendant Light, Terracotta Vase, Wooden Spoon Set, Wool Throw Blanket   (8)
```
The join creates **one row per matching tag link**. The 3 products with **both** tags (A5) produce 2 rows each: 8 + 3 = **11**.

**A7.**
```sql
BEGIN;
DELETE FROM products WHERE sku = 'KIT-MUG-350';
-- ERROR: ... violates foreign key constraint "order_items_product_id_fkey" on table "order_items"
ROLLBACK;

BEGIN;
DELETE FROM products WHERE sku = 'DEC-RUG-JUT';      -- ✅ DELETE 1
SELECT count(*) FROM product_tags;                   -- 19 (was 21)
ROLLBACK;
```
The Jute Rug was never ordered, so no `order_items` row blocks it (`RESTRICT` only fails when children **exist**). Its two `product_tags` rows (eco, handmade) were **removed by `CASCADE`**.

**A8.**
```sql
BEGIN;
INSERT INTO order_items (order_id, product_id, quantity, unit_price)
SELECT 2, id, 2, price FROM products WHERE sku = 'KIT-JAR-GLS';

UPDATE orders
SET    total_amount = (SELECT sum(line_total) FROM order_items WHERE order_id = 2),
       updated_at   = now()
WHERE  id = 2
RETURNING total_amount;                    -- 40.00  (25.00 + 2 × 7.50)

-- consistency check from A2 → 0 rows ✅
ROLLBACK;
```

**A9.**
```sql
SELECT p.name
FROM   products p
WHERE  NOT EXISTS (SELECT 1 FROM product_tags pt WHERE pt.product_id = p.id)
ORDER  BY p.id;
```
```
 Steel Kettle
 Cast Iron Pan
 Round Mirror
 Desk Lamp
 Cotton Cushion Cover
 Linen Napkins
```

**A10.**
```sql
BEGIN;
CREATE TABLE shop.reviews (
    id           bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    customer_id  bigint      NOT NULL REFERENCES shop.customers (id) ON DELETE CASCADE,
    product_id   bigint      NOT NULL REFERENCES shop.products  (id) ON DELETE CASCADE,
    rating       smallint    NOT NULL CHECK (rating BETWEEN 1 AND 5),
    body         text,
    created_at   timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT reviews_customer_product_key UNIQUE (customer_id, product_id)
);
-- customer_id is covered by the UNIQUE index (first column); product_id needs its own:
CREATE INDEX reviews_product_id_idx ON shop.reviews (product_id);

INSERT INTO shop.reviews (customer_id, product_id, rating) VALUES (1, 1, 5);   -- ✅
INSERT INTO shop.reviews (customer_id, product_id, rating) VALUES (1, 1, 4);
-- ERROR: duplicate key value violates unique constraint "reviews_customer_product_key"
ROLLBACK;
```
customer ↔ product through reviews is **many-to-many**: `reviews` is a **junction table with data** (rating, body). Here it has a surrogate `id` (handy if reviews get replies or votes later) plus a `UNIQUE` pair, which is the second PK style from section 6.1.
(`ON DELETE CASCADE` for products is a choice. Some shops keep reviews and unpublish products instead.)

**A11.** The PK `(order_id, product_id)` allows the mug **only once** per order, and there's no column describing gift wrapping. Options:
1. **Surrogate line id:** `order_items.id bigint identity PK`, drop the composite PK, and add a `gift_wrap boolean` column. The same product can appear on several lines, each with its own options and price.
2. **Keep the composite PK, but add the option to the key:** `PRIMARY KEY (order_id, product_id, gift_wrap)`, with a `gift_wrap` column. That allows one plain line and one wrapped line. It's simpler, but every new option makes the key grow.
Most real shops choose **option 1**, because line options multiply (engraving, colour, gift message…).

</details>

---

## Summary

- **1:1**: an FK that's also unique (often PK = FK). Keep the columns in one table unless there's a reason to split.
- **1:N**: the **FK goes on the "many" side** (`orders.customer_id`).
- **M:N**: a **junction table** with two FKs. It can be **pure** (`product_tags`) or carry **data about the connection** (`order_items`: quantity, price).
- **Never** use comma-separated IDs or `tag1/tag2/tag3` columns.
- Junction tables: **composite PK** (or surrogate id + UNIQUE pair), **index the second FK**, and choose `ON DELETE` per side (`CASCADE` for parts, `RESTRICT` for history).
- **Copy prices at checkout.** A stored **`total_amount`** is derived data, so check it and update it in the **same transaction**.
- "All of these tags" = `WHERE … IN (…) GROUP BY … HAVING count(*) = n`.
- ShopNest now has **`order_items`** (14 lines), **`tags`** and **`product_tags`** (migration 005, seed 003).

**Next:** [Lesson 3.5: Normalization](5_normalization.md). You'll take a messy spreadsheet export apart into 1NF, 2NF and 3NF, see the update, insert and delete anomalies that normal forms prevent, and learn when **denormalizing** (like `total_amount`) is the right call.
