# Lesson 5.5: Date & Time Mastery

> **Level:** Intermediate → Advanced · **Time:** about 80 minutes · **Needs:** Lesson 2.1 (date/time types, `timestamptz`, `AT TIME ZONE`), Lessons 4.2 and 5.1 (report grids)

## What you'll learn

1. Why the **same report gives different answers** in different sessions (time zones), and how to make it deterministic
2. **Business days in the business time zone**: `AT TIME ZONE` and `date_trunc(…, 'Asia/Dhaka')`
3. `date_trunc` levels, `extract`, and **`to_char`** for display
4. **`generate_series`** over time, including DST-safe series (PG 16+)
5. Reliable relative ranges: today, last 24 hours, this week, this month
6. Interval arithmetic: month ends, `age`, durations in hours, **DST: `1 day` ≠ `24 hours`**
7. Business rules: stale orders, **delivery estimates that skip weekends**
8. Parsing and building dates safely, and why **time zone abbreviations are dangerous**

> 🔄 **Reset first:** `./seeds/reset.sh`
> This lesson **changes the session time zone on purpose**. Run `SET timezone = 'UTC';` whenever you want to return to the baseline.

---

## 1. The ShopNest problem

ShopNest's business runs on **Dhaka time** (UTC+6, no daylight saving). It now also sells to **New York**. Three reports disagree:

| Who | Their "Dec 1 revenue" | Why |
|-----|-----------------------|-----|
| Developer (server in UTC) | 90.00 | `placed_at::date` in a UTC session |
| New York partner (laptop set to New York) | 101.00 | Same query, New York session |
| Finance (expects Dhaka business days) | ??? | Nobody has written that query yet |

**Nobody's query is wrong**, but they don't say *whose* day they mean. This lesson fixes that, and covers the other date and time tools that reports need.

---

## 2. The root cause: "day" depends on the time zone

`timestamptz` stores an absolute **moment** (Lesson 2.1). A **date**, "Dec 1", only exists **in some time zone**:

```sql
SET timezone = 'UTC';
SELECT id, placed_at,
       placed_at AT TIME ZONE 'Asia/Dhaka'       AS dhaka_local,
       placed_at AT TIME ZONE 'America/New_York' AS ny_local
FROM   orders
WHERE  id IN (1, 4, 11)
ORDER  BY id;
```

```
 id |       placed_at        |     dhaka_local     |      ny_local
----+------------------------+---------------------+---------------------
  1 | 2026-12-01 04:15:00+00 | 2026-12-01 10:15:00 | 2026-11-30 23:15:00    ← Nov 30 in New York!
  4 | 2026-12-02 03:20:00+00 | 2026-12-02 09:20:00 | 2026-12-01 22:20:00
 11 | 2026-12-05 02:40:00+00 | 2026-12-05 08:40:00 | 2026-12-04 21:40:00
```

Now the daily report in two sessions:

```sql
SET timezone = 'UTC';
SELECT placed_at::date AS day, count(*), sum(total_amount)
FROM   orders WHERE status <> 'cancelled' GROUP BY 1 ORDER BY 1;
```

```
    day     | count |  sum
------------+-------+--------
 2026-12-01 |     3 |  90.00
 2026-12-02 |     3 | 131.95
 2026-12-03 |     2 | 151.00
 2026-12-04 |     1 |  49.95
 2026-12-05 |     2 | 110.00
```

```sql
SET timezone = 'America/New_York';
-- exactly the same query
```

```
    day     | count |  sum
------------+-------+--------
 2026-11-30 |     1 |  25.00       ← a day that didn't exist before
 2026-12-01 |     3 | 101.00
 2026-12-02 |     2 |  95.95
 2026-12-03 |     2 | 151.00
 2026-12-04 |     2 | 114.95
 2026-12-05 |     1 |  45.00
```

**Same data, same SQL, different report.** `placed_at::date`, `date_trunc('day', placed_at)` and `extract(hour FROM placed_at)` all quietly use the **session time zone**, which comes from the server config, the database setting (Lesson 1.4), the user's tool, or the app's connection string.

> 🔑 **Rule:** reports must **name the time zone they mean**. Never let a session setting decide what "a day" is.

---

## 3. Making it deterministic

### 3.1 Convert, then take the date

