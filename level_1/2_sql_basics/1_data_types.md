# Lesson 2.1: Data Types

> **Level:** Beginner · **Time:** about 75 minutes · **Needs:** Section 1 done (`setup_shopnest.sql` applied)

## What you'll learn

1. Why choosing the right type matters (correctness, storage, speed)
2. **Numbers:** `int` vs `bigint` vs `numeric` vs `float`, and why money must never be a `float`
3. **Text:** `text` vs `varchar(n)` vs `char(n)`
4. **Booleans** and **NULL**
5. **Dates and times:** `date`, `timestamp` vs **`timestamptz`**, `interval`, time zones
6. **UUID:** `gen_random_uuid()` and PostgreSQL 18's `uuidv7()`
7. A quick look at JSONB, arrays, enums and others (full lessons come later)
8. Casting, checking types and validating input
9. **A type decision for every ShopNest column**, used in the next lesson

---

## 1. The ShopNest problem

The team is about to create the real tables. Here's a first draft from a junior developer:

```sql
-- ❌ draft: do NOT use
CREATE TABLE products (
    id     int,
    price  float,          -- money as a float?
    stock  varchar(10),    -- a number stored as text?
    phone  int,            -- the supplier's phone number as an int?
    added  timestamp       -- no time zone?
);
```

Each of these choices causes a real bug later:

| Column | Bug waiting to happen |
|--------|----------------------|
| `price float` | Totals like `29.999999999999996`. Accounting won't balance. |
| `stock varchar` | `'9' > '10'` is **true** when compared as text, and `'abc'` is accepted as stock |
| `phone int` | Leading zeros are lost (`01711...` → `1711...`), `+880` doesn't fit, and the number overflows |
| `added timestamp` | Bangladesh and EU staff see the same order at times 6 hours apart, with no way to know which is right |
| `id int` | Runs out at 2.1 billion. That sounds like a lot until an event or log table reaches it. |

**A type is your first and cheapest data-quality rule.** Choose it carefully once, and the database rejects bad data forever.

---

## 2. Set up a lab

We'll experiment with **temporary tables**. They disappear automatically when you disconnect, so they don't clutter the `shop` schema.

```bash
psql -h localhost -U shopnest_app -d shopnest_dev
```

Two tools for checking types, used throughout this lesson:

```sql
SELECT pg_typeof(42), pg_typeof(42.0), pg_typeof('hi'::text), pg_typeof(now());
--  integer | numeric | text | timestamp with time zone

SELECT pg_column_size(42::int), pg_column_size(42::bigint);   -- 4 | 8   (bytes)
```

---

## 3. Numbers

### 3.1 The number types

| Type | Size | Range / precision | Use for |
|------|------|-------------------|---------|
| `smallint` (`int2`) | 2 B | −32,768 … 32,767 | Small counters, ratings (rarely worth the saving) |
| `integer` (`int`, `int4`) | 4 B | ±2.1 billion | Quantities, stock, most counts |
| `bigint` (`int8`) | 8 B | ±9.2 × 10¹⁸ | **IDs**, big counters, money stored as cents |
| `numeric(p,s)` / `decimal` | variable | Exact, up to 131,072 digits before the decimal point | **Money**, anything that must be exact |
| `real` (`float4`) | 4 B | About 6 digits, **approximate** | Sensor data, rarely |
| `double precision` (`float8`) | 8 B | About 15 digits, **approximate** | Science, coordinates, ML scores |

### 3.2 Integers overflow, and PostgreSQL refuses rather than wrapping round

```sql
SELECT 2147483647::int + 1;
-- ERROR:  integer out of range

SELECT 2147483647::bigint + 1;   -- 2147483648 ✅
```

Good news: PostgreSQL raises an **error**. It doesn't silently wrap to a negative number the way C or Java do.

### 3.3 Float vs numeric: why money must never be a float

```sql
SELECT 0.1::float8 + 0.2::float8;         -- 0.30000000000000004  ❌
SELECT 0.1::numeric + 0.2::numeric;       -- 0.3                  ✅
SELECT 0.1::float8 + 0.2::float8 = 0.3;   -- false 😱
```

A **float** stores a binary approximation, so values like 0.1 can't be represented exactly. A **numeric** stores exact decimal digits.

ShopNest example: 1,000 orders of a $0.10 item:

