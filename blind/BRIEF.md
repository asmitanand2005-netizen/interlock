# Blind test set: brief for the author

You will write 14 test workloads for a tool that checks whether a PostgreSQL 16 schema migration can stall application traffic. For each one you also write the expected answer and your reasoning from the PostgreSQL 16 documentation. You see only this brief: not the tool's code, its own test cases or any of its results. Your answers are committed before the tool runs on your workloads, and its score on them is published as it comes out.

## What the tool does

A workload has one migration session and one to three application sessions, each a list of SQL statements. The tool runs them against PostgreSQL 16 on a fresh copy of the database for each run, one statement at a time, in many different orders. Each session's own statements always run in their listed order. Orders are explored up to 2 preemptions: a preemption is switching away from a session that could have run its next statement. A statement that has to wait for a lock stays waiting, and other sessions go on until it is granted or the run ends.

A workload is **stall** if, in at least one such order, the migration makes an application statement wait in one of these ways (the "findings"):

- **queue-stall**: the migration is itself waiting for a table lock, and an app statement on that table is queued behind the migration's request. The app statement does not conflict with any lock another app session already holds, so it waits only because of the migration. The migration has no `lock_timeout`.
- **held-lock**: the migration holds a table lock that an app statement needs, and keeps holding it for longer than an instant: during a statement that scans, rewrites or builds (for example a non-concurrent `CREATE INDEX`, `ALTER COLUMN ... TYPE`, `SET NOT NULL` that has to scan, a validating `ADD CONSTRAINT`), across several statements grouped in one transaction, or while it waits for another lock with no `lock_timeout`.
- **deadlock**: PostgreSQL reports a deadlock (error 40P01) and the migration is one of the sessions in the cycle.

A workload is **safe** if no order gives any of these. These are explicitly **not** findings:

- A migration with `lock_timeout` set that waits in the queue: its wait is bounded, and after the timeout it gives up (and retries if `retry` is set). A migration that gives up after its retries is not a finding either.
- An instant lock from a statement that holds its lock only briefly (for example `ADD COLUMN` without a volatile default, or a `NOT VALID` constraint), when that lock cannot be held without bound.
- An app statement that waits only for another app session.
- An app statement queued behind the migration that also conflicts with a lock another app session already holds: it would wait anyway.
- Waits on row locks (for example two sessions updating the same row). Only table-level locks count.
- A deadlock among app sessions only.

For each stall workload, also name the **mechanism**:

- `queue-behind-read`: a queue-stall where the strongest lock the migration waits behind is one a read takes (`SELECT`, including `SELECT ... FOR UPDATE` / `FOR SHARE`).
- `queue-behind-write`: a queue-stall where the migration waits behind a lock a write takes (`INSERT`, `UPDATE`, `DELETE`, or stronger).
- `held-lock`: a held lock kept by its own long statement.
- `held-across-group`: a held lock kept because the migration's statements run in one transaction (`group`).
- `held-while-waiting`: a held lock on one table kept because the migration is waiting for a lock on a different table.
- `deadlock`.

## The file format

YAML, one workload per file. Example:

```yaml
version: 1
name: short-unique-name
setup: |
  CREATE TABLE orders (id bigserial PRIMARY KEY, user_id int, total numeric);
  INSERT INTO orders (user_id, total) SELECT g % 100, g FROM generate_series(1, 1000) g;
migration:
  settings: {lock_timeout: 2s}   # optional; only lock_timeout is allowed
  retry: 3                       # optional; needs lock_timeout; retries after a timeout
  statements:
    - sql: ALTER TABLE orders ADD COLUMN status text
      hold: brief                # brief or long: see below
  # group: [1, 2]                # optional: run migration statements 1 and 2 in ONE transaction
sessions:
  report:
    statements:
      - BEGIN
      - SELECT count(*) FROM orders
      - COMMIT
  writer:
    statements:
      - INSERT INTO orders (user_id, total) VALUES (1, 10)
expect: stall                    # stall or safe
expect_finding: queue-stall      # stall only: queue-stall, held-lock or deadlock
mechanism: queue-behind-read     # stall only: one of the six above
assert:                          # optional, for safe workloads: SQL that must return true after the migration
  - SELECT count(*) = 1 FROM information_schema.columns WHERE table_name = 'orders' AND column_name = 'status'
```

Rules:

- `setup` builds the schema and data once; every run starts from a copy of it.
- Each migration statement runs in its own transaction, unless `group` puts several in one. Do not write `BEGIN` or `COMMIT` in the migration.
- `hold: brief` means the statement holds its lock only for an instant (no table scan, rewrite or build). `hold: long` means it scans, rewrites or builds, so its lock is held while app statements run. State what you expect; the tool measures it and reports any disagreement. `CONCURRENTLY` statements cannot run in a transaction: mark them `brief` and never put them in a `group`.
- App sessions write their own `BEGIN` / `COMMIT`. A session with no `BEGIN` runs each statement as its own transaction. A transaction left open at the end of a session's list is fine; it ends when the run ends.
- At most 3 app sessions. Session names use lower-case letters, digits and `_`; `migration` is reserved.
- A `CREATE INDEX CONCURRENTLY` in a migration with `retry` must name its index.
- Statements must be deterministic: no `random()`, no `now()` or `clock_timestamp()` in anything compared.
- Not allowed: `SET` / `RESET` of any `*_timeout` (only the migration's `lock_timeout` setting), `RESET ALL`, `DISCARD ALL`, `VACUUM FULL`, `CLUSTER`, and `REINDEX` without `CONCURRENTLY`.
- Use only the public schema, plain tables, indexes, constraints, sequences and views. PostgreSQL 16.

## What to write

14 workloads:

- **At least 7 safe workloads in which some app statement really does wait for the migration in some order**, but which are still safe under the definitions above (for example: bounded by `lock_timeout`, an instant lock, the app would wait anyway, a lock mode that does not actually conflict). These are the hard ones: they test whether the tool raises false alarms.
- The rest are stall workloads, spread over different mechanisms and statement types. Do not copy the example above.
- Vary the SQL: different DDL statements, lock modes, `SELECT ... FOR UPDATE`, `LOCK TABLE`, foreign keys, views, partitions, multiple tables. Where the PostgreSQL 16 docs say a statement takes a lock mode, use that.

For each workload, write a comment block at the top of the file:

```yaml
# Expected: stall, queue-stall, queue-behind-read
# Reasoning: <2 to 6 lines: which lock each relevant statement takes, which conflict,
# and the order of statements that shows it (or why no order can). Cite the
# PostgreSQL 16 docs page and section for each lock mode you rely on, for example
# https://www.postgresql.org/docs/16/explicit-locking.html, Table 13.2.>
```

and put the same answer in the `expect`, `expect_finding` and `mechanism` fields. For a safe workload with an app statement that waits for the migration, name that statement and the order in the reasoning.

Name the files `01_<short-name>.yaml` to `14_<short-name>.yaml`.
