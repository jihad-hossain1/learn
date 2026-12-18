# Lesson 16.3: pgvector & AI Search

> **Level:** Production · **Time:** about 100 minutes · **Needs:** Lessons 3.2 (`products_category_id_idx`), 6.5 (full-text search, `search_vec`), 10.1 (`EXPLAIN ANALYZE`), 11.6 (`VACUUM FULL`), 11.7 (TOAST), 13.1 (`shopnest_jobs`, revoked default `EXECUTE`, `SECURITY DEFINER` rules), 13.2 (RLS), 15.1 (`shared_buffers`, `maintenance_work_mem`), 15.3 (`idle in transaction`), 16.1 (the API, `withTransaction`), 16.2 (the `extensions` schema, `ops/extensions.sql`, RLS and search functions)

## What you'll learn

1. What an **embedding** is: a text turned into 768 numbers, where **distance means similarity**, and how to get them from an embedding model
2. **pgvector**: the `vector` and `halfvec` types, the distance operators, and the 3 KB vector that went to **TOAST** and made every search 4× slower
3. An **embedding pipeline**: a table that records the **model** and a **hash** of the text, and a worker that never holds a transaction open while it waits for the model
4. **HNSW**: exact search 11 ms → index 0.6 ms, **recall** measured instead of assumed, and what changes at 200,000 vectors (build memory, `halfvec`, IVFFlat)
5. **Filters**: the "2 results instead of 10" bug, pgvector 1.0's **iterative scans**, a filter the planner misjudged, and a distance limit that took **83 ms instead of 0.65 ms**
6. Through the storefront's **RLS**, the planner expected **95 products instead of 19,000** and dropped the index; `shop.similar_products` and `shop.hybrid_search` as `SECURITY DEFINER` functions
7. **Hybrid search** with Reciprocal Rank Fusion: `MUG-4` and "cozy gift for my mother" in one search box, and the unloaded model that made search return **nothing**

> 🔄 This lesson adds pgvector to **`ops/extensions.sql`** (section 2.3), **`migrations/028_product_embeddings.sql`** (section 10), and the API's **`src/embeddings.js`**, **`src/embed-worker.js`** and **`src/search.js`** with two routes (sections 3–9).
>
> 🧪 The lab runs in **Podman** with the `pgvector/pgvector:pg18` image (PostgreSQL 18.7, pgvector 1.0.0); every `podman` command works with `docker` too. The embedding model is `nomic-embed-text:v1.5` in **Ollama** 0.40 on the host, on a 12-core CPU with no GPU. Node.js 22.24, `pg` 8.23.1. The catalog is 20,000 lab products, all embedded for real; section 6.4 grows them to 200,000 vectors.

---

## 1. The ShopNest problem

Two requests from the product team:

1. **"Customers also viewed."** Every product page shows four other products. Today they're random products from the same category, and almost nobody clicks them. A teapot page should show other teapots, kettles and tea-related products, not a spice jar.
2. **The search log.** Lesson 16.2 fixed spelling (`cermaic mug` → `ceramic mug`). The searches that still return nothing aren't misspelled:

```sql
SELECT count(*) FROM shop.products, websearch_to_tsquery('english', 'cozy gift for my mother') q WHERE search_vec @@ q;
SELECT count(*) FROM shop.products, websearch_to_tsquery('english', 'something to keep tea hot') q WHERE search_vec @@ q;
```

```
 count
-------
     0

 count
-------
     0
```

Full-text search matches **words**. No product description contains "cozy", "mother" or "keep tea hot", although the catalog has warm wool throws and teapots that "keep tea hot through a long conversation". The customer described a **need**; the catalog describes **products**. Matching them needs the meaning of the text, not its words.

The usual answer is **embeddings**, and the usual first idea is a separate vector database. ShopNest doesn't want one: another system to keep in sync with `products`, to secure, back up and monitor, and its results would still need PostgreSQL's filters, prices and RLS. **pgvector** stores and searches embeddings inside PostgreSQL, next to the data they describe.

---

## 2. Lab setup

### 2.1 The embedding model

An **embedding model** turns a text into a fixed-length list of numbers. In production that's usually a hosted API (OpenAI, Voyage, Cohere, Google, …) or a model on your own GPU servers. The lab runs an open model locally with [Ollama](https://ollama.com), so nothing leaves the machine and nothing costs money. Install Ollama, then:

```bash
ollama pull nomic-embed-text:v1.5
curl -s localhost:11434/api/embed -d '{"model":"nomic-embed-text:v1.5","input":["search_document: A teapot with a strainer"]}' \
  | head -c 120; echo
```

```
{"model":"nomic-embed-text:v1.5","embeddings":[[0.018845774,0.0062824795,-0.19261084,-0.06351983,0.01677934,…
```

`nomic-embed-text` gives **768 numbers** per text (its "dimensions"), is 274 MB, English only, and Apache-licensed. Section 3.3 explains the `search_document:` prefix.

**Pin the version** (`:v1.5`, not `:latest`). Vectors from different models, or different versions of one model, can't be compared (section 5.4), so the model name is stored with every vector.

### 2.2 The database

```bash
mkdir -p lab163/api/src lab163/migrations && cd lab163
podman run -d --name lab163db -p 127.0.0.1:55163:5432 \
       -e POSTGRES_PASSWORD=postgres docker.io/pgvector/pgvector:pg18 \
       -c shared_buffers=512MB
```

The `pgvector/pgvector` image is `postgres:18` with pgvector installed. Two lab choices:

- **A published port on `127.0.0.1`, and Node on the host network** (`--network host`, section 2.5), unlike Lessons 16.1 and 16.2's lab networks. Ollama listens on the host's `127.0.0.1:11434`, and a container on a Podman network can't reach that address (`curl: (7) Failed to connect`). With the host network, both Ollama and the database are on `localhost`.
- **`shared_buffers = 512MB`.** An HNSW index is read at random and should stay in memory; section 6.3 shows what the default 128 MB did.

```sql
-- as postgres
CREATE ROLE shopnest_app  LOGIN PASSWORD 'app_pw';
CREATE ROLE shopnest_web  LOGIN PASSWORD 'web_pw';
CREATE ROLE shopnest_jobs LOGIN PASSWORD 'jobs_pw';
CREATE DATABASE shopnest_dev OWNER shopnest_app;
```

### 2.3 pgvector is not trusted

```sql
SELECT name, default_version FROM pg_available_extensions WHERE name = 'vector';
SELECT version, trusted, superuser FROM pg_available_extension_versions WHERE name = 'vector';
```

```
  name  | default_version
--------+-----------------
 vector | 1.0.0

 version | trusted | superuser
---------+---------+-----------
 1.0.0   | f       | t
```

The extension is called `vector` (the project is pgvector). Like PostGIS in Lesson 16.2, it isn't **trusted**, so the database owner can't install it:

```sql
-- as shopnest_app
CREATE EXTENSION vector SCHEMA extensions;
```

```
ERROR:  permission denied to create extension "vector"
HINT:  Must be superuser to create this extension.
```

It goes into `ops/extensions.sql`, next to PostGIS:

```sql
-- ops/extensions.sql: extensions that need a superuser (Lessons 16.2, 16.3). Run as postgres, once per database:
--   psql -U postgres -d shopnest_dev -v ON_ERROR_STOP=1 -f ops/extensions.sql
-- Trusted extensions (pg_trgm, unaccent, pgcrypto, btree_gist…) are created by the migrations instead.
CREATE SCHEMA IF NOT EXISTS extensions AUTHORIZATION shopnest_app;
CREATE EXTENSION IF NOT EXISTS postgis SCHEMA extensions;
CREATE EXTENSION IF NOT EXISTS vector  SCHEMA extensions;     -- pgvector (Lesson 16.3): not trusted
```

The lab image has no PostGIS, so run just the two statements it needs:

```bash
podman exec lab163db psql -U postgres -d shopnest_dev \
  -c "CREATE SCHEMA extensions AUTHORIZATION shopnest_app" -c "CREATE EXTENSION vector SCHEMA extensions"
```

On a managed service (RDS, Cloud SQL, Azure, …), pgvector is usually on the allowed list, but check **which version**: section 7.1 depends on it.

### 2.4 The catalog

Lesson 16.2's catalog had 1,800 different names and four descriptions. Embeddings need text with meaning, so this catalog describes what each product is **for**: 24 product types in 14 categories, with materials, colors and places, as `shopnest_app`:

```sql
-- lab163/catalog.sql: ShopNest's catalog with real descriptions (lab data), run as shopnest_app
SET search_path = shop, extensions, public;
ALTER DEFAULT PRIVILEGES FOR ROLE shopnest_app REVOKE EXECUTE ON ROUTINES FROM PUBLIC;   -- Lesson 13.1
CREATE SCHEMA shop;
CREATE TABLE shop.categories (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, slug text NOT NULL UNIQUE, name text NOT NULL);
CREATE TABLE shop.sellers (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, slug text NOT NULL UNIQUE, name text NOT NULL);
CREATE TABLE shop.products (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  seller_id bigint NOT NULL REFERENCES shop.sellers,
  category_id bigint NOT NULL REFERENCES shop.categories,
  sku text NOT NULL, name text NOT NULL, description text,
  price numeric(12,2) NOT NULL, stock integer NOT NULL DEFAULT 0,
  is_published boolean NOT NULL DEFAULT true, deleted_at timestamptz,
  search_vec tsvector GENERATED ALWAYS AS (                      -- Lesson 6.5, migration 010
      setweight(to_tsvector('english', coalesce(name, '')), 'A') ||
      setweight(to_tsvector('english', coalesce(description, '')), 'B') ||
      setweight(to_tsvector('simple',  coalesce(sku, '')), 'C')) STORED);
CREATE INDEX products_search_vec_gin_idx ON shop.products USING gin (search_vec);
CREATE INDEX products_category_id_idx ON shop.products (category_id);       -- Lesson 3.2
INSERT INTO shop.sellers (slug, name) SELECT 'seller-' || g, 'Seller ' || g FROM generate_series(1, 500) g;

-- 24 product types: what each is for, and the materials it's made of
CREATE TEMP TABLE kinds (k int, type text, category text, materials text[], uses text[]) ;
INSERT INTO kinds VALUES
 ( 0,'Throw','Home textiles','{Wool,Cotton,Jute,Silk}','{"A soft blanket to curl up with on the sofa on cold winter evenings.","A warm, heavy throw for the bed or an armchair."}'),
 ( 1,'Shawl','Clothing','{Wool,Silk,Cotton,Pashmina}','{"A warm shawl to wrap around your shoulders when the evening gets chilly.","A light, elegant shawl for weddings and festivals."}'),
 ( 2,'Cushion Cover','Home textiles','{Cotton,Jute,Silk,Linen}','{"A cushion cover that brightens up a sofa or a reading corner.","An embroidered cover for a 16-inch cushion."}'),
 ( 3,'Rug','Home textiles','{Jute,Wool,Cotton,Seagrass}','{"A floor rug for the living room, soft under bare feet.","A flat-woven rug for a hallway or the side of the bed."}'),
 ( 4,'Mug','Kitchen','{Ceramic,Stoneware,Enamel,Glass}','{"A large mug for your morning coffee or a cup of tea.","A sturdy mug that keeps hot drinks warm, dishwasher safe."}'),
 ( 5,'Teapot','Kitchen','{Ceramic,Stoneware,Cast Iron,Glass}','{"A teapot with a strainer that brews loose-leaf tea for four.","A teapot that keeps tea hot through a long conversation."}'),
 ( 6,'Kettle','Kitchen','{Brass,Steel,Copper,Enamel}','{"A stovetop kettle that boils water for tea and coffee.","A whistling kettle for the gas stove."}'),
 ( 7,'Vase','Decor','{Ceramic,Glass,Brass,Terracotta}','{"A vase for fresh flowers or a few dried stems.","A tall vase that makes a statement on a dining table."}'),
 ( 8,'Planter','Garden','{Terracotta,Ceramic,Cement,Bamboo}','{"A pot for houseplants, herbs or succulents, with a drainage hole.","A hanging planter for a balcony or a sunny window."}'),
 ( 9,'Table Lamp','Lighting','{Rattan,Brass,Ceramic,Bamboo}','{"A table lamp that gives a warm, soft light for reading in bed.","A bedside lamp with a woven shade that casts patterned shadows."}'),
 (10,'Scented Candle','Decor','{Soy Wax,Beeswax,Coconut Wax}','{"A scented candle with notes of sandalwood and jasmine, for a calm evening.","A relaxing candle that burns for forty hours."}'),
 (11,'Storage Basket','Storage','{Jute,Rattan,Seagrass,Bamboo}','{"A basket for laundry, toys or magazines that keeps a room tidy.","A lidded basket to hide clutter in a small apartment."}'),
 (12,'Serving Tray','Kitchen','{Teak,Mango Wood,Brass,Bamboo}','{"A tray to serve tea, snacks or breakfast in bed.","A serving tray with handles for carrying drinks to guests."}'),
 (13,'Dinner Plate','Tableware','{Ceramic,Stoneware,Enamel,Melamine}','{"A dinner plate for everyday meals, safe in the microwave.","A set of plates for family dinners and guests."}'),
 (14,'Salad Bowl','Tableware','{Teak,Mango Wood,Ceramic,Glass}','{"A large bowl for salads, fruit or rice.","A serving bowl for sharing food at the table."}'),
 (15,'Spice Jar','Kitchen','{Glass,Ceramic,Steel,Bamboo}','{"An airtight jar that keeps spices, tea leaves or coffee fresh.","A small jar set for organizing a spice rack."}'),
 (16,'Notebook','Stationery','{Handmade Paper,Leather,Jute}','{"A notebook of handmade paper for journaling, sketching or writing poems.","A pocket notebook for to-do lists and travel notes."}'),
 (17,'Tote Bag','Bags','{Jute,Cotton,Canvas,Leather}','{"A sturdy tote bag for groceries, books or a day at the beach.","A shoulder bag big enough for a laptop."}'),
 (18,'Wallet','Accessories','{Leather,Jute,Canvas}','{"A slim wallet for cards and cash that fits in a front pocket.","A bifold wallet with a coin pocket."}'),
 (19,'Earrings','Jewelry','{Silver,Brass,Terracotta,Beaded}','{"Lightweight earrings to wear every day or to a party.","Dangling earrings that go with a sari or a summer dress."}'),
 (20,'Wooden Toy','Kids','{Teak,Mango Wood,Bamboo,Neem Wood}','{"A wooden toy for toddlers, painted with safe, non-toxic colors.","A pull-along toy that helps young children learn to walk."}'),
 (21,'Soap Bar','Bath','{Neem,Turmeric,Coconut,Goat Milk}','{"A handmade soap bar, gentle on sensitive skin.","A natural soap that leaves your skin soft, with no artificial scent."}'),
 (22,'Wall Clock','Decor','{Teak,Brass,Bamboo,Ceramic}','{"A silent wall clock for the living room or the kitchen.","A round wall clock with large, easy-to-read numbers."}'),
 (23,'Wind Chime','Garden','{Bamboo,Brass,Ceramic,Shell}','{"A wind chime for a porch or balcony, with a soft, soothing sound.","A garden chime that rings gently in the breeze."}');

INSERT INTO shop.categories (slug, name)
SELECT DISTINCT lower(replace(category, ' ', '-')), category FROM kinds ORDER BY 2;

INSERT INTO shop.products (seller_id, category_id, sku, name, description, price, stock, is_published)
SELECT 1 + g % 500, c.id,
       upper(left(k.type, 3)) || '-' || g,
       st || ' ' || m || ' ' || k.type,
       k.uses[1 + abs(hashint4(g * 8 + 1)) % 2] || ' ' ||
       (ARRAY['Indigo','Mustard','Ivory','Charcoal','Terracotta','Sage green','Rose','Teal','Natural','Black','Saffron','Sky blue'])[1 + abs(hashint4(g * 8 + 2)) % 12] ||
       ', made by hand in ' ||
       (ARRAY['Dhaka','Sylhet','Rajshahi','Khulna','Chattogram','Bogura','Kushtia','Tangail'])[1 + abs(hashint4(g * 8 + 3)) % 8] || '. ' ||
       (ARRAY['Gift ready.','Fair trade.','Limited stock.','Ships in two days.'])[1 + abs(hashint4(g * 8 + 4)) % 4],
       round((3 + random() * 200)::numeric, 2), (random() * 50)::int,
       g % 20 <> 0                                                   -- 5% unpublished
FROM generate_series(1, 20000) g
JOIN kinds k ON k.k = g % 24
JOIN shop.categories c ON c.name = k.category
CROSS JOIN LATERAL (SELECT k.materials[1 + abs(hashint4(g * 8 + 5)) % cardinality(k.materials)] AS m,
                           (ARRAY['Hand-painted','Rustic','Glazed','Vintage','Minimal','Woven','Carved','Hammered','Speckled','Embroidered'])[1 + abs(hashint4(g * 8 + 6)) % 10] AS st) x
ORDER BY g;
ANALYZE shop.products;

-- Lesson 13.2's storefront policy and Lesson 13.1's grants
CREATE FUNCTION shop.current_seller_id() RETURNS bigint LANGUAGE sql STABLE PARALLEL SAFE
  RETURN nullif(current_setting('app.seller_id', true), '')::bigint;
ALTER TABLE shop.products ENABLE ROW LEVEL SECURITY;
CREATE POLICY products_storefront ON shop.products FOR SELECT TO shopnest_web
  USING (shop.current_seller_id() IS NULL AND is_published AND deleted_at IS NULL);
GRANT USAGE ON SCHEMA shop TO shopnest_web, shopnest_jobs;
GRANT USAGE ON SCHEMA extensions TO shopnest_web;
GRANT SELECT ON shop.products, shop.sellers, shop.categories TO shopnest_web;
GRANT EXECUTE ON FUNCTION shop.current_seller_id() TO shopnest_web;
```

```bash
podman exec -i -e PGPASSWORD=app_pw lab163db psql -h localhost -U shopnest_app -d shopnest_dev -q -v ON_ERROR_STOP=1 < catalog.sql
```

```sql
SELECT id, sku, name, description FROM shop.products ORDER BY id LIMIT 3;
```

```
 id |  sku  |              name              |                                            description
----+-------+--------------------------------+---------------------------------------------------------------------------------------------------
  1 | SHA-1 | Hammered Wool Shawl            | A warm shawl to wrap around your shoulders when the evening gets chilly. Teal, made by hand in …
  2 | CUS-2 | Embroidered Silk Cushion Cover | …
  3 | RUG-3 | Vintage Wool Rug               | …
```

20,000 products, 930 different names, 19,724 different name-and-description texts.

### 2.5 Node.js

As in Lesson 16.1, Node runs in a container, here on the host network:

```bash
cd api
podman run --rm -v "$PWD:/app:z" -w /app docker.io/library/node:22-alpine \
  sh -c 'npm init -y >/dev/null && npm pkg set type=module && npm install pg@8'
```

Every script below runs the same way, with its own role (`shopnest_jobs` for the worker, `shopnest_web` for the API):

```bash
podman run --rm --network host -v "$PWD:/app:z" -w /app \
  -e DATABASE_URL=postgres://shopnest_jobs:jobs_pw@localhost:55163/shopnest_dev \
  docker.io/library/node:22-alpine node src/embed-worker.js --once
```

---

## 3. Embeddings

### 3.1 Meaning as a position

An embedding model reads a text and places it at a point in a space with (here) 768 dimensions. It was trained so that texts with similar meaning end up **close together**: "keep tea hot" near "a teapot that keeps tea hot through a long conversation", and far from "a slim wallet for cards". Nobody can say what dimension 17 means; only distances between points are useful.

That gives two features with one operation, "find the nearest points":

| Feature | Query point | Nearest points |
|---|---|---|
| Similar products | A product's own vector | Other products |
| Semantic search | The vector of the customer's words | Products |

### 3.2 Distances

pgvector adds the `vector` type and four distance operators. With small vectors:

```sql
SET search_path = shop, extensions, public;
SELECT '[1,0]'::vector <-> '[0,1]' AS l2, '[1,0]'::vector <=> '[0,1]' AS cosine,
       '[1,0]'::vector <#> '[0,1]' AS neg_inner_product, '[1,0]'::vector <+> '[0,1]' AS l1;
SELECT '[3,4]'::vector <=> '[6,8]' AS cosine, '[3,4]'::vector <-> '[6,8]' AS l2,
       vector_norm('[3,4]'::vector) AS norm, l2_normalize('[3,4]'::vector) AS normalized;
```

```
         l2         | cosine | neg_inner_product | l1
--------------------+--------+-------------------+----
 1.4142135623730951 |      1 |                -0 |  2

 cosine | l2 | norm | normalized
--------+----+------+------------
      0 |  5 |    5 | [0.6,0.8]
```

| Operator | Distance | Index operator class |
|---|---|---|
| `<->` | Euclidean (L2): straight-line distance | `vector_l2_ops` |
| `<=>` | **Cosine**: 1 − cos(angle). 0 = same direction, 1 = unrelated, 2 = opposite | `vector_cosine_ops` |
| `<#>` | **Negative** inner product (negative so that smaller = closer, like the others) | `vector_ip_ops` |
| `<+>` | Manhattan (L1) | `vector_l1_ops` |

`[3,4]` and `[6,8]` point the same way: cosine distance 0, though they're 5 apart in L2. Cosine compares **direction**, and that's what text embedding models are trained for. ShopNest uses `<=>`.

Ollama's vectors are already **normalized** (length 1; measured over all 20,000: 0.9999993 to 1.0000008). For normalized vectors, cosine, inner product and L2 give the **same order**; `<#>` is slightly cheaper to compute. Cosine stays correct if a future model doesn't normalize, so ShopNest keeps it.

Two errors worth seeing once:

```sql
SELECT '[1,2,3]'::vector(3) <=> '[1,2]'::vector;
SELECT '[1,2]'::vector(3);
SELECT '[0,0,0]'::vector <=> '[1,2,3]';
```

```
ERROR:  different vector dimensions 3 and 2
ERROR:  expected 3 dimensions, not 2
 ?column?
----------
      NaN
```

A zero vector has no direction: its cosine distance is `NaN`, and an index skips it.

### 3.3 Documents and queries

Some models embed a stored text and a search query differently. `nomic-embed-text` expects a prefix: `search_document: ` for what you store, `search_query: ` for what users type. On this catalog the effect was small; the same product types came back, at different distances:

| Search (10 nearest) | With `search_query:` | Without it (as a document) |
|---|---|---|
| something to keep tea hot | Teapots (ceramic, glass, stoneware, cast iron), avg. distance 0.255 | Teapots, avg. 0.233 |
| cozy gift for my mother | Throws (cotton, jute, wool), 0.388 | Throws, 0.339 |
| gift for a 2 year old | Wooden toys, 0.359 | Wooden toys, 0.377 |
| plants for a small balcony | Planters, 0.291 | Planters, 0.278 |

Follow the model's documentation anyway: the prefixes are part of how it was trained, and on longer, messier texts they matter more. Other models have other rules (some need none; some take an `input_type` parameter). It belongs in one place in the code:

```js
// src/embeddings.js: turn text into vectors (Lesson 16.3)
// The model is part of the data: every stored vector records which model made it.
export const MODEL = 'nomic-embed-text:v1.5';      // 768 dimensions; pinned, never ':latest'
const URL = process.env.EMBED_URL ?? 'http://localhost:11434/api/embed';   // Ollama here; a hosted API in production

// nomic-embed-text expects a task prefix: documents and queries are embedded differently (section 3.3).
const PREFIX = { document: 'search_document: ', query: 'search_query: ' };

export async function embed(texts, kind, { timeoutMs = 30_000 } = {}) {
  const res = await fetch(URL, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ model: MODEL, input: texts.map((t) => PREFIX[kind] + t) }),
    signal: AbortSignal.timeout(timeoutMs),
  });
  if (!res.ok) throw new Error(`embedding API: ${res.status} ${await res.text()}`);
  const { embeddings } = await res.json();
  return embeddings;                                  // number[][], one per text, in order
}

// pgvector's text format is '[0.1,0.2,…]': exactly what JSON.stringify writes for an array of numbers.
export const toVector = (v) => JSON.stringify(v);
```

