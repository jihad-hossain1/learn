# Lesson 3.5: Normalization

> **Level:** Intermediate · **Time:** about 75 minutes · **Needs:** Lesson 3.4 (migrations 001 to 005, seeds reset)

## What you'll learn

1. Why "one big table" goes wrong: **update, insert and delete anomalies**
2. **Functional dependencies**, the idea behind every normal form
3. **1NF**: one value per cell, no repeating groups
4. **2NF**: no column that depends on only *part* of a composite key
5. **3NF**: no column that depends on another non-key column
6. BCNF, 4NF and 5NF, briefly
7. **Cleaning a real messy import** step by step, including the business decisions it forces
8. **Denormalization**: when to break the rules on purpose, and how to do it safely
9. Auditing the ShopNest schema

> 🔄 **Reset first:** `./seeds/reset.sh`

---

## 1. The ShopNest problem

ShopNest's buyers have been ordering stock from suppliers using a **shared spreadsheet**. The CEO wants supplier data in the database: "how much did we spend per supplier?", "what's our margin per product?". A developer imports the sheet exactly as it is.

### Set up the lab

Create `labs/supplier_import.sql`:

```sql
-- labs/supplier_import.sql : the buyers' purchasing spreadsheet, imported as-is
-- Load in psql with:  \i labs/supplier_import.sql   (TEMP: reload in each new session)
DROP TABLE IF EXISTS raw_purchases;
CREATE TEMP TABLE raw_purchases (
    po_number      text,
    po_date        date,
    supplier       text,
    supplier_phone text,
    supplier_city  text,
    items          text,      -- "SKU:qty:unit_cost; SKU:qty:unit_cost; ..."
    buyer          text
);

INSERT INTO raw_purchases VALUES
  ('PO-1001', '2026-11-20', 'Dhaka Ceramics Ltd', '+8801700000101', 'Dhaka',
   'KIT-MUG-350:50:6.00; DEC-VAS-TER:20:9.50', 'Shirin'),
  ('PO-1002', '2026-11-22', 'Bamboo Works', '+8801700000202', 'Chattogram',
   'KIT-TRAY-BMB:30:11.00; KIT-SPN-SET:100:3.20', 'Kamal'),
  ('PO-1003', '2026-11-25', 'Dhaka Ceramics Ltd', '+8801700000199', 'Dhaka',
   'KIT-MUG-350:40:6.20', 'Shirin'),
  ('PO-1004', '2026-11-28', 'Bright Lights Co', '+8801700000303', 'Dhaka',
   'LGT-LMP-TBL:15:18.00; LGT-STR-LED:50:5.50; LGT-LMP-DSK:10:14.00', 'Kamal'),
  ('PO-1005', '2026-12-01', 'Dhaka Ceramics', '+8801700000101', 'Dhaka',
   'DEC-VAS-TER:10:9.50', 'Shirin');
```

```
shopnest_dev=> \i labs/supplier_import.sql
shopnest_dev=> SELECT * FROM raw_purchases;
```

```
 po_number |  po_date   |      supplier      | supplier_phone | supplier_city |                    items                     | buyer
-----------+------------+--------------------+----------------+---------------+----------------------------------------------+--------
 PO-1001   | 2026-11-20 | Dhaka Ceramics Ltd | +8801700000101 | Dhaka         | KIT-MUG-350:50:6.00; DEC-VAS-TER:20:9.50     | Shirin
 PO-1002   | 2026-11-22 | Bamboo Works       | +8801700000202 | Chattogram    | KIT-TRAY-BMB:30:11.00; KIT-SPN-SET:100:3.20  | Kamal
 PO-1003   | 2026-11-25 | Dhaka Ceramics Ltd | +8801700000199 | Dhaka         | KIT-MUG-350:40:6.20                          | Shirin
 PO-1004   | 2026-11-28 | Bright Lights Co   | +8801700000303 | Dhaka         | LGT-LMP-TBL:15:18.00; LGT-STR-LED:50:5.50; … | Kamal
 PO-1005   | 2026-12-01 | Dhaka Ceramics     | +8801700000101 | Dhaka         | DEC-VAS-TER:10:9.50                          | Shirin
```

