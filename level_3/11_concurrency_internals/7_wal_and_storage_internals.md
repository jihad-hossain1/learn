# Lesson 11.7: WAL & Storage Internals

> **Level:** Advanced · **Time:** about 80 minutes · **Needs:** Lessons 7.1 (`COMMIT`), 10.5 (`pg_stat_statements`), 11.1 (`pageinspect`, tuples, `ctid`), 11.6 (FSM, visibility map, HOT, replication slots)

## What you'll learn

1. Where a table **lives on disk**: the data directory, `relfilenode`, 1 GB segment files and the `_fsm` / `_vm` forks
2. The **8 KB page**: page header, line pointers, the 24-byte tuple header, and how **column order** wastes space through alignment padding
3. **TOAST**: what happens to values over ~2 KB, `pglz` vs `lz4` compression, and why `SELECT *` on wide rows is expensive
4. **Shared buffers** and **dirty pages**: an `INSERT` changes memory, not the table file
5. The **Write-Ahead Log (WAL)**: LSNs, WAL records, and reading them with **`pg_walinspect`**
6. **Checkpoints** and **full-page writes**: why the same `UPDATE` writes 49× more WAL right after a checkpoint
7. **Crash recovery** and the durability knobs: `synchronous_commit`, unlogged tables, and the settings you must **never** turn off
8. What makes **`pg_wal` fill the disk**, and how to stop it

> 🧪 No migration. You'll use a few small `lab.*` tables. `pageinspect`, `pg_walinspect` and `pg_buffercache` need a **superuser**, so connect as `postgres` to `shopnest_dev` (never do this in production).
>
> ⚠️ **Your numbers will differ.** File names, LSNs and XIDs are server-wide counters, and timings depend on your disk. The **patterns** will be the same. All output here is from PostgreSQL 18 in the Docker container from the setup guide (`docker run --name pg … postgres:18`).

---

## 0. Setup

```bash
psql -h localhost -U postgres -d shopnest_dev
```

```sql
CREATE EXTENSION IF NOT EXISTS pageinspect;     -- read raw pages (Lesson 11.1)
CREATE EXTENSION IF NOT EXISTS pg_walinspect;   -- read WAL records (PostgreSQL 15+)
CREATE EXTENSION IF NOT EXISTS pg_buffercache;  -- look inside shared_buffers
CREATE SCHEMA IF NOT EXISTS lab;

DROP TABLE IF EXISTS lab.disk_orders;
CREATE TABLE lab.disk_orders (
    id           bigint        GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    customer_id  bigint        NOT NULL,
    status       text          NOT NULL,
    total_amount numeric(12,2) NOT NULL,
    placed_at    timestamptz   NOT NULL
) WITH (autovacuum_enabled = off);   -- lab only: keep the page still while we look at it
```

---

## 1. The ShopNest problem

Flash sale, 14:31. A customer clicks **Pay**, the card is charged, and the API runs:

```sql
BEGIN;
INSERT INTO shop.orders (...) VALUES (...);
INSERT INTO shop.order_items (...) VALUES (...);
COMMIT;
```

PostgreSQL answers `COMMIT`, and the app shows **"Order confirmed"**. **Two milliseconds later the server loses power.**

The team has questions:

- After the reboot, **is the order there?** The table file on disk was never written. Postgres only changed a page in memory.
- The analytics team wants to log 5,000 click events per second, and a blog post says "set `fsync = off`, it's 100× faster". **Is that safe?**
- Last month the disk filled up at 3 AM. The tables were fine; the **`pg_wal`** folder had grown to 180 GB. **Why?**

To answer them you need to know what PostgreSQL actually writes to disk, and **in what order**. That's this lesson.

---

## 2. Where a table lives on disk

Everything is under the **data directory**:

```sql
SHOW data_directory;                              -- /var/lib/postgresql/18/docker
SELECT pg_relation_filepath('lab.disk_orders');   -- base/16384/32801
```

`base/16384/32801` means: database with OID **16384**, file number (**`relfilenode`**) **32801**. A table is just a file:

```bash
docker exec pg bash -c 'ls -l /var/lib/postgresql/18/docker/base/16384/32801*'
```

Once the table has a row and has been vacuumed, the folder holds:

```
-rw-------. 1 postgres postgres  8192 Dec 17 14:35 .../base/16384/32801
-rw-------. 1 postgres postgres 24576 Dec 17 14:35 .../base/16384/32801_fsm
-rw-------. 1 postgres postgres  8192 Dec 17 14:35 .../base/16384/32801_vm
```

| File | Called | What's in it |
|---|---|---|
| `32801` | **main fork** | The rows, in 8 KB pages |
| `32801_fsm` | **free space map** | How much free room each page has, so `INSERT` can find space (Lesson 11.6) |
| `32801_vm` | **visibility map** | 2 bits per page: all-visible, all-frozen (Lessons 9.4, 11.6) |
| `32801_init` | **init fork** | Only for **unlogged** tables (section 9) |
| `32801.1`, `32801.2`, … | **segments** | A table over 1 GB is split into 1 GB files |

Every index is a separate file too (`SELECT pg_relation_filepath('lab.disk_orders_pkey');`).

> 💡 The `relfilenode` **changes** whenever the table is rewritten: `TRUNCATE`, `VACUUM FULL`, `CLUSTER`, and `ALTER TABLE`s that rewrite (Lesson 12.4). PostgreSQL writes a new file and switches over at commit, which is why a rolled-back `TRUNCATE` costs nothing.

Other folders in the data directory you'll meet in this lesson:

| Folder | Holds |
|---|---|
| `base/` | One subfolder per database, with the table and index files |
| `pg_wal/` | The **Write-Ahead Log**: 16 MB segment files (section 6) |
| `pg_xact/` | The commit status of each transaction (2 bits per XID: in progress, committed, aborted). This is what turns `xmin` into "committed?" (Lesson 11.1) |

---

## 3. The 8 KB page

Every table and index file is a sequence of **8,192-byte pages** (also called blocks). Insert three orders (three separate statements, so three transactions), then look at page 0:

```sql
INSERT INTO lab.disk_orders (customer_id, status, total_amount, placed_at) VALUES (42, 'pending', 129.50, '2026-12-17 10:00+00');
INSERT INTO lab.disk_orders (customer_id, status, total_amount, placed_at) VALUES (43, 'pending',  59.00, '2026-12-17 10:05+00');
INSERT INTO lab.disk_orders (customer_id, status, total_amount, placed_at) VALUES (44, 'pending',  75.25, '2026-12-17 10:06+00');

SELECT lower, upper, special, pagesize
FROM   page_header(get_raw_page('lab.disk_orders', 0));
```

```
 lower | upper | special | pagesize
-------+-------+---------+----------
    36 |  8000 |    8192 |     8192
```

```sql
SELECT lp, lp_off, lp_len, t_hoff, t_xmin, t_ctid
FROM   heap_page_items(get_raw_page('lab.disk_orders', 0));
```

