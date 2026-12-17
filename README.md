# Interlock

Interlock runs a PostgreSQL schema migration against concurrent application
transactions, finds the interleavings where the migration stalls live traffic
(a DDL waiting in the lock queue with app queries piled up behind it), and
turns each one into a small, replayable regression test.

Status: milestone M0 (setup). Nothing is detected yet.

## Requirements

- Go (version in `go.mod`)
- Docker Desktop (for PostgreSQL 16)
- GNU make

## Run the tests

```
make up     # start PostgreSQL 16 in Docker and wait until it is ready
make test   # go test ./...
make down   # stop it and delete its data
```

The tests connect to `postgres://interlock:interlock@localhost:5432/interlock`.
Set `INTERLOCK_DSN` to use another server.

## Layout

| Path | What goes there |
| --- | --- |
| `cmd/interlock` | the CLI |
| `internal/workload` | YAML workload loading and validation |
| `internal/pg` | connections, template-database reset, lock snapshots |
| `internal/exec` | step executor (done or blocked poll) |
| `internal/explore` | bounded DFS and the random baseline |
| `internal/oracle` | stall, deadlock and timeout classification |
| `internal/reduce` | delta debugging with signature matching |
| `internal/explain` | blocking chain text and replay files |
| `corpus/stall`, `corpus/safe` | test workloads |
| `regressions` | replay files CI runs |
| `results` | evaluation output |

Only PostgreSQL 16 is supported.