```sql
SELECT sum(0.10::float8)   FROM generate_series(1, 1000);  -- 99.9999999999986
SELECT sum(0.10::numeric)  FROM generate_series(1, 1000);  -- 100.00
```

### 3.4 `numeric(precision, scale)`

- **precision** = total number of digits
- **scale** = digits after the decimal point

`numeric(10,2)` → up to `99,999,999.99`.

```sql
CREATE TEMP TABLE price_lab (price numeric(10,2));

INSERT INTO price_lab VALUES (12.5);        -- stored as 12.50
INSERT INTO price_lab VALUES (12.345);      -- ROUNDED to 12.35 (no error!)
INSERT INTO price_lab VALUES (123456789.00);
-- ERROR:  numeric field overflow
-- DETAIL: A field with precision 10, scale 2 must round to an absolute value less than 10^8.

SELECT * FROM price_lab;
```

> ⚠️ Extra decimal places are **rounded without any warning**. If 12.345 should be an error rather than a rounded value, add a `CHECK` constraint (Lesson 3.3) or validate in the app.

### 3.5 Two good ways to store money

| Approach | Example | Pros | Cons |
|----------|---------|------|------|
| **`numeric(12,2)`** ⭐ | `price numeric(12,2)` = `1299.99` | Easy to read, exact, SQL arithmetic just works | A little slower than integers (doesn't matter for most apps) |
| **Integer minor units** | `price_cents bigint` = `129999` | Fastest, exact, matches Stripe's API | You must divide by 100 for display, and some currencies use 0 or 3 decimal places |

**ShopNest uses `numeric(12,2)`**, plus a `currency` column if it ever sells in more than one currency.

> ❌ **Avoid the `money` type.** Its formatting depends on the server's locale (`lc_monetary`), it stores no currency code, and moving data between servers can silently change values. Even the PostgreSQL community advises against it.

### 3.6 Integer division

```sql
SELECT 7 / 2;            -- 3       (int / int = int, truncated!)
SELECT 7 / 2.0;          -- 3.5000000000000000
SELECT 7::numeric / 2;   -- 3.5000000000000000
SELECT round(7::numeric / 2, 2);   -- 3.50
```

This trips people up in reports such as "average items per order". Cast to numeric first.

---

## 4. Text

### 4.1 The three character types

| Type | Behaviour | Advice |
|------|-----------|--------|
| **`text`** | Any length (up to about 1 GB) | ✅ **The default choice** |
| `varchar(n)` | Any length up to `n`, error if longer | ✅ When the limit is a real **business rule** |
| `char(n)` | **Padded with spaces** to exactly `n` | ❌ Avoid. Padding causes odd comparison bugs. |

```sql
SELECT 'ab'::char(5) || '|';         -- 'ab|'   (trailing spaces are stripped when concatenating, confusing!)
SELECT length('ab'::char(5));        -- 2
SELECT octet_length('ab'::char(5));  -- 5      (but 5 bytes are stored)

SELECT 'too long for this'::varchar(5);
-- 'too l'   ← an explicit CAST silently truncates!

CREATE TEMP TABLE vc_lab (code varchar(5));
INSERT INTO vc_lab VALUES ('too long');
-- ERROR:  value too long for type character varying(5)   ← INSERT raises an error (good)
```

> 💡 **There's no speed difference** between `text` and `varchar(n)` in PostgreSQL. They're stored the same way. `varchar(255)` is a habit from MySQL and has no special meaning here.
> If you need a length rule, you can also write `text CHECK (length(code) <= 5)`. That rule can be changed later without rewriting the table.

### 4.2 Case sensitivity

```sql
SELECT 'Rahim@Mail.com' = 'rahim@mail.com';              -- false
SELECT lower('Rahim@Mail.com') = lower('rahim@mail.com');  -- true
```

ShopNest emails must be unique **regardless of case**. We'll solve that with a unique index on `lower(email)` in Lesson 3.3 (other options: the `citext` extension, or a case-insensitive collation).

### 4.3 Things that look like numbers but aren't

**Rule:** if you never do **arithmetic** with it, store it as **`text`**.

| Value | Type | Why |
|-------|------|-----|
| Phone `+8801711000000` | `text` | `+` sign, leading zeros, formatting |
| Postcode `01234` | `text` | Leading zeros |
| SKU `MUG-350-WHT` | `text` | Letters |
| Credit-card last 4 digits `0042` | `text` | Leading zeros |
| National ID number | `text` | You never add two IDs together |
| Quantity, stock | `int` | You do arithmetic with these |

---

## 5. Boolean and NULL

### 5.1 Boolean

```sql
SELECT true, false, 't'::boolean, 'yes'::boolean, 'on'::boolean, '1'::boolean;  -- t t t t t t
SELECT 'maybe'::boolean;    -- ERROR: invalid input syntax for type boolean
```

A boolean has **three** possible states: `true`, `false` and `NULL` (unknown). Add `NOT NULL DEFAULT false` unless "unknown" really means something in your data.

### 5.2 NULL means "unknown", not zero or empty

```sql
SELECT NULL = NULL;        -- NULL (not true!)
SELECT NULL IS NULL;       -- true   ← always test with IS NULL / IS NOT NULL
SELECT 5 + NULL;           -- NULL   (unknown + 5 = unknown)
SELECT '' IS NULL;         -- false  (an empty string is NOT NULL in PostgreSQL)
SELECT coalesce(NULL, 'fallback');  -- 'fallback'
```

| Value | Meaning in ShopNest |
|-------|--------------------|
| `phone = NULL` | We don't know the customer's phone number |
| `phone = ''` | ??? An empty value that means nothing. Avoid it, and use a CHECK constraint to block it. |
| `stock = 0` | We know it: none left |
| `stock = NULL` | Unknown stock. Probably a bug, so use `NOT NULL`. |

> 🧠 **Rule of thumb:** make columns `NOT NULL` unless you have a clear meaning for "unknown". Lesson 3.3 covers this in depth.

---

## 6. Dates and times (the most important section)

### 6.1 The date and time types

| Type | Size | Stores | Example |
|------|------|--------|---------|
| `date` | 4 B | A calendar day | `2026-12-17` |
| `time` | 8 B | A time of day, no date | `14:30:00` |
| `timestamp` (without time zone) | 8 B | Date and time, **no time zone information** | `2026-12-17 14:30:00` |
| **`timestamptz`** (with time zone) | 8 B | **An absolute moment**, stored as UTC | `2026-12-17 14:30:00+06` |
| `interval` | 16 B | A length of time | `3 days 04:00:00`, `1 month` |

(`timetz` exists, but even the PostgreSQL manual discourages it. Skip it.)

### 6.2 `timestamp` vs `timestamptz`

The name is misleading. **`timestamptz` does not store a time zone.** It stores an exact **moment** (in UTC) and converts it to **your session's time zone** for display.

```sql
CREATE TEMP TABLE tz_lab (
    ts   timestamp,      -- "wall clock" reading, no zone attached
    tstz timestamptz     -- exact moment in time
);

SET timezone = 'Asia/Dhaka';                       -- UTC+6
INSERT INTO tz_lab VALUES ('2026-12-17 10:00', '2026-12-17 10:00');
SELECT * FROM tz_lab;
--          ts          |          tstz
-- 2026-12-17 10:00:00  | 2026-12-17 10:00:00+06

SET timezone = 'Europe/London';                    -- UTC+0
SELECT * FROM tz_lab;
-- 2026-12-17 10:00:00  | 2026-12-17 04:00:00+00    ← SAME moment, London clock ✅
--          ↑ unchanged, but WHICH 10:00 was it? Dhaka? London? Nobody knows ❌

SET timezone = 'America/New_York';
SELECT * FROM tz_lab;
-- 2026-12-17 10:00:00  | 2026-12-16 23:00:00-05    ← still the same moment ✅
RESET timezone;
```

| | `timestamp` | `timestamptz` |
|-|-------------|---------------|
| What it stores | Numbers on a clock face | A point in time (UTC) |
| Comparing an order in Dhaka with one in London | ❌ Wrong | ✅ Right |
| Affected by daylight saving | ❌ Ambiguous at clock changes | ✅ Handled |
| Use for | Rare cases: "the shop opens at 09:00 local time, wherever the shop is" | **Almost everything**: `created_at`, `paid_at`, `shipped_at` |

> ✅ **ShopNest rule:** every point-in-time column is **`timestamptz`**. Also set the server and sessions to `UTC` (we did this in Lesson 1.4 with `ALTER DATABASE ... SET timezone = 'UTC'`) and let the app convert to the user's time zone for display.

### 6.3 Converting time zones with `AT TIME ZONE`

```sql
-- "An order was placed at this moment. What did the Dhaka customer's clock show?"
SELECT '2026-12-17 04:00:00+00'::timestamptz AT TIME ZONE 'Asia/Dhaka';
-- 2026-12-17 10:00:00   (result type: timestamp, i.e. a local clock reading)

-- "The supplier says delivery is at 09:00 in Dhaka. What moment is that?"
SELECT '2026-12-18 09:00'::timestamp AT TIME ZONE 'Asia/Dhaka';
-- 2026-12-18 03:00:00+00  (result type: timestamptz)
```

> Use full time zone names (`Asia/Dhaka`), **not** abbreviations or fixed offsets like `+06`. Full names handle daylight saving rules correctly.

### 6.4 Current time functions

```sql
SELECT now();                -- timestamptz, the start of the current TRANSACTION
SELECT current_timestamp;    -- same as now()
SELECT clock_timestamp();    -- the actual time right now (changes even within one statement)
SELECT current_date;         -- date
SELECT localtimestamp;       -- timestamp (no zone), in the session time zone
```

```sql
BEGIN;
SELECT now(), clock_timestamp();
SELECT pg_sleep(2);
SELECT now(), clock_timestamp();    -- now() is UNCHANGED, clock_timestamp() moved on by 2s
COMMIT;
```

`now()` being fixed for the whole transaction is a **feature**: every row inserted in one checkout gets exactly the same `created_at`.

### 6.5 Date arithmetic and intervals

```sql
SELECT current_date + 7;                                  -- the date a week from today (date + int = date)
SELECT date '2026-12-25' - date '2026-12-17';             -- 8   (date - date = number of days)
SELECT now() + interval '3 days 4 hours';                 -- delivery estimate
SELECT now() - interval '30 minutes';                     -- "orders in the last 30 minutes"
SELECT age(date '2026-12-17', date '1998-05-20');         -- 28 years 6 mons 28 days

-- Adding months is careful about month lengths
SELECT date '2026-01-31' + interval '1 month';            -- 2026-02-28 00:00:00 ✅ (not Mar 3)

-- Pull out parts, or truncate
SELECT extract(year FROM now()), extract(dow FROM now()); -- dow: 0 = Sunday
SELECT date_trunc('month', now());                         -- first moment of this month
```

You'll use these a lot in reports (Lesson 5.5 goes much deeper).

### 6.6 Input format: use ISO 8601

```sql
SELECT '2026-12-17'::date;              -- ✅ always means the same thing
SELECT '17/12/2026'::date;              -- ❌ ERROR with the default DateStyle (MDY): month 17?
SELECT '03/04/2026'::date;              -- ⚠️ March 4 or April 3? Depends on DateStyle!
```

✅ Always send `YYYY-MM-DD` and `YYYY-MM-DDTHH:MM:SS+00:00` from your app.

---

## 7. UUID

A `uuid` is a 128-bit identifier such as `0193f1c2-7a4e-7cc0-9d2f-5b1e2c3d4e5f`. It takes 16 bytes.

```sql
SELECT gen_random_uuid();   -- version 4: fully random (built in since PG 13)
SELECT uuidv7();            -- version 7: begins with a timestamp, so values sort by time (new in PG 18)
```

> ⚠️ **On PostgreSQL 16 or 17?** (Check with `SHOW server_version;`.) `uuidv7()` gives `ERROR: function uuidv7() does not exist`. Your options:
> - use the PG 18 container from Lesson 1.2 (recommended for this course),
> - generate v7 UUIDs in your app (e.g. the `uuid` npm package's `v7()`) and insert them,
> - or use `gen_random_uuid()` for now. It works everywhere, it just doesn't sort by time.

### When to use a UUID or a `bigint` ID

| | `bigint` identity | `uuid` v4 | `uuid` v7 ⭐ |
|-|-------------------|-----------|-------------|
| Size | 8 B | 16 B | 16 B |
| Can someone guess the next one? | ✅ Yes, `/orders/1001` → `/orders/1002` 😬 | ❌ No | ❌ Practically no |
| Can be generated outside the database (app, offline) | ❌ | ✅ | ✅ |
| Index performance on insert | ✅ Best (always increasing) | ❌ Random positions, so the index grows and fragments | ✅ Close to bigint (increases over time) |
| Easy to read | ✅ | ❌ | ❌ |

**ShopNest's choice:** a `bigint` identity as the **internal** primary key (small and fast to join), plus a **public `uuid` (v7)** for anything shown in URLs or the API, such as order numbers. Lesson 3.1 covers this pattern in detail.

> ⚠️ Never store UUIDs as `text`. It's 36+ bytes instead of 16, slower to compare, and has no format check.

---

## 8. Other useful types (a quick look)

| Type | Example | Full lesson |
|------|---------|-------------|
| `jsonb` | `'{"color": "white", "volume_ml": 350}'` | 6.1, for product attributes that vary |
| Arrays `text[]` | `'{eco,handmade,gift}'` | 6.2, for product tags |
| `enum` | `CREATE TYPE order_status AS ENUM ('pending','paid','shipped')` | 6.3 |
| Ranges `tstzrange` | `'[2026-12-20, 2026-12-25)'` | 6.4, for flash sale periods |
| `tsvector` | Full-text search document | 6.5 |
| `inet` / `cidr` | `'192.168.1.10'` | Login audit (customer IP address) |
| `bytea` | Raw binary data | Rarely. Store files in object storage (S3) and keep only the URL in the database. |
| `citext` (extension) | Case-insensitive text | Emails (Lesson 3.3) |

```sql
SELECT '{"color":"white","volume_ml":350}'::jsonb -> 'color';   -- "white"
SELECT ('{eco,handmade,gift}'::text[])[1];                       -- eco  (arrays start at 1!)
SELECT '192.168.1.10'::inet << '192.168.1.0/24'::inet;           -- true (is the IP in that subnet?)
```

---

## 9. Casting and validating input

### 9.1 Two ways to write a cast

```sql
SELECT '42'::int;                 -- PostgreSQL shorthand
SELECT CAST('42' AS int);         -- SQL standard
SELECT '2026-12-17'::date + 1;
SELECT 42::text || ' items';
```

### 9.2 A failed cast is an error

```sql
SELECT 'abc'::int;
-- ERROR:  invalid input syntax for type integer: "abc"

SELECT '3.7'::int;     -- ERROR (a text string isn't rounded)
SELECT 3.7::int;       -- 4     (a numeric value IS rounded)
```

### 9.3 Check before you cast (PG 16+)

Useful when cleaning up a messy import:

```sql
SELECT pg_input_is_valid('42',  'integer');   -- true
SELECT pg_input_is_valid('abc', 'integer');   -- false
SELECT pg_input_is_valid('2026-02-30', 'date');  -- false (no Feb 30)

SELECT * FROM pg_input_error_info('99999999999', 'integer');
-- message: value "99999999999" is out of range for type integer
```

---

## 10. ShopNest: type decisions

This is the type plan the next lesson turns into real `CREATE TABLE` statements.

### `customers`
| Column | Type | Why |
|--------|------|-----|
| `id` | `bigint` (identity) | Internal key, small and fast |
| `email` | `text` | Varies in length. Case-insensitive uniqueness comes in Lesson 3.3. |
| `full_name` | `text` | No sensible maximum length for names |
| `phone` | `text` | Not a number: `+`, leading zeros |
| `date_of_birth` | `date` | Only the day matters, no time or time zone |
| `is_active` | `boolean` | `NOT NULL DEFAULT true` |
| `created_at` | `timestamptz` | An exact moment |

### `products`
| Column | Type | Why |
|--------|------|-----|
| `id` | `bigint` (identity) | |
| `sku` | `text` | Letters and dashes |
| `name` | `text` | |
| `description` | `text` | Can be NULL: not every product has one |
| `price` | `numeric(12,2)` | Exact money |
| `stock` | `integer` | You do arithmetic with it, and 2 billion units is plenty |
| `weight_grams` | `integer` | Store the **smallest unit you need** as an integer, rather than kg as a float |
| `is_published` | `boolean` | |
| `created_at`, `updated_at` | `timestamptz` | |

### `orders`
| Column | Type | Why |
|--------|------|-----|
| `id` | `bigint` (identity) | Internal key |
| `public_id` | `uuid` (`uuidv7()`) | Shown to customers and in URLs, can't be guessed |
| `customer_id` | `bigint` | Must match `customers.id` **exactly** |
| `status` | `text` (an enum later) | Lesson 6.3 compares the options |
| `total_amount` | `numeric(12,2)` | |
| `currency` | `char(3)` → better `text` + CHECK | ISO code `'BDT'`, `'USD'`. (Here a fixed length really is the rule, but `text` with a CHECK is still preferred.) |
| `placed_at` | `timestamptz` | |

> 🔑 **A foreign key column must have the same type as the column it points to.** `orders.customer_id bigint` → `customers.id bigint`. Mismatches (`int` → `bigint`) can't use indexes as efficiently and cause confusing bugs.

---

## 11. Quick-reference cheat sheet

```
IDs ................. bigint GENERATED ALWAYS AS IDENTITY   (+ uuid v7 for public IDs)
Money ............... numeric(12,2)   or bigint cents      — NEVER float, avoid money
Counts / quantities . integer
Measurements ........ integer in the smallest unit (grams, cm)  or numeric
Scientific / scores . double precision
Text ................ text   (varchar(n) only if the limit is a real rule; never char(n))
Phone / zip / SKU ... text
Yes/No .............. boolean NOT NULL DEFAULT ...
A moment ............ timestamptz   (store UTC, display in the user's time zone)
A calendar day ...... date
A duration .......... interval
Flexible attributes . jsonb
```

---

## 12. Common mistakes

| ❌ Mistake | ✅ Fix |
|-----------|-------|
| `float` for prices | `numeric(12,2)` |
| `money` type | `numeric` + a currency column |
| `int` for phone numbers or postcodes | `text` |
| `timestamp` for event times | `timestamptz` |
| Times in local server time | Server and database in UTC, convert in the app |
| `varchar(255)` everywhere "because MySQL" | `text`, plus a CHECK if there's a real limit |
| `char(n)` | `text` |
| UUIDs stored as `text` | The `uuid` type |
| FK type different from PK type | Exactly the same type |
| Expecting `7/2 = 3.5` | Cast to numeric: `7::numeric/2` |
| `'03/04/2026'` date input | ISO `2026-03-04` |
| `= NULL` | `IS NULL` |

---

## 13. Exercises

Use a `TEMP` table, or just `SELECT` expressions.

**Q1.** Prove that `real` isn't safe for money: sum `0.1::real` ten times using `generate_series`, and compare with `numeric`.

**Q2.** What does each of these return, and why? Predict first, then run them.
```sql
a) SELECT 10 / 4;
b) SELECT 10 / 4.0;
c) SELECT '12.345'::numeric(10,2);
d) SELECT length('hi'::char(10));
e) SELECT NULL = NULL;
f) SELECT date '2026-03-31' + interval '1 month';
```

**Q3.** A customer in New York (`America/New_York`) places an order at `2026-12-17 20:30` **local time**. Write the SQL that stores it correctly as a `timestamptz`, then show what that moment looks like on a Dhaka clock.

**Q4.** A flash sale runs from `2026-12-20 00:00` to `2026-12-22 23:59:59` Dhaka time. How many hours long is it? (Hint: subtract two `timestamptz` values.)

**Q5.** Pick the best type for each, with a one-line reason:
  a) Product rating average (e.g. 4.37)
  b) Number of product page views (can reach billions)
  c) Bangladeshi NID number
  d) Coupon expiry
  e) Shipping time estimate ("3 to 5 days")
  f) Customer's last login IP address

