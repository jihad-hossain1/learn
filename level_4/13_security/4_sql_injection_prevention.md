# Lesson 13.4: SQL Injection Prevention

> **Level:** Production · **Time:** about 60 minutes · **Needs:** Lessons 1.4 (roles), 2.5 (the sort-map tip), 6.2 (`= ANY($1)`), 8.1 (PL/pgSQL functions), 12.2 (sellers, `shop.products.seller_id`)

## What you'll learn

1. What **SQL injection** is, and why string-building is the only thing that causes it
2. Five real attacks on one unsafe ShopNest endpoint: breaking the query, **`OR true`**, **`UNION`** data theft, **stacked queries**, and **time-based** probing
3. The fix: **parameterized queries** (`$1`, `$2`) in node-postgres, and *why* they work (the extended protocol)
4. What parameters **can't** do: column names, `ORDER BY`, table names. Use **allow-lists**, and quote identifiers safely
5. Injection **inside the database**: `EXECUTE` in PL/pgSQL, and the fix with **`format('%I')` + `USING`**
6. **Second-order** injection, `LIKE` wildcards, ORMs (`$queryRawUnsafe`, `sql.raw`)
7. **Defense in depth**: a least-privilege role, `statement_timeout`, and logs that show attacks

> 🧪 No migration. Run the Node.js examples against `shopnest_dev` with the `pg` package (`npm install pg`). Section 3 connects as the owner, `shopnest_app`, to show the full damage. Section 7 repeats the attacks as `shopnest_web`, the API role from Lesson 13.1. Every output in this lesson comes from PostgreSQL 18 with `pg` 8.23.

---

## 1. The ShopNest problem

ShopNest's new search bar went live on Friday. On Monday a security researcher sends an email:

> Your search at `/api/products/search?q=` returns every customer's email and phone number if I type `' UNION SELECT ...`. I also changed the price of the Jute Rug to $0.01. I've put it back. Please fix this.

The endpoint is six lines long:

```js
// routes/search.js (VULNERABLE: don't copy this)
app.get('/api/products/search', async (req, res) => {
  const q = req.query.q ?? '';
  const { rows } = await pool.query(
    `SELECT id, name, price
       FROM shop.products
      WHERE is_published AND name ILIKE '%${q}%'
      ORDER BY name`);
  res.json(rows);
});
```

It works for every normal search, and that's the danger. The bug is `'%${q}%'`: **text the user typed becomes part of the SQL code**.

---

## 2. What SQL injection is

PostgreSQL gets **one string** and parses it into code. It can't tell which characters your developer wrote and which came from the user. When the user's text contains SQL syntax (a `'` that ends the string, then `OR`, `UNION`, `;`), the parser treats it as code.

```
developer wrote:   ... WHERE is_published AND name ILIKE '%           %' ORDER BY name
user typed:                                              ' OR true --
PostgreSQL sees:   ... WHERE is_published AND name ILIKE '%' OR true --%' ORDER BY name
                                                         └─┘ └─────┘ └─────────────┘
                                                       string  code    comment (ignored)
```

So there's **one root cause**: building SQL text out of input. Escaping characters, banning words like `UNION`, or checking the length all try to *repair* the string afterwards, and attackers know more tricks than your filter. The fix is to never put input into the SQL text at all (section 4).

---

## 3. Five attacks on one endpoint

Here is what that six-line endpoint did with each input (the `searchUnsafe(q)` function body above, run against `shopnest_dev`).

### 3.1 A normal search, and a normal customer

`q = 'jute'`:

```
 id |       name        | price
----+-------------------+-------
  1 | Jute Rug          | 89.00
  6 | Jute-Wrapped Vase | 18.00
```

`q = "Rahim's"` (an honest shopper looking for "Rahim's Pottery"):

```
ERROR:  syntax error at or near "s"   (SQLSTATE 42601, position 118)
```

The apostrophe ended the string early. **A random `500` error on an apostrophe is the first sign of injection.** Attackers type `'` into every field for exactly this reason. If your API sends `e.message` back to the browser, it also tells them the query shape.

### 3.2 `OR true`: skip the filter

`q = "' OR true --"`:

```
 id |        name         | price
----+---------------------+--------
  2 | Glass Storage Jar   |   7.50
  1 | Jute Rug            |  89.00
  4 | Jute Rug XL (draft) | 149.00   ← unpublished
  6 | Jute-Wrapped Vase   |  18.00
  3 | LED String Lights   |  14.99
  7 | Nakshi Kantha Throw |  45.00
  8 | Silk Cushion Cover  |  22.00   ← unpublished, River Loom's draft
  5 | Terracotta Mug      |   9.50
```