```sql
SET timezone = 'UTC';

SELECT (placed_at AT TIME ZONE 'Asia/Dhaka')::date AS dhaka_day,
       count(*), sum(total_amount)
FROM   orders
WHERE  status <> 'cancelled'
GROUP  BY 1 ORDER BY 1;
```

`timestamptz AT TIME ZONE 'zone'` gives the **local wall-clock time** in that zone (a `timestamp` without time zone). Its `::date` is the local date. The result is the **same in every session**.

### 3.2 `date_trunc` with a time zone (PG 14+)

```sql
SELECT date_trunc('day', placed_at, 'America/New_York') AS ny_day_start, count(*)
FROM   orders WHERE status <> 'cancelled' GROUP BY 1 ORDER BY 1;
```

```
      ny_day_start      | count
------------------------+-------
 2026-11-30 05:00:00+00 |     1        ← "midnight in New York", as a real moment (05:00 UTC)
 2026-12-01 05:00:00+00 |     3
 ...
```

The three-argument `date_trunc` returns a `timestamptz` (a precise moment), which is handy for joining to time ranges. `AT TIME ZONE … ::date` returns a plain date, which is nicer to display. Both ignore the session time zone.

### 3.3 Hour-of-day analysis: a dramatic difference

"When do customers shop?" Morning (< 12), afternoon (12 to 17), evening (17+):

```sql
SELECT CASE WHEN h < 12 THEN 'morning' WHEN h < 17 THEN 'afternoon' ELSE 'evening' END AS part,
       count(*)
FROM  (SELECT extract(hour FROM placed_at AT TIME ZONE 'Asia/Dhaka') AS h FROM orders) x
GROUP  BY 1 ORDER BY min(h);
```

```
   part    | count
-----------+-------
 morning   |     4
 afternoon |     5
 evening   |     3
```

The same query using UTC hours (`extract(hour FROM placed_at)` in a UTC session) says **10 morning, 2 afternoon, 0 evening**. Marketing would schedule campaigns for completely the wrong time of day.