Look closely and you can already spot trouble:
- `items` packs **several products into one cell**.
- "Dhaka Ceramics Ltd" has **two different phone numbers** (PO-1001 vs PO-1003).
- "Dhaka Ceramics" (PO-1005) is probably **the same company** spelled differently.
- Supplier details are **repeated on every order**.

**Normalization** is the systematic way to fix these problems, and to design tables where they can't happen.

---

## 2. Anomalies: the three ways redundant data hurts you

When the same fact is stored in several places, three kinds of bug become possible:

| Anomaly | What happens | In the spreadsheet |
|---------|--------------|-----------------|
| **Update** | You change a fact in one place but not another, and now the data contradicts itself | Dhaka Ceramics' phone was updated on one order only, so it now has two "true" phone numbers |
| **Insert** | You can't record one fact without another, unrelated one | A new supplier can't be added until you place a purchase order with them |
| **Delete** | Deleting one fact also destroys another | Delete PO-1004 and **Bright Lights Co disappears completely**, phone and all |

The goal of normalization: **store each fact exactly once**.

---

## 3. Functional dependencies (the key idea)

**A → B** ("A determines B") means: *if you know A, there is exactly one possible B*.

In the purchasing data:

```
po_number            → po_date, supplier, buyer       (one PO has one date, supplier, buyer)
supplier             → supplier_phone, supplier_city   (one supplier has one phone, city)
(po_number, sku)     → qty, unit_cost                  (one line of one PO)
```

Each normal form is a rule about which dependencies are allowed in a table. In plain words:

> **Every non-key column must depend on the key, the whole key, and nothing but the key.**

- "**the key**" → 1NF (there is a key, and every cell holds one value)
- "**the whole key**" → 2NF
- "**nothing but the key**" → 3NF

---

## 4. First Normal Form (1NF): one value per cell

**Rule:** each cell holds **one** value, there are no repeating groups (`item1`, `item2`, …), and the table has a key.

`items = 'KIT-MUG-350:50:6.00; DEC-VAS-TER:20:9.50'` breaks this. Split it into **one row per line item**:

```sql
CREATE TEMP TABLE purchase_lines AS
SELECT r.po_number, r.po_date, r.supplier, r.supplier_phone, r.supplier_city, r.buyer,
       split_part(line, ':', 1)                AS sku,
       split_part(line, ':', 2)::int           AS qty,
       split_part(line, ':', 3)::numeric(12,2) AS unit_cost
FROM   raw_purchases r
CROSS  JOIN LATERAL unnest(string_to_array(r.items, '; ')) AS line;

ALTER TABLE purchase_lines ADD PRIMARY KEY (po_number, sku);

SELECT po_number, supplier, supplier_phone, sku, qty, unit_cost
FROM   purchase_lines ORDER BY po_number, sku;
```

```
 po_number |      supplier      | supplier_phone |     sku      | qty | unit_cost
-----------+--------------------+----------------+--------------+-----+-----------
 PO-1001   | Dhaka Ceramics Ltd | +8801700000101 | DEC-VAS-TER  |  20 |      9.50
 PO-1001   | Dhaka Ceramics Ltd | +8801700000101 | KIT-MUG-350  |  50 |      6.00
 PO-1002   | Bamboo Works       | +8801700000202 | KIT-SPN-SET  | 100 |      3.20
 PO-1002   | Bamboo Works       | +8801700000202 | KIT-TRAY-BMB |  30 |     11.00
 PO-1003   | Dhaka Ceramics Ltd | +8801700000199 | KIT-MUG-350  |  40 |      6.20
 PO-1004   | Bright Lights Co   | +8801700000303 | LGT-LMP-DSK  |  10 |     14.00
 PO-1004   | Bright Lights Co   | +8801700000303 | LGT-LMP-TBL  |  15 |     18.00
 PO-1004   | Bright Lights Co   | +8801700000303 | LGT-STR-LED  |  50 |      5.50
 PO-1005   | Dhaka Ceramics     | +8801700000101 | DEC-VAS-TER  |  10 |      9.50
(9 rows)
```

