# Lesson 16.5: Time-Series & Analytics

> **Level:** Production · **Time:** about 100 minutes · **Needs:** Lessons 7.3 (materialized views), 9.3 (BRIN, `events_bench`), 10.1 (`EXPLAIN`), 11.6 (`VACUUM`, bloat), 11.7 (WAL, group commit), 12.1 (partitioning, retention by `DROP`), 13.1 (roles), 14.4 (the analytics server, `shopnest_analytics`), 16.1 (the API), 16.2 (untrusted extensions, `ops/` files)

## What you'll learn

1. Why clickstream data is different from orders, and where it belongs: **the analytics server**, not the checkout primary
2. **Hypertables**: automatic time partitions (chunks), chunk exclusion, and why **partitioning alone didn't make a 60-day report faster** (415 ms either way)
3. **Compression** (TimescaleDB's columnstore): **640 MB → 92 MB**, the 60-day report **415 → 114 ms**, and what late inserts and "delete my data" cost afterwards
4. **Continuous aggregates**: dashboards in **under 1 ms**, a rollup that turned out **bigger than the raw data**, and a "real-time" view that showed **3 purchases instead of 253**
5. **Retention**: `drop_chunks` in **110 ms and 1.7 MB of WAL** instead of `DELETE`'s 2.6 s and 262 MB, and a refresh policy that silently **erased 30 days of rollup history**
6. **Ingest**: 98 events/s one by one, **79,000/s** with `COPY`; a collector in the API that **never slows checkout**, and the duplicates its retries created
7. **Licensing**: the TimescaleDB features that need the Community edition, and the **compressed data that became unreadable** without it; the same design in **plain PostgreSQL**
8. **Citus** in overview: sharding by seller, router and multi-shard queries, and the **hot shard** that held 22.8% of all rows

> 🔄 This lesson adds **`ops/analytics_timeseries.sql`** (section 12.1), run on Lesson 14.4's analytics server, and the API's **`src/events.js`** (section 9.2). Nothing changes on the primary: there's no migration.
>
> 🧪 The lab runs in **Podman** with `timescale/timescaledb:latest-pg18` (PostgreSQL 18.7, TimescaleDB 2.32.3) and `citusdata/citus:postgres_18` (Citus 15.0); every `podman` command works with `docker` too. Node.js 22.24, `pg` 8.23.1, `pg-copy-streams` 7.0. The clickstream is 3.9 million lab events over 60 days.

---

## 1. The ShopNest problem

Sellers ask for charts, and marketing asks for funnels:

- *"How many people viewed my products, per hour, this week? Which products do they view but not buy?"*
- *"Views → carts → purchases, per day, for the last 60 days."*
- *"How many shoppers are on the site right now?"*

The answers are in the **clickstream**: every page view, product view, search, add-to-cart, checkout and purchase. At ShopNest's size that's around 5 million events a day. They're nothing like orders:

| | Orders (Lessons 7–16) | Clickstream events |
|---|---|---|
| Volume | Thousands a day | Millions a day |
| Changes | Updated (status, refunds) | Never updated: append-only |
| Value of one row | Money | Almost none; the value is in totals |
| Queries | One order, one customer | Counts per hour, per day, per seller, over weeks |
| Kept | Years (accounting) | Raw for weeks, totals for years |
| Losing a few | Unacceptable | Acceptable |

Writing them into the primary would put millions of writes a day, their WAL and their vacuuming next to checkout. They go to the **analytics server** from Lesson 14.4 (`shopnest_analytics`), which already receives orders by logical replication. This lesson makes that server good at time-series.

---

## 2. Lab setup

### 2.1 The server

TimescaleDB is an extension that must be loaded at server start (`shared_preload_libraries`); its image has that done:

```bash
mkdir -p lab165/api/src lab165/ops && cd lab165
podman network create --subnet 10.16.5.0/24 lab165net
podman run -d --name lab165db --network lab165net --ip 10.16.5.5 --shm-size=512m \
       -e POSTGRES_PASSWORD=postgres docker.io/timescale/timescaledb:latest-pg18 \
       -c shared_buffers=1GB -c work_mem=32MB -c max_wal_size=1GB
```

```sql
SELECT extversion FROM pg_extension WHERE extname = 'timescaledb';
SHOW timescaledb.license;
SHOW timescaledb.telemetry_level;
```

```
 extversion
------------
 2.32.3
 timescaledb.license
---------------------
 timescale
 timescaledb.telemetry_level
-----------------------------
 basic
```

Two settings to notice before anything else:

- **`telemetry_level = basic`**: by default the extension reports usage data to Timescale. ShopNest turns it off (`ALTER SYSTEM SET timescaledb.telemetry_level = off`, then a reload); the lab did too.
- **`license = timescale`**: the Community edition. Section 10 shows what the other edition, `apache`, can't do.

### 2.2 The events table and 60 days of clicks

```sql
-- as postgres
CREATE DATABASE shopnest_analytics;
\c shopnest_analytics
CREATE SCHEMA analytics;
CREATE TABLE analytics.events (
    time        timestamptz   NOT NULL,
    event_type  text          NOT NULL,     -- page_view, product_view, search, add_to_cart, checkout, purchase
    session_id  uuid          NOT NULL,
    customer_id bigint,                     -- NULL: not logged in. No IP, no user agent: no personal data
    seller_id   bigint,
    product_id  bigint,
    revenue     numeric(12,2)               -- purchase events only
);
```

(The image creates the `timescaledb` extension in every new database, through `template1`.)

The lab data: 800,000 sessions over 60 days, busier in the evening; each session views one product a few times, and some go on to search, add to cart, check out and buy. Popular products get most of the views:

```sql
-- lab165/events.sql: 60 days of ShopNest clickstream (lab data). Run in shopnest_analytics.
-- Each session: a page view, product views, sometimes a search, add to cart, checkout, purchase.
SELECT setseed(0.165);
INSERT INTO analytics.events (time, event_type, session_id, customer_id, seller_id, product_id, revenue)
SELECT s.start + k * interval '40 seconds',
       e.event_type, s.session_id, s.customer_id,
       CASE WHEN e.event_type IN ('page_view', 'search') THEN NULL ELSE 1 + p.product_id % 500 END,
       CASE WHEN e.event_type IN ('page_view', 'search') THEN NULL ELSE p.product_id END,
       CASE WHEN e.event_type = 'purchase' THEN round((5 + p.product_id % 200)::numeric, 2) END
FROM (
    SELECT g,
           -- 60 days, busier in the evening (Dhaka, UTC+6) than at night
           timestamptz '2026-10-20 00:00+00' + (g / 800000.0) * interval '60 days'
             + interval '3 hours' * sin(2 * pi() * (g % 13331) / 13331.0) AS start,
           uuidv7() AS session_id,
           CASE WHEN random() < 0.6 THEN 1 + (random() * 50000)::bigint END AS customer_id,
           random() AS r
    FROM generate_series(1, 800000) g) s
CROSS JOIN LATERAL (SELECT 1 + floor(20000 * power(random() + 0 * s.g, 3))::bigint AS product_id) p   -- a few products are popular
CROSS JOIN LATERAL (VALUES
    (0, 'page_view'), (1, 'product_view'), (2, 'product_view'), (3, 'product_view'),
    (4, CASE WHEN s.r < 0.5  THEN 'search' END),
    (5, CASE WHEN s.r < 0.25 THEN 'add_to_cart' END),
    (6, CASE WHEN s.r < 0.10 THEN 'checkout' END),
    (7, CASE WHEN s.r < 0.05 THEN 'purchase' END)) AS e(k, event_type)
WHERE e.event_type IS NOT NULL
ORDER BY 1;
```

```bash
podman exec -i lab165db psql -U postgres -d shopnest_analytics < events.sql
```

```
INSERT 0 3921121
Time: 13227.598 ms (00:13.228)

  event_type  |  count
--------------+---------
 product_view | 2400000
 page_view    |  800000
 search       |  400581
 add_to_cart  |  200268
 checkout     |   80306
 purchase     |   39966
```

3.9 million events, 313 MB, about 65,000 a day: a lab-sized version of ShopNest's stream. (`ORDER BY 1` writes them in time order, the order they'd arrive in.)

### 2.3 Four questions

Every section measures the same questions:

