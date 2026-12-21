# Answers

The expected answer for each case, written with the cases and committed before Interlock ran on them. Cases 01 to 07 and 08 to 14 were written in two halves from the same brief.

## Cases 01 to 07

| file | expected | expect_finding | mechanism | reason |
|---|---|---|---|---|
| 01_advisory_worker_drop_column.yaml | safe | - | - | reader's SELECT queues behind DROP COLUMN, which waits on the worker's ROW EXCLUSIVE (taken while it holds an advisory lock); lock_timeout 500ms bounds the wait |
| 02_row_wait_rename_column.yaml | safe | - | - | deposit's UPDATE of row 1 queues behind RENAME COLUMN but would wait anyway for teller's uncommitted change to the same row |
| 03_read_then_write_create_index.yaml | stall | held-lock | held-lock | picker's SELECT passes alongside CREATE INDEX's SHARE lock, but its later UPDATE (ROW EXCLUSIVE) waits for the whole build |
| 04_trigger_audit_group.yaml | stall | held-lock | held-across-group | the INSERT INTO orders fires a trigger that writes order_audit, which the two-statement group holds in ACCESS EXCLUSIVE until it commits |
| 05_view_update_behind_share_lock.yaml | safe | - | - | the UPDATE through products_v queues behind the NOT VALID CHECK but would wait anyway for freezer's LOCK TABLE ... IN SHARE MODE |
| 06_fk_not_valid_bounded_wait.yaml | safe | - | - | the FK migration holds SHARE ROW EXCLUSIVE on books while it waits on authors, which editor's UPDATE holds; cataloger's INSERT waits, bounded by lock_timeout 300ms |
| 07_for_update_set_default.yaml | stall | queue-stall | queue-behind-read | SET DEFAULT waits behind agent's SELECT ... FOR UPDATE (ROW SHARE); dashboard's plain SELECT queues behind it and would not wait otherwise |

Set: 4 safe workloads in which an app statement waits for the migration (01, 02, 05, 06) and 3 stalls with different mechanisms (03, 04, 07). Situations: advisory locks (01), wait on another transaction's row change (02), weak-then-stronger lock in one transaction (03), triggers (04), views (05), and also foreign keys (06) and SELECT ... FOR UPDATE (07).

### Unclear points and assumptions

- The order in which ADD FOREIGN KEY takes its two SHARE ROW EXCLUSIVE locks is not documented. 06 assumes the table being altered (books) is locked first and the referenced table (authors) second. That is what lets cataloger wait for the migration. If the order were reversed, no app statement would wait for the migration, and 06 would still be safe.
- explicit-locking.html does not say outright that a new lock request waits behind an already queued conflicting request even when it is compatible with every granted lock. The brief's queue-stall definition assumes it, and 01, 02, 05 and 07 rely on it.
- The docs do not give the lock modes for statements run inside a trigger function or for base tables reached through a view. 04 and 05 assume they match the same statement written directly (ROW EXCLUSIVE for INSERT and UPDATE), and that the base table is locked when the view query is rewritten.
- The docs do not cover what happens when a session that already holds a lock asks for a stronger one while a conflicting migration request is queued. None of the workloads relies on it. In 03, picker's UPDATE waits on a granted SHARE lock, not on a queued request.
- A workload can give several findings, such as a deadlock that starts with an app waiting on the migration. The brief does not say which one is expected in that case, so deadlock workloads were left out and each stall has one clear finding.
- The brief does not define a "long" hold by duration. 03 uses 50,000 rows so that the build counts as a build. The hold of a non-concurrent CREATE INDEX does not depend on table size anyway.
- In 01 and 06 the timeout can fire on every retry, so the migration may give up. The brief says this is not a finding. The asserts are checked only in orders where the migration completes.

## Cases 08 to 14