How the query works:
- `string_to_array(items, '; ')` splits the cell into an array of `'SKU:qty:cost'` strings.
- `unnest(…)` turns the array into rows. `CROSS JOIN LATERAL` runs that once per raw row. (Lesson 4 covers `LATERAL`.)
- `split_part(line, ':', n)` takes the n-th piece, and casts give real types.

✅ **Now in 1NF.** Every cell has one value, and `(po_number, sku)` is the key. You can now sum quantities, join SKUs to `products`, and so on.

### But the anomalies are worse now

```sql
SELECT supplier, array_agg(DISTINCT supplier_phone) AS phones, count(*) AS stored_times
FROM   purchase_lines GROUP BY supplier ORDER BY supplier;
```

```
      supplier      |             phones              | stored_times
--------------------+---------------------------------+--------------
 Bamboo Works       | {+8801700000202}                |            2
 Bright Lights Co   | {+8801700000303}                |            3
 Dhaka Ceramics     | {+8801700000101}                |            1
 Dhaka Ceramics Ltd | {+8801700000101,+8801700000199} |            3
```

The supplier's details are now repeated **per line**, not just per order. Watch an update anomaly happen:

```sql
BEGIN;
UPDATE purchase_lines SET supplier_phone = '+8801700000999'
WHERE  po_number = 'PO-1001' AND sku = 'KIT-MUG-350';      -- updated ONE row…

SELECT po_number, sku, supplier_phone FROM purchase_lines WHERE po_number = 'PO-1001';
--  PO-1001 | DEC-VAS-TER | +8801700000101    ← the same order now has two phones
--  PO-1001 | KIT-MUG-350 | +8801700000999
ROLLBACK;
```

…and a delete anomaly:

```sql
BEGIN;
DELETE FROM purchase_lines WHERE po_number = 'PO-1004';
SELECT count(*) FROM purchase_lines WHERE supplier = 'Bright Lights Co';   -- 0: supplier gone
ROLLBACK;
```

1NF is necessary, but nowhere near enough.

---

## 5. Second Normal Form (2NF): depend on the **whole** key

**Rule:** 1NF, **and** no non-key column depends on only **part** of a composite key.

The key of `purchase_lines` is `(po_number, sku)`. Check each column:

| Column | Depends on | Problem? |
|--------|-----------|----------|
| `qty`, `unit_cost` | `(po_number, sku)`, the whole key | ✅ |
| `po_date`, `supplier`, `supplier_phone`, `supplier_city`, `buyer` | `po_number` **only** | ❌ a **partial dependency** |

**Fix:** move everything that depends on `po_number` alone into its own table:

```
purchase_orders (po_number PK, po_date, supplier, supplier_phone, supplier_city, buyer)
purchase_order_lines (po_number FK, sku, qty, unit_cost,  PK (po_number, sku))
```

Now each order's date and buyer are stored **once per order**, not once per line.

> 2NF only matters for tables with a **composite** key. A table with a single-column PK is automatically in 2NF.

---

## 6. Third Normal Form (3NF): **nothing but** the key

**Rule:** 2NF, **and** no non-key column depends on **another non-key column** (no *transitive* dependency).

In `purchase_orders`:

```
po_number → supplier → supplier_phone, supplier_city
```

`supplier_phone` depends on the **supplier**, not on the purchase order. That's a transitive dependency, and it's exactly why Dhaka Ceramics ended up with two phone numbers.

