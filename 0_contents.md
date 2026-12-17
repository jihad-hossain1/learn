# PostgreSQL: Beginner to Advanced Learning Guide

## The practical scenario: "ShopNest"

The whole guide follows one project. You'll build the database for **ShopNest**, a small online store that grows into a busy marketplace. Each lesson adds a real need from the business:

- **Phase 1 (Beginner):** A small shop with customers, products and orders.
- **Phase 2 (Intermediate):** More sellers and reports, so data mistakes start to cost money.
- **Phase 3 (Advanced):** Thousands of orders a minute, so queries get slow and requests run at the same time.
- **Phase 4 (Production):** Backups, replicas, security, monitoring and scaling.

Each lesson has: **Concept → Scenario (the ShopNest problem) → SQL you run yourself → Common mistakes → Exercises (with solutions)**.

---

## Level 1: Beginner (Foundations)

### 1_getting_started/
| # | Lesson | ShopNest scenario |
|---|--------|-------------------|
| 1 | `1_what_is_postgresql.md`: relational databases, and how PostgreSQL compares with MySQL and MongoDB | Why ShopNest picks PostgreSQL |
| 2 | `2_installation_setup.md`: Install on Fedora or Docker, `psql`, pgAdmin/DBeaver | Start the first ShopNest server |
| 3 | `3_psql_essentials.md`: `\l \c \dt \d \x \timing`, `.psqlrc` | Look around the new database |
| 4 | `4_databases_schemas_roles_intro.md`: cluster → database → schema → table | Create `shopnest_dev` |

### 2_sql_basics/
| # | Lesson | ShopNest scenario |
|---|--------|-------------------|
| 1 | `1_data_types.md`: text, numeric, money vs numeric, boolean, date/time, timestamptz, uuid | Pick the right types for prices and dates |
| 2 | `2_create_alter_drop_table.md`: DDL basics | Create the `customers` and `products` tables |
| 3 | `3_insert_update_delete.md`: DML, `RETURNING` | Add products and change prices |
| 4 | `4_select_filtering.md`: `WHERE`, `AND/OR`, `IN`, `BETWEEN`, `LIKE/ILIKE`, `NULL` | "Find all products under $20" |
| 5 | `5_sorting_limiting_pagination.md`: `ORDER BY`, `LIMIT/OFFSET` | A product listing page |
| 6 | `6_aggregate_group_by.md`: `COUNT/SUM/AVG`, `GROUP BY`, `HAVING` | Daily sales totals |

### 3_relationships_constraints/
| # | Lesson | ShopNest scenario |
|---|--------|-------------------|
| 1 | `1_primary_keys_identity.md`: `SERIAL` vs `IDENTITY` vs UUID | IDs for orders |
| 2 | `2_foreign_keys.md`: `ON DELETE CASCADE/RESTRICT/SET NULL` | Link orders to customers |
| 3 | `3_constraints.md`: `NOT NULL`, `UNIQUE`, `CHECK`, `DEFAULT` | Stop negative stock and duplicate emails |
| 4 | `4_one_to_many_many_to_many.md`: junction tables | `orders` ↔ `order_items` ↔ `products` |
| 5 | `5_normalization.md`: 1NF to 3NF, and when to denormalize | Clean up a messy spreadsheet import |

### 4_joins_and_combining/
| # | Lesson | ShopNest scenario |
|---|--------|-------------------|
| 1 | `1_inner_left_right_full_join.md` | "Customers who have never ordered" |
| 2 | `2_self_cross_join.md` | Category trees and size × color variants |
| 3 | `3_union_intersect_except.md` | Merge the customer and newsletter lists |
| 4 | `4_subqueries.md`: scalar, `IN`, `EXISTS`, correlated | "Products priced above their category's average" |

---

## Level 2: Intermediate (Real-World SQL)

