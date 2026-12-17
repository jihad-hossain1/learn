# Lesson 8.1: Functions (SQL & PL/pgSQL)

> **Level:** Intermediate · **Time:** about 80 minutes · **Needs:** Lessons 5.4 (`COALESCE`), 6.2 (`unnest` & arrays), 6.4 (`flash_sales` & `@>`), 7.1 (transactions)

## What you'll learn

1. Why ShopNest puts shared pricing logic in a database function (one source of truth)
2. **`LANGUAGE sql` functions:** simple, fast, and **inlined** by the PostgreSQL query planner
3. **`LANGUAGE plpgsql` functions:** variables (`DECLARE`), `SELECT … INTO` (and `INTO STRICT`), `IF/ELSIF`, loops, and `RAISE EXCEPTION`
4. **Table-returning functions** (`RETURNS TABLE` / `RETURNS SETOF`) and calling them with `FROM` / `LATERAL`
5. **Volatility categories (`IMMUTABLE`, `STABLE`, `VOLATILE`):** why getting this wrong hurts query plans or produces stale results
6. **`STRICT`**, **`DEFAULT` parameters**, and the **parameter-name shadowing trap**
7. **`SECURITY INVOKER` vs `SECURITY DEFINER`** (and pinning `search_path`)
8. When to put logic in PostgreSQL functions vs application code

> 🆕 **New section, new folder:** `level_2/8_programming_in_postgres/`. This lesson adds **migration 013** (`migrations/013_pricing_functions.sql`, section 0). Functions don't store data, so `./seeds/reset.sh` keeps working without changes.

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

Apply it in a transaction:

```bash
psql -h localhost -U shopnest_app -d shopnest_dev \
     -v ON_ERROR_STOP=1 -1 -f migrations/013_pricing_functions.sql
```

> 💡 In `psql`, list your functions with **`\df shop.*`** and view a function's full definition with **`\sf shop.calculate_cart_total`**.

---

## 1. The ShopNest problem

Three different places in ShopNest calculate prices:
- The **storefront** shows each product's current price (with any active flash sale from Lesson 6.4).
- The **cart page** computes subtotal, flash-sale savings, shipping (`$5` under `$50`, free at `$50+`), and grand total.
- The **admin invoice generator** recomputes order quotes.

When that formula is copy-pasted across three services, they drift apart: one forgets flash sales, another applies free shipping *before* subtracting the discount, and a third rounds differently.

Putting the core pricing rules in **PostgreSQL functions** gives every query and service one single source of truth — right next to the data.

---

## 2. `LANGUAGE sql` functions (start here!)

Whenever a function is just a SQL expression or query (no variables, no `IF` branching, no custom error messages), write it in **`LANGUAGE sql`**:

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

Test it:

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

### Key syntax pieces

- **Dollar quoting (`$$ ... $$`):** avoids escaping single quotes inside the function body. If you need nested quotes, use named tags like `$fn$ ... $fn$`.
- **`STRICT` (same as `RETURNS NULL ON NULL INPUT`):** if *any* argument is `NULL`, PostgreSQL skips running the function body and immediately returns `NULL`. (Notice `null_case` above!) Leave it off (`CALLED ON NULL INPUT`, the default) when your function handles `NULL`s itself with `coalesce()`.
- **`DEFAULT` parameters:** `p_at timestamptz DEFAULT now()` lets callers omit `p_at` to mean "right now", or pass a specific timestamp for tests and historical quotes!
- **Why prefer `LANGUAGE sql` when you can?** For simple `LANGUAGE sql` functions, PostgreSQL's planner can **inline** the SQL right into the outer query — meaning zero function-call overhead and full access to indexes!

Now test `shop.effective_price` across products on two different dates:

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
  2 | KIT-JAR-GLS |       7.50 |              5.25 |         5.25
  3 | TEX-THR-WOL |      49.00 |             39.20 |        39.20
  4 | LGT-LMP-TBL |      40.00 |             40.00 |        40.00
```

`KIT-MUG-350` gets 16% off on Victory Day (`10.50`) and goes back to `12.50` on Dec 18. `KIT-JAR-GLS` (Clearance, 30%) and `TEX-THR-WOL` (Winter Warmers, 20%) are discounted on both dates.

---

## 3. `LANGUAGE plpgsql` functions

When you need **input validation**, **local variables**, **`IF / ELSIF`**, **loops**, or **clear error messages**, reach for **`LANGUAGE plpgsql`** (PostgreSQL's procedural language).

### Anatomy of a PL/pgSQL function

```sql
CREATE OR REPLACE FUNCTION shop.example(p_x int)
RETURNS text
LANGUAGE plpgsql
AS $$
DECLARE
    v_label text := 'unknown';   -- local variables live here
