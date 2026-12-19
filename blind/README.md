# Blind test set

Fourteen workloads written by a separate author who saw only `BRIEF.md` and the PostgreSQL 16 documentation: not Interlock's code, its corpus or any result. A second, separate checker then tested every answer against the documentation and plain `psql` on PostgreSQL 16.16, without Interlock, and agreed with all 14 (`CHECK.md`). Nothing was corrected.

- `BRIEF.md`: everything the author was given.
- `cases/`: the workloads, each with its expected answer and the reasoning at the top.
- `ANSWERS.md`: the answers in one table.
- `CHECK.md`: the second check, case by case.

## The run

These files, the answers and this README are committed before Interlock runs on them. It runs once, on commit `a15886a` (frozen before the cases were written), with:

```
interlock corpus -k 2 -budget 1000 blind/cases
```

The score is published as it comes out, misses and false alarms included. The cases, the answers and that score never change. A later fix to Interlock is reported separately, as a later result.

## Points the author found unclear

Recorded from the author's report, before the run:

1. The documentation does not state that a new lock request waits behind a conflicting request that is already waiting; the author cited PostgreSQL's `src/backend/storage/lmgr/README` and kept app transactions to one lock statement each.
2. The order in which `ADD FOREIGN KEY` locks its two tables is not documented; the author assumed the altered table first, then the referenced one (cases 06 and 10). The checker confirmed this order in `psql`.
3. In case 07 the app statement in the deadlock first waits for a lock the migration holds across its group, so a held lock comes before the deadlock. The label is the deadlock; the checker notes the held lock is real too.
4. In cases 09 and 13, once the app holding the lock commits, the migration is granted first and a queued app statement waits behind it for an instant. The author counted that as an instant lock, not a finding.
5. A migration with `lock_timeout` that holds one table while waiting for another was read as bounded (case 10 safe); a long statement with `lock_timeout` was read as unprotected, since the timeout limits waiting, not holding (case 04 a stall).
6. `CREATE INDEX CONCURRENTLY` was left out, because whether its waits count as a held lock was unclear from the brief.
7. Five of the seven safe cases are safe because of `lock_timeout`, two because the app would wait anyway.
