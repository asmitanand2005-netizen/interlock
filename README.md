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
10 schedules run in 2.323s: 9 passed, 0 gave up safely, 1 failed
FAIL: found at k=1 after 2.323s
schedule: report.1 report.2 migration.1 writer.1 report.3

STALL on table orders, seen after step writer.1
  report     holds  ACCESS SHARE      report.2     SELECT count(*) FROM orders
  migration  waits  ACCESS EXCLUSIVE  migration.1  ALTER TABLE orders ADD COLUMN status text
  writer     waits  ROW EXCLUSIVE     writer.1     INSERT INTO orders (user_id, total) VALUES (1, 10)  <- queued behind the migration
  writer needs only ROW EXCLUSIVE, but PostgreSQL grants locks in queue order and the migration's ACCESS EXCLUSIVE request is ahead of it.
  The migration has no lock_timeout, so the queue lasts until report ends its transaction.
  Fix: set lock_timeout on the migration and allow retries (lock_timeout and retry in the workload), or end report's transaction before migrating.
```

## Try it

You need Go (the version in `go.mod`), Docker and GNU make.

```
make up      # start PostgreSQL 16 in Docker
go run ./cmd/interlock explore examples/add_column_unsafe.yaml
go run ./cmd/interlock explore -all examples/add_column_safe.yaml
make down    # stop it and delete its data
```

The second example is the same change with `lock_timeout` and retries. It
passes in every order tried:

```
80 schedules run in 19.59s: 68 passed, 12 gave up safely, 0 failed
PASS: no failure in any schedule with at most 2 preemptions; search complete (80 schedules)
```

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

- There can be up to three app sessions.
- `migration` also takes `settings` (such as `lock_timeout`), `retry`, and
  `group` for statements that share one transaction.
- `assert` lists queries that must return true at the end.
- Unknown keys are refused, and errors name the file and line.

## How it works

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

| Code | `explore` | `corpus` |
| --- | --- | --- |
| 0 | the search completed and every schedule passed | every result is the expected one |
| 1 | a schedule failed | a stall was missed or a safe workload failed |
| 2 | usage, setup or engine error, or interrupted | the same, for any workload |
| 3 | the budget ran out first (`-budget`, 1000 schedules by default) | the same, for any workload |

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

A stall counts as found only if Interlock reports the expected problem with
the expected cause. This is a regression set: it shows that known cases still
work, not how many real migrations Interlock would catch. Only 5 of the 17
safe workloads make the app wait for the migration at all, so the other 12
could not raise a false stall alarm.

## Limits

- Only PostgreSQL 16 is supported.
- Only table locks are classified. Waits on row locks are reported but never
  fail a schedule.
- Time a statement spends without reading a table (`pg_sleep`) is not seen
  when its lock is measured, and an `UPDATE` that reaches many rows through
  an index counts as a small batch.
- `VACUUM FULL`, `CLUSTER` with no table, and `REINDEX` of a schema, database
  or system without `CONCURRENTLY` are refused. They block the app while they
  work, and Interlock cannot pause inside them.

## Development

```
make test       # all tests; needs make up
make test-long  # the same, plus the tests that take several minutes
make lint       # golangci-lint, the same version as CI
make fuzz       # fuzz the YAML loader, the SQL scanner and the classifier
make plant      # plant deliberate bugs one by one; a test must catch each
make noise      # write the noisy workloads again from their seeds
```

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
| `internal/probe` | measures how long a statement holds its lock |
| `internal/oracle` | classifies what a schedule showed |
| `internal/explain` | writes the explanation |
| `internal/corpus`, `scripts/gennoise` | scores the corpus and generates its noise |
| `scripts/plantbugs` | the deliberate bugs |
