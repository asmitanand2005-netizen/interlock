# Workload format

A workload is one YAML file, holding one YAML document: the tables, the
migration, and what the app does at the same time. Unknown keys are refused, and errors name the file,
and the line where there is one.

```yaml
version: 1
name: add-column-safe
setup: |
  CREATE TABLE orders (id bigserial PRIMARY KEY, user_id int NOT NULL, total numeric);
migration:
  settings: {lock_timeout: 2s}
  retry: 3
  statements:
    - sql: ALTER TABLE orders ADD COLUMN status text
      hold: brief
sessions:
  report:
    statements:
      - BEGIN
      - SELECT count(*) FROM orders
      - COMMIT
  writer:
    statements:
      - INSERT INTO orders (user_id, total) VALUES (1, 10)
assert:
  - SELECT count(*) = 1 FROM information_schema.columns WHERE table_name = 'orders' AND column_name = 'status'
check: {k: 2, budget: 200}
```

## Keys

| Key | Required | Meaning |
| --- | --- | --- |
| `version` | yes | Always `1`. |
| `name` | yes | A name for the output. |
| `setup` | no | SQL run once to build the schema and data. Every schedule starts from a copy of the result. |
| `migration` | no | The migration: `statements` or `file`, below. Without one, only the app sessions run. |
| `sessions` | yes | One to three app sessions, by name. |
| `assert` | no | Queries that must each return true once the migration has completed. |
| `check` | no | `{k, budget}`: the search `interlock check` runs. Required by `check`. |
| `expect` | no | `stall` or `safe`: the expected answer. Never read by the search; `corpus` scores against it and requires it. |
| `expect_finding` | with `expect: stall` | `queue-stall`, `held-lock` or `deadlock`. |
| `mechanism` | with `expect: stall` | How the stall comes about, below. |
| `pattern`, `source` | no | A label for the kind of change, and a link to the write-up a case is modelled on. |

### setup

Sent as one script, which PostgreSQL runs as a single implicit transaction
when it holds more than one statement, so statements it refuses inside a
transaction (`CREATE INDEX CONCURRENTLY`, `VACUUM`, `CREATE DATABASE`) fail
there. No `psql` meta-commands. It must
finish within 2 minutes.

### migration

```yaml
migration:
  settings: {lock_timeout: 2s}   # optional
  retry: 3                        # optional; needs lock_timeout
  group: [2, 3]                   # optional
  statements:
    - sql: ALTER TABLE orders ADD COLUMN status text
      hold: brief                 # optional: brief or long
```

- Each statement runs in its own transaction, unless `group` puts
  consecutive statements (numbered from 1) in one. At most one `group`. No
  `BEGIN`, `COMMIT` or other transaction control in the statements.
- `hold` is what you expect: `brief` if the statement holds its lock only for
  an instant, `long` if it scans, rewrites or builds while holding it.
  Interlock measures the hold itself, runs with the measured value and reports
  any disagreement. When a statement outside the group cannot be measured (it
  fails when run alone, or is a `CALL` that commits inside itself), `hold` is
  required: without it the run stops with an error, since a guess could pass a
  migration that stalls the app. A migration read with `file` has no place for
  it, so list its statements here instead.
- `settings` are applied to the migration's session. `lock_timeout` is a
  duration such as `500ms`, `2s` or `1min`, read as PostgreSQL 16 reads it:
  a fraction is rounded to the next smaller unit, then to whole
  milliseconds. A value that comes to 0 (`500us`, `0.5ms`, `0.008min`) means
  no timeout, so it is refused, and so is anything over `2147483647ms` or an
  integer with a leading zero (PostgreSQL reads `010` as octal). Interlock
  plays it as a step: in each order, the timeout may fire at any moment the
  migration waits. No other `*_timeout` setting is accepted.
- `retry` runs a timed-out transaction again, up to that many times; then
  the migration gives up, which is safe but not a pass of the change.
- `file: path.sql` (relative to the workload) reads the migration from the
  script you deploy instead, with no `statements`, `settings` or `group`:
  `SET lock_timeout` (quoted, or a whole number of milliseconds) before the
  first statement becomes the timeout, one `BEGIN` ... `COMMIT` block becomes
  the group, and every other statement runs on its own. `ROLLBACK`,
  savepoints and `AND CHAIN` are refused.
