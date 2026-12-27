# Lesson 6.5: Full-Text Search

> **Level:** Intermediate · **Time:** about 90 minutes · **Needs:** Lessons 2.4 (`ILIKE`), 5.4 (`COALESCE`), 6.1 (JSONB and GIN)

## What you'll learn

1. Why `ILIKE '%…%'` isn't a search: `lamps` finds **0** of ShopNest's two lamps
2. **`tsvector`** (a prepared document), **`tsquery`** (a prepared question) and **`@@`** (do they match?)
3. **Configurations**: `'english'` knows that "lamps" is "lamp", `'simple'` leaves words alone, and what goes wrong when you mix them: two products can't be found **by their own SKU**
4. User input: **`websearch_to_tsquery`** never fails, `to_tsquery` fails on two words
5. **Ranking** with weights, so that a match in the name beats one in the description
6. **Highlighting** with `ts_headline`, and why its output isn't safe HTML
7. A **generated column with a GIN index** (**migration 010**): from about 100 ms to 0.03 ms on 200,000 products
8. **Autocomplete** with prefixes, and why the results flicker while a customer types "ceramic"
9. What full-text search can't do: typos, parts of words, meaning

> 🔄 This lesson adds **migration 010** (section 0). No new seed is needed: PostgreSQL fills the new column for every product by itself, and `./seeds/reset.sh` works as before.

> 🧪 All outputs come from PostgreSQL 18.7, with ShopNest's seed data as of Lesson 6.4. Your times will differ.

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

```bash
psql -h localhost -U shopnest_app -d shopnest_dev \
     -v ON_ERROR_STOP=1 -1 -f migrations/010_product_search.sql
```

See what's in the new column:

```sql
SELECT sku, name, search_vec
FROM   products
WHERE  sku IN ('KIT-MUG-350', 'LGT-LMP-TBL', 'LGT-STR-LED')
ORDER  BY sku;
```

```
     sku     |       name        |                                              search_vec
-------------+-------------------+------------------------------------------------------------------------------------------------------
 KIT-MUG-350 | Ceramic Mug       | '350':9C '350ml':5B 'ceram':1A 'handmad':3B 'kit':7C 'kit-mug':6C 'mug':2A,8C 'stonewar':4B
 LGT-LMP-TBL | Table Lamp        | 'lamp':2A 'led':5B 'lgt':7C 'lgt-lmp-tbl':6C 'lmp':8C 'tabl':1A 'tbl':9C 'warm':3B 'white':4B
 LGT-STR-LED | LED String Lights | '10m':4B 'led':1A,10C 'lgt':8C 'lgt-str-led':7C 'light':3A 'str':9C 'string':2A 'warm':5B 'white':6B
```

That looks cryptic. After section 5, you'll be able to read every part of it.

---

## 1. The ShopNest problem

The store's search bar uses `ILIKE` from Lesson 2.4:

```
SELECT sku, name FROM products
WHERE  is_published
AND    (name ILIKE '%' || $1 || '%' OR description ILIKE '%' || $1 || '%');
```

Customers complain. Here's what they typed, and what they should have found:

```sql
SELECT t.typed,
       (SELECT count(*) FROM products
        WHERE  is_published
        AND    (name ILIKE '%' || typed || '%' OR description ILIKE '%' || typed || '%')) AS ilike,
       (SELECT count(*) FROM products
        WHERE  is_published
        AND    search_vec @@ websearch_to_tsquery('english', typed))                      AS full_text
FROM   (VALUES ('lamps'), ('the lamp'), ('warm led'), ('glass jars'), ('hand painted'), ('led')) AS t(typed);
```

```
    typed     | ilike | full_text
--------------+-------+-----------
 lamps        |     0 |         2
 the lamp     |     0 |         2
 warm led     |     0 |         2
 glass jars   |     0 |         1
 hand painted |     0 |         1
 led          |     2 |         2
```

`ILIKE` compares **characters**. "lamps" isn't contained in "Table Lamp", so there's no result. "warm led" isn't there either, because the description says "Warm **white** LED". "hand painted" fails on a hyphen.

There are two more problems that the counts don't show:

- **No order.** For "led", should `LED String Lights` come first, or the table lamp that mentions LED in its description? `ILIKE` only knows yes or no.
- **No index.** With `%` at the start, a B-tree can't help. PostgreSQL reads every product for every search.

**Full-text search** compares **words**, knows about grammar, ranks its results and can use an index. It's built into PostgreSQL.

---

## 2. `tsvector`: a prepared document

### 2.1 From text to lexemes

`to_tsvector` turns text into a sorted list of normalized words:

```sql
SELECT to_tsvector('english', 'The handmade ceramic mugs are running on the warm table');
```

```
                       to_tsvector
----------------------------------------------------------
 'ceram':3 'handmad':2 'mug':4 'run':6 'tabl':10 'warm':9
```

Four things happened:

1. **Lowercase.** `The` and `the` are the same.
2. **Stop words removed.** `the`, `are` and `on` are in nearly every text, so finding them says nothing.
3. **Stemming.** `mugs` became `mug`, `running` became `run`, and `ceramic` became `ceram`. The result, a **lexeme**, doesn't have to be a real word. It only has to be the same for "ceramic" and "ceramics".
4. **Positions.** `'mug':4` means the fourth word. Stop words still count, which is why 1, 5, 7 and 8 are missing. Phrase search and ranking use the positions.

Stemming follows rules, not a dictionary, so it has limits that surprise people:

```sql
SELECT to_tsvector('english', 'wood woods wooden')      AS wood,
       to_tsvector('english', 'knife knives')           AS knife,
       to_tsvector('english', 'run running ran')        AS run,
       to_tsvector('english', 'organ organic')          AS organ;
```

```
         wood          |        knife        |        run        |    organ
-----------------------+---------------------+-------------------+-------------
 'wood':1,2 'wooden':3 | 'knife':1 'knive':2 | 'ran':3 'run':1,2 | 'organ':1,2
```

