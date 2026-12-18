# Lesson 16.2: Extensions

> **Level:** Production · **Time:** about 80 minutes · **Needs:** Lessons 1.4 (`search_path`), 6.4 (`btree_gist`), 6.5 (full-text search, `search_vec`), 7.3 (materialized views), 8.1 (functions), 9.3 (GIN, GiST), 13.1 (`SECURITY DEFINER` rules), 13.2 (RLS and leakproof operators), 15.3 (the server log), 15.4 (extension versions in upgrades), 16.1 (the API)

## What you'll learn

1. What an **extension** is, which ones a database owner may install (**trusted**) and which need a superuser, and where to put them (an **`extensions` schema**)
2. **`pg_trgm`**: why `"cermaic mug"` finds nothing with full-text search, what trigram similarity sees, a GIN trigram index (666 ms → 108 ms), and `ILIKE '%ware%'` with an index
3. Why the storefront's search **lost every index under RLS**, and a `SECURITY DEFINER` search with **typo correction** that answers in 3–8 ms
4. **`unaccent`**: `pena` finds `José Peña`, and the `IMMUTABLE` wrapper an index needs
5. **`pgcrypto`** and **`uuid-ossp`** in PostgreSQL 18: what core now does without them, what they're still for, and an **encryption key** that ended up in the server log
6. **PostGIS**: "pickup points near me" with `geography`, `ST_DWithin` and `<->` (76 ms → 2.3 ms), and the latitude/longitude swap that put a customer **7,358 km** away

> 🔄 This lesson adds **`ops/extensions.sql`** (section 2.3), **`migrations/026_search_extensions.sql`** (section 4.5) and **`migrations/027_pickup_points.sql`** (section 7.4), and a search endpoint in the API (section 4.6).
>
> 🧪 The lab runs in **Podman** with the `postgis/postgis:18-3.6` image (PostgreSQL 18.6, PostGIS 3.6.4); every `podman` command works with `docker` too. The catalog is 200,000 lab products.

---

## 1. The ShopNest problem

Two requests from the product team:

1. **The search bar.** Lesson 6.5 built full-text search, and it ranks well. But 6% of searches return nothing, and the search log shows why: `cermaic mug`, `ketle`, `bambo tray`, `ozturk` (a seller's name, spelled without the `Ö`). Lesson 6.5 listed exactly these cases as "what FTS does not do", and pointed here.
2. **"Pickup points near me."** Sellers now have pickup points across Bangladesh. The app should show the nearest ones within a few kilometers of the customer's location.

Neither needs a new system. Both are **extensions**: packages of types, functions, operators and index methods that plug into PostgreSQL.

---

## 2. Extensions

### 2.1 Lab setup

The official PostGIS image is `postgres:18` with PostGIS added:

```bash
podman network create --subnet 10.16.2.0/24 lab162net
podman run -d --name lab162db --network lab162net --ip 10.16.2.5 \
       -e POSTGRES_PASSWORD=postgres docker.io/postgis/postgis:18-3.6
```

It initializes, installs PostGIS into its own `postgres` database and a `template_postgis`, and **restarts once**: connecting too early gets `the database system is shutting down`. Wait for `PostgreSQL init process complete` in `podman logs lab162db`.

```sql
SELECT count(*) FROM pg_available_extensions;
SELECT name, default_version FROM pg_available_extensions
WHERE  name IN ('pg_trgm','pgcrypto','uuid-ossp','unaccent','citext','postgis','fuzzystrmatch','btree_gist') ORDER BY 1;
```

```
 count
-------
    60

     name      | default_version
---------------+-----------------
 btree_gist    | 1.8
 citext        | 1.8
 fuzzystrmatch | 1.2
 pg_trgm       | 1.6
 pgcrypto      | 1.4
 postgis       | 3.6.4
 unaccent      | 1.1
 uuid-ossp     | 1.1
```

**Available** means the files are on the server. An extension does nothing until `CREATE EXTENSION` installs it into **one database**. PostgreSQL ships about 50 ("contrib": `pg_trgm`, `pgcrypto`, `pg_stat_statements` …); others, like PostGIS and `pgvector` (Lesson 16.3), are separate packages that must be on the server first. Managed services (RDS, Cloud SQL, Azure) allow only a list of their own.

ShopNest's database, owned by `shopnest_app` as in Lesson 1.4:

```sql
CREATE ROLE shopnest_app LOGIN PASSWORD 'app_pw';
CREATE ROLE shopnest_web LOGIN PASSWORD 'web_pw';
CREATE DATABASE shopnest_dev OWNER shopnest_app;
```

### 2.2 Trusted or not

```sql
SELECT name, version, trusted, superuser FROM pg_available_extension_versions
WHERE  name IN ('pg_trgm','pgcrypto','uuid-ossp','unaccent','citext','postgis','fuzzystrmatch','btree_gist')
AND    version = (SELECT default_version FROM pg_available_extensions a WHERE a.name = pg_available_extension_versions.name)
ORDER  BY trusted DESC, name;
```

```
     name      | version | trusted | superuser
---------------+---------+---------+-----------
 btree_gist    | 1.8     | t       | t
 citext        | 1.8     | t       | t
 fuzzystrmatch | 1.2     | t       | t
 pg_trgm       | 1.6     | t       | t
 pgcrypto      | 1.4     | t       | t
 unaccent      | 1.1     | t       | t
 uuid-ossp     | 1.1     | t       | t
 postgis       | 3.6.4   | f       | t
```

A **trusted** extension can be installed by any role with `CREATE` on the database, like its owner (Lesson 6.4 installed `btree_gist` that way). It's trusted because nothing in it lets a user step outside their privileges. PostGIS isn't trusted: it adds C code that reads and writes files, and only a superuser may install it:

```sql
-- as shopnest_app, the database owner
CREATE SCHEMA extensions;
CREATE EXTENSION pg_trgm  SCHEMA extensions;
CREATE EXTENSION unaccent SCHEMA extensions;
CREATE EXTENSION pgcrypto SCHEMA extensions;
CREATE EXTENSION postgis  SCHEMA extensions;
```

```
CREATE SCHEMA
CREATE EXTENSION
CREATE EXTENSION
CREATE EXTENSION
ERROR:  permission denied to create extension "postgis"
HINT:  Must be superuser to create this extension.
```

### 2.3 An `extensions` schema, and `ops/extensions.sql`

`CREATE EXTENSION` puts the extension's objects into a schema, by default the first one in `search_path` (usually `public`). PostGIS alone adds over a thousand functions and several tables. ShopNest keeps them out of `shop` and `public` in their own schema, `extensions`:

- `\df shop.*` lists ShopNest's functions, not PostGIS's;
- `pg_dump --schema=shop` (Lesson 14.1) dumps ShopNest's objects only;
- the schema's privileges are granted once: `GRANT USAGE ON SCHEMA extensions TO …`.

Extensions that need a superuser go in an ops script, like `ops/roles.sql` (Lesson 13.1):

```sql
-- ops/extensions.sql: extensions that need a superuser (Lesson 16.2). Run as postgres, once per database:
--   psql -U postgres -d shopnest_dev -v ON_ERROR_STOP=1 -f ops/extensions.sql
-- Trusted extensions (pg_trgm, unaccent, pgcrypto, btree_gist…) are created by the migrations instead.
CREATE SCHEMA IF NOT EXISTS extensions AUTHORIZATION shopnest_app;
CREATE EXTENSION IF NOT EXISTS postgis SCHEMA extensions;
```

```bash
podman exec lab162db psql -U postgres -d shopnest_dev -c "CREATE EXTENSION postgis SCHEMA extensions"
```

Lesson 6.4's `btree_gist` is in `public`; it can be moved with `ALTER EXTENSION btree_gist SET SCHEMA extensions` (most extensions allow it; PostGIS doesn't after installation, which is why its schema matters from the start).

