# Lesson 1.3: psql Essentials

> **Level:** Beginner · **Time:** about 60 minutes · **Needs:** Lesson 1.2 (server running, `shopnest_app` and `shopnest_dev` created, `psql` installed on your machine)

## What you'll learn

1. Reading the `psql` prompt
2. The two kinds of input: **SQL statements** and **meta-commands** (`\...`)
3. Commands for looking around: `\l \c \dn \dt \d \du \df \di`
4. Making output readable: `\x`, `\pset`, `\timing`
5. Working faster: `\e`, `\i`, `\g`, `\gx`, `\watch`, history and tab completion
6. Moving data in and out with `\copy` and `\o`
7. Scripts and automation: `-c`, `-f`, variables, `ON_ERROR_STOP`
8. Setting up `psql` your way with a `~/.psqlrc` file

---

## 1. The ShopNest problem

New team members keep asking:
- "Which tables do we have? What columns does `products` have?"
- "Is this query slow, or is it just me?"
- "How do I load the supplier's CSV file?"
- "How do I run the setup script without clicking through a GUI?"

Every one of these can be done in **`psql`** in a few seconds. It's installed wherever PostgreSQL is, including production servers that have no GUI. Learn it well once and you can use it on any server.

---

## 2. Connect and read the prompt

```bash
psql -h localhost -U shopnest_app -d shopnest_dev
```

```
psql (18.1)
Type "help" for help.

shopnest_dev=>
```

The prompt tells you three things:

```
shopnest_dev=>      the database you're in · "=" means ready for a new statement · ">" means normal user
shopnest_dev=#      "#" means superuser. Be careful!
shopnest_dev->      "-" means the statement isn't finished yet (no ; typed)
shopnest_dev(>      inside an unclosed bracket
shopnest_dev'>      inside an unclosed quote
shopnest_dev*=>     "*" means you're inside an open transaction (BEGIN without COMMIT)
```

> 💡 If you're stuck at `->` or `'>`, either type the missing `;` or `'`, or press **Ctrl+C** to cancel the current statement (`\r` clears the query buffer too).

---

## 3. Two kinds of input

| | SQL statements | Meta-commands |
|-|----------------|---------------|
| Example | `SELECT now();` | `\dt` |
| Runs on | The **server** | The **`psql` client** (it often sends SQL for you behind the scenes) |
| Ends with | `;` (can span several lines) | End of line (no `;`) |
| Works in other clients (DBeaver, Node.js) | ✅ | ❌ They only work in `psql` |

### Getting help: these two are all you need to remember

```
\?          list every meta-command
\h          list every SQL command
\h SELECT   full syntax for SELECT
\h CREATE TABLE
```

> 🔍 **Want to see what a meta-command actually does?** Run `\set ECHO_HIDDEN on`, then `\dt`. `psql` prints the SQL query it runs against the system catalogs. It's a good way to learn the catalogs.

---

## 4. Create a sandbox to practise in

We'll design the real ShopNest tables properly in Section 2. For this lesson, create a small **sandbox** schema you can play with and delete freely.

Save this as `sandbox_seed.sql` in your learning folder:

```sql
-- sandbox_seed.sql : practice data for Lesson 1.3
DROP SCHEMA IF EXISTS sandbox CASCADE;
CREATE SCHEMA sandbox;
SET search_path TO sandbox;

CREATE TABLE categories (
    id   int  GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name text NOT NULL UNIQUE
);

CREATE TABLE products (
    id          int           GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    category_id int           NOT NULL REFERENCES categories(id),
    name        text          NOT NULL,
    price       numeric(10,2) NOT NULL CHECK (price >= 0),
    stock       int           NOT NULL DEFAULT 0,
    description text,
    created_at  timestamptz   NOT NULL DEFAULT now()
);

CREATE INDEX idx_products_category ON products(category_id);

INSERT INTO categories (name) VALUES ('Kitchen'), ('Decor'), ('Lighting');

INSERT INTO products (category_id, name, price, stock, description) VALUES
  (1, 'Ceramic Mug',      12.50, 120, 'Handmade, 350ml'),
  (1, 'Bamboo Tray',      25.00,  40, NULL),
  (2, 'Wall Clock',       35.99,  15, 'Silent movement'),
  (2, 'Jute Rug',         89.00,   0, NULL),
  (3, 'Table Lamp',       40.00,  22, 'Warm white LED'),
  (3, 'Pendant Light',   129.00,   5, NULL);

CREATE VIEW low_stock AS
  SELECT name, stock FROM products WHERE stock < 20;
```