`AND` binds tighter than `OR`, so the `WHERE` became `(is_published AND name ILIKE '%') OR true`, which is true for every row. `--` turns the rest of the line (`%'`) into a comment. ShopNest's unreleased product and a seller's draft are now public. The same trick on a login query (`WHERE email = '…' AND password_hash = '…'`) logs in without a password.

### 3.3 `UNION`: read any table

A `UNION` adds rows from **another query**, as long as the column count and types match. The attacker needs 3 columns (`bigint, text, numeric`):

`q = "' UNION SELECT id, email || ' / ' || coalesce(phone,'-'), 0 FROM shop.customers --"`

```
 id |                name                | price
----+------------------------------------+-------
  4 | fatema.k@mail.com / +8801911000004 |     0
  2 | Glass Storage Jar                  |  7.50
  1 | Jute Rug                           | 89.00
  6 | Jute-Wrapped Vase                  | 18.00
  2 | karim@mail.com / -                 |     0
  3 | LED String Lights                  | 14.99
  3 | nadia@mail.com / +8801811000003    |     0
  7 | Nakshi Kantha Throw                | 45.00
  1 | rahim@mail.com / +8801711000001    |     0
  5 | tanvir@mail.com / -                |     0
  5 | Terracotta Mug                     |  9.50
```

Every customer's email and phone number, in the product list. To find out what to steal, the attacker asks the database about itself. `' AND false UNION SELECT 0, current_user || ' @ ' || version(), 0 --` returns:

```
 shopnest_app @ PostgreSQL 18.7 (Debian 18.7-1.pgdg13+5) on x86_64-pc-linux-gnu, ...
```

and `... UNION SELECT 0, table_schema || '.' || table_name, 0 FROM information_schema.tables WHERE table_schema = 'shop' --` lists every table:

```
 shop.categories
 shop.customers
 shop.orders
 shop.products
 shop.sellers
```

Every role can read `information_schema` and `pg_catalog`, so the attacker learns your whole schema in a few requests.

### 3.4 Stacked queries: change data

A `;` ends one statement and starts the next. The first try fails:

`q = "'; UPDATE shop.products SET price = 0.01 WHERE sku = 'DEC-RUG-JUT'; --"`

```
ERROR:  syntax error at or near "ORDER"
```

The `--` only comments out the end of **its own line**, and the next line, `ORDER BY name`, is now a statement of its own. The attacker reads the error and changes the end of the input so the leftover `%'` and `ORDER BY name` complete a valid query:

`q = "x'; UPDATE shop.products SET price = 0.01 WHERE sku = 'DEC-RUG-JUT'; SELECT id, name, price FROM shop.products WHERE name LIKE '"`

PostgreSQL received:

```sql
SELECT id, name, price
  FROM shop.products
 WHERE is_published AND name ILIKE '%x'; UPDATE shop.products SET price = 0.01 WHERE sku = 'DEC-RUG-JUT'; SELECT id, name, price FROM shop.products WHERE name LIKE '%'
 ORDER BY name
```

node-postgres returned **three** results (`SELECT 0`, `UPDATE 1`, `SELECT 8`), and:

```sql
SELECT sku, price FROM shop.products WHERE sku = 'DEC-RUG-JUT';
```

```
     sku     | price
-------------+-------
 DEC-RUG-JUT |  0.01
```

The researcher's email was accurate. These tests connect as `shopnest_app`, which **owns** every table (Lesson 1.4), so `DROP TABLE shop.orders` would have worked too. Section 7.1 shows how much of this still works as `shopnest_web`, the API role from Lesson 13.1.

> 💡 Two details: a multi-statement string runs as **one implicit transaction**, so if any part fails, all of it rolls back. That's why the first try changed nothing. And `pg` only allows several statements when the query has **no parameters** (section 4.2).

### 3.5 Blind, time-based: when nothing is shown

Suppose the endpoint only returned a count, or nothing at all. The attacker can still ask yes/no questions by making the database **wait**:

`q = "' AND (SELECT pg_sleep(2)) IS NOT NULL --"` → a normal-looking response, after **2010 ms** instead of 2 ms.

Replace `pg_sleep(2)` with `CASE WHEN (SELECT substr(email,1,1) FROM shop.customers LIMIT 1) = 'r' THEN pg_sleep(2) END` and the delay answers "does the first email start with r?". Scripts like sqlmap automate thousands of these questions. Hiding results doesn't make injection safe.

