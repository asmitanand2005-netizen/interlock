# Second blind test set

Fourteen workloads written from a brief and the PostgreSQL 16 documentation, without access to Interlock's code, cases or results, in two halves of seven (01 to 07 and 08 to 14) from the same brief. Each answer was then checked separately against the documentation and in plain `psql` on PostgreSQL 16.16, without Interlock. All 14 agreed and nothing was corrected. Each file was then loaded with Interlock's loader alone, with no evaluation, and all 14 loaded. Seven are safe workloads in which an app statement really waits for the migration in some order; seven are stalls.

- `BRIEF.md`: the brief, as given, and the only input besides the PostgreSQL documentation.
- `cases/`: the workloads, each with its expected answer and the reasoning at the top.
- `ANSWERS.md`: the answers in one table per half, with the points left unclear while writing.
- `CHECK.md`: the check of each answer in `psql`.
- `RESULT.md`: the single run, added after it.

## How it was run

The cases, the answers and the check are committed before Interlock runs on them. Interlock runs once, on commit `81d276b`, from the repository root:

```
interlock corpus -k 2 -budget 1000 blind2/cases
```

The score is `corpus`'s verdict for each case: `found` or `passed` counts as right; `MISSED`, `FALSE ALARM` (confirmed or not), `FAILED`, `INCOMPLETE` and `ERROR` count as wrong. It is published as it comes out, and neither the cases, the answers nor the score change afterwards.

## Order of events

The brief was corrected against Interlock's loader before any case was written, so that its rules match what the loader accepts. The cases were written while the last changes before the freeze (pull request #17, fixes from a review of the whole repository) were still being made. The code changes made after the cases existed were only the fixes that pull request's review listed; none was made for a case. The code was then frozen at `81d276b`, the evaluation was run on it, and only then were the cases committed and run.
