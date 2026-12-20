# Incomplete lessons

Audit of the whole guide on 2026-12-20: every lesson in `0_contents.md`, checked for a missing file, the standard parts (level line, "What you'll learn", common mistakes, exercises, solutions, summary, "Next" link), the older writing style (em dashes, short lessons), and `EXPLAIN` output that wasn't produced by PostgreSQL 18 (PostgreSQL 18 prints `rows=5.00`, older versions `rows=5`).

**Summary:** 1 lesson missing, 17 lessons to regenerate, 60 lessons fine (including 7.1 and 7.2, regenerated on 2026-12-20).

---

## 1. Missing

| Lesson | File | Topic (from `0_contents.md`) |
|---|---|---|
| **5.6** | `level_2/5_advanced_querying/6_string_and_regex.md` | String functions and regular expressions: "Clean phone numbers and pull out SKUs" |

Lesson 5.5 has no "Next" link to it, and no later lesson depends on it.

---

## 2. To regenerate

These lessons exist and have every standard part, but were written in the older style: short (232–583 lines; the newer lessons run 600–1,500), with about 10–50 em dashes each, and few or no outputs from real runs. Where they show query plans, the plans are in the pre-PostgreSQL-18 format.

Regenerate one at a time with **"start lesson X.Y"**. Each must keep the migration it adds (same number, file name and table definitions): later lessons and the capstone (17.1) depend on them.

### Priority 1: little or no real output

| Lesson | File | Lines | Em dashes | Adds | Problem |
|---|---|---|---|---|---|
| **7.3** | `level_2/7_transactions_data_integrity/3_views_materialized_views.md` | 490 | 11 | migration **012** (`012_reporting_views.sql`) | No measured numbers |
| **8.1** | `level_2/8_programming_in_postgres/1_functions_sql_plpgsql.md` | 552 | 16 | migration **013** (`013_pricing_functions.sql`) | 4 result tables, 3 measurements |
| **8.2** | `level_2/8_programming_in_postgres/2_procedures.md` | 438 | 10 | migration **014** (`014_order_archiving.sql`) | No measured numbers |
| **8.3** | `level_2/8_programming_in_postgres/3_triggers.md` | 471 | 18 | migration **015** (`015_triggers_and_audit_log.sql`) | 1 result table |
| **8.4** | `level_2/8_programming_in_postgres/4_error_handling_plpgsql.md` | 489 | 16 | migration **016** (`016_payment_processing.sql`) | 3 result tables, 1 measurement |

### Priority 2: the thinnest performance lessons

| Lesson | File | Lines | Em dashes | Old-format plans | Problem |
|---|---|---|---|---|---|
| **10.1** | `level_3/10_query_optimization/1_explain_analyze.md` | 361 | 15 | 16 | Plans not from PostgreSQL 18 |
| **10.2** | `level_3/10_query_optimization/2_scan_and_join_strategies.md` | 237 | 12 | 4 | Very short; few plans |
| **10.3** | `level_3/10_query_optimization/3_statistics_planner.md` | 232 | 12 | 2 | Shortest lesson in the guide |
| **10.4** | `level_3/10_query_optimization/4_rewriting_slow_queries.md` | 289 | 13 | 4 | Short |
| **10.5** | `level_3/10_query_optimization/5_pg_stat_statements.md` | 250 | 5 | 0 | Short; commands use `docker`, not `podman` |

### Priority 3: real data, older format

| Lesson | File | Lines | Em dashes | Old-format plans | Note |
|---|---|---|---|---|---|
| **9.1** | `level_3/9_indexing/1_how_indexes_work_btree.md` | 455 | 18 | 13 | Numbers match PostgreSQL 18 spot checks |
| **9.3** | `level_3/9_indexing/3_gin_gist_brin_hash.md` | 363 | 14 | 5 | |
| **9.4** | `level_3/9_indexing/4_covering_indexes_index_only_scans.md` | 273 | 12 | 7 | |
| **9.5** | `level_3/9_indexing/5_index_pitfalls.md` | 316 | 14 | 0 | |
| **9.2** | `level_3/9_indexing/2_composite_partial_expression_indexes.md` | 433 | 10 | 6 | Keep the "PostgreSQL 18: skip scan" sub-heading in section 2.1: it was tested on PostgreSQL 18.7 |
| **6.5** | `level_2/6_postgres_power_types/5_full_text_search.md` | 867 | 49 | 3 | Adds migration **010** (`010_product_search.sql`), which later lessons use (`search_vec`) |

6.5 was not in the earlier list of sections 7–11; this audit of the whole guide found it. The rest of section 6 (6.1–6.4) is in the newer style.

---

## 3. Fine

All other lessons: 1.1–1.4, 2.1–2.6, 3.1–3.5, 4.1–4.4, 5.1–5.5, 6.1–6.4, **7.1–7.2** (regenerated), 11.1–11.7, 12.1–12.4, 13.1–13.4, 14.1–14.5, 15.1–15.4, 16.1–16.5, 17.1–17.3.

Two looked incomplete to the automatic check and aren't:

- **1.1** has no "Common mistakes" heading; it has the same content as "Common beginner misconceptions" (section 9).
- **17.3** has no "Common mistakes" and no "Next" link: it's the guide's last lesson, in question-and-answer form.

---

## 4. Regeneration progress

| Lesson | Status |
|---|---|
| 7.1 Transactions & ACID | ✅ Regenerated 2026-12-20 |
| 7.2 UPSERT & `MERGE` | ✅ Regenerated 2026-12-20 |
| 7.3 Views & materialized views | ⏳ Next |
| 8.1–8.4 | ⏳ |
| 10.1–10.5 | ⏳ |
| 9.1–9.5 | ⏳ |
| 6.5 Full-text search | ⏳ |
| 5.6 String & regex | ❌ Missing: write new |