```
 lp | lp_off | lp_len | t_hoff | t_xmin | t_ctid
----+--------+--------+--------+--------+--------
  1 |   8128 |     64 |     24 |    759 | (0,1)
  2 |   8064 |     64 |     24 |    760 | (0,2)
  3 |   8000 |     64 |     24 |    761 | (0,3)
```

The page fills from **both ends**:

```
byte 0                                                                  8192
┌──────────┬─────┬─────┬─────┬──────────────────────┬────────┬────────┬────────┐
│  header  │ lp1 │ lp2 │ lp3 │      free space      │ tuple3 │ tuple2 │ tuple1 │
│ 24 bytes │  4  │  4  │  4  │      (7,964 bytes)   │ 64     │ 64     │ 64     │
└──────────┴─────┴─────┴─────┴──────────────────────┴────────┴────────┴────────┘
                             ↑ lower = 36           ↑ upper = 8000
```

- The **page header** (24 bytes) holds, among other things, the page's **LSN** (section 6.1) and a checksum.
- **Line pointers** (`lp`, 4 bytes each) grow **forward** from the header. Each says where its tuple starts (`lp_off`) and how long it is (`lp_len`).
- **Tuples** grow **backward** from the end. `lower` and `upper` mark where the two meet. The page is full when they'd cross.
- A `ctid` such as `(0,2)` means "page 0, line pointer 2". Indexes point at line pointers, not at byte offsets, so a tuple can move **within** its page (page pruning, Lesson 11.6) without touching any index.

### 3.1 The tuple: 24 bytes before any data

Each 64-byte row is:

| Part | Bytes |
|---|---|
| Tuple header: `xmin`, `xmax`, `ctid`, flags, null bitmap… (Lesson 11.1) | 23, padded to **24** (`t_hoff = 24`) |
| `id bigint` | 8 |
| `customer_id bigint` | 8 |
| `status text` `'pending'` | 8 (1-byte length + 7 characters) |
| `total_amount numeric` | 8 |
| `placed_at timestamptz` | 8 |
| **Total** | **64** |

Plus 4 bytes for the line pointer. So a "small" row costs about **68 bytes** on disk, and roughly **120 of them** fit in a page. For tiny rows, the header is a big share: a table of `(id int, qty int)` is 8 bytes of data and 28 bytes of overhead per row.

### 3.2 Alignment padding: column order matters

A `bigint` or `timestamptz` must start at a byte offset divisible by **8**, an `int` at **4**, a `smallint` at **2**. If the previous column ends at the wrong place, PostgreSQL inserts **padding**. You can see each type's alignment in `pg_type.typalign` (`d` = 8, `i` = 4, `s` = 2, `c` = 1).

Two tables with the same six columns, in a different order:

```sql
CREATE TABLE lab.pad_bad (
    is_gift     boolean,
    id          bigint,
    is_paid     boolean,
    customer_id bigint,
    is_shipped  boolean,
    placed_at   timestamptz
);
CREATE TABLE lab.pad_good (
    id          bigint,          -- 8-byte columns first
    customer_id bigint,
    placed_at   timestamptz,
    is_gift     boolean,         -- 1-byte columns last
    is_paid     boolean,
    is_shipped  boolean
);
INSERT INTO lab.pad_bad  SELECT g%2=0, g, g%3=0, g%10000, g%5=0, now() FROM generate_series(1, 1000000) g;
INSERT INTO lab.pad_good SELECT g, g%10000, now(), g%2=0, g%3=0, g%5=0 FROM generate_series(1, 1000000) g;

SELECT (SELECT pg_column_size(t.*) FROM lab.pad_bad  t LIMIT 1) AS bad_row,
       (SELECT pg_column_size(t.*) FROM lab.pad_good t LIMIT 1) AS good_row,
       pg_size_pretty(pg_table_size('lab.pad_bad'))  AS bad_table,
       pg_size_pretty(pg_table_size('lab.pad_good')) AS good_table;
```

```
 bad_row | good_row | bad_table | good_table
---------+----------+-----------+------------
      72 |       51 | 73 MB     | 57 MB
```

In `pad_bad`, every `boolean` is followed by **7 bytes of padding** so the next `bigint` lines up:

```
pad_bad:   [header 24][g·······][id      ][p·······][cust    ][s·······][placed  ]  = 72
pad_good:  [header 24][id      ][cust    ][placed  ][gps]                          = 51 (stored as 56)
```

**22 % smaller**, for free, just by ordering the columns. That's 22 % less to read, cache, back up and replicate.

> 🧭 **Rule for new tables:** put fixed-size columns first, largest alignment first (`bigint`, `timestamptz`, `double precision`, then `int`, `date`, then `smallint`, then `boolean`), and variable-length columns (`text`, `numeric`, `jsonb`) last. It matters most on tables with many millions of rows. You can't reorder the columns of an existing table without rewriting it, so get it right in the first migration.

---

## 4. TOAST: values bigger than a page

A row must fit in one 8 KB page, yet a `text` or `jsonb` value can be up to **1 GB**. **TOAST** (The Oversized-Attribute Storage Technique) makes that work. When a row is bigger than about **2 KB**, PostgreSQL:

1. **Compresses** its largest variable-length values, and if the row now fits, stops there.
2. Otherwise **moves** the values **out of line** into a separate **TOAST table**, cut into chunks of about 2 KB, and keeps an 18-byte pointer in the row.

Every table with a variable-length column gets its own TOAST table automatically:

```sql
DROP TABLE IF EXISTS lab.toast_products;
CREATE TABLE lab.toast_products (
    id          int  PRIMARY KEY,
    name        text NOT NULL,
    description text
) WITH (autovacuum_enabled = off);

SELECT reltoastrelid::regclass AS toast_table
FROM   pg_class WHERE oid = 'lab.toast_products'::regclass;
```

```
       toast_table
-------------------------
 pg_toast.pg_toast_16480
```