```sql
-- Q1 a seller's dashboard: product views per hour, last 7 days
SELECT time_bucket('1 hour', time) AS hour, count(*) AS views
FROM   analytics.events
WHERE  seller_id = 42 AND event_type = 'product_view' AND time >= timestamptz '2026-12-19 00:00+00' - interval '7 days'
GROUP  BY 1 ORDER BY 1 DESC;

-- Q2 marketing: the daily funnel, all 60 days
SELECT time_bucket('1 day', time) AS day,
       count(*) FILTER (WHERE event_type = 'product_view') AS views,
       count(*) FILTER (WHERE event_type = 'add_to_cart')  AS carts,
       count(*) FILTER (WHERE event_type = 'purchase')     AS purchases,
       sum(revenue) AS revenue
FROM   analytics.events GROUP BY 1 ORDER BY 1;

-- Q3 live: the last 15 minutes
SELECT event_type, count(*) FROM analytics.events
WHERE  time >= timestamptz '2026-12-19 00:15+00' - interval '15 minutes' GROUP BY 1;

-- Q4 one product's views over 60 days
SELECT count(*) FROM analytics.events WHERE product_id = 777 AND event_type = 'product_view';
```

`time_bucket(width, time)` is TimescaleDB's `date_trunc` for any width (`'15 minutes'`, `'1 hour'`, `'1 day'`). The lab's "now" is the end of its data, 2026-12-19 00:15 UTC, so the dates are written out.

---

## 3. A plain table

The usual first version: a plain table, a B-tree on `time` and one on `(seller_id, time)`:

```sql
CREATE INDEX events_time_idx ON analytics.events (time);
CREATE INDEX events_seller_time_idx ON analytics.events (seller_id, time);
VACUUM ANALYZE analytics.events;
```

```
  heap  | indexes
--------+---------
 313 MB | 202 MB
```

| Question | Plain table |
|---|---|
| Q1 seller, 7 days | 1.2 ms |
| Q2 funnel, 60 days | **415 ms** |
| Q3 last 15 minutes | 0.4 ms |

Narrow questions are fine: the indexes find a few thousand rows. The funnel reads all 3.9 million rows every time a marketing dashboard refreshes, and it grows linearly with the data: at ShopNest's 5 million events a day kept for a year, that's 1.8 billion rows and minutes per refresh. And the indexes already cost two-thirds of the table's size.

Then the data has to go. Raw clicks are kept 30 days; deleting the oldest 30 days the plain way:

```sql
DELETE FROM analytics.events WHERE time < timestamptz '2026-11-19 00:00+00';
VACUUM analytics.events;
```

```
DELETE 1959962
Time: 2560.272 ms (00:02.560)
 wal_written
-------------
 262 MB
 rows_left | heap_after_vacuum | indexes
-----------+-------------------+---------
   1961159 | 313 MB            | 202 MB
```

2.6 seconds and **262 MB of WAL** (sent to every replica and backup, Lessons 14.2–14.3) to delete half the table, and after `VACUUM` it's **still 313 MB**: the space is free for new rows, not returned (Lesson 11.6). Every day, forever.

Lesson 12.1 has the answer to that part: partition by time, and retention becomes `DROP TABLE` on old partitions. TimescaleDB automates exactly that, and adds what partitioning doesn't do.

---

## 4. Hypertables

### 4.1 Chunks

```sql
DROP TABLE analytics.events;
CREATE TABLE analytics.events ( … the same columns … );
SELECT * FROM create_hypertable('analytics.events', by_range('time', interval '1 day'));
CREATE INDEX events_seller_time_idx ON analytics.events (seller_id, time DESC);
```

```
 hypertable_id | created
---------------+---------
             1 | t
```

A **hypertable** looks and behaves like one table. Underneath, it's partitioned by time into **chunks**, here one per day, created automatically when the first row for a new day arrives: no `CREATE TABLE … PARTITION OF` script for next month (Lesson 12.1, section 11.4), and no default partition catching what the script forgot. `create_hypertable` also added an index on `time DESC`.

After loading the same 3.9 million events:

```sql
SELECT count(*) AS chunks FROM show_chunks('analytics.events');
SELECT pg_size_pretty(table_bytes) heap, pg_size_pretty(index_bytes) indexes, pg_size_pretty(total_bytes) total
FROM   hypertable_detailed_size('analytics.events');
SELECT chunk_name, range_start, range_end FROM timescaledb_information.chunks
WHERE  hypertable_name = 'events' ORDER BY range_start DESC LIMIT 2;
```

```
 chunks
--------
     61

  heap  | indexes | total
--------+---------+--------
 315 MB | 324 MB  | 640 MB

    chunk_name     |      range_start       |       range_end
-------------------+------------------------+------------------------
 _hyper_1_61_chunk | 2026-12-19 00:00:00+00 | 2026-12-20 00:00:00+00
 _hyper_1_60_chunk | 2026-12-18 00:00:00+00 | 2026-12-19 00:00:00+00
```

