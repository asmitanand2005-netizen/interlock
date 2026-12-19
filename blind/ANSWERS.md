# Answers

| File | Expected | Finding | Mechanism | Safe: app waits for migration in some order? | Which statement / order |
|---|---|---|---|---|---|
| 01_check_notvalid_behind_for_share.yaml | stall | queue-stall | queue-behind-read | - | - |
| 02_add_column_view_reader_behind_delete.yaml | stall | queue-stall | queue-behind-write | - | - |
| 03_create_index_blocks_insert.yaml | stall | held-lock | held-lock | - | - |
| 04_alter_type_rewrite_with_timeout.yaml | stall | held-lock | held-lock | - | - |
| 05_grouped_add_column_and_check.yaml | stall | held-lock | held-across-group | - | - |
| 06_fk_notvalid_held_while_waiting.yaml | stall | held-lock | held-while-waiting | - | - |
| 07_grouped_two_tables_deadlock.yaml | stall | deadlock | deadlock | - | - |
| 08_add_column_timeout_update_queued.yaml | safe | - | - | yes | pricing `UPDATE products ...` queued behind the waiting ADD COLUMN (audit holds ACCESS SHARE); bounded by lock_timeout 2s |
| 09_drop_column_share_vs_update_would_wait.yaml | safe | - | - | yes | snapshot `LOCK TABLE ledger IN SHARE MODE` queued behind the waiting DROP COLUMN, but it conflicts with updater's held ROW EXCLUSIVE (would wait anyway); symmetric for updater's UPDATE behind snapshot's SHARE |
| 10_fk_notvalid_timeout_holds_child.yaml | safe | - | - | yes | roster `INSERT INTO members ...` waits on the migration's held SHARE ROW EXCLUSIVE on members while it waits for teams (admin holds ROW EXCLUSIVE); bounded by lock_timeout 1s |
| 11_attach_partition_timeout.yaml | safe | - | - | yes | checker `SELECT max(id) FROM events_2024_02` queued behind ATTACH's waiting ACCESS EXCLUSIVE (loader holds ACCESS SHARE); bounded by lock_timeout 1s. writer INSERT INTO events never waits (ROW EXCLUSIVE vs SHARE UPDATE EXCLUSIVE) |
| 12_rename_column_timeout_gives_up.yaml | safe | - | - | yes | packer `SELECT ... WHERE id = 2 FOR UPDATE` queued behind the waiting RENAME COLUMN (picker holds ROW SHARE forever); bounded by lock_timeout 500ms, migration gives up after 2 retries |
| 13_set_default_exclusive_vs_for_update.yaml | safe | - | - | yes | stocktake `LOCK TABLE inventory IN EXCLUSIVE MODE` queued behind the waiting SET DEFAULT, but it conflicts with reserver's held ROW SHARE (would wait anyway); symmetric for reserver's FOR UPDATE behind stocktake's EXCLUSIVE |
| 14_drop_index_timeout_reader_queued.yaml | safe | - | - | yes | search `SELECT count(*) FROM audit_log ...` queued behind the waiting DROP INDEX (logger holds ROW EXCLUSIVE); bounded by lock_timeout 1s |
