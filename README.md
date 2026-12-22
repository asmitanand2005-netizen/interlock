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
a session that could have gone on. The default, 2, covers every stall in the
corpus, all of which need one switch. The number of schedules grows quickly
with sessions and statements: a complete search at k = 2 of the corpus's safe
controls ran from 4 to 286 schedules. Run `explore -all` once to see how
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
for another reason, or it is done. (The blind tests were run before this rule;
their scores counted refuted findings as false alarms and stay as they were.)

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

## The corpus

`corpus/` holds 40 workloads, each labelled with the result it should give.
`make corpus` runs them all and compares; a run takes 7 to 10 minutes.

| Folder | Workloads |
| --- | --- |
| `corpus/stall/catalog` | 10 common migration patterns, written the unsafe way |
| `corpus/stall/incident` | 3 cases modelled on public write-ups, linked in each file |
| `corpus/stall/noisy` | the 10 patterns with random unrelated statements added, from fixed seeds |
| `corpus/safe/forms` | the same 10 patterns, written the safe way |
| `corpus/safe/negatives` | 7 cases that look like a stall but are not one |

A stall counts as found only if Interlock reports the expected problem with the
expected cause. Every different finding on the way is put through the
experiment above, and the totals are printed. This is a regression set: it
shows that known cases still work, not how many real migrations Interlock would
catch. Only 5 of the 17 safe workloads make the app wait for the migration at
all, so the other 12 could not raise a false stall alarm.

## Evaluation

`make eval` runs everything fixed in `eval.yaml` and writes
`results/eval.json` and `results/eval.md`, which has every table. The run in
`results/` is from commit `2953c13` on PostgreSQL 16.16 and took 48 minutes.
`eval.yaml` gained its `reduce` section after the first run, so the whole
evaluation was run again; the bound, budget, seeds and squawk rules never
changed.
Every search used k <= 2 and a budget of 1000 schedules.

| Measure | Result |
| --- | --- |
| Stall workloads found, with the labelled finding and mechanism | 23 of 23 |
| False alarms on safe controls | 0 of 17 |
| Safe controls where a false alarm was possible at all (an app statement waited for the migration) | 5 of 17 |
| Same snapshots, cruder oracle "any app statement waits": false alarms | 6 of 17 |
| Same snapshots, cruder oracle "an app statement waits for the migration": false alarms | 5 of 17 |
| Findings confirmed by taking the migration out | 38 of 38 |
| Measured hold agreeing with the workload | 63 of 63 statements |
| Prefix replays, all matching | 7145 (41153 steps compared) |
| Median reset, `FILE_COPY` / `WAL_LOG` | 16.2 ms / 19.5 ms |

**Bounded search against random scheduling**, on the 10 noisy variants.
Random scheduling ran 300 seeded schedules on each. Bounded search stopped at
its first hit and ran under 20 seeded session orders, since which schedule it
tries first depends on that order. A hit is a schedule that shows the labelled
finding.

| Variant | Random: hits of 300 (95% interval) | Bounded: schedules to the first hit, median (range) over 20 orders |
| --- | --- | --- |
| 01 add column | 1 (0.001 to 0.019) | 90.5 (26 to 155) |
| 02 volatile default | 83 (0.229 to 0.330) | 17.0 (8 to 19) |
| 03 create index | 59 (0.156 to 0.245) | 15.0 (10 to 33) |
| 04 drop index | 13 (0.025 to 0.073) | 64.5 (26 to 103) |
| 05 change column type | 34 (0.082 to 0.154) | 17.0 (13 to 47) |
| 06 set not null | 56 (0.147 to 0.235) | 4.0 (3 to 4) |
| 07 add check | 85 (0.235 to 0.337) | 7.0 (3 to 7) |
| 08 add foreign key | 0 (0.000 to 0.013) | 27.0 (12 to 47) |
| 09 hold one table, wait on another | 47 (0.120 to 0.202) | 43.0 (17 to 68) |
| 10 two DDLs in one transaction | 168 (0.503 to 0.615) | 12.0 (3 to 12) |