(The indexes are bigger than the plain table's 202 MB because they were maintained during the load instead of built afterwards, and because there are two time indexes now, `time DESC` and `(seller_id, time DESC)`.)

**Chunk size**: a chunk and its indexes should fit comfortably in memory while it receives writes, so the "current" chunk stays cached. One day of ShopNest's stream (5 million events, about 800 MB with indexes, section 5.1) fits that; one week wouldn't. Change it for future chunks with `set_chunk_time_interval()`.

### 4.2 Chunk exclusion, and what it doesn't help

The live query only touches today's chunk:

```
 HashAggregate (actual rows=6.00 loops=1)
   Buffers: shared hit=4
   ->  Custom Scan (ChunkAppend) on events (actual rows=348.00 loops=1)
         Chunks excluded during startup: 0
         ->  Seq Scan on _hyper_1_61_chunk (actual rows=348.00 loops=1)
               Filter: ("time" >= ('2026-12-19 00:15:00+00'::timestamp with time zone - '00:15:00'::interval))
```

The other 60 chunks were excluded at planning time. With `now()` in the condition (Lesson 12.1's run-time pruning), `ChunkAppend` excludes them at execution start instead.

A first measurement of the funnel was suspiciously fast, **49 ms** instead of 415, until the plan showed why:

```
 Limit (actual rows=3.00 loops=1)
   ->  Finalize GroupAggregate (actual rows=3.00 loops=1)
         ->  Custom Scan (ChunkAppend) on events (actual rows=4.00 loops=1)
               Order: time_bucket('1 day'::interval, events."time") DESC
               ->  Partial GroupAggregate (actual rows=1.00 loops=1)
                     ->  Index Scan using _hyper_1_61_chunk_events_time_idx on _hyper_1_61_chunk (actual rows=348.00 loops=1)
               …
               ->  Partial GroupAggregate (never executed)
```

That test query had `ORDER BY day DESC LIMIT 3`. TimescaleDB aggregated chunk by chunk, newest first, and **stopped after 4 of 61 chunks** (`never executed`): a plain table can't do that. Useful for "the last N days" widgets; irrelevant for a chart of all 60 days. The real Q2, every day:

| Q2, all 60 days | Time |
|---|---|
| Plain table | 415 ms |
| Hypertable | 415 ms |

**Partitioning doesn't make a full scan cheaper.** It makes queries on a time range touch only that range, and retention cheap (section 7). For reading a lot of history, the data has to get smaller (section 5) or be summarized in advance (section 6).

| Question | Plain table | Hypertable |
|---|---|---|
| Q1 seller, 7 days | 1.2 ms | 1.3 ms |
| Q2 funnel, 60 days | 415 ms | 415 ms |
| Q3 last 15 minutes | 0.4 ms | 0.5 ms |

---

## 5. Compression

### 5.1 The columnstore

A row store keeps each row's values together, which is right for orders: you read and update whole rows. Old clickstream chunks are never updated and are read a few columns at a time over many rows. TimescaleDB can convert a chunk to a **columnstore**: rows are grouped into batches of up to 1,000, and each column of a batch is stored together, compressed with an algorithm suited to its type (delta encoding for timestamps, dictionaries for repeated text…).

```sql
ALTER TABLE analytics.events SET (timescaledb.enable_columnstore = true,
                                  timescaledb.segmentby = 'seller_id',
                                  timescaledb.orderby = 'time DESC');
SELECT count(*) FROM (SELECT compress_chunk(c) FROM show_chunks('analytics.events', older_than => timestamptz '2026-12-19 00:00+00') c) s;
SELECT pg_size_pretty(before_compression_total_bytes) AS before, pg_size_pretty(after_compression_total_bytes) AS after,
       round(before_compression_total_bytes::numeric / after_compression_total_bytes, 1) AS ratio
FROM   hypertable_columnstore_stats('analytics.events');
```

```
     60
Time: 6372.103 ms (00:06.372)

 before | after | ratio
--------+-------+-------
 640 MB | 92 MB |   7.0
```

**640 MB → 92 MB**, indexes included, in 6.4 s for 60 chunks; today's chunk stays a row store for fast inserts.

- **`segmentby = 'seller_id'`**: a batch holds rows of one seller, and each batch's `seller_id` is stored once, plainly, with an index. A seller's dashboard reads only that seller's batches. Choose the column most queries filter on, with enough rows per value per chunk to fill batches: a column with millions of values (`session_id`) would give batches of one row and almost no compression.
- **`orderby = 'time DESC'`**: the order inside a batch; each batch also stores its min/max time, so time conditions skip batches.

Extrapolated from the lab's measurements (164 bytes per event with indexes as rows, 23 compressed), ShopNest's 5 million events a day are about 800 MB a day as rows, 115 MB compressed: 30 days of raw clicks in 3.5 GB instead of 24 GB.

### 5.2 Queries on compressed data

| Question | Row store | Compressed |
|---|---|---|
| Q1 seller, 7 days | 1.3 ms | 2.2 ms |
| Q2 funnel, 60 days | 415 ms | **114 ms** |
| Q3 last 15 minutes (today: not compressed) | 0.5 ms | 0.6 ms |
| Q4 one product, 60 days | 65–77 ms | **36 ms** |

The funnel's plan explains the speed-up:

```
 Finalize Aggregate (actual rows=1.00 loops=1)
   Buffers: shared hit=6
   ->  Custom Scan (VectorAgg) (actual rows=1.00 loops=1)
         ->  Custom Scan (ColumnarScan) on _hyper_1_54_chunk (actual rows=105.00 loops=1)
               Vectorized Filter: (event_type = 'product_view'::text)
               ->  Index Scan using _hyper_1_54_chunk_compressed_seller_id__ts_meta_v2_first_ti_idx on _hyper_1_54_chunk_compressed (actual rows=1.00 loops=1)
                     Index Cond: (seller_id = 42)
```

(That one is Q1 for a single day: **6 buffers** through the `seller_id` segment index.) `ColumnarScan` reads only the columns a query uses, and `VectorAgg` / `Vectorized Filter` process whole batches at a time instead of row by row. Q4 filters on `product_id`, which isn't the segment column, and was still faster: there was 7× less to read.

### 5.3 Late events and "delete my data"

Compressed chunks still accept changes, at a cost:

```sql
-- an event from two weeks ago, arriving late (a phone that was offline)
INSERT INTO analytics.events (time, event_type, session_id, customer_id, seller_id, product_id)
VALUES (timestamptz '2026-12-05 12:00+00', 'product_view', uuidv7(), 123, 42, 777);
-- a customer asks to be forgotten
SELECT count(*) AS rows_of_customer_123 FROM analytics.events WHERE customer_id = 123;
DELETE FROM analytics.events WHERE customer_id = 123;
```

```
INSERT 0 1
Time: 14.579 ms
 rows_of_customer_123
----------------------
                   36
Time: 99.368 ms
DELETE 36
Time: 98.634 ms
```

The late row goes into an uncompressed area of its chunk until the compression policy recompresses it. The `DELETE` found 36 rows across 60 compressed chunks in 99 ms: TimescaleDB decompressed only the batches that could contain them. Workable for occasional requests; a daily bulk update of compressed history would not be. (Section 9.1's collector doesn't store personal data, so the only thing to delete is `customer_id`.)

---

## 6. Continuous aggregates

### 6.1 Rollups that keep themselves up to date

The dashboards ask the same questions over and over, over data that doesn't change once the hour is over. A **continuous aggregate** is a materialized view (Lesson 7.3) that TimescaleDB refreshes **incrementally**: it records which time ranges received changes, and recomputes only those buckets.

```sql
CREATE MATERIALIZED VIEW analytics.product_hourly WITH (timescaledb.continuous) AS
SELECT time_bucket('1 hour', time) AS hour, seller_id, product_id,
       count(*) FILTER (WHERE event_type = 'product_view') AS views,
       count(*) FILTER (WHERE event_type = 'add_to_cart')  AS carts,
       count(*) FILTER (WHERE event_type = 'purchase')     AS purchases,
       sum(revenue)                                        AS revenue
FROM   analytics.events
WHERE  product_id IS NOT NULL
GROUP  BY 1, 2, 3
WITH NO DATA;

CREATE MATERIALIZED VIEW analytics.site_daily WITH (timescaledb.continuous) AS
SELECT time_bucket('1 day', time) AS day, event_type,
       count(*) AS events, count(DISTINCT session_id) AS sessions, sum(revenue) AS revenue
FROM   analytics.events GROUP BY 1, 2
WITH NO DATA;

CALL refresh_continuous_aggregate('analytics.product_hourly', NULL, NULL);
CALL refresh_continuous_aggregate('analytics.site_daily', NULL, NULL);
```

```
CALL
Time: 16218.609 ms (00:16.219)
CALL
Time: 7104.961 ms (00:07.105)
```

The dashboards now read the rollups:

```sql
-- Q1 from the rollup
SELECT hour, sum(views) AS views FROM analytics.product_hourly
WHERE  seller_id = 42 AND hour >= timestamptz '2026-12-19 00:00+00' - interval '7 days' GROUP BY 1 ORDER BY 1 DESC;
-- Q2 from the rollup
SELECT day, sum(events) FILTER (WHERE event_type = 'product_view') AS views,
       sum(events) FILTER (WHERE event_type = 'add_to_cart') AS carts,
       sum(events) FILTER (WHERE event_type = 'purchase') AS purchases, sum(revenue) AS revenue,
       max(sessions) FILTER (WHERE event_type = 'page_view') AS sessions
FROM   analytics.site_daily GROUP BY 1 ORDER BY 1 DESC;
```

```
          day           | views | carts | purchases | revenue  | sessions
------------------------+-------+-------+-----------+----------+----------
 2026-12-19 00:00:00+00 |   207 |    22 |         3 |   286.00 |       62
 2026-12-18 00:00:00+00 | 39994 |  3248 |       643 | 61578.00 |    13331
 2026-12-17 00:00:00+00 | 39997 |  3403 |       661 | 59908.00 |    13333
```

| Question | Raw, compressed | Rollup |
|---|---|---|
| Q1 seller, 7 days | 2.2 ms | **0.6 ms** |
| Q2 funnel, 60 days | 114 ms | **0.7 ms** |

`count(DISTINCT session_id)` was accepted in TimescaleDB 2.32 (older versions refused it). It's correct **per day**; distinct counts don't add up, so a monthly "sessions" can't be summed from daily rows (the same session can span two days). Monthly distinct counts need their own rollup or a mergeable approximation (`hyperloglog` from TimescaleDB Toolkit, a separate extension that isn't in this image).

### 6.2 A rollup bigger than the data

```
       v        |  rows  | pg_size_pretty
----------------+--------+----------------
 product_hourly | 718543 | 110 MB
 site_daily     |    366 | 360 kB
```

`site_daily` is 366 rows. `product_hourly` is **718,543 rows and 110 MB**: bigger than the compressed raw events (92 MB). A rollup has one row per **group**, not per event, and "every product, every hour" has almost as many groups as there were events: most products get a view or two an hour. Rollup granularity has to fit the question:

- A seller's hourly chart needs `(hour, seller_id)`: 500 sellers × 24 hours a day.
- "Top products this month" needs `(day, product_id)`: 24× fewer rows than hourly.
- Per-product per-hour is only worth it for the products that are viewed every hour.

Rollups can be compressed like hypertables:

```sql
ALTER MATERIALIZED VIEW analytics.product_hourly SET (timescaledb.enable_columnstore = true,
       timescaledb.segmentby = 'seller_id', timescaledb.orderby = 'hour DESC');
SELECT compress_chunk(c) FROM show_chunks('analytics.product_hourly', older_than => timestamptz '2026-12-19 00:00+00') c;
```

```
 before |  after
--------+---------
 99 MB  | 8872 kB
```

**11× smaller**, and Q1 against it still took 0.8 ms (a seller's top products over 30 days: 4.3 ms).

### 6.3 "Real-time" isn't what it sounds like

New events arrive all the time; a rollup is only as fresh as its last refresh. By default (`materialized_only = true`) a continuous aggregate returns only what was materialized. The test: 250 purchases today and 250 tomorrow, then the daily rollup:

```sql
INSERT INTO analytics.events (time, event_type, session_id, seller_id, product_id, revenue)
SELECT t, 'purchase', uuidv7(), 1, 1, 10
FROM (VALUES (timestamptz '2026-12-19 00:30+00'), (timestamptz '2026-12-20 00:30+00')) v(t), generate_series(1, 250);
SELECT day, sum(events) FILTER (WHERE event_type = 'purchase') AS purchases
FROM analytics.site_daily WHERE day >= '2026-12-19' GROUP BY 1 ORDER BY 1;
```

```
          day           | purchases
------------------------+-----------
 2026-12-19 00:00:00+00 |         3
```

With **real-time aggregation** on, the view adds the raw events that haven't been materialized yet:

```sql
ALTER MATERIALIZED VIEW analytics.site_daily SET (timescaledb.materialized_only = false);
```

```
          day           | purchases
------------------------+-----------
 2026-12-19 00:00:00+00 |         3
 2026-12-20 00:00:00+00 |       250
```

Tomorrow's 250 appeared. **Today still said 3, not 253.** Real-time aggregation adds raw data only **after the watermark**, the end of the materialized range, and the manual refresh above (`NULL, NULL`) had materialized today's unfinished bucket. New events in a bucket that's already materialized are invisible until the next refresh:

```sql
CALL refresh_continuous_aggregate('analytics.site_daily', timestamptz '2026-12-18', timestamptz '2026-12-21');
```

```
 2026-12-19 00:00:00+00 |       253
 2026-12-20 00:00:00+00 |       250
```

The fix is the refresh **policy**'s `end_offset`: never materialize the current bucket, so it always comes from raw data, live. For hourly buckets, `end_offset => '1 hour'`; for daily, `'1 day'` (section 8). And never refresh by hand up to `NULL` (now) on a live system.

---

## 7. Retention

### 7.1 Dropping chunks

```sql
SELECT count(*) AS dropped FROM drop_chunks('analytics.events', older_than => timestamptz '2026-11-19 00:00+00');
```

```
 dropped
---------
      30
Time: 109.728 ms
 wal_written
-------------
 1671 kB
 events_total
--------------
 48 MB
```

| Deleting 30 days of raw events | `DELETE` (plain table) | `drop_chunks` (hypertable) |
|---|---|---|
| Time | 2.6 s | **0.11 s** |
| WAL | 262 MB | **1.7 MB** |
| Space returned | None | **All** |

The rollups don't notice: `site_daily` still had all 61 days. That's the design: keep raw events for weeks, rollups for years.

### 7.2 The refresh that erased history

Until something refreshes the rollup over the range whose raw data is gone:

```sql
CALL refresh_continuous_aggregate('analytics.site_daily', NULL, timestamptz '2026-12-19');
SELECT count(*) AS days_in_rollup_after_full_refresh, min(day) FROM (SELECT DISTINCT day FROM analytics.site_daily) d;
```

```
 days_in_rollup_after_full_refresh |          min
-----------------------------------+------------------------
                                31 | 2026-11-19 00:00:00+00
```

**30 days of history, gone.** Dropping the chunks had recorded those ranges as changed; the refresh recomputed them from raw data that no longer exists, and replaced the old totals with nothing.

A policy does the same thing without anyone typing a command. The lab's next mistake: a refresh policy for `product_hourly` with a 60-day window, on a hypertable keeping 30 days:

```sql
SELECT add_continuous_aggregate_policy('analytics.product_hourly',
       start_offset => interval '60 days', end_offset => interval '1 hour', schedule_interval => interval '15 minutes');
```

TimescaleDB accepted it, and its scheduler **ran the job right away**. The server log:

```
LOG:  continuous aggregate refresh (individual invalidation) on "product_hourly" in window [ 2026-10-20 17:00:00+00, 2026-11-19 01:00:00+00 ]
```

```
    day     | count
------------+-------
 2026-10-20 |  9771
 2026-11-19 | 12006
 2026-11-20 | 11934
```

Exactly the dropped range. `product_hourly` went from 718,543 rows to 369,213; only the hours of 20 October before the window's start survived.

The rule: **a refresh window must end well inside the raw data's retention**: `start_offset` (3 days in section 8) much smaller than `drop_after` (30 days). Late events older than `start_offset` won't be counted in the rollup; that's the price, and it's the right one.

---

## 8. Policies

Everything above, as background jobs that TimescaleDB runs on schedule:

```sql
CALL add_columnstore_policy('analytics.events', after => interval '1 day');            -- a procedure in 2.32: CALL
SELECT add_retention_policy('analytics.events', drop_after => interval '30 days');
SELECT add_continuous_aggregate_policy('analytics.product_hourly',
       start_offset => interval '3 days', end_offset => interval '1 hour', schedule_interval => interval '15 minutes');
SELECT add_continuous_aggregate_policy('analytics.site_daily',
       start_offset => interval '3 days', end_offset => interval '1 day', schedule_interval => interval '1 hour');
CALL add_columnstore_policy('analytics.product_hourly', after => interval '7 days');
SELECT add_retention_policy('analytics.product_hourly', drop_after => interval '400 days');
SELECT job_id, application_name, schedule_interval, config FROM timescaledb_information.jobs WHERE job_id >= 1000 ORDER BY 1;
```

(`SELECT add_columnstore_policy(…)` fails with `is a procedure`: older documentation and blog posts use `SELECT`.)

```
 job_id |              application_name              | schedule_interval |                                    config
--------+--------------------------------------------+-------------------+------------------------------------------------------------------------------
   1000 | Columnstore Policy [1000]                  | 12:00:00          | {"hypertable_id": 1, "compress_after": "1 day"}
   1001 | Refresh Continuous Aggregate Policy [1001] | 00:15:00          | {"end_offset": "01:00:00", "start_offset": "3 days", "mat_hypertable_id": 2}
   1002 | Columnstore Policy [1002]                  | 12:00:00          | {"hypertable_id": 2, "compress_after": "7 days"}
   1003 | Refresh Continuous Aggregate Policy [1003] | 01:00:00          | {"end_offset": "1 day", "start_offset": "3 days", "mat_hypertable_id": 3}
   1004 | Retention Policy [1004]                    | 1 day             | {"drop_after": "30 days", "hypertable_id": 1}
   1005 | Retention Policy [1005]                    | 1 day             | {"drop_after": "400 days", "hypertable_id": 2}
```

| Data | Kept | Compressed after | Refreshed |
|---|---|---|---|
| `events` (raw) | 30 days | 1 day | |
| `product_hourly` | 400 days | 7 days | Every 15 min, last 3 days, not the current hour |
| `site_daily` | Forever | | Every hour, last 3 days, not today |

Watch the jobs like any other scheduled work (Lesson 15.3): `timescaledb_information.job_stats` has `last_run_status`, `next_start` and `total_failures` for each, and a failing retention job is a disk filling up slowly.

---

## 9. Getting events in

### 9.1 One by one, batched, `COPY`

How the API writes events matters more than any index. Three ways, from Node into the hypertable (`npm install pg@8 pg-copy-streams@7`):

```js
// lab: three ways to write clickstream events into the hypertable
import pg from 'pg';
import { pipeline } from 'node:stream/promises';
import { Readable } from 'node:stream';
import { from as copyFrom } from 'pg-copy-streams';
const client = new pg.Client({ connectionString: process.env.DATABASE_URL }); await client.connect();
const types = ['page_view', 'product_view', 'product_view', 'product_view', 'search', 'add_to_cart'];
const ev = (i) => ({ time: new Date(Date.UTC(2026, 11, 19, 1, 0, 0) + i), type: types[i % 6], session: crypto.randomUUID(),
                     customer: i % 3 ? 1 + (i % 50000) : null, seller: 1 + (i % 500), product: 1 + (i % 20000) });
async function timed(label, n, fn) { const t = performance.now(); await fn(); const s = (performance.now() - t) / 1000;
  console.log(`${label.padEnd(40)} ${String(n).padStart(7)} events  ${s.toFixed(2).padStart(6)} s  ${Math.round(n / s).toString().padStart(7)} events/s`); }

await timed('one INSERT per event', 2000, async () => {
  for (let i = 0; i < 2000; i++) { const e = ev(i);
    await client.query('INSERT INTO analytics.events (time, event_type, session_id, customer_id, seller_id, product_id) VALUES ($1,$2,$3,$4,$5,$6)',
                       [e.time, e.type, e.session, e.customer, e.seller, e.product]); } });

await timed('INSERT … unnest, 1,000 per statement', 200000, async () => {
  for (let b = 0; b < 200; b++) { const rows = Array.from({ length: 1000 }, (_, k) => ev(10_000 + b * 1000 + k));
    await client.query(`INSERT INTO analytics.events (time, event_type, session_id, customer_id, seller_id, product_id)
      SELECT * FROM unnest($1::timestamptz[], $2::text[], $3::uuid[], $4::bigint[], $5::bigint[], $6::bigint[])`,
      [rows.map((r) => r.time), rows.map((r) => r.type), rows.map((r) => r.session), rows.map((r) => r.customer), rows.map((r) => r.seller), rows.map((r) => r.product)]); } });

await timed('COPY, 10,000 per COPY', 200000, async () => {
  for (let b = 0; b < 20; b++) {
    const lines = Array.from({ length: 10000 }, (_, k) => { const e = ev(300_000 + b * 10000 + k);
      return `${e.time.toISOString()}\t${e.type}\t${e.session}\t${e.customer ?? '\\N'}\t${e.seller}\t${e.product}\n`; });
    await pipeline(Readable.from(lines), client.query(copyFrom(
      'COPY analytics.events (time, event_type, session_id, customer_id, seller_id, product_id) FROM STDIN'))); } });
await client.end();
```

```
one INSERT per event                        2000 events   20.38 s       98 events/s
INSERT … unnest, 1,000 per statement      200000 events    3.74 s    53535 events/s
COPY, 10,000 per COPY                     200000 events    2.53 s    78957 events/s
```

One event per statement is **98 a second**: each one is a transaction that waits for its own WAL flush (Lesson 11.7), about 10 ms per statement on this lab's disk. Batches spread one flush over 1,000 events: **546× faster**. `COPY` is faster still, but needs an extra package and a text format; `unnest` arrays are fast enough for ShopNest's peak (a few hundred events a second) with headroom to spare.

### 9.2 `src/events.js`: a collector that can't hurt checkout

```js
// src/events.js (Lesson 16.5): the API's clickstream collector.
// Events are buffered in memory and written in batches to the analytics server, never to the primary.
// Analytics must never slow down or break a customer's request: when the buffer is full, events are dropped (and counted).
import pg from 'pg';

const pool = new pg.Pool({ connectionString: process.env.ANALYTICS_URL,      // shopnest_events on the analytics server
                           application_name: 'shopnest-events', max: 2, connectionTimeoutMillis: 2000,
                           query_timeout: 5000 });          // a hung INSERT (dead network) fails instead of blocking every flush
pool.on('error', (err) => console.warn('analytics pool:', err.message));

const MAX_BUFFER = 50_000;          // about 25 s at 2,000 events/s; beyond that, drop
const BATCH = 1_000;
let buffer = [];
export const stats = { accepted: 0, written: 0, dropped: 0, failedFlushes: 0 };

// Called from request handlers: synchronous, never throws, never waits.
export function track(eventType, { sessionId, customerId = null, sellerId = null, productId = null, revenue = null }) {
  if (buffer.length >= MAX_BUFFER) { stats.dropped++; return; }
  buffer.push([new Date(), eventType, sessionId, customerId, sellerId, productId, revenue]);
  stats.accepted++;
}

let flushing = false;
async function flush() {
  if (flushing || buffer.length === 0) return;
  flushing = true;
  try {
    while (buffer.length > 0) {
      const batch = buffer.slice(0, BATCH);
      const col = (i) => batch.map((r) => r[i]);
      const client = await pool.connect();
      try {
        await client.query(
          `INSERT INTO analytics.events (time, event_type, session_id, customer_id, seller_id, product_id, revenue)
           SELECT * FROM unnest($1::timestamptz[], $2::text[], $3::uuid[], $4::bigint[], $5::bigint[], $6::bigint[], $7::numeric[])`,
          [col(0), col(1), col(2), col(3), col(4), col(5), col(6)]);
        client.release();
      } catch (err) {
        client.release(true);                         // after a timeout the connection is in an unknown state: discard it
        throw err;
      }
      buffer = buffer.slice(batch.length);            // only after the INSERT succeeded
      stats.written += batch.length;
    }
  } catch (err) {
    stats.failedFlushes++;                            // the batch stays in the buffer; next flush retries
    if (stats.failedFlushes % 10 === 1) console.warn('event flush failed:', err.message);
  } finally {
    flushing = false;
  }
}
const timer = setInterval(flush, 1000);

export async function closeEvents() { clearInterval(timer); await flush(); await pool.end(); }
```

In a route, after the response is decided:

```js
import { track } from './events.js';
track('product_view', { sessionId: req.session.id, customerId: req.customerId ?? null, sellerId: product.seller, productId: product.id });
```

- **Its own pool, its own server, its own role** (`shopnest_events`: `INSERT` on `events`, `SELECT` on the rollups, nothing on the primary). If the analytics server is down, checkout doesn't know.
- **`track()` is synchronous.** It never awaits the database; the slowest call in the tests below took about 1 ms (a pause of the whole Node process, not a wait for the database), the rest microseconds.
- **Bounded memory.** Past 50,000 buffered events, new ones are dropped and counted. Losing clicks during an outage is acceptable; an API process running out of memory isn't.

### 9.3 Three outages

A test script calls `track()` 2,000 times a second for 30 seconds:

```js
// lab: 2,000 events/s for 30 s; the caller measures how long track() takes
import { track, stats, closeEvents } from './events.js';
const t0 = Date.now(); let maxTrackUs = 0;
const timer = setInterval(() => {
  for (let i = 0; i < 200; i++) {
    const t = process.hrtime.bigint();
    track(i % 5 ? 'product_view' : 'page_view', { sessionId: crypto.randomUUID(), sellerId: 1 + (i % 500), productId: 1 + i });
    maxTrackUs = Math.max(maxTrackUs, Number(process.hrtime.bigint() - t) / 1000);
  }
}, 100);
const report = setInterval(() => console.log(`${String(Math.round((Date.now() - t0) / 1000)).padStart(3)} s ${JSON.stringify(stats)}`), 5000);
await new Promise((r) => setTimeout(r, 30_000));
clearInterval(timer); clearInterval(report);
await new Promise((r) => setTimeout(r, 3000));
await closeEvents();
console.log(`end  ${JSON.stringify(stats)}, slowest track() ${maxTrackUs.toFixed(0)} µs`);
```

```bash
podman run -d --name evt --network lab165net -v "$PWD:/app:z" -w /app \
  -e ANALYTICS_URL=postgres://shopnest_events:events_pw@10.16.5.5/shopnest_analytics docker.io/library/node:22-alpine node src/events-test.js
sleep 5; podman network disconnect lab165net lab165db         # the analytics server becomes unreachable
sleep 20; podman network connect --ip 10.16.5.5 lab165net lab165db
podman wait evt; podman logs evt
```

Three versions of the collector, three results:

**Without `query_timeout`, a 10-second outage:**

```
 10 s {"accepted":19800,"written":18000,"dropped":0,"failedFlushes":0}
 15 s {"accepted":29800,"written":18000,"dropped":0,"failedFlushes":0}
 20 s {"accepted":39800,"written":18000,"dropped":0,"failedFlushes":0}
 25 s {"accepted":49800,"written":49600,"dropped":0,"failedFlushes":0}
end  {"accepted":59800,"written":59800,"dropped":0,"failedFlushes":0}
```

Nothing lost, but look at `failedFlushes: 0`: the `INSERT` in flight simply **hung** on the dead connection and finished when the network came back. A longer outage (a dead server instead of a network blip) would hang it until TCP gave up, many minutes later, with every flush waiting behind it.

**With `query_timeout`, but reusing the connection, a 20-second outage:** the hung `INSERT` failed after 5 s as intended, and then every later flush failed too, until the end of the test, **after the network was back**:

```
event flush failed: Query read timeout
 20 s {"accepted":39800,"written":10000,"dropped":0,"failedFlushes":4}
 25 s {"accepted":49800,"written":10000,"dropped":0,"failedFlushes":6}
end  {"accepted":59800,"written":10000,"dropped":0,"failedFlushes":9}
```

After a client-side timeout, the connection is in an unknown state (the server may still be answering the old query), and `pg.Pool` had put it back in the pool. **The version above discards it** (`release(true)`):

```
event flush failed: Query read timeout
 25 s {"accepted":49800,"written":9000,"dropped":0,"failedFlushes":5}
end  {"accepted":59000,"written":59000,"dropped":800,"failedFlushes":8}
```

Recovered once the network returned; **800 events dropped** when the buffer reached its limit during the 20 seconds. As designed.

But the table held **60,000 rows** for 59,000 written: one batch that timed out on the client had in fact been committed on the server, and the retry wrote it again. Delivery is **at least once**: clickstream counts can be slightly high after an outage. That's fine for "views per hour"; it's why ShopNest's **revenue numbers come from `shop.orders`** (replicated from the primary, Lesson 14.4), never from `purchase` events. (Exercise Q3 removes the duplicates.)

---

## 10. Licensing, and the plain-PostgreSQL version

### 10.1 Two editions

TimescaleDB ships under two licenses. Hypertables are Apache 2.0; compression, continuous aggregates and policies are under the **Timescale License** (TSL, the "Community edition"): free to use and modify, but cloud providers may not offer it as a hosted service. Many managed PostgreSQL services therefore offer TimescaleDB's Apache edition only, or no TimescaleDB at all. The lab switched to the Apache edition (`timescaledb.license = 'apache'`, a restart):

```
SELECT count(*) FROM analytics.events WHERE time >= '2026-12-10' AND time < '2026-12-11';
ERROR:  querying compressed data is not supported under the current "timescaledb.license"
DETAIL:  Chunk "_hyper_1_52_chunk" is compressed and requires the TimescaleDB Community Edition to query.

SELECT compress_chunk(…);
ERROR:  function "compress_chunk" is not supported under the current "apache" license

CREATE MATERIALIZED VIEW analytics.x WITH (timescaledb.continuous) AS …;
ERROR:  functionality not supported under the current "apache" license.

SELECT add_retention_policy('analytics.t2', drop_after => interval '30 days');
ERROR:  function "add_retention_policy" is not supported under the current "apache" license
```

`create_hypertable` still worked. Everything else in sections 5–8 didn't, and the worst line is the first: **already-compressed data couldn't be read**. Moving a database like this one to a service with only the Apache edition (`pg_dump`/restore, Lesson 14.1) means decompressing everything first, and having the disk for it. Check what your hosting offers before you depend on it.

### 10.2 Without TimescaleDB

Everything here can be built from core PostgreSQL, with more work: daily partitions (Lesson 12.1), and a rollup table refreshed by a scheduled job:

```sql
CREATE TABLE pgonly.events (LIKE analytics.events) PARTITION BY RANGE (time);
SELECT format('CREATE TABLE pgonly.events_%s PARTITION OF pgonly.events FOR VALUES FROM (%L) TO (%L)',
              to_char(d, 'YYYYMMDD'), d, d + interval '1 day')
FROM generate_series(timestamptz '2026-11-19', timestamptz '2026-12-20', interval '1 day') d \gexec
CREATE INDEX ON pgonly.events (seller_id, time);

CREATE TABLE pgonly.product_hourly (
    hour timestamptz NOT NULL, seller_id bigint NOT NULL, product_id bigint NOT NULL,
    views bigint NOT NULL, carts bigint NOT NULL, purchases bigint NOT NULL, revenue numeric,
    PRIMARY KEY (seller_id, hour, product_id));

-- the refresh job: recompute the last p_hours hours completely, and replace them
CREATE PROCEDURE pgonly.refresh_product_hourly(p_hours int DEFAULT 3) LANGUAGE sql AS $$
    DELETE FROM pgonly.product_hourly WHERE hour >= date_trunc('hour', now()) - make_interval(hours => p_hours);
    INSERT INTO pgonly.product_hourly
    SELECT date_trunc('hour', time), seller_id, product_id,
           count(*) FILTER (WHERE event_type = 'product_view'), count(*) FILTER (WHERE event_type = 'add_to_cart'),
           count(*) FILTER (WHERE event_type = 'purchase'), sum(revenue)
    FROM   pgonly.events
    WHERE  time >= date_trunc('hour', now()) - make_interval(hours => p_hours) AND product_id IS NOT NULL
    GROUP  BY 1, 2, 3;
$$;
```

With the same 2.36 million events (the 30 days left after retention, plus section 9.1's benchmark events):

| | TimescaleDB | Plain PostgreSQL |
|---|---|---|
| Storage for 2.36 M events | **117 MB** (30 of 32 chunks compressed) | 302 MB |
| Rollup: first build | 16 s (60 days, before retention) | 4.3 s (31 days) |
| Rollup: refresh | Only changed buckets | The last N hours, always: **350 ms** for a window of 405,000 events |
| Q1 from the rollup | 0.6 ms | 0.6 ms |
| Late events (older than the window) | Tracked and recomputed (within `start_offset`) | Missed, unless the window is widened |
| New partitions | Automatic | A job must create them ahead of time (Lesson 12.1, 11.4) |
| Retention | `add_retention_policy` | `DROP TABLE` on old partitions, by a job |
| Real-time "current hour" | `materialized_only = false` | A `UNION ALL` of the rollup and a query on raw data |
| Compression | Columnstore, 7× | None (TOAST compresses only large values) |

Run the procedure every 5–15 minutes with Lesson 11.5's advisory lock so two runs never overlap, and the dashboards work. What plain PostgreSQL can't match is the storage: at ShopNest's volume that's 24 GB instead of 3.5 GB for 30 days of raw clicks (section 5.1).

---

## 11. Citus, in overview

### 11.1 When one server isn't enough

Everything so far runs on one analytics server. TimescaleDB makes that server go much further, but at some point (tens of terabytes, or more concurrent heavy queries than one machine's cores) the data has to be **spread over several servers**. That's what **Citus** does: a PostgreSQL extension that turns a group of PostgreSQL servers into one distributed database. A **coordinator** holds the metadata and plans queries; **workers** hold **shards**, pieces of each distributed table.

```bash
for n in 1 2; do
  podman run -d --name lab165w$n --network lab165net --ip 10.16.5.2$n \
         -e POSTGRES_PASSWORD=postgres -e POSTGRES_HOST_AUTH_METHOD=trust docker.io/citusdata/citus:postgres_18
done
podman run -d --name lab165coord --network lab165net --ip 10.16.5.20 \
       -e POSTGRES_PASSWORD=postgres -e POSTGRES_HOST_AUTH_METHOD=trust docker.io/citusdata/citus:postgres_18
```

(`trust` only inside the lab network, so the nodes can connect to each other without setting up passwords. A real cluster uses Lesson 13.3's TLS and `scram-sha-256`, with a `.pgpass` for the node-to-node connections.)

```sql
-- on the coordinator
SELECT citus_set_coordinator_host('10.16.5.20', 5432);
SELECT citus_add_node('10.16.5.21', 5432);
SELECT citus_add_node('10.16.5.22', 5432);

CREATE TABLE events (time timestamptz NOT NULL, event_type text NOT NULL, session_id uuid NOT NULL,
                     customer_id bigint, seller_id bigint, product_id bigint, revenue numeric(12,2));
SELECT create_distributed_table('events', 'seller_id');            -- 32 shards, by hash of seller_id
CREATE TABLE products (id bigint PRIMARY KEY, seller_id bigint NOT NULL, name text NOT NULL);
SELECT create_reference_table('products');                        -- a full copy on every node
```

19 days of events from the TimescaleDB server, copied across with `COPY … TO STDOUT | COPY … FROM STDIN` (page views and searches have no seller, so the copy used `coalesce(seller_id, 0)`):

```
COPY 1578631
  nodename  | shards | size
------------+--------+-------
 10.16.5.21 |     16 | 59 MB
 10.16.5.22 |     16 | 82 MB
```

### 11.2 Three kinds of query

```sql
EXPLAIN (COSTS OFF) SELECT date_trunc('hour', time), count(*) FROM events
WHERE seller_id = 42 AND event_type = 'product_view' GROUP BY 1;
```

```
 Custom Scan (Citus Adaptive)
   Task Count: 1
   ->  Task
         Node: host=10.16.5.22 port=5432 dbname=postgres
         ->  GroupAggregate
               ->  Sort
                     ->  Seq Scan on events_102035 events
                           Filter: ((seller_id = 42) AND (event_type = 'product_view'::text))
```

**Router query**: the filter on the distribution column names one shard, so the coordinator sends the whole query to one worker. A seller's dashboard costs one shard's work, however many workers there are.

```sql
EXPLAIN (COSTS OFF) SELECT date_trunc('day', time) AS day, count(*) FILTER (WHERE event_type = 'purchase') FROM events GROUP BY 1;
```

```
 HashAggregate
   Group Key: remote_scan.day
   ->  Custom Scan (Citus Adaptive)
         Task Count: 32
         Tasks Shown: One of 32
         ->  Task
               ->  HashAggregate
                     ->  Seq Scan on events_102008 events
```

**Multi-shard query**: 32 tasks in parallel across the workers, each aggregating its shard, the coordinator combining the partial results. This is how the funnel scales: more workers, more cores on it.

A join with the reference table stays on one worker too (`Task Count: 1`, `Nested Loop` with `products_102040` locally): every worker has all products.

### 11.3 The distribution column decides everything

```sql
SELECT shardid, nodename, pg_size_pretty(shard_size) FROM citus_shards
WHERE table_name = 'events'::regclass ORDER BY shard_size DESC LIMIT 3;
SELECT round(100.0 * count(*) FILTER (WHERE seller_id = 0) / count(*), 1) AS pct_seller_0 FROM events;
```

```
 shardid |  nodename  | pg_size_pretty
---------+------------+----------------
  102021 | 10.16.5.22 | 31 MB
  102032 | 10.16.5.21 | 5856 kB
  102016 | 10.16.5.21 | 5344 kB
 pct_seller_0
--------------
         22.8
```

**A hot shard**: every event without a seller (22.8% of all rows) has the same `seller_id`, 0, so they all hash to one shard, 5× the size of the others, on one worker. A large seller would do the same. The distribution column must have many values of similar size, and be in the `WHERE` of most queries. For ShopNest's clickstream, `session_id` spreads perfectly but makes every seller dashboard a 32-shard query; `seller_id` makes dashboards router queries but needs the seller-less events kept elsewhere (a separate table, or a separate distribution).

Citus has its own time-series tools as well: `create_time_partitions()` and `drop_old_time_partitions()` for partitioned distributed tables, and a columnar storage (the `citus_columnar` extension; it isn't created by default):

```sql
CREATE EXTENSION citus_columnar;
CREATE TABLE events_col (LIKE events) USING columnar;
INSERT INTO events_col SELECT * FROM events;
```

```
 columnar_size
---------------
 21 MB
```

21 MB against 141 MB as rows.

### 11.4 ShopNest's decision

Not now. ShopNest's analytics fits on one server: 30 days of raw clicks in about 3.5 GB compressed, rollups for years in a few gigabytes more. Citus would add a coordinator, workers, a distribution design that every table must follow, and operations (rebalancing shards, upgrading several servers together, Lesson 14.5's HA for each node) for a problem ShopNest doesn't have. It's the step after "the analytics server's biggest instance isn't enough", and the time to design for it is when the data model is still easy to change, not when the server is full.

---

## 12. Apply it to ShopNest

### 12.1 `ops/analytics_timeseries.sql`

```sql
-- ops/analytics_timeseries.sql: ShopNest's clickstream on the analytics server (Lesson 16.5).
-- Run as postgres in shopnest_analytics (Lesson 14.4's analytics server), once:
--   psql -U postgres -d shopnest_analytics -v ON_ERROR_STOP=1 -v events_pw="$EVENTS_PW" -f ops/analytics_timeseries.sql
-- Needs the TimescaleDB *Community* edition (timescaledb.license = 'timescale') in shared_preload_libraries.
ALTER SYSTEM SET timescaledb.telemetry_level = off;              -- no reports to Timescale
SELECT pg_reload_conf();
CREATE EXTENSION IF NOT EXISTS timescaledb;                       -- not trusted: a superuser installs it

CREATE ROLE shopnest_events LOGIN PASSWORD :'events_pw';          -- the API's event collector and dashboard reads
CREATE SCHEMA analytics;

-- Raw events: append-only, no personal data (no IP, no user agent, no email).
CREATE TABLE analytics.events (
    time        timestamptz   NOT NULL,
    event_type  text          NOT NULL CHECK (event_type IN ('page_view','product_view','search','add_to_cart','checkout','purchase')),
    session_id  uuid          NOT NULL,
    customer_id bigint,                  -- NULL when not logged in
    seller_id   bigint,                  -- NULL for page views and searches
    product_id  bigint,
    revenue     numeric(12,2)            -- purchase events only
);
SELECT create_hypertable('analytics.events', by_range('time', interval '1 day'));
CREATE INDEX events_seller_time_idx ON analytics.events (seller_id, time DESC);

-- Columnstore (compression) for chunks older than a day, segmented by what dashboards filter on.
ALTER TABLE analytics.events SET (timescaledb.enable_columnstore = true,
                                  timescaledb.segmentby = 'seller_id',
                                  timescaledb.orderby = 'time DESC');
CALL add_columnstore_policy('analytics.events', after => interval '1 day');

-- Rollups. Refresh windows stay far inside the raw retention (30 days): a refresh over a
-- dropped range deletes the rollup's history (section 7.2).
CREATE MATERIALIZED VIEW analytics.product_hourly WITH (timescaledb.continuous) AS
SELECT time_bucket('1 hour', time) AS hour, seller_id, product_id,
       count(*) FILTER (WHERE event_type = 'product_view') AS views,
       count(*) FILTER (WHERE event_type = 'add_to_cart')  AS carts,
       count(*) FILTER (WHERE event_type = 'purchase')     AS purchases,
       sum(revenue)                                        AS revenue
FROM   analytics.events
WHERE  product_id IS NOT NULL
GROUP  BY 1, 2, 3
WITH NO DATA;
ALTER MATERIALIZED VIEW analytics.product_hourly SET (timescaledb.materialized_only = false,   -- the newest hour, live
                                                      timescaledb.enable_columnstore = true,
                                                      timescaledb.segmentby = 'seller_id',
                                                      timescaledb.orderby = 'hour DESC');
SELECT add_continuous_aggregate_policy('analytics.product_hourly',
       start_offset => interval '3 days', end_offset => interval '1 hour', schedule_interval => interval '15 minutes');
CALL add_columnstore_policy('analytics.product_hourly', after => interval '7 days');

CREATE MATERIALIZED VIEW analytics.site_daily WITH (timescaledb.continuous) AS
SELECT time_bucket('1 day', time) AS day, event_type,
       count(*) AS events, count(DISTINCT session_id) AS sessions, sum(revenue) AS revenue
FROM   analytics.events
GROUP  BY 1, 2
WITH NO DATA;
ALTER MATERIALIZED VIEW analytics.site_daily SET (timescaledb.materialized_only = false);
SELECT add_continuous_aggregate_policy('analytics.site_daily',
       start_offset => interval '3 days', end_offset => interval '1 day', schedule_interval => interval '1 hour');

-- Retention: raw events 30 days, hourly rollup 400 days, daily rollup forever.
SELECT add_retention_policy('analytics.events', drop_after => interval '30 days');
SELECT add_retention_policy('analytics.product_hourly', drop_after => interval '400 days');

-- The collector writes events; dashboards read rollups. Analysts (Lesson 13.1) read rollups too.
GRANT USAGE ON SCHEMA analytics TO shopnest_events, shopnest_readonly;
GRANT INSERT ON analytics.events TO shopnest_events;
GRANT SELECT ON analytics.product_hourly, analytics.site_daily TO shopnest_events, shopnest_readonly;
```

Tested on a fresh database: six jobs (section 8's table), and as `shopnest_events`:

```sql
INSERT INTO analytics.events (time, event_type, session_id, seller_id, product_id) VALUES (now(), 'product_view', uuidv7(), 42, 777);
SELECT hour, views FROM analytics.product_hourly;
SELECT count(*) FROM analytics.events;
```

```
INSERT 0 1
          hour          | views
------------------------+-------
 2026-12-19 16:00:00+00 |     1
ERROR:  permission denied for table events
```

The new event appeared in the hourly rollup at once (the current hour comes from raw data, `materialized_only = false`), and the collector can't read raw events: the view reads them with its owner's privileges.

- **The rollups' data isn't filtered by seller.** The API reads `product_hourly` with `WHERE seller_id = $1`, the seller coming from the session, as for every seller route; `shopnest_events` can read every seller's rows, so it's a role for the API only.
- **`shopnest_readonly`** must exist on the analytics server (Lesson 13.1's `ops/roles.sql` runs on every server).

### 12.2 Where it all runs

```
 API (×4) ──checkout, orders──► primary (Patroni, Lessons 14.5, 15.2)
    │                              │ logical replication (Lesson 14.4): orders, items, products, customers (no PII)
    │ src/events.js                ▼
    └──batches, shopnest_events──► analytics server: TimescaleDB
                                     analytics.events (hypertable, compressed after 1 day, kept 30 days)
                                     analytics.product_hourly, site_daily (continuous aggregates)
                                     shop.orders … (replicated: revenue, the numbers that matter)
 sellers' dashboards ◄── API reads rollups (seller_id from the session)
 analysts ◄── shopnest_readonly: rollups and replicated tables
```

### 12.3 Clean up the lab

```bash
podman rm -f -v lab165db lab165coord lab165w1 lab165w2
podman network rm lab165net
```

---

## 13. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Clickstream in the checkout database | Millions of writes, WAL and vacuum work next to orders | A separate analytics server |
| `DELETE` for retention | 2.6 s and 262 MB of WAL per 30 days, no space returned | Chunks (or partitions) and `drop_chunks` / `DROP TABLE` |
| Expecting partitions to speed up full-history reports | 415 ms with or without chunks | Compression and rollups |
| `segmentby` on a column with millions of values | Tiny batches, little compression | A column most queries filter on, with many rows per value per chunk |
| A rollup at the finest grain "just in case" | 718,543 rows, bigger than the raw data | Group by what the dashboard shows; compress old rollup chunks |
| Trusting real-time aggregation for buckets already materialized | Today showed 3 purchases instead of 253 | A refresh policy with `end_offset` ≥ one bucket; no manual refresh up to now |
| A refresh window wider than the raw retention | 30 days of rollup history erased by the scheduler | `start_offset` far smaller than `drop_after` |
| `SELECT add_columnstore_policy(…)` | `is a procedure` | `CALL` |
| Summing daily distinct counts into months | Sessions counted twice | Distinct counts per period, or `hyperloglog` |
| One `INSERT` per event | 98 events/s | Batches (`unnest`) or `COPY`: 53,000–79,000/s |
| Writing events inside the request | Checkout slows down or fails when analytics does | Buffer in memory, flush in the background, drop when full |
| `query_timeout` without discarding the connection | Flushes fail forever after the network recovers | `release(true)` after an error |
| Revenue from clickstream `purchase` events | Numbers too high after retries (at-least-once) | Revenue from the replicated `orders` table |
| Leaving telemetry on | Usage data sent to a third party | `timescaledb.telemetry_level = off` |
| Relying on TSL features on a host that offers only the Apache edition | Compressed data unreadable | Check the edition; decompress before moving |
| A Citus distribution column with one huge value | A hot shard with 22.8% of the rows | Many similar-sized values; keep outliers out |

---

## 14. Exercises

**Q1.** Marketing wants the funnel per **week** for two years, and the hourly rollup is dropped after 400 days. Build it from `site_daily` (a hierarchical continuous aggregate, or a plain query). Which of `site_daily`'s columns can be rolled up to weeks correctly, and which can't?

**Q2.** A seller asks: "Which of my products are viewed a lot but rarely bought?" Write the query against `product_hourly` for the last 30 days. Then: the seller also wants it for the last 13 months. What fails, and what would you add?

**Q3.** Remove section 9.3's duplicates: give each event an id so a retried batch can't insert the same events twice. What must the unique constraint include on a hypertable, what does it cost, and is it worth it for a clickstream?

**Q4.** A mobile app sends events in batches when it's back online, sometimes three days late. What happens to them in the raw table, in `product_hourly`, and in `site_daily`, with section 8's policies? What would you change if late mobile events mattered?

**Q5.** ShopNest grows 10×: 50 million events a day. Using the lab's numbers (section 5.1), estimate the raw storage for 30 days, compressed, and the cost of the daily compression job. At what point would you consider Citus, and what would you choose as the distribution column?

**Q6.** The analytics server is on a managed service that offers TimescaleDB's Apache edition only. Which parts of `ops/analytics_timeseries.sql` must change, and how would you replace each (section 10.2)?

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** `events` and `revenue` are sums, so weekly = sum of daily:

```sql
SELECT time_bucket('1 week', day) AS week, event_type, sum(events) AS events, sum(revenue) AS revenue
FROM   analytics.site_daily WHERE day >= now() - interval '2 years'
GROUP  BY 1, 2 ORDER BY 1;
```

A continuous aggregate on top of a continuous aggregate (a hierarchical one) makes this incremental too: `CREATE MATERIALIZED VIEW analytics.site_weekly WITH (timescaledb.continuous) AS SELECT time_bucket('1 week', day) …, sum(events), sum(revenue) FROM analytics.site_daily GROUP BY …`. **`sessions` can't** be summed: a session that spans midnight is counted on both days, and weekly unique sessions need `count(DISTINCT session_id)` over a week of raw events, which no longer exist after 30 days. Either keep a `site_weekly` rollup built from raw data (refreshed before retention drops it), or store a mergeable approximation (`hyperloglog` from the separate TimescaleDB Toolkit extension, whose states can be combined across days). Note the week boundary too: `time_bucket('1 week', …)` starts weeks on Monday.

**A2.**

```sql
SELECT product_id, sum(views) AS views, sum(purchases) AS purchases,
       round(100.0 * sum(purchases) / nullif(sum(views), 0), 2) AS conversion_pct
FROM   analytics.product_hourly
WHERE  seller_id = $1 AND hour >= now() - interval '30 days'
GROUP  BY product_id
HAVING sum(views) >= 100
ORDER  BY conversion_pct ASC NULLS FIRST, views DESC
LIMIT  20;
```

`HAVING sum(views) >= 100` keeps products with too few views to judge out of the list. For 13 months, `product_hourly` is fine (kept 400 days), but the query reads 13 × 30 × 24 hours of that seller's products: slower each month. Add a `product_daily` rollup (hierarchical, on `product_hourly`), kept for years: 24× fewer rows, and the monthly report reads that.

**A3.** Add `event_id uuid NOT NULL` (generated in `track()` with `crypto.randomUUID()`, so a retried batch carries the same ids) and `UNIQUE (event_id, time)`. On a hypertable, **every unique index must include the partitioning column** (`time`), like a partitioned table's primary key (Lesson 12.1, section 3.1); because the collector also sets `time` in `track()`, a retry has the same `(event_id, time)`. Insert with `ON CONFLICT (event_id, time) DO NOTHING`. The cost: one more index on the largest table (a random uuid on every row, so poorly compressible, maybe a third of the hypertable's size), and every insert checking it, including against compressed chunks. For clickstream counts, a fraction of a percent of duplicates after rare outages usually isn't worth that. For anything money-related it would be, but money comes from `orders` anyway.

**A4.** The **raw table** accepts them: a 3-day-old event goes into its (compressed) chunk, like section 5.3's late insert, and is recompressed by the policy. **`product_hourly`** (refresh window 3 days) picks them up only if they arrive before the bucket leaves the window: events exactly 3 days late are on the edge, older ones are never counted. **`site_daily`** is the same, with a daily bucket. If late mobile events matter, widen both refresh windows to, say, 7 days (still far inside the 30-day retention, section 7.2), at the cost of each refresh re-checking a longer range (only buckets with changes are recomputed), and have the app send its own event time, never the arrival time.

**A5.** Section 5.1: about 23 bytes per event compressed, 164 as rows with indexes. 50 M events/day: about **1.15 GB/day compressed**, so **35 GB for 30 days** of raw clicks (about 8 GB/day before compression, for the one day kept as rows). The lab compressed about 65,000 events per chunk per 0.1 s (6.4 s for 60 chunks), so a 50-million-event chunk is roughly 80 s of compression work a day: fine. Rollups grow with the number of groups, not events. One server still handles this. Citus becomes worth it when one server's cores can't run the dashboards' and analysts' concurrent queries fast enough, or the retained data no longer fits one server. The distribution column: `seller_id` (dashboards become router queries) with seller-less events in a separate table distributed by `session_id`, or `session_id` everywhere if most queries are site-wide; never a column with one dominant value (section 11.3).

**A6.** Only `create_hypertable` survives (the Apache edition has hypertables). Replace:

- **Compression**: nothing equivalent in core PostgreSQL. Keep less raw data (7 days instead of 30), or archive old days to files (`COPY` to compressed CSV/Parquet in object storage) before dropping them.
- **Continuous aggregates**: rollup tables with a refresh procedure (section 10.2), scheduled every 5–15 minutes (`pg_cron` if the service offers it, otherwise the jobs host with Lesson 11.5's advisory lock).
- **Real-time current hour**: a view that `UNION ALL`s the rollup with an aggregate of raw data for the hours after the last refresh.
- **Retention policies**: a scheduled `SELECT drop_chunks('analytics.events', older_than => now() - interval '30 days')` (`drop_chunks` itself is in the Apache edition), and `DELETE` (or partitioned tables and `DROP`) for the rollups.
- **Columnstore policies**: removed.

</details>

---

## Summary

- **Clickstream** is append-only, high-volume and valuable only in totals: it goes to the **analytics server** (Lesson 14.4), never next to checkout.
- A **hypertable** partitions by time into **chunks** automatically: 61 one-day chunks for 60 days, chunk exclusion for recent data, a newest-first aggregate that stopped after 4 chunks. A full 60-day report took **415 ms** with or without chunks: partitioning isn't what speeds up history.
- **Compression** (columnstore, `segmentby seller_id`): **640 → 92 MB**, the funnel **415 → 114 ms** with vectorized columnar aggregation, a seller's day in 6 buffers. Late inserts (15 ms) and a customer's deletion (99 ms) still work.
- **Continuous aggregates**: dashboards in **under 1 ms**. Size follows the number of groups: the per-product hourly rollup was **bigger than the raw data** (110 MB, 11× smaller once compressed). **Real-time** aggregation only covers buckets after the watermark (**3 purchases shown instead of 253**): use a policy `end_offset`, not manual refreshes up to now.
- **Retention**: `drop_chunks` in 0.11 s and 1.7 MB of WAL instead of 2.6 s and 262 MB, with the space returned. A refresh over dropped data **erased 30 days of rollup history**, once by hand, once by a policy that ran the moment it was created: refresh windows far inside retention.
- **Ingest**: 98 events/s one by one, 53,535 batched, 78,957 with `COPY`. `src/events.js` buffers, batches, times out, **discards broken connections**, and drops events rather than slow checkout; its retries are at-least-once, so revenue comes from `orders`.
- **Licensing**: compression, continuous aggregates and policies need the Community edition; under the Apache edition **compressed data couldn't be read**. Plain PostgreSQL (partitions plus a rollup job) does the same work with 2.6× more storage and more code.
- **Citus** spreads tables over workers: router queries for one seller, parallel multi-shard queries for the funnel, reference tables for joins. A distribution value covering 22.8% of rows made a **hot shard**. ShopNest doesn't need it yet.

**Next:** [Lesson 17.1: The Full ShopNest Schema](../17_capstone/1_full_shopnest_schema.md). Sixteen chapters built ShopNest one migration at a time. The capstone puts them together: the complete production schema, end to end, from `001` to `029` and the ops files beside them.
