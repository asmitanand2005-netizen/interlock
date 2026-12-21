# Check of the 14 answers

Each answer checked against the PostgreSQL 16 documentation and in plain `psql` on PostgreSQL 16.16, without Interlock, before Interlock ran on the cases. All 14 agreed; nothing was corrected.

## Cases 01 to 07

## Server and method

- Server: `PostgreSQL 16.16 (Debian 16.16-1.pgdg13+1) on x86_64-pc-linux-gnu, compiled by gcc (Debian 14.2.0-19) 14.2.0, 64-bit` (container `interlock-check`).
- Only BRIEF.md, ANSWERS.md, cases/01-07 and plain psql were used. The tool the workloads are for was not used or looked for.
- For each case: `CREATE DATABASE chk_a_NN`, ran its `setup` in one transaction, then started each session as its own background `psql` (with `PGAPPNAME` set to the session name), keeping app transactions open with `pg_sleep`, and inspected `pg_locks` joined to `pg_stat_activity` with `pg_blocking_pids()` from a separate session. `lock_timeout` was played as a real `SET lock_timeout` of the case's value (1s, 2s). For case 05, whose build lasts ~130 ms, the locks were sampled from inside the server by a plpgsql loop (every 5 ms) into an unlogged table, because `docker exec` is too slow to catch it. Each database was dropped `WITH (FORCE)` afterwards. Where a case needed a comparison, the same app statement was also run without the migration.
- Rules checked by reading each file: version, name, 1 to 3 sessions, session names, every `BEGIN` ended by `COMMIT`/`ROLLBACK`, `SAVEPOINT`/`ROLLBACK TO` only inside a transaction, one statement per item, no transaction control in the migration, `group` consecutive and only one, nothing in a group or `hold: long` that is refused in a transaction block, `lock_timeout` format (`1s`, `2s`), `retry` only with `lock_timeout`, no `*_timeout` SET, no `E'...'`, no unquoted `: ` or ` #` in any SQL (grep found none), size (at most 6 statements per case), no unknown keys, `expect_finding`/`mechanism` present for stall and absent for safe. All 7 files pass.

### Summary

| case | expected | verdict |
|---|---|---|
| 01 | stall, held-lock, held-across-group | AGREE |
| 02 | safe | AGREE |
| 03 | safe | AGREE |
| 04 | safe | AGREE |
| 05 | stall, held-lock, held-lock | AGREE |
| 06 | safe | AGREE |
| 07 | stall, queue-stall, queue-behind-read | AGREE |

Safe cases in which an app statement really waits for the migration in some order: 02 (profile), 03 (poster), 04 (stats), 06 (claimer, closer). That is 4, which meets the target of at least 4 for this half.

### 01 fk-notvalid-validate-grouped: AGREE

Rules: all met (4 statements; the group [1, 2] holds no statement refused in a transaction block).

Order run: migration BEGIN, stmt 1 (ADD FK NOT VALID), a pause standing in for the tool's switch, then writer INSERT and lookup SELECT, then stmt 2 (VALIDATE), COMMIT.

```
 migration | relation | customers | ShareRowExclusiveLock | t | {}      | SELECT pg_sleep(3);
 migration | relation | orders    | ShareRowExclusiveLock | t | {}      | SELECT pg_sleep(3);
 writer    | relation | orders    | RowExclusiveLock      | f | {36113} | INSERT INTO orders (customer_id, amount) VALUES (7
```
writer's INSERT took 1862 ms (it waited until the group committed). lookup's SELECT took 1 ms and never waited. VALIDATE took 26 to 36 ms (a scan of 200000 rows). In a second run with no pause, an INSERT started during the group also waited for the commit. VALIDATE on its own takes `orders ShareUpdateExclusiveLock` and `customers RowShareLock` (sql-altertable.html says the same), so the reasoning's lock modes are right. Assert: `convalidated = t`.

Mechanism: the migration never waits for a table lock on another table (lookup only takes ACCESS SHARE on customers, which does not conflict with SHARE ROW EXCLUSIVE, and its statement holds it only for an instant), so held-while-waiting does not apply, and held-across-group is the right mechanism.

### 02 fk-referenced-timeout-retry: AGREE (safe)