Bounded search found every variant under every order, always at k = 1.
Random scheduling found 9 of the 10, and on 7 of them (02, 03, 04, 05, 07,
09, 10) its expected schedules to a hit (1/p) were fewer than bounded search's
median, as Thomson, Donaldson and Betts (SCTBench, 2016) found for random
scheduling on other programs. What bounded search adds is the guarantee: a search
that completes with no failure means no schedule within k preemptions stalls.
On variant 08 random scheduling found nothing in 300 schedules.

**Reduction.** Each noisy variant's confirmed finding was shrunk by delta
debugging over statements, keeping the finding's primary edge and one of its
holders, with a `BEGIN` and its `COMMIT` removed together. Median 12
statements before, 2 after. A fresh search of each reduced workload, with no
schedule, found the same finding again in 10 of 10. The result matched the
catalog case the variant was generated from in 3 of 10. In the other 7 the
catalog case turned out not to be the minimum for that finding, for one or
more of three reasons: the blocked `INSERT` needed no transaction around it,
the finding the search met first had a generated `SELECT` as its victim, or a
single statement in the migration's transaction was enough to hold the
lock. `interlock reduce`
does the same for any reproduction file.

**squawk 2.75.0 on the same migrations.** It gave a lock warning on 23 of 23
stall workloads and on 7 of 17 safe controls. Three extra workloads in
`eval/traffic`, where the answer depends on the traffic, show the
difference: a `CREATE INDEX` on a table with only readers (squawk warns,
nothing waits), two instant `ADD COLUMN`s with `lock_timeout` in one
transaction (squawk gives no lock warning, a write waits for the held lock),
and a foreign key whose stall lands on the parent table. Interlock gave the
labelled answer on all three.

**Blind tests.** Three sets of fourteen workloads, each written from a brief
and the PostgreSQL documentation, without access to Interlock's code, cases
or results, then checked separately in plain `psql`, and committed before
Interlock's single scored run on them.

*First set* (`blind/`, commit `a15886a`). The single run gave no
score: Interlock's loader refused case 12, whose session ends inside an open
transaction, which the brief had wrongly said was allowed, and `corpus` stops
at the first file it refuses. Run afterwards one file at a time on the same
commit, reported apart from that score: the 13 other cases all gave the
labelled answer, 7 of 7 stalls and 6 of 6 safe, with a false alarm possible
in each of the 6. Details in `blind/RESULT.md`.

*Second set* (`blind2/`, commit `81d276b`, after the brief was corrected
against the loader; all 14 loaded). Score: **10 of 14**. All 7 stalls were
found with the labelled finding and mechanism, and confirmed. 3 of the 7 safe
workloads passed; in all 7 an app statement waited for the migration, so a
false alarm was possible in each. The 4 false alarms: three cases where an
app statement queued behind the migration would also wait for another
session's row lock (Interlock reported a queue stall, and its own
confirmation then found it not caused by the migration, but any finding on a
safe workload counts), and one `CREATE INDEX CONCURRENTLY` case where
Interlock reported and confirmed a deadlock that the answer says cannot form.
Examined later in plain `psql`, that deadlock is real and the answer was
wrong; the score stays as published. Details in `blind2/RESULT.md`.

*Third set* (`blind3/`, the same commit `81d276b`, written after the second
set's result with new situations to cover: advisory locks, row-change waits,
lock upgrades, triggers, views, partitions, foreign keys, concurrent index
builds, long app statements, isolation levels). Score: **11 of 14**. All 6
stalls were found and confirmed; 5 of the 8 safe workloads passed, and in all
8 an app statement waited for the migration. The 3 false alarms repeat the
second set's two kinds: two row-lock cases (not confirmed by Interlock
itself, but counted), and a `CREATE INDEX CONCURRENTLY` case with
`lock_timeout` where Interlock again reported and confirmed a deadlock the
answer says cannot form (real, as for the second set; the score stays).
Details in `blind3/RESULT.md`.

**Later result, after the fixes that followed v0.1.0** (commit `2b49faa`,
reported apart from the blind scores, which do not change): run again with
the files unchanged, the second set gives 12 of 14 by its answers and the
third 13 of 14. The row-lock false alarms now pass, refuted by confirmation.
The one case still counted against Interlock in the third set, and one of
the two in the second, is the `CREATE INDEX CONCURRENTLY` deadlock, which is
real (the answers were wrong); the other in the second set broke with an
engine error, a replay that differed because one step released two sessions
that then raced for the same row. Details at the end of each `RESULT.md`.

