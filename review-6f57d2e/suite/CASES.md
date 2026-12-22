# Valid cases (frozen)

20 cases: 10 safe, 10 unsafe. File and `name:` are neutral; the answer is only in the `expect` keys.

Evidence for each case is in `evidence/bNN/`:

- `demo.steps`, `demo.out`: one statement order played in plain `psql` (driver `evidence/psqldemo.py`), with `pg_locks` and `pg_blocking_pids`. Long statements run on enlarged tables, as deployed, so the waits are real durations.
- `holds.out`: each migration statement run alone (`evidence/holds.py`): locks taken, rows scanned, files rewritten, against the declared `hold`.
- `orders.out`: every order of steps, with no preemption bound, played on PostgreSQL 16.16 by the designer's own script (`evidence/orders.py`), each on a fresh copy. It also checks that every app statement succeeds (apart from failures the format allows), that the migration completes, and the `assert` queries. For the unsafe cases it shows which findings any order can give.
- `evidence/lint.out`: every file against each rule of WORKLOAD.md.

Safe cases mean: no order lets an app statement wait for the migration, except a queue that `lock_timeout` ends (b10). Doc references are to the PostgreSQL 16.16 SGML sources in `given/pgdocs`.

## b01. Replace a trigger function and its trigger while a writer transaction is open

- Files: valid/b01.yaml
- Verdict: **safe**
- Finding: none expected
- What is under test: A migration that waits with no lock_timeout, but whose queued mode (SHARE ROW EXCLUSIVE) does not conflict with the statements that arrive behind it.
- Documentation:
  - mvcc.sgml, "Table-Level Locks": CREATE TRIGGER acquires SHARE ROW EXCLUSIVE; conflict table: that mode does not conflict with ACCESS SHARE or ROW SHARE; "a transaction never conflicts with itself" paragraph
  - func.sgml, pg_blocking_pids: a waiter ahead in the queue blocks only if its request conflicts
  - ref/create_trigger.sgml, synopsis (OR REPLACE)
- Safety argument: CREATE OR REPLACE FUNCTION takes no lock on a user table (holds.out). CREATE OR REPLACE TRIGGER requests SHARE ROW EXCLUSIVE on orders and really waits while checkout is open. Statements that can arrive then: report (ACCESS SHARE) and picker (ROW SHARE) do not conflict with the waiting request; the second INSERT of checkout needs ROW EXCLUSIVE, which that transaction already holds. order_events is locked only by checkout. When the migration does get the lock it is brief (no scan, no new file) and commits at once. So no app statement ever waits for the migration in any order. Waiting by the migration is bounded by checkout's COMMIT.
- Evidence: `evidence/b01/`. 840 schedules, all orders, COMPLETE; by preemptions {0: 24, 1: 144, 2: 324, 3: 294, 4: 54}; 189s; template database 8.4 MB. App waits for the migration seen in any order: none.
- Strength: Documentation plus every order played (840).
- Confidence: high
- Open ambiguities: None in the verdict. The picker row (id 7) is not touched by checkout, so there is no row wait either.

## b02. ADD COLUMN on an audit table that the app writes only through a trigger

- Files: valid/b02.yaml
- Verdict: **stall**
- Finding: `queue-stall`; mechanism: `queue-behind-read`
- What is under test: Indirect blocking: the stalled statement names only orders; its trigger function needs the table the migration is queued on.
- Documentation:
  - mvcc.sgml, "Table-Level Locks": SELECT takes ACCESS SHARE until transaction end; INSERT takes ROW EXCLUSIVE
  - ref/alter_table.sgml, Description: ACCESS EXCLUSIVE unless noted; ADD COLUMN notes no exception
  - func.sgml, pg_blocking_pids: soft block (waiting ahead in the queue)
  - mvcc.sgml, "Deadlocks", last paragraph: waits are indefinite