---

## 4. The fix: parameterized queries

```js
// routes/search.js (safe)
app.get('/api/products/search', async (req, res) => {
  const q = String(req.query.q ?? '');
  const { rows } = await pool.query(
    `SELECT id, name, price
       FROM shop.products
      WHERE is_published AND name ILIKE '%' || $1 || '%'
      ORDER BY name`,
    [q]);
  res.json(rows);
});
```

The SQL text is now a **constant**. `$1` is a placeholder, and the value travels separately. All eight inputs from section 3, again:

| Input | Result |
|---|---|
| `jute` | 2 rows (same as before) |
| `Rahim's` | 0 rows, no error |
| `' OR true --` | 0 rows |
| `' UNION SELECT id, email … FROM shop.customers --` | 0 rows |
| `' AND false UNION SELECT 0, current_user … --` | 0 rows |
| `' AND false UNION … information_schema.tables … --` | 0 rows |
| `'; UPDATE shop.products SET price = 0.01 … --` | 0 rows, price unchanged |
| `' AND (SELECT pg_sleep(2)) IS NOT NULL --` | 0 rows in **0 ms** |

Each input was searched for as **text**: "is there a product whose name contains `' OR true --`?" No, so 0 rows.

### 4.1 Why it works: the extended protocol

With values, node-postgres uses PostgreSQL's **extended query protocol**, which sends separate messages:

```
Parse   "SELECT … WHERE is_published AND name ILIKE '%' || $1 || '%' …"   ← code, fixed
Bind    $1 = "' OR true --"                                                ← data, never parsed
Execute
```

The server parses the query **before it has seen the value**. By the time `' OR true --` arrives, the query's structure is already decided, and `$1` can only ever be one text value. No quoting, no escaping, nothing left to get wrong. That's why parameters are the fix and escaping is a fallback.

### 4.2 Bonus: no stacked queries

The extended protocol allows **one statement** per query:

```js
await pool.query('SELECT 1; SELECT $1::int', [2]);
// ERROR: cannot insert multiple commands into a prepared statement   (42601)
```

Without values (`pool.query(text)`, and even `pool.query(text, [])`), `pg` uses the **simple** protocol, which runs every statement in the string. That's how section 3.4 got its `UPDATE` in. If a query must have no parameters but you want the one-statement guarantee, force it:

```js
await pool.query({ text: 'SELECT 1; SELECT 2', queryMode: 'extended' });
// ERROR: cannot insert multiple commands into a prepared statement
```

### 4.3 Values that aren't strings

Parameters carry **any value**, and PostgreSQL checks its type:

```js
// IN lists: one array parameter, not a string of ids (Lesson 6.2)
await pool.query('SELECT id, sku FROM shop.products WHERE id = ANY($1::bigint[])', [[1, 5, 7]]);
// → 3 rows

await pool.query('SELECT id, sku FROM shop.products WHERE id = ANY($1::bigint[])', [['1', '5 OR true']]);
// ERROR: invalid input syntax for type bigint: "5 OR true"

// LIMIT / OFFSET
await pool.query('SELECT name FROM shop.products ORDER BY id LIMIT $1', ['abc']);
// ERROR: invalid input syntax for type bigint: "abc"
```

Don't build `IN (${ids.join(',')})`: one id of `1) OR (true` and you're back to section 3.2.

---

## 5. What parameters can't do: identifiers

A parameter is a **value**. It can't be a column name, table name, keyword or sort direction:

```js
await pool.query('SELECT count(*) FROM $1', ['shop.products']);
// ERROR: syntax error at or near "$1"

await pool.query('SELECT name, price FROM shop.products WHERE is_published ORDER BY $1 LIMIT 3', ['price']);
// → Glass Storage Jar 7.50, LED String Lights 14.99, Terracotta Mug 9.50
```

The second one is worse than an error: `ORDER BY $1` sorts by the **constant** `'price'`, the same for every row, so the order is whatever the scan returned. No error, just wrong results.

### 5.1 Allow-lists

Section 8.2 of Lesson 2.5 had the answer: **map** user choices to SQL that you wrote:

```js
const SORTS = {
  price_asc:  'price ASC, id ASC',
  price_desc: 'price DESC, id DESC',
  name:       'name ASC, id ASC',
  newest:     'created_at DESC, id DESC',
};

app.get('/api/products', async (req, res) => {
  const orderBy = SORTS[req.query.sort] ?? SORTS.name;   // unknown → default, never pass-through
  const { rows } = await pool.query(
    `SELECT id, name, price FROM shop.products
      WHERE is_published
      ORDER BY ${orderBy}
      LIMIT $1`,
    [Math.min(Number(req.query.limit) || 20, 100)]);
  res.json(rows);
});
```

`${orderBy}` is still string-building, but **only your own constants** can ever get there. The user picks a key, not SQL. Use the same pattern for optional filters: add `AND seller_id = $2` from your own code, and pass the value as a parameter.

> ⚠️ `SORTS[req.query.sort]` with `sort=__proto__` or `sort=constructor` returns a non-string from the prototype chain. Use `Object.hasOwn(SORTS, key)` or a `Map` if keys come straight from users.

### 5.2 When names really are dynamic: quote them

Sometimes the identifier comes from your own data (an admin tool that exports a chosen table, a per-seller schema from Lesson 12.2). Quote it as an identifier:

```js
const pg = require('pg');
pg.escapeIdentifier('price');                       // "price"
pg.escapeIdentifier('Price"; DROP TABLE x; --');    // "Price""; DROP TABLE x; --"
pg.escapeIdentifier('price DESC');                  // "price DESC"   → ERROR: column "price DESC" does not exist
```

Quoting makes the input **one name**, never code. It doesn't check that the name is *allowed*: `"customers"` is a perfectly valid identifier. So **check against an allow-list first, then quote**.

`pg.escapeLiteral()` exists too (`'Rahim''s'`). Prefer a parameter for values. Use `escapeLiteral` only where parameters can't go, such as in `CREATE ROLE … PASSWORD '…'` or a `DO` block.

---

## 6. Injection inside the database: PL/pgSQL `EXECUTE`

Parameterizing the Node.js side isn't enough if a **function** builds SQL. A reporting helper:

```sql
CREATE FUNCTION shop.count_products_unsafe(p_column text, p_value text)
RETURNS bigint LANGUAGE plpgsql AS $$
DECLARE n bigint;
BEGIN
  EXECUTE 'SELECT count(*) FROM shop.products WHERE is_published AND '
          || p_column || ' = ''' || p_value || ''''
     INTO n;
  RETURN n;
END $$;
```

The app calls it **correctly**, with parameters: `pool.query('SELECT shop.count_products_unsafe($1, $2)', [col, val])`. It's still injectable, because the function puts the values into SQL text **inside** the database:

```sql
SELECT shop.count_products_unsafe('sku', 'KIT-MUG-350');                              -- 1
SELECT shop.count_products_unsafe('sku', 'x'' OR true OR ''a'' = ''b');                -- 8  (every product, drafts too)
SELECT shop.count_products_unsafe('(SELECT count(*) FROM shop.customers) > 0 OR sku', 'x');   -- 6 (probing another table)
SELECT shop.count_products_unsafe('sku', 'x''; DELETE FROM shop.orders; SELECT ''1');  -- 1
SELECT count(*) FROM shop.orders;                                                       -- 0 !
```

The last call returned a harmless-looking `1` and **deleted every order**: PL/pgSQL's `EXECUTE` runs every statement in the string.

The fix has the same two parts as in Node.js: **allow-list the identifier**, and pass **values with `USING`**:

```sql
CREATE FUNCTION shop.count_products(p_column text, p_value text)
RETURNS bigint LANGUAGE plpgsql AS $$
DECLARE n bigint;
BEGIN
  IF p_column NOT IN ('sku', 'name') THEN
    RAISE EXCEPTION 'count_products: column % is not allowed', p_column
      USING ERRCODE = 'invalid_parameter_value';
  END IF;

  EXECUTE format('SELECT count(*) FROM shop.products WHERE is_published AND %I = $1', p_column)
     INTO n
    USING p_value;            -- $1 inside EXECUTE = a real parameter, never parsed as SQL
  RETURN n;
END $$;
```

```sql
SELECT shop.count_products('sku', 'KIT-MUG-350');                         -- 1
SELECT shop.count_products('sku', 'x'' OR true OR ''a'' = ''b');           -- 0
SELECT shop.count_products('(SELECT count(*) FROM shop.customers) > 0 OR sku', 'x');
-- ERROR:  count_products: column (SELECT count(*) FROM shop.customers) > 0 OR sku is not allowed
```