**Fix:** suppliers get their own table, and orders keep only a FK:

```
suppliers (id PK, name UNIQUE, phone, city)
purchase_orders (po_number PK, po_date, supplier_id FK, buyer)
purchase_order_lines (po_number FK, sku, qty, unit_cost)
```

Other common transitive dependencies to watch for:
- `employees (id, dept_id, dept_name)` → `dept_name` depends on `dept_id`
- `addresses (…, postcode, city)` → in many countries the city follows from the postcode
- `orders (…, customer_id, customer_email)` → the email belongs in `customers`

---

## 7. Building the normalized tables, and the decisions you'll face

Normalizing **real** data forces questions that SQL can't answer for you.

### Decision 1: Are "Dhaka Ceramics" and "Dhaka Ceramics Ltd" the same company?

The buyers confirm **yes**. Write the answer down as data, in a mapping table:

```sql
CREATE TEMP TABLE supplier_name_map (raw_name text PRIMARY KEY, clean_name text NOT NULL);
INSERT INTO supplier_name_map VALUES
  ('Dhaka Ceramics Ltd', 'Dhaka Ceramics Ltd'),
  ('Dhaka Ceramics',     'Dhaka Ceramics Ltd'),
  ('Bamboo Works',       'Bamboo Works'),
  ('Bright Lights Co',   'Bright Lights Co');
```

### Decision 2: Which phone number is right?

The business rule: **trust the most recent purchase order**. `DISTINCT ON` (Lesson 2.5) picks it:

```sql
CREATE TEMP TABLE suppliers (
    id    bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name  text NOT NULL UNIQUE,
    phone text,
    city  text
);

INSERT INTO suppliers (name, phone, city)
SELECT DISTINCT ON (m.clean_name) m.clean_name, r.supplier_phone, r.supplier_city
FROM   raw_purchases r
JOIN   supplier_name_map m ON m.raw_name = r.supplier
ORDER  BY m.clean_name, r.po_date DESC;          -- newest PO first within each supplier

SELECT * FROM suppliers ORDER BY id;
```

```
 id |        name        |     phone      |    city
----+--------------------+----------------+------------
  1 | Bamboo Works       | +8801700000202 | Chattogram
  2 | Bright Lights Co   | +8801700000303 | Dhaka
  3 | Dhaka Ceramics Ltd | +8801700000101 | Dhaka        ← from PO-1005, the newest
```

### Purchase orders and lines

```sql
CREATE TEMP TABLE purchase_orders (
    po_number   text   PRIMARY KEY,
    po_date     date   NOT NULL,
    supplier_id bigint NOT NULL REFERENCES suppliers (id),
    buyer       text   NOT NULL
);

INSERT INTO purchase_orders
SELECT r.po_number, r.po_date, s.id, r.buyer
FROM   raw_purchases r
JOIN   supplier_name_map m ON m.raw_name = r.supplier
JOIN   suppliers s         ON s.name = m.clean_name;

CREATE TEMP TABLE purchase_order_lines (
    po_number text          NOT NULL REFERENCES purchase_orders (po_number) ON DELETE CASCADE,
    sku       text          NOT NULL,
    qty       int           NOT NULL CHECK (qty > 0),
    unit_cost numeric(12,2) NOT NULL CHECK (unit_cost >= 0),
    PRIMARY KEY (po_number, sku)
);

INSERT INTO purchase_order_lines
SELECT po_number, sku, qty, unit_cost FROM purchase_lines;    -- 9 rows
```

### Nothing is lost: joins rebuild the original

```sql
SELECT po.po_number, po.po_date, s.name AS supplier, s.phone, l.sku, l.qty, l.unit_cost
FROM   purchase_orders po
JOIN   suppliers s             ON s.id = po.supplier_id
JOIN   purchase_order_lines l  ON l.po_number = po.po_number
ORDER  BY po.po_number, l.sku;
-- 9 rows, the same information as before, but now CONSISTENT:
-- every Dhaka Ceramics row shows the same name and phone
```

