# Second blind test: result

## The single run

Commit `81d276b`, PostgreSQL 16.16, 21 Dec 2026, run once from the repository root after the cases, answers and check were committed (`00e12bf`):

```
interlock corpus -k 2 -budget 1000 blind2/cases
```

Exit code 1, in 115 seconds. Output, exactly as printed:

```
14 workloads, k <= 2, at most 1000 schedules each

workload                                     expected                               found                                  verdict     k   schedules (per k)        confirmed  search
01_fk_notvalid_validate_grouped              held-lock (held-across-group)          held-lock (held-across-group)          found       1   8 (6+2)                  1 of 1     stopped at the finding
02_fk_referenced_timeout_retry               nothing                                nothing                                passed      -   59 (6+30+23)             -          complete, 10 gave up safely
03_savepoint_share_lock_rolled_back          nothing                                nothing                                passed      -   42 (6+24+12)             -          complete
04_cic_waits_for_writer_timeout              nothing                                deadlock                               FALSE ALARM 1   12 (6+6)                 1 of 1     stopped at the finding
05_partitioned_index_build                   held-lock                              held-lock                              found       1   8 (6+2)                  1 of 1     stopped at the finding
06_row_lock_waiters_three_sessions           nothing                                queue-stall (queue-behind-write)       FALSE ALARM 1   39 (24+15)               0 of 1     stopped at the finding
    queue-stall: NOT CONFIRMED: claimer.1 still waits without the migration, now for agent
07_set_default_behind_for_update             queue-stall (queue-behind-read)        queue-stall (queue-behind-read)        found       1   10 (6+4)                 1 of 1     stopped at the finding
08_retry_runs_out_behind_reader              nothing                                nothing                                passed      -   41 (6+23+12)             -          complete, 8 gave up safely
09_row_lock_waits_anyway                     nothing                                queue-stall (queue-behind-read)        FALSE ALARM 1   10 (6+4)                 0 of 1     stopped at the finding
    queue-stall: NOT CONFIRMED: worker.1 still waits without the migration, now for claimer
10_fk_two_cycles_deadlock                    deadlock                               deadlock                               found       1   15 (6+9)                 1 of 1     stopped at the finding
11_group_rewrite_then_validate               held-lock (held-across-group)          held-lock (held-across-group)          found       1   7 (6+1)                  1 of 1     stopped at the finding
12_three_sessions_all_wait_anyway            nothing                                queue-stall (queue-behind-write)       FALSE ALARM 1   54 (24+30)               0 of 1     stopped at the finding
    queue-stall: NOT CONFIRMED: repricer.1 still waits without the migration, now for patcher
13_index_build_retry_still_holds             held-lock                              held-lock                              found       1   10 (6+4)                 1 of 1     stopped at the finding
14_for_update_blocks_check                   queue-stall (queue-behind-read)        queue-stall (queue-behind-read)        found       1   11 (6+5)                 1 of 1     stopped at the finding

14 workloads in 1m55s
  stall/cases            7 of 7 as expected
  safe/cases             3 of 7 as expected
  queue-behind-read      2 of 2 found
  held-lock              2 of 2 found
  held-across-group      2 of 2 found
  deadlock               1 of 1 found
findings confirmed by taking the migration out: 8 of 11
  stall/cases            7 of 7
  safe/cases             1 of 4
safe workloads where an app statement did wait for the migration: 7 of 7
hold: measured, agreeing with the workloads in 16 of 16 statements
```

## Score

**10 of 14**, by the rule stated in `README.md` before the run (`found` or `passed` is right; anything else is wrong):

- Stalls: 7 of 7 found, each with the labelled finding and mechanism, and each confirmed by taking the migration out.
- Safe: 3 of 7 right (02, 03, 08). In all 7, an app statement did wait for the migration, so a false alarm was possible in each.
- False alarms: 4 (04, 06, 09, 12).

## The four false alarms

- **06, 09 and 12** are the same situation: an app statement queued behind the migration would also wait for a row lock another app session holds, which the brief and the check count as safe. Interlock reported a queue stall in each. Its own confirmation then reported it NOT CONFIRMED: with the migration taken out, the statement still waits, for the row lock. `corpus` counts any finding on a safe workload as a false alarm, confirmed or not, so these count against Interlock. The likely cause is that a statement queued for a table lock cannot yet be seen to need a row lock: `pg_blocking_pids` names only the migration until the table lock is granted, which the check in `psql` also noted.
- **04** expected safe: `CREATE INDEX CONCURRENTLY` with `lock_timeout`, waiting for an open writer while an app `ANALYZE` waits for it. Interlock reported a deadlock with the migration in the cycle, and confirmed it. The answer and the check in `psql` say no deadlock should form. This result has not been examined further; it stands as a false alarm.

The cases, the answers and this score do not change. A later fix to Interlock is reported separately, as a later result.

## Later examination (after the score, which does not change)

The deadlock was examined after both blind results were published, in plain `psql` on PostgreSQL 16.16 without Interlock, in the order Interlock reported: the writer opens its transaction and inserts; `CREATE INDEX CONCURRENTLY` waits for the writer; `ANALYZE` waits for the index build's lock; the writer commits. PostgreSQL then reported:

```
ERROR:  deadlock detected
DETAIL:  Process 630186 waits for ShareLock on virtual transaction 4/2060074; blocked by process 630193.
Process 630193 waits for ShareUpdateExclusiveLock on relation 1039320 of database 1039318; blocked by process 630186.
```

Once the writer commits, the index build waits for every transaction that could still see the table without the index, the `ANALYZE` among them, while the `ANALYZE` waits for the build's SHARE UPDATE EXCLUSIVE lock. The deadlock is real, the migration is in the cycle, and the order is one the brief allows (its `lock_timeout` may fire at any moment the migration waits, so also after the writer commits). So the answer of case 04 was wrong, and so was its check in `psql`, which did not try that order: Interlock's confirmed deadlock was right. The score above stays as it was published.

## Later result, on commit `2b49faa` (not the blind score)

Run after the fixes that followed v0.1.0, with the files unchanged: `interlock corpus -k 2 -budget 1000 blind2/cases`. Reported apart from the score above, which does not change.

```
14 workloads, k <= 2, at most 1000 schedules each
workload                                     expected                               found                                  verdict     k   schedules (per k)        confirmed  search
01_fk_notvalid_validate_grouped              held-lock (held-across-group)          held-lock (held-across-group)          found       1   8 (6+2)                  1 of 1     stopped at the finding
02_fk_referenced_timeout_retry               nothing                                nothing                                passed      -   59 (6+30+23)             -          complete, 10 gave up safely
03_savepoint_share_lock_rolled_back          nothing                                nothing                                passed      -   42 (6+24+12)             -          complete
04_cic_waits_for_writer_timeout              nothing                                deadlock                               FALSE ALARM 1   12 (6+6)                 1 of 1     stopped at the finding
05_partitioned_index_build                   held-lock                              held-lock                              found       1   8 (6+2)                  1 of 1     stopped at the finding
06_row_lock_waiters_three_sessions           nothing                                nothing                                passed      -   120 (24+72+24)           0 of 4     complete, 10 excused (the app would have waited anyway)
    queue-stall: NOT CONFIRMED: claimer.1 still waits without the migration, now for agent
    queue-stall: NOT CONFIRMED: closer.1 still waits without the migration, now for agent
    queue-stall: NOT CONFIRMED: closer.1 still waits without the migration, now for claimer
    queue-stall: NOT CONFIRMED: claimer.1 still waits without the migration, now for closer
07_set_default_behind_for_update             queue-stall (queue-behind-read)        queue-stall (queue-behind-read)        found       1   10 (6+4)                 1 of 1     stopped at the finding
08_retry_runs_out_behind_reader              nothing                                nothing                                passed      -   41 (6+23+12)             -          complete, 8 gave up safely
09_row_lock_waits_anyway                     nothing                                nothing                                passed      -   20 (6+12+2)              0 of 1     complete, 1 excused (the app would have waited anyway)
    queue-stall: NOT CONFIRMED: worker.1 still waits without the migration, now for claimer
10_fk_two_cycles_deadlock                    deadlock                               deadlock                               found       1   15 (6+9)                 1 of 1     stopped at the finding
11_group_rewrite_then_validate               held-lock (held-across-group)          held-lock (held-across-group)          found       1   7 (6+1)                  1 of 1     stopped at the finding
12_three_sessions_all_wait_anyway            nothing                                nothing                                ERROR       -   88 (24+63)               0 of 1     broken
    prefix replay diverged after step 6 (freezer.3): first run saw "done freezer.3=done patcher.2=done", this one "done freezer.3=done patcher.2=done repricer.1=done"
    queue-stall: NOT CONFIRMED: repricer.1 still waits without the migration, now for patcher
13_index_build_retry_still_holds             held-lock                              held-lock                              found       1   10 (6+4)                 1 of 1     stopped at the finding
14_for_update_blocks_check                   queue-stall (queue-behind-read)        queue-stall (queue-behind-read)        found       1   11 (6+5)                 1 of 1     stopped at the finding
14 workloads in 2m11s
  stall/cases            7 of 7 as expected
  safe/cases             5 of 7 as expected
  queue-behind-read      2 of 2 found
  held-lock              2 of 2 found
  held-across-group      2 of 2 found
  deadlock               1 of 1 found
findings confirmed by taking the migration out: 8 of 14
  stall/cases            7 of 7
  safe/cases             1 of 7
safe workloads where an app statement did wait for the migration: 7 of 7
hold: measured, agreeing with the workloads in 16 of 16 statements
```

- Stalls: 7 of 7 found and confirmed.
- 06 and 09 now pass: their queue stalls are refuted by confirmation (the app would have waited for a row lock anyway) and no longer count.
- 04 still reports the deadlock, which the examination above found real: the answer was wrong, not Interlock.
- 12 broke: one step (`freezer.3`, a COMMIT) releases two sessions that then want the same row, and which of them PostgreSQL wakes first decides the next state, so a replay of the same steps can differ. Interlock stops with an engine error when a replay differs; it never passes such a run.

By the answers as written, 12 of 14 are as expected; with the answer to 04 corrected, 13 of 14, and the one left is the error in 12.