Run it from inside `psql`:

```
shopnest_dev=> \i sandbox_seed.sql
```

> `\i` runs a file and looks for it **relative to the folder you started `psql` from**. Use `\ir` to look relative to the current script's folder instead, which is useful when one script includes another. `\cd` changes `psql`'s working folder, and `\! pwd` shows it.

---

## 5. Looking around

### 5.1 The core commands

| Command | Shows | Try it |
|---------|-------|--------|
| `\l` | Databases | `\l` |
| `\c dbname [user]` | **Connect** to another database | `\c postgres` then `\c shopnest_dev` |
| `\conninfo` | Who and where you are | `\conninfo` |
| `\dn` | Schemas | `\dn` → `public`, `sandbox` |
| `\dt [pattern]` | Tables | `\dt sandbox.*` |
| `\d name` | **Describe** one object: columns, indexes, constraints | `\d sandbox.products` |
| `\d+ name` | The same, with more detail (size, storage, comments) | `\d+ sandbox.products` |
| `\dv` | Views | `\dv sandbox.*` |
| `\di` | Indexes | `\di sandbox.*` |
| `\ds` | Sequences | `\ds sandbox.*` |
| `\df` | Functions | `\df sandbox.*` |
| `\du` | Roles (users) | `\du` |
| `\dx` | Installed extensions | `\dx` |
| `\dp` | Access privileges | `\dp sandbox.*` |
| `\dconfig [pattern]` | Server settings (PG 15+) | `\dconfig *mem*` |
| `\sf funcname` / `\sv viewname` | Show the source of a function or view | `\sv sandbox.low_stock` |

**The pattern:** `\d` = describe, then a letter for the kind of object (**t**able, **v**iew, **i**ndex, **s**equence, **f**unction, **n**amespace=schema, **u**ser). Add `+` for more detail. Add `S` to include system objects (`\dtS`).

### 5.2 Reading `\d` output

```
shopnest_dev=> \d sandbox.products
                                    Table "sandbox.products"
   Column    |           Type           | Collation | Nullable |           Default
-------------+--------------------------+-----------+----------+------------------------------
 id          | integer                  |           | not null | generated always as identity
 category_id | integer                  |           | not null |
 name        | text                     |           | not null |
 price       | numeric(10,2)            |           | not null |
 stock       | integer                  |           | not null | 0
 description | text                     |           |          |
 created_at  | timestamp with time zone |           | not null | now()
Indexes:
    "products_pkey" PRIMARY KEY, btree (id)
    "idx_products_category" btree (category_id)
Check constraints:
    "products_price_check" CHECK (price >= 0::numeric)
Foreign-key constraints:
    "products_category_id_fkey" FOREIGN KEY (category_id) REFERENCES sandbox.categories(id)
```

From one command you can see every column, its type, whether it allows NULL, its default value, and every index and rule on the table. ✅

### 5.3 `search_path`: why does `\dt` show nothing?

```
shopnest_dev=> \dt
Did not find any relations.
```

The tables are there. `psql` (and SQL in general) only looks in the schemas listed in **`search_path`**:

```sql
SHOW search_path;                    -- "$user", public
SET search_path TO sandbox, public;  -- for this session only
\dt                                  -- now shows categories and products
SELECT * FROM products;              -- no "sandbox." prefix needed
```

We'll go deeper into schemas in Lesson 1.4.

---

## 6. Making output readable

### 6.1 Expanded display: `\x`

