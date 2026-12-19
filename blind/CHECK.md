# Independent check of the 14 blind workloads

Checker: second, independent reviewer. Inputs read: BRIEF.md, cases/*.yaml, cases/ANSWERS.md only.
Server: `PostgreSQL 16.16 (Debian 16.16-1.pgdg13+1)` in container `blindcheck`, plain psql only
(`docker exec -i -e PGAPPNAME=<session> blindcheck psql -U postgres -d caseNN`). Settings checked: `lock_timeout = 0`,
`deadlock_timeout = 50ms`.

Method: one fresh database per case (`CREATE DATABASE caseNN`, the case's `setup`, dropped afterwards). Each session
was a background psql process fed its statements in order, with `pg_sleep` used only to fix the interleaving (it plays
the scheduler's pause between two statements). While the critical order was frozen, a separate session ran:

```sql
SELECT a.application_name app, l.relation::regclass rel, l.mode, l.granted, pg_blocking_pids(a.pid) blocked_by_pids, a.pid
FROM pg_locks l JOIN pg_stat_activity a USING (pid)
WHERE l.locktype = 'relation' AND a.datname = current_database() AND <app/migration sessions only> ORDER BY 1, 2;
```

The migration's `lock_timeout` was applied with `SET lock_timeout = ...` in the migration's psql session, and
`retry: N` was played as N extra attempts of the same statement. Grouped statements ran inside one `BEGIN ... COMMIT`.

Documentation quotes used throughout (PostgreSQL 16):

- explicit-locking.html, 13.3.1: ACCESS SHARE "Conflicts with the ACCESS EXCLUSIVE lock mode only"; ROW SHARE
  "Conflicts with the EXCLUSIVE and ACCESS EXCLUSIVE lock modes" and is taken by `SELECT ... FOR UPDATE/FOR SHARE`;
  ROW EXCLUSIVE "Conflicts with the SHARE, SHARE ROW EXCLUSIVE, EXCLUSIVE, and ACCESS EXCLUSIVE lock modes" and is
  taken by UPDATE/DELETE/INSERT; SHARE "Conflicts with the ROW EXCLUSIVE, SHARE UPDATE EXCLUSIVE, SHARE ROW EXCLUSIVE,
  EXCLUSIVE, and ACCESS EXCLUSIVE lock modes ... Acquired by CREATE INDEX (without CONCURRENTLY)"; SHARE ROW EXCLUSIVE
  conflicts with ROW EXCLUSIVE and stronger; EXCLUSIVE "Conflicts with the ROW SHARE, ROW EXCLUSIVE, ..."; ACCESS
  EXCLUSIVE "Conflicts with locks of all modes". "Once acquired, a lock is normally held until the end of the
  transaction."  13.3.4: "PostgreSQL automatically detects deadlock situations and resolves them by aborting one of
  the transactions involved".
- sql-altertable.html: "An ACCESS EXCLUSIVE lock is acquired unless explicitly noted." "Although most forms of ADD
  table_constraint require an ACCESS EXCLUSIVE lock, ADD FOREIGN KEY requires only a SHARE ROW EXCLUSIVE lock. Note
  that ADD FOREIGN KEY also acquires a SHARE ROW EXCLUSIVE lock on the referenced table". ATTACH PARTITION: "acquires a
  SHARE UPDATE EXCLUSIVE lock on the parent table, in addition to the ACCESS EXCLUSIVE locks on the table being
  attached and on the default partition (if any)"; a valid CHECK "will be used to determine that the table need not be
  scanned". Notes: ADD COLUMN without default: "In neither case is a rewrite of the table required"; "changing the type
  of an existing column will require the entire table and its indexes to be rewritten"; DROP COLUMN "is quick".
- sql-dropindex.html: "A normal DROP INDEX acquires an ACCESS EXCLUSIVE lock on the table".
- runtime-config-client.html, lock_timeout: "Abort any statement that waits longer than the specified amount of time
  while attempting to acquire a lock ... this timeout can only occur while waiting for locks."

---

## 01 check-notvalid-behind-for-share: AGREE (stall, queue-stall, queue-behind-read)

Docs: CHECK ... NOT VALID is not noted as lighter, so ACCESS EXCLUSIVE; FOR SHARE takes ROW SHARE; plain SELECT takes
ACCESS SHARE; ROW SHARE and ACCESS SHARE do not conflict. Ran: holder BEGIN + FOR SHARE (held); migration ALTER; reader SELECT.

```
 holder    | tickets | RowShareLock        | t | {}
 migration | tickets | AccessExclusiveLock | f | {111}   <- waits for holder
 reader    | tickets | AccessShareLock     | f | {118}   <- blocked only by the migration (pid 118)
```
Reader's blockers are only the migration; it conflicts with nothing the holder holds. Strongest lock waited behind is
a read's (ROW SHARE from FOR SHARE). No lock_timeout. Correct.

## 02 add-column-view-reader-behind-delete: AGREE (stall, queue-stall, queue-behind-write)

Ran: cleaner BEGIN + DELETE (held); migration ADD COLUMN; dashboard SELECT via the view.
```
 cleaner   | sessions        | RowExclusiveLock    | t | {}
 dashboard | sessions        | AccessShareLock     | f | {160}   <- migration only
 dashboard | active_sessions | AccessShareLock     | t |
 migration | sessions        | AccessExclusiveLock | f | {153}   <- waits for cleaner
```
Confirms the view takes ACCESS SHARE on the base table. Control without the migration: the same dashboard SELECT ran at
once while cleaner held ROW EXCLUSIVE. Waited-behind lock is a write's. Correct.

## 03 create-index-blocks-insert: AGREE (stall, held-lock, held-lock)

Ran the real statement autocommit (`CREATE INDEX ... Time: 24.706 ms`), then froze the lock by running the build in an
open transaction to read its mode:
```
 migration | orders_hist | ShareLock        | t | {}
 writer    | orders_hist | RowExclusiveLock | f | {223}   <- INSERT waits
 (reader's SELECT sum(...) returned at once: ACCESS SHARE does not conflict with SHARE)
```
Docs and server agree: SHARE for the build, blocks INSERT, not SELECT. Apps are autocommit so the migration never
waits; no queue-stall. Note only: the build takes about 25 ms on this data, so the held window is short in wall time;
the brief still counts a non-concurrent CREATE INDEX as a held lock.

## 04 alter-type-rewrite-with-timeout: AGREE (stall, held-lock, held-lock)

Rewrite confirmed: relfilenodes of `readings`, `readings_pkey`, `readings_sensor_idx` changed (16423/16427/16429 ->
16430/16433/16434), `Time: 69.921 ms` with `lock_timeout = 2s`. Lock held during the statement (frozen in an open
transaction with lock_timeout 2s, observed at t=3.6s, i.e. past the 2 s timeout):
```
 migration | readings | AccessExclusiveLock | t | {}
 reader    | readings | AccessShareLock     | f | {272}
 ingest    | readings | RowExclusiveLock    | f | {272}
```
No 55P03 was raised for the migration although the apps waited longer than 2 s: lock_timeout "can only occur while
waiting for locks", it never limits how long a granted lock is held. So 04 is a held-lock stall despite lock_timeout;
this is consistent with 10 (see there). Correct.

## 05 grouped-add-column-and-check: AGREE (stall, held-lock, held-across-group)

Ran BEGIN; stmt 1; pause; stmt 2; COMMIT, with reader and signup started between stmt 1 and 2:
```
 migration | accounts | AccessExclusiveLock | t | {}
 reader    | accounts | AccessShareLock     | f | {314}
 signup    | accounts | RowExclusiveLock    | f | {314}
```
Both app statements completed only after the migration's COMMIT. Apps are autocommit, so the migration never waits.
Correct.

## 06 fk-notvalid-held-while-waiting: AGREE (stall, held-lock, held-while-waiting)

Author's lock-order assumption checked directly. Ran editor BEGIN + UPDATE authors (held); migration ADD FK NOT VALID;
catalog INSERT INTO books:
```
 catalog   | books   | RowExclusiveLock      | f | {370}   <- waits for the migration's granted lock
 editor    | authors | RowExclusiveLock      | t | {}
 migration | authors | ShareRowExclusiveLock | f | {363}   <- waiting for editor, no lock_timeout
 migration | books   | ShareRowExclusiveLock | t | {363}   <- already granted
```
Reverse probe (an app holds ROW EXCLUSIVE on books, then the migration runs): the migration waits on `books` and holds
nothing on `authors`. So PostgreSQL 16 locks the altered table (books) first, then the referenced table (authors),
both in SHARE ROW EXCLUSIVE, matching the docs and the author's assumption. Catalog's INSERT conflicts with nothing
an app holds on books. Correct.

## 07 grouped-two-tables-deadlock: AGREE (stall, deadlock, deadlock), with a note

Order A (report SELECT customers; migration stmt 1; report SELECT invoices waits; migration stmt 2):
```
 migration | invoices  | AccessExclusiveLock | t | {}
 report    | customers | AccessShareLock     | t |
 report    | invoices  | AccessShareLock     | f | {440}
[migration] ERROR:  40P01: deadlock detected
[migration] DETAIL:  Process 440 waits for AccessExclusiveLock on relation 16484 ...; blocked by process 433.
[migration] Process 433 waits for AccessShareLock on relation 16492 ...; blocked by process 440.
```
Order B (migration stmt 1; report BEGIN, customers, invoices waits; migration stmt 2; 1 preemption) gives the same
40P01 with the migration in the cycle. Deadlock confirmed.

Note on "does the deadlock case also have a held-lock": yes. Before the 40P01, report's `SELECT sum(total) FROM
invoices` waits on the ACCESS EXCLUSIVE that the migration holds across its group (held-across-group), and once
stmt 2 waits for customers the migration is also holding invoices while waiting without lock_timeout
(held-while-waiting). In this workload every order in which report waits on invoices ends in a deadlock (report
already holds customers by then), and a held-across-group wait on customers alone needs a pause between stmt 2 and
the group's COMMIT (shown possible in psql: report waited on customers with `blocked_by {475}` while the migration held
both locks before COMMIT). So the verdict stall/deadlock is right, but a checker that reports one finding per workload
could legitimately also report held-lock (held-across-group) for this case; scoring should accept the deadlock finding
as present rather than require it to be the only one.

## 08 add-column-timeout-update-queued: AGREE (safe)

Ran audit BEGIN + SELECT (held); migration (lock_timeout 2s) ADD COLUMN; pricing UPDATE:
```
 audit     | products | AccessShareLock     | t | {}
 migration | products | AccessExclusiveLock | f | {510}
 pricing   | products | RowExclusiveLock    | f | {517}   <- app really waits for the migration
[migration] ERROR:  55P03: canceling statement due to lock timeout
[pricing] UPDATE ... Time: 1464.598 ms   <- released when the migration gave up, audit still open
```
The only app wait on the migration is a queued wait behind a lock_timeout migration (excluded). ADD COLUMN without a
default has no rewrite (docs), so no held-lock. pricing is autocommit, so it can never hold a lock while the migration
waits. Retries are bounded the same way. Correct.

## 09 drop-column-share-vs-update-would-wait: AGREE (safe)

Orders explored:
```
(a) updater holds, migration waits, snapshot LOCK SHARE:
 migration | ledger | AccessExclusiveLock | f | {559}
 snapshot  | ledger | ShareLock           | f | {559,566}   <- also blocked by updater's held lock
 updater   | ledger | RowExclusiveLock    | t | {}
(b) snapshot holds SHARE, migration waits, updater UPDATE:
 migration | ledger | AccessExclusiveLock | f | {594}
 snapshot  | ledger | ShareLock           | t | {}
 updater   | ledger | RowExclusiveLock    | f | {594,601}   <- also blocked by snapshot's held lock
(c) snapshot holds, updater waits (app-app), migration waits, snapshot COMMIT:
 before:  migration f {628,635}; updater f {628}
 after:   migration f {635}; updater t   <- the earlier-queued app is granted first, nothing app-side queues behind the migration
```
The migration can only wait while one app holds a lock, and ROW EXCLUSIVE and SHARE conflict, so the other app's
statement always conflicts with that held lock ("would wait anyway", excluded). When the holder commits the migration
takes and releases its lock in one instant step (DROP COLUMN "is quick", no rewrite). Both sessions touch only one
table, so no deadlock is possible. Assert held (`t`). Correct.

## 10 fk-notvalid-timeout-holds-child: AGREE (safe)

Same lock order as 06 confirmed. Ran admin BEGIN + UPDATE teams (held); migration (lock_timeout 1s, 1 + 2 retries);
roster INSERT INTO members:
```
 admin     | teams   | RowExclusiveLock      | t | {}
 migration | teams   | ShareRowExclusiveLock | f | {684}
 migration | members | ShareRowExclusiveLock | t | {684}
 roster    | members | RowExclusiveLock      | f | {691}   <- app really waits for the migration's held lock
[migration] ERROR:  55P03: canceling statement due to lock timeout   (x3, each Time: ~1000 ms)
[roster] INSERT ... Time: 665.641 ms   <- released when the attempt timed out; admin still open
```
The held-while-waiting hold is bounded by lock_timeout (the brief counts it only "with no lock_timeout"); on 55P03 the
transaction aborts and drops members. No other app statement touches teams, so no queue-stall candidate, and NOT
VALID means no scan. Consistency with 04: in 10 the lock is held only while the migration waits, which lock_timeout
bounds; in 04 the lock is held while the statement runs, which lock_timeout does not bound. Both answers are right.

## 11 attach-partition-timeout: AGREE (safe)

Lock modes of ATTACH (in a rolled-back transaction) and the scan skip:
```
DEBUG:  partition constraint for table "events_2024_02" is implied by existing constraints
 events         | ShareUpdateExclusiveLock
 events_2024_02 | AccessExclusiveLock
```
Ran loader BEGIN + SELECT events_2024_02 (held); migration (lock_timeout 1s); checker SELECT; writer INSERT:
```
 checker   | events_2024_02 | AccessShareLock          | f | {754}   <- queued behind the migration
 loader    | events_2024_02 | AccessShareLock          | t | {}
 migration | events         | ShareUpdateExclusiveLock | t | {747}
 migration | events_2024_02 | AccessExclusiveLock      | f | {747}
[writer] INSERT ... Time: 2.594 ms   <- ROW EXCLUSIVE does not conflict with the held SHARE UPDATE EXCLUSIVE
[migration] ERROR:  55P03: canceling statement due to lock timeout
[checker] ... Time: 609.925 ms
```
The checker's wait is bounded by lock_timeout; the SUE held on events while waiting blocks no app statement and is
bounded too; no default partition exists. Correct.

## 12 rename-column-timeout-gives-up: AGREE (safe)

```
 migration | shipments | AccessExclusiveLock | f | {796}
 packer    | shipments | RowShareLock        | f | {803}   <- queued behind the migration only
 picker    | shipments | RowShareLock        | t | {}
[migration] ERROR:  55P03: canceling statement due to lock timeout   (x3: first try + 2 retries)
[packer] ... Time: 286.093 ms
```
Control without the migration: packer's FOR UPDATE on id = 2 ran in 1.854 ms while picker held id = 1, so no row-lock
wait. The migration gives up after its retries (excluded). Correct.

## 13 set-default-exclusive-vs-for-update: AGREE (safe)

SET DEFAULT's lock in PostgreSQL 16 checked: `inventory | AccessExclusiveLock` (docs note no lighter level).
```
(a) reserver holds ROW SHARE; migration waits; stocktake LOCK EXCLUSIVE:
 migration | AccessExclusiveLock | f | {859}
 reserver  | RowShareLock        | t | {}
 stocktake | ExclusiveLock       | f | {859,866}   <- also blocked by reserver's held lock
(b) stocktake holds EXCLUSIVE; migration waits; reserver FOR UPDATE:
 reserver  | RowShareLock        | f | {887,894}   <- also blocked by stocktake's held lock
(c) stocktake holds; reserver waits (app-app); migration waits; stocktake COMMIT:
 after: reserver granted, migration f {922}
```
EXCLUSIVE and ROW SHARE conflict (docs), so whenever the migration waits, the other app's statement conflicts with a
held app lock (excluded); the migration's own lock is instant. Single table, no deadlock. Assert held (`t`). Correct.

## 14 drop-index-timeout-reader-queued: AGREE (safe)

```
 logger    | audit_log | RowExclusiveLock    | t | {}
 migration | audit_log | AccessExclusiveLock | f | {971}
 search    | audit_log | AccessShareLock     | f | {978}   <- queued behind the migration only
[migration] ERROR:  55P03: canceling statement due to lock timeout
[search] ... Time: 663.055 ms
```
Bounded by lock_timeout (excluded). DROP INDEX is brief. Correct.

---

## Summary

| Case | Author's answer | Verdict | Key evidence |
|---|---|---|---|
| 01 | stall / queue-stall / queue-behind-read | AGREE | reader AccessShare f, blocked_by {migration} only; holder RowShare t |
| 02 | stall / queue-stall / queue-behind-write | AGREE | view SELECT takes AccessShare on `sessions`, blocked_by {migration} only |
| 03 | stall / held-lock / held-lock | AGREE | CREATE INDEX holds ShareLock; INSERT f, SELECT runs (build ~25 ms) |
| 04 | stall / held-lock / held-lock | AGREE | relfilenodes change (rewrite); no 55P03 while apps wait > 2 s |
| 05 | stall / held-lock / held-across-group | AGREE | AccessExclusive held between grouped stmts; both apps wait |
| 06 | stall / held-lock / held-while-waiting | AGREE | migration books SRE t + authors SRE f; reverse probe confirms books-first order |
| 07 | stall / deadlock / deadlock | AGREE (note) | 40P01 with migration in cycle; held-across-group / held-while-waiting also occur before it |
| 08 | safe | AGREE | UPDATE waits, 55P03 after 2 s releases it |
| 09 | safe | AGREE | every queued app statement also blocked by the other app's held lock |
| 10 | safe | AGREE | INSERT waits on held SRE, bounded by 1 s lock_timeout (55P03 x3) |
| 11 | safe | AGREE | ATTACH: SUE on parent, AE on partition, scan skipped; checker bounded; INSERT never waits |
| 12 | safe | AGREE | packer queued, 55P03 x3, gives up |
| 13 | safe | AGREE | SET DEFAULT = AccessExclusive; queued app always also blocked by app lock |
| 14 | safe | AGREE | search queued, 55P03 after 1 s |

No DISAGREE. All databases created for the check (case01 to case14) were dropped.
