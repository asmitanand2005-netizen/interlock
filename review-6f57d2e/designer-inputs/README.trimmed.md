# Interlock

Interlock finds the moments when a PostgreSQL migration stalls your
application, before you run it in production.

Adding a column takes an instant. But if one transaction has the table open,
the `ALTER TABLE` waits for it, and every later query on that table waits
behind the `ALTER TABLE`. Whether this happens depends on timing, so a test
that runs the migration once will usually miss it.

Interlock runs the migration and your app's transactions on a real
PostgreSQL 16, one statement at a time, and tries the different orders. When
one of them stalls, it shows the order and who waits for whom:

```
$ go run ./cmd/interlock explore examples/add_column_unsafe.yaml
...
10 schedules run in 2.709s: 9 passed, 0 gave up safely, 1 failed
FAIL: found at k=1 after 2.505s
schedule: report.1 report.2 migration.1 writer.1 report.3

STALL on table orders, seen after step writer.1
  report     holds  ACCESS SHARE      report.2     SELECT count(*) FROM orders
  migration  waits  ACCESS EXCLUSIVE  migration.1  ALTER TABLE orders ADD COLUMN status text
  writer     waits  ROW EXCLUSIVE     writer.1     INSERT INTO orders (user_id, total) VALUES (1, 10)  <- queued behind the migration
  writer needs only ROW EXCLUSIVE, but PostgreSQL grants locks in queue order and the migration's ACCESS EXCLUSIVE request is ahead of it.
  The migration has no lock_timeout, so the queue lasts until report ends its transaction.
  Fix: set lock_timeout on the migration and allow retries (lock_timeout and retry in the workload), or end report's transaction before migrating.
...
queue-stall: CONFIRMED: with the migration taken out at this point (its wait was cancelled), writer.1 went through; sessions that were not waiting stayed as they were
```

The last line is an experiment, not a guess: Interlock ran the same order
again, took only the migration out, and the app went on.

## Try it

You need Go (the version in `go.mod`), Docker and GNU make.

```
make demo    # start PostgreSQL 16 in Docker and explain the stall above
go run ./cmd/interlock explore -all examples/add_column_safe.yaml
make down    # stop it and delete its data
```

The database listens on port 5432, so stop a local PostgreSQL first, or the
container cannot start.

To install the command instead of using `go run`:

```
go install github.com/asmitanand2005-netizen/interlock/cmd/interlock@latest
```

**Your own server.** Interlock connects to `postgres://interlock:interlock@localhost:5432/interlock`
by default; set `INTERLOCK_DSN` or pass `-dsn` to use another. Use a
throwaway server, never one with data you keep: Interlock creates databases
named `interlock_tpl_*`, copies them for every schedule and force-drops them.
It needs PostgreSQL 16, a role that can create databases, and `autovacuum`
off (a background worker taking locks would make waits timing-dependent;
Interlock stops with an error if it sees one). `fsync` and
`synchronous_commit` off make it faster. `docker-compose.yml` has all of
this.

The second example is the same change with `lock_timeout` and retries. It
passes in every order tried:

```
80 schedules run in 22.089s: 68 passed, 12 gave up safely, 0 failed
PASS: no failure in any schedule with at most 2 preemptions; search complete (80 schedules)
```

## Keep it from coming back

Save the stall and replay it later:

```
go run ./cmd/interlock explore -o stall.yaml examples/add_column_unsafe.yaml
go run ./cmd/interlock replay stall.yaml
```

`stall.yaml` holds the workload and the exact order of steps up to the stall.
An existing file is never overwritten;
`examples/add_column_reproduction.yaml` is one.

To guard the fix, write a workload with the app sessions, read the migration
from the file you deploy, pin the search, and run `check` in CI:

```yaml
migration:
  file: ../migrations/01_add_column.sql   # relative to this file
  retry: 3
check: {k: 2, budget: 200}
```

```
go run ./cmd/interlock check regressions/01_add_column.yaml
go run ./cmd/interlock check regressions     # every .yaml file in the folder
```

The file is read as a deploy runs it: `SET lock_timeout` before the first
statement becomes the timeout, one `BEGIN` ... `COMMIT` block runs as one
transaction, and every other statement runs on its own. `check` searches again
instead of replaying, because a fix changes the migration's steps. It fails if
any order stalls, if a run breaks, and if the budget is too small for the
search to complete. For a folder it exits with the most serious code.

`regressions/` holds a check for each of the ten patterns' safe forms, reading
`migrations/`; `make regress` runs them. `.github/workflows/interlock-check.yml`
runs them in CI, and is written to be copied into another repository: set
`CHECKS` to your folder of workloads. `repros/` holds a reproduction file for
each stall in the catalog and incident groups, which CI replays.

## Write a workload

A workload is a YAML file with the tables, the migration and what the app
does at the same time:

```yaml
version: 1
name: add-column-unsafe
setup: |
  CREATE TABLE orders (id bigserial PRIMARY KEY, user_id int NOT NULL, total numeric);
migration:
  statements:
    - sql: ALTER TABLE orders ADD COLUMN status text
sessions:
  report:
    statements:
      - BEGIN
      - SELECT count(*) FROM orders
      - COMMIT
  writer:
    statements:
      - INSERT INTO orders (user_id, total) VALUES (1, 10)
```