BEGIN
    IF p_x < 0 THEN
        RAISE EXCEPTION 'p_x must be non-negative, got %', p_x;
    ELSIF p_x = 0 THEN
        v_label := 'zero';
    ELSE
        v_label := 'positive';
    END IF;

    RETURN v_label;
END;
$$;
```

### `SELECT … INTO` vs `SELECT … INTO STRICT`

To store a query's result into PL/pgSQL variables, use `SELECT … INTO`:

```sql
SELECT price INTO v_price FROM shop.products WHERE sku = p_sku;
```

- **Plain `INTO`:** if 0 rows match, `v_price` silently becomes `NULL` (and the special boolean `FOUND` becomes `false`). If 2+ rows match, it silently takes the first row!
- **`INTO STRICT`:** raises `NO_DATA_FOUND` if 0 rows match, and `TOO_MANY_ROWS` if >1 row matches. Use `INTO STRICT` whenever you expect **exactly one row** — it turns silent `NULL` bugs into immediate, loud errors.

### Testing `shop.calculate_cart_total`

Test two carts on Victory Day (`2026-12-16 12:00+06`):

```sql
-- Cart 1: 2 Ceramic Mugs ($25.00 base, $4.00 Victory Day discount → $21.00 < $50 → $5 shipping)
SELECT * FROM shop.calculate_cart_total(
    ARRAY['KIT-MUG-350'],
    ARRAY[2],
    timestamptz '2026-12-16 12:00+06'
);
```

```
 subtotal | discount | shipping | grand_total
----------+----------+----------+-------------
    25.00 |     4.00 |     5.00 |       26.00
```

```sql
-- Cart 2: 2 Ceramic Mugs + 1 Table Lamp ($65.00 base, $4.00 discount → $61.00 >= $50 → free shipping!)
SELECT * FROM shop.calculate_cart_total(
    ARRAY['KIT-MUG-350', 'LGT-LMP-TBL'],
    ARRAY[2, 1],
    timestamptz '2026-12-16 12:00+06'
);
```

```
 subtotal | discount | shipping | grand_total
----------+----------+----------+-------------
    65.00 |     4.00 |     0.00 |       61.00
```

```sql
-- Cart 3: invalid or unpublished SKU fails loudly
SELECT * FROM shop.calculate_cart_total(ARRAY['NO-SUCH-SKU'], ARRAY[1]);
-- ERROR:  One or more SKUs were not found or are unpublished
```

---

## 4. Table-returning functions (`RETURNS TABLE` & `RETURNS SETOF`)

Notice that `shop.calculate_cart_total` returns **four columns** using `RETURNS TABLE (subtotal ..., discount ..., shipping ..., grand_total ...)`. You query it just like a table in `FROM`!

Two ways to return multiple rows from a function:
- **`RETURNS TABLE (col1 type1, col2 type2)`** — define a custom output shape on the spot. Inside PL/pgSQL, populate it with `RETURN QUERY SELECT ...;` (or row by row with `RETURN NEXT;`).
- **`RETURNS SETOF shop.products`** — returns rows matching an existing table or view type.

You can also use **`LATERAL`** to call a table-returning function once per row of another table (for example, computing a breakdown per cart or per customer).

---

## 5. Volatility: `IMMUTABLE`, `STABLE`, `VOLATILE`

Every PostgreSQL function has a **volatility category** that tells the query planner what it is allowed to assume:

| Volatility | Can modify DB? | Same inputs → same output? | Examples | Planner & index effect |
|---|---|---|---|---|
| **`IMMUTABLE`** | No | **Forever** (pure function; never reads tables or session settings) | `apply_discount`, `lower()`, `round()` | Can be folded to a constant at plan time; **required** for generated columns & expression indexes |
| **`STABLE`** | No | Within a **single SQL statement** (may read tables or `now()`) | `effective_price`, `calculate_cart_total`, `now()` | Can be used in **index scan conditions** (`WHERE col = my_stable_fn()`) |
| **`VOLATILE`** *(default!)* | Yes | **No** (can change on every call) | `random()`, `clock_timestamp()`, `nextval()`, functions with `INSERT`/`UPDATE` | Re-evaluated for **every row**; **cannot** be used in index scan bounds |

### ⚠️ Two volatility traps

1. **Forgetting to mark a read-only function as `STABLE`:** PostgreSQL defaults to `VOLATILE`. If you write `WHERE placed_at >= my_default_volatile_fn()`, PostgreSQL may refuse to use an index or re-run the function on every single row!
2. **Lying and marking a table-reading function as `IMMUTABLE`:** PostgreSQL will evaluate it once and cache the result — even after the underlying table changes, producing **wrong/stale results** and corrupting expression indexes!

---

## 6. Two sneaky traps: parameter shadowing & `SECURITY DEFINER`

### 6.1 The parameter-name shadowing trap

Look at this innocent-looking function:

```sql
-- ❌ BUG: parameter is named "id" — same as products.id!
CREATE FUNCTION bad_price(id bigint) RETURNS numeric LANGUAGE sql AS $$
    SELECT price FROM shop.products WHERE id = id;
