# Lesson 9.3: GIN, GiST, BRIN & Hash Indexes

> **Level:** Advanced · **Time:** about 100 minutes · **Needs:** Lessons 9.1 and 9.2, 6.1 (JSONB), 6.4 (ranges and exclusion constraints), 6.5 (full-text search)

## What you'll learn

1. What a B-tree can't search, and which index type can: **many values in one row** (GIN), **overlaps and distances** (GiST), **huge tables in time order** (BRIN), **equality on long strings** (hash)
2. **GIN**: a JSONB search from 16.5 ms to **0.038 ms**, choosing between `jsonb_ops` and `jsonb_path_ops`, and three conditions that look right and don't use it
3. GIN's **pending list**: inserts 11 times faster, and a search that reads **301 index pages instead of 7** until it's flushed
4. **GiST**: "which sale is active now?" and "the 5 nearest pickup points" (67 ms to **0.046 ms**), and `btree_gist`'s `bigint` trap
5. GIN or GiST for text search, measured: GIN was **about 50 times faster** to search, and smaller
6. **BRIN**: a **24 kB** index in place of an 11 MB one, and the two ways it quietly stops working: new pages, and a few late rows
7. **Hash**: three times smaller than a B-tree for 96-character tokens, and what it can't do
8. A table for choosing the right type

> 🔄 This lesson creates its own tables in the `lab` schema and drops them at the end. `lab.orders_bench` stays as Lesson 9.2 left it, for Lesson 9.4.

> 🧪 No migration. All outputs come from PostgreSQL 18.7 with default settings, mostly from the second run of a query. Generated data uses `setseed()`, so you should get the same rows. Your times will differ.

---

## 1. The ShopNest problem

A B-tree sorts whole values. It finds a value, a range of values, or the first ones in order. Four things ShopNest does don't fit:

| Feature | Query | Why a B-tree doesn't help | Index type |
|---|---|---|---|
| Filter by attributes | `attributes @> '{"batch": 42}'` | One row contains many values; you search for one of them | **GIN** |
| Active flash sales, nearest pickup point | `active_during @> now()`, `ORDER BY location <-> …` | Ranges and points have no single order that answers this | **GiST** |
| Clickstream reports | `created_at` between two dates, in a table with billions of rows | It works, but the index gets huge | **BRIN** |
| API tokens | `token = '…'`, 96 characters | It works, but stores every token again | **Hash** |

For the first two you need another type. For the last two, a B-tree works, and another type may be cheaper. You choose the type with `USING`:

```
CREATE INDEX name ON table USING gin (column);
```

---

## 2. GIN: many values in one row

100,000 products with JSONB attributes:

```sql
SELECT setseed(0.42);

CREATE TABLE lab.jsonb_bench (
    id         int PRIMARY KEY,
    attributes jsonb NOT NULL
);
INSERT INTO lab.jsonb_bench (id, attributes)
SELECT g,
       jsonb_build_object(
           'material', (ARRAY['ceramic','wood','steel','cotton','glass','bamboo','wool','rattan'])[1 + floor(random() * 8)::int],
           'color',    (ARRAY['white','black','sage','ivory','rust','olive'])[1 + floor(random() * 6)::int],
           'batch',    1 + floor(random() * 5000)::int,
           'dishwasher_safe', random() < 0.5)
       || CASE WHEN g % 200 = 0 THEN '{"warranty_years": 2}'::jsonb ELSE '{}' END
FROM   generate_series(1, 100000) AS g;
VACUUM ANALYZE lab.jsonb_bench;

SELECT attributes FROM lab.jsonb_bench WHERE id IN (1, 200);
```

```
                                              attributes
-------------------------------------------------------------------------------------------------------
 {"batch": 4684, "color": "sage", "material": "bamboo", "dishwasher_safe": true}
 {"batch": 1167, "color": "sage", "material": "bamboo", "warranty_years": 2, "dishwasher_safe": false}
```

A batch is being recalled. Which products are affected?

```sql
EXPLAIN (ANALYZE) SELECT id FROM lab.jsonb_bench WHERE attributes @> '{"batch": 42}';
```

```
 Seq Scan on jsonb_bench  (cost=0.00..2789.00 rows=10 width=4) (actual time=0.075..16.554 rows=22.00 loops=1)
   Filter: (attributes @> '{"batch": 42}'::jsonb)
   Rows Removed by Filter: 99978
   Buffers: shared hit=1539
 Execution Time: 16.563 ms
```

A B-tree on `attributes` can be created without an error. It takes 12 MB, as much as the table, and doesn't change this plan: it sorts whole documents, and `@>` asks for a part of one.

### 2.1 An inverted index

A **GIN** index (Generalized Inverted Index) works like the index at the back of a book. It takes each row's value apart and stores, for every part, the list of rows that contain it:

```
 batch = 42           →  (87,3), (102,51), (240,17), …
 color = "sage"       →  (0,1), (0,9), (0,14), …
 material = "wood"    →  (0,4), (0,12), (1,2), …
```

(A sketch; the row addresses are made up.)

What the parts are depends on the type: keys and values for `jsonb`, elements for arrays, words for `tsvector`. You've used it for all three (Lessons 6.1, 6.2 and 6.5).

For `jsonb`, there are two **operator classes**, two ways to take a document apart:

```sql
CREATE INDEX jsonb_default_gin_idx  ON lab.jsonb_bench USING gin (attributes);
CREATE INDEX jsonb_path_ops_gin_idx ON lab.jsonb_bench USING gin (attributes jsonb_path_ops);

SELECT relname, pg_size_pretty(pg_relation_size(oid)) AS size
FROM   pg_class
WHERE  relname IN ('jsonb_default_gin_idx', 'jsonb_path_ops_gin_idx');
```

