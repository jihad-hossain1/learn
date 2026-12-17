# Lesson 14.2: PITR & WAL Archiving

> **Level:** Production · **Time:** about 90 minutes · **Needs:** Lessons 11.7 (WAL, LSNs, segments, checkpoints, `pg_walinspect`, what fills `pg_wal`), 13.1 (`shopnest_app`, `dba_rahim`), 13.3 (secrets out of Git), 14.1 (RPO/RTO, the 14:31 incident, `OVERRIDING SYSTEM VALUE`)

## What you'll learn

1. How **point-in-time recovery (PITR)** works: one **base backup** plus an unbroken chain of **archived WAL**, replayed up to the moment you choose
2. **WAL archiving** by hand: `archive_mode`, `archive_command`, `pg_stat_archiver`, what a failing archive does, and `archive_timeout`
3. **Base backups** with `pg_basebackup`, and why a copy of a running server is only usable together with its WAL
4. **Recovery by hand**: `restore_command`, `recovery.signal`, the **recovery targets**, pausing to look before you commit to a result, and **timelines**
5. **pgBackRest**, the tool to use in production: repository, stanza, full/diff/incr backups, retention, encryption, async archiving
6. **The 14:31 incident, again:** finding the **exact transaction** of the bad `DELETE` in the WAL, and stopping **one transaction** before it
7. **Restore to the side, copy back**: why you almost never rewind production itself
8. **`ops/backup/verify_pitr.sh`**, monitoring, and the mistakes that leave you with a backup that can't reach the time you need

> 🔄 This lesson adds three files: **`ops/backup/pgbackrest.conf`** (section 6.2), **`ops/backup/pitr_find_target.sql`** (section 7.3) and **`ops/backup/verify_pitr.sh`** (section 9.1). It also changes three server settings (`archive_mode`, `archive_command`, `archive_timeout`). There's no migration: nothing in the schema changes.
>
> 🧪 Two lab servers, both disposable: **`lab142m`** for the by-hand sections 3–5, and **`lab142`** for pgBackRest and the incident. The incident lab uses a busier copy of ShopNest: 40,000 generated orders, plus a procedure that places a new order every ~2 seconds, so there's real WAL to replay and real orders around the bad `DELETE`.
>
> ⚠️ Output is from PostgreSQL 18.7 and pgBackRest 2.60.1 in Docker. **About the clock:** `lab142` runs with `TZ=America/Sao_Paulo` (UTC−3) only so that its clock showed the story's times when the lab ran: the backups and the `DELETE` really happened at the times printed. Use `UTC` in your own lab; your times, LSNs and transaction ids will differ.

---

## 1. The ShopNest problem

Lesson 14.1 ended with a gap. At 14:31 Rahim ran `DELETE FROM shop.orders WHERE status = 'pending'` without the rest of his `WHERE` clause. The 02:00 dump brought back the orders that existed at 02:00. Orders placed **after** 02:00 were gone, and their `order_items` with them. Every day, ShopNest is exposed to losing up to 24 hours of orders.

The targets from Lesson 14.1's last exercise, and where this lesson gets ShopNest:

| | Nightly `pg_dump` | Target (Lesson 14.1) | After this lesson |
|---|---|---|---|
| **RPO** (data you may lose) | Up to 24 hours | 15 minutes | **About 1 minute** (section 3.4) |
| **RTO** (time to restore) | Hours on a large database (every index rebuilt) | 1 hour | Copy files + replay WAL: measured weekly (section 9.1) |

No schedule of dumps gets to a 15-minute RPO. But PostgreSQL already writes every change, as it happens, to the **WAL** (Lesson 11.7). Keep **all** of it, safely, somewhere else, and you can rebuild the database as it was at any moment you choose: 14:30:59, or **one transaction** before Rahim's `DELETE`.

---

## 2. How PITR works

```
            02:00                14:20          14:31:20               now
              │  full backup       │  incr        │  Rahim's DELETE
              ▼                    ▼              ▼
  data files: [ copy of the data directory ]
  WAL:        ──seg 04──seg 05── … ──seg 18── … ──seg 24──seg 25── …    (archived as each one fills)
              └──────────── replay ──────────────┤ stop here
```

1. A **base backup**: a copy of the whole data directory, taken while the server runs.
2. The **WAL archive**: every WAL segment, copied somewhere safe as soon as PostgreSQL finishes it. No gaps allowed.
3. To recover: put the base backup in an empty data directory, tell PostgreSQL where the archive is and **where to stop**, and start it. It replays WAL from the backup's start up to your target, exactly as crash recovery does (Lesson 11.7), then opens.

Three consequences shape the rest of the lesson:

- **Recovery is for the whole server.** Every database in the cluster goes back to 14:31 together. You can't PITR one table. That's why section 8 restores **to the side** and copies rows back.
- **The chain must be unbroken.** One missing WAL segment, and recovery can't go past it. Everything after the gap is out of reach.
- **The backup must come before the target.** You can replay WAL forward from a backup, never backward. A backup taken at 15:00 can't take you to 14:31.

| | `pg_dump` (Lesson 14.1) | PITR |
|---|---|---|
| Restores to | The moment the dump started | **Any moment** covered by a base backup + WAL |
| RPO | Time since the last dump | Time since the last **archived WAL segment** (seconds to a minute) |
| Granularity | A table, a schema, a database | The whole server |
| Major version | Any newer version | The same major version only |
| Restore speed | Rebuilds every index | Copies files, then replays WAL |

You keep both. Lesson 14.1's dumps are still the easiest way back for "last month's version of one table", and the only way to move data across major versions.

---

## 3. WAL archiving by hand

The by-hand lab: a plain server with a small `shop` schema and a backup volume mounted at `/var/backups/shopnest`. The image is `postgres:18` plus pgBackRest (`lab142/Dockerfile`, used again in section 6):

```dockerfile
FROM postgres:18
RUN apt-get update && apt-get install -y --no-install-recommends pgbackrest \
 && rm -rf /var/lib/apt/lists/* \
 && mkdir -p /var/backups/shopnest /var/log/pgbackrest /etc/pgbackrest /var/spool/pgbackrest \
 && chown -R postgres:postgres /var/backups/shopnest /var/log/pgbackrest /etc/pgbackrest /var/spool/pgbackrest
```

```bash
mkdir -p lab142 && cd lab142        # save the Dockerfile above here
docker build -t shopnest-pg-backrest:18 .
docker network create lab142net
docker run -d --name lab142m --network lab142net -e POSTGRES_PASSWORD=postgres -e TZ=UTC \
       -v lab142m_backups:/var/backups/shopnest shopnest-pg-backrest:18
```

Create `shopnest_dev` with `shop.customers`, `shop.orders` and `shop.order_items` as in earlier lessons (any small version will do), and 500 customers.

### 3.1 The settings

```sql
SELECT name, setting, context FROM pg_settings
WHERE  name IN ('wal_level', 'archive_mode', 'archive_command', 'archive_library', 'archive_timeout')
ORDER  BY name;
```

```
      name       |  setting   |  context
-----------------+------------+------------
 archive_command | (disabled) | sighup
 archive_library |            | sighup
 archive_mode    | off        | postmaster
 archive_timeout | 0          | sighup
 wal_level       | replica    | postmaster
```

| Setting | Meaning |
|---|---|
| `wal_level` | Must be `replica` (the default) or `logical`. `minimal` doesn't write enough WAL to rebuild data from a backup |
| `archive_mode` | `on`: archive every finished WAL segment. Needs a **restart** (`postmaster`). (`always` also archives on a standby, Lesson 14.3) |
| `archive_command` | A shell command that copies **one** segment. `%p` = its path (relative to the data directory), `%f` = its file name. Changeable with a reload |
| `archive_library` | Instead of a shell command, a loadable module (`basic_archive` ships with PostgreSQL). Set one or the other, not both |
| `archive_timeout` | Force a segment switch after this long, even if it isn't full (section 3.4) |

The contract for `archive_command` is strict. PostgreSQL deletes or recycles a segment only after the command **exits 0**, so:

- Exit 0 **only** when the file is safely stored. If it exits 0 and the copy is incomplete, that segment is lost for good.
- **Never overwrite** a file that's already in the archive. That would only happen through a mistake (two servers sharing one archive, say), and silently replacing good WAL with other WAL destroys your history.

### 3.2 Turn it on

```bash
docker exec -u postgres lab142m mkdir -p /var/backups/shopnest/wal_archive
```

```sql
ALTER SYSTEM SET archive_mode = on;
ALTER SYSTEM SET archive_command =
  'test ! -f /var/backups/shopnest/wal_archive/%f && cp %p /var/backups/shopnest/wal_archive/%f';
```

`test ! -f … &&` makes the command fail instead of overwriting. Restart (`docker restart lab142m`), then force the current segment to finish with `pg_switch_wal()` and watch the archiver:

```sql
SELECT pg_walfile_name(pg_current_wal_lsn()) AS current_wal_file;
SELECT pg_switch_wal();
SELECT archived_count, last_archived_wal, last_archived_time, failed_count FROM pg_stat_archiver;
```

```
     current_wal_file
--------------------------
 000000010000000000000001

 archived_count |    last_archived_wal     |      last_archived_time       | failed_count
----------------+--------------------------+-------------------------------+--------------
              1 | 000000010000000000000001 | 2026-12-17 16:53:55.353711+00 |            0
```

```bash
docker exec lab142m ls -l /var/backups/shopnest/wal_archive /var/lib/postgresql/18/docker/pg_wal/archive_status
```