### 2.4 The catalog

200,000 products from 500 sellers, with Lesson 6.5's `search_vec`, Lesson 13.2's storefront policy and Lesson 13.1's grants:

```sql
-- lab162/catalog.sql: ShopNest's catalog at marketplace size (lab data), run as shopnest_app
SET search_path = shop, extensions, public;
CREATE SCHEMA shop;
CREATE TABLE shop.sellers (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, slug text NOT NULL UNIQUE, name text NOT NULL);
CREATE TABLE shop.products (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  seller_id bigint NOT NULL REFERENCES shop.sellers,
  sku text NOT NULL, name text NOT NULL, description text,
  price numeric(12,2) NOT NULL, stock integer NOT NULL DEFAULT 0,
  is_published boolean NOT NULL DEFAULT true, deleted_at timestamptz,
  search_vec tsvector GENERATED ALWAYS AS (                      -- Lesson 6.5, migration 010
      setweight(to_tsvector('english', coalesce(name, '')), 'A') ||
      setweight(to_tsvector('english', coalesce(description, '')), 'B') ||
      setweight(to_tsvector('simple',  coalesce(sku, '')), 'C')) STORED);
CREATE INDEX products_search_vec_gin_idx ON shop.products USING gin (search_vec);
INSERT INTO shop.sellers (slug, name) SELECT 'seller-' || g, 'Seller ' || g FROM generate_series(1, 500) g;
INSERT INTO shop.products (seller_id, sku, name, description, price, stock)
SELECT 1 + g % 500,
       upper(left(n, 3)) || '-' || g,
       n,
       'A ' || lower(n) || ' made by hand in Bangladesh. ' || (ARRAY['Gift ready.','Dishwasher safe.','Fair trade.','Limited stock.'])[1 + g % 4],
       round((3 + random() * 200)::numeric, 2), (random() * 50)::int
FROM (SELECT g,
             (ARRAY['Hand-painted','Rustic','Glazed','Vintage','Minimal','Woven','Carved','Hammered','Speckled','Matte'])[1 + g % 10] || ' ' ||
             (ARRAY['Ceramic','Stoneware','Jute','Rattan','Bamboo','Brass','Cotton','Teak','Glass','Steel','Terracotta','Wool'])[1 + (g / 10) % 12] || ' ' ||
             (ARRAY['Mug','Kettle','Vase','Bowl','Plate','Lamp','Basket','Throw','Cushion','Tray','Jar','Candle Holder','Planter','Rug','Teapot'])[1 + (g / 120) % 15] AS n
      FROM generate_series(1, 200000) g) s;
ANALYZE shop.products;
-- Lesson 13.2's storefront policy and Lesson 13.1's grants
CREATE FUNCTION shop.current_seller_id() RETURNS bigint LANGUAGE sql STABLE PARALLEL SAFE
  RETURN nullif(current_setting('app.seller_id', true), '')::bigint;
ALTER TABLE shop.products ENABLE ROW LEVEL SECURITY;
CREATE POLICY products_storefront ON shop.products FOR SELECT TO shopnest_web
  USING (shop.current_seller_id() IS NULL AND is_published AND deleted_at IS NULL);
GRANT USAGE ON SCHEMA shop, extensions TO shopnest_web;
GRANT SELECT ON shop.products, shop.sellers TO shopnest_web;
GRANT EXECUTE ON FUNCTION shop.current_seller_id() TO shopnest_web;
```

```bash
podman exec -i -e PGPASSWORD=app_pw lab162db psql -h localhost -U shopnest_app -d shopnest_dev -q -v ON_ERROR_STOP=1 < catalog.sql
```

Names like `Rustic Ceramic Mug`, `Minimal Rattan Jar`, `Woven Ceramic Rug`: 1,800 different names over 200,000 rows, 63 MB.

---

## 3. `pg_trgm`: what a typo looks like to PostgreSQL

### 3.1 Full-text search and typos

```sql
SELECT count(*) AS fts_matches FROM shop.products WHERE search_vec @@ websearch_to_tsquery('english', 'cermaic mug');
```

```
 fts_matches
-------------
           0
```

Full-text search matches whole words (lexemes, Lesson 6.5): `cermaic` isn't a word in any product, so nothing matches, even though 13,000 ceramic products exist.

### 3.2 Trigrams

`pg_trgm` compares strings by their **trigrams**: every three-character piece, with the word padded by spaces:

```sql
SELECT show_trgm('mug') AS mug, show_trgm('ceramic') AS ceramic;
```

```
           mug           |                 ceramic
-------------------------+-----------------------------------------
 {"  m"," mu",mug,"ug "} | {"  c"," ce",ami,cer,era,"ic ",mic,ram}
```

Two strings are **similar** when they share many trigrams (`similarity()` = shared / total, from 0 to 1):

```sql
SELECT similarity('cermaic', 'ceramic')                AS typo,
       similarity('ceramic', 'Ceramic Mug')            AS word_vs_name,
       word_similarity('cermaic', 'Rustic Ceramic Mug') AS word_sim,
       strict_word_similarity('cermaic', 'Rustic Ceramic Mug') AS strict_word_sim,
       similarity('ketle', 'kettle')                   AS ketle;
```

```
    typo    | word_vs_name | word_sim | strict_word_sim | ketle
------------+--------------+----------+-----------------+-------
 0.33333334 |    0.6666667 |      0.5 |      0.33333334 | 0.625
```

| Function / operator | Compares | Match when ≥ | Default |
|---|---|---|---|
| `similarity(a, b)`, `a % b` | Whole strings | `pg_trgm.similarity_threshold` | 0.3 |
| `word_similarity(a, b)`, `a <% b` | `a` with the best-matching **part** of `b` | `pg_trgm.word_similarity_threshold` | 0.6 |
| `strict_word_similarity(a, b)`, `a <<% b` | `a` with whole **words** of `b` | `pg_trgm.strict_word_similarity_threshold` | 0.5 |

A missing letter (`ketle`) keeps most trigrams: 0.625. Two **swapped** letters (`cermaic`) break five of the eight: only 0.33, just over the default threshold. Transpositions are trigram similarity's weak spot.

### 3.3 Searching whole names

