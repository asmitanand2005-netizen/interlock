# Known issues ledger

Built before writing any finding, at commit `6f57d2e`. Everything here is already stated by the project, so none of it is reported as new. Line numbers were read at that commit. `WL` is `docs/WORKLOAD.md`, `D` is `docs/DESIGN.md`.

| # | Known item | Where |
| --- | --- | --- |
| K1 | Only PostgreSQL 16 is supported. | README:409 |
| K2 | One migration session, at most three app sessions, each a straight list of statements. | README:410-411 |
| K3 | Only table locks are classified. Row-lock waits never fail a schedule, so a backfill is assumed to touch rows the app does not write. | README:412-414 |
| K4 | A pass covers schedules within the preemption bound, not every schedule. | README:415-416 |
| K5 | `E'...'` refused; `BEGIN ATOMIC` bodies and multi-statement rules split wrongly; non-ASCII dollar-quote tags not recognised. | README:417-420 |
| K6 | The deadlock cycle is read from English error text; the poll can miss a cycle, and a second one in the same step can go unnamed. | README:421-422, D:30-33 |
| K7 | At most one `group`, and one `BEGIN ... COMMIT` block per migration file. | README:423-424 |
| K8 | `retry` refused for `REINDEX CONCURRENTLY` and `DETACH PARTITION CONCURRENTLY`. | README:425-427 |
| K9 | Reduction is 1-minimal only. | README:428-429 |
| K10 | One search at a time per process. | README:430-431 |
| K11 | The corpus was written alongside the tool; blind scores were none, 10 of 14 and 11 of 14. | README:339-375, 432-439, `blind*/RESULT.md` |
| K12 | Time spent without reading a table (`pg_sleep`) is not measured; an `UPDATE` through an index counts as a small batch. | README:440-442, `internal/probe/probe.go`:19-28 |
| K13 | Two sessions released by one step that race for a row make a replay differ; the run stops with an engine error. | README:443-447, `blind2/RESULT.md` case 12 |
| K14 | A timer hidden in a `DO` block, a function or `setup` is caught only when it cancels an app statement; a block that catches the error can hide it. | README:448-453 |
| K15 | `VACUUM`, bare `CLUSTER` and some `REINDEX` forms are refused. `CREATE` and `DROP INDEX CONCURRENTLY` run as brief, so an app statement blocked during the build itself is missed. | README:454-459 |
| K16 | A hold is measured alone, on the setup and again after the app's DDL; long either way counts as long. A read under a lock on another table is paused to check; an unpausable one counts as long. | README:460-465 |
| K17 | Only a refuted finding is excused. Any other unconfirmed finding still counts and exits 1. | README:218-222, D:87-89 |
| K18 | A lock held across a `group` is a finding with or without `lock_timeout`, even for two instant statements. | WL:159-160, `eval/traffic/02` |
| K19 | The value of `lock_timeout` only makes a wait "bounded"; it never times anything. | D:42-43 |
| K20 | Most safe controls cannot raise a false alarm (5 of 17 can), and none of the four safe real-project cases can. | README:265-266, 404-405 |
| K21 | The differential test covers the queue, row locks and deadlocks on brief statements, not long holds. | README:387-398, `scripts/difftest/main.go`:13-16 |
| K22 | To model a transaction that stays open, put its `COMMIT` last. (Nothing says a slow statement without `BEGIN` needs this.) | WL:108-109 |
| K23 | A session stands for a kind of transaction, not for every connection. (The effect on verdicts is not stated.) | README:164-165 |
| K24 | App errors from deadlocks, serialization failures and `NOWAIT` do not stop a run. (That they are also never shown is not stated.) | WL:111-113 |
| K25 | A migration file's statements outside `BEGIN ... COMMIT` each run in their own transaction. | README:101-103, WL:85-91 |
| K26 | `migration` is optional; without one only the app sessions run. | WL:39 |
| K27 | A deadlock is identified by its sessions only, not by tables or modes. | `internal/oracle/oracle.go`:100-101 |
| K28 | `CREATE INDEX CONCURRENTLY` with `lock_timeout` can really deadlock with an app `ANALYZE` (shown with 1s and 2s timeouts). | `blind2/RESULT.md`, `blind3/RESULT.md` |
| K29 | CI does not run the hard negatives or the noisy variants. | `.github/workflows/ci.yml`:83-86 |
| K30 | Squawk and both cruder oracles also flag 23 of 23 stall workloads, so recall on this corpus does not separate the tools. | `results/eval.md`, summary and squawk sections |

## What the planted bugs already cover

`scripts/plantbugs/main.go` holds 158 one-line breakages, each paired with the test expected to fail. They cover the conflict table, held against queued order, retry cleanup, timer refusal, the DFS cost rule, budget handling, hold measurement, the paused read, confirmation, exit codes, reduction and file parsing.

None of them touches: an app statement's duration, the fallback from measured to guessed holds when a statement cannot be probed, a second read after a lock, the bare-name gate, subfolders in `check`, a workload with no migration, what a pass prints, or the reuse of an earlier refutation.