"woods" becomes `wood`, but **"wooden" stays a different word**. So does "knives", and irregular forms such as "ran". In the other direction, an organ and organic cotton become the same lexeme. For most product searches, that's good enough. You'll see in section 11 how to help with "wood".

### 2.2 `'english'` or `'simple'`

The first argument is the **configuration**: which rules apply. `'simple'` has almost none:

```sql
SELECT to_tsvector('simple', 'The handmade ceramic mugs are running on the warm table');
```

```
                                        to_tsvector
--------------------------------------------------------------------------------------------
 'are':5 'ceramic':3 'handmade':2 'mugs':4 'on':7 'running':6 'table':10 'the':1,8 'warm':9
```

Lowercase and positions, but no stop words and no stemming.

- **`'english'`** (and `'german'`, `'french'`, `'arabic'`, `'hindi'`, … see `\dF`) for text in that language: names, descriptions, reviews.
- **`'simple'`** for SKUs, codes and people's names, and for languages without a configuration. **Bangla** is one of those: `to_tsvector('simple', 'কাঠের টেবিল ল্যাম্প')` splits the words correctly, and a search for `টেবিল` finds them, but only in exactly that form.

That's why migration 010 uses `'english'` for `name` and `description` and `'simple'` for `sku`.

### 2.3 `ts_debug`: why did (or didn't) this match?

```sql
SELECT alias, token, lexemes
FROM   ts_debug('english', 'Handmade mugs, 350ml, KIT-MUG-350')
WHERE  alias <> 'blank';
```

```
      alias      |  token   |  lexemes
-----------------+----------+-----------
 asciiword       | Handmade | {handmad}
 asciiword       | mugs     | {mug}
 numword         | 350ml    | {350ml}
 asciihword      | KIT-MUG  | {kit-mug}
 hword_asciipart | KIT      | {kit}
 hword_asciipart | MUG      | {mug}
 uint            | 350      | {350}
```

Before stemming, a **parser** cuts the text into tokens of different kinds. Two results matter for a shop:

- **`350ml` is one word.** A search for "350 ml" with a space doesn't find it.
- **Hyphenated words are stored whole and in parts.** `KIT-MUG-350` gives `kit-mug`, `kit`, `mug` and `350`, so that customers can search for any of them.

---

## 3. `tsquery`: a prepared question

A **`tsquery`** contains lexemes too, connected with `&` (and), `|` (or), `!` (not) and `<->` (directly followed by). The operator **`@@`** asks whether a document matches:

```sql
SELECT to_tsvector('english', 'Table Lamps') @@ to_tsquery('english', 'lamp')          AS lamp,
       to_tsvector('english', 'Table Lamps') @@ to_tsquery('english', 'lamp & desk')   AS lamp_and_desk,
       to_tsvector('english', 'Table Lamps') @@ to_tsquery('english', 'lamp & !desk')  AS lamp_not_desk;
```

```
 lamp | lamp_and_desk | lamp_not_desk
------+---------------+---------------
 t    | f             | t
```

### 3.1 ⚠️ Both sides need the same configuration

```sql
SELECT to_tsvector('english', 'Table Lamps') @@ plainto_tsquery('simple',  'lamps') AS mixed,
       to_tsvector('english', 'Table Lamps') @@ plainto_tsquery('english', 'lamps') AS same;
```

```
 mixed | same
-------+------
 f     | t
```

The document contains `lamp`. The `'simple'` query looks for `lamps`. There's no error, just no result. Keep this in mind for section 4.4.

### 3.2 Phrases

Thanks to the positions, PostgreSQL knows whether words stand next to each other:

```sql
SELECT to_tsvector('english', 'Warm LED white') @@ to_tsquery('english', 'warm & white')   AS both_words,
       to_tsvector('english', 'Warm LED white') @@ to_tsquery('english', 'warm <-> white') AS adjacent,
       to_tsvector('english', 'Warm LED white') @@ to_tsquery('english', 'warm <2> white') AS two_apart;
```

```
 both_words | adjacent | two_apart
------------+----------+-----------
 t          | f        | t
```

---

## 4. From the search box to a `tsquery`

### 4.1 `to_tsquery` isn't for users

`to_tsquery` expects its operators. A customer who types two words gets an error:

```sql
SELECT to_tsquery('english', 'warm white');
```

```
ERROR:  syntax error in tsquery: "warm white"
```

Use it only for queries that your own code builds, as in section 10.

### 4.2 The four functions

| Function | `warm white` becomes | For user input? |
|---|---|---|
| `to_tsquery` | an error | ❌ |
| `plainto_tsquery` | `'warm' & 'white'` | ✅ All words, no operators |
| `phraseto_tsquery` | `'warm' <-> 'white'` | ✅ Exact phrase |
| **`websearch_to_tsquery`** | `'warm' & 'white'` | ✅ **The search bar's choice** |

### 4.3 `websearch_to_tsquery`

It understands what people know from search engines:

```sql
SELECT typed, websearch_to_tsquery('english', typed) AS query
FROM   (VALUES ('warm white'), ('lamp OR light'), ('light -string'), ('"warm white"'),
               ('100% cotton & (45x45)!!'), ('"unfinished quote')) AS t(typed);
```

```
          typed          |           query
-------------------------+----------------------------
 warm white              | 'warm' & 'white'
 lamp OR light           | 'lamp' | 'light'
 light -string           | 'light' & !'string'
 "warm white"            | 'warm' <-> 'white'
 100% cotton & (45x45)!! | '100' & 'cotton' & '45x45'
 "unfinished quote       | 'unfinish' <-> 'quot'
```

Words are combined with **and**, `OR` means or, `-` excludes, quotes make a phrase. Everything else is ignored. **It never raises an error**, whatever the customer types.

The first real search:

```sql
SELECT sku, name, description
FROM   products
WHERE  is_published
AND    search_vec @@ websearch_to_tsquery('english', 'lamps')
ORDER  BY sku;
```