```sql
SELECT name, round(similarity('cermaic mug', name)::numeric, 3) AS sim
FROM   shop.products WHERE name % 'cermaic mug'
GROUP  BY name ORDER BY sim DESC LIMIT 5;
```

```
        name         |  sim
---------------------+-------
 Matte Ceramic Mug   | 0.381
 Rustic Ceramic Mug  | 0.364
 Carved Ceramic Mug  | 0.364
 Woven Ceramic Mug   | 0.364
 Minimal Ceramic Mug | 0.348
Time: 666.010 ms
```

The right products, but **666 ms**: every one of 200,000 names compared. And `word_similarity` (`'cermaic mug' <% name`) found **nothing** at its 0.6 threshold. The typo is too far from any part of the name.

### 3.4 A trigram index

```sql
CREATE INDEX products_name_trgm_idx ON shop.products USING gin (name extensions.gin_trgm_ops);
```

```
CREATE INDEX
Time: 586.285 ms
```

7.3 MB (the full-text index is 17 MB). The same search:

```
         ->  Bitmap Heap Scan on products (actual rows=1008.00 loops=1)
               Recheck Cond: (name % 'cermaic mug'::text)
               Rows Removed by Index Recheck: 27981
               ->  Bitmap Index Scan on products_name_trgm_idx (actual rows=28989.00 loops=1)
 Execution Time: 107.612 ms
```

**108 ms.** Still a lot of work: the index finds 28,989 names sharing enough trigrams, and the exact similarity check keeps 1,008. Short, common trigrams (`" c"`, `"ic "`) appear in thousands of names. Trigram search over long names is a good *fallback*, not a good *first* search.

The same index does something nothing else in ShopNest could: **substring** search, `ILIKE '%…%'`, which a B-tree can't help with (Lesson 9.1):

```sql
EXPLAIN (ANALYZE, COSTS OFF, TIMING OFF) SELECT count(*) FROM shop.products WHERE name ILIKE '%ware%';
```

```
   ->  Bitmap Heap Scan on products (actual rows=16670.00 loops=1)
         Recheck Cond: (name ~~* '%ware%'::text)
         ->  Bitmap Index Scan on products_name_trgm_idx (actual rows=16670.00 loops=1)
 Execution Time: 16.271 ms
```

`stoneware` found by `ware`, through the index. GIN or GiST for trigrams: Lesson 9.3's trade-off (GIN faster to search, GiST faster to update and the only one that supports ordering by distance, `<->`).

---

## 4. The storefront's search

### 4.1 Under RLS, every index is gone

The storefront runs as `shopnest_web`, through Lesson 13.2's `products_storefront` policy. The same three searches:

```sql
-- as shopnest_web
EXPLAIN (ANALYZE, COSTS OFF, TIMING OFF) SELECT name, similarity('cermaic mug', name) AS sim FROM shop.products WHERE name % 'cermaic mug' ORDER BY sim DESC LIMIT 5;
EXPLAIN (ANALYZE, COSTS OFF, TIMING OFF) SELECT count(*) FROM shop.products WHERE name ILIKE '%ware%';
EXPLAIN (ANALYZE, COSTS OFF, TIMING OFF) SELECT count(*) FROM shop.products WHERE search_vec @@ websearch_to_tsquery('english', 'ceramic mug');
```

```
               ->  Parallel Seq Scan on products (actual rows=336.00 loops=3)
                     Filter: (is_published AND (deleted_at IS NULL) AND ((NULLIF(current_setting('app.seller_id'::text, true), ''::text))::bigint IS NULL) AND (name % 'cermaic mug'::text))
 Execution Time: 241.672 ms
               ->  Parallel Seq Scan on products (actual rows=5556.67 loops=3)
                     Filter: (… AND (name ~~* '%ware%'::text))
 Execution Time: 54.819 ms
               ->  Parallel Seq Scan on products (actual rows=373.00 loops=3)
                     Filter: (… AND (search_vec @@ '''ceram'' & ''mug'''::tsquery))
 Execution Time: 23.269 ms
```

**Sequential scans, all three.** Lesson 13.2, section 10 explained why: under RLS, PostgreSQL may only evaluate a **leakproof** operator before the policy's filter, and an index scan evaluates the search condition first. None of these are leakproof:

```sql
SELECT p.oprname, f.proname, f.proleakproof FROM pg_operator p JOIN pg_proc f ON f.oid = p.oprcode
WHERE  p.oprname IN ('%','~~*','@@') AND p.oprleft IN ('text'::regtype,'tsvector'::regtype);
```

```
 oprname |   proname    | proleakproof
---------+--------------+--------------
 %       | similarity_op | f
 @@      | ts_match_tt  | f
 @@      | ts_match_tq  | f
 @@      | ts_match_vq  | f
 ~~*     | texticlike   | f
```

On 200,000 products, 242 ms per typo search, for every customer, all day.

### 4.2 Correcting words, not names

Section 3.3 compared the whole query with whole names: slow, and weak for typos. A better plan for a search bar: **fix each word**, then run the full-text search that already ranks well. The words to fix *to* are the catalog's own words, a short list:

```sql
CREATE MATERIALIZED VIEW shop.search_words AS
SELECT word, ndoc FROM ts_stat($$SELECT to_tsvector('simple', name) FROM shop.products WHERE deleted_at IS NULL$$);
CREATE INDEX search_words_trgm_idx ON shop.search_words USING gin (word gin_trgm_ops);
SELECT count(*) AS words FROM shop.search_words;
```

```
 words
-------
    40
```

`ts_stat` lists every distinct word in the names, with the number of products using it (`ndoc`). Then each typed word becomes the most similar catalog word:

```sql
SELECT w AS typed,
       (SELECT word FROM shop.search_words WHERE word % w ORDER BY similarity(word, w) DESC, ndoc DESC LIMIT 1) AS corrected
FROM   regexp_split_to_table(lower('ketle bambo tray'), '\s+') AS w;
```

```
 typed | corrected
-------+-----------
 ketle | kettle
 bambo | bamboo
 tray  | tray
Time: 0.261 ms
```

And `cermaic mug` → `ceramic mug`. Under a millisecond: 40 words instead of 200,000 names. (A real catalog has tens of thousands of distinct words; still tiny compared to the products.) Ties go to the more common word (`ndoc`).

### 4.3 `shop.search_catalog`

Lesson 13.2's fix for indexes under RLS: a **`SECURITY DEFINER` function** that runs as the owner (no RLS, so the indexes work) and applies the policy's rules **itself**. Combined with the word correction:

```sql
-- The storefront search (Lesson 16.2): full-text first, typo correction as a fallback.
-- SECURITY DEFINER: runs as the owner, so RLS doesn't hide the GIN indexes (Lesson 13.2, section 10).
-- The function IS the security boundary: it applies the storefront policy's rules itself.
CREATE FUNCTION shop.search_catalog(p_query text, p_limit integer DEFAULT 20)
RETURNS TABLE (id bigint, sku text, name text, price numeric, rank real, searched_for text)
LANGUAGE plpgsql STABLE SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
DECLARE
    v_query text := left(p_query, 200);
BEGIN
    -- 1. As typed
    RETURN QUERY
        SELECT p.id, p.sku, p.name, p.price, ts_rank(p.search_vec, q), v_query
        FROM   shop.products p, websearch_to_tsquery('english', v_query) AS q
        WHERE  p.search_vec @@ q
        AND    p.is_published AND p.deleted_at IS NULL             -- the storefront policy, enforced here
        ORDER  BY 5 DESC, p.id
        LIMIT  least(p_limit, 100);
    IF FOUND THEN RETURN; END IF;

    -- 2. Nothing found: replace each word by the closest word in the catalog (pg_trgm), and search again
    SELECT string_agg(coalesce(
             (SELECT sw.word FROM shop.search_words sw
              WHERE  extensions.similarity(sw.word, w) >= 0.3
              ORDER  BY extensions.similarity(sw.word, w) DESC, sw.ndoc DESC LIMIT 1), w), ' ')
    INTO   v_query
    FROM   regexp_split_to_table(lower(v_query), '\s+') AS w;

    RETURN QUERY
        SELECT p.id, p.sku, p.name, p.price, ts_rank(p.search_vec, q), v_query
        FROM   shop.products p, websearch_to_tsquery('english', v_query) AS q
        WHERE  p.search_vec @@ q
        AND    p.is_published AND p.deleted_at IS NULL
        ORDER  BY 5 DESC, p.id
        LIMIT  least(p_limit, 100);
END;
$$;
REVOKE ALL ON FUNCTION shop.search_catalog(text, integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION shop.search_catalog(text, integer) TO shopnest_web;
```

Lesson 13.1's rules for `SECURITY DEFINER`, applied:

- **`SET search_path = pg_catalog, pg_temp`**, so a caller can't substitute their own objects; everything else is schema-qualified (`shop.products`, `extensions.similarity`). With `pg_trgm` in the `extensions` schema, its `%` **operator** isn't on that path either, which is why step 2 uses the `similarity()` **function** with an explicit threshold (40 rows don't need the index).
- **It enforces the policy itself**: `is_published AND deleted_at IS NULL`. Anything it forgets, nobody else checks.
- **Limits**: the query is cut to 200 characters, the result to 100 rows.
- **`EXECUTE` only for `shopnest_web`**; `search_words` needs no grant at all.

### 4.4 Results

```sql
-- as shopnest_web
SELECT name, price, round(rank::numeric, 3) AS rank, searched_for FROM shop.search_catalog('ceramic mug', 3);
SELECT name, price, round(rank::numeric, 3) AS rank, searched_for FROM shop.search_catalog('cermaic mug', 3);
SELECT name, searched_for FROM shop.search_catalog('ketle', 2);
SELECT count(*) FROM shop.search_catalog('zzzz qqq');
```

```
        name         | price  | rank  | searched_for
---------------------+--------+-------+--------------
 Rustic Ceramic Mug  | 149.43 | 0.999 | ceramic mug
 Glazed Ceramic Mug  | 103.05 | 0.999 | ceramic mug
 Vintage Ceramic Mug |  26.31 | 0.999 | ceramic mug
Time: 5.496 ms

        name         | price  | rank  | searched_for
---------------------+--------+-------+--------------
 Rustic Ceramic Mug  | 149.43 | 0.999 | ceramic mug
 Glazed Ceramic Mug  | 103.05 | 0.999 | ceramic mug
 Vintage Ceramic Mug |  26.31 | 0.999 | ceramic mug
Time: 3.328 ms

            name             | searched_for
-----------------------------+--------------
 Hand-painted Ceramic Kettle | kettle
 Rustic Ceramic Kettle       | kettle
Time: 7.856 ms

 count
-------
     0
Time: 0.569 ms
```

| Search, as `shopnest_web` | Before | `search_catalog` |
|---|---|---|
| `ceramic mug` | 23 ms (seq scan under RLS) | 5.5 ms |
| `cermaic mug` | 0 results (FTS); 242 ms (trigram under RLS) | 3.3 ms, corrected |
| `ketle` | 0 results | 7.9 ms, corrected |

`searched_for` lets the page say *"Showing results for **ceramic mug**"*, as search engines do.

### 4.5 `migrations/026_search_extensions.sql`

```sql
-- migrations/026_search_extensions.sql
-- Typo-tolerant, accent-insensitive search (Lesson 16.2). Run as shopnest_app.
-- Trusted extensions: the database owner can create them; ops/extensions.sql created the schema.
CREATE EXTENSION IF NOT EXISTS pg_trgm  SCHEMA extensions;
CREATE EXTENSION IF NOT EXISTS unaccent SCHEMA extensions;
ALTER DATABASE shopnest_dev SET search_path = shop, analytics, public, extensions;   -- Lesson 1.4's, plus extensions

-- unaccent() is STABLE; indexes need IMMUTABLE (section 5)
CREATE FUNCTION shop.immutable_unaccent(text) RETURNS text
LANGUAGE sql IMMUTABLE PARALLEL SAFE STRICT
RETURN extensions.unaccent('extensions.unaccent'::regdictionary, $1);

-- Substring search for the back office (seller dashboards: ILIKE '%…%')
CREATE INDEX CONCURRENTLY products_name_trgm_idx ON shop.products USING gin (name extensions.gin_trgm_ops);

-- The catalog's words, for typo correction. Refreshed nightly by shopnest_jobs (MAINTAIN, Lesson 13.1).
CREATE MATERIALIZED VIEW shop.search_words AS
SELECT word, ndoc FROM ts_stat($$SELECT to_tsvector('simple', shop.immutable_unaccent(name))
                                  FROM shop.products WHERE deleted_at IS NULL AND is_published$$);
CREATE UNIQUE INDEX search_words_word_key ON shop.search_words (word);   -- for REFRESH … CONCURRENTLY
GRANT MAINTAIN ON shop.search_words TO shopnest_jobs;

-- shop.search_catalog(text, integer): as in section 4.3
```

(`CREATE INDEX CONCURRENTLY` can't run inside a transaction: run this migration without `-1`, or split it, as Lesson 12.4 did.) The production `search_words` uses `immutable_unaccent(name)`, so `ozturk` corrects to a seller's name written `Öztürk`. Section 5 builds the wrapper.

### 4.6 In the API

Lesson 16.1's `withTransaction` and one parameterized call:

```js
// src/search.js (Lesson 16.2)
import { withTransaction } from './db.js';

export function searchCatalog(query, limit = 20) {
  return withTransaction({}, async (db) => {                   // shopper context: no customer, no seller
    const { rows } = await db.query(
      'SELECT id, sku, name, price, searched_for FROM shop.search_catalog($1, $2)', [query, limit]);
    return { searchedFor: rows[0]?.searched_for ?? query, results: rows };
  });
}
```

`price` stays a `numeric` string (Lesson 16.1, section 3.2).

---

## 5. `unaccent`

Customers type without accents. Sellers write names with them:

```sql
CREATE TABLE shop.customers (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, full_name text NOT NULL);
INSERT INTO shop.customers (full_name) VALUES ('Zeynep Öztürk'), ('José Peña'), ('Nadia Rahman'), ('Chloé Dubois');
SELECT full_name FROM shop.customers WHERE full_name ILIKE '%ozturk%';
SELECT full_name FROM shop.customers WHERE unaccent(full_name) ILIKE '%ozturk%';
```

```
 full_name
-----------
(0 rows)

   full_name
---------------
 Zeynep Öztürk
```

For an index on that expression:

```sql
CREATE INDEX ON shop.customers USING gin (unaccent(full_name) gin_trgm_ops);
```

```
ERROR:  functions in index expression must be marked IMMUTABLE
```

`unaccent()` is `STABLE`, not `IMMUTABLE`: its result depends on which dictionary `search_path` finds, and the dictionary is a file that could be edited. An index must be certain that the same input always gives the same output. The standard fix is a wrapper that **names the dictionary explicitly** and is declared `IMMUTABLE`:

```sql
CREATE FUNCTION shop.immutable_unaccent(text) RETURNS text
LANGUAGE sql IMMUTABLE PARALLEL SAFE STRICT
RETURN extensions.unaccent('extensions.unaccent'::regdictionary, $1);

CREATE INDEX customers_name_unaccent_trgm_idx
    ON shop.customers USING gin (shop.immutable_unaccent(full_name) gin_trgm_ops);
```

```sql
SELECT full_name FROM shop.customers
WHERE  shop.immutable_unaccent(full_name) ILIKE '%' || shop.immutable_unaccent('pena') || '%';
```

```
 full_name
-----------
 José Peña
```

```
 Bitmap Heap Scan on customers
   Recheck Cond: (immutable_unaccent(full_name) ~~* '%Pena%'::text)
   ->  Bitmap Index Scan on customers_name_unaccent_trgm_idx
```

The query must use **the same expression** as the index (`shop.immutable_unaccent(…)`), or the index isn't considered. `IMMUTABLE` is a promise you make: if someone edits the `unaccent` rules file, `REINDEX` these indexes, like any index whose function changed (the same idea as Lesson 15.4's collation versions).

---

## 6. `pgcrypto` and `uuid-ossp` in PostgreSQL 18

Both were once on every "install these" list. Much of what they did is now built in:

```sql
SELECT p.proname, n.nspname FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
WHERE  p.proname IN ('gen_random_uuid', 'uuidv4', 'uuidv7', 'sha256', 'uuid_extract_timestamp',
                     'hmac', 'crypt', 'pgp_sym_encrypt', 'uuid_generate_v5') ORDER BY 2, 1;
```

```
        proname         |  nspname
------------------------+------------
 crypt                  | extensions
 gen_random_uuid        | extensions
 hmac                   | extensions
 hmac                   | extensions
 pgp_sym_encrypt        | extensions
 pgp_sym_encrypt        | extensions
 gen_random_uuid        | pg_catalog
 sha256                 | pg_catalog
 uuid_extract_timestamp | pg_catalog
 uuidv4                 | pg_catalog
 uuidv7                 | pg_catalog
 uuidv7                 | pg_catalog
```

| Need | Use | Since |
|---|---|---|
| Random UUID (v4) | `gen_random_uuid()` / `uuidv4()`: core | 13 / 18 |
| Time-ordered UUID (v7), ShopNest's `public_id` | `uuidv7()`: core | 18 |
| When was this UUID v7 made? | `uuid_extract_timestamp(…)`: core | 17 |
| SHA-256 of a value | `sha256(bytea)`: core | 11 |
| **Name-based UUID (v5)**: same input, same UUID | `uuid_generate_v5()`: **`uuid-ossp`** | |
| **HMAC** (signatures) | `hmac()`: **`pgcrypto`** | |
| Password hashing in SQL | `crypt()` + `gen_salt('bf')`: **`pgcrypto`**, but see below | |
| Encrypting a column | `pgp_sym_encrypt()`: **`pgcrypto`**, but see below | |

(`pgcrypto` still has its own `gen_random_uuid`, kept for old code: two functions with one name, in two schemas.)

```sql
SELECT uuidv7() AS v7, uuid_extract_timestamp(uuidv7()) AS its_time;
```

```
                  v7                  |          its_time
--------------------------------------+----------------------------
 01a2873b-f553-762e-8f54-5524447f49e6 | 2026-12-18 03:39:43.315+00
```

**`uuid-ossp`'s remaining job: v5.** A name-based UUID is computed from a namespace and a name, so it's always the same for the same input. Useful when importing records from an old system: the legacy URL of product 4417 gets one stable `public_id`, however many times the import runs:

```sql
CREATE EXTENSION "uuid-ossp" SCHEMA extensions;
SELECT uuid_generate_v5(uuid_ns_url(), 'https://legacy.shopnest.example/product/4417') AS first,
       uuid_generate_v5(uuid_ns_url(), 'https://legacy.shopnest.example/product/4417') AS again;
```

```
                first                 |                again
--------------------------------------+--------------------------------------
 4c9b1c94-ea0f-594b-91b7-d895afacb486 | 4c9b1c94-ea0f-594b-91b7-d895afacb486
```

(The name needs quotes in `CREATE EXTENSION` because of the hyphen.)

**`pgcrypto`'s remaining jobs.** `hmac()`, for example to check a payment provider's webhook signature inside Lesson 13.1's `process_payment_result()`:

```sql
SELECT encode(hmac('{"order":"01a2872e","status":"captured"}', 'whsec_lab_only', 'sha256'), 'hex') AS signature;
```

```
                            signature
------------------------------------------------------------------
 f33ade98fa97e2a6f227d6eb0dcbff5796229afd800108a1f9b7592fdc8605f0
```

And encryption, with a catch. The customer's phone number, encrypted with a key:

```sql
SET log_min_duration_statement = 0;     -- as in Lesson 15.3 the log records statements; 0 = all of them
SELECT extensions.pgp_sym_encrypt('+8801711000000', 'phone-key-2026') IS NOT NULL AS encrypted;
```

The server log:

```
LOG:  duration: 1.052 ms  statement: SELECT extensions.pgp_sym_encrypt('+8801711000000', 'phone-key-2026') IS NOT NULL AS encrypted
```

**The phone number and the key, in plain text, in the log.** Lesson 15.3 set `log_min_duration_statement = 500ms`: any slow encryption query (a bulk update at night, a busy moment) logs its literals, and the log is shipped to the central log system, where more people can read it than can read the database. With parameters (`$1`, `$2`), the slow-query log still prints the parameter values. `pg_stat_statements` normalizes them away; the log, `pg_stat_activity` and `auto_explain` don't.

Rules for ShopNest:

- **Passwords**: hash them **in the application** (argon2id or bcrypt library), so the plaintext never travels to the database at all. `crypt()` in SQL works, but the password crosses the connection and can be logged exactly like the key above.
- **Column encryption**: if a column must be encrypted, encrypt in the **application**, with the key from a secret manager (Lesson 13.3). The database stores ciphertext and never sees the key. Use `pgcrypto` for this only where the key's exposure in logs and `pg_stat_activity` has been thought through.
- **Disk encryption** (the cloud volume, LUKS) protects against stolen disks and backups, and needs no SQL at all. It's ShopNest's default.

---

## 7. PostGIS: pickup points near me

### 7.1 `geography`

```sql
CREATE TABLE shop.pickup_points (
  id        bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  seller_id bigint NOT NULL REFERENCES shop.sellers,
  name      text NOT NULL,
  location  extensions.geography(Point, 4326) NOT NULL         -- longitude/latitude on the earth's surface (WGS 84)
);
```

PostGIS has two spatial types:

| | `geometry` | `geography` |
|---|---|---|
| Space | A flat plane, in the units of its coordinate system | The earth's surface (a spheroid) |
| `ST_Distance`, `ST_DWithin` units | Coordinate units (degrees for lon/lat: useless for distances) | **Meters** |
| Functions | All of PostGIS | Fewer, slower per call |
| For | Maps of one region, projected coordinates, complex shapes | "Within 3 km", distances between cities, data from GPS |

`4326` is the **SRID** of WGS 84, the coordinate system GPS and every phone use. ShopNest stores phone coordinates and asks for distances in meters: `geography(Point, 4326)`.

20,000 lab pickup points around five cities:

```sql
INSERT INTO shop.pickup_points (seller_id, name, location)
SELECT 1 + g % 500, 'Pickup ' || g,
       ST_MakePoint(c.lon + (random() - 0.5) * 0.4, c.lat + (random() - 0.5) * 0.4)::geography
FROM   generate_series(1, 20000) g
JOIN   (VALUES (0, 90.4125, 23.8103), (1, 91.7832, 22.3569), (2, 89.5403, 22.8456),
               (3, 88.6042, 24.3745), (4, 91.8687, 24.8949)) AS c(i, lon, lat) ON c.i = g % 5;   -- Dhaka, Chattogram, Khulna, Rajshahi, Sylhet
ANALYZE shop.pickup_points;
```

### 7.2 "Within 3 km, nearest first"

A customer in Dhanmondi, Dhaka (longitude 90.3742, latitude 23.7461):

```sql
WITH me AS (SELECT ST_Point(90.3742, 23.7461, 4326)::geography AS g)
SELECT p.name, round(ST_Distance(p.location, me.g)) AS meters
FROM   shop.pickup_points p, me
WHERE  ST_DWithin(p.location, me.g, 3000)
ORDER  BY p.location <-> me.g
LIMIT  5;
```

```
     name     | meters
--------------+--------
 Pickup 11960 |    301
 Pickup 50    |    400
 Pickup 14165 |    468
 Pickup 18675 |    623
 Pickup 14230 |    845
Time: 76.304 ms
```

- **`ST_DWithin(a, b, 3000)`**: within 3,000 meters. Use it rather than `ST_Distance(a, b) < 3000`: it can use an index, and stops computing as soon as the answer is known.
- **`<->`**: the distance operator, for ordering. With `LIMIT`, PostgreSQL only needs the nearest few.
- (`ST_Point(x, y, srid)` inside a CTE: a function call in `FROM` can't take a `::` cast directly; `ST_MakePoint(…)::geography` in the `FROM` list is a syntax error.)

76 ms: every one of 20,000 points was measured. With a **GiST** index (Lesson 9.3):

```sql
CREATE INDEX pickup_points_location_gist ON shop.pickup_points USING gist (location);
```

```
Time: 2.269 ms
```

```
 Limit (actual rows=5.00 loops=1)
   ->  Sort (actual rows=5.00 loops=1)
         Sort Method: top-N heapsort  Memory: 25kB
         ->  Bitmap Heap Scan on pickup_points p (actual rows=52.00 loops=1)
               Filter: st_dwithin(location, '0101000020E6100000728A8EE4F2975640AC8BDB6800BF3740'::geography, '3000'::double precision, true)
               Rows Removed by Filter: 32
               ->  Bitmap Index Scan on pickup_points_location_gist (actual rows=84.00 loops=1)
                     Index Cond: (location && _st_expand('0101000020E6100000728A8EE4F2975640AC8BDB6800BF3740'::geography, '3000'::double precision))
 Execution Time: 0.217 ms
```

The index finds the 84 points whose **bounding boxes** overlap a box 3 km around the customer (`&&`, `_st_expand`), the exact distance check keeps 52, and the 5 nearest are sorted out. 0.2 ms of execution; most of the 2.3 ms is planning and the client.

### 7.3 Longitude first

```sql
SELECT round(ST_Distance(ST_Point(23.7461, 90.3742, 4326)::geography,
                         ST_Point(90.3742, 23.7461, 4326)::geography) / 1000) AS km_apart,
       ST_AsText(ST_Point(23.7461, 90.3742)) AS swapped_point;
```

```
NOTICE:  Coordinate values were coerced into range [-180 -90, 180 90] for GEOGRAPHY
 km_apart |     swapped_point
----------+------------------------
     7358 | POINT(23.7461 90.3742)
```

PostGIS points are **(x, y) = (longitude, latitude)**. Phones, maps and people say "latitude, longitude", the other way round. Swapped, Dhanmondi's coordinates become a point with "latitude" 90.37, which doesn't exist: PostGIS clamps it to the North Pole (the `NOTICE`), and the customer is **7,358 km** from their own location. Nothing fails; every distance is just wrong. Name the parameters (`lon`, `lat`) in the API, never `x`/`y` or `a`/`b`, and test with a known distance (Dhaka to Chattogram is about 215 km).

### 7.4 `migrations/027_pickup_points.sql`

```sql
-- migrations/027_pickup_points.sql
-- Pickup points and "near me" (Lesson 16.2). Needs PostGIS: ops/extensions.sql, as a superuser, first.
CREATE TABLE shop.pickup_points (
    id         bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    seller_id  bigint      NOT NULL DEFAULT shop.current_seller_id() REFERENCES shop.sellers (id),
    name       text        NOT NULL,
    address    text        NOT NULL,
    location   extensions.geography(Point, 4326) NOT NULL,
    is_active  boolean     NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX pickup_points_location_gist ON shop.pickup_points USING gist (location);
CREATE INDEX pickup_points_seller_id_idx ON shop.pickup_points (seller_id);

-- Sellers manage their own; everyone may read active ones (Lesson 13.2's pattern).
ALTER TABLE shop.pickup_points ENABLE ROW LEVEL SECURITY;
CREATE POLICY pickup_points_seller ON shop.pickup_points FOR ALL TO shopnest_web
    USING (seller_id = shop.current_seller_id()) WITH CHECK (seller_id = shop.current_seller_id());
CREATE POLICY pickup_points_public ON shop.pickup_points FOR SELECT TO shopnest_web
    USING (shop.current_seller_id() IS NULL AND is_active);
GRANT SELECT, INSERT, UPDATE (name, address, location, is_active) ON shop.pickup_points TO shopnest_web;

-- Near me: lon/lat named, radius capped, nearest first.
CREATE FUNCTION shop.pickup_points_near(p_lon double precision, p_lat double precision,
                                        p_radius_m integer DEFAULT 3000, p_limit integer DEFAULT 10)
RETURNS TABLE (id bigint, seller_id bigint, name text, address text, meters integer)
LANGUAGE sql STABLE
SET search_path = pg_catalog, pg_temp
BEGIN ATOMIC
    WITH me AS (SELECT extensions.ST_Point(p_lon, p_lat, 4326)::extensions.geography AS g)
    SELECT p.id, p.seller_id, p.name, p.address, round(extensions.ST_Distance(p.location, me.g))::int
    FROM   shop.pickup_points p, me
    WHERE  extensions.ST_DWithin(p.location, me.g, least(p_radius_m, 20000))
    ORDER  BY p.location OPERATOR(extensions.<->) me.g
    LIMIT  least(p_limit, 50);
END;
GRANT EXECUTE ON FUNCTION shop.pickup_points_near(double precision, double precision, integer, integer) TO shopnest_web;
```

This function is `SECURITY INVOKER` (the default), so the RLS policy applies inside it. Does the index survive the policy, after section 4.1? As `shopnest_web`:

```
 Limit (actual rows=5.00 loops=1)
   ->  Index Scan using pickup_points_location_gist on pickup_points p (actual rows=5.00 loops=1)
         Order By: (location <-> '0101000020E6100000728A8EE4F2975640AC8BDB6800BF3740'::geography)
         Filter: (((seller_id = (NULLIF(current_setting('app.seller_id'::text, true), ''::text))::bigint) OR (((NULLIF(current_setting('app.seller_id'::text, true), ''::text))::bigint IS NULL) AND is_active)) AND st_dwithin(location, '0101000020E6100000728A8EE4F2975640AC8BDB6800BF3740'::geography, '3000'::double precision, true))
 Execution Time: 4.232 ms
```

Half of it does. `ST_DWithin` is not leakproof, so it moved into the `Filter`, after the policy, and no longer narrows the index scan. But the **ordering** by `<->` still walks the GiST index nearest-first, and with `LIMIT` it stops after the first matches: 4.2 ms, 5 ms through the function (47 ms on its first call, when the plan was made). If the radius were large and most nearby points belonged to inactive or other sellers' rows, the scan would read further; then section 4.3's `SECURITY DEFINER` pattern is the fix.

---

## 8. Living with extensions

- **Versions.** `\dx` lists what's installed and the version; `pg_available_extensions.default_version` is what the server's files offer. After a server upgrade (Lesson 15.4) or a new extension package, run `ALTER EXTENSION name UPDATE` in each database; `pg_upgrade` writes `update_extensions.sql` for exactly this.
- **Backups.** `pg_dump` writes `CREATE EXTENSION`, not the extension's objects (Lesson 14.1): the restore server needs the same extensions **available**, PostGIS included, at a compatible version.
- **Replicas.** The extension's files must be installed on every server of the Patroni cluster (Lesson 14.5) before `CREATE EXTENSION` runs on the primary: the replicas replay its catalog changes and need the libraries.
- **`shared_preload_libraries`.** Some extensions load when the server starts (`pg_stat_statements`, `auto_explain`, Lesson 15.3) and need a restart; `pg_trgm`, `pgcrypto`, `unaccent` and PostGIS don't.
- **Security.** Every extension is code running inside the database server. Install from your OS vendor's or the PostgreSQL project's packages, and only what you use.

```
                                              List of installed extensions
   Name    | Version | Default version |   Schema   |                            Description
-----------+---------+-----------------+------------+-------------------------------------------------------------------
 pg_trgm   | 1.6     | 1.6             | extensions | text similarity measurement and index searching based on trigrams
 pgcrypto  | 1.4     | 1.4             | extensions | cryptographic functions
 plpgsql   | 1.0     | 1.0             | pg_catalog | PL/pgSQL procedural language
 postgis   | 3.6.4   | 3.6.4           | extensions | PostGIS geometry and geography spatial types and functions
 unaccent  | 1.1     | 1.1             | extensions | text search dictionary that removes accents
 uuid-ossp | 1.1     | 1.1             | extensions | generate universally unique identifiers (UUIDs)
```

### 8.1 Clean up the lab

```bash
podman rm -f -v lab162db
podman network rm lab162net
```

---

## 9. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Extensions in `public` (the default) | Thousands of PostGIS functions mixed with yours; `pg_dump --schema` drags them along | An `extensions` schema from the start |
| Running `CREATE EXTENSION postgis` from an app migration | `permission denied … Must be superuser` | `ops/extensions.sql` as a superuser; trusted ones in migrations |
| Expecting full-text search to handle typos | `cermaic` → 0 results | `pg_trgm` |
| Trigram similarity over long names as the main search | 108 ms with an index, weak on transpositions | Correct words against a word list, then full-text search |
| Trigram, `ILIKE` or `@@` search through an RLS policy | Sequential scans (242 ms) | A `SECURITY DEFINER` search function that applies the policy's rules itself |
| A `SECURITY DEFINER` function using an extension's operator with a fixed `search_path` | `operator does not exist` | Schema-qualified functions (`extensions.similarity`) or `OPERATOR(extensions.%)` |
| An index on `unaccent(col)` | `functions in index expression must be marked IMMUTABLE` | An `IMMUTABLE` wrapper with an explicit dictionary |
| A query that doesn't use the index's exact expression | Seq scan despite the index | Same function, same arguments |
| `uuid-ossp` for random UUIDs | An extension for something core does | `gen_random_uuid()`, `uuidv7()` |
| Keys or passwords in SQL (`pgp_sym_encrypt(…, 'key')`, `crypt('password', …)`) | Plaintext in the slow-query log and `pg_stat_activity` | Hash and encrypt in the application; keys in a secret manager |
| `geometry` with lon/lat for distances | Distances in degrees | `geography` (meters) |
| `ST_Distance(…) < 3000` in `WHERE` | No index use | `ST_DWithin(…, 3000)` |
| Latitude and longitude swapped | Points at the pole, distances off by thousands of km, no error | `ST_Point(lon, lat)`; named parameters; a known-distance test |
| Extension files missing on a replica or restore server | Replay or restore fails | Install packages on every server first |

---

## 10. Exercises

**Q1.** Search for sellers' products by SKU with typos (`RUS-1234` typed as `RUS-1243`). Is trigram similarity a good fit for SKUs? Try `similarity('RUS-1234', 'RUS-1243')` and `similarity('RUS-1234', 'RUS-9234')` and decide what the search box should do for SKU-shaped input instead.

**Q2.** Extend `search_catalog` so that the correction step also works for multi-word typos that a single wrong word can't explain: `"bambootray"` (a missing space). Which `pg_trgm` function helps, and where would you add it?

**Q3.** Write a query for the seller dashboard: "my pickup points that have no other seller's pickup point within 500 m". Which index does it use, and how many distance computations does it avoid?

**Q4.** The product team wants "pickup points within 3 km **by road**". Explain why `ST_DWithin` on `geography` can't answer that, and what would be needed.

**Q5.** A colleague proposes storing customers' phone numbers with `pgp_sym_encrypt(phone, current_setting('app.phone_key'))`, with the key set per request by the API (`set_config`). Does that keep the key out of the server log and `pg_stat_activity`? What about `pg_stat_statements`?

**Q6.** `search_words` is a materialized view refreshed nightly. A seller adds a product called "Nakshi Kantha Quilt" at 10:00, and a customer searches `nakshi kanta` at 11:00. What happens in each step of `search_catalog`, and what would you change if same-day typo correction for new words mattered?

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** Trigrams fit words, not codes. `RUS-1234` and `RUS-1243` share `" r"`, `"ru"`, `rus`, `us-`, … and differ in the last few trigrams, so their similarity is high; but `RUS-1234` and `RUS-9234` score about as high, and those are different products. A one-digit difference in a SKU is not a "nearby" product. For SKU-shaped input (a pattern like `^[A-Z]{3}-\d+$`), search **exactly** (a B-tree on `upper(sku)`) and, if nothing matches, show "no product with that SKU" instead of guessing. Typo tolerance is for words people spell, not for identifiers.

**A2.** `word_similarity` (or `strict_word_similarity`) compares a string with the best-matching part of another, so `"bambootray"` against catalog words finds `bamboo` (and `tray`) as parts. In step 2, when a typed token has no single good correction (`similarity < 0.3` for every word), try splitting it: for each catalog word `w` with `word_similarity(w, token) >= 0.6`, check whether the rest of the token is close to another catalog word. Simpler and often enough: before correcting, also try `websearch_to_tsquery` on the token with the corrected words found by `w <% token` (all catalog words that appear inside the token), joined with spaces.

**A3.**

```sql
SELECT mine.id, mine.name
FROM   shop.pickup_points mine
WHERE  mine.seller_id = shop.current_seller_id()
AND    NOT EXISTS (SELECT 1 FROM shop.pickup_points other
                   WHERE  other.seller_id <> mine.seller_id
                   AND    ST_DWithin(other.location, mine.location, 500));
```

For each of the seller's points, the GiST index finds only the few points whose bounding boxes are near it (as in section 7.2: 84 candidates for 3 km), instead of computing the distance to all 20,000. With 40 pickup points, that's about 40 small index lookups instead of 800,000 distance computations. (Under RLS, `pickup_points_public` lets the seller-context query see only its own rows: run it in a `SECURITY DEFINER` function or a back-office role, or the `NOT EXISTS` sees no other sellers' points at all.)

**A4.** `geography` distances are along the earth's surface: a straight line ("as the crow flies"). Dhaka's rivers and one-way roads can make a pickup point 1 km away a 6 km drive. Road distance needs a **road network** (OpenStreetMap data) and routing: the **pgRouting** extension on top of PostGIS (Dijkstra/A* over a graph of road segments), or an external routing service. A common compromise: filter candidates with `ST_DWithin` (cheap, indexed), then ask the routing service for driving distances to those few.

**A5.** It keeps the key out of **that** statement's text: the `INSERT` now says `current_setting('app.phone_key')`. But the key still travels to PostgreSQL, in the `set_config('app.phone_key', $1, true)` call, as a parameter value:

- **The server log**: when a statement is logged by `log_min_duration_statement` or `log_statement`, PostgreSQL also logs its parameter values (`DETAIL:  Parameters: $1 = '…'`). The `set_config` call is fast and normally isn't slow enough to be logged, until someone sets `log_min_duration_statement = 0` while debugging.
- **`pg_stat_activity`**: shows the statement text with `$1`, not the values. Safe.
- **`pg_stat_statements`**: normalized text, no values. Safe.
- **The session**: while the transaction runs, the key sits in that backend's memory, readable by anything that can read the server's memory.

Better than literals, still weaker than encrypting in the application, where the key never reaches PostgreSQL at all.

**A6.** At 11:00, `search_words` doesn't contain `nakshi` or `kantha` yet. Step 1 (full-text, as typed): `nakshi` matches the new product's `search_vec` (a generated column, always current), but `kanta` doesn't match `kantha`, and `websearch_to_tsquery` ANDs the words: 0 results. Step 2 corrects each word against yesterday's word list: `nakshi` stays (no similar word), `kanta` might be "corrected" to some other existing word, or stay; still 0 results. Fixes: refresh `search_words` more often (`REFRESH MATERIALIZED VIEW CONCURRENTLY` every few minutes is cheap here: it reads only the names); or maintain it with a trigger on `products`; or let step 2 fall back to `OR` between the words (`nakshi | kanta`) so a partial match still finds the new product.

</details>

---

## Summary

- An extension adds types, functions, operators and index methods to **one database**. **Trusted** ones (`pg_trgm`, `pgcrypto`, `unaccent`, `uuid-ossp`, `btree_gist`) can be created by the database owner in migrations; **PostGIS** needs a superuser (`ops/extensions.sql`). Keep them in an **`extensions` schema**.
- **`pg_trgm`**: full-text search found 0 products for `cermaic mug`. Trigram similarity of `cermaic`/`ceramic` is only 0.33 (swapped letters break trigrams). A GIN trigram index took whole-name similarity from 666 to 108 ms, and made **`ILIKE '%ware%'`** indexable (16 ms).
- Through the storefront's **RLS policy**, trigram, `ILIKE` and full-text searches all became **sequential scans** (242 ms): their operators aren't leakproof. **`shop.search_catalog`**, a `SECURITY DEFINER` function that enforces the policy itself, searches with full-text first and **corrects each word** against a 40-word catalog dictionary (`ts_stat` + `pg_trgm`) as a fallback: **3–8 ms**, `cermaic mug` → `ceramic mug`, `ketle` → `kettle`.
- **`unaccent`** finds `José Peña` from `pena`; indexing it needs an **`IMMUTABLE` wrapper** with an explicit dictionary.
- PostgreSQL 18 core has **`gen_random_uuid`, `uuidv7`, `uuid_extract_timestamp`, `sha256`**. `uuid-ossp` remains for **v5** (stable IDs for imports); `pgcrypto` for **`hmac`**. Encrypting in SQL put the **key and the phone number into the server log**: hash and encrypt in the application.
- **PostGIS**: `geography(Point, 4326)`, `ST_DWithin` + `<->`, a GiST index: nearest pickup points within 3 km in **2.3 ms** instead of 76 ms. Points are **(longitude, latitude)**: swapped, a customer was **7,358 km** from home, with only a `NOTICE`.

**Next:** [Lesson 16.3: pgvector & AI Search](3_pgvector_ai_search.md). Typo correction finds `ceramic mug` when the customer types `cermaic mug`. It can't find a `Wool Throw` for "cozy gift for my mother". That needs meaning, not spelling: embeddings, stored and searched with `pgvector`, next to the full-text and trigram search from this lesson.
