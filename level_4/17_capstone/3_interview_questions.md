# Lesson 17.3: Interview Questions

> **Level:** Production · **Time:** as long as you like; plan several sessions · **Needs:** the whole guide. Every answer links back to the lesson that measured it.

## What you'll learn

1. **How to answer** a PostgreSQL interview question: the mechanism, the trade-off, and evidence from something you ran, in about a minute
2. **58 questions** in eleven topics, from SQL basics to failover, each with a short answer, what ShopNest measured, the likely follow-up, and the wrong answer that loses points
3. **Twelve demos** you can run in five minutes to *show* an answer: `NOT IN` with a NULL, a lost update, a deadlock, PostgreSQL 18's skip scan…
4. **Four scenario questions** ("this dashboard takes 500 ms", "the site froze during a deploy"…) answered as a walk-through, the way senior interviews go
5. **A design question** (a marketplace's order system) and the decisions an interviewer listens for
6. What to **ask them**, and how to practise with this guide

> 🧪 Every demo in this lesson was run on `postgres:18` (PostgreSQL 18.7), with the outputs shown. The demos use a small table of their own, not the ShopNest schema, so they run anywhere:
>
> ```bash
> podman run -d --name lab173db -e POSTGRES_PASSWORD=postgres docker.io/library/postgres:18
> podman exec -it lab173db psql -U postgres
> ```
>
> The concurrency demos use **`dblink`** (`CREATE EXTENSION dblink;`) to open a second session inside one psql script, so you can see two transactions interleave without two terminals.

---

## 1. How to answer

Interviewers rarely want a definition. They want to know whether you understand **why** PostgreSQL behaves the way it does, and whether you've **seen** it. A good answer has three parts, in about a minute:

1. **The mechanism**, in one or two sentences. *"An `UPDATE` in PostgreSQL writes a new version of the row and marks the old one as expired by its transaction ID."*
2. **The consequence or trade-off.** *"So readers never wait for writers, but every update leaves a dead row that `VACUUM` must clean up, and a long-running transaction stops it."*
3. **Evidence.** *"On a project I load-tested, one transaction left open in an admin panel let a 20-row table grow to 188,000 dead rows."*

The third part is what this guide gives you. Every number in this lesson was measured somewhere in it; when you quote one, say what it was and that it was a lab: *"in a lab I ran"*, not *"in production"*, unless it was.

Three habits that help:

- **Say "it depends" only if you then say on what.** *"It depends on how selective the condition is: above roughly 5–10% of the table, a sequential scan is usually cheaper."*
- **Name the version when it matters.** PostgreSQL 18 changed several classic answers (skip scan, `uuidv7()`, `NOT NULL … NOT VALID`, asynchronous I/O). Saying "since 18" shows you're current.
- **When you don't know, say how you'd find out.** *"I'd check `pg_stat_activity` and `pg_blocking_pids()`"* is a better answer than a guess.

---

## 2. SQL fundamentals

### Q1. What does `NOT IN` do when the subquery returns a NULL?

**Answer.** It returns **no rows**. `x NOT IN (1, NULL)` means `x <> 1 AND x <> NULL`, and `x <> NULL` is unknown, so the whole condition is never true. Use `NOT EXISTS`, which is correct with NULLs and usually planned as an anti-join.

**Show it.** Customers 2 and 3 were referred by 1, customer 4 by 2; customer 1 has no referrer (`NULL`). Who never referred anyone?

```sql
CREATE TABLE customers (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, email text NOT NULL, referred_by_id bigint);
INSERT INTO customers (email, referred_by_id) VALUES ('a@x.com', NULL), ('b@x.com', 1), ('c@x.com', 1), ('D@x.com', 2);
SELECT count(*) FROM customers WHERE id NOT IN (SELECT referred_by_id FROM customers);
SELECT count(*) FROM customers c WHERE NOT EXISTS (SELECT 1 FROM customers r WHERE r.referred_by_id = c.id);
```

```
 count
-------
     0
 count
-------
     2
```

**ShopNest.** The referral report returned nothing for exactly this reason ([Lesson 4.4](../../level_1/4_joins_and_combining/4_subqueries.md)). The same trap exists for arrays: `<> ALL` with a NULL element ([Lesson 6.2](../../level_2/6_postgres_power_types/2_arrays.md)).

**Follow-up:** *"And `IN` with a NULL?"* Fine for the rows that match; `NULL` just never matches anything.

### Q2. `count(*)`, `count(col)`, `count(DISTINCT col)`?

**Answer.** Rows; non-NULL values of `col`; different non-NULL values.

```sql
SELECT count(*) AS rows, count(referred_by_id) AS with_referrer, count(DISTINCT referred_by_id) AS distinct_referrers FROM customers;
```

```
 rows | with_referrer | distinct_referrers
------+---------------+--------------------
    4 |             3 |                  2
```

**Trap:** after a `LEFT JOIN`, `count(*)` counts the NULL-extended row too, so a customer with no orders "has 1 order". Use `count(o.id)` ([Lesson 4.1](../../level_1/4_joins_and_combining/1_inner_left_right_full_join.md)). And `sum()` over no rows is NULL, not 0 ([Lesson 2.6](../../level_1/2_sql_basics/6_aggregate_group_by.md)).

### Q3. In what order is a `SELECT` evaluated? Why can't `WHERE` use a column alias?

**Answer.** Logically: `FROM` → `WHERE` → `GROUP BY` → `HAVING` → `SELECT` → `DISTINCT` → `ORDER BY` → `LIMIT`. The alias is defined in `SELECT`, after `WHERE` has run; `ORDER BY` comes later and can use it.

```sql
SELECT id, upper(email) AS e FROM customers WHERE e LIKE 'A%';
```

```
ERROR:  column "e" does not exist
```

**Follow-up:** *"`WHERE` vs `HAVING`?"* `WHERE` filters rows before grouping, `HAVING` filters groups after it; a condition that doesn't involve an aggregate belongs in `WHERE`, where it reduces the work ([Lesson 2.4](../../level_1/2_sql_basics/4_select_filtering.md)).

### Q4. Why did my `LEFT JOIN` return fewer rows than the left table?

**Answer.** A condition on the right table in `WHERE` throws away the NULL-extended rows, which turns the outer join into an inner join. Put it in `ON`.

```sql
-- 600 sellers; how many had a pending order in the first hour?
SELECT count(*) FROM sellers s LEFT JOIN orders o ON o.seller_id = s.id
WHERE  o.status = 'pending' AND o.placed_at < '2026-01-01 01:00';
SELECT count(DISTINCT s.id) FROM sellers s
LEFT JOIN orders o ON o.seller_id = s.id AND o.status = 'pending' AND o.placed_at < '2026-01-01 01:00';
```

```
 count
-------
     7
 count
-------
   600
```

The second keeps every seller (with NULLs for those without such orders), which is what "per seller" reports need ([Lesson 4.1](../../level_1/4_joins_and_combining/1_inner_left_right_full_join.md)).

### Q5. `UNION` vs `UNION ALL`?

**Answer.** `UNION` removes duplicates (a sort or hash over the whole result); `UNION ALL` doesn't. Default to `UNION ALL` unless duplicates are actually possible and unwanted ([Lesson 4.3](../../level_1/4_joins_and_combining/3_union_intersect_except.md)). Note that set operations treat NULLs as equal, unlike `=`.

### Q6. "Top 3 products per category": how?

**Answer.** A window function: `row_number() OVER (PARTITION BY category ORDER BY sales DESC, id)` in a subquery, then `WHERE rn <= 3`. Window functions keep every row (unlike `GROUP BY`) and run after `WHERE`, so they must be filtered outside. Add a unique tie-breaker, or the result changes between runs. With an index on `(category, sales)`, `LATERAL (… ORDER BY sales DESC LIMIT 3)` per category can be faster ([Lessons 5.3](../../level_2/5_advanced_querying/3_window_functions.md), [4.4](../../level_1/4_joins_and_combining/4_subqueries.md)).

```sql
SELECT seller_id, id, total FROM (
  SELECT seller_id, id, total, row_number() OVER (PARTITION BY seller_id ORDER BY total DESC, id) AS rn
  FROM orders WHERE seller_id <= 2) s
WHERE rn <= 2;
```

```
 seller_id |  id  | total
-----------+------+-------
         1 | 3500 | 90.00
         1 | 8000 | 90.00
         2 | 3501 | 91.00
         2 | 8001 | 91.00
```

**Follow-up:** *"`rank` or `row_number`?"* `rank` gives ties the same number (and may return more than N); `row_number` doesn't.

### Q7. Is a CTE an optimization fence?

**Answer.** Not since PostgreSQL 12. A CTE used once and without side effects is **inlined** into the main query and optimized with it. A CTE used twice, or one that modifies data, is computed once (**materialized**). You can force either: `WITH x AS MATERIALIZED (…)`. Forcing it is sometimes exactly right: pgvector's distance-filter query went from **83 ms to 0.65 ms** with a `MATERIALIZED` CTE ([Lessons 5.1](../../level_2/5_advanced_querying/1_cte_with_clause.md), [16.3](../16_ecosystem_and_app_integration/3_pgvector_ai_search.md)).

### Q8. `DELETE`, `TRUNCATE`, `DROP`?

**Answer.** `DELETE` removes rows one by one (triggers fire, WAL per row, dead rows for `VACUUM`); `TRUNCATE` replaces the table's files with empty ones (instant, `ACCESS EXCLUSIVE` lock, no row triggers); `DROP` removes the table. All three are **transactional** in PostgreSQL:

```sql
BEGIN; TRUNCATE customers; SELECT count(*) AS inside FROM customers; ROLLBACK;
SELECT count(*) AS after_rollback FROM customers;
```

```
 inside
--------
      0
 after_rollback
----------------
              5
```

**ShopNest.** Retention by `DELETE` vs dropping a partition: 14 MB of WAL and 92,090 dead rows against 25 ms and 16 kB ([Lesson 12.1](../../level_3/12_schema_design_at_scale/1_partitioning.md)).

---

## 3. Data modeling

### Q9. `serial`, identity, or UUID for primary keys?

**Answer.** Internally, **`bigint GENERATED ALWAYS AS IDENTITY`**: standard SQL, the sequence belongs to the column, and `ALWAYS` refuses accidental manual IDs. `bigint`, not `int`: running out of IDs is an outage. Externally (URLs, APIs), don't expose a counter: competitors can count your orders. ShopNest has `id bigint` inside and **`public_id uuid DEFAULT uuidv7()`** outside. A v7 UUID starts with a timestamp, so it's inserted in order and keeps the index compact, unlike random v4 UUIDs ([Lesson 3.1](../../level_1/3_relationships_constraints/1_primary_keys_identity.md)). `uuidv7()` is built in since PostgreSQL 18.

**Follow-up:** *"Why are there gaps in my IDs?"* Sequences are never rolled back, so concurrent inserts don't wait for each other:

```sql
BEGIN; INSERT INTO customers (email) VALUES ('rolled@back.com') RETURNING id; ROLLBACK;
INSERT INTO customers (email) VALUES ('e@x.com') RETURNING id;
```

```
 id
----
  5
 id
----
  6
```

Gaps are normal. Never use `max(id) + 1`.

### Q10. Which type for money?

**Answer.** `numeric(12,2)` (or integer minor units). Never `float`: it's binary and can't represent 0.1 exactly. Avoid the `money` type: its format depends on a locale setting.

```sql
SELECT 0.1::float8 + 0.2::float8 = 0.3::float8 AS float_equal, 0.1::numeric + 0.2 = 0.3 AS numeric_equal,
       (0.1::float8 + 0.2::float8)::text AS float_sum;
```

```
 float_equal | numeric_equal |      float_sum
-------------+---------------+---------------------
 f           | t             | 0.30000000000000004
```

And keep it exact in the application: node-postgres returns `numeric` as a string on purpose; `"12.50" + "12.50"` is `"12.5012.50"` in JavaScript, so ShopNest computes totals in SQL ([Lessons 2.1](../../level_1/2_sql_basics/1_data_types.md), [16.1](../16_ecosystem_and_app_integration/1_postgres_with_nodejs.md)).

### Q11. `timestamp` or `timestamptz`?

**Answer.** `timestamptz` for anything that happened at a moment. Despite the name, it stores no time zone: it stores an exact instant (UTC) and converts on input and output using the session's `TimeZone`. `timestamp` stores digits on a wall clock, with no idea where.

```sql
SET TimeZone = 'Asia/Dhaka';
CREATE TEMP TABLE t (a timestamp, b timestamptz);
INSERT INTO t VALUES ('2026-12-20 10:00', '2026-12-20 10:00');
SET TimeZone = 'UTC';
SELECT a AS "timestamp", b AS "timestamptz" FROM t;
```

```
      timestamp      |      timestamptz
---------------------+------------------------
 2026-12-20 10:00:00 | 2026-12-20 04:00:00+00
```

The `timestamptz` knew 10:00 in Dhaka was 04:00 UTC; the `timestamp` value just kept "10:00". **Follow-up:** reports by day must name the zone (`date_trunc('day', ts, 'Asia/Dhaka')`), or "yesterday's sales" depends on the server's settings ([Lesson 5.5](../../level_2/5_advanced_querying/5_date_time_mastery.md)).

### Q12. Normalize or denormalize?

**Answer.** Normalize to 3NF by default: each fact stored once, so it can't disagree with itself. Denormalize **deliberately**, after measuring, and keep it correct mechanically: a generated column, a materialized view, or a trigger, updated in the same transaction, with a check query. Snapshots aren't denormalization: `order_items.unit_price` records what the customer paid, which is a different fact from today's `products.price` ([Lesson 3.5](../../level_1/3_relationships_constraints/5_normalization.md)).

**ShopNest:** one documented denormalization, `orders.total_amount`.

### Q13. Does PostgreSQL index foreign keys?

**Answer.** No. The referenced side has an index (it must be a primary key or unique), the **referencing** side doesn't, and you need one for joins and for deleting parents: each parent delete checks the child table for references.

**ShopNest:** a nightly archive took **71 ms per order**, about 2.5 hours per run, because a foreign key had only a **partial** index, which doesn't serve the check; it scanned 2 million email jobs per order. With a plain index: **126,107 orders in 17.6 s**. The schema lint missed it at first because it accepted any index whose first column matched ([Lessons 3.2](../../level_1/3_relationships_constraints/2_foreign_keys.md), [17.2](2_load_test_and_optimize.md)).

### Q14. When JSONB and when columns?

**Answer.** Columns for anything you filter, join, constrain or compute on routinely: types, `NOT NULL`, foreign keys and statistics apply. JSONB for attributes that differ by category and are mostly displayed (a lamp's wattage, a rug's size), with a `CHECK` on its shape and a GIN index (`jsonb_path_ops` for `@>`). Promote a key to a column when it becomes important. Traps: `->>` returns text (cast before comparing numbers), a missing key isn't JSON `null`, and `jsonb_set(…, NULL)` returns NULL, wiping the document ([Lesson 6.1](../../level_2/6_postgres_power_types/1_jsonb.md)).

### Q15. `ENUM`, `CHECK`, or a lookup table for statuses?

**Answer.** An `ENUM` is compact and ordered but rigid: values can't be removed, and a new value can't be used in the transaction that added it. A `CHECK (status IN (…))` is simple and local. A **lookup table** with a foreign key makes statuses data (labels, sort order, "is final"), and adding one is an `INSERT`. ShopNest chose the lookup table for order statuses ([Lesson 6.3](../../level_2/6_postgres_power_types/3_enums_domains_composite.md)).

### Q16. How do you stop two flash sales on the same product from overlapping?

**Answer.** An **exclusion constraint**: `EXCLUDE USING gist (product_id WITH =, active_during WITH &&)` on a `tstzrange` column (with `btree_gist` for the `=`). Unlike a check in the application, it holds for **concurrent** transactions: the second one waits for the first and then fails ([Lesson 6.4](../../level_2/6_postgres_power_types/4_range_types.md)). PostgreSQL 18 adds `PRIMARY KEY (…, valid WITHOUT OVERLAPS)` and temporal foreign keys for history tables ([Lesson 12.3](../../level_3/12_schema_design_at_scale/3_soft_delete_audit_history.md)).

---

## 4. Indexes

### Q17. How does a B-tree index find a row?

**Answer.** A balanced tree of 8 KB pages: from the root through a few internal pages to a leaf page that holds keys in order and the `ctid` (page, item) of each row; then the table page. Three or four page reads even for hundreds of millions of rows. Because the leaves are sorted and linked, the same index serves `=`, ranges, `ORDER BY … LIMIT` and `min`/`max` ([Lesson 9.1](../../level_3/9_indexing/1_how_indexes_work_btree.md)).

### Q18. "I have an index, why isn't it used?"

**Answer.** The usual reasons, roughly in order:

1. **The condition doesn't match the index**: a function on the column, a different type, a leading `%` in `LIKE`.
2. **The planner thinks too many rows match**, so a sequential scan is cheaper (it may be right, or its statistics may be wrong: Q24).
3. **The table is small.**
4. **The operator isn't one the index supports**, or under row-level security the operator isn't leakproof (Q45).

```sql
EXPLAIN (COSTS OFF) SELECT id FROM orders WHERE lower(customer_email) = 'customer42@mail.com';
CREATE INDEX orders_email_lower_idx ON orders (lower(customer_email));
EXPLAIN (COSTS OFF) SELECT id FROM orders WHERE lower(customer_email) = 'customer42@mail.com';
```

```
 Gather
   ->  Parallel Seq Scan on orders
         Filter: (lower(customer_email) = 'customer42@mail.com'::text)

 Bitmap Heap Scan on orders
   Recheck Cond: (lower(customer_email) = 'customer42@mail.com'::text)
   ->  Bitmap Index Scan on orders_email_lower_idx
```

The index on `customer_email` existed all along; the query asked about `lower(customer_email)`. An **expression index** on exactly that expression fixed it ([Lesson 9.2](../../level_3/9_indexing/2_composite_partial_expression_indexes.md)).

### Q19. Column order in a composite index?

**Answer.** Equality columns first, then the range or sort column: `(seller_id, placed_at)` serves `WHERE seller_id = 7 AND placed_at >= …` and `WHERE seller_id = 7 ORDER BY placed_at`. Classically, the index serves conditions on a **leftmost prefix** only.

**PostgreSQL 18 changed that answer.** It can **skip scan** a B-tree: for a condition on `placed_at` alone, it searches the index once per distinct `seller_id`:

```sql
EXPLAIN (ANALYZE, COSTS OFF, TIMING OFF, BUFFERS)
SELECT id FROM orders WHERE placed_at >= '2026-06-01' AND placed_at < '2026-06-02';
```

```
 Bitmap Heap Scan on orders (actual rows=720.00 loops=1)
   ->  Bitmap Index Scan on orders_seller_placed_idx (actual rows=720.00 loops=1)
         Index Cond: ((placed_at >= '2026-06-01 00:00:00+00'::timestamp with time zone) AND (placed_at < '2026-06-02 00:00:00+00'::timestamp with time zone))
         Index Searches: 498
         Buffers: shared hit=1247 read=264
 Execution Time: 3.017 ms
```

**498 index searches** (one per seller, 500 sellers), 3.0 ms. With a dedicated `(placed_at)` index: 1 search, 14 buffers, **0.14 ms**. With 200,000 distinct values in the leading column, the planner didn't skip at all and scanned the table. So: skip scan rescues queries on a non-leading column when the leading column has **few distinct values**; it doesn't replace an index designed for the query. Saying this in an interview shows you're current.

### Q20. Partial and expression indexes: examples?

**Answer.** **Partial**: `CREATE INDEX … ON email_jobs (run_after, id) WHERE status = 'pending'` indexes only the few rows the workers look for; smaller, cheaper to maintain. The query's `WHERE` must imply the index's. **Expression**: `(lower(email))` for case-insensitive lookups, or a unique one for case-insensitive uniqueness. The expression must be `IMMUTABLE`: `unaccent()` isn't, so ShopNest wraps it with an explicit dictionary ([Lessons 9.2](../../level_3/9_indexing/2_composite_partial_expression_indexes.md), [16.2](../16_ecosystem_and_app_integration/2_extensions.md)).

**Trap:** a partial index doesn't serve a foreign key check (Q13).

### Q21. What is an index-only scan, and why does it sometimes still read the table?

**Answer.** If an index contains every column a query needs (key columns plus `INCLUDE` columns), PostgreSQL can answer from the index, **if** the table page is marked all-visible in the **visibility map**; otherwise it must check the row's visibility in the table (`Heap Fetches`). `VACUUM` sets those bits.

```sql
-- a freshly loaded copy: nothing vacuumed yet
EXPLAIN (ANALYZE, COSTS OFF, TIMING OFF, SUMMARY OFF) SELECT placed_at FROM ios WHERE seller_id = 7;
VACUUM ios;
EXPLAIN (ANALYZE, COSTS OFF, TIMING OFF, SUMMARY OFF) SELECT placed_at FROM ios WHERE seller_id = 7;
```

```
 Bitmap Heap Scan on ios (actual rows=400.00 loops=1)
   Heap Blocks: exact=400
   Buffers: shared hit=400 read=4

 Index Only Scan using ios_seller_placed_idx on ios (actual rows=400.00 loops=1)
   Heap Fetches: 0
   Buffers: shared hit=5
```

Before `VACUUM` the planner didn't even try an index-only scan (400 table pages); after it, **5 buffers**. On a busy table, many `Heap Fetches` mean autovacuum is behind ([Lesson 9.4](../../level_3/9_indexing/4_covering_indexes_index_only_scans.md)).

### Q22. GIN, GiST, BRIN, hash: when?

**Answer.**

| Index | For | ShopNest |
|---|---|---|
| **GIN** | Many values per row: `jsonb`, arrays, `tsvector`, trigrams | Product search, attributes, typo-tolerant search ([16.2](../16_ecosystem_and_app_integration/2_extensions.md)) |
| **GiST** | Ranges, geometry, exclusion constraints, nearest-neighbour (`<->`) | Flash sales, pickup points near me: 76 → 2.3 ms |
| **BRIN** | Huge tables physically ordered by the column (append-only logs) | 24 kB instead of an 11 MB B-tree, **only** if `correlation` is near ±1 |
| **Hash** | `=` only, long keys | Rarely worth it |
| **HNSW** (pgvector) | Nearest neighbours of embeddings | 11 ms → 0.6 ms, approximate ([16.3](../16_ecosystem_and_app_integration/3_pgvector_ai_search.md)) |

([Lesson 9.3](../../level_3/9_indexing/3_gin_gist_brin_hash.md))

### Q23. Can you have too many indexes?

**Answer.** Yes: every index is updated on every insert and on every update of its columns, takes memory, and blocks HOT updates (Q37) if it covers an updated column. Six extra indexes made 100,000 inserts **4× slower** and the indexes **twice the size of the table**. Find unused ones in `pg_stat_user_indexes` (`idx_scan = 0`), but exclude primary keys, unique and exclusion indexes (they enforce rules even if never scanned), check since when the counters run (`stats_reset`) and check the replicas, where reads may happen ([Lesson 9.5](../../level_3/9_indexing/5_index_pitfalls.md)). ShopNest's load test showed the biggest "unused" indexes were constraints ([Lesson 17.2](2_load_test_and_optimize.md)).

---

## 5. Query performance

### Q24. How do you read `EXPLAIN ANALYZE`?

**Answer.** Use `EXPLAIN (ANALYZE, BUFFERS)`. Read from the innermost node outwards. For each node, compare the **estimated** rows with the **actual** rows (a factor of 10 or more is the most common cause of a bad plan); multiply per-loop figures by `loops`; look at **buffers** (`shared hit` from cache, `read` from disk) rather than only milliseconds; and look for `temp read/written` (a sort or hash spilled to disk: `work_mem`). For writes, wrap it in `BEGIN … ROLLBACK`: `ANALYZE` really executes the statement ([Lesson 10.1](../../level_3/10_query_optimization/1_explain_analyze.md)).

**Follow-up:** *"The estimates are wrong. Now what?"* `ANALYZE` the table; for correlated columns (city and district, category and material), **extended statistics**: `CREATE STATISTICS … (dependencies, mcv) ON a, b FROM t`. Misestimates of 5× to 1,000× on correlated columns disappeared ([Lesson 10.3](../../level_3/10_query_optimization/3_statistics_planner.md)).

### Q25. Nested loop, hash join, merge join?

**Answer.** **Nested loop**: for each outer row, look up the inner side, ideal when the outer side is small and the inner side indexed (and the only choice for non-equality joins). **Hash join**: build a hash table of the smaller side, probe it with the other; good for large equality joins, watch `Batches > 1` (spilling). **Merge join**: both sides sorted on the key (by an index or a sort), then merged; good for very large inputs already in order ([Lesson 10.2](../../level_3/10_query_optimization/2_scan_and_join_strategies.md)).

**Trap:** turning plan types off (`enable_nestloop = off`) is for testing a hypothesis in development, never a fix.

### Q26. How do you find the queries worth optimizing?

**Answer.** `pg_stat_statements`, sorted by **`total_exec_time`**: the queries that use the most time overall, which is often a fast query called millions of times rather than the slowest one. Then `mean_exec_time` for user-facing latency, `calls` for N+1 storms, `temp_blks_written` for spills. `auto_explain` captures the plans of the slow ones with their real parameters ([Lesson 10.5](../../level_3/10_query_optimization/5_pg_stat_statements.md)).

**ShopNest:** in the load test, **two statements used 96.6%** of all database time; fixing them took throughput from **313 to 4,365 transactions/s** ([Lesson 17.2](2_load_test_and_optimize.md)).

### Q27. Why is `OFFSET` pagination slow, and what's the alternative?

**Answer.** `OFFSET 140000` still reads and throws away 140,000 rows, and rows shift between pages when data changes. **Keyset pagination** remembers the last row seen: `WHERE (created_at, id) < ($1, $2) ORDER BY created_at DESC, id DESC LIMIT 20`, served by an index on `(created_at, id)`. It was **617× faster** at offset 140,000 and doesn't skip or repeat rows ([Lesson 10.4](../../level_3/10_query_optimization/4_rewriting_slow_queries.md)).

**Follow-up:** *"And the total count?"* Usually not needed: fetch `LIMIT 21` to know there's a next page.

### Q28. What is the N+1 problem?

**Answer.** One query for a list, then one more per item (an ORM loading each order's items lazily): 1 + N round trips. Fix with one query per level (`WHERE order_id = ANY($1)`) or one query with `LEFT JOIN LATERAL … json_agg` ([Lesson 10.4](../../level_3/10_query_optimization/4_rewriting_slow_queries.md)). In `pg_stat_statements` it shows up as a cheap query with an enormous `calls` count.

---

## 6. Transactions and concurrency

### Q29. What does ACID mean in PostgreSQL terms?

**Answer.** **Atomicity**: all of a transaction or none (an error aborts it; `COMMIT` then becomes `ROLLBACK`). **Consistency**: constraints hold at every commit. **Isolation**: concurrent transactions don't see each other's uncommitted work (Q31). **Durability**: `COMMIT` returns only after the WAL is flushed to disk (Q40). Plus: DDL is transactional too, which makes migrations all-or-nothing ([Lesson 7.1](../../level_2/7_transactions_data_integrity/1_transactions_acid.md)).

### Q30. Explain MVCC.

**Answer.** PostgreSQL keeps **several versions** of a row. Each version records the transaction that created it (`xmin`) and the one that deleted or replaced it (`xmax`). An `UPDATE` writes a new version and expires the old one; a query sees the versions its **snapshot** allows. Consequences: readers never block writers and writers never block readers; old versions stay until `VACUUM` removes them; a long-running transaction keeps them all alive.

```sql
SELECT ctid, xmin, xmax, email FROM customers WHERE id = 2;
UPDATE customers SET email = 'b2@x.com' WHERE id = 2;
SELECT ctid, xmin, xmax, email FROM customers WHERE id = 2;
```

```
 ctid  | xmin | xmax |  email
-------+------+------+---------
 (0,2) |  755 |    0 | b@x.com
 ctid  | xmin | xmax |  email
-------+------+------+----------
 (0,7) |  761 |    0 | b2@x.com
```

A new physical location (`ctid`), a new creating transaction: a new row. The old version at `(0,2)` is still in the page, now dead ([Lesson 11.1](../../level_3/11_concurrency_internals/1_mvcc_explained.md)).

### Q31. Isolation levels: which anomalies does each prevent?

**Answer.** PostgreSQL has three real ones (`READ UNCOMMITTED` behaves as `READ COMMITTED`):

| Level | Snapshot | Prevents | Still possible |
|---|---|---|---|
| `READ COMMITTED` (default) | New one per **statement** | Dirty reads | Non-repeatable reads, lost updates (read-then-write in the app), write skew |
| `REPEATABLE READ` | One per **transaction** | + non-repeatable reads, phantoms, lost updates (as an error) | Write skew |
| `SERIALIZABLE` | One per transaction + predicate tracking | All of them | (Retries) |

```sql
BEGIN ISOLATION LEVEL REPEATABLE READ;
SELECT stock FROM products WHERE id = 2;
SELECT dblink_exec('b', 'UPDATE products SET stock = 7 WHERE id = 2');   -- another session commits
SELECT stock AS still_sees FROM products WHERE id = 2;
UPDATE products SET stock = stock - 1 WHERE id = 2;
```

```
 stock
-------
    10
 still_sees
------------
         10
ERROR:  could not serialize access due to concurrent update
```

The application must **retry the whole transaction** on `40001` ([Lesson 11.2](../../level_3/11_concurrency_internals/2_isolation_levels.md)).

### Q32. Two customers buy the last item at once. How do you not oversell?

**Answer.** Not by reading the stock, checking it in the app and writing the new value: that's a **lost update**, even inside a transaction.

```sql
BEGIN;
SELECT stock FROM products WHERE id = 1;                                 -- A reads 10, will write 9
SELECT dblink_exec('b', 'UPDATE products SET stock = 9 WHERE id = 1');   -- B also read 10, wrote 9, committed
UPDATE products SET stock = 9 WHERE id = 1;                              -- A writes its 9
COMMIT;
SELECT stock AS after_two_sales FROM products WHERE id = 1;
```

```
 after_two_sales
-----------------
               9
```

Two sales, one taken from stock. The fix is a **conditional update** that does the check and the write in one statement:

```sql
UPDATE products SET stock = stock - 1 WHERE id = 1 AND stock >= 1 RETURNING stock;
```

```
 stock
-------
     9
 after_two_sales
-----------------
               8
```

In `READ COMMITTED`, a second update that waited for the first **re-reads the new row and re-checks the `WHERE`**; if the stock ran out it updates 0 rows, which the app reports as "sold out". A `CHECK (stock >= 0)` backs it up ([Lessons 2.3](../../level_1/2_sql_basics/3_insert_update_delete.md), [11.2](../../level_3/11_concurrency_internals/2_isolation_levels.md)).

**ShopNest:** 50 customers, 10 lamps: **exactly 10 sold**, 40 clean "sold out" responses. Prisma's natural read-check-write version **sold 50 lamps from a stock of 10** ([Lesson 16.1](../16_ecosystem_and_app_integration/1_postgres_with_nodejs.md)).

**Follow-up:** *"And under heavy load on one product?"* One hot row commits about once per WAL flush: **193 sales/s**; splitting the stock across 8 rows gave **785/s** ([Lesson 17.2](2_load_test_and_optimize.md)).

### Q33. What is a deadlock, and how do you prevent it?

**Answer.** Two transactions each wait for a lock the other holds. PostgreSQL checks for a cycle after `deadlock_timeout` (1 s) and cancels one transaction with `40P01`:

```sql
-- c1 has updated product 1, c2 product 2; now each updates the other one
SELECT dblink_send_query('c1', 'UPDATE products SET stock = stock WHERE id = 2');
SELECT dblink_send_query('c2', 'UPDATE products SET stock = stock WHERE id = 1');
```

```
 c1_error
 ERROR:  deadlock detected
 DETAIL:  Process 91 waits for ShareLock on transaction 801; blocked by process 92.
 Process 92 waits for ShareLock on transaction 800; blocked by process 91.
 c2 | UPDATE 1
```

**Prevention:** take locks in **one consistent order** everywhere (by id, by table); retry `40P01` like `40001` ([Lesson 11.4](../../level_3/11_concurrency_internals/4_deadlocks.md)).

**ShopNest:** checkout locked products in cart order, and deadlocks **emptied the connection pool** (4 of 100 checkouts succeeded); sorting by seller, then product id: 100 of 100 ([Lesson 16.1](../16_ecosystem_and_app_integration/1_postgres_with_nodejs.md)).

### Q34. How do you build a job queue in PostgreSQL?

**Answer.** A table of jobs, and workers that claim them with **`FOR UPDATE SKIP LOCKED`**: `UPDATE jobs SET status = 'processing' … WHERE id IN (SELECT id … WHERE status = 'pending' ORDER BY run_after LIMIT 10 FOR UPDATE SKIP LOCKED) RETURNING …`, commit, do the work, record the result. `SKIP LOCKED` lets workers pass over each other's rows instead of waiting. A reaper returns jobs from crashed workers; delivery is **at least once**, so jobs must be idempotent ([Lesson 11.3](../../level_3/11_concurrency_internals/3_locking.md)).

**Follow-up:** *"Polling is wasteful."* `LISTEN`/`NOTIFY` as a doorbell (Q55): email delay **p95 852 → 58 ms**.

### Q35. Advisory locks: what for?

**Answer.** Locks on **numbers** your application gives meaning to, not on rows. Typical uses: make sure only one copy of a cron job runs (`pg_try_advisory_lock`), serialize work per customer without a lock row. Session locks survive `COMMIT`; transaction locks (`pg_advisory_xact_lock`) end with it. Trap: behind PgBouncer's **transaction** pooling, session locks are shared by whoever gets the connection: two copies of a cron job both got the same lock ([Lessons 11.5](../../level_3/11_concurrency_internals/5_advisory_locks.md), [15.2](../15_performance_tuning_ops/2_connection_pooling_pgbouncer.md)).

### Q36. What does "idle in transaction" mean, and why is it dangerous?

**Answer.** A session that ran `BEGIN` (and maybe some statements) and then stopped sending commands without `COMMIT` or `ROLLBACK`. It holds its locks, and its snapshot prevents `VACUUM` from removing dead rows **in every table of the cluster**. The usual cause is application code that opened a transaction and then waited on something else (an HTTP call, a user).

**ShopNest:** an admin panel left idle in a transaction for 86 s blocked checkout's payment; in another database, a 20-row table grew to **188,771 dead rows** meanwhile. Defences: `idle_in_transaction_session_timeout`, an alert on long transactions, `pg_terminate_backend` ([Lessons 11.1](../../level_3/11_concurrency_internals/1_mvcc_explained.md), [15.3](../15_performance_tuning_ops/3_monitoring.md)).

---

## 7. Maintenance and internals

### Q37. `VACUUM`, `VACUUM FULL`, autovacuum: what's the difference?

**Answer.** `VACUUM` removes dead row versions so their space can be **reused**, updates the visibility map (Q21), and freezes old rows (Q39); it runs alongside normal traffic. It doesn't return space to the operating system (except empty pages at the end). `VACUUM FULL` rewrites the table compactly, under an `ACCESS EXCLUSIVE` lock: nothing can even read it meanwhile. Autovacuum runs `VACUUM` when a table has `50 + 20%` of its rows dead, by default, which is far too late for large tables: tune per table.

**ShopNest:** after deleting 90% of a table, `VACUUM` left it at **38 MB** (89.8% free); `VACUUM FULL` took it to **3.9 MB**, locked. In production use `pg_repack` ([Lesson 11.6](../../level_3/11_concurrency_internals/6_vacuum_autovacuum_bloat.md)).

**Follow-up:** *"What are HOT updates?"* When an update changes no indexed column and the new version fits in the same page, no index entries are added (Heap-Only Tuple). A `fillfactor` of 85–90 leaves room: **100% of updates HOT with fillfactor 85, none with 100**.

### Q38. What is TOAST?

**Answer.** Values larger than about 2 KB are compressed and/or moved out of the row into a separate TOAST table, in chunks. Unchanged TOAST values aren't rewritten when the row is updated, and aren't read unless selected. Cost: reading a toasted value means extra lookups. A 3 KB pgvector embedding went to TOAST, and exact search read **60,152 buffers** instead of 10,000 inline (63 ms vs 14 ms) ([Lessons 11.7](../../level_3/11_concurrency_internals/7_wal_and_storage_internals.md), [16.3](../16_ecosystem_and_app_integration/3_pgvector_ai_search.md)).

### Q39. What is transaction ID wraparound?

**Answer.** Transaction IDs are 32-bit and compared in a circle, so a row's `xmin` older than about 2 billion transactions would suddenly look like the future. `VACUUM` prevents it by **freezing** old rows. If freezing falls behind, PostgreSQL first forces anti-wraparound vacuums and, near the limit, stops assigning new transaction IDs to protect the data. Monitor `age(datfrozenxid)`, let anti-wraparound vacuums finish, and watch for things that block vacuum: long transactions, abandoned replication slots, prepared transactions ([Lesson 11.6](../../level_3/11_concurrency_internals/6_vacuum_autovacuum_bloat.md)).

### Q40. What is the WAL, and what does `COMMIT` wait for?

**Answer.** The **write-ahead log** records every change before the changed data pages may be written. `COMMIT` returns once the transaction's WAL is flushed (`fsync`) to disk; the data pages are written later by the checkpointer. After a crash, PostgreSQL replays the WAL from the last checkpoint. The same WAL feeds replication and point-in-time recovery.

**Follow-ups:**

- *"`synchronous_commit = off`?"* `COMMIT` returns before the flush: much faster (250× on a slow disk), and in a crash **2,001 acknowledged commits were lost**, without corruption. Fine per transaction for data you can lose (clickstream), never for orders.
- *"Full-page writes?"* The first change to a page after a checkpoint logs the whole page: **13.9 MB vs 283 KB** of WAL for the same update. `wal_compression` and fewer checkpoints help ([Lesson 11.7](../../level_3/11_concurrency_internals/7_wal_and_storage_internals.md)).
- *"Never turn off `fsync`."* It can corrupt the database in a crash.

---

## 8. Schema design at scale

### Q41. When do you partition a table?

**Answer.** When you need to **manage** data by ranges: drop old months instantly (retention), keep the hot part small, vacuum and index per partition. Not primarily for query speed: pruning helped a month's revenue query a little (22 ms → 17 ms), and queries without the partition key visit every partition. Every primary key and unique constraint must include the partition key. Keep the number of partitions sensible: 730 daily partitions took **8.9 ms to plan** a query that 24 monthly ones planned in 0.3 ms ([Lesson 12.1](../../level_3/12_schema_design_at_scale/1_partitioning.md)).

**Follow-up:** *"Time-series at scale?"* Partitioning plus compression and continuous aggregates (TimescaleDB): a 60-day report took 415 ms with or without partitions, **114 ms compressed**, under 1 ms from a rollup ([Lesson 16.5](../16_ecosystem_and_app_integration/5_timeseries_and_analytics.md)).

### Q42. How do you add a column or an index to a huge table without downtime?

**Answer.** Know which locks each change takes and how long it holds them:

- `ADD COLUMN` nullable or with a constant default: instant (metadata only). A volatile default rewrites the table.
- Indexes: `CREATE INDEX CONCURRENTLY` (no write lock, slower, can leave an `INVALID` index on failure).
- Constraints: `NOT VALID` first, `VALIDATE` later (validation doesn't block writes); since PostgreSQL 18 also for `NOT NULL`.
- Type changes that rewrite: new column, sync trigger, batched backfill, switch.
- **Every migration sets `lock_timeout`** and retries.

The last point is the one interviewers wait for: a 9 ms `ALTER TABLE` that **waits** for a lock queues every later query behind it. A checkout waited **10 seconds** behind a migration that was itself waiting for a long-running report ([Lesson 12.4](../../level_3/12_schema_design_at_scale/4_zero_downtime_migrations.md)).

### Q43. Why do you need a connection pooler?

**Answer.** Each PostgreSQL connection is an operating-system process with its own memory, and opening one costs a fork plus authentication. Thousands of mostly idle connections waste memory and CPU; a new connection per request was **200× slower** than reusing one. An application pool (`pg.Pool`) reuses connections per process; **PgBouncer** in transaction mode shares a few server connections among many clients: **2,000 clients on 20 server connections**. The price of transaction mode: session state doesn't survive (session `SET`, session advisory locks, `LISTEN`, SQL `PREPARE`) ([Lesson 15.2](../15_performance_tuning_ops/2_connection_pooling_pgbouncer.md)).

**Trap:** "raise `max_connections` to 5,000". Memory per connection and lock contention grow with it.

### Q44. How would you build multi-tenancy?

**Answer.** Three models: a database per tenant (strongest isolation, hardest to operate at hundreds of tenants), a schema per tenant (a catalog that grows with tenants × tables: 1,000 tenants of 6 tables made 28,000 relations), or **shared tables with a tenant column**, ShopNest's choice. With shared tables: the tenant column leads the important indexes, uniqueness is per tenant (`UNIQUE (seller_id, sku)`), composite foreign keys stop cross-tenant references, and **row-level security** makes the database enforce the tenant filter ([Lessons 12.2](../../level_3/12_schema_design_at_scale/2_multi_tenancy_patterns.md), [13.2](../../level_4/13_security/2_row_level_security.md)).

**Follow-up:** *"Big tenants?"* They get different plans; a cached generic plan made the biggest seller's query 201 ms instead of 71 ms (`plan_cache_mode`).

---

## 9. Security

### Q45. What are the pitfalls of row-level security?

**Answer.**

- **Who it doesn't apply to**: superusers, `BYPASSRLS` roles, and the **table owner**. The application must connect as a role that owns nothing.
- **Permissive policies are OR-ed**: a storefront policy meant for shoppers showed one seller every seller's products. Restrictive policies are AND-ed.
- **What it doesn't reach**: materialized views, `SECURITY DEFINER` functions, copies of the data (a backup role without `BYPASSRLS` made `pg_dump` produce **empty tables** and succeed).
- **Performance**: non-leakproof operators (`LIKE`, `@>`, `@@`) can't use their indexes under RLS (0.56 → 29 ms); OR-ed policies made an index useless (**497 ms** → 15.6 ms once the query named the tenant).

([Lessons 13.2](../13_security/2_row_level_security.md), [14.1](../14_backup_replication_ha/1_pg_dump_pg_restore.md), [17.2](2_load_test_and_optimize.md))

### Q46. How do you design database roles for an application?

**Answer.** One role per job, least privilege: an **owner** that runs migrations; an **application** role that owns nothing and gets only the privileges it needs (column-level where it matters: orders may change only `status`); a **jobs** role; **read-only** roles for analysts; people log in as themselves. Revoke `PUBLIC`'s defaults (`EXECUTE` on functions, `CONNECT`, `TEMPORARY`).

**ShopNest:** with the API connected as the owner, one injected statement disabled the audit trigger, erased the audit rows, truncated payments and dropped a table. Ownership powers can't be revoked; only not being the owner prevents them ([Lesson 13.1](../13_security/1_roles_privileges.md)).

### Q47. How do you prevent SQL injection?

**Answer.** Never build SQL text from input. Pass values as **parameters** (`$1` with a values array): the server parses the statement before it receives the values, so a value can never become code. Identifiers (column names, sort order) can't be parameters: map user choices to an **allow-list** of your own SQL fragments. In PL/pgSQL, `format('%I')` for names and `EXECUTE … USING` for values. Escaping by hand is not a fix. Values from your own tables count as input too (second-order injection) ([Lesson 13.4](../13_security/4_sql_injection_prevention.md)).

**Follow-up:** *"Defence in depth?"* The app role owns nothing, a `statement_timeout`, generic error messages, alerts on syntax errors from the app role.

### Q48. `SECURITY DEFINER`: what is it, and what's the risk?

**Answer.** The function runs with its **owner's** privileges, which lets the app do one specific privileged thing (write the audit log, process a payment) without the privilege itself. Risks: the function body is now a security boundary, so it must check everything; and **`search_path`**: without `SET search_path = pg_catalog, pg_temp`, a caller can create a temporary table or function that shadows a real one. Grant `EXECUTE` narrowly ([Lesson 13.1](../13_security/1_roles_privileges.md)).

### Q49. Is `sslmode=require` enough?

**Answer.** No. It encrypts, but doesn't check **who** the server is: in the lab the API sent a customer's details, encrypted, to an impostor server. `verify-full` (a CA certificate and the host name) stopped it. Add `channel_binding=require` or `require_auth=scram-sha-256` ([Lesson 13.3](../13_security/3_pg_hba_ssl_secrets.md)).

---

## 10. Backup, replication, high availability

### Q50. `pg_dump` vs physical backups: what are RPO and RTO?

**Answer.** **RPO**: how much data you may lose (time since the last recoverable point). **RTO**: how long recovery may take. `pg_dump` is a **logical** copy of one database at the moment it started: portable across major versions, easy to restore one table, but restores are slow (indexes rebuilt) and the RPO is the time since the last dump. **Physical** backups (`pg_basebackup`, pgBackRest) copy the whole server; with **WAL archiving** they allow **point-in-time recovery** to any moment, so the RPO is seconds. A backup you haven't restored is a hope, not a backup: test restores on a schedule ([Lessons 14.1](../14_backup_replication_ha/1_pg_dump_pg_restore.md), [14.2](../14_backup_replication_ha/2_pitr_wal_archiving.md)).

**Follow-up:** *"Someone ran a bad `DELETE` at 14:31."* Restore to the side, to just before it: a **time** target at 14:30:59 would have lost 10 transactions; a **transaction-id** target (`--type=xid --target-exclusive`) lost none. Then copy the rows back.

### Q51. Synchronous or asynchronous replication?

**Answer.** **Asynchronous**: the primary doesn't wait for replicas; a failover can lose the last committed transactions. In the lab, a **confirmed $2,500 order vanished** in a failover and its id went to another customer. **Synchronous**: a commit waits until a standby has the WAL; no loss, one network round trip per commit, and with a single synchronous standby down, **commits hang**. The answer is usually a quorum: `synchronous_standby_names = 'ANY 1 (db2, db3)'`, so one replica down doesn't stop writes ([Lessons 14.3](../14_backup_replication_ha/3_streaming_replication.md), [14.5](../14_backup_replication_ha/5_high_availability_failover.md)).

### Q52. Why didn't the user see the order they just placed?

**Answer.** The read went to a replica that hadn't replayed the commit yet. A healthy replica missed a just-committed order **99 times out of 100**. Options: read your own writes from the primary, wait for the replica to reach the commit's LSN, or keep a short "recently written" window that reads from the primary ([Lesson 14.3](../14_backup_replication_ha/3_streaming_replication.md)). Lag is measured in bytes (`pg_wal_lsn_diff`); time-based lag columns can mislead.

### Q53. Is a replica a backup?

**Answer.** No. It replays every change, including the mistakes: a `TRUNCATE` reached the replica in milliseconds. Replicas are for availability and read scaling; backups with PITR are for recovering from mistakes ([Lesson 14.3](../14_backup_replication_ha/3_streaming_replication.md)).

### Q54. How does automatic failover work, and what is split brain?

**Answer.** Failover needs **detect, decide, fence, redirect**. Detection and decision must be made by something that can't disagree with itself: Patroni uses a consensus store (etcd) and a leader key with a TTL; the primary that can't renew its key demotes itself, so two primaries can't both be accepted. **Split brain** is two primaries taking writes: in the lab, promoting a replica by hand while the old primary kept running gave **two different orders with id 1001**. With Patroni, killing the primary cost **32 seconds** of writes and no human; clients reconnect through HAProxy and must retry, idempotently ([Lesson 14.5](../14_backup_replication_ha/5_high_availability_failover.md)).

### Q55. Logical vs physical replication?

**Answer.** **Physical** (streaming): byte-for-byte copy of the whole cluster, same major version, read-only. **Logical**: row changes decoded from the WAL for chosen tables (and columns), into a writable database, across major versions: for analytics copies, change data capture, and upgrades. Not replicated: DDL, sequences (an upgrade's first insert failed with `duplicate key`), large objects. A **replication slot** keeps WAL until its consumer reads it: an abandoned slot fills the disk, so cap it with `max_slot_wal_keep_size` and alert ([Lessons 14.4](../14_backup_replication_ha/4_logical_replication_cdc.md), [15.4](../15_performance_tuning_ops/4_upgrades.md)).

---

## 11. Operations and the ecosystem

### Q56. Which settings do you tune first on a new server?

**Answer.** `shared_buffers` (about 25% of RAM), `work_mem` (per sort or hash **per process**, so small globally and raised per role or per query), `maintenance_work_mem`, `effective_cache_size`, `max_wal_size`, `random_page_cost` on SSDs, and the autovacuum settings. Budget memory before raising anything: `work_mem = 1GB` made one report 10% faster, and **twenty at once got the server OOM-killed**. And check where a value actually comes from (`pg_settings.source`): an `ALTER SYSTEM` was silently overridden by a command-line `-c` ([Lesson 15.1](../15_performance_tuning_ops/1_postgresql_conf_tuning.md)).

### Q57. What do you monitor?

**Answer.** Availability; connections against `max_connections`; long-running and idle-in-transaction sessions; lock waits; replication lag and slots; WAL archiving failures; transaction ID age; dead rows and autovacuum activity; disk; cache hit ratio; and the top queries from `pg_stat_statements`. Each alert should map to a failure you understand, and be **tested**: one rule in the lab could never fire until it was ([Lesson 15.3](../15_performance_tuning_ops/3_monitoring.md)).

### Q58. How do you upgrade to a new major version?

**Answer.** Three ways: **dump and restore** (simple, downtime grows with size), **`pg_upgrade`** (`--link`, or PostgreSQL 18's `--swap`, in seconds regardless of size, with a tested backup as the way back), or **logical replication** to a new server and a short cutover (sync the sequences!). Minor versions are a binary swap and a restart. Check extensions and collation versions (an OS upgrade can silently change sort order and corrupt indexes) ([Lesson 15.4](../15_performance_tuning_ops/4_upgrades.md)).

### Ecosystem, in one breath each

- **`LISTEN`/`NOTIFY`** is a doorbell, not a queue: nothing is stored, and it doesn't work through transaction pooling or on replicas. A transaction that notifies commits **alone**: inserts with `NOTIFY` capped at ~155/s against 4,250/s without; notify after `COMMIT` instead ([Lesson 16.4](../16_ecosystem_and_app_integration/4_listen_notify_queues.md)).
- **pgvector** stores embeddings next to the data; HNSW indexes are approximate (measure recall); filters and RLS change plans; the query must be embedded by the same model ([Lesson 16.3](../16_ecosystem_and_app_integration/3_pgvector_ai_search.md)).
- **Extensions**: trusted ones can be created by a database owner, others need a superuser; keep them in their own schema ([Lesson 16.2](../16_ecosystem_and_app_integration/2_extensions.md)).
- **ORMs**: fine for CRUD, but check what they generate for concurrency, and keep migrations in SQL ([Lesson 16.1](../16_ecosystem_and_app_integration/1_postgres_with_nodejs.md)).

---

## 12. Scenario questions

Senior interviews often give a symptom and listen to how you investigate. Say what you'd look at **first**, what each finding would mean, and what you'd change. Don't jump to a fix.

### S1. "This seller dashboard takes 500 ms. Walk me through it."

1. **Is it the database?** Compare the API's timing with `pg_stat_statements` for that query (`mean_exec_time`, `calls`). If the database is fast, the time is elsewhere (round trips, N+1, the network).
2. **Get the plan with the real parameters**: `EXPLAIN (ANALYZE, BUFFERS)`, as the **same role** the app uses (RLS changes plans), and with the same tenant: a big seller's plan differs from a small one's.
3. **Read it**: where the time goes, estimated vs actual rows, buffers read, a sort spilling to disk.
4. **Fix the cause**, not the symptom.

What ShopNest found when it did exactly this ([Lesson 17.2](2_load_test_and_optimize.md)): the best-sellers query read all 200,022 products (**497 ms**) because two permissive RLS policies were OR-ed, and one side of the OR couldn't use an index. An index alone: 477 ms. Naming the tenant in the query, aggregating first, and a covering index: **15.6 ms**. The category page read 35,724 rows to show 24 because a join hid the constant the planner needed: **28 ms → 0.10 ms**.

### S2. "We deployed a migration and the whole site froze for a minute."

1. **What was the migration waiting for?** An `ALTER TABLE` needs an `ACCESS EXCLUSIVE` lock; if a long query or an idle-in-transaction session holds any lock on the table, the `ALTER` waits, and **every query after it queues behind it**, even plain `SELECT`s.
2. **Evidence**: `pg_stat_activity` with `wait_event_type = 'Lock'`, `pg_blocking_pids()`, the server log with `log_lock_waits`.
3. **Fix**: `SET lock_timeout = '2s'` in every migration, with a retry; kill or wait for the blocker; and do long work (`CONCURRENTLY`, `NOT VALID`, batched backfills) without strong locks.

ShopNest: a 9 ms `ALTER` made checkout wait **10 s** ([Lesson 12.4](../../level_3/12_schema_design_at_scale/4_zero_downtime_migrations.md)).

### S3. "The database disk is filling up. What do you check?"

In order of how often it's the answer:

1. **`pg_wal` size.** WAL kept by an **abandoned replication slot** (`pg_replication_slots`, `wal_status`, `restart_lsn`: a down replica's slot held 338 MB in the lab), by **failing WAL archiving** (`pg_stat_archiver.failed_count`: segments pile up as `.ready`), or `wal_keep_size`.
2. **Bloat**: dead rows that vacuum can't remove because of a long transaction or a slot's `xmin`; tables that `VACUUM` can't shrink (Q37).
3. **Temporary files** from big sorts (`temp_bytes` in `pg_stat_database`).
4. **Logs** (`log_min_duration_statement = 0` on a busy server).
5. Actual data growth: retention that isn't running.

Never delete files in `pg_wal` by hand ([Lessons 14.2](../14_backup_replication_ha/2_pitr_wal_archiving.md), [14.3](../14_backup_replication_ha/3_streaming_replication.md), [11.6](../../level_3/11_concurrency_internals/6_vacuum_autovacuum_bloat.md)).

### S4. "We sold 11 lamps from a stock of 10."

1. **How does the code take stock?** If it reads the stock, checks it in the application, then writes a new value: a lost update (Q32). Look for ORM code doing exactly that (Prisma's version sold 50 from 10).
2. **Is there a constraint?** `CHECK (stock >= 0)` would have turned the 11th sale into an error instead of a wrong number.
3. **Fix**: the conditional `UPDATE … WHERE stock >= $1 RETURNING …`, a `CHECK`, and a test that runs 50 concurrent checkouts against a stock of 10 and expects exactly 10 orders ([Lessons 11.2](../../level_3/11_concurrency_internals/2_isolation_levels.md), [16.1](../16_ecosystem_and_app_integration/1_postgres_with_nodejs.md)).
4. **And idempotency**: double-clicks. An `Idempotency-Key` row inserted first made five double-clicks one order.

---

## 13. A design question

**"Design the database for a marketplace's orders: customers, sellers, products, carts, orders, payments."**

There's no single right schema; the interviewer listens for decisions and reasons. The ones ShopNest made, each a sentence in an interview:

| Decision | ShopNest's choice | Why |
|---|---|---|
| Keys | `bigint` identity inside, `uuidv7()` `public_id` outside | Compact joins; nothing guessable in URLs (3.1) |
| Money | `numeric(12,2)`, totals computed in SQL | Exact (2.1, 16.1) |
| Time | `timestamptz`, UTC, reports in the shop's time zone | Unambiguous moments (5.5) |
| Tenancy | Shared tables, `seller_id`, per-seller uniqueness, composite FKs, RLS | Hundreds of sellers; isolation enforced by the database (12.2, 13.2) |
| Order lines | `order_items` with `unit_price` copied at checkout | The price paid is a fact of the order (3.4, 3.5) |
| Stock | Conditional `UPDATE`, `CHECK (stock >= 0)` | No overselling under concurrency (11.2) |
| Checkout | One transaction, one order per seller, idempotency key, locks in a fixed order | All or nothing; no doubles; no deadlocks (16.1) |
| Payments | Recorded via a `SECURITY DEFINER` function, provider reference unique | The API can't forge them; webhooks are idempotent (8.4, 13.1) |
| Statuses | Lookup table with FK | Statuses are data (6.3) |
| History | Audit log (partitioned by month), price history `WITHOUT OVERLAPS` | Who changed what; price at time T (8.3, 12.1, 12.3) |
| Deletes | Soft delete for products, `RESTRICT` FKs for orders | Orders keep their references (12.3) |
| Async work | `email_jobs` queue in the same transaction, `SKIP LOCKED` workers, `NOTIFY` after commit | No lost or phantom emails (11.3, 16.4) |
| Roles | Owner, API, jobs, read-only, people | Least privilege (13.1) |
| Growth | Partition the audit log by month; analytics on a separate server | Retention by `DROP`; no reporting on the primary (12.1, 14.4) |

Then say what you'd **measure** before believing any of it: a generated data set at the expected size and skew, the API's workload as the real role, `pg_stat_statements` ([Lesson 17.2](2_load_test_and_optimize.md)). And what you'd defer: sharding, a vector database, a message broker, until a measurement asks for them.

---

## 14. Questions to ask them

An interview goes both ways, and good questions show experience:

- "Which PostgreSQL version do you run, and how do you do major upgrades?"
- "How are schema changes deployed? Is there a `lock_timeout` in migrations?"
- "When did you last restore a backup, and how long did it take?"
- "What happens when the primary fails? Has it happened?"
- "Do you use a connection pooler, and in which mode?"
- "What's in `pg_stat_statements`' top five right now?"
- "Who gets paged when the database has a problem?"

The answers tell you how much of this lesson's list you'd be fixing in your first month.

---

## 15. How to practise

1. **Out loud, with a timer.** Pick a question, answer in 60 seconds, then read the answer here and the lesson it links to. What you can't explain without notes, you don't know yet.
2. **Run the demos.** Each takes a minute in the lab container. In an interview, "I've seen `NOT IN` return nothing because of one NULL" beats any definition.
3. **Re-derive the numbers.** Run one experiment from the guide again on your machine: your numbers will differ, the ratios won't. Quote yours.
4. **Mock the scenarios.** Have someone give you a symptom from section 12 and answer only with what you'd look at next; they reveal the finding.
5. **Explain ShopNest.** "Walk me through a project you're proud of" is the most common question of all. Fifteen minutes on ShopNest's schema, one incident (a lost order in a failover, a frozen deploy) and one optimization (313 → 4,365 transactions/s) is a strong answer.

---

## 16. Exercises

Answer each in about a minute, then compare with the solution.

**Q1.** "What's the difference between a primary key and a unique constraint?"

**Q2.** "Why might `SELECT count(*) FROM big_table` be slow in PostgreSQL, and what are the alternatives?"

**Q3.** "Explain what happens, step by step, when you run `UPDATE products SET price = 12 WHERE id = 7`."

**Q4.** "A query is fast in development and slow in production. Why might that be?"

**Q5.** "When would you use `SERIALIZABLE`?"

**Q6.** "Your team wants to store all events in one JSONB column of one table. What do you say?"

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** Both create a unique B-tree index. A **primary key** is also `NOT NULL`, there's only one per table, and it's the default target of foreign keys and of logical replication's replica identity. A **unique constraint** allows NULLs, and by default several of them (NULLs aren't equal), unless `NULLS NOT DISTINCT`; a table can have many. Unique **indexes** can do what constraints can't: expressions (`lower(email)`) and partial uniqueness (`WHERE deleted_at IS NULL`, the soft-delete pattern). ([Lessons 3.1](../../level_1/3_relationships_constraints/1_primary_keys_identity.md), [3.3](../../level_1/3_relationships_constraints/3_constraints.md), [12.3](../../level_3/12_schema_design_at_scale/3_soft_delete_audit_history.md))

**A2.** Because of MVCC there's no single row count: each transaction may see a different number of rows, so `count(*)` must check visibility, reading the table or (with a well-vacuumed table) an index-only scan of the smallest index. Alternatives: an estimate (`reltuples` in `pg_class`, or the planner's row estimate from `EXPLAIN`); a counter table maintained in the same transaction (contention on one row!), or split into several rows; a materialized view or rollup refreshed on a schedule; and asking whether the UI needs an exact number at all ("10,000+").

**A3.** Find the row through the primary key index; lock it (row lock in the tuple's `xmax`); write a **new version** of the row (in the same page if there's room and no indexed column changed: a HOT update, otherwise a new index entry for each index); set the old version's `xmax`; fire triggers (`updated_at`, audit); check constraints; write WAL records for all of it. On `COMMIT`, flush the WAL; the changed page is written to the data file later by the checkpointer. The old version stays until `VACUUM` removes it, once no snapshot can see it. ([Lessons 11.1](../../level_3/11_concurrency_internals/1_mvcc_explained.md), [11.6](../../level_3/11_concurrency_internals/6_vacuum_autovacuum_bloat.md), [11.7](../../level_3/11_concurrency_internals/7_wal_and_storage_internals.md))

**A4.** Different **data** (size and skew: one huge tenant, a value that's rare in dev and common in production), different **statistics** (not analyzed after a load; correlated columns), different **settings** (`work_mem`, `random_page_cost`, `shared_buffers`), a **cold cache**, **concurrency** (locks, CPU, I/O contention that dev never has), **bloat**, different **roles** (RLS in production, a superuser in dev), and **generic plans** for prepared statements. Check by running `EXPLAIN (ANALYZE, BUFFERS)` in production (or a production-sized copy) as the application's role with real parameters. ([Lessons 10.3](../../level_3/10_query_optimization/3_statistics_planner.md), [12.2](../../level_3/12_schema_design_at_scale/2_multi_tenancy_patterns.md), [17.2](2_load_test_and_optimize.md))

**A5.** When a rule spans several rows and no constraint can express it, and transactions could otherwise each see a valid state and together break it (write skew): "at least one admin must stay active", "total allocations may not exceed the budget". `SERIALIZABLE` detects the dangerous pattern and aborts one transaction with `40001`; the application must retry. Prefer a constraint (`UNIQUE`, `EXCLUDE`, `CHECK`) or a single conditional statement when one fits; use `SERIALIZABLE` (or an explicit lock, or an advisory lock per entity) when it doesn't. ([Lessons 11.2](../../level_3/11_concurrency_internals/2_isolation_levels.md), [11.5](../../level_3/11_concurrency_internals/5_advisory_locks.md))

**A6.** Ask what the events are for. If they're queried by time, type and owner, those belong in real columns (types, `NOT NULL`, indexes, statistics, compression); JSONB is right for the part that varies by event type. One table of everything also makes retention a `DELETE` (2.6 s and 262 MB of WAL per 30 days in the lab, and no space returned) unless it's partitioned by time; and high-volume append-only events may belong on an analytics server, not next to checkout. A design: `time`, `event_type`, `session_id`, `customer_id`, `seller_id`, `product_id` as columns, a `properties jsonb` for the rest, partitioned (or a hypertable) by time, compressed and rolled up. ([Lessons 6.1](../../level_2/6_postgres_power_types/1_jsonb.md), [16.5](../16_ecosystem_and_app_integration/5_timeseries_and_analytics.md))

</details>

---

## Summary

- Answer with **mechanism, trade-off, evidence**. Evidence from something you ran (and say it was a lab) is what separates a practitioner from someone who read the documentation.
- The **classic traps** were all demonstrated: `NOT IN` with a NULL returned 0 rows where `NOT EXISTS` returned 2; a filter in `WHERE` turned a `LEFT JOIN` of 600 sellers into 7 rows; `0.1 + 0.2` isn't `0.3` in `float`; a rolled-back insert left a gap in the IDs; `TRUNCATE` rolled back.
- **Indexes**: a function on a column hid its index until an expression index matched it; an index-only scan read 5 buffers instead of 400 table pages, but only after `VACUUM`; and **PostgreSQL 18's skip scan** used a `(seller_id, placed_at)` index for a `placed_at` condition (498 index searches, 3.0 ms, against 0.14 ms with its own index).
- **Concurrency**: read-then-write left 9 lamps after two sales, the conditional `UPDATE` left 8; `REPEATABLE READ` kept seeing 10 and then raised `could not serialize access`; opposite lock orders produced `deadlock detected` and one cancelled transaction.
- **58 questions** across SQL, modeling, indexes, performance, concurrency, internals, scale, security, HA, operations and the ecosystem, each tied to the lesson that measured it; **four scenarios** answered as investigations; **one design question** answered as a list of decisions and reasons.
- The strongest answer to "tell me about a project" is the one you built here: a schema rebuilt from Git in 2 seconds, an order lost in a failover and the fix, and **313 → 4,365 transactions/s** from two measured changes.

That's the end of the guide. ShopNest started as three tables for a small shop and ended as a marketplace with row-level security, point-in-time recovery, automatic failover, search, recommendations and analytics, every piece of it measured. The best next step is to build something of your own with it, and measure that.