This property is called a **lossless decomposition**: splitting the tables lost no information, and joins put it back together.

### The anomalies are gone

```sql
-- Update: change the phone ONCE, and every order sees it
UPDATE suppliers SET phone = '+8801700000111' WHERE name = 'Dhaka Ceramics Ltd';

-- Insert: add a supplier before any purchase order
INSERT INTO suppliers (name, phone, city) VALUES ('Jute Masters', '+8801700000404', 'Khulna');

-- Delete: removing PO-1004 keeps the supplier
DELETE FROM purchase_orders WHERE po_number = 'PO-1004';
SELECT name, phone FROM suppliers WHERE name = 'Bright Lights Co';   -- still there ✅
```

(Reload the lab with `\i labs/supplier_import.sql` and rebuild if you want PO-1004 back for the exercises. The exercise solutions assume all 5 POs.)

---

## 8. Beyond 3NF, briefly

| Form | Rule | In practice |
|------|------|-------------|
| **BCNF** (Boyce-Codd) | Every determinant is a candidate key | A stricter 3NF. Differences only show up with several overlapping candidate keys. Rare. |
| **4NF** | No independent multi-valued facts in one table | Don't store `(product, tag, colour)` when tags and colours are unrelated. Use two junction tables. |
| **5NF** | No join dependencies | Academic for most applications |

> ✅ **Practical target: 3NF.** Most production schemas aim for 3NF and denormalize a few places on purpose.

---

## 9. Denormalization: breaking the rules on purpose

Normalization optimizes for **correct writes**. Sometimes **reads** matter more, and you store a derived or duplicated value deliberately.

### 9.1 ShopNest already does this

| Column | Normalized alternative | Why ShopNest stores it |
|--------|------------------------|---------------------|
| `orders.total_amount` | `sum(order_items.line_total)` | Fast order lists, and a fixed record of what was charged |
| `order_items.line_total` | `quantity × unit_price` | A **generated** column, so it can never drift |

And one that **looks** like duplication but isn't:

| Column | Why it's not redundant |
|--------|------------------------|
| `order_items.unit_price` vs `products.price` | They are **different facts**: "the price paid on Dec 2" vs "the price today". If they were the same fact, changing a product's price would rewrite old receipts. |

> 🔑 **Test for real redundancy:** "If one copy changes, **must** the other change too?" If yes, it's redundant. If no, it's a separate fact (history, a snapshot).

### 9.2 When denormalizing is worth it

| ✅ Good reasons | ❌ Bad reasons |
|----------------|---------------|
| A measured slow query that's run constantly (dashboards, feeds) | "Joins are slow" (unmeasured: indexed joins are fast) |
| Historical snapshots (prices, addresses at the time of the order) | Avoiding writing a join |
| Aggregates over millions of rows (daily sales totals) | Copying `category_name` into `products` "to be fast" |
| Data exported to analytics or search systems | |

### 9.3 Doing it safely