Wide rows wrap and become hard to read. Switch to **one column per line**:

```
shopnest_dev=> \x
Expanded display is on.
shopnest_dev=> SELECT * FROM products WHERE id = 1;
-[ RECORD 1 ]-------------------------------
id          | 1
category_id | 1
name        | Ceramic Mug
price       | 12.50
stock       | 120
description | Handmade, 350ml
created_at  | 2026-12-17 06:10:00.12+00
```

- `\x` switches it on and off. **`\x auto`** uses expanded display only when the output doesn't fit the screen. This is the best setting.
- For a single query: end it with **`\gx`** instead of `;`:
  ```sql
  SELECT * FROM products WHERE id = 1 \gx
  ```

### 6.2 Make NULL visible

By default NULL shows as **blank**, which looks the same as an empty string `''`. Fix that:

```
\pset null '∅'
SELECT name, description FROM products;
```

```
     name      |   description
---------------+-----------------
 Ceramic Mug   | Handmade, 350ml
 Bamboo Tray   | ∅
 ...
```

### 6.3 Other `\pset` options

```
\pset border 2          -- full table borders
\pset linestyle unicode -- nicer box-drawing lines
\pset format csv        -- output as CSV (also: aligned, wrapped, html, latex, asciidoc)
\pset format aligned    -- back to normal
\pset pager off         -- don't open long output in "less"
```

> 💡 Long output opens in a **pager** (`less`). Press `q` to leave it, `/word` to search, and arrow keys to scroll.

### 6.4 Timing: is this query slow?

```
\timing on
SELECT count(*) FROM generate_series(1, 5000000);
-- Time: 312.456 ms
```

`\timing` measures round-trip time from the client. Lesson 10.1 covers `EXPLAIN ANALYZE`, which shows where the time is spent *inside* the server.

---

## 7. Working faster

### 7.1 Keyboard essentials

| Key or command | Action |
|-----|--------|
| **Tab** | Auto-complete table names, columns and keywords. Press it often! |
| **↑ / ↓** | Move through your query history |
| **Ctrl+R** | Search your history (type part of an old query) |
| **Ctrl+C** | Cancel the current input or a running query |
| **Ctrl+L** | Clear the screen (or `\! clear`) |
| **Ctrl+D** or `\q` | Quit |

### 7.2 Edit long queries in your editor: `\e`

```
\e          -- opens the last query in $EDITOR; save and quit to run it
\ef name    -- edit a function's source
```

Choose your editor (add this to `~/.zshrc`):

```bash
export PSQL_EDITOR="code --wait"     # VS Code
# or: export PSQL_EDITOR=nano  /  vim
```

### 7.3 Run the buffer again: `\g`, `\gx`, `\p`, `\r`

```
\p          -- print the current or last query
\g          -- run it again
\gx         -- run it again in expanded mode
\r          -- clear the buffer
```

### 7.4 Re-run every few seconds: `\watch`

Watch stock levels while another terminal makes changes:

```sql
SELECT name, stock FROM sandbox.products ORDER BY stock \watch 2
```

This runs every 2 seconds until you press Ctrl+C. It's very useful for watching queues, locks and replication lag later on.

### 7.5 Save a query result into a variable: `\gset`

```sql
SELECT count(*) AS product_count FROM sandbox.products \gset
\echo 'We have' :product_count 'products'
-- We have 6 products
```

### 7.6 Run shell commands without leaving `psql`

```
\! ls -l
\! date
```

---

## 8. Data in and out

### 8.1 Write output to a file: `\o`

```
\o /tmp/report.txt
SELECT name, price FROM sandbox.products ORDER BY price DESC;
\o                         -- stop writing to the file
\! cat /tmp/report.txt
```

### 8.2 `\copy`: import and export CSV (very important)

**Scenario:** the supplier sends `new_products.csv`.

Create it in your terminal:

```bash
cat > new_products.csv <<'EOF'
category_id,name,price,stock
1,Steel Kettle,45.00,30
2,Photo Frame,9.99,200
3,Desk Lamp,32.50,18
EOF
```