**Q6.** A supplier CSV has a `qty` column with the values `'12'`, `'7'`, `'N/A'`, `'3.5'`, `''`, `'1000000000000'`. Write one query that shows each value and whether it's a valid `integer`, and the error message if not. (Use `VALUES` and the PG 16+ functions.)

**Q7.** Generate 3 values each with `gen_random_uuid()` and `uuidv7()`, with a short `pg_sleep` between them. What pattern do you notice in the v7 values, and why does it help indexes?

**Q8. (Challenge)** Write a `CREATE TEMP TABLE draft_products` that fixes **every** problem in the junior developer's draft from section 1.

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
SELECT sum(0.1::real)    FROM generate_series(1, 10);   -- 1.0000001  (not exactly 1)
SELECT sum(0.1::numeric) FROM generate_series(1, 10);   -- 1.0        ✅
```
(The exact digits for `real` can vary, but the result is not exactly 1.)

**A2.**
- a) `2`: integer division truncates.
- b) `2.5000000000000000`: one operand is numeric.
- c) `12.35`: rounded to 2 decimal places without warning.
- d) `2`: `length()` ignores the trailing padding (but 10 characters are stored).
- e) `NULL`: unknown compared with unknown is unknown. Use `IS NULL`.
- f) `2026-04-30 00:00:00`: April has no 31st, so PostgreSQL uses the last day of the month.

**A3.**
```sql
-- Interpret the local clock reading in New York's time zone → an exact moment
SELECT '2026-12-17 20:30'::timestamp AT TIME ZONE 'America/New_York';
-- 2026-12-18 01:30:00+00  (stored as UTC; shown here with the session time zone = UTC)