```
/var/backups/shopnest/wal_archive:
-rw-------. 1 postgres postgres 16777216 Dec 17 16:53 000000010000000000000001

/var/lib/postgresql/18/docker/pg_wal/archive_status:
-rw-------. 1 postgres postgres 0 Dec 17 16:53 000000010000000000000001.done
```

The bookkeeping is in `pg_wal/archive_status/`: a finished segment gets a **`.ready`** file; the archiver runs `archive_command` for it, and on success renames it to **`.done`**. Only `.done` segments may be recycled at the next checkpoint.

### 3.3 When archiving fails

The archive is on a NAS, and the NAS mount disappears. Simulate it by pointing the command at a directory that doesn't exist, then write 200,000 orders:

```sql
ALTER SYSTEM SET archive_command = 'test ! -f /mnt/nas/wal_archive/%f && cp %p /mnt/nas/wal_archive/%f';
SELECT pg_reload_conf();
INSERT INTO shop.orders (customer_id, total) SELECT 1 + g % 500, 10 + g % 90 FROM generate_series(1, 200000) g;
SELECT pg_switch_wal();
\x
SELECT * FROM pg_stat_archiver;
```

```
-[ RECORD 1 ]------+------------------------------
archived_count     | 1
last_archived_wal  | 000000010000000000000001
last_archived_time | 2026-12-17 16:53:55.353711+00
failed_count       | 6
last_failed_wal    | 000000010000000000000002
last_failed_time   | 2026-12-17 16:54:05.105854+00
```

The `INSERT` succeeded. The application sees **nothing wrong**. The server log does:

```
LOG:  archive command failed with exit code 1
DETAIL:  The failed archive command was: test ! -f /mnt/nas/wal_archive/000000010000000000000002 && cp pg_wal/000000010000000000000002 /mnt/nas/wal_archive/000000010000000000000002
cp: cannot create regular file '/mnt/nas/wal_archive/000000010000000000000002': No such file or directory
WARNING:  archiving write-ahead log file "000000010000000000000002" failed too many times, will try again later
```

And `archive_status` shows the queue building up:

```
000000010000000000000001.done
000000010000000000000002.ready
000000010000000000000003.ready
```

Three things to understand:

1. **Order is strict.** Segment 03 waits until 02 succeeds. The archiver retries 02 forever (three quick tries, then about once a minute); it never skips ahead, because a gap would break the chain.
2. **`pg_wal` grows** until archiving works again. Nothing is recycled while it's `.ready`. That's the "failing `archive_command`" row in Lesson 11.7's "what fills `pg_wal`" table: hours of a broken archive on a busy server, and the disk fills and **the primary stops**.
3. **Your RPO is now "since the archive broke"**, and nothing in the application tells you. Alert on `pg_stat_archiver` (section 9.2).

Fix the command (`ALTER SYSTEM SET archive_command = 'test ! -f /var/backups/shopnest/wal_archive/%f && cp %p …'`, reload), and it catches up within seconds:

```
 archived_count |    last_archived_wal     | failed_count
----------------+--------------------------+--------------
              3 | 000000010000000000000003 |            6
```

`failed_count` is a counter since the last stats reset. Alert on it **increasing**, not on it being non-zero.

> ⚠️ **`cp` isn't good enough for production.** It doesn't `fsync`, so after a power cut on the archive host, a file that `cp` reported as copied can be empty or partial. It doesn't compress (16 MB per segment, even mostly-empty ones), check anything, or copy to another machine. It's here to show the mechanism. Section 6 replaces it.

### 3.4 `archive_timeout`: the RPO when the shop is quiet

A segment is archived when it's **full**: 16 MB of WAL. At 3 AM, ShopNest might take an hour to write 16 MB. Every change in that hour is only in `pg_wal` on the primary's disk, and if that disk dies, the hour is gone. So the real RPO is "however long a segment takes to fill".

`archive_timeout` caps it: if a segment has been open that long and has anything in it, PostgreSQL switches to a new one and the archiver ships the old one.

```sql
ALTER SYSTEM SET archive_timeout = '60s';
SELECT pg_reload_conf();
```

That's ShopNest's **1-minute RPO**. A switched segment is still 16 MB on disk, but mostly zeros, so it compresses to almost nothing with pgBackRest (section 6). Don't go much below `30s`. For an RPO near **zero**, archiving isn't the tool: use streaming replication (Lesson 14.3), or `pg_receivewal`, which streams WAL to the backup host as it's written instead of waiting for whole segments.

---

## 4. Base backups with `pg_basebackup`

Archived WAL is only half the story: replay needs a starting point. `pg_basebackup` copies the data directory of a running server over a replication connection:

```bash
docker exec -u postgres lab142m pg_basebackup -D /var/backups/shopnest/base/manual1 \
       -Ft -z --checkpoint=fast -P -l "lesson 14.2 manual"
```

```
waiting for checkpoint
49650/49650 kB (100%), 1/1 tablespace
```

```bash
docker exec lab142m ls -lh /var/backups/shopnest/base/manual1
```

```
-rw-------. 1 postgres postgres 180K Dec 17 16:54 backup_manifest
-rw-------. 1 postgres postgres 6.7M Dec 17 16:54 base.tar.gz
-rw-------. 1 postgres postgres  17K Dec 17 16:54 pg_wal.tar.gz
```

| Option | Why |
|---|---|
| `-Ft -z` | Tar format, gzipped. `-Fp` (plain) gives you a ready-to-use data directory instead |
| `--checkpoint=fast` | Start with an immediate checkpoint instead of waiting for the next scheduled one (up to `checkpoint_timeout`) |
| `-X stream` (the default) | Also stream the WAL written **during** the backup, into `pg_wal.tar.gz` |
| `-l` | A label, stored in `backup_label` |

### 4.1 A copy of a running server is inconsistent

The backup took a few seconds, and the server kept writing during them. Some data files were copied before a change, some after. On its own, this copy is **not a valid database**. What makes it usable is `backup_label`, which `pg_basebackup` puts at the root of `base.tar.gz`:

```bash
docker exec -u postgres lab142m tar -xzOf /var/backups/shopnest/base/manual1/base.tar.gz backup_label
```

```
START WAL LOCATION: 0/5000028 (file 000000010000000000000005)
CHECKPOINT LOCATION: 0/5000080
BACKUP METHOD: streamed
BACKUP FROM: primary
START TIME: 2026-12-17 16:54:20 UTC
LABEL: lesson 14.2 manual
START TIMELINE: 1
```

On startup, PostgreSQL sees `backup_label` and starts replaying WAL from **0/5000028**, the checkpoint at the start of the backup, instead of the last checkpoint written in `pg_control`. Replaying from there to the **end** of the backup repairs every file that was copied mid-change (full-page images, Lesson 11.7, make that work even for torn pages). Only then is the database **consistent**. So the WAL from backup start to backup end is part of the backup itself: lose it and the backup is useless, which is why `-X stream` is the default.

### 4.2 Verify it

`backup_manifest` lists every file with its size and checksum. `pg_verifybackup` checks the backup against it:

```bash
docker exec -u postgres lab142m pg_verifybackup -n /var/backups/shopnest/base/manual1
```

```
backup successfully verified
```