**Differential test.** `scripts/difftest` generates random small workloads
(a brief migration statement, optionally with `lock_timeout`, and one or two
app sessions of reads, `FOR UPDATE`, `FOR SHARE`, updates and inserts) and
judges each a second way that never reads `pg_locks`: it runs every schedule
on real connections, calls a statement blocked when it has not returned
within 150 ms, and compares with the same schedule run without the
migration. On 60 workloads (seed 1) it agreed with Interlock on all 60. The
same 60 against v0.1.0 disagreed on one, a row lock both app sessions want,
which v0.1.0 counted as a stall although its own confirmation refuted it;
that is the false alarm the blind tests found, fixed since. It covers the
lock queue, row locks and deadlocks, not long holds, which need big tables
before timing can see them.

**Real-time judge.** `scripts/realtime` covers what the differential test
cannot: it grows a workload's tables to 5 million rows, starts the sessions
at chosen moments and lets them run at full speed. The migration never
pauses; an app session pauses only inside a transaction. It measures how long
each app statement waited for a lock, takes off what the same timing shows
without the migration, and calls it a stall when that comes back in 2 of 3
runs. It never reads `pg_locks` and shares neither the holds nor the
classifier with Interlock.

- It shows a stall Interlock passes: a slow `SELECT` with no `BEGIN` holds up
  the `ALTER TABLE`, and an insert waits behind it.
- On the 72 workloads of the corpus (without the noisy copies) and the blind
  sets it agrees with Interlock on 67. It sees no stall in 2 that Interlock
  reports, both two instant statements in one transaction, and 3 could not be
  compared.
- A "safe" from it means only that no timing it played showed a stall.

It takes about a minute for each workload, on a machine doing nothing else.
`-copies 2` runs each app session twice at once, and `-deploy string` sends
the migration as one query, as some tools do.

**Migrations from a real project.** Seven workloads modelled on migrations
Mattermost ships as SQL files, with modelled traffic (`realworld/`): the
three schema changes on `channels` and `channelmembers` stall behind an open
transaction, as expected, and the three concurrent index builds and an early
returning `DO` block pass, as expected. 7 of 7, with the caveat that none of
the four safe ones made an app statement wait.

## Limits

- Only PostgreSQL 16 is supported.
- One migration session and at most three app sessions, each a straight list
  of SQL statements.
- Only table locks are classified. Waits on row locks are reported but never
  fail a schedule, so a backfill is assumed to touch rows no app session
  writes at the same time.
- A pass covers every schedule within the preemption bound (2 by default),
  not every possible schedule.
- The SQL scanner does not understand `E'...'` strings, so they are refused
  in statements and asserts; it splits `BEGIN ATOMIC ... END` function bodies
  and multi-statement rules at their inner semicolons, and does not recognise
  dollar-quote tags with non-ASCII letters.
- A deadlock's cycle is read from PostgreSQL's error detail, which assumes
  English server messages; the locks seen while polling are the fallback.
- A migration has at most one `group` (one transaction of several
  statements), and a migration file at most one `BEGIN` ... `COMMIT` block.
- `retry` is refused for `REINDEX CONCURRENTLY` and `DETACH PARTITION
  CONCURRENTLY`: a cancelled one leaves state behind that Interlock does not
  clean up.
- Reduction is 1-minimal: removing any one more statement loses the finding,
  but a smaller set needing two removals at once can be missed.
- Searches run one at a time; running several in one process is not
  supported.
- The corpus was written alongside the tool. Of the blind tests, the first
  single run gave no score, the second scored 10 of 14 and the third 11 of
  14. Their false alarms were of two kinds: an app statement queued behind
  the migration that would also wait for a row lock (now refuted by
  confirmation and not counted, a later change), and a confirmed deadlock on
  `CREATE INDEX CONCURRENTLY` with `lock_timeout` that later proved real, so
  the answer was wrong (see the evaluation above). One workload from a real
  project would be a stronger test than any of them.