```
     sku     |    name    |  description
-------------+------------+----------------
 LGT-LMP-DSK | Desk Lamp  | Adjustable arm
 LGT-LMP-TBL | Table Lamp | Warm white LED
```

### 4.4 ⚠️ Two products can't be found by their SKU

SKUs are in `search_vec`, so the search bar should find them. Test it with all 18, unpublished ones included: which product is **not** found by its own SKU?

```sql
SELECT sku, websearch_to_tsquery('english', sku) AS query
FROM   products
WHERE  NOT search_vec @@ websearch_to_tsquery('english', sku);
```

```
     sku     |                   query
-------------+--------------------------------------------
 KIT-JAR-GLS | 'kit-jar-gl' <-> 'kit' <-> 'jar' <-> 'gls'
 DEC-VAS-TER | 'dec-vas-t' <-> 'dec' <-> 'vas' <-> 'ter'
```

It's the trap from section 3.1. The document contains the SKU in `'simple'` form, `kit-jar-gls` and `dec-vas-ter`. The query was made with `'english'`, which took "s" and "er" for word endings and looks for `kit-jar-gl` and `dec-vas-t`. The other 16 only work because the stemmer happens to leave them alone.

You might combine both configurations: `websearch_to_tsquery('english', $1) || websearch_to_tsquery('simple', $1)` (`||` means "or" here). That finds the SKUs, but it breaks exclusion. For `light -strings`, the English query excludes `string` as it should. The simple one excludes only the exact word `strings`, matches `LED String Lights`, and brings it back.

A SKU isn't language. Compare it as what it is, an exact code:

```sql
SELECT sku, name
FROM   products
WHERE  is_published
AND   (search_vec @@ websearch_to_tsquery('english', 'kit-jar-gls')
       OR sku = upper(trim('kit-jar-gls')));
```

```
     sku     |       name
-------------+-------------------
 KIT-JAR-GLS | Glass Storage Jar
```

On a large table, PostgreSQL can combine the GIN index for the first condition with the unique index on `sku` for the second.

### 4.5 Empty searches

What if the customer types only stop words, or only an exclusion?

```sql
SELECT count(*) FROM products WHERE search_vec @@ websearch_to_tsquery('english', 'the');
SELECT count(*) FROM products WHERE search_vec @@ websearch_to_tsquery('english', '-lamp');
```

```
NOTICE:  text-search query contains only stop words or doesn't contain lexemes, ignored
 count
-------
     0

 count
-------
    16
```

An empty query matches **nothing**. A query that only excludes matches almost **everything**. `numnode(query) = 0` recognizes the first case. The application should then show the normal product list instead of "0 results".

---

## 5. Ranking

### 5.1 Weights

Each lexeme can carry a weight, `A`, `B`, `C` or `D` (the default). In migration 010, `setweight` marks the name with `A`, the description with `B` and the SKU with `C`. `||` joins the three parts and moves the positions along.

Now you can read `'led':1A,10C`: "led" is the first word, in the name, and the tenth, in the SKU.

**`ts_rank`** turns that into a number:

```sql
SELECT sku, name, description, round(ts_rank(search_vec, q)::numeric, 4) AS rank
FROM   products, websearch_to_tsquery('english', 'led') AS q
WHERE  is_published
AND    search_vec @@ q
ORDER  BY rank DESC, id;
```

```
     sku     |       name        |   description   |  rank
-------------+-------------------+-----------------+--------
 LGT-STR-LED | LED String Lights | 10m, warm white | 0.6383
 LGT-LMP-TBL | Table Lamp        | Warm white LED  | 0.2432
```

