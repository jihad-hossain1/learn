# Lesson 9.3: GIN, GiST, BRIN & Hash Indexes

> **Level:** Advanced · **Time:** about 75 minutes · **Needs:** Lessons 6.1 (JSONB), 6.2 (arrays), 6.4 (ranges), 6.5 (full-text search), 9.1 (B-Tree & `EXPLAIN (ANALYZE, BUFFERS)`)

## What you'll learn

1. Why B-Tree isn't enough when one column holds **many values** (JSONB, arrays, `tsvector`), **ranges**, or **hundreds of millions of append-only log rows**
2. **GIN (Generalized Inverted Index):** how posting lists work, `jsonb_ops` vs `jsonb_path_ops`, and the `fastupdate` pending-list trade-off
3. **GiST (Generalized Search Tree):** ranges (`tstzrange`), exclusion constraints, `btree_gist`, and GIN vs GiST for full-text search
4. **BRIN (Block Range Index):** a **24 kB** index replacing an **11 MB** B-Tree (**460× smaller!**) on append-only logs — and why **physical `correlation`** makes or breaks it
5. **Hash indexes:** crash-safe since PG 10, 3× smaller on long exact-match tokens, and their strict limits
6. A master **Index Selection Guide** covering all five PostgreSQL index types

> 🔄 This lesson uses scratch tables in the `lab` schema (`lab.events_bench`, `lab.jsonb_bench`, `lab.tokens_bench`) so you can measure real sizes and `EXPLAIN (ANALYZE, BUFFERS)` plans without touching `shop.*`.

---

## 1. The ShopNest problems

B-Tree is PostgreSQL's workhorse, but four real ShopNest workloads break B-Tree:

| Workload | Example query | Why B-Tree can't help | Right index |
|---|---|---|---|
| JSONB specs, arrays, full-text search | `attributes @> '{"material":"wood"}'`, `search_vec @@ q` | One row contains **many** keys/words | **GIN** |
| Flash sale windows & exclusion constraints | `active_during && '[...)'`, `EXCLUDE USING ...` | 2D intervals don't have a single 1D sort order | **GiST** |
| 500k–1B row clickstream / audit log | `WHERE created_at >= ... AND created_at < ...` | B-Tree grows huge (11 MB on 500k rows; 20+ GB on 1B rows!) | **BRIN** |
| Long exact-match session/API tokens | `WHERE token = '...'` (96-char strings) | B-Tree stores the full 96-char key in every leaf | **Hash** |

---

## 2. GIN (Generalized Inverted Index)

A **GIN** index works like the index at the back of a textbook: instead of storing one entry per row, it breaks each row's JSONB, array, or `tsvector` into individual **elements/lexemes**, and maps each element to a compressed list of matching **`ctid`s** (called a **posting list**):

```
  'ceramic'   ──▶ [ (0,1), (4,12), (9,3), ... ]
  'lamp'      ──▶ [ (0,12), (0,14), ... ]
  'warm'      ──▶ [ (0,12), (0,15), ... ]
```

That's why we already used GIN on `shop.products.attributes` (Lesson 6.1), `image_paths` (Lesson 6.2), and `search_vec` (Lesson 6.5)!

### 2.1 `jsonb_ops` (default) vs `jsonb_path_ops`

For `jsonb`, GIN offers **two** operator classes:

| Operator class | Supported operators | Index size (50k rows) | Best when… |
|---|---|---|---|
| **`jsonb_ops`** *(default)* | `@>`, `?`, `?|`, `?&`, `@?`, `@@` | `720 kB` | You check key existence (`attributes ? 'warranty'`) |
| **`jsonb_path_ops`** | `@>`, `@?`, `@@` | **`464 kB`** (~35% smaller) | You mostly query containment (`@>`) or JSONPath (`@?`/`@@`) |

Test it yourself on a 50,000-row lab table:

```sql
DROP TABLE IF EXISTS lab.jsonb_bench;
CREATE TABLE lab.jsonb_bench (
    id         int PRIMARY KEY,
    attributes jsonb NOT NULL
);

INSERT INTO lab.jsonb_bench (id, attributes)
SELECT g,
       jsonb_build_object(
           'material',        (ARRAY['ceramic','wood','steel','cotton','glass','bamboo','wool','rattan'])[1 + (g % 8)],
           'color',           (ARRAY['white','black','sage','ivory','rust','olive'])[1 + (g % 6)],
           'wattage',         (g % 20) + 1,
           'dishwasher_safe', (g % 2 = 0)
       )
FROM   generate_series(1, 50000) AS g;

CREATE INDEX jsonb_default_gin_idx  ON lab.jsonb_bench USING gin (attributes);
CREATE INDEX jsonb_path_ops_gin_idx ON lab.jsonb_bench USING gin (attributes jsonb_path_ops);
ANALYZE lab.jsonb_bench;

SELECT pg_size_pretty(pg_relation_size('lab.jsonb_default_gin_idx'))  AS jsonb_ops_size,
       pg_size_pretty(pg_relation_size('lab.jsonb_path_ops_gin_idx')) AS jsonb_path_ops_size;
-- 720 kB | 464 kB
```

### 2.2 GIN's write trade-off & `fastupdate`

Updating **one** row with a 20-word description means updating **20** separate posting lists in a GIN index! To keep `INSERT`/`UPDATE` fast, PostgreSQL enables **`fastupdate = on`** by default:
- New entries are appended to a tiny unsorted **pending list** instead of updating the main GIN tree immediately.
- When the pending list hits `gin_pending_list_limit` (default **4 MB**) — or when `VACUUM` runs — PostgreSQL flushes it into the main tree.
- **Watch out:** on write-heavy tables, a large pending list can cause occasional latency spikes when one unlucky `INSERT` triggers the flush! If you need steady p99 latency on a write-heavy GIN table, either lower `gin_pending_list_limit` or set `WITH (fastupdate = off)` (slower every write slightly, zero flush spikes).

---

## 3. GiST (Generalized Search Tree)

**GiST** organizes data into nested **bounding boxes** (or bounding ranges). It's the right index for:
- **Range types** (`tstzrange`, `daterange`, `int4range`) — `@>`, `&&`, `-|-`, `<<`, `>>`
- **Exclusion constraints** (`EXCLUDE USING gist (...)`, Lesson 6.4 — GIN cannot enforce exclusion constraints!)
- **Geospatial data** (PostGIS: "stores within 5 km", nearest-neighbor `ORDER BY location <-> point`)
- **Full-text search** and **`pg_trgm`** (when write speed matters more than read speed)

### GIN vs GiST for Full-Text Search (and `pg_trgm`)

| | GIN | GiST |
|---|---|---|
| **Lookup speed** | **~3× faster** (exact inverted list) | Slower (lossy signatures → must recheck heap rows) |
| **Write / build speed** | Slower (updates many posting lists) | **Faster** |
| **Index size** | Larger | Smaller |
| **Rule of thumb** | **Default for FTS & JSONB** (read-heavy) | Only if table is write-heavy and searches are rare — or for ranges/geometry |

Remember from Lesson 6.4: when combining `=` on a scalar column (`bigint`, `text`) with `&&` on a range in one GiST index, enable the **`btree_gist`** extension (`CREATE EXTENSION IF NOT EXISTS btree_gist;`).

---

## 4. BRIN (Block Range Index) — the 460× smaller log index

ShopNest's clickstream / audit log receives millions of rows, always appended in **`created_at`** order.

A **BRIN** index does **not** index individual rows! Instead, it divides the table into contiguous chunks of heap pages (default `pages_per_range = 128`, or 1 MB per chunk) and stores **only `(min_value, max_value)`** for each chunk:

```
  Pages    0..31   ──▶  min: 2026-01-01 00:00   max: 2026-01-01 10:55
  Pages   32..63   ──▶  min: 2026-01-01 10:55   max: 2026-01-01 21:50
  ...
  Pages 1248..1279 ──▶  min: 2026-02-15 08:10   max: 2026-02-15 19:05   ◀── ONLY this chunk matches!
```

When you query `2026-02-15 10:00 → 11:00`, BRIN skips **99% of the table** in microseconds!

### 4.1 Real benchmark: 500,000-row `lab.events_bench`