- Time a statement spends without reading a table (`pg_sleep`) is not seen
  when its lock is measured, and an `UPDATE` that reaches many rows through
  an index counts as a small batch.
- When one step releases two app sessions that then want the same row,
  PostgreSQL decides which one goes first, so a replay of the same steps can
  differ. Interlock checks every replay against its first run and stops with
  an engine error when they differ; such a workload cannot be explored, but
  it is never passed.
- Timer settings are refused when a statement's text shows them. A timer
  set out of sight (in a `DO` block, a function's `SET` clause or `setup`)
  is caught only when it cancels an app statement or ends its session,
  which stops the run; that check reads PostgreSQL's English message. The
  checks assume a workload written in good faith: one that catches its own
  timer's error inside a `DO` block can still hide it.
- Every `VACUUM`, `CLUSTER` with no table, and `REINDEX` of a schema,
  database or system without `CONCURRENTLY` are refused. They block the app
  while they work (a plain `VACUUM` blocks an app's `SHARE` lock), and
  Interlock cannot pause inside them. `CREATE INDEX CONCURRENTLY` and `DROP
  INDEX CONCURRENTLY` are run as brief, for the same reason, so an app
  statement that needs a lock they block during the build is missed.
- A statement's hold is measured alone, on the setup, and again after the
  app sessions' schema changes when there are any; long either way counts as
  long, which can raise a false alarm for an order the app never runs. When
  a statement reads one table and holds a strong lock on another, the read
  is paused to see whether the lock is already held, except for another
  session's temporary table, which cannot be paused and counts as long.

## Development

```
make test       # all tests; needs make up
make test-long  # the same, plus the tests that take several minutes
make lint       # golangci-lint, the same version as CI
make fuzz       # fuzz the YAML loader, the SQL scanner and the classifier
make plant      # plant deliberate bugs one by one; a test must catch each
make noise      # write the noisy workloads again from their seeds
make regress    # every check in regressions/, 2 to 3 minutes
make eval SQUAWK=path/to/squawk   # the whole evaluation, about 50 minutes
go run ./scripts/difftest -n 60 -seed 1 -interlock bin/interlock   # random workloads, a second judge
go run ./scripts/realtime -interlock bin/interlock corpus/stall/catalog   # at full speed on big tables, about a minute each
```

The evaluation's squawk comparison used squawk 2.75.0, the release binary
from github.com/sbdchd/squawk; leave `SQUAWK` empty to skip that part.

Tests connect to the database from `make up`; set `INTERLOCK_DSN` to use
another server. They create databases named `interlock_tpl_*` and drop them
again, including any left by a run that was killed. After an intended change
to the explanation text, update the expected output with
`go test ./internal/explain -update`.

| Path | Contents |
| --- | --- |
| `cmd/interlock`, `internal/cli` | the command |
| `internal/workload` | loads and checks workload files |
| `internal/pg` | connections, database copies, lock views |
| `internal/exec` | runs a schedule step by step |
| `internal/explore` | chooses the schedules |
| `internal/reduce` | shrinks a workload to the statements a finding needs |
| `internal/probe` | measures how long a statement holds its lock |
| `internal/oracle` | classifies what a schedule showed |
| `internal/confirm` | takes the migration out to confirm a finding |
| `internal/explain` | writes the explanation |
| `internal/repro` | reads and writes reproduction files |
| `internal/corpus`, `scripts/gennoise` | scores the corpus and generates its noise |
| `internal/eval`, `eval.yaml`, `eval/traffic` | the evaluation, its fixed settings and the traffic-dependent workloads |
| `results/` | the last evaluation run |
| `regressions/`, `migrations/` | a check for each pattern's safe form, and the migration files they read |
| `repros/` | a reproduction file for each catalog and incident stall |
| `blind/`, `blind2/`, `blind3/` | the three blind test sets, their answers and results |
| `scripts/plantbugs` | the deliberate bugs |
| `scripts/difftest` | random workloads judged a second way, by timing |
| `scripts/realtime` | workloads judged at full speed on big tables |
| `realworld/` | workloads modelled on a real project's migrations |
| `docs/DESIGN.md` | why it is built this way |

## License

MIT. See `LICENSE`.