```
        relname         |  size
------------------------+---------
 jsonb_default_gin_idx  | 1840 kB
 jsonb_path_ops_gin_idx | 1360 kB
```

- **`jsonb_ops`**, the default, stores keys and values as separate entries: `batch` and `42`.
- **`jsonb_path_ops`** stores one hash for each path with its value: `batch = 42` together.

```sql
EXPLAIN (ANALYZE) SELECT id FROM lab.jsonb_bench WHERE attributes @> '{"batch": 42}';
```

```
 Bitmap Heap Scan on jsonb_bench  (cost=12.87..50.58 rows=10 width=4) (actual time=0.011..0.030 rows=22.00 loops=1)
   Recheck Cond: (attributes @> '{"batch": 42}'::jsonb)
   Heap Blocks: exact=22
   Buffers: shared hit=25
   ->  Bitmap Index Scan on jsonb_path_ops_gin_idx  (cost=0.00..12.87 rows=10 width=0) (actual time=0.006..0.006 rows=22.00 loops=1)
         Index Cond: (attributes @> '{"batch": 42}'::jsonb)
         Index Searches: 1
         Buffers: shared hit=3
 Execution Time: 0.038 ms
```

**16.5 ms → 0.038 ms.** With both indexes available, PostgreSQL chose `jsonb_path_ops`. With only the default one, the same query read 31 index pages instead of 3 and took 0.25 ms: the entry `batch` points to all 100,000 rows, and it had to be combined with the entry `42`.

| | `jsonb_ops` (default) | `jsonb_path_ops` |
|---|---|---|
| `@>`, `@?`, `@@` | Yes | Yes, and faster |
| `?`, `?\|`, `?&` (does a key exist?) | **Yes** | **No** |
| Size here | 1,840 kB | 1,360 kB |

Do you need `?`? `attributes ? 'warranty_years'` was a `Bitmap Index Scan` with the default class (0.76 ms), and a `Seq Scan` with only `jsonb_path_ops` (12.5 ms). ShopNest filters with `@>` and uses `jsonb_path_ops` (Lesson 6.1).

### 2.2 Several conditions

GIN looks up each part and intersects the lists, in the index, before it touches the table:

| Condition | Rows | Index pages | Table pages | Time |
|---|---:|---:|---:|---:|
| `{"batch": 42}` | 22 | 3 | 22 | 0.04 ms |
| `{"material": "wood", "batch": 42}` | 1 | 9 | **1** | 0.10 ms |
| `{"material": "wood", "color": "sage"}` | 2,050 | 14 | 1,149 | 3.6 ms |
| `{"dishwasher_safe": true}` | 50,112 | 11 | 1,539 | 28.6 ms |

One index covers every combination of attributes. With B-trees you'd need one for each. But the last row shows that Lesson 9.1's rule still applies: half of the products are dishwasher-safe, every table page is read, and a sequential scan (18.6 ms) would have been faster. Expensive GIN searches are usually common values.

### 2.3 Conditions that don't use it

| Condition | Plan | Why |
|---|---|---|
| `attributes ->> 'batch' = '42'` | `Seq Scan` | `->>` returns text; GIN supports `@>`, `?` and jsonpath, not `=` on an extracted value |
| `attributes @@ '$.batch > 4990'` | `Seq Scan` | Entries can be looked up only by equality, not by range |
| `attributes @> '{"batch": "42"}'` | The index, **0 rows** | `"42"` is a string, the data has the number 42 |

The first is the most common one, and easy to miss because the results are correct. For a range, or for a single attribute you filter by constantly, a B-tree on the expression is better: `(((attributes ->> 'batch')::int))` (Lesson 9.2).

A GIN index also returns rows in no useful order, so `ORDER BY … LIMIT` needs a `Sort` on top, and it can't be `UNIQUE`.

### 2.4 The cost of writing, and the pending list

One new row means many entries: about 20 for a product description. Here's a table with 20 random words per row, as `tsvector`s:

```sql
SELECT setseed(0.42);

CREATE TABLE lab.docs_bench (
    id         int PRIMARY KEY,
    search_vec tsvector NOT NULL
);
INSERT INTO lab.docs_bench (id, search_vec)
SELECT g, to_tsvector('simple',
              (SELECT string_agg('word' || (1 + floor(power(random(), 2) * 3000))::int, ' ')
               FROM generate_series(1, 20) WHERE g > 0))
FROM   generate_series(1, 50000) AS g;
VACUUM ANALYZE lab.docs_bench;
```

(`power(random(), 2)` makes some words common and others rare, as in real text. `WHERE g > 0` ties the subquery to the row, so that every row gets different words.)

Adding 20,000 rows to a copy that already has 30,000 (median of three runs):

| Index on `search_vec` | Time |
|---|---:|
| None | 26 ms |
| GIN | **208 ms** |
| GIN, `WITH (fastupdate = off)` | **2,253 ms** |
| GiST (section 3) | 345 ms |

The eleven-fold difference between the two GIN rows comes from **`fastupdate`**, which is on by default: new entries go to an unsorted **pending list**, and are merged into the index together, later. That happens when the list exceeds `gin_pending_list_limit` (4 MB), or when `VACUUM` or autovacuum processes the table.

Until then, **every search reads the whole pending list as well**. Add 5,000 rows and search, with autovacuum turned off for the table so that it can't interfere:

```sql
CREATE TABLE lab.pending_bench (LIKE lab.docs_bench) WITH (autovacuum_enabled = off);
INSERT INTO lab.pending_bench SELECT * FROM lab.docs_bench WHERE id <= 40000;
CREATE INDEX pending_bench_gin_idx ON lab.pending_bench USING gin (search_vec);
INSERT INTO lab.pending_bench SELECT * FROM lab.docs_bench WHERE id > 45000;
ANALYZE lab.pending_bench;

EXPLAIN (ANALYZE) SELECT id FROM lab.pending_bench WHERE search_vec @@ 'word100 & word900'::tsquery;
SELECT gin_clean_pending_list('lab.pending_bench_gin_idx');
EXPLAIN (ANALYZE) SELECT id FROM lab.pending_bench WHERE search_vec @@ 'word100 & word900'::tsquery;
```

The index scan before:

```
   ->  Bitmap Index Scan on pending_bench_gin_idx  (cost=0.00..1271.04 rows=6 width=0) (actual time=1.283..1.284 rows=6.00 loops=1)
         Index Cond: (search_vec @@ '''word100'' & ''word900'''::tsquery)
         Index Searches: 1
         Buffers: shared hit=301
```

`gin_clean_pending_list` moved 294 pages into the index. After it:

```
   ->  Bitmap Index Scan on pending_bench_gin_idx  (cost=0.00..30.04 rows=6 width=0) (actual time=0.025..0.025 rows=6.00 loops=1)
         Index Cond: (search_vec @@ '''word100'' & ''word900'''::tsquery)
         Index Searches: 1
         Buffers: shared hit=7
```

**301 pages → 7, 1.3 ms → 0.03 ms**, with the same six rows. So after a large import into a table with a GIN index, run `VACUUM` or `gin_clean_pending_list()`.

The other side of it: one unlucky `INSERT` fills the list and has to do the merging. I inserted 25,000 rows one at a time:

| | Average | 99 % below | Slowest inserts |
|---|---:|---:|---|
| `fastupdate = on` | **0.058 ms** | 0.09 ms | **50, 49 and 22 ms**, then 0.9 ms |
| `fastupdate = off` | 0.146 ms | 0.21 ms | 0.8 ms |

Three inserts out of 25,000 paid for all the others.

For most tables the default is right. If inserts must be steady, a smaller `gin_pending_list_limit` for that index makes the merges smaller and more frequent: `ALTER INDEX … SET (gin_pending_list_limit = 512)` (in kB).

---

## 3. GiST: overlaps and distances

### 3.1 Which sale is active now?

100,000 sale windows, each between 1 and 48 hours long:

```sql
CREATE TABLE lab.windows_bench (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    product_id    bigint    NOT NULL,
    active_during tstzrange NOT NULL
);
INSERT INTO lab.windows_bench (product_id, active_during)
SELECT 1 + g % 5000, tstzrange(t, t + (1 + g % 48) * interval '1 hour')
FROM  (SELECT g, timestamptz '2026-01-01 00:00+00' + g * interval '5 minutes' AS t
       FROM generate_series(1, 100000) AS g) AS s;
VACUUM ANALYZE lab.windows_bench;

EXPLAIN (ANALYZE)
SELECT id FROM lab.windows_bench WHERE active_during @> timestamptz '2026-06-15 12:00+00';
```

```
 Seq Scan on windows_bench  (cost=0.00..2084.00 rows=300 width=8) (actual time=4.202..8.744 rows=294.00 loops=1)
   Filter: (active_during @> '2026-06-15 12:00:00+00'::timestamp with time zone)
   Rows Removed by Filter: 99706
   Buffers: shared hit=834
 Execution Time: 8.759 ms
```

A B-tree on the range column isn't used for `@>`. Two bounds in a composite B-tree, `(lower(active_during), upper(active_during))`, help a little: 0.73 ms, but reading 185 index pages, because "started before noon on 15 June" matches half of the index (Lesson 9.2, section 2.2: a range in the first column). And it gets worse with every month of history.

A **GiST** index (Generalized Search Tree) is a tree in which every entry **encloses** everything below it:

```
                 [ 1 Jan ……………………………………………… 14 Dec ]
                 /                   |                  \
     [ 1 Jan … 3 Mar ]     [ 2 Jun … 20 Jun ]      [ 1 Oct … ]
                              /          \
              [ 14 Jun … 16 Jun ]    [ 16 Jun … 18 Jun ]        sale windows below
```

A search for 15 June, 12:00 goes only into branches whose range contains that moment. Unlike in a B-tree, ranges at the same level may overlap, so a search may have to follow several branches.

```sql
CREATE INDEX windows_bench_gist_idx ON lab.windows_bench USING gist (active_during);

EXPLAIN (ANALYZE)
SELECT id FROM lab.windows_bench WHERE active_during @> timestamptz '2026-06-15 12:00+00';
```

```
 Bitmap Heap Scan on windows_bench  (cost=14.54..604.46 rows=291 width=8) (actual time=0.085..0.104 rows=294.00 loops=1)
   Recheck Cond: (active_during @> '2026-06-15 12:00:00+00'::timestamp with time zone)
   Heap Blocks: exact=6
   Buffers: shared hit=13
   ->  Bitmap Index Scan on windows_bench_gist_idx  (cost=0.00..14.46 rows=291 width=0) (actual time=0.082..0.082 rows=294.00 loops=1)
         Index Cond: (active_during @> '2026-06-15 12:00:00+00'::timestamp with time zone)
         Index Searches: 1
         Buffers: shared hit=7
 Execution Time: 0.116 ms
```

**8.8 ms → 0.12 ms.** The same index serves `&&` (overlaps) and the other range operators, and it's what enforces "no overlapping sales" in an **exclusion constraint** (Lesson 6.4). GIN can't do that: `access method "gin" does not support exclusion constraints`.

The price is the size: 6,688 kB, as large as the table.

### 3.2 A range and an ID: `btree_gist`

"Sales of product 42 in June" combines an equality with an overlap. GiST doesn't know `bigint`:

```sql
CREATE INDEX windows_bench_product_gist_idx
    ON lab.windows_bench USING gist (product_id, active_during);
```

```
ERROR:  data type bigint has no default operator class for access method "gist"
HINT:  You must specify an operator class for the index or define a default operator class for the data type.
```

The extension `btree_gist` adds the plain types (Lesson 6.4):

```sql
CREATE EXTENSION IF NOT EXISTS btree_gist;
CREATE INDEX windows_bench_product_gist_idx
    ON lab.windows_bench USING gist (product_id, active_during);

EXPLAIN (ANALYZE)
SELECT id FROM lab.windows_bench
WHERE  product_id = 42::bigint
  AND  active_during && tstzrange('2026-06-10 00:00+00', '2026-07-01 00:00+00');
```

```
 Index Scan using windows_bench_product_gist_idx on windows_bench  (cost=0.28..8.30 rows=1 width=8) (actual time=0.015..0.016 rows=1.00 loops=1)
   Index Cond: ((product_id = '42'::bigint) AND (active_during && '["2026-06-10 00:00:00+00","2026-07-01 00:00:00+00")'::tstzrange))
   Index Searches: 1
   Buffers: shared hit=4
 Execution Time: 0.020 ms
```

⚠️ **The `::bigint` matters.** With `product_id = 42`, an `integer`, the condition can't be used for searching. A B-tree compares the two types without trouble; `btree_gist` doesn't. The plan falls back to the other index, finds 6,341 overlapping windows, and removes 6,340 of them in a `Filter`: 1.6 ms, 80 times slower. When a GiST index with an ID seems to do nothing, check the type of the parameter.

### 3.3 The nearest pickup points

GiST can do something no other type here can: return rows **in order of distance**. PostgreSQL has a built-in `point` type, which is enough to show it:

```sql
SELECT setseed(0.42);

CREATE TABLE lab.points_bench (id int PRIMARY KEY, location point NOT NULL);
INSERT INTO lab.points_bench (id, location)
SELECT g, point(round((random() * 100)::numeric, 3)::float8,
                round((random() * 100)::numeric, 3)::float8)
FROM   generate_series(1, 100000) AS g;
CREATE INDEX points_bench_gist_idx ON lab.points_bench USING gist (location);
VACUUM ANALYZE lab.points_bench;

SELECT id, location, round((location <-> point(50, 50))::numeric, 3) AS distance
FROM   lab.points_bench
ORDER  BY location <-> point(50, 50)
LIMIT  5;
```

```
  id   |    location     | distance
-------+-----------------+----------
 87603 | (50.027,49.976) |    0.036
 58224 | (50.091,50.026) |    0.095
 85989 | (50.077,49.707) |    0.303
 99595 | (49.775,50.257) |    0.342
 53873 | (50.158,50.403) |    0.433
```

Its plan:

```
 Limit  (cost=0.28..0.71 rows=5 width=60) (actual time=0.032..0.038 rows=5.00 loops=1)
   Buffers: shared hit=9
   ->  Index Scan using points_bench_gist_idx on points_bench  (cost=0.28..8518.28 rows=100000 width=60) (actual time=0.032..0.037 rows=5.00 loops=1)
         Order By: (location <-> '(50,50)'::point)
         Index Searches: 1
         Buffers: shared hit=9
 Execution Time: 0.046 ms
```

**`Order By`** in an `Index Scan` is a **nearest-neighbour search**: the index delivers the closest rows first, and `LIMIT` stops after five. Without the index, all 100,000 distances were calculated and sorted: 67 ms. For real coordinates on the globe, use PostGIS (Lesson 16.2). It works the same way.

> 💡 **SP-GiST** is a relative of GiST for data that divides into parts that don't overlap, such as points, IP networks or text prefixes. On these points its index is smaller (4,560 kB against 6,440 kB). GiST covers more types and is the usual choice.

### 3.4 GIN or GiST for text search?

Both can index a `tsvector`, and trigrams (Lesson 16.2). Measured on `lab.docs_bench`, for `'word100 & word900'`:

| | GIN | GiST |
|---|---:|---:|
| Size | 3,856 kB | 5,880 kB |
| Building it | 168 ms | 657 ms |
| Search | **0.037 ms**, 7 index pages | **1.8 ms**, 585 index pages |
| Adding 20,000 rows | 208 ms | 345 ms |

GIN won every row. GiST doesn't store the words but a fixed-size **signature** per document, in which different words can share a bit. The upper levels of the tree then match almost everything, so the search visits most of the index. You'll often read that GiST is smaller and faster to update. That held here only against GIN **without** `fastupdate`.

**Use GIN for text search, JSONB and arrays.** Use GiST for ranges, geometry, exclusion constraints, and when you need the order by distance, for example "the most similar product names" with trigrams.

---

## 4. BRIN: a summary instead of an index

### 4.1 24 kB instead of 11 MB

The clickstream only ever grows at the end, in time order. 500,000 events:

```sql
CREATE TABLE lab.events_bench (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    customer_id bigint      NOT NULL,
    event_type  text        NOT NULL,
    created_at  timestamptz NOT NULL
) WITH (autovacuum_enabled = off);   -- only for the experiment in 4.3

INSERT INTO lab.events_bench (customer_id, event_type, created_at)
SELECT 1 + ((g::bigint * 7919) % 50000),
       (ARRAY['page_view','add_to_cart','checkout','search'])[1 + (g % 4)],
       timestamptz '2026-01-01 00:00+00' + (g * interval '10 seconds')
FROM   generate_series(1, 500000) AS g;

CREATE INDEX events_created_btree_idx ON lab.events_bench (created_at);
CREATE INDEX events_created_brin_idx  ON lab.events_bench USING brin (created_at)
    WITH (pages_per_range = 32);
VACUUM ANALYZE lab.events_bench;

SELECT relname, relpages, pg_size_pretty(pg_relation_size(oid)) AS size
FROM   pg_class
WHERE  relname IN ('events_bench', 'events_created_btree_idx', 'events_created_brin_idx')
ORDER  BY relname;
```