- Ordering that stalls: auditor BEGIN; auditor SELECT count(*) FROM order_audit; migration ALTER TABLE order_audit ADD COLUMN (waits for auditor); checkout INSERT INTO orders (its trigger inserts into order_audit and queues behind the migration). It lasts until auditor commits; there is no lock_timeout. In demo.out the wait is ended by cancelling the migration, and checkout then finishes with auditor still open.
- Evidence: `evidence/b02/`. 20 schedules, all orders, COMPLETE; by preemptions {0: 6, 1: 12, 2: 2}; 4s; template database 8.4 MB. App waits for the migration seen in any order: queue-stall / queue-behind-read.
- Strength: Demonstrated.
- Confidence: high
- Open ambiguities: None.

## b03. REINDEX INDEX with an app that only reads

- Files: valid/b03.yaml
- Verdict: **stall**
- Finding: `held-lock`; mechanism: `held-lock`
- What is under test: A long statement whose table lock (SHARE) allows reads, but whose ACCESS EXCLUSIVE lock on one index blocks every newly planned query on the table.
- Documentation:
  - ref/reindex.sgml, Notes: "locks out writes but not reads of the index's parent table", then the paragraph on ACCESS EXCLUSIVE on the index and the planner taking ACCESS SHARE on every index
- Ordering that stalls: migration REINDEX INDEX items_price runs; detail SELECT ... WHERE id = 42 (which would use the primary key) waits for items_price for the rest of the build; listing the same. demo.out: 4 million rows, autocommit, waits of about 1.8 to 2 s with nothing holding the statement open.
- Evidence: `evidence/b03/`. 12 schedules, all orders, COMPLETE; by preemptions {0: 6, 1: 6}; 2s; template database 8.3 MB. App waits for the migration seen in any order: held-lock / held-lock.
- Strength: Demonstrated.
- Confidence: high
- Open ambiguities: The app statements must be planned while the lock is held. A client that has a cached plan not using the index would not wait (reindex.sgml says so); each app statement here runs once, so there is no cached plan. The locked object is an index, not a table: a tool that looks only at locks on tables would miss it.

## b04. CREATE INDEX CONCURRENTLY with an open writer and a REPEATABLE READ report

- Files: valid/b04.yaml
- Verdict: **safe**
- Finding: none expected
- What is under test: A migration that waits twice for app transactions (on virtual transaction IDs), while its SHARE UPDATE EXCLUSIVE lock lets all reads and writes through.
- Documentation:
  - ref/create_index.sgml, "Building Indexes Concurrently": waits for transactions that modified the table, then for older snapshots; allows normal operations
  - mvcc.sgml, "Table-Level Locks": SHARE UPDATE EXCLUSIVE and its conflicts
  - system-views.sgml, pg_locks: waiting for a transaction by locking its virtual ID
  - mvcc.sgml, "Repeatable Read Isolation Level": one snapshot per transaction
- Safety argument: The only lock on shipments is SHARE UPDATE EXCLUSIVE, which conflicts with neither ACCESS SHARE nor ROW EXCLUSIVE, held or requested. The other waits are for virtual transaction IDs, which no app statement asks for. No app session takes a mode that conflicts (no ANALYZE, LOCK or DDL), so no app statement can wait for the migration and there can be no cycle. The app sessions never wait for each other: they touch different rows. The migration ends once intake and report have ended.
- Evidence: `evidence/b04/`. 2520 schedules, all orders, COMPLETE; by preemptions {0: 24, 1: 180, 2: 600, 3: 870, 4: 660, 5: 186}; 538s; template database 8.3 MB. App waits for the migration seen in any order: none.
- Strength: Documentation plus every order played.
- Confidence: high
- Open ambiguities: The migration waits as long as the app transactions stay open. That delays only the migration.

## b05. ADD FOREIGN KEY ... NOT VALID while the referenced table is busy