Import it in `psql`:

```
\copy sandbox.products (category_id, name, price, stock) FROM 'new_products.csv' WITH (FORMAT csv, HEADER true)
-- COPY 3
```

Export a report:

```
\copy (SELECT p.name, c.name AS category, p.price FROM sandbox.products p JOIN sandbox.categories c ON c.id = p.category_id) TO 'catalog.csv' WITH (FORMAT csv, HEADER true)
```

#### `\copy` and `COPY`: the difference matters

| | `\copy` (meta-command) | `COPY` (SQL) |
|-|--------------------|------------|
| The file is read or written on | **Your machine** (the client) | **The database server's** disk |
| Permission needed | None beyond normal table access | Superuser, or the `pg_read_server_files` / `pg_write_server_files` roles |
| Works with a container or remote server | ✅ Yes | ❌ The file would have to be *inside* the container |
| Speed | Fast (it uses `COPY` over the connection) | Fast |

> ✅ **Rule:** when you're working from your laptop, use **`\copy`**.
> ⚠️ `\copy` must fit on **one line** (no line breaks).

---

## 9. Transactions in `psql`: autocommit

By default, **every statement is committed straight away** (autocommit). To group statements:

```sql
BEGIN;
UPDATE sandbox.products SET price = price * 1.10 WHERE category_id = 3;
SELECT name, price FROM sandbox.products WHERE category_id = 3;   -- check the result
-- prompt now shows: shopnest_dev*=>   (the "*" means a transaction is open)
ROLLBACK;   -- changed your mind? undo all of it   (or COMMIT; to keep it)
```

> 💡 **Safety habit:** before a risky `UPDATE` or `DELETE`, type `BEGIN;` first. Check the row count PostgreSQL reports (for example `UPDATE 2`), then `COMMIT` or `ROLLBACK`.

**`ON_ERROR_ROLLBACK`:** normally, one typo inside a transaction breaks the whole transaction (`ERROR: current transaction is aborted`). This setting avoids that:

```
\set ON_ERROR_ROLLBACK interactive
```

With it on, `psql` quietly sets a savepoint before each statement, so a typo only cancels that one statement. "interactive" means this only happens when you're typing, not when a script is running.

---

## 10. Scripts and automation (from the shell)

```bash
# Run one command and exit
psql -h localhost -U shopnest_app -d shopnest_dev -c "SELECT count(*) FROM sandbox.products;"

# Run a script file
psql -h localhost -U shopnest_app -d shopnest_dev -f sandbox_seed.sql

# Stop at the first error, and run everything as one transaction (all or nothing)
psql -v ON_ERROR_STOP=1 --single-transaction -f sandbox_seed.sql ...

# Raw output for shell scripts: -t (tuples only = no headers), -A (unaligned)
COUNT=$(psql -h localhost -U shopnest_app -d shopnest_dev -tAc "SELECT count(*) FROM sandbox.products;")
echo "Products: $COUNT"

# Pass variables into a script
psql -v min_price=30 -f report.sql ...
#   in report.sql:   SELECT * FROM sandbox.products WHERE price >= :min_price;
#   text values need quoting with :'var'  ->  WHERE name = :'pname'
```

> ⚠️ **Without `ON_ERROR_STOP=1`, `psql` keeps going after errors.** Half of your migration runs and the exit code still says success. Always use it in scripts and CI.

| Flag | Meaning |
|------|---------|
| `-c "sql"` | Run one command |
| `-f file.sql` | Run a file |
| `-v name=value` | Set a variable |
| `-t` | Rows only, no headers or footer |
| `-A` | Unaligned output (no padding) |
| `-X` | **Don't** read `~/.psqlrc` (gives predictable script output) |
| `-q` | Quiet |
| `-1` / `--single-transaction` | Wrap the whole file in BEGIN/COMMIT |
| `-l` | List databases and exit |

---

## 11. `~/.psqlrc`: set up `psql` your way

