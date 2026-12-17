# Lesson 10.3: Statistics & the Query Planner

> **Level:** Advanced · **Time:** about 65 minutes · **Needs:** Lessons 10.1–10.2 (`EXPLAIN ANALYZE`, scan & join strategies)

## What you'll learn

1. How PostgreSQL's cost-based planner estimates row counts using **`pg_stats`** (`null_frac`, `n_distinct`, `most_common_vals`, `histogram_bounds`, `correlation`)
2. What **`ANALYZE`** does (and when `autovacuum` runs it automatically vs when you must run it manually)
3. **Why correlated columns fool the planner** (`city = 'Dhaka' AND district = 'Dhaka-Div'` estimated 5× too low!)
4. Fixing correlated estimates with **Extended Statistics (`CREATE STATISTICS`)**: `dependencies`, `ndistinct`, and `mcv`
5. Tuning per-column sample precision (`ALTER TABLE … ALTER COLUMN … SET STATISTICS`)
6. Key planner cost settings (`random_page_cost` for SSDs vs HDDs, `effective_cache_size`)

> 🔄 This lesson adds a correlated `district` column to `lab.opt_customers` (or creates a small scratch table) so you can see real `rows=400` → `rows=2000` improvements in `EXPLAIN ANALYZE`.

---

## 1. The ShopNest problem

In Lesson 10.1 we learned that the #1 cause of slow query plans is **bad row estimates** (`rows=400` when `actual rows=2000`, or `rows=10` when `actual rows=50000`):
- When the planner **underestimates** rows, it picks a **Nested Loop** that runs 50,000 times instead of a fast **Hash Join**.
- When it **overestimates** rows, it picks a **Seq Scan** instead of a fast **Index Scan**.

Where do those `rows=...` estimates come from? **`pg_stats`** — built by **`ANALYZE`**.

---

## 2. Inside `pg_stats`: what `ANALYZE` collects

When `ANALYZE` runs on a table, it samples rows (by default `default_statistics_target = 100`, which samples ~30,000 rows) and stores per-column summaries in **`pg_stats`**:

```sql
SELECT attname,
       null_frac,
       n_distinct,
       most_common_vals,
       most_common_freqs,
       round(correlation::numeric, 3) AS corr
FROM   pg_stats
WHERE  schemaname = 'lab'
  AND  tablename  = 'opt_customers'
  AND  attname IN ('city', 'tier');
```

```
 attname | null_frac | n_distinct |             most_common_vals              |    most_common_freqs    | corr
---------+-----------+------------+-------------------------------------------+-------------------------+-------
 city    |         0 |          5 | {Chattogram,Dhaka,Khulna,Rajshahi,Sylhet} | {0.2,0.2,0.2,0.2,0.2}   | 0.200
 tier    |         0 |          2 | {standard,vip}                            | {0.9,0.1}               | 0.820
```

| `pg_stats` column | What it tells the planner |
|---|---|
| `null_frac` | Fraction of rows that are `NULL` (used for `IS NULL` / `IS NOT NULL`) |
| `n_distinct` | Positive = estimated distinct values (`5`); **negative** = fraction of total rows (`-1` means unique!) |
| `most_common_vals` + `most_common_freqs` | Top-N most frequent values and their exact shares (`Dhaka` = `0.2`, `vip` = `0.1`) |
| `histogram_bounds` | Equi-depth buckets for range queries (`price BETWEEN 20 AND 50`) on non-MCV values |
| `correlation` | Physical disk order vs sort order (`±1.0` = sorted, `0` = random — critical for Index Scan vs Bitmap Scan & BRIN!) |

### When to run `ANALYZE` manually

`autovacuum` runs `ANALYZE` automatically once ~10% of rows + 50 rows change. Run **`ANALYZE table_name;`** manually right after:
- A large bulk `INSERT` / `COPY` / seed load
- Creating an **expression index** (Lesson 9.2) or **extended statistics** (section 3 below)
- Restoring a database with `pg_restore`

---

## 3. Why correlated columns fool the planner

By default, PostgreSQL stores statistics **one column at a time** and assumes every column is **statistically independent**!

Watch what happens when two columns are **correlated** — like `city` and `district` (every customer in `'Dhaka'` is in `'Dhaka-Div'`), or `category` and `material`, or `status` and `shipped_at`:

