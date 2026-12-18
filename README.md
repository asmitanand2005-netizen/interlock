# Interlock

Interlock runs a PostgreSQL schema migration against concurrent application
transactions, finds the interleavings where the migration stalls live traffic
(a DDL waiting in the lock queue with app queries piled up behind it), and
turns each one into a small, replayable regression test.

Status: milestones M1 to M3 and the corpus of M4. The step executor runs a schedule one
statement at a time and records the lock state after every step; the oracle
names what it saw (queue stall, held lock, deadlock, and the bounded forms
that are not findings) and prints each one as a blocking chain; bounded
search chooses the schedules.

## Explore a workload

```
go run ./cmd/interlock explore examples/add_column_unsafe.yaml
go run ./cmd/interlock explore -all examples/add_column_safe.yaml
```

`explore` runs depth-first search over the workload's schedules with a
preemption bound k = 0, then 1, up to `-k` (default 2): k counts switches
away from a session that could still run. It prints how many schedules each
bound took and whether it finished, then the verdict. Every schedule runs on
a fresh copy of the setup and replays its prefix; a replay that sees
anything different from the first run of that prefix stops the search as an
engine error.

A schedule passes when nothing stalls, every session finishes, the
migration completes and every `assert` holds. With `lock_timeout` and
`retry`, a schedule where the timeout fired more often than `retry` allows
may end with the migration given up: that is counted as "gave up safely",
not as a failure, since `lock_timeout` promises no stall rather than
completion.

| Exit code | Meaning |
| --- | --- |
| 0 | the search completed and every schedule passed |
| 1 | a schedule failed; the first one is explained |
| 2 | usage, setup or engine error, or interrupted |
| 3 | the budget (`-budget`, default 1000 schedules) ran out first |

### How long a lock is held

A catalog change holds its lock for an instant; one that scans or rewrites a
table holds it for as long as the table is big. Interlock measures which it
is, instead of trusting the file or guessing from the SQL: before exploring,
it runs each migration statement in order, alone, on a copy of the setup, and
looks for a new relation file (a rewrite) and for higher scan counters. The
result does not depend on how many rows the test data has. A `hold:` in the
file is only a stated expectation, and `explore` and `corpus` report every
one the measurement contradicts. A statement that fails when run alone
cannot be measured; it falls back to the stated hold, then to a guess.

Limits: time spent without reading a table (`pg_sleep`) is not seen, and an
`UPDATE` that reaches many rows through an index counts as a small batch.
`VACUUM FULL`, a bare `CLUSTER` and `REINDEX` of a whole schema or database
without `CONCURRENTLY` are refused (exit 2): they block the app while they
work, but cannot run in a transaction, so there is no point at which the
engine could pause them to show it.

Workload files start with `version: 1`. Unknown keys are refused, and
errors name the file and line.

## The corpus

```
make corpus                                        # all 40 workloads
go run ./cmd/interlock corpus corpus/stall/catalog # one group
```

`corpus` explores every workload in a folder and compares what it finds with
the result its file expects.

| Folder | Workloads |
| --- | --- |
| `corpus/stall/catalog` | 10 migration patterns in their unsafe form |
| `corpus/stall/incident` | 3 cases modelled on public write-ups, each linked in its file |
| `corpus/stall/noisy` | 10 generated variants: a catalog case with random unrelated statements added |
| `corpus/safe/forms` | the same 10 patterns in their safe form |
| `corpus/safe/negatives` | 7 cases that look like a stall but are not one |

Each line shows the expected and the found result, the bound k where it was
found, how many schedules ran at each k, and whether the search completed. A
stall counts as found only when both the finding and its mechanism (queued
behind a read or a write, held lock, held while waiting for another table,
held across a group, deadlock) are the expected ones; the search goes on past any other failure and reports it. The
expected results never reach the search itself. For the safe workloads it
also counts in how many an app statement waited for the migration at all: the
others could not have raised an alarm.

It exits 0 when every result is the expected one, 1 on a miss or a false
alarm, 2 when a workload could not be run, and 3 when a search ran out of
budget. The noisy variants come from fixed seeds (`make noise` writes the
same files again).

## Requirements

- Go (version in `go.mod`)
- Docker Desktop (for PostgreSQL 16)
- GNU make

## Run the tests

```
make up           # start PostgreSQL 16 in Docker and wait until it is ready
make test         # go test ./...
make lint         # golangci-lint (same version as CI)
make fuzz         # fuzz the YAML loader, SQL scanner and oracle, 2 minutes each
make bench-reset  # time a database reset, FILE_COPY vs WAL_LOG
make down         # stop it and delete its data
```

The image is pinned by digest in `docker-compose.yml` and CI. The server
runs with `fsync`, `synchronous_commit` and `autovacuum` off: the data is
disposable, and autovacuum would take table locks at unpredictable times.

The tests connect to `postgres://interlock:interlock@localhost:5432/interlock`.
Set `INTERLOCK_DSN` to use another server. The explanation's golden files
are in `internal/explain/testdata/golden`; after an intended change to the
text, rewrite them with `go test ./internal/explain -update` and review the
diff.

Every database the tests create is named `interlock_tpl_*`. A test run that
is killed can leave some behind; the next test run drops them before it
starts, unless another Interlock process is connected at that moment (its
databases may be in use), in which case a later run does it. After each test
package, a check fails it if goroutines, `interlock_tpl_*` databases or
`interlock:*` connections were left behind.

## Layout

| Path | What goes there |
| --- | --- |
| `cmd/interlock`, `internal/cli` | the CLI |
| `internal/workload` | YAML workload loading and validation |
| `internal/pg` | connections, template-database reset, lock snapshots |
| `internal/exec` | step executor: one statement per step, settles on lock state |
| `internal/explore` | bounded DFS and the random baseline |
| `internal/probe` | measures how long each migration statement holds its lock |
| `internal/corpus` | runs the corpus against its labels; the noise generator |
| `internal/oracle` | stall, deadlock and timeout classification |
| `internal/reduce` | delta debugging with signature matching |
| `internal/explain` | blocking chain text and replay files |
| `examples` | the add-column example, unsafe and safe |
| `corpus/stall`, `corpus/safe` | test workloads |
| `scripts/plantbugs` | plants deliberate bugs and checks a test catches each (`make plant`) |
| `regressions` | replay files CI runs |
| `results` | evaluation output |

Only PostgreSQL 16 is supported.