-- What was the Dhaka clock showing at that moment?
SELECT ('2026-12-17 20:30'::timestamp AT TIME ZONE 'America/New_York') AT TIME ZONE 'Asia/Dhaka';
-- 2026-12-18 07:30:00
```
(Equivalent input: `'2026-12-17 20:30 America/New_York'::timestamptz`.)

**A4.**
```sql
SELECT ('2026-12-22 23:59:59'::timestamp AT TIME ZONE 'Asia/Dhaka')
     - ('2026-12-20 00:00:00'::timestamp AT TIME ZONE 'Asia/Dhaka');
-- 2 days 23:59:59
SELECT extract(epoch FROM interval '2 days 23:59:59') / 3600;  -- ≈ 72 hours
```
(Lesson 6.4 shows a cleaner way to store a period: the range type `[start, end)`.)

**A5.**
- a) `numeric(3,2)`: an exact value from 0.00 to 9.99. (`double precision` is acceptable for a value calculated only for display.)
- b) `bigint`: could go beyond the 2.1 billion limit of `int`.
- c) `text`: an identifier, not used in arithmetic, and may have leading zeros.
- d) `timestamptz`: an exact moment. (Use `date` only if "expires at the end of that day in the shop's time zone" is the actual rule.)
- e) `int4range` `'[3,5]'`, or two `int` columns `min_days` and `max_days`. (`interval` describes a single length of time, not a range of possible lengths.)
- f) `inet`: validates the address and supports subnet operators.

**A6.**
```sql
SELECT v,
       pg_input_is_valid(v, 'integer')               AS ok,
       (pg_input_error_info(v, 'integer')).message   AS error