- Files: valid/b05.yaml
- Verdict: **stall**
- Finding: `held-lock`; mechanism: `held-while-waiting`
- What is under test: One brief statement needs locks on two tables: it holds the first while it waits for the second, so a session on the first table stalls because of a session on the second.
- Documentation:
  - ref/alter_table.sgml, ADD table_constraint: ADD FOREIGN KEY takes SHARE ROW EXCLUSIVE on both tables
  - mvcc.sgml, "Table-Level Locks": SHARE ROW EXCLUSIVE conflicts with ROW EXCLUSIVE; locks are kept to transaction end
- Ordering that stalls: billing BEGIN; billing UPDATE customers; migration ALTER TABLE orders ADD FOREIGN KEY (gets orders, waits for customers); checkout INSERT INTO orders (waits for the migration). It lasts until billing commits.
- Evidence: `evidence/b05/`. 20 schedules, all orders, COMPLETE; by preemptions {0: 6, 1: 12, 2: 2}; 4s; template database 8.2 MB. App waits for the migration seen in any order: held-lock / held-while-waiting.
- Strength: Demonstrated.
- Confidence: high
- Open ambiguities: The documentation gives the two locks but not their order; that orders is locked first was observed (demo.out).

## b06. ADD COLUMN with sessions whose statement on the table always fails

- Files: valid/b06.yaml
- Verdict: **safe**
- Finding: none expected
- What is under test: App errors: a failed INSERT releases its locks, both when it aborts the transaction (before ROLLBACK is sent) and when a PL/pgSQL exception block catches it in a transaction that stays open.
- Documentation:
  - mvcc.sgml, "Table-Level Locks", last paragraph before the conflict table: rollback to a savepoint, and an error escape from a PL/pgSQL exception block, release the locks taken since
- Safety argument: coupons is touched by importer (INSERT that always violates the primary key), sync (the same inside an exception block) and shop (autocommit read). By the paragraph cited, sync holds nothing on coupons once its DO block has returned. When importer's INSERT fails, its whole transaction is aborted and pg_locks shows no lock left while it still waits for ROLLBACK (demo.out). So between steps nobody holds a lock on coupons, the migration never waits, and its brief ACCESS EXCLUSIVE lock is gone when it returns. Both keys exist from setup, so the inserts fail in every order.
- Evidence: `evidence/b06/`. 2520 schedules, all orders, COMPLETE; by preemptions {0: 24, 1: 180, 2: 600, 3: 870, 4: 660, 5: 186}; 558s; template database 8.0 MB. App waits for the migration seen in any order: none.
- Strength: Documentation plus every order played.
- Confidence: high
- Open ambiguities: That a top-level error releases locks at once is consistent with the cited principle but is not spelled out for the time before ROLLBACK is sent; it rests on the check in demo.out. The format accepts the failing INSERT: a duplicate key, rolled back as the next statement.

## b07. ADD COLUMN on a partitioned table against a transaction that reads a partition, then the parent

- Files: valid/b07.yaml
- Verdict: **stall**
- Finding: `deadlock`; mechanism: `deadlock`
- What is under test: Lock-order inversion inside one ALTER TABLE: it locks the parent, then recurses to the partitions, while the app goes from partition to parent.
- Documentation:
  - mvcc.sgml, "Deadlocks"
  - ref/alter_table.sgml, Description and Parameters (name): ACCESS EXCLUSIVE; descendant tables are altered too when ONLY is absent
- Ordering that stalls: rollup BEGIN; rollup SELECT FROM events_2026_01; migration ALTER TABLE events ADD COLUMN (holds events, waits for events_2026_01); rollup SELECT FROM events (waits for the migration). PostgreSQL reports "deadlock detected" after deadlock_timeout. In demo.out the migration was the victim.
- Evidence: `evidence/b07/`. 5 schedules, all orders, COMPLETE; by preemptions {0: 2, 1: 3}; 1s; template database 8.1 MB. App waits for the migration seen in any order: deadlock / deadlock.
- Strength: Demonstrated.
- Confidence: high
- Open ambiguities: Which side PostgreSQL aborts is not fixed (mvcc.sgml says so). Before the check fires, the state also looks like held-while-waiting; deadlock is expected because the wait is a cycle, and only one app session exists, so every stall here is this cycle.

