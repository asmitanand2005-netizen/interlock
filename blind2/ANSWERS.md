# Answers

The expected answer for each case, written with the cases and committed before Interlock ran on them. Cases 01 to 07 and 08 to 14 were written in two halves from the same brief.

## Cases 01 to 07

| file | expected | expect_finding | mechanism | reason |
|---|---|---|---|---|
| 01_fk_notvalid_validate_grouped.yaml | stall | held-lock | held-across-group | ADD FK NOT VALID (SHARE ROW EXCLUSIVE on orders) and VALIDATE (scan) in one group; INSERT into the referencing table orders waits through the scan. |
| 02_fk_referenced_timeout_retry.yaml | safe | - | - | ADD FK NOT VALID queues for SHARE ROW EXCLUSIVE on referenced customers behind an open UPDATE; another UPDATE of customers queues behind it, but lock_timeout + retry bound the wait. |
| 03_savepoint_share_lock_rolled_back.yaml | safe | - | - | INSERT queued behind ADD COLUMN would wait anyway for the app's SHARE lock; ROLLBACK TO SAVEPOINT releases that lock, the migration's instant lock follows. |
| 04_cic_waits_for_writer_timeout.yaml | safe | - | - | CIC holds SHARE UPDATE EXCLUSIVE while waiting for an open writer; ANALYZE waits for it, but lock_timeout bounds that wait. |
| 05_partitioned_index_build.yaml | stall | held-lock | held-lock | Non-concurrent CREATE INDEX on a partitioned table holds SHARE during the build; INSERT into the parent waits. |
| 06_row_lock_waiters_three_sessions.yaml | safe | - | - | ADD COLUMN queues behind an open UPDATE of ticket 1; the two app statements queued behind it both target ticket 1 and would wait for its row lock anyway. |
| 07_set_default_behind_for_update.yaml | stall | queue-stall | queue-behind-read | SET DEFAULT (ACCESS EXCLUSIVE) queues behind an open SELECT ... FOR UPDATE (ROW SHARE); an UPDATE of a different row queues behind the migration. |

### Points left unclear, and what was assumed

- 04: whether `lock_timeout` bounds CREATE INDEX CONCURRENTLY's wait for other transactions. The docs do not say so explicitly; the answer follows the brief, which says such a wait is not a finding when `lock_timeout` is set. `retry` is left out, because a timed-out CIC leaves an invalid index behind (sql-createindex.html), and the docs do not say whether a retry would clean it up first.
- 04: ANALYZE as an app statement. Taken to be allowed because PostgreSQL accepts ANALYZE inside a transaction block (only VACUUM is refused). It is the realistic app-side statement that conflicts with SHARE UPDATE EXCLUSIVE.
- 07: sql-altertable.html gives no lock level for SET DEFAULT. Assumed: the page's default, ACCESS EXCLUSIVE.
- 05: the docs say a standard index build "locks out writes" and that SHARE is taken by CREATE INDEX. They do not spell out the per-partition locks for a partitioned table. The INSERT conflicts with SHARE on the parent either way.
- 03 and 06: after the app's blocking lock is released, the queued app statement waits briefly for the migration's instant ACCESS EXCLUSIVE. Taken as the brief's "instant lock" exclusion, not a finding. Before the release, the brief's "would wait anyway" rule covers it (a table lock in 03, a row lock in 06).
- 02: Assumed: while the migration waits on customers it may hold SHARE ROW EXCLUSIVE on orders (lock order is not documented). No app statement touches orders, so the answer does not depend on it.
- 01: ADD FOREIGN KEY takes SHARE ROW EXCLUSIVE, not ACCESS EXCLUSIVE, on the referencing table (sql-altertable.html). So no session reads orders, and the answer rests on the INSERT alone.
- Deadlock workloads: none in 01 to 07. A deadlock involving the migration seems to need an app statement waiting on a lock the migration holds while it waits, which would also match held-while-waiting. The brief does not say which finding takes priority, so a deadlock case should state its assumption.


## Cases 08 to 14

