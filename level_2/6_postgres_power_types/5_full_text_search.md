# Lesson 6.5: Full-Text Search

> **Level:** Intermediate · **Time:** about 75 minutes · **Needs:** Lessons 2.4 (`ILIKE`), 5.4 (`COALESCE`), 6.1 (JSONB & GIN intro)

## What you'll learn

1. Why `ILIKE '%...%'` breaks down for a real search bar (no stemming, word-order rigid, no ranking, full table scans)
2. **`tsvector`** (a document turned into normalized words + positions) and **`tsquery`** (a search expression), matched with **`@@`**
3. **Text search configurations:** `'english'` (stemming + stop words) vs `'simple'` (no stemming — right for SKUs and codes), and inspecting them with **`ts_debug`**
4. Turning raw user input into a query safely: **`websearch_to_tsquery`** (and why `to_tsquery` crashes on user text)
5. **Weights (`setweight`) and ranking (`ts_rank`, `ts_rank_cd`):** making a match in the product name beat a match in the description
6. **Highlighting matches** with **`ts_headline`**, and why you must only call it on the final page of results
7. A **generated `tsvector` column + GIN index** (**migration 010**), plus the two traps that break it (`NULL` concatenation and immutability)
8. **Prefix matching (`:*`)** for search-as-you-type
9. Searching across related tables (categories, tags), and **when FTS isn't enough** (typos → `pg_trgm`, semantic search → `pgvector`)

> 🔄 This lesson adds **migration 010** (section 0). No new seed file is needed — the generated column populates itself automatically for every row in `shop.products`, so `./seeds/reset.sh` keeps working as before.

---

## 0. Setup: migration 010

Create `migrations/010_product_search.sql`:

```sql
-- migrations/010_product_search.sql
-- Precomputed, weighted full-text search vector on products + GIN index.
ALTER TABLE shop.products
    ADD COLUMN search_vec tsvector
    GENERATED ALWAYS AS (
        setweight(to_tsvector('english', coalesce(name, '')), 'A') ||
        setweight(to_tsvector('english', coalesce(description, '')), 'B') ||
        setweight(to_tsvector('simple',  coalesce(sku, '')), 'C')
    ) STORED;

CREATE INDEX products_search_vec_gin_idx
    ON shop.products USING gin (search_vec);
```

Apply it in a transaction:

```bash
psql -h localhost -U shopnest_app -d shopnest_dev \
     -v ON_ERROR_STOP=1 -1 -f migrations/010_product_search.sql
```

Check what PostgreSQL built for a few products:

```sql
SELECT sku, name, search_vec
FROM   products
WHERE  sku IN ('KIT-MUG-350', 'KIT-TRAY-BMB', 'LGT-LMP-TBL', 'LGT-STR-LED')
ORDER  BY sku;
```

```
     sku      |        name         |                                              search_vec
--------------+---------------------+------------------------------------------------------------------------------------------------------
 KIT-MUG-350  | Ceramic Mug         | '350':9C '350ml':5B 'ceram':1A 'handmad':3B 'kit':7C 'kit-mug':6C 'mug':2A,8C 'stonewar':4B
 KIT-TRAY-BMB | Bamboo Serving Tray | 'bamboo':1A 'bmb':7C 'kit':5C 'kit-tray-bmb':4C 'serv':2A 'tray':3A,6C
 LGT-LMP-TBL  | Table Lamp          | 'lamp':2A 'led':5B 'lgt':7C 'lgt-lmp-tbl':6C 'lmp':8C 'tabl':1A 'tbl':9C 'warm':3B 'white':4B
 LGT-STR-LED  | LED String Lights   | '10m':4B 'led':1A,10C 'lgt':8C 'lgt-str-led':7C 'light':3A 'str':9C 'string':2A 'warm':5B 'white':6B
```

Don't worry if `'ceram':1A` looks cryptic right now — sections 2–6 unpack every piece of this.

---

## 1. The ShopNest problem

ShopNest has a search bar at the top of the store. The first version used `ILIKE` (from Lesson 2.4):

```sql
SELECT sku, name, description
FROM   products
WHERE  is_published
  AND (name ILIKE '%' || $1 || '%' OR description ILIKE '%' || $1 || '%');
```

Customers start complaining almost immediately:

| Customer types | What they expect | What `ILIKE '%...%'` does |
|---|---|---|
| `lamps` | Table Lamp, Desk Lamp | **0 rows** (`Lamp` doesn't contain `lamps`) |
| `warm led` | Table Lamp (`Warm white LED`), LED String Lights | **0 rows** (the words aren't adjacent) |
| `led` | `LED String Lights` **above** `Table Lamp` | Arbitrary order — no concept of **relevance** |
| `lamp` (on 200k products) | Fast response (< 5 ms) | **Sequential scan** of the entire table (a B-tree index cannot help a leading `%`) |

You could hack around the first two in application code (splitting words, stripping trailing `s`), and you'd still have no ranking, broken plurals (`knives` / `knife`, `running` / `run`), and full table scans.

**PostgreSQL Full-Text Search (FTS)** solves all four inside the database — no extra search server required.

---

## 2. How full-text search works: `tsvector`, `tsquery`, and `@@`

Full-text search has two data types and one match operator:

- **`tsvector`** — a **document**, preprocessed into a sorted list of normalized root words (**lexemes**) with their positions (and optional weights).
- **`tsquery`** — a **search expression**, also normalized, combined with boolean and phrase operators (`&`, `|`, `!`, `<->`).
- **`@@`** — the **match operator**: `tsvector @@ tsquery` returns `true` or `false`.

### 2.1 `to_tsvector`: turning text into lexemes

Watch what `to_tsvector('english', ...)` does to an English sentence:

```sql
SELECT to_tsvector('english', 'The handmade ceramic mugs are running on the warm table');
```

```
                       to_tsvector
----------------------------------------------------------
 'ceram':3 'handmad':2 'mug':4 'run':6 'tabl':10 'warm':9
```

Four things happened automatically:

1. **Lowercased:** `The` → `the`, `Ceramic` → `ceramic`.
2. **Stop words removed:** `the`, `are`, `on` are too common to be useful for search, so they are dropped (notice positions 1, 5, 7, 8 are skipped).
3. **Stemmed (reduced to root lexemes):** `mugs` → `mug`, `running` → `run`, `ceramic` → `ceram`, `table` → `tabl`. The stem doesn't have to be a real English word — it only has to be the **same** stem whether the document says "ceramic" or the user searches "ceramics".
4. **Positions recorded:** `:3`, `:4`, `:10` record where each word appeared (used for phrase search and proximity ranking).

### 2.2 `'english'` vs `'simple'`

Compare `'english'` with the `'simple'` configuration on the exact same sentence:

```sql
SELECT to_tsvector('simple', 'The handmade ceramic mugs are running on the warm table');
```

```
                                        to_tsvector
--------------------------------------------------------------------------------------------
 'are':5 'ceramic':3 'handmade':2 'mugs':4 'on':7 'running':6 'table':10 'the':1,8 'warm':9
```

`'simple'` only lowercases and splits on whitespace/punctuation — **no stemming, no stop-word removal**.

When to use which:
- **`'english'`** (or `'french'`, `'spanish'`, `'german'`, … — list all with `\dF` in psql): prose like product names, descriptions, reviews, articles.
- **`'simple'`**: **SKUs, product codes, email addresses, proper nouns, brand names**, or mixed-language text where English stemming would mangle words. That's why migration 010 uses `'english'` for `name` and `description`, and `'simple'` for `sku`.

### 2.3 Inspecting how PostgreSQL tokenizes text: `ts_debug`

Whenever you wonder "why did (or didn't) this match?", run `ts_debug`:

```sql
SELECT alias, description, token, lexemes
FROM   ts_debug('english', 'Handmade Ceramic Mugs — 350ml, KIT-MUG-350');
```

```
      alias      |           description           |  token   |  lexemes
-----------------+---------------------------------+----------+-----------
 asciiword       | Word, all ASCII                 | Handmade | {handmad}
 blank           | Space symbols                   |          |
 asciiword       | Word, all ASCII                 | Ceramic  | {ceram}
 blank           | Space symbols                   |          |
 asciiword       | Word, all ASCII                 | Mugs     | {mug}
 blank           | Space symbols                   |  —       |
 numword         | Word, letters and digits        | 350ml    | {350ml}
 blank           | Space symbols                   | ,        |
 asciihword      | Hyphenated word, all ASCII      | KIT-MUG  | {kit-mug}
 hword_asciipart | Hyphenated word part, all ASCII | KIT      | {kit}
 blank           | Space symbols                   | -        |
 hword_asciipart | Hyphenated word part, all ASCII | MUG      | {mug}
 blank           | Space symbols                   | -        |
 uint            | Unsigned integer                | 350      | {350}
```

Notice how PostgreSQL handles hyphenated words like `KIT-MUG-350`: it keeps `kit-mug`, `kit`, `mug`, and `350`! That means searching for `KIT-MUG-350`, `kit-mug`, or `350` will all match.

### 2.4 ⚠️ Trap: configuration mismatch

Both sides of `@@` **must** use the same language configuration:

```sql
SELECT to_tsvector('english', 'Table Lamps') @@ plainto_tsquery('simple',  'lamps') AS mismatch,
       to_tsvector('english', 'Table Lamps') @@ plainto_tsquery('english', 'lamps') AS matched;
```

```
 mismatch | matched
----------+---------
 f        | t
```

Why? `'english'` stored `'lamp'`, while `'simple'` searched for `'lamps'`. Always pass the **same** config name (`'english'`) to both `to_tsvector` and your `*_to_tsquery` function.

---

## 3. Turning user input into a `tsquery` safely

PostgreSQL gives you **four** functions to build a `tsquery`. Pick the wrong one and your search bar crashes on normal user input.

### 3.1 Why you should NOT pass raw user input to `to_tsquery`

`to_tsquery` expects explicit boolean operators (`&`, `|`, `!`, `<->`). Give it two words separated by a space and it **throws an error**:

```sql
SELECT to_tsquery('english', 'warm white');
-- ERROR:  syntax error in tsquery: "warm white"
```

Every time a customer types two words, a stray quote, or `100% cotton!`, `to_tsquery` throws a 500 error. Reserve `to_tsquery` for queries **your own code constructs** (like prefix search in section 7).

### 3.2 The four query builders compared

| Function | Input example | Resulting `tsquery` | Safe for raw user input? |
|---|---|---|---|
| `to_tsquery` | `'warm & white'` | `'warm' & 'white'` | ❌ Crashes on syntax errors |
| `plainto_tsquery` | `'warm white'` | `'warm' & 'white'` | ✅ Always ANDs all words |
| `phraseto_tsquery` | `'warm white'` | `'warm' <-> 'white'` | ✅ Exact phrase (adjacent, in order) |
| **`websearch_to_tsquery`** | `'lamp OR light -string'` | `'lamp' \| 'light' & !'string'` | ✅ **Google-style syntax, never crashes** |

### 3.3 `websearch_to_tsquery`: the default choice for a search bar

Added in PostgreSQL 11, `websearch_to_tsquery` understands familiar web-search syntax and silently ignores stray punctuation:

```sql
SELECT websearch_to_tsquery('english', 'warm white')              AS and_q,
       websearch_to_tsquery('english', 'lamp OR light')           AS or_q,
       websearch_to_tsquery('english', 'light -string')           AS not_q,
       websearch_to_tsquery('english', '"warm white"')            AS phrase_q,
       websearch_to_tsquery('english', '100% cotton & (45x45)!!') AS messy_q;
```

```
      and_q       |       or_q       |        not_q        |      phrase_q      |          messy_q
------------------+------------------+---------------------+--------------------+----------------------------
 'warm' & 'white' | 'lamp' | 'light' | 'light' & !'string' | 'warm' <-> 'white' | '100' & 'cotton' & '45x45'
```

- Spaces mean **AND** (`warm white` → both words must appear, in any order).
- `OR` (case-insensitive) means **OR**.
- `-word` means **NOT** (`light -string` finds `Rattan Pendant Light` and excludes `LED String Lights`).
- `"quoted phrase"` means **adjacent words in order** (`<->`).
- Stray symbols (`%`, `&`, `(`, `)`, `!`, unmatched quotes) are ignored cleanly — it **never** raises a syntax error.

Let's run our first real ShopNest search — notice `"lamps"` finds both `Desk Lamp` and `Table Lamp`:

```sql
SELECT sku, name, description
FROM   products
WHERE  is_published
  AND  search_vec @@ websearch_to_tsquery('english', 'lamps')
ORDER  BY sku;
```

```
     sku     |    name    |  description
-------------+------------+----------------
 LGT-LMP-DSK | Desk Lamp  | Adjustable arm
 LGT-LMP-TBL | Table Lamp | Warm white LED
```

### 3.4 Phrase and proximity search (`<->` and `<N>`)

Because `tsvector` stores **word positions**, PostgreSQL knows not just *whether* two words appear, but *how far apart* they are:

```sql
SELECT to_tsvector('english', 'Warm LED white') @@ phraseto_tsquery('english', 'warm white')   AS phrase_match,
       to_tsvector('english', 'Warm LED white') @@ websearch_to_tsquery('english', 'warm white') AS and_match,
       to_tsvector('english', 'Warm LED white') @@ to_tsquery('english', 'warm <2> white')       AS dist2_match;
```

```
 phrase_match | and_match | dist2_match
--------------+-----------+-------------
 f            | t         | t
```

- `'warm' <-> 'white'` (same as `<1>`) requires `white` **immediately after** `warm`.
- `'warm' <2> 'white'` requires `white` exactly **2 positions** after `warm` (one word in between).

### 3.5 ⚠️ Trap: blank or stop-word-only input

What happens if a customer types only stop words like `"the and of"` or an empty string `""`?

```sql
SELECT websearch_to_tsquery('english', 'the and of') = ''::tsquery AS is_empty,
       websearch_to_tsquery('english', '')           = ''::tsquery AS blank_is_empty;
```

```
 is_empty | blank_is_empty
----------+----------------
 t        | t
```

An empty `tsquery` matches **0 rows** (and emits a `NOTICE`). In your app, check for an empty/trimmed search string before running the FTS query (for example, show the default product listing instead of "0 results").

---

## 4. Weights and ranking

Finding matching products is half the job. Putting the **best** matches at the top is the other half.

### 4.1 Field weights (`setweight`)

A `tsvector` can tag each lexeme with one of four weight labels: **`A`**, **`B`**, **`C`**, or **`D`** (default when no weight is set).

In migration 010 we wrote:

```sql
setweight(to_tsvector('english', coalesce(name, '')), 'A') ||
setweight(to_tsvector('english', coalesce(description, '')), 'B') ||
setweight(to_tsvector('simple',  coalesce(sku, '')), 'C')
```

The `||` operator **concatenates** `tsvector` values and automatically shifts the word positions of each subsequent vector so every word keeps its own distinct position.

Now look what happens when a customer searches for `'led'`:

```sql
SELECT sku, name, description,
       round(ts_rank(search_vec, q)::numeric, 4)    AS rank,
       round(ts_rank_cd(search_vec, q)::numeric, 4) AS rank_cd
FROM   products, websearch_to_tsquery('english', 'led') AS q
WHERE  is_published
  AND  search_vec @@ q
ORDER  BY rank DESC, id;
```

```
     sku     |       name        |   description   |  rank  | rank_cd
-------------+-------------------+-----------------+--------+---------
 LGT-STR-LED | LED String Lights | 10m, warm white | 0.6383 |  1.2000
 LGT-LMP-TBL | Table Lamp        | Warm white LED  | 0.2432 |  0.4000
```

`LED String Lights` beats `Table Lamp` by more than 2.5× because `'led'` is in **`name` (weight A)** on `LED String Lights`, whereas it's only in **`description` (weight B)** on `Table Lamp`.

And for `'warm white led'`, both match all three terms, but `LED String Lights` still wins because one of the three terms is in its title:

```sql
SELECT sku, name, description,
       round(ts_rank(search_vec, q)::numeric, 4) AS rank
FROM   products, websearch_to_tsquery('english', 'warm white led') AS q
WHERE  is_published
  AND  search_vec @@ q
ORDER  BY rank DESC, id;
```

```
     sku     |       name        |   description   |  rank
-------------+-------------------+-----------------+--------
 LGT-STR-LED | LED String Lights | 10m, warm white | 0.9452
 LGT-LMP-TBL | Table Lamp        | Warm white LED  | 0.7792
```

> 💡 Notice the comma-join `FROM products, websearch_to_tsquery(...) AS q`. It computes the `tsquery` **once** and lets you reuse `q` in both `WHERE` and `ORDER BY` without repeating the function call. (You can also put it in a `WITH params AS (...)` CTE.)

### 4.2 `ts_rank` vs `ts_rank_cd`, custom weights, and normalization

- **`ts_rank(vector, query)`** scores based on **how often** the query terms appear and their **weights**.
- **`ts_rank_cd(vector, query)`** (cover density) also rewards terms that appear **close together** in the document. Good for long descriptions or articles.

Both take two optional arguments:

```sql
ts_rank(weights_array, vector, query, normalization)
```

1. **Custom weights `{D, C, B, A}`** (note the order: **D first, A last**! The default is `{0.1, 0.2, 0.4, 1.0}`):

```sql
SELECT sku, name, description,
       round(ts_rank('{0.1, 0.2, 0.4, 1.0}', search_vec, q)::numeric, 4) AS default_rank,
       round(ts_rank('{0.1, 0.2, 0.8, 1.0}', search_vec, q)::numeric, 4) AS boosted_b
FROM   products, websearch_to_tsquery('english', 'led') AS q
WHERE  is_published AND search_vec @@ q
ORDER  BY default_rank DESC;
```

```
     sku     |       name        |   description   | default_rank | boosted_b
-------------+-------------------+-----------------+--------------+-----------
 LGT-STR-LED | LED String Lights | 10m, warm white |       0.6383 |    0.6383
 LGT-LMP-TBL | Table Lamp        | Warm white LED  |       0.2432 |    0.4863
```

2. **Normalization bitmask** (default `0` = ignore document length):
   - `1` — divides rank by `1 + log(document_length)` (gentle penalty for long descriptions)
   - `2` — divides rank by `document_length` (stronger penalty for long descriptions)
   - `32` — maps rank into `[0, 1)` via `rank / (rank + 1)`
   - Combine flags with bitwise OR (`1 | 32` = `33`).

### 4.3 Real-world ranking: tie-breaking and business signals

Pure text rank often produces ties (for example, `'light OR lamp'` gives all four lighting products the exact same rank `0.3040` because each has one weight-A match). Always add a deterministic tie-breaker — and in e-commerce, **in-stock items should beat out-of-stock items**:

```sql
WITH q AS (SELECT websearch_to_tsquery('english', 'light OR lamp') AS query)
SELECT p.sku, p.name, p.stock, p.price,
       round(ts_rank(p.search_vec, q.query)::numeric, 4) AS rank
FROM   products p, q
WHERE  p.is_published
  AND  p.search_vec @@ q.query
ORDER  BY (p.stock > 0) DESC,   -- in-stock first
          rank DESC,
          p.id;
```

---

## 5. Highlighting matches with `ts_headline`

Search results look much better when the matching words are bolded in a snippet. **`ts_headline`** takes the **original text** (not the `tsvector`!) and the `tsquery`, and wraps matching words in tags:

```sql
SELECT sku,
       ts_headline(
           'english',
           name || coalesce(' — ' || description, ''),
           q,
           'StartSel=<b>, StopSel=</b>'
       ) AS snippet
FROM   products, websearch_to_tsquery('english', 'warm white') AS q
WHERE  is_published
  AND  search_vec @@ q
ORDER  BY ts_rank(search_vec, q) DESC;
```

```
     sku     |                      snippet
-------------+---------------------------------------------------
 LGT-LMP-TBL | Table Lamp — <b>Warm</b> <b>white</b> LED
 LGT-STR-LED | LED String Lights — 10m, <b>warm</b> <b>white</b>
```

Useful `ts_headline` options (comma-separated string):
- `StartSel=<mark>, StopSel=</mark>` — custom HTML/UI markers (defaults are `<b>` and `</b>`).
- `MaxWords=35, MinWords=15` — target snippet length for long descriptions.
- `MaxFragments=2, FragmentDelimiter= ... ` — show up to 2 excerpts around matches instead of one block.
- `HighlightAll=true` — return the entire text with matches highlighted (great for short product titles).

> ⚠️ **Security note:** `ts_headline` inserts raw `StartSel`/`StopSel` tags into the text. If the text itself can contain `<script>` or HTML from sellers, **escape HTML before or after** (e.g., use unique plain-text placeholders like `[[HL]]` / `[[/HL]]`, HTML-escape the result in your app, then replace the placeholders with `<mark>` / `</mark>`).

### ⚠️ Performance rule: only run `ts_headline` on the final page

`ts_headline` re-parses the original text for every row it touches — it is **much** slower than `@@` or `ts_rank`. Never run it on 50,000 matching rows before `LIMIT 20`. Filter, rank, and `LIMIT` in a CTE first, then highlight only the 20 rows you're returning:

```sql
WITH q AS (
    SELECT websearch_to_tsquery('english', 'warm white') AS query
),
page AS (
    SELECT p.id, p.sku, p.name, p.description,
           ts_rank(p.search_vec, q.query) AS rank
    FROM   products p, q
    WHERE  p.is_published
      AND  p.search_vec @@ q.query
    ORDER  BY rank DESC, p.id
    LIMIT  20
)
SELECT page.sku,
       page.name,
       ts_headline(
           'english',
           coalesce(page.description, ''),
           q.query,
           'StartSel=<mark>, StopSel=</mark>, MaxWords=25, MinWords=10'
       ) AS snippet
FROM   page, q
ORDER  BY page.rank DESC, page.id;
```

---

## 6. Generated column + GIN index (and two traps)

You *could* compute `to_tsvector(...)` on the fly in every `SELECT`, or put an expression index on it. Storing it as a **`GENERATED ALWAYS AS (...) STORED`** column (PG 12+) with a **GIN index** is cleaner and faster:

- PostgreSQL automatically recomputes `search_vec` on every `INSERT` and `UPDATE` of `name`, `description`, or `sku`.
- `ts_rank(search_vec, q)` reads the stored `tsvector` directly instead of re-tokenizing text on every query.
- The GIN index makes `search_vec @@ q` fast even on hundreds of thousands of rows.

### 6.1 Trap 1: forgetting `coalesce()` wipes out the entire `tsvector`

In SQL, `text || NULL` is `NULL`, and `tsvector || NULL` is `NULL`. Six of ShopNest's 18 products have a `NULL` description (`Bamboo Serving Tray`, `Rattan Pendant Light`, `Wool Throw Blanket`, …):

```sql
SELECT sku, name,
       to_tsvector('english', name || ' ' || description) IS NULL AS vec_is_null
FROM   products
WHERE  sku IN ('KIT-MUG-350', 'KIT-TRAY-BMB', 'LGT-PND-RTN');
```

```
     sku      |         name         | vec_is_null
--------------+----------------------+-------------
 KIT-MUG-350  | Ceramic Mug          | f
 KIT-TRAY-BMB | Bamboo Serving Tray  | t
 LGT-PND-RTN  | Rattan Pendant Light | t
```

Without `coalesce(description, '')`, **`Bamboo Serving Tray` and `Rattan Pendant Light` become completely unsearchable — even by their own name!** Always wrap every nullable column in `coalesce(col, '')`.

### 6.2 Trap 2: omitting the language config fails in a generated column

```sql
ALTER TABLE products
    ADD COLUMN bad_vec tsvector
    GENERATED ALWAYS AS (to_tsvector(name)) STORED;
-- ERROR:  generation expression is not immutable
```

The 1-argument `to_tsvector(name)` depends on the session's `default_text_search_config` setting, which can change from connection to connection — so PostgreSQL refuses to store or index it. Always pass the explicit config name: **`to_tsvector('english', ...)`**.

### 6.3 How fast is a GIN index? (`ILIKE` vs GIN benchmark)

On a 20,000-row lab table where 40 rows contain `'warm white'`:

```sql
-- 1. ILIKE '%warm white%' — must read every row
EXPLAIN (ANALYZE, COSTS OFF)
SELECT id, name FROM lab_products WHERE description ILIKE '%warm white%';
```

```
 Seq Scan on lab_products (actual time=0.251..10.103 rows=40 loops=1)
   Filter: (description ~~* '%warm white%'::text)
   Rows Removed by Filter: 19960
 Planning Time: 0.128 ms
 Execution Time: 10.112 ms
```

```sql
-- 2. Full-text search with GIN index
EXPLAIN (ANALYZE, COSTS OFF)
SELECT id, name FROM lab_products
WHERE  search_vec @@ websearch_to_tsquery('english', '"warm white"');
```

```
 Bitmap Heap Scan on lab_products (actual time=0.015..0.035 rows=40 loops=1)
   Recheck Cond: (search_vec @@ '''warm'' <-> ''white'''::tsquery)
   Heap Blocks: exact=40
   ->  Bitmap Index Scan on lab_products_search_gin_idx (actual time=0.009..0.009 rows=40 loops=1)
         Index Cond: (search_vec @@ '''warm'' <-> ''white'''::tsquery)
 Planning Time: 0.055 ms
 Execution Time: 0.042 ms
```

**10.1 ms → 0.04 ms** (240× faster) on just 20,000 rows — and the gap grows linearly as the catalog grows.

> 🧭 **GIN vs GiST for full-text search:** Use **GIN** by default. GIN stores an exact inverted list of lexemes, so lookups are ~3× faster than GiST and have no false positives (note that phrase queries like `<->` still do a quick Recheck Cond on the matched heap rows to verify word positions). GiST is only worth considering when write speed matters far more than search speed. Lesson 9.3 covers GIN and GiST internals in detail.

---

## 7. Prefix search for autocomplete (`:*`)

When a customer has only typed `lam` or `sto` in the search box, `websearch_to_tsquery('english', 'sto')` won't match `Storage`, `Stovetop`, or `Stoneware` — because `'sto'` is not a complete word.

In `to_tsquery`, adding **`:*`** matches any lexeme starting with that prefix (and **uses the GIN index**!):

```sql
SELECT sku, name, description
FROM   products
WHERE  is_published
  AND  search_vec @@ to_tsquery('english', 'sto:*')
ORDER  BY sku;
```

```
     sku      |       name        |        description
--------------+-------------------+---------------------------
 KIT-JAR-GLS  | Glass Storage Jar |
 KIT-KETL-STL | Steel Kettle      | Stovetop, 1.5L
 KIT-MUG-350  | Ceramic Mug       | Handmade stoneware, 350ml
```

### Making prefix search safe for user input

Remember: never pass raw user input directly to `to_tsquery`. For a multi-word autocomplete box (e.g., user typed `"warm wh"`), strip non-alphanumeric characters, split into words, append `:*` to the last word, and join with `&` — either in your app code or in SQL:

```sql
WITH cleaned AS (
    SELECT string_agg(word || ':*', ' & ') AS expr
    FROM   regexp_split_to_table(
               trim(regexp_replace('warm wh!!', '[^[:alnum:][:space:]]+', ' ', 'g')),
               '\s+'
           ) AS word
    WHERE  word <> ''
)
SELECT p.sku, p.name, p.description
FROM   products p, cleaned
WHERE  p.is_published
  AND  cleaned.expr IS NOT NULL
  AND  p.search_vec @@ to_tsquery('english', cleaned.expr)
ORDER  BY p.sku;
```

```
     sku     |       name        |   description
-------------+-------------------+-----------------
 LGT-LMP-TBL | Table Lamp        | Warm white LED
 LGT-STR-LED | LED String Lights | 10m, warm white
```

> ⚠️ **Short-prefix caution:** A 1-letter prefix like `'a:*'` matches almost every row and makes GIN do a lot of work. In your search bar, only trigger autocomplete once the user has typed at least **2–3 characters**.

---

## 8. Searching JSONB attributes and related tables

### 8.1 Including JSONB fields in the generated column

In Lesson 6.1 we added `attributes jsonb` to `shop.products` (with keys like `"material": "wood"`). Look at `DEC-CLK-WAL` (`Wall Clock`) and `DEC-FRM-A4` (`Photo Frame`): neither mentions "wood" in its name or description, only in `attributes->>'material'`.

Because `attributes` is a column on the **same table**, you can include `attributes->>'material'` right inside a generated column:

```sql
setweight(to_tsvector('english', coalesce(attributes->>'material', '')), 'C')
```

Testing it ad-hoc without altering the table:

```sql
SELECT sku, name, attributes->>'material' AS material
FROM   products
WHERE  is_published
  AND (search_vec || setweight(to_tsvector('english', coalesce(attributes->>'material', '')), 'C'))
       @@ websearch_to_tsquery('english', 'wood')
ORDER  BY sku;
```

```
     sku     |       name       | material
-------------+------------------+----------
 DEC-CLK-WAL | Wall Clock       | wood
 DEC-FRM-A4  | Photo Frame      | wood
 KIT-SPN-SET | Wooden Spoon Set | wood
```

### 8.2 What about `categories.name` or `tags.name` (other tables)?

A `GENERATED ALWAYS AS` column can **only reference columns in the same row** — PostgreSQL will reject any subquery or join inside it.

When you want a search bar to also match the product's **category name** (e.g., `"kitchen"`) or **tags** (from `product_tags` in Lesson 3.4), you have two clean PostgreSQL patterns:

1. **A materialized view** (`shop.product_search_mv`) that joins `products`, `categories`, and aggregated `tags`, computes `search_vec`, and puts a GIN index on it. Refresh it periodically or on catalog changes. *(Lesson 7.3 covers materialized views.)*
2. **A regular `search_vec tsvector` column maintained by triggers** on `products`, `categories`, and `product_tags`. Updates stay synchronous with every write. *(Lesson 8.3 covers triggers.)*

Start with a generated column on `products` (migration 010) while everything you search lives on one table; graduate to a materialized view or trigger only when you need cross-table search.

---

## 9. What PostgreSQL full-text search does NOT do

FTS is built for **whole-word linguistic search** (stemming, boolean queries, phrases, ranking). Know where its boundaries are so you reach for the right tool next:

| Need | Example | Does FTS handle it? | What to use instead |
|---|---|---|---|
| **Typos / fuzzy matching** | `"cermaic"` → `Ceramic Mug`, `"ketle"` → `Steel Kettle` | ❌ No — `'cermaic'` is a different lexeme from `'ceram'` | **`pg_trgm`** extension (`%` operator, `similarity()`, GIN/GiST trigram index) — **Lesson 16.2** |
| **Substring in the middle of a word** | `"ware"` → `stoneware`, `"pan"` → `hand-painted` | ❌ No — FTS only matches whole lexemes or prefixes (`:*`) | **`pg_trgm`** (makes `ILIKE '%ware%'` use a GIN index!) — **Lesson 16.2** |
| **Synonyms / meaning** | `"couch"` → `sofa`, `"cozy gift"` → `Wool Throw Blanket` | ❌ Only with manual synonym dictionaries; no true semantics | **`pgvector`** embeddings / hybrid search — **Lesson 16.3** |
| **Huge catalog + complex facets, typo tolerance, analytics** | 10M+ products, dynamic facet counts, custom boosting rules | ⚠️ Possible, but gets complex | Dedicated engine (Meilisearch, Typesense, OpenSearch/Elasticsearch) fed via CDC (**Lesson 14.4**) |

For small-to-medium apps (up to millions of rows), **PostgreSQL FTS + `pg_trgm`** handles 95% of real-world search bars with zero extra infrastructure and always-in-sync transactional data.

---

## 10. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Passing raw user input to `to_tsquery()` | `ERROR: syntax error in tsquery` on spaces or punctuation | Use `websearch_to_tsquery()` (or `plainto_tsquery()`) |
| `to_tsvector('english', name \|\| ' ' \|\| description)` without `coalesce` | Every row with a `NULL` description gets a `NULL` `tsvector` and disappears from search | Wrap every nullable column in `coalesce(col, '')` |
| `to_tsvector(name)` (1 argument) in a generated column or index | `ERROR: generation expression is not immutable` | Always pass the config explicitly: `to_tsvector('english', name)` |
| Indexing with `'english'` and querying with `'simple'` (or vice versa) | Stemmed queries return 0 rows (`'lamp'` ≠ `'lamps'`) | Use the exact same config on both sides of `@@` |
| Using `'english'` on SKUs or codes | Stop words or stemming mangle codes | Use `'simple'` for SKUs, emails, and codes |
| Running `ts_headline()` before `LIMIT` | Slow queries — re-parses thousands of rows you throw away | Filter, rank, and `LIMIT` in a CTE first, then call `ts_headline()` on the final page |
| Putting raw `ts_headline()` output into HTML with `innerHTML` | XSS if product/user text contains HTML | Use plain placeholders or sanitize HTML in the app |
| Passing `{A, B, C, D}` order to `ts_rank()` | Weights are backwards! | Remember the order is **`{D, C, B, A}`** |
| Forgetting to handle blank or stop-word-only input | Search for `"the"` returns 0 rows instead of showing fallback | Check for empty input in app (or `q = ''::tsquery`) |
| Expecting FTS to fix typos (`"cermaic"`) | 0 rows | Combine with `pg_trgm` (Lesson 16.2) |

---

## 11. Exercises

Make sure migration 010 is applied (`./seeds/reset.sh` if needed). Wrap any `INSERT`/`UPDATE` tests in `BEGIN … ROLLBACK`.

**Q1.** Search published products for **`light OR lamp`**, showing `sku`, `name`, `description`, and `ts_rank` rounded to 4 decimals, ordered by rank descending then `sku`.

**Q2.** Modify Q1 so a customer can search for lights **excluding** string lights (`light -string`). Which product is returned?

**Q3.** Search published products for **`led`** using both default weights (`{0.1, 0.2, 0.4, 1.0}`) and boosted description weights (`{0.1, 0.2, 0.8, 1.0}`). Why does `LGT-LMP-TBL`'s score double while `LGT-STR-LED`'s stays the same?

**Q4.** Write a prefix search for published products matching **`sto:*`**. Which three products match, and which column (`name` or `description`) did each one match on?

**Q5.** Search published products for **`stoneware OR painted`** and return `sku` plus a highlighted string `name — description` using `<mark>` and `</mark>` tags.

**Q6.** A customer searches for **`KIT-MUG-350`**. Verify that `search_vec @@ websearch_to_tsquery('simple', 'KIT-MUG-350')` finds it. Why did migration 010 index `sku` with `'simple'` instead of `'english'`?

**Q7.** Write a query that finds published products matching **`wood`** across `search_vec` **plus** `attributes->>'material'` (weighted `C`). Why did `search_vec` alone miss **all three** products — even `Wooden Spoon Set`?

**Q8.** Explain why `to_tsvector('english', name || ' ' || description)` is a bug on `shop.products`, and show how many rows in `shop.products` would silently disappear from search.

**Q9.** Why does `ALTER TABLE shop.products ADD COLUMN bad_vec tsvector GENERATED ALWAYS AS (to_tsvector(name)) STORED;` fail, and what is the one-word fix?

**Q10. (Design)** ShopNest's product search bar now needs to:
1. Search across `name`, `description`, `sku`, and `tags` (from the `product_tags` / `tags` tables).
2. Handle typos like `"cermaic mug"` and `"ketle"`.
3. Return highlighted snippets for page 1 (20 rows) quickly on 500,000 products.

Sketch the PostgreSQL architecture you would use for each of those three requirements (which column/view, which index(es), and query shape).

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
SELECT sku, name, description,
       round(ts_rank(search_vec, q)::numeric, 4) AS rank
FROM   products, websearch_to_tsquery('english', 'light OR lamp') AS q
WHERE  is_published
  AND  search_vec @@ q
ORDER  BY rank DESC, sku;
```
```
     sku     |         name         |   description   |  rank
-------------+----------------------+-----------------+--------
 LGT-LMP-DSK | Desk Lamp            | Adjustable arm  | 0.3040
 LGT-LMP-TBL | Table Lamp           | Warm white LED  | 0.3040
 LGT-PND-RTN | Rattan Pendant Light |                 | 0.3040
 LGT-STR-LED | LED String Lights    | 10m, warm white | 0.3040
```

**A2.**
```sql
SELECT sku, name
FROM   products
WHERE  is_published
  AND  search_vec @@ websearch_to_tsquery('english', 'light -string')
ORDER  BY sku;
```
```
     sku     |         name
-------------+----------------------
 LGT-PND-RTN | Rattan Pendant Light
```

**A3.**
```sql
SELECT sku, name, description,
       round(ts_rank('{0.1, 0.2, 0.4, 1.0}', search_vec, q)::numeric, 4) AS default_rank,
       round(ts_rank('{0.1, 0.2, 0.8, 1.0}', search_vec, q)::numeric, 4) AS boosted_b
FROM   products, websearch_to_tsquery('english', 'led') AS q
WHERE  is_published AND search_vec @@ q
ORDER  BY default_rank DESC;
```
```
     sku     |       name        |   description   | default_rank | boosted_b
-------------+-------------------+-----------------+--------------+-----------
 LGT-STR-LED | LED String Lights | 10m, warm white |       0.6383 |    0.6383
 LGT-LMP-TBL | Table Lamp        | Warm white LED  |       0.2432 |    0.4863
```
On `LGT-LMP-TBL`, `'led'` only appears in `description` (weight `B`), so doubling weight `B` from `0.4` to `0.8` doubles its score. On `LGT-STR-LED`, `'led'` appears in `name` (weight `A`) and `sku` (weight `C`), neither of which changed.

**A4.**
```sql
SELECT sku, name, description
FROM   products
WHERE  is_published
  AND  search_vec @@ to_tsquery('english', 'sto:*')
ORDER  BY sku;
```
```
     sku      |       name        |        description
--------------+-------------------+---------------------------
 KIT-JAR-GLS  | Glass Storage Jar |
 KIT-KETL-STL | Steel Kettle      | Stovetop, 1.5L
 KIT-MUG-350  | Ceramic Mug       | Handmade stoneware, 350ml
```
- `KIT-JAR-GLS` matched `Storage` (in `name`, lexeme `'storag'`).
- `KIT-KETL-STL` matched `Stovetop` (in `description`, lexeme `'stovetop'`).
- `KIT-MUG-350` matched `stoneware` (in `description`, lexeme `'stonewar'`).

**A5.**
```sql
SELECT sku,
       ts_headline(
           'english',
           name || coalesce(' — ' || description, ''),
           q,
           'StartSel=<mark>, StopSel=</mark>'
       ) AS highlighted
FROM   products, websearch_to_tsquery('english', 'stoneware OR painted') AS q
WHERE  is_published
  AND  search_vec @@ q
ORDER  BY sku;
```
```
     sku     |                     highlighted
-------------+------------------------------------------------------
 DEC-VAS-TER | Terracotta Vase — Hand-<mark>painted</mark>
 KIT-MUG-350 | Ceramic Mug — Handmade <mark>stoneware</mark>, 350ml
```

**A6.**
```sql
SELECT sku, name
FROM   products
WHERE  search_vec @@ websearch_to_tsquery('simple', 'KIT-MUG-350');
-- KIT-MUG-350 | Ceramic Mug
```
SKUs are codes, not English prose. With `'english'`, a SKU part like `THE`, `AND`, `FOR`, or `IN` would be dropped as a stop word, and parts like `PANS` or `LED` could be stemmed unexpectedly. `'simple'` lowercases and tokenizes without stemming or stop-word removal.

**A7.**
```sql
SELECT sku, name, attributes->>'material' AS material
FROM   products
WHERE  is_published
  AND (search_vec || setweight(to_tsvector('english', coalesce(attributes->>'material', '')), 'C'))
       @@ websearch_to_tsquery('english', 'wood')
ORDER  BY sku;
```
```
     sku     |       name       | material
-------------+------------------+----------
 DEC-CLK-WAL | Wall Clock       | wood
 DEC-FRM-A4  | Photo Frame      | wood
 KIT-SPN-SET | Wooden Spoon Set | wood
```
`Wall Clock` (`DEC-CLK-WAL`) and `Photo Frame` (`DEC-FRM-A4`) only mention `"wood"` in their JSONB `attributes->>'material'`. And `Wooden Spoon Set` (`KIT-SPN-SET`) is missed by `search_vec` alone because the English stemmer reduces `'Wooden'` to `'wooden'`, not `'wood'` — including `attributes->>'material'` catches all three!

**A8.**
`name || ' ' || description` evaluates to `NULL` whenever `description IS NULL`, so `to_tsvector` returns `NULL` and the row matches **no** search queries — not even its own `name`.

```sql
SELECT count(*) FROM products WHERE description IS NULL;
-- 6
```
Six out of 18 products (one-third of the catalog!) would disappear from search. Fix: wrap every nullable column in `coalesce(description, '')`.

**A9.**
The 1-argument `to_tsvector(name)` reads the session setting `default_text_search_config`, which is mutable, so PostgreSQL rejects it in a `GENERATED` column (`ERROR: generation expression is not immutable`). Fix: pass the configuration explicitly — `to_tsvector('english', name)`.

**A10.**
1. **Cross-table search (`name`, `description`, `sku`, `tags`):** Because a generated column can't join `product_tags`/`tags`, use either a **materialized view** (`product_search_mv`) refreshed on schedule/catalog updates, or a **plain `search_vec tsvector` column on `products` maintained by triggers** on `products` and `product_tags`. Weight `name` (`A`), `tags` (`B`), `description` (`C`), `sku` (`D` with `'simple'`), and index `search_vec` with **GIN**.
2. **Typos (`"cermaic mug"`, `"ketle"`):** Enable the **`pg_trgm`** extension and add a **GIN trigram index** (`USING gin (name gin_trgm_ops)`) on `name` (or a combined `name || ' ' || coalesce(description, '')` column). Run FTS first; if it returns few or zero rows, fall back to (or blend in) trigram similarity (`name % $1` ordered by `similarity(name, $1) DESC`).
3. **Fast highlighted snippets on 500k rows:** Put the `WHERE is_published AND search_vec @@ q`, `ORDER BY (stock > 0) DESC, ts_rank(...) DESC, id`, and **`LIMIT 20`** inside a CTE, and call `ts_headline(...)` only in the outer `SELECT` on those 20 rows. (Also add a partial GIN index `WHERE is_published` if many products are unpublished.)

</details>

---

## Summary

- **`tsvector`** stores normalized lexemes + positions + weights; **`tsquery`** stores the parsed search expression; **`@@`** tests whether they match.
- Use **`'english'`** for prose (stemming + stop words) and **`'simple'`** for SKUs and codes. Always use the **same** config on both sides of `@@`.
- Always parse raw user input with **`websearch_to_tsquery`** (supports `OR`, `-exclude`, `"phrases"`, never crashes). Never pass user input directly to `to_tsquery`.
- Weight fields with **`setweight`** (`A` name, `B` description, `C` SKU) and rank with **`ts_rank`** / **`ts_rank_cd`** (custom weight arrays are ordered `{D, C, B, A}`).
- Highlight snippets with **`ts_headline`**, but **only on the final paginated rows** (after `LIMIT`), and escape HTML safely.
- Store `search_vec` as a **`GENERATED ALWAYS AS (...) STORED`** column with a **GIN index** (**migration 010**). Always wrap nullable columns in **`coalesce(col, '')`** and pass an explicit config name (`'english'`) so the expression is immutable.
- Use **`to_tsquery(..., 'prefix:*')`** (on sanitized input) for autocomplete.
- Know the limits: for typos/substrings add **`pg_trgm`** (Lesson 16.2); for meaning/synonyms add **`pgvector`** (Lesson 16.3).

**Next:** [Lesson 7.1: Transactions & ACID](../7_transactions_data_integrity/1_transactions_acid.md). Checkout: taking stock, creating the order, and charging the customer — `BEGIN`, `COMMIT`, `ROLLBACK`, savepoints, and what happens when step 2 fails.