$$;
```

In `LANGUAGE sql`, `id = id` resolves to the **table column** `products.id = products.id` — which is `true` for every row! And in `LANGUAGE plpgsql`, PostgreSQL throws `ERROR: column reference "id" is ambiguous`.

**Fix:** Always prefix parameters with **`p_`** (`p_product_id`, `p_sku`) and local PL/pgSQL variables with **`v_`** (`v_subtotal`, `v_shipping`). You'll never hit a name collision again.

### 6.2 `SECURITY INVOKER` vs `SECURITY DEFINER`

- **`SECURITY INVOKER`** *(default)*: runs with the privileges of the **user calling the function**. Safest default.
- **`SECURITY DEFINER`**: runs with the privileges of the **role that created the function** (like Unix `setuid`). Useful when you want a low-privilege role to perform one tightly controlled operation on a restricted table.

> 🔐 **Mandatory rule for `SECURITY DEFINER`:** Always add **`SET search_path = shop, pg_temp`** (or `SET search_path = ''` and schema-qualify every object) on any `SECURITY DEFINER` function. Otherwise a malicious caller could create a Trojan table or operator in their own schema earlier in `search_path` and hijack the privileged function!

---

## 7. Functions vs application code: when to use which?

| Put it in a PostgreSQL function when… | Keep it in application code (Node/Python/Go) when… |
|---|---|
| Multiple apps/reports/SQL queries need the **exact same calculation** (pricing, tax, permissions) | It talks to **external APIs** (Stripe, email, webhooks) — never do HTTP inside SQL! |
| It runs directly inside `WHERE`, `SELECT`, `ORDER BY`, or triggers close to the data | It has complex orchestration, UI formatting, or third-party libraries |
| Avoiding network round trips matters (processing thousands of rows in-DB) | Your team prefers unit testing, code review, and CI/CD in TypeScript/Python |

Functions cannot issue `COMMIT` or `ROLLBACK` inside their body (they always run inside the caller's transaction). When you need transaction control inside the database — like batch-archiving millions of rows in chunks — use a **Procedure** (Lesson 8.2!).

---

## 8. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| Naming parameters the same as table columns (`id`, `sku`, `price`) | `ERROR: column reference is ambiguous` (PL/pgSQL) or silent wrong rows (SQL) | Prefix parameters with `p_` and variables with `v_` |
| Leaving read-only functions as default `VOLATILE` | Slow queries; planner re-evaluates per row and skips index bounds | Mark pure functions `IMMUTABLE` and table-reading functions `STABLE` |
| Marking a table-reading function `IMMUTABLE` | Stale/wrong results, broken indexes | Use `STABLE` whenever a function reads any table or `now()` |
| Using plain `SELECT … INTO` when expecting 1 row | Missing row silently sets variable to `NULL` | Use `SELECT … INTO STRICT` (or check `IF NOT FOUND`) |
| Writing `LANGUAGE plpgsql` for a 1-line SQL expression | Prevents planner inlining | Use `LANGUAGE sql` for simple single-query functions |
| Using `SECURITY DEFINER` without `SET search_path` | Privilege-escalation vulnerability | Always pin `SET search_path` on `SECURITY DEFINER` functions |
| Putting `COMMIT`/`ROLLBACK` inside a `FUNCTION` | `ERROR: invalid transaction termination` | Use a `PROCEDURE` (Lesson 8.2) for transaction control |
| Putting `CREATE OR REPLACE FUNCTION` with a changed return type or parameter types | `ERROR: cannot change return type of existing function` (or creates an overloaded twin!) | `DROP FUNCTION` first when changing parameter types or return shape |

---

## 9. Exercises

Make sure migration 013 is applied. Wrap scratch functions in `BEGIN … ROLLBACK` (or `DROP FUNCTION` afterwards).

**Q1.** Call `shop.effective_price` for all published products at `2026-12-16 12:00+06` (Victory Day) and show only the products where `effective_price < price` (i.e., currently on sale), ordered by SKU.

**Q2.** Call `shop.calculate_cart_total` for **1 × `TEX-THR-WOL`** and **2 × `KIT-MUG-350`** on `2026-12-16 12:00+06`. Verify the subtotal, discount, shipping, and grand total by hand.

**Q3.** Write an `IMMUTABLE`, `STRICT`, `LANGUAGE sql` function `shop.normalize_sku(p_raw text) RETURNS text` that trims whitespace and uppercases the input (`'  kit-mug-350 '` → `'KIT-MUG-350'`). Test it on `'  kit-mug-350 '` and `NULL`.

**Q4.** Write a `STABLE`, `LANGUAGE sql` function `shop.customer_lifetime_value(p_customer_id bigint) RETURNS numeric(12,2)` that returns the total `total_amount` of a customer's non-cancelled, non-refunded orders (or `0.00` if they have none). Call it for every customer and sort highest first.

**Q5.** Write a `STABLE`, `LANGUAGE plpgsql` function `shop.stock_status(p_sku text) RETURNS text` that looks up `stock` using **`SELECT … INTO STRICT`**:
- returns `'out_of_stock'` if `stock = 0`
- returns `'low_stock'` if `stock BETWEEN 1 AND 10`
- returns `'in_stock'` if `stock > 10`
Test it on `'KIT-JAR-GLS'`, `'LGT-PND-RTN'`, `'KIT-MUG-350'`, and `'NO-SUCH-SKU'` (watch `INTO STRICT` catch the missing SKU!).

**Q6.** Write a `STABLE`, `LANGUAGE sql`, table-returning function `shop.products_in_price_range(p_min numeric, p_max numeric)` returning `TABLE (sku text, name text, price numeric(10,2))` for published products whose `price BETWEEN p_min AND p_max`, ordered by `price`. Test it for `$10` to `$30`.

**Q7.** What happens if you call `shop.calculate_cart_total(ARRAY['KIT-MUG-350', 'KIT-MUG-350'], ARRAY[1, 1])` (the **same SKU twice** in the array)? Try it and check whether `v_found_count <> v_item_count` catches it — and why!

**Q8.** Explain the difference between `IMMUTABLE`, `STABLE`, and `VOLATILE`. Which one should you use for:
1. `apply_discount(price, pct)`
2. `effective_price(product_id, at_time)`
3. `next_invoice_number()` (updates a counter table)

**Q9.** Why does `shop.apply_discount(12.50, NULL)` return `NULL` without even running the `SELECT` inside the function? What keyword caused that?

**Q10. (Bonus)** Suppose you change `shop.apply_discount(p_price numeric, p_discount_pct numeric)` to take `(p_price numeric, p_discount_pct int)` using `CREATE OR REPLACE FUNCTION`. Instead of replacing the old function, what does PostgreSQL actually do? (Hint: function overloading!)

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```sql
SELECT sku, name, price AS base_price,
       shop.effective_price(id, timestamptz '2026-12-16 12:00+06') AS sale_price