```
         relname          | relpages |  size
--------------------------+----------+-------
 events_bench             |     4066 | 32 MB
 events_created_brin_idx  |        3 | 24 kB
 events_created_btree_idx |     1374 | 11 MB
```

A **BRIN** index (Block Range Index) doesn't point to rows. It divides the table into ranges of pages, and stores the smallest and largest value of each:

```
 pages     0 –   31   →  2026-01-01 00:00  to  2026-01-01 10:56
 pages    32 –   63   →  2026-01-01 10:56  to  2026-01-01 21:52
 …
 pages  4064 –  4065  →  …                 to  2026-02-27 20:53
```

To find one hour, PostgreSQL goes through the summary and reads only the ranges that could contain it:

```sql
DROP INDEX lab.events_created_btree_idx;

EXPLAIN (ANALYZE)
SELECT count(customer_id) FROM lab.events_bench
WHERE  created_at >= '2026-02-15 10:00+00' AND created_at < '2026-02-15 11:00+00';
```

```
 Aggregate  (cost=4249.35..4249.36 rows=1 width=8) (actual time=0.245..0.246 rows=1.00 loops=1)
   Buffers: shared hit=34
   ->  Bitmap Heap Scan on events_bench  (cost=12.09..4248.50 rows=340 width=8) (actual time=0.162..0.232 rows=360.00 loops=1)
         Recheck Cond: ((created_at >= '2026-02-15 10:00:00+00'::timestamp with time zone) AND (created_at < '2026-02-15 11:00:00+00'::timestamp with time zone))
         Rows Removed by Index Recheck: 3576
         Heap Blocks: lossy=32
         Buffers: shared hit=34
         ->  Bitmap Index Scan on events_created_brin_idx  (cost=0.00..12.01 rows=3906 width=0) (actual time=0.015..0.015 rows=320.00 loops=1)
               Index Cond: ((created_at >= '2026-02-15 10:00:00+00'::timestamp with time zone) AND (created_at < '2026-02-15 11:00:00+00'::timestamp with time zone))
               Index Searches: 1
               Buffers: shared hit=2
 Execution Time: 0.253 ms
```

**34 pages of 4,066.** `Heap Blocks: lossy=32` means "somewhere in these 32 pages": the rows in them are checked one by one, and 3,576 didn't match.

Compared with the B-tree:

| | B-tree | BRIN |
|---|---:|---:|
| Size | 11 MB | **24 kB** (about 460 times smaller) |
| One hour (360 rows) | **0.07 ms**, 8 pages | 0.25 ms, 34 pages |
| One week (60,480 rows) | 9.4 ms, 661 pages | **6.5 ms**, 546 pages |
| Inserting 500,000 rows (273 ms without an index) | 582 ms | **291 ms** |

For a few rows the B-tree is faster, for larger periods BRIN keeps up. It adds almost nothing to inserts, which matters most on a table that's mostly inserts. At a billion rows, the B-tree would be about 20 GB, the BRIN roughly 10 MB at the same setting.

What it can't do: sorting, `min()` and `max()`, or `UNIQUE`. The latest event (`ORDER BY created_at DESC LIMIT 5`) was a sequential scan and a sort. If you need that too, use the primary key (`ORDER BY id DESC`) or keep the B-tree.

### 4.2 `pages_per_range`

The default is 128 pages. In this small table both indexes take 24 kB, but the same one-hour query read 128 table pages instead of 32, in 0.90 ms instead of 0.25 ms. Smaller ranges are more precise, and the index grows in proportion. As a rough guide, a range should hold no more rows than a typical query returns.

### 4.3 When it stops working: new pages

100,000 new events arrive, at the end as always:

```sql
INSERT INTO lab.events_bench (customer_id, event_type, created_at)
SELECT 1, 'page_view', timestamptz '2026-02-27 20:53:20+00' + g * interval '10 seconds'
FROM   generate_series(1, 100000) AS g;

EXPLAIN (ANALYZE)
SELECT count(customer_id) FROM lab.events_bench
WHERE  created_at >= '2026-02-15 10:00+00' AND created_at < '2026-02-15 11:00+00';
```

```
   ->  Bitmap Heap Scan on events_bench  (cost=12.11..4917.94 rows=410 width=8) (actual time=0.189..7.323 rows=360.00 loops=1)
         ...
         Rows Removed by Index Recheck: 99861
         Heap Blocks: lossy=835
 Execution Time: 7.363 ms
```

The query for February, which has nothing to do with the new rows, got **29 times slower**. Page ranges created after the index was built have **no summary yet**, and a range without one has to be read every time. Summarize them:

```sql
SELECT brin_summarize_new_values('lab.events_created_brin_idx');
```

```
 brin_summarize_new_values
---------------------------
                        26
```

26 ranges summarized, and the query is back at 34 pages and 0.27 ms.

Normally `VACUUM` does this, and autovacuum runs after enough inserts, by default after about 20 % of the table. (That's why it's off for this table: it would have repaired the index while you were looking.) On a table with a billion events, 20 % is 200 million. So either let autovacuum run earlier on that table (Lesson 11.6), or create the index `WITH (autosummarize = on)`, which asks autovacuum to summarize each range as soon as the next one is started.

### 4.4 When it stops working: late rows

BRIN depends on the physical order of the rows. For a column in random order, it's useless: with a BRIN index on `customer_id`, every range contains customers from about 1 to 50,000, and forcing PostgreSQL to use it meant reading all 4,066 pages. The usual advice is therefore to check the correlation:

```sql
SELECT attname, round(correlation::numeric, 3) AS correlation
FROM   pg_stats
WHERE  schemaname = 'lab' AND tablename = 'events_bench' AND attname IN ('created_at', 'customer_id')
ORDER  BY attname;
```

```
   attname   | correlation
-------------+-------------
 created_at  |       1.000
 customer_id |       0.005
```

Near 1 or −1 is good, near 0 is hopeless. **But a high correlation isn't enough.** The mobile app sends events from phones that were offline. In the next 100,000 events, one in 1,000 is from 5 January:

```sql
INSERT INTO lab.events_bench (customer_id, event_type, created_at)
SELECT 1, 'page_view',
       CASE WHEN g % 1000 = 0 THEN timestamptz '2026-01-05 00:00+00'
            ELSE timestamptz '2026-03-11 10:40+00' + g * interval '10 seconds' END
FROM   generate_series(1, 100000) AS g;
VACUUM ANALYZE lab.events_bench;

SELECT round(correlation::numeric, 3) AS correlation
FROM   pg_stats
WHERE  schemaname = 'lab' AND tablename = 'events_bench' AND attname = 'created_at';

EXPLAIN (ANALYZE)
SELECT count(customer_id) FROM lab.events_bench
WHERE  created_at >= '2026-02-15 10:00+00' AND created_at < '2026-02-15 11:00+00';
```

```
 correlation
-------------
       0.999

   ->  Bitmap Heap Scan on events_bench  (cost=12.09..5487.87 rows=330 width=8) (actual time=0.181..6.160 rows=360.00 loops=1)
         ...
         Rows Removed by Index Recheck: 103861
         Heap Blocks: lossy=868
 Execution Time: 6.185 ms
```

The correlation is still 0.999, everything is summarized, and the query reads **868 pages instead of 32**. A single row from 5 January stretches its range's summary to "5 January to 12 March", which includes February. 100 such rows, about four per range, spoil every new range.

For this, PostgreSQL 14 added the **multi-minmax** operator class. It keeps several intervals per range instead of one, so an outlier gets its own:

```sql
CREATE INDEX events_created_multi_idx ON lab.events_bench
    USING brin (created_at timestamptz_minmax_multi_ops) WITH (pages_per_range = 32);
DROP INDEX lab.events_created_brin_idx;

EXPLAIN (ANALYZE)
SELECT count(customer_id) FROM lab.events_bench
WHERE  created_at >= '2026-02-15 10:00+00' AND created_at < '2026-02-15 11:00+00';
```

```
   ->  Bitmap Heap Scan on events_bench  (cost=28.09..5503.87 rows=330 width=8) (actual time=0.354..0.431 rows=360.00 loops=1)
         ...
         Rows Removed by Index Recheck: 3576
         Heap Blocks: lossy=32
 Execution Time: 0.470 ms
```

32 pages again, with an index of 56 kB. When rows can arrive late, use `minmax_multi` from the start.

Updates have the same effect as late rows: the new version of an old row is written wherever there's room (Lesson 9.1), often at the end. BRIN belongs on tables that are only appended to.

To check an existing BRIN index, look at `Heap Blocks: lossy=` for a typical query. It tells you what `correlation` can't.

---

## 5. Hash: only equality

A hash index stores a 4-byte hash code of the value instead of the value. 100,000 API tokens with 96 characters:

```sql
CREATE TABLE lab.tokens_bench (id int PRIMARY KEY, token text NOT NULL);
INSERT INTO lab.tokens_bench (id, token)
SELECT g, repeat(md5(g::text), 3) FROM generate_series(1, 100000) AS g;

CREATE INDEX tokens_btree_idx ON lab.tokens_bench (token);
CREATE INDEX tokens_hash_idx  ON lab.tokens_bench USING hash (token);
CREATE INDEX ids_hash_idx     ON lab.tokens_bench USING hash (id);
VACUUM ANALYZE lab.tokens_bench;

SELECT relname, pg_size_pretty(pg_relation_size(oid)) AS size
FROM   pg_class
WHERE  relname IN ('tokens_bench', 'tokens_bench_pkey', 'tokens_btree_idx', 'tokens_hash_idx', 'ids_hash_idx')
ORDER  BY relname;
```

```
      relname      |  size
-------------------+---------
 ids_hash_idx      | 4112 kB
 tokens_bench      | 13 MB
 tokens_bench_pkey | 2208 kB
 tokens_btree_idx  | 13 MB
 tokens_hash_idx   | 4112 kB
```

On tokens, the hash index is three times smaller than the B-tree, which is as large as the table. On `id` it's the other way round: **twice as large** as the primary key's B-tree. The hash index has the same size for any type, so it only pays off for long values.

```sql
DROP INDEX lab.tokens_btree_idx;
EXPLAIN (ANALYZE) SELECT id FROM lab.tokens_bench WHERE token = repeat(md5('12345'), 3);
```

```
 Index Scan using tokens_hash_idx on tokens_bench  (cost=0.00..8.02 rows=1 width=4) (actual time=0.003..0.004 rows=1.00 loops=1)
   Index Cond: (token = '827ccb0eea8a706c4c34a16891f84e7b827ccb0eea8a706c4c34a16891f84e7b827ccb0eea8a706c4c34a16891f84e7b'::text)
   Index Searches: 1
   Buffers: shared hit=2
 Execution Time: 0.008 ms
```

2 pages, where the B-tree needed 4 (0.012 ms). You won't notice that difference in an app. You'd use a hash index for the size, or for values that don't fit into a B-tree at all: a URL of 12,800 characters fails there with `index row requires 12816 bytes, maximum size is 8191`.