FROM (VALUES ('12'), ('7'), ('N/A'), ('3.5'), (''), ('1000000000000')) AS t(v);
--       v        | ok |                    error
-- 12             | t  |
-- 7              | t  |
-- N/A            | f  | invalid input syntax for type integer: "N/A"
-- 3.5            | f  | invalid input syntax for type integer: "3.5"
--                | f  | invalid input syntax for type integer: ""
-- 1000000000000  | f  | value "1000000000000" is out of range for type integer
```

**A7.**
```sql
SELECT gen_random_uuid(), uuidv7(); SELECT pg_sleep(0.01);
SELECT gen_random_uuid(), uuidv7(); SELECT pg_sleep(0.01);
SELECT gen_random_uuid(), uuidv7();
```
The v7 values **share the same first characters** and **increase** over time, because the first 48 bits are a millisecond timestamp. The v4 values are completely random.
Why it helps: a B-tree index (Lesson 9.1) can add increasing values at the **right-hand end** of the index, keeping recent pages cached and avoiding the page splits and fragmentation that random v4 inserts cause.

**A8.**
```sql
CREATE TEMP TABLE draft_products (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    price           numeric(12,2) NOT NULL,
    stock           integer       NOT NULL DEFAULT 0,
    supplier_phone  text,
    added_at        timestamptz   NOT NULL DEFAULT now()
);
```
`bigint` ID (no overflow), exact `numeric` price, integer `stock` (arithmetic and correct comparisons), `text` phone (keeps `+` and leading zeros), and `timestamptz` (an exact moment).

</details>

---

## Summary

- A type is the **first data-quality rule**. Bad types cause bugs that are expensive to fix later.
- Use **`numeric`** for money and **`bigint`** for IDs. **Never** store money as a `float`, and avoid the `money` type.
- **`text`** is the default for strings. Anything you don't do arithmetic with (phone numbers, postcodes, SKUs) is text.
- **NULL** means unknown. Compare with `IS NULL`, and default to `NOT NULL`.
- **`timestamptz`** stores an exact moment. Keep UTC in the database and convert with `AT TIME ZONE` for display.
- **`uuidv7()`** (PG 18) gives IDs that can't be guessed but still sort well in an index. ShopNest uses bigint internally and uuid publicly.
- Cast with `::`. Check messy input with **`pg_input_is_valid`**.

**Next:** [Lesson 2.2: CREATE, ALTER, DROP TABLE](2_create_alter_drop_table.md). You'll turn this type plan into ShopNest's real `customers` and `products` tables in the `shop` schema.