- There can be up to three app sessions. Each must end every transaction it
  opens (`COMMIT` or `ROLLBACK`); a session left inside one is refused.
- `migration` also takes `settings` (such as `lock_timeout`), `retry`, and
  `group` for statements that share one transaction. Or `file:` names the SQL
  script instead: `SET lock_timeout` (quoted, or a whole number of
  milliseconds) must come before the first statement, and the script may hold
  one `BEGIN` ... `COMMIT` block. `ROLLBACK`, savepoints, `AND CHAIN` and
  `E'...'` strings are refused rather than guessed.
- `assert` lists queries that must return true at the end.
- `check` pins the search for `interlock check`.
- Real timers are refused: no `statement_timeout`, `idle_in_transaction_session_timeout`
  or other `*_timeout` in settings or statements. Only the migration's
  `lock_timeout` is accepted (a value PostgreSQL rounds to 0, which means no
  timeout, is refused), and Interlock plays it as a step.
- Every app statement must succeed in every order. One that fails for a
  reason other than a lock or concurrency outcome (a typo, a missing column,
  a duplicate key) stops the run with an error, since it does not do what
  the workload says; a data error the session rolls back after is accepted.
- Unknown keys are refused, and errors name the file and, where there is
  one, the line.

Every key and rule is in [`docs/WORKLOAD.md`](docs/WORKLOAD.md).

**Where the sessions come from.** You write them: the app's transactions
that touch the tables the migration changes, kept to the statements that
take locks, such as a report that reads in a transaction, a writer, and a
job that locks rows. Interlock does not capture traffic. A session stands
for a kind of transaction, not for every connection.

**Choosing k and budget.** k is the most times a schedule switches away from
a session that could have gone on. The default is 2. The number of schedules grows quickly
with sessions and statements. Run `explore -all` once to see how
many a workload needs, and give `check` a budget above that, so a search that
stops short fails instead of passing.

## How it works

```mermaid
flowchart LR
  W[workload.yaml<br/>schema, migration, app sessions] --> L[loader]
  M[migration .sql] -.-> L
  L --> P[probe<br/>measures each lock hold]
  P --> S[scheduler<br/>bounded DFS or random]
  S -->|next schedule| X[executor<br/>fresh database per schedule,<br/>one step at a time]
  X -->|lock state after each step| O[oracle<br/>queue stall, held lock, deadlock]
  O -->|outcome| S
  O -->|finding| C[confirm<br/>replay, take the migration out]
  C --> E[explanation and<br/>reproduction file]
  E --> R[reduce<br/>delta debugging]
  E --> K[check in CI<br/>search the fixed migration]
```

Why each piece works the way it does is in `docs/DESIGN.md`.

**One statement at a time.** Interlock sends a statement, waits until it
returns or is waiting for a lock, records the locks, then sends the next one.
A `lock_timeout` is played as a step of its own, so no real timer decides the
result. Every order starts from a fresh copy of the database.

**A bounded search.** An order of steps is called a schedule. Interlock first
runs the schedules that never leave a session while it could still go on
(k = 0), then those that do it once (k = 1), and so on up to `-k`, 2 by
default. When the search completes, a pass covers every schedule within that
bound.

**Measured locks.** A catalog change holds its lock for an instant. A scan or
rewrite holds it for as long as the table is big. Interlock finds out which
one a statement is by running it alone on a copy and checking whether
PostgreSQL scanned a table or wrote a new file. Small test tables are enough.

**Confirmed by experiment.** For each finding, Interlock replays the same steps
up to the stall on a fresh database and takes the migration out: it cancels the
migration's wait or rolls its transaction back. The finding is confirmed if the
stuck app statement then finishes and every session that was not waiting is
unchanged, locks included. A deadlock takes two runs: one shows it again, and
in the other the migration is taken out just before the step that closed the
circle, and the app sessions must finish without it. A finding that fails this
is still reported, as not confirmed and with the reason. When the reason is
that the app statement still waits with the migration gone, for another app
session (it needs a row that session has locked, say), the finding is refuted
and does not count: a schedule whose findings are all refuted is not a
failure. Any other unconfirmed finding still counts. The search does not stop
at an unconfirmed finding: it goes on until one is confirmed, a schedule fails
for another reason, or it is done.

**What fails a schedule:**

| Result | Meaning |
| --- | --- |
| queue stall | the app queues behind a migration that waits with no `lock_timeout` |
| held lock | the migration keeps a lock the app needs during a scan, a rewrite, the rest of its transaction or another wait |
| deadlock | the migration is part of one |
| failed run | a session never finishes, the migration does not complete, or an `assert` is not true |

A wait that `lock_timeout` ends is counted but is not a failure. If the
migration runs out of retries and nothing stalled, the schedule "gave up
safely".

**Exit codes:**

| Code | `explore`, `check` | `replay` | `corpus` |
| --- | --- | --- | --- |
| 0 | the search completed and every schedule passed | the finding showed up again and was confirmed | every result is the expected one |
| 1 | a schedule failed, also when its finding was not confirmed, unless every finding in it was refuted | it did not | a stall was missed, a safe workload failed or a finding was not confirmed and not refuted |
| 2 | usage, setup or engine error, or interrupted | the same | the same, for any workload |
| 3 | the budget ran out first (1000 schedules unless set) | | the same, for any workload |

