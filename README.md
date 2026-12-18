# Interlock

Interlock runs a PostgreSQL schema migration against concurrent application
transactions, finds the interleavings where the migration stalls live traffic
(a DDL waiting in the lock queue with app queries piled up behind it), and
turns each one into a small, replayable regression test.

Status: milestones M1 to M3. The step executor runs a schedule one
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

Workload files start with `version: 1`. Unknown keys are refused, and
errors name the file and line.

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
| `internal/oracle` | stall, deadlock and timeout classification |
| `internal/reduce` | delta debugging with signature matching |
| `internal/explain` | blocking chain text and replay files |
| `examples` | the add-column example, unsafe and safe |
| `corpus/stall`, `corpus/safe` | test workloads |
| `scripts/plantbugs` | plants deliberate bugs and checks a test catches each (`make plant`) |
| `regressions` | replay files CI runs |
| `results` | evaluation output |

Only PostgreSQL 16 is supported.