Insert four descriptions: short, long but repetitive, long and random, huge and random (`md5()` output doesn't compress well):

```sql
INSERT INTO lab.toast_products VALUES
 (1, 'Short',            repeat('Soft cotton. ', 30)),
 (2, 'Long, repetitive', repeat('Soft cotton. ', 400)),
 (3, 'Long, random',     (SELECT string_agg(md5(g::text), '') FROM generate_series(1, 160) g)),
 (4, 'Huge, random',     (SELECT string_agg(md5(g::text), '') FROM generate_series(1, 6000) g));

SELECT id, name,
       octet_length(description)             AS raw_bytes,
       pg_column_size(description)           AS stored_bytes,
       pg_column_compression(description)    AS compression,
       pg_column_toast_chunk_id(description) AS toast_chunk_id   -- PostgreSQL 17+
FROM   lab.toast_products ORDER BY id;
```

```
 id |       name       | raw_bytes | stored_bytes | compression | toast_chunk_id
----+------------------+-----------+--------------+-------------+----------------
  1 | Short            |       390 |          394 |             |
  2 | Long, repetitive |      5200 |           82 | pglz        |
  3 | Long, random     |      5120 |         5120 |             |          16489
  4 | Huge, random     |    192000 |       192000 |             |          16490
```

- **Row 1** is under 2 KB: stored as-is, in the row.
- **Row 2** compressed from 5,200 to **82 bytes**, so it fits in the row: no TOAST table needed.
- **Rows 3 and 4** didn't compress, so they went **out of line**. Their tuples in the heap page are now tiny:

```sql
SELECT lp, lp_len FROM heap_page_items(get_raw_page('lab.toast_products', 0));
```

```
 lp | lp_len
----+--------
  1 |    430
  2 |    130
  3 |     59
  4 |     59
```

And the TOAST table holds the chunks:

```sql
SELECT chunk_id, count(*) AS chunks, max(octet_length(chunk_data)) AS max_chunk_bytes,
       sum(octet_length(chunk_data)) AS total_bytes
FROM   pg_toast.pg_toast_16480        -- use your own name from above
GROUP  BY chunk_id ORDER BY chunk_id;
```

```
 chunk_id | chunks | max_chunk_bytes | total_bytes
----------+--------+-----------------+-------------
    16489 |      3 |            1996 |        5120
    16490 |     97 |            1996 |      192000
```

### 4.1 Which size function?

```sql
SELECT pg_size_pretty(pg_relation_size('lab.toast_products'))       AS heap_only,
       pg_size_pretty(pg_table_size('lab.toast_products'))          AS with_toast,
       pg_size_pretty(pg_total_relation_size('lab.toast_products')) AS with_toast_and_indexes;
```

```
 heap_only  | with_toast | with_toast_and_indexes
------------+------------+------------------------
 8192 bytes | 248 kB     | 264 kB
```

`pg_relation_size` alone would tell you this table is **8 KB**. Use `pg_table_size` or `pg_total_relation_size` when you size tables.

### 4.2 TOAST is good news for updates and narrow queries

The TOAST value is only rewritten when **it** changes:

```sql
SELECT pg_current_wal_lsn() AS a \gset
UPDATE lab.toast_products SET name = 'Huge, random (v2)' WHERE id = 4;
SELECT pg_current_wal_lsn() AS b \gset
UPDATE lab.toast_products SET description = description || '!' WHERE id = 4;
SELECT pg_current_wal_lsn() AS c \gset

SELECT pg_wal_lsn_diff(:'b', :'a') AS wal_update_name,
       pg_wal_lsn_diff(:'c', :'b') AS wal_update_description;
```

```
 wal_update_name | wal_update_description
-----------------+------------------------
             184 |                 211040
```

(`\gset` stores a query result in a psql variable. `pg_current_wal_lsn()` and `pg_wal_lsn_diff()` are explained in section 6: for now, "WAL bytes written".)

Changing the name wrote **184 bytes**. The new row version just copies the 18-byte TOAST pointer. Changing the description, even by one character, wrote the whole **192 KB** value again (plus overhead).

The same applies to reads: a query that doesn't mention `description` never opens the TOAST table. **`SELECT *` on a product list page** fetches and decompresses every description, even if the page only shows names and prices. Select the columns you need.

> ⚠️ This is also why a big `jsonb` document is expensive to update (Lesson 6.1): `jsonb_set` on one key rewrites the **whole** toasted document. Keep fast-changing fields (like `stock`) in their own columns, not inside a large `jsonb` blob.

### 4.3 `pglz` vs `lz4`

TOAST can compress with **`pglz`** (the default) or **`lz4`** (PostgreSQL 14+, much faster). 50,000 product descriptions of about 3.5 KB each:

```sql
CREATE TABLE lab.desc_pglz (id int, description text COMPRESSION pglz);
CREATE TABLE lab.desc_lz4  (id int, description text COMPRESSION lz4);

\timing on
INSERT INTO lab.desc_lz4  SELECT g, repeat('Hand-made ceramic mug, 350 ml, dishwasher safe. Colour: ' || (g % 12) || '. ', 60) || md5(g::text) FROM generate_series(1, 50000) g;
INSERT INTO lab.desc_pglz SELECT g, repeat('Hand-made ceramic mug, 350 ml, dishwasher safe. Colour: ' || (g % 12) || '. ', 60) || md5(g::text) FROM generate_series(1, 50000) g;
```

| | Insert time | Total size | Avg stored bytes (raw: 3,582) |
|---|---|---|---|
| `lz4` | **212 ms** | **7.7 MB** | 119 |
| `pglz` | 824 ms | 9.3 MB | 151 |

`lz4` was about **4× faster** to write here, and compressed slightly better. To make it the default for new values:

```sql
ALTER SYSTEM SET default_toast_compression = 'lz4';   -- then SELECT pg_reload_conf();
-- or per column (a migration):
ALTER TABLE shop.products ALTER COLUMN description SET COMPRESSION lz4;
```

Existing values keep their old compression until they're rewritten. Only new and updated values use the new method.

### 4.4 Storage strategies

Each column has a **storage strategy** (`\d+ table` shows it):

| Strategy | Compress? | Move out of line? | Default for |
|---|---|---|---|
| `PLAIN` | No | No | Fixed-size types (`int`, `timestamptz`, …) |
| `EXTENDED` | Yes | Yes | `text`, `jsonb`, `bytea`, `numeric`, … |
| `EXTERNAL` | **No** | Yes | — |
| `MAIN` | Yes | Only as a last resort | — |

`EXTERNAL` is useful for big values you read **pieces** of: `substring()` on an uncompressed out-of-line `text` or `bytea` only fetches the chunks it needs. You rarely need to change the default.

```sql
ALTER TABLE lab.toast_products ALTER COLUMN description SET STORAGE EXTERNAL;
```

---

## 5. Shared buffers: `INSERT` changes memory, not the file

PostgreSQL never reads or writes rows directly in the table file. It works on copies of pages in a shared memory area, **`shared_buffers`** (default `128MB`; Lesson 15.1 tunes it). `pg_buffercache` shows what's in there:

```sql
TRUNCATE lab.disk_orders;
INSERT INTO lab.disk_orders (customer_id, status, total_amount, placed_at)
VALUES (42, 'pending', 129.50, '2026-12-17 10:00+00');

SELECT relblocknumber, isdirty
FROM   pg_buffercache
WHERE  relfilenode = pg_relation_filenode('lab.disk_orders')
AND    reldatabase = (SELECT oid FROM pg_database WHERE datname = current_database());
```

```
 relblocknumber | isdirty
----------------+---------
              0 | t
```

The page is **dirty**: changed in memory, not yet written to the table file. It stays that way until one of three processes writes it out:

- the **checkpointer**, which periodically writes all dirty pages (section 7),
- the **background writer**, which writes some dirty pages ahead of time so backends find clean buffers,
- a **backend** that needs a free buffer and has to evict a dirty one itself (the slow path).

```sql
CHECKPOINT;
-- run the pg_buffercache query again
```

```
 relblocknumber | isdirty
----------------+---------
              0 | f
```

Now the page is on disk. So, back to section 1: the order was **committed but only in memory** when the power went off. Why isn't it lost? The WAL.

---

## 6. The Write-Ahead Log

The **one rule** behind PostgreSQL's durability:

> **Before a changed page may be written to the table file, a description of the change must already be safely on disk in the WAL. And `COMMIT` returns only after the transaction's WAL is on disk.**

The **WAL** (Write-Ahead Log) is an append-only stream of **records** like "insert this tuple at page 0, line pointer 3 of file 16384/32801". Appending to one sequential file and calling `fsync` once is far cheaper than writing every changed table and index page in place, at random positions, on every commit.

### 6.1 LSNs

Every byte of WAL has an address, the **LSN** (Log Sequence Number), written as two hex numbers: `0/1BF5F20`.

```sql
SELECT pg_current_wal_lsn();                          -- where the next record will go
SELECT pg_wal_lsn_diff('0/1BF5F20', '0/1BF5CD0');     -- bytes between two LSNs: 592
```

Each page remembers the LSN of the **last WAL record that changed it** (the `lsn` column of `page_header`, which section 3 left out). Before the page is written out, PostgreSQL makes sure WAL is flushed **at least up to that LSN**. That's how the "write-ahead" rule is enforced.

### 6.2 Watch one `INSERT` in the WAL

`pg_walinspect` reads WAL records with SQL. Take a checkpoint, then do two inserts and look at what they wrote:

```sql
CHECKPOINT;
SELECT pg_current_wal_lsn() AS l0 \gset
INSERT INTO lab.disk_orders (customer_id, status, total_amount, placed_at)
VALUES (43, 'pending', 59.00, '2026-12-17 10:05+00');
SELECT pg_current_wal_lsn() AS l1 \gset
INSERT INTO lab.disk_orders (customer_id, status, total_amount, placed_at)
VALUES (44, 'pending', 75.25, '2026-12-17 10:06+00');
SELECT pg_current_wal_lsn() AS l2 \gset

SELECT pg_wal_lsn_diff(:'l1', :'l0') AS first_after_checkpoint,
       pg_wal_lsn_diff(:'l2', :'l1') AS second;

SELECT start_lsn, resource_manager AS rmgr, record_type,
       record_length AS len, fpi_length AS fpi, description
FROM   pg_get_wal_records_info(:'l0', :'l2');
```

```
 first_after_checkpoint | second
------------------------+--------
                    496 |    200

 start_lsn |    rmgr     | record_type | len | fpi |          description
-----------+-------------+-------------+-----+-----+-------------------------------
 0/1BF5CD0 | Sequence    | LOG         |  99 |   0 | rel 1663/16384/16456
 0/1BF5D38 | Heap        | INSERT      | 214 | 160 | off: 2, flags: 0x00
 0/1BF5E10 | Btree       | INSERT_LEAF | 133 |  80 | off: 2
 0/1BF5E98 | Transaction | COMMIT      |  34 |   0 | 2026-12-17 14:30:11.911655+00
 0/1BF5EC0 | Heap        | INSERT      |  95 |   0 | off: 3, flags: 0x00
 0/1BF5F20 | Btree       | INSERT_LEAF |  64 |   0 | off: 3
 0/1BF5F60 | Transaction | COMMIT      |  34 |   0 | 2026-12-17 14:30:11.934562+00
```

One `INSERT` = one **heap** record (the row), one **B-tree** record per index (here just the primary key), and one **commit** record. Now run `SELECT lsn FROM page_header(get_raw_page('lab.disk_orders', 0));`: it says `0/1BF5F20`, exactly where the second heap insert **ends** (and the B-tree record begins).

Three things to notice:

- **`Sequence LOG`** appears only on the first insert. The identity sequence logs **32 values ahead**, so the next 31 `nextval()` calls write no WAL. (After a crash, those 32 values are skipped, which is one more reason IDs have gaps.)
- The **first** insert after the checkpoint has `fpi` bytes: a **full-page image**. Section 7 explains why. The second insert, on the same pages, doesn't.
- `COMMIT` is a separate 34-byte record. **Writing and flushing up to it** is what makes the transaction durable.

> 💡 Command-line alternative: `pg_waldump` reads WAL segment files directly, even when the server is down. And on a real workload, `pg_stat_statements.wal_bytes` (Lesson 10.5) tells you **which queries** write the most WAL.

### 6.3 WAL files

WAL is stored in **16 MB segment files** in `pg_wal/`:

```sql
SELECT pg_walfile_name(pg_current_wal_lsn());   -- 000000010000000000000001
SELECT count(*), pg_size_pretty(sum(size)) FROM pg_ls_waldir();
```

The name is `timeline` + `log` + `segment` in hex. Old segments are deleted or **recycled** (renamed for reuse) after a checkpoint, unless something still needs them (section 10).

### 6.4 The life of a checkout `INSERT`

Putting sections 5 and 6 together, here's what happens on `INSERT … ; COMMIT;`:

1. The backend finds a page with room (via the FSM) and loads it into `shared_buffers` if it isn't there already.
2. It changes the page **in memory**, writes WAL records describing the change into the **WAL buffers** (`wal_buffers`, also shared memory), stamps the page with the record's LSN, and marks it **dirty**.
3. On `COMMIT`, it writes a commit record, then **writes and `fsync`s the WAL up to that record**. Only then does the client get `COMMIT`.
4. Seconds or minutes later, the checkpointer or background writer writes the dirty page into the table file.

**A crash between 3 and 4 loses nothing**: the change is in the WAL, and recovery replays it (section 8). That answers the first question from section 1.

---

## 7. Checkpoints and full-page writes

### 7.1 Checkpoints

If dirty pages were never written, recovery would have to replay the WAL from the beginning of time. A **checkpoint**:

1. Writes **every** dirty page in `shared_buffers` to the data files and `fsync`s them.
2. Records a **redo point**: crash recovery only needs to replay WAL from here.
3. Lets PostgreSQL remove or recycle WAL segments older than the redo point.

A checkpoint starts when **either** limit is reached:

| Setting | Default | Meaning |
|---|---|---|
| `checkpoint_timeout` | `5min` | Time since the last checkpoint |
| `max_wal_size` | `1GB` | WAL written since the last checkpoint (a soft limit) |
| `checkpoint_completion_target` | `0.9` | Spread the writes over 90 % of the interval, so they don't hit the disk all at once |

Checkpoints are logged by default (`log_checkpoints = on` since PostgreSQL 15):

```
LOG:  checkpoint complete: wrote 953 buffers (5.8%), wrote 3 SLRU buffers; 0 WAL file(s) added,
      0 removed, 0 recycled; write=0.037 s, sync=1.801 s, total=1.875 s; ...;
      distance=4451 kB, estimate=4451 kB; lsn=0/1BCCD28, redo lsn=0/1BCCCD0
```

And counted in `pg_stat_checkpointer` (PostgreSQL 17+; older versions use `pg_stat_bgwriter`):

```sql
SELECT num_timed, num_requested, write_time, sync_time, buffers_written
FROM   pg_stat_checkpointer;
```

`num_timed` are checkpoints started by `checkpoint_timeout`. `num_requested` are started by `max_wal_size` (or by hand). If `num_requested` is the larger number on a production server, **`max_wal_size` is too small**: WAL fills up faster than the timeout, and checkpoints come too often. The server log says so too: `LOG: checkpoints are occurring too frequently (12 seconds apart)`.

### 7.2 Full-page writes: the price of each checkpoint

The disk writes in **4 KB** sectors (or smaller), PostgreSQL in **8 KB** pages. If the power fails **halfway through** writing a page, the file holds half an old page and half a new one: a **torn page**. A small WAL record like "insert at offset 3" can't fix a page whose other half is garbage.

So the **first time** a page is changed after a checkpoint, PostgreSQL writes the **entire page** into the WAL: a **full-page image (FPI)**. On recovery it restores the whole page from that image, then replays later records on top. Later changes to the same page, until the next checkpoint, are small records again. (That's the `fpi` you saw in section 6.2: 160 bytes rather than 8 KB because the page was almost empty, and the empty middle isn't stored.)

See the cost. A 200,000-row orders table (1,852 pages); mark every hundredth order as shipped (2,000 rows, spread over almost every page), right after a checkpoint, then do it again:

```sql
DROP TABLE IF EXISTS lab.wal_orders;
CREATE TABLE lab.wal_orders (
    id           bigint        GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    customer_id  bigint        NOT NULL,
    status       text          NOT NULL,
    total_amount numeric(12,2) NOT NULL,
    placed_at    timestamptz   NOT NULL
) WITH (autovacuum_enabled = off, fillfactor = 90);

INSERT INTO lab.wal_orders (customer_id, status, total_amount, placed_at)
SELECT 1 + (g % 10000), 'paid', round((15 + (g % 250) * 0.85)::numeric, 2),
       timestamptz '2025-01-01 00:00+00' + g * interval '2 minutes'
FROM   generate_series(1, 200000) g;
VACUUM ANALYZE lab.wal_orders;

CHECKPOINT;
EXPLAIN (ANALYZE, WAL, COSTS OFF, TIMING OFF)
UPDATE lab.wal_orders SET status = 'shipped' WHERE id % 100 = 0;

EXPLAIN (ANALYZE, WAL, COSTS OFF, TIMING OFF)
UPDATE lab.wal_orders SET status = 'delivered' WHERE id % 100 = 0;
```

```
 Update on wal_orders (actual rows=0.00 loops=1)
   Buffers: shared hit=7704 dirtied=1853
   WAL: records=2000 fpi=1853 bytes=13926093 buffers full=1194
   ->  Seq Scan on wal_orders (actual rows=2000.00 loops=1)
 ...

 Update on wal_orders (actual rows=0.00 loops=1)
   Buffers: shared hit=5852
   WAL: records=3851 bytes=283150
   ->  Seq Scan on wal_orders (actual rows=2000.00 loops=1)
         WAL: records=1851 bytes=107950
 ...
```

| Run | Full-page images | WAL written |
|---|---|---|
| Right after `CHECKPOINT` | 1,853 | **13.9 MB** |
| Same update again | 0 | **283 KB** |

The same 2,000-row update wrote **49× more WAL** right after the checkpoint: 1,853 pages × ~7.5 KB each. (The 1,851 extra records in the second run are **page pruning**, Lesson 11.6, done by the scan as it removed the first update's old versions.)

This is why:

- **WAL volume spikes** just after each checkpoint, then calms down.
- **More frequent checkpoints = more WAL**, more replication traffic, bigger backups. Busy servers often raise `checkpoint_timeout` to `15min`–`30min` and `max_wal_size` to several GB. The trade-off is **longer crash recovery**, since there's more WAL to replay.
- `buffers full=1194` (PostgreSQL 18 shows this) counts how often the WAL buffers filled up and had to be written out mid-statement. It's normal for a bulk update. If it's high in `pg_stat_wal` during normal traffic, raise `wal_buffers`.

> 🚫 **Never set `full_page_writes = off`** unless your storage guarantees atomic 8 KB writes (a few filesystems such as ZFS do). It trades a WAL saving for silent corruption after a power failure.

### 7.3 `wal_compression`

Full-page images compress very well. `wal_compression` (default `off`) compresses them in the WAL. The same experiment, on a fresh copy of the table each time:

```sql
SET wal_compression = lz4;   -- superuser; use ALTER SYSTEM for the whole server
```

| `wal_compression` | WAL after checkpoint |
|---|---|
| `off` | 13.9 MB |
| `lz4` | **5.95 MB** |
| `zstd` | **3.18 MB** |

It costs some CPU on write, and saves disk, replication bandwidth and archive storage. On most servers with a lot of WAL, `lz4` is an easy win:

```sql
ALTER SYSTEM SET wal_compression = 'lz4';
SELECT pg_reload_conf();
```

---

## 8. Crash recovery

When PostgreSQL starts after a crash, it finds that it wasn't shut down cleanly, reads the last checkpoint's **redo point**, and **replays every WAL record** from there to the end of the WAL. Here's a real one (in a dev container, by killing the checkpointer process with `kill -9`, which forces the same restart as a crash; trimmed):

```
LOG:  checkpointer process (PID 71) was terminated by signal 9: Killed
LOG:  terminating any other active server processes
LOG:  all server processes terminated; reinitializing
LOG:  database system was interrupted; last known up at 2026-12-17 14:33:55 UTC
LOG:  database system was not properly shut down; automatic recovery in progress
LOG:  redo starts at 0/1BCCCD0
LOG:  redo done at 0/1BFFFB0 system usage: CPU: user: 0.00 s, system: 0.00 s, elapsed: 0.00 s
LOG:  checkpoint starting: end-of-recovery immediate wait
LOG:  database system is ready to accept connections
```

Replay is **idempotent**: if a page on disk already has an LSN at or past a record, that record is skipped. Every committed transaction whose commit record reached the WAL on disk is there afterwards. Transactions that never committed are simply never marked committed in `pg_xact`, so their tuples are invisible (Lesson 11.1).

Recovery time is about how much WAL there is since the last checkpoint, which is why `checkpoint_timeout` and `max_wal_size` are the knobs for it.

---

## 9. Durability knobs: what you can trade, and what you can't

### 9.1 What a commit costs

Commit speed is limited by how fast the disk can `fsync`. PostgreSQL ships a tool to measure it:

```bash
docker exec pg pg_test_fsync -s 2 -f /var/lib/postgresql/18/docker/fsynctest
```

```
Compare file sync methods using one 8kB write:
        open_datasync                       154.067 ops/sec    6491 usecs/op
        fdatasync                           157.835 ops/sec    6336 usecs/op
        ...
```

On this laptop's disk an `fsync` takes **6.3 ms**, so one session can commit at most ~**157** times a second. (Server NVMe drives with power-loss protection do it in well under a millisecond; cloud disks are often in between.)

Benchmark it with `pgbench`: 5,000 single-row `INSERT`s, each in its own transaction, from one client:

```sql
CREATE TABLE lab.commit_logged (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, payload text);
CREATE UNLOGGED TABLE lab.commit_unlogged (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, payload text);
```

```bash
docker exec pg bash -c "echo \"INSERT INTO lab.commit_logged (payload) VALUES ('order event');\" > /tmp/logged.sql"
docker exec pg bash -c "echo \"INSERT INTO lab.commit_unlogged (payload) VALUES ('order event');\" > /tmp/unlogged.sql"

docker exec -e PGOPTIONS='-c synchronous_commit=on'  pg pgbench -U postgres -d shopnest_dev -n -c 1 -t 5000 -f /tmp/logged.sql
docker exec -e PGOPTIONS='-c synchronous_commit=off' pg pgbench -U postgres -d shopnest_dev -n -c 1 -t 5000 -f /tmp/logged.sql
docker exec -e PGOPTIONS='-c synchronous_commit=on'  pg pgbench -U postgres -d shopnest_dev -n -c 1 -t 5000 -f /tmp/unlogged.sql
```

| Setup | Latency | Transactions/sec |
|---|---|---|
| Normal table, `synchronous_commit = on` (default) | 6.431 ms | **155** |
| Same, **8 clients** (`-c 8 -j 4 -t 2000`) | 12.605 ms | **635** |
| Normal table, `synchronous_commit = off` | 0.026 ms | **38,633** |
| **Unlogged** table | 0.024 ms | **42,022** |

- With one client, every transaction waits for its own `fsync`: 155/s, matching `pg_test_fsync`.
- With 8 clients, throughput is **4×** higher. **Group commit**: one `fsync` flushes the WAL of every transaction that's waiting at that moment.
- Turning off the wait for `fsync` is **250×** faster. That's the blog post's claim. What does it cost?

### 9.2 `synchronous_commit = off`: fast, and can lose recent commits

With `synchronous_commit = off`, `COMMIT` returns as soon as the commit record is in the WAL **buffers** (memory). The **WAL writer** flushes them every `wal_writer_delay` (200 ms), so a crash can lose up to about **3 × 200 ms** of commits that the client was told had succeeded.

The test: 3,000 single-row inserts with `synchronous_commit = off`, then an immediate crash. To try it yourself, in a **throwaway dev container only**:

```sql
CREATE TABLE lab.crash_events (id bigint PRIMARY KEY, note text);
```

```bash
docker exec pg bash -c 'for i in $(seq 1 3000); do echo "INSERT INTO lab.crash_events VALUES ($i, '"'"'async commit'"'"');"; done > /tmp/c.sql; echo "SELECT max(id) FROM lab.crash_events;" >> /tmp/c.sql'
docker exec -e PGOPTIONS='-c synchronous_commit=off' pg psql -U postgres -d shopnest_dev -qAt -f /tmp/c.sql \
  && docker exec pg bash -c 'kill -9 $(pgrep -f checkpointer)'      # simulated crash
```

The client saw all 3,000 commits succeed (`SELECT max(id)` printed `3000`). After recovery:

```sql
SELECT max(id), count(*) FROM lab.crash_events;
```

```
 max | count
-----+-------
 999 |   999
```

**2,001 acknowledged commits are gone.** The same test with `synchronous_commit = on`:

```
 max  | count
------+-------
 3000 |  3000
```

What `off` does **not** do is corrupt anything: the database is consistent, just missing the last fraction of a second. That makes it a legitimate choice **per transaction**, for data you could afford to lose:

```sql
BEGIN;
SET LOCAL synchronous_commit = off;   -- only for this transaction
INSERT INTO analytics.page_views (...) VALUES (...);
COMMIT;
```

Click events: fine. **Orders and payments: never.** The customer's card was charged.

(Other values, `local`, `remote_write` and `remote_apply`, control waiting for **replicas**; Lesson 14.3.)

### 9.3 Unlogged tables

`CREATE UNLOGGED TABLE` writes **no WAL** at all for the table's data. It's fast (42,022 tps above), but:

- After a **crash**, it's **emptied** (from its `_init` fork). The test: a 5,000-row unlogged `lab.cart_cache` had **0 rows** after the crash. (A clean shutdown and restart keeps the data.)
- It's **not replicated** to standbys, and not in physical backups or point-in-time recovery.

Good for: data you can rebuild. Staging tables for a bulk import, caches, temporary session data. `ALTER TABLE … SET LOGGED` converts it later, but rewrites the whole table and writes all of it to the WAL.

### 9.4 Never turn these off

| Setting | What happens if it's off and the server crashes |
|---|---|
| `fsync = off` | PostgreSQL never forces anything to disk. After a power failure the data files can be **corrupt**, with no way to repair them. Only acceptable for a throwaway instance you'd re-create from scratch |
| `full_page_writes = off` | Torn pages can't be repaired: silent corruption (section 7.2) |

Compare that with `synchronous_commit = off`: loses the last few hundred milliseconds, **never** corrupts. If you want speed, it's the one to use, and only for data you could lose.

> 💡 PostgreSQL 18's `initdb` enables **data checksums** by default (`SHOW data_checksums;`). Every page gets a checksum when written, and a read that finds a mismatch raises an error, so corruption from bad disks is caught instead of silently returned.

---

## 10. What fills `pg_wal`

Normally `pg_wal` stays around `max_wal_size`: after each checkpoint, old segments are recycled. It grows past that when **something still needs old WAL**:

| Cause | How to see it |
|---|---|
| A **replication slot** whose consumer is gone or behind (Lesson 11.6, section 7) | `pg_replication_slots`: `active = f`, large retained WAL |
| A failing **`archive_command`** (Lesson 14.2): WAL isn't deleted until it's archived | `pg_stat_archiver.failed_count`, `last_failed_time` |
| **`wal_keep_size`** set high | `SHOW wal_keep_size;` |
| Checkpoints can't finish (very slow disk) | `pg_stat_checkpointer`, the server log |

The slot case, with `max_wal_size = 96MB` so the effect is easy to see. Write ~270 MB of WAL (a 3-million-row table), first with no slot, then with an abandoned one:

```sql
-- 1. no slot
CREATE TABLE lab.wal_churn AS SELECT g AS id, md5(g::text) AS v FROM generate_series(1, 3000000) g;
CHECKPOINT;
SELECT pg_size_pretty(sum(size)) AS pg_wal_size, count(*) AS files FROM pg_ls_waldir();

-- 2. a replica that was set up once and then forgotten
DROP TABLE lab.wal_churn;
SELECT pg_create_physical_replication_slot('old_replica', true);
CREATE TABLE lab.wal_churn AS SELECT g AS id, md5(g::text) AS v FROM generate_series(1, 3000000) g;
CHECKPOINT;
SELECT pg_size_pretty(sum(size)) AS pg_wal_size, count(*) AS files FROM pg_ls_waldir();

SELECT slot_name, active, wal_status,
       pg_size_pretty(pg_wal_lsn_diff(pg_current_wal_lsn(), restart_lsn)) AS retained_wal
FROM   pg_replication_slots;
```

| Run | `pg_wal` size | Files |
|---|---|---|
| No slot | 96 MB | 6 |
| Abandoned slot | **288 MB** | 18 |
| After `pg_drop_replication_slot('old_replica')` + checkpoint | 96 MB | 6 |

```
  slot_name  | active | wal_status | retained_wal
-------------+--------+------------+--------------
 old_replica | f      | extended   | 276 MB
```

`wal_status = extended` means the slot is holding WAL beyond `max_wal_size`. A slot keeps **every** WAL segment its consumer hasn't confirmed, forever. At production write rates, that's the 180 GB from section 1, and when the disk is full, PostgreSQL stops.

Protect yourself:

```sql
-- cap how much WAL any slot may hold back (default -1 = unlimited)
ALTER SYSTEM SET max_slot_wal_keep_size = '50GB';
SELECT pg_reload_conf();
```

Past the cap, the slot's `wal_status` becomes `lost` and its replica must be re-synced, which is much better than the primary going down. Then **alert** on retained WAL per slot and on `pg_wal` size, and drop slots you don't use.

---

## 11. Back to ShopNest

1. **Is the confirmed order there after the power cut?** Yes. `COMMIT` returned only after the commit record was `fsync`ed to `pg_wal`. Recovery replayed the heap and index records into the pages. The table file being stale didn't matter.
2. **`fsync = off` for click events?** No: it risks corrupting the **whole** database, orders included. Use `SET LOCAL synchronous_commit = off` in the event-logging transactions (loses at most ~600 ms of events on a crash, never corrupts), and batch events into multi-row `INSERT`s so there are fewer commits.
3. **`pg_wal` at 180 GB?** Find the cause with the section 10 table. Most likely an inactive replication slot or a failing archive command. Fix it, set `max_slot_wal_keep_size`, and add alerts.

And for everyday tuning: `wal_compression = lz4`, a `max_wal_size` big enough that checkpoints are mostly **timed**, `lz4` for TOAST, and sensible column order in new tables.

---

## 12. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| `fsync = off` for speed | Corrupt database after a power cut | Never. Use `synchronous_commit = off` for losable data |
| `synchronous_commit = off` server-wide | Confirmed orders missing after a crash | Turn it off **per transaction**, only for losable data |
| Sizing tables with `pg_relation_size` | "The table is 8 KB" while it's 200 MB of TOAST | `pg_table_size` / `pg_total_relation_size` |
| `SELECT *` on tables with big `text`/`jsonb` | Slow list pages, lots of I/O | Select only the columns you show |
| Big `jsonb` document with a fast-changing key | Huge WAL and bloat on every update | Move hot fields into their own columns |
| `boolean, bigint, boolean, bigint …` column order | Tables 20 %+ bigger than needed | Wide fixed-size columns first, variable-length last |
| `max_wal_size` too small | Many `num_requested` checkpoints, "checkpoints are occurring too frequently", WAL spikes | Raise `max_wal_size` (and often `checkpoint_timeout`) |
| Unlogged tables for real data | Table empty after a crash; missing on replicas | Only for data you can rebuild |
| Forgotten replication slot | `pg_wal` fills the disk, the server stops | Drop it; set `max_slot_wal_keep_size`; alert |
| Deleting files in `pg_wal` by hand to free space | Database can't start, data loss | Never. Fix what's holding the WAL |

---

## 13. Exercises

**Q1.** ShopNest's `product_reviews` table was created as:

```sql
CREATE TABLE lab.q1_reviews (
    is_verified   boolean,
    id            bigint,
    rating        smallint,
    created_at    timestamptz,
    helpful_votes int,
    product_id    bigint
);
```

Predict `pg_column_size` of one row (with no NULLs), using the alignment rules from section 3.2. Then write a better column order, predict its size, and check both.

**Q2.** Create a 1,000-row `lab.q2_products (id int PRIMARY KEY, name text, price numeric(10,2))` table, `VACUUM` it, and take a `CHECKPOINT`. Use `pg_walinspect` to list the WAL records of `UPDATE lab.q2_products SET price = 99.00 WHERE id = 500;` and then of the same update with `98.00`. Explain every record in both lists.

**Q3.** `shop.products` has a `description text` averaging 6 KB and a `stock int` that changes on every order. The nightly job runs `SELECT * FROM shop.products` to export prices. Which of these cause unnecessary I/O or WAL, and what would you change?

**Q4.** On production, `pg_stat_checkpointer` shows `num_timed = 40` and `num_requested = 1,900` since the last reset a week ago, and `pg_stat_wal.wal_fpi` is a large share of `wal_records`. What's going on, and what would you change? What is the trade-off?

**Q5.** For each ShopNest write, choose: default durability, `SET LOCAL synchronous_commit = off`, or an unlogged table. (a) checkout (`orders`, `order_items`, `payments`), (b) `page_views` events, (c) a nightly CSV import into a staging table that's then merged into `products`, (d) `email_jobs` (Lesson 11.3).

**Q6.** 3 AM alert: the disk holding `pg_wal` is 95 % full and growing. Write your checklist, in order.

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** Original order, starting after the 24-byte header:

| Column | Starts at | Padding before | Ends at |
|---|---|---|---|
| `is_verified boolean` | 24 | 0 | 25 |
| `id bigint` (align 8) | 32 | 7 | 40 |
| `rating smallint` (align 2) | 40 | 0 | 42 |
| `created_at timestamptz` (align 8) | 48 | 6 | 56 |
| `helpful_votes int` (align 4) | 56 | 0 | 60 |
| `product_id bigint` (align 8) | 64 | 4 | **72** |

Better: `id, product_id, created_at, helpful_votes, rating, is_verified`: 24 + 8 + 8 + 8 + 4 + 2 + 1 = **55** (stored as 56, because each tuple is aligned to 8).

```sql
CREATE TABLE lab.q1_reviews_fixed (
    id bigint, product_id bigint, created_at timestamptz,
    helpful_votes int, rating smallint, is_verified boolean
);
INSERT INTO lab.q1_reviews       VALUES (true, 1, 5, now(), 3, 77);
INSERT INTO lab.q1_reviews_fixed VALUES (1, 77, now(), 3, 5, true);

SELECT (SELECT pg_column_size(r.*) FROM lab.q1_reviews r)       AS original,
       (SELECT pg_column_size(r.*) FROM lab.q1_reviews_fixed r) AS reordered;
```

```
 original | reordered
----------+-----------
       72 |        55
```

**A2.**

```sql
CREATE TABLE lab.q2_products (id int PRIMARY KEY, name text, price numeric(10,2));
INSERT INTO lab.q2_products SELECT g, 'Product ' || g, 10 + g % 90 FROM generate_series(1, 1000) g;
VACUUM lab.q2_products;
CHECKPOINT;
SELECT pg_current_wal_lsn() AS a \gset
UPDATE lab.q2_products SET price = 99.00 WHERE id = 500;
SELECT pg_current_wal_lsn() AS b \gset
UPDATE lab.q2_products SET price = 98.00 WHERE id = 500;
SELECT pg_current_wal_lsn() AS c \gset

SELECT resource_manager AS rmgr, record_type, record_length AS len, fpi_length AS fpi
FROM   pg_get_wal_records_info(:'a', :'b');
SELECT resource_manager AS rmgr, record_type, record_length AS len, fpi_length AS fpi
FROM   pg_get_wal_records_info(:'b', :'c');
```

```
    rmgr     | record_type |  len  |  fpi
-------------+-------------+-------+-------
 Heap        | LOCK        |  8247 |  8188
 Heap        | UPDATE      | 11370 | 11284
 Btree       | INSERT_LEAF |  7453 |  7400
 Transaction | COMMIT      |    34 |     0

    rmgr     |   record_type   | len | fpi
-------------+-----------------+-----+-----
 Heap2       | PRUNE_ON_ACCESS |  56 |   0
 Heap        | HOT_UPDATE      |  70 |   0
 Transaction | COMMIT          |  34 |   0
```

First update:
- The table was filled by `INSERT`s with the default `fillfactor = 100`, so the old row's page had **no room**. The new version went to a **different page** (a normal, non-HOT update, Lesson 11.6).
- `Heap LOCK`: the old tuple is locked while PostgreSQL goes to find space on another page.
- `Heap UPDATE`: the old tuple gets its `xmax`, the new one is written on the other page. It carries **full-page images** of both heap pages (~11 KB), because neither had been changed since the checkpoint.
- `Btree INSERT_LEAF`: because the new version is on a different page, the primary key index needs a **new entry**, with an FPI of the index leaf page.
- `Transaction COMMIT`.

Second update:
- `Heap2 PRUNE_ON_ACCESS`: reading the page, PostgreSQL pruned the dead version left by the first update (page pruning, Lesson 11.6).
- `Heap HOT_UPDATE`: the new page had room, and `price` isn't indexed, so this update is **HOT**: no index record at all. No FPIs, because those pages were already logged since the checkpoint.
- `Transaction COMMIT`.

About 27 KB of WAL vs 160 bytes for the same one-row update: checkpoints, fillfactor and HOT all show up in the WAL.

**A3.**
- **`SELECT *`** in the export reads and decompresses every 6 KB description from the TOAST table, though the export only needs prices. Select `id, sku, price`, and the TOAST table is never opened.
- **`stock` updates** are cheap for TOAST: the description isn't rewritten when it doesn't change (section 4.2, 184 bytes vs 211 KB). Every update still writes a new **heap** version of the row, so give `products` a `fillfactor` around 90 and keep `stock` unindexed, so the updates stay HOT (Lesson 11.6).
- If `description` were stored inside a big `jsonb` together with `stock`, every stock change would rewrite the whole document. Keep `stock` in its own column.
- Optionally: `ALTER TABLE shop.products ALTER COLUMN description SET COMPRESSION lz4;` for faster writes of new descriptions.

**A4.** Almost all checkpoints (1,900 of 1,940) are **requested**: WAL reaches `max_wal_size` long before `checkpoint_timeout`. Frequent checkpoints mean every page's first change after each one writes a full-page image, which is why `wal_fpi` is so high. Fix:

```sql
ALTER SYSTEM SET max_wal_size = '16GB';          -- size it from your WAL rate
ALTER SYSTEM SET checkpoint_timeout = '15min';
ALTER SYSTEM SET wal_compression = 'lz4';
SELECT pg_reload_conf();
```

Aim for mostly `num_timed`. Trade-offs: `pg_wal` takes more disk (up to roughly `max_wal_size`), and **crash recovery takes longer**, since it may replay up to 15 minutes of WAL.

**A5.**
- (a) **Default durability**, always. The customer was charged; losing a confirmed order is not acceptable.
- (b) **`SET LOCAL synchronous_commit = off`** (and batch them). Losing a fraction of a second of page views after a crash is acceptable. The table is still crash-safe and replicated.
- (c) **Unlogged staging table.** If the server crashes mid-import, the table is emptied and you rerun the import from the CSV. The final `INSERT … SELECT` / `MERGE` into `products` is a normal, logged transaction.
- (d) **Default durability.** A lost job means a customer never gets their order confirmation email, and a job could be sent twice if its "sent" update is lost. It must survive a crash, and it must be on the replicas used for failover.

**A6.**
1. **Don't delete anything in `pg_wal`.**
2. `pg_replication_slots`: any slot with `active = f`, or a large `pg_wal_lsn_diff(pg_current_wal_lsn(), restart_lsn)`? If the replica is gone for good, `pg_drop_replication_slot(...)`. If it's needed, find out why it stopped consuming.
3. `pg_stat_archiver`: rising `failed_count` / recent `last_failed_time`? Check the archive destination (full bucket, expired credentials) and fix `archive_command`.
4. `SHOW wal_keep_size;` and `SHOW max_wal_size;`: set much bigger than this disk can hold?
5. After fixing the cause, run `CHECKPOINT;` and confirm with `pg_ls_waldir()` that `pg_wal` shrinks.
6. Prevent a repeat: `max_slot_wal_keep_size`, alerts on `pg_wal` size, retained WAL per slot and archiver failures, and give `pg_wal` enough headroom.

</details>

---

## Summary

- A table is a set of files: `base/<db oid>/<relfilenode>`, split into **1 GB segments**, plus `_fsm` and `_vm` forks. Rewrites create a new `relfilenode`.
- Files are made of **8 KB pages**: header, line pointers growing forward, tuples growing backward. Each tuple has a **24-byte header**. **Column order** changes row size through alignment padding: 72 vs 51 bytes, 73 MB vs 57 MB for the same million rows.
- **TOAST** compresses values over ~2 KB and moves them **out of line** in ~2 KB chunks. Unchanged TOAST values aren't rewritten on update (184 bytes of WAL vs 211 KB), and aren't read unless selected. Use `pg_table_size`, and consider **`lz4`** (4× faster than `pglz` here).
- Changes happen to pages in **`shared_buffers`**. Dirty pages are written later by the checkpointer, background writer, or backends.
- **WAL first:** every change is logged before its page may be written, and `COMMIT` waits for the WAL to be `fsync`ed. That's why a committed order survives a power cut. Read records with **`pg_walinspect`**, measure with `EXPLAIN (ANALYZE, WAL)` and `pg_stat_statements.wal_bytes`.
- **Checkpoints** bound recovery time, and the first change to each page afterwards logs a **full-page image**: 13.9 MB vs 283 KB of WAL for the same update. Size `max_wal_size` so checkpoints are mostly timed, and enable **`wal_compression`** (13.9 → 5.95 MB with `lz4`).
- **`synchronous_commit = off`** made commits 250× faster on a slow disk and lost **2,001 acknowledged commits** in a crash, but never corrupts: use it per transaction for losable data. **Unlogged** tables are emptied after a crash. **Never** turn off `fsync` or `full_page_writes`.
- `pg_wal` grows past `max_wal_size` when **slots**, **archiving** or `wal_keep_size` hold WAL back. Cap it with `max_slot_wal_keep_size`, and alert on it.

**Next:** [Lesson 12.1: Partitioning](../12_schema_design_at_scale/1_partitioning.md). Split the `orders` table by month with range, list and hash partitioning, so old data can be dropped instantly instead of deleted and vacuumed.