`LED String Lights` has the word in its name, the lamp only in the description. (`FROM products, websearch_to_tsquery(…) AS q` gives the query a name, so that you don't have to write it twice.)

### 5.2 What the number means

The rank has **no fixed scale**. 0.64 isn't "64 % relevant", and you can't compare ranks of different searches. Use it only for sorting.

You can change how much each weight counts. **The order is `{D, C, B, A}`**, with A last. The default is `{0.1, 0.2, 0.4, 1.0}`. Doubling the description's:

```sql
SELECT sku,
       round(ts_rank(search_vec, q)::numeric, 4)                         AS default_rank,
       round(ts_rank('{0.1, 0.2, 0.8, 1.0}', search_vec, q)::numeric, 4) AS description_doubled
FROM   products, websearch_to_tsquery('english', 'led') AS q
WHERE  is_published
AND    search_vec @@ q
ORDER  BY default_rank DESC;
```

```
     sku     | default_rank | description_doubled
-------------+--------------+---------------------
 LGT-STR-LED |       0.6383 |              0.6383
 LGT-LMP-TBL |       0.2432 |              0.4863
```

### 5.3 Repeating a word

More matches give a higher rank. Sellers find that out quickly. Three descriptions for "lamp":

```sql
SELECT doc,
       round(ts_rank(v, q)::numeric, 3)    AS plain,
       round(ts_rank(v, q, 1)::numeric, 3) AS by_length
FROM  (VALUES
        ('Desk Lamp',                          setweight(to_tsvector('english', 'Desk Lamp'), 'A')),
        ('Bulb + "for your lamp"',             setweight(to_tsvector('english', 'Bulb'), 'A') ||
                                               setweight(to_tsvector('english', 'for your lamp'), 'B')),
        ('Bulb + "lamp lamp lamp …" (10 x)',   setweight(to_tsvector('english', 'Bulb'), 'A') ||
                                               setweight(to_tsvector('english', repeat('lamp ', 10)), 'B'))
      ) AS t(doc, v), to_tsquery('english', 'lamp') AS q
ORDER  BY plain DESC;
```

```
               doc                | plain | by_length
----------------------------------+-------+-----------
 Desk Lamp                        | 0.608 |     0.384
 Bulb + "lamp lamp lamp …" (10 x) | 0.377 |     0.105
 Bulb + "for your lamp"           | 0.243 |     0.153
```

The third argument is a set of flags for **normalization**. `1` divides by the logarithm of the document's length, `2` by the length itself. With `1`, the stuffed description falls behind the honest one.

There's a second function, `ts_rank_cd` (cover density), which rewards words that stand close together. The two can disagree. For "warm white led":

```sql
SELECT sku, name, description,
       round(ts_rank(search_vec, q)::numeric, 2)    AS ts_rank,
       round(ts_rank_cd(search_vec, q)::numeric, 2) AS ts_rank_cd
FROM   products, websearch_to_tsquery('english', 'warm white led') AS q
WHERE  is_published
AND    search_vec @@ q
ORDER  BY sku;
```

```
     sku     |       name        |   description   | ts_rank | ts_rank_cd
-------------+-------------------+-----------------+---------+------------
 LGT-LMP-TBL | Table Lamp        | Warm white LED  |    0.78 |       0.40
 LGT-STR-LED | LED String Lights | 10m, warm white |    0.95 |       0.20
```

`ts_rank` prefers the lights, with "LED" in the name. `ts_rank_cd` prefers the lamp, whose description contains the three words side by side. Neither is wrong. Try your customers' most frequent searches with both and look at the results.

Neither of them knows how **rare** a word is: a match on "white" counts as much as one on "terracotta". Dedicated search engines do that better.

### 5.4 A shop isn't a library

A perfect match that's sold out is a bad first result. Combine the rank with what the shop knows, and always end with a unique column, because equal ranks are common:

```sql
SELECT sku, name, stock, round(ts_rank(search_vec, q)::numeric, 4) AS rank
FROM   products, websearch_to_tsquery('english', 'mug OR jar OR rug OR lamp') AS q
WHERE  is_published
AND    search_vec @@ q
ORDER  BY (stock > 0) DESC, rank DESC, id;
```

```
     sku     |       name        | stock |  rank
-------------+-------------------+-------+--------
 KIT-MUG-350 | Ceramic Mug       |   120 | 0.1596
 LGT-LMP-TBL | Table Lamp        |    22 | 0.1520
 LGT-LMP-DSK | Desk Lamp         |    18 | 0.1520
 KIT-JAR-GLS | Glass Storage Jar |     0 | 0.1596
 DEC-RUG-JUT | Jute Rug          |     0 | 0.1596
```

---

## 6. Highlighting

**`ts_headline`** marks the matches in the **original text**:

```sql
SELECT sku,
       ts_headline('english', concat_ws(': ', name, description), q,
                   'StartSel=<mark>, StopSel=</mark>') AS snippet
FROM   products, websearch_to_tsquery('english', 'warm white') AS q
WHERE  is_published
AND    search_vec @@ q
ORDER  BY ts_rank(search_vec, q) DESC, id;
```

```
     sku     |                           snippet
-------------+--------------------------------------------------------------
 LGT-LMP-TBL | Table Lamp: <mark>Warm</mark> <mark>white</mark> LED
 LGT-STR-LED | LED String Lights: 10m, <mark>warm</mark> <mark>white</mark>
```

For longer texts, it cuts out a piece. `MaxWords` and `MinWords` set its length, and `MaxFragments=2` allows two pieces, joined with `…`:

```sql
SELECT ts_headline('english',
         'Warm light for the desk. The lamp has an adjustable arm and a solid base made of steel. It comes with a two meter cable, a bulb and a manual. Our lamps are made by hand in Dhaka, tested, and packed in recycled paper.',
         to_tsquery('english', 'lamp'),
         'StartSel=[, StopSel=], MaxFragments=2, MaxWords=10, MinWords=5') AS snippet;
```

```
                                                   snippet
--------------------------------------------------------------------------------------------------------------
 desk. The [lamp] has an adjustable arm and a solid ... manual. Our [lamps] are made by hand in Dhaka, tested
```

### 6.1 ⚠️ The output isn't safe HTML

Sellers write the descriptions. What if one contains HTML?

```sql
SELECT ts_headline('english',
         'A <script>alert(1)</script> warm lamp <img src=x onerror=alert(1)>',
         to_tsquery('english', 'lamp'), 'StartSel=<mark>, StopSel=</mark>') AS snippet;
```

```
                             snippet
------------------------------------------------------------------
 A  alert(1)  warm <mark>lamp</mark> <img src=x onerror=alert(1)>
```

The `<script>` tags disappeared, which looks as if PostgreSQL took care of it. It didn't: the `<img … onerror=…>` came through and **runs in the customer's browser**. Removing tags is a side effect of the parser, not a protection.

So use harmless markers, such as `StartSel=[[, StopSel=]]`. In the application, escape the whole string as HTML, and only then replace `[[` and `]]` with `<mark>` and `</mark>`.

---

## 7. Why a generated column

### 7.1 Trap 1: `NULL` removes the whole product

Without `coalesce`, this is what happens to products with no description:

```sql
SELECT count(*) AS products,
       count(*) FILTER (WHERE to_tsvector('english', name || ' ' || description) IS NULL) AS not_searchable
FROM   products;
```

```
 products | not_searchable
----------+----------------
       18 |              6
```

Anything joined with `NULL` is `NULL` (Lesson 5.4). A third of the catalog couldn't be found any more, **not even by name**. Use `coalesce(column, '')` for every column that can be `NULL`.

### 7.2 Trap 2: the configuration must be explicit

```sql
ALTER TABLE products
    ADD COLUMN bad_vec tsvector GENERATED ALWAYS AS (to_tsvector(name)) STORED;
```

```
ERROR:  generation expression is not immutable
```

With one argument, `to_tsvector` uses the setting `default_text_search_config`, which can be different in every session. A stored value can't depend on that. With `'english'`, the expression always gives the same result.

### 7.3 It keeps itself up to date

```sql
BEGIN;
UPDATE products SET name = 'Porcelain Mug' WHERE sku = 'KIT-MUG-350' RETURNING search_vec;
UPDATE products SET search_vec = '' WHERE sku = 'KIT-MUG-350';
ROLLBACK;
```

```
                                           search_vec
-------------------------------------------------------------------------------------------------
 '350':9C '350ml':5B 'handmad':3B 'kit':7C 'kit-mug':6C 'mug':2A,8C 'porcelain':1A 'stonewar':4B

ERROR:  column "search_vec" can only be updated to DEFAULT
DETAIL:  Column "search_vec" is a generated column.
```

`ceram` is gone and `porcelain` is there. Nobody can forget to update the column, and nobody can write something else into it.

---

## 8. How fast is it?

18 products don't show anything. Make a table with 200,000, with words that repeat as in a real catalog, and one rare word, "walnut", in 40 of them:

```sql
SELECT setseed(0.42);

CREATE TABLE lab_products (
    id          int GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name        text NOT NULL,
    description text
);
INSERT INTO lab_products (name, description)
SELECT (ARRAY['Handmade','Modern','Vintage','Small','Large','Classic','Rustic','Elegant'])[1 + floor(random()*8)::int] || ' ' ||
       (ARRAY['Ceramic','Bamboo','Steel','Wooden','Glass','Cotton','Jute','Copper'])[1 + floor(random()*8)::int] || ' ' ||
       (ARRAY['Mug','Tray','Kettle','Lamp','Vase','Basket','Rug','Clock','Frame','Bowl'])[1 + floor(random()*10)::int],
       (SELECT string_agg((ARRAY['warm','white','soft','natural','kitchen','living','room','gift','design','color',
                                 'durable','simple','table','light','garden','family','daily','quality','craft','village',
                                 'artisan','finish','surface','clean','water','heat','safe','box','set','piece'])
                          [1 + floor(power(random(), 1.5) * 30)::int], ' ')
        FROM   generate_series(1, 25) WHERE g > 0)
       || CASE WHEN g % 5000 = 0 THEN ' with walnut handle' ELSE '' END
FROM   generate_series(1, 200000) AS g;
VACUUM ANALYZE lab_products;
```

### 8.1 `ILIKE`

```sql
EXPLAIN (ANALYZE)
SELECT id FROM lab_products
WHERE  name ILIKE '%walnut%' OR description ILIKE '%walnut%';
```

```
 Gather  (cost=1000.00..7629.00 rows=40 width=4) (actual time=7.428..105.829 rows=40.00 loops=1)
   Workers Planned: 2
   Workers Launched: 2
   Buffers: shared hit=5375
   ->  Parallel Seq Scan on lab_products  (cost=0.00..6625.00 rows=17 width=4) (actual time=5.471..94.650 rows=13.33 loops=3)
         Filter: ((name ~~* '%walnut%'::text) OR (description ~~* '%walnut%'::text))
         Rows Removed by Filter: 66653
         Buffers: shared hit=5375
 Execution Time: 105.848 ms
```

PostgreSQL reads all 200,000 products, with three processes at once. Without parallel workers, it took 270 ms.

### 8.2 Generated column and GIN index

```sql
ALTER TABLE lab_products ADD COLUMN search_vec tsvector
    GENERATED ALWAYS AS (
        setweight(to_tsvector('english', coalesce(name, '')), 'A') ||
        setweight(to_tsvector('english', coalesce(description, '')), 'B')
    ) STORED;
CREATE INDEX lab_products_search_idx ON lab_products USING gin (search_vec);
VACUUM ANALYZE lab_products;

EXPLAIN (ANALYZE)
SELECT id FROM lab_products
WHERE  search_vec @@ websearch_to_tsquery('english', 'walnut');
```

```
 Bitmap Heap Scan on lab_products  (cost=59.16..3122.47 rows=1000 width=4) (actual time=0.010..0.022 rows=40.00 loops=1)
   Recheck Cond: (search_vec @@ '''walnut'''::tsquery)
   Heap Blocks: exact=40
   Buffers: shared hit=42
   ->  Bitmap Index Scan on lab_products_search_idx  (cost=0.00..58.91 rows=1000 width=0) (actual time=0.005..0.005 rows=40.00 loops=1)
         Index Cond: (search_vec @@ '''walnut'''::tsquery)
         Index Searches: 1
         Buffers: shared hit=2
 Execution Time: 0.029 ms
```

**About 100 ms → 0.03 ms.** The **GIN** index (Lesson 6.1) has an entry for each lexeme, with the list of rows that contain it. PostgreSQL looks up `walnut` and reads the 40 products.

> ⚠️ Adding a stored generated column **rewrites the table**, and nobody can read or write it meanwhile. It took 4 seconds here. On ShopNest's 18 products that's nothing, but on a live table with millions of rows it's an outage. Lesson 12.4 shows how to do it in steps.

### 8.3 The cost

The table grew from 42 MB to 99 MB, because the vectors are longer than the texts they come from. The index is small, 5 MB, thanks to the small vocabulary. And each change of a product has to compute the vector and update the index (Lesson 9.3).

You could save the column and index the expression instead: `USING gin (to_tsvector('english', name || ' ' || coalesce(description, '')))`. Finding rows is as fast. But ranking needs the vector of **every match**, and has to compute it again each time. The 20 best results for "ceramic lamp" out of 2,484 matches:

| | Time |
|---|---:|
| Stored column | **3.6 ms** |
| Index on the expression | 49.5 ms |

If you rank, store it.

### 8.4 Common words stay expensive

```sql
EXPLAIN (ANALYZE)
SELECT id, name
FROM   lab_products, websearch_to_tsquery('english', 'warm') AS q
WHERE  search_vec @@ q
ORDER  BY ts_rank(search_vec, q) DESC, id
LIMIT  20;
```

```
 Limit  (cost=16921.29..16923.62 rows=20 width=27) (actual time=33.051..36.269 rows=20.00 loops=1)
   Buffers: shared hit=10458 read=2244
   ->  Gather Merge  (cost=16921.29..38733.83 rows=187286 width=27) (actual time=33.050..36.265 rows=20.00 loops=1)
         Workers Planned: 2
         Workers Launched: 2
         Buffers: shared hit=10458 read=2244
         ->  Sort  (cost=15921.27..16116.36 rows=78036 width=27) (actual time=24.812..24.813 rows=16.67 loops=3)
               Sort Key: (ts_rank(lab_products.search_vec, '''warm'''::tsquery)) DESC, lab_products.id
               Sort Method: top-N heapsort  Memory: 27kB
               Buffers: shared hit=10458 read=2244
               Worker 0:  Sort Method: top-N heapsort  Memory: 27kB
               Worker 1:  Sort Method: top-N heapsort  Memory: 27kB
               ->  Parallel Seq Scan on lab_products  (cost=0.00..13844.76 rows=78036 width=27) (actual time=0.038..18.123 rows=62345.33 loops=3)
                     Filter: (search_vec @@ '''warm'''::tsquery)
                     Rows Removed by Filter: 4321
                     Buffers: shared hit=10364 read=2244
 Execution Time: 36.286 ms
```

"warm" is in 94 % of the products, so the planner rightly ignores the index. And `LIMIT 20` doesn't help either: to know the 20 best, PostgreSQL has to **rank all matches**. A GIN index can find rows, but it can't return them by rank. If your customers often search for such words, add a filter (category, price) that narrows it down.

### 8.5 `ts_headline` belongs after `LIMIT`

`ts_headline` has to read and parse the original text again, so call it only for the rows you show. For a plain `ORDER BY … LIMIT 20`, PostgreSQL does that by itself: it recognizes the function as expensive and runs it after the sort. The search for "ceramic lamp" with headlines took 4 ms. But as soon as something forces the function to run earlier, such as `DISTINCT` or a `MATERIALIZED` CTE, it ran for all 2,484 matches and took **41 ms**.

Don't leave it to chance. Pick the page first, then highlight:

```sql
WITH page AS (
    SELECT p.id, p.sku, p.name, p.description, q,
           ts_rank(p.search_vec, q)            AS rank,
           p.sku = upper(trim('warm white'))   AS is_sku,
           p.stock > 0                         AS in_stock
    FROM   products p, websearch_to_tsquery('english', 'warm white') AS q
    WHERE  p.is_published
    AND   (p.search_vec @@ q OR p.sku = upper(trim('warm white')))
    ORDER  BY is_sku DESC, in_stock DESC, rank DESC, p.id
    LIMIT  20
)
SELECT sku, name, ts_headline('english', coalesce(description, ''), q, 'StartSel=[[, StopSel=]]') AS snippet
FROM   page
ORDER  BY is_sku DESC, in_stock DESC, rank DESC, id;
```

```
     sku     |       name        |         snippet
-------------+-------------------+-------------------------
 LGT-LMP-TBL | Table Lamp        | [[Warm]] [[white]] LED
 LGT-STR-LED | LED String Lights | 10m, [[warm]] [[white]]
```

**This is ShopNest's search query**, with everything from this lesson: safe input, the exact SKU first, products in stock before the others, and safe markers. In the application, `$1` takes the place of `'warm white'`.

```sql
DROP TABLE lab_products;
```

---

## 9. GIN or GiST?

GiST indexes work for `tsvector` too, and you'll read recommendations to use them for tables with many writes. Start with **GIN**. It answers from exact lists, while GiST has to check candidates in the table. Lesson 9.3 measures both, including the cost of writing.

---

## 10. Autocomplete

### 10.1 Prefixes

While the customer is still typing, the last word isn't finished. In `to_tsquery`, **`:*`** matches every lexeme that starts with it:

```sql
SELECT sku, name, description
FROM   products
WHERE  is_published
AND    search_vec @@ to_tsquery('english', 'sto:*')
ORDER  BY sku;
```

```
     sku      |       name        |        description
--------------+-------------------+---------------------------
 KIT-JAR-GLS  | Glass Storage Jar |
 KIT-KETL-STL | Steel Kettle      | Stovetop, 1.5L
 KIT-MUG-350  | Ceramic Mug       | Handmade stoneware, 350ml
```

"Storage", "Stovetop" and "stoneware". The GIN index supports it.

### 10.2 ⚠️ The mug that disappears

Watch what a customer sees while typing "ceramic", letter by letter:

```sql
SELECT typed, to_tsquery('english', typed || ':*') AS query,
       (SELECT string_agg(name, ', ') FROM products
        WHERE  is_published AND search_vec @@ to_tsquery('english', typed || ':*')) AS found
FROM   (VALUES ('cer'), ('ceram'), ('cerami'), ('ceramic')) AS t(typed);
```

```
  typed  |   query    |    found
---------+------------+-------------
 cer     | 'cer':*    | Ceramic Mug
 ceram   | 'ceram':*  | Ceramic Mug
 cerami  | 'cerami':* |
 ceramic | 'ceram':*  | Ceramic Mug
```

At `cerami`, **the mug is gone**, and one letter later it's back. The document contains the stem `ceram`. `ceramic` is stemmed to `ceram`, too. But `cerami` isn't a word, so it stays as it is, and `ceram` doesn't start with `cerami`.

Unfinished words and stemming don't go together. For autocomplete, use `'simple'` on both sides, on the name only:

```sql
SELECT typed,
       (SELECT string_agg(name, ', ') FROM products
        WHERE  is_published
        AND    to_tsvector('simple', name) @@ to_tsquery('simple', typed || ':*')) AS found
FROM   (VALUES ('cer'), ('ceram'), ('cerami'), ('ceramic')) AS t(typed);
```

```
  typed  |    found
---------+-------------
 cer     | Ceramic Mug
 ceram   | Ceramic Mug
 cerami  | Ceramic Mug
 ceramic | Ceramic Mug
```

It also solves another problem: with `'english'`, `so:*` is empty, because "so" is a stop word. A customer on the way to "sofa" would see nothing. On a large table, add an index on the same expression: `USING gin (to_tsvector('simple', name))`.

### 10.3 Building the query safely

`to_tsquery` raises errors, so clean the input first: replace everything but letters and digits with spaces, join the words with `&`, and put `:*` after the **last** one only. The others are finished.

```sql
SELECT typed,
       to_tsquery('simple',
           nullif(regexp_replace(trim(regexp_replace(typed, '[^[:alnum:]]+', ' ', 'g')), ' ', ' & ', 'g'), '')
           || ':*') AS query
FROM   (VALUES ('storage j'), ('hand-p'), ('  mug!!'), ('''; DROP TABLE'), ('!!')) AS t(typed);
```

```
     typed     |       query
---------------+--------------------
 storage j     | 'storage' & 'j':*
 hand-p        | 'hand' & 'p':*
   mug!!       | 'mug':*
 '; DROP TABLE | 'drop' & 'table':*
 !!            |
```

For input without any letters, the result is `NULL`, which matches nothing. Start only after two or three letters: `s:*` matches a large part of any catalog, and that's slow without being useful.

---

## 11. Searching more than the product's own text

### 11.1 JSONB attributes

A customer searches for "wood". The wall clock and the photo frame are made of it, but only `attributes` says so (Lesson 6.1). And `Wooden Spoon Set` isn't found either, because "wooden" isn't "wood" (section 2.1). Add the material to the vector:

```sql
SELECT count(*) FROM products
WHERE  is_published AND search_vec @@ websearch_to_tsquery('english', 'wood');

SELECT sku, name, attributes ->> 'material' AS material
FROM   products
WHERE  is_published
AND   (search_vec || setweight(to_tsvector('english', coalesce(attributes ->> 'material', '')), 'C'))
       @@ websearch_to_tsquery('english', 'wood')
ORDER  BY sku;
```

```
 count
-------
     0

     sku     |       name       | material
-------------+------------------+----------
 DEC-CLK-WAL | Wall Clock       | wood
 DEC-FRM-A4  | Photo Frame      | wood
 KIT-SPN-SET | Wooden Spoon Set | wood
```

From 0 to all three. `attributes` is in the same row, so this could go into the generated column. As written here, it can't use the index.

### 11.2 Categories and tags

"kitchen" finds nothing, either: it's the name of the **category**, in another table. A generated column can only use its own row:

```sql
ALTER TABLE products ADD COLUMN bad_vec tsvector GENERATED ALWAYS AS (
    to_tsvector('english', name || (SELECT c.name FROM categories c WHERE c.id = category_id))) STORED;
```

```
ERROR:  cannot use subquery in column generation expression
```

For a small catalog, join and combine in the query:

```sql
SELECT p.sku, p.name, c.name AS category
FROM   products p
JOIN   categories c ON c.id = p.category_id
WHERE  p.is_published
AND   (p.search_vec || setweight(to_tsvector('english', c.name), 'C'))
       @@ websearch_to_tsquery('english', 'kitchen steel');
```

```
     sku      |     name     | category
--------------+--------------+----------
 KIT-KETL-STL | Steel Kettle | Kitchen
```

For a large one, the combined vector has to be stored somewhere:

- a **materialized view** with products, category and tags, refreshed regularly (Lesson 7.3), or
- a normal `tsvector` column that **triggers** on all the tables keep up to date (Lesson 8.3).

Start with the generated column. Go further when customers really search for categories.

---

## 12. What full-text search can't do

| Customer types | Expected | Why it fails | Solution |
|---|---|---|---|
| `cermaic mug`, `ketle` | Ceramic Mug, Steel Kettle | A **typo** is a different word | `pg_trgm` (Lesson 16.2) |
| `ware`, `45x45` | stoneware, 45x45cm | It finds words and beginnings of words, not **parts** | `pg_trgm`, which also makes `ILIKE '%ware%'` fast |
| `ozturk` | Öztürk | **Accents** make a different word | `unaccent` (Lesson 16.2) |
| `couch`, `cozy gift` | sofa, wool blanket | It knows words, not **meaning** | Embeddings with `pgvector` (Lesson 16.3) |

In the second row, `ILIKE` was better: `%45x45%` finds the cushion cover, and full-text search doesn't. They answer different questions.

Together with `pg_trgm`, this is enough for many shops, without a second system that has to be kept in sync. A dedicated search engine is worth it for very large catalogs, or when search with live counts for every filter is the core of the business.

---

## 13. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| User input in `to_tsquery` | `syntax error in tsquery` as soon as someone types two words | `websearch_to_tsquery` |
| Different configurations on the two sides | No error, missing results | The same one on both sides |
| Searching SKUs through `'english'` | Some SKUs aren't found | `OR sku = upper(trim($1))` |
| No `coalesce` | Products without a description can't be found at all | `coalesce(column, '')` |
| `to_tsvector(name)` without a configuration | `generation expression is not immutable` | `to_tsvector('english', name)` |
| Weights in the order A, B, C, D | The name counts least | `{D, C, B, A}` |
| Showing `ts_headline`'s output as HTML | Sellers can run scripts in customers' browsers | Neutral markers, escape, then replace |
| Autocomplete with `'english'` | Results come and go while typing | `'simple'` on both sides |
| `ts_headline` before `LIMIT` | 10 times slower | Pick the page first |
| No unique column at the end of `ORDER BY` | Products appear twice or never when paging | `…, rank DESC, id` |

---

## 14. Exercises

**Q1.** Search the published products for lights, but without string lights. Write it as the customer would type it.

**Q2.** Without running it: what does `to_tsvector('english', 'The Mugs and the MUG')` return? Then check.

**Q3.** Show the published products for "light OR lamp" with their rank. Why do all four have the same rank, and what follows for `ORDER BY`?

**Q4.** A customer searches for "350 ml" and doesn't find the mug. Use `ts_debug` to explain it. What could you do?

**Q5.** Find all products that have "led" **in the name**, and not only in the description, using `search_vec`. (Hint: `to_tsquery('english', 'led:A')`.)

**Q6.** A colleague suggests using `'english'` for the SKU in migration 010, so that section 4.4's problem disappears. Test the idea with the SKUs `KIT-JAR-GLS` and `IN-THE-CUPS`. What's the disadvantage?

**Q7.** Which are the most frequent lexemes in the catalog? Use `ts_stat('SELECT search_vec FROM shop.products')`. What does the result tell you about the SKUs?

**Q8.** The search has to include tags ("gift", "eco"). Write a query for "eco kitchen" that combines product, category and tags. How would you make it fast for 500,000 products?

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.**

```sql
SELECT sku, name FROM products
WHERE  is_published
AND    search_vec @@ websearch_to_tsquery('english', 'light -string');
```

```
     sku     |         name
-------------+----------------------
 LGT-PND-RTN | Rattan Pendant Light
```

**A2.**

```sql
SELECT to_tsvector('english', 'The Mugs and the MUG');
```

```
 to_tsvector
-------------
 'mug':2,5
```

One lexeme with two positions. "The" and "and" are stop words, but they count for the positions.

**A3.**

```sql
SELECT sku, name, round(ts_rank(search_vec, q)::numeric, 4) AS rank
FROM   products, websearch_to_tsquery('english', 'light OR lamp') AS q
WHERE  is_published AND search_vec @@ q
ORDER  BY rank DESC, id;
```

```
     sku     |         name         |  rank
-------------+----------------------+--------
 LGT-LMP-TBL | Table Lamp           | 0.3040
 LGT-PND-RTN | Rattan Pendant Light | 0.3040
 LGT-LMP-DSK | Desk Lamp            | 0.3040
 LGT-STR-LED | LED String Lights    | 0.3040
```

Each has exactly one of the two words, once, in the name. Without `id` at the end, their order could change from one page to the next.

**A4.** `350ml` is a single token (`numword`), while "350 ml" gives `'350' & 'ml'`. `350` matches, because of the SKU, but `ml` isn't in the document. You could write units with a space in the data, or remove the space from the search text in the application: `regexp_replace($1, '(\d+)\s+(ml|cm|l)\M', '\1\2', 'gi')`.

**A5.**

```sql
SELECT sku, name FROM products
WHERE  search_vec @@ to_tsquery('english', 'led:A');
```

```
     sku     |       name
-------------+-------------------
 LGT-STR-LED | LED String Lights
```

**A6.**

```sql
SELECT to_tsvector('english', 'KIT-JAR-GLS') @@ websearch_to_tsquery('english', 'KIT-JAR-GLS') AS found,
       to_tsvector('english', 'IN-THE-CUPS') AS english,
       to_tsvector('simple',  'IN-THE-CUPS') AS simple;
```

```
 found |        english         |                 simple
-------+------------------------+-----------------------------------------
 t     | 'cup':4 'in-the-cup':1 | 'cups':4 'in':2 'in-the-cups':1 'the':3
```

Complete SKUs would be found, since both sides are changed in the same way. But parts that happen to be stop words disappear (`IN`, `THE`), and different codes can become the same: `CUPS` and `CUP`. For a code, an exact comparison is right.

**A7.**

```sql
SELECT word, ndoc, nentry
FROM   ts_stat('SELECT search_vec FROM shop.products')
ORDER  BY ndoc DESC, word
LIMIT  6;
```

```
 word | ndoc | nentry
------+------+--------
 kit  |    6 |      6
 dec  |    5 |      5
 lgt  |    4 |      4
 tex  |    3 |      3
 lamp |    2 |      2
 led  |    2 |      3
```

`ndoc` is the number of products, `nentry` the number of occurrences. The SKU prefixes are at the top. A search for "kit" returns six kitchen products, and none of them is a kit. That's the price for finding parts of SKUs.

**A8.**

```sql
SELECT p.sku, p.name
FROM   products p
JOIN   categories c ON c.id = p.category_id
CROSS  JOIN LATERAL (
    SELECT coalesce(string_agg(t.name, ' '), '') AS names
    FROM   product_tags pt JOIN tags t ON t.id = pt.tag_id
    WHERE  pt.product_id = p.id
) AS tags
WHERE  p.is_published
AND   (p.search_vec || to_tsvector('english', c.name || ' ' || tags.names))
       @@ websearch_to_tsquery('english', 'eco kitchen')
ORDER  BY p.id;
```

```
     sku      |        name
--------------+---------------------
 KIT-TRAY-BMB | Bamboo Serving Tray
 KIT-SPN-SET  | Wooden Spoon Set
 KIT-JAR-GLS  | Glass Storage Jar
```

This computes the vector for every product in every search. For 500,000 products, store the combined vector in a materialized view with a GIN index if a delay of some minutes is acceptable, or in a column maintained by triggers on `products`, `categories`, `tags` and `product_tags` if it isn't. Renaming a category then has to update all of its products.

</details>

---

## Summary

- Full-text search compares **words**: `tsvector` is the prepared document, `tsquery` the prepared question, `@@` the comparison.
- **`'english'`** removes stop words and endings, **`'simple'`** doesn't. Both sides must use the same one. **SKUs are codes**: compare them exactly.
- User input goes through **`websearch_to_tsquery`**, never through `to_tsquery`.
- **`setweight`** and **`ts_rank`** put matches in the name first. Combine the rank with stock and a unique last column.
- **`ts_headline`** highlights, but its output has to be escaped.
- A **stored generated column with a GIN index** (**migration 010**) took a search on 200,000 products from about 100 ms to 0.03 ms. Frequent words stay slower, since all matches must be ranked.
- Autocomplete uses **`:*`** with `'simple'`, since stemming and unfinished words don't go together.
- Typos, parts of words, accents and meaning need other tools (Lessons 16.2 and 16.3).
- New in the schema: **migration 010** (`products.search_vec` and its GIN index). The seeds are unchanged.

**Next:** [Lesson 7.1: Transactions & ACID](../7_transactions_data_integrity/1_transactions_acid.md). Checkout: taking stock, creating the order and charging the customer. What happens when the second step fails, and how `BEGIN`, `COMMIT` and `ROLLBACK` keep the data correct.