```sql
BEGIN;

CREATE TEMP TABLE opt_cust_corr (
    id       bigint PRIMARY KEY,
    city     text NOT NULL,
    district text NOT NULL
);

INSERT INTO opt_cust_corr
SELECT g,
       (ARRAY['Dhaka','Chattogram','Sylhet','Rajshahi','Khulna'])[1 + (g % 5)],
       (ARRAY['Dhaka-Div','Chattogram-Div','Sylhet-Div','Rajshahi-Div','Khulna-Div'])[1 + (g % 5)]
FROM   generate_series(1, 10000) AS g;

ANALYZE opt_cust_corr;

EXPLAIN (ANALYZE)
SELECT *
FROM   opt_cust_corr
WHERE  city = 'Dhaka' AND district = 'Dhaka-Div';
```

```
 Seq Scan on opt_cust_corr  (cost=0.00..224.00 rows=400 width=28) (actual time=0.006..0.567 rows=2000 loops=1)
   Filter: ((city = 'Dhaka'::text) AND (district = 'Dhaka-Div'::text))
   Rows Removed by Filter: 8000
```

**Look at `rows=400` vs `actual rows=2000` — 5× off!**

Why? PostgreSQL multiplied the two independent frequencies:
$$0.20 \text{ (Dhaka)} \times 0.20 \text{ (Dhaka-Div)} \times 10{,}000 = 400$$
It had no idea that `city = 'Dhaka'` **always** implies `district = 'Dhaka-Div'`! With 3 correlated columns (`country`, `division`, `city`), the estimate can be **100×–1,000× too low**, tricking the planner into a catastrophic Nested Loop!

---

## 4. Fixing correlated estimates: `CREATE STATISTICS`

Tell PostgreSQL to track multi-column relationships with **Extended Statistics** (`CREATE STATISTICS`, PG 10+, with `mcv` in PG 12+ and expressions in PG 14+):

```sql
CREATE STATISTICS opt_cust_city_district_stats (dependencies, mcv)
    ON city, district
    FROM opt_cust_corr;

ANALYZE opt_cust_corr;   -- mandatory! CREATE STATISTICS does not populate stats until ANALYZE runs.

EXPLAIN (ANALYZE)
SELECT *
FROM   opt_cust_corr
WHERE  city = 'Dhaka' AND district = 'Dhaka-Div';

ROLLBACK;
```

```
 Seq Scan on opt_cust_corr  (cost=0.00..224.00 rows=2000 width=28) (actual time=0.006..0.533 rows=2000 loops=1)
   Filter: ((city = 'Dhaka'::text) AND (district = 'Dhaka-Div'::text))
   Rows Removed by Filter: 8000
```

**`rows=400` → `rows=2000` — 100% exact!**

### The three extended statistics kinds

| Kind | Helps with | Example |
|---|---|---|
| **`dependencies`** | Functional dependencies (`A` implies `B`) in `WHERE a = X AND b = Y` | `city` → `district`, `postal_code` → `city` |
| **`mcv`** | Most-common **combinations** of values (`WHERE a = X AND b = Y`, `OR`, `<>`, even impossible combinations like `city = 'Dhaka' AND district = 'Sylhet-Div'` → `rows=1`!) | Skewed pairs like `(category, material)` or `(status, payment_method)` |
| **`ndistinct`** | `GROUP BY a, b` row estimates (avoids overestimating group counts!) | `GROUP BY city, district` |

You can omit the list `(dependencies, mcv, ndistinct)` to collect all three, or pick just what you need.

---

## 5. Tuning sample precision & key planner settings

### 5.1 Raising per-column `STATISTICS` target

If a high-cardinality skewed column (like `orders.customer_id` with 100,000 customers where 500 power-buyers place 40% of orders) has poor estimates because the top 100 MCVs aren't enough, raise its statistics target (up to `10000`, default `100`):

```sql
ALTER TABLE shop.orders
    ALTER COLUMN customer_id SET STATISTICS 1000;
ANALYZE shop.orders;
```

*(Only raise it on specific skewed columns — higher targets make `ANALYZE` slightly slower and planning slightly heavier.)*

### 5.2 Two planner cost settings every DBA tunes for SSDs

- **`random_page_cost`** (default **`4.0`** — a holdover from spinning hard drives!): tells the planner a random index fetch costs 4× a sequential page read. On modern **SSDs / NVMe**, set **`random_page_cost = 1.1`** so PostgreSQL isn't overly reluctant to use indexes!
- **`effective_cache_size`** (default `4GB`): tells the planner roughly how much total RAM (PostgreSQL `shared_buffers` + OS page cache) is available for caching data — set to ~50–75% of server RAM (Lesson 15.1).

---