1. **Measure first** (`EXPLAIN ANALYZE`, Lesson 10).
2. Prefer tools that **keep the copy in sync automatically**: generated columns (2.2), **materialized views** (7.3), triggers (8.3).
3. Otherwise, update both in **one transaction** (Lesson 3.4, section 9.2).
4. Keep a **consistency check query** and run it regularly (like 3.4's totals check).
5. **Document** it with `COMMENT ON COLUMN … IS 'Denormalized: sum of order_items.line_total'`.

---

## 10. Auditing ShopNest

| Table | Key | Every column depends on the key, the whole key, nothing but the key? |
|-------|-----|--------------------------------------------------------------------------|
| `categories` | `id` | ✅ name, slug describe the category |
| `customers` | `id` | ✅ (`referred_by_id` is a FK to another customer, not a copy of their data) |
| `products` | `id` | ✅ `category_id` is a FK. The category **name** lives in `categories`. |
| `orders` | `id` | ✅ + **one deliberate denormalization**: `total_amount` |
| `order_items` | `(order_id, product_id)` | ✅ quantity and unit_price need **both** parts of the key → 2NF ✅. `line_total` is generated. |
| `tags`, `product_tags` | `id`, `(product_id, tag_id)` | ✅ |

ShopNest is in **3NF**, with one documented, checked denormalization. 🎉 Let's document it:

```sql
COMMENT ON COLUMN orders.total_amount IS
    'Denormalized: must equal sum(order_items.line_total). Kept in sync in the same transaction (trigger in Lesson 8.3).';
```

(Run that as `shopnest_app`. It's a harmless comment, but if you want it in every environment, add it as `migrations/006_comments.sql`.)

---

## 11. A quick normalization checklist

When designing or reviewing a table, ask:

1. **Does any cell hold a list?** (commas, `;`, JSON used as a list) → 1NF: split it into rows or a junction table.
2. **Numbered columns** (`phone1`, `phone2`)? → 1NF: a child table.
3. **Composite key?** Does any column depend on only part of it? → 2NF: move it out.
4. **Does any column describe something *other* than this row's entity?** (`supplier_phone` on an order) → 3NF: give that thing its own table.
5. **Is a value calculable from other data?** → Don't store it, or denormalize **deliberately** with a sync mechanism and a check.

---

## 12. Common mistakes

| ❌ Mistake | ✅ Fix |
|-----------|-------|
| Importing spreadsheets "as-is" and building on them | Normalize as part of the import |
| Lists in a cell (`'a,b,c'`) | A child or junction table |
| Copying a related entity's attributes (`customer_email` on orders) | FK + join |
| Deduplicating by guesswork | Record the decisions (mapping tables) and confirm with the business |
| Normalizing away **history** (reading the current price for old orders) | Snapshots are separate facts. Keep them. |
| Denormalizing without measuring | Measure, then use materialized views, generated columns or triggers |
| Denormalized values with no sync or check | One transaction or a trigger, plus a consistency check query |
| Chasing 5NF in a web app | Aim for 3NF |

---

## 13. Exercises

Use `\i labs/supplier_import.sql` and rebuild the tables from section 7 (without the inserts and deletes from "The anomalies are gone") where needed.

**Q1.** Which normal form does each design break (1NF, 2NF or 3NF), and how would you fix it?
  a) `students (student_id PK, name, courses)` with `courses = 'Math, Physics'`
  b) `enrollments (student_id, course_id, student_name, grade)`, PK `(student_id, course_id)`
  c) `employees (id PK, name, dept_id, dept_name, dept_phone)`
  d) `couriers_shipments (shipment_id PK, courier_id, courier_name, delivered_at)`
  e) `customers (id PK, email, phone1, phone2, phone3)`

**Q2.** Using `raw_purchases`, find suppliers (by their raw name) that appear with **more than one phone number**.

**Q3.** List every functional dependency you can find in `purchase_lines` (the 1NF table). Mark which ones break 2NF and which break 3NF.

**Q4.** ShopNest's delivery team keeps this table:
```
deliveries (order_id PK, courier_name, courier_phone, courier_company, company_hotline, delivered_at)
```
Each courier works for one company, and each company has one hotline. Decompose it into 3NF and write the `CREATE TABLE` statements (TEMP is fine).

**Q5.** Using the normalized tables (all 5 POs), show **total spend per supplier**, including suppliers with **no** purchase orders (show 0). Add `Jute Masters` first to test that.

**Q6.** Join `purchase_order_lines` to ShopNest's real `products` table on `sku`, and show each product's **latest cost**, its selling price, the **margin** and the **margin %** (1 decimal place).

