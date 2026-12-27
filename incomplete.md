# Incomplete lessons

Audit of the whole guide on 2026-12-20: every lesson in `0_contents.md`, checked for a missing file, the standard parts (level line, "What you'll learn", common mistakes, exercises, solutions, summary, "Next" link), the older writing style (em dashes, short lessons), and `EXPLAIN` output that wasn't produced by PostgreSQL 18 (PostgreSQL 18 prints `rows=5.00`, older versions `rows=5`).

**Summary:** 0 lessons missing, 0 lessons to regenerate, 79 lessons fine (including 7.1 and 7.2, regenerated on 2026-12-20, 7.3, 8.1 and 8.2, regenerated on 2026-12-21, 8.3, 8.4 and 10.1–10.5, regenerated on 2026-12-26, 9.1–9.5 and 6.5, regenerated on 2026-12-27, and 5.6, written on 2026-12-27).

---

## 1. Missing

None. 5.6 was the last one, written on 2026-12-27.

---

## 2. To regenerate

These lessons exist and have every standard part, but were written in the older style: short (232–583 lines; the newer lessons run 600–1,500), with about 10–50 em dashes each, and few or no outputs from real runs. Where they show query plans, the plans are in the pre-PostgreSQL-18 format.

Regenerate one at a time with **"start lesson X.Y"**. Each must keep the migration it adds (same number, file name and table definitions): later lessons and the capstone (17.1) depend on them.

### Priority 1: little or no real output

Done (8.3 and 8.4 regenerated on 2026-12-26).

### Priority 2: the thinnest performance lessons

Done (10.1–10.5 regenerated on 2026-12-26).

### Priority 3: real data, older format

Done (9.1–9.5 and 6.5 regenerated on 2026-12-27).

---

## 3. Fine

All other lessons: 1.1–1.4, 2.1–2.6, 3.1–3.5, 4.1–4.4, 5.1–5.6, 6.1–6.4, **6.5, 7.1–7.3, 8.1–8.4, 9.1–9.5, 10.1–10.5** (regenerated), 11.1–11.7, 12.1–12.4, 13.1–13.4, 14.1–14.5, 15.1–15.4, 16.1–16.5, 17.1–17.3.

Two looked incomplete to the automatic check and aren't:

- **1.1** has no "Common mistakes" heading; it has the same content as "Common beginner misconceptions" (section 9).
- **17.3** has no "Common mistakes" and no "Next" link: it's the guide's last lesson, in question-and-answer form.

---

## 4. Regeneration progress

| Lesson | Status |
|---|---|
| 7.1 Transactions & ACID | ✅ Regenerated 2026-12-20 |
| 7.2 UPSERT & `MERGE` | ✅ Regenerated 2026-12-20 |
| 7.3 Views & materialized views | ✅ Regenerated 2026-12-21 |
| 8.1 Functions | ✅ Regenerated 2026-12-21 |
| 8.2 Procedures | ✅ Regenerated 2026-12-21 |
| 8.3 Triggers | ✅ Regenerated 2026-12-26 |
| 8.4 Error handling | ✅ Regenerated 2026-12-26 (migration 016's function body rewritten: redeliveries were rejected; same signature and outcomes) |
| 10.1 `EXPLAIN ANALYZE` | ✅ Regenerated 2026-12-26 (lab tables unchanged) |
| 10.2 Scan & join strategies | ✅ Regenerated 2026-12-26 (adds two indexes, drops them in its section 6) |
| 10.3 Statistics & planner | ✅ Regenerated 2026-12-26 (cleans up everything it creates, section 10) |
| 10.4 Rewriting slow queries | ✅ Regenerated 2026-12-26 (adds `opt_orders_placed_id_idx`, kept for 10.5) |
| 10.5 `pg_stat_statements` | ✅ Regenerated 2026-12-26 (adds a `command:` block to `compose.yaml`, carried into 13.3 and 15.1; still drops `lab` at the end) |
| 9.1 How indexes work, B-tree | ✅ Regenerated 2026-12-27 (same `lab.orders_bench` table and index names; setup now runs `VACUUM ANALYZE`) |
| 9.2 Composite, partial & expression indexes | ✅ Regenerated 2026-12-27 (skip scan sub-heading kept; leaves `orders_bench` with the primary key, `orders_bench_cust_placed_idx` and `orders_bench_placed_at_idx`; drops its other lab tables) |
| 9.3 GIN, GiST, BRIN & hash | ✅ Regenerated 2026-12-27 (drops all its lab tables; `orders_bench` untouched) |
| 9.4 Covering indexes & index-only scans | ✅ Regenerated 2026-12-27 (adds `lab.items_bench`; drops it and `lab.orders_bench` at the end) |
| 9.5 Index pitfalls | ✅ Regenerated 2026-12-27 (keeps `orders_lean`, `orders_bloated` and the `ob_idx*` names; drops its own objects instead of the whole `lab` schema) |
| 6.5 Full-text search | ✅ Regenerated 2026-12-27 (migration 010 unchanged; the GIN/GiST box now points to 9.3) |
| 5.6 Strings & regex | ✅ Written 2026-12-27 (new; no migration, drops its practice tables) |
