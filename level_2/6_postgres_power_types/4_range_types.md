# Lesson 6.4: Range Types

> **Level:** Intermediate · **Time:** about 75 minutes · **Needs:** Lessons 3.3 (constraints), 5.5 (time zones), 6.2 (`@>` / `&&` on arrays)

## What you'll learn

1. Why "start column + end column" causes **overlap bugs**, and why the app can't prevent overlaps by checking first
2. **Range types:** `tstzrange`, `daterange`, `numrange`, `int4range`, … and their **bounds** (`[` inclusive, `)` exclusive)
3. **Empty** and **unbounded** ranges, and why `upper()` can be NULL
4. **Range operators:** `@>` (contains), `&&` (overlaps), `-|-` (adjacent), `*` (intersection), and more
5. Everyday queries: "**active now**", "upcoming", "overlaps this week", the current sale price
6. **Exclusion constraints:** the database itself makes overlapping sales impossible, **even under concurrency**
7. **Multiranges** (PG 14+): `range_agg`, gaps, coverage
8. GiST indexes for range queries, and one surprising index trap

> 🔄 This lesson adds **migration 009** and **seed 006** (section 0). All outputs use `SET TIME ZONE 'Asia/Dhaka';` so times read naturally. The database default is UTC (Lesson 5.5), so in a default session you'd see the **same instants** printed as `+00`.

---

## 0. Setup: migration 009 and seed 006

Create `migrations/009_flash_sales.sql`:

```sql
-- migrations/009_flash_sales.sql
-- btree_gist lets a GiST index (and so an exclusion constraint) use "=" on bigint.
CREATE EXTENSION IF NOT EXISTS btree_gist;

CREATE TABLE shop.flash_sales (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    product_id    bigint        NOT NULL REFERENCES shop.products (id) ON DELETE CASCADE,
    name          text          NOT NULL,
    discount_pct  numeric(5,2)  NOT NULL
                  CONSTRAINT flash_sales_discount_chk CHECK (discount_pct > 0 AND discount_pct < 100),
    active_during tstzrange     NOT NULL
                  CONSTRAINT flash_sales_period_chk
                  CHECK (NOT isempty(active_during) AND NOT lower_inf(active_during)),
    created_at    timestamptz   NOT NULL DEFAULT now(),

    -- The same product can never have two sales at the same moment.
    CONSTRAINT flash_sales_no_overlap
        EXCLUDE USING gist (product_id WITH =, active_during WITH &&)
);
```

```bash
psql -h localhost -U shopnest_app -d shopnest_dev \
     -v ON_ERROR_STOP=1 -1 -f migrations/009_flash_sales.sql
```

> 🔐 `btree_gist` is a **trusted** extension (PG 13+), so a non-superuser with `CREATE` privilege on the database, like `shopnest_app`, can install it. Check with `SELECT name, trusted FROM pg_available_extension_versions WHERE name = 'btree_gist';`.

Then create `seeds/006_seed_flash_sales.sql`:

```sql
-- seeds/006_seed_flash_sales.sql
INSERT INTO shop.flash_sales (product_id, name, discount_pct, active_during)
SELECT (SELECT id FROM shop.products WHERE sku = v.sku), v.name, v.pct, v.period::tstzrange
FROM  (VALUES
  ('KIT-MUG-350', 'Victory Day',       16, '[2026-12-16 00:00+06, 2026-12-17 00:00+06)'),
  ('DEC-CLK-WAL', 'Victory Day',       16, '[2026-12-16 00:00+06, 2026-12-17 00:00+06)'),
  ('TEX-THR-WOL', 'Winter Warmers',    20, '[2026-12-15 10:00+06, 2026-12-22 00:00+06)'),
  ('TEX-CUS-CTN', 'Winter Warmers',    20, '[2026-12-15 10:00+06, 2026-12-22 00:00+06)'),
  ('LGT-LMP-TBL', 'Weekend Lamp Deal', 15, '[2026-12-18 18:00+06, 2026-12-21 00:00+06)'),
  ('KIT-MUG-350', 'Christmas Cosy',    10, '[2026-12-24 00:00+06, 2026-12-26 00:00+06)'),
  ('LGT-PND-RTN', 'New Year Glow',     25, '[2026-12-31 18:00+06, 2027-01-02 00:00+06)'),
  ('KIT-JAR-GLS', 'Clearance',         30, '[2026-12-10 00:00+06,)')
) AS v(sku, name, pct, period);
```

> ⚠️ My first version used `JOIN shop.products p ON p.sku = v.sku`, and the sale IDs came out in a **different order** from the list. It's the same problem as Lesson 2.3's product seed: a join gives no guaranteed row order. The scalar subquery keeps the `VALUES` order, so IDs 1–8 match the list.