**Q7.** Would you denormalize in each case? Answer yes or no with a reason, and name the tool if yes.
  a) The customer profile page shows "number of orders"
  b) Each order should keep the shipping address **as it was** at checkout
  c) Copy `categories.name` into `products` "so the product list doesn't need a join"
  d) The CEO dashboard shows revenue per day over 50 million order items, refreshed hourly

**Q8. (Thinking)** A teammate says "`order_items.unit_price` breaks 3NF, because the price already lives in `products.price`." Respond in 2 or 3 sentences.

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
- a) **1NF**: a list in one cell. → `enrollments (student_id, course_id)` junction table + `courses` table.
- b) **2NF**: `student_name` depends only on `student_id` (part of the key). → Move it to `students`. `grade` stays (it needs both parts).
- c) **3NF**: `dept_name` and `dept_phone` depend on `dept_id`, not on the employee. → `departments (id, name, phone)`, and keep `dept_id` as a FK.
- d) **3NF**: `courier_name` depends on `courier_id`. → `couriers (id, name)`.
- e) **1NF**: a repeating group. → `customer_phones (customer_id, phone, label)`.

**A2.**
```sql
SELECT supplier, count(*) AS pos
FROM   raw_purchases
GROUP  BY supplier
HAVING count(DISTINCT supplier_phone) > 1;
```
```
      supplier      | pos
--------------------+-----
 Dhaka Ceramics Ltd |   2
```
("Dhaka Ceramics", spelled differently, isn't grouped with it. That's why the name mapping had to come first.)

**A3.**
```
(po_number, sku) → qty, unit_cost                         ✅ whole key
po_number        → po_date, supplier, buyer               ❌ partial (breaks 2NF)
po_number        → supplier_phone, supplier_city          ❌ partial (2NF)…
supplier         → supplier_phone, supplier_city          ❌ …and transitive (breaks 3NF)
```
(`sku → product name or price` would be another dependency if those columns were in the table. They belong in `products`.)

**A4.**
```sql
CREATE TEMP TABLE courier_companies (
    id      bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name    text NOT NULL UNIQUE,
    hotline text
);
CREATE TEMP TABLE couriers (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name       text   NOT NULL,
    phone      text,
    company_id bigint NOT NULL REFERENCES courier_companies (id)
);
CREATE TEMP TABLE deliveries (
    order_id     bigint      PRIMARY KEY,           -- (FK to shop.orders in the real schema)
    courier_id   bigint      NOT NULL REFERENCES couriers (id),
    delivered_at timestamptz
);
```
The dependency chains `order_id → courier → company → hotline` are each broken into their own table.

**A5.**
```sql
INSERT INTO suppliers (name, phone, city) VALUES ('Jute Masters', '+8801700000404', 'Khulna');

SELECT s.name,
       count(DISTINCT po.po_number)              AS pos,
       coalesce(sum(l.qty * l.unit_cost), 0)     AS spend
FROM   suppliers s
LEFT   JOIN purchase_orders po      ON po.supplier_id = s.id
LEFT   JOIN purchase_order_lines l  ON l.po_number = po.po_number
GROUP  BY s.id
ORDER  BY spend DESC;
```
```
        name        | pos | spend
--------------------+-----+--------
 Dhaka Ceramics Ltd |   3 | 833.00
 Bright Lights Co   |   1 | 685.00
 Bamboo Works       |   1 | 650.00
 Jute Masters       |   0 |      0
```
(`LEFT JOIN` keeps suppliers without orders, and `coalesce` turns their NULL sum into 0, as Lesson 2.6 showed. Lesson 4.1 covers `LEFT JOIN` fully.)