```sql
DROP TABLE IF EXISTS lab.events_bench;
CREATE TABLE lab.events_bench (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    customer_id bigint      NOT NULL,
    event_type  text        NOT NULL,
    created_at  timestamptz NOT NULL
);

INSERT INTO lab.events_bench (customer_id, event_type, created_at)
SELECT 1 + ((g::bigint * 7919) % 50000),   -- scattered customer_id!
       (ARRAY['page_view','add_to_cart','checkout','search'])[1 + (g % 4)],
       timestamptz '2026-01-01 00:00+00' + (g * interval '10 seconds')
FROM   generate_series(1, 500000) AS g;

CREATE INDEX events_created_btree_idx ON lab.events_bench (created_at);
CREATE INDEX events_created_brin_idx  ON lab.events_bench USING brin (created_at)
    WITH (pages_per_range = 32);
CREATE INDEX events_cust_brin_bad_idx ON lab.events_bench USING brin (customer_id);
ANALYZE lab.events_bench;

SELECT pg_size_pretty(pg_relation_size('lab.events_bench'))             AS table_size,
       pg_size_pretty(pg_relation_size('lab.events_created_btree_idx')) AS btree_size,
       pg_size_pretty(pg_relation_size('lab.events_created_brin_idx'))  AS brin_size;
```

```
 table_size | btree_size | brin_size
------------+------------+-----------
 32 MB      | 11 MB      | 24 kB
```

**`11 MB` → `24 kB` — 460× smaller!**

Now drop the B-Tree and query a 1-hour slice with BRIN:

```sql
DROP INDEX lab.events_created_btree_idx;

EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT count(*)
FROM   lab.events_bench
WHERE  created_at >= timestamptz '2026-02-15 10:00+00'
  AND  created_at <  timestamptz '2026-02-15 11:00+00';
```

```
 Aggregate (actual time=0.237..0.238 rows=1 loops=1)
   Buffers: shared hit=34
   ->  Bitmap Heap Scan on events_bench (actual time=0.155..0.224 rows=360 loops=1)
         Recheck Cond: ((created_at >= ...) AND (created_at < ...))
         Rows Removed by Index Recheck: 3576
         Heap Blocks: lossy=32
         ->  Bitmap Index Scan on events_created_brin_idx (actual time=0.019..0.019 rows=320 loops=1)
               Index Cond: ((created_at >= ...) AND (created_at < ...))
 Execution Time: 0.248 ms
```

Look at **`Heap Blocks: lossy=32`**: out of **4,066** table pages, BRIN read **only 32 pages** (`0.248 ms`) and skipped the other 4,034 pages!

### 4.2 ⚠️ The golden rule of BRIN: check `pg_stats.correlation`!

BRIN **only** works when the column's values are physically ordered on disk (`correlation` close to `+1.0` or `-1.0`):

```sql
SELECT attname, round(correlation::numeric, 3) AS corr
FROM   pg_stats
WHERE  schemaname = 'lab'
  AND  tablename  = 'events_bench'
  AND  attname IN ('created_at', 'customer_id')
ORDER  BY attname;
```

```
   attname   | corr
-------------+-------
 created_at  | 1.000
 customer_id | 0.002
```

Watch what happens when you query the scattered `customer_id` (`corr = 0.002`) with BRIN:

```sql
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT count(*) FROM lab.events_bench WHERE customer_id = 42;
```

```
 Aggregate (actual time=21.415..21.416 rows=1 loops=1)
   Buffers: shared read=4066
   ->  Seq Scan on events_bench (actual time=1.191..21.408 rows=10 loops=1)
         Filter: (customer_id = 42)
 Execution Time: 21.425 ms
```

Because every 128-page chunk contains `min ≈ 1` and `max ≈ 50000`, BRIN can't skip a single page — it's completely useless! **Never put BRIN on random UUIDs, scattered foreign keys, or heavily updated tables** (where `UPDATE` moves rows to new pages and destroys physical order).

---

## 5. Hash indexes

A **Hash** index stores a 32-bit hash of the key instead of the key itself.

- **Supports ONLY `=`** (no `<`, `>`, `BETWEEN`, `ORDER BY`, `UNIQUE`, or multi-column indexes!).
- **Crash-safe & replicated since PostgreSQL 10** (old blog posts warning against Hash indexes are outdated).
- **Where it shines:** exact-match lookups on **long strings** (URLs, SHA-256 digests, 100-char API tokens) where a B-Tree would duplicate the full string in every leaf:

