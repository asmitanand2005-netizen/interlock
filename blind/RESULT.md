# Blind test result

## The single run (the blind score)

Commit `a15886a`, PostgreSQL 16.16, 20 Dec 2026. Command, from the repository root:

```
interlock corpus -k 2 -budget 1000 blind/cases
```

Output, exactly as printed (stderr), exit code 2, in under a second:

```
interlock: blind\cases\12_rename_column_timeout_gives_up.yaml:20: session picker ends inside an open transaction; add COMMIT
```

**Score: none. No workload was evaluated.** `corpus` loads every file before it runs any, and stops at the first it refuses. Case 12 ends the `picker` session inside an open transaction, which Interlock's loader refuses. The brief told the author this was allowed ("A transaction left open at the end of a session's list is fine"), so the fault is in the brief, not in the case or in its answer. This result stands as the blind score and is not changed.

## Later result, not the blind score

After the single run, the same binary (commit `a15886a`) was run on each case file alone, with the files unchanged: `interlock corpus -k 2 -budget 1000 blind/cases/<file>`. Same day, same server. This is reported apart from the blind score above and does not replace it.

| Case | Expected | Found | Verdict | k | Schedules (per k) | Confirmed | Search |
| --- | --- | --- | --- | --- | --- | --- | --- |
| 01_check_notvalid_behind_for_share | queue-stall (queue-behind-read) | queue-stall (queue-behind-read) | found | 1 | 10 (6+4) | 1 of 1 | stopped at the finding |
| 02_add_column_view_reader_behind_delete | queue-stall (queue-behind-write) | queue-stall (queue-behind-write) | found | 1 | 10 (6+4) | 1 of 1 | stopped at the finding |
| 03_create_index_blocks_insert | held-lock | held-lock | found | 1 | 8 (6+2) | 1 of 1 | stopped at the finding |
| 04_alter_type_rewrite_with_timeout | held-lock | held-lock | found | 1 | 7 (6+1) | 1 of 1 | stopped at the finding |
| 05_grouped_add_column_and_check | held-lock (held-across-group) | held-lock (held-across-group) | found | 1 | 7 (6+1) | 1 of 1 | stopped at the finding |
| 06_fk_notvalid_held_while_waiting | held-lock (held-while-waiting) | held-lock (held-while-waiting) | found | 1 | 11 (6+5) | 1 of 1 | stopped at the finding |
| 07_grouped_two_tables_deadlock | deadlock | deadlock | found | 1 | 4 (2+2) | 3 of 3 | stopped at the finding; schedule 3 failed first: held-lock after step report.2 |
| 08_add_column_timeout_update_queued | nothing | nothing | passed | - | 80 (6+38+36) | - | complete, 12 gave up safely |
| 09_drop_column_share_vs_update_would_wait | nothing | nothing | passed | - | 74 (6+26+42) | - | complete |
| 10_fk_notvalid_timeout_holds_child | nothing | nothing | passed | - | 59 (6+30+23) | - | complete, 10 gave up safely |
| 11_attach_partition_timeout | nothing | nothing | passed | - | 460 (24+200+236) | - | complete, 104 gave up safely |
| 12_rename_column_timeout_gives_up | nothing | refused by the loader (exit 2): session picker ends inside an open transaction | not run | | | | |
| 13_set_default_exclusive_vs_for_update | nothing | nothing | passed | - | 74 (6+26+42) | - | complete |
| 14_drop_index_timeout_reader_queued | nothing | nothing | passed | - | 26 (6+17+3) | - | complete, 6 gave up safely |

- 13 of the 14 cases could be run; all 13 came out as their answers say.
- Stalls: 7 of 7 found with the expected finding and mechanism, every finding confirmed (9 of 9: one each in cases 01 to 06, three in case 07).
- Safe: 6 of 6 passed with no false alarm, and in all 6 an app statement did wait for the migration, so a false alarm was possible in each.
- Measured hold agreed with the stated hold on every statement (15 of 15).
- Case 12 was not run. It is not changed to make it load.

The cases come from one author who, like the people who built Interlock, worked from the same PostgreSQL documentation; a workload from a real project would be a stronger test.