**A6.**
```sql
SELECT DISTINCT ON (l.sku)
       l.sku, p.name, p.price,
       l.unit_cost                                              AS latest_cost,
       p.price - l.unit_cost                                    AS margin,
       round((p.price - l.unit_cost) / p.price * 100, 1)        AS margin_pct
FROM   purchase_order_lines l
JOIN   purchase_orders po ON po.po_number = l.po_number
JOIN   products p         ON p.sku = l.sku
ORDER  BY l.sku, po.po_date DESC;
```
```
     sku      |        name         | price | latest_cost | margin | margin_pct
--------------+---------------------+-------+-------------+--------+------------
 DEC-VAS-TER  | Terracotta Vase     | 22.00 |        9.50 |  12.50 |       56.8
 KIT-MUG-350  | Ceramic Mug         | 12.50 |        6.20 |   6.30 |       50.4
 KIT-SPN-SET  | Wooden Spoon Set    |  9.99 |        3.20 |   6.79 |       68.0
 KIT-TRAY-BMB | Bamboo Serving Tray | 25.00 |       11.00 |  14.00 |       56.0
 LGT-LMP-DSK  | Desk Lamp           | 32.50 |       14.00 |  18.50 |       56.9
 LGT-LMP-TBL  | Table Lamp          | 40.00 |       18.00 |  22.00 |       55.0
 LGT-STR-LED  | LED String Lights   | 14.99 |        5.50 |   9.49 |       63.3
```
This is the payoff of 1NF: once SKUs are in their own column, they can be **joined** to the product catalog. With the raw `items` text, this query was impossible.
(In a real schema, `purchase_order_lines.sku` would become a `product_id` FK.)

**A7.**
- a) **No**, at first: `count(*) … WHERE customer_id = $1` with the FK index is very fast. Only if measured as a problem would you add a cached `order_count` kept in sync by a trigger.
- b) **Yes, but it isn't really denormalization**: the address *at checkout* is a **historical fact**, different from the customer's current address. Copy it into the order (columns or a JSONB snapshot, Lesson 6.1).
- c) **No**: the join on an indexed PK is cheap, and copying the name creates an update anomaly when a category is renamed.
- d) **Yes**: a **materialized view** of daily totals (Lesson 7.3), refreshed hourly. Re-aggregating 50 M rows on every dashboard load is wasteful.

**A8.** It doesn't, because they're **different facts**. `products.price` is what the product costs *now*, and `order_items.unit_price` is what this customer *actually paid* at checkout. A real redundancy would require both to change together, but here changing the current price must **not** change past orders. It depends on the full key `(order_id, product_id)`, so it's correctly placed.

</details>

---

## Summary

- Redundant data causes **update, insert and delete anomalies**. Normalization stores **each fact once**.
- **Functional dependency** A → B: knowing A fixes B. Non-key columns depend on **the key, the whole key, and nothing but the key**.
- **1NF**: one value per cell, no repeating groups. **2NF**: no partial dependencies on a composite key. **3NF**: no transitive dependencies through non-key columns.
- Cleaning real data needs **business decisions** (which name, which phone). Record them as data (mapping tables) and apply them with SQL.
- A good decomposition is **lossless**: joins rebuild the original.
- **Denormalize deliberately**: measure, use generated columns, materialized views or triggers, update in one transaction, keep a check query, and document it.
- **Snapshots aren't redundancy** (`unit_price` ≠ `price`).
- ShopNest's schema is in **3NF**, with one documented denormalization (`orders.total_amount`).

---

## 🎓 Section 3 complete!

You can now design keys (surrogate, natural, composite, UUID), link tables with the right foreign key behaviour, enforce business rules with constraints, model 1:1, 1:N and M:N relationships, and judge a schema against the normal forms.

**ShopNest so far:** 7 tables, 5 migrations, 3 seed files, all FKs indexed, and every business rule enforced by the database.

**Next section:** [4_joins_and_combining/1_inner_left_right_full_join.md](../4_joins_and_combining/1_inner_left_right_full_join.md). You've been using `JOIN` informally. Now you'll master it: INNER vs LEFT vs RIGHT vs FULL, "customers who have never ordered", the Garden category and the clearance tag that keep disappearing, and the classic mistakes that multiply rows.
