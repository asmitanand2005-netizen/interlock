# Third blind test: result

## The single run

Commit `81d276b`, PostgreSQL 16.16, 21 Dec 2026, run once from the repository root after the cases, answers and check were committed (`6cabee4`):

```
interlock corpus -k 2 -budget 1000 blind3/cases
```

Exit code 1, in 154 seconds. Output, exactly as printed:

```
14 workloads, k <= 2, at most 1000 schedules each

workload                                     expected                               found                                  verdict     k   schedules (per k)        confirmed  search
01_advisory_worker_drop_column               nothing                                nothing                                passed      -   94 (6+44+44)             -          complete, 13 gave up safely
02_row_wait_rename_column                    nothing                                queue-stall (queue-behind-write)       FALSE ALARM 1   11 (6+5)                 0 of 1     stopped at the finding
    queue-stall: NOT CONFIRMED: deposit.1 still waits without the migration, now for teller
03_read_then_write_create_index              held-lock                              held-lock                              found       1   3 (2+1)                  1 of 1     stopped at the finding
04_trigger_audit_group                       held-lock (held-across-group)          held-lock (held-across-group)          found       1   8 (6+2)                  1 of 1     stopped at the finding
05_view_update_behind_share_lock             nothing                                nothing                                passed      -   20 (6+12+2)              -          complete
06_fk_not_valid_bounded_wait                 nothing                                nothing                                passed      -   59 (6+30+23)             -          complete, 10 gave up safely
07_for_update_set_default                    queue-stall (queue-behind-read)        queue-stall (queue-behind-read)        found       1   10 (6+4)                 1 of 1     stopped at the finding
08_cic_waits_rr_snapshot                     held-lock                              held-lock                              found       1   16 (6+10)                1 of 1     stopped at the finding
09_detach_behind_long_update                 queue-stall (queue-behind-write)       queue-stall (queue-behind-write)       found       1   11 (6+5)                 1 of 1     stopped at the finding
10_child_insert_queues_on_parent             queue-stall (queue-behind-read)        queue-stall (queue-behind-read)        found       1   10 (6+4)                 1 of 1     stopped at the finding
11_cic_waits_writer_timeout                  nothing                                deadlock                               FALSE ALARM 1   42 (24+18)               1 of 1     stopped at the finding
12_attach_queue_would_wait_anyway            nothing                                nothing                                passed      -   126 (6+40+80)            -          complete
13_fk_on_child_waits_parent_timeout          nothing                                nothing                                passed      -   59 (6+30+23)             -          complete, 10 gave up safely
14_serializable_view_row_wait                nothing                                queue-stall (queue-behind-write)       FALSE ALARM 1   14 (6+8)                 0 of 1     stopped at the finding
    queue-stall: NOT CONFIRMED: teller.2 still waits without the migration, now for settlement

14 workloads in 2m34s
  safe/cases             5 of 8 as expected
  stall/cases            6 of 6 as expected
  queue-behind-read      2 of 2 found
  queue-behind-write     1 of 1 found
  held-lock              2 of 2 found
  held-across-group      1 of 1 found
findings confirmed by taking the migration out: 7 of 9
  safe/cases             1 of 3
  stall/cases            6 of 6
safe workloads where an app statement did wait for the migration: 8 of 8
hold: measured, agreeing with the workloads in 15 of 15 statements
```

## Score

**11 of 14**, by the rule stated in `README.md` before the run (`found` or `passed` is right; anything else is wrong):

- Stalls: 6 of 6 found, each with the labelled finding and mechanism, and each confirmed by taking the migration out.
- Safe: 5 of 8 right (01, 05, 06, 12, 13). In all 8, an app statement did wait for the migration, so a false alarm was possible in each.
- False alarms: 3 (02, 11, 14).

## The three false alarms

They repeat the two kinds of false alarm the second set found:

- **02 and 14**: an app statement queued behind the migration would also wait for another transaction's row lock. Interlock reported a queue stall in each, and its own confirmation reported it NOT CONFIRMED: with the migration taken out, the statement still waits for the row. `corpus` counts any finding on a safe workload as a false alarm.
- **11** expected safe: `CREATE INDEX CONCURRENTLY` with `lock_timeout`, waiting for an open writer while an app `ANALYZE` waits for it. Interlock reported and confirmed a deadlock, as it did for the second set's case 04, a similar workload written separately. The answer and the check in `psql` say no deadlock forms. This has not been examined further.

The cases, the answers and this score do not change. A later fix to Interlock is reported separately, as a later result.

## Later examination (after the score, which does not change)

