# Lesson 10.3: Statistics & the Query Planner

> **Level:** Advanced · **Time:** about 90 minutes · **Needs:** Lessons 10.1–10.2 (`EXPLAIN ANALYZE`, scan and join strategies)

## What you'll learn

1. What **`ANALYZE`** stores in **`pg_stats`**: null fraction, distinct values, most common values, histogram, correlation, from a random sample of 30,000 rows
2. How the planner turns those into row estimates, **computed by hand**: 7,485 cancelled orders, 15 orders per customer, 14,329 orders under 36.25, and the default guesses (0.5 %, 33 %) for expressions it can't see into
3. **Stale and missing statistics**: 30,000 new orders estimated at **18 rows** until the next `ANALYZE`, and a never-analyzed table guessed at 114,048 rows
4. **Correlated columns** and `CREATE STATISTICS`: an impossible combination estimated at 30 rows and a real one at 30 instead of 300, a `GROUP BY` at 750 groups instead of 350, and which kind of extended statistics fixes which
5. **Expression statistics**: Lesson 10.1's `date_trunc` estimate from **750 to 22,320**, exactly right
6. What statistics **can't** fix (estimates across joins) and what to do instead
7. **Cost settings**: `random_page_cost = 1.1` turned Lesson 10.1's 18.5 ms Hash Join into a **0.69 ms** Nested Loop and halved the VIP report, and `effective_cache_size` moved the switch point from 5,000 to 500 customers