### 5_advanced_querying/
| # | Lesson | ShopNest scenario |
|---|--------|-------------------|
| 1 | `1_cte_with_clause.md` | Break a long sales report into readable steps |
| 2 | `2_recursive_cte.md` | Category hierarchy and referral chains |
| 3 | `3_window_functions.md`: `ROW_NUMBER`, `RANK`, `LAG/LEAD`, running totals | Top 3 products per category, month-over-month growth |
| 4 | `4_case_coalesce_nullif.md` | Order status labels and safe division |
| 5 | `5_date_time_mastery.md`: time zones, `date_trunc`, `generate_series`, intervals | Sales by hour in the customer's own time zone |
| 6 | `6_string_and_regex.md` | Clean phone numbers and pull out SKUs |

### 6_postgres_power_types/
| # | Lesson | ShopNest scenario |
|---|--------|-------------------|
| 1 | `1_jsonb.md`: operators, `jsonb_path`, when to use JSONB and when not to | Product attributes that differ by category |
| 2 | `2_arrays.md` | Product tags |
| 3 | `3_enums_domains_composite.md` | Order status as an enum or a lookup table |
| 4 | `4_range_types.md`: `tstzrange` and exclusion constraints | Flash sales that must not overlap |
| 5 | `5_full_text_search.md`: `tsvector`, `tsquery`, ranking | Product search bar |

### 7_transactions_data_integrity/
| # | Lesson | ShopNest scenario |
|---|--------|-------------------|
| 1 | `1_transactions_acid.md`: `BEGIN/COMMIT/ROLLBACK`, savepoints | Checkout: take stock, create the order, charge the customer |
| 2 | `2_upsert_on_conflict.md`, `MERGE` | Sync inventory from a supplier feed |
| 3 | `3_views_materialized_views.md` | A dashboard that doesn't hit the main tables every time |

### 8_programming_in_postgres/
| # | Lesson | ShopNest scenario |
|---|--------|-------------------|
| 1 | `1_functions_sql_plpgsql.md` | A function that calculates the cart total |
| 2 | `2_procedures.md` | Nightly order archiving |
| 3 | `3_triggers.md` | Automatic `updated_at` and an audit log |
| 4 | `4_error_handling_plpgsql.md` | Handle a payment failure safely |

---

## Level 3: Advanced (Performance & Concurrency)

### 9_indexing/
| # | Lesson | ShopNest scenario |
|---|--------|-------------------|
| 1 | `1_how_indexes_work_btree.md` | Why the orders page takes 8 seconds |
| 2 | `2_composite_partial_expression_indexes.md` | Index only `status = 'pending'` orders |
| 3 | `3_gin_gist_brin_hash.md` | Index JSONB and full-text search, and use BRIN on huge log tables |
| 4 | `4_covering_indexes_index_only_scans.md` | Index-only scans with `INCLUDE` |
| 5 | `5_index_pitfalls.md`: unused indexes, bloat, write cost | Clean up 40 unused indexes |

### 10_query_optimization/
| # | Lesson | ShopNest scenario |
|---|--------|-------------------|
| 1 | `1_explain_analyze.md`: how to read query plans | Diagnose a slow report |
| 2 | `2_scan_and_join_strategies.md`: seq, index and bitmap scans; nested loop, hash and merge joins | Understand why the planner chose a plan |
| 3 | `3_statistics_planner.md`: `ANALYZE`, extended statistics | Bad row estimates on correlated columns |
| 4 | `4_rewriting_slow_queries.md`: N+1, `OFFSET` pagination, keyset pagination | Infinite scroll in the product feed |
| 5 | `5_pg_stat_statements.md` | Find the top 10 most expensive queries |

### 11_concurrency_internals/
| # | Lesson | ShopNest scenario |
|---|--------|-------------------|
| 1 | `1_mvcc_explained.md`: tuples, xmin/xmax, snapshots | Why readers never block writers |
| 2 | `2_isolation_levels.md`: Read Committed, Repeatable Read, Serializable | Two buyers, one item left (overselling) |
| 3 | `3_locking.md`: row and table locks, `SELECT ... FOR UPDATE`, `SKIP LOCKED` | A job queue table for order emails |
| 4 | `4_deadlocks.md` | Reproduce a deadlock and fix it |
| 5 | `5_advisory_locks.md` | Make sure only one cron job runs |
| 6 | `6_vacuum_autovacuum_bloat.md` | The table is 10 GB but only 1 GB is live data |
| 7 | `7_wal_and_storage_internals.md`: pages, TOAST, WAL | What happens on disk during an `INSERT` |