```sql
DROP TABLE IF EXISTS lab.tokens_bench;
CREATE TABLE lab.tokens_bench (id int PRIMARY KEY, token text NOT NULL);

INSERT INTO lab.tokens_bench (id, token)
SELECT g, repeat(md5(g::text), 3)   -- 96-character token
FROM   generate_series(1, 50000) AS g;

CREATE INDEX tokens_btree_idx ON lab.tokens_bench (token);
CREATE INDEX tokens_hash_idx  ON lab.tokens_bench USING hash (token);
ANALYZE lab.tokens_bench;

SELECT pg_size_pretty(pg_relation_size('lab.tokens_btree_idx')) AS btree_token_size,
       pg_size_pretty(pg_relation_size('lab.tokens_hash_idx'))  AS hash_token_size;
-- 6504 kB | 2064 kB   (Hash is 3× smaller!)
```

Even so, start with **B-Tree** by default (it supports `UNIQUE`, ranges, and `ORDER BY` too) and reach for **Hash** only when long-string B-Tree size or equality-only lookup overhead actually shows up in your metrics.

---

## 6. Master Index Selection Guide

| Index type | Supported operations | Relative size | Write cost | Best ShopNest use case |
|---|---|---|---|---|
| **B-Tree** *(default)* | `=`, `<`, `>`, `BETWEEN`, `IN`, `IS NULL`, `ORDER BY`, `UNIQUE` | Medium | Low | Primary keys, foreign keys, `placed_at`, `price`, partial `status = 'pending'` |
| **GIN** | `@>`, `?`, `&&`, `@@` (multi-value containment & search) | Medium–Large | High (`fastupdate`) | `products.attributes` (JSONB), `image_paths` (`text[]`), `search_vec` (`tsvector`) |
| **GiST** | `&&`, `@>`, `-|-`, `<->` (nearest neighbor), `EXCLUDE` | Medium | Medium | `flash_sales.active_during` (`tstzrange`), exclusion constraints, PostGIS |
| **BRIN** | `<`, `<=`, `=`, `>=`, `>` on **physically ordered** columns | **Tiny (KB!)** | **Almost zero** | Huge append-only tables (`events`, `audit_log`, sensor logs) by `created_at` |
| **Hash** | `=` **only** | Small on long strings | Low | Exact-match lookups on very long tokens/URLs (non-unique) |

---

## 7. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Putting a BRIN index on a random column (`customer_id`, `uuid`) | Index is ignored or scans 100% of pages (`correlation ≈ 0`) | Check `pg_stats.correlation`; only use BRIN when `abs(correlation)` is near `1.0` |
| Using `jsonb_path_ops` and then querying `attributes ? 'key'` | Index ignored (`Seq Scan`) | Use default `jsonb_ops` for `?` / `?|` / `?&`, or rewrite as `@>` |
| Trying to enforce `EXCLUDE` with GIN | `ERROR: access method "gin" does not support exclusion constraints` | Use **GiST** (plus `btree_gist` for scalar `=`) |
| Putting a huge B-Tree on a 500M-row append-only log's `created_at` | Tens of GB of RAM wasted on an index | Use **BRIN** (megabytes instead of tens of gigabytes) |
| Expecting a Hash index to enforce `UNIQUE` or help `ORDER BY` | `ERROR: access method "hash" does not support unique indexes` | Use **B-Tree** |
| Ignoring `fastupdate` pending-list spikes on write-heavy GIN tables | Occasional multi-second `INSERT` latency spikes | Tune `gin_pending_list_limit`, autovacuum, or `WITH (fastupdate = off)` |

---

## 8. Exercises

Use the `lab.*` tables from sections 2–5.

**Q1.** On `lab.jsonb_bench`, drop `jsonb_default_gin_idx` temporarily (or compare both) and test `WHERE attributes @> '{"material": "wood", "color": "sage"}'` with `EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)`. Which index does it use, and how many buffers does it read?

**Q2.** On `lab.jsonb_bench`, test `WHERE attributes ? 'wattage'` when **only** `jsonb_path_ops_gin_idx` exists. Why does it fall back to a `Seq Scan`?

**Q3.** On `lab.events_bench`, recreate the BRIN index with the default `pages_per_range = 128` (instead of `32`) and re-run the 1-hour `created_at` query with `EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)`. Compare `Heap Blocks: lossy=...` and `brin_size` between `pages_per_range = 32` and `128`.

**Q4.** Check `pg_stats.correlation` on `lab.orders_bench` (from Lesson 9.1) for `id`, `placed_at`, and `customer_id`. Which two columns are good candidates for BRIN, and which one is NOT?