FROM   shop.products
WHERE  is_published
  AND  shop.effective_price(id, timestamptz '2026-12-16 12:00+06') < price
ORDER  BY sku;
```

**A2.**
```sql
SELECT * FROM shop.calculate_cart_total(
    ARRAY['TEX-THR-WOL', 'KIT-MUG-350'],
    ARRAY[1, 2],
    timestamptz '2026-12-16 12:00+06'
);
```
- `TEX-THR-WOL`: `$49.00` base, 20% off (Winter Warmers) = `$39.20` (`$9.80` off)
- `2 × KIT-MUG-350`: `$25.00` base, 16% off (Victory Day) = `$21.00` (`$4.00` off)
- Subtotal: `$74.00`, Discount: `$13.80`, Discounted: `$60.20` (≥ `$50`, so Shipping = `$0.00`), Grand total: `$60.20`.

**A3.**
```sql
BEGIN;

CREATE OR REPLACE FUNCTION shop.normalize_sku(p_raw text)
RETURNS text
LANGUAGE sql
IMMUTABLE
STRICT
AS $$
    SELECT upper(trim(p_raw));
$$;

SELECT shop.normalize_sku('  kit-mug-350 ') AS cleaned,
       shop.normalize_sku(NULL)             AS null_val;
-- KIT-MUG-350 | NULL