> 🔄 Uses `lab.opt_customers` and `lab.opt_orders` from Lesson 10.1 (without Lesson 10.2's two extra indexes). Every statistics object and setting this lesson creates is removed again in section 10.

All output is from PostgreSQL 18.7 with default settings. `ANALYZE` reads a **random sample**, so your statistics, and the estimates computed from them, will differ a little from these (section 2.2). Actual row counts don't.

---

## 0. Setup

Start from Lesson 10.1's tables. If Lesson 10.2's indexes are still there, drop them, and make sure the statistics are current:

```sql
DROP INDEX IF EXISTS lab.opt_orders_total_idx, lab.opt_orders_placed_idx;
ANALYZE lab.opt_customers, lab.opt_orders;
```

---

## 1. The ShopNest problem

Lessons 10.1 and 10.2 left a list of plans that went wrong:

| Plan | Estimated | Actual | Lesson |
|---|---:|---:|---|
| Orders in March, written with `date_trunc` | 750 | 22,320 | 10.1, §8.1 |
| Customers with a cancelled order (`EXISTS`) | 7,716 | 500 | 10.2, §3.6 |
| VIP orders not cancelled (a join) | 14,234 | 13,500 | 10.1, §4.2 |
| `c.id <= 100` join: Hash Join chosen, **18.5 ms**, over a 1.1 ms Nested Loop | exact | exact | 10.1, §8.2 |

The first three are **wrong row estimates**: the planner had the wrong idea of how many rows a step returns. The last one had exact estimates and still chose badly: its **costs** were wrong. Both come from information you can inspect and change. The row estimates come from the statistics `ANALYZE` collects, sections 2 to 8; the costs come from a handful of settings, section 9.

---

## 2. What `ANALYZE` collects

### 2.1 `pg_stats`

`ANALYZE` reads a sample of each table and stores a summary of every column. The `pg_stats` view shows it readably:

```sql
SELECT attname, null_frac, n_distinct, most_common_vals, most_common_freqs,
       (histogram_bounds::text::text[])[1:4] AS histogram_start, correlation
FROM   pg_stats
WHERE  schemaname = 'lab' AND tablename = 'opt_orders'
ORDER  BY attname;
```

```
-[ RECORD 1 ]-----+---------------------------------------------------------
attname           | customer_id
null_frac         | 0
n_distinct        | 10005
most_common_vals  | {792,8172,526,2045,8028,8968}
most_common_freqs | {0.00033333333,0.00033333333,0.0003,0.0003,0.0003,0.0003}
histogram_start   | {1,100,210,310}
correlation       | 0.06641053
-[ RECORD 2 ]-----+---------------------------------------------------------
attname           | id
n_distinct        | -1
histogram_start   | {7,1590,3095,4682}
correlation       | 1
-[ RECORD 3 ]-----+---------------------------------------------------------
attname           | placed_at
n_distinct        | -1
histogram_start   | {"2026-01-01 00:14:00+00","2026-01-03 05:00:00+00",...}
correlation       | 1
-[ RECORD 4 ]-----+---------------------------------------------------------
attname           | status
null_frac         | 0
n_distinct        | 3
most_common_vals  | {delivered,paid,cancelled}
most_common_freqs | {0.80123335,0.14886667,0.0499}
histogram_start   |
correlation       | 0.6660287
-[ RECORD 5 ]-----+---------------------------------------------------------
attname           | total_amount
n_distinct        | 250
most_common_vals  | {84.70}
most_common_freqs | {0.004766667}
histogram_start   | {15.00,16.70,19.25,20.95}
correlation       | 0.0030012552
```

| Field | Meaning |
|---|---|
| `null_frac` | Fraction of rows where the column is `NULL` |
| `n_distinct` | Number of distinct values. **Negative** means a fraction of the row count: `-1` is "every row different", `-0.5` "half as many values as rows", which stays right as the table grows |
| `most_common_vals` / `most_common_freqs` | The **MCV list**: values clearly more frequent than average, with their share of rows. At most `default_statistics_target` (100) of them |
| `histogram_bounds` | For the values *not* in the MCV list: 101 boundaries that split them into 100 buckets with the same number of rows each |
| `correlation` | How well the column's order matches the rows' physical order (Lesson 10.2, section 2.2) |
| `avg_width` | Average size in bytes: the plans' `width` |

Each column gets what fits it. `status` has 3 values, all in the MCV list, so it needs no histogram. `placed_at` and `id` are unique: no value is common, only a histogram. `total_amount` has 250 equally frequent values; one, `84.70`, happened to be over-represented in the sample and made the MCV list. `customer_id` has 10,000 equally frequent values, and the six in its MCV list are sampling noise too (the next `ANALYZE` lists different ones).

Besides the per-column statistics, `pg_class` holds the table's size at the last `ANALYZE` or `VACUUM`: `relpages = 1375`, `reltuples = 150000`. Section 4 shows why both matter.

### 2.2 A sample, not the table

```sql
ANALYZE (VERBOSE) lab.opt_orders;
```

```
INFO:  analyzing "lab.opt_orders"
INFO:  "opt_orders": scanned 1375 of 1375 pages, containing 150000 live rows and 0 dead rows; 30000 rows in sample, 150000 estimated total rows
```

`ANALYZE` takes **300 × `default_statistics_target`** rows: 30,000 here, whatever the table's size. On this table that's a fifth of the rows; on a table of 100 million it's 0.03 %, and ANALYZE still takes about the same time. The sample is random, so every run gives slightly different statistics. Two runs in a row:

```
 most_common_vals for customer_id         | n_distinct
------------------------------------------+------------
 {9579,97,945,6025,7582,9902}             |      10023
 {7507,1207,1994,2466,2817,...,9489}      |      10039
```

and `status`'s frequencies became `{0.8010333,0.14926666,0.0497}`. A plan can therefore change after an `ANALYZE` without any change to the data, when two plans were close in cost. Usually the estimates move by a few percent and nothing else happens.

---

## 3. From statistics to row estimates

For each condition, the planner computes a **selectivity**: the fraction of rows it expects to pass. Estimated rows = `reltuples` × selectivity. Every estimate below is from plain `EXPLAIN` and can be recomputed from section 2.1's numbers.

### 3.1 Equality

**A value in the MCV list:** its frequency.

```
EXPLAIN SELECT * FROM lab.opt_orders WHERE status = 'cancelled';
 Seq Scan on opt_orders  (cost=0.00..3250.00 rows=7485 width=39)
```

0.0499 × 150,000 = **7,485**. (Actual: 7,500.)

**A value not in the MCV list:** the rows not covered by the MCV list, shared equally among the remaining distinct values.

```
EXPLAIN SELECT * FROM lab.opt_orders WHERE total_amount = 100.00;
 Seq Scan on opt_orders  (cost=0.00..3250.00 rows=600 width=39)
```

(1 − 0.004767) ÷ (250 − 1) × 150,000 = **600**. For `customer_id = 42`: (1 − 0.0019) ÷ (10,005 − 6) × 150,000 = **15**. Both exact, because the data really is uniform. For `total_amount = 84.70`, the MCV that sampling made look popular, the estimate is 0.004767 × 150,000 = **715**, though only 600 orders have it: the MCV list is only as good as the sample.

**A value that doesn't occur:** `status = 'refunded'` isn't in the MCV list, and the list covers all 3 distinct values, so nothing is left for it: the estimate is **1**. (The planner never estimates 0 rows, since a plan built for "no rows at all" could be disastrous if one turned up.)

### 3.2 Combinations of values

`<>` is 1 minus the equality: `status <> 'cancelled'` → (1 − 0.0499) × 150,000 = **142,515**. `IN` adds up: `status IN ('paid', 'cancelled')` → (0.1489 + 0.0499) × 150,000 ≈ **29,800**.

### 3.3 Ranges: the histogram

```
EXPLAIN SELECT * FROM lab.opt_orders WHERE total_amount < 36.25;
 Seq Scan on opt_orders  (cost=0.00..3250.00 rows=14329 width=39)
```

The first boundaries of the histogram:

```
{15.00,16.70,19.25,20.95,22.65,25.20,26.90,29.45,31.15,33.70,36.25,37.95,...}
```

36.25 is the 11th boundary, so 10 of the 100 buckets lie below it: 10 % of the rows outside the MCV list, 0.1 × (1 − 0.004767) × 150,000 = 14,929. Because the operator is `<`, not `<=`, the planner subtracts the rows equal to 36.25 (the 600 of section 3.1): **14,329**. A value between two boundaries is placed in its bucket by linear interpolation, which is why range estimates on `placed_at` were good in Lesson 10.1 (22,675 for 22,320).

### 3.4 Expressions it can't see into

The statistics describe **columns**. Wrap a column in an expression, and the planner has nothing to look up. It falls back to fixed guesses:

```
EXPLAIN SELECT * FROM lab.opt_orders WHERE total_amount + 0 = 100;
 Seq Scan on opt_orders  (cost=0.00..3625.00 rows=750 width=39)

EXPLAIN SELECT * FROM lab.opt_orders WHERE total_amount + 0 > 200;
 Seq Scan on opt_orders  (cost=0.00..3625.00 rows=50000 width=39)
```

**0.5 %** for equality, **33 %** for a range, whatever the expression. Lesson 10.1's `date_trunc('month', placed_at …) = '2026-03-01'` got the 0.5 % guess: 750. Section 6 gives the planner statistics on the expression.

### 3.5 Several conditions: multiply

For `a AND b`, the planner multiplies the selectivities, as if the columns were **independent**:

```sql
EXPLAIN (ANALYZE, TIMING OFF) SELECT * FROM lab.opt_orders WHERE status = 'cancelled' AND total_amount = 53.25;
EXPLAIN (ANALYZE, TIMING OFF) SELECT * FROM lab.opt_orders WHERE status = 'cancelled' AND total_amount = 100.00;
```

```
 Seq Scan on opt_orders  (cost=0.00..3625.00 rows=30 width=39) (actual rows=300.00 loops=1)
 Seq Scan on opt_orders  (cost=0.00..3625.00 rows=30 width=39) (actual rows=0.00 loops=1)
```

0.05 × 0.004 × 150,000 = **30** for both. Wrong both ways, 10 times too low and 30 rows too high, because in this data the two columns aren't independent: both are computed from the same row number (`status` from `g % 100`, `total_amount` from `g % 250`), and those share `g % 50`. Cancelled orders only ever have 25 of the 250 amounts, half of the orders at 53.25 are cancelled, none at 100.00. Real data is full of such dependencies: city and postal code, product category and material, order status and `shipped_at`. Section 5 handles them.

---

## 4. Stale and missing statistics

### 4.1 New data after the last `ANALYZE`

Statistics describe the table as it was at the last `ANALYZE`. Switch autovacuum off for the table (so it doesn't analyze behind our back) and add 30,000 orders for August:

```sql
ALTER TABLE lab.opt_orders SET (autovacuum_enabled = off);

INSERT INTO lab.opt_orders (customer_id, status, total_amount, placed_at)
SELECT 1 + (g % 10000), 'paid', 50.00, timestamptz '2026-08-01 00:00+00' + (g * interval '1 minute')
FROM   generate_series(1, 30000) g;
```

```sql
EXPLAIN (ANALYZE, TIMING OFF) SELECT count(*) FROM lab.opt_orders;
EXPLAIN (ANALYZE, TIMING OFF) SELECT * FROM lab.opt_orders WHERE status = 'paid';
EXPLAIN (ANALYZE, TIMING OFF) SELECT * FROM lab.opt_orders WHERE placed_at >= '2026-08-01';
```

```
   ->  Seq Scan on opt_orders  (cost=0.00..3397.73 rows=177273 width=0) (actual rows=180000.00 loops=1)
 Seq Scan on opt_orders  (cost=0.00..3840.91 rows=26591 width=39) (actual rows=52500.00 loops=1)
 Seq Scan on opt_orders  (cost=0.00..3840.91 rows=18 width=39) (actual rows=30000.00 loops=1)
```

Three different kinds of error:

- **The row count is nearly right** (177,273 for 180,000). The planner doesn't trust `reltuples` blindly: it checks the table's current size on disk, 1,625 pages, and scales: 150,000 rows ÷ 1,375 pages × 1,625 pages = 177,273.
- **The frequencies are old**: 14.9 % of 177,273 orders are `paid`, says the MCV list; in fact 52,500 are.
- **The new values are invisible**: August is past the histogram's last boundary (28 July), so the planner sees almost nothing there: **18 rows for 30,000**. That's the classic problem of "today's data", the rows most queries ask about, and a Nested Loop planned for 18 rows that gets 30,000 (Lesson 10.2, exercise Q6).

An index on the column softens the last one. With an index on `placed_at`, the planner reads the column's real current maximum from the index when a value falls outside the histogram:

```
 Index Scan using opt_orders_placed_idx on opt_orders  (cost=0.42..56.74 rows=1390 width=39) (actual rows=30000.00 loops=1)
```

1,390: better, still 20 times too low. Only `ANALYZE` fixes it:

```sql
ANALYZE lab.opt_orders;
```

```
 Seq Scan on opt_orders  (cost=0.00..3875.00 rows=52500 width=38) (actual rows=52500.00 loops=1)      -- status = 'paid'
 Seq Scan on opt_orders  (cost=0.00..3875.00 rows=29082 width=38) (actual rows=30000.00 loops=1)      -- August
```

Normally **autovacuum** runs `ANALYZE` for you, once the number of rows inserted, updated or deleted since the last one exceeds

```
autovacuum_analyze_threshold + autovacuum_analyze_scale_factor × reltuples  =  50 + 0.1 × 150,000  =  15,050
```

Our 30,000 inserts pass that, and autovacuum would have analyzed the table within a minute (`autovacuum_naptime`). For a table of 100 million rows, it takes 10 million changes, which can be weeks of "today's data" the histogram doesn't know about. Lesson 11.6 lowers the scale factor for large tables. And after a bulk load, **run `ANALYZE` yourself** at the end of the job: the queries right after it shouldn't wait for autovacuum.

Undo the experiment by recreating the tables (Lesson 10.1, section 0), which also turns autovacuum back on.

### 4.2 A table that was never analyzed

```sql
CREATE TABLE lab.opt_orders_copy AS SELECT * FROM lab.opt_orders;

SELECT relpages, reltuples FROM pg_class WHERE oid = 'lab.opt_orders_copy'::regclass;
EXPLAIN SELECT * FROM lab.opt_orders_copy;
EXPLAIN SELECT * FROM lab.opt_orders_copy WHERE status = 'cancelled';
```

```
 relpages | reltuples
----------+-----------
        0 |        -1

 Seq Scan on opt_orders_copy  (cost=0.00..2548.48 rows=114048 width=72)
 Seq Scan on opt_orders_copy  (cost=0.00..2833.60 rows=570 width=72)
```

`reltuples = -1` means "never analyzed or vacuumed". The planner then guesses the row count from the file size and a guessed row width (72 bytes instead of 39), and uses the 0.5 % default for every equality: 570 cancelled orders instead of 7,500. The same happens after `pg_restore`, since `pg_dump` leaves statistics out unless you add `--statistics` (new in PostgreSQL 18; Lesson 14.1), and to tables created by a migration and filled in the same job. Autovacuum catches up within minutes, but the first queries plan blind. Drop the copy:

```sql
DROP TABLE lab.opt_orders_copy;
```

---

## 5. Correlated columns: `CREATE STATISTICS`

Per-column statistics can't describe how two columns relate. **Extended statistics** can. Create them on `status` and `total_amount`, then `ANALYZE` (a new statistics object is empty until the next `ANALYZE`):

```sql
CREATE STATISTICS lab.opt_orders_status_amount (dependencies, ndistinct, mcv)
    ON status, total_amount FROM lab.opt_orders;
ANALYZE lab.opt_orders;
```

There are three kinds; you can name the ones you want, or leave the list out to get all three.

### 5.1 `ndistinct`: how many groups

Before:

```
 HashAggregate  (cost=4000.00..4007.50 rows=750 width=23) (actual rows=350.00 loops=1)
   Group Key: status, total_amount
```

After:

```
 HashAggregate  (cost=4000.00..4003.50 rows=350 width=23) (actual rows=350.00 loops=1)
   Group Key: status, total_amount
```

Without it, the planner multiplied 3 statuses by 250 amounts. `ndistinct` records the number of distinct **combinations**, 350, and the `GROUP BY` estimate is exact. On `(customer_id, status)` it corrected a `GROUP BY` estimate from 15,000 to 9,977, for 10,000 actual groups. Group counts decide whether a `HashAggregate` fits in memory and how many rows the next step receives.

`pg_stats_ext` shows what was collected:

```sql
SELECT statistics_name, n_distinct, dependencies FROM pg_stats_ext
WHERE  statistics_name = 'opt_orders_status_amount';
```

```
     statistics_name      |  n_distinct   |     dependencies
--------------------------+---------------+----------------------
 opt_orders_status_amount | {"3, 4": 350} | {"4 => 3": 0.600633}
```

(`3` and `4` are the columns' positions in the table: `status` and `total_amount`.)

### 5.2 `dependencies`: one column predicts another

`{"4 => 3": 0.600633}` reads: "knowing `total_amount` determines `status` in 60 % of the rows". With **only** dependency statistics, the two `AND` queries of section 3.5 become:

```
 Seq Scan on opt_orders  (cost=0.00..3625.00 rows=372 width=39) (actual rows=300.00 loops=1)     -- 53.25
 Seq Scan on opt_orders  (cost=0.00..3625.00 rows=372 width=39) (actual rows=0.00 loops=1)       -- 100.00
```

Closer for 53.25, worse for 100.00. A dependency only says "these columns go together", not *which* combinations exist; it can't tell a frequent pair from an impossible one. It's right for true hierarchies (postal code → city, where every pair that occurs is consistent), and it's cheap: one number per column pair.

### 5.3 `mcv`: the common combinations

With all three kinds, the default size, the estimates for the two `AND` queries stayed at **30**. The multi-column MCV list holds at most 100 combinations (the statistics target), and this data has 350 equally common ones: neither pair made the list. Give this statistics object a larger target:

```sql
ALTER STATISTICS lab.opt_orders_status_amount SET STATISTICS 1000;
ANALYZE lab.opt_orders;
```

```
 Seq Scan on opt_orders  (cost=0.00..3625.00 rows=300 width=39) (actual rows=300.00 loops=1)       -- cancelled, 53.25
 Seq Scan on opt_orders  (cost=0.00..3625.00 rows=1 width=39) (actual rows=0.00 loops=1)           -- cancelled, 100.00
 Seq Scan on opt_orders  (cost=0.00..3625.00 rows=600 width=39) (actual rows=600.00 loops=1)       -- delivered, 100.00
```

All 350 combinations are now in the list, and the estimates are exact, including the impossible pair (1, the minimum). The price is in `ANALYZE`: a target of 1,000 samples 300,000 rows (here, the whole table). `ANALYZE lab.opt_orders` took **57 ms** without the extended statistics and **491 ms** with them at 1,000. On a big table that's minutes, every time autovacuum analyzes it.

| Kind | Fixes | Doesn't fix |
|---|---|---|
| `ndistinct` | `GROUP BY a, b` group counts | `WHERE` estimates |
| `dependencies` | `WHERE a = x AND b = y` when `a` determines `b` (hierarchies) | Which combinations exist |
| `mcv` | `WHERE` on the most common combinations, including impossible ones, `OR` and `IN` | Combinations beyond the list's size |

### 5.4 When there's nothing to fix

Columns that look related aren't always. `city` and `tier` on customers:

```sql
CREATE STATISTICS lab.opt_customers_city_tier (dependencies, mcv) ON city, tier FROM lab.opt_customers;
ANALYZE lab.opt_customers;
SELECT dependencies FROM pg_stats_ext WHERE statistics_name = 'opt_customers_city_tier';
```

```
 dependencies
--------------

```

No dependency was found, and `WHERE city = 'Dhaka' AND tier = 'vip'` stays estimated at 200, which is right: VIPs are spread evenly over the cities. Extended statistics cost `ANALYZE` time and planning time; create them where `EXPLAIN ANALYZE` shows a misestimate on a combination, not on every pair of columns. Drop this one:

```sql
DROP STATISTICS lab.opt_customers_city_tier;
```

---

## 6. Expression statistics

Lesson 10.1's March count, with a statistics object on the expression itself (PostgreSQL 14+):

```sql
CREATE STATISTICS lab.opt_orders_month
    ON (date_trunc('month', placed_at AT TIME ZONE 'UTC')) FROM lab.opt_orders;
ANALYZE lab.opt_orders;

EXPLAIN (ANALYZE, TIMING OFF)
SELECT count(*) FROM lab.opt_orders
WHERE  date_trunc('month', placed_at AT TIME ZONE 'UTC') = '2026-03-01';
```

Before:

```
   ->  Seq Scan on opt_orders  (cost=0.00..4000.00 rows=750 width=0) (actual rows=22320.00 loops=1)
```

After:

```
   ->  Seq Scan on opt_orders  (cost=0.00..4055.80 rows=22320 width=0) (actual rows=22320.00 loops=1)
```

Exact. `ANALYZE` evaluated the expression on its sample and stored ordinary statistics for the result:

```sql
SELECT expr, n_distinct, most_common_vals, most_common_freqs
FROM   pg_stats_ext_exprs WHERE statistics_name = 'opt_orders_month';
```

```
 n_distinct | most_common_vals                                                     | most_common_freqs
------------+----------------------------------------------------------------------+-------------------------------------------
          7 | {"2026-03-01 00:00:00","2026-05-01 00:00:00","2026-01-01 00:00:00",…} | {0.1488,0.1488,0.14879334,0.144,0.144,…}
```

Seven months, each with its share. The planner matches the expression **exactly as written**: the same query with `date_trunc('month', placed_at)`, without `AT TIME ZONE`, is a different expression and still gets the 750 guess.

An **expression index** on the same expression (Lesson 9.2) gathers the same statistics as a side effect, at its next `ANALYZE`; worth knowing when you already have one, but don't create an index just for statistics, since every write has to maintain it. And often the best fix is the one from Lesson 10.1: rewrite the condition as a range on the bare column (`placed_at >= '2026-03-01' AND placed_at < '2026-04-01'`), which the histogram estimates without any extra statistics. Keep the expression statistics for conditions you can't rewrite, for example in a view or a query generated by an ORM. Drop this one:

```sql
DROP STATISTICS lab.opt_orders_month;
```

---

## 7. What statistics can't fix

All statistics describe **one table**. Estimates for joins combine the two tables' statistics, again assuming independence. Two misses from Lesson 10.2:

- **The semi-join** "customers with a cancelled order" estimated 7,716 customers; 500 have one. All of a customer's orders share their status, so the 7,500 cancelled orders belong to only 500 customers. Extended statistics on `(customer_id, status)` don't help: after creating them, the estimate was 7,795. PostgreSQL doesn't use extended statistics in join estimates.
- **The VIP join**: 14,234 estimated, 13,500 actual. VIPs' orders happen to be cancelled twice as often as average; that's a fact about two tables together, which no statistics object can describe.

When such an estimate does make a plan bad, the options are to restructure the query so the planner doesn't have to guess:

- Compute the small side first, into a temporary table, `ANALYZE` it, then join to it. Exercise Q5 does this for the semi-join and gets an exact estimate of 500.
- Split one query into two, letting the application pass the first one's result to the second (as an array, `= ANY($1)`).
- Lesson 10.4's rewrites.

Most misestimates of 5 % or even 2× do no harm: the same plan wins anyway. Only act on the ones that change the plan, which `EXPLAIN ANALYZE` shows as a step with many more `loops` or `Batches` than planned.

---

## 8. Statistics targets for one column

`default_statistics_target` (100) sets the MCV list length and histogram size for all columns. It can be changed per column:

```sql
ALTER TABLE lab.opt_orders ALTER COLUMN customer_id SET STATISTICS 1000;
ANALYZE (VERBOSE) lab.opt_orders;
```

```
INFO:  "opt_orders": scanned 1375 of 1375 pages, containing 150000 live rows and 0 dead rows; 150000 rows in sample, 150000 estimated total rows
Time: 205.964 ms
```

```
 n_distinct | mcvs
------------+------
      10000 | 1000
```

The sample grew to 300,000 (here, all 150,000 rows), `n_distinct` became exactly 10,000, and the MCV list filled up with 1,000 customers that each have 15 orders, exactly like the other 9,000. Useless here, and `ANALYZE` took 4 times as long. A higher target pays off on **skewed** columns: a `seller_id` where a few big sellers own 40 % of the orders (Lesson 12.2's MegaMart), so that the big ones are all in the MCV list with their real frequencies. Raise it on such columns, not globally: bigger lists make every `ANALYZE` slower, and every query that filters on those columns plans with them.

When only `n_distinct` is wrong (it's an estimate from a sample, and for very large tables with a long tail it can be off by 10× or more), set it directly:

```sql
ALTER TABLE lab.opt_orders ALTER COLUMN customer_id SET (n_distinct = 10000);   -- or a negative fraction
ANALYZE lab.opt_orders;
```

The next `ANALYZE` uses the value instead of estimating it. Reset both:

```sql
ALTER TABLE lab.opt_orders ALTER COLUMN customer_id SET STATISTICS -1;          -- back to the default
ALTER TABLE lab.opt_orders ALTER COLUMN customer_id RESET (n_distinct);
ANALYZE lab.opt_orders;
```

---

## 9. Cost settings

With correct estimates, the planner compares plans by cost (Lesson 10.1, section 4.1). The cost units are settings, and their defaults describe a server reading from spinning disks.

### 9.1 `random_page_cost`

`random_page_cost = 4` says a page read at a random position costs 4 times a page read in sequence. On a spinning disk, that's an underestimate (a random seek is 50–100 times slower; the 4 assumes most random reads hit a cache). On SSDs, random reads are nearly as fast as sequential ones, and data in memory has no difference at all. The common setting for SSDs is **1.1**:

```sql
SET random_page_cost = 1.1;
```

Lesson 10.1's `c.id <= 100` join:

```
 Nested Loop  (cost=0.58..1222.79 rows=1500 width=27) (actual time=0.016..0.629 rows=1500.00 loops=1)
   ->  Index Scan using opt_customers_pkey on opt_customers c  (cost=0.29..4.24 rows=100 width=21) (actual time=0.004..0.015 rows=100.00 loops=1)
         Index Cond: (id <= 100)
   ->  Index Scan using opt_orders_cust_idx on opt_orders o  (cost=0.29..12.04 rows=15 width=22) (actual time=0.001..0.005 rows=15.00 loops=100)
         Index Cond: (customer_id = c.id)
 Execution Time: 0.691 ms
```

The Nested Loop now costs 1,223 instead of 4,137, less than the Hash Join's 3,280, and the planner picks it: **0.69 ms** instead of 18.5 ms. The VIP report of Lesson 10.1:

```
 Sort  (cost=2738.96..2738.97 rows=5 width=48) (actual time=12.840..12.842 rows=5.00 loops=1)
   ->  HashAggregate  (...)
         ->  Nested Loop  (cost=0.29..2631.94 rows=14253 width=22) (actual time=0.015..9.803 rows=13500.00 loops=1)
               ->  Seq Scan on opt_customers c  (...) (actual time=0.007..0.735 rows=1000.00 loops=1)
                     Filter: (tier = 'vip'::text)
               ->  Index Scan using opt_orders_cust_idx on opt_orders o  (cost=0.29..2.28 rows=14 width=22) (actual time=0.002..0.008 rows=13.50 loops=1000)
                     Index Cond: (customer_id = c.id)
                     Filter: (status <> 'cancelled'::text)
 Execution Time: 12.939 ms
```

Three runs each:

| Query | `random_page_cost = 4` | `= 1.1` |
|---|---|---|
| `c.id <= 100` join | Hash Join, 12 ms | Nested Loop, **0.67 ms** |
| VIP report | Hash Join, 23.6 ms | Nested Loop, **11.8 ms** |

And Lesson 10.2's join crossover: the planner now keeps the Nested Loop up to 2,000 customers and switches to the Hash Join at 5,000, which is where the measured crossover was.

Lower `random_page_cost` only if random reads really are cheap: SSDs, or a database that mostly fits in memory. On a large database on spinning disks or slow network storage, 1.1 makes the planner choose index scans that read the disk in tiny random pieces, and queries get slower. Measure with your data, on your storage.

### 9.2 `effective_cache_size`

`effective_cache_size` (default 4 GB) tells the planner how much of the database is probably cached, by PostgreSQL **and** the operating system together. It allocates nothing; it only changes the estimated cost of index scans that revisit pages, such as the inner side of a Nested Loop. The join of Lesson 10.2 at different settings, plan chosen for `c.id <= N`:

| `effective_cache_size` | `random_page_cost` | Nested Loop up to | Hash Join from |
|---|---:|---:|---:|
| 4 GB | 4 | 50 | 100 |
| 8 MB | 4 | 50 | 100 |
| 4 GB | 1.1 | 2,000 | 5,000 |
| 8 MB | 1.1 | 100 | 500 |

With the default `random_page_cost`, index lookups were already too expensive for the cache to matter. At 1.1, telling the planner that almost nothing is cached brings the switch forward from 5,000 to 500 customers. Set it to about **75 % of the server's RAM** (Lesson 15.1): too low, and the planner avoids indexes it should use.

### 9.3 Where to set them

| Where | Scope | Who |
|---|---|---|
| `SET random_page_cost = 1.1` | This session | Anyone |
| `ALTER DATABASE shopnest_dev SET random_page_cost = 1.1` | New sessions on that database | The database owner (`shopnest_app` can) |
| `ALTER ROLE … SET …` | New sessions of that role | The role itself (`shopnest_app` can, for its own sessions), or an admin of the role |
| `ALTER TABLESPACE … SET (random_page_cost = …)` | Tables on that tablespace (e.g. a slower disk) | Superuser or owner |
| `ALTER SYSTEM SET …` / `postgresql.conf` | The whole server | Superuser (`shopnest_app`: `permission denied to set parameter "random_page_cost"`) |

Lesson 15.1 sets ShopNest's server values in `postgresql.conf`. For testing, `SET` in a session, compare plans and times, and only then make it permanent.

---

## 10. Cleanup

Remove what this lesson created:

```sql
DROP STATISTICS IF EXISTS lab.opt_orders_status_amount, lab.opt_orders_month, lab.opt_customers_city_tier;
DROP TABLE IF EXISTS lab.opt_orders_copy;
ALTER TABLE lab.opt_orders RESET (autovacuum_enabled);
ALTER TABLE lab.opt_orders ALTER COLUMN customer_id SET STATISTICS -1;
ALTER TABLE lab.opt_orders ALTER COLUMN customer_id RESET (n_distinct);
RESET random_page_cost;
RESET effective_cache_size;
ANALYZE lab.opt_orders, lab.opt_customers;
```

If you inserted section 4.1's August orders and didn't recreate the tables, recreate them now (Lesson 10.1, section 0): Lesson 10.4 expects the original 150,000 orders.

---

## 11. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| No `ANALYZE` after a bulk load or restore | New values estimated at a handful of rows (18 for 30,000) | `ANALYZE` at the end of the job |
| Relying on autovacuum for huge tables | "Today's data" missing from statistics for weeks | Lower `autovacuum_analyze_scale_factor` per table (Lesson 11.6) |
| Wrapping filtered columns in functions | 0.5 % / 33 % default estimates | Rewrite as a range on the column, or expression statistics |
| Expression statistics on a slightly different expression | Still the default estimate | Match the query's expression exactly |
| `CREATE STATISTICS` without `ANALYZE` | Estimates unchanged | `ANALYZE` the table after creating it |
| `dependencies` for combinations that may not exist | Impossible pairs estimated like real ones (372 and 372) | `mcv`, with a large enough target |
| Default `mcv` size for many combinations | Estimates unchanged (30 and 30) | `ALTER STATISTICS … SET STATISTICS n` |
| Extended statistics on every column pair | Slow `ANALYZE` (57 → 491 ms here), no gain | Only where `EXPLAIN ANALYZE` shows a misestimate |
| Expecting extended statistics to fix join estimates | Semi-join still 7,795 for 500 | Restructure the query (temp table, two queries) |
| Raising `default_statistics_target` globally | Slower `ANALYZE` and planning everywhere | `SET STATISTICS` on skewed columns only |
| `random_page_cost = 4` on SSDs or in-memory data | Hash Joins and Seq Scans where index lookups are faster | `1.1`, after measuring |
| `random_page_cost = 1.1` on slow disks | Index scans that thrash the disk | Keep it high where random I/O is expensive |
| `effective_cache_size` left at 4 GB on a 64 GB server | Indexes avoided | ~75 % of RAM |

---

## 12. Exercises

**Q1.** From `pg_stats` for `lab.opt_orders.customer_id` (`null_frac`, `n_distinct`, `most_common_freqs`), compute by hand the planner's estimate for `WHERE customer_id = 42`. Check with `EXPLAIN`.

**Q2.** Compute the estimate for `WHERE status IN ('paid', 'cancelled')` from `pg_stats`, then check it. Why is the actual count (30,000) slightly different?

**Q3.** A colleague suspects that `city` and `tier` on `lab.opt_customers` are correlated and wants extended statistics on them. How do you find out, and what do you expect?

**Q4.** After section 4.1's 30,000 inserts, would autovacuum have analyzed the table? What's the threshold for a table of 10 million rows, and how many inserts does it take before the planner learns about them?

**Q5.** Fix the estimate of Lesson 10.2's semi-join ("customers with a cancelled order") with a temporary table. Compare estimated and actual rows.

**Q6.** As `shopnest_app`, make `random_page_cost = 1.1` the default for every new session on `shopnest_dev`, check it, and reset it. Can you set it for the whole server?

**Q7.** Why not set `default_statistics_target = 1000` for the whole server to "get better estimates everywhere"? Use numbers from this lesson.

**Q8.** A view used by the reporting tool filters `shop.customers` on `lower(full_name) = $1` and is misestimated. There's no index on `lower(full_name)`. What are your options, and which do you choose?

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.**

```sql
SELECT null_frac, n_distinct, most_common_freqs FROM pg_stats
WHERE  schemaname = 'lab' AND tablename = 'opt_orders' AND attname = 'customer_id';
```

```
 null_frac | n_distinct |                     most_common_freqs
-----------+------------+-----------------------------------------------------------
         0 |      10022 | {0.00033333333,0.0003,0.0003,0.0003,0.0003,0.0003,0.0003}
```

42 isn't in the MCV list. The rows outside it: 1 − 0 − (0.000333 + 6 × 0.0003) = 0.99787. Shared among 10,022 − 7 = 10,015 values: 0.99787 ÷ 10,015 × 150,000 = **14.95**, rounded to 15. `EXPLAIN` shows `rows=15`. Your `n_distinct` and MCV list will differ; the result won't by much.

**A2.** The sum of the two MCV frequencies × 150,000; in the run shown: (0.14707 + 0.0498) × 150,000 = **29,530**, and `EXPLAIN` agrees. The actual 30,000 (22,500 paid + 7,500 cancelled) differs because the frequencies come from a 30,000-row sample: they're 14.7 % and 4.98 % instead of 15 % and 5 %.

**A3.** Compare estimate and actual first:

```sql
EXPLAIN (ANALYZE, TIMING OFF) SELECT * FROM lab.opt_customers WHERE city = 'Dhaka' AND tier = 'vip';
```

```
 Seq Scan on opt_customers  (cost=0.00..236.00 rows=200 width=37) (actual rows=200.00 loops=1)
```

Already exact: 0.2 × 0.1 × 10,000 = 200. If you create `(dependencies, mcv)` statistics anyway, `pg_stats_ext.dependencies` stays empty: no dependency found. VIPs are every tenth customer and the city changes every ten, so they're spread evenly. Nothing to fix.

**A4.** Yes: 50 + 0.1 × 150,000 = 15,050 changes, and 30,000 is more; autovacuum would analyze within `autovacuum_naptime` (a minute). For 10 million rows: 50 + 0.1 × 10,000,000 = **1,000,050** changes. At 20,000 new orders a day, that's 50 days during which the newest orders are past the end of the histogram. The fix is a per-table setting, for example `ALTER TABLE shop.orders SET (autovacuum_analyze_scale_factor = 0.01)` (Lesson 11.6), plus `ANALYZE` after bulk loads.

**A5.**

```sql
CREATE TEMP TABLE cancelled_customers AS
SELECT DISTINCT customer_id FROM lab.opt_orders WHERE status = 'cancelled';
ANALYZE cancelled_customers;

EXPLAIN (ANALYZE, TIMING OFF)
SELECT count(*) FROM lab.opt_customers c
WHERE  EXISTS (SELECT 1 FROM cancelled_customers x WHERE x.customer_id = c.id);
```

```
   ->  Hash Semi Join  (cost=15.25..233.06 rows=500 width=0) (actual rows=500.00 loops=1)
         Hash Cond: (c.id = x.customer_id)
         ->  Seq Scan on opt_customers c  (...) (actual rows=10000.00 loops=1)
         ->  Hash  (cost=9.00..9.00 rows=500 width=8) (actual rows=500.00 loops=1)
```

Exact: the temporary table has real statistics (500 distinct customers), so the planner no longer has to guess how the cancelled orders are spread over customers. `ANALYZE` on the temporary table is essential: autovacuum never analyzes temporary tables.

**A6.**

```sql
ALTER DATABASE shopnest_dev SET random_page_cost = 1.1;
-- reconnect, then:
SHOW random_page_cost;              -- 1.1
ALTER DATABASE shopnest_dev RESET random_page_cost;
```

`shopnest_app` owns the database, so it may. `ALTER SYSTEM SET random_page_cost = 1.1` fails with `permission denied to set parameter "random_page_cost"`: server-wide settings need a superuser (Lesson 15.1).

**A7.** It multiplies the sample by 10 for every column of every table: here `ANALYZE` of one table went from about 50 ms to 206 ms for one column at 1,000, and to 491 ms for one statistics object. MCV lists and histograms grow tenfold, and the planner reads them for every query, so planning gets slower too. And for most columns nothing improves: `customer_id` at 1,000 got 1,000 "most common values" that were no more common than the rest. Raise targets on the few skewed columns where an estimate is wrong.

**A8.** (1) Rewrite the condition so the column is bare: not possible here, since the comparison needs `lower()`. (2) **Expression statistics**: `CREATE STATISTICS shop.customers_lower_name ON (lower(full_name)) FROM shop.customers; ANALYZE shop.customers;` fixes the estimate at no cost to writes. (3) An expression index on `lower(full_name)` fixes the estimate *and* makes the lookup fast, at a cost on every insert and update. For `email`, ShopNest already has such an index (`customers_email_lower_key`, Lesson 3.3), and its statistics are what the planner uses for `lower(email)`. If the lookups are rare and only the estimate hurts, (2); if they're frequent, (3), which you'd want anyway.

</details>

---

## Summary

- **`ANALYZE`** samples 300 × `default_statistics_target` rows (30,000) and stores, per column, `null_frac`, `n_distinct` (negative = fraction of rows), the **MCV list**, a **histogram** of the other values, and `correlation`. The sample is random: estimates move a little between runs.
- **Estimates**: an MCV's frequency; for other values, the remaining rows shared equally (15 per customer); ranges from the histogram (14,329 = 10 buckets minus the equal rows); `AND` multiplies; expressions the planner can't see into get **0.5 %** (`=`) or **33 %** (ranges).
- **Stale statistics**: after 30,000 inserts, the row count was scaled correctly (177,273) but frequencies were old and August was estimated at **18 rows** (1,390 with an index) until `ANALYZE`. Autovacuum analyzes after 50 + 10 % of the rows change; for large tables, lower that, and `ANALYZE` after bulk loads. A never-analyzed table (`reltuples = -1`) is planned blind.
- **`CREATE STATISTICS`** (then `ANALYZE`): `ndistinct` fixed a `GROUP BY` (750 → 350 groups), `dependencies` suits hierarchies but can't tell real pairs from impossible ones (372 and 372), `mcv` gave exact estimates (300, 1, 600) once its target covered all 350 combinations, at 10 times the `ANALYZE` time.
- **Expression statistics** fixed Lesson 10.1's `date_trunc` estimate (750 → 22,320), for that exact expression only. Rewriting to a range on the column is often simpler.
- Statistics are per table: **join estimates** can't be fixed with them (the semi-join stayed at 7,795 for 500); a temporary table with `ANALYZE` gave an exact 500.
- **`random_page_cost = 1.1`** (SSDs, cached data) made the planner choose the Nested Loops that Lessons 10.1 and 10.2 measured as faster: 18.5 → 0.69 ms, 23.6 → 11.8 ms. **`effective_cache_size`** (~75 % of RAM) also shifts the switch point. Set per session to test, per database as owner, server-wide as superuser (Lesson 15.1).

**Next:** [Lesson 10.4: Rewriting Slow Queries](4_rewriting_slow_queries.md). When the statistics and settings are right and a query is still slow, the query itself has to change: N+1 queries, `OFFSET` pagination vs keyset pagination, `OR` and `NOT IN` rewrites.
