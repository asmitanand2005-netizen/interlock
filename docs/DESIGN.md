# Design decisions

Why Interlock is built the way it is, what each choice costs, and what would
change it. The README says what it does; this file says why.

## Running statements, not reading them

Linters flag risky SQL by its shape. Whether a migration stalls an
application depends on what the application is doing at the time, so
Interlock runs the migration and the app's transactions on a real
PostgreSQL 16 and looks at the locks. The cost is a database per run and a
workload file that describes the app's transactions. The evaluation
compares the two approaches on the same migrations (`results/eval.md`).

## Waiting on lock state, never on time

A step is sent, and the executor waits until the statement returns or a
lock request for that backend shows `granted = false` in `pg_locks`. There
are no sleeps that guess. `pg_stat_activity.wait_event_type` was tried first
and dropped: the waiter clears it only when it next runs, so it can still say
`Lock` after the lock was granted. The result: the same schedule gives the
same outcome every time, which is what makes replay, reduction and the
coverage claim possible. Every replayed prefix is checked against its first
run, and a difference stops the search as an engine error.

Deadlocks are the one place where time matters: PostgreSQL breaks a cycle
`deadlock_timeout` after it forms, and the poll must see the cycle first to
name every wait in it. Interlock sets it to 200ms on every session. The
default, 1s, costs a second per deadlock; 200ms was chosen to leave the
poll time to see a cycle on a busy machine, where a shorter wait let the
poll, starved of CPU, miss cycles in tests. The poll can still miss one: then the victim's error, whose detail names the cycle and
its waits, is the fallback, but a second cycle closing in the same step can
go unnamed.

## A timeout is a step

A real `lock_timeout` of two seconds would almost never fire between steps
that take milliseconds, and when it did, a slow machine would be the cause.
So every session runs with no real timers, and when a migration with
`lock_timeout` is waiting, the search gets one more step: the timeout firing,
carried out by cancelling the wait. "The holder stays open long enough for
the timeout to fire" is then just another schedule. The value in the file is
used to call a wait bounded, never to time anything.

## Measured, not labelled, lock holds

Whether a statement holds its lock for an instant or for a scan decides
whether the app can be scheduled while the lock is held. Interlock runs each
migration statement alone on a copy of the database first and checks
whether PostgreSQL rewrote the table (`pg_relation_filenode` changed) or
scanned it (`seq_scan` went up). A stated hold in the file is only an
expectation, and every disagreement is reported. This is why a held-lock
finding is discovered, not written into the test.

A statement that cannot be measured must have its hold stated, or the run
stops. The text alone is not enough to go on: a default from the project's own
function rewrites the table, and nothing in the statement says so. A wrong
guess would be a pass.

## Bounded search for a guarantee, not for speed

Schedules are explored depth first, with an iterative bound on preemptions
(switching away from a session that could go on), as in CHESS. Most
concurrency bugs need very few switches, and every stall in the corpus needs
one. Random scheduling is often as fast to a first hit, and the evaluation
shows it; bounded search is used because a search that completes with no
failure means no schedule within the bound stalls, and that is what makes a
passing CI check mean something. Search is stateless: a database cannot be
rewound, so every schedule starts on a fresh copy made from a template.

## What counts as a finding

The oracle classifies wait edges on the relation the app is waiting for: the
migration queued ahead of it (a queue stall), the migration holding the lock
longer than an instant (a held lock), or a deadlock with the migration in it.
An app statement that another app session's lock would block anyway is not
the migration's fault and is recorded, not counted. A wait that
`lock_timeout` ends is bounded and recorded. Matching on the victim's
relation keeps a migration that holds one table while waiting on another
from being read as a queue stall on the first.

A group's `COMMIT` is a step of its own, so the engine can pause between the
last statement and `COMMIT`, which a deploy does not. A lock that only an
instant last statement took is therefore judged as if the statement ran
alone. The locks of earlier statements are not: the statements after them
take time. Nor is it done when an earlier statement may have written rows,
since `COMMIT` then runs their deferred checks with every lock held.

## Confirmed by taking the migration out

The oracle's edges come from `pg_blocking_pids`, so checking them against
`pg_blocking_pids` again would agree with itself. Each finding is instead
confirmed by an experiment: replay up to it, remove only the migration, and
check that the app statement goes on while every other session keeps its
state and locks. A finding that fails this is still reported, with the
reason, and a search goes on past it, because an app statement can need a
row another session has locked as well, which `pg_locks` cannot show until
the table lock is granted. When the experiment shows exactly that (the app
statement still waits, for an app session, with the migration gone), the
finding is refuted and does not count. Only that reason excuses a finding:
one the experiment could not test, or that failed another way, still counts.

## A pass policy over many schedules

`lock_timeout` with retries promises no stall, not completion: a scheduler
that keeps the holder open through every retry makes the migration give up.
So a safe migration must show no stall in any schedule, must complete in the
fair schedules (where the timeout fired no more often than the retries
allow), and a schedule where it gave up is counted apart, never as a failure
and never as a pass.

## Reduction keeps the same bug

A noisy workload is shrunk by delta debugging over statements. A smaller
candidate counts only if the original schedule, with the removed steps
skipped, shows the same finding: the same blocked step, blocking step,
relation and lock modes, and one of the original holders (not all, or a
redundant second holder could never be removed). A transaction's `BEGIN` and
`COMMIT` are removed together; apart, neither could leave. The result is
1-minimal, not guaranteed smallest, and it is searched again from scratch to
check that a search still finds it.

## A check searches; a reproduction replays

A fix changes the migration's steps, so a saved schedule no longer points at
the same work. The regression check searches the fixed migration again with
the bound and budget written in its file, and fails if any schedule stalls,
if a run breaks, or if the budget is too small to finish. It can read the
migration from the file that is deployed (`migration: {file: ...}`), as the
checks in `regressions/` do, so the check cannot drift from it.
A reproduction file replays the original stall, to show it still happens.

## Numbers that could have come out differently

The evaluation's bound, budget, seeds and squawk rule list were committed
before its first run, and the labels of every workload before that. The
safe controls include hard negatives that look like stalls, and the report
says how many of them could raise a false alarm at all. Two cruder oracles
run on the same snapshots for comparison. A blind test set was written from a
brief and the PostgreSQL documentation, without access to Interlock's code,
cases or results, then checked separately in plain psql, and committed
before Interlock ran on it; its single run is published as it came out.
Planted bugs check that the tests can fail.