| file | expected | expect_finding | mechanism | reason |
|---|---|---|---|---|
| 08_cic_waits_rr_snapshot.yaml | stall | held-lock | held-lock | CIC waits for a REPEATABLE READ snapshot on another table while holding SHARE UPDATE EXCLUSIVE; app `LOCK ... IN SHARE MODE` waits for it, no lock_timeout. |
| 09_detach_behind_long_update.yaml | stall | queue-stall | queue-behind-write | Non-concurrent DETACH (ACCESS EXCLUSIVE on parent) queues behind an open long UPDATE through the parent; a dashboard SELECT queues behind the DETACH. |
| 10_child_insert_queues_on_parent.yaml | stall | queue-stall | queue-behind-read | ADD COLUMN on the parent queues behind an open child INSERT whose FK check only read the parent; a second child INSERT queues on the parent behind it. |
| 11_cic_waits_writer_timeout.yaml | safe | - | - | CIC with lock_timeout waits for an open writer while holding SHARE UPDATE EXCLUSIVE; app `ANALYZE` waits for it, bounded by lock_timeout. |
| 12_attach_queue_would_wait_anyway.yaml | safe | - | - | ATTACH (brief thanks to a matching CHECK) queues behind an app's SHARE ROW EXCLUSIVE; the app `LOCK ... IN EXCLUSIVE MODE` queued behind it would wait for the other app anyway. |
| 13_fk_on_child_waits_parent_timeout.yaml | safe | - | - | NOT VALID FK holds SHARE ROW EXCLUSIVE on the child while waiting on the parent; child INSERT waits for it, but lock_timeout bounds wait and hold. |
| 14_serializable_view_row_wait.yaml | safe | - | - | Instant ADD COLUMN queues behind a SERIALIZABLE update via a view; the other SERIALIZABLE update of the same row queued behind it would wait for the row lock anyway. |

### Unclear points and assumptions

- The documentation does not state which lock a foreign-key check takes on the referenced table (10, 13). Assumed a read lock (ROW SHARE from the internal `SELECT ... FOR KEY SHARE`, or at least ACCESS SHARE); either one makes 10 a `queue-behind-read`.
- 10: the brief says "a session that both read and wrote the table counts as a write". Assumed this is per table: checkout wrote `orders` but only read `customers`, the table the queue is on, so it counts as a read.
- The order in which `ADD FOREIGN KEY` locks the constrained and the referenced table is not documented (13). Assumed the constrained table (`books`) first, so a child INSERT can wait for the migration. If the order were reversed nothing would wait for the migration, and the answer would still be safe.
- `DETACH PARTITION` without `CONCURRENTLY` has no stated lock level. Assumed ACCESS EXCLUSIVE on the parent, from the page's default rule "An ACCESS EXCLUSIVE lock is acquired unless explicitly noted" (09).
- `DROP INDEX CONCURRENTLY`: the docs do not name its table lock mode and only say it "waits until conflicting transactions have completed". It was left out for that reason, and `CREATE INDEX CONCURRENTLY` (documented SHARE UPDATE EXCLUSIVE) was used in 08 and 11.
- 11 has `lock_timeout` but no `retry`, so in some orders the CIC times out and the migration fails. Assumed that the rule "a safe workload whose migration fails is not safe" covers real errors and not a lock_timeout give-up, which the brief lists as not a finding. `retry` was avoided here because a timed-out CIC leaves an invalid index with the same name.
- 08 relies on the documented final wait for "transactions that have a snapshot predating the second scan". Assumed that an idle REPEATABLE READ transaction keeps its snapshot until COMMIT (transaction-iso.html 13.2.2), even though it never touches the indexed table.
- `ANALYZE` (11) is used as an app statement. It is allowed inside a transaction block, unlike `VACUUM`.
- 12 relies on ddl-partitioning.html 5.11.2.2: a CHECK constraint matching the partition bound, plus NOT NULL on the key, skips the validation scan. Neither the parent nor the new table has indexes, so ATTACH builds nothing.
- 14 applies "would wait anyway" to a row lock the queued app statement has not yet requested (same row, other open transaction). The brief lists row locks explicitly, so the workload is taken as safe.