Add `shop.flash_sales` to the `TRUNCATE` line in `seeds/001_seed_core.sql` (it references `products`, and PostgreSQL refuses to truncate a table that other tables reference unless they're truncated too). Then reset:

```bash
./seeds/reset.sh
```

```sql
SET TIME ZONE 'Asia/Dhaka';
SELECT f.id, p.sku, f.name, f.discount_pct, f.active_during
FROM   flash_sales f JOIN products p ON p.id = f.product_id
ORDER  BY f.id;
```

```
 id |     sku     |       name        | discount_pct |                    active_during
----+-------------+-------------------+--------------+-----------------------------------------------------
  1 | KIT-MUG-350 | Victory Day       |        16.00 | ["2026-12-16 00:00:00+06","2026-12-17 00:00:00+06")
  2 | DEC-CLK-WAL | Victory Day       |        16.00 | ["2026-12-16 00:00:00+06","2026-12-17 00:00:00+06")
  3 | TEX-THR-WOL | Winter Warmers    |        20.00 | ["2026-12-15 10:00:00+06","2026-12-22 00:00:00+06")
  4 | TEX-CUS-CTN | Winter Warmers    |        20.00 | ["2026-12-15 10:00:00+06","2026-12-22 00:00:00+06")
  5 | LGT-LMP-TBL | Weekend Lamp Deal |        15.00 | ["2026-12-18 18:00:00+06","2026-12-21 00:00:00+06")
  6 | KIT-MUG-350 | Christmas Cosy    |        10.00 | ["2026-12-24 00:00:00+06","2026-12-26 00:00:00+06")
  7 | LGT-PND-RTN | New Year Glow     |        25.00 | ["2026-12-31 18:00:00+06","2027-01-02 00:00:00+06")
  8 | KIT-JAR-GLS | Clearance         |        30.00 | ["2026-12-10 00:00:00+06",)
```

Notice sale 8: `[…,)` with **nothing after the comma** means "no end, until we stop it".

---

## 1. The ShopNest problem

Marketing wants **flash sales**: a product gets a discount for a fixed time window. Two rules:

1. The product page must show the **current** price: "is a sale active **right now**?"
2. **One product can't have two sales at the same time.** Otherwise, which discount wins? Customers would see one price and get charged another.

The obvious design is two columns:

```sql
CREATE TABLE flash_sales (..., starts_at timestamptz, ends_at timestamptz);   -- NULL ends_at = no end
```

It looks simple, but in practice it fails in three ways.

**Failure 1: the overlap check everyone writes first is wrong.** A developer checks whether a new sale (`s`, `e`) clashes with an existing one:

```sql
-- "does the new start or the new end fall inside an existing sale?"
WHERE new_s BETWEEN starts_at AND ends_at OR new_e BETWEEN starts_at AND ends_at
```

I tested it on a lab table holding the Winter Warmers sale (Dec 15 10:00 → Dec 22 00:00):

| New sale | Real answer | This check says |
|---|---|---|
| Dec 10 → Dec 31 (**encloses** the existing one) | overlaps ❌ | **no overlap** (0 rows) |
| Dec 22 → Dec 25 (starts exactly when the old one ends) | fine ✅ | **overlap** (`BETWEEN` includes both ends) |

The new sale's start and end both fall *outside* the old one, so the check misses it, even though it covers the old one completely.

**Failure 2: the correct formula forgets NULLs.** Two periods overlap when `a.start < b.end AND b.start < a.end`. That's right, but for an open-ended sale (`ends_at` NULL), `b.start < NULL` is unknown, so a clash with "New Year Glow, no end" returned **0 rows** in my test. You need `coalesce(ends_at, 'infinity')` in every query, and someone eventually forgets.

**Failure 3: checking first doesn't work under concurrency.** Even with a perfect check, two admins saving at the same moment both see "no conflict", and both insert. Section 6 shows this on a real server.

**Range types fix all three.** A sale period becomes **one value** with well-defined bounds, `&&` is the overlap test, and an **exclusion constraint** enforces "no overlaps" inside the database.

---

## 2. Range types and bounds

| Type | Range of | Example use |
|---|---|---|
| `int4range`, `int8range` | integers | quantity tiers (1–9, 10–49 units) |
| `numrange` | numeric | price bands, weight brackets |
| `daterange` | dates | price valid from/to, hotel bookings |
| `tsrange` | timestamp (no zone) | avoid, for the same reasons as Lesson 5.5 |
| **`tstzrange`** | timestamptz | **sales, bookings, shifts, anything with a time window** |

A range has a lower and an upper bound, each **inclusive** `[ ]` or **exclusive** `( )`:

```sql
SELECT int4range(1, 5)                          AS a,   -- default bounds: '[)'
       int4range(1, 5, '[]')                    AS b,
       '[1,5]'::int4range                       AS c,
       numrange(1.5, 2.5, '[]')                 AS d,
       daterange('2026-12-01', '2026-12-07', '[]') AS e;
```

```
   a   |   b   |   c   |     d     |            e
-------+-------+-------+-----------+-------------------------
 [1,5) | [1,6) | [1,6) | [1.5,2.5] | [2026-12-01,2026-12-08)
```

- The **default is `[)`**: the start is included and the end is excluded. That's the right choice for time: a sale `[Dec 16 00:00, Dec 17 00:00)` covers exactly one day, and the next sale can start at `Dec 17 00:00` with no gap and no overlap.
- **Discrete types** (integers, dates) are **normalized** to `[)`, so `[1,5]` is stored as `[1,6)`. Continuous types (`numrange`, `tstzrange`) keep the bounds you wrote.

### ⚠️ Trap: `daterange` "until Dec 7" prints as Dec 8

```sql
SELECT upper(daterange('2026-12-01', '2026-12-07', '[]'))     AS upper_date,
       upper(daterange('2026-12-01', '2026-12-07', '[]')) - 1 AS last_day;
```

```
 upper_date |  last_day
------------+------------
 2026-12-08 | 2026-12-07
```

`upper()` returns the **exclusive** bound. If a page shows "valid until `upper(valid_during)`", customers will see a day too many. Show `upper(...) - 1` for a `daterange`. For `tstzrange`, show "ends at" (not "last moment").

### Reading a range

```sql
SELECT lower(r), upper(r), lower_inc(r), upper_inc(r)
FROM  (SELECT '[2026-12-16 00:00+06, 2026-12-17 00:00+06)'::tstzrange AS r) x;
```

```
         lower          |         upper          | lower_inc | upper_inc
------------------------+------------------------+-----------+-----------
 2026-12-16 00:00:00+06 | 2026-12-17 00:00:00+06 | t         | f
```

### Empty ranges

```sql
SELECT '[5,5)'::int4range AS e1, int4range(5, 5) AS e2, isempty('[5,5)'::int4range) AS e3,
       '[5,5]'::int4range AS e4;
```

```
  e1   |  e2   | e3 |  e4
-------+-------+----+-------
 empty | empty | t  | [5,6)
```

`[5,5)` contains nothing, so it's `empty`. A **backwards** range is an error, not empty:

```sql
SELECT int4range(5, 1);
-- ERROR:  range lower bound must be less than or equal to range upper bound
```

An empty range **overlaps nothing**, so it would slip past the no-overlap rule. That's why migration 009 has `CHECK (NOT isempty(active_during) …)`.

### Unbounded ranges, and the NULL-means-infinity trap

```sql
SELECT '[2026-12-10 00:00+06,)'::tstzrange           AS r,
       upper('[2026-12-10 00:00+06,)'::tstzrange)     AS u,
       upper_inf('[2026-12-10 00:00+06,)'::tstzrange) AS ui;
```

```
              r              | u | ui
-----------------------------+---+----
 ["2026-12-10 00:00:00+06",) | ∅ | t
```

**`upper()` of an unbounded range is NULL.** Use `upper_inf()` / `lower_inf()` to test for "no end" / "no start".

In the constructor, **NULL means unbounded**:

```sql
SELECT tstzrange('2026-12-10 00:00+06', NULL);
-- ["2026-12-10 00:00:00+06",)
```

If the admin UI sends an empty end date as NULL, you've just created a sale that **never ends**. Sometimes that's intended (Clearance), sometimes it's a bug. A missing **start** is never intended for ShopNest, which is why the migration also has `NOT lower_inf(active_during)`.

### ⚠️ Trap: range literals without offsets use the session time zone

```sql
SET TIME ZONE 'UTC';
SELECT '[2026-12-16, 2026-12-17)'::tstzrange;
-- ["2026-12-16 00:00:00+00","2026-12-17 00:00:00+00")     ← midnight in London, 6 a.m. in Dhaka
SET TIME ZONE 'Asia/Dhaka';
SELECT '[2026-12-16, 2026-12-17)'::tstzrange;
-- ["2026-12-16 00:00:00+06","2026-12-17 00:00:00+06")
```

It's the same text, but a **different sale**, depending on who runs it. This is Lesson 5.5's rule again: **always write the offset** (`+06`), or build the range from timestamps you created with `AT TIME ZONE 'Asia/Dhaka'`.

---

## 3. Range operators

| Operator | Meaning | Example (true) |
|---|---|---|
| `@>` | contains a value or a range | `int4range(1,5) @> 4`, `int4range(1,5) @> int4range(2,3)` |
| `<@` | is contained by | `3 <@ int4range(1,5)` |
| `&&` | overlaps (any shared point) | `int4range(1,6) && int4range(5,8)` |
| `-\|-` | adjacent (touch, no gap, no overlap) | `int4range(1,5) -\|- int4range(5,8)` |
| `<<` / `>>` | strictly left of / right of | `int4range(1,5) << int4range(5,8)` |
| `*` | intersection | `int4range(1,10) * int4range(5,20)` = `[5,10)` |
| `+` | union (must touch or overlap) | `int4range(1,5) + int4range(5,8)` = `[1,8)` |
| `-` | difference (must leave one piece) | `int4range(1,10) - int4range(5,20)` = `[1,5)` |

```sql
SELECT int4range(1,5) @> 4 AS a, int4range(1,5) @> 5 AS b;          -- t, f   (5 is excluded)
SELECT int4range(1,5) && int4range(5,8) AS ovl,                       -- f   [1,5) and [5,8) don't share a point
       int4range(1,5) -|- int4range(5,8) AS adj;                      -- t   they touch
```

`+` and `-` must produce **one** range. When they can't, you get an error:

```sql
SELECT int4range(1,5) + int4range(7,9);
-- ERROR:  result of range union would not be contiguous
SELECT int4range(1,10) - int4range(3,5);
-- ERROR:  result of range difference would not be contiguous
SELECT range_merge(int4range(1,5), int4range(7,9));    -- [1,9)   (fills the gap, if that's what you want)
```

Section 7's **multiranges** handle results with gaps properly.

---

## 4. Everyday queries

As in Lesson 5.5, a `params` CTE fixes "now" so the results are repeatable. In the app, use `now()`.

### Active right now

```sql
WITH params AS (SELECT timestamptz '2026-12-18 20:00+06' AS now)
SELECT p.sku, f.name, f.discount_pct, upper(f.active_during) AS ends_at
FROM   flash_sales f JOIN products p ON p.id = f.product_id, params
WHERE  f.active_during @> params.now
ORDER  BY p.sku;
```

```
     sku     |       name        | discount_pct |        ends_at
-------------+-------------------+--------------+------------------------
 KIT-JAR-GLS | Clearance         |        30.00 | ∅
 LGT-LMP-TBL | Weekend Lamp Deal |        15.00 | 2026-12-21 00:00:00+06
 TEX-CUS-CTN | Winter Warmers    |        20.00 | 2026-12-22 00:00:00+06
 TEX-THR-WOL | Winter Warmers    |        20.00 | 2026-12-22 00:00:00+06
```

Compare it with the "two-column habit" applied to ranges:

```sql
WHERE lower(f.active_during) <= params.now AND upper(f.active_during) > params.now
```

```
     sku
-------------
 LGT-LMP-TBL
 TEX-CUS-CTN
 TEX-THR-WOL
```

**The open-ended Clearance sale disappeared**, because `upper()` is NULL for it and `NULL > now` is unknown. `@>` handles bounds, infinity and inclusive/exclusive ends correctly. **Use the operators, not `lower()`/`upper()` comparisons.**

### The current price of every product

```sql
WITH params AS (SELECT timestamptz '2026-12-18 20:00+06' AS now)
SELECT p.sku, p.price, s.discount_pct,
       round(p.price * (1 - coalesce(s.discount_pct, 0) / 100), 2) AS price_now
FROM   products p CROSS JOIN params
LEFT   JOIN LATERAL (
         SELECT f.discount_pct
         FROM   flash_sales f
         WHERE  f.product_id = p.id AND f.active_during @> params.now
       ) s ON true
WHERE  p.category_id IN (1, 3)
ORDER  BY p.id;
```

```
     sku      | price  | discount_pct | price_now
--------------+--------+--------------+-----------
 KIT-MUG-350  |  12.50 |            ∅ |     12.50
 KIT-TRAY-BMB |  25.00 |            ∅ |     25.00
 KIT-KETL-STL |  45.00 |            ∅ |     45.00
 KIT-SPN-SET  |   9.99 |            ∅ |      9.99
 KIT-JAR-GLS  |   7.50 |        30.00 |      5.25
 KIT-PAN-CI   |  59.00 |            ∅ |     59.00
 LGT-LMP-TBL  |  40.00 |        15.00 |     34.00
 LGT-PND-RTN  | 129.00 |            ∅ |    129.00
 LGT-LMP-DSK  |  32.50 |            ∅ |     32.50
 LGT-STR-LED  |  14.99 |            ∅ |     14.99
```

The LATERAL subquery can return **at most one** row per product **only because** the exclusion constraint guarantees no overlaps. Without it, a product with two active sales would appear **twice** in this list: the fan-out bug from Lesson 4.1.

### Sales that touch a period, and how much of it

"Which sales run during Christmas week (Dec 20–27), and for which part of it?"

```sql
SELECT p.sku, f.name,
       f.active_during * tstzrange('2026-12-20 00:00+06', '2026-12-27 00:00+06') AS within_week
FROM   flash_sales f JOIN products p ON p.id = f.product_id
WHERE  f.active_during && tstzrange('2026-12-20 00:00+06', '2026-12-27 00:00+06')
ORDER  BY lower(f.active_during), p.sku;
```

```
     sku     |       name        |                     within_week
-------------+-------------------+-----------------------------------------------------
 KIT-JAR-GLS | Clearance         | ["2026-12-20 00:00:00+06","2026-12-27 00:00:00+06")
 TEX-CUS-CTN | Winter Warmers    | ["2026-12-20 00:00:00+06","2026-12-22 00:00:00+06")
 TEX-THR-WOL | Winter Warmers    | ["2026-12-20 00:00:00+06","2026-12-22 00:00:00+06")
 LGT-LMP-TBL | Weekend Lamp Deal | ["2026-12-20 00:00:00+06","2026-12-21 00:00:00+06")
 KIT-MUG-350 | Christmas Cosy    | ["2026-12-24 00:00:00+06","2026-12-26 00:00:00+06")
```

`&&` finds them, including the open-ended Clearance and the Winter Warmers sale that **started before** the week. The intersection `*` clips each one to the week.

### Upcoming sales, and durations

```sql
WITH params AS (SELECT timestamptz '2026-12-18 20:00+06' AS now)
SELECT p.sku, f.name, lower(f.active_during) AS starts_at,
       lower(f.active_during) - params.now  AS starts_in
FROM   flash_sales f JOIN products p ON p.id = f.product_id, params
WHERE  lower(f.active_during) > params.now
ORDER  BY starts_at;
```

```
     sku     |      name      |       starts_at        |    starts_in
-------------+----------------+------------------------+------------------
 KIT-MUG-350 | Christmas Cosy | 2026-12-24 00:00:00+06 | 5 days 04:00:00
 LGT-PND-RTN | New Year Glow  | 2026-12-31 18:00:00+06 | 12 days 22:00:00
```

(`lower()` is safe here because migration 009 forbids unbounded starts.)

```sql
SELECT id, name, upper(active_during) - lower(active_during) AS duration
FROM   flash_sales ORDER BY id;
```

```
 id |       name        |    duration
----+-------------------+-----------------
  1 | Victory Day       | 1 day
  2 | Victory Day       | 1 day
  3 | Winter Warmers    | 6 days 14:00:00
  4 | Winter Warmers    | 6 days 14:00:00
  5 | Weekend Lamp Deal | 2 days 06:00:00
  6 | Christmas Cosy    | 2 days
  7 | New Year Glow     | 1 day 06:00:00
  8 | Clearance         | ∅
```

The unbounded sale's duration is NULL (infinity minus a time). Reports must decide how to show it.

---

## 5. Exclusion constraints: "no overlaps", enforced by the database

A **`UNIQUE`** constraint says: no two rows may have **equal** values. An **exclusion constraint** generalizes that: no two rows may have values where **all of these operators return true**:

```sql
EXCLUDE USING gist (product_id WITH =, active_during WITH &&)
-- "no two rows where product_id = product_id AND active_during && active_during"
```

Try to give the wool throw (already in Winter Warmers until Dec 22) a year-end sale from Dec 20:

```sql
INSERT INTO flash_sales (product_id, name, discount_pct, active_during)
VALUES (17, 'Year-End Throw', 25, '[2026-12-20 00:00+06, 2026-12-31 00:00+06)');
```

```
ERROR:  conflicting key value violates exclusion constraint "flash_sales_no_overlap"
DETAIL:  Key (product_id, active_during)=(17, ["2026-12-20 00:00:00+06","2026-12-31 00:00:00+06")) conflicts with existing key (product_id, active_during)=(17, ["2026-12-15 10:00:00+06","2026-12-22 00:00:00+06")).
```

The error even tells you **which** sale it clashes with. Starting exactly when Winter Warmers ends is fine, because `[…, Dec 22)` and `[Dec 22, …)` are adjacent, not overlapping:

```sql
INSERT INTO flash_sales (product_id, name, discount_pct, active_during)
VALUES (17, 'Year-End Throw', 25, '[2026-12-22 00:00+06, 2026-12-31 00:00+06)')
RETURNING id, active_during;
--  10 | ["2026-12-22 00:00:00+06","2026-12-31 00:00:00+06")
```

(ID 10, not 9: the failed insert above already used up 9. Identity sequences never roll back, as Lesson 3.1 showed.)

**Bounds matter.** With an inclusive end `]`, a sale that ends at the exact moment the next one starts **does** share that instant:

```sql
INSERT INTO flash_sales (product_id, name, discount_pct, active_during)
VALUES (1, 'Boxing Day', 12, '[2026-12-25 23:00+06, 2026-12-27 00:00+06]');
-- ERROR:  conflicting key value violates exclusion constraint "flash_sales_no_overlap"
-- (here because it starts during Christmas Cosy, but '[a,b]' next to '[b,c)' would also clash)
```

Stick to `[)` everywhere, and your sales can be laid end to end safely.

Migration 009's CHECK blocks the sneaky cases:

```sql
INSERT INTO flash_sales (product_id, name, discount_pct, active_during)
VALUES (7, 'Empty', 12, tstzrange('2026-12-25 10:00+06', '2026-12-25 10:00+06'));
-- ERROR:  new row for relation "flash_sales" violates check constraint "flash_sales_period_chk"
-- (an empty range would overlap nothing and pass the exclusion constraint)

INSERT INTO flash_sales (product_id, name, discount_pct, active_during)
VALUES (7, 'Forever', 12, tstzrange(NULL, '2026-12-25 10:00+06'));
-- ERROR:  new row for relation "flash_sales" violates check constraint "flash_sales_period_chk"
-- (no start date)
```

### Why `btree_gist`?

Exclusion constraints need an index that understands **every** operator in the list. Range `&&` lives in GiST, but plain `bigint =` normally lives only in B-tree. Without the extension:

```sql
CREATE TABLE nogist (product_id bigint, r tstzrange,
                     EXCLUDE USING gist (product_id WITH =, r WITH &&));
```

```
ERROR:  data type bigint has no default operator class for access method "gist"
HINT:  You must specify an operator class for the index or define a default operator class for the data type.
```

`btree_gist` adds GiST support for `=` on ordinary types. That's its whole job here.

### Changing an existing sale

"End the Clearance sale on New Year's Day, and start Clearance 2 at 40%":

```sql
UPDATE flash_sales
SET    active_during = tstzrange(lower(active_during), '2027-01-01 00:00+06')
WHERE  product_id = 5 AND upper_inf(active_during)
RETURNING active_during;
-- ["2026-12-10 00:00:00+06","2027-01-01 00:00:00+06")

INSERT INTO flash_sales (product_id, name, discount_pct, active_during)
VALUES (5, 'Clearance 2', 40, '[2027-01-01 00:00+06, 2027-01-10 00:00+06)');   -- OK: adjacent
```

In the opposite order, the `INSERT` would fail, because the open-ended sale covers 2027. **Close the old period first, then open the new one**, in one transaction.

### Exclusion constraints and `ON CONFLICT`

```sql
INSERT INTO flash_sales (...) VALUES (5, 'Clearance 2', 40, '[2027-01-01 00:00+06, 2027-01-10 00:00+06)')
ON CONFLICT ON CONSTRAINT flash_sales_no_overlap DO NOTHING;      -- works: skips the row

INSERT INTO flash_sales (...) VALUES (...)
ON CONFLICT ON CONSTRAINT flash_sales_no_overlap DO UPDATE SET discount_pct = 40;
-- ERROR:  ON CONFLICT DO UPDATE not supported with exclusion constraints
```

"Overlapping" isn't "the same row", so PostgreSQL won't guess which existing row to update. More on `ON CONFLICT` in Lesson 7.2.

### Partial exclusion: ignore cancelled sales

If sales can be **cancelled** but kept for history, cancelled rows shouldn't block new ones. Add a `WHERE`:

```sql
CREATE TABLE lab_sales_cancel (
    id int, product_id bigint, active_during tstzrange,
    cancelled boolean NOT NULL DEFAULT false,
    EXCLUDE USING gist (product_id WITH =, active_during WITH &&) WHERE (NOT cancelled)
);
INSERT INTO lab_sales_cancel VALUES (1, 1, '[2027-02-01 00:00+06, 2027-02-03 00:00+06)', true);   -- cancelled
INSERT INTO lab_sales_cancel VALUES (2, 1, '[2027-02-01 00:00+06, 2027-02-03 00:00+06)');         -- OK
INSERT INTO lab_sales_cancel VALUES (3, 1, '[2027-02-02 00:00+06, 2027-02-04 00:00+06)');
-- ERROR:  conflicting key value violates exclusion constraint "lab_sales_cancel_product_id_active_during_excl"
```

---

## 6. Why the app can't do this: a real concurrency test

"We'll just check for overlaps in the API before inserting." Here are two admin sessions saving overlapping sales for the table lamp at the same moment. I ran this on two real connections to a scratch database.

**Without a constraint** (the app-side check):

```
Session A: BEGIN; SELECT count(*) … WHERE product_id = 12 AND r && '[Jan 10, Jan 12)';  → 0 conflicts
Session B: BEGIN; SELECT count(*) … WHERE product_id = 12 AND r && '[Jan 11, Jan 13)';  → 0 conflicts
Session B: INSERT …; COMMIT;
Session A: INSERT …; COMMIT;
```

```
 id | product_id |                          r
----+------------+-----------------------------------------------------
  1 |         12 | ["2027-01-11 00:00:00+06","2027-01-13 00:00:00+06")
  2 |         12 | ["2027-01-10 00:00:00+06","2027-01-12 00:00:00+06")
```

**Both checks saw nothing, so both inserted, and the product now has two overlapping sales.** Neither session could see the other's uncommitted row (Lesson 11.1 explains why).

**With the exclusion constraint:**

```
A: inserted, not committed yet 15:51:09
B: starts insert 15:51:10                  ← B's INSERT now WAITS for A
A: committed 15:51:12
ERROR:  conflicting key value violates exclusion constraint "sales_product_id_r_excl"
DETAIL:  Key (product_id, r)=(12, ["2027-01-11 …","2027-01-13 …")) conflicts with existing key (product_id, r)=(12, ["2027-01-10 …","2027-01-12 …")).
B: finished 15:51:12
```

B's insert **waited** two seconds for A's transaction to finish. When A committed, B got the error. Had A rolled back, B's insert would have succeeded. The constraint's index sees uncommitted rows from other sessions and makes the second one wait, which no `SELECT`-then-`INSERT` in application code can do.

> 🧭 **Rule:** keep the app-side check for a **friendly error message**, but the **guarantee** must come from a constraint. The same is true for `UNIQUE` (Lesson 3.3) and for stock levels (Lesson 11.2).

---

## 7. Multiranges (PG 14+)

A **multirange** is a sorted set of non-overlapping ranges: `tstzmultirange`, `datemultirange`, `int4multirange`, and so on. They solve the "would not be contiguous" errors.

**When is the mug on sale?** `range_agg` merges ranges into a multirange:

```sql
SELECT range_agg(active_during) AS mug_on_sale FROM flash_sales WHERE product_id = 1;
```

```
                                                mug_on_sale
-----------------------------------------------------------------------------------------------------------
 {["2026-12-16 00:00:00+06","2026-12-17 00:00:00+06"),["2026-12-24 00:00:00+06","2026-12-26 00:00:00+06")}
```

**When is *no* sale running at all** between Dec 15 and New Year? Subtract the union of all sales from the whole period (open-ended Clearance excluded here, since it would cover everything):

```sql
SELECT tstzmultirange(tstzrange('2026-12-15 00:00+06', '2027-01-01 00:00+06'))
       - range_agg(active_during) AS no_sale_gaps
FROM   flash_sales
WHERE  NOT upper_inf(active_during);
```

```
                                                                         no_sale_gaps
---------------------------------------------------------------------------------------------------------------------------------------------------------------
 {["2026-12-15 00:00:00+06","2026-12-15 10:00:00+06"),["2026-12-22 00:00:00+06","2026-12-24 00:00:00+06"),["2026-12-26 00:00:00+06","2026-12-31 18:00:00+06")}
```

Marketing now knows the store has no promotions from Dec 22 to 24 or from Dec 26 until New Year's Eve evening.

Differences that leave gaps work on multiranges:

```sql
SELECT int4multirange(int4range(1,10)) - int4multirange(int4range(3,5));   -- {[1,3),[5,10)}
SELECT unnest(range_agg(active_during)) FROM flash_sales WHERE product_id = 1;  -- back to one range per row
```

---

## 8. Indexing range queries, and an index trap

The exclusion constraint created a GiST index (`flash_sales_no_overlap`), and it also serves queries:

```sql
SET enable_seqscan = off;   -- only to show that the index CAN be used on 8 rows

EXPLAIN (COSTS OFF)
SELECT * FROM flash_sales WHERE active_during @> timestamptz '2026-12-18 20:00+06';
```

```
 Bitmap Heap Scan on flash_sales
   Recheck Cond: (active_during @> '2026-12-18 20:00:00+06'::timestamp with time zone)
   ->  Bitmap Index Scan on flash_sales_no_overlap
         Index Cond: (active_during @> '2026-12-18 20:00:00+06'::timestamp with time zone)
```

### ⚠️ Trap: `product_id = 1` can't use the index for the product filter

```sql
EXPLAIN (COSTS OFF)
SELECT * FROM flash_sales
WHERE  product_id = 1 AND active_during && tstzrange('2026-12-20 00:00+06', '2026-12-27 00:00+06');
```

```
 Bitmap Heap Scan on flash_sales
   Recheck Cond: (active_during && '[…)'::tstzrange)
   Filter: (product_id = 1)                       ← not used for searching the index
   ->  Bitmap Index Scan on flash_sales_no_overlap
         Index Cond: (active_during && '[…)'::tstzrange)
```

```sql
EXPLAIN (COSTS OFF)
SELECT * FROM flash_sales
WHERE  product_id = 1::bigint AND active_during && tstzrange('2026-12-20 00:00+06', '2026-12-27 00:00+06');
```

```
 Index Scan using flash_sales_no_overlap on flash_sales
   Index Cond: ((product_id = '1'::bigint) AND (active_during && '[…)'::tstzrange))
```

`1` is an `integer` literal and `product_id` is `bigint`. A **B-tree** index handles `bigint = integer` fine, but `btree_gist`'s operator class only includes `bigint = bigint`, so the product condition becomes a filter applied after the index scan. With thousands of products that's much slower. A parameter typed as `bigint` (as Node's `pg` sends for `$1::bigint`, or `PREPARE q(bigint)`) gets the full `Index Cond`. I checked that too. When you write literals in SQL, match the column type.

```sql
RESET enable_seqscan;
```

---

## 9. Bonus pattern: price history with `daterange`

The same tools give you **temporal tables**: "what was the price on a given date?"

```sql
BEGIN;
CREATE TABLE lab_price_history (
    product_id   bigint        NOT NULL,
    price        numeric(12,2) NOT NULL,
    valid_during daterange     NOT NULL,
    EXCLUDE USING gist (product_id WITH =, valid_during WITH &&)
);
INSERT INTO lab_price_history VALUES
  (1, 11.00, '[2026-01-01,2026-07-01)'),
  (1, 12.00, '[2026-07-01,2026-12-01)'),
  (1, 12.50, '[2026-12-01,)');

SELECT price FROM lab_price_history WHERE product_id = 1 AND valid_during @> date '2026-08-15';
-- 12.00
```

A price change closes the current period, then opens the next one:

```sql
UPDATE lab_price_history SET valid_during = daterange(lower(valid_during), '2027-01-01')
WHERE  product_id = 1 AND upper_inf(valid_during);
INSERT INTO lab_price_history VALUES (1, 13.00, '[2027-01-01,)');

-- And prove the history has no gaps:
SELECT range_agg(valid_during) = '{[2026-01-01,)}'::datemultirange AS no_gaps
FROM   lab_price_history WHERE product_id = 1;
-- t
ROLLBACK;
```

This answers "what price did the customer see on the day they ordered?" for disputes and audits. Lesson 12.3 builds on it.

---

## 10. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Two columns plus `BETWEEN` overlap checks | Misses enclosing periods, flags touching ones | One range column, `&&` |
| `a.start < b.end AND b.start < a.end` with NULL ends | Open-ended periods never clash | Ranges (NULL bound = infinity) |
| Checking for overlaps in the app | Concurrent saves both pass | `EXCLUDE USING gist (… WITH =, … WITH &&)` |
| `lower(r) <= now AND upper(r) > now` | Unbounded ranges disappear (`upper()` is NULL) | `r @> now` |
| Showing `upper(daterange)` as "valid until" | One day too late | `upper(r) - 1` for dates |
| Inclusive `]` end bounds on time ranges | Back-to-back periods "overlap" by an instant | Always use `[)` |
| Allowing empty ranges | They pass the exclusion constraint | `CHECK (NOT isempty(r))` |
| NULL from the UI passed into `tstzrange(a, b)` | A sale that never ends (or never started) | `CHECK (NOT lower_inf(r))`, validate inputs |
| Range literals without UTC offsets | Meaning changes with the session time zone | Write `+06`, or build from proper timestamptz values |
| Exclusion constraint without `btree_gist` | `data type bigint has no default operator class for access method "gist"` | `CREATE EXTENSION btree_gist` |
| `product_id = 1` against a btree_gist index | Product condition becomes a Filter | `1::bigint` / bigint parameters |
| `ON CONFLICT … DO UPDATE` with an exclusion constraint | Not supported | `DO NOTHING`, or update the old row first |
| `r1 + r2` or `r1 - r2` leaving a gap | `would not be contiguous` | Multiranges (`range_agg`, `tstzmultirange`) |

---

## 11. Exercises

Run `./seeds/reset.sh` (with migration 009 applied) and `SET TIME ZONE 'Asia/Dhaka';`. Wrap changes in `BEGIN … ROLLBACK`.

**Q1.** Which sales were active on **Victory Day at noon** (2026-12-16 12:00 Dhaka time)? Show the SKU and sale name.

**Q2.** Which product has **more than one** flash sale scheduled? Show its sales as one multirange.

**Q3.** For each sale **name** (campaign), total the **sale hours** across all its products, excluding open-ended sales, longest first.

**Q4.** Marketing wants a "Year-End Throw" sale on `TEX-THR-WOL` from Dec 20 to Dec 31 (Dhaka time). Try to insert it, read the error, then insert the version that starts as soon as the current sale ends. Why is that allowed?

**Q5.** End the open-ended Clearance sale at `2027-01-01 00:00+06` and add "Clearance 2" (40%) from then until `2027-01-10 00:00+06`. Why must the steps run in this order?

**Q6.** List the gaps between Dec 15 and Jan 1 when **no** sale runs (ignore the open-ended one).

**Q7.** A teammate's "active sales" query is `WHERE lower(active_during) <= now() AND upper(active_during) > now()`. Which sale does it miss, and why? Give the correct version.

**Q8.** Using the lab table idea from section 1 (`starts_at`, `ends_at`), explain with concrete dates one overlap that `new_start BETWEEN starts_at AND ends_at OR new_end BETWEEN starts_at AND ends_at` **misses**, and one non-overlap it **wrongly reports**.

**Q9.** Explain in your own words why an exclusion constraint prevents overlapping sales when two admins save at the same time, but "SELECT to check, then INSERT" in the API doesn't.

**Q10. (Design)** A hotel-style feature: ShopNest rents out a photo studio by the hour. Design a `studio_bookings` table that makes double-booking impossible, allows back-to-back bookings, and lets cancelled bookings stay in the table without blocking new ones.

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
WITH params AS (SELECT timestamptz '2026-12-16 12:00+06' AS now)
SELECT p.sku, f.name
FROM   flash_sales f JOIN products p ON p.id = f.product_id, params
WHERE  f.active_during @> params.now
ORDER  BY p.sku;
```
```
     sku     |      name
-------------+----------------
 DEC-CLK-WAL | Victory Day
 KIT-JAR-GLS | Clearance
 KIT-MUG-350 | Victory Day
 TEX-CUS-CTN | Winter Warmers
 TEX-THR-WOL | Winter Warmers
```

**A2.**
```sql
SELECT p.sku, count(*) AS sales, range_agg(f.active_during) AS periods
FROM   flash_sales f JOIN products p ON p.id = f.product_id
GROUP  BY p.sku
HAVING count(*) > 1;
```
```
     sku     | sales |                                                  periods
-------------+-------+-----------------------------------------------------------------------------------------------------------
 KIT-MUG-350 |     2 | {["2026-12-16 00:00:00+06","2026-12-17 00:00:00+06"),["2026-12-24 00:00:00+06","2026-12-26 00:00:00+06")}
```

**A3.**
```sql
SELECT name,
       sum(extract(epoch FROM upper(active_during) - lower(active_during)) / 3600) AS hours
FROM   flash_sales
WHERE  NOT upper_inf(active_during)
GROUP  BY name
ORDER  BY hours DESC;
```
```
       name        |        hours
-------------------+----------------------
 Winter Warmers    | 316.0000000000000000
 Weekend Lamp Deal |  54.0000000000000000
 Christmas Cosy    |  48.0000000000000000
 Victory Day       |  48.0000000000000000
 New Year Glow     |  30.0000000000000000
```
Winter Warmers is 158 h × 2 products, and Victory Day is 24 h × 2. Wrap it in `round(…, 1)` for display.

**A4.**
```sql
BEGIN;
INSERT INTO flash_sales (product_id, name, discount_pct, active_during)
VALUES ((SELECT id FROM products WHERE sku = 'TEX-THR-WOL'), 'Year-End Throw', 25,
        '[2026-12-20 00:00+06, 2026-12-31 00:00+06)');
-- ERROR:  conflicting key value violates exclusion constraint "flash_sales_no_overlap"
-- DETAIL: … conflicts with existing key (product_id, active_during)=(17, ["2026-12-15 10:00:00+06","2026-12-22 00:00:00+06")).
ROLLBACK;

BEGIN;
INSERT INTO flash_sales (product_id, name, discount_pct, active_during)
VALUES ((SELECT id FROM products WHERE sku = 'TEX-THR-WOL'), 'Year-End Throw', 25,
        '[2026-12-22 00:00+06, 2026-12-31 00:00+06)')
RETURNING id, active_during;
ROLLBACK;
```
Winter Warmers is `[Dec 15 10:00, Dec 22 00:00)`: the end is **excluded**. The new sale `[Dec 22 00:00, …)` starts at exactly that excluded instant, so the two ranges are **adjacent** (`-|-`), not overlapping (`&&` is false).

**A5.**
```sql
BEGIN;
UPDATE flash_sales
SET    active_during = tstzrange(lower(active_during), '2027-01-01 00:00+06')
WHERE  product_id = (SELECT id FROM products WHERE sku = 'KIT-JAR-GLS')
  AND  upper_inf(active_during)
RETURNING active_during;
-- ["2026-12-10 00:00:00+06","2027-01-01 00:00:00+06")

INSERT INTO flash_sales (product_id, name, discount_pct, active_during)
VALUES ((SELECT id FROM products WHERE sku = 'KIT-JAR-GLS'), 'Clearance 2', 40,
        '[2027-01-01 00:00+06, 2027-01-10 00:00+06)')
RETURNING id;
COMMIT;   -- or ROLLBACK to keep the seed state
```
While Clearance is open-ended it covers **all** of 2027, so inserting first would violate `flash_sales_no_overlap`. Closing it first makes the periods adjacent. Doing both in one transaction means the product is never without its sale in between, and if the insert fails, the closing update is rolled back too.

**A6.**
```sql
SELECT tstzmultirange(tstzrange('2026-12-15 00:00+06', '2027-01-01 00:00+06'))
       - range_agg(active_during) AS no_sale_gaps
FROM   flash_sales
WHERE  NOT upper_inf(active_during);
```
```
{["2026-12-15 00:00:00+06","2026-12-15 10:00:00+06"),
 ["2026-12-22 00:00:00+06","2026-12-24 00:00:00+06"),
 ["2026-12-26 00:00:00+06","2026-12-31 18:00:00+06")}
```
(Shown on several lines for readability. psql prints it on one.)

**A7.** It misses **Clearance** (`KIT-JAR-GLS`), whose range has no upper bound. `upper()` returns NULL, `NULL > now()` is unknown, and `WHERE` drops the row. Correct version:
```sql
WHERE active_during @> now()
```
`@>` understands unbounded and inclusive/exclusive ends, and it can use the GiST index.

**A8.** Existing sale: `starts_at = Dec 15 10:00`, `ends_at = Dec 22 00:00`.
- **Missed overlap:** new sale Dec 10 → Dec 31. Neither Dec 10 nor Dec 31 lies between Dec 15 and Dec 22, so the check says "free", yet the new sale **contains** the old one entirely.
- **False alarm:** new sale Dec 22 00:00 → Dec 25. `Dec 22 00:00 BETWEEN Dec 15 10:00 AND Dec 22 00:00` is true (`BETWEEN` includes both ends), so a perfectly valid back-to-back sale is rejected.
The correct two-column test is `starts_at < new_end AND new_start < coalesce(ends_at, 'infinity')`, which is exactly what `tstzrange(starts_at, ends_at) && tstzrange(new_start, new_end)` does for you.

**A9.** With check-then-insert, each transaction's `SELECT` only sees **committed** data. Two admins saving at the same moment both see "no conflicts", both insert, and both commit, giving overlapping sales. (Section 6 reproduced exactly this.) An exclusion constraint is checked through its index, which **also sees other sessions' uncommitted rows**. The second insert **waits** for the first transaction to finish. If it commits, the second insert fails with the exclusion error; if it rolls back, the second insert succeeds. The check and the insert are one atomic operation inside the database, so there's no gap between "check" and "write" for another session to slip into.

**A10.**
```sql
CREATE TABLE shop.studio_bookings (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    studio_id    bigint      NOT NULL,             -- REFERENCES shop.studios (id)
    customer_id  bigint      NOT NULL REFERENCES shop.customers (id),
    booked_during tstzrange  NOT NULL
        CONSTRAINT studio_bookings_period_chk
        CHECK (NOT isempty(booked_during)
               AND NOT lower_inf(booked_during) AND NOT upper_inf(booked_during)
               AND lower_inc(booked_during) AND NOT upper_inc(booked_during)),   -- force '[)'
    cancelled    boolean     NOT NULL DEFAULT false,
    CONSTRAINT studio_bookings_no_double_booking
        EXCLUDE USING gist (studio_id WITH =, booked_during WITH &&) WHERE (NOT cancelled)
);
```
- `EXCLUDE … WITH =, … WITH &&` makes double-booking impossible, even under concurrency.
- Forcing `[)` bounds (`lower_inc AND NOT upper_inc`) makes 10:00–11:00 and 11:00–12:00 adjacent, so back-to-back bookings are allowed.
- Bookings must have both ends (no open-ended studio rentals), and can't be empty.
- `WHERE (NOT cancelled)` makes it a **partial** exclusion constraint: cancelled bookings stay for history but don't block anything.
- Optional extra: `CHECK (upper(booked_during) - lower(booked_during) <= interval '8 hours')` for a maximum booking length.

</details>

---

## Summary

- **Store periods as one range column**, not two columns. `tstzrange` for time windows, `daterange` for days.
- **Bounds:** `[` includes and `)` excludes, and **`[)` is the default and the right choice** (periods fit end to end). Discrete ranges normalize to `[)`, so `upper(daterange)` is the day **after** the last day.
- **Empty** ranges overlap nothing (forbid them with CHECK). **Unbounded** ranges have `upper()` = NULL. **NULL in the constructor means infinity.** Always write UTC offsets in literals.
- **Operators:** `@>` (contains), `&&` (overlaps), `-|-` (adjacent), `*` (intersection), `<<` / `>>`. Use them instead of `lower()` / `upper()` comparisons.
- **Exclusion constraints** (`EXCLUDE USING gist (product_id WITH =, active_during WITH &&)`, with `btree_gist`) make overlaps impossible **even for concurrent transactions**. App-side checks can't. Add `WHERE (…)` for partial rules.
- **Multiranges** (`range_agg`, `tstzmultirange`) handle unions and gaps: "when is it on sale", "when is nothing running".
- **GiST** indexes serve `@>` / `&&` queries. Match literal types (`1::bigint`) so btree_gist columns become index conditions.
- New in the schema: **migration 009** (`flash_sales`, with an exclusion constraint) and **seed 006**. Add `shop.flash_sales` to the TRUNCATE in `seeds/001_seed_core.sql`.

**Next:** [Lesson 6.5: Full-Text Search](5_full_text_search.md). The product search bar: `tsvector` and `tsquery`, stemming ("lamps" finds "lamp"), ranking results, highlighting matches, `websearch_to_tsquery` for user input, a generated search column, and a GIN index.