> 💡 The allow-list only holds **text** columns. Comparing `seller_id` (bigint) with a `text` parameter fails with `operator does not exist: bigint = text`. A function that searches columns of different types needs one parameter per type, or one function per column.

`format()` placeholders, and the older `quote_*` functions:

| | Use for | Example → output |
|---|---|---|
| `%I` / `quote_ident()` | Identifiers | `'Price'` → `"Price"`, `'order'` → `"order"`, `'price'` → `price` |
| `%L` / `quote_nullable()` | Literal values (when `USING` isn't possible) | `'Rahim''s'` → `'Rahim''s'`, `NULL` → `NULL` |
| `%s` | Text **as is**: SQL you wrote yourself | `'raw; text'` → `raw; text` (**unsafe for input**) |
| `USING` | Values: the best choice | no quoting at all |

`quote_literal(NULL)` returns `NULL`, which makes the whole concatenated string `NULL` and `EXECUTE` fails. `%L` and `quote_nullable` write the word `NULL` instead.

> 🛡️ **`SECURITY DEFINER` functions** (they run with the owner's rights, Lesson 13.1) need extra care: an injection there runs **as the owner**. Also give them a fixed `SET search_path = shop, pg_temp` so a caller can't shadow tables with objects of their own. The PostgreSQL docs section "Writing SECURITY DEFINER Functions Safely" explains why `pg_temp` goes last.

---

## 7. Defense in depth

Parameters remove injection. These limit the damage from the one query someone forgets.

### 7.1 The API shouldn't own the tables

Section 3 ran as `shopnest_app`, the owner, the way ShopNest's API connected before Lesson 13.1. Since 13.1, the API connects as **`shopnest_web`**: it owns nothing, has `SELECT`/`INSERT`/`UPDATE` on the `shop` tables (`DELETE` only where needed, and **not** on `orders` or `payments`), no `TRUNCATE`, no DDL, and a role-level `statement_timeout`.

The same **unsafe** endpoint, run once as each role (attacks adjusted as in section 3.4; the timeout was set to `3s` for this test):

| Injected statement | As `shopnest_app` (owner) | As `shopnest_web` |
|---|---|---|
| `DROP TABLE shop.orders` | works | `ERROR: must be owner of table orders` |
| `ALTER TABLE shop.customers ADD COLUMN …` | works | `ERROR: must be owner of table customers` |
| `TRUNCATE shop.orders` | works | `ERROR: permission denied for table orders` |
| `DELETE FROM shop.orders` | works (`DELETE 2`) | `ERROR: permission denied for table orders` |
| `UPDATE shop.products SET price = 0.01 …` | works | **works** (`UPDATE 1`) |
| `pg_sleep(10)` | waits 10 s | `ERROR: canceling statement due to statement timeout` after 3001 ms |

Because the whole multi-statement string is one transaction, each failure also rolled back the rest of the injected input.

Least privilege turns "drop the database" into "damage what the API is allowed to touch". It **doesn't** stop the `UPDATE`, or the `UNION` theft from section 3.3: the API must be able to read `customers` and change `products`, so an injection can too. Don't count on Row-Level Security here either. RLS (Lesson 13.2) catches **forgotten** tenant filters, but injected SQL can change `app.seller_id` itself with `set_config()` (any role can call it), so it is no defense against injection. Only parameters close the hole.

### 7.2 Don't show errors to users

```js
app.use((err, req, res, next) => {
  req.log.error({ err, code: err.code }, 'request failed');   // full detail in YOUR logs
  res.status(500).json({ error: 'Something went wrong' });     // nothing useful for an attacker
});
```

`syntax error at or near "s" (position 118)` tells an attacker that input reaches SQL, and where. Section 3.4's attacker fixed their payload by reading exactly that kind of message.

### 7.3 Watch the logs

PostgreSQL logs every failed statement with its full text (`log_min_error_statement = error` is the default):

```
ERROR:  syntax error at or near "s" at character 118
STATEMENT:  SELECT id, name, price
                 FROM shop.products
                WHERE is_published AND name ILIKE '%Rahim's%'
ERROR:  must be owner of table orders
STATEMENT:  SELECT id, name, price FROM shop.products WHERE is_published AND name ILIKE '%x'; DROP TABLE shop.orders; ...
```

A parameterized query **can't** produce a syntax error from user input. So any `42601` (syntax error) from the app's role in production is either a bug or someone probing, and worth an alert. A burst of `must be owner` or `permission denied` errors from the API role is a stronger signal still. (Lesson 15.3 turns this into monitoring.)

### 7.4 Find it in code review

Every injection starts as SQL text built with `${…}` or `+`. A rough search finds the candidates:

```bash
grep -rnE '\$\{|" \+ |\+ "|queryRawUnsafe|sql\.raw' src/
```

```
src/x.js:1:const a = await pool.query(`SELECT * FROM t WHERE id = ${id}`);
src/x.js:3:const sql = `SELECT * FROM t ORDER BY ${sort}`;
src/x.js:4:await prisma.$queryRawUnsafe(sql);
src/x.js:5:const c = await client.query("SELECT * FROM t WHERE name = '" + name + "'");
```

It also matches safe code (`${orderBy}` from an allow-list), so a person decides. The rule for review: **`${…}` inside SQL is allowed only for your own constants, and every one needs a comment saying where the value comes from.**

---

## 8. Three more places it hides

### 8.1 Second-order injection

Data that is **already in your database** is input too. Signup is parameterized, so this name is stored safely as plain text:

```js
await pool.query('INSERT INTO shop.customers (email, full_name) VALUES ($1, $2)',
  ['mallory@mail.com', `Mallory' UNION SELECT email, phone FROM shop.customers --`]);
```

Weeks later, a "welcome email" job trusts data from its own database:

```js
const r = await pool.query(
  `SELECT full_name, email FROM shop.customers WHERE full_name = '${c.full_name}'`);   // VULNERABLE
```

```
     full_name     |      email
-------------------+------------------
 karim@mail.com    |
 nadia@mail.com    | +8801811000003
 tanvir@mail.com   |
 fatema.k@mail.com | +8801911000004
 mallory@mail.com  |
 rahim@mail.com    | +8801711000001
```

The attack was stored on Monday and ran on Friday, in a different program. Rule: **every value is a parameter**, whether it comes from a request, a file, a queue or your own tables.

### 8.2 `LIKE` wildcards: not injection, still a bug

The safe search from section 4 passes `%` and `_` through as **pattern** characters:

| `q` | Rows |
|---|---|
| `%` | 6 (every published product) |
| `_` | 6 |

That's not injection (the input can't leave the pattern), but it lets anyone list the whole catalog, and patterns like `%a%b%c%d%e%` cost real CPU on big tables. If the search box means "contains this text", escape the pattern characters:

```js
const likeEscape = s => s.replace(/[\\%_]/g, '\\$&');   // \ is LIKE's default escape character
await pool.query(`… WHERE name ILIKE '%' || $1 || '%'`, [likeEscape(q)]);
// q = '%' → 0 rows;  q = 'jute' → 2 rows
```

(For a real search bar, full-text search from Lesson 6.5 with `websearch_to_tsquery($1)` is the better tool. It's built for user input.)

### 8.3 ORMs and query builders

ORMs parameterize for you, until someone uses the escape hatch. The safe and unsafe forms often look almost the same:

```js
// Prisma
await prisma.$queryRaw`SELECT * FROM shop.products WHERE name ILIKE ${'%' + q + '%'}`;      // safe: tagged template → $1
await prisma.$queryRawUnsafe(`SELECT * FROM shop.products WHERE name ILIKE '%${q}%'`);      // VULNERABLE
await prisma.$queryRawUnsafe('SELECT * FROM shop.products WHERE name ILIKE $1', `%${q}%`); // safe: values as arguments

// Drizzle
await db.execute(sql`SELECT * FROM shop.products WHERE name ILIKE ${'%' + q + '%'}`);    // safe: ${} becomes a parameter
await db.execute(sql`SELECT * FROM shop.products ORDER BY ${sql.raw(req.query.sort)}`); // VULNERABLE
await db.execute(sql`SELECT * FROM shop.products ORDER BY ${sql.identifier(col)}`);     // quoted name; still allow-list col
```

The pattern: a **tagged template** (`` sql`…` ``, `` $queryRaw`…` ``) turns `${}` into parameters. A **plain template string** passed to anything (`` `…${q}…` ``) is string-building. The difference is one missing word before the backtick. Anything called `raw` or `Unsafe` deserves the same review as a hand-built string. (Lesson 16.1 covers Prisma and Drizzle properly.)

---

## 9. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| `` `… '${q}'` `` in a query | `500` on an apostrophe, data leaks | `$1` and a values array |
| Escaping by hand (`q.replace(/'/g, "''")`) | Works until an edge case (backslashes, encodings, numbers without quotes) | Parameters. The server never parses the value |
| `ORDER BY $1` | No error, rows in random order | Allow-list map of your own SQL fragments |
| `IN (${ids.join(',')})` | Injection through one bad "id" | `= ANY($1::bigint[])` |
| Trusting values from your own tables | Second-order injection in a batch job | Every value is a parameter, wherever it came from |
| `EXECUTE '…' \|\| p_value` in PL/pgSQL | Injection even though the app used parameters | `format('%I')` for names, `USING` for values |
| `quote_literal(x)` where `x` can be `NULL` | `EXECUTE` of a NULL string fails | `%L` / `quote_nullable`, or better `USING` |
| `$queryRawUnsafe`, `sql.raw` with input | Injection through the ORM | Tagged templates; allow-list anything raw |
| API connects as the table owner | Injection can `DROP`/`ALTER`/`TRUNCATE` | Connect as `shopnest_web` (Lesson 13.1) |
| Sending `err.message` to the client | Attacker sees the query shape | Generic error to users, details in logs |
| Thinking "it only returns a count, so it's safe" | Time-based blind extraction | Parameters; `statement_timeout` limits the damage |

---

## 10. Exercises

**Q1.** Why does `q = "' OR true --"` return the unpublished drafts, even though the query says `WHERE is_published AND …`? Write the `WHERE` clause PostgreSQL actually evaluates, with parentheses.

**Q2.** Rewrite this endpoint safely. `minPrice` and `maxPrice` are optional, and `category` is a slug:

```js
let sql = `SELECT id, name, price FROM shop.products p
           JOIN shop.categories c ON c.id = p.category_id
           WHERE p.is_published AND c.slug = '${req.query.category}'`;
if (req.query.minPrice) sql += ` AND p.price >= ${req.query.minPrice}`;
if (req.query.maxPrice) sql += ` AND p.price <= ${req.query.maxPrice}`;
const { rows } = await pool.query(sql);
```

**Q3.** An admin tool lets staff export one table as CSV: `GET /admin/export?table=products`. Write the query code. Which tables should it allow, and why isn't `pg.escapeIdentifier()` alone enough?

**Q4.** Fix this function so it can't be injected. Keep the dynamic table name (one partition per month, Lesson 12.1):

```sql
CREATE FUNCTION shop.orders_in_month(p_month text, p_status text)
RETURNS bigint LANGUAGE plpgsql AS $$
DECLARE n bigint;
BEGIN
  EXECUTE 'SELECT count(*) FROM shop.orders_' || p_month || ' WHERE status = ''' || p_status || '''' INTO n;
  RETURN n;
END $$;
```

**Q5.** A teammate says: "We use parameters everywhere now, so the API can go back to connecting as `shopnest_app`. `shopnest_web` just causes permission errors." Give two reasons to keep `shopnest_web`.

**Q6.** Why does `pool.query('SELECT 1; SELECT 2')` work, but `pool.query('SELECT 1; SELECT $1', [2])` fail? Why is that failure a good thing?

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** The string becomes `name ILIKE '%' OR true --%'`, and `--%'` is a comment. `AND` binds tighter than `OR`:

```sql
WHERE (is_published AND name ILIKE '%') OR true
```

The `OR true` makes it true for **every** row, published or not. The `is_published` check only lives inside the left side, which no longer matters.

**A2.** Values become parameters. The optional filters are **fixed SQL that you write**. Only the parameter numbers change:

```js
const where  = ['p.is_published', 'c.slug = $1'];
const params = [String(req.query.category ?? '')];

if (req.query.minPrice !== undefined) {
  params.push(req.query.minPrice);
  where.push(`p.price >= $${params.length}`);       // our own text: "$2", "$3"
}
if (req.query.maxPrice !== undefined) {
  params.push(req.query.maxPrice);
  where.push(`p.price <= $${params.length}`);
}

const { rows } = await pool.query(
  `SELECT p.id, p.name, p.price
     FROM shop.products p
     JOIN shop.categories c ON c.id = p.category_id
    WHERE ${where.join(' AND ')}
    ORDER BY p.name`,
  params);
```

`${where.join(' AND ')}` only ever contains strings from this code. A `minPrice` of `abc` now fails with `invalid input syntax for type numeric`. Validate it first and return a `400`, so users never see a `500`.

**A3.**

```js
const EXPORTABLE = new Map([          // allow-list: the key users send → the table we query
  ['products',   'shop.products'],
  ['categories', 'shop.categories'],
  ['orders',     'shop.orders'],
]);

app.get('/admin/export', requireStaff, async (req, res) => {
  const table = EXPORTABLE.get(String(req.query.table));
  if (!table) return res.status(400).json({ error: 'unknown table' });
  const { rows } = await pool.query(`SELECT * FROM ${table}`);   // only our own constants reach SQL
  res.type('text/csv').send(toCsv(rows));
});
```

Leave out `customers` (personal data) and `sellers` (other people's accounts), or give them their own export with a narrower column list. `pg.escapeIdentifier()` alone would turn `customers` into `"customers"`, a **valid** name, and happily export it. Quoting stops injection. It doesn't decide what's allowed.

**A4.**

```sql
CREATE OR REPLACE FUNCTION shop.orders_in_month(p_month text, p_status text)
RETURNS bigint LANGUAGE plpgsql AS $$
DECLARE n bigint;
BEGIN
  IF p_month !~ '^\d{4}_(0[1-9]|1[0-2])$' THEN          -- e.g. 2026_12
    RAISE EXCEPTION 'orders_in_month: bad month %', p_month
      USING ERRCODE = 'invalid_parameter_value';
  END IF;

  EXECUTE format('SELECT count(*) FROM shop.%I WHERE status = $1', 'orders_' || p_month)
     INTO n
    USING p_status;
  RETURN n;
END $$;
```

The month is checked against a strict pattern (an allow-list by shape), the table name is quoted with `%I`, and the status is a real parameter with `USING`. A month whose partition doesn't exist fails with `relation "shop.orders_2031_01" does not exist`. Querying the parent table `shop.orders` with `WHERE placed_at …` would let partition pruning (Lesson 12.1) do this without any dynamic SQL, which is the better design.

**A5.** (1) Parameters protect only the code that uses them. One forgotten query, a new hire's endpoint, or a library's raw query can still be injected, and as the **owner** that injection can `DROP`, `ALTER` and `TRUNCATE` (section 7.1). (2) Injection isn't the only risk: a stolen connection string, an SSRF bug, or a bad deploy script all act with the API's rights. `shopnest_web`, with no DDL, no `TRUNCATE` and no `DELETE` on `orders`, limits every one of them. (Also: its role-level `statement_timeout` would stop slow migrations if the owner shared it, and the "permission errors" are the point: each one is a query that tried to do something the API should never do.)

**A6.** With no values, node-postgres sends the text in a **simple Query** message, and PostgreSQL runs every statement in it. With values, it uses the **extended** protocol (`Parse` / `Bind` / `Execute`), and `Parse` accepts exactly one statement:

```
ERROR: cannot insert multiple commands into a prepared statement
```

That's good because it blocks **stacked queries**: even if injection slipped into a parameterized query's text somehow, the attacker couldn't add `; DELETE …` after it. `queryMode: 'extended'` gives the same guarantee to queries with no parameters.

</details>

---

## Summary

- SQL injection has **one cause**: user input becoming part of the SQL **text**. Banning characters or escaping by hand doesn't fix it reliably.
- Real attacks on one unsafe search: a **syntax error** on `'`, **`OR true`** to skip filters, **`UNION`** to read any table (schema via `information_schema`), **stacked queries** to change data, and **`pg_sleep`** for blind probing.
- The fix: **`$1` parameters** with a values array. The extended protocol parses the query **before** the values arrive, so a value can never become code. As a bonus, it allows only one statement.
- Parameters can't be identifiers. For columns, sort orders and tables, use an **allow-list map** of your own SQL. Use `pg.escapeIdentifier()` / `%I` only on top of an allow-list.
- In PL/pgSQL: **`format('%I')`** for names, **`EXECUTE … USING`** for values. A function that concatenates is injectable even when the app passes parameters.
- **Every value is a parameter**: from requests, files, queues **and your own tables** (second-order injection). Escape `%`/`_` if `LIKE` input should be literal.
- With ORMs: **tagged templates** are safe; `$queryRawUnsafe` with a built string and `sql.raw(input)` are not.
- **Defense in depth**: the API role shouldn't own tables (no `DROP`), set a `statement_timeout`, keep error messages generic, and alert on syntax errors from the app role.

**Next:** [Lesson 14.1: pg_dump & pg_restore](../14_backup_replication_ha/1_pg_dump_pg_restore.md). If an injected `DELETE FROM shop.orders` ever gets through, you need a way back. You'll take ShopNest's daily logical backups, restore one table from them, and test that the backups actually work.
