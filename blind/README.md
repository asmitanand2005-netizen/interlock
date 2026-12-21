# Blind test set

Fourteen workloads written from a brief and the PostgreSQL documentation, without access to Interlock's code, cases or results, then checked separately in plain `psql`, and committed before Interlock ran on them. The check used PostgreSQL 16.16 without Interlock and agreed with all 14 answers (`CHECK.md`). Nothing was corrected.

- `BRIEF.md`: the brief, as given, and the only input besides the PostgreSQL documentation.
- `cases/`: the workloads, each with its expected answer and the reasoning at the top.
- `ANSWERS.md`: the answers in one table.
- `CHECK.md`: the separate check, case by case.
- `RESULT.md`: the single run, and a later run reported apart from it.

## The run

The cases, the answers and the check were committed (`4b7bb77`) before Interlock ran on them and have not changed since; only the wording of the Markdown files was edited later. Interlock ran once, on commit `a15886a`, committed before the cases, with:

```
interlock corpus -k 2 -budget 1000 blind/cases
```

**It gave no score.** The loader refused case 12, whose `picker` session ends inside an open transaction, which the brief had wrongly said was allowed, and `corpus` stops at the first file it refuses, so no workload was evaluated. That result stands and is not changed.

Run afterwards one file at a time with the same binary and the files unchanged, reported apart from the score: the 13 other cases all gave the labelled answer, 7 of 7 stalls and 6 of 6 safe, with a false alarm possible in each of the 6 (an app statement did wait for the migration). Both runs, with the exact output, are in `RESULT.md`.

## Points recorded as unclear while the cases were written

Recorded with the cases, before the run:

1. The documentation does not state that a new lock request waits behind a conflicting request that is already waiting; the reasoning cites PostgreSQL's `src/backend/storage/lmgr/README`, and the app transactions keep to one lock statement each.
2. The order in which `ADD FOREIGN KEY` locks its two tables is not documented; the answers assume the altered table first, then the referenced one (cases 06 and 10). The check confirmed this order in `psql`.
3. In case 07 the app statement in the deadlock first waits for a lock the migration holds across its group, so a held lock comes before the deadlock. The label is the deadlock; the check notes the held lock is real too.
4. In cases 09 and 13, once the app holding the lock commits, the migration is granted first and a queued app statement waits behind it for an instant. The answers count that as an instant lock, not a finding.
5. A migration with `lock_timeout` that holds one table while waiting for another was read as bounded (case 10 safe); a long statement with `lock_timeout` was read as unprotected, since the timeout limits waiting, not holding (case 04 a stall).
6. `CREATE INDEX CONCURRENTLY` was left out, because whether its waits count as a held lock was unclear from the brief.
7. Five of the seven safe cases are safe because of `lock_timeout`, two because the app would wait anyway.
