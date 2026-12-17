# Interlock

Interlock runs a PostgreSQL schema migration against concurrent application
transactions, finds the interleavings where the migration stalls live traffic
(a DDL waiting in the lock queue with app queries piled up behind it), and
turns each one into a small, replayable regression test.

Status: milestone M1, the step executor. It runs a given schedule one
statement at a time and records the lock state after every step. Choosing
schedules and naming findings come next.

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

## Layout

| Path | What goes there |
| --- | --- |
| `cmd/interlock` | the CLI |
| `internal/workload` | YAML workload loading and validation |
| `internal/pg` | connections, template-database reset, lock snapshots |
| `internal/exec` | step executor: one statement per step, settles on lock state |
| `internal/explore` | bounded DFS and the random baseline |
| `internal/oracle` | stall, deadlock and timeout classification |
| `internal/reduce` | delta debugging with signature matching |
| `internal/explain` | blocking chain text and replay files |
| `corpus/stall`, `corpus/safe` | test workloads |
| `regressions` | replay files CI runs |
| `results` | evaluation output |

Only PostgreSQL 16 is supported.