| file | expected | expect_finding | mechanism | reason |
|---|---|---|---|---|
| 08_retry_runs_out_behind_reader.yaml | safe | | | teller INSERT queues behind the ADD COLUMN, which is waiting on auditor's ACCESS SHARE, but lock_timeout bounds the wait. With retry 1 both tries can time out, and giving up is not a finding. |
| 09_row_lock_waits_anyway.yaml | safe | | | worker UPDATE of id 1 queues behind the SET DEFAULT, but it would wait anyway for claimer's FOR UPDATE row lock. That lock is held every time the migration can be waiting. |
| 10_fk_two_cycles_deadlock.yaml | stall | deadlock | deadlock | The NOT VALID FK holds SHARE ROW EXCLUSIVE on orders and waits on customers behind alice and bob. Both then INSERT into orders, which closes two cycles through the migration: 40P01. The large lock_timeout keeps the hold and the queue wait from being findings. |
| 11_group_rewrite_then_validate.yaml | stall | held-lock | held-across-group | The group holds ACCESS EXCLUSIVE through the int-to-bigint rewrite and then the validating CHECK scan. The app INSERT and SELECT wait. |
| 12_three_sessions_all_wait_anyway.yaml | safe | | | Three app sessions. Any app statement that queues behind the DROP NOT NULL would wait anyway, either for patcher's row 10 and ROW EXCLUSIVE or for freezer's SHARE ROW EXCLUSIVE. |
| 13_index_build_retry_still_holds.yaml | stall | held-lock | held-lock | A plain CREATE INDEX holds SHARE during the build, and filer's INSERT waits. lock_timeout with retry 2 does not bound the hold. In other orders the retries run out behind picker's UPDATE. |
| 14_for_update_blocks_check.yaml | stall | queue-stall | queue-behind-read | The CHECK NOT VALID (ACCESS EXCLUSIVE, no lock_timeout) waits behind holder's FOR UPDATE (ROW SHARE). booker's UPDATE of another row then queues behind it with no conflict of its own. |

Safe cases where an app statement really waits for the migration: 08, 09, 12. Stall cases: 10, 11, 13, 14, each with a different mechanism.

Categories covered: retry where the retries can run out (08, 13). Two cycles closing at once (10). Three app sessions (12). A group holding a rewrite and a scan (11). Row-level locks next to table locks (09, 12, 13, 14).

### Points left unclear, and what was assumed

1. **08, migration that gives up.** The brief says "a migration that gives up after its retries is not a finding". It also says "a safe workload whose migration fails is not safe". The second rule is taken to mean a statement error, such as a constraint violation, and not running out of lock_timeout retries. In other orders, where auditor commits early enough, 08's migration completes.
2. **10, "two cycles closing at once".** Read as two deadlock cycles that exist at the same time, both through the migration (migration and alice, migration and bob). The case does not build two cycles that close on the very same lock request. Getting that would need a group (which adds a held-across-group finding) or more statements than the size limit allows. If PostgreSQL detects the first cycle before bob's INSERT runs, only one cycle forms, but the answer (deadlock) does not change.
3. **10, lock order of ADD FOREIGN KEY.** The docs say ADD FOREIGN KEY takes SHARE ROW EXCLUSIVE on the referenced table "in addition to" the altered table. They do not say which table it locks first. Assumed: the altered table (orders) is locked first, since ALTER TABLE opens it before doing anything else. If customers were locked first, no deadlock would form, and 10 would be safe.
4. **10, lock_timeout and the deadlock.** The tool can fire lock_timeout at any moment the migration waits. Assumed: some orders let deadlock detection (deadlock_timeout, 1s by default) happen before the timeout fires. A deadlock with the migration in the cycle is a finding even with lock_timeout set. lock_timeout is there only to stop the held-while-waiting and queue-stall findings.
5. **Short-lived grants (12).** Take the order: freezer holds its lock, repricer is queued, then the migration, then patcher's UPDATE. When freezer commits, repricer is granted and finishes at once, and for that instant patcher waits only behind the migration. Assumed: the tool judges waits at its statement steps, so a grant that ends right away is not a queue-stall.
6. **Queue jumping.** An in-transaction UPDATE was left out of 09's claimer after its FOR UPDATE. Whether that UPDATE would queue behind the waiting migration depends on PostgreSQL's lock-queue ordering, and the docs do not describe that.
7. **hold: long on small tables.** 11 and 13 use 50000 rows so the rewrite, scan and build can be measured as long. Assumed: that size is enough for the tool.