- Statements PostgreSQL refuses inside a transaction block (`CREATE INDEX
  CONCURRENTLY` and the like) are never `hold: long` and never in a group.
  Every `VACUUM`, `CLUSTER` with no table, and `REINDEX` of a schema,
  database or system without `CONCURRENTLY` are refused.

### sessions

```yaml
sessions:
  report:
    statements: [BEGIN, SELECT count(*) FROM orders, COMMIT]
```

- Names use lower-case letters, digits and `_`, start with a letter;
  `migration` is reserved.
- A session with no `BEGIN` runs each statement as its own transaction.
  Every transaction a session opens must end (`COMMIT`, `ROLLBACK`, `END` or
  `ABORT`) by the end of its list; to model a transaction that stays open,
  put its `COMMIT` last. Savepoints only inside a transaction.
- Every app statement must succeed in every order: no duplicate keys between
  sessions, no names the migration adds, drops or renames. A statement that
  fails for any reason but a lock or concurrency outcome (a deadlock, a
  serialization failure, `NOWAIT`) stops the run with an error, because it
  does not do what the workload says: a typo takes no lock at all. An
  error the session handles, by rolling back to a savepoint or rolling back
  the transaction as its next statement, is accepted when it is about the
  data (a duplicate key, a check, `WITH CHECK OPTION`, a cardinality error,
  a PL/pgSQL `RAISE`); a typo is not, even before a rollback. A finding a
  schedule showed before an app statement failed still counts, unless a
  timer cancelled an app statement in that schedule.

### Every statement

- One SQL statement per list item.
- Deterministic: no `random()`, and no `now()` in anything compared.
- No timers: real timers would fire at random while Interlock pauses
  between steps. A statement that starts with `SET`, `RESET` or `UPDATE
  pg_settings` for a `*_timeout`, `RESET ALL`, `DISCARD ALL`, or a
  `set_config` of a `*_timeout` anywhere in it, is refused when the file
  loads (quoted names included; a `U&` name or a `set_config` name built by
  an expression is refused because it cannot be read). A timer set where
  the text does not show it, in a `DO` block, a function's `SET` clause or
  `setup`, is caught when it cancels an app statement (or ends its session):
  that stops the run. On the migration it makes the migration fail, which
  is never a pass. These checks are for workloads written in good faith: a
  `DO` block that catches its own timer's error can still hide one.
- No `ALTER SYSTEM` or `ALTER DATABASE`, no `CREATE`, `ALTER` or `DROP` of a
  role, user or group, and no `CREATE` or `DROP` of a database or
  tablespace, in statements or in `setup`: they outlive the run. Only a
  statement's start is read, so run Interlock on a throwaway server.
- No `E'...'` strings and no two-phase commit (`PREPARE TRANSACTION`,
  `COMMIT PREPARED`, `ROLLBACK PREPARED`). Dollar-quote tags in ASCII.
- In YAML, quote a statement that holds `: ` or ` #`, or write it with `|`.

## Mechanisms

What `corpus` compares with `mechanism`, as Interlock names it from what it
saw:

| `expect_finding` | `mechanism` | When |
| --- | --- | --- |
| `queue-stall` | `queue-behind-write` | The migration waits behind a session holding a write lock (`ROW EXCLUSIVE` or stronger) on the table, and an app statement waits behind the migration. |
| `queue-stall` | `queue-behind-read` | The same, behind read locks only (`ACCESS SHARE`, `ROW SHARE`, so `SELECT ... FOR UPDATE` too). |
| `held-lock` | `held-while-waiting` | The migration holds a lock an app statement waits for while it waits for a lock on another table. |
| `held-lock` | `held-across-group` | The lock is held by the rest of the migration's group: by a later statement of it, or by a `COMMIT` that may have work left to do. |
| `held-lock` | `held-lock` | The lock is held by a long statement. |
| `deadlock` | `deadlock` | The migration is in a cycle of waits that PostgreSQL breaks. |

A queue wait that `lock_timeout` ends is safe; a lock held during a long
statement or across a group is a finding with or without it.

A lock that only the group's last statement takes is not held across the
group when that statement is brief: nothing but `COMMIT` follows, as if it ran
outside the group. So one instant statement between `BEGIN` and `COMMIT` is
safe, and two that lock the same table are a finding. This holds only when
every earlier statement of the group starts with `ALTER`, `CREATE`, `DROP`,
`COMMENT`, `GRANT` or `REVOKE`; any other may leave checks for `COMMIT` to run
with the lock held.
