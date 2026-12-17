# Lesson 1.1: What Is PostgreSQL?

> **Level:** Beginner · **Time:** about 30 minutes · **Needs:** nothing yet (we install PostgreSQL in Lesson 1.2)

## What you'll learn

1. What a database is, and why a spreadsheet or plain files stop being enough
2. What "relational" means: tables, rows, columns and relationships
3. What PostgreSQL is and what it's good at
4. How PostgreSQL compares with MySQL, SQLite and MongoDB
5. How PostgreSQL works inside, at a high level (client, server, processes, disk)
6. Why ShopNest chooses PostgreSQL

---

## 1. The ShopNest problem

You've just started **ShopNest**, a small online store that sells home goods. For now, everything lives in a Google Sheet:

| order_id | customer_name | customer_email   | product      | price | qty | date       |
|----------|---------------|------------------|--------------|-------|-----|------------|
| 1        | Rahim Uddin   | rahim@mail.com   | Ceramic Mug  | 12.50 | 2   | 2026-12-01 |
| 2        | Karim Ahmed   | karim@mail.com   | Bamboo Tray  | 25.00 | 1   | 2026-12-01 |
| 3        | Rahim Uddin   | rahim@mail.co    | Table Lamp   | 40.00 | 1   | 2026-12-02 |
| 4        | Nadia Islam   | nadia@mail.com   | Ceramic Mug  | 12.00 | 3   | 2026-12-02 |

It works at first. Then the shop grows, and problems show up:

| Problem | Where it shows in the sheet |
|---------|-------------------|
| **Inconsistent data** | Rahim's email is `mail.com` in row 1 and `mail.co` in row 3. Which one is right? |
| **Duplicated data** | The Ceramic Mug price is stored in every row. When it changes, which rows do you update? (It's 12.50 in row 1 and 12.00 in row 4.) |
| **No rules** | Nothing stops someone from typing `qty = -5` or `price = "abc"`. |
| **Concurrent edits** | Two staff members edit at the same time and one person's change overwrites the other's. |
| **Partial failures** | The order row is saved, but the stock update fails. Now the stock count is wrong. |
| **Scale** | At 500,000 rows, the sheet becomes very slow. |
| **Security** | Anyone with the link can see every customer's email address. |

A **database management system (DBMS)** exists to solve exactly these problems.

---

## 2. What is a database?

- A **database** is an organized collection of data.
- A **DBMS** is the software that stores, protects and serves that data. PostgreSQL is a DBMS.

People often say "the database" when they mean either one. Here's what a DBMS gives you that files and spreadsheets don't:

| Feature | What it means for ShopNest |
|---------|---------------------------|
| **Structure** | Each column has a type. `price` must be a number. |
| **Constraints** | Rules such as "qty must be > 0" and "email must be unique". |
| **Transactions** | "Create the order **and** reduce stock": either both happen or neither does. |
| **Concurrency** | 1,000 shoppers can check out at the same time without corrupting data. |
| **Query language** | Ask questions with SQL: "Total sales this week per product?" |
| **Durability** | Once an order is confirmed, a power cut won't lose it. |
| **Security** | Roles and permissions control who can see what. |

---

## 3. What does "relational" mean?

A **relational database** stores data in **tables**, also called *relations*. Tables are linked to each other through **keys**.

Here's the ShopNest sheet split into proper relational tables:

```
customers                         products
+----+-------------+----------------+    +----+-------------+-------+
| id | name        | email          |    | id | name        | price |
+----+-------------+----------------+    +----+-------------+-------+
| 1  | Rahim Uddin | rahim@mail.com |    | 1  | Ceramic Mug | 12.50 |
| 2  | Karim Ahmed | karim@mail.com |    | 2  | Bamboo Tray | 25.00 |
| 3  | Nadia Islam | nadia@mail.com |    | 3  | Table Lamp  | 40.00 |
+----+-------------+----------------+    +----+-------------+-------+
        ^                                        ^
        | customer_id                            | product_id
        |                                        |
orders                               order_items
+----+-------------+------------+    +----------+------------+-----+------------+
| id | customer_id | created_at |    | order_id | product_id | qty | unit_price |
+----+-------------+------------+    +----------+------------+-----+------------+
| 1  | 1           | 2026-12-01 |    | 1        | 1          | 2   | 12.50      |
| 2  | 2           | 2026-12-01 |    | 2        | 2          | 1   | 25.00      |
| 3  | 1           | 2026-12-02 |    | 3        | 3          | 1   | 40.00      |
| 4  | 3           | 2026-12-02 |    | 4        | 1          | 3   | 12.00      |
+----+-------------+------------+    +----------+------------+-----+------------+
```

Now:
- Rahim's email is stored **once**. You fix it in one place.
- Each product's current price is stored **once**. `order_items.unit_price` records the price **at the time of purchase**, which is intentional history, not duplication.
- `orders.customer_id = 1` **refers** to a row in `customers`. The database can refuse an order for a customer who doesn't exist.

### Key vocabulary

| Term | Meaning | ShopNest example |
|------|---------|------------------|
| **Table** | A collection of rows of the same kind | `customers` |
| **Row** (tuple, record) | One item | Rahim's customer record |
| **Column** (attribute, field) | One property, with a type | `email TEXT` |
| **Primary key (PK)** | A column that uniquely identifies each row | `customers.id` |
| **Foreign key (FK)** | A column that points to another table's PK | `orders.customer_id → customers.id` |
| **Schema** | The structure: tables, columns, types and rules | The ShopNest design above |
| **SQL** | Structured Query Language, used to define and query data | `SELECT * FROM customers;` |

Here's a preview of SQL. You'll write this yourself in Lesson 2:

```sql
-- "Who bought what, and for how much?"
SELECT c.name, p.name AS product, oi.qty, oi.unit_price
FROM orders o
JOIN customers   c  ON c.id = o.customer_id
JOIN order_items oi ON oi.order_id = o.id
JOIN products    p  ON p.id = oi.product_id;
```

Notice that you describe **what** you want and the database decides **how** to get it. That's why SQL is called a *declarative* language.

---

## 4. So what is PostgreSQL?

**PostgreSQL** (pronounced "post-gres-Q-L", or just "Postgres") is a free, open-source **object-relational database system**.

- **Origin:** the POSTGRES project at UC Berkeley (1986, Prof. Michael Stonebraker). It added SQL in 1996 and was renamed PostgreSQL.
- **License:** the PostgreSQL License, which is MIT-like. You can use it commercially at no cost, and no single company owns it.
- **Releases:** one major version per year, each supported for 5 years. PostgreSQL 18 came out in 2025.
- **Who uses it:** Instagram, Apple, Spotify, Reddit, Twitch, and the platforms behind Supabase, Neon and AWS RDS/Aurora.

### Why developers like PostgreSQL

| Strength | What it means | Where you'll use it in ShopNest |
|----------|---------------|----------------------------|
| **Standards-compliant SQL** | Close to the SQL standard, which makes the skills portable | Everywhere |
| **ACID transactions** | Reliable even under failure | Checkout (Lesson 7.1) |
| **MVCC concurrency** | Readers don't block writers, and writers don't block readers | Busy sale days (Lesson 11.1) |
| **Rich data types** | JSONB, arrays, ranges, UUID, enums, geometric types | Product attributes in JSONB (Lesson 6.1) |
| **Powerful indexing** | B-tree, GIN, GiST, BRIN, Hash, partial and expression indexes | Fast search (Lesson 9) |
| **Extensibility** | Add custom types, functions and extensions | pgvector for AI search, PostGIS for maps |
| **Advanced SQL** | CTEs, window functions, `MERGE`, `LATERAL` | Reports (Lesson 5) |
| **Full-text search** | Built in, no separate search engine needed at first | Product search bar |
| **Strong ecosystem** | Replication, backup and pooling tools, and managed cloud services | Production (Level 4) |

### "Object-relational"? What's the "object" part?

On top of plain tables, PostgreSQL supports ideas borrowed from object-oriented programming:
- **Custom types**, for example a `money_amount` domain that is always ≥ 0
- **Composite types**, a single column with sub-fields
- **Functions and operators** you write yourself, in SQL, PL/pgSQL, Python and other languages

You won't need these for a while. Just know that PostgreSQL can be *extended*, not only used.

---

## 5. ACID: the promise PostgreSQL makes

These four properties are why banks and shops trust relational databases. Here they are in ShopNest terms:

| Letter | Property | ShopNest example |
|--------|----------|------------------|
| **A** | **Atomicity**: all or nothing | Checkout creates the order **and** reduces stock. If either fails, both are undone. |
| **C** | **Consistency**: rules are always respected | `stock >= 0` can never be broken, even halfway through a transaction. |
| **I** | **Isolation**: concurrent transactions don't interfere | Two shoppers buying the last mug can't *both* succeed. |
| **D** | **Durability**: committed means saved | After "Order confirmed!", a server crash won't lose the order. PostgreSQL writes it to the WAL on disk first. |

```sql
-- Preview: atomic checkout (full version in Lesson 7.1)
BEGIN;
  INSERT INTO orders (customer_id) VALUES (1) RETURNING id;   -- say it returns 5
  INSERT INTO order_items (order_id, product_id, qty, unit_price) VALUES (5, 1, 2, 12.50);
  UPDATE products SET stock = stock - 2 WHERE id = 1;
COMMIT;   -- all three changes become visible together, or none if anything fails
```

---

## 6. PostgreSQL compared with other databases

| | **PostgreSQL** | **MySQL / MariaDB** | **SQLite** | **MongoDB** |
|---|---|---|---|---|
| **Type** | Relational (object-relational) | Relational | Relational, embedded | Document (NoSQL) |
| **Runs as** | A server process | A server process | A library inside your app (one file) | A server process |
| **SQL features** | Very rich | Good, fewer advanced features | Good, limited typing | Its own query API, no SQL |
| **JSON support** | Excellent (JSONB with indexes) | Good (JSON type) | Basic | Native, its core model |
| **Data integrity** | Strict by default | Historically looser, better now | Flexible typing | Optional schema validation |
| **Concurrency** | MVCC, very strong | MVCC (InnoDB) | Only one writer at a time | Good |
| **Best for** | General-purpose apps, complex queries, data integrity | Simple, read-heavy web apps, WordPress | Mobile apps, local tools, tests, small sites | Data with very changeable structure, fast prototyping |
| **License** | Fully open (PostgreSQL License) | GPL / Oracle-owned (MariaDB is the community fork) | Public domain | SSPL (source-available) |

### When **not** to use PostgreSQL

Knowing the limits is part of being good with any tool:
- **An embedded or offline mobile app:** use SQLite.
- **A pure cache or session store with sub-millisecond reads:** use Redis.
- **Petabyte-scale analytics:** use a columnar warehouse such as ClickHouse, BigQuery or Snowflake. PostgreSQL works up to a fair size, though.
- **Truly global multi-region writes:** look at CockroachDB or Spanner (CockroachDB uses the PostgreSQL wire protocol).

> **A common view in the industry:** "Start with PostgreSQL. Add a special-purpose database when you have a measured reason to." With JSONB, full-text search, pgvector and partitioning, PostgreSQL covers about 90% of what most apps need.

---

## 7. How PostgreSQL works (a high-level view)

You don't need the internals yet. A simple mental model will make everything later easier:

```
 Your app (Node.js)     psql (terminal)     pgAdmin (GUI)
        \                    |                   /
         \__________ TCP port 5432 _____________/
                             |
                 +-----------v-----------+
                 |      postmaster       |   main server process: listens for connections
                 +-----------+-----------+
                             | starts one process per connection
          +------------------+------------------+
          v                  v                  v
     backend #1         backend #2         backend #3    <- runs YOUR queries
          \                  |                  /
           +---------- shared memory ----------+          (shared_buffers = data cache)
                             |
     background workers: WAL writer, checkpointer, autovacuum, ...
                             |
                 +-----------v-----------+
                 |   Disk: data files    |   $PGDATA/base/...   (tables and indexes)
                 |         WAL           |   $PGDATA/pg_wal/... (a log of every change)
                 +-----------------------+
```

Key points:
1. **Client/server:** PostgreSQL runs as a server. Your app, `psql` and pgAdmin are all **clients** that connect over the network, on port **5432** by default.
2. **One process per connection:** every connection gets its own operating system process. This is why thousands of direct connections hurt performance, and why we'll use a connection pooler (PgBouncer) in Lesson 15.2.
3. **WAL (Write-Ahead Log):** every change is written to the log *before* it's applied to the data files. This is how durability and crash recovery work, and it's also how replication works.
4. **Shared buffers:** frequently used data is cached in memory.

### The hierarchy of objects

```
Cluster (one PostgreSQL server instance, one data directory)
 └── Database        e.g. shopnest_dev, shopnest_test
      └── Schema     e.g. public, sales, inventory
           └── Table, View, Function, Index, Sequence...
 └── Roles (users and groups): shared by the whole cluster
```

We'll explore this hands-on in Lesson 1.4.

---

## 8. Decision: ShopNest picks PostgreSQL

The team listed its requirements and checked each one:

| ShopNest requirement | Does PostgreSQL handle it? |
|----------------------|---------------------|
| Orders and payments must never be half-saved | ✅ ACID transactions |
| Different product types have different attributes (size, wattage, material) | ✅ JSONB, without needing a second database |
| A search bar with typo tolerance | ✅ Full-text search and `pg_trgm` |
| Sales reports: top products, month-over-month growth | ✅ Window functions and CTEs |
| Grow to millions of orders | ✅ Indexes, partitioning, read replicas |
| AI "similar products" later on | ✅ The pgvector extension |
| Free, with no vendor lock-in | ✅ Open source, available on every cloud |

**Decision:** PostgreSQL is ShopNest's main database. 🎉

---

## 9. Common beginner misconceptions

| ❌ Misconception | ✅ Reality |
|-----------------|-----------|
| "Postgres and PostgreSQL are different things." | They're the same product. Both names are official. |
| "SQL databases can't store JSON, so use MongoDB for that." | PostgreSQL's JSONB is fast and can be indexed. |
| "Relational databases don't scale." | With indexing, replicas and partitioning they scale very far. Instagram ran on PostgreSQL. |
| "A database is just storage, so put all the rules in the app." | Constraints in the database protect data from **every** client, including bugs and manual fixes. |
| "pgAdmin *is* PostgreSQL." | pgAdmin is just a client (a GUI). The server is separate. |
| "More connections means more speed." | Each connection is a process. Too many hurts performance, so use pooling. |

---

## 10. Exercises

Answer these in your own words before you look at the solutions.

**Q1.** List 3 problems with keeping ShopNest's orders in a spreadsheet, and name the database feature that solves each one.

**Q2.** In the relational design in section 3, why does `order_items` have its own `unit_price` when `products` already has a `price`?

**Q3.** A customer clicks "Pay". The order row is inserted, but the server crashes before stock is reduced. Which ACID property makes sure the database doesn't end up in this half-done state?

**Q4.** Pick the best database for each case and explain why:
  a) A note-taking app that works offline on a phone
  b) ShopNest's main order system
  c) Storing user sessions that expire after 30 minutes, with very fast reads

