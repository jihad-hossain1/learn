# Lesson 8.1: Functions (SQL & PL/pgSQL)

> **Level:** Intermediate · **Time:** about 100 minutes · **Needs:** Lessons 1.4 (roles, `search_path`), 5.4 (`COALESCE`), 6.2 (arrays, `unnest`), 6.4 (`flash_sales`, `@>`), 7.1 (transactions), 7.3 (`security_invoker`, `labs/sales_history.sql`)

## What you'll learn

1. Why ShopNest's prices belong in **one function**: three hand-written versions of the same cart gave **53.00, 60.00 and 48.00**
2. **`LANGUAGE sql` functions**: dollar quoting, `STRICT`, `DEFAULT` and named arguments, and **inlining**: `apply_discount` over 100,000 rows cost **16 ms**, exactly as much as writing the formula by hand; the PL/pgSQL twin cost **52 ms**
3. **`LANGUAGE plpgsql`**: `DECLARE`, `IF`/`ELSIF`, `FOR` loops, `RAISE`, and **`SELECT … INTO STRICT`**, which turned a silent `NULL` from a typo'd SKU into an error
4. **Table-returning functions** (`RETURNS TABLE`, `RETURN QUERY`, `RETURN NEXT`) and `LATERAL`: a SQL one was inlined into an index scan (**0.019 ms**), a PL/pgSQL one produced all 20,004 rows first (**5.3 ms**)
5. The price of calling a lookup function **per row**: `effective_price` for 100,000 products took **1.19 s**; the same logic as a join took **32 ms**
6. **Volatility**: a read-only function left at the default `VOLATILE` made a lookup scan 1 million orders (**1,370 ms**); marked `STABLE`, it used the primary key (**0.035 ms**). And what happens when you lie with `IMMUTABLE`: a **stale VAT rate** and an index that found **0 of 20,004** products
7. Traps: **parameter names that shadow columns** (a price for a product that doesn't exist), **signature changes** that create a second function instead of replacing the first, and typmods that functions silently drop
8. **`SECURITY DEFINER`**: a function that returned **999** published products after the caller created a temporary table, and the `SET search_path` that stops it

> 🆕 **New section, new folder:** `level_2/8_programming_in_postgres/`. This lesson adds **migration 013** (`migrations/013_pricing_functions.sql`, section 0). Functions store no data, so `./seeds/reset.sh` keeps working unchanged. Sections 4.3 and 6 load large lab data sets; `./seeds/reset.sh` removes them again.

All timings were measured on PostgreSQL 18.7 in a Podman container on a 12-core machine. Your numbers will differ; the ratios between them are what matter.

---

## 0. Setup: migration 013

Create `migrations/013_pricing_functions.sql`:

```sql
-- migrations/013_pricing_functions.sql
-- Reusable pricing and cart-total functions for ShopNest.

-- 1. Pure math helper: apply a percentage discount and round to cents.
CREATE OR REPLACE FUNCTION shop.apply_discount(
    p_price        numeric,
    p_discount_pct numeric
) RETURNS numeric(10,2)
LANGUAGE sql
IMMUTABLE
STRICT
AS $$
    SELECT round(p_price * (1 - p_discount_pct / 100.0), 2);
$$;

-- 2. Current (or point-in-time) price of a product, including any active flash sale.
CREATE OR REPLACE FUNCTION shop.effective_price(
    p_product_id bigint,
    p_at         timestamptz DEFAULT now()
) RETURNS numeric(10,2)
LANGUAGE sql
STABLE
AS $$
    SELECT shop.apply_discount(p.price, coalesce(f.discount_pct, 0))
    FROM   shop.products p
    LEFT   JOIN shop.flash_sales f
             ON f.product_id = p.id
            AND f.active_during @> p_at
    WHERE  p.id = p_product_id;
$$;

-- 3. Calculate a full cart breakdown: subtotal, flash-sale discount, shipping, grand total.
CREATE OR REPLACE FUNCTION shop.calculate_cart_total(
    p_skus text[],
    p_qtys int[],
    p_at   timestamptz DEFAULT now()
) RETURNS TABLE (
    subtotal    numeric(12,2),
    discount    numeric(12,2),
    shipping    numeric(12,2),
    grand_total numeric(12,2)
)
LANGUAGE plpgsql
STABLE
AS $$
DECLARE
    v_subtotal    numeric(12,2) := 0;
    v_discounted  numeric(12,2) := 0;
    v_shipping    numeric(12,2) := 0;
    v_item_count  int;
    v_found_count int;
BEGIN
    IF p_skus IS NULL OR p_qtys IS NULL
       OR cardinality(p_skus) <> cardinality(p_qtys)
       OR cardinality(p_skus) = 0 THEN
        RAISE EXCEPTION 'p_skus and p_qtys must be non-empty arrays of equal length';
    END IF;

    IF EXISTS (SELECT 1 FROM unnest(p_qtys) AS q WHERE q IS NULL OR q <= 0) THEN
        RAISE EXCEPTION 'All quantities must be positive integers';
    END IF;

    v_item_count := cardinality(p_skus);

    SELECT count(*),
           coalesce(sum(p.price * c.qty), 0),
           coalesce(sum(shop.effective_price(p.id, p_at) * c.qty), 0)
    INTO   v_found_count, v_subtotal, v_discounted
    FROM   unnest(p_skus, p_qtys) AS c(sku, qty)
    JOIN   shop.products p ON p.sku = c.sku
    WHERE  p.is_published;

    IF v_found_count <> v_item_count THEN
        RAISE EXCEPTION 'One or more SKUs were not found or are unpublished';
    END IF;

    -- Free shipping on discounted orders of $50 or more
    IF v_discounted >= 50.00 THEN
        v_shipping := 0.00;
    ELSE
        v_shipping := 5.00;
    END IF;

    RETURN QUERY
    SELECT v_subtotal,
           v_subtotal - v_discounted,
           v_shipping,
           v_discounted + v_shipping;
END;
$$;
```

Sections 2 to 5 take it apart piece by piece. Apply it in a transaction:

```bash
psql -h localhost -U shopnest_app -d shopnest_dev \
     -v ON_ERROR_STOP=1 -1 -f migrations/013_pricing_functions.sql
```

```
CREATE FUNCTION
CREATE FUNCTION
CREATE FUNCTION
```

### 0.1 Finding your functions

psql lists functions with `\df`. Try `\df shop.*` and you get a surprise: **215 rows**. Migration 009 ran `CREATE EXTENSION btree_gist` without saying where, so its 212 helper functions went into the first schema on the `search_path`, which is `shop` (Lesson 17.1 moves them out). Filter by name instead:

```
shopnest_dev=> \df shop.*price*
                                                   List of functions
 Schema |      Name       | Result data type |                       Argument data types                        | Type
--------+-----------------+------------------+------------------------------------------------------------------+------
 shop   | effective_price | numeric          | p_product_id bigint, p_at timestamp with time zone DEFAULT now() | func
```

`\sf shop.apply_discount` prints a function's full definition, and `\ef shop.apply_discount` opens it in your editor.

---

## 1. The ShopNest problem

Three parts of ShopNest compute prices:

- The **storefront** shows each product's price, including any flash sale (Lesson 6.4).
- The **cart page** adds up the items, subtracts flash-sale discounts, and adds 5.00 shipping unless the discounted total is 50.00 or more.
- The **invoice generator** in the admin tool recomputes the same quote for orders taken by phone.

Each was written by a different person, in a different service, from the same spec. Take a wool throw (49.00) and a cotton cushion cover (11.00) on December 18, during the Winter Warmers sale (20% off both):

| Version | What it does | Total |
|---|---|---|
| Cart page | Discount first: 39.20 + 8.80 = 48.00, under 50, so + 5.00 shipping | **53.00** |
| Storefront's cart preview | Forgot flash sales: 60.00, over 50, free shipping | **60.00** |
| Invoice generator | Checked free shipping on the undiscounted 60.00, then applied the discount | **48.00** |

Three answers for one cart, and the customer sees at least two of them. The rule "free shipping from 50.00 *after* discounts" exists in three copies, and two of them are wrong.

A **function** gives the rule one home, next to the data it reads. Every service, report and SQL query calls `shop.calculate_cart_total`, and when the rule changes it changes once:

```sql
SELECT * FROM shop.calculate_cart_total(
    ARRAY['TEX-THR-WOL', 'TEX-CUS-CTN'], ARRAY[1, 1], timestamptz '2026-12-18 12:00+06');
```

```
 subtotal | discount | shipping | grand_total
----------+----------+----------+-------------
    60.00 |    12.00 |     5.00 |       53.00
```

---

## 2. `LANGUAGE sql` functions

When a function is one SQL query (no variables, no branches, no custom error messages), write it in **`LANGUAGE sql`**. `apply_discount` is the simplest kind:

```sql
CREATE OR REPLACE FUNCTION shop.apply_discount(
    p_price        numeric,
    p_discount_pct numeric
) RETURNS numeric(10,2)
LANGUAGE sql
IMMUTABLE
STRICT
AS $$
    SELECT round(p_price * (1 - p_discount_pct / 100.0), 2);
$$;
```

```sql
SELECT shop.apply_discount(12.50, 16)   AS mug_sale,
       shop.apply_discount(49.00, 20)   AS throw_sale,
       shop.apply_discount(12.50, NULL) AS null_case;
```

```
 mug_sale | throw_sale | null_case
----------+------------+-----------
    10.50 |      39.20 |
```

### 2.1 The pieces

- **`$$ … $$` (dollar quoting).** The body is a string, but writing it between `$$` means quotes inside it need no escaping. If the body itself contains `$$`, use a tag: `$fn$ … $fn$`.
- **Parameters** have names (`p_price`) and types. Inside a SQL function you refer to them by name (or as `$1`, `$2`).
- **`STRICT`** (also spelled `RETURNS NULL ON NULL INPUT`): if any argument is `NULL`, PostgreSQL doesn't run the body and returns `NULL`. That's `null_case` above. Without it (`CALLED ON NULL INPUT`, the default), the body runs and must handle `NULL` itself.
- **`IMMUTABLE`** is a promise about the function's results; section 6 is all about it.
- **The return type's `(10,2)` is ignored.** PostgreSQL drops typmods from function signatures. `\sf` shows what it kept:

```
shopnest_dev=> \sf shop.apply_discount
CREATE OR REPLACE FUNCTION shop.apply_discount(p_price numeric, p_discount_pct numeric)
 RETURNS numeric
 LANGUAGE sql
 IMMUTABLE STRICT
AS $function$
    SELECT round(p_price * (1 - p_discount_pct / 100.0), 2);
$function$
```

`RETURNS numeric`. The result has two decimals because of `round(…, 2)`, not because of the declared type. If a function must return a constrained value, enforce it in the body (or use a domain, Lesson 6.3).

### 2.2 `DEFAULT` and named arguments

`effective_price` has a parameter with a default: `p_at timestamptz DEFAULT now()`. Callers can leave it out to mean "now", or pass a moment for tests and historical quotes. Arguments can also be passed **by name** with `=>`, in any order:

```sql
SELECT shop.effective_price(p_product_id => 1, p_at => '2026-12-16 12:00+06') AS victory_day,
       shop.effective_price(1) AS right_now;
```

```
 victory_day | right_now
-------------+-----------
       10.50 |     12.50
```

On Victory Day the mug costs 10.50 (16% off); "now" (December 21 in the lab) it's back to 12.50. Named arguments make calls with several parameters of the same type readable, and keep working when a new parameter with a default is added at the end.

Compare a few products on two dates:

```sql
SELECT id, sku, price AS base_price,
       shop.effective_price(id, timestamptz '2026-12-16 12:00+06') AS victory_day_price,
       shop.effective_price(id, timestamptz '2026-12-18 12:00+06') AS dec_18_price
FROM   products
WHERE  sku IN ('KIT-MUG-350', 'KIT-JAR-GLS', 'TEX-THR-WOL', 'LGT-LMP-TBL')
ORDER  BY id;
```

```
 id |     sku     | base_price | victory_day_price | dec_18_price
----+-------------+------------+-------------------+--------------
  1 | KIT-MUG-350 |      12.50 |             10.50 |        12.50
  5 | KIT-JAR-GLS |       7.50 |              5.25 |         5.25
 12 | LGT-LMP-TBL |      40.00 |             40.00 |        40.00
 17 | TEX-THR-WOL |      49.00 |             39.20 |        39.20
```

The mug's Victory Day sale ends at midnight Dhaka time on the 17th. The jar is in the open-ended Clearance sale (30%), the throw in Winter Warmers (20%) on both dates. The lamp's Weekend Lamp Deal starts at 18:00 on the 18th, six hours after this quote.

### 2.3 Inlining: a SQL function can cost nothing

A simple `LANGUAGE sql` function, a single `SELECT` with no `FROM`, is **inlined**: the planner pastes its expression into the calling query, as if you had written the formula there. `EXPLAIN VERBOSE` shows it:

```sql
EXPLAIN (VERBOSE, COSTS OFF)
SELECT sku, shop.apply_discount(price, 10) FROM shop.products WHERE id < 3;
```

```
                        QUERY PLAN
-----------------------------------------------------------
 Index Scan using products_pkey on shop.products
   Output: sku, round((price * 0.90000000000000000000), 2)
   Index Cond: (products.id < 3)
```

No function call is left, and `1 - 10 / 100.0` was even computed in advance. `effective_price`, which reads tables, is a different kind of function. It isn't inlined; it's called:

```sql
EXPLAIN (VERBOSE, COSTS OFF)
SELECT sku, shop.effective_price(id) FROM shop.products WHERE id < 3;
```

```
   Output: sku, effective_price(id, now())
```

Section 4.3 measures what each of those calls costs.

---

## 3. `LANGUAGE plpgsql` functions

When you need variables, branches, loops or your own error messages, use **PL/pgSQL**, PostgreSQL's procedural language. `calculate_cart_total` is one. Its shape:

```sql
CREATE FUNCTION name(parameters) RETURNS type
LANGUAGE plpgsql
AS $$
DECLARE
    v_name type := initial_value;   -- local variables
BEGIN
    -- statements, each ending with ;
END;
$$;
```

### 3.1 Reading `calculate_cart_total`

- **`DECLARE`** creates the variables. `v_subtotal numeric(12,2) := 0` gives a starting value; without one, a variable starts as `NULL`.
- **`IF … THEN … ELSIF … ELSE … END IF`** branches. The first `IF` checks the arrays, the second the quantities, the last chooses the shipping.
- **`RAISE EXCEPTION 'message'`** stops the function with an error and aborts the caller's statement (and, unless the caller catches it, its transaction: Lesson 7.1). Lesson 8.4 adds error codes, details and hints.
- **`SELECT … INTO v_a, v_b, v_c`** runs a query and stores its one row in variables (section 3.2).
- **`:=`** assigns a value.
- **`RETURN QUERY SELECT …`** adds the query's rows to the function's result (section 4).

Each validation names its line in the error's `CONTEXT`:

```sql
SELECT * FROM shop.calculate_cart_total(ARRAY['KIT-MUG-350'], ARRAY[1, 2]);
SELECT * FROM shop.calculate_cart_total(ARRAY['KIT-MUG-350'], ARRAY[0]);
SELECT * FROM shop.calculate_cart_total(ARRAY['NO-SUCH-SKU'], ARRAY[1]);
SELECT * FROM shop.calculate_cart_total(ARRAY['KIT-PAN-CI'], ARRAY[1]);
```

```
ERROR:  p_skus and p_qtys must be non-empty arrays of equal length
CONTEXT:  PL/pgSQL function calculate_cart_total(text[],integer[],timestamp with time zone) line 12 at RAISE
ERROR:  All quantities must be positive integers
CONTEXT:  PL/pgSQL function calculate_cart_total(text[],integer[],timestamp with time zone) line 16 at RAISE
ERROR:  One or more SKUs were not found or are unpublished
CONTEXT:  PL/pgSQL function calculate_cart_total(text[],integer[],timestamp with time zone) line 30 at RAISE
ERROR:  One or more SKUs were not found or are unpublished
CONTEXT:  PL/pgSQL function calculate_cart_total(text[],integer[],timestamp with time zone) line 30 at RAISE
```

The line numbers count from the `$$` that opens the body. The last cart failed because the cast-iron pan is an unpublished draft. `calculate_cart_total(NULL, NULL)` gives the first error too: the function isn't `STRICT`, so its body runs and handles the `NULL`s itself.

Two carts that work, on Victory Day:

```sql
SELECT * FROM shop.calculate_cart_total(ARRAY['KIT-MUG-350'], ARRAY[2],
                                        timestamptz '2026-12-16 12:00+06');
SELECT * FROM shop.calculate_cart_total(ARRAY['KIT-MUG-350', 'LGT-LMP-TBL'], ARRAY[2, 1],
                                        timestamptz '2026-12-16 12:00+06');
```

```
 subtotal | discount | shipping | grand_total
----------+----------+----------+-------------
    25.00 |     4.00 |     5.00 |       26.00

 subtotal | discount | shipping | grand_total
----------+----------+----------+-------------
    65.00 |     4.00 |     0.00 |       61.00
```

Two mugs at 10.50 are 21.00, under 50, so shipping is 5.00. With the 40.00 lamp the discounted total is 61.00 and shipping is free. One call took **0.37 ms**.

### 3.2 `SELECT … INTO` and `INTO STRICT`

Plain `INTO` takes the **first** row of the query, whatever it is, and never complains:

```sql
BEGIN;
CREATE FUNCTION shop.price_of(p_sku text) RETURNS numeric
LANGUAGE plpgsql STABLE AS $$
DECLARE
    v_price numeric;
BEGIN
    SELECT price INTO v_price FROM shop.products WHERE sku = p_sku;
    RAISE NOTICE 'sku=%, found=%, price=%', p_sku, FOUND, v_price;
    RETURN v_price;
END $$;

SELECT shop.price_of('KIT-MUG-350');
SELECT shop.price_of('KIT-MUG-35O');
```

```
NOTICE:  sku=KIT-MUG-350, found=t, price=12.50
 price_of
----------
    12.50

NOTICE:  sku=KIT-MUG-35O, found=f, price=<NULL>
 price_of
----------

```

The second SKU ends in the letter O, not zero. No row matched, `v_price` stayed `NULL`, and the function returned it as if `NULL` were a price. (`RAISE NOTICE` prints a message without stopping anything; each `%` is replaced by the next argument. The special variable **`FOUND`** says whether the last `SELECT INTO` found a row.) Too many rows is just as quiet: a function that looks up "the" price in category 3 returned 40.00, the lamp that happened to come first among four.

**`INTO STRICT`** demands exactly one row:

```sql
CREATE OR REPLACE FUNCTION shop.price_of(p_sku text) RETURNS numeric
LANGUAGE plpgsql STABLE AS $$
DECLARE
    v_price numeric;
BEGIN
    SELECT price INTO STRICT v_price FROM shop.products WHERE sku = p_sku;
    RETURN v_price;
END $$;

SELECT shop.price_of('KIT-MUG-35O');
ROLLBACK;
```

```
ERROR:  query returned no rows
CONTEXT:  PL/pgSQL function price_of(text) line 4 at SQL statement
```

And with more than one row (the category version):

```
ERROR:  query returned more than one row
HINT:  Make sure the query returns a single row, or use LIMIT 1.
```

Use `INTO STRICT` whenever the logic expects exactly one row. When "no row" is a normal case, use plain `INTO` and test `IF NOT FOUND THEN … END IF` right after it.

### 3.3 Loops and `RETURN NEXT`

A `FOR` loop runs a query and executes its body once per row, with the row in a `record` variable. A restock plan: bring every published product up to a target stock, buying at 60% of the retail price:

```sql
BEGIN;
CREATE FUNCTION shop.restock_plan(p_target int DEFAULT 20)
RETURNS TABLE (sku text, stock int, order_qty int, cost numeric)
LANGUAGE plpgsql
STABLE
AS $$
DECLARE
    r       record;
    v_total numeric := 0;
BEGIN
    FOR r IN
        SELECT p.sku, p.stock, p.price
        FROM   shop.products p
        WHERE  p.is_published AND p.stock < p_target
        ORDER  BY p.sku
    LOOP
        sku       := r.sku;
        stock     := r.stock;
        order_qty := p_target - r.stock;
        cost      := round(order_qty * r.price * 0.6, 2);   -- we buy at 60% of retail
        v_total   := v_total + cost;
        RETURN NEXT;
    END LOOP;
    RAISE NOTICE 'restock to % costs % in total', p_target, v_total;
END;
$$;

SELECT * FROM shop.restock_plan();
ROLLBACK;
```

```
NOTICE:  restock to 20 costs 3212.37 in total
     sku     | stock | order_qty |  cost
-------------+-------+-----------+---------
 DEC-CLK-WAL |    15 |         5 |  107.97
 DEC-RUG-JUT |     0 |        20 | 1068.00
 DEC-VAS-TER |     8 |        12 |  158.40
 KIT-JAR-GLS |     0 |        20 |   90.00
 LGT-LMP-DSK |    18 |         2 |   39.00
 LGT-PND-RTN |     5 |        15 | 1161.00
 TEX-THR-WOL |     0 |        20 |  588.00
(7 rows)
```

- In a `RETURNS TABLE` function, the output columns (`sku`, `stock`, `order_qty`, `cost`) are variables. Set them, then **`RETURN NEXT`** adds the current values as a result row.
- Because `sku` and `stock` are now variables, the query must say `p.sku` and `p.stock`; unqualified, they would be ambiguous (section 7.1).
- This loop is for showing the syntax. The same result is one `SELECT` with `p_target - stock` and `round(…)` in it, and that would be faster. Reach for a loop when each row needs work SQL can't express, or when you must act per row (Lesson 8.2 commits in batches inside a loop).

---

## 4. Functions that return tables

### 4.1 `RETURNS TABLE` and `RETURNS SETOF`

`calculate_cart_total` returns **one row of four columns**, declared with `RETURNS TABLE (subtotal …, discount …, shipping …, grand_total …)`. Call it in `FROM`, like a table:

```sql
SELECT grand_total FROM shop.calculate_cart_total(ARRAY['KIT-MUG-350'], ARRAY[2]);
```

The ways to declare a table result:

| Declaration | Result shape |
|---|---|
| `RETURNS TABLE (col type, …)` | Columns defined right there |
| `RETURNS SETOF shop.products` | Rows shaped like an existing table or view |
| `RETURNS SETOF numeric` | One column, many rows |

In PL/pgSQL, add rows with `RETURN QUERY SELECT …` (any number of times) or `RETURN NEXT` (section 3.3). The function ends with the final `END`, or with a bare `RETURN;`.

### 4.2 Calling a function per row: `LATERAL`

`CROSS JOIN LATERAL` calls a table function once for each row on its left, with that row's values as arguments (Lesson 4.4 introduced `LATERAL`). Three carts quoted in one statement:

```sql
SELECT c.label, q.*
FROM  (VALUES ('2 mugs',          ARRAY['KIT-MUG-350'],               ARRAY[2]),
              ('2 mugs + lamp',   ARRAY['KIT-MUG-350','LGT-LMP-TBL'], ARRAY[2,1]),
              ('throw + cushion', ARRAY['TEX-THR-WOL','TEX-CUS-CTN'], ARRAY[1,1]))
       AS c(label, skus, qtys)
CROSS JOIN LATERAL shop.calculate_cart_total(c.skus, c.qtys, timestamptz '2026-12-16 12:00+06') AS q;
```

```
      label      | subtotal | discount | shipping | grand_total
-----------------+----------+----------+----------+-------------
 2 mugs          |    25.00 |     4.00 |     5.00 |       26.00
 2 mugs + lamp   |    65.00 |     4.00 |     0.00 |       61.00
 throw + cushion |    60.00 |    12.00 |     5.00 |       53.00
```

On Victory Day the throw and cushion get the same 20% as on the 18th, so the third cart costs 53.00 again.

### 4.3 SQL table functions are inlined too; PL/pgSQL ones aren't

To see a difference you need data. Create `labs/many_products.sql`:

```sql
-- labs/many_products.sql
-- Adds 100,000 published products (5 categories, prices 1.00 to 300.00) and a flash sale
-- on every tenth one, so function overhead becomes measurable. ./seeds/reset.sh removes them.
SELECT setseed(0.81);

INSERT INTO shop.products (category_id, sku, name, price, stock, is_published)
SELECT 1 + n % 5,
       'LAB-' || lpad(n::text, 6, '0'),
       'Lab product ' || n,
       round((1 + random() * 299)::numeric, 2),
       (random() * 100)::int,
       true
FROM   generate_series(1, 100000) AS n;

INSERT INTO shop.flash_sales (product_id, name, discount_pct, active_during)
SELECT id, 'Lab sale', 10 + id % 30, tstzrange('2026-12-15 00:00+06', '2026-12-22 00:00+06')
FROM   shop.products
WHERE  sku LIKE 'LAB-%' AND id % 10 = 0;

ANALYZE shop.products, shop.flash_sales;
```

```sql
\i labs/many_products.sql
```

```
INSERT 0 100000
INSERT 0 10000
```

Now the same table function twice, once per language:

```sql
CREATE FUNCTION shop.category_products_sql(p_category_id bigint)
RETURNS TABLE (id bigint, sku text, price numeric)
LANGUAGE sql STABLE AS $$
    SELECT p.id, p.sku, p.price FROM shop.products p
    WHERE  p.category_id = p_category_id AND p.is_published;
$$;

CREATE FUNCTION shop.category_products_plpgsql(p_category_id bigint)
RETURNS TABLE (id bigint, sku text, price numeric)
LANGUAGE plpgsql STABLE AS $$
BEGIN
    RETURN QUERY SELECT p.id, p.sku, p.price FROM shop.products p
                 WHERE  p.category_id = p_category_id AND p.is_published;
END $$;

EXPLAIN (ANALYZE, BUFFERS, COSTS OFF, TIMING OFF)
SELECT * FROM shop.category_products_sql(3) WHERE sku = 'LGT-LMP-TBL';
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF, TIMING OFF)
SELECT * FROM shop.category_products_plpgsql(3) WHERE sku = 'LGT-LMP-TBL';
```

```
                                 QUERY PLAN
----------------------------------------------------------------------------
 Index Scan using products_sku_key on products p (actual rows=1.00 loops=1)
   Index Cond: (sku = 'LGT-LMP-TBL'::text)
   Filter: (is_published AND (category_id = '3'::bigint))
   Index Searches: 1
   Buffers: shared hit=4
 Planning Time: 0.146 ms
 Execution Time: 0.019 ms

                              QUERY PLAN
-----------------------------------------------------------------------
 Function Scan on category_products_plpgsql (actual rows=1.00 loops=1)
   Filter: (sku = 'LGT-LMP-TBL'::text)
   Rows Removed by Filter: 20003
   Buffers: shared hit=2518
 Planning Time: 0.012 ms
 Execution Time: 5.267 ms
```

The SQL function disappeared into the query, exactly like a view (Lesson 7.3): the outer `sku = …` met the function's `WHERE` and used the unique index on `sku`. Four pages, **0.019 ms**. The PL/pgSQL function is a black box (`Function Scan`): it produced all 20,004 products of the category, and only then did the outer filter throw away 20,003 of them. 2,518 pages, **5.3 ms**, 277 times slower, and the gap grows with the table.

A SQL table function is inlined when it's a single `SELECT`, is `STABLE` or `IMMUTABLE`, isn't `SECURITY DEFINER` and has no `SET` clause. Leave out `STABLE` (so it's `VOLATILE`), or add `SET search_path`, and the same SQL function became a `Function Scan` too. Keep table functions you'll filter on in SQL. Drop the two test functions:

```sql
DROP FUNCTION shop.category_products_sql(bigint), shop.category_products_plpgsql(bigint);
```

### 4.4 The cost of a function call per row

A **scalar** function that reads tables, like `effective_price`, isn't inlined: each call runs its own query. Called for 100,000 products, that's 100,000 small queries:

```sql
\timing on
SELECT sum(shop.effective_price(id, '2026-12-18 12:00+06')) FROM shop.products;

SELECT sum(shop.apply_discount(p.price, coalesce(f.discount_pct, 0)))
FROM   shop.products p
LEFT   JOIN shop.flash_sales f
       ON f.product_id = p.id AND f.active_during @> timestamptz '2026-12-18 12:00+06';
\timing off
```

```
     sum
-------------
 14744495.72
Time: 1190.087 ms (00:01.190)

     sum
-------------
 14744495.72
Time: 32.198 ms
```

Same answer, **1.19 s against 32 ms**: the join processes all products in one pass, the function looks each one up separately. (Run twice; the second runs took 1,183 ms and 33 ms.) And the language matters even for pure math. The PL/pgSQL twin of `apply_discount` is called once per row instead of being inlined:

| `sum(…)` over 100,000 products | Time |
|---|---|
| `round(price * (1 - 10 / 100.0), 2)` written out | 16.3 ms |
| `shop.apply_discount(price, 10)` (SQL, inlined) | 16.3 ms |
| The same formula in a `LANGUAGE plpgsql` function | 52 ms |

So:

- One cart, one product page: call the function. 0.37 ms per cart is nothing.
- A report, an export, a "price every product" job: don't call a lookup function per row. Join, and keep the shared rule in the pieces that inline (`apply_discount`), or in a view (Lesson 7.3).
- Simple expressions: `LANGUAGE sql`, so they inline.

Keep the lab data for section 6, or reset now and reload it there.

---

## 5. Changing a function

### 5.1 What `CREATE OR REPLACE FUNCTION` may change

`CREATE OR REPLACE FUNCTION` replaces the body, the volatility, `STRICT` and the other options, keeping the function's identity and privileges. It can't change what callers depend on. Each of these, run against migration 013's `apply_discount`:

| Change | Result |
|---|---|
| `RETURNS numeric(12,2)` instead of `numeric(10,2)` | Accepted: both are just `numeric` (section 2.1) |
| `RETURNS text` | `ERROR:  cannot change return type of existing function`<br>`HINT:  Use DROP FUNCTION apply_discount(numeric,numeric) first.` |
| `p_amount numeric` instead of `p_price numeric` | `ERROR:  cannot change name of input parameter "p_price"`<br>`HINT:  Use DROP FUNCTION apply_discount(numeric,numeric) first.` |
| `p_discount_pct int` instead of `numeric` | `CREATE FUNCTION`, and that's the problem (section 5.2) |

### 5.2 Overloading: a new signature is a new function

A function is identified by its **name and argument types**. Change an argument type and `CREATE OR REPLACE` finds no function with that signature, so it creates a **second** one. Suppose someone "changes" `apply_discount` to take an `int` percentage, with a bug in the new body (it subtracts 1 too many):

```sql
BEGIN;
CREATE OR REPLACE FUNCTION shop.apply_discount(p_price numeric, p_discount_pct int)
RETURNS numeric LANGUAGE sql IMMUTABLE STRICT
AS $$ SELECT round(p_price * (1 - p_discount_pct / 100.0), 2) - 1; $$;

SELECT oid::regprocedure FROM pg_proc WHERE proname = 'apply_discount';
SELECT shop.apply_discount(12.50, 16)   AS int_literal,
       shop.apply_discount(12.50, 16.0) AS numeric_literal;
ROLLBACK;
```

```
               oid
---------------------------------
 apply_discount(numeric,integer)
 apply_discount(numeric,numeric)

 int_literal | numeric_literal
-------------+-----------------
        9.50 |           10.50
```

Both exist. PostgreSQL picks one by the types of the arguments: `16` is an integer literal, so it went to the new one; `16.0` to the old one. Every caller is now one literal away from a different price. And a new overload can make old calls ambiguous. Add a version with a third, defaulted parameter:

```sql
BEGIN;
CREATE FUNCTION shop.apply_discount(p_price numeric, p_discount_pct numeric, p_round_to int DEFAULT 2)
RETURNS numeric LANGUAGE sql IMMUTABLE STRICT
AS $$ SELECT round(p_price * (1 - p_discount_pct / 100.0), p_round_to); $$;
SELECT shop.apply_discount(12.50, 16);
ROLLBACK;
```

```
ERROR:  function shop.apply_discount(numeric, integer) is not unique
LINE 1: SELECT shop.apply_discount(12.50, 16);
               ^
HINT:  Could not choose a best candidate function. You might need to add explicit type casts.
```

Every two-argument call in the application now fails. To change a signature, `DROP FUNCTION shop.apply_discount(numeric, numeric)` and create the new one in the same migration (and re-grant `EXECUTE`), or add the overload on purpose and document it. Lesson 17.1 does the latter, adding a `bigint[]` version of `calculate_cart_total` next to the `text[]` one.

`DROP FUNCTION` fails if a view uses the function, with a `DETAIL` naming the view, like the column dependencies in Lesson 7.3.

---

## 6. Volatility: `IMMUTABLE`, `STABLE`, `VOLATILE`

Every function has a **volatility category**, a promise to the planner about its results:

| Category | Promise | May read tables? | ShopNest examples |
|---|---|---|---|
| **`IMMUTABLE`** | Same arguments → same result, **forever** | No, nor settings like the time zone | `apply_discount`, `lower()`, `round()` |
| **`STABLE`** | Same arguments → same result **within one statement** | Yes, read only | `effective_price`, `calculate_cart_total`, `now()` |
| **`VOLATILE`** (the default) | None: may differ on every call, may change data | Yes, and write | `random()`, `clock_timestamp()`, `nextval()`, anything that `INSERT`s |

The planner relies on the promise. Too strict a promise gives wrong answers; too weak a promise gives slow plans.

### 6.1 Too weak: a read-only function left `VOLATILE`

The dashboard has a "featured order" stored in a settings table, and a function to read it. `CREATE FUNCTION` without a category makes it `VOLATILE`. Load the million orders from Lesson 7.3 (`\i labs/sales_history.sql`), then:

```sql
CREATE TABLE shop.lab_settings (featured_order_id bigint NOT NULL);
INSERT INTO shop.lab_settings VALUES (12);

CREATE FUNCTION shop.featured_order_id() RETURNS bigint LANGUAGE sql
AS $$ SELECT featured_order_id FROM shop.lab_settings $$;

EXPLAIN (ANALYZE, COSTS OFF, TIMING OFF)
SELECT id, status, total_amount FROM shop.orders WHERE id = shop.featured_order_id();
```

```
                  QUERY PLAN
-----------------------------------------------
 Seq Scan on orders (actual rows=1.00 loops=1)
   Filter: (id = featured_order_id())
   Rows Removed by Filter: 1000011
   Buffers: shared hit=1013350
 Execution Time: 1369.983 ms
```

A `VOLATILE` function might return a different value for every row, so PostgreSQL must call it for every row: 1,000,012 calls, each reading `lab_settings` (that's the extra million buffer hits), and no index, because an index lookup needs one value to look up. Mark it `STABLE`, which is the truth:

```sql
ALTER FUNCTION shop.featured_order_id() STABLE;

EXPLAIN (ANALYZE, COSTS OFF, TIMING OFF)
SELECT id, status, total_amount FROM shop.orders WHERE id = shop.featured_order_id();
```

```
                            QUERY PLAN
-------------------------------------------------------------------
 Index Scan using orders_pkey on orders (actual rows=1.00 loops=1)
   Index Cond: (id = featured_order_id())
   Index Searches: 1
   Buffers: shared hit=2 read=3
 Execution Time: 0.035 ms
```

Called once, primary key, **0.035 ms instead of 1,370 ms**. (Measured with `\timing`: 1,346 ms and 0.23 ms.) Mark every read-only function `STABLE`. Clean up: `DROP FUNCTION shop.featured_order_id(); DROP TABLE shop.lab_settings;`

### 6.2 Too strict: a table-reading function marked `IMMUTABLE`

`IMMUTABLE` lets PostgreSQL compute a call **once, at planning time**, and keep the result. If the function reads a table, the kept result goes stale. A VAT rate in a settings table, behind a function that lies:

```sql
BEGIN;
CREATE TABLE shop.vat_settings (rate numeric NOT NULL);
INSERT INTO shop.vat_settings VALUES (0.15);
CREATE FUNCTION shop.vat_rate() RETURNS numeric LANGUAGE sql IMMUTABLE
AS $$ SELECT rate FROM shop.vat_settings $$;

PREPARE mug_with_vat AS
SELECT round(price * (1 + shop.vat_rate()), 2) AS with_vat FROM shop.products WHERE id = 1;
EXECUTE mug_with_vat;

UPDATE shop.vat_settings SET rate = 0.10;
EXECUTE mug_with_vat;
SELECT round(price * (1 + shop.vat_rate()), 2) AS fresh_query FROM shop.products WHERE id = 1;
ROLLBACK;
```

```
 with_vat
----------
    14.38

UPDATE 1

 with_vat
----------
    14.38

 fresh_query
-------------
       13.75
```

The prepared statement folded `vat_rate()` into the constant `0.15` when it was planned, and kept charging 15% after the rate changed to 10%. A new query got 13.75. Prepared statements are what drivers and connection pools use all the time, and PL/pgSQL caches the plans of the statements inside functions the same way, so this is how a lie becomes a production bug that "fixes itself" when the app restarts.

Worse, an **expression index** stores the function's results. PostgreSQL refuses a `STABLE` function there:

```
ERROR:  functions in index expression must be marked IMMUTABLE
```

so someone marks it `IMMUTABLE` to get the index:

```sql
BEGIN;
CREATE FUNCTION shop.category_slug(p_category_id bigint) RETURNS text LANGUAGE sql IMMUTABLE
AS $$ SELECT slug FROM shop.categories WHERE id = p_category_id $$;
CREATE INDEX products_category_slug_idx ON shop.products (shop.category_slug(category_id));

UPDATE shop.categories SET slug = 'lamps' WHERE slug = 'lighting';

SELECT count(*) AS via_index_lamps    FROM shop.products WHERE shop.category_slug(category_id) = 'lamps';
SELECT count(*) AS via_index_lighting FROM shop.products WHERE shop.category_slug(category_id) = 'lighting';
SET LOCAL enable_indexscan = off; SET LOCAL enable_bitmapscan = off;
SELECT count(*) AS seq_scan_lamps     FROM shop.products WHERE shop.category_slug(category_id) = 'lamps';
ROLLBACK;
```

```
 via_index_lamps
-----------------
               0

 via_index_lighting
--------------------
              20004

 seq_scan_lamps
----------------
          20004
```

After the category was renamed, the index still held `lighting` for its 20,004 products (with the lab data loaded). Through the index, a search for `lamps` found **0** products, and a search for a slug that no longer exists found 20,004. Without the index, the same query found the right 20,004. Nothing reports the problem; the answer depends on the plan. Only `REINDEX` repairs the index, until the next rename.

The same rule decides **generated columns** (Lesson 6.5): their expression must be immutable. `GENERATED ALWAYS AS (shop.apply_discount(price, 5)) STORED` works; `GENERATED ALWAYS AS (shop.effective_price(id)) STORED` fails with `ERROR:  generation expression is not immutable`, correctly, because flash sales change.

### 6.3 Choosing

- Pure computation on the arguments, no tables, no time, no settings: **`IMMUTABLE`** (`apply_discount`).
- Reads tables or `now()`, changes nothing: **`STABLE`** (`effective_price`, `calculate_cart_total`). `now()` is the transaction's start time, so it's the same for the whole statement.
- Writes, or must give a new answer on every call (`random()`, `clock_timestamp()`): **`VOLATILE`**.

Section 6 is done with the large data sets: run `./seeds/reset.sh`.

---

## 7. Two traps

### 7.1 Parameter names that shadow columns

```sql
BEGIN;
CREATE FUNCTION shop.bad_price(id bigint) RETURNS numeric LANGUAGE sql AS $$
    SELECT price FROM shop.products WHERE id = id;
$$;
SELECT shop.bad_price(13)  AS pendant_price;
SELECT shop.bad_price(999) AS no_such_product;
```

```
 pendant_price
---------------
          9.99

 no_such_product
-----------------
            9.99
```

The rattan pendant costs 129.00, and product 999 doesn't exist. In a SQL function, **a column name wins over a parameter name**, so `id = id` compared each row's `id` with itself: true for every product. The function returned the price of whichever row came first. No error, a plausible number.

PL/pgSQL refuses to guess:

```sql
CREATE FUNCTION shop.bad_price2(id bigint) RETURNS numeric LANGUAGE plpgsql AS $$
BEGIN
    RETURN (SELECT price FROM shop.products WHERE id = id);
END $$;
SELECT shop.bad_price2(13);
ROLLBACK;
```

```
ERROR:  column reference "id" is ambiguous
LINE 1: (SELECT price FROM shop.products WHERE id = id)
                                               ^
DETAIL:  It could refer to either a PL/pgSQL variable or a table column.
```

The fix, everywhere: **prefix parameters with `p_` and variables with `v_`** (`p_product_id`, `v_subtotal`), as migration 013 does. If you can't rename a parameter (it's part of a published interface), qualify it with the function's name: `WHERE p.id = ok_price.id`. Remember that `RETURNS TABLE` columns are variables too (section 3.3).

### 7.2 Functions can't commit

A function always runs inside the statement, and so inside the transaction, that called it:

```sql
BEGIN;
CREATE FUNCTION shop.try_commit() RETURNS void LANGUAGE plpgsql AS $$ BEGIN COMMIT; END $$;
SELECT shop.try_commit();
ROLLBACK;
```

```
ERROR:  invalid transaction termination
CONTEXT:  PL/pgSQL function try_commit() line 1 at COMMIT
```

Everything a function does commits or rolls back with its caller. For work that must commit as it goes (archiving a million orders in batches), use a **procedure**: Lesson 8.2.

---

## 8. `SECURITY INVOKER` and `SECURITY DEFINER`

Like views (Lesson 7.3), functions run with someone's privileges:

- **`SECURITY INVOKER`** (the default): the caller's. A function can't do anything the caller couldn't do with plain SQL.
- **`SECURITY DEFINER`**: the function's **owner's**, like a setuid program. It lets a role do one controlled thing on a table it can't otherwise touch.

### 8.1 A definer function, hijacked

The storefront role may not read `products` directly, but it may ask how many products are published. As `postgres`:

```sql
BEGIN;
CREATE ROLE storefront NOLOGIN;
GRANT USAGE ON SCHEMA shop TO storefront;

SET ROLE shopnest_app;
CREATE FUNCTION shop.published_product_count() RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER
AS $$ SELECT count(*) FROM products WHERE is_published $$;
GRANT EXECUTE ON FUNCTION shop.published_product_count() TO storefront;

SET ROLE storefront;
SELECT shop.published_product_count() AS as_definer;
```

```
 as_definer
------------
         15
```

`storefront` can't `SELECT` from `shop.products` (`permission denied`), but the function reads it as `shopnest_app`. Now `storefront` creates a temporary table of its own, named `products`:

```sql
CREATE TEMP TABLE products (is_published boolean);
GRANT SELECT ON products TO PUBLIC;
INSERT INTO products SELECT true FROM generate_series(1, 999);

SELECT shop.published_product_count() AS hijacked;
SELECT current_schemas(true);
```

```
 hijacked
----------
      999

           current_schemas
-------------------------------------
 {pg_temp_40,pg_catalog,shop,public}
```

The function's body says `products`, unqualified, and names are looked up in the **caller's** `search_path`. For tables, the session's temporary schema (`pg_temp_40`) is searched **first**, before anything listed. So the privileged function read the caller's fake table. Here it only lied about a count; a definer function that writes (an audit log, a payment) can be pointed at whatever the caller likes in the same way, and a caller with `CREATE` on a schema in the path can plant look-alike tables and functions there too (Lessons 13.1 and 13.4).

### 8.2 Pin the `search_path`

```sql
RESET ROLE;
SET ROLE shopnest_app;
ALTER FUNCTION shop.published_product_count() SET search_path = shop, pg_temp;
SET ROLE storefront;
SELECT shop.published_product_count() AS pinned;
RESET ROLE;
ROLLBACK;
```

```
 pinned
--------
     15
```

`SET search_path = shop, pg_temp` applies while the function runs. Listing `pg_temp` **last** keeps the temporary schema from going first. The other safe style is `SET search_path = ''` with every name schema-qualified in the body.

**The rule: every `SECURITY DEFINER` function gets a `SET search_path`.** Lesson 13.1 follows it (and Lesson 8.4's payment function schema-qualifies every name, so it keeps working when 13.1 makes it `SECURITY DEFINER`). Migration 013's three functions are all `SECURITY INVOKER` (`prosecdef = f` in `pg_proc`), so they can't be abused this way, and their unqualified-name risk is only to their own callers. Two costs of a `SET` clause: the function is no longer inlined (section 4.3), and it can't be used as a plain expression in an index. Use `SECURITY DEFINER` only where a role really needs to do something it may not do directly, and keep those functions small.

---

## 9. In the database or in the application?

| Put it in a PostgreSQL function when… | Keep it in the application when… |
|---|---|
| Several services, reports and SQL queries need **the same rule** (prices, shipping, permissions) | It talks to **other systems**: payment providers, email, webhooks. Never wait on HTTP inside a transaction |
| It's used inside SQL: `WHERE`, `SELECT`, a view, a trigger (Lesson 8.3) | It's orchestration, formatting, or needs libraries the database doesn't have |
| It saves round trips: many rows processed in one call | The team needs it in the application's tests and release process, and the database is only storage |

The trade-off is real either way. Database functions need migrations, tests (Lesson 17.1 runs them in CI) and the same review as application code, and they're versioned with the schema, not with the app. ShopNest keeps **pricing** in the database because the storefront, the cart, the admin tool and the reports all need it, and the drift in section 1 cost real money.

---

## 10. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Parameters named like columns (`id`, `sku`) | SQL: a wrong row, silently (a price for product 999). PL/pgSQL: `column reference "id" is ambiguous` | `p_` for parameters, `v_` for variables, or qualify with the function name |
| Read-only function left `VOLATILE` | Called once per row, no index (1,370 ms instead of 0.035 ms) | `STABLE` |
| Table-reading function marked `IMMUTABLE` | Stale values in prepared statements; an expression index returning wrong rows | `STABLE`; never index a function that reads tables |
| Plain `SELECT … INTO` where one row is expected | A typo'd key returns `NULL`; duplicates return an arbitrary row | `INTO STRICT`, or `IF NOT FOUND` |
| PL/pgSQL for a one-line expression or a filtered table function | No inlining: 52 ms instead of 16 ms; 5.3 ms instead of 0.019 ms | `LANGUAGE sql` |
| A lookup function called per row in a report | 100,000 queries (1.19 s instead of 32 ms) | Join; keep functions for single calls and inlinable expressions |
| `CREATE OR REPLACE` with a different argument type | A second overload; calls pick one by literal type, or fail as `not unique` | `DROP` the old signature in the same migration |
| Trusting `RETURNS numeric(10,2)` | The typmod is dropped; the value isn't constrained | Round or check in the body, or return a domain |
| `\df shop.*` | 215 rows of `btree_gist` helpers | `\df shop.*price*`, or `\df` with a pattern |
| `SECURITY DEFINER` without `SET search_path` | The caller's temporary table or objects are used with the owner's privileges | `SET search_path = shop, pg_temp` (or `''`) on every definer function |
| `COMMIT` in a function | `invalid transaction termination` | A procedure (Lesson 8.2) |

---

## 11. Exercises

Run `./seeds/reset.sh` first, and wrap anything that creates functions in `BEGIN … ROLLBACK` (or drop them afterwards).

**Q1.** Using `shop.effective_price`, list the published products that are cheaper than their base price at `2026-12-16 12:00+06` (Victory Day), with both prices, ordered by SKU.

**Q2.** Quote a cart of 1 × `TEX-THR-WOL` and 2 × `KIT-MUG-350` on Victory Day with `shop.calculate_cart_total`, and check each of the four numbers by hand.

**Q3.** Write an `IMMUTABLE`, `STRICT`, `LANGUAGE sql` function `shop.normalize_sku(p_raw text)` that trims whitespace and uppercases its input. Test it on `'  kit-mug-350 '` and `NULL`, and use it to find the product a user typed as `'  kit-mug-350 '`. Why may it be `IMMUTABLE`?

**Q4.** Write a `STABLE`, `LANGUAGE sql` function `shop.customer_lifetime_value(p_customer_id bigint)` returning the sum of a customer's orders that aren't cancelled or refunded (0.00 if none). List every customer with it, highest first.

**Q5.** Write a `STABLE` PL/pgSQL function `shop.stock_status(p_sku text)` that reads the stock with `SELECT … INTO STRICT` and returns `'out_of_stock'` (0), `'low_stock'` (1–10) or `'in_stock'` (over 10). Test it on `KIT-JAR-GLS`, `LGT-PND-RTN`, `KIT-MUG-350` and `NO-SUCH-SKU`.

**Q6.** Write a `STABLE`, `LANGUAGE sql` table function `shop.products_in_price_range(p_min numeric, p_max numeric)` returning `sku`, `name` and `price` of published products in the range, cheapest first. Call it for 10 to 30. Then run `EXPLAIN` on `SELECT * FROM shop.products_in_price_range(10, 30) WHERE sku LIKE 'KIT%'`: where did the `LIKE` go?

**Q7.** Call `shop.calculate_cart_total(ARRAY['KIT-MUG-350', 'KIT-MUG-350'], ARRAY[1, 1], '2026-12-16 12:00+06')`. Does the `v_found_count <> v_item_count` check catch the duplicate? Why, and is the result wrong?

**Q8.** Quote 3 × `KIT-JAR-GLS` on Victory Day. Look at the jar's stock. What's missing from `calculate_cart_total`, and should a pricing function check it?

**Q9.** Which volatility should each have, and what goes wrong with the wrong choice? (1) `apply_discount(price, pct)` (2) `effective_price(product_id, at)` (3) `next_invoice_number()`, which increments a counter table.

**Q10.** A colleague wants the support role to see one customer's order count without reading `orders`, and writes `CREATE FUNCTION shop.order_count(p_customer_id bigint) RETURNS bigint LANGUAGE sql STABLE SECURITY DEFINER AS $$ SELECT count(*) FROM orders WHERE customer_id = p_customer_id $$;`. Name two problems and fix them.

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.**

```sql
SELECT sku, name, price AS base_price,
       shop.effective_price(id, timestamptz '2026-12-16 12:00+06') AS sale_price
FROM   shop.products
WHERE  is_published
AND    shop.effective_price(id, timestamptz '2026-12-16 12:00+06') < price
ORDER  BY sku;
```

```
     sku     |         name         | base_price | sale_price
-------------+----------------------+------------+------------
 DEC-CLK-WAL | Wall Clock           |      35.99 |      30.23
 KIT-JAR-GLS | Glass Storage Jar    |       7.50 |       5.25
 KIT-MUG-350 | Ceramic Mug          |      12.50 |      10.50
 TEX-CUS-CTN | Cotton Cushion Cover |      11.00 |       8.80
 TEX-THR-WOL | Wool Throw Blanket   |      49.00 |      39.20
```

Victory Day (mug, clock), Winter Warmers (throw, cushion) and the open-ended Clearance (jar). For 18 products, calling the function per row is fine; for 100,000, use the join from section 4.4.

**A2.**

```sql
SELECT * FROM shop.calculate_cart_total(ARRAY['TEX-THR-WOL', 'KIT-MUG-350'], ARRAY[1, 2],
                                        timestamptz '2026-12-16 12:00+06');
```

```
 subtotal | discount | shipping | grand_total
----------+----------+----------+-------------
    74.00 |    13.80 |     0.00 |       60.20
```

- Throw: 49.00, 20% off → 39.20 (9.80 off). Two mugs: 25.00, 16% off → 21.00 (4.00 off).
- Subtotal 74.00, discount 13.80, discounted 60.20: at least 50.00, so shipping 0.00. Grand total 60.20.

**A3.**

```sql
BEGIN;
CREATE FUNCTION shop.normalize_sku(p_raw text) RETURNS text
LANGUAGE sql IMMUTABLE STRICT
AS $$ SELECT upper(trim(p_raw)); $$;

SELECT shop.normalize_sku('  kit-mug-350 ') AS cleaned,
       shop.normalize_sku(NULL) IS NULL     AS null_in_null_out;
SELECT sku, name FROM shop.products WHERE sku = shop.normalize_sku('  kit-mug-350 ');
ROLLBACK;
```

```
   cleaned   | null_in_null_out
-------------+------------------
 KIT-MUG-350 | t

     sku     |    name
-------------+-------------
 KIT-MUG-350 | Ceramic Mug
```

It depends on nothing but its argument: no tables, no time, no settings. (`upper()` follows the database's collation rules, which are fixed for the database; PostgreSQL itself marks `upper` and `trim` immutable.) Because it's immutable, it could also be used in an expression index or a `CHECK`.

**A4.**

```sql
BEGIN;
CREATE FUNCTION shop.customer_lifetime_value(p_customer_id bigint) RETURNS numeric
LANGUAGE sql STABLE AS $$
    SELECT coalesce(sum(total_amount), 0.00)
    FROM   shop.orders
    WHERE  customer_id = p_customer_id
    AND    status NOT IN ('cancelled', 'refunded');
$$;

SELECT id, full_name, shop.customer_lifetime_value(id) AS ltv
FROM   shop.customers
ORDER  BY ltv DESC, id;
ROLLBACK;
```

```
 id |   full_name    |  ltv
----+----------------+--------
  9 | Imran Hossain  | 129.00
  2 | Karim Ahmed    |  70.00
  1 | Rahim Uddin    |  65.00
  8 | Mitu Akter     |  65.00
  5 | Tanvir Hasan   |  59.96
  3 | Nadia Islam    |  58.00
  6 | Sadia Rahman   |  49.95
  4 | Fatema Khatun  |  35.99
  7 | Arif Chowdhury |   0.00
```

`STABLE`: it reads `orders`. For a list of all customers, a `LEFT JOIN … GROUP BY` (Lesson 7.3, Q2) does the same in one pass; the function is for "this customer's value" in one place.

**A5.**

```sql
BEGIN;
CREATE FUNCTION shop.stock_status(p_sku text)
RETURNS text
LANGUAGE plpgsql
STABLE
AS $$
DECLARE
    v_stock int;
BEGIN
    SELECT stock INTO STRICT v_stock
    FROM   shop.products
    WHERE  sku = p_sku;

    IF v_stock = 0 THEN
        RETURN 'out_of_stock';
    ELSIF v_stock <= 10 THEN
        RETURN 'low_stock';
    ELSE
        RETURN 'in_stock';
    END IF;
END;
$$;

SELECT shop.stock_status('KIT-JAR-GLS') AS jar,
       shop.stock_status('LGT-PND-RTN') AS pendant,
       shop.stock_status('KIT-MUG-350') AS mug;
SELECT shop.stock_status('NO-SUCH-SKU');
ROLLBACK;
```

```
     jar      |  pendant  |   mug
--------------+-----------+----------
 out_of_stock | low_stock | in_stock

ERROR:  query returned no rows
CONTEXT:  PL/pgSQL function stock_status(text) line 5 at SQL statement
```

With plain `INTO`, the unknown SKU would leave `v_stock` `NULL`; `NULL = 0` and `NULL <= 10` aren't true, so the function would have answered `'in_stock'` for a product that doesn't exist. (Lesson 8.4 shows how to catch `no_data_found` and raise a clearer message.)

**A6.**

```sql
BEGIN;
CREATE FUNCTION shop.products_in_price_range(p_min numeric, p_max numeric)
RETURNS TABLE (sku text, name text, price numeric)
LANGUAGE sql STABLE AS $$
    SELECT p.sku, p.name, p.price
    FROM   shop.products p
    WHERE  p.is_published AND p.price BETWEEN p_min AND p_max
    ORDER  BY p.price, p.sku;
$$;

SELECT * FROM shop.products_in_price_range(10, 30);
EXPLAIN (COSTS OFF) SELECT * FROM shop.products_in_price_range(10, 30) WHERE sku LIKE 'KIT%';
ROLLBACK;
```

```
     sku      |         name         | price
--------------+----------------------+-------
 TEX-CUS-CTN  | Cotton Cushion Cover | 11.00
 KIT-MUG-350  | Ceramic Mug          | 12.50
 LGT-STR-LED  | LED String Lights    | 14.99
 DEC-VAS-TER  | Terracotta Vase      | 22.00
 KIT-TRAY-BMB | Bamboo Serving Tray  | 25.00

                                                        QUERY PLAN
--------------------------------------------------------------------------------------------------------------------------
 Subquery Scan on "*SELECT*"
   ->  Sort
         Sort Key: p.price, p.sku
         ->  Seq Scan on products p
               Filter: (is_published AND (price >= '10'::numeric) AND (price <= '30'::numeric) AND (sku ~~ 'KIT%'::text))
```

The function was inlined, and the outer `LIKE` (`~~`) joined the function's own conditions in the scan's `Filter`: the products were filtered once, then sorted. A PL/pgSQL version would show a `Function Scan` returning all five, filtered afterwards. The photo frame (9.99) and the spoon set (9.99) are just under 10.

**A7.**

```sql
SELECT * FROM shop.calculate_cart_total(ARRAY['KIT-MUG-350', 'KIT-MUG-350'], ARRAY[1, 1],
                                        timestamptz '2026-12-16 12:00+06');
```

```
 subtotal | discount | shipping | grand_total
----------+----------+----------+-------------
    25.00 |     4.00 |     5.00 |       26.00
```

No. `unnest` makes two lines, both join to the mug, so `v_found_count = 2 = v_item_count`. The total is right, the same as one line with quantity 2. The check only counts lines that found a product; it can't tell a duplicate from two different products. If the cart page must never send duplicates, check for them: `IF (SELECT count(DISTINCT s) FROM unnest(p_skus) s) <> cardinality(p_skus) THEN RAISE EXCEPTION 'duplicate SKU in cart'; END IF;`.

**A8.**

```sql
SELECT * FROM shop.calculate_cart_total(ARRAY['KIT-JAR-GLS'], ARRAY[3], timestamptz '2026-12-16 12:00+06');
SELECT sku, stock FROM shop.products WHERE sku = 'KIT-JAR-GLS';
```

```
 subtotal | discount | shipping | grand_total
----------+----------+----------+-------------
    22.50 |     6.75 |     5.00 |       20.75

     sku     | stock
-------------+-------
 KIT-JAR-GLS |     0
```

The jar is out of stock, and the function happily quotes three. That's a reasonable design for a **quote**: stock changes every second, so a stock check here would be out of date by the time the customer pays. The check that matters happens at checkout, in the same transaction that decrements stock (Lesson 7.1's `UPDATE … WHERE stock >= qty` and `products_stock_chk`). The cart page may still want to warn early, with a separate call.

**A9.**

1. **`IMMUTABLE`**: pure arithmetic on its arguments. As `STABLE` or `VOLATILE` it would still work, but couldn't be used in generated columns or expression indexes, and as `VOLATILE` the planner couldn't pre-compute calls with constant arguments.
2. **`STABLE`**: reads `products` and `flash_sales`. As `IMMUTABLE`, prepared statements and indexes would keep old prices after a sale starts or ends (section 6.2). As `VOLATILE`, it couldn't be used as an index condition (section 6.1).
3. **`VOLATILE`**: it writes and must return a new number on every call. As `STABLE`, the planner would be free to call it once for a statement creating 10 invoices and give all 10 the same number. In practice it fails first: a PL/pgSQL function marked `STABLE` that runs an `UPDATE` stops with `ERROR:  UPDATE is not allowed in a non-volatile function`.

**A10.**

1. **No `SET search_path`.** `orders` is unqualified and the function runs as its owner: the caller's temporary table named `orders` would be used (section 8.1). Add `SET search_path = shop, pg_temp` (and write `shop.orders`).
2. **Any caller can ask about any customer.** The function was meant to hand out one customer's count, but nothing restricts `p_customer_id`, so it gives every role with `EXECUTE` the order count of every customer. Also, functions are executable by `PUBLIC` by default (Lesson 13.1): `REVOKE EXECUTE … FROM PUBLIC` and `GRANT EXECUTE … TO` the support role only.

```sql
CREATE FUNCTION shop.order_count(p_customer_id bigint) RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER
SET search_path = shop, pg_temp
AS $$ SELECT count(*) FROM shop.orders WHERE customer_id = p_customer_id $$;

REVOKE EXECUTE ON FUNCTION shop.order_count(bigint) FROM PUBLIC;
GRANT  EXECUTE ON FUNCTION shop.order_count(bigint) TO support_role;
```

Whether support may see every customer's count is a business decision; the function makes it explicit in one place instead of granting `SELECT` on all of `orders`.

</details>

---

## Summary

- One **function** per rule: three hand-written versions of one cart gave **53.00, 60.00 and 48.00**; `calculate_cart_total` gives 53.00 everywhere.
- **`LANGUAGE sql`** for single queries. Simple ones are **inlined**: `apply_discount` cost the same 16 ms as the formula written out, its PL/pgSQL twin 52 ms. `STRICT` returns `NULL` for any `NULL` argument; `DEFAULT` and `=>` make calls short and readable. Typmods in `RETURNS` are dropped.
- **`LANGUAGE plpgsql`** for variables, `IF`, loops and `RAISE`. **`INTO STRICT`** turns a missing or duplicate row into an error instead of a silent `NULL` or an arbitrary row.
- **Table functions** (`RETURNS TABLE`, `RETURN QUERY`, `RETURN NEXT`) are called in `FROM`, per row with `LATERAL`. SQL ones inline (0.019 ms through an index); PL/pgSQL ones are black boxes (5.3 ms, all rows first). A lookup function per row cost **1.19 s** against **32 ms** for a join.
- **Volatility** is a promise. A read-only function left `VOLATILE` turned a primary-key lookup into a full scan (**1,370 ms vs 0.035 ms**). A table-reading function marked `IMMUTABLE` kept an old VAT rate and broke an expression index (**0 of 20,004** found).
- **`CREATE OR REPLACE`** can't change the return type or parameter names; a changed argument type creates an **overload**, and overloads can make calls `not unique`.
- Prefix parameters with **`p_`** and variables with **`v_`**: a shadowed `id` priced a product that doesn't exist.
- **`SECURITY DEFINER`** runs as the owner; without **`SET search_path = shop, pg_temp`**, a caller's temporary table hijacked it (999 instead of 15). Functions can't `COMMIT`: that's procedures.
- New in the schema: **migration 013** (`shop.apply_discount`, `shop.effective_price`, `shop.calculate_cart_total`).

**Next:** [Lesson 8.2: Stored Procedures (`CREATE PROCEDURE`)](2_procedures.md). Nightly order archiving: `CALL`, `IN`/`INOUT` parameters, and committing in batches inside a procedure without locking the whole `orders` table.