What it can't do:

- anything but `=`: no `<`, `LIKE 'abc%'`, `ORDER BY`,
- `UNIQUE` (`access method "hash" does not support unique indexes`), which tokens usually need,
- several columns (`does not support multicolumn indexes`).

> 💡 **A B-tree on a hash you compute yourself is often better**: `CREATE UNIQUE INDEX … ON tokens (sha256(token::bytea))`, with the same expression in the query. That took 5,792 kB here, less than half of the B-tree on the token, and it can be `UNIQUE`. For real tokens, store **only** the hash, so a leaked table doesn't contain usable tokens.

Articles from before 2017 warn that hash indexes don't survive a crash. That was fixed in PostgreSQL 10.

---

## 6. Choosing the type

| Type | Finds | Can't do | Writes | At ShopNest |
|---|---|---|---|---|
| **B-tree** | `=`, `IN`, ranges, sorted output, `UNIQUE` | Parts of a value, overlaps | Moderate | IDs, foreign keys, `placed_at`, `status`: almost everything |
| **GIN** | Rows containing a part: `@>`, `?`, `&&` on arrays, `@@` | Ranges, order, `UNIQUE` | Expensive; softened by the pending list | `attributes`, tags, `search_vec` |
| **GiST** | Overlaps, containment, nearest neighbours; exclusion constraints | `UNIQUE`; slow for text search | Moderate | `active_during`, pickup points |
| **BRIN** | Ranges in a column that follows the physical order | Single rows quickly, order, `UNIQUE` | Almost nothing | Clickstream, audit log |
| **Hash** | `=` | Everything else | Moderate | Rarely: very long values |

**Start with a B-tree** and change only if the operator needs another type, or if the size has become a problem you've measured. The operator decides, not the data type: `attributes @> …` needs GIN, `(attributes ->> 'batch')::int > 100` a B-tree on the expression.

---

## 7. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| `attributes ->> 'key' = '…'` with a GIN index | `Seq Scan` | `@>`, or a B-tree on the expression |
| `@>` with the wrong JSON type (`"42"` for `42`) | Fast, and no rows | Match the type in the data |
| `jsonb_path_ops` and the `?` operator | `Seq Scan` | The default class, or rewrite as `@>` |
| Large import into a table with a GIN index | Searches slow until the next vacuum (301 pages for 7) | `VACUUM` or `gin_clean_pending_list()` |
| GIN for a value most rows have | Slower than a `Seq Scan` | Combine it with a selective condition |
| GiST for text search "because writes are cheaper" | Searches about 50 times slower, writes no cheaper | GIN |
| `product_id = 42` with `btree_gist` | The ID ends up in `Filter` | `42::bigint`, or a typed parameter |
| BRIN on a column in random order | Reads the whole table | B-tree |
| Trusting `correlation` alone for BRIN | 0.999, and 868 pages for one hour | Look at `Heap Blocks: lossy=`; `minmax_multi` for late rows |
| BRIN right after large inserts | Old periods get slow as well | `brin_summarize_new_values()`, `autosummarize`, earlier autovacuum |
| Hash index on a `bigint` | Twice the size of a B-tree | B-tree |

---

## 8. Exercises

**Q1.** Predict the plan for each query on `lab.jsonb_bench`, with both GIN indexes in place. Then check.
a) `attributes @> '{"color": "rust", "batch": 100}'`
b) `attributes ->> 'color' = 'rust'`
c) `attributes ? 'warranty_years'`
d) `attributes ? 'material'`

**Q2.** ShopNest wants to find products of batches 100 to 120. Which index do you create, and why isn't it GIN?

**Q3.** After the nightly import of 50,000 products, search is slow every morning until about 9:00. Explain it, and give two solutions.

**Q4.** Find all windows in `lab.windows_bench` that overlap 15 June 2026, 12:00 to 14:00. Which operator do you need? How many index pages does it read?

**Q5.** Recreate `events_created_brin_idx` on `lab.events_bench` with the default `pages_per_range`. Compare the one-hour query with `events_created_multi_idx`: which one does PostgreSQL choose, and which should it choose?

**Q6.** `shop.orders` has `placed_at`, which never changes, and `updated_at`, which changes with every status update. Would you put a BRIN index on either of them?

**Q7.** Choose an index type for each, and give the reason in a few words:
a) `WHERE search_vec @@ websearch_to_tsquery('english', 'warm lamp')`
b) `WHERE active_during @> now()`
c) `WHERE changed_at >= now() - interval '1 day'` on an audit log with a billion rows
d) `WHERE customer_id = 42 ORDER BY placed_at DESC LIMIT 10`
e) `ORDER BY location <-> $1 LIMIT 3`
f) `WHERE email = $1`

**Q8.** Clean up: drop this lesson's tables.

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.**
a) `Bitmap Index Scan on jsonb_path_ops_gin_idx`: both values are looked up, and the lists intersected.
b) `Seq Scan`: `->>` with `=` isn't a GIN operator. As `attributes @> '{"color": "rust"}'`, it can use the index.
c) `Bitmap Index Scan on jsonb_default_gin_idx`: only the default class supports `?`. 500 rows.
d) `Seq Scan`: supported, but every product has the key, so the index would only be extra work.

**A2.** A range, so a B-tree on the expression. GIN finds single values, not "between":

```sql
CREATE INDEX jsonb_batch_idx ON lab.jsonb_bench (((attributes ->> 'batch')::int));
ANALYZE lab.jsonb_bench;
EXPLAIN (ANALYZE)
SELECT id FROM lab.jsonb_bench WHERE (attributes ->> 'batch')::int BETWEEN 100 AND 120;
DROP INDEX lab.jsonb_batch_idx;
```