(`-n` skips parsing the WAL, which `pg_verifybackup` can't do inside tar files.) This proves the files weren't damaged since the backup. It doesn't prove they restore. Only a restore proves that (section 9.1).

---

## 5. Recovery by hand

After the base backup, some activity: 1,000 more orders, a **named restore point**, and then a mistake:

```sql
INSERT INTO shop.orders (customer_id, total) SELECT 1 + g % 500, 25 FROM generate_series(1, 1000) g;
SELECT pg_create_restore_point('before_price_fix');
UPDATE shop.orders SET total = 0;                -- oops: no WHERE
SELECT count(*) AS orders, sum(total) AS revenue FROM shop.orders;
SELECT pg_switch_wal();
```

```
 pg_create_restore_point
-------------------------
 0/6067EE8

 orders | revenue
--------+---------
 201000 |    0.00
```

`pg_create_restore_point()` writes a named marker into the WAL. Create one before every risky operation: a migration, a bulk fix, a big import. It costs nothing, and "restore to `before_price_fix`" is far easier than working out a timestamp later.

### 5.1 The steps

Recover into a **new** data directory, never over the damaged one: it's your evidence, and you may still need something from it.

1. Create an empty data directory (mode `0700`, owned by `postgres`) and extract `base.tar.gz` into it.
2. Tell PostgreSQL how to fetch archived WAL (`restore_command`) and where to stop (a recovery target).
3. Create an empty **`recovery.signal`** file: "this is an archive recovery, not a normal start".
4. Start the server.

```bash
docker volume create lab142r_data
docker run --rm -u postgres -v lab142r_data:/var/lib/postgresql -v lab142m_backups:/var/backups/shopnest \
       shopnest-pg-backrest:18 sh -c '
D=/var/lib/postgresql/18/docker
mkdir -p $D && chmod 700 $D
tar -xzf /var/backups/shopnest/base/manual1/base.tar.gz -C $D
cat >> $D/postgresql.auto.conf <<EOF
restore_command = '\''cp /var/backups/shopnest/wal_archive/%f %p'\''
recovery_target_name = '\''before_price_fix'\''
recovery_target_action = '\''pause'\''
archive_mode = off
EOF
touch $D/recovery.signal'

docker run -d --name lab142r --network lab142net -e TZ=UTC \
       -v lab142r_data:/var/lib/postgresql -v lab142m_backups:/var/backups/shopnest:ro shopnest-pg-backrest:18
```

`restore_command` is the mirror of `archive_command`: PostgreSQL runs it for each segment it needs (`%f`), asking for it at `%p`. The backup volume is mounted **read-only** in the recovering server: it must never write into the archive.

`archive_mode = off` matters too. This copy will soon be a second, writable server with the same history as production. If it archived into the same archive, two servers would be writing WAL there. Timelines (section 5.4) keep the file names apart, but there's no reason to take the risk with a copy.

The log tells the whole story:

```
LOG:  starting backup recovery with redo LSN 0/5000028, checkpoint LSN 0/5000080, on timeline ID 1
LOG:  restored log file "000000010000000000000005" from archive
LOG:  starting point-in-time recovery to "before_price_fix"
LOG:  redo starts at 0/5000028
LOG:  restored log file "000000010000000000000006" from archive
LOG:  completed backup recovery with redo LSN 0/5000028 and end LSN 0/5000158
LOG:  consistent recovery state reached at 0/5000158
LOG:  database system is ready to accept read-only connections
LOG:  recovery stopping at restore point "before_price_fix", time 2026-12-17 16:54:29.601312+00
LOG:  pausing at the end of recovery
HINT:  Execute pg_wal_replay_resume() to promote.
```

(Also some `cp: cannot stat '…/00000002.history'` lines: PostgreSQL checks whether the archive has newer timelines. They're expected.)

### 5.2 Look before you promote

`recovery_target_action = 'pause'` stops replay **at** the target with the server open **read-only**. Check it's the moment you wanted:

```sql
SELECT pg_is_in_recovery(), pg_get_wal_replay_pause_state();
SELECT count(*) AS orders, sum(total) AS revenue FROM shop.orders;
```

```
 pg_is_in_recovery | pg_get_wal_replay_pause_state
-------------------+-------------------------------
 t                 | paused

 orders |   revenue
--------+-------------
 201000 | 10924320.00
```

All 201,000 orders, with their totals. If this had been the wrong place, you could stop the server, change the target to a **later** one, and start again: replay continues forward from where it paused. (Going **earlier** means starting over from the base backup.) When it's right:

```sql
SELECT pg_wal_replay_resume();
```

```
LOG:  selected new timeline ID: 2
LOG:  archive recovery complete
LOG:  database system is ready to accept connections
```

The server is now **promoted**: a normal, writable server. `recovery.signal` is gone, and `backup_label` was renamed to `backup_label.old`.

### 5.3 Recovery targets

| Setting | Stops at | Use it when |
|---|---|---|
| `recovery_target_time = '2026-12-17 14:30:59-03'` | The first commit **after** that time | You know roughly when it happened |
| `recovery_target_xid = '1234'` | The commit of that transaction | You've found the bad transaction (section 7.3) |
| `recovery_target_lsn = '0/1B2C3D4'` | That WAL position | You've found the exact record |
| `recovery_target_name = 'before_price_fix'` | A restore point | Someone created one |
| `recovery_target = 'immediate'` | As soon as the backup is consistent | "Just give me the backup" |
| (none) | The end of the archived WAL | Rebuilding after losing the server |

Only **one** target may be set. And three settings control what happens there:

| Setting | Default | Meaning |
|---|---|---|
| `recovery_target_inclusive` | `on` | For `time`, `xid` and `lsn`: stop **after** the target (`on`) or just **before** it (`off`). For "undo Rahim's transaction", set it **off** |
| `recovery_target_action` | `pause` | `pause` (look first), `promote` (open read-write at once), `shutdown` (stop the server) |
| `recovery_target_timeline` | `latest` | Which history to follow if there's more than one (section 5.4) |

How time targets work: **only commit and abort records carry a timestamp.** Recovery checks each one against the target. Everything up to the last commit before the target is replayed; transactions that committed later aren't. So "14:30:59" means "every transaction that **committed** by 14:30:59", not "the data files as they were at 14:30:59".

### 5.4 Timelines

Promotion started **timeline 2**. Look at `pg_wal` in the recovered server:

```
000000010000000000000006
000000020000000000000006
000000020000000000000007
00000002.history
```

```bash
docker exec lab142r cat /var/lib/postgresql/18/docker/pg_wal/00000002.history
```

```
1	0/6067EE8	at restore point "before_price_fix"
```

The first 8 hex digits of a WAL file name are the **timeline**. The recovered server's history **branched** from timeline 1 at `0/6067EE8`: from there on, timeline 1 (production) has the bad `UPDATE`, and timeline 2 (the recovered copy) has whatever it does next. Without a new timeline, the copy would write new WAL into files named `000000010000000000000007`, the **same names** as production's real segments in the archive: two different histories under one name. The `.history` file records where each branch started, so recovery can follow the right one (`recovery_target_timeline = 'latest'` follows the newest).

You'll see timelines again in Lesson 14.3: a promoted replica starts one too.

### 5.5 Two failures to know before you need them

**The target isn't in the archive.** Ask for a time after the last archived WAL (a typo in the date, or a time zone mistake):

```
LOG:  last completed transaction was at log time 2026-12-17 16:54:33.026618+00
FATAL:  recovery ended before configured recovery target was reached
LOG:  startup process (PID 32) exited with exit code 1
LOG:  shutting down due to startup process failure
```

Good: it refuses rather than opening at the wrong point. Check the time zone in your target (always write the offset: `'2026-12-17 14:30:59-03'`) and whether the archive goes that far.

**A gap in the archive, and no target.** Delete one segment (`…08`) from a copy of the archive and recover with no target, as you would after losing a server:

```
LOG:  restored log file "000000010000000000000007" from archive
cp: cannot stat '/var/backups/shopnest/wal_gap/000000010000000000000008': No such file or directory
LOG:  redo done at 0/7FFF158 system usage: CPU: user: 0.16 s, system: 0.02 s, elapsed: 0.25 s
LOG:  last completed transaction was at log time 2026-12-17 16:54:32.324861+00
LOG:  selected new timeline ID: 2
LOG:  archive recovery complete
LOG:  database system is ready to accept connections
```

**No error.** "Recover to the end" means "until `restore_command` fails", and a missing file looks exactly like the end. The server opened, writable, with everything after segment 07 silently missing. The only clue is `last completed transaction was at …`, earlier than it should be. Always read that line, and check the newest rows after any restore (section 9.1 automates it).

Clean up the by-hand lab: `docker rm -f lab142m lab142r; docker volume rm lab142m_backups lab142r_data`.

---

## 6. pgBackRest

Sections 3–5 work, and they show every moving part. In production they leave too much to you:

| Need | `cp` + `pg_basebackup` | pgBackRest |
|---|---|---|
| WAL safely on disk before reporting success | No (`cp` doesn't `fsync`) | Yes |
| Checksums on every file, checked on restore | Manifest only, checked by hand | Yes, plus `verify` |
| Compression | gzip for base backups, none for WAL | `zst`/`lz4`/`gz`, WAL included |
| Encryption at rest | No | `aes-256-cbc` |
| Incremental backups | PG 17+ only (section 9.4) | Full / differential / incremental, block-level |
| Parallel backup and restore | No | `process-max` |
| Retention: delete old backups **and the WAL only they needed** | Write your own script | `repo1-retention-full` |
| Archive while the archive host is slow | Blocks the archiver | **Asynchronous** push, many files at a time |
| Object storage (S3, GCS, Azure) | No | Built in |
| Restore only what changed (`--delta`) | No | Yes |

Barman and WAL-G do much the same. pgBackRest is the most widely used, and its concepts carry over.

### 6.1 Words

- **Repository** (`repo1`): where backups and archived WAL live. Up to four, e.g. a local disk **and** S3.
- **Stanza**: one PostgreSQL cluster's configuration in the repository, here **`shopnest`**. It's the `--stanza=` on every command.
- **Backup types**: **full** (everything), **diff** (changes since the last full), **incr** (changes since the last backup of any type).

### 6.2 `ops/backup/pgbackrest.conf`

pgBackRest is installed on the database host (Debian/Ubuntu: `apt install pgbackrest` from the PGDG repository; Fedora/RHEL: `dnf install pgbackrest`), and runs as the OS user `postgres`. It connects over the local socket, so it doesn't need a password or Lesson 14.1's `shopnest_backup` role. Create `ops/backup/pgbackrest.conf`:

```ini
# ops/backup/pgbackrest.conf: ShopNest physical backups and WAL archive (Lesson 14.2)
# Install as /etc/pgbackrest/pgbackrest.conf on the database host (owner postgres, mode 0640).
# pgBackRest has no end-of-line comments: every comment goes on its own line.

[global]
# The repository: backups + archived WAL. In production, another machine or object storage (section 9.3).
repo1-path=/var/backups/shopnest/pgbackrest
# Keep the last 2 full backups, plus their diff/incr backups and the WAL needed to replay them.
repo1-retention-full=2
# Pack small files together, and store only the changed blocks of big files in incremental backups.
repo1-bundle=y
repo1-block=y
# Encrypt everything in the repository. The passphrase (repo1-cipher-pass) is NOT here:
# it lives in /etc/pgbackrest/conf.d/secret.conf, mode 0600, never in Git.
repo1-cipher-type=aes-256-cbc

compress-type=zst
# Parallel processes for compression and transfer.
process-max=2
# Force a checkpoint when a backup starts, instead of waiting for the next one.
start-fast=y

# Push and fetch WAL in the background, several files at a time.
archive-async=y
spool-path=/var/spool/pgbackrest

log-level-console=info
log-level-file=detail

[shopnest]
pg1-path=/var/lib/postgresql/18/docker
```

`pg1-path` is the data directory. On a regular Debian/Ubuntu install it's `/var/lib/postgresql/18/main`; ask the server with `SHOW data_directory;`.

The comment in the header is there for a reason. The first version of this file had comments at the end of lines, and pgBackRest read them as part of the value:

```
P00  ERROR: [032]: 'aes-256-cbc        # encrypt everything in the repo' is not allowed for 'repo1-cipher-type' option
            HINT: allowed values are 'none', 'aes-256-cbc'
```

The passphrase goes in a separate file that pgBackRest reads from its `conf.d` folder automatically. Generate it once, and **store a copy in your password manager**: without it, the encrypted backups can't be read by anyone, including you.

```bash
sudo install -d -o postgres -g postgres -m 0700 /etc/pgbackrest/conf.d
printf '[global]\nrepo1-cipher-pass=%s\n' "$(openssl rand -base64 33)" | sudo -u postgres tee /etc/pgbackrest/conf.d/secret.conf >/dev/null
sudo chmod 600 /etc/pgbackrest/conf.d/secret.conf
```

Add `secret.conf` to `.gitignore` next to Lesson 13.3's `secrets/`.

### 6.3 The incident lab

`lab142` uses the same image, with `etc/` (holding `pgbackrest.conf` and `conf.d/secret.conf`) mounted as `/etc/pgbackrest`:

```bash
mkdir -p etc/conf.d && cp ops/backup/pgbackrest.conf etc/
printf '[global]\nrepo1-cipher-pass=%s\n' "$(openssl rand -base64 33)" > etc/conf.d/secret.conf
chmod 644 etc/conf.d/secret.conf     # lab only: the container's postgres user isn't you. On a server: 0600, owner postgres
docker run -d --name lab142 --network lab142net -e POSTGRES_PASSWORD=postgres -e TZ=UTC \
       -v "$PWD/etc:/etc/pgbackrest:ro,Z" \
       -v lab142_data:/var/lib/postgresql -v lab142_backups:/var/backups/shopnest \
       shopnest-pg-backrest:18
```

(`,Z` relabels for SELinux on Fedora; drop it elsewhere.) Load the generated ShopNest copy (`shopnest_app` owns `shop.customers`, `shop.products`, `shop.orders` and `shop.order_items`, 40,000 orders) and create `dba_rahim` as in Lesson 13.1 (`GRANT shopnest_app TO dba_rahim WITH INHERIT FALSE, SET TRUE`).

Point the archiver at pgBackRest:

```sql
ALTER SYSTEM SET archive_mode = on;
ALTER SYSTEM SET archive_command = 'pgbackrest --stanza=shopnest archive-push %p';
ALTER SYSTEM SET archive_timeout = '60s';
```

Restart, then create the stanza and check the whole chain, server to repository:

```bash
docker restart lab142
docker exec -u postgres lab142 pgbackrest --stanza=shopnest stanza-create
docker exec -u postgres lab142 pgbackrest --stanza=shopnest check
```

```
INFO: stanza-create for stanza 'shopnest' on repo1
INFO: stanza-create command end: completed successfully (160ms)
INFO: check repo1 configuration (primary)
INFO: check repo1 archive for WAL (primary)
INFO: WAL segment 000000010000000000000003 successfully archived to '/var/backups/shopnest/pgbackrest/archive/shopnest/18-1/0000000100000000/000000010000000000000003-75b00f74fab419e2a7a8564ef0916e646a4115c0.zst' on repo1
INFO: check command end: completed successfully (344ms)
```

`check` forces a WAL switch and waits until that segment shows up in the repository. It's the test to run after any change to the config, the archive command, or the repository's storage. The file name carries a SHA-1 checksum, and `.zst` is the compression; the `18-1` folder is "PostgreSQL 18, database history id 1" (it becomes `-2` after a major-version upgrade, Lesson 15.4).

### 6.4 Backups

The 02:00 full backup. (In the lab it ran at 14:02 and stands in for the nightly one.)

```bash
docker exec -u postgres lab142 pgbackrest --stanza=shopnest --type=full backup
```

```
INFO: execute backup start: backup begins after the requested immediate checkpoint completes
INFO: backup start archive = 000000010000000000000004, lsn = 0/4000028
INFO: execute backup stop and wait for all WAL segments to archive
INFO: backup stop archive = 000000010000000000000005, lsn = 0/5000050
INFO: check archive for segment(s) 000000010000000000000004:000000010000000000000005
INFO: new backup label = 20261217-140214F
INFO: full backup size = 44.6MB, file total = 1290
INFO: backup command end: completed successfully (1560ms)
INFO: expire command begin …
```

Note `wait for all WAL segments to archive`: pgBackRest doesn't call a backup finished until the WAL it needs (section 4.1) is in the repository. Then it runs **`expire`** to apply the retention policy.

Then an incremental at 14:20, while the shop takes orders:

```bash
docker exec -u postgres lab142 pgbackrest --stanza=shopnest --type=incr backup
```

```
INFO: last backup label = 20261217-140214F, version = 2.60.1
INFO: backup start archive = 000000010000000000000018, lsn = 0/18000028
INFO: new backup label = 20261217-140214F_20261217-142000I
INFO: incr backup size = 17.4MB, file total = 1293
INFO: backup command end: completed successfully (1426ms)
```

The label says what it depends on: `20261217-140214F_20261217-142000I` is an **I**ncremental on top of the **F**ull `20261217-140214F`.

```bash
docker exec -u postgres lab142 pgbackrest --stanza=shopnest info
```

```
stanza: shopnest
    status: ok
    cipher: aes-256-cbc

    db (current)
        wal archive min/max (18): 000000010000000000000003/000000010000000000000024

        full backup: 20261217-140214F
            timestamp start/stop: 2026-12-17 14:02:14-03 / 2026-12-17 14:02:15-03
            wal start/stop: 000000010000000000000004 / 000000010000000000000005
            database size: 44.6MB, database backup size: 44.6MB
            repo1: backup size: 5.7MB

        incr backup: 20261217-140214F_20261217-142000I
            timestamp start/stop: 2026-12-17 14:20:00-03 / 2026-12-17 14:20:01-03
            wal start/stop: 000000010000000000000018 / 000000010000000000000018
            database size: 44.8MB, database backup size: 17.4MB
            repo1: backup size: 1.7MB
            backup reference total: 1 full
```

This is the whole recovery window at a glance: **any moment from 14:02:15** (the end of the oldest backup) **to the newest archived WAL** (`…24`) can be restored. The sizes:

- **database size**: the data directory (44.6 MB).
- **database backup size**: what this backup had to copy. All of it for the full; for the incr, the files that changed (17.4 MB).
- **repo1: backup size**: what's actually stored, compressed, and for the incr only the changed **blocks** (`repo1-block`): 5.7 MB and 1.7 MB.

The repository is encrypted. Look at the start of an archived WAL file:

```bash
docker exec -u postgres lab142 sh -c 'head -c 32 /var/backups/shopnest/pgbackrest/archive/shopnest/18-1/0000000100000000/000000010000000000000003-*.zst | od -c | head -2'
```

```
0000000   S   a   l   t   e   d   _   _ 223 373   $   " 221 035   e 311
0000020 236 332 313 301 326 020 222 244 334   6 247 003   h 002   <   P
```

`Salted__` and then noise: OpenSSL encryption. A stolen copy of the repository (a leaked S3 bucket, a lost disk) is useless without the passphrase.

### 6.5 Schedule and retention

A common schedule, in the `postgres` user's crontab on the database host (`sudo crontab -u postgres -e`):

```cron
# m  h  dom mon dow  command
30 1   *   *   0    pgbackrest --stanza=shopnest --type=full backup
30 1   *   *  1-6   pgbackrest --stanza=shopnest --type=diff backup
0  *   *   *   *    pgbackrest --stanza=shopnest --type=incr backup
```

| Backup | When | Contains |
|---|---|---|
| full | Sunday 01:30 | Everything |
| diff | Monday–Saturday 01:30 | Changes since Sunday's full |
| incr | Every hour | Changes since the previous backup |

Why so many backups, if WAL can replay anything? **RTO.** Restoring to 14:31 Saturday from only Sunday's full means replaying six days of WAL, which can take hours. With an hourly incr, the restore starts from 14:00 and replays half an hour. Backups bound the replay time; WAL fills the gaps between them.

`repo1-retention-full=2` keeps the two newest fulls. When the third finishes, `expire` deletes the oldest full, its diffs and incrs, **and the archived WAL that only those backups needed**. With weekly fulls, that's a **recovery window of 1–2 weeks**: any moment since the older full. Choose it from the question "how long until someone notices a mistake?" A bad data fix found three weeks later needs three weeks of window (or Lesson 14.1's dumps, kept longer).

Overlapping runs are safe: pgBackRest takes a lock, and a second `backup` for the same stanza exits with an error instead of running twice (compare Lesson 11.5).

---

## 7. The 14:31 incident

### 7.1 What happened

The same mistake as in Lesson 14.1, on the busier lab copy. At 14:31:20, with the shop taking an order every couple of seconds:

```sql
-- as dba_rahim
SET ROLE shopnest_app;
SELECT count(*) FROM shop.orders WHERE status = 'pending';
DELETE FROM shop.orders WHERE status = 'pending';
```

```
 count
-------
   769

DELETE 769
```

769 orders that customers had just placed, and `ON DELETE CASCADE` took their items. Ten seconds later, new orders are still arriving:

```sql
SELECT count(*) AS orders_after_delete, min(placed_at), max(placed_at)
FROM   shop.orders WHERE placed_at > '2026-12-17 14:31:20.67-03';
```

```
 orders_after_delete |              min              |              max
---------------------+-------------------------------+-------------------------------
                   6 | 2026-12-17 14:31:21.007947-03 | 2026-12-17 14:31:31.057212-03
```

Those six orders exist **only** in production. Whatever you do next must not lose them.

### 7.2 First, don't make it worse

- **Don't stop or restore over production.** The shop is still taking orders, and the damaged server holds the only copy of everything since the `DELETE`.
- **Make sure the `DELETE` reaches the archive.** You'll recover up to just before it, so the WAL containing it (and everything before it) must be in the repository. In the lab, at 14:31:45, `pg_stat_archiver.last_archived_wal` was still `…23`, and the `DELETE` was in `…24`. `archive_timeout` shipped it at 14:32:01. If you're in a hurry, `SELECT pg_switch_wal();` sends it now.
- **Write down the time** you noticed and what you know, in the incident channel. You're about to need it.

### 7.3 Find the exact transaction: `ops/backup/pitr_find_target.sql`

Lesson 14.1 found the moment from the audit log. Not every table is audited, and not every mistake is a `DELETE`. The WAL always knows: every row change carries its **transaction id** (xid), and every commit record carries its **time** (section 5.3). `pg_walinspect` (Lesson 11.7) can read the WAL that's still in `pg_wal` on the damaged server. Create `ops/backup/pitr_find_target.sql`:

```sql
-- ops/backup/pitr_find_target.sql: find the transaction to stop before (Lesson 14.2).
-- Reads the WAL still in pg_wal on the server where the mistake happened, with pg_walinspect.
-- Run as a superuser (or a member of pg_read_server_files), in the damaged database:
--   psql -U postgres -d shopnest_dev -v since='2026-12-17 14:25-03' -f ops/backup/pitr_find_target.sql
--   psql … -v since='…' -v xid=1234 -f ops/backup/pitr_find_target.sql      (+ which tables it changed)
\set ON_ERROR_STOP on
CREATE EXTENSION IF NOT EXISTS pg_walinspect;

-- Start at the oldest WAL segment still in pg_wal. Its file name is timeline(8) + log(8) + segment(8), in hex.
SELECT '0/0'::pg_lsn
       + (('x' || substr(name, 9, 8))::bit(32)::bigint * 4294967296
          + ('x' || substr(name, 17, 8))::bit(32)::bigint * pg_size_bytes(current_setting('wal_segment_size')))::numeric
       AS from_lsn
FROM   pg_ls_waldir()
WHERE  name ~ '^[0-9A-F]{24}$'
ORDER  BY substr(name, 9)
LIMIT  1 \gset

-- 1. The transactions that changed the most rows since :since, with their commit time, xid and commit LSN.
WITH rec AS (
  SELECT * FROM pg_get_wal_records_info(:'from_lsn', pg_current_wal_lsn())
), commits AS (
  SELECT xid, start_lsn AS commit_lsn,
         substring(description FROM '^[^;]+')::timestamptz AS committed_at   -- "2026-12-17 14:31:20.1-03; …"
  FROM   rec
  WHERE  resource_manager = 'Transaction' AND record_type = 'COMMIT'
), changes AS (
  SELECT xid,
         count(*) FILTER (WHERE record_type LIKE 'DELETE%')  AS deletes,
         count(*) FILTER (WHERE record_type LIKE '%UPDATE%') AS updates,
         count(*) FILTER (WHERE record_type LIKE '%INSERT%') AS inserts
  FROM   rec
  WHERE  resource_manager IN ('Heap', 'Heap2')
  GROUP  BY xid
)
SELECT c.committed_at, c.xid, c.commit_lsn, ch.deletes, ch.updates, ch.inserts
FROM   commits c JOIN changes ch USING (xid)
WHERE  c.committed_at >= :'since'
ORDER  BY ch.deletes + ch.updates DESC, c.committed_at
LIMIT  5;

-- 2. With -v xid=…: which tables that transaction changed, and how.
\if :{?xid}
SELECT pg_filenode_relation(CASE WHEN b.reltablespace = d.dattablespace THEN 0 ELSE b.reltablespace END,
                            b.relfilenode) AS relation,
       b.record_type, count(*) AS records
FROM   pg_get_wal_block_info(:'from_lsn', pg_current_wal_lsn(), false) b
JOIN   pg_database d ON d.oid = b.reldatabase
WHERE  b.xid = :xid AND b.resource_manager IN ('Heap', 'Heap2')
GROUP  BY 1, 2
ORDER  BY 1, 2;
\endif
```

```bash
docker exec -i -u postgres lab142 psql -d shopnest_dev -v since='2026-12-17 14:25-03' < ops/backup/pitr_find_target.sql
```

```
         committed_at          | xid  | commit_lsn | deletes | updates | inserts
-------------------------------+------+------------+---------+---------+---------
 2026-12-17 14:31:20.670653-03 | 1638 | 0/24049FD8 |    2306 |       0 |       0
 2026-12-17 14:29:01.959685-03 | 1569 | 0/22000428 |       0 |       2 |       3
 2026-12-17 14:29:07.992334-03 | 1572 | 0/22000ED8 |       0 |       2 |       3
 2026-12-17 14:29:14.023905-03 | 1575 | 0/22003930 |       0 |       2 |       3
 2026-12-17 14:29:20.054696-03 | 1578 | 0/22006398 |       0 |       2 |       3
```

One transaction stands out: **xid 1638**, 2,306 deleted rows, committed at 14:31:20.670653. Everything else is the normal pattern of the shop (one order, its items, a payment). Confirm what it touched with `-v xid=1638`:

```
     relation     | record_type | records
------------------+-------------+---------
 shop.orders      | DELETE      |     769
 shop.order_items | DELETE      |    1537
```

769 orders and the 1,537 items that cascaded with them, in one transaction. That's Rahim's statement.

Two limits of the script: it reads only what's still in `pg_wal` (roughly the last `max_wal_size` of WAL; for older mistakes, fetch segments with `pgbackrest archive-get` and read them with `pg_waldump`), and table names resolve only in the database you run it in.

### 7.4 Choose the target

| Target | Stops | In this incident |
|---|---|---|
| `--type=time --target='2026-12-17 14:30:59-03'` | After the last commit at or before 14:30:59 | Loses **10 transactions** that committed between 14:31:00.9 and 14:31:19.0: orders customers placed in those 20 seconds |
| `--type=time --target='2026-12-17 14:31:20.670652-03'` (one µs before the commit) | Just before xid 1638's commit | Exact here, but only because you read the commit time from the WAL. Lesson 14.1's `changed_at` is the transaction's **start** time, not its commit time (exercise Q4) |
| **`--type=xid --target=1638 --target-exclusive`** | Just before xid 1638 commits | **Exact**: every other transaction that committed before it is kept |

The "lost" column comes from the same WAL:

```sql
SELECT count(*) AS commits_between, min(ts), max(ts)
FROM  (SELECT substring(description FROM '^[^;]+')::timestamptz AS ts
       FROM   pg_get_wal_records_info('0/22000000', '0/24049FD8')
       WHERE  resource_manager = 'Transaction' AND record_type = 'COMMIT') c
WHERE  ts > '2026-12-17 14:30:59-03';
```

```
 commits_between |              min              |              max
-----------------+-------------------------------+-------------------------------
              10 | 2026-12-17 14:31:00.903102-03 | 2026-12-17 14:31:18.999504-03
```

In Lesson 14.1's quiet shop, nothing happened in the second before the `DELETE`, so 14:30:59 was fine. In a busy one, a round-number time target throws away real orders. Use the xid.

---

## 8. Restore to the side, copy back

Lesson 14.1's rule holds here too: **don't rewind production to undo one statement.** A restore over production would bring back the 769 orders and throw away the six (and counting) placed since. Restore a **copy** as of just before xid 1638, then copy back exactly what was deleted.

### 8.1 Restore the copy

A new, empty volume, and `pgbackrest restore` into it. On a real system this is a spare server, or a different `--pg1-path` on the same host if there's disk space:

```bash
docker volume create lab142_pitr
docker run --rm -u root -v lab142_pitr:/var/lib/postgresql --entrypoint sh shopnest-pg-backrest:18 -c \
  'mkdir -p /var/lib/postgresql/18/docker && chown -R postgres:postgres /var/lib/postgresql && chmod 700 /var/lib/postgresql/18/docker'

docker run --rm -u postgres --network lab142net -v "$PWD/etc:/etc/pgbackrest:ro,Z" \
  -v lab142_pitr:/var/lib/postgresql -v lab142_backups:/var/backups/shopnest:ro \
  --tmpfs /var/spool/pgbackrest:uid=999,gid=999 --entrypoint pgbackrest shopnest-pg-backrest:18 \
  --stanza=shopnest --type=xid --target=1638 --target-exclusive --target-action=pause --archive-mode=off restore
```

```
INFO: restore command begin 2.60.1: --archive-mode=off … --target=1638 --target-action=pause --target-exclusive --type=xid
INFO: repo1: restore backup set 20261217-140214F_20261217-142000I, recovery will start at 2026-12-17 14:20:00
INFO: write updated /var/lib/postgresql/18/docker/postgresql.auto.conf
INFO: restore global/pg_control (performed last to ensure aborted restores cannot be started)
INFO: restore size = 44.8MB, file total = 1293
INFO: restore command end: completed successfully (14638ms)
```

| Option | Why |
|---|---|
| `--type=xid --target=1638 --target-exclusive` | Stop just **before** Rahim's transaction commits |
| `--target-action=pause` | Open read-only at the target so you can check it (pgBackRest's default, written out for clarity) |
| `--archive-mode=off` | This copy must never push WAL into production's repository (section 5.1) |
| (no `--set`) | pgBackRest picked the newest backup, the 14:20 **incr**, so only 11 minutes of WAL need replaying. For a `time` target it picks the newest backup **before** the target by itself; for `xid`/`lsn` targets older than the newest backup, name one with `--set=<label>` |

On a server with several big databases, `--db-include=shopnest_dev` restores only that one (the others become empty placeholders), which is much faster.

`restore` wrote everything section 5 did by hand:

```bash
docker run --rm -u postgres -v lab142_pitr:/var/lib/postgresql --entrypoint sh shopnest-pg-backrest:18 \
       -c 'cd /var/lib/postgresql/18/docker; tail -5 postgresql.auto.conf; ls recovery.signal backup_label'
```

```
# Recovery settings generated by pgBackRest restore on 2026-12-17 14:32:01
archive_mode = 'off'
restore_command = 'pgbackrest --stanza=shopnest archive-get %f "%p"'
recovery_target_xid = '1638'
recovery_target_inclusive = 'false'
backup_label
recovery.signal
```

### 8.2 Start it and check

```bash
docker run -d --name lab142pitr --network lab142net -e POSTGRES_PASSWORD=postgres -e TZ=UTC \
       -v "$PWD/etc:/etc/pgbackrest:ro,Z" -v lab142_pitr:/var/lib/postgresql \
       -v lab142_backups:/var/backups/shopnest:ro shopnest-pg-backrest:18
docker logs lab142pitr 2>&1 | grep -E "starting|consistent|stopping|pausing"
```

```
LOG:  starting backup recovery with redo LSN 0/18000028, checkpoint LSN 0/18000080, on timeline ID 1
LOG:  starting point-in-time recovery to XID 1638
LOG:  consistent recovery state reached at 0/18007CF0
LOG:  recovery stopping before commit of transaction 1638, time 2026-12-17 14:31:20.670653-03
LOG:  pausing at the end of recovery
```

Ten seconds from `docker run` to paused at the target. Look:

```sql
SELECT pg_is_in_recovery(), pg_get_wal_replay_pause_state();
SELECT status, count(*), max(placed_at) FROM shop.orders GROUP BY 1 ORDER BY 1;
SELECT count(*) AS pending_items FROM shop.order_items
WHERE  order_id IN (SELECT id FROM shop.orders WHERE status = 'pending');
```

```
 pg_is_in_recovery | pg_get_wal_replay_pause_state
-------------------+-------------------------------
 t                 | paused

  status   | count |              max
-----------+-------+-------------------------------
 cancelled |  1990 | 2026-12-17 06:49:00-03
 delivered | 35150 | 2026-12-13 01:58:50.4-03
 paid      |  2943 | 2026-12-17 14:05:27.459706-03
 pending   |   769 | 2026-12-17 14:31:18.999195-03

 pending_items
---------------
          1537
```

All 769 pending orders and their 1,537 items, exactly the numbers the WAL showed for xid 1638. The newest order is from 14:31:18.999, the last one placed before the `DELETE`.

**Don't promote it.** A paused copy is read-only, and reading is all you need. It never starts a new timeline and never writes anything, and if you got the target wrong, you can stop it and restore again.

### 8.3 Copy back, with `postgres_fdw`

Lesson 14.1 moved rows with `COPY` files. Between two live servers, a **foreign data wrapper** is simpler: production reads the copy's tables as if they were local. On production, as a superuser:

```sql
CREATE EXTENSION IF NOT EXISTS postgres_fdw;
CREATE SERVER pitr_copy FOREIGN DATA WRAPPER postgres_fdw
       OPTIONS (host 'lab142pitr', dbname 'shopnest_dev');
CREATE USER MAPPING FOR postgres SERVER pitr_copy OPTIONS (user 'shopnest_app', password 'app_pw');
CREATE SCHEMA recovery;
IMPORT FOREIGN SCHEMA shop LIMIT TO (orders, order_items) FROM SERVER pitr_copy INTO recovery;
```

The copy has production's roles and production's `pg_hba.conf`, because it **is** production as of 14:31:20. With Lesson 13.3's locked-down file, add a line on the copy for the production host, and reload it.

Which rows to put back? The copy is the moment just before xid 1638, and xid 1638 deleted **every** pending order. So the lost rows are exactly the copy's pending orders that production no longer has:

```sql
SELECT count(*) AS deleted_orders, min(id), max(id), sum(total)
FROM   recovery.orders o
WHERE  o.status = 'pending' AND NOT EXISTS (SELECT 1 FROM shop.orders p WHERE p.id = o.id);
```

```
 deleted_orders |  min  |  max  |    sum
----------------+-------+-------+-----------
            769 | 40085 | 40853 | 322431.00
```

769: matches the WAL. Put them back in one transaction:

```sql
BEGIN;
CREATE TEMP TABLE lost ON COMMIT DROP AS
SELECT o.id FROM recovery.orders o
WHERE  o.status = 'pending' AND NOT EXISTS (SELECT 1 FROM shop.orders p WHERE p.id = o.id);

INSERT INTO shop.orders (id, customer_id, status, total, placed_at) OVERRIDING SYSTEM VALUE
SELECT id, customer_id, status, total, placed_at FROM recovery.orders WHERE id IN (SELECT id FROM lost);

INSERT INTO shop.order_items (order_id, product_id, qty, unit_price)
SELECT order_id, product_id, qty, unit_price FROM recovery.order_items WHERE order_id IN (SELECT id FROM lost);
COMMIT;
```

```
SELECT 769
INSERT 0 769
INSERT 0 1537
COMMIT
```

```sql
SELECT count(*) AS orders_now, count(*) FILTER (WHERE status = 'pending') AS pending, max(placed_at) AS newest
FROM   shop.orders;
```

```
 orders_now | pending |            newest
------------+---------+-------------------------------
      40894 |     797 | 2026-12-17 14:32:43.477221-03
```

Every deleted order is back, with its original id (`OVERRIDING SYSTEM VALUE`, as in 14.1), and every order placed since the `DELETE` is still there. **Nothing was lost.** Compare Lesson 14.1, where every order placed after 02:00 was gone for good.

Then send the repair to the archive **now**, rather than within `archive_timeout`:

```sql
SELECT pg_switch_wal();
```

Exercise Q6 shows why: in the lab, the primary was killed 12 seconds after this `COMMIT`, before the next automatic switch. The restore of the dead server came back **without** the 769 orders: they'd been repaired, but only on a disk that no longer existed.

Clean up:

```sql
DROP SCHEMA recovery CASCADE;
DROP SERVER pitr_copy CASCADE;           -- also drops the user mapping and its stored password
```

```bash
docker rm -f lab142pitr && docker volume rm lab142_pitr
```

### 8.4 When you do rewind everything

Restoring over production is right when **everything after the target is bad**, not one statement: ransomware encrypted or wiped data, a botched migration touched every table and the app is down anyway, or the server itself is lost (Q6). Then stop PostgreSQL and restore in place:

```bash
sudo systemctl stop postgresql
sudo -u postgres pgbackrest --stanza=shopnest --delta --type=time \
     --target='2026-12-17 14:31:00-03' --target-action=promote restore
sudo systemctl start postgresql
```

`--delta` compares the files already in the data directory with the backup (by checksum) and copies only what differs, which is much faster than restoring a big database from scratch. Archiving stays **on** (the default `--archive-mode=preserve`): this server is production again, now on a new timeline, and its WAL belongs in the repository. Take a new full backup soon after.

---

## 9. Making it production-ready

### 9.1 `ops/backup/verify_pitr.sh`

Lesson 14.1's rule applies here too: a backup you haven't restored is a hope. This script restores the repository to a point in time into a **scratch** directory on a **separate** machine, starts it on a spare port with no network and **no archiving**, checks it, and deletes it. Create `ops/backup/verify_pitr.sh`:

```bash
#!/usr/bin/env bash
# ops/backup/verify_pitr.sh: prove that the pgBackRest repo can really restore ShopNest (Lesson 14.2).
# Restores the stanza to a point in time into a scratch directory, starts it on a spare port,
# runs sanity checks, and deletes it. Exit code 0 = restore works. Run it weekly, as the OS user postgres,
# on a machine with the same PostgreSQL major version, pgBackRest and access to the repo (not the primary!).
#
# Usage: verify_pitr.sh [target-time]       default: 10 minutes ago
set -euo pipefail

STANZA=shopnest
TARGET=${1:-$(date '+%Y-%m-%d %H:%M:%S%z' -d '-10 min')}
PORT=5499
DIR=$(mktemp -d /tmp/verify_pitr.XXXXXX)
PG_BIN=${PG_BIN:-/usr/lib/postgresql/18/bin}
cleanup() { "$PG_BIN/pg_ctl" -D "$DIR" -m immediate stop >/dev/null 2>&1 || true; rm -rf "$DIR"; }
trap cleanup EXIT

echo "== restore $STANZA to $TARGET"
start=$(date +%s)
pgbackrest --stanza=$STANZA --pg1-path="$DIR" --type=time --target="$TARGET" \
           --target-action=promote --archive-mode=off --log-level-console=warn restore

# Never let a test copy archive into the real repo, or listen on the real port.
"$PG_BIN/pg_ctl" -D "$DIR" -w -t 600 -l "$DIR/restore.log" \
     -o "-p $PORT -c listen_addresses='' -c unix_socket_directories=/tmp -c archive_mode=off" start >/dev/null

# Recovery runs before the server accepts writes; wait for promotion.
for _ in $(seq 600); do
  [ "$(psql -h /tmp -p $PORT -d postgres -Atc 'SELECT pg_is_in_recovery()')" = f ] && break; sleep 1
done
echo "== restored and promoted in $(( $(date +%s) - start ))s"

Q="psql -h /tmp -p $PORT -d shopnest_dev -v ON_ERROR_STOP=1 -X"
$Q -c "SELECT count(*) AS orders, max(placed_at) AS newest_order,
              '$TARGET'::timestamptz - max(placed_at) AS gap_to_target FROM shop.orders"
grep -E "recovery stopping|last completed transaction" "$DIR/restore.log" || true

# If the newest order is much older than the target, WAL was missing and recovery stopped early (section 5.5).
recent=$($Q -Atc "SELECT max(placed_at) > '$TARGET'::timestamptz - interval '15 minutes' FROM shop.orders")
if [ "$recent" != t ]; then echo "== FAIL: the restore stopped early"; exit 1; fi
echo "== OK"
```

The details that matter:

- **`--archive-mode=off`, and `archive_mode=off` again on start.** A test restore that archives into the production repository would mix a second history into it.
- **No TCP listener, a socket in `/tmp`, a spare port.** Nothing can connect to the copy by mistake, and it can't clash with a real server.
- **The "recent enough" check.** Section 5.5 showed that a gap in the archive gives a server that opens without error. If the newest order is much older than the target, the script fails.
- **`trap cleanup EXIT`.** The copy is stopped and deleted even when a check fails.

Run it weekly, from a restore-test host (or container) that has the same PostgreSQL major version, pgBackRest, the config and read access to the repository. In the lab:

```bash
docker run --rm -u postgres --network lab142net -e TZ=America/Sao_Paulo \
  -v "$PWD/etc:/etc/pgbackrest:ro,Z" -v "$PWD/ops:/ops:ro,Z" -v lab142_backups:/var/backups/shopnest \
  --tmpfs /var/spool/pgbackrest:uid=999,gid=999 --entrypoint bash shopnest-pg-backrest:18 \
  /ops/backup/verify_pitr.sh "2026-12-17 14:05:00-03"
```

```
== restore shopnest to 2026-12-17 14:05:00-03
== restored and promoted in 10s
 orders |         newest_order          |  gap_to_target
--------+-------------------------------+-----------------
  40069 | 2026-12-17 14:04:58.465216-03 | 00:00:01.534784
(1 row)

2026-12-17 14:05:17.700 -03 [21] LOG:  recovery stopping before commit of transaction 852, time 2026-12-17 14:05:00.477708-03
2026-12-17 14:05:17.700 -03 [21] LOG:  last completed transaction was at log time 2026-12-17 14:04:58.465518-03
== OK
```

Three numbers worth tracking over time: **"restored and promoted in"** is your real RTO for this database size; **`gap_to_target`** is your real RPO (it should stay under `archive_timeout`); and the exit code tells you the restore works at all. Send them to your monitoring (Lesson 15.3) and alert when the script fails **or doesn't run**.

### 9.2 Monitoring

Four checks, each one a way PITR silently stops working:

```sql
-- 1. Is WAL being archived? Alert if failed_count went up since the last check, or if the last
--    success is older than a few minutes (archive_timeout is 60s). An idle server writes no WAL
--    and archives nothing, so for that rule, check pg_stat_archiver together with check 4.
SELECT now() - last_archived_time AS since_last_archive,
       failed_count, last_failed_wal, last_failed_time
FROM   pg_stat_archiver;

-- 2. How many segments are waiting? Should be 0–2.
SELECT count(*) AS waiting_segments FROM pg_ls_archive_statusdir() WHERE name LIKE '%.ready';
```

```bash
# 3. How old is the newest backup? Alert if older than ~1.5× the schedule.
pgbackrest --stanza=shopnest info --output=json | jq '.[0].backup[-1] | {label, type, stop: (.timestamp.stop | todate)}'

# 4. Does the whole chain still work? (Run daily; exits non-zero on failure.)
pgbackrest --stanza=shopnest check
```

With `archive-async=y`, pgBackRest also has a safety valve for the "archive broke and `pg_wal` fills the disk" problem from section 3.3: **`archive-push-queue-max`** (for example `archive-push-queue-max=20GiB`). Past that much un-archived WAL, it **drops** WAL and reports success, so the primary keeps running. Your PITR chain now has a gap (the log says so, and `check` fails), and you need a new full backup to start a new chain. That's a choice: a broken backup chain or a stopped shop. Most teams choose the gap, with loud alerts.

### 9.3 Off-site: a second repository

A repository on the database host's own disk dies with the host. pgBackRest writes to up to four repositories; add an S3 (or S3-compatible) one:

```ini
[global]
# … repo1 as before …
repo2-type=s3
repo2-s3-bucket=shopnest-pg-backups
repo2-s3-region=eu-central-1
repo2-s3-endpoint=s3.eu-central-1.amazonaws.com
repo2-path=/shopnest
repo2-retention-full=4
repo2-cipher-type=aes-256-cbc
# repo2-s3-key / repo2-s3-key-secret (or repo2-s3-key-type=auto for an IAM role) and
# repo2-cipher-pass go in conf.d/secret.conf, like repo1's passphrase.
```

`archive-push` sends each WAL segment to **both** repositories. Backups go to one repository per run (`--repo=2`), so schedule both. Give the bucket **object lock** (write-once) or at least versioning, and give the database host credentials that can **write but not delete**: ransomware on the database host shouldn't be able to wipe the backups too. `expire` then runs from a separate, trusted host.

### 9.4 Built in since PostgreSQL 17: incremental `pg_basebackup`

PostgreSQL 17 added incremental base backups without any extra tool:

```sql
ALTER SYSTEM SET summarize_wal = on;      -- keeps per-block change summaries in pg_wal/summaries
SELECT pg_reload_conf();
```

```bash
pg_basebackup -D /backups/full  -Fp --checkpoint=fast                  # a full backup, plain format
pg_basebackup -D /backups/incr1 -Fp --incremental=/backups/full/backup_manifest
pg_combinebackup /backups/full /backups/incr1 -o /restore/data          # rebuild a full data directory
```

`pg_combinebackup` works on plain-format backups (or tar backups you've extracted first). It's a good fit for small setups that want no extra software. You still need the WAL archive for PITR, and you write retention, encryption and checks yourself. pgBackRest remains the more complete tool.

### 9.5 Clean up the lab

```bash
docker rm -f lab142 lab142m lab142r lab142pitr lab142new 2>/dev/null
docker volume rm lab142_data lab142_backups lab142m_backups lab142r_data lab142_pitr lab142_new 2>/dev/null
docker network rm lab142net
rm -rf etc/conf.d        # the lab's encryption passphrase
```

---

## 10. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| `archive_command` that exits 0 without storing the file (`… \|\| true`, "temporarily" `exit 0`, a `cp` with no `fsync`) | PostgreSQL recycles WAL that was never archived. A gap you find only during a restore | Exit 0 only when the file is durably stored; use pgBackRest |
| No alert on `pg_stat_archiver` | The archive broke weeks ago; RPO is "weeks"; then `pg_wal` fills the disk and the primary stops | Alert on time since `last_archived_time` and on `failed_count` going up |
| `archive_timeout = 0` on a quiet server | The last hour of changes exists only on the primary's disk | `archive_timeout = '60s'` |
| Two clusters archiving into the same path or stanza | `stanza-create` / `check` errors, or overwritten WAL with `cp` | One stanza per cluster; never overwrite in `archive_command` |
| A base backup without the WAL from its start to its end | The backup never becomes consistent | `pg_basebackup -X stream` (the default) or pgBackRest, which waits for that WAL |
| Recovering into the damaged data directory | No way back if the target was wrong; the evidence is gone | Always restore into a new directory or a new server |
| `recovery_target_time` without a time zone | Off by your UTC offset: hours of data missing, or `recovery ended before configured recovery target was reached` | Always write the offset: `'2026-12-17 14:30:59-03'` |
| Recovering "to the end" over an archive with a gap | No error. The server opens, with everything after the gap missing | Read `last completed transaction was at`; check the newest rows; `pgbackrest verify` |
| A time target when you can find the transaction | Loses every transaction that committed between your target and the bad one | `--type=xid --target-exclusive` (section 7.4) |
| A restored copy with archiving on | A second server writes WAL into production's repository | `--archive-mode=off` on every restore that isn't replacing production |
| Rewinding production to undo one statement | Every good change since the target is lost too | Restore to the side, copy back the exact rows (section 8) |
| Inline comments in `pgbackrest.conf` | `'aes-256-cbc   # …' is not allowed` | Comments on their own lines |
| Losing `repo1-cipher-pass` | Every encrypted backup is unreadable | Keep it in your password manager / secret store, not only on the database host |
| The only repository on the database host | The disk dies, and the backups with it | A second repository off the host (section 9.3) |
| A retention window shorter than "time to notice" | The mistake is found after the backups that predate it expired | Size `repo1-retention-full` to how late mistakes are found; keep 14.1's dumps longer |
| Never restoring | You find out the backups don't work during the incident | `verify_pitr.sh` weekly, and alert when it fails or doesn't run |

---

## 11. Exercises

**Q1.** Next week's migration rewrites every row of `shop.order_items`. Write the two commands that make "undo the migration" a one-liner: one before the migration, and the pgBackRest restore you'd run if it goes wrong (into a new data directory, pausing so you can check).

**Q2.** Before this lesson's changes, ShopNest had `archive_mode = on` but `archive_timeout = 0`. On a quiet night, the last segment was archived at 02:10, and the primary's disk died at 03:40. What was lost? With `archive_timeout = '60s'`? What would bring it close to zero?

**Q3.** Monday 09:00, an alert: `pg_stat_archiver.last_archived_time` is 3 hours old, `failed_count` keeps rising, and `pg_wal` is 40 GB. List what you do, in order. Which "quick fix" must you **never** do?

**Q4.** Lesson 14.1 said ShopNest could restore to "16:58:31.196 minus one microsecond", the `changed_at` of Rahim's `DELETE` in the audit log. Is a time target at "`changed_at` minus 1 µs" exactly the same as `--type=xid --target-exclusive`? When does the difference matter?

**Q5.** "We have a streaming replica (Lesson 14.3). That's our backup, so we can skip pgBackRest." Give three reasons why not.

**Q6.** The disk under `lab142` dies. Restore the **latest** state of the server into a new volume `lab142_new` and start it. Which pgBackRest options do you use, and how much data can be lost? How do you check what you got?

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** Before the migration, on the primary:

```sql
SELECT pg_create_restore_point('before_migration_024');
```

If it goes wrong, restore a copy to that point (into a new directory, as in section 8):

```bash
sudo -u postgres pgbackrest --stanza=shopnest --pg1-path=/var/lib/postgresql/18/restore \
     --type=name --target=before_migration_024 --target-action=pause --archive-mode=off restore
```

The log should say `recovery stopping at restore point "before_migration_024"`. Two details: PostgreSQL doesn't check that restore point names are unique (if two have the same name, recovery stops at the first), so put something unique in the name; and you still need a backup taken **before** the restore point, which the nightly schedule gives you. If the migration broke everything, this is a case for section 8.4 (rewind production) instead of copying rows back.

**A2.** Everything after 02:10. The segment being written at 03:40 was never full, so it was never archived, and it was on the dead disk: **1.5 hours** of orders. With `archive_timeout = '60s'`, a partly-filled segment is archived at least every minute, so the loss is **at most about a minute** (Q6 measured 54 seconds). To get close to **zero**, the WAL has to leave the server as it's written: a **synchronous** standby (Lesson 14.3), or `pg_receivewal` streaming to the backup host and listed in `synchronous_standby_names`. Either one makes commits wait for the other machine.

**A3.**

1. Find the reason: the PostgreSQL log (`archive command failed …`) and `/var/log/pgbackrest/shopnest-archive-push-async.log`. The usual causes are a full repository disk, expired S3 credentials, wrong permissions after someone changed something, and network problems.
2. `sudo -u postgres pgbackrest --stanza=shopnest check` to reproduce it on demand.
3. Fix the cause. If `pg_wal` is about to fill **its** disk, add space to that volume first: it buys time without losing anything.
4. Watch `pg_stat_archiver` catch up (`last_archived_wal` moving, the `.ready` count falling), and `pg_wal` shrink over the next checkpoints.
5. Run `check` again. If WAL was ever dropped (`archive-push-queue-max`) or skipped, take a **new full backup**: the old chain has a gap.

**Never** delete files from `pg_wal` by hand, and never "unblock" it with `archive_command = '/bin/true'`. Deleting from `pg_wal` can corrupt the **primary itself** (it may still need those files for crash recovery), and `/bin/true` throws WAL away while reporting success: a silent gap in every recovery after that point. If you must choose between a gap and a full disk, choose the gap knowingly, then take a full backup right away.

**A4.** Not quite. `changed_at` is `now()`, the **start** time of Rahim's transaction. Time targets compare **commit** times. "Start − 1 µs" stops before every transaction that committed after his transaction **began**, including other customers' orders that committed while his `DELETE` was still running. In Lesson 14.1's quiet shop, nothing committed in that window, so both targets give the same result. It matters on a busy server, and with long transactions: a 10-minute migration, or a `BEGIN` someone left open over lunch, would lose 10 minutes or an hour of other people's work. `--type=xid --target-exclusive` stops exactly before **that transaction's** commit and keeps everything else that committed earlier.

**A5.**

1. **Mistakes replicate.** Rahim's `DELETE` reached the replica within milliseconds. A replica has the same data as the primary *now*. PITR goes back in time; a replica can't.
2. **Same failure domain.** A compromised account, ransomware, or a `DROP DATABASE` hits both. A replica in the same data center also shares fire, flood and power.
3. **No history or retention.** "The bad data fix from last Tuesday" or "the table as it was a week ago" isn't on the replica. Backups keep a window of 1–2 weeks (and 14.1's dumps longer).

Replicas reduce **RTO** (a standby takes over in seconds, Lesson 14.5). Backups and WAL protect the **past**. You need both.

**A6.** Restore the newest backup and replay **all** archived WAL: no `--type`, which means recover to the end of the archive and promote. Keep the default `--archive-mode=preserve`, because this server becomes production:

```bash
docker volume create lab142_new        # + the mkdir/chown as in section 8.1
docker run --rm -u postgres --network lab142net -v "$PWD/etc:/etc/pgbackrest:ro,Z" \
  -v lab142_new:/var/lib/postgresql -v lab142_backups:/var/backups/shopnest \
  --tmpfs /var/spool/pgbackrest:uid=999,gid=999 --entrypoint pgbackrest shopnest-pg-backrest:18 \
  --stanza=shopnest restore
```

```
INFO: repo1: restore backup set 20261217-140214F_20261217-142000I, recovery will start at 2026-12-17 14:20:00
```

Start it, and read the log:

```
LOG:  redo done at 0/2405FF68 system usage: CPU: user: 0.00 s, system: 0.03 s, elapsed: 0.91 s
LOG:  last completed transaction was at log time 2026-12-17 14:32:01.257496-03
LOG:  selected new timeline ID: 2
LOG:  archive recovery complete
LOG:  database system is ready to accept connections
```

The dead primary's newest order was from **14:32:55**. The restored server's newest is from **14:32:01**, the last archived segment. **54 seconds** of orders are lost, within the `archive_timeout` RPO. In the lab, those 54 seconds included section 8's repair, so the 769 orders were missing again and had to be copied back a second time (the WAL for xid 1638 is still in the repository, so section 8 works unchanged). That's why section 8.3 ends with `pg_switch_wal()`.

How to check what you got: `last completed transaction was at` in the log, the newest rows of your busiest tables, `pg_is_in_recovery()` = `f`, and the time the old primary was last seen alive (monitoring). Then take a new full backup.

</details>

---

## Summary

- **PITR** = a **base backup** + an **unbroken chain of archived WAL**, replayed to the moment you choose. It works for the whole server, needs a backup from **before** the target, and stops at the first missing segment.
- **`archive_command`** must exit 0 only when the segment is durably stored, and must never overwrite. A failing archive is invisible to the app: segments pile up as `.ready`, `pg_wal` grows, and your RPO silently becomes "since it broke". Alert on **`pg_stat_archiver`**.
- **`archive_timeout = '60s'`** bounds the RPO on a quiet server (Q6 lost 54 seconds). For near-zero RPO, use synchronous replication or `pg_receivewal`.
- A base backup of a running server is **inconsistent** until the WAL from its start to its end is replayed (`backup_label`). **`pg_verifybackup`** checks the files, not that they restore.
- Recovery: a new data directory, `restore_command`, **one** target (`time`, `xid`, `lsn`, `name`, `immediate`), `recovery.signal`. **`pause`** to look first. Time targets compare **commit** times. Promotion starts a new **timeline**.
- An unreachable target fails loudly (`recovery ended before configured recovery target was reached`). A **gap with no target fails silently**: read `last completed transaction was at`.
- **pgBackRest** (`ops/backup/pgbackrest.conf`, stanza `shopnest`): fsynced, checksummed, `zst`-compressed, **encrypted**, async archiving, full/diff/incr with block-level incrementals, retention that also expires WAL, `check`, `verify`, `info`. No inline comments in its config; the passphrase lives in `conf.d/secret.conf` **and** your password manager.
- **The 14:31 incident:** `pitr_find_target.sql` found **xid 1638** (769 orders + 1,537 items) in the WAL. A time target at 14:30:59 would have lost **10 transactions**; **`--type=xid --target-exclusive`** lost none. Restore **to the side**, keep it paused and read-only, copy back with **`postgres_fdw`** and `OVERRIDING SYSTEM VALUE`, then **`pg_switch_wal()`**.
- Rewind production (`--delta`) only when everything after the target is bad.
- **`verify_pitr.sh`** weekly: it measures your real RTO and RPO, and catches a broken chain before an incident does. Keep a second repository **off the host**, with credentials that can't delete.

**Next:** [Lesson 14.3: Streaming Replication & Read Replicas](3_streaming_replication.md). PITR gets ShopNest back to any moment, but restoring takes minutes to hours. A **replica** that replays the WAL continuously, seconds behind the primary, can take over or serve reports right away. It's also where the WAL goes **before** it's archived, so it's how you get the RPO below `archive_timeout`.