## b08. Two long VALIDATE CONSTRAINT statements in one transaction under full write traffic

- Files: valid/b08.yaml
- Verdict: **safe**
- Finding: none expected
- What is under test: Long hold and grouped hold together, yet harmless: SHARE UPDATE EXCLUSIVE (and ROW SHARE on the referenced table) conflicts with no reader or writer.
- Documentation:
  - ref/alter_table.sgml, VALIDATE CONSTRAINT, and Notes: validation takes SHARE UPDATE EXCLUSIVE, plus ROW SHARE on the referenced table, and need not lock out updates
  - mvcc.sgml, conflict table
- Safety argument: The group holds SHARE UPDATE EXCLUSIVE on orders and payments and ROW SHARE on customers until COMMIT. The app uses INSERT, UPDATE and DELETE (ROW EXCLUSIVE) and foreign-key checks (ROW SHARE); none conflicts. The migration never waits either, for the same reason. Validation takes no row locks, so the UPDATE and the DELETE on customers are free. Customer 450 has no orders, so the DELETE succeeds in every order. demo.out shows all app statements finishing in milliseconds during the scans of enlarged tables.
- Evidence: `evidence/b08/`. 2520 schedules, all orders, COMPLETE; by preemptions {0: 24, 1: 180, 2: 600, 3: 870, 4: 660, 5: 186}; 512s; template database 8.9 MB. App waits for the migration seen in any order: none.
- Strength: Documentation plus every order played.
- Confidence: high
- Open ambiguities: None.

## b09. Column type change that rewrites the table, with lock_timeout and retries

- Files: valid/b09.yaml
- Verdict: **stall**
- Finding: `held-lock`; mechanism: `held-lock`
- What is under test: lock_timeout bounds the wait for the lock, not the time it is held: the rewrite blocks readers after the lock is granted.
- Documentation:
  - config.sgml, lock_timeout: applies while waiting for a lock
  - ref/alter_table.sgml, Notes: changing a column type rewrites the table and its indexes
  - WORKLOAD.md, last paragraph: a lock held during a long statement is a finding with or without lock_timeout
- Ordering that stalls: migration ALTER TABLE ledger ALTER COLUMN amount TYPE bigint (granted at once, rewriting); poster UPDATE or report SELECT waits until the rewrite ends. demo.out: 4 million rows, lock_timeout 1.5 s set, waits of 3 to 4 s.
- Evidence: `evidence/b09/`. 88 schedules, all orders, COMPLETE; by preemptions {0: 6, 1: 40, 2: 36, 3: 6}; 16s; template database 8.2 MB. App waits for the migration seen in any order: bounded queue (lock_timeout) / queue-behind-read, held-lock / held-lock.
- Strength: Demonstrated.
- Confidence: high
- Open ambiguities: Orders with report open first also make a queue behind the migration, but lock_timeout ends it, so the only finding is the held lock.

## b10. Constraint added in two steps from a deployed script with lock_timeout

- Files: valid/b10.yaml, valid/b10.sql
- Verdict: **safe**
- Finding: none expected
- What is under test: The queue really forms behind the waiting ADD CONSTRAINT and lock_timeout ends it; the long VALIDATE then holds only a weak lock. Uses the file: form with retry.
- Documentation:
  - config.sgml, lock_timeout
  - ref/alter_table.sgml, ADD table_constraint (NOT VALID skips the scan) and Notes (two-step pattern)
  - WORKLOAD.md: "A queue wait that lock_timeout ends is safe"; retry: giving up is safe
