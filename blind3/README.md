# Third blind test set

Fourteen workloads written from a brief and the PostgreSQL 16 documentation, without access to Interlock's code, cases or results, in two halves of seven (01 to 07 and 08 to 14) from the same brief. The brief is the second set's, with a new list of situations to cover: advisory locks, waits on another transaction's row change, a weak then a stronger lock in one app transaction, triggers, views, attaching and detaching partitions, foreign keys in both directions, `CREATE INDEX CONCURRENTLY` next to readers and writers, long app statements, and `SERIALIZABLE` and `REPEATABLE READ` transactions. Each answer was then checked separately against the documentation and in plain `psql` on PostgreSQL 16.16, without Interlock. All 14 agreed and nothing was corrected. Each file was then loaded with Interlock's loader alone, with no evaluation, and all 14 loaded. Eight are safe workloads in which an app statement really waits for the migration in some order; six are stalls.

- `BRIEF.md`: the brief, as given, and the only input besides the PostgreSQL documentation.
- `cases/`: the workloads, each with its expected answer and the reasoning at the top.
- `ANSWERS.md`: the answers in one table per half, with the points left unclear while writing.
- `CHECK.md`: the check of each answer in `psql`.
- `RESULT.md`: the single run, added after it.

## How it was run

The cases, the answers and the check are committed before Interlock runs on them. Interlock runs once, on commit `81d276b` (the same frozen code as the second set; no code has changed since), from the repository root:

```
interlock corpus -k 2 -budget 1000 blind3/cases
```

The score is `corpus`'s verdict for each case: `found` or `passed` counts as right; `MISSED`, `FALSE ALARM` (confirmed or not), `FAILED`, `INCOMPLETE` and `ERROR` count as wrong. It is published as it comes out, and neither the cases, the answers nor the score change afterwards.

The set was written after the second set's result was known. Its brief names situations to cover, as the second set's did; it does not mention the second set or its result.