**Q5.** Put these in order from largest to smallest: `table`, `cluster`, `schema`, `database`.

**Q6.** Why might 5,000 app servers each opening their own connection to PostgreSQL cause trouble?

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.** Any three of these:
- Inconsistent or duplicated data → normalized tables with primary and foreign keys
- Invalid values (`qty = -5`) → data types and `CHECK` constraints
- Concurrent edits overwriting each other → MVCC and transactions
- Half-saved operations → atomic transactions
- Slow at large size → indexes
- Everyone can see everything → roles and permissions

**A2.** Prices change over time. `products.price` is the **current** price. `order_items.unit_price` is a historical record of what the customer **actually paid**. Without it, changing a product's price would rewrite the totals of past orders.

**A3.** **Atomicity**, with help from **Durability** and the WAL. If the order insert and stock update are in one transaction, a crash before `COMMIT` means *neither* change survives. On restart, PostgreSQL uses the WAL to recover to a consistent state.

**A4.**
  a) **SQLite**: it's embedded, a single file, and needs no server.
  b) **PostgreSQL**: ACID, relational integrity and complex queries.
  c) **Redis**: an in-memory key-value store with built-in expiry (TTL). PostgreSQL *could* do it, but Redis is better suited.

**A5.** `cluster` → `database` → `schema` → `table`

**A6.** PostgreSQL starts **one operating system process per connection**, and each one uses memory. Thousands of connections waste RAM and CPU, and also hit `max_connections`. The fix is a connection pooler such as **PgBouncer**, which shares a small number of real connections among many clients.

</details>

---

## Summary

- A **DBMS** gives you structure, rules, transactions, concurrency and security. Spreadsheets give you none of these.
- **Relational** means data lives in tables linked by keys, which removes duplication.
- **PostgreSQL** is a free, standards-based, extensible database with ACID guarantees, MVCC, JSONB and powerful indexing.
- It uses a **client/server** model with **one process per connection**, and the **WAL** keeps data safe.
- **ShopNest** chose PostgreSQL because it covers transactions, flexible data, search, analytics and growth in one system.

**Next:** [Lesson 1.2: Installation & Setup](2_installation_setup.md). You'll get a PostgreSQL server running and connect to it for the first time.
