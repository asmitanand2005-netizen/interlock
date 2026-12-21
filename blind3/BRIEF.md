# Blind test set: brief

Write 14 test workloads for a tool that checks whether a PostgreSQL 16 schema migration can stall application traffic, each with its expected answer and the reasoning for it from the PostgreSQL 16 documentation. This brief and the PostgreSQL documentation are the only inputs: not the tool's code, its own test cases, any earlier test set or any of its results. The answers are committed before the tool runs on the workloads, and its score on them is published as it comes out.

## What the tool does

A workload has one migration session and one to three application sessions, each a list of SQL statements. The tool runs them against PostgreSQL 16.16 on a fresh copy of the database for each run, one statement at a time, in many different orders. Each session's own statements always run in their listed order. Orders are explored up to 2 preemptions: a preemption is switching away from a session that could have run its next statement. A statement that has to wait for a lock stays waiting, and other sessions go on until it is granted or the run ends.

A workload is **stall** if, in at least one such order, the migration makes an application statement wait in one of these ways (the "findings"):

- **queue-stall**: the migration is itself waiting for a table lock, and an app statement on that table is queued behind the migration's request. The app statement would not wait at all without the migration: it does not conflict with any lock (table, row or advisory) another app session already holds. The migration has no `lock_timeout`.
- **held-lock**: the migration holds a table lock that an app statement needs, and keeps holding it for longer than an instant: during a statement that scans, rewrites or builds (for example a non-concurrent `CREATE INDEX`, `ALTER COLUMN ... TYPE`, `SET NOT NULL` that has to scan, a validating `ADD CONSTRAINT`), across several statements grouped in one transaction, or while it waits, with no `lock_timeout`, for another lock or for other transactions to finish.
- **deadlock**: PostgreSQL reports a deadlock (error 40P01) and the migration is one of the sessions in the cycle.

A workload is **safe** if no order gives any of these. These are explicitly **not** findings:

- A migration with `lock_timeout` set that waits in the queue: its wait is bounded, and after the timeout it gives up (and retries if `retry` is set). A migration that gives up after its retries is not a finding either.
- A brief statement's lock held while that statement waits for another lock with `lock_timeout` set: the wait, and so the hold, is bounded.
- An instant lock from a statement that holds its lock only briefly (for example `ADD COLUMN` without a volatile default, or a `NOT VALID` constraint), when that lock cannot be held without bound.
- An app statement that waits only for another app session.
- An app statement queued behind the migration that would also wait for a lock another app session already holds (a table, row or advisory lock): it would wait anyway.
- Waits on row locks alone (for example two sessions updating the same row).
- A deadlock among app sessions only.

`lock_timeout` never makes a held lock safe on its own: it bounds waiting, not holding. A lock held during a statement that scans, rewrites or builds, or across a group, is a finding with or without `lock_timeout`.

`CREATE INDEX CONCURRENTLY` and `DROP INDEX CONCURRENTLY` run outside a transaction, and the tool treats their own work as brief (it cannot pause inside them). What counts is their waits: while one waits for other transactions to finish, it holds its lock (SHARE UPDATE EXCLUSIVE for `CREATE INDEX CONCURRENTLY`); an app statement that needs a conflicting lock then waits for the migration, which is a held lock (mechanism `held-lock`) with no `lock_timeout`, and not a finding with one. Check in the documentation which transactions it waits for: it does not wait for every open transaction.

For each stall workload, also name the **mechanism**. The finding and mechanism must pair exactly as listed:

- `queue-behind-read` (queue-stall): the strongest lock the migration waits behind, among the sessions it waits for on that table, is one a read takes: ACCESS SHARE or ROW SHARE (`SELECT`, including `SELECT ... FOR UPDATE` / `FOR SHARE`).
- `queue-behind-write` (queue-stall): one of the sessions the migration waits behind holds ROW EXCLUSIVE or stronger on that table (`INSERT`, `UPDATE`, `DELETE`, or stronger). A session that both read and wrote the table counts as a write.
- `held-while-waiting` (held-lock): the migration holds the lock the app needs on one table while it waits for a table lock on a different table.
- `held-across-group` (held-lock): otherwise, the lock is held by a statement in the migration's `group`, including a statement that scans or rewrites inside the group.
- `held-lock` (held-lock): otherwise: a lock kept by its own long statement, or held while waiting for other transactions to finish.
- `deadlock` (deadlock).

## The file format

YAML, one workload per file, named with a lower-case `.yaml` extension. Example:

```yaml
version: 1
name: short-unique-name
setup: |
  CREATE TABLE orders (id bigserial PRIMARY KEY, user_id int, total numeric);
  INSERT INTO orders (user_id, total) SELECT g % 100, g FROM generate_series(1, 1000) g;
migration:
  settings: {lock_timeout: 2s}   # optional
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
assert:                          # optional: SQL that must return true after the migration
  - SELECT count(*) = 1 FROM information_schema.columns WHERE table_name = 'orders' AND column_name = 'status'
```

### Rules the tool checks when it loads the files

Breaking any of these stops the whole run before any workload is evaluated, so follow each one exactly:

- `version: 1`, a non-empty `name`, at least one and at most 3 app sessions, each with at least one statement.
- `expect` is required. With `expect: stall`, both `expect_finding` and `mechanism` are required; with `expect: safe`, leave both out.
- Session names use lower-case letters, digits and `_`, start with a letter, and `migration` is reserved.
- Each list item is exactly one SQL statement: no `;`-separated pairs in one item.
- **Every app session must end every transaction it opens.** A `BEGIN` (or `START TRANSACTION`) must be followed later in the same session by `COMMIT` or `ROLLBACK` (or `END` / `ABORT`). A session whose list ends inside an open transaction is refused. To show a transaction that stays open while other things happen, put its `COMMIT` last in that session's list: the tool still explores the orders in which the other sessions run before it.
- `COMMIT` or `ROLLBACK` without a `BEGIN` before it is refused, and so is a `BEGIN` while a transaction is already open. `SAVEPOINT`, `RELEASE` and `ROLLBACK TO` only inside an open transaction. `COMMIT AND CHAIN` and `ROLLBACK AND CHAIN` leave a transaction open, so they cannot end one. No two-phase commit (`PREPARE TRANSACTION`, `COMMIT PREPARED`, `ROLLBACK PREPARED`).
- A session with no `BEGIN` runs each statement as its own transaction.
- Each migration statement runs in its own transaction, unless `group` puts several consecutive ones in one (`group: [2, 3]`, statement numbers from 1, in order). Only one `group` per migration. No transaction control in the migration's statements: no `BEGIN`, `START TRANSACTION`, `COMMIT`, `END`, `ROLLBACK`, `ABORT`, `SAVEPOINT` or `RELEASE`.
- `hold: brief` means the statement holds its lock only for an instant (no table scan, rewrite or build); `hold: long` means it scans, rewrites or builds, so its lock is held while app statements run. It is optional: state what you expect, and the tool measures it and reports any disagreement.
- Statements PostgreSQL refuses inside a transaction block (`CREATE INDEX CONCURRENTLY`, `DROP INDEX CONCURRENTLY`, `REINDEX ... CONCURRENTLY`, `DETACH PARTITION ... CONCURRENTLY`, every `VACUUM`, and similar) can never be `hold: long` and never be in a `group`.
- Migration `settings`: use only `lock_timeout`, a whole number with a unit (`ms`, `s`, `min`, `h`), at least `1ms` and below 24 days, such as `2s` or `500ms`. No `us` values and no fractions of a millisecond. `retry` (a number) needs `lock_timeout`. With `retry`, a `CREATE INDEX CONCURRENTLY` must name its index, and `REINDEX ... CONCURRENTLY` or `DETACH PARTITION ... CONCURRENTLY` cannot be used at all.
- Not allowed in any statement: `SET`, `SET LOCAL` or `RESET` of any `*_timeout` (in any spelling, quoted names such as `SET "statement_timeout"` included), `set_config` of one, `RESET ALL`, `DISCARD ALL`.
- No `E'...'` strings in any statement or `assert` (they are fine in `setup`). Dollar-quote tags in plain ASCII letters only.
- `assert` items are single queries that return one true or false value, with balanced parentheses.
- Unknown keys are refused.