`psql` runs `~/.psqlrc` every time it starts. Create it:

```bash
nano ~/.psqlrc
```

```
-- ~/.psqlrc
\set QUIET 1

-- Display
\pset null '∅'
\pset linestyle unicode
\pset border 2
\x auto
\timing on

-- Safety and convenience
\set ON_ERROR_ROLLBACK interactive
\set COMP_KEYWORD_CASE upper
\set HISTCONTROL ignoredups
\set HISTSIZE 5000
\set HISTFILE ~/.psql_history- :DBNAME

-- Prompt: user@db, colored, with transaction status
\set PROMPT1 '%[%033[1;32m%]%n@%/%[%033[0m%]%x%R%# '
\set PROMPT2 '%R%# '

-- Saved queries: type :name to run them
\set tables 'SELECT schemaname, relname, n_live_tup AS rows, pg_size_pretty(pg_total_relation_size(relid)) AS size FROM pg_stat_user_tables ORDER BY pg_total_relation_size(relid) DESC;'
\set activity 'SELECT pid, usename, state, now() - query_start AS runtime, left(query, 60) AS query FROM pg_stat_activity WHERE state <> ''idle'' ORDER BY runtime DESC;'

\set QUIET 0
```

Now type this in any session:

```
:tables        -- table sizes and row counts
:activity      -- what's running right now
```

> 📝 This file must be in the home folder of **the machine where `psql` runs**. If you use `docker exec ... psql`, it's the container's home folder, which is another reason to install `psql` on your own machine.
> Use `psql -X` to skip `.psqlrc` when you need plain, predictable output.

---

## 12. Cheat sheet

```
HELP          \?  (meta-commands)    \h CMD  (SQL syntax)
CONNECT       \c db [user]   \conninfo   \q
LOOK AROUND   \l  \dn  \dt  \d tbl  \d+ tbl  \dv  \di  \df  \du  \dx  \dp
OUTPUT        \x auto  \gx  \pset null '∅'  \timing on  \pset format csv
BUFFER        \e  \p  \g  \r  \watch N  \gset
FILES         \i file  \ir file  \o file  \copy ... FROM/TO 'file' CSV HEADER
SHELL         \! cmd   \cd dir   \echo text
VARIABLES     \set name value   :name   :'name'   \unset name
DEBUG         \set ECHO_HIDDEN on   \errverbose
```

---

## 13. Common mistakes

| ❌ Mistake | ✅ Fix |
|-----------|-------|
| Ending a meta-command with `;` (`\dt;`) | It usually still works, but it's not needed. Meta-commands end at the end of the line. |
| Forgetting `;` and wondering why nothing happens | Look at the prompt: `->` means it's waiting. Type `;`. |
| Using `COPY ... FROM '/home/me/file.csv'` against a container | That path is on the *server*. Use `\copy`. |
| Running scripts without `ON_ERROR_STOP=1` | Half-applied changes. Always set it in automation. |
| `\dt` shows nothing | The tables are in another schema. Check `search_path` or use `\dt *.*`. |
| Treating blank output as an empty string | Use `\pset null '∅'` so NULL is visible. |
| Leaving a `BEGIN` open | The `*` in the prompt warns you. Open transactions hold locks, so finish with COMMIT or ROLLBACK. |

---

## 14. Exercises

Use the `sandbox` schema.

**Q1.** Using only meta-commands, find: (a) every index in the `sandbox` schema, (b) the foreign key on `products`, (c) the SQL behind the `low_stock` view.

**Q2.** Show the full details of the most expensive product in expanded display, **without** switching `\x` on for the whole session.

**Q3.** Export every product with `stock = 0` to `out_of_stock.csv` with a header row. Then check the file from inside `psql` without quitting.

**Q4.** Write a one-line **shell** command that prints only the number of products in the `Lighting` category (just the number, no table borders).

**Q5.** Inside a transaction, give every Kitchen product a 20% discount, check the new prices, then undo the change. How can you tell from the prompt that a transaction was open?