### 12_schema_design_at_scale/
| # | Lesson | ShopNest scenario |
|---|--------|-------------------|
| 1 | `1_partitioning.md`: range, list, hash | Split the `orders` table by month |
| 2 | `2_multi_tenancy_patterns.md`: shared table, schema per tenant, database per tenant | ShopNest becomes a marketplace with many sellers |
| 3 | `3_soft_delete_audit_history.md` | "Restore my deleted product" |
| 4 | `4_zero_downtime_migrations.md` | Add a column to a 100M-row table safely |

---

## Level 4: Production (DBA & Architecture)

### 13_security/
| # | Lesson | ShopNest scenario |
|---|--------|-------------------|
| 1 | `1_roles_privileges.md`: least privilege, `GRANT/REVOKE` | Separate roles for the app, analysts and admins |
| 2 | `2_row_level_security.md` | Sellers see only their own orders |
| 3 | `3_pg_hba_ssl_secrets.md` | Lock down network access |
| 4 | `4_sql_injection_prevention.md` | Parameterized queries in Node.js |

### 14_backup_replication_ha/
| # | Lesson | ShopNest scenario |
|---|--------|-------------------|
| 1 | `1_pg_dump_pg_restore.md` | Daily logical backups |
| 2 | `2_pitr_wal_archiving.md`: pgBackRest | "Restore to 14:31, just before the bad `DELETE`" |
| 3 | `3_streaming_replication.md`: read replicas | Send reports to a replica |
| 4 | `4_logical_replication_cdc.md` | Stream changes to search and analytics |
| 5 | `5_high_availability_failover.md`: Patroni | The primary dies at 3 AM |

### 15_performance_tuning_ops/
| # | Lesson | ShopNest scenario |
|---|--------|-------------------|
| 1 | `1_postgresql_conf_tuning.md`: `shared_buffers`, `work_mem`, and related settings | Tune the server for a 16 GB machine |
| 2 | `2_connection_pooling_pgbouncer.md` | 2,000 app connections hit a server that allows 100 |
| 3 | `3_monitoring.md`: `pg_stat_*`, logs, Prometheus/Grafana | Build a health dashboard |
| 4 | `4_upgrades.md`: `pg_upgrade`, minor vs major versions | Upgrade from PostgreSQL 16 to 18 |

### 16_ecosystem_and_app_integration/
| # | Lesson | ShopNest scenario |
|---|--------|-------------------|
| 1 | `1_postgres_with_nodejs.md`: `pg`, Prisma/Drizzle, transactions in app code | ShopNest API checkout endpoint |
| 2 | `2_extensions.md`: `pgcrypto`, `pg_trgm`, `uuid-ossp`, PostGIS | Fuzzy search and "stores near me" |
| 3 | `3_pgvector_ai_search.md` | "Similar products" recommendations |
| 4 | `4_listen_notify_queues.md` | Real-time order notifications |
| 5 | `5_timeseries_and_analytics.md`: TimescaleDB, Citus overview | Analytics on clickstream data |

### 17_capstone/
| # | Lesson |
|---|--------|
| 1 | `1_full_shopnest_schema.md`: the complete production schema, end to end |
| 2 | `2_load_test_and_optimize.md`: generate 10M rows, find slow spots, fix them |
| 3 | `3_interview_questions.md`: common PostgreSQL interview questions with answers |

---

## How to use this guide

1. Run PostgreSQL in Docker: `docker run --name pg -e POSTGRES_PASSWORD=pass -p 5432:5432 -d postgres:18`
2. Do the lessons in order, because each one builds on the ShopNest schema from earlier lessons.
3. Type every query yourself instead of copying it.
4. Try the exercises before you look at the solutions.