```
 Bitmap Heap Scan on jsonb_bench  (cost=8.23..904.09 rows=384 width=4) (actual time=0.056..0.278 rows=401.00 loops=1)
   Recheck Cond: ((((attributes ->> 'batch'::text))::integer >= 100) AND (((attributes ->> 'batch'::text))::integer <= 120))
   Heap Blocks: exact=357
   Buffers: shared hit=357 read=3
   ->  Bitmap Index Scan on jsonb_batch_idx  (cost=0.00..8.13 rows=384 width=0) (actual time=0.025..0.026 rows=401.00 loops=1)
```

**A3.** The import's entries are in the GIN index's pending list, and each search reads all of it (section 2.4). Around 9:00, enough rows have changed for autovacuum to process the table, or the list reaches its limit, and it's merged. Solutions: run `VACUUM ANALYZE` on the table at the end of the import (which also updates the statistics), or call `gin_clean_pending_list()`. For very large imports, a third: drop the index, import, and create it again.

**A4.** `&&`, overlaps:

```sql
EXPLAIN (ANALYZE)
SELECT id FROM lab.windows_bench
WHERE  active_during && tstzrange('2026-06-15 12:00+00', '2026-06-15 14:00+00');
```

```
 Bitmap Heap Scan on windows_bench  (cost=14.72..630.53 rows=315 width=8) (actual time=0.098..0.117 rows=317.00 loops=1)
   Recheck Cond: (active_during && '["2026-06-15 12:00:00+00","2026-06-15 14:00:00+00")'::tstzrange)
   Heap Blocks: exact=6
   Buffers: shared hit=13
   ->  Bitmap Index Scan on windows_bench_gist_idx  (cost=0.00..14.64 rows=315 width=0) (actual time=0.095..0.095 rows=317.00 loops=1)
         Buffers: shared hit=7
```

317 windows, 7 index pages. `@>` with a range would ask for something else: windows that contain the **whole** two hours.

**A5.**

```sql
CREATE INDEX events_created_brin_idx ON lab.events_bench USING brin (created_at);
EXPLAIN (ANALYZE)
SELECT count(customer_id) FROM lab.events_bench
WHERE  created_at >= '2026-02-15 10:00+00' AND created_at < '2026-02-15 11:00+00';
```

```
 Aggregate  (cost=5978.49..5978.50 rows=1 width=8) (actual time=6.948..6.949 rows=1.00 loops=1)
   Buffers: shared hit=998
   ->  Bitmap Heap Scan on events_bench  (cost=12.12..5977.64 rows=341 width=8) (actual time=0.818..6.933 rows=360.00 loops=1)
         Rows Removed by Index Recheck: 119509
         Heap Blocks: lossy=996
         ->  Bitmap Index Scan on events_created_brin_idx  (cost=0.00..12.03 rows=15568 width=0) (actual time=0.017..0.017 rows=9960.00 loops=1)
```

It chooses the new, **worse** one: 996 pages and 7.0 ms, where `events_created_multi_idx` needed 32 pages and 0.47 ms. The planner estimates BRIN from the correlation (0.999) and the size of the index, and knows nothing about the stretched ranges. The two total costs are close (5,978 against 5,505), but it compares the index scans first, and the smaller index looks cheaper there (12 against 28). The lesson: don't keep two BRIN indexes on one column. Drop the one you don't want used.

**A6.** On `placed_at`, it's possible: orders are inserted in time order. But `orders` is updated a lot (every status change), and each update writes a new row version, possibly on another page, which stretches the ranges. The table is also small compared to a clickstream, and "latest orders" needs a sorted index. So: a B-tree. On `updated_at`, never: old orders get new timestamps all the time, so the physical order means nothing.

**A7.**
a) **GIN**: one row contains many words.
b) **GiST**: is a moment contained in a range?
c) **BRIN**: huge, append-only, in time order. With `minmax_multi` if rows can arrive late.
d) **B-tree** on `(customer_id, placed_at DESC)`: equality, then sort (Lesson 9.2).
e) **GiST**: nearest neighbours.
f) **B-tree**, `UNIQUE`: it has to enforce uniqueness, which hash can't.

**A8.**

```sql
DROP TABLE lab.jsonb_bench, lab.docs_bench, lab.pending_bench,
           lab.windows_bench, lab.points_bench, lab.events_bench, lab.tokens_bench;
```

`btree_gist` stays installed. ShopNest's `flash_sales` constraint uses it (Lesson 6.4).

</details>

---

## Summary

- The **operator** decides the index type. Start with a B-tree; change when it can't answer the question, or when its size is a measured problem.
- **GIN** stores, for every part of a value, the rows containing it: 16.5 ms → 0.038 ms for a JSONB search. `jsonb_path_ops` is smaller and faster for `@>`, but can't do `?`. `->>` with `=` doesn't use it.
- GIN's **pending list** makes inserts 11 times faster and searches slower until it's merged. `VACUUM` after large imports.
- **GiST** finds overlaps, delivers nearest neighbours in order, and enforces exclusion constraints. With `btree_gist`, compare a `bigint` column with a `bigint`.
- For text search, **GIN** was better than GiST in size, build, search and inserts.
- **BRIN** summarizes page ranges: 24 kB instead of 11 MB, and nearly free inserts, for append-only data in physical order. It gets slow when new ranges aren't **summarized**, and when **late rows** stretch them, even at a correlation of 0.999. `minmax_multi` handles outliers.
- **Hash** does only `=`, not `UNIQUE`, and pays off only for long values.

**Next:** [Lesson 9.4: Covering Indexes & Index-Only Scans](4_covering_indexes_index_only_scans.md). Answering a query from the index alone, without visiting the table: `INCLUDE`, and why it depends on `VACUUM`.