- Safety argument: Statement 1 needs ACCESS EXCLUSIVE and waits behind report; intake queues behind it until the timeout cancels the migration, so that wait is bounded by 750 ms for each try (demo.out: intake released after 348 ms). When granted, it is brief because NOT VALID skips the scan. Statement 2 scans under SHARE UPDATE EXCLUSIVE, which conflicts with neither report nor intake. The two statements are separate transactions, so the ACCESS EXCLUSIVE lock is not carried into the scan. After three timeouts the migration gives up, which WORKLOAD.md calls safe.
- Evidence: `evidence/b10/`. 176 schedules, all orders, COMPLETE; by preemptions {0: 6, 1: 45, 2: 64, 3: 43, 4: 18}; 27s; template database 8.3 MB. App waits for the migration seen in any order: bounded queue (lock_timeout) / queue-behind-read.
- Strength: Documentation plus every order played. The bound is a time (lock_timeout), but the verdict does not depend on table size or on a race.
- Confidence: high
- Open ambiguities: Safe rests on the format's rule that a wait ended by lock_timeout is not a stall, not on there being no wait. The script starts with a comment line; the documents do not mention comments.

## b11. CREATE INDEX CONCURRENTLY against a REPEATABLE READ transaction that then locks the table

- Files: valid/b11.yaml
- Verdict: **stall**
- Finding: `deadlock`; mechanism: `deadlock`
- What is under test: Isolation level: the index build waits for the old snapshot of a transaction that itself needs a lock the build holds. At READ COMMITTED the same order does not wait.
- Documentation:
  - ref/create_index.sgml, "Building Indexes Concurrently": waits for snapshots older than the second scan; a deadlock is a possible failure
  - mvcc.sgml, "Repeatable Read Isolation Level" and "Deadlocks"
  - mvcc.sgml, conflict table: SHARE conflicts with SHARE UPDATE EXCLUSIVE
  - ref/lock.sgml, Description