> ✅ **ShopNest convention from here on:** the database and sessions stay in **UTC** (Lesson 1.4). Every report that groups by day, week, month or hour converts **explicitly** with `AT TIME ZONE 'Asia/Dhaka'` (or the customer's own zone).

---

## 4. Truncating, extracting, formatting

### 4.1 `date_trunc` levels

```sql
SELECT ts,
       date_trunc('hour',    ts) AS h,
       date_trunc('day',     ts) AS d,
       date_trunc('week',    ts) AS w,     -- Monday (ISO week)
       date_trunc('month',   ts) AS m,
       date_trunc('quarter', ts) AS q
FROM  (VALUES (timestamptz '2026-12-05 13:20:45+00')) v(ts);
```

```
           ts           |           h            |           d            |           w            |           m            |           q
------------------------+------------------------+------------------------+------------------------+------------------------+------------------------
 2026-12-05 13:20:45+00 | 2026-12-05 13:00:00+00 | 2026-12-05 00:00:00+00 | 2026-11-30 00:00:00+00 | 2026-12-01 00:00:00+00 | 2026-10-01 00:00:00+00
```

`date_trunc` is the key to **"per hour / day / week / month" reports**: group by the truncated value. (Weeks start on **Monday**. If your business week starts on Saturday or Sunday, shift before truncating, as in exercise Q5.)

### 4.2 `extract`: numeric parts

```sql
SELECT d,
       extract(dow    FROM d) AS dow,      -- 0 = Sunday … 6 = Saturday
       extract(isodow FROM d) AS isodow,   -- 1 = Monday … 7 = Sunday
       extract(week   FROM d) AS week,     -- ISO week number
       extract(doy    FROM d) AS doy       -- day of year
FROM  (VALUES (date '2026-12-05'), (date '2026-12-06'), (date '2026-12-07')) v(d);
```

```
     d      | dow | isodow | week | doy
------------+-----+--------+------+-----
 2026-12-05 |   6 |      6 |   49 | 339      (Saturday)
 2026-12-06 |   0 |      7 |   49 | 340      (Sunday: dow 0, isodow 7!)
 2026-12-07 |   1 |      1 |   50 | 341      (Monday: new ISO week)
```

Prefer **`isodow`**, where Monday = 1 and Sunday = 7. It sorts weekdays Monday-first, and Sunday isn't 0.

### 4.3 `to_char`: formatting for humans

```sql
SELECT to_char(placed_at AT TIME ZONE 'Asia/Dhaka', 'DD Mon YYYY, HH12:MI AM') AS receipt_time
FROM   orders WHERE id = 6;
-- 02 Dec 2026, 08:10 PM

SELECT to_char(date '2026-12-05', 'Dy DD Mon YYYY');   -- Sat 05 Dec 2026
SELECT to_char(date '2026-12-05', 'FMDay');            -- Saturday   (FM = no padding)
SELECT to_char(1234.5, 'FM999,990.00');                -- 1,234.50
```

| Pattern | Gives | Pattern | Gives |
|---------|-------|---------|-------|
| `YYYY` | 2026 | `HH24` / `HH12` | 20 / 08 |
| `MM` / `Mon` / `Month` | 12 / Dec / December | `MI` / `SS` | minutes / seconds |
| `DD` | 05 | `AM` | AM/PM |
| `Dy` / `Day` | Sat / Saturday | `ID` | ISO day of week (1 to 7) |
| `FM` prefix | removes padding | `"text"` | literal text |

> 💡 `to_char` returns **text**. Use it only for the **final display**. For grouping and sorting, use `date_trunc` / `extract`, otherwise "Apr" sorts before "Jan".

---

## 5. `generate_series` over time: complete calendars

### 5.1 Every Dhaka day, including days without sales

```sql
WITH days AS (
    SELECT d AS day_start
    FROM   generate_series(timestamptz '2026-12-01 00:00 Asia/Dhaka',
                           timestamptz '2026-12-07 00:00 Asia/Dhaka',
                           interval '1 day',
                           'Asia/Dhaka')                        -- PG 16+: step in Dhaka time
)
SELECT (d.day_start AT TIME ZONE 'Asia/Dhaka')::date AS dhaka_day,
       to_char(d.day_start AT TIME ZONE 'Asia/Dhaka', 'Dy') AS dow,
       count(o.id)                       AS orders,
       coalesce(sum(o.total_amount), 0)  AS revenue
FROM   days d
LEFT   JOIN orders o ON o.placed_at >= d.day_start
                    AND o.placed_at <  d.day_start + interval '1 day'
                    AND o.status <> 'cancelled'
GROUP  BY d.day_start
ORDER  BY d.day_start;
```

```
 dhaka_day  | dow | orders | revenue
------------+-----+--------+---------
 2026-12-01 | Tue |      3 |   90.00
 2026-12-02 | Wed |      3 |  131.95
 2026-12-03 | Thu |      2 |  151.00
 2026-12-04 | Fri |      1 |   49.95
 2026-12-05 | Sat |      2 |  110.00
 2026-12-06 | Sun |      0 |       0      ← zero days are present
 2026-12-07 | Mon |      0 |       0
```

How the pieces fit together:
- `timestamptz '2026-12-01 00:00 Asia/Dhaka'` = **midnight in Dhaka** as a precise moment (18:00 UTC the day before).
- Each grid row is a **half-open range** `[day_start, day_start + 1 day)` (Lesson 2.4), joined to `placed_at` **directly**. No conversion is applied to the `orders` column, so an index on `placed_at` (Lesson 9) can be used.
- The `LEFT JOIN` keeps days with no orders (Lessons 4.2 and 5.1), and the `status` filter is in `ON` (Lesson 4.1).

### 5.2 Why the 4th argument matters: DST (PG 16+)

Dhaka has no daylight saving time, but New York does: clocks go back on **1 Nov 2026**. Midnight-to-midnight series in New York, generated in a **UTC session**:

```sql
SET timezone = 'UTC';

-- without the time zone argument: steps of "1 day" in UTC
SELECT generate_series(timestamptz '2026-10-31 00:00 America/New_York',
                       timestamptz '2026-11-03 00:00 America/New_York', interval '1 day');
-- 2026-10-31 04:00+00, 2026-11-01 04:00+00, 2026-11-02 04:00+00 ❌, 2026-11-03 04:00+00 ❌

-- with it: steps of "1 day" on New York's calendar
SELECT generate_series(timestamptz '2026-10-31 00:00 America/New_York',
                       timestamptz '2026-11-03 00:00 America/New_York', interval '1 day',
                       'America/New_York');
-- 2026-10-31 04:00+00, 2026-11-01 04:00+00, 2026-11-02 05:00+00 ✅, 2026-11-03 05:00+00 ✅
```

After the clocks change, New York midnight is **05:00 UTC**, not 04:00. The first series puts every "day" after Nov 1 **one hour off**, so orders between 23:00 and 00:00 local time land on the wrong day. On PG 13 to 15, generate local dates instead and convert each one: `(d::date)::timestamp AT TIME ZONE 'America/New_York'`.

### 5.3 Hourly grids

```sql
WITH hours AS (
    SELECT h FROM generate_series(timestamptz '2026-12-02 00:00+00',
                                  timestamptz '2026-12-02 23:00+00', interval '1 hour') h
)
SELECT to_char(h, 'HH24:00') AS hour, count(o.id) AS orders
FROM   hours
LEFT   JOIN orders o ON o.placed_at >= h AND o.placed_at < h + interval '1 hour'
GROUP  BY h ORDER BY h;
-- 24 rows; 03:00 → 1, 08:00 → 1, 14:00 → 1, the rest 0
```

---

## 6. Relative ranges: today, last 24h, this week, this month

In a real app you'd use `now()`. In this lesson we fix "now" so the results can be reproduced: **2026-12-05 18:00 UTC**.

```sql
WITH params AS (SELECT timestamptz '2026-12-05 18:00+00' AS now_ts)
SELECT
  (SELECT count(*) FROM orders, params
   WHERE placed_at >= now_ts - interval '24 hours' AND placed_at < now_ts)          AS last_24h,
  (SELECT count(*) FROM orders, params
   WHERE placed_at >= date_trunc('day', now_ts) AND placed_at < now_ts)              AS today_so_far,
  (SELECT count(*) FROM orders, params
   WHERE placed_at >= date_trunc('week', now_ts) AND placed_at < now_ts)             AS this_week,
  (SELECT count(*) FROM orders, params
   WHERE placed_at >= date_trunc('month', now_ts)
     AND placed_at <  date_trunc('month', now_ts) + interval '1 month')              AS this_month;
--  last_24h | today_so_far | this_week | this_month
--         2 |            2 |        12 |         12
```

| Period | Range |
|--------|-------|
| Last 24 hours | `[now − 24h, now)` (a sliding window) |
| Today (so far) | `[date_trunc('day', now), now)` |
| This week | `[date_trunc('week', now), now)` |
| This month | `[date_trunc('month', now), date_trunc('month', now) + 1 month)` |
| Same period last month | `[date_trunc('month', now) − 1 month, now − 1 month)` |

These use `now()`'s **session** time zone for "today" and "this week". For the **Dhaka** business day, use `date_trunc('day', now(), 'Asia/Dhaka')`.

> 🧪 The `params` CTE pattern (or a `$1` parameter from the app) makes time-based queries **testable**. Hard-coded `now()` gives different results every time you run it.

### Stale orders: an operations alert

"Orders still **pending or paid** more than 48 hours after they were placed":

```sql
WITH params AS (SELECT timestamptz '2026-12-05 18:00+00' AS now_ts)
SELECT o.id, o.status,
       round(extract(epoch FROM now_ts - o.placed_at) / 3600) AS hours_waiting
FROM   orders o, params
WHERE  o.status IN ('pending', 'paid')
  AND  o.placed_at < now_ts - interval '48 hours'
ORDER  BY o.placed_at;
--  7 | paid | 61
--  8 | paid | 57
```

---

## 7. Interval arithmetic

### 7.1 Durations in the unit you need

```sql
SELECT ts2 - ts1                               AS diff,      -- interval: 4 days 06:50:00
       age(ts2, ts1)                           AS age,       -- same here; differs over months/years
       extract(epoch FROM ts2 - ts1) / 3600    AS hours,     -- 102.83 (a number)
       date '2026-12-25' - date '2026-12-17'   AS days       -- 8 (integer: date − date)
FROM  (VALUES (timestamptz '2026-12-01 06:30+00', timestamptz '2026-12-05 13:20+00')) v(ts1, ts2);
```

- `timestamptz − timestamptz` → **interval**
- `date − date` → **integer** (days)
- `extract(epoch FROM interval)` → **seconds**, then divide for minutes, hours or days. This is the reliable way to get a number for SLAs and charts.
- `age(a, b)` gives "years, months, days", which is good for ages and tenures (Lesson 2.1).

### 7.2 Months and month ends

```sql
SELECT d,
       d + interval '1 month'                                   AS plus_month,
       (date_trunc('month', d) + interval '1 month - 1 day')::date AS month_end,
       (date_trunc('month', d) + interval '1 month')::date
         - date_trunc('month', d)::date                          AS days_in_month
FROM  (VALUES (date '2026-01-31'), (date '2028-02-10'), (date '2026-12-17')) v(d);
```

```
     d      |     plus_month      | month_end  | days_in_month
------------+---------------------+------------+---------------
 2026-01-31 | 2026-02-28 00:00:00 | 2026-01-31 |            31      ← Jan 31 + 1 month = Feb 28 (clamped)
 2028-02-10 | 2028-03-10 00:00:00 | 2028-02-29 |            29      ← a leap year
 2026-12-17 | 2027-01-17 00:00:00 | 2026-12-31 |            31
```

> ⚠️ `+ interval '1 month'` **clamps** to the month end: Jan 31 → Feb 28 → (+1 month) **Mar 28**, not Mar 31. For monthly billing on "the last day of the month", calculate from the **start** of the month (`date_trunc('month', …) + interval '1 month - 1 day'`) instead of chaining additions.

### 7.3 ⚠️ DST: `1 day` is not always `24 hours`

```sql
SET timezone = 'America/New_York';
SELECT timestamptz '2026-10-31 12:00' + interval '1 day'    AS plus_1_day,
       timestamptz '2026-10-31 12:00' + interval '24 hours' AS plus_24_hours;
```

```
       plus_1_day       |     plus_24_hours
------------------------+------------------------
 2026-11-01 12:00:00-05 | 2026-11-01 11:00:00-05     ← different!
```

```sql
SELECT timestamptz '2026-11-02 00:00' - timestamptz '2026-11-01 00:00';
-- 1 day 01:00:00          ← Nov 1, 2026 was 25 hours long in New York
SET timezone = 'UTC';
```

| Use | When |
|-----|------|
| `interval '1 day'` | "Same clock time tomorrow": daily reminders, store opening times, subscriptions |
| `interval '24 hours'` | "Exactly 86,400 seconds later": token expiry, SLAs, rate limits |

Day and month intervals follow the **session time zone's** calendar, while hours are always exact. In a UTC session, "1 day" is always 24 hours, which is one more reason to state the zone when the local calendar matters.

---

## 8. Business-day calculations

**Delivery estimate:** "3 business days after the order". In Bangladesh the weekend is **Friday and Saturday** (isodow 5 and 6):

```sql
SELECT o.id,
       (o.placed_at AT TIME ZONE 'Asia/Dhaka')::date AS ordered,
       (SELECT d::date
        FROM   generate_series((o.placed_at AT TIME ZONE 'Asia/Dhaka')::date + 1,
                               (o.placed_at AT TIME ZONE 'Asia/Dhaka')::date + 14,
                               interval '1 day') d
        WHERE  extract(isodow FROM d) NOT IN (5, 6)      -- skip Fri, Sat
        ORDER  BY d
        OFFSET 2 LIMIT 1)                                 -- the 3rd business day
       AS estimated_delivery
FROM   orders o
WHERE  o.id IN (7, 9, 12)
ORDER  BY o.id;
```

```
 id |  ordered   | estimated_delivery
----+------------+--------------------
  7 | 2026-12-03 | 2026-12-08        Thu → (Fri, Sat skipped) Sun 6, Mon 7, Tue 8
  9 | 2026-12-04 | 2026-12-08        Fri → (Sat skipped) Sun, Mon, Tue
 12 | 2026-12-05 | 2026-12-08        Sat → Sun, Mon, Tue
```

The idea: **generate candidate days, filter out non-working days, pick the Nth**. In production you'd also exclude **public holidays**, kept in a `holidays (day date PRIMARY KEY)` table and removed with `AND NOT EXISTS (SELECT 1 FROM holidays h WHERE h.day = d::date)`.

---

## 9. Building, parsing and the abbreviation trap

### 9.1 Building values from parts

```sql
SELECT make_date(2026, 12, 25),                                    -- 2026-12-25
       make_timestamptz(2026, 12, 25, 9, 0, 0, 'Asia/Dhaka'),       -- 2026-12-25 03:00:00+00
       to_timestamp(1796515200);                                    -- Unix epoch → 2026-12-06 00:00:00+00
```

`make_*` functions are safer than building strings with `||`.

### 9.2 Parsing non-ISO text

```sql
SELECT to_date('05/12/2026', 'DD/MM/YYYY');        -- 2026-12-05 (explicit format: no ambiguity)
```

`to_timestamp(text, format)` returns a `timestamptz` **interpreted in the session time zone**. To parse a local Dhaka time **independently of the session**:

```sql
SELECT to_timestamp('25/12/2026 18:30', 'DD/MM/YYYY HH24:MI')::timestamp AT TIME ZONE 'Asia/Dhaka';
-- 2026-12-25 12:30:00+00   (the same moment, whatever the session's time zone)
```

`::timestamp` strips the session's interpretation back to plain wall-clock time, and `AT TIME ZONE 'Asia/Dhaka'` attaches the zone you actually mean. Without it, a New York session would store **18:30 New York** time, 11 hours away from what the user meant.

### 9.3 ⚠️ Never use time zone abbreviations

```sql
SELECT timestamptz '2026-12-05 10:00 Asia/Dhaka' AS full_name,
       timestamptz '2026-12-05 10:00+06'         AS offset,
       timestamptz '2026-12-05 10:00 BST'        AS abbreviation;
```

```
       full_name        |         offset         |      abbreviation
------------------------+------------------------+------------------------
 2026-12-05 04:00:00+00 | 2026-12-05 04:00:00+00 | 2026-12-05 09:00:00+00    ← 5 hours off!
```

In Bangladesh, "BST" means **Bangladesh Standard Time (+06)**. PostgreSQL reads `BST` as **British Summer Time (+01)**. Abbreviations are ambiguous (`IST` = India, Israel or Ireland; `CST` = US Central or China), and they **don't follow daylight saving rules**.

| Write | Example | Verdict |
|-------|---------|---------|
| IANA zone name | `Asia/Dhaka`, `America/New_York` | ✅ Always |
| Numeric offset | `+06`, `-05` | ⚠️ OK for a one-off moment, but ignores DST |
| Abbreviation | `BST`, `IST`, `EST` | ❌ Never |

---

## 10. Common mistakes

| ❌ Mistake | ✅ Fix |
|-----------|-------|
| `placed_at::date` in reports | `(placed_at AT TIME ZONE 'Asia/Dhaka')::date` |
| `date_trunc('day', placed_at)` relying on the session | `date_trunc('day', placed_at, 'Asia/Dhaka')` (PG 14+) |
| `extract(hour …)` on UTC values for customer behaviour | Convert to the customer's or business's zone first |
| `WHERE placed_at::date = …` | Half-open range on the raw column (index-friendly) |
| Report missing days with no sales | `generate_series` grid + `LEFT JOIN` |
| Daily series across DST without the zone argument | `generate_series(…, '1 day', 'America/New_York')` (PG 16+) |
| `to_char` values used for sorting or grouping | Group by `date_trunc`/`extract`, format at the end |
| Chained `+ 1 month` for month ends | Calculate from `date_trunc('month', …)` |
| `'1 day'` and `'24 hours'` used as if identical | Calendar day vs exact duration |
| `now()` hard-coded in tests | A parameter or a `params` CTE |
| Time zone abbreviations (`BST`, `IST`) | IANA names (`Asia/Dhaka`) |
| `dow` with Sunday = 0 for Monday-first reports | `isodow` (Monday = 1) |

---

## 11. Exercises

Reset first, and `SET timezone = 'UTC';`.

**Q1.** Show every order with its total and a receipt-style timestamp in **Dhaka** local time, formatted like `02 Dec 2026, 08:10 PM`. Make sure the output doesn't change if you `SET timezone = 'America/New_York'` and run it again.

**Q2.** Build the **Dhaka-day** revenue report for **Dec 1 to 7** (7 rows, zero days included, with weekday names), without relying on the session time zone.

**Q3.** Using `AT TIME ZONE`, show the **New York** daily report. Which order moves to **Nov 30**, and why?

**Q4.** Count orders by **part of day** in Dhaka time (morning < 12, afternoon < 17, evening). Then do the same in UTC and compare.

**Q5.** Revenue by **weekday** in Dhaka time, ordered **Monday first**. Then answer: how would you make weeks start on **Saturday** (the Bangladeshi work week) with `date_trunc('week', …)`?

**Q6.** With "now" = `2026-12-05 18:00 UTC`, list pending or paid orders waiting **more than 48 hours**, with the number of hours waited.

**Q7.** List the **last day of every month of 2027** using `generate_series`. How many days does February have?

**Q8.** In a New York session, show the difference between `+ interval '1 day'` and `+ interval '24 hours'` starting from `2026-10-31 12:00`. Which one would you use for (a) a daily "your order is ready" reminder at 9 AM, (b) a password-reset link valid for 24 hours?

**Q9.** A Dhaka user types `25/12/2026 18:30`. Write SQL that stores the correct moment **whatever the session's time zone is**, and show it in UTC.

**Q10. (Thinking)** (a) Why is `timestamptz '… BST'` dangerous for a Bangladeshi business? (b) Why should "what is a business day" never depend on the session's `timezone` setting?

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
SELECT id, total_amount,
       to_char(placed_at AT TIME ZONE 'Asia/Dhaka', 'DD Mon YYYY, HH12:MI AM') AS placed_dhaka
FROM   orders ORDER BY id;
-- 1  | 25.00 | 01 Dec 2026, 10:15 AM
-- 6  | 59.96 | 02 Dec 2026, 08:10 PM
-- 12 | 45.00 | 05 Dec 2026, 07:20 PM   …
```
`AT TIME ZONE 'Asia/Dhaka'` names the zone explicitly, so the session setting doesn't matter.

**A2.**
```sql
WITH days AS (
    SELECT d AS day_start
    FROM   generate_series(timestamptz '2026-12-01 00:00 Asia/Dhaka',
                           timestamptz '2026-12-07 00:00 Asia/Dhaka',
                           interval '1 day', 'Asia/Dhaka') d
)
SELECT (d.day_start AT TIME ZONE 'Asia/Dhaka')::date      AS dhaka_day,
       to_char(d.day_start AT TIME ZONE 'Asia/Dhaka', 'Dy') AS dow,
       count(o.id)                                         AS orders,
       coalesce(sum(o.total_amount), 0)                    AS revenue
FROM   days d
LEFT   JOIN orders o ON o.placed_at >= d.day_start
                    AND o.placed_at <  d.day_start + interval '1 day'
                    AND o.status <> 'cancelled'
GROUP  BY d.day_start
ORDER  BY d.day_start;
-- Tue 3 90.00 | Wed 3 131.95 | Thu 2 151.00 | Fri 1 49.95 | Sat 2 110.00 | Sun 0 0 | Mon 0 0
```
(On PG 13 to 15, drop the 4th argument. Dhaka has no DST, so `'1 day'` steps are always 24 hours.)

**A3.**
```sql
SELECT (placed_at AT TIME ZONE 'America/New_York')::date AS ny_day, count(*), sum(total_amount)
FROM   orders WHERE status <> 'cancelled'
GROUP  BY 1 ORDER BY 1;
-- 2026-11-30 | 1 | 25.00   ← order 1
```
Order 1 was placed at **04:15 UTC on Dec 1**, which is **23:15 on Nov 30** in New York (UTC−5).

**A4.**
```sql
SELECT CASE WHEN h < 12 THEN 'morning' WHEN h < 17 THEN 'afternoon' ELSE 'evening' END AS part,
       count(*)
FROM  (SELECT extract(hour FROM placed_at AT TIME ZONE 'Asia/Dhaka') AS h FROM orders) x
GROUP  BY 1 ORDER BY min(h);
-- Dhaka:  morning 4 | afternoon 5 | evening 3
-- UTC (replace with extract(hour FROM placed_at) in a UTC session): morning 10 | afternoon 2
```

**A5.**
```sql
SELECT extract(isodow FROM placed_at AT TIME ZONE 'Asia/Dhaka')::int AS iso,
       to_char(placed_at AT TIME ZONE 'Asia/Dhaka', 'FMDay')          AS weekday,
       count(*), sum(total_amount)
FROM   orders WHERE status <> 'cancelled'
GROUP  BY 1, 2 ORDER BY 1;
-- 2 Tuesday 3 90.00 | 3 Wednesday 3 131.95 | 4 Thursday 2 151.00 | 5 Friday 1 49.95 | 6 Saturday 2 110.00
```
**Saturday-start weeks:** `date_trunc('week', …)` always returns Monday. Shift forward two days, truncate, then shift back:
```sql
(date_trunc('week', local_ts + interval '2 days') - interval '2 days')::date
-- Saturday Dec 5 + 2 days = Monday Dec 7 → week starts Dec 7 → − 2 days = Saturday Dec 5 ✅
```

**A6.**
```sql
WITH params AS (SELECT timestamptz '2026-12-05 18:00+00' AS now_ts)
SELECT o.id, o.status, round(extract(epoch FROM now_ts - o.placed_at) / 3600) AS hours_waiting
FROM   orders o, params
WHERE  o.status IN ('pending', 'paid')
  AND  o.placed_at < now_ts - interval '48 hours'
ORDER  BY o.placed_at;
--  7 | paid | 61
--  8 | paid | 57
```
(Order 9 is pending but has only waited 35 hours.)

**A7.**
```sql
SELECT to_char(m, 'Mon YYYY')                    AS month,
       (m + interval '1 month - 1 day')::date    AS last_day
FROM   generate_series(date '2027-01-01', date '2027-12-01', interval '1 month') m;
-- Jan 2027 2027-01-31 | Feb 2027 2027-02-28 | Mar 2027 2027-03-31 | …
```
February 2027 has **28** days (2027 isn't a leap year).

**A8.**
```sql
SET timezone = 'America/New_York';
SELECT timestamptz '2026-10-31 12:00' + interval '1 day'    AS plus_1_day,      -- 2026-11-01 12:00-05
       timestamptz '2026-10-31 12:00' + interval '24 hours' AS plus_24_hours;   -- 2026-11-01 11:00-05
SET timezone = 'UTC';
```
(a) The 9 AM reminder: **`'1 day'`**, so it stays at 9 AM local time across the clock change.
(b) The reset link: **`'24 hours'`**, an exact security window, whatever the clocks do.

**A9.**
```sql
SELECT to_timestamp('25/12/2026 18:30', 'DD/MM/YYYY HH24:MI')::timestamp AT TIME ZONE 'Asia/Dhaka' AS stored;
-- 2026-12-25 12:30:00+00    (in a New York session it displays as 2026-12-25 07:30:00-05: the same moment)
```
Just `to_timestamp(…)` on its own would mean "18:30 **in the session's zone**", which is a different moment in every session.

**A10.**
(a) PostgreSQL interprets `BST` as **British Summer Time (UTC+1)**, but Bangladeshi users mean **Bangladesh Standard Time (UTC+6)**. Every value would be stored **5 hours off**, without any error. Abbreviations are ambiguous and ignore DST. Use `Asia/Dhaka`.
(b) The session time zone depends on whoever connects: a developer's laptop, a BI tool, a cron job on a server in another region, a cloud console. A business day is a **business rule** ("ShopNest's day runs midnight to midnight in Dhaka"), so it must be written into the query (`AT TIME ZONE 'Asia/Dhaka'`), not left to the connection. Otherwise the same report gives different totals to different people, which is the New York vs UTC problem from section 2.

</details>

---

## Summary

- `timestamptz` is a moment, while a **date** or **hour** only exists in a time zone. `::date`, `date_trunc` and `extract` use the **session** zone by default.
- **Name the zone in every report:** `(ts AT TIME ZONE 'Asia/Dhaka')::date`, `date_trunc('day', ts, 'Asia/Dhaka')` (PG 14+). ShopNest: store UTC, report in Dhaka time.
- `date_trunc` for grouping, `extract` (**`isodow`**, `epoch`) for numbers, `to_char` **only for display**.
- **Calendars:** `generate_series` of half-open `[start, start + 1 day)` ranges, LEFT JOINed to raw `timestamptz` columns. Across DST, pass the time zone argument (PG 16+).
- **Relative ranges** use `date_trunc(…, now)` bounds. Fix "now" with a parameter for testability.
- **Intervals:** `epoch` for numeric durations, month arithmetic clamps, and **`'1 day'` ≠ `'24 hours'`** across DST.
- **Business days:** generate days, filter weekends (Fri/Sat in Bangladesh) and holidays, pick the Nth.
- Parse with explicit formats and **attach the intended zone**. **Never use abbreviations** like `BST`.

**Next:** [Lesson 5.6: Strings & Regex](6_string_and_regex.md). Cleaning messy data with string functions and regular expressions: normalizing phone numbers, extracting parts of SKUs, splitting and joining text, and pattern-based validation.