### Rules checked only when the workload runs

Breaking one of these makes that workload an error (it counts as a miss for the tool, but it also wastes the workload):

- Not allowed in the migration: `VACUUM FULL`, `CLUSTER` with no table, and `REINDEX` of a schema, database or system without `CONCURRENTLY`.
- `setup` runs as one script in a single transaction: nothing PostgreSQL refuses inside a transaction (`CREATE INDEX CONCURRENTLY`, `VACUUM`, `CREATE DATABASE`), and no `psql` meta-commands. It must finish within 2 minutes.
- **Every app statement must succeed in every order**, before or after the migration: no duplicate keys between sessions, no foreign-key violations, nothing that names a column or table the migration adds, drops or renames, nothing PostgreSQL refuses inside a transaction block. Errors that come from running concurrently are fine: a deadlock (40P01), a serialization failure, `NOWAIT`'s lock-not-available, and the errors that follow one of those in the same transaction. Any other error stops that workload.
- Every migration statement must succeed on the setup data plus anything the app writes: no app write that breaks a constraint or unique index the migration adds. A safe workload whose migration fails is not safe.

### Rules for a correct answer, not checked by the tool

- Statements must be deterministic: no `random()`, no `now()` or `clock_timestamp()` in anything compared.
- Use only the public schema, plain tables, indexes, constraints, sequences, views and declarative partitions. PostgreSQL 16.16.
- In YAML, quote any statement that contains `: ` or ` #`, or write it as a block with `|`: YAML reads ` #` as the start of a comment and would silently cut the SQL.
- The tool plays `lock_timeout` as an event, not as real time: in each order, the timeout can fire at any moment the migration is waiting. `assert` is checked only in orders where the migration completed (within its retries).
- Size: the tool explores at most 1000 orders per workload with up to 2 preemptions. Keep each workload to at most about 10 statements across all sessions together, migration included, so its search can finish; a safe workload whose search runs out has no answer and counts as a miss.

## Cover these situations

Spread the 14 workloads over these situations, using each where it fits the definitions above:

- advisory locks (`pg_advisory_xact_lock` and friends) held by an app session next to the migration's table locks;
- an app statement that waits for another transaction's row change (an `UPDATE` or `DELETE` of a row another open transaction changed);
- an app transaction that takes a weak lock on a table and later a stronger one on the same table (a read, then a write);
- triggers: an app statement on one table whose trigger reads or writes another table the migration changes;
- views: an app statement through a view over a table the migration changes;
- partitioned tables: `ATTACH PARTITION` or `DETACH PARTITION` while app sessions use one partition directly or the parent;
- foreign keys: app inserts into a child table while the migration changes the parent, and the reverse;
- `CREATE INDEX CONCURRENTLY` or `DROP INDEX CONCURRENTLY` next to app writers and readers;
- a long app statement (one that scans or updates many rows) next to the migration;
- `SERIALIZABLE` or `REPEATABLE READ` app transactions.

These are situations to cover, not hints about the answers: each workload's answer must still follow from the definitions and the PostgreSQL 16 documentation.

## What to write

14 workloads:

- **At least 7 safe workloads in which some app statement really does wait for the migration in some order**, but which are still safe under the definitions above (for example: bounded by `lock_timeout`, an instant lock, the app would wait anyway). These are the hard ones: they test whether the tool raises false alarms.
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