- Ordering that stalls: reconcile BEGIN ISOLATION LEVEL REPEATABLE READ; reconcile SELECT sum(qty) FROM stock (snapshot kept); migration CREATE INDEX CONCURRENTLY (holds SHARE UPDATE EXCLUSIVE, waits for reconcile's virtual transaction ID); reconcile LOCK TABLE stock IN SHARE MODE (waits for the migration). demo.out: "deadlock detected", migration aborted.
- Evidence: `evidence/b11/`. 6 schedules, all orders, COMPLETE; by preemptions {0: 2, 1: 4}; 1s; template database 8.3 MB. App waits for the migration seen in any order: deadlock / deadlock.
- Strength: Demonstrated, with a READ COMMITTED contrast run.
- Confidence: medium-high
- Open ambiguities: One edge of the cycle is a virtualxid wait, not a table lock. A tool that builds its graph from table locks only could call this held-lock / held-while-waiting. The victim is not fixed.

## b12. Totals staged in a temporary table and loaded into a table the app only reads

- Files: valid/b12.yaml
- Verdict: **safe**
- Finding: none expected
- What is under test: Three long statements, but on the busy table only ACCESS SHARE is taken; the strong locks are on objects private to the migration's session.
- Documentation:
  - mvcc.sgml, "Table-Level Locks": a read takes ACCESS SHARE; INSERT takes ROW EXCLUSIVE; conflict table
  - ref/create_table.sgml, TEMPORARY: private to the session, and its indexes are temporary too
- Safety argument: CREATE TEMPORARY TABLE AS holds ACCESS SHARE on orders, which conflicts only with ACCESS EXCLUSIVE, and no app statement asks for that. The SHARE lock of CREATE UNIQUE INDEX is on the temporary table, which no other session can use. The INSERT holds ROW EXCLUSIVE on customer_totals, which dashboard's read does not conflict with. No app session writes customer_totals, so there is no key conflict. The migration never waits.
- Evidence: `evidence/b12/`. 2310 schedules, all orders, COMPLETE; by preemptions {0: 6, 1: 48, 2: 206, 3: 450, 4: 645, 5: 560, 6: 300, 7: 90, 8: 5}; 559s; template database 8.3 MB. App waits for the migration seen in any order: none.
- Strength: Documentation plus every order played.
- Confidence: high
- Open ambiguities: No waiting happens at all. This control tests that a long statement or a strong lock on a private object is not reported.

## b13. Brief ADD COLUMN in one transaction with an index build on another table

- Files: valid/b13.yaml
- Verdict: **stall**
- Finding: `held-lock`; mechanism: `held-across-group`
- What is under test: Grouping: the brief statement's ACCESS EXCLUSIVE lock is kept for the length of an unrelated long statement.
- Documentation:
  - mvcc.sgml, "Table-Level Locks": a lock is held until the end of the transaction
  - ref/alter_table.sgml, Description: ACCESS EXCLUSIVE
  - ref/create_index.sgml, "Building Indexes Concurrently": build time
- Ordering that stalls: migration BEGIN; ALTER TABLE orders ADD COLUMN; CREATE INDEX on orders_archive (long); lookup SELECT FROM orders and checkout INSERT INTO orders wait until COMMIT. Neither uses orders_archive. demo.out: waits of about 1.8 and 2.2 s with 5 million archive rows.
- Evidence: `evidence/b13/`. 20 schedules, all orders, COMPLETE; by preemptions {0: 6, 1: 12, 2: 2}; 4s; template database 8.2 MB. App waits for the migration seen in any order: held-lock / held-across-group.
- Strength: Demonstrated.
- Confidence: high
- Open ambiguities: While statement 2 runs, the lock is held both across the group and during a long statement. The table in WORKLOAD.md gives held-across-group, because the statement that took the lock is not the long one.

## b14. ADD COLUMN waiting behind a transaction that keeps upgrading its own lock

- Files: valid/b14.yaml
- Verdict: **safe**
- Finding: none expected
- What is under test: Lock upgrade past a waiter: a session that already holds a lock blocking the waiting migration is granted a stronger mode at once instead of queueing behind it.
- Documentation:
  - mvcc.sgml, "Table-Level Locks": locks are kept to transaction end, and a transaction never conflicts with itself
  - mvcc.sgml, "Deadlocks": first lock should be the strongest one needed (the advice this case tests)
  - func.sgml, pg_blocking_pids: definition of a soft block
- Safety argument: Only transfer uses wallets, so only transfer could be stalled there. Its locks (ACCESS SHARE, ROW SHARE, ROW EXCLUSIVE) meet no granted conflicting lock, because the migration holds nothing while it waits. The one question is whether the later requests queue behind the migration's ACCESS EXCLUSIVE request; if they did, it would be a deadlock. On 16.16 they are granted at once (demo.out: 7 ms and 1 ms with the migration waiting). logger uses another table. When the migration gets the lock it is brief. The migration's wait is bounded by transfer's COMMIT.
- Evidence: `evidence/b14/`. 42 schedules, all orders, COMPLETE; by preemptions {0: 6, 1: 24, 2: 12}; 8s; template database 8.0 MB. App waits for the migration seen in any order: none.
- Strength: Weaker: the key step is observed on 16.16, not documented. Every order played (42), no app wait.
- Confidence: medium-high
- Open ambiguities: The documentation given does not say that a holder may pass a waiter it blocks; read literally, the soft-block text could suggest a deadlock. The verdict rests on observed behaviour. No timing or table size is involved.

## b15. DROP TABLE of an unused table that has a foreign key

- Files: valid/b15.yaml
- Verdict: **stall**
- Finding: `queue-stall`; mechanism: `queue-behind-write`
- What is under test: Hidden relation: dropping the referencing table also needs ACCESS EXCLUSIVE on the referenced table, which is the busy one.
- Documentation:
  - mvcc.sgml, "Table-Level Locks": DROP TABLE takes ACCESS EXCLUSIVE
  - ref/drop_table.sgml, Description: drops the table's constraints and triggers
  - func.sgml, pg_blocking_pids: soft block
- Ordering that stalls: profile BEGIN; profile UPDATE customers; migration DROP TABLE old_invoices (holds old_invoices, waits for customers); login SELECT FROM customers (queues behind the migration). It lasts until profile commits. Cancelling the migration releases login.
- Evidence: `evidence/b15/`. 20 schedules, all orders, COMPLETE; by preemptions {0: 6, 1: 12, 2: 2}; 4s; template database 8.1 MB. App waits for the migration seen in any order: queue-stall / queue-behind-write.
- Strength: Demonstrated.
- Confidence: high
- Open ambiguities: The lock on the referenced table is not in the documentation given; it was observed (holds.out, demo.out). The migration also holds a lock on old_invoices, but no app statement wants that table, so this is not held-while-waiting.

## b16. DETACH PARTITION ... CONCURRENTLY under an open report and live inserts

- Files: valid/b16.yaml
- Verdict: **safe**
- Finding: none expected
- What is under test: A migration that waits for all users of the parent between its two internal transactions without holding a lock they need.
- Documentation:
  - ref/alter_table.sgml, DETACH PARTITION: CONCURRENTLY uses two transactions; locks of each; waits in between
  - mvcc.sgml, conflict table
  - system-views.sgml, pg_locks: virtual transaction ID waits
- Safety argument: Transaction 1 takes SHARE UPDATE EXCLUSIVE on parent and partition, which conflicts with no app statement here. It then waits for transactions using the parent, on their virtual transaction IDs. Transaction 2 takes ACCESS EXCLUSIVE on metrics_2025 only. By then every earlier user of the parent has ended, later READ COMMITTED statements no longer include the partition, and no app statement names it. So no app statement waits. ingest writes a 2026 row, which has a partition in every order.
- Evidence: `evidence/b16/`. 210 schedules, all orders, COMPLETE; by preemptions {0: 24, 1: 108, 2: 72, 3: 6}; 42s; template database 8.1 MB. App waits for the migration seen in any order: none.
- Strength: Documentation plus every order played (210).
- Confidence: medium-high
- Open ambiguities: The documentation does not state that later queries skip a partition marked as being detached; that rests on the check. A tool that does not treat DETACH ... CONCURRENTLY like CREATE INDEX CONCURRENTLY may refuse it or run it in a transaction block, which is an error, not a wrong verdict.

## b17. Single-statement backfill of every row

- Files: valid/b17.yaml
- Verdict: **stall**
- Finding: `held-lock`; mechanism: `held-lock`
- What is under test: Row locks, not table locks: ROW EXCLUSIVE is compatible with the app, but the app's UPDATE of any backfilled row waits for the migration's transaction.
- Documentation:
  - mvcc.sgml, "Row-Level Locks": they block writers to the same row until transaction end
  - mvcc.sgml, conflict table: ROW EXCLUSIVE does not conflict with itself
  - system-views.sgml, pg_locks: waiting on another transaction's ID
- Ordering that stalls: migration UPDATE accounts SET email_lower ... (all rows, long); profile UPDATE accounts ... WHERE id = 77 waits on the migration's transaction ID until it ends. signup (new row) and login (read) go on. demo.out shows the wait on the enlarged table.
- Evidence: `evidence/b17/`. 60 schedules, all orders, COMPLETE; by preemptions {0: 24, 1: 36}; 12s; template database 8.2 MB. App waits for the migration seen in any order: held-lock / held-lock.
- Strength: Demonstrated.
- Confidence: medium-high
- Open ambiguities: The format says "The migration holds a lock an app statement waits for" and names the mechanisms in terms of tables. A row lock appears in pg_locks as a transactionid wait, and the documents do not say how that is labelled. The stall is certain; the label held-lock / held-lock is the only one that fits, but it is an interpretation. The migration is also data, not schema, change.

## b18. Plain CREATE INDEX on a lookup table referenced by foreign keys

- Files: valid/b18.yaml
- Verdict: **safe**
- Finding: none expected
- What is under test: A long SHARE lock on a table the app reads, row-locks (FOR SHARE) and checks foreign keys against, but never writes: ROW SHARE is compatible with SHARE.
- Documentation:
  - ref/create_index.sgml, "Building Indexes Concurrently": other transactions can still read
  - mvcc.sgml, conflict table: SHARE against ACCESS SHARE and ROW SHARE
  - mvcc.sgml, "Table-Level Locks", ROW SHARE: taken by SELECT FOR SHARE / FOR KEY SHARE
- Safety argument: The migration holds SHARE on countries for the whole build. The app's locks there are ACCESS SHARE (picker) and ROW SHARE (FOR SHARE, and the key checks for the INSERT and UPDATE on addresses). Neither conflicts with SHARE in either direction, so neither side waits. No app statement writes countries. The build takes no lock on addresses.
- Evidence: `evidence/b18/`. 840 schedules, all orders, COMPLETE; by preemptions {0: 24, 1: 144, 2: 324, 3: 294, 4: 54}; 176s; template database 8.4 MB. App waits for the migration seen in any order: none.
- Strength: Documentation plus every order played (840).
- Confidence: high
- Open ambiguities: That a foreign-key check takes ROW SHARE on the referenced table is observed (b08 demo.out, checkout on customers), not stated in the pages cited.

## b19. ATTACH PARTITION to a table that has a default partition

- Files: valid/b19.yaml
- Verdict: **stall**
- Finding: `held-lock`; mechanism: `held-lock`
- What is under test: A long scan under ACCESS EXCLUSIVE on a sibling the migration never names: the default partition. The parent's own lock is weak, and queries pruned to other partitions go on.
- Documentation:
  - ref/alter_table.sgml, ATTACH PARTITION: default partition is scanned; SHARE UPDATE EXCLUSIVE on the parent, ACCESS EXCLUSIVE on the default partition
  - ddl.sgml, "Partition Maintenance": that scan runs under ACCESS EXCLUSIVE
- Ordering that stalls: migration ALTER TABLE readings ATTACH PARTITION readings_2026 (scans readings_rest under ACCESS EXCLUSIVE); ingest INSERT of a 2027 row, routed to readings_rest, waits until the scan ends. history, pruned to 2025, goes on. demo.out: 12 million rows, a wait of about 1.1 s.
- Evidence: `evidence/b19/`. 12 schedules, all orders, COMPLETE; by preemptions {0: 6, 1: 6}; 2s; template database 8.3 MB. App waits for the migration seen in any order: held-lock / held-lock.
- Strength: Demonstrated.
- Confidence: high
- Open ambiguities: None. The new partition has a matching CHECK, so only the default partition is scanned.

## b20. SET STATISTICS while a load transaction has run ANALYZE and another session waits for its row

- Files: valid/b20.yaml
- Verdict: **safe**
- Finding: none expected
- What is under test: Two waits at the same time on the same table: the migration and an app statement both wait for the same app transaction, and neither waits for the other.
- Documentation:
  - ref/alter_table.sgml, SET STATISTICS: SHARE UPDATE EXCLUSIVE
  - mvcc.sgml, "Table-Level Locks": ANALYZE takes SHARE UPDATE EXCLUSIVE; conflict table
  - mvcc.sgml, "Row-Level Locks"
- Safety argument: After ANALYZE, loader holds SHARE UPDATE EXCLUSIVE to the end of its transaction, so the migration really waits, with no lock_timeout. Requests behind it are ROW EXCLUSIVE (teller) and ACCESS SHARE (viewer), which do not conflict with it. teller can wait, but for loader's row lock, which has nothing to do with the migration: with the migration cancelled, teller still waits (demo.out). loader's ANALYZE cannot meet a held migration lock, because SET STATISTICS is brief and commits at once.
- Evidence: `evidence/b20/`. 210 schedules, all orders, COMPLETE; by preemptions {0: 24, 1: 108, 2: 72, 3: 6}; 42s; template database 8.1 MB. App waits for the migration seen in any order: none.
- Strength: Documentation plus every order played (210).
- Confidence: high
- Open ambiguities: A tool that sees teller waiting while the migration waits on the same table could blame the migration; README says such a finding is refuted.