## 6. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Creating extended statistics and forgetting to run `ANALYZE` | Row estimates don't change at all | Always run `ANALYZE table_name;` after `CREATE STATISTICS` |
| Leaving `random_page_cost = 4.0` on an NVMe SSD server | Planner picks `Seq Scan` when an `Index Scan` is 5× faster | Set `random_page_cost = 1.1` on SSDs (Lesson 15.1) |
| Raising `default_statistics_target` to `5000` globally | Slow `ANALYZE` and slow query planning on every table | Keep default `100` globally; raise `SET STATISTICS` only on specific skewed columns |
| Skipping `ANALYZE` after bulk loads or `pg_restore` | Planner thinks a 1M-row table has 0 rows | Always run `ANALYZE` after bulk imports |

---

## 7. Exercises

**Q1.** Inspect `pg_stats` for `lab.opt_orders` (`status`, `customer_id`, `placed_at`). What is `n_distinct` and `correlation` for each of those three columns?

**Q2.** Inside `BEGIN … ROLLBACK`, reproduce the correlated-columns experiment from sections 3–4 using `city = 'Dhaka' AND district = 'Sylhet-Div'` (an **impossible** pair — 0 actual rows!). Compare the estimated `rows=` **before** vs **after** `CREATE STATISTICS ... (mcv)` + `ANALYZE`.

**Q3.** Test `GROUP BY city, district` on `opt_cust_corr` (10,000 rows, 5 actual groups) with `EXPLAIN (ANALYZE)` **before** and **after** `CREATE STATISTICS ... (ndistinct)` + `ANALYZE`. How much better is the `HashAggregate` row estimate?

**Q4.** Suppose `pg_stats.n_distinct` for `orders.public_id` is **`-1`**. Does that mean "negative one distinct values"? What does a negative `n_distinct` mean in PostgreSQL?

**Q5.** Why does `random_page_cost = 4.0` (the PostgreSQL default) make sense on a 2005 spinning hard drive, and why should it be lowered to `~1.1` on a modern NVMe SSD?

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
SELECT attname, n_distinct, round(correlation::numeric, 3) AS corr
FROM   pg_stats
WHERE  schemaname = 'lab'
  AND  tablename  = 'opt_orders'
  AND  attname IN ('status', 'customer_id', 'placed_at')
ORDER  BY attname;
```
`status` has `n_distinct = 3`; `customer_id` has `n_distinct ≈ 10000` and `corr ≈ 0`; `placed_at` has `n_distinct = -1` (unique) and `corr = 1.000`.

**A2.** Before `CREATE STATISTICS (mcv)`, PostgreSQL estimates `rows=400` ($0.2 \times 0.2 \times 10{,}000$) even though `actual rows=0`. After `CREATE STATISTICS ... (mcv)` + `ANALYZE`, PostgreSQL sees `('Dhaka', 'Sylhet-Div')` is not in the MCV list and drops the estimate to **`rows=1`**!

**A3.** Before `(ndistinct)`, PostgreSQL estimates `5 × 5 = 25` groups. After `CREATE STATISTICS ... (ndistinct)` + `ANALYZE`, it estimates **`rows=5`** — matching the actual 5 groups!

**A4.** A **negative** `n_distinct` means a **fraction of total table rows** (so it scales automatically as the table grows!). `-1` means `100%` of rows are distinct (every value is unique); `-0.5` means roughly half as many distinct values as rows.

**A5.** On a spinning HDD, seeking the disk head to a random sector is much slower than reading sequentially (`~4×` penalty). On an NVMe SSD there is no mechanical seek head, so random reads are nearly as fast as sequential reads (`1.1`). Lowering `random_page_cost` lets PostgreSQL choose Index Scans more accurately on SSDs.

</details>

---

## Summary

- The planner relies on **`pg_stats`** (populated by **`ANALYZE`**) to estimate `rows=` and choose scans/joins.
- By default, PostgreSQL assumes columns are independent — causing 5×–1,000× misestimates on correlated columns like `(city, district)` or `(category, material)`.
- Fix correlated estimates with **`CREATE STATISTICS name (dependencies, mcv, ndistinct) ON col1, col2 FROM table;`** followed by **`ANALYZE`**.
- Tune per-column `SET STATISTICS` for skewed columns, and set `random_page_cost = 1.1` on SSDs.

**Next:** [Lesson 10.4: Rewriting Slow Queries](4_rewriting_slow_queries.md). Fixing the three biggest SQL performance killers in web apps: **N+1 queries**, **`OFFSET` pagination** (vs **keyset pagination** — **600× faster!**), and `OR` / `NOT IN` rewrites.