ROLLBACK;
```

**A4.**
```sql
BEGIN;

CREATE OR REPLACE FUNCTION shop.customer_lifetime_value(p_customer_id bigint)
RETURNS numeric(12,2)
LANGUAGE sql
STABLE
AS $$
    SELECT coalesce(sum(total_amount), 0.00)
    FROM   shop.orders
    WHERE  customer_id = p_customer_id
      AND  status NOT IN ('cancelled', 'refunded');
$$;

SELECT id, full_name, shop.customer_lifetime_value(id) AS ltv
FROM   shop.customers
ORDER  BY ltv DESC, id;

ROLLBACK;
```

**A5.**
```sql
BEGIN;

CREATE OR REPLACE FUNCTION shop.stock_status(p_sku text)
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
-- out_of_stock | low_stock | in_stock

SELECT shop.stock_status('NO-SUCH-SKU');
-- ERROR:  query returned no rows

ROLLBACK;
```

**A6.**
```sql
BEGIN;

CREATE OR REPLACE FUNCTION shop.products_in_price_range(
    p_min numeric,
    p_max numeric
) RETURNS TABLE (sku text, name text, price numeric(10,2))
LANGUAGE sql
STABLE
AS $$
    SELECT p.sku, p.name, p.price
    FROM   shop.products p
    WHERE  p.is_published
      AND  p.price BETWEEN p_min AND p_max
    ORDER  BY p.price, p.sku;
$$;

SELECT * FROM shop.products_in_price_range(10, 30);

ROLLBACK;
```

**A7.** It succeeds and sums both lines (`subtotal = 25.00`, `discount = 4.00`, `shipping = 5.00`, `grand_total = 26.00`) because `unnest(p_skus, p_qtys)` produces 2 rows and both join to `KIT-MUG-350`, so `v_found_count = 2 = v_item_count`. If you want to **forbid** duplicate SKUs in the input, add `IF (SELECT count(DISTINCT s) FROM unnest(p_skus) s) <> cardinality(p_skus) THEN RAISE EXCEPTION 'Duplicate SKU in cart'; END IF;`.

**A8.**
1. `apply_discount` → **`IMMUTABLE`** (pure math, never reads tables or settings).
2. `effective_price` → **`STABLE`** (reads `products` and `flash_sales`, does not modify the DB).
3. `next_invoice_number` → **`VOLATILE`** (modifies a table and returns a different number on every call).

**A9.** The **`STRICT`** keyword (shorthand for `RETURNS NULL ON NULL INPUT`) tells PostgreSQL to short-circuit and return `NULL` whenever any argument is `NULL`, without executing the function body.

**A10.** PostgreSQL supports **function overloading**! Changing a parameter's data type creates a **second** function `apply_discount(numeric, integer)` alongside `apply_discount(numeric, numeric)` — which can later cause `ERROR: function shop.apply_discount(numeric, integer) is not unique` or silently call the wrong version. Always `DROP FUNCTION` with its old argument types if you meant to change a signature.

</details>

---

## Summary

- Start with **`LANGUAGE sql`** for simple expressions and queries — PostgreSQL can inline them into the outer query plan.
- Use **`LANGUAGE plpgsql`** when you need `DECLARE` variables, `IF/ELSIF`, `SELECT … INTO STRICT`, loops, or `RAISE EXCEPTION`.
- Use **`RETURNS TABLE (...)`** to return structured multi-column results you can query with `FROM`.
- Always set the right **volatility**: **`IMMUTABLE`** (pure math), **`STABLE`** (read-only table lookups), **`VOLATILE`** (writes or non-deterministic).
- Prefix parameters with **`p_`** and variables with **`v_`** to prevent column-name shadowing, and always pin `SET search_path` on `SECURITY DEFINER` functions.
- Functions run inside the caller's transaction and cannot `COMMIT`/`ROLLBACK` — for that, you need a **Procedure**.
- New in the schema: **migration 013** (`shop.apply_discount`, `shop.effective_price`, `shop.calculate_cart_total`).

**Next:** [Lesson 8.2: Stored Procedures (`CREATE PROCEDURE`)](2_procedures.md). Nightly order archiving — `CALL`, `IN`/`INOUT` parameters, and committing in batches inside a procedure without locking the whole `orders` table.