The deadlock was examined after both blind results were published, in plain `psql` on PostgreSQL 16.16 without Interlock, in the order Interlock reported: the writer opens its transaction and inserts; `CREATE INDEX CONCURRENTLY` waits for the writer; `ANALYZE` waits for the index build's lock; the writer commits. PostgreSQL then reported:

```
ERROR:  deadlock detected
DETAIL:  Process 630186 waits for ShareLock on virtual transaction 4/2060074; blocked by process 630193.
Process 630193 waits for ShareUpdateExclusiveLock on relation 1039320 of database 1039318; blocked by process 630186.
```

Once the writer commits, the index build waits for every transaction that could still see the table without the index, the `ANALYZE` among them, while the `ANALYZE` waits for the build's SHARE UPDATE EXCLUSIVE lock. The deadlock is real, the migration is in the cycle, and the order is one the brief allows (its `lock_timeout` may fire at any moment the migration waits, so also after the writer commits). So the answer of case 11 was wrong, and so was its check in `psql`, which did not try that order: Interlock's confirmed deadlock was right. The score above stays as it was published.

## Later result, on commit `2b49faa` (not the blind score)

Run after the fixes that followed v0.1.0, with the files unchanged: `interlock corpus -k 2 -budget 1000 blind3/cases`. Reported apart from the score above, which does not change.

```
14 workloads, k <= 2, at most 1000 schedules each
workload                                     expected                               found                                  verdict     k   schedules (per k)        confirmed  search
01_advisory_worker_drop_column               nothing                                nothing                                passed      -   94 (6+44+44)             -          complete, 13 gave up safely
02_row_wait_rename_column                    nothing                                nothing                                passed      -   20 (6+12+2)              0 of 1     complete, 1 excused (the app would have waited anyway)
    queue-stall: NOT CONFIRMED: deposit.1 still waits without the migration, now for teller
03_read_then_write_create_index              held-lock                              held-lock                              found       1   3 (2+1)                  1 of 1     stopped at the finding
04_trigger_audit_group                       held-lock (held-across-group)          held-lock (held-across-group)          found       1   8 (6+2)                  1 of 1     stopped at the finding
05_view_update_behind_share_lock             nothing                                nothing                                passed      -   20 (6+12+2)              -          complete
06_fk_not_valid_bounded_wait                 nothing                                nothing                                passed      -   59 (6+30+23)             -          complete, 10 gave up safely
07_for_update_set_default                    queue-stall (queue-behind-read)        queue-stall (queue-behind-read)        found       1   10 (6+4)                 1 of 1     stopped at the finding
08_cic_waits_rr_snapshot                     held-lock                              held-lock                              found       1   16 (6+10)                1 of 1     stopped at the finding
09_detach_behind_long_update                 queue-stall (queue-behind-write)       queue-stall (queue-behind-write)       found       1   11 (6+5)                 1 of 1     stopped at the finding
10_child_insert_queues_on_parent             queue-stall (queue-behind-read)        queue-stall (queue-behind-read)        found       1   10 (6+4)                 1 of 1     stopped at the finding
11_cic_waits_writer_timeout                  nothing                                deadlock                               FALSE ALARM 1   42 (24+18)               1 of 1     stopped at the finding
12_attach_queue_would_wait_anyway            nothing                                nothing                                passed      -   126 (6+40+80)            -          complete
13_fk_on_child_waits_parent_timeout          nothing                                nothing                                passed      -   59 (6+30+23)             -          complete, 10 gave up safely
14_serializable_view_row_wait                nothing                                nothing                                passed      -   74 (6+26+42)             0 of 2     complete, 6 excused (the app would have waited anyway)
    queue-stall: NOT CONFIRMED: teller.2 still waits without the migration, now for settlement
    queue-stall: NOT CONFIRMED: settlement.2 still waits without the migration, now for teller
14 workloads in 2m59s
  safe/cases             7 of 8 as expected
  stall/cases            6 of 6 as expected
  queue-behind-read      2 of 2 found
  queue-behind-write     1 of 1 found
  held-lock              2 of 2 found
  held-across-group      1 of 1 found
findings confirmed by taking the migration out: 7 of 10
  safe/cases             1 of 4
  stall/cases            6 of 6
safe workloads where an app statement did wait for the migration: 8 of 8
hold: measured, agreeing with the workloads in 15 of 15 statements
```

- Stalls: 6 of 6 found and confirmed.
- 02 and 14 now pass: their queue stalls are refuted by confirmation and no longer count.
- 11 still reports the deadlock, which the examination above found real: the answer was wrong, not Interlock.

By the answers as written, 13 of 14 are as expected; with the answer to 11 corrected, 14 of 14.