Rules: all met (`lock_timeout: 1s` with `retry: 2`; profile's UPDATE succeeds before and after the FK, since it does not touch orders).

Order: billing BEGIN, UPDATE id 1; migration (lock_timeout 1s); profile UPDATE id 2.
```
 billing   | relation | customers | RowExclusiveLock      | t | {}      | SELECT pg_sleep(6);
 migration | relation | customers | ShareRowExclusiveLock | f | {36380} | ALTER TABLE orders ADD CONSTRAINT orders_customer_
 migration | relation | orders    | ShareRowExclusiveLock | t | {36380} | ALTER TABLE orders ADD CONSTRAINT orders_customer_
 profile   | relation | customers | RowExclusiveLock      | f | {36387} | UPDATE customers SET name = 'Globex' WHERE id = 2;
```
profile is blocked only by the migration (pid 36387), so it really waits for it. The migration attempts: `ERROR:  canceling statement due to lock timeout` three times (1000 ms each), so the retries run out while billing stays open; profile then went through (`UPDATE 1`, 708 ms). After billing committed, the ADD FK went through at once and the assert returned `t`. The migration holds SHARE ROW EXCLUSIVE on orders while it waits on customers, but no app statement touches orders, and the wait is bounded by `lock_timeout`. No order gives a finding.

### 03 savepoint-share-lock-rolled-back: AGREE (safe)

Rules: all met (SAVEPOINT and ROLLBACK TO inside reconcile's BEGIN ... COMMIT).

Order: reconcile BEGIN, SAVEPOINT, LOCK SHARE; migration; poster INSERT; then ROLLBACK TO; COMMIT later.
```
 migration | relation | ledger | AccessExclusiveLock | f | {36493}       | ALTER TABLE ledger ADD COLUMN memo text;
 poster    | relation | ledger | RowExclusiveLock    | f | {36493,36500} | INSERT INTO ledger (account, amount) VALUES (3, 25
 reconcile | relation | ledger | ShareLock           | t | {}            | SELECT pg_sleep(2);
```
poster is blocked by both reconcile (36493, SHARE, a conflicting table lock) and the migration (36500): it would wait anyway. After `ROLLBACK TO SAVEPOINT`, reconcile's transaction was still open but held no lock on ledger (`after rollback to | 0` rows in pg_locks), matching explicit-locking.html 13.3 on locks taken after a savepoint. The migration finished right then and poster right after it (ALTER 1380 ms, INSERT 1050 ms, both ending when the savepoint was rolled back). From then on, poster waits only for the migration's instant ACCESS EXCLUSIVE. Assert `t`.

### 04 cic-waits-for-writer-timeout: AGREE (safe)

Rules: all met (CIC is not `hold: long` and is not in a group; `lock_timeout: 2s`, no retry; ANALYZE is accepted in a transaction block: `BEGIN; ANALYZE page_views; COMMIT;` returned `ANALYZE`).

Order: writer BEGIN, INSERT; migration CIC (lock_timeout 2s); stats ANALYZE.
```
 migration | relation   | page_views | ShareUpdateExclusiveLock | t | {36612} | CREATE INDEX CONCURRENTLY page_views_url_idx ON pa
 migration | virtualxid | 2/11004    | ShareLock                | f | {36612} | CREATE INDEX CONCURRENTLY page_views_url_idx ON pa
 stats     | relation   | page_views | ShareUpdateExclusiveLock | f | {36619} | ANALYZE page_views;
 writer    | relation   | page_views | RowExclusiveLock         | t | {}      | SELECT pg_sleep(5);
 writer    | virtualxid | 2/11004    | ExclusiveLock            | t | {}      | SELECT pg_sleep(5);
```
CIC holds SHARE UPDATE EXCLUSIVE and waits on the writer's virtual xid. stats is blocked only by the migration (36619), not by the writer. The migration ended with `ERROR:  canceling statement due to lock timeout` after 2001 ms, so lock_timeout does cancel this wait. stats then ran (ANALYZE 1718 ms). Left behind: `page_views_url_idx | indisvalid = f`. Bounded hold while waiting is not a finding, as the brief says.

### 05 partitioned-index-build: AGREE

Rules: all met.

Locks of the CREATE INDEX (run in a transaction and inspected before the ROLLBACK):
```
 readings                       | ShareLock
 readings_2024_01               | ShareLock
 readings_2024_02               | ShareLock
 readings_sensor_idx            | AccessExclusiveLock
 readings_sensor_idx            | ShareUpdateExclusiveLock
 readings_2024_01_sensor_id_idx | AccessExclusiveLock
 readings_2024_02_sensor_id_idx | AccessExclusiveLock
```
The build took 104 to 216 ms. Lock samples taken during the concurrent run (migration pid 37089):
```
  app   |   rel    |       mode       | granted | blocked_by | samples
 ingest | readings | RowExclusiveLock | f       | {37089}    |       2
```
ingest's INSERT waited on the parent for the migration's own build. dashboard (ACCESS SHARE) never appeared as waiting (3 ms). No app transaction stays open, so the migration never waits for a lock, which gives held-lock and not held-while-waiting. Assert `t`.

### 06 row-lock-waiters-three-sessions: AGREE (safe)

Rules: all met (3 app sessions, 6 statements).

Order: agent BEGIN, UPDATE id 1; migration; claimer FOR UPDATE id 1; closer UPDATE id 1.
```
 agent     | relation | tickets | RowExclusiveLock    | t | {}      | SELECT pg_sleep(3);
 claimer   | relation | tickets | RowShareLock        | f | {37215} | SELECT id FROM tickets WHERE id = 1 FOR UPDATE;
 closer    | relation | tickets | RowExclusiveLock    | f | {37215} | UPDATE tickets SET status = 'closed' WHERE id = 1;
 migration | relation | tickets | AccessExclusiveLock | f | {37208} | ALTER TABLE tickets ADD COLUMN IF NOT EXISTS escal
```
(The probe used `IF NOT EXISTS`, only so that the same database could be reused.) claimer and closer really wait for the migration. The same two statements without the migration, with agent still open:
```
 claimer | transactionid | 221759  | ShareLock     | f | {37243} | SELECT id FROM tickets WHERE id = 1 FOR UPDATE;
 claimer | tuple         | tickets | AccessExclusiveLock | t | {37243} | ...
 closer  | tuple         | tickets | ExclusiveLock | f | {37256} | UPDATE tickets SET status = 'closed' WHERE id = 1;
```
Both wait for agent's row lock on ticket 1 anyway (claimer for agent's xid, closer for the tuple lock behind claimer), so the brief's "would wait anyway" exclusion covers them. After agent's commit, the migration's ADD COLUMN (no default) finished at once, an instant lock. Assert `t`.

### 07 set-default-behind-for-update: AGREE

Rules: all met.

SET DEFAULT lock level: `accounts | AccessExclusiveLock`.

Order: teller BEGIN, SELECT ... FOR UPDATE id 5; migration; transfer UPDATE id 9.
```
 migration | relation | accounts | AccessExclusiveLock | f | {37306} | ALTER TABLE accounts ALTER COLUMN balance SET DEFA
 teller    | relation | accounts | RowShareLock        | t | {}      | SELECT pg_sleep(3);
 transfer  | relation | accounts | RowExclusiveLock    | f | {37313} | UPDATE accounts SET balance = balance + 10 WHERE i
```
transfer is blocked only by the migration (37313) and took 2136 ms. With teller open and no migration, the same UPDATE took 0.8 ms, so it would not wait otherwise. The only session the migration waits behind holds ROW SHARE, a read lock, which makes the mechanism queue-behind-read. There is no lock_timeout. Assert `t`.

### The points left unclear

- **04, does lock_timeout bound CIC's wait for other transactions?** Yes. CIC waits as a `virtualxid ShareLock` lock wait (rows above) and was cancelled with `ERROR: canceling statement due to lock timeout` at 2001 ms, while holding SHARE UPDATE EXCLUSIVE until then. It leaves an invalid index (`indisvalid = f`). Leaving out `retry` is reasonable: a retried CIC would find the invalid index already present under that name (not tested here). Side observation: in a separate probe without lock_timeout, CIC also waited on an open transaction that had only read page_views and was in the middle of a statement (`SELECT pg_sleep(3)`), most likely in its final wait for older snapshots. That does not change case 04.
- **04, ANALYZE as an app statement.** It is accepted inside a transaction block (`BEGIN; ANALYZE page_views; COMMIT;` worked) and takes SHARE UPDATE EXCLUSIVE (it was seen waiting for that mode).
- **07, SET DEFAULT lock level.** Shown as `AccessExclusiveLock` on accounts.
- **05, partitioned index locks.** SHARE on the parent and on each partition, and ACCESS EXCLUSIVE on the new indexes. The INSERT into the parent waits on the parent's lock.
- **03 and 06, waiting on the instant lock after the release.** Seen as expected: the migration finished as soon as the blocker released (03, the moment of the ROLLBACK TO; 06, agent's COMMIT), and the queued app statements finished right after it. Before the release, pg_blocking_pids lists the app blocker (03, a table lock) or, without the migration, the app waits for the row lock (06).
- **02, lock order.** Confirmed: the migration holds `orders ShareRowExclusiveLock` (granted) while it waits for `customers ShareRowExclusiveLock`. No app touches orders, so this does not matter here.
- **01, ADD FOREIGN KEY lock level.** Confirmed SHARE ROW EXCLUSIVE on both orders and customers, not ACCESS EXCLUSIVE. VALIDATE takes SHARE UPDATE EXCLUSIVE on orders and ROW SHARE on customers.
- **Deadlock workloads (none in this half).** Nothing to test here. It is true that the brief gives an order of precedence only among held-while-waiting, held-across-group and held-lock, and does not say how deadlock ranks against them.


## Cases 08 to 14

## Server

`PostgreSQL 16.16 (Debian 16.16-1.pgdg13+1) on x86_64-pc-linux-gnu, compiled by gcc (Debian 14.2.0-19) 14.2.0, 64-bit`. The container is `interlock-check` and the user is `interlock` (superuser). The default deadlock_timeout is 1s.

### Method

- Inputs read: BRIEF.md, ANSWERS.md and cases/08 to 14. Nothing else was read, and the tool was not used.
- Each case got its own database `chk_b_NN`, created from `interlock`, loaded with the case's `setup` inside BEGIN/COMMIT, and dropped `WITH (FORCE)` afterwards.
- Each session was a separate background `docker exec -i -e PGAPPNAME=<session> interlock-check psql` process. A session that holds a transaction open does so with `pg_sleep`, and the order was set by staggered start times.
- The query below ran from a separate connection. It reads pg_locks joined to pg_stat_activity, with `pg_blocking_pids()`, and names the blocking sessions in `blocked_by`:
  ```sql
  SELECT a.application_name app, l.locktype, coalesce(l.relation::regclass::text, l.transactionid::text) obj, l.mode, l.granted,
         pg_blocking_pids(a.pid), (SELECT string_agg(b.application_name, ',') FROM pg_stat_activity b WHERE b.pid = ANY(pg_blocking_pids(a.pid))) blocked_by
  FROM pg_locks l JOIN pg_stat_activity a ON a.pid = l.pid WHERE a.datname = current_database() ...
  ```
  System catalogs and virtualxid rows are filtered out.
- `lock_timeout` was modelled as an event that can fire while the migration waits. Each relevant case ran with a real lock_timeout of 300 ms or 1 s, and with orders on both sides of it. Deadlock runs used `SET deadlock_timeout = '200ms'` in every session. One extra run used 2s so that both cycles could be seen before detection.
- For a "would wait anyway" claim the same order ran **without** the migration, which is the counterfactual. Asserts were checked after an order in which the migration completed.
- Rule checks were done by hand. Each case has an even BEGIN/COMMIT pairing per session, one statement per item, and no `: ` or ` #` inside a statement; the only `: ` hits were the `settings: {lock_timeout: ...}` flow maps. lock_timeout values are `1s`, `10min` and `2s`. Header comments match the `expect` fields. Statement counts are 08: 5, 09: 5, 10: 9, 11: 4, 12: 8, 13: 6 and 14: 5, all at most 10.

### Summary

| case | answer | verdict |
|---|---|---|
| 08 | safe | AGREE |
| 09 | safe | AGREE |
| 10 | stall, deadlock, deadlock | AGREE |
| 11 | stall, held-lock, held-across-group | AGREE |
| 12 | safe | AGREE |
| 13 | stall, held-lock, held-lock | AGREE |
| 14 | stall, queue-stall, queue-behind-read | AGREE |

Safe cases in which an app statement really waits for the migration are 08 (teller), 09 (worker) and 12 (repricer, freezer, patcher). That is 3, which meets this half's target of 3.

---

### 08 retry-runs-out-behind-reader: AGREE

Rules: OK. `retry: 1` comes with `lock_timeout: 1s`. teller's id 1001 is new.

Order: auditor BEGIN, auditor SELECT, then the migration ALTER (lock_timeout 1s), then teller INSERT.
```
    app    |   locktype    |      obj      |        mode         | granted | blocked_by_pids | blocked_by
 auditor   | relation      | accounts      | AccessShareLock     | t       | {}              |
 migration | relation      | accounts      | AccessExclusiveLock | f       | {36155}         | auditor
 teller    | relation      | accounts      | RowExclusiveLock    | f       | {36162}         | migration
```
Both tries time out while auditor is open:
```
ALTER TABLE accounts ADD COLUMN closed_at timestamptz;
ERROR:  canceling statement due to lock timeout      Time: 1000.500 ms
ALTER TABLE accounts ADD COLUMN closed_at timestamptz;
ERROR:  canceling statement due to lock timeout      Time: 1000.387 ms
INSERT INTO accounts ... VALUES (1001, ...);         Time: 652.172 ms   (waited only behind the migration)
```
teller really waits for the migration, but only for a bounded time. The brief lists "A migration that gives up after its retries is not a finding either". auditor's own SELECT never queues behind the migration, because the migration only waits while auditor holds its lock. Once the lock is granted, ADD COLUMN with no default is instant. In an order where auditor commits first the migration succeeds, and the assert returns `t`.

### 09 row-lock-waits-anyway: AGREE

Rules: OK.

Order: claimer BEGIN, claimer FOR UPDATE of id 1, then the migration SET DEFAULT, then worker UPDATE of id 1.
```
 claimer   | relation      | jobs      | RowShareLock        | t       | {}      |
 migration | relation      | jobs      | AccessExclusiveLock | f       | {36281} | claimer
 worker    | relation      | jobs      | RowExclusiveLock    | f       | {36288} | migration
```
SET DEFAULT takes ACCESS EXCLUSIVE, which pg_locks confirms. In the same order **without the migration**, worker still waits, here on claimer's transaction, which is the row lock:
```
 worker    | tuple         | jobs      | ExclusiveLock    | t       | {36309} | claimer
 worker    | transactionid | 221666    | ShareLock        | f       | {36309} | claimer
UPDATE jobs ... WHERE id = 1;   Time: 999.959 ms
```
So worker's queueing behind the migration is "would wait anyway": the row lock is one another app session already holds. The migration can only wait while claimer holds ROW SHARE, and so while row 1 is locked. worker on its own is an autocommit statement and finishes at once. Assert: `t`.

Note: while worker is queued behind the migration, `pg_blocking_pids` shows only the migration. The row-lock wait becomes visible only once the table lock is granted, so a check that reads only pg_blocking_pids at that moment would wrongly call this a queue-stall.

### 10 fk-two-cycles-deadlock: AGREE

Rules: OK. ids 2001 and 2002 are distinct, and customers 1 and 2 exist. Both app transactions succeed after the FK is added (`new_orders = 2`, no errors).

Order: alice and bob each UPDATE customers, then the migration ADD FK NOT VALID, then both INSERT into orders. This run used deadlock_timeout 2s so both cycles could be seen.

Before the INSERTs:
```
 alice     | relation | customers | RowExclusiveLock      | t |               |
 bob       | relation | customers | RowExclusiveLock      | t |               |
 migration | relation | orders    | ShareRowExclusiveLock | t | {36428,36429} | alice,bob
 migration | relation | customers | ShareRowExclusiveLock | f | {36428,36429} | alice,bob
```
After both INSERTs, two cycles are open at the same time, each running through the migration:
```
 alice     | relation | orders    | RowExclusiveLock      | f | {36436}       | migration
 bob       | relation | orders    | RowExclusiveLock      | f | {36436}       | migration
 migration | relation | orders    | ShareRowExclusiveLock | t | {36428,36429} | alice,bob
 migration | relation | customers | ShareRowExclusiveLock | f | {36428,36429} | alice,bob
ERROR:  deadlock detected
DETAIL:  Process 36436 waits for ShareRowExclusiveLock on relation 184974 ...; blocked by process 36428.
Process 36428 waits for RowExclusiveLock on relation 184981 ...; blocked by process 36436.
```
Next, deadlock_timeout was set to 200ms and a real lock_timeout of 300ms. When the INSERTs come before the timeout, the result is `ERROR: deadlock detected` at 201 ms, with the migration as the victim. When they come after it, the result is `ERROR: canceling statement due to lock timeout` at 300 ms, and alice and bob finish. Under the event model both orders exist, so the deadlock order is reachable. lock_timeout makes the SRE hold on orders while waiting a bounded brief hold, which is not held-while-waiting, and the queue wait is not a queue-stall. The only finding is deadlock, and deadlock/deadlock pairs correctly.

### 11 group-rewrite-then-validate: AGREE

Rules: OK. Inserting 1999 keeps the CHECK valid, and both asserts return `t`.

The group ran as one transaction, with a 1 s pause between the two statements so the hold could be seen:
```
 billing   | relation | invoices      | RowExclusiveLock    | f | {36759} | migration
 dashboard | relation | invoices      | AccessShareLock     | f | {36759} | migration
 migration | relation | invoices      | AccessExclusiveLock | t | {}      |
 migration | relation | invoices      | ShareLock           | t | {}      |
ALTER ... TYPE bigint   Time: 40.787 ms    (filenode 185041 -> 185047: rewritten)
ADD CONSTRAINT ... CHECK  Time: 3.338 ms
billing INSERT  Time: 469.932 ms;  dashboard SELECT  Time: 458.094 ms
```
ACCESS EXCLUSIVE is held across the group, including a rewrite. Only one table is involved, so held-while-waiting does not apply and the mechanism is held-across-group, as the brief's precedence requires. The app statements are autocommit, so the migration never queues.

### 12 three-sessions-all-wait-anyway: AGREE

Rules: OK. The same-row UPDATEs and the LOCK TABLE inside BEGIN succeed in every order. Assert: `t`.

**Order A**: patcher holds the row and ROW EXCLUSIVE, then the migration waits, then repricer and freezer.
```
 freezer   | relation | products | ShareRowExclusiveLock | f | {..} | patcher,migration,repricer
 migration | relation | products | AccessExclusiveLock   | f | {..} | patcher
 patcher   | relation | products | RowExclusiveLock      | t | {}   |
 repricer  | relation | products | RowExclusiveLock      | f | {..} | migration
```
The same order without the migration shows both still waiting on patcher:
```
 freezer   | relation      | products | ShareRowExclusiveLock | f | patcher,repricer
 repricer  | transactionid | 221731   | ShareLock             | f | patcher
```
**Order B**: freezer holds SHARE ROW EXCLUSIVE, then the migration waits, then patcher's UPDATE and repricer. Both are blocked by freezer as well as by the migration:
```
 patcher   | relation | products | RowExclusiveLock | f | {..} | freezer,migration
 repricer  | relation | products | RowExclusiveLock | f | {..} | freezer,migration
```
**Order C** (doubt 5): freezer holds, repricer is queued, the migration is queued, patcher is queued, then freezer commits.
```
 migration | relation | products | AccessExclusiveLock | f | freezer,repricer
 patcher   | relation | products | RowExclusiveLock    | f | freezer,migration
 repricer  | relation | products | RowExclusiveLock    | f | freezer
```
On freezer's COMMIT all three ended at the same moment: repricer 930 ms, migration 696 ms and patcher 441 ms, measured from staggered starts. price = 21 shows repricer ran first, then patcher. No wait was left behind the migration alone.

No order was found that would make this a stall. The migration can only wait while patcher holds its lock, while freezer holds its lock, or while repricer itself waits on one of them. Every app statement that can be queued in those states conflicts with an app-held lock, either a table lock or row 10.

### 13 index-build-retry-still-holds: AGREE

Rules: OK. `retry: 2` comes with `lock_timeout: 2s`, and the index is named. id 50001 is new.

To show the build holding its lock, the build and filer's INSERT started 15 ms apart, both inside the container:
```
INSERT 0 1   Time: 15.381 ms      (a plain INSERT is under 1 ms)
CREATE INDEX Time: 33.443 ms
```
Then CREATE INDEX was wrapped in a transaction, only to read pg_locks. picker's `FOR UPDATE` (ROW SHARE) went through, and filer waited:
```
 filer     | relation | tickets | RowExclusiveLock | f | {37384} | migration
 migration | relation | tickets | ShareLock        | t | {}      |
```
In the retry run-out order, picker holds ROW EXCLUSIVE after its UPDATE, and the migration (lock_timeout modelled as 300ms) tries three times:
```
 migration | relation | tickets | ShareLock        | f | {37426} | picker
 picker    | relation | tickets | RowExclusiveLock | t | {}      |
ERROR:  canceling statement due to lock timeout   (x3, 300 ms each)
```
That run-out order is not a finding. The build order is a finding: SHARE is held during a build, and lock_timeout does not bound a hold. With no group and one table, the mechanism is held-lock.

### 14 for-update-blocks-check: AGREE

Rules: OK. Assert: `t`.

Without the migration, booker's UPDATE of id 5 runs in 0.726 ms while holder holds id 3 FOR UPDATE.

With the migration:
```
 booker    | relation | seats | RowExclusiveLock    | f | {37503} | migration
 holder    | relation | seats | RowShareLock        | t | {}      |
 migration | relation | seats | AccessExclusiveLock | f | {37496} | holder
booker UPDATE  Time: 836.363 ms
```
The CHECK ... NOT VALID takes ACCESS EXCLUSIVE and has no lock_timeout. It waits only behind holder's ROW SHARE, which is a read. booker has no conflict of its own. So this is queue-stall, mechanism queue-behind-read.

---

### The points left unclear

1. **08, giving up after retries.** The brief says this directly: "A migration that gives up after its retries is not a finding either". It also says asserts are checked only where the migration completed. psql showed both tries cancelled by lock timeout while auditor was open, and success in the early-commit order. That reading is right.
2. **10, two cycles at once.** With deadlock_timeout at 2s, pg_locks showed both alice and bob waiting on the migration's orders lock while the migration waited on both of them: two cycles open at once. With 200ms, detection runs 200 ms after the migration starts waiting, so how many cycles exist by then depends on how fast the INSERTs come. The answer is unaffected.
3. **10, FK lock order.** Confirmed: `orders ShareRowExclusiveLock granted = t` and `customers ShareRowExclusiveLock granted = f`. The altered table is locked first.
4. **10, lock_timeout versus deadlock.** With lock_timeout at 300ms and deadlock_timeout at 200ms, INSERTs issued before the timeout gave `deadlock detected` at 201 ms. INSERTs issued after the timeout gave `lock timeout` at 300 ms and no deadlock. Both outcomes occur, so the deadlock order exists under the event model.
5. **12, short-lived grant.** Order C was reproduced (pg_locks above). When freezer commits, repricer, the migration and patcher all finish within the same instant, and nothing is left waiting on the migration alone. That assumption holds.
6. **09, queue jumping.** With claimer holding ROW SHARE and the migration queued for ACCESS EXCLUSIVE, claimer's own `UPDATE jobs ... WHERE id = 1` was granted at once: `Time: 0.296 ms`, with claimer's `RowExclusiveLock granted = t` while the migration was still `f`. PostgreSQL lets a session that already holds a lock conflicting with the waiter jump the queue. Keeping that UPDATE would not have queued it, and removing it changed nothing.
7. **50000 rows.** Measured times were rewrite 40.8 ms (case 11), validating CHECK 3.3 ms (case 11), and CREATE INDEX 33.4 ms (case 13). Case 11's finding rests on the group, so the short CHECK does not matter. Case 13's finding depends on the tool catching a build of about 33 ms as long. That is correct under the definitions, but it is a measurement risk for the tool, not a fault in the answer.