(A [`pgvector` npm package](https://github.com/pgvector/pgvector-node) also registers the types with `pg`; for sending vectors, `JSON.stringify` is all it takes.)

---

## 4. Storing embeddings

### 4.1 A table of its own

The vectors could be a column of `products`. ShopNest gives them their own table:

- **`products` rows change all day** (stock, at every checkout, Lesson 11.2). Every `UPDATE` writes a new row version (Lesson 11.1). A wide vector in the row is either copied each time or, if it's in TOAST, adds a lookup to every read (section 4.3).
- **The vector belongs to a model**, not to the product. Recording `model` and the `content_hash` of the text it was made from tells the worker exactly what's missing or stale (section 5).
- **Different readers.** The storefront never needs raw vectors; the worker never needs prices.

### 4.2 `vector` or `halfvec`

| Type | Per value | 768 dimensions | Max dimensions in an index |
|---|---|---|---|
| `vector(n)` | 4 bytes each (`real`) | **3,080 bytes** | 2,000 |
| `halfvec(n)` | 2 bytes each (half precision) | **1,544 bytes** | 4,000 |
| `bit(n)` | 1 bit each | 104 bytes | 64,000 |
| `sparsevec(n)` | only non-zero values | varies | 1,000 non-zeros |

```sql
SELECT pg_column_size(array_fill(0.5::real, ARRAY[768])::vector)  AS vector_768,
       pg_column_size(array_fill(0.5::real, ARRAY[768])::halfvec) AS halfvec_768;
```

```
 vector_768 | halfvec_768
------------+-------------
       3080 |        1544
```

Half precision keeps about 3 significant digits. Embedding models aren't that precise anyway; section 6.4 measures what it costs in search quality.

### 4.3 The 3 KB vector and TOAST

`vector(768)` is the obvious first choice, and the lab started with it. PostgreSQL moves values out of a row when the row is over about 2 KB (Lesson 11.7), so every 3,080-byte vector goes to the **TOAST** table. To see the effect (after section 5.3 has filled `product_embeddings`), copy the vectors into a `vector(768)` table:

```sql
CREATE TABLE lab.emb_vector AS SELECT product_id, embedding::vector(768) AS embedding FROM shop.product_embeddings;
VACUUM ANALYZE lab.emb_vector;
SELECT pg_size_pretty(pg_relation_size('lab.emb_vector')) AS heap, pg_size_pretty(pg_total_relation_size('lab.emb_vector')) AS total;
SELECT embedding::vector(768) AS teav FROM lab.queries WHERE q = 'something to keep tea hot' AND kind = 'query' \gset
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF) SELECT product_id FROM lab.emb_vector ORDER BY embedding <=> :'teav' LIMIT 5;
```

(`lab.queries` holds a few search phrases' vectors: section 6.1.)

```
  heap   | total
---------+-------
 1184 kB | 80 MB

 Limit (actual time=63.304..63.306 rows=5.00 loops=1)
   Buffers: shared hit=60152
   ->  Sort (actual time=63.297..63.298 rows=5.00 loops=1)
         Sort Key: ((embedding <=> '[…]'::vector))
         Sort Method: top-N heapsort  Memory: 25kB
         ->  Seq Scan on emb_vector (actual time=0.016..60.185 rows=20000.00 loops=1)
               Buffers: shared hit=60149
 Execution Time: 63.327 ms
```

A 1 MB table, and **60,152 buffers** read: for every row, a lookup in the TOAST table's index and three TOAST pages. Now keep the vectors in the row:

```sql
ALTER TABLE lab.emb_vector ALTER COLUMN embedding SET STORAGE PLAIN;
VACUUM FULL lab.emb_vector;
```

`SET STORAGE PLAIN` only affects new rows; existing rows move back in when the table is rewritten, here by `VACUUM FULL` (with Lesson 11.6's exclusive lock). A 3 KB vector still fits in an 8 KB page, two per page:

```
 heap  | total
-------+-------
 78 MB | 78 MB

 Limit (actual time=21.028..21.031 rows=5.00 loops=1)
   Buffers: shared read=10000
   ->  Sort …
         ->  Seq Scan on emb_vector (actual time=0.101..18.593 rows=20000.00 loops=1)
 Execution Time: 21.049 ms
```

**10,000 buffers, 14 ms** once cached (21 ms on this first, uncached run). The three layouts side by side:

| Layout, 20,000 vectors | Size | Exact search: buffers | Time |
|---|---|---|---|
| `vector(768)`, default (TOAST) | 1.2 MB heap + 79 MB TOAST | 60,152 | 62–63 ms |
| `vector(768) STORAGE PLAIN` | 78 MB heap | 10,000 | 14 ms |
| `halfvec(768) STORAGE PLAIN` (migration 028) | 39 MB heap | 5,000 | 10–12 ms |

`halfvec(768)` is small enough to stay in the row on its own; migration 028 still says `STORAGE PLAIN` (as the pgvector README recommends), so it stays there if the row ever grows. That's ShopNest's table:

```sql
CREATE TABLE shop.product_embeddings (
    product_id   bigint      PRIMARY KEY REFERENCES shop.products (id) ON DELETE CASCADE,
    model        text        NOT NULL,                  -- which model made the vector: never compare across models
    content_hash bytea       NOT NULL,                  -- sha256 of the embedded text: stale when the product's text changes
    embedding    extensions.halfvec(768) STORAGE PLAIN NOT NULL,   -- 1,544 bytes, never moved to TOAST
    embedded_at  timestamptz NOT NULL DEFAULT now()
);
```

(The full migration, with the index, grants and functions, is in section 10. Run it now to follow along.)

---

## 5. The embedding worker

### 5.1 What to embed, and when

```sql
-- What gets embedded: one definition, shared by the worker and its staleness check.
CREATE FUNCTION shop.embedding_input(p_name text, p_description text) RETURNS text
LANGUAGE sql IMMUTABLE PARALLEL SAFE
RETURN p_name || '. ' || coalesce(p_description, '');
```

A product needs a (new) vector when it has none, when its vector came from another model, or when its text changed since. The `content_hash` answers the last one without a trigger: compare the stored hash with `sha256()` (core since PostgreSQL 11, Lesson 16.2) of the current text.

### 5.2 `src/embed-worker.js`

```js
// src/embed-worker.js: keep shop.product_embeddings up to date (Lesson 16.3). Runs as shopnest_jobs.
//   node src/embed-worker.js          poll every minute
//   node src/embed-worker.js --once   embed everything that's missing or stale, then exit
import pg from 'pg';
import { MODEL, embed, toVector } from './embeddings.js';

const pool = new pg.Pool({ connectionString: process.env.DATABASE_URL, application_name: 'embed-worker', max: 2 });
const BATCH = 64;

// Products with no vector, a vector from another model, or a vector of text that has changed since.
const TODO = `
  SELECT p.id, shop.embedding_input(p.name, p.description) AS input
  FROM   shop.products p
  LEFT   JOIN shop.product_embeddings e ON e.product_id = p.id
  WHERE  p.deleted_at IS NULL
  AND   (e.product_id IS NULL
         OR e.model <> $1
         OR e.content_hash <> sha256(convert_to(shop.embedding_input(p.name, p.description), 'UTF8')))
  ORDER  BY p.id
  LIMIT  $2`;

// The hash is of the text that was embedded. If the product changed while we were calling the API,
// the stored hash won't match the new text, and the next pass embeds it again.
const SAVE = `
  INSERT INTO shop.product_embeddings AS e (product_id, model, content_hash, embedding)
  SELECT u.id, $1, sha256(convert_to(u.input, 'UTF8')), u.vec::extensions.halfvec
  FROM   unnest($2::bigint[], $3::text[], $4::text[]) AS u(id, input, vec)
  JOIN   shop.products p ON p.id = u.id                  -- skip products deleted meanwhile
  ON CONFLICT (product_id) DO UPDATE
     SET model = excluded.model, content_hash = excluded.content_hash,
         embedding = excluded.embedding, embedded_at = now()`;

async function runOnce() {
  let total = 0;
  const started = Date.now();
  for (;;) {
    const { rows } = await pool.query(TODO, [MODEL, BATCH]);     // no transaction open while...
    if (rows.length === 0) break;
    const vectors = await embed(rows.map((r) => r.input), 'document');   // ...we wait for the API
    await pool.query(SAVE, [MODEL, rows.map((r) => r.id), rows.map((r) => r.input), vectors.map(toVector)]);
    total += rows.length;
    if (total % 1024 === 0) console.log(`${total} embedded, ${(total / ((Date.now() - started) / 1000)).toFixed(1)}/s`);
  }
  return total;
}

const once = process.argv.includes('--once');
do {
  const n = await runOnce();
  if (n) console.log(`embedded ${n} products`);
  if (!once) await new Promise((r) => setTimeout(r, 60_000));
} while (!once);
await pool.end();
```

The design choices:

- **No transaction across the API call.** An embedding call takes from 20 ms to seconds, and a hosted API can hang or rate-limit. Holding `BEGIN … FOR UPDATE` across it would leave a connection `idle in transaction`, holding locks, the condition Lesson 15.3 alerts on. Here each query is its own short transaction; the work between them holds nothing.
- **Correct without locks.** If a product changes while its vector is being computed, the saved hash is the hash of the *old* text, so the next pass sees a mismatch and redoes it. Two workers running at once would only waste work, never store a wrong vector for current text.
- **Batches of 64.** One API call per 64 products; one `INSERT … SELECT FROM unnest(…)` per batch instead of 64 statements.
- **Deleted meanwhile:** the `JOIN shop.products` drops them instead of failing the whole batch on the foreign key.

`shopnest_jobs` reads every product (Lesson 13.2's pattern: its own policy, not `BYPASSRLS`) and writes vectors. Because of Lesson 13.1's default privileges, it also needs `EXECUTE` on `embedding_input`:

```sql
GRANT SELECT ON shop.products TO shopnest_jobs;
CREATE POLICY products_jobs ON shop.products FOR SELECT TO shopnest_jobs USING (true);
GRANT SELECT, INSERT, UPDATE ON shop.product_embeddings TO shopnest_jobs;
GRANT USAGE ON SCHEMA extensions TO shopnest_jobs;
GRANT EXECUTE ON FUNCTION shop.embedding_input(text, text) TO shopnest_jobs;
```

(Forgetting the last line: `permission denied for function embedding_input` on the first batch. Forgetting the schema grant from 13.1: `permission denied for schema shop`.)

### 5.3 Running it

```bash
time podman run --rm --network host -v "$PWD:/app:z" -w /app \
  -e DATABASE_URL=postgres://shopnest_jobs:jobs_pw@localhost:55163/shopnest_dev \
  docker.io/library/node:22-alpine node src/embed-worker.js --once
```

```
1024 embedded, 23.7/s
2048 embedded, 23.7/s
…
19456 embedded, 23.9/s
embedded 20000 products
… 13:56.73 total
```

**14 minutes** for 20,000 products, about 24 a second, all of it spent in the model on a CPU (a GPU or a hosted API is much faster; a hosted API charges per token instead). The database part is negligible. Plan for it anyway: **re-embedding the whole catalog** (a new model, a changed `embedding_input`) costs the same again.

Run it a second time, then change one product:

```
… 0.411 total
```

```sql
UPDATE shop.products SET description = description || ' Now with a matching tea cozy.' WHERE id = 5;
```

```
embedded 1 products
```

The staleness check over all 20,000 products took **34–57 ms** (a merge join of the two primary keys, plus 20,000 `sha256()` calls): fine once a minute. Lesson 16.4 replaces the polling with a notification when a product changes.

### 5.4 One model per comparison

What if a query vector comes from a different model? The lab embedded "something to keep tea hot" with a second model, `embeddinggemma` (also 768 dimensions; `ollama pull embeddinggemma`, 620 MB, then the same `/api/embed` call with `"model":"embeddinggemma"`), stored it in `lab.queries` with `kind = 'other-model'`, and searched the `nomic-embed-text` vectors with both:

```
    kind     |         model         |             name              | distance
-------------+-----------------------+-------------------------------+----------
 other-model | embeddinggemma        | Vintage Bamboo Serving Tray   |    0.965
 other-model | embeddinggemma        | Vintage Bamboo Serving Tray   |    0.966
 query       | nomic-embed-text:v1.5 | Hand-painted Stoneware Teapot |    0.249
 query       | nomic-embed-text:v1.5 | Hand-painted Glass Teapot     |    0.252
```

**No error.** Same dimensions, so pgvector compares them, and the result is meaningless: two models' spaces have nothing in common. The only symptom is the distance, around 0.97 ("unrelated") instead of 0.25. With different dimensions you'd at least get `different vector dimensions`.

So:

- The **query** must be embedded by exactly the model that made the stored vectors. `MODEL` is defined once, in `src/embeddings.js`, for both.
- **Changing the model** means re-embedding everything. The worker does that automatically (`e.model <> $1`), but for 14 minutes (or hours, at real size) the table holds two models' vectors, and searches compare across them. For a real model change, build the new vectors **beside** the old ones (a second table or column, its own index), switch the API to it in one deploy, then drop the old one.

---

## 6. Searching

### 6.1 Exact search

psql can't call the embedding model. A small lab script stores a few search phrases' vectors in a table, `lab.queries`, so that psql can use them:

```js
// src/embed-queries.js (lab only): store the vectors of a few search phrases, so psql can use them.
//   node src/embed-queries.js "cozy gift for my mother" "something to keep tea hot" …
import pg from 'pg';
import { MODEL, embed, toVector } from './embeddings.js';

const db = new pg.Client({ connectionString: process.env.DATABASE_URL });
await db.connect();
await db.query(`CREATE SCHEMA IF NOT EXISTS lab;
  CREATE TABLE IF NOT EXISTS lab.queries (q text, kind text, model text, embedding extensions.halfvec(768), PRIMARY KEY (q, kind))`);
const phrases = process.argv.slice(2);
for (const kind of ['query', 'document']) {           // 'document': the same phrase without the query prefix (section 3.3)
  const vectors = await embed(phrases, kind);
  for (const [i, q] of phrases.entries())
    await db.query(`INSERT INTO lab.queries VALUES ($1, $2, $3, $4) ON CONFLICT (q, kind) DO UPDATE SET embedding = excluded.embedding`,
                   [q, kind, MODEL, toVector(vectors[i])]);
}
console.log(`stored ${phrases.length} queries`);
await db.end();
```

```bash
podman run --rm --network host -v "$PWD:/app:z" -w /app \
  -e DATABASE_URL=postgres://shopnest_app:app_pw@localhost:55163/shopnest_dev \
  docker.io/library/node:22-alpine node src/embed-queries.js \
  "cozy gift for my mother" "something to keep tea hot" "plants for a small balcony" "cermaic mug" \
  "MUG-4" "gift for a 2 year old" "present for a coffee lover" "ceramic mug" "toddler"
```

psql's `\gset` copies a query's result into a variable, `:'tea'` below. Migration 028 already created the index of section 6.2; to see exact search first, switch index scans off for the session:

```sql
SET search_path = shop, extensions, public;
SET enable_indexscan = off;                    -- exact search, for now
SELECT embedding AS tea FROM lab.queries WHERE q = 'something to keep tea hot' AND kind = 'query' \gset
SELECT p.name, round((e.embedding <=> :'tea')::numeric, 3) AS distance
FROM   shop.product_embeddings e JOIN shop.products p ON p.id = e.product_id
ORDER  BY e.embedding <=> :'tea'
LIMIT  5;
```

```
             name              | distance
-------------------------------+----------
 Hand-painted Stoneware Teapot |    0.249
 Hand-painted Glass Teapot     |    0.252
 Hand-painted Glass Teapot     |    0.254
 Hand-painted Glass Teapot     |    0.256
 Hand-painted Ceramic Teapot   |    0.256
```

**"Nearest first, the top 5"**: `ORDER BY distance LIMIT k` is the shape of every vector query. Without an index, PostgreSQL computes all 20,000 distances and keeps the 5 smallest (`top-N heapsort`):

```
 Limit (actual time=12.039..12.041 rows=5.00 loops=1)
   Buffers: shared hit=5000
   ->  Sort (actual time=12.038..12.039 rows=5.00 loops=1)
         Sort Key: ((embedding <=> '[…]'::halfvec))
         Sort Method: top-N heapsort  Memory: 25kB
         Buffers: shared hit=5000
         ->  Seq Scan on product_embeddings (actual time=0.006..9.956 rows=20000.00 loops=1)
               Buffers: shared hit=5000
 Execution Time: 12.056 ms
```

(Plans in this lesson show the query vector as `'[…]'`; the real output prints all 768 numbers.)

11 ms is fine for 20,000 products. It grows linearly: 200,000 vectors took **329 ms**, with two parallel workers (section 6.4).

### 6.2 HNSW

An **HNSW** index (Hierarchical Navigable Small World) is a graph: every vector is linked to its nearest neighbours (up to `m` = 16 links per layer), with a few sparse upper layers for long jumps. A search starts at the top, walks greedily toward the query point, drops a layer, and repeats; at the bottom it keeps a list of the `hnsw.ef_search` best candidates (default 40) while it explores.

It is **approximate**. A greedy walk can miss a close vector that isn't linked from the path it took. In exchange it reads a few hundred vectors instead of all of them. Migration 028 creates it, for cosine distance:

```sql
CREATE INDEX product_embeddings_hnsw ON shop.product_embeddings USING hnsw (embedding extensions.halfvec_cosine_ops);
```

The **operator class must match the operator**: `halfvec_cosine_ops` serves `<=>` and nothing else. With L2 distance, the same query ignores the index without a word:

```sql
RESET enable_indexscan;
EXPLAIN (COSTS OFF) SELECT product_id FROM shop.product_embeddings ORDER BY embedding <=> :'tea' LIMIT 5;
EXPLAIN (COSTS OFF) SELECT product_id FROM shop.product_embeddings ORDER BY embedding <-> :'tea' LIMIT 5;
```

```
 Limit
   ->  Index Scan using product_embeddings_hnsw on product_embeddings
         Order By: (embedding <=> '[…]'::halfvec)

 Limit
   ->  Sort
         Sort Key: ((embedding <-> '[…]'::halfvec))
         ->  Seq Scan on product_embeddings
```

The migration built the index on an empty table and the worker filled it. To see a build on a full table, drop it and create it again, first with Lesson 15.1's default `maintenance_work_mem` of 64 MB:

```sql
DROP INDEX shop.product_embeddings_hnsw;
SET maintenance_work_mem = '64MB';
CREATE INDEX product_embeddings_hnsw ON shop.product_embeddings USING hnsw (embedding extensions.halfvec_cosine_ops);
```

```
CREATE INDEX
Time: 2050.157 ms (00:02.050)
```

2 seconds, 39 MB. The graph is built in memory; 20,000 half-precision vectors fit in 64 MB. When the graph doesn't fit, building continues on disk, much slower. With 16 MB:

```
NOTICE:  hnsw graph no longer fits into maintenance_work_mem after 7448 tuples
DETAIL:  Building will take significantly more time.
HINT:  Increase maintenance_work_mem to speed up builds.
CREATE INDEX
Time: 14027.634 ms (00:14.028)
```

**7× slower.** At ShopNest's real size (200,000 vectors, section 6.4) the default 64 MB is far too small. Raise `maintenance_work_mem` in the session that builds the index (`SET maintenance_work_mem = '1GB'`), not globally: each autovacuum worker may use that much too (Lesson 15.1).

The same search with the index:

```
 Limit (actual time=0.562..0.570 rows=5.00 loops=1)
   Buffers: shared hit=559
   ->  Index Scan using product_embeddings_hnsw on product_embeddings (actual time=0.561..0.568 rows=5.00 loops=1)
         Order By: (embedding <=> '[…]'::halfvec)
         Index Searches: 1
         Buffers: shared hit=559
 Execution Time: 0.584 ms
```

**0.6 ms instead of 11**, reading 559 buffers instead of 5,000, with the same five teapots. The index needs `ORDER BY <distance operator> … LIMIT`, ascending, and nothing else. Wrapping the distance (`ORDER BY 1 - (e.embedding <=> :'tea') DESC`, "similarity, highest first") turns it into an expression the index can't serve: back to a full scan.

### 6.3 Recall: how approximate?

**Recall@10**: of the true 10 nearest products, how many did the index return? To measure it, take 200 products' own vectors as queries ("similar to this product"), get the exact top 10 with the index switched off, then compare with the index's answers at several `ef_search` values:

```sql
CREATE TABLE lab.rq AS SELECT product_id AS qid, embedding FROM shop.product_embeddings ORDER BY hashint4(product_id::int) LIMIT 200;
SET enable_indexscan = off;                              -- exact search
CREATE TABLE lab.exact AS
SELECT rq.qid, n.product_id, n.d FROM lab.rq CROSS JOIN LATERAL (
       SELECT product_id, embedding <=> rq.embedding AS d FROM shop.product_embeddings
       WHERE product_id <> rq.qid ORDER BY embedding <=> rq.embedding LIMIT 10) n;
RESET enable_indexscan;
-- then the same query with the index, at ef_search = 10, 20, 40, 100, 200, counting the matches.
-- A result counts if it's as close as the true 10th neighbour: identical texts have identical vectors.
```

A function runs the comparison for one `ef_search` value:

```sql
CREATE FUNCTION lab.recall(p_ef int) RETURNS TABLE (ef int, recall_at_10 numeric, ms_per_query numeric)
LANGUAGE plpgsql AS $$
DECLARE t0 timestamptz; hits bigint;
BEGIN
  PERFORM set_config('hnsw.ef_search', p_ef::text, true);
  t0 := clock_timestamp();
  CREATE TEMP TABLE approx ON COMMIT DROP AS
    SELECT rq.qid, n.product_id, n.d FROM lab.rq CROSS JOIN LATERAL (
           SELECT product_id, embedding <=> rq.embedding AS d FROM shop.product_embeddings
           WHERE product_id <> rq.qid ORDER BY embedding <=> rq.embedding LIMIT 10) n;
  ms_per_query := round(extract(epoch FROM clock_timestamp() - t0) * 1000 / 200, 2);
  SELECT count(*) INTO hits FROM approx a
  JOIN  (SELECT qid, max(d) AS d10 FROM lab.exact GROUP BY qid) x USING (qid)
  WHERE  a.d <= x.d10 + 1e-6;
  ef := p_ef; recall_at_10 := round(hits / 2000.0, 3);
  DROP TABLE approx;
  RETURN NEXT;
END $$;
SELECT * FROM lab.recall(40);       -- once to warm the cache, then for each value
```

Results:

| `hnsw.ef_search` | Recall@10 | Time per query |
|---|---|---|
| 10 | 0.971 | 0.43 ms |
| 20 | 0.977 | 0.44 ms |
| **40** (default) | 0.982 | 0.52 ms |
| 100 | 0.997 | 0.74 ms |
| 200 | 0.997 | 1.04 ms |

At the default, about 1 result in 55 is not one of the true 10 nearest; it's usually the 11th or 12th, nearly as similar. For a recommendation box that's invisible. ShopNest's functions use `ef_search = 100` anyway: 0.997 for a fraction of a millisecond more.

Two more things this measurement showed:

- **Recall changes between builds.** HNSW places vectors on layers at random, and a parallel build inserts in a different order each time. At 200,000 vectors (section 6.4), two builds of the *same* index scored **0.978** and **0.999** at `ef_search = 40`. Measure recall on your own data, and again after a rebuild; the pgvector README suggests the same method (`SET LOCAL enable_indexscan = off` for the exact answer).
- **The index must be in memory.** HNSW reads pages in random order. With the default `shared_buffers` of 128 MB, an index and table of 155 MB together, and a host under memory pressure, the same 0.6 ms query sometimes took **56–110 ms**, waiting for pages. With `shared_buffers = 512MB` and `pg_prewarm` (a contrib extension that loads a table or index into the cache, for example after a restart; a superuser installs it), those spikes disappeared.

### 6.4 At 200,000 vectors

ShopNest has 200,000 products. Embedding them would take the lab's CPU two and a half hours, so the lab **copied each real vector nine times with small random noise** (each copy about 0.07 from its original, like a close variant) into a 200,000-row table, `lab.big`. Lab data: real enough for timing and recall, not for judging search quality.

| 200,000 × 768 | Result |
|---|---|
| Table (`vector`, `STORAGE PLAIN`) | 786 MB |
| Exact search | **329 ms** (two parallel workers) |
| HNSW build, `maintenance_work_mem = 64MB` | **2 min 2 s**, `NOTICE: hnsw graph no longer fits into maintenance_work_mem after 16761 tuples` |
| HNSW build, `maintenance_work_mem = 1GB` | **55 s** |
| HNSW index on `vector` | **780 MB** |
| HNSW index on `halfvec` | **390 MB**, built in **23 s** |

And recall@10 (100 query vectors, exact answers from a sequential scan at 543 ms each):

| Index, 200,000 vectors | `ef_search` 40 | 100 | 200 |
|---|---|---|---|
| `vector`, first build | 0.978, 1.6 ms | 0.988, 6.4 ms | 0.998, 7.7 ms |
| `vector`, rebuilt | 0.999, 1.2 ms | 0.999, 3.5 ms | |
| `halfvec` | 0.998, 1.6 ms | 0.998, 2.1 ms | 0.998, 2.8 ms |

**Half precision lost nothing measurable** and halved what must stay in memory (the time differences at 100 and 200 are mostly cache misses: the 780 MB `vector` index didn't fit in 512 MB of `shared_buffers`; the 390 MB one did). That's why migration 028 stores `halfvec`. The first query of a run, with a cold cache, took **37 ms**, not 1.6: size memory for the index.

### 6.5 IVFFlat

pgvector's other index type, **IVFFlat**, splits the vectors into `lists` clusters (k-means, computed when the index is built) and at query time searches only the `ivfflat.probes` nearest clusters. On the same 200,000 vectors, with `lists = 200` (rows ÷ 1,000, the README's suggestion up to a million rows):

| | HNSW (`vector`) | IVFFlat, `lists = 200` |
|---|---|---|
| Build (1 GB `maintenance_work_mem`) | 55 s | **13.6 s** |
| Size | 780 MB | 782 MB |
| Recall@10, 1 probe (the default before pgvector 1.0) | | **0.944** |
| Recall@10, 14 probes (1.0's default: √`lists`) | 0.999 at `ef_search` 40 | 1.000 |
| Time per query | **1.2 ms** | 12 ms |

IVFFlat builds 4× faster and is 10× slower to query. (The README also says it uses less memory than HNSW; here the two indexes came out the same size.) Its clusters are fixed at build time: built on an empty or small table, they don't describe the data that arrives later, and recall falls until a `REINDEX`. HNSW can be created empty and grows correctly with every insert. For ShopNest, whose catalog changes every day, **HNSW**.

---

## 7. Filters

### 7.1 Two results instead of ten

"Gifts for a 2-year-old, under $20":

```sql
SELECT embedding AS toy FROM lab.queries WHERE q = 'gift for a 2 year old' AND kind = 'query' \gset
SET hnsw.iterative_scan = off;                 -- how pgvector behaved before 1.0
SELECT p.name, p.price FROM shop.product_embeddings e JOIN shop.products p ON p.id = e.product_id
WHERE  p.price < 20 ORDER BY e.embedding <=> :'toy' LIMIT 10;
```

```
             name             | price
------------------------------+-------
 Hand-painted Teak Wooden Toy | 16.02
 Carved Neem Wood Wooden Toy  | 10.19
```

**2 products for a `LIMIT 10`**, although the catalog has 59 wooden toys under $20. The index returned its `ef_search` (40) nearest vectors, almost all of them toys over $20; the filter removed them; the scan ended. Nothing in the plan says "incomplete".

pgvector 0.8 added **iterative index scans**: when the filter leaves too few rows, the scan continues where it stopped. pgvector **1.0 turns them on by default** (`hnsw.iterative_scan = strict_order`):

```sql
SET hnsw.iterative_scan = strict_order;        -- the 1.0 default
-- and the same SELECT again
```

```
               name               | price
----------------------------------+-------
 Hand-painted Teak Wooden Toy     | 16.02
 Carved Neem Wood Wooden Toy      | 10.19
 Rustic Teak Wooden Toy           | 19.93
 Speckled Teak Wooden Toy         |  4.92
 Carved Teak Wooden Toy           | 10.37
 Rustic Neem Wood Wooden Toy      | 15.59
 Embroidered Teak Wooden Toy      |  6.94
 Rustic Neem Wood Wooden Toy      |  5.72
 Rustic Neem Wood Wooden Toy      |  5.19
 Embroidered Neem Wood Wooden Toy |  9.24
```

```
 Limit (actual time=0.264..1.190 rows=10.00 loops=1)
   ->  Nested Loop (actual time=0.264..1.188 rows=10.00 loops=1)
         ->  Index Scan using product_embeddings_hnsw on product_embeddings e (actual time=0.248..0.873 rows=166.00 loops=1)
               Order By: (embedding <=> '[…]'::halfvec)
         ->  Index Scan using products_pkey on products p (actual time=0.002..0.002 rows=0.06 loops=166)
               Index Cond: (id = e.product_id)
               Filter: (price < '20'::numeric)
               Rows Removed by Filter: 1
 Execution Time: 1.206 ms
```

Ten toys; the index walked 166 vectors to find them. The scan stops when it has enough rows or after `hnsw.max_scan_tuples` (20,000) vectors; past that, it returns fewer rows than asked, silently, as before.

Check which behaviour you have: on pgvector 0.8, or on a database where someone followed the 1.0 upgrade notes and set `ALTER DATABASE … SET hnsw.iterative_scan = off`, the bug above is back. ShopNest's search functions set it themselves (`SET hnsw.iterative_scan = strict_order`), so they don't depend on either.

### 7.2 A filter the planner misjudges

"Something to keep tea hot", only in **Kids** (833 products, 4%):

```sql
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
SELECT p.name FROM shop.product_embeddings e JOIN shop.products p ON p.id = e.product_id
WHERE  p.category_id = (SELECT id FROM shop.categories WHERE slug = 'kids')
ORDER  BY e.embedding <=> :'tea' LIMIT 10;
```

```
 Limit (actual time=32.144..33.311 rows=10.00 loops=1)
   Buffers: shared hit=34493
   ->  Nested Loop (actual time=32.143..33.307 rows=10.00 loops=1)
         ->  Index Scan using product_embeddings_hnsw on product_embeddings e (actual time=0.974..25.307 rows=4989.00 loops=1)
               Order By: (embedding <=> '[…]'::halfvec)
         ->  Index Scan using products_pkey on products p (actual time=0.001..0.001 rows=0.00 loops=4989)
               Index Cond: (id = e.product_id)
               Filter: (category_id = (InitPlan 1).col1)
               Rows Removed by Filter: 1
 Execution Time: 33.435 ms
```

The planner assumed Kids products are spread evenly through the vector space, so about one in 24 of the nearest vectors would pass. But no toy is near "keep tea hot": the index walked **4,989 vectors**, nearest-first, before it found 10 toys. 33 ms, 3× slower than no index at all, and not even the right toys: its nearest was at distance 0.389, where the exact answer below starts at 0.368.

When the filter is **selective** and has nothing to do with the query's meaning, filter first and compute the exact distances of what's left. A `MATERIALIZED` CTE (Lesson 5.1) keeps the planner from turning it back into an index scan:

```sql
WITH candidates AS MATERIALIZED (
    SELECT e.product_id, e.embedding <=> :'tea' AS distance
    FROM   shop.products p JOIN shop.product_embeddings e ON e.product_id = p.id
    WHERE  p.category_id = (SELECT id FROM shop.categories WHERE slug = 'kids'))
SELECT p.name, round(c.distance::numeric, 3) AS distance
FROM   candidates c JOIN shop.products p ON p.id = c.product_id
ORDER  BY c.distance LIMIT 3;
```

```
          name          | distance
------------------------+----------
 Glazed Teak Wooden Toy |    0.368
 Glazed Teak Wooden Toy |    0.372
 Glazed Teak Wooden Toy |    0.376
Time: 7.462 ms
```

7.5 ms through Lesson 3.2's `products_category_id_idx`, and exact. At 200,000 vectors: HNSW **54 ms** (19,873 vectors visited, just under the 20,000 limit), filter-first **17 ms**. With `hnsw.max_scan_tuples` lowered to 2,000 to see the limit, the HNSW query returned **2 rows** for `LIMIT 10`.

The planner gets it right when it *knows* the filter is selective: "Kids under $10" (estimated 262 rows at 200,000) used the B-tree and an exact sort on its own, 8 ms. Other tools from the pgvector README, for filters used on every query: a **partial index** per value (`… USING hnsw (…) WHERE category_id = 7`), or **partitioning** by the filter column (Lesson 12.1), each partition with its own index.

### 7.3 A distance limit: 83 ms

"Almost identical products" (for a duplicate-listing check): product 5's neighbours closer than 0.04. Only 5 exist:

```sql
SELECT embedding AS p5 FROM shop.product_embeddings WHERE product_id = 5 \gset
SELECT product_id FROM shop.product_embeddings
WHERE  product_id <> 5 AND embedding <=> :'p5' < 0.04
ORDER  BY embedding <=> :'p5' LIMIT 10;
```

```
 Limit (actual time=0.480..83.054 rows=5.00 loops=1)
   Buffers: shared hit=59221
   ->  Index Scan using product_embeddings_hnsw on product_embeddings (actual time=0.479..83.051 rows=5.00 loops=1)
         Order By: (embedding <=> '[…]'::halfvec)
         Filter: ((product_id <> 5) AND ((embedding <=> '[…]'::halfvec) < '0.04'::double precision))
         Rows Removed by Filter: 19605
 Execution Time: 83.318 ms
```

**83 ms**, 7× slower than no index at all. The query asks for 10 rows and only 5 pass the `WHERE`, so the iterative scan keeps looking for a 6th: through **the entire index** (19,605 vectors removed by the filter). This is the regression the pgvector 1.0 upgrade notes warn about. The fix from those notes: the `LIMIT` inside a `MATERIALIZED` CTE, the distance limit outside it:

```sql
WITH nearest AS MATERIALIZED (
    SELECT product_id, embedding <=> :'p5' AS distance
    FROM   shop.product_embeddings WHERE product_id <> 5
    ORDER  BY distance LIMIT 10)
SELECT product_id, round(distance::numeric, 3) AS distance FROM nearest WHERE distance < 0.04;
```

```
 product_id | distance
------------+----------
       1013 |    0.019
       3509 |    0.029
        317 |    0.035
       9245 |    0.036
        437 |    0.038
Time: 0.645 ms
```

`shop.similar_products` (section 8.3) has exactly this shape, with `p_max_distance`.

---

## 8. Through the storefront's RLS

### 8.1 95 products instead of 19,000

The storefront runs as `shopnest_web`, through Lesson 13.2's `products_storefront` policy. With a (temporary) grant on the vectors, the same "gift for a 2 year old" search:

```sql
-- as postgres: GRANT SELECT ON shop.product_embeddings TO shopnest_web;   (only for this test)
SET ROLE shopnest_web;
EXPLAIN SELECT p.name, p.price FROM shop.product_embeddings e JOIN shop.products p ON p.id = e.product_id
ORDER BY e.embedding <=> :'toy' LIMIT 10;
```

```
 Limit  (cost=2163.27..2163.29 rows=10 width=39)
   ->  Sort  (cost=2163.27..2163.50 rows=95 width=39)
         Sort Key: ((e.embedding <=> '[…]'::halfvec))
         ->  Nested Loop  (cost=0.29..2161.21 rows=95 width=39)
               ->  Seq Scan on products p  (cost=0.00..1544.00 rows=95 width=39)
                     Filter: (is_published AND (deleted_at IS NULL) AND ((NULLIF(current_setting('app.seller_id'::text, true), ''::text))::bigint IS NULL))
               ->  Index Scan using product_embeddings_pkey on product_embeddings e  (cost=0.29..6.49 rows=1 width=1552)
                     Index Cond: (product_id = p.id)
```

**No HNSW.** Look at `rows=95` on the products scan. The policy's condition `shop.current_seller_id() IS NULL` doesn't depend on the row, but inside a policy PostgreSQL evaluates it row by row, and it can't estimate a function's result, so it uses its default guess for `IS NULL`: 0.5%. It expects **95 visible products** (19,000 × 0.005); for 95 rows, computing every distance and sorting looks cheaper than an index. In fact all 19,000 are visible: 41 ms.

Written as a plain `WHERE` by the table owner, the same condition becomes a `One-Time Filter` (checked once, not per row), the estimate is 19,000, and the plan uses HNSW. This is a different problem from Lesson 16.2's (where non-leakproof `WHERE` operators couldn't reach the index); `ORDER BY … <=>` isn't a filter, so leakproofness doesn't apply. But the fix is the same.

### 8.2 The vectors aren't for the storefront

With that grant, `shopnest_web` could also read the vectors of unpublished products:

```
 visible_products | visible_vectors
------------------+-----------------
            19000 |           20000
```

An embedding is a compressed description of its text, and models exist that reconstruct a fair part of the text from it. Treat vectors with the privacy of the text they came from: a vector of a customer's address or a support message is that customer's personal data. ShopNest's storefront gets **no grant** on `product_embeddings` at all, only two functions.

### 8.3 `SECURITY DEFINER` functions

Lesson 16.2's pattern: the function runs as its owner (no RLS, correct estimates, the index), and applies the storefront policy's rules **itself**:

```sql
-- "Similar products" on a product page.
CREATE FUNCTION shop.similar_products(p_product_id bigint, p_limit integer DEFAULT 8,
                                      p_max_distance double precision DEFAULT 0.3)
RETURNS TABLE (id bigint, sku text, name text, price numeric, distance double precision)
LANGUAGE sql STABLE SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
SET hnsw.ef_search = 100                       -- recall over speed: section 6.3
SET hnsw.iterative_scan = strict_order         -- don't depend on the database default: section 7.1
BEGIN ATOMIC
    WITH nearest AS MATERIALIZED (             -- the distance limit goes outside: section 7.3
        SELECT e.product_id,
               e.embedding OPERATOR(extensions.<=>) (
                   SELECT me.embedding FROM shop.product_embeddings me JOIN shop.products mp ON mp.id = me.product_id
                   WHERE  me.product_id = p_product_id AND mp.is_published AND mp.deleted_at IS NULL) AS distance
        FROM   shop.product_embeddings e JOIN shop.products p ON p.id = e.product_id
        WHERE  e.product_id <> p_product_id
        AND    p.is_published AND p.deleted_at IS NULL                 -- the storefront policy, enforced here
        ORDER  BY distance
        LIMIT  least(p_limit, 50))
    SELECT p.id, p.sku, p.name, p.price, n.distance
    FROM   nearest n JOIN shop.products p ON p.id = n.product_id
    WHERE  n.distance < p_max_distance
    ORDER  BY n.distance;
END;
```

- **`SET hnsw.ef_search` and `hnsw.iterative_scan` on the function**: each call gets them, and nothing leaks into the caller's session (unlike a `SET` through PgBouncer, Lesson 15.2).
- **`OPERATOR(extensions.<=>)`**: with `search_path = pg_catalog, pg_temp`, pgvector's operator must be schema-qualified, as `extensions.similarity` was in 16.2.
- **The product's own vector in a scalar subquery**, not a join: the index needs the query vector as a single value before the scan starts. Written as a join (`FROM (SELECT embedding … WHERE product_id = 5) me, shop.product_embeddings e … ORDER BY e.embedding <=> me.embedding`), the plan was a sequential scan and a sort, 16.6 ms; as a scalar subquery (an `InitPlan`), the HNSW index, 0.5 ms. An unpublished or deleted product returns no row, so it has no "similar products" and leaks nothing.
- **`p_max_distance`**: four unrelated products are worse than none. Products further than 0.3 aren't "similar" (the teapot-for-a-toy distances in section 7.2 were 0.37 and up).

Creating it, the migration first failed:

```
ERROR:  permission denied to set parameter "hnsw.ef_search"
```

`hnsw.ef_search` is defined by pgvector's library, which a session loads the first time it uses a vector. Before that, the name is unknown, and only a superuser may attach an unknown parameter to a function. Using any vector first loads the library; migration 028's first statement is:

```sql
SELECT '[1]'::extensions.vector IS NOT NULL AS pgvector_loaded;
```

As `shopnest_web`:

```sql
SELECT * FROM shop.similar_products(5, 5);
```

```
  id  |   sku    |           name            | price  |       distance
------+----------+---------------------------+--------+----------------------
 1013 | TEA-1013 | Hand-painted Glass Teapot | 177.05 |  0.01941006185550942
 3509 | TEA-3509 | Hand-painted Glass Teapot | 170.83 |  0.02873904927372406
  317 | TEA-317  | Hand-painted Glass Teapot |  21.28 |  0.03541649282106096
 9245 | TEA-9245 | Hand-painted Glass Teapot | 181.63 |  0.03618015547138831
  437 | TEA-437  | Hand-painted Glass Teapot |  98.87 | 0.037609776744555345
Time: 1.220 ms
```

1.2–2.2 ms. (The first call in a session takes longer: it plans the function and loads pgvector.)

---

## 9. Hybrid search

### 9.1 Words and meaning

Each search method fails where the other works:

| Search | Full-text (Lesson 6.5) | Vectors |
|---|---|---|
| `MUG-4` (a SKU) | **Product 4**, Rustic Stoneware Mug | Glass mugs: "MUG" something, nothing about 4 |
| `cozy gift for my mother` | 0 results | Wool and cotton throws |
| `something to keep tea hot` | 0 results | Teapots |
| `pashmina shawl` | 189 results, exact words | Pashmina shawls |

Vectors know meaning and nothing about identifiers, codes or exact names. Full-text search is the opposite. ShopNest's search box runs **both** and merges the two ranked lists.

### 9.2 Reciprocal Rank Fusion

The two scores can't be added: `ts_rank` and cosine distance are on unrelated scales. **Reciprocal Rank Fusion** (RRF) ignores the scores and uses only the **positions**: each product gets `1 / (60 + rank)` from each list it appears in, and the sums decide the order. A product first in one list gets 1/61; one that is 5th in both gets 2/65, and wins. The constant 60 (from the original paper) keeps one list's first place from dominating everything.

```sql
-- Search: full-text for words and SKUs (Lesson 6.5), vectors for meaning, fused by rank (RRF).
-- p_embedding: the query's vector, from the same model as the stored ones. NULL = full-text only.
CREATE FUNCTION shop.hybrid_search(p_query text, p_embedding extensions.halfvec, p_limit integer DEFAULT 20)
RETURNS TABLE (id bigint, sku text, name text, price numeric, fts_rank bigint, vector_rank bigint, score numeric)
LANGUAGE sql STABLE SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
SET hnsw.ef_search = 100
SET hnsw.iterative_scan = strict_order
BEGIN ATOMIC
    WITH fts AS (
        SELECT p.id, row_number() OVER (ORDER BY ts_rank(p.search_vec, q) DESC, p.id) AS r
        FROM   shop.products p, websearch_to_tsquery('english', left(p_query, 200)) AS q
        WHERE  p.search_vec @@ q AND p.is_published AND p.deleted_at IS NULL
        ORDER  BY r LIMIT 50),
    nearest AS (
        SELECT e.product_id AS id, e.embedding OPERATOR(extensions.<=>) p_embedding AS distance
        FROM   shop.product_embeddings e JOIN shop.products p ON p.id = e.product_id
        WHERE  p_embedding IS NOT NULL AND p.is_published AND p.deleted_at IS NULL
        ORDER  BY distance LIMIT 50),
    vec AS (SELECT nearest.id, row_number() OVER (ORDER BY distance) AS r FROM nearest)
    SELECT p.id, p.sku, p.name, p.price, f.r, v.r,
           round(coalesce(1.0 / (60 + f.r), 0) + coalesce(1.0 / (60 + v.r), 0), 5) AS score
    FROM   fts f FULL JOIN vec v ON v.id = f.id
    JOIN   shop.products p ON p.id = coalesce(f.id, v.id)
    ORDER  BY score DESC, p.id
    LIMIT  least(p_limit, 100);
END;
```

Each side contributes its top 50; the `FULL JOIN` keeps products found by only one side. As `shopnest_web`:

```sql
SELECT name, fts_rank, vector_rank, score FROM shop.hybrid_search('MUG-4', :'sku', 4);
SELECT name, fts_rank, vector_rank, score FROM shop.hybrid_search('cozy gift for my mother', :'mom', 3);
```

```
         name         | fts_rank | vector_rank |  score
----------------------+----------+-------------+---------
 Rustic Stoneware Mug |        1 |             | 0.01639
 Minimal Glass Mug    |          |           1 | 0.01639
 Hammered Glass Mug   |          |           2 | 0.01613
 Hammered Glass Mug   |          |           3 | 0.01587
Time: 2.095 ms

         name         | fts_rank | vector_rank |  score
----------------------+----------+-------------+---------
 Vintage Cotton Throw |          |           1 | 0.01639
 Minimal Cotton Throw |          |           2 | 0.01613
 Minimal Cotton Throw |          |           3 | 0.01587
Time: 2.062 ms
```

Product 4 (full-text rank 1) and the nearest mug (vector rank 1) **tie** at 1/61; the `p.id` in `ORDER BY` puts product 4 first. Similar mugs follow; the gift search comes entirely from the vectors. 2–5 ms in the database. (If an exact SKU match must always win, check for it before RRF: a one-row lookup on `sku`.)

### 9.3 `src/search.js`

```js
// src/search.js (Lesson 16.3): hybrid search and "similar products"
import { withTransaction } from './db.js';
import { embed, toVector } from './embeddings.js';

// Embed the query BEFORE taking a connection: the pool shouldn't wait on the embedding API.
// If the API is slow or down, search still works: full-text only (p_embedding = NULL).
async function queryVector(text) {
  try {
    const [v] = await embed([text], 'query', { timeoutMs: 300 });
    return toVector(v);
  } catch (err) {
    console.warn('embedding unavailable, full-text only:', err.message);
    return null;
  }
}

export async function searchProducts(text, limit = 20) {
  const vector = await queryVector(text);
  return withTransaction({}, async (db) => {
    const { rows } = await db.query(
      'SELECT id, sku, name, price, fts_rank, vector_rank FROM shop.hybrid_search($1, $2::extensions.halfvec, $3)',
      [text, vector, limit]);
    return { semantic: vector !== null, results: rows };
  });
}

export function similarProducts(productId, limit = 8) {
  return withTransaction({}, async (db) => {
    const { rows } = await db.query('SELECT id, sku, name, price FROM shop.similar_products($1, $2)', [productId, limit]);
    return rows;
  });
}
```

Timed end to end, as `shopnest_web`, with a lab script:

```js
// src/try-search.js (lab only): time a few searches end to end
import { searchProducts } from './search.js';
import { embed } from './embeddings.js';
import { pool } from './db.js';
for (const q of ['something to keep tea hot', 'something to keep tea hot', 'cozy gift for my mother', 'MUG-4', 'toddler']) {
  let t = performance.now(); await embed([q], 'query'); const te = performance.now() - t;
  t = performance.now(); const r = await searchProducts(q, 5); const ts = performance.now() - t;
  console.log(`${q.padEnd(28)} embed ${te.toFixed(0).padStart(4)} ms | search total ${ts.toFixed(0).padStart(4)} ms | ` +
              `semantic=${r.semantic} | ${r.results.slice(0, 3).map((x) => x.name).join(', ')}`);
}
await pool.end();
```

(`src/db.js` is Lesson 16.1's, with `pool` and `withTransaction`.)

```
something to keep tea hot    embed   77 ms | search total   56 ms | semantic=true | Hand-painted Stoneware Teapot, Hand-painted Glass Teapot, …
something to keep tea hot    embed   23 ms | search total   26 ms | semantic=true | Hand-painted Stoneware Teapot, Hand-painted Glass Teapot, …
cozy gift for my mother      embed   23 ms | search total   26 ms | semantic=true | Vintage Cotton Throw, Minimal Cotton Throw, …
MUG-4                        embed   20 ms | search total   24 ms | semantic=true | Rustic Stoneware Mug, Minimal Glass Mug, Hammered Glass Mug
toddler                      embed   20 ms | search total   24 ms | semantic=true | Minimal Teak Wooden Toy, Carved Teak Wooden Toy, …
```

The query's embedding (**20–23 ms**) costs far more than the database (2–5 ms). And with the embedding API unreachable (the same search, run with `-e EMBED_URL=http://localhost:11999/api/embed`):

```
embedding unavailable, full-text only: fetch failed
68 ms {"semantic":false,"results":[{"id":4,"sku":"MUG-4","name":"Rustic Stoneware Mug","price":"160.09","fts_rank":1,"vector_rank":null}]}
```

Search degrades to Lesson 6.5's full-text search instead of failing.

### 9.4 The model that wasn't there

Ollama unloads a model after 5 idle minutes. The first search after that:

```
embedding unavailable, full-text only: The operation was aborted due to timeout
334 ms semantic=false
292 ms semantic=true Vintage Cotton Throw, Minimal Cotton Throw, Minimal Cotton Throw
28 ms semantic=true Vintage Cotton Throw, Minimal Cotton Throw, Minimal Cotton Throw
```

Loading the model took longer than the 300 ms timeout, so the first customer got the full-text fallback, and for "cozy gift for my mother" full-text finds **nothing**: an empty page, from a search that works perfectly a second later. The fallback hides an outage only for queries that full-text can answer.

- Keep the model loaded: `OLLAMA_KEEP_ALIVE=-1` for a self-hosted Ollama, or a warm-up request at API startup and every few minutes.
- Hosted embedding APIs have the same shape of problem: cold starts, rate limits (`429`), slow minutes. Measure the embedding call's latency and error rate separately from the database's (Lesson 15.3's dashboards).
- Show a fallback result for what it is ("showing keyword matches") rather than an empty page.

Two routes in Lesson 16.1's `src/server.js`:

```js
import { searchProducts, similarProducts } from './search.js';

app.get('/search', async (req, res) => {
  const q = String(req.query.q ?? '').trim();
  if (!q) return res.status(400).json({ error: 'q is required' });
  res.json(await searchProducts(q, 20));
});

app.get('/products/:id/similar', async (req, res) => {
  res.json(await similarProducts(Number(req.params.id), 4));
});
```

---

## 10. `migrations/028_product_embeddings.sql`

```sql
-- migrations/028_product_embeddings.sql
-- Vector search: "similar products" and hybrid search (Lesson 16.3). Run as shopnest_app.
-- Needs pgvector: ops/extensions.sql, as a superuser, first.

-- Load pgvector's library in this session. The functions below SET hnsw.* parameters, and a role
-- that isn't a superuser can't SET a parameter the library hasn't defined yet (section 8.3).
SELECT '[1]'::extensions.vector IS NOT NULL AS pgvector_loaded;

-- What gets embedded: one definition, shared by the worker and its staleness check.
CREATE FUNCTION shop.embedding_input(p_name text, p_description text) RETURNS text
LANGUAGE sql IMMUTABLE PARALLEL SAFE
RETURN p_name || '. ' || coalesce(p_description, '');

CREATE TABLE shop.product_embeddings (
    product_id   bigint      PRIMARY KEY REFERENCES shop.products (id) ON DELETE CASCADE,
    model        text        NOT NULL,                  -- which model made the vector: never compare across models
    content_hash bytea       NOT NULL,                  -- sha256 of the embedded text: stale when the product's text changes
    embedding    extensions.halfvec(768) STORAGE PLAIN NOT NULL,   -- 1,544 bytes, never moved to TOAST (section 4.3)
    embedded_at  timestamptz NOT NULL DEFAULT now()
);
-- Cosine distance (<=>), the distance the model was trained for. Built empty; it grows as the worker inserts.
CREATE INDEX product_embeddings_hnsw ON shop.product_embeddings USING hnsw (embedding extensions.halfvec_cosine_ops);

-- The embedding worker (shopnest_jobs) reads every product's text and writes vectors.
GRANT SELECT ON shop.products TO shopnest_jobs;
CREATE POLICY products_jobs ON shop.products FOR SELECT TO shopnest_jobs USING (true);    -- Lesson 13.2's pattern
GRANT SELECT, INSERT, UPDATE ON shop.product_embeddings TO shopnest_jobs;
GRANT USAGE ON SCHEMA extensions TO shopnest_jobs;
GRANT EXECUTE ON FUNCTION shop.embedding_input(text, text) TO shopnest_jobs;
-- shopnest_web gets no grant on product_embeddings: the storefront uses the two functions below.

-- "Similar products" on a product page.
-- SECURITY DEFINER: through the RLS policy the planner misjudges the row count and skips the
-- HNSW index (section 8.1), so the function applies the storefront policy's rules itself.
CREATE FUNCTION shop.similar_products(p_product_id bigint, p_limit integer DEFAULT 8,
                                      p_max_distance double precision DEFAULT 0.3)
RETURNS TABLE (id bigint, sku text, name text, price numeric, distance double precision)
LANGUAGE sql STABLE SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
SET hnsw.ef_search = 100                       -- recall over speed: section 6.3
SET hnsw.iterative_scan = strict_order         -- don't depend on the database default: section 7.1
BEGIN ATOMIC
    WITH nearest AS MATERIALIZED (             -- the distance limit goes outside: section 7.3
        SELECT e.product_id,
               e.embedding OPERATOR(extensions.<=>) (
                   SELECT me.embedding FROM shop.product_embeddings me JOIN shop.products mp ON mp.id = me.product_id
                   WHERE  me.product_id = p_product_id AND mp.is_published AND mp.deleted_at IS NULL) AS distance
        FROM   shop.product_embeddings e JOIN shop.products p ON p.id = e.product_id
        WHERE  e.product_id <> p_product_id
        AND    p.is_published AND p.deleted_at IS NULL                 -- the storefront policy, enforced here
        ORDER  BY distance
        LIMIT  least(p_limit, 50))
    SELECT p.id, p.sku, p.name, p.price, n.distance
    FROM   nearest n JOIN shop.products p ON p.id = n.product_id
    WHERE  n.distance < p_max_distance
    ORDER  BY n.distance;
END;

-- Search: full-text for words and SKUs (Lesson 6.5), vectors for meaning, fused by rank (RRF, section 9).
-- p_embedding: the query's vector, from the same model as the stored ones. NULL = full-text only.
CREATE FUNCTION shop.hybrid_search(p_query text, p_embedding extensions.halfvec, p_limit integer DEFAULT 20)
RETURNS TABLE (id bigint, sku text, name text, price numeric, fts_rank bigint, vector_rank bigint, score numeric)
LANGUAGE sql STABLE SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
SET hnsw.ef_search = 100
SET hnsw.iterative_scan = strict_order
BEGIN ATOMIC
    WITH fts AS (
        SELECT p.id, row_number() OVER (ORDER BY ts_rank(p.search_vec, q) DESC, p.id) AS r
        FROM   shop.products p, websearch_to_tsquery('english', left(p_query, 200)) AS q
        WHERE  p.search_vec @@ q AND p.is_published AND p.deleted_at IS NULL
        ORDER  BY r LIMIT 50),
    nearest AS (
        SELECT e.product_id AS id, e.embedding OPERATOR(extensions.<=>) p_embedding AS distance
        FROM   shop.product_embeddings e JOIN shop.products p ON p.id = e.product_id
        WHERE  p_embedding IS NOT NULL AND p.is_published AND p.deleted_at IS NULL
        ORDER  BY distance LIMIT 50),
    vec AS (SELECT nearest.id, row_number() OVER (ORDER BY distance) AS r FROM nearest)
    SELECT p.id, p.sku, p.name, p.price, f.r, v.r,
           round(coalesce(1.0 / (60 + f.r), 0) + coalesce(1.0 / (60 + v.r), 0), 5) AS score
    FROM   fts f FULL JOIN vec v ON v.id = f.id
    JOIN   shop.products p ON p.id = coalesce(f.id, v.id)
    ORDER  BY score DESC, p.id
    LIMIT  least(p_limit, 100);
END;

REVOKE ALL ON FUNCTION shop.similar_products(bigint, integer, double precision),
                       shop.hybrid_search(text, extensions.halfvec, integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION shop.similar_products(bigint, integer, double precision),
                          shop.hybrid_search(text, extensions.halfvec, integer) TO shopnest_web;
```

```bash
podman exec -i -e PGPASSWORD=app_pw lab163db psql -h localhost -U shopnest_app -d shopnest_dev -v ON_ERROR_STOP=1 < migrations/028_product_embeddings.sql
```

- **The index is created on the empty table** and grows with every insert. For ShopNest's normal flow (a few new products an hour, embedded by the worker) that's right. For a bulk load (a model change, re-embedding 200,000 products into a new table), insert first and build the index after, with a large `maintenance_work_mem` and `CREATE INDEX CONCURRENTLY` (section 6.4: 55 s instead of 2 minutes, and writes keep working).
- **No grant for `shopnest_web`** on the table; `EXECUTE` on the two functions only. With Lesson 13.1's default privileges, nobody else can call them.
- `shop.embedding_input` is `IMMUTABLE`: the worker and its staleness check must agree on the text, byte for byte.

### 10.1 Clean up the lab

```bash
podman rm -f -v lab163db
ollama rm nomic-embed-text:v1.5      # if you don't need the model any more
```

---

## 11. Living with vectors

- **Memory.** HNSW wants its index in RAM: plan about 2 KB per `halfvec(768)` vector (390 MB at 200,000), plus the table if you search it exactly. Watch the index's cache hit ratio like any other (Lesson 15.3).
- **Writes.** Every insert into an HNSW index searches the graph to link the new vector: far slower than a B-tree insert, and it writes WAL. For a worker limited by the embedding model, it doesn't matter; for bulk loads, build the index afterwards.
- **`VACUUM`.** Deleting and updating vectors leaves dead graph nodes that `VACUUM` must unlink, which is slow on HNSW. The README's advice for big cleanups: `REINDEX INDEX CONCURRENTLY` first, then `VACUUM`. pgvector 1.0 reports vacuum progress with `SET client_min_messages = DEBUG`.
- **Backups and replicas.** Vectors are ordinary data: `pg_dump` (Lesson 14.1) includes them (`CREATE EXTENSION vector` in the dump needs pgvector **available** on the restore server), and streaming replicas (14.3) replay the index's WAL: every server of the Patroni cluster (14.5) needs the pgvector package. Re-creating vectors instead of restoring them costs the 14 minutes (or the API bill) again.
- **Upgrades.** `ALTER EXTENSION vector UPDATE` after installing a new package (Lesson 15.4). Read the upgrade notes: 1.0 changed two defaults (iterative scans, IVFFlat probes) that change query results.
- **Monitoring quality.** Speed shows on dashboards; quality doesn't. Re-run the recall measurement after big catalog changes and index rebuilds, and track what customers click after a semantic search.

---

## 12. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Query and stored vectors from different models | Nonsense results, **no error**, distances near 1 | One `MODEL` constant; store the model per vector; switch models beside the old vectors |
| `:latest` model tag | Vectors change after an upgrade nobody noticed | Pin the version (`nomic-embed-text:v1.5`) |
| Ignoring the model's prefixes or input types | Weaker results | Follow the model card; keep it in `embeddings.js` |
| `vector(768)` with default storage | 3 KB values in TOAST: exact search 4× slower (60,152 buffers) | `halfvec`, or `STORAGE PLAIN` (then `VACUUM FULL` for existing rows) |
| Holding a transaction while calling the embedding API | `idle in transaction`, locks held for seconds | Read, call the API, write: three short steps; a hash detects races |
| Index operator class doesn't match the query's operator | Sequential scan, no error | `halfvec_cosine_ops` ↔ `<=>`, `_l2_ops` ↔ `<->`, `_ip_ops` ↔ `<#>` |
| `ORDER BY 1 - distance DESC` | Sequential scan | `ORDER BY embedding <=> $1` (ascending distance) |
| Building HNSW with 64 MB `maintenance_work_mem` | `hnsw graph no longer fits`; 2 min instead of 55 s | Raise it for the building session |
| Assuming the index returns the true nearest | Silent recall loss (0.978 in one build) | Measure recall against exact search; raise `ef_search` |
| Filtered search with iterative scans off (pgvector < 1.0, or set off) | 2 results for `LIMIT 10` | `hnsw.iterative_scan = strict_order`, set in the function |
| A selective filter unrelated to the query, through HNSW | Thousands of vectors visited, slow, may hit `max_scan_tuples` and return fewer rows | Filter first in a `MATERIALIZED` CTE; partial indexes or partitions |
| `WHERE distance < x ORDER BY distance LIMIT n` | The whole index scanned (83 ms) | `LIMIT` in a `MATERIALIZED` CTE, distance limit outside |
| Vector search through an RLS policy | Planner expects 95 rows of 19,000, skips HNSW | `SECURITY DEFINER` function applying the policy's rules |
| Function with `SET hnsw.*` created by a non-superuser | `permission denied to set parameter "hnsw.ef_search"` | Use a vector first in the session (`SELECT '[1]'::extensions.vector`) |
| Granting the storefront the raw vectors | Vectors of unpublished products readable | No grant; functions only |
| Vector search alone in the search box | SKUs and exact names not found | Hybrid search with RRF |
| Embedding model unloaded, short timeout | First search after idle returns nothing | Keep the model loaded; warm-up; show fallback results as such |
| HNSW index larger than memory | Same query 1 ms or 110 ms | `halfvec`, enough `shared_buffers`/RAM, `pg_prewarm` |

---

## 13. Exercises

**Q1.** Add a category filter to search: `shop.hybrid_search(p_query, p_embedding, p_limit, p_category_id bigint DEFAULT NULL)`. Use section 7.2's lesson: how should the vector part look when `p_category_id` is given, and when it's `NULL`?

**Q2.** The product team wants "similar products" to show **at most one product per name** (the box showed five "Hand-painted Glass Teapot"s from different sellers). Change `shop.similar_products` to do that without returning fewer products than asked for when more exist.

**Q3.** A seller edits 5,000 product descriptions at once with a CSV import. What does the worker do, how long does it take, and what do searches return in the meantime? What would you change if the edited products must be searchable by their new text within a minute?

**Q4.** ShopNest wants to switch to a better model with **1,024 dimensions**. Write the steps, from the first migration to dropping the old vectors, so that search keeps working throughout and never compares vectors from two models.

**Q5.** Customers' support messages should be searchable by meaning for the support team ("customer says the parcel arrived broken"). What changes compared with product search: privacy, RLS, who may read the vectors, and what happens when a customer asks for their data to be deleted?

**Q6.** `similar_products` uses `p_max_distance = 0.3`. How would you choose that number from data instead of guessing? Write a query that helps.

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** Two shapes, chosen in the function (PL/pgSQL with an `IF`, or two `UNION ALL` branches guarded by `p_category_id IS NULL` / `IS NOT NULL`):

```sql
-- p_category_id IS NULL: the index, as now
nearest AS (SELECT e.product_id AS id, e.embedding OPERATOR(extensions.<=>) p_embedding AS distance
            FROM shop.product_embeddings e JOIN shop.products p ON p.id = e.product_id
            WHERE p_embedding IS NOT NULL AND p.is_published AND p.deleted_at IS NULL
            ORDER BY distance LIMIT 50)
-- p_category_id given: filter first (products_category_id_idx), exact distances, no HNSW
nearest AS (SELECT id, distance FROM (
              SELECT e.product_id AS id, e.embedding OPERATOR(extensions.<=>) p_embedding AS distance
              FROM shop.products p JOIN shop.product_embeddings e ON e.product_id = p.id
              WHERE p.category_id = p_category_id AND p.is_published AND p.deleted_at IS NULL
              OFFSET 0) c                          -- OFFSET 0: like MATERIALIZED, keeps it a separate step
            ORDER BY distance LIMIT 50)
```

The largest category (Kitchen) has 4,168 products: exact distances over 4,168 `halfvec`s take a few milliseconds and are always correct. The full-text side just gets `AND p.category_id = p_category_id`. If one day a category has 100,000 products, measure again: that's where a partial HNSW index for that category would pay off.

**A2.** Ask the index for more than needed, then keep the nearest per name:

```sql
WITH nearest AS MATERIALIZED (
    SELECT e.product_id, e.embedding OPERATOR(extensions.<=>) (SELECT …) AS distance
    FROM … ORDER BY distance LIMIT least(p_limit * 10, 200)),
one_per_name AS (
    SELECT DISTINCT ON (p.name) p.id, p.sku, p.name, p.price, n.distance
    FROM nearest n JOIN shop.products p ON p.id = n.product_id
    WHERE n.distance < p_max_distance
    ORDER BY p.name, n.distance)
SELECT * FROM one_per_name ORDER BY distance LIMIT p_limit;
```

`DISTINCT ON` keeps the first row per name in its `ORDER BY`, the nearest one; the outer query restores distance order. The factor 10 is a judgement: if many of the nearest share a name, 10 × `p_limit` candidates still leave enough distinct names. With iterative scans this costs a few hundred more vectors, still about a millisecond.

**A3.** The worker's next pass finds 5,000 hashes that don't match and embeds them, 64 at a time: at 24/s, **about 3.5 minutes**. Meanwhile those products keep their **old** vectors: semantic search finds them by their old descriptions, full-text search (a generated column) by the new ones, and hybrid search mixes both. Nothing breaks; results lag. For "within a minute": run more embedding capacity (a GPU, a hosted API with higher throughput, or several workers on disjoint `id % n` ranges, which the hash design allows), and start the worker immediately instead of on its next minute: Lesson 16.4's `LISTEN/NOTIFY`.

**A4.**

1. Migration: `CREATE TABLE shop.product_embeddings_v2 (…, embedding extensions.halfvec(1024) STORAGE PLAIN NOT NULL, …)`, no index yet. Grants for `shopnest_jobs`.
2. Deploy a second worker with `MODEL = 'new-model:v1'`, writing to `_v2`. The old worker keeps `product_embeddings` current. Two full embedding runs' worth of cost, but nobody waits.
3. When `_v2` is complete: `SET maintenance_work_mem = '2GB'; CREATE INDEX CONCURRENTLY … ON shop.product_embeddings_v2 USING hnsw (embedding extensions.halfvec_cosine_ops);`
4. Measure recall and search quality on `_v2` (section 6.3) before switching.
5. Migration: new versions of `similar_products` and `hybrid_search` (`p_embedding extensions.halfvec` is still the type; the dimensions change) reading `_v2`. Deploy the API with the new `MODEL` **in the same release**: the query must be embedded by the model the function searches. A deploy where some API servers embed with the old model and the function reads the new table would compare across models; switching the function and the API's `MODEL` together (or versioning the function name, `hybrid_search_v2`) avoids it.
6. Stop the old worker; drop `product_embeddings`; rename `_v2` if you like.

**A5.**

- **Privacy:** the vectors are personal data, like the messages (section 8.2). Same retention, same access rules, same deletion.
- **RLS:** a `support_message_embeddings` table with RLS matching the messages' policy, or (better for performance, section 8.1) no grants and a `SECURITY DEFINER` search function, executable only by the support tool's role, that applies the same rules as the messages' policy (which agent may see which customers).
- **Deletion:** `ON DELETE CASCADE` from the message (or the customer) removes the vector row. HNSW nodes are removed from the graph by `VACUUM`; until then the dead entry stays in the index file, invisible to queries. Backups keep it until they expire, like the message itself (Lesson 14.1's retention).
- **Hosted embedding API:** the message text is sent to a third party. That needs a data-processing agreement, or a self-hosted model like this lab's.

**A6.** Look at the distribution of nearest-neighbour distances, and at what's at each distance:

```sql
SELECT width_bucket(n.d, 0, 0.5, 10) AS bucket, round(min(n.d)::numeric, 2) AS from_d, count(*),
       (array_agg(p.name || ' → ' || q.name))[1:2] AS examples
FROM   lab.rq r
CROSS  JOIN LATERAL (SELECT product_id, embedding <=> r.embedding AS d FROM shop.product_embeddings
                     WHERE product_id <> r.qid ORDER BY embedding <=> r.embedding LIMIT 20) n
JOIN   shop.products p ON p.id = r.qid JOIN shop.products q ON q.id = n.product_id
GROUP  BY 1 ORDER BY 1;
```

Read the examples per bucket: where pairs stop looking "similar" to a person (a teapot next to a spice jar), that's the limit. Then check it against behaviour: log which similar products customers click, and the distances of clicked versus ignored ones. The limit belongs to the model: a new model needs a new measurement.

</details>

---

## Summary

- An **embedding** places a text in a 768-dimension space where **distance means similarity**. `nomic-embed-text:v1.5` in Ollama embedded the 20,000 lab products in **14 minutes** on a CPU. Pin the model; the query and the stored vectors must come from **the same model**: a different 768-dimension model returned a serving tray for "keep tea hot", with no error.
- **pgvector** (not trusted: `ops/extensions.sql`) adds `vector`, `halfvec` and distance operators; ShopNest uses cosine (`<=>`). A `vector(768)` is 3 KB and went to **TOAST**: exact search read 60,152 buffers (63 ms) instead of 10,000 (14 ms). Migration 028 stores **`halfvec(768) STORAGE PLAIN`**: 1.5 KB, inline.
- The **embedding worker** keeps `product_embeddings` current with a `model` and a `content_hash`, without a transaction open during the API call. Lesson 13.1's privileges needed explicit grants for `shopnest_jobs`.
- **HNSW**: 11 ms exact → 0.6 ms, recall@10 0.982 at the default `ef_search` and 0.997 at 100. At 200,000 vectors: 329 ms exact; the build took 2 minutes with 64 MB of `maintenance_work_mem` and 55 s with 1 GB; `halfvec` halved the index (390 MB) with no measurable recall loss. Recall differed between two builds (0.978 / 0.999): measure it. IVFFlat built faster and queried 10× slower.
- **Filters**: without iterative scans, `LIMIT 10` returned **2**; pgvector 1.0's default fixes it. A selective filter unrelated to the query made HNSW walk thousands of vectors: **filter first**, exactly. A distance limit with `LIMIT` scanned the whole index (**83 ms**); a `MATERIALIZED` CTE took **0.65 ms**.
- Through **RLS** the planner expected **95 rows instead of 19,000** and skipped the index. **`shop.similar_products`** and **`shop.hybrid_search`** are `SECURITY DEFINER` functions that apply the storefront policy themselves, set `ef_search` and iterative scans per call, and need pgvector loaded before `CREATE FUNCTION … SET hnsw.*`.
- **Hybrid search** fuses full-text and vector rankings with RRF: `MUG-4` finds product 4, "cozy gift for my mother" finds throws. The query's embedding (~20 ms) costs more than the database (~3 ms). Without the embedding model it falls back to full-text, which, for an **unloaded model**, meant an empty page for a meaning-only search.

**Next:** [Lesson 16.4: LISTEN/NOTIFY & Queues](4_listen_notify_queues.md). The embedding worker checks for changed products once a minute, and the order-notification emails from Lesson 11.3 are polled the same way. PostgreSQL can tell a waiting process the moment something changes: `LISTEN`, `NOTIFY`, and what they do and don't guarantee.