**Q5.** On `lab.tokens_bench`, run `EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)` for `WHERE token = repeat(md5('12345'), 3)` using the Hash index (drop `tokens_btree_idx` first). Then test `WHERE token > repeat(md5('12345'), 3) LIMIT 5` — why can't Hash help?

**Q6.** Why would a BRIN index on `shop.orders.updated_at` degrade over time even if `created_at` stays perfectly correlated?

**Q7.** For each ShopNest query below, pick the **best** index type (B-Tree, GIN, GiST, BRIN, or Hash):
1. `WHERE search_vec @@ websearch_to_tsquery('english', 'warm lamp')`
2. `WHERE active_during @> now()` (on `flash_sales`)
3. `WHERE changed_at >= now() - interval '1 day'` (on a 100M-row append-only `audit_log`)
4. `WHERE customer_id = 42 ORDER BY placed_at DESC LIMIT 10`
5. `WHERE attributes @> '{"dishwasher_safe": true}'`

**Q8.** Clean up `lab.jsonb_bench`, `lab.events_bench`, and `lab.tokens_bench` when you're done (keep `lab.orders_bench` for Lesson 9.4!).

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT count(*)
FROM   lab.jsonb_bench
WHERE  attributes @> '{"material": "wood", "color": "sage"}';
```
Uses `Bitmap Index Scan on jsonb_path_ops_gin_idx` (smaller & faster than `jsonb_ops` for `@>`).

**A2.** `jsonb_path_ops` only hashes complete key-value paths — it does **not** index standalone key names, so it cannot answer `?` (key exists). Only default `jsonb_ops` supports `?`, `?|`, and `?&`.

**A3.**
With `pages_per_range = 128`, the index is even slightly smaller, **but** `Heap Blocks: lossy=` jumps from `32` to **`128`** (4× more heap pages to scan and recheck!). Smaller `pages_per_range` (e.g., `16` or `32`) gives sharper precision while still keeping the index tiny in KB.

**A4.**
```sql
SELECT attname, round(correlation::numeric, 3) AS corr
FROM   pg_stats
WHERE  schemaname = 'lab'
  AND  tablename  = 'orders_bench'
  AND  attname IN ('id', 'placed_at', 'customer_id');
```
`id` (`1.000`) and `placed_at` (`1.000`) are great BRIN candidates; `customer_id` (`≈ 0`) is **not**.

**A5.** `WHERE token = ...` uses `Index Scan using tokens_hash_idx` (2–3 buffers). `WHERE token > ...` falls back to `Seq Scan` because hashes destroy sort order — Hash indexes **only** support `=`.

**A6.** `created_at` is written once at insert time and never changes, so physical disk order matches timestamp order (`correlation ≈ 1.0`). When an old order gets updated months later, `updated_at` changes to `now()` and MVCC writes the new row version to a brand-new page at the end of the table — mixing old and new timestamps across pages and destroying `updated_at`'s physical correlation!

**A7.**
1. **GIN** (`search_vec`)
2. **GiST** (`active_during`)
3. **BRIN** (`changed_at` on append-only 100M-row log)
4. **B-Tree** composite `(customer_id, placed_at DESC)`
5. **GIN** (`attributes jsonb_path_ops`)

**A8.**
```sql
DROP TABLE IF EXISTS lab.jsonb_bench, lab.events_bench, lab.tokens_bench;
```

</details>

---

## Summary

- **GIN:** inverted posting-list index for multi-value columns (`jsonb`, `text[]`, `tsvector`). Prefer **`jsonb_path_ops`** if you only need `@>` / `@?` / `@@`; watch `fastupdate` on write-heavy tables.
- **GiST:** bounding-box tree for **ranges** (`tstzrange`), **exclusion constraints**, and geospatial data; also a lighter-write alternative to GIN for FTS/trigrams.
- **BRIN:** tiny `(min, max)` block-range summary — **460× smaller than B-Tree** (`24 kB` vs `11 MB`) on huge append-only logs, **only** when `pg_stats.correlation` is near `±1.0`.
- **Hash:** crash-safe `=`-only index; ~3× smaller than B-Tree on very long strings, no `UNIQUE` or `ORDER BY`.

**Next:** [Lesson 9.4: Covering Indexes & Index-Only Scans](4_covering_indexes_index_only_scans.md). Answering queries straight from the index with zero heap fetches using `INCLUDE`, plus how the **Visibility Map** (`VACUUM`) makes Index-Only Scans actually fast.