**Q6.** Use `\watch` in terminal 1 to watch the `low_stock` view every 3 seconds. In terminal 2, run `UPDATE sandbox.products SET stock = 3 WHERE name = 'Ceramic Mug';`. What happens in terminal 1?

**Q7.** Save the number of categories into a variable with `\gset` and print `Categories: N` with `\echo`.

**Q8. (Challenge)** Turn on `ECHO_HIDDEN`, run `\dt sandbox.*`, and find which **system catalog** tables `psql` reads to list tables.

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```
\di sandbox.*
\d sandbox.products          -- see the "Foreign-key constraints:" section
\sv sandbox.low_stock        -- or: \d+ sandbox.low_stock
```

**A2.**
```sql
SELECT * FROM sandbox.products ORDER BY price DESC LIMIT 1 \gx
```

**A3.**
```
\copy (SELECT * FROM sandbox.products WHERE stock = 0) TO 'out_of_stock.csv' WITH (FORMAT csv, HEADER true)
\! cat out_of_stock.csv
```

**A4.**
```bash
psql -h localhost -U shopnest_app -d shopnest_dev -tAc \
  "SELECT count(*) FROM sandbox.products p JOIN sandbox.categories c ON c.id = p.category_id WHERE c.name = 'Lighting';"
# 3   (Table Lamp, Pendant Light, and Desk Lamp from the CSV import)
```

**A5.**
```sql
BEGIN;
UPDATE sandbox.products SET price = round(price * 0.80, 2) WHERE category_id = 1;
SELECT name, price FROM sandbox.products WHERE category_id = 1;
ROLLBACK;
```
While the transaction is open, the prompt shows `*` (for example `shopnest_app@shopnest_dev*=>` with the `%x` prompt from `.psqlrc`, or `shopnest_dev*=>` with the default prompt).

**A6.**
```sql
-- terminal 1
SELECT * FROM sandbox.low_stock ORDER BY stock \watch 3
```
After terminal 2's `UPDATE` (which autocommits), **Ceramic Mug appears in terminal 1's output** on the next refresh, because its stock is now 3, below 20. If terminal 2 had run `BEGIN;` first and not committed, terminal 1 would **not** see the change. That's isolation (the "I" in ACID) at work, covered in Lesson 11.

**A7.**
```sql
SELECT count(*) AS n FROM sandbox.categories \gset
\echo Categories: :n
-- Categories: 3
```

**A8.**
```
\set ECHO_HIDDEN on
\dt sandbox.*
```
The query `psql` prints reads **`pg_catalog.pg_class`** (every table, index, view and sequence; `relkind = 'r'` means an ordinary table, `'p'` a partitioned table) joined to **`pg_catalog.pg_namespace`** (schemas), and uses `pg_get_userbyid(c.relowner)` for the owner. Turn it off with `\set ECHO_HIDDEN off`.

</details>

---

## Clean up (optional)

The sandbox isn't used again after this lesson. Keep it for practice, or remove it:

```sql
DROP SCHEMA sandbox CASCADE;
```

---

## Summary

- The **prompt** tells you the database, superuser status (`#`), unfinished input (`-`) and open transactions (`*`).
- **Meta-commands** (`\...`) run in the client. **SQL** runs on the server and ends with `;`.
- To look around, use the **`\d` family**, and check **`search_path`** when tables seem to be missing.
- For readable output: **`\x auto`**, **`\pset null`**, **`\timing on`**.
- To work faster: **Tab**, **Ctrl+R**, **`\e`**, **`\gx`**, **`\watch`**, **`\gset`**.
- For CSV from your laptop, use **`\copy`**, not `COPY`.
- In scripts, always use **`-v ON_ERROR_STOP=1`**, and `-tA` for values the shell can use.
- **`~/.psqlrc`** saves your settings and shortcut queries.

**Next:** [Lesson 1.4: Databases, Schemas & Roles (Intro)](4_databases_schemas_roles_intro.md). You'll organize ShopNest into a proper cluster → database → schema → table structure.
